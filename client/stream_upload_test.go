package client

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
)

func shaOf(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

func TestStreamUploadHeadersProgressAndErrors(t *testing.T) {
	var mu sync.Mutex
	seen := map[string]string{}
	var gotBody []byte
	var chunked bool
	payload := []byte("hello stream")
	sha := shaOf(payload)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		gotBody = b
		seen["path"] = r.URL.Path
		seen["query"] = r.URL.RawQuery
		seen["sha"] = r.Header.Get("X-Content-SHA256")
		seen["size"] = r.Header.Get("X-Content-Size")
		seen["cl"] = fmt.Sprint(r.ContentLength)
		chunked = len(r.TransferEncoding) > 0 && r.TransferEncoding[0] == "chunked"
		mu.Unlock()
		if r.Header.Get("X-Content-SHA256") == strings.Repeat("0", 64) {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":"sha256 mismatch"}`))
			return
		}
		w.Header().Set("X-Content-SHA256", shaOf(b))
		w.Header().Set("X-Content-Size", strconv.Itoa(len(b)))
		_, _ = w.Write([]byte(`{"ok":"true"}`))
	}))
	defer srv.Close()
	c := New(strings.TrimPrefix(srv.URL, "http://"))

	var progress [][2]int64
	res, err := c.StreamUpload("c1", "a.txt", strings.NewReader(string(payload)), &StreamUploadOptions{
		Append: true,
		Size:   new(int64(len(payload))),
		SHA256: sha,
		Progress: func(sent, total int64) {
			progress = append(progress, [2]int64{sent, total})
		},
	})
	if err != nil {
		t.Fatalf("StreamUpload: %v", err)
	}
	if res.SHA256 != sha || res.Size != int64(len(payload)) {
		t.Fatalf("result = %+v", res)
	}
	mu.Lock()
	if seen["query"] != "append=1" || seen["sha"] != sha || seen["size"] != fmt.Sprint(len(payload)) {
		t.Fatalf("server headers = %v", seen)
	}
	if !strings.HasPrefix(seen["path"], "/api/v1/commits/c1/files/") {
		t.Fatalf("path = %q", seen["path"])
	}
	if string(gotBody) != string(payload) {
		t.Fatalf("body = %q", gotBody)
	}
	mu.Unlock()
	if len(progress) < 2 || progress[0][0] != 0 || progress[len(progress)-1][0] != int64(len(payload)) ||
		progress[len(progress)-1][1] != int64(len(payload)) {
		t.Fatalf("progress = %v", progress)
	}

	// unknown size streams chunked and reports progress against -1
	progress = nil
	res, err = c.StreamUpload("c1", "b.txt", strings.NewReader("unknown"), &StreamUploadOptions{
		Progress: func(sent, total int64) { progress = append(progress, [2]int64{sent, total}) },
	})
	if err != nil {
		t.Fatalf("chunked StreamUpload: %v", err)
	}
	if res.Size != 7 || len(progress) == 0 || progress[len(progress)-1][1] != -1 {
		t.Fatalf("chunked result=%+v progress=%v", res, progress)
	}
	mu.Lock()
	if !chunked {
		t.Fatalf("expected chunked transfer, ContentLength=%s", seen["cl"])
	}
	mu.Unlock()

	// server error decodes to *Error
	_, err = c.StreamUpload("c1", "bad.txt", strings.NewReader("x"), &StreamUploadOptions{
		SHA256: strings.Repeat("0", 64),
	})
	var apiErr *Error
	if err == nil || !errors.As(err, &apiErr) || apiErr.Status != http.StatusBadRequest || apiErr.Message != "sha256 mismatch" {
		t.Fatalf("error = %v", err)
	}
}

type fakeUploadSession struct {
	ID       string `json:"id"`
	Commit   string `json:"commit"`
	Path     string `json:"path"`
	Received int64  `json:"received"`
	Size     *int64 `json:"size,omitempty"`
	SHA256   string `json:"sha256,omitempty"`
	Append   bool   `json:"append,omitempty"`
	Complete bool   `json:"complete"`
	Data     []byte `json:"-"`
}

type fakeUploadServer struct {
	mu           sync.Mutex
	sessions     map[string]*fakeUploadSession
	chunkSizes   []int
	chunkOffsets []int64
	failOnceAt   int64
	failedOnce   bool
	aborts       int
}

func newFakeUploadServer() *fakeUploadServer {
	return &fakeUploadServer{sessions: map[string]*fakeUploadSession{}}
}

func (s *fakeUploadServer) view(ss *fakeUploadSession) map[string]any {
	m := map[string]any{
		"id": ss.ID, "commit": ss.Commit, "path": ss.Path,
		"received": ss.Received, "complete": ss.Complete, "append": ss.Append,
	}
	if ss.Size != nil {
		m["size"] = *ss.Size
	}
	if ss.SHA256 != "" {
		m["sha256"] = ss.SHA256
	}
	return m
}

func (s *fakeUploadServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	writeErr := func(code int, msg string) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": msg})
	}
	writeJSON := func(v any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(v)
	}
	switch {
	case r.Method == "POST" && r.URL.Path == "/api/v1/uploads":
		var req struct {
			ID     string `json:"id"`
			Commit string `json:"commit"`
			Path   string `json:"path"`
			Size   *int64 `json:"size"`
			SHA256 string `json:"sha256"`
			Append bool   `json:"append"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeErr(400, "invalid request body")
			return
		}
		if req.ID == "" {
			req.ID = fmt.Sprintf("gen-%d", len(s.sessions)+1)
		}
		if existing, ok := s.sessions[req.ID]; ok {
			if existing.Commit != req.Commit || existing.Path != req.Path || existing.Append != req.Append {
				writeErr(409, "upload already exists with different parameters")
				return
			}
			writeJSON(s.view(existing))
			return
		}
		ss := &fakeUploadSession{ID: req.ID, Commit: req.Commit, Path: req.Path, Size: req.Size, SHA256: req.SHA256, Append: req.Append}
		s.sessions[req.ID] = ss
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Location", "/api/v1/uploads/"+ss.ID)
		w.Header().Set("Upload-Offset", "0")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(s.view(ss))
	case r.Method == "GET" && strings.HasPrefix(r.URL.Path, "/api/v1/uploads/") && !strings.HasSuffix(r.URL.Path, "/complete"):
		id := strings.TrimPrefix(r.URL.Path, "/api/v1/uploads/")
		ss, ok := s.sessions[id]
		if !ok {
			writeErr(404, fmt.Sprintf("upload %q not found", id))
			return
		}
		w.Header().Set("Upload-Offset", strconv.FormatInt(ss.Received, 10))
		writeJSON(s.view(ss))
	case r.Method == "PATCH" && strings.HasPrefix(r.URL.Path, "/api/v1/uploads/"):
		id := strings.TrimPrefix(r.URL.Path, "/api/v1/uploads/")
		ss, ok := s.sessions[id]
		if !ok {
			writeErr(404, fmt.Sprintf("upload %q not found", id))
			return
		}
		offset, _ := strconv.ParseInt(r.Header.Get("Upload-Offset"), 10, 64)
		if offset != ss.Received {
			w.Header().Set("Upload-Offset", strconv.FormatInt(ss.Received, 10))
			writeErr(409, fmt.Sprintf("upload offset mismatch: got %d, want %d", offset, ss.Received))
			return
		}
		data, err := io.ReadAll(r.Body)
		if err != nil {
			writeErr(400, "read body: "+err.Error())
			return
		}
		ss.Data = append(ss.Data, data...)
		ss.Received += int64(len(data))
		s.chunkSizes = append(s.chunkSizes, len(data))
		s.chunkOffsets = append(s.chunkOffsets, offset)
		if s.failOnceAt == offset && !s.failedOnce {
			// Simulate a lost response after the server accepted the chunk:
			// the client must resync from status and resume at the new offset.
			s.failedOnce = true
			writeErr(500, "injected response loss")
			return
		}
		w.Header().Set("Upload-Offset", strconv.FormatInt(ss.Received, 10))
		writeJSON(s.view(ss))
	case r.Method == "POST" && strings.HasPrefix(r.URL.Path, "/api/v1/uploads/") && strings.HasSuffix(r.URL.Path, "/complete"):
		id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/v1/uploads/"), "/complete")
		ss, ok := s.sessions[id]
		if !ok {
			writeErr(404, fmt.Sprintf("upload %q not found", id))
			return
		}
		ss.Complete = true
		sha := shaOf(ss.Data)
		if ss.SHA256 != "" && ss.SHA256 != sha {
			writeErr(400, "sha256 mismatch")
			return
		}
		w.Header().Set("X-Content-SHA256", sha)
		w.Header().Set("X-Content-Size", strconv.Itoa(len(ss.Data)))
		writeJSON(map[string]string{"ok": "true"})
	case r.Method == "DELETE" && strings.HasPrefix(r.URL.Path, "/api/v1/uploads/"):
		id := strings.TrimPrefix(r.URL.Path, "/api/v1/uploads/")
		if _, ok := s.sessions[id]; !ok {
			writeErr(404, fmt.Sprintf("upload %q not found", id))
			return
		}
		delete(s.sessions, id)
		s.aborts++
		writeJSON(map[string]string{"ok": "true"})
	default:
		writeErr(404, "no such route")
	}
}

func TestPutFileResumableResumeAndProgress(t *testing.T) {
	fake := newFakeUploadServer()
	srv := httptest.NewServer(fake)
	defer srv.Close()
	c := New(strings.TrimPrefix(srv.URL, "http://"))
	payload := []byte("0123456789")
	wantSHA := shaOf(payload)

	// Lose one chunk response after the server accepted it; the client must
	// query status and continue from the acknowledged offset.
	fake.failOnceAt = 4
	var progress [][2]int64
	res, err := c.PutFileResumable("c1", "r.bin", strings.NewReader(string(payload)), &StreamUploadOptions{
		ChunkSize: 4,
		Progress:  func(sent, total int64) { progress = append(progress, [2]int64{sent, total}) },
	})
	if err != nil {
		t.Fatalf("PutFileResumable: %v", err)
	}
	if res.SHA256 != wantSHA || res.Size != int64(len(payload)) || res.UploadID == "" {
		t.Fatalf("result = %+v", res)
	}
	fake.mu.Lock()
	var offsets []int64
	offsets = append(offsets, fake.chunkOffsets...)
	var all []byte
	for _, ss := range fake.sessions {
		all = append(all, ss.Data...)
		if !ss.Complete {
			t.Fatalf("session not completed: %+v", ss)
		}
	}
	fake.mu.Unlock()
	if string(all) != string(payload) {
		t.Fatalf("uploaded bytes = %q", all)
	}
	// offsets: 0, 4 (lost response), then resync and continue at 8
	wantOffsets := []int64{0, 4, 8}
	if len(offsets) != len(wantOffsets) {
		t.Fatalf("chunk offsets = %v, want %v", offsets, wantOffsets)
	}
	for i := range wantOffsets {
		if offsets[i] != wantOffsets[i] {
			t.Fatalf("chunk offsets = %v, want %v", offsets, wantOffsets)
		}
	}
	if len(progress) == 0 || progress[len(progress)-1][0] != 10 || progress[len(progress)-1][1] != 10 {
		t.Fatalf("progress = %v", progress)
	}
	last := int64(-1)
	for _, p := range progress {
		if p[0] < last {
			t.Fatalf("progress went backwards: %v", progress)
		}
		last = p[0]
	}
	if len(fake.chunkSizes) != 3 || fake.chunkSizes[0] != 4 || fake.chunkSizes[1] != 4 || fake.chunkSizes[2] != 2 {
		t.Fatalf("chunk sizes = %v", fake.chunkSizes)
	}

	// Resume via an explicit idempotent session id: upload a prefix with the
	// low-level methods, then let PutFileResumable finish it.
	sess, err := c.StartUpload("c1", "resume.bin", UploadSessionOptions{
		ID:     "resume-id",
		Size:   new(int64(len(payload))),
		SHA256: wantSHA,
	})
	if err != nil {
		t.Fatalf("StartUpload: %v", err)
	}
	if sess.ID != "resume-id" || sess.Received != 0 {
		t.Fatalf("session = %+v", sess)
	}
	next, err := c.UploadChunk("resume-id", 0, strings.NewReader(string(payload[:5])), 5)
	if err != nil || next.Received != 5 {
		t.Fatalf("first chunk = %+v (%v)", next, err)
	}
	st, err := c.UploadStatus("resume-id")
	if err != nil || st.Received != 5 {
		t.Fatalf("status = %+v (%v)", st, err)
	}
	res, err = c.PutFileResumable("c1", "resume.bin", strings.NewReader(string(payload)), &StreamUploadOptions{
		UploadID:  "resume-id",
		ChunkSize: 3,
	})
	if err != nil {
		t.Fatalf("resumed PutFileResumable: %v", err)
	}
	if res.UploadID != "resume-id" || res.SHA256 != wantSHA {
		t.Fatalf("resumed result = %+v", res)
	}
	fake.mu.Lock()
	resumed := fake.sessions["resume-id"]
	fake.mu.Unlock()
	if resumed == nil || string(resumed.Data) != string(payload) {
		t.Fatalf("resumed data = %+v", resumed)
	}

	// Abort removes the session and status reports 404.
	if _, err := c.StartUpload("c1", "abort.bin", UploadSessionOptions{ID: "abort-id"}); err != nil {
		t.Fatalf("start abort session: %v", err)
	}
	if _, err := c.UploadChunk("abort-id", 0, strings.NewReader("x"), 1); err != nil {
		t.Fatalf("abort chunk: %v", err)
	}
	if err := c.AbortUpload("abort-id"); err != nil {
		t.Fatalf("AbortUpload: %v", err)
	}
	if _, err := c.UploadStatus("abort-id"); err == nil {
		t.Fatal("UploadStatus after abort succeeded")
	}

	// Digest mismatch on completion aborts a non-KeepPartial session.
	if _, err := c.PutFileResumable("c1", "bad.bin", strings.NewReader("abc"), &StreamUploadOptions{
		SHA256: strings.Repeat("0", 64),
	}); err == nil {
		t.Fatal("PutFileResumable with wrong digest succeeded")
	}
}
