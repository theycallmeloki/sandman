package cache

// Bounded-memory streaming object I/O for the worker input cache.
//
// Cache objects are large inputs: callers copy them to worker scratch or
// store them from an already-materialized file. These methods never hold a
// whole object in memory: every transfer uses a fixed 64 KiB buffer,
// computes SHA-256 and the exact byte count incrementally, writes/stages to
// a unique temporary file, and publishes through an atomic rename. A
// corrupted or truncated object is treated as a miss, removed, and counted
// exactly like the buffered Get/Put paths.

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
)

// streamBufferSize bounds every cache copy buffer. Memory use is constant
// regardless of object size.
const streamBufferSize = 64 * 1024

// ErrOutputWrite reports a failure writing the verified object to the
// caller's destination (distinct from a missing or corrupt cache entry).
var ErrOutputWrite = errors.New("cache: write destination failed")

// PutReader streams r into the cache under digest, computing the digest and
// byte count incrementally. It returns true when the entry remains cached
// after enforcing limits. Content that does not hash to digest fails with
// ErrDigestMismatch and stores nothing; content larger than the configured
// MaxBytes is uncacheable (false, nil) and counted as an eviction like Put.
func (c *Cache) PutReader(digest string, r io.Reader) (bool, error) {
	if !ValidDigest(digest) {
		return false, fmt.Errorf("cache: invalid digest %q", digest)
	}
	tmp, err := os.CreateTemp(c.objects, ".tmp-*")
	if err != nil {
		return false, fmt.Errorf("cache: create temp: %w", err)
	}
	tmpName := tmp.Name()
	cleanup := func() {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
	}
	if err := tmp.Chmod(0o600); err != nil {
		cleanup()
		return false, fmt.Errorf("cache: chmod temp: %w", err)
	}
	h := sha256.New()
	buf := make([]byte, streamBufferSize)
	var total int64
	// Once the stream exceeds MaxBytes it can never be retained: stop
	// writing to disk but keep hashing so digest mismatches still surface.
	overflow := false
	for {
		n, rerr := r.Read(buf)
		if n > 0 {
			if _, werr := h.Write(buf[:n]); werr != nil {
				cleanup()
				return false, fmt.Errorf("cache: hash temp: %w", werr)
			}
			total += int64(n)
			if !overflow {
				if total > c.maxBytes {
					overflow = true
					_ = tmp.Close()
					_ = os.Remove(tmpName)
				} else if _, werr := tmp.Write(buf[:n]); werr != nil {
					cleanup()
					return false, fmt.Errorf("cache: write temp: %w", werr)
				}
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			cleanup()
			return false, fmt.Errorf("cache: read temp: %w", rerr)
		}
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != digest {
		cleanup()
		return false, ErrDigestMismatch
	}
	if overflow {
		c.mu.Lock()
		c.stats.evictions++
		c.stats.evictedBytes += uint64(total)
		c.mu.Unlock()
		return false, nil
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return false, fmt.Errorf("cache: close temp: %w", err)
	}
	return c.publishTemp(digest, tmpName, total)
}

// PutFile streams an existing file into the cache under digest. The file is
// read once with a bounded buffer and verified incrementally; the cache
// object is published atomically. The caller may keep or remove srcPath.
func (c *Cache) PutFile(digest, srcPath string) (bool, error) {
	if !ValidDigest(digest) {
		return false, fmt.Errorf("cache: invalid digest %q", digest)
	}
	f, err := os.Open(srcPath)
	if err != nil {
		return false, fmt.Errorf("cache: open source: %w", err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return false, fmt.Errorf("cache: stat source: %w", err)
	}
	if info.Size() > c.maxBytes {
		// Larger than the cache can ever hold: verify the stream still
		// matches the digest (same contract as Put) without staging a
		// second copy on disk, then record the uncacheable object.
		h := sha256.New()
		buf := make([]byte, streamBufferSize)
		n, err := io.CopyBuffer(h, f, buf)
		if err != nil {
			return false, fmt.Errorf("cache: read source: %w", err)
		}
		if hex.EncodeToString(h.Sum(nil)) != digest {
			return false, ErrDigestMismatch
		}
		c.mu.Lock()
		c.stats.evictions++
		c.stats.evictedBytes += uint64(n)
		c.mu.Unlock()
		return false, nil
	}
	return c.PutReader(digest, f)
}

// publishTemp closes the completed temp file and atomically moves it to its
// digest path, updating occupancy and pruning. The temp file is removed on
// any failure.
func (c *Cache) publishTemp(digest, tmpName string, size int64) (bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := os.Rename(tmpName, c.path(digest)); err != nil {
		_ = os.Remove(tmpName)
		return false, fmt.Errorf("cache: replace object: %w", err)
	}
	now := c.now()
	_ = os.Chtimes(c.path(digest), now, now)
	c.sizes[digest] = size
	c.pruneLocked(now)
	_, kept := c.sizes[digest]
	return kept, nil
}

// CopyVerified streams the cached object for digest into w while
// recomputing its SHA-256 and byte count. It returns (n, true, nil) only
// after the full object hashes to digest; a missing, expired, or corrupted
// entry is a miss (false) and a corrupted entry is removed and counted. If
// writing to w fails, the returned error wraps ErrOutputWrite and the
// caller must discard any partially written destination. A miss may also
// have written bytes to w before the digest check failed; callers stream to
// a temporary file and remove it on !ok.
func (c *Cache) CopyVerified(digest string, w io.Writer) (int64, bool, error) {
	if !ValidDigest(digest) {
		c.mu.Lock()
		c.stats.misses++
		c.mu.Unlock()
		return 0, false, nil
	}
	path := c.path(digest)
	info, err := os.Stat(path)
	if err != nil {
		c.mu.Lock()
		c.stats.misses++
		c.mu.Unlock()
		return 0, false, nil
	}
	now := c.now()
	if c.maxAge > 0 && now.Sub(info.ModTime()) > c.maxAge {
		c.removeExpired(digest, info.Size())
		return 0, false, nil
	}
	f, err := os.Open(path)
	if err != nil {
		c.mu.Lock()
		c.stats.misses++
		c.mu.Unlock()
		return 0, false, nil
	}
	defer f.Close()
	h := sha256.New()
	buf := make([]byte, streamBufferSize)
	var n int64
	for {
		nr, rerr := f.Read(buf)
		if nr > 0 {
			chunk := buf[:nr]
			if _, werr := h.Write(chunk); werr != nil {
				return 0, false, fmt.Errorf("%w: %v", ErrOutputWrite, werr)
			}
			if _, werr := w.Write(chunk); werr != nil {
				return 0, false, fmt.Errorf("%w: %v", ErrOutputWrite, werr)
			}
			n += int64(nr)
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			// A read failure on the cache object is a miss, matching Get.
			c.mu.Lock()
			c.stats.misses++
			c.mu.Unlock()
			return 0, false, nil
		}
	}
	if hex.EncodeToString(h.Sum(nil)) != digest {
		c.mu.Lock()
		c.stats.corruptions++
		c.stats.misses++
		delete(c.sizes, digest)
		_ = os.Remove(path)
		c.mu.Unlock()
		return 0, false, nil
	}
	c.mu.Lock()
	if _, ok := c.sizes[digest]; ok {
		_ = os.Chtimes(path, now, now)
		c.sizes[digest] = n
	}
	c.stats.hits++
	c.stats.bytesSaved += uint64(n)
	c.mu.Unlock()
	return n, true, nil
}

// GetTo streams a verified cache object into w. It is CopyVerified with a
// success-only helper signature for callers that do not distinguish output
// errors; see CopyVerified for the full contract.
func (c *Cache) GetTo(digest string, w io.Writer) (int64, bool) {
	n, ok, err := c.CopyVerified(digest, w)
	if err != nil {
		return 0, false
	}
	return n, ok
}
