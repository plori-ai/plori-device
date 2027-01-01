package core

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/plori-ai/plori-device/devicewire"
)

const signInTimeout = 10 * time.Minute

type SignInOptions struct {
	BaseURL, Provider, Name, Platform, AppVersion, InstallID string
	HTTPClient                                               *http.Client
	OpenURL                                                  func(string) error
}

type loopbackResult struct {
	code string
	err  error
}

func SignIn(ctx context.Context, o SignInOptions) (devicewire.RegisterResponse, error) {
	var empty devicewire.RegisterResponse
	if err := validateBaseURL(o.BaseURL); err != nil {
		return empty, err
	}
	client := secureClient(o.HTTPClient)
	base := strings.TrimRight(o.BaseURL, "/")
	state, err := randomPairToken()
	if err != nil {
		return empty, err
	}
	verifier, err := randomPairToken()
	if err != nil {
		return empty, err
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return empty, fmt.Errorf("start sign-in callback: %w", err)
	}
	redirectURI := "http://" + listener.Addr().String() + devicewire.OAuthLoopbackPath
	results := make(chan loopbackResult, 1)
	mux := http.NewServeMux()
	mux.HandleFunc(devicewire.OAuthLoopbackPath, loopbackHandler(state, results))
	server := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = server.Serve(listener) }()
	defer server.Close()

	sum := sha256.Sum256([]byte(verifier))
	query := url.Values{
		"client_id":             {devicewire.OAuthClientID},
		"redirect_uri":          {redirectURI},
		"response_type":         {"code"},
		"scope":                 {devicewire.OAuthScope + " " + devicewire.OAuthSessionScope},
		"state":                 {state},
		"code_challenge":        {base64.RawURLEncoding.EncodeToString(sum[:])},
		"code_challenge_method": {"S256"},
	}
	if o.Provider != "" {
		query.Set(devicewire.ProviderHintParam, o.Provider)
	}
	if err := o.OpenURL(base + "/oauth/authorize?" + query.Encode()); err != nil {
		return empty, fmt.Errorf("open the browser: %w", err)
	}

	waitCtx, cancel := context.WithTimeout(ctx, signInTimeout)
	defer cancel()
	var result loopbackResult
	select {
	case result = <-results:
	case <-waitCtx.Done():
		return empty, waitCtx.Err()
	}
	shutdownCtx, stop := context.WithTimeout(ctx, 2*time.Second)
	_ = server.Shutdown(shutdownCtx)
	stop()
	if result.err != nil {
		return empty, result.err
	}

	token, err := exchangeCode(ctx, client, base, result.code, verifier, redirectURI)
	if err != nil {
		return empty, err
	}
	reg, err := register(ctx, client, base, token, devicewire.RegisterRequest{Name: o.Name, Platform: o.Platform, AppVersion: o.AppVersion, InstallID: o.InstallID})
	if err != nil {
		return empty, err
	}
	if reg.Session == nil || reg.Session.APIKey == "" || reg.Session.UserID == "" {
		return empty, errors.New("registration returned no session")
	}
	return reg, nil
}

func loopbackHandler(state string, results chan<- loopbackResult) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if q.Get("state") == "" || q.Get("state") != state {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, signInPage("Sign-in failed. Start it again in Plori."))
			return
		}
		var result loopbackResult
		switch {
		case q.Get("error") != "":
			result.err = fmt.Errorf("sign-in failed: %s", strings.TrimSpace(q.Get("error")+" "+q.Get("error_description")))
		case q.Get("code") == "":
			result.err = errors.New("sign-in callback did not contain a code")
		default:
			result.code = q.Get("code")
		}
		if result.err != nil {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, signInPage("Sign-in failed. Return to Plori to try again."))
		} else {
			// The app still has to exchange the code, register the device and save the session.
			_, _ = io.WriteString(w, signInPage("Return to Plori to finish signing in."))
		}
		select {
		case results <- result:
		default:
		}
	}
}

func signInPage(line string) string {
	return "<!doctype html><meta charset=utf-8><title>Plori</title><p style=\"font:16px -apple-system,sans-serif;margin:3em;text-align:center\">" + line + "</p>"
}
