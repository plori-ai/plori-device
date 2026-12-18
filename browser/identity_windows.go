package browser

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

var tcpTable = windows.NewLazySystemDLL("iphlpapi.dll").NewProc("GetExtendedTcpTable")

func ownsLoopbackListener(pid, port int) bool {
	const ownerPIDListener = 3
	var size uint32
	var buf []byte
	for {
		r, _, _ := tcpTable.Call(uintptr(unsafe.Pointer(unsafe.SliceData(buf))), uintptr(unsafe.Pointer(&size)), 0, windows.AF_INET, ownerPIDListener, 0)
		if r == 0 {
			break
		}
		if r != uintptr(windows.ERROR_INSUFFICIENT_BUFFER) || int(size) <= len(buf) {
			return false
		}
		buf = make([]byte, size)
	}
	// MIB_TCPTABLE_OWNER_PID starts with a DWORD count and 24-byte IPv4 rows.
	count := binary.LittleEndian.Uint32(buf)
	for row := buf[4:]; count > 0 && len(row) >= 24; row = row[24:] {
		if binary.BigEndian.Uint32(row[4:]) == 0x7f000001 && int(binary.BigEndian.Uint16(row[8:])) == port && int(binary.LittleEndian.Uint32(row[20:])) == pid {
			return true
		}
		count--
	}
	return false
}

func samePath(a, b string) bool {
	if a == b {
		return true
	}
	left, err := os.Stat(a)
	if err != nil {
		return false
	}
	right, err := os.Stat(b)
	return err == nil && os.SameFile(left, right)
}

func verifyProcess(id chromeIdentity, profile string, _ bool) (string, error) {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(id.PID))
	if err != nil {
		return "", err
	}
	defer windows.CloseHandle(h)
	path := make([]uint16, 32768)
	n := uint32(len(path))
	if err := windows.QueryFullProcessImageName(h, 0, &path[0], &n); err != nil {
		return "", err
	}
	var cmd struct {
		line   windows.NTUnicodeString
		buffer [32768]uint16
	}
	if err := windows.NtQueryInformationProcess(h, windows.ProcessCommandLineInformation, unsafe.Pointer(&cmd), uint32(unsafe.Sizeof(cmd)), nil); err != nil {
		return "", err
	}
	return id.Binary, verifyWindowsChrome(id, profile, windows.UTF16ToString(path[:n]), cmd.line.String())
}

func verifyWindowsChrome(id chromeIdentity, profile, path, line string) error {
	if !samePath(filepath.Clean(path), filepath.Clean(id.Executable)) {
		return browserError("Chrome executable does not match")
	}
	args, err := windows.DecomposeCommandLine(line)
	if err != nil || !slices.ContainsFunc(args, func(arg string) bool {
		dir, ok := strings.CutPrefix(arg, "--user-data-dir=")
		return ok && samePath(dir, profile)
	}) {
		return browserError("Chrome profile does not match")
	}
	if id.Proxy != "" {
		for _, flag := range guardFlags(id.Proxy) {
			if !slices.Contains(args, flag) {
				return errNetworkGuard
			}
		}
	}
	return nil
}
