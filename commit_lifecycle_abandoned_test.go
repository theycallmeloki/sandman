package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"sandman/client"
	"sandman/internal/store"
)

// TestManagedOutputCommitLifecycleRejectedQualityJobAbandonsManagedOutputCommit is the permanent
// managed-output-commit lifecycle fixture: a quality-rejected job that opened a normal output commit must
// not leave an open commit on the production branch. Before the fix the
// managed output commit stayed open (Finished=false); the post-fix
// disposition is an explicit terminal abandoned lifecycle with no branch
// advancement.
func TestManagedOutputCommitLifecycleRejectedQualityJobAbandonsManagedOutputCommit(t *testing.T) {
	d, st, _ := ibNewDaemon(t)
	if err := st.CreateRepo("src"); err != nil {
		t.Fatal(err)
	}
	c1 := ibCommit(t, st, "src", "master", map[string]string{"a.txt": "one"})
	p := qualityTestPipeline("quality-reject", `{
		"minFiles": 1,
		"requiredPaths": ["missing.txt"],
		"quarantine": {"onFailure": "fail"}
	}`)
	rpSavePipeline(t, d, p, 1)
	job := qualityWaitJob(t, d, p.Name, c1, nil)
	waitTerminalDeliveries(t, d)
	if job.State != stateFailure || !strings.Contains(job.Reason, "quality gate failed") {
		t.Fatalf("rejected quality job = %q (%s)", job.State, job.Reason)
	}
	if job.OutputCommit == "" {
		t.Fatal("rejected quality job did not record its managed output commit")
	}
	if got := st.HeadCommit(p.Name, "master"); got != "" {
		t.Fatalf("production output branch advanced to %q on quality rejection", got)
	}
	cm, err := st.LoadCommitByID(job.OutputCommit)
	if err != nil {
		t.Fatalf("load output commit: %v", err)
	}
	if !cm.Finished || cm.Lifecycle != client.CommitLifecycleAbandoned ||
		cm.ManagedJobID != job.ID || cm.ManagedPipeline != p.Name ||
		cm.LifecycleReason == "" || cm.LifecycleAt == "" {
		t.Fatalf("rejected output commit lifecycle = %+v", cm)
	}
	wire, err := st.InspectCommit(job.OutputCommit)
	if err != nil {
		t.Fatal(err)
	}
	if wire.Lifecycle != client.CommitLifecycleAbandoned || wire.ManagedJobID != job.ID {
		t.Fatalf("inspected abandoned commit = %+v", wire)
	}
	if job.Outcome == nil || job.Outcome.Publication != client.PublicationOutcomeSuppressed ||
		job.Outcome.DataQuality != client.DataQualityOutcomeRejected ||
		job.Outcome.Execution != client.ExecutionOutcomeFailure ||
		job.Outcome.OutputCommitLifecycle != client.CommitLifecycleAbandoned {
		t.Fatalf("rejected quality outcome = %+v", job.Outcome)
	}
	sum := st.ManagedCommitSummary()
	if sum.Total != 1 || sum.Abandoned != 1 || sum.Open != 0 || len(sum.Reasons) == 0 {
		t.Fatalf("managed commit summary = %+v", sum)
	}
	// Abandoned commits are intentional dispositions, not orphaned
	// publication failures.
	for _, orphan := range st.OrphanFinishedCommits() {
		if orphan.ID == job.OutputCommit {
			t.Fatalf("abandoned managed commit reported as orphan: %+v", orphan)
		}
	}
}

func newLifecycleRestartDaemon(dir string) *daemon {
	return &daemon{
		state:   dir,
		name:    "lifecycle-restart",
		store:   store.New(filepath.Join(dir, "store")),
		runner:  &processRunner{},
		running: map[string]*runningJob{},
	}
}

// TestManagedOutputCommitLifecycleStartupRecoveryAbandonsTerminalRejectedOpenCommit covers the crash
// window between durable terminal rejection and the orchestrator's
// abandonment call: startup recovery abandons the managed commit without
// losing its record or blobs.
func TestManagedOutputCommitLifecycleStartupRecoveryAbandonsTerminalRejectedOpenCommit(t *testing.T) {
	d, st, dir := ibNewDaemon(t)
	cm, err := st.StartManagedCommit("recover-pipe", "master", "", "job-recover", "recover-pipe")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.OverwriteFile(cm.ID, "artifact.txt", []byte("rejected-evidence")); err != nil {
		t.Fatal(err)
	}
	rec := &jobRec{
		ID: "job-recover", Pipeline: "recover-pipe", State: stateFailure,
		Reason: "quality gate failed", Started: now(), Finished: now(), OutputCommit: cm.ID,
		Outcome: &client.JobOutcome{
			Execution:         client.ExecutionOutcomeFailure,
			DataQuality:       client.DataQualityOutcomeRejected,
			Publication:       client.PublicationOutcomeSuppressed,
			PublicationReason: "quality gate failed",
		},
	}
	if err := d.saveJob(rec); err != nil {
		t.Fatal(err)
	}
	// The fixture is pre-fix state: the commit is still open.
	pre, err := st.LoadCommitByID(cm.ID)
	if err != nil || pre.Finished {
		t.Fatalf("pre-recovery commit = %+v err=%v, want open", pre, err)
	}
	d2 := newLifecycleRestartDaemon(dir)
	d2.markStaleJobsFailed()
	post, err := d2.store.LoadCommitByID(cm.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !post.Finished || post.Lifecycle != client.CommitLifecycleAbandoned ||
		post.ManagedJobID != "job-recover" || !strings.Contains(post.LifecycleReason, "recovered") {
		t.Fatalf("recovered commit = %+v", post)
	}
	if got := d2.store.HeadCommit("recover-pipe", "master"); got != "" {
		t.Fatalf("recovery advanced branch head to %q", got)
	}
	if got, err := d2.store.GetFile(cm.ID, "artifact.txt"); err != nil || string(got) != "rejected-evidence" {
		t.Fatalf("abandoned commit evidence lost: %q, %v", got, err)
	}
	sum := d2.store.ManagedCommitSummary()
	if sum.Abandoned != 1 || sum.Open != 0 {
		t.Fatalf("recovered managed summary = %+v", sum)
	}
	// Recovery is idempotent across another restart.
	d3 := newLifecycleRestartDaemon(dir)
	d3.markStaleJobsFailed()
	again, err := d3.store.LoadCommitByID(cm.ID)
	if err != nil || again.Lifecycle != client.CommitLifecycleAbandoned || !again.Finished {
		t.Fatalf("second restart commit = %+v err=%v", again, err)
	}
}

// TestManagedOutputCommitLifecycleManagedCommitRetainedPartialRecoveryUploadsStagedOutput covers startup
// recovery of a terminal retained partial-output commit.
func TestManagedOutputCommitLifecycleManagedCommitRetainedPartialRecoveryUploadsStagedOutput(t *testing.T) {
	d, st, dir := ibNewDaemon(t)
	cm, err := st.StartManagedCommit("retain-pipe", "master", "", "job-retain", "retain-pipe")
	if err != nil {
		t.Fatal(err)
	}
	outDir := filepath.Join(d.jobDir("job-retain"), "out")
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outDir, "result.txt"), []byte("partial-good"), 0o644); err != nil {
		t.Fatal(err)
	}
	rec := &jobRec{
		ID: "job-retain", Pipeline: "retain-pipe", State: stateFailure,
		Reason:  "datum failed; partial output retained by policy",
		Started: now(), Finished: now(), OutputCommit: cm.ID,
		Processed: 1, Failed: 1,
		Quality: &client.JobQuality{State: client.QualityStatePassed, Passed: true},
		Outcome: &client.JobOutcome{
			Execution:           client.ExecutionOutcomePartialFailure,
			DataQuality:         client.DataQualityOutcomePassed,
			Publication:         client.PublicationOutcomeRetained,
			PartialOutputPolicy: client.PartialOutputPolicyRetain,
			PublicationReason:   "partial output retained by policy",
		},
	}
	if err := d.saveJob(rec); err != nil {
		t.Fatal(err)
	}
	d2 := newLifecycleRestartDaemon(dir)
	d2.markStaleJobsFailed()
	post, err := d2.store.LoadCommitByID(cm.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !post.Finished || post.Lifecycle != client.CommitLifecycleRetained {
		t.Fatalf("recovered retained commit = %+v", post)
	}
	if got := d2.store.HeadCommit("retain-pipe", "master"); got != "" {
		t.Fatalf("retained recovery advanced branch head to %q", got)
	}
	if got, err := d2.store.GetFile(cm.ID, "result.txt"); err != nil || string(got) != "partial-good" {
		t.Fatalf("retained staged output = %q, %v", got, err)
	}
	sum := d2.store.ManagedCommitSummary()
	if sum.Retained != 1 || sum.Open != 0 || sum.Abandoned != 0 {
		t.Fatalf("retained managed summary = %+v", sum)
	}
}

// TestManagedOutputCommitLifecycleManagedCommitDiscardCleanupIsNonDestructive pins the abandoned ->
// discarded cleanup acknowledgement: records and blobs remain intact for
// evidence and operations stay non-destructive.
func TestManagedOutputCommitLifecycleManagedCommitDiscardCleanupIsNonDestructive(t *testing.T) {
	d, st, _ := ibNewDaemon(t)
	_ = d
	cm, err := st.StartManagedCommit("cleanup-pipe", "master", "", "job-cleanup", "cleanup-pipe")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.OverwriteFile(cm.ID, "result.txt", []byte("evidence")); err != nil {
		t.Fatal(err)
	}
	retainedOpen, err := st.StartManagedCommit("cleanup-pipe", "master", "", "job-open", "cleanup-pipe")
	if err != nil {
		t.Fatal(err)
	}
	abandoned, err := st.AbandonManagedCommit(cm.ID, "quality gate rejected output")
	if err != nil {
		t.Fatal(err)
	}
	if !abandoned.Finished || abandoned.Lifecycle != client.CommitLifecycleAbandoned {
		t.Fatalf("abandoned commit = %+v", abandoned)
	}
	// Abandon is idempotent for an already-abandoned commit.
	if again, err := st.AbandonManagedCommit(cm.ID, "duplicate"); err != nil || again.Lifecycle != client.CommitLifecycleAbandoned {
		t.Fatalf("idempotent abandon = %+v err=%v", again, err)
	}
	// Discard is only valid for an abandoned managed commit.
	if _, err := st.DiscardAbandonedCommit(retainedOpen.ID, "not abandoned"); err == nil {
		t.Fatal("discarded an open managed commit")
	}
	discarded, err := st.DiscardAbandonedCommit(cm.ID, "operator cleanup acknowledgement")
	if err != nil {
		t.Fatal(err)
	}
	if !discarded.Finished || discarded.Lifecycle != client.CommitLifecycleDiscarded ||
		discarded.LifecycleReason != "operator cleanup acknowledgement" {
		t.Fatalf("discarded commit = %+v", discarded)
	}
	if again, err := st.DiscardAbandonedCommit(cm.ID, "again"); err != nil || again.Lifecycle != client.CommitLifecycleDiscarded {
		t.Fatalf("idempotent discard = %+v err=%v", again, err)
	}
	if got, err := st.GetFile(cm.ID, "result.txt"); err != nil || string(got) != "evidence" {
		t.Fatalf("discard destroyed commit evidence: %q, %v", got, err)
	}
	if got := st.HeadCommit("cleanup-pipe", "master"); got != "" {
		t.Fatalf("discard advanced branch head to %q", got)
	}
	rec, err := st.LoadCommitByID(cm.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(rec.Ops) == 0 || rec.Lifecycle != client.CommitLifecycleDiscarded {
		t.Fatalf("discarded record lost ops/lifecycle: %+v", rec)
	}
	sum := st.ManagedCommitSummary()
	if sum.Discarded != 1 || sum.Abandoned != 0 || sum.Open != 1 || sum.Total != 2 {
		t.Fatalf("managed summary = %+v", sum)
	}
	raw, err := json.Marshal(discarded)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"lifecycle":"discarded"`) {
		t.Fatalf("discarded commit JSON = %s", raw)
	}
}
