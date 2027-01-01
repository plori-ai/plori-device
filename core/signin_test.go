package core

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/plori-ai/plori-device/devicewire"
)

type signInServer struct {
	t           *testing.T
	register    func(w http.ResponseWriter)
	mu          sync.Mutex
	challenge   string
	redirectURI string
}

func (s *signInServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	switch r.URL.Path {
	case "/oauth/token":
		if err := r.ParseForm(); err != nil {
			s.t.Error(err)
		}
		sum := sha256.Sum256([]byte(r.Form.Get("code_verifier")))
		s.mu.Lock()
		challenge, redirect := s.challenge, s.redirectURI
		s.mu.Unlock()
		if r.Form.Get("grant_type") != "authorization_code" || r.Form.Get("code") != "code" || r.Form.Get("client_id") != devicewire.OAuthClientID ||
			r.Form.Get("redirect_uri") != redirect || base64.RawURLEncoding.EncodeToString(sum[:]) != challenge {
			s.t.Errorf("invalid token request: %v", r.Form)
			w.WriteHeader(400)
			fmt.Fprint(w, `{"error":"invalid_grant"}`)
			return
		}
		fmt.Fprint(w, `{"access_token":"temporary"}`)
	case devicewire.RegisterPath:
		var req devicewire.RegisterRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Name != "Mac" || req.Platform != "darwin" || req.AppVersion != "0.2.0" || req.InstallID != "0123456789abcdef0123456789abcdef" {
			s.t.Errorf("register request: %+v, %v", req, err)
		}
		if r.Header.Get("Authorization") != "Bearer temporary" {
			s.t.Error("invalid authorization")
		}
		s.register(w)
	default:
		s.t.Errorf("unexpected path %s", r.URL.Path)
		w.WriteHeader(404)
	}
}

func (s *signInServer) authorize(t *testing.T, base, raw, provider string) url.Values {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil || u.Scheme+"://"+u.Host != base || u.Path != "/oauth/authorize" {
		t.Fatalf("authorize URL: %s", raw)
	}
	q := u.Query()
	redirect, err := url.Parse(q.Get("redirect_uri"))
	if err != nil || redirect.Scheme != "http" || redirect.Hostname() != "127.0.0.1" || redirect.Port() == "" || redirect.Path != devicewire.OAuthLoopbackPath {
		t.Fatalf("redirect_uri: %s", q.Get("redirect_uri"))
	}
	if q.Get("client_id") != devicewire.OAuthClientID || q.Get("response_type") != "code" || q.Get("scope") != "device session" ||
		q.Get("code_challenge_method") != "S256" || q.Get("state") == "" || q.Get(devicewire.ProviderHintParam) != provider || q.Has(devicewire.ProviderHintParam) != (provider != "") {
		t.Fatalf("authorize query: %v", q)
	}
	s.mu.Lock()
	s.challenge, s.redirectURI = q.Get("code_challenge"), q.Get("redirect_uri")
	s.mu.Unlock()
	return q
}

func callback(t *testing.T, redirectURI string, query url.Values) (int, error) {
	resp, err := http.Get(redirectURI + "?" + query.Encode())
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	page, err := io.ReadAll(resp.Body)
	if err != nil {
		return 0, err
	}
	if resp.StatusCode == http.StatusOK && !strings.Contains(string(page), "Return to Plori to finish signing in.") {
		t.Errorf("unexpected callback before registration: %s", page)
	}
	return resp.StatusCode, nil
}

func registered(w http.ResponseWriter) {
	w.WriteHeader(201)
	fmt.Fprint(w, `{"device":{"id":"123","name":"Mac"},"credential":"plori_dev_test","session":{"api_key":"plori_sk_test","user_id":"user","agent_id":"agent"}}`)
}

func signInOptions(base string, open func(string) error) SignInOptions {
	return SignInOptions{BaseURL: base, Name: "Mac", Platform: "darwin", AppVersion: "0.2.0", InstallID: "0123456789abcdef0123456789abcdef", OpenURL: open}
}

func TestDesktopSignIn(t *testing.T) {
	for _, provider := range []string{"google", ""} {
		t.Run("provider="+provider, func(t *testing.T) {
			s := &signInServer{t: t, register: registered}
			server := httptest.NewServer(s)
			defer server.Close()
			statuses := make(chan []int, 1)
			open := func(raw string) error {
				q := s.authorize(t, server.URL, raw, provider)
				go func() {
					var got []int
					for _, state := range []string{"wrong", q.Get("state")} {
						status, err := callback(t, q.Get("redirect_uri"), url.Values{"code": {"code"}, "state": {state}})
						if err != nil {
							t.Error(err)
						}
						got = append(got, status)
					}
					statuses <- got
				}()
				return nil
			}
			o := signInOptions(server.URL, open)
			o.Provider = provider
			reg, err := SignIn(context.Background(), o)
			if err != nil {
				t.Fatal(err)
			}
			if got := <-statuses; got[0] != http.StatusBadRequest || got[1] != http.StatusOK {
				t.Fatalf("callback statuses: %v", got)
			}
			if reg.Device.ID != "123" || reg.Credential != "plori_dev_test" || reg.Session == nil || *reg.Session != (devicewire.Session{APIKey: "plori_sk_test", UserID: "user", AgentID: "agent"}) {
				t.Fatal("registration did not return the expected device, credential and session")
			}
		})
	}
}

func TestDesktopSignInFailures(t *testing.T) {
	for _, tc := range []struct {
		name     string
		register func(http.ResponseWriter)
		query    func(state string) url.Values
		want     string
	}{
		{"denied", registered, func(state string) url.Values {
			return url.Values{"error": {"access_denied"}, "state": {state}}
		}, "access_denied"},
		{"register failure", func(w http.ResponseWriter) {
			w.WriteHeader(500)
			fmt.Fprint(w, `{"error":"boom"}`)
		}, nil, "HTTP 500"},
		{"no session", func(w http.ResponseWriter) {
			w.WriteHeader(201)
			fmt.Fprint(w, `{"device":{"id":"123"},"credential":"plori_dev_test"}`)
		}, nil, "no session"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &signInServer{t: t, register: tc.register}
			server := httptest.NewServer(s)
			defer server.Close()
			open := func(raw string) error {
				q := s.authorize(t, server.URL, raw, "github")
				query := url.Values{"code": {"code"}, "state": {q.Get("state")}}
				if tc.query != nil {
					query = tc.query(q.Get("state"))
				}
				_, err := callback(t, q.Get("redirect_uri"), query)
				return err
			}
			o := signInOptions(server.URL, open)
			o.Provider = "github"
			reg, err := SignIn(context.Background(), o)
			if err == nil || !strings.Contains(err.Error(), tc.want) || reg.Session != nil || reg.Credential != "" {
				t.Fatalf("want %q and empty registration, got %v", tc.want, err)
			}
		})
	}
}

func TestDesktopSignInCancel(t *testing.T) {
	s := &signInServer{t: t, register: registered}
	server := httptest.NewServer(s)
	defer server.Close()
	ctx, cancel := context.WithCancel(context.Background())
	var redirect string
	open := func(raw string) error {
		redirect = s.authorize(t, server.URL, raw, "").Get("redirect_uri")
		cancel()
		return nil
	}
	_, err := SignIn(ctx, signInOptions(server.URL, open))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("want context.Canceled, got %v", err)
	}
	if _, err := callback(t, redirect, url.Values{"code": {"code"}}); err == nil {
		t.Fatal("callback listener still open after cancel")
	}
}

func TestDesktopSignInOpenFailure(t *testing.T) {
	_, err := SignIn(context.Background(), signInOptions("https://api.example.test", func(string) error { return errors.New("no browser") }))
	if err == nil || !strings.Contains(err.Error(), "no browser") {
		t.Fatalf("got %v", err)
	}
}
