package cookieimport

import (
	"fmt"
	"unsafe"

	"github.com/ebitengine/purego"
)

func readKeychain(service string) ([]byte, error) {
	lib, err := purego.Dlopen("/System/Library/Frameworks/Security.framework/Security", purego.RTLD_NOW|purego.RTLD_LOCAL)
	if err != nil {
		return nil, fmt.Errorf("open Security framework: %w", err)
	}
	defer func() { _ = purego.Dlclose(lib) }()
	var find func(uintptr, uint32, *byte, uint32, uintptr, *uint32, *unsafe.Pointer, uintptr) int32
	var free func(uintptr, unsafe.Pointer) int32
	purego.RegisterLibFunc(&find, lib, "SecKeychainFindGenericPassword")
	purego.RegisterLibFunc(&free, lib, "SecKeychainItemFreeContent")
	serviceBytes := []byte(service)
	var length uint32
	var data unsafe.Pointer
	status := find(0, uint32(len(serviceBytes)), unsafe.SliceData(serviceBytes), 0, 0, &length, &data, 0) //nolint:gosec // G103: a C call through purego needs the buffer's address
	switch status {
	case -25300:
		return nil, ErrKeyNotFound
	case -25293, -128, -25308:
		return nil, ErrKeyDenied
	case 0:
	default:
		return nil, fmt.Errorf("read Chrome cookie key: Keychain error %d", status)
	}
	defer free(0, data)
	return append([]byte(nil), unsafe.Slice((*byte)(data), int(length))...), nil //nolint:gosec // G103: copies the framework's buffer before it is freed
}
