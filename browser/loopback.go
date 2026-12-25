package browser

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/log"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/cdproto/target"
	"github.com/chromedp/chromedp"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	maxConsoleMessages = 30
	maxConsoleText     = 4000
)

// A loopbackContext shares no cookies or storage with the profile; its proxy permits public addresses and one loopback port.
type loopbackContext struct {
	id    cdp.BrowserContextID
	port  uint16
	guard *networkGuard
}

func (s *Server) newLoopbackContext(conn context.Context, port uint16) (*loopbackContext, error) {
	policy := s.networkPolicy
	policy.loopbackPort = port
	guard, err := policy.start()
	if err != nil {
		return nil, err
	}
	yes := true
	r, err := chromedp.CallBrowser(conn, target.CreateBrowserContext, target.CreateBrowserContextParams{
		DisposeOnDetach: &yes, ProxyServer: "socks5://" + guard.address, ProxyBypassList: "<-loopback>",
	})
	if err != nil {
		guard.stop()
		<-guard.done
		return nil, err
	}
	return &loopbackContext{id: r.BrowserContextID, port: port, guard: guard}, nil
}

func (l *loopbackContext) close(conn context.Context) {
	if l == nil {
		return
	}
	ctx, cancel := context.WithTimeout(conn, closeWait)
	defer cancel()
	_, _ = chromedp.CallBrowser(ctx, target.DisposeBrowserContext, target.DisposeBrowserContextParams{BrowserContextID: l.id})
	l.guard.stop()
	<-l.guard.done
}

func loopbackPort(raw string) uint16 {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "http" || u.User != nil || !slices.Contains(loopbackHosts, strings.ToLower(u.Hostname())) {
		return 0
	}
	if u.Port() == "" {
		return 80
	}
	port, _ := strconv.ParseUint(u.Port(), 10, 16)
	return uint16(port)
}

// showsLocalPage is false after a localhost page opened a public site in the same context.
func (t *tab) showsLocalPage(ctx context.Context) bool {
	if t.loopback == nil {
		return false
	}
	h, err := chromedp.Call(ctx, page.GetNavigationHistory, cdp.Empty{})
	if err != nil || h.CurrentIndex < 0 || h.CurrentIndex >= int64(len(h.Entries)) {
		return false
	}
	return loopbackPort(h.Entries[h.CurrentIndex].URL) == t.loopback.port
}

func (s *Server) sessionPort(session *mcp.ServerSession) uint16 {
	s.mu.Lock()
	defer s.mu.Unlock()
	if t := s.tabs[session]; t != nil && t.loopback != nil {
		return t.loopback.port
	}
	return 0
}

func (s *Server) leaveContext(session *mcp.ServerSession, port uint16) {
	if s.sessionPort(session) == port {
		return
	}
	s.mu.Lock()
	t := s.tabs[session]
	s.mu.Unlock()
	if t != nil {
		_ = s.closePage(t, nil)
	}
}

// Called with t.eventsMu held.
func (t *tab) consoleEvent(e any) {
	var kind, text string
	switch x := e.(type) {
	case *runtime.EventConsoleAPICalled:
		kind = string(x.Type)
		parts := make([]string, len(x.Args))
		for i, arg := range x.Args {
			parts[i] = objectText(arg)
		}
		text = strings.Join(parts, " ")
	case *runtime.EventExceptionThrown:
		kind, text = "exception", x.ExceptionDetails.Text
		if x.ExceptionDetails.Exception != nil {
			text += " " + objectText(x.ExceptionDetails.Exception)
		}
	case *log.EventEntryAdded:
		kind, text = string(x.Entry.Level), strings.TrimSpace(x.Entry.Text+" "+x.Entry.URL)
	default:
		return
	}
	if len(text) > maxConsoleText {
		text = strings.ToValidUTF8(text[:maxConsoleText], "") + "…"
	}
	if len(t.console) == maxConsoleMessages {
		t.console = t.console[1:]
	}
	t.console = append(t.console, fmt.Sprintf("[%s] %s", kind, text))
}

func objectText(o *runtime.RemoteObject) string {
	if o.Type == runtime.RemoteObjectTypeString {
		var text string
		if json.Unmarshal(o.Value, &text) == nil {
			return text
		}
	}
	for _, text := range []string{o.Description, string(o.UnserializableValue), string(o.Value)} {
		if text != "" {
			return text
		}
	}
	return string(o.Type)
}
