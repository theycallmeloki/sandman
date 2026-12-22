package main

// Regression pins for durable downstream job persistence:
//
//   - an unavailable jobs directory must not let a delivery be marked
//     delivered without a durable downstream job; the publication operation
//     stays open and the delivery remains retryable;
//   - once job storage is restored, startup reconciliation creates the
//     downstream job exactly once and marks the delivery delivered, and a
//     repeated reconciliation does not spawn a duplicate.

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"sandman/client"
	"sandman/internal/store"
)

// makeJobsDirUnavailable turns <state>/jobs into a regular file. This fails
// job-directory creation with ENOTDIR for every user, including root (a
// permission-bit trick would not).
func makeJobsDirUnavailable(t *testing.T, state string) string {
	t.Helper()
	jobsPath := filepath.Join(state, "jobs")
	if err := os.WriteFile(jobsPath, []byte("not a directory"), 0o644); err != nil {
		t.Fatalf("make jobs directory unavailable: %v", err)
	}
	return jobsPath
}

func TestPublicationUnavailableJobDirLeavesDeliveryUnresolved(t *testing.T) {
	f := newPublicationFix(t, "pub-in")
	jobsPath := makeJobsDirUnavailable(t, f.d.state)

	cm, err := f.d.publishCommit(&commitPublication{
		Repo:       "pub-in",
		Branch:     "master",
		Provenance: []string{"source-commit"},
		Notify:     true,
		Write:      publicationWrite(t, f.st, "f.txt", "payload"),
	})
	if err != nil {
		t.Logf("publishCommit reported the unresolved downstream delivery: %v", err)
	}
	if cm.ID == "" {
		t.Fatalf("publication did not produce a revision")
	}
	if got := f.st.HeadCommit("pub-in", "master"); got != cm.ID {
		t.Fatalf("head after publication = %q, want %q", got, cm.ID)
	}
	stored, lerr := f.st.LoadCommitByID(cm.ID)
	if lerr != nil || !stored.Finished {
		t.Fatalf("revision = %+v (err %v), want finished", stored, lerr)
	}

	key := publicationKey("pub-in", "master", cm.ID)
	rec, ok := f.d.loadCommitDelivery(key)
	if !ok {
		t.Fatalf("delivery record was not journaled")
	}
	if rec.State == deliveryDelivered {
		t.Fatalf("delivery marked delivered without a durable downstream job")
	}
	if rec.State != deliveryDelivering && rec.State != deliveryPending {
		t.Fatalf("delivery state = %q, want unresolved delivering or pending", rec.State)
	}
	if op, oerr := f.d.loadOperationJournal(opKindPublication, cm.ID); oerr != nil || op == nil {
		t.Fatalf("publication operation after failed job persistence = %+v (err %v), want still open", op, oerr)
	}
	if _, statErr := os.Stat(jobsPath); statErr != nil || !fileIsRegular(jobsPath) {
		t.Fatalf("jobs path is no longer the unavailable placeholder: %v", statErr)
	}

	// Restore durable job storage and let startup reconciliation retry the
	// unresolved delivery.
	if err := os.Remove(jobsPath); err != nil {
		t.Fatalf("restore jobs directory: %v", err)
	}
	f.d.reconcileCommitDeliveries()
	job := waitPublicationJob(t, f.d, "pub-down")
	if job.State != stateFailure {
		t.Fatalf("recovered job state = %s, want the refused-dispatch failure", job.State)
	}
	if !containsEntry(job.InputCommits, cm.ID) {
		t.Fatalf("recovered job inputs = %v, want the delivered revision %s", job.InputCommits, cm.ID)
	}
	rec, ok = f.d.loadCommitDelivery(key)
	if !ok || rec.State != deliveryDelivered {
		t.Fatalf("recovered delivery = %+v (found %t), want delivered", rec, ok)
	}
	if op, oerr := f.d.loadOperationJournal(opKindPublication, cm.ID); oerr != nil || op != nil {
		t.Fatalf("publication operation after recovery = %+v (err %v), want completed", op, oerr)
	}
	if jobs := f.d.mustListJobs(); len(jobs) != 1 {
		t.Fatalf("recovery created %d jobs, want exactly 1: %v", len(jobs), jobs)
	}
}

func fileIsRegular(path string) bool {
	fi, err := os.Stat(path)
	return err == nil && fi.Mode().IsRegular()
}

func TestPublicationRestoreReconcileCreatesEachJobExactlyOnce(t *testing.T) {
	f := newPublicationFix(t, "pub-in")
	second := &pipelineRec{
		Pipeline: client.Pipeline{
			Name:      "pub-down-2",
			Transform: &client.Transform{Image: "alpine"},
			Input:     &client.Input{Repo: "pub-in", Branch: "master", Glob: "/*"},
			Requires:  &client.ContextRequires{Pack: "absent-pack@master", Subject: "subject"},
		},
		State:   stateRunning,
		Version: 1,
	}
	if err := f.d.savePipeline(second); err != nil {
		t.Fatalf("save second downstream pipeline: %v", err)
	}
	jobsPath := makeJobsDirUnavailable(t, f.d.state)

	cm, _ := f.d.publishCommit(&commitPublication{
		Repo:       "pub-in",
		Branch:     "master",
		Provenance: []string{"source-commit"},
		Notify:     true,
		Write:      publicationWrite(t, f.st, "f.txt", "payload"),
	})
	if cm.ID == "" {
		t.Fatalf("publication did not produce a revision")
	}
	key := publicationKey("pub-in", "master", cm.ID)
	if rec, ok := f.d.loadCommitDelivery(key); !ok || rec.State == deliveryDelivered {
		t.Fatalf("delivery before restore = %+v (found %t), want unresolved", rec, ok)
	}

	if err := os.Remove(jobsPath); err != nil {
		t.Fatalf("restore jobs directory: %v", err)
	}
	f.d.reconcileCommitDeliveries()
	waitPublicationJob(t, f.d, "pub-down")
	waitPublicationJob(t, f.d, "pub-down-2")
	if jobs := f.d.mustListJobs(); len(jobs) != 2 {
		t.Fatalf("recovery created %d jobs, want one per pipeline: %v", len(jobs), jobs)
	}
	rec, ok := f.d.loadCommitDelivery(key)
	if !ok || rec.State != deliveryDelivered {
		t.Fatalf("delivery after recovery = %+v (found %t), want delivered", rec, ok)
	}

	f.d.reconcileCommitDeliveries()
	if jobs := f.d.mustListJobs(); len(jobs) != 2 {
		t.Fatalf("repeated reconciliation spawned %d jobs, want still 2: %v", len(jobs), jobs)
	}
	for _, j := range f.d.mustListJobs() {
		if !containsEntry(j.InputCommits, cm.ID) {
			t.Fatalf("job %s inputs = %v, want revision %s", j.ID, j.InputCommits, cm.ID)
		}
	}
}

func TestSubscriberLedgerPartialFailureRetryAndRestart(t *testing.T) {
	f := newPublicationFix(t, "pub-in")
	second := &pipelineRec{
		Pipeline: client.Pipeline{
			Name:      "pub-down-2",
			Transform: &client.Transform{Image: "alpine"},
			Input:     &client.Input{Repo: "pub-in", Branch: "master", Glob: "/*"},
			Requires:  &client.ContextRequires{Pack: "absent-pack@master", Subject: "subject"},
		},
		State:   stateRunning,
		Version: 1,
	}
	if err := f.d.savePipeline(second); err != nil {
		t.Fatalf("save second downstream pipeline: %v", err)
	}
	withPublicationFault(t, f.d, func(step string, cm client.Commit) error {
		if step == publicationBeforeSubscriberJob+":pub-down-2" {
			return errors.New("injected subscriber job failure")
		}
		return nil
	})

	cm, err := f.d.publishCommit(&commitPublication{
		Repo:       "pub-in",
		Branch:     "master",
		Provenance: []string{"source-commit"},
		Notify:     true,
		Write:      publicationWrite(t, f.st, "f.txt", "payload"),
	})
	if err != nil {
		t.Logf("publishCommit reported the unresolved subscriber: %v", err)
	}
	if cm.ID == "" {
		t.Fatalf("publication did not produce a revision")
	}
	waitPublicationJob(t, f.d, "pub-down")
	key := publicationKey("pub-in", "master", cm.ID)
	rec, ok := f.d.loadCommitDelivery(key)
	if !ok {
		t.Fatalf("delivery record was not journaled")
	}
	if rec.State == deliveryDelivered {
		t.Fatalf("delivery marked delivered with a failed subscriber: %+v", rec)
	}
	okOut, ok := rec.Subscriber("pub-down")
	if !ok || okOut.State != subscriberDelivered || okOut.JobID == "" {
		t.Fatalf("pub-down outcome = %+v (found %t), want delivered with job id", okOut, ok)
	}
	failOut, ok := rec.Subscriber("pub-down-2")
	if !ok || failOut.State != subscriberFailed || failOut.Attempts != 1 ||
		!strings.Contains(failOut.LastError, "injected subscriber job failure") ||
		failOut.NextAttemptAt == "" {
		t.Fatalf("pub-down-2 outcome = %+v (found %t), want failed attempt with retry timing", failOut, ok)
	}
	if jobs := f.d.mustListJobs(); len(jobs) != 1 || jobs[0].Pipeline != "pub-down" {
		t.Fatalf("jobs before retry = %v, want only pub-down", jobs)
	}
	if op, oerr := f.d.loadOperationJournal(opKindPublication, cm.ID); oerr != nil || op == nil {
		t.Fatalf("publication operation before retry = %+v (err %v), want still open", op, oerr)
	}

	// Restart before retry over the same durable state: the per-subscriber
	// ledger must survive and a fresh daemon (no fault injected) reconciles.
	dir := f.d.state
	restarted := &daemon{state: dir, store: store.New(filepath.Join(dir, "store")), name: "p1", running: map[string]*runningJob{}}
	t.Cleanup(func() { waitTerminalDeliveries(t, restarted) })
	reloaded, ok := restarted.loadCommitDelivery(key)
	if !ok {
		t.Fatalf("delivery record did not survive restart")
	}
	if reloaded.State == deliveryDelivered {
		t.Fatalf("delivery became delivered across restart with a failed subscriber: %+v", reloaded)
	}
	if out, ok := reloaded.Subscriber("pub-down"); !ok || out.State != subscriberDelivered || out.JobID != okOut.JobID {
		t.Fatalf("pub-down ledger after restart = %+v (found %t), want delivered job %q", out, ok, okOut.JobID)
	}
	if out, ok := reloaded.Subscriber("pub-down-2"); !ok || out.State != subscriberFailed || out.Attempts != 1 {
		t.Fatalf("pub-down-2 ledger after restart = %+v (found %t), want failed", out, ok)
	}
	if reloaded.SubscribersResolved() {
		t.Fatalf("failed subscriber resolved before retry: %+v", reloaded)
	}

	restarted.reconcileCommitDeliveries()
	waitPublicationJob(t, restarted, "pub-down-2")
	jobs := restarted.mustListJobs()
	if len(jobs) != 2 {
		t.Fatalf("retry created %d jobs, want exactly 2: %v", len(jobs), jobs)
	}
	counts := map[string]int{}
	for _, j := range jobs {
		counts[j.Pipeline]++
	}
	if counts["pub-down"] != 1 || counts["pub-down-2"] != 1 {
		t.Fatalf("job counts after retry = %v, want one job per subscriber", counts)
	}
	rec, ok = restarted.loadCommitDelivery(key)
	if !ok || rec.State != deliveryDelivered {
		t.Fatalf("delivery after retry = %+v (found %t), want delivered", rec, ok)
	}
	for _, name := range []string{"pub-down", "pub-down-2"} {
		out, ok := rec.Subscriber(name)
		if !ok || out.State != subscriberDelivered || out.JobID == "" {
			t.Fatalf("subscriber %s after retry = %+v (found %t), want delivered", name, out, ok)
		}
	}
	if op, oerr := restarted.loadOperationJournal(opKindPublication, cm.ID); oerr != nil || op != nil {
		t.Fatalf("publication operation after retry = %+v (err %v), want completed", op, oerr)
	}

	// Repeated reconciliation and another restart after the retry must not
	// duplicate either subscriber's job or lose the delivered ledger.
	restarted.reconcileCommitDeliveries()
	if jobs := restarted.mustListJobs(); len(jobs) != 2 {
		t.Fatalf("repeated reconciliation produced %d jobs, want still 2: %v", len(jobs), jobs)
	}
	after := &daemon{state: dir, store: store.New(filepath.Join(dir, "store")), name: "p1", running: map[string]*runningJob{}}
	t.Cleanup(func() { waitTerminalDeliveries(t, after) })
	after.reconcileCommitDeliveries()
	if jobs := after.mustListJobs(); len(jobs) != 2 {
		t.Fatalf("restart after retry produced %d jobs, want still 2: %v", len(jobs), jobs)
	}
	rec, ok = after.loadCommitDelivery(key)
	if !ok || rec.State != deliveryDelivered || !rec.SubscribersResolved() {
		t.Fatalf("delivery after post-retry restart = %+v (found %t), want delivered", rec, ok)
	}
}
