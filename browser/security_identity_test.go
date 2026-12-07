//go:build darwin || linux

package browser

import (
	"os"
	"path/filepath"
	"testing"
)

func TestManagedLaunchReplacesStaleIdentityPrivately(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "PloriChrome.json")
	if err := os.WriteFile(path, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	s := managedServer(t, dir)
	if _, err := s.Session(t.Context()); err != nil {
		t.Fatal(err)
	}
	if port := readIdentityPort(t, dir); port <= 0 {
		t.Fatalf("new Chrome port = %d", port)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Fatalf("new identity mode = %04o, want 0600", got)
	}
}
