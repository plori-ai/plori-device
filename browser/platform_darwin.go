package browser

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

const captureSandboxError = false
const editModifier = ModifierMeta

func browserPaths() []string {
	var paths []string

	home, _ := os.UserHomeDir()
	for _, app := range []string{"Google Chrome.app/Contents/MacOS/Google Chrome", "Google Chrome Beta.app/Contents/MacOS/Google Chrome Beta", "Chromium.app/Contents/MacOS/Chromium", "Brave Browser.app/Contents/MacOS/Brave Browser", "Microsoft Edge.app/Contents/MacOS/Microsoft Edge"} {
		paths = append(paths, filepath.Join("/Applications", app), filepath.Join(home, "Applications", app))
	}

	return paths
}
func profilePath(home string, p [3]string) string {
	return filepath.Join(home, "Library/Application Support", p[0])
}
func verifyBinary(id chromeIdentity, executable string, started bool) (string, error) {
	binary := id.Binary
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

	return binary, nil
}
