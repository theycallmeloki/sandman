package capacity

import (
	"fmt"
	"sort"
	"time"

	"sandman/client"
)

// Deterministic capacity forecast, diagnosis, and measured-vs-estimated
// labeling. Forecasts are pure bounded linear projections over selected
// contiguous recent history samples anchored on a known current observation;
// diagnosis is a read-only explanation of current observed pressure/waiting
// evidence. Missing/stale/insufficient history is explicit and never
// interpolated or treated as healthy zero. No projection gates admission,
// placement safety, quotas, leases, drains, or job state.
type DiagnosisHost struct {
	Name         string
	Live         bool
	Drained      bool
	Disabled     bool
	Health       string
	Labels       []string
	GPUCount     int
	GPUBusy      int
	MaxInFlight  int
	InFlight     int
	MetricsStale bool
}

type WaitingJob struct {
	JobID            string
	Pipeline         string
	State            string
	Reason           string
	RequiredLabels   []string
	GPURequest       int
	HostPin          string
	Started          string
	QueueAgeSeconds  *int64
	WaitingOnDrained []string
}

type DiagnosisInput struct {
	Hosts       []DiagnosisHost
	WaitingJobs []WaitingJob
}

func capacityDefaultParsed(parsed ParsedConfig) ParsedConfig {
	if parsed.SampleInterval <= 0 {
		parsed.SampleInterval = time.Minute
	}
	if parsed.MaxAge <= 0 {
		parsed.MaxAge = 168 * time.Hour
	}
	if parsed.MaxBytes <= 0 {
		parsed.MaxBytes = capacityDefaultMaxBytes
	}
	if parsed.SegmentBytes <= 0 {
		parsed.SegmentBytes = capacityDefaultSegmentBytes
	}
	if parsed.MaxScopes <= 0 {
		parsed.MaxScopes = capacityDefaultMaxScopes
	}
	if parsed.MaxHosts <= 0 {
		parsed.MaxHosts = capacityDefaultMaxHosts
	}
	if parsed.ForecastWindow <= 0 {
		parsed.ForecastWindow = time.Hour
	}
	if parsed.ForecastHorizon <= 0 {
		parsed.ForecastHorizon = time.Hour
	}
	if parsed.MinSamples <= 0 {
		parsed.MinSamples = capacityDefaultMinSamples
	}
	return parsed
}

// BuildReport deterministically builds the capacity report from a
// snapshot and clock value with history absent/disabled. Existing report
// fields keep their no-history semantics; additive forecast-policy, history
// status, projection details, and diagnosis fields are explicit.
func BuildReport(snap Snapshot, now time.Time) client.CapacityReport {
	return BuildReportWithHistory(snap, History{}, now)
}

// BuildReportWithHistory builds the deterministic report from a
// frozen snapshot and frozen history slice at one clock time. It performs no
// I/O, clock reads, or mutations.
func BuildReportWithHistory(snap Snapshot, hist History, now time.Time) client.CapacityReport {
	parsed := capacityDefaultParsed(hist.Parsed)
	rep := buildCapacityReportBase(snap, now)
	rep.ForecastPolicyVersion = client.CapacityForecastPolicyV1
	rep.ProjectedStatus = rep.Status
	for i := range rep.Forecasts {
		rep.Forecasts[i].CurrentSource = client.CapacityMeasurementMeasured
		if rep.Forecasts[i].Status == "unknown" {
			rep.Forecasts[i].CurrentSource = "unknown"
		}
	}

	// Additive inode forecast when inode observation exists.
	if snap.Storage.Known && snap.Storage.InodesKnown {
		warnPct := snap.DiskPressure.Config.WarningPercent
		critPct := snap.DiskPressure.Config.CriticalPercent
		if warnPct <= 0 {
			warnPct = DefaultDiskWarning
		}
		if critPct <= 0 {
			critPct = DefaultDiskCritical
		}
		f := client.CapacityForecast{
			Resource: "storage", Metric: "usedInodePercent", Current: snap.Storage.UsedInodePercent,
			Threshold: critPct, Unit: "percent", Horizon: "snapshot", Trend: "unknown: no historical samples",
			Status: "ok", CurrentSource: client.CapacityMeasurementMeasured,
		}
		switch {
		case snap.Storage.UsedInodePercent >= critPct:
			f.Status = "critical"
		case snap.Storage.UsedInodePercent >= warnPct:
			f.Status = "warning"
		}
		f.Reason = fmt.Sprintf("%.1f%% inodes used (warning %.0f%%, critical %.0f%%)", snap.Storage.UsedInodePercent, warnPct, critPct)
		rep.Forecasts = append(rep.Forecasts, f)
		if f.Status == "warning" || f.Status == "critical" {
			rep.Warnings = append(rep.Warnings, "storage inodes "+f.Status+": "+f.Reason)
			sort.Strings(rep.Warnings)
		}
	}
	// Additive configured workspace/environment quota forecasts.
	if snap.Quota.Enabled || snap.Quota.Config.Enabled {
		for _, f := range capacityQuotaAdditiveForecasts(snap.Quota) {
			rep.Forecasts = append(rep.Forecasts, f)
			if f.Status == "warning" || f.Status == "critical" {
				rep.Warnings = append(rep.Warnings, fmt.Sprintf("%s %s %s: %s", f.Resource, f.Metric, f.Status, f.Reason))
			}
		}
	}
	if len(rep.Forecasts) > 0 {
		status := "ok"
		for _, f := range rep.Forecasts {
			if f.Status == "critical" {
				status = "critical"
				break
			}
			if f.Status == "warning" {
				status = "warning"
			}
		}
		if status == "ok" && (!snap.Storage.Known || !snap.QueueKnown || !snap.Workers.Known) {
			status = "unknown"
		}
		rep.Status = status
	}
	sort.Strings(rep.Warnings)
	sort.SliceStable(rep.Forecasts, func(i, j int) bool {
		if rep.Forecasts[i].Resource != rep.Forecasts[j].Resource {
			return rep.Forecasts[i].Resource < rep.Forecasts[j].Resource
		}
		return rep.Forecasts[i].Metric < rep.Forecasts[j].Metric
	})

	samples := append([]client.CapacitySample(nil), hist.Samples...)
	sort.SliceStable(samples, func(i, j int) bool {
		return parseCapacityTime(samples[i].CollectedAt).Before(parseCapacityTime(samples[j].CollectedAt))
	})
	histStatus := buildCapacityHistoryStatus(hist, samples, now, parsed)
	rep.History = histStatus

	windowSamples, windowReason := selectCapacityHistoryWindow(hist, samples, now, parsed)
	if hist.Enabled && windowReason == "" && len(windowSamples) > 0 {
		histStatus.Samples = len(windowSamples)
	}
	// Attach projections and adjust trends only when history is configured/
	// enabled; default no-history fields remain byte-compatible.
	for i := range rep.Forecasts {
		f := &rep.Forecasts[i]
		spec, ok := capacityForecastSeriesSpec(f, snap, windowSamples, windowReason, hist, parsed)
		if !ok {
			// Unknown/unhandled forecast still gets explicit projection state.
			spec = capacitySeriesSpec{CurrentKnown: false}
		}
		proj, trend, projStatus := buildCapacityForecastProjection(f, spec, hist, parsed, windowReason, now)
		projCopy := proj
		f.Projection = &projCopy
		f.ProjectedStatus = mergeCapacityForecastStatus(f.Status, projStatus)
		if hist.Enabled || hist.Configured {
			f.Trend = trend
			if hist.Enabled {
				if proj.Status != "unknown" {
					f.Horizon = parsed.ForecastHorizon.String()
				} else {
					f.Horizon = "unknown"
				}
			}
			if trend == "unknown: current observation unavailable" {
				f.CurrentSource = "unknown"
			}
		}
		if f.ProjectedStatus == "warning" || f.ProjectedStatus == "critical" {
			rep.ProjectedStatus = worseCapacityStatus(rep.ProjectedStatus, f.ProjectedStatus)
		}
	}

	// Missing/history codes: preserve legacy trend.history and only add
	// specific additive codes when config is explicit or history is enabled.
	if hist.Configured && !hist.Enabled {
		rep.Missing = append(rep.Missing, "trend.history.disabled")
	}
	if hist.Enabled {
		switch windowReason {
		case "stale":
			rep.Missing = append(rep.Missing, "trend.history.stale")
		case "insufficient", "no_samples":
			rep.Missing = append(rep.Missing, "trend.history.insufficient")
		case "gaps":
			rep.Missing = append(rep.Missing, "trend.history.gaps")
		case "current_unknown":
			rep.Missing = append(rep.Missing, "trend.history.current_unknown")
		}
		for _, f := range rep.Forecasts {
			if f.Projection != nil && f.Projection.Reason == "current_unknown" {
				rep.Missing = append(rep.Missing, "trend.history.current_unknown")
			}
			if f.Projection != nil && f.Projection.Reason == "missing_metric" {
				rep.Missing = append(rep.Missing, "trend.history.gaps")
			}
		}
	}
	rep.Missing = append(rep.Missing, hist.Missing...)
	if hist.Truncated {
		rep.Missing = append(rep.Missing, "capacity.history.truncated")
	}
	if hist.Enabled && histStatus.Known {
		filtered := rep.Missing[:0]
		for _, m := range rep.Missing {
			if m != "trend.history" {
				filtered = append(filtered, m)
			}
		}
		rep.Missing = filtered
	}
	rep.Missing = uniqueStrings(rep.Missing)

	rep.Diagnosis = buildCapacityDiagnosis(snap, rep, histStatus, hist, now)
	return rep
}

func capacityQuotaAdditiveForecasts(quota client.QuotaStatus) []client.CapacityForecast {
	var out []client.CapacityForecast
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
			out = append(out, quotaSaturationForecast(resource, d.name, d.current, d.limit, d.unit))
		}
	}
	workspaceNames := map[string]bool{}
	for n := range quota.Config.Workspaces {
		workspaceNames[n] = true
	}
	for n := range quota.WorkspaceLimits {
		workspaceNames[n] = true
	}
	names := make([]string, 0, len(workspaceNames))
	for n := range workspaceNames {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, name := range names {
		limits, ok := effectiveCapacityQuotaLimits(quota, "workspace", name)
		if !ok {
			continue
		}
		add("quota.workspace/"+name, limits, quota.WorkspaceUsage[name])
	}
	envNames := map[string]bool{}
	for n := range quota.Config.Environments {
		envNames[n] = true
	}
	for n := range quota.EnvironmentLimits {
		envNames[n] = true
	}
	names = names[:0]
	for n := range envNames {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, name := range names {
		limits, ok := effectiveCapacityQuotaLimits(quota, "environment", name)
		if !ok {
			continue
		}
		add("quota.environment/"+name, limits, quota.EnvironmentUsage[name])
	}
	return out
}

// ---- history status/window selection ----

func selectCapacityHistoryWindow(hist History, samples []client.CapacitySample, now time.Time, parsed ParsedConfig) ([]client.CapacitySample, string) {
	if !hist.Enabled {
		return nil, "disabled"
	}
	if len(samples) == 0 {
		return nil, "no_samples"
	}
	// Keep only samples not in the future.
	eligible := make([]client.CapacitySample, 0, len(samples))
	for _, s := range samples {
		at := parseCapacityTime(s.CollectedAt)
		if at.After(now) {
			continue
		}
		eligible = append(eligible, s)
	}
	if len(eligible) == 0 {
		return nil, "insufficient"
	}
	interval := parsed.SampleInterval
	maxGap := 2 * interval
	latest := parseCapacityTime(eligible[len(eligible)-1].CollectedAt)
	latestAge := now.Sub(latest)
	if latestAge < 0 {
		latestAge = 0
	}
	if latestAge > maxGap || latestAge > parsed.MaxAge {
		return nil, "stale"
	}
	windowStart := now.Add(-parsed.ForecastWindow)
	// Collect the contiguous suffix ending at the latest sample within the
	// forecast window. A gap splits the window.
	start := len(eligible) - 1
	gapSeen := false
	prev := latest
	for i := len(eligible) - 2; i >= 0; i-- {
		at := parseCapacityTime(eligible[i].CollectedAt)
		if at.Before(windowStart) {
			break
		}
		if prev.Sub(at) > maxGap {
			gapSeen = true
			break
		}
		start = i
		prev = at
	}
	// Detect any gap inside the window even when the suffix itself started
	// after it, so non-contiguous history is reported rather than hidden.
	for i := start - 1; i >= 0; i-- {
		at := parseCapacityTime(eligible[i].CollectedAt)
		if at.Before(windowStart) {
			break
		}
		next := parseCapacityTime(eligible[i+1].CollectedAt)
		if next.Sub(at) > maxGap {
			gapSeen = true
			break
		}
	}
	suffix := eligible[start:]
	if len(suffix) < parsed.MinSamples {
		if gapSeen {
			return suffix, "gaps"
		}
		return suffix, "insufficient"
	}
	if gapSeen {
		// A contiguous suffix of sufficient length is still usable; the gap
		// only bounds the suffix, not the selected contiguous window.
		return suffix, ""
	}
	return suffix, ""
}

func buildCapacityHistoryStatus(hist History, samples []client.CapacitySample, now time.Time, parsed ParsedConfig) client.CapacityHistoryStatus {
	st := client.CapacityHistoryStatus{
		SchemaVersion:    client.CapacityHistorySchemaVersion,
		Configured:       hist.Configured,
		Enabled:          hist.Enabled,
		Status:           "disabled",
		Samples:          0,
		TotalSamples:     len(samples),
		Window:           parsed.ForecastWindow.String(),
		WindowSeconds:    int64(parsed.ForecastWindow.Seconds()),
		SampleInterval:   parsed.SampleInterval.String(),
		Missing:          []string{},
		Truncated:        hist.Truncated,
		RetentionWarning: hist.RetentionWarning,
	}
	if !hist.Enabled {
		return st
	}
	st.Status = "unknown"
	if len(samples) == 0 {
		st.Status = "insufficient"
		st.Missing = append(st.Missing, "trend.history.insufficient")
		st.Missing = uniqueStrings(st.Missing)
		return st
	}
	latest := parseCapacityTime(samples[len(samples)-1].CollectedAt)
	age := now.Sub(latest)
	if age < 0 {
		age = 0
	}
	ageSec := int64(age.Seconds())
	st.LastSampleAt = samples[len(samples)-1].CollectedAt
	st.LastSampleAgeSeconds = &ageSec
	gaps := capacityHistoryGaps(samples, parsed.SampleInterval)
	st.Gaps = len(gaps)
	_, reason := selectCapacityHistoryWindow(hist, samples, now, parsed)
	windowSamples, _ := selectCapacityHistoryWindow(hist, samples, now, parsed)
	st.Samples = len(windowSamples)
	maxGap := 2 * parsed.SampleInterval
	switch reason {
	case "":
		st.Status = "known"
		st.Known = true
	case "stale":
		st.Status = "stale"
		st.Missing = append(st.Missing, "trend.history.stale")
	case "gaps":
		st.Status = "gaps"
		st.Missing = append(st.Missing, "trend.history.gaps")
	case "insufficient":
		st.Status = "insufficient"
		st.Missing = append(st.Missing, "trend.history.insufficient")
	case "disabled":
		st.Status = "disabled"
	default:
		st.Status = "unknown"
	}
	if age > maxGap && st.Status != "stale" {
		st.Status = "stale"
		st.Known = false
		st.Missing = append(st.Missing, "trend.history.stale")
	}
	st.Missing = uniqueStrings(st.Missing)
	return st
}
