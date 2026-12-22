package cli

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"sandman/client"
)

func placementExplainTestReport() client.ExplainJobPlacement {
	return client.ExplainJobPlacement{
		SchemaVersion: 1,
		JobID:         "job-1",
		Pipeline:      "demo",
		JobState:      "running",
		Worker:        "alpha",
		WorkerKind:    "worker",
		PlacementDecision: &client.PlacementDecision{
			SchemaVersion:        1,
			ScoringPolicyVersion: "placement-policy-v1",
			EvaluatedAt:          "2026-12-17T12:00:00Z",
			Mode:                 "worker",
			JobID:                "job-1",
			Pipeline:             "demo",
			Weights: client.PlacementWeights{
				Load: 250, Cache: 250, Transfer: 150, Queue: 150, History: 100, Health: 50, Affinity: 50,
			},
			Constraints: client.PlacementConstraints{
				RequiredLabels: []string{"batch"}, GPURequest: 1, CPURequestMillis: 2000,
				UnknownMetrics: []string{"disk"},
			},
			Overrides: []client.PlacementOverride{{
				Source: "job", Type: "host", Value: "alpha", Applied: true, Reason: "strict host pin selected",
			}},
			Chosen: &client.PlacementCandidate{
				Name: "alpha", Eligible: true, Selected: true, TotalScore: new(850), Rank: 1,
				DecidedBy: "explicit_host_override", ConstraintStatus: "unknown",
				UnknownMetrics: []string{"disk"},
				Factors: &client.PlacementFactors{
					Load: client.PlacementLoadFactor{
						Utilization: "1/2", UtilizationBasisPoints: 5000, MaxDimension: "cpu",
						InFlight: 1, Points: 125, Weight: 250,
						Dimensions: map[string]client.PlacementLoadDimension{
							"cpu": {Known: true, Used: 2000, Request: 2000, Capacity: 8000, Ratio: "1/2", RatioBasisPoints: 5000},
						},
						UnknownMetrics: []string{"disk"},
					},
					Cache: client.PlacementCacheFactor{
						InputBytes: 1048576000, CachedBytes: 1048576000, CachedPercent: 100,
						CacheStatus: "hit", Points: 250, Weight: 250,
					},
					Transfer: client.PlacementTransferFactor{
						UncachedBytes: 0, HostRateBytesPerSec: 209715200, SourceRateBytesPerSec: 209715200,
						RateBytesPerSec: 209715200, RateSource: "measured", EstimateSource: "measured",
						Seconds: 0, SecondsExact: "0/209715200", Points: 150, Weight: 150,
					},
					Queue: client.PlacementQueueFactor{
						InFlight: 1, MaxInFlight: 4, ConcurrencyKnown: true, PendingAhead: 0,
						EstimatedDurationSeconds: 30, DurationSource: "host", QueueDelaySeconds: 0,
						Points: 150, Weight: 150,
					},
					History: client.PlacementHistoryFactor{
						Samples: 3, Source: "host", MedianSeconds: 30, Points: 75, Weight: 100,
					},
					Health: client.PlacementHealthFactor{
						State: "healthy", Rank: 2, Points: 50, Weight: 50,
						ReportedAt: "2026-12-17T11:59:58Z",
					},
					Affinity: client.PlacementAffinityFactor{
						Satisfied: 0, Total: 0, Ratio: 1, Points: 50, Weight: 50,
					},
				},
				Constraints: []client.PlacementConstraintResult{{
					Name: "heartbeat", Status: "pass",
				}},
				MetricsFreshness: client.PlacementFreshness{
					CapacityStatus: "fresh", CacheStatus: "fresh", HealthStatus: "healthy", LinkStatus: "fresh",
				},
			},
			Candidates: []client.PlacementCandidate{
				{Name: "alpha", Eligible: true, Selected: true, TotalScore: new(850), Rank: 1, DecidedBy: "explicit_host_override"},
				{Name: "beta", Eligible: true, Selected: false, TotalScore: new(653), Rank: 2, OverriddenBy: "explicit_host_override:host=alpha"},
			},
			RejectedCandidates: []client.PlacementRejectedCandidate{{
				Name: "gamma", Reasons: []string{"stale_heartbeat"}, FailedConstraint: "stale_heartbeat",
				Observed: "stale", Requested: "fresh", Detail: "heartbeat age 31s > ttl 30s",
			}},
			TieBreak: client.PlacementTieBreak{Applied: false},
			MetricsFreshness: &client.PlacementFreshness{
				CapacityStatus: "fresh", CacheStatus: "fresh", HealthStatus: "healthy", LinkStatus: "fresh",
			},
		},
	}
}

func TestExplainPlacementCLIJSONAndHuman(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path != "/api/v1/explain/placement/job-1" {
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "not found"})
			return
		}
		_ = json.NewEncoder(w).Encode(placementExplainTestReport())
	}))
	defer srv.Close()
	SetAddr(strings.TrimPrefix(srv.URL, "http://"))
	SetAuth("", "")

	run := func(args ...string) string {
		t.Helper()
		var out, errB bytes.Buffer
		explainJSON = false
		cmd := newExplainPlacementCmd()
		cmd.SetOut(&out)
		cmd.SetErr(&errB)
		cmd.SetArgs(args)
		if err := cmd.Execute(); err != nil {
			t.Fatalf("explain placement %v: %v stderr=%s", args, err, errB.String())
		}
		return out.String()
	}

	raw := run("job-1", "--json")
	var doc struct {
		SchemaVersion     int                        `json:"schemaVersion"`
		JobID             string                     `json:"jobId"`
		PlacementDecision *client.PlacementDecision  `json:"placementDecision"`
		Report            map[string]json.RawMessage `json:"-"`
	}
	if err := json.Unmarshal([]byte(raw), &doc); err != nil {
		t.Fatalf("explain placement --json invalid: %v\n%s", err, raw)
	}
	if doc.SchemaVersion != ExplainSchemaVersion || doc.JobID != "job-1" ||
		doc.PlacementDecision == nil || doc.PlacementDecision.Mode != "worker" ||
		doc.PlacementDecision.Chosen == nil || doc.PlacementDecision.Chosen.Name != "alpha" {
		t.Fatalf("explain placement JSON = %+v", doc)
	}
	var envelope map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &envelope); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"schemaVersion", "jobId", "pipeline", "jobState", "placementDecision"} {
		if _, ok := envelope[key]; !ok {
			t.Fatalf("explain placement JSON missing %q: %v", key, envelope)
		}
	}
	var decision map[string]json.RawMessage
	if err := json.Unmarshal(envelope["placementDecision"], &decision); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{
		"schemaVersion", "scoringPolicyVersion", "evaluatedAt", "mode", "constraints",
		"overrides", "weights", "chosen", "candidates", "rejectedCandidates", "tieBreak",
	} {
		if _, ok := decision[key]; !ok {
			t.Fatalf("placementDecision JSON missing %q: %v", key, decision)
		}
	}

	human := run("job-1")
	for _, want := range []string{
		"placement job job-1", "mode: worker", "policy=placement-policy-v1",
		"chosen: host=alpha totalScore=850", "decidedBy=explicit_host_override",
		"overrides:", "source=job type=host value=alpha applied=true",
		"load: points=125/250", "cache: points=250/250", "cachedBytes=1048576000",
		"transfer: points=150/150", "rateSource=measured",
		"queue: points=150/150", "history: points=75/100", "health: points=50/50",
		"affinity: points=50/50", "freshness:", "capacityStatus=fresh",
		"rejected candidates: 1", "gamma failedConstraint=stale_heartbeat",
		"heartbeat age 31s > ttl 30s", "overriddenBy=explicit_host_override:host=alpha",
		"tie break: applied=false",
	} {
		if !strings.Contains(human, want) {
			t.Fatalf("explain placement human missing %q:\n%s", want, human)
		}
	}
	if !strings.Contains(human, "alpha") || !strings.Contains(raw, `"alpha"`) {
		t.Fatalf("chosen/rejected facts differ between human and JSON:\n%s\n%s", human, raw)
	}
}

type explainPlacementExit struct{ code int }

func runExplainPlacementJSONError(t *testing.T, args ...string) (string, string) {
	t.Helper()
	oldExit := exitFunc
	exitFunc = func(code int) { panic(explainPlacementExit{code: code}) }
	defer func() { exitFunc = oldExit }()
	var out, errB bytes.Buffer
	explainJSON = false
	cmd := newExplainPlacementCmd()
	cmd.SetOut(&out)
	cmd.SetErr(&errB)
	cmd.SetArgs(args)
	func() {
		defer func() {
			if r := recover(); r != nil {
				if _, ok := r.(explainPlacementExit); !ok {
					panic(r)
				}
			}
		}()
		_ = cmd.Execute()
	}()
	return out.String(), errB.String()
}

func TestExplainPlacementCLIStructuredErrors(t *testing.T) {
	cases := []struct {
		jobID   string
		status  int
		apiCode string
		code    string
	}{
		{"missing", http.StatusNotFound, client.PlacementExplainCodeJobNotFound, ErrorCodeNotFound},
		{"legacy", http.StatusConflict, client.PlacementExplainCodeLegacyJob, ErrorCodePlacementLegacyJob},
		{"queued", http.StatusConflict, client.PlacementExplainCodeNoDecision, ErrorCodePlacementNoDecision},
		{"bad", http.StatusInternalServerError, client.PlacementExplainCodeUnknown, ErrorCodePlacementUnknown},
	}
	for _, tc := range cases {
		t.Run(tc.jobID, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_ = json.NewEncoder(w).Encode(map[string]string{
					"error": "structured failure for " + tc.jobID,
					"code":  tc.apiCode,
					"jobId": tc.jobID,
				})
			}))
			defer srv.Close()
			SetAddr(strings.TrimPrefix(srv.URL, "http://"))
			SetAuth("", "")

			out, errOut := runExplainPlacementJSONError(t, tc.jobID, "--json")
			if out != "" {
				t.Fatalf("error stdout = %q, want empty", out)
			}
			env := assertEnvelope(t, tc.jobID, errOut, tc.code, 1, tc.status)
			if !strings.Contains(env.Error.Message, "structured failure") {
				t.Fatalf("error message = %q", env.Error.Message)
			}
		})
	}
}

func TestExplainPlacementCLIV3LocalityPlan(t *testing.T) {
	rep := placementExplainTestReport()
	rep.PlacementDecision.ScoringPolicyVersion = "placement-policy-v3"
	ch := rep.PlacementDecision.Chosen
	ch.Factors.Transfer.Measurement = "modeled"
	ch.Factors.Transfer.ModeledTransferBytes = 0
	ch.Factors.Transfer.ModeledControlPlaneBytes = 0
	ch.Factors.Transfer.ModeledBytesSaved = 1048576000
	ch.Factors.Transfer.ModeledSeconds = 0
	ch.Factors.Transfer.ModeledSecondsExact = "0"
	ch.Factors.Locality = &client.PlacementLocalityPlan{
		PolicyVersion: "locality-cost-model-v1", Measurement: "modeled", Observed: false,
		Caveat: "modeled from declared or measured locality/cache/object-store hints and configured/default rates; not an observed transfer measurement",
		Inputs: client.PlacementLocalityInputs{
			WorkerHint: "known", CacheHint: "fresh", ObjectStoreHint: "disabled",
			LocalityHint: "matched", LocalityZone: "zone-a", LocalitySource: "configured",
			PreferredZone: "zone-a", BaselineRateBytesPerSec: 209715200, BaselineRateSource: "measured",
		},
		Paths: []client.PlacementTransferPath{{
			Name: "worker_cache", Status: "planned", Reason: "fresh_cache_report",
			Bytes: 1048576000, TransferBytes: 0, RateSource: "local",
			EstimatedSeconds: 0, SecondsExact: "0/1", EstimateSource: "modeled",
		}, {
			Name: "control_plane_stream", Status: "fallback", Reason: "not_needed",
			Bytes: 0, TransferBytes: 0, RateBytesPerSec: 209715200, RateSource: "measured",
			EstimatedSeconds: 0, SecondsExact: "0", EstimateSource: "modeled",
		}},
		InputBytes: 1048576000, BaselineBytes: 1048576000, BaselineControlPlaneBytes: 1048576000,
		ModeledBytes: 0, ModeledControlPlaneBytes: 0, ModeledBytesSaved: 1048576000,
		ModeledControlPlaneBytesSaved: 1048576000,
		BaselineSeconds:               5, BaselineSecondsExact: "5",
		ModeledSeconds: 0, ModeledSecondsExact: "0",
		ModeledSecondsSaved: 5, ModeledSecondsSavedExact: "5",
		ModeledBytesReductionBasisPoints: 10000, ModeledTimeReductionBasisPoints: 10000,
		LocalityMatch: true,
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(rep)
	}))
	defer srv.Close()
	SetAddr(strings.TrimPrefix(srv.URL, "http://"))
	SetAuth("", "")
	var out, errB bytes.Buffer
	explainJSON = false
	cmd := newExplainPlacementCmd()
	cmd.SetOut(&out)
	cmd.SetErr(&errB)
	cmd.SetArgs([]string{"job-1"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("explain v3 human: %v stderr=%s", err, errB.String())
	}
	human := out.String()
	for _, want := range []string{
		"policy=placement-policy-v3", "modeled: measurement=modeled",
		"locality: policy=locality-cost-model-v1 measurement=modeled observed=false",
		"bytesSaved=1048576000", "bytesReductionBasisPoints=10000",
		"inputs: workerHint=known cacheHint=fresh objectStoreHint=disabled", "localityHint=matched",
		"path worker_cache: status=planned reason=fresh_cache_report",
		"path control_plane_stream: status=fallback reason=not_needed",
		"caveat: modeled from declared or measured",
	} {
		if !strings.Contains(human, want) {
			t.Fatalf("explain v3 human missing %q:\n%s", want, human)
		}
	}
}
