package browser

import (
	"context"
	"net/netip"
	"strings"

	"github.com/chromedp/cdproto/target"
	"github.com/chromedp/chromedp"
)

var errNetworkGuard = browserError("Chrome's private-address guard could not be verified. Close the Plori browser and check the computer's proxy policy")
var errExternalBrowser = browserError("Attaching to an existing Chrome browser requires AllowLocal, because Plori cannot protect a browser it did not start")

func verifyGuardPreferences(ctx context.Context, address string) error {
	yes := true
	t, err := chromedp.CallBrowser(ctx, target.CreateTarget, target.CreateTargetParams{URL: "about:blank", NewWindow: &yes, Background: &yes, WindowState: target.WindowStateMinimized})
	if err != nil {
		return errNetworkGuard
	}
	defer func() {
		_, _ = chromedp.CallBrowser(ctx, target.CloseTarget, target.CloseTargetParams(t))
	}()
	tab, cancel := chromedp.NewContext(ctx, chromedp.WithTargetID(t.TargetID), chromedp.WithDetachOnCancel())
	defer cancel()
	if err := chromedp.Do(tab, chromedp.Navigate("chrome://prefs-internals/")); err != nil {
		return errNetworkGuard
	}
	type guardPreferences struct {
		Proxy       string
		Bypass      string
		Mode        string
		WebRTC      string
		NoOverrides bool
	}
	prefs, err := chromedp.Run(tab, chromedp.Evaluate[guardPreferences](`(() => {
		const p = JSON.parse(document.body.textContent);
		const proxy = p.proxy.value;
		return {Proxy: proxy.server, Bypass: proxy.bypass_list, Mode: proxy.mode,
			WebRTC: p.webrtc.ip_handling_policy.value,
			NoOverrides: p.webrtc.ip_handling_url?.value?.length === 0};
	})()`))
	if err != nil || prefs.Mode != "fixed_servers" || prefs.Proxy != "socks5://"+address || prefs.Bypass != "<-loopback>" || prefs.WebRTC != "disable_non_proxied_udp" || !prefs.NoOverrides {
		return errNetworkGuard
	}
	return nil
}

func (id chromeIdentity) checkGuardFlags(commandLine string) error {
	args := " " + strings.TrimSpace(strings.ReplaceAll(commandLine, `"`, "")) + " "
	for _, flag := range guardFlags(id.Proxy) {
		if !strings.Contains(args, " "+flag+" ") {
			return errNetworkGuard
		}
	}
	return nil
}

func (id chromeIdentity) checkProxyListener() error {
	addr, err := netip.ParseAddrPort(id.Proxy)
	if err != nil || addr.Addr() != netip.AddrFrom4([4]byte{127, 0, 0, 1}) || addr.Port() == 0 || id.ProxyPID <= 0 {
		return errNetworkGuard
	}
	if !ownsLoopbackListener(id.ProxyPID, int(addr.Port())) {
		return errNetworkGuard
	}
	return nil
}
