package browser

import (
	"os"
	"path/filepath"
)

const captureSandboxError = false
const editModifier = ModifierCtrl

func browserPaths() []string {
	var paths []string

	for _, app := range []string{`Google\Chrome\Application\chrome.exe`, `Google\Chrome Beta\Application\chrome.exe`, `Chromium\Application\chrome.exe`, `BraveSoftware\Brave-Browser\Application\brave.exe`, `Microsoft\Edge\Application\msedge.exe`} {
		for _, root := range []string{os.Getenv("PROGRAMFILES"), os.Getenv("PROGRAMFILES(X86)"), os.Getenv("LOCALAPPDATA")} {
			if filepath.IsAbs(root) {
				paths = append(paths, filepath.Join(root, app))
			}
		}
	}

	return paths
}
func profilePath(home string, p [3]string) string {
	return filepath.Join(os.Getenv("LOCALAPPDATA"), filepath.FromSlash(p[2]))
}
