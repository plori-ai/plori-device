package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/plori-ai/plori-device/devicewire"
)

type desktopFixture struct {
	conn        *websocket.Conn
	connections <-chan *websocket.Conn
	ctx         context.Context
	core        *Core
	// stop ends Run and waits for it to return.
	stop func()
}

func newDesktopFixture(t *testing.T, configure func(*Core)) *desktopFixture {
	t.Helper()
	accepted := make(chan *websocket.Conn, 1)
	closed := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		accepted <- c
		<-closed
		_ = c.CloseNow()
	}))
	store := FileStore{Path: filepath.Join(t.TempDir(), "credential")}
	if err := store.Save(Credential{BaseURL: srv.URL, DeviceID: "device", Secret: "secret"}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	c := &Core{BaseURL: srv.URL, Store: store, Echo: true}
	if configure != nil {
		configure(c)
	}
	finished := make(chan error, 1)
	go func() { finished <- c.Run(ctx) }()
	var conn *websocket.Conn
	select {
	case conn = <-accepted:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	var once sync.Once
	stop := func() { once.Do(func() { cancel(); <-finished }) }
	f := &desktopFixture{conn: conn, connections: accepted, ctx: ctx, core: c, stop: stop}
	t.Cleanup(func() { stop(); close(closed); srv.Close() })
	return f
}
func (f *desktopFixture) send(t *testing.T, frame devicewire.Frame) {
	t.Helper()
	if err := wsjson.Write(f.ctx, f.conn, frame); err != nil {
		t.Fatal(err)
	}
}
func (f *desktopFixture) recv(t *testing.T) devicewire.Frame {
	t.Helper()
	var frame devicewire.Frame
	if err := wsjson.Read(f.ctx, f.conn, &frame); err != nil {
		t.Fatal(err)
	}
	return frame
}
func (f *desktopFixture) request(t *testing.T, server devicewire.Server, run, id, payload string) {
	t.Helper()
	f.send(t, devicewire.Frame{Type: devicewire.FrameRequest, Server: server, RunID: run, ID: id, Payload: json.RawMessage(payload)})
}
func (f *desktopFixture) initialize(t *testing.T, server devicewire.Server, run string) {
	t.Helper()
	f.request(t, server, run, "init", `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"test","version":"1"}}}`)
	if got := f.recv(t); got.ID != "init" {
		t.Fatalf("initialize: %+v", got)
	}
	f.request(t, server, run, "", `{"jsonrpc":"2.0","method":"notifications/initialized"}`)
}
func desktopCall(name, arguments string) string {
	return fmt.Sprintf(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":%q,"arguments":%s}}`, name, arguments)
}

func TestDesktopDispatchSwitchesAndNotification(t *testing.T) {
	f := newDesktopFixture(t, func(c *Core) {
		c.Client = devicewire.ClientDesktopApp
		c.Register(devicewire.ServerBrowser, echoServer())
	})
	checkHello := func(want ...devicewire.Server) {
		t.Helper()
		var frame struct {
			Type  devicewire.FrameType `json:"type"`
			Hello struct {
				Servers           []devicewire.Server `json:"servers"`
				BrowserEnableCard bool                `json:"browser_enable_card"`
			} `json:"hello"`
		}
		if err := wsjson.Read(f.ctx, f.conn, &frame); err != nil {
			t.Fatal(err)
		}
		if frame.Type != devicewire.FrameHello || !slices.Equal(frame.Hello.Servers, want) {
			t.Fatalf("hello: %+v, want servers %v", frame, want)
		}
		if !frame.Hello.BrowserEnableCard {
			t.Errorf("hello with servers %v is missing browser_enable_card:true", frame.Hello.Servers)
		}
	}
	checkHello(devicewire.ServerEcho)
	for _, server := range []devicewire.Server{devicewire.ServerBrowser, devicewire.ServerAndroid} {
		f.request(t, server, "one", "off", `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
		got := f.recv(t)
		code, ok := devicewire.ResponseErrorCode(got.Payload)
		if !ok || code != devicewire.ErrCapabilityOff {
			t.Fatalf("off: %s", got.Payload)
		}
	}
	f.core.SetSettings(Settings{Browser: true})
	checkHello(devicewire.ServerBrowser, devicewire.ServerEcho)
	f.initialize(t, devicewire.ServerEcho, "one")
	f.send(t, devicewire.Frame{Type: devicewire.FramePing, ID: "barrier"})
	if got := f.recv(t); got.Type != devicewire.FramePong || got.ID != "barrier" {
		t.Fatalf("notification produced response: %+v", got)
	}
}
func TestDesktopConcurrentPing(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	defer close(release)
	s := mcp.NewServer(&mcp.Implementation{Name: "blocked", Version: "1"}, nil)
	mcp.AddTool(s, &mcp.Tool{Name: "block"}, func(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
		close(started)
		select {
		case <-ctx.Done():
			return nil, nil, ctx.Err()
		case <-release:
			return &mcp.CallToolResult{}, nil, nil
		}
	})
	f := newDesktopFixture(t, func(c *Core) { c.Register(devicewire.ServerBrowser, s); c.SetSettings(Settings{Browser: true}) })
	_ = f.recv(t)
	f.initialize(t, devicewire.ServerBrowser, "one")
	f.initialize(t, devicewire.ServerEcho, "two")
	f.request(t, devicewire.ServerBrowser, "one", "slow", desktopCall("block", `{}`))
	select {
	case <-started:
	case <-f.ctx.Done():
		t.Fatal(f.ctx.Err())
	}
	f.request(t, devicewire.ServerEcho, "two", "echo", desktopCall("echo", `{"text":"concurrent"}`))
	if got := f.recv(t); got.ID != "echo" || !strings.Contains(string(got.Payload), "concurrent") {
		t.Fatalf("other target: %+v", got)
	}
	f.request(t, devicewire.ServerEcho, "two", "sleep", desktopCall("sleep", `{"ms":30}`))
	f.send(t, devicewire.Frame{Type: devicewire.FramePing, ID: "ping"})
	got := f.recv(t)
	if got.Type != devicewire.FramePong || got.ID != "ping" {
		t.Fatalf("ping: %+v", got)
	}
	if got = f.recv(t); got.ID != "sleep" {
		t.Fatalf("sleep: %+v", got)
	}
}
func TestDesktopReleaseDuringRequests(t *testing.T) {
	started := make(chan struct{})
	unblock := make(chan struct{})
	s := echoServer()
	mcp.AddTool(s, &mcp.Tool{Name: "block"}, func(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
		close(started)
		select {
		case <-ctx.Done():
			return nil, nil, ctx.Err()
		case <-unblock:
			return &mcp.CallToolResult{}, nil, nil
		}
	})
	f := newDesktopFixture(t, func(c *Core) { c.Register(devicewire.ServerBrowser, s); c.SetSettings(Settings{Browser: true}) })
	_ = f.recv(t)
	f.initialize(t, devicewire.ServerBrowser, "one")
	f.request(t, devicewire.ServerBrowser, "one", "active", desktopCall("block", `{}`))
	select {
	case <-started:
	case <-f.ctx.Done():
		t.Fatal(f.ctx.Err())
	}
	f.request(t, devicewire.ServerBrowser, "one", "queued", `{"jsonrpc":"2.0","id":3,"method":"tools/list"}`)
	f.send(t, devicewire.Frame{Type: devicewire.FrameRelease, RunID: "one"})
	f.request(t, devicewire.ServerBrowser, "two", "busy", `{"jsonrpc":"2.0","id":4,"method":"tools/list"}`)
	busy := f.recv(t)
	code, ok := devicewire.ResponseErrorCode(busy.Payload)
	if busy.ID != "busy" || !ok || code != devicewire.ErrDeviceBusy {
		t.Fatalf("busy: %+v", busy)
	}
	close(unblock)
	if got := f.recv(t); got.ID != "active" {
		t.Fatalf("active: %+v", got)
	}
	if got := f.recv(t); got.ID != "queued" {
		t.Fatalf("queued: %+v", got)
	}
	for {
		f.request(t, devicewire.ServerBrowser, "two", "acquire", `{"jsonrpc":"2.0","id":5,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"test","version":"1"}}}`)
		got := f.recv(t)
		if code, ok := devicewire.ResponseErrorCode(got.Payload); !ok || code != devicewire.ErrDeviceBusy {
			var response struct {
				ID     int
				Result mcp.InitializeResult
			}
			if err := json.Unmarshal(got.Payload, &response); err != nil || got.ID != "acquire" || response.ID != 5 || response.Result.ServerInfo == nil || response.Result.ServerInfo.Name != "echo" {
				t.Fatalf("new run initialize: %s", got.Payload)
			}
			break
		}
		select {
		case <-f.ctx.Done():
			t.Fatal("lease not released")
		default:
		}
	}
	f.request(t, devicewire.ServerBrowser, "two", "echo", desktopCall("echo", `{"text":"after release"}`))
	got := f.recv(t)
	var reply struct {
		Result struct{ Content []struct{ Text string } }
	}
	if err := json.Unmarshal(got.Payload, &reply); err != nil || got.ID != "echo" || len(reply.Result.Content) != 1 || reply.Result.Content[0].Text != "after release" {
		t.Fatalf("new run tool call: %s", got.Payload)
	}
}
func TestDesktopStopsServerLease(t *testing.T) {
	for _, test := range []struct {
		server      devicewire.Server
		switchOff   bool
		interrupted devicewire.ErrorCode
	}{
		{devicewire.ServerBrowser, false, devicewire.ErrResultUnknown},
		{devicewire.ServerBrowser, true, devicewire.ErrResultUnknown},
		{devicewire.ServerAndroid, true, devicewire.ErrCapabilityOff},
	} {
		t.Run(fmt.Sprintf("%s/switchOff=%t", test.server, test.switchOff), func(t *testing.T) {
			enabled := Settings{Browser: test.server == devicewire.ServerBrowser, Android: test.server == devicewire.ServerAndroid}
			started := make(chan *mcp.ServerSession, 1)
			server := mcp.NewServer(&mcp.Implementation{Name: string(test.server), Version: "1"}, nil)
			mcp.AddTool(server, &mcp.Tool{Name: "wait"}, func(ctx context.Context, req *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
				started <- req.Session
				<-ctx.Done()
				return nil, nil, ctx.Err()
			})
			f := newDesktopFixture(t, func(c *Core) {
				c.Register(test.server, server)
				c.SetSettings(enabled)
			})
			_ = f.recv(t)
			f.request(t, test.server, "active", "call", desktopCall("wait", "{}"))
			var session *mcp.ServerSession
			select {
			case session = <-started:
			case <-f.ctx.Done():
				t.Fatal("call never started")
			}
			if test.switchOff {
				f.core.SetSettings(Settings{})
				f.core.Register(test.server, echoServer())
			} else {
				f.core.StopServer(test.server)
			}
			_ = session.Wait()
			waitingHello := test.switchOff
			waitingCall := true
			for waitingHello || waitingCall {
				frame := f.recv(t)
				switch {
				case waitingHello && frame.Type == devicewire.FrameHello:
					for _, server := range frame.Hello.Servers {
						if server == test.server {
							t.Fatal("disabled server still advertised")
						}
					}
					waitingHello = false
				case waitingCall && frame.ID == "call":
					if code, _ := devicewire.ResponseErrorCode(frame.Payload); code != test.interrupted {
						t.Fatalf("interrupted call: %s", frame.Payload)
					}
					waitingCall = false
				default:
					t.Fatalf("unexpected frame: %+v", frame)
				}
			}
			if test.switchOff {
				f.core.SetSettings(enabled)
				_ = f.recv(t)
			}
			const list = `{"jsonrpc":"2.0","id":8,"method":"tools/list"}`
			f.request(t, test.server, "active", "retry", list)
			if got := f.recv(t); got.ID != "retry" {
				t.Fatal(got)
			} else if code, _ := devicewire.ResponseErrorCode(got.Payload); code != devicewire.ErrCapabilityOff {
				t.Fatalf("stopped run: %s", got.Payload)
			}
			f.request(t, devicewire.ServerEcho, "active", "other-server", desktopCall("echo", `{"text":"still available"}`))
			if got := f.recv(t); !strings.Contains(string(got.Payload), "still available") {
				t.Fatalf("unaffected target: %s", got.Payload)
			}
			f.request(t, test.server, "next", "list", list)
			tool := "wait"
			if test.switchOff {
				tool = "echo"
			}
			if got := f.recv(t); !strings.Contains(string(got.Payload), `"name":"`+tool+`"`) {
				t.Fatalf("new run: %s", got.Payload)
			}
		})
	}
}

func TestDesktopPayloadLimit(t *testing.T) {
	s := mcp.NewServer(&mcp.Implementation{Name: "large", Version: "1"}, nil)
	mcp.AddTool(s, &mcp.Tool{Name: "large"}, func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, any, error) {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: strings.Repeat("x", devicewire.MaxPayloadBytes)}}}, nil, nil
	})
	f := newDesktopFixture(t, func(c *Core) { c.Register(devicewire.ServerBrowser, s); c.SetSettings(Settings{Browser: true}) })
	_ = f.recv(t)
	f.initialize(t, devicewire.ServerBrowser, "one")
	f.request(t, devicewire.ServerBrowser, "one", "large", desktopCall("large", `{}`))
	got := f.recv(t)
	code, ok := devicewire.ResponseErrorCode(got.Payload)
	if got.ID != "large" || !ok || code != devicewire.ErrResultUnknown || len(got.Payload) > devicewire.MaxPayloadBytes {
		t.Fatalf("invalid payload %s", got.Payload)
	}
	oversized := desktopCall("large", fmt.Sprintf(`{"value":%q}`, strings.Repeat("x", devicewire.MaxPayloadBytes)))
	f.request(t, devicewire.ServerBrowser, "one", "oversized", oversized)
	if _, response, err := f.conn.Read(f.ctx); !errors.Is(err, io.EOF) || f.ctx.Err() != nil {
		t.Fatalf("oversized request: want peer disconnect, got response %q, read error %v, context error %v", response, err, f.ctx.Err())
	}
}

func TestDesktopDispatchAndroidRunsIndependently(t *testing.T) {
	f := newDesktopFixture(t, func(c *Core) {
		c.Register(devicewire.ServerAndroid, echoServer())
		c.SetSettings(Settings{Android: true})
	})
	_ = f.recv(t)
	for _, run := range []string{"one", "two"} {
		f.request(t, devicewire.ServerAndroid, run, run, desktopCall("echo", fmt.Sprintf(`{"text":%q}`, run)))
		got := f.recv(t)
		var reply struct {
			Result struct{ Content []struct{ Text string } }
		}
		if json.Unmarshal(got.Payload, &reply) != nil || len(reply.Result.Content) != 1 || reply.Result.Content[0].Text != run {
			t.Fatalf("run %s: %s", run, got.Payload)
		}
	}
}
