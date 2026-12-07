package browser

import (
	"context"
	"errors"
	"slices"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/storage"
	"github.com/chromedp/cdproto/target"
	"github.com/plori-ai/plori-device/cookieimport"
)

func (s *Server) cookies(ctx context.Context) (cdp.Session, []*network.Cookie, error) {
	session, err := s.Session(ctx)
	if err != nil {
		return nil, nil, err
	}
	result, err := cdp.Call(ctx, session, storage.GetCookies, storage.GetCookiesParams{})
	return session, result.Cookies, err
}

func (s *Server) Sites(ctx context.Context) ([]string, error) {
	_, cookies, err := s.cookies(ctx)
	if err != nil {
		return nil, err
	}
	sites := make([]string, 0, len(cookies))
	for _, c := range cookies {
		sites = append(sites, cookieimport.SiteKey(c.Domain))
	}
	slices.Sort(sites)
	return slices.Compact(sites), nil
}

func (s *Server) RemoveSite(ctx context.Context, site string) error {
	session, cookies, err := s.cookies(ctx)
	if err != nil {
		return err
	}
	var expired []*network.CookieParam
	for _, c := range cookies {
		if cookieimport.SiteKey(c.Domain) == site {
			expired = append(expired, &network.CookieParam{
				Name: c.Name, Domain: c.Domain, Path: c.Path, Value: "removed", Expires: 1,
				HTTPOnly: c.HTTPOnly, Secure: c.Secure, PartitionKey: c.PartitionKey,
				SourceScheme: c.SourceScheme, SourcePort: c.SourcePort,
			})
		}
	}
	if len(expired) == 0 {
		return nil
	}
	if _, err := cdp.Call(ctx, session, storage.SetCookies, storage.SetCookiesParams{Cookies: expired}); err != nil {
		return err
	}
	remaining, err := cdp.Call(ctx, session, storage.GetCookies, storage.GetCookiesParams{})
	if err != nil {
		return err
	}
	for _, c := range remaining.Cookies {
		if cookieimport.SiteKey(c.Domain) == site {
			return errors.New("some cookies for this site are still present")
		}
	}
	return nil
}

// OpenWindow opens a window of Plori's Chrome for the person, for example to sign in to a site.
func (s *Server) OpenWindow(ctx context.Context) error {
	session, err := s.Session(ctx)
	if err != nil {
		return err
	}
	yes := true
	_, err = cdp.Call(ctx, session, target.CreateTarget, target.CreateTargetParams{URL: "chrome://newtab/", NewWindow: &yes})
	return err
}
