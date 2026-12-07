package browser

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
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
	if err != nil || (runtime.GOOS == "windows" && !strings.EqualFold(actual, expected)) || (runtime.GOOS != "windows" && actual != expected) {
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
	if runtime.GOOS == "windows" {
		return id.Binary, verifyWindowsChrome(id, profile)
	}
	executable, err := filepath.EvalSymlinks(id.Executable)
	if err != nil {
		return "", err
	}
	binary := id.Binary
	if runtime.GOOS == "linux" {
		actual, err := os.Readlink(fmt.Sprintf("/proc/%d/exe", id.PID))
		switch {
		case err != nil:
			return "", browserError("Chrome executable does not match")
		case actual == executable, actual == binary:
		case started:
			binary = actual
		default:
			return "", browserError("Chrome executable does not match")
		}
	} else {
		out, err := exec.Command("lsof", "-a", "-p", strconv.Itoa(id.PID), "-d", "txt", "-Fn").Output()
		if err != nil {
			return "", err
		}
		found := false
		for _, line := range strings.Split(string(out), "\n") {
			if strings.HasPrefix(line, "n") {
				p, e := filepath.EvalSymlinks(line[1:])
				if e == nil && p == executable {
					found = true
				}
			}
		}
		if !found {
			return "", browserError("Chrome executable does not match")
		}
	}
	out, err := exec.Command("ps", "-p", strconv.Itoa(id.PID), "-o", "command=").Output()
	if err != nil {
		return "", err
	}
	line := string(out)
	flag := "--user-data-dir=" + profile
	i := strings.Index(line, flag)
	if i < 0 || (i > 0 && line[i-1] != ' ') || (i+len(flag) < len(line) && line[i+len(flag)] != ' ' && line[i+len(flag)] != '\n') {
		return "", browserError("Chrome profile does not match")
	}
	if id.Proxy != "" {
		return binary, id.checkGuardFlags(line)
	}
	return binary, nil
}

func ownsLoopbackListener(pid, port int) bool {
	process := strconv.Itoa(pid)
	if runtime.GOOS != "windows" {
		out, err := exec.Command("lsof", "-nP", "-a", "-p", process, fmt.Sprintf("-iTCP@127.0.0.1:%d", port), "-sTCP:LISTEN", "-t").Output()
		return err == nil && strings.TrimSpace(string(out)) == process
	}
	out, err := exec.Command("netstat", "-ano", "-p", "tcp").Output()
	if err != nil {
		return false
	}
	local := fmt.Sprintf("127.0.0.1:%d", port)
	for _, line := range strings.Split(string(out), "\n") {
		f := strings.Fields(line)
		if len(f) >= 5 && f[1] == local && f[3] == "LISTENING" && f[4] == process {
			return true
		}
	}
	return false
}

func verifyWindowsChrome(id chromeIdentity, profile string) error {
	script := fmt.Sprintf("Get-CimInstance Win32_Process -Filter 'ProcessId = %d' | Select-Object ExecutablePath,CommandLine | ConvertTo-Json -Compress", id.PID)
	output, err := exec.Command("powershell.exe", "-NoProfile", "-NonInteractive", "-Command", script).Output()
	if err != nil {
		return err
	}
	var process struct {
		ExecutablePath string
		CommandLine    string
	}
	if json.Unmarshal(output, &process) != nil || !strings.EqualFold(filepath.Clean(process.ExecutablePath), filepath.Clean(id.Executable)) {
		return browserError("Chrome executable does not match")
	}
	flag := "--user-data-dir=" + profile
	i := strings.Index(process.CommandLine, flag)
	if i < 0 || (i > 0 && process.CommandLine[i-1] != ' ' && process.CommandLine[i-1] != '"') || (i+len(flag) < len(process.CommandLine) && process.CommandLine[i+len(flag)] != ' ' && process.CommandLine[i+len(flag)] != '"') {
		return browserError("Chrome profile does not match")
	}
	if id.Proxy != "" {
		return id.checkGuardFlags(process.CommandLine)
	}
	return nil
}
