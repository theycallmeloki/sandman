package main

// Recovery journal pins.
//
// The crash harness in crash_recovery_harness_test.go covers the publication
// and transaction apply boundaries. This file pins the two residual windows:
//
//   - a finished commit saved before the branch ref moved is surfaced (and
//     never collected);
//   - a transaction applied and stripped of its staged directory before the
//     head-job coordinator ran is resumed from the operation journal, with
//     exactly one job per applied pipeline, and a crash after coordination
//     does not duplicate the scheduled jobs.
//
// The operation journal's resume paths are driven explicitly (the same
// hooks daemon startup calls), so the tests run without a full daemon.

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"sandman/client"
	"sandman/internal/store"
)

func recoveryJournalWait(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func noRecoveryJournal(d *daemon, kind, id string) bool {
	rec, err := d.loadOperationJournal(kind, id)
	return err == nil && rec == nil
}

func restartPublicationDaemon(t *testing.T, stateDir string) *daemon {
	t.Helper()
	return &daemon{
		state:   stateDir,
		name:    "journal-restarted",
		store:   store.New(filepath.Join(stateDir, "store")),
		runner:  &processRunner{},
		running: map[string]*runningJob{},
	}
}

// TestRecoveryJournalOrphanFinishedCommitSurfaced pins the store-finalization residual
// window: a finished record was saved but the head never moved. Recovery
// must report it in state/recovery/orphans.json while leaving the revision
// and its objects intact; the unfulfillable delivery intent is dropped and
// no downstream job fires.
func TestRecoveryJournalOrphanFinishedCommitSurfaced(t *testing.T) {
	d, st, dir := newPublicationTestDaemon(t)
	newPublicationTestRepo(t, st, "orphan-src")
	st.SetFinishFault(func(step string) error {
		if step == store.FaultAfterSaveCommit {
			return errCrashInjected
		}
		return nil
	})
	cm, err := d.publishCommit(&commitPublication{
		Repo:       "orphan-src",
		Branch:     "master",
		Provenance: []string{"orphan-source"},
		Notify:     true,
		Write:      publicationWrite(t, st, "f.txt", "payload"),
	})
	if err == nil {
		t.Fatal("publication succeeded across the save-before-head crash boundary")
	}
	st.SetFinishFault(nil)
	if cm.ID == "" {
		t.Fatal("crash did not surface the commit id")
	}
	if head := st.HeadCommit("orphan-src", "master"); head != "" {
		t.Fatalf("head after save-before-head crash = %q, want none", head)
	}
	stored, lerr := st.LoadCommitByID(cm.ID)
	if lerr != nil || !stored.Finished || !containsEntry(stored.Provenance, "orphan-source") {
		t.Fatalf("finished record = %+v (err %v), want finished with provenance", stored, lerr)
	}
	key := publicationKey("orphan-src", "master", cm.ID)
	if rec, ok := d.loadCommitDelivery(key); !ok || rec.State != deliveryPending {
		t.Fatalf("delivery after crash = %+v (found %t), want pending", rec, ok)
	}
	if rec, jerr := d.loadOperationJournal(opKindPublication, cm.ID); jerr != nil || rec == nil {
		t.Fatalf("operation journal after crash = %+v (err %v), want open record", rec, jerr)
	}

	d2 := restartPublicationDaemon(t, dir)
	d2.reconcileCommitDeliveries()
	d2.reconcileOperationJournal()

	if head := d2.store.HeadCommit("orphan-src", "master"); head != "" {
		t.Fatalf("recovered head = %q, want none", head)
	}
	after, aerr := d2.store.LoadCommitByID(cm.ID)
	if aerr != nil || !after.Finished || !containsEntry(after.Provenance, "orphan-source") {
		t.Fatalf("recovery deleted or altered the stranded revision: %+v (err %v)", after, aerr)
	}
	if _, ok := d2.loadCommitDelivery(key); ok {
		t.Fatal("recovery kept an intent that can never be honored")
	}
	if !noRecoveryJournal(d2, opKindPublication, cm.ID) {
		t.Fatal("recovery left the publication operation journal behind")
	}
	if jobs := d2.mustListJobs(); len(jobs) != 0 {
		t.Fatalf("orphan revision fired %d downstream job(s), want 0", len(jobs))
	}

	orphans := d2.store.OrphanFinishedCommits()
	if len(orphans) != 1 || orphans[0].ID != cm.ID || orphans[0].Repo != "orphan-src" {
		t.Fatalf("orphan scan = %+v, want the stranded commit %s", orphans, cm.ID)
	}
	rep, rerr := d2.loadOrphanReport()
	if rerr != nil || len(rep.Orphans) != 1 {
		t.Fatalf("orphan report = %+v (err %v), want one entry", rep, rerr)
	}
	if rep.Orphans[0].CommitID != cm.ID || rep.Orphans[0].BranchHead != "" {
		t.Fatalf("orphan report entry = %+v, want commit %s with no branch head", rep.Orphans[0], cm.ID)
	}

	// A second scan must not duplicate the observation.
	d2.reconcileOrphanCommits()
	rep2, rerr := d2.loadOrphanReport()
	if rerr != nil || len(rep2.Orphans) != 1 {
		t.Fatalf("repeated orphan scan = %+v (err %v), want one entry", rep2, rerr)
	}
}

func crashPublicationAfterHead(t *testing.T, repo string) (publicationFix, client.Commit) {
	t.Helper()
	f := newPublicationFix(t, repo)
	withPublicationFault(t, f.d, func(step string, cm client.Commit) error {
		if step == publicationAfterHead {
			return errCrashInjected
		}
		return nil
	})
	cm, err := f.d.publishCommit(&commitPublication{
		Repo:       repo,
		Branch:     "master",
		Provenance: []string{"journal-source"},
		Notify:     true,
		Write:      publicationWrite(t, f.st, "f.txt", "payload"),
	})
	if err == nil {
		t.Fatal("publication succeeded across the after-head crash boundary")
	}
	f.d.runtime().publicationFault = nil
	if cm.ID == "" {
		t.Fatal("crash did not surface the commit id")
	}
	if head := f.st.HeadCommit(repo, "master"); head != cm.ID {
		t.Fatalf("head after crash = %q, want %q", head, cm.ID)
	}
	if _, ok := f.d.loadCommitDelivery(publicationKey(repo, "master", cm.ID)); !ok {
		t.Fatal("crash left no delivery intent")
	}
	if rec, jerr := f.d.loadOperationJournal(opKindPublication, cm.ID); jerr != nil || rec == nil {
		t.Fatalf("operation journal after crash = %+v (err %v), want open record", rec, jerr)
	}
	return f, cm
}

// TestRecoveryJournalPublicationResume pins resume from the publication operation
// journal. The delivery record is the durable authority; when it is present
// it is consumed, and when it is missing it is rebuilt from the verified
// commit/head state named by the journal. Both paths deliver exactly once
// and clear the journal.
func TestRecoveryJournalPublicationResume(t *testing.T) {
	t.Run("delivery-present", func(t *testing.T) {
		f, cm := crashPublicationAfterHead(t, "jr-present")
		d2 := restartPublicationDaemon(t, f.d.state)
		d2.reconcileOperationJournal()
		d2.reconcileCommitDeliveries()

		job := waitPublicationJob(t, d2, "pub-down")
		if !containsEntry(job.InputCommits, cm.ID) {
			t.Fatalf("resumed job inputs = %v, want %s", job.InputCommits, cm.ID)
		}
		if !noRecoveryJournal(d2, opKindPublication, cm.ID) {
			t.Fatal("resumed delivery left the operation journal behind")
		}
		if rec, ok := d2.loadCommitDelivery(publicationKey("jr-present", "master", cm.ID)); !ok || rec.State != deliveryDelivered {
			t.Fatalf("delivery after resume = %+v (found %t), want delivered", rec, ok)
		}
		d2.reconcileCommitDeliveries()
		d2.reconcileOperationJournal()
		if jobs := d2.mustListJobs(); len(jobs) != 1 {
			t.Fatalf("second resume spawned %d jobs, want 1: %v", len(jobs), jobs)
		}
	})

	t.Run("delivery-rebuilt", func(t *testing.T) {
		f, cm := crashPublicationAfterHead(t, "jr-rebuilt")
		key := publicationKey("jr-rebuilt", "master", cm.ID)
		if err := os.Remove(f.d.deliveryPath(key)); err != nil {
			t.Fatalf("remove delivery record: %v", err)
		}
		d2 := restartPublicationDaemon(t, f.d.state)
		d2.reconcileOperationJournal() // must rebuild the intent from durable commit state

		job := waitPublicationJob(t, d2, "pub-down")
		if !containsEntry(job.InputCommits, cm.ID) {
			t.Fatalf("rebuilt job inputs = %v, want %s", job.InputCommits, cm.ID)
		}
		if rec, ok := d2.loadCommitDelivery(key); !ok || rec.State != deliveryDelivered {
			t.Fatalf("rebuilt delivery = %+v (found %t), want delivered", rec, ok)
		}
		if !noRecoveryJournal(d2, opKindPublication, cm.ID) {
			t.Fatal("rebuilt delivery left the operation journal behind")
		}
		d2.reconcileCommitDeliveries()
		d2.reconcileOperationJournal()
		if jobs := d2.mustListJobs(); len(jobs) != 1 {
			t.Fatalf("rebuilt delivery spawned %d jobs, want 1: %v", len(jobs), jobs)
		}
	})
}

// TestRecoveryJournalCrashBeforeIntent pins the new journal boundary:
// a crash after the operation record but before the delivery intent/finish
// leaves no observable revision or event, and startup clears the hint.
func TestRecoveryJournalCrashBeforeIntent(t *testing.T) {
	d, st, dir := newPublicationTestDaemon(t)
	newPublicationTestRepo(t, st, "jr-noop")
	var seen string
	d.runtime().publicationFault = func(step string, cm client.Commit) error {
		if step == publicationAfterJournal {
			seen = cm.ID
			return errCrashInjected
		}
		return nil
	}
	_, err := d.publishCommit(&commitPublication{
		Repo:       "jr-noop",
		Branch:     "master",
		Provenance: []string{"journal-source"},
		Notify:     true,
		Write:      publicationWrite(t, st, "f.txt", "payload"),
	})
	d.runtime().publicationFault = nil
	if err == nil {
		t.Fatal("publication succeeded across the post-journal crash boundary")
	}
	if seen == "" {
		t.Fatal("crash did not observe the open commit id")
	}
	if head := st.HeadCommit("jr-noop", "master"); head != "" {
		t.Fatalf("head after post-journal crash = %q, want none", head)
	}
	if rec, jerr := d.loadOperationJournal(opKindPublication, seen); jerr != nil || rec == nil {
		t.Fatalf("operation journal after crash = %+v (err %v), want open record", rec, jerr)
	}
	if _, ok := d.loadCommitDelivery(publicationKey("jr-noop", "master", seen)); ok {
		t.Fatal("post-journal crash left a delivery intent")
	}
	stored, lerr := st.LoadCommitByID(seen)
	if lerr != nil || stored.Finished {
		t.Fatalf("open commit after crash = %+v (err %v), want unfinished", stored, lerr)
	}

	d2 := restartPublicationDaemon(t, dir)
	d2.reconcileOperationJournal()
	d2.reconcileCommitDeliveries()
	if !noRecoveryJournal(d2, opKindPublication, seen) {
		t.Fatal("startup left the pre-intent operation journal behind")
	}
	if _, ok := d2.loadCommitDelivery(publicationKey("jr-noop", "master", seen)); ok {
		t.Fatal("startup resurrected a delivery for an unfinished commit")
	}
	if jobs := d2.mustListJobs(); len(jobs) != 0 {
		t.Fatalf("pre-intent crash produced %d job(s), want 0", len(jobs))
	}
	if head := d2.store.HeadCommit("jr-noop", "master"); head != "" {
		t.Fatalf("recovered head = %q, want none", head)
	}
}

// ---- transaction post-apply coordinator ----

func recoveryJournalTxSpec(name string) client.Pipeline {
	return client.Pipeline{
		Name:      name,
		Transform: txParityTransform(),
		Input:     &client.Input{Name: "in", Repo: "in", Glob: "/*"},
		Requires:  &client.ContextRequires{Pack: "absent-pack@master", Subject: "subject"},
	}
}

func recoveryJournalTxCronSpec() client.Pipeline {
	return client.Pipeline{
		Name:      "tx-cron",
		Transform: txParityTransform(),
		Input:     &client.Input{Name: "tick", Cron: "@every 1h"},
		Requires:  &client.ContextRequires{Pack: "absent-pack@master", Subject: "subject"},
	}
}

// recoveryJournalTxSetup builds an applied-shape transaction with two repo pipelines and
// returns the input head.
func recoveryJournalTxSetup(t *testing.T) (*daemon, string, string) {
	t.Helper()
	d := newTxParityDaemon(t)
	txParityRepo(t, d, "in")
	head := commitTestRevision(t, d.store, "in", "master", map[string]string{"f.txt": "payload"})
	tx, err := d.startTransaction()
	if err != nil {
		t.Fatalf("start transaction: %v", err)
	}
	for _, spec := range []client.Pipeline{recoveryJournalTxSpec("tx-a"), recoveryJournalTxSpec("tx-b")} {
		if err := d.stageTxOp(tx, spec); err != nil {
			t.Fatalf("stage %s: %v", spec.Name, err)
		}
	}
	return d, head.ID, tx
}

func restartTransactionDaemon(t *testing.T, old *daemon, restartTickers bool) *daemon {
	t.Helper()
	d := &daemon{
		state:   old.state,
		name:    "journal-tx-restarted",
		store:   store.New(old.state),
		runner:  &processRunner{},
		running: map[string]*runningJob{},
	}
	d.markStaleJobsFailed()
	d.reconcileTransactions()
	if restartTickers {
		d.restartCronTickers()
	}
	return d
}

func assertOneHeadJob(t *testing.T, d *daemon, pipeline, input string) {
	t.Helper()
	job := waitPublicationJob(t, d, pipeline)
	if job.Version != 1 {
		t.Fatalf("%s job version = %d, want 1", pipeline, job.Version)
	}
	if !containsEntry(job.InputCommits, input) {
		t.Fatalf("%s job inputs = %v, want %s", pipeline, job.InputCommits, input)
	}
}

// TestRecoveryJournalTransactionPostApplyResumes pins both halves of the
// post-apply window: startup (and an explicit finish retry) resumes the
// coordinator after the transaction directory was removed, re-arms the
// applied cron schedules, and a crash after coordination does not duplicate
// the scheduled head jobs.
func TestRecoveryJournalTransactionPostApplyResumes(t *testing.T) {
	t.Run("startup-resume", func(t *testing.T) {
		d, head, tx := recoveryJournalTxSetup(t)
		// Add a cron pipeline in the same transaction: its ticker dies with
		// the process and must be re-armed by the resume hook.
		if err := d.stageTxOp(tx, recoveryJournalTxCronSpec()); err != nil {
			t.Fatalf("stage cron pipeline: %v", err)
		}
		defer d.stopCronTickers("tx-cron")

		d.runtime().transactionFault = func(step string) error {
			if step == txFaultAfterArtifacts {
				return errCrashInjected
			}
			return nil
		}
		if err := d.finishTransaction(tx); err == nil {
			t.Fatal("transaction finish crossed the after-artifacts crash boundary")
		}
		d.runtime().transactionFault = nil
		d.stopCronTickers("tx-cron") // process death discards in-memory tickers

		if _, err := os.Stat(d.txDir(tx)); err == nil {
			t.Fatal("crashed finish left the transaction directory")
		}
		rec, err := d.loadOperationJournal(opKindTransaction, tx)
		if err != nil || rec == nil || rec.State != opStateApplied {
			t.Fatalf("applied operation record = %+v (err %v), want applied", rec, err)
		}
		if jobs := d.mustListJobs(); len(jobs) != 0 {
			t.Fatalf("pre-coordinator crash spawned %d job(s), want 0", len(jobs))
		}

		// Do not call restartCronTickers: the resume path itself must re-arm
		// the transaction's schedules.
		d2 := restartTransactionDaemon(t, d, false)
		d2.reconcileOperationJournal()

		assertOneHeadJob(t, d2, "tx-a", head)
		assertOneHeadJob(t, d2, "tx-b", head)
		d2.cronMu.Lock()
		_, ticker := d2.cronTickers[cronRepo("tx-cron", "tick")]
		d2.cronMu.Unlock()
		if !ticker {
			t.Fatal("resume did not re-arm the applied cron schedule")
		}
		d2.stopCronTickers("tx-cron")
		recoveryJournalWait(t, "coordinator completion", func() bool {
			return noRecoveryJournal(d2, opKindTransaction, tx)
		})
		if jobs := d2.mustListJobs(); len(jobs) != 2 {
			t.Fatalf("resumed coordinator produced %d jobs, want 2: %v", len(jobs), jobs)
		}

		// A repeated recovery pass sees no record and spawns nothing.
		d2.reconcileOperationJournal()
		if jobs := d2.mustListJobs(); len(jobs) != 2 {
			t.Fatalf("repeated recovery produced %d jobs, want 2: %v", len(jobs), jobs)
		}
	})

	t.Run("finish-retry-resumes", func(t *testing.T) {
		d, head, tx := recoveryJournalTxSetup(t)
		d.runtime().transactionFault = func(step string) error {
			if step == txFaultAfterArtifacts {
				return errCrashInjected
			}
			return nil
		}
		if err := d.finishTransaction(tx); err == nil {
			t.Fatal("transaction finish crossed the after-artifacts crash boundary")
		}
		d.runtime().transactionFault = nil
		if _, err := os.Stat(d.txDir(tx)); err == nil {
			t.Fatal("crashed finish left the transaction directory")
		}

		d2 := restartTransactionDaemon(t, d, false)
		if err := d2.finishTransaction(tx); err != nil {
			t.Fatalf("retried finish did not resume the applied coordinator: %v", err)
		}
		assertOneHeadJob(t, d2, "tx-a", head)
		assertOneHeadJob(t, d2, "tx-b", head)
		recoveryJournalWait(t, "coordinator completion", func() bool {
			return noRecoveryJournal(d2, opKindTransaction, tx)
		})
		d2.reconcileOperationJournal()
		if jobs := d2.mustListJobs(); len(jobs) != 2 {
			t.Fatalf("retried finish produced %d jobs, want 2: %v", len(jobs), jobs)
		}
	})

	t.Run("coordinator-completion-crash", func(t *testing.T) {
		d, head, tx := recoveryJournalTxSetup(t)
		hit := make(chan struct{}, 1)
		d.runtime().transactionFault = func(step string) error {
			if step == txFaultAfterCoordinate {
				select {
				case hit <- struct{}{}:
				default:
				}
				return errCrashInjected
			}
			return nil
		}
		if err := d.finishTransaction(tx); err != nil {
			t.Fatalf("finish before the coordinator crash boundary: %v", err)
		}
		select {
		case <-hit:
		case <-time.After(10 * time.Second):
			t.Fatal("coordinator never reached the completion crash boundary")
		}
		d.runtime().transactionFault = nil
		assertOneHeadJob(t, d, "tx-a", head)
		assertOneHeadJob(t, d, "tx-b", head)
		if rec, err := d.loadOperationJournal(opKindTransaction, tx); err != nil || rec == nil {
			t.Fatalf("journal after coordinator crash = %+v (err %v), want applied record", rec, err)
		}

		d2 := restartTransactionDaemon(t, d, false)
		d2.reconcileOperationJournal()
		recoveryJournalWait(t, "coordinator completion", func() bool {
			return noRecoveryJournal(d2, opKindTransaction, tx)
		})
		if jobs := d2.mustListJobs(); len(jobs) != 2 {
			t.Fatalf("resume after coordination duplicated jobs: %d, want 2: %v", len(jobs), jobs)
		}
	})
}
