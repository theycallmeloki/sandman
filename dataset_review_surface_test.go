package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"testing"

	"sandman/client"
	"sandman/internal/assessment"
)

func TestRevisionComparisonDashboardMappingAndCompatibility(t *testing.T) {
	d := newExplainTestDaemon(t)
	h := d.apiHandler()

	raw1 := promotionTestCommit(t, d, "raw", "master", promotionCommitOpts{Writes: map[string]string{"in.txt": "one"}})
	raw2 := promotionTestCommit(t, d, "raw", "master", promotionCommitOpts{Writes: map[string]string{"in.txt": "two"}})
	baseCommit := promotionTestCommit(t, d, "data", "master", promotionCommitOpts{Writes: map[string]string{
		"t.csv": "id,name\n1,Alice\n",
	}})
	promotionTestBranch(t, d, "data", "staging", baseCommit.ID)
	promotionTestBranch(t, d, "data", "production", baseCommit.ID)
	comparisonArchiveVersion(t, d, "data", 2)
	baseJob := comparisonJob(t, d, "job-review-base", "data", baseCommit.ID, "manifest-review-base", raw1.ID, 2,
		comparisonUsage(1, 10), client.QualityStatePassed)
	comparisonSaveQualityReport(t, d, baseJob, true)
	comparisonPersistAssessment(t, d, baseJob, stateSuccess)

	headCommit := promotionTestCommit(t, d, "data", "staging", promotionCommitOpts{Writes: map[string]string{
		"t.csv": "id,name,extra\n1,Alice,2\n", "added.csv": "x\n1\n",
	}})
	comparisonArchiveVersion(t, d, "data", 3)
	headJob := comparisonJob(t, d, "job-review-head", "data", headCommit.ID, "manifest-review-head", raw2.ID, 3,
		comparisonUsage(2, 20), client.QualityStateFailed)
	comparisonSaveQualityReport(t, d, headJob, false)
	comparisonPersistAssessment(t, d, headJob, stateFailure)
	datasetTestPipeline(t, d, "consumer-staging", &client.Input{Name: "data", Repo: "data", Branch: "staging", Glob: "*"}, "consumer-staging", false)

	path := "/api/v1/datasets/compare?repo=data&ref=staging&base=master&destination=data@production"
	code, body := comparisonGetRaw(t, h, path)
	if code != http.StatusOK {
		t.Fatalf("compare status = %d body=%s", code, body)
	}
	code2, body2 := comparisonGetRaw(t, h, path)
	if code2 != http.StatusOK || !bytes.Equal(body, body2) {
		t.Fatalf("comparison rendering not deterministic: %d/%d", code, code2)
	}
	var out client.RevisionComparison
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("comparison JSON: %v\n%s", err, body)
	}
	if out.SchemaVersion != client.RevisionComparisonSchemaVersion || out.Base == nil || out.Base.Commit != baseCommit.ID ||
		out.Head.Commit != headCommit.ID || out.BaseSource != "explicit" || !out.Complete || out.Truncated || out.Gaps == nil {
		t.Fatalf("comparison header = %+v", out)
	}
	if out.Assessment.Head == nil || out.Assessment.Head.Classification != "execution_failed" || out.Assessment.Head.ProductionEligible {
		t.Fatalf("dashboard assessment = %+v", out.Assessment.Head)
	}
	what := out.Answers.WhatChanged
	if what.Status != client.RevisionComparisonStatusChanged || what.RenameDetection != "none" ||
		what.Summary.TotalChanges == 0 || what.Summary.Added != 1 || what.Summary.Modified != 1 || what.Reasons == nil || what.Evidence == nil {
		t.Fatalf("dashboard whatChanged = %+v", what)
	}
	inputs := out.Answers.Inputs
	if inputs.Status != client.RevisionComparisonStatusChanged || inputs.Base == nil ||
		len(inputs.Changes) == 0 || inputs.Changes == nil || inputs.ChangedCommits == nil || inputs.Evidence == nil {
		t.Fatalf("dashboard inputs = %+v", inputs)
	}
	pipeline := out.Answers.Pipeline
	if pipeline.Status != client.RevisionComparisonStatusChanged || len(pipeline.Changes) == 0 || pipeline.Changes[0].Fields == nil {
		t.Fatalf("dashboard pipeline = %+v", pipeline)
	}
	schema := out.Answers.Schema
	if schema.Status != client.RevisionComparisonStatusChanged || schema.Scope != "csv_tsv_only" ||
		schema.Delta.SchemaChanges == nil || schema.Delta.Formats == nil {
		t.Fatalf("dashboard schema = %+v", schema)
	}
	quality := out.Answers.Quality
	if quality.Status != client.RevisionComparisonStatusChanged || !quality.Delta.OutcomeChanged ||
		quality.Delta.ProducerChanges == nil || quality.Delta.ContractChanges == nil ||
		quality.Delta.BaseOutcome != "passed" || quality.Delta.HeadOutcome != "failed" {
		t.Fatalf("dashboard quality = %+v", quality)
	}
	cost := out.Answers.Cost
	if cost.Status != client.RevisionComparisonStatusChanged || !cost.Delta.Total.Available ||
		cost.Base == nil || cost.Base.Complete == false || cost.Head.Complete == false ||
		cost.Base.UnavailableProducers == nil || cost.Notes == nil {
		t.Fatalf("dashboard cost = %+v", cost)
	}
	promo := out.Answers.Promotion
	if promo.Status != client.RevisionComparisonStatusBlocked || promo.HeadClassification != "execution_failed" ||
		promo.HeadProductionEligible || promo.Destination == nil || promo.Destination.Applyable ||
		len(promo.Destination.Blocking) == 0 || promo.Destination.Blocking == nil || promo.Destination.Warnings == nil ||
		promo.AssessmentChanges == nil || promo.Destination.ResultRevision != headCommit.ID {
		t.Fatalf("dashboard promotion = %+v destination=%+v", promo, promo.Destination)
	}
	down := out.Answers.Downstream
	if down.Status != client.RevisionComparisonStatusAffected || down.Base == nil || down.Head.EffectiveBranch != "staging" ||
		down.Head.AffectedPipelines == nil || down.Head.AffectedBranches == nil ||
		len(down.Delta.PipelinesAdded) != 1 || down.Delta.PipelinesAdded[0] != "consumer-staging" {
		t.Fatalf("dashboard downstream = %+v", down)
	}

	// The answers are emitted in fixed order for deterministic dashboard rendering.
	var raw map[string]any
	if err := json.Unmarshal(body, &raw); err != nil {
		t.Fatalf("raw comparison JSON: %v", err)
	}
	answers, ok := raw["answers"].(map[string]any)
	if !ok {
		t.Fatalf("raw answers = %T", raw["answers"])
	}
	answerKeys := []string{"whatChanged", "inputs", "pipeline", "schema", "quality", "cost", "promotion", "downstream"}
	start := bytes.Index(body, []byte(`"answers":{`))
	if start < 0 {
		t.Fatalf("raw body lacks answers object: %s", body)
	}
	pos := start
	for _, key := range answerKeys {
		if _, ok := answers[key].(map[string]any); !ok {
			t.Fatalf("raw answer %q missing/not object", key)
		}
		idx := bytes.Index(body[pos:], []byte(`"`+key+`":`))
		if idx < 0 {
			t.Fatalf("answer %q out of deterministic order in %s", key, body)
		}
		pos += idx + len(key) + 3
	}

	// Legacy page/diff endpoints remain compatible and share the same diff
	// derivation values consumed by the unified dashboard view.
	var changed client.DatasetChangedFiles
	if code := datasetTestGet(t, h, "/api/v1/datasets/changed-files?repo=data&ref=staging&base=master", &changed); code != http.StatusOK {
		t.Fatalf("changed-files status = %d", code)
	}
	if changed.SchemaVersion != client.DatasetPageSchemaVersion || !changed.HasBase || changed.Base == nil ||
		changed.Base.Commit != baseCommit.ID || changed.BaseSource != "explicit" ||
		changed.Summary != what.Summary || changed.Changes == nil || len(changed.Changes) == 0 {
		t.Fatalf("legacy changed-files = %+v", changed)
	}
	var diff client.DatasetDiff
	if code := datasetTestGet(t, h, "/api/v1/datasets/diff?fromRepo=data&fromRef=master&toRepo=data&toRef=staging", &diff); code != http.StatusOK {
		t.Fatalf("diff status = %d", code)
	}
	if diff.SchemaVersion != client.DatasetAnalysisSchemaVersion || diff.From.Commit != baseCommit.ID ||
		diff.To.Commit != headCommit.ID || diff.RenameDetection != "none" ||
		diff.Summary != what.Summary || diff.Changes == nil {
		t.Fatalf("legacy diff = %+v", diff)
	}
}

func TestRevisionComparisonDashboardGapsAndNoBaseStates(t *testing.T) {
	d := newExplainTestDaemon(t)
	h := d.apiHandler()

	// Root external revision: no base, no assessment, no destination plan.
	ext := promotionTestCommit(t, d, "external", "master", promotionCommitOpts{Writes: map[string]string{"f.txt": "x"}})
	var extOut client.RevisionComparison
	if code := datasetTestGet(t, h, "/api/v1/datasets/compare?repo=external&ref="+ext.ID, &extOut); code != http.StatusOK {
		t.Fatalf("external compare status = %d", code)
	}
	if extOut.Base != nil || extOut.BaseSource != "none" || extOut.Answers.Promotion.Destination != nil ||
		extOut.Answers.Promotion.Status != client.RevisionComparisonStatusNotApplicable ||
		extOut.Answers.WhatChanged.Status != client.RevisionComparisonStatusNotApplicable ||
		extOut.Answers.Promotion.Gaps == nil || extOut.Gaps == nil || !extOut.Complete {
		t.Fatalf("external comparison = %+v", extOut)
	}
	var noBase client.DatasetChangedFiles
	if code := datasetTestGet(t, h, "/api/v1/datasets/changed-files?repo=external&ref="+ext.ID, &noBase); code != http.StatusOK {
		t.Fatalf("no-base changed-files status = %d", code)
	}
	if noBase.HasBase || noBase.Base != nil || noBase.BaseSource != "parent" || noBase.Summary.TotalChanges != 0 || noBase.Changes == nil {
		t.Fatalf("legacy no-base changed-files = %+v", noBase)
	}

	// Bounded comparison with missing input commit, truncated tabular budget,
	// missing usage, and deleted persisted assessment: every gap stays explicit
	// and no unavailable evidence becomes a fabricated pass or zero cost.
	_ = promotionTestCommit(t, d, "raw", "master", promotionCommitOpts{Writes: map[string]string{"in.txt": "one"}})
	baseCommit := promotionTestCommit(t, d, "data", "master", promotionCommitOpts{Writes: map[string]string{
		"a.csv": "id\n1\n", "b.csv": "id\n2\n",
	}})
	comparisonArchiveVersion(t, d, "data", 2)
	headCommit := promotionTestCommit(t, d, "data", "master", promotionCommitOpts{Writes: map[string]string{
		"a.csv": "id\n1\n2\n",
	}})
	const missingInput = "deadbeefdeadbeef"
	job := comparisonJob(t, d, "job-review-missing", "data", headCommit.ID, "manifest-review-missing", missingInput, 2, nil, "")
	comparisonPersistAssessment(t, d, job, stateSuccess)
	if err := os.Remove(assessment.Path(assessment.Root(d.state), job.ID)); err != nil {
		t.Fatalf("remove persisted assessment: %v", err)
	}

	var gapOut client.RevisionComparison
	path := "/api/v1/datasets/compare?repo=data&ref=" + headCommit.ID + "&maxFiles=1&maxRows=10&maxBytes=10000"
	if code := datasetTestGet(t, h, path, &gapOut); code != http.StatusOK {
		t.Fatalf("gap comparison status = %d", code)
	}
	if gapOut.Base == nil || gapOut.Base.Commit != baseCommit.ID || gapOut.Head.Commit != headCommit.ID ||
		gapOut.BaseSource != "parent" || gapOut.Complete || !gapOut.Truncated || len(gapOut.Gaps) == 0 {
		t.Fatalf("gap comparison header = %+v", gapOut)
	}
	hasGap := func(gaps []client.DatasetGap, code string) bool {
		for _, g := range gaps {
			if g.Code == code {
				return true
			}
		}
		return false
	}
	if gapOut.Answers.Inputs.Status != client.RevisionComparisonStatusUnknown ||
		!hasGap(gapOut.Answers.Inputs.Gaps, "missing_input_commit") ||
		len(gapOut.Answers.Inputs.MissingCommits) != 1 || gapOut.Answers.Inputs.MissingCommits[0] != missingInput {
		t.Fatalf("gap inputs = %+v", gapOut.Answers.Inputs)
	}
	if gapOut.Answers.Schema.Status != client.RevisionComparisonStatusUnknown || !gapOut.Answers.Schema.Truncated ||
		!hasGap(gapOut.Answers.Schema.Gaps, "budget_files") {
		t.Fatalf("gap schema = %+v", gapOut.Answers.Schema)
	}
	if gapOut.Answers.Cost.Status != client.RevisionComparisonStatusUnknown ||
		!hasGap(gapOut.Answers.Cost.Gaps, usageMissingReason) || len(gapOut.Answers.Cost.Head.MissingUsageJobs) != 1 ||
		gapOut.Answers.Cost.Head.MissingUsageJobs[0] != job.ID || gapOut.Answers.Cost.Delta.Total.Available {
		t.Fatalf("gap cost = %+v", gapOut.Answers.Cost)
	}
	if gapOut.Answers.Promotion.Status != client.RevisionComparisonStatusUnknown ||
		!hasGap(gapOut.Answers.Promotion.Gaps, "assessment_unavailable") ||
		gapOut.Answers.Promotion.Destination != nil {
		t.Fatalf("gap promotion = %+v", gapOut.Answers.Promotion)
	}
	if gapOut.Gaps == nil || gapOut.Answers.Promotion.Gaps == nil {
		t.Fatalf("gap arrays must be arrays, got top=%v promotion=%v", gapOut.Gaps, gapOut.Answers.Promotion.Gaps)
	}
}
