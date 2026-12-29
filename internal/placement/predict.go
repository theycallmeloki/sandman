package placement

// Placement-policy-v2 predictive headroom resource evaluation.
//
// History selection and projection are deterministic and fail closed:
// non-contiguous, insufficient, or stale history never substitutes zero
// utilization for unknown evidence, and negative slopes are never
// subtracted from current load.

import (
	"fmt"
	"math/big"
	"sort"
	"time"

	"sandman/client"
)

func selectPlacementHistoryWindow(samples []HistorySample, at time.Time, window time.Duration, minSamples int, interval time.Duration) ([]HistorySample, string) {
	if len(samples) == 0 {
		return nil, "no_history_samples"
	}
	if window <= 0 {
		window = placementDefaultForecastWindow
	}
	if interval <= 0 {
		interval = placementDefaultForecastInterval
	}
	if minSamples <= 0 {
		minSamples = placementDefaultForecastMin
	}
	sorted := append([]HistorySample(nil), samples...)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].At.Before(sorted[j].At) })
	eligible := make([]HistorySample, 0, len(sorted))
	for _, s := range sorted {
		if s.At.After(at) {
			continue
		}
		eligible = append(eligible, s)
	}
	if len(eligible) == 0 {
		return nil, "insufficient_history"
	}
	maxGap := 2 * interval
	latest := eligible[len(eligible)-1].At
	if at.Sub(latest) > maxGap {
		return nil, "stale_history"
	}
	windowStart := at.Add(-window)
	start := len(eligible) - 1
	gapSeen := false
	prev := latest
	for i := len(eligible) - 2; i >= 0; i-- {
		if eligible[i].At.Before(windowStart) {
			break
		}
		if prev.Sub(eligible[i].At) > maxGap {
			gapSeen = true
			break
		}
		start = i
		prev = eligible[i].At
	}
	for i := start - 1; i >= 0; i-- {
		if eligible[i].At.Before(windowStart) {
			break
		}
		if eligible[i+1].At.Sub(eligible[i].At) > maxGap {
			gapSeen = true
			break
		}
	}
	suffix := eligible[start:]
	if len(suffix) < minSamples {
		if gapSeen {
			return suffix, "non_contiguous_history"
		}
		return suffix, "insufficient_history"
	}
	return suffix, ""
}

func placementHistorySlopeBP(points []placementSeriesPoint) *big.Rat {
	if len(points) < 2 {
		return new(big.Rat)
	}
	first := points[0].At
	n := int64(len(points))
	sx := new(big.Rat)
	sy := new(big.Rat)
	sxy := new(big.Rat)
	sxx := new(big.Rat)
	for _, p := range points {
		x := new(big.Rat).SetFrac64(p.At.Sub(first).Nanoseconds(), int64(time.Second))
		y := new(big.Rat).SetInt64(p.Value)
		sx.Add(sx, x)
		sy.Add(sy, y)
		sxy.Add(sxy, new(big.Rat).Mul(x, y))
		sxx.Add(sxx, new(big.Rat).Mul(x, x))
	}
	num := new(big.Rat).Sub(new(big.Rat).Mul(big.NewRat(n, 1), sxy), new(big.Rat).Mul(sx, sy))
	den := new(big.Rat).Sub(new(big.Rat).Mul(big.NewRat(n, 1), sxx), new(big.Rat).Mul(sx, sx))
	if den.Sign() == 0 {
		return new(big.Rat)
	}
	return new(big.Rat).Quo(num, den)
}

func placementHostSampleForDimension(row HostSample, dim string) (int, bool) {
	switch dim {
	case "cpu":
		return row.CPURatioBP, row.CPUKnown
	case "memory":
		return row.MemoryRatioBP, row.MemoryKnown
	case "disk":
		return row.DiskRatioBP, row.DiskKnown
	case "gpu":
		return row.GPURatioBP, row.GPUKnown
	case "slots":
		return row.SlotsRatioBP, row.SlotsKnown
	default:
		return 0, false
	}
}

func findPlacementHostSample(sample HistorySample, host string) (HostSample, bool) {
	for _, h := range sample.Hosts {
		if h.Name == host {
			return h, true
		}
	}
	return HostSample{}, false
}

// buildPlacementPredictionFactor computes the v2 predicted-headroom factor
// from fresh contiguous per-host history. It never subtracts negative slopes,
// never substitutes zero utilization for unknown history, and never uses a
// stale sample as current. Unknown returns points=0.
func buildPlacementPredictionFactor(h Host, a *placementHostAnalysis, load LoadFactor, req Request, historyMicros int64, at time.Time, policy Policy) (*client.PlacementPredictionFactor, *big.Rat, string, string) {
	weight := policy.Weights.PredictedHeadroom
	if weight <= 0 {
		weight = placementWeightPrediction
	}
	mode := policy.PredictionMode
	if mode == "" {
		mode = client.CapacityPredictionAdvisory
	}
	interval := policy.ForecastSampleInterval
	if interval <= 0 {
		interval = placementDefaultForecastInterval
	}
	window := policy.ForecastWindow
	if window <= 0 {
		window = placementDefaultForecastWindow
	}
	horizon := policy.ForecastHorizon
	if horizon <= 0 {
		horizon = placementDefaultForecastHorizon
	}
	minSamples := policy.ForecastMinSamples
	if minSamples <= 0 {
		minSamples = placementDefaultForecastMin
	}
	effectiveHorizon := horizon.Seconds()
	if estimated := float64(historyMicros) / 1e6; estimated > 0 && estimated < effectiveHorizon {
		effectiveHorizon = estimated
	}
	factor := &client.PlacementPredictionFactor{
		Status:                  "unknown",
		EstimateSource:          "estimated_linear_trend_v1",
		CurrentSource:           client.CapacityMeasurementMeasured,
		PredictionMode:          mode,
		WindowSeconds:           window.Seconds(),
		HorizonSeconds:          horizon.Seconds(),
		EffectiveHorizonSeconds: effectiveHorizon,
		Weight:                  weight,
		Points:                  0,
		UnknownMetrics:          []string{},
	}
	// Consider only dimensions whose current value is known (after request).
	order := []string{"cpu", "memory", "disk", "gpu", "slots"}
	considered := make([]string, 0, len(order))
	for _, dim := range order {
		if d, ok := load.Dimensions[dim]; ok && d.Known {
			considered = append(considered, dim)
		}
	}
	factor.Dimensions = map[string]client.PlacementPredictionDimension{}
	windowSamples, winReason := selectPlacementHistoryWindow(req.CapacityHistory, at, window, minSamples, interval)
	latestAge := func() *float64 {
		if len(req.CapacityHistory) == 0 {
			return nil
		}
		latest := time.Time{}
		for _, s := range req.CapacityHistory {
			if s.At.After(at) {
				continue
			}
			if latest.IsZero() || s.At.After(latest) {
				latest = s.At
			}
		}
		if latest.IsZero() {
			return nil
		}
		v := at.Sub(latest).Seconds()
		if v < 0 {
			v = 0
		}
		return &v
	}()
	factor.LatestSampleAgeSeconds = latestAge
	reason := winReason
	if len(considered) == 0 {
		reason = "no_known_dimensions"
	}
	if winReason == "" && len(windowSamples) > 0 {
		factor.SamplesUsed = len(windowSamples)
		factor.FirstSampleAt = windowSamples[0].At.UTC().Format(time.RFC3339Nano)
		factor.LastSampleAt = windowSamples[len(windowSamples)-1].At.UTC().Format(time.RFC3339Nano)
	} else if len(windowSamples) > 0 {
		factor.SamplesUsed = len(windowSamples)
		factor.FirstSampleAt = windowSamples[0].At.UTC().Format(time.RFC3339Nano)
		factor.LastSampleAt = windowSamples[len(windowSamples)-1].At.UTC().Format(time.RFC3339Nano)
	}
	if reason != "" || len(considered) == 0 {
		for _, dim := range order {
			if _, ok := load.Dimensions[dim]; !ok {
				continue
			}
			reasonDim := reason
			if reasonDim == "" {
				reasonDim = "no_history"
			}
			factor.Dimensions[dim] = client.PlacementPredictionDimension{Known: false, Reason: reasonDim, Estimate: "unknown"}
			factor.UnknownMetrics = append(factor.UnknownMetrics, dim)
		}
		factor.Reason = reason
		if factor.Reason == "" {
			factor.Reason = "unknown"
		}
		rejectCode := "prediction_unknown"
		if reason == "stale_history" {
			rejectCode = "prediction_stale"
		}
		return factor, nil, "unknown", rejectCode
	}
	knownDims := 0
	maxCurrentBP := 0
	maxPredictedBP := 0
	var maxPredictedRat *big.Rat
	for _, dim := range considered {
		cur := load.Dimensions[dim]
		if cur.RatioBasisPoints > maxCurrentBP {
			maxCurrentBP = cur.RatioBasisPoints
		}
		points := make([]placementSeriesPoint, 0, len(windowSamples))
		missingMetric := false
		for _, s := range windowSamples {
			row, ok := findPlacementHostSample(s, h.Name)
			if !ok {
				missingMetric = true
				break
			}
			val, known := placementHostSampleForDimension(row, dim)
			if !known {
				missingMetric = true
				break
			}
			points = append(points, placementSeriesPoint{At: s.At, Value: int64(val)})
		}
		if missingMetric || len(points) < minSamples {
			factor.Dimensions[dim] = client.PlacementPredictionDimension{Known: false, Reason: "missing_history_metric", Estimate: "unknown", Samples: len(points)}
			factor.UnknownMetrics = append(factor.UnknownMetrics, dim)
			continue
		}
		slopeBP := placementHistorySlopeBP(points)
		positive := new(big.Rat)
		neg := slopeBP.Sign() < 0
		if slopeBP.Sign() > 0 {
			positive.Set(slopeBP)
		}
		effRat := new(big.Rat).SetFloat64(effectiveHorizon)
		predRat := new(big.Rat).Add(new(big.Rat).SetInt64(int64(cur.RatioBasisPoints)), new(big.Rat).Mul(positive, effRat))
		min := new(big.Rat)
		max := big.NewRat(10000, 1)
		if predRat.Cmp(min) < 0 {
			predRat.Set(min)
		}
		if predRat.Cmp(max) > 0 {
			predRat.Set(max)
		}
		// Round the bounded nonnegative prediction half up, keeping the
		// exact ratio available for ranking.
		rounded := new(big.Rat).Add(predRat, big.NewRat(1, 2))
		predBP := int(new(big.Int).Quo(rounded.Num(), rounded.Denom()).Int64())
		slopeDisplay := new(big.Rat).Quo(slopeBP, big.NewRat(10000, 1))
		slopeFloat, _ := slopeDisplay.Float64()
		factor.Dimensions[dim] = client.PlacementPredictionDimension{
			Known:                           true,
			CurrentUtilizationBasisPoints:   cur.RatioBasisPoints,
			SlopePerUnitSeconds:             fmt.Sprintf("%g", slopeFloat),
			SlopeExact:                      slopeDisplay.RatString(),
			NegativeSlopeNotApplied:         neg,
			PredictedUtilizationBasisPoints: predBP,
			Samples:                         len(points),
			Estimate:                        client.CapacityEstimateEstimated,
		}
		knownDims++
		if predBP > maxPredictedBP {
			maxPredictedBP = predBP
		}
		// Compare exact rational predicted utilization across dimensions
		// (internal units are basis points; divide by 10000 for the ratio).
		ratio := new(big.Rat).Quo(predRat, big.NewRat(10000, 1))
		if maxPredictedRat == nil || ratio.Cmp(maxPredictedRat) > 0 {
			maxPredictedRat = ratio
		}
	}
	factor.UnknownMetrics = uniquePlacementStrings(factor.UnknownMetrics)
	sort.Strings(factor.UnknownMetrics)
	factor.CurrentUtilizationBasisPoints = maxCurrentBP
	if knownDims == 0 {
		factor.Status = "unknown"
		factor.Reason = "missing_history_metric"
		return factor, nil, "unknown", "prediction_unknown"
	}
	factor.Status = "known"
	factor.Reason = ""
	factor.PredictedUtilizationBasisPoints = maxPredictedBP
	factor.PredictedUtilization = fmt.Sprintf("%d/10000", maxPredictedBP)
	factor.Points = placementRoundHalfUp(int64(10000-maxPredictedBP), int64(weight), 10000)
	if maxPredictedRat == nil {
		maxPredictedRat = new(big.Rat).SetFrac64(int64(maxPredictedBP), 10000)
	}
	return factor, maxPredictedRat, "known", ""
}

type placementSeriesPoint struct {
	At    time.Time
	Value int64
}
