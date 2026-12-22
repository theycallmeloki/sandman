package main

// Publication durability pins:
//
//   - A finished revision and its downstream delivery are one durable step.
//     A crash after the head advanced reconciles into exactly one downstream
//     job; a crash before publication leaves no finished revision and no
//     event; an interrupted delivery is retried without double-firing a
//     pipeline.
//   - The commit API, pipeline output, spout/git/cron revisions, size-trigger
//     snapshots, and statistics commits all use the same publication
//     primitive, so every one of them stamps provenance and journals its
//     delivery before the head moves.
//
// The tests inject failures at the publication durability boundaries
// through publicationFault, the seam the crash harness reuses.

import (
	"errors"
	"testing"

	"sandman/client"
	"sandman/internal/store"
)

// publicationFix is one publishing daemon's world: a source repo and a
// downstream pipeline that refuses dispatch synchronously (a missing
// context pack), so a notification is observable as a durable job record
// without a container runtime.
type publicationFix struct {
	d  *daemon
	st *store.Store
}

func newPublicationFix(t *testing.T, repo string) publicationFix {
	t.Helper()
	d, st, _ := newPublicationTestDaemon(t)
	newPublicationTestRepo(t, st, repo)
	down := &pipelineRec{
		Pipeline: client.Pipeline{
			Name:      "pub-down",
			Transform: &client.Transform{Image: "alpine"},
			Input:     &client.Input{Repo: repo, Branch: "master", Glob: "/*"},
			Requires:  &client.ContextRequires{Pack: "absent-pack@master", Subject: "subject"},
		},
		State:   stateRunning,
		Version: 1,
	}
	if err := d.savePipeline(down); err != nil {
		t.Fatalf("save downstream pipeline: %v", err)
	}
	return publicationFix{d: d, st: st}
}

func withPublicationFault(t *testing.T, d *daemon, fault func(step string, cm client.Commit) error) {
	t.Helper()
	d.runtime().publicationFault = fault
	t.Cleanup(func() { d.runtime().publicationFault = nil })
}

func publicationWrite(t *testing.T, st *store.Store, path, content string) func(string) error {
	t.Helper()
	return func(commitID string) error {
		return st.OverwriteFile(commitID, path, []byte(content))
	}
}

// TestPublicationCrashAfterHeadDeliversOnce — the revision is durable but
// the process dies before notifying downstream. Startup reconciliation must
// find the pending delivery and fire exactly once; a second reconciliation
// must not fire again.
func TestPublicationCrashAfterHeadDeliversOnce(t *testing.T) {
	f := newPublicationFix(t, "pub-in")
	withPublicationFault(t, f.d, func(step string, cm client.Commit) error {
		if step == publicationAfterHead {
			return errors.New("injected crash after head")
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
	if err == nil {
		t.Fatalf("publication fault was not surfaced")
	}
	if got := f.st.HeadCommit("pub-in", "master"); got != cm.ID {
		t.Fatalf("head after injected crash = %q, want the finished revision %q", got, cm.ID)
	}
	stored, lerr := f.st.LoadCommitByID(cm.ID)
	if lerr != nil || !stored.Finished || !containsEntry(stored.Provenance, "source-commit") {
		t.Fatalf("finished revision = %+v (err %v), want finished with provenance", stored, lerr)
	}
	rec, ok := f.d.loadCommitDelivery(publicationKey("pub-in", "master", cm.ID))
	if !ok || rec.State != deliveryPending {
		t.Fatalf("delivery after injected crash = %+v (found %t), want pending", rec, ok)
	}
	if jobs := f.d.mustListJobs(); len(jobs) != 0 {
		t.Fatalf("downstream fired before reconciliation: %v", jobs)
	}

	f.d.runtime().publicationFault = nil
	f.d.reconcileCommitDeliveries()
	job := waitPublicationJob(t, f.d, "pub-down")
	if job.State != stateFailure {
		t.Fatalf("downstream job state = %s, want the refused-dispatch failure", job.State)
	}
	if !containsEntry(job.InputCommits, cm.ID) {
		t.Fatalf("downstream job inputs = %v, want the delivered revision %s", job.InputCommits, cm.ID)
	}

	// A second reconciliation must recognize the delivered record, not fire
	// the pipeline again.
	f.d.reconcileCommitDeliveries()
	if jobs := f.d.mustListJobs(); len(jobs) != 1 {
		t.Fatalf("redelivery spawned %d jobs, want exactly 1: %v", len(jobs), jobs)
	}
}

// TestPublicationCrashBeforeHeadLeavesNothing — a crash after the delivery
// intent but before the finish must leave no finished revision and no
// event; the pending intent is discarded, not retried.
func TestPublicationCrashBeforeHeadLeavesNothing(t *testing.T) {
	f := newPublicationFix(t, "pub-in")
	var open client.Commit
	withPublicationFault(t, f.d, func(step string, cm client.Commit) error {
		open = cm
		if step == publicationAfterIntent {
			return errors.New("injected crash before head")
		}
		return nil
	})

	_, err := f.d.publishCommit(&commitPublication{
		Repo:   "pub-in",
		Branch: "master",
		Notify: true,
		Write:  publicationWrite(t, f.st, "f.txt", "payload"),
	})
	if err == nil {
		t.Fatalf("publication fault was not surfaced")
	}
	if open.ID == "" {
		t.Fatalf("fault seam did not observe the open commit")
	}
	if head := f.st.HeadCommit("pub-in", "master"); head != "" {
		t.Fatalf("head after pre-publication crash = %q, want none", head)
	}
	if stored, lerr := f.st.LoadCommitByID(open.ID); lerr != nil || stored.Finished {
		t.Fatalf("open commit = %+v (err %v), want unfinished", stored, lerr)
	}
	if _, ok := f.d.loadCommitDelivery(publicationKey("pub-in", "master", open.ID)); ok {
		t.Fatalf("pre-publication intent was not discarded")
	}

	f.d.runtime().publicationFault = nil
	f.d.reconcileCommitDeliveries()
	if jobs := f.d.mustListJobs(); len(jobs) != 0 {
		t.Fatalf("pre-publication crash produced %d job(s)", len(jobs))
	}
}

// TestFinishPublishedCommitIsIdempotent — the HTTP/MCP finish producer uses
// the same primitive: the first finish delivers downstream, and a repeated
// finish of the committed revision neither republishes nor redelivers.
func TestFinishPublishedCommitIsIdempotent(t *testing.T) {
	f := newPublicationFix(t, "api-in")
	cm, err := f.st.StartCommit("api-in", "master", "")
	if err != nil {
		t.Fatalf("start API commit: %v", err)
	}
	if err := f.st.OverwriteFile(cm.ID, "f.txt", []byte("authored")); err != nil {
		t.Fatalf("write API commit: %v", err)
	}
	fin, err := f.d.finishPublishedCommit(cm.ID, "authored head", false)
	if err != nil {
		t.Fatalf("finish published commit: %v", err)
	}
	waitPublicationJob(t, f.d, "pub-down")

	if _, err := f.d.finishPublishedCommit(cm.ID, "again", false); err == nil {
		t.Fatalf("repeated finish was accepted")
	}
	f.d.reconcileCommitDeliveries()
	if jobs := f.d.mustListJobs(); len(jobs) != 1 {
		t.Fatalf("repeated finish produced %d jobs, want 1: %v", len(jobs), jobs)
	}
	if got := f.st.HeadCommit("api-in", "master"); got != fin.ID {
		t.Fatalf("head after repeated finish = %q, want %q", got, fin.ID)
	}
}

// TestCommitRevisionProducerJournalsDelivery — a spout/git/cron revision
// uses the shared publication primitive: its provenance is stamped with the
// finish and its downstream delivery is consumed (not only the in-memory
// call).
func TestCommitRevisionProducerJournalsDelivery(t *testing.T) {
	f := newPublicationFix(t, "producer-repo")

	if !f.d.commitRevision("producer-repo", "master", func(commitID string) bool {
		return f.st.OverwriteFile(commitID, "out.txt", []byte("cycle")) == nil
	}, []string{"spec-commit"}) {
		t.Fatalf("commitRevision refused a valid publication")
	}
	cm, err := f.st.HeadCommitRec("producer-repo", "master")
	if err != nil {
		t.Fatalf("head: %v", err)
	}
	if !containsEntry(cm.Provenance, "spec-commit") {
		t.Fatalf("published revision provenance = %v, want spec-commit", cm.Provenance)
	}
	rec, ok := f.d.loadCommitDelivery(publicationKey("producer-repo", "master", cm.ID))
	if !ok || rec.State != deliveryDelivered {
		t.Fatalf("producer delivery = %+v (found %t), want delivered", rec, ok)
	}
	waitPublicationJob(t, f.d, "pub-down")
}

// TestStatsProducerUsesSuppressedDelivery — a statistics commit is durable
// with its provenance and journals a suppressed delivery; the producer's
// existing trigger-timing decision later promotes it, and a repeated notify
// does not double-fire. This is the non-output producer pin.
func TestStatsProducerUsesSuppressedDelivery(t *testing.T) {
	d, st, _ := newPublicationTestDaemon(t)
	newPublicationTestRepo(t, st, "stats-out")
	down := &pipelineRec{
		Pipeline: client.Pipeline{
			Name:      "stats-down",
			Transform: &client.Transform{Image: "alpine"},
			Input:     &client.Input{Repo: "stats-out", Branch: "stats", Glob: "/*"},
			Requires:  &client.ContextRequires{Pack: "absent-pack@master", Subject: "subject"},
		},
		State:   stateRunning,
		Version: 1,
	}
	if err := d.savePipeline(down); err != nil {
		t.Fatalf("save stats consumer: %v", err)
	}
	pl := pipelineRec{Pipeline: client.Pipeline{Name: "stats-out"}, State: stateRunning, Version: 1}
	dedup := map[string]datumState{"d1": {Hash: "h1", Outcome: stateSuccess}}
	datums := []datum{{ID: "d1"}}
	id := d.writeStatsCommit(pl, dedup, datums, []string{"job-input"})
	if id == "" {
		t.Fatalf("writeStatsCommit published nothing")
	}
	cm, err := st.InspectCommit(id)
	if err != nil {
		t.Fatalf("inspect stats commit: %v", err)
	}
	if !containsEntry(cm.Provenance, "job-input") {
		t.Fatalf("stats provenance = %v, want job-input", cm.Provenance)
	}
	rec, ok := d.loadCommitDelivery(publicationKey("stats-out", "stats", id))
	if !ok || rec.State != deliverySuppressed || rec.Notify {
		t.Fatalf("stats delivery = %+v (found %t), want suppressed", rec, ok)
	}
	if jobs := d.mustListJobs(); len(jobs) != 0 {
		t.Fatalf("suppressed stats delivery fired early: %v", jobs)
	}

	// The producer's success path decides the wave is real.
	d.notifyCommit(cm)
	waitPublicationJob(t, d, "stats-down")
	d.notifyCommit(cm)
	if jobs := d.mustListJobs(); len(jobs) != 1 {
		t.Fatalf("repeated stats notify spawned %d jobs, want 1: %v", len(jobs), jobs)
	}
}

// TestInterruptedDeliverySkipsAlreadySpawnedPipelines — a crash after a job
// was saved but before the delivery was marked leaves the record in the
// delivering state. The retry reads the job's delivery key and skips that
// pipeline instead of spawning a duplicate.
func TestInterruptedDeliverySkipsAlreadySpawnedPipelines(t *testing.T) {
	f := newPublicationFix(t, "retry-in")
	cm := commitTestRevision(t, f.st, "retry-in", "master", map[string]string{"f.txt": "x"})
	key := publicationKey("retry-in", "master", cm.ID)
	if err := f.d.saveCommitDelivery(commitDelivery{
		Key: key, CommitID: cm.ID, Repo: "retry-in", Branch: "master",
		Notify: true, State: deliveryDelivering, CreatedAt: now(),
	}); err != nil {
		t.Fatalf("journal interrupted delivery: %v", err)
	}
	if err := f.d.saveJob(&jobRec{
		ID: "pre-crash-job", Pipeline: "pub-down", State: stateFailure,
		InputCommits: []string{cm.ID}, Delivery: key, Started: now(), Finished: now(),
	}); err != nil {
		t.Fatalf("save pre-crash job: %v", err)
	}

	f.d.reconcileCommitDeliveries()
	if jobs := f.d.mustListJobs(); len(jobs) != 1 {
		t.Fatalf("retried delivery spawned %d jobs, want the one pre-crash job: %v", len(jobs), jobs)
	}
	rec, ok := f.d.loadCommitDelivery(key)
	if !ok || rec.State != deliveryDelivered {
		t.Fatalf("retried delivery = %+v (found %t), want delivered", rec, ok)
	}
}
