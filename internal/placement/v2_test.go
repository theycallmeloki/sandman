package placement

import (
	"encoding/json"
	"sort"
	"strings"
	"testing"
	"time"

	"sandman/client"
)

func placementV2Policy(at time.Time, strict bool) Policy {
	cfg := client.CapacityConfig{
		SchemaVersion: 1,
		History: client.CapacityHistoryConfig{
			Enabled: true, SampleInterval: "1m", MaxAge: "168h",
			MaxBytes: 64 << 20, SegmentBytes: 1 << 20, MaxScopes: 256, MaxHosts: 256,
		},
		Forecast: client.CapacityForecastConfig{Window: "1h", Horizon: "1h", MinSamples: 3},
		Scheduling: client.CapacitySchedulingConfig{
			PolicyVersion: client.CapacitySchedulingV2, PredictionMode: client.CapacityPredictionAdvisory,
		},
	}
	if strict {
		cfg.Scheduling.PredictionMode = client.CapacityPredictionStrict
	}
	_ = at
	return PolicyForCapacity(30*time.Second, cfg)
}

func placementV2Host(at time.Time, name string) Host {
	return placementTestHost(at, Host{
		Name: name, Labels: []string{"batch"},
		CPUCapacityMillis: 4000, MemoryCapacityBytes: 4000, DiskCapacityBytes: 4000,
		MaxInFlight: 4, InFlight: 0,
		ReservedCPUMillis: 1400, ReservedMemoryBytes: 1400, ReservedDiskBytes: 1400,
		LinkBytesPerSec: 100 << 20,
		Health:          "healthy", HealthReportedAt: at.Add(-2 * time.Second),
		MetricsReportedAt: at.Add(-5 * time.Second),
	})
}

func placementV2Request(at time.Time) Request {
	history := []DurationSample{}
	for _, h := range []string{"host-a", "host-b"} {
		for i := 0; i < 3; i++ {
			history = append(history, DurationSample{
				Host: h, DurationMicros: 3600 * 1_000_000, At: at.Add(-time.Duration(i+1) * time.Minute),
			})
		}
	}
	return Request{
		JobID: "job-v2", Pipeline: "pipe", RequiredLabels: []string{"batch"},
		CPURequestMillis: 1000, MemoryRequestBytes: 1000, DiskRequestBytes: 1000,
		History: history,
	}
}

func placementV2History(at time.Time, cpuByHost map[string][3]int) []HistorySample {
	var out []HistorySample
	for i := 0; i < 3; i++ {
		s := HistorySample{At: at.Add(-time.Duration(2-i) * time.Minute), Hosts: []HostSample{}}
		names := []string{}
		for name := range cpuByHost {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			vals := cpuByHost[name]
			s.Hosts = append(s.Hosts, HostSample{
				Name: name, CPUKnown: true, CPURatioBP: vals[i],
				MemoryKnown: true, MemoryRatioBP: 6000,
				DiskKnown: true, DiskRatioBP: 6000,
				SlotsKnown: true, SlotsRatioBP: 2500,
			})
		}
		out = append(out, s)
	}
	return out
}

func placementV2Candidate(dec Decision, name string) *Candidate {
	for i := range dec.Candidates {
		if dec.Candidates[i].Name == name {
			return &dec.Candidates[i]
		}
	}
	return nil
}

func TestPlacementPolicyV2PredictiveHeadroomAndLabels(t *testing.T) {
	at := placementTestClock()
	hosts := []Host{placementV2Host(at, "host-a"), placementV2Host(at, "host-b")}
	req := placementV2Request(at)
	// Same current utilization (0.6 after request); host-a rises to
	// saturation over the horizon, host-b stays flat at 0.6.
	req.CapacityHistory = placementV2History(at, map[string][3]int{
		"host-a": {2000, 4000, 6000},
		"host-b": {6000, 6000, 6000},
	})
	dec := Evaluate(hosts, req, at, placementV2Policy(at, false))
	if dec.ScoringPolicyVersion != PolicyVersionV2 || dec.SchemaVersion != 1 {
		t.Fatalf("decision identity = %+v", dec)
	}
	if dec.Weights.Load != 200 || dec.Weights.PredictedHeadroom != 50 ||
		dec.Weights.Load+dec.Weights.Cache+dec.Weights.Transfer+dec.Weights.Queue+dec.Weights.History+dec.Weights.Health+dec.Weights.Affinity+dec.Weights.PredictedHeadroom != 1000 {
		t.Fatalf("v2 weights = %+v", dec.Weights)
	}
	if dec.Mode != "worker" || dec.Chosen == nil || dec.Chosen.Name != "host-b" {
		t.Fatalf("chosen = %+v mode=%s", dec.Chosen, dec.Mode)
	}
	a := placementV2Candidate(dec, "host-a")
	b := placementV2Candidate(dec, "host-b")
	if a == nil || b == nil || a.Factors == nil || b.Factors == nil ||
		a.Factors.PredictedHeadroom == nil || b.Factors.PredictedHeadroom == nil {
		t.Fatalf("candidates missing prediction factor: a=%+v b=%+v", a, b)
	}
	pa, pb := a.Factors.PredictedHeadroom, b.Factors.PredictedHeadroom
	if pb.Status != "known" || pb.EstimateSource != "estimated_linear_trend_v1" ||
		pb.CurrentSource != client.CapacityMeasurementMeasured || pb.PredictionMode != client.CapacityPredictionAdvisory ||
		pb.SamplesUsed != 3 || pb.WindowSeconds != 3600 || pb.HorizonSeconds != 3600 ||
		pb.EffectiveHorizonSeconds != 3600 || pb.PredictedUtilizationBasisPoints != 6000 || pb.Points != 20 || pb.Weight != 50 {
		t.Fatalf("host-b prediction = %+v", pb)
	}
	if pa.Status != "known" || pa.PredictedUtilizationBasisPoints != 10000 || pa.Points != 0 ||
		len(pa.UnknownMetrics) != 0 {
		t.Fatalf("host-a prediction = %+v", pa)
	}
	cpuA := pa.Dimensions["cpu"]
	if !cpuA.Known || cpuA.Estimate != client.CapacityEstimateEstimated ||
		cpuA.CurrentUtilizationBasisPoints != 6000 || cpuA.PredictedUtilizationBasisPoints != 10000 ||
		cpuA.SlopeExact == "" || cpuA.SlopePerUnitSeconds == "" || !strings.HasPrefix(cpuA.SlopeExact, "1/") {
		t.Fatalf("host-a cpu prediction dimension = %+v", cpuA)
	}
	if b.TotalScore == nil || a.TotalScore == nil || *b.TotalScore <= *a.TotalScore {
		t.Fatalf("scores = a %v b %v, predicted headroom must favor host-b", a.TotalScore, b.TotalScore)
	}
	// JSON carries measured/estimated labels and predicted factor evidence.
	raw, _ := json.Marshal(dec)
	text := string(raw)
	for _, want := range []string{
		`"scoringPolicyVersion":"placement-policy-v2"`,
		`"predictedHeadroom"`, `"estimateSource":"estimated_linear_trend_v1"`,
		`"currentSource":"measured"`, `"predictedUtilizationBasisPoints"`,
		`"predictedHeadroom":50`,
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("v2 decision JSON missing %s: %s", want, text)
		}
	}
}

func TestPlacementPolicyV2NegativeSlopeNeverSubtractsLoad(t *testing.T) {
	at := placementTestClock()
	hosts := []Host{placementV2Host(at, "host-a")}
	req := placementV2Request(at)
	req.CapacityHistory = placementV2History(at, map[string][3]int{"host-a": {9000, 6000, 3000}})
	dec := Evaluate(hosts, req, at, placementV2Policy(at, false))
	if dec.Chosen == nil || dec.Chosen.Name != "host-a" {
		t.Fatalf("chosen = %+v", dec.Chosen)
	}
	pf := dec.Chosen.Factors.PredictedHeadroom
	if pf == nil || pf.Status != "known" || pf.PredictedUtilizationBasisPoints != 6000 || pf.Points != 20 {
		t.Fatalf("negative-slope prediction = %+v", pf)
	}
	dim := pf.Dimensions["cpu"]
	if !dim.Known || !dim.NegativeSlopeNotApplied || dim.PredictedUtilizationBasisPoints != 6000 ||
		!strings.HasPrefix(dim.SlopeExact, "-") {
		t.Fatalf("negative-slope dimension = %+v", dim)
	}
}

func TestPlacementPolicyV2UnknownStaleStrictAndDeterminism(t *testing.T) {
	at := placementTestClock()
	hosts := []Host{placementV2Host(at, "host-a"), placementV2Host(at, "host-b")}
	req := placementV2Request(at)

	// Advisory: unknown history gets zero points and remains eligible.
	dec := Evaluate(hosts, req, at, placementV2Policy(at, false))
	if dec.Mode != "worker" || dec.Chosen == nil || dec.Chosen.Name != "host-a" {
		t.Fatalf("advisory unknown chosen = %+v", dec.Chosen)
	}
	pf := dec.Chosen.Factors.PredictedHeadroom
	if pf == nil || pf.Status != "unknown" || pf.Points != 0 || pf.Reason != "no_history_samples" ||
		len(pf.UnknownMetrics) != 4 || dec.Chosen.ConstraintStatus != "unknown" {
		t.Fatalf("advisory unknown prediction = %+v candidate=%+v", pf, dec.Chosen)
	}

	// Strict: unknown prediction is a deterministic rejection with no fallback.
	strict := Evaluate(hosts, req, at, placementV2Policy(at, true))
	if strict.Mode != "unplaceable" || strict.Chosen != nil {
		t.Fatalf("strict unknown decision = mode %s chosen %+v", strict.Mode, strict.Chosen)
	}
	if !strings.Contains(strict.WaitingReason, "prediction_unknown") {
		t.Fatalf("strict waiting reason = %q", strict.WaitingReason)
	}
	if len(strict.RejectedCandidates) != 2 {
		t.Fatalf("strict rejected = %+v", strict.RejectedCandidates)
	}
	for _, rj := range strict.RejectedCandidates {
		if rj.FailedConstraint != "prediction_unknown" {
			t.Fatalf("strict rejected candidate = %+v", rj)
		}
	}

	// Stale history has a distinct strict reason.
	staleHist := placementV2History(at.Add(-10*time.Minute), map[string][3]int{
		"host-a": {6000, 6000, 6000}, "host-b": {6000, 6000, 6000},
	})
	staleReq := req
	staleReq.CapacityHistory = staleHist
	stale := Evaluate(hosts, staleReq, at, placementV2Policy(at, true))
	if stale.Mode != "unplaceable" || !strings.Contains(stale.WaitingReason, "prediction_stale") {
		t.Fatalf("strict stale = mode %s reason %q rejected=%+v", stale.Mode, stale.WaitingReason, stale.RejectedCandidates)
	}
	for _, rj := range stale.RejectedCandidates {
		if rj.FailedConstraint != "prediction_stale" {
			t.Fatalf("stale rejected candidate = %+v", rj)
		}
	}

	// Insufficient history is explicitly unknown in advisory mode.
	insufficient := req
	insufficient.CapacityHistory = placementV2History(at, map[string][3]int{"host-a": {6000, 6000, 6000}, "host-b": {6000, 6000, 6000}})[:1]
	decIns := Evaluate(hosts, insufficient, at, placementV2Policy(at, false))
	if decIns.Chosen == nil || decIns.Chosen.Factors.PredictedHeadroom == nil ||
		decIns.Chosen.Factors.PredictedHeadroom.Status != "unknown" ||
		decIns.Chosen.Factors.PredictedHeadroom.Reason != "insufficient_history" ||
		decIns.Chosen.Factors.PredictedHeadroom.Points != 0 {
		t.Fatalf("insufficient prediction = %+v", decIns.Chosen)
	}

	// Hard constraints dominate strict prediction: a drained GPU-bearing host
	// is rejected by admin_drained and a non-GPU host by GPU fit, not by
	// falling back to a different prediction state.
	gpuHost := placementV2Host(at, "host-gpu")
	gpuHost.Gpus = []GpuInfo{{Index: 0}}
	gpuHost.Drained = true
	noGPU := placementV2Host(at, "host-nogpu")
	gpuReq := Request{JobID: "job-gpu", Pipeline: "pipe", RequiredLabels: []string{"batch"}, GPURequest: 1}
	hard := Evaluate([]Host{gpuHost, noGPU}, gpuReq, at, placementV2Policy(at, true))
	if hard.Mode != "unplaceable" || hard.Chosen != nil {
		t.Fatalf("hard constraint decision = %+v", hard)
	}
	rejected := map[string]string{}
	for _, rj := range hard.RejectedCandidates {
		rejected[rj.Name] = rj.FailedConstraint
	}
	if rejected["host-gpu"] != "admin_drained" {
		t.Fatalf("drained host failedConstraint = %q (%+v)", rejected["host-gpu"], hard.RejectedCandidates)
	}
	if rejected["host-nogpu"] == "prediction_unknown" || rejected["host-nogpu"] == "" {
		t.Fatalf("non-GPU host failedConstraint = %q, hard GPU fit must run before prediction", rejected["host-nogpu"])
	}

	// Determinism: reverse host and sample order; decision JSON is identical.
	goodReq := req
	goodReq.CapacityHistory = placementV2History(at, map[string][3]int{
		"host-a": {2000, 4000, 6000}, "host-b": {6000, 6000, 6000},
	})
	revHosts := []Host{hosts[1], hosts[0]}
	revReq := goodReq
	revReq.CapacityHistory = append([]HistorySample(nil), goodReq.CapacityHistory...)
	for i, j := 0, len(revReq.CapacityHistory)-1; i < j; i, j = i+1, j-1 {
		revReq.CapacityHistory[i], revReq.CapacityHistory[j] = revReq.CapacityHistory[j], revReq.CapacityHistory[i]
	}
	for i := range revReq.CapacityHistory {
		hs := revReq.CapacityHistory[i].Hosts
		for a, b := 0, len(hs)-1; a < b; a, b = a+1, b-1 {
			hs[a], hs[b] = hs[b], hs[a]
		}
	}
	d1 := Evaluate(hosts, goodReq, at, placementV2Policy(at, false))
	d2 := Evaluate(revHosts, revReq, at, placementV2Policy(at, false))
	b1, _ := json.Marshal(d1)
	b2, _ := json.Marshal(d2)
	if string(b1) != string(b2) {
		t.Fatalf("v2 decision depends on input order:\n%s\n%s", b1, b2)
	}

	// v1 ignores predictive history and keeps its exact weight/field shape.
	v1 := Evaluate(hosts, goodReq, at, PolicyForTTL(30*time.Second))
	if v1.ScoringPolicyVersion != PolicyVersionV1 || v1.Weights.Load != 250 || v1.Weights.PredictedHeadroom != 0 {
		t.Fatalf("v1 decision = %+v", v1)
	}
	if v1.Chosen == nil || v1.Chosen.Factors == nil || v1.Chosen.Factors.PredictedHeadroom != nil {
		t.Fatalf("v1 unexpectedly includes prediction: %+v", v1.Chosen)
	}
	rawV1, _ := json.Marshal(v1)
	if strings.Contains(string(rawV1), "predictedHeadroom") {
		t.Fatalf("v1 JSON changed shape: %s", rawV1)
	}
}
