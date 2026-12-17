package cli

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// cliStreamServer is a minimal control-plane stub that implements the
// streaming file PUT and resumable upload-session protocol used by `put`.
type cliStreamServer struct {
	mu       sync.Mutex
	commits  map[string]*cliStreamCommit
	uploads  map[string]*cliStreamUpload
	next     int
	chunks   []int64
	putSHA   []string
	putSizes []string
	finished bool
}

type cliStreamCommit struct {
	id       string
	branch   string
	files    map[string][]byte
	finished bool
}

type cliStreamUpload struct {
	id       string
	commit   string
	path     string
	data     []byte
	size     *int64
	sha256   string
	complete bool
}

func newCLIStreamServer() *cliStreamServer {
	return &cliStreamServer{commits: map[string]*cliStreamCommit{}, uploads: map[string]*cliStreamUpload{}}
}

func (s *cliStreamServer) err(w http.ResponseWriter, code int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": msg})
}

func (s *cliStreamServer) ok(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]string{"ok": "true"})
}

func (s *cliStreamServer) view(u *cliStreamUpload) map[string]any {
	m := map[string]any{
		"id": u.id, "commit": u.commit, "path": u.path,
		"received": len(u.data), "complete": u.complete,
	}
	if u.size != nil {
		m["size"] = *u.size
	}
	if u.sha256 != "" {
		m["sha256"] = u.sha256
	}
	return m
}

func shaHex(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

func (s *cliStreamServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p := r.URL.Path
	switch {
	case r.Method == "GET" && p == "/api/v1/repos/in":
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"name": "in", "branches": []string{}})
	case r.Method == "POST" && p == "/api/v1/repos/in/commits":
		var body map[string]string
		_ = json.NewDecoder(r.Body).Decode(&body)
		s.next++
		id := fmt.Sprintf("%016x", s.next)
		cm := &cliStreamCommit{id: id, branch: body["branch"], files: map[string][]byte{}}
		s.commits[id] = cm
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"id": id, "repo": "in", "branch": body["branch"], "started": true})
	case r.Method == "PUT" && strings.HasPrefix(p, "/api/v1/commits/") && strings.Contains(p, "/files/"):
		rest := strings.TrimPrefix(p, "/api/v1/commits/")
		segs := strings.SplitN(rest, "/files/", 2)
		cm, ok := s.commits[segs[0]]
		if !ok {
			s.err(w, http.StatusNotFound, "commit not found")
			return
		}
		data, err := io.ReadAll(r.Body)
		if err != nil {
			s.err(w, http.StatusBadRequest, "read body: "+err.Error())
			return
		}
		sha := shaHex(data)
		if exp := r.Header.Get("X-Content-SHA256"); exp != "" && exp != sha {
			s.err(w, http.StatusBadRequest, fmt.Sprintf("sha256 mismatch: got %s, want %s", sha, exp))
			return
		}
		s.putSHA = append(s.putSHA, r.Header.Get("X-Content-SHA256"))
		s.putSizes = append(s.putSizes, r.Header.Get("X-Content-Size"))
		path := segs[1]
		cm.files[path] = data
		w.Header().Set("X-Content-SHA256", sha)
		w.Header().Set("X-Content-Size", fmt.Sprint(len(data)))
		s.ok(w)
	case r.Method == "POST" && strings.HasPrefix(p, "/api/v1/commits/") && strings.HasSuffix(p, "/finish"):
		id := strings.TrimSuffix(strings.TrimPrefix(p, "/api/v1/commits/"), "/finish")
		cm, ok := s.commits[id]
		if !ok {
			s.err(w, http.StatusNotFound, "commit not found")
			return
		}
		cm.finished = true
		s.finished = true
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"id": id, "repo": "in", "branch": cm.branch, "started": true, "finished": true})
	case r.Method == "DELETE" && strings.HasPrefix(p, "/api/v1/commits/"):
		id := strings.TrimPrefix(p, "/api/v1/commits/")
		delete(s.commits, id)
		s.ok(w)
	case r.Method == "POST" && p == "/api/v1/uploads":
		var req struct {
			ID     string `json:"id"`
			Commit string `json:"commit"`
			Path   string `json:"path"`
			Size   *int64 `json:"size"`
			SHA256 string `json:"sha256"`
			Append bool   `json:"append"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			s.err(w, http.StatusBadRequest, "invalid request body")
			return
		}
		if req.ID == "" {
			req.ID = fmt.Sprintf("up-%d", len(s.uploads)+1)
		}
		if existing, ok := s.uploads[req.ID]; ok {
			if existing.commit != req.Commit || existing.path != req.Path {
				s.err(w, http.StatusConflict, "upload already exists with different parameters")
				return
			}
			w.Header().Set("Upload-Offset", fmt.Sprint(len(existing.data)))
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(s.view(existing))
			return
		}
		u := &cliStreamUpload{id: req.ID, commit: req.Commit, path: req.Path, size: req.Size, sha256: req.SHA256}
		s.uploads[u.id] = u
		w.Header().Set("Upload-Offset", "0")
		w.Header().Set("Location", "/api/v1/uploads/"+u.id)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(s.view(u))
	case r.Method == "GET" && strings.HasPrefix(p, "/api/v1/uploads/"):
		id := strings.TrimPrefix(p, "/api/v1/uploads/")
		u, ok := s.uploads[id]
		if !ok {
			s.err(w, http.StatusNotFound, "upload not found")
			return
		}
		w.Header().Set("Upload-Offset", fmt.Sprint(len(u.data)))
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(s.view(u))
	case r.Method == "PATCH" && strings.HasPrefix(p, "/api/v1/uploads/"):
		id := strings.TrimPrefix(p, "/api/v1/uploads/")
		u, ok := s.uploads[id]
		if !ok {
			s.err(w, http.StatusNotFound, "upload not found")
			return
		}
		var off int64
		_, _ = fmt.Sscanf(r.Header.Get("Upload-Offset"), "%d", &off)
		if off != int64(len(u.data)) {
			w.Header().Set("Upload-Offset", fmt.Sprint(len(u.data)))
			s.err(w, http.StatusConflict, "upload offset mismatch")
			return
		}
		data, err := io.ReadAll(r.Body)
		if err != nil {
			s.err(w, http.StatusBadRequest, "read body: "+err.Error())
			return
		}
		s.chunks = append(s.chunks, off)
		u.data = append(u.data, data...)
		w.Header().Set("Upload-Offset", fmt.Sprint(len(u.data)))
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(s.view(u))
	case r.Method == "POST" && strings.HasPrefix(p, "/api/v1/uploads/") && strings.HasSuffix(p, "/complete"):
		id := strings.TrimSuffix(strings.TrimPrefix(p, "/api/v1/uploads/"), "/complete")
		u, ok := s.uploads[id]
		if !ok {
			s.err(w, http.StatusNotFound, "upload not found")
			return
		}
		sha := shaHex(u.data)
		if u.sha256 != "" && u.sha256 != sha {
			s.err(w, http.StatusBadRequest, "sha256 mismatch")
			return
		}
		if u.size != nil && int64(len(u.data)) != *u.size {
			s.err(w, http.StatusBadRequest, "body size mismatch")
			return
		}
		cm, ok := s.commits[u.commit]
		if !ok {
			s.err(w, http.StatusNotFound, "commit not found")
			return
		}
		cm.files[u.path] = append([]byte(nil), u.data...)
		u.complete = true
		w.Header().Set("X-Content-SHA256", sha)
		w.Header().Set("X-Content-Size", fmt.Sprint(len(u.data)))
		s.ok(w)
	case r.Method == "DELETE" && strings.HasPrefix(p, "/api/v1/uploads/"):
		id := strings.TrimPrefix(p, "/api/v1/uploads/")
		if _, ok := s.uploads[id]; !ok {
			s.err(w, http.StatusNotFound, "upload not found")
			return
		}
		delete(s.uploads, id)
		s.ok(w)
	default:
		s.err(w, http.StatusNotFound, "no such route: "+r.Method+" "+p)
	}
}

func runCLIStream(t *testing.T, srv *httptest.Server, args ...string) (string, string, int) {
	t.Helper()
	full := append([]string{"-addr", strings.TrimPrefix(srv.URL, "http://")}, args...)
	cmd := exec.Command(binPath, full...)
	var outB, errB bytes.Buffer
	cmd.Stdout = &outB
	cmd.Stderr = &errB
	err := cmd.Run()
	code := 0
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		} else {
			t.Fatalf("running %s: %v", binPath, err)
		}
	}
	return outB.String(), errB.String(), code
}

func TestCLIPutStreamsDigestAndProgress(t *testing.T) {
	state := newCLIStreamServer()
	srv := httptest.NewServer(state)
	defer srv.Close()
	dir := t.TempDir()
	content := strings.Repeat("cli-streaming-", 128)
	src := filepath.Join(dir, "a.bin")
	if err := os.WriteFile(src, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	wantSHA := shaHex([]byte(content))

	out, errOut, code := runCLIStream(t, srv, "put", "--sha256", wantSHA, src, "in@master:a.bin")
	if code != 0 {
		t.Fatalf("put exit %d stderr=%q stdout=%q", code, errOut, out)
	}
	if !strings.Contains(out, "wrote in@master:a.bin") {
		t.Fatalf("stdout = %q", out)
	}
	state.mu.Lock()
	defer state.mu.Unlock()
	if len(state.commits) != 1 {
		t.Fatalf("commits = %d", len(state.commits))
	}
	for _, cm := range state.commits {
		if got := string(cm.files["a.bin"]); got != content {
			t.Fatalf("stored content mismatch (%d bytes)", len(got))
		}
	}
	if len(state.putSHA) != 1 || state.putSHA[0] != wantSHA {
		t.Fatalf("sent digest header = %v", state.putSHA)
	}
	if len(state.putSizes) != 1 || state.putSizes[0] != fmt.Sprint(len(content)) {
		t.Fatalf("sent size header = %v", state.putSizes)
	}
}

func TestCLIPutRejectsDigestMismatchAndCleansCommit(t *testing.T) {
	state := newCLIStreamServer()
	srv := httptest.NewServer(state)
	defer srv.Close()
	dir := t.TempDir()
	src := filepath.Join(dir, "a.bin")
	if err := os.WriteFile(src, []byte("content"), 0o644); err != nil {
		t.Fatal(err)
	}
	out, errOut, code := runCLIStream(t, srv, "put", "--sha256", strings.Repeat("0", 64), src, "in@master:a.bin")
	if code == 0 {
		t.Fatalf("put with wrong digest succeeded: stdout=%q", out)
	}
	if !strings.Contains(errOut, "sha256 mismatch") {
		t.Fatalf("stderr = %q", errOut)
	}
	state.mu.Lock()
	defer state.mu.Unlock()
	if state.finished {
		t.Fatal("failed upload finished a commit")
	}
	if len(state.commits) != 0 {
		t.Fatalf("failed upload left commits: %v", state.commits)
	}
}

func TestCLIPutResumableChunked(t *testing.T) {
	state := newCLIStreamServer()
	srv := httptest.NewServer(state)
	defer srv.Close()
	dir := t.TempDir()
	content := []byte("0123456789")
	src := filepath.Join(dir, "r.bin")
	if err := os.WriteFile(src, content, 0o644); err != nil {
		t.Fatal(err)
	}
	out, errOut, code := runCLIStream(t, srv, "put", "--resumable", "--chunk-size", "4", src, "in@master:r.bin")
	if code != 0 {
		t.Fatalf("resumable put exit %d stderr=%q stdout=%q", code, errOut, out)
	}
	if !strings.Contains(out, "wrote in@master:r.bin") {
		t.Fatalf("stdout = %q", out)
	}
	state.mu.Lock()
	defer state.mu.Unlock()
	if len(state.chunks) != 3 || state.chunks[0] != 0 || state.chunks[1] != 4 || state.chunks[2] != 8 {
		t.Fatalf("chunk offsets = %v", state.chunks)
	}
	if len(state.commits) != 1 {
		t.Fatalf("commits = %d", len(state.commits))
	}
	for _, cm := range state.commits {
		if got := string(cm.files["r.bin"]); got != string(content) {
			t.Fatalf("resumable content = %q", got)
		}
	}
}
