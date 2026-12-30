package capacity

import (
	"slices"
	"sort"
	"strings"
	"time"

	"sandman/client"
)

// ---- diagnosis ----

func buildCapacityDiagnosis(snap Snapshot, rep client.CapacityReport, histStatus client.CapacityHistoryStatus, hist History, now time.Time) client.CapacityDiagnosis {
	diag := client.CapacityDiagnosis{
		SchemaVersion: 1,
		GeneratedAt:   now.UTC().Format(time.RFC3339Nano),
		Status:        "ok",
		Findings:      []client.CapacityDiagnosisFinding{},
		Missing:       []string{},
	}
	add := func(f client.CapacityDiagnosisFinding) {
		if f.Source == "" {
			f.Source = client.CapacityMeasurementMeasured
		}
		if f.Evidence == nil {
			f.Evidence = map[string]any{}
		}
		f.Missing = uniqueStrings(f.Missing)
		diag.Findings = append(diag.Findings, f)
	}
	namesBounded := func(names []string, max int) ([]string, bool) {
		names = uniqueStrings(names)
		if len(names) > max {
			return names[:max], true
		}
		return names, false
	}
	requiredMissing := []string{}
	if !snap.Storage.Known {
		requiredMissing = append(requiredMissing, "storage.capacity")
	}
	if !snap.QueueKnown {
		requiredMissing = append(requiredMissing, "queue.age")
	}
	if !snap.Workers.Known {
		requiredMissing = append(requiredMissing, "worker.availability")
	}

	// Disk pressure admission pause and storage/inode pressure.
	warnPct := snap.DiskPressure.Config.WarningPercent
	critPct := snap.DiskPressure.Config.CriticalPercent
	if warnPct <= 0 {
		warnPct = DefaultDiskWarning
	}
	if critPct <= 0 {
		critPct = DefaultDiskCritical
	}
	if snap.DiskPressure.Enabled && snap.DiskPressure.PausedAdmissions {
		ev := map[string]any{
			"state": snap.DiskPressure.State, "admissionsPaused": true,
			"warningPercent": warnPct, "criticalPercent": critPct,
		}
		missing := []string{}
		if snap.Storage.Known {
			ev["usedPercent"] = snap.Storage.UsedPercent
			ev["freeBytes"] = snap.Storage.FreeBytes
		} else {
			missing = append(missing, "storage.capacity")
		}
		add(client.CapacityDiagnosisFinding{
			Code: "disk_pressure_admissions_paused", Severity: "critical", Scope: "fleet",
			Evidence: ev, Missing: missing,
			AdvisoryActions: []string{"resolve_disk_pressure"},
		})
	}
	if snap.Storage.Known {
		used := snap.Storage.UsedPercent
		if used >= critPct || (snap.DiskPressure.Enabled && snap.DiskPressure.State == client.DiskPressureStateCritical) {
			sev := "critical"
			ev := map[string]any{
				"usedPercent": used, "warningPercent": warnPct, "criticalPercent": critPct,
				"freeBytes": snap.Storage.FreeBytes, "totalBytes": snap.Storage.TotalBytes,
				"diskPressureState": snap.DiskPressure.State,
			}
			if snap.ReclaimableKnown {
				ev["reclaimableBytes"] = snap.ReclaimableBytes
			}
			add(client.CapacityDiagnosisFinding{
				Code: "storage_pressure", Severity: sev, Scope: "fleet", Evidence: ev,
				AdvisoryActions: []string{"resolve_disk_pressure"},
			})
		} else if used >= warnPct || (snap.DiskPressure.Enabled && snap.DiskPressure.State == client.DiskPressureStateWarning) {
			ev := map[string]any{
				"usedPercent": used, "warningPercent": warnPct, "criticalPercent": critPct,
				"freeBytes": snap.Storage.FreeBytes, "totalBytes": snap.Storage.TotalBytes,
				"diskPressureState": snap.DiskPressure.State,
			}
			if snap.ReclaimableKnown {
				ev["reclaimableBytes"] = snap.ReclaimableBytes
			}
			add(client.CapacityDiagnosisFinding{
				Code: "storage_pressure", Severity: "warning", Scope: "fleet", Evidence: ev,
				AdvisoryActions: []string{"resolve_disk_pressure"},
			})
		}
	}
	if snap.Storage.Known && snap.Storage.InodesKnown {
		used := snap.Storage.UsedInodePercent
		if used >= critPct {
			add(client.CapacityDiagnosisFinding{
				Code: "inode_pressure", Severity: "critical", Scope: "fleet",
				Evidence:        map[string]any{"usedInodePercent": used, "warningPercent": warnPct, "criticalPercent": critPct},
				AdvisoryActions: []string{"resolve_disk_pressure"},
			})
		} else if used >= warnPct {
			add(client.CapacityDiagnosisFinding{
				Code: "inode_pressure", Severity: "warning", Scope: "fleet",
				Evidence:        map[string]any{"usedInodePercent": used, "warningPercent": warnPct, "criticalPercent": critPct},
				AdvisoryActions: []string{"resolve_disk_pressure"},
			})
		}
	}

	// Quota waiting and saturation.
	if len(snap.Quota.WaitingJobs) > 0 {
		names := make([]string, 0, len(snap.Quota.WaitingJobs))
		for _, w := range snap.Quota.WaitingJobs {
			names = append(names, w.JobID)
		}
		bounded, trunc := namesBounded(names, 20)
		sev := "warning"
		if rep.Queue.OldestAgeSeconds != nil && time.Duration(*rep.Queue.OldestAgeSeconds)*time.Second >= capacityQueueCriticalAge {
			sev = "critical"
		}
		ev := map[string]any{
			"waitingCount":     len(snap.Quota.WaitingJobs),
			"defaultAdmission": snap.Quota.DefaultAdmission,
		}
		if rep.Queue.Known {
			ev["queued"] = rep.Queue.Queued
			if rep.Queue.OldestAgeSeconds != nil {
				ev["oldestAgeSeconds"] = *rep.Queue.OldestAgeSeconds
			}
		}
		if len(snap.Quota.Diagnostics) > 0 {
			n := len(snap.Quota.Diagnostics)
			if n > 5 {
				n = 5
			}
			diags := make([]map[string]any, 0, n)
			for _, d := range snap.Quota.Diagnostics[:n] {
				diags = append(diags, map[string]any{
					"scope": d.Scope, "name": d.Name, "dimension": d.Dimension,
					"limit": d.Limit, "usage": d.Usage, "requested": d.Requested,
					"admission": d.Admission,
				})
			}
			ev["diagnostics"] = diags
		}
		actions := []string{"review_quota_waiting", "review_quota_limits"}
		add(client.CapacityDiagnosisFinding{
			Code: "queue_quota_waiting", Severity: sev, Scope: "fleet",
			Evidence: ev, AffectedCount: len(snap.Quota.WaitingJobs),
			AffectedNames: bounded, NamesTruncated: trunc, AdvisoryActions: actions,
		})
	}
	for _, f := range rep.Forecasts {
		if !strings.HasPrefix(f.Resource, "quota.") || (f.Status != "warning" && f.Status != "critical") {
			continue
		}
		add(client.CapacityDiagnosisFinding{
			Code: "quota_saturation", Severity: f.Status, Scope: f.Resource,
			Evidence: map[string]any{
				"dimension": f.Metric, "current": f.Current, "limit": f.Threshold,
				"unit": f.Unit, "reason": f.Reason,
			},
			AdvisoryActions: []string{"review_quota_limits"},
		})
	}

	// Waiting/unplaceable jobs grouped by evidence-based cause.
	drainedByPipeline := map[string][]string{}
	labelByPipeline := map[string][]string{}
	gpuByPipeline := map[string][]string{}
	workerByPipeline := map[string][]string{}
	unplaceableByPipeline := map[string][]string{}
	slotNames := []string{}
	var slotOldest int64
	hasLiveHost := false
	freeGPUs := 0
	if snap.GPU.Known {
		freeGPUs = snap.GPU.Free
	}
	for _, h := range snap.Diagnosis.Hosts {
		if h.Live && !h.Drained && !h.Disabled {
			hasLiveHost = true
		}
	}
	for _, wj := range snap.Diagnosis.WaitingJobs {
		if wj.State == "queued" && wj.Reason == "" && wj.GPURequest == 0 && len(wj.RequiredLabels) == 0 {
			slotNames = append(slotNames, wj.JobID)
			if wj.QueueAgeSeconds != nil && *wj.QueueAgeSeconds > slotOldest {
				slotOldest = *wj.QueueAgeSeconds
			}
			continue
		}
		if len(wj.WaitingOnDrained) > 0 {
			drainedByPipeline[wj.Pipeline] = append(drainedByPipeline[wj.Pipeline], wj.JobID)
			continue
		}
		if wj.GPURequest > 0 && snap.GPU.Known && freeGPUs < wj.GPURequest {
			gpuByPipeline[wj.Pipeline] = append(gpuByPipeline[wj.Pipeline], wj.JobID)
			continue
		}
		if len(wj.RequiredLabels) > 0 {
			matched := false
			for _, h := range snap.Diagnosis.Hosts {
				if h.Drained || h.Disabled {
					continue
				}
				if slices.Contains(h.Labels, wj.RequiredLabels[0]) {
					matched = true
					break
				}
			}
			if !matched {
				labelByPipeline[wj.Pipeline] = append(labelByPipeline[wj.Pipeline], wj.JobID)
				continue
			}
		}
		if snap.Workers.Known && snap.Workers.Unavailable > 0 && !hasLiveHost {
			workerByPipeline[wj.Pipeline] = append(workerByPipeline[wj.Pipeline], wj.JobID)
			continue
		}
		unplaceableByPipeline[wj.Pipeline] = append(unplaceableByPipeline[wj.Pipeline], wj.JobID)
	}
	addGroup := func(m map[string][]string, code, sev string, ev func(pipeline string, names []string) map[string]any, missing []string, actions []string) {
		pipelines := make([]string, 0, len(m))
		for p := range m {
			pipelines = append(pipelines, p)
		}
		sort.Strings(pipelines)
		for _, pipeline := range pipelines {
			names := m[pipeline]
			bounded, trunc := namesBounded(names, 20)
			scope := "pipeline/" + pipeline
			if pipeline == "" {
				scope = "fleet"
			}
			add(client.CapacityDiagnosisFinding{
				Code: code, Severity: sev, Scope: scope, Evidence: ev(pipeline, names),
				Missing: append([]string(nil), missing...), AffectedCount: len(names),
				AffectedNames: bounded, NamesTruncated: trunc, AdvisoryActions: append([]string(nil), actions...),
			})
		}
	}
	addGroup(drainedByPipeline, "queue_drained_host", "warning", func(p string, names []string) map[string]any {
		return map[string]any{"pipeline": p, "waitingOnDrainedHost": true, "jobCount": len(names)}
	}, nil, []string{"undrain_host"})
	addGroup(labelByPipeline, "queue_label_mismatch", "warning", func(p string, names []string) map[string]any {
		return map[string]any{"pipeline": p, "requiredLabelUnsatisfied": true, "jobCount": len(names)}
	}, nil, []string{"review_placement_labels"})
	addGroup(gpuByPipeline, "queue_gpu_shortage", "warning", func(p string, names []string) map[string]any {
		ev := map[string]any{"pipeline": p, "gpuRequest": 1, "jobCount": len(names)}
		if snap.GPU.Known {
			ev["gpuTotal"] = snap.GPU.Total
			ev["gpuBusy"] = snap.GPU.Busy
			ev["gpuFree"] = snap.GPU.Free
		}
		return ev
	}, missingIf(!snap.GPU.Known, "gpu.inventory"), []string{"restore_worker_capacity"})
	addGroup(workerByPipeline, "queue_worker_unavailable", "warning", func(p string, names []string) map[string]any {
		return map[string]any{"pipeline": p, "jobCount": len(names), "workersUnavailable": snap.Workers.Unavailable}
	}, missingIf(!snap.Workers.Known, "worker.availability"), []string{"restore_worker_capacity"})
	addGroup(unplaceableByPipeline, "queue_placement_unplaceable", "warning", func(p string, names []string) map[string]any {
		ev := map[string]any{"pipeline": p, "jobCount": len(names), "explicitHostOverrideRejected": false}
		for _, wj := range snap.Diagnosis.WaitingJobs {
			if wj.Pipeline == p && wj.Reason != "" {
				ev["waitingReason"] = wj.Reason
				if wj.GPURequest > 0 {
					ev["gpuRequest"] = wj.GPURequest
				}
				if len(wj.RequiredLabels) > 0 {
					ev["requiredLabels"] = append([]string(nil), wj.RequiredLabels...)
				}
				if wj.HostPin != "" {
					ev["hostPin"] = wj.HostPin
				}
				break
			}
		}
		if !snap.Workers.Known {
			ev["workerAvailability"] = "unknown"
		}
		return ev
	}, missingIf(!snap.Workers.Known, "worker.availability"), []string{"review_placement_labels", "restore_worker_capacity"})
	if len(slotNames) > 0 {
		bounded, trunc := namesBounded(slotNames, 20)
		sev := "info"
		if slotOldest >= int64(capacityQueueWarningAge.Seconds()) {
			sev = "warning"
		}
		ev := map[string]any{"queued": len(slotNames), "oldestAgeSeconds": slotOldest}
		if rep.Queue.Known {
			ev["queueQueued"] = rep.Queue.Queued
			ev["queueRunning"] = rep.Queue.Running
		}
		add(client.CapacityDiagnosisFinding{
			Code: "queue_pipeline_slot", Severity: sev, Scope: "fleet", Evidence: ev,
			AffectedCount: len(slotNames), AffectedNames: bounded, NamesTruncated: trunc,
			AdvisoryActions: []string{"review_pipeline_parallelism"},
		})
	}

	// Worker stale/degraded health.
	var staleNames, degradedNames, unhealthyNames []string
	staleCount := 0
	for _, h := range snap.Diagnosis.Hosts {
		if h.MetricsStale || !h.Live {
			staleCount++
		}
	}
	for _, h := range snap.Diagnosis.Hosts {
		if h.MetricsStale || !h.Live {
			staleNames = append(staleNames, h.Name)
		}
		switch strings.ToLower(h.Health) {
		case "degraded":
			degradedNames = append(degradedNames, h.Name)
		case "unhealthy":
			unhealthyNames = append(unhealthyNames, h.Name)
		}
	}
	if staleCount > 0 {
		bounded, trunc := namesBounded(staleNames, 20)
		add(client.CapacityDiagnosisFinding{
			Code: "worker_metrics_stale", Severity: "warning", Scope: "fleet",
			Evidence: map[string]any{"hostsStale": staleCount, "hostsRegistered": rep.Workers.Registered},
			Missing:  nil, AffectedCount: staleCount, AffectedNames: bounded, NamesTruncated: trunc,
			AdvisoryActions: []string{"restore_worker_capacity"},
		})
	}
	if len(degradedNames)+len(unhealthyNames) > 0 {
		sev := "warning"
		if len(unhealthyNames) > 0 {
			sev = "critical"
		}
		bounded, trunc := namesBounded(append(append([]string{}, degradedNames...), unhealthyNames...), 20)
		ev := map[string]any{"degraded": len(degradedNames), "unhealthy": len(unhealthyNames)}
		add(client.CapacityDiagnosisFinding{
			Code: "worker_health_degraded", Severity: sev, Scope: "fleet", Evidence: ev,
			AffectedCount: len(degradedNames) + len(unhealthyNames),
			AffectedNames: bounded, NamesTruncated: trunc,
			AdvisoryActions: []string{"restore_worker_capacity"},
		})
	}

	// History state findings (advisory; never a scheduling outage).
	if histStatus.Configured && !histStatus.Enabled {
		add(client.CapacityDiagnosisFinding{
			Code: "history_disabled", Severity: "info", Scope: "fleet",
			Evidence: map[string]any{"enabled": false, "reason": "history_disabled"},
		})
	} else if histStatus.Enabled {
		switch histStatus.Status {
		case "stale":
			add(client.CapacityDiagnosisFinding{
				Code: "history_stale", Severity: "unknown", Scope: "fleet",
				Evidence: map[string]any{"status": histStatus.Status, "samples": histStatus.Samples, "lastSampleAt": histStatus.LastSampleAt, "gaps": histStatus.Gaps},
			})
		case "insufficient":
			add(client.CapacityDiagnosisFinding{
				Code: "history_insufficient", Severity: "info", Scope: "fleet",
				Evidence: map[string]any{"status": histStatus.Status, "samples": histStatus.Samples, "minSamples": parsedMinSamples(hist)},
			})
		}
	}

	// Missing required current observations.
	if len(requiredMissing) > 0 {
		ev := map[string]any{
			"storageKnown": snap.Storage.Known, "queueKnown": snap.QueueKnown,
			"workersKnown": snap.Workers.Known,
		}
		add(client.CapacityDiagnosisFinding{
			Code: "capacity_unknown", Severity: "unknown", Scope: "fleet",
			Evidence: ev, Missing: requiredMissing,
		})
	}
	if len(requiredMissing) > 0 {
		diag.Missing = append(diag.Missing, requiredMissing...)
	}
	for _, f := range diag.Findings {
		diag.Missing = append(diag.Missing, f.Missing...)
	}
	if hist.Enabled {
		diag.Missing = append(diag.Missing, histStatus.Missing...)
	}
	diag.Missing = uniqueStrings(diag.Missing)

	sort.SliceStable(diag.Findings, func(i, j int) bool {
		ri := capacityDiagnosisSeverityRank(diag.Findings[i].Severity)
		rj := capacityDiagnosisSeverityRank(diag.Findings[j].Severity)
		if ri != rj {
			return ri > rj
		}
		if diag.Findings[i].Code != diag.Findings[j].Code {
			return diag.Findings[i].Code < diag.Findings[j].Code
		}
		return diag.Findings[i].Scope < diag.Findings[j].Scope
	})
	if len(diag.Findings) > capacityHistoryMaxFindings {
		diag.Findings = diag.Findings[:capacityHistoryMaxFindings]
		diag.Truncated = true
	}
	critical, warning, unknown := false, false, false
	for _, f := range diag.Findings {
		switch f.Severity {
		case "critical":
			critical = true
		case "warning":
			warning = true
		case "unknown":
			unknown = true
		}
	}
	switch {
	case critical:
		diag.Status = "critical"
	case warning:
		diag.Status = "warning"
	case unknown || len(requiredMissing) > 0:
		diag.Status = "unknown"
	default:
		diag.Status = "ok"
	}
	return diag
}

func parsedMinSamples(hist History) int {
	p := capacityDefaultParsed(hist.Parsed)
	return p.MinSamples
}

func capacityDiagnosisSeverityRank(sev string) int {
	switch sev {
	case "critical":
		return 4
	case "warning":
		return 3
	case "unknown":
		return 2
	case "info":
		return 1
	default:
		return 0
	}
}

func missingIf(cond bool, code string) []string {
	if cond {
		return []string{code}
	}
	return nil
}
