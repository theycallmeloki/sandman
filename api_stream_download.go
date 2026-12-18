package main

// Bounded-memory download paths for large stored files and worker inputs.
//
// GET /api/v1/commits/{id}/files/{path...} no longer reads the resolved file
// into a []byte before writing the response: it resolves the view entry's
// ordered CAS blob parts, sniffs the leading bytes for Content-Type, sets
// Content-Length, and streams every part with a fixed 64 KiB buffer.
// Workers stream input blobs from GET /api/v1/objects/{sha}, which serves
// one content-addressed CAS object with the same bounded buffer. Both paths
// preserve the existing JSON error shape for failures discovered before the
// response starts.
//
// Route registration (shared api.go):
//   d.registerWorkerInputRoutes(mux)

import (
	"io"
	"net/http"
	"os"
	"strconv"

	cachepkg "sandman/internal/cache"
	"sandman/internal/store"
)

const downloadStreamBufferSize = 64 * 1024

// registerWorkerInputRoutes registers the control plane's CAS object
// download endpoint used by streaming workers.
func (d *daemon) registerWorkerInputRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/objects/{sha}", d.instrument("objects.get", hErr(d.getObjectH)))
}

// getObjectH streams one stored CAS blob by lowercase hex SHA-256. The
// object name is validated as a digest before path construction; missing
// or malformed names answer the standard JSON not-found error and no bytes
// are ever read into memory as a whole.
func (d *daemon) getObjectH(w http.ResponseWriter, r *http.Request) error {
	if !workerTokenOK(r, d.workerToken) {
		rejectWorkerToken(w)
		return nil
	}
	sha := r.PathValue("sha")
	if !cachepkg.ValidDigest(sha) {
		return notFound("object %q not found", sha)
	}
	f, err := os.Open(d.store.ObjectPath(sha))
	if err != nil {
		if os.IsNotExist(err) {
			return notFound("object %q not found", sha)
		}
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return notFound("object %q not found", sha)
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Length", strconv.FormatInt(info.Size(), 10))
	w.Header().Set("X-Content-SHA256", sha)
	w.Header().Set("ETag", `"`+sha+`"`)
	// Once response headers are sent, a write/read error can no longer be
	// reported as JSON without corrupting the body; the peer detects the
	// short body via Content-Length and the worker verifies size/digest.
	_, _ = io.CopyBuffer(w, f, make([]byte, downloadStreamBufferSize))
	return nil
}

// effectiveViewSHAs returns the ordered blob digests composing a resolved
// view entry's content: every contribution after the last overwrite.
func effectiveViewSHAs(parts []store.ViewPart) []string {
	start := 0
	for i, p := range parts {
		if p.Overwrite {
			start = i
		}
	}
	if start >= len(parts) {
		return nil
	}
	shas := make([]string, 0, len(parts)-start)
	for _, p := range parts[start:] {
		shas = append(shas, p.SHA)
	}
	return shas
}

// objectPartsReader concatenates stored CAS objects on demand with one open
// file descriptor at a time.
type objectPartsReader struct {
	store *store.Store
	shas  []string
	idx   int
	f     *os.File
}

func (r *objectPartsReader) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	for {
		if r.f == nil {
			if r.idx >= len(r.shas) {
				return 0, io.EOF
			}
			f, err := os.Open(r.store.ObjectPath(r.shas[r.idx]))
			if err != nil {
				return 0, err
			}
			r.idx++
			r.f = f
		}
		n, err := r.f.Read(p)
		if n > 0 {
			if err == io.EOF {
				_ = r.f.Close()
				r.f = nil
				return n, nil
			}
			return n, err
		}
		if err == io.EOF {
			_ = r.f.Close()
			r.f = nil
			continue
		}
		if err != nil {
			_ = r.f.Close()
			r.f = nil
			return 0, err
		}
	}
}

func (r *objectPartsReader) Close() error {
	if r.f != nil {
		err := r.f.Close()
		r.f = nil
		return err
	}
	return nil
}

// serveViewEntryStream writes one resolved view entry's bytes to w with a
// bounded buffer. Content-Type is detected from the first (up to 512) bytes
// exactly as before, and Content-Length is the sum of the stored part sizes.
// All parts are stat-tested before headers so a missing blob is still a
// normal error response.
func serveViewEntryStream(w http.ResponseWriter, st *store.Store, entry store.ViewEntry) error {
	shas := effectiveViewSHAs(entry.Parts())
	var total int64
	for _, sha := range shas {
		info, err := os.Stat(st.ObjectPath(sha))
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return notFound("file content %q not found", sha)
		}
		total += info.Size()
	}
	var reader *objectPartsReader
	if len(shas) > 0 {
		reader = &objectPartsReader{store: st, shas: shas}
		defer func() { _ = reader.Close() }()
	}
	head := make([]byte, 512)
	var hn int
	if reader != nil {
		n, err := io.ReadFull(reader, head)
		if err != nil && err != io.EOF && err != io.ErrUnexpectedEOF {
			return err
		}
		hn = n
	}
	// Content type is detected from the bytes, not a stored label.
	w.Header().Set("Content-Type", http.DetectContentType(head[:hn]))
	w.Header().Set("Content-Length", strconv.FormatInt(total, 10))
	if hn > 0 {
		if _, err := w.Write(head[:hn]); err != nil {
			return nil
		}
	}
	if reader != nil {
		buf := make([]byte, downloadStreamBufferSize)
		if _, err := io.CopyBuffer(w, reader, buf); err != nil {
			// Headers/body already started; a partial response is detected
			// by Content-Length and must not be followed by JSON error bytes.
			return nil
		}
	}
	return nil
}
