package browser

import (
	"bytes"
	"context"
	"fmt"
	"image/jpeg"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/storage"
	"github.com/chromedp/cdproto/target"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/plori-ai/plori-device/core"
	"github.com/plori-ai/plori-device/devicewire"
)

const webGLPage = `<!doctype html><title>loading</title><style>body{margin:0}canvas{display:block;width:100vw;height:100vh}</style>
<canvas></canvas><script>
const gl = document.querySelector('canvas').getContext('webgl2');
const shader = (type, source) => {
  const s = gl.createShader(type);
  gl.shaderSource(s, source);
  gl.compileShader(s);
  if (!gl.getShaderParameter(s, gl.COMPILE_STATUS)) console.error('shader failed:', gl.getShaderInfoLog(s));
  return s;
};
const program = gl.createProgram();
gl.attachShader(program, shader(gl.VERTEX_SHADER, '#version 300 es\nvoid main(){gl_Position=vec4(gl_VertexID==1?3.:-1.,gl_VertexID==2?3.:-1.,0,1);}'));
gl.attachShader(program, shader(gl.FRAGMENT_SHADER, '#version 300 es\nprecision highp float;uniform vec3 c;out vec4 o;void main(){o=vec4(c,1);}'));
gl.linkProgram(program);
gl.useProgram(program);
let held = 0, down = false;
addEventListener('keydown', e => { if (e.key === 'ArrowRight') { down = true; held = performance.now(); } });
addEventListener('keyup', e => { if (e.key === 'ArrowRight') { down = false; document.title = 'held ' + (performance.now() - held >= 200); } });
const frame = () => {
  gl.uniform3f(gl.getUniformLocation(program, 'c'), 0, .5, 1);
  gl.drawArrays(gl.TRIANGLES, 0, 3);
  requestAnimationFrame(frame);
};
frame();
shader(gl.FRAGMENT_SHADER, 'broken');
setTimeout(() => { throw new Error('page failure'); });
</script>`

func localClient(t *testing.T, s *Server) *mcp.ClientSession {
	t.Helper()
	a, b := mcp.NewInMemoryTransports()
	if _, err := s.MCP().Connect(core.WithRunScope(context.Background(), core.RunScope{Local: true}), b, nil); err != nil {
		t.Fatal(err)
	}
	c, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).Connect(context.Background(), a, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

func guardedLoopbackServer(t *testing.T) *Server {
	t.Helper()
	s := managedServerWithOptions(t, Options{ProfileDir: t.TempDir()})
	s.testChromeArgs = append(s.testChromeArgs, "--password-store=basic", "--disable-background-networking", "--enable-unsafe-swiftshader")
	return s
}

func port(srv *httptest.Server) int { return srv.Listener.Addr().(*net.TCPAddr).Port }

func TestLocalAgentSeesItsWebGLPage(t *testing.T) {
	s := guardedLoopbackServer(t)
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, webGLPage)
	}))
	defer site.Close()
	c := localClient(t, s)
	good(t, c, "browser_navigate", map[string]any{"url": fmt.Sprintf("http://localhost:%d/", port(site))})

	res, err := c.CallTool(t.Context(), &mcp.CallToolParams{Name: "browser_screenshot"})
	if err != nil || res.IsError || len(res.Content) != 1 {
		t.Fatalf("screenshot: %+v, %v", res, err)
	}
	if res.Meta[devicewire.MetaLocalPage] != true {
		t.Errorf("a localhost page has no local mark: %v", res.Meta)
	}
	shot, ok := res.Content[0].(*mcp.ImageContent)
	if !ok || shot.MIMEType != "image/jpeg" {
		t.Fatalf("screenshot content: %#v", res.Content[0])
	}
	img, err := jpeg.Decode(bytes.NewReader(shot.Data))
	if err != nil {
		t.Fatal(err)
	}
	r, g, b, _ := img.At(img.Bounds().Dx()/2, img.Bounds().Dy()/2).RGBA()
	if r>>8 > 20 || g>>8 < 100 || g>>8 > 155 || b>>8 < 235 {
		t.Errorf("canvas colour = %d,%d,%d in %v", r>>8, g>>8, b>>8, img.Bounds())
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	frames := 0
	_ = s.Watch(ctx, s.Pages()[0].TargetID, viewSize(640, 480, 1), func(ViewFrame) { frames++; cancel() })
	if frames == 0 {
		t.Error("the live view received no frame")
	}

	waitFor(t, func() bool {
		text := good(t, c, "browser_console_messages", nil)
		return strings.Contains(text, "[error] shader failed: ERROR:") && strings.Contains(text, "Error: page failure")
	})
	good(t, c, "browser_press_key", map[string]any{"key": "ArrowRight", "hold_ms": 250})
	waitFor(t, func() bool { return describe(t, c).Title == "held true" })
}

func TestLoopbackContextIsolation(t *testing.T) {
	s := guardedLoopbackServer(t)
	s.testChromeArgs = append(s.testChromeArgs, "--disable-features=LocalNetworkAccessChecks")
	s.networkPolicy.resolver = new(fixtureResolver)
	var hits atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits.Add(1) }))
	defer other.Close()
	const lan = "http://10.0.0.1/"
	page := func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/redirect":
			http.Redirect(w, r, other.URL, http.StatusFound)
		case "/leave":
			http.Redirect(w, r, r.URL.Query().Get("to"), http.StatusFound)
		case "/redirect-lan":
			http.Redirect(w, r, lan, http.StatusFound)
		case "/fetch":
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprintf(w, `<title>loading</title><script>fetch(%q,{mode:"no-cors"}).then(()=>document.title="reached",()=>document.title="refused")</script>`, r.URL.Query().Get("to"))
		case "/ws":
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprintf(w, `<title>loading</title><script>new WebSocket("ws://127.0.0.1:%d/").onerror=()=>document.title="refused"</script>`, port(other))
		default:
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprintf(w, "<p>cookies: %s</p>", r.Header.Get("Cookie"))
		}
	}
	site := httptest.NewServer(http.HandlerFunc(page))
	defer site.Close()
	public := httptest.NewServer(http.HandlerFunc(page))
	defer public.Close()
	s.networkPolicy.restricted = func(dst netip.AddrPort) bool {
		return int(dst.Port()) != port(public) && restrictedAddress(dst.Addr())
	}
	session, err := s.Session(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cdp.Call(t.Context(), session, storage.SetCookies, storage.SetCookiesParams{Cookies: []*network.CookieParam{
		{Name: "signin", Value: "person", Domain: "localhost", Path: "/"},
		{Name: "signin", Value: "person", Domain: "site.test", Path: "/"},
	}}); err != nil {
		t.Fatal(err)
	}

	c := localClient(t, s)
	base := fmt.Sprintf("http://localhost:%d", port(site))
	publicURL := fmt.Sprintf("http://site.test:%d", port(public))
	open := func(url string) (string, bool) { return call(t, c, "browser_navigate", map[string]any{"url": url}) }
	site6 := httptest.NewUnstartedServer(http.HandlerFunc(page))
	site6.Listener.Close()
	if site6.Listener, err = net.Listen("tcp6", "[::1]:0"); err != nil {
		t.Fatal(err)
	}
	site6.Start()
	defer site6.Close()
	for _, url := range []string{site6.URL, site.URL, base} {
		good(t, c, "browser_navigate", map[string]any{"url": url})
		if text := describe(t, c).Text; text != "cookies:" {
			t.Fatalf("%s page = %q", url, text)
		}
	}
	for _, path := range []string{"/redirect", "/redirect-lan"} {
		if text, bad := open(base + path); !bad || !strings.Contains(text, "Could not connect") {
			t.Errorf("%s: %q, error=%t", path, text, bad)
		}
	}
	rebound := fmt.Sprintf("http://private.test:%d/", port(site))
	for _, path := range []string{"/fetch?to=" + other.URL, "/fetch?to=" + lan, "/fetch?to=" + rebound, "/ws"} {
		good(t, c, "browser_navigate", map[string]any{"url": base + path})
		waitFor(t, func() bool { return describe(t, c).Title != "loading" })
		if title := describe(t, c).Title; title != "refused" {
			t.Errorf("%s: %s", path, title)
		}
	}
	if text, bad := open(lan); !bad || text != "Error: Private or local addresses are not allowed. Ask the person to open the address in their own browser" {
		t.Errorf("LAN address: %q, error=%t", text, bad)
	}

	// The first page left localhost inside the separate context, the second is in the profile.
	for _, url := range []string{base + "/leave?to=" + publicURL, publicURL} {
		good(t, c, "browser_navigate", map[string]any{"url": url})
		shot, err := c.CallTool(t.Context(), &mcp.CallToolParams{Name: "browser_screenshot"})
		if err != nil || shot.IsError || shot.Meta[devicewire.MetaLocalPage] != nil {
			t.Errorf("screenshot of a public page after %s: %+v, %v", url, shot, err)
		}
	}
	if text := describe(t, c).Text; text != "cookies: signin=person" {
		t.Fatalf("public page in the profile = %q", text)
	}
	waitFor(t, func() bool {
		contexts, err := cdp.Call(t.Context(), session, target.GetBrowserContexts, cdp.Empty{})
		return err == nil && len(contexts.BrowserContextIDs) == 0
	})
	good(t, c, "browser_navigate", map[string]any{"url": publicURL + "/fetch?to=" + base})
	waitFor(t, func() bool { return describe(t, c).Title == "refused" })
	if text, bad := call(t, c, "browser_press_key", map[string]any{"key": "ArrowUp"}); !bad || !strings.Contains(text, "only Enter") {
		t.Errorf("key in the profile: %q, error=%t", text, bad)
	}
	if n := hits.Load(); n != 0 {
		t.Errorf("the other local server received %d requests", n)
	}
}

func TestRelayCallerGetsNoLocalTools(t *testing.T) {
	c := client(t, New(Options{}))
	list, err := c.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range list.Tools {
		schema := fmt.Sprint(tool.InputSchema)
		if tool.Name == devicewire.ToolBrowserScreenshot || strings.Contains(schema, devicewire.ArgHoldMS) || tool.Description != "" {
			t.Errorf("relay caller sees %s: %s %q", tool.Name, schema, tool.Description)
		}
	}
	for name, args := range map[string]map[string]any{
		"browser_screenshot": nil,
		"browser_navigate":   {"url": "http://localhost:3000/"},
		"browser_press_key":  {"key": "ArrowUp"},
	} {
		if text, bad := call(t, c, name, args); !bad || strings.Contains(text, "AllowLocal") {
			t.Errorf("%s: %q, error=%t", name, text, bad)
		}
	}
}
