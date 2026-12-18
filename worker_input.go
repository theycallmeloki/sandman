package main

// Streaming input materialization for remote workers.
//
// The wire contract is additive: a shipFile still carries inline Data for
// older workers/control planes, while capable workers receive an ordered
// list of content-addressed blob parts (and the expected full size/digest)
// and stream each part from the control plane's object endpoint. The worker
// writes to a unique temp file in the destination directory while
// incrementally hashing and counting bytes, verifies part/full size and
// digest, optionally stores the verified file in the input cache, then
// publishes it with an atomic rename. Any error, truncation, or digest
// mismatch removes the temp file and never leaves a partial final input.
//
// Memory use is bounded by a fixed 64 KiB copy buffer regardless of input
// size; no complete input is held in a byte slice or JSON/base64 payload.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	cachepkg "sandman/internal/cache"
)

const inputStreamBufferSize = 64 * 1024

// shipPart identifies one stored content-addressed blob contributing bytes
// to a shipped file, in concatenation order. Size is the blob's exact byte
// count when known (0 for an empty blob).
type shipPart struct {
	Digest string `json:"digest"`
	Size   int64  `json:"size,omitempty"`
}

// partFetcher streams one stored blob (identified by lowercase hex SHA-256)
// to w. Implementations must return an error on a non-200 response,
// transport failure, or read failure; the caller verifies size and digest.
type partFetcher interface {
	fetchPart(ctx context.Context, digest string, w io.Writer) error
}

// inputDownloader fetches CAS objects from the control plane over HTTP with
// the worker's configured control-plane credentials and shared worker token.
type inputDownloader struct {
	base        string
	auth        authConfig
	workerToken string
	client      *http.Client
}

// newInputDownloader builds the downloader for a worker configured with
// control as its control-plane base URL. An empty control URL disables
// streaming downloads (the worker then accepts only legacy inline data or
// cache references).
func newInputDownloader(control string, auth authConfig, workerToken string) *inputDownloader {
	control = strings.TrimRight(strings.TrimSpace(control), "/")
	if control == "" {
		return nil
	}
	return &inputDownloader{
		base:        control,
		auth:        auth,
		workerToken: workerToken,
		client:      &http.Client{},
	}
}

// fetchPart GETs /api/v1/objects/<digest> and copies the body into w with a
// bounded buffer. The daemon validates the digest name; the worker still
// verifies the full file digest and exact byte counts before publishing.
func (d *inputDownloader) fetchPart(ctx context.Context, digest string, w io.Writer) error {
	if d == nil || d.base == "" {
		return errors.New("streaming input requires a control-plane download source")
	}
	if !cachepkg.ValidDigest(digest) {
		return fmt.Errorf("invalid input part digest %q", digest)
	}
	u := d.base + "/api/v1/objects/" + url.PathEscape(digest)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return err
	}
	d.auth.apply(req)
	applyWorkerToken(req, d.workerToken)
	resp, err := d.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("input part %s: status %d: %s", digest, resp.StatusCode, strings.TrimSpace(string(b)))
	}
	buf := make([]byte, inputStreamBufferSize)
	n, err := io.CopyBuffer(w, resp.Body, buf)
	if err != nil {
		return fmt.Errorf("input part %s: %w", digest, err)
	}
	if resp.ContentLength >= 0 && n != resp.ContentLength {
		return fmt.Errorf("input part %s: truncated response: got %d of %d bytes", digest, n, resp.ContentLength)
	}
	return nil
}

// hashCountWriter hashes and counts only the bytes actually accepted by the
// destination file.
type hashCountWriter struct {
	w io.Writer
	h hash.Hash
	n int64
}

func (c *hashCountWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	if n > 0 {
		_, _ = c.h.Write(p[:n])
		c.n += int64(n)
	}
	return n, err
}

// materializeOptions carries the worker-local pieces of input
// materialization: an optional cache, an optional streaming downloader, and
// the worker identity used only in best-effort cache diagnostics.
type materializeOptions struct {
	ctx      context.Context
	cache    *cachepkg.Cache
	fetcher  partFetcher
	nodeName string
}

// materializeShippedFile writes one shipped input to dst atomically. It
// returns missing=true when a CacheRef cannot be satisfied from the local
// cache (missing, expired, or corrupted/removed); the caller reports the
// digest as missing so the control plane can re-ship the full bytes. Every
// other failure (download error, truncation, size/digest mismatch, local
// write error) returns an error and leaves no destination or temp file.
func materializeShippedFile(dst string, f shipFile, opts materializeOptions) (missing bool, err error) {
	ctx := opts.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return false, err
	}
	if f.CacheRef {
		if f.Digest == "" {
			return false, errors.New("cache reference without digest")
		}
		if opts.cache == nil {
			return true, nil
		}
		return materializeFromCache(dst, f, opts)
	}
	return materializeFromContent(ctx, dst, f, opts)
}

// materializeFromCache copies a verified cache entry to a temp file in
// dst's directory, then atomically publishes it. A cache miss (including a
// corrupt entry that CopyVerified removed) creates no destination.
func materializeFromCache(dst string, f shipFile, opts materializeOptions) (bool, error) {
	dir := filepath.Dir(dst)
	tmp, err := os.CreateTemp(dir, ".sandman-input-*")
	if err != nil {
		return false, err
	}
	tmpName := tmp.Name()
	cleanup := func() {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
	}
	n, ok, cerr := opts.cache.CopyVerified(f.Digest, tmp)
	if cerr != nil {
		cleanup()
		return false, cerr
	}
	if !ok {
		cleanup()
		return true, nil
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return false, err
	}
	if f.Size > 0 && n != f.Size {
		_ = os.Remove(tmpName)
		return false, fmt.Errorf("input size mismatch: got %d bytes, want %d", n, f.Size)
	}
	if err := os.Chmod(tmpName, 0o644); err != nil {
		_ = os.Remove(tmpName)
		return false, err
	}
	if err := os.Rename(tmpName, dst); err != nil {
		_ = os.Remove(tmpName)
		return false, err
	}
	return false, nil
}

// materializeFromContent streams either the daemon-side blob parts or a
// legacy inline Data payload to a temp file while incrementally computing
// the full digest and size, verifies them, optionally caches the verified
// file, and atomically renames the temp file into place.
func materializeFromContent(ctx context.Context, dst string, f shipFile, opts materializeOptions) (bool, error) {
	useParts := len(f.Parts) > 0
	if useParts && opts.fetcher == nil {
		return false, errors.New("streaming input requires a control-plane download source")
	}
	dir := filepath.Dir(dst)
	tmp, err := os.CreateTemp(dir, ".sandman-input-*")
	if err != nil {
		return false, err
	}
	tmpName := tmp.Name()
	cleanup := func() {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
	}
	h := sha256.New()
	cw := &hashCountWriter{w: tmp, h: h}
	buf := make([]byte, inputStreamBufferSize)
	if useParts {
		for _, part := range f.Parts {
			if !cachepkg.ValidDigest(part.Digest) {
				cleanup()
				return false, fmt.Errorf("invalid input part digest %q", part.Digest)
			}
			before := cw.n
			if err := opts.fetcher.fetchPart(ctx, part.Digest, cw); err != nil {
				cleanup()
				return false, err
			}
			if part.Size > 0 {
				if got := cw.n - before; got != part.Size {
					cleanup()
					return false, fmt.Errorf("input part %s: size mismatch: got %d bytes, want %d", part.Digest, got, part.Size)
				}
			}
		}
	} else {
		if _, err := io.CopyBuffer(cw, bytes.NewReader(f.Data), buf); err != nil {
			cleanup()
			return false, err
		}
	}
	total := cw.n
	gotDigest := hex.EncodeToString(h.Sum(nil))
	if f.Size > 0 && total != f.Size {
		cleanup()
		return false, fmt.Errorf("input size mismatch: got %d bytes, want %d", total, f.Size)
	}
	if f.Digest != "" && gotDigest != f.Digest {
		cleanup()
		return false, errors.New("input digest mismatch")
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return false, err
	}
	cacheKey := f.Digest
	if cacheKey == "" {
		cacheKey = gotDigest
	}
	if opts.cache != nil && cachepkg.ValidDigest(cacheKey) {
		// Cache contents are rebuildable derived state: a local cache
		// write failure never fails the attempt.
		if _, perr := opts.cache.PutFile(cacheKey, tmpName); perr != nil {
			fmt.Fprintf(os.Stderr, "sandman worker %s: cache store: %v\n", opts.nodeName, perr)
		}
	}
	if err := os.Chmod(tmpName, 0o644); err != nil {
		_ = os.Remove(tmpName)
		return false, err
	}
	if err := os.Rename(tmpName, dst); err != nil {
		_ = os.Remove(tmpName)
		return false, err
	}
	return false, nil
}

// materializeShippedFiles writes a list of shipped files under dir using the
// same atomic streaming path as worker datum materialization (used by
// remote services, which have no cache reference semantics).
func materializeShippedFiles(dir string, files []shipFile, opts materializeOptions) error {
	for _, f := range files {
		dst := filepath.Join(dir, filepath.FromSlash(f.Path))
		missing, err := materializeShippedFile(dst, f, opts)
		if err != nil {
			return err
		}
		if missing {
			return fmt.Errorf("input %s: cache miss without digest %q", f.Path, f.Digest)
		}
	}
	return nil
}
