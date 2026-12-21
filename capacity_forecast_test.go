package main

import (
	"encoding/json"
	"testing"
	"time"

	"sandman/client"
)

func forecastTestNow() time.Time {
	return time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
}

func forecastTestParsed() capacityConfigParsed {
	return capacityConfigParsed{
		SampleInterval: time.Minute, MaxAge: 168 * time.Hour,
		MaxBytes: 64 << 20, SegmentBytes: 1 << 20, MaxScopes: 256, MaxHosts: 256,
		ForecastWindow: time.Hour, ForecastHorizon: time.Hour, MinSamples: 3,
	}
}

func forecastSample(at time.Time, storageBP, inodeBP int64, queueAge int64, gpuBusy, gpuTotal int, quotaUsage, quotaLimit int) client.CapacitySample {
	return client.CapacitySample{
		SchemaVersion: 1,
		CollectedAt:   at.UTC().Format(time.RFC3339Nano),
		Trigger:       "scheduled",
		Measurement:   client.CapacityMeasurementMeasured,
		Missing:       []string{},
		Storage: client.CapacitySampleStorage{
			Known: true, UsedPercentBasisPoints: storageBP, TotalBytes: 1000, FreeBytes: 1000 - storageBP,
			InodesKnown: true, UsedInodePercentBasisPoints: inodeBP, ReclaimableKnown: true, ReclaimableBytes: 0,
		},
		Queue: client.CapacitySampleQueue{Known: true, OldestAgeKnown: true, OldestAgeSeconds: queueAge},
		GPU: client.CapacitySampleGPU{
			Known: true, Total: gpuTotal, Busy: gpuBusy,
			BusyRatioBasisPoints: capacityRoundBasisPointsRatio(int64(gpuBusy), int64(gpuTotal)),
		},
		Workers: client.CapacitySampleWorkers{
			Known: true, Registered: 2, Live: 2, ActiveJobs: 1,
		},
		DiskPressure: client.CapacitySampleDiskPressure{Enabled: true, State: client.DiskPressureStateNormal},
		Quota: client.CapacitySampleQuota{
			Enabled: true, DefaultAdmission: "refuse",
			FleetUsage: client.QuotaUsage{Concurrency: quotaUsage},
		},
		Scopes: []client.CapacitySampleScope{{
			Scope: "fleet", Limits: client.QuotaLimits{Concurrency: quotaLimit},
			Usage: client.QuotaUsage{Concurrency: quotaUsage},
		}},
	}
}

func forecastTestSnapshot() CapacitySnapshot {
	age := int64(30)
	return CapacitySnapshot{
		QueueKnown: true, Queued: 1, Running: 1, OldestQueueAgeSeconds: &age,
		Storage: client.StorageHealth{
			Known: true, TotalBytes: 1000, FreeBytes: 400, UsedPercent: 60.0,
			InodesKnown: true, UsedInodePercent: 20.0,
		},
		ReclaimableKnown: true, ReclaimableBytes: 0,
		DiskPressure: client.DiskPressureStatus{
			SchemaVersion: 1, Enabled: true, State: client.DiskPressureStateNormal,
			Config: client.DiskPressureConfig{WarningPercent: 85, CriticalPercent: 92, ResumePercent: 80},
		},
		GPU:     client.CapacityGPU{Known: true, Total: 10, Busy: 2, Free: 8},
		Workers: client.CapacityWorkers{Known: true, Registered: 2, Live: 2},
		Quota: client.QuotaStatus{
			SchemaVersion: 1, Enabled: true, DefaultAdmission: "refuse",
			Config:     client.QuotaConfig{Enabled: true, Fleet: client.QuotaLimits{Concurrency: 10}},
			FleetUsage: client.QuotaUsage{Concurrency: 6},
		},
	}
}

func forecastTestHistory(now time.Time, values [][6]int64) capacityHistoryInput {
	hist := capacityHistoryInput{
		Configured: true, Enabled: true, Parsed: forecastTestParsed(),
		Missing: []string{},
	}
	for i, v := range values {
		at := now.Add(-30*time.Second - time.Duration(len(values)-1-i)*time.Minute)
		hist.Samples = append(hist.Samples, forecastSample(at, v[0], v[1], v[2], int(v[3]), int(v[4]), int(v[5]), 10))
	}
	return hist
}

func TestBuildCapacityReportWithHistoryProjectionsAndLabels(t *testing.T) {
	now := forecastTestNow()
	// storage 50->55->60%, inodes 20->30->40%, queue 10->20->30s,
	// gpu 2->4->6/10, quota usage 2->4->6.
	hist := forecastTestHistory(now, [][6]int64{
		{5000, 2000, 10, 2, 10, 2},
		{5500, 3000, 20, 4, 10, 4},
		{6000, 4000, 30, 6, 10, 6},
	})
	snap := forecastTestSnapshot()
	rep := BuildCapacityReportWithHistory(snap, hist, now)
	rep2 := BuildCapacityReportWithHistory(snap, hist, now)
	b1, _ := json.Marshal(rep)
	b2, _ := json.Marshal(rep2)
	if string(b1) != string(b2) {
		t.Fatal("history report is not deterministic")
	}
	if rep.ForecastPolicyVersion != client.CapacityForecastPolicyV1 {
		t.Fatalf("policy version = %q", rep.ForecastPolicyVersion)
	}
	if rep.Status != "ok" {
		t.Fatalf("current snapshot status = %q, want ok", rep.Status)
	}
	if rep.ProjectedStatus != "critical" {
		t.Fatalf("projected status = %q, want critical", rep.ProjectedStatus)
	}
	if !rep.History.Configured || !rep.History.Enabled || !rep.History.Known || rep.History.Status != "known" ||
		rep.History.Samples != 3 || rep.History.TotalSamples != 3 || rep.History.Gaps != 0 || rep.History.Truncated {
		t.Fatalf("history status = %+v", rep.History)
	}
	for _, m := range rep.Missing {
		if m == "trend.history" || m == "trend.history.stale" || m == "trend.history.insufficient" {
			t.Fatalf("known history report still missing %s: %v", m, rep.Missing)
		}
	}
	byKey := map[string]client.CapacityForecast{}
	for _, f := range rep.Forecasts {
		byKey[f.Resource+"/"+f.Metric] = f
	}
	storageF, ok := byKey["storage/usedPercent"]
	if !ok {
		t.Fatal("missing storage forecast")
	}
	if storageF.Status != "ok" || storageF.ProjectedStatus != "critical" || storageF.CurrentSource != client.CapacityMeasurementMeasured ||
		storageF.Trend != "rising" || storageF.Horizon != "1h0m0s" {
		t.Fatalf("storage forecast = %+v", storageF)
	}
	p := storageF.Projection
	if p == nil || p.PolicyVersion != client.CapacityForecastPolicyV1 || p.Status != "critical" ||
		p.Estimate != client.CapacityEstimateEstimated || p.Source != "linear_trend_v1" ||
		p.SamplesUsed != 3 || p.SamplesMeasured != 3 || p.Direction != "rising" ||
		p.ProjectedValue == nil || *p.ProjectedValue != 100 || !p.ThresholdCrossing ||
		p.EtaSeconds == nil || *p.EtaSeconds != 300 {
		t.Fatalf("storage projection = %+v", p)
	}
	if p.WindowSeconds != 3600 || p.HorizonSeconds != 3600 || p.SlopePerUnitSeconds <= 0 || p.SlopeExact == "" {
		t.Fatalf("storage projection metadata = %+v", p)
	}
	if inodeF, ok := byKey["storage/usedInodePercent"]; !ok || inodeF.Projection == nil || inodeF.Projection.Status != "critical" ||
		inodeF.CurrentSource != client.CapacityMeasurementMeasured {
		t.Fatalf("inode forecast = %+v ok=%t", inodeF, ok)
	}
	queueF := byKey["queue/oldestAgeSeconds"]
	if queueF.Projection == nil || queueF.Projection.Direction != "rising" ||
		len(queueF.Projection.Limitations) == 0 || queueF.ProjectedStatus != "warning" {
		t.Fatalf("queue forecast = %+v", queueF)
	}
	gpuF := byKey["gpu/utilization"]
	if gpuF.Projection == nil || gpuF.Projection.Direction != "rising" ||
		len(gpuF.Projection.Limitations) == 0 || !containsSubstring(gpuF.Projection.Limitations[0], "kernel utilization") {
		t.Fatalf("gpu forecast = %+v", gpuF)
	}
	quotaF := byKey["quota.fleet/concurrency"]
	if quotaF.Projection == nil || quotaF.Projection.Direction != "rising" || quotaF.ProjectedStatus != "critical" {
		t.Fatalf("quota forecast = %+v", quotaF)
	}
	if rep.Diagnosis.SchemaVersion != 1 || rep.Diagnosis.Status != "ok" || len(rep.Diagnosis.Findings) != 0 {
		t.Fatalf("healthy diagnosis = %+v", rep.Diagnosis)
	}
}

func TestBuildCapacityReportWithHistoryUnknownStatesAndDirections(t *testing.T) {
	now := forecastTestNow()
	snap := forecastTestSnapshot()
	parsed := forecastTestParsed()

	// Configured but disabled preserves no-history compatibility fields while
	// adding explicit history status/missing codes.
	rep := BuildCapacityReportWithHistory(snap, capacityHistoryInput{Configured: true, Enabled: false, Parsed: parsed, Missing: []string{}}, now)
	if !containsString(rep.Missing, "trend.history") || !containsString(rep.Missing, "trend.history.disabled") {
		t.Fatalf("disabled missing = %v", rep.Missing)
	}
	storage := forecastByKey(rep, "storage/usedPercent")
	if storage.Trend != "unknown: history disabled" || storage.Horizon != "snapshot" || storage.Projection == nil ||
		storage.Projection.Estimate != "unknown" || storage.Projection.Status != "unknown" || storage.Projection.Reason != "history_disabled" {
		t.Fatalf("disabled storage forecast = %+v proj=%+v", storage, storage.Projection)
	}

	// Enabled with fewer than minSamples.
	insufficient := capacityHistoryInput{Configured: true, Enabled: true, Parsed: parsed, Missing: []string{}}
	for i := 0; i < 2; i++ {
		insufficient.Samples = append(insufficient.Samples, forecastSample(now.Add(-30*time.Second-time.Duration(1-i)*time.Minute), 5000, 2000, 10, 2, 10, 2, 10))
	}
	rep = BuildCapacityReportWithHistory(snap, insufficient, now)
	if !containsString(rep.Missing, "trend.history.insufficient") {
		t.Fatalf("insufficient missing = %v", rep.Missing)
	}
	storage = forecastByKey(rep, "storage/usedPercent")
	if storage.Trend != "unknown: insufficient historical samples" || storage.Projection == nil ||
		storage.Projection.Reason != "insufficient" || storage.Projection.SamplesUsed != 2 ||
		storage.Projection.Estimate != "unknown" || storage.Projection.ProjectedValue != nil {
		t.Fatalf("insufficient forecast = %+v proj=%+v", storage, storage.Projection)
	}

	// Stale latest sample.
	stale := forecastTestHistory(now.Add(-10*time.Minute), [][6]int64{{5000, 2000, 10, 2, 10, 2}, {5500, 3000, 20, 4, 10, 4}, {6000, 4000, 30, 6, 10, 6}})
	rep = BuildCapacityReportWithHistory(snap, stale, now)
	if !containsString(rep.Missing, "trend.history.stale") {
		t.Fatalf("stale missing = %v", rep.Missing)
	}
	storage = forecastByKey(rep, "storage/usedPercent")
	if storage.Trend != "unknown: stale historical samples" || storage.Projection == nil ||
		storage.Projection.Reason != "stale" || storage.Projection.Status != "unknown" {
		t.Fatalf("stale forecast = %+v proj=%+v", storage, storage.Projection)
	}

	// Gapped history leaves an isolated latest sample.
	gapped := capacityHistoryInput{Configured: true, Enabled: true, Parsed: parsed, Missing: []string{}}
	for i, at := range []time.Time{now.Add(-10 * time.Minute), now.Add(-9 * time.Minute), now.Add(-30 * time.Second)} {
		v := [][6]int64{{5000, 2000, 10, 2, 10, 2}, {5500, 3000, 20, 4, 10, 4}, {6000, 4000, 30, 6, 10, 6}}[i]
		gapped.Samples = append(gapped.Samples, forecastSample(at, v[0], v[1], v[2], int(v[3]), int(v[4]), int(v[5]), 10))
	}
	rep = BuildCapacityReportWithHistory(snap, gapped, now)
	if !containsString(rep.Missing, "trend.history.gaps") {
		t.Fatalf("gaps missing = %v", rep.Missing)
	}
	storage = forecastByKey(rep, "storage/usedPercent")
	if storage.Trend != "unknown: non-contiguous historical samples" || storage.Projection == nil ||
		storage.Projection.Reason != "gaps" {
		t.Fatalf("gaps forecast = %+v proj=%+v", storage, storage.Projection)
	}

	// Current observation unavailable even with good history.
	unknownSnap := snap
	unknownSnap.Storage.Known = false
	good := forecastTestHistory(now, [][6]int64{{5000, 2000, 10, 2, 10, 2}, {5500, 3000, 20, 4, 10, 4}, {6000, 4000, 30, 6, 10, 6}})
	rep = BuildCapacityReportWithHistory(unknownSnap, good, now)
	if !containsString(rep.Missing, "trend.history.current_unknown") || !containsString(rep.Missing, "storage.capacity") {
		t.Fatalf("current unknown missing = %v", rep.Missing)
	}
	storage = forecastByKey(rep, "storage/usedPercent")
	if storage.CurrentSource != "unknown" || storage.Trend != "unknown: current observation unavailable" ||
		storage.Projection == nil || storage.Projection.Reason != "current_unknown" || storage.Projection.ProjectedValue != nil {
		t.Fatalf("current unknown forecast = %+v proj=%+v", storage, storage.Projection)
	}

	// Falling trend never clears an already-current warning/critical.
	fallSnap := forecastTestSnapshot()
	fallSnap.Storage.UsedPercent = 86
	fallSnap.DiskPressure.State = client.DiskPressureStateWarning
	fallHist := forecastTestHistory(now, [][6]int64{{9000, 2000, 10, 2, 10, 2}, {8800, 2000, 10, 2, 10, 2}, {8600, 2000, 10, 2, 10, 2}})
	rep = BuildCapacityReportWithHistory(fallSnap, fallHist, now)
	storage = forecastByKey(rep, "storage/usedPercent")
	if storage.Status != "warning" || storage.ProjectedStatus != "warning" || storage.Trend != "falling" ||
		storage.Projection == nil || storage.Projection.Direction != "falling" ||
		storage.Projection.ThresholdCrossing || storage.Projection.EtaSeconds != nil ||
		storage.Projection.Status != "warning" {
		t.Fatalf("falling forecast = %+v proj=%+v", storage, storage.Projection)
	}

	// Flat direction.
	flatHist := forecastTestHistory(now, [][6]int64{{6000, 2000, 10, 2, 10, 2}, {6000, 2000, 10, 2, 10, 2}, {6000, 2000, 10, 2, 10, 2}})
	rep = BuildCapacityReportWithHistory(snap, flatHist, now)
	storage = forecastByKey(rep, "storage/usedPercent")
	if storage.Trend != "flat" || storage.Projection == nil || storage.Projection.Direction != "flat" ||
		storage.Projection.ProjectedValue == nil || *storage.Projection.ProjectedValue != 60 {
		t.Fatalf("flat forecast = %+v proj=%+v", storage, storage.Projection)
	}

	// Quota limit change is explicit and history usage is divided by the
	// current effective limit (not mixed with old limits).
	limitSnap := forecastTestSnapshot()
	limitSnap.Quota.Config.Fleet.Concurrency = 10
	limitSnap.Quota.FleetUsage.Concurrency = 6
	limitHist := forecastTestHistory(now, [][6]int64{{5000, 2000, 10, 2, 10, 2}, {5000, 2000, 10, 2, 10, 2}, {5000, 2000, 10, 2, 10, 2}})
	for i := range limitHist.Samples {
		limitHist.Samples[i].Scopes[0].Limits.Concurrency = 5
		limitHist.Samples[i].Scopes[0].Usage.Concurrency = i + 1
	}
	rep = BuildCapacityReportWithHistory(limitSnap, limitHist, now)
	quota := forecastByKey(rep, "quota.fleet/concurrency")
	if quota.Projection == nil || !quota.Projection.LimitChangedDuringWindow {
		t.Fatalf("quota limit change projection = %+v", quota.Projection)
	}
}

func TestCapacityDiagnosisFindingsEvidenceOrderingAndBounds(t *testing.T) {
	now := forecastTestNow()
	age := int64(60)
	snap := CapacitySnapshot{
		QueueKnown: true, Queued: 3, Running: 0, OldestQueueAgeSeconds: &age,
		Storage:          client.StorageHealth{Known: true, TotalBytes: 1000, FreeBytes: 50, UsedPercent: 95, InodesKnown: true, UsedInodePercent: 90},
		ReclaimableKnown: true, ReclaimableBytes: 10,
		DiskPressure: client.DiskPressureStatus{
			Enabled: true, State: client.DiskPressureStateCritical, PausedAdmissions: true, Reason: "critical",
			Config: client.DiskPressureConfig{WarningPercent: 85, CriticalPercent: 92, ResumePercent: 80},
		},
		GPU:     client.CapacityGPU{Known: true, Total: 2, Busy: 2, Free: 0},
		Workers: client.CapacityWorkers{Known: true, Registered: 2, Live: 1, Unavailable: 1},
		Quota: client.QuotaStatus{
			SchemaVersion: 1, Enabled: true, DefaultAdmission: "queue",
			Config:      client.QuotaConfig{Enabled: true, Fleet: client.QuotaLimits{Concurrency: 10}},
			FleetUsage:  client.QuotaUsage{Concurrency: 9},
			WaitingJobs: []client.QuotaWaitingJob{{JobID: "qjob-1", Pipeline: "web", Reason: "quota_concurrency"}},
			Diagnostics: []client.QuotaDiagnostic{{Scope: "fleet", Dimension: "concurrency", Limit: 10, Usage: 9, Requested: 2, Admission: "queue"}},
		},
		Diagnosis: CapacityDiagnosisInput{
			Hosts: []CapacityDiagnosisHost{
				{Name: "host-a", Live: false, Drained: false, Health: "unknown", Labels: []string{"batch"}, GPUCount: 2, GPUBusy: 2, MetricsStale: true},
				{Name: "host-b", Live: true, Drained: true, Health: "unhealthy", Labels: []string{"batch"}, GPUCount: 0},
				{Name: "host-c", Live: true, Drained: false, Health: "healthy", Labels: []string{"batch"}, GPUCount: 2},
			},
			WaitingJobs: []CapacityWaitingJob{
				{JobID: "job-drained", Pipeline: "web", State: "unplaced", Reason: "no eligible execution host", RequiredLabels: []string{"batch"}, WaitingOnDrained: []string{"host-b"}},
				{JobID: "job-gpu", Pipeline: "gpu-pipe", State: "unplaced", Reason: "no execution host with 2 free GPUs", GPURequest: 2},
				{JobID: "job-label", Pipeline: "label-pipe", State: "unplaced", Reason: "no execution host bearing placement label \"special\"", RequiredLabels: []string{"special"}},
				{JobID: "job-unplaceable", Pipeline: "web", State: "unplaced", Reason: "no eligible execution host"},
				{JobID: "job-slot", Pipeline: "slot-pipe", State: "queued", QueueAgeSeconds: &age},
			},
		},
	}
	hist := capacityHistoryInput{Configured: true, Enabled: false, Parsed: forecastTestParsed(), Missing: []string{}}
	rep := BuildCapacityReportWithHistory(snap, hist, now)
	diag := rep.Diagnosis
	if diag.SchemaVersion != 1 || diag.Status != "critical" || diag.Truncated {
		t.Fatalf("diagnosis = %+v", diag)
	}
	codes := map[string]client.CapacityDiagnosisFinding{}
	for _, f := range diag.Findings {
		codes[f.Code] = f
		if f.Source != client.CapacityMeasurementMeasured {
			t.Fatalf("finding %s source = %q", f.Code, f.Source)
		}
		if len(f.AdvisoryActions) == 0 && f.Code != "history_disabled" && f.Code != "capacity_unknown" {
			t.Fatalf("finding %s has no advisory action", f.Code)
		}
	}
	for _, want := range []string{
		"disk_pressure_admissions_paused", "storage_pressure", "inode_pressure",
		"quota_saturation", "queue_quota_waiting", "queue_drained_host",
		"queue_gpu_shortage", "queue_label_mismatch", "queue_placement_unplaceable",
		"queue_pipeline_slot", "worker_metrics_stale", "worker_health_degraded", "history_disabled",
	} {
		if _, ok := codes[want]; !ok {
			t.Errorf("diagnosis missing finding %q: %+v", want, diag.Findings)
		}
	}
	if codes["queue_quota_waiting"].AffectedCount != 1 || codes["queue_quota_waiting"].Evidence["waitingCount"] != 1 {
		t.Fatalf("quota waiting finding = %+v", codes["queue_quota_waiting"])
	}
	if codes["queue_drained_host"].Scope != "pipeline/web" {
		t.Fatalf("drained finding scope = %q", codes["queue_drained_host"].Scope)
	}
	// Deterministic severity/code/scope ordering.
	rank := func(s string) int {
		switch s {
		case "critical":
			return 4
		case "warning":
			return 3
		case "unknown":
			return 2
		case "info":
			return 1
		}
		return 0
	}
	for i := 1; i < len(diag.Findings); i++ {
		a, b := diag.Findings[i-1], diag.Findings[i]
		ra, rb := rank(a.Severity), rank(b.Severity)
		if ra < rb || (ra == rb && (a.Code > b.Code || (a.Code == b.Code && a.Scope > b.Scope))) {
			t.Fatalf("findings out of order at %d: %+v then %+v", i, a, b)
		}
	}

	// Missing required observations produce unknown status, never ok.
	missingSnap := CapacitySnapshot{Diagnosis: CapacityDiagnosisInput{}}
	rep = BuildCapacityReportWithHistory(missingSnap, capacityHistoryInput{Parsed: forecastTestParsed(), Missing: []string{}}, now)
	if rep.Diagnosis.Status != "unknown" {
		t.Fatalf("missing diagnosis status = %q", rep.Diagnosis.Status)
	}
	foundUnknown := false
	for _, f := range rep.Diagnosis.Findings {
		if f.Code == "capacity_unknown" {
			foundUnknown = true
			if !containsString(f.Missing, "storage.capacity") || !containsString(f.Missing, "queue.age") || !containsString(f.Missing, "worker.availability") {
				t.Fatalf("capacity_unknown missing = %v", f.Missing)
			}
		}
	}
	if !foundUnknown || !containsString(rep.Diagnosis.Missing, "storage.capacity") {
		t.Fatalf("missing diagnosis = %+v", rep.Diagnosis)
	}

	// Bounded findings truncate deterministically.
	bounded := forecastTestSnapshot()
	bounded.Diagnosis = CapacityDiagnosisInput{Hosts: []CapacityDiagnosisHost{{Name: "host-a", Live: true, Health: "healthy"}}}
	for i := 0; i < 105; i++ {
		pipeline := "p" + pad3(i)
		bounded.Diagnosis.WaitingJobs = append(bounded.Diagnosis.WaitingJobs, CapacityWaitingJob{
			JobID: "job-" + pipeline, Pipeline: pipeline, State: "unplaced", Reason: "no eligible execution host",
		})
	}
	rep = BuildCapacityReportWithHistory(bounded, capacityHistoryInput{Parsed: forecastTestParsed(), Missing: []string{}}, now)
	if !rep.Diagnosis.Truncated || len(rep.Diagnosis.Findings) != capacityHistoryMaxFindings {
		t.Fatalf("bounded diagnosis truncated=%t findings=%d", rep.Diagnosis.Truncated, len(rep.Diagnosis.Findings))
	}
}

func forecastByKey(rep client.CapacityReport, key string) client.CapacityForecast {
	for _, f := range rep.Forecasts {
		if f.Resource+"/"+f.Metric == key {
			return f
		}
	}
	return client.CapacityForecast{}
}

func containsSubstring(s, sub string) bool {
	return len(sub) == 0 || (len(s) >= len(sub) && indexString(s, sub) >= 0)
}

func indexString(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}

func pad3(n int) string {
	s := "000" + string(rune('0'+n/100)) + string(rune('0'+(n/10)%10)) + string(rune('0'+n%10))
	return s[len(s)-3:]
}
