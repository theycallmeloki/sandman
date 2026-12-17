package client

// Streaming and resumable uploads. The ordinary PutFileStream in client.go
// streams the request body but has no digest verification, progress
// callback, or resumable session support. This file adds the richer client
// surface without changing the existing methods: StreamUpload streams one
// request (optionally with a declared size and expected SHA-256), and the
// StartUpload/UploadChunk/CompleteUpload/AbortUpload methods plus
// PutFileResumable drive the chunked /api/v1/uploads session protocol.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// StreamUploadOptions configures StreamUpload and PutFileResumable.
type StreamUploadOptions struct {
	// Append uploads as an explicit append instead of replacing the path.
	Append bool
	// Size, when non-nil, declares the exact total payload size. The client
	// sends Content-Length and X-Content-Size, and the server rejects a
	// short or oversized body without committing anything.
	Size *int64
	// SHA256 is the optional expected lowercase hex SHA-256 of the payload.
	// The server verifies it incrementally and rejects a mismatch.
	SHA256 string
	// Progress is called as bytes are read from the source with the number
	// of bytes accepted so far and the total when known (total < 0 when
	// unknown).
	Progress func(sent, total int64)
	// UploadID optionally supplies a client-generated idempotency key for
	// resumable uploads. Retrying with the same id resumes the session.
	UploadID string
	// ChunkSize is the resumable chunk size (default 4 MiB).
	ChunkSize int64
	// KeepPartial leaves a failed resumable session available for resume
	// instead of aborting it. Ordinary single-request uploads always clean
	// up their server-side temp file on failure.
	KeepPartial bool
	// MaxRetries bounds retries of an interrupted resumable chunk (default 2).
	MaxRetries int
}

// UploadResult is the committed content identity reported by an upload.
type UploadResult struct {
	UploadID string `json:"uploadId,omitempty"`
	SHA256   string `json:"sha256,omitempty"`
	Size     int64  `json:"size"`
}

// UploadSession is the server view of a resumable upload identifier.
type UploadSession struct {
	ID        string `json:"id"`
	Commit    string `json:"commit"`
	Path      string `json:"path"`
	Received  int64  `json:"received"`
	Size      *int64 `json:"size,omitempty"`
	SHA256    string `json:"sha256,omitempty"`
	Append    bool   `json:"append,omitempty"`
	Complete  bool   `json:"complete"`
	ExpiresAt string `json:"expiresAt,omitempty"`
}

// UploadSessionOptions configures StartUpload.
type UploadSessionOptions struct {
	ID     string
	Size   *int64
	SHA256 string
	Append bool
}

type uploadProgressReader struct {
	r     io.Reader
	done  int64
	total int64
	cb    func(sent, total int64)
}

func (r *uploadProgressReader) Read(p []byte) (int, error) {
	n, err := r.r.Read(p)
	if n > 0 {
		r.done += int64(n)
		if r.cb != nil {
			r.cb(r.done, r.total)
		}
	}
	return n, err
}

func streamingHTTPClient(c *Client) *http.Client {
	hc := *c.hc
	// Large streamed bodies may legitimately outlive the default 60s JSON
	// call deadline; the request context and transport still bound stalls.
	hc.Timeout = 0
	return &hc
}

// StreamUpload streams r to the commit file route in a single bounded-memory
// request. The client never buffers the body: progress is reported as the
// transport reads from r, and the committed digest/size reported by the
// server are returned. Errors decode the standard {"error": ...} shape.
func (c *Client) StreamUpload(commitID, p string, r io.Reader, opts *StreamUploadOptions) (*UploadResult, error) {
	var o StreamUploadOptions
	if opts != nil {
		o = *opts
	}
	u := "/api/v1/commits/" + url.PathEscape(commitID) + "/files/" + url.PathEscape(p)
	if o.Append {
		u += "?append=1"
	}
	total := int64(-1)
	if o.Size != nil {
		total = *o.Size
	}
	if o.Progress != nil {
		o.Progress(0, total)
	}
	pr := &uploadProgressReader{r: r, total: total, cb: o.Progress}
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPut, c.base+u, pr)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/octet-stream")
	if o.Size != nil {
		req.ContentLength = *o.Size
		req.Header.Set("X-Content-Size", strconv.FormatInt(*o.Size, 10))
	}
	if s := strings.ToLower(strings.TrimSpace(o.SHA256)); s != "" {
		req.Header.Set("X-Content-SHA256", s)
	}
	c.setAuth(req)
	resp, err := streamingHTTPClient(c).Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, decodeError(resp.StatusCode, b)
	}
	if _, err := io.Copy(io.Discard, resp.Body); err != nil {
		return nil, err
	}
	res := &UploadResult{
		SHA256: strings.ToLower(strings.TrimSpace(resp.Header.Get("X-Content-SHA256"))),
		Size:   pr.done,
	}
	if h := strings.TrimSpace(resp.Header.Get("X-Content-Size")); h != "" {
		if n, err := strconv.ParseInt(h, 10, 64); err == nil {
			res.Size = n
		}
	}
	return res, nil
}

// StartUpload creates (or idempotently resumes) a resumable upload session.
func (c *Client) StartUpload(commitID, p string, opts UploadSessionOptions) (*UploadSession, error) {
	body := struct {
		ID     string `json:"id,omitempty"`
		Commit string `json:"commit"`
		Path   string `json:"path"`
		Size   *int64 `json:"size,omitempty"`
		SHA256 string `json:"sha256,omitempty"`
		Append bool   `json:"append,omitempty"`
	}{
		ID:     opts.ID,
		Commit: commitID,
		Path:   p,
		Size:   opts.Size,
		SHA256: strings.ToLower(strings.TrimSpace(opts.SHA256)),
		Append: opts.Append,
	}
	var out UploadSession
	if err := c.do(http.MethodPost, "/api/v1/uploads", body, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// UploadStatus fetches the current offset/state of a resumable upload.
func (c *Client) UploadStatus(id string) (*UploadSession, error) {
	var out UploadSession
	if err := c.do(http.MethodGet, "/api/v1/uploads/"+url.PathEscape(id), nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// UploadChunk appends the next chunk at offset. size >= 0 sets the chunk's
// Content-Length; a negative size streams an unknown-length chunk (chunked).
// The response is the updated session with the server's accepted offset.
func (c *Client) UploadChunk(id string, offset int64, r io.Reader, size int64) (*UploadSession, error) {
	u := "/api/v1/uploads/" + url.PathEscape(id)
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPatch, c.base+u, r)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("Upload-Offset", strconv.FormatInt(offset, 10))
	if size >= 0 {
		req.ContentLength = size
	}
	c.setAuth(req)
	resp, err := streamingHTTPClient(c).Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, decodeError(resp.StatusCode, b)
	}
	var out UploadSession
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, err
	}
	return &out, nil
}

// CompleteUpload verifies the assembled upload (declared size/digest if
// provided at session creation) and atomically commits it to the store. It
// is idempotent: repeating it after success returns the same identity.
func (c *Client) CompleteUpload(id string) (*UploadResult, error) {
	u := "/api/v1/uploads/" + url.PathEscape(id) + "/complete"
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, c.base+u, nil)
	if err != nil {
		return nil, err
	}
	c.setAuth(req)
	resp, err := streamingHTTPClient(c).Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, decodeError(resp.StatusCode, b)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	res := &UploadResult{
		UploadID: id,
		SHA256:   strings.ToLower(strings.TrimSpace(resp.Header.Get("X-Content-SHA256"))),
	}
	if h := strings.TrimSpace(resp.Header.Get("X-Content-Size")); h != "" {
		if n, err := strconv.ParseInt(h, 10, 64); err == nil {
			res.Size = n
		}
	}
	return res, nil
}

// AbortUpload cancels a resumable upload and removes its staged bytes.
func (c *Client) AbortUpload(id string) error {
	return c.do(http.MethodDelete, "/api/v1/uploads/"+url.PathEscape(id), nil, nil)
}

// PutFileResumable uploads the entire content of r using a chunked session
// with idempotent/resumable identifiers. r must be seekable so retries and
// resume can re-read from the server's accepted offset. When SHA256 or Size
// are not supplied, the client performs one bounded-memory streaming pass to
// compute them and then seeks back. Progress is reported continuously while
// chunks are read. On an unrecoverable error the session is aborted unless
// KeepPartial is set (keeping it lets a later call with the same UploadID
// resume from the server's last acknowledged offset).
func (c *Client) PutFileResumable(commitID, p string, r io.ReadSeeker, opts *StreamUploadOptions) (*UploadResult, error) {
	var o StreamUploadOptions
	if opts != nil {
		o = *opts
	}
	start, err := r.Seek(0, io.SeekCurrent)
	if err != nil {
		return nil, fmt.Errorf("seek upload source: %w", err)
	}
	sha := strings.ToLower(strings.TrimSpace(o.SHA256))
	size := int64(-1)
	if o.Size != nil {
		size = *o.Size
	}
	if sha == "" || size < 0 {
		h := sha256.New()
		buf := make([]byte, 64*1024)
		n, err := io.CopyBuffer(h, r, buf)
		if err != nil {
			return nil, fmt.Errorf("hash upload source: %w", err)
		}
		if _, err := r.Seek(start, io.SeekStart); err != nil {
			return nil, fmt.Errorf("seek upload source: %w", err)
		}
		if sha == "" {
			sha = hex.EncodeToString(h.Sum(nil))
		}
		if size < 0 {
			size = n
		} else if n != size {
			return nil, fmt.Errorf("upload source size %d does not match declared %d", n, size)
		}
	}
	chunkSize := o.ChunkSize
	if chunkSize <= 0 {
		chunkSize = 4 << 20
	}
	sz := size
	sess, err := c.StartUpload(commitID, p, UploadSessionOptions{
		ID:     o.UploadID,
		Size:   &sz,
		SHA256: sha,
		Append: o.Append,
	})
	if err != nil {
		return nil, err
	}
	if sess.Received > size {
		if !o.KeepPartial {
			_ = c.AbortUpload(sess.ID)
		}
		return nil, fmt.Errorf("upload session %s is ahead of source: %d > %d", sess.ID, sess.Received, size)
	}
	lastProgress := int64(-1)
	report := func(sent, total int64) {
		if o.Progress == nil {
			return
		}
		if sent < lastProgress {
			sent = lastProgress
		}
		lastProgress = sent
		o.Progress(sent, total)
	}
	report(sess.Received, size)
	retries := o.MaxRetries
	if retries <= 0 {
		retries = 2
	}
	for !sess.Complete && sess.Received < size {
		offset := sess.Received
		n := size - offset
		if n > chunkSize {
			n = chunkSize
		}
		var lastErr error
		for attempt := 0; attempt <= retries; attempt++ {
			if _, err := r.Seek(start+offset, io.SeekStart); err != nil {
				lastErr = err
				break
			}
			reader := io.Reader(io.LimitReader(r, n))
			if o.Progress != nil {
				reader = &uploadProgressReader{r: reader, done: offset, total: size, cb: report}
			}
			next, err := c.UploadChunk(sess.ID, offset, reader, n)
			if err == nil {
				sess = next
				lastErr = nil
				break
			}
			lastErr = err
			// A network drop can happen after the server accepted the chunk
			// but before the client saw the response: resynchronize from the
			// server's recorded offset before retrying.
			st, serr := c.UploadStatus(sess.ID)
			if serr != nil {
				break
			}
			sess = st
			if sess.Complete {
				lastErr = nil
				break
			}
			if sess.Received != offset {
				// The server advanced (or is ahead); recompute the next chunk.
				lastErr = nil
				break
			}
		}
		if lastErr != nil {
			if !o.KeepPartial {
				_ = c.AbortUpload(sess.ID)
			}
			return nil, lastErr
		}
		if sess.Complete {
			break
		}
		if sess.Received <= offset {
			if !o.KeepPartial {
				_ = c.AbortUpload(sess.ID)
			}
			return nil, fmt.Errorf("upload session %s made no progress at offset %d", sess.ID, offset)
		}
	}
	res, err := c.CompleteUpload(sess.ID)
	if err != nil {
		if !o.KeepPartial {
			_ = c.AbortUpload(sess.ID)
		}
		return nil, err
	}
	res.UploadID = sess.ID
	return res, nil
}
