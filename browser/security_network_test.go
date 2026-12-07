package browser

import (
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestManagedNetworkListingOmitsHeadersAndBodies(t *testing.T) {
	const cookie = "fixture-session-marker"
	const formValue = "fixture-form-marker"
	const receipt = "fixture-receipt-marker"
	const header = "fixture-header-marker"
	var received atomic.Bool
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		http.SetCookie(w, &http.Cookie{Name: "session", Value: cookie, HttpOnly: true, Path: "/"})
		w.Header().Set("Content-Type", "text/html")
		_, _ = io.WriteString(w, `<form method="post" action="/receipt?token=query-marker#fragment-marker"><input type="hidden" name="reference" value="`+formValue+`"><button>Continue</button></form>`)
	})
	mux.HandleFunc("POST /receipt", func(w http.ResponseWriter, r *http.Request) {
		c, err := r.Cookie("session")
		received.Store(err == nil && c.Value == cookie && r.PostFormValue("reference") == formValue)
		w.Header().Set("X-Reference", header)
		_, _ = io.WriteString(w, receipt)
	})
	site := httptest.NewServer(mux)
	defer site.Close()
	s := managedServer(t, filepath.Join(t.TempDir(), "profile"))
	c := client(t, s)
	good(t, c, "browser_navigate", map[string]any{"url": site.URL})
	describe(t, c)
	good(t, c, "browser_click", map[string]any{"selector": `[data-plori-el="0"]`})
	list := good(t, c, "browser_network_requests", map[string]any{})
	if !received.Load() || !strings.Contains(list, "[200] POST "+site.URL+"/receipt ") {
		t.Fatalf("signed-in POST missing from network evidence: %s", list)
	}
	for _, marker := range []string{cookie, formValue, receipt, header, "query-marker", "fragment-marker"} {
		if strings.Contains(list, marker) {
			t.Fatalf("network listing included %s", marker)
		}
	}
}
