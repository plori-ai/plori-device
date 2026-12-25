// Package machinewire is the contract between the control plane and the computers and phones that
// one account connected to each other. The control plane passes short messages between them so
// that they can connect directly, keeps their signed list and hands out forwarding credentials.
// Session data never passes through it.
package machinewire

import (
	"encoding/json"
	"net/url"
	"time"
)

const (
	// ConnectPath (GET) is the WebSocket of every device in the list. The server's first frame is
	// FrameChallenge and the device's first frame is FrameHello. The server then sends FrameList
	// and FrameRelay, and each of them again when it changes.
	ConnectPath = "/v1/machines/connect"
	// ListPath takes the session of a signed-in Desktop. GET answers SignedList, or 404 when the
	// account has none. PUT stores a list with a higher revision. Only ReplaceParam=true lets another
	// signer replace the list.
	ListPath     = "/v1/machines/list"
	ReplaceParam = "replace"
)

// InvitationPath (POST) takes a Message for the app that shows the invitation and answers with the
// Message that app returned. It takes no credential.
func InvitationPath(id string) string {
	return "/v1/machine-invitations/" + url.PathEscape(id) + "/requests"
}

// Message is the body and the answer of InvitationPath. The server does not read the content.
type Message struct {
	Message json.RawMessage `json:"message"`
}

const (
	// MaxMessageBytes bounds Frame.Message and Message.Message.
	MaxMessageBytes = 64 << 10
	// MaxFrameBytes is the read limit of both ends of the WebSocket.
	MaxFrameBytes = 256 << 10
	// MaxDevices bounds List.Devices.
	MaxDevices = 64
	// ReplyTimeout is how long the server waits for the FrameReply to a FrameRequest.
	ReplyTimeout = 10 * time.Second
	// PingInterval is how often the server pings. A side that hears nothing for two intervals
	// may close the connection.
	PingInterval = 25 * time.Second
)

const (
	// CloseReplaced ends a connection when the same device connected again. The older end must not
	// connect again on its own.
	CloseReplaced = 4001
	// CloseRemoved ends a connection when the device is no longer in the list, the account signed it
	// out, or its hello was not valid. A device that was connected gets the current list first.
	CloseRemoved = 4003
)

type FrameType string

const (
	FrameChallenge FrameType = "challenge" // server: Nonce
	FrameHello     FrameType = "hello"     // device: Hello
	FrameList      FrameType = "list"      // server: List
	FrameRelay     FrameType = "relay"     // server: Relay
	FrameOnline    FrameType = "online"    // server, to apps: the host Device connected
	// FrameRequest asks a device. Sender: ID, Device, Message. Receiver: ID, Message, and Device is
	// the sender, or Invitation is set when the message came through InvitationPath.
	FrameRequest FrameType = "request"
	FrameReply   FrameType = "reply" // ID with Message or Error, in both directions
	// FrameInvite makes the server pass requests for Invitation to this connection until the next
	// FrameInvite or the end of the connection. Only the administrator may send it. The server
	// answers with FrameInvite when it is active. An empty Invitation ends it.
	FrameInvite FrameType = "invite"
	FrameReport FrameType = "report" // app: Report
)

type Frame struct {
	Type       FrameType       `json:"type"`
	ID         string          `json:"id,omitempty"`
	Device     string          `json:"device,omitempty"`
	Invitation string          `json:"invitation,omitempty"`
	Message    json.RawMessage `json:"message,omitempty"`
	Error      Error           `json:"error,omitempty"`
	Nonce      []byte          `json:"nonce,omitempty"`
	Hello      *Hello          `json:"hello,omitempty"`
	List       *SignedList     `json:"list,omitempty"`
	Relay      *Relay          `json:"relay,omitempty"`
	Report     *Report         `json:"report,omitempty"`
}

// Hello names the device. Signature is over HelloMessage with the device's key in the list.
type Hello struct {
	Account   string `json:"account"` // Plori user ID
	Device    string `json:"device"`
	Client    string `json:"client"` // as in devicewire.ClientVersionHeader; a host sends "host/<version>"
	Signature []byte `json:"signature"`
}

// Error is why a request has no answer. It is also the code of an InvitationPath error.
type Error string

const (
	ErrOffline Error = "offline" // the device or the invitation has no connection; nothing was delivered
	ErrRefused Error = "refused" // the device did not accept the message
	ErrTimeout Error = "timeout" // the device did not answer within ReplyTimeout
	ErrLimited Error = "limited" // the account or the address sent too many requests
)

func (e Error) Error() string { return "machine request: " + string(e) }

// Relay lists the STUN and TURN servers for a direct connection. Without Expires it has only
// servers that need no credential, and the device must connect directly. The server sends a new
// one in time, so a device does not compare Expires with its own clock.
type Relay struct {
	Servers []RelayServer `json:"servers"`
	Expires time.Time     `json:"expires,omitzero"`
}

type RelayServer struct {
	URLs       []string `json:"urls"`
	Username   string   `json:"username,omitempty"`
	Credential string   `json:"credential,omitempty"`
}

type Path string

const (
	PathDirect  Path = "direct"
	PathRelayed Path = "relayed"
	PathFailed  Path = "failed"
)

// Reason says why a connection is relayed or why it failed. The set is fixed. A failed attempt can
// also have the text of an Error.
type Reason string

const (
	ReasonClientBlocked Reason = "udp_blocked_client"  // the app's network does not let UDP through
	ReasonHostBlocked   Reason = "udp_blocked_host"    // the host's network does not let UDP through
	ReasonClientRandom  Reason = "random_ports_client" // the app's router uses another port for each destination
	ReasonHostRandom    Reason = "random_ports_host"
	ReasonBothRandom    Reason = "random_ports_both"
	ReasonUnexplained   Reason = "unexplained" // both networks look usable
	ReasonServer        Reason = "server_unreachable"
	ReasonHandshake     Reason = "handshake" // a path exists, but the device behind it is not the right one or did not answer
)

// Report is the result of one attempt to connect to a host. It holds no address.
type Report struct {
	Path   Path   `json:"path"`
	Reason Reason `json:"reason,omitempty"`
	Millis int64  `json:"ms"` // until the connection was usable, or until it failed
}
