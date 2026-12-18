//go:build !windows

package browser

import (
	"fmt"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

func samePath(a, b string) bool { return a == b }
func verifyProcess(id chromeIdentity, profile string, started bool) (string, error) {
	executable, err := filepath.EvalSymlinks(id.Executable)
	if err != nil {
		return "", err
	}
	binary, err := verifyBinary(id, executable, started)
	if err != nil {
		return "", err
	}
	out, err := exec.Command("ps", "-p", strconv.Itoa(id.PID), "-o", "command=").Output()
	if err != nil {
		return "", err
	}
	line := string(out)
	flag := "--user-data-dir=" + profile
	i := strings.Index(line, flag)
	if i < 0 || (i > 0 && line[i-1] != ' ') || (i+len(flag) < len(line) && line[i+len(flag)] != ' ' && line[i+len(flag)] != '\n') {
		return "", browserError("Chrome profile does not match")
	}
	if id.Proxy != "" {
		return binary, id.checkGuardFlags(line)
	}
	return binary, nil
}

func ownsLoopbackListener(pid, port int) bool {
	process := strconv.Itoa(pid)
	out, err := exec.Command("lsof", "-nP", "-a", "-p", process, fmt.Sprintf("-iTCP@127.0.0.1:%d", port), "-sTCP:LISTEN", "-t").Output()
	return err == nil && strings.TrimSpace(string(out)) == process
}
