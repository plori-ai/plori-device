package devicewire

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestFrameRoundTrip(t *testing.T) {
	call := json.RawMessage(`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"echo"}}`)
	result := json.RawMessage(`{"jsonrpc":"2.0","id":7,"result":{"content":[]}}`)
	frames := []Frame{
		{Type: FrameHello, Hello: &Hello{DeviceID: "d1", AppVersion: "0.1.0", Platform: "darwin", Servers: []Server{ServerBrowser, ServerEcho}}},
		{Type: FrameHello, Hello: &Hello{DeviceID: "d1", Client: ClientDesktopApp, AppVersion: "0.1.1", Platform: "darwin", Servers: []Server{ServerBrowser}}},
		{Type: FrameRequest, ID: "r1", Server: ServerEcho, RunID: "run-1", Payload: call},
		{Type: FrameRequest, Server: ServerEcho, RunID: "run-1", Payload: json.RawMessage(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)},
		{Type: FrameResponse, ID: "r1", Payload: result},
		{Type: FrameRelease, RunID: "run-1"},
		{Type: FramePing, ID: "p1"},
		{Type: FramePong, ID: "p1"},
	}
	for _, in := range frames {
		if err := in.Validate(); err != nil {
			t.Fatalf("%s: valid frame refused: %v", in.Type, err)
		}
		raw, err := json.Marshal(in)
		if err != nil {
			t.Fatalf("%s: marshal: %v", in.Type, err)
		}
		var out Frame
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatalf("%s: unmarshal: %v", in.Type, err)
		}
		if !reflect.DeepEqual(in, out) {
			t.Fatalf("%s: round trip changed the frame\n in: %+v\nout: %+v", in.Type, in, out)
		}
	}
}

func TestFolderFrames(t *testing.T) {
	for _, tc := range []struct {
		frame Frame
		want  string
	}{
		{Frame{Type: FrameRequest, ID: "r", Server: ServerFiles, RunID: "run", ThreadID: "t", FolderGrantID: "g", Payload: json.RawMessage(`{"method":"tools/call"}`)},
			`{"type":"request","id":"r","server":"files","run_id":"run","thread_id":"t","folder_grant_id":"g","payload":{"method":"tools/call"}}`},
		{Frame{Type: FrameStopJobs, FolderGrantID: "g", JobIDs: []string{"a", "b"}},
			`{"type":"stop_jobs","folder_grant_id":"g","job_ids":["a","b"]}`},
		{Frame{Type: FrameJobsStopped, FolderGrantID: "g", JobIDs: []string{"b"}},
			`{"type":"jobs_stopped","folder_grant_id":"g","job_ids":["b"]}`},
	} {
		if err := tc.frame.Validate(); err != nil {
			t.Fatalf("%s: %v", tc.frame.Type, err)
		}
		checkComputerJSON(t, tc.frame, tc.want)
	}
}

func TestLegacyRequestWithoutFolderGrant(t *testing.T) {
	const legacy = `{"type":"request","server":"browser","run_id":"run","payload":{}}`
	var frame Frame
	if err := json.Unmarshal([]byte(legacy), &frame); err != nil {
		t.Fatal(err)
	}
	if err := frame.Validate(); err != nil {
		t.Fatal(err)
	}
	checkComputerJSON(t, frame, legacy)
	frame.Server = ServerFiles
	frame.ThreadID = "t"
	if err := frame.Validate(); err == nil {
		t.Fatal("accepted files request from a peer that omitted the grant")
	}
}

func TestHelloClientField(t *testing.T) {
	raw, err := json.Marshal(Hello{DeviceID: "d1", AppVersion: "1.20.0", Platform: "linux", Servers: []Server{}})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), `"client"`) {
		t.Fatalf("hello without a client carries the key: %s", raw)
	}
	raw, err = json.Marshal(Hello{DeviceID: "d1", Client: ClientCLI, AppVersion: "1.20.0"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"client":"cli"`) {
		t.Fatalf("hello with a client: %s", raw)
	}
	// A hello from a CLI build older than the field.
	var old Hello
	if err := json.Unmarshal([]byte(`{"device_id":"d1","app_version":"1.19.0","platform":"linux","servers":[]}`), &old); err != nil {
		t.Fatal(err)
	}
	if old.Client != "" || old.AppVersion != "1.19.0" {
		t.Fatalf("old hello: %+v", old)
	}
}

func TestFrameValidateRefuses(t *testing.T) {
	big := json.RawMessage(`"` + strings.Repeat("a", MaxPayloadBytes) + `"`)
	bad := map[string]Frame{
		"unknown type":            {Type: "launch"},
		"hello without device":    {Type: FrameHello, Hello: &Hello{}},
		"hello without body":      {Type: FrameHello},
		"request without server":  {Type: FrameRequest, RunID: "r", Payload: json.RawMessage(`{}`)},
		"request without run":     {Type: FrameRequest, Server: ServerEcho, Payload: json.RawMessage(`{}`)},
		"request without payload": {Type: FrameRequest, Server: ServerEcho, RunID: "r"},
		"files without thread":    {Type: FrameRequest, Server: ServerFiles, RunID: "r", FolderGrantID: "g", Payload: json.RawMessage(`{}`)},
		"browser with grant":      {Type: FrameRequest, Server: ServerBrowser, RunID: "r", FolderGrantID: "g", Payload: json.RawMessage(`{}`)},
		"release with job ids":    {Type: FrameRelease, RunID: "r", JobIDs: []string{"j"}},
		"stop without grant":      {Type: FrameStopJobs, JobIDs: []string{"j"}},
		"stop without jobs":       {Type: FrameStopJobs, FolderGrantID: "g"},
		"ack without grant":       {Type: FrameJobsStopped, JobIDs: []string{"j"}},
		"ack with empty id":       {Type: FrameJobsStopped, FolderGrantID: "g", JobIDs: []string{"j", ""}},
		"response without id":     {Type: FrameResponse, Payload: json.RawMessage(`{}`)},
		"release without run":     {Type: FrameRelease},
		"ping without id":         {Type: FramePing},
		"oversized payload":       {Type: FrameResponse, ID: "r1", Payload: big},
	}
	for name, f := range bad {
		if err := f.Validate(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestRegistrationAndDeviceListRoundTrip(t *testing.T) {
	values := []any{
		&RegisterRequest{Name: "Work laptop", Platform: "darwin", AppVersion: "0.1.0", InstallID: "00000000000000000000000000000001"},
		&RegisterResponse{Device: Device{ID: "d1", Name: "Work laptop", Platform: "darwin", AppVersion: "0.1.0", Servers: []Server{}, CreatedAt: time.Unix(1700000000, 0).UTC()}, Credential: CredentialPrefix + "x"},
		&DeviceList{Devices: []Device{{ID: "d1", Name: "n", Platform: "linux", Online: true, Servers: []Server{ServerEcho}, CreatedAt: time.Unix(1700000000, 0).UTC(), LastSeenAt: time.Unix(1700000100, 0).UTC()}}},
	}
	for _, in := range values {
		raw, err := json.Marshal(in)
		if err != nil {
			t.Fatalf("%T: marshal: %v", in, err)
		}
		out := reflect.New(reflect.TypeOf(in).Elem()).Interface()
		if err := json.Unmarshal(raw, out); err != nil {
			t.Fatalf("%T: unmarshal: %v", in, err)
		}
		if !reflect.DeepEqual(in, out) {
			t.Fatalf("%T: round trip changed the value\n in: %+v\nout: %+v", in, in, out)
		}
	}
}

func TestErrorCodesRoundTrip(t *testing.T) {
	// The numbers are the wire contract: a Plori Desktop build that users already run
	// decides from them.
	codes := map[ErrorCode]int{ErrDeviceOffline: -32050, ErrDeviceBusy: -32051, ErrCapabilityOff: -32052, ErrResultUnknown: -32053}
	for c, want := range codes {
		n := c.RPCCode()
		if n != want {
			t.Fatalf("%s: RPC code %d, want %d", c, n, want)
		}
		back, ok := ErrorCodeFromRPC(n)
		if !ok || back != c {
			t.Fatalf("%s: maps back to %q (%v)", c, back, ok)
		}
		resp := ErrorResponse(json.RawMessage(`42`), c, "message")
		got, ok := ResponseErrorCode(resp)
		if !ok || got != c {
			t.Fatalf("%s: error response carries %q (%v): %s", c, got, ok, resp)
		}
		var decoded struct {
			JSONRPC string `json:"jsonrpc"`
			ID      int    `json:"id"`
		}
		if err := json.Unmarshal(resp, &decoded); err != nil || decoded.JSONRPC != "2.0" || decoded.ID != 42 {
			t.Fatalf("%s: error response is not a JSON-RPC response to id 42: %s", c, resp)
		}
	}
	if ErrorCode("other").RPCCode() != 0 {
		t.Fatal("an unknown code has an RPC code")
	}
	// -32601 is JSON-RPC "method not found": a server error that is not a device failure.
	if _, ok := ErrorCodeFromRPC(-32601); ok {
		t.Fatal("a JSON-RPC protocol error maps to a device failure")
	}
	if _, ok := ResponseErrorCode([]byte(`{"jsonrpc":"2.0","id":1,"result":{}}`)); ok {
		t.Fatal("a result carries a device failure")
	}
}

func TestErrorResponseWithoutUsableID(t *testing.T) {
	for _, id := range []json.RawMessage{nil, json.RawMessage(`{broken`)} {
		resp := ErrorResponse(id, ErrDeviceOffline, "offline")
		var decoded map[string]json.RawMessage
		if err := json.Unmarshal(resp, &decoded); err != nil {
			t.Fatalf("id %q: response is not JSON: %s", id, resp)
		}
		if string(decoded["id"]) != "null" {
			t.Fatalf("id %q: response id is %s, want null", id, decoded["id"])
		}
	}
}

func TestRequestID(t *testing.T) {
	id, notification, err := RequestID([]byte(`{"jsonrpc":"2.0","id":"a-1","method":"tools/call"}`))
	if err != nil || notification || string(id) != `"a-1"` {
		t.Fatalf("request: id %s notification %v err %v", id, notification, err)
	}
	for _, raw := range []string{`{"jsonrpc":"2.0","method":"notifications/initialized"}`, `{"jsonrpc":"2.0","id":null,"method":"x"}`} {
		if _, notification, err := RequestID([]byte(raw)); err != nil || !notification {
			t.Fatalf("%s: notification %v err %v", raw, notification, err)
		}
	}
	for _, raw := range []string{``, `[]`, `{"jsonrpc":"2.0","id":1,"result":{}}`, `not json`} {
		if _, _, err := RequestID([]byte(raw)); err == nil {
			t.Fatalf("%q: accepted as a JSON-RPC request", raw)
		}
	}
}

func TestAgentPathsAndKnownServers(t *testing.T) {
	if got := AgentMCPPath("d 1", ServerBrowser); got != "/v1/agent/devices/d%201/mcp/browser" {
		t.Fatalf("AgentMCPPath: %s", got)
	}
	if got := AgentReleasePath("d1"); got != "/v1/agent/devices/d1/release" {
		t.Fatalf("AgentReleasePath: %s", got)
	}
	for _, name := range []string{"browser", "android", "ios", "echo", "files"} {
		if !KnownServer(name) {
			t.Fatalf("%s is not a known server", name)
		}
	}
	if KnownServer("shell") {
		t.Fatal("shell is a known server")
	}
}
