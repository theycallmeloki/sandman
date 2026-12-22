package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"sandman/client"
)

func comparisonHasGap(gaps []client.DatasetGap, code string) bool {
	for _, g := range gaps {
		if g.Code == code {
			return true
		}
	}
	return false
}

func comparisonHasReason(reasons []client.RevisionComparisonReason, code string) bool {
	for _, r := range reasons {
		if r.Code == code {
			return true
		}
	}
	return false
}

func comparisonHasEvidence(evidence []client.RevisionComparisonEvidence, kind, id string) bool {
	for _, e := range evidence {
		if e.Kind == kind && e.ID == id {
			return true
		}
	}
	return false
}

// Producer-list truncation is a list truncation: the inputs, pipeline, and
// quality answers must report truncated=true alongside their explicit gaps,
// and the top-level document must inherit truncation. jobsLimit bounds those
// producer lists and impact jobs, not cost aggregation.
func TestRevisionCompareProducerTruncationIsExplicit(t *testing.T) {
	d := newExplainTestDaemon(t)
	h := d.apiHandler()
	raw1 := promotionTestCommit(t, d, "raw", "master", promotionCommitOpts{Writes: map[string]string{"in.txt": "one"}})
	raw2 := promotionTestCommit(t, d, "raw", "master", promotionCommitOpts{Writes: map[string]string{"in.txt": "two"}})
	baseCommit := promotionTestCommit(t, d, "data", "master", promotionCommitOpts{Writes: map[string]string{"t.csv": "id\n1\n"}})
	headCommit := promotionTestCommit(t, d, "data", "master", promotionCommitOpts{Writes: map[string]string{"t.csv": "id\n1\n2\n"}})
	comparisonArchiveVersion(t, d, "data", 2)
	comparisonArchiveVersion(t, d, "data", 3)
	comparisonArchiveVersion(t, d, "data", 1)

	baseJob := comparisonJob(t, d, "job-trunc-base", "data", baseCommit.ID, "manifest-trunc-base", raw1.ID, 2,
		comparisonUsage(1, 10), client.QualityStatePassed)
	comparisonSaveQualityReport(t, d, baseJob, true)
	comparisonPersistAssessment(t, d, baseJob, stateSuccess)

	headJobA := comparisonJob(t, d, "job-trunc-head-a", "data", headCommit.ID, "manifest-trunc-head-a", raw2.ID, 3,
		comparisonUsage(2, 20), client.QualityStatePassed)
	comparisonSaveQualityReport(t, d, headJobA, true)
	comparisonPersistAssessment(t, d, headJobA, stateSuccess)
	headJobB := comparisonJob(t, d, "job-trunc-head-b", "data", headCommit.ID, "manifest-trunc-head-b", raw1.ID, 1,
		comparisonUsage(1, 15), client.QualityStateFailed)
	comparisonSaveQualityReport(t, d, headJobB, false)
	comparisonPersistAssessment(t, d, headJobB, stateFailure)

	path := "/api/v1/datasets/compare?repo=data&ref=" + headCommit.ID + "&base=" + baseCommit.ID + "&jobsLimit=1"
	var out client.RevisionComparison
	if code := datasetTestGet(t, h, path, &out); code != http.StatusOK {
		t.Fatalf("truncated compare status = %d", code)
	}

	inputs := out.Answers.Inputs
	if inputs.Status != client.RevisionComparisonStatusUnknown || !inputs.Truncated || inputs.Complete ||
		!comparisonHasGap(inputs.Gaps, "producer_jobs_truncated") || len(inputs.Head.Producers) != 1 {
		t.Fatalf("inputs producer truncation = status=%s truncated=%t complete=%t producers=%d gaps=%+v",
			inputs.Status, inputs.Truncated, inputs.Complete, len(inputs.Head.Producers), inputs.Gaps)
	}
	pipeline := out.Answers.Pipeline
	if pipeline.Status != client.RevisionComparisonStatusUnknown || !pipeline.Truncated || pipeline.Complete ||
		!comparisonHasGap(pipeline.Gaps, "producer_jobs_truncated") || len(pipeline.Head.Producers) != 1 {
		t.Fatalf("pipeline producer truncation = status=%s truncated=%t complete=%t producers=%d gaps=%+v",
			pipeline.Status, pipeline.Truncated, pipeline.Complete, len(pipeline.Head.Producers), pipeline.Gaps)
	}
	quality := out.Answers.Quality
	if quality.Status != client.RevisionComparisonStatusUnknown || !quality.Truncated || quality.Complete ||
		!comparisonHasGap(quality.Gaps, "quality_jobs_truncated") || len(quality.Head.ProducerJobs) != 1 {
		t.Fatalf("quality producer truncation = status=%s truncated=%t complete=%t jobs=%d gaps=%+v",
			quality.Status, quality.Truncated, quality.Complete, len(quality.Head.ProducerJobs), quality.Gaps)
	}
	cost := out.Answers.Cost
	if cost.Status != client.RevisionComparisonStatusChanged || cost.Truncated || cost.Complete != true ||
		len(cost.Head.Items) != 2 || len(cost.Base.Items) != 1 {
		t.Fatalf("cost should remain complete under jobsLimit = status=%s truncated=%t complete=%t headItems=%d baseItems=%d",
			cost.Status, cost.Truncated, cost.Complete, len(cost.Head.Items), len(cost.Base.Items))
	}
	if !out.Truncated || out.Complete || !comparisonHasGap(out.Gaps, "producer_jobs_truncated") ||
		!comparisonHasGap(out.Gaps, "quality_jobs_truncated") {
		t.Fatalf("top-level truncation = truncated=%t complete=%t gaps=%+v", out.Truncated, out.Complete, out.Gaps)
	}
}

// Contract evaluation drift remains in quality, not schema: outcome transition,
// aligned contract changes, breaking finding deltas, and pinned
// contract-evaluation evidence.
func TestRevisionCompareContractQualityChangesAndFindings(t *testing.T) {
	d := newExplainTestDaemon(t)
	h := d.apiHandler()
	baseCommit := promotionTestCommit(t, d, "data", "master", promotionCommitOpts{Writes: map[string]string{
		"orders.csv": readDatasetContractFixture(t, "data/orders-baseline.csv"),
	}})
	headCommit := promotionTestCommit(t, d, "data", "master", promotionCommitOpts{Writes: map[string]string{
		"orders.csv": readDatasetContractFixture(t, "data/orders-violations.csv"),
	}})

	code, resp := ctDo(t, h, "PUT", "/api/v1/contracts/orders", readDatasetContractFixture(t, "orders-v1.json"))
	if code != http.StatusOK {
		t.Fatalf("apply contract status = %d body=%s", code, resp)
	}
	bindingBody, err := json.Marshal(client.ContractBinding{
		ID: "orders-compare", Contract: "orders@1",
		Selector:    client.ContractSelector{Repo: "data", Branch: "master", PathGlob: "/*.csv"},
		Enforcement: "enforce",
	})
	if err != nil {
		t.Fatal(err)
	}
	if code, resp = ctDo(t, h, "PUT", "/api/v1/contracts/bindings/orders-compare", string(bindingBody)); code != http.StatusOK {
		t.Fatalf("bind contract status = %d body=%s", code, resp)
	}
	evalIDs := map[string]string{}
	outcomes := map[string]string{}
	for _, rev := range []client.Commit{baseCommit, headCommit} {
		body, merr := json.Marshal(client.ContractEvaluateRequest{
			Repo: "data", Ref: rev.ID, EvaluationTime: "2026-02-03T04:05:06Z",
		})
		if merr != nil {
			t.Fatal(merr)
		}
		code, resp = ctDo(t, h, "POST", "/api/v1/contracts/evaluate", string(body))
		if code != http.StatusOK {
			t.Fatalf("evaluate %s status = %d body=%s", rev.ID, code, resp)
		}
		var ev client.ContractEvaluationRecord
		ctDecode(t, "evaluate "+rev.ID, resp, &ev)
		evalIDs[rev.ID] = ev.EvaluationID
		outcomes[rev.ID] = ev.Outcome
	}
	if outcomes[baseCommit.ID] != "pass" || outcomes[headCommit.ID] != "fail" {
		t.Fatalf("evaluation outcomes = %v, want base pass/head fail", outcomes)
	}

	path := "/api/v1/datasets/compare?repo=data&ref=" + headCommit.ID + "&base=" + baseCommit.ID
	var out client.RevisionComparison
	if code := datasetTestGet(t, h, path, &out); code != http.StatusOK {
		t.Fatalf("contract compare status = %d", code)
	}
	schema := out.Answers.Schema
	if schema.Status != client.RevisionComparisonStatusChanged || schema.Scope != comparisonSchemaScope {
		t.Fatalf("schema = %+v", schema)
	}
	foundAddedColumn := false
	for _, ch := range schema.Delta.SchemaChanges {
		if ch.Path == "orders.csv" && ch.Kind == "added_column" && ch.Column == "extra" {
			foundAddedColumn = true
		}
	}
	if !foundAddedColumn {
		t.Fatalf("schema changes missing extra column: %+v", schema.Delta.SchemaChanges)
	}

	quality := out.Answers.Quality
	if quality.Status != client.RevisionComparisonStatusChanged || quality.Base == nil ||
		quality.Base.Outcome != "passed" || quality.Head.Outcome != "failed" ||
		!quality.Delta.OutcomeChanged || quality.Delta.BaseOutcome != "passed" ||
		quality.Delta.HeadOutcome != "failed" || quality.Delta.FindingsDelta.Breaking <= 0 {
		t.Fatalf("contract quality = %+v delta=%+v", quality, quality.Delta)
	}
	if len(quality.Delta.ContractChanges) != 1 {
		t.Fatalf("contract changes = %+v", quality.Delta.ContractChanges)
	}
	ch := quality.Delta.ContractChanges[0]
	if ch.Change != "changed" || ch.Contract.Name != "orders" || ch.Contract.Version != 1 ||
		ch.PathGlob != "*.csv" || ch.BaseOutcome != "pass" || ch.HeadOutcome != "fail" ||
		ch.BaseContract == nil || ch.HeadContract == nil ||
		!reflect.DeepEqual(*ch.BaseContract, *ch.HeadContract) ||
		!containsStringValue(ch.ChangedFields, "outcome") ||
		!containsStringValue(ch.ChangedFields, "findings") {
		t.Fatalf("contract change = %+v fields=%v baseContract=%+v headContract=%+v",
			ch, ch.ChangedFields, ch.BaseContract, ch.HeadContract)
	}
	if !comparisonHasEvidence(quality.Evidence, "contract-evaluation", evalIDs[baseCommit.ID]) ||
		!comparisonHasEvidence(quality.Evidence, "contract-evaluation", evalIDs[headCommit.ID]) {
		t.Fatalf("quality contract evidence missing evaluations %v: %+v", evalIDs, quality.Evidence)
	}
	if !quality.Complete || quality.Truncated || !out.Complete || out.Truncated {
		t.Fatalf("quality completeness = answer complete=%t truncated=%t top complete=%t truncated=%t gaps=%+v",
			quality.Complete, quality.Truncated, out.Complete, out.Truncated, out.Gaps)
	}
}

func containsStringValue(items []string, want string) bool {
	for _, item := range items {
		if item == want {
			return true
		}
	}
	return false
}

// Missing/unavailable quality evidence fails closed as unknown with explicit
// gaps instead of becoming a pass or an unchanged delta.
func TestRevisionCompareQualityEvidenceMissingFailsClosed(t *testing.T) {
	d := newExplainTestDaemon(t)
	h := d.apiHandler()
	raw := promotionTestCommit(t, d, "raw", "master", promotionCommitOpts{Writes: map[string]string{"in.txt": "one"}})
	baseCommit := promotionTestCommit(t, d, "data", "master", promotionCommitOpts{Writes: map[string]string{"t.csv": "id\n1\n"}})
	headCommit := promotionTestCommit(t, d, "data", "master", promotionCommitOpts{Writes: map[string]string{"t.csv": "id\n1\n2\n"}})
	comparisonArchiveVersion(t, d, "data", 2)
	baseJob := comparisonJob(t, d, "job-quality-base", "data", baseCommit.ID, "manifest-quality-base", raw.ID, 2,
		comparisonUsage(1, 10), client.QualityStatePassed)
	comparisonSaveQualityReport(t, d, baseJob, true)
	comparisonJob(t, d, "job-quality-missing", "data", headCommit.ID, "manifest-quality-missing", raw.ID, 2,
		comparisonUsage(1, 10), client.QualityStateUnavailable)

	path := "/api/v1/datasets/compare?repo=data&ref=" + headCommit.ID + "&base=" + baseCommit.ID
	var out client.RevisionComparison
	if code := datasetTestGet(t, h, path, &out); code != http.StatusOK {
		t.Fatalf("quality-gap compare status = %d", code)
	}
	quality := out.Answers.Quality
	if quality.Status != client.RevisionComparisonStatusUnknown || quality.Complete || quality.Head.Complete ||
		quality.Head.Outcome != "unavailable" || !comparisonHasGap(quality.Gaps, "quality_evidence_unavailable") ||
		!comparisonHasGap(quality.Head.Gaps, "quality_evidence_unavailable") {
		t.Fatalf("quality missing evidence = status=%s complete=%t head=%+v gaps=%+v",
			quality.Status, quality.Complete, quality.Head, quality.Gaps)
	}
	if !out.Complete && len(out.Gaps) == 0 {
		t.Fatalf("top-level gaps must carry quality gap: %+v", out)
	}
	if quality.Delta.HeadOutcome == "passed" || quality.Delta.HeadOutcome == "" {
		t.Fatalf("missing quality evidence reported as %q", quality.Delta.HeadOutcome)
	}
}

// Missing archived pipeline-version evidence keeps the pipeline answer
// explicitly unknown with a gap instead of reporting unchanged identity.
func TestRevisionComparePipelineMissingEvidenceFailsClosed(t *testing.T) {
	d := newExplainTestDaemon(t)
	h := d.apiHandler()
	raw := promotionTestCommit(t, d, "raw", "master", promotionCommitOpts{Writes: map[string]string{"in.txt": "one"}})
	baseCommit := promotionTestCommit(t, d, "data", "master", promotionCommitOpts{Writes: map[string]string{"t.csv": "id\n1\n"}})
	headCommit := promotionTestCommit(t, d, "data", "master", promotionCommitOpts{Writes: map[string]string{"t.csv": "id\n1\n2\n"}})
	comparisonJob(t, d, "job-pipeline-missing", "data", headCommit.ID, "manifest-pipeline-missing", raw.ID, 7,
		comparisonUsage(1, 10), client.QualityStatePassed)

	path := "/api/v1/datasets/compare?repo=data&ref=" + headCommit.ID + "&base=" + baseCommit.ID
	var out client.RevisionComparison
	if code := datasetTestGet(t, h, path, &out); code != http.StatusOK {
		t.Fatalf("pipeline-gap compare status = %d", code)
	}
	pipeline := out.Answers.Pipeline
	if pipeline.Status != client.RevisionComparisonStatusUnknown || pipeline.Complete ||
		!comparisonHasGap(pipeline.Gaps, "pipeline_version_unavailable") ||
		len(pipeline.Head.Producers) != 1 || pipeline.Head.Producers[0].PipelineVersionAvailable {
		t.Fatalf("pipeline missing evidence = status=%s complete=%t gaps=%+v head=%+v",
			pipeline.Status, pipeline.Complete, pipeline.Gaps, pipeline.Head)
	}
	if out.Complete || len(out.Gaps) == 0 {
		t.Fatalf("top-level comparison must be incomplete with gaps: complete=%t gaps=%+v", out.Complete, out.Gaps)
	}
}

// No consumers yields explicit downstream status "none"; an incomplete
// pipeline definition keeps downstream evidence incomplete rather than none.
func TestRevisionCompareDownstreamNoneAndIncompleteDefinition(t *testing.T) {
	d := newExplainTestDaemon(t)
	h := d.apiHandler()
	baseCommit := promotionTestCommit(t, d, "data", "master", promotionCommitOpts{Writes: map[string]string{"f.txt": "one"}})
	headCommit := promotionTestCommit(t, d, "data", "master", promotionCommitOpts{Writes: map[string]string{"f.txt": "two"}})

	path := "/api/v1/datasets/compare?repo=data&ref=" + headCommit.ID + "&base=" + baseCommit.ID
	var none client.RevisionComparison
	if code := datasetTestGet(t, h, path, &none); code != http.StatusOK {
		t.Fatalf("none downstream status = %d", code)
	}
	down := none.Answers.Downstream
	if down.Status != client.RevisionComparisonStatusNone || down.Base == nil ||
		len(down.Head.AffectedPipelines) != 0 || len(down.Base.AffectedPipelines) != 0 ||
		len(down.Delta.PipelinesAdded) != 0 || len(down.Delta.PipelinesRemoved) != 0 ||
		!down.Delta.SameEffectiveBranch || !down.Delta.StaticPipelineSetsEqual ||
		down.Delta.Note != comparisonBranchScopedConsumerNote || !down.Complete {
		t.Fatalf("none downstream = %+v", down)
	}

	orphan := &pipelineRec{
		Pipeline: client.Pipeline{Name: "orphan-no-input"},
		State:    stateRunning,
		Version:  1,
	}
	if err := d.savePipeline(orphan); err != nil {
		t.Fatalf("save incomplete pipeline: %v", err)
	}
	var incomplete client.RevisionComparison
	if code := datasetTestGet(t, h, path, &incomplete); code != http.StatusOK {
		t.Fatalf("incomplete downstream status = %d", code)
	}
	down = incomplete.Answers.Downstream
	if down.Status != client.RevisionComparisonStatusUnknown || down.Complete ||
		!comparisonHasGap(down.Gaps, "incomplete_pipeline_definition") ||
		!containsStringValue(down.Head.Warnings, `pipeline "orphan-no-input" has no stored input definition and was skipped`) ||
		!containsStringValue(down.Base.Warnings, `pipeline "orphan-no-input" has no stored input definition and was skipped`) {
		t.Fatalf("incomplete downstream = status=%s complete=%t gaps=%+v headWarnings=%v baseWarnings=%v",
			down.Status, down.Complete, down.Gaps, down.Head.Warnings, down.Base.Warnings)
	}
}

// Per-pipeline affected job listing truncation is explicit on the downstream
// side and answer.
func TestRevisionCompareDownstreamJobTruncationIsExplicit(t *testing.T) {
	d := newExplainTestDaemon(t)
	h := d.apiHandler()
	baseCommit := promotionTestCommit(t, d, "data", "master", promotionCommitOpts{Writes: map[string]string{"f.txt": "one"}})
	headCommit := promotionTestCommit(t, d, "data", "master", promotionCommitOpts{Writes: map[string]string{"f.txt": "two"}})
	datasetTestPipeline(t, d, "consumer", &client.Input{Name: "data", Repo: "data", Branch: "master", Glob: "*"}, "out", false)
	explainTestSaveJob(t, d, &jobRec{ID: "job-down-1", Pipeline: "consumer", State: stateQueued, Started: "2026-12-17T00:00:00Z"})
	explainTestSaveJob(t, d, &jobRec{ID: "job-down-2", Pipeline: "consumer", State: stateQueued, Started: "2026-12-17T00:00:01Z"})

	path := "/api/v1/datasets/compare?repo=data&ref=" + headCommit.ID + "&base=" + baseCommit.ID + "&jobsLimit=1"
	var out client.RevisionComparison
	if code := datasetTestGet(t, h, path, &out); code != http.StatusOK {
		t.Fatalf("downstream truncation status = %d", code)
	}
	down := out.Answers.Downstream
	if down.Status != client.RevisionComparisonStatusUnknown || !down.Truncated || down.Complete ||
		!down.Head.Truncated || len(down.Head.AffectedPipelines) != 1 ||
		!comparisonHasGap(down.Gaps, "impact_jobs_truncated") {
		t.Fatalf("downstream truncation = status=%s truncated=%t complete=%t headTruncated=%t gaps=%+v",
			down.Status, down.Truncated, down.Complete, down.Head.Truncated, down.Gaps)
	}
	pipeline := down.Head.AffectedPipelines[0]
	if pipeline.Pipeline != "consumer" || pipeline.JobCount != 2 || len(pipeline.Jobs) != 1 || !pipeline.JobsTruncated {
		t.Fatalf("truncated affected pipeline = %+v", pipeline)
	}
	if !out.Truncated || out.Complete {
		t.Fatalf("top-level truncation = truncated=%t complete=%t", out.Truncated, out.Complete)
	}
}

// Revision-level production eligibility stays separate from destination
// applyability: an eligible head with a clean destination plan is eligible and
// applyable, with the plan pinned by hash evidence.
func TestRevisionComparePromotionEligibleAndDestinationApplyable(t *testing.T) {
	d := newExplainTestDaemon(t)
	h := d.apiHandler()
	raw := promotionTestCommit(t, d, "raw", "master", promotionCommitOpts{Writes: map[string]string{"in.txt": "one"}})
	baseCommit := promotionTestCommit(t, d, "data", "master", promotionCommitOpts{Writes: map[string]string{"t.csv": "id\n1\n"}})
	promotionTestBranch(t, d, "data", "staging", baseCommit.ID)
	promotionTestBranch(t, d, "data", "production", baseCommit.ID)
	comparisonArchiveVersion(t, d, "data", 2)
	baseJob := comparisonJob(t, d, "job-eligible-base", "data", baseCommit.ID, "manifest-eligible-base", raw.ID, 2,
		comparisonUsage(1, 10), client.QualityStatePassed)
	comparisonSaveQualityReport(t, d, baseJob, true)
	comparisonPersistAssessment(t, d, baseJob, stateSuccess)

	headCommit := promotionTestCommit(t, d, "data", "staging", promotionCommitOpts{Writes: map[string]string{
		"t.csv": "id\n1\n2\n", "added.csv": "x\n1\n",
	}})
	comparisonArchiveVersion(t, d, "data", 3)
	headJob := comparisonJob(t, d, "job-eligible-head", "data", headCommit.ID, "manifest-eligible-head", raw.ID, 3,
		comparisonUsage(2, 20), client.QualityStatePassed)
	comparisonSaveQualityReport(t, d, headJob, true)
	comparisonPersistAssessment(t, d, headJob, stateSuccess)

	path := "/api/v1/datasets/compare?repo=data&ref=staging&base=master&destination=data@production"
	var out client.RevisionComparison
	if code := datasetTestGet(t, h, path, &out); code != http.StatusOK {
		t.Fatalf("eligible compare status = %d", code)
	}
	promo := out.Answers.Promotion
	if promo.Status != client.RevisionComparisonStatusEligible || promo.HeadClassification != "production_ready" ||
		!promo.HeadProductionEligible || !promo.Complete || promo.Destination == nil {
		t.Fatalf("promotion = %+v destination=%+v", promo, promo.Destination)
	}
	dest := promo.Destination
	if dest.Ref != "data@production" || dest.Repo != "data" || dest.Branch != "production" ||
		!dest.Applyable || len(dest.Blocking) != 0 || len(dest.Warnings) != 0 ||
		dest.ResultRevision != headCommit.ID || dest.ExpectedDestinationHead != baseCommit.ID ||
		dest.RollbackRevision == nil || *dest.RollbackRevision != baseCommit.ID ||
		dest.NoChanges || dest.PlanHash == "" || !digestLike(dest.PlanHash) ||
		dest.Validation.Outcome != "passed" {
		t.Fatalf("destination plan = %+v", dest)
	}
	if !comparisonHasReason(promo.Reasons, "destination_applyable") ||
		!comparisonHasEvidence(promo.Evidence, "promotion-plan", dest.PlanHash) {
		t.Fatalf("promotion reasons/evidence = %+v / %+v", promo.Reasons, promo.Evidence)
	}
	if out.Answers.Downstream.Destination == nil || out.Answers.Downstream.Destination.Repo != "data" ||
		out.Answers.Downstream.Destination.Branch != "production" {
		t.Fatalf("downstream destination = %+v", out.Answers.Downstream.Destination)
	}
}

func digestLike(s string) bool {
	if len(s) == 0 {
		return false
	}
	for _, r := range s {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') {
			return false
		}
	}
	return true
}

// Cross-surface parity: one real daemon comparison document must decode
// identically through the REST API, the Go client, the CLI JSON mode, and the
// CLI human rendering (which exposes the same eight statuses and evidence).
func TestRevisionCompareCrossSurfaceAPIClientCLIParity(t *testing.T) {
	d := newExplainTestDaemon(t)
	h := d.apiHandler()
	raw1 := promotionTestCommit(t, d, "raw", "master", promotionCommitOpts{Writes: map[string]string{"in.txt": "one"}})
	raw2 := promotionTestCommit(t, d, "raw", "master", promotionCommitOpts{Writes: map[string]string{"in.txt": "two"}})
	baseCommit := promotionTestCommit(t, d, "data", "master", promotionCommitOpts{Writes: map[string]string{
		"t.csv": "id,name\n1,Alice\n", "notes.txt": "base",
	}})
	promotionTestBranch(t, d, "data", "staging", baseCommit.ID)
	promotionTestBranch(t, d, "data", "production", baseCommit.ID)
	comparisonArchiveVersion(t, d, "data", 2)
	comparisonArchiveVersion(t, d, "data", 3)
	comparisonArchiveVersion(t, d, "data", 1)
	baseJob := comparisonJob(t, d, "job-parity-base", "data", baseCommit.ID, "manifest-parity-base", raw1.ID, 2,
		comparisonUsage(1, 10), client.QualityStatePassed)
	comparisonSaveQualityReport(t, d, baseJob, true)
	comparisonPersistAssessment(t, d, baseJob, stateSuccess)

	headCommit := promotionTestCommit(t, d, "data", "staging", promotionCommitOpts{Writes: map[string]string{
		"t.csv": "id,name,extra\n1,Alice,2\n", "added.csv": "x\n1\n",
	}})
	headJobA := comparisonJob(t, d, "job-parity-head-a", "data", headCommit.ID, "manifest-parity-head-a", raw2.ID, 3,
		comparisonUsage(2, 20), client.QualityStatePassed)
	comparisonSaveQualityReport(t, d, headJobA, true)
	comparisonPersistAssessment(t, d, headJobA, stateSuccess)
	headJobB := comparisonJob(t, d, "job-parity-head-b", "data", headCommit.ID, "manifest-parity-head-b", raw1.ID, 1,
		comparisonUsage(1, 15), client.QualityStateFailed)
	comparisonSaveQualityReport(t, d, headJobB, false)
	comparisonPersistAssessment(t, d, headJobB, stateFailure)
	datasetTestPipeline(t, d, "consumer-master", &client.Input{Name: "data", Repo: "data", Branch: "master", Glob: "*"}, "consumer-master", false)
	datasetTestPipeline(t, d, "consumer-staging", &client.Input{Name: "data", Repo: "data", Branch: "staging", Glob: "*"}, "consumer-staging", false)

	path := "/api/v1/datasets/compare?repo=data&ref=staging&base=master&destination=data@production" +
		"&jobsLimit=10&maxFiles=5&maxRows=20&maxBytes=100000&currency=EUR&cpuHour=0.25"
	code, body := comparisonGetRaw(t, h, path)
	if code != http.StatusOK {
		t.Fatalf("parity compare status = %d body=%s", code, body)
	}
	code2, body2 := comparisonGetRaw(t, h, path)
	if code2 != http.StatusOK || !bytes.Equal(body, body2) {
		t.Fatalf("comparison bytes not deterministic: %d/%d", code, code2)
	}
	var apiDoc client.RevisionComparison
	if err := json.Unmarshal(body, &apiDoc); err != nil {
		t.Fatalf("decode API document: %v\n%s", err, body)
	}
	if apiDoc.SchemaVersion != client.RevisionComparisonSchemaVersion || apiDoc.Base == nil ||
		apiDoc.Base.Commit != baseCommit.ID || apiDoc.Head.Commit != headCommit.ID ||
		apiDoc.BaseSource != "explicit" || apiDoc.Bounds != (client.RevisionComparisonBounds{
		JobsLimit: 10, MaxFiles: 5, MaxRows: 20, MaxBytes: 100000,
	}) || len(apiDoc.Answers.Inputs.Head.Producers) != 2 {
		t.Fatalf("API parity document header = %+v", apiDoc)
	}
	if apiDoc.Answers.WhatChanged.Status != client.RevisionComparisonStatusChanged ||
		apiDoc.Answers.Inputs.Status != client.RevisionComparisonStatusChanged ||
		apiDoc.Answers.Pipeline.Status != client.RevisionComparisonStatusChanged ||
		apiDoc.Answers.Schema.Status != client.RevisionComparisonStatusChanged ||
		apiDoc.Answers.Quality.Status != client.RevisionComparisonStatusChanged ||
		apiDoc.Answers.Cost.Status != client.RevisionComparisonStatusChanged ||
		apiDoc.Answers.Promotion.Status != client.RevisionComparisonStatusBlocked ||
		apiDoc.Answers.Downstream.Status != client.RevisionComparisonStatusAffected {
		t.Fatalf("API answer statuses = %+v", apiDoc.Answers)
	}

	srv := httptest.NewServer(d.apiHandler())
	t.Cleanup(srv.Close)
	addr := strings.TrimPrefix(srv.URL, "http://")
	cl := client.New(addr)
	currency := "EUR"
	cpuHour := 0.25
	clientDoc, err := cl.RevisionCompare(client.RevisionComparisonQuery{
		Repo: "data", Ref: "staging", Base: "master", Destination: "data@production",
		JobsLimit: 10, MaxFiles: 5, MaxRows: 20, MaxBytes: 100000,
		Assumptions: client.CostAssumptionsInput{Currency: &currency, CPUHour: &cpuHour},
	})
	if err != nil {
		t.Fatalf("client RevisionCompare: %v", err)
	}
	if !reflect.DeepEqual(clientDoc, apiDoc) {
		t.Fatalf("client decode differs from API document:\nclient=%+v\napi=%+v", clientDoc, apiDoc)
	}

	cliArgs := []string{
		"compare", "data@master", "data@staging",
		"--destination", "data@production",
		"--jobs-limit", "10", "--max-files", "5", "--max-rows", "20", "--max-bytes", "100000",
		"--currency", "EUR", "--cpu-hour", "0.25", "--addr", addr,
	}
	stdout, stderr, err := executeRootArgs(t, append(append([]string{}, cliArgs...), "--json")...)
	if err != nil || stderr != "" {
		t.Fatalf("compare --json: err=%v stderr=%s", err, stderr)
	}
	var cliDoc client.RevisionComparison
	if err := json.Unmarshal([]byte(stdout), &cliDoc); err != nil {
		t.Fatalf("decode compare --json: %v\n%s", err, stdout)
	}
	if !reflect.DeepEqual(cliDoc, apiDoc) {
		t.Fatalf("compare --json differs from API document:\ncli=%+v\napi=%+v", cliDoc, apiDoc)
	}

	human, stderr, err := executeRootArgs(t, cliArgs...)
	if err != nil || stderr != "" {
		t.Fatalf("compare human: err=%v stderr=%s", err, stderr)
	}
	for _, want := range []string{
		"revision comparison",
		"base: data@master",
		"head: data@staging",
		"bounds: jobsLimit=10 maxFiles=5 maxRows=20 maxBytes=100000",
		"changes: status=changed",
		"inputs: status=changed",
		"pipeline: status=changed",
		"schema: status=changed",
		"quality: status=changed",
		"cost: status=changed",
		"assumptions: currency=EUR",
		"promotion: status=blocked",
		"destination: data@production repo=data branch=production",
		"downstream: status=affected",
		"all gaps: 0",
		"sandman diff data@" + baseCommit.ID + " data@" + headCommit.ID,
		"sandman promote plan data@" + headCommit.ID + " --to data@production",
	} {
		if !strings.Contains(human, want) {
			t.Fatalf("compare human output missing %q:\n%s", want, human)
		}
	}

	// explain revision (parent base resolution) has the same client/CLI parity.
	parentPath := "/api/v1/datasets/compare?repo=data&ref=staging&destination=data@production" +
		"&jobsLimit=10&maxFiles=5&maxRows=20&maxBytes=100000&currency=EUR&cpuHour=0.25"
	code, parentBody := comparisonGetRaw(t, h, parentPath)
	if code != http.StatusOK {
		t.Fatalf("parent compare status = %d body=%s", code, parentBody)
	}
	var parentDoc client.RevisionComparison
	if err := json.Unmarshal(parentBody, &parentDoc); err != nil {
		t.Fatalf("decode parent document: %v\n%s", err, parentBody)
	}
	if parentDoc.BaseSource != "parent" || parentDoc.Base == nil || parentDoc.Base.Commit != baseCommit.ID {
		t.Fatalf("parent document base = %+v source=%q", parentDoc.Base, parentDoc.BaseSource)
	}
	parentClient, err := cl.RevisionCompare(client.RevisionComparisonQuery{
		Repo: "data", Ref: "staging", Destination: "data@production",
		JobsLimit: 10, MaxFiles: 5, MaxRows: 20, MaxBytes: 100000,
		Assumptions: client.CostAssumptionsInput{Currency: &currency, CPUHour: &cpuHour},
	})
	if err != nil {
		t.Fatalf("client parent RevisionCompare: %v", err)
	}
	if !reflect.DeepEqual(parentClient, parentDoc) {
		t.Fatalf("client parent decode differs from API document:\nclient=%+v\napi=%+v", parentClient, parentDoc)
	}
	explainStdout, stderr, err := executeRootArgs(t,
		"explain", "revision", "data@staging",
		"--destination", "data@production",
		"--jobs-limit", "10", "--max-files", "5", "--max-rows", "20", "--max-bytes", "100000",
		"--currency", "EUR", "--cpu-hour", "0.25", "--addr", addr, "--json")
	if err != nil || stderr != "" {
		t.Fatalf("explain revision --json: err=%v stderr=%s", err, stderr)
	}
	var explainDoc client.RevisionComparison
	if err := json.Unmarshal([]byte(explainStdout), &explainDoc); err != nil {
		t.Fatalf("decode explain revision --json: %v\n%s", err, explainStdout)
	}
	if !reflect.DeepEqual(explainDoc, parentDoc) {
		t.Fatalf("explain revision --json differs from API parent document:\ncli=%+v\napi=%+v", explainDoc, parentDoc)
	}
}

// The checked-in API-shaped fixture used by the dashboard tests must be an
// exact lossless projection of the Go client wire contract: no unknown JSON
// fields, no missing required fields, and no null arrays.
func TestRevisionComparisonDashboardFixtureMatchesClientWireShape(t *testing.T) {
	path := filepath.Join("web", "test", "fixtures", "revision-comparison-api.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read shared comparison fixture: %v", err)
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	var doc client.RevisionComparison
	if err := decoder.Decode(&doc); err != nil {
		t.Fatalf("fixture is not a lossless client.RevisionComparison: %v", err)
	}
	var fixtureMap any
	if err := json.Unmarshal(raw, &fixtureMap); err != nil {
		t.Fatalf("fixture invalid JSON: %v", err)
	}
	encoded, err := json.Marshal(doc)
	if err != nil {
		t.Fatalf("marshal client fixture: %v", err)
	}
	var structMap any
	if err := json.Unmarshal(encoded, &structMap); err != nil {
		t.Fatalf("marshal decode: %v", err)
	}
	if !reflect.DeepEqual(fixtureMap, structMap) {
		t.Fatalf("shared fixture differs from the Go client wire shape:\nfixture=%v\nclient=%v", fixtureMap, structMap)
	}
	if err := assertNoNullArrays(fixtureMap, "$"); err != nil {
		t.Fatalf("fixture has null array: %v", err)
	}
}

func assertNoNullArrays(value any, path string) error {
	switch v := value.(type) {
	case map[string]any:
		for key, item := range v {
			if item == nil {
				// Explicit JSON null is allowed only where the contract says so
				// (base, destination, rollbackRevision, base assessment sides).
				switch key {
				case "base", "destination", "rollbackRevision":
					return nil
				}
			}
			if err := assertNoNullArrays(item, path+"."+key); err != nil {
				return err
			}
		}
	case []any:
		for _, item := range v {
			if err := assertNoNullArrays(item, path+"[]"); err != nil {
				return err
			}
		}
	case nil:
		return &nullArrayError{path: path}
	}
	return nil
}

type nullArrayError struct{ path string }

func (e *nullArrayError) Error() string { return "null at " + e.path }
