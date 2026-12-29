package main

import (
	"math"
	"sort"
	"strconv"
	"strings"
	"time"

	"sandman/internal/execution"
	"sandman/internal/placement"
)

type placementLease struct {
	id          uint64
	host        string
	jobID       string
	pipeline    string
	gpus        []int
	cpuMillis   int64
	memoryBytes int64
	diskBytes   int64
	acquiredAt  string
}

func parsePlacementTimestamp(s string) time.Time {
	if s == "" {
		return time.Time{}
	}
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return time.Time{}
	}
	return t
}

// placementHostsLocked snapshots the registry under its lock; callers must
// hold r.mu. Reserved resources and in-flight attempt counts come from the
// live lease map, not worker-reported estimates.
func (r *hostRegistry) placementHostsLocked() []placement.Host {
	type reserved struct {
		cpu, mem, disk int64
		inFlight       int
	}
	res := map[string]reserved{}
	for _, l := range r.leases {
		cur := res[l.host]
		cur.cpu += l.cpuMillis
		cur.mem += l.memoryBytes
		cur.disk += l.diskBytes
		cur.inFlight++
		res[l.host] = cur
	}
	out := make([]placement.Host, 0, len(r.hosts))
	for name, h := range r.hosts {
		drained := h.Drained
		if st, ok := r.drains[name]; ok && st != nil {
			drained = true
		}
		ph := placement.Host{
			Name:                h.Name,
			Labels:              append([]string(nil), h.Labels...),
			Seen:                parsePlacementTimestamp(h.Seen),
			CacheEnabled:        h.CacheEnabled,
			CacheDigests:        append([]string(nil), h.CacheDigests...),
			CacheReportedAt:     parsePlacementTimestamp(h.CacheReportedAt),
			Health:              h.Health,
			HealthReportedAt:    parsePlacementTimestamp(h.HealthReportedAt),
			CPUCapacityMillis:   h.CPUCapacityMillis,
			MemoryCapacityBytes: h.MemoryCapacityBytes,
			DiskCapacityBytes:   h.DiskCapacityBytes,
			LinkBytesPerSec:     h.LinkBytesPerSec,
			MetricsReportedAt:   parsePlacementTimestamp(h.MetricsReportedAt),
			MaxInFlight:         h.MaxInFlight,
			WaitingOnHost:       h.WaitingOnHost,
			ReservedCPUMillis:   res[name].cpu,
			ReservedMemoryBytes: res[name].mem,
			ReservedDiskBytes:   res[name].disk,
			InFlight:            res[name].inFlight,
			Disabled:            h.Disabled,
			Drained:             drained,
		}
		if len(h.Gpus) > 0 {
			ph.Gpus = make([]GpuInfo, len(h.Gpus))
			copy(ph.Gpus, h.Gpus)
			busy := r.busy[name]
			for i := range ph.Gpus {
				ph.Gpus[i].Busy = busy[ph.Gpus[i].Index]
			}
		}
		out = append(out, ph)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// placementDecision returns the pure decision for the current registry
// snapshot without reserving anything (the stable input for explain).
func (r *hostRegistry) placementDecision(req placement.Request) (placement.Decision, time.Time) {
	return r.placementDecisionWith(req, placement.PolicyForTTL(r.ttl), nil)
}

func (r *hostRegistry) placementDecisionWith(req placement.Request, policy placement.Policy, history []placement.HistorySample) (placement.Decision, time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	at := r.clock()
	hosts := r.placementHostsLocked()
	if len(history) > 0 {
		req.CapacityHistory = history
	}
	dec := placement.Evaluate(hosts, req, at, policy)
	return dec, at
}

func (r *hostRegistry) placementLocalDecisionWith(req placement.Request, policy placement.Policy) placement.Decision {
	if r == nil {
		return placement.Evaluate(nil, req, time.Now(), policy)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return placement.Evaluate(nil, req, r.clock(), policy)
}

// pickAndReserveScored evaluates the placement policy and, on a winner,
// reserves concrete GPU indices plus the job's resource/attempt lease. A
// pinned ineligible host or exhausted candidate set reserves nothing.
func (r *hostRegistry) pickAndReserveScored(req placement.Request) (execHost, []int, *placementLease, placement.Decision, bool) {
	return r.pickAndReserveScoredWith(req, placement.PolicyForTTL(r.ttl), nil)
}

func (r *hostRegistry) pickAndReserveScoredWith(req placement.Request, policy placement.Policy, history []placement.HistorySample) (execHost, []int, *placementLease, placement.Decision, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	at := r.clock()
	hosts := r.placementHostsLocked()
	if len(history) > 0 {
		req.CapacityHistory = history
	}
	dec := placement.Evaluate(hosts, req, at, policy)
	if dec.Chosen == nil {
		return execHost{}, nil, nil, dec, false
	}
	name := dec.Chosen.Name
	h, ok := r.hosts[name]
	if !ok {
		return execHost{}, nil, nil, dec, false
	}
	want := req.GPURequest
	if want < 0 {
		want = 0
	}
	var free []int
	for _, hp := range hosts {
		if hp.Name != name {
			continue
		}
		for _, g := range hp.Gpus {
			if !g.Busy {
				free = append(free, g.Index)
			}
		}
		break
	}
	sort.Ints(free)
	if len(free) < want {
		return execHost{}, nil, nil, dec, false
	}
	got := append([]int(nil), free[:want]...)
	if len(got) > 0 {
		if r.busy[name] == nil {
			r.busy[name] = map[int]bool{}
		}
		for _, g := range got {
			r.busy[name][g] = true
		}
	}
	if r.leases == nil {
		r.leases = map[uint64]*placementLease{}
	}
	r.leaseSeq++
	lease := &placementLease{
		id:          r.leaseSeq,
		host:        name,
		jobID:       req.JobID,
		pipeline:    req.Pipeline,
		gpus:        got,
		cpuMillis:   max(req.CPURequestMillis, 0),
		memoryBytes: max(req.MemoryRequestBytes, 0),
		diskBytes:   max(req.DiskRequestBytes, 0),
		acquiredAt:  at.UTC().Format(time.RFC3339Nano),
	}
	r.leases[lease.id] = lease
	return cloneHost(h), got, lease, dec, true
}

// releasePlacementLease frees a scored placement exactly once. Repeated
// release calls are safe no-ops, so settle and cancel paths cannot double
// decrement load.
func (r *hostRegistry) releasePlacementLease(lease *placementLease) {
	if lease == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.leases[lease.id]; !ok {
		return
	}
	delete(r.leases, lease.id)
	if len(lease.gpus) > 0 {
		b := r.busy[lease.host]
		for _, g := range lease.gpus {
			delete(b, g)
		}
		if len(b) == 0 {
			delete(r.busy, lease.host)
		}
	}
}

// ---- daemon request/input helpers ----

// placementInputFiles resolves the job's materialized input views into
// distinct content digests and byte sizes for cache/transfer scoring. A
// resolution failure yields no score inputs, never an alternate placement
// path: input preparation reports the real error later.
func (d *daemon) placementInputFiles(pl pipelineRec, rec *jobRec) []placement.InputFile {
	if d == nil || d.store == nil {
		return nil
	}
	mat, err := execution.Materialize(pl.Pipeline.Input, jobExecutionRequest(rec), d.store, d.store)
	if err != nil {
		return nil
	}
	byDigest := map[string]int64{}
	for _, view := range mat.Views {
		for _, e := range view {
			h, err := e.Hash(d.store)
			if err != nil || h == "" {
				continue
			}
			size := e.Size()
			if size > math.MaxInt64 {
				size = math.MaxInt64
			}
			s := int64(size)
			if prev, ok := byDigest[h]; !ok || s > prev {
				byDigest[h] = s
			}
		}
	}
	digests := make([]string, 0, len(byDigest))
	for dg := range byDigest {
		digests = append(digests, dg)
	}
	sort.Strings(digests)
	out := make([]placement.InputFile, 0, len(digests))
	for _, dg := range digests {
		out = append(out, placement.InputFile{Digest: dg, SizeBytes: byDigest[dg]})
	}
	return out
}

func parsePlacementByteSize(s string) int64 {
	s = strings.TrimSpace(strings.ToLower(s))
	if s == "" {
		return 0
	}
	i := 0
	for i < len(s) && ((s[i] >= '0' && s[i] <= '9') || s[i] == '.' || s[i] == '+' || s[i] == '-') {
		i++
	}
	if i == 0 {
		return 0
	}
	n, err := strconv.ParseFloat(strings.TrimSpace(s[:i]), 64)
	if err != nil || n <= 0 || math.IsNaN(n) || math.IsInf(n, 0) {
		return 0
	}
	unit := strings.TrimSpace(s[i:])
	unit = strings.TrimSuffix(unit, "ib")
	unit = strings.TrimSuffix(unit, "b")
	var mult float64
	switch unit {
	case "":
		mult = 1
	case "k":
		mult = 1 << 10
	case "m":
		mult = 1 << 20
	case "g":
		mult = 1 << 30
	case "t":
		mult = 1 << 40
	default:
		return 0
	}
	v := n * mult
	if v >= float64(math.MaxInt64) {
		return math.MaxInt64
	}
	return int64(math.Round(v))
}

// placementRequestForJob projects the pipeline/job placement inputs onto
// the scoring request. Explicit job overrides are layered in by callers
// that have them; legacy pipeline placement and GPU requests remain the
// routing conditions.
func placementRequestForJob(pl pipelineRec, rec *jobRec, wantGPU int) placement.Request {
	req := placement.Request{
		Pipeline:   pl.Pipeline.Name,
		GPURequest: max(wantGPU, 0),
	}
	if rec != nil {
		req.JobID = rec.ID
		if rec.Pipeline != "" {
			req.Pipeline = rec.Pipeline
		}
	}
	if pl.Pipeline.Placement != "" {
		req.RequiredLabels = []string{pl.Pipeline.Placement}
	}
	if tr := pl.Pipeline.Transform; tr != nil && tr.ResourceRequests != nil {
		rr := tr.ResourceRequests
		if rr.CPU > 0 {
			req.CPURequestMillis = int64(math.Round(rr.CPU * 1000))
		}
		req.MemoryRequestBytes = parsePlacementByteSize(rr.Memory)
		req.DiskRequestBytes = parsePlacementByteSize(rr.Disk)
	}
	return req
}

// ---- small numeric helpers ----

// placementObjectStoreHint reports the configured mirror state as
// a deterministic object-store hint. The shipped runtime never advertises a
// worker direct-read path, so an enabled mirror remains unavailable here and
// fail-closed; only an explicit future capability/hint can model that path.
func (d *daemon) placementObjectStoreHint(now time.Time) *placement.ObjectStoreHint {
	if d == nil || d.state == "" {
		return &placement.ObjectStoreHint{Enabled: false, Source: "configured", Reason: "not_configured"}
	}
	st, err := d.objectStoreStatus()
	if err != nil {
		return &placement.ObjectStoreHint{
			Enabled: true, Available: false, CoverageKnown: false,
			Source: "unknown", ObservedAt: now, Reason: "status_unknown",
		}
	}
	if !st.Enabled {
		return &placement.ObjectStoreHint{Enabled: false, Source: "configured", Reason: "disabled"}
	}
	return &placement.ObjectStoreHint{
		Enabled: true, Available: false, CoverageKnown: false,
		Source: "configured", ObservedAt: now, Reason: "worker_direct_read_unsupported",
	}
}
