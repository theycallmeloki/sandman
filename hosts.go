package main

// Execution hosts. An operator designates execution hosts with placement
// labels; a pipeline may require a label, and its jobs run on a host that
// registered it. A host joins the cluster by establishing contact with the
// control plane using configuration set at host setup time (the worker's
// -control/-advertise flags) — the pipeline definition never enumerates a
// host address or identity.
//
// Hosts are ephemeral: registration carries a TTL that the worker's
// heartbeat refreshes, so a vanished worker stops being schedulable on its
// own. The registry is in-memory only — a control-plane restart drops the
// fleet, and each worker re-registers within a heartbeat. Placement is a
// live-cluster property, not durable state. A pipeline whose required
// label no live host bears surfaces the outage visibly (crashed with a
// recorded reason) rather than hanging, and its pending work re-places
// automatically once a host bearing the label registers.
//
// GPUs are the same registry's second scheduling axis: a worker advertises
// its devices as capacity, and a pipeline requests a count. The registry
// allocates specific device indices per job (never "all GPUs by default"),
// so parallel jobs get distinct devices; the allocation lives and dies
// with the registry like the host list itself.

import (
	"sort"
	"sync"
	"time"
)

// execHost is one registered execution host: a worker process that
// executes datums on the control plane's behalf and reports its own
// exec endpoint (the address the control plane pushes datum runs to).
type execHost struct {
	Name   string    `json:"name"`
	Addr   string    `json:"addr"`
	Labels []string  `json:"labels,omitempty"`
	Gpus   []GpuInfo `json:"gpus,omitempty"`
	Seen   string    `json:"seen"` // last heartbeat, RFC3339Nano
	// CacheEnabled reports that the worker runs a content-addressed input
	// cache; CacheDigests is the set of digests it last advertised. These
	// are affinity/transfer hints only: a worker still verifies an entry's
	// digest before using it, and a miss falls back to shipping the bytes.
	CacheEnabled    bool            `json:"cacheEnabled,omitempty"`
	CacheDigests    []string        `json:"cacheDigests,omitempty"`
	CacheStats      *HostCacheStats `json:"cacheStats,omitempty"`
	CacheReportedAt string          `json:"cacheReportedAt,omitempty"`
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
	// never mutated, so copies of execHost stay safe to read.
	cacheSet map[string]struct{}
}

// HostCacheStats is a worker's reported cache counters and occupancy. It
// carries no host paths or content.
type HostCacheStats struct {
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

// hasCachedDigest reports whether the host advertised holding digest.
func (h *execHost) hasCachedDigest(digest string) bool {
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

// GpuInfo is one GPU a worker advertises for allocation: the device index
// (as docker/CUDA enumerate it), the vendor-reported name, and its total
// memory. Busy is computed by the registry at list time — the device is
// currently allocated to a running job.
type GpuInfo struct {
	Index     int    `json:"index"`
	Name      string `json:"name,omitempty"`
	MemoryMiB int64  `json:"memoryMiB,omitempty"`
	Busy      bool   `json:"busy,omitempty"`
}

// hostRegistry tracks the joined execution hosts by name.
type hostRegistry struct {
	mu    sync.Mutex
	hosts map[string]*execHost
	// busy is each host's GPU device indices currently allocated to
	// running jobs. Like the registry itself it is in-memory only: a
	// control-plane restart drops it, and every worker re-registers
	// (re-asserting capacity) within a heartbeat. In-flight jobs never
	// survive the restart, so a fresh all-free registry is correct.
	busy map[string]map[int]bool
	// leases track live scored placements: their reserved resources and
	// attempt slots feed the next placement snapshot. They are in-memory
	// like the registry and released exactly once when the job settles.
	leases   map[uint64]*placementLease
	leaseSeq uint64
	// drains maps administratively drained host names to their durable
	// drain mark. It is keyed by name independently of registration so a
	// host can be pre-drained or keep its mark across re-registration.
	// drainStorePath is bound lazily by the daemon so the registry persists
	// marks atomically; an empty path keeps pure registry tests in memory.
	drains         map[string]*workerDrainState
	drainStorePath string
	drainPersistMu sync.Mutex
	drainStoreOnce sync.Once
	drainTimers    map[string]*time.Timer
	// now is the injectable decision clock; nil means time.Now.
	now func() time.Time
	ttl time.Duration
}

func newHostRegistry(ttl time.Duration) *hostRegistry {
	return &hostRegistry{
		hosts:       map[string]*execHost{},
		busy:        map[string]map[int]bool{},
		leases:      map[uint64]*placementLease{},
		drains:      map[string]*workerDrainState{},
		drainTimers: map[string]*time.Timer{},
		ttl:         ttl,
	}
}

func (r *hostRegistry) clock() time.Time {
	if r.now != nil {
		return r.now()
	}
	return time.Now()
}

// register upserts a host's registration (a heartbeat refresh when the
// host is already known). The host's GPU capacity is refreshed from the
// registration; allocations for devices the host no longer reports are
// dropped, and allocations for devices it still reports survive the
// heartbeat (in-flight jobs keep their devices).
func (r *hostRegistry) register(name, addr string, labels []string, gpus []GpuInfo) execHost {
	return r.registerWithCapabilities(name, addr, labels, gpus, false)
}

// registerWithCapabilities upserts a host registration including its
// additive streaming-input capability. A heartbeat refresh preserves cache
// and placement metadata reported through separate paths.
func (r *hostRegistry) registerWithCapabilities(name, addr string, labels []string, gpus []GpuInfo, streamInputs bool) execHost {
	caps := []string{}
	if streamInputs {
		caps = append(caps, CapabilityStreamInputs)
	}
	return r.registerWithNegotiation(name, addr, labels, gpus, streamInputs, "", CurrentWorkerProtocol, caps, false, "", true)
}

// registerWithNegotiation upserts a host registration with the negotiated
// protocol/version/capabilities evidence.
func (r *hostRegistry) registerWithNegotiation(name, addr string, labels []string, gpus []GpuInfo, streamInputs bool, version string, protocol int, caps []string, legacy bool, warning string, compatible bool) execHost {
	r.mu.Lock()
	defer r.mu.Unlock()
	caps = normalizeCapabilities(caps)
	streamInputs = streamInputs || hasCapability(caps, CapabilityStreamInputs)
	h := &execHost{
		Name: name, Addr: addr, Labels: labels, Gpus: gpus, StreamInputs: streamInputs,
		Seen:    r.clock().UTC().Format(time.RFC3339Nano),
		Version: version, Protocol: protocol, Capabilities: append([]string{}, caps...),
		LegacyProtocol: legacy, CompatibilityWarning: warning, Compatible: compatible,
	}
	// A heartbeat refresh must not erase cache or placement metadata that
	// arrives through separate report paths: they are independent of the
	// heartbeat and must survive it.
	if prev, ok := r.hosts[name]; ok {
		h.CacheEnabled = prev.CacheEnabled
		h.CacheDigests = prev.CacheDigests
		h.CacheStats = prev.CacheStats
		h.CacheReportedAt = prev.CacheReportedAt
		h.cacheSet = prev.cacheSet
		h.Health = prev.Health
		h.HealthReportedAt = prev.HealthReportedAt
		h.CPUCapacityMillis = prev.CPUCapacityMillis
		h.MemoryCapacityBytes = prev.MemoryCapacityBytes
		h.DiskCapacityBytes = prev.DiskCapacityBytes
		h.MaxInFlight = prev.MaxInFlight
		h.WaitingOnHost = prev.WaitingOnHost
		h.LinkBytesPerSec = prev.LinkBytesPerSec
		h.MetricsReportedAt = prev.MetricsReportedAt
		h.Drained = prev.Drained
		h.Disabled = prev.Disabled
		h.DrainedAt = prev.DrainedAt
		h.DrainReason = prev.DrainReason
		h.DrainTimeout = prev.DrainTimeout
		h.DrainDeadline = prev.DrainDeadline
		h.DrainCancelPolicy = prev.DrainCancelPolicy
		h.DrainCancelledAt = prev.DrainCancelledAt
		h.DrainCancelledJobs = append([]string(nil), prev.DrainCancelledJobs...)
	}
	if st, ok := r.drains[name]; ok && st != nil {
		applyWorkerDrainStateToHost(h, st)
	}
	r.hosts[name] = h
	if b, ok := r.busy[name]; ok {
		keep := map[int]bool{}
		for _, g := range gpus {
			if b[g.Index] {
				keep[g.Index] = true
			}
		}
		if len(keep) == 0 {
			delete(r.busy, name)
		} else {
			r.busy[name] = keep
		}
	}
	return *h
}

// liveLocked reports whether the host's heartbeat is fresh enough to
// schedule on.
func (r *hostRegistry) liveLocked(h *execHost) bool {
	if r.ttl <= 0 {
		return true
	}
	seen, err := time.Parse(time.RFC3339Nano, h.Seen)
	if err != nil {
		return false
	}
	return r.clock().Sub(seen) < r.ttl
}

// pickAndReserve returns a live host for the job: bearing the placement
// label (when label is non-empty) with at least wantGPU free GPU devices,
// and reserves those devices for the job's lifetime (released by
// release). A pipeline that requests GPUs never runs with fewer — and
// never with "all GPUs" — than it asked for: the registry hands out
// specific device indices, so parallel jobs get distinct devices.
// Deterministic: hosts are ordered by free-GPU count (most free first; a
// GPU-less request keeps plain name order) then name, so a stable fleet
// spreads GPU jobs and places non-GPU jobs as before. When no host
// satisfies the request nothing is reserved and ok is false — the
// pipeline waits (surfaced as the crashed state) for a host that can.
func (r *hostRegistry) pickAndReserve(label string, wantGPU int) (execHost, []int, bool) {
	return r.pickAndReserveFor(label, wantGPU, nil)
}

// pickAndReserveFor is pickAndReserve with scheduler affinity hints: the
// caller passes content digests the job wants to read. Among hosts that
// already satisfy every hard constraint (live heartbeat, placement label,
// enough free GPUs), hosts advertising more of those digests are preferred,
// breaking ties by the existing deterministic order. Hints never relax a
// constraint; with no hints the ordering is identical to pickAndReserve.
func (r *hostRegistry) pickAndReserveFor(label string, wantGPU int, affinity []string) (execHost, []int, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	affinitySet := map[string]bool{}
	for _, d := range affinity {
		if d != "" {
			affinitySet[d] = true
		}
	}
	type cand struct {
		name  string
		free  []int
		hints int
	}
	var cands []cand
	for n, h := range r.hosts {
		if !r.liveLocked(h) || r.administrativelyExcludedLocked(n, h) {
			continue
		}
		if label != "" {
			matched := false
			for _, l := range h.Labels {
				if l == label {
					matched = true
					break
				}
			}
			if !matched {
				continue
			}
		}
		var free []int
		for _, g := range h.Gpus {
			if !r.busy[n][g.Index] {
				free = append(free, g.Index)
			}
		}
		sort.Ints(free)
		hits := 0
		if len(affinitySet) > 0 && h.CacheEnabled {
			for d := range affinitySet {
				if h.hasCachedDigest(d) {
					hits++
				}
			}
		}
		cands = append(cands, cand{name: n, free: free, hints: hits})
	}
	sort.Slice(cands, func(i, j int) bool {
		if len(affinitySet) > 0 && cands[i].hints != cands[j].hints {
			return cands[i].hints > cands[j].hints
		}
		if wantGPU > 0 && len(cands[i].free) != len(cands[j].free) {
			return len(cands[i].free) > len(cands[j].free)
		}
		return cands[i].name < cands[j].name
	})
	for _, c := range cands {
		if len(c.free) < wantGPU {
			continue
		}
		got := c.free[:wantGPU]
		if r.busy[c.name] == nil {
			r.busy[c.name] = map[int]bool{}
		}
		for _, g := range got {
			r.busy[c.name][g] = true
		}
		return *r.hosts[c.name], got, true
	}
	return execHost{}, nil, false
}

// reportCache replaces a registered host's advertised cache state. The
// report is only accepted for a registered host (it is not a heartbeat:
// liveness comes solely from register). It returns the updated host.
func (r *hostRegistry) reportCache(report hostCacheReport) (execHost, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	h, ok := r.hosts[report.Name]
	if !ok {
		return execHost{}, false
	}
	var digests []string
	set := map[string]struct{}{}
	if report.Enabled {
		digests = make([]string, 0, len(report.Digests))
		for _, d := range report.Digests {
			if !validCacheDigest(d) {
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
	h.CacheStats = &HostCacheStats{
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
	h.CacheReportedAt = r.clock().UTC().Format(time.RFC3339Nano)
	return cloneHost(h), true
}

// anyCachedHost reports whether any live host advertises a usable cache.
func (r *hostRegistry) anyCachedHost() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	for name, h := range r.hosts {
		if r.liveLocked(h) && h.CacheEnabled && !r.administrativelyExcludedLocked(name, h) {
			return true
		}
	}
	return false
}

// workerCacheSummary is the fleet-wide cache aggregate for metrics,
// summed over live hosts so a vanished worker's stale counters do not
// persist forever. It has no per-host labels.
type workerCacheSummary struct {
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

func (r *hostRegistry) cacheSummary() workerCacheSummary {
	r.mu.Lock()
	defer r.mu.Unlock()
	var s workerCacheSummary
	for _, h := range r.hosts {
		if !r.liveLocked(h) {
			continue
		}
		s.Hosts++
		if !h.CacheEnabled {
			continue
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
	return s
}

func cloneHost(h *execHost) execHost {
	c := *h
	if len(h.CacheDigests) > 0 {
		c.CacheDigests = append([]string(nil), h.CacheDigests...)
	}
	if h.CacheStats != nil {
		st := *h.CacheStats
		c.CacheStats = &st
	}
	if len(h.DrainCancelledJobs) > 0 {
		c.DrainCancelledJobs = append([]string(nil), h.DrainCancelledJobs...)
	}
	return c
}

// release frees a job's reserved GPU devices back to its host.
func (r *hostRegistry) release(name string, gpus []int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(gpus) == 0 {
		return
	}
	b := r.busy[name]
	if b == nil {
		return
	}
	for _, g := range gpus {
		delete(b, g)
	}
	if len(b) == 0 {
		delete(r.busy, name)
	}
}

// drop forgets a host (operator deregistration, or a worker that left).
func (r *hostRegistry) drop(name string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.hosts, name)
	delete(r.busy, name)
	for id, lease := range r.leases {
		if lease.host == name {
			delete(r.leases, id)
		}
	}
}

// list returns every registered host, live or stale, with each device's
// busy state overlaid from the current allocations.
func (r *hostRegistry) list() []execHost {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]execHost, 0, len(r.hosts))
	for name, h := range r.hosts {
		c := cloneHost(h)
		if st := r.drainStateLocked(name); st != nil {
			applyWorkerDrainStateToHost(&c, st)
		}
		if len(h.Gpus) > 0 {
			c.Gpus = make([]GpuInfo, len(h.Gpus))
			copy(c.Gpus, h.Gpus)
			for i := range c.Gpus {
				c.Gpus[i].Busy = r.busy[h.Name][c.Gpus[i].Index]
			}
		}
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}
