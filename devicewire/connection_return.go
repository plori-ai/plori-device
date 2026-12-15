package devicewire

import (
	"net/url"
	"strconv"
)

// The app's window has no browser cookies, so the system browser does the
// provider consent and returns to the desktop app's loopback listener at
// http://127.0.0.1:<port> + ConnectionReturnPath, or to the mobile app's App Link
// ConnectionAppReturnURI, with the query
// ReturnKindParam, ReturnStateParam and ReturnClaimParam, or ReturnKindParam and
// ReturnErrorParam. The app then completes the authorization at ConnectionClaimPath with its
// own session key; the control plane accepts the claim only from the account that started it.
const (
	ConnectionReturnPath   = "/plori-desktop/connected"
	ConnectionAppReturnURI = "https://plori.ai/app/connection-return"
	// ConnectionClaimPath (POST) takes ConnectionClaimRequest and answers ConnectionClaimResponse.
	ConnectionClaimPath = "/v1/oauth/return/claim"

	ReturnKindParam  = "kind"
	ReturnStateParam = "state"
	ReturnClaimParam = "claim"
	ReturnErrorParam = "error"
)

// ReturnKind names the flow a return belongs to.
type ReturnKind string

const (
	// ReturnConnection is a connection provider's OAuth (Connections page, a workflow or an
	// agent's request).
	ReturnConnection ReturnKind = "connection"
	// ReturnDiscord is the Discord sign-in that links a Discord account (Chat apps).
	ReturnDiscord ReturnKind = "discord"
)

// ConnectionClaimRequest completes a returned authorization.
type ConnectionClaimRequest struct {
	Kind  ReturnKind `json:"kind"`
	State string     `json:"state"`
	Claim string     `json:"claim"`
}

// ConnectionClaimResponse names what was connected. ManageURL is set when the provider has a
// page where the person chooses what the connection may access (the GitHub App's
// repository selection); the app sends the browser there.
type ConnectionClaimResponse struct {
	Provider  string `json:"provider"`
	ManageURL string `json:"manage_url,omitempty"`
}

// ValidReturnURI accepts the mobile App Link or a desktop loopback return address.
func ValidReturnURI(raw string) bool {
	if raw == ConnectionAppReturnURI {
		return true
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "http" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Opaque != "" {
		return false
	}
	if u.Hostname() != "127.0.0.1" || u.Path != ConnectionReturnPath || u.RawPath != "" {
		return false
	}
	port, err := strconv.Atoi(u.Port())
	return err == nil && port >= 1024 && port <= 65535 && strconv.Itoa(port) == u.Port()
}
