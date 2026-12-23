package client

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func TestDecodeErrorPreservesConflictIdentityAndCause(t *testing.T) {
	body := []byte(`{"error":"head moved","code":"stale_head","repo":"r","branch":"master","expected":"a","actual":"b","oldestAvailableSeq":7,"oldestAvailableCursor":"cur"}`)
	err := decodeError(http.StatusConflict, body)
	ce, ok := err.(*ConflictError)
	if !ok {
		t.Fatalf("decodeError = %T, want *ConflictError", err)
	}
	if ce.Status != http.StatusConflict || ce.Message != "head moved" || ce.Repo != "r" || ce.Branch != "master" || ce.Expected != "a" || ce.Actual != "b" {
		t.Fatalf("conflict fields = %+v", ce)
	}
	var apiErr *Error
	if !errors.As(err, &apiErr) {
		t.Fatalf("errors.As(*Error) failed for %v", err)
	}
	if apiErr.Code != "stale_head" || apiErr.OldestAvailableSeq != 7 || apiErr.OldestAvailableCursor != "cur" {
		t.Fatalf("unwrapped error = %+v", apiErr)
	}
}

func TestDecodeErrorNonJSONAndEmptyFallback(t *testing.T) {
	err := decodeError(http.StatusNotFound, []byte("  missing page\n"))
	apiErr, ok := err.(*Error)
	if !ok || apiErr.Status != http.StatusNotFound || apiErr.Message != "missing page" {
		t.Fatalf("non-JSON error = %#v", err)
	}
	err = decodeError(http.StatusBadGateway, nil)
	apiErr, ok = err.(*Error)
	if !ok || apiErr.Message != http.StatusText(http.StatusBadGateway) {
		t.Fatalf("empty-body error = %#v", err)
	}
}

func TestBearerTokenReachesEveryRequestShape(t *testing.T) {
	const token = "svc-token"
	var mu sync.Mutex
	seen := map[string]string{}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen[r.URL.Path] = r.Header.Get("Authorization")
		mu.Unlock()
		switch {
		case r.URL.Path == "/api/v1/version":
			_, _ = w.Write([]byte(`{"version":"test"}`))
		case r.URL.Path == "/api/v1/backup":
			gz := gzip.NewWriter(w)
			tw := tar.NewWriter(gz)
			_ = tw.Close()
			_ = gz.Close()
		case r.URL.Path == "/api/v1/logs":
			_, _ = w.Write([]byte(`{"line":"hello"}` + "\n"))
		case strings.Contains(r.URL.Path, "/files/"):
			if r.Method == "GET" {
				_, _ = w.Write([]byte("file-content"))
				return
			}
			_, _ = io.Copy(io.Discard, r.Body)
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer srv.Close()

	c := New(strings.TrimPrefix(srv.URL, "http://"), WithBearerToken(token))
	if _, err := c.Version(); err != nil {
		t.Fatalf("Version: %v", err)
	}
	if err := c.PutFile("cmt", "a.txt", []byte("x")); err != nil {
		t.Fatalf("PutFile: %v", err)
	}
	if _, err := c.GetFile("cmt", "a.txt"); err != nil {
		t.Fatalf("GetFile: %v", err)
	}
	if err := c.PutFileStream("cmt", "stream.txt", strings.NewReader("x")); err != nil {
		t.Fatalf("PutFileStream: %v", err)
	}
	var buf bytes.Buffer
	if err := c.Backup(&buf); err != nil {
		t.Fatalf("Backup: %v", err)
	}
	var fetch bytes.Buffer
	if _, err := c.FetchFileTo(&fetch, "cmt", "a.txt", false, 0); err != nil {
		t.Fatalf("FetchFileTo: %v", err)
	}
	rc, err := c.FollowLogs(LogParams{})
	if err != nil {
		t.Fatalf("FollowLogs: %v", err)
	}
	_, _ = io.Copy(io.Discard, rc)
	_ = rc.Close()

	mu.Lock()
	defer mu.Unlock()
	if len(seen) == 0 {
		t.Fatal("server saw no requests")
	}
	for p, got := range seen {
		if got != "Bearer "+token {
			t.Fatalf("%s: Authorization = %q, want Bearer %s", p, got, token)
		}
	}
}

func TestBasicAuthTakesPrecedenceOverBearerToken(t *testing.T) {
	var gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		_, _ = w.Write([]byte(`{"version":"test"}`))
	}))
	defer srv.Close()

	c := New(strings.TrimPrefix(srv.URL, "http://"), WithBearerToken("ignored"), WithBasicAuth("alice", "s3cret"))
	if _, err := c.Version(); err != nil {
		t.Fatalf("Version: %v", err)
	}
	if !strings.HasPrefix(gotAuth, "Basic ") {
		t.Fatalf("Authorization = %q, want Basic", gotAuth)
	}
}
