package cookieimport

import (
	"context"
	"path/filepath"
)

const importSupported = true
const accessMessage = "the system denied access to Chrome's files; allow this terminal under System Settings > Privacy & Security > Files and Folders (or Full Disk Access) and try again"

func profileRoot(home string) string {
	return filepath.Join(home, "Library/Application Support/Google/Chrome")
}
func key(_ context.Context, prefix string) ([]byte, error) {
	if prefix != "v10" {
		return nil, ErrLinuxKeyring
	}
	password, err := readKeychain("Chrome Safe Storage")
	if err != nil {
		return nil, err
	}
	return derive(password, 1003), nil
}
