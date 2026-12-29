package placement

import (
	"encoding/json"
	"reflect"
	"slices"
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
func placementTestHost(at time.Time, h Host) Host {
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

func placementExample1(t *testing.T) (time.Time, []Host, Request) {
	t.Helper()
	at := placementTestClock()
	dA := placementTestDigest("alpha-file")
	dB := placementTestDigest("beta-file")
	fileA := 600 * placementTestMiB
	fileB := 400 * placementTestMiB
	req := Request{
		JobID:                 "job-1",
		Pipeline:              "pipe",
		RequiredLabels:        []string{"batch"},
		CPURequestMillis:      2000,
		MemoryRequestBytes:    2 * placementTestGiB,
		DiskRequestBytes:      10 * placementTestGiB,
		SourceReadBytesPerSec: 200 * placementTestMiB,
		InputFiles: []InputFile{
			{Digest: dA, SizeBytes: fileA},
			{Digest: dB, SizeBytes: fileB},
		},
		History: []DurationSample{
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
	alpha := placementTestHost(at, Host{
		Name: "alpha", Labels: []string{"batch"},
		CPUCapacityMillis: 8000, MemoryCapacityBytes: 16 * placementTestGiB, DiskCapacityBytes: 100 * placementTestGiB,
		MaxInFlight: 4, InFlight: 1,
		ReservedCPUMillis: 2000, ReservedMemoryBytes: 4 * placementTestGiB, ReservedDiskBytes: 20 * placementTestGiB,
		CacheEnabled: true, CacheDigests: []string{dA, dB}, CacheReportedAt: at.Add(-5 * time.Second),
		LinkBytesPerSec: 200 * placementTestMiB, Health: "healthy", HealthReportedAt: at.Add(-2 * time.Second),
		MetricsReportedAt: at.Add(-5 * time.Second),
	})
	beta := placementTestHost(at, Host{
		Name: "beta", Labels: []string{"batch"},
		CPUCapacityMillis: 4000, MemoryCapacityBytes: 8 * placementTestGiB, DiskCapacityBytes: 50 * placementTestGiB,
		MaxInFlight: 4, InFlight: 0,
		ReservedCPUMillis: 1000, ReservedMemoryBytes: 1 * placementTestGiB, ReservedDiskBytes: 5 * placementTestGiB,
		CacheEnabled: true, CacheDigests: []string{dA}, CacheReportedAt: at.Add(-5 * time.Second),
		LinkBytesPerSec: 100 * placementTestMiB, Health: "healthy", HealthReportedAt: at.Add(-2 * time.Second),
		MetricsReportedAt: at.Add(-5 * time.Second),
	})
	gamma := placementTestHost(at, Host{
		Name: "gamma", Labels: []string{"batch"},
		CPUCapacityMillis: 8000, MemoryCapacityBytes: 16 * placementTestGiB, DiskCapacityBytes: 100 * placementTestGiB,
		MaxInFlight: 4, InFlight: 0,
		CacheEnabled: false, LinkBytesPerSec: 100 * placementTestMiB,
		Health: "healthy", HealthReportedAt: at.Add(-2 * time.Second),
		MetricsReportedAt: at.Add(-5 * time.Second),
	})
	return at, []Host{gamma, alpha, beta}, req
}

func placementCandidateByName(t *testing.T, dec Decision, name string) Candidate {
	t.Helper()
	for _, c := range dec.Candidates {
		if c.Name == name {
			return c
		}
	}
	t.Fatalf("candidate %q not found in %+v", name, dec.Candidates)
	return Candidate{}
}

func TestPlacementScoreExample1HeterogeneousFleet(t *testing.T) {
	at, hosts, req := placementExample1(t)
	dec := Evaluate(hosts, req, at, PolicyForTTL(30*time.Second))

	if dec.Mode != "worker" || dec.Chosen == nil || dec.Chosen.Name != "alpha" {
		t.Fatalf("chosen = %+v mode=%q, want alpha", dec.Chosen, dec.Mode)
	}
	if dec.Chosen.DecidedBy != placementDecidedByScore || dec.Chosen.Rank != 1 || !dec.Chosen.Selected {
		t.Fatalf("chosen decision = %+v", dec.Chosen)
	}
	if dec.Chosen.TotalScore == nil || *dec.Chosen.TotalScore != 850 {
		t.Fatalf("alpha total = %v, want 850", dec.Chosen.TotalScore)
	}
	if dec.ScoringPolicyVersion != PolicyVersionV1 || dec.SchemaVersion != 1 || dec.EvaluatedAt != at.Format(time.RFC3339Nano) {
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
	req := Request{
		RequiredLabels: []string{"zone"},
		InputFiles:     []InputFile{{Digest: digest, SizeBytes: 1 * placementTestMiB}},
	}
	cached := placementTestHost(at, Host{
		Name: "cached", Labels: []string{"zone"},
		CacheEnabled: true, CacheDigests: []string{digest}, CacheReportedAt: at.Add(-time.Second),
		Health: "healthy", HealthReportedAt: at.Add(-time.Second),
	})
	plain := placementTestHost(at, Host{
		Name: "plain", Labels: []string{"zone"},
		CacheEnabled: false, Health: "healthy", HealthReportedAt: at.Add(-time.Second),
	})
	dec := Evaluate([]Host{plain, cached}, req, at, PolicyForTTL(30*time.Second))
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

func TestPlacementScoreDeterministicTies(t *testing.T) {
	at := placementTestClock()
	policy := PolicyForTTL(30 * time.Second)
	req := Request{RequiredLabels: []string{"zone"}}
	mkHost := func(name string) Host {
		return placementTestHost(at, Host{
			Name: name, Labels: []string{"zone"}, Health: "healthy",
		})
	}
	dec1 := Evaluate([]Host{mkHost("worker-b"), mkHost("worker-a")}, req, at, policy)
	if dec1.Chosen == nil || dec1.Chosen.Name != "worker-a" || dec1.Chosen.DecidedBy != placementDecidedByHostName {
		t.Fatalf("tie chosen = %+v, want worker-a by host name", dec1.Chosen)
	}
	if !dec1.TieBreak.Applied || dec1.TieBreak.Step != placementDecidedByHostName ||
		dec1.TieBreak.Winner != "worker-a" || dec1.TieBreak.RunnerUp != "worker-b" {
		t.Fatalf("tieBreak = %+v", dec1.TieBreak)
	}
	dec2 := Evaluate([]Host{mkHost("worker-a"), mkHost("worker-b")}, req, at, policy)
	j1, _ := json.Marshal(dec1)
	j2, _ := json.Marshal(dec2)
	if string(j1) != string(j2) {
		t.Fatalf("decision changed with host insertion order:\n%s\n%s", j1, j2)
	}

	// Distinct exact history durations whose rounded points tie: the exact
	// median breaks the tie (ADR example 3).
	history := func(host string, micros int64) []DurationSample {
		var out []DurationSample
		for i := 1; i <= 3; i++ {
			out = append(out, DurationSample{Host: host, DurationMicros: micros, At: at.Add(-time.Duration(i) * time.Hour)})
		}
		return out
	}
	reqHist := Request{
		RequiredLabels: []string{"zone"},
		History: append(append(append(append([]DurationSample{},
			history("worker-a", 10_000_000)...),
			history("worker-b", 10_400_000)...),
			history("helper-fast", 1_000_000)...),
			history("slow", 1_000_000_000)...),
	}
	helper := placementTestHost(at, Host{
		Name: "helper-fast", Labels: []string{"zone"}, Health: "degraded", HealthReportedAt: at.Add(-time.Second),
	})
	slow := placementTestHost(at, Host{
		Name: "slow", Labels: []string{"zone"}, Health: "healthy",
	})
	dec := Evaluate([]Host{mkHost("worker-b"), slow, helper, mkHost("worker-a")}, reqHist, at, policy)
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
	policy := PolicyForTTL(30 * time.Second)

	t.Run("unconstrained job remains local_default", func(t *testing.T) {
		host := placementTestHost(at, Host{Name: "zone-host", Labels: []string{"zone"}, Health: "healthy"})
		dec := Evaluate([]Host{host}, Request{Pipeline: "local"}, at, policy)
		if dec.Mode != "local_default" || dec.Chosen != nil {
			t.Fatalf("unconstrained decision = %+v, want local_default with no worker chosen", dec)
		}
	})

	t.Run("legacy single worker without score metadata", func(t *testing.T) {
		host := Host{Name: "solo", Labels: []string{"zone"}, Seen: at.Add(-time.Second)}
		req := Request{RequiredLabels: []string{"zone"}}
		dec := Evaluate([]Host{host}, req, at, policy)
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
		stale := placementTestHost(at, Host{
			Name: "stale-cache", Labels: []string{"zone"},
			CacheEnabled: true, CacheDigests: []string{digest}, CacheReportedAt: at.Add(-61 * time.Second),
			Health: "healthy",
		})
		fresh := placementTestHost(at, Host{
			Name: "fresh", Labels: []string{"zone"}, CacheEnabled: true, CacheDigests: []string{digest},
			Health: "healthy",
		})
		req := Request{
			RequiredLabels: []string{"zone"},
			InputFiles:     []InputFile{{Digest: digest, SizeBytes: 1 * placementTestMiB}},
		}
		dec := Evaluate([]Host{stale, fresh}, req, at, policy)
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
		host := placementTestHost(at, Host{
			Name: "stale-link", Labels: []string{"zone"},
			LinkBytesPerSec: 500 * placementTestMiB, MetricsReportedAt: at.Add(-120 * time.Second),
			CPUCapacityMillis: 8000, Health: "healthy",
		})
		req := Request{
			RequiredLabels: []string{"zone"},
			InputFiles:     []InputFile{{Digest: placementTestDigest("x"), SizeBytes: 1 * placementTestMiB}},
		}
		dec := Evaluate([]Host{host}, req, at, policy)
		if dec.Chosen == nil {
			t.Fatalf("stale-link host should remain eligible: %+v", dec)
		}
		tr := dec.Chosen.Factors.Transfer
		if tr.HostRateBytesPerSec != 100*placementTestMiB || tr.RateSource != "default" || tr.EstimateSource != "default" || !tr.Stale {
			t.Fatalf("stale link transfer = %+v", tr)
		}
		if dec.Chosen.Factors.Load.UnknownMetrics == nil || !slices.Contains(dec.Chosen.Factors.Load.UnknownMetrics, "cpu") {
			t.Fatalf("stale capacity must be unknown: %+v", dec.Chosen.Factors.Load)
		}
	})

	t.Run("capacity strict mode rejects unknown and stale", func(t *testing.T) {
		req := Request{RequiredLabels: []string{"zone"}, CPURequestMillis: 1000}
		unknown := placementTestHost(at, Host{Name: "unknown", Labels: []string{"zone"}, Health: "healthy"})
		dec := Evaluate([]Host{unknown}, req, at, policy)
		if dec.Mode != "worker" {
			t.Fatalf("default compatibility should keep unknown capacity eligible: %+v", dec)
		}
		req.RequireCapacity = true
		dec = Evaluate([]Host{unknown}, req, at, policy)
		if dec.Mode != "unplaceable" || len(dec.RejectedCandidates) != 1 || dec.RejectedCandidates[0].FailedConstraint != "capacity_unknown" {
			t.Fatalf("strict unknown decision = %+v", dec)
		}
		stale := placementTestHost(at, Host{
			Name: "stale-cap", Labels: []string{"zone"}, Health: "healthy",
			CPUCapacityMillis: 8000, MetricsReportedAt: at.Add(-120 * time.Second),
		})
		dec = Evaluate([]Host{stale}, req, at, policy)
		if dec.Mode != "unplaceable" || len(dec.RejectedCandidates) != 1 || dec.RejectedCandidates[0].FailedConstraint != "capacity_stale" {
			t.Fatalf("strict stale decision = %+v", dec)
		}
	})

	t.Run("health states score and reject correctly", func(t *testing.T) {
		cases := []struct {
			name       string
			host       Host
			wantState  string
			wantPoints int
			wantRank   int
			wantStale  bool
			rejected   string
		}{
			{"healthy", placementTestHost(at, Host{Name: "h", Labels: []string{"zone"}, Health: "healthy"}), "healthy", 50, 2, false, ""},
			{"degraded", placementTestHost(at, Host{Name: "h", Labels: []string{"zone"}, Health: "degraded"}), "degraded", 25, 1, false, ""},
			{"unknown", placementTestHost(at, Host{Name: "h", Labels: []string{"zone"}}), "unknown", 13, 0, false, ""},
			{"stale", placementTestHost(at, Host{Name: "h", Labels: []string{"zone"}, Health: "healthy", HealthReportedAt: at.Add(-120 * time.Second)}), "unknown", 13, 0, true, ""},
			{"unhealthy", placementTestHost(at, Host{Name: "h", Labels: []string{"zone"}, Health: "unhealthy"}), "", 0, 0, false, "unhealthy"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				dec := Evaluate([]Host{tc.host}, Request{RequiredLabels: []string{"zone"}}, at, policy)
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
	policy := PolicyForTTL(30 * time.Second)

	t.Run("queue delay formula and history source ladder", func(t *testing.T) {
		// Slot overcommit is clamped in the load factor and reflected in queue delay.
		saturated := placementTestHost(at, Host{
			Name: "saturated", Labels: []string{"zone"}, Health: "healthy",
			MaxInFlight: 2, InFlight: 2,
		})
		satDec := Evaluate([]Host{saturated}, Request{RequiredLabels: []string{"zone"}}, at, policy)
		if satDec.Chosen == nil {
			t.Fatalf("saturated host should remain eligible for pending queue: %+v", satDec)
		}
		if satDec.Chosen.Factors.Load.UtilizationBasisPoints != 10000 || satDec.Chosen.Factors.Load.Points != 0 ||
			satDec.Chosen.Factors.Queue.PendingAhead != 1 || satDec.Chosen.Factors.Queue.QueueDelaySeconds != 60 {
			t.Fatalf("saturated load/queue = %+v / %+v", satDec.Chosen.Factors.Load, satDec.Chosen.Factors.Queue)
		}
		hostBusy := placementTestHost(at, Host{
			Name: "busy", Labels: []string{"zone"}, Health: "healthy",
			MaxInFlight: 2, InFlight: 2, WaitingOnHost: 1,
		})
		hostIdle := placementTestHost(at, Host{
			Name: "idle", Labels: []string{"zone"}, Health: "healthy",
			MaxInFlight: 2, InFlight: 0,
		})
		req := Request{
			RequiredLabels: []string{"zone"},
			History: []DurationSample{
				{Host: "busy", DurationMicros: 30_000_000, At: at.Add(-time.Hour)},
				{Host: "busy", DurationMicros: 30_000_000, At: at.Add(-2 * time.Hour)},
				{Host: "busy", DurationMicros: 30_000_000, At: at.Add(-3 * time.Hour)},
				{Host: "idle", DurationMicros: 10_000_000, At: at.Add(-time.Hour)},
				{Host: "idle", DurationMicros: 10_000_000, At: at.Add(-2 * time.Hour)},
				{Host: "idle", DurationMicros: 10_000_000, At: at.Add(-3 * time.Hour)},
			},
		}
		dec := Evaluate([]Host{hostBusy, hostIdle}, req, at, policy)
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
		only := Host{Name: "h", Labels: []string{"zone"}, Seen: at.Add(-time.Second)}
		pipelineSamples := []DurationSample{
			{Host: "", DurationMicros: 10_000_000, At: at.Add(-time.Hour)},
			{Host: "", DurationMicros: 20_000_000, At: at.Add(-2 * time.Hour)},
			{Host: "", DurationMicros: 60_000_000, At: at.Add(-3 * time.Hour)},
			{Host: "", DurationMicros: 999_000_000, At: at.Add(-31 * 24 * time.Hour)},
		}
		req2 := Request{RequiredLabels: []string{"zone"}, History: pipelineSamples}
		dec2 := Evaluate([]Host{only}, req2, at, policy)
		if dec2.Chosen == nil || dec2.Chosen.Factors.History.Source != "pipeline" || dec2.Chosen.Factors.History.Samples != 3 || dec2.Chosen.Factors.History.MedianSeconds != 20 {
			t.Fatalf("pipeline history fallback = %+v", dec2.Chosen)
		}
		dec3 := Evaluate([]Host{only}, Request{RequiredLabels: []string{"zone"}}, at, policy)
		if dec3.Chosen == nil || dec3.Chosen.Factors.History.Source != "default" || dec3.Chosen.Factors.History.MedianSeconds != 60 {
			t.Fatalf("default history fallback = %+v", dec3.Chosen)
		}
	})

	t.Run("soft affinity ratios and hard affinity filter", func(t *testing.T) {
		a := placementTestHost(at, Host{Name: "a", Labels: []string{"zone"}, Health: "healthy"})
		b := placementTestHost(at, Host{Name: "b", Labels: []string{"zone"}, Health: "healthy"})
		req := Request{
			RequiredLabels: []string{"zone"},
			SoftAffinity: []AffinityTerm{
				{Kind: "prefer_host", Target: "a"},
				{Kind: "prefer_label", Target: "zone"},
				{Kind: "avoid_label", Target: "gpu"},
			},
		}
		dec := Evaluate([]Host{b, a}, req, at, policy)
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

		req.RequiredAffinity = []AffinityTerm{{Kind: "prefer_host", Target: "b"}}
		dec = Evaluate([]Host{b, a}, req, at, policy)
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
