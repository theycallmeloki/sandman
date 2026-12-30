package main

// State-transition and administration tests for the extracted
// pipeline_state.go, state_admin.go, and job_store.go lifecycle seams.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"sandman/client"
)

func TestPipelineStateTransitionHelpersPersistScopedChanges(t *testing.T) {
	d := newPersistenceDaemon(t)
	pl := persistencePipeline("state-pipe")
	if err := d.savePipeline(&pl); err != nil {
		t.Fatalf("save pipeline: %v", err)
	}
	load := func() *pipelineRec {
		t.Helper()
		rec, err := d.loadPipeline(pl.Pipeline.Name)
		if err != nil {
			t.Fatalf("load pipeline: %v", err)
		}
		return rec
	}

	d.markPipelineFailed(pl.Pipeline.Name, "boom")
	if rec := load(); rec.State != stateFailure || rec.Reason != "boom" {
		t.Fatalf("after markPipelineFailed = state %q reason %q", rec.State, rec.Reason)
	}
	// Running is only the placement-outage recovery transition; it must not
	// clear a durable pipeline failure.
	d.markPipelineRunning(pl.Pipeline.Name)
	if rec := load(); rec.State != stateFailure || rec.Reason != "boom" {
		t.Fatalf("markPipelineRunning changed failure state = %q reason %q", rec.State, rec.Reason)
	}

	d.markPipelineCrashed(pl.Pipeline.Name, "host unplaceable")
	if rec := load(); rec.State != stateCrashed || rec.Reason != "host unplaceable" {
		t.Fatalf("after markPipelineCrashed = state %q reason %q", rec.State, rec.Reason)
	}
	d.markPipelineRunning(pl.Pipeline.Name)
	if rec := load(); rec.State != stateRunning || rec.Reason != "" {
		t.Fatalf("after markPipelineRunning = state %q reason %q", rec.State, rec.Reason)
	}

	q := &client.JobQuality{
		State:        client.QualityStateFailed,
		Passed:       false,
		Reason:       "missing required file",
		FailedChecks: []string{"missing.txt"},
		Quarantine:   &client.QualityQuarantineEvidence{Enabled: true, Policy: "fail"},
	}
	d.recordPipelineQuality(pl.Pipeline.Name, q)
	q.Reason = "mutated"
	q.FailedChecks[0] = "mutated"
	q.Quarantine.Policy = "mutated"
	rec := load()
	if rec.State != stateRunning {
		t.Fatalf("recordPipelineQuality changed scheduling state to %q", rec.State)
	}
	if rec.LastQuality == nil || rec.LastQuality.Passed || rec.LastQuality.Reason != "missing required file" ||
		len(rec.LastQuality.FailedChecks) != 1 || rec.LastQuality.FailedChecks[0] != "missing.txt" ||
		rec.LastQuality.Quarantine == nil || rec.LastQuality.Quarantine.Policy != "fail" {
		t.Fatalf("recordPipelineQuality did not clone durable quality: %+v", rec.LastQuality)
	}
	d.recordPipelineQuality(pl.Pipeline.Name, nil)
	d.recordPipelineQuality("", q)
	d.recordPipelineQuality("missing-pipeline", q)
	if again := load(); again.LastQuality == nil || again.LastQuality.Passed || again.LastQuality.Reason != "missing required file" {
		t.Fatalf("nil/unknown quality call altered pipeline quality: %+v", again.LastQuality)
	}

	d.markPipelineFailed(pl.Pipeline.Name, "git clone: repository unreachable")
	if d.clearPipelineFailure(pl.Pipeline.Name, "output repo missing") {
		t.Fatal("clearPipelineFailure cleared an unrelated failure prefix")
	}
	if rec := load(); rec.State != stateFailure || rec.Reason != "git clone: repository unreachable" {
		t.Fatalf("nonmatching clear changed pipeline = %q %q", rec.State, rec.Reason)
	}
	if !d.clearPipelineFailure(pl.Pipeline.Name, "git clone: ") {
		t.Fatal("clearPipelineFailure refused a matching failure prefix")
	}
	if rec := load(); rec.State != stateRunning || rec.Reason != "" {
		t.Fatalf("matching clear left pipeline = state %q reason %q", rec.State, rec.Reason)
	}
	d.markPipelineFailed(pl.Pipeline.Name, "output repository missing")
	if d.clearPipelineFailure(pl.Pipeline.Name, "git clone: ") {
		t.Fatal("clearPipelineFailure cleared a persistent failure prefix")
	}

	stopped := persistencePipeline("stopped-state-pipe")
	stopped.State = statePaused
	stopped.Stopped = true
	if err := d.savePipeline(&stopped); err != nil {
		t.Fatalf("save stopped pipeline: %v", err)
	}
	d.markPipelineFailed(stopped.Pipeline.Name, "ignored")
	d.markPipelineCrashed(stopped.Pipeline.Name, "ignored")
	srec, err := d.loadPipeline(stopped.Pipeline.Name)
	if err != nil {
		t.Fatal(err)
	}
	if srec.State != statePaused || srec.Reason != "" || !srec.Stopped {
		t.Fatalf("state helper mutated stopped pipeline: %+v", srec)
	}
}

func TestCheckMetadataCorruptionAbortsResetUntilRepaired(t *testing.T) {
	d := newHealthTestDaemon(t)
	pl := persistencePipeline("meta-pipe")
	if err := d.savePipeline(&pl); err != nil {
		t.Fatalf("seed pipeline: %v", err)
	}
	job := &jobRec{
		ID: "meta-job", Pipeline: "meta-pipe", State: stateQueued,
		InputCommits: []string{"meta-input"},
	}
	if err := d.saveJob(job); err != nil {
		t.Fatalf("seed job: %v", err)
	}
	if err := d.checkMetadata(); err != nil {
		t.Fatalf("healthy metadata rejected: %v", err)
	}
	pipelinePath := d.pipelinePath(pl.Pipeline.Name)
	jobPath := filepath.Join(d.jobDir(job.ID), "job.json")
	pipelineBytes, err := os.ReadFile(pipelinePath)
	if err != nil {
		t.Fatal(err)
	}
	jobBytes, err := os.ReadFile(jobPath)
	if err != nil {
		t.Fatal(err)
	}
	restoreFiles := func() {
		if err := os.WriteFile(pipelinePath, pipelineBytes, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(jobPath, jobBytes, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	assertCorrupt := func(name, want string) {
		t.Helper()
		err := d.checkMetadata()
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("%s: checkMetadata error = %v, want %q", name, err, want)
		}
		if err := d.reset(); err == nil || !strings.Contains(err.Error(), "reset aborted") {
			t.Fatalf("%s: reset error = %v, want aborted corruption refusal", name, err)
		}
		if _, err := os.Stat(pipelinePath); err != nil {
			t.Fatalf("%s: aborted reset removed pipeline metadata: %v", name, err)
		}
		if _, err := os.Stat(jobPath); err != nil {
			t.Fatalf("%s: aborted reset removed job metadata: %v", name, err)
		}
	}

	if err := os.WriteFile(pipelinePath, []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	assertCorrupt("corrupt pipeline", "pipeline record")
	if err := os.WriteFile(pipelinePath, pipelineBytes, 0o644); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(jobPath, []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	assertCorrupt("corrupt job", "job record")
	if err := os.WriteFile(jobPath, jobBytes, 0o644); err != nil {
		t.Fatal(err)
	}

	dispDir := filepath.Join(d.dispositionsRoot(), "0123456789abcdef")
	if err := os.MkdirAll(dispDir, 0o755); err != nil {
		t.Fatal(err)
	}
	badDisp := filepath.Join(dispDir, "job-bad.json")
	if err := os.WriteFile(badDisp, []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	assertCorrupt("corrupt disposition", "producer disposition")
	if err := os.RemoveAll(dispDir); err != nil {
		t.Fatal(err)
	}
	restoreFiles()
	if err := d.checkMetadata(); err != nil {
		t.Fatalf("repaired metadata rejected: %v", err)
	}

	if err := d.reset(); err != nil {
		t.Fatalf("reset after repair: %v", err)
	}
	if _, err := os.Stat(filepath.Join(d.state, "pipelines")); !os.IsNotExist(err) {
		t.Fatalf("reset left pipelines root behind: %v", err)
	}
	if _, err := os.Stat(filepath.Join(d.state, "jobs")); !os.IsNotExist(err) {
		t.Fatalf("reset left jobs root behind: %v", err)
	}
	if _, err := os.Stat(filepath.Join(d.state, "repos")); err != nil {
		t.Fatalf("reset did not recreate repos root: %v", err)
	}
	if _, err := os.Stat(d.store.RepoDir("spec")); err != nil {
		t.Fatalf("reset did not recreate internal spec repo: %v", err)
	}
	if d.hasRunningJobWithInputs("meta-pipe", []client.Commit{{ID: "meta-input"}}) {
		t.Fatal("reset left the active job index populated")
	}
}

func TestJobStoreRejectsInvalidPlanAndIsolatesHistoricalFailure(t *testing.T) {
	d := newHealthTestDaemon(t)
	if err := d.store.CreateRepo("p"); err != nil {
		t.Fatalf("create repo p: %v", err)
	}
	outCommit := propCommit(t, d.store, "p", "master", map[string]string{"out.txt": "O"}, nil)
	_, _, failedBefore := d.healthTrackerSnapshot()

	badLive := &jobRec{
		ID: "job-bad-plan-live", Pipeline: "p", State: stateQueued,
		ExecutionPlanHash: "hash-without-plan",
	}
	if err := d.saveJob(badLive); err == nil || !strings.Contains(err.Error(), "without executionPlan") {
		t.Fatalf("saveJob invalid plan err = %v, want without executionPlan", err)
	}
	if _, err := os.Stat(filepath.Join(d.jobDir(badLive.ID), "job.json")); !os.IsNotExist(err) {
		t.Fatalf("invalid plan wrote a job record: %v", err)
	}
	_, _, failedAfterLive := d.healthTrackerSnapshot()
	if failedAfterLive != failedBefore+1 {
		t.Fatalf("live save failure metadata counter = %d, want %d", failedAfterLive, failedBefore+1)
	}

	badHist := &jobRec{
		ID: "job-bad-plan-hist", Pipeline: "p", State: stateQueued,
		ReplayOf: "orig-job", ReplayMode: "full",
		ExecutionPlanHash: "hash-without-plan",
	}
	if err := d.saveJob(badHist); err == nil || !strings.Contains(err.Error(), "without executionPlan") {
		t.Fatalf("historical saveJob invalid plan err = %v, want without executionPlan", err)
	}
	_, _, failedAfterHist := d.healthTrackerSnapshot()
	if failedAfterHist != failedAfterLive {
		t.Fatalf("historical save failure mutated live metadata counter: %d -> %d", failedAfterLive, failedAfterHist)
	}

	good := &jobRec{
		ID: "job-write-ok", Pipeline: "p", State: stateQueued,
		OutputCommit: outCommit.ID, InputCommits: []string{"in-1"},
		DatumResults: map[string]datumState{
			"d1": {Hash: "h1", Outcome: stateSuccess},
			"d2": {Hash: "h2", Outcome: stateSuccess, OutputCommit: "carried-proof"},
		},
	}
	if err := d.saveJob(good); err != nil {
		t.Fatalf("saveJob healthy record: %v", err)
	}
	if good.DatumResults["d1"].OutputCommit != outCommit.ID {
		t.Fatalf("saveJob did not stamp output commit on datum result: %+v", good.DatumResults["d1"])
	}
	if good.DatumResults["d2"].OutputCommit != "carried-proof" {
		t.Fatalf("saveJob overwrote carried datum output commit: %+v", good.DatumResults["d2"])
	}
	if files, err := filepath.Glob(filepath.Join(d.jobDir(good.ID), "job.json*.tmp")); err != nil || len(files) != 0 {
		t.Fatalf("unexpected staging files %v, err %v", files, err)
	}
	loaded, err := d.loadJobRec(good.ID)
	if err != nil {
		t.Fatalf("load healthy record: %v", err)
	}
	if loaded.State != stateQueued || loaded.OutputCommit != outCommit.ID ||
		loaded.DatumResults["d1"].OutputCommit != outCommit.ID ||
		loaded.DatumResults["d2"].OutputCommit != "carried-proof" {
		t.Fatalf("loaded healthy record = %+v", loaded)
	}
}
