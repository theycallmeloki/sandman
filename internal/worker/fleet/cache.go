package fleet

import (
	"fmt"
	"io"
	"sort"
	"time"

	"sandman/internal/cache"
)

// CacheReport is the wire body a worker sends to advertise its cache
// state and counters. It intentionally carries no local paths.
type CacheReport struct {
	Name         string   `json:"name"`
	Enabled      bool     `json:"enabled"`
	Digests      []string `json:"digests,omitempty"`
	Hits         uint64   `json:"hits,omitempty"`
	Misses       uint64   `json:"misses,omitempty"`
	BytesSaved   uint64   `json:"bytesSaved,omitempty"`
	Evictions    uint64   `json:"evictions,omitempty"`
	EvictedBytes uint64   `json:"evictedBytes,omitempty"`
	Corruptions  uint64   `json:"corruptions,omitempty"`
	Entries      int      `json:"entries,omitempty"`
	Bytes        int64    `json:"bytes,omitempty"`
	MaxBytes     int64    `json:"maxBytes,omitempty"`
}

// CacheStats is a worker's reported cache counters and occupancy. It
// carries no host paths or content.
type CacheStats struct {
	Hits         uint64 `json:"hits,omitempty"`
	Misses       uint64 `json:"misses,omitempty"`
	BytesSaved   uint64 `json:"bytesSaved,omitempty"`
	Evictions    uint64 `json:"evictions,omitempty"`
	EvictedBytes uint64 `json:"evictedBytes,omitempty"`
	Corruptions  uint64 `json:"corruptions,omitempty"`
	Entries      int    `json:"entries,omitempty"`
	Bytes        int64  `json:"bytes,omitempty"`
	MaxBytes     int64  `json:"maxBytes,omitempty"`
}

// HasCachedDigest reports whether the host advertised holding digest.
func (h *Host) HasCachedDigest(digest string) bool {
	if !h.CacheEnabled {
		return false
	}
	if h.cacheSet != nil {
		_, ok := h.cacheSet[digest]
		return ok
	}
	for _, d := range h.CacheDigests {
		if d == digest {
			return true
		}
	}
	return false
}

// ApplyCache replaces the worker's advertised digests and counters.
// Reports are advisory and do not extend the heartbeat lifetime.
func (h *Host) ApplyCache(report CacheReport, received time.Time) {
	var digests []string
	set := map[string]struct{}{}
	if report.Enabled {
		digests = make([]string, 0, len(report.Digests))
		for _, d := range report.Digests {
			if !cache.ValidDigest(d) {
				continue
			}
			if _, dup := set[d]; dup {
				continue
			}
			set[d] = struct{}{}
			digests = append(digests, d)
		}
	}
	sort.Strings(digests)
	h.CacheEnabled = report.Enabled
	if len(digests) == 0 {
		h.CacheDigests = nil
		h.cacheSet = nil
	} else {
		h.CacheDigests = digests
		h.cacheSet = set
	}
	h.CacheStats = &CacheStats{
		Hits:         report.Hits,
		Misses:       report.Misses,
		BytesSaved:   report.BytesSaved,
		Evictions:    report.Evictions,
		EvictedBytes: report.EvictedBytes,
		Corruptions:  report.Corruptions,
		Entries:      report.Entries,
		Bytes:        report.Bytes,
		MaxBytes:     report.MaxBytes,
	}
	// The control plane stamps receipt time so placement can distinguish a
	// fresh cache report from a stale one without trusting a worker clock.
	h.CacheReportedAt = received.UTC().Format(time.RFC3339Nano)

}

// CacheSummary is the fleet-wide cache aggregate for metrics,
// summed over live hosts so a vanished worker's stale counters do not
// persist forever. It has no per-host labels.
type CacheSummary struct {
	Hosts        int
	EnabledHosts int
	Entries      int64
	Bytes        int64
	Hits         uint64
	Misses       uint64
	BytesSaved   uint64
	Evictions    uint64
	EvictedBytes uint64
	Corruptions  uint64
}

func (s *CacheSummary) Add(h *Host) {
	s.Hosts++
	if !h.CacheEnabled {
		return
	}
	s.EnabledHosts++
	if st := h.CacheStats; st != nil {
		s.Entries += int64(st.Entries)
		s.Bytes += st.Bytes
		s.Hits += st.Hits
		s.Misses += st.Misses
		s.BytesSaved += st.BytesSaved
		s.Evictions += st.Evictions
		s.EvictedBytes += st.EvictedBytes
		s.Corruptions += st.Corruptions
	}

}

func (s CacheSummary) WriteMetrics(w io.Writer) {
	fmt.Fprintf(w, "# HELP sandman_worker_cache_enabled_hosts Live workers with input caching enabled.\n# TYPE sandman_worker_cache_enabled_hosts gauge\nsandman_worker_cache_enabled_hosts %d\n", s.EnabledHosts)
	fmt.Fprintf(w, "# HELP sandman_worker_cache_entries Cached input objects across live workers.\n# TYPE sandman_worker_cache_entries gauge\nsandman_worker_cache_entries %d\n", s.Entries)
	fmt.Fprintf(w, "# HELP sandman_worker_cache_bytes Cached input bytes across live workers.\n# TYPE sandman_worker_cache_bytes gauge\nsandman_worker_cache_bytes %d\n", s.Bytes)
	fmt.Fprintf(w, "# HELP sandman_worker_cache_hits_total Verified cache hits across live workers.\n# TYPE sandman_worker_cache_hits_total counter\nsandman_worker_cache_hits_total %d\n", s.Hits)
	fmt.Fprintf(w, "# HELP sandman_worker_cache_misses_total Cache misses across live workers.\n# TYPE sandman_worker_cache_misses_total counter\nsandman_worker_cache_misses_total %d\n", s.Misses)
	fmt.Fprintf(w, "# HELP sandman_worker_cache_bytes_saved_total Input bytes not re-transferred thanks to verified hits.\n# TYPE sandman_worker_cache_bytes_saved_total counter\nsandman_worker_cache_bytes_saved_total %d\n", s.BytesSaved)
	fmt.Fprintf(w, "# HELP sandman_worker_cache_evictions_total Cache entries evicted for size/age limits across live workers.\n# TYPE sandman_worker_cache_evictions_total counter\nsandman_worker_cache_evictions_total %d\n", s.Evictions)
	fmt.Fprintf(w, "# HELP sandman_worker_cache_evicted_bytes_total Bytes evicted from worker caches.\n# TYPE sandman_worker_cache_evicted_bytes_total counter\nsandman_worker_cache_evicted_bytes_total %d\n", s.EvictedBytes)
	fmt.Fprintf(w, "# HELP sandman_worker_cache_corruptions_total Cached entries failing digest verification and discarded.\n# TYPE sandman_worker_cache_corruptions_total counter\nsandman_worker_cache_corruptions_total %d\n", s.Corruptions)
}

// ReportFrom builds the path-free report the worker advertises to the
// control plane.
func ReportFrom(c *cache.Cache) CacheReport {
	if c == nil {
		return CacheReport{Enabled: false}
	}
	st := c.Stats()
	return CacheReport{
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
