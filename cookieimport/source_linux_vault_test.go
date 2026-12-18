//go:build linux

package cookieimport

import (
	"bufio"
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/godbus/dbus/v5"
	"github.com/godbus/dbus/v5/prop"
	secretservice "github.com/zalando/go-keyring/secret_service"
)

const (
	vaultCollection = dbus.ObjectPath("/org/freedesktop/secrets/collection/login")
	vaultItem       = dbus.ObjectPath("/org/freedesktop/secrets/collection/login/1")
	vaultSession    = dbus.ObjectPath("/org/freedesktop/secrets/session/1")
)

type fakeVault struct{ password string }

func (fakeVault) OpenSession(string, dbus.Variant) (dbus.Variant, dbus.ObjectPath, *dbus.Error) {
	return dbus.MakeVariant(""), vaultSession, nil
}

func (fakeVault) Unlock(paths []dbus.ObjectPath) ([]dbus.ObjectPath, dbus.ObjectPath, *dbus.Error) {
	return paths, "/", nil
}

func (fakeVault) SearchItems(attributes map[string]string) ([]dbus.ObjectPath, *dbus.Error) {
	if attributes["application"] != "chrome" {
		return nil, nil
	}
	return []dbus.ObjectPath{vaultItem}, nil
}

func (v fakeVault) GetSecret(session dbus.ObjectPath) (secretservice.Secret, *dbus.Error) {
	return secretservice.Secret{Session: session, Parameters: []byte{}, Value: []byte(v.password), ContentType: "text/plain"}, nil
}

func (fakeVault) Close() *dbus.Error { return nil }

func startVault(t *testing.T, password string) {
	t.Helper()
	daemon, err := exec.LookPath("dbus-daemon")
	if err != nil {
		t.Fatal("dbus-daemon is required for the Secret Service test")
	}
	cmd := exec.Command(daemon, "--session", "--nofork", "--print-address=1")
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	address, err := bufio.NewReader(out).ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", strings.TrimSpace(address))
	conn, err := dbus.Connect(strings.TrimSpace(address))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	v := fakeVault{password: password}
	exports := []struct {
		path  dbus.ObjectPath
		iface string
	}{
		{"/org/freedesktop/secrets", "org.freedesktop.Secret.Service"},
		{vaultCollection, "org.freedesktop.Secret.Collection"},
		{vaultItem, "org.freedesktop.Secret.Item"},
		{vaultSession, "org.freedesktop.Secret.Session"},
	}
	for _, e := range exports {
		if err := conn.Export(v, e.path, e.iface); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := prop.Export(conn, "/org/freedesktop/secrets", prop.Map{"org.freedesktop.Secret.Service": {
		"Collections": {Value: []dbus.ObjectPath{vaultCollection}},
	}}); err != nil {
		t.Fatal(err)
	}
	if reply, err := conn.RequestName("org.freedesktop.secrets", dbus.NameFlagDoNotQueue); err != nil || reply != dbus.RequestNameReplyPrimaryOwner {
		t.Fatal("cannot own org.freedesktop.secrets")
	}
}

func encryptV11(t *testing.T, password, host, value string) string {
	t.Helper()
	block, err := aes.NewCipher(derive([]byte(password), 1))
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(host))
	plain := append(sum[:], value...)
	pad := aes.BlockSize - len(plain)%aes.BlockSize
	plain = append(plain, bytes.Repeat([]byte{byte(pad)}, pad)...)
	encrypted := make([]byte, len(plain))
	cipher.NewCBCEncrypter(block, bytes.Repeat([]byte{' '}, aes.BlockSize)).CryptBlocks(encrypted, plain)
	return hex.EncodeToString(append([]byte("v11"), encrypted...))
}

func TestVaultCookieImport(t *testing.T) {
	const password = "fixture-vault-password"
	startVault(t, password)
	t.Setenv("PATH", t.TempDir())
	t.Setenv("TMPDIR", t.TempDir())
	profile := fixture(t, cookieRow(".example.com", "protected", "", 0, 0, encryptV11(t, password, ".example.com", "vault-value"), "", 1)+cookieRow(".example.com", "legacy", "", 0, 0, "7631301bb654833fa6f8a731528db92d657dc37c87544a81ba7875d0681273543b4e4f7b5b18867f692e8d2c834d527eb993ef", "", 1))
	dst := &captureDestination{}
	result, err := Import(t.Context(), profile, []string{"example.com"}, dst)
	if err != nil {
		t.Fatalf("import failed: %v", err)
	}
	values := map[string]string{}
	for _, c := range dst.cookies {
		values[c.Name] = c.Value
	}
	if result.Sites[0].Imported != 2 || values["protected"] != "vault-value" || len(result.Sites[0].Skipped) != 0 {
		t.Fatalf("wrong result %+v, cookies %v", result, values)
	}
	assertEmpty(t, os.Getenv("TMPDIR"))
}
