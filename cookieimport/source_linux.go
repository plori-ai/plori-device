package cookieimport

import (
	"context"
	"os"
	"path/filepath"

	secretservice "github.com/zalando/go-keyring/secret_service"
)

const importSupported = true
const accessMessage = "allow access to Chrome’s files or sign in to sites in Plori’s browser"

func profileRoot(home string) string {
	config := os.Getenv("XDG_CONFIG_HOME")
	if !filepath.IsAbs(config) {
		config = filepath.Join(home, ".config")
	}
	return filepath.Join(config, "google-chrome")
}
func key(_ context.Context, prefix string) ([]byte, error) {
	if prefix == "v11" {
		return vaultKey()
	}
	return derive([]byte("peanuts"), 1), nil
}

// vaultKey reads the password Chrome keeps in the Secret Service (libsecret schema
// chrome_libsecret_os_crypt_password_v2, attribute application=chrome). Unlocking the
// collection may show the desktop's unlock prompt.
func vaultKey() ([]byte, error) {
	svc, err := secretservice.NewSecretService()
	if err != nil {
		return nil, ErrLinuxKeyring
	}
	collection := svc.GetLoginCollection()
	if svc.Unlock(collection.Path()) != nil {
		return nil, ErrLinuxKeyring
	}
	items, err := svc.SearchItems(collection, map[string]string{"application": "chrome"})
	if err != nil || len(items) == 0 {
		return nil, ErrLinuxKeyring
	}
	session, err := svc.OpenSession()
	if err != nil {
		return nil, ErrLinuxKeyring
	}
	defer func() { _ = svc.Close(session) }()
	secret, err := svc.GetSecret(items[0], session.Path())
	if err != nil || len(secret.Value) == 0 {
		return nil, ErrLinuxKeyring
	}
	return derive(secret.Value, 1), nil
}
