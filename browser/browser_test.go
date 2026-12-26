package browser

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/cdproto/browser"
	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/target"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/remote"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/plori-ai/plori-device/devicewire"
)

type chromeFixture struct {
	dir    string
	cmd    *exec.Cmd
	ctx    context.Context
	cancel context.CancelFunc
	alloc  context.CancelFunc
}

func startChrome(t *testing.T, dir string) *chromeFixture {
	t.Helper()
	bin := os.Getenv("PLORI_TEST_CHROME_BINARY")
	if bin == "" {
		t.Skip("set PLORI_TEST_CHROME_BINARY to a Chrome or Chromium executable (and install xvfb-run on Linux) to run this")
	}
	name, args := bin, []string{"--no-sandbox", "--disable-gpu", "--no-first-run", "--no-default-browser-check", "--disable-background-timer-throttling", "--disable-backgrounding-occluded-windows", "--disable-renderer-backgrounding", "--remote-debugging-port=0", "--user-data-dir=" + dir, "data:text/html,ExistingOne<title>LoadedOne</title>", "data:text/html,ExistingTwo<title>LoadedTwo</title>"}
	if linuxFixture {
		if _, err := exec.LookPath("xvfb-run"); err != nil {
			t.Fatalf("xvfb-run unavailable: %v", err)
		}
		name, args = "xvfb-run", append([]string{"-a", bin}, args...)
	}
	cmd := exec.Command(name, args...)
	configureFixture(cmd)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	f := &chromeFixture{dir: dir, cmd: cmd}
	t.Cleanup(func() { f.stop() })
	var lines []string
	for i := 0; i < 200; i++ {
		b, _ := os.ReadFile(filepath.Join(dir, "DevToolsActivePort"))
		lines = strings.Split(strings.TrimSpace(string(b)), "\n")
		if len(lines) == 2 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if len(lines) != 2 {
		t.Fatal("Chromium port file missing")
	}
	a, ac := remote.NewAllocator(context.Background(), "ws://127.0.0.1:"+lines[0]+lines[1])
	f.alloc = ac
	f.ctx, f.cancel = chromedp.NewContext(a)
	if _, err := chromedp.CallBrowser(f.ctx, browser.GetVersion, cdp.Empty{}); err != nil {
		t.Fatal(err)
	}
	return f
}
func (f *chromeFixture) stop() {
	if f.cancel != nil {
		f.cancel()
		f.cancel = nil
	}
	if f.alloc != nil {
		f.alloc()
		f.alloc = nil
	}
	if f.cmd != nil {
		killFixture(f.cmd)
		_ = f.cmd.Wait()
		f.cmd = nil
	}
}
func (f *chromeFixture) targets(t *testing.T) map[target.ID]*target.Info {
	t.Helper()
	r, err := chromedp.CallBrowser(f.ctx, target.GetTargets, target.GetTargetsParams{})
	if err != nil {
		t.Fatal(err)
	}
	out := map[target.ID]*target.Info{}
	for _, x := range r.TargetInfos {
		if x.Type == "page" {
			out[x.TargetID] = x
		}
	}
	return out
}
func waitFor(t *testing.T, fn func() bool) {
	t.Helper()
	end := time.Now().Add(10 * time.Second)
	for time.Now().Before(end) {
		if fn() {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatal("timed out waiting for condition")
}
func client(t *testing.T, s *Server) *mcp.ClientSession {
	t.Helper()
	a, b := mcp.NewInMemoryTransports()
	if _, err := s.MCP().Connect(context.Background(), b, nil); err != nil {
		t.Fatal(err)
	}
	c, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).Connect(context.Background(), a, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}
func call(t *testing.T, c *mcp.ClientSession, name string, args map[string]any) (string, bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	r, err := c.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	if len(r.Content) != 1 {
		t.Fatalf("%s content: %#v", name, r.Content)
	}
	txt, ok := r.Content[0].(*mcp.TextContent)
	if !ok {
		t.Fatalf("%s content: %#v", name, r.Content)
	}
	return txt.Text, r.IsError
}
func good(t *testing.T, c *mcp.ClientSession, name string, args map[string]any) string {
	t.Helper()
	text, bad := call(t, c, name, args)
	if bad {
		t.Fatalf("%s: %s", name, text)
	}
	return text
}
func newServer(t *testing.T, dir string) *Server {
	t.Helper()
	s := New(Options{UserDataDir: dir, AllowLocal: true})
	s.Start(context.Background())
	t.Cleanup(s.Close)
	waitFor(t, func() bool { return s.State() == Connected })
	return s
}

type pageDescription struct {
	URL, Title, Text string
	Elements         []struct{ Value, Role string }
}

func describe(t *testing.T, c *mcp.ClientSession) pageDescription {
	t.Helper()
	var page pageDescription
	if err := json.Unmarshal([]byte(good(t, c, "browser_describe", map[string]any{})), &page); err != nil {
		t.Fatal(err)
	}
	return page
}

func TestDeviceBrowserRefusesPageScripts(t *testing.T) {
	c := client(t, New(Options{}))
	list, err := c.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range list.Tools {
		if tool.Name == "browser_evaluate" {
			t.Error("browser_evaluate advertised")
		}
	}
	_, err = c.CallTool(t.Context(), &mcp.CallToolParams{Name: "browser_evaluate", Arguments: map[string]any{"expression": "1+2"}})
	if err == nil || !strings.Contains(err.Error(), `unknown tool "browser_evaluate"`) {
		t.Fatalf("expected unknown tool, got %v", err)
	}
	for _, tc := range []struct {
		name string
		args map[string]any
	}{
		{"browser_describe", map[string]any{"expression": "1+2"}},
		{"browser_settle", map[string]any{"selector": "body"}},
		{"browser_press_key", map[string]any{"selector": "body", "key": "Enter"}},
	} {
		text, failed := call(t, c, tc.name, tc.args)
		if !failed || !strings.Contains(text, "validating") {
			t.Errorf("%s accepted invalid arguments: %q", tc.name, text)
		}
	}
	if text, failed := call(t, c, "browser_press_key", map[string]any{"key": "Tab", "selector": `[data-plori-el="0"]`}); !failed || !strings.Contains(text, "press only Enter") {
		t.Errorf("browser_press_key accepted Tab: %q", text)
	}
}

func TestDeviceBrowserReadPageContract(t *testing.T) {
	c := client(t, New(Options{}))
	const tool = "browser_read_page"
	for _, format := range []string{"markdown", "text", "html", "links"} {
		t.Run(format, func(t *testing.T) {
			text, failed := call(t, c, tool, map[string]any{
				"url": "http://127.0.0.1/", "format": format, "wait_for": "main", "timeout_seconds": 120,
			})
			if !failed || text != "Error: Private or local addresses are not allowed. Ask the person to open the address in their own browser" {
				t.Fatalf("private destination: %q (isError=%t)", text, failed)
			}
		})
	}
	for _, tc := range []struct {
		name string
		args map[string]any
	}{
		{"missing url", map[string]any{"format": "text"}},
		{"missing format", map[string]any{"url": "https://example.test"}},
		{"unknown format", map[string]any{"url": "https://example.test", "format": "json"}},
		{"script argument", map[string]any{"url": "https://example.test", "format": "text", "eval": "1+2"}},
		{"zero timeout", map[string]any{"url": "https://example.test", "format": "text", "timeout_seconds": 0}},
		{"timeout above limit", map[string]any{"url": "https://example.test", "format": "text", "timeout_seconds": 121}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			text, failed := call(t, c, tool, tc.args)
			if !failed || !strings.Contains(text, "validating") {
				t.Fatalf("invalid arguments: %q (isError=%t)", text, failed)
			}
		})
	}
}

func TestBrowserIntegration(t *testing.T) {
	dir := t.TempDir()
	f := startChrome(t, dir)
	var before map[target.ID]*target.Info
	waitFor(t, func() bool {
		before = f.targets(t)
		loaded := map[string]bool{}
		for _, p := range before {
			if !p.Attached && strings.HasPrefix(p.URL, "data:text/html,Existing") {
				loaded[p.Title] = true
			}
		}
		return len(before) == 2 && loaded["LoadedOne"] && loaded["LoadedTwo"]
	})
	monitorCtx, stopMonitor := context.WithCancel(context.Background())
	monitorDone := make(chan error, 1)
	go func() {
		ticker := time.NewTicker(5 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-monitorCtx.Done():
				monitorDone <- nil
				return
			case <-ticker.C:
			}
			targets, err := chromedp.CallBrowser(f.ctx, target.GetTargets, target.GetTargetsParams{})
			if err != nil {
				monitorDone <- err
				return
			}
			seen := map[target.ID]bool{}
			for _, info := range targets.TargetInfos {
				if old, ok := before[info.TargetID]; ok {
					seen[info.TargetID] = true
					if info.Attached || info.URL != old.URL {
						monitorDone <- fmt.Errorf("existing target %s changed from URL %q (attached %t) to %q (attached %t)", info.TargetID, old.URL, old.Attached, info.URL, info.Attached)
						return
					}
				}
			}
			if len(seen) != len(before) {
				monitorDone <- fmt.Errorf("existing target disappeared")
				return
			}
		}
	}()
	defer func() {
		stopMonitor()
		if err := <-monitorDone; err != nil {
			t.Error(err)
		}
	}()
	s := newServer(t, dir)
	c := client(t, s)
	site := httptest.NewServer(http.FileServer(http.Dir("testdata")))
	defer site.Close()
	t.Run("contract", func(t *testing.T) {
		args := map[string]any{}
		if got := good(t, c, "browser_network_requests", args); got != "No network requests recorded." {
			t.Fatal(got)
		}
		if got := good(t, c, "browser_console_messages", args); got != "No console messages." {
			t.Fatal(got)
		}
		pageURL := site.URL + "/page.html"
		if got := good(t, c, "browser_navigate", map[string]any{"url": pageURL}); got != "Navigated to "+pageURL+" — \"Contract page\"" {
			t.Fatal(got)
		}
		if st := describe(t, c); st.Title != "Contract page" || len(st.Elements) != 4 {
			t.Fatalf("description: %+v", st)
		}
		const name = `[data-plori-el="0"]`
		const color = `[data-plori-el="1"]`
		const link = `[data-plori-el="3"]`
		for _, missing := range []string{"browser_click", "browser_fill"} {
			const sel = `[data-plori-el="9"]`
			args := map[string]any{"selector": sel}
			if missing == "browser_fill" {
				args["value"] = "x"
			}
			text, failed := call(t, c, missing, args)
			if !failed || text != "Error: Element not found: "+sel {
				t.Fatalf("missing element: %s %v", text, failed)
			}
		}
		if got := good(t, c, "browser_fill", map[string]any{"selector": name, "value": "Ada"}); got != "Filled '"+name+"' with value" {
			t.Fatalf("fill result: %q", got)
		}
		if got := good(t, c, "browser_select_option", map[string]any{"selector": color, "value": "g"}); got != "Selected 'g' in '"+color+"'" {
			t.Fatalf("select result: %q", got)
		}
		if st := describe(t, c); st.Elements[0].Value != "Ada" || st.Elements[1].Value != "g" {
			t.Fatalf("values: %+v", st)
		}
		var download struct{ Href, URL, Type string }
		raw := good(t, c, "browser_download_info", map[string]any{"selector": link})
		if err := json.Unmarshal([]byte(raw), &download); err != nil || download.Href != site.URL+"/next.html" || download.URL != pageURL || download.Type != "text/html" {
			t.Fatalf("download info: %s", raw)
		}
		list := good(t, c, "browser_network_requests", args)
		if !strings.Contains(list, "[200] GET "+site.URL+"/data.json (8B)") || strings.Contains(list, "?") {
			t.Fatalf("requests: %s", list)
		}
		if got := good(t, c, "browser_console_messages", args); got != "[log]\n[error]" {
			t.Fatalf("console: %s", got)
		}
		if got := good(t, c, "browser_click", map[string]any{"selector": link}); got != "Clicked '"+link+"'" {
			t.Fatalf("click result: %q", got)
		}
		if st := describe(t, c); st.URL != site.URL+"/next.html" {
			t.Fatalf("click: %+v", st)
		}
		if got := good(t, c, "browser_back", args); got != "Back to "+pageURL {
			t.Fatal(got)
		}
		if st := describe(t, c); st.URL != pageURL {
			t.Fatalf("back: %+v", st)
		}
		if got := good(t, c, "browser_close", args); got != "All browser tabs closed." {
			t.Fatal(got)
		}
	})
	t.Run("read-page", func(t *testing.T) {
		site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprint(w, `<h2>Read operation</h2><input type="hidden" value="private-fixture"><script>
window.addEventListener('load', () => setTimeout(() => {
  const main = document.createElement('main');
  main.innerHTML = '<p>Loaded after navigation</p><a href="/next">Next</a>';
  document.body.append(main);
}, 250));
</script>`)
		}))
		defer site.Close()
		for _, tc := range []struct {
			format string
			want   []string
		}{
			{"markdown", []string{"## Read operation", "Loaded after navigation", "[Next](<" + site.URL + "/next>)"}},
			{"text", []string{"Read operation", "Loaded after navigation", "Next"}},
			{"html", []string{"<h2>Read operation</h2>", `<main><p>Loaded after navigation</p><a href="/next">Next</a></main>`}},
			{"links", []string{site.URL + "/next"}},
		} {
			t.Run(tc.format, func(t *testing.T) {
				got := good(t, c, "browser_read_page", map[string]any{
					"url": site.URL + "/?format=" + tc.format, "format": tc.format, "wait_for": "main", "timeout_seconds": 5,
				})
				for _, part := range tc.want {
					if !strings.Contains(got, part) {
						t.Errorf("read page = %q, want %q", got, part)
					}
				}
				if strings.Contains(got, "private-fixture") || strings.Contains(got, "<script") {
					t.Errorf("read page returned hidden input or script: %q", got)
				}
			})
		}
		t.Run("wait-for-missing", func(t *testing.T) {
			start := time.Now()
			text, failed := call(t, c, "browser_read_page", map[string]any{
				"url": site.URL + "/?wait=missing", "format": "text", "wait_for": "#never", "timeout_seconds": 1,
			})
			if !failed || text != "Error: Could not find the requested element before reading the page" {
				t.Fatalf("missing wait_for element: %q (isError=%t)", text, failed)
			}
			if elapsed := time.Since(start); elapsed > 5*time.Second {
				t.Fatalf("missing wait_for element took %s with a 1 s timeout", elapsed)
			}
			if got := good(t, c, "browser_read_page", map[string]any{"url": site.URL + "/?after=missing", "format": "text", "wait_for": "main"}); !strings.Contains(got, "Loaded after navigation") {
				t.Fatalf("read after a missing element = %q", got)
			}
		})
		good(t, c, "browser_close", nil)
	})
	t.Run("owned-tabs", func(t *testing.T) {
		c1 := client(t, s)
		c2 := client(t, s)
		good(t, c1, "browser_describe", map[string]any{})
		first := f.targets(t)
		var firstID target.ID
		for id := range first {
			if _, ok := before[id]; !ok {
				firstID = id
			}
		}
		if firstID == "" {
			t.Fatal("first session tab missing")
		}
		good(t, c2, "browser_describe", map[string]any{})
		waitFor(t, func() bool { return len(f.targets(t)) == len(before)+2 })
		during := f.targets(t)
		for id, info := range before {
			got := during[id]
			if got == nil || got.URL != info.URL || got.Attached {
				t.Fatalf("existing target modified or attached: %#v", got)
			}
		}
		_ = c1.Close()
		waitFor(t, func() bool { return len(f.targets(t)) == len(before)+1 })
		if f.targets(t)[firstID] != nil {
			t.Fatal("closed session tab remains")
		}
		good(t, c2, "browser_describe", map[string]any{})
		for _, info := range before {
			text, bad := call(t, c2, "browser_click", map[string]any{"selector": `[data-plori-el="9"]`})
			if !bad || strings.Contains(text, info.URL) {
				t.Fatalf("existing URL in tool error: %s", text)
			}
			text, _ = call(t, c2, "browser_describe", map[string]any{})
			if strings.Contains(text, info.URL) {
				t.Fatalf("existing URL in tool result: %s", text)
			}
		}
		s.Close()
		waitFor(t, func() bool { return len(f.targets(t)) == len(before) })
		after := f.targets(t)
		for id, info := range before {
			if after[id] == nil || after[id].URL != info.URL || after[id].Attached {
				t.Fatalf("existing tab changed: %#v", after[id])
			}
		}
	})
}

func TestFormAndPrivateAddresses(t *testing.T) {
	f := startChrome(t, t.TempDir())
	s := newServer(t, f.dir)
	c := client(t, s)
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `<!doctype html><style>body{height:300vh}</style><form><input id="name" aria-autocomplete="list"><button>submit</button></form><div role="option">Ada</div><details><summary onclick="document.title='clicked'">Delivery</summary><p>Next Thursday</p></details><script>let count=0;const e=document.querySelector('#name');let stored='';Object.defineProperty(e,'value',{get(){return stored},set(v){stored='trap:'+v}});e.addEventListener('input',()=>{stored=Object.getOwnPropertyDescriptor(HTMLInputElement.prototype,'value').get.call(e)});document.querySelector('form').addEventListener('submit',e=>{e.preventDefault();document.title='submits:'+ ++count});addEventListener('scroll',()=>{if(scrollY>0)document.title='scrolled'})</script>`)
	}))
	defer site.Close()
	good(t, c, "browser_navigate", map[string]any{"url": site.URL})
	const field = `[data-plori-el="0"]`
	describe(t, c)
	good(t, c, "browser_fill", map[string]any{"selector": field, "value": "Ada"})
	if st := describe(t, c); st.Elements[0].Value != "Ada" {
		t.Fatalf("controlled input: %+v", st)
	}
	var reading struct {
		Ready, Key string
		Combo      bool
		Options    int
	}
	raw := good(t, c, "browser_settle", map[string]any{"selector": field})
	if err := json.Unmarshal([]byte(raw), &reading); err != nil || reading.Ready != "complete" || reading.Key == "" || !reading.Combo || reading.Options != 1 {
		t.Fatalf("settle: %s", raw)
	}
	const summary = `[data-plori-el="3"]`
	if st := describe(t, c); len(st.Elements) != 4 || st.Elements[3].Role != "disclosure" {
		t.Fatalf("closed disclosure: %+v", st)
	}
	if text, bad := call(t, c, "browser_expand", map[string]any{"selector": field}); !bad {
		t.Fatalf("expanded a field: %s", text)
	}
	good(t, c, "browser_expand", map[string]any{"selector": summary})
	if st := describe(t, c); !strings.Contains(st.Text, "Next Thursday") || st.Title == "clicked" || st.Elements[3].Role == "disclosure" {
		t.Fatalf("expanded disclosure: %+v", st)
	}
	if got := good(t, c, "browser_press_key", map[string]any{"selector": field, "key": "Enter"}); got != "Pressed key 'Enter'" {
		t.Fatal(got)
	}
	if st := describe(t, c); st.Title != "submits:1" {
		t.Fatalf("Enter submission: %+v", st)
	}
	good(t, c, "browser_scroll", map[string]any{})
	waitFor(t, func() bool { return describe(t, c).Title == "scrolled" })
	s.allowLocal = false
	initial := describe(t, c).URL
	for _, group := range []struct {
		want string
		urls []string
	}{
		{"Error: Private or local addresses are not allowed. Ask the person to open the address in their own browser", []string{"http://127.0.0.1:9/", "http://127.1/", "http://2130706433/", "http://0x7f000001/", "http://0177.0.0.1/", "http://localhost/", "http://foo.localhost/", "http://10.1.2.3/", "http://169.254.1.1/", "http://100.64.0.1/", "http://[::ffff:100.64.0.1]/", "http://0.0.0.0/", "http://[::1]/", "http://[fc00::1]/"}},
		{"Error: URL must use http or https and have a host", []string{"file:///etc/passwd", "chrome://settings", "javascript:1", "data:text/html,x"}},
	} {
		for _, raw := range group.urls {
			text, bad := call(t, c, "browser_navigate", map[string]any{"url": raw})
			if !bad || text != group.want {
				t.Errorf("%s returned %q isError=%v, want %q", raw, text, bad, group.want)
			}
		}
	}
	if got := describe(t, c).URL; got != initial {
		t.Fatalf("refused navigation changed page: %s", got)
	}
}
func TestChromeRestart(t *testing.T) {
	dir := t.TempDir()
	s := New(Options{UserDataDir: dir, AllowLocal: true})
	s.Start(context.Background())
	t.Cleanup(s.Close)
	c := client(t, s)
	text, bad := call(t, c, "browser_describe", map[string]any{})
	if !bad || !strings.Contains(text, "not running") {
		t.Fatalf("Chrome absent: %q error=%v", text, bad)
	}
	changed := s.Changes()
	f := startChrome(t, dir)
	select {
	case <-changed:
	case <-time.After(10 * time.Second):
		t.Fatal("attach state change was not signaled")
	}
	waitFor(t, func() bool { return s.State() == Connected })
	good(t, c, "browser_describe", map[string]any{})
	changed = s.Changes()
	f.stop()
	select {
	case <-changed:
	case <-time.After(10 * time.Second):
		t.Fatal("state change was not signaled")
	}
	waitFor(t, func() bool { return s.State() != Connected })
	for _, row := range []struct {
		name string
		args map[string]any
	}{
		{"browser_describe", map[string]any{}}, {"browser_navigate", map[string]any{"url": "https://example.com"}},
		{"browser_back", map[string]any{}}, {"browser_click", map[string]any{"selector": `[data-plori-el="0"]`}},
		{"browser_fill", map[string]any{"selector": `[data-plori-el="0"]`, "value": "v"}}, {"browser_select_option", map[string]any{"selector": `[data-plori-el="0"]`, "value": "v"}},
		{"browser_press_key", map[string]any{"key": "Enter", "selector": `[data-plori-el="0"]`}}, {"browser_network_requests", map[string]any{}},
		{"browser_console_messages", map[string]any{}}, {"browser_close", map[string]any{}},
	} {
		start := time.Now()
		text, bad := call(t, c, row.name, row.args)
		if !bad || !strings.Contains(text, "Chrome") || time.Since(start) > 40*time.Second {
			t.Fatalf("%s with Chrome down: %q error=%v duration=%s", row.name, text, bad, time.Since(start))
		}
	}
	if err := os.Remove(filepath.Join(dir, "DevToolsActivePort")); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	f2 := startChrome(t, dir)
	_ = f2
	waitFor(t, func() bool { return s.State() == Connected })
	if got := describe(t, c).URL; got != "about:blank" {
		t.Fatal(got)
	}
}

func TestDownloadInfoReadsControl(t *testing.T) {
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = fmt.Fprint(w, `<title>Checkout</title><p>Outside the dialog</p><div role=dialog><h2>Send invoice</h2>
			<p style="display:none">hidden words</p><label for=to>Recipient</label><input id=to data-plori-el=1 value="typed-address" autofocus>
			<textarea id=note data-plori-el=2 aria-label=Note>typed-note</textarea><div id=body data-plori-el=3 contenteditable aria-label=Message>typed-body</div>
			<p>Total $92.40</p><button id=send><span id=inner data-plori-el=4>Send now</span></button><input id=ok data-plori-el=5 type=submit value=Confirm>
			<a id=terms data-plori-el=6 href="/terms?token=secret">Terms</a></div>`)
	}))
	defer site.Close()
	dir := t.TempDir()
	startChrome(t, dir)
	c := client(t, newServer(t, dir))
	good(t, c, "browser_navigate", map[string]any{"url": site.URL})
	read := func(sel string) (page struct {
		devicewire.BrowserPage
		Missing bool
	}) {
		t.Helper()
		raw := good(t, c, "browser_download_info", map[string]any{"selector": sel})
		if err := json.Unmarshal([]byte(raw), &page); err != nil {
			t.Fatal(err)
		}
		for _, word := range []string{"typed-", "hidden words", "secret", "Outside"} {
			if strings.Contains(page.Context+page.Control.Label+page.Control.Href, word) {
				t.Errorf("%s: read %+v", sel, page)
			}
		}
		return page
	}
	for sel, want := range map[string]devicewire.BrowserControl{
		`[data-plori-el="4"]`:      {Role: "button", Label: "Send now"},
		`[data-plori-el="5"]`:      {Role: "input:submit", Label: "Confirm"},
		`[data-plori-el="1"]`:      {Role: "input:text", Label: "Recipient"},
		`[data-plori-el="2"]`:      {Role: "textarea", Label: "Note"},
		`[data-plori-el="3"]`:      {Role: "div", Label: "Message"},
		`[data-plori-el="6"]`:      {Role: "link", Label: "Terms", Href: site.URL + "/terms"},
		devicewire.SelectorFocused: {Role: "input:text", Label: "Recipient"},
	} {
		got := read(sel)
		if got.Control != want || got.Missing || got.Title != "Checkout" || !strings.Contains(got.Context, "Send invoice") || !strings.Contains(got.Context, "Total $92.40") {
			t.Errorf("%s = %+v", sel, got)
		}
	}
	if got := read(`[data-plori-el="9"]`); !got.Missing || got.Control != (devicewire.BrowserControl{}) {
		t.Errorf("missing control = %+v", got)
	}
}
