package browser

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	cdpbrowser "github.com/chromedp/cdproto/browser"
	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/storage"
	"github.com/chromedp/cdproto/target"
)

func managedServer(t *testing.T, dir string) *Server {
	t.Helper()
	return managedServerWithOptions(t, Options{ProfileDir: dir, AllowLocal: true})
}
func managedServerWithOptions(t *testing.T, opts Options) *Server {
	t.Helper()
	bin := os.Getenv("PLORI_TEST_CHROME_BINARY")
	if bin == "" {
		t.Skip("set PLORI_TEST_CHROME_BINARY to run Chromium tests")
	}
	opts.ChromeExecutable = bin
	s := New(opts)
	s.testChromeArgs = []string{"--no-sandbox"}
	s.Start(context.Background())
	t.Cleanup(s.Close)
	return s
}
func TestManagedLifecycle(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "profile")
	s := managedServer(t, dir)
	if s.State() != Idle || s.process != nil {
		t.Fatal("Chrome started before use")
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		_, err := r.Cookie("saved")
		if err == nil {
			fmt.Fprint(w, "saved session")
			return
		}
		http.SetCookie(w, &http.Cookie{Name: "saved", Value: "yes", MaxAge: 3600})
		fmt.Fprint(w, `<!doctype html><script>document.title=[innerWidth>0 && innerHeight>0, navigator.webdriver].join(",")</script>`)
	})
	site := httptest.NewServer(mux)
	defer site.Close()
	session, err := s.Session(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	personal, err := cdp.Call(t.Context(), session, target.CreateTarget, target.CreateTargetParams{URL: "about:blank"})
	if err != nil {
		t.Fatal(err)
	}
	personalWindow, err := cdp.Call(t.Context(), session, cdpbrowser.GetWindowForTarget, cdpbrowser.GetWindowForTargetParams{TargetID: personal.TargetID})
	if err != nil {
		t.Fatal(err)
	}
	c := client(t, s)
	good(t, c, "browser_navigate", map[string]any{"url": site.URL})
	if st := describe(t, c); st.Title != "true,false" {
		t.Fatalf("viewport present, navigator.webdriver = %q", st.Title)
	}
	pages, err := cdp.Call(t.Context(), session, target.GetTargets, target.GetTargetsParams{})
	if err != nil {
		t.Fatal(err)
	}
	var agentPage target.ID
	for _, p := range pages.TargetInfos {
		if p.Type == "page" && p.URL == site.URL+"/" {
			agentPage = p.TargetID
		}
	}
	if agentPage == "" {
		t.Fatal("agent page missing")
	}
	window, err := cdp.Call(t.Context(), session, cdpbrowser.GetWindowForTarget, cdpbrowser.GetWindowForTargetParams{TargetID: agentPage})
	if err != nil {
		t.Fatal(err)
	}
	if window.WindowID == personalWindow.WindowID {
		t.Fatal("agent page opened in the person's window")
	}

	if s.process == nil || s.State() != Connected {
		t.Fatal("Chrome did not start")
	}
	want := []string{"--user-data-dir=" + dir, fmt.Sprintf("--remote-debugging-port=%d", readIdentityPort(t, dir)), "--no-first-run", "--no-default-browser-check", "--no-startup-window", "--disable-background-timer-throttling", "--disable-backgrounding-occluded-windows", "--disable-renderer-backgrounding", "--no-sandbox"}
	if strings.Join(s.process.cmd.Args[1:], "\x00") != strings.Join(want, "\x00") {
		t.Fatalf("arguments: %q", s.process.cmd.Args)
	}
	s.Close()
	s2 := managedServer(t, dir)
	c2 := client(t, s2)
	good(t, c2, "browser_navigate", map[string]any{"url": site.URL})
	if v := describe(t, c2).Text; v != "saved session" {
		t.Fatalf("cookie: %q", v)
	}
	p := s2.process
	if err := p.cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	<-p.done
	waitFor(t, func() bool { return s2.State() != Connected })
	good(t, c2, "browser_navigate", map[string]any{"url": site.URL})
	if s2.process == p {
		t.Fatal("Chrome was not restarted")
	}
	p = s2.process
	mux.HandleFunc("/crash", func(w http.ResponseWriter, r *http.Request) {
		if err := p.cmd.Process.Kill(); err != nil {
			t.Errorf("kill Chrome during navigation: %v", err)
		}
	})
	text, failed := call(t, c2, "browser_navigate", map[string]any{"url": site.URL + "/crash"})
	if !failed || text != "Error: Chrome closed and the tab was lost; try again to open a new tab" {
		t.Fatalf("navigation interrupted by Chrome exit: %q (isError=%v)", text, failed)
	}
	<-p.done
	waitFor(t, func() bool { return s2.State() != Connected })
	good(t, c2, "browser_describe", map[string]any{})
}

func TestManagedSites(t *testing.T) {
	s := managedServer(t, t.TempDir())
	ctx := t.Context()
	sites, err := s.Sites(ctx)
	if err != nil || len(sites) != 0 {
		t.Fatalf("fresh profile sites = %v, err = %v", sites, err)
	}
	session, err := s.Session(ctx)
	if err != nil {
		t.Fatal(err)
	}
	targets, err := cdp.Call(ctx, session, target.GetTargets, target.GetTargetsParams{})
	if err != nil {
		t.Fatal(err)
	}
	for _, info := range targets.TargetInfos {
		if info.Type == "page" {
			t.Fatal("listing sites opened a startup page")
		}
	}
	cookies := []*network.CookieParam{
		{Name: "login", Value: "one", Domain: ".example.co.uk", Path: "/", Secure: true, HTTPOnly: true},
		{Name: "__Host-login", Value: "two", Domain: "www.example.co.uk", Path: "/", Secure: true},
		{Name: "login", Value: "three", Domain: "api.example.co.uk", Path: "/account", Secure: true,
			PartitionKey: &network.CookiePartitionKey{TopLevelSite: "https://notexample.co.uk", HasCrossSiteAncestor: true}},
		{Name: "login", Value: "keep", Domain: "notexample.co.uk", Path: "/", Secure: true},
	}
	if _, err := cdp.Call(ctx, session, storage.SetCookies, storage.SetCookiesParams{Cookies: cookies}); err != nil {
		t.Fatal(err)
	}
	baseline, err := cdp.Call(ctx, session, storage.GetCookies, storage.GetCookiesParams{})
	if err != nil || len(baseline.Cookies) != len(cookies) {
		t.Fatalf("set %d cookies, read %d, err = %v", len(cookies), len(baseline.Cookies), err)
	}
	sites, err = s.Sites(ctx)
	if err != nil || !slices.Equal(sites, []string{"example.co.uk", "notexample.co.uk"}) {
		t.Fatalf("sites before removal = %v, err = %v", sites, err)
	}
	if err := s.RemoveSite(ctx, "example.co.uk"); err != nil {
		t.Fatal(err)
	}
	sites, err = s.Sites(ctx)
	if err != nil || !slices.Equal(sites, []string{"notexample.co.uk"}) {
		t.Fatalf("sites after removal = %v, err = %v", sites, err)
	}
	if err := s.OpenWindow(ctx); err != nil {
		t.Fatal(err)
	}
	targets, err = cdp.Call(ctx, session, target.GetTargets, target.GetTargetsParams{})
	if err != nil {
		t.Fatal(err)
	}
	var opened target.ID
	for _, info := range targets.TargetInfos {
		if info.Type == "page" {
			opened = info.TargetID
		}
	}
	if opened == "" {
		t.Fatal("OpenWindow opened no page")
	}
	window, err := cdp.Call(ctx, session, cdpbrowser.GetWindowForTarget, cdpbrowser.GetWindowForTargetParams{TargetID: opened})
	if err != nil || window.Bounds.WindowState == cdpbrowser.WindowStateMinimized {
		t.Fatalf("person's window state = %v, err = %v", window.Bounds.WindowState, err)
	}
}
func TestManagedStalePortAndReuse(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "DevToolsActivePort"), []byte("1\n/devtools/browser/stale"), 0600); err != nil {
		t.Fatal(err)
	}
	s := managedServer(t, dir)
	c := client(t, s)
	good(t, c, "browser_describe", map[string]any{})
	if runtime.GOOS == "linux" && countChrome(t, dir) != 1 {
		t.Fatalf("expected one Chrome process, got %d", countChrome(t, dir))
	}
	s2 := managedServer(t, dir)
	c2 := client(t, s2)
	good(t, c2, "browser_describe", map[string]any{})
	if runtime.GOOS == "linux" && countChrome(t, dir) != 1 {
		t.Fatalf("Chrome process count: %d", countChrome(t, dir))
	}
	if s2.process != nil {
		t.Fatal("did not reuse Chrome")
	}
	s2.Close()
	good(t, c, "browser_describe", map[string]any{})
}

// Linux packages install google-chrome as a script that runs the real binary,
// so the Chrome process executable differs from the configured path.
func TestManagedChromeThroughWrapperScript(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the wrapper script is a Linux package layout")
	}
	bin := os.Getenv("PLORI_TEST_CHROME_BINARY")
	if bin == "" {
		t.Skip("set PLORI_TEST_CHROME_BINARY to run Chromium tests")
	}
	wrapper := filepath.Join(t.TempDir(), "google-chrome")
	if err := os.WriteFile(wrapper, []byte("#!/bin/bash\nexec -a \"$0\" '"+bin+"' \"$@\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PLORI_TEST_CHROME_BINARY", wrapper)
	dir := t.TempDir()
	s := managedServerWithOptions(t, Options{ProfileDir: dir})
	good(t, client(t, s), "browser_describe", map[string]any{})
	s2 := managedServerWithOptions(t, Options{ProfileDir: dir})
	good(t, client(t, s2), "browser_describe", map[string]any{})
	if s2.process != nil {
		t.Fatal("did not reuse Chrome")
	}
}
func TestManagedChromeMissing(t *testing.T) {
	s := New(Options{ProfileDir: t.TempDir(), ChromeExecutable: filepath.Join(t.TempDir(), "missing-chrome")})
	s.Start(context.Background())
	defer s.Close()
	c := client(t, s)
	text, bad := call(t, c, "browser_describe", map[string]any{})
	if !bad || !strings.Contains(text, "Chrome is not installed") || s.State() != ChromeNotInstalled {
		t.Fatalf("%q %v %s", text, bad, s.State())
	}
}

func countChrome(t *testing.T, dir string) int {
	t.Helper()
	entries, err := os.ReadDir("/proc")
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, entry := range entries {
		b, err := os.ReadFile(filepath.Join("/proc", entry.Name(), "cmdline"))
		if err != nil {
			continue
		}
		line := strings.ReplaceAll(string(b), "\x00", " ")
		if strings.HasPrefix(line, os.Getenv("PLORI_TEST_CHROME_BINARY")+" ") && strings.Contains(line, "--user-data-dir="+dir+" ") && !strings.Contains(line, " --type=") {
			count++
		}
	}
	return count
}

func readIdentityPort(t *testing.T, dir string) int {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, "PloriChrome.json"))
	if err != nil {
		t.Fatal(err)
	}
	var id chromeIdentity
	if err := json.Unmarshal(b, &id); err != nil {
		t.Fatal(err)
	}
	return id.Port
}

func TestManagedRejectsForeignListener(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("listener ownership fixture requires Linux")
	}
	var requests atomic.Int64
	foreign := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { requests.Add(1); fmt.Fprint(w, `{}`) }))
	defer foreign.Close()
	_, portText, err := net.SplitHostPort(foreign.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(portText)
	if err != nil {
		t.Fatal(err)
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	s := managedServer(t, dir)
	if err := s.saveIdentity(chromeIdentity{PID: os.Getpid(), Port: port, Executable: executable}); err != nil {
		t.Fatal(err)
	}
	c := client(t, s)
	good(t, c, "browser_describe", map[string]any{})
	if requests.Load() != 0 {
		t.Fatalf("foreign listener received %d requests", requests.Load())
	}
	if s.process == nil {
		t.Fatal("foreign listener was reused")
	}
}

func TestManagedSessionNoDebugLogger(t *testing.T) {
	s := managedServer(t, t.TempDir())
	session, err := s.Session(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	field := reflect.ValueOf(session).Elem().FieldByName("dbgf")
	if !field.IsValid() || !field.IsNil() {
		t.Fatal("managed browser has a debug logger")
	}
	again, err := s.Session(context.Background())
	if err != nil || again != session {
		t.Fatalf("session was not reused: %v", err)
	}
}
