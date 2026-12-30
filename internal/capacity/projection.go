package capacity

import (
	"math"
	"math/big"
	"strings"
	"time"

	"sandman/client"
)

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

func capacityForecastSeriesSpec(f *client.CapacityForecast, snap Snapshot, windowSamples []client.CapacitySample, windowReason string, hist History, parsed ParsedConfig) (capacitySeriesSpec, bool) {
	spec := capacitySeriesSpec{}
	switch {
	case f.Resource == "storage" && f.Metric == "usedPercent":
		warn := int64(math.Round(func() float64 {
			v := snap.DiskPressure.Config.WarningPercent
			if v <= 0 {
				v = DefaultDiskWarning
			}
			return v * 100
		}()))
		crit := int64(math.Round(func() float64 {
			v := snap.DiskPressure.Config.CriticalPercent
			if v <= 0 {
				v = DefaultDiskCritical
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
				v = DefaultDiskWarning
			}
			return v * 100
		}()))
		crit := int64(math.Round(func() float64 {
			v := snap.DiskPressure.Config.CriticalPercent
			if v <= 0 {
				v = DefaultDiskCritical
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

func capacityTrendReasonString(hist History, reason string) string {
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

func capacityProjectionUnknown(f *client.CapacityForecast, reason string, hist History, parsed ParsedConfig, limitation []string) (client.CapacityForecastProjection, string, string) {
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

func buildCapacityForecastProjection(f *client.CapacityForecast, spec capacitySeriesSpec, hist History, parsed ParsedConfig, windowReason string, now time.Time) (client.CapacityForecastProjection, string, string) {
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
