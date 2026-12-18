package browser

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestManagedChromeStartupDiagnostic(t *testing.T) {
	for _, tc := range []struct{ diagnostic, reason string }{
		{"FATAL: No usable sandbox!", "Google Chrome could not start its sandbox"},
		{"FATAL: Another startup failure", "The Plori profile may already be open"},
	} {
		t.Run(tc.diagnostic, func(t *testing.T) {
			dir := t.TempDir()
			bin := filepath.Join(dir, "chrome")
			if err := os.WriteFile(bin, []byte("#!/bin/sh\necho '"+tc.diagnostic+"' >&2\nexit 134\n"), 0700); err != nil {
				t.Fatal(err)
			}
			s := New(Options{ProfileDir: filepath.Join(dir, "profile"), ChromeExecutable: bin})
			s.Start(t.Context())
			defer s.Close()
			text, failed := call(t, client(t, s), "browser_describe", map[string]any{})
			if !failed || s.State() != FailedToStart || !strings.Contains(s.StateReason(), tc.reason) || text != "Error: "+s.StateReason() {
				t.Fatalf("describe=%q failed=%t state=%s reason=%q", text, failed, s.State(), s.StateReason())
			}
		})
	}
}

func TestLinuxBrowserNames(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	s := New(Options{})
	if name := s.BrowserName(); name != "" {
		t.Fatal(name)
	}
	for _, tc := range []struct{ bin, name string }{{"microsoft-edge-stable", "Microsoft Edge"}, {"brave-browser", "Brave"}, {"chromium", "Chromium"}, {"google-chrome", "Google Chrome"}} {
		if err := os.WriteFile(filepath.Join(dir, tc.bin), nil, 0700); err != nil {
			t.Fatal(err)
		}
		if got := s.BrowserName(); got != tc.name {
			t.Fatalf("got %q for %s", got, tc.bin)
		}
	}
}

const linuxFixture = true

func TestManagedChromeThroughWrapperScript(t *testing.T) {
	bin := testChromeBinary(t)
	wrapper := filepath.Join(t.TempDir(), "google-chrome")
	if err := os.WriteFile(wrapper, []byte("#!/bin/bash\nexec -a \"$0\" '"+bin+"' \"$@\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PLORI_TEST_CHROME_BINARY", wrapper)
	dir := t.TempDir()
	s := managedServerWithOptions(t, Options{ProfileDir: dir})
	good(t, client(t, s), "browser_describe", map[string]any{})
	s2 := managedServerWithOptions(t, Options{ProfileDir: dir})
	good(t, client(t, s2), "browser_describe", map[string]any{})
	if s2.process != nil {
		t.Fatal("did not reuse Chrome")
	}
}
