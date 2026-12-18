package browser

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type chromeIdentity struct {
	PID        int
	Port       int
	Executable string
	// Binary is the executable of the running process when Executable is a
	// launcher script, as google-chrome is in Linux packages.
	Binary   string `json:",omitempty"`
	Proxy    string `json:",omitempty"`
	ProxyPID int    `json:",omitempty"`
}

func (s *Server) identityPath() string { return filepath.Join(s.opts.ProfileDir, "PloriChrome.json") }
func (s *Server) saveIdentity(id chromeIdentity) error {
	b, err := json.Marshal(id)
	if err != nil {
		return err
	}
	file, err := os.CreateTemp(s.opts.ProfileDir, ".PloriChrome-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(file.Name()) }()
	_, writeErr := file.Write(b)
	if err := errors.Join(writeErr, file.Close()); err != nil {
		return err
	}
	return os.Rename(file.Name(), s.identityPath())
}
func freePort() (int, error) {
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port, nil
}
func (s *Server) managedEndpoint(closing bool) (string, error) {
	b, err := os.ReadFile(s.identityPath())
	if err != nil {
		return "", err
	}
	var id chromeIdentity
	if json.Unmarshal(b, &id) != nil || id.PID <= 0 || id.Port < 1 || id.Port > 65535 || id.Executable == "" {
		return "", errors.New("invalid Chrome identity")
	}
	expected, err := chromeExecutable(s.opts.ChromeExecutable)
	if err != nil {
		return "", err
	}
	expected, err = filepath.EvalSymlinks(expected)
	if err != nil {
		return "", err
	}
	actual, err := filepath.EvalSymlinks(id.Executable)
	if err != nil || !samePath(actual, expected) {
		return "", browserError("Chrome executable does not match")
	}
	binary, err := verifyChromeIdentity(id, s.opts.ProfileDir, s.startedChrome(id.PID))
	if err != nil {
		return "", err
	}
	if binary != id.Binary {
		id.Binary = binary
		if err := s.saveIdentity(id); err != nil {
			return "", err
		}
	}
	if s.opts.AllowLocal != (id.Proxy == "") {
		return "", errNetworkGuard
	}
	if closing && id.PID != s.process.cmd.Process.Pid {
		return "", errors.New("the attached process is not the Chrome process Plori started")
	}
	if !closing && id.Proxy != "" {
		if err := id.checkProxyListener(); err != nil {
			return "", err
		}
	}
	s.identity = id
	client := http.Client{Timeout: time.Second, Transport: &http.Transport{Proxy: nil}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Get(fmt.Sprintf("http://127.0.0.1:%d/json/version", id.Port))
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	var v struct {
		WebSocketDebuggerURL string `json:"webSocketDebuggerUrl"`
	}
	if resp.StatusCode != http.StatusOK || json.NewDecoder(http.MaxBytesReader(nil, resp.Body, 65536)).Decode(&v) != nil {
		return "", errors.New("invalid Chrome endpoint")
	}
	prefix := fmt.Sprintf("ws://127.0.0.1:%d/devtools/browser/", id.Port)
	if !strings.HasPrefix(v.WebSocketDebuggerURL, prefix) || strings.ContainsAny(strings.TrimPrefix(v.WebSocketDebuggerURL, prefix), "/?# \r\n") || len(v.WebSocketDebuggerURL) == len(prefix) {
		return "", errors.New("invalid Chrome endpoint")
	}
	return v.WebSocketDebuggerURL, nil
}

// startedChrome reports whether pid is the running Chrome process that this
// Server started. Callers hold managedMu, which guards s.process.
func (s *Server) startedChrome(pid int) bool {
	p := s.process
	if p == nil || p.cmd.Process.Pid != pid {
		return false
	}
	select {
	case <-p.done:
		return false
	default:
		return true
	}
}

// verifyChromeIdentity checks that the recorded process is the Plori Chrome
// and returns the executable to record as Binary. On Linux a process that this
// Server started and that owns the debugging port is Chrome, so its executable
// is recorded even when the launcher was a script.
func verifyChromeIdentity(id chromeIdentity, profile string, started bool) (string, error) {
	if !ownsLoopbackListener(id.PID, id.Port) {
		return "", browserError("Chrome debugging port does not belong to the Plori browser")
	}
	return verifyProcess(id, profile, started)
}
