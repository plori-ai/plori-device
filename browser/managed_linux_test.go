package browser

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestManagedChromeStartupDiagnostic(t *testing.T) {
	for _, tc := range []struct{ diagnostic, reason string }{
		{"FATAL: No usable sandbox!", "Chrome could not start its sandbox"},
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
