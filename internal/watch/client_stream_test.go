package watch

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	"sandman/client"
)

func TestClientRemotePutFileStreamSendsIdentityAndVerifiesResponse(t *testing.T) {
	payload := []byte("watched file stream")
	sum := sha256.Sum256(payload)
	sha := hex.EncodeToString(sum[:])

	var mu sync.Mutex
	var gotPath, gotQuery, gotSHA, gotSize string
	var gotBody []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		gotPath = r.URL.Path
		gotQuery = r.URL.RawQuery
		gotSHA = r.Header.Get("X-Content-SHA256")
		gotSize = r.Header.Get("X-Content-Size")
		gotBody = append([]byte(nil), body...)
		mu.Unlock()
		switch {
		case strings.HasSuffix(r.URL.Path, "/badsha.bin"):
			w.Header().Set("X-Content-SHA256", strings.Repeat("0", 64))
			w.Header().Set("X-Content-Size", strconv.Itoa(len(payload)))
		case strings.HasSuffix(r.URL.Path, "/badsize.bin"):
			w.Header().Set("X-Content-SHA256", sha)
			w.Header().Set("X-Content-Size", strconv.Itoa(len(payload)+1))
		default:
			w.Header().Set("X-Content-SHA256", sha)
			w.Header().Set("X-Content-Size", strconv.Itoa(len(payload)))
		}
		_, _ = w.Write([]byte(`{"ok":"true"}`))
	}))
	defer srv.Close()
	r := NewClientRemote(client.New(strings.TrimPrefix(srv.URL, "http://")))

	if err := r.PutFileStream("c1", "data.bin", bytes.NewReader(payload), int64(len(payload)), sha); err != nil {
		t.Fatalf("PutFileStream: %v", err)
	}
	mu.Lock()
	if gotPath != "/api/v1/commits/c1/files/data.bin" {
		t.Fatalf("path = %q", gotPath)
	}
	if gotQuery != "" {
		t.Fatalf("query = %q, want plain replace (no append)", gotQuery)
	}
	if gotSHA != sha || gotSize != strconv.Itoa(len(payload)) {
		t.Fatalf("request headers sha=%q size=%q", gotSHA, gotSize)
	}
	if !bytes.Equal(gotBody, payload) {
		t.Fatalf("body = %q, want %q", gotBody, payload)
	}
	mu.Unlock()

	if err := r.PutFileStream("c1", "badsha.bin", bytes.NewReader(payload), int64(len(payload)), sha); err == nil || !strings.Contains(err.Error(), "digest mismatch") {
		t.Fatalf("bad digest response err = %v, want digest mismatch", err)
	}
	if err := r.PutFileStream("c1", "badsize.bin", bytes.NewReader(payload), int64(len(payload)), sha); err == nil || !strings.Contains(err.Error(), "size mismatch") {
		t.Fatalf("bad size response err = %v, want size mismatch", err)
	}
}
