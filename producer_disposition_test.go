package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"sandman/client"
	"sandman/internal/disposition"
	"sandman/internal/stateinventory"
	"sandman/internal/store"
)

func dispositionForJob(t *testing.T, d *daemon, job *jobRec) (*disposition.Record, []byte) {
	t.Helper()
	if job.OutputCommit == "" {
		t.Fatalf("job %s has no output commit", job.ID)
	}
	repo := job.Pipeline
	if cm, err := d.store.LoadCommitByID(job.OutputCommit); err == nil && cm.Repo != "" {
		repo = cm.Repo
	}
	rec, raw, err := d.loadJobProducerDisposition(repo, job.OutputCommit, job.ID)
	if err != nil {
		t.Fatalf("load producer disposition for job %s: %v", job.ID, err)
	}
	return rec, raw
}

func assertDisposition(t *testing.T, rec *disposition.Record, completeness, code, pub, lifecycle string, wantBlocking ...string) {
	t.Helper()
	if rec.Completeness != completeness {
		t.Fatalf("completeness = %q, want %q (%+v)", rec.Completeness, completeness, rec)
	}
	if rec.Reason.Code != code {
		t.Fatalf("reason.code = %q, want %q (%+v)", rec.Reason.Code, code, rec)
	}
	if rec.Publication.Outcome != pub || rec.Publication.OutputCommitLifecycle != lifecycle {
		t.Fatalf("publication = %s/%s, want %s/%s", rec.Publication.Outcome, rec.Publication.OutputCommitLifecycle, pub, lifecycle)
	}
	got := map[string]bool{}
	for _, c := range rec.BlockingReasons {
		got[c] = true
	}
	for _, want := range wantBlocking {
		if !got[want] {
			t.Fatalf("blockingReasons = %v, missing %q", rec.BlockingReasons, want)
		}
	}
	if completeness == disposition.CompletenessComplete && len(rec.BlockingReasons) != 0 {
		t.Fatalf("complete disposition has blocking reasons: %v", rec.BlockingReasons)
	}
}

func TestProducerDispositionSuccessPublishesCompleteRecord(t *testing.T) {
	d, st, _ := ibNewDaemon(t)
	if err := st.CreateRepo("src"); err != nil {
		t.Fatal(err)
	}
	c1 := ibCommit(t, st, "src", "master", map[string]string{"a.txt": "one"})
	p := client.Pipeline{
		Name: "disp-success",
		Transform: &client.Transform{
			Image: "alpine:3.21",
			Cmd:   []string{"sh", "-c", `cat "$src/a.txt" > "$OUT/result.txt"`},
		},
		Input: &client.Input{Name: "src", Repo: "src", Branch: "master", Glob: "/*.txt"},
	}
	rpSavePipeline(t, d, p, 1)
	job := qualityWaitJob(t, d, p.Name, c1, nil)
	waitTerminalDeliveries(t, d)
	if job.State != stateSuccess {
		t.Fatalf("success job state = %q (%s)", job.State, job.Reason)
	}
	rec, raw := dispositionForJob(t, d, job)
	assertDisposition(t, rec, disposition.CompletenessComplete, "producer_complete", disposition.PubPublished, disposition.LifecycleFinished)
	if rec.Ownership != disposition.OwnershipManaged || rec.Producer.JobID != job.ID ||
		rec.Producer.Pipeline != p.Name || rec.Producer.ManualRun || rec.Source != disposition.SourceSettlement {
		t.Fatalf("producer/ownership/source = %+v / %+v / %q", rec.Producer, rec.Ownership, rec.Source)
	}
	if rec.Execution.State != disposition.StateSuccess || rec.Execution.Outcome != "success" ||
		rec.Execution.Datums.Total != 1 || rec.Execution.Datums.Processed != 1 || rec.Execution.Datums.PartialOutput {
		t.Fatalf("execution = %+v", rec.Execution)
	}
	if rec.Quality.EvidenceState != disposition.QualityAbsentPolicy || rec.Quality.Required || rec.Quality.Declared {
		t.Fatalf("quality = %+v", rec.Quality)
	}
	if len(rec.Inputs.InputCommits) != 1 || rec.Inputs.InputCommits[0] != c1.ID ||
		len(rec.Inputs.Bindings) != 1 || rec.Inputs.Bindings[0].Commit != c1.ID {
		t.Fatalf("inputs = %+v", rec.Inputs)
	}
	if rec.Digests.Scheme != disposition.DigestScheme || rec.Digests.Commit == nil ||
		rec.Digests.Job == nil || rec.Digests.Manifest == nil || rec.Digests.QualityReport != nil ||
		rec.Digests.ProtectedMirror != nil || rec.Digests.AssessmentID == "" || rec.Digests.AssessmentHash == "" {
		t.Fatalf("digests = %+v", rec.Digests)
	}
	if rec.Timestamps.FinishedAt == "" || rec.Timestamps.RecordedAt == "" || rec.Timestamps.CommittedAt == "" {
		t.Fatalf("timestamps = %+v", rec.Timestamps)
	}
	// The job record anchors the same immutable record; persistence is
	// idempotent on repeated ensure calls.
	if job.DispositionID != rec.ID || job.DispositionHash != rec.RecordHash {
		t.Fatalf("job anchors = %s/%s, want %s/%s", job.DispositionID, job.DispositionHash, rec.ID, rec.RecordHash)
	}
	before, err := os.ReadFile(filepath.Join(d.dispositionPath(rec.Repo, rec.OutputCommit, rec.Producer.Kind, rec.Producer.JobID, rec.FileName())))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, raw) {
		t.Fatal("loaded disposition bytes differ from the persisted file")
	}
	if err := d.ensureProducerDisposition(job); err != nil {
		t.Fatalf("idempotent ensure: %v", err)
	}
}

func TestProducerDispositionPartialRetainRecordsPartial(t *testing.T) {
	d, st, _ := ibNewDaemon(t)
	if err := st.CreateRepo("src"); err != nil {
		t.Fatal(err)
	}
	c1 := ibCommit(t, st, "src", "master", map[string]string{"good.txt": "good", "bad.txt": "bad"})
	p := partialQualityPipeline("disp-partial-retain", `{"maxFailureRatio":0.5}`)
	rpSavePipeline(t, d, p, 1)
	job := qualityWaitJob(t, d, p.Name, c1, nil)
	waitTerminalDeliveries(t, d)
	if job.State != stateFailure {
		t.Fatalf("partial retain job state = %q (%s)", job.State, job.Reason)
	}
	rec, _ := dispositionForJob(t, d, job)
	assertDisposition(t, rec, disposition.CompletenessPartial, "partial_output", disposition.PubRetained, disposition.LifecycleRetained,
		"partial_output", "producer_failed")
	if rec.Execution.State != disposition.StateFailure || rec.Execution.Outcome != "partial_failure" ||
		rec.Execution.Datums.Total != 2 || rec.Execution.Datums.Processed != 1 || rec.Execution.Datums.Failed != 1 ||
		!rec.Execution.Datums.PartialOutput {
		t.Fatalf("partial execution = %+v", rec.Execution)
	}
	if rec.Publication.PartialOutputPolicy != "retain" || rec.Quality.EvidenceState != disposition.QualityPassed {
		t.Fatalf("partial publication/quality = %+v / %+v", rec.Publication, rec.Quality)
	}
}

func TestProducerDispositionPartialPublishKeepsBlockingReasons(t *testing.T) {
	d, st, _ := ibNewDaemon(t)
	if err := st.CreateRepo("src"); err != nil {
		t.Fatal(err)
	}
	c1 := ibCommit(t, st, "src", "master", map[string]string{"good.txt": "good", "bad.txt": "bad"})
	p := partialQualityPipeline("disp-partial-publish", `{"maxFailureRatio":0.5,"partialOutput":{"onFailure":"publish"}}`)
	rpSavePipeline(t, d, p, 1)
	job := qualityWaitJob(t, d, p.Name, c1, nil)
	waitTerminalDeliveries(t, d)
	if job.State != stateFailure {
		t.Fatalf("partial publish job state = %q (%s)", job.State, job.Reason)
	}
	rec, _ := dispositionForJob(t, d, job)
	assertDisposition(t, rec, disposition.CompletenessPartial, "partial_output", disposition.PubPublished, disposition.LifecycleFinished,
		"partial_output", "producer_failed")
	if rec.Publication.PartialOutputPolicy != "publish" {
		t.Fatalf("partial policy = %q", rec.Publication.PartialOutputPolicy)
	}
}

func TestProducerDispositionCompleteFailureRecord(t *testing.T) {
	d, st, _ := ibNewDaemon(t)
	if err := st.CreateRepo("src"); err != nil {
		t.Fatal(err)
	}
	c1 := ibCommit(t, st, "src", "master", map[string]string{"a.txt": "one"})
	p := client.Pipeline{
		Name: "disp-fail",
		Transform: &client.Transform{
			Image: "alpine:3.21",
			Cmd:   []string{"sh", "-c", "exit 1"},
		},
		Input: &client.Input{Name: "src", Repo: "src", Branch: "master", Glob: "/*.txt"},
	}
	rpSavePipeline(t, d, p, 1)
	job := qualityWaitJob(t, d, p.Name, c1, nil)
	waitTerminalDeliveries(t, d)
	if job.State != stateFailure {
		t.Fatalf("failure job state = %q (%s)", job.State, job.Reason)
	}
	rec, _ := dispositionForJob(t, d, job)
	assertDisposition(t, rec, disposition.CompletenessFailed, "producer_failed", disposition.PubPublished, disposition.LifecycleFinished,
		"producer_failed")
	if rec.Execution.Datums.PartialOutput || rec.Execution.Outcome != "failure" {
		t.Fatalf("failure execution = %+v", rec.Execution)
	}
}

func TestProducerDispositionQualityRejectionRecordsFailed(t *testing.T) {
	d, st, _ := ibNewDaemon(t)
	if err := st.CreateRepo("src"); err != nil {
		t.Fatal(err)
	}
	c1 := ibCommit(t, st, "src", "master", map[string]string{"a.txt": "one"})
	p := qualityTestPipeline("disp-quality-reject", `{
		"minFiles": 1,
		"requiredPaths": ["missing.txt"],
		"quarantine": {"onFailure": "fail"}
	}`)
	rpSavePipeline(t, d, p, 1)
	job := qualityWaitJob(t, d, p.Name, c1, nil)
	waitTerminalDeliveries(t, d)
	if job.State != stateFailure {
		t.Fatalf("quality rejection job state = %q (%s)", job.State, job.Reason)
	}
	rec, _ := dispositionForJob(t, d, job)
	assertDisposition(t, rec, disposition.CompletenessFailed, "quality_rejected", disposition.PubSuppressed, disposition.LifecycleAbandoned,
		"quality_rejected", "not_published")
	if rec.Quality.EvidenceState != disposition.QualityFailed || !rec.Quality.ReportAvailable ||
		len(rec.Quality.FailedChecks) == 0 {
		t.Fatalf("quality rejection evidence = %+v", rec.Quality)
	}
}

func TestProducerDispositionAbandonedQuarantinedRecord(t *testing.T) {
	d, st, _ := ibNewDaemon(t)
	if err := st.CreateRepo("src"); err != nil {
		t.Fatal(err)
	}
	c1 := ibCommit(t, st, "src", "master", map[string]string{"good.txt": "good", "bad.txt": "bad"})
	p := partialQualityPipeline("disp-partial-quarantine", `{
		"maxFailureRatio":0,
		"quarantine":{"repository":"quarantine","branch":"q-disp","pathPrefix":".quarantine"}
	}`)
	rpSavePipeline(t, d, p, 1)
	job := qualityWaitJob(t, d, p.Name, c1, nil)
	waitTerminalDeliveries(t, d)
	rec, _ := dispositionForJob(t, d, job)
	assertDisposition(t, rec, disposition.CompletenessPartial, "partial_output", disposition.PubQuarantined, disposition.LifecycleAbandoned,
		"partial_output", "producer_failed", "quality_rejected")
	if rec.Publication.Quarantine == nil || rec.Publication.Quarantine.Commit == "" ||
		!rec.Publication.Quarantine.Attempted || rec.Publication.Quarantine.Repository != "quarantine" {
		t.Fatalf("quarantine evidence = %+v", rec.Publication.Quarantine)
	}
}

func TestProducerDispositionCancelAndKillRecordNegative(t *testing.T) {
	t.Run("timeout/killed", func(t *testing.T) {
		state := t.TempDir()
		d := &daemon{
			state: state, name: "disp-timeout", store: store.New(state),
			hosts: newHostRegistry(0), runner: &blockingRunner{},
			running: map[string]*runningJob{},
		}
		commitTestFiles(t, d.store, "src", "master", map[string]string{"a.txt": "x"})
		if err := d.createPipeline(client.Pipeline{
			Name: "disp-timeout",
			Transform: &client.Transform{
				Cmd: []string{"true"}, TotalTimeout: "80ms",
			},
			Input: &client.Input{Repo: "src", Glob: "/*"},
		}); err != nil {
			t.Fatalf("create timeout pipeline: %v", err)
		}
		job := waitTerminalJob(t, d, "disp-timeout")
		waitTerminalDeliveries(t, d)
		if job.State != stateKilled || !job.TimedOut {
			t.Fatalf("timeout job = %s timedOut=%t (%s)", job.State, job.TimedOut, job.Reason)
		}
		jobRec, err := d.loadJobRec(job.ID)
		if err != nil {
			t.Fatal(err)
		}
		rec, _ := dispositionForJob(t, d, jobRec)
		assertDisposition(t, rec, disposition.CompletenessAbandoned, "producer_killed", disposition.PubPublished, disposition.LifecycleFinished,
			"producer_killed", "timeout")
		if !rec.Execution.TimedOut || rec.Execution.State != disposition.StateKilled {
			t.Fatalf("timeout execution = %+v", rec.Execution)
		}
		waitForJobCleanup(t, d, "timeout cleanup", func() bool { return d.countRunningJobs() == 0 })
	})

	t.Run("cancelled", func(t *testing.T) {
		state := t.TempDir()
		d := &daemon{
			state: state, name: "disp-cancel", store: store.New(state),
			hosts: newHostRegistry(0), runner: &blockingRunner{},
			running: map[string]*runningJob{},
		}
		if err := d.store.CreateRepo("src"); err != nil {
			t.Fatal(err)
		}
		ibCommit(t, d.store, "src", "master", map[string]string{"a.txt": "one"})
		if err := d.createPipeline(client.Pipeline{
			Name:      "disp-cancel",
			Transform: &client.Transform{Cmd: []string{"true"}},
			Input:     &client.Input{Repo: "src", Glob: "/*"},
		}); err != nil {
			t.Fatalf("create cancel pipeline: %v", err)
		}
		// createPipeline schedules the head job for the existing src commit;
		// triggering the same commit again can race that spawn into a second
		// job for the same input pairing.
		var jobID string
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			for _, j := range d.mustListJobs() {
				if j.Pipeline != "disp-cancel" {
					continue
				}
				rec, err := d.loadJobRec(j.ID)
				if err == nil && rec.State == stateRunning && rec.OutputCommit != "" {
					jobID = rec.ID
					break
				}
			}
			if jobID != "" {
				break
			}
			time.Sleep(5 * time.Millisecond)
		}
		if jobID == "" {
			t.Fatal("cancelled job never opened its output commit while running")
		}
		if err := d.cancelJob(jobID); err != nil {
			t.Fatalf("cancel job: %v", err)
		}
		job := ibWaitTerminal(t, d, jobID)
		waitTerminalDeliveries(t, d)
		if job.State != stateKilled || strings.Contains(job.Reason, "job_timeout") {
			t.Fatalf("cancelled job = %s (%s)", job.State, job.Reason)
		}
		rec, _ := dispositionForJob(t, d, job)
		assertDisposition(t, rec, disposition.CompletenessAbandoned, "producer_cancelled", disposition.PubPublished, disposition.LifecycleFinished,
			"producer_cancelled")
		waitForJobCleanup(t, d, "cancel cleanup", func() bool { return d.countRunningJobs() == 0 })
	})
}

func TestProducerDispositionZeroDatumNoRecordWhenNoOutput(t *testing.T) {
	d, st, _ := ibNewDaemon(t)
	if err := st.CreateRepo("src"); err != nil {
		t.Fatal(err)
	}
	c1 := ibCommit(t, st, "src", "master", map[string]string{"a.txt": "one"})
	p := zeroDatumTestPipeline("disp-zero", "src", "/*.csv", "")
	rpSavePipeline(t, d, p, 1)
	job := qualityWaitJob(t, d, p.Name, c1, nil)
	waitTerminalDeliveries(t, d)
	if job.State != stateSuccess || job.OutputCommit != "" {
		t.Fatalf("zero-datum job = %s output=%q", job.State, job.OutputCommit)
	}
	if entries, err := os.ReadDir(d.dispositionsRoot()); err == nil {
		for _, e := range entries {
			if e.IsDir() && e.Name() == job.OutputCommit && job.OutputCommit != "" {
				t.Fatalf("zero-datum job unexpectedly wrote disposition for %s", e.Name())
			}
		}
	}
	// No job-produced disposition exists anywhere for the zero-output job.
	_ = filepath.WalkDir(d.dispositionsRoot(), func(path string, de os.DirEntry, err error) error {
		if err == nil && !de.IsDir() && strings.HasPrefix(de.Name(), "job-"+job.ID) {
			t.Fatalf("zero-datum job wrote disposition file %s", path)
		}
		return nil
	})
}

func TestProducerDispositionWriteOnceConflictRefused(t *testing.T) {
	d, st, _ := ibNewDaemon(t)
	if err := st.CreateRepo("src"); err != nil {
		t.Fatal(err)
	}
	c1 := ibCommit(t, st, "src", "master", map[string]string{"a.txt": "one"})
	p := client.Pipeline{
		Name:      "disp-conflict",
		Transform: &client.Transform{Image: "alpine:3.21", Cmd: []string{"sh", "-c", `cp "$src/a.txt" "$OUT/o.txt"`}},
		Input:     &client.Input{Name: "src", Repo: "src", Branch: "master", Glob: "/*.txt"},
	}
	rpSavePipeline(t, d, p, 1)
	job := qualityWaitJob(t, d, p.Name, c1, nil)
	waitTerminalDeliveries(t, d)
	rec, original := dispositionForJob(t, d, job)
	path := d.dispositionPath(rec.Repo, rec.OutputCommit, rec.Producer.Kind, rec.Producer.JobID, rec.FileName())
	mutated := *rec
	mutated.Reason.Message = "rewritten disposition"
	if err := mutated.Seal(); err != nil {
		t.Fatal(err)
	}
	if _, err := d.saveProducerDisposition(&mutated); err == nil || !strings.Contains(err.Error(), "integrity conflict") {
		t.Fatalf("conflicting rewrite error = %v, want integrity conflict", err)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(original, after) {
		t.Fatal("conflicting write altered the sealed disposition")
	}
	if _, err := disposition.Decode(after); err != nil {
		t.Fatalf("existing disposition unreadable after conflict: %v", err)
	}
	// A job record claiming different anchors conflicts on ensure.
	bad := job
	bad.DispositionHash = strings.Repeat("a", 64)
	if err := d.ensureProducerDisposition(bad); err == nil || !strings.Contains(err.Error(), "integrity conflict") {
		t.Fatalf("anchor conflict error = %v", err)
	}
}

func TestProducerDispositionSurvivesJobDirRemoval(t *testing.T) {
	d, st, _ := ibNewDaemon(t)
	if err := st.CreateRepo("src"); err != nil {
		t.Fatal(err)
	}
	c1 := ibCommit(t, st, "src", "master", map[string]string{"good.txt": "good", "bad.txt": "bad"})
	p := partialQualityPipeline("disp-survive", `{"maxFailureRatio":0.5}`)
	rpSavePipeline(t, d, p, 1)
	job := qualityWaitJob(t, d, p.Name, c1, nil)
	waitTerminalDeliveries(t, d)
	before, _ := dispositionForJob(t, d, job)
	if err := os.RemoveAll(d.jobDir(job.ID)); err != nil {
		t.Fatal(err)
	}
	after, raw := dispositionForJob(t, d, job)
	if before.RecordHash != after.RecordHash || before.ID != after.ID {
		t.Fatalf("disposition changed after job dir removal: %s -> %s", before.RecordHash, after.RecordHash)
	}
	if _, err := disposition.Decode(raw); err != nil {
		t.Fatal(err)
	}
	assertDisposition(t, after, disposition.CompletenessPartial, "partial_output", disposition.PubRetained, disposition.LifecycleRetained,
		"partial_output", "producer_failed")
}

func TestProducerDispositionRestartRecoveryIdempotent(t *testing.T) {
	d, st, dir := ibNewDaemon(t)
	if err := st.CreateRepo("src"); err != nil {
		t.Fatal(err)
	}
	c1 := ibCommit(t, st, "src", "master", map[string]string{"good.txt": "good", "bad.txt": "bad"})
	p := partialQualityPipeline("disp-recovery", `{"maxFailureRatio":0.5}`)
	rpSavePipeline(t, d, p, 1)
	job := qualityWaitJob(t, d, p.Name, c1, nil)
	waitTerminalDeliveries(t, d)
	rec, raw := dispositionForJob(t, d, job)

	// Restart with the same durable state: reconciliation and repeated
	// ensure are byte-identical no-ops.
	restarted := &daemon{
		state: dir, name: "disp-restart", store: store.New(filepath.Join(dir, "store")),
		running: map[string]*runningJob{},
	}
	restarted.reconcileManagedOutputCommits()
	reloaded, err := restarted.loadJobRec(job.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := restarted.ensureProducerDisposition(reloaded); err != nil {
		t.Fatalf("restart ensure: %v", err)
	}
	after, afterRaw := dispositionForJob(t, restarted, job)
	if rec.RecordHash != after.RecordHash || !bytes.Equal(raw, afterRaw) {
		t.Fatalf("restart rewrote disposition: %s -> %s", rec.RecordHash, after.RecordHash)
	}

	// Crash window: an open managed commit + terminal failure job without a
	// disposition is converged on startup without depending on job scratch.
	c2 := ibCommit(t, st, "src", "master", map[string]string{"a.txt": "two"})
	cm, err := st.StartManagedCommit("disp-recovery", "master", "", "job-crash-window", "disp-recovery")
	if err != nil {
		t.Fatal(err)
	}
	crashRec := &jobRec{
		ID: "job-crash-window", Pipeline: "disp-recovery", State: stateFailure,
		Reason: "datum failed", InputCommits: []string{c2.ID}, OutputCommit: cm.ID,
		Started: now(), ExecutionStarted: now(), Finished: now(),
		Outcome: &client.JobOutcome{
			SchemaVersion:         client.JobOutcomeSchemaVersion,
			Execution:             client.ExecutionOutcomeFailure,
			DataQuality:           client.DataQualityOutcomeSkipped,
			Publication:           client.PublicationOutcomeSuppressed,
			OutputCommitLifecycle: client.CommitLifecycleAbandoned,
			PublicationReason:     "quality gate failed",
		},
	}
	// Write only the job record (no disposition), simulating a crash between
	// terminal record persistence and disposition persistence.
	crashDir := filepath.Join(dir, "jobs", crashRec.ID)
	if err := os.MkdirAll(crashDir, 0o755); err != nil {
		t.Fatal(err)
	}
	jobBytes, err := json.Marshal(crashRec)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(crashDir, "job.json"), jobBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	// The derived index must reflect the newly durable job record on
	// startup; removing it makes the next query rebuild from authoritative
	// job records.
	_ = os.Remove(restarted.jobIndex().Path())
	restarted.reconcileManagedOutputCommits()
	opens, err := restarted.loadJobRec(crashRec.ID)
	if err != nil {
		t.Fatal(err)
	}
	if opens.DispositionID == "" || opens.DispositionHash == "" {
		// reconcile loads its own record copy; the disposition file must
		// still exist and the commit must be finalized.
		if _, _, err := restarted.loadJobProducerDisposition("disp-recovery", cm.ID, crashRec.ID); err != nil {
			t.Fatalf("recovery did not materialize disposition: %v", err)
		}
	}
	recovered, _, err := restarted.loadJobProducerDisposition("disp-recovery", cm.ID, crashRec.ID)
	if err != nil {
		t.Fatal(err)
	}
	assertDisposition(t, recovered, disposition.CompletenessFailed, "producer_failed", disposition.PubSuppressed, disposition.LifecycleAbandoned,
		"producer_failed", "not_published")
	recoveredCommit, err := restarted.store.LoadCommitByID(cm.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !recoveredCommit.Finished || recoveredCommit.Lifecycle != client.CommitLifecycleAbandoned {
		t.Fatalf("recovered managed commit = %+v", recoveredCommit)
	}
}

func TestProducerDispositionStartupRecoverySkipsLegacyClosedOutputs(t *testing.T) {
	_, st, dir := ibNewDaemon(t)
	if err := st.CreateRepo("legacy-out"); err != nil {
		t.Fatal(err)
	}
	cm := ibCommit(t, st, "legacy-out", "master", map[string]string{"a.txt": "legacy"})
	legacy := &jobRec{
		ID: "job-legacy-closed", Pipeline: "legacy", State: stateFailure,
		Reason: "datum failed", InputCommits: []string{cm.ID}, OutputCommit: cm.ID,
		Started: now(), ExecutionStarted: now(), Finished: now(),
		Outcome: &client.JobOutcome{
			SchemaVersion:         client.JobOutcomeSchemaVersion,
			Execution:             client.ExecutionOutcomeFailure,
			DataQuality:           client.DataQualityOutcomeSkipped,
			Publication:           client.PublicationOutcomeSuppressed,
			OutputCommitLifecycle: client.CommitLifecycleAbandoned,
			PublicationReason:     "legacy failure",
		},
	}
	legacyDir := filepath.Join(dir, "jobs", legacy.ID)
	if err := os.MkdirAll(legacyDir, 0o755); err != nil {
		t.Fatal(err)
	}
	jobBytes, err := json.Marshal(legacy)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(legacyDir, "job.json"), jobBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	restarted := &daemon{
		state: dir, name: "legacy-restart", store: store.New(filepath.Join(dir, "store")),
		running: map[string]*runningJob{},
	}
	restarted.reconcileManagedOutputCommits()
	entries, err := os.ReadDir(restarted.dispositionsRoot())
	if err != nil && !os.IsNotExist(err) {
		t.Fatalf("read dispositions root: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("startup recovery backfilled legacy closed output: %v", entries)
	}
}

func TestProducerDispositionDeleteJobGuardAndStateRoot(t *testing.T) {
	entry, ok := stateinventory.Lookup(stateinventory.RootDispositions)
	if !ok {
		t.Fatal("dispositions root is not registered")
	}
	if entry.Authority != stateinventory.Authoritative ||
		!entry.Backup.Included || entry.Backup.Capture != stateinventory.CaptureDirectory ||
		entry.Restore.Behavior != stateinventory.RestoreExtract ||
		entry.Retention.Mode != stateinventory.RetentionNone ||
		entry.Reset.Behavior != stateinventory.ResetWipe ||
		!entry.GC.Protected {
		t.Fatalf("dispositions root lifecycle = %+v", entry)
	}
	d, st, _ := ibNewDaemon(t)
	if err := st.CreateRepo("src"); err != nil {
		t.Fatal(err)
	}
	c1 := ibCommit(t, st, "src", "master", map[string]string{"good.txt": "good", "bad.txt": "bad"})
	p := partialQualityPipeline("disp-delete-guard", `{"maxFailureRatio":0.5}`)
	rpSavePipeline(t, d, p, 1)
	job := qualityWaitJob(t, d, p.Name, c1, nil)
	waitTerminalDeliveries(t, d)
	before, beforeRaw := dispositionForJob(t, d, job)
	if err := d.deleteJob(job.ID); err != nil {
		t.Fatalf("deleteJob: %v", err)
	}
	if _, err := os.Stat(d.jobDir(job.ID)); !os.IsNotExist(err) {
		t.Fatalf("job directory survived deletion: %v", err)
	}
	after, afterRaw := dispositionForJob(t, d, job)
	if before.ID != after.ID || before.RecordHash != after.RecordHash || !bytes.Equal(beforeRaw, afterRaw) {
		t.Fatalf("deleteJob changed or removed disposition: %s -> %s", before.RecordHash, after.RecordHash)
	}

	// Corrupt disposition JSON aborts reset rather than being wiped around.
	corruptDir := filepath.Join(d.dispositionsRoot(), "bad-commit")
	if err := os.MkdirAll(corruptDir, 0o755); err != nil {
		t.Fatal(err)
	}
	corruptFile := filepath.Join(corruptDir, "job-bad.json")
	if err := os.WriteFile(corruptFile, []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := d.reset(); err == nil {
		t.Fatal("reset succeeded with corrupt disposition metadata")
	}
	if err := os.Remove(corruptFile); err != nil {
		t.Fatal(err)
	}
	if err := d.reset(); err != nil {
		t.Fatalf("reset after removing corrupt disposition: %v", err)
	}
	if _, err := os.Stat(d.dispositionsRoot()); !os.IsNotExist(err) {
		t.Fatalf("reset did not wipe dispositions root: %v", err)
	}
}
