package main

// Capacity-planning report: a deterministic projection from a point-in-time
// snapshot of storage, queue age/backlog, worker availability, GPU/cache
// inventory, quota usage/limits, and disk-pressure state. Missing
// observations and unavailable trend history are explicit; no metric is
// fabricated as a healthy zero. The builder is pure (same snapshot + time
// produces byte-identical JSON).

import (
	"fmt"
	"math"
	"net/http"
	"sort"
	"time"

	"sandman/client"
)

const (
	capacityQueueWarningAge  = 5 * time.Minute
	capacityQueueCriticalAge = 30 * time.Minute
)

type CapacitySnapshot struct {
	QueueKnown            bool
	Queued                int
	Running               int
	OldestQueueAgeSeconds *int64
	BacklogByPipeline     map[string]int
	Storage               client.StorageHealth
	ReclaimableKnown      bool
	ReclaimableBytes      int64
	DiskPressure          client.DiskPressureStatus
	Quota                 client.QuotaStatus
	Cache                 client.CapacityCache
	GPU                   client.CapacityGPU
	Workers               client.CapacityWorkers
	Diagnosis             CapacityDiagnosisInput
}

func quotaSaturationForecast(resource, metric string, current, limit int64, unit string) client.CapacityForecast {
	f := client.CapacityForecast{
		Resource: resource, Metric: metric, Current: float64(current), Threshold: float64(limit),
		Unit: unit, Status: "ok", Horizon: "snapshot", Trend: "unknown: no historical samples",
	}
	if limit <= 0 {
		f.Status = "unknown"
		f.Reason = "no limit configured"
		return f
	}
	ratio := float64(current) / float64(limit)
	switch {
	case ratio >= 0.95:
		f.Status = "critical"
	case ratio >= 0.80:
		f.Status = "warning"
	}
	f.Reason = fmt.Sprintf("current %d / limit %d (%.0f%% of %s limit)", current, limit, math.Round(ratio*100), metric)
	return f
}

func capacityQuotaForecasts(quota client.QuotaStatus) ([]client.CapacityForecast, []string) {
	var out []client.CapacityForecast
	var warnings []string
	add := func(resource string, limits client.QuotaLimits, usage client.QuotaUsage) {
		type dim struct {
			name    string
			current int64
			limit   int64
			unit    string
		}
		dims := []dim{
			{"concurrency", int64(usage.Concurrency), int64(limits.Concurrency), "jobs"},
			{"cpuMillis", usage.CPUMillis, limits.CPUMillis, "millis"},
			{"memoryBytes", usage.MemoryBytes, limits.MemoryBytes, "bytes"},
			{"diskBytes", usage.DiskBytes, limits.DiskBytes, "bytes"},
			{"gpus", int64(usage.GPUs), int64(limits.GPUs), "gpus"},
		}
		for _, d := range dims {
			if d.limit <= 0 {
				continue
			}
			f := quotaSaturationForecast(resource, d.name, d.current, d.limit, d.unit)
			out = append(out, f)
			if f.Status == "warning" || f.Status == "critical" {
				warnings = append(warnings, fmt.Sprintf("%s %s %s: %s", resource, d.name, f.Status, f.Reason))
			}
		}
	}
	if quota.Enabled || quota.Config.Enabled {
		fleetLimits := quota.Config.Fleet
		if l, ok := effectiveCapacityQuotaLimits(quota, "fleet", ""); ok {
			fleetLimits = l
		}
		add("quota.fleet", fleetLimits, quota.FleetUsage)
		projectNames := make([]string, 0, len(quota.Config.Projects))
		for name := range quota.Config.Projects {
			projectNames = append(projectNames, name)
		}
		sort.Strings(projectNames)
		for _, name := range projectNames {
			limits := quota.Config.Projects[name]
			if l, ok := effectiveCapacityQuotaLimits(quota, "project", name); ok {
				limits = l
			}
			add("quota.project/"+name, limits, quota.ProjectUsage[name])
		}
		pipelineNames := make([]string, 0, len(quota.Config.Pipelines))
		for name := range quota.Config.Pipelines {
			pipelineNames = append(pipelineNames, name)
		}
		sort.Strings(pipelineNames)
		for _, name := range pipelineNames {
			limits := quota.Config.Pipelines[name]
			if l, ok := effectiveCapacityQuotaLimits(quota, "pipeline", name); ok {
				limits = l
			}
			add("quota.pipeline/"+name, limits, quota.PipelineUsage[name])
		}
	}
	return out, warnings
}

// BuildCapacityReport deterministically builds the capacity report from a
// snapshot and clock value.
func buildCapacityReportBase(snap CapacitySnapshot, now time.Time) client.CapacityReport {
	rep := client.CapacityReport{
		SchemaVersion: client.CapacitySchemaVersion,
		GeneratedAt:   now.UTC().Format(time.RFC3339Nano),
		Status:        "ok",
		Usage: client.CapacityUsage{
			ActiveJobs: snap.Workers.ActiveJobs,
			Fleet:      snap.Quota.FleetUsage,
			Projects:   map[string]client.QuotaUsage{},
			Pipelines:  map[string]client.QuotaUsage{},
		},
		Queue: client.CapacityQueue{
			Known:             snap.QueueKnown,
			Queued:            snap.Queued,
			Running:           snap.Running,
			OldestAgeSeconds:  snap.OldestQueueAgeSeconds,
			BacklogByPipeline: map[string]int{},
		},
		Disk: client.CapacityDisk{
			Known:             snap.Storage.Known,
			TotalBytes:        snap.Storage.TotalBytes,
			FreeBytes:         snap.Storage.FreeBytes,
			UsedPercent:       snap.Storage.UsedPercent,
			InodesKnown:       snap.Storage.InodesKnown,
			UsedInodePercent:  snap.Storage.UsedInodePercent,
			ReclaimableKnown:  snap.ReclaimableKnown,
			ReclaimableBytes:  snap.ReclaimableBytes,
			DiskPressureState: snap.DiskPressure.State,
			AdmissionsPaused:  snap.DiskPressure.PausedAdmissions,
			WarningPercent:    snap.DiskPressure.Config.WarningPercent,
			CriticalPercent:   snap.DiskPressure.Config.CriticalPercent,
			ResumePercent:     snap.DiskPressure.Config.ResumePercent,
		},
		Cache:   snap.Cache,
		GPU:     snap.GPU,
		Workers: snap.Workers,
		Quota: client.CapacityQuota{
			Enabled:          snap.Quota.Enabled,
			DefaultAdmission: snap.Quota.DefaultAdmission,
			FleetLimits:      snap.Quota.Config.Fleet,
			ProjectLimits:    map[string]client.QuotaLimits{},
			PipelineLimits:   map[string]client.QuotaLimits{},
			OverrideCount:    len(snap.Quota.Config.Overrides),
		},
		Forecasts: []client.CapacityForecast{},
		Warnings:  []string{},
		Missing:   []string{},
	}
	for name, u := range snap.Quota.ProjectUsage {
		rep.Usage.Projects[name] = u
	}
	for name, u := range snap.Quota.PipelineUsage {
		rep.Usage.Pipelines[name] = u
	}
	for name, l := range snap.Quota.Config.Projects {
		rep.Quota.ProjectLimits[name] = l
	}
	for name, l := range snap.Quota.Config.Pipelines {
		rep.Quota.PipelineLimits[name] = l
	}
	for name, n := range snap.BacklogByPipeline {
		if n > 0 {
			rep.Queue.BacklogByPipeline[name] = n
		}
	}
	if !snap.Storage.Known {
		rep.Missing = append(rep.Missing, "storage.capacity")
	}
	if !snap.ReclaimableKnown {
		rep.Missing = append(rep.Missing, "storage.reclaimable")
	}
	if !snap.QueueKnown {
		rep.Missing = append(rep.Missing, "queue.age")
	}
	if !snap.Cache.Known {
		rep.Missing = append(rep.Missing, "cache.stats")
	}
	if !snap.GPU.Known {
		rep.Missing = append(rep.Missing, "gpu.inventory")
	}
	if !snap.Workers.Known {
		rep.Missing = append(rep.Missing, "worker.availability")
	}
	if !snap.Quota.Enabled {
		rep.Missing = append(rep.Missing, "quota.enforcement")
	}
	rep.Missing = append(rep.Missing, "trend.history")

	trend := "unknown: no historical samples"
	// Storage forecast / pressure warnings.
	warnPct := snap.DiskPressure.Config.WarningPercent
	critPct := snap.DiskPressure.Config.CriticalPercent
	if warnPct <= 0 {
		warnPct = diskPressureDefaultWarning
	}
	if critPct <= 0 {
		critPct = diskPressureDefaultCritical
	}
	if snap.Storage.Known {
		f := client.CapacityForecast{
			Resource: "storage", Metric: "usedPercent", Current: snap.Storage.UsedPercent,
			Threshold: critPct, Unit: "percent", Horizon: "snapshot", Trend: trend, Status: "ok",
		}
		switch {
		case snap.Storage.UsedPercent >= critPct || (snap.DiskPressure.Enabled && snap.DiskPressure.State == client.DiskPressureStateCritical):
			f.Status = "critical"
		case snap.Storage.UsedPercent >= warnPct || (snap.DiskPressure.Enabled && snap.DiskPressure.State == client.DiskPressureStateWarning):
			f.Status = "warning"
		}
		f.Reason = fmt.Sprintf("%.1f%% used (warning %.0f%%, critical %.0f%%)", snap.Storage.UsedPercent, warnPct, critPct)
		rep.Forecasts = append(rep.Forecasts, f)
		if f.Status == "warning" || f.Status == "critical" {
			rep.Warnings = append(rep.Warnings, "storage "+f.Status+": "+f.Reason)
		}
	} else {
		rep.Forecasts = append(rep.Forecasts, client.CapacityForecast{
			Resource: "storage", Metric: "usedPercent", Status: "unknown", Horizon: "unknown", Trend: trend,
			Reason: "storage capacity is unknown",
		})
	}
	if snap.QueueKnown && snap.OldestQueueAgeSeconds != nil {
		age := *snap.OldestQueueAgeSeconds
		f := client.CapacityForecast{
			Resource: "queue", Metric: "oldestAgeSeconds", Current: float64(age),
			Threshold: capacityQueueWarningAge.Seconds(), Unit: "seconds", Horizon: "snapshot", Trend: trend, Status: "ok",
		}
		switch {
		case time.Duration(age)*time.Second >= capacityQueueCriticalAge:
			f.Status = "critical"
		case time.Duration(age)*time.Second >= capacityQueueWarningAge:
			f.Status = "warning"
		}
		f.Reason = fmt.Sprintf("oldest queued job age %ds (warning %s, critical %s)",
			age, capacityQueueWarningAge, capacityQueueCriticalAge)
		rep.Forecasts = append(rep.Forecasts, f)
		if f.Status == "warning" || f.Status == "critical" {
			rep.Warnings = append(rep.Warnings, "queue "+f.Status+": "+f.Reason)
		}
	} else if !snap.QueueKnown {
		rep.Forecasts = append(rep.Forecasts, client.CapacityForecast{
			Resource: "queue", Metric: "oldestAgeSeconds", Status: "unknown", Horizon: "unknown", Trend: trend,
			Reason: "queue age is unknown",
		})
	}
	quotaForecasts, quotaWarnings := capacityQuotaForecasts(snap.Quota)
	rep.Forecasts = append(rep.Forecasts, quotaForecasts...)
	rep.Warnings = append(rep.Warnings, quotaWarnings...)

	if snap.GPU.Known && snap.GPU.Total > 0 {
		ratio := float64(snap.GPU.Busy) / float64(snap.GPU.Total)
		f := client.CapacityForecast{
			Resource: "gpu", Metric: "utilization", Current: ratio, Threshold: 0.90,
			Unit: "ratio", Horizon: "snapshot", Trend: trend, Status: "ok",
		}
		if ratio >= 0.90 {
			f.Status = "warning"
			rep.Warnings = append(rep.Warnings, fmt.Sprintf("gpu warning: %d/%d busy (%.0f%%)", snap.GPU.Busy, snap.GPU.Total, ratio*100))
		}
		f.Reason = fmt.Sprintf("%d of %d GPUs busy (%.0f%%)", snap.GPU.Busy, snap.GPU.Total, ratio*100)
		rep.Forecasts = append(rep.Forecasts, f)
	} else {
		rep.Forecasts = append(rep.Forecasts, client.CapacityForecast{
			Resource: "gpu", Metric: "utilization", Status: "unknown", Horizon: "unknown", Trend: trend,
			Reason: "GPU inventory is unknown or empty",
		})
	}
	if snap.Workers.Known {
		if snap.Workers.Unavailable > 0 {
			rep.Warnings = append(rep.Warnings, fmt.Sprintf("workers warning: %d registered worker(s) unavailable", snap.Workers.Unavailable))
		}
		if snap.Workers.Drained > 0 {
			rep.Warnings = append(rep.Warnings, fmt.Sprintf("workers warning: %d worker(s) drained from placement", snap.Workers.Drained))
		}
	}
	if snap.DiskPressure.Enabled {
		if snap.DiskPressure.State == client.DiskPressureStateCritical || snap.DiskPressure.PausedAdmissions {
			rep.Warnings = append(rep.Warnings, "disk pressure critical: "+snap.DiskPressure.Reason)
		} else if snap.DiskPressure.State == client.DiskPressureStateWarning {
			rep.Warnings = append(rep.Warnings, "disk pressure warning: "+snap.DiskPressure.Reason)
		}
	}

	sort.Slice(rep.Forecasts, func(i, j int) bool {
		if rep.Forecasts[i].Resource != rep.Forecasts[j].Resource {
			return rep.Forecasts[i].Resource < rep.Forecasts[j].Resource
		}
		return rep.Forecasts[i].Metric < rep.Forecasts[j].Metric
	})
	sort.Strings(rep.Warnings)
	sort.Strings(rep.Missing)

	for _, f := range rep.Forecasts {
		if f.Status == "critical" {
			rep.Status = "critical"
			break
		}
		if f.Status == "warning" {
			rep.Status = "warning"
		}
	}
	if rep.Status == "ok" && (!snap.Storage.Known || !snap.QueueKnown || !snap.Workers.Known) {
		rep.Status = "unknown"
	}
	return rep
}

func (d *daemon) capacitySnapshot(now time.Time) (CapacitySnapshot, error) {
	rep, err := d.healthReport(now)
	if err != nil {
		return CapacitySnapshot{}, err
	}
	qst, err := d.quotaStatus()
	if err != nil {
		return CapacitySnapshot{}, err
	}
	dp, err := d.diskPressureStatusNow()
	if err != nil {
		return CapacitySnapshot{}, err
	}
	snap := CapacitySnapshot{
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
	hist, err := d.capacityHistoryInput(now)
	if err != nil {
		return client.CapacityReport{}, &apiStatusError{status: http.StatusInternalServerError, code: "capacity_config_invalid", msg: err.Error()}
	}
	return BuildCapacityReportWithHistory(snap, hist, now), nil
}
