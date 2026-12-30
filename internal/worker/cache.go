package worker

import (
	"flag"
	"fmt"
	"os"
	"strconv"
	"time"

	cachepkg "sandman/internal/cache"
)

// CacheFlags registers the worker's cache flags with environment
// defaults. Caching is disabled unless a cache directory is configured.
func CacheFlags(fs *flag.FlagSet) (dir *string, maxBytes *int64, maxAge *time.Duration, err error) {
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

// OpenCache opens the configured cache, returning (nil, nil) when no
// directory is configured (cache disabled, historical behavior).
func OpenCache(dir string, maxBytes int64, maxAge time.Duration) (*cachepkg.Cache, error) {
	if dir == "" {
		return nil, nil
	}
	return cachepkg.Open(cachepkg.Config{Dir: dir, MaxBytes: maxBytes, MaxAge: maxAge})
}
