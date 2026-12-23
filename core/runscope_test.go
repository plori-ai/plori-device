package core

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/plori-ai/plori-device/devicewire"
)

// scopeServer answers the tool "scope" with the run scope of the call and reports each scope.
func scopeServer(scopes chan<- RunScope) *mcp.Server {
	s := mcp.NewServer(&mcp.Implementation{Name: "scope", Version: "1"}, nil)
	mcp.AddTool(s, &mcp.Tool{Name: "scope"}, func(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
		scope, _ := RunScopeFrom(ctx)
		scopes <- scope
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: scope.RunID + "/" + scope.ThreadID}}}, nil, nil
	})
	return s
}

func ended(ch <-chan struct{}, wait time.Duration) bool {
	select {
	case <-ch:
		return true
	case <-time.After(wait):
		return false
	}
}

func TestDesktopRunScope(t *testing.T) {
	scopes := make(chan RunScope, 8)
	f := newDesktopFixture(t, func(c *Core) {
		c.Register(devicewire.ServerBrowser, scopeServer(scopes))
		c.SetSettings(Settings{Browser: true})
	})
	_ = f.recv(t)
	call := func(run, thread string) RunScope {
		t.Helper()
		for {
			f.send(t, devicewire.Frame{Type: devicewire.FrameRequest, Server: devicewire.ServerBrowser, RunID: run, ThreadID: thread, ID: run, Payload: json.RawMessage(desktopCall("scope", "{}"))})
			got := f.recv(t)
			if code, _ := devicewire.ResponseErrorCode(got.Payload); code == devicewire.ErrDeviceBusy {
				// The previous run's release has not finished yet.
				time.Sleep(10 * time.Millisecond)
				continue
			}
			if !strings.Contains(string(got.Payload), run+"/"+thread) {
				t.Fatalf("call of %s: %s", run, got.Payload)
			}
			return <-scopes
		}
	}
	first := call("r1", "thread-1")
	if first.RunID != "r1" || first.ThreadID != "thread-1" || first.Ended == nil {
		t.Fatalf("scope %+v", first)
	}
	f.send(t, devicewire.Frame{Type: devicewire.FrameRelease, RunID: "r1"})
	old := call("r2", "")
	if old.ThreadID != "" || old.Ended != first.Ended {
		t.Fatalf("run without a thread: %+v", old)
	}
	if first.Local || old.Local {
		t.Fatal("a relay run reached the server as local")
	}
	f.send(t, devicewire.Frame{Type: devicewire.FrameRelease, RunID: "r2"})
	for {
		_, err := f.core.Call(f.ctx, "local-r", devicewire.ServerBrowser, "scope", nil)
		if errors.Is(err, devicewire.ErrDeviceBusy) {
			time.Sleep(10 * time.Millisecond)
			continue
		}
		if err != nil || !(<-scopes).Local {
			t.Fatalf("local call: %v", err)
		}
		break
	}
	f.core.ReleaseRun("local-r")
	f.core.EndRun("local-r")

	// Stop ends agent work on the server, also for a run that no longer has a session.
	f.core.StopServer(devicewire.ServerBrowser)
	if !ended(first.Ended, 2*time.Second) {
		t.Fatal("Stop did not end the browser's agent work")
	}
	next := call("r3", "thread-1")
	if ended(next.Ended, 50*time.Millisecond) {
		t.Fatal("a run after Stop started ended")
	}

	// Switching the server off ends it too.
	f.core.SetSettings(Settings{})
	if !ended(next.Ended, 2*time.Second) {
		t.Fatal("switch-off did not end the browser's agent work")
	}
	_ = f.recv(t)
	f.core.SetSettings(Settings{Browser: true})
	_ = f.recv(t)
	last := call("r4", "thread-2")
	f.stop()
	if !ended(last.Ended, 2*time.Second) {
		t.Fatal("the end of Run did not end the browser's agent work")
	}
}
