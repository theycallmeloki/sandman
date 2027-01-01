package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"sandman/client"
	"sandman/internal/store"
	"sandman/internal/upload"
)

func uploadTestDaemon(t *testing.T) (*daemon, http.Handler) {
	t.Helper()
	state := t.TempDir()
	st := store.New(state)
	d := &daemon{state: state, store: st}
	mux := http.NewServeMux()
	mux.HandleFunc("PUT /api/v1/commits/{id}/files/{path...}", d.instrument("files.put", hErr(d.putFileH)))
	d.registerUploadRoutes(mux)
	return d, mux
}

func uploadTestCommit(t *testing.T, st *store.Store) client.Commit {
	t.Helper()
	cm, err := st.StartCommit("up", "master", "")
	if err != nil {
		t.Fatalf("start commit: %v", err)
	}
	return cm
}

func stagingFiles(t *testing.T, d *daemon) []string {
	t.Helper()
	var out []string
	err := filepath.WalkDir(d.store.StagingDir(), func(p string, de os.DirEntry, err error) error {
		if err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return err
		}
		if !de.IsDir() {
			rel, _ := filepath.Rel(d.store.StagingDir(), p)
			out = append(out, rel)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk staging: %v", err)
	}
	return out
}

func patternByte(off int64) byte {
	return byte((off*31 + off/4096) % 251)
}

func patternSHA(total int64) string {
	h := sha256.New()
	buf := make([]byte, 64*1024)
	for off := int64(0); off < total; {
		n := int64(len(buf))
		if total-off < n {
			n = total - off
		}
		for i := range int(n) {
			buf[i] = patternByte(off + int64(i))
		}
		_, _ = h.Write(buf[:n])
		off += n
	}
	return hex.EncodeToString(h.Sum(nil))
}

// patternReader produces total deterministic bytes and fails if a caller
// asks it to fill a buffer larger than maxRead: a whole-body io.ReadAll
// would exceed this, a fixed-buffer stream stays well below it.
type patternReader struct {
	total   int64
	off     int64
	maxRead int
	seenMax int
}

func (r *patternReader) Read(p []byte) (int, error) {
	if r.maxRead > 0 && len(p) > r.maxRead {
		return 0, fmt.Errorf("read buffer %d exceeds bounded max %d", len(p), r.maxRead)
	}
	if len(p) > r.seenMax {
		r.seenMax = len(p)
	}
	if r.off >= r.total {
		return 0, io.EOF
	}
	n := len(p)
	if rem := r.total - r.off; int64(n) > rem {
		n = int(rem)
	}
	for i := range n {
		p[i] = patternByte(r.off + int64(i))
	}
	r.off += int64(n)
	return n, nil
}

func TestStreamingUploadDirectCompatibility(t *testing.T) {
	d, h := uploadTestDaemon(t)
	cm := uploadTestCommit(t, d.store)

	do := func(method, target string, body io.Reader, headers map[string]string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, target, body)
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	base := "/api/v1/commits/" + cm.ID + "/files/"

	// empty file remains a real 0-byte file
	rec := do("PUT", base+"empty", nil, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("empty PUT status %d body %s", rec.Code, rec.Body.String())
	}
	emptySHA := hex.EncodeToString(sha256.New().Sum(nil))
	if got := rec.Header().Get("X-Content-SHA256"); got != emptySHA {
		t.Fatalf("empty sha header = %q, want %q", got, emptySHA)
	}
	if got := rec.Header().Get("X-Content-Size"); got != "0" {
		t.Fatalf("empty size header = %q", got)
	}
	if b, err := d.store.GetFile(cm.ID, "empty"); err != nil || len(b) != 0 {
		t.Fatalf("empty stored = %q (%v)", b, err)
	}

	// ordinary Content-Length upload with expected digest verification
	payload := []byte("hello streaming world")
	sum := sha256.Sum256(payload)
	sha := hex.EncodeToString(sum[:])
	rec = do("PUT", base+"a.txt", strings.NewReader(string(payload)), map[string]string{
		"X-Content-SHA256": sha,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT status %d body %s", rec.Code, rec.Body.String())
	}
	var okBody map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &okBody); err != nil || okBody["ok"] != "true" {
		t.Fatalf("PUT body = %s (%v)", rec.Body.String(), err)
	}
	if rec.Header().Get("X-Content-SHA256") != sha || rec.Header().Get("X-Content-Size") != fmt.Sprint(len(payload)) {
		t.Fatalf("response identity headers = %q/%q", rec.Header().Get("X-Content-SHA256"), rec.Header().Get("X-Content-Size"))
	}
	if b, err := d.store.GetFile(cm.ID, "a.txt"); err != nil || string(b) != string(payload) {
		t.Fatalf("stored = %q (%v)", b, err)
	}

	// plain PUT replaces (never appends); ?append=1 is explicit accumulation
	rec = do("PUT", base+"a.txt", strings.NewReader("second"), nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("overwrite PUT status %d body %s", rec.Code, rec.Body.String())
	}
	if b, _ := d.store.GetFile(cm.ID, "a.txt"); string(b) != "second" {
		t.Fatalf("replace content = %q", b)
	}
	rec = do("PUT", base+"a.txt?append=1", strings.NewReader("!"), nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("append PUT status %d body %s", rec.Code, rec.Body.String())
	}
	if b, _ := d.store.GetFile(cm.ID, "a.txt"); string(b) != "second!" {
		t.Fatalf("append content = %q", b)
	}

	// chunked (unknown-length) body with an explicit expected size header
	creq := httptest.NewRequest("PUT", base+"chunked.txt", nil)
	creq.Body = io.NopCloser(strings.NewReader("chunked-body"))
	creq.ContentLength = -1
	creq.Header.Set("X-Content-Size", "12")
	crec := httptest.NewRecorder()
	h.ServeHTTP(crec, creq)
	if crec.Code != http.StatusOK {
		t.Fatalf("chunked PUT = %d %s", crec.Code, crec.Body.String())
	}
	if b, err := d.store.GetFile(cm.ID, "chunked.txt"); err != nil || string(b) != "chunked-body" {
		t.Fatalf("chunked content = %q (%v)", b, err)
	}

	// ?overwrite=1 remains an accepted no-op spelling of replace
	rec = do("PUT", base+"a.txt?overwrite=1", strings.NewReader("replaced"), nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("overwrite=1 PUT status %d body %s", rec.Code, rec.Body.String())
	}
	if b, _ := d.store.GetFile(cm.ID, "a.txt"); string(b) != "replaced" {
		t.Fatalf("overwrite=1 content = %q", b)
	}

	// split uploads keep streaming delimiter semantics (header replicated,
	// changed header rewrites existing records)
	rec = do("PUT", base+"d?split=1&delimiter=%0A&header=1", strings.NewReader("HDR\nr1\nr2"), nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("split status %d body %s", rec.Code, rec.Body.String())
	}
	for i, want := range []string{"HDR\nr1", "HDR\nr2"} {
		if b, err := d.store.GetFile(cm.ID, fmt.Sprintf("d/%d", i)); err != nil || string(b) != want {
			t.Fatalf("d/%d = %q (%v), want %q", i, b, err, want)
		}
	}
	// trailing delimiter produces a trailing empty record, matching strings.Split
	rec = do("PUT", base+"t?split=1&delimiter=%2C", strings.NewReader("a,b,"), nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("split trailing status %d body %s", rec.Code, rec.Body.String())
	}
	if b, _ := d.store.GetFile(cm.ID, "t/2"); string(b) != "" {
		t.Fatalf("trailing record = %q, want empty", b)
	}
	// changed header rewrites each existing record and keeps numbering
	rec = do("PUT", base+"d?split=1&delimiter=%0A&header=1", strings.NewReader("HDR2\nx"), nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("split header change status %d body %s", rec.Code, rec.Body.String())
	}
	if b, _ := d.store.GetFile(cm.ID, "d/0"); string(b) != "HDR2\nr1" {
		t.Fatalf("d/0 after header change = %q", b)
	}
	if b, _ := d.store.GetFile(cm.ID, "d/1"); string(b) != "HDR2\nr2" {
		t.Fatalf("d/1 after header change = %q", b)
	}

	// fetch=URL streams remote content and replaces
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("remote-bytes"))
	}))
	defer remote.Close()
	rec = do("PUT", base+"fetched?fetch="+remote.URL, nil, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("fetch status %d body %s", rec.Code, rec.Body.String())
	}
	if b, _ := d.store.GetFile(cm.ID, "fetched"); string(b) != "remote-bytes" {
		t.Fatalf("fetched content = %q", b)
	}

	// a finished commit stays closed for writes
	if _, err := d.store.FinishCommit(cm.ID, "", false); err != nil {
		t.Fatalf("finish: %v", err)
	}
	rec = do("PUT", base+"late.txt", strings.NewReader("nope"), nil)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "not open") {
		t.Fatalf("closed commit PUT = %d %s", rec.Code, rec.Body.String())
	}
	if files := stagingFiles(t, d); len(files) != 0 {
		t.Fatalf("staging files left after successful/error uploads: %v", files)
	}
}

func TestStreamingUploadBoundedMemory(t *testing.T) {
	d, h := uploadTestDaemon(t)
	cm := uploadTestCommit(t, d.store)
	const total = int64(8 << 20)
	wantSHA := patternSHA(total)

	reader := &patternReader{total: total, maxRead: 96 * 1024}
	req := httptest.NewRequest("PUT", "/api/v1/commits/"+cm.ID+"/files/big.bin", nil)
	req.Body = io.NopCloser(reader)
	req.ContentLength = total
	rec := httptest.NewRecorder()

	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	h.ServeHTTP(rec, req)
	runtime.ReadMemStats(&after)

	if rec.Code != http.StatusOK {
		t.Fatalf("large PUT status %d body %s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("X-Content-SHA256"); got != wantSHA {
		t.Fatalf("large SHA = %q, want %q", got, wantSHA)
	}
	if got := rec.Header().Get("X-Content-Size"); got != fmt.Sprint(total) {
		t.Fatalf("large size = %q, want %d", got, total)
	}
	if reader.seenMax > 96*1024 {
		t.Fatalf("server requested a %d-byte read buffer", reader.seenMax)
	}
	// Buffering 8 MiB (plus growth) would allocate at least 8 MiB. A
	// bounded stream stays far below that; leave generous headroom for
	// JSON encoding and test harness noise.
	if alloc := after.TotalAlloc - before.TotalAlloc; alloc > 4<<20 {
		t.Fatalf("large upload allocated %d bytes, want bounded-memory streaming", alloc)
	}
	b, err := d.store.GetFile(cm.ID, "big.bin")
	if err != nil {
		t.Fatalf("read large file: %v", err)
	}
	sum := sha256.Sum256(b)
	if hex.EncodeToString(sum[:]) != wantSHA || int64(len(b)) != total {
		t.Fatalf("stored large file digest/size mismatch")
	}
	if files := stagingFiles(t, d); len(files) != 0 {
		t.Fatalf("staging files left after large PUT: %v", files)
	}

	// A chunked resumable upload of the same size uses the same bounded
	// copy buffer in the chunk handler.
	initBody := fmt.Sprintf(`{"id":"big-session","commit":%q,"path":"chunked.bin","size":%d,"sha256":%q}`, cm.ID, total, wantSHA)
	ireq := httptest.NewRequest("POST", "/api/v1/uploads", strings.NewReader(initBody))
	irec := httptest.NewRecorder()
	h.ServeHTTP(irec, ireq)
	if irec.Code != http.StatusCreated {
		t.Fatalf("init chunk session = %d %s", irec.Code, irec.Body.String())
	}
	chunkReader := &patternReader{total: total, maxRead: 96 * 1024}
	creq := httptest.NewRequest("PATCH", "/api/v1/uploads/big-session", nil)
	creq.Body = io.NopCloser(chunkReader)
	creq.ContentLength = total
	creq.Header.Set("Upload-Offset", "0")
	crec := httptest.NewRecorder()
	h.ServeHTTP(crec, creq)
	if crec.Code != http.StatusOK {
		t.Fatalf("chunk upload = %d %s", crec.Code, crec.Body.String())
	}
	if chunkReader.seenMax > 96*1024 {
		t.Fatalf("chunk handler requested a %d-byte read buffer", chunkReader.seenMax)
	}
	completeReq := httptest.NewRequest("POST", "/api/v1/uploads/big-session/complete", nil)
	completeRec := httptest.NewRecorder()
	h.ServeHTTP(completeRec, completeReq)
	if completeRec.Code != http.StatusOK {
		t.Fatalf("complete large chunk upload = %d %s", completeRec.Code, completeRec.Body.String())
	}
	if completeRec.Header().Get("X-Content-SHA256") != wantSHA {
		t.Fatalf("completed chunk sha = %q", completeRec.Header().Get("X-Content-SHA256"))
	}
}

type errAfterReader struct {
	data []byte
	off  int
	err  error
}

func (r *errAfterReader) Read(p []byte) (int, error) {
	if r.off < len(r.data) {
		n := copy(p, r.data[r.off:])
		r.off += n
		return n, nil
	}
	return 0, r.err
}

func TestStreamingUploadErrorsAndCleanup(t *testing.T) {
	d, h := uploadTestDaemon(t)
	cm := uploadTestCommit(t, d.store)
	base := "/api/v1/commits/" + cm.ID + "/files/"

	send := func(target string, body io.Reader, contentLength int64, headers map[string]string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest("PUT", target, nil)
		req.Body = io.NopCloser(body)
		req.ContentLength = contentLength
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	// digest mismatch: rejected, nothing committed, no staged file left
	rec := send(base+"bad-digest", strings.NewReader("abc"), 3, map[string]string{
		"X-Content-SHA256": strings.Repeat("0", 64),
	})
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "sha256 mismatch") {
		t.Fatalf("digest mismatch = %d %s", rec.Code, rec.Body.String())
	}
	if _, err := d.store.GetFile(cm.ID, "bad-digest"); err == nil {
		t.Fatal("digest mismatch committed a file")
	}
	if files := stagingFiles(t, d); len(files) != 0 {
		t.Fatalf("staging left after digest mismatch: %v", files)
	}

	// expected-size mismatch and truncation both fail without committing
	rec = send(base+"bad-size", strings.NewReader("12345"), -1, map[string]string{"X-Content-Size": "10"})
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "size mismatch") {
		t.Fatalf("size mismatch = %d %s", rec.Code, rec.Body.String())
	}
	truncated := &errAfterReader{data: []byte("12345"), err: io.ErrUnexpectedEOF}
	rec = send(base+"truncated", truncated, -1, nil)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "read body") {
		t.Fatalf("truncated upload = %d %s", rec.Code, rec.Body.String())
	}
	if _, err := d.store.GetFile(cm.ID, "truncated"); err == nil {
		t.Fatal("truncated upload committed a file")
	}
	if files := stagingFiles(t, d); len(files) != 0 {
		t.Fatalf("staging left after failed uploads: %v", files)
	}

	// oversized Content-Length is rejected before reading the body
	rec = send(base+"oversize", strings.NewReader("x"), uploadMaxBytes()+1, nil)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "body exceeds") {
		t.Fatalf("oversize upload = %d %s", rec.Code, rec.Body.String())
	}

	// invalid expected digest and split errors keep their client-error shape
	rec = send(base+"bad-header", strings.NewReader("x"), 1, map[string]string{"X-Content-SHA256": "not-hex"})
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "invalid expected sha256") {
		t.Fatalf("invalid digest header = %d %s", rec.Code, rec.Body.String())
	}
	rec = send(base+"s?split=1&header=1&delimiter=%0A", strings.NewReader("HDR"), 3, nil)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "needs at least one delimiter") {
		t.Fatalf("split header without delimiter = %d %s", rec.Code, rec.Body.String())
	}
	rec = send(base+"s?split=1", strings.NewReader("x"), 1, nil)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "non-empty delimiter") {
		t.Fatalf("split without delimiter = %d %s", rec.Code, rec.Body.String())
	}
	if files := stagingFiles(t, d); len(files) != 0 {
		t.Fatalf("staging left after split errors: %v", files)
	}

	// SANDMAN_MAX_UPLOAD_BYTES tightens the per-upload bound.
	t.Setenv("SANDMAN_MAX_UPLOAD_BYTES", "4")
	rec = send(base+"tiny-limit", strings.NewReader("12345"), -1, nil)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "exceeds 4 bytes") {
		t.Fatalf("tightened limit = %d %s", rec.Code, rec.Body.String())
	}
	if files := stagingFiles(t, d); len(files) != 0 {
		t.Fatalf("staging left after tightened limit: %v", files)
	}
}

func TestResumableUploadLifecycle(t *testing.T) {
	d, h := uploadTestDaemon(t)
	cm := uploadTestCommit(t, d.store)
	payload := []byte("resumable upload payload with exact digest")
	sum := sha256.Sum256(payload)
	sha := hex.EncodeToString(sum[:])

	jsonReq := func(method, target, body string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, target, strings.NewReader(body))
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	rawReq := func(method, target string, body io.Reader, headers map[string]string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, target, nil)
		if body == nil {
			req.Body = http.NoBody
		} else {
			req.Body = io.NopCloser(body)
			req.ContentLength = -1 // chunked transfer encoding
		}
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	initBody := fmt.Sprintf(`{"id":"res-1","commit":%q,"path":"data.bin","size":%d,"sha256":%q}`, cm.ID, len(payload), sha)
	rec := jsonReq("POST", "/api/v1/uploads", initBody)
	if rec.Code != http.StatusCreated {
		t.Fatalf("init = %d %s", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("Location") != "/api/v1/uploads/res-1" || rec.Header().Get("Upload-Offset") != "0" ||
		rec.Header().Get("Upload-Length") != fmt.Sprint(len(payload)) {
		t.Fatalf("init headers = %v", rec.Header())
	}
	var sess upload.View
	if err := json.Unmarshal(rec.Body.Bytes(), &sess); err != nil || sess.ID != "res-1" || sess.Complete || sess.Received != 0 {
		t.Fatalf("init body = %s (%v)", rec.Body.String(), err)
	}

	// idempotent init returns the same session; conflicting parameters 409
	rec = jsonReq("POST", "/api/v1/uploads", initBody)
	if rec.Code != http.StatusOK {
		t.Fatalf("idempotent init = %d %s", rec.Code, rec.Body.String())
	}
	conflictBody := fmt.Sprintf(`{"id":"res-1","commit":%q,"path":"other.bin","size":%d}`, cm.ID, len(payload))
	rec = jsonReq("POST", "/api/v1/uploads", conflictBody)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "different parameters") {
		t.Fatalf("conflicting init = %d %s", rec.Code, rec.Body.String())
	}

	part1 := payload[:10]
	rec = rawReq("PATCH", "/api/v1/uploads/res-1", strings.NewReader(string(part1)), map[string]string{"Upload-Offset": "0"})
	if rec.Code != http.StatusOK {
		t.Fatalf("chunk 1 = %d %s", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("Upload-Offset") != "10" {
		t.Fatalf("chunk 1 offset = %q", rec.Header().Get("Upload-Offset"))
	}
	// wrong offset is a typed 409 carrying the server's accepted offset
	rec = rawReq("PATCH", "/api/v1/uploads/res-1", strings.NewReader("zz"), map[string]string{"Upload-Offset": "0"})
	if rec.Code != http.StatusConflict || rec.Header().Get("Upload-Offset") != "10" {
		t.Fatalf("offset conflict = %d offset=%q body=%s", rec.Code, rec.Header().Get("Upload-Offset"), rec.Body.String())
	}
	if _, err := d.store.GetFile(cm.ID, "data.bin"); err == nil {
		t.Fatal("partial session committed early")
	}

	// GET/HEAD report the persisted offset
	rec = rawReq("GET", "/api/v1/uploads/res-1", nil, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d %s", rec.Code, rec.Body.String())
	}
	var st upload.View
	if err := json.Unmarshal(rec.Body.Bytes(), &st); err != nil || st.Received != 10 || st.Size == nil || *st.Size != int64(len(payload)) {
		t.Fatalf("status body = %s (%v)", rec.Body.String(), err)
	}
	rec = rawReq("HEAD", "/api/v1/uploads/res-1", nil, nil)
	if rec.Code != http.StatusOK || rec.Header().Get("Upload-Offset") != "10" || rec.Body.Len() != 0 {
		t.Fatalf("HEAD = %d offset=%q body=%q", rec.Code, rec.Header().Get("Upload-Offset"), rec.Body.String())
	}

	// a truncated chunk rolls back to the previously acknowledged offset
	trunc := &errAfterReader{data: []byte("PARTIAL"), err: io.ErrUnexpectedEOF}
	rec = rawReq("PATCH", "/api/v1/uploads/res-1", trunc, map[string]string{"Upload-Offset": "10"})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("truncated chunk = %d %s", rec.Code, rec.Body.String())
	}
	rec = rawReq("GET", "/api/v1/uploads/res-1", nil, nil)
	if err := json.Unmarshal(rec.Body.Bytes(), &st); err != nil || st.Received != 10 {
		t.Fatalf("offset after truncated chunk = %d (%v)", st.Received, err)
	}

	// resume with the remainder and complete
	rec = rawReq("PATCH", "/api/v1/uploads/res-1", strings.NewReader(string(payload[10:])), map[string]string{"Upload-Offset": "10"})
	if rec.Code != http.StatusOK {
		t.Fatalf("chunk 2 = %d %s", rec.Code, rec.Body.String())
	}
	rec = rawReq("POST", "/api/v1/uploads/res-1/complete", nil, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("complete = %d %s", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("X-Content-SHA256") != sha || rec.Header().Get("X-Content-Size") != fmt.Sprint(len(payload)) {
		t.Fatalf("complete headers = %v", rec.Header())
	}
	got, err := d.store.GetFile(cm.ID, "data.bin")
	if err != nil || string(got) != string(payload) {
		t.Fatalf("committed content = %q (%v)", got, err)
	}
	rec2 := rawReq("POST", "/api/v1/uploads/res-1/complete", nil, nil)
	if rec2.Code != http.StatusOK || rec2.Header().Get("X-Content-SHA256") != sha {
		t.Fatalf("idempotent complete = %d %v", rec2.Code, rec2.Header())
	}
	commitRec, err := d.store.LoadCommitByID(cm.ID)
	if err != nil || len(commitRec.Ops) != 1 {
		t.Fatalf("commit ops after idempotent complete = %d (%v)", len(commitRec.Ops), err)
	}
	rec = rawReq("PATCH", "/api/v1/uploads/res-1", strings.NewReader("x"), map[string]string{"Upload-Offset": fmt.Sprint(len(payload))})
	if rec.Code != http.StatusConflict {
		t.Fatalf("chunk after complete = %d %s", rec.Code, rec.Body.String())
	}
	// completed session metadata is retained for idempotent complete until
	// deleted or expired; deleting it removes the small metadata record.
	rec = rawReq("DELETE", "/api/v1/uploads/res-1", nil, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("delete completed session = %d %s", rec.Code, rec.Body.String())
	}

	// abort removes staged files and makes the id unknown
	rec = jsonReq("POST", "/api/v1/uploads", fmt.Sprintf(`{"id":"res-abort","commit":%q,"path":"aborted.bin"}`, cm.ID))
	if rec.Code != http.StatusCreated {
		t.Fatalf("abort session init = %d %s", rec.Code, rec.Body.String())
	}
	rec = rawReq("PATCH", "/api/v1/uploads/res-abort", strings.NewReader("partial"), map[string]string{"Upload-Offset": "0"})
	if rec.Code != http.StatusOK {
		t.Fatalf("abort session chunk = %d %s", rec.Code, rec.Body.String())
	}
	if files := stagingFiles(t, d); len(files) == 0 {
		t.Fatal("expected staged files for active session")
	}
	rec = rawReq("DELETE", "/api/v1/uploads/res-abort", nil, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("abort = %d %s", rec.Code, rec.Body.String())
	}
	rec = rawReq("GET", "/api/v1/uploads/res-abort", nil, nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status after abort = %d %s", rec.Code, rec.Body.String())
	}
	if _, err := d.store.GetFile(cm.ID, "aborted.bin"); err == nil {
		t.Fatal("aborted upload committed content")
	}

	// digest mismatch at complete cleans up and never commits
	rec = jsonReq("POST", "/api/v1/uploads", fmt.Sprintf(`{"id":"res-bad","commit":%q,"path":"bad.bin","size":3,"sha256":%q}`, cm.ID, strings.Repeat("a", 64)))
	if rec.Code != http.StatusCreated {
		t.Fatalf("bad session init = %d %s", rec.Code, rec.Body.String())
	}
	rec = rawReq("PATCH", "/api/v1/uploads/res-bad", strings.NewReader("abc"), map[string]string{"Upload-Offset": "0"})
	if rec.Code != http.StatusOK {
		t.Fatalf("bad session chunk = %d %s", rec.Code, rec.Body.String())
	}
	rec = rawReq("POST", "/api/v1/uploads/res-bad/complete", nil, nil)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "sha256 mismatch") {
		t.Fatalf("bad complete = %d %s", rec.Code, rec.Body.String())
	}
	if _, err := d.store.GetFile(cm.ID, "bad.bin"); err == nil {
		t.Fatal("digest-mismatched session committed")
	}
	rec = rawReq("GET", "/api/v1/uploads/res-bad", nil, nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("mismatched session still present: %d", rec.Code)
	}

	// incomplete declared-size session refuses completion but stays resumable
	rec = jsonReq("POST", "/api/v1/uploads", fmt.Sprintf(`{"id":"res-incomplete","commit":%q,"path":"incomplete.bin","size":10}`, cm.ID))
	if rec.Code != http.StatusCreated {
		t.Fatalf("incomplete session init = %d %s", rec.Code, rec.Body.String())
	}
	rec = rawReq("PATCH", "/api/v1/uploads/res-incomplete", strings.NewReader("1234"), map[string]string{"Upload-Offset": "0"})
	if rec.Code != http.StatusOK {
		t.Fatalf("incomplete chunk = %d", rec.Code)
	}
	rec = rawReq("POST", "/api/v1/uploads/res-incomplete/complete", nil, nil)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "incomplete") {
		t.Fatalf("incomplete complete = %d %s", rec.Code, rec.Body.String())
	}
	rec = rawReq("GET", "/api/v1/uploads/res-incomplete", nil, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("incomplete session disappeared: %d", rec.Code)
	}
	rec = rawReq("DELETE", "/api/v1/uploads/res-incomplete", nil, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("cleanup incomplete session = %d", rec.Code)
	}
	if files := stagingFiles(t, d); len(files) != 0 {
		t.Fatalf("staging files left after all session operations: %v", files)
	}
}

func TestResumableUploadSurvivesDaemonRestart(t *testing.T) {
	state := t.TempDir()
	st1 := store.New(state)
	d1 := &daemon{state: state, store: st1}
	mux1 := http.NewServeMux()
	mux1.HandleFunc("PUT /api/v1/commits/{id}/files/{path...}", d1.instrument("files.put", hErr(d1.putFileH)))
	d1.registerUploadRoutes(mux1)
	cm := uploadTestCommit(t, st1)
	payload := []byte("restart-resume-across-daemon-instances")
	sum := sha256.Sum256(payload)
	sha := hex.EncodeToString(sum[:])

	initBody := fmt.Sprintf(`{"id":"restart-1","commit":%q,"path":"r.bin","size":%d,"sha256":%q}`, cm.ID, len(payload), sha)
	req := httptest.NewRequest("POST", "/api/v1/uploads", strings.NewReader(initBody))
	rec := httptest.NewRecorder()
	mux1.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("init = %d %s", rec.Code, rec.Body.String())
	}
	req = httptest.NewRequest("PATCH", "/api/v1/uploads/restart-1", strings.NewReader(string(payload[:11])))
	req.Header.Set("Upload-Offset", "0")
	rec = httptest.NewRecorder()
	mux1.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("chunk = %d %s", rec.Code, rec.Body.String())
	}

	// A fresh daemon over the same state dir resumes from persisted metadata.
	st2 := store.New(state)
	d2 := &daemon{state: state, store: st2}
	mux2 := http.NewServeMux()
	d2.registerUploadRoutes(mux2)
	req = httptest.NewRequest("GET", "/api/v1/uploads/restart-1", nil)
	rec = httptest.NewRecorder()
	mux2.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Header().Get("Upload-Offset") != "11" {
		t.Fatalf("resumed status = %d offset=%q body=%s", rec.Code, rec.Header().Get("Upload-Offset"), rec.Body.String())
	}
	req = httptest.NewRequest("PATCH", "/api/v1/uploads/restart-1", strings.NewReader(string(payload[11:])))
	req.Header.Set("Upload-Offset", "11")
	rec = httptest.NewRecorder()
	mux2.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("resumed chunk = %d %s", rec.Code, rec.Body.String())
	}
	req = httptest.NewRequest("POST", "/api/v1/uploads/restart-1/complete", nil)
	rec = httptest.NewRecorder()
	mux2.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("resumed complete = %d %s", rec.Code, rec.Body.String())
	}
	if b, err := st2.GetFile(cm.ID, "r.bin"); err != nil || string(b) != string(payload) {
		t.Fatalf("resumed content = %q (%v)", b, err)
	}
}

func TestStreamingUploadConcurrent(t *testing.T) {
	d, h := uploadTestDaemon(t)
	cm := uploadTestCommit(t, d.store)
	const n = 4
	var wg sync.WaitGroup
	errs := make(chan error, n*2)
	start := make(chan struct{})
	for i := range n {
		wg.Add(2)
		go func(i int) {
			defer wg.Done()
			<-start
			body := fmt.Sprintf("direct-%d-%s", i, strings.Repeat("p", 64*1024+i))
			req := httptest.NewRequest("PUT", fmt.Sprintf("/api/v1/commits/%s/files/direct-%d.bin", cm.ID, i), strings.NewReader(body))
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				errs <- fmt.Errorf("direct %d: %d %s", i, rec.Code, rec.Body.String())
				return
			}
			got, err := d.store.GetFile(cm.ID, fmt.Sprintf("direct-%d.bin", i))
			if err != nil || string(got) != body {
				errs <- fmt.Errorf("direct %d content mismatch: %v", i, err)
			}
		}(i)
		go func(i int) {
			defer wg.Done()
			<-start
			body := []byte(fmt.Sprintf("session-%d-%s", i, strings.Repeat("s", 128*1024+i)))
			sum := sha256.Sum256(body)
			id := fmt.Sprintf("concurrent-%d", i)
			initBody := fmt.Sprintf(`{"id":%q,"commit":%q,"path":"session-%d.bin","size":%d,"sha256":%q}`, id, cm.ID, i, len(body), hex.EncodeToString(sum[:]))
			ireq := httptest.NewRequest("POST", "/api/v1/uploads", strings.NewReader(initBody))
			irec := httptest.NewRecorder()
			h.ServeHTTP(irec, ireq)
			if irec.Code != http.StatusCreated {
				errs <- fmt.Errorf("init %d: %d %s", i, irec.Code, irec.Body.String())
				return
			}
			// two chunks
			mid := len(body) / 2
			offset := 0
			for _, chunk := range [][]byte{body[:mid], body[mid:]} {
				req := httptest.NewRequest("PATCH", "/api/v1/uploads/"+id, strings.NewReader(string(chunk)))
				req.Header.Set("Upload-Offset", fmt.Sprint(offset))
				rec := httptest.NewRecorder()
				h.ServeHTTP(rec, req)
				if rec.Code != http.StatusOK {
					errs <- fmt.Errorf("chunk %d at %d: %d %s", i, offset, rec.Code, rec.Body.String())
					return
				}
				offset += len(chunk)
			}
			creq := httptest.NewRequest("POST", "/api/v1/uploads/"+id+"/complete", nil)
			crec := httptest.NewRecorder()
			h.ServeHTTP(crec, creq)
			if crec.Code != http.StatusOK {
				errs <- fmt.Errorf("complete %d: %d %s", i, crec.Code, crec.Body.String())
				return
			}
			got, err := d.store.GetFile(cm.ID, fmt.Sprintf("session-%d.bin", i))
			if err != nil || string(got) != string(body) {
				errs <- fmt.Errorf("session %d content mismatch: %v", i, err)
			}
		}(i)
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
}

func TestUploadRoutesAuthAndErrors(t *testing.T) {
	state := t.TempDir()
	st := store.New(state)
	d := &daemon{state: state, store: st, auth: authConfig{User: "alice", Password: "s3cret"}}
	mux := http.NewServeMux()
	mux.HandleFunc("PUT /api/v1/commits/{id}/files/{path...}", d.instrument("files.put", hErr(d.putFileH)))
	d.registerUploadRoutes(mux)
	h := basicAuth(d.auth, mux)
	cm := uploadTestCommit(t, st)

	req := httptest.NewRequest("POST", "/api/v1/uploads", strings.NewReader(`{}`))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized || rec.Header().Get("WWW-Authenticate") != `Basic realm="sandman"` {
		t.Fatalf("unauth upload route = %d %v", rec.Code, rec.Header())
	}
	req = httptest.NewRequest("PUT", "/api/v1/commits/"+cm.ID+"/files/x", strings.NewReader("x"))
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauth PUT = %d", rec.Code)
	}

	req = httptest.NewRequest("PUT", "/api/v1/commits/"+cm.ID+"/files/x", strings.NewReader("x"))
	req.SetBasicAuth("alice", "s3cret")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("auth PUT = %d %s", rec.Code, rec.Body.String())
	}
	// malformed init JSON and invalid id are rejected with JSON errors
	req = httptest.NewRequest("POST", "/api/v1/uploads", strings.NewReader("{not json"))
	req.SetBasicAuth("alice", "s3cret")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"error"`) {
		t.Fatalf("malformed init = %d %s", rec.Code, rec.Body.String())
	}
	req = httptest.NewRequest("POST", "/api/v1/uploads", strings.NewReader(fmt.Sprintf(`{"id":"../bad","commit":%q,"path":"x"}`, cm.ID)))
	req.SetBasicAuth("alice", "s3cret")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "invalid upload id") {
		t.Fatalf("invalid id = %d %s", rec.Code, rec.Body.String())
	}
	// an open-commit target check fails early for a nonexistent commit
	req = httptest.NewRequest("POST", "/api/v1/uploads", strings.NewReader(`{"id":"missing-commit","commit":"deadbeefdeadbeef","path":"x"}`))
	req.SetBasicAuth("alice", "s3cret")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("missing commit init = %d %s", rec.Code, rec.Body.String())
	}
}
