package machinewire

import (
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
)

type Role string

const (
	RoleAdmin  Role = "admin"  // signs the list, and may do what RoleClient may
	RoleClient Role = "client" // may connect to hosts and run sessions
	RoleHost   Role = "host"   // serves sessions
)

// AlgorithmEd25519 is the only algorithm of keys and signatures.
const AlgorithmEd25519 = "ed25519"

type Device struct {
	// ID of an app is its installation ID, the uuid that it also sends as
	// devicewire.RegisterRequest.InstallID. When the device leaves the list, the server revokes that
	// registration. ID of a host is the ID of its host credential, which the server deletes.
	ID           string `json:"id"`
	Name         string `json:"name,omitempty"`
	Role         Role   `json:"role"`
	Key          []byte `json:"key"`
	KeyAlgorithm string `json:"key_algorithm"`
}

// List is every device of one account's machines.
type List struct {
	Account  string   `json:"account"`
	Revision uint64   `json:"revision"`
	Devices  []Device `json:"devices"`
}

func (l List) Device(id string) (Device, bool) {
	i := slices.IndexFunc(l.Devices, func(d Device) bool { return d.ID == id })
	if i < 0 {
		return Device{}, false
	}
	return l.Devices[i], true
}

// SignedList is a List signed by its administrator. The server stores it and passes it on. Every
// device compares Signer with the key it learned when it joined.
type SignedList struct {
	List      []byte `json:"list"` // the JSON of List, exactly as signed
	Signer    []byte `json:"signer"`
	Algorithm string `json:"algorithm"`
	Signature []byte `json:"signature"`
}

const (
	listContext  = "plori-machine-list-v1\n"
	helloContext = "plori-machine-hello-v1\n"
)

var ErrList = errors.New("invalid machine list")

// Sign refuses a list that Open would refuse.
func Sign(key ed25519.PrivateKey, list List) (SignedList, error) {
	if len(key) != ed25519.PrivateKeySize {
		return SignedList{}, errors.New("missing administrator key")
	}
	public := key.Public().(ed25519.PublicKey)
	if err := list.check(public); err != nil {
		return SignedList{}, err
	}
	raw, err := json.Marshal(list)
	if err != nil {
		return SignedList{}, err
	}
	return SignedList{List: raw, Signer: public, Algorithm: AlgorithmEd25519, Signature: ed25519.Sign(key, append([]byte(listContext), raw...))}, nil
}

// Open checks the signature and the content. It does not say whether Signer is the right one.
func (s SignedList) Open() (List, error) {
	var list List
	if s.Algorithm != AlgorithmEd25519 || len(s.Signer) != ed25519.PublicKeySize ||
		!ed25519.Verify(s.Signer, append([]byte(listContext), s.List...), s.Signature) {
		return list, fmt.Errorf("%w: signature", ErrList)
	}
	if err := json.Unmarshal(s.List, &list); err != nil {
		return List{}, fmt.Errorf("%w: %w", ErrList, err)
	}
	if err := list.check(s.Signer); err != nil {
		return List{}, err
	}
	return list, nil
}

func (l List) check(signer []byte) error {
	if l.Account == "" || l.Revision == 0 || len(l.Devices) == 0 || len(l.Devices) > MaxDevices {
		return fmt.Errorf("%w: account, revision or number of devices", ErrList)
	}
	ids, keys := make(map[string]bool), make(map[string]bool)
	var admin string
	for _, d := range l.Devices {
		if d.ID == "" || ids[d.ID] || keys[string(d.Key)] {
			return fmt.Errorf("%w: missing or repeated device", ErrList)
		}
		ids[d.ID], keys[string(d.Key)] = true, true
		switch d.Role {
		case RoleAdmin:
			if admin != "" || string(d.Key) != string(signer) {
				return fmt.Errorf("%w: the signer must be the only administrator", ErrList)
			}
			admin = d.ID
		case RoleClient, RoleHost:
		default:
			return fmt.Errorf("%w: role %q", ErrList, d.Role)
		}
	}
	if admin == "" {
		return fmt.Errorf("%w: no administrator", ErrList)
	}
	return nil
}

// HelloMessage is what a device signs to prove its key to the server.
func HelloMessage(nonce []byte, account, device string) []byte {
	return fmt.Appendf([]byte(helloContext), "%x\n%q\n%q", nonce, account, device)
}

// VerifyHello checks the hello against the device in the list.
func (d Device) VerifyHello(nonce []byte, hello Hello) bool {
	return len(nonce) >= 16 && d.Verify(HelloMessage(nonce, hello.Account, hello.Device), hello.Signature)
}

// Verify checks a signature by the device's key.
func (d Device) Verify(message, signature []byte) bool {
	return d.KeyAlgorithm == AlgorithmEd25519 && len(d.Key) == ed25519.PublicKeySize && ed25519.Verify(d.Key, message, signature)
}
