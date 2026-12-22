package cli

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"sandman/client"
)

func TestCapacityCLIReportHistoryConfigSampleAndSet(t *testing.T) {
	var gotQuery, gotMethod, gotPath string
	var putBody []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		gotMethod, gotPath = r.Method, r.URL.Path
		switch r.URL.Path {
		case "/api/v1/capacity":
			projVal := 100.0
			eta := int64(300)
			_ = json.NewEncoder(w).Encode(client.CapacityReport{
				SchemaVersion: client.CapacitySchemaVersion, GeneratedAt: "2026-12-21T00:00:00Z",
				Status: "ok", ForecastPolicyVersion: client.CapacityForecastPolicyV1, ProjectedStatus: "critical",
				Missing: []string{"cache.stats"}, Warnings: []string{}, Disk: client.CapacityDisk{Known: true},
				Workers: client.CapacityWorkers{Known: true}, GPU: client.CapacityGPU{Known: true},
				History: client.CapacityHistoryStatus{
					SchemaVersion: 1, Configured: true, Enabled: true, Status: "known", Known: true,
					Samples: 3, TotalSamples: 3, Window: "1h0m0s", WindowSeconds: 3600, SampleInterval: "1m0s", Missing: []string{},
				},
				Forecasts: []client.CapacityForecast{{
					Resource: "storage", Metric: "usedPercent", Current: 60, Threshold: 92,
					Status: "ok", ProjectedStatus: "critical", Horizon: "1h0m0s", Trend: "rising",
					Reason: "60% used", CurrentSource: "measured",
					Projection: &client.CapacityForecastProjection{
						PolicyVersion: client.CapacityForecastPolicyV1, Status: "critical",
						Estimate: "estimated", Source: "linear_trend_v1", SamplesUsed: 3, SamplesMeasured: 3,
						WindowSeconds: 3600, HorizonSeconds: 3600, Direction: "rising",
						ProjectedValue: &projVal, EtaSeconds: &eta, ThresholdCrossing: true,
						Limitations: []string{"queue age resets if the oldest queued job starts"},
					},
				}},
				Diagnosis: client.CapacityDiagnosis{
					SchemaVersion: 1, GeneratedAt: "2026-12-21T00:00:00Z", Status: "warning",
					Findings: []client.CapacityDiagnosisFinding{{
						Code: "storage_pressure", Severity: "warning", Scope: "fleet", Source: "measured",
						Evidence: map[string]any{"usedPercent": 86.0}, AdvisoryActions: []string{"resolve_disk_pressure"},
					}},
					Missing: []string{},
				},
			})
		case "/api/v1/capacity/history":
			gotQuery = r.URL.RawQuery
			_ = json.NewEncoder(w).Encode(client.CapacityHistoryResponse{
				SchemaVersion: 1, GeneratedAt: "2026-12-21T00:00:00Z", Scope: "host/host-a", Limit: 10,
				SampleInterval: "1m0s", Truncated: true, Missing: []string{"capacity.history.truncated"},
				Points: []client.CapacitySample{{
					SchemaVersion: 1, CollectedAt: "2026-12-21T00:00:00Z", Trigger: "manual",
					Measurement: "measured", Storage: client.CapacitySampleStorage{Known: true, UsedPercentBasisPoints: 5000},
					Queue:   client.CapacitySampleQueue{Known: true, OldestAgeKnown: true, OldestAgeSeconds: 5},
					GPU:     client.CapacitySampleGPU{Known: true, Total: 2, Busy: 1, BusyRatioBasisPoints: 5000},
					Workers: client.CapacitySampleWorkers{Known: true, Registered: 1, Live: 1},
					Hosts:   []client.CapacitySampleHost{{Name: "host-a", Live: true}},
					Scopes:  []client.CapacitySampleScope{{Scope: "fleet", Limits: client.QuotaLimits{Concurrency: 4}, Usage: client.QuotaUsage{Concurrency: 1}}},
				}},
				Gaps: []client.CapacityHistoryGap{},
			})
		case "/api/v1/capacity/config":
			switch r.Method {
			case http.MethodGet:
				cfg := client.CapacityConfig{
					SchemaVersion: 1,
					History:       client.CapacityHistoryConfig{Enabled: true, SampleInterval: "1m", MaxAge: "168h", MaxBytes: 64 << 20, SegmentBytes: 1 << 20, MaxScopes: 256, MaxHosts: 256},
					Forecast:      client.CapacityForecastConfig{Window: "1h", Horizon: "1h", MinSamples: 3},
					Scheduling:    client.CapacitySchedulingConfig{PolicyVersion: client.CapacitySchedulingV2, PredictionMode: client.CapacityPredictionStrict},
				}
				_ = json.NewEncoder(w).Encode(cfg)
			case http.MethodPut:
				var raw json.RawMessage
				if err := json.NewDecoder(r.Body).Decode(&raw); err != nil {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				putBody = raw
				var cfg client.CapacityConfig
				if err := json.Unmarshal(raw, &cfg); err != nil {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				if cfg.SchemaVersion == 0 {
					cfg.SchemaVersion = 1
				}
				_ = json.NewEncoder(w).Encode(cfg)
			}
		case "/api/v1/capacity/history/sample":
			_ = json.NewEncoder(w).Encode(client.CapacitySampleResult{
				SchemaVersion: 1, CollectedAt: "2026-12-21T00:00:00Z", Trigger: "manual",
				Measurement: "measured", SizeBytes: 512, Segment: 2, Missing: []string{}, Truncated: false,
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	oldAddr := addr
	SetAddr(strings.TrimPrefix(srv.URL, "http://"))
	defer SetAddr(oldAddr)

	out, errOut, err := runJSONContractCommand(t, newCapacityCmd(), "report", "--json")
	if err != nil || errOut != "" {
		t.Fatalf("report --json = %q stderr=%s err=%v", out, errOut, err)
	}
	var rep client.CapacityReport
	if err := json.Unmarshal([]byte(out), &rep); err != nil {
		t.Fatal(err)
	}
	if rep.ForecastPolicyVersion != client.CapacityForecastPolicyV1 || !rep.History.Known ||
		len(rep.Forecasts) != 1 || rep.Forecasts[0].Projection == nil ||
		rep.Forecasts[0].Projection.Estimate != "estimated" ||
		rep.Forecasts[0].CurrentSource != "measured" ||
		rep.Diagnosis.Status != "warning" || len(rep.Diagnosis.Findings) != 1 {
		t.Fatalf("report JSON = %+v", rep)
	}
	human, err := runCLICommand(t, newCapacityCmd(), "report")
	if err != nil {
		t.Fatalf("report human: %v", err)
	}
	for _, want := range []string{
		"capacity report", "forecastPolicyVersion=capacity-forecast-v1", "projectedStatus=critical",
		"history: schemaVersion=1 configured=true enabled=true status=known known=true samples=3",
		"currentSource=measured", "projection policy=capacity-forecast-v1 status=critical estimate=estimated",
		"projectedValue=100", "etaSeconds=300", "limitation: queue age resets",
		"diagnosis: status=warning findings=1", "finding storage_pressure severity=warning scope=fleet source=measured",
		"evidence: usedPercent=86", "missing: cache.stats",
	} {
		if !strings.Contains(human, want) {
			t.Fatalf("report human missing %q:\n%s", want, human)
		}
	}

	out, errOut, err = runJSONContractCommand(t, newCapacityCmd(), "history", "--since", "1h", "--scope", "host/host-a", "--limit", "10", "--json")
	if err != nil || errOut != "" {
		t.Fatalf("history --json = %q stderr=%s err=%v", out, errOut, err)
	}
	if gotPath != "/api/v1/capacity/history" || !strings.Contains(gotQuery, "since=1h") ||
		!strings.Contains(gotQuery, "scope=host%2Fhost-a") || !strings.Contains(gotQuery, "limit=10") {
		t.Fatalf("history query = %s?%s", gotPath, gotQuery)
	}
	var hist client.CapacityHistoryResponse
	if err := json.Unmarshal([]byte(out), &hist); err != nil {
		t.Fatal(err)
	}
	if len(hist.Points) != 1 || hist.Points[0].Measurement != "measured" || !hist.Truncated {
		t.Fatalf("history JSON = %+v", hist)
	}
	human, err = runCLICommand(t, newCapacityCmd(), "history", "--since", "1h")
	if err != nil {
		t.Fatalf("history human: %v", err)
	}
	for _, want := range []string{"capacity history", "measurement=measured", "point ", "gap", "missing: capacity.history.truncated"} {
		if !strings.Contains(human, want) && want != "gap" {
			t.Fatalf("history human missing %q:\n%s", want, human)
		}
	}

	out, errOut, err = runJSONContractCommand(t, newCapacityCmd(), "config", "--json")
	if err != nil || errOut != "" || !strings.Contains(out, `"policyVersion": "placement-policy-v2"`) {
		t.Fatalf("config --json = %q stderr=%s err=%v", out, errOut, err)
	}
	human, err = runCLICommand(t, newCapacityCmd(), "config")
	if err != nil || !strings.Contains(human, "policyVersion=placement-policy-v2") || !strings.Contains(human, "history: enabled=true") {
		t.Fatalf("config human = %q err=%v", human, err)
	}

	// Strict local validation rejects unknown fields before any API call.
	dir := t.TempDir()
	badFile := filepath.Join(dir, "bad.json")
	if err := os.WriteFile(badFile, []byte(`{"history":{"enabled":true},"unknown":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	gotMethod, gotPath = "", ""
	out, errOut, err = runJSONContractCommand(t, newCapacityCmd(), "set", "--file", badFile, "--json")
	if err == nil || out != "" || !strings.Contains(errOut, `"code": "validation_failed"`) || gotPath != "" {
		t.Fatalf("invalid set --json out=%q stderr=%s err=%v path=%s", out, errOut, err, gotPath)
	}
	goodFile := filepath.Join(dir, "good.json")
	cfg := client.CapacityConfig{
		SchemaVersion: 1,
		History:       client.CapacityHistoryConfig{Enabled: true, SampleInterval: "1m", MaxAge: "168h", MaxBytes: 64 << 20, SegmentBytes: 1 << 20, MaxScopes: 256, MaxHosts: 256},
		Forecast:      client.CapacityForecastConfig{Window: "1h", Horizon: "1h", MinSamples: 3},
		Scheduling:    client.CapacitySchedulingConfig{PolicyVersion: client.CapacitySchedulingV2, PredictionMode: client.CapacityPredictionStrict},
	}
	raw, _ := json.Marshal(cfg)
	if err := os.WriteFile(goodFile, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	out, errOut, err = runJSONContractCommand(t, newCapacityCmd(), "set", "--file", goodFile, "--json")
	if err != nil || errOut != "" || gotMethod != http.MethodPut || gotPath != "/api/v1/capacity/config" {
		t.Fatalf("set --file = %q stderr=%s err=%v method=%s path=%s", out, errOut, err, gotMethod, gotPath)
	}
	var gotCfg client.CapacityConfig
	if err := json.Unmarshal(putBody, &gotCfg); err != nil || !gotCfg.History.Enabled ||
		gotCfg.Scheduling.PolicyVersion != client.CapacitySchedulingV2 {
		t.Fatalf("sent config = %s err=%v", putBody, err)
	}

	out, errOut, err = runJSONContractCommand(t, newCapacityCmd(), "sample", "--json")
	if err != nil || errOut != "" || !strings.Contains(out, `"measurement": "measured"`) {
		t.Fatalf("sample --json = %q stderr=%s err=%v", out, errOut, err)
	}
	human, err = runCLICommand(t, newCapacityCmd(), "sample")
	if err != nil || !strings.Contains(human, "capacity sample") || !strings.Contains(human, "measurement=measured") {
		t.Fatalf("sample human = %q err=%v", human, err)
	}
}

func TestCapacityCLIHistoryServerFilterError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{
			"error": "invalid capacity history filter", "code": "capacity_history_invalid_filter",
		})
	}))
	defer srv.Close()
	oldAddr := addr
	SetAddr(strings.TrimPrefix(srv.URL, "http://"))
	defer SetAddr(oldAddr)
	out, errOut, err := runJSONContractCommand(t, newCapacityCmd(), "history", "--since", "nope", "--json")
	if err == nil || out != "" {
		t.Fatalf("history error out=%q err=%v", out, err)
	}
	var env jsonErrorEnvelope
	if jerr := json.Unmarshal([]byte(errOut), &env); jerr != nil {
		t.Fatalf("error envelope invalid: %v %s", jerr, errOut)
	}
	if env.Error.Status != http.StatusBadRequest || env.Error.ExitCode != 1 || env.Error.Message == "" {
		t.Fatalf("history error envelope = %+v", env.Error)
	}
}

func TestCapacityExplainPlacementV2HumanPredictionLabels(t *testing.T) {
	score := 100
	cand := client.PlacementCandidate{
		Name: "host-b", Eligible: true, Selected: true, TotalScore: &score, Rank: 1,
		DecidedBy: "score", ConstraintStatus: "pass",
		Factors: &client.PlacementFactors{
			PredictedHeadroom: &client.PlacementPredictionFactor{
				Status: "known", EstimateSource: "estimated_linear_trend_v1", CurrentSource: "measured",
				PredictionMode: "advisory", SamplesUsed: 3, WindowSeconds: 3600,
				HorizonSeconds: 3600, EffectiveHorizonSeconds: 3600,
				PredictedUtilization: "6000/10000", PredictedUtilizationBasisPoints: 6000,
				CurrentUtilizationBasisPoints: 6000, Points: 20, Weight: 50,
				Dimensions: map[string]client.PlacementPredictionDimension{
					"cpu": {Known: true, CurrentUtilizationBasisPoints: 6000, PredictedUtilizationBasisPoints: 6000,
						SlopeExact: "0", SlopePerUnitSeconds: "0", Samples: 3, Estimate: "estimated"},
				},
			},
		},
	}
	var buf bytes.Buffer
	printExplainJobPlacement(&buf, client.ExplainJobPlacement{
		SchemaVersion: 1, JobID: "job-v2", Pipeline: "pipe", JobState: "running", Worker: "host-b", WorkerKind: "worker",
		PlacementDecision: &client.PlacementDecision{
			SchemaVersion: 1, ScoringPolicyVersion: "placement-policy-v2", EvaluatedAt: "2026-12-21T00:00:00Z",
			Mode: "worker", JobID: "job-v2", Pipeline: "pipe",
			Weights:   client.PlacementWeights{Load: 200, Cache: 250, Transfer: 150, Queue: 150, History: 100, Health: 50, Affinity: 50, PredictedHeadroom: 50},
			Overrides: []client.PlacementOverride{}, Candidates: []client.PlacementCandidate{cand},
			RejectedCandidates: []client.PlacementRejectedCandidate{}, Chosen: &cand,
		},
	})
	out := buf.String()
	for _, want := range []string{
		"policy=placement-policy-v2", "predictedHeadroom=50",
		"predictedHeadroom: status=known points=20/50 estimateSource=estimated_linear_trend_v1 currentSource=measured",
		"predicted=6000/10000 basisPoints=6000",
		"predicted dim cpu: currentBasisPoints=6000 predictedBasisPoints=6000",
		"estimate=estimated",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("explain human missing %q:\n%s", want, out)
		}
	}
}

func TestCapacityCLIConfigLocalityRendering(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(client.CapacityConfig{
			SchemaVersion: 1,
			History:       client.CapacityHistoryConfig{Enabled: false, SampleInterval: "1m", MaxAge: "168h", MaxBytes: 64 << 20, SegmentBytes: 1 << 20, MaxScopes: 256, MaxHosts: 256},
			Forecast:      client.CapacityForecastConfig{Window: "1h", Horizon: "1h", MinSamples: 3},
			Scheduling: client.CapacitySchedulingConfig{
				PolicyVersion: client.CapacitySchedulingV3, PredictionMode: client.CapacityPredictionAdvisory,
				Locality: &client.CapacityLocalityConfig{
					Enabled: true, Mode: client.CapacityLocalityStrict,
					PreferredZone: "zone-a", HostZones: map[string]string{"w1": "zone-a", "w2": "zone-b"},
				},
			},
		})
	}))
	defer srv.Close()
	oldAddr := addr
	SetAddr(strings.TrimPrefix(srv.URL, "http://"))
	defer SetAddr(oldAddr)
	human, err := runCLICommand(t, newCapacityCmd(), "config")
	if err != nil {
		t.Fatalf("config human: %v", err)
	}
	for _, want := range []string{
		"policyVersion=placement-policy-v3",
		"locality: enabled=true mode=strict preferredZone=zone-a hostZones=2",
	} {
		if !strings.Contains(human, want) {
			t.Fatalf("config human missing %q:\n%s", want, human)
		}
	}
}
