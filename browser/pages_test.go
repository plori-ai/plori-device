package browser

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	cdpbrowser "github.com/chromedp/cdproto/browser"
	"github.com/chromedp/cdproto/target"
	"github.com/chromedp/chromedp"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/plori-ai/plori-device/core"
	"github.com/plori-ai/plori-device/devicewire"
)

// runClient connects an MCP client to s as the device core does for one run.
func runClient(t *testing.T, s *Server, run, thread string, ended <-chan struct{}) *mcp.ClientSession {
	t.Helper()
	a, b := mcp.NewInMemoryTransports()
	ctx := core.WithRunScope(context.Background(), core.RunScope{RunID: run, ThreadID: thread, Ended: ended})
	if _, err := s.MCP().Connect(ctx, b, nil); err != nil {
		t.Fatal(err)
	}
	c, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).Connect(context.Background(), a, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

func liveTargets(t *testing.T, s *Server) map[target.ID]*target.Info {
	t.Helper()
	s.mu.Lock()
	conn := s.conn
	s.mu.Unlock()
	live, err := s.liveTargets(conn)
	if err != nil {
		t.Fatal(err)
	}
	return live
}

func windowOf(t *testing.T, s *Server, id string) cdpbrowser.GetWindowForTargetResult {
	t.Helper()
	w, err := chromedp.CallBrowser(s.conn, cdpbrowser.GetWindowForTarget, cdpbrowser.GetWindowForTargetParams{TargetID: target.ID(id)})
	if err != nil {
		t.Fatal(err)
	}
	return w
}

// evalOn evaluates expr on a page through a CDP session of its own.
func evalOn[T any](t *testing.T, s *Server, id string, expr string) T {
	t.Helper()
	ctx, cancel := chromedp.NewContext(s.conn, chromedp.WithTargetID(target.ID(id)), chromedp.WithDetachOnCancel())
	defer cancel()
	v, err := chromedp.Run(ctx, chromedp.Evaluate[T](expr))
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func onlyPage(t *testing.T, s *Server, thread string) Page {
	t.Helper()
	for _, p := range s.Pages() {
		if p.ThreadID == thread {
			return p
		}
	}
	t.Fatalf("no page for thread %q in %+v", thread, s.Pages())
	return Page{}
}

func testSite(t *testing.T) *httptest.Server {
	var count atomic.Int64
	mux := http.NewServeMux()
	mux.HandleFunc("/a", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `<!doctype html><title>A</title><input id=q><button id=b onclick="document.title='clicked'">Go</button><script>fetch('/b')</script>`)
	})
	mux.HandleFunc("/b", func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, `<!doctype html><title>B</title><p>b</p>`) })
	mux.HandleFunc("/count", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `<!doctype html><title>count %d</title>`, count.Add(1))
	})
	mux.HandleFunc("/slow", func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(1500 * time.Millisecond):
		case <-r.Context().Done():
		}
		fmt.Fprint(w, `<!doctype html><title>slow</title>`)
	})
	mux.HandleFunc("/form", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `<!doctype html><title>form</title><body style="margin:0;height:3000px"><input id=q style="position:absolute;left:120px;top:1400px;width:200px;height:40px"><a id=popup target=_blank href="/b" style="position:absolute;left:10px;top:10px">open</a><a id=noopener target=_blank rel=noopener href="/count" style="position:absolute;left:10px;top:40px">open2</a></body>`)
	})
	site := httptest.NewServer(mux)
	t.Cleanup(site.Close)
	return site
}

func TestThreadPageAcrossRuns(t *testing.T) {
	s := managedServer(t, filepath.Join(t.TempDir(), "profile"))
	site := testSite(t)
	ctx := t.Context()
	ended := make(chan struct{})
	r1 := runClient(t, s, "r1", "T", ended)
	good(t, r1, "browser_navigate", map[string]any{"url": site.URL + "/a"})
	describe(t, r1)
	if err := s.OpenWindow(ctx); err != nil {
		t.Fatal(err)
	}
	var personal target.ID
	waitFor(t, func() bool {
		for id, info := range liveTargets(t, s) {
			if info.Type == "page" && strings.HasPrefix(info.URL, "chrome://newtab") {
				personal = id
			}
		}
		return personal != ""
	})
	first := onlyPage(t, s, "T")
	if !first.AgentActive || s.AgentTabs() != 1 {
		t.Fatalf("page while the run holds it: %+v, agent tabs %d", first, s.AgentTabs())
	}
	waitFor(t, func() bool { p := onlyPage(t, s, "T"); return p.URL == site.URL+"/a" && p.Title == "A" })
	window := windowOf(t, s, first.TargetID)
	if n := evalOn[float64](t, s, first.TargetID, `document.querySelectorAll('[data-plori-el]').length`); n == 0 {
		t.Fatal("describe left no element marks")
	}

	_ = r1.Close()
	waitFor(t, func() bool { return s.AgentTabs() == 0 && !onlyPage(t, s, "T").AgentActive })
	if live := liveTargets(t, s); live[target.ID(first.TargetID)] == nil {
		t.Fatal("the end of a run closed the conversation's page")
	}

	r2 := runClient(t, s, "r2", "T", ended)
	if got := good(t, r2, "browser_network_requests", map[string]any{}); got != devicewire.BrowserNoRequests {
		t.Fatalf("network requests of the previous run: %q", got)
	}
	if n := evalOn[float64](t, s, first.TargetID, `document.querySelectorAll('[data-plori-el]').length`); n != 0 {
		t.Fatalf("element marks of the previous run: %v", n)
	}
	if st := describe(t, r2); st.URL != site.URL+"/a" {
		t.Fatalf("second run sees %q", st.URL)
	}
	if p := onlyPage(t, s, "T"); p.TargetID != first.TargetID || windowOf(t, s, p.TargetID).WindowID != window.WindowID {
		t.Fatalf("second run got another page: %+v", p)
	}

	// The person navigates during the handoff; the next run sees that page.
	if err := s.Navigate(ctx, first.TargetID, NavURL, site.URL+"/form"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return onlyPage(t, s, "T").Title == "form" })
	r3 := runClient(t, s, "r3", "T", ended)
	if st := describe(t, r3); st.URL != site.URL+"/form" || onlyPage(t, s, "T").TargetID != first.TargetID {
		t.Fatalf("third run: %+v %+v", st, s.Pages())
	}
	// A late end of the earlier run's session does not detach the current run.
	_ = r2.Close()
	time.Sleep(200 * time.Millisecond)
	if !onlyPage(t, s, "T").AgentActive || s.AgentTabs() != 1 {
		t.Fatal("the end of the earlier run detached the current run")
	}
	if n := evalOn[float64](t, s, first.TargetID, `document.querySelectorAll('[data-plori-el]').length`); n == 0 {
		t.Fatal("the end of the earlier run cleared the current run's element marks")
	}

	r4 := runClient(t, s, "r4", "U", ended)
	good(t, r4, "browser_navigate", map[string]any{"url": site.URL + "/b"})
	other := onlyPage(t, s, "U")
	if other.TargetID == first.TargetID || windowOf(t, s, other.TargetID).WindowID == window.WindowID {
		t.Fatalf("second conversation shares the page: %+v", other)
	}

	threadless := runClient(t, s, "r5", "", ended)
	good(t, threadless, "browser_navigate", map[string]any{"url": site.URL + "/b"})
	own := onlyPage(t, s, "")
	if own.TargetID == first.TargetID || own.TargetID == other.TargetID {
		t.Fatal("a run without a thread used a conversation's page")
	}
	_ = threadless.Close()
	waitFor(t, func() bool { return liveTargets(t, s)[target.ID(own.TargetID)] == nil })

	if got := good(t, r4, "browser_close", map[string]any{}); got != "All browser tabs closed." {
		t.Fatal(got)
	}
	if liveTargets(t, s)[target.ID(other.TargetID)] != nil || len(s.Pages()) != 1 {
		t.Fatalf("explicit close left the page: %+v", s.Pages())
	}

	// Stop ends agent work on the device: every agent page closes, the person's window stays.
	close(ended)
	waitFor(t, func() bool { return len(s.Pages()) == 0 })
	live := liveTargets(t, s)
	if live[target.ID(first.TargetID)] != nil || live[personal] == nil {
		t.Fatalf("after Stop: agent page open %t, personal window open %t", live[target.ID(first.TargetID)] != nil, live[personal] != nil)
	}
	if s.PendingCloses() != 0 {
		t.Fatalf("pending closes: %d", s.PendingCloses())
	}
}

func TestThreadPageIdleExpiry(t *testing.T) {
	s := managedServer(t, filepath.Join(t.TempDir(), "profile"))
	s.idle = 600 * time.Millisecond
	site := testSite(t)
	ended := make(chan struct{})

	r1 := runClient(t, s, "r1", "idle", ended)
	good(t, r1, "browser_navigate", map[string]any{"url": site.URL + "/b"})
	id := onlyPage(t, s, "idle").TargetID
	_ = r1.Close()
	waitFor(t, func() bool { return liveTargets(t, s)[target.ID(id)] == nil })

	// A call longer than the idle interval keeps the page; the interval starts when it ends.
	r2 := runClient(t, s, "r2", "busy", ended)
	good(t, r2, "browser_navigate", map[string]any{"url": site.URL + "/b"})
	busy := onlyPage(t, s, "busy").TargetID
	good(t, r2, "browser_navigate", map[string]any{"url": site.URL + "/slow"})
	finished := time.Now()
	if liveTargets(t, s)[target.ID(busy)] == nil {
		t.Fatal("page closed during a call")
	}
	waitFor(t, func() bool { return liveTargets(t, s)[target.ID(busy)] == nil })
	if since := time.Since(finished); since < s.idle-100*time.Millisecond {
		t.Fatalf("page closed %s after the call", since)
	}

	// Person input counts as activity.
	r3 := runClient(t, s, "r3", "person", ended)
	good(t, r3, "browser_navigate", map[string]any{"url": site.URL + "/b"})
	person := onlyPage(t, s, "person").TargetID
	_ = r3.Close()
	for range 8 {
		time.Sleep(200 * time.Millisecond)
		if err := s.Input(t.Context(), person, ViewInput{Kind: InputMouseMove, X: 10, Y: 10}); err != nil {
			t.Fatalf("input after %d moves: %v", 0, err)
		}
	}
	if liveTargets(t, s)[target.ID(person)] == nil {
		t.Fatal("page closed while the person used it")
	}
	waitFor(t, func() bool { return liveTargets(t, s)[target.ID(person)] == nil })
}

func TestCloseClosesPagesTheAgentOpened(t *testing.T) {
	s := managedServer(t, filepath.Join(t.TempDir(), "profile"))
	site := testSite(t)
	c := runClient(t, s, "r1", "T", make(chan struct{}))
	good(t, c, "browser_navigate", map[string]any{"url": site.URL + "/form"})
	id := target.ID(onlyPage(t, s, "T").TargetID)
	st := describe(t, c)
	links := 0
	for i, el := range st.Elements {
		if el.Role == "link" {
			good(t, c, "browser_click", map[string]any{"selector": fmt.Sprintf(`[data-plori-el="%d"]`, i)})
			links++
		}
	}
	if links != 2 {
		t.Fatalf("browser_describe returned %d links, want 2", links)
	}
	var popup, noopener target.ID
	waitFor(t, func() bool {
		popup, noopener = "", ""
		for pid, info := range liveTargets(t, s) {
			if info.Type != "page" || pid == id {
				continue
			}
			switch info.URL {
			case site.URL + "/b":
				popup = pid
			case site.URL + "/count":
				noopener = pid
			}
		}
		return popup != "" && noopener != ""
	})
	good(t, c, "browser_close", map[string]any{})
	live := liveTargets(t, s)
	for _, pid := range []target.ID{id, popup, noopener} {
		if live[pid] != nil {
			t.Errorf("target %s (%s) stayed open", pid, live[pid].URL)
		}
	}
}

func TestSwitchOffClosesAgentPagesOnly(t *testing.T) {
	dir := t.TempDir()
	f := startChrome(t, dir)
	waitFor(t, func() bool { return len(f.targets(t)) == 2 })
	s := newServer(t, dir)
	site := testSite(t)
	c := runClient(t, s, "r1", "T", make(chan struct{}))
	good(t, c, "browser_navigate", map[string]any{"url": site.URL + "/b"})
	id := target.ID(onlyPage(t, s, "T").TargetID)
	_ = c.Close()
	waitFor(t, func() bool { return s.AgentTabs() == 0 })
	if f.targets(t)[id] == nil {
		t.Fatal("page closed at the end of the run")
	}
	s.Close()
	got := f.targets(t)
	if got[id] != nil || len(got) != 2 {
		t.Fatalf("after switch-off: %d pages, agent page open %t", len(got), got[id] != nil)
	}
}

func TestViewAPI(t *testing.T) {
	s := managedServer(t, filepath.Join(t.TempDir(), "profile"))
	site := testSite(t)
	ctx := t.Context()
	c := runClient(t, s, "r1", "T", make(chan struct{}))
	good(t, c, "browser_navigate", map[string]any{"url": site.URL + "/form"})
	id := onlyPage(t, s, "T").TargetID
	// Without a window manager (xvfb) Chrome can open the window in the normal state; ask for
	// minimized again and record what Chrome reports.
	_, _ = chromedp.CallBrowser(s.conn, cdpbrowser.SetWindowBounds, cdpbrowser.SetWindowBoundsParams{WindowID: windowOf(t, s, id).WindowID, Bounds: &cdpbrowser.Bounds{WindowState: cdpbrowser.WindowStateMinimized}})
	if b, err := chromedp.CallBrowser(s.conn, cdpbrowser.GetWindowBounds, cdpbrowser.GetWindowBoundsParams{WindowID: windowOf(t, s, id).WindowID}); err == nil {
		t.Logf("agent window state before watching: %s, visibility %s", b.Bounds.WindowState, evalOn[string](t, s, id, `document.visibilityState`))
	}

	t.Run("watch", func(t *testing.T) {
		type got struct {
			mu     sync.Mutex
			frames []ViewFrame
		}
		watch := func(ctx context.Context, w, h int, g *got) chan error {
			done := make(chan error, 1)
			go func() {
				done <- s.Watch(ctx, id, viewSize(w, h, 1), func(f ViewFrame) { g.mu.Lock(); g.frames = append(g.frames, f); g.mu.Unlock() })
			}()
			return done
		}
		count := func(g *got) int { g.mu.Lock(); defer g.mu.Unlock(); return len(g.frames) }
		small, large := &got{}, &got{}
		sctx, scancel := context.WithCancel(ctx)
		lctx, lcancel := context.WithCancel(ctx)
		sdone, ldone := watch(sctx, 320, 240, small), watch(lctx, 1280, 960, large)
		// A page repaints only when it changes; scroll it up and down to get frames.
		dy := 40.0
		nudge := func() { dy = -dy; _ = s.Input(ctx, id, ViewInput{Kind: InputWheel, X: 50, Y: 50, DY: dy}) }
		waitFor(t, func() bool { nudge(); return count(small) > 0 && count(large) > 0 })
		f := small.frames[0]
		if f.Width > 320 || f.Height > 240 || f.ViewportWidth <= 0 || f.ViewportHeight <= 0 || len(f.JPEG) == 0 {
			t.Fatalf("small frame %dx%d viewport %vx%v", f.Width, f.Height, f.ViewportWidth, f.ViewportHeight)
		}
		t.Logf("frames: small %dx%d, large %dx%d, viewport %vx%v", f.Width, f.Height, large.frames[0].Width, large.frames[0].Height, f.ViewportWidth, f.ViewportHeight)
		scancel()
		if err := <-sdone; !errors.Is(err, context.Canceled) {
			t.Fatalf("watch ended with %v", err)
		}
		before := count(large)
		waitFor(t, func() bool { nudge(); return count(large) > before })
		again := &got{}
		actx, acancel := context.WithCancel(ctx)
		adone := watch(actx, 320, 240, again)
		waitFor(t, func() bool { nudge(); return count(again) > 0 })
		acancel()
		lcancel()
		<-adone
		<-ldone
	})

	t.Run("action point", func(t *testing.T) {
		settleScroll(t, s, id)
		actions := s.Actions(ctx)
		st := describe(t, c)
		input := -1
		for i, e := range st.Elements {
			if e.Role == "input:text" {
				input = i
			}
		}
		if input < 0 {
			t.Fatalf("no text box in %+v", st.Elements)
		}
		good(t, c, "browser_click", map[string]any{"selector": fmt.Sprintf(`[data-plori-el="%d"]`, input)})
		var a Action
		select {
		case a = <-actions:
		case <-time.After(5 * time.Second):
			t.Fatal("no action")
		}
		rect := evalOn[[]float64](t, s, id, `(()=>{const r=document.querySelector('#q').getBoundingClientRect();return [r.left+r.width/2,r.top+r.height/2]})()`)
		if a.Kind != ActionClick || a.TargetID != id || math.Abs(a.X-rect[0]) > 1 || math.Abs(a.Y-rect[1]) > 1 {
			t.Fatalf("action %+v, element centre %v", a, rect)
		}
		t.Logf("action %v,%v element centre %v", a.X, a.Y, rect)

		evalOn[float64](t, s, id, `scrollTo(0, 0), 0`)
		good(t, c, "browser_fill", map[string]any{"selector": fmt.Sprintf(`[data-plori-el="%d"]`, input), "value": "x"})
		select {
		case a = <-actions:
		case <-time.After(5 * time.Second):
			t.Fatal("no fill action")
		}
		rect = evalOn[[]float64](t, s, id, `(()=>{const r=document.querySelector('#q').getBoundingClientRect();return [r.left+r.width/2,r.top+r.height/2]})()`)
		if a.Kind != ActionType || math.Abs(a.X-rect[0]) > 1 || math.Abs(a.Y-rect[1]) > 1 {
			t.Fatalf("fill action %+v, element centre %v", a, rect)
		}

		good(t, c, "browser_scroll", map[string]any{})
		select {
		case a = <-actions:
		case <-time.After(5 * time.Second):
			t.Fatal("no scroll action")
		}
		view := evalOn[[]float64](t, s, id, `[document.documentElement.clientWidth/2, document.documentElement.clientHeight/2]`)
		if a.Kind != ActionScroll || math.Abs(a.X-view[0]) > 1 || math.Abs(a.Y-view[1]) > 1 {
			t.Fatalf("scroll action %+v, viewport centre %v", a, view)
		}
	})

	t.Run("input", func(t *testing.T) {
		settleScroll(t, s, id)
		rect := evalOn[[]float64](t, s, id, `(()=>{const e=document.querySelector('#q');e.value='';document.activeElement.blur();e.scrollIntoView({block:'center',behavior:'instant'});const r=e.getBoundingClientRect();return [r.left+r.width/2,r.top+r.height/2]})()`)
		for _, in := range []ViewInput{
			{Kind: InputMouseMove, X: rect[0], Y: rect[1]},
			{Kind: InputMouseDown, X: rect[0], Y: rect[1], Button: "left", ClickCount: 1},
			{Kind: InputMouseUp, X: rect[0], Y: rect[1], Button: "left", ClickCount: 1},
			{Kind: InputInsertText, Text: "你好abc"},
		} {
			if err := s.Input(ctx, id, in); err != nil {
				t.Fatal(err)
			}
		}
		if v := evalOn[string](t, s, id, `document.querySelector('#q').value`); v != "你好abc" {
			t.Fatalf("value %q", v)
		}
		for _, in := range []ViewInput{
			{Kind: InputKeyDown, Key: "Backspace", Code: "Backspace"},
			{Kind: InputKeyUp, Key: "Backspace", Code: "Backspace"},
			{Kind: InputKeyDown, Key: "d", Code: "KeyD", Text: "d"},
			{Kind: InputKeyUp, Key: "d", Code: "KeyD"},
		} {
			if err := s.Input(ctx, id, in); err != nil {
				t.Fatal(err)
			}
		}
		if v := evalOn[string](t, s, id, `document.querySelector('#q').value`); v != "你好abd" {
			t.Fatalf("value after keys %q", v)
		}
	})

	t.Run("navigate", func(t *testing.T) {
		good(t, c, "browser_navigate", map[string]any{"url": site.URL + "/count"})
		waitFor(t, func() bool {
			p := onlyPage(t, s, "T")
			return p.URL == site.URL+"/count" && p.CanGoBack && !p.CanGoForward
		})
		first := onlyPage(t, s, "T").Title
		if err := s.Navigate(ctx, id, NavReload, ""); err != nil {
			t.Fatal(err)
		}
		waitFor(t, func() bool { return onlyPage(t, s, "T").Title != first })
		if err := s.Navigate(ctx, id, NavBack, ""); err != nil {
			t.Fatal(err)
		}
		waitFor(t, func() bool { p := onlyPage(t, s, "T"); return p.URL == site.URL+"/form" && p.CanGoForward })
		if err := s.Navigate(ctx, id, NavForward, ""); err != nil {
			t.Fatal(err)
		}
		waitFor(t, func() bool { return onlyPage(t, s, "T").URL == site.URL+"/count" })
		if err := s.Navigate(ctx, id, NavURL, "file:///etc/passwd"); err == nil {
			t.Fatal("navigated to a file URL")
		}
	})

	t.Run("show window", func(t *testing.T) {
		if err := s.ShowWindow(ctx, id); err != nil {
			t.Fatal(err)
		}
		b, err := chromedp.CallBrowser(s.conn, cdpbrowser.GetWindowBounds, cdpbrowser.GetWindowBoundsParams{WindowID: windowOf(t, s, id).WindowID})
		if err != nil {
			t.Fatal(err)
		}
		if b.Bounds.WindowState != cdpbrowser.WindowStateNormal {
			t.Fatalf("window state %s", b.Bounds.WindowState)
		}
	})

	if err := s.Input(ctx, "no-such-page", ViewInput{Kind: InputMouseMove}); err == nil {
		t.Fatal("input to an unknown page")
	}
}

func TestActionsNeverBlock(t *testing.T) {
	s := New(Options{})
	stalled, cancelStalled := context.WithCancel(t.Context())
	_ = s.Actions(stalled)
	readCtx, cancelRead := context.WithCancel(t.Context())
	reader := s.Actions(readCtx)
	done := make(chan struct{})
	go func() {
		for i := range 1000 {
			s.emitAction(Action{TargetID: "p", Kind: ActionClick, X: float64(i)})
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("a reader that does not read blocked the agent")
	}
	if a := <-reader; a.TargetID != "p" || a.At.IsZero() {
		t.Fatalf("action %+v", a)
	}
	cancelStalled()
	cancelRead()
	waitFor(t, func() bool {
		s.actionMu.Lock()
		defer s.actionMu.Unlock()
		return len(s.actionSubs) == 0
	})
	for range reader {
	}
}

func TestThreadPageSurvivesCDPReconnect(t *testing.T) {
	s := managedServer(t, filepath.Join(t.TempDir(), "profile"))
	site := testSite(t)
	ended := make(chan struct{})
	r1 := runClient(t, s, "r1", "T", ended)
	good(t, r1, "browser_navigate", map[string]any{"url": site.URL + "/b"})
	page := onlyPage(t, s, "T").TargetID
	threadless := runClient(t, s, "r2", "", ended)
	good(t, threadless, "browser_navigate", map[string]any{"url": site.URL + "/a"})
	own := onlyPage(t, s, "").TargetID
	pid := s.process.cmd.Process.Pid

	// Drop the CDP connection; Chrome keeps running.
	s.mu.Lock()
	s.connCancel()
	s.mu.Unlock()
	waitFor(t, func() bool { return s.State() != Connected })

	r3 := runClient(t, s, "r3", "T", ended)
	if st := describe(t, r3); st.URL != site.URL+"/b" {
		t.Fatalf("after reconnect the run sees %q", st.URL)
	}
	if s.process.cmd.Process.Pid != pid || onlyPage(t, s, "T").TargetID != page {
		t.Fatalf("reconnect opened another page or Chrome: %+v", s.Pages())
	}
	// The page of the run without a thread lost its owner and closes on the new connection.
	waitFor(t, func() bool { return liveTargets(t, s)[target.ID(own)] == nil && s.PendingCloses() == 0 })
}

func TestFailedCloseStaysPending(t *testing.T) {
	s := managedServer(t, filepath.Join(t.TempDir(), "profile"))
	site := testSite(t)
	c := runClient(t, s, "r1", "T", make(chan struct{}))
	good(t, c, "browser_navigate", map[string]any{"url": site.URL + "/b"})
	id := target.ID(onlyPage(t, s, "T").TargetID)

	// Chrome keeps running but the device has no CDP connection, so it cannot close the page.
	s.mu.Lock()
	s.connCancel()
	s.mu.Unlock()
	waitFor(t, func() bool { return s.State() != Connected })
	text, failed := call(t, c, "browser_close", map[string]any{})
	if !failed || s.PendingCloses() != 1 {
		t.Fatalf("close without a connection: %q failed=%t pending=%d", text, failed, s.PendingCloses())
	}
	if _, err := s.Session(t.Context()); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return s.PendingCloses() == 0 })
	if liveTargets(t, s)[id] != nil {
		t.Fatal("the pending close did not close the page")
	}
}

// settleScroll waits until a page stops scrolling, for example after a smooth scroll.
func settleScroll(t *testing.T, s *Server, id string) {
	t.Helper()
	last := -1.0
	waitFor(t, func() bool {
		time.Sleep(150 * time.Millisecond)
		y := evalOn[float64](t, s, id, `scrollY`)
		stable := y == last
		last = y
		return stable
	})
}

func viewSize(w, h int, scale float64) chan ViewSize {
	sizes := make(chan ViewSize, 1)
	sizes <- ViewSize{w, h, scale}
	return sizes
}

func TestScaledViewEditing(t *testing.T) {
	s := managedServer(t, filepath.Join(t.TempDir(), "profile"))
	s.testChromeArgs = append(s.testChromeArgs, "--force-device-scale-factor=1.5")
	site := testSite(t)
	c := runClient(t, s, "r1", "T", make(chan struct{}))
	good(t, c, "browser_navigate", map[string]any{"url": site.URL + "/form"})
	id := onlyPage(t, s, "T").TargetID
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	layout := func() []float64 { return evalOn[[]float64](t, s, id, `[innerWidth,innerHeight,devicePixelRatio]`) }
	window := layout()
	sizes := viewSize(400, 500, 1.5)
	frames := make(chan ViewFrame, 100)
	ended := make(chan error, 1)
	go func() { ended <- s.Watch(ctx, id, sizes, func(f ViewFrame) { frames <- f }) }()
	shows := func(want ViewSize) {
		t.Helper()
		w, h := float64(want.Width), float64(want.Height)
		for {
			select {
			case f := <-frames:
				// A frame sent while the page changes size can still show the old one.
				if f.ViewportWidth != w || f.ViewportHeight != h || float64(f.Width) != w*want.Scale || float64(f.Height) != h*want.Scale {
					continue
				}
				if got := layout(); !slices.Equal(got, []float64{w, h, want.Scale}) {
					t.Fatalf("page %v, want %+v", got, want)
				}
				return
			case <-time.After(10 * time.Second):
				t.Fatalf("no frame of %+v; page %v", want, layout())
			}
		}
	}
	shows(ViewSize{400, 500, 1.5})
	sizes <- ViewSize{620, 480, 1.5}
	shows(ViewSize{620, 480, 1.5})
	// A panel that reconnects can start its new watcher before the old one has ended.
	next, stopNext := context.WithCancel(t.Context())
	defer stopNext()
	nextEnded := make(chan error, 1)
	go func() {
		nextEnded <- s.Watch(next, id, viewSize(500, 450, 1.5), func(ViewFrame) {})
	}()
	waitFor(t, func() bool { return slices.Equal(layout(), []float64{500, 450, 1.5}) })
	cancel()
	<-ended
	if got := layout(); !slices.Equal(got, []float64{500, 450, 1.5}) {
		t.Fatalf("page after the old watcher ended: %v", got)
	}
	stopNext()
	if err := <-nextEnded; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return slices.Equal(layout(), window) })
	evalOn[bool](t, s, id, `(()=>{const i=document.querySelector("input");i.value="abc";i.focus();return true})()`)
	for _, in := range []ViewInput{{Kind: InputKeyDown, Key: "a", Modifiers: editModifier}, {Kind: InputKeyUp, Key: "a", Modifiers: editModifier}, {Kind: InputInsertText, Text: "x"}} {
		if err := s.Input(t.Context(), id, in); err != nil {
			t.Fatal(err)
		}
	}
	if got := evalOn[string](t, s, id, `document.querySelector("input").value`); got != "x" {
		t.Fatalf("edited value %q", got)
	}
}

func TestDesktopConversationPages(t *testing.T) {
	s := managedServer(t, filepath.Join(t.TempDir(), "profile"))
	site := testSite(t)
	c := new(core.Core)
	c.Register(devicewire.ServerBrowser, s.MCP())
	c.SetSettings(core.Settings{Browser: true})
	call := func(run, tool, args string) string {
		t.Helper()
		res, err := c.CallBrowser(t.Context(), run, run != "local-one", tool, json.RawMessage(args))
		if err != nil || res.IsError {
			t.Fatalf("%s: %v %+v", run, err, res)
		}
		return res.Content[0].(*mcp.TextContent).Text
	}
	for _, run := range []string{"local-one", "local-office:one"} {
		defer c.EndRun(run)
		call(run, devicewire.ToolBrowserNavigate, fmt.Sprintf(`{"url":%q}`, site.URL+"/a"))
	}
	remote := onlyPage(t, s, "local-office:one")
	if !remote.AgentActive || remote.TargetID == onlyPage(t, s, "local-one").TargetID {
		t.Fatal(s.Pages())
	}
	for _, input := range []ViewInput{{Kind: InputMouseDown, X: 25, Y: 16}, {Kind: InputMouseUp, X: 25, Y: 16}, {Kind: InputInsertText, Text: "orders"}} {
		if err := s.Input(t.Context(), remote.TargetID, input); err != nil {
			t.Fatal(err)
		}
	}
	c.ReleaseRun("local-office:one")
	shot, err := c.CallBrowser(t.Context(), "local-office:one", true, devicewire.ToolBrowserScreenshot, json.RawMessage("{}"))
	if err != nil || shot.IsError || len(shot.Content) != 1 {
		t.Fatalf("remote screenshot: %v %+v", err, shot)
	}
	if _, ok := shot.Content[0].(*mcp.ImageContent); !ok {
		t.Fatalf("remote screenshot: %T", shot.Content[0])
	}
	for _, run := range []string{"local-one", "local-office:one"} {
		text := call(run, devicewire.ToolBrowserDescribe, "{}")
		if strings.Contains(text, "orders") != (run == "local-office:one") {
			t.Fatalf("%s saw %s", run, text)
		}
	}
	c.EndRun("local-office:one")
	waitFor(t, func() bool { return len(s.Pages()) == 1 })
	onlyPage(t, s, "local-one")
}

func TestDesktopBrowserInterruptedCall(t *testing.T) {
	s := managedServer(t, filepath.Join(t.TempDir(), "profile"))
	started := make(chan struct{})
	finish := make(chan struct{})
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/wait" {
			close(started)
			<-finish
		}
		fmt.Fprint(w, "<title>orders</title>")
	}))
	defer site.Close()
	defer close(finish)
	c := new(core.Core)
	c.Register(devicewire.ServerBrowser, s.MCP())
	c.SetSettings(core.Settings{Browser: true})
	const run = "local-office:one"
	defer c.EndRun(run)
	navigate := func(ctx context.Context, path string) error {
		reply, err := c.CallBrowser(ctx, run, true, devicewire.ToolBrowserNavigate, json.RawMessage(fmt.Sprintf(`{"url":%q}`, site.URL+path)))
		if err == nil && reply.IsError {
			return fmt.Errorf("navigation: %v", reply.Content)
		}
		return err
	}
	if err := navigate(t.Context(), "/"); err != nil {
		t.Fatal(err)
	}
	id := onlyPage(t, s, run).TargetID
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- navigate(ctx, "/wait") }()
	select {
	case <-started:
		cancel()
	case <-time.After(5 * time.Second):
		t.Fatal("no pending navigation")
	}
	if err := <-done; err == nil {
		t.Fatal("interrupted navigation succeeded")
	}
	if err := navigate(t.Context(), "/"); err != nil {
		t.Fatal(err)
	}
	if got := onlyPage(t, s, run).TargetID; got != id {
		t.Fatal("interrupted call replaced the page")
	}
}
