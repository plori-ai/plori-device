package core

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/plori-ai/plori-device/devicewire"
)

func TestSessionShutdown(t *testing.T) {
	c := new(Core)
	s := echoServer()
	started, closing, unblock := make(chan struct{}), make(chan struct{}), make(chan struct{})
	mcp.AddTool(s, &mcp.Tool{Name: "wait"}, func(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
		scope, _ := RunScopeFrom(ctx)
		close(started)
		<-scope.Ended
		close(closing)
		<-unblock
		return nil, nil, ctx.Err()
	})
	c.Register(devicewire.ServerBrowser, s)
	c.SetSettings(Settings{Browser: true})
	called := make(chan struct{})
	go func() {
		defer close(called)
		_, _ = c.Call(t.Context(), "one", devicewire.ServerBrowser, "wait", nil)
	}()
	if !ended(started, 2*time.Second) {
		t.Fatal("handler did not start")
	}
	done := make(chan struct{})
	go func() { defer close(done); c.EndRun("one") }()
	if !ended(closing, 2*time.Second) {
		close(unblock)
		t.Fatal("handler did not receive Ended")
	}
	ready := make(chan struct{})
	go func() { defer close(ready); c.hello("") }()
	if !ended(ready, time.Second) {
		close(unblock)
		t.Fatal("Core unavailable until the handler returns")
	}
	localEcho(t, c, "two", devicewire.ErrDeviceBusy)
	close(unblock)
	if !ended(done, 2*time.Second) || !ended(called, 2*time.Second) {
		t.Fatal("shutdown did not finish")
	}
	defer c.EndRun("two")
	localEcho(t, c, "two", "")
}

func TestLeaseCallback(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := new(Core)
		c.Register(devicewire.ServerBrowser, echoServer())
		c.Register(devicewire.ServerIOS, echoServer())
		c.SetSettings(Settings{Browser: true, IOS: true})
		localEcho(t, c, "one", "")
		defer c.EndRun("one")
		if _, err := c.Call(t.Context(), "one", devicewire.ServerIOS, "echo", nil); err != nil {
			t.Fatal(err)
		}
		session := localSession(c, "one")
		started, unblock := make(chan struct{}), make(chan struct{})
		OnLeaseRelease(context.WithValue(t.Context(), leaseKey{}, session), func() { close(started); <-unblock })
		released := c.release("one", true)
		<-started
		synctest.Wait()
		defer c.EndRun("two")
		localEcho(t, c, "two", devicewire.ErrDeviceBusy)
		if _, err := c.Call(t.Context(), "two", devicewire.ServerIOS, "echo", nil); err != nil {
			t.Fatalf("unrelated release blocked: %v", err)
		}
		c.EndRun("one")
		localEcho(t, c, "two", devicewire.ErrDeviceBusy)
		close(unblock)
		synctest.Wait()
		if !ended(released, time.Second) {
			t.Fatal("release did not finish")
		}
		localEcho(t, c, "two", "")
	})
}

type delayedFileHost struct {
	fileFixture
	started, unblock chan struct{}
}

func (h *delayedFileHost) AcquireFileLease() func() {
	close(h.started)
	<-h.unblock
	return h.fileFixture.AcquireFileLease()
}

func TestFileLeaseCallback(t *testing.T) {
	host := &delayedFileHost{started: make(chan struct{}), unblock: make(chan struct{})}
	host.released = make(chan struct{}, 1)
	f := newDesktopFixture(t, func(c *Core) { c.RegisterFiles(host) })
	_ = f.recv(t)
	f.send(t, fileFrame(`{"command":"x","start_id":"a"}`))
	if !ended(host.started, 2*time.Second) {
		close(host.unblock)
		t.Fatal("lease did not start")
	}
	f.send(t, devicewire.Frame{Type: devicewire.FramePing, ID: "ping"})
	if got := f.recv(t); got.Type != devicewire.FramePong {
		close(host.unblock)
		t.Fatal(got)
	}
	done := make(chan struct{})
	go func() { defer close(done); f.core.RevokeFolder("grant") }()
	if !ended(done, 2*time.Second) {
		close(host.unblock)
		t.Fatal("revocation stuck behind lease acquisition")
	}
	if got := f.recv(t); got.ID != "1" {
		close(host.unblock)
		t.Fatal(got)
	}
	close(host.unblock)
	if !ended(host.released, time.Second) || host.leases.Load() != 0 || host.starts.Load() != 0 {
		t.Fatal("late file lease was reused or lost")
	}
}

func TestSessionShutdownWhileReleasing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := new(Core)
		started, unblock := make(chan struct{}), make(chan struct{})
		s := echoServer()
		mcp.AddTool(s, &mcp.Tool{Name: "wait"}, func(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
			close(started)
			<-ctx.Done()
			<-unblock
			return nil, nil, ctx.Err()
		})
		c.Register(devicewire.ServerBrowser, s)
		c.SetSettings(Settings{Browser: true})
		go func() { _, _ = c.Call(t.Context(), "one", devicewire.ServerBrowser, "wait", nil) }()
		<-started
		ctx, cancel := context.WithCancel(t.Context())
		go func() { _, _ = c.Call(ctx, "one", devicewire.ServerBrowser, "echo", nil) }()
		synctest.Wait()
		cancel()
		c.ReleaseRun("one")
		synctest.Wait()
		localEcho(t, c, "two", devicewire.ErrDeviceBusy)
		time.Sleep(devicewire.LeaseIdle)
		synctest.Wait()
		if !ended(localSession(c, "one").closed, time.Second) {
			t.Fatal("release suppressed idle cancellation")
		}
		localEcho(t, c, "two", devicewire.ErrDeviceBusy)
		close(unblock)
		synctest.Wait()
		defer c.EndRun("two")
		localEcho(t, c, "two", "")
	})
}

func TestIOSLocalOnly(t *testing.T) {
	c := new(Core)
	c.Register(devicewire.ServerIOS, echoServer())
	c.SetSettings(Settings{IOS: true})
	if len(c.hello("").Hello.Servers) != 0 {
		t.Fatal("local iOS advertised to the relay")
	}
	for _, key := range []sessionKey{{run: "relay", server: devicewire.ServerIOS}, {run: "remote", server: devicewire.ServerIOS, local: true, remote: true}} {
		if _, _, _, fail, err := c.requestSession(t.Context(), key, "", ""); err != nil || fail != devicewire.ErrCapabilityOff {
			t.Fatalf("remote iOS access %v %v", fail, err)
		}
	}
	defer c.EndRun("local")
	if _, err := c.Call(t.Context(), "local", devicewire.ServerIOS, "echo", nil); err != nil {
		t.Fatal(err)
	}
}
