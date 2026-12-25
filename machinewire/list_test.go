package machinewire

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"testing"
)

func newKey(t *testing.T) (ed25519.PublicKey, ed25519.PrivateKey) {
	t.Helper()
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return public, private
}

func TestSignedList(t *testing.T) {
	admin, key := newKey(t)
	host, hostKey := newKey(t)
	list := List{Account: "u1", Revision: 3, Devices: []Device{
		{ID: "desktop", Role: RoleAdmin, Key: admin, KeyAlgorithm: AlgorithmEd25519},
		{ID: "host", Role: RoleHost, Key: host, KeyAlgorithm: AlgorithmEd25519},
	}}
	signed, err := Sign(key, list)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := signed.Open(); err != nil || got.Revision != 3 || len(got.Devices) != 2 {
		t.Fatalf("open: %+v %v", got, err)
	}

	changed := list
	changed.Revision = 4
	raw, _ := json.Marshal(changed)
	for name, s := range map[string]SignedList{
		"changed content":   {List: raw, Signer: signed.Signer, Algorithm: signed.Algorithm, Signature: signed.Signature},
		"another signer":    {List: signed.List, Signer: host, Algorithm: signed.Algorithm, Signature: signed.Signature},
		"another algorithm": {List: signed.List, Signer: signed.Signer, Algorithm: "none", Signature: signed.Signature},
		"no context":        {List: signed.List, Signer: signed.Signer, Algorithm: signed.Algorithm, Signature: ed25519.Sign(key, signed.List)},
	} {
		if _, err := s.Open(); !errors.Is(err, ErrList) {
			t.Errorf("%s: %v", name, err)
		}
	}

	for name, bad := range map[string]List{
		"signed by a host": {Account: "u1", Revision: 1, Devices: []Device{{ID: "host", Role: RoleHost, Key: host}, {ID: "desktop", Role: RoleAdmin, Key: admin}}},
		"no administrator": {Account: "u1", Revision: 1, Devices: []Device{{ID: "host", Role: RoleHost, Key: host}}},
		"repeated key":     {Account: "u1", Revision: 1, Devices: []Device{{ID: "a", Role: RoleAdmin, Key: host}, {ID: "b", Role: RoleHost, Key: host}}},
		"revision zero":    {Account: "u1", Devices: list.Devices},
		"unknown role":     {Account: "u1", Revision: 1, Devices: []Device{{ID: "a", Role: "root", Key: host}}},
	} {
		if _, err := Sign(hostKey, bad); !errors.Is(err, ErrList) {
			t.Errorf("sign %s: %v", name, err)
		}
	}
}

func TestVerifyHello(t *testing.T) {
	public, key := newKey(t)
	nonce := []byte("0123456789abcdef")
	d := Device{ID: "host", Role: RoleHost, Key: public, KeyAlgorithm: AlgorithmEd25519}
	hello := Hello{Account: "u1", Device: "host", Signature: ed25519.Sign(key, HelloMessage(nonce, "u1", "host"))}
	if !d.VerifyHello(nonce, hello) {
		t.Fatal("valid hello refused")
	}
	for name, h := range map[string]Hello{
		"another account": {Account: "u2", Device: "host", Signature: hello.Signature},
		"another device":  {Account: "u1", Device: "phone", Signature: hello.Signature},
	} {
		if d.VerifyHello(nonce, h) {
			t.Errorf("%s accepted", name)
		}
	}
	if d.VerifyHello([]byte("another nonce 16"), hello) || d.VerifyHello(nil, Hello{Account: "u1", Device: "host", Signature: ed25519.Sign(key, HelloMessage(nil, "u1", "host"))}) {
		t.Error("wrong or missing nonce accepted")
	}
}
