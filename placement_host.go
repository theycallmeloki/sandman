package main

// Host analysis and freshness evaluation for deterministic placement.
//
// Host snapshots are frozen inputs: analysis never reads the clock or
// mutates the registry, and every freshness/fallback decision is recorded
// on placementHostAnalysis for eligibility checks and explain projections.

import (
	"sort"
	"strings"
	"time"
)

type placementHostAnalysis struct {
	host              PlacementHost
	heartbeatAge      time.Duration
	heartbeatAgeKnown bool
	heartbeatFresh    bool

	metricsAge       time.Duration
	metricsAgeKnown  bool
	metricsFresh     bool
	capacityReported bool
	linkReported     bool

	healthAt       time.Time
	healthAge      time.Duration
	healthAgeKnown bool
	healthRaw      string
	healthState    string
	healthStale    bool
	healthRank     int
	healthPoints   int

	cacheAt          time.Time
	cacheAge         time.Duration
	cacheAgeKnown    bool
	cacheFresh       bool
	cacheReportState string

	freeGPUs       int
	freeGPUIndices []int
}

func placementAge(at, t time.Time) time.Duration {
	if t.IsZero() {
		return 0
	}
	d := at.Sub(t)
	if d < 0 {
		return 0
	}
	return d
}

func analyzePlacementHost(h PlacementHost, at time.Time, policy PlacementPolicy) placementHostAnalysis {
	a := placementHostAnalysis{host: h}
	if !h.Seen.IsZero() {
		a.heartbeatAge = placementAge(at, h.Seen)
		a.heartbeatAgeKnown = true
		if policy.HeartbeatTTL <= 0 {
			a.heartbeatFresh = true
		} else {
			a.heartbeatFresh = a.heartbeatAge < policy.HeartbeatTTL
		}
	} else if policy.HeartbeatTTL <= 0 {
		a.heartbeatFresh = true
	}

	metricsAt := h.MetricsReportedAt
	if metricsAt.IsZero() {
		// Compatibility: a host carrying capacity/link data without a
		// separate report timestamp is treated as reported with its
		// heartbeat. Stale timestamps remain explicitly stale.
		metricsAt = h.Seen
	}
	if !metricsAt.IsZero() {
		a.metricsAge = placementAge(at, metricsAt)
		a.metricsAgeKnown = true
		ttl := policy.MetricsTTL
		if ttl <= 0 {
			ttl = placementDefaultMetricsTTL
		}
		a.metricsFresh = a.metricsAge <= ttl
	}
	a.capacityReported = h.CPUCapacityMillis > 0 || h.MemoryCapacityBytes > 0 || h.DiskCapacityBytes > 0 || h.MaxInFlight > 0
	a.linkReported = h.LinkBytesPerSec > 0

	healthAt := h.HealthReportedAt
	if healthAt.IsZero() {
		healthAt = h.MetricsReportedAt
	}
	if healthAt.IsZero() {
		healthAt = h.Seen
	}
	a.healthRaw = strings.ToLower(strings.TrimSpace(h.Health))
	if !healthAt.IsZero() {
		a.healthAt = healthAt
		a.healthAge = placementAge(at, healthAt)
		a.healthAgeKnown = true
	}
	healthFresh := false
	if a.healthAgeKnown {
		ttl := policy.MetricsTTL
		if ttl <= 0 {
			ttl = placementDefaultMetricsTTL
		}
		healthFresh = a.healthAge <= ttl
	}
	switch a.healthRaw {
	case "healthy", "degraded", "unhealthy":
		if healthFresh {
			a.healthState = a.healthRaw
		} else {
			a.healthState = "unknown"
			a.healthStale = true
		}
	case "":
		a.healthState = "unknown"
	default:
		a.healthState = "unknown"
		a.healthStale = !healthFresh
	}
	switch a.healthState {
	case "healthy":
		a.healthRank, a.healthPoints = 2, placementWeightHealth
	case "degraded":
		a.healthRank, a.healthPoints = 1, placementWeightHealth/2
	case "unhealthy":
		a.healthRank, a.healthPoints = 3, 0
	default:
		a.healthState = "unknown"
		a.healthRank = 0
		a.healthPoints = placementRoundHalfUp(1, placementWeightHealth, 4) // 12.5 -> 13
	}

	cacheAt := h.CacheReportedAt
	if cacheAt.IsZero() {
		cacheAt = h.Seen
	}
	if !cacheAt.IsZero() {
		a.cacheAt = cacheAt
		a.cacheAge = placementAge(at, cacheAt)
		a.cacheAgeKnown = true
		ttl := policy.CacheTTL
		if ttl <= 0 {
			ttl = placementDefaultMetricsTTL
		}
		a.cacheFresh = a.cacheAge <= ttl
	}
	switch {
	case !h.CacheEnabled:
		a.cacheReportState = "disabled"
	case !a.cacheFresh:
		a.cacheReportState = "stale"
	default:
		a.cacheReportState = "fresh"
	}

	indices := make([]int, 0, len(h.Gpus))
	for _, g := range h.Gpus {
		if !g.Busy {
			indices = append(indices, g.Index)
		}
	}
	sort.Ints(indices)
	a.freeGPUIndices = indices
	a.freeGPUs = len(indices)
	return a
}

func placementFreshness(a *placementHostAnalysis) PlacementFreshness {
	f := PlacementFreshness{}
	if a.heartbeatAgeKnown {
		v := a.heartbeatAge.Seconds()
		f.HeartbeatAgeSeconds = &v
	}
	if a.capacityReported {
		if a.metricsAgeKnown {
			v := a.metricsAge.Seconds()
			f.CapacityAgeSeconds = &v
		}
		if a.metricsFresh {
			f.CapacityStatus = "fresh"
		} else {
			f.CapacityStatus = "stale"
		}
	} else {
		f.CapacityStatus = "unknown"
	}
	if a.linkReported {
		if a.metricsAgeKnown {
			v := a.metricsAge.Seconds()
			f.LinkAgeSeconds = &v
		}
		if a.metricsFresh {
			f.LinkStatus = "fresh"
		} else {
			f.LinkStatus = "stale"
		}
	} else {
		f.LinkStatus = "unknown"
	}
	if a.healthRaw != "" || a.healthAgeKnown {
		if a.healthAgeKnown {
			v := a.healthAge.Seconds()
			f.HealthAgeSeconds = &v
		}
	}
	if a.healthRaw == "" {
		f.HealthStatus = "unknown"
	} else if a.healthStale {
		f.HealthStatus = "stale"
	} else {
		f.HealthStatus = a.healthState
	}
	if a.cacheAgeKnown {
		v := a.cacheAge.Seconds()
		f.CacheAgeSeconds = &v
	}
	f.CacheStatus = a.cacheReportState
	return f
}
