package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"sandman/client"
)

func costTestUsage(cpu *float64, gpuReq int, gpuSeconds float64, gpuMeasured bool, exec, wall float64, storage int64) *client.JobUsage {
	u := &client.JobUsage{
		SchemaVersion: client.UsageSchemaVersion,
		Provenance: client.UsageProvenance{
			Measured: true,
			Sources:  []string{"job_timestamps", "datum_process_time"},
		},
		CPU: client.UsageCPU{
			Seconds:        cpu,
			ProcessSeconds: 1,
			Measured:       cpu != nil,
			Source:         "runner_process_cpu_time",
		},
		GPU: client.UsageGPU{
			GPURequestPerDatum: gpuReq,
			Devices:            gpuReq,
			Seconds:            gpuSeconds,
			Measured:           gpuMeasured,
		},
		ExecutionSeconds:        exec,
		WallSeconds:             wall,
		ProcessSeconds:          1,
		IncrementalStorageBytes: storage,
		Hardware:                client.UsageHardware{WorkerLabels: []string{}},
	}
	if cpu == nil {
		u.CPU.Source = "unavailable"
	}
	return u
}

func newCostTestFixture(t *testing.T) *daemon {
	t.Helper()
	d, _, _ := ibNewDaemon(t)
	writeUsageTestJob(t, d, jobRec{
		ID: "j1", Pipeline: "p1", State: stateSuccess, Version: 1,
		Started: "2026-12-19T10:00:00Z", ExecutionStarted: "2026-12-19T10:00:01Z", Finished: "2026-12-19T10:01:00Z",
		Usage: costTestUsage(new(100.0), 0, 0, false, 50, 60, 1_000_000_000),
	})
	writeUsageTestJob(t, d, jobRec{
		ID: "j2", Pipeline: "p1", State: stateFailure, Version: 1,
		Started: "2026-12-19T10:02:00Z", ExecutionStarted: "2026-12-19T10:02:01Z", Finished: "2026-12-19T10:05:00Z",
		Usage: costTestUsage(nil, 2, 400, true, 200, 220, 0),
	})
	writeUsageTestJob(t, d, jobRec{
		ID: "j3", Pipeline: "p1", State: stateSuccess, Version: 1,
		Started: "2026-12-19T10:06:00Z", Finished: "2026-12-19T10:07:00Z",
	})
	writeUsageTestJob(t, d, jobRec{
		ID: "j4", Pipeline: "p2", State: stateSuccess, Version: 1,
		Started: "2026-12-19T10:08:00Z", ExecutionStarted: "2026-12-19T10:08:01Z", Finished: "2026-12-19T10:10:00Z",
		Usage: costTestUsage(new(200.0), 0, 0, false, 50, 55, 0),
	})
	bf := client.BackfillRecord{
		SchemaVersion: client.BackfillSchemaVersion, ID: "b1", State: client.BackfillStateSucceeded,
		Repo: "src", Branches: []string{"master"}, MaxConcurrency: 1,
		DestinationBranch: "backfill", FailurePolicy: "continue", InputPolicy: "original",
		CreatedAt: "2026-12-19T10:00:00Z", StartedAt: "2026-12-19T10:00:00Z", FinishedAt: "2026-12-19T11:00:00Z",
		Items: []client.BackfillItem{
			{Pipeline: "p1", Revision: "r1", Branch: "master", DestinationBranch: "backfill", State: client.BackfillItemSuccess, JobID: "j1", Provenance: []string{"r1"}},
			{Pipeline: "p1", Revision: "r2", Branch: "master", DestinationBranch: "backfill", State: client.BackfillItemFailure, JobID: "j2", Provenance: []string{"r2"}},
			{Pipeline: "p1", Revision: "r3", Branch: "master", DestinationBranch: "backfill", State: client.BackfillItemPending, Provenance: []string{"r3"}},
			{Pipeline: "p2", Revision: "r4", Branch: "master", DestinationBranch: "backfill", State: client.BackfillItemFailure, JobID: "missing-job", Provenance: []string{"r4"}},
		},
		Warnings: []string{},
	}
	if err := d.saveBackfill(&bf); err != nil {
		t.Fatal(err)
	}
	return d
}

func costConfiguredInput() client.CostAssumptionsInput {
	return client.CostAssumptionsInput{
		Currency:          new("EUR"),
		ElectricityPerKWh: new(0.2),
		CPUHour:           new(0.36),
		GPUHour:           new(1.8),
		StorageGBMonth:    new(1.0),
		WattsPerCPU:       new(10.0),
		WattsPerGPU:       new(100.0),
		BaseWatts:         new(20.0),
	}
}

func costApprox(a, b float64) bool {
	return math.Abs(a-b) <= 1e-9
}

func TestCostEstimateJobBackfillAndAssumptions(t *testing.T) {
	d := newCostTestFixture(t)
	now := time.Date(2026, 12, 19, 12, 30, 0, 0, time.UTC)
	in := costConfiguredInput()

	wantJ1CPU := 100.0 / 3600 * 0.36
	wantJ1Elec := (20.0*50 + 10.0*100) / 3600 / 1000 * 0.2
	wantJ1Storage := 1.0
	wantJ1Total := wantJ1CPU + wantJ1Elec + wantJ1Storage

	rep, err := d.buildCostEstimate(now, client.CostTarget{Kind: client.CostTargetJob, ID: "j1"}, in)
	if err != nil {
		t.Fatalf("buildCostEstimate j1: %v", err)
	}
	if rep.SchemaVersion != client.CostSchemaVersion || rep.GeneratedAt != "2026-12-19T12:30:00Z" ||
		rep.Target != (client.CostTarget{Kind: client.CostTargetJob, ID: "j1"}) {
		t.Fatalf("report header = %+v", rep)
	}
	if rep.Assumptions.Currency != "EUR" || rep.Assumptions.Source != client.CostAssumptionSourceConfigured ||
		len(rep.Assumptions.Defaulted) != 0 || rep.Assumptions.Defaulted == nil {
		t.Fatalf("assumptions = %+v", rep.Assumptions)
	}
	if rep.ItemsCount != 1 || rep.ItemsReturned != 1 || len(rep.Items) != 1 || rep.Truncated {
		t.Fatalf("report item counts = %+v", rep)
	}
	if rep.Summary.MeasuredItems != 1 || rep.Summary.EstimatedItems != 1 || rep.Summary.MissingUsageItems != 0 ||
		rep.Summary.NotExecutedItems != 0 || !rep.Summary.Complete {
		t.Fatalf("summary counts = %+v", rep.Summary)
	}
	if rep.Summary.MeasuredUsage.UsageJobs != 1 || rep.Summary.MeasuredUsage.CPUSeconds != 100 ||
		rep.Summary.MeasuredUsage.CPUKnownJobs != 1 || rep.Summary.MeasuredUsage.CPUUnknownJobs != 0 ||
		rep.Summary.MeasuredUsage.ExecutionSeconds != 50 || rep.Summary.MeasuredUsage.WallSeconds != 60 ||
		rep.Summary.MeasuredUsage.IncrementalStorageBytes != 1_000_000_000 {
		t.Fatalf("measured usage = %+v", rep.Summary.MeasuredUsage)
	}
	item := rep.Items[0]
	if item.Kind != client.CostTargetJob || item.ID != "j1" || !item.UsageKnown || item.Pipeline != "p1" || item.State != stateSuccess {
		t.Fatalf("item = %+v", item)
	}
	b := item.Estimate
	if !b.Total.Available || !costApprox(b.CPUCompute.Amount, wantJ1CPU) ||
		!costApprox(b.GPUCompute.Amount, 0) || b.GPUCompute.Basis != "gpu_not_requested" ||
		!costApprox(b.Electricity.Amount, wantJ1Elec) || !costApprox(b.Storage.Amount, wantJ1Storage) ||
		!costApprox(b.Total.Amount, wantJ1Total) {
		t.Fatalf("j1 estimate = %+v (want cpu=%v elec=%v storage=%v total=%v)", b, wantJ1CPU, wantJ1Elec, wantJ1Storage, wantJ1Total)
	}
	if b.CPUCompute.Basis != "measured_cpu_seconds" || b.Electricity.Basis != "measured_execution_cpu_gpu_seconds" ||
		b.Storage.Basis != "measured_incremental_storage_bytes" || b.Total.Basis != "sum_of_components" {
		t.Fatalf("j1 bases = %+v", b)
	}
	if rep.Summary.Estimate != item.Estimate {
		t.Fatalf("job summary estimate differs from item: %+v vs %+v", rep.Summary.Estimate, item.Estimate)
	}
	if len(rep.Notes) == 0 || !strings.Contains(strings.Join(rep.Notes, " "), "estimates") {
		t.Fatalf("notes = %+v", rep.Notes)
	}

	// Defaults are echoed and marked as defaulted so assumptions are auditable.
	defRep, err := d.buildCostEstimate(now, client.CostTarget{Kind: client.CostTargetJob, ID: "j1"}, client.CostAssumptionsInput{})
	if err != nil {
		t.Fatal(err)
	}
	if defRep.Assumptions.Currency != client.DefaultCostCurrency ||
		defRep.Assumptions.Source != client.CostAssumptionSourceDefault ||
		len(defRep.Assumptions.Defaulted) != 8 {
		t.Fatalf("default assumptions = %+v", defRep.Assumptions)
	}
	if defRep.Items[0].Estimate.Total.Amount == rep.Items[0].Estimate.Total.Amount {
		t.Fatal("default and configured assumptions produced identical total")
	}

	partialRep, err := d.buildCostEstimate(now, client.CostTarget{Kind: client.CostTargetJob, ID: "j1"},
		client.CostAssumptionsInput{CPUHour: new(0.36)})
	if err != nil {
		t.Fatal(err)
	}
	if partialRep.Assumptions.Source != client.CostAssumptionSourceMixed || len(partialRep.Assumptions.Defaulted) != 7 ||
		partialRep.Assumptions.CPUHour != 0.36 {
		t.Fatalf("partial assumptions = %+v", partialRep.Assumptions)
	}

	// Unmeasured CPU makes CPU, electricity, and total explicitly unavailable.
	j2, err := d.buildCostEstimate(now, client.CostTarget{Kind: client.CostTargetJob, ID: "j2"}, in)
	if err != nil {
		t.Fatal(err)
	}
	if j2.Summary.Complete || j2.Summary.MeasuredItems != 1 || j2.Summary.EstimatedItems != 0 {
		t.Fatalf("j2 summary = %+v", j2.Summary)
	}
	j2b := j2.Items[0].Estimate
	if j2b.CPUCompute.Available || j2b.CPUCompute.Reason != "cpu_seconds_unavailable" {
		t.Fatalf("j2 cpu = %+v", j2b.CPUCompute)
	}
	if !j2b.GPUCompute.Available || !costApprox(j2b.GPUCompute.Amount, 400.0/3600*1.8) ||
		j2b.GPUCompute.Basis != "allocated_gpu_wall_seconds" {
		t.Fatalf("j2 gpu = %+v", j2b.GPUCompute)
	}
	if j2b.Electricity.Available || j2b.Electricity.Reason != "cpu_seconds_unavailable" {
		t.Fatalf("j2 electricity = %+v", j2b.Electricity)
	}
	if !j2b.Storage.Available || j2b.Storage.Amount != 0 {
		t.Fatalf("j2 storage = %+v", j2b.Storage)
	}
	if j2b.Total.Available || j2b.Total.Reason != "incomplete_estimate" {
		t.Fatalf("j2 total = %+v", j2b.Total)
	}
	if j2.Summary.MeasuredUsage.CPUUnknownJobs != 1 || j2.Summary.MeasuredUsage.GPUSeconds != 400 ||
		j2.Summary.MeasuredUsage.GPUAllocatedJobs != 1 {
		t.Fatalf("j2 measured usage = %+v", j2.Summary.MeasuredUsage)
	}

	// Missing usage is an explicit gap, never zero measured usage or zero cost.
	j3, err := d.buildCostEstimate(now, client.CostTarget{Kind: client.CostTargetJob, ID: "j3"}, in)
	if err != nil {
		t.Fatal(err)
	}
	if j3.Summary.Complete || j3.Summary.MeasuredItems != 0 || j3.Summary.MissingUsageItems != 1 ||
		j3.Summary.MeasuredUsage != (client.CostMeasuredUsage{}) {
		t.Fatalf("j3 summary = %+v", j3.Summary)
	}
	if j3.Items[0].UsageKnown || j3.Items[0].MissingReason != usageMissingReason ||
		j3.Items[0].Estimate.Total.Available || j3.Items[0].Estimate.Total.Reason != usageMissingReason {
		t.Fatalf("j3 item = %+v", j3.Items[0])
	}

	// Backfill estimate sums measured usage and marks unavailable items.
	bfRep, err := d.buildCostEstimate(now, client.CostTarget{Kind: client.CostTargetBackfill, ID: "b1"}, in)
	if err != nil {
		t.Fatalf("buildCostEstimate backfill: %v", err)
	}
	bs := bfRep.Summary
	if bfRep.ItemsCount != 4 || bfRep.ItemsReturned != 4 || len(bfRep.Items) != 4 || bfRep.Truncated {
		t.Fatalf("backfill counts = %+v", bfRep)
	}
	if bs.MeasuredItems != 2 || bs.EstimatedItems != 1 || bs.MissingUsageItems != 1 ||
		bs.NotExecutedItems != 1 || bs.Complete {
		t.Fatalf("backfill summary counts = %+v", bs)
	}
	if bs.MeasuredUsage.UsageJobs != 2 || bs.MeasuredUsage.CPUSeconds != 100 ||
		bs.MeasuredUsage.CPUKnownJobs != 1 || bs.MeasuredUsage.CPUUnknownJobs != 1 ||
		bs.MeasuredUsage.GPUSeconds != 400 || bs.MeasuredUsage.GPUAllocatedJobs != 1 ||
		bs.MeasuredUsage.ExecutionSeconds != 250 || bs.MeasuredUsage.WallSeconds != 280 ||
		bs.MeasuredUsage.IncrementalStorageBytes != 1_000_000_000 {
		t.Fatalf("backfill measured usage = %+v", bs.MeasuredUsage)
	}
	if bs.Estimate.Total.Available || bs.Estimate.Total.Reason != "incomplete_items" ||
		bs.Estimate.Total.Basis != "partial_sum_of_available_items" ||
		!costApprox(bs.Estimate.Total.Amount, wantJ1Total) {
		t.Fatalf("backfill aggregate total = %+v", bs.Estimate.Total)
	}
	if bs.Estimate.CPUCompute.Available || !costApprox(bs.Estimate.CPUCompute.Amount, wantJ1CPU) {
		t.Fatalf("backfill aggregate cpu = %+v", bs.Estimate.CPUCompute)
	}
	if bfRep.Items[0].ID != "j1" || bfRep.Items[0].Revision != "r1" || !bfRep.Items[0].UsageKnown {
		t.Fatalf("backfill item 0 = %+v", bfRep.Items[0])
	}
	if bfRep.Items[1].ID != "j2" || bfRep.Items[1].Estimate.CPUCompute.Available || bfRep.Items[1].Revision != "r2" {
		t.Fatalf("backfill item 1 = %+v", bfRep.Items[1])
	}
	if bfRep.Items[2].UsageKnown || bfRep.Items[2].MissingReason != costItemNotExecutedReason ||
		bfRep.Items[2].Estimate.Total.Reason != costItemNotExecutedReason {
		t.Fatalf("backfill item 2 = %+v", bfRep.Items[2])
	}
	if bfRep.Items[3].ID != "missing-job" || bfRep.Items[3].UsageKnown ||
		bfRep.Items[3].MissingReason != costJobRecordMissingReason {
		t.Fatalf("backfill item 3 = %+v", bfRep.Items[3])
	}

	// Same inputs produce byte-identical JSON; measured usage and estimate are
	// distinct fields and arrays are never JSON null.
	bfRep2, err := d.buildCostEstimate(now, client.CostTarget{Kind: client.CostTargetBackfill, ID: "b1"}, in)
	if err != nil {
		t.Fatal(err)
	}
	b1, _ := json.Marshal(bfRep)
	b2, _ := json.Marshal(bfRep2)
	if string(b1) != string(b2) {
		t.Fatalf("backfill cost report not deterministic:\n%s\n%s", b1, b2)
	}
	raw := string(b1)
	for _, want := range []string{`"measuredUsage":`, `"estimate":`, `"assumptions":`, `"defaulted":[]`, `"items":[`} {
		if !strings.Contains(raw, want) {
			t.Fatalf("report JSON missing %s: %s", want, raw)
		}
	}
	for _, bad := range []string{`"items":null`, `"defaulted":null`} {
		if strings.Contains(raw, bad) {
			t.Fatalf("report JSON contains %s: %s", bad, raw)
		}
	}

	// Missing targets are not-found errors.
	if _, err := d.buildCostEstimate(now, client.CostTarget{Kind: client.CostTargetJob, ID: "nope"}, in); !errors.Is(err, errNotFound) {
		t.Fatalf("missing job error = %v", err)
	}
	if _, err := d.buildCostEstimate(now, client.CostTarget{Kind: client.CostTargetBackfill, ID: "nope"}, in); !errors.Is(err, errNotFound) {
		t.Fatalf("missing backfill error = %v", err)
	}
}

func TestCostCompareAPIDeltasAndAvailability(t *testing.T) {
	d := newCostTestFixture(t)
	now := time.Date(2026, 12, 19, 12, 30, 0, 0, time.UTC)
	in := costConfiguredInput()

	wantJ1CPU := 100.0 / 3600 * 0.36
	wantJ1Elec := (20.0*50 + 10.0*100) / 3600 / 1000 * 0.2
	wantJ1Total := wantJ1CPU + wantJ1Elec + 1.0
	wantJ4CPU := 200.0 / 3600 * 0.36
	wantJ4Elec := (20.0*50 + 10.0*200) / 3600 / 1000 * 0.2
	wantJ4Total := wantJ4CPU + wantJ4Elec

	left := client.CostTarget{Kind: client.CostTargetJob, ID: "j1"}
	right := client.CostTarget{Kind: client.CostTargetJob, ID: "j4"}
	rep, err := d.buildCostCompare(now, left, right, in)
	if err != nil {
		t.Fatalf("buildCostCompare: %v", err)
	}
	if rep.SchemaVersion != client.CostSchemaVersion || rep.GeneratedAt != "2026-12-19T12:30:00Z" ||
		rep.Assumptions.Currency != "EUR" || rep.Left.Target != left || rep.Right.Target != right {
		t.Fatalf("compare header = %+v", rep)
	}
	if !rep.Comparison.Total.Available ||
		!costApprox(rep.Comparison.Total.Amount, wantJ4Total-wantJ1Total) ||
		!rep.Comparison.CPUCompute.Available || !costApprox(rep.Comparison.CPUCompute.Amount, wantJ4CPU-wantJ1CPU) ||
		!rep.Comparison.Electricity.Available || !costApprox(rep.Comparison.Electricity.Amount, wantJ4Elec-wantJ1Elec) ||
		!rep.Comparison.GPUCompute.Available || !costApprox(rep.Comparison.GPUCompute.Amount, 0) ||
		!rep.Comparison.Storage.Available || !costApprox(rep.Comparison.Storage.Amount, -1.0) {
		t.Fatalf("comparison = %+v", rep.Comparison)
	}
	if rep.Comparison.Currency != "EUR" {
		t.Fatalf("comparison currency = %q", rep.Comparison.Currency)
	}

	// Incomplete backfill/detail on the right makes the total delta unavailable.
	bf := client.CostTarget{Kind: client.CostTargetBackfill, ID: "b1"}
	repBF, err := d.buildCostCompare(now, left, bf, in)
	if err != nil {
		t.Fatal(err)
	}
	if repBF.Comparison.Total.Available || repBF.Comparison.Total.Reason != "right_unavailable" {
		t.Fatalf("incomplete right delta = %+v", repBF.Comparison.Total)
	}
	// Missing-usage job on the left makes the total delta unavailable.
	repMiss, err := d.buildCostCompare(now, client.CostTarget{Kind: client.CostTargetJob, ID: "j3"}, left, in)
	if err != nil {
		t.Fatal(err)
	}
	if repMiss.Comparison.Total.Available || repMiss.Comparison.Total.Reason != "left_unavailable" {
		t.Fatalf("incomplete left delta = %+v", repMiss.Comparison.Total)
	}
	// Comparing a target with itself is a zero delta.
	repSame, err := d.buildCostCompare(now, left, left, in)
	if err != nil {
		t.Fatal(err)
	}
	if !repSame.Comparison.Total.Available || repSame.Comparison.Total.Amount != 0 {
		t.Fatalf("same target delta = %+v", repSame.Comparison.Total)
	}
}

func TestCostAPIEndpointsAndValidation(t *testing.T) {
	d := newCostTestFixture(t)
	mux := http.NewServeMux()
	d.registerCostRoutes(mux)
	h := d.auditHTTP(mux)

	q := url.Values{}
	q.Set("target", "job:j1")
	q.Set("currency", "EUR")
	q.Set("electricityPerKWh", "0.2")
	q.Set("cpuHour", "0.36")
	q.Set("gpuHour", "1.8")
	q.Set("storageGBMonth", "1")
	q.Set("wattsPerCPU", "10")
	q.Set("wattsPerGPU", "100")
	q.Set("baseWatts", "20")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/cost/estimate?"+q.Encode(), nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("estimate endpoint = %d %s", rec.Code, rec.Body.String())
	}
	var rep client.CostEstimateReport
	if err := json.Unmarshal(rec.Body.Bytes(), &rep); err != nil {
		t.Fatal(err)
	}
	if rep.SchemaVersion != client.CostSchemaVersion || rep.Target.ID != "j1" ||
		rep.Assumptions.Currency != "EUR" || rep.Assumptions.CPUHour != 0.36 ||
		rep.Assumptions.Source != client.CostAssumptionSourceConfigured ||
		!rep.Summary.Complete || len(rep.Items) != 1 {
		t.Fatalf("endpoint estimate = %+v", rep)
	}

	// Default assumptions are recorded as such.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/cost/estimate?target=backfill:b1", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("default estimate endpoint = %d %s", rec.Code, rec.Body.String())
	}
	var def client.CostEstimateReport
	if err := json.Unmarshal(rec.Body.Bytes(), &def); err != nil {
		t.Fatal(err)
	}
	if def.Assumptions.Currency != client.DefaultCostCurrency ||
		def.Assumptions.Source != client.CostAssumptionSourceDefault ||
		len(def.Assumptions.Defaulted) != 8 || def.ItemsCount != 4 || def.Summary.Complete {
		t.Fatalf("default endpoint report = %+v", def)
	}

	// Compare endpoint shares assumptions across both sides.
	cq := url.Values{}
	cq.Set("left", "job:j1")
	cq.Set("right", "job:j4")
	cq.Set("cpuHour", "0.36")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/cost/compare?"+cq.Encode(), nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("compare endpoint = %d %s", rec.Code, rec.Body.String())
	}
	var cmp client.CostCompareReport
	if err := json.Unmarshal(rec.Body.Bytes(), &cmp); err != nil {
		t.Fatal(err)
	}
	if cmp.SchemaVersion != client.CostSchemaVersion || cmp.Left.Target.ID != "j1" || cmp.Right.Target.ID != "j4" ||
		cmp.Assumptions.CPUHour != 0.36 || cmp.Assumptions.Source != client.CostAssumptionSourceMixed ||
		len(cmp.Left.Assumptions.Defaulted) != 7 || len(cmp.Right.Assumptions.Defaulted) != 7 ||
		!cmp.Comparison.Total.Available {
		t.Fatalf("endpoint compare = %+v", cmp)
	}

	// Validation errors are 400 with descriptive messages and no panic.
	badQueries := []string{
		"/api/v1/cost/estimate",
		"/api/v1/cost/estimate?target=pipeline:p1",
		"/api/v1/cost/estimate?target=job:j1&cpuHour=-1",
		"/api/v1/cost/estimate?target=job:j1&cpuHour=abc",
		"/api/v1/cost/estimate?target=job:j1&electricityPerKWh=NaN",
		"/api/v1/cost/estimate?target=job:j1&currency=",
		"/api/v1/cost/compare?left=job:j1&right=pipeline:p1",
		"/api/v1/cost/compare?left=job:j1",
		"/api/v1/cost/compare?left=job:j1&right=job:j4&baseWatts=-2",
	}
	for _, path := range badQueries {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("%s status = %d %s", path, rec.Code, rec.Body.String())
		}
		var body struct {
			Error string `json:"error"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || body.Error == "" {
			t.Fatalf("%s body = %q err=%v", path, rec.Body.String(), err)
		}
	}

	// Missing targets are 404.
	for _, path := range []string{
		"/api/v1/cost/estimate?target=job:nope",
		"/api/v1/cost/estimate?target=backfill:nope",
		"/api/v1/cost/compare?left=job:j1&right=backfill:nope",
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusNotFound {
			t.Fatalf("%s status = %d %s", path, rec.Code, rec.Body.String())
		}
	}
}

func TestCostReportsRedactSensitiveMetadata(t *testing.T) {
	d := newCostTestFixture(t)
	d.auth = authConfig{User: "ops", Password: "s3cr3t-auth-pass"}
	d.workerToken = "worker-token-sentinel-42"
	now := time.Date(2026, 12, 19, 12, 30, 0, 0, time.UTC)

	bf := client.BackfillRecord{
		SchemaVersion: client.BackfillSchemaVersion, ID: "b2", State: client.BackfillStateSucceeded,
		Repo: "src", Branches: []string{"master"}, MaxConcurrency: 1,
		DestinationBranch: "backfill", FailurePolicy: "continue", InputPolicy: "original",
		CreatedAt: "2026-12-19T10:00:00Z", StartedAt: "2026-12-19T10:00:00Z", FinishedAt: "2026-12-19T11:00:00Z",
		Items: []client.BackfillItem{
			{
				Pipeline: "pipeline-token=pipesecret-700", Revision: "rev-password=revsecret-800",
				Branch: "https://deploy:branchpass-801@git.example/repo", DestinationBranch: "backfill",
				State: client.BackfillItemSuccess, JobID: "j1", Provenance: []string{},
			},
			{
				Pipeline: "p-s3cr3t-auth-pass", Revision: "rev", Branch: "branch-worker-token-sentinel-42",
				DestinationBranch: "backfill", State: client.BackfillItemPending, Provenance: []string{},
			},
			{
				Pipeline: "p2", Revision: "r2", Branch: "main", DestinationBranch: "backfill",
				State: client.BackfillItemFailure, JobID: "missing-password=jobsecret-900", Provenance: []string{},
			},
		},
		Warnings: []string{},
	}
	if err := d.saveBackfill(&bf); err != nil {
		t.Fatal(err)
	}
	currency := "EUR-token=cursecret-1000"
	in := costConfiguredInput()
	in.Currency = &currency
	target := client.CostTarget{Kind: client.CostTargetBackfill, ID: "b2"}

	rep, err := d.buildCostEstimate(now, target, in)
	if err != nil {
		t.Fatalf("buildCostEstimate: %v", err)
	}
	if rep.ItemsCount != 3 || rep.ItemsReturned != 3 || len(rep.Items) != 3 {
		t.Fatalf("items = %+v", rep)
	}
	if rep.Assumptions.Currency != "EUR-token=[REDACTED]" ||
		rep.Assumptions.Source != client.CostAssumptionSourceConfigured {
		t.Fatalf("assumptions = %+v", rep.Assumptions)
	}
	it0, it1, it2 := rep.Items[0], rep.Items[1], rep.Items[2]
	if it0.Pipeline != "pipeline-token=[REDACTED]" || it0.Revision != "rev-password=[REDACTED]" ||
		it0.Branch != "https://[REDACTED]@git.example/repo" || it0.ID != "j1" {
		t.Fatalf("item0 redaction = %+v", it0)
	}
	if it1.Pipeline != "p-[REDACTED]" || it1.Branch != "branch-[REDACTED]" || it1.MissingReason != costItemNotExecutedReason {
		t.Fatalf("item1 redaction = %+v", it1)
	}
	if it2.ID != "missing-password=[REDACTED]" || it2.JobID != "missing-password=[REDACTED]" ||
		it2.MissingReason != costJobRecordMissingReason {
		t.Fatalf("item2 redaction = %+v", it2)
	}
	// Redaction does not alter measured usage or the estimate arithmetic.
	wantJ1CPU := 100.0 / 3600 * 0.36
	if it0.MeasuredUsage.CPUSeconds != 100 || !it0.Estimate.Total.Available ||
		!costApprox(it0.Estimate.CPUCompute.Amount, wantJ1CPU) {
		t.Fatalf("item0 numbers = %+v", it0)
	}

	raw, err := json.Marshal(rep)
	if err != nil {
		t.Fatal(err)
	}
	for _, sentinel := range []string{
		"pipesecret-700", "revsecret-800", "branchpass-801", "jobsecret-900",
		"cursecret-1000", "s3cr3t-auth-pass", "worker-token-sentinel-42",
	} {
		if strings.Contains(string(raw), sentinel) {
			t.Fatalf("cost report leaked %q: %s", sentinel, raw)
		}
	}
	if !strings.Contains(string(raw), "[REDACTED]") {
		t.Fatalf("cost report did not mark redaction: %s", raw)
	}

	// Stored backfill record is not rewritten by report rendering.
	stored, err := d.inspectBackfill("b2")
	if err != nil {
		t.Fatal(err)
	}
	if stored.Items[0].Pipeline != "pipeline-token=pipesecret-700" ||
		stored.Items[0].Branch != "https://deploy:branchpass-801@git.example/repo" {
		t.Fatalf("stored backfill mutated: %+v", stored.Items[0])
	}

	// Compare reports inherit redaction on both sides and shared currency.
	cmp, err := d.buildCostCompare(now,
		client.CostTarget{Kind: client.CostTargetJob, ID: "j1"}, target, in)
	if err != nil {
		t.Fatal(err)
	}
	if cmp.Assumptions.Currency != "EUR-token=[REDACTED]" ||
		cmp.Comparison.Currency != "EUR-token=[REDACTED]" ||
		cmp.Right.Items[0].Pipeline != "pipeline-token=[REDACTED]" ||
		cmp.Right.Items[0].Branch != "https://[REDACTED]@git.example/repo" {
		t.Fatalf("compare redaction = %+v", cmp)
	}
	rawCmp, _ := json.Marshal(cmp)
	if strings.Contains(string(rawCmp), "pipesecret-700") || strings.Contains(string(rawCmp), "cursecret-1000") {
		t.Fatalf("compare leaked sentinel: %s", rawCmp)
	}

	// The HTTP endpoint returns the same redacted estimate.
	mux := http.NewServeMux()
	d.registerCostRoutes(mux)
	h := d.auditHTTP(mux)
	q := url.Values{}
	q.Set("target", "backfill:b2")
	q.Set("currency", currency)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/cost/estimate?"+q.Encode(), nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("cost redaction endpoint = %d %s", rec.Code, rec.Body.String())
	}
	for _, sentinel := range []string{"pipesecret-700", "revsecret-800", "branchpass-801", "cursecret-1000"} {
		if strings.Contains(rec.Body.String(), sentinel) {
			t.Fatalf("cost endpoint leaked %q: %s", sentinel, rec.Body.String())
		}
	}
	if !strings.Contains(rec.Body.String(), "[REDACTED]") {
		t.Fatalf("cost endpoint did not redact: %s", rec.Body.String())
	}
}

func TestEstimateUsageCostUnitsAndUnknownGPU(t *testing.T) {
	a, err := client.ResolveCostAssumptions(client.CostAssumptionsInput{})
	if err != nil {
		t.Fatal(err)
	}
	u := &client.JobUsage{
		CPU: client.UsageCPU{Seconds: new(3600.0), Measured: true},
		GPU: client.UsageGPU{
			GPURequestPerDatum: 1, Devices: 1, Seconds: 3600, Measured: true,
		},
		ExecutionSeconds:        3600,
		IncrementalStorageBytes: 1_000_000_000,
	}
	b := estimateUsageCost(u, a)
	wantCPU := 0.10     // 3600 s = 1 CPU-hour at the 0.10/h default
	wantGPU := 0.50     // 3600 allocated s = 1 GPU-hour at the 0.50/h default
	wantElec := 0.05625 // (50+25+300)*3600/3_600_000 kWh * 0.15/kWh
	wantStorage := 0.02 // 1e9 bytes = 1 GB-month at 0.02
	if !b.CPUCompute.Available || !costApprox(b.CPUCompute.Amount, wantCPU) {
		t.Fatalf("cpu compute = %+v, want %v", b.CPUCompute, wantCPU)
	}
	if !b.GPUCompute.Available || !costApprox(b.GPUCompute.Amount, wantGPU) ||
		b.GPUCompute.Basis != "allocated_gpu_wall_seconds" {
		t.Fatalf("gpu compute = %+v, want %v", b.GPUCompute, wantGPU)
	}
	if !b.Electricity.Available || !costApprox(b.Electricity.Amount, wantElec) {
		t.Fatalf("electricity = %+v, want %v", b.Electricity, wantElec)
	}
	if !b.Storage.Available || !costApprox(b.Storage.Amount, wantStorage) ||
		b.Storage.Basis != "measured_incremental_storage_bytes" {
		t.Fatalf("storage = %+v, want %v", b.Storage, wantStorage)
	}
	if !b.Total.Available || !costApprox(b.Total.Amount, wantCPU+wantGPU+wantElec+wantStorage) {
		t.Fatalf("total = %+v", b.Total)
	}

	// Allocated GPU seconds exist but are unmeasured: GPU compute, electricity,
	// and total are explicitly unavailable; measured CPU/storage remain visible.
	uUnknownGPU := *u
	uUnknownGPU.GPU = client.UsageGPU{GPURequestPerDatum: 1, Devices: 1, Measured: false}
	bu := estimateUsageCost(&uUnknownGPU, a)
	if !bu.CPUCompute.Available || bu.GPUCompute.Available ||
		bu.GPUCompute.Reason != "gpu_seconds_unavailable" ||
		bu.Electricity.Available || bu.Electricity.Reason != "gpu_seconds_unavailable" ||
		!bu.Storage.Available || bu.Total.Available || bu.Total.Reason != "incomplete_estimate" {
		t.Fatalf("unknown gpu breakdown = %+v", bu)
	}
	mu := measuredUsageFromJob(&uUnknownGPU)
	if mu.UsageJobs != 1 || mu.CPUKnownJobs != 1 || mu.CPUSeconds != 3600 ||
		mu.GPUAllocatedJobs != 0 || mu.GPUSeconds != 0 {
		t.Fatalf("unknown gpu measured usage = %+v", mu)
	}

	// Both CPU and GPU unknown make electricity unavailable with the combined
	// reason; CPU compute is unavailable too.
	uBothUnknown := uUnknownGPU
	uBothUnknown.CPU = client.UsageCPU{Measured: false}
	bb := estimateUsageCost(&uBothUnknown, a)
	if bb.CPUCompute.Available || bb.Electricity.Available ||
		bb.Electricity.Reason != "cpu_and_gpu_seconds_unavailable" ||
		!bb.Storage.Available || bb.Total.Available {
		t.Fatalf("both unknown breakdown = %+v", bb)
	}
}

func TestCostBackfillEstimateBoundedItemsAndBlank(t *testing.T) {
	d := newUsageReportDaemon(t)
	now := time.Date(2026, 12, 19, 12, 30, 0, 0, time.UTC)

	// An empty backfill estimate reports an explicit unavailable total, never a
	// fabricated zero or complete estimate.
	blank := client.BackfillRecord{
		SchemaVersion: client.BackfillSchemaVersion, ID: "empty", State: client.BackfillStateSucceeded,
		Repo: "src", Branches: []string{"master"}, MaxConcurrency: 1,
		DestinationBranch: "backfill", FailurePolicy: "continue", InputPolicy: "original",
		CreatedAt: "2026-12-19T10:00:00Z", Items: []client.BackfillItem{}, Warnings: []string{},
	}
	if err := d.saveBackfill(&blank); err != nil {
		t.Fatal(err)
	}
	emptyRep, err := d.buildCostEstimate(now, client.CostTarget{Kind: client.CostTargetBackfill, ID: "empty"}, client.CostAssumptionsInput{})
	if err != nil {
		t.Fatal(err)
	}
	if emptyRep.ItemsCount != 0 || emptyRep.ItemsReturned != 0 || emptyRep.Items == nil ||
		len(emptyRep.Items) != 0 || emptyRep.Truncated || emptyRep.Summary.Complete ||
		emptyRep.Summary.Estimate.Total.Available ||
		emptyRep.Summary.Estimate.Total.Reason != "no_items" {
		t.Fatalf("empty backfill report = %+v", emptyRep)
	}

	// The per-item row list is bounded; summary counts still cover every item.
	total := costReportMaxItems + 2
	items := make([]client.BackfillItem, 0, total)
	for i := range total {
		items = append(items, client.BackfillItem{
			Pipeline: "p", Revision: fmt.Sprintf("r-%04d", i), Branch: "master",
			DestinationBranch: "backfill", State: client.BackfillItemPending, Provenance: []string{},
		})
	}
	bounded := client.BackfillRecord{
		SchemaVersion: client.BackfillSchemaVersion, ID: "bounded", State: client.BackfillStatePending,
		Repo: "src", Branches: []string{"master"}, MaxConcurrency: 1,
		DestinationBranch: "backfill", FailurePolicy: "continue", InputPolicy: "original",
		CreatedAt: "2026-12-19T10:00:00Z", Items: items, Warnings: []string{},
	}
	if err := d.saveBackfill(&bounded); err != nil {
		t.Fatal(err)
	}
	rep, err := d.buildCostEstimate(now, client.CostTarget{Kind: client.CostTargetBackfill, ID: "bounded"}, client.CostAssumptionsInput{})
	if err != nil {
		t.Fatal(err)
	}
	if rep.ItemsCount != total || rep.ItemsReturned != costReportMaxItems ||
		len(rep.Items) != costReportMaxItems || !rep.Truncated ||
		rep.Summary.NotExecutedItems != total || rep.Summary.Complete {
		t.Fatalf("bounded backfill report = count:%d returned:%d len:%d truncated:%t summary:%+v",
			rep.ItemsCount, rep.ItemsReturned, len(rep.Items), rep.Truncated, rep.Summary)
	}
	if rep.Items[0].Revision != "r-0000" || rep.Items[costReportMaxItems-1].Revision != fmt.Sprintf("r-%04d", costReportMaxItems-1) {
		t.Fatalf("bounded item ordering = first %q last %q",
			rep.Items[0].Revision, rep.Items[costReportMaxItems-1].Revision)
	}
}

func TestCostBackfillEstimatePropagatesJobRecordError(t *testing.T) {
	d := newCostTestFixture(t)
	now := time.Date(2026, 12, 19, 12, 30, 0, 0, time.UTC)
	if err := os.WriteFile(filepath.Join(d.jobDir("j1"), "job.json"), []byte("{"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := d.buildCostEstimate(now, client.CostTarget{Kind: client.CostTargetBackfill, ID: "b1"}, costConfiguredInput())
	if err == nil || !strings.Contains(err.Error(), "j1") {
		t.Fatalf("corrupt job record error = %v", err)
	}
}
