package browser

import (
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"
)

func configureFixture(*exec.Cmd) {}
func killFixture(cmd *exec.Cmd)  { _ = cmd.Process.Kill() }

func TestListenerOwner(t *testing.T) {
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	port := l.Addr().(*net.TCPAddr).Port
	if !ownsLoopbackListener(os.Getpid(), port) || ownsLoopbackListener(os.Getppid(), port) {
		t.Fatal("wrong listener owner")
	}
	path, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := verifyProcess(chromeIdentity{PID: os.Getpid(), Executable: path}, "other", false); err == nil || displayError(err) != "Chrome profile does not match" {
		t.Fatalf("process query: %v", err)
	}
}

func TestWindowsChromePathAliases(t *testing.T) {
	profile := t.TempDir()
	exe := filepath.Join(profile, "chrome.exe")
	if err := os.WriteFile(exe, nil, 0600); err != nil {
		t.Fatal(err)
	}
	resolved, err := filepath.EvalSymlinks(profile)
	if err != nil {
		t.Fatal(err)
	}
	id := chromeIdentity{Executable: exe}
	line := windows.ComposeCommandLine([]string{exe, "--user-data-dir=" + filepath.ToSlash(resolved)})
	if err := verifyWindowsChrome(id, profile, filepath.Join(resolved, "chrome.exe"), line); err != nil {
		t.Fatal(err)
	}
	if verifyWindowsChrome(id, t.TempDir(), exe, line) == nil {
		t.Fatal("accepted a different profile directory")
	}
}

func TestWindowsProfileAndProxy(t *testing.T) {
	const profile = "C:\\Utilisateurs\\李 月\\Plori"
	id := chromeIdentity{Executable: filepath.Join(profile, "chrome.exe"), Proxy: "127.0.0.1:1234"}
	args := append([]string{id.Executable, "--user-data-dir=" + profile}, guardFlags(id.Proxy)...)
	line := windows.ComposeCommandLine(args)
	if err := verifyWindowsChrome(id, profile, id.Executable, line); err != nil {
		t.Fatal(err)
	}
	if verifyWindowsChrome(id, profile+"2", id.Executable, line) == nil || verifyWindowsChrome(id, profile, id.Executable+"2", line) == nil || verifyWindowsChrome(id, profile, id.Executable, windows.ComposeCommandLine(args[:2])) == nil {
		t.Fatal("accepted a mismatched browser")
	}
}
func TestWindowsBrowserNames(t *testing.T) {
	root := t.TempDir()
	for _, key := range []string{"PROGRAMFILES", "PROGRAMFILES(X86)", "LOCALAPPDATA"} {
		t.Setenv(key, root)
	}
	for _, tc := range []struct{ path, name string }{
		{"Microsoft/Edge/Application/msedge.exe", "Microsoft Edge"},
		{"BraveSoftware/Brave-Browser/Application/brave.exe", "Brave"},
		{"Chromium/Application/chrome.exe", "Chromium"},
		{"Google/Chrome/Application/chrome.exe", "Google Chrome"},
	} {
		path := filepath.Join(root, tc.path)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, nil, 0600); err != nil {
			t.Fatal(err)
		}
		if got := New(Options{}).BrowserName(); got != tc.name {
			t.Fatalf("got %q for %s", got, path)
		}
	}
}
