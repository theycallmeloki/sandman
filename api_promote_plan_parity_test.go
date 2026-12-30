package main

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"sandman/client"
	jobrecord "sandman/internal/jobs/record"
	"sandman/internal/quality"
)

// TestPromotionPlanHelperParity checks datum counts and quality evidence.
func TestPromotionPlanHelperParity(t *testing.T) {
	// Datum counts derive totals from distinct IDs and fall back to outcome
	// classification when aggregate counters are empty.
	rec := &jobRec{
		DatumIDs:     []string{"d1", "d2", "d1", ""},
		DatumStates:  map[string]string{"d2": stateRecovered, "d3": stateFailure},
		DatumResults: map[string]datumState{"d4": {Outcome: stateSuccess}, "d5": {Outcome: stateSkipped}},
	}
	if got := jobrecord.PromotionDatumCounts(rec); got != (client.PromotionDatumCounts{Processed: 1, Recovered: 1, Failed: 1, Skipped: 1, Total: 5}) {
		t.Fatalf("datum counts = %+v", got)
	}
	if jobrecord.PartialOutput(nil) || jobrecord.PartialOutput(&jobRec{OutputCommit: "c"}) {
		t.Fatal("non-failed/nil producer unexpectedly partial")
	}
	partial := &jobRec{OutputCommit: "c", State: stateFailure, DatumIDs: []string{"d1", "d2"}, DatumStates: map[string]string{"d1": stateSuccess, "d2": stateFailure}}
	if !jobrecord.PartialOutput(partial) {
		t.Fatal("failed producer with processed and failed datums should be partial")
	}
	if jobrecord.PartialOutput(&jobRec{OutputCommit: "c", State: stateFailure, DatumStates: map[string]string{"d1": stateFailure}}) {
		t.Fatal("failed-only producer must not be partial")
	}

	// Quality contract projections preserve every carried field.
	contract := &quality.Contract{
		SchemaVersion: 1, Required: true, PolicyHash: "policy", ReportHash: "report",
		Outcome: "passed", JobID: "job", Pipeline: "pipe", PipelineVersion: 2,
		SpecCommit: "spec", OutputCommit: "out", ExecutionPlanHash: "plan",
		ExecutionIdentityKey: "identity",
		DatasetContract: &quality.DatasetContractEvidence{
			Name: "orders", Version: 3, Hash: "contract-hash", BindingSource: "pipeline",
			Enforcement: "require", Outcome: "passed", EvaluationID: "eval",
			ReportPath: "reports/dataset.json", Findings: 2,
		},
	}
	clientContract := quality.ToPromotionContract(contract)
	if clientContract == nil || clientContract.DatasetContract == nil || clientContract.DatasetContract.Name != "orders" ||
		clientContract.DatasetContract.ReportPath != "reports/dataset.json" || clientContract.DatasetContract.Findings != 2 {
		t.Fatalf("client quality contract = %+v", clientContract)
	}
	if roundTrip := quality.FromPromotionContract(clientContract); roundTrip == nil ||
		roundTrip.JobID != contract.JobID || roundTrip.ExecutionIdentityKey != contract.ExecutionIdentityKey ||
		roundTrip.ReportHash != contract.ReportHash {
		t.Fatalf("round-tripped quality contract = %+v", roundTrip)
	}
	if quality.ToPromotionContract(nil) != nil || quality.FromPromotionContract(nil) != nil || quality.ToDatasetContract(nil) != nil {
		t.Fatal("nil quality contract projection must stay nil")
	}

}

// TestPromotionPlanDecisionGolden pins the assembled decision surface —
// blocking, warnings, validation check ordering/reasons, downstream impact,
// and delivery preview — for a representative promotion plan.
func TestPromotionPlanDecisionGolden(t *testing.T) {
	d := newExplainTestDaemon(t)
	base := promotionTestCommit(t, d, "data", "master", promotionCommitOpts{Writes: map[string]string{"base.txt": "base"}})
	promotionTestBranch(t, d, "data", "production", base.ID)
	promotionTestBranch(t, d, "data", "staging", base.ID)
	source := promotionTestCommit(t, d, "data", "staging", promotionCommitOpts{Writes: map[string]string{"out.txt": "output"}})

	job := promotionTestJobRec("job-train", "train", source.ID, "manifest-train", source.Provenance)
	promotionTestWriteJob(t, d, job)
	if err := quality.SaveReport(d.jobDir(job.ID), quality.Report{
		SchemaVersion: quality.SchemaVersion, JobID: job.ID, Pipeline: job.Pipeline,
		OutputCommit: source.ID, Passed: true,
		Checks: []quality.CheckResult{{
			Name: "requiredPaths", Type: quality.TypeBuiltin, Status: quality.StatusPassed,
			Passed: true, Reason: "all required paths present",
		}},
	}); err != nil {
		t.Fatalf("save quality report: %v", err)
	}
	promotionTestPipeline(t, d, "serve", &client.Input{Repo: "data", Glob: "*", Branch: "production"}, "master", stateRunning, false, false)
	promotionTestPipeline(t, d, "report", &client.Input{Repo: "serve", Glob: "*", Branch: "master"}, "master", stateRunning, false, false)
	promotionTestPipeline(t, d, "paused", &client.Input{Repo: "data", Glob: "*", Branch: "production"}, "master", statePaused, true, false)
	promotionTestPipeline(t, d, "sizer", &client.Input{Repo: "data", Glob: "*", Branch: "sizer-0", Trigger: &client.Trigger{SizeBytes: 100, Branch: "production"}}, "master", stateRunning, false, false)
	promotionTestPipeline(t, d, "other", &client.Input{Repo: "data", Glob: "*", Branch: "staging"}, "master", stateRunning, false, false)
	open := promotionTestCommitOpen(t, d, "data", "production")

	h := promotionTestHandler(d)
	code, raw := promotionTestPostPlan(t, h, client.PromotionPlanRequest{Source: "data@staging", Destination: "data@production"})
	if code != http.StatusOK {
		t.Fatalf("plan status = %d body=%s", code, raw)
	}
	plan := promotionTestDecodePlan(t, raw)

	type checkGolden struct {
		ID, Kind, Pipeline, Status, Reason, State, QualityState, CheckID string
	}
	type downstreamGolden struct {
		Pipeline, Role string
		Hop            int
		WillTrigger    bool
		Reason         string
		InputKeys      []string
		EstimatedJobs  int
	}
	projection := struct {
		Applyable  bool
		NoChanges  bool
		Blocking   []client.PromotionBlocking
		Warnings   []string
		Checks     []checkGolden
		Downstream []downstreamGolden
		Summary    client.PromotionDownstreamSummary
		Delivery   struct {
			Action        string
			Notify        bool
			Existing      bool
			ExistingState string
			Reason        string
		}
	}{
		Applyable: plan.Applyable,
		NoChanges: plan.NoChanges,
		Blocking:  plan.Blocking,
		Warnings:  plan.Warnings,
		Summary:   plan.DownstreamSummary,
	}
	for _, c := range plan.Validation.Checks {
		projection.Checks = append(projection.Checks, checkGolden{
			ID: c.ID, Kind: c.Kind, Pipeline: c.Pipeline, Status: c.Status, Reason: c.Reason,
			State: c.Evidence.State, QualityState: c.Evidence.QualityState, CheckID: c.Evidence.CheckID,
		})
	}
	for _, e := range plan.Downstream {
		projection.Downstream = append(projection.Downstream, downstreamGolden{
			Pipeline: e.Pipeline, Role: e.Role, Hop: e.Hop, WillTrigger: e.WillTrigger,
			Reason: e.Reason, InputKeys: e.InputKeys, EstimatedJobs: e.EstimatedJobs,
		})
	}
	projection.Delivery.Action = plan.Delivery.Action
	projection.Delivery.Notify = plan.Delivery.Notify
	projection.Delivery.Existing = plan.Delivery.Existing
	projection.Delivery.ExistingState = plan.Delivery.ExistingState
	projection.Delivery.Reason = plan.Delivery.Reason

	encoded, err := json.Marshal(projection)
	if err != nil {
		t.Fatal(err)
	}
	gotJSON := strings.ReplaceAll(string(encoded), open.ID, "<open>")
	gotJSON = strings.ReplaceAll(gotJSON, source.ID, "<source>")
	gotJSON = strings.ReplaceAll(gotJSON, base.ID, "<base>")
	const wantJSON = `{"Applyable":true,"NoChanges":false,"Blocking":[],"Warnings":["destination branch has 1 open commit(s): <open>; finishing them after expansion requires rebase"],"Checks":[{"ID":"requiredPaths","Kind":"quality","Pipeline":"train","Status":"passed","Reason":"all required paths present","State":"passed","QualityState":"passed","CheckID":"requiredPaths"}],"Downstream":[{"Pipeline":"paused","Role":"direct","Hop":0,"WillTrigger":false,"Reason":"pipeline is stopped","InputKeys":["data"],"EstimatedJobs":0},{"Pipeline":"serve","Role":"direct","Hop":0,"WillTrigger":true,"Reason":"","InputKeys":["data"],"EstimatedJobs":1},{"Pipeline":"sizer","Role":"direct","Hop":0,"WillTrigger":false,"Reason":"size-trigger input accumulates bytes and only creates a job when a threshold unit fires","InputKeys":["data"],"EstimatedJobs":0},{"Pipeline":"report","Role":"downstream","Hop":1,"WillTrigger":true,"Reason":"","InputKeys":[],"EstimatedJobs":1}],"Summary":{"direct":3,"downstream":1,"willTrigger":2,"estimatedJobs":2},"Delivery":{"Action":"create","Notify":true,"Existing":false,"ExistingState":"","Reason":""}}`
	if gotJSON != wantJSON {
		t.Fatalf("promotion plan decision golden mismatch\ngot:  %s\nwant: %s", gotJSON, wantJSON)
	}
}
