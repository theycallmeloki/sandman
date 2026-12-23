package main

// Embedded read-only web dashboard. The daemon serves it on the same
// port as the HTTP API: GET / returns index.html, /ui/* the static
// assets (Vue vendored, no build step, no external CDN), and everything
// under /api/v1/ is untouched — the dashboard is a pure GET consumer of
// the existing API. All writes stay in the CLI; the UI never issues a
// mutating request.

import (
	"bytes"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"path"
	"strings"
)

//go:embed web
var webUI embed.FS

// webContentTypes pins the MIME types the dashboard relies on instead of
// depending on the host's /etc/mime.types table (woff2 in particular is
// absent from many minimal images and would otherwise be served as
// application/octet-stream).
var webContentTypes = map[string]string{
	".css":         "text/css; charset=utf-8",
	".html":        "text/html; charset=utf-8",
	".ico":         "image/x-icon",
	".js":          "text/javascript; charset=utf-8",
	".json":        "application/json; charset=utf-8",
	".mjs":         "text/javascript; charset=utf-8",
	".otf":         "font/otf",
	".png":         "image/png",
	".svg":         "image/svg+xml",
	".ttf":         "font/ttf",
	".txt":         "text/plain; charset=utf-8",
	".webmanifest": "application/manifest+json; charset=utf-8",
	".woff":        "font/woff",
	".woff2":       "font/woff2",
}

func webContentType(name string) string {
	ext := strings.ToLower(path.Ext(name))
	if ct, ok := webContentTypes[ext]; ok {
		return ct
	}
	if ct := mime.TypeByExtension(ext); ct != "" {
		return ct
	}
	return "application/octet-stream"
}

// webIndexH serves the dashboard's index.html at GET /.
func (d *daemon) webIndexH(w http.ResponseWriter, r *http.Request) error {
	b, err := webUI.ReadFile("web/index.html")
	if err != nil {
		return err
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	_, _ = w.Write(b)
	return nil
}

// webAssetH serves a dashboard asset from the embedded FS under /ui/.
// Assets are revalidated rather than cached so a new daemon binary's
// dashboard replaces the old one immediately.
func (d *daemon) webAssetH(w http.ResponseWriter, r *http.Request) error {
	sub, err := fs.Sub(webUI, "web")
	if err != nil {
		return err
	}
	name := strings.TrimPrefix(r.URL.Path, "/ui/")
	f, err := sub.Open(name)
	if err != nil {
		// a missing asset is a 404, not the generic 400 hErr would
		// produce for a returned error
		writeErr(w, http.StatusNotFound, "no such asset: "+name)
		return nil
	}
	defer func() { _ = f.Close() }()
	st, err := f.Stat()
	if err != nil {
		return err
	}
	if st.IsDir() {
		return fmt.Errorf("no such asset: %s", name)
	}
	b, err := io.ReadAll(f)
	if err != nil {
		return err
	}
	sum := sha256.Sum256(b)
	// Assets are revalidated (no-cache) so a new daemon binary's dashboard
	// replaces the old one immediately; the content ETag makes that
	// revalidation a cheap 304 for unchanged vendor/font assets.
	w.Header().Set("Content-Type", webContentType(name))
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Etag", `"`+hex.EncodeToString(sum[:16])+`"`)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	http.ServeContent(w, r, name, st.ModTime(), bytes.NewReader(b))
	return nil
}
