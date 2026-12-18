package cookieimport

import (
	"errors"
	"testing"
)

func TestMixedProfile(t *testing.T) {
	profile := fixture(t, cookieRow(".example.com", "protected", "", 0, 0, "76313101010101010101010101010101010101", "", 1)+cookieRow(".example.com", "legacy", "", 0, 0, "7631301bb654833fa6f8a731528db92d657dc37c87544a81ba7875d0681273543b4e4f7b5b18867f692e8d2c834d527eb993ef", "", 1))
	t.Setenv("PATH", t.TempDir())
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "unix:path="+t.TempDir()+"/no-bus")
	dst := &captureDestination{}
	result, err := Import(t.Context(), profile, []string{"example.com"}, dst)
	if !errors.Is(err, ErrLinuxKeyring) || len(dst.cookies) != 1 || dst.cookies[0].Name != "legacy" || result.Sites[0].Imported != 1 || result.Sites[0].Skipped["Linux keyring unsupported"] != 1 {
		t.Fatalf("wrong mixed result %+v, %v", result, err)
	}
}
