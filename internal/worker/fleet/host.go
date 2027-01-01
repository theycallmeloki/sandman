// Package fleet models worker registrations, cache reports, and GPU reservations.
// The daemon serializes changes with the same lock used for placement leases.
package fleet

import (
	"slices"
	"time"

	"sandman/client"
)

// Registration contains the worker-supplied fields of a heartbeat.
// Administrative state and cache reports have separate update paths.
type Registration struct {
	Name         string           `json:"name"`
	Addr         string           `json:"addr"`
	Labels       []string         `json:"labels"`
	Gpus         []client.GpuInfo `json:"gpus"`
	StreamInputs bool             `json:"streamInputs,omitempty"`
	Version      string           `json:"version,omitempty"`
	Protocol     int              `json:"protocol,omitempty"`
	Capabilities []string         `json:"capabilities,omitempty"`
}

// Host is one registered execution host: a worker process that
// executes datums on the control plane's behalf and reports its own
// exec endpoint (the address the control plane pushes datum runs to).
type Host struct {
	Name   string           `json:"name"`
	Addr   string           `json:"addr"`
	Labels []string         `json:"labels,omitempty"`
	Gpus   []client.GpuInfo `json:"gpus,omitempty"`
	Seen   string           `json:"seen"` // last heartbeat, RFC3339Nano
	// CacheEnabled reports that the worker runs a content-addressed input
	// cache; CacheDigests is the set of digests it last advertised. These
	// are affinity/transfer hints only: a worker still verifies an entry's
	// digest before using it, and a miss falls back to shipping the bytes.
	CacheEnabled    bool        `json:"cacheEnabled,omitempty"`
	CacheDigests    []string    `json:"cacheDigests,omitempty"`
	CacheStats      *CacheStats `json:"cacheStats,omitempty"`
	CacheReportedAt string      `json:"cacheReportedAt,omitempty"`
	// StreamInputs reports that the worker accepts streaming input
	// references (ordered CAS part digests fetched over HTTP) instead of
	// inline base64 JSON file bytes. Older workers omit it and keep
	// receiving inline Data so the wire contract stays compatible.
	StreamInputs bool `json:"streamInputs,omitempty"`
	// Capability/version negotiation evidence. Legacy workers omit
	// version/protocol/capabilities and remain supported with an explicit
	// warning; unsupported protocol/major versions are refused at
	// registration before any host state is mutated.
	Version              string   `json:"version,omitempty"`
	Protocol             int      `json:"protocol,omitempty"`
	Capabilities         []string `json:"capabilities,omitempty"`
	LegacyProtocol       bool     `json:"legacyProtocol,omitempty"`
	CompatibilityWarning string   `json:"compatibilityWarning,omitempty"`
	Compatible           bool     `json:"compatible"`
	// Placement metadata is optional and additive. Workers that advertise
	// none stay eligible under the placement-policy-v1 compatibility rules:
	// unknown dimensions are omitted from load ratios and clearly reported
	// as unknown instead of being guessed.
	Health              string `json:"health,omitempty"` // healthy | degraded | unhealthy
	HealthReportedAt    string `json:"healthReportedAt,omitempty"`
	CPUCapacityMillis   int64  `json:"cpuCapacityMillis,omitempty"`
	MemoryCapacityBytes int64  `json:"memoryCapacityBytes,omitempty"`
	DiskCapacityBytes   int64  `json:"diskCapacityBytes,omitempty"`
	MaxInFlight         int    `json:"maxInFlight,omitempty"`
	WaitingOnHost       int    `json:"waitingOnHost,omitempty"`
	LinkBytesPerSec     int64  `json:"linkBytesPerSec,omitempty"`
	MetricsReportedAt   string `json:"metricsReportedAt,omitempty"`
	// Drained and Disabled are administrative placement overrides. A
	// disabled or drained host is removed before any pipeline/job override
	// or scoring, so an explicit pin cannot bypass it. Drain metadata
	// (timestamps, policy, timeout deadline, cancelled jobs) mirrors the
	// registry's durable drain mark for visibility on /api/v1/hosts.
	Drained            bool     `json:"drained,omitempty"`
	Disabled           bool     `json:"disabled,omitempty"`
	DrainedAt          string   `json:"drainedAt,omitempty"`
	DrainReason        string   `json:"drainReason,omitempty"`
	DrainTimeout       string   `json:"drainTimeout,omitempty"`
	DrainDeadline      string   `json:"drainDeadline,omitempty"`
	DrainCancelPolicy  string   `json:"drainCancelPolicy,omitempty"`
	DrainCancelledAt   string   `json:"drainCancelledAt,omitempty"`
	DrainCancelledJobs []string `json:"drainCancelledJobs,omitempty"`
	// cacheSet is the membership index for CacheDigests. It is replaced,
	// never mutated, so copies of Host stay safe to read.
	cacheSet map[string]struct{}
}

// Refresh replaces heartbeat fields while keeping independent cache,
// placement and administrative reports. The caller owns the input slices.
func (h *Host) Refresh(reg Registration, legacy bool, warning string, now time.Time) {
	h.Name, h.Addr = reg.Name, reg.Addr
	h.Seen = now.UTC().Format(time.RFC3339Nano)
	h.Labels = slices.Clone(reg.Labels)
	h.Gpus = slices.Clone(reg.Gpus)
	h.StreamInputs = reg.StreamInputs
	h.Version, h.Protocol = reg.Version, reg.Protocol
	h.Capabilities = slices.Clone(reg.Capabilities)
	h.LegacyProtocol = legacy
	h.CompatibilityWarning = warning
	h.Compatible = true
}

func (h *Host) Live(now time.Time, ttl time.Duration) bool {
	if ttl <= 0 {
		return true
	}
	seen, err := time.Parse(time.RFC3339Nano, h.Seen)
	return err == nil && now.Sub(seen) < ttl
}

// Clone returns an independent snapshot. The private digest index is
// immutable and replaced as a whole on the next report.
func (h *Host) Clone() Host {
	c := *h
	c.Labels = slices.Clone(h.Labels)
	c.Gpus = slices.Clone(h.Gpus)
	c.Capabilities = slices.Clone(h.Capabilities)
	c.CacheDigests = slices.Clone(h.CacheDigests)
	c.DrainCancelledJobs = slices.Clone(h.DrainCancelledJobs)
	if h.CacheStats != nil {
		st := *h.CacheStats
		c.CacheStats = &st
	}
	return c
}
