package cookieimport

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/storage"
	"github.com/chromedp/chromedp"
)

func TestDecrypt(t *testing.T) {
	for _, tc := range []struct {
		password string
		rounds   int
		vector   string
		want     string
	}{
		{"made-up-key", 1003, "76313040244a13f9d8caf432728cd1abf5eca397c50cd7986f4f1deb69ccffc10b6990d0800344f3d8eb26bdc100d5e8c43819", "hello-mac"},
		{"peanuts", 1, "7631301bb654833fa6f8a731528db92d657dc37c87544a81ba7875d0681273543b4e4f7b5b18867f692e8d2c834d527eb993ef", "hello-linux"},
	} {
		data, _ := hex.DecodeString(tc.vector)
		got, err := decrypt(data, derive([]byte(tc.password), tc.rounds), ".example.com", 24)
		if err != nil || string(got) != tc.want {
			t.Fatalf("decrypt failed: %v", err)
		}
		if _, err = decrypt(data, derive([]byte(tc.password), tc.rounds), "example.com", 24); err == nil {
			t.Fatal("accepted wrong host")
		}
		if _, err = decrypt(data, derive([]byte("wrong"), tc.rounds), ".example.com", 24); err == nil {
			t.Fatal("accepted wrong key")
		}
	}
}
func TestMatches(t *testing.T) {
	for _, tc := range []struct {
		host string
		want bool
	}{{"github.com", true}, {".sub.github.com", true}, {"notgithub.com", false}, {"github.com.evil.example", false}} {
		if got := matches(tc.host, "github.com"); got != tc.want {
			t.Fatalf("%s: %v", tc.host, got)
		}
	}
}
func TestSensitive(t *testing.T) {
	for _, tc := range []struct{ name, want string }{
		{"chase.com", "bank"}, {"gmail.com", "email"}, {"okta.com", "sign-in"},
		{"1password.com", "password manager"}, {"my.1passwordservices.com", "password manager"},
		{"vault.bitwarden.eu", "password manager"}, {"irs.gov", "government"},
		{"example.gov.uk", "government"}, {"example.bank", "bank"}, {"example.com", ""},
	} {
		if got := category(tc.name); got != tc.want || sensitive(tc.name) != (tc.want != "") {
			t.Errorf("%s: category %q, want %q", tc.name, got, tc.want)
		}
	}
}
func FuzzDecrypt(f *testing.F) {
	f.Add([]byte("v10data"), []byte("password"), "example.com", 24)
	f.Fuzz(func(t *testing.T, b, k []byte, host string, version int) { _, _ = decrypt(b, k, host, version) })
}
func FuzzParser(f *testing.F) {
	f.Add([]byte("A1|42\n"))
	f.Fuzz(func(t *testing.T, b []byte) { _, _ = parse(b, 2) })
}

type rejectDestination struct{ secret string }

func (d rejectDestination) SetCookies(context.Context, []*network.CookieParam) error {
	return errors.New(d.secret)
}

func TestChromiumImport(t *testing.T) {
	bin := os.Getenv("PLORI_TEST_CHROME_BINARY")
	if bin == "" {
		t.Skip("PLORI_TEST_CHROME_BINARY is unset")
	}
	if runtime.GOOS == "darwin" && os.Getenv("PLORI_TEST_KEYCHAIN") != "1" {
		t.Skip("on macOS the import reads Chrome Safe Storage from the Keychain; set PLORI_TEST_KEYCHAIN=1 to run it")
	}
	const secret = "private-test-cookie-value-4381"
	logs := &lockedLog{}
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/set" {
			http.SetCookie(w, &http.Cookie{Name: "login", Value: secret, Path: "/", HttpOnly: true, Secure: true, Expires: time.Now().Add(time.Hour)})
			w.Header().Add("Set-Cookie", "partitioned=partition-test; Path=/; Secure; SameSite=None; Partitioned; Max-Age=3600")
			return
		}
		if c, err := r.Cookie("login"); err == nil && c.Value == secret {
			fmt.Fprint(w, "signed in")
		} else {
			fmt.Fprint(w, "signed out")
		}
	}))
	defer server.Close()
	port := strings.TrimPrefix(server.URL, "https://127.0.0.1:")
	start := func(dir string) (context.Context, context.CancelFunc, context.CancelFunc) {
		opts := append([]chromedp.ExecAllocatorOption{}, chromedp.DefaultExecAllocatorOptions[:]...)
		opts = append(opts, chromedp.ExecPath(bin), chromedp.UserDataDir(dir), chromedp.Flag("no-sandbox", true), chromedp.Flag("password-store", "basic"), chromedp.Flag("host-resolver-rules", "MAP *.test 127.0.0.1"), chromedp.Flag("no-proxy-server", true), chromedp.Flag("ignore-certificate-errors", true))
		alloc, stop := chromedp.NewExecAllocator(context.Background(), opts...)
		ctx, cancel := chromedp.NewContext(alloc, chromedp.WithLogf(logs.print), chromedp.WithErrorf(logs.print))
		return ctx, cancel, stop
	}
	sourceDir := t.TempDir()
	ctx, cancel, stop := start(sourceDir)
	for _, site := range []string{"first.test", "second.test"} {
		if err := chromedp.Do(ctx, chromedp.Navigate("https://"+site+":"+port+"/set")); err != nil {
			cancel()
			stop()
			t.Fatal(err)
		}
	}
	if err := chromedp.Cancel(ctx); err != nil {
		t.Fatal(err)
	}
	cancel()
	stop()
	before := fingerprint(t, sourceDir)
	profile := Profile{Directory: filepath.Join(sourceDir, "Default")}
	sites, e := Sites(profile)
	if e != nil {
		t.Fatal(e)
	}
	if len(sites) != 2 || sites[0].Name != "first.test" || sites[1].Name != "second.test" {
		t.Fatalf("sites: %+v", sites)
	}
	destDir := t.TempDir()
	dst, dcancel, dstop := start(destDir)
	defer dstop()
	defer dcancel()
	if e = chromedp.Do(dst, chromedp.Navigate("about:blank")); e != nil {
		t.Fatal(e)
	}
	target := chromedp.FromContext(dst).Target
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	result, e := Import(context.Background(), profile, []string{"first.test"}, CDPDestination{Session: target})
	if e != nil {
		t.Fatal(e)
	}
	if result.Sites[0].Imported != 2 {
		t.Fatalf("result: %+v", result)
	}
	cookies, e := chromedp.CallBrowser(dst, storage.GetCookies, storage.GetCookiesParams{})
	if e != nil {
		t.Fatal("cannot inspect destination cookies")
	}
	var login, partition bool
	for _, c := range cookies.Cookies {
		if c.Name == "login" && c.Domain == "first.test" && c.Secure && c.HTTPOnly && c.Expires > 0 {
			login = true
		}
		if c.Name == "partitioned" && c.PartitionKey != nil && c.PartitionKey.TopLevelSite == "https://first.test" {
			partition = true
		}
		if c.Domain == "second.test" {
			t.Fatal("unselected cookie imported")
		}
	}
	if !login || !partition {
		t.Fatal("secure or partitioned cookie attributes lost")
	}

	for _, tc := range []struct{ site, want string }{{"first.test", "signed in"}, {"second.test", "signed out"}} {
		if e = chromedp.Do(dst, chromedp.Navigate("https://"+tc.site+":"+port+"/")); e != nil {
			t.Fatal(e)
		}
		got, e := chromedp.Run(dst, chromedp.Evaluate[string]("document.body.innerText"))
		if e != nil || got != tc.want {
			t.Fatalf("%s: %q %v", tc.site, got, e)
		}
	}
	after := fingerprint(t, sourceDir)
	if !reflect.DeepEqual(before, after) {
		t.Fatal("source profile changed")
	}
	entries, e := os.ReadDir(tmp)
	if e != nil || len(entries) != 0 {
		t.Fatal("temporary copy remains")
	}
	_, e = Import(context.Background(), profile, []string{"first.test"}, rejectDestination{secret})
	if e == nil || strings.Contains(e.Error(), secret) {
		t.Fatal("destination error leaked value")
	}
	if logs.contains(secret) {
		t.Fatal("product logging exposed cookie value")
	}
}

func fingerprint(t *testing.T, root string) map[string][32]byte {
	t.Helper()
	result := map[string][32]byte{}
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !entry.Type().IsRegular() {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		result[rel] = sha256.Sum256(data)
		return nil
	})
	if err != nil {
		t.Fatal("cannot fingerprint test profile")
	}
	return result
}

type lockedLog struct {
	mu   sync.Mutex
	data strings.Builder
}

func (l *lockedLog) print(format string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	fmt.Fprintf(&l.data, format, args...)
}
func (l *lockedLog) contains(s string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.Contains(l.data.String(), s)
}
func TestDebugLoggingExposesCookieValues(t *testing.T) {
	bin := os.Getenv("PLORI_TEST_CHROME_BINARY")
	if bin == "" {
		t.Skip("PLORI_TEST_CHROME_BINARY is unset")
	}
	const secret = "private-debug-cookie-value-9827"
	opts := append([]chromedp.ExecAllocatorOption{}, chromedp.DefaultExecAllocatorOptions[:]...)
	opts = append(opts, chromedp.ExecPath(bin), chromedp.UserDataDir(t.TempDir()), chromedp.Flag("no-sandbox", true), chromedp.Flag("password-store", "basic"))
	alloc, stop := chromedp.NewExecAllocator(context.Background(), opts...)
	defer stop()
	logs := &lockedLog{}
	ctx, cancel := chromedp.NewContext(alloc, chromedp.WithDebugf(logs.print))
	defer cancel()
	if err := chromedp.Do(ctx, chromedp.Navigate("about:blank")); err != nil {
		t.Fatal("browser start failed")
	}
	dest := CDPDestination{Session: chromedp.FromContext(ctx).Target}
	if err := dest.SetCookies(context.Background(), []*network.CookieParam{{Name: "test", Value: secret, Domain: "example.test", Path: "/"}}); err != nil {
		t.Fatal("cookie write failed")
	}
	if !logs.contains(secret) {
		t.Fatal("debug logger did not record the cookie value")
	}
}
