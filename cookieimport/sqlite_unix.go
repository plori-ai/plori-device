//go:build darwin || linux

package cookieimport

import (
	"database/sql"
	"net/url"

	_ "modernc.org/sqlite"
)

func openSnapshot(path string) (*sql.DB, error) {
	uri := url.URL{Scheme: "file", Path: path, RawQuery: "mode=ro"}
	return sql.Open("sqlite", uri.String())
}
