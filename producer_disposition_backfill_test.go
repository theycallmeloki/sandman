package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"sandman/client"
	"sandman/internal/assessment"
	"sandman/internal/disposition"
	"sandman/internal/migrations"
	"sandman/internal/quality"
	"sandman/internal/store"
)

func backfillTestDaemon(t *testing.T) (*daemon, string) {
	t.Helper()
	dir := t.TempDir()
	storeState := filepath.Join(dir, "store")
	d := &daemon{
		state:   dir,
		name:    "backfill-test",
		store:   store.New(storeState),
		hosts:   newHostRegistry(time.Minute),
		running: map[string]*runningJob{},
	}
	d.runtime()
	if err := d.store.CreateRepo("data"); err != nil {
		t.Fatalf("create repo: %v", err)
	}
	return d, storeState
}

func backfillRestartDaemon(t *testing.T, dir, storeState, name string) *daemon {
	t.Helper()
	d := &daemon{
		state:   dir,
		name:    name,
		store:   store.New(storeState),
		hosts:   newHostRegistry(time.Minute),
		running: map[string]*runningJob{},
	}
	d.runtime()
	return d
}

func backfillManagedCommit(t *testing.T, d *daemon, jobID, pipeline, lifecycle string) *store.CommitRec {
	t.Helper()
	cm, err := d.store.StartManagedCommit("data", "staging", "legacy managed output", jobID, pipeline)
	if err != nil {
		t.Fatalf("start managed commit for %s: %v", jobID, err)
	}
	if err := d.store.OverwriteFile(cm.ID, "out.txt", []byte("output-"+jobID)); err != nil {
		t.Fatalf("write managed output: %v", err)
	}
	switch lifecycle {
	case "abandoned":
		if _, err := d.store.AbandonManagedCommit(cm.ID, "legacy producer failed"); err != nil {
			t.Fatalf("abandon managed commit: %v", err)
		}
	case "retained":
		if _, err := d.store.RetainManagedCommit(cm.ID, "legacy partial output"); err != nil {
			t.Fatalf("retain managed commit: %v", err)
		}
	default:
		if _, err := d.store.FinishCommit(cm.ID, "", false); err != nil {
			t.Fatalf("finish managed commit: %v", err)
		}
	}
	rec, err := d.store.LoadCommitByID(cm.ID)
	if err != nil {
		t.Fatalf("load managed commit: %v", err)
	}
	return rec
}

func backfillWriteJob(t *testing.T, d *daemon, rec *jobRec) {
	t.Helper()
	dir := d.jobDir(rec.ID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "job.json"), b, 0o644); err != nil {
		t.Fatal(err)
	}
}

func backfillJobRec(id, pipeline, commitID, state string) *jobRec {
	return &jobRec{
		ID:               id,
		Pipeline:         pipeline,
		State:            state,
		Reason:           "legacy " + state,
		Version:          1,
		OutputCommit:     commitID,
		Started:          "2025-01-01T00:00:00Z",
		ExecutionStarted: "2025-01-01T00:00:01Z",
		Finished:         "2025-01-01T00:00:05Z",
	}
}

func backfillRun(t *testing.T, d *daemon, opts dispositionBackfillOptions) client.DispositionBackfillResult {
	t.Helper()
	res, err := d.backfillProducerDispositions(context.Background(), opts)
	if err != nil {
		t.Fatalf("backfill: %v", err)
	}
	return res
}

func backfillDispositionFor(t *testing.T, d *daemon, commitID, jobID string) *disposition.Record {
	t.Helper()
	rec, _, err := d.loadJobProducerDisposition("data", commitID, jobID)
	if err != nil {
		t.Fatalf("load backfilled disposition for %s/%s: %v", commitID, jobID, err)
	}
	return rec
}

func TestProducerDispositionBackfillComplete(t *testing.T) {
	d, _ := backfillTestDaemon(t)
	cm := backfillManagedCommit(t, d, "job-legacy-complete", "train", "finished")
	job := backfillJobRec("job-legacy-complete", "train", cm.ID, stateSuccess)
	job.Processed = 1
	job.DatumIDs = []string{"d1"}
	job.DatumStates = map[string]string{"d1": stateSuccess}
	backfillWriteJob(t, d, job)

	res := backfillRun(t, d, dispositionBackfillOptions{Limit: 10})
	if !res.Done || res.Created != 1 || res.Unknown != 0 || res.Conflicts != 0 || res.IssueCount != 0 {
		t.Fatalf("backfill result = %+v", res)
	}
	rec := backfillDispositionFor(t, d, cm.ID, job.ID)
	assertDisposition(t, rec, disposition.CompletenessComplete, "producer_complete",
		disposition.PubPublished, disposition.LifecycleFinished)
	if rec.Source != disposition.SourceBackfill || rec.Ownership != disposition.OwnershipManaged ||
		rec.Producer.JobID != job.ID || rec.Producer.Pipeline != "train" {
		t.Fatalf("backfill record identity = source %q producer %+v", rec.Source, rec.Producer)
	}
}

func TestProducerDispositionBackfillPartial(t *testing.T) {
	d, _ := backfillTestDaemon(t)
	cm := backfillManagedCommit(t, d, "job-legacy-partial", "train", "retained")
	job := backfillJobRec("job-legacy-partial", "train", cm.ID, stateFailure)
	job.Processed = 1
	job.Failed = 1
	job.DatumIDs = []string{"d1", "d2"}
	job.DatumStates = map[string]string{"d1": stateSuccess, "d2": stateFailure}
	backfillWriteJob(t, d, job)

	res := backfillRun(t, d, dispositionBackfillOptions{})
	if !res.Done || res.Created != 1 {
		t.Fatalf("backfill result = %+v", res)
	}
	rec := backfillDispositionFor(t, d, cm.ID, job.ID)
	assertDisposition(t, rec, disposition.CompletenessPartial, "partial_output",
		disposition.PubRetained, disposition.LifecycleRetained,
		"partial_output", "producer_failed")
	if !rec.Execution.Datums.PartialOutput || rec.Execution.Outcome != "partial_failure" {
		t.Fatalf("partial execution = %+v", rec.Execution)
	}
}

func TestProducerDispositionBackfillFailed(t *testing.T) {
	d, _ := backfillTestDaemon(t)
	cm := backfillManagedCommit(t, d, "job-legacy-failed", "train", "abandoned")
	job := backfillJobRec("job-legacy-failed", "train", cm.ID, stateFailure)
	job.Failed = 1
	job.DatumIDs = []string{"d1"}
	job.DatumStates = map[string]string{"d1": stateFailure}
	backfillWriteJob(t, d, job)

	res := backfillRun(t, d, dispositionBackfillOptions{})
	if !res.Done || res.Created != 1 {
		t.Fatalf("backfill result = %+v", res)
	}
	rec := backfillDispositionFor(t, d, cm.ID, job.ID)
	assertDisposition(t, rec, disposition.CompletenessFailed, "producer_failed",
		disposition.PubSuppressed, disposition.LifecycleAbandoned,
		"producer_failed", "not_published")
}

func TestProducerDispositionBackfillAbandoned(t *testing.T) {
	d, _ := backfillTestDaemon(t)
	cm := backfillManagedCommit(t, d, "job-legacy-abandoned", "train", "finished")
	job := backfillJobRec("job-legacy-abandoned", "train", cm.ID, stateKilled)
	job.TimedOut = true
	backfillWriteJob(t, d, job)

	res := backfillRun(t, d, dispositionBackfillOptions{})
	if !res.Done || res.Created != 1 {
		t.Fatalf("backfill result = %+v", res)
	}
	rec := backfillDispositionFor(t, d, cm.ID, job.ID)
	assertDisposition(t, rec, disposition.CompletenessAbandoned, "producer_killed",
		disposition.PubPublished, disposition.LifecycleFinished,
		"producer_killed", "timeout")
}

func TestProducerDispositionBackfillMissingProducerWritesUnknown(t *testing.T) {
	d, _ := backfillTestDaemon(t)
	cm := backfillManagedCommit(t, d, "job-legacy-missing", "train", "abandoned")

	res := backfillRun(t, d, dispositionBackfillOptions{})
	if !res.Done || res.Created != 1 || res.Unknown != 1 || res.Conflicts != 0 {
		t.Fatalf("backfill result = %+v", res)
	}
	rec := backfillDispositionFor(t, d, cm.ID, "job-legacy-missing")
	assertDisposition(t, rec, disposition.CompletenessUnknown, "producer_record_deleted",
		disposition.PubUnknown, disposition.LifecycleUnknown,
		"producer_disposition_unknown", "producer_record_deleted")
	if rec.Execution.State != disposition.StateMissing || rec.Source != disposition.SourceBackfill ||
		rec.TimestampSource != "durable" && rec.TimestampSource != "" {
		t.Fatalf("unknown record execution/timestamp = %+v source=%q ts=%q",
			rec.Execution, rec.Source, rec.TimestampSource)
	}
	if rec.Timestamps.RecordedAt == "" || rec.Digests.Commit == nil {
		t.Fatalf("unknown record lost durable timestamps/commit digest: %+v / %+v", rec.Timestamps, rec.Digests)
	}
}

func TestProducerDispositionBackfillMissingProducerNegativeEvidence(t *testing.T) {
	t.Run("assessment-quality-rejection", func(t *testing.T) {
		d, _ := backfillTestDaemon(t)
		cm := backfillManagedCommit(t, d, "job-legacy-assessment", "train", "abandoned")
		job := backfillJobRec("job-legacy-assessment", "train", cm.ID, stateFailure)
		backfillWriteJob(t, d, job)
		contract := quality.Contract{
			SchemaVersion: quality.ContractSchemaVersion,
			Required:      true,
			Outcome:       quality.OutcomeFailed,
			JobID:         job.ID,
			Pipeline:      job.Pipeline,
			OutputCommit:  cm.ID,
		}
		rep := quality.Report{
			SchemaVersion: quality.SchemaVersion,
			JobID:         job.ID,
			Pipeline:      job.Pipeline,
			OutputCommit:  cm.ID,
			Passed:        false,
			Checks: []quality.CheckResult{{
				Name: "nonempty", Passed: false, Status: quality.StatusFailed,
			}},
		}
		if err := quality.PrepareContract(&contract, &rep); err != nil {
			t.Fatalf("prepare quality contract: %v", err)
		}
		if err := quality.SaveReport(d.jobDir(job.ID), rep); err != nil {
			t.Fatalf("save quality report: %v", err)
		}
		job.Quality = &client.JobQuality{
			Passed:       false,
			State:        client.QualityStateFailed,
			FailedChecks: []string{"nonempty"},
		}
		job.QualityContract = &contract
		job.Outcome = &client.JobOutcome{
			SchemaVersion:         client.JobOutcomeSchemaVersion,
			Execution:             client.ExecutionOutcomeFailure,
			DataQuality:           client.DataQualityOutcomeRejected,
			Publication:           client.PublicationOutcomeSuppressed,
			OutputCommitLifecycle: client.CommitLifecycleAbandoned,
		}
		backfillWriteJob(t, d, job)
		a, err := d.buildRevisionAssessment(job)
		if err != nil {
			t.Fatalf("build assessment: %v", err)
		}
		if _, err := assessment.Save(assessment.Root(d.state), &a); err != nil {
			t.Fatalf("save assessment: %v", err)
		}
		if err := os.RemoveAll(d.jobDir(job.ID)); err != nil {
			t.Fatal(err)
		}
		rec := backfillRun(t, d, dispositionBackfillOptions{})
		if !rec.Done || rec.Created != 1 || rec.Conflicts != 0 {
			t.Fatalf("backfill result = %+v", rec)
		}
		got := backfillDispositionFor(t, d, cm.ID, "job-legacy-assessment")
		if got.Completeness != disposition.CompletenessFailed ||
			got.Reason.Code != "quality_rejected" {
			t.Fatalf("assessment-derived disposition = completeness %q reason %+v blocking %v",
				got.Completeness, got.Reason, got.BlockingReasons)
		}
		if got.Digests.AssessmentID != a.ID || got.Digests.AssessmentHash != a.AssessmentHash {
			t.Fatalf("assessment digests not anchored: %+v", got.Digests)
		}
		if got.Publication.OutputCommitLifecycle != disposition.LifecycleAbandoned {
			t.Fatalf("assessment lifecycle mismatch: %+v", got.Publication)
		}
	})

	t.Run("protected-quality-report-rejection", func(t *testing.T) {
		d, _ := backfillTestDaemon(t)
		cm := backfillManagedCommit(t, d, "job-legacy-quality", "train", "abandoned")
		contract := quality.Contract{
			SchemaVersion: quality.ContractSchemaVersion,
			Required:      true,
			Outcome:       quality.OutcomeFailed,
			JobID:         "job-legacy-quality",
			Pipeline:      "train",
			OutputCommit:  cm.ID,
		}
		rep := quality.Report{
			SchemaVersion: quality.SchemaVersion,
			JobID:         "job-legacy-quality",
			Pipeline:      "train",
			OutputCommit:  cm.ID,
			Passed:        false,
			Checks: []quality.CheckResult{{
				Name: "nonempty", Passed: false, Status: quality.StatusFailed,
			}},
		}
		if err := quality.PrepareContract(&contract, &rep); err != nil {
			t.Fatalf("prepare quality contract: %v", err)
		}
		if err := quality.SaveProtectedReport(d.state, "job-legacy-quality", rep); err != nil {
			t.Fatalf("save protected quality report: %v", err)
		}
		res := backfillRun(t, d, dispositionBackfillOptions{})
		if !res.Done || res.Created != 1 || res.Conflicts != 0 {
			t.Fatalf("backfill result = %+v", res)
		}
		got := backfillDispositionFor(t, d, cm.ID, "job-legacy-quality")
		if got.Completeness != disposition.CompletenessFailed || got.Reason.Code != "quality_rejected" ||
			got.Quality.EvidenceState != disposition.QualityFailed || !got.Quality.ProtectedMirrorAvailable {
			t.Fatalf("quality-report disposition = completeness %q reason %+v quality %+v",
				got.Completeness, got.Reason, got.Quality)
		}
	})
}

func TestProducerDispositionBackfillPreservesSettlementRecord(t *testing.T) {
	d, st, _ := ibNewDaemon(t)
	if err := st.CreateRepo("src"); err != nil {
		t.Fatal(err)
	}
	c1 := ibCommit(t, st, "src", "master", map[string]string{"a.txt": "one"})
	p := client.Pipeline{
		Name: "backfill-existing-settlement",
		Transform: &client.Transform{
			Image: "alpine:3.21",
			Cmd:   []string{"sh", "-c", `cat "$src/a.txt" > "$OUT/result.txt"`},
		},
		Input: &client.Input{Name: "src", Repo: "src", Branch: "master", Glob: "/*.txt"},
	}
	rpSavePipeline(t, d, p, 1)
	job := qualityWaitJob(t, d, p.Name, c1, nil)
	waitTerminalDeliveries(t, d)
	if job.State != stateSuccess || job.OutputCommit == "" {
		t.Fatalf("settlement job = %s output=%q", job.State, job.OutputCommit)
	}
	before, beforeRaw := dispositionForJob(t, d, job)
	path := d.dispositionPath(before.Repo, before.OutputCommit, before.Producer.Kind, before.Producer.JobID, before.FileName())
	res := backfillRun(t, d, dispositionBackfillOptions{})
	if !res.Done || res.Created != 0 || res.Existing != 1 || res.Conflicts != 0 || res.IssueCount != 0 {
		t.Fatalf("backfill over settlement record = %+v", res)
	}
	afterRaw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(beforeRaw, afterRaw) {
		t.Fatal("backfill rewrote an existing settled disposition")
	}
	if job.DispositionID != before.ID || job.DispositionHash != before.RecordHash {
		t.Fatalf("job anchors changed: %s/%s", job.DispositionID, job.DispositionHash)
	}
}

func TestProducerDispositionBackfillManualCommitNotFabricated(t *testing.T) {
	d, _ := backfillTestDaemon(t)
	cm := promotionTestCommit(t, d, "data", "master", promotionCommitOpts{
		Writes: map[string]string{"manual.txt": "manual"},
	})
	res := backfillRun(t, d, dispositionBackfillOptions{})
	if !res.Done || res.Created != 0 || res.Managed != 0 || res.Unmanaged != 1 || res.Conflicts != 0 {
		t.Fatalf("backfill result = %+v", res)
	}
	if _, err := os.Stat(d.dispositionsRoot()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("manual commit created dispositions root or records: %v", err)
	}
	if _, _, err := d.loadJobProducerDisposition("data", cm.ID, "manual"); err == nil {
		t.Fatal("manual commit unexpectedly received a disposition")
	}
}

func TestProducerDispositionBackfillIdempotentAcrossRestart(t *testing.T) {
	d, storeState := backfillTestDaemon(t)
	complete := backfillManagedCommit(t, d, "job-idem-complete", "train", "finished")
	completeJob := backfillJobRec("job-idem-complete", "train", complete.ID, stateSuccess)
	completeJob.Processed = 1
	backfillWriteJob(t, d, completeJob)

	partial := backfillManagedCommit(t, d, "job-idem-partial", "train", "retained")
	partialJob := backfillJobRec("job-idem-partial", "train", partial.ID, stateFailure)
	partialJob.Processed = 1
	partialJob.Failed = 1
	partialJob.DatumIDs = []string{"d1", "d2"}
	partialJob.DatumStates = map[string]string{"d1": stateSuccess, "d2": stateFailure}
	backfillWriteJob(t, d, partialJob)

	failed := backfillManagedCommit(t, d, "job-idem-failed", "train", "abandoned")
	failedJob := backfillJobRec("job-idem-failed", "train", failed.ID, stateFailure)
	failedJob.Failed = 1
	backfillWriteJob(t, d, failedJob)

	first := backfillRun(t, d, dispositionBackfillOptions{})
	if !first.Done || first.Created != 3 || first.Existing != 0 || first.Conflicts != 0 {
		t.Fatalf("first backfill = %+v", first)
	}
	if _, err := os.Stat(d.dispositionBackfillProgressPath()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("completed pass left progress cursor: %v", err)
	}
	snapshot := func(dir string) map[string][]byte {
		out := map[string][]byte{}
		err := filepath.WalkDir(dir, func(path string, de os.DirEntry, err error) error {
			if err != nil {
				if errors.Is(err, os.ErrNotExist) {
					return nil
				}
				return err
			}
			if de.IsDir() || strings.HasPrefix(de.Name(), ".") {
				return nil
			}
			b, rerr := os.ReadFile(path)
			if rerr != nil {
				return rerr
			}
			rel, _ := filepath.Rel(dir, path)
			out[rel] = b
			return nil
		})
		if err != nil {
			t.Fatalf("snapshot dispositions: %v", err)
		}
		return out
	}
	before := snapshot(d.dispositionsRoot())
	if len(before) != 3 {
		t.Fatalf("disposition files after first pass = %d, want 3", len(before))
	}

	// Restart under a different daemon name: deterministic derivation must
	// not depend on runtime daemon identity, and no existing record may be
	// rewritten.
	restarted := backfillRestartDaemon(t, d.state, storeState, "backfill-restarted")
	second := backfillRun(t, restarted, dispositionBackfillOptions{})
	if !second.Done || second.Created != 0 || second.Existing != 3 || second.Conflicts != 0 || second.IssueCount != 0 {
		t.Fatalf("second backfill after restart = %+v", second)
	}
	after := snapshot(restarted.dispositionsRoot())
	if len(after) != len(before) {
		t.Fatalf("disposition file count changed: %d -> %d", len(before), len(after))
	}
	for name, raw := range before {
		if !bytes.Equal(raw, after[name]) {
			t.Fatalf("backfill rewrote existing disposition %s", name)
		}
	}
	third := backfillRun(t, restarted, dispositionBackfillOptions{DryRun: true})
	if !third.Done || third.Created != 0 || third.Existing != 3 || third.DryRun != true {
		t.Fatalf("dry-run no-op backfill = %+v", third)
	}
}

func TestProducerDispositionBackfillPartialBatchAndResume(t *testing.T) {
	d, storeState := backfillTestDaemon(t)
	const total = 5
	ids := make([]string, 0, total)
	for i := range total {
		jobID := "job-batch-" + string(rune('a'+i))
		cm := backfillManagedCommit(t, d, jobID, "train", "finished")
		job := backfillJobRec(jobID, "train", cm.ID, stateSuccess)
		job.Processed = 1
		backfillWriteJob(t, d, job)
		ids = append(ids, jobID)
	}
	first := backfillRun(t, d, dispositionBackfillOptions{Limit: 2})
	if first.Done || first.Scanned != 2 || first.Created != 2 || first.Remaining != 3 || first.Next == nil {
		t.Fatalf("first bounded batch = %+v", first)
	}
	if _, err := os.Stat(d.dispositionBackfillProgressPath()); err != nil {
		t.Fatalf("partial pass did not persist progress cursor: %v", err)
	}
	createdDirs, err := os.ReadDir(d.dispositionsRoot())
	if err != nil {
		t.Fatal(err)
	}
	dirs := 0
	for _, e := range createdDirs {
		if e.IsDir() {
			dirs++
		}
	}
	if dirs != 2 {
		t.Fatalf("partial batch wrote %d disposition directories, want 2", dirs)
	}

	// Restart between batches; the persisted cursor resumes strictly after
	// the last inspected commit without rewriting earlier records.
	restarted := backfillRestartDaemon(t, d.state, storeState, "backfill-resume")
	second := backfillRun(t, restarted, dispositionBackfillOptions{Limit: 2})
	if second.Done || second.Scanned != 2 || second.Created != 2 || second.Existing != 0 || second.Remaining != 1 {
		t.Fatalf("second bounded batch = %+v", second)
	}
	third := backfillRun(t, restarted, dispositionBackfillOptions{Limit: 2})
	if !third.Done || third.Scanned != 1 || third.Created != 1 || third.Remaining != 0 || third.Next != nil {
		t.Fatalf("final bounded batch = %+v", third)
	}
	if _, err := os.Stat(restarted.dispositionBackfillProgressPath()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("completed resume left progress cursor: %v", err)
	}
	for _, jobID := range ids {
		if _, _, err := restarted.loadJobProducerDisposition("data", backfillCommitForJob(t, restarted, jobID), jobID); err != nil {
			t.Fatalf("job %s missing disposition after resume: %v", jobID, err)
		}
	}
	fourth := backfillRun(t, restarted, dispositionBackfillOptions{Limit: 10})
	if !fourth.Done || fourth.Created != 0 || fourth.Existing != total {
		t.Fatalf("post-resume idempotent pass = %+v", fourth)
	}
}

func backfillCommitForJob(t *testing.T, d *daemon, jobID string) string {
	t.Helper()
	rec, err := d.loadJobRec(jobID)
	if err != nil {
		t.Fatalf("load job %s: %v", jobID, err)
	}
	return rec.OutputCommit
}

func TestProducerDispositionBackfillDoesNotRewriteValidRecord(t *testing.T) {
	d, _ := backfillTestDaemon(t)
	cm := backfillManagedCommit(t, d, "job-preserve", "train", "abandoned")
	job := backfillJobRec("job-preserve", "train", cm.ID, stateFailure)
	job.Failed = 1
	backfillWriteJob(t, d, job)

	valid := disposition.Record{
		SchemaVersion:   disposition.SchemaVersion,
		Format:          disposition.Format,
		Repo:            "data",
		OutputCommit:    cm.ID,
		OutputBranch:    "staging",
		Ownership:       disposition.OwnershipManaged,
		Producer:        disposition.Producer{Kind: disposition.ProducerJob, JobID: job.ID, Pipeline: "train"},
		Execution:       disposition.Execution{State: disposition.StateFailure, Outcome: "failure"},
		Completeness:    disposition.CompletenessFailed,
		Reason:          disposition.Reason{Code: "producer_failed", Message: "sealed by an older classifier"},
		BlockingReasons: []string{"not_published", "producer_failed"},
		Publication: disposition.Publication{
			Outcome: disposition.PubSuppressed, OutputCommitLifecycle: disposition.LifecycleAbandoned,
		},
		Quality:    disposition.Quality{EvidenceState: disposition.QualityAbsentPolicy, FailedChecks: []string{}},
		Inputs:     disposition.Inputs{Bindings: []disposition.Binding{}, InputCommits: []string{}},
		Digests:    disposition.Digests{Scheme: disposition.DigestScheme},
		Timestamps: disposition.Timestamps{FinishedAt: "2025-01-01T00:00:05Z", RecordedAt: "2025-01-01T00:00:05Z"},
		Source:     disposition.SourceSettlement,
	}
	valid.Normalize()
	if err := valid.Seal(); err != nil {
		t.Fatal(err)
	}
	if _, err := d.saveProducerDisposition(&valid); err != nil {
		t.Fatal(err)
	}
	path := d.dispositionPath(valid.Repo, valid.OutputCommit, valid.Producer.Kind, valid.Producer.JobID, valid.FileName())
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	res := backfillRun(t, d, dispositionBackfillOptions{})
	if !res.Done || res.Created != 0 || res.Existing != 1 || res.Conflicts == 0 || res.IssueCount == 0 {
		t.Fatalf("existing-record backfill result = %+v", res)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Fatal("backfill rewrote a valid existing sealed disposition")
	}
	foundConflict := false
	for _, issue := range res.Issues {
		if issue.Code == "producer_disposition_conflict" {
			foundConflict = true
		}
	}
	if !foundConflict {
		t.Fatalf("missing integrity conflict issue for differing sealed record: %+v", res.Issues)
	}
}

func TestProducerDispositionRejectNewerSchemaAndMigrationFamily(t *testing.T) {
	d, _ := backfillTestDaemon(t)
	cm := backfillManagedCommit(t, d, "job-newer-schema", "train", "finished")
	job := backfillJobRec("job-newer-schema", "train", cm.ID, stateSuccess)
	job.Processed = 1
	backfillWriteJob(t, d, job)

	path := d.dispositionPath("data", cm.ID, disposition.ProducerJob, job.ID, "job-"+job.ID+".json")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	newer := []byte(`{"schemaVersion":2,"format":"sandman.producer-disposition","repo":"data","outputCommit":"` + cm.ID + `","producer":{"kind":"job","jobId":"` + job.ID + `"}}`)
	if err := os.WriteFile(path, newer, 0o644); err != nil {
		t.Fatal(err)
	}
	res := backfillRun(t, d, dispositionBackfillOptions{})
	if !res.Done || res.Created != 0 || res.Conflicts != 1 {
		t.Fatalf("newer-schema backfill result = %+v", res)
	}
	sawUnsupported := false
	for _, issue := range res.Issues {
		if issue.Code == "producer_disposition_schema_unsupported" {
			sawUnsupported = true
		}
	}
	if !sawUnsupported {
		t.Fatalf("newer-schema issue missing: %+v", res.Issues)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(newer, after) {
		t.Fatal("newer-schema disposition was overwritten")
	}
	if _, err := disposition.Decode(after); err == nil || !strings.Contains(err.Error(), "unsupported schemaVersion") {
		t.Fatalf("newer record decode error = %v, want unsupported schemaVersion", err)
	}

	// A newer dispositions migration family version is refused (never
	// downgraded or rewritten).
	stateDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(stateDir, "metadata"), 0o755); err != nil {
		t.Fatal(err)
	}
	registry := `{"format":"sandman-metadata","formatVersion":1,"families":{"dispositions":{"version":2}}}`
	if err := os.WriteFile(filepath.Join(stateDir, "metadata", "versions.json"), []byte(registry), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := migrations.Apply(stateDir, migrations.Options{}); !errors.Is(err, migrations.ErrNewerVersion) {
		t.Fatalf("newer dispositions family Apply error = %v, want ErrNewerVersion", err)
	}
	got, err := os.ReadFile(filepath.Join(stateDir, "metadata", "versions.json"))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != registry {
		t.Fatalf("refused newer family state was rewritten: %s", got)
	}
}

func TestProducerDispositionUnknownFailsClosed(t *testing.T) {
	f := newPromotionDispositionFixture(t)
	commitID := f.managedCommit(t, "job-unknown-producer", "train", "finished")
	res := backfillRun(t, f.d, dispositionBackfillOptions{})
	if !res.Done || res.Created != 1 || res.Unknown != 1 {
		t.Fatalf("backfill result = %+v", res)
	}
	rec := backfillDispositionFor(t, f.d, commitID, "job-unknown-producer")
	if rec.Completeness != disposition.CompletenessUnknown {
		t.Fatalf("missing-producer disposition completeness = %q, want unknown", rec.Completeness)
	}
	source := "data@" + commitID
	plan := dispositionPlan(t, f.h, source, "data@production")
	if plan.Applyable {
		t.Fatalf("unknown disposition plan unexpectedly applyable: %+v", plan)
	}
	if plan.Validation.Outcome != "unavailable" || len(plan.Blocking) == 0 || plan.Blocking[0].Code != "validation_unavailable" {
		t.Fatalf("unknown disposition blocking = outcome %q blocking %+v, want unavailable/validation_unavailable",
			plan.Validation.Outcome, plan.Blocking)
	}
	found := false
	for _, pj := range plan.Provenance.ProducerJobs {
		if pj.Eligible {
			t.Fatalf("unknown producer projected eligible: %+v", pj)
		}
		for _, reason := range pj.BlockingReasons {
			if reason == "producer_disposition_unknown" || reason == "producer_record_deleted" {
				found = true
			}
		}
	}
	if !found {
		t.Fatalf("unknown disposition plan missing blocking reasons: %+v", plan.Provenance.ProducerJobs)
	}
	dispositionApplyRefused(t, f.h, source, "data@production", f.base, "unknown-backfill-apply", "validation_unavailable")
	if got := f.d.store.HeadCommit("data", "production"); got != f.base {
		t.Fatalf("refused apply moved destination head to %q, want %q", got, f.base)
	}
}

func TestProducerDispositionBackfillStartupBoundedAndResponsive(t *testing.T) {
	d, storeState := backfillTestDaemon(t)
	const legacyJobs = 80
	for i := range legacyJobs {
		jobID := fmt.Sprintf("job-history-%03d", i)
		cm := backfillManagedCommit(t, d, jobID, "train", "abandoned")
		job := backfillJobRec(jobID, "train", cm.ID, stateFailure)
		job.Failed = 1
		backfillWriteJob(t, d, job)
	}
	startedAt := time.Now()
	restarted := backfillRestartDaemon(t, d.state, storeState, "startup-bounded")
	restarted.reconcileManagedOutputCommits()
	if elapsed := time.Since(startedAt); elapsed > 10*time.Second {
		t.Fatalf("startup recovery over %d legacy jobs took %s", legacyJobs, elapsed)
	}
	if entries, err := os.ReadDir(restarted.dispositionsRoot()); err == nil && len(entries) > 0 {
		t.Fatalf("startup recovery synchronously backfilled legacy jobs: %d entry(ies)", len(entries))
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("read dispositions root after startup: %v", err)
	}

	// The operator backfill remains bounded per pass and resumable.
	bounded := backfillRun(t, restarted, dispositionBackfillOptions{Limit: 5})
	if bounded.Scanned != 5 || bounded.Managed != 5 || bounded.Created > 5 || bounded.Done {
		t.Fatalf("bounded backfill pass = %+v", bounded)
	}
	if bounded.Created != 5 || bounded.Remaining != legacyJobs-5 || bounded.Next == nil {
		t.Fatalf("bounded backfill progress = %+v", bounded)
	}
	next := backfillRun(t, restarted, dispositionBackfillOptions{Limit: 5})
	if next.Scanned != 5 || next.Created != 5 || next.Done || next.Existing != 0 {
		t.Fatalf("resumed bounded backfill pass = %+v", next)
	}
}

func TestProducerDispositionBackfillHTTPRouteBounded(t *testing.T) {
	f := newPromotionDispositionFixture(t)
	commitID := f.managedCommit(t, "job-http-backfill", "train", "abandoned")
	job := backfillJobRec("job-http-backfill", "train", commitID, stateFailure)
	job.Failed = 1
	promotionTestWriteJob(t, f.d, job)

	mux := http.NewServeMux()
	f.d.registerPromotionRoutes(mux)
	f.d.registerDispositionRoutes(mux)
	body, _ := json.Marshal(client.DispositionBackfillRequest{Limit: 10})
	req := httptest.NewRequest(http.MethodPost, "/api/v1/dispositions/backfill", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rr := httptest.NewRecorder()
	mux.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("backfill route status=%d body=%s", rr.Code, rr.Body.String())
	}
	var res client.DispositionBackfillResult
	if err := json.Unmarshal(rr.Body.Bytes(), &res); err != nil {
		t.Fatalf("decode backfill result: %v", err)
	}
	if res.SchemaVersion != client.DispositionBackfillSchemaVersion || !res.Done || res.Created != 1 {
		t.Fatalf("HTTP backfill result = %+v", res)
	}
}
