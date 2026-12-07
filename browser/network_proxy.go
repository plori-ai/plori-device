package browser

import (
	"context"
	"net"
	"net/netip"
	"strings"
	"syscall"
	"time"

	socks5 "github.com/things-go/go-socks5"
)

type networkPolicy struct {
	resolver   socks5.NameResolver
	restricted func(netip.AddrPort) bool
}

type dialTimeResolver struct{}

func (dialTimeResolver) Resolve(ctx context.Context, name string) (context.Context, net.IP, error) {
	host := strings.TrimSuffix(strings.ToLower(name), ".")
	if host == "localhost" || strings.HasSuffix(host, ".localhost") || strings.HasSuffix(host, ".local") {
		return ctx, nil, errPrivateAddress
	}
	// The dialer resolves names and checks each numeric candidate immediately before connect.
	return ctx, nil, nil
}

var errPrivateAddress = browserError("Private or local addresses are not allowed")

type networkGuard struct {
	address string
	stop    context.CancelFunc
	done    chan struct{}
}

func (p networkPolicy) start() (*networkGuard, error) {
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	g := &networkGuard{address: l.Addr().String(), stop: cancel, done: make(chan struct{})}
	context.AfterFunc(ctx, func() { _ = l.Close() })
	dialer := net.Dialer{Timeout: 15 * time.Second, ControlContext: func(_ context.Context, _, address string, _ syscall.RawConn) error {
		dst, err := netip.ParseAddrPort(address)
		if err != nil || p.restricted(dst) {
			return errPrivateAddress
		}
		return nil
	}}
	server := socks5.NewServer(
		socks5.WithResolver(p.resolver),
		socks5.WithRule(&socks5.PermitCommand{EnableConnect: true}),
		socks5.WithDial(func(_ context.Context, network, address string) (net.Conn, error) {
			c, err := dialer.DialContext(ctx, network, address)
			if err != nil {
				return nil, err
			}
			return &guardedConn{TCPConn: c.(*net.TCPConn), stop: context.AfterFunc(ctx, func() { _ = c.Close() })}, nil
		}),
	)
	go func() {
		defer close(g.done)
		defer cancel()
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				stop := context.AfterFunc(ctx, func() { _ = c.Close() })
				defer stop()
				_ = server.ServeConn(c)
			}()
		}
	}()
	return g, nil
}

type guardedConn struct {
	*net.TCPConn
	stop func() bool
}

func (c *guardedConn) Close() error {
	c.stop()
	return c.TCPConn.Close()
}

func guardFlags(address string) []string {
	return []string{
		"--proxy-server=socks5://" + address,
		"--proxy-bypass-list=<-loopback>",
		"--host-resolver-rules=MAP * ~NOTFOUND, EXCLUDE 127.0.0.1",
		"--blink-settings=dnsPrefetchingEnabled=false,preloadingDisabled=true",
		"--dns-prefetch-disable",
		"--disable-preconnect",
		"--disable-quic",
		"--webrtc-ip-handling-policy=disable_non_proxied_udp",
		"--force-webrtc-ip-handling-policy=disable_non_proxied_udp",
		"--disable-extensions",
	}
}
