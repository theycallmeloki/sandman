package client

import (
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestParseCostTarget(t *testing.T) {
	for _, tc := range []struct {
		raw  string
		want CostTarget
	}{
		{"job:j1", CostTarget{Kind: CostTargetJob, ID: "j1"}},
		{" backfill:bf-1 ", CostTarget{Kind: CostTargetBackfill, ID: "bf-1"}},
		{"job:a:b", CostTarget{Kind: CostTargetJob, ID: "a:b"}},
	} {
		got, err := ParseCostTarget(tc.raw)
		if err != nil {
			t.Fatalf("ParseCostTarget(%q): %v", tc.raw, err)
		}
		if got != tc.want {
			t.Fatalf("ParseCostTarget(%q) = %+v, want %+v", tc.raw, got, tc.want)
		}
	}
	for _, bad := range []string{"", "j1", "job:", ":j1", "pipeline:p1", "job"} {
		if _, err := ParseCostTarget(bad); err == nil {
			t.Fatalf("ParseCostTarget(%q) succeeded", bad)
		}
	}
}

func TestResolveCostAssumptions(t *testing.T) {
	all, err := ResolveCostAssumptions(CostAssumptionsInput{})
	if err != nil {
		t.Fatal(err)
	}
	if all.Currency != DefaultCostCurrency || all.ElectricityPerKWh != DefaultCostElectricityPerKWh ||
		all.CPUHour != DefaultCostCPUHour || all.GPUHour != DefaultCostGPUHour ||
		all.StorageGBMonth != DefaultCostStorageGBMonth || all.WattsPerCPU != DefaultCostWattsPerCPU ||
		all.WattsPerGPU != DefaultCostWattsPerGPU || all.BaseWatts != DefaultCostBaseWatts {
		t.Fatalf("defaults = %+v", all)
	}
	if all.Source != CostAssumptionSourceDefault || len(all.Defaulted) != 8 || all.Defaulted == nil {
		t.Fatalf("default provenance = %+v", all)
	}
	for _, key := range []string{"baseWatts", "cpuHour", "currency", "electricityPerKWh", "gpuHour", "storageGBMonth", "wattsPerCPU", "wattsPerGPU"} {
		found := false
		for _, got := range all.Defaulted {
			if got == key {
				found = true
			}
		}
		if !found {
			t.Fatalf("defaulted missing %q: %+v", key, all.Defaulted)
		}
	}

	cpuHour := 0.25
	partial, err := ResolveCostAssumptions(CostAssumptionsInput{CPUHour: &cpuHour})
	if err != nil {
		t.Fatal(err)
	}
	if partial.CPUHour != 0.25 || partial.Source != CostAssumptionSourceMixed || len(partial.Defaulted) != 7 {
		t.Fatalf("partial = %+v", partial)
	}
	for _, got := range partial.Defaulted {
		if got == "cpuHour" {
			t.Fatalf("configured cpuHour reported defaulted: %+v", partial.Defaulted)
		}
	}

	currency := "EUR"
	zero := 0.0
	full, err := ResolveCostAssumptions(CostAssumptionsInput{
		Currency: &currency, ElectricityPerKWh: &zero, CPUHour: &zero, GPUHour: &zero,
		StorageGBMonth: &zero, WattsPerCPU: &zero, WattsPerGPU: &zero, BaseWatts: &zero,
	})
	if err != nil {
		t.Fatal(err)
	}
	if full.Currency != "EUR" || full.Source != CostAssumptionSourceConfigured ||
		len(full.Defaulted) != 0 || full.Defaulted == nil {
		t.Fatalf("configured = %+v", full)
	}

	neg := -0.1
	empty := " "
	badCurrency := "US D"
	nan := math.NaN()
	inf := math.Inf(1)
	ninf := math.Inf(-1)
	for _, tc := range []struct {
		name string
		in   CostAssumptionsInput
	}{
		{"negative", CostAssumptionsInput{CPUHour: &neg}},
		{"negative base watts", CostAssumptionsInput{BaseWatts: &neg}},
		{"NaN", CostAssumptionsInput{GPUHour: &nan}},
		{"positive infinity", CostAssumptionsInput{WattsPerCPU: &inf}},
		{"negative infinity", CostAssumptionsInput{ElectricityPerKWh: &ninf}},
		{"empty currency", CostAssumptionsInput{Currency: &empty}},
		{"whitespace currency", CostAssumptionsInput{Currency: &badCurrency}},
	} {
		if _, err := ResolveCostAssumptions(tc.in); err == nil {
			t.Fatalf("%s assumptions succeeded", tc.name)
		}
	}
}

func TestCostEstimateAndCompareClientQueries(t *testing.T) {
	var gotMethod, gotPath, gotQueryTarget, gotQueryLeft, gotQueryRight string
	var gotQuery map[string]string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotPath = r.URL.Path
		q := r.URL.Query()
		gotQueryTarget = q.Get("target")
		gotQueryLeft = q.Get("left")
		gotQueryRight = q.Get("right")
		gotQuery = map[string]string{}
		for _, key := range []string{"currency", "electricityPerKWh", "cpuHour", "gpuHour", "storageGBMonth", "wattsPerCPU", "wattsPerGPU", "baseWatts"} {
			if q.Has(key) {
				gotQuery[key] = q.Get(key)
			}
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/cost/estimate":
			if gotQueryTarget == "job:bad" {
				w.WriteHeader(http.StatusNotFound)
				_ = json.NewEncoder(w).Encode(map[string]string{"error": `job "bad" not found`})
				return
			}
			_ = json.NewEncoder(w).Encode(CostEstimateReport{
				SchemaVersion: CostSchemaVersion,
				GeneratedAt:   "2026-12-19T12:30:00Z",
				Target:        CostTarget{Kind: CostTargetJob, ID: "j1"},
				Assumptions: CostAssumptions{
					Currency: "EUR", ElectricityPerKWh: 0.2, CPUHour: 0.36, GPUHour: 1.8,
					StorageGBMonth: 1, WattsPerCPU: 10, WattsPerGPU: 100, BaseWatts: 20,
					Source: CostAssumptionSourceConfigured, Defaulted: []string{},
				},
				ItemsCount: 1, ItemsReturned: 1,
				Summary: CostEstimateSummary{MeasuredItems: 1, EstimatedItems: 1, Complete: true, Estimate: CostBreakdown{Total: CostLine{Available: true, Amount: 1.5, Basis: "sum_of_components"}}},
				Items:   []CostEstimateItem{},
				Notes:   []string{"estimate note"},
			})
		case "/api/v1/cost/compare":
			_ = json.NewEncoder(w).Encode(CostCompareReport{
				SchemaVersion: CostSchemaVersion,
				GeneratedAt:   "2026-12-19T12:30:00Z",
				Assumptions:   CostAssumptions{Currency: "USD", Source: CostAssumptionSourceDefault, Defaulted: []string{}},
				Comparison: CostComparison{
					Currency: "USD",
					Total:    CostDelta{Available: true, Amount: -0.25},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	c := New(strings.TrimPrefix(srv.URL, "http://"))

	currency := "EUR"
	elec := 0.2
	cpu := 0.36
	gpu := 1.8
	storage := 1.0
	wattsCPU := 10.0
	wattsGPU := 100.0
	base := 20.0
	rep, err := c.CostEstimate(CostEstimateQuery{
		Target: CostTarget{Kind: CostTargetJob, ID: "j1"},
		Assumptions: CostAssumptionsInput{
			Currency: &currency, ElectricityPerKWh: &elec, CPUHour: &cpu,
			GPUHour: &gpu, StorageGBMonth: &storage, WattsPerCPU: &wattsCPU,
			WattsPerGPU: &wattsGPU, BaseWatts: &base,
		},
	})
	if err != nil {
		t.Fatalf("CostEstimate: %v", err)
	}
	if gotMethod != "GET" || gotPath != "/api/v1/cost/estimate" || gotQueryTarget != "job:j1" {
		t.Fatalf("request = %s %s target=%q", gotMethod, gotPath, gotQueryTarget)
	}
	for key, want := range map[string]string{
		"currency": "EUR", "electricityPerKWh": "0.2", "cpuHour": "0.36", "gpuHour": "1.8",
		"storageGBMonth": "1", "wattsPerCPU": "10", "wattsPerGPU": "100", "baseWatts": "20",
	} {
		if gotQuery[key] != want {
			t.Fatalf("query %s = %q, want %q (all=%v)", key, gotQuery[key], want, gotQuery)
		}
	}
	if rep.SchemaVersion != CostSchemaVersion || rep.Target.ID != "j1" || rep.Assumptions.Currency != "EUR" ||
		!rep.Summary.Complete || rep.Summary.Estimate.Total.Amount != 1.5 {
		t.Fatalf("decoded estimate = %+v", rep)
	}

	// Unset assumption inputs are omitted so the server records defaults.
	if _, err := c.CostEstimate(CostEstimateQuery{Target: CostTarget{Kind: CostTargetBackfill, ID: "b1"}}); err != nil {
		t.Fatalf("CostEstimate defaults: %v", err)
	}
	if len(gotQuery) != 0 || gotQueryTarget != "backfill:b1" {
		t.Fatalf("unset assumptions sent query: %v target=%q", gotQuery, gotQueryTarget)
	}

	// Compare sends both targets and shared assumptions.
	cmp, err := c.CostCompare(
		CostTarget{Kind: CostTargetJob, ID: "j1"},
		CostTarget{Kind: CostTargetBackfill, ID: "b1"},
		CostAssumptionsInput{CPUHour: &cpu},
	)
	if err != nil {
		t.Fatalf("CostCompare: %v", err)
	}
	if gotPath != "/api/v1/cost/compare" || gotQueryLeft != "job:j1" || gotQueryRight != "backfill:b1" ||
		gotQuery["cpuHour"] != "0.36" || len(gotQuery) != 1 {
		t.Fatalf("compare query = left=%q right=%q %v", gotQueryLeft, gotQueryRight, gotQuery)
	}
	if cmp.SchemaVersion != CostSchemaVersion || !cmp.Comparison.Total.Available || cmp.Comparison.Total.Amount != -0.25 {
		t.Fatalf("decoded compare = %+v", cmp)
	}

	// Invalid targets are rejected client-side before any request.
	if _, err := c.CostEstimate(CostEstimateQuery{Target: CostTarget{Kind: "pipeline", ID: "p"}}); err == nil {
		t.Fatal("invalid target succeeded")
	}
	if _, err := c.CostCompare(CostTarget{}, CostTarget{Kind: CostTargetJob, ID: "j1"}, CostAssumptionsInput{}); err == nil {
		t.Fatal("invalid compare target succeeded")
	}

	// Server errors preserve status and message.
	_, err = c.CostEstimate(CostEstimateQuery{Target: CostTarget{Kind: CostTargetJob, ID: "bad"}})
	if err == nil {
		t.Fatal("expected not found error")
	}
	var ce *Error
	if !errors.As(err, &ce) || ce.Status != http.StatusNotFound || !strings.Contains(ce.Message, "not found") {
		t.Fatalf("not found error = %#v", err)
	}
}
