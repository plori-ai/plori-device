package core

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/plori-ai/plori-device/devicewire"
)

func TestDesktopReconnectSession(t *testing.T) {
	connections := make(chan *websocket.Conn, 3)
	done := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		connections <- conn
		<-done
		_ = conn.CloseNow()
	}))
	store := FileStore{Path: filepath.Join(t.TempDir(), "credential")}
	if err := store.Save(Credential{BaseURL: server.URL, DeviceID: "id", Secret: "secret"}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	c := &Core{BaseURL: server.URL, Store: store, Echo: true, Wait: func(context.Context, time.Duration) error { return nil }}
	finished := make(chan error, 1)
	go func() { finished <- c.Run(ctx) }()
	t.Cleanup(func() { cancel(); close(done); <-finished; server.Close() })
	receiveConn := func() *desktopFixture {
		t.Helper()
		select {
		case conn := <-connections:
			f := &desktopFixture{conn: conn, ctx: ctx, core: c}
			if hello := f.recv(t); hello.Type != devicewire.FrameHello {
				t.Fatalf("hello %+v", hello)
			}
			return f
		case <-ctx.Done():
			t.Fatal(ctx.Err())
			return nil
		}
	}
	f := receiveConn()
	f.initialize(t, devicewire.ServerEcho, "run")
	f.request(t, devicewire.ServerEcho, "run", "first", desktopCall("echo", `{"text":"before"}`))
	if got := f.recv(t); !strings.Contains(string(got.Payload), "before") {
		t.Fatalf("first: %s", got.Payload)
	}
	_ = f.conn.CloseNow()
	f = receiveConn()
	f.request(t, devicewire.ServerEcho, "run", "second", desktopCall("echo", `{"text":"after"}`))
	if got := f.recv(t); !strings.Contains(string(got.Payload), "after") {
		t.Fatalf("after reconnect: %s", got.Payload)
	}
	f.request(t, devicewire.ServerEcho, "run", "again", `{"jsonrpc":"2.0","id":99,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"test","version":"1"}}}`)
	if got := f.recv(t); !strings.Contains(string(got.Payload), `"id":99`) || !strings.Contains(string(got.Payload), `"protocolVersion"`) {
		t.Fatalf("repeated initialize: %s", got.Payload)
	}
	f.send(t, devicewire.Frame{Type: devicewire.FrameRelease, RunID: "run"})
	f.request(t, devicewire.ServerEcho, "other", "other", desktopCall("echo", `{"text":"other"}`))
	for {
		got := f.recv(t)
		if code, ok := devicewire.ResponseErrorCode(got.Payload); ok && code == devicewire.ErrDeviceBusy {
			f.request(t, devicewire.ServerEcho, "other", "other", desktopCall("echo", `{"text":"other"}`))
			continue
		}
		if !strings.Contains(string(got.Payload), "other") {
			t.Fatalf("after release: %s", got.Payload)
		}
		break
	}
	c.mu.Lock()
	_, remains := c.sessions[sessionKey{run: "run", server: devicewire.ServerEcho}]
	c.mu.Unlock()
	if remains {
		t.Fatal("released session remains")
	}
}
func TestDesktopFreshSessionCall(t *testing.T) {
	f := newDesktopFixture(t, nil)
	_ = f.recv(t)
	f.request(t, devicewire.ServerEcho, "run", "call", desktopCall("echo", `{"text":"fresh"}`))
	got := f.recv(t)
	if !strings.Contains(string(got.Payload), "fresh") {
		t.Fatalf("fresh session: %s", got.Payload)
	}
}

func TestDesktopDisconnectCancelsRequest(t *testing.T) {
	started := make(chan struct{})
	cancelled := make(chan struct{})
	serverImpl := mcp.NewServer(&mcp.Implementation{Name: "cancellation", Version: "1"}, nil)
	mcp.AddTool(serverImpl, &mcp.Tool{Name: "block"}, func(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
		close(started)
		<-ctx.Done()
		close(cancelled)
		return nil, nil, ctx.Err()
	})
	connections := make(chan *websocket.Conn, 3)
	done := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		connections <- conn
		<-done
		_ = conn.CloseNow()
	}))
	store := FileStore{Path: filepath.Join(t.TempDir(), "credential")}
	if err := store.Save(Credential{BaseURL: srv.URL, DeviceID: "id", Secret: "secret"}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	core := &Core{BaseURL: srv.URL, Store: store, Wait: func(context.Context, time.Duration) error { return nil }}
	core.Register(devicewire.ServerBrowser, serverImpl)
	core.SetSettings(Settings{Browser: true})
	finished := make(chan error, 1)
	go func() { finished <- core.Run(ctx) }()
	t.Cleanup(func() { cancel(); close(done); <-finished; srv.Close() })
	receive := func() *desktopFixture {
		t.Helper()
		select {
		case conn := <-connections:
			f := &desktopFixture{conn: conn, ctx: ctx, core: core}
			_ = f.recv(t)
			return f
		case <-ctx.Done():
			t.Fatal(ctx.Err())
			return nil
		}
	}
	f := receive()
	f.initialize(t, devicewire.ServerBrowser, "run")
	f.request(t, devicewire.ServerBrowser, "run", "block", desktopCall("block", `{}`))
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	_ = f.conn.CloseNow()
	select {
	case <-cancelled:
	case <-ctx.Done():
		t.Fatal("tool was not cancelled")
	}
	f = receive()
	f.request(t, devicewire.ServerBrowser, "run", "list", `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
	if got := f.recv(t); got.ID != "list" || !strings.Contains(string(got.Payload), "block") {
		t.Fatalf("after cancellation: %s", got.Payload)
	}
}
