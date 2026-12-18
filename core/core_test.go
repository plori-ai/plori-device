package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/plori-ai/plori-device/devicewire"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestDesktopPair(t *testing.T) {
	for _, outcome := range []string{"approved", "expired_token", "access_denied"} {
		t.Run(outcome, func(t *testing.T) {
			var state string
			polls := 0
			var intervals []time.Duration
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/oauth/pair":
					var in struct {
						AuthorizationURL string `json:"authorization_url"`
					}
					if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
						t.Error(err)
					}
					u, _ := url.Parse(in.AuthorizationURL)
					state = u.Query().Get("state")
					if u.Query().Get("client_id") != devicewire.OAuthClientID || u.Query().Get("code_challenge_method") != "S256" {
						t.Error("invalid authorization URL")
					}
					fmt.Fprint(w, `{"device_code":"device","user_code":"ABCD","verification_uri_complete":"https://example.test","expires_in":20,"interval":1}`)
				case "/oauth/pair/poll":
					polls++
					if outcome != "approved" {
						w.WriteHeader(400)
						fmt.Fprintf(w, `{"error":%q}`, outcome)
						return
					}
					if polls <= 2 {
						w.WriteHeader(400)
						if polls == 1 {
							fmt.Fprint(w, `{"error":"authorization_pending","interval":1}`)
						} else {
							fmt.Fprint(w, `{"error":"slow_down","interval":3}`)
						}
						return
					}
					fmt.Fprintf(w, `{"status":"approved","callback_url":%q}`, "http://127.0.0.1/plori-desktop/pairing?code=code&state="+url.QueryEscape(state))
				case "/oauth/token":
					if err := r.ParseForm(); err != nil {
						t.Error(err)
					}
					if r.Form.Get("code") != "code" || r.Form.Get("code_verifier") == "" {
						t.Error("invalid token request")
					}
					fmt.Fprint(w, `{"access_token":"temporary"}`)
				case devicewire.RegisterPath:
					var request map[string]json.RawMessage
					if err := json.NewDecoder(r.Body).Decode(&request); err != nil || request["install_id"] != nil {
						t.Errorf("unexpected pairing registration fields: %v", err)
					}
					if r.Header.Get("Authorization") != "Bearer temporary" {
						t.Error("invalid authorization")
					}
					w.WriteHeader(201)
					fmt.Fprint(w, `{"device":{"id":"123"},"credential":"plori_dev_test"}`)
				default:
					t.Errorf("unexpected path %s", r.URL.Path)
					w.WriteHeader(404)
				}
			}))
			defer server.Close()
			store := FileStore{Path: filepath.Join(t.TempDir(), "credential")}
			prompted := false
			_, err := Pair(context.Background(), PairOptions{BaseURL: server.URL, Wait: func(_ context.Context, duration time.Duration) error {
				intervals = append(intervals, duration)
				return nil
			}, Prompt: func(p PairPrompt) { prompted = p.UserCode == "ABCD" }}, store)
			if !prompted {
				t.Error("prompt missing")
			}
			if outcome != "approved" {
				if err == nil || !strings.Contains(err.Error(), outcome) {
					t.Fatalf("expected %s, got %v", outcome, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			cred, err := store.Load()
			if err != nil || cred.DeviceID != "123" || cred.Secret != "plori_dev_test" {
				t.Fatalf("credential: %+v, %v", cred, err)
			}
			if polls != 3 {
				t.Fatalf("poll count: %d", polls)
			}
			if len(intervals) != 2 || intervals[0] != time.Second || intervals[1] != 3*time.Second {
				t.Fatalf("poll intervals: %v", intervals)
			}
		})
	}
}
func TestDesktopLease(t *testing.T) {
	now := time.Unix(1, 0)
	l := Leases{Now: func() time.Time { return now }}
	if !l.Acquire(devicewire.ServerEcho, "one") || l.Acquire(devicewire.ServerEcho, "two") {
		t.Fatal("lease ownership")
	}
	l.Release("one")
	if !l.Acquire(devicewire.ServerEcho, "two") {
		t.Fatal("release")
	}
	now = now.Add(devicewire.LeaseIdle)
	if !l.Acquire(devicewire.ServerEcho, "one") {
		t.Fatal("idle expiry")
	}
}
func TestDesktopSettings(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings")
	s, err := LoadSettings(path)
	if err != nil || s.Enabled(devicewire.ServerBrowser) {
		t.Fatal(s, err)
	}
}

func TestDesktopEchoFrames(t *testing.T) {
	done := make(chan error, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			done <- err
			return
		}
		defer conn.CloseNow()
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		var f devicewire.Frame
		if err = wsjson.Read(ctx, conn, &f); err != nil {
			done <- err
			return
		}
		if f.Type != devicewire.FrameHello {
			done <- fmt.Errorf("first frame %s", f.Type)
			return
		}
		messages := []string{`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"test","version":"1"}}}`, `{"jsonrpc":"2.0","method":"notifications/initialized"}`, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"echo","arguments":{"text":"hello"}}}`}
		for i, msg := range messages {
			id := fmt.Sprint(i)
			if i == 1 {
				id = ""
			}
			err = wsjson.Write(ctx, conn, devicewire.Frame{Type: devicewire.FrameRequest, ID: id, RunID: "run", Server: devicewire.ServerEcho, Payload: json.RawMessage(msg)})
			if err != nil {
				done <- err
				return
			}
			if i != 1 {
				if err = wsjson.Read(ctx, conn, &f); err != nil {
					done <- err
					return
				}
				if f.ID != id {
					done <- fmt.Errorf("response id %s", f.ID)
					return
				}
				if i == 2 && !strings.Contains(string(f.Payload), "hello") {
					done <- fmt.Errorf("response: %s", f.Payload)
					return
				}
			}
		}
		done <- nil
	}))
	defer srv.Close()
	store := FileStore{Path: filepath.Join(t.TempDir(), "cred")}
	if err := store.Save(Credential{BaseURL: srv.URL, DeviceID: "d", Secret: "secret"}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	finished := make(chan error, 1)
	go func() { finished <- (&Core{Store: store, BaseURL: srv.URL, Echo: true}).Run(ctx) }()
	err := <-done
	cancel()
	<-finished
	if err != nil {
		t.Fatal(err)
	}
}

func TestDesktopReconnectRevoked(t *testing.T) {
	var mu sync.Mutex
	calls := 0
	done := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls++
		n := calls
		mu.Unlock()
		if n == 1 {
			conn, err := websocket.Accept(w, r, nil)
			if err != nil {
				t.Error(err)
				return
			}
			var frame devicewire.Frame
			_ = wsjson.Read(r.Context(), conn, &frame)
			_ = conn.CloseNow()
			return
		}
		w.WriteHeader(http.StatusUnauthorized)
		close(done)
	}))
	defer srv.Close()
	store := FileStore{Path: filepath.Join(t.TempDir(), "cred")}
	if err := store.Save(Credential{BaseURL: srv.URL, DeviceID: "d", Secret: "secret"}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	err := (&Core{Store: store, BaseURL: srv.URL, Wait: func(context.Context, time.Duration) error { return nil }}).Run(ctx)
	if !errors.Is(err, ErrRevoked) {
		t.Fatalf("got %v", err)
	}
	select {
	case <-done:
	default:
		t.Fatal("missing reconnect")
	}
	if _, err = store.Load(); !os.IsNotExist(err) {
		t.Fatalf("credential exists: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if calls != 2 {
		t.Fatalf("connections: %d", calls)
	}
}

func TestDesktopURLSecurity(t *testing.T) {
	for _, tc := range []struct {
		base    string
		allowed bool
	}{{"https://example.com", true}, {"http://127.0.0.1:8080", true}, {"http://[::1]", true}, {"http://localhost", true}, {"http://example.com", false}, {"ftp://localhost", false}, {"https://user@example.com", false}, {"https://example.com/?query=1", false}} {
		t.Run(tc.base, func(t *testing.T) {
			err := validateBaseURL(tc.base)
			if (err == nil) != tc.allowed {
				t.Fatalf("validation: %v", err)
			}
		})
	}
	store := FileStore{Path: filepath.Join(t.TempDir(), "credential")}
	if err := store.Save(Credential{BaseURL: "http://example.com", DeviceID: "id", Secret: "secret"}); err != nil {
		t.Fatal(err)
	}
	if _, err := Pair(context.Background(), PairOptions{BaseURL: "http://example.com"}, store); err == nil || !strings.Contains(err.Error(), "HTTPS") {
		t.Fatalf("pair: %v", err)
	}
	if err := (&Core{Store: store, BaseURL: "http://example.com"}).Run(context.Background()); err == nil || !strings.Contains(err.Error(), "HTTPS") {
		t.Fatalf("run: %v", err)
	}
}

func TestDesktopSupersededAndReconnect(t *testing.T) {
	for _, tc := range []struct {
		name  string
		first websocket.StatusCode
		want  int
	}{{"superseded", devicewire.CloseSuperseded, 1}, {"other close reconnects", websocket.StatusGoingAway, 2}} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				n := calls.Add(1)
				conn, err := websocket.Accept(w, r, nil)
				if err != nil {
					return
				}
				defer conn.CloseNow()
				var hello devicewire.Frame
				if err = wsjson.Read(r.Context(), conn, &hello); err != nil {
					return
				}
				code := websocket.StatusCode(devicewire.CloseSuperseded)
				if n == 1 {
					code = tc.first
				}
				_ = conn.Close(code, "")
			}))
			defer srv.Close()
			store := FileStore{Path: filepath.Join(t.TempDir(), "credential")}
			want := Credential{BaseURL: srv.URL, DeviceID: "id", Secret: "secret"}
			if err := store.Save(want); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			err := (&Core{Store: store, BaseURL: srv.URL, Wait: func(context.Context, time.Duration) error { return nil }}).Run(ctx)
			if !errors.Is(err, ErrSuperseded) {
				t.Fatalf("run: %v", err)
			}
			if n := calls.Load(); n != int32(tc.want) {
				t.Fatalf("connections: %d, want %d", n, tc.want)
			}
			got, err := store.Load()
			if err != nil || got != want {
				t.Fatalf("credential: %+v, %v", got, err)
			}
		})
	}
}

func TestDesktopUpgradeRequired(t *testing.T) {
	var calls atomic.Int32
	hellos := make(chan devicewire.Hello, 4)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.CloseNow()
		var hello devicewire.Frame
		if err = wsjson.Read(r.Context(), conn, &hello); err != nil {
			return
		}
		hellos <- *hello.Hello
		_ = conn.Close(devicewire.CloseUpgradeRequired, "plori 1.20.0 or later is required")
	}))
	defer srv.Close()
	store := FileStore{Path: filepath.Join(t.TempDir(), "credential")}
	want := Credential{BaseURL: srv.URL, DeviceID: "id", Secret: "secret"}
	if err := store.Save(want); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var events []string
	c := &Core{Store: store, BaseURL: srv.URL, Version: "1.19.0", Client: devicewire.ClientCLI,
		OnEvent: func(s string) { events = append(events, s) }, Wait: func(context.Context, time.Duration) error { return nil }}
	err := c.Run(ctx)
	if !errors.Is(err, ErrUpgradeRequired) || !strings.Contains(err.Error(), "plori 1.20.0 or later is required") {
		t.Fatalf("run: %v", err)
	}
	if n := calls.Load(); n != 1 {
		t.Fatalf("connections: %d, want 1", n)
	}
	if hello := <-hellos; hello.Client != devicewire.ClientCLI || hello.AppVersion != "1.19.0" {
		t.Fatalf("hello: %+v", hello)
	}
	if len(events) == 0 || events[len(events)-1] != "upgrade_required" {
		t.Fatalf("events: %v", events)
	}
	if got, err := store.Load(); err != nil || got != want {
		t.Fatalf("credential: %+v, %v", got, err)
	}
}

func TestRunAgainOnSameCore(t *testing.T) {
	hellos := make(chan struct{}, 2)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.CloseNow()
		var frame devicewire.Frame
		if wsjson.Read(r.Context(), conn, &frame) == nil && frame.Type == devicewire.FrameHello {
			hellos <- struct{}{}
		}
		<-r.Context().Done()
	}))
	defer srv.Close()
	store := FileStore{Path: filepath.Join(t.TempDir(), "cred")}
	if err := store.Save(Credential{BaseURL: srv.URL, DeviceID: "d", Secret: "secret"}); err != nil {
		t.Fatal(err)
	}
	c := &Core{Store: store, BaseURL: srv.URL}
	for i := range 2 {
		ctx, cancel := context.WithCancel(t.Context())
		finished := make(chan error, 1)
		go func() { finished <- c.Run(ctx) }()
		select {
		case <-hellos:
		case <-time.After(5 * time.Second):
			t.Fatalf("run %d did not connect", i)
		}
		cancel()
		if err := <-finished; err != nil {
			t.Fatalf("run %d: %v", i, err)
		}
	}
}
