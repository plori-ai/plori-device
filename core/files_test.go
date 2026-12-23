package core

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/plori-ai/plori-device/devicewire"
)

type fileFixture struct {
	Folder
	leases   atomic.Int32
	starts   atomic.Int32
	released chan struct{}
	revoked  chan struct{}
}

func (h *fileFixture) AcquireFileLease() func() {
	h.leases.Add(1)
	return func() { h.leases.Add(-1); h.released <- struct{}{} }
}
func (h *fileFixture) BorrowFolder(s RunScope) (Folder, func()) {
	if s.ThreadID != "thread" || s.FolderGrantID != "grant" || s.RunID != "run" {
		return nil, nil
	}
	return h, func() {}
}
func (h *fileFixture) Start(_ context.Context, a devicewire.ComputerStartArgs) (devicewire.ComputerRunResult, *devicewire.ComputerError) {
	h.starts.Add(1)
	return devicewire.ComputerJob{ComputerJobSummary: devicewire.ComputerJobSummary{ID: a.StartID}}, nil
}
func (h *fileFixture) ViewImage(context.Context, devicewire.ComputerViewImageArgs) (devicewire.ComputerViewImageResult, *devicewire.ComputerError) {
	return devicewire.ComputerViewImageResult{Width: 3840, Height: 2160, Data: make([]byte, devicewire.ComputerMaxImageBytes), MIMEType: "image/jpeg"}, nil
}
func (h *fileFixture) StopJobs(grant string, ids []string) []string {
	if grant == "grant" && slices.Equal(ids, []string{"a", "b"}) {
		return ids[:1]
	}
	return nil
}
func (h *fileFixture) RevokeFiles() { close(h.revoked) }

func filesFixture(t *testing.T) (*desktopFixture, *fileFixture) {
	t.Helper()
	host := &fileFixture{revoked: make(chan struct{}), released: make(chan struct{}, 8)}
	f := newDesktopFixture(t, func(c *Core) { c.Echo = false; c.RegisterFiles(host) })
	if hello := f.recv(t).Hello; hello == nil || hello.BrowserEnableCard || !slices.Equal(hello.Servers, []devicewire.Server{devicewire.ServerFiles}) {
		t.Fatalf("hello = %+v", hello)
	}
	return f, host
}

func fileFrame(args string) devicewire.Frame {
	return devicewire.Frame{Type: devicewire.FrameRequest, ID: "1", Server: devicewire.ServerFiles, ThreadID: "thread", RunID: "run", FolderGrantID: "grant", Payload: json.RawMessage(desktopCall(devicewire.ToolComputerRun, args))}
}

func TestFilesStrictScope(t *testing.T) {
	f, host := filesFixture(t)
	if _, err := f.core.Call(t.Context(), "run", devicewire.ServerFiles, devicewire.ToolComputerRun, json.RawMessage(`{"start_id":"a","command":"x"}`)); !errors.Is(err, devicewire.ErrCapabilityOff) {
		t.Fatalf("local call: %v", err)
	}
	for _, args := range []string{
		`{"command":"x"}`,
		`{"command":"x","start_id":" "}`,
		`{"command":"x","start_id":"a","COMMAND":"x"}`,
		`{"command":"x","start_id":"a","extra":0}`,
		`{"command":"x","start_id":"a","start_\u0069d":"b"}`,
		`{"command":"x","start_id":"a","timeout_ms":null}`,
		`{"command":"x","start_id":"a","cwd":false}`,
		`{"start_id":"a"}`,
	} {
		f.send(t, fileFrame(args))
		got := f.recv(t)
		var response struct{ Result mcp.CallToolResult }
		if json.Unmarshal(got.Payload, &response) != nil || !response.Result.IsError || len(response.Result.Content) != 1 {
			t.Fatalf("args %s: %s", args, got.Payload)
		}
		var problem devicewire.ComputerError
		if json.Unmarshal([]byte(response.Result.Content[0].(*mcp.TextContent).Text), &problem) != nil || problem.Code != devicewire.ComputerInvalidArgument || problem.Action == "" {
			t.Fatalf("problem: %s", got.Payload)
		}
	}
	valid := fileFrame(`{"command":"x","start_id":"a","yield_time_ms":0}`)
	for _, change := range []func(*devicewire.Frame){func(frame *devicewire.Frame) { frame.ThreadID = "other" }, func(frame *devicewire.Frame) { frame.FolderGrantID = "other" }} {
		frame := valid
		change(&frame)
		f.send(t, frame)
		if code, _ := devicewire.ResponseErrorCode(f.recv(t).Payload); code != devicewire.ErrCapabilityOff {
			t.Fatal("scope substitution allowed")
		}
	}
	if host.starts.Load() != 0 {
		t.Fatal("invalid request reached registry")
	}
	f.send(t, valid)
	got := f.recv(t)
	var response struct{ Result mcp.CallToolResult }
	if json.Unmarshal(got.Payload, &response) != nil || response.Result.IsError || len(response.Result.Content) != 1 {
		t.Fatalf("valid: %s", got.Payload)
	}
	var job devicewire.ComputerJob
	if json.Unmarshal([]byte(response.Result.Content[0].(*mcp.TextContent).Text), &job) != nil || job.ID != "a" || host.starts.Load() != 1 || host.leases.Load() != 1 {
		t.Fatalf("job: %s", got.Payload)
	}
	f.send(t, devicewire.Frame{Type: devicewire.FrameRelease, RunID: "run"})
	select {
	case <-host.released:
	case <-time.After(time.Second):
		t.Fatal("lease held after release")
	}
}

func TestFilesStopFrame(t *testing.T) {
	f, host := filesFixture(t)
	f.send(t, fileFrame(`{"command":"x","start_id":"a"}`))
	_ = f.recv(t)
	f.send(t, devicewire.Frame{Type: devicewire.FrameStopJobs, ID: "stop", FolderGrantID: "grant", JobIDs: []string{"a", "b"}})
	got := f.recv(t)
	if got.Type != devicewire.FrameJobsStopped || got.ID != "stop" || got.FolderGrantID != "grant" || !slices.Equal(got.JobIDs, []string{"a"}) {
		t.Fatalf("ack: %+v", got)
	}
	_ = f.conn.CloseNow()
	select {
	case <-host.released:
	case <-time.After(time.Second):
		t.Fatal("lease held across disconnect")
	}
}

func TestFilesRevoked(t *testing.T) {
	f, host := filesFixture(t)
	_ = f.conn.Close(websocket.StatusPolicyViolation, "the device is revoked")
	select {
	case <-host.revoked:
	case <-time.After(time.Second):
		t.Fatal("files survived credential rejection")
	}
}

func TestFilesImageFitsFrame(t *testing.T) {
	f, _ := filesFixture(t)
	f.conn.SetReadLimit(devicewire.MaxPayloadBytes + 65536)
	frame := fileFrame("")
	frame.Payload = json.RawMessage(desktopCall(devicewire.ToolComputerViewImage, `{"path":"render.png"}`))
	f.send(t, frame)
	got := f.recv(t)
	var response struct{ Result mcp.CallToolResult }
	if err := json.Unmarshal(got.Payload, &response); err != nil || response.Result.IsError || len(response.Result.Content) != 2 {
		t.Fatalf("%d byte reply: %v", len(got.Payload), err)
	}
	var facts devicewire.ComputerViewImageResult
	image, ok := response.Result.Content[1].(*mcp.ImageContent)
	if json.Unmarshal([]byte(response.Result.Content[0].(*mcp.TextContent).Text), &facts) != nil || facts.Width != 3840 || facts.Height != 2160 || !ok || image.MIMEType != "image/jpeg" || len(image.Data) != devicewire.ComputerMaxImageBytes {
		t.Fatalf("facts %+v, image %t", facts, ok)
	}
}
