package main

// Persistence-failure pins for authoritative persistence writes:
//
//   - saveDedup returns a real error (its callers wrap/log it as the
//     rebuildable fail-open table it is);
//   - execute/service/spout job-persistence failures cannot be swallowed:
//     the job stops and the pipeline records a durable failure when possible;
//   - pipeline mutation and manual-run call sites propagate save errors;
//   - transaction rollback restore failures are surfaced instead of silently
//     dropping the journal;
//   - archiveVersion propagates its write errors.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"sandman/client"
	"sandman/internal/store"
)

func newPersistenceDaemon(t *testing.T) *daemon {
	t.Helper()
	dir := t.TempDir()
	return &daemon{
		state:   dir,
		name:    "persist-test",
		store:   store.New(filepath.Join(dir, "store")),
		runner:  &processRunner{},
		running: map[string]*runningJob{},
	}
}

func persistencePipeline(name string) pipelineRec {
	return pipelineRec{
		Pipeline: client.Pipeline{
			Name:      name,
			Transform: &client.Transform{Image: "alpine"},
		},
		State:   stateRunning,
		Version: 1,
	}
}

func assertPipelineFailureRecorded(t *testing.T, d *daemon, name, wantSubstr string) {
	t.Helper()
	rec, err := d.loadPipeline(name)
	if err != nil {
		t.Fatalf("load pipeline %q after persistence failure: %v", name, err)
	}
	if rec.State != stateFailure {
		t.Fatalf("pipeline %q state = %q, want failure (reason %q)", name, rec.State, rec.Reason)
	}
	if !strings.Contains(rec.Reason, wantSubstr) {
		t.Fatalf("pipeline %q failure reason = %q, want substring %q", name, rec.Reason, wantSubstr)
	}
}

// TestSaveDedupReturnsErrorInsteadOfSilentlyDropping pins that the dedup
// write no longer swallows marshal/IO errors: the rebuildable table is still
// allowed to fail open, but the error is observable to its callers.
func TestSaveDedupReturnsErrorInsteadOfSilentlyDropping(t *testing.T) {
	d := newPersistenceDaemon(t)
	m := map[string]datumState{
		"datum-a": {Hash: "h1", Outcome: stateSuccess},
	}
	if err := d.saveDedup("pipe", m); err != nil {
		t.Fatalf("saveDedup healthy write: %v", err)
	}
	if got := d.loadDedup("pipe")["datum-a"]; got.Outcome != stateSuccess || got.Hash != "h1" {
		t.Fatalf("dedup round trip = %+v, want datum-a success/h1", got)
	}

	// Make the dedup directory path a regular file: MkdirAll fails with
	// ENOTDIR for every user, including root.
	dedupDir := filepath.Join(d.state, "dedup")
	if err := os.RemoveAll(dedupDir); err != nil {
		t.Fatalf("remove dedup dir: %v", err)
	}
	if err := os.WriteFile(dedupDir, []byte("not a directory"), 0o644); err != nil {
		t.Fatalf("obstruct dedup dir: %v", err)
	}
	err := d.saveDedup("pipe", m)
	if err == nil {
		t.Fatal("saveDedup succeeded over an obstructed dedup directory")
	}
	if !strings.Contains(err.Error(), "dedup") {
		t.Fatalf("saveDedup error = %q, want dedup context", err)
	}
}

// TestJobStartPersistenceFailureRecordsPipelineFailure exercises the shared
// terminal/worker paths in execute.go, service.go, and spout.go: when the
// initial job record cannot be persisted, the worker must not proceed and
// must make the loss observable as a durable pipeline failure.
func TestJobStartPersistenceFailureRecordsPipelineFailure(t *testing.T) {
	cases := []struct {
		name string
		run  func(d *daemon, pl pipelineRec, id string, rj *runningJob)
	}{
		{
			name: "execute",
			run: func(d *daemon, pl pipelineRec, id string, rj *runningJob) {
				d.runJob(pl, nil, id, "", nil, rj)
			},
		},
		{
			name: "service",
			run: func(d *daemon, pl pipelineRec, id string, rj *runningJob) {
				d.runServiceJob(pl, id, rj)
			},
		},
		{
			name: "spout",
			run: func(d *daemon, pl pipelineRec, id string, rj *runningJob) {
				d.runSpoutJob(pl, id, rj)
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := newPersistenceDaemon(t)
			pl := persistencePipeline("pipe-" + tc.name)
			if err := d.savePipeline(&pl); err != nil {
				t.Fatalf("seed pipeline: %v", err)
			}
			id := "job-persist-" + tc.name
			// Obstruct the specific job record path with a directory:
			// MkdirAll of the job dir and its out/serve dirs still succeeds,
			// but saveJob's rename onto job.json fails deterministically.
			jobDir := filepath.Join(d.state, "jobs", id)
			if err := os.MkdirAll(filepath.Join(jobDir, "job.json"), 0o755); err != nil {
				t.Fatalf("obstruct job record: %v", err)
			}
			rj := d.registerRunning(id, pl.Pipeline.Name)
			tc.run(d, pl, id, rj)
			d.jobsMu.Lock()
			_, stillRunning := d.running[id]
			d.jobsMu.Unlock()
			if stillRunning {
				t.Fatalf("job %s remained registered after persistence failure", id)
			}
			assertPipelineFailureRecorded(t, d, pl.Pipeline.Name, "queued")
		})
	}
}

// TestManualRunPropagatesJobPersistFailure pins pipeline.go's manual run
// path: an unwritable jobs directory must return an error, not report a
// phantom job as if it were durably created.
func TestManualRunPropagatesJobPersistFailure(t *testing.T) {
	d := newPersistenceDaemon(t)
	if err := d.store.CreateRepo("src"); err != nil {
		t.Fatalf("create src repo: %v", err)
	}
	cm, err := d.store.StartCommit("src", defaultBranch, "")
	if err != nil {
		t.Fatalf("start commit: %v", err)
	}
	if err := d.store.OverwriteFile(cm.ID, "a.txt", []byte("payload")); err != nil {
		t.Fatalf("write commit: %v", err)
	}
	if _, err := d.store.FinishCommit(cm.ID, "", false); err != nil {
		t.Fatalf("finish commit: %v", err)
	}
	pl := pipelineRec{
		Pipeline: client.Pipeline{
			Name:      "manual-pipe",
			Transform: &client.Transform{Image: "alpine"},
			Input:     &client.Input{Repo: "src", Branch: defaultBranch, Glob: "/*"},
		},
		State:   stateRunning,
		Version: 1,
	}
	if err := d.savePipeline(&pl); err != nil {
		t.Fatalf("save pipeline: %v", err)
	}
	// Obstruct the whole jobs directory as a regular file: jobDir MkdirAll
	// fails with ENOTDIR for every user.
	jobsPath := filepath.Join(d.state, "jobs")
	if err := os.RemoveAll(jobsPath); err != nil {
		t.Fatalf("remove jobs dir: %v", err)
	}
	if err := os.WriteFile(jobsPath, []byte("not a directory"), 0o644); err != nil {
		t.Fatalf("obstruct jobs dir: %v", err)
	}
	if _, err := d.runPipeline("manual-pipe", nil, ""); err == nil {
		t.Fatal("runPipeline returned nil over an unwritable jobs directory")
	} else if !strings.Contains(err.Error(), "persist manual job") {
		t.Fatalf("runPipeline error = %q, want persist manual job context", err)
	}
}

// TestSpawnJobRefusalPersistenceFailureRecorded pins spawnJob's synchronous
// preflight-refusal save: if that job record cannot be persisted, the
// pipeline failure is durably observable.
func TestSpawnJobRefusalPersistenceFailureRecorded(t *testing.T) {
	d := newPersistenceDaemon(t)
	pl := pipelineRec{
		Pipeline: client.Pipeline{
			Name:      "preflight-pipe",
			Transform: &client.Transform{Image: "alpine"},
			Requires:  &client.ContextRequires{Pack: "absent-pack@master", Subject: "subject"},
		},
		State:   stateRunning,
		Version: 1,
	}
	if err := d.savePipeline(&pl); err != nil {
		t.Fatalf("save pipeline: %v", err)
	}
	jobsPath := filepath.Join(d.state, "jobs")
	if err := os.RemoveAll(jobsPath); err != nil {
		t.Fatalf("remove jobs dir: %v", err)
	}
	if err := os.WriteFile(jobsPath, []byte("not a directory"), 0o644); err != nil {
		t.Fatalf("obstruct jobs dir: %v", err)
	}
	_ = d.spawnJob(&pl, nil, "", "", nil)
	assertPipelineFailureRecorded(t, d, pl.Pipeline.Name, "persist context preflight failure")
}

// TestPipelineMutationPropagatesSaveFailure pins stopPipeline's durable
// save: an atomic write failure must be returned to the caller.
func TestPipelineMutationPropagatesSaveFailure(t *testing.T) {
	d := newPersistenceDaemon(t)
	pl := persistencePipeline("stop-pipe")
	if err := d.savePipeline(&pl); err != nil {
		t.Fatalf("save pipeline: %v", err)
	}
	// Obstruct savePipeline's tmp file path so the load succeeds but the
	// durable replace fails.
	if err := os.MkdirAll(d.pipelinePath(pl.Pipeline.Name)+".tmp", 0o755); err != nil {
		t.Fatalf("obstruct pipeline tmp path: %v", err)
	}
	if err := d.stopPipeline(pl.Pipeline.Name); err == nil {
		t.Fatal("stopPipeline returned nil when the pipeline record could not be saved")
	}
	rec, err := d.loadPipeline(pl.Pipeline.Name)
	if err != nil {
		t.Fatalf("reload pipeline: %v", err)
	}
	if rec.Stopped {
		t.Fatal("pipeline record reports stopped despite the failed save")
	}
}

// TestArchiveVersionPropagatesWriteFailure pins the pipeline version archive
// as authoritative history: a failed write is returned, not dropped.
func TestArchiveVersionPropagatesWriteFailure(t *testing.T) {
	d := newPersistenceDaemon(t)
	pl := persistencePipeline("archive-pipe")
	if err := d.archiveVersion(&pl); err != nil {
		t.Fatalf("healthy archiveVersion: %v", err)
	}
	if _, err := os.Stat(d.versionPath(pl.Pipeline.Name, pl.Version)); err != nil {
		t.Fatalf("version archive missing after healthy write: %v", err)
	}
	// Obstruct the versions directory path with a regular file.
	versionsDir := filepath.Join(d.state, "pipelines", "versions")
	if err := os.RemoveAll(versionsDir); err != nil {
		t.Fatalf("remove versions dir: %v", err)
	}
	if err := os.WriteFile(versionsDir, []byte("not a directory"), 0o644); err != nil {
		t.Fatalf("obstruct versions dir: %v", err)
	}
	if err := d.archiveVersion(&pl); err == nil {
		t.Fatal("archiveVersion returned nil over an obstructed versions directory")
	}
}

// TestRollbackTxJournalPropagatesRestoreFailure pins transaction rollback:
// when the pre-apply pipeline record cannot be restored, rollback reports an
// error so the caller retains the journal rather than claiming success.
func TestRollbackTxJournalPropagatesRestoreFailure(t *testing.T) {
	d := newPersistenceDaemon(t)
	if err := os.MkdirAll(d.txDir("tx-missing"), 0o755); err != nil {
		t.Fatalf("create tx dir: %v", err)
	}
	j := &txJournal{
		Started: now(),
		Ops: []*txJournalOp{{
			Kind:     "update",
			Name:     "missing-baseline",
			Baseline: 1,
			Version:  2,
		}},
	}
	err := d.rollbackTxJournal("tx-missing", j)
	if err == nil {
		t.Fatal("rollbackTxJournal returned nil with no restorable baseline")
	}
	if !strings.Contains(err.Error(), "missing-baseline") {
		t.Fatalf("rollback error = %q, want pipeline context", err)
	}
}
