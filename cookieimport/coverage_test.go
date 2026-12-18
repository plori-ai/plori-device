//go:build !windows

package cookieimport

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/cdproto/network"
)

func TestProfiles(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	root := profileRoot(home)
	if err := os.MkdirAll(root, 0700); err != nil {
		t.Fatal(err)
	}
	data := `{"profile":{"last_used":"Profile 2","info_cache":{"Default":{"name":"Personal"},"Profile 2":{"name":"Work","user_name":"w@example.com"},"../other":{"name":"Invalid"}}}}`
	if err := os.WriteFile(filepath.Join(root, "Local State"), []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	got, err := Profiles("chrome")
	if err != nil {
		t.Fatal(err)
	}
	want := []Profile{{Name: "Personal", Directory: filepath.Join(root, "Default"), ID: "Default"}, {Name: "Work", Directory: filepath.Join(root, "Profile 2"), ID: "Profile 2", Account: "w@example.com", LastUsed: true}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("unexpected profiles: %+v", got)
	}
	if _, err = Profiles("firefox"); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("unsupported browser: %v", err)
	}
}
func TestRegistrableDomains(t *testing.T) {
	for _, tc := range []struct{ host, want string }{{".shop.example.co.uk", "example.co.uk"}, {"alice.github.io", "alice.github.io"}, {"127.0.0.1", "127.0.0.1"}, {"localhost", "localhost"}, {"co.uk", "co.uk"}} {
		if got := SiteKey(tc.host); got != tc.want {
			t.Fatalf("%s: got %s", tc.host, got)
		}
	}
}

type captureDestination struct {
	cookies   []*network.CookieParam
	failAfter int
	failure   error
}

func (d *captureDestination) SetCookies(_ context.Context, c []*network.CookieParam) error {
	if d.failure != nil && len(d.cookies) >= d.failAfter {
		return d.failure
	}
	d.cookies = append(d.cookies, c...)
	return nil
}
func fixture(t *testing.T, rows string) Profile {
	t.Helper()
	dir := t.TempDir()
	schema := `CREATE TABLE meta(key TEXT,value TEXT); INSERT INTO meta VALUES('version','24'); CREATE TABLE cookies(host_key TEXT,name TEXT,value TEXT,encrypted_value BLOB,path TEXT,expires_utc INTEGER,is_secure INTEGER,is_httponly INTEGER,samesite INTEGER,has_expires INTEGER,top_frame_site_key TEXT,has_cross_site_ancestor INTEGER,source_scheme INTEGER,source_port INTEGER); ` + rows
	db, err := sql.Open("sqlite", filepath.Join(dir, "Cookies"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.ExecContext(t.Context(), schema); err != nil {
		t.Fatal("create fixture failed")
	}
	return Profile{Directory: dir}
}

func TestSnapshotReadOnly(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	profile := fixture(t, "")
	tmp := filepath.Join(t.TempDir(), "copy ?#%")
	if err := os.Mkdir(tmp, 0700); err != nil {
		t.Fatal(err)
	}
	tmp, err := filepath.EvalSymlinks(tmp)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMPDIR", tmp)
	err = database(t.Context(), profile, func(db *sql.DB) error {
		var seq int
		var name, path string
		if err := db.QueryRow("PRAGMA database_list").Scan(&seq, &name, &path); err != nil {
			return err
		}
		rel, err := filepath.Rel(tmp, path)
		if err != nil || !filepath.IsLocal(rel) || filepath.Base(path) != "Cookies" {
			t.Fatal("reader opened a file outside the snapshot")
		}
		if _, err := db.Exec("CREATE TABLE unexpected(id INTEGER)"); err == nil {
			t.Fatal("snapshot accepted writes")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	assertEmpty(t, tmp)
}

func cookieRow(host, name, value string, expires int64, hasExpires int, encrypted, partition string, secure int) string {
	return fmt.Sprintf("INSERT INTO cookies VALUES('%s','%s','%s',X'%s','/',%d,%d,1,2,%d,'%s',1,2,443);", host, name, value, encrypted, expires, secure, hasExpires, partition)
}
func assertEmpty(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 0 {
		t.Fatal("private copy remains")
	}
}
func fixtureKey(_ context.Context, prefix string) ([]byte, error) {
	if prefix == "v11" {
		return nil, ErrLinuxKeyring
	}
	return []byte("fixture-key-1234"), nil
}

func TestAttributesAndPartialResults(t *testing.T) {
	const secret = "private-fixture-value"
	future := (time.Now().Unix() + 3600 + 11644473600) * 1000000
	past := (time.Now().Unix() - 3600 + 11644473600) * 1000000
	profile := fixture(t, cookieRow(".example.co.uk", "session", secret, 0, 0, "", "", 1)+cookieRow("sub.example.co.uk", "partition", secret, future, 1, "", "https://example.co.uk", 1)+cookieRow("example.co.uk", "expired", secret, past, 1, "", "", 1)+cookieRow("example.co.uk", "bad", "", future, 1, "76313001010101010101010101010101010101", "", 1)+cookieRow("other.co.uk", "other", secret, future, 1, "", "", 1))
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	dst := &captureDestination{}
	sites, err := Sites(profile)
	if err != nil {
		t.Fatal(err)
	}
	if len(sites) != 2 || sites[0].Name != "example.co.uk" || sites[0].Count != 4 || sites[1].Name != "other.co.uk" {
		t.Fatalf("wrong grouping: %+v", sites)
	}
	result, err := importWithKey(t.Context(), profile, []string{"example.co.uk"}, dst, fixtureKey)
	if err != nil {
		t.Fatal(err)
	}
	if len(dst.cookies) != 2 || result.Sites[0].Imported != 2 || result.Sites[0].Skipped["expired"] != 1 || result.Sites[0].Skipped["could not decrypt"] != 1 {
		t.Fatalf("wrong counts: %+v", result)
	}
	session, part := dst.cookies[0], dst.cookies[1]
	if session.Name != "session" || session.Expires != 0 || !session.Secure || !session.HTTPOnly || session.SameSite != network.CookieSameSiteStrict || session.SourcePort != 443 || session.SourceScheme != network.CookieSourceSchemeSecure {
		t.Fatal("session attributes lost")
	}
	if part.Name != "partition" || part.Expires == 0 || part.PartitionKey == nil || part.PartitionKey.TopLevelSite != "https://example.co.uk" || !part.PartitionKey.HasCrossSiteAncestor {
		t.Fatal("partition attributes lost")
	}
	assertEmpty(t, tmp)
	fail := &captureDestination{failAfter: 2, failure: errors.New(secret)}
	result, err = importWithKey(t.Context(), profile, []string{"example.co.uk", "other.co.uk"}, fail, fixtureKey)
	if err == nil || strings.Contains(err.Error(), secret) || result.Sites[0].Imported != 2 || result.Sites[0].Skipped["expired"] != 1 || result.Sites[0].Skipped["could not decrypt"] != 1 || result.Sites[1].Imported != 0 || result.Sites[1].Skipped["destination error"] != 1 {
		t.Fatalf("partial result or privacy: %+v %v", result, err)
	}
	assertEmpty(t, tmp)
}
func TestImportFailurePrivacyAndCleanup(t *testing.T) {
	const secret = "private-fixture-value"
	future := (time.Now().Unix() + 3600 + 11644473600) * 1000000
	encrypted := fixture(t, cookieRow("example.com", "encrypted", "", future, 1, "76313001010101010101010101010101010101", "", 1))
	unsupported := fixture(t, cookieRow("example.com", "encrypted", "", future, 1, "76313101010101010101010101010101010101", "", 1))
	corrupted := t.TempDir()
	if err := os.WriteFile(filepath.Join(corrupted, "Cookies"), []byte(secret), 0600); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name    string
		profile Profile
		load    keyLoader
		want    error
	}{
		{"denied key", encrypted, func(context.Context, string) ([]byte, error) { return nil, ErrKeyDenied }, ErrKeyDenied},
		{"keyring", unsupported, fixtureKey, ErrLinuxKeyring},
		{"corrupt snapshot", Profile{Directory: corrupted}, fixtureKey, ErrSnapshot},
		{"missing database", Profile{Directory: filepath.Join(t.TempDir(), "missing")}, fixtureKey, ErrSnapshot},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tmp := t.TempDir()
			t.Setenv("TMPDIR", tmp)
			result, err := importWithKey(context.Background(), tc.profile, []string{"example.com"}, &captureDestination{}, tc.load)
			if err == nil || strings.Contains(err.Error(), secret) || strings.Contains(fmt.Sprint(result), secret) {
				t.Fatal("failure or privacy contract")
			}
			if tc.want != nil && !errors.Is(err, tc.want) {
				t.Fatalf("wrong error: %v", err)
			}
			if tc.name == "keyring" && result.Sites[0].Skipped["Linux keyring unsupported"] != 1 {
				t.Fatal("missing skipped count")
			}
			assertEmpty(t, tmp)
		})
	}
}
func TestIPSite(t *testing.T) {
	for _, ip := range []string{"127.0.0.1", "::1"} {
		if net.ParseIP(ip) == nil || !validSite(ip) || SiteKey(ip) != ip {
			t.Fatal("IP site invalid")
		}
	}
}

func TestLiveLockedDatabaseCopy(t *testing.T) {
	future := (time.Now().Unix() + 3600 + 11644473600) * 1000000
	profile := fixture(t, cookieRow("example.com", "login", "secret", future, 1, "", "", 0))
	cmd := exec.Command("python3", "-u", "-c", `import sqlite3,sys,time
c=sqlite3.connect(sys.argv[1]); c.execute('BEGIN EXCLUSIVE'); c.execute("UPDATE cookies SET value='changed'"); print('ready',flush=True); sys.stdin.read(); c.rollback()`, filepath.Join(profile.Directory, "Cookies"))
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { in.Close(); cmd.Wait() }()
	ready := make([]byte, 6)
	if _, err = io.ReadFull(out, ready); err != nil || string(ready) != "ready\n" {
		t.Fatal("lock fixture failed")
	}
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	dst := &captureDestination{}
	_, err = Import(context.Background(), profile, []string{"example.com"}, dst)
	if err != nil && !errors.Is(err, ErrSnapshot) {
		t.Fatalf("unexpected locked-copy error: %v", err)
	}
	if err == nil && (len(dst.cookies) != 1 || dst.cookies[0].Value != "secret") {
		t.Fatal("locked snapshot inconsistent")
	}
	assertEmpty(t, tmp)
}
func TestPrivacyProcessOutput(t *testing.T) {
	if os.Getenv("PLORI_COOKIE_PRIVACY_CHILD") == "1" {
		return
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(executable, "-test.v", "-test.run=^(TestChromiumImport|TestAttributesAndPartialResults|TestImportFailurePrivacyAndCleanup|TestLiveLockedDatabaseCopy)$")
	cmd.Env = append(os.Environ(), "PLORI_COOKIE_PRIVACY_CHILD=1")
	output, err := cmd.CombinedOutput()
	for _, secret := range []string{"private-test-cookie-value-4381", "private-fixture-value"} {
		if strings.Contains(string(output), secret) {
			t.Fatal("process output exposed a cookie value")
		}
	}
	if err != nil {
		t.Fatal("privacy subprocess failed")
	}
}

func TestLiveWALCopy(t *testing.T) {
	future := (time.Now().Unix() + 3600 + 11644473600) * 1000000
	profile := fixture(t, cookieRow("example.com", "login", "old", future, 1, "", "", 0))
	cmd := exec.Command("python3", "-u", "-c", `import sqlite3,sys
c=sqlite3.connect(sys.argv[1]); c.execute('PRAGMA journal_mode=WAL'); c.execute('PRAGMA wal_autocheckpoint=0'); c.execute("UPDATE cookies SET value='committed'"); c.commit(); print('ready',flush=True); sys.stdin.read()`, filepath.Join(profile.Directory, "Cookies"))
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { in.Close(); cmd.Wait() }()
	ready := make([]byte, 6)
	if _, err = io.ReadFull(out, ready); err != nil || string(ready) != "ready\n" {
		t.Fatal("WAL fixture failed")
	}
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	dst := &captureDestination{}
	result, err := Import(context.Background(), profile, []string{"example.com"}, dst)
	if err != nil {
		t.Fatalf("WAL snapshot: %v", err)
	}
	if result.Sites[0].Imported != 1 || len(dst.cookies) != 1 || dst.cookies[0].Value != "committed" {
		t.Fatal("committed WAL value missing")
	}
	assertEmpty(t, tmp)
}

func TestUnreadableDatabaseIsTyped(t *testing.T) {
	dir := t.TempDir()
	if _, err := Sites(Profile{Directory: dir}); !errors.Is(err, ErrSnapshot) {
		t.Fatalf("missing database: %v", err)
	}
	path := filepath.Join(dir, "Cookies")
	if err := os.WriteFile(path, []byte("x"), 0); err != nil {
		t.Fatal(err)
	}
	if os.Geteuid() == 0 {
		t.Skip("root reads any file")
	}
	if _, err := Sites(Profile{Directory: dir}); !errors.Is(err, ErrNoAccess) {
		t.Fatalf("unreadable database: %v", err)
	}
}
