package browser

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/input"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/plori-ai/plori-device/core"
	"github.com/plori-ai/plori-device/devicewire"
)

const maxKeyHold = 5 * time.Second

type arguments struct {
	Selector          string         `json:"selector"`
	Files             []uploadSource `json:"files"`
	IncludeFileInputs bool           `json:"include_file_inputs"`
	Value             string         `json:"value"`
	Key               string         `json:"key"`
	HoldMS            int            `json:"hold_ms"`
	URL               string         `json:"url"`
	Format            string         `json:"format"`
	WaitFor           string         `json:"wait_for"`
	TimeoutSeconds    int            `json:"timeout_seconds"`
}

func result(text string, failed bool) *mcp.CallToolResult {
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}, IsError: failed}
}
func (s *Server) addTools() {
	defs := []struct {
		name     string
		required []string
	}{
		{devicewire.ToolBrowserNavigate, []string{devicewire.ArgURL}},
		{devicewire.ToolBrowserReadPage, []string{devicewire.ArgURL, devicewire.ArgFormat}},
		{devicewire.ToolBrowserBack, nil},
		{devicewire.ToolBrowserDescribe, nil},
		{devicewire.ToolBrowserSettle, nil},
		{devicewire.ToolBrowserDownloadInfo, []string{devicewire.ArgSelector}},
		{devicewire.ToolBrowserScroll, nil},
		{devicewire.ToolBrowserExpand, []string{devicewire.ArgSelector}},
		{devicewire.ToolBrowserClick, []string{devicewire.ArgSelector}},
		{devicewire.ToolBrowserUpload, []string{devicewire.ArgSelector, devicewire.ArgFiles}},
		{devicewire.ToolBrowserFill, []string{devicewire.ArgSelector, devicewire.ArgValue}},
		{devicewire.ToolBrowserSelectOption, []string{devicewire.ArgSelector, devicewire.ArgValue}},
		{devicewire.ToolBrowserPressKey, []string{devicewire.ArgSelector, devicewire.ArgKey}},
		{devicewire.ToolBrowserNetworkRequests, nil}, {devicewire.ToolBrowserConsoleMessages, nil}, {devicewire.ToolBrowserClose, nil},
		{devicewire.ToolBrowserScreenshot, nil},
	}
	var enterTool *mcp.Tool
	for _, d := range defs {
		props := map[string]any{}
		args := d.required
		if d.name == devicewire.ToolBrowserSettle {
			args = []string{devicewire.ArgSelector}
		}
		for _, a := range args {
			prop := map[string]any{"type": "string"}
			switch a {
			case devicewire.ArgSelector:
				prop["pattern"] = `^\[data-plori-el="(0|[1-9][0-9]{0,3})"\]$`
			case devicewire.ArgKey:
				prop["enum"] = []string{"Enter"}
			}
			props[a] = prop
		}
		if d.name == devicewire.ToolBrowserDescribe {
			props[devicewire.ArgIncludeFileInputs] = map[string]string{"type": "boolean"}
		}
		if d.name == devicewire.ToolBrowserReadPage {
			props[devicewire.ArgFormat] = map[string]any{"type": "string", "enum": []string{"markdown", "text", "html", "links"}}
			props[devicewire.ArgWaitFor] = map[string]string{"type": "string"}
			props[devicewire.ArgTimeoutSeconds] = map[string]any{"type": "integer", "minimum": 1, "maximum": 120}
		}
		if d.name == devicewire.ToolBrowserUpload {
			props[devicewire.ArgFiles] = map[string]any{
				"type":     "array",
				"minItems": 1,
				"maxItems": devicewire.MaxBrowserUploadFiles,
				"items": map[string]any{
					"type":                 "object",
					"minProperties":        1,
					"maxProperties":        1,
					"additionalProperties": false,
					"properties": map[string]any{
						devicewire.ArgLocalPath:   map[string]string{"type": "string"},
						devicewire.ArgDownloadURL: map[string]string{"type": "string"},
					},
				},
			}
		}
		schema := map[string]any{"type": "object", "properties": props, "additionalProperties": false}
		if len(d.required) > 0 {
			schema["required"] = d.required
		}
		tool := &mcp.Tool{Name: d.name, InputSchema: schema}
		if d.name == devicewire.ToolBrowserPressKey {
			enterTool = tool
			tool = &mcp.Tool{Name: d.name, InputSchema: map[string]any{
				"type": "object", "additionalProperties": false, "required": []string{devicewire.ArgKey},
				"properties": map[string]any{
					devicewire.ArgSelector: props[devicewire.ArgSelector],
					devicewire.ArgKey:      map[string]string{"type": "string"},
					devicewire.ArgHoldMS:   map[string]any{"type": "integer", "minimum": 0, "maximum": maxKeyHold.Milliseconds()},
				},
			}}
		}
		mcp.AddTool(s.mcp, tool, func(ctx context.Context, req *mcp.CallToolRequest, args arguments) (*mcp.CallToolResult, any, error) {
			return s.handleTool(ctx, req.Session, d.name, args), nil, nil
		})
	}
	s.mcp.AddReceivingMiddleware(callerTools(enterTool))
}

var localDescriptions = map[string]string{
	devicewire.ToolBrowserNavigate: "Open a web page. http://localhost:PORT opens a page served on this computer in a separate session without the person's sign-ins. " +
		"Changing between a localhost port and other sites closes the current page.",
	devicewire.ToolBrowserScreenshot:      "Return an image of the visible part of the current page. Use it only to judge appearance or to see canvas and WebGL content; browser_describe already returns the page's text and values.",
	devicewire.ToolBrowserConsoleMessages: "List recent console messages. On a localhost page they include the text and uncaught errors; on other pages only the message type.",
	devicewire.ToolBrowserPressKey: "Press a key. On a localhost page, key is any KeyboardEvent.key value such as ArrowUp, Escape, a or Space, hold_ms keeps it down, and selector is optional. " +
		"On other pages, key must be Enter and selector is required.",
}

func callerTools(enterTool *mcp.Tool) mcp.Middleware {
	return func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			res, err := next(ctx, method, req)
			list, ok := res.(*mcp.ListToolsResult)
			if err != nil || !ok {
				return res, err
			}
			scope, _ := core.RunScopeFrom(ctx)
			var tools []*mcp.Tool
			for _, tool := range list.Tools {
				switch {
				case scope.Local:
					described := *tool
					described.Description = localDescriptions[tool.Name]
					tool = &described
				case tool.Name == devicewire.ToolBrowserScreenshot:
					continue
				case tool.Name == devicewire.ToolBrowserPressKey:
					tool = enterTool
				}
				tools = append(tools, tool)
			}
			list.Tools, list.CacheScope = tools, "private"
			return list, nil
		}
	}
}

func (s *Server) handleTool(ctx context.Context, session *mcp.ServerSession, name string, a arguments) *mcp.CallToolResult {
	if s.opts.ProfileDir != "" && name == devicewire.ToolBrowserClose {
		return s.closeTool(ctx, session)
	}
	scope, _ := core.RunScopeFrom(ctx)
	if name == devicewire.ToolBrowserScreenshot && !scope.Local {
		return result("Error: Unknown tool", true)
	}
	opens := name == devicewire.ToolBrowserNavigate || name == devicewire.ToolBrowserReadPage
	var port uint16
	if opens {
		if scope.Local && !s.allowLocal {
			port = loopbackPort(a.URL)
		}
		if port == 0 {
			if err := s.checkURL(a.URL); err != nil {
				return result("Error: "+displayError(err), true)
			}
		}
	}
	if name == devicewire.ToolBrowserPressKey && s.sessionPort(session) == 0 && (a.Key != "Enter" || a.Selector == "" || a.HoldMS != 0) {
		return result("Error: On this page, press only Enter, with the selector of an element from browser_describe", true)
	}
	if err := s.connected(ctx); err != nil {
		return result("Error: "+displayError(err), true)
	}
	if name == devicewire.ToolBrowserClose {
		return s.closeTool(ctx, session)
	}
	if opens {
		s.leaveContext(session, port)
	}
	t, err := s.page(ctx, session, port)
	if err != nil {
		return result("Error: "+displayError(err), true)
	}
	defer s.done(t)
	t.mu.Lock()
	defer t.mu.Unlock()
	t.claim(t.ctx, session)
	callCtx, cancel := context.WithCancel(t.ctx)
	stop := context.AfterFunc(ctx, cancel)
	defer stop()
	defer cancel()
	var text string
	var image *mcp.ImageContent
	var local bool
	switch name {
	case devicewire.ToolBrowserUpload:
		text, err = t.upload(callCtx, s.opts, a)
	case devicewire.ToolBrowserScreenshot:
		local = t.showsLocalPage(callCtx)
		image, err = t.screenshot(callCtx)
		local = local && err == nil && t.showsLocalPage(callCtx)
	default:
		text, err = t.call(callCtx, name, a)
	}
	if err != nil {
		select {
		case <-t.ctx.Done():
		case <-chromedp.FromContext(t.ctx).Browser.LostConnection:
		default:
			return result("Error: "+displayError(err), true)
		}
		if s.opts.ProfileDir != "" {
			return result("Error: Chrome closed and the tab was lost; try again to open a new tab", true)
		}
		return result("Error: Chrome connection was lost; turn remote debugging on and allow the connection", true)
	}
	if image != nil {
		res := &mcp.CallToolResult{Content: []mcp.Content{image}}
		if local {
			res.Meta = mcp.Meta{devicewire.MetaLocalPage: true}
		}
		return res
	}
	return result(text, false)
}

// closeTool closes the page of the calling run: its conversation's page, or its own page for a
// run without a thread.
func (s *Server) closeTool(ctx context.Context, session *mcp.ServerSession) *mcp.CallToolResult {
	scope, _ := core.RunScopeFrom(ctx)
	s.mu.Lock()
	t := s.tabs[session]
	if scope.ThreadID != "" {
		t = s.threads[scope.ThreadID]
	}
	s.mu.Unlock()
	if t != nil {
		if err := s.closePage(t, nil); err != nil {
			return result("Error: "+displayError(err), true)
		}
	}
	return result("All browser tabs closed.", false)
}

func (s *Server) checkURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil {
		return browserError("URL must use http or https and have a host")
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if s.allowLocal {
		return nil
	}
	address, _, _ := strings.Cut(host, "%")
	ip, err := netip.ParseAddr(address)
	if err != nil {
		ip = numericIP(host)
	}
	if host == "localhost" || strings.HasSuffix(host, ".localhost") || (ip.IsValid() && restrictedAddress(ip)) {
		return errPrivateAddress
	}
	return nil
}

func numericIP(host string) netip.Addr {
	parts := strings.Split(host, ".")
	if len(parts) == 0 || len(parts) > 4 {
		return netip.Addr{}
	}
	var address uint64
	for i, part := range parts {
		base := 10
		if len(part) > 2 && strings.HasPrefix(part, "0x") {
			base = 16
			part = part[2:]
		} else if len(part) > 1 && part[0] == '0' {
			base = 8
			part = part[1:]
		}
		if part == "" {
			return netip.Addr{}
		}
		n, err := strconv.ParseUint(part, base, 32)
		if err != nil {
			return netip.Addr{}
		}
		if i < len(parts)-1 {
			if n > 255 {
				return netip.Addr{}
			}
			address += n << (8 * (3 - i))
		} else {
			if n >= uint64(1)<<(8*(5-len(parts))) {
				return netip.Addr{}
			}
			address += n
		}
	}
	return netip.AddrFrom4([4]byte{byte(address >> 24), byte(address >> 16), byte(address >> 8), byte(address)})
}

// navigationEvent asks for a fresh read of the page's URL, title and history after a
// navigation of the main frame. Called with t.eventsMu held.
func (t *tab) navigationEvent(e any) {
	switch x := e.(type) {
	case *page.EventFrameNavigated:
		if x.Frame != nil && x.Frame.ID == t.mainFrame {
			t.kickHistory()
		}
	case *page.EventNavigatedWithinDocument:
		if x.FrameID == t.mainFrame {
			t.kickHistory()
		}
	case *page.EventDomContentEventFired, *page.EventLoadEventFired:
		t.kickHistory()
	}
}

func (t *tab) event(e any) {
	t.eventsMu.Lock()
	defer t.eventsMu.Unlock()
	t.navigationEvent(e)
	if t.loopback != nil {
		t.consoleEvent(e)
	}
	switch x := e.(type) {
	case *network.EventRequestWillBeSent:
		if x.Type == network.ResourceTypeDocument && x.FrameID == t.mainFrame {
			t.requests = nil
			t.byID = make(map[string]*request)
			t.console = nil
			t.loader = x.LoaderID
		}
		if x.Request != nil && len(t.requests) < 256 {
			u, err := url.Parse(x.Request.URL)
			if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
				return
			}
			address := u.Scheme + "://" + u.Host + u.EscapedPath()
			if len(address) > 200 {
				address = address[:200]
			}
			method := x.Request.Method
			switch method {
			case "GET", "HEAD", "POST", "PUT", "DELETE", "PATCH", "OPTIONS", "CONNECT", "TRACE":
			default:
				method = "OTHER"
			}
			r := &request{id: string(x.RequestID), method: method, url: address}
			t.requests = append(t.requests, r)
			t.byID[r.id] = r
		}
	case *page.EventFrameNavigated:
		if x.Frame != nil && x.Frame.ID == t.mainFrame && x.Frame.LoaderID != t.loader {
			t.requests = nil
			t.byID = make(map[string]*request)
			t.console = nil
			t.loader = x.Frame.LoaderID
		}
	case *network.EventResponseReceived:
		if r := t.byID[string(x.RequestID)]; r != nil && x.Response != nil {
			r.status = x.Response.Status
		}
	case *network.EventDataReceived:
		if r := t.byID[string(x.RequestID)]; r != nil {
			r.bytes += x.DataLength
		}
	case *network.EventLoadingFinished:
		if r := t.byID[string(x.RequestID)]; r != nil {
			r.finished = true
		}
	case *network.EventLoadingFailed:
		if r := t.byID[string(x.RequestID)]; r != nil {
			r.finished = true
		}
	case *runtime.EventConsoleAPICalled:
		if t.loopback != nil {
			return
		}
		if len(t.console) == 5 {
			t.console = t.console[1:]
		}
		t.console = append(t.console, fmt.Sprintf("[%s]", x.Type))
	}
}
func (t *tab) call(ctx context.Context, name string, a arguments) (string, error) {
	switch name {
	case devicewire.ToolBrowserNavigate:
		return t.navigate(ctx, a)
	case devicewire.ToolBrowserReadPage:
		return t.readPage(ctx, a)
	case devicewire.ToolBrowserBack:
		return t.back(ctx)
	case devicewire.ToolBrowserDescribe:
		if a.IncludeFileInputs {
			return runBrowserScript(ctx, devicewire.BrowserUploadDescribeScript)
		}
		return runBrowserScript(ctx, devicewire.BrowserDeviceDescribeScript)
	case devicewire.ToolBrowserScroll:
		t.point(ctx, ActionScroll, "")
		return runBrowserScript(ctx, devicewire.BrowserScrollScript)
	case devicewire.ToolBrowserSettle, devicewire.ToolBrowserDownloadInfo, devicewire.ToolBrowserExpand:
		script, err := devicewire.BrowserTargetScript(name, a.Selector)
		if err != nil {
			return "", err
		}
		if name == devicewire.ToolBrowserExpand {
			t.point(ctx, ActionClick, a.Selector)
		}
		return runBrowserScript(ctx, script)
	case devicewire.ToolBrowserNetworkRequests:
		return t.networkRequests(ctx)
	case devicewire.ToolBrowserConsoleMessages:
		return t.consoleMessages()
	case devicewire.ToolBrowserClick, devicewire.ToolBrowserFill, devicewire.ToolBrowserSelectOption, devicewire.ToolBrowserPressKey:
		return t.action(ctx, name, a)
	}
	return "", browserError("Unknown tool")
}
func (t *tab) navigate(ctx context.Context, a arguments) (string, error) {
	if err := t.navigateURL(ctx, a.URL); err != nil {
		return "", err
	}
	title, err := chromedp.Run(ctx, chromedp.Title())
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("Navigated to %s — %q", a.URL, title), nil
}

func (t *tab) navigateURL(ctx context.Context, rawURL string) error {
	if err := chromedp.Do(ctx, chromedp.Navigate(rawURL)); err != nil {
		var failure *chromedp.LoadError
		if t.guarded && errors.As(err, &failure) && (failure.ErrorText == "net::ERR_SOCKS_CONNECTION_FAILED" || failure.ErrorText == "net::ERR_SOCKS_CONNECTION_HOST_UNREACHABLE") {
			if t.loopback != nil {
				return browserError(fmt.Sprintf("Could not connect. Check that the server on port %d is running, then try again. This page cannot open other local ports or private addresses", t.loopback.port))
			}
			return browserError("Navigation failed: the browser proxy refused the connection")
		}
		return browserError("Navigation failed")
	}
	return nil
}

func (t *tab) readPage(ctx context.Context, a arguments) (string, error) {
	timeout := a.TimeoutSeconds
	if timeout == 0 {
		timeout = 30
	}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(timeout)*time.Second)
	defer cancel()
	if err := t.navigateURL(ctx, a.URL); err != nil {
		return "", err
	}
	if a.WaitFor != "" {
		if err := chromedp.Do(ctx, chromedp.WaitReady(chromedp.CSS(a.WaitFor))); err != nil {
			return "", browserError("Could not find the requested element before reading the page")
		}
	}
	return runBrowserScript(ctx, browserReadPageScripts[a.Format])
}

func (t *tab) back(ctx context.Context) (string, error) {
	history, err := chromedp.Run(ctx, chromedp.NavigationEntries())
	if err != nil {
		return "", err
	}
	if history.CurrentIndex <= 0 {
		return "", browserError("No previous page")
	}
	entry := history.Entries[history.CurrentIndex-1]
	err = chromedp.Do(ctx, chromedp.Func(func(ctx context.Context, target *chromedp.Target) error {
		_, err := cdp.Call(ctx, target, page.NavigateToHistoryEntry, page.NavigateToHistoryEntryParams{EntryID: entry.ID})
		return err
	}))
	if err != nil {
		return "", err
	}
	for {
		u, e := chromedp.Run(ctx, chromedp.Location())
		if e == nil && u == entry.URL {
			return "Back to " + u, nil
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(10 * time.Millisecond):
		}
	}
}

func runBrowserScript(ctx context.Context, script string) (string, error) {
	value, err := chromedp.Run(ctx, chromedp.Evaluate[string](script))
	if err != nil {
		return "", browserError("Browser operation failed")
	}
	return value, nil
}

func (t *tab) networkRequests(ctx context.Context) (string, error) {
	deadline := time.Now().Add(500 * time.Millisecond)
	for {
		t.eventsMu.Lock()
		pending := false
		for _, r := range t.requests {
			if !r.finished {
				pending = true
				break
			}
		}
		t.eventsMu.Unlock()
		if !pending || time.Now().After(deadline) {
			break
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(10 * time.Millisecond):
		}
	}
	t.eventsMu.Lock()
	defer t.eventsMu.Unlock()
	var lines []string
	for _, r := range t.requests {
		lines = append(lines, fmt.Sprintf("[%d] %s %s (%dB)", r.status, r.method, r.url, r.bytes))
	}
	if len(lines) == 0 {
		return devicewire.BrowserNoRequests, nil
	}
	return strings.Join(lines, "\n"), nil
}

func (t *tab) consoleMessages() (string, error) {
	t.eventsMu.Lock()
	defer t.eventsMu.Unlock()
	if len(t.console) == 0 {
		return devicewire.BrowserNoConsole, nil
	}
	return strings.Join(t.console, "\n"), nil
}

func (t *tab) action(ctx context.Context, name string, a arguments) (string, error) {
	if a.Selector != "" {
		sel, _ := json.Marshal(a.Selector)
		exists, err := chromedp.Run(ctx, chromedp.Evaluate[bool]("!!document.querySelector("+string(sel)+")"))
		if err != nil {
			return "", err
		}
		if !exists {
			return "", errors.New(strings.TrimPrefix(devicewire.BrowserElementNotFound(a.Selector), "Error: "))
		}
	}
	kind := ActionType
	if name == devicewire.ToolBrowserClick {
		kind = ActionClick
	}
	t.point(ctx, kind, a.Selector)
	switch name {
	case devicewire.ToolBrowserClick:
		waitForFrames(ctx)
		clickCtx, cancel := context.WithTimeout(ctx, 750*time.Millisecond)
		clicked := false
		_, err := chromedp.RunResponse(clickCtx, chromedp.Func(func(ctx context.Context, target *chromedp.Target) error {
			_, err := chromedp.Click(a.Selector)(ctx, target)
			clicked = err == nil
			return err
		}))
		cancel()
		if err != nil && (!clicked || !errors.Is(err, context.DeadlineExceeded)) {
			return "", err
		}
		return fmt.Sprintf("Clicked '%s'", a.Selector), nil
	case devicewire.ToolBrowserFill:
		sel, _ := json.Marshal(a.Selector)
		val, _ := json.Marshal(a.Value)
		script := fmt.Sprintf(`(()=>{const e=document.querySelector(%s);e.focus();let p=e instanceof HTMLTextAreaElement?HTMLTextAreaElement.prototype:HTMLInputElement.prototype;Object.getOwnPropertyDescriptor(p,'value').set.call(e,%s);e.dispatchEvent(new Event('input',{bubbles:true}));e.dispatchEvent(new Event('change',{bubbles:true}));})()`, sel, val)
		if err := chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](script)); err != nil {
			return "", err
		}
		return fmt.Sprintf("Filled '%s' with value", a.Selector), nil
	case devicewire.ToolBrowserSelectOption:
		sel, _ := json.Marshal(a.Selector)
		val, _ := json.Marshal(a.Value)
		script := fmt.Sprintf(`(()=>{const e=document.querySelector(%s),v=%s,o=Array.from(e.options).find(x=>x.value===v||x.text===v);if(!o)throw new Error('Option not found');e.value=o.value;e.dispatchEvent(new Event('input',{bubbles:true}));e.dispatchEvent(new Event('change',{bubbles:true}));})()`, sel, val)
		if err := chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](script)); err != nil {
			return "", err
		}
		return fmt.Sprintf("Selected '%s' in '%s'", a.Value, a.Selector), nil
	case devicewire.ToolBrowserPressKey:
		waitForFrames(ctx)
		if t.loopback != nil {
			if err := t.pressKey(ctx, a); err != nil {
				return "", err
			}
			return fmt.Sprintf("Pressed key '%s'", a.Key), nil
		}
		if err := chromedp.Do(ctx, chromedp.Focus(a.Selector), chromedp.KeyEvent(kb.Enter)); err != nil {
			return "", err
		}
		return fmt.Sprintf("Pressed key '%s'", a.Key), nil
	}
	return "", browserError("Unknown tool")
}

func (t *tab) pressKey(ctx context.Context, a arguments) error {
	key := a.Key
	if key == "Space" {
		key = " "
	}
	if keysByName[key] == nil {
		return browserError(fmt.Sprintf("Unknown key %q. Use a KeyboardEvent.key value such as ArrowUp, Escape or a", a.Key))
	}
	if a.Selector != "" {
		if err := chromedp.Do(ctx, chromedp.Focus(a.Selector)); err != nil {
			return err
		}
	}
	if _, err := chromedp.Call(ctx, input.DispatchKeyEvent, keyEvent(ViewInput{Kind: InputKeyDown, Key: key})); err != nil {
		return err
	}
	select {
	case <-ctx.Done():
	case <-time.After(time.Duration(a.HoldMS) * time.Millisecond):
		waitForFrames(ctx)
	}
	_, err := chromedp.Call(t.ctx, input.DispatchKeyEvent, keyEvent(ViewInput{Kind: InputKeyUp, Key: key}))
	return err
}

// waitForFrames waits up to two seconds for the page to render two animation
// frames before input is sent, as Playwright does before a click. Chrome can
// drop input that arrives before the page is ready; an agent window on macOS
// renders few frames, so a click right after navigation often reported success
// without reaching the page.
func waitForFrames(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	_, _ = chromedp.Run(ctx, chromedp.Evaluate[chromedp.Void](`new Promise(r => requestAnimationFrame(() => requestAnimationFrame(() => r())))`, chromedp.EvalAwaitPromise))
}

type presentedError struct {
	err  error
	text string
}

func (e *presentedError) Error() string { return e.err.Error() }
func (e *presentedError) Unwrap() error { return e.err }
func browserError(text string) error {
	return &presentedError{err: errors.New(strings.ToLower(text[:1]) + text[1:]), text: text}
}
func browserErrorf(format string, err error) error {
	return &presentedError{err: fmt.Errorf(strings.ToLower(format[:1])+format[1:], err), text: fmt.Sprintf(format, err)}
}
func displayError(err error) string {
	var presented *presentedError
	if errors.As(err, &presented) {
		return presented.text
	}
	return err.Error()
}
