package devicewire

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"path"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const ServerFiles Server = "files"

const (
	ToolComputerList      = "computer_list"
	ToolComputerRead      = "computer_read"
	ToolComputerWrite     = "computer_write"
	ToolComputerEdit      = "computer_edit"
	ToolComputerSearch    = "computer_search"
	ToolComputerRun       = "computer_run"
	ToolComputerJobStatus = "computer_job_status"
	ToolComputerJobList   = "computer_job_list"
	ToolComputerJobKill   = "computer_job_kill"
	ToolComputerViewImage = "computer_view_image"
)

const (
	ComputerMaxPathBytes     = 4096
	ComputerMaxFileBytes     = 1 << 20
	ComputerDefaultReadBytes = 32 << 10
	ComputerMaxReadBytes     = 64 << 10
	ComputerMaxTextBytes     = 64 << 10
	ComputerMaxPageItems     = 100
	ComputerMaxPageBytes     = 64 << 10
	ComputerMaxSnippetBytes  = 256
	ComputerMaxScanBytes     = 16 << 20
	ComputerScanTimeout      = 5 * time.Second
	ComputerExpectedAbsent   = "absent"
)

const (
	ComputerMaxImageFileBytes = 64 << 20
	ComputerMaxImagePixels    = 50_000_000
	ComputerMaxImageEdge      = 2000
	// Base64 text and the JSON-RPC envelope share MaxPayloadBytes.
	ComputerMaxImageBytes = (MaxPayloadBytes - 4<<10) / 4 * 3
)

const (
	ComputerMaxCommandBytes  = 8 << 10
	ComputerMaxJobIDBytes    = 128
	ComputerDefaultYieldMS   = 1000
	ComputerMaxYieldMS       = 10000
	ComputerMaxWaitMS        = 45000
	ComputerDefaultTimeoutMS = 30 * 60 * 1000
	ComputerJobQuietPeriod   = 5 * time.Second
	ComputerJobShortPolls    = 2
	ComputerJobRingBytes     = 8 << 10
	ComputerMaxLiveJobs      = 8
	ComputerMaxFinishedJobs  = 20
	ComputerMinHTTPPort      = 1
	ComputerMaxHTTPPort      = 65535
	ComputerProbeTimeout     = time.Second
)

type FolderRoute struct {
	DeviceID string `json:"device_id"`
	GrantID  string `json:"grant_id"`
	Platform string `json:"platform"`
}

const (
	ComputerEntryFile      = "file"
	ComputerEntryDirectory = "directory"
)

type ComputerEntry struct {
	Name string `json:"name"`
	Kind string `json:"kind"`
	Size *int64 `json:"size"`
}

type ComputerListArgs struct {
	Path  string `json:"path,omitempty"`
	After string `json:"after,omitempty"`
}

type ComputerListResult struct {
	Entries   []ComputerEntry `json:"entries"`
	NextAfter *string         `json:"next_after"`
}

type ComputerReadArgs struct {
	Path   string `json:"path"`
	Offset int64  `json:"offset,omitempty"`
	Limit  int    `json:"limit,omitempty"`
}

type ComputerReadResult struct {
	Text       string `json:"text"`
	Size       int64  `json:"size"`
	SHA256     string `json:"sha256"`
	NextOffset *int64 `json:"next_offset"`
}

type ComputerWriteArgs struct {
	Path           string `json:"path"`
	Text           string `json:"text"`
	ExpectedSHA256 string `json:"expected_sha256"`
}

type ComputerWriteResult struct {
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

type ComputerEditArgs struct {
	Path           string `json:"path"`
	Old            string `json:"old"`
	New            string `json:"new"`
	ExpectedSHA256 string `json:"expected_sha256"`
}

type ComputerEditResult = ComputerWriteResult

type ComputerMatch struct {
	Path    string `json:"path"`
	Line    int    `json:"line"`
	Snippet string `json:"snippet"`
}

type ComputerSearchArgs struct {
	Query string `json:"query"`
	Path  string `json:"path,omitempty"`
	After string `json:"after,omitempty"`
}

type ComputerSearchResult struct {
	Matches   []ComputerMatch `json:"matches"`
	NextAfter *string         `json:"next_after"`
	Skipped   int             `json:"skipped"`
}

type ComputerRunArgs struct {
	Command         string `json:"command"`
	Cwd             string `json:"cwd,omitempty"`
	YieldTimeMS     *int   `json:"yield_time_ms,omitempty"`
	TimeoutMS       *int   `json:"timeout_ms,omitempty"`
	RunInBackground bool   `json:"run_in_background,omitempty"`
	HTTPPort        *int   `json:"http_port,omitempty"`
}

type ComputerStartArgs struct {
	ComputerRunArgs
	StartID string `json:"start_id"`
}

type ComputerJobState string

const (
	ComputerJobRunning  ComputerJobState = "running"
	ComputerJobStopping ComputerJobState = "stopping"
	ComputerJobExited   ComputerJobState = "exited"
	ComputerJobKilled   ComputerJobState = "killed"
	ComputerJobTimedOut ComputerJobState = "timed_out"
)

type ComputerJobSummary struct {
	ID              string           `json:"id"`
	State           ComputerJobState `json:"state"`
	RunInBackground bool             `json:"run_in_background"`
	ExitCode        *int             `json:"exit_code"`
	LocalURL        *string          `json:"local_url"`
}

type ComputerJob struct {
	ComputerJobSummary
	LogTail   string `json:"log_tail"`
	Truncated bool   `json:"truncated"`
}

type ComputerRunResult = ComputerJob

type ComputerJobStatusArgs struct {
	ID     string `json:"id"`
	WaitMS int    `json:"wait_ms,omitempty"`
}

type ComputerJobStatusResult = ComputerJob

type ComputerJobListArgs struct{}

type ComputerJobListResult struct {
	Jobs []ComputerJobSummary `json:"jobs"`
}

type ComputerJobKillArgs struct {
	ID string `json:"id"`
}

type ComputerJobKillResult = ComputerJobSummary

type ComputerViewImageArgs struct {
	Path string `json:"path"`
}

type ComputerViewImageResult struct {
	Width       int    `json:"width"`
	Height      int    `json:"height"`
	Size        int64  `json:"size"`
	SHA256      string `json:"sha256"`
	ShownWidth  int    `json:"shown_width"`
	ShownHeight int    `json:"shown_height"`
	Data        []byte `json:"-"`
	MIMEType    string `json:"-"`
}

type ComputerErrorCode string

const (
	ComputerInvalidArgument ComputerErrorCode = "invalid_argument"
	ComputerAccessDenied    ComputerErrorCode = "access_denied"
	ComputerGrantRevoked    ComputerErrorCode = "grant_revoked"
	ComputerNotFound        ComputerErrorCode = "not_found"
	ComputerBinary          ComputerErrorCode = "binary"
	ComputerTooLarge        ComputerErrorCode = "too_large"
	ComputerInvalidImage    ComputerErrorCode = "invalid_image"
	ComputerChanged         ComputerErrorCode = "changed"
	ComputerMatchCount      ComputerErrorCode = "match_count"
	ComputerDenied          ComputerErrorCode = "denied"
	ComputerStartFailed     ComputerErrorCode = "start_failed"
	ComputerCancelled       ComputerErrorCode = "cancelled"
	ComputerIOError         ComputerErrorCode = "io_error"
	ComputerDeviceBusy      ComputerErrorCode = "device_busy"
)

type ComputerError struct {
	Code   ComputerErrorCode `json:"code"`
	Action string            `json:"action"`
	Size   *int64            `json:"size,omitempty"`
}

func (e *ComputerError) Error() string { return e.Action }

func ComputerRunDigest(args ComputerRunArgs) (string, error) {
	if !utf8.ValidString(args.Command) || !utf8.ValidString(args.Cwd) {
		return "", errors.New("devicewire: computer_run requires UTF-8")
	}
	isFormat := func(r rune) bool { return unicode.Is(unicode.Cf, r) }
	if strings.ContainsFunc(args.Command, isFormat) || strings.ContainsFunc(args.Cwd, isFormat) {
		return "", &ComputerError{Code: ComputerInvalidArgument, Action: "Remove invisible characters from the command and working folder and try again."}
	}
	if path.IsAbs(args.Cwd) || strings.ContainsAny(args.Cwd, "\\:\x00") || strings.Contains("/"+args.Cwd+"/", "/../") {
		return "", errors.New("devicewire: computer_run requires a folder-relative cwd")
	}
	args.Cwd = path.Clean(args.Cwd)
	if args.YieldTimeMS == nil {
		args.YieldTimeMS = new(ComputerDefaultYieldMS)
	}
	if args.TimeoutMS == nil && !args.RunInBackground {
		args.TimeoutMS = new(ComputerDefaultTimeoutMS)
	}
	raw, err := json.Marshal(args)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}
