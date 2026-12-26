package browser

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image/jpeg"
	"math"
	"sync"
	"time"

	cdpbrowser "github.com/chromedp/cdproto/browser"
	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/dom"
	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/cdproto/input"
	"github.com/chromedp/cdproto/page"
	cdpruntime "github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/cdproto/target"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
)

// The view API lets the Plori app show an agent's page live beside the conversation, let the
// person act on it, and draw the agent's cursor. It uses only Chrome DevTools Protocol commands
// (Page.startScreencast, Emulation metrics, Input.*, Page history, Browser window bounds), so any browser engine that
// implements them can sit behind it.

// Page is one agent page that Plori keeps open for a conversation.
type Page struct {
	// TargetID identifies the page in the view calls below.
	TargetID     string `json:"targetId"`
	ThreadID     string `json:"threadId"`
	URL          string `json:"url"`
	Title        string `json:"title"`
	CanGoBack    bool   `json:"canGoBack"`
	CanGoForward bool   `json:"canGoForward"`
	// AgentActive is true while a run holds the page.
	AgentActive bool `json:"agentActive"`
}

// ViewFrame is one JPEG image of a page's viewport.
type ViewFrame struct {
	Seq    uint32
	Width  int // JPEG pixels
	Height int
	// ViewportWidth and ViewportHeight are the page viewport in CSS pixels that the image
	// shows. A point (x, y) in image pixels is (x*ViewportWidth/Width, y*ViewportHeight/Height)
	// in CSS pixels.
	ViewportWidth  float64
	ViewportHeight float64
	At             time.Time
	JPEG           []byte
}

// ViewSize is the space that shows a page: CSS pixels and device pixels per CSS pixel.
type ViewSize struct {
	Width  int     `json:"width"`
	Height int     `json:"height"`
	Scale  float64 `json:"scale"`
}

// Valid reports whether a page can be laid out in v.
func (v ViewSize) Valid() bool {
	return v.Width > 0 && v.Height > 0 && v.Width <= 10000 && v.Height <= 10000 && v.Scale > 0 && v.Scale <= 5
}

// InputKind names one kind of person input to a page.
type InputKind string

const (
	InputMouseMove  InputKind = "mouse_move"
	InputMouseDown  InputKind = "mouse_down"
	InputMouseUp    InputKind = "mouse_up"
	InputWheel      InputKind = "wheel"
	InputKeyDown    InputKind = "key_down"
	InputKeyUp      InputKind = "key_up"
	InputInsertText InputKind = "insert_text"
)

// Modifier bits, as in CDP Input.dispatchKeyEvent.
const (
	ModifierAlt   = 1
	ModifierCtrl  = 2
	ModifierMeta  = 4
	ModifierShift = 8
)

// ViewInput is one input from the person. X, Y, DX and DY are CSS pixels in the viewport.
// Key and Code are DOM KeyboardEvent.key and .code. Text is the text a key produces, or the
// text to insert for InputInsertText (IME commits, paste).
type ViewInput struct {
	Kind       InputKind `json:"kind"`
	X          float64   `json:"x,omitempty"`
	Y          float64   `json:"y,omitempty"`
	DX         float64   `json:"dx,omitempty"`
	DY         float64   `json:"dy,omitempty"`
	Button     string    `json:"button,omitempty"` // "left", "middle", "right"
	ClickCount int       `json:"clickCount,omitempty"`
	Key        string    `json:"key,omitempty"`
	Code       string    `json:"code,omitempty"`
	Text       string    `json:"text,omitempty"`
	Modifiers  int       `json:"modifiers,omitempty"`
}

// NavOp is a person's navigation command from the panel toolbar.
type NavOp string

const (
	NavBack    NavOp = "back"
	NavForward NavOp = "forward"
	NavReload  NavOp = "reload"
	// NavURL loads the URL passed with it, under the same address checks as the agent's navigate.
	NavURL NavOp = "url"
)

// ActionKind names what the agent did on a page, for drawing its cursor.
type ActionKind string

const (
	ActionClick  ActionKind = "click"
	ActionType   ActionKind = "type" // fill, select option, press key
	ActionScroll ActionKind = "scroll"
)

// Action is one agent action on a page. X and Y are the CSS-pixel viewport point the action
// targets (the centre of the element it acts on), measured after any scroll into view.
type Action struct {
	TargetID string     `json:"targetId"`
	Kind     ActionKind `json:"kind"`
	X        float64    `json:"x"`
	Y        float64    `json:"y"`
	At       time.Time  `json:"at"`
}

// Pages lists the agent pages that are open. Changes() fires when the list or any field changes.
func (s *Server) Pages() []Page {
	s.mu.Lock()
	defer s.mu.Unlock()
	tabs := s.pagesLocked()
	out := make([]Page, 0, len(tabs))
	for _, t := range tabs {
		p := t.info
		p.TargetID, p.AgentActive = string(t.id), t.session != nil
		out = append(out, p)
	}
	return out
}

// viewPage returns the open page with targetID. With activity set, the operation counts as
// page activity and must end with s.done.
func (s *Server) viewPage(targetID string, activity bool) (*tab, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t := s.tabByIDLocked(target.ID(targetID))
	if t == nil || t.removed || t.ctx.Err() != nil {
		return nil, errPageClosed
	}
	if activity {
		t.busy++
	}
	return t, nil
}

// Watch streams frames of a page until ctx ends or the page closes. The page is laid out in the
// last size received, so text keeps its normal size, and gets its window's layout back when Watch
// ends. It returns nil when the page closes.
func (s *Server) Watch(ctx context.Context, targetID string, sizes <-chan ViewSize, out func(ViewFrame)) error {
	t, err := s.viewPage(targetID, false)
	if err != nil {
		return err
	}
	s.mu.Lock()
	conn := s.conn
	s.mu.Unlock()
	if conn == nil {
		return errPageClosed
	}
	// Each watcher has its own CDP session on the page, so watchers do not share a screencast
	// and a watcher that ends does not stop another.
	var mu sync.Mutex
	var latest *page.EventScreencastFrame
	var skipped []int64
	ready := make(chan struct{}, 1)
	wctx, cancel := chromedp.NewContext(conn, chromedp.WithTargetID(t.id), chromedp.WithDetachOnCancel(), chromedp.WithListener(func(ev any) {
		f, ok := ev.(*page.EventScreencastFrame)
		if !ok {
			return
		}
		mu.Lock()
		if latest != nil {
			skipped = append(skipped, latest.SessionID)
		}
		latest = f
		mu.Unlock()
		select {
		case ready <- struct{}{}:
		default:
		}
	}))
	defer cancel()
	callCtx, cancelCall := context.WithCancel(wctx)
	defer cancelCall()
	defer context.AfterFunc(ctx, cancelCall)()
	t.viewMu.Lock()
	t.views++
	t.viewMu.Unlock()
	defer func() {
		t.viewMu.Lock()
		defer t.viewMu.Unlock()
		if t.views--; t.views > 0 {
			return
		}
		// Ending the session does not restore the window's layout.
		restore, done := context.WithTimeout(wctx, 2*time.Second)
		defer done()
		_, _ = chromedp.Call(restore, emulation.ClearDeviceMetricsOverride, cdp.Empty{})
	}()
	quality := int64(70)
	resize := func(v ViewSize) error {
		if !v.Valid() {
			return errors.New("browser view: invalid size")
		}
		if _, err := chromedp.Call(callCtx, emulation.SetDeviceMetricsOverride, emulation.SetDeviceMetricsOverrideParams{Width: int64(v.Width), Height: int64(v.Height), DeviceScaleFactor: v.Scale}); err != nil {
			return err
		}
		w, h := math.Ceil(float64(v.Width)*v.Scale), math.Ceil(float64(v.Height)*v.Scale)
		_, err := chromedp.Call(callCtx, page.StartScreencast, page.StartScreencastParams{Format: page.StartScreencastFormatJpeg, Quality: &quality, MaxWidth: int64(w), MaxHeight: int64(h), EveryNthFrame: 1})
		return err
	}
	select {
	case v := <-sizes:
		if err := resize(v); err != nil {
			return s.watchEnd(ctx, t, err)
		}
	case <-ctx.Done():
		return ctx.Err()
	}
	detached, err := chromedp.Detached(wctx)
	if err != nil {
		return s.watchEnd(ctx, t, err)
	}
	var seq uint32
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.gone:
			return nil
		case <-detached:
			return s.watchEnd(ctx, t, errPageClosed)
		case <-wctx.Done():
			return s.watchEnd(ctx, t, errPageClosed)
		case v := <-sizes:
			if err := resize(v); err != nil {
				return s.watchEnd(ctx, t, err)
			}
			continue
		case <-ready:
		}
		mu.Lock()
		f, acks := latest, skipped
		latest, skipped = nil, nil
		mu.Unlock()
		if f == nil {
			continue
		}
		// Acknowledge before delivering, so a slow reader only skips frames.
		for _, id := range append(acks, f.SessionID) {
			_, _ = chromedp.Call(callCtx, page.ScreencastFrameAck, page.ScreencastFrameAckParams{SessionID: id})
		}
		cfg, err := jpeg.DecodeConfig(bytes.NewReader(f.Data))
		if err != nil {
			continue
		}
		seq++
		frame := ViewFrame{Seq: seq, Width: cfg.Width, Height: cfg.Height, At: time.Now(), JPEG: f.Data}
		if f.Metadata != nil {
			frame.ViewportWidth, frame.ViewportHeight = f.Metadata.DeviceWidth, f.Metadata.DeviceHeight
		}
		out(frame)
	}
}

// watchEnd returns nil when the page closed, and err otherwise.
func (s *Server) watchEnd(ctx context.Context, t *tab, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	select {
	case <-t.gone:
		return nil
	case <-time.After(500 * time.Millisecond):
	}
	return err
}

var mouseTypes = map[InputKind]input.DispatchMouseEventType{
	InputMouseMove: input.DispatchMouseEventTypeMouseMoved,
	InputMouseDown: input.DispatchMouseEventTypeMousePressed,
	InputMouseUp:   input.DispatchMouseEventTypeMouseReleased,
}

var mouseButtons = map[string]int64{"left": 1, "right": 2, "middle": 4}

type mouseWheelParams struct {
	Type      input.DispatchMouseEventType `json:"type"`
	X         float64                      `json:"x"`
	Y         float64                      `json:"y"`
	DeltaX    float64                      `json:"deltaX"`
	DeltaY    float64                      `json:"deltaY"`
	Modifiers int64                        `json:"modifiers,omitempty"`
}

var mouseWheel = cdp.Command[mouseWheelParams, cdp.Empty]{Method: input.CommandDispatchMouseEvent}

// Input sends one person input to a page. It counts as activity on the page.
func (s *Server) Input(ctx context.Context, targetID string, in ViewInput) error {
	t, err := s.viewPage(targetID, true)
	if err != nil {
		return err
	}
	defer s.done(t)
	callCtx, cancel := context.WithCancel(t.ctx)
	defer cancel()
	defer context.AfterFunc(ctx, cancel)()
	switch in.Kind {
	case InputMouseMove, InputMouseDown, InputMouseUp, InputWheel:
		if in.Kind == InputWheel {
			// Chrome requires both deltas, and the generated params drop a zero delta.
			_, err = chromedp.Call(callCtx, mouseWheel, mouseWheelParams{Type: input.DispatchMouseEventTypeMouseWheel, X: in.X, Y: in.Y, DeltaX: in.DX, DeltaY: in.DY, Modifiers: int64(in.Modifiers)})
			return err
		}
		p := input.DispatchMouseEventParams{Type: mouseTypes[in.Kind], X: in.X, Y: in.Y, Modifiers: int64(in.Modifiers)}
		if in.Button != "" {
			p.Button = input.MouseButton(in.Button)
			p.Buttons = mouseButtons[in.Button]
		} else if in.Kind != InputMouseMove {
			p.Button, p.Buttons = input.MouseButtonLeft, 1
		}
		if in.Kind == InputMouseDown || in.Kind == InputMouseUp {
			p.ClickCount = int64(max(in.ClickCount, 1))
		}
		_, err = chromedp.Call(callCtx, input.DispatchMouseEvent, p)
	case InputKeyDown, InputKeyUp:
		_, err = chromedp.Call(callCtx, input.DispatchKeyEvent, keyEvent(in))
	case InputInsertText:
		_, err = chromedp.Call(callCtx, input.InsertText, input.InsertTextParams{Text: in.Text})
	default:
		return errors.New("browser view: unknown input kind")
	}
	return err
}

var keysByName = func() map[string]*kb.Key {
	m := make(map[string]*kb.Key)
	for _, k := range kb.Keys {
		if old := m[k.Key]; old == nil || (old.Shift && !k.Shift) {
			m[k.Key] = k
		}
	}
	return m
}()

var editCommands = map[string]string{"a": "selectAll", "c": "copy", "v": "paste", "x": "cut", "z": "undo"}

func keyEvent(in ViewInput) input.DispatchKeyEventParams {
	p := input.DispatchKeyEventParams{Key: in.Key, Code: in.Code, Modifiers: int64(in.Modifiers)}
	k := keysByName[in.Key]
	if k != nil {
		p.WindowsVirtualKeyCode, p.NativeVirtualKeyCode = k.Windows, k.Native
		if p.Code == "" {
			p.Code = k.Code
		}
	}
	if in.Kind == InputKeyUp {
		p.Type = input.DispatchKeyEventTypeKeyUp
		return p
	}
	shortcut := in.Modifiers&(ModifierCtrl|ModifierMeta) != 0
	text := in.Text
	if text == "" && k != nil && k.Print {
		text = k.Text
	}
	if shortcut {
		text = ""
	}
	if text != "" {
		p.Type, p.Text, p.UnmodifiedText = input.DispatchKeyEventTypeKeyDown, text, text
	} else {
		p.Type = input.DispatchKeyEventTypeRawKeyDown
	}
	if in.Modifiers == editModifier {
		if cmd := editCommands[in.Key]; cmd != "" {
			p.Commands = []string{cmd}
		}
	}
	return p
}

// Navigate runs a toolbar command on a page. url is used only with NavURL.
func (s *Server) Navigate(ctx context.Context, targetID string, op NavOp, url string) error {
	if op == NavURL {
		if err := s.checkURL(url); err != nil {
			return err
		}
	}
	t, err := s.viewPage(targetID, true)
	if err != nil {
		return err
	}
	defer s.done(t)
	callCtx, cancel := context.WithCancel(t.ctx)
	defer cancel()
	defer context.AfterFunc(ctx, cancel)()
	switch op {
	case NavBack, NavForward:
		h, err := chromedp.Call(callCtx, page.GetNavigationHistory, cdp.Empty{})
		if err != nil {
			return err
		}
		i := h.CurrentIndex - 1
		if op == NavForward {
			i = h.CurrentIndex + 1
		}
		if i < 0 || i >= int64(len(h.Entries)) {
			return browserError("No page to go to")
		}
		_, err = chromedp.Call(callCtx, page.NavigateToHistoryEntry, page.NavigateToHistoryEntryParams{EntryID: h.Entries[i].ID})
		return err
	case NavReload:
		_, err = chromedp.Call(callCtx, page.Reload, page.ReloadParams{})
		return err
	case NavURL:
		r, err := chromedp.Call(callCtx, page.Navigate, page.NavigateParams{URL: url})
		if err == nil && r.ErrorText != "" {
			err = browserError("Navigation failed")
		}
		return err
	}
	return errors.New("browser view: unknown navigation")
}

// ShowWindow restores the page's Chrome window and brings it to the front, for steps the panel
// cannot do (passkeys, the password manager, popups).
func (s *Server) ShowWindow(ctx context.Context, targetID string) error {
	t, err := s.viewPage(targetID, true)
	if err != nil {
		return err
	}
	defer s.done(t)
	s.mu.Lock()
	conn := s.conn
	s.mu.Unlock()
	if conn == nil {
		return errPageClosed
	}
	callCtx, cancel := context.WithCancel(conn)
	defer cancel()
	defer context.AfterFunc(ctx, cancel)()
	w, err := chromedp.CallBrowser(callCtx, cdpbrowser.GetWindowForTarget, cdpbrowser.GetWindowForTargetParams{TargetID: t.id})
	if err != nil {
		return err
	}
	if _, err := chromedp.CallBrowser(callCtx, cdpbrowser.SetWindowBounds, cdpbrowser.SetWindowBoundsParams{WindowID: w.WindowID, Bounds: &cdpbrowser.Bounds{WindowState: cdpbrowser.WindowStateNormal}}); err != nil {
		return err
	}
	_, err = chromedp.CallBrowser(callCtx, target.ActivateTarget, target.ActivateTargetParams{TargetID: t.id})
	return err
}

// Actions delivers agent actions until ctx ends. A slow reader misses actions; it never blocks
// the agent.
func (s *Server) Actions(ctx context.Context) <-chan Action {
	ch := make(chan Action, 32)
	s.actionMu.Lock()
	s.actionSubs[ch] = struct{}{}
	s.actionMu.Unlock()
	go func() {
		<-ctx.Done()
		s.actionMu.Lock()
		delete(s.actionSubs, ch)
		close(ch)
		s.actionMu.Unlock()
	}()
	return ch
}

func (s *Server) emitAction(a Action) {
	a.At = time.Now()
	s.actionMu.Lock()
	defer s.actionMu.Unlock()
	for ch := range s.actionSubs {
		select {
		case ch <- a:
		default:
		}
	}
}

// point scrolls the element that selector names into view and reports an agent action at its
// centre. Without a selector the action is at the centre of the viewport. A failure only skips
// the report.
func (t *tab) point(ctx context.Context, kind ActionKind, selector string) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if selector == "" {
		m, err := chromedp.Call(ctx, page.GetLayoutMetrics, cdp.Empty{})
		if err == nil && m.CSSLayoutViewport != nil {
			t.emit(Action{Kind: kind, X: float64(m.CSSLayoutViewport.ClientWidth) / 2, Y: float64(m.CSSLayoutViewport.ClientHeight) / 2})
		}
		return
	}
	sel, _ := json.Marshal(selector)
	r, err := chromedp.Call(ctx, cdpruntime.Evaluate, cdpruntime.EvaluateParams{Expression: "document.querySelector(" + string(sel) + ")"})
	if err != nil || r.ExceptionDetails != nil || r.Result == nil || r.Result.ObjectID == "" {
		return
	}
	defer func() {
		_, _ = chromedp.Call(ctx, cdpruntime.ReleaseObject, cdpruntime.ReleaseObjectParams{ObjectID: r.Result.ObjectID})
	}()
	if _, err := chromedp.Call(ctx, dom.ScrollIntoViewIfNeeded, dom.ScrollIntoViewIfNeededParams{ObjectID: r.Result.ObjectID}); err != nil {
		return
	}
	q, err := chromedp.Call(ctx, dom.GetContentQuads, dom.GetContentQuadsParams{ObjectID: r.Result.ObjectID})
	if err != nil || len(q.Quads) == 0 || len(q.Quads[0]) != 8 {
		return
	}
	var x, y float64
	for i := 0; i < 8; i += 2 {
		x += q.Quads[0][i] / 4
		y += q.Quads[0][i+1] / 4
	}
	t.emit(Action{Kind: kind, X: x, Y: y})
}
