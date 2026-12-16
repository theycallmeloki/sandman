package main

// Worker cache reporting and fleet cache metrics.
//
// A worker with a configured input cache reports, on its heartbeat cadence,
// the content digests it holds and its local cache counters. The report is
// advisory scheduling/transfer metadata only: digests are content hashes
// (never paths or file contents), the control plane treats a missing local
// entry as a transfer fallback rather than a correctness signal, and the
// metrics aggregate counters across live workers without per-host labels.
//
// Route registration (shared api.go):
//   POST /api/v1/hosts/cache -> d.instrument("hosts.cache", hErr(d.reportHostCacheH))
// Metrics emission (shared api.go metricsH): d.emitCacheMetrics(w)

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	cachepkg "sandman/internal/cache"
)

// hostCacheReport is the wire body a worker sends to advertise its cache
// state and counters. It intentionally carries no local paths.
type hostCacheReport struct {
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

func validCacheDigest(digest string) bool {
	return cachepkg.ValidDigest(digest)
}

// reportHostCacheH accepts a worker's cache report. The worker token is
// checked before decoding, matching host registration: an unauthenticated
// report must not mutate the registry.
func (d *daemon) reportHostCacheH(w http.ResponseWriter, r *http.Request) error {
	if !workerTokenOK(r, d.workerToken) {
		rejectWorkerToken(w)
		return nil
	}
	var report hostCacheReport
	if err := decodeBody(r, &report); err != nil {
		return fmt.Errorf("invalid request body")
	}
	if report.Name == "" {
		return fmt.Errorf("cache report needs a host name")
	}
	h, ok := d.hosts.reportCache(report)
	if !ok {
		return fmt.Errorf("host %q: %w", report.Name, errNotFound)
	}
	writeJSON(w, h)
	return nil
}

// reportHostCache pushes a cache report from a worker to the control plane.
func reportHostCache(control, name string, report hostCacheReport, auth authConfig, workerToken string) error {
	report.Name = name
	body, err := json.Marshal(report)
	if err != nil {
		return err
	}
	req, err := http.NewRequest("POST", strings.TrimRight(control, "/")+"/api/v1/hosts/cache", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	auth.apply(req)
	applyWorkerToken(req, workerToken)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("status %d: %s", resp.StatusCode, strings.TrimSpace(string(b)))
	}
	return nil
}

// emitCacheMetrics writes the fleet-wide worker input cache series: no
// labels (no worker names, paths, or digests), sums across live workers.
func (d *daemon) emitCacheMetrics(w io.Writer) {
	s := d.hosts.cacheSummary()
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
