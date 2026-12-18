package cookieimport

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"os"
	"testing"
	"unsafe"

	"github.com/ebitengine/purego"
)

func TestKeychainRead(t *testing.T) {
	if os.Getenv("PLORI_TEST_KEYCHAIN") != "1" {
		t.Skip("set PLORI_TEST_KEYCHAIN=1 to run the Keychain integration test")
	}
	random := make([]byte, 16)
	if _, err := rand.Read(random); err != nil {
		t.Fatal(err)
	}
	service := []byte("plori-cookieimport-test-" + hex.EncodeToString(random))
	account := []byte("plori-test")
	password := []byte("test-password-" + hex.EncodeToString(random))
	lib, err := purego.Dlopen("/System/Library/Frameworks/Security.framework/Security", purego.RTLD_NOW|purego.RTLD_LOCAL)
	if err != nil {
		t.Fatal(err)
	}
	defer purego.Dlclose(lib)
	cf, err := purego.Dlopen("/System/Library/Frameworks/CoreFoundation.framework/CoreFoundation", purego.RTLD_NOW|purego.RTLD_LOCAL)
	if err != nil {
		t.Fatal(err)
	}
	defer purego.Dlclose(cf)
	var add func(uintptr, uint32, *byte, uint32, *byte, uint32, *byte, *uintptr) int32
	var deleteItem func(uintptr) int32
	var release func(uintptr)
	purego.RegisterLibFunc(&add, lib, "SecKeychainAddGenericPassword")
	purego.RegisterLibFunc(&deleteItem, lib, "SecKeychainItemDelete")
	purego.RegisterLibFunc(&release, cf, "CFRelease")
	var item uintptr
	status := add(0, uint32(len(service)), unsafe.SliceData(service), uint32(len(account)), unsafe.SliceData(account), uint32(len(password)), unsafe.SliceData(password), &item)
	if status != 0 {
		t.Fatalf("add test item: %d", status)
	}
	defer func() {
		if status := deleteItem(item); status != 0 {
			t.Errorf("delete test item: %d", status)
		}
		release(item)
	}()
	got, err := readKeychain(string(service))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, password) {
		t.Fatal("password did not match")
	}
}

const usesKeychain = true
