//go:build !darwin && !linux

package cookieimport

import (
	"context"
	"database/sql"
)

const importSupported = false
const accessMessage = "Sign in to sites in Plori’s browser."

func profileRoot(string) string                   { return "" }
func key(context.Context, string) ([]byte, error) { return nil, ErrUnsupported }

func openSnapshot(string) (*sql.DB, error) { return nil, ErrUnsupported }
