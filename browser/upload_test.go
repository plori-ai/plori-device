package browser

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/plori-ai/plori-device/core"
	"github.com/plori-ai/plori-device/devicewire"
)

func TestLocalUploadBoundary(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	allowed := filepath.Join(root, "exports")
	if err := os.Mkdir(allowed, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(allowed, "clip.mp4")
	outside := filepath.Join(root, "private.mp4")
	for _, name := range []string{path, outside} {
		if err := os.WriteFile(name, []byte("video"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	link := filepath.Join(allowed, "link.mp4")
	if err := os.Symlink(filepath.Join("..", "private.mp4"), link); err != nil {
		t.Fatal(err)
	}
	store := core.FileItem[core.BrowserUploadSettings]{Path: filepath.Join(root, "settings.json")}
	opts := Options{UploadSettingsPath: store.Path}
	attempt := func(name string) error {
		_, _, err := stageUpload(t.Context(), opts, uploadSource{LocalPath: name}, t.TempDir(), tabUploadLimit)
		return err
	}
	refused := func(name string) {
		t.Helper()
		if err := attempt(name); err == nil || !strings.Contains(err.Error(), "allowed upload directory") {
			t.Fatalf("%s: %v", name, err)
		}
	}
	refused(path)
	if err := store.Save(core.BrowserUploadSettings{UploadDirectories: []string{allowed}}); err != nil {
		t.Fatal(err)
	}
	if err := attempt(path); err != nil {
		t.Fatal(err)
	}
	subdir := filepath.Join(allowed, "subdir")
	if err := os.Mkdir(subdir, 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{outside, link, subdir, "clip.mp4"} {
		refused(name)
	}
	inside := filepath.Join(allowed, "alias.mp4")
	if err := os.Symlink(path, inside); err != nil {
		t.Fatal(err)
	}
	if err := attempt(inside); err != nil {
		t.Fatal(err)
	}
	if err := store.Save(core.BrowserUploadSettings{}); err != nil {
		t.Fatal(err)
	}
	refused(path)
}

func TestWorkspaceUploadBoundary(t *testing.T) {
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { t.Error("request reached another origin") }))
	defer other.Close()
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("t") {
		case "redirect":
			http.Redirect(w, r, other.URL, http.StatusFound)
		case "length":
			w.Header().Set("Content-Length", "5")
			fmt.Fprint(w, "video")
		default:
			w.(http.Flusher).Flush()
			fmt.Fprint(w, "video")
		}
	}))
	defer api.Close()
	for _, tc := range []struct {
		name, raw string
		size      int64
		want      string
	}{
		{"origin", other.URL + "/v1/runs/r/files/dl?path=/movie.mp4&t=x", 5, "configured Plori API origin"},
		{"route", api.URL + "/v1/devices", 5, "signed Workspace"},
		{"redirect", api.URL + "/v1/runs/r/files/dl?path=/movie.mp4&t=redirect", 5, "did not return"},
		{"header", api.URL + "/v1/runs/r/files/dl?path=/movie.mp4&t=length", 4, errUploadSize.Error()},
		{"stream", api.URL + "/v1/runs/r/files/dl?path=/movie.mp4&t=chunked", 4, errUploadSize.Error()},
		{"exact", api.URL + "/v1/runs/r/files/dl?path=/movie.mp4&t=chunked", 5, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			file, n, err := stageUpload(t.Context(), Options{APIOrigin: api.URL}, uploadSource{DownloadURL: tc.raw}, t.TempDir(), tc.size)
			if tc.want != "" {
				if err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("error=%v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			b, err := os.ReadFile(file)
			if err != nil || string(b) != "video" || n != 5 || filepath.Base(file) != "movie.mp4" {
				t.Fatalf("file=%s n=%d data=%q error=%v", file, n, b, err)
			}
		})
	}
}

func TestBrowserAttachFiles(t *testing.T) {
	profile := t.TempDir()
	startChrome(t, profile)
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/page" {
			http.ServeFile(w, r, "testdata/upload.html")
			return
		}
		if r.URL.Path == "/v1/runs/r/files/dl" {
			fmt.Fprint(w, "render")
			return
		}
		http.NotFound(w, r)
	}))
	defer api.Close()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	local := filepath.Join(dir, "captions.txt")
	if err := os.WriteFile(local, []byte("captions"), 0600); err != nil {
		t.Fatal(err)
	}
	settings := core.FileItem[core.BrowserUploadSettings]{Path: filepath.Join(t.TempDir(), "settings.json")}
	if err := settings.Save(core.BrowserUploadSettings{UploadDirectories: []string{dir}}); err != nil {
		t.Fatal(err)
	}
	s := New(Options{UserDataDir: profile, AllowLocal: true, APIOrigin: api.URL, UploadSettingsPath: settings.Path})
	s.Start(t.Context())
	t.Cleanup(s.Close)
	waitFor(t, func() bool { return s.State() == Connected })
	c := client(t, s)
	good(t, c, "browser_navigate", map[string]any{"url": api.URL + "/page"})
	desc := good(t, c, "browser_describe", map[string]any{"include_file_inputs": true})
	if !strings.Contains(desc, `"role":"input:file"`) {
		t.Fatal(desc)
	}
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	a := map[string]any{"selector": `[data-plori-el="0"]`, "files": []map[string]string{
		{"local_path": local}, {"download_url": api.URL + "/v1/runs/r/files/dl?path=/video.mp4&t=signed"},
	}}
	invalid := map[string]any{"selector": a["selector"], "files": []map[string]string{{"local_path": local}, {"local_path": filepath.Join(tmp, "outside.mp4")}}}
	if text, failed := call(t, c, devicewire.ToolBrowserUpload, invalid); !failed || !strings.Contains(text, "allowed upload directory") {
		t.Fatalf("partial group: %s", text)
	}
	if left, err := os.ReadDir(tmp); err != nil || len(left) != 0 {
		t.Fatalf("partial group temporary files=%v error=%v", left, err)
	}
	good(t, c, devicewire.ToolBrowserUpload, a)
	waitFor(t, func() bool { return strings.Contains(describe(t, c).Text, "captions.txt=captions, video.mp4=render") })
	dirs, err := filepath.Glob(filepath.Join(tmp, "plori-upload-*"))
	if err != nil || len(dirs) != 1 {
		t.Fatalf("temporary directories=%v error=%v", dirs, err)
	}
	st, err := os.Stat(dirs[0])
	if err != nil || st.Mode().Perm()&0077 != 0 {
		t.Fatalf("temporary directory permissions: %v %v", st, err)
	}
	good(t, c, "browser_close", map[string]any{})
	if _, err := os.Stat(dirs[0]); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("temporary directory after close: %v", err)
	}
	b, err := os.ReadFile(local)
	if err != nil || string(b) != "captions" {
		t.Fatalf("original after close: %q %v", b, err)
	}
}
