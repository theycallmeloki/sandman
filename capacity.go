package main

import (
	"net/http"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"sandman/client"
	"sandman/internal/capacity"
	"sandman/internal/placement"
	"sandman/internal/stateinventory"
)

func (d *daemon) capacitySnapshot(now time.Time) (capacity.Snapshot, error) {
	rep, err := d.healthReport(now)
	if err != nil {
		return capacity.Snapshot{}, err
	}
	qst, err := d.quotaStatus()
	if err != nil {
		return capacity.Snapshot{}, err
	}
	dp, err := d.diskPressureStatusNow()
	if err != nil {
		return capacity.Snapshot{}, err
	}
	snap := capacity.Snapshot{
		QueueKnown:            rep.Queue.Known,
		Queued:                rep.Queue.Queued,
		OldestQueueAgeSeconds: rep.Queue.OldestAgeSeconds,
		BacklogByPipeline:     map[string]int{},
		Storage:               rep.Storage,
		ReclaimableKnown:      rep.ReclaimableStorage.Known,
		ReclaimableBytes:      rep.ReclaimableStorage.Bytes,
		DiskPressure:          dp,
		Quota:                 qst,
		GPU:                   client.CapacityGPU{Known: true},
		Workers: client.CapacityWorkers{
			Known:       true,
			Registered:  rep.Hosts.Registered,
			Live:        rep.Hosts.Live,
			Unavailable: rep.Hosts.Unavailable,
		},
	}
	d.jobsMu.Lock()
	active := len(d.running)
	for _, rj := range d.running {
		snap.BacklogByPipeline[rj.pipeline]++
	}
	d.jobsMu.Unlock()
	snap.Workers.ActiveJobs = active
	snap.Running = active - snap.Queued
	if snap.Running < 0 {
		snap.Running = 0
	}
	if d.hosts != nil {
		hosts := d.hosts.list()
		cacheKnown := false
		for _, h := range hosts {
			if h.Drained {
				snap.Workers.Drained++
			}
			if h.MaxInFlight > 0 {
				snap.Workers.MaxInFlight += h.MaxInFlight
			}
			snap.GPU.Total += len(h.Gpus)
			for _, g := range h.Gpus {
				if g.Busy {
					snap.GPU.Busy++
				}
			}
			if h.CacheEnabled || h.CacheStats != nil {
				cacheKnown = true
			}
			if h.CacheEnabled {
				snap.Cache.WorkersEnabled++
			}
			snap.Cache.Digests += len(h.CacheDigests)
			if h.CacheStats != nil {
				snap.Cache.Hits += h.CacheStats.Hits
				snap.Cache.Misses += h.CacheStats.Misses
				snap.Cache.BytesSaved += h.CacheStats.BytesSaved
			}
		}
		snap.Cache.Known = cacheKnown
		snap.GPU.Free = snap.GPU.Total - snap.GPU.Busy
	}
	snap.Diagnosis = d.capacityDiagnosisSnapshot(now)
	return snap, nil
}

func (d *daemon) capacityReport(now time.Time) (client.CapacityReport, error) {
	snap, err := d.capacitySnapshot(now)
	if err != nil {
		return client.CapacityReport{}, err
	}
	hist, err := d.capacityHistoryInput()
	if err != nil {
		return client.CapacityReport{}, &apiStatusError{status: http.StatusInternalServerError, code: "capacity_config_invalid", msg: err.Error()}
	}
	return capacity.BuildReportWithHistory(snap, hist, now), nil
}

// capacityDiagnosisSnapshot collects bounded current diagnosis inputs from
// the active-job registry and host registry; it never scans job history or
// logs and never re-scores placement.
func (d *daemon) capacityDiagnosisSnapshot(now time.Time) capacity.DiagnosisInput {
	in := capacity.DiagnosisInput{Hosts: []capacity.DiagnosisHost{}, WaitingJobs: []capacity.WaitingJob{}}
	if d == nil {
		return in
	}
	if d.hosts != nil {
		r := d.hosts
		r.mu.Lock()
		phosts := r.placementHostsLocked()
		live := map[string]bool{}
		for _, ph := range phosts {
			if h, ok := r.hosts[ph.Name]; ok {
				live[ph.Name] = r.liveLocked(h)
			}
		}
		ttl := r.ttl
		r.mu.Unlock()
		if ttl <= 0 {
			ttl = 30 * time.Second
		}
		metricsTTL := 2 * ttl
		for _, ph := range phosts {
			metricsAt := ph.MetricsReportedAt
			if metricsAt.IsZero() {
				metricsAt = ph.Seen
			}
			stale := false
			if !metricsAt.IsZero() && now.Sub(metricsAt) > metricsTTL {
				stale = true
			}
			if metricsAt.IsZero() {
				stale = true
			}
			busy := 0
			for _, g := range ph.Gpus {
				if g.Busy {
					busy++
				}
			}
			health := strings.ToLower(strings.TrimSpace(ph.Health))
			switch health {
			case "healthy", "degraded", "unhealthy":
			default:
				health = "unknown"
			}
			in.Hosts = append(in.Hosts, capacity.DiagnosisHost{
				Name: ph.Name, Live: live[ph.Name], Drained: ph.Drained, Disabled: ph.Disabled,
				Health: health, Labels: append([]string(nil), ph.Labels...), GPUCount: len(ph.Gpus),
				GPUBusy: busy, MaxInFlight: ph.MaxInFlight, InFlight: ph.InFlight, MetricsStale: stale,
			})
		}
		sort.Slice(in.Hosts, func(i, j int) bool { return in.Hosts[i].Name < in.Hosts[j].Name })
	}
	if d.running == nil {
		return in
	}
	d.jobsMu.Lock()
	ids := make([]string, 0, len(d.running))
	for id := range d.running {
		ids = append(ids, id)
	}
	d.jobsMu.Unlock()
	sort.Strings(ids)
	for _, id := range ids {
		rec, err := d.loadJobRec(id)
		if err != nil || rec == nil || terminalJobState(rec.State) {
			continue
		}
		kind := ""
		switch {
		case rec.State == stateQueued:
			kind = "queued"
		case rec.State == stateRunning && rec.PlacementDecision != nil && rec.PlacementDecision.Mode == "unplaceable":
			kind = "unplaced"
		default:
			continue
		}
		wj := capacity.WaitingJob{JobID: rec.ID, Pipeline: rec.Pipeline, State: kind, Started: rec.Started}
		if rec.PlacementDecision != nil {
			wj.Reason = rec.PlacementDecision.WaitingReason
			if len(rec.PlacementDecision.Constraints.RequiredLabels) > 0 {
				wj.RequiredLabels = []string{rec.PlacementDecision.Constraints.RequiredLabels[0]}
			}
			wj.GPURequest = rec.PlacementDecision.Constraints.GPURequest
			for _, o := range rec.PlacementDecision.Overrides {
				if o.Source == "job" && o.Type == "host" && o.Value != "" {
					wj.HostPin = o.Value
				}
			}
		}
		if t, ok := parseHealthTime(rec.Started); ok {
			age := int64(now.Sub(t).Seconds())
			if age < 0 {
				age = 0
			}
			wj.QueueAgeSeconds = &age
		}
		for _, h := range in.Hosts {
			if !h.Drained {
				continue
			}
			if wj.HostPin != "" && wj.HostPin != h.Name {
				continue
			}
			if len(wj.RequiredLabels) > 0 && !slices.Contains(h.Labels, wj.RequiredLabels[0]) {
				continue
			}
			if wj.GPURequest > 0 && h.GPUCount < wj.GPURequest {
				continue
			}
			if wj.HostPin != "" || len(wj.RequiredLabels) > 0 || wj.GPURequest > 0 {
				wj.WaitingOnDrained = append(wj.WaitingOnDrained, h.Name)
			}
		}
		sort.Strings(wj.WaitingOnDrained)
		in.WaitingJobs = append(in.WaitingJobs, wj)
	}
	sort.Slice(in.WaitingJobs, func(i, j int) bool { return in.WaitingJobs[i].JobID < in.WaitingJobs[j].JobID })
	return in
}

func (d *daemon) capacityManager() (*capacity.Manager, error) {
	if d.state == "" {
		return capacity.Open("")
	}
	rt := d.runtime()
	rt.capacityInitMu.Lock()
	defer rt.capacityInitMu.Unlock()
	if rt.capacityMgr == nil {
		m, err := capacity.Open(filepath.Join(d.state, stateinventory.RootCapacity))
		if err != nil {
			return nil, err
		}
		rt.capacityMgr = m
	}
	return rt.capacityMgr, nil
}

func (d *daemon) capacityConfig() (client.CapacityConfig, error) {
	m, err := d.capacityManager()
	if err != nil {
		return client.CapacityConfig{}, err
	}
	return m.Config(), nil
}

func (d *daemon) setCapacityConfig(cfg client.CapacityConfig) (client.CapacityConfig, error) {
	m, err := d.capacityManager()
	if err != nil {
		return client.CapacityConfig{}, err
	}
	return m.SetConfig(cfg)
}

func (d *daemon) capacityHistoryInput() (capacity.History, error) {
	m, err := d.capacityManager()
	if err != nil {
		return capacity.History{}, err
	}
	return m.History(), nil
}

func (d *daemon) capacityHealthDiagnostics(now time.Time) capacity.Diagnostics {
	m, err := d.capacityManager()
	if err != nil {
		return capacity.Diagnostics{Status: "unknown"}
	}
	return m.Diagnostics(now)
}

func (d *daemon) queryCapacityHistory(q client.CapacityHistoryQuery, now time.Time) (client.CapacityHistoryResponse, error) {
	m, err := d.capacityManager()
	if err != nil {
		return client.CapacityHistoryResponse{}, err
	}
	return m.Query(q, now)
}

func (d *daemon) sampleCapacityHistory(now time.Time, trigger string) (client.CapacitySampleResult, error) {
	m, err := d.capacityManager()
	if err != nil {
		return client.CapacitySampleResult{}, err
	}
	return m.Sample(now, trigger, d.buildCapacitySample)
}

// buildCapacitySample captures one frozen bounded sample. It performs no
// mutation of jobs, quotas, leases, drains, or placement.
func (d *daemon) buildCapacitySample(now time.Time, cfg client.CapacityConfig) (client.CapacitySample, error) {
	if hook := d.runtime().capacitySampleHook; hook != nil {
		hook()
	}
	snap, err := d.capacitySnapshot(now)
	if err != nil {
		return client.CapacitySample{}, err
	}
	hosts, truncated := d.capacitySampleHosts(now, cfg.History.MaxHosts)
	return capacity.BuildSample(now, cfg, snap, hosts, truncated), nil
}

// capacitySampleHosts snapshots the bounded per-host rows sorted by name.
func (d *daemon) capacitySampleHosts(now time.Time, maxHosts int) ([]client.CapacitySampleHost, bool) {
	if d == nil || d.hosts == nil {
		return []client.CapacitySampleHost{}, false
	}
	r := d.hosts
	r.mu.Lock()
	phosts := r.placementHostsLocked()
	live := map[string]bool{}
	for _, ph := range phosts {
		if h, ok := r.hosts[ph.Name]; ok {
			live[ph.Name] = r.liveLocked(h)
		}
	}
	r.mu.Unlock()
	out := make([]client.CapacitySampleHost, 0, len(phosts))
	truncated := false
	for _, ph := range phosts {
		if maxHosts > 0 && len(out) >= maxHosts {
			truncated = true
			break
		}
		busy := 0
		for _, g := range ph.Gpus {
			if g.Busy {
				busy++
			}
		}
		health := strings.ToLower(strings.TrimSpace(ph.Health))
		switch health {
		case "healthy", "degraded", "unhealthy":
		default:
			health = "unknown"
		}
		out = append(out, client.CapacitySampleHost{
			Name: ph.Name, Live: live[ph.Name], Drained: ph.Drained, Disabled: ph.Disabled,
			Health: health, CPUCapacityMillis: ph.CPUCapacityMillis,
			MemoryCapacityBytes: ph.MemoryCapacityBytes, DiskCapacityBytes: ph.DiskCapacityBytes,
			MaxInFlight: ph.MaxInFlight, Gpus: len(ph.Gpus), GpuBusy: busy,
			InFlight: ph.InFlight, ReservedCPUMillis: ph.ReservedCPUMillis,
			ReservedMemoryBytes: ph.ReservedMemoryBytes, ReservedDiskBytes: ph.ReservedDiskBytes,
		})
	}
	return out, truncated
}

// startCapacityMonitor runs the bounded scheduled sampler loop. The first
// scheduled sample occurs one interval after enablement/startup; restarts do
// not backfill missed intervals and gaps stay explicit.
func (d *daemon) startCapacityMonitor() {
	if d.state == "" {
		return
	}
	rt := d.runtime()
	rt.capacityInitMu.Lock()
	if rt.capacityStarted {
		rt.capacityInitMu.Unlock()
		return
	}
	rt.capacityStarted = true
	rt.capacityInitMu.Unlock()
	go guard(func() {
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for now := range ticker.C {
			m, err := d.capacityManager()
			if err != nil {
				continue
			}
			if m.Due(now) {
				_, _ = d.sampleCapacityHistory(now, "scheduled")
			}
		}
	})
}

// placementPolicyContext builds the placement policy and frozen per-host
// history slice for the current capacity config. v1 or unreadable config
// returns the unchanged v1 policy with no predictive history.
func (d *daemon) placementPolicyContext(now time.Time) (placement.Policy, []placement.HistorySample) {
	ttl := placement.DefaultHeartbeatTTL
	if d != nil && d.hosts != nil && d.hosts.ttl > 0 {
		ttl = d.hosts.ttl
	}
	cfg := capacity.DefaultConfig()
	if d != nil && d.state != "" {
		if m, err := d.capacityManager(); err == nil {
			cfg = m.Config()
		}
	}
	policy := placement.PolicyForCapacity(ttl, cfg)
	if policy.Version != placement.PolicyVersionV2 {
		return policy, nil
	}
	hist, err := d.capacityHistoryInput()
	if err != nil {
		return policy, nil
	}
	return policy, capacity.PlacementHistory(hist.Samples)
}
