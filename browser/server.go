package browser

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/chromedp/cdproto/browser"
	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/cdproto/target"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/remote"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type State string

const (
	NotRunning         State = "not_running"
	ChromeNotInstalled State = "chrome_not_installed"
	Idle               State = "idle"
	Starting           State = "starting"
	FailedToStart      State = "failed_to_start"
	WaitingForApproval State = "waiting_for_approval"
	Connected          State = "connected"
	Refused            State = "refused"
)

// Chrome holds a connection until the person answers its Allow dialog. An attach that Start
// begins waits approvalWait for that answer; one that a tool call begins waits callWait, which
// fits inside the relay's request timeout.
const (
	approvalWait = 10 * time.Minute
	callWait     = 40 * time.Second
)

type Options struct {
	APIOrigin          string
	UploadSettingsPath string
	UserDataDir        string
	ProfileDir         string
	ChromeExecutable   string
	Browser            string
	// AllowLocal permits private destinations and attachment to an existing browser.
	AllowLocal bool
}
type Server struct {
	managedMu      sync.Mutex
	identity       chromeIdentity
	networkPolicy  networkPolicy
	startError     string
	process        *managedProcess
	testChromeArgs []string
	opts           Options
	mcp            *mcp.Server
	mu             sync.Mutex
	state          State
	changed        chan struct{}
	ctx            context.Context
	cancel         context.CancelFunc
	conn           context.Context
	connCancel     context.CancelFunc
	allocCancel    context.CancelFunc
	attempted      string
	connecting     chan struct{}
	tabs           map[*mcp.ServerSession]*tab
	closed         bool
	allowLocal     bool
}

type tab struct {
	guarded   bool
	mu        sync.Mutex
	eventsMu  sync.Mutex
	mainFrame cdp.FrameID
	loader    cdp.LoaderID
	ctx       context.Context
	cancel    context.CancelFunc
	id        target.ID
	requests  []*request
	uploads   tabUploads
	byID      map[string]*request
	console   []string
}
type request struct {
	id, method, url string
	status          int64
	bytes           int64
	finished        bool
}

func New(opts Options) *Server {
	s := &Server{opts: opts, allowLocal: opts.AllowLocal, state: NotRunning, changed: make(chan struct{}), tabs: make(map[*mcp.ServerSession]*tab)}
	s.networkPolicy = networkPolicy{resolver: dialTimeResolver{}, restricted: func(dst netip.AddrPort) bool { return restrictedAddress(dst.Addr()) }}
	if opts.ProfileDir != "" {
		s.state = Idle
	}
	s.mcp = mcp.NewServer(&mcp.Implementation{Name: "plori-browser", Version: "1"}, nil)
	s.addTools()
	return s
}
func (s *Server) Session(ctx context.Context) (cdp.Session, error) {
	if s.opts.ProfileDir == "" {
		return nil, errors.New("managed Chrome profile is required")
	}
	if err := s.connected(ctx); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.conn == nil {
		return nil, browserError("Chrome is not connected")
	}
	return chromedp.FromContext(s.conn).Browser, nil
}
func (s *Server) MCP() *mcp.Server         { return s.mcp }
func (s *Server) State() State             { s.mu.Lock(); defer s.mu.Unlock(); return s.state }
func (s *Server) Changes() <-chan struct{} { s.mu.Lock(); defer s.mu.Unlock(); return s.changed }
func (s *Server) setState(v State) {
	if s.state != v {
		s.state = v
		s.notifyLocked()
	}
}

// AgentTabs is the number of tabs open for agent sessions. Changes fires when it changes.
func (s *Server) AgentTabs() int { s.mu.Lock(); defer s.mu.Unlock(); return len(s.tabs) }

// notifyLocked wakes the receivers of Changes. Called with s.mu held.
func (s *Server) notifyLocked() {
	close(s.changed)
	s.changed = make(chan struct{})
}
func (s *Server) Start(ctx context.Context) {
	s.mu.Lock()
	if s.ctx != nil || s.closed {
		s.mu.Unlock()
		return
	}
	s.ctx, s.cancel = context.WithCancel(ctx)
	if s.opts.ProfileDir == "" && !s.opts.AllowLocal {
		s.startError = displayError(errExternalBrowser)
		s.setState(Refused)
		s.mu.Unlock()
		return
	}
	s.mu.Unlock()
	if s.opts.ProfileDir == "" {
		go s.watch()
	}
}
func (s *Server) watch() {
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for {
		s.attempt(false)
		select {
		case <-s.ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
func profile(name string) (string, error) {
	h, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	if name == "" {
		name = "chrome"
	}
	names := map[string][3]string{"chrome": {"Google/Chrome", "google-chrome", "Google/Chrome/User Data"}, "chrome-beta": {"Google/Chrome Beta", "google-chrome-beta", "Google/Chrome Beta/User Data"}, "chrome-canary": {"Google/Chrome Canary", "google-chrome-unstable", "Google/Chrome SxS/User Data"}, "brave": {"BraveSoftware/Brave-Browser", "BraveSoftware/Brave-Browser", "BraveSoftware/Brave-Browser/User Data"}, "edge": {"Microsoft Edge", "microsoft-edge", "Microsoft/Edge/User Data"}}
	p, ok := names[name]
	if !ok {
		return "", errors.New("unknown browser")
	}
	switch runtime.GOOS {
	case "darwin":
		return filepath.Join(h, "Library/Application Support", p[0]), nil
	case "windows":
		return filepath.Join(os.Getenv("LOCALAPPDATA"), filepath.FromSlash(p[2])), nil
	default:
		root := os.Getenv("CHROME_CONFIG_HOME")
		if root == "" {
			root = os.Getenv("XDG_CONFIG_HOME")
		}
		if root == "" {
			root = filepath.Join(h, ".config")
		}
		return filepath.Join(root, p[1]), nil
	}
}
func (s *Server) portFile() (string, string, error) {
	dir := s.opts.UserDataDir
	if s.opts.ProfileDir != "" {
		dir = s.opts.ProfileDir
	}
	if dir == "" {
		var err error
		dir, err = profile(s.opts.Browser)
		if err != nil {
			return "", "", err
		}
	}
	path := filepath.Join(dir, "DevToolsActivePort")
	b, err := os.ReadFile(path)
	if err != nil {
		return "", "", err
	}
	st, err := os.Stat(path)
	if err != nil {
		return "", "", err
	}
	key := fmt.Sprintf("%d:%s", st.ModTime().UnixNano(), b)
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	if len(lines) != 2 {
		return key, "", errors.New("invalid port file")
	}
	p, err := strconv.Atoi(strings.TrimSpace(lines[0]))
	path = strings.TrimSpace(lines[1])
	if err != nil || p < 1 || p > 65535 || !strings.HasPrefix(path, "/devtools/browser/") || strings.ContainsAny(path, "?# \r\n") {
		return key, "", errors.New("invalid port file")
	}
	return key, fmt.Sprintf("ws://127.0.0.1:%d%s", p, path), nil
}
func (s *Server) attempt(force bool) <-chan struct{} {
	key, endpoint, err := s.portFile()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.ctx == nil {
		return nil
	}
	if s.conn != nil {
		return nil
	}
	if s.connecting != nil {
		return s.connecting
	}
	if key == "" {
		s.setState(NotRunning)
		return nil
	}
	if !force && key == s.attempted {
		return nil
	}
	s.attempted = key
	if err != nil {
		s.setState(Refused)
		return nil
	}
	s.setState(WaitingForApproval)
	done := make(chan struct{})
	s.connecting = done
	wait := approvalWait
	if force {
		wait = callWait
	}
	go s.connect(endpoint, done, wait, "")
	return done
}
func (s *Server) connect(endpoint string, done chan struct{}, wait time.Duration, proxy string) {
	a, ac := remote.NewAllocator(s.ctx, endpoint, remote.WithDialTimeout(wait))
	c, cc := chromedp.NewContext(a, chromedp.WithLogf(func(string, ...any) {}), chromedp.WithErrorf(func(string, ...any) {}))
	ch := make(chan error, 1)
	go func() {
		_, err := chromedp.CallBrowser(c, browser.GetVersion, cdp.Empty{})
		if err == nil && proxy != "" {
			err = verifyGuardPreferences(c, proxy)
		}
		ch <- err
	}()
	var err error
	select {
	case err = <-ch:
	case <-time.After(wait):
		err = errors.New("timeout")
		if proxy != "" {
			err = errNetworkGuard
		}
	case <-s.ctx.Done():
		err = s.ctx.Err()
	}
	s.mu.Lock()
	if err == nil && !s.closed && s.ctx.Err() == nil {
		s.conn = c
		s.connCancel = cc
		s.allocCancel = ac
		s.setState(Connected)
	} else {
		cc()
		ac()
		if !s.closed {
			if errors.Is(err, errNetworkGuard) {
				s.startError = displayError(err)
				s.setState(Refused)
			} else if s.opts.ProfileDir != "" {
				s.setState(Starting)
			} else {
				s.setState(Refused)
			}
		}
	}
	s.connecting = nil
	close(done)
	ok := s.conn == c
	s.mu.Unlock()
	if ok {
		select {
		case <-chromedp.FromContext(c).Browser.LostConnection:
		case <-s.ctx.Done():
		}
		s.mu.Lock()
		if s.conn == c {
			s.conn = nil
			s.connCancel = nil
			s.allocCancel = nil
			if s.opts.ProfileDir != "" {
				s.setState(Idle)
			} else {
				s.setState(Refused)
			}
			for session, t := range s.tabs {
				t.cancel()
				t.mu.Lock()
				t.uploads.clear()
				t.mu.Unlock()
				delete(s.tabs, session)
			}
		}
		s.mu.Unlock()
		cc()
		ac()
	}
}
func (s *Server) connected(ctx context.Context) error {
	if s.opts.ProfileDir != "" {
		return s.managedConnected(ctx)
	}
	if !s.opts.AllowLocal {
		return errExternalBrowser
	}
	s.mu.Lock()
	ok := s.conn != nil
	s.mu.Unlock()
	if ok {
		return nil
	}
	done := s.attempt(true)
	if done != nil {
		timer := time.NewTimer(callWait)
		defer timer.Stop()
		select {
		case <-done:
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
		}
	}
	switch s.State() {
	case Connected:
		return nil
	case WaitingForApproval:
		return browserError("Chrome is waiting for the person to click Allow")
	case Refused:
		return browserError("Chrome connection was refused or disconnected; turn remote debugging on and allow the connection")
	default:
		return browserError("Chrome is not running or remote debugging is off")
	}
}
func (s *Server) page(session *mcp.ServerSession) (*tab, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.conn == nil {
		return nil, browserError("Chrome is not connected")
	}
	if t := s.tabs[session]; t != nil {
		return t, nil
	}
	yes := true
	params := target.CreateTargetParams{URL: "about:blank", Background: &yes}
	if s.opts.ProfileDir != "" {
		params.NewWindow = &yes
		params.WindowState = target.WindowStateMinimized
	}
	r, err := chromedp.CallBrowser(s.conn, target.CreateTarget, params)
	if err != nil {
		return nil, browserError("Could not open a Chrome tab")
	}
	t := &tab{id: r.TargetID, guarded: s.opts.ProfileDir != "" && !s.opts.AllowLocal, byID: make(map[string]*request)}
	t.ctx, t.cancel = chromedp.NewContext(s.conn, chromedp.WithTargetID(t.id), chromedp.WithDetachOnCancel(), chromedp.WithListener(t.event))
	if err := chromedp.Do(t.ctx, chromedp.Func(func(ctx context.Context, target *chromedp.Target) error {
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
	})); err != nil {
		t.cancel()
		_, _ = chromedp.CallBrowser(s.conn, target.CloseTarget, target.CloseTargetParams{TargetID: t.id})
		return nil, browserError("Could not attach to the Chrome tab")
	}
	s.tabs[session] = t
	s.notifyLocked()
	detached, err := chromedp.Detached(t.ctx)
	if err != nil {
		s.closeTabLocked(session, t)
		return nil, err
	}
	go func() {
		select {
		case <-detached:
			s.closeTab(session, t)
		case <-t.ctx.Done():
		}
	}()
	go func() { _ = session.Wait(); s.closeTab(session, t) }()
	return t, nil
}
func (s *Server) closeTab(session *mcp.ServerSession, t *tab) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closeTabLocked(session, t)
}
func (s *Server) closeTabLocked(session *mcp.ServerSession, t *tab) {
	if s.tabs[session] != t {
		return
	}
	delete(s.tabs, session)
	s.notifyLocked()
	t.cancel()
	t.mu.Lock()
	defer t.mu.Unlock()
	t.uploads.clear()
	if s.conn != nil {
		ctx, cancel := context.WithTimeout(s.conn, 5*time.Second)
		defer cancel()
		_, _ = chromedp.CallBrowser(ctx, target.CloseTarget, target.CloseTargetParams{TargetID: t.id})
	}
}
func (s *Server) Close() {
	if s.opts.ProfileDir != "" {
		s.managedMu.Lock()
		defer s.managedMu.Unlock()
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	for session, t := range s.tabs {
		delete(s.tabs, session)
		t.cancel()
		t.mu.Lock()
		t.uploads.clear()
		if s.conn != nil {
			ctx, cancel := context.WithTimeout(s.conn, 5*time.Second)
			_, _ = chromedp.CallBrowser(ctx, target.CloseTarget, target.CloseTargetParams{TargetID: t.id})
			cancel()
		}
		t.mu.Unlock()
	}
	if s.process != nil && s.conn != nil && s.process.cmd.Process.Pid == s.identity.PID {
		s.closeManagedChrome()
	}
	if s.cancel != nil {
		s.cancel()
	}
	if s.connCancel != nil {
		s.connCancel()
	}
	if s.allocCancel != nil {
		s.allocCancel()
	}
	s.conn = nil
	s.setState(NotRunning)
	p := s.process
	s.mu.Unlock()
	if p != nil {
		p.wait()
	}
}
