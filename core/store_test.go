package core

import (
	"errors"
	"fmt"
	"testing"

	"github.com/plori-ai/plori-device/devicewire"
)

type fakeKeyring struct {
	values map[string]string
	err    error
}

func (f *fakeKeyring) Get(service, user string) (string, error) {
	if f.err != nil {
		return "", f.err
	}
	value, ok := f.values[service+"/"+user]
	if !ok {
		return "", fmt.Errorf("missing: %w", ErrKeyNotFound)
	}
	return value, nil
}
func (f *fakeKeyring) Set(service, user, password string) error {
	if f.err != nil {
		return f.err
	}
	f.values[service+"/"+user] = password
	return nil
}
func (f *fakeKeyring) Delete(service, user string) error {
	if f.err != nil {
		return f.err
	}
	key := service + "/" + user
	if _, ok := f.values[key]; !ok {
		return fmt.Errorf("missing: %w", ErrKeyNotFound)
	}
	delete(f.values, key)
	return nil
}

func TestKeychainStoresUseInjectedKeyring(t *testing.T) {
	backend := &fakeKeyring{values: make(map[string]string)}
	creds := KeychainStore{Service: "ai.plori.desktop", User: "device", Keyring: backend}
	sessions := KeychainSessionStore{Service: "ai.plori.desktop", User: "session", Keyring: backend}
	credential := Credential{BaseURL: "https://example.com", DeviceID: "device-id", Secret: "device-secret"}
	session := devicewire.Session{APIKey: "session-secret", UserID: "user-id", AgentID: "agent-id"}
	if err := creds.Save(credential); err != nil {
		t.Fatal(err)
	}
	if err := sessions.Save(session); err != nil {
		t.Fatal(err)
	}
	if got, err := creds.Load(); err != nil || got != credential {
		t.Fatalf("credential = %+v, error = %v", got, err)
	}
	if got, err := sessions.Load(); err != nil || got != session {
		t.Fatalf("session = %+v, error = %v", got, err)
	}
	if err := creds.Delete(); err != nil {
		t.Fatal(err)
	}
	if _, err := creds.Load(); !errors.Is(err, ErrKeyNotFound) {
		t.Fatalf("missing credential error = %v", err)
	}
	if err := creds.Delete(); err != nil {
		t.Fatalf("delete missing credential: %v", err)
	}
	if got, err := sessions.Load(); err != nil || got != session {
		t.Fatalf("session after credential deletion = %+v, error = %v", got, err)
	}
	if err := sessions.Delete(); err != nil {
		t.Fatal(err)
	}
	if _, err := sessions.Load(); !errors.Is(err, ErrKeyNotFound) {
		t.Fatalf("missing session error = %v", err)
	}
}

func TestKeychainStorePropagatesBackendErrors(t *testing.T) {
	failure := errors.New("backend failure")
	backend := &fakeKeyring{err: failure}
	store := KeychainStore{Service: "service", User: "device", Keyring: backend}
	if _, err := store.Load(); !errors.Is(err, failure) {
		t.Errorf("load error = %v", err)
	}
	if err := store.Save(Credential{}); !errors.Is(err, failure) {
		t.Errorf("save error = %v", err)
	}
	if err := store.Delete(); !errors.Is(err, failure) {
		t.Errorf("delete error = %v", err)
	}
}
