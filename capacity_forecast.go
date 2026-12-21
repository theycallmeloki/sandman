package main

// Deterministic capacity forecast, diagnosis, and measured-vs-estimated
// labeling. Forecasts are pure bounded linear projections over selected
// contiguous recent history samples anchored on a known current observation;
// diagnosis is a read-only explanation of current observed pressure/waiting
// evidence. Missing/stale/insufficient history is explicit and never
// interpolated or treated as healthy zero. No projection gates admission,
// placement safety, quotas, leases, drains, or job state.

import (
	"fmt"
	"math"
	"math/big"
	"sort"
	"strings"
	"time"

	"sandman/client"
)

type CapacityDiagnosisHost struct {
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

type CapacityWaitingJob struct {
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

type CapacityDiagnosisInput struct {
	Hosts       []CapacityDiagnosisHost
	WaitingJobs []CapacityWaitingJob
}

func capacityDefaultParsed(parsed capacityConfigParsed) capacityConfigParsed {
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

// BuildCapacityReport deterministically builds the capacity report from a
// snapshot and clock value with history absent/disabled. Existing report
// fields keep their no-history semantics; additive forecast-policy, history
// status, projection details, and diagnosis fields are explicit.
func BuildCapacityReport(snap CapacitySnapshot, now time.Time) client.CapacityReport {
	return BuildCapacityReportWithHistory(snap, capacityHistoryInput{}, now)
}

// BuildCapacityReportWithHistory builds the deterministic report from a
// frozen snapshot and frozen history slice at one clock time. It performs no
// I/O, clock reads, or mutations.
func BuildCapacityReportWithHistory(snap CapacitySnapshot, hist capacityHistoryInput, now time.Time) client.CapacityReport {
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
			warnPct = diskPressureDefaultWarning
		}
		if critPct <= 0 {
			critPct = diskPressureDefaultCritical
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

func selectCapacityHistoryWindow(hist capacityHistoryInput, samples []client.CapacitySample, now time.Time, parsed capacityConfigParsed) ([]client.CapacitySample, string) {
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

func buildCapacityHistoryStatus(hist capacityHistoryInput, samples []client.CapacitySample, now time.Time, parsed capacityConfigParsed) client.CapacityHistoryStatus {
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

// ---- forecast series/projection ----

type capacitySeriesPoint struct {
	At    time.Time
	Value int64
}

type capacitySeriesSpec struct {
	CurrentKnown  bool
	Current       int64
	Warning       int64
	Critical      int64
	Unit          string
	Scale         float64 // display = internal / Scale
	HasMax        bool
	BoundsMin     int64
	BoundsMax     int64
	Points        []capacitySeriesPoint
	LimitChanged  bool
	MetricMissing bool
	Limitations   []string
}

func capacityDimensionUsage(u client.QuotaUsage, metric string) (int64, bool) {
	switch metric {
	case "concurrency":
		return int64(u.Concurrency), true
	case "cpuMillis":
		return u.CPUMillis, true
	case "memoryBytes":
		return u.MemoryBytes, true
	case "diskBytes":
		return u.DiskBytes, true
	case "gpus":
		return int64(u.GPUs), true
	default:
		return 0, false
	}
}

func capacityQuotaDimensionLimit(l client.QuotaLimits, metric string) (int64, bool) {
	switch metric {
	case "concurrency":
		return int64(l.Concurrency), true
	case "cpuMillis":
		return l.CPUMillis, true
	case "memoryBytes":
		return l.MemoryBytes, true
	case "diskBytes":
		return l.DiskBytes, true
	case "gpus":
		return int64(l.GPUs), true
	default:
		return 0, false
	}
}

func quotaScopeFromResource(resource string) (scope, name string, ok bool) {
	switch {
	case resource == "quota.fleet":
		return "fleet", "", true
	case strings.HasPrefix(resource, "quota.project/"):
		return "project", strings.TrimPrefix(resource, "quota.project/"), true
	case strings.HasPrefix(resource, "quota.pipeline/"):
		return "pipeline", strings.TrimPrefix(resource, "quota.pipeline/"), true
	case strings.HasPrefix(resource, "quota.workspace/"):
		return "workspace", strings.TrimPrefix(resource, "quota.workspace/"), true
	case strings.HasPrefix(resource, "quota.environment/"):
		return "environment", strings.TrimPrefix(resource, "quota.environment/"), true
	default:
		return "", "", false
	}
}

func capacityForecastSeriesSpec(f *client.CapacityForecast, snap CapacitySnapshot, windowSamples []client.CapacitySample, windowReason string, hist capacityHistoryInput, parsed capacityConfigParsed) (capacitySeriesSpec, bool) {
	spec := capacitySeriesSpec{}
	switch {
	case f.Resource == "storage" && f.Metric == "usedPercent":
		warn := int64(math.Round(func() float64 {
			v := snap.DiskPressure.Config.WarningPercent
			if v <= 0 {
				v = diskPressureDefaultWarning
			}
			return v * 100
		}()))
		crit := int64(math.Round(func() float64 {
			v := snap.DiskPressure.Config.CriticalPercent
			if v <= 0 {
				v = diskPressureDefaultCritical
			}
			return v * 100
		}()))
		spec = capacitySeriesSpec{
			CurrentKnown: snap.Storage.Known, Current: capacityPercentBasisPoints(snap.Storage.UsedPercent),
			Warning: warn, Critical: crit, Unit: "percent", Scale: 100, HasMax: true, BoundsMax: 10000,
		}
		if spec.CurrentKnown && len(windowSamples) > 0 {
			for _, s := range windowSamples {
				if !s.Storage.Known {
					spec.MetricMissing = true
					return spec, true
				}
				spec.Points = append(spec.Points, capacitySeriesPoint{At: parseCapacityTime(s.CollectedAt), Value: s.Storage.UsedPercentBasisPoints})
			}
		}
		return spec, true
	case f.Resource == "storage" && f.Metric == "usedInodePercent":
		warn := int64(math.Round(func() float64 {
			v := snap.DiskPressure.Config.WarningPercent
			if v <= 0 {
				v = diskPressureDefaultWarning
			}
			return v * 100
		}()))
		crit := int64(math.Round(func() float64 {
			v := snap.DiskPressure.Config.CriticalPercent
			if v <= 0 {
				v = diskPressureDefaultCritical
			}
			return v * 100
		}()))
		spec = capacitySeriesSpec{
			CurrentKnown: snap.Storage.Known && snap.Storage.InodesKnown,
			Current:      capacityPercentBasisPoints(snap.Storage.UsedInodePercent),
			Warning:      warn, Critical: crit, Unit: "percent", Scale: 100, HasMax: true, BoundsMax: 10000,
		}
		if spec.CurrentKnown && len(windowSamples) > 0 {
			for _, s := range windowSamples {
				if !s.Storage.InodesKnown {
					spec.MetricMissing = true
					return spec, true
				}
				spec.Points = append(spec.Points, capacitySeriesPoint{At: parseCapacityTime(s.CollectedAt), Value: s.Storage.UsedInodePercentBasisPoints})
			}
		}
		return spec, true
	case f.Resource == "queue" && f.Metric == "oldestAgeSeconds":
		spec = capacitySeriesSpec{
			CurrentKnown: snap.QueueKnown && snap.OldestQueueAgeSeconds != nil,
			Warning:      int64(capacityQueueWarningAge.Seconds()), Critical: int64(capacityQueueCriticalAge.Seconds()),
			Unit: "seconds", Scale: 1, BoundsMin: 0,
			Limitations: []string{"queue age resets if the oldest queued job starts"},
		}
		if spec.CurrentKnown {
			spec.Current = *snap.OldestQueueAgeSeconds
		}
		if spec.CurrentKnown && len(windowSamples) > 0 {
			for _, s := range windowSamples {
				if !s.Queue.Known || !s.Queue.OldestAgeKnown {
					spec.MetricMissing = true
					return spec, true
				}
				spec.Points = append(spec.Points, capacitySeriesPoint{At: parseCapacityTime(s.CollectedAt), Value: s.Queue.OldestAgeSeconds})
			}
		}
		return spec, true
	case f.Resource == "gpu" && f.Metric == "utilization":
		spec = capacitySeriesSpec{
			CurrentKnown: snap.GPU.Known && snap.GPU.Total > 0,
			Warning:      9000, Critical: 0, Unit: "ratio", Scale: 10000, HasMax: true, BoundsMax: 10000,
			Limitations: []string{"GPU utilization is inventory/reservation utilization, not hardware kernel utilization"},
		}
		if spec.CurrentKnown {
			spec.Current = capacityRoundBasisPointsRatio(int64(snap.GPU.Busy), int64(snap.GPU.Total))
		}
		if spec.CurrentKnown && len(windowSamples) > 0 {
			for _, s := range windowSamples {
				if !s.GPU.Known || s.GPU.Total <= 0 {
					spec.MetricMissing = true
					return spec, true
				}
				spec.Points = append(spec.Points, capacitySeriesPoint{At: parseCapacityTime(s.CollectedAt), Value: s.GPU.BusyRatioBasisPoints})
			}
		}
		return spec, true
	default:
		scope, name, ok := quotaScopeFromResource(f.Resource)
		if !ok || f.Threshold <= 0 || f.Unit == "" {
			return spec, false
		}
		limit := int64(f.Threshold)
		current := int64(math.Round(f.Current))
		spec = capacitySeriesSpec{
			CurrentKnown: f.Status != "unknown",
			Current:      capacityRoundBasisPointsRatio(current, limit),
			Warning:      8000, Critical: 9500, Unit: "ratio", Scale: 10000, HasMax: true, BoundsMax: 10000,
			Limitations: []string{"quota limits can change; forecast uses the current effective limit"},
		}
		if !spec.CurrentKnown || len(windowSamples) == 0 {
			return spec, true
		}
		for _, s := range windowSamples {
			var row *client.CapacitySampleScope
			for i := range s.Scopes {
				if s.Scopes[i].Scope == scope && s.Scopes[i].Name == name {
					row = &s.Scopes[i]
					break
				}
			}
			if row == nil {
				spec.MetricMissing = true
				return spec, true
			}
			usage, ok := capacityDimensionUsage(row.Usage, f.Metric)
			if !ok {
				spec.MetricMissing = true
				return spec, true
			}
			lim, ok := capacityQuotaDimensionLimit(row.Limits, f.Metric)
			if !ok {
				spec.MetricMissing = true
				return spec, true
			}
			if lim != limit {
				spec.LimitChanged = true
			}
			spec.Points = append(spec.Points, capacitySeriesPoint{
				At: parseCapacityTime(s.CollectedAt), Value: capacityRoundBasisPointsRatio(usage, limit),
			})
		}
		return spec, true
	}
}

func capacityTrendReasonString(hist capacityHistoryInput, reason string) string {
	switch reason {
	case "disabled":
		if !hist.Configured {
			return "unknown: no historical samples"
		}
		return "unknown: history disabled"
	case "no_samples":
		return "unknown: no historical samples"
	case "insufficient":
		return "unknown: insufficient historical samples"
	case "stale":
		return "unknown: stale historical samples"
	case "gaps", "missing_metric":
		return "unknown: non-contiguous historical samples"
	case "current_unknown":
		return "unknown: current observation unavailable"
	default:
		return "unknown: no historical samples"
	}
}

func capacityProjectionUnknown(f *client.CapacityForecast, reason string, hist capacityHistoryInput, parsed capacityConfigParsed, limitation []string) (client.CapacityForecastProjection, string, string) {
	projReason := reason
	if f.Status == "unknown" {
		projReason = "current_unknown"
	}
	proj := client.CapacityForecastProjection{
		PolicyVersion:  client.CapacityForecastPolicyV1,
		Status:         "unknown",
		Reason:         projReason,
		Estimate:       "unknown",
		WindowSeconds:  int64(parsed.ForecastWindow.Seconds()),
		HorizonSeconds: int64(parsed.ForecastHorizon.Seconds()),
		Limitations:    append([]string(nil), limitation...),
	}
	if !hist.Enabled {
		proj.Reason = "history_disabled"
	} else if projReason == "current_unknown" {
		proj.Reason = "current_unknown"
	}
	trend := capacityTrendReasonString(hist, reason)
	if !hist.Enabled && !hist.Configured {
		trend = "unknown: no historical samples"
	} else if !hist.Enabled {
		trend = "unknown: history disabled"
	} else if projReason == "current_unknown" {
		trend = "unknown: current observation unavailable"
	} else if reason == "" {
		trend = "unknown: no historical samples"
	}
	return proj, trend, "unknown"
}

func buildCapacityForecastProjection(f *client.CapacityForecast, spec capacitySeriesSpec, hist capacityHistoryInput, parsed capacityConfigParsed, windowReason string, now time.Time) (client.CapacityForecastProjection, string, string) {
	if !hist.Enabled {
		return capacityProjectionUnknown(f, "disabled", hist, parsed, spec.Limitations)
	}
	if !spec.CurrentKnown || f.Status == "unknown" {
		return capacityProjectionUnknown(f, "current_unknown", hist, parsed, spec.Limitations)
	}
	if spec.MetricMissing {
		proj, trend, status := capacityProjectionUnknown(f, "missing_metric", hist, parsed, spec.Limitations)
		proj.SamplesUsed = len(spec.Points)
		proj.LimitChangedDuringWindow = spec.LimitChanged
		return proj, trend, status
	}
	if windowReason != "" && windowReason != "disabled" {
		proj, trend, status := capacityProjectionUnknown(f, windowReason, hist, parsed, spec.Limitations)
		proj.SamplesUsed = len(spec.Points)
		if len(spec.Points) > 0 {
			proj.FirstSampleAt = spec.Points[0].At.UTC().Format(time.RFC3339Nano)
			proj.LastSampleAt = spec.Points[len(spec.Points)-1].At.UTC().Format(time.RFC3339Nano)
		}
		proj.LimitChangedDuringWindow = spec.LimitChanged
		return proj, trend, status
	}
	if len(spec.Points) < parsed.MinSamples {
		reason := "insufficient"
		proj, trend, status := capacityProjectionUnknown(f, reason, hist, parsed, spec.Limitations)
		proj.SamplesUsed = len(spec.Points)
		if len(spec.Points) > 0 {
			proj.FirstSampleAt = spec.Points[0].At.UTC().Format(time.RFC3339Nano)
			proj.LastSampleAt = spec.Points[len(spec.Points)-1].At.UTC().Format(time.RFC3339Nano)
		}
		proj.LimitChangedDuringWindow = spec.LimitChanged
		return proj, trend, status
	}
	first := spec.Points[0].At
	// Exact least-squares slope in metric internal units per second.
	n := int64(len(spec.Points))
	sx := new(big.Rat)
	sy := new(big.Rat)
	sxy := new(big.Rat)
	sxx := new(big.Rat)
	for _, p := range spec.Points {
		x := new(big.Rat).SetFrac64(p.At.Sub(first).Nanoseconds(), int64(time.Second))
		y := new(big.Rat).SetInt64(p.Value)
		sx.Add(sx, x)
		sy.Add(sy, y)
		sxy.Add(sxy, new(big.Rat).Mul(x, y))
		sxx.Add(sxx, new(big.Rat).Mul(x, x))
	}
	num := new(big.Rat).Sub(new(big.Rat).Mul(big.NewRat(n, 1), sxy), new(big.Rat).Mul(sx, sy))
	den := new(big.Rat).Sub(new(big.Rat).Mul(big.NewRat(n, 1), sxx), new(big.Rat).Mul(sx, sx))
	slope := new(big.Rat)
	if den.Sign() != 0 {
		slope.Quo(num, den)
	}
	// Direction uses projected change over the forecast window against the
	// documented display precision (one internal unit = 0.01% / 1 BP / 1 sec).
	windowSeconds := parsed.ForecastWindow.Seconds()
	windowChange := new(big.Rat).Mul(slope, new(big.Rat).SetFloat64(windowSeconds))
	absChange := new(big.Rat).Abs(windowChange)
	direction := "flat"
	if absChange.Cmp(big.NewRat(1, 1)) > 0 {
		if slope.Sign() > 0 {
			direction = "rising"
		} else if slope.Sign() < 0 {
			direction = "falling"
		}
	}
	horizonSeconds := parsed.ForecastHorizon.Seconds()
	horizonRat := new(big.Rat).SetFloat64(horizonSeconds)
	currentRat := new(big.Rat).SetInt64(spec.Current)
	projected := new(big.Rat).Add(currentRat, new(big.Rat).Mul(slope, horizonRat))
	projected = clampCapacityRat(projected, spec)
	projectedInt := capacityRatRoundHalfUp(projected)
	// Worst positive-growth value in horizon determines projected status;
	// falling trends never clear current pressure.
	positiveSlope := new(big.Rat)
	if slope.Sign() > 0 {
		positiveSlope.Set(slope)
	}
	worst := new(big.Rat).Add(currentRat, new(big.Rat).Mul(positiveSlope, horizonRat))
	worst = clampCapacityRat(worst, spec)
	worstInt := capacityRatRoundHalfUp(worst)
	projStatus := capacityStatusFromThresholds(worstInt, spec.Warning, spec.Critical)
	thresholdCrossing := false
	var eta *int64
	if slope.Sign() > 0 {
		target := int64(0)
		if spec.Warning > 0 && spec.Current < spec.Warning && worstInt >= spec.Warning {
			target = spec.Warning
		} else if spec.Critical > 0 && spec.Current < spec.Critical && worstInt >= spec.Critical {
			target = spec.Critical
		}
		if target > spec.Current {
			thresholdCrossing = true
			delta := new(big.Rat).Sub(new(big.Rat).SetInt64(target), currentRat)
			if delta.Sign() > 0 {
				etaRat := new(big.Rat).Quo(delta, slope)
				secs := etaRat.Num().Int64() / etaRat.Denom().Int64()
				if etaRat.Num().Int64()%etaRat.Denom().Int64() != 0 || secs < 0 {
					// ceil exact seconds deterministically
					secs = capacityRatCeil(etaRat)
				}
				if secs < 0 {
					secs = 0
				}
				eta = &secs
			}
		}
	}
	projVal := float64(projectedInt) / spec.Scale
	slopeDisplay := new(big.Rat).Quo(slope, new(big.Rat).SetFloat64(spec.Scale))
	slopeFloat, _ := slopeDisplay.Float64()
	proj := client.CapacityForecastProjection{
		PolicyVersion:            client.CapacityForecastPolicyV1,
		Status:                   projStatus,
		Estimate:                 client.CapacityEstimateEstimated,
		Source:                   "linear_trend_v1",
		SamplesUsed:              len(spec.Points),
		SamplesMeasured:          len(spec.Points),
		WindowSeconds:            int64(parsed.ForecastWindow.Seconds()),
		HorizonSeconds:           int64(parsed.ForecastHorizon.Seconds()),
		FirstSampleAt:            spec.Points[0].At.UTC().Format(time.RFC3339Nano),
		LastSampleAt:             spec.Points[len(spec.Points)-1].At.UTC().Format(time.RFC3339Nano),
		SlopePerUnitSeconds:      slopeFloat,
		SlopeExact:               slopeDisplay.RatString(),
		Direction:                direction,
		ProjectedValue:           &projVal,
		EtaSeconds:               eta,
		ThresholdCrossing:        thresholdCrossing,
		LimitChangedDuringWindow: spec.LimitChanged,
		Limitations:              append([]string(nil), spec.Limitations...),
	}
	return proj, direction, projStatus
}

func clampCapacityRat(v *big.Rat, spec capacitySeriesSpec) *big.Rat {
	out := new(big.Rat).Set(v)
	min := new(big.Rat).SetInt64(spec.BoundsMin)
	if out.Cmp(min) < 0 {
		out.Set(min)
	}
	if spec.HasMax {
		max := new(big.Rat).SetInt64(spec.BoundsMax)
		if out.Cmp(max) > 0 {
			out.Set(max)
		}
	}
	return out
}

func capacityRatRoundHalfUp(r *big.Rat) int64 {
	if r == nil {
		return 0
	}
	num := new(big.Int).Set(r.Num())
	den := new(big.Int).Set(r.Denom())
	neg := num.Sign() < 0
	if neg {
		num.Neg(num)
	}
	num.Mul(num, big.NewInt(2))
	num.Add(num, den)
	num.Quo(num, new(big.Int).Mul(den, big.NewInt(2)))
	v := num.Int64()
	if neg {
		return -v
	}
	return v
}

func capacityRatCeil(r *big.Rat) int64 {
	if r == nil {
		return 0
	}
	num := new(big.Int).Set(r.Num())
	den := new(big.Int).Set(r.Denom())
	q := new(big.Int)
	m := new(big.Int)
	q.QuoRem(num, den, m)
	if m.Sign() > 0 {
		q.Add(q, big.NewInt(1))
	}
	return q.Int64()
}

func capacityStatusFromThresholds(value, warning, critical int64) string {
	if critical > 0 && value >= critical {
		return "critical"
	}
	if warning > 0 && value >= warning {
		return "warning"
	}
	return "ok"
}

func capacityStatusRank(status string) int {
	switch status {
	case "critical":
		return 3
	case "warning":
		return 2
	case "unknown":
		return 1
	default:
		return 0
	}
}

func worseCapacityStatus(a, b string) string {
	if capacityStatusRank(b) > capacityStatusRank(a) {
		return b
	}
	return a
}

func mergeCapacityForecastStatus(current, projected string) string {
	if current == "unknown" {
		return "unknown"
	}
	if projected == "unknown" {
		return current
	}
	return worseCapacityStatus(current, projected)
}

// capacityDiagnosisSnapshot collects bounded current diagnosis inputs from
// the active-job registry and host registry; it never scans job history or
// logs and never re-scores placement.
func (d *daemon) capacityDiagnosisSnapshot(now time.Time) CapacityDiagnosisInput {
	in := CapacityDiagnosisInput{Hosts: []CapacityDiagnosisHost{}, WaitingJobs: []CapacityWaitingJob{}}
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
			in.Hosts = append(in.Hosts, CapacityDiagnosisHost{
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
		wj := CapacityWaitingJob{JobID: rec.ID, Pipeline: rec.Pipeline, State: kind, Started: rec.Started}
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
			if len(wj.RequiredLabels) > 0 && !placementHostHasLabel(h.Labels, wj.RequiredLabels[0]) {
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

// ---- diagnosis ----

func buildCapacityDiagnosis(snap CapacitySnapshot, rep client.CapacityReport, histStatus client.CapacityHistoryStatus, hist capacityHistoryInput, now time.Time) client.CapacityDiagnosis {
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
		warnPct = diskPressureDefaultWarning
	}
	if critPct <= 0 {
		critPct = diskPressureDefaultCritical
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
		if wj.State == stateQueued && wj.Reason == "" && wj.GPURequest == 0 && len(wj.RequiredLabels) == 0 {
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
				if placementHostHasLabel(h.Labels, wj.RequiredLabels[0]) {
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

func parsedMinSamples(hist capacityHistoryInput) int {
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
