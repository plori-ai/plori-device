package browser

import (
	"path/filepath"
	"strings"
)

// BrowserName is the product name of the browser the managed Chrome would start, such as
// "Google Chrome" or "Microsoft Edge"; "" when none is installed.
func (s *Server) BrowserName() string {
	path, err := chromeExecutable(s.opts.ChromeExecutable)
	if err != nil {
		return ""
	}
	name := strings.ToLower(filepath.Base(path))
	switch name {
	case "chrome.exe":
		switch strings.ToLower(filepath.Base(filepath.Dir(filepath.Dir(path)))) {
		case "chromium":
			return "Chromium"
		case "chrome beta":
			return "Google Chrome Beta"
		}
	case "google chrome beta", "google-chrome-beta":
		return "Google Chrome Beta"
	case "chromium", "chromium-browser", "chromium.exe":
		return "Chromium"
	case "brave", "brave.exe", "brave browser", "brave-browser", "brave-browser-stable":
		return "Brave"
	case "msedge.exe", "microsoft edge", "microsoft-edge", "microsoft-edge-stable":
		return "Microsoft Edge"
	}
	return "Google Chrome"
}
