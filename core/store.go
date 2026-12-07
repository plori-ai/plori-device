package core

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"

	"github.com/plori-ai/plori-device/devicewire"
	"github.com/zalando/go-keyring"
)

type Credential struct {
	BaseURL  string `json:"base_url"`
	DeviceID string `json:"device_id"`
	Secret   string `json:"credential"`
}
type CredentialStore interface {
	Load() (Credential, error)
	Save(Credential) error
	Delete() error
}

type SessionStore interface {
	Load() (devicewire.Session, error)
	Save(devicewire.Session) error
	Delete() error
}

type FileItem[T any] struct{ Path string }

type FileStore = FileItem[Credential]
type FileSessionStore = FileItem[devicewire.Session]

func (s FileItem[T]) Load() (T, error) {
	var v T
	b, err := os.ReadFile(s.Path)
	if err != nil {
		return v, err
	}
	err = json.Unmarshal(b, &v)
	return v, err
}
func (s FileItem[T]) Save(v T) error {
	if err := os.MkdirAll(filepath.Dir(s.Path), 0700); err != nil {
		return err
	}
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(s.Path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0600)
	if err != nil {
		return err
	}
	if err = f.Chmod(0600); err != nil {
		_ = f.Close()
		return err
	}
	_, err = f.Write(b)
	closeErr := f.Close()
	if err != nil {
		return err
	}
	return closeErr
}
func (s FileItem[T]) Delete() error {
	err := os.Remove(s.Path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

type Keyring interface {
	Get(service, user string) (string, error)
	Set(service, user, password string) error
	Delete(service, user string) error
}

var ErrKeyNotFound = keyring.ErrNotFound

type defaultKeyring struct{}

func (defaultKeyring) Get(service, user string) (string, error) {
	return keyring.Get(service, user)
}
func (defaultKeyring) Set(service, user, password string) error {
	return keyring.Set(service, user, password)
}
func (defaultKeyring) Delete(service, user string) error {
	return keyring.Delete(service, user)
}

type KeychainItem[T any] struct {
	Service, User string
	Keyring       Keyring
}

type KeychainStore = KeychainItem[Credential]
type KeychainSessionStore = KeychainItem[devicewire.Session]

func (s KeychainItem[T]) Load() (T, error) {
	var v T
	b, err := s.backend().Get(s.Service, s.User)
	if err != nil {
		return v, err
	}
	err = json.Unmarshal([]byte(b), &v)
	return v, err
}
func (s KeychainItem[T]) Save(v T) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return s.backend().Set(s.Service, s.User, string(b))
}
func (s KeychainItem[T]) Delete() error {
	err := s.backend().Delete(s.Service, s.User)
	if errors.Is(err, ErrKeyNotFound) {
		return nil
	}
	return err
}

func (s KeychainItem[T]) backend() Keyring {
	if s.Keyring != nil {
		return s.Keyring
	}
	return defaultKeyring{}
}
