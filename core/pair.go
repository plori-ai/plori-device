package core

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/plori-ai/plori-device/devicewire"
)

type PairPrompt struct {
	UserCode                string
	VerificationURIComplete string
}
type PairOptions struct {
	BaseURL, Name, Platform, AppVersion string
	HTTPClient                          *http.Client
	Prompt                              func(PairPrompt)
	Wait                                func(context.Context, time.Duration) error
}

type pairReply struct {
	DeviceCode              string `json:"device_code"`
	UserCode                string `json:"user_code"`
	VerificationURIComplete string `json:"verification_uri_complete"`
	ExpiresIn               int    `json:"expires_in"`
	Interval                int    `json:"interval"`
}

func Pair(ctx context.Context, o PairOptions, store CredentialStore) (devicewire.Device, error) {
	var empty devicewire.Device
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
	p, err := startPairing(ctx, client, base, state, verifier)
	if err != nil {
		return empty, err
	}
	if o.Prompt != nil {
		o.Prompt(PairPrompt{p.UserCode, p.VerificationURIComplete})
	}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(p.ExpiresIn)*time.Second)
	defer cancel()
	waitFor := o.Wait
	if waitFor == nil {
		waitFor = wait
	}
	callback, err := pollPairing(ctx, client, base, p, waitFor)
	if err != nil {
		return empty, err
	}
	cb, err := url.Parse(callback)
	if err != nil || cb.Query().Get("state") != state || cb.Query().Get("code") == "" {
		return empty, errors.New("invalid pairing callback")
	}
	token, err := exchangeCode(ctx, client, base, cb.Query().Get("code"), verifier, devicewire.OAuthRedirectURI)
	if err != nil {
		return empty, err
	}
	reg, err := register(ctx, client, base, token, devicewire.RegisterRequest{Name: o.Name, Platform: o.Platform, AppVersion: o.AppVersion})
	if err != nil {
		return empty, err
	}
	if err := store.Save(Credential{BaseURL: base, DeviceID: reg.Device.ID, Secret: reg.Credential}); err != nil {
		return empty, err
	}
	return reg.Device, nil
}
func randomPairToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}
func startPairing(ctx context.Context, client *http.Client, base, state, verifier string) (pairReply, error) {
	sum := sha256.Sum256([]byte(verifier))
	auth := base + "/oauth/authorize?" + url.Values{"client_id": {devicewire.OAuthClientID}, "redirect_uri": {devicewire.OAuthRedirectURI}, "response_type": {"code"}, "scope": {devicewire.OAuthScope}, "state": {state}, "code_challenge": {base64.RawURLEncoding.EncodeToString(sum[:])}, "code_challenge_method": {"S256"}}.Encode()
	var p pairReply
	if _, err := postJSON(ctx, client, base+"/oauth/pair", map[string]string{"authorization_url": auth}, "", &p); err != nil {
		return p, err
	}
	if p.DeviceCode == "" || p.ExpiresIn <= 0 {
		return p, errors.New("invalid pairing response")
	}
	return p, nil
}
func pollPairing(ctx context.Context, client *http.Client, base string, p pairReply, waitFor func(context.Context, time.Duration) error) (string, error) {
	interval := p.Interval
	if interval < 1 {
		interval = 1
	}
	for {
		var result struct {
			Status      string `json:"status"`
			CallbackURL string `json:"callback_url"`
			Error       string `json:"error"`
			Interval    int    `json:"interval"`
		}
		status, e := postJSON(ctx, client, base+"/oauth/pair/poll", map[string]string{"device_code": p.DeviceCode}, "", &result)
		if e != nil && status != http.StatusBadRequest {
			return "", e
		}
		if status == http.StatusOK && result.Status == "approved" && result.CallbackURL != "" {
			return result.CallbackURL, nil
		}
		if status != http.StatusBadRequest {
			return "", errors.New("invalid pairing poll response")
		}
		switch result.Error {
		case "authorization_pending", "slow_down":
			if result.Interval > 0 {
				interval = result.Interval
			}
		case "expired_token", "access_denied":
			return "", fmt.Errorf("pairing: %s", result.Error)
		default:
			return "", fmt.Errorf("pairing poll: %s", result.Error)
		}
		if err := waitFor(ctx, time.Duration(interval)*time.Second); err != nil {
			return "", err
		}
	}
}
func exchangeCode(ctx context.Context, client *http.Client, base, code, verifier, redirectURI string) (string, error) {
	form := url.Values{"grant_type": {"authorization_code"}, "code": {code}, "code_verifier": {verifier}, "client_id": {devicewire.OAuthClientID}, "redirect_uri": {redirectURI}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/oauth/token", strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	var t struct {
		AccessToken string `json:"access_token"`
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("token request: HTTP %d", resp.StatusCode)
	}
	if err = json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&t); err != nil {
		return "", err
	}
	if t.AccessToken == "" {
		return "", errors.New("missing access token")
	}
	return t.AccessToken, nil
}
func register(ctx context.Context, client *http.Client, base, token string, req devicewire.RegisterRequest) (devicewire.RegisterResponse, error) {
	var reg devicewire.RegisterResponse
	if _, err := postJSON(ctx, client, base+devicewire.RegisterPath, req, token, &reg); err != nil {
		return reg, err
	}
	if reg.Device.ID == "" || reg.Credential == "" {
		return reg, errors.New("invalid registration response")
	}
	return reg, nil
}

func postJSON(ctx context.Context, client *http.Client, endpoint string, body any, bearer string, out any) (int, error) {
	data, err := json.Marshal(body)
	if err != nil {
		return 0, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(data))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	err = json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(out)
	if err != nil {
		return resp.StatusCode, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return resp.StatusCode, fmt.Errorf("request failed: HTTP %d", resp.StatusCode)
	}
	return resp.StatusCode, nil
}
