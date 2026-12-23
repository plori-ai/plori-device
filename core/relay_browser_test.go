package core_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/plori-ai/plori-device/browser"
	"github.com/plori-ai/plori-device/core"
	"github.com/plori-ai/plori-device/devicewire"
)

func TestRelayBrowserRefusesLocalPages(t *testing.T) {
	conns := make(chan *websocket.Conn, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		conns <- c
		<-t.Context().Done()
	}))
	store := core.FileStore{Path: filepath.Join(t.TempDir(), "credential")}
	if err := store.Save(core.Credential{BaseURL: srv.URL, DeviceID: "device", Secret: "secret"}); err != nil {
		t.Fatal(err)
	}
	c := &core.Core{BaseURL: srv.URL, Store: store}
	c.Register(devicewire.ServerBrowser, browser.New(browser.Options{}).MCP())
	c.SetSettings(core.Settings{Browser: true})
	go func() { _ = c.Run(t.Context()) }()
	conn := <-conns
	conn.SetReadLimit(devicewire.MaxPayloadBytes)
	var hello devicewire.Frame
	if err := wsjson.Read(t.Context(), conn, &hello); err != nil {
		t.Fatal(err)
	}
	ask := func(thread, method, params string) string {
		t.Helper()
		if err := wsjson.Write(t.Context(), conn, devicewire.Frame{
			Type: devicewire.FrameRequest, Server: devicewire.ServerBrowser, RunID: "run", ThreadID: thread, ID: "1",
			Payload: json.RawMessage(fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":%q,"params":%s}`, method, params)),
		}); err != nil {
			t.Fatal(err)
		}
		var reply devicewire.Frame
		if err := wsjson.Read(t.Context(), conn, &reply); err != nil {
			t.Fatal(err)
		}
		return string(reply.Payload)
	}
	for _, thread := range []string{"", "thread"} {
		if tools := ask(thread, "tools/list", "{}"); !strings.Contains(tools, "browser_navigate") || strings.Contains(tools, "browser_screenshot") {
			t.Errorf("thread %q: tools = %s", thread, tools)
		}
		if got := ask(thread, "tools/call", `{"name":"browser_screenshot","arguments":{}}`); !strings.Contains(got, "Unknown tool") {
			t.Errorf("thread %q: screenshot = %s", thread, got)
		}
		if got := ask(thread, "tools/call", `{"name":"browser_navigate","arguments":{"url":"http://localhost:3000/"}}`); !strings.Contains(got, "Private or local addresses are not allowed") {
			t.Errorf("thread %q: localhost = %s", thread, got)
		}
	}
	tools, err := c.Tools(t.Context(), devicewire.ServerBrowser)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tool := range tools {
		names = append(names, tool.Name)
	}
	if !strings.Contains(strings.Join(names, " "), devicewire.ToolBrowserScreenshot) {
		t.Errorf("local tools = %v", names)
	}
}
