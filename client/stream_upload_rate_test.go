package client

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestStreamUploadRateLimitAndValidation(t *testing.T) {
	payload := strings.Repeat("x", 8192)
	var got []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got = b
		w.Header().Set("X-Content-SHA256", shaOf(b))
		w.Header().Set("X-Content-Size", "8192")
		_, _ = w.Write([]byte(`{"ok":"true"}`))
	}))
	defer srv.Close()
	c := New(strings.TrimPrefix(srv.URL, "http://"))
	start := time.Now()
	_, err := c.StreamUpload("c1", "slow.bin", strings.NewReader(payload), &StreamUploadOptions{
		MaxBytesPerSecond: 65536, // 8 KiB takes ~125ms
	})
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("throttled upload: %v", err)
	}
	if string(got) != payload {
		t.Fatalf("body length = %d, want %d", len(got), len(payload))
	}
	if elapsed < 60*time.Millisecond {
		t.Fatalf("throttled upload took %s, expected at least ~125ms at 64 KiB/s", elapsed)
	}
	if _, err := c.StreamUpload("c1", "bad.bin", strings.NewReader("x"), &StreamUploadOptions{MaxBytesPerSecond: -1}); err == nil {
		t.Fatal("negative MaxBytesPerSecond was accepted")
	}
	if _, err := (&Client{}).PutFileResumable("c", "p", strings.NewReader(""), &StreamUploadOptions{MaxBytesPerSecond: -1}); err == nil {
		t.Fatal("negative MaxBytesPerSecond was accepted by PutFileResumable")
	}
}
