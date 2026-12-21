package cli

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"sandman/client"
)

func costCLIBreakdown() client.CostBreakdown {
	return client.CostBreakdown{
		CPUCompute:  client.CostLine{Available: true, Amount: 0.01, Basis: "measured_cpu_seconds"},
		GPUCompute:  client.CostLine{Available: true, Amount: 0, Basis: "gpu_not_requested"},
		Electricity: client.CostLine{Available: true, Amount: 0.00011111, Basis: "measured_execution_cpu_gpu_seconds"},
		Storage:     client.CostLine{Available: true, Amount: 1, Basis: "measured_incremental_storage_bytes"},
		Total:       client.CostLine{Available: true, Amount: 1.01011111, Basis: "sum_of_components"},
	}
}

func costCLIMeasured() client.CostMeasuredUsage {
	return client.CostMeasuredUsage{
		UsageJobs: 1, CPUSeconds: 100, CPUKnownJobs: 1,
		ExecutionSeconds: 50, WallSeconds: 60, IncrementalStorageBytes: 1_000_000_000,
	}
}

func costCLIEstimateReport() client.CostEstimateReport {
	b := costCLIBreakdown()
	m := costCLIMeasured()
	return client.CostEstimateReport{
		SchemaVersion: client.CostSchemaVersion,
		GeneratedAt:   "2026-12-19T12:30:00Z",
		Target:        client.CostTarget{Kind: client.CostTargetJob, ID: "j1"},
		Assumptions: client.CostAssumptions{
			Currency: "EUR", ElectricityPerKWh: 0.2, CPUHour: 0.36, GPUHour: 1.8,
			StorageGBMonth: 1, WattsPerCPU: 10, WattsPerGPU: 100, BaseWatts: 20,
			Source: client.CostAssumptionSourceConfigured, Defaulted: []string{},
		},
		ItemsCount: 1, ItemsReturned: 1,
		Summary: client.CostEstimateSummary{
			MeasuredItems: 1, EstimatedItems: 1, Complete: true,
			MeasuredUsage: m, Estimate: b,
		},
		Items: []client.CostEstimateItem{{
			Kind: client.CostTargetJob, ID: "j1", JobID: "j1", Pipeline: "p1",
			State: "success", UsageKnown: true, MeasuredUsage: m, Estimate: b,
		}},
		Notes: []string{"costs are estimates derived from measured job usage and the recorded assumptions; they are not provider invoices"},
	}
}

func costCLICompareReport() client.CostCompareReport {
	left := costCLIEstimateReport()
	right := costCLIEstimateReport()
	right.Target = client.CostTarget{Kind: client.CostTargetBackfill, ID: "b1"}
	right.ItemsCount = 2
	right.ItemsReturned = 2
	right.Items = append(right.Items, client.CostEstimateItem{
		Kind: client.CostTargetJob, Pipeline: "p1", State: "pending",
		MissingReason: "item_not_executed",
		Estimate: client.CostBreakdown{
			CPUCompute:  client.CostLine{Available: false, Reason: "item_not_executed"},
			GPUCompute:  client.CostLine{Available: false, Reason: "item_not_executed"},
			Electricity: client.CostLine{Available: false, Reason: "item_not_executed"},
			Storage:     client.CostLine{Available: false, Reason: "item_not_executed"},
			Total:       client.CostLine{Available: false, Reason: "item_not_executed"},
		},
	})
	right.Summary.NotExecutedItems = 1
	right.Summary.Complete = false
	return client.CostCompareReport{
		SchemaVersion: client.CostSchemaVersion,
		GeneratedAt:   "2026-12-19T12:30:00Z",
		Assumptions:   left.Assumptions,
		Left:          left,
		Right:         right,
		Comparison: client.CostComparison{
			Currency:    "EUR",
			Total:       client.CostDelta{Available: true, Amount: 0.5},
			CPUCompute:  client.CostDelta{Available: true, Amount: 0.01},
			GPUCompute:  client.CostDelta{Available: true, Amount: 0},
			Electricity: client.CostDelta{Available: true, Amount: 0.0001},
			Storage:     client.CostDelta{Available: true, Amount: 1},
		},
	}
}

func TestCostCLIJSONTextFiltersAndValidation(t *testing.T) {
	oldAddr, oldUser, oldPass := addr, authUser, authPass
	defer func() {
		SetAddr(oldAddr)
		SetAuth(oldUser, oldPass)
	}()

	var requests atomic.Int32
	var gotPath string
	var gotQuery map[string]string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		gotPath = r.URL.Path
		gotQuery = map[string]string{}
		for key, vals := range r.URL.Query() {
			gotQuery[key] = vals[0]
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/cost/estimate":
			_ = json.NewEncoder(w).Encode(costCLIEstimateReport())
		case "/api/v1/cost/compare":
			_ = json.NewEncoder(w).Encode(costCLICompareReport())
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	SetAddr(strings.TrimPrefix(srv.URL, "http://"))
	SetAuth("", "")

	// Estimate JSON: flags map to query params, unset assumptions are omitted.
	out, errOut, err := runJSONContractCommand(t, newCostCmd(), "estimate", "--json", "--job", "j1",
		"--currency", "EUR", "--electricity-per-kwh", "0.2", "--cpu-hour", "0.36", "--base-watts", "20")
	if err != nil || errOut != "" {
		t.Fatalf("cost estimate --json err=%v stderr=%s", err, errOut)
	}
	if gotPath != "/api/v1/cost/estimate" || gotQuery["target"] != "job:j1" ||
		gotQuery["currency"] != "EUR" || gotQuery["electricityPerKWh"] != "0.2" ||
		gotQuery["cpuHour"] != "0.36" || gotQuery["baseWatts"] != "20" {
		t.Fatalf("estimate query = %s %v", gotPath, gotQuery)
	}
	for _, absent := range []string{"gpuHour", "storageGBMonth", "wattsPerCPU", "wattsPerGPU"} {
		if _, ok := gotQuery[absent]; ok {
			t.Fatalf("unset assumption %s sent: %v", absent, gotQuery)
		}
	}
	raw := decodeJSONObject(t, "cost estimate", out)
	assertSchemaVersion(t, "cost estimate", raw, client.CostSchemaVersion)
	assertKeys(t, "cost estimate", raw,
		"schemaVersion", "generatedAt", "target", "assumptions", "itemsCount",
		"itemsReturned", "summary", "items", "truncated", "notes")
	var decoded client.CostEstimateReport
	if err := json.Unmarshal([]byte(out), &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.Target.ID != "j1" || decoded.Assumptions.Currency != "EUR" ||
		decoded.Assumptions.Source != client.CostAssumptionSourceConfigured ||
		decoded.Assumptions.Defaulted == nil || len(decoded.Assumptions.Defaulted) != 0 ||
		!decoded.Summary.Complete || len(decoded.Items) != 1 ||
		decoded.Summary.MeasuredUsage.CPUSeconds != 100 || decoded.Summary.Estimate.Total.Amount != 1.01011111 {
		t.Fatalf("decoded estimate = %+v", decoded)
	}
	if !strings.HasPrefix(strings.TrimSpace(string(raw["items"])), "[") {
		t.Fatalf("items is not an array: %s", raw["items"])
	}

	// Text output distinguishes estimates from measured usage and records
	// assumptions/defaults.
	text, err := runCLICommand(t, newCostCmd(), "estimate", "--job", "j1", "--cpu-hour", "0.36")
	if err != nil {
		t.Fatalf("cost estimate text: %v", err)
	}
	for _, want := range []string{
		"cost estimate (2026-12-19T12:30:00Z): target=job:j1 currency=EUR",
		"assumptions: currency=EUR electricityPerKWh=0.2 cpuHour=0.36 gpuHour=1.8 storageGBMonth=1 wattsPerCPU=10 wattsPerGPU=100 baseWatts=20 source=configured defaulted=none",
		"note: costs are estimates derived from measured job usage",
		"summary: items=1 returned=1 measuredItems=1 estimatedItems=1 missingUsageItems=0 notExecutedItems=0 complete=true truncated=false",
		"measured usage: usageJobs=1 cpuSeconds=100.000000s cpuKnownJobs=1 cpuUnknownJobs=0 gpuSeconds=0.000000s gpuAllocatedJobs=0 executionSeconds=50.000000s wallSeconds=60.000000s incrementalStorageBytes=1000000000",
		"estimate: complete=true currency=EUR total=1.01011111",
		"total: available=true amount=1.01011111 basis=sum_of_components",
		"cpuCompute: available=true amount=0.01000000 basis=measured_cpu_seconds",
		"storage: available=true amount=1.00000000 basis=measured_incremental_storage_bytes",
		"item job:j1 pipeline=p1 state=success usage=present",
		"measured usage: usageJobs=1 cpuSeconds=100.000000s",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("cost estimate text missing %q:\n%s", want, text)
		}
	}
	text2, err := runCLICommand(t, newCostCmd(), "estimate", "--job", "j1", "--cpu-hour", "0.36")
	if err != nil || text2 != text {
		t.Fatalf("cost estimate text not deterministic: %v\n%s\n%s", err, text, text2)
	}

	// Compare JSON and text.
	out, errOut, err = runJSONContractCommand(t, newCostCmd(), "compare", "--json",
		"job:j1", "backfill:b1", "--cpu-hour", "0.36")
	if err != nil || errOut != "" {
		t.Fatalf("cost compare --json err=%v stderr=%s", err, errOut)
	}
	if gotPath != "/api/v1/cost/compare" || gotQuery["left"] != "job:j1" ||
		gotQuery["right"] != "backfill:b1" || gotQuery["cpuHour"] != "0.36" {
		t.Fatalf("compare query = %s %v", gotPath, gotQuery)
	}
	raw = decodeJSONObject(t, "cost compare", out)
	assertSchemaVersion(t, "cost compare", raw, client.CostSchemaVersion)
	assertKeys(t, "cost compare", raw,
		"schemaVersion", "generatedAt", "assumptions", "left", "right", "comparison")
	var cmp client.CostCompareReport
	if err := json.Unmarshal([]byte(out), &cmp); err != nil {
		t.Fatal(err)
	}
	if cmp.Left.Target.ID != "j1" || cmp.Right.Target.ID != "b1" ||
		cmp.Comparison.Currency != "EUR" || !cmp.Comparison.Total.Available ||
		cmp.Comparison.Total.Amount != 0.5 || cmp.Right.Summary.Complete {
		t.Fatalf("decoded compare = %+v", cmp)
	}
	text, err = runCLICommand(t, newCostCmd(), "compare", "job:j1", "backfill:b1")
	if err != nil {
		t.Fatalf("cost compare text: %v", err)
	}
	for _, want := range []string{
		"cost compare (2026-12-19T12:30:00Z): currency=EUR",
		"assumptions: currency=EUR electricityPerKWh=0.2 cpuHour=0.36",
		"left target=job:j1: items=1 measuredItems=1 estimatedItems=1 missingUsageItems=0 notExecutedItems=0 complete=true",
		"right target=backfill:b1: items=2 measuredItems=1 estimatedItems=1 missingUsageItems=0 notExecutedItems=1 complete=false",
		"left measured usage: usageJobs=1 cpuSeconds=100.000000s",
		"right measured usage: usageJobs=1 cpuSeconds=100.000000s",
		"delta (right-left): total available=true amount=0.50000000",
		"cpuCompute: available=true amount=0.01000000",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("cost compare text missing %q:\n%s", want, text)
		}
	}

	// Validation failures exit 2 with the shared JSON envelope and never hit
	// the daemon.
	before := requests.Load()
	badCases := []struct {
		name string
		args []string
	}{
		{"estimate neither", []string{"estimate", "--json"}},
		{"estimate both", []string{"estimate", "--json", "--job", "j1", "--backfill", "b1"}},
		{"estimate negative assumption", []string{"estimate", "--json", "--job", "j1", "--cpu-hour", "-1"}},
		{"compare bad target", []string{"compare", "--json", "pipeline:p1", "job:j1"}},
		{"compare negative assumption", []string{"compare", "--json", "job:j1", "job:j4", "--base-watts", "-2"}},
	}
	for _, tc := range badCases {
		out, errOut, err := runJSONContractCommand(t, newCostCmd(), tc.args...)
		if err == nil {
			t.Fatalf("%s succeeded", tc.name)
		}
		if out != "" {
			t.Fatalf("%s stdout = %q, want empty", tc.name, out)
		}
		assertEnvelope(t, tc.name, errOut, ErrorCodeUsage, 2, 0)
		if ExitCode(err) != 2 {
			t.Fatalf("%s exit code = %d, want 2", tc.name, ExitCode(err))
		}
	}
	if requests.Load() != before {
		t.Fatalf("invalid cost commands made %d request(s)", requests.Load()-before)
	}

	// Human validation error is clear and exits 2.
	out, err = runCLICommand(t, newCostCmd(), "estimate", "--job", "j1", "--cpu-hour", "-1")
	if err == nil || out != "" || !strings.Contains(err.Error(), "cpuHour: must be >= 0") || ExitCode(err) != 2 {
		t.Fatalf("human validation out=%q err=%v exit=%d", out, err, ExitCode(err))
	}
}

func TestCostCLIRedactsEchoedCredentials(t *testing.T) {
	const sentinel = "cli-cost-sentinel-8e2b"
	const pattern = "plainsecret-888"
	oldAddr, oldUser, oldPass := addr, authUser, authPass
	defer func() {
		SetAddr(oldAddr)
		SetAuth(oldUser, oldPass)
	}()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/cost/estimate":
			rep := costCLIEstimateReport()
			rep.Items[0].Pipeline = "pipeline-token=" + pattern + "-" + sentinel
			rep.Items[0].Branch = "https://user:" + sentinel + "@git.example/repo"
			rep.Items[0].Revision = "rev-" + sentinel
			_ = json.NewEncoder(w).Encode(rep)
		case "/api/v1/cost/compare":
			rep := costCLICompareReport()
			rep.Right.Target.ID = "backfill-" + sentinel
			rep.Right.Items[0].Pipeline = "pipeline-token=" + pattern + "-" + sentinel
			_ = json.NewEncoder(w).Encode(rep)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	SetAddr(strings.TrimPrefix(srv.URL, "http://"))
	SetAuth("user", sentinel)

	for _, args := range [][]string{
		{"estimate", "--json", "--job", "j1"},
		{"compare", "--json", "job:j1", "backfill:b1"},
	} {
		out, errOut, err := runJSONContractCommand(t, newCostCmd(), args...)
		if err != nil || errOut != "" {
			t.Fatalf("%v err=%v stderr=%s", args, err, errOut)
		}
		if strings.Contains(out, sentinel) || !strings.Contains(out, "[REDACTED]") {
			t.Fatalf("%v JSON redaction = %s", args, out)
		}
		decodeJSONObject(t, "cost redaction", out)
	}
	for _, args := range [][]string{
		{"estimate", "--job", "j1"},
		{"compare", "job:j1", "backfill:b1"},
	} {
		human, errOut, err := runJSONContractCommand(t, newCostCmd(), args...)
		if err != nil || errOut != "" {
			t.Fatalf("%v err=%v stderr=%s", args, err, errOut)
		}
		if strings.Contains(human, sentinel) || strings.Contains(human, pattern) {
			t.Fatalf("%v human leaked credential:\n%s", args, human)
		}
		if !strings.Contains(human, "[REDACTED]") {
			t.Fatalf("%v human did not redact:\n%s", args, human)
		}
	}
}
