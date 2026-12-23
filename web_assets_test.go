package main

// Static and serving guards for the Sandman Console assets: the
// Sandman Console must work offline (no external runtime URLs, fonts vendored
// with licenses), and vendored Vue/font assets must be served from the
// embedded FS with the right MIME type and revalidating cache headers.

import (
	"io/fs"
	"net/http"
	"net/http/httptest"
	"path"
	"regexp"
	"strings"
	"testing"
)

var (
	htmlCommentRE  = regexp.MustCompile(`(?s)<!--.*?-->`)
	blockCommentRE = regexp.MustCompile(`(?s)/\*.*?\*/`)
	urlRE          = regexp.MustCompile(`(?i)(?:https?:)?//[a-z0-9-]+(?:\.[a-z0-9-]+)+(?:[^\s"'<>)\\]*)?`)
	fontSrcRE      = regexp.MustCompile(`url\("([^"]+)"\)`)
)

// allowedDocURL lists external URLs that are inert documentation or
// identifiers in runtime assets: XML namespace constants in vendored Vue
// and Vue's human-readable compiler/runtime error reference link. None
// are fetched by the dashboard.
func allowedDocURL(u string) bool {
	lower := strings.ToLower(u)
	for _, prefix := range []string{
		"http://www.w3.org/",
		"https://www.w3.org/",
		"https://vuejs.org/error-reference/",
	} {
		if strings.HasPrefix(lower, prefix) {
			return true
		}
	}
	return false
}

// externalRuntimeURLs returns external URLs in a first-party runtime
// asset after removing comments (pure attribution/documentation links in
// comments are not runtime requests).
func externalRuntimeURLs(name string, b []byte) []string {
	text := string(b)
	switch path.Ext(name) {
	case ".html":
		text = htmlCommentRE.ReplaceAllString(text, "")
	case ".css":
		text = blockCommentRE.ReplaceAllString(text, "")
	case ".js", ".mjs":
		text = blockCommentRE.ReplaceAllString(text, "")
		var kept []string
		for _, line := range strings.Split(text, "\n") {
			if strings.HasPrefix(strings.TrimSpace(line), "//") {
				continue
			}
			kept = append(kept, line)
		}
		text = strings.Join(kept, "\n")
	default:
		return nil
	}
	var found []string
	for _, u := range urlRE.FindAllString(text, -1) {
		if !allowedDocURL(u) {
			found = append(found, u)
		}
	}
	return found
}

func TestExternalRuntimeURLGuard(t *testing.T) {
	cases := []struct {
		name string
		file string
		body string
		bad  bool
	}{
		{"external stylesheet", "index.html", `<link href="https://fonts.googleapis.com/css2?family=X" rel="stylesheet">`, true},
		{"protocol-relative script", "index.html", `<script src="//cdn.example.invalid/vue.js"></script>`, true},
		{"external import", "app.js", `import x from "https://cdn.example.invalid/x.js"`, true},
		{"external css url", "eva.css", `body { background: url(https://cdn.example.invalid/x.png); }`, true},
		{"css comment attribution", "eva.css", `/* adapted from https://www.ff.bio/ui/evangelion */`, false},
		{"js comment docs", "app.js", "// see https://example.invalid/docs\nconst x = 1;", false},
		{"html comment docs", "index.html", "<!-- https://example.invalid/docs --><div></div>", false},
		{"w3c namespace", "vendor/vue/vue.js", `const ns = "http://www.w3.org/2000/svg";`, false},
		{"local asset", "index.html", `<link rel="stylesheet" href="/ui/vendor/fonts/fonts.css">`, false},
	}
	for _, tc := range cases {
		got := externalRuntimeURLs(tc.file, []byte(tc.body))
		if tc.bad && len(got) == 0 {
			t.Errorf("%s: guard missed external runtime URL in %q", tc.name, tc.body)
		}
		if !tc.bad && len(got) != 0 {
			t.Errorf("%s: guard rejected allowed link %v", tc.name, got)
		}
	}
}

func TestWebAssetsHaveNoExternalRuntimeURLs(t *testing.T) {
	examined := 0
	err := fs.WalkDir(webUI, "web", func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		rel := strings.TrimPrefix(name, "web/")
		// Tests, license/attribution text, and design notes are not
		// runtime assets served to the dashboard page.
		if strings.HasPrefix(rel, "test/") || strings.HasSuffix(rel, ".md") || strings.HasSuffix(rel, ".txt") {
			return nil
		}
		switch path.Ext(rel) {
		case ".html", ".css", ".js", ".mjs":
		default:
			return nil
		}
		b, err := webUI.ReadFile(name)
		if err != nil {
			return err
		}
		examined++
		if found := externalRuntimeURLs(rel, b); len(found) > 0 {
			t.Errorf("%s contains external runtime URL(s): %v", rel, found)
		}
		// The vendored Vue bundle must remain pinned and notice-licensed.
		if rel == "vendor/vue/vue.esm-browser.prod.js" && !strings.Contains(string(b), "@license MIT") {
			t.Errorf("%s lost its MIT license header", rel)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk embedded web assets: %v", err)
	}
	if examined < 10 {
		t.Fatalf("examined %d runtime assets, want at least 10", examined)
	}
}

func TestWebFontsVendoredLocally(t *testing.T) {
	index, err := webUI.ReadFile("web/index.html")
	if err != nil {
		t.Fatalf("read index.html: %v", err)
	}
	html := string(index)
	if strings.Contains(html, "fonts.googleapis") || strings.Contains(html, "fonts.gstatic") {
		t.Fatalf("index.html still references Google Fonts")
	}
	if !strings.Contains(html, `/ui/vendor/fonts/fonts.css`) {
		t.Fatalf("index.html does not load the local font stylesheet")
	}

	fontsCSS, err := webUI.ReadFile("web/vendor/fonts/fonts.css")
	if err != nil {
		t.Fatalf("read fonts.css: %v", err)
	}
	matches := fontSrcRE.FindAllStringSubmatch(string(fontsCSS), -1)
	if len(matches) == 0 {
		t.Fatalf("fonts.css declares no local @font-face sources")
	}
	referenced := map[string]bool{}
	for _, m := range matches {
		ref := m[1]
		if strings.HasPrefix(ref, "http:") || strings.HasPrefix(ref, "https:") || strings.HasPrefix(ref, "//") {
			t.Fatalf("fonts.css references external font %q", ref)
		}
		if !strings.HasSuffix(ref, ".woff2") {
			t.Fatalf("fonts.css unexpected font format %q", ref)
		}
		rel := strings.TrimPrefix(path.Clean("/vendor/fonts/"+ref), "/")
		if _, err := fs.Stat(webUI, "web/"+rel); err != nil {
			t.Errorf("font %q referenced by fonts.css is not embedded: %v", ref, err)
		}
		referenced[rel] = true
	}
	for rel := range referenced {
		dir := path.Dir(rel)
		if _, err := fs.Stat(webUI, "web/"+dir+"/OFL.txt"); err != nil {
			t.Errorf("font family %s has no OFL license file: %v", dir, err)
		}
	}
	if _, err := fs.Stat(webUI, "web/vendor/fonts/ATTRIBUTION.txt"); err != nil {
		t.Errorf("font attribution notice missing: %v", err)
	}
	// Every bundled woff2 is referenced by fonts.css (no dead vendor payload).
	err = fs.WalkDir(webUI, "web/vendor/fonts", func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(name, ".woff2") {
			return err
		}
		rel := strings.TrimPrefix(name, "web/")
		if !referenced[rel] {
			t.Errorf("bundled font %s is not referenced by fonts.css", rel)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk fonts: %v", err)
	}
}

func TestWebBrandingUsesSandmanConsole(t *testing.T) {
	index, err := webUI.ReadFile("web/index.html")
	if err != nil {
		t.Fatalf("read index.html: %v", err)
	}
	if !strings.Contains(string(index), "<title>Sandman Console</title>") {
		t.Errorf("index.html title is not Sandman Console")
	}
	manifest, err := webUI.ReadFile("web/site.webmanifest")
	if err != nil {
		t.Fatalf("read site.webmanifest: %v", err)
	}
	if !strings.Contains(string(manifest), `"name": "Sandman Console"`) ||
		!strings.Contains(string(manifest), `"short_name": "Sandman Console"`) {
		t.Errorf("site.webmanifest does not name the Sandman Console")
	}
	app, err := webUI.ReadFile("web/app.js")
	if err != nil {
		t.Fatalf("read app.js: %v", err)
	}
	if !strings.Contains(string(app), `<h1><a href="#/investigate">Sandman Console</a></h1>`) {
		t.Errorf("app.js header is not branded Sandman Console")
	}
	if !strings.Contains(string(app), "<span>Sandman Console</span>") {
		t.Errorf("app.js footer is not branded Sandman Console")
	}
	for name, body := range map[string][]byte{
		"web/index.html":       index,
		"web/site.webmanifest": manifest,
		"web/app.js":           app,
	} {
		if strings.Contains(string(body), "sandmand") {
			t.Errorf("%s still uses the old sandmand brand", name)
		}
	}
}

func TestWebVendorAssetsServedWithMimeAndCache(t *testing.T) {
	h := (&daemon{}).apiHandler()
	get := func(target string, headers map[string]string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, target, nil)
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	// index: offline, local font CSS, no-cache.
	rec := get("/", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET / = %d", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
		t.Fatalf("GET / content-type = %q", ct)
	}
	if cc := rec.Header().Get("Cache-Control"); cc != "no-cache" {
		t.Fatalf("GET / cache-control = %q, want no-cache", cc)
	}
	if strings.Contains(rec.Body.String(), "fonts.googleapis") {
		t.Fatalf("GET / still references Google Fonts")
	}

	checks := []struct {
		path  string
		mime  string
		magic string
	}{
		{"/ui/vendor/vue/vue.esm-browser.prod.js", "text/javascript", "vue v"},
		{"/ui/vendor/fonts/fonts.css", "text/css", "@font-face"},
		{"/ui/eva.css", "text/css", "--eva-mono"},
		{"/ui/vendor/fonts/share-tech-mono/share-tech-mono-400-latin.woff2", "font/woff2", "wOF2"},
		{"/ui/vendor/fonts/barlow-condensed/barlow-condensed-600-latin.woff2", "font/woff2", "wOF2"},
		{"/ui/vendor/fonts/ATTRIBUTION.txt", "text/plain", "Share Tech Mono"},
		{"/ui/vendor/fonts/newsreader/OFL.txt", "text/plain", "SIL Open Font License"},
		{"/ui/site.webmanifest", "application/manifest+json", "Sandman Console"},
	}
	for _, c := range checks {
		rec = get(c.path, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s = %d (%s)", c.path, rec.Code, rec.Body.String())
		}
		if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, c.mime) {
			t.Errorf("GET %s content-type = %q, want %s", c.path, ct, c.mime)
		}
		if cc := rec.Header().Get("Cache-Control"); cc != "no-cache" {
			t.Errorf("GET %s cache-control = %q, want no-cache", c.path, cc)
		}
		if rec.Header().Get("X-Content-Type-Options") != "nosniff" {
			t.Errorf("GET %s missing nosniff header", c.path)
		}
		etag := rec.Header().Get("Etag")
		if etag == "" {
			t.Errorf("GET %s has no ETag", c.path)
		}
		if len(rec.Body.Bytes()) == 0 || !strings.Contains(rec.Body.String(), c.magic) {
			if strings.HasPrefix(c.magic, "wOF2") {
				if len(rec.Body.Bytes()) < 4 || string(rec.Body.Bytes()[:4]) != "wOF2" {
					t.Errorf("GET %s body is not a WOFF2 file", c.path)
				}
			} else {
				t.Errorf("GET %s body lacks %q", c.path, c.magic)
			}
		}
		// Revalidation: unchanged embedded assets return 304 for the ETag.
		if etag != "" {
			rec = get(c.path, map[string]string{"If-None-Match": etag})
			if rec.Code != http.StatusNotModified {
				t.Errorf("GET %s If-None-Match = %d, want 304", c.path, rec.Code)
			}
			if rec.Body.Len() != 0 {
				t.Errorf("GET %s 304 carried %d body bytes", c.path, rec.Body.Len())
			}
		}
	}

	// Missing vendored assets keep the uniform JSON 404.
	rec = get("/ui/vendor/fonts/nope.woff2", nil)
	if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), `"error"`) {
		t.Fatalf("missing vendor asset = %d %q, want JSON 404", rec.Code, rec.Body.String())
	}
}
