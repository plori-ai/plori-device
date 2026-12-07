package browser

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"time"

	"github.com/coder/websocket"
)

type managedProcess struct {
	cmd   *exec.Cmd
	done  chan struct{}
	guard *networkGuard
}

type chromeStartupStderr struct {
	tail      []byte
	noSandbox bool
}

func (s *chromeStartupStderr) Write(data []byte) (int, error) {
	const diagnostic = "No usable sandbox!"
	if !s.noSandbox {
		chunk := append(s.tail, data...)
		s.noSandbox = bytes.Contains(chunk, []byte(diagnostic))
		s.tail = append(s.tail[:0], chunk[max(0, len(chunk)-len(diagnostic)+1):]...)
	}
	return len(data), nil
}

func (p *managedProcess) wait() {
	select {
	case <-p.done:
	case <-time.After(10 * time.Second):
		_ = p.cmd.Process.Kill()
		<-p.done
	}
}
func chromeExecutable(explicit string) (string, error) {
	if explicit != "" {
		p, err := exec.LookPath(explicit)
		if err != nil {
			return "", browserError("Chrome is not installed")
		}
		return p, nil
	}
	var paths []string
	switch runtime.GOOS {
	case "darwin":
		home, _ := os.UserHomeDir()
		for _, app := range []string{"Google Chrome.app/Contents/MacOS/Google Chrome", "Google Chrome Beta.app/Contents/MacOS/Google Chrome Beta", "Chromium.app/Contents/MacOS/Chromium", "Brave Browser.app/Contents/MacOS/Brave Browser", "Microsoft Edge.app/Contents/MacOS/Microsoft Edge"} {
			paths = append(paths, filepath.Join("/Applications", app), filepath.Join(home, "Applications", app))
		}
	case "windows":
		for _, app := range []string{`Google\Chrome\Application\chrome.exe`, `Google\Chrome Beta\Application\chrome.exe`, `Chromium\Application\chrome.exe`, `BraveSoftware\Brave-Browser\Application\brave.exe`, `Microsoft\Edge\Application\msedge.exe`} {
			for _, root := range []string{os.Getenv("PROGRAMFILES"), os.Getenv("PROGRAMFILES(X86)"), os.Getenv("LOCALAPPDATA")} {
				if root != "" {
					paths = append(paths, filepath.Join(root, app))
				}
			}
		}
	default:
		paths = []string{"google-chrome", "google-chrome-stable", "chromium", "chromium-browser"}
	}
	for _, p := range paths {
		if found, err := exec.LookPath(p); err == nil {
			return found, nil
		}
	}
	return "", browserError("Chrome is not installed")
}
func (s *Server) StateReason() string { s.mu.Lock(); defer s.mu.Unlock(); return s.startError }
func (s *Server) managedFailure(state State, err error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.closed {
		s.startError = displayError(err)
		s.setState(state)
	}
	return err
}
func (s *Server) managedConnect(ctx context.Context) (bool, error) {
	endpoint, err := s.managedEndpoint(false)
	if errors.Is(err, errNetworkGuard) {
		return false, err
	}
	if err != nil {
		return false, nil
	}
	s.mu.Lock()
	if s.closed || s.ctx == nil {
		s.mu.Unlock()
		return false, nil
	}
	done := make(chan struct{})
	s.connecting = done
	s.mu.Unlock()
	wait := time.Second
	if s.identity.Proxy != "" {
		wait = 8 * time.Second
	}
	go s.connect(endpoint, done, wait, s.identity.Proxy)
	select {
	case <-done:
	case <-ctx.Done():
		<-done
		return false, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state == Refused {
		return false, errNetworkGuard
	}
	return s.conn != nil, nil
}
func (s *Server) managedConnected(ctx context.Context) error {
	s.managedMu.Lock()
	defer s.managedMu.Unlock()
	s.mu.Lock()
	if s.closed || s.ctx == nil {
		s.mu.Unlock()
		return browserError("Chrome server is not running")
	}
	if s.conn != nil && s.conn.Err() == nil {
		s.mu.Unlock()
		if s.identity.Proxy != "" {
			if s.process == nil || s.process.cmd.Process.Pid != s.identity.PID {
				if err := s.identity.checkProxyListener(); err != nil {
					return s.managedFailure(Refused, err)
				}
				return nil
			}
			select {
			case <-s.process.guard.done:
				return s.managedFailure(Refused, errNetworkGuard)
			default:
			}
		}
		return nil
	}
	if s.process != nil {
		select {
		case <-s.process.done:
			s.process = nil
		default:
		}
	}
	s.startError = ""
	s.setState(Starting)
	s.mu.Unlock()
	if ok, err := s.managedConnect(ctx); err != nil {
		return s.managedFailure(Refused, err)
	} else if ok {
		return nil
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return s.startManaged(ctx)
}

func (s *Server) startManaged(ctx context.Context) error {
	bin, err := chromeExecutable(s.opts.ChromeExecutable)
	if err != nil {
		return s.managedFailure(ChromeNotInstalled, err)
	}
	if err := os.MkdirAll(s.opts.ProfileDir, 0700); err != nil {
		return s.managedFailure(FailedToStart, browserErrorf("Could not create the Chrome profile: %w", err))
	}
	port, err := freePort()
	if err != nil {
		return s.managedFailure(FailedToStart, browserErrorf("Could not start Chrome: %w", err))
	}
	args := []string{"--user-data-dir=" + s.opts.ProfileDir, fmt.Sprintf("--remote-debugging-port=%d", port), "--no-first-run", "--no-default-browser-check", "--no-startup-window", "--disable-background-timer-throttling", "--disable-backgrounding-occluded-windows", "--disable-renderer-backgrounding"}
	var guard *networkGuard
	id := chromeIdentity{Port: port, Executable: bin}
	if !s.opts.AllowLocal {
		guard, err = s.networkPolicy.start()
		if err != nil {
			return s.managedFailure(FailedToStart, browserErrorf("Could not start Chrome's private-address guard: %w", err))
		}
		id.Proxy, id.ProxyPID = guard.address, os.Getpid()
		args = append(args, guardFlags(guard.address)...)
	}
	args = append(args, s.testChromeArgs...)
	cmd := exec.Command(bin, args...)
	var stderr chromeStartupStderr
	if runtime.GOOS == "linux" {
		cmd.Stderr = &stderr
		cmd.WaitDelay = time.Second
	}
	if err := cmd.Start(); err != nil {
		if guard != nil {
			guard.stop()
			<-guard.done
		}
		return s.managedFailure(FailedToStart, browserErrorf("Could not start Chrome: %w", err))
	}
	p := &managedProcess{cmd: cmd, done: make(chan struct{}), guard: guard}
	s.mu.Lock()
	s.process = p
	s.mu.Unlock()
	go func() {
		_ = cmd.Wait()
		if guard != nil {
			guard.stop()
			<-guard.done
		}
		close(p.done)
	}()
	id.PID = cmd.Process.Pid
	if err := s.saveIdentity(id); err != nil {
		_ = cmd.Process.Kill()
		<-p.done
		return s.managedFailure(FailedToStart, browserErrorf("Could not save Chrome connection information: %w", err))
	}
	deadline := time.NewTimer(20 * time.Second)
	defer deadline.Stop()
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-p.done:
			if !cmd.ProcessState.Success() && stderr.noSandbox {
				return s.managedFailure(FailedToStart, browserError("Chrome could not start its sandbox on this computer. Install Google Chrome or your distribution's Chromium package, or set its path as the Chrome executable."))
			}
			return s.managedFailure(FailedToStart, browserError("Chrome could not start. The Plori profile may already be open without remote debugging; close that Chrome window and try again"))
		case <-ctx.Done():
			_ = p.cmd.Process.Kill()
			<-p.done
			return ctx.Err()
		case <-deadline.C:
			_ = p.cmd.Process.Kill()
			<-p.done
			return s.managedFailure(FailedToStart, browserError("Chrome did not start. Close any Chrome window using the Plori profile and try again"))
		case <-ticker.C:
			if ok, err := s.managedConnect(ctx); err != nil {
				_ = p.cmd.Process.Kill()
				<-p.done
				return s.managedFailure(Refused, err)
			} else if ok {
				return nil
			}
		}
	}
}

func (s *Server) closeManagedChrome() {
	endpoint, err := s.managedEndpoint(true)
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, resp, err := websocket.Dial(ctx, endpoint, nil)
	if resp != nil && resp.Body != nil {
		defer resp.Body.Close()
	}
	if err != nil {
		return
	}
	defer conn.CloseNow()
	_ = conn.Write(ctx, websocket.MessageText, []byte(`{"id":1,"method":"Browser.close"}`))
}
