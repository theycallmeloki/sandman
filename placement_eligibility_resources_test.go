package main

import (
	"math/big"
	"reflect"
	"testing"
	"time"

	"sandman/client"
)

func placementFailureNames(fs []placementFailure) []string {
	out := make([]string, len(fs))
	for i, f := range fs {
		out[i] = f.Name
	}
	return out
}

func TestPlacementPolicyVersionConstantsMatchClient(t *testing.T) {
	if PlacementPolicyVersionV1 != client.CapacitySchedulingV1 ||
		PlacementPolicyVersionV2 != client.CapacitySchedulingV2 ||
		PlacementPolicyVersionV3 != client.CapacitySchedulingV3 {
		t.Fatalf("policy version constants drifted: v1=%q v2=%q v3=%q", PlacementPolicyVersionV1, PlacementPolicyVersionV2, PlacementPolicyVersionV3)
	}
	if PlacementSchemaVersionV1 != 1 {
		t.Fatalf("schema version = %d, want 1", PlacementSchemaVersionV1)
	}
}

func TestPlacementEligibilityHardConstraintParity(t *testing.T) {
	at := placementTestClock()
	policy := PlacementPolicyForTTL(30 * time.Second)
	failuresFor := func(host PlacementHost, req PlacementRequest) []placementFailure {
		t.Helper()
		a := analyzePlacementHost(host, at, policy)
		n := placementNormalizeRequest(req)
		return checkPlacementHard(&a, &n, policy)
	}

	t.Run("missing and stale heartbeat fail closed", func(t *testing.T) {
		missing := PlacementHost{Name: "h", Labels: []string{"zone"}, HealthReportedAt: at.Add(-2 * time.Second), MetricsReportedAt: at.Add(-5 * time.Second)}
		fs := failuresFor(missing, PlacementRequest{RequiredLabels: []string{"zone"}})
		if got := placementFailureNames(fs); !reflect.DeepEqual(got, []string{"stale_heartbeat"}) {
			t.Fatalf("missing heartbeat failures = %+v", fs)
		}
		if fs[0].Detail != "heartbeat missing" || fs[0].Observed != "missing" || fs[0].Requested != "30s" {
			t.Fatalf("missing heartbeat failure = %+v", fs[0])
		}

		stale := placementTestHost(at, PlacementHost{
			Name: "h", Labels: []string{"zone"}, Seen: at.Add(-40 * time.Second), Health: "healthy",
		})
		fs = failuresFor(stale, PlacementRequest{RequiredLabels: []string{"zone"}})
		if got := placementFailureNames(fs); !reflect.DeepEqual(got, []string{"stale_heartbeat"}) {
			t.Fatalf("stale heartbeat failures = %+v", fs)
		}
		if fs[0].Detail != "heartbeat age 40s > ttl 30s" || fs[0].Observed != "40s" || fs[0].Requested != "30s" {
			t.Fatalf("stale heartbeat failure = %+v", fs[0])
		}
	})

	t.Run("unhealthy rejects", func(t *testing.T) {
		host := placementTestHost(at, PlacementHost{Name: "h", Labels: []string{"zone"}, Health: "unhealthy"})
		fs := failuresFor(host, PlacementRequest{RequiredLabels: []string{"zone"}})
		if got := placementFailureNames(fs); !reflect.DeepEqual(got, []string{"unhealthy"}) {
			t.Fatalf("unhealthy failures = %+v", fs)
		}
		if fs[0].Detail != "worker reported health unhealthy" || fs[0].Observed != "unhealthy" || fs[0].Requested != "healthy or degraded" {
			t.Fatalf("unhealthy failure = %+v", fs[0])
		}
	})

	t.Run("label mismatch attributes job requirement", func(t *testing.T) {
		host := placementTestHost(at, PlacementHost{Name: "h", Labels: []string{"zone"}, Health: "healthy"})
		req := PlacementRequest{RequiredLabels: []string{"zone"}, RequireLabels: []string{"zone", "extra"}}
		fs := failuresFor(host, req)
		if got := placementFailureNames(fs); !reflect.DeepEqual(got, []string{"label_mismatch"}) {
			t.Fatalf("label failures = %+v", fs)
		}
		if fs[0].Detail != "missing required placement label(s): extra" || fs[0].Observed != "zone" ||
			fs[0].Requested != "extra,zone" || fs[0].Source != "job" {
			t.Fatalf("label failure = %+v", fs[0])
		}
		rej := placementRejectedFromFailures("h", fs)
		if rej.FailedConstraint != "label_mismatch" || rej.OverrideSource != "job" ||
			rej.Observed != "zone" || rej.Requested != "extra,zone" ||
			!reflect.DeepEqual(rej.Reasons, []string{"label_mismatch"}) {
			t.Fatalf("rejected candidate = %+v", rej)
		}
	})

	t.Run("GPU and capacity fit only reject known fresh values", func(t *testing.T) {
		gpuHost := placementTestHost(at, PlacementHost{
			Name: "h", Labels: []string{"zone"}, Health: "healthy",
			Gpus: []GpuInfo{{Index: 0}, {Index: 1, Busy: true}},
		})
		fs := failuresFor(gpuHost, PlacementRequest{RequiredLabels: []string{"zone"}, GPURequest: 2})
		if got := placementFailureNames(fs); !reflect.DeepEqual(got, []string{"insufficient_gpus"}) {
			t.Fatalf("gpu failures = %+v", fs)
		}
		if fs[0].Detail != "requires 2 free GPUs; worker has 1 of 2 free" || fs[0].Observed != "1" || fs[0].Requested != "2" {
			t.Fatalf("gpu failure = %+v", fs[0])
		}

		full := placementTestHost(at, PlacementHost{
			Name: "h", Labels: []string{"zone"}, Health: "healthy",
			CPUCapacityMillis: 1000, MemoryCapacityBytes: 1000, DiskCapacityBytes: 1000,
			ReservedCPUMillis: 700, ReservedMemoryBytes: 700, ReservedDiskBytes: 700,
		})
		fs = failuresFor(full, PlacementRequest{
			RequiredLabels:     []string{"zone"},
			CPURequestMillis:   400,
			MemoryRequestBytes: 400,
			DiskRequestBytes:   400,
		})
		if got := placementFailureNames(fs); !reflect.DeepEqual(got, []string{"insufficient_cpu", "insufficient_memory", "insufficient_disk"}) {
			t.Fatalf("capacity failures = %+v", fs)
		}
		if fs[0].Detail != "remaining cpu 300 < requested 400" || fs[0].Observed != "300" || fs[0].Requested != "400" {
			t.Fatalf("cpu failure = %+v", fs[0])
		}

		// Stale capacity skips size comparison and fails strict capacity only.
		stale := placementTestHost(at, PlacementHost{
			Name: "h", Labels: []string{"zone"}, Health: "healthy",
			CPUCapacityMillis: 1000, MetricsReportedAt: at.Add(-120 * time.Second),
		})
		fs = failuresFor(stale, PlacementRequest{RequiredLabels: []string{"zone"}, CPURequestMillis: 100, RequireCapacity: true})
		if got := placementFailureNames(fs); !reflect.DeepEqual(got, []string{"capacity_stale"}) {
			t.Fatalf("stale capacity failures = %+v", fs)
		}
		if fs[0].Detail != "capacity metric stale for cpu" || fs[0].Observed != "stale" || fs[0].Requested != "fresh capacity" {
			t.Fatalf("stale capacity failure = %+v", fs[0])
		}

		unknown := placementTestHost(at, PlacementHost{
			Name: "h", Labels: []string{"zone"}, Health: "healthy", Seen: at.Add(-time.Second),
		})
		fs = failuresFor(unknown, PlacementRequest{RequiredLabels: []string{"zone"}, CPURequestMillis: 100, RequireCapacity: true})
		if got := placementFailureNames(fs); !reflect.DeepEqual(got, []string{"capacity_unknown"}) {
			t.Fatalf("unknown capacity failures = %+v", fs)
		}
		if fs[0].Detail != "capacity unknown for cpu" || fs[0].Observed != "unknown" || fs[0].Requested != "advertised capacity" {
			t.Fatalf("unknown capacity failure = %+v", fs[0])
		}
	})

	t.Run("required affinity and avoids fail closed", func(t *testing.T) {
		host := placementTestHost(at, PlacementHost{Name: "h", Labels: []string{"zone"}, Health: "healthy"})
		req := PlacementRequest{
			RequiredLabels: []string{"zone"},
			AvoidHosts:     []string{"h"},
			RequiredAffinity: []PlacementAffinityTerm{
				{Kind: "prefer_host", Target: "other"},
				{Kind: "avoid_host", Target: "h"},
				{Kind: "bogus", Target: "x"},
			},
		}
		fs := failuresFor(host, req)
		want := []string{
			"required_anti_affinity_violated",
			"required_affinity_violated",
			"required_affinity_violated",
			"avoid_host",
		}
		if got := placementFailureNames(fs); !reflect.DeepEqual(got, want) {
			t.Fatalf("affinity failures = %+v", fs)
		}
		if fs[0].Detail != "required affinity avoid_host:h not satisfied" || fs[0].Observed != "h" || fs[0].Requested != "avoid_host:h" {
			t.Fatalf("anti-affinity failure = %+v", fs[0])
		}
		if fs[1].Detail != "required affinity bogus:x not satisfied" {
			t.Fatalf("unknown kind must fail closed: %+v", fs[1])
		}
		if fs[3].Detail != "host is listed in avoidHosts" || fs[3].Source != "job" || fs[3].Requested != "h" {
			t.Fatalf("avoid host failure = %+v", fs[3])
		}
		rej := placementRejectedFromFailures("h", fs)
		if !reflect.DeepEqual(rej.Reasons, want) || rej.FailedConstraint != want[0] ||
			rej.Detail != fs[0].Detail || rej.Observed != "h" || rej.Requested != "avoid_host:h" {
			t.Fatalf("multi-failure rejected candidate = %+v", rej)
		}
	})
}

func TestPlacementEligibilityTermSatisfactionParity(t *testing.T) {
	host := PlacementHost{Name: "h", Labels: []string{"zone"}}
	refs := map[string]string{"job": "h"}
	cases := []struct {
		term PlacementAffinityTerm
		want bool
	}{
		{PlacementAffinityTerm{Kind: "prefer_host", Target: "h"}, true},
		{PlacementAffinityTerm{Kind: "prefer_host", Target: "other"}, false},
		{PlacementAffinityTerm{Kind: "avoid_host", Target: "other"}, true},
		{PlacementAffinityTerm{Kind: "avoid_host", Target: "h"}, false},
		{PlacementAffinityTerm{Kind: "prefer_label", Target: "zone"}, true},
		{PlacementAffinityTerm{Kind: "avoid_label", Target: "gpu"}, true},
		{PlacementAffinityTerm{Kind: "colocate", Target: "job"}, true},
		{PlacementAffinityTerm{Kind: "colocate", Target: "missing"}, false},
		{PlacementAffinityTerm{Kind: "spread", Target: "job"}, false},
		{PlacementAffinityTerm{Kind: "spread", Target: "missing"}, true},
		{PlacementAffinityTerm{Kind: "unknown", Target: "best-effort"}, false},
	}
	for _, tc := range cases {
		if got := placementTermSatisfied(host, tc.term, refs); got != tc.want {
			t.Errorf("term %+v satisfied = %v, want %v", tc.term, got, tc.want)
		}
	}
}

func TestPlacementHostAnalysisFreshnessParity(t *testing.T) {
	at := placementTestClock()
	policy := PlacementPolicyForTTL(30 * time.Second)

	// Missing metrics report timestamp falls back to heartbeat; cache/health
	// fallbacks and free GPU ordering are deterministic.
	h := PlacementHost{
		Name: "h", Labels: []string{"zone"},
		Seen:              at.Add(-40 * time.Second),
		CPUCapacityMillis: 1000,
		Health:            "healthy", HealthReportedAt: at.Add(-2 * time.Second),
		CacheEnabled: true, CacheDigests: []string{"d"}, CacheReportedAt: at.Add(-5 * time.Second),
		Gpus: []GpuInfo{{Index: 2}, {Index: 0, Busy: true}, {Index: 1}},
	}
	a := analyzePlacementHost(h, at, policy)
	if !a.heartbeatAgeKnown || a.heartbeatFresh || a.heartbeatAge != 40*time.Second {
		t.Fatalf("heartbeat analysis = %+v", a)
	}
	if !a.metricsAgeKnown || !a.metricsFresh || a.metricsAge != 40*time.Second || !a.capacityReported {
		t.Fatalf("metrics fallback analysis = %+v", a)
	}
	if a.healthState != "healthy" || a.healthStale || a.healthRank != 2 || a.healthPoints != 50 {
		t.Fatalf("health analysis = %+v", a)
	}
	if a.cacheReportState != "fresh" || !a.cacheFresh {
		t.Fatalf("cache analysis = %+v", a)
	}
	if a.freeGPUs != 2 || !reflect.DeepEqual(a.freeGPUIndices, []int{1, 2}) {
		t.Fatalf("free GPUs = %d %v", a.freeGPUs, a.freeGPUIndices)
	}
	f := placementFreshness(&a)
	if f.HeartbeatAgeSeconds == nil || *f.HeartbeatAgeSeconds != 40 ||
		f.CapacityAgeSeconds == nil || *f.CapacityAgeSeconds != 40 || f.CapacityStatus != "fresh" ||
		f.LinkStatus != "unknown" ||
		f.HealthAgeSeconds == nil || *f.HealthAgeSeconds != 2 || f.HealthStatus != "healthy" ||
		f.CacheAgeSeconds == nil || *f.CacheAgeSeconds != 5 || f.CacheStatus != "fresh" {
		t.Fatalf("freshness projection = %+v", f)
	}

	// Stale health is unknown with neutral points and recorded as stale.
	staleHealth := analyzePlacementHost(PlacementHost{
		Name: "h", Seen: at.Add(-time.Second), Health: "healthy", HealthReportedAt: at.Add(-120 * time.Second),
	}, at, policy)
	if staleHealth.healthState != "unknown" || !staleHealth.healthStale || staleHealth.healthRank != 0 || staleHealth.healthPoints != 13 {
		t.Fatalf("stale health analysis = %+v", staleHealth)
	}
	if pf := placementFreshness(&staleHealth); pf.HealthStatus != "stale" {
		t.Fatalf("stale health freshness = %+v", pf)
	}

	// Missing health and stale/disabled cache states stay explicitly labeled.
	unknownHealth := analyzePlacementHost(PlacementHost{
		Name: "h", Seen: at.Add(-time.Second), CacheEnabled: true, CacheReportedAt: at.Add(-120 * time.Second),
	}, at, policy)
	if unknownHealth.healthState != "unknown" || unknownHealth.healthStale || unknownHealth.healthPoints != 13 {
		t.Fatalf("unknown health analysis = %+v", unknownHealth)
	}
	if unknownHealth.cacheReportState != "stale" || unknownHealth.cacheFresh {
		t.Fatalf("stale cache analysis = %+v", unknownHealth)
	}
	if pf := placementFreshness(&unknownHealth); pf.HealthStatus != "unknown" || pf.CacheStatus != "stale" {
		t.Fatalf("unknown health freshness = %+v", pf)
	}
	disabledCache := analyzePlacementHost(PlacementHost{
		Name: "h", Seen: at.Add(-time.Second), CacheEnabled: false,
	}, at, policy)
	if disabledCache.cacheReportState != "disabled" {
		t.Fatalf("disabled cache analysis = %+v", disabledCache)
	}
}

func TestPlacementResourceFactorParity(t *testing.T) {
	at := placementTestClock()
	policy := PlacementPolicyForTTL(30 * time.Second)

	t.Run("load unknown fallback and exact/clamped ratios", func(t *testing.T) {
		empty := analyzePlacementHost(PlacementHost{Name: "h", Seen: at.Add(-time.Second), InFlight: 2}, at, policy)
		f, frac := buildPlacementLoadFactor(&empty, PlacementRequest{}, policy)
		if !f.Fallback || f.MaxDimension != "" || f.Utilization != "2/3" || f.UtilizationBasisPoints != 6667 ||
			f.Points != 83 || f.Weight != 250 ||
			!reflect.DeepEqual(f.UnknownMetrics, []string{"cpu", "memory", "disk", "slots"}) ||
			frac.String() != "2/3" {
			t.Fatalf("fallback load factor = %+v frac=%s", f, frac)
		}

		known := placementTestHost(at, PlacementHost{
			Name: "h", Seen: at.Add(-time.Second),
			CPUCapacityMillis: 4000, ReservedCPUMillis: 1000,
		})
		a := analyzePlacementHost(known, at, policy)
		f, frac = buildPlacementLoadFactor(&a, PlacementRequest{CPURequestMillis: 1000}, policy)
		if f.Fallback || f.MaxDimension != "cpu" || f.Utilization != "2000/4000" ||
			f.UtilizationBasisPoints != 5000 || f.Points != 125 || frac.String() != "2000/4000" ||
			!reflect.DeepEqual(f.UnknownMetrics, []string{"memory", "disk", "slots"}) {
			t.Fatalf("known load factor = %+v frac=%s", f, frac)
		}
		if dim := f.Dimensions["cpu"]; !dim.Known || dim.Used != 1000 || dim.Request != 1000 || dim.Capacity != 4000 {
			t.Fatalf("cpu dimension = %+v", dim)
		}

		clampedHost := placementTestHost(at, PlacementHost{
			Name: "h", Seen: at.Add(-time.Second),
			CPUCapacityMillis: 1000, ReservedCPUMillis: 900,
		})
		a = analyzePlacementHost(clampedHost, at, policy)
		f, frac = buildPlacementLoadFactor(&a, PlacementRequest{CPURequestMillis: 200}, policy)
		if f.MaxDimension != "cpu" || f.Utilization != "1/1" || f.UtilizationBasisPoints != 10000 ||
			f.Points != 0 || frac.String() != "1/1" {
			t.Fatalf("clamped load factor = %+v frac=%s", f, frac)
		}
	})

	t.Run("cache states and rounding", func(t *testing.T) {
		inputs := []placementInput{{Digest: "a", SizeBytes: 60}, {Digest: "b", SizeBytes: 40}}
		cases := []struct {
			name    string
			host    PlacementHost
			inputs  []placementInput
			total   int64
			status  string
			cached  int64
			percent float64
			points  int
		}{
			{"no inputs", PlacementHost{Name: "h"}, nil, 0, "no_inputs", 0, 0, 0},
			{"disabled", PlacementHost{Name: "h", CacheEnabled: false}, inputs, 100, "disabled", 0, 0, 0},
			{"stale", PlacementHost{Name: "h", Seen: at.Add(-time.Second), CacheEnabled: true, CacheDigests: []string{"a"}, CacheReportedAt: at.Add(-120 * time.Second)}, inputs, 100, "stale", 0, 0, 0},
			{"miss", PlacementHost{Name: "h", Seen: at.Add(-time.Second), CacheEnabled: true, CacheDigests: []string{"c"}, CacheReportedAt: at.Add(-time.Second)}, inputs, 100, "miss", 0, 0, 0},
			{"partial", PlacementHost{Name: "h", Seen: at.Add(-time.Second), CacheEnabled: true, CacheDigests: []string{"a"}, CacheReportedAt: at.Add(-time.Second)}, inputs, 100, "partial", 60, 60, 150},
			{"hit", PlacementHost{Name: "h", Seen: at.Add(-time.Second), CacheEnabled: true, CacheDigests: []string{"a", "b"}, CacheReportedAt: at.Add(-time.Second)}, inputs, 100, "hit", 100, 100, 250},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				a := analyzePlacementHost(tc.host, at, policy)
				f := buildPlacementCacheFactor(&a, tc.inputs, tc.total, policy)
				if f.CacheStatus != tc.status || f.CachedBytes != tc.cached ||
					f.CachedPercent != tc.percent || f.Points != tc.points || f.InputBytes != tc.total || f.Weight != 250 {
					t.Fatalf("cache factor = %+v", f)
				}
			})
		}
	})

	t.Run("transfer stale fallback and rate source tie-break", func(t *testing.T) {
		const mib = int64(1 << 20)
		n := placementNormalizeRequest(PlacementRequest{
			InputFiles:            []PlacementInputFile{{Digest: "d", SizeBytes: 100 * mib}},
			SourceReadBytesPerSec: 100 * mib,
		})
		staleHost := analyzePlacementHost(placementTestHost(at, PlacementHost{
			Name: "h", Seen: at.Add(-time.Second),
			LinkBytesPerSec: 500 * mib, MetricsReportedAt: at.Add(-120 * time.Second),
			CPUCapacityMillis: 1000, Health: "healthy",
		}), at, policy)
		f, frac := buildPlacementTransferFactor(&staleHost, &n, 0, policy)
		if !f.Stale || f.HostRateSource != "default" || f.HostRateBytesPerSec != 100*mib ||
			f.SourceRateSource != "configured" || f.SourceRateBytesPerSec != 100*mib ||
			f.RateSource != "configured" || f.RateBytesPerSec != 100*mib || f.EstimateSource != "configured" ||
			f.UncachedBytes != 100*mib || f.Seconds != 1 || f.SecondsExact != "104857600/104857600" ||
			frac.String() != "104857600/104857600" {
			t.Fatalf("stale fallback transfer = %+v frac=%s", f, frac)
		}

		freshHost := analyzePlacementHost(placementTestHost(at, PlacementHost{
			Name: "h", Seen: at.Add(-time.Second), LinkBytesPerSec: 100 * mib,
			CPUCapacityMillis: 1000, Health: "healthy",
		}), at, policy)
		f, _ = buildPlacementTransferFactor(&freshHost, &n, 0, policy)
		if f.Stale || f.HostRateSource != "measured" || f.RateSource != "measured" {
			t.Fatalf("measured tie-break transfer = %+v", f)
		}
		f, _ = buildPlacementTransferFactor(&freshHost, &n, 200*mib, policy)
		if f.UncachedBytes != 0 || f.Seconds != 0 || f.SecondsExact != "0/104857600" {
			t.Fatalf("cached clamp transfer = %+v", f)
		}
	})

	t.Run("history median filtering and fallback ladder", func(t *testing.T) {
		if got := placementMedianMicros(nil); got != 0 {
			t.Fatalf("empty median = %d", got)
		}
		if got := placementMedianMicros([]int64{5, 1, 3}); got != 3 {
			t.Fatalf("odd median = %d", got)
		}
		if got := placementMedianMicros([]int64{1, 2}); got != 2 {
			t.Fatalf("even half-up median = %d", got)
		}
		samples := []PlacementDurationSample{
			{Host: "h", DurationMicros: 10_000_000, At: at.Add(-time.Hour)},
			{Host: "h", DurationMicros: 20_000_000, At: at.Add(-2 * time.Hour)},
			{Host: "h", DurationMicros: 30_000_000, At: at.Add(-3 * time.Hour)},
			{Host: "h", DurationMicros: 999_000_000, At: at.Add(time.Hour)},
			{Host: "h", DurationMicros: 999_000_000, At: at.Add(-31 * 24 * time.Hour)},
			{Host: "h", DurationMicros: 999_000_000},
		}
		micros, source, count := placementHistoryFor("h", samples, at, policy)
		if micros != 20_000_000 || source != "host" || count != 3 {
			t.Fatalf("host history = %d %q %d", micros, source, count)
		}
		pipeline := []PlacementDurationSample{
			{DurationMicros: 10_000_000, At: at.Add(-time.Hour)},
			{DurationMicros: 20_000_000, At: at.Add(-2 * time.Hour)},
			{DurationMicros: 60_000_000, At: at.Add(-3 * time.Hour)},
		}
		micros, source, count = placementHistoryFor("h", pipeline, at, policy)
		if micros != 20_000_000 || source != "pipeline" || count != 3 {
			t.Fatalf("pipeline history = %d %q %d", micros, source, count)
		}
		micros, source, count = placementHistoryFor("h", nil, at, policy)
		if micros != placementDefaultDatumDurationMicros || source != "default" || count != 0 {
			t.Fatalf("default history = %d %q %d", micros, source, count)
		}
	})

	t.Run("queue concurrency and health affinity projections", func(t *testing.T) {
		busy := placementTestHost(at, PlacementHost{
			Name: "h", Seen: at.Add(-time.Second), MaxInFlight: 2, InFlight: 2, WaitingOnHost: 1,
		})
		a := analyzePlacementHost(busy, at, policy)
		q, delay := buildPlacementQueueFactor(&a, PlacementRequest{}, 30_000_000, "host", policy)
		if !q.ConcurrencyKnown || q.PendingAhead != 2 || delay != 60_000_000 ||
			q.QueueDelayMicros != 60_000_000 || q.QueueDelaySeconds != 60 ||
			q.EstimatedDurationSeconds != 30 || q.DurationSource != "host" ||
			q.InFlight != 2 || q.WaitingOnHost != 1 || q.MaxInFlight != 2 || q.Weight != 150 {
			t.Fatalf("queue factor = %+v delay=%d", q, delay)
		}
		unknown := analyzePlacementHost(PlacementHost{
			Name: "h", Seen: at.Add(-time.Second), InFlight: 1, WaitingOnHost: 3,
		}, at, policy)
		q, delay = buildPlacementQueueFactor(&unknown, PlacementRequest{}, 10_000_000, "default", policy)
		if q.ConcurrencyKnown || q.PendingAhead != 3 || delay != 30_000_000 {
			t.Fatalf("unknown queue factor = %+v delay=%d", q, delay)
		}

		degraded := analyzePlacementHost(PlacementHost{
			Name: "h", Seen: at.Add(-time.Second), Health: "degraded", HealthReportedAt: at.Add(-2 * time.Second),
		}, at, policy)
		hf := buildPlacementHealthFactor(&degraded)
		if hf.State != "degraded" || hf.Stale || hf.Rank != 1 || hf.Points != 25 || hf.Weight != 50 ||
			hf.ReportedAt != at.Add(-2*time.Second).UTC().Format(time.RFC3339Nano) ||
			hf.AgeSeconds == nil || *hf.AgeSeconds != 2 {
			t.Fatalf("health factor = %+v", hf)
		}

		host := PlacementHost{Name: "h", Labels: []string{"zone"}}
		af, frac, satisfied, total := buildPlacementAffinityFactor(host, []PlacementAffinityTerm{
			{Kind: "prefer_host", Target: "h"},
			{Kind: "avoid_label", Target: "gpu"},
		}, nil)
		if af.Total != 2 || af.Satisfied != 2 || af.Points != 50 || af.Ratio != 1 ||
			satisfied != 2 || total != 2 || frac.String() != "2/2" {
			t.Fatalf("affinity factor = %+v frac=%s sat=%d total=%d", af, frac, satisfied, total)
		}
		if len(af.Terms) != 2 || !af.Terms[0].Satisfied || !af.Terms[1].Satisfied {
			t.Fatalf("affinity terms = %+v", af.Terms)
		}
		af, frac, satisfied, total = buildPlacementAffinityFactor(host, nil, nil)
		if af.Total != 0 || af.Satisfied != 0 || af.Points != 50 || satisfied != 0 || total != 0 || frac.String() != "1/1" {
			t.Fatalf("neutral affinity factor = %+v frac=%s sat=%d total=%d", af, frac, satisfied, total)
		}

		unknownMetrics := placementUnknownMetrics(&unknown, PlacementRequest{GPURequest: 1})
		if !reflect.DeepEqual(unknownMetrics, []string{"cpu", "memory", "disk", "slots", "gpu"}) {
			t.Fatalf("unknown metrics = %v", unknownMetrics)
		}
	})
}

func TestPlacementPredictionResourceParity(t *testing.T) {
	at := placementTestClock()
	policy := PlacementPolicyForTTL(30 * time.Second)

	sample := func(d time.Duration) PlacementHistorySample {
		return PlacementHistorySample{At: at.Add(-d)}
	}
	if got, reason := selectPlacementHistoryWindow(nil, at, time.Hour, 3, time.Minute); got != nil || reason != "no_history_samples" {
		t.Fatalf("empty history window = %v %q", got, reason)
	}
	if got, reason := selectPlacementHistoryWindow([]PlacementHistorySample{{At: at.Add(time.Minute)}}, at, time.Hour, 3, time.Minute); got != nil || reason != "insufficient_history" {
		t.Fatalf("future history window = %v %q", got, reason)
	}
	stale := []PlacementHistorySample{sample(10 * time.Minute), sample(11 * time.Minute), sample(12 * time.Minute)}
	if got, reason := selectPlacementHistoryWindow(stale, at, time.Hour, 3, time.Minute); got != nil || reason != "stale_history" {
		t.Fatalf("stale history window = %v %q", got, reason)
	}
	gap := []PlacementHistorySample{sample(time.Minute), sample(2 * time.Minute), sample(10 * time.Minute)}
	if got, reason := selectPlacementHistoryWindow(gap, at, time.Hour, 3, time.Minute); len(got) != 2 || reason != "non_contiguous_history" {
		t.Fatalf("gapped history window = %v %q", got, reason)
	}
	good := []PlacementHistorySample{sample(3 * time.Minute), sample(time.Minute), sample(2 * time.Minute)}
	if got, reason := selectPlacementHistoryWindow(good, at, time.Hour, 3, time.Minute); reason != "" || len(got) != 3 || !got[0].At.Before(got[1].At) {
		t.Fatalf("good history window = %v %q", got, reason)
	}

	slope := placementHistorySlopeBP([]capacitySeriesPoint{
		{At: at, Value: 6000},
		{At: at.Add(time.Minute), Value: 7000},
		{At: at.Add(2 * time.Minute), Value: 8000},
	})
	if slope.Cmp(big.NewRat(50, 3)) != 0 || slope.RatString() != "50/3" {
		t.Fatalf("slope = %s", slope.RatString())
	}
	if slope := placementHistorySlopeBP(nil); slope.Sign() != 0 {
		t.Fatalf("short slope = %s", slope.RatString())
	}

	row := PlacementHostSample{
		Name: "h", CPUKnown: true, CPURatioBP: 1000,
		MemoryKnown: true, MemoryRatioBP: 2000,
		DiskKnown: true, DiskRatioBP: 3000,
		GPUKnown: true, GPURatioBP: 4000,
		SlotsKnown: true, SlotsRatioBP: 5000,
	}
	for dim, want := range map[string]int{"cpu": 1000, "memory": 2000, "disk": 3000, "gpu": 4000, "slots": 5000} {
		if got, ok := placementHostSampleForDimension(row, dim); !ok || got != want {
			t.Errorf("dimension %s = %d %v, want %d", dim, got, ok, want)
		}
	}
	if _, ok := placementHostSampleForDimension(row, "unknown"); ok {
		t.Fatal("unknown dimension reported known")
	}
	if found, ok := findPlacementHostSample(PlacementHistorySample{Hosts: []PlacementHostSample{row}}, "h"); !ok || found.Name != "h" {
		t.Fatalf("host sample lookup = %+v %v", found, ok)
	}
	if _, ok := findPlacementHostSample(PlacementHistorySample{Hosts: []PlacementHostSample{row}}, "missing"); ok {
		t.Fatal("missing host sample reported found")
	}

	host := placementTestHost(at, PlacementHost{
		Name: "h", Seen: at.Add(-time.Second), Health: "healthy",
		CPUCapacityMillis: 4000, MemoryCapacityBytes: 4000, DiskCapacityBytes: 4000,
		MaxInFlight: 4, LinkBytesPerSec: 100 << 20,
	})
	a := analyzePlacementHost(host, at, policy)
	req := PlacementRequest{CPURequestMillis: 1000, MemoryRequestBytes: 1000, DiskRequestBytes: 1000}
	load, _ := buildPlacementLoadFactor(&a, req, policy)
	factor, rat, status, reject := buildPlacementPredictionFactor(host, &a, load, req, 60_000_000, at, policy)
	if factor == nil || rat != nil || status != "unknown" || reject != "prediction_unknown" ||
		factor.Status != "unknown" || factor.Reason != "no_history_samples" || factor.Points != 0 ||
		!reflect.DeepEqual(factor.UnknownMetrics, []string{"cpu", "memory", "disk", "slots"}) {
		t.Fatalf("unknown prediction = %+v rat=%v status=%q reject=%q", factor, rat, status, reject)
	}

	req.CapacityHistory = []PlacementHistorySample{
		{At: at.Add(-10 * time.Minute), Hosts: []PlacementHostSample{row}},
		{At: at.Add(-11 * time.Minute), Hosts: []PlacementHostSample{row}},
		{At: at.Add(-12 * time.Minute), Hosts: []PlacementHostSample{row}},
	}
	factor, rat, status, reject = buildPlacementPredictionFactor(host, &a, load, req, 60_000_000, at, policy)
	if factor == nil || rat != nil || status != "unknown" || reject != "prediction_stale" ||
		factor.Status != "unknown" || factor.Reason != "stale_history" || factor.Points != 0 {
		t.Fatalf("stale prediction = %+v rat=%v status=%q reject=%q", factor, rat, status, reject)
	}
}
