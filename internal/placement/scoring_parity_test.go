package placement

// Parity tests for the extracted scoring policy, tie-break, explain
// projection, and refusal components. These pin exact weights, ordering,
// JSON fields and refusal text.

import (
	"encoding/json"
	"math/big"
	"reflect"
	"strings"
	"testing"
	"time"

	"sandman/client"
)

func placementParityWeightsSum(w Weights) int {
	return w.Load + w.Cache + w.Transfer + w.Queue + w.History + w.Health + w.Affinity + w.PredictedHeadroom
}

func TestPlacementPolicyExtractionParity(t *testing.T) {
	t.Run("versioned weights and defaults", func(t *testing.T) {
		v1 := PolicyForTTL(30 * time.Second)
		wantV1 := Weights{Load: 250, Cache: 250, Transfer: 150, Queue: 150, History: 100, Health: 50, Affinity: 50}
		if v1.Version != PolicyVersionV1 || v1.Weights != wantV1 || placementParityWeightsSum(v1.Weights) != 1000 {
			t.Fatalf("v1 policy = %+v weights=%+v", v1, v1.Weights)
		}
		if v1.MetricsTTL != 60*time.Second || v1.CacheTTL != 60*time.Second || v1.PredictionMode != client.CapacityPredictionAdvisory {
			t.Fatalf("v1 defaults = %+v", v1)
		}
		zeroTTL := PolicyForTTL(0)
		if zeroTTL.MetricsTTL != placementDefaultMetricsTTL || zeroTTL.CacheTTL != placementDefaultMetricsTTL || zeroTTL.Weights != wantV1 {
			t.Fatalf("zero TTL policy = %+v", zeroTTL)
		}

		cfgV2 := client.CapacityConfig{
			Forecast:   client.CapacityForecastConfig{Window: "2h", Horizon: "30m", MinSamples: 5},
			History:    client.CapacityHistoryConfig{SampleInterval: "30s"},
			Scheduling: client.CapacitySchedulingConfig{PolicyVersion: client.CapacitySchedulingV2, PredictionMode: client.CapacityPredictionStrict},
		}
		v2 := PolicyForCapacity(30*time.Second, cfgV2)
		wantV2 := Weights{Load: 200, Cache: 250, Transfer: 150, Queue: 150, History: 100, Health: 50, Affinity: 50, PredictedHeadroom: 50}
		if v2.Version != PolicyVersionV2 || v2.Weights != wantV2 || placementParityWeightsSum(v2.Weights) != 1000 {
			t.Fatalf("v2 policy = %+v weights=%+v", v2, v2.Weights)
		}
		if v2.PredictionMode != client.CapacityPredictionStrict || v2.ForecastWindow != 2*time.Hour ||
			v2.ForecastHorizon != 30*time.Minute || v2.ForecastMinSamples != 5 || v2.ForecastSampleInterval != 30*time.Second {
			t.Fatalf("v2 config projection = %+v", v2)
		}

		zones := map[string]string{"worker-a": "zone-1"}
		cfgV3 := client.CapacityConfig{
			Scheduling: client.CapacitySchedulingConfig{
				PolicyVersion: client.CapacitySchedulingV3,
				Locality: &client.CapacityLocalityConfig{
					Enabled: true, Mode: client.CapacityLocalityStrict,
					PreferredZone: "zone-1", HostZones: zones,
				},
			},
		}
		v3 := PolicyForCapacity(30*time.Second, cfgV3)
		if v3.Version != PolicyVersionV3 || v3.Weights != wantV1 || v3.PredictionMode != client.CapacityPredictionAdvisory {
			t.Fatalf("v3 policy = %+v weights=%+v", v3, v3.Weights)
		}
		if !v3.LocalityEnabled || v3.LocalityMode != client.CapacityLocalityStrict ||
			v3.LocalityPreferredZone != "zone-1" || !reflect.DeepEqual(v3.LocalityHostZones, map[string]string{"worker-a": "zone-1"}) {
			t.Fatalf("v3 locality = %+v", v3)
		}
		zones["worker-a"] = "mutated"
		if v3.LocalityHostZones["worker-a"] != "zone-1" {
			t.Fatalf("v3 locality map was not copied: %+v", v3.LocalityHostZones)
		}
	})

	t.Run("normalization preserves explicit weights and fills defaults", func(t *testing.T) {
		custom := Weights{Load: 111, Cache: 222, Transfer: 333, Queue: 444, History: 555, Health: 666, Affinity: 777, PredictedHeadroom: 888}
		zones := map[string]string{"host-a": "zone-a"}
		p := Policy{
			Version: PolicyVersionV3, Weights: custom,
			LocalityEnabled: true, LocalityHostZones: zones,
		}
		got := normalizePolicy(p)
		if got.Version != PolicyVersionV3 || got.Weights != custom {
			t.Fatalf("explicit weights changed: %+v", got.Weights)
		}
		if got.PredictionMode != client.CapacityPredictionAdvisory || got.LocalityMode != client.CapacityLocalityAdvisory ||
			got.MetricsTTL != placementDefaultMetricsTTL || got.CacheTTL != placementDefaultMetricsTTL ||
			got.DefaultDatumDurationMicros != placementDefaultDatumDurationMicros ||
			got.DefaultLinkBytesPerSec != placementDefaultLinkRateBytes ||
			got.DefaultSourceReadBytesPerSec != placementDefaultSourceReadBytes ||
			got.HistoryWindow != placementHistoryWindow || got.HistoryMaxSamples != placementHistoryMaxSamples ||
			got.HistoryMinSamples != placementHistoryMinSamples || got.ForecastWindow != placementDefaultForecastWindow ||
			got.ForecastHorizon != placementDefaultForecastHorizon || got.ForecastMinSamples != placementDefaultForecastMin ||
			got.ForecastSampleInterval != placementDefaultForecastInterval {
			t.Fatalf("normalized defaults = %+v", got)
		}
		if got.LocalityHostZones == nil || got.LocalityHostZones["host-a"] != "zone-a" {
			t.Fatalf("normalized locality zones = %+v", got.LocalityHostZones)
		}
		got.LocalityHostZones["host-a"] = "changed"
		if zones["host-a"] != "zone-a" {
			t.Fatalf("normalize leaked map mutation: %+v", zones)
		}

		v2 := normalizePolicy(Policy{Version: PolicyVersionV2})
		wantV2 := Weights{Load: 200, Cache: 250, Transfer: 150, Queue: 150, History: 100, Health: 50, Affinity: 50, PredictedHeadroom: 50}
		if v2.Weights != wantV2 {
			t.Fatalf("v2 zero-weight defaults = %+v", v2.Weights)
		}
		empty := normalizePolicy(Policy{})
		if empty.Version != PolicyVersionV1 || empty.HeartbeatTTL != DefaultHeartbeatTTL ||
			empty.Weights != PolicyForTTL(DefaultHeartbeatTTL).Weights {
			t.Fatalf("empty policy defaults = %+v", empty)
		}
	})
}

func placementParityEval(name string) *placementEval {
	return &placementEval{
		analysis:          placementHostAnalysis{host: Host{Name: name}},
		totalScore:        500,
		cachePoints:       100,
		cachedBytes:       1000,
		transfer:          placementFraction{num: 1, den: 1},
		load:              placementFraction{num: 1, den: 2},
		queueMicros:       1000,
		durationMicros:    1_000_000,
		healthRank:        2,
		affinity:          placementFraction{num: 1, den: 1},
		affinitySatisfied: 3,
		affinityTotal:     4,
		freeGPUs:          1,
	}
}

func TestPlacementTieBreakOrderParity(t *testing.T) {
	cases := []struct {
		name   string
		req    Request
		mutate func(a, b *placementEval)
		step   string
	}{
		{"total score", Request{}, func(a, b *placementEval) { a.totalScore = 501 }, placementDecidedByScore},
		{"cache points", Request{}, func(a, b *placementEval) { a.cachePoints = 101 }, placementDecidedByCache},
		{"cached bytes", Request{}, func(a, b *placementEval) { a.cachedBytes = 1001 }, placementDecidedByCache},
		{"effective transfer", Request{}, func(a, b *placementEval) {
			a.transfer = placementFraction{num: 1, den: 2}
		}, placementDecidedByTransfer},
		{"modeled locality transfer beats raw fraction", Request{}, func(a, b *placementEval) {
			a.transfer = placementFraction{num: 9, den: 1}
			a.localityTime = big.NewRat(1, 4)
		}, placementDecidedByTransfer},
		{"load ratio", Request{}, func(a, b *placementEval) {
			a.load = placementFraction{num: 1, den: 3}
		}, placementDecidedByLoad},
		{"queue delay", Request{}, func(a, b *placementEval) { a.queueMicros = 999 }, placementDecidedByQueue},
		{"history duration", Request{}, func(a, b *placementEval) { a.durationMicros = 999_999 }, placementDecidedByHistory},
		{"health rank", Request{}, func(a, b *placementEval) { a.healthRank = 3 }, placementDecidedByHealth},
		{"affinity ratio", Request{}, func(a, b *placementEval) {
			a.affinity = placementFraction{num: 3, den: 2}
		}, placementDecidedByAffinity},
		{"free GPUs only for GPU requests", Request{GPURequest: 1}, func(a, b *placementEval) { a.freeGPUs = 2 }, placementDecidedByFreeGPUs},
		{"prediction present beats absent", Request{}, func(a, b *placementEval) {
			a.prediction = big.NewRat(1, 2)
		}, placementDecidedByPrediction},
		{"lower prediction wins", Request{}, func(a, b *placementEval) {
			a.prediction = big.NewRat(1, 3)
			b.prediction = big.NewRat(1, 2)
		}, placementDecidedByPrediction},
		{"locality match", Request{}, func(a, b *placementEval) { a.localityMatch = true }, placementDecidedByLocality},
		{"host name", Request{}, func(a, b *placementEval) {}, placementDecidedByHostName},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a := placementParityEval("worker-a")
			b := placementParityEval("worker-b")
			tc.mutate(a, b)
			if better, step := placementCompareOrder(a, b, tc.req); !better || step != tc.step {
				t.Fatalf("compare(a,b) = better %v step %q, want true %q", better, step, tc.step)
			}
			if better, step := placementCompareOrder(b, a, tc.req); better || step != tc.step {
				t.Fatalf("compare(b,a) = better %v step %q, want false %q", better, step, tc.step)
			}
		})
	}

	t.Run("free GPU difference ignored without GPU request", func(t *testing.T) {
		a := placementParityEval("worker-a")
		b := placementParityEval("worker-b")
		a.freeGPUs = 5
		if better, step := placementCompareOrder(a, b, Request{}); !better || step != placementDecidedByHostName {
			t.Fatalf("compare without GPU request = better %v step %q", better, step)
		}
	})

	t.Run("identical candidates tie on host name without preferring either", func(t *testing.T) {
		a := placementParityEval("worker-a")
		b := placementParityEval("worker-a")
		if better, step := placementCompareOrder(a, b, Request{}); better || step != placementDecidedByHostName {
			t.Fatalf("identical compare = better %v step %q", better, step)
		}
	})

	t.Run("tie-break value projection", func(t *testing.T) {
		e := placementParityEval("worker-z")
		e.localityTime = big.NewRat(1, 3)
		e.localityMatch = true
		e.localityZone = "zone-1"
		e.predictedBP = 4200
		e.predictionStatus = "known"
		want := &TieBreakValues{
			CachePoints: 100, CachedBytes: 1000, TransferSeconds: "1/3",
			LoadRatio: "1/2", QueueDelayMicros: 1000, HistoryMicros: 1_000_000,
			HealthRank: 2, AffinitySatisfied: 3, AffinityTotal: 4, FreeGPUs: 1,
			PredictedUtilizationBasisPoints: 4200, PredictionStatus: "known",
			LocalityMatch: true, LocalityZone: "zone-1", Host: "worker-z",
		}
		if got := placementTieBreakValues(e); !reflect.DeepEqual(got, want) {
			t.Fatalf("tie-break values = %+v, want %+v", got, want)
		}
	})
}

func TestPlacementExplainProjectionParity(t *testing.T) {
	a := placementHostAnalysis{
		host: Host{
			Name: "host-a", CPUCapacityMillis: 4000, ReservedCPUMillis: 1000,
			MemoryCapacityBytes: 8000, ReservedMemoryBytes: 2000,
			DiskCapacityBytes: 16000, ReservedDiskBytes: 4000,
		},
		healthState: "healthy", metricsFresh: true, freeGPUs: 2,
	}
	n := placementNormalizedRequest{
		req: Request{
			GPURequest: 2, CPURequestMillis: 100, MemoryRequestBytes: 200, DiskRequestBytes: 300,
			RequiredAffinity: []AffinityTerm{{Kind: "prefer_host", Target: "host-a"}},
		},
		requiredLabels: []string{"batch", "gpu"},
		hardTerms:      []AffinityTerm{{Kind: "prefer_host", Target: "host-a"}},
	}
	constraints := placementCandidateConstraints(&a, &n)
	wantConstraints := []ConstraintResult{
		{Name: "heartbeat", Status: "pass"},
		{Name: "health", Status: "pass", Observed: "healthy"},
		{Name: "label:batch", Status: "pass"},
		{Name: "label:gpu", Status: "pass"},
		{Name: "gpu", Status: "pass", Observed: "2", Requested: "2"},
		{Name: "cpu", Status: "pass", Observed: "3000", Requested: "100"},
		{Name: "memory", Status: "pass", Observed: "6000", Requested: "200"},
		{Name: "disk", Status: "pass", Observed: "12000", Requested: "300"},
		{Name: "required_affinity", Status: "pass", Requested: "prefer_host:host-a"},
	}
	if !reflect.DeepEqual(constraints, wantConstraints) {
		t.Fatalf("known constraints = %+v, want %+v", constraints, wantConstraints)
	}

	unknown := a
	unknown.healthState = "unknown"
	unknown.metricsFresh = false
	gotUnknown := placementCandidateConstraints(&unknown, &n)
	if gotUnknown[1] != (ConstraintResult{Name: "health", Status: "unknown", Observed: "unknown", Requested: "healthy or degraded"}) {
		t.Fatalf("unknown health constraint = %+v", gotUnknown[1])
	}
	if gotUnknown[5] != (ConstraintResult{Name: "cpu", Status: "unknown", Observed: "unknown", Requested: "100"}) {
		t.Fatalf("unknown cpu constraint = %+v", gotUnknown[5])
	}

	e := &placementEval{
		analysis: a,
		factors: Factors{
			Load:              LoadFactor{UnknownMetrics: []string{"slots", "cpu", "cpu"}},
			PredictedHeadroom: &client.PlacementPredictionFactor{UnknownMetrics: []string{"gpu", "cpu"}},
		},
		freshness:   Freshness{CapacityStatus: "fresh"},
		constraints: constraints,
		totalScore:  713,
		rank:        1,
		decidedBy:   placementDecidedByScore,
		selected:    true,
	}
	cand := placementCandidateFromEval(e)
	if !cand.Eligible || !cand.Selected || cand.TotalScore == nil || *cand.TotalScore != 713 ||
		cand.ConstraintStatus != "unknown" ||
		!reflect.DeepEqual(cand.UnknownMetrics, []string{"cpu", "gpu", "slots"}) {
		t.Fatalf("unknown candidate projection = %+v", cand)
	}
	if cand.Factors == nil || !reflect.DeepEqual(*cand.Factors, e.factors) || !reflect.DeepEqual(cand.Constraints, constraints) || cand.MetricsFreshness != e.freshness {
		t.Fatalf("candidate explain evidence not preserved: %+v", cand)
	}
	raw, err := json.Marshal(cand)
	if err != nil {
		t.Fatalf("marshal candidate: %v", err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal candidate: %v", err)
	}
	for _, key := range []string{
		"name", "eligible", "selected", "totalScore", "rank", "decidedBy",
		"constraintStatus", "unknownMetrics", "factors", "constraints", "metricsFreshness",
	} {
		if _, ok := decoded[key]; !ok {
			t.Fatalf("candidate JSON missing %q: %s", key, raw)
		}
	}
	if decoded["totalScore"].(float64) != 713 || decoded["constraintStatus"] != "unknown" {
		t.Fatalf("candidate JSON values = %v", decoded)
	}

	known := &placementEval{
		analysis:    a,
		factors:     Factors{Load: LoadFactor{UnknownMetrics: nil}},
		constraints: constraints,
		totalScore:  900,
	}
	knownCand := placementCandidateFromEval(known)
	if knownCand.ConstraintStatus != "pass" || len(knownCand.UnknownMetrics) != 0 {
		t.Fatalf("known candidate projection = %+v", knownCand)
	}
	knownRaw, _ := json.Marshal(knownCand)
	if strings.Contains(string(knownRaw), "unknownMetrics") {
		t.Fatalf("known candidate JSON should omit unknownMetrics: %s", knownRaw)
	}
}

func TestPlacementRefusalExtractionParity(t *testing.T) {
	t.Run("waiting reasons", func(t *testing.T) {
		cases := []struct {
			req    Request
			labels []string
			want   string
		}{
			{Request{}, nil, "no eligible execution host"},
			{Request{GPURequest: 2}, nil, "no execution host with 2 free GPUs"},
			{Request{GPURequest: -1}, []string{"gpu"}, `no execution host bearing placement label "gpu"`},
			{Request{GPURequest: 1}, []string{"batch", "gpu"}, `no execution host bearing placement label "batch" with 1 free GPUs`},
		}
		for _, tc := range cases {
			if got := placementWaitingReason(tc.req, tc.labels); got != tc.want {
				t.Fatalf("placementWaitingReason(%+v, %v) = %q, want %q", tc.req, tc.labels, got, tc.want)
			}
		}
	})

	t.Run("strict and pin refusal helpers", func(t *testing.T) {
		if got := placementPredictionStrictRefusalReason("prediction_stale", "stale_history"); got != "no eligible execution host with known capacity prediction (prediction_stale: stale_history)" {
			t.Fatalf("prediction refusal = %q", got)
		}
		if got := placementLocalityStrictRefusalReason("locality_unknown", "host link metric missing"); got != "no eligible execution host with known locality/cost inputs (locality_unknown: host link metric missing)" {
			t.Fatalf("locality refusal = %q", got)
		}
		if got := placementHostPinNotRegisteredReason("ghost"); got != `explicit host override "ghost" rejected: not_registered` {
			t.Fatalf("pin not-registered refusal = %q", got)
		}
		if got := placementHostPinIneligibleReason("worker-a", "stale_heartbeat", "heartbeat missing"); got != `explicit host override "worker-a" rejected: stale_heartbeat (heartbeat missing)` {
			t.Fatalf("pin ineligible refusal = %q", got)
		}
		if got := placementHostPinIneligibleReason("worker-a", "ineligible", ""); got != `explicit host override "worker-a" rejected: ineligible` {
			t.Fatalf("pin ineligible no-detail refusal = %q", got)
		}
	})

	at := placementTestClock()
	policy := PolicyForTTL(30 * time.Second)

	t.Run("unregistered pin refusal", func(t *testing.T) {
		host := placementTestHost(at, Host{Name: "worker-a", Labels: []string{"zone"}, Health: "healthy"})
		req := Request{
			JobID: "job-pin-ghost", Pipeline: "pipe",
			RequiredLabels: []string{"zone"}, HostPin: "ghost",
		}
		dec := Evaluate([]Host{host}, req, at, policy)
		wantReason := `explicit host override "ghost" rejected: not_registered`
		if dec.Mode != "unplaceable" || dec.Chosen != nil || dec.WaitingReason != wantReason {
			t.Fatalf("unregistered pin decision = mode %q waiting %q chosen %+v", dec.Mode, dec.WaitingReason, dec.Chosen)
		}
		if len(dec.Overrides) != 1 || dec.Overrides[0].Applied || dec.Overrides[0].Reason != wantReason ||
			dec.Overrides[0].Source != "job" || dec.Overrides[0].Type != "host" || dec.Overrides[0].Value != "ghost" {
			t.Fatalf("unregistered pin overrides = %+v", dec.Overrides)
		}
		if len(dec.Candidates) != 1 || dec.Candidates[0].OverriddenBy != "explicit_host_override:host=ghost" {
			t.Fatalf("unregistered pin candidates = %+v", dec.Candidates)
		}
		raw, _ := json.Marshal(dec)
		if !strings.Contains(string(raw), `"waitingReason":"explicit host override \"ghost\" rejected: not_registered"`) {
			t.Fatalf("unregistered pin JSON missing waiting reason: %s", raw)
		}
	})

	t.Run("ineligible pin refusal", func(t *testing.T) {
		bad := Host{Name: "worker-bad", Labels: []string{"zone"}}
		good := placementTestHost(at, Host{Name: "worker-good", Labels: []string{"zone"}, Health: "healthy"})
		req := Request{
			JobID: "job-pin-bad", Pipeline: "pipe",
			RequiredLabels: []string{"zone"}, HostPin: "worker-bad",
		}
		dec := Evaluate([]Host{good, bad}, req, at, policy)
		wantReason := `explicit host override "worker-bad" rejected: stale_heartbeat (heartbeat missing)`
		if dec.Mode != "unplaceable" || dec.Chosen != nil || dec.WaitingReason != wantReason {
			t.Fatalf("ineligible pin decision = mode %q waiting %q chosen %+v", dec.Mode, dec.WaitingReason, dec.Chosen)
		}
		if len(dec.RejectedCandidates) != 1 || dec.RejectedCandidates[0].Name != "worker-bad" ||
			dec.RejectedCandidates[0].FailedConstraint != "stale_heartbeat" ||
			dec.RejectedCandidates[0].Detail != "heartbeat missing" {
			t.Fatalf("ineligible pin rejected = %+v", dec.RejectedCandidates)
		}
		if len(dec.Overrides) != 1 || dec.Overrides[0].Applied || dec.Overrides[0].Reason != wantReason {
			t.Fatalf("ineligible pin overrides = %+v", dec.Overrides)
		}
	})

	t.Run("strict prediction refusal", func(t *testing.T) {
		hosts := []Host{placementV2Host(at, "host-a"), placementV2Host(at, "host-b")}
		req := placementV2Request(at)
		dec := Evaluate(hosts, req, at, placementV2Policy(at, true))
		wantReason := placementPredictionStrictRefusalReason("prediction_unknown", "no_history_samples")
		if dec.Mode != "unplaceable" || dec.Chosen != nil || dec.WaitingReason != wantReason {
			t.Fatalf("strict prediction decision = mode %q waiting %q chosen %+v", dec.Mode, dec.WaitingReason, dec.Chosen)
		}
		if len(dec.RejectedCandidates) != 2 {
			t.Fatalf("strict prediction rejected = %+v", dec.RejectedCandidates)
		}
		for _, rj := range dec.RejectedCandidates {
			if rj.FailedConstraint != "prediction_unknown" || !reflect.DeepEqual(rj.Reasons, []string{"prediction_unknown"}) {
				t.Fatalf("strict prediction rejected candidate = %+v", rj)
			}
		}
	})

	t.Run("strict locality refusal", func(t *testing.T) {
		cfg := localityTestConfig(true)
		cfg.Scheduling.Locality.PreferredZone = ""
		cfg.Scheduling.Locality.HostZones = nil
		host := placementTestHost(at, Host{Name: "missing-link", Labels: []string{"batch"}, Health: "healthy"})
		req := Request{
			JobID: "job-locality-refusal", Pipeline: "pipe", RequiredLabels: []string{"batch"},
			InputFiles: []InputFile{{Digest: placementTestDigest("locality-refusal-parity"), SizeBytes: placementTestMiB}},
		}
		dec := Evaluate([]Host{host}, req, at, localityTestPolicy(cfg))
		wantReason := placementLocalityStrictRefusalReason("locality_unknown", "host link metric missing")
		if dec.Mode != "unplaceable" || dec.Chosen != nil || dec.WaitingReason != wantReason {
			t.Fatalf("strict locality decision = mode %q waiting %q chosen %+v", dec.Mode, dec.WaitingReason, dec.Chosen)
		}
		if len(dec.RejectedCandidates) != 1 || dec.RejectedCandidates[0].FailedConstraint != "locality_unknown" ||
			dec.RejectedCandidates[0].Detail != "host link metric missing" {
			t.Fatalf("strict locality rejected = %+v", dec.RejectedCandidates)
		}
	})

	t.Run("admin disable and drain refusal evidence", func(t *testing.T) {
		disabled := placementTestHost(at, Host{Name: "worker-a", Labels: []string{"zone"}, Health: "healthy", Disabled: true})
		drained := placementTestHost(at, Host{Name: "worker-b", Labels: []string{"zone"}, Health: "healthy", Drained: true})
		dec := Evaluate([]Host{drained, disabled}, Request{RequiredLabels: []string{"zone"}}, at, policy)
		if dec.Mode != "unplaceable" || dec.WaitingReason != `no execution host bearing placement label "zone"` {
			t.Fatalf("admin refusal decision = mode %q waiting %q", dec.Mode, dec.WaitingReason)
		}
		if len(dec.RejectedCandidates) != 2 ||
			dec.RejectedCandidates[0].Name != "worker-a" || dec.RejectedCandidates[0].FailedConstraint != "admin_disabled" ||
			dec.RejectedCandidates[1].Name != "worker-b" || dec.RejectedCandidates[1].FailedConstraint != "admin_drained" {
			t.Fatalf("admin rejected = %+v", dec.RejectedCandidates)
		}
		if len(dec.Overrides) != 2 ||
			dec.Overrides[0].Type != "disable" || dec.Overrides[0].Value != "worker-a" || !dec.Overrides[0].Applied ||
			dec.Overrides[1].Type != "drain" || dec.Overrides[1].Value != "worker-b" || !dec.Overrides[1].Applied {
			t.Fatalf("admin overrides = %+v", dec.Overrides)
		}
	})
}

func TestPlacementDecisionWireParity(t *testing.T) {
	at, hosts, req := placementExample1(t)
	dec := Evaluate(hosts, req, at, PolicyForTTL(30*time.Second))
	raw, err := json.Marshal(dec)
	if err != nil {
		t.Fatalf("marshal decision: %v", err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("unmarshal decision: %v", err)
	}
	for _, key := range []string{
		"schemaVersion", "scoringPolicyVersion", "evaluatedAt", "mode", "constraints",
		"overrides", "weights", "chosen", "candidates", "rejectedCandidates", "tieBreak",
		"metricsFreshness",
	} {
		if _, ok := doc[key]; !ok {
			t.Fatalf("decision JSON missing %q: %s", key, raw)
		}
	}
	weights := doc["weights"].(map[string]any)
	for key, want := range map[string]float64{
		"load": 250, "cache": 250, "transfer": 150, "queue": 150,
		"history": 100, "health": 50, "affinity": 50,
	} {
		if weights[key] != want {
			t.Fatalf("decision JSON weight %q = %v, want %v", key, weights[key], want)
		}
	}
	if _, ok := weights["predictedHeadroom"]; ok {
		t.Fatalf("v1 decision JSON carries predictedHeadroom: %s", raw)
	}
	if strings.Contains(string(raw), `"locality"`) {
		t.Fatalf("v1 decision JSON carries locality: %s", raw)
	}
	chosen := doc["chosen"].(map[string]any)
	if chosen["decidedBy"] != placementDecidedByScore || chosen["rank"].(float64) != 1 || chosen["totalScore"].(float64) != 850 {
		t.Fatalf("chosen JSON = %v", chosen)
	}
	if _, ok := doc["tieBreak"].(map[string]any); !ok {
		t.Fatalf("decision JSON missing tieBreak object: %s", raw)
	}
}
