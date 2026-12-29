package main

// Deterministic placement scoring microbenchmarks.
//
// Each workload uses a fixed, synthetic host/request snapshot and exercises
// the full placement.Evaluate path: host sorting, per-host analysis and
// freshness, hard constraints, factor builders, v2 prediction/v3 locality
// modeling, cross-candidate normalization, tie-break ranking, and explain
// projection. Benchmarks verify fixture invariants once before timing. No
// timing thresholds are asserted in Go; see docs/contributing/benchmarks.md
// ("Placement scoring microbenchmarks") for recorded evidence and caveats.

import (
	"fmt"
	"testing"
	"time"

	"sandman/client"
	"sandman/internal/placement"
)

const (
	placementBenchHosts   = 16
	placementBenchInputs  = 8
	placementBenchSamples = 6
)

type placementBenchWorkload struct {
	at    time.Time
	hosts []placement.Host
	req   placement.Request
	v1    placement.Policy
	v2    placement.Policy
	v3    placement.Policy
}

var (
	placementBenchmarkDecisionSink placement.Decision
	placementBenchmarkHostsSink    []placement.Host
)

func newPlacementBenchWorkload(tb testing.TB) placementBenchWorkload {
	tb.Helper()
	at := placementTestClock()
	digests := make([]string, placementBenchInputs)
	files := make([]placement.InputFile, placementBenchInputs)
	for i := range digests {
		digests[i] = placementTestDigest(fmt.Sprintf("benchmark-input-%d", i))
		files[i] = placement.InputFile{
			Digest:    digests[i],
			SizeBytes: int64(32<<20) + int64(i)*int64(8<<20),
		}
	}

	hosts := make([]placement.Host, 0, placementBenchHosts)
	zones := make(map[string]string, placementBenchHosts)
	var history []placement.DurationSample
	for i := range placementBenchHosts {
		name := fmt.Sprintf("worker-%02d", i)
		zone := "zone-a"
		if i%2 == 1 {
			zone = "zone-b"
		}
		zones[name] = zone

		cacheDigests := make([]string, 0, placementBenchInputs)
		for j := range placementBenchInputs {
			if (i+j)%2 == 0 {
				cacheDigests = append(cacheDigests, digests[j])
			}
		}
		health := "healthy"
		if i%7 == 0 {
			health = "degraded"
		}
		hosts = append(hosts, placementTestHost(at, placement.Host{
			Name: name, Labels: []string{"batch", "gpu"},
			CPUCapacityMillis:   int64(8000 + (i%4)*2000),
			MemoryCapacityBytes: 32 * placementTestGiB,
			DiskCapacityBytes:   200 * placementTestGiB,
			MaxInFlight:         8, InFlight: i % 5, WaitingOnHost: i % 3,
			ReservedCPUMillis:   int64((i % 4) * 1000),
			ReservedMemoryBytes: int64(i%3) * placementTestGiB,
			ReservedDiskBytes:   int64(i%2) * 5 * placementTestGiB,
			LinkBytesPerSec:     int64(100+(i%4)*50) * placementTestMiB,
			Health:              health, HealthReportedAt: at.Add(-2 * time.Second),
			MetricsReportedAt: at.Add(-5 * time.Second),
			CacheEnabled:      i%5 != 0, CacheDigests: cacheDigests,
			CacheReportedAt: at.Add(-5 * time.Second),
			Gpus:            []GpuInfo{{Index: 0}, {Index: 1, Busy: i%4 == 0}},
		}))
		for j := range 3 {
			history = append(history, placement.DurationSample{
				Host:           name,
				DurationMicros: int64(20+i*2+j) * int64(time.Second/time.Microsecond),
				At:             at.Add(-time.Duration(j+1) * time.Minute),
			})
		}
	}

	capHistory := make([]placement.HistorySample, 0, placementBenchSamples)
	for s := range placementBenchSamples {
		rows := make([]placement.HostSample, 0, len(hosts))
		for i := range hosts {
			rows = append(rows, placement.HostSample{
				Name:     hosts[i].Name,
				CPUKnown: true, CPURatioBP: 3000 + (i%4)*500 + s*100,
				MemoryKnown: true, MemoryRatioBP: 4000 + (i%3)*300,
				DiskKnown: true, DiskRatioBP: 2000,
				GPUKnown: true, GPURatioBP: 1500,
				SlotsKnown: true, SlotsRatioBP: 2500,
			})
		}
		capHistory = append(capHistory, placement.HistorySample{
			At: at.Add(-time.Duration(placementBenchSamples-1-s) * time.Minute), Hosts: rows,
		})
	}

	req := placement.Request{
		JobID: "job-bench", Pipeline: "pipe",
		RequiredLabels: []string{"batch"}, GPURequest: 1,
		CPURequestMillis:      2000,
		MemoryRequestBytes:    2 * placementTestGiB,
		DiskRequestBytes:      10 * placementTestGiB,
		SourceReadBytesPerSec: 100 * placementTestMiB,
		InputFiles:            files,
		History:               history,
		CapacityHistory:       capHistory,
		ObjectStore: &placement.ObjectStoreHint{
			Enabled: true, Available: true, CoverageKnown: true,
			CoveredDigests: append([]string(nil), digests...),
			Source:         "configured", ObservedAt: at,
			ReadRateBytesPerSec: 400 * placementTestMiB,
		},
	}

	v1 := placement.PolicyForTTL(30 * time.Second)
	v2 := placement.PolicyForCapacity(30*time.Second, client.CapacityConfig{
		Forecast: client.CapacityForecastConfig{Window: "1h", Horizon: "1h", MinSamples: 3},
		History:  client.CapacityHistoryConfig{SampleInterval: "1m"},
		Scheduling: client.CapacitySchedulingConfig{
			PolicyVersion:  client.CapacitySchedulingV2,
			PredictionMode: client.CapacityPredictionAdvisory,
		},
	})
	v3 := placement.PolicyForCapacity(30*time.Second, client.CapacityConfig{
		Scheduling: client.CapacitySchedulingConfig{
			PolicyVersion:  client.CapacitySchedulingV3,
			PredictionMode: client.CapacityPredictionAdvisory,
			Locality: &client.CapacityLocalityConfig{
				Enabled: true, Mode: client.CapacityLocalityAdvisory,
				PreferredZone: "zone-a", HostZones: zones,
			},
		},
	})
	return placementBenchWorkload{at: at, hosts: hosts, req: req, v1: v1, v2: v2, v3: v3}
}

func benchmarkPlacementEvaluate(b *testing.B, w placementBenchWorkload, policy placement.Policy, wantVersion string, wantPrediction, wantLocality bool) {
	b.Helper()
	dec := placement.Evaluate(w.hosts, w.req, w.at, policy)
	if dec.Mode != "worker" || dec.Chosen == nil || len(dec.Candidates) != placementBenchHosts ||
		len(dec.RejectedCandidates) != 0 || len(dec.Candidates) != len(w.hosts) {
		b.Fatalf("placement benchmark fixture: mode=%q chosen=%+v candidates=%d rejected=%d hosts=%d",
			dec.Mode, dec.Chosen, len(dec.Candidates), len(dec.RejectedCandidates), len(w.hosts))
	}
	if dec.ScoringPolicyVersion != wantVersion || dec.Weights.Load+dec.Weights.Cache+dec.Weights.Transfer+
		dec.Weights.Queue+dec.Weights.History+dec.Weights.Health+dec.Weights.Affinity+dec.Weights.PredictedHeadroom != 1000 {
		b.Fatalf("placement benchmark policy = version %q weights %+v", dec.ScoringPolicyVersion, dec.Weights)
	}
	if dec.Chosen.Factors == nil ||
		(dec.Chosen.Factors.PredictedHeadroom != nil) != wantPrediction ||
		(dec.Chosen.Factors.Locality != nil) != wantLocality {
		b.Fatalf("placement benchmark factors = %+v", dec.Chosen.Factors)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		placementBenchmarkDecisionSink = placement.Evaluate(w.hosts, w.req, w.at, policy)
	}
	b.StopTimer()
}

func BenchmarkPlacementEvaluateV1(b *testing.B) {
	w := newPlacementBenchWorkload(b)
	benchmarkPlacementEvaluate(b, w, w.v1, placement.PolicyVersionV1, false, false)
}

func BenchmarkPlacementEvaluateV2(b *testing.B) {
	w := newPlacementBenchWorkload(b)
	benchmarkPlacementEvaluate(b, w, w.v2, placement.PolicyVersionV2, true, false)
}

func BenchmarkPlacementEvaluateV3(b *testing.B) {
	w := newPlacementBenchWorkload(b)
	benchmarkPlacementEvaluate(b, w, w.v3, placement.PolicyVersionV3, false, true)
}

// BenchmarkPlacementRegistrySnapshot measures the locked host snapshot copy
// (labels/cache/GPU slices plus lease aggregation) consumed before each
// placement decision.
func BenchmarkPlacementRegistrySnapshot(b *testing.B) {
	at := placementTestClock()
	r := newHostRegistry(30 * time.Second)
	r.now = func() time.Time { return at }
	digests := []string{placementTestDigest("registry-a"), placementTestDigest("registry-b")}
	names := make([]string, 0, placementBenchHosts)
	for i := range placementBenchHosts {
		name := fmt.Sprintf("worker-%02d", i)
		names = append(names, name)
		gpus := []GpuInfo{{Index: 0}, {Index: 1, Busy: i%4 == 0}}
		r.register(name, fmt.Sprintf("10.0.0.%d:9000", i+1), []string{"batch", "gpu"}, gpus)
	}
	r.mu.Lock()
	for i, name := range names {
		h := r.hosts[name]
		h.CPUCapacityMillis = int64(8000 + (i%4)*2000)
		h.MemoryCapacityBytes = 32 * placementTestGiB
		h.DiskCapacityBytes = 200 * placementTestGiB
		h.MaxInFlight = 8
		h.WaitingOnHost = i % 3
		h.LinkBytesPerSec = int64(100+(i%4)*50) * placementTestMiB
		h.Health = "healthy"
		h.HealthReportedAt = at.Add(-2 * time.Second).UTC().Format(time.RFC3339Nano)
		h.MetricsReportedAt = at.Add(-5 * time.Second).UTC().Format(time.RFC3339Nano)
		h.CacheEnabled = i%5 != 0
		h.CacheDigests = append([]string(nil), digests...)
		h.CacheReportedAt = at.Add(-5 * time.Second).UTC().Format(time.RFC3339Nano)
		if i%2 == 0 {
			r.leases[uint64(i+1)] = &placementLease{
				id: uint64(i + 1), host: name,
				cpuMillis: 500, memoryBytes: placementTestMiB, diskBytes: placementTestMiB,
			}
		}
	}
	initial := r.placementHostsLocked()
	r.mu.Unlock()
	if len(initial) != placementBenchHosts {
		b.Fatalf("registry snapshot hosts = %d, want %d", len(initial), placementBenchHosts)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		r.mu.Lock()
		placementBenchmarkHostsSink = r.placementHostsLocked()
		r.mu.Unlock()
	}
	b.StopTimer()
	if len(placementBenchmarkHostsSink) != placementBenchHosts {
		b.Fatalf("registry snapshot sink hosts = %d, want %d", len(placementBenchmarkHostsSink), placementBenchHosts)
	}
}
