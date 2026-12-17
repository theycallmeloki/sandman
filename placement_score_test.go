package main

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	cachepkg "sandman/internal/cache"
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
func placementTestHost(at time.Time, h PlacementHost) PlacementHost {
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

func placementExample1(t *testing.T) (time.Time, []PlacementHost, PlacementRequest) {
	t.Helper()
	at := placementTestClock()
	dA := placementTestDigest("alpha-file")
	dB := placementTestDigest("beta-file")
	fileA := 600 * placementTestMiB
	fileB := 400 * placementTestMiB
	req := PlacementRequest{
		JobID:                 "job-1",
		Pipeline:              "pipe",
		RequiredLabels:        []string{"batch"},
		CPURequestMillis:      2000,
		MemoryRequestBytes:    2 * placementTestGiB,
		DiskRequestBytes:      10 * placementTestGiB,
		SourceReadBytesPerSec: 200 * placementTestMiB,
		InputFiles: []PlacementInputFile{
			{Digest: dA, SizeBytes: fileA},
			{Digest: dB, SizeBytes: fileB},
		},
		History: []PlacementDurationSample{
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
	alpha := placementTestHost(at, PlacementHost{
		Name: "alpha", Labels: []string{"batch"},
		CPUCapacityMillis: 8000, MemoryCapacityBytes: 16 * placementTestGiB, DiskCapacityBytes: 100 * placementTestGiB,
		MaxInFlight: 4, InFlight: 1,
		ReservedCPUMillis: 2000, ReservedMemoryBytes: 4 * placementTestGiB, ReservedDiskBytes: 20 * placementTestGiB,
		CacheEnabled: true, CacheDigests: []string{dA, dB}, CacheReportedAt: at.Add(-5 * time.Second),
		LinkBytesPerSec: 200 * placementTestMiB, Health: "healthy", HealthReportedAt: at.Add(-2 * time.Second),
		MetricsReportedAt: at.Add(-5 * time.Second),
	})
	beta := placementTestHost(at, PlacementHost{
		Name: "beta", Labels: []string{"batch"},
		CPUCapacityMillis: 4000, MemoryCapacityBytes: 8 * placementTestGiB, DiskCapacityBytes: 50 * placementTestGiB,
		MaxInFlight: 4, InFlight: 0,
		ReservedCPUMillis: 1000, ReservedMemoryBytes: 1 * placementTestGiB, ReservedDiskBytes: 5 * placementTestGiB,
		CacheEnabled: true, CacheDigests: []string{dA}, CacheReportedAt: at.Add(-5 * time.Second),
		LinkBytesPerSec: 100 * placementTestMiB, Health: "healthy", HealthReportedAt: at.Add(-2 * time.Second),
		MetricsReportedAt: at.Add(-5 * time.Second),
	})
	gamma := placementTestHost(at, PlacementHost{
		Name: "gamma", Labels: []string{"batch"},
		CPUCapacityMillis: 8000, MemoryCapacityBytes: 16 * placementTestGiB, DiskCapacityBytes: 100 * placementTestGiB,
		MaxInFlight: 4, InFlight: 0,
		CacheEnabled: false, LinkBytesPerSec: 100 * placementTestMiB,
		Health: "healthy", HealthReportedAt: at.Add(-2 * time.Second),
		MetricsReportedAt: at.Add(-5 * time.Second),
	})
	return at, []PlacementHost{gamma, alpha, beta}, req
}

func placementCandidateByName(t *testing.T, dec PlacementDecision, name string) PlacementCandidate {
	t.Helper()
	for _, c := range dec.Candidates {
		if c.Name == name {
			return c
		}
	}
	t.Fatalf("candidate %q not found in %+v", name, dec.Candidates)
	return PlacementCandidate{}
}

func TestPlacementScoreExample1HeterogeneousFleet(t *testing.T) {
	at, hosts, req := placementExample1(t)
	dec := EvaluatePlacement(hosts, req, at, PlacementPolicyForTTL(30*time.Second))

	if dec.Mode != "worker" || dec.Chosen == nil || dec.Chosen.Name != "alpha" {
		t.Fatalf("chosen = %+v mode=%q, want alpha", dec.Chosen, dec.Mode)
	}
	if dec.Chosen.DecidedBy != placementDecidedByScore || dec.Chosen.Rank != 1 || !dec.Chosen.Selected {
		t.Fatalf("chosen decision = %+v", dec.Chosen)
	}
	if dec.Chosen.TotalScore == nil || *dec.Chosen.TotalScore != 850 {
		t.Fatalf("alpha total = %v, want 850", dec.Chosen.TotalScore)
	}
	if dec.ScoringPolicyVersion != PlacementPolicyVersionV1 || dec.SchemaVersion != 1 || dec.EvaluatedAt != at.Format(time.RFC3339Nano) {
		t.Fatalf("decision header = %+v", dec)
	}
	if len(dec.RejectedCandidates) != 0 {
		t.Fatalf("unexpected rejected candidates: %+v", dec.RejectedCandidates)
	}

	wantPoints := map[string]struct {
		total                  int
		load, cache, transfer  int
		queue, history, health int
		affinity               int
	}{
		"alpha": {850, 125, 250, 150, 150, 75, 50, 50},
		"beta":  {653, 63, 150, 90, 150, 100, 50, 50},
		"gamma": {438, 188, 0, 0, 150, 0, 50, 50},
	}
	for name, want := range wantPoints {
		c := placementCandidateByName(t, dec, name)
		if !c.Eligible || c.Selected != (name == "alpha") || c.Factors == nil || c.TotalScore == nil {
			t.Fatalf("%s candidate = %+v", name, c)
		}
		if *c.TotalScore != want.total {
			t.Errorf("%s total = %d, want %d", name, *c.TotalScore, want.total)
		}
		f := c.Factors
		if f.Load.Points != want.load || f.Cache.Points != want.cache || f.Transfer.Points != want.transfer ||
			f.Queue.Points != want.queue || f.History.Points != want.history ||
			f.Health.Points != want.health || f.Affinity.Points != want.affinity {
			t.Errorf("%s factor points = load=%d cache=%d transfer=%d queue=%d history=%d health=%d affinity=%d",
				name, f.Load.Points, f.Cache.Points, f.Transfer.Points, f.Queue.Points,
				f.History.Points, f.Health.Points, f.Affinity.Points)
		}
	}
	alpha := placementCandidateByName(t, dec, "alpha").Factors
	if alpha.Load.UtilizationBasisPoints != 5000 || alpha.Load.MaxDimension != "cpu" {
		t.Errorf("alpha load = %+v", alpha.Load)
	}
	if alpha.Cache.CacheStatus != "hit" || alpha.Cache.CachedBytes != 1048576000 || alpha.Cache.CachedPercent != 100 {
		t.Errorf("alpha cache = %+v", alpha.Cache)
	}
	beta := placementCandidateByName(t, dec, "beta").Factors
	if beta.Cache.CacheStatus != "partial" || beta.Cache.CachedPercent != 60 || beta.Cache.CachedBytes != 629145600 {
		t.Errorf("beta cache = %+v", beta.Cache)
	}
	gamma := placementCandidateByName(t, dec, "gamma").Factors
	if gamma.Cache.CacheStatus != "disabled" || gamma.Transfer.Seconds != 10 || gamma.History.Source != "host" || gamma.History.Samples != 3 {
		t.Errorf("gamma factors = %+v", gamma)
	}
	if gamma.Transfer.EstimateSource != "measured" || gamma.Transfer.Stale {
		t.Errorf("gamma transfer source = %+v", gamma.Transfer)
	}
}

func TestPlacementScoreCachedHostWinsWhenEquivalent(t *testing.T) {
	at := placementTestClock()
	digest := placementTestDigest("cached-input")
	req := PlacementRequest{
		RequiredLabels: []string{"zone"},
		InputFiles:     []PlacementInputFile{{Digest: digest, SizeBytes: 1 * placementTestMiB}},
	}
	cached := placementTestHost(at, PlacementHost{
		Name: "cached", Labels: []string{"zone"},
		CacheEnabled: true, CacheDigests: []string{digest}, CacheReportedAt: at.Add(-time.Second),
		Health: "healthy", HealthReportedAt: at.Add(-time.Second),
	})
	plain := placementTestHost(at, PlacementHost{
		Name: "plain", Labels: []string{"zone"},
		CacheEnabled: false, Health: "healthy", HealthReportedAt: at.Add(-time.Second),
	})
	dec := EvaluatePlacement([]PlacementHost{plain, cached}, req, at, PlacementPolicyForTTL(30*time.Second))
	if dec.Mode != "worker" || dec.Chosen == nil || dec.Chosen.Name != "cached" {
		t.Fatalf("chosen = %+v, want cached", dec.Chosen)
	}
	if *dec.Chosen.TotalScore != 1000 {
		t.Fatalf("cached total = %d, want 1000", *dec.Chosen.TotalScore)
	}
	plainCand := placementCandidateByName(t, dec, "plain")
	if *plainCand.TotalScore >= *dec.Chosen.TotalScore {
		t.Fatalf("plain score = %d, cached = %d; cached must win", *plainCand.TotalScore, *dec.Chosen.TotalScore)
	}
	if plainCand.Factors.Cache.CacheStatus != "disabled" || plainCand.Factors.Transfer.Points != 0 {
		t.Fatalf("plain factors = %+v", plainCand.Factors)
	}
}

func TestPlacementScoreHardConstraintsAndOverridesWin(t *testing.T) {
	at := placementTestClock()
	digest := placementTestDigest("input")
	policy := PlacementPolicyForTTL(30 * time.Second)
	baseReq := PlacementRequest{
		RequiredLabels: []string{"zone"},
		InputFiles:     []PlacementInputFile{{Digest: digest, SizeBytes: 1 * placementTestMiB}},
	}
	hosts := []PlacementHost{
		placementTestHost(at, PlacementHost{
			Name:         "cached-unlabeled",
			CacheEnabled: true, CacheDigests: []string{digest},
			Health: "healthy",
		}),
		placementTestHost(at, PlacementHost{
			Name: "labeled-plain", Labels: []string{"zone"},
			CacheEnabled: false, Health: "healthy",
		}),
	}

	t.Run("label mismatch never relaxed by cache", func(t *testing.T) {
		dec := EvaluatePlacement(hosts, baseReq, at, policy)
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
		dec := EvaluatePlacement(hosts, req, at, policy)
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
		cachedEligible := placementTestHost(at, PlacementHost{
			Name: "cached-eligible", Labels: []string{"zone"},
			CacheEnabled: true, CacheDigests: []string{digest}, Health: "healthy",
		})
		plainEligible := placementTestHost(at, PlacementHost{
			Name: "plain-eligible", Labels: []string{"zone"},
			CacheEnabled: false, Health: "healthy",
		})
		req := baseReq
		req.HostPin = "plain-eligible"
		dec := EvaluatePlacement([]PlacementHost{cachedEligible, plainEligible}, req, at, policy)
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
		stale := placementTestHost(at, PlacementHost{
			Name: "stale", Labels: []string{"zone"},
			Seen:         at.Add(-40 * time.Second),
			Health:       "healthy",
			CacheEnabled: true, CacheDigests: []string{digest},
		})
		req := baseReq
		req.HostPin = "stale"
		dec := EvaluatePlacement([]PlacementHost{stale, hosts[1]}, req, at, policy)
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
		drained := placementTestHost(at, PlacementHost{
			Name: "drained", Labels: []string{"zone"}, Drained: true, Health: "healthy",
		})
		live := hosts[1]
		req := baseReq
		req.HostPin = "drained"
		dec := EvaluatePlacement([]PlacementHost{live, drained}, req, at, policy)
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
		dec := EvaluatePlacement(hosts, req, at, policy)
		if dec.Mode != "unplaceable" || dec.Chosen != nil || !strings.Contains(dec.WaitingReason, "avoid_host") {
			t.Fatalf("pin+avoid decision = %+v", dec)
		}

		req = baseReq
		req.RequireLabels = []string{"extra"}
		dec = EvaluatePlacement(hosts, req, at, policy)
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
		req := PlacementRequest{
			RequiredLabels: []string{"gpu"},
			GPURequest:     2,
			InputFiles:     []PlacementInputFile{{Digest: digest, SizeBytes: 1 * placementTestMiB}},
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

func TestPlacementScoreDeterministicTies(t *testing.T) {
	at := placementTestClock()
	policy := PlacementPolicyForTTL(30 * time.Second)
	req := PlacementRequest{RequiredLabels: []string{"zone"}}
	mkHost := func(name string) PlacementHost {
		return placementTestHost(at, PlacementHost{
			Name: name, Labels: []string{"zone"}, Health: "healthy",
		})
	}
	dec1 := EvaluatePlacement([]PlacementHost{mkHost("worker-b"), mkHost("worker-a")}, req, at, policy)
	if dec1.Chosen == nil || dec1.Chosen.Name != "worker-a" || dec1.Chosen.DecidedBy != placementDecidedByHostName {
		t.Fatalf("tie chosen = %+v, want worker-a by host name", dec1.Chosen)
	}
	if !dec1.TieBreak.Applied || dec1.TieBreak.Step != placementDecidedByHostName ||
		dec1.TieBreak.Winner != "worker-a" || dec1.TieBreak.RunnerUp != "worker-b" {
		t.Fatalf("tieBreak = %+v", dec1.TieBreak)
	}
	dec2 := EvaluatePlacement([]PlacementHost{mkHost("worker-a"), mkHost("worker-b")}, req, at, policy)
	j1, _ := json.Marshal(dec1)
	j2, _ := json.Marshal(dec2)
	if string(j1) != string(j2) {
		t.Fatalf("decision changed with host insertion order:\n%s\n%s", j1, j2)
	}

	// Distinct exact history durations whose rounded points tie: the exact
	// median breaks the tie (ADR example 3).
	history := func(host string, micros int64) []PlacementDurationSample {
		var out []PlacementDurationSample
		for i := 1; i <= 3; i++ {
			out = append(out, PlacementDurationSample{Host: host, DurationMicros: micros, At: at.Add(-time.Duration(i) * time.Hour)})
		}
		return out
	}
	reqHist := PlacementRequest{
		RequiredLabels: []string{"zone"},
		History: append(append(append(append([]PlacementDurationSample{},
			history("worker-a", 10_000_000)...),
			history("worker-b", 10_400_000)...),
			history("helper-fast", 1_000_000)...),
			history("slow", 1_000_000_000)...),
	}
	helper := placementTestHost(at, PlacementHost{
		Name: "helper-fast", Labels: []string{"zone"}, Health: "degraded", HealthReportedAt: at.Add(-time.Second),
	})
	slow := placementTestHost(at, PlacementHost{
		Name: "slow", Labels: []string{"zone"}, Health: "healthy",
	})
	dec := EvaluatePlacement([]PlacementHost{mkHost("worker-b"), slow, helper, mkHost("worker-a")}, reqHist, at, policy)
	if dec.Chosen == nil || dec.Chosen.Name != "worker-a" || dec.Chosen.DecidedBy != placementDecidedByHistory {
		t.Fatalf("history tie chosen = %+v, want worker-a by history duration", dec.Chosen)
	}
	if !dec.TieBreak.Applied || dec.TieBreak.Step != placementDecidedByHistory {
		t.Fatalf("history tieBreak = %+v", dec.TieBreak)
	}
	if dec.TieBreak.WinnerValues.HistoryMicros != 10_000_000 || dec.TieBreak.RunnerValues.HistoryMicros != 10_400_000 {
		t.Fatalf("history tie values = %+v / %+v", dec.TieBreak.WinnerValues, dec.TieBreak.RunnerValues)
	}
}

func TestPlacementScoreMissingAndStaleMetricsDegradeSafely(t *testing.T) {
	at := placementTestClock()
	policy := PlacementPolicyForTTL(30 * time.Second)

	t.Run("unconstrained job remains local_default", func(t *testing.T) {
		host := placementTestHost(at, PlacementHost{Name: "zone-host", Labels: []string{"zone"}, Health: "healthy"})
		dec := EvaluatePlacement([]PlacementHost{host}, PlacementRequest{Pipeline: "local"}, at, policy)
		if dec.Mode != "local_default" || dec.Chosen != nil {
			t.Fatalf("unconstrained decision = %+v, want local_default with no worker chosen", dec)
		}
	})

	t.Run("legacy single worker without score metadata", func(t *testing.T) {
		host := PlacementHost{Name: "solo", Labels: []string{"zone"}, Seen: at.Add(-time.Second)}
		req := PlacementRequest{RequiredLabels: []string{"zone"}}
		dec := EvaluatePlacement([]PlacementHost{host}, req, at, policy)
		if dec.Mode != "worker" || dec.Chosen == nil || dec.Chosen.Name != "solo" {
			t.Fatalf("decision = %+v", dec)
		}
		if *dec.Chosen.TotalScore != 713 {
			t.Fatalf("solo total = %d, want 713 (neutral defaults + unknown health)", *dec.Chosen.TotalScore)
		}
		f := dec.Chosen.Factors
		if !f.Load.Fallback || f.Load.Points != 250 || !reflect.DeepEqual(f.Load.UnknownMetrics, []string{"cpu", "memory", "disk", "slots"}) {
			t.Fatalf("legacy load = %+v", f.Load)
		}
		if f.Cache.CacheStatus != "no_inputs" || f.Cache.Points != 0 {
			t.Fatalf("legacy cache = %+v", f.Cache)
		}
		if f.Transfer.RateSource != "default" || f.Transfer.Stale || f.Transfer.Points != 150 {
			t.Fatalf("legacy transfer = %+v", f.Transfer)
		}
		if f.Queue.ConcurrencyKnown || f.Queue.MaxInFlight != 0 {
			t.Fatalf("legacy queue = %+v", f.Queue)
		}
		if f.History.Source != "default" || f.History.Samples != 0 || f.History.MedianSeconds != 60 || f.History.Points != 100 {
			t.Fatalf("legacy history = %+v", f.History)
		}
		if f.Health.State != "unknown" || f.Health.Points != 13 || f.Health.Rank != 0 {
			t.Fatalf("legacy health = %+v", f.Health)
		}
		if f.Affinity.Points != 50 || dec.Chosen.ConstraintStatus != "unknown" {
			t.Fatalf("legacy candidate = %+v", dec.Chosen)
		}
	})

	t.Run("stale cache is zero cache points", func(t *testing.T) {
		digest := placementTestDigest("stale")
		stale := placementTestHost(at, PlacementHost{
			Name: "stale-cache", Labels: []string{"zone"},
			CacheEnabled: true, CacheDigests: []string{digest}, CacheReportedAt: at.Add(-61 * time.Second),
			Health: "healthy",
		})
		fresh := placementTestHost(at, PlacementHost{
			Name: "fresh", Labels: []string{"zone"}, CacheEnabled: true, CacheDigests: []string{digest},
			Health: "healthy",
		})
		req := PlacementRequest{
			RequiredLabels: []string{"zone"},
			InputFiles:     []PlacementInputFile{{Digest: digest, SizeBytes: 1 * placementTestMiB}},
		}
		dec := EvaluatePlacement([]PlacementHost{stale, fresh}, req, at, policy)
		if dec.Chosen == nil || dec.Chosen.Name != "fresh" {
			t.Fatalf("chosen = %+v, want fresh", dec.Chosen)
		}
		sc := placementCandidateByName(t, dec, "stale-cache")
		if sc.Factors.Cache.CacheStatus != "stale" || sc.Factors.Cache.CachedBytes != 0 || sc.Factors.Cache.Points != 0 {
			t.Fatalf("stale cache factor = %+v", sc.Factors.Cache)
		}
		if sc.Factors.Transfer.UncachedBytes != placementTestMiB {
			t.Fatalf("stale cache transfer = %+v", sc.Factors.Transfer)
		}
	})

	t.Run("stale link falls back to default and is labeled", func(t *testing.T) {
		host := placementTestHost(at, PlacementHost{
			Name: "stale-link", Labels: []string{"zone"},
			LinkBytesPerSec: 500 * placementTestMiB, MetricsReportedAt: at.Add(-120 * time.Second),
			CPUCapacityMillis: 8000, Health: "healthy",
		})
		req := PlacementRequest{
			RequiredLabels: []string{"zone"},
			InputFiles:     []PlacementInputFile{{Digest: placementTestDigest("x"), SizeBytes: 1 * placementTestMiB}},
		}
		dec := EvaluatePlacement([]PlacementHost{host}, req, at, policy)
		if dec.Chosen == nil {
			t.Fatalf("stale-link host should remain eligible: %+v", dec)
		}
		tr := dec.Chosen.Factors.Transfer
		if tr.HostRateBytesPerSec != 100*placementTestMiB || tr.RateSource != "default" || tr.EstimateSource != "default" || !tr.Stale {
			t.Fatalf("stale link transfer = %+v", tr)
		}
		if dec.Chosen.Factors.Load.UnknownMetrics == nil || !containsTestString(dec.Chosen.Factors.Load.UnknownMetrics, "cpu") {
			t.Fatalf("stale capacity must be unknown: %+v", dec.Chosen.Factors.Load)
		}
	})

	t.Run("capacity strict mode rejects unknown and stale", func(t *testing.T) {
		req := PlacementRequest{RequiredLabels: []string{"zone"}, CPURequestMillis: 1000}
		unknown := placementTestHost(at, PlacementHost{Name: "unknown", Labels: []string{"zone"}, Health: "healthy"})
		dec := EvaluatePlacement([]PlacementHost{unknown}, req, at, policy)
		if dec.Mode != "worker" {
			t.Fatalf("default compatibility should keep unknown capacity eligible: %+v", dec)
		}
		req.RequireCapacity = true
		dec = EvaluatePlacement([]PlacementHost{unknown}, req, at, policy)
		if dec.Mode != "unplaceable" || len(dec.RejectedCandidates) != 1 || dec.RejectedCandidates[0].FailedConstraint != "capacity_unknown" {
			t.Fatalf("strict unknown decision = %+v", dec)
		}
		stale := placementTestHost(at, PlacementHost{
			Name: "stale-cap", Labels: []string{"zone"}, Health: "healthy",
			CPUCapacityMillis: 8000, MetricsReportedAt: at.Add(-120 * time.Second),
		})
		dec = EvaluatePlacement([]PlacementHost{stale}, req, at, policy)
		if dec.Mode != "unplaceable" || len(dec.RejectedCandidates) != 1 || dec.RejectedCandidates[0].FailedConstraint != "capacity_stale" {
			t.Fatalf("strict stale decision = %+v", dec)
		}
	})

	t.Run("health states score and reject correctly", func(t *testing.T) {
		cases := []struct {
			name       string
			host       PlacementHost
			wantState  string
			wantPoints int
			wantRank   int
			wantStale  bool
			rejected   string
		}{
			{"healthy", placementTestHost(at, PlacementHost{Name: "h", Labels: []string{"zone"}, Health: "healthy"}), "healthy", 50, 2, false, ""},
			{"degraded", placementTestHost(at, PlacementHost{Name: "h", Labels: []string{"zone"}, Health: "degraded"}), "degraded", 25, 1, false, ""},
			{"unknown", placementTestHost(at, PlacementHost{Name: "h", Labels: []string{"zone"}}), "unknown", 13, 0, false, ""},
			{"stale", placementTestHost(at, PlacementHost{Name: "h", Labels: []string{"zone"}, Health: "healthy", HealthReportedAt: at.Add(-120 * time.Second)}), "unknown", 13, 0, true, ""},
			{"unhealthy", placementTestHost(at, PlacementHost{Name: "h", Labels: []string{"zone"}, Health: "unhealthy"}), "", 0, 0, false, "unhealthy"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				dec := EvaluatePlacement([]PlacementHost{tc.host}, PlacementRequest{RequiredLabels: []string{"zone"}}, at, policy)
				if tc.rejected != "" {
					if dec.Mode != "unplaceable" || len(dec.RejectedCandidates) != 1 || dec.RejectedCandidates[0].FailedConstraint != tc.rejected {
						t.Fatalf("decision = %+v", dec)
					}
					return
				}
				if dec.Chosen == nil {
					t.Fatalf("expected eligible, got %+v", dec)
				}
				h := dec.Chosen.Factors.Health
				if h.State != tc.wantState || h.Points != tc.wantPoints || h.Rank != tc.wantRank || h.Stale != tc.wantStale {
					t.Fatalf("health factor = %+v, want state=%s points=%d rank=%d stale=%v", h, tc.wantState, tc.wantPoints, tc.wantRank, tc.wantStale)
				}
			})
		}
	})
}

func TestPlacementScoreQueueHistoryAffinity(t *testing.T) {
	at := placementTestClock()
	policy := PlacementPolicyForTTL(30 * time.Second)

	t.Run("queue delay formula and history source ladder", func(t *testing.T) {
		// Slot overcommit is clamped in the load factor and reflected in queue delay.
		saturated := placementTestHost(at, PlacementHost{
			Name: "saturated", Labels: []string{"zone"}, Health: "healthy",
			MaxInFlight: 2, InFlight: 2,
		})
		satDec := EvaluatePlacement([]PlacementHost{saturated}, PlacementRequest{RequiredLabels: []string{"zone"}}, at, policy)
		if satDec.Chosen == nil {
			t.Fatalf("saturated host should remain eligible for pending queue: %+v", satDec)
		}
		if satDec.Chosen.Factors.Load.UtilizationBasisPoints != 10000 || satDec.Chosen.Factors.Load.Points != 0 ||
			satDec.Chosen.Factors.Queue.PendingAhead != 1 || satDec.Chosen.Factors.Queue.QueueDelaySeconds != 60 {
			t.Fatalf("saturated load/queue = %+v / %+v", satDec.Chosen.Factors.Load, satDec.Chosen.Factors.Queue)
		}
		hostBusy := placementTestHost(at, PlacementHost{
			Name: "busy", Labels: []string{"zone"}, Health: "healthy",
			MaxInFlight: 2, InFlight: 2, WaitingOnHost: 1,
		})
		hostIdle := placementTestHost(at, PlacementHost{
			Name: "idle", Labels: []string{"zone"}, Health: "healthy",
			MaxInFlight: 2, InFlight: 0,
		})
		req := PlacementRequest{
			RequiredLabels: []string{"zone"},
			History: []PlacementDurationSample{
				{Host: "busy", DurationMicros: 30_000_000, At: at.Add(-time.Hour)},
				{Host: "busy", DurationMicros: 30_000_000, At: at.Add(-2 * time.Hour)},
				{Host: "busy", DurationMicros: 30_000_000, At: at.Add(-3 * time.Hour)},
				{Host: "idle", DurationMicros: 10_000_000, At: at.Add(-time.Hour)},
				{Host: "idle", DurationMicros: 10_000_000, At: at.Add(-2 * time.Hour)},
				{Host: "idle", DurationMicros: 10_000_000, At: at.Add(-3 * time.Hour)},
			},
		}
		dec := EvaluatePlacement([]PlacementHost{hostBusy, hostIdle}, req, at, policy)
		if dec.Chosen == nil || dec.Chosen.Name != "idle" {
			t.Fatalf("chosen = %+v, want idle", dec.Chosen)
		}
		busy := placementCandidateByName(t, dec, "busy").Factors
		if !busy.Queue.ConcurrencyKnown || busy.Queue.PendingAhead != 2 || busy.Queue.QueueDelaySeconds != 60 {
			t.Fatalf("busy queue = %+v", busy.Queue)
		}
		if busy.Queue.DurationSource != "host" || busy.History.Source != "host" || busy.History.Samples != 3 || busy.History.MedianSeconds != 30 {
			t.Fatalf("busy history/queue source = %+v / %+v", busy.History, busy.Queue)
		}

		// Host fallback -> pipeline fallback -> default; old samples ignored.
		only := PlacementHost{Name: "h", Labels: []string{"zone"}, Seen: at.Add(-time.Second)}
		pipelineSamples := []PlacementDurationSample{
			{Host: "", DurationMicros: 10_000_000, At: at.Add(-time.Hour)},
			{Host: "", DurationMicros: 20_000_000, At: at.Add(-2 * time.Hour)},
			{Host: "", DurationMicros: 60_000_000, At: at.Add(-3 * time.Hour)},
			{Host: "", DurationMicros: 999_000_000, At: at.Add(-31 * 24 * time.Hour)},
		}
		req2 := PlacementRequest{RequiredLabels: []string{"zone"}, History: pipelineSamples}
		dec2 := EvaluatePlacement([]PlacementHost{only}, req2, at, policy)
		if dec2.Chosen == nil || dec2.Chosen.Factors.History.Source != "pipeline" || dec2.Chosen.Factors.History.Samples != 3 || dec2.Chosen.Factors.History.MedianSeconds != 20 {
			t.Fatalf("pipeline history fallback = %+v", dec2.Chosen)
		}
		dec3 := EvaluatePlacement([]PlacementHost{only}, PlacementRequest{RequiredLabels: []string{"zone"}}, at, policy)
		if dec3.Chosen == nil || dec3.Chosen.Factors.History.Source != "default" || dec3.Chosen.Factors.History.MedianSeconds != 60 {
			t.Fatalf("default history fallback = %+v", dec3.Chosen)
		}
	})

	t.Run("soft affinity ratios and hard affinity filter", func(t *testing.T) {
		a := placementTestHost(at, PlacementHost{Name: "a", Labels: []string{"zone"}, Health: "healthy"})
		b := placementTestHost(at, PlacementHost{Name: "b", Labels: []string{"zone"}, Health: "healthy"})
		req := PlacementRequest{
			RequiredLabels: []string{"zone"},
			SoftAffinity: []PlacementAffinityTerm{
				{Kind: "prefer_host", Target: "a"},
				{Kind: "prefer_label", Target: "zone"},
				{Kind: "avoid_label", Target: "gpu"},
			},
		}
		dec := EvaluatePlacement([]PlacementHost{b, a}, req, at, policy)
		if dec.Chosen == nil || dec.Chosen.Name != "a" {
			t.Fatalf("soft affinity chosen = %+v, want a", dec.Chosen)
		}
		af := dec.Chosen.Factors.Affinity
		if af.Total != 3 || af.Satisfied != 3 || af.Points != 50 || af.Ratio != 1 {
			t.Fatalf("soft affinity factor = %+v", af)
		}
		bf := placementCandidateByName(t, dec, "b").Factors.Affinity
		if bf.Total != 3 || bf.Satisfied != 2 || bf.Points != 33 {
			t.Fatalf("soft affinity b = %+v", bf)
		}

		req.RequiredAffinity = []PlacementAffinityTerm{{Kind: "prefer_host", Target: "b"}}
		dec = EvaluatePlacement([]PlacementHost{b, a}, req, at, policy)
		if dec.Chosen == nil || dec.Chosen.Name != "b" {
			t.Fatalf("hard affinity chosen = %+v, want b", dec.Chosen)
		}
		var rejectedA bool
		for _, r := range dec.RejectedCandidates {
			if r.Name == "a" && r.FailedConstraint == "required_affinity_violated" {
				rejectedA = true
			}
		}
		if !rejectedA {
			t.Fatalf("hard affinity did not filter a: %+v", dec.RejectedCandidates)
		}
	})
}

func TestPlacementScoreRegistryCacheAndLease(t *testing.T) {
	at := placementTestClock()
	digest := placementTestDigest("registry-cache")
	r := newHostRegistry(30 * time.Second)
	r.now = func() time.Time { return at }
	r.register("host-a", "10.0.0.1:1", []string{"zone"}, nil)
	r.register("host-b", "10.0.0.2:1", []string{"zone"}, nil)
	r.reportCache(hostCacheReport{Name: "host-b", Enabled: true, Digests: []string{digest}})
	req := PlacementRequest{
		JobID:          "job-reg",
		Pipeline:       "pipe",
		RequiredLabels: []string{"zone"},
		InputFiles:     []PlacementInputFile{{Digest: digest, SizeBytes: 1 * placementTestMiB}},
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

func containsTestString(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}
