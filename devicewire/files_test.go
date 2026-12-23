package devicewire

import (
	"encoding/json"
	"reflect"
	"testing"
)

func checkComputerJSON[T any](t *testing.T, value T, want string) {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != want {
		t.Fatalf("%T encoded as %s, want %s", value, raw, want)
	}
	var decoded T
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(decoded, value) {
		t.Fatalf("%T round trip got %+v, want %+v", value, decoded, value)
	}
}

func TestComputerFileWireFormat(t *testing.T) {
	checkComputerJSON(t, FolderRoute{DeviceID: "d", GrantID: "g", Platform: "windows"},
		`{"device_id":"d","grant_id":"g","platform":"windows"}`)
	checkComputerJSON(t, ComputerListArgs{}, `{}`)
	checkComputerJSON(t, ComputerListArgs{Path: "src", After: "cursor"}, `{"path":"src","after":"cursor"}`)
	checkComputerJSON(t, ComputerListResult{Entries: []ComputerEntry{
		{Name: "empty", Kind: ComputerEntryFile, Size: new(int64(0))},
		{Name: "src", Kind: ComputerEntryDirectory},
	}, NextAfter: new("more")},
		`{"entries":[{"name":"empty","kind":"file","size":0},{"name":"src","kind":"directory","size":null}],"next_after":"more"}`)
	checkComputerJSON(t, ComputerListResult{Entries: []ComputerEntry{}}, `{"entries":[],"next_after":null}`)
	checkComputerJSON(t, ComputerReadArgs{Path: "a", Offset: 1, Limit: 2}, `{"path":"a","offset":1,"limit":2}`)
	checkComputerJSON(t, ComputerReadResult{Text: "bc", Size: 4, SHA256: "hash", NextOffset: new(int64(3))},
		`{"text":"bc","size":4,"sha256":"hash","next_offset":3}`)
	checkComputerJSON(t, ComputerReadResult{SHA256: "hash"}, `{"text":"","size":0,"sha256":"hash","next_offset":null}`)
	checkComputerJSON(t, ComputerWriteArgs{Path: "a", ExpectedSHA256: ComputerExpectedAbsent},
		`{"path":"a","text":"","expected_sha256":"absent"}`)
	checkComputerJSON(t, ComputerWriteResult{SHA256: "hash"}, `{"size":0,"sha256":"hash"}`)
	checkComputerJSON(t, ComputerEditArgs{Path: "a", Old: "x", New: "y", ExpectedSHA256: "hash"},
		`{"path":"a","old":"x","new":"y","expected_sha256":"hash"}`)
	checkComputerJSON(t, ComputerEditResult{Size: 1, SHA256: "updated"}, `{"size":1,"sha256":"updated"}`)
	checkComputerJSON(t, ComputerSearchArgs{Query: "x", Path: "src", After: "cursor"},
		`{"query":"x","path":"src","after":"cursor"}`)
	checkComputerJSON(t, ComputerSearchResult{Matches: []ComputerMatch{{Path: "src/a", Line: 1, Snippet: "x"}}, Skipped: 2},
		`{"matches":[{"path":"src/a","line":1,"snippet":"x"}],"next_after":null,"skipped":2}`)
	checkComputerJSON(t, ComputerError{Code: ComputerBinary, Action: "Choose text.", Size: new(int64(9))},
		`{"code":"binary","action":"Choose text.","size":9}`)
	checkComputerJSON(t, ComputerError{Code: ComputerChanged, Action: "Read again."},
		`{"code":"changed","action":"Read again."}`)
}

func TestComputerJobWireFormat(t *testing.T) {
	run := ComputerRunArgs{Command: "npm start", Cwd: "web", YieldTimeMS: new(0), TimeoutMS: new(120000), RunInBackground: true, HTTPPort: new(3000)}
	checkComputerJSON(t, ComputerRunArgs{Command: "npm test"}, `{"command":"npm test"}`)
	checkComputerJSON(t, run, `{"command":"npm start","cwd":"web","yield_time_ms":0,"timeout_ms":120000,"run_in_background":true,"http_port":3000}`)
	checkComputerJSON(t, ComputerStartArgs{ComputerRunArgs: run, StartID: "j"},
		`{"command":"npm start","cwd":"web","yield_time_ms":0,"timeout_ms":120000,"run_in_background":true,"http_port":3000,"start_id":"j"}`)
	server := ComputerJobSummary{ID: "j", State: ComputerJobRunning, RunInBackground: true, LocalURL: new("http://localhost:3000")}
	checkComputerJSON(t, ComputerRunResult{ComputerJobSummary: server, LogTail: "ready", Truncated: true},
		`{"id":"j","state":"running","run_in_background":true,"exit_code":null,"local_url":"http://localhost:3000","log_tail":"ready","truncated":true}`)
	checkComputerJSON(t, ComputerJobStatusArgs{ID: "j", WaitMS: ComputerMaxWaitMS}, `{"id":"j","wait_ms":45000}`)
	checkComputerJSON(t, ComputerJobStatusResult{ComputerJobSummary: ComputerJobSummary{ID: "build", State: ComputerJobExited, ExitCode: new(0)}},
		`{"id":"build","state":"exited","run_in_background":false,"exit_code":0,"local_url":null,"log_tail":"","truncated":false}`)
	checkComputerJSON(t, ComputerJobListArgs{}, `{}`)
	checkComputerJSON(t, ComputerJobListResult{Jobs: []ComputerJobSummary{server}},
		`{"jobs":[{"id":"j","state":"running","run_in_background":true,"exit_code":null,"local_url":"http://localhost:3000"}]}`)
	checkComputerJSON(t, ComputerJobKillArgs{ID: "j"}, `{"id":"j"}`)
	checkComputerJSON(t, ComputerJobKillResult{ID: "j", State: ComputerJobStopping, RunInBackground: true},
		`{"id":"j","state":"stopping","run_in_background":true,"exit_code":null,"local_url":null}`)
}

func TestComputerToolNames(t *testing.T) {
	got := []string{
		ToolComputerList, ToolComputerRead, ToolComputerWrite, ToolComputerEdit, ToolComputerSearch,
		ToolComputerRun, ToolComputerJobStatus, ToolComputerJobList, ToolComputerJobKill, ToolComputerViewImage,
	}
	want := []string{
		"computer_list", "computer_read", "computer_write", "computer_edit", "computer_search",
		"computer_run", "computer_job_status", "computer_job_list", "computer_job_kill", "computer_view_image",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("computer tools = %v, want %v", got, want)
	}
}

func TestComputerRunDigest(t *testing.T) {
	digest := func(args ComputerRunArgs) string {
		t.Helper()
		got, err := ComputerRunDigest(args)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	base := ComputerRunArgs{Command: "npm test"}
	want := digest(base)
	for _, raw := range []string{
		`{"command":"npm test"}`,
		`{ "yield_time_ms":1000, "command":"npm\u0020test", "cwd":".", "timeout_ms":1800000, "run_in_background":false }`,
	} {
		var args ComputerRunArgs
		if err := json.Unmarshal([]byte(raw), &args); err != nil {
			t.Fatal(err)
		}
		if digest(args) != want {
			t.Fatalf("equivalent arguments changed the digest: %s", raw)
		}
	}
	for _, mutate := range []func(*ComputerRunArgs){
		func(a *ComputerRunArgs) { a.Command += " " },
		func(a *ComputerRunArgs) { a.Cwd = "web" },
		func(a *ComputerRunArgs) { a.YieldTimeMS = new(0) },
		func(a *ComputerRunArgs) { a.TimeoutMS = new(5000) },
		func(a *ComputerRunArgs) { a.RunInBackground = true },
		func(a *ComputerRunArgs) { a.HTTPPort = new(3000) },
	} {
		changed := base
		mutate(&changed)
		if digest(changed) == want {
			t.Fatalf("changed arguments retained the digest: %+v", changed)
		}
	}
	background := ComputerRunArgs{Command: "npm start", RunInBackground: true, Cwd: "src/web"}
	unbounded := digest(background)
	background.Cwd = "./src/web/"
	if digest(background) != unbounded {
		t.Fatal("cleaning cwd changed the digest")
	}
	background.TimeoutMS = new(ComputerDefaultTimeoutMS)
	if digest(background) == unbounded {
		t.Fatal("a background job with a deadline matched an unbounded one")
	}
	for _, cwd := range []string{"/root", "C:src", "src/../web", `src\web`, "bad\x00path", "\xff"} {
		if _, err := ComputerRunDigest(ComputerRunArgs{Command: "npm test", Cwd: cwd}); err == nil {
			t.Errorf("accepted invalid cwd %q", cwd)
		}
	}
}

func TestComputerRunDigestRejectsFormatCharacters(t *testing.T) {
	for _, span := range [][2]rune{{0x202a, 0x202e}, {0x2066, 0x2069}, {0x200b, 0x200f}, {0xfeff, 0xfeff}, {0x00ad, 0x00ad}, {0xe0001, 0xe0001}} {
		for r := span[0]; r <= span[1]; r++ {
			for _, args := range []ComputerRunArgs{
				{Command: "npm" + string(r) + " test"},
				{Command: "npm test", Cwd: "src" + string(r) + "/web"},
			} {
				if _, err := ComputerRunDigest(args); err == nil {
					t.Errorf("accepted %U in command %q or cwd %q", r, args.Command, args.Cwd)
				}
			}
		}
	}
	if _, err := ComputerRunDigest(ComputerRunArgs{Command: "echo 日本語\nnpm test", Cwd: "café"}); err != nil {
		t.Fatal(err)
	}
}
