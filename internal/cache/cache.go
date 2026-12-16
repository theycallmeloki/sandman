// Package cache implements a worker-side content-addressed input cache.
//
// Cached entries are rebuildable derived state: the control plane may use
// them as replacement for re-shipping input bytes only when the worker has
// advertised the digest, and a worker never serves an entry without
// re-verifying its content against the requested SHA-256 digest. A
// corrupted entry is treated as a miss and removed; it is never proof of
// correctness. Entries are written atomically (unique temp file in the same
// directory, then rename), so concurrent writers cannot corrupt a stored
// object, and eviction is deterministic under the configured byte and age
// limits (least-recently-used by last-use timestamp, then digest order).
package cache

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"
)

// DefaultMaxBytes is the size limit used when Config.MaxBytes is zero.
const DefaultMaxBytes int64 = 1 << 30

// Config configures a worker input cache.
type Config struct {
	// Dir is the cache's local directory. An empty Dir means disabled; the
	// caller owns deciding not to construct a Cache at all.
	Dir string
	// MaxBytes bounds the total stored object bytes. Zero selects
	// DefaultMaxBytes; negative is invalid.
	MaxBytes int64
	// MaxAge evicts entries whose last use is older than this duration.
	// Zero disables age eviction; negative is invalid.
	MaxAge time.Duration
	// Now is an optional clock used for last-use timestamps and age
	// checks. Nil uses time.Now.
	Now func() time.Time
}

// Stats is a snapshot of cache counters and current occupancy. It carries
// no labels, paths, or digests.
type Stats struct {
	Hits          uint64
	Misses        uint64
	BytesSaved    uint64
	Evictions     uint64
	EvictedBytes  uint64
	Corruptions   uint64
	Entries       int
	Bytes         int64
	MaxBytes      int64
	MaxAgeSeconds float64
}

// ErrDigestMismatch reports that data supplied for a digest did not hash to
// that digest.
var ErrDigestMismatch = errors.New("cache: content digest mismatch")

// Digest returns the lowercase hex SHA-256 of data.
func Digest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// ValidDigest reports whether s is a lowercase hex SHA-256 digest.
func ValidDigest(s string) bool {
	if len(s) != sha256.Size*2 {
		return false
	}
	for i := range len(s) {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// Cache is a content-addressed object store. It is safe for concurrent use
// by multiple goroutines and, because writes are atomic renames and reads
// verify content, by multiple processes sharing Dir.
type Cache struct {
	dir      string
	objects  string
	maxBytes int64
	maxAge   time.Duration
	now      func() time.Time

	mu    sync.Mutex
	sizes map[string]int64
	stats counters
}

type counters struct {
	hits         uint64
	misses       uint64
	bytesSaved   uint64
	evictions    uint64
	evictedBytes uint64
	corruptions  uint64
}

// Open prepares a cache at cfg.Dir, creating its directory if needed and
// enforcing the configured limits over any pre-existing entries.
func Open(cfg Config) (*Cache, error) {
	if cfg.Dir == "" {
		return nil, errors.New("cache: directory is required")
	}
	if cfg.MaxBytes < 0 {
		return nil, errors.New("cache: max bytes must not be negative")
	}
	if cfg.MaxAge < 0 {
		return nil, errors.New("cache: max age must not be negative")
	}
	maxBytes := cfg.MaxBytes
	if maxBytes == 0 {
		maxBytes = DefaultMaxBytes
	}
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	objects := filepath.Join(cfg.Dir, "objects")
	if err := os.MkdirAll(objects, 0o700); err != nil {
		return nil, fmt.Errorf("cache: create objects directory: %w", err)
	}
	c := &Cache{
		dir:      cfg.Dir,
		objects:  objects,
		maxBytes: maxBytes,
		maxAge:   cfg.MaxAge,
		now:      now,
		sizes:    map[string]int64{},
	}
	c.mu.Lock()
	c.loadLocked()
	c.pruneLocked(c.now())
	c.mu.Unlock()
	return c, nil
}

// loadLocked scans the objects directory for valid digest-named files.
// Temp files and names that are not valid digests are left alone except
// old temp files from an interrupted write, which are removed best-effort.
func (c *Cache) loadLocked() {
	entries, err := os.ReadDir(c.objects)
	if err != nil {
		return
	}
	cutoff := c.now().Add(-time.Hour)
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		path := filepath.Join(c.objects, name)
		if len(name) > 5 && name[:5] == ".tmp-" {
			if info, err := e.Info(); err == nil && info.ModTime().Before(cutoff) {
				os.Remove(path)
			}
			continue
		}
		if !ValidDigest(name) {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		c.sizes[name] = info.Size()
	}
}

// path returns the object path for a validated digest.
func (c *Cache) path(digest string) string {
	return filepath.Join(c.objects, digest)
}

// Put stores data under digest after verifying that data hashes to it. It
// returns true when the entry remains cached after enforcing the limits.
// Concurrent writers of the same digest write identical content to unique
// temp files and atomically rename, so neither can tear the other's entry.
func (c *Cache) Put(digest string, data []byte) (bool, error) {
	if !ValidDigest(digest) {
		return false, fmt.Errorf("cache: invalid digest %q", digest)
	}
	if Digest(data) != digest {
		return false, ErrDigestMismatch
	}
	if int64(len(data)) > c.maxBytes {
		// Larger than the cache can ever hold: storing it would immediately
		// evict everything and then itself. Treat as uncacheable.
		c.mu.Lock()
		c.stats.evictions++
		c.stats.evictedBytes += uint64(len(data))
		c.mu.Unlock()
		return false, nil
	}
	tmp, err := os.CreateTemp(c.objects, ".tmp-*")
	if err != nil {
		return false, fmt.Errorf("cache: create temp: %w", err)
	}
	tmpName := tmp.Name()
	cleanup := func() {
		tmp.Close()
		os.Remove(tmpName)
	}
	if err := tmp.Chmod(0o600); err != nil {
		cleanup()
		return false, fmt.Errorf("cache: chmod temp: %w", err)
	}
	if _, err := tmp.Write(data); err != nil {
		cleanup()
		return false, fmt.Errorf("cache: write temp: %w", err)
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpName)
		return false, fmt.Errorf("cache: close temp: %w", err)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	// Serialize the (atomic) rename and pruning in this process; another
	// process may replace the same path with identical bytes concurrently.
	if err := os.Rename(tmpName, c.path(digest)); err != nil {
		os.Remove(tmpName)
		return false, fmt.Errorf("cache: replace object: %w", err)
	}
	now := c.now()
	_ = os.Chtimes(c.path(digest), now, now)
	c.sizes[digest] = int64(len(data))
	c.pruneLocked(now)
	_, kept := c.sizes[digest]
	return kept, nil
}

// Get returns the verified content for digest. It reads the object,
// recomputes its SHA-256, and only returns content whose digest matches.
// A missing, unreadable, expired, or corrupted entry is a miss; a
// corrupted entry is removed and counted. On a hit the entry's last-use
// timestamp is refreshed for LRU eviction.
func (c *Cache) Get(digest string) ([]byte, bool) {
	if !ValidDigest(digest) {
		c.mu.Lock()
		c.stats.misses++
		c.mu.Unlock()
		return nil, false
	}
	path := c.path(digest)
	info, err := os.Stat(path)
	if err != nil {
		c.mu.Lock()
		c.stats.misses++
		c.mu.Unlock()
		return nil, false
	}
	now := c.now()
	if c.maxAge > 0 && now.Sub(info.ModTime()) > c.maxAge {
		c.removeExpired(digest, info.Size())
		return nil, false
	}
	data, err := os.ReadFile(path)
	if err != nil {
		c.mu.Lock()
		c.stats.misses++
		c.mu.Unlock()
		return nil, false
	}
	if Digest(data) != digest {
		c.mu.Lock()
		c.stats.corruptions++
		c.stats.misses++
		delete(c.sizes, digest)
		os.Remove(path)
		c.mu.Unlock()
		return nil, false
	}
	c.mu.Lock()
	// Refresh last use only if the entry is still present: a concurrent
	// eviction may have removed it, and re-creating an mtime would lie
	// about occupancy.
	if _, ok := c.sizes[digest]; ok {
		_ = os.Chtimes(path, now, now)
		c.sizes[digest] = int64(len(data))
	}
	c.stats.hits++
	c.stats.bytesSaved += uint64(len(data))
	c.mu.Unlock()
	return data, true
}

// removeExpired removes an age-expired entry and records the eviction.
func (c *Cache) removeExpired(digest string, size int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.sizes, digest)
	if err := os.Remove(c.path(digest)); err == nil {
		c.stats.evictions++
		if size > 0 {
			c.stats.evictedBytes += uint64(size)
		}
	}
	c.stats.misses++
}

// Contains reports whether a valid digest is currently tracked. It does
// not verify content: callers that act on the content use Get, which
// verifies the digest. It is intended for advertising what the cache
// holds and for scheduler affinity hints.
func (c *Cache) Contains(digest string) bool {
	if !ValidDigest(digest) {
		return false
	}
	c.mu.Lock()
	_, ok := c.sizes[digest]
	c.mu.Unlock()
	return ok
}

// Digests returns the tracked digests in deterministic sorted order.
func (c *Cache) Digests() []string {
	c.mu.Lock()
	out := make([]string, 0, len(c.sizes))
	for d := range c.sizes {
		out = append(out, d)
	}
	c.mu.Unlock()
	sort.Strings(out)
	return out
}

// Prune enforces the configured byte and age limits now and returns the
// number of entries evicted by this call.
func (c *Cache) Prune() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.pruneLocked(c.now())
}

// pruneLocked removes age-expired entries and then least-recently-used
// entries until the total size fits MaxBytes. Ordering is by last-use time
// then digest, so eviction is deterministic when timestamps tie.
func (c *Cache) pruneLocked(now time.Time) int {
	type entry struct {
		digest string
		size   int64
		used   time.Time
	}
	entries, err := os.ReadDir(c.objects)
	if err != nil {
		return 0
	}
	var list []entry
	var total int64
	seen := map[string]bool{}
	for _, e := range entries {
		if e.IsDir() || !ValidDigest(e.Name()) {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		seen[e.Name()] = true
		c.sizes[e.Name()] = info.Size()
		list = append(list, entry{digest: e.Name(), size: info.Size(), used: info.ModTime()})
		total += info.Size()
	}
	for d := range c.sizes {
		if !seen[d] {
			delete(c.sizes, d)
		}
	}
	sort.Slice(list, func(i, j int) bool {
		if !list[i].used.Equal(list[j].used) {
			return list[i].used.Before(list[j].used)
		}
		return list[i].digest < list[j].digest
	})
	evicted := 0
	for _, en := range list {
		expired := c.maxAge > 0 && now.Sub(en.used) > c.maxAge
		over := total > c.maxBytes
		if !expired && !over {
			break
		}
		if err := os.Remove(c.path(en.digest)); err != nil && !os.IsNotExist(err) {
			continue
		}
		delete(c.sizes, en.digest)
		total -= en.size
		evicted++
		c.stats.evictions++
		if en.size > 0 {
			c.stats.evictedBytes += uint64(en.size)
		}
	}
	return evicted
}

// Stats returns a snapshot of counters and occupancy.
func (c *Cache) Stats() Stats {
	c.mu.Lock()
	defer c.mu.Unlock()
	var total int64
	for _, sz := range c.sizes {
		total += sz
	}
	return Stats{
		Hits:          c.stats.hits,
		Misses:        c.stats.misses,
		BytesSaved:    c.stats.bytesSaved,
		Evictions:     c.stats.evictions,
		EvictedBytes:  c.stats.evictedBytes,
		Corruptions:   c.stats.corruptions,
		Entries:       len(c.sizes),
		Bytes:         total,
		MaxBytes:      c.maxBytes,
		MaxAgeSeconds: c.maxAge.Seconds(),
	}
}
