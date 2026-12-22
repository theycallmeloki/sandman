package main

// Restart, recovery, backup-restore, and persistence seam tests for the
// extracted job lifecycle files.

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"sandman/client"
	"sandman/internal/store"
)

func TestReconcileManagedOutputCommitsLeavesPublishedAndUserCommitsOpen(t *testing.T) {
	d, st, _ := ibNewDaemon(t)
	for _, repo := range []string{"qrepo", "prepo", "urepo"} {
		if err := st.CreateRepo(repo); err != nil {
			t.Fatalf("create repo %s: %v", repo, err)
		}
	}
	quarantined, err := st.StartManagedCommit("qrepo", "master", "", "job-quarantined", "qrepo")
	if err != nil {
		t.Fatalf("start quarantined managed commit: %v", err)
	}
	if err := st.OverwriteFile(quarantined.ID, "quarantine.txt", []byte("bad")); err != nil {
		t.Fatal(err)
	}
	qrec := &jobRec{
		ID: "job-quarantined", Pipeline: "qrepo", State: stateFailure,
		Reason: "quality gate failed", OutputCommit: quarantined.ID,
		Started: now(), Finished: now(),
		Outcome: &client.JobOutcome{
			Execution:   client.ExecutionOutcomeFailure,
			DataQuality: client.DataQualityOutcomeRejected,
			Publication: client.PublicationOutcomeQuarantined,
		},
	}
	if err := d.saveJob(qrec); err != nil {
		t.Fatalf("save quarantined terminal job: %v", err)
	}

	published, err := st.StartManagedCommit("prepo", "master", "", "job-published", "prepo")
	if err != nil {
		t.Fatalf("start published managed commit: %v", err)
	}
	prec := &jobRec{
		ID: "job-published", Pipeline: "prepo", State: stateSuccess,
		OutputCommit: published.ID, Started: now(), Finished: now(),
		Outcome: &client.JobOutcome{
			Execution:   client.ExecutionOutcomeSuccess,
			DataQuality: client.DataQualityOutcomeSkipped,
			Publication: client.PublicationOutcomePublished,
		},
	}
	if err := d.saveJob(prec); err != nil {
		t.Fatalf("save published terminal job: %v", err)
	}

	user, err := st.StartCommit("urepo", "master", "")
	if err != nil {
		t.Fatalf("start user commit: %v", err)
	}

	for range 2 {
		d.reconcileManagedOutputCommits()
	}

	gotQ, err := st.LoadCommitByID(quarantined.ID)
	if err != nil {
		t.Fatalf("load quarantined commit: %v", err)
	}
	if !gotQ.Finished || gotQ.Lifecycle != client.CommitLifecycleAbandoned ||
		gotQ.ManagedJobID != "job-quarantined" || !strings.Contains(gotQ.LifecycleReason, "quarantined") {
		t.Fatalf("quarantined open commit after recovery = %+v", gotQ)
	}
	if head := st.HeadCommit("qrepo", "master"); head != "" {
		t.Fatalf("quarantined recovery advanced branch head to %q", head)
	}
	gotP, err := st.LoadCommitByID(published.ID)
	if err != nil {
		t.Fatalf("load published commit: %v", err)
	}
	if gotP.Finished || gotP.Lifecycle != "" {
		t.Fatalf("published-path managed commit was modified by recovery: %+v", gotP)
	}
	if head := st.HeadCommit("prepo", "master"); head != "" {
		t.Fatalf("published-path recovery advanced branch head to %q", head)
	}
	gotU, err := st.LoadCommitByID(user.ID)
	if err != nil {
		t.Fatalf("load user commit: %v", err)
	}
	if gotU.Finished || gotU.Lifecycle != "" {
		t.Fatalf("user commit was modified by recovery: %+v", gotU)
	}
}

func TestRestartStaleJobRecoveryRebuildsIndexesOnce(t *testing.T) {
	d, st, dir := ibNewDaemon(t)
	for _, repo := range []string{"in", "out"} {
		if err := st.CreateRepo(repo); err != nil {
			t.Fatalf("create repo %s: %v", repo, err)
		}
	}
	outCommit := commitTestRevision(t, st, "out", "master", map[string]string{"result.txt": "done"})

	pipelines := []*pipelineRec{
		{
			Pipeline: client.Pipeline{
				Name: "standby-pipe", Standby: true,
				Transform: &client.Transform{Image: "alpine"},
				Input:     &client.Input{Name: "in", Repo: "in", Branch: "master", Glob: "/*"},
			},
			State: stateRunning, Version: 1,
		},
		{
			Pipeline: client.Pipeline{
				Name:      "normal-pipe",
				Transform: &client.Transform{Image: "alpine"},
				Input:     &client.Input{Name: "in", Repo: "in", Branch: "master", Glob: "/*"},
			},
			State: stateRunning, Version: 1,
		},
		{
			Pipeline: client.Pipeline{
				Name: "replay-pipe", Standby: true,
				Transform: &client.Transform{Image: "alpine"},
				Input:     &client.Input{Name: "in", Repo: "in", Branch: "master", Glob: "/*"},
			},
			State: stateRunning, Version: 1,
		},
	}
	for _, pl := range pipelines {
		if err := d.savePipeline(pl); err != nil {
			t.Fatalf("save pipeline %s: %v", pl.Pipeline.Name, err)
		}
	}

	doneRec := &jobRec{
		ID: "job-done-restart", Pipeline: "normal-pipe", State: stateSuccess,
		Reason: "ok", InputCommits: []string{"in-done"}, OutputCommit: outCommit.ID,
		Started: "2026-01-01T00:00:00Z", Finished: "2026-01-01T00:00:01Z", Processed: 1,
	}
	if err := d.saveJob(doneRec); err != nil {
		t.Fatalf("save terminal job: %v", err)
	}
	doneBefore, err := d.loadJobRec(doneRec.ID)
	if err != nil {
		t.Fatalf("load terminal job: %v", err)
	}
	doneBytesBefore, err := os.ReadFile(filepath.Join(d.jobDir(doneRec.ID), "job.json"))
	if err != nil {
		t.Fatal(err)
	}

	digest := "sha256:restart-evidence"
	timeoutEvidence := &client.JobTimeout{
		SchemaVersion: client.JobTimeoutSchemaVersion,
		Configured:    "5m",
		DeadlineAt:    "2026-01-01T00:05:00Z",
	}
	runningRec := &jobRec{
		ID: "job-run-restart", Pipeline: "standby-pipe", State: stateRunning,
		InputCommits:        []string{"in-run"},
		InputBindingVersion: inputBindingsVersion,
		InputBindings: []inputBinding{
			{Key: "in", Repo: "in", Branch: "master", Commit: "in-run"},
		},
		Started: "2026-01-01T00:00:00Z", ExecutionStarted: "2026-01-01T00:00:02Z",
		PlacementStarted: "2026-01-01T00:00:01Z",
		Image:            "alpine:3.21", ImageDigest: &digest, Timeout: timeoutEvidence,
	}
	if err := d.saveJob(runningRec); err != nil {
		t.Fatalf("save running job: %v", err)
	}
	queuedRec := &jobRec{
		ID: "job-queued-restart", Pipeline: "normal-pipe", State: stateQueued,
		InputCommits: []string{"in-queue"}, Started: "2026-01-01T00:00:00Z",
	}
	if err := d.saveJob(queuedRec); err != nil {
		t.Fatalf("save queued job: %v", err)
	}
	replayRec := &jobRec{
		ID: "job-replay-restart", Pipeline: "replay-pipe", State: stateRunning,
		InputCommits:        []string{"in-replay"},
		ReplayOf:            "orig-job",
		ReplayMode:          "full",
		InputBindingVersion: inputBindingsVersion,
		InputBindings: []inputBinding{
			{Key: "in", Repo: "in", Branch: "master", Commit: "in-replay"},
		},
		Started: "2026-01-01T00:00:00Z",
	}
	if err := d.saveJob(replayRec); err != nil {
		t.Fatalf("save replay job: %v", err)
	}

	d2 := &daemon{
		state:   dir,
		name:    "restart-recovery",
		store:   store.New(filepath.Join(dir, "store")),
		runner:  &processRunner{},
		running: map[string]*runningJob{},
	}
	t.Cleanup(func() { waitTerminalDeliveries(t, d2) })
	d2.markStaleJobsFailed()

	settledRun, err := d2.loadJobRec(runningRec.ID)
	if err != nil {
		t.Fatalf("load settled running job: %v", err)
	}
	if settledRun.State != stateFailure || settledRun.Reason != reasonDaemonRestarted || settledRun.Finished == "" {
		t.Fatalf("settled running job = state %q reason %q finished %q", settledRun.State, settledRun.Reason, settledRun.Finished)
	}
	if settledRun.Started != runningRec.Started || settledRun.ExecutionStarted != runningRec.ExecutionStarted ||
		settledRun.PlacementStarted != runningRec.PlacementStarted ||
		settledRun.Image != runningRec.Image || settledRun.ImageDigest == nil ||
		*settledRun.ImageDigest != digest || settledRun.InputBindingVersion != inputBindingsVersion ||
		!reflect.DeepEqual(settledRun.InputBindings, runningRec.InputBindings) ||
		!reflect.DeepEqual(settledRun.Timeout, runningRec.Timeout) {
		t.Fatalf("restart lost durable execution evidence: %+v", settledRun)
	}
	settledQueue, err := d2.loadJobRec(queuedRec.ID)
	if err != nil {
		t.Fatalf("load settled queued job: %v", err)
	}
	if settledQueue.State != stateFailure || settledQueue.Reason != reasonDaemonRestarted ||
		settledQueue.Started != queuedRec.Started || settledQueue.ExecutionStarted != "" {
		t.Fatalf("settled queued job = %+v", settledQueue)
	}
	settledReplay, err := d2.loadJobRec(replayRec.ID)
	if err != nil {
		t.Fatalf("load settled replay job: %v", err)
	}
	if settledReplay.State != stateFailure || settledReplay.Reason != reasonDaemonRestarted {
		t.Fatalf("settled replay job = state %q reason %q", settledReplay.State, settledReplay.Reason)
	}

	standby, err := d2.loadPipeline("standby-pipe")
	if err != nil {
		t.Fatal(err)
	}
	if standby.State != stateStandby {
		t.Fatalf("standby pipeline state after restart = %q, want standby", standby.State)
	}
	normal, err := d2.loadPipeline("normal-pipe")
	if err != nil {
		t.Fatal(err)
	}
	if normal.State != stateRunning {
		t.Fatalf("normal pipeline state after restart = %q, want running", normal.State)
	}
	replayPl, err := d2.loadPipeline("replay-pipe")
	if err != nil {
		t.Fatal(err)
	}
	if replayPl.State != stateRunning {
		t.Fatalf("historical replay flipped live pipeline to %q, want running", replayPl.State)
	}

	if d2.hasRunningJobWithInputs("standby-pipe", []client.Commit{{ID: "in-run"}}) {
		t.Fatal("stale running job still occupies the active index after recovery")
	}
	if d2.hasRunningJobWithInputs("normal-pipe", []client.Commit{{ID: "in-queue"}}) {
		t.Fatal("stale queued job still occupies the active index after recovery")
	}
	if d2.hasRunningJobWithInputs("normal-pipe", []client.Commit{{ID: "in-done"}}) {
		t.Fatal("terminal job occupies the active index after recovery")
	}
	if job, ok := d2.jobByOutput(outCommit.ID); !ok || job.ID != doneRec.ID {
		t.Fatalf("output index after restart = %+v, %t; want %s", job, ok, doneRec.ID)
	}
	doneAfter, err := d2.loadJobRec(doneRec.ID)
	if err != nil {
		t.Fatalf("load terminal job after restart: %v", err)
	}
	if !reflect.DeepEqual(doneAfter, doneBefore) {
		t.Fatalf("restart rewrote terminal job record:\n got %+v\nwant %+v", doneAfter, doneBefore)
	}
	doneBytesAfter, err := os.ReadFile(filepath.Join(d2.jobDir(doneRec.ID), "job.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(doneBytesAfter, doneBytesBefore) {
		t.Fatal("restart changed the raw terminal job record bytes")
	}

	paths := []string{
		filepath.Join(d.jobDir(runningRec.ID), "job.json"),
		filepath.Join(d.jobDir(queuedRec.ID), "job.json"),
		filepath.Join(d.jobDir(replayRec.ID), "job.json"),
	}
	before := make([][]byte, len(paths))
	for i, p := range paths {
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		before[i] = b
	}
	// A second startup repair is idempotent: settled records and pipeline
	// states are not rewritten.
	d2.markStaleJobsFailed()
	for i, p := range paths {
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(b, before[i]) {
			t.Fatalf("second restart recovery changed %s", p)
		}
	}
	if again, err := d2.loadPipeline("standby-pipe"); err != nil || again.State != stateStandby {
		t.Fatalf("standby pipeline after second recovery = %+v, %v", again, err)
	}
}

func TestRestoredJobLifecyclePreservesTerminalEvidenceAndSettlesStale(t *testing.T) {
	d := propDaemon(t, t.TempDir(), "restore-job-origin")
	st := d.store
	for _, repo := range []string{"restore-src", "restore-out"} {
		if err := st.CreateRepo(repo); err != nil {
			t.Fatalf("create repo %s: %v", repo, err)
		}
	}
	base := propCommit(t, st, "restore-src", "master", map[string]string{"base.txt": "B1"}, nil)
	next := propCommit(t, st, "restore-src", "master", map[string]string{"base.txt": "B2"}, nil)
	outCommit := propCommit(t, st, "restore-out", "master", map[string]string{"result.txt": "R1"}, []string{base.ID})
	propSavePipeline(t, d, "restore-job-pipe", "restore-src", "master")

	doneID := newJobID("restore")
	propSaveTerminalJob(t, d, doneID, "restore-job-pipe", []string{base.ID}, outCommit.ID)
	doneBefore, err := d.loadJobRec(doneID)
	if err != nil {
		t.Fatalf("load terminal job: %v", err)
	}
	doneBytesBefore, err := os.ReadFile(filepath.Join(d.jobDir(doneID), "job.json"))
	if err != nil {
		t.Fatal(err)
	}

	digest := "sha256:restored-evidence"
	timeoutEvidence := &client.JobTimeout{
		SchemaVersion: client.JobTimeoutSchemaVersion,
		Configured:    "10m",
		DeadlineAt:    "2026-01-01T00:10:00Z",
	}
	runningID := newJobID("restore")
	queuedID := newJobID("restore")
	runningRec := &jobRec{
		ID: runningID, Pipeline: "restore-job-pipe", State: stateRunning,
		InputCommits:        []string{base.ID},
		InputBindingVersion: inputBindingsVersion,
		InputBindings: []inputBinding{
			{Key: "in", Repo: "restore-src", Branch: "master", Commit: base.ID},
		},
		Started: "2026-01-01T00:00:00Z", ExecutionStarted: "2026-01-01T00:00:02Z",
		Image: "alpine:3.21", ImageDigest: &digest, Timeout: timeoutEvidence,
		Delivery: "restore-job-delivery",
	}
	if err := d.saveJob(runningRec); err != nil {
		t.Fatalf("save running job: %v", err)
	}
	queuedRec := &jobRec{
		ID: queuedID, Pipeline: "restore-job-pipe", State: stateQueued,
		InputCommits: []string{next.ID}, Started: "2026-01-01T00:00:00Z",
	}
	if err := d.saveJob(queuedRec); err != nil {
		t.Fatalf("save queued job: %v", err)
	}

	archive := propBackupVerified(t, d)
	restoreDir := propRestoreArchive(t, archive)
	restored := propStartRestoredDaemon(t, restoreDir, "restore-job-restored")

	doneBytesAfter, err := os.ReadFile(filepath.Join(restored.jobDir(doneID), "job.json"))
	if err != nil {
		t.Fatalf("read restored terminal job: %v", err)
	}
	if !bytes.Equal(doneBytesAfter, doneBytesBefore) {
		t.Fatal("restore/startup rewrote the terminal job record")
	}
	doneAfter, err := restored.loadJobRec(doneID)
	if err != nil {
		t.Fatalf("load restored terminal job: %v", err)
	}
	if !reflect.DeepEqual(doneAfter, doneBefore) {
		t.Fatalf("restored terminal job changed:\n got %+v\nwant %+v", doneAfter, doneBefore)
	}

	gotRunning, err := restored.loadJobRec(runningID)
	if err != nil {
		t.Fatalf("load restored stale running job: %v", err)
	}
	if gotRunning.State != stateFailure || gotRunning.Reason != reasonDaemonRestarted || gotRunning.Finished == "" {
		t.Fatalf("restored stale running job = state %q reason %q finished %q",
			gotRunning.State, gotRunning.Reason, gotRunning.Finished)
	}
	if gotRunning.Started != runningRec.Started || gotRunning.ExecutionStarted != runningRec.ExecutionStarted ||
		gotRunning.Image != runningRec.Image || gotRunning.ImageDigest == nil ||
		*gotRunning.ImageDigest != digest || gotRunning.Delivery != runningRec.Delivery ||
		gotRunning.InputBindingVersion != inputBindingsVersion ||
		!reflect.DeepEqual(gotRunning.InputBindings, runningRec.InputBindings) ||
		!reflect.DeepEqual(gotRunning.Timeout, runningRec.Timeout) {
		t.Fatalf("restored restart recovery lost evidence: %+v", gotRunning)
	}
	gotQueued, err := restored.loadJobRec(queuedID)
	if err != nil {
		t.Fatalf("load restored stale queued job: %v", err)
	}
	if gotQueued.State != stateFailure || gotQueued.Reason != reasonDaemonRestarted {
		t.Fatalf("restored stale queued job = state %q reason %q", gotQueued.State, gotQueued.Reason)
	}
	if restored.hasRunningJobWithInputs("restore-job-pipe", []client.Commit{{ID: base.ID}}) {
		t.Fatal("restored active index still contains the stale running job")
	}
	if job, ok := restored.jobByOutput(outCommit.ID); !ok || job.ID != doneID {
		t.Fatalf("restored output index = %+v, %t; want %s", job, ok, doneID)
	}
	plAfter, err := restored.loadPipeline("restore-job-pipe")
	if err != nil {
		t.Fatalf("load restored pipeline: %v", err)
	}
	if plAfter.State != stateRunning {
		t.Fatalf("restored pipeline state = %q, want running", plAfter.State)
	}
}
