package connectors

import (
	"crypto/md5"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
)

type fakeGCSObject struct {
	data       []byte
	generation int64
	etag       string
	md5        string
}

type fakeGCS struct {
	mu           sync.Mutex
	bucket       string
	objects      map[string]fakeGCSObject
	nextGen      int64
	pageSize     int
	token        string
	tokenForms   []url.Values
	tokenStatus  int
	tokenError   string
	failAuth     bool
	cursorErrors int
	redirectTo   string
	failStatuses []int

	getETagOverride          string
	getGenerationOverride    string
	getContentLengthOverride string
}

func newFakeGCS(bucket string) *fakeGCS {
	return &fakeGCS{
		bucket:   bucket,
		objects:  map[string]fakeGCSObject{},
		nextGen:  1,
		pageSize: 1000,
		token:    "fake-gcs-token",
	}
}

func (f *fakeGCS) set(name string, data []byte) fakeGCSObject {
	f.mu.Lock()
	defer f.mu.Unlock()
	gen := f.nextGen
	f.nextGen++
	sum := md5.Sum(data)
	obj := fakeGCSObject{
		data:       append([]byte(nil), data...),
		generation: gen,
		etag:       fmt.Sprintf(`"etag-%d"`, gen),
		md5:        base64.StdEncoding.EncodeToString(sum[:]),
	}
	f.objects[name] = obj
	return obj
}

func (f *fakeGCS) remove(name string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.objects, name)
}

type fakeGCSServer struct {
	*httptest.Server
	fake *fakeGCS
}

func newFakeGCSServer(f *fakeGCS) *fakeGCSServer {
	s := &fakeGCSServer{fake: f}
	s.Server = httptest.NewServer(http.HandlerFunc(s.handle))
	return s
}

func writeGCSError(w http.ResponseWriter, status int, reason, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	doc := map[string]any{
		"error": map[string]any{
			"code":    status,
			"message": message,
			"status":  reason,
			"errors":  []map[string]any{{"reason": reason, "message": message}},
		},
	}
	_ = json.NewEncoder(w).Encode(doc)
}

func (s *fakeGCSServer) handle(w http.ResponseWriter, r *http.Request) {
	f := s.fake
	if r.URL.Path == "/token" {
		s.handleToken(w, r)
		return
	}
	f.mu.Lock()
	redirectTo := f.redirectTo
	failAuth := f.failAuth
	failStatus := 0
	if len(f.failStatuses) > 0 {
		failStatus = f.failStatuses[0]
		f.failStatuses = f.failStatuses[1:]
	}
	f.mu.Unlock()
	if redirectTo != "" {
		http.Redirect(w, r, redirectTo, http.StatusFound)
		return
	}
	if failAuth || r.Header.Get("Authorization") != "Bearer "+f.token {
		writeGCSError(w, http.StatusUnauthorized, "authError", "invalid bearer token")
		return
	}
	if failStatus != 0 {
		reason := "backendError"
		if failStatus == http.StatusTooManyRequests || failStatus == http.StatusForbidden {
			reason = "rateLimitExceeded"
		}
		writeGCSError(w, failStatus, reason, "transient test failure")
		return
	}

	escaped := r.URL.EscapedPath()
	listPath := "/storage/v1/b/" + f.bucket + "/o"
	objectPrefix := listPath + "/"
	if escaped == listPath {
		s.handleList(w, r)
		return
	}
	if strings.HasPrefix(escaped, objectPrefix) {
		rawName := strings.TrimPrefix(escaped, objectPrefix)
		name, err := url.PathUnescape(rawName)
		if err != nil {
			writeGCSError(w, http.StatusBadRequest, "invalid", "invalid object name encoding")
			return
		}
		s.handleGet(w, r, name)
		return
	}
	writeGCSError(w, http.StatusNotFound, "notFound", "not found")
}

func (s *fakeGCSServer) handleToken(w http.ResponseWriter, r *http.Request) {
	f := s.fake
	if r.Method != http.MethodPost {
		http.Error(w, "method", http.StatusMethodNotAllowed)
		return
	}
	_ = r.ParseForm()
	f.mu.Lock()
	f.tokenForms = append(f.tokenForms, r.PostForm)
	status := f.tokenStatus
	errCode := f.tokenError
	f.mu.Unlock()
	if status != 0 {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(map[string]any{"error": errCode})
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"access_token": f.token,
		"token_type":   "Bearer",
		"expires_in":   3600,
	})
}

func (s *fakeGCSServer) handleList(w http.ResponseWriter, r *http.Request) {
	f := s.fake
	q := r.URL.Query()
	prefix := q.Get("prefix")
	token := q.Get("pageToken")
	f.mu.Lock()
	if token != "" && f.cursorErrors > 0 {
		f.cursorErrors--
		f.mu.Unlock()
		writeGCSError(w, http.StatusBadRequest, "invalid", "page token expired")
		return
	}
	names := make([]string, 0, len(f.objects))
	for name := range f.objects {
		if strings.HasPrefix(name, prefix) {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	pageSize := f.pageSize
	if pageSize <= 0 {
		pageSize = 1000
	}
	if v := q.Get("maxResults"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 && n < pageSize {
			pageSize = n
		}
	}
	offset := 0
	if token != "" {
		var ok bool
		offset, ok = parseFakeOffset(token)
		if !ok || offset < 0 || offset > len(names) {
			f.mu.Unlock()
			writeGCSError(w, http.StatusBadRequest, "invalid", "invalid page token")
			return
		}
	}
	end := offset + pageSize
	if end > len(names) {
		end = len(names)
	}
	items := make([]map[string]any, 0, end-offset)
	for _, name := range names[offset:end] {
		obj := f.objects[name]
		items = append(items, map[string]any{
			"name":       name,
			"generation": strconv.FormatInt(obj.generation, 10),
			"size":       strconv.Itoa(len(obj.data)),
			"etag":       obj.etag,
			"md5Hash":    obj.md5,
		})
	}
	f.mu.Unlock()
	next := ""
	if end < len(names) {
		next = fmt.Sprintf("offset:%d", end)
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"items":         items,
		"nextPageToken": next,
	})
}

func parseFakeOffset(token string) (int, bool) {
	if !strings.HasPrefix(token, "offset:") {
		return 0, false
	}
	n, err := strconv.Atoi(strings.TrimPrefix(token, "offset:"))
	if err != nil {
		return 0, false
	}
	return n, true
}

func (s *fakeGCSServer) handleGet(w http.ResponseWriter, r *http.Request, name string) {
	f := s.fake
	genQ := r.URL.Query().Get("generation")
	f.mu.Lock()
	obj, ok := f.objects[name]
	etagOverride := f.getETagOverride
	genOverride := f.getGenerationOverride
	clOverride := f.getContentLengthOverride
	f.mu.Unlock()
	if !ok {
		writeGCSError(w, http.StatusNotFound, "notFound", "object not found")
		return
	}
	if genQ != "" && genQ != strconv.FormatInt(obj.generation, 10) {
		writeGCSError(w, http.StatusNotFound, "notFound", "generation not found")
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	etag := obj.etag
	if etagOverride != "" {
		etag = etagOverride
	}
	w.Header().Set("ETag", etag)
	if genOverride != "" {
		w.Header().Set("x-goog-generation", genOverride)
	} else {
		w.Header().Set("x-goog-generation", strconv.FormatInt(obj.generation, 10))
	}
	if clOverride != "" {
		w.Header().Set("Content-Length", clOverride)
	} else {
		w.Header().Set("Content-Length", strconv.Itoa(len(obj.data)))
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(obj.data)
}

var (
	testGCSKeyOnce sync.Once
	testGCSKey     *rsa.PrivateKey
	testGCSKeyErr  error
)

func fakeGCSServiceAccountJSON(t *testing.T) string {
	t.Helper()
	testGCSKeyOnce.Do(func() {
		testGCSKey, testGCSKeyErr = rsa.GenerateKey(rand.Reader, 2048)
	})
	if testGCSKeyErr != nil {
		t.Fatalf("generate test key: %v", testGCSKeyErr)
	}
	block := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(testGCSKey)})
	doc := map[string]string{
		"type":         "service_account",
		"client_email": "connector-test@example.invalid",
		"private_key":  string(block),
	}
	b, err := json.Marshal(doc)
	if err != nil {
		t.Fatalf("marshal service account: %v", err)
	}
	return string(b)
}

func fakeGCSSecretLookup(t *testing.T, secretName, serviceAccountJSON string) SecretLookup {
	t.Helper()
	return secretLookupFromMap(map[string]map[string]string{
		secretName: {"serviceAccount": serviceAccountJSON},
	})
}
