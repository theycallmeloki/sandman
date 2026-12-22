package main

// End-to-end parity tests for the extracted placement scoring layout:
// versioned policy wire shape, deterministic ordering, unknown/stale
// fail-closed behavior, precedence/refusal strings, stored explain
// validation, and tie-break determinism across policy versions.

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"sandman/client"
)

func placementLayoutFixture(t *testing.T) (time.Time, []PlacementHost, PlacementRequest) {
	t.Helper()
	at := placementTestClock()
	digestA := placementTestDigest("layout-parity-a")
	digestB := placementTestDigest("layout-parity-b")
	fileA := 256 * placementTestMiB
	fileB := 192 * placementTestMiB

	var history []PlacementDurationSample
	for i, host := range []string{"worker-a", "worker-b"} {
		base := int64(20+i*10) * int64(time.Second/time.Microsecond)
		for j := range 3 {
			history = append(history, PlacementDurationSample{
				Host: host, DurationMicros: base, At: at.Add(-time.Duration(j+1) * time.Minute),
			})
		}
	}
	req := PlacementRequest{
		JobID: "job-layout", Pipeline: "pipe",
		RequiredLabels:        []string{" batch ", "batch", ""},
		RequireLabels:         []string{"gpu"},
		GPURequest:            1,
		CPURequestMillis:      1000,
		MemoryRequestBytes:    placementTestGiB,
		DiskRequestBytes:      2 * placementTestGiB,
		SourceReadBytesPerSec: 200 * placementTestMiB,
		InputFiles: []PlacementInputFile{
			{Digest: digestB, SizeBytes: fileB},
			{Digest: digestA, SizeBytes: fileA},
			{Digest: digestA, SizeBytes: fileA / 2},
		},
		History: history,
		RequiredAffinity: []PlacementAffinityTerm{
			{Kind: "avoid_host", Target: "worker-z"},
		},
		SoftAffinity: []PlacementAffinityTerm{
			{Kind: "prefer_label", Target: "gpu"},
			{Kind: "prefer_host", Target: "worker-a"},
			{Kind: "prefer_host", Target: "worker-b"},
		},
		ReferenceHosts: map[string]string{"job-ref-a": "worker-a", "job-ref-b": "worker-b"},
		CapacityHistory: placementV2History(at, map[string][3]int{
			"worker-a": {2000, 4000, 6000},
			"worker-b": {5000, 5000, 5000},
		}),
		ObjectStore: &PlacementObjectStoreHint{
			Enabled: true, Available: true, CoverageKnown: true,
			CoveredDigests: []string{digestA, digestB},
			Source:         "configured", ObservedAt: at,
			ReadRateBytesPerSec: 400 * placementTestMiB,
		},
		LocalityHints: []PlacementLocalityHint{
			{Kind: "host_zone", Host: "worker-a", Zone: "zone-a", Source: "configured"},
			{Kind: "host_zone", Host: "worker-b", Zone: "zone-b", Source: "configured"},
		},
	}
	mkHost := func(name string, idx int, cacheDigests []string, cpu, link int64) PlacementHost {
		health := "healthy"
		if idx%2 == 1 {
			health = "degraded"
		}
		return placementTestHost(at, PlacementHost{
			Name: name, Labels: []string{"batch", "gpu"},
			CPUCapacityMillis: cpu, MemoryCapacityBytes: 32 * placementTestGiB, DiskCapacityBytes: 200 * placementTestGiB,
			MaxInFlight: 8, InFlight: idx, WaitingOnHost: idx % 2,
			ReservedCPUMillis:   int64(idx) * 1000,
			ReservedMemoryBytes: int64(idx) * placementTestGiB,
			ReservedDiskBytes:   int64(idx) * 5 * placementTestGiB,
			LinkBytesPerSec:     link, Health: health, HealthReportedAt: at.Add(-2 * time.Second),
			MetricsReportedAt: at.Add(-5 * time.Second),
			CacheEnabled:      true, CacheDigests: cacheDigests, CacheReportedAt: at.Add(-5 * time.Second),
			Gpus: []GpuInfo{{Index: 0}, {Index: 1, Busy: idx%2 == 0}},
		})
	}
	alpha := mkHost("worker-a", 1, []string{digestA, digestB}, 8000, 200*placementTestMiB)
	beta := mkHost("worker-b", 0, []string{digestA}, 4000, 100*placementTestMiB)
	return at, []PlacementHost{beta, alpha}, req
}

// placementLayoutReverse flips every ordering-sensitive input slice and host
// field so a deterministic evaluator must produce byte-identical output.
func placementLayoutReverse(hosts []PlacementHost, req PlacementRequest) ([]PlacementHost, PlacementRequest) {
	revHosts := make([]PlacementHost, len(hosts))
	for i := range hosts {
		src := hosts[len(hosts)-1-i]
		cp := src
		cp.Labels = slices.Clone(src.Labels)
		slices.Reverse(cp.Labels)
		cp.Gpus = slices.Clone(src.Gpus)
		slices.Reverse(cp.Gpus)
		cp.CacheDigests = slices.Clone(src.CacheDigests)
		slices.Reverse(cp.CacheDigests)
		revHosts[i] = cp
	}
	r := req
	r.RequiredLabels = slices.Clone(req.RequiredLabels)
	slices.Reverse(r.RequiredLabels)
	r.RequireLabels = slices.Clone(req.RequireLabels)
	slices.Reverse(r.RequireLabels)
	r.AvoidHosts = slices.Clone(req.AvoidHosts)
	slices.Reverse(r.AvoidHosts)
	r.RequiredAffinity = slices.Clone(req.RequiredAffinity)
	slices.Reverse(r.RequiredAffinity)
	r.SoftAffinity = slices.Clone(req.SoftAffinity)
	slices.Reverse(r.SoftAffinity)
	r.InputFiles = slices.Clone(req.InputFiles)
	slices.Reverse(r.InputFiles)
	r.History = slices.Clone(req.History)
	slices.Reverse(r.History)
	r.LocalityHints = slices.Clone(req.LocalityHints)
	slices.Reverse(r.LocalityHints)
	r.ReferenceHosts = make(map[string]string, len(req.ReferenceHosts))
	refKeys := make([]string, 0, len(req.ReferenceHosts))
	for k := range req.ReferenceHosts {
		refKeys = append(refKeys, k)
	}
	sort.Strings(refKeys)
	for _, k := range refKeys {
		r.ReferenceHosts[k] = req.ReferenceHosts[k]
	}
	r.CapacityHistory = slices.Clone(req.CapacityHistory)
	slices.Reverse(r.CapacityHistory)
	for i := range r.CapacityHistory {
		hs := slices.Clone(r.CapacityHistory[i].Hosts)
		slices.Reverse(hs)
		r.CapacityHistory[i].Hosts = hs
	}
	if req.ObjectStore != nil {
		osHint := *req.ObjectStore
		osHint.CoveredDigests = slices.Clone(req.ObjectStore.CoveredDigests)
		slices.Reverse(osHint.CoveredDigests)
		r.ObjectStore = &osHint
	}
	return revHosts, r
}

func TestPlacementPolicyVersionWireParity(t *testing.T) {
	at, hosts, req := placementLayoutFixture(t)
	cases := []struct {
		name         string
		policy       PlacementPolicy
		wantWeights  PlacementWeights
		wantPredict  bool
		wantLocality bool
	}{
		{
			name:        "placement-policy-v1",
			policy:      PlacementPolicyForTTL(30 * time.Second),
			wantWeights: PlacementWeights{Load: 250, Cache: 250, Transfer: 150, Queue: 150, History: 100, Health: 50, Affinity: 50},
		},
		{
			name:   "placement-policy-v2",
			policy: placementV2Policy(at, false),
			wantWeights: PlacementWeights{
				Load: 200, Cache: 250, Transfer: 150, Queue: 150,
				History: 100, Health: 50, Affinity: 50, PredictedHeadroom: 50,
			},
			wantPredict: true,
		},
		{
			name:         "placement-policy-v3",
			policy:       localityTestPolicy(localityTestConfig(false)),
			wantWeights:  PlacementWeights{Load: 250, Cache: 250, Transfer: 150, Queue: 150, History: 100, Health: 50, Affinity: 50},
			wantLocality: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dec := EvaluatePlacement(hosts, req, at, tc.policy)
			if dec.SchemaVersion != PlacementSchemaVersionV1 || dec.ScoringPolicyVersion != tc.name {
				t.Fatalf("decision identity = schema %d policy %q", dec.SchemaVersion, dec.ScoringPolicyVersion)
			}
			if dec.Mode != "worker" || dec.Chosen == nil || len(dec.Candidates) != 2 {
				t.Fatalf("decision = mode %q chosen %+v candidates %d", dec.Mode, dec.Chosen, len(dec.Candidates))
			}
			if dec.Weights != tc.wantWeights || placementParityWeightsSum(dec.Weights) != 1000 {
				t.Fatalf("weights = %+v, want %+v", dec.Weights, tc.wantWeights)
			}
			if got := dec.Chosen.Factors.PredictedHeadroom != nil; got != tc.wantPredict {
				t.Fatalf("predictedHeadroom presence = %v, want %v", got, tc.wantPredict)
			}
			if got := dec.Chosen.Factors.Locality != nil; got != tc.wantLocality {
				t.Fatalf("locality presence = %v, want %v", got, tc.wantLocality)
			}
			if reason := validatePlacementExplainDecision(&dec); reason != "" {
				t.Fatalf("valid %s decision rejected: %s", tc.name, reason)
			}

			raw, err := json.Marshal(dec)
			if err != nil {
				t.Fatalf("marshal decision: %v", err)
			}
			text := string(raw)
			if tc.wantPredict != strings.Contains(text, `"predictedHeadroom"`) {
				t.Fatalf("v2 predictedHeadroom JSON presence mismatch: %s", text)
			}
			if tc.wantLocality != strings.Contains(text, `"locality"`) {
				t.Fatalf("v3 locality JSON presence mismatch: %s", text)
			}
			if tc.wantLocality && !strings.Contains(text, `"measurement":"modeled"`) {
				t.Fatalf("v3 decision JSON missing modeled measurement: %s", text)
			}
			for _, digest := range []string{req.InputFiles[0].Digest, req.InputFiles[1].Digest} {
				if strings.Contains(text, digest) {
					t.Fatalf("%s decision leaked input digest %q: %s", tc.name, digest, text)
				}
			}

			revHosts, revReq := placementLayoutReverse(hosts, req)
			rev := EvaluatePlacement(revHosts, revReq, at, tc.policy)
			revRaw, err := json.Marshal(rev)
			if err != nil {
				t.Fatalf("marshal reversed decision: %v", err)
			}
			if string(raw) != string(revRaw) {
				t.Fatalf("%s decision depends on input order:\n%s\n%s", tc.name, raw, revRaw)
			}
		})
	}
}

func TestPlacementUnknownStaleFailClosedAllPolicies(t *testing.T) {
	at := placementTestClock()
	digest := placementTestDigest("failclosed-input")
	stale := placementTestHost(at, PlacementHost{
		Name: "worker-stale", Labels: []string{"batch"},
		CPUCapacityMillis: 8000, MemoryCapacityBytes: 16 * placementTestGiB,
		DiskCapacityBytes: 100 * placementTestGiB, MaxInFlight: 4,
		LinkBytesPerSec: 200 * placementTestMiB,
		CacheEnabled:    true, CacheDigests: []string{digest},
		MetricsReportedAt: at.Add(-5 * time.Minute),
		Health:            "healthy", HealthReportedAt: at.Add(-5 * time.Minute),
		CacheReportedAt: at.Add(-5 * time.Minute),
	})
	req := PlacementRequest{
		JobID: "job-failclosed", Pipeline: "pipe",
		RequiredLabels: []string{"batch"},
		InputFiles:     []PlacementInputFile{{Digest: digest, SizeBytes: 10 * placementTestMiB}},
	}

	t.Run("v1 stale metrics fall back without fabricating measurements", func(t *testing.T) {
		dec := EvaluatePlacement([]PlacementHost{stale}, req, at, PlacementPolicyForTTL(30*time.Second))
		ch := dec.Chosen
		if dec.Mode != "worker" || ch == nil || ch.Name != "worker-stale" || ch.Factors == nil {
			t.Fatalf("stale v1 decision = %+v", dec)
		}
		if !ch.Factors.Load.Fallback || ch.Factors.Load.Dimensions["cpu"].Known ||
			ch.Factors.Load.Dimensions["memory"].Known || ch.Factors.Load.Dimensions["disk"].Known ||
			ch.Factors.Load.Dimensions["slots"].Known {
			t.Fatalf("stale load factor fabricated capacity: %+v", ch.Factors.Load)
		}
		if ch.Factors.Cache.CacheStatus != "stale" || ch.Factors.Cache.CachedBytes != 0 || ch.Factors.Cache.Points != 0 {
			t.Fatalf("stale cache factor = %+v", ch.Factors.Cache)
		}
		if !ch.Factors.Transfer.Stale || ch.Factors.Transfer.RateSource != "default" ||
			ch.Factors.Transfer.HostRateBytesPerSec != placementDefaultLinkRateBytes {
			t.Fatalf("stale transfer factor = %+v", ch.Factors.Transfer)
		}
		if ch.Factors.Health.State != "unknown" || !ch.Factors.Health.Stale || ch.Factors.Health.Points != 13 {
			t.Fatalf("stale health factor = %+v", ch.Factors.Health)
		}
		if ch.MetricsFreshness.CapacityStatus != "stale" || ch.MetricsFreshness.LinkStatus != "stale" ||
			ch.MetricsFreshness.HealthStatus != "stale" || ch.MetricsFreshness.CacheStatus != "stale" {
			t.Fatalf("stale freshness = %+v", ch.MetricsFreshness)
		}
		wantUnknown := []string{"cpu", "disk", "memory", "slots"}
		if ch.ConstraintStatus != "unknown" || !slices.Equal(ch.UnknownMetrics, wantUnknown) ||
			!slices.Equal(dec.Constraints.UnknownMetrics, wantUnknown) {
			t.Fatalf("stale unknown metrics: candidate=%v constraints=%v status=%q",
				ch.UnknownMetrics, dec.Constraints.UnknownMetrics, ch.ConstraintStatus)
		}
	})

	t.Run("v2 stale and unknown prediction fail closed", func(t *testing.T) {
		freshCapacity := stale
		freshCapacity.MetricsReportedAt = at.Add(-5 * time.Second)
		staleReq := req
		staleReq.CapacityHistory = placementV2History(at.Add(-10*time.Minute), map[string][3]int{
			"worker-stale": {5000, 5000, 5000},
		})
		advisory := EvaluatePlacement([]PlacementHost{freshCapacity}, staleReq, at, placementV2Policy(at, false))
		if advisory.Mode != "worker" || advisory.Chosen == nil || advisory.Chosen.Factors.PredictedHeadroom == nil {
			t.Fatalf("v2 advisory stale decision = %+v", advisory)
		}
		pf := advisory.Chosen.Factors.PredictedHeadroom
		if pf.Status != "unknown" || pf.Reason != "stale_history" || pf.Points != 0 {
			t.Fatalf("v2 advisory stale prediction = %+v", pf)
		}
		if advisory.Chosen.ConstraintStatus != "unknown" ||
			!slices.Equal(advisory.Chosen.UnknownMetrics, []string{"cpu", "disk", "memory", "slots"}) {
			t.Fatalf("v2 advisory unknown projection = %+v", advisory.Chosen)
		}
		strict := EvaluatePlacement([]PlacementHost{freshCapacity}, staleReq, at, placementV2Policy(at, true))
		wantStrictReason := placementPredictionStrictRefusalReason("prediction_stale", "stale_history")
		if strict.Mode != "unplaceable" || strict.Chosen != nil || strict.WaitingReason != wantStrictReason {
			t.Fatalf("v2 strict stale decision = mode %q waiting %q chosen %+v", strict.Mode, strict.WaitingReason, strict.Chosen)
		}
		if len(strict.RejectedCandidates) != 1 ||
			strict.RejectedCandidates[0].FailedConstraint != "prediction_stale" ||
			strict.RejectedCandidates[0].Detail != "stale_history" ||
			!slices.Equal(strict.RejectedCandidates[0].Reasons, []string{"prediction_stale"}) {
			t.Fatalf("v2 strict stale rejected = %+v", strict.RejectedCandidates)
		}

		unknownStrict := EvaluatePlacement([]PlacementHost{freshCapacity}, req, at, placementV2Policy(at, true))
		wantUnknownReason := placementPredictionStrictRefusalReason("prediction_unknown", "no_history_samples")
		if unknownStrict.Mode != "unplaceable" || unknownStrict.Chosen != nil ||
			unknownStrict.WaitingReason != wantUnknownReason {
			t.Fatalf("v2 strict unknown decision = mode %q waiting %q", unknownStrict.Mode, unknownStrict.WaitingReason)
		}
		if len(unknownStrict.RejectedCandidates) != 1 ||
			unknownStrict.RejectedCandidates[0].FailedConstraint != "prediction_unknown" ||
			unknownStrict.RejectedCandidates[0].Detail != "no_history_samples" {
			t.Fatalf("v2 strict unknown rejected = %+v", unknownStrict.RejectedCandidates)
		}
	})

	t.Run("v3 stale link and cache never earn modeled savings", func(t *testing.T) {
		cfg := localityTestConfig(false)
		cfg.Scheduling.Locality.PreferredZone = ""
		cfg.Scheduling.Locality.HostZones = nil
		advisory := EvaluatePlacement([]PlacementHost{stale}, req, at, localityTestPolicy(cfg))
		if advisory.Mode != "worker" || advisory.Chosen == nil || advisory.Chosen.Factors.Locality == nil {
			t.Fatalf("v3 advisory stale decision = %+v", advisory)
		}
		plan := advisory.Chosen.Factors.Locality
		if plan.Inputs.WorkerHint != "stale" || plan.Inputs.CacheHint != "stale" ||
			!plan.Inputs.BaselineRateStale || plan.Inputs.BaselineRateSource != "default" ||
			plan.Inputs.LocalityHint != "disabled" || plan.LocalityMatch {
			t.Fatalf("v3 stale plan inputs = %+v match=%v", plan.Inputs, plan.LocalityMatch)
		}
		if plan.ModeledBytesSaved != 0 || plan.ModeledSecondsSaved != 0 ||
			plan.ModeledControlPlaneBytesSaved != 0 || plan.ModeledTimeReductionBasisPoints != 0 {
			t.Fatalf("v3 stale plan fabricated savings = %+v", plan)
		}
		if localityPathByName(t, plan, "worker_cache").Status != "unavailable" ||
			localityPathByName(t, plan, "worker_cache").Reason != "cache_stale" ||
			localityPathByName(t, plan, "control_plane_stream").Reason != "host_rate_stale_default_used" {
			t.Fatalf("v3 stale plan paths = %+v", plan.Paths)
		}

		strictCfg := localityTestConfig(true)
		strictCfg.Scheduling.Locality.PreferredZone = ""
		strictCfg.Scheduling.Locality.HostZones = nil
		strict := EvaluatePlacement([]PlacementHost{stale}, req, at, localityTestPolicy(strictCfg))
		wantReason := placementLocalityStrictRefusalReason("locality_stale", "host link metric stale")
		if strict.Mode != "unplaceable" || strict.Chosen != nil || strict.WaitingReason != wantReason {
			t.Fatalf("v3 strict stale decision = mode %q waiting %q", strict.Mode, strict.WaitingReason)
		}
		if len(strict.RejectedCandidates) != 1 ||
			strict.RejectedCandidates[0].FailedConstraint != "locality_stale" ||
			strict.RejectedCandidates[0].Detail != "host link metric stale" ||
			!slices.Equal(strict.RejectedCandidates[0].Reasons, []string{"locality_stale", "locality_stale"}) {
			t.Fatalf("v3 strict stale rejected = %+v", strict.RejectedCandidates)
		}
	})
}

func TestPlacementPrecedenceAndPinRefusalAcrossPolicies(t *testing.T) {
	at := placementTestClock()
	mkHost := func(name string) PlacementHost {
		return placementTestHost(at, PlacementHost{
			Name: name, Labels: []string{"batch"},
			CPUCapacityMillis: 4000, MemoryCapacityBytes: 4000, DiskCapacityBytes: 4000,
			MaxInFlight: 4, LinkBytesPerSec: 100 << 20,
			Gpus: []GpuInfo{{Index: 0}}, Health: "healthy",
		})
	}
	drained := mkHost("drained")
	drained.Drained = true
	disabled := mkHost("disabled")
	disabled.Disabled = true
	unhealthy := mkHost("unhealthy")
	unhealthy.Health = "unhealthy"
	noLabel := mkHost("no-label")
	noLabel.Labels = []string{"other"}
	missingLink := mkHost("missing-link")
	missingLink.LinkBytesPerSec = 0
	okHost := mkHost("ok")
	hosts := []PlacementHost{drained, disabled, unhealthy, noLabel, missingLink, okHost}

	v3StrictCfg := localityTestConfig(true)
	v3StrictCfg.Scheduling.Locality.PreferredZone = ""
	v3StrictCfg.Scheduling.Locality.HostZones = nil
	v3AdvisoryCfg := localityTestConfig(false)
	v3AdvisoryCfg.Scheduling.Locality.PreferredZone = ""
	v3AdvisoryCfg.Scheduling.Locality.HostZones = nil

	v2History := placementV2History(at, map[string][3]int{"ok": {5000, 5000, 5000}})
	baseReq := PlacementRequest{
		JobID: "job-precedence", Pipeline: "pipe",
		RequiredLabels: []string{"batch"},
	}

	checkRejected := func(t *testing.T, dec PlacementDecision, name, code, detail string) {
		t.Helper()
		for _, rj := range dec.RejectedCandidates {
			if rj.Name == name {
				if rj.FailedConstraint != code || rj.Detail != detail {
					t.Fatalf("rejected %q = failed %q detail %q, want %q / %q (%+v)",
						name, rj.FailedConstraint, rj.Detail, code, detail, rj)
				}
				return
			}
		}
		t.Fatalf("rejected candidate %q missing: %+v", name, dec.RejectedCandidates)
	}
	checkPinUnplaceable := func(t *testing.T, dec PlacementDecision, pin, code, detail string) {
		t.Helper()
		want := placementHostPinIneligibleReason(pin, code, detail)
		if dec.Mode != "unplaceable" || dec.Chosen != nil || dec.WaitingReason != want {
			t.Fatalf("pin %q decision = mode %q waiting %q chosen %+v, want %q",
				pin, dec.Mode, dec.WaitingReason, dec.Chosen, want)
		}
		if len(dec.Overrides) == 0 {
			t.Fatalf("pin %q has no override evidence", pin)
		}
		found := false
		for _, ov := range dec.Overrides {
			if ov.Type == "host" && ov.Value == pin {
				found = true
				if ov.Applied || ov.Reason != want || ov.Source != "job" {
					t.Fatalf("pin %q override = %+v, want rejected %q", pin, ov, want)
				}
			}
		}
		if !found {
			t.Fatalf("pin %q override missing: %+v", pin, dec.Overrides)
		}
		checkRejected(t, dec, pin, code, detail)
	}

	t.Run("v1 administers overrides before hard constraints and pins are strict", func(t *testing.T) {
		policy := PlacementPolicyForTTL(30 * time.Second)
		dec := EvaluatePlacement(hosts, baseReq, at, policy)
		checkRejected(t, dec, "drained", "admin_drained", "administrative drain")
		checkRejected(t, dec, "disabled", "admin_disabled", "administrative disable")
		checkRejected(t, dec, "unhealthy", "unhealthy", "worker reported health unhealthy")
		checkRejected(t, dec, "no-label", "label_mismatch", "missing required placement label(s): batch")
		if dec.Mode != "worker" || dec.Chosen == nil {
			t.Fatalf("v1 decision = %+v", dec)
		}

		pinOK := baseReq
		pinOK.HostPin = "missing-link"
		ok := EvaluatePlacement(hosts, pinOK, at, policy)
		if ok.Mode != "worker" || ok.Chosen == nil || ok.Chosen.Name != "missing-link" ||
			ok.Chosen.DecidedBy != placementDecidedByOverride {
			t.Fatalf("v1 pin to linkless host = %+v", ok.Chosen)
		}
		pinBad := baseReq
		pinBad.HostPin = "no-label"
		checkPinUnplaceable(t, EvaluatePlacement(hosts, pinBad, at, policy), "no-label", "label_mismatch", "missing required placement label(s): batch")
		pinDrained := baseReq
		pinDrained.HostPin = "drained"
		checkPinUnplaceable(t, EvaluatePlacement(hosts, pinDrained, at, policy), "drained", "admin_drained", "administrative drain")
	})

	t.Run("v2 strict prediction runs after hard constraints and before pin fallback", func(t *testing.T) {
		req := baseReq
		req.CapacityHistory = v2History
		strict := placementV2Policy(at, true)
		dec := EvaluatePlacement(hosts, req, at, strict)
		checkRejected(t, dec, "drained", "admin_drained", "administrative drain")
		checkRejected(t, dec, "unhealthy", "unhealthy", "worker reported health unhealthy")
		checkRejected(t, dec, "no-label", "label_mismatch", "missing required placement label(s): batch")
		checkRejected(t, dec, "missing-link", "prediction_unknown", "missing_history_metric")
		if dec.Mode != "worker" || dec.Chosen == nil || dec.Chosen.Name != "ok" {
			t.Fatalf("v2 strict decision = mode %q chosen %+v", dec.Mode, dec.Chosen)
		}

		pin := baseReq
		pin.HostPin = "missing-link"
		pin.CapacityHistory = v2History
		checkPinUnplaceable(t, EvaluatePlacement(hosts, pin, at, strict), "missing-link", "prediction_unknown", "missing_history_metric")
		pinDrained := baseReq
		pinDrained.CapacityHistory = v2History
		pinDrained.HostPin = "drained"
		checkPinUnplaceable(t, EvaluatePlacement(hosts, pinDrained, at, strict), "drained", "admin_drained", "administrative drain")

		advisoryReq := baseReq
		advisoryReq.CapacityHistory = v2History
		advisoryPin := advisoryReq
		advisoryPin.HostPin = "missing-link"
		advisory := EvaluatePlacement(hosts, advisoryPin, at, placementV2Policy(at, false))
		if advisory.Mode != "worker" || advisory.Chosen == nil || advisory.Chosen.Name != "missing-link" {
			t.Fatalf("v2 advisory pin decision = mode %q chosen %+v", advisory.Mode, advisory.Chosen)
		}
	})

	t.Run("v3 strict locality runs before pin fallback and admin still wins", func(t *testing.T) {
		policy := localityTestPolicy(v3StrictCfg)
		dec := EvaluatePlacement(hosts, baseReq, at, policy)
		checkRejected(t, dec, "drained", "admin_drained", "administrative drain")
		checkRejected(t, dec, "unhealthy", "unhealthy", "worker reported health unhealthy")
		checkRejected(t, dec, "no-label", "label_mismatch", "missing required placement label(s): batch")
		checkRejected(t, dec, "missing-link", "locality_unknown", "host link metric missing")
		if dec.Mode != "worker" || dec.Chosen == nil || dec.Chosen.Name != "ok" {
			t.Fatalf("v3 strict decision = mode %q chosen %+v", dec.Mode, dec.Chosen)
		}

		pin := baseReq
		pin.HostPin = "missing-link"
		checkPinUnplaceable(t, EvaluatePlacement(hosts, pin, at, policy), "missing-link", "locality_unknown", "host link metric missing")
		pinDrained := baseReq
		pinDrained.HostPin = "drained"
		checkPinUnplaceable(t, EvaluatePlacement(hosts, pinDrained, at, policy), "drained", "admin_drained", "administrative drain")
		pinOK := baseReq
		pinOK.HostPin = "ok"
		ok := EvaluatePlacement(hosts, pinOK, at, policy)
		if ok.Mode != "worker" || ok.Chosen == nil || ok.Chosen.Name != "ok" ||
			ok.Chosen.DecidedBy != placementDecidedByOverride {
			t.Fatalf("v3 strict pin to eligible host = %+v", ok.Chosen)
		}

		advisoryPin := baseReq
		advisoryPin.HostPin = "missing-link"
		advisory := EvaluatePlacement(hosts, advisoryPin, at, localityTestPolicy(v3AdvisoryCfg))
		if advisory.Mode != "worker" || advisory.Chosen == nil || advisory.Chosen.Name != "missing-link" {
			t.Fatalf("v3 advisory pin decision = mode %q chosen %+v", advisory.Mode, advisory.Chosen)
		}
	})
}

func TestPlacementExplainStoredVersionsAndMalformedFailClosed(t *testing.T) {
	at, hosts, req := placementLayoutFixture(t)
	policies := []struct {
		name   string
		policy PlacementPolicy
	}{
		{"v1", PlacementPolicyForTTL(30 * time.Second)},
		{"v2", placementV2Policy(at, false)},
		{"v3", localityTestPolicy(localityTestConfig(false))},
	}
	d := newExplainTestDaemon(t)
	var base PlacementDecision
	for _, p := range policies {
		dec := EvaluatePlacement(hosts, req, at, p.policy)
		if reason := validatePlacementExplainDecision(&dec); reason != "" {
			t.Fatalf("%s decision rejected: %s", p.name, reason)
		}
		if base.SchemaVersion == 0 {
			base = dec
		}
		jobID := "job-explain-" + p.name
		placementExplainSaveDecision(t, d, jobID, dec)
		got, err := d.explainPlacement(jobID)
		if err != nil {
			t.Fatalf("explain %s: %v", p.name, err)
		}
		before, _ := json.Marshal(dec)
		after, _ := json.Marshal(got.PlacementDecision)
		if string(before) != string(after) {
			t.Fatalf("explain %s changed stored decision", p.name)
		}
	}
	for _, valid := range []PlacementDecision{
		EvaluatePlacement(nil, PlacementRequest{JobID: "job-local", Pipeline: "pipe"}, at, PlacementPolicyForTTL(30*time.Second)),
		EvaluatePlacement([]PlacementHost{{Name: "worker-x", Labels: []string{"other"}}}, PlacementRequest{JobID: "job-none", Pipeline: "pipe", RequiredLabels: []string{"batch"}}, at, PlacementPolicyForTTL(30*time.Second)),
	} {
		if reason := validatePlacementExplainDecision(&valid); reason != "" {
			t.Fatalf("valid %s decision rejected: %s", valid.Mode, reason)
		}
	}
	if reason := validatePlacementExplainDecision(nil); reason != "decision is nil" {
		t.Fatalf("nil decision validation = %q", reason)
	}

	cases := []struct {
		name   string
		mutate func(*PlacementDecision)
		want   string
	}{
		{"zero schema version", func(d *PlacementDecision) { d.SchemaVersion = 0 }, "unsupported schemaVersion 0"},
		{"future schema version", func(d *PlacementDecision) { d.SchemaVersion = 2 }, "unsupported schemaVersion 2"},
		{"blank policy version", func(d *PlacementDecision) { d.ScoringPolicyVersion = "  " }, "missing scoringPolicyVersion"},
		{"unknown policy version", func(d *PlacementDecision) { d.ScoringPolicyVersion = "placement-policy-v9" }, `unknown scoringPolicyVersion "placement-policy-v9"`},
		{"unknown mode", func(d *PlacementDecision) { d.Mode = "mystery" }, `unknown mode "mystery"`},
		{"local default with chosen host", func(d *PlacementDecision) { d.Mode = "local_default" }, "local_default carries a chosen host"},
		{"worker mode without chosen host", func(d *PlacementDecision) { d.Chosen = nil }, "worker mode has no chosen host"},
		{"worker chosen host without name", func(d *PlacementDecision) {
			cp := *d.Chosen
			cp.Name = " "
			d.Chosen = &cp
		}, "worker chosen host has no name"},
		{"unplaceable with chosen host", func(d *PlacementDecision) { d.Mode = "unplaceable" }, "unplaceable carries a chosen host"},
	}
	for i, tc := range cases {
		bad := base
		tc.mutate(&bad)
		jobID := "job-malformed-" + string(rune('a'+i))
		placementExplainSaveDecision(t, d, jobID, bad)
		_, err := d.explainPlacement(jobID)
		var pe *placementExplainErr
		if !errors.As(err, &pe) || pe.status != http.StatusInternalServerError ||
			pe.code != client.PlacementExplainCodeUnknown || pe.jobID != jobID ||
			!strings.Contains(pe.message, "has an unknown placement decision: "+tc.want) {
			t.Fatalf("%s error = %+v, want 500 placement_unknown containing %q", tc.name, err, tc.want)
		}
	}

	// The HTTP handler preserves the structured unknown-decision error body
	// and is deterministic across repeated reads.
	mux := http.NewServeMux()
	d.registerExplainPlacementRoutes(mux)
	get := func() (int, placementExplainErrorBody, string) {
		req := httptest.NewRequest("GET", "/api/v1/explain/placement/job-malformed-b", nil)
		rr := httptest.NewRecorder()
		mux.ServeHTTP(rr, req)
		var body placementExplainErrorBody
		if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode error body %q: %v", rr.Body.String(), err)
		}
		return rr.Code, body, rr.Body.String()
	}
	code, body, raw1 := get()
	if code != http.StatusInternalServerError || body.Code != client.PlacementExplainCodeUnknown ||
		body.JobID != "job-malformed-b" ||
		!strings.Contains(body.Error, "has an unknown placement decision: unsupported schemaVersion 2") {
		t.Fatalf("HTTP malformed decision = status %d body %+v", code, body)
	}
	_, _, raw2 := get()
	if raw1 != raw2 {
		t.Fatalf("malformed explain response is nondeterministic:\n%s\n%s", raw1, raw2)
	}
}

func TestPlacementTieBreakDeterminismAcrossPolicyVersions(t *testing.T) {
	at := placementTestClock()
	mkHost := func(name string) PlacementHost {
		return placementTestHost(at, PlacementHost{
			Name: name, Labels: []string{"batch"},
			CPUCapacityMillis: 4000, MemoryCapacityBytes: 4000, DiskCapacityBytes: 4000,
			MaxInFlight: 4, LinkBytesPerSec: 100 << 20,
			Gpus: []GpuInfo{{Index: 0}}, Health: "healthy",
		})
	}
	hosts := []PlacementHost{mkHost("worker-b"), mkHost("worker-a")}
	req := PlacementRequest{JobID: "job-tie-policies", Pipeline: "pipe", RequiredLabels: []string{"batch"}}

	assertTie := func(t *testing.T, dec PlacementDecision, step, winner, runnerUp string) {
		t.Helper()
		if dec.Mode != "worker" || dec.Chosen == nil || dec.Chosen.Name != winner {
			t.Fatalf("chosen = %+v mode %q, want %q", dec.Chosen, dec.Mode, winner)
		}
		if !dec.TieBreak.Applied || dec.TieBreak.Step != step ||
			dec.TieBreak.Winner != winner || dec.TieBreak.RunnerUp != runnerUp ||
			dec.TieBreak.WinnerValues == nil || dec.TieBreak.RunnerValues == nil ||
			dec.TieBreak.WinnerValues.Host != winner || dec.TieBreak.RunnerValues.Host != runnerUp {
			t.Fatalf("tieBreak = %+v", dec.TieBreak)
		}
	}

	t.Run("v1 host-name tie", func(t *testing.T) {
		policy := PlacementPolicyForTTL(30 * time.Second)
		dec := EvaluatePlacement(hosts, req, at, policy)
		assertTie(t, dec, placementDecidedByHostName, "worker-a", "worker-b")
		revHosts, revReq := placementLayoutReverse(hosts, req)
		rev := EvaluatePlacement(revHosts, revReq, at, policy)
		a, _ := json.Marshal(dec)
		b, _ := json.Marshal(rev)
		if string(a) != string(b) {
			t.Fatalf("v1 tie decision depends on input order:\n%s\n%s", a, b)
		}
	})

	t.Run("v2 equal predictions tie on host name", func(t *testing.T) {
		policy := placementV2Policy(at, false)
		v2Req := req
		v2Req.CapacityHistory = placementV2History(at, map[string][3]int{
			"worker-a": {5000, 5000, 5000},
			"worker-b": {5000, 5000, 5000},
		})
		dec := EvaluatePlacement(hosts, v2Req, at, policy)
		assertTie(t, dec, placementDecidedByHostName, "worker-a", "worker-b")
		if dec.Chosen.Factors.PredictedHeadroom == nil ||
			dec.Chosen.Factors.PredictedHeadroom.Status != "known" {
			t.Fatalf("v2 tie prediction factor = %+v", dec.Chosen.Factors.PredictedHeadroom)
		}
		revHosts, revReq := placementLayoutReverse(hosts, v2Req)
		rev := EvaluatePlacement(revHosts, revReq, at, policy)
		a, _ := json.Marshal(dec)
		b, _ := json.Marshal(rev)
		if string(a) != string(b) {
			t.Fatalf("v2 tie decision depends on input order:\n%s\n%s", a, b)
		}
	})

	t.Run("v3 locality match breaks ties before host name", func(t *testing.T) {
		cfg := localityTestConfig(false)
		cfg.Scheduling.Locality.PreferredZone = "zone-a"
		cfg.Scheduling.Locality.HostZones = map[string]string{"worker-a": "zone-b", "worker-b": "zone-a"}
		policy := localityTestPolicy(cfg)
		dec := EvaluatePlacement(hosts, req, at, policy)
		assertTie(t, dec, placementDecidedByLocality, "worker-b", "worker-a")
		if !dec.TieBreak.WinnerValues.LocalityMatch || dec.TieBreak.RunnerValues.LocalityMatch {
			t.Fatalf("v3 tie locality values = %+v / %+v", dec.TieBreak.WinnerValues, dec.TieBreak.RunnerValues)
		}
		revHosts, revReq := placementLayoutReverse(hosts, req)
		rev := EvaluatePlacement(revHosts, revReq, at, policy)
		a, _ := json.Marshal(dec)
		b, _ := json.Marshal(rev)
		if string(a) != string(b) {
			t.Fatalf("v3 tie decision depends on input order:\n%s\n%s", a, b)
		}
	})
}
