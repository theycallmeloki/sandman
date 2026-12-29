package main

import (
	"reflect"
	"strings"
	"testing"
	"time"

	cachepkg "sandman/internal/cache"
	"sandman/internal/placement"
)

const (
	placementTestMiB = int64(1 << 20)
	placementTestGiB = int64(1 << 30)
)

func placementTestClock() time.Time {
	return time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
}

func placementTestDigest(s string) string {
	return cachepkg.Digest([]byte(s))
}

// placementTestHost fills the freshness timestamps that a real worker report
// carries so a test only has to state the metrics it is exercising.
func placementTestHost(at time.Time, h placement.Host) placement.Host {
	if h.Seen.IsZero() {
		h.Seen = at.Add(-2 * time.Second)
	}
	if h.MetricsReportedAt.IsZero() && (h.CPUCapacityMillis > 0 || h.MemoryCapacityBytes > 0 || h.DiskCapacityBytes > 0 || h.MaxInFlight > 0 || h.LinkBytesPerSec > 0) {
		h.MetricsReportedAt = at.Add(-5 * time.Second)
	}
	if h.CacheEnabled && h.CacheReportedAt.IsZero() {
		h.CacheReportedAt = at.Add(-5 * time.Second)
	}
	if h.Health != "" && h.HealthReportedAt.IsZero() {
		h.HealthReportedAt = at.Add(-2 * time.Second)
	}
	return h
}

func placementExample1(t *testing.T) (time.Time, []placement.Host, placement.Request) {
	t.Helper()
	at := placementTestClock()
	dA := placementTestDigest("alpha-file")
	dB := placementTestDigest("beta-file")
	fileA := 600 * placementTestMiB
	fileB := 400 * placementTestMiB
	req := placement.Request{
		JobID:                 "job-1",
		Pipeline:              "pipe",
		RequiredLabels:        []string{"batch"},
		CPURequestMillis:      2000,
		MemoryRequestBytes:    2 * placementTestGiB,
		DiskRequestBytes:      10 * placementTestGiB,
		SourceReadBytesPerSec: 200 * placementTestMiB,
		InputFiles: []placement.InputFile{
			{Digest: dA, SizeBytes: fileA},
			{Digest: dB, SizeBytes: fileB},
		},
		History: []placement.DurationSample{
			{Host: "alpha", DurationMicros: 30_000_000, At: at.Add(-time.Hour)},
			{Host: "alpha", DurationMicros: 30_000_000, At: at.Add(-2 * time.Hour)},
			{Host: "alpha", DurationMicros: 30_000_000, At: at.Add(-3 * time.Hour)},
			{Host: "beta", DurationMicros: 20_000_000, At: at.Add(-time.Hour)},
			{Host: "beta", DurationMicros: 20_000_000, At: at.Add(-2 * time.Hour)},
			{Host: "beta", DurationMicros: 20_000_000, At: at.Add(-3 * time.Hour)},
			{Host: "gamma", DurationMicros: 60_000_000, At: at.Add(-time.Hour)},
			{Host: "gamma", DurationMicros: 60_000_000, At: at.Add(-2 * time.Hour)},
			{Host: "gamma", DurationMicros: 60_000_000, At: at.Add(-3 * time.Hour)},
		},
	}
	alpha := placementTestHost(at, placement.Host{
		Name: "alpha", Labels: []string{"batch"},
		CPUCapacityMillis: 8000, MemoryCapacityBytes: 16 * placementTestGiB, DiskCapacityBytes: 100 * placementTestGiB,
		MaxInFlight: 4, InFlight: 1,
		ReservedCPUMillis: 2000, ReservedMemoryBytes: 4 * placementTestGiB, ReservedDiskBytes: 20 * placementTestGiB,
		CacheEnabled: true, CacheDigests: []string{dA, dB}, CacheReportedAt: at.Add(-5 * time.Second),
		LinkBytesPerSec: 200 * placementTestMiB, Health: "healthy", HealthReportedAt: at.Add(-2 * time.Second),
		MetricsReportedAt: at.Add(-5 * time.Second),
	})
	beta := placementTestHost(at, placement.Host{
		Name: "beta", Labels: []string{"batch"},
		CPUCapacityMillis: 4000, MemoryCapacityBytes: 8 * placementTestGiB, DiskCapacityBytes: 50 * placementTestGiB,
		MaxInFlight: 4, InFlight: 0,
		ReservedCPUMillis: 1000, ReservedMemoryBytes: 1 * placementTestGiB, ReservedDiskBytes: 5 * placementTestGiB,
		CacheEnabled: true, CacheDigests: []string{dA}, CacheReportedAt: at.Add(-5 * time.Second),
		LinkBytesPerSec: 100 * placementTestMiB, Health: "healthy", HealthReportedAt: at.Add(-2 * time.Second),
		MetricsReportedAt: at.Add(-5 * time.Second),
	})
	gamma := placementTestHost(at, placement.Host{
		Name: "gamma", Labels: []string{"batch"},
		CPUCapacityMillis: 8000, MemoryCapacityBytes: 16 * placementTestGiB, DiskCapacityBytes: 100 * placementTestGiB,
		MaxInFlight: 4, InFlight: 0,
		CacheEnabled: false, LinkBytesPerSec: 100 * placementTestMiB,
		Health: "healthy", HealthReportedAt: at.Add(-2 * time.Second),
		MetricsReportedAt: at.Add(-5 * time.Second),
	})
	return at, []placement.Host{gamma, alpha, beta}, req
}

func placementCandidateByName(t *testing.T, dec placement.Decision, name string) placement.Candidate {
	t.Helper()
	for _, c := range dec.Candidates {
		if c.Name == name {
			return c
		}
	}
	t.Fatalf("candidate %q not found in %+v", name, dec.Candidates)
	return placement.Candidate{}
}

func TestPlacementScoreRegistryCacheAndLease(t *testing.T) {
	at := placementTestClock()
	digest := placementTestDigest("registry-cache")
	r := newHostRegistry(30 * time.Second)
	r.now = func() time.Time { return at }
	r.register("host-a", "10.0.0.1:1", []string{"zone"}, nil)
	r.register("host-b", "10.0.0.2:1", []string{"zone"}, nil)
	r.reportCache(hostCacheReport{Name: "host-b", Enabled: true, Digests: []string{digest}})
	req := placement.Request{
		JobID:          "job-reg",
		Pipeline:       "pipe",
		RequiredLabels: []string{"zone"},
		InputFiles:     []placement.InputFile{{Digest: digest, SizeBytes: 1 * placementTestMiB}},
	}
	h, _, lease, dec, ok := r.pickAndReserveScored(req)
	if !ok || h.Name != "host-b" || lease == nil || dec.Chosen == nil || dec.Chosen.Name != "host-b" {
		t.Fatalf("registry placement = host=%q lease=%v ok=%v dec=%+v", h.Name, lease, ok, dec)
	}
	if *dec.Chosen.TotalScore <= *placementCandidateByName(t, dec, "host-a").TotalScore {
		t.Fatalf("cached host did not outscore plain host: %+v", dec.Candidates)
	}
	// Live lease contributes in-flight load to the next snapshot.
	dec2, _ := r.placementDecision(req)
	if dec2.Chosen == nil || dec2.Chosen.Factors.Load.InFlight != 1 {
		t.Fatalf("lease not reflected as in-flight: %+v", dec2.Chosen)
	}
	r.releasePlacementLease(lease)
	dec3, _ := r.placementDecision(req)
	if dec3.Chosen == nil || dec3.Chosen.Factors.Load.InFlight != 0 {
		t.Fatalf("release did not clear in-flight: %+v", dec3.Chosen)
	}
}

func TestPlacementScoreHardConstraintsAndOverridesWin(t *testing.T) {
	at := placementTestClock()
	digest := placementTestDigest("input")
	policy := placement.PolicyForTTL(30 * time.Second)
	baseReq := placement.Request{
		RequiredLabels: []string{"zone"},
		InputFiles:     []placement.InputFile{{Digest: digest, SizeBytes: 1 * placementTestMiB}},
	}
	hosts := []placement.Host{
		placementTestHost(at, placement.Host{
			Name:         "cached-unlabeled",
			CacheEnabled: true, CacheDigests: []string{digest},
			Health: "healthy",
		}),
		placementTestHost(at, placement.Host{
			Name: "labeled-plain", Labels: []string{"zone"},
			CacheEnabled: false, Health: "healthy",
		}),
	}

	t.Run("label mismatch never relaxed by cache", func(t *testing.T) {
		dec := placement.Evaluate(hosts, baseReq, at, policy)
		if dec.Chosen == nil || dec.Chosen.Name != "labeled-plain" {
			t.Fatalf("chosen = %+v, want labeled-plain", dec.Chosen)
		}
		if len(dec.RejectedCandidates) != 1 || dec.RejectedCandidates[0].Name != "cached-unlabeled" ||
			dec.RejectedCandidates[0].FailedConstraint != "label_mismatch" {
			t.Fatalf("rejected = %+v", dec.RejectedCandidates)
		}
	})

	t.Run("pinned ineligible label is unplaceable with no fallback", func(t *testing.T) {
		req := baseReq
		req.HostPin = "cached-unlabeled"
		dec := placement.Evaluate(hosts, req, at, policy)
		if dec.Mode != "unplaceable" || dec.Chosen != nil {
			t.Fatalf("decision = %+v, want unplaceable", dec)
		}
		if !strings.HasPrefix(dec.WaitingReason, `explicit host override "cached-unlabeled" rejected: label_mismatch`) {
			t.Fatalf("waitingReason = %q", dec.WaitingReason)
		}
		for _, c := range dec.Candidates {
			if c.Selected {
				t.Fatalf("candidate selected despite rejected pin: %+v", c)
			}
			if c.Name == "labeled-plain" && c.OverriddenBy == "" {
				t.Fatalf("eligible fallback not marked overridden: %+v", c)
			}
		}
	})

	t.Run("host pin selects lower-scored eligible host", func(t *testing.T) {
		cachedEligible := placementTestHost(at, placement.Host{
			Name: "cached-eligible", Labels: []string{"zone"},
			CacheEnabled: true, CacheDigests: []string{digest}, Health: "healthy",
		})
		plainEligible := placementTestHost(at, placement.Host{
			Name: "plain-eligible", Labels: []string{"zone"},
			CacheEnabled: false, Health: "healthy",
		})
		req := baseReq
		req.HostPin = "plain-eligible"
		dec := placement.Evaluate([]placement.Host{cachedEligible, plainEligible}, req, at, policy)
		if dec.Chosen == nil || dec.Chosen.Name != "plain-eligible" || dec.Chosen.DecidedBy != placementDecidedByOverride {
			t.Fatalf("chosen = %+v, want explicit override plain-eligible", dec.Chosen)
		}
		cached := placementCandidateByName(t, dec, "cached-eligible")
		if !cached.Eligible || cached.Selected || cached.OverriddenBy != "explicit_host_override:host=plain-eligible" {
			t.Fatalf("overridden candidate = %+v", cached)
		}
		if *cached.TotalScore <= *dec.Chosen.TotalScore {
			t.Fatalf("fixture must pin a lower-scored host: cached=%d pinned=%d", *cached.TotalScore, *dec.Chosen.TotalScore)
		}
		found := false
		for _, o := range dec.Overrides {
			if o.Type == "host" && o.Value == "plain-eligible" && o.Applied && o.Source == "job" {
				found = true
			}
		}
		if !found {
			t.Fatalf("missing applied host override: %+v", dec.Overrides)
		}
	})

	t.Run("stale pin rejected without fallback or reservation", func(t *testing.T) {
		stale := placementTestHost(at, placement.Host{
			Name: "stale", Labels: []string{"zone"},
			Seen:         at.Add(-40 * time.Second),
			Health:       "healthy",
			CacheEnabled: true, CacheDigests: []string{digest},
		})
		req := baseReq
		req.HostPin = "stale"
		dec := placement.Evaluate([]placement.Host{stale, hosts[1]}, req, at, policy)
		if dec.Mode != "unplaceable" || dec.Chosen != nil {
			t.Fatalf("decision = %+v, want unplaceable", dec)
		}
		want := `explicit host override "stale" rejected: stale_heartbeat (heartbeat age 40s > ttl 30s)`
		if dec.WaitingReason != want {
			t.Fatalf("waitingReason = %q, want %q", dec.WaitingReason, want)
		}
		var staleRejected bool
		for _, r := range dec.RejectedCandidates {
			if r.Name == "stale" && r.FailedConstraint == "stale_heartbeat" {
				staleRejected = true
			}
		}
		if !staleRejected {
			t.Fatalf("stale not rejected: %+v", dec.RejectedCandidates)
		}

		// Registry integration: rejected pin reserves nothing.
		r := newHostRegistry(30 * time.Second)
		r.now = func() time.Time { return at }
		r.register("stale", "10.0.0.1:1", []string{"zone"}, mkGpus(0))
		r.mu.Lock()
		r.hosts["stale"].Seen = at.Add(-40 * time.Second).Format(time.RFC3339Nano)
		r.mu.Unlock()
		r.register("live", "10.0.0.2:1", []string{"zone"}, mkGpus(0))
		h, gpus, lease, rdec, ok := r.pickAndReserveScored(req)
		if ok || lease != nil || h.Name != "" || len(gpus) != 0 || rdec.Mode != "unplaceable" {
			t.Fatalf("registry pin result = host=%q gpus=%v lease=%v ok=%v dec=%+v", h.Name, gpus, lease, ok, rdec)
		}
		for _, listed := range r.list() {
			for _, gpu := range listed.Gpus {
				if gpu.Busy {
					t.Fatalf("rejected pin reserved GPU: %+v", listed)
				}
			}
		}
	})

	t.Run("admin drain precedes and rejects pin", func(t *testing.T) {
		drained := placementTestHost(at, placement.Host{
			Name: "drained", Labels: []string{"zone"}, Drained: true, Health: "healthy",
		})
		live := hosts[1]
		req := baseReq
		req.HostPin = "drained"
		dec := placement.Evaluate([]placement.Host{live, drained}, req, at, policy)
		if dec.Mode != "unplaceable" || dec.Chosen != nil {
			t.Fatalf("decision = %+v, want unplaceable", dec)
		}
		if !strings.Contains(dec.WaitingReason, "admin_drained") {
			t.Fatalf("waitingReason = %q, want admin reason", dec.WaitingReason)
		}
		var adminOverride bool
		for _, o := range dec.Overrides {
			if o.Source == "admin" && o.Type == "drain" && o.Value == "drained" && o.Applied {
				adminOverride = true
			}
		}
		if !adminOverride {
			t.Fatalf("missing admin drain override: %+v", dec.Overrides)
		}
		if c := placementCandidateByName(t, dec, "drained"); c.Eligible {
			t.Fatalf("drained candidate remained eligible: %+v", c)
		}
	})

	t.Run("avoidHosts and additive labels only shrink candidate set", func(t *testing.T) {
		req := baseReq
		req.HostPin = "labeled-plain"
		req.AvoidHosts = []string{"labeled-plain"}
		dec := placement.Evaluate(hosts, req, at, policy)
		if dec.Mode != "unplaceable" || dec.Chosen != nil || !strings.Contains(dec.WaitingReason, "avoid_host") {
			t.Fatalf("pin+avoid decision = %+v", dec)
		}

		req = baseReq
		req.RequireLabels = []string{"extra"}
		dec = placement.Evaluate(hosts, req, at, policy)
		if dec.Mode != "unplaceable" {
			t.Fatalf("additive label decision = %+v, want unplaceable", dec)
		}
		for _, r := range dec.RejectedCandidates {
			if r.FailedConstraint != "label_mismatch" {
				t.Fatalf("additive label rejection = %+v", r)
			}
		}
	})

	t.Run("GPU capacity is hard and allocates concrete devices", func(t *testing.T) {
		at := placementTestClock()
		r := newHostRegistry(30 * time.Second)
		r.now = func() time.Time { return at }
		r.register("cached-short", "10.0.0.1:1", []string{"gpu"}, mkGpus(0))
		r.register("enough", "10.0.0.2:1", []string{"gpu"}, mkGpus(0, 1))
		r.reportCache(hostCacheReport{Name: "cached-short", Enabled: true, Digests: []string{digest}})
		req := placement.Request{
			RequiredLabels: []string{"gpu"},
			GPURequest:     2,
			InputFiles:     []placement.InputFile{{Digest: digest, SizeBytes: 1 * placementTestMiB}},
		}
		h, gpus, lease, dec, ok := r.pickAndReserveScored(req)
		if !ok || h.Name != "enough" || !reflect.DeepEqual(gpus, []int{0, 1}) || lease == nil {
			t.Fatalf("GPU placement = host=%q gpus=%v lease=%v ok=%v dec=%+v", h.Name, gpus, lease, ok, dec)
		}
		var shortRejected bool
		for _, rej := range dec.RejectedCandidates {
			if rej.Name == "cached-short" && rej.FailedConstraint == "insufficient_gpus" {
				shortRejected = true
			}
		}
		if !shortRejected {
			t.Fatalf("cached-short not rejected: %+v", dec.RejectedCandidates)
		}
		listed := r.list()
		for _, lh := range listed {
			if lh.Name == "enough" {
				if !lh.Gpus[0].Busy || !lh.Gpus[1].Busy {
					t.Fatalf("reserved GPUs not busy: %+v", lh.Gpus)
				}
			}
		}
		r.releasePlacementLease(lease)
		r.releasePlacementLease(lease) // idempotent
		for _, lh := range r.list() {
			if lh.Name == "enough" && (lh.Gpus[0].Busy || lh.Gpus[1].Busy) {
				t.Fatalf("released GPUs still busy: %+v", lh.Gpus)
			}
		}
	})
}
