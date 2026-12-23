package main

// Worker-process input cache lifecycle: flag/env configuration, opening the
// cache, building reports, and the cache-aware exec plumbing.

import (
	"flag"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"time"

	cachepkg "sandman/internal/cache"
	"sandman/internal/execution"
)

// workerCacheFlags registers the worker's cache flags with environment
// defaults. Caching is disabled unless a cache directory is configured.
func workerCacheFlags(fs *flag.FlagSet) (dir *string, maxBytes *int64, maxAge *time.Duration, err error) {
	defBytes := cachepkg.DefaultMaxBytes
	if v := os.Getenv("SANDMAN_WORKER_CACHE_MAX_BYTES"); v != "" {
		n, perr := strconv.ParseInt(v, 10, 64)
		if perr != nil || n < 0 {
			return nil, nil, nil, fmt.Errorf("SANDMAN_WORKER_CACHE_MAX_BYTES must be a non-negative integer")
		}
		defBytes = n
	}
	var defAge time.Duration
	if v := os.Getenv("SANDMAN_WORKER_CACHE_MAX_AGE"); v != "" {
		d, perr := time.ParseDuration(v)
		if perr != nil || d < 0 {
			return nil, nil, nil, fmt.Errorf("SANDMAN_WORKER_CACHE_MAX_AGE must be a non-negative duration")
		}
		defAge = d
	}
	dir = fs.String("cache-dir", os.Getenv("SANDMAN_WORKER_CACHE_DIR"), "local content-addressed input cache directory (default $SANDMAN_WORKER_CACHE_DIR; empty disables caching)")
	maxBytes = fs.Int64("cache-max-bytes", defBytes, "worker input cache size limit in bytes (default $SANDMAN_WORKER_CACHE_MAX_BYTES or 1 GiB)")
	maxAge = fs.Duration("cache-max-age", defAge, "evict cached inputs older than this duration (default $SANDMAN_WORKER_CACHE_MAX_AGE; 0 = no age limit)")
	return dir, maxBytes, maxAge, nil
}

// openWorkerCache opens the configured cache, returning (nil, nil) when no
// directory is configured (cache disabled, historical behavior).
func openWorkerCache(dir string, maxBytes int64, maxAge time.Duration) (*cachepkg.Cache, error) {
	if dir == "" {
		return nil, nil
	}
	return cachepkg.Open(cachepkg.Config{Dir: dir, MaxBytes: maxBytes, MaxAge: maxAge})
}

// cacheReportFrom builds the path-free report the worker advertises to the
// control plane.
func cacheReportFrom(c *cachepkg.Cache) hostCacheReport {
	if c == nil {
		return hostCacheReport{Enabled: false}
	}
	st := c.Stats()
	return hostCacheReport{
		Enabled:      true,
		Digests:      c.Digests(),
		Hits:         st.Hits,
		Misses:       st.Misses,
		BytesSaved:   st.BytesSaved,
		Evictions:    st.Evictions,
		EvictedBytes: st.EvictedBytes,
		Corruptions:  st.Corruptions,
		Entries:      st.Entries,
		Bytes:        st.Bytes,
		MaxBytes:     st.MaxBytes,
	}
}

// runExecWithCache executes one datum attempt using cache for input
// materialization (nil cache preserves historical behavior).
func runExecWithCache(nodeName string, req execution.ExecRequest, c *cachepkg.Cache) execution.ExecResult {
	return runExecToWithCache(nodeName, req, nil, c)
}

// workerExecHandlerWithCache serves POST /exec with an optional input
// cache. A nil cache behaves exactly like workerExecHandler's historical
// path.
func workerExecHandlerWithCache(nodeName, token string, c *cachepkg.Cache) http.HandlerFunc {
	return workerExecHandlerImpl(nodeName, token, c)
}
