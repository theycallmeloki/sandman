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

	"sandman/client"
	"sandman/internal/worker/fleet"
)

type execHost = fleet.Host
type hostCacheReport = fleet.CacheReport

// GpuInfo is one GPU a worker advertises for allocation: the device index
// (as docker/CUDA enumerate it), the vendor-reported name, and its total
// memory. Busy is computed by the registry at list time — the device is
// currently allocated to a running job.
type GpuInfo = client.GpuInfo

// hostRegistry tracks the joined execution hosts by name.
type hostRegistry struct {
	mu    sync.Mutex
	hosts map[string]*execHost
	// busy is each host's GPU device indices currently allocated to
	// running jobs. Like the registry itself it is in-memory only: a
	// control-plane restart drops it, and every worker re-registers
	// (re-asserting capacity) within a heartbeat. In-flight jobs never
	// survive the restart, so a fresh all-free registry is correct.
	busy fleet.Devices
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
		busy:        fleet.Devices{},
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

	h := r.hosts[name]
	if h == nil {
		h = &execHost{}
		r.hosts[name] = h
	}
	h.Refresh(execHost{
		Name: name, Addr: addr, Labels: labels, Gpus: gpus, StreamInputs: streamInputs,
		Version: version, Protocol: protocol, Capabilities: caps, LegacyProtocol: legacy, CompatibilityWarning: warning, Compatible: compatible,
	}, r.clock())
	if st := r.drains[name]; st != nil {
		applyWorkerDrainStateToHost(h, st)
	}
	r.busy.Reconcile(h)
	return h.Clone()
}

func (r *hostRegistry) liveLocked(h *execHost) bool { return h.Live(r.clock(), r.ttl) }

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

	now := r.clock()
	return r.busy.PickAndReserve(r.hosts, func(h *execHost) bool {
		return h.Live(now, r.ttl) && !r.administrativelyExcludedLocked(h.Name, h)
	}, label, wantGPU, affinity)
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

	h.ApplyCache(report, r.clock())
	return h.Clone(), true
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

func (r *hostRegistry) cacheSummary() fleet.CacheSummary {
	r.mu.Lock()
	defer r.mu.Unlock()
	var s fleet.CacheSummary
	for _, h := range r.hosts {
		if !r.liveLocked(h) {
			continue
		}

		s.Add(h)
	}
	return s
}

// release frees a job's reserved GPU devices back to its host.
func (r *hostRegistry) release(name string, gpus []int) {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.busy.Release(name, gpus)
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
		c := h.Clone()
		if st := r.drainStateLocked(name); st != nil {
			applyWorkerDrainStateToHost(&c, st)
		}
		if len(h.Gpus) > 0 {

			for i := range c.Gpus {
				c.Gpus[i].Busy = r.busy[h.Name][c.Gpus[i].Index]
			}
		}
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}
