package main

// Bounded-memory file uploads and resumable chunked upload sessions.
//
// The ordinary PUT file route streams the request body through store staging
// (fixed-size buffers, incremental SHA-256 and byte count) and atomically
// publishes the object on completion. Upload sessions add a durable,
// idempotent identifier that survives client disconnects and daemon restarts:
//
//	POST   /api/v1/uploads                 create/reuse a session
//	GET    /api/v1/uploads/{id}            session status (HEAD supported)
//	PATCH  /api/v1/uploads/{id}            append a chunk at Upload-Offset
//	PUT    /api/v1/uploads/{id}            same as PATCH
//	POST   /api/v1/uploads/{id}/complete   verify digest/size and commit
//	DELETE /api/v1/uploads/{id}            abort and remove staged bytes
//
// Content integrity headers:
//
//	X-Content-SHA256  request: expected lowercase hex sha256 of the full body
//	                  response: exact sha256 of the bytes committed
//	X-Content-Size    request: expected total byte count (optional)
//	                  response: exact committed byte count
//	Upload-Offset     chunk/status: bytes already accepted
//	Upload-Length     session declared total size when known
//
// The staging directory lives at the state root as ".tmp-uploads" (an
// ignored temp prefix) on the same filesystem as the object store, so the
// final publication is a rename and cleanup removes partial files on every
// error/abort path.

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"sandman/internal/store"
)

const (
	// defaultMaxUploadBytes bounds a single upload without requiring the
	// payload to occupy resident memory. The ceiling is large enough for the
	// 50 GiB streaming-transfer target while remaining finite, and can be
	// tightened with SANDMAN_MAX_UPLOAD_BYTES.
	defaultMaxUploadBytes int64 = 1 << 40

	// uploadSessionTTL bounds abandoned resumable sessions.
	uploadSessionTTL = 24 * time.Hour

	uploadChunkBufferSize = 64 * 1024
)

// uploadCompleteFault is a test-only crash-injection seam for resumable
// upload completion. Production leaves it nil. Steps simulate failure after
// verification (verify), after durable preparation (prepared), and after the
// commit operation is applied but before the session acknowledgement is saved
// (complete).
var uploadCompleteFault func(step string) error

const (
	uploadCompleteFaultVerify   = "verify"
	uploadCompleteFaultPrepared = "prepared"
	uploadCompleteFaultComplete = "complete"
)

// Completion reconciliation classifications exposed by upload status and the
// internal reconcile helper.
const (
	uploadCompletionNeverApplied   = "never-applied"
	uploadCompletionPrepared       = "prepared"
	uploadCompletionApplied        = "applied"
	uploadCompletionUnacknowledged = "unacknowledged"
)

// uploadMaxBytes is the per-request upload ceiling. Deployments can set
// SANDMAN_MAX_UPLOAD_BYTES to a positive byte count to tighten the bound.
func uploadMaxBytes() int64 {
	if v := strings.TrimSpace(os.Getenv("SANDMAN_MAX_UPLOAD_BYTES")); v != "" {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil && n > 0 {
			return n
		}
	}
	return defaultMaxUploadBytes
}

// ---- upload session manager ----
//
// State is keyed by daemon instance (a process may run multiple test or
// embedded daemons); the authoritative session metadata and part files live
// on disk, so a restarted daemon can resume an existing session by id.

var uploadManagers sync.Map // *daemon -> *uploadManager

type uploadManager struct {
	mu       sync.Mutex
	sessions map[string]*uploadSession
}

type uploadSession struct {
	mu     sync.Mutex
	id     string
	dir    string
	loaded bool
	meta   uploadSessionMeta
}

type uploadChunkDigest struct {
	Offset int64  `json:"offset"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

type uploadSessionMeta struct {
	ID        string              `json:"id"`
	CommitID  string              `json:"commitId"`
	Path      string              `json:"path"`
	Size      *int64              `json:"size,omitempty"`
	SHA256    string              `json:"sha256,omitempty"`
	Append    bool                `json:"append,omitempty"`
	Received  int64               `json:"received"`
	Complete  bool                `json:"complete,omitempty"`
	Chunks    []uploadChunkDigest `json:"chunks,omitempty"`
	CreatedAt string              `json:"createdAt"`
	UpdatedAt string              `json:"updatedAt"`
	// CompletionOpID is the durable idempotency identity linked into the
	// commit file operation. CompletionPrepared + Prepared* record the
	// content identity durably before the CAS move and commit append so a
	// crash can be reconciled without the staged part file.
	CompletionOpID     string `json:"completionOpId,omitempty"`
	CompletionPrepared bool   `json:"completionPrepared,omitempty"`
	PreparedSHA256     string `json:"preparedSha256,omitempty"`
	PreparedSize       int64  `json:"preparedSize,omitempty"`
	PreparedOverwrite  bool   `json:"preparedOverwrite,omitempty"`
}

type uploadSessionView struct {
	ID              string              `json:"id"`
	Commit          string              `json:"commit"`
	Path            string              `json:"path"`
	Received        int64               `json:"received"`
	Size            *int64              `json:"size,omitempty"`
	SHA256          string              `json:"sha256,omitempty"`
	Append          bool                `json:"append,omitempty"`
	Complete        bool                `json:"complete"`
	Chunks          []uploadChunkDigest `json:"chunks,omitempty"`
	ExpiresAt       string              `json:"expiresAt,omitempty"`
	CompletionOpID  string              `json:"completionOpId,omitempty"`
	CompletionState string              `json:"completionState,omitempty"`
}

type uploadInitRequest struct {
	ID       string `json:"id,omitempty"`
	Commit   string `json:"commit,omitempty"`
	CommitID string `json:"commitId,omitempty"`
	Path     string `json:"path"`
	Size     *int64 `json:"size,omitempty"`
	SHA256   string `json:"sha256,omitempty"`
	Append   bool   `json:"append,omitempty"`
}

// registerUploadRoutes registers the resumable upload session endpoints.
// The ordinary PUT file route is registered separately in api.go.
func (d *daemon) registerUploadRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/v1/uploads", d.instrument("uploads.create", hErr(d.createUploadH)))
	mux.HandleFunc("GET /api/v1/uploads/{id}", d.instrument("uploads.get", hErr(d.getUploadH)))
	mux.HandleFunc("HEAD /api/v1/uploads/{id}", d.instrument("uploads.get", hErr(d.getUploadH)))
	mux.HandleFunc("PATCH /api/v1/uploads/{id}", d.instrument("uploads.chunk", hErr(d.uploadChunkH)))
	mux.HandleFunc("PUT /api/v1/uploads/{id}", d.instrument("uploads.chunk", hErr(d.uploadChunkH)))
	mux.HandleFunc("POST /api/v1/uploads/{id}/complete", d.instrument("uploads.complete", hErr(d.completeUploadH)))
	mux.HandleFunc("DELETE /api/v1/uploads/{id}", d.instrument("uploads.abort", hErr(d.deleteUploadH)))
}

func (d *daemon) uploadManager() *uploadManager {
	if v, ok := uploadManagers.Load(d); ok {
		return v.(*uploadManager)
	}
	m := &uploadManager{sessions: map[string]*uploadSession{}}
	v, _ := uploadManagers.LoadOrStore(d, m)
	return v.(*uploadManager)
}

func (d *daemon) uploadDir() (string, error) {
	if d.store == nil {
		return "", internal("upload store is not configured")
	}
	dir := d.store.StagingDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", internal("prepare upload staging directory: %v", err)
	}
	return dir, nil
}

func (m *uploadManager) handle(id, dir string) *uploadSession {
	m.mu.Lock()
	defer m.mu.Unlock()
	if h, ok := m.sessions[id]; ok {
		return h
	}
	h := &uploadSession{id: id, dir: dir}
	m.sessions[id] = h
	return h
}

func (m *uploadManager) remove(id string) {
	m.mu.Lock()
	delete(m.sessions, id)
	m.mu.Unlock()
}

func (h *uploadSession) metaPath() string { return filepath.Join(h.dir, h.id+".json") }
func (h *uploadSession) partPath() string { return filepath.Join(h.dir, h.id+".part") }

// loadLocked loads persisted metadata once. Callers hold h.mu.
func (h *uploadSession) loadLocked() bool {
	if h.loaded {
		return true
	}
	b, err := os.ReadFile(h.metaPath())
	if err != nil {
		return false
	}
	var meta uploadSessionMeta
	if err := json.Unmarshal(b, &meta); err != nil || meta.ID != h.id {
		return false
	}
	h.meta = meta
	h.loaded = true
	return true
}

// saveLocked atomically writes session metadata. Callers hold h.mu.
func (h *uploadSession) saveLocked() error {
	if err := os.MkdirAll(h.dir, 0o755); err != nil {
		return err
	}
	b, err := json.Marshal(&h.meta)
	if err != nil {
		return err
	}
	tmp := h.metaPath() + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, h.metaPath()); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// prepareUploadCompletionLocked durably records the completion operation id
// and the verified content identity before any CAS move or commit append.
// The in-memory metadata changes only after the durable write succeeds.
// Callers hold h.mu.
func (h *uploadSession) prepareUploadCompletionLocked(sha string, size int64, overwrite bool) error {
	next := h.meta
	if next.CompletionOpID == "" {
		opID, err := newUploadCompletionOpID()
		if err != nil {
			return err
		}
		next.CompletionOpID = opID
	}
	next.CompletionPrepared = true
	next.PreparedSHA256 = sha
	next.PreparedSize = size
	next.PreparedOverwrite = overwrite
	next.UpdatedAt = time.Now().UTC().Format(time.RFC3339Nano)
	prev := h.meta
	h.meta = next
	if err := h.saveLocked(); err != nil {
		h.meta = prev
		return err
	}
	return nil
}

// ackUploadCompletionLocked durably marks the session complete with the
// committed identity and clears the pending prepared marker. On failure the
// in-memory metadata stays unacknowledged so a retry reconciles the applied
// commit operation instead of re-appending it. Callers hold h.mu.
func (h *uploadSession) ackUploadCompletionLocked(sha string, size int64) error {
	next := h.meta
	sz := size
	next.Complete = true
	next.Received = size
	next.Size = &sz
	next.SHA256 = sha
	next.CompletionPrepared = false
	next.PreparedSHA256 = ""
	next.PreparedSize = 0
	next.PreparedOverwrite = false
	next.UpdatedAt = time.Now().UTC().Format(time.RFC3339Nano)
	prev := h.meta
	h.meta = next
	if err := h.saveLocked(); err != nil {
		h.meta = prev
		return err
	}
	return nil
}

// deleteFilesLocked removes the part and metadata files. Callers hold h.mu.
func (h *uploadSession) deleteFilesLocked() {
	_ = os.Remove(h.partPath())
	_ = os.Remove(h.metaPath())
	_ = os.Remove(h.metaPath() + ".tmp")
}

func (h *uploadSession) expiredLocked(now time.Time) bool {
	if h.meta.UpdatedAt == "" {
		return false
	}
	t, err := time.Parse(time.RFC3339Nano, h.meta.UpdatedAt)
	if err != nil {
		return false
	}
	return now.Sub(t) > uploadSessionTTL
}

func uploadCompletionStateForView(meta uploadSessionMeta) string {
	if meta.Complete {
		return uploadCompletionApplied
	}
	if meta.CompletionPrepared {
		return uploadCompletionPrepared
	}
	return uploadCompletionNeverApplied
}

func uploadView(meta uploadSessionMeta) uploadSessionView {
	v := uploadSessionView{
		ID:              meta.ID,
		Commit:          meta.CommitID,
		Path:            meta.Path,
		Received:        meta.Received,
		SHA256:          meta.SHA256,
		Append:          meta.Append,
		Complete:        meta.Complete,
		Chunks:          append([]uploadChunkDigest(nil), meta.Chunks...),
		CompletionOpID:  meta.CompletionOpID,
		CompletionState: uploadCompletionStateForView(meta),
	}
	if meta.Size != nil {
		s := *meta.Size
		v.Size = &s
	}
	if t, err := time.Parse(time.RFC3339Nano, meta.UpdatedAt); err == nil {
		v.ExpiresAt = t.Add(uploadSessionTTL).UTC().Format(time.RFC3339Nano)
	}
	return v
}

func setUploadHeaders(w http.ResponseWriter, meta uploadSessionMeta) {
	w.Header().Set("Location", "/api/v1/uploads/"+meta.ID)
	w.Header().Set("Upload-Offset", strconv.FormatInt(meta.Received, 10))
	if meta.Size != nil {
		w.Header().Set("Upload-Length", strconv.FormatInt(*meta.Size, 10))
	}
	w.Header().Set("Cache-Control", "no-store")
}

func setCommittedHeaders(w http.ResponseWriter, sha string, size int64) {
	w.Header().Set("X-Content-SHA256", sha)
	w.Header().Set("X-Content-Size", strconv.FormatInt(size, 10))
}

func writeCreatedJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(v)
}

func newUploadID() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

func newUploadCompletionOpID() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return "upl-" + hex.EncodeToString(b), nil
}

func validUploadID(id string) bool {
	if len(id) == 0 || len(id) > 64 {
		return false
	}
	for _, c := range id {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '-', c == '_':
		default:
			return false
		}
	}
	return true
}

func validSHA256Hex(s string) bool {
	if len(s) != 64 {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

func sameSizePtr(a, b *int64) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

// ---- ordinary streaming PUT ----

// streamPutFileH replaces the byte-slice body path for
// PUT /api/v1/commits/{id}/files/{path...}. It preserves fetch=, split=,
// append=, overwrite=, empty-file and replace semantics, errors, and the
// {"ok":"true"} response body.
func (d *daemon) streamPutFileH(w http.ResponseWriter, r *http.Request) error {
	defer r.Body.Close()
	q := r.URL.Query()
	if u := q.Get("fetch"); u != "" {
		return d.ingestFetchURL(w, r, u)
	}
	if q.Get("split") == "1" {
		return d.handleSplitUpload(w, r, q)
	}
	return d.handlePlainPut(w, r, q)
}

func (d *daemon) ingestFetchURL(w http.ResponseWriter, r *http.Request, u string) error {
	parsed, err := url.Parse(u)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		return fmt.Errorf("fetch %s: only http(s) URLs are allowed", u)
	}
	addrs, err := net.LookupIP(parsed.Hostname())
	if err != nil {
		return internal("fetch %s: %v", u, err)
	}
	for _, ip := range addrs {
		if ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsUnspecified() || ip.IsMulticast() {
			return fmt.Errorf("fetch %s: link-local and broadcast addresses are not reachable", u)
		}
	}
	req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, u, nil)
	if err != nil {
		return internal("fetch %s: %v", u, err)
	}
	client := &http.Client{
		Timeout:       60 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	resp, err := client.Do(req)
	if err != nil {
		return internal("fetch %s: %v", u, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return internal("fetch %s: status %d", u, resp.StatusCode)
	}
	blob, err := d.store.StageBlob(resp.Body, uploadMaxBytes())
	if err != nil {
		return internal("read fetch: %v", err)
	}
	defer d.store.Discard(blob)
	if err := d.store.CommitStagedPath(r.PathValue("id"), r.PathValue("path"), blob, true); err != nil {
		return err
	}
	setCommittedHeaders(w, blob.SHA256(), int64(blob.Size()))
	writeJSON(w, map[string]string{"ok": "true"})
	return nil
}

func expectedSHAFromRequest(r *http.Request, q url.Values) (string, error) {
	raw := strings.TrimSpace(r.Header.Get("X-Content-SHA256"))
	if raw == "" {
		raw = strings.TrimSpace(r.Header.Get("X-Checksum-Sha256"))
	}
	if raw == "" {
		raw = strings.TrimSpace(q.Get("sha256"))
	}
	if raw == "" {
		return "", nil
	}
	raw = strings.ToLower(raw)
	if !validSHA256Hex(raw) {
		return "", fmt.Errorf("invalid expected sha256 digest %q", raw)
	}
	return raw, nil
}

func parseExpectedSize(r *http.Request) (*int64, error) {
	h := strings.TrimSpace(r.Header.Get("X-Content-Size"))
	var headerSize *int64
	if h != "" {
		n, err := strconv.ParseInt(h, 10, 64)
		if err != nil || n < 0 {
			return nil, fmt.Errorf("invalid X-Content-Size %q", h)
		}
		headerSize = &n
	}
	if r.ContentLength >= 0 {
		cl := r.ContentLength
		if headerSize != nil && *headerSize != cl {
			return nil, fmt.Errorf("content-length %d conflicts with X-Content-Size %d", cl, *headerSize)
		}
		if headerSize == nil {
			// Content-Length is the expected size for ordinary HTTP uploads;
			// a body that ends early is a truncation and is never stored.
			return &cl, nil
		}
	}
	return headerSize, nil
}

func (d *daemon) handlePlainPut(w http.ResponseWriter, r *http.Request, q url.Values) error {
	if r.ContentLength > uploadMaxBytes() {
		return fmt.Errorf("read body: body exceeds %d bytes", uploadMaxBytes())
	}
	expectedSHA, err := expectedSHAFromRequest(r, q)
	if err != nil {
		return err
	}
	expectedSize, err := parseExpectedSize(r)
	if err != nil {
		return err
	}
	if expectedSize != nil {
		if *expectedSize > uploadMaxBytes() {
			return fmt.Errorf("body exceeds %d bytes", uploadMaxBytes())
		}
		if r.ContentLength < 0 {
			// Bound the read to the declared size so a hostile chunked body
			// cannot exceed it; StageBlob also enforces the global ceiling.
			r.Body = io.NopCloser(io.LimitReader(r.Body, *expectedSize+1))
		}
	}
	blob, err := d.store.StageBlob(r.Body, uploadMaxBytes())
	if err != nil {
		return fmt.Errorf("read body: %v", err)
	}
	defer d.store.Discard(blob)
	if expectedSize != nil && int64(blob.Size()) != *expectedSize {
		return fmt.Errorf("body size mismatch: got %d, want %d", blob.Size(), *expectedSize)
	}
	if expectedSHA != "" && !strings.EqualFold(blob.SHA256(), expectedSHA) {
		return fmt.Errorf("sha256 mismatch: got %s, want %s", blob.SHA256(), expectedSHA)
	}
	overwrite := q.Get("append") != "1"
	if err := d.store.CommitStagedPath(r.PathValue("id"), r.PathValue("path"), blob, overwrite); err != nil {
		return err
	}
	setCommittedHeaders(w, blob.SHA256(), int64(blob.Size()))
	writeJSON(w, map[string]string{"ok": "true"})
	return nil
}

// stageAndCommit streams a generated record through a bounded staged writer
// and atomically commits it to commitID/path.
func (d *daemon) stageAndCommit(commitID, p string, overwrite bool, write func(*store.StagedWriter) error) error {
	sw, err := d.store.NewStagedWriter(uploadMaxBytes())
	if err != nil {
		return err
	}
	if err := write(sw); err != nil {
		sw.Abort()
		return err
	}
	blob, err := sw.Finish()
	if err != nil {
		return err
	}
	if err := d.store.CommitStagedPath(commitID, p, blob, overwrite); err != nil {
		d.store.Discard(blob)
		return err
	}
	return nil
}

func (d *daemon) handleSplitUpload(w http.ResponseWriter, r *http.Request, q url.Values) error {
	delimStr := q.Get("delimiter")
	header := q.Get("header") == "1"
	if delimStr == "" {
		return fmt.Errorf("split upload needs a non-empty delimiter")
	}
	if r.ContentLength > uploadMaxBytes() {
		return fmt.Errorf("read body: body exceeds %d bytes", uploadMaxBytes())
	}
	// Stage the full body once (bounded memory), then split it by streaming
	// through a delimiter scanner; each record is itself staged and committed
	// with bounded buffers.
	body, err := d.store.StageBlob(r.Body, uploadMaxBytes())
	if err != nil {
		return fmt.Errorf("read body: %v", err)
	}
	defer d.store.Discard(body)
	expectedSHA, err := expectedSHAFromRequest(r, q)
	if err != nil {
		return err
	}
	if expectedSHA != "" && !strings.EqualFold(body.SHA256(), expectedSHA) {
		return fmt.Errorf("sha256 mismatch: got %s, want %s", body.SHA256(), expectedSHA)
	}
	if r.ContentLength >= 0 && int64(body.Size()) != r.ContentLength {
		return fmt.Errorf("body size mismatch: got %d, want %d", body.Size(), r.ContentLength)
	}
	f, err := os.Open(body.Path())
	if err != nil {
		return err
	}
	defer f.Close()
	sc := newDelimScanner(f, []byte(delimStr))
	id, path := r.PathValue("id"), r.PathValue("path")
	prefix := path + "/"
	base := 0
	if view, err := d.store.ResolveViewByID(id); err == nil {
		for p := range view {
			if strings.HasPrefix(p, prefix) {
				base++
			}
		}
	}
	delim := []byte(delimStr)
	if header {
		var headerBuf bytes.Buffer
		found, err := sc.next(&headerBuf)
		if err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("split upload with a header needs at least one delimiter in the body")
		}
		changed := false
		if base > 0 {
			if first, err := d.store.GetFile(id, prefix+"0"); err == nil {
				firstHeader := string(first)
				if i := strings.IndexByte(firstHeader, '\n'); i >= 0 {
					firstHeader = firstHeader[:i]
				}
				changed = firstHeader != headerBuf.String()
			}
		}
		headerBytes := append([]byte(nil), headerBuf.Bytes()...)
		if changed {
			for i := range base {
				target := prefix + strconv.Itoa(i)
				stored, err := d.store.GetFile(id, target)
				if err != nil {
					return err
				}
				rec := stored
				if j := bytes.Index(rec, delim); j >= 0 {
					rec = rec[j+len(delim):]
				}
				if err := d.stageAndCommit(id, target, true, func(sw *store.StagedWriter) error {
					if _, err := sw.Write(headerBytes); err != nil {
						return err
					}
					if _, err := sw.Write(delim); err != nil {
						return err
					}
					_, err := sw.Write(rec)
					return err
				}); err != nil {
					return err
				}
			}
		}
		off := base
		skip := 0
		if changed {
			skip = base
		}
		for {
			var found bool
			if skip > 0 {
				// The existing records were rewritten above; consume this
				// upload record without creating another file.
				var err error
				found, err = sc.next(io.Discard)
				if err != nil {
					return err
				}
				skip--
			} else {
				target := prefix + strconv.Itoa(off)
				err := d.stageAndCommit(id, target, true, func(sw *store.StagedWriter) error {
					if _, err := sw.Write(headerBytes); err != nil {
						return err
					}
					if _, err := sw.Write(delim); err != nil {
						return err
					}
					var err error
					found, err = sc.next(sw)
					return err
				})
				if err != nil {
					return err
				}
				off++
			}
			if !found {
				break
			}
		}
	} else {
		off := base
		for {
			target := prefix + strconv.Itoa(off)
			var found bool
			err := d.stageAndCommit(id, target, true, func(sw *store.StagedWriter) error {
				var err error
				found, err = sc.next(sw)
				return err
			})
			if err != nil {
				return err
			}
			if !found {
				break
			}
			off++
		}
	}
	writeJSON(w, map[string]string{"ok": "true"})
	return nil
}

// ---- resumable session endpoints ----

func (d *daemon) createUploadH(w http.ResponseWriter, r *http.Request) error {
	var req uploadInitRequest
	if err := decodeBody(r, &req); err != nil {
		return fmt.Errorf("invalid request body")
	}
	id := strings.TrimSpace(req.ID)
	if id == "" {
		gen, err := newUploadID()
		if err != nil {
			return internal("generate upload id: %v", err)
		}
		id = gen
	} else if !validUploadID(id) {
		return fmt.Errorf("invalid upload id %q", req.ID)
	}
	commit := req.Commit
	if commit == "" {
		commit = req.CommitID
	}
	if commit == "" {
		return fmt.Errorf("upload needs a commit")
	}
	if req.Path == "" {
		return fmt.Errorf("upload needs a path")
	}
	if req.Size != nil {
		if *req.Size < 0 {
			return fmt.Errorf("upload size must not be negative")
		}
		if *req.Size > uploadMaxBytes() {
			return fmt.Errorf("upload size %d exceeds %d bytes", *req.Size, uploadMaxBytes())
		}
	}
	sha := strings.ToLower(strings.TrimSpace(req.SHA256))
	if sha != "" && !validSHA256Hex(sha) {
		return fmt.Errorf("invalid sha256 digest %q", req.SHA256)
	}
	dir, err := d.uploadDir()
	if err != nil {
		return err
	}
	mgr := d.uploadManager()
	h := mgr.handle(id, dir)
	h.mu.Lock()
	defer h.mu.Unlock()
	now := time.Now().UTC()
	if h.loadLocked() {
		if h.expiredLocked(now) {
			h.deleteFilesLocked()
			mgr.remove(id)
			return notFound("upload %q not found", id)
		}
		if _, err := d.reconcileUploadCompletionLocked(h); err != nil {
			return err
		}
		sizeSame := sameSizePtr(h.meta.Size, req.Size)
		if h.meta.Complete && req.Size == nil {
			sizeSame = true // a completed session knows its materialized size
		}
		same := h.meta.CommitID == commit && h.meta.Path == req.Path &&
			sizeSame && h.meta.Append == req.Append
		if !h.meta.Complete {
			same = same && strings.EqualFold(h.meta.SHA256, sha)
		} else if sha != "" {
			same = same && strings.EqualFold(h.meta.SHA256, sha)
		}
		if !same {
			writeErr(w, http.StatusConflict, fmt.Sprintf("upload %q already exists with different parameters", id))
			return nil
		}
		setUploadHeaders(w, h.meta)
		if h.meta.Complete && h.meta.SHA256 != "" && h.meta.Size != nil {
			setCommittedHeaders(w, h.meta.SHA256, *h.meta.Size)
		}
		writeJSON(w, uploadView(h.meta))
		return nil
	}
	// New session: validate the target before accepting bytes.
	if err := d.store.CheckFileWrite(commit, req.Path); err != nil {
		mgr.remove(id)
		return err
	}
	opID, err := newUploadCompletionOpID()
	if err != nil {
		mgr.remove(id)
		return internal("generate upload operation id: %v", err)
	}
	f, err := os.OpenFile(h.partPath(), os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
	if err != nil {
		mgr.remove(id)
		return internal("create upload part: %v", err)
	}
	if err := f.Close(); err != nil {
		mgr.remove(id)
		return internal("create upload part: %v", err)
	}
	ts := now.Format(time.RFC3339Nano)
	h.meta = uploadSessionMeta{
		ID:             id,
		CommitID:       commit,
		Path:           req.Path,
		Size:           req.Size,
		SHA256:         sha,
		Append:         req.Append,
		Received:       0,
		CreatedAt:      ts,
		UpdatedAt:      ts,
		CompletionOpID: opID,
	}
	h.loaded = true
	if err := h.saveLocked(); err != nil {
		h.deleteFilesLocked()
		mgr.remove(id)
		return internal("save upload metadata: %v", err)
	}
	setUploadHeaders(w, h.meta)
	writeCreatedJSON(w, uploadView(h.meta))
	return nil
}

func (d *daemon) loadUploadLocked(id string, now time.Time) (*uploadSession, error) {
	dir, err := d.uploadDir()
	if err != nil {
		return nil, err
	}
	mgr := d.uploadManager()
	h := mgr.handle(id, dir)
	h.mu.Lock()
	if !h.loadLocked() {
		h.mu.Unlock()
		mgr.remove(id)
		return nil, notFound("upload %q not found", id)
	}
	if h.expiredLocked(now) {
		h.deleteFilesLocked()
		h.mu.Unlock()
		mgr.remove(id)
		return nil, notFound("upload %q not found", id)
	}
	if _, err := d.reconcileUploadCompletionLocked(h); err != nil {
		h.mu.Unlock()
		return nil, err
	}
	return h, nil
}

func validateUploadCompletionOp(meta uploadSessionMeta, op store.CommitOperation) error {
	if op.Delete || op.Path != meta.Path {
		return fmt.Errorf("upload completion operation %q targets %q, want %q", op.OperationID, op.Path, meta.Path)
	}
	overwrite := !meta.Append
	if meta.CompletionPrepared {
		overwrite = meta.PreparedOverwrite
		if op.SHA != meta.PreparedSHA256 || op.Size != uint64(meta.PreparedSize) {
			return fmt.Errorf("upload completion operation %q identity %s/%d differs from prepared %s/%d",
				op.OperationID, op.SHA, op.Size, meta.PreparedSHA256, meta.PreparedSize)
		}
	} else {
		if meta.SHA256 != "" && !strings.EqualFold(op.SHA, meta.SHA256) {
			return fmt.Errorf("upload completion operation %q sha256 %s differs from declared %s", op.OperationID, op.SHA, meta.SHA256)
		}
		if meta.Size != nil && op.Size != uint64(*meta.Size) {
			return fmt.Errorf("upload completion operation %q size %d differs from declared %d", op.OperationID, op.Size, *meta.Size)
		}
	}
	if op.Overwrite != overwrite {
		return fmt.Errorf("upload completion operation %q overwrite=%t, want %t", op.OperationID, op.Overwrite, overwrite)
	}
	return nil
}

// reconcileUploadCompletionLocked classifies the durable completion state and
// rolls an applied-but-unacknowledged commit operation forward into the
// session metadata. Callers hold h.mu. The returned classification is the
// state observed before reconciliation:
//
//	never-applied  — no completion operation was prepared or applied
//	prepared       — completion intent is durable; commit op is not present
//	unacknowledged — commit op applied but session metadata was not acked
//	applied        — session metadata already acknowledged complete
func (d *daemon) reconcileUploadCompletionLocked(h *uploadSession) (string, error) {
	if h.meta.Complete {
		return uploadCompletionApplied, nil
	}
	if h.meta.CompletionOpID == "" {
		return uploadCompletionNeverApplied, nil
	}
	if d.store == nil {
		if h.meta.CompletionPrepared {
			return uploadCompletionPrepared, nil
		}
		return uploadCompletionNeverApplied, nil
	}
	op, found, err := d.store.CommitOperationByID(h.meta.CommitID, h.meta.CompletionOpID)
	if err != nil {
		return "", internal("reconcile upload completion: %v", err)
	}
	if !found {
		if h.meta.CompletionPrepared {
			return uploadCompletionPrepared, nil
		}
		return uploadCompletionNeverApplied, nil
	}
	if err := validateUploadCompletionOp(h.meta, op); err != nil {
		return "", internal("%v", err)
	}
	if err := h.ackUploadCompletionLocked(op.SHA, int64(op.Size)); err != nil {
		return "", internal("save upload metadata: %v", err)
	}
	return uploadCompletionUnacknowledged, nil
}

func (d *daemon) getUploadH(w http.ResponseWriter, r *http.Request) error {
	id := r.PathValue("id")
	h, err := d.loadUploadLocked(id, time.Now().UTC())
	if err != nil {
		return err
	}
	defer h.mu.Unlock()
	setUploadHeaders(w, h.meta)
	if h.meta.Complete && h.meta.SHA256 != "" {
		size := h.meta.Received
		if h.meta.Size != nil {
			size = *h.meta.Size
		}
		setCommittedHeaders(w, h.meta.SHA256, size)
	}
	if r.Method == http.MethodHead {
		w.WriteHeader(http.StatusOK)
		return nil
	}
	writeJSON(w, uploadView(h.meta))
	return nil
}

func (d *daemon) uploadChunkH(w http.ResponseWriter, r *http.Request) error {
	defer r.Body.Close()
	id := r.PathValue("id")
	h, err := d.loadUploadLocked(id, time.Now().UTC())
	if err != nil {
		return err
	}
	defer h.mu.Unlock()
	if h.meta.Complete {
		writeErr(w, http.StatusConflict, fmt.Sprintf("upload %q is already complete", id))
		return nil
	}
	offset := h.meta.Received
	rawOffset := strings.TrimSpace(r.Header.Get("Upload-Offset"))
	if rawOffset == "" {
		rawOffset = strings.TrimSpace(r.URL.Query().Get("offset"))
	}
	if rawOffset != "" {
		n, err := strconv.ParseInt(rawOffset, 10, 64)
		if err != nil || n < 0 {
			return fmt.Errorf("invalid Upload-Offset %q", rawOffset)
		}
		offset = n
	}
	if offset != h.meta.Received {
		w.Header().Set("Upload-Offset", strconv.FormatInt(h.meta.Received, 10))
		writeErr(w, http.StatusConflict, fmt.Sprintf("upload offset mismatch: got %d, want %d", offset, h.meta.Received))
		return nil
	}
	limit := uploadMaxBytes() - offset
	if h.meta.Size != nil {
		if rem := *h.meta.Size - offset; rem < limit {
			limit = rem
		}
	}
	if limit < 0 {
		limit = 0
	}
	if r.ContentLength > limit {
		if h.meta.Size != nil && offset+r.ContentLength > *h.meta.Size {
			return fmt.Errorf("upload exceeds declared size %d", *h.meta.Size)
		}
		return fmt.Errorf("upload exceeds %d byte limit", uploadMaxBytes())
	}
	f, err := os.OpenFile(h.partPath(), os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return internal("open upload part: %v", err)
	}
	closeF := func() { _ = f.Close() }
	info, err := f.Stat()
	if err != nil {
		closeF()
		return internal("stat upload part: %v", err)
	}
	if info.Size() != h.meta.Received {
		// Reconcile a torn/unacknowledged tail back to the recorded offset.
		if err := f.Truncate(h.meta.Received); err != nil {
			closeF()
			return internal("reconcile upload part: %v", err)
		}
	}
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		closeF()
		return internal("seek upload part: %v", err)
	}
	chunkSHA := strings.ToLower(strings.TrimSpace(r.Header.Get("X-Chunk-SHA256")))
	if chunkSHA != "" && !validSHA256Hex(chunkSHA) {
		closeF()
		return fmt.Errorf("invalid X-Chunk-SHA256 digest %q", chunkSHA)
	}
	buf := make([]byte, uploadChunkBufferSize)
	chunkHash := sha256.New()
	n, copyErr := io.CopyBuffer(io.MultiWriter(f, chunkHash), io.LimitReader(r.Body, limit+1), buf)
	rollback := func() {
		_ = f.Truncate(offset)
		closeF()
	}
	if copyErr != nil {
		rollback()
		return fmt.Errorf("read body: %v", copyErr)
	}
	if n > limit {
		rollback()
		return fmt.Errorf("upload exceeds declared size or %d byte limit", uploadMaxBytes())
	}
	if r.ContentLength >= 0 && n != r.ContentLength {
		rollback()
		return fmt.Errorf("read body: body size mismatch: got %d, want %d", n, r.ContentLength)
	}
	gotChunkSHA := hex.EncodeToString(chunkHash.Sum(nil))
	if chunkSHA != "" && !strings.EqualFold(gotChunkSHA, chunkSHA) {
		rollback()
		return fmt.Errorf("chunk sha256 mismatch: got %s, want %s", gotChunkSHA, chunkSHA)
	}
	if err := f.Close(); err != nil {
		return internal("close upload part: %v", err)
	}
	prev := h.meta.Received
	prevChunks := len(h.meta.Chunks)
	h.meta.Received = offset + n
	if n > 0 {
		h.meta.Chunks = append(h.meta.Chunks, uploadChunkDigest{Offset: offset, Size: n, SHA256: gotChunkSHA})
	}
	h.meta.UpdatedAt = time.Now().UTC().Format(time.RFC3339Nano)
	if err := h.saveLocked(); err != nil {
		// roll back the appended bytes so the recorded offset stays true
		if rf, e := os.OpenFile(h.partPath(), os.O_RDWR, 0o644); e == nil {
			_ = rf.Truncate(prev)
			_ = rf.Close()
		}
		h.meta.Received = prev
		h.meta.Chunks = h.meta.Chunks[:prevChunks]
		return internal("save upload metadata: %v", err)
	}
	setUploadHeaders(w, h.meta)
	writeJSON(w, uploadView(h.meta))
	return nil
}

func (d *daemon) completeUploadH(w http.ResponseWriter, r *http.Request) error {
	id := r.PathValue("id")
	h, err := d.loadUploadLocked(id, time.Now().UTC())
	if err != nil {
		return err
	}
	defer h.mu.Unlock()
	if h.meta.Complete {
		size := h.meta.Received
		if h.meta.Size != nil {
			size = *h.meta.Size
		}
		setUploadHeaders(w, h.meta)
		setCommittedHeaders(w, h.meta.SHA256, size)
		writeJSON(w, map[string]string{"ok": "true"})
		return nil
	}
	part := h.partPath()
	overwrite := !h.meta.Append
	var sha string
	var size int64
	if h.meta.CompletionPrepared {
		if h.meta.CompletionOpID == "" {
			return internal("upload %q has prepared completion without an operation id", id)
		}
		sha = h.meta.PreparedSHA256
		size = h.meta.PreparedSize
		overwrite = h.meta.PreparedOverwrite
		if h.meta.Size != nil && size != *h.meta.Size {
			return internal("upload %q prepared size %d differs from declared %d", id, size, *h.meta.Size)
		}
		if h.meta.SHA256 != "" && !strings.EqualFold(sha, h.meta.SHA256) {
			return internal("upload %q prepared sha256 %s differs from declared %s", id, sha, h.meta.SHA256)
		}
		if _, statErr := os.Stat(part); statErr == nil {
			blob, err := d.store.StageExistingFile(part, uploadMaxBytes())
			if err != nil {
				return fmt.Errorf("verify upload: %v", err)
			}
			if blob.SHA256() != sha || blob.Size() != uint64(size) {
				return internal("prepared upload part mismatch: got %s/%d, want %s/%d", blob.SHA256(), blob.Size(), sha, size)
			}
			if err := d.store.CommitStagedPathWithOperation(h.meta.CommitID, h.meta.Path, blob, overwrite, h.meta.CompletionOpID); err != nil {
				return internal("commit upload: %v", err)
			}
		} else if os.IsNotExist(statErr) {
			// The part may already have moved into the CAS before a crash;
			// the prepared identity decides whether the operation can be
			// rolled forward without re-uploading.
			if err := d.store.CommitPreparedObject(h.meta.CommitID, h.meta.Path, sha, uint64(size), overwrite, h.meta.CompletionOpID); err != nil {
				return internal("commit prepared upload: %v", err)
			}
		} else {
			return internal("stat upload part: %v", statErr)
		}
	} else {
		if h.meta.Size != nil && h.meta.Received != *h.meta.Size {
			return fmt.Errorf("upload incomplete: received %d of %d bytes", h.meta.Received, *h.meta.Size)
		}
		info, err := os.Stat(part)
		if err != nil {
			return internal("stat upload part: %v", err)
		}
		if info.Size() < h.meta.Received {
			return fmt.Errorf("upload part truncated: %d of %d bytes", info.Size(), h.meta.Received)
		}
		if info.Size() > h.meta.Received {
			if err := os.Truncate(part, h.meta.Received); err != nil {
				return internal("truncate upload part: %v", err)
			}
		}
		blob, err := d.store.StageExistingFile(part, uploadMaxBytes())
		if err != nil {
			return fmt.Errorf("verify upload: %v", err)
		}
		cleanup := func() {
			d.store.Discard(blob)
			h.deleteFilesLocked()
			d.uploadManager().remove(id)
		}
		if h.meta.SHA256 != "" && !strings.EqualFold(blob.SHA256(), h.meta.SHA256) {
			got, want := blob.SHA256(), h.meta.SHA256
			cleanup()
			return fmt.Errorf("sha256 mismatch: got %s, want %s", got, want)
		}
		if h.meta.Size != nil && blob.Size() != uint64(*h.meta.Size) {
			got, want := blob.Size(), *h.meta.Size
			cleanup()
			return fmt.Errorf("body size mismatch: got %d, want %d", got, want)
		}
		if uploadCompleteFault != nil {
			if err := uploadCompleteFault(uploadCompleteFaultVerify); err != nil {
				return internal("verify upload: %v", err)
			}
		}
		sha = blob.SHA256()
		size = int64(blob.Size())
		if err := h.prepareUploadCompletionLocked(sha, size, overwrite); err != nil {
			return internal("save upload metadata: %v", err)
		}
		if uploadCompleteFault != nil {
			if err := uploadCompleteFault(uploadCompleteFaultPrepared); err != nil {
				return internal("prepare upload completion: %v", err)
			}
		}
		if err := d.store.CommitStagedPathWithOperation(h.meta.CommitID, h.meta.Path, blob, overwrite, h.meta.CompletionOpID); err != nil {
			// Leave the prepared operation and staged/CAS bytes intact so a
			// retry or restart reconciles without re-uploading.
			return internal("commit upload: %v", err)
		}
	}
	if uploadCompleteFault != nil {
		if err := uploadCompleteFault(uploadCompleteFaultComplete); err != nil {
			return internal("save upload metadata: %v", err)
		}
	}
	if err := h.ackUploadCompletionLocked(sha, size); err != nil {
		return internal("save upload metadata: %v", err)
	}
	setUploadHeaders(w, h.meta)
	setCommittedHeaders(w, sha, size)
	writeJSON(w, map[string]string{"ok": "true"})
	return nil
}

// cleanupExpiredUploads removes abandoned resumable-session metadata and
// part files older than uploadSessionTTL. It is invoked from the garbage
// collection path so abandoned staging data is reclaimed with ordinary GC.
func (d *daemon) cleanupExpiredUploads(now time.Time) int {
	dir, err := d.uploadDir()
	if err != nil {
		return 0
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0
	}
	active := map[string]bool{}
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".json") {
			id := strings.TrimSuffix(e.Name(), ".json")
			active[id] = true
			h := d.uploadManager().handle(id, dir)
			h.mu.Lock()
			raw, rerr := os.ReadFile(filepath.Join(dir, e.Name()))
			var meta uploadSessionMeta
			if rerr == nil && json.Unmarshal(raw, &meta) == nil && meta.ID == id && meta.UpdatedAt != "" {
				if t, perr := time.Parse(time.RFC3339Nano, meta.UpdatedAt); perr == nil && now.Sub(t) > uploadSessionTTL {
					h.deleteFilesLocked()
					d.uploadManager().remove(id)
				}
			}
			h.mu.Unlock()
		}
	}
	removed := 0
	for _, e := range entries {
		name := e.Name()
		if !strings.HasSuffix(name, ".part") {
			continue
		}
		id := strings.TrimSuffix(name, ".part")
		if active[id] {
			continue
		}
		info, err := e.Info()
		if err == nil && now.Sub(info.ModTime()) > uploadSessionTTL {
			if os.Remove(filepath.Join(dir, name)) == nil {
				removed++
			}
		}
	}
	return removed
}

func (d *daemon) deleteUploadH(w http.ResponseWriter, r *http.Request) error {
	id := r.PathValue("id")
	dir, err := d.uploadDir()
	if err != nil {
		return err
	}
	mgr := d.uploadManager()
	h := mgr.handle(id, dir)
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.loadLocked() {
		mgr.remove(id)
		return notFound("upload %q not found", id)
	}
	h.deleteFilesLocked()
	mgr.remove(id)
	writeJSON(w, map[string]string{"ok": "true"})
	return nil
}

// ---- streaming delimiter scanner for split uploads ----

// delimScanner streams records separated by an arbitrary byte delimiter
// with bounded memory (one read buffer plus the delimiter-length overlap).
type delimScanner struct {
	br      *bufio.Reader
	delim   []byte
	buf     []byte
	readBuf []byte
	eof     bool
}

func newDelimScanner(r io.Reader, delim []byte) *delimScanner {
	return &delimScanner{
		br:      bufio.NewReaderSize(r, 64*1024),
		delim:   delim,
		readBuf: make([]byte, 32*1024),
	}
}

// next writes the next record's bytes to w. It reports whether a delimiter
// terminated the record. It mirrors strings.Split: a trailing delimiter
// yields a final empty record, and an empty input yields one empty record.
func (s *delimScanner) next(w io.Writer) (bool, error) {
	keep := len(s.delim) - 1
	if keep < 0 {
		keep = 0
	}
	for {
		if i := bytes.Index(s.buf, s.delim); i >= 0 {
			if i > 0 {
				if _, err := w.Write(s.buf[:i]); err != nil {
					return false, err
				}
			}
			rest := s.buf[i+len(s.delim):]
			s.buf = append(s.buf[:0], rest...)
			return true, nil
		}
		if s.eof {
			if len(s.buf) > 0 {
				if _, err := w.Write(s.buf); err != nil {
					return false, err
				}
				s.buf = s.buf[:0]
			}
			return false, nil
		}
		if len(s.buf) > keep {
			n := len(s.buf) - keep
			if _, err := w.Write(s.buf[:n]); err != nil {
				return false, err
			}
			copy(s.buf, s.buf[n:])
			s.buf = s.buf[:keep]
		}
		n, err := s.br.Read(s.readBuf)
		if n > 0 {
			s.buf = append(s.buf, s.readBuf[:n]...)
		}
		if err == io.EOF {
			s.eof = true
			continue
		}
		if err != nil {
			return false, err
		}
	}
}
