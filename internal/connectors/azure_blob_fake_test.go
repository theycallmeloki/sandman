package connectors

import (
	"crypto/hmac"
	"crypto/md5"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
)

type fakeAzureBlobObject struct {
	data     []byte
	etag     string
	md5      string
	blobType string
}

type fakeAzureBlob struct {
	mu           sync.Mutex
	account      string
	container    string
	blobs        map[string]fakeAzureBlobObject
	etagSeq      int
	pageSize     int
	authMode     string // sas | sharedKey | entra
	sasSig       string
	sharedKey    []byte
	token        string
	tokenSeq     int
	tokenForms   []url.Values
	tokenStatus  int
	tokenError   string
	rejectOnce   bool
	cursorErrors int
	redirectTo   string
	blobTypes    map[string]string

	getETagOverride          string
	getContentLengthOverride string
}

func newFakeAzureBlob(account, container string) *fakeAzureBlob {
	return &fakeAzureBlob{
		account:   account,
		container: container,
		blobs:     map[string]fakeAzureBlobObject{},
		pageSize:  1000,
		authMode:  "sas",
		blobTypes: map[string]string{},
	}
}

func (f *fakeAzureBlob) set(name string, data []byte) fakeAzureBlobObject {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.etagSeq++
	sum := md5.Sum(data)
	obj := fakeAzureBlobObject{
		data:     append([]byte(nil), data...),
		etag:     fmt.Sprintf("etag-%d", f.etagSeq),
		md5:      base64.StdEncoding.EncodeToString(sum[:]),
		blobType: "BlockBlob",
	}
	f.blobs[name] = obj
	return obj
}

func (f *fakeAzureBlob) remove(name string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.blobs, name)
}

type fakeAzureBlobServer struct {
	*httptest.Server
	fake *fakeAzureBlob
}

func newFakeAzureBlobServer(f *fakeAzureBlob) *fakeAzureBlobServer {
	s := &fakeAzureBlobServer{fake: f}
	s.Server = httptest.NewServer(http.HandlerFunc(s.handle))
	return s
}

func writeAzureXML(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/xml")
	w.WriteHeader(status)
	_ = xml.NewEncoder(w).Encode(v)
}

func writeAzureError(w http.ResponseWriter, status int, code string) {
	w.Header().Set("Content-Type", "application/xml")
	w.WriteHeader(status)
	fmt.Fprintf(w, "<Error><Code>%s</Code><Message>test error</Message></Error>", code)
}

func (s *fakeAzureBlobServer) handle(w http.ResponseWriter, r *http.Request) {
	f := s.fake
	if r.URL.Path == "/token" {
		s.handleToken(w, r)
		return
	}
	f.mu.Lock()
	redirectTo := f.redirectTo
	rejectOnce := f.rejectOnce
	if rejectOnce {
		f.rejectOnce = false
	}
	authMode := f.authMode
	currentToken := f.token
	sasSig := f.sasSig
	sharedKey := append([]byte(nil), f.sharedKey...)
	account := f.account
	f.mu.Unlock()
	if redirectTo != "" {
		http.Redirect(w, r, redirectTo, http.StatusFound)
		return
	}
	if rejectOnce {
		writeAzureError(w, http.StatusUnauthorized, "AuthenticationFailed")
		return
	}
	switch authMode {
	case "sas":
		if r.URL.Query().Get("sig") != sasSig {
			writeAzureError(w, http.StatusForbidden, "AuthenticationFailed")
			return
		}
	case "sharedKey":
		want := fakeExpectedAzureSharedKey(r, account, sharedKey)
		if r.Header.Get("Authorization") != want {
			writeAzureError(w, http.StatusForbidden, "AuthenticationFailed")
			return
		}
	case "entra":
		if r.Header.Get("Authorization") != "Bearer "+currentToken {
			writeAzureError(w, http.StatusUnauthorized, "AuthenticationFailed")
			return
		}
	}

	escaped := r.URL.EscapedPath()
	containerPath := "/" + f.container
	if escaped == containerPath {
		s.handleList(w, r)
		return
	}
	if strings.HasPrefix(escaped, containerPath+"/") {
		rawName := strings.TrimPrefix(escaped, containerPath+"/")
		name, err := url.PathUnescape(rawName)
		if err != nil {
			writeAzureError(w, http.StatusBadRequest, "InvalidQueryParameterValue")
			return
		}
		s.handleGet(w, r, name)
		return
	}
	writeAzureError(w, http.StatusNotFound, "ContainerNotFound")
}

func (s *fakeAzureBlobServer) handleToken(w http.ResponseWriter, r *http.Request) {
	f := s.fake
	if r.Method != http.MethodPost {
		http.Error(w, "method", http.StatusMethodNotAllowed)
		return
	}
	_ = r.ParseForm()
	f.mu.Lock()
	f.tokenForms = append(f.tokenForms, r.PostForm)
	status := f.tokenStatus
	code := f.tokenError
	if status == 0 {
		f.tokenSeq++
		f.token = fmt.Sprintf("fake-entra-token-%d", f.tokenSeq)
	}
	token := f.token
	f.mu.Unlock()
	if status != 0 {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(map[string]any{"error": code})
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"access_token": token,
		"token_type":   "Bearer",
		"expires_in":   3600,
	})
}

type fakeAzureBlobListXML struct {
	XMLName    xml.Name `xml:"EnumerationResults"`
	NextMarker string   `xml:"NextMarker,omitempty"`
	Blobs      struct {
		Blob []struct {
			Name       string `xml:"Name"`
			Properties struct {
				ContentLength int64  `xml:"Content-Length"`
				ETag          string `xml:"Etag"`
				ContentMD5    string `xml:"Content-MD5,omitempty"`
				BlobType      string `xml:"BlobType"`
			} `xml:"Properties"`
		} `xml:"Blob"`
	} `xml:"Blobs"`
}

func parseAzureFakeMarker(marker string) (int, bool) {
	if !strings.HasPrefix(marker, "blob:") {
		return 0, false
	}
	n, err := strconv.Atoi(strings.TrimPrefix(marker, "blob:"))
	if err != nil {
		return 0, false
	}
	return n, true
}

func (s *fakeAzureBlobServer) handleList(w http.ResponseWriter, r *http.Request) {
	f := s.fake
	q := r.URL.Query()
	if q.Get("restype") != "container" || q.Get("comp") != "list" {
		writeAzureError(w, http.StatusBadRequest, "InvalidQueryParameterValue")
		return
	}
	prefix := q.Get("prefix")
	marker := q.Get("marker")
	f.mu.Lock()
	if marker != "" && f.cursorErrors > 0 {
		f.cursorErrors--
		f.mu.Unlock()
		writeAzureError(w, http.StatusBadRequest, "InvalidQueryParameterValue")
		return
	}
	names := make([]string, 0, len(f.blobs))
	for name := range f.blobs {
		if strings.HasPrefix(name, prefix) {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	pageSize := f.pageSize
	if pageSize <= 0 {
		pageSize = 1000
	}
	if v := q.Get("maxresults"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 && n < pageSize {
			pageSize = n
		}
	}
	offset := 0
	if marker != "" {
		var ok bool
		offset, ok = parseAzureFakeMarker(marker)
		if !ok || offset < 0 || offset > len(names) {
			f.mu.Unlock()
			writeAzureError(w, http.StatusBadRequest, "InvalidQueryParameterValue")
			return
		}
	}
	end := offset + pageSize
	if end > len(names) {
		end = len(names)
	}
	var doc fakeAzureBlobListXML
	if end < len(names) {
		doc.NextMarker = fmt.Sprintf("blob:%d", end)
	}
	for _, name := range names[offset:end] {
		obj := f.blobs[name]
		blobType := obj.blobType
		if bt, ok := f.blobTypes[name]; ok {
			blobType = bt
		}
		var entry struct {
			Name       string `xml:"Name"`
			Properties struct {
				ContentLength int64  `xml:"Content-Length"`
				ETag          string `xml:"Etag"`
				ContentMD5    string `xml:"Content-MD5,omitempty"`
				BlobType      string `xml:"BlobType"`
			} `xml:"Properties"`
		}
		entry.Name = name
		entry.Properties.ContentLength = int64(len(obj.data))
		entry.Properties.ETag = `"` + obj.etag + `"`
		entry.Properties.ContentMD5 = obj.md5
		entry.Properties.BlobType = blobType
		doc.Blobs.Blob = append(doc.Blobs.Blob, entry)
	}
	f.mu.Unlock()
	writeAzureXML(w, http.StatusOK, doc)
}

func (s *fakeAzureBlobServer) handleGet(w http.ResponseWriter, r *http.Request, name string) {
	f := s.fake
	f.mu.Lock()
	obj, ok := f.blobs[name]
	etagOverride := f.getETagOverride
	clOverride := f.getContentLengthOverride
	f.mu.Unlock()
	if !ok {
		writeAzureError(w, http.StatusNotFound, "BlobNotFound")
		return
	}
	if im := strings.TrimSpace(r.Header.Get("If-Match")); im != "" {
		want := normalizeETag(im)
		if want != obj.etag {
			writeAzureError(w, http.StatusPreconditionFailed, "ConditionNotMet")
			return
		}
	}
	etag := obj.etag
	if etagOverride != "" {
		etag = etagOverride
	}
	w.Header().Set("ETag", `"`+etag+`"`)
	if clOverride != "" {
		w.Header().Set("Content-Length", clOverride)
	} else {
		w.Header().Set("Content-Length", strconv.Itoa(len(obj.data)))
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(obj.data)
}

// fakeExpectedAzureSharedKey is an independent implementation of the
// SharedKey string-to-sign used by the in-process false server to verify the
// driver's request signature.
func fakeExpectedAzureSharedKey(r *http.Request, account string, key []byte) string {
	h := r.Header
	var b strings.Builder
	lines := []string{
		r.Method,
		h.Get("Content-Encoding"),
		h.Get("Content-Language"),
		h.Get("Content-Length"),
		h.Get("Content-MD5"),
		h.Get("Content-Type"),
		h.Get("Date"),
		h.Get("If-Modified-Since"),
		h.Get("If-Match"),
		h.Get("If-None-Match"),
		h.Get("If-Unmodified-Since"),
		h.Get("Range"),
	}
	if r.Method == http.MethodGet || r.Method == http.MethodHead || r.Method == http.MethodDelete {
		lines[3] = ""
	}
	for _, line := range lines {
		b.WriteString(line)
		b.WriteByte('\n')
	}
	lower := map[string]string{}
	keys := []string{}
	for k, vals := range h {
		lk := strings.ToLower(k)
		if !strings.HasPrefix(lk, "x-ms-") {
			continue
		}
		if _, ok := lower[lk]; !ok {
			keys = append(keys, lk)
		}
		lower[lk] = strings.TrimSpace(strings.Join(vals, ","))
	}
	sort.Strings(keys)
	for _, k := range keys {
		b.WriteString(k)
		b.WriteByte(':')
		b.WriteString(lower[k])
		b.WriteByte('\n')
	}
	b.WriteString("/" + account + r.URL.EscapedPath())
	q := r.URL.Query()
	qk := make([]string, 0, len(q))
	for k := range q {
		qk = append(qk, strings.ToLower(k))
	}
	sort.Strings(qk)
	seen := map[string]bool{}
	for _, k := range qk {
		if seen[k] {
			continue
		}
		seen[k] = true
		vals := q[k]
		sort.Strings(vals)
		b.WriteString("\n" + k + ":" + strings.Join(vals, ","))
	}
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(b.String()))
	return "SharedKey " + account + ":" + base64.StdEncoding.EncodeToString(mac.Sum(nil))
}
