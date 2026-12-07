package core

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/plori-ai/plori-device/devicewire"
)

type Account struct {
	BaseURL, APIKey, Version string
	HTTPClient               *http.Client
}

func (a Account) Devices(ctx context.Context) ([]devicewire.Device, error) {
	var list devicewire.DeviceList
	err := a.do(ctx, http.MethodGet, devicewire.RegisterPath, nil, &list)
	return list.Devices, err
}

func (a Account) RenameDevice(ctx context.Context, id, name string) (devicewire.Device, error) {
	var d devicewire.Device
	err := a.do(ctx, http.MethodPatch, devicewire.RegisterPath+"/"+url.PathEscape(id), map[string]string{"name": name}, &d)
	return d, err
}

func (a Account) RevokeDevice(ctx context.Context, id string) error {
	return a.do(ctx, http.MethodDelete, devicewire.RegisterPath+"/"+url.PathEscape(id), nil, nil)
}

func (a Account) do(ctx context.Context, method, path string, body, out any) error {
	if err := validateBaseURL(a.BaseURL); err != nil {
		return err
	}
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(a.BaseURL, "/")+path, reader)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Authorization", "Bearer "+a.APIKey)
	req.Header.Set(devicewire.ClientVersionHeader, devicewire.ClientDesktopApp+"/"+a.Version)
	resp, err := secureClient(a.HTTPClient).Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == devicewire.StatusUpgradeRequired {
		return ErrUpgradeRequired
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		var e struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(data, &e) == nil && e.Error != "" {
			return fmt.Errorf("%s %s: HTTP %d: %s", method, path, resp.StatusCode, e.Error)
		}
		return fmt.Errorf("%s %s: HTTP %d", method, path, resp.StatusCode)
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(data, out)
}
