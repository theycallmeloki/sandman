package main

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"sandman/client"
	"sandman/internal/assessment"
	"sandman/internal/dataset"
	"sandman/internal/execution"
	"sandman/internal/quality"
)

func comparisonTestHandler(d *daemon) http.Handler {
	mux := http.NewServeMux()
	d.registerRevisionCompareRoutes(mux)
	return mux
}

func comparisonGetRaw(t *testing.T, h http.Handler, path string) (int, []byte) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	return rr.Code, rr.Body.Bytes()
}

func comparisonArchiveVersion(t *testing.T, d *daemon, name string, version int) {
	t.Helper()
	rec := &pipelineRec{
		Pipeline: client.Pipeline{
			Name:      name,
			Transform: &client.Transform{Image: "alpine:3.21"},
		},
		State:   stateRunning,
		Version: version,
	}
	if err := d.archiveVersion(rec); err != nil {
		t.Fatalf("archive pipeline %s v%d: %v", name, version, err)
	}
}

func comparisonUsage(cpuSeconds, executionSeconds float64) *client.JobUsage {
	cpu := cpuSeconds
	return &client.JobUsage{
		SchemaVersion:           client.UsageSchemaVersion,
		Provenance:              client.UsageProvenance{Measured: true, Sources: []string{"test"}},
		CPU:                     client.UsageCPU{Seconds: &cpu, Measured: true, Source: "test"},
		GPU:                     client.UsageGPU{Measured: true, Source: "test"},
		ExecutionSeconds:        executionSeconds,
		WallSeconds:             executionSeconds + 1,
		IncrementalStorageBytes: 1000,
	}
}

func comparisonJob(t *testing.T, d *daemon, id, pipeline, outputCommit, manifestID, inputCommit string, version int, usage *client.JobUsage, qualityState string) *jobRec {
	t.Helper()
	rec := promotionTestJobRec(id, pipeline, outputCommit, manifestID, nil)
	rec.Version = version
	rec.SpecCommit = fmt.Sprintf("spec-%s-v%d", pipeline, version)
	rec.InputCommits = []string{inputCommit}
	rec.InputBindings = []inputBinding{{
		Path: []int{}, Key: "raw", Name: "raw", Repo: "raw", Branch: "master", Commit: inputCommit,
	}}
	if rec.Manifest != nil {
		rec.Manifest.Pipeline = pipeline
		rec.Manifest.PipelineVersion = version
		rec.Manifest.InputCommits = []string{inputCommit}
		rec.Manifest.Inputs = []client.ManifestInput{{
			Path: []int{}, Key: "raw", Name: "raw", Repo: "raw", Branch: "master", Commit: inputCommit,
		}}
	}
	spec := client.Pipeline{
		Name:         pipeline,
		OutputBranch: "master",
		Transform:    &client.Transform{Image: rec.Image, Cmd: []string{"sh", "-c", "true"}},
		Input:        &client.Input{Name: "raw", Repo: "raw", Branch: "master", Glob: "/*"},
	}
	plan, err := execution.BuildPlan(execution.ModeNormal, execution.BuildInput{
		Pipeline:        spec,
		PipelineVersion: version,
		SpecCommit:      rec.SpecCommit,
		ImageDigest:     rec.ImageDigest,
		Bindings:        []execution.Binding{{Path: []int{}, Key: "raw", Name: "raw", Repo: "raw", Branch: "master", Commit: inputCommit}},
	})
	if err != nil {
		t.Fatalf("build plan for %s: %v", id, err)
	}
	rec.ExecutionPlan = &plan
	rec.ExecutionPlanHash = plan.IdentityHash()
	if rec.Manifest != nil {
		rec.Manifest.ExecutionPlanHash = rec.ExecutionPlanHash
	}
	rec.Usage = usage
	if qualityState != "" {
		rec.Quality = &client.JobQuality{
			State:           qualityState,
			Passed:          qualityState == client.QualityStatePassed,
			ReportAvailable: true,
		}
	}
	promotionTestWriteJob(t, d, rec)
	return rec
}

func comparisonSaveQualityReport(t *testing.T, d *daemon, rec *jobRec, passed bool) {
	t.Helper()
	status := quality.StatusPassed
	reason := "quality check passed"
	if !passed {
		status = quality.StatusFailed
		reason = "quality check failed"
	}
	rep := quality.Report{
		SchemaVersion: quality.SchemaVersion,
		JobID:         rec.ID,
		Pipeline:      rec.Pipeline,
		OutputCommit:  rec.OutputCommit,
		Passed:        passed,
		Checks: []quality.CheckResult{{
			Name: "requiredPaths", Type: quality.TypeBuiltin, Status: status, Passed: passed, Reason: reason,
		}},
	}
	if err := quality.SaveReport(d.jobDir(rec.ID), rep); err != nil {
		t.Fatalf("save quality report for %s: %v", rec.ID, err)
	}
}

func comparisonPersistAssessment(t *testing.T, d *daemon, rec *jobRec, executionState string) {
	t.Helper()
	a := promotionTestPersistAssessment(t, d, rec, executionState)
	rec.AssessmentID = a.ID
	rec.AssessmentHash = a.AssessmentHash
	promotionTestWriteJob(t, d, rec)
}

func TestRevisionCompareUnchangedCompatibleRevision(t *testing.T) {
	d := newExplainTestDaemon(t)
	h := comparisonTestHandler(d)
	raw1 := promotionTestCommit(t, d, "raw", "master", promotionCommitOpts{Writes: map[string]string{"in.txt": "input"}})
	c1 := promotionTestCommit(t, d, "data", "master", promotionCommitOpts{Writes: map[string]string{
		"t.csv": "id,name\n1,Alice\n2,Bob\n", "notes.txt": "base",
	}})
	comparisonArchiveVersion(t, d, "data", 2)
	job := comparisonJob(t, d, "job-compatible", "data", c1.ID, "manifest-compatible", raw1.ID, 2,
		comparisonUsage(1, 10), client.QualityStatePassed)
	comparisonSaveQualityReport(t, d, job, true)
	comparisonPersistAssessment(t, d, job, stateSuccess)
	datasetTestPipeline(t, d, "consumer-master", &client.Input{Name: "data", Repo: "data", Branch: "master", Glob: "*"}, "consumer-master", false)

	var out client.RevisionComparison
	code := datasetTestGet(t, h, "/api/v1/datasets/compare?repo=data&ref=master&base=master", &out)
	if code != http.StatusOK {
		t.Fatalf("compare status = %d", code)
	}
	if out.SchemaVersion != client.RevisionComparisonSchemaVersion || out.Base == nil || out.Base.Commit != c1.ID ||
		out.Head.Commit != c1.ID || out.BaseSource != "explicit" || out.Truncated || !out.Complete {
		t.Fatalf("comparison header = %+v", out)
	}
	if out.Bounds.JobsLimit != datasetDefaultJobsLimit || out.Bounds.MaxFiles != dataset.DefaultProfileFiles ||
		out.Bounds.MaxRows != dataset.DefaultProfileRows || out.Bounds.MaxBytes != dataset.DefaultProfileBytes {
		t.Fatalf("comparison bounds = %+v", out.Bounds)
	}
	if out.Assessment.Base == nil || out.Assessment.Head == nil ||
		!out.Assessment.Head.Available || out.Assessment.Head.Origin != client.AssessmentOriginPersisted ||
		out.Assessment.Head.Classification != "production_ready" || !out.Assessment.Head.ProductionEligible {
		t.Fatalf("comparison assessment = %+v head=%+v", out.Assessment, out.Assessment.Head)
	}

	what := out.Answers.WhatChanged
	if what.Status != client.RevisionComparisonStatusUnchanged || what.RenameDetection != "none" ||
		what.Summary.TotalChanges != 0 || !what.Complete || len(what.Gaps) != 0 || len(what.Evidence) < 2 {
		t.Fatalf("whatChanged = %+v", what)
	}
	inputs := out.Answers.Inputs
	if inputs.Status != client.RevisionComparisonStatusUnchanged || inputs.Base == nil ||
		len(inputs.Changes) != 1 || inputs.Changes[0].Change != "unchanged" ||
		len(inputs.ChangedCommits) != 0 || len(inputs.MissingCommits) != 0 || !inputs.Complete {
		t.Fatalf("inputs = %+v", inputs)
	}
	pipeline := out.Answers.Pipeline
	if pipeline.Status != client.RevisionComparisonStatusUnchanged || pipeline.Base == nil ||
		len(pipeline.Changes) != 1 || pipeline.Changes[0].Change != "unchanged" || !pipeline.Complete {
		t.Fatalf("pipeline = %+v", pipeline)
	}
	schema := out.Answers.Schema
	if schema.Scope != comparisonSchemaScope || schema.Status != client.RevisionComparisonStatusUnchanged ||
		schema.Base == nil || schema.Head.Summary.TabularFiles != 1 ||
		len(schema.Delta.SchemaChanges) != 0 || schema.Delta.TotalBytesDelta != 0 || !schema.Complete {
		t.Fatalf("schema = %+v", schema)
	}
	qual := out.Answers.Quality
	if qual.Status != client.RevisionComparisonStatusUnchanged || qual.Base == nil ||
		qual.Base.Outcome != "passed" || qual.Head.Outcome != "passed" ||
		qual.Delta.OutcomeChanged || len(qual.Delta.ProducerChanges) != 1 ||
		qual.Delta.ProducerChanges[0].Change != "unchanged" || !qual.Complete {
		t.Fatalf("quality = %+v", qual)
	}
	cost := out.Answers.Cost
	if cost.Status != client.RevisionComparisonStatusUnchanged || cost.Base == nil ||
		cost.Assumptions.Source != client.CostAssumptionSourceDefault ||
		len(cost.Assumptions.Defaulted) != 8 || !cost.Head.Complete || !cost.Base.Complete ||
		!cost.Delta.Total.Available || cost.Delta.Total.Amount != 0 || !cost.Delta.MeasuredUsage.Available ||
		cost.Delta.MeasuredUsage.CPUSeconds != 0 || !cost.Complete {
		t.Fatalf("cost = %+v", cost)
	}
	promo := out.Answers.Promotion
	if promo.Status != client.RevisionComparisonStatusEligible || promo.HeadClassification != "production_ready" ||
		!promo.HeadProductionEligible || promo.Destination != nil || len(promo.AssessmentChanges) != 0 ||
		promo.Assessment.Head == nil || !promo.Complete {
		t.Fatalf("promotion = %+v", promo)
	}
	down := out.Answers.Downstream
	if down.Status != client.RevisionComparisonStatusAffected || down.Base == nil ||
		down.Head.EffectiveBranch != "master" || down.Delta.SameEffectiveBranch != true ||
		down.Delta.StaticPipelineSetsEqual != true || down.Delta.Note == "" ||
		len(down.Delta.PipelinesRetained) != 1 || down.Delta.PipelinesRetained[0] != "consumer-master" {
		t.Fatalf("downstream = %+v", down)
	}

	// Repeated comparisons over unchanged state are byte-identical.
	code1, raw1Body := comparisonGetRaw(t, h, "/api/v1/datasets/compare?repo=data&ref=master&base=master")
	code2, raw2Body := comparisonGetRaw(t, h, "/api/v1/datasets/compare?repo=data&ref=master&base=master")
	if code1 != http.StatusOK || code2 != http.StatusOK || !bytes.Equal(raw1Body, raw2Body) {
		t.Fatalf("comparison not deterministic: %d/%d", code1, code2)
	}
}

func TestRevisionCompareBreakingMultiProducerAndDestination(t *testing.T) {
	d := newExplainTestDaemon(t)
	h := comparisonTestHandler(d)
	raw1 := promotionTestCommit(t, d, "raw", "master", promotionCommitOpts{Writes: map[string]string{"in.txt": "one"}})
	raw2 := promotionTestCommit(t, d, "raw", "master", promotionCommitOpts{Writes: map[string]string{"in.txt": "two"}})
	baseCommit := promotionTestCommit(t, d, "data", "master", promotionCommitOpts{Writes: map[string]string{
		"t.csv": "id,name\n1,Alice\n", "removed.csv": "a\n1\n", "notes.txt": "base",
	}})
	promotionTestBranch(t, d, "data", "staging", baseCommit.ID)
	promotionTestBranch(t, d, "data", "production", baseCommit.ID)

	comparisonArchiveVersion(t, d, "data", 2)
	baseJob := comparisonJob(t, d, "job-base", "data", baseCommit.ID, "manifest-base", raw1.ID, 2,
		comparisonUsage(1, 10), client.QualityStatePassed)
	comparisonSaveQualityReport(t, d, baseJob, true)
	comparisonPersistAssessment(t, d, baseJob, stateSuccess)

	headCommit := promotionTestCommit(t, d, "data", "staging", promotionCommitOpts{
		Writes: map[string]string{
			"t.csv": "id,name,extra\n1,Alice,2\n", "added.csv": "x\n1\n",
		},
		Deletes: []string{"removed.csv", "notes.txt"},
	})
	comparisonArchiveVersion(t, d, "data", 3)
	comparisonArchiveVersion(t, d, "data", 1)
	headJobA := comparisonJob(t, d, "job-head-a", "data", headCommit.ID, "manifest-head-a", raw2.ID, 3,
		comparisonUsage(2, 20), client.QualityStateFailed)
	comparisonSaveQualityReport(t, d, headJobA, false)
	comparisonPersistAssessment(t, d, headJobA, stateFailure)
	headJobB := comparisonJob(t, d, "job-head-b", "data", headCommit.ID, "manifest-head-b", raw2.ID, 1,
		comparisonUsage(1, 15), client.QualityStatePassed)
	comparisonSaveQualityReport(t, d, headJobB, true)
	comparisonPersistAssessment(t, d, headJobB, stateSuccess)

	datasetTestPipeline(t, d, "consumer-master", &client.Input{Name: "data", Repo: "data", Branch: "master", Glob: "*"}, "consumer-master", false)
	datasetTestPipeline(t, d, "consumer-staging", &client.Input{Name: "data", Repo: "data", Branch: "staging", Glob: "*"}, "consumer-staging", false)

	path := "/api/v1/datasets/compare?repo=data&ref=staging&base=master&destination=data@production&currency=EUR&cpuHour=0.25"
	var out client.RevisionComparison
	if code := datasetTestGet(t, h, path, &out); code != http.StatusOK {
		t.Fatalf("compare status = %d", code)
	}
	if out.Base == nil || out.Base.Commit != baseCommit.ID || out.Head.Commit != headCommit.ID ||
		out.BaseSource != "explicit" || out.Assessment.Base == nil || out.Assessment.Head == nil {
		t.Fatalf("comparison header = %+v", out)
	}
	headAssess := out.Assessment.Head
	if !headAssess.Available || headAssess.Classification != "execution_failed" || headAssess.ProductionEligible {
		t.Fatalf("head assessment = %+v", headAssess)
	}

	what := out.Answers.WhatChanged
	if what.Status != client.RevisionComparisonStatusChanged ||
		what.Summary.Added != 1 || what.Summary.Modified != 1 || what.Summary.Deleted != 2 ||
		what.Summary.TotalChanges != 4 {
		t.Fatalf("whatChanged = %+v", what)
	}
	inputs := out.Answers.Inputs
	if inputs.Status != client.RevisionComparisonStatusChanged || inputs.Base == nil ||
		len(inputs.Changes) < 3 || len(inputs.ChangedCommits) != 2 {
		t.Fatalf("inputs = %+v", inputs)
	}
	commitChanges := map[string]string{}
	for i, ch := range inputs.ChangedCommits {
		if i > 0 && inputs.ChangedCommits[i-1].Commit > ch.Commit {
			t.Fatalf("changedCommits not sorted: %+v", inputs.ChangedCommits)
		}
		commitChanges[ch.Commit] = ch.Change
	}
	if commitChanges[raw1.ID] != "removed" || commitChanges[raw2.ID] != "added" {
		t.Fatalf("changedCommits = %+v", inputs.ChangedCommits)
	}
	pipeline := out.Answers.Pipeline
	if pipeline.Status != client.RevisionComparisonStatusChanged || pipeline.Base == nil ||
		len(pipeline.Head.Producers) != 2 || len(pipeline.Changes) != 2 {
		t.Fatalf("pipeline = %+v", pipeline)
	}
	if pipeline.Changes[0].Pipeline != "data" || pipeline.Changes[0].Change != "changed" ||
		len(pipeline.Changes[0].ChangedFields) == 0 || pipeline.Changes[1].Change != "added" {
		t.Fatalf("pipeline changes = %+v", pipeline.Changes)
	}
	foundVersionField := false
	for _, f := range pipeline.Changes[0].Fields {
		if f.Field == "pipelineVersion" {
			foundVersionField = true
			if f.Base != "2" || f.Head != "3" || !f.Changed {
				t.Fatalf("pipelineVersion field = %+v", f)
			}
		}
	}
	if !foundVersionField {
		t.Fatalf("pipeline change missing fixed fields: %+v", pipeline.Changes[0].Fields)
	}

	schema := out.Answers.Schema
	if schema.Status != client.RevisionComparisonStatusChanged || schema.Scope != comparisonSchemaScope ||
		schema.Base == nil || schema.Base.Summary.TabularFiles != 2 || schema.Head.Summary.TabularFiles != 2 {
		t.Fatalf("schema = %+v", schema)
	}
	schemaKinds := map[string]bool{}
	for _, ch := range schema.Delta.SchemaChanges {
		schemaKinds[ch.Path+":"+ch.Kind+":"+ch.Column] = true
	}
	if !schemaKinds["added.csv:added_file:"] || !schemaKinds["removed.csv:removed_file:"] ||
		!schemaKinds["t.csv:added_column:extra"] {
		t.Fatalf("schema changes = %+v", schema.Delta.SchemaChanges)
	}

	qual := out.Answers.Quality
	if qual.Status != client.RevisionComparisonStatusChanged || qual.Base == nil ||
		qual.Base.Outcome != "passed" || qual.Head.Outcome != "failed" || !qual.Delta.OutcomeChanged ||
		len(qual.Delta.ProducerChanges) != 2 {
		t.Fatalf("quality = %+v", qual)
	}
	if qual.Delta.ProducerChanges[0].Change != "changed" ||
		qual.Delta.ProducerChanges[0].BaseState != "passed" || qual.Delta.ProducerChanges[0].HeadState != "failed" ||
		qual.Delta.ProducerChanges[1].Change != "added" {
		t.Fatalf("quality producer changes = %+v", qual.Delta.ProducerChanges)
	}

	cost := out.Answers.Cost
	if cost.Status != client.RevisionComparisonStatusChanged || cost.Base == nil ||
		cost.Assumptions.Currency != "EUR" || cost.Assumptions.CPUHour != 0.25 ||
		cost.Assumptions.Source != client.CostAssumptionSourceMixed ||
		len(cost.Head.Items) != 2 || !cost.Head.Complete || !cost.Base.Complete ||
		!cost.Delta.Total.Available || cost.Delta.Total.Amount <= 0 ||
		!cost.Delta.MeasuredUsage.Available ||
		cost.Delta.MeasuredUsage.CPUSeconds != 2 || cost.Delta.MeasuredUsage.ExecutionSeconds != 25 {
		t.Fatalf("cost = %+v assumptions=%+v", cost, cost.Assumptions)
	}
	if len(cost.Notes) == 0 || len(cost.Evidence) == 0 {
		t.Fatalf("cost notes/evidence = %+v", cost)
	}

	promo := out.Answers.Promotion
	if promo.Status != client.RevisionComparisonStatusBlocked || promo.HeadClassification != "execution_failed" ||
		promo.HeadProductionEligible || promo.Destination == nil ||
		promo.Destination.Ref != "data@production" || promo.Destination.Repo != "data" ||
		promo.Destination.Branch != "production" || promo.Destination.PlanHash == "" ||
		promo.Destination.Applyable || len(promo.Destination.Blocking) == 0 ||
		promo.Destination.ResultRevision != headCommit.ID ||
		promo.Destination.ExpectedDestinationHead != baseCommit.ID ||
		promo.Destination.RollbackRevision == nil || *promo.Destination.RollbackRevision != baseCommit.ID ||
		promo.Destination.DestinationPolicySource == "" ||
		promo.Destination.Validation.Outcome == "" {
		t.Fatalf("promotion = %+v destination=%+v", promo, promo.Destination)
	}
	if len(promo.AssessmentChanges) < 2 || promo.AssessmentChanges[0].Field != "classification" ||
		promo.AssessmentChanges[0].Base != "production_ready" || promo.AssessmentChanges[0].Head != "execution_failed" {
		t.Fatalf("assessment changes = %+v", promo.AssessmentChanges)
	}
	foundPlanEvidence := false
	for _, ev := range promo.Evidence {
		if ev.Kind == "promotion-plan" && ev.ID == promo.Destination.PlanHash {
			foundPlanEvidence = true
		}
	}
	if !foundPlanEvidence {
		t.Fatalf("promotion evidence missing plan reference: %+v", promo.Evidence)
	}

	down := out.Answers.Downstream
	if down.Status != client.RevisionComparisonStatusAffected || down.Base == nil ||
		down.Base.EffectiveBranch != "master" || down.Head.EffectiveBranch != "staging" ||
		down.Delta.SameEffectiveBranch || len(down.Delta.PipelinesAdded) != 1 ||
		down.Delta.PipelinesAdded[0] != "consumer-staging" ||
		len(down.Delta.PipelinesRemoved) != 1 || down.Delta.PipelinesRemoved[0] != "consumer-master" ||
		down.Destination == nil || down.Destination.Repo != "data" || down.Destination.Branch != "production" ||
		down.Destination.DeliveryAction == "" {
		t.Fatalf("downstream = %+v destination=%+v", down, down.Destination)
	}
	if out.Truncated || !out.Complete || len(out.Gaps) != 0 {
		t.Fatalf("comparison completeness = truncated=%t complete=%t gaps=%+v", out.Truncated, out.Complete, out.Gaps)
	}

	// Default base resolution uses the head commit's parent.
	var parent client.RevisionComparison
	if code := datasetTestGet(t, h, "/api/v1/datasets/compare?repo=data&ref=staging", &parent); code != http.StatusOK {
		t.Fatalf("parent compare status = %d", code)
	}
	if parent.BaseSource != "parent" || parent.Base == nil || parent.Base.Commit != baseCommit.ID {
		t.Fatalf("parent compare base = %+v source=%q", parent.Base, parent.BaseSource)
	}
}

func TestRevisionCompareMissingEvidenceFailClosedAndExternalRoot(t *testing.T) {
	d := newExplainTestDaemon(t)
	h := comparisonTestHandler(d)
	_ = promotionTestCommit(t, d, "raw", "master", promotionCommitOpts{Writes: map[string]string{"in.txt": "one"}})
	baseCommit := promotionTestCommit(t, d, "data", "master", promotionCommitOpts{Writes: map[string]string{
		"t.csv": "id\n1\n",
	}})
	headCommit := promotionTestCommit(t, d, "data", "master", promotionCommitOpts{Writes: map[string]string{
		"t.csv": "id\n1\n2\n", "second.csv": "x\n1\n",
	}})
	comparisonArchiveVersion(t, d, "data", 2)
	const missingInput = "deadbeefdeadbeef"
	job := comparisonJob(t, d, "job-missing", "data", headCommit.ID, "manifest-missing", missingInput, 2,
		nil, "")
	comparisonPersistAssessment(t, d, job, stateSuccess)
	if err := os.Remove(assessment.Path(assessment.Root(d.state), job.ID)); err != nil {
		t.Fatalf("remove persisted assessment: %v", err)
	}

	// Bounded adversarial inputs: maxFiles=1 with two tabular files, missing
	// input commit, missing usage, and a deleted referenced assessment.
	path := "/api/v1/datasets/compare?repo=data&ref=" + headCommit.ID + "&base=" + baseCommit.ID + "&maxFiles=1&maxRows=10&maxBytes=10000"
	var out client.RevisionComparison
	if code := datasetTestGet(t, h, path, &out); code != http.StatusOK {
		t.Fatalf("missing-evidence compare status = %d", code)
	}
	if out.Base == nil || out.Base.Commit != baseCommit.ID || out.Head.Commit != headCommit.ID {
		t.Fatalf("comparison header = %+v", out)
	}
	inputs := out.Answers.Inputs
	if inputs.Status != client.RevisionComparisonStatusUnknown || len(inputs.MissingCommits) != 1 ||
		inputs.MissingCommits[0] != missingInput {
		t.Fatalf("inputs = %+v", inputs)
	}
	hasGap := func(gaps []client.DatasetGap, code string) bool {
		for _, g := range gaps {
			if g.Code == code {
				return true
			}
		}
		return false
	}
	if !hasGap(inputs.Gaps, "missing_input_commit") {
		t.Fatalf("inputs missing gap: %+v", inputs.Gaps)
	}
	schema := out.Answers.Schema
	if schema.Status != client.RevisionComparisonStatusUnknown || !schema.Truncated || schema.Complete ||
		!hasGap(schema.Gaps, "budget_files") {
		t.Fatalf("schema = %+v", schema)
	}
	cost := out.Answers.Cost
	if cost.Status != client.RevisionComparisonStatusUnknown || cost.Head.Complete ||
		len(cost.Head.MissingUsageJobs) != 1 || cost.Head.MissingUsageJobs[0] != job.ID ||
		!hasGap(cost.Gaps, usageMissingReason) {
		t.Fatalf("cost = %+v", cost)
	}
	promo := out.Answers.Promotion
	if promo.Status != client.RevisionComparisonStatusUnknown || promo.Complete ||
		!hasGap(promo.Gaps, "assessment_unavailable") {
		t.Fatalf("promotion = %+v", promo)
	}
	if out.Complete || !out.Truncated {
		t.Fatalf("top comparison completeness = complete:%t truncated:%t gaps=%+v", out.Complete, out.Truncated, out.Gaps)
	}

	// External root revision with no base: every section is explicitly
	// not applicable (or none for downstream) and never fabricated as passed.
	external := promotionTestCommit(t, d, "external", "master", promotionCommitOpts{Writes: map[string]string{"f.txt": "x"}})
	var ext client.RevisionComparison
	if code := datasetTestGet(t, h, "/api/v1/datasets/compare?repo=external&ref="+external.ID, &ext); code != http.StatusOK {
		t.Fatalf("external compare status = %d", code)
	}
	if ext.Base != nil || ext.BaseSource != "none" || ext.Assessment.Head == nil ||
		ext.Assessment.Head.Origin != client.AssessmentOriginExternal ||
		ext.Assessment.Head.Classification != "external" || ext.Assessment.Head.Available {
		t.Fatalf("external header = %+v assessment=%+v", ext, ext.Assessment.Head)
	}
	if ext.Answers.WhatChanged.Status != client.RevisionComparisonStatusNotApplicable ||
		ext.Answers.Inputs.Status != client.RevisionComparisonStatusNotApplicable ||
		ext.Answers.Pipeline.Status != client.RevisionComparisonStatusNotApplicable ||
		ext.Answers.Schema.Status != client.RevisionComparisonStatusNotApplicable ||
		ext.Answers.Quality.Status != client.RevisionComparisonStatusNotApplicable ||
		ext.Answers.Cost.Status != client.RevisionComparisonStatusNotApplicable ||
		ext.Answers.Promotion.Status != client.RevisionComparisonStatusNotApplicable ||
		ext.Answers.Downstream.Status != client.RevisionComparisonStatusNone {
		t.Fatalf("external statuses = %+v", ext.Answers)
	}
	if ext.Answers.Promotion.Destination != nil || ext.Answers.Cost.Base != nil || ext.Answers.Downstream.Base != nil {
		t.Fatalf("external null pointers = %+v", ext.Answers)
	}
	if !ext.Complete || ext.Truncated || len(ext.Gaps) != 0 {
		t.Fatalf("external completeness = complete:%t truncated:%t gaps=%+v", ext.Complete, ext.Truncated, ext.Gaps)
	}
}

func TestRevisionCompareValidationErrors(t *testing.T) {
	d := newExplainTestDaemon(t)
	h := comparisonTestHandler(d)
	_ = promotionTestCommit(t, d, "data", "master", promotionCommitOpts{Writes: map[string]string{"a.txt": "x"}})
	cases := []string{
		"/api/v1/datasets/compare",
		"/api/v1/datasets/compare?repo=data",
		"/api/v1/datasets/compare?ref=master",
		"/api/v1/datasets/compare?repo=data&ref=master&jobsLimit=-1",
		"/api/v1/datasets/compare?repo=data&ref=master&maxFiles=-1",
		"/api/v1/datasets/compare?repo=data&ref=master&maxRows=-1",
		"/api/v1/datasets/compare?repo=data&ref=master&maxBytes=-1",
		"/api/v1/datasets/compare?repo=data&ref=master&base=other@master",
		"/api/v1/datasets/compare?repo=data&ref=master&destination=repo@",
		"/api/v1/datasets/compare?repo=data&ref=master&cpuHour=-1",
	}
	for _, path := range cases {
		if code := datasetTestGet(t, h, path, nil); code != http.StatusBadRequest {
			t.Fatalf("GET %s status=%d want=400", path, code)
		}
	}
	if code := datasetTestGet(t, h, "/api/v1/datasets/compare?repo=missing&ref=master", nil); code != http.StatusNotFound {
		t.Fatalf("missing repo status=%d want=404", code)
	}
	if code := datasetTestGet(t, h, "/api/v1/datasets/compare?repo=data&ref=master&destination=data@missing", nil); code != http.StatusNotFound {
		t.Fatalf("missing destination status=%d want=404", code)
	}
}
