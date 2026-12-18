package core

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/plori-ai/plori-device/devicewire"
)

func localEcho(t *testing.T, c *Core, run string, want devicewire.ErrorCode) {
	t.Helper()
	result, err := c.Call(t.Context(), run, devicewire.ServerBrowser, "echo", json.RawMessage(`{"text":"hello"}`))
	if want != "" {
		if !errors.Is(err, want) || err.Error() != string(want) {
			t.Fatalf("%s: got %v, want %s", run, err, want)
		}
		return
	}
	if err != nil || result == nil || result.IsError || len(result.Content) != 1 || result.Content[0].(*mcp.TextContent).Text != "hello" {
		t.Fatalf("%s: %+v, %v", run, result, err)
	}
}

func localSession(c *Core, run string) *rpcSession {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.sessions[sessionKey{run: run, server: devicewire.ServerBrowser, local: true}]
}

func TestLocalAndRelayBrowser(t *testing.T) {
	const browser = devicewire.ServerBrowser
	now := time.Now()
	f := newDesktopFixture(t, func(c *Core) {
		c.Register(browser, echoServer())
		c.SetSettings(Settings{Browser: true})
		c.leases.Now = func() time.Time { return now }
	})
	c := f.core
	defer c.EndRun("local-a")
	defer c.EndRun("local-b")
	_ = f.recv(t)
	list := func() {
		t.Helper()
		tools, err := c.Tools(f.ctx, browser)
		if err != nil || !slices.ContainsFunc(tools, func(tool *mcp.Tool) bool { return tool.Name == "echo" }) {
			t.Fatalf("tools: %v, %v", tools, err)
		}
	}
	list()
	localEcho(t, c, "local-a", "")
	first := localSession(c, "local-a")
	list()
	now = now.Add(devicewire.LeaseIdle)
	localEcho(t, c, "local-b", devicewire.ErrDeviceBusy)
	f.request(t, browser, "relay", "busy", desktopCall("echo", `{"text":"relay"}`))
	busy := f.recv(t)
	if code, _ := devicewire.ResponseErrorCode(busy.Payload); code != devicewire.ErrDeviceBusy {
		t.Fatalf("relay while held: %s", busy.Payload)
	}
	c.ReleaseRun("local-a")
	localEcho(t, c, "local-b", "")
	localEcho(t, c, "local-a", devicewire.ErrDeviceBusy)
	c.ReleaseRun("local-b")
	f.request(t, browser, "relay", "ok", desktopCall("echo", `{"text":"relay"}`))
	if got := f.recv(t); !strings.Contains(string(got.Payload), "relay") {
		t.Fatalf("relay after release: %s", got.Payload)
	}
	localEcho(t, c, "local-b", devicewire.ErrDeviceBusy)
	f.send(t, devicewire.Frame{Type: devicewire.FrameRelease, RunID: "relay"})
	for {
		_, err := c.Call(f.ctx, "local-a", browser, "echo", json.RawMessage(`{"text":"again"}`))
		if err == nil {
			break
		}
		if !errors.Is(err, devicewire.ErrDeviceBusy) {
			t.Fatal(err)
		}
		time.Sleep(time.Millisecond)
	}
	if first == nil || first != localSession(c, "local-a") {
		t.Fatal("turn end replaced the browser session")
	}
	c.EndRun("local-a")
	if localSession(c, "local-a") != nil {
		t.Fatal("session survived EndRun")
	}
	localEcho(t, c, "local-b", "")
}

func (f *desktopFixture) reconnect(t *testing.T) {
	t.Helper()
	_ = f.conn.CloseNow()
	select {
	case f.conn = <-f.connections:
	case <-f.ctx.Done():
		t.Fatal("no reconnect")
	}
	if hello := f.recv(t); hello.Type != devicewire.FrameHello {
		t.Fatalf("reconnect hello: %+v", hello)
	}
}

func TestRelaySessionSurvivesReconnect(t *testing.T) {
	const browser = devicewire.ServerBrowser
	f := newDesktopFixture(t, func(c *Core) {
		c.Wait = func(context.Context, time.Duration) error { return nil }
		c.Register(browser, echoServer())
		c.SetSettings(Settings{Browser: true})
	})
	_ = f.recv(t)
	call := func(id string) *mcp.ServerSession {
		t.Helper()
		f.request(t, browser, "relay", id, desktopCall("echo", `{"text":"hello"}`))
		if got := f.recv(t); got.ID != id || !strings.Contains(string(got.Payload), "hello") {
			t.Fatalf("%s: %s", id, got.Payload)
		}
		f.core.mu.Lock()
		defer f.core.mu.Unlock()
		return f.core.sessions[sessionKey{run: "relay", server: browser}].server
	}
	first := call("before")
	f.reconnect(t)
	localEcho(t, f.core, "local-a", devicewire.ErrDeviceBusy)
	if call("after") != first {
		t.Fatal("reconnect replaced the relay's backend MCP session")
	}
	f.stop()
	defer f.core.EndRun("local-a")
	localEcho(t, f.core, "local-a", "")
}

func TestLocalOfflineAndReconnect(t *testing.T) {
	var first *rpcSession
	f := newDesktopFixture(t, func(c *Core) {
		c.Wait = func(context.Context, time.Duration) error { return nil }
		c.Register(devicewire.ServerBrowser, echoServer())
		c.SetSettings(Settings{Browser: true})
		ctx, cancel := context.WithCancel(t.Context())
		_, err := c.Call(ctx, "local-a", devicewire.ServerBrowser, "echo", json.RawMessage(`{"text":"offline"}`))
		cancel()
		if err != nil {
			t.Fatal(err)
		}
		first = localSession(c, "local-a")
	})
	defer f.core.EndRun("local-a")
	_ = f.recv(t)
	localEcho(t, f.core, "local-a", "")
	f.reconnect(t)
	localEcho(t, f.core, "local-a", "")
	localEcho(t, f.core, "local-b", devicewire.ErrDeviceBusy)
	f.stop()
	localEcho(t, f.core, "local-a", "")
	if first == nil || first != localSession(f.core, "local-a") {
		t.Fatal("relay connection replaced the local session")
	}
	select {
	case <-first.ended:
		t.Fatal("relay shutdown ended local work")
	default:
	}
}

func TestLocalStop(t *testing.T) {
	const browser = devicewire.ServerBrowser
	c := new(Core)
	c.Register(browser, echoServer())
	localEcho(t, c, "local-a", devicewire.ErrCapabilityOff)
	c.SetSettings(Settings{Browser: true})
	localEcho(t, c, "local-a", "")
	c.ReleaseRun("local-a")
	localEcho(t, c, "local-b", "")
	c.StopServer(browser)
	for _, run := range []string{"local-a", "local-b"} {
		c.ReleaseRun(run)
		localEcho(t, c, run, devicewire.ErrCapabilityOff)
		c.EndRun(run)
	}
	localEcho(t, c, "local-a", "")
	c.SetSettings(Settings{})
	if _, err := c.Tools(t.Context(), browser); !errors.Is(err, devicewire.ErrCapabilityOff) {
		t.Fatalf("disabled tools: %v", err)
	}
	c.SetSettings(Settings{Browser: true})
	localEcho(t, c, "local-a", devicewire.ErrCapabilityOff)
	c.EndRun("local-a")
	localEcho(t, c, "local-b", "")
	c.EndRun("local-b")
}

func TestLocalLostReply(t *testing.T) {
	const browser = devicewire.ServerBrowser
	var calls atomic.Int32
	started := make(chan struct{}, 1)
	s := echoServer()
	mcp.AddTool(s, &mcp.Tool{Name: "block"}, func(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
		calls.Add(1)
		started <- struct{}{}
		<-ctx.Done()
		return nil, nil, ctx.Err()
	})
	c := new(Core)
	c.Register(browser, s)
	c.SetSettings(Settings{Browser: true})
	defer c.EndRun("local-a")
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := c.Call(ctx, "local-a", browser, "block", json.RawMessage("{}"))
		done <- err
	}()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("call never started")
	}
	released := c.release("local-a", true)
	localEcho(t, c, "local-b", devicewire.ErrDeviceBusy)
	_ = localSession(c, "local-a").conn.Close()
	select {
	case err := <-done:
		if !errors.Is(err, devicewire.ErrResultUnknown) || calls.Load() != 1 {
			t.Fatalf("lost reply: %v after %d calls", err, calls.Load())
		}
	case <-ctx.Done():
		t.Fatal("call did not end")
	}
	select {
	case <-released:
	case <-ctx.Done():
		t.Fatal("release did not end")
	}
	localEcho(t, c, "local-b", "")
	c.EndRun("local-b")
}
