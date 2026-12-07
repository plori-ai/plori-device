package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/plori-ai/plori-device/devicewire"
)

type recordingTransport struct{ calls int }

func (r *recordingTransport) RoundTrip(*http.Request) (*http.Response, error) {
	r.calls++
	return &http.Response{StatusCode: http.StatusNoContent, Body: http.NoBody}, nil
}

func TestDesktopAccount(t *testing.T) {
	var calls []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.Method+" "+r.URL.Path)
		if r.Header.Get("Authorization") != "Bearer plori_sk_test" {
			w.WriteHeader(401)
			return
		}
		if r.Header.Get(devicewire.ClientVersionHeader) != "desktop-app/0.2.0" {
			t.Errorf("client header = %q", r.Header.Get(devicewire.ClientVersionHeader))
		}
		switch r.Method + " " + r.URL.Path {
		case "GET /v1/devices":
			fmt.Fprint(w, `{"devices":[{"id":"123","name":"Mac"}]}`)
		case "PATCH /v1/devices/123":
			var body struct{ Name string }
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || r.Header.Get("Content-Type") != "application/json" {
				t.Errorf("rename body: %v", err)
			}
			if body.Name == "" {
				w.WriteHeader(400)
				fmt.Fprint(w, `{"error":"name must contain 1 to 80 characters"}`)
				return
			}
			fmt.Fprintf(w, `{"id":"123","name":%q}`, body.Name)
		case "DELETE /v1/devices/123":
			w.WriteHeader(204)
		default:
			w.WriteHeader(404)
		}
	}))
	defer server.Close()
	ctx := context.Background()
	a := Account{BaseURL: server.URL + "/", APIKey: "plori_sk_test", Version: "0.2.0"}

	devices, err := a.Devices(ctx)
	if err != nil || len(devices) != 1 || devices[0].Name != "Mac" {
		t.Fatalf("devices: %+v, %v", devices, err)
	}
	d, err := a.RenameDevice(ctx, "123", "Studio")
	if err != nil || d.Name != "Studio" {
		t.Fatalf("rename: %+v, %v", d, err)
	}
	if _, err := a.RenameDevice(ctx, "123", ""); err == nil || !strings.Contains(err.Error(), "1 to 80 characters") {
		t.Fatalf("rename error: %v", err)
	}
	if err := a.RevokeDevice(ctx, "123"); err != nil {
		t.Fatal(err)
	}
	if err := (Account{BaseURL: server.URL, APIKey: "wrong"}).RevokeDevice(ctx, "123"); err == nil || !strings.Contains(err.Error(), "HTTP 401") {
		t.Fatalf("revoke with a wrong key: %v", err)
	}
	transport := &recordingTransport{}
	remote := Account{BaseURL: "http://example.test", APIKey: "plori_sk_test", HTTPClient: &http.Client{Transport: transport}}
	err = remote.RevokeDevice(ctx, "123")
	if err == nil || !strings.Contains(err.Error(), "credentials require HTTPS") || transport.calls != 0 {
		t.Fatalf("remote HTTP revoke: error %v, transport calls %d", err, transport.calls)
	}
	if len(calls) != 5 {
		t.Fatalf("calls: %v", calls)
	}
}

func TestAccountUpgradeRequired(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(devicewire.StatusUpgradeRequired) }))
	defer server.Close()
	a := Account{BaseURL: server.URL, APIKey: "key", Version: "0.2.0"}
	ctx := context.Background()
	_, err := a.Devices(ctx)
	if !errors.Is(err, ErrUpgradeRequired) {
		t.Fatalf("Devices: %v", err)
	}
	_, err = a.RenameDevice(ctx, "id", "name")
	if !errors.Is(err, ErrUpgradeRequired) {
		t.Fatalf("RenameDevice: %v", err)
	}
	if err = a.RevokeDevice(ctx, "id"); !errors.Is(err, ErrUpgradeRequired) {
		t.Fatalf("RevokeDevice: %v", err)
	}
}
