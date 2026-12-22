package main

// Resource-evaluation factors for deterministic placement.
//
// Each factor builder is pure and consumes a frozen host analysis plus the
// normalized request. Missing or stale measurements never fabricate
// optimistic values: unknown dimensions are omitted from load ratios, stale
// cache reports contribute zero cached bytes, stale link rates fall back to
// the configured default and mark Stale, and history falls back to the
// documented default duration.

import (
	"sort"
	"time"
)

func placementUnknownMetrics(a *placementHostAnalysis, req PlacementRequest) []string {
	var unknown []string
	if a.host.CPUCapacityMillis <= 0 || !a.metricsFresh {
		unknown = append(unknown, "cpu")
	}
	if a.host.MemoryCapacityBytes <= 0 || !a.metricsFresh {
		unknown = append(unknown, "memory")
	}
	if a.host.DiskCapacityBytes <= 0 || !a.metricsFresh {
		unknown = append(unknown, "disk")
	}
	if a.host.MaxInFlight <= 0 || !a.metricsFresh {
		unknown = append(unknown, "slots")
	}
	wantGPU := req.GPURequest
	if wantGPU > 0 && len(a.host.Gpus) == 0 {
		unknown = append(unknown, "gpu")
	}
	return uniquePlacementStrings(unknown)
}

func uniquePlacementStrings(in []string) []string {
	seen := map[string]struct{}{}
	var out []string
	for _, s := range in {
		if s == "" {
			continue
		}
		if _, ok := seen[s]; ok {
			continue
		}
		seen[s] = struct{}{}
		out = append(out, s)
	}
	return out
}

func buildPlacementLoadFactor(a *placementHostAnalysis, req PlacementRequest, policy PlacementPolicy) (PlacementLoadFactor, placementFraction) {
	h := a.host
	loadWeight := policy.Weights.Load
	if loadWeight <= 0 {
		loadWeight = placementWeightLoad
	}
	f := PlacementLoadFactor{
		Dimensions:  map[string]PlacementLoadDimension{},
		InFlight:    maxInt(h.InFlight, 0),
		MaxInFlight: h.MaxInFlight,
		Weight:      loadWeight,
	}
	type ratioEntry struct {
		name string
		frac placementFraction
	}
	var ratios []ratioEntry
	var unknown []string
	add := func(name string, used, request, capacity int64, known bool) {
		if !known || capacity <= 0 {
			f.Dimensions[name] = PlacementLoadDimension{Known: false}
			unknown = append(unknown, name)
			return
		}
		if used < 0 {
			used = 0
		}
		if request < 0 {
			request = 0
		}
		frac := placementFraction{num: used + request, den: capacity}
		f.Dimensions[name] = PlacementLoadDimension{
			Known:            true,
			Ratio:            frac.String(),
			RatioBasisPoints: frac.basisPoints(),
			Used:             used,
			Request:          request,
			Capacity:         capacity,
		}
		ratios = append(ratios, ratioEntry{name: name, frac: frac})
	}

	cpuReq := maxInt64(req.CPURequestMillis, 0)
	cpuRes := maxInt64(h.ReservedCPUMillis, 0)
	add("cpu", cpuRes, cpuReq, h.CPUCapacityMillis, h.CPUCapacityMillis > 0 && a.metricsFresh)

	memReq := maxInt64(req.MemoryRequestBytes, 0)
	memRes := maxInt64(h.ReservedMemoryBytes, 0)
	add("memory", memRes, memReq, h.MemoryCapacityBytes, h.MemoryCapacityBytes > 0 && a.metricsFresh)

	diskReq := maxInt64(req.DiskRequestBytes, 0)
	diskRes := maxInt64(h.ReservedDiskBytes, 0)
	add("disk", diskRes, diskReq, h.DiskCapacityBytes, h.DiskCapacityBytes > 0 && a.metricsFresh)

	totalGPU := int64(len(h.Gpus))
	wantGPU := req.GPURequest
	if wantGPU < 0 {
		wantGPU = 0
	}
	if totalGPU > 0 {
		busy := int64(0)
		for _, g := range h.Gpus {
			if g.Busy {
				busy++
			}
		}
		add("gpu", busy, int64(wantGPU), totalGPU, true)
	} else if wantGPU > 0 {
		add("gpu", 0, int64(wantGPU), 0, false)
	}

	add("slots", int64(maxInt(h.InFlight, 0)), 1, int64(maxInt(h.MaxInFlight, 0)), h.MaxInFlight > 0 && a.metricsFresh)

	if len(ratios) == 0 {
		f.Fallback = true
		inFlight := maxInt(h.InFlight, 0)
		u := placementFraction{num: int64(inFlight), den: int64(inFlight + 1)}
		f.Utilization = u.String()
		f.UtilizationBasisPoints = u.basisPoints()
		f.Points = placementRoundHalfUp(u.den-u.num, int64(loadWeight), u.den)
		f.UnknownMetrics = uniquePlacementStrings(unknown)
		return f, u
	}
	best := ratios[0]
	for _, r := range ratios[1:] {
		if cmpPlacementFraction(r.frac, best.frac) > 0 {
			best = r
		}
	}
	f.MaxDimension = best.name
	u := best.frac
	if cmpPlacementFraction(u, placementFraction{num: 1, den: 1}) > 0 {
		u = placementFraction{num: 1, den: 1}
	}
	f.Utilization = u.String()
	f.UtilizationBasisPoints = u.basisPoints()
	if u.num >= u.den {
		f.Points = 0
	} else {
		f.Points = placementRoundHalfUp(u.den-u.num, int64(loadWeight), u.den)
	}
	f.UnknownMetrics = uniquePlacementStrings(unknown)
	return f, u
}

func buildPlacementCacheFactor(a *placementHostAnalysis, inputs []placementInput, inputBytes int64, policy PlacementPolicy) PlacementCacheFactor {
	f := PlacementCacheFactor{InputBytes: inputBytes, Weight: placementWeightCache, CacheStatus: "no_inputs"}
	if inputBytes <= 0 {
		f.CacheStatus = "no_inputs"
		return f
	}
	if !a.host.CacheEnabled {
		f.CacheStatus = "disabled"
		return f
	}
	if !a.cacheFresh {
		f.CacheStatus = "stale"
		return f
	}
	held := map[string]struct{}{}
	for _, d := range a.host.CacheDigests {
		if d != "" {
			held[d] = struct{}{}
		}
	}
	var cached int64
	for _, in := range inputs {
		if in.Digest == "" || in.SizeBytes <= 0 {
			continue
		}
		if _, ok := held[in.Digest]; ok {
			cached += in.SizeBytes
		}
	}
	if cached > inputBytes {
		cached = inputBytes
	}
	f.CachedBytes = cached
	f.CachedPercent = float64(placementRoundHalfUp(cached, 10000, inputBytes)) / 100
	f.Points = placementRoundHalfUp(cached, placementWeightCache, inputBytes)
	switch {
	case cached <= 0:
		f.CacheStatus = "miss"
	case cached >= inputBytes:
		f.CacheStatus = "hit"
	default:
		f.CacheStatus = "partial"
	}
	return f
}

func placementRateSourceRank(s string) int {
	switch s {
	case "measured":
		return 3
	case "configured":
		return 2
	default:
		return 1
	}
}

func buildPlacementTransferFactor(a *placementHostAnalysis, n *placementNormalizedRequest, cachedBytes int64, policy PlacementPolicy) (PlacementTransferFactor, placementFraction) {
	uncached := n.inputBytes - cachedBytes
	if uncached < 0 {
		uncached = 0
	}
	f := PlacementTransferFactor{UncachedBytes: uncached, Weight: placementWeightTransfer}
	hostRate := policy.DefaultLinkBytesPerSec
	hostSource := "default"
	stale := false
	if hostRate <= 0 {
		hostRate = placementDefaultLinkRateBytes
	}
	if a.host.LinkBytesPerSec > 0 {
		if a.metricsFresh {
			hostRate = a.host.LinkBytesPerSec
			hostSource = "measured"
		} else {
			stale = true
		}
	}
	sourceRate := policy.DefaultSourceReadBytesPerSec
	sourceSource := "default"
	if sourceRate <= 0 {
		sourceRate = placementDefaultSourceReadBytes
	}
	if n.req.SourceReadBytesPerSec > 0 {
		sourceRate = n.req.SourceReadBytesPerSec
		sourceSource = "configured"
	}
	rate := hostRate
	rateSource := hostSource
	if sourceRate < hostRate ||
		(sourceRate == hostRate && placementRateSourceRank(sourceSource) > placementRateSourceRank(hostSource)) {
		rate = sourceRate
		rateSource = sourceSource
	}
	if rate <= 0 {
		rate = placementDefaultLinkRateBytes
		rateSource = "default"
	}
	frac := placementFraction{num: uncached, den: rate}
	f.HostRateBytesPerSec = hostRate
	f.SourceRateBytesPerSec = sourceRate
	f.RateBytesPerSec = rate
	f.RateSource = rateSource
	f.HostRateSource = hostSource
	f.SourceRateSource = sourceSource
	f.EstimateSource = rateSource
	f.Stale = stale
	f.Seconds = float64(uncached) / float64(rate)
	f.SecondsExact = frac.String()
	return f, frac
}

func placementMedianMicros(samples []int64) int64 {
	if len(samples) == 0 {
		return 0
	}
	cp := append([]int64(nil), samples...)
	sort.Slice(cp, func(i, j int) bool { return cp[i] < cp[j] })
	mid := len(cp) / 2
	if len(cp)%2 == 1 {
		return cp[mid]
	}
	return (cp[mid-1] + cp[mid] + 1) / 2
}

func placementHistoryFor(host string, samples []PlacementDurationSample, at time.Time, policy PlacementPolicy) (int64, string, int) {
	window := policy.HistoryWindow
	if window <= 0 {
		window = placementHistoryWindow
	}
	maxSamples := policy.HistoryMaxSamples
	if maxSamples <= 0 {
		maxSamples = placementHistoryMaxSamples
	}
	minSamples := policy.HistoryMinSamples
	if minSamples <= 0 {
		minSamples = placementHistoryMinSamples
	}
	type sample struct {
		micros int64
		at     time.Time
	}
	var hostSamples, pipelineSamples []sample
	cutoff := at.Add(-window)
	for _, s := range samples {
		if s.DurationMicros < 0 || s.At.IsZero() {
			continue
		}
		if s.At.After(at) || s.At.Before(cutoff) {
			continue
		}
		sample := sample{micros: s.DurationMicros, at: s.At}
		pipelineSamples = append(pipelineSamples, sample)
		if host != "" && s.Host == host {
			hostSamples = append(hostSamples, sample)
		}
	}
	order := func(list []sample) []int64 {
		sort.Slice(list, func(i, j int) bool {
			if !list[i].at.Equal(list[j].at) {
				return list[i].at.After(list[j].at)
			}
			return list[i].micros < list[j].micros
		})
		if len(list) > maxSamples {
			list = list[:maxSamples]
		}
		out := make([]int64, len(list))
		for i, s := range list {
			out[i] = s.micros
		}
		return out
	}
	if hs := order(hostSamples); len(hs) >= minSamples {
		return placementMedianMicros(hs), "host", len(hs)
	}
	if ps := order(pipelineSamples); len(ps) >= minSamples {
		return placementMedianMicros(ps), "pipeline", len(ps)
	}
	def := policy.DefaultDatumDurationMicros
	if def <= 0 {
		def = placementDefaultDatumDurationMicros
	}
	return def, "default", 0
}

func buildPlacementQueueFactor(a *placementHostAnalysis, req PlacementRequest, durationMicros int64, durationSource string, policy PlacementPolicy) (PlacementQueueFactor, int64) {
	inFlight := maxInt(a.host.InFlight, 0)
	waiting := maxInt(a.host.WaitingOnHost, 0)
	maxIn := maxInt(a.host.MaxInFlight, 0)
	known := maxIn > 0 && a.metricsFresh
	pending := waiting
	if known {
		pending = inFlight + waiting + 1 - maxIn
		if pending < 0 {
			pending = 0
		}
	}
	delayMicros := int64(pending) * durationMicros
	f := PlacementQueueFactor{
		InFlight:                 inFlight,
		WaitingOnHost:            waiting,
		MaxInFlight:              maxIn,
		ConcurrencyKnown:         known,
		PendingAhead:             pending,
		EstimatedDurationSeconds: float64(durationMicros) / 1e6,
		DurationSource:           durationSource,
		QueueDelaySeconds:        float64(delayMicros) / 1e6,
		QueueDelayMicros:         delayMicros,
		Weight:                   placementWeightQueue,
	}
	return f, delayMicros
}

func buildPlacementHealthFactor(a *placementHostAnalysis) PlacementHealthFactor {
	f := PlacementHealthFactor{
		State:  a.healthState,
		Stale:  a.healthStale,
		Rank:   a.healthRank,
		Points: a.healthPoints,
		Weight: placementWeightHealth,
	}
	if !a.healthAt.IsZero() {
		f.ReportedAt = a.healthAt.UTC().Format(time.RFC3339Nano)
	}
	if a.healthAgeKnown {
		v := a.healthAge.Seconds()
		f.AgeSeconds = &v
	}
	return f
}

func buildPlacementAffinityFactor(h PlacementHost, terms []PlacementAffinityTerm, refs map[string]string) (PlacementAffinityFactor, placementFraction, int, int) {
	f := PlacementAffinityFactor{Total: len(terms), Weight: placementWeightAffinity}
	satisfied := 0
	for _, term := range terms {
		ok := placementTermSatisfied(h, term, refs)
		if ok {
			satisfied++
		}
		f.Terms = append(f.Terms, PlacementAffinityTermResult{Kind: term.Kind, Target: term.Target, Satisfied: ok})
	}
	f.Satisfied = satisfied
	if f.Total == 0 {
		f.Points = placementWeightAffinity
		return f, placementFraction{num: 1, den: 1}, 0, 0
	}
	f.Points = placementRoundHalfUp(int64(satisfied), placementWeightAffinity, int64(f.Total))
	f.Ratio = float64(satisfied) / float64(f.Total)
	return f, placementFraction{num: int64(satisfied), den: int64(f.Total)}, satisfied, f.Total
}
