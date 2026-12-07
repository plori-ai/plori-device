package browser

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/dom"
	"github.com/chromedp/chromedp"
	"github.com/plori-ai/plori-device/core"
	"github.com/plori-ai/plori-device/devicewire"
)

const tabUploadLimit int64 = 1 << 30

type uploadSource struct {
	LocalPath   string `json:"local_path,omitempty"`
	DownloadURL string `json:"download_url,omitempty"`
}

type tabUploads struct {
	dirs  []string
	bytes int64
	files int
}

func (u *tabUploads) clear() {
	for _, dir := range u.dirs {
		_ = os.RemoveAll(dir)
	}
	*u = tabUploads{}
}

func (t *tab) upload(ctx context.Context, opts Options, a arguments) (string, error) {
	if len(a.Files) == 0 || len(a.Files) > devicewire.MaxBrowserUploadFiles {
		return "", browserError("Select between 1 and 16 files")
	}
	if t.uploads.files+len(a.Files) > 128 {
		return "", browserError("A tab can attach up to 128 files")
	}
	selector := "input[type=file]:enabled:not([webkitdirectory])" + a.Selector
	if len(a.Files) > 1 {
		selector += "[multiple]"
	}
	ctx, cancel := context.WithTimeout(ctx, callWait)
	defer cancel()
	var staged int64
	var dir string
	err := chromedp.Do(ctx, chromedp.Func(func(ctx context.Context, target *chromedp.Target) error {
		doc, err := cdp.Call(ctx, target, dom.GetDocument, dom.GetDocumentParams{})
		if err != nil {
			return err
		}
		node, err := cdp.Call(ctx, target, dom.QuerySelector, dom.QuerySelectorParams{NodeID: doc.Root.NodeID, Selector: selector})
		if err != nil || node.NodeID == 0 {
			return browserError("Select an enabled file input that accepts the requested files")
		}
		dir, err = os.MkdirTemp("", "plori-upload-")
		if err != nil {
			return err
		}
		var files []string
		for i, source := range a.Files {
			sub := filepath.Join(dir, strconv.Itoa(i))
			if err := os.Mkdir(sub, 0700); err != nil {
				return err
			}
			file, n, err := stageUpload(ctx, opts, source, sub, tabUploadLimit-t.uploads.bytes-staged)
			if err != nil {
				return err
			}
			files = append(files, file)
			staged += n
		}
		_, err = cdp.Call(ctx, target, dom.SetFileInputFiles, dom.SetFileInputFilesParams{Files: files, NodeID: node.NodeID})
		if err != nil {
			return browserError("Chrome could not attach the files to this input")
		}
		return nil
	}))
	if err != nil {
		if dir != "" {
			_ = os.RemoveAll(dir)
		}
		return "", err
	}
	t.uploads.bytes += staged
	t.uploads.files += len(a.Files)
	t.uploads.dirs = append(t.uploads.dirs, dir)
	return "Files attached.", nil
}

var errUploadSize = errors.New("the tab has a 1 GiB file upload limit")

func stageUpload(ctx context.Context, opts Options, source uploadSource, dir string, remaining int64) (string, int64, error) {
	var reader io.ReadCloser
	var name string
	var size int64
	var err error
	switch {
	case source.LocalPath != "" && source.DownloadURL == "":
		reader, size, err = openLocalUpload(opts.UploadSettingsPath, source.LocalPath)
		name = filepath.Base(source.LocalPath)
	case source.DownloadURL != "" && source.LocalPath == "":
		reader, name, size, err = openWorkspaceUpload(ctx, opts.APIOrigin, source.DownloadURL)
	default:
		return "", 0, browserError("Select one source for each file")
	}
	if err != nil {
		return "", 0, err
	}
	defer func() { _ = reader.Close() }()
	stop := context.AfterFunc(ctx, func() { _ = reader.Close() })
	defer stop()
	if size > remaining {
		return "", 0, errUploadSize
	}
	if !filepath.IsLocal(name) || name == "." || filepath.Base(name) != name || strings.ContainsAny(name, "/\\:\x00") {
		return "", 0, browserError("Invalid upload filename")
	}
	file := filepath.Join(dir, name)
	dst, err := os.OpenFile(file, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return "", 0, browserError("Could not create the temporary file")
	}
	n, copyErr := io.Copy(dst, io.LimitReader(reader, remaining+1))
	closeErr := dst.Close()
	if n > remaining {
		return "", 0, errUploadSize
	}
	if copyErr != nil || closeErr != nil || ctx.Err() != nil || (size >= 0 && size != n) {
		return "", 0, browserError("Could not copy the upload file")
	}
	return file, n, nil
}

func openLocalUpload(settingsPath, name string) (*os.File, int64, error) {
	refused := browserError("Select a regular file inside an allowed upload directory")
	if !filepath.IsAbs(name) || name != filepath.Clean(name) || settingsPath == "" {
		return nil, 0, refused
	}
	settings, err := (core.FileItem[core.BrowserUploadSettings]{Path: settingsPath}).Load()
	if errors.Is(err, os.ErrNotExist) {
		return nil, 0, refused
	}
	if err != nil {
		return nil, 0, browserError("Could not read the upload settings")
	}
	for _, dir := range settings.UploadDirectories {
		if !filepath.IsAbs(dir) {
			continue
		}
		rel, err := filepath.Rel(dir, name)
		if err != nil || !filepath.IsLocal(rel) || rel == "." {
			continue
		}
		resolved, err := filepath.EvalSymlinks(name)
		if err != nil {
			continue
		}
		rel, err = filepath.Rel(dir, resolved)
		if err != nil || !filepath.IsLocal(rel) || rel == "." {
			continue
		}
		root, err := openUploadDirectory(dir)
		if err != nil {
			continue
		}
		before, err := root.Stat(rel)
		if err != nil || !before.Mode().IsRegular() {
			_ = root.Close()
			continue
		}
		f, err := root.OpenFile(rel, os.O_RDONLY|syscall.O_NONBLOCK, 0)
		_ = root.Close()
		if err != nil {
			continue
		}
		info, err := f.Stat()
		if err == nil && info.Mode().IsRegular() && os.SameFile(before, info) {
			return f, info.Size(), nil
		}
		_ = f.Close()
	}
	return nil, 0, refused
}

func openUploadDirectory(dir string) (*os.Root, error) {
	volume := filepath.VolumeName(dir) + string(filepath.Separator)
	root, err := os.OpenRoot(volume)
	if err != nil {
		return nil, err
	}
	for _, part := range strings.Split(strings.TrimPrefix(filepath.Clean(dir), volume), string(filepath.Separator)) {
		if part == "" {
			continue
		}
		info, err := root.Lstat(part)
		if err != nil || !info.IsDir() {
			_ = root.Close()
			return nil, errors.New("invalid upload directory")
		}
		next, err := root.OpenRoot(part)
		_ = root.Close()
		if err != nil {
			return nil, err
		}
		opened, err := next.Stat(".")
		if err != nil || !os.SameFile(info, opened) {
			_ = next.Close()
			return nil, errors.New("upload directory changed")
		}
		root = next
	}
	return root, nil
}

func openWorkspaceUpload(ctx context.Context, origin, raw string) (io.ReadCloser, string, int64, error) {
	base, err := url.Parse(origin)
	u, urlErr := url.Parse(raw)
	if err != nil || urlErr != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Hostname() == "" || u.User != nil ||
		u.Scheme != base.Scheme || !sameUploadHost(u, base) {
		return nil, "", 0, browserError("The download URL must use the configured Plori API origin")
	}
	route, matched := strings.CutPrefix(u.Path, strings.TrimRight(base.Path, "/")+"/v1/runs/")
	run, operation, _ := strings.Cut(route, "/")
	q := u.Query()
	if !matched || run == "" || path.Clean(u.Path) != u.Path || operation != "files/dl" || q.Get("path") == "" || q.Get("t") == "" {
		return nil, "", 0, browserError("Use a signed Workspace file download URL")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, "", 0, browserError("Invalid Workspace file download URL")
	}
	client := http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return nil, "", 0, browserError("Could not download the Workspace file")
	}
	if resp.StatusCode != http.StatusOK {
		_ = resp.Body.Close()
		return nil, "", 0, browserError("The Plori API did not return the Workspace file")
	}
	return resp.Body, path.Base(q.Get("path")), resp.ContentLength, nil
}

func sameUploadHost(u, base *url.URL) bool {
	port := ":443"
	if u.Scheme == "http" {
		port = ":80"
	}
	return strings.EqualFold(strings.TrimSuffix(u.Host, port), strings.TrimSuffix(base.Host, port))
}
