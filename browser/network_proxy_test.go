package browser

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/things-go/go-socks5/statute"
	socks "golang.org/x/net/proxy"
)

type fixtureResolver struct {
	lookups atomic.Int32
}

func (r *fixtureResolver) Resolve(ctx context.Context, name string) (context.Context, net.IP, error) {
	if ip := net.ParseIP(name); ip != nil {
		return ctx, ip, nil
	}
	switch name {
	case "private.test":
		r.lookups.Add(1)
	case "site.test":
	default:
		return ctx, nil, errors.New("unknown fixture name")
	}
	return ctx, net.IPv4(127, 0, 0, 1), nil
}

func TestManagedNetworkGuard(t *testing.T) {
	s := managedServerWithOptions(t, Options{ProfileDir: t.TempDir()})
	s.testChromeArgs = append(s.testChromeArgs, "--password-store=basic", "--disable-background-networking", "--disable-features=LocalNetworkAccessChecks")
	resolver := new(fixtureResolver)
	s.networkPolicy.resolver = resolver
	paths := []string{"redirect", "click", "img", "fetch", "ws", "hostname"}
	var hits atomic.Int32
	privateURL := make(map[string]string)
	refused := make(map[netip.AddrPort]chan struct{})
	for _, path := range paths {
		dst := httptest.NewUnstartedServer(http.NotFoundHandler())
		dst.Config.ConnState = func(_ net.Conn, state http.ConnState) {
			if state == http.StateNew {
				hits.Add(1)
			}
		}
		dst.Start()
		defer dst.Close()
		privateURL[path] = dst.URL
		refused[dst.Listener.Addr().(*net.TCPAddr).AddrPort()] = make(chan struct{}, 1)
	}
	public := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		dst := privateURL[strings.TrimPrefix(r.URL.Path, "/")]
		switch r.URL.Path {
		case "/redirect":
			http.Redirect(w, r, dst, http.StatusFound)
		case "/click":
			fmt.Fprintf(w, `<a href="%s/">Next</a>`, dst)
		case "/img", "/fetch", "/ws":
			fmt.Fprint(w, "<title>Loading</title>")
			switch r.URL.Path {
			case "/img":
				fmt.Fprintf(w, `<img onerror="document.title='refused'" src="%s/image">`, dst)
			case "/fetch":
				fmt.Fprintf(w, `<script>fetch("%s/data",{mode:"no-cors"}).catch(()=>document.title="refused")</script>`, dst)
			case "/ws":
				fmt.Fprintf(w, `<script>new WebSocket("ws://%s/socket").onerror=()=>document.title="refused"</script>`, strings.TrimPrefix(dst, "http://"))
			}
		default:
			fmt.Fprint(w, "<title>Public fixture</title>")
		}
	}))
	defer public.Close()
	publicAddr := public.Listener.Addr().(*net.TCPAddr).AddrPort()
	s.networkPolicy.restricted = func(dst netip.AddrPort) bool {
		if dst == publicAddr {
			return false
		}
		if ch := refused[dst]; ch != nil {
			select {
			case ch <- struct{}{}:
			default:
			}
		}
		return restrictedAddress(dst.Addr())
	}
	base := "http://site.test:" + fmt.Sprint(publicAddr.Port())
	c := client(t, s)
	good(t, c, "browser_navigate", map[string]any{"url": base})
	if title := describe(t, c).Title; title != "Public fixture" {
		t.Fatalf("public page title = %q", title)
	}
	for _, path := range paths {
		t.Run(path, func(t *testing.T) {
			privateAddr := netip.MustParseAddrPort(strings.TrimPrefix(privateURL[path], "http://"))
			url := base + "/" + path
			if path == "hostname" {
				url = "http://private.test:" + fmt.Sprint(privateAddr.Port())
			}
			if path == "redirect" || path == "hostname" {
				msg, bad := call(t, c, "browser_navigate", map[string]any{"url": url})
				if !bad || !strings.Contains(msg, "proxy refused") {
					t.Fatalf("navigation result = %q, error=%t", msg, bad)
				}
			} else {
				good(t, c, "browser_navigate", map[string]any{"url": url})
				if path == "click" {
					describe(t, c)
					_, _ = call(t, c, "browser_click", map[string]any{"selector": `[data-plori-el="0"]`})
				}
			}
			select {
			case <-refused[privateAddr]:
			case <-time.After(3 * time.Second):
				t.Fatalf("request did not reach the proxy address check, title = %q", describe(t, c).Title)
			}
			if path == "ws" || path == "img" || path == "fetch" {
				waitFor(t, func() bool { return describe(t, c).Title == "refused" })
			}
			if n := hits.Load(); n != 0 {
				t.Fatalf("private server received %d requests", n)
			}
		})
	}
	if resolver.lookups.Load() == 0 {
		t.Error("private.test was never resolved")
	}
	other := managedServerWithOptions(t, Options{ProfileDir: s.opts.ProfileDir})
	if _, err := other.Session(t.Context()); err != nil || other.process != nil {
		t.Fatalf("guarded reuse: %v", err)
	}
	s.process.guard.stop()
	<-s.process.guard.done
	for _, srv := range []*Server{s, other} {
		if _, err := srv.Session(t.Context()); !errors.Is(err, errNetworkGuard) {
			t.Fatalf("lost proxy: %v", err)
		}
	}
}

func TestGuardedAttachment(t *testing.T) {
	s := New(Options{UserDataDir: t.TempDir()})
	s.Start(t.Context())
	defer s.Close()
	msg, bad := call(t, client(t, s), "browser_describe", map[string]any{})
	if !bad || !strings.Contains(msg, "Attaching to an existing Chrome browser requires AllowLocal") || s.State() != Refused {
		t.Fatalf("%q, state %s", msg, s.State())
	}
}

func TestGuardedServerRejectsUnguardedChrome(t *testing.T) {
	dir := t.TempDir()
	s := managedServer(t, dir)
	if _, err := s.Session(t.Context()); err != nil {
		t.Fatal(err)
	}
	guarded := managedServerWithOptions(t, Options{ProfileDir: dir})
	if _, err := guarded.Session(t.Context()); !errors.Is(err, errNetworkGuard) || guarded.process != nil {
		t.Fatalf("unguarded reuse: %v", err)
	}
}

func TestManagedRefusesConflictingProxySettings(t *testing.T) {
	s := managedServerWithOptions(t, Options{ProfileDir: t.TempDir()})
	s.testChromeArgs = append(s.testChromeArgs, "--no-proxy-server", "--disable-background-networking")
	if _, err := s.Session(t.Context()); !errors.Is(err, errNetworkGuard) || s.State() != Refused {
		t.Fatalf("conflicting proxy settings: err = %v, state = %s", err, s.State())
	}
}

func TestProxyRules(t *testing.T) {
	s := New(Options{})
	g, err := s.networkPolicy.start()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { g.stop(); <-g.done }()
	for _, cmd := range []byte{statute.CommandBind, statute.CommandAssociate} {
		c, err := net.DialTimeout("tcp", g.address, time.Second)
		if err != nil {
			t.Fatal(err)
		}
		func() {
			defer c.Close()
			_ = c.SetDeadline(time.Now().Add(time.Second))
			if _, err := c.Write([]byte{5, 1, 0}); err != nil {
				t.Fatal(err)
			}
			var hello [2]byte
			if _, err = io.ReadFull(c, hello[:]); err != nil || hello != [2]byte{5, 0} {
				t.Fatalf("SOCKS hello %v, %v", hello, err)
			}
			if _, err = c.Write([]byte{5, cmd, 0, 1, 1, 1, 1, 1, 0, 80}); err != nil {
				t.Fatal(err)
			}
			var reply [2]byte
			if _, err = io.ReadFull(c, reply[:]); err != nil || reply != [2]byte{5, statute.RepRuleFailure} {
				t.Fatalf("command %d reply %v, %v", cmd, reply, err)
			}
		}()
	}
	proxy, err := socks.SOCKS5("tcp", g.address, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	local := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer local.Close()
	conn, err := proxy.Dial("tcp", local.Listener.Addr().String())
	if err == nil {
		conn.Close()
		t.Fatal("CONNECT to loopback succeeded")
	}
}
