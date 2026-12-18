package cookieimport

import (
	"errors"
	"testing"
)

func TestImportUnavailable(t *testing.T) {
	if _, err := Profiles("chrome"); !errors.Is(err, ErrUnsupported) {
		t.Fatal(err)
	}
	if _, err := Sites(Profile{Directory: t.TempDir()}); !errors.Is(err, ErrUnsupported) {
		t.Fatal(err)
	}
	if _, err := Import(t.Context(), Profile{Directory: t.TempDir()}, []string{"example.org"}, CDPDestination{}); !errors.Is(err, ErrUnsupported) {
		t.Fatal(err)
	}
}
