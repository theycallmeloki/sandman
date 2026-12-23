package main

import (
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"

	"sandman/client"
	"sandman/internal/quality"
)

// TestPromotionPlanHelperParity pins the observable outputs of the helpers
// split out of api_promote_plan.go to golden values.
func TestPromotionPlanHelperParity(t *testing.T) {
	// Datum counts derive totals from distinct IDs and fall back to outcome
	// classification when aggregate counters are empty.
	rec := &jobRec{
		DatumIDs:     []string{"d1", "d2", "d1", ""},
		DatumStates:  map[string]string{"d2": stateRecovered, "d3": stateFailure},
		DatumResults: map[string]datumState{"d4": {Outcome: stateSuccess}, "d5": {Outcome: stateSkipped}},
	}
	if got := promotionDatumCounts(rec); got != (client.PromotionDatumCounts{Processed: 1, Recovered: 1, Failed: 1, Skipped: 1, Total: 5}) {
		t.Fatalf("datum counts = %+v", got)
	}
	if promotionProducerPartialOutput(nil) || promotionProducerPartialOutput(&jobRec{OutputCommit: "c"}) {
		t.Fatal("non-failed/nil producer unexpectedly partial")
	}
	partial := &jobRec{OutputCommit: "c", State: stateFailure, DatumIDs: []string{"d1", "d2"}, DatumStates: map[string]string{"d1": stateSuccess, "d2": stateFailure}}
	if !promotionProducerPartialOutput(partial) {
		t.Fatal("failed producer with processed and failed datums should be partial")
	}
	if promotionProducerPartialOutput(&jobRec{OutputCommit: "c", State: stateFailure, DatumStates: map[string]string{"d1": stateFailure}}) {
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
	clientContract := promotionQualityContract(contract)
	if clientContract == nil || clientContract.DatasetContract == nil || clientContract.DatasetContract.Name != "orders" ||
		clientContract.DatasetContract.ReportPath != "reports/dataset.json" || clientContract.DatasetContract.Findings != 2 {
		t.Fatalf("client quality contract = %+v", clientContract)
	}
	if roundTrip := promotionQualityContractToQualityContract(clientContract); roundTrip == nil ||
		roundTrip.JobID != contract.JobID || roundTrip.ExecutionIdentityKey != contract.ExecutionIdentityKey ||
		roundTrip.ReportHash != contract.ReportHash {
		t.Fatalf("round-tripped quality contract = %+v", roundTrip)
	}
	if promotionQualityContract(nil) != nil || promotionQualityContractToQualityContract(nil) != nil || qualityDatasetContractClient(nil) != nil {
		t.Fatal("nil quality contract projection must stay nil")
	}

	// Diff: sorted paths, exact byte totals, counts, and truncation.
	base := map[string]promotionFile{
		"keep.txt": {hash: "h-keep", size: 4},
		"mod.txt":  {hash: "h-old", size: 3},
		"del.txt":  {hash: "h-del", size: 5},
	}
	head := map[string]promotionFile{
		"keep.txt":   {hash: "h-keep", size: 4},
		"mod.txt":    {hash: "h-new", size: 7},
		"add.txt":    {hash: "h-add", size: 6},
		"append.txt": {hash: "h-app", size: 2},
	}
	diff := promotionBuildDiff(base, head, "base-rev", "head-rev", 3)
	if diff.BaseRevision != "base-rev" || diff.HeadRevision != "head-rev" ||
		diff.BaseBytes != 12 || diff.HeadBytes != 19 || diff.DeltaBytes != 7 ||
		diff.Counts != (client.PromotionDiffCounts{Added: 2, Modified: 1, Deleted: 1}) ||
		diff.TotalChanges != 4 || !diff.Truncated || len(diff.Files) != 3 {
		t.Fatalf("diff = %+v", diff)
	}
	if diff.Files[0].Path != "add.txt" || diff.Files[1].Path != "append.txt" || diff.Files[2].Path != "del.txt" {
		t.Fatalf("diff file order = %+v", diff.Files)
	}

	// Watch extraction, matching, dedup, and entry reasons.
	sizeInput := &client.Input{Repo: "data", Glob: "*", Branch: "accum", Trigger: &client.Trigger{SizeBytes: 10, Branch: "production"}}
	w := promotionPipelineWatches(sizeInput)
	if len(w) != 2 || w[0] != (promotionWatch{key: "data", repo: "data", branch: "accum", sizeTrigger: false}) ||
		w[1] != (promotionWatch{key: "data", repo: "data", branch: "production", sizeTrigger: true}) {
		t.Fatalf("pipeline watches = %+v", w)
	}
	directSize := promotionPipelineWatches(&client.Input{Repo: "data", Glob: "*", Branch: "production", Trigger: &client.Trigger{SizeBytes: 10, Branch: "production"}})
	if len(directSize) != 1 || !directSize[0].sizeTrigger || directSize[0].branch != "production" {
		t.Fatalf("direct size watch = %+v", directSize)
	}
	watches := []promotionWatch{
		{key: "b", repo: "data", branch: "production"},
		{key: "a", repo: "data", branch: "production"},
		{key: "a", repo: "data", branch: "production"},
		{key: "c", repo: "other", branch: "production"},
	}
	if got := promotionMatchWatches(watches, "data", "production"); len(got) != 3 {
		t.Fatalf("matched watches = %+v", got)
	}
	if got := promotionUniqueKeys(watches); !reflect.DeepEqual(got, []string{"a", "b", "c"}) {
		t.Fatalf("unique watch keys = %v", got)
	}
	if ok, reason := promotionEntryReason(client.PipelineInfo{Stopped: true}, watches); ok || reason != "pipeline is stopped" {
		t.Fatalf("stopped entry = %v %q", ok, reason)
	}
	if ok, reason := promotionEntryReason(client.PipelineInfo{State: stateFailure}, watches); ok || reason != "pipeline is not running (state: failure)" {
		t.Fatalf("failed entry = %v %q", ok, reason)
	}
	if ok, reason := promotionEntryReason(client.PipelineInfo{Service: &client.Service{}}, watches); ok || reason != "service pipeline does not trigger per commit" {
		t.Fatalf("service entry = %v %q", ok, reason)
	}
	if ok, reason := promotionEntryReason(client.PipelineInfo{}, directSize); ok ||
		reason != "size-trigger input accumulates bytes and only creates a job when a threshold unit fires" {
		t.Fatalf("size entry = %v %q", ok, reason)
	}
	if ok, reason := promotionEntryReason(client.PipelineInfo{State: stateRunning}, watches); !ok || reason != "" {
		t.Fatalf("running entry = %v %q", ok, reason)
	}

	// Deterministic normalization order and dedup.
	gaps := promotionNormalizeGaps([]client.PromotionGap{
		{Item: "b", ID: "2", Reason: "r"},
		{Item: "a", ID: "1", Pipeline: "p", Reason: "r"},
		{Item: "a", ID: "1", Pipeline: "p", Reason: "r"},
	})
	if !reflect.DeepEqual(gaps, []client.PromotionGap{
		{Item: "a", ID: "1", Pipeline: "p", Reason: "r"},
		{Item: "b", ID: "2", Reason: "r"},
	}) {
		t.Fatalf("normalized gaps = %+v", gaps)
	}
	blocking := promotionNormalizeBlocking([]client.PromotionBlocking{
		{Code: "z", Message: "m", CheckIDs: []string{"b", "a"}, Reasons: []string{"r2", "r1"}},
		{Code: "a", Message: "m2"},
	})
	if !reflect.DeepEqual(blocking, []client.PromotionBlocking{
		{Code: "a", Message: "m2"},
		{Code: "z", Message: "m", CheckIDs: []string{"a", "b"}, Reasons: []string{"r1", "r2"}},
	}) {
		t.Fatalf("normalized blocking = %+v", blocking)
	}
	if got := promotionNormalizeStrings([]string{"b", "", "a", "b"}); !reflect.DeepEqual(got, []string{"a", "b"}) {
		t.Fatalf("normalized strings = %v", got)
	}
	if promotionBoundReason("  ") != "" || promotionBoundReason(" short ") != "short" {
		t.Fatal("bound reason trimming changed")
	}
	long := promotionBoundReason(strings.Repeat("a", 255) + strings.Repeat("é", 200))
	if !strings.HasSuffix(long, "...") || !utf8.ValidString(long) || len(long) != 511+3 {
		t.Fatalf("bound reason bytes=%d valid=%t suffix=%q", len(long), utf8.ValidString(long), long[len(long)-3:])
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
