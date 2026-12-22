package devicewire

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"time"
)

// Routes. The control plane mounts them; Plori Desktop and the Plori agent call them.
const (
	// RegisterPath (POST) turns the access token of a finished pairing into a device row
	// and its credential. Body RegisterRequest, answer RegisterResponse.
	RegisterPath = "/v1/devices"
	// ConnectPath (GET) is the device's WebSocket. It is authenticated with
	// "Authorization: Bearer <device credential>".
	ConnectPath = "/v1/devices/connect"
	// AgentDevicesPath (GET) lists the devices of the user who started the calling run.
	// It is authenticated with the run token. Answer DeviceList.
	AgentDevicesPath            = "/v1/agent/devices"
	AgentBrowserDownloadURLPath = "/v1/agent/devices/browser-download-url"
)

// AgentMCPPath is the relay endpoint the Plori agent posts one JSON-RPC message to.
func AgentMCPPath(deviceID string, server Server) string {
	return AgentDevicesPath + "/" + url.PathEscape(deviceID) + "/mcp/" + url.PathEscape(string(server))
}

// AgentReleasePath (POST) ends the calling run's leases on a device.
func AgentReleasePath(deviceID string) string {
	return AgentDevicesPath + "/" + url.PathEscape(deviceID) + "/release"
}

// Pairing. Plori Desktop runs the existing pairing flow (POST /oauth/pair, POST
// /oauth/pair/poll, POST /oauth/token) as this fixed public client, asking for this one
// scope, and exchanges the resulting access token at RegisterPath. A token of this client
// is accepted at RegisterPath only.
const (
	OAuthClientID       = "plori-desktop"
	OAuthScope          = "device"
	OAuthRedirectURI    = "http://127.0.0.1/plori-desktop/pairing"
	OAuthAppRedirectURI = "https://plori.ai/app/callback"
	// CredentialPrefix starts every device credential.
	CredentialPrefix = "plori_dev_"
)

// App sign-in. The Plori Desktop app runs the
// authorization-code flow with PKCE as OAuthClientID, with a loopback redirect
// http://127.0.0.1:<port> + OAuthLoopbackPath, and asks for OAuthScope and OAuthSessionScope.
// RegisterPath then also returns a Session for the app's window. Pairing never grants
// OAuthSessionScope: it hands its result to whoever polls.
const (
	OAuthSessionScope = "session"
	OAuthLoopbackPath = "/plori-desktop/callback"
	// ProviderHintParam on /oauth/authorize names the sign-in to start at once: google,
	// github, x or email. The login page ignores an unknown value.
	ProviderHintParam = "provider"
)

// Session is the web client session the app's window uses: a login-kind API key linked to
// the device, so revoking the device revokes it. The fields match the web sign-in answer.
type Session struct {
	APIKey  string `json:"api_key"`
	UserID  string `json:"user_id"`
	AgentID string `json:"agent_id,omitempty"`
}

// Server names one MCP server inside Plori Desktop.
type Server string

const (
	ServerBrowser Server = "browser"
	ServerAndroid Server = "android"
	ServerIOS     Server = "ios"
	// ServerEcho is the test server. Plori Desktop serves it only when started with it.
	ServerEcho Server = "echo"
)

// KnownServer reports whether name is a server this contract defines.
func KnownServer(name string) bool {
	switch Server(name) {
	case ServerBrowser, ServerAndroid, ServerIOS, ServerEcho, ServerFiles:
		return true
	}
	return false
}

// Limits and timings both ends of a hop must agree on.
const (
	// MaxPayloadBytes bounds one JSON-RPC message in either direction.
	MaxPayloadBytes = 768 << 10
	// RequestTimeout bounds one relayed request, from the relay's publish to the reply.
	RequestTimeout = 60 * time.Second
	// ReconnectWindow is how long the relay waits for an absent device to reconnect
	// before it answers device_offline.
	ReconnectWindow = 15 * time.Second
	// CallerTimeout is how long a caller of the relay waits for the HTTP answer: the
	// reconnect window, then the request, then a margin for the two network hops.
	CallerTimeout = ReconnectWindow + RequestTimeout + 15*time.Second
	// LeaseIdle ends a run's lease on a target that received no request for this long.
	LeaseIdle = 2 * time.Minute
)

// ErrorCode is one of the four device failures a caller branches on.
type ErrorCode string

const (
	// ErrDeviceOffline: the device has no connection, or is revoked. Nothing was sent.
	ErrDeviceOffline ErrorCode = "device_offline"
	// ErrDeviceBusy: another run holds the lease on the target.
	ErrDeviceBusy ErrorCode = "device_busy"
	// ErrCapabilityOff: the user has this server switched off on the device.
	ErrCapabilityOff ErrorCode = "capability_off"
	// ErrResultUnknown: the request was sent and no response arrived. The action may or
	// may not have happened; nothing is retried.
	ErrResultUnknown ErrorCode = "result_unknown"
)

// JSON-RPC error codes of the four failures, in the implementation-defined server range.
const (
	RPCDeviceOffline = -32050
	RPCDeviceBusy    = -32051
	RPCCapabilityOff = -32052
	RPCResultUnknown = -32053
)

// RPCCode returns the JSON-RPC error code of c, or 0 for an unknown code.
func (c ErrorCode) Error() string { return string(c) }

func (c ErrorCode) RPCCode() int {
	switch c {
	case ErrDeviceOffline:
		return RPCDeviceOffline
	case ErrDeviceBusy:
		return RPCDeviceBusy
	case ErrCapabilityOff:
		return RPCCapabilityOff
	case ErrResultUnknown:
		return RPCResultUnknown
	}
	return 0
}

// ErrorCodeFromRPC maps a JSON-RPC error code back to its device failure.
func ErrorCodeFromRPC(code int) (ErrorCode, bool) {
	switch code {
	case RPCDeviceOffline:
		return ErrDeviceOffline, true
	case RPCDeviceBusy:
		return ErrDeviceBusy, true
	case RPCCapabilityOff:
		return ErrCapabilityOff, true
	case RPCResultUnknown:
		return ErrResultUnknown, true
	}
	return "", false
}

// rpcHeader is the part of a JSON-RPC message this package reads.
type rpcHeader struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type rpcErrorResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Error   rpcError        `json:"error"`
}

// ErrNotJSONRPC is returned for a payload that is not one JSON-RPC object.
var ErrNotJSONRPC = errors.New("devicewire: payload is not a JSON-RPC message")

// RequestID reads the id of a JSON-RPC request. notification is true for a message with
// no id, which gets no response on any hop.
func RequestID(payload []byte) (id json.RawMessage, notification bool, err error) {
	var h rpcHeader
	if err := json.Unmarshal(payload, &h); err != nil || h.Method == "" {
		return nil, false, ErrNotJSONRPC
	}
	if len(h.ID) == 0 || bytes.Equal(h.ID, []byte("null")) {
		return nil, true, nil
	}
	return h.ID, false, nil
}

// ErrorResponse builds the JSON-RPC error response for request id carrying code.
func ErrorResponse(id json.RawMessage, code ErrorCode, message string) json.RawMessage {
	if len(id) == 0 {
		id = json.RawMessage("null")
	}
	out, err := json.Marshal(rpcErrorResponse{JSONRPC: "2.0", ID: id, Error: rpcError{Code: code.RPCCode(), Message: message}})
	if err != nil {
		// id is the only caller-supplied JSON; a malformed one is replaced so the
		// response is still valid.
		return ErrorResponse(nil, code, message)
	}
	return out
}

// ResponseErrorCode reports the device failure a JSON-RPC response carries, if any.
func ResponseErrorCode(payload []byte) (ErrorCode, bool) {
	var r struct {
		Error *rpcError `json:"error"`
	}
	if json.Unmarshal(payload, &r) != nil || r.Error == nil {
		return "", false
	}
	return ErrorCodeFromRPC(r.Error.Code)
}

// FrameType names a frame on the device WebSocket.
type FrameType string

const (
	// FrameHello (device → control plane) is the first frame of a connection, and is
	// sent again whenever a capability switch changes.
	FrameHello FrameType = "hello"
	// FrameRequest (control plane → device) carries one JSON-RPC message for a server.
	FrameRequest FrameType = "request"
	// FrameResponse (device → control plane) carries the JSON-RPC response to the
	// request frame with the same ID.
	FrameResponse FrameType = "response"
	// FrameRelease (control plane → device) ends RunID's leases.
	FrameRelease     FrameType = "release"
	FrameStopJobs    FrameType = "stop_jobs"
	FrameJobsStopped FrameType = "jobs_stopped"
	// FramePing may be sent by either end; the other answers FramePong with the same ID.
	FramePing FrameType = "ping"
	FramePong FrameType = "pong"
)

// Frame is one text message on the device WebSocket.
type Frame struct {
	Type FrameType `json:"type"`
	// ID pairs a response with its request, and a pong with its ping. A request frame
	// carrying a JSON-RPC notification has no ID and gets no response frame.
	ID string `json:"id,omitempty"`
	// Hello is set on a hello frame.
	Hello *Hello `json:"hello,omitempty"`
	// Server and RunID are set on a request frame; RunID also on a release frame.
	Server Server `json:"server,omitempty"`
	RunID  string `json:"run_id,omitempty"`
	// ThreadID is the conversation the run belongs to, on request frames. The control plane
	// sets it from the run record; the device keeps a conversation's browser page across runs
	// by it. Empty for a run without a thread and from a control plane older than this field.
	ThreadID      string   `json:"thread_id,omitempty"`
	FolderGrantID string   `json:"folder_grant_id,omitempty"`
	JobIDs        []string `json:"job_ids,omitempty"`
	// Payload is one JSON-RPC 2.0 message, on request and response frames.
	Payload json.RawMessage `json:"payload,omitempty"`
}

// Hello is what a device reports about itself.
type Hello struct {
	DeviceID string `json:"device_id"`
	// Client names the program that connects, which sets the version line AppVersion
	// belongs to. A hello without a client comes from a CLI build older than this field
	// and counts as ClientCLI.
	Client     string `json:"client,omitempty"`
	AppVersion string `json:"app_version"`
	Platform   string `json:"platform"`
	// Servers lists the servers that are switched on.
	Servers []Server `json:"servers"`
	// BrowserEnableCard reports that the app can show the card that asks the person to
	// turn Browser on, whether or not Browser is on now.
	BrowserEnableCard bool `json:"browser_enable_card,omitempty"`
}

// Clients of the device connection.
const (
	// ClientDesktopApp is the Plori Desktop app; it reports the app's semantic version.
	ClientDesktopApp = "desktop-app"
	// ClientCLI is `plori desktop`; it reports the plori CLI version.
	ClientCLI = "cli"
	// ClientAndroidApp is the Plori Android app; its versions come from the android-v<semver> tags.
	ClientAndroidApp = "android-app"
)

// Validate checks the fields a frame of its type requires.
func (f Frame) Validate() error {
	jobControl := f.Type == FrameStopJobs || f.Type == FrameJobsStopped
	if !jobControl && len(f.JobIDs) != 0 {
		return errors.New("devicewire: job ids outside a job control frame")
	}
	filesRequest := f.Type == FrameRequest && f.Server == ServerFiles
	if !jobControl && !filesRequest && f.FolderGrantID != "" {
		return errors.New("devicewire: folder grant outside a files request")
	}
	switch f.Type {
	case FrameHello:
		if f.Hello == nil || f.Hello.DeviceID == "" {
			return errors.New("devicewire: hello frame without device id")
		}
	case FrameRequest:
		if f.Server == "" || f.RunID == "" || len(f.Payload) == 0 {
			return errors.New("devicewire: request frame needs server, run id and payload")
		}
		if filesRequest && (f.ThreadID == "" || f.FolderGrantID == "") {
			return errors.New("devicewire: files request needs thread and folder grant")
		}
	case FrameStopJobs, FrameJobsStopped:
		if f.FolderGrantID == "" || len(f.JobIDs) == 0 || slices.Contains(f.JobIDs, "") {
			return errors.New("devicewire: job control needs folder grant and job ids")
		}
	case FrameResponse:
		if f.ID == "" || len(f.Payload) == 0 {
			return errors.New("devicewire: response frame needs id and payload")
		}
	case FrameRelease:
		if f.RunID == "" {
			return errors.New("devicewire: release frame without run id")
		}
	case FramePing, FramePong:
		if f.ID == "" {
			return errors.New("devicewire: ping and pong frames need an id")
		}
	default:
		return fmt.Errorf("devicewire: unknown frame type %q", f.Type)
	}
	if len(f.Payload) > MaxPayloadBytes {
		return fmt.Errorf("devicewire: payload of %d bytes exceeds %d", len(f.Payload), MaxPayloadBytes)
	}
	return nil
}

// CloseSuperseded is the WebSocket close code of a connection that a newer connection of the
// same device replaced. A device that receives it does not reconnect: another process holds
// its credential.
const CloseSuperseded = 4001

// CloseUpgradeRequired is the WebSocket close code the control plane sends when the app
// version in a hello is below the minimum for its client. The close reason names the
// minimum version. A device that receives it does not reconnect until it is updated.
const CloseUpgradeRequired = 4002

// ClientVersionHeader names the client and its version as "<client>/<version>", for example
// "desktop-app/0.2.0" (ClientDesktopApp). The Plori app sends it on every REST request it makes
// with its session key, from Go and from the page. For a request authenticated by an API key
// linked to a device, the control plane answers StatusUpgradeRequired
// when the header is missing, names another client, or carries a release version below that
// client's minimum. A version that is not a release version (dev)
// is accepted, as in the device hello.
const ClientVersionHeader = "X-Plori-Client"

// StatusUpgradeRequired is the HTTP status of that refusal (426 Upgrade Required). The body is
// the control plane's usual JSON error with code ErrCodeUpgradeRequired and the minimum version
// in the message.
const StatusUpgradeRequired = 426

// ErrCodeUpgradeRequired is the error code of a StatusUpgradeRequired answer.
const ErrCodeUpgradeRequired = "upgrade_required"

type ServerConsent struct {
	FirstEnabledAt time.Time `json:"first_enabled_at"`
	AppVersion     string    `json:"app_version"`
}

// Device is one paired computer as the REST API and the relay report it.
type Device struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Platform   string `json:"platform"`
	AppVersion string `json:"app_version"`
	// Online and Servers are live: a device with no connection is offline and reports
	// no servers.
	Online  bool     `json:"online"`
	Servers []Server `json:"servers"`
	// BrowserEnableCard is the live hello's BrowserEnableCard; false when offline.
	BrowserEnableCard bool                     `json:"browser_enable_card,omitempty"`
	CreatedAt         time.Time                `json:"created_at"`
	LastSeenAt        time.Time                `json:"last_seen_at,omitzero"`
	ServerConsents    map[Server]ServerConsent `json:"server_consents,omitempty"`
}

// DeviceList is the answer of AgentDevicesPath and of the owner's device list.
type DeviceList struct {
	Devices []Device `json:"devices"`
}

// RegisterRequest is the body of RegisterPath.
type RegisterRequest struct {
	Name       string `json:"name"`
	Platform   string `json:"platform"`
	AppVersion string `json:"app_version"`
	// InstallID is the app's persistent 16-byte ID in hex and requires the session scope.
	InstallID string `json:"install_id,omitempty"`
}

// RegisterResponse is the answer of RegisterPath. Credential is shown once.
type RegisterResponse struct {
	Device     Device `json:"device"`
	Credential string `json:"credential"`
	// Session is set when the access token carried OAuthSessionScope.
	Session *Session `json:"session,omitempty"`
}
