package browser

import (
	"fmt"
	"os"
	"path/filepath"
)

const captureSandboxError = true
const editModifier = ModifierCtrl

func browserPaths() []string {
	return []string{"google-chrome", "google-chrome-stable", "chromium", "chromium-browser", "brave-browser", "brave-browser-stable", "brave", "microsoft-edge", "microsoft-edge-stable"}
}
func profilePath(home string, p [3]string) string {
	for _, key := range []string{"CHROME_CONFIG_HOME", "XDG_CONFIG_HOME"} {
		if root := os.Getenv(key); filepath.IsAbs(root) {
			return filepath.Join(root, p[1])
		}
	}
	return filepath.Join(home, ".config", p[1])
}
func verifyBinary(id chromeIdentity, executable string, started bool) (string, error) {
	binary := id.Binary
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

	return binary, nil
}
