package browser

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/cdproto/target"
	"github.com/chromedp/chromedp"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/plori-ai/plori-device/core"
)

// BrowserConversationIdle is how long a conversation's page stays open after its last page
// operation or person input.
const BrowserConversationIdle = 15 * time.Minute

// closeWait bounds how long a close waits for Chrome to stop listing a target.
const closeWait = 3 * time.Second

var (
	errPageClosed  = errors.New("browser page is closed")
	errCloseFailed = browserError("Could not confirm that the browser tab closed")
)

// tab is one agent page. A page opened by a run with a thread belongs to the thread and stays
// open across runs; a page opened by a run without a thread belongs to the run's MCP session.
type tab struct {
	// views counts the watchers that lay the page out in their size.
	viewMu   sync.Mutex
	views    int
	guarded  bool
	id       target.ID
	thread   string
	loopback *loopbackContext // nil for a page in the person's profile
	// ctx is the device's CDP session on the page. It does not change; a page attached again
	// after a lost CDP connection is a new tab value.
	ctx    context.Context
	cancel context.CancelFunc
	emit   func(Action)

	// mu serializes agent calls on the page and guards run and the uploads.
	mu      sync.Mutex
	run     *mcp.ServerSession
	used    bool
	uploads tabUploads

	eventsMu  sync.Mutex
	mainFrame cdp.FrameID
	loader    cdp.LoaderID
	requests  []*request
	byID      map[string]*request
	console   []string
	history   chan struct{}

	// The fields below are guarded by Server.mu.
	session *mcp.ServerSession // the run session holding the page, nil when none
	binding uint64
	ended   <-chan struct{}
	busy    int
	active  time.Time
	timer   *time.Timer
	created time.Time
	removed bool
	gone    chan struct{}
	info    Page
}

type request struct {
	id, method, url string
	status          int64
	bytes           int64
	finished        bool
}

// clearRunState drops what one run left on the page: staged uploads and the network and
// console buffers. Called with t.mu held.
func (t *tab) clearRunState() {
	t.uploads.clear()
	t.eventsMu.Lock()
	t.requests = nil
	t.byID = make(map[string]*request)
	t.console = nil
	t.eventsMu.Unlock()
}

// claim gives the page to session's run before a call. A page that served another run drops
// that run's state, including the element marks of its last describe. Called with t.mu held.
func (t *tab) claim(ctx context.Context, session *mcp.ServerSession) {
	if t.run == session {
		return
	}
	t.clearRunState()
	if t.used {
		ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		_, _ = chromedp.Run(ctx, chromedp.Evaluate[chromedp.Void](`for (const el of document.querySelectorAll('[data-plori-el]')) el.removeAttribute('data-plori-el')`))
		cancel()
	}
	t.run = session
	t.used = true
}

// page returns the page for a tool call of session, opening it on the first call. A port opens
// it in a loopback context. The page counts the call as active until done.
func (s *Server) page(ctx context.Context, session *mcp.ServerSession, port uint16) (*tab, error) {
	scope, _ := core.RunScopeFrom(ctx)
	s.pageMu.Lock()
	defer s.pageMu.Unlock()
	s.mu.Lock()
	conn := s.conn
	if conn == nil || s.closed {
		s.mu.Unlock()
		return nil, browserError("Chrome is not connected")
	}
	var old *tab
	if scope.ThreadID == "" {
		if t := s.tabs[session]; t != nil {
			t.busy++
			s.mu.Unlock()
			return t, nil
		}
	} else if t := s.threads[scope.ThreadID]; t != nil {
		if t.ctx.Err() == nil {
			s.bindLocked(t, session, scope.Ended)
			t.busy++
			s.mu.Unlock()
			return t, nil
		}
		old = t
	}
	s.mu.Unlock()

	var t *tab
	if old != nil {
		// The CDP connection was lost while Chrome kept the page. Attach to the same target
		// when Chrome still lists it, so the page and its sign-in state stay.
		if live, err := s.liveTargets(conn); err == nil && live[old.id] != nil {
			t = s.newTab(old.id, old.thread)
			if err := s.attach(conn, t); err != nil {
				t = nil
			}
		}
		s.mu.Lock()
		if s.threads[old.thread] == old {
			s.removeLocked(old)
		}
		s.mu.Unlock()
		if t == nil {
			_ = s.closeTargets(conn, old.id)
		}
	}
	if t == nil {
		var err error
		if t, err = s.openTab(conn, scope.ThreadID, port); err != nil {
			return nil, err
		}
	}
	if old != nil {
		t.active, t.created, t.info = old.active, old.created, old.info
		t.info.TargetID = string(t.id)
	}
	s.mu.Lock()
	if s.closed || s.conn != conn {
		s.mu.Unlock()
		t.cancel()
		_ = s.closeTargets(conn, t.id)
		t.loopback.close(conn)
		return nil, browserError("Chrome is not connected")
	}
	if t.thread == "" {
		t.session = session
		t.info.ThreadID = scope.AgentPage
		s.tabs[session] = t
		go func() { _ = session.Wait(); _ = s.closePage(t, nil) }()
	} else {
		s.threads[t.thread] = t
		s.bindLocked(t, session, scope.Ended)
	}
	s.touchLocked(t)
	t.busy++
	s.notifyLocked()
	s.mu.Unlock()
	if t.loopback != nil {
		go func() { <-t.gone; t.loopback.close(conn) }()
	}
	s.watchDetach(t)
	t.kickHistory()
	go s.trackHistory(t)
	return t, nil
}

func (s *Server) openTab(conn context.Context, thread string, port uint16) (*tab, error) {
	yes := true
	params := target.CreateTargetParams{URL: "about:blank", Background: &yes}
	if s.opts.ProfileDir != "" {
		params.NewWindow = &yes
		params.WindowState = target.WindowStateMinimized
	}
	var loopback *loopbackContext
	if port != 0 {
		var err error
		if loopback, err = s.newLoopbackContext(conn, port); err != nil {
			return nil, browserError("Could not open a separate Chrome session for this local page")
		}
		params.BrowserContextID = loopback.id
	}
	r, err := chromedp.CallBrowser(conn, target.CreateTarget, params)
	if err != nil {
		loopback.close(conn)
		return nil, browserError("Could not open a Chrome tab")
	}
	t := s.newTab(r.TargetID, thread)
	t.loopback = loopback
	if err := s.attach(conn, t); err != nil {
		_ = s.closeTargets(conn, t.id)
		loopback.close(conn)
		return nil, browserError("Could not attach to the Chrome tab")
	}
	return t, nil
}

func (s *Server) newTab(id target.ID, thread string) *tab {
	now := time.Now()
	t := &tab{id: id, thread: thread, guarded: s.opts.ProfileDir != "" && !s.opts.AllowLocal, byID: make(map[string]*request), history: make(chan struct{}, 1), created: now, active: now, gone: make(chan struct{})}
	t.info = Page{TargetID: string(id), ThreadID: thread}
	t.emit = func(a Action) { a.TargetID = string(id); s.emitAction(a) }
	return t
}

// attach opens the device's CDP session on t's target.
func (s *Server) attach(conn context.Context, t *tab) error {
	t.ctx, t.cancel = chromedp.NewContext(conn, chromedp.WithTargetID(t.id), chromedp.WithDetachOnCancel(), chromedp.WithListener(t.event))
	err := chromedp.Do(t.ctx, chromedp.Func(func(ctx context.Context, target *chromedp.Target) error {
		_, err := cdp.Call(ctx, target, emulation.SetFocusEmulationEnabled, emulation.SetFocusEmulationEnabledParams{Enabled: true})
		if err != nil {
			return err
		}
		tree, err := cdp.Call(ctx, target, page.GetFrameTree, cdp.Empty{})
		if err != nil {
			return err
		}
		t.eventsMu.Lock()
		t.mainFrame = tree.FrameTree.Frame.ID
		t.eventsMu.Unlock()
		return nil
	}))
	if err != nil {
		t.cancel()
	}
	return err
}

// watchDetach forgets a page that Chrome closed: the person closed its window or it crashed.
func (s *Server) watchDetach(t *tab) {
	detached, err := chromedp.Detached(t.ctx)
	if err != nil {
		return
	}
	go func() {
		select {
		case <-detached:
		case <-t.ctx.Done():
			return
		}
		t.cancel()
		s.mu.Lock()
		conn := s.conn
		s.mu.Unlock()
		if conn != nil {
			if live, err := s.liveTargets(conn); err == nil && live[t.id] != nil {
				// Only the CDP session ended; the next call attaches again.
				return
			}
		}
		s.mu.Lock()
		if conn != nil && s.conn == conn {
			s.removeLocked(t)
		}
		s.mu.Unlock()
		t.mu.Lock()
		t.uploads.clear()
		t.mu.Unlock()
	}()
}

// bindLocked gives a thread page to session's run. Called with s.mu held.
func (s *Server) bindLocked(t *tab, session *mcp.ServerSession, ended <-chan struct{}) {
	if t.session != session {
		t.session = session
		t.binding++
		binding := t.binding
		go func() { _ = session.Wait(); s.detach(t, session, binding) }()
		s.notifyLocked()
	}
	if ended != nil && t.ended != ended {
		t.ended = ended
		go func() {
			select {
			case <-ended:
				_ = s.closePage(t, func() bool { return t.ended == ended })
			case <-t.gone:
			}
		}()
	}
}

// detach ends session's hold on a thread page when its MCP session ends. The page stays open.
func (s *Server) detach(t *tab, session *mcp.ServerSession, binding uint64) {
	s.mu.Lock()
	if t.session == session && t.binding == binding {
		t.session = nil
		s.notifyLocked()
	}
	s.mu.Unlock()
	t.mu.Lock()
	if t.run == session {
		t.clearRunState()
		t.run = nil
	}
	t.mu.Unlock()
}

// done ends a call that page or a view operation began.
func (s *Server) done(t *tab) {
	s.mu.Lock()
	t.busy--
	s.touchLocked(t)
	s.mu.Unlock()
}

// touchLocked records activity on a thread page and restarts its idle timer. Called with s.mu held.
func (s *Server) touchLocked(t *tab) {
	t.active = time.Now()
	if t.thread == "" || t.removed {
		return
	}
	if t.timer == nil {
		t.timer = time.AfterFunc(s.idle, func() { s.expire(t) })
	} else {
		t.timer.Reset(s.idle)
	}
}

// expire closes a thread page that had no activity for the idle interval. A page in a call
// stays; the end of the call restarts the timer.
func (s *Server) expire(t *tab) {
	_ = s.closePage(t, func() bool {
		if t.busy > 0 {
			return false
		}
		if left := s.idle - time.Since(t.active); left > 0 {
			t.timer.Reset(left)
			return false
		}
		return true
	})
}

// removeLocked takes t out of the server without closing its target. Called with s.mu held.
func (s *Server) removeLocked(t *tab) {
	if t.removed {
		return
	}
	t.removed = true
	if t.thread == "" {
		if s.tabs[t.session] == t {
			delete(s.tabs, t.session)
		}
	} else if s.threads[t.thread] == t {
		delete(s.threads, t.thread)
	}
	if t.timer != nil {
		t.timer.Stop()
	}
	close(t.gone)
	s.notifyLocked()
}

// closePage closes a page and the pages it opened. cond, when set, is checked with s.mu held
// and keeps the page open when it returns false. A close that Chrome does not confirm stays
// pending and is retried.
func (s *Server) closePage(t *tab, cond func() bool) error {
	s.mu.Lock()
	if t.removed || (cond != nil && !cond()) {
		s.mu.Unlock()
		return nil
	}
	s.removeLocked(t)
	conn := s.conn
	s.mu.Unlock()
	t.cancel()
	t.mu.Lock()
	t.uploads.clear()
	t.mu.Unlock()
	return s.closeTargets(conn, t.id)
}

// closeAll closes every agent page. Pages the person opened stay.
func (s *Server) closeAll() {
	s.mu.Lock()
	var pages []*tab
	for _, t := range s.tabs {
		pages = append(pages, t)
	}
	for _, t := range s.threads {
		pages = append(pages, t)
	}
	s.mu.Unlock()
	for _, t := range pages {
		_ = s.closePage(t, nil)
	}
}

func (s *Server) liveTargets(conn context.Context) (map[target.ID]*target.Info, error) {
	ctx, cancel := context.WithTimeout(conn, 5*time.Second)
	defer cancel()
	r, err := chromedp.CallBrowser(ctx, target.GetTargets, target.GetTargetsParams{})
	if err != nil {
		return nil, err
	}
	out := make(map[target.ID]*target.Info, len(r.TargetInfos))
	for _, info := range r.TargetInfos {
		out[info.TargetID] = info
	}
	return out, nil
}

// closeTargets closes the targets and the pages they opened, and waits until Chrome no longer
// lists them. Targets that stay listed or cannot be closed now are kept pending and retried.
func (s *Server) closeTargets(conn context.Context, ids ...target.ID) error {
	if conn == nil || conn.Err() != nil {
		s.addPending(ids)
		return errCloseFailed
	}
	live, err := s.liveTargets(conn)
	if err != nil {
		s.addPending(ids)
		return errCloseFailed
	}
	// A page the agent's page opened (a popup or a link with a new tab) keeps its window
	// open after the agent's page closes, so close those too.
	closing := map[target.ID]bool{}
	for _, id := range ids {
		closing[id] = true
	}
	for added := true; added; {
		added = false
		for id, info := range live {
			if !closing[id] && info.Type == "page" && closing[info.OpenerID] {
				closing[id] = true
				added = true
			}
		}
	}
	ctx, cancel := context.WithTimeout(conn, closeWait)
	defer cancel()
	for id := range closing {
		if live[id] != nil {
			_, _ = chromedp.CallBrowser(ctx, target.CloseTarget, target.CloseTargetParams{TargetID: id})
		}
	}
	for {
		live, err = s.liveTargets(ctx)
		if err == nil {
			var left []target.ID
			for id := range closing {
				if live[id] != nil {
					left = append(left, id)
				}
			}
			if len(left) == 0 {
				return nil
			}
		}
		select {
		case <-ctx.Done():
			var left []target.ID
			for id := range closing {
				if live == nil || live[id] != nil {
					left = append(left, id)
				}
			}
			s.addPending(left)
			return errCloseFailed
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// addPending records targets whose close Chrome did not confirm, and retries them until Chrome
// no longer lists them.
func (s *Server) addPending(ids []target.ID) {
	if len(ids) == 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, id := range ids {
		s.pending[id] = true
	}
	if !s.retrying && s.ctx != nil {
		s.retrying = true
		go s.retryPending()
	}
}

// PendingCloses is the number of agent pages whose close Chrome has not confirmed yet.
func (s *Server) PendingCloses() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.pending)
}

func (s *Server) retryPending() {
	delay := time.Second
	for {
		select {
		case <-s.ctx.Done():
			s.mu.Lock()
			s.retrying = false
			s.mu.Unlock()
			return
		case <-time.After(delay):
		}
		delay = min(delay*2, 30*time.Second)
		s.mu.Lock()
		conn := s.conn
		ids := make([]target.ID, 0, len(s.pending))
		for id := range s.pending {
			ids = append(ids, id)
		}
		if len(ids) == 0 {
			s.retrying = false
			s.mu.Unlock()
			return
		}
		s.mu.Unlock()
		if conn == nil {
			continue
		}
		s.retryClose(conn, ids)
	}
}

// retryClose closes pending targets on conn and forgets those Chrome no longer lists.
func (s *Server) retryClose(conn context.Context, ids []target.ID) {
	live, err := s.liveTargets(conn)
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(conn, closeWait)
	defer cancel()
	for _, id := range ids {
		if live[id] != nil {
			_, _ = chromedp.CallBrowser(ctx, target.CloseTarget, target.CloseTargetParams{TargetID: id})
		}
	}
	time.Sleep(100 * time.Millisecond)
	live, err = s.liveTargets(conn)
	if err != nil {
		return
	}
	s.mu.Lock()
	for _, id := range ids {
		if live[id] == nil {
			delete(s.pending, id)
		}
	}
	s.mu.Unlock()
}

// connectionLostLocked handles the end of the CDP connection while Chrome may still run.
// Pages of runs without a thread end and their targets are closed when Chrome is reachable
// again. Thread pages stay; the next call attaches to the same target. Called with s.mu held.
func (s *Server) connectionLostLocked() {
	for _, t := range s.tabs {
		t.cancel()
		s.removeLocked(t)
		s.pending[t.id] = true
		go func() { t.mu.Lock(); t.uploads.clear(); t.mu.Unlock() }()
	}
	for _, t := range s.threads {
		t.cancel()
	}
	s.notifyLocked()
}

// connectedLocked runs after a new CDP connection. Called with s.mu held.
func (s *Server) connectedLocked(conn context.Context) {
	_ = chromedp.ListenBrowser(conn, s.browserEvent)
	go func() {
		_, _ = chromedp.CallBrowser(conn, target.SetDiscoverTargets, target.SetDiscoverTargetsParams{Discover: true})
	}()
	if len(s.pending) > 0 {
		ids := make([]target.ID, 0, len(s.pending))
		for id := range s.pending {
			ids = append(ids, id)
		}
		go s.retryClose(conn, ids)
	}
}

// browserEvent asks for a fresh read of a page whose target info changed. It runs on the
// connection's event loop. The event's own fields are not used: Chrome can send a title change
// after the next navigation started.
func (s *Server) browserEvent(ev any) {
	info, ok := ev.(*target.EventTargetInfoChanged)
	if !ok || info.TargetInfo == nil {
		return
	}
	// s.mu can be held by a goroutine that waits for this event loop, so look up the page
	// on another goroutine.
	go func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if t := s.tabByIDLocked(info.TargetInfo.TargetID); t != nil {
			t.kickHistory()
		}
	}()
}

func (t *tab) kickHistory() {
	select {
	case t.history <- struct{}{}:
	default:
	}
}

// trackHistory keeps the page's URL, title and back and forward state current. One goroutine
// per page reads them after each change, so the last read is the newest.
func (s *Server) trackHistory(t *tab) {
	for {
		select {
		case <-t.ctx.Done():
			return
		case <-t.history:
		}
		ctx, cancel := context.WithTimeout(t.ctx, 5*time.Second)
		h, err := chromedp.Run(ctx, chromedp.NavigationEntries())
		var info *target.Info
		if err == nil {
			var r target.GetTargetInfoResult
			r, err = chromedp.CallBrowser(ctx, target.GetTargetInfo, target.GetTargetInfoParams{TargetID: t.id})
			info = r.TargetInfo
		}
		cancel()
		if err != nil || info == nil {
			continue
		}
		s.mu.Lock()
		back, forward := h.CurrentIndex > 0, h.CurrentIndex+1 < int64(len(h.Entries))
		changed := back != t.info.CanGoBack || forward != t.info.CanGoForward || info.URL != t.info.URL || info.Title != t.info.Title
		t.info.CanGoBack, t.info.CanGoForward, t.info.URL, t.info.Title = back, forward, info.URL, info.Title
		if changed && !t.removed {
			s.notifyLocked()
		}
		s.mu.Unlock()
	}
}

func (s *Server) tabByIDLocked(id target.ID) *tab {
	for _, t := range s.threads {
		if t.id == id {
			return t
		}
	}
	for _, t := range s.tabs {
		if t.id == id {
			return t
		}
	}
	return nil
}

// pagesLocked lists the open pages, oldest first. Called with s.mu held.
func (s *Server) pagesLocked() []*tab {
	var out []*tab
	for _, t := range s.threads {
		if t.ctx.Err() == nil {
			out = append(out, t)
		}
	}
	for _, t := range s.tabs {
		out = append(out, t)
	}
	slices.SortFunc(out, func(a, b *tab) int { return a.created.Compare(b.created) })
	return out
}
