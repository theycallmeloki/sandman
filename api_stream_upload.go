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
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"sandman/internal/store"
	"sandman/internal/upload"
)

const (
	// defaultMaxUploadBytes bounds a single upload without requiring the
	// payload to occupy resident memory. The ceiling is large enough for the
	// 50 GiB streaming-transfer target while remaining finite, and can be
	// tightened with SANDMAN_MAX_UPLOAD_BYTES.
	defaultMaxUploadBytes int64 = 1 << 40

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

func (d *daemon) uploadManager() *upload.Manager { return &d.runtime().uploads }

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

func setUploadHeaders(w http.ResponseWriter, meta upload.Meta) {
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
	var req upload.InitRequest
	if err := decodeBody(r, &req); err != nil {
		return fmt.Errorf("invalid request body")
	}
	id := strings.TrimSpace(req.ID)
	if id == "" {
		gen, err := upload.NewID()
		if err != nil {
			return internal("generate upload id: %v", err)
		}
		id = gen
	} else if !upload.ValidID(id) {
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
	h := mgr.Handle(id, dir)
	h.Lock()
	defer h.Unlock()
	now := time.Now().UTC()
	if h.LoadLocked() {
		meta := h.Meta()
		if h.ExpiredLocked(now) {
			h.DeleteFilesLocked()
			mgr.Remove(id)
			return notFound("upload %q not found", id)
		}
		if _, err := d.reconcileUploadCompletionLocked(h); err != nil {
			return err
		}
		sizeSame := sameSizePtr(meta.Size, req.Size)
		if meta.Complete && req.Size == nil {
			sizeSame = true // a completed session knows its materialized size
		}
		same := meta.CommitID == commit && meta.Path == req.Path &&
			sizeSame && meta.Append == req.Append
		if !meta.Complete {
			same = same && strings.EqualFold(meta.SHA256, sha)
		} else if sha != "" {
			same = same && strings.EqualFold(meta.SHA256, sha)
		}
		if !same {
			writeErr(w, http.StatusConflict, fmt.Sprintf("upload %q already exists with different parameters", id))
			return nil
		}
		setUploadHeaders(w, *meta)
		if meta.Complete && meta.SHA256 != "" && meta.Size != nil {
			setCommittedHeaders(w, meta.SHA256, *meta.Size)
		}
		writeJSON(w, meta.View())
		return nil
	}
	// New session: validate the target before accepting bytes.
	if err := d.store.CheckFileWrite(commit, req.Path); err != nil {
		mgr.Remove(id)
		return err
	}
	opID, err := upload.NewCompletionOpID()
	if err != nil {
		mgr.Remove(id)
		return internal("generate upload operation id: %v", err)
	}
	f, err := os.OpenFile(h.PartPath(), os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
	if err != nil {
		mgr.Remove(id)
		return internal("create upload part: %v", err)
	}
	if err := f.Close(); err != nil {
		mgr.Remove(id)
		return internal("create upload part: %v", err)
	}
	ts := now.Format(time.RFC3339Nano)
	h.SetMeta(upload.Meta{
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
	})
	if err := h.SaveLocked(); err != nil {
		h.DeleteFilesLocked()
		mgr.Remove(id)
		return internal("save upload metadata: %v", err)
	}
	setUploadHeaders(w, *h.Meta())
	writeCreatedJSON(w, h.Meta().View())
	return nil
}

func (d *daemon) loadUploadLocked(id string, now time.Time) (*upload.Session, error) {
	dir, err := d.uploadDir()
	if err != nil {
		return nil, err
	}
	mgr := d.uploadManager()
	h := mgr.Handle(id, dir)
	h.Lock()
	if !h.LoadLocked() {
		h.Unlock()
		mgr.Remove(id)
		return nil, notFound("upload %q not found", id)
	}
	if h.ExpiredLocked(now) {
		h.DeleteFilesLocked()
		h.Unlock()
		mgr.Remove(id)
		return nil, notFound("upload %q not found", id)
	}
	if _, err := d.reconcileUploadCompletionLocked(h); err != nil {
		h.Unlock()
		return nil, err
	}
	return h, nil
}

func validateUploadCompletionOp(meta upload.Meta, op store.CommitOperation) error {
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
// session metadata. Callers hold the session lock. The returned classification is the
// state observed before reconciliation:
//
//	never-applied  — no completion operation was prepared or applied
//	prepared       — completion intent is durable; commit op is not present
//	unacknowledged — commit op applied but session metadata was not acked
//	applied        — session metadata already acknowledged complete
func (d *daemon) reconcileUploadCompletionLocked(h *upload.Session) (string, error) {
	meta := h.Meta()
	if meta.Complete {
		return upload.CompletionApplied, nil
	}
	if meta.CompletionOpID == "" {
		return upload.CompletionNeverApplied, nil
	}
	if d.store == nil {
		if meta.CompletionPrepared {
			return upload.CompletionPrepared, nil
		}
		return upload.CompletionNeverApplied, nil
	}
	op, found, err := d.store.CommitOperationByID(meta.CommitID, meta.CompletionOpID)
	if err != nil {
		return "", internal("reconcile upload completion: %v", err)
	}
	if !found {
		if meta.CompletionPrepared {
			return upload.CompletionPrepared, nil
		}
		return upload.CompletionNeverApplied, nil
	}
	if err := validateUploadCompletionOp(*meta, op); err != nil {
		return "", internal("%v", err)
	}
	if err := h.AckCompletionLocked(op.SHA, int64(op.Size)); err != nil {
		return "", internal("save upload metadata: %v", err)
	}
	return upload.CompletionUnacknowledged, nil
}

func (d *daemon) getUploadH(w http.ResponseWriter, r *http.Request) error {
	id := r.PathValue("id")
	h, err := d.loadUploadLocked(id, time.Now().UTC())
	if err != nil {
		return err
	}
	defer h.Unlock()
	meta := h.Meta()
	setUploadHeaders(w, *meta)
	if meta.Complete && meta.SHA256 != "" {
		size := meta.Received
		if meta.Size != nil {
			size = *meta.Size
		}
		setCommittedHeaders(w, meta.SHA256, size)
	}
	if r.Method == http.MethodHead {
		w.WriteHeader(http.StatusOK)
		return nil
	}
	writeJSON(w, meta.View())
	return nil
}

func (d *daemon) uploadChunkH(w http.ResponseWriter, r *http.Request) error {
	defer r.Body.Close()
	id := r.PathValue("id")
	h, err := d.loadUploadLocked(id, time.Now().UTC())
	if err != nil {
		return err
	}
	defer h.Unlock()
	meta := h.Meta()
	if meta.Complete {
		writeErr(w, http.StatusConflict, fmt.Sprintf("upload %q is already complete", id))
		return nil
	}
	offset := meta.Received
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
	if offset != meta.Received {
		w.Header().Set("Upload-Offset", strconv.FormatInt(meta.Received, 10))
		writeErr(w, http.StatusConflict, fmt.Sprintf("upload offset mismatch: got %d, want %d", offset, meta.Received))
		return nil
	}
	limit := uploadMaxBytes() - offset
	if meta.Size != nil {
		if rem := *meta.Size - offset; rem < limit {
			limit = rem
		}
	}
	if limit < 0 {
		limit = 0
	}
	if r.ContentLength > limit {
		if meta.Size != nil && offset+r.ContentLength > *meta.Size {
			return fmt.Errorf("upload exceeds declared size %d", *meta.Size)
		}
		return fmt.Errorf("upload exceeds %d byte limit", uploadMaxBytes())
	}
	f, err := os.OpenFile(h.PartPath(), os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return internal("open upload part: %v", err)
	}
	closeF := func() { _ = f.Close() }
	info, err := f.Stat()
	if err != nil {
		closeF()
		return internal("stat upload part: %v", err)
	}
	if info.Size() != meta.Received {
		// Reconcile a torn/unacknowledged tail back to the recorded offset.
		if err := f.Truncate(meta.Received); err != nil {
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
	prev := meta.Received
	prevChunks := len(meta.Chunks)
	meta.Received = offset + n
	if n > 0 {
		meta.Chunks = append(meta.Chunks, upload.ChunkDigest{Offset: offset, Size: n, SHA256: gotChunkSHA})
	}
	meta.UpdatedAt = time.Now().UTC().Format(time.RFC3339Nano)
	if err := h.SaveLocked(); err != nil {
		// roll back the appended bytes so the recorded offset stays true
		if rf, e := os.OpenFile(h.PartPath(), os.O_RDWR, 0o644); e == nil {
			_ = rf.Truncate(prev)
			_ = rf.Close()
		}
		meta.Received = prev
		meta.Chunks = meta.Chunks[:prevChunks]
		return internal("save upload metadata: %v", err)
	}
	setUploadHeaders(w, *meta)
	writeJSON(w, meta.View())
	return nil
}

func (d *daemon) completeUploadH(w http.ResponseWriter, r *http.Request) error {
	id := r.PathValue("id")
	h, err := d.loadUploadLocked(id, time.Now().UTC())
	if err != nil {
		return err
	}
	defer h.Unlock()
	meta := h.Meta()
	if meta.Complete {
		size := meta.Received
		if meta.Size != nil {
			size = *meta.Size
		}
		setUploadHeaders(w, *meta)
		setCommittedHeaders(w, meta.SHA256, size)
		writeJSON(w, map[string]string{"ok": "true"})
		return nil
	}
	part := h.PartPath()
	overwrite := !meta.Append
	var sha string
	var size int64
	if meta.CompletionPrepared {
		if meta.CompletionOpID == "" {
			return internal("upload %q has prepared completion without an operation id", id)
		}
		sha = meta.PreparedSHA256
		size = meta.PreparedSize
		overwrite = meta.PreparedOverwrite
		if meta.Size != nil && size != *meta.Size {
			return internal("upload %q prepared size %d differs from declared %d", id, size, *meta.Size)
		}
		if meta.SHA256 != "" && !strings.EqualFold(sha, meta.SHA256) {
			return internal("upload %q prepared sha256 %s differs from declared %s", id, sha, meta.SHA256)
		}
		if _, statErr := os.Stat(part); statErr == nil {
			blob, err := d.store.StageExistingFile(part, uploadMaxBytes())
			if err != nil {
				return fmt.Errorf("verify upload: %v", err)
			}
			if blob.SHA256() != sha || blob.Size() != uint64(size) {
				return internal("prepared upload part mismatch: got %s/%d, want %s/%d", blob.SHA256(), blob.Size(), sha, size)
			}
			if err := d.store.CommitStagedPathWithOperation(meta.CommitID, meta.Path, blob, overwrite, meta.CompletionOpID); err != nil {
				return internal("commit upload: %v", err)
			}
		} else if os.IsNotExist(statErr) {
			// The part may already have moved into the CAS before a crash;
			// the prepared identity decides whether the operation can be
			// rolled forward without re-uploading.
			if err := d.store.CommitPreparedObject(meta.CommitID, meta.Path, sha, uint64(size), overwrite, meta.CompletionOpID); err != nil {
				return internal("commit prepared upload: %v", err)
			}
		} else {
			return internal("stat upload part: %v", statErr)
		}
	} else {
		if meta.Size != nil && meta.Received != *meta.Size {
			return fmt.Errorf("upload incomplete: received %d of %d bytes", meta.Received, *meta.Size)
		}
		info, err := os.Stat(part)
		if err != nil {
			return internal("stat upload part: %v", err)
		}
		if info.Size() < meta.Received {
			return fmt.Errorf("upload part truncated: %d of %d bytes", info.Size(), meta.Received)
		}
		if info.Size() > meta.Received {
			if err := os.Truncate(part, meta.Received); err != nil {
				return internal("truncate upload part: %v", err)
			}
		}
		blob, err := d.store.StageExistingFile(part, uploadMaxBytes())
		if err != nil {
			return fmt.Errorf("verify upload: %v", err)
		}
		cleanup := func() {
			d.store.Discard(blob)
			h.DeleteFilesLocked()
			d.uploadManager().Remove(id)
		}
		if meta.SHA256 != "" && !strings.EqualFold(blob.SHA256(), meta.SHA256) {
			got, want := blob.SHA256(), meta.SHA256
			cleanup()
			return fmt.Errorf("sha256 mismatch: got %s, want %s", got, want)
		}
		if meta.Size != nil && blob.Size() != uint64(*meta.Size) {
			got, want := blob.Size(), *meta.Size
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
		if err := h.PrepareCompletionLocked(sha, size, overwrite); err != nil {
			return internal("save upload metadata: %v", err)
		}
		if uploadCompleteFault != nil {
			if err := uploadCompleteFault(uploadCompleteFaultPrepared); err != nil {
				return internal("prepare upload completion: %v", err)
			}
		}
		if err := d.store.CommitStagedPathWithOperation(meta.CommitID, meta.Path, blob, overwrite, meta.CompletionOpID); err != nil {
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
	if err := h.AckCompletionLocked(sha, size); err != nil {
		return internal("save upload metadata: %v", err)
	}
	setUploadHeaders(w, *h.Meta())
	setCommittedHeaders(w, sha, size)
	writeJSON(w, map[string]string{"ok": "true"})
	return nil
}

// cleanupExpiredUploads removes abandoned resumable-session metadata and
// part files older than upload.SessionTTL. It is invoked from the garbage
// collection path so abandoned staging data is reclaimed with ordinary GC.
func (d *daemon) cleanupExpiredUploads(now time.Time) int {
	dir, err := d.uploadDir()
	if err != nil {
		return 0
	}
	return d.uploadManager().CleanupExpired(dir, now)
}

func (d *daemon) deleteUploadH(w http.ResponseWriter, r *http.Request) error {
	id := r.PathValue("id")
	dir, err := d.uploadDir()
	if err != nil {
		return err
	}
	mgr := d.uploadManager()
	h := mgr.Handle(id, dir)
	h.Lock()
	defer h.Unlock()
	if !h.LoadLocked() {
		mgr.Remove(id)
		return notFound("upload %q not found", id)
	}
	h.DeleteFilesLocked()
	mgr.Remove(id)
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
