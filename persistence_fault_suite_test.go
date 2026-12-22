package main

// Persistence-filesystem fault regressions (sandman-q9y.1.16/q9y.1.17):
//
//   - unavailable jobs directory leaves the delivery unresolved and
//     restart/reconciliation creates each downstream job exactly once;
//   - transaction staging write and rename failures leave no partial op or
//     temp file and a restarted transaction still applies exactly once;
//   - trigger ledger write and failed-rename faults neither lose nor
//     double-count threshold units across restart/reconciliation;
//   - metadata read failures fail closed (no silent reset/rollback) and
//     recover once the metadata is readable again;
//   - interrupted/short/ENOSPC backup streams leave daemon state intact,
//     retry to a verifiable archive, and restore/reconcile idempotently.

import (
	"bytes"
	"errors"
	"io"
	"io/fs"
	"net/http/httptest"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"sandman/client"
	"sandman/internal/store"
)

var errPersistenceFaultCrash = errors.New("injected persistence fault crash")

func newRestartedTxFaultDaemon(t *testing.T, dir string) *daemon {
	t.Helper()
	d := &daemon{
		state:   dir,
		name:    "pf-tx-restart",
		store:   store.New(dir),
		runner:  &processRunner{},
		running: map[string]*runningJob{},
	}
	t.Cleanup(func() {
		waitTerminalDeliveries(t, d)
		waitTxJournalIdle(t, d)
	})
	return d
}

func newRestartedTriggerFaultDaemon(t *testing.T, dir string) (*daemon, *store.Store) {
	t.Helper()
	st := store.New(dir)
	d := &daemon{state: dir, name: "pf-trig-restart", store: st}
	t.Cleanup(func() { d.setTriggerFault(nil) })
	return d, st
}

func TestPersistenceFaultUnavailableJobsDirRecoversAfterRestart(t *testing.T) {
	f := newPublicationFix(t, "pf-jobs-in")
	h := newFSFaultHarness(t)
	jobsDir := filepath.Join(f.d.state, "jobs")
	restore := h.UnavailableDir(jobsDir)

	cm, err := f.d.publishCommit(&commitPublication{
		Repo:       "pf-jobs-in",
		Branch:     "master",
		Provenance: []string{"persist-fault"},
		Notify:     true,
		Write:      publicationWrite(t, f.st, "f.txt", "payload"),
	})
	if err != nil {
		t.Logf("publishCommit reported the unresolved downstream delivery: %v", err)
	}
	if cm.ID == "" {
		t.Fatal("publication did not produce a revision")
	}
	if got := f.st.HeadCommit("pf-jobs-in", "master"); got != cm.ID {
		t.Fatalf("head after publication = %q, want %q", got, cm.ID)
	}
	stored, lerr := f.st.LoadCommitByID(cm.ID)
	if lerr != nil || !stored.Finished || !containsEntry(stored.Provenance, "persist-fault") {
		t.Fatalf("revision = %+v (err %v), want finished with provenance", stored, lerr)
	}

	key := publicationKey("pf-jobs-in", "master", cm.ID)
	rec, ok := f.d.loadCommitDelivery(key)
	if !ok {
		t.Fatal("delivery record was not journaled")
	}
	if rec.State == deliveryDelivered {
		t.Fatalf("delivery marked delivered without a durable downstream job: %+v", rec)
	}
	if rec.State != deliveryPending && rec.State != deliveryDelivering {
		t.Fatalf("delivery state = %q, want unresolved pending/delivering", rec.State)
	}
	if op, oerr := f.d.loadOperationJournal(opKindPublication, cm.ID); oerr != nil || op == nil {
		t.Fatalf("publication operation = %+v (err %v), want still open", op, oerr)
	}
	if jobs := f.d.mustListJobs(); len(jobs) != 0 {
		t.Fatalf("jobs while jobs dir unavailable = %v, want none", jobs)
	}

	if err := restore.Release(); err != nil {
		t.Fatalf("restore jobs directory: %v", err)
	}

	// Restart over the same state: startup reconciliation retries the
	// unresolved delivery and creates the downstream job exactly once.
	state := f.d.state
	st2 := store.New(filepath.Join(state, "store"))
	d2 := &daemon{
		state:   state,
		name:    "pf-jobs-restart",
		store:   st2,
		running: map[string]*runningJob{},
	}
	t.Cleanup(func() { waitTerminalDeliveries(t, d2) })
	d2.reconcileTransactions()
	d2.reconcileCommitDeliveries()

	job := waitPublicationJob(t, d2, "pub-down")
	if job.State != stateFailure {
		t.Fatalf("recovered job state = %s, want refused-dispatch failure", job.State)
	}
	if !containsEntry(job.InputCommits, cm.ID) {
		t.Fatalf("recovered job inputs = %v, want revision %s", job.InputCommits, cm.ID)
	}
	rec, ok = d2.loadCommitDelivery(key)
	if !ok || rec.State != deliveryDelivered {
		t.Fatalf("recovered delivery = %+v (found %t), want delivered", rec, ok)
	}
	if op, oerr := d2.loadOperationJournal(opKindPublication, cm.ID); oerr != nil || op != nil {
		t.Fatalf("recovered publication operation = %+v (err %v), want completed", op, oerr)
	}
	if jobs := d2.mustListJobs(); len(jobs) != 1 {
		t.Fatalf("recovery created %d jobs, want exactly 1: %v", len(jobs), jobs)
	}
	d2.reconcileCommitDeliveries()
	if jobs := d2.mustListJobs(); len(jobs) != 1 {
		t.Fatalf("repeated reconciliation created %d jobs, want still 1: %v", len(jobs), jobs)
	}
}

func TestPersistenceFaultTransactionStagingWriteAndRename(t *testing.T) {
	txSpec := func(name string) client.Pipeline {
		return client.Pipeline{
			Name:      name,
			Transform: txParityTransform(),
			Input:     &client.Input{Repo: "in", Glob: "/*"},
		}
	}

	t.Run("write-eacces", func(t *testing.T) {
		requirePermissionFaults(t)
		d := newTxParityDaemon(t)
		txParityRepo(t, d, "in")
		h := newFSFaultHarness(t)
		tx, err := d.startTransaction()
		if err != nil {
			t.Fatalf("start transaction: %v", err)
		}
		spec := txSpec("pf-tx-write")
		restore := h.DenyWrite(d.txDir(tx))
		if err := d.stageTxOp(tx, spec); err == nil {
			t.Fatal("staging succeeded in a read-only transaction directory")
		} else if !errors.Is(err, fs.ErrPermission) {
			t.Fatalf("staging error = %v, want permission denied", err)
		}
		entries, rerr := os.ReadDir(d.txDir(tx))
		if rerr != nil {
			t.Fatalf("read transaction dir after failed stage: %v", rerr)
		}
		if len(entries) != 0 {
			t.Fatalf("failed staging left %d transaction entries, want none: %v", len(entries), entries)
		}

		// Restart while the transaction directory is still read-only: the
		// staged transaction is intact with no partial operation.
		d2 := newRestartedTxFaultDaemon(t, d.state)
		d2.reconcileTransactions()
		if err := d2.txExists(tx); err != nil {
			t.Fatalf("restart lost the open transaction: %v", err)
		}
		ops, err := d2.loadTxOps(tx)
		if err != nil || len(ops) != 0 {
			t.Fatalf("staged ops after failed write = %d (err %v), want 0", len(ops), err)
		}
		beforeSpec := txParitySpecCount(d2)

		if err := restore.Release(); err != nil {
			t.Fatalf("restore transaction directory permissions: %v", err)
		}
		if err := d2.stageTxOp(tx, spec); err != nil {
			t.Fatalf("retry staging after restore: %v", err)
		}
		ops, err = d2.loadTxOps(tx)
		if err != nil || len(ops) != 1 || ops[0].Spec.Name != spec.Name {
			t.Fatalf("retried staged ops = %+v (err %v), want one %q", ops, err, spec.Name)
		}
		if err := d2.finishTransaction(tx); err != nil {
			t.Fatalf("finish retried transaction: %v", err)
		}
		rec, err := d2.loadPipeline(spec.Name)
		if err != nil || rec.Version != 1 {
			t.Fatalf("applied pipeline = %+v (err %v), want version 1", rec, err)
		}
		if got := txParitySpecCount(d2); got != beforeSpec+1 {
			t.Fatalf("spec commits after finish = %d, want %d (exactly one apply)", got, beforeSpec+1)
		}
		if err := d2.txExists(tx); err == nil {
			t.Fatal("finished transaction directory still exists")
		}
	})

	t.Run("rename-blocked", func(t *testing.T) {
		d := newTxParityDaemon(t)
		txParityRepo(t, d, "in")
		h := newFSFaultHarness(t)
		tx, err := d.startTransaction()
		if err != nil {
			t.Fatalf("start transaction: %v", err)
		}
		spec := txSpec("pf-tx-rename")
		dest := filepath.Join(d.txDir(tx), "000000.json")
		restore := h.BlockRename(dest)

		// The staging writer is the atomic tmp+rename helper; the sequence
		// allocator always advances past occupied op names, so the blocked
		// destination is exercised at the helper's explicit sequence.
		if err := d.writeTxOpAtomic(tx, 0, []byte(`{"kind":"create"}`)); err == nil {
			t.Fatal("atomic staging rename succeeded onto a directory target")
		}
		entries, rerr := os.ReadDir(d.txDir(tx))
		if rerr != nil {
			t.Fatalf("read transaction dir after failed rename: %v", rerr)
		}
		if len(entries) != 1 || entries[0].Name() != "000000.json" {
			t.Fatalf("failed staging rename left entries %v, want only the blocked target", entries)
		}
		for _, e := range entries {
			if filepath.Ext(e.Name()) == ".tmp" {
				t.Fatalf("failed staging rename left temp file %q", e.Name())
			}
		}

		if err := restore.Release(); err != nil {
			t.Fatalf("release rename blocker: %v", err)
		}
		if err := d.stageTxOp(tx, spec); err != nil {
			t.Fatalf("stage after rename blocker release: %v", err)
		}
		ops, err := d.loadTxOps(tx)
		if err != nil || len(ops) != 1 || ops[0].Spec.Name != spec.Name {
			t.Fatalf("staged ops = %+v (err %v), want one %q", ops, err, spec.Name)
		}

		d2 := newRestartedTxFaultDaemon(t, d.state)
		d2.reconcileTransactions()
		ops, err = d2.loadTxOps(tx)
		if err != nil || len(ops) != 1 || ops[0].Spec.Name != spec.Name {
			t.Fatalf("staged ops after restart = %+v (err %v), want one %q", ops, err, spec.Name)
		}
		beforeSpec := txParitySpecCount(d2)
		if err := d2.finishTransaction(tx); err != nil {
			t.Fatalf("finish transaction after restart: %v", err)
		}
		rec, err := d2.loadPipeline(spec.Name)
		if err != nil || rec.Version != 1 {
			t.Fatalf("applied pipeline = %+v (err %v), want version 1", rec, err)
		}
		if got := txParitySpecCount(d2); got != beforeSpec+1 {
			t.Fatalf("spec commits = %d, want %d (exactly one apply)", got, beforeSpec+1)
		}
	})
}

func TestPersistenceFaultTriggerLedgerWriteAndRename(t *testing.T) {
	t.Run("ledger-write-eacces", func(t *testing.T) {
		requirePermissionFaults(t)
		d, st, dir := newTriggerTestDaemon(t)
		h := newFSFaultHarness(t)
		in := client.Input{Repo: "acc", Branch: "master", Trigger: &client.Trigger{SizeBytes: 10}}
		key := triggerBranch("pipe", 0)

		first := commitTriggerTestRevision(t, st, "src", "master", func(id string) {
			writeTriggerTestFile(t, st, id, "data.txt", "12345") // 5 bytes
		})
		if err := d.fireTrigger("pipe", 0, in, first); err != nil {
			t.Fatalf("first firing: %v", err)
		}
		if got := d.loadTriggerAccum("pipe", 0); got != 5 {
			t.Fatalf("accum after first commit = %d, want 5", got)
		}
		ledgerPath := d.triggerLedgerPath("pipe", 0)
		ledgerBefore, err := os.ReadFile(ledgerPath)
		if err != nil {
			t.Fatalf("read ledger before fault: %v", err)
		}

		second := commitTriggerTestRevision(t, st, "src", "master", func(id string) {
			writeTriggerTestFile(t, st, id, "data.txt", "12345678901234567890") // 20 bytes total, delta 15
		})
		restore := h.DenyWrite(filepath.Join(dir, "triggers"))
		err = d.fireTrigger("pipe", 0, in, second)
		if err == nil {
			t.Fatal("firing succeeded while trigger ledger directory was read-only")
		}
		if !errors.Is(err, fs.ErrPermission) {
			t.Fatalf("firing error = %v, want permission denied", err)
		}
		if got, rerr := os.ReadFile(ledgerPath); rerr != nil || !bytes.Equal(got, ledgerBefore) {
			t.Fatalf("ledger changed across failed write (err %v)", rerr)
		}
		if pending := d.allTriggerDeliveries(); len(pending) != 0 {
			t.Fatalf("failed ledger write left pending deliveries: %+v", pending)
		}
		if chain := st.ChainFromHead("acc", key, ""); len(chain) != 0 {
			t.Fatalf("failed ledger write published %d trigger commit(s)", len(chain))
		}
		if got := d.loadTriggerAccum("pipe", 0); got != 5 {
			t.Fatalf("accum across failed ledger write = %d, want 5", got)
		}

		if err := restore.Release(); err != nil {
			t.Fatalf("restore trigger directory permissions: %v", err)
		}
		d2, st2 := newRestartedTriggerFaultDaemon(t, dir)
		d2.reconcileTriggerDeliveries()
		if got := d2.loadTriggerAccum("pipe", 0); got != 5 {
			t.Fatalf("accum after restart = %d, want 5", got)
		}
		if err := d2.fireTrigger("pipe", 0, in, second); err != nil {
			t.Fatalf("replay second commit after restore: %v", err)
		}
		// 5 + 15 = 20 bytes against a 10-byte threshold: two units, no double count.
		if got := len(st2.ChainFromHead("acc", key, "")); got != 2 {
			t.Fatalf("trigger commits after replay = %d, want 2", got)
		}
		if got := len(d2.allTriggerDeliveries()); got != 0 {
			t.Fatalf("pending deliveries after replay = %d, want 0", got)
		}
		if lg := d2.loadTriggerLedger("pipe", 0); lg.Accum != 0 || len(lg.Debits) != 0 {
			t.Fatalf("ledger after replay = %+v, want zero accum and no debits", lg)
		}
		for _, src := range []client.Commit{first, second} {
			if err := d2.fireTrigger("pipe", 0, in, src); err != nil {
				t.Fatalf("replay %s: %v", src.ID, err)
			}
		}
		if got := len(st2.ChainFromHead("acc", key, "")); got != 2 {
			t.Fatalf("source replay created %d trigger commits, want 2", got)
		}
		d3, st3 := newRestartedTriggerFaultDaemon(t, dir)
		d3.reconcileTriggerDeliveries()
		if got := len(st3.ChainFromHead("acc", key, "")); got != 2 {
			t.Fatalf("trigger commits after second restart = %d, want 2", got)
		}
	})

	t.Run("ledger-rename-blocked", func(t *testing.T) {
		d, st, dir := newTriggerTestDaemon(t)
		h := newFSFaultHarness(t)
		in := client.Input{Repo: "acc", Branch: "master", Trigger: &client.Trigger{SizeBytes: 10}}
		key := triggerBranch("pipe", 0)

		first := commitTriggerTestRevision(t, st, "src", "master", func(id string) {
			writeTriggerTestFile(t, st, id, "data.txt", "12345")
		})
		if err := d.fireTrigger("pipe", 0, in, first); err != nil {
			t.Fatalf("first firing: %v", err)
		}
		second := commitTriggerTestRevision(t, st, "src", "master", func(id string) {
			writeTriggerTestFile(t, st, id, "data.txt", "12345678901234567890") // delta 15
		})
		ledgerPath := d.triggerLedgerPath("pipe", 0)
		renames := 0
		var blocked *faultRestore
		d.setTriggerFault(func(step string) error {
			if step == triggerStepLedgerBeforeRename {
				renames++
				if renames == 2 {
					// Fail the second (debit) ledger rename with a real
					// EISDIR instead of an injected error.
					blocked = h.BlockRename(ledgerPath)
				}
			}
			return nil
		})
		err := d.fireTrigger("pipe", 0, in, second)
		d.setTriggerFault(nil)
		if err == nil {
			t.Fatal("firing succeeded across a blocked ledger rename")
		}
		if blocked == nil {
			t.Fatalf("rename barrier was not installed (renames observed=%d)", renames)
		}
		if pending := d.allTriggerDeliveries(); len(pending) != 2 {
			t.Fatalf("pending deliveries after blocked debit rename = %d, want 2: %+v", len(pending), pending)
		}
		if chain := st.ChainFromHead("acc", key, ""); len(chain) != 0 {
			t.Fatalf("blocked debit rename published %d trigger commit(s)", len(chain))
		}

		if err := blocked.Release(); err != nil {
			t.Fatalf("release ledger rename blocker: %v", err)
		}
		d2, st2 := newRestartedTriggerFaultDaemon(t, dir)
		d2.reconcileTriggerDeliveries()
		d2.reconcileTriggerDeliveries()
		if got := len(st2.ChainFromHead("acc", key, "")); got != 2 {
			t.Fatalf("recovered trigger commits = %d, want 2", got)
		}
		if got := len(d2.allTriggerDeliveries()); got != 0 {
			t.Fatalf("pending deliveries after recovery = %d, want 0", got)
		}
		if lg := d2.loadTriggerLedger("pipe", 0); lg.Accum != 0 || len(lg.Debits) != 0 {
			t.Fatalf("ledger after recovery = %+v, want zero accum and no debits", lg)
		}
		for _, src := range []client.Commit{first, second} {
			if err := d2.fireTrigger("pipe", 0, in, src); err != nil {
				t.Fatalf("replay %s after recovery: %v", src.ID, err)
			}
		}
		if got := len(st2.ChainFromHead("acc", key, "")); got != 2 {
			t.Fatalf("source replay after recovery created %d trigger commits, want 2", got)
		}
		d3, st3 := newRestartedTriggerFaultDaemon(t, dir)
		d3.reconcileTriggerDeliveries()
		if got := len(st3.ChainFromHead("acc", key, "")); got != 2 {
			t.Fatalf("trigger commits after second restart = %d, want 2", got)
		}
	})
}

func TestPersistenceFaultMetadataReadFailure(t *testing.T) {
	t.Run("transaction-journal", func(t *testing.T) {
		d := newTxParityDaemon(t)
		h := newFSFaultHarness(t)
		txParityRepo(t, d, "in")
		tx, err := d.startTransaction()
		if err != nil {
			t.Fatalf("start transaction: %v", err)
		}
		for _, name := range []string{"pf-meta-a", "pf-meta-b"} {
			spec := client.Pipeline{
				Name:      name,
				Transform: txParityTransform(),
				Input:     &client.Input{Repo: "in", Glob: "/*"},
			}
			if err := d.stageTxOp(tx, spec); err != nil {
				t.Fatalf("stage %s: %v", name, err)
			}
		}
		beforeSpec := txParitySpecCount(d)

		// Abrupt stop after the first op's side effects: the journal and
		// residue remain for startup rollback.
		d.runtime().transactionFault = func(step string) error {
			if step == txFaultAfterApply {
				return errPersistenceFaultCrash
			}
			return nil
		}
		if err := d.finishTransaction(tx); err == nil {
			t.Fatal("transaction finish succeeded across injected abrupt stop")
		}
		d.runtime().transactionFault = nil
		if _, err := d.loadPipeline("pf-meta-a"); err != nil {
			t.Fatalf("partial apply residue missing before metadata fault: %v", err)
		}
		journalPath := d.txJournalPath(tx)
		if _, err := os.Stat(journalPath); err != nil {
			t.Fatalf("journal missing before metadata fault: %v", err)
		}
		afterCrash := txParitySpecCount(d)

		block := h.UnreadableMetadata(journalPath)
		d2 := newRestartedTxFaultDaemon(t, d.state)
		d2.reconcileTransactions()
		if err := d2.txExists(tx); err != nil {
			t.Fatalf("unreadable journal caused transaction loss: %v", err)
		}
		if _, err := d2.loadPipeline("pf-meta-a"); err != nil {
			t.Fatalf("unreadable journal allowed partial rollback: %v", err)
		}
		if _, err := os.ReadFile(journalPath); err == nil {
			t.Fatal("journal metadata became readable without operator repair")
		}
		if got := txParitySpecCount(d2); got != afterCrash {
			t.Fatalf("spec commits with unreadable journal = %d, want %d (fail closed)", got, afterCrash)
		}

		if err := block.Release(); err != nil {
			t.Fatalf("restore transaction journal metadata: %v", err)
		}
		d3 := newRestartedTxFaultDaemon(t, d.state)
		d3.reconcileTransactions()
		for _, name := range []string{"pf-meta-a", "pf-meta-b"} {
			if _, err := d3.loadPipeline(name); err == nil {
				t.Fatalf("recovered transaction still exposes pipeline %q", name)
			}
		}
		if _, err := os.Stat(d3.txJournalPath(tx)); err == nil {
			t.Fatal("recovery left the transaction journal behind")
		}
		if err := d3.txExists(tx); err != nil {
			t.Fatalf("recovery removed the staged transaction: %v", err)
		}
		if got := txParitySpecCount(d3); got != beforeSpec {
			t.Fatalf("spec commits after rollback = %d, want %d", got, beforeSpec)
		}
		if err := d3.finishTransaction(tx); err != nil {
			t.Fatalf("retried finish after metadata repair: %v", err)
		}
		for _, name := range []string{"pf-meta-a", "pf-meta-b"} {
			rec, err := d3.loadPipeline(name)
			if err != nil || rec.Version != 1 {
				t.Fatalf("applied pipeline %s = %+v (err %v), want version 1", name, rec, err)
			}
		}
		if got := txParitySpecCount(d3); got != beforeSpec+2 {
			t.Fatalf("spec commits after retried finish = %d, want %d", got, beforeSpec+2)
		}
	})

	t.Run("trigger-ledger", func(t *testing.T) {
		d, st, dir := newTriggerTestDaemon(t)
		h := newFSFaultHarness(t)
		in := client.Input{Repo: "acc", Branch: "master", Trigger: &client.Trigger{SizeBytes: 10}}
		key := triggerBranch("pipe", 0)

		first := commitTriggerTestRevision(t, st, "src", "master", func(id string) {
			writeTriggerTestFile(t, st, id, "data.txt", "12345")
		})
		if err := d.fireTrigger("pipe", 0, in, first); err != nil {
			t.Fatalf("first firing: %v", err)
		}
		second := commitTriggerTestRevision(t, st, "src", "master", func(id string) {
			writeTriggerTestFile(t, st, id, "data.txt", "123456789012345") // delta 10
		})
		ledgerPath := d.triggerLedgerPath("pipe", 0)
		ledgerBefore, err := os.ReadFile(ledgerPath)
		if err != nil {
			t.Fatalf("read ledger before metadata fault: %v", err)
		}

		block := h.UnreadableMetadata(ledgerPath)
		if err := d.fireTrigger("pipe", 0, in, second); err == nil {
			t.Fatal("firing succeeded with unreadable trigger ledger metadata")
		}
		if _, err := os.ReadFile(ledgerPath); err == nil {
			t.Fatal("unreadable ledger was silently recreated")
		}
		if pending := d.allTriggerDeliveries(); len(pending) != 0 {
			t.Fatalf("unreadable ledger created pending deliveries: %+v", pending)
		}
		if chain := st.ChainFromHead("acc", key, ""); len(chain) != 0 {
			t.Fatalf("unreadable ledger published %d commit(s)", len(chain))
		}

		if err := block.Release(); err != nil {
			t.Fatalf("restore trigger ledger metadata: %v", err)
		}
		got, err := os.ReadFile(ledgerPath)
		if err != nil || !bytes.Equal(got, ledgerBefore) {
			t.Fatalf("ledger bytes changed across metadata fault (err %v)", err)
		}
		d2, st2 := newRestartedTriggerFaultDaemon(t, dir)
		d2.reconcileTriggerDeliveries()
		if err := d2.fireTrigger("pipe", 0, in, second); err != nil {
			t.Fatalf("replay after ledger repair: %v", err)
		}
		if got := len(st2.ChainFromHead("acc", key, "")); got != 1 {
			t.Fatalf("trigger commits after replay = %d, want 1", got)
		}
		if got := d2.loadTriggerAccum("pipe", 0); got != 5 {
			t.Fatalf("accum after replay = %d, want 5", got)
		}
		for _, src := range []client.Commit{first, second} {
			if err := d2.fireTrigger("pipe", 0, in, src); err != nil {
				t.Fatalf("source replay %s: %v", src.ID, err)
			}
		}
		if got := len(st2.ChainFromHead("acc", key, "")); got != 1 {
			t.Fatalf("source replay created %d trigger commits, want 1", got)
		}
		if got := len(d2.allTriggerDeliveries()); got != 0 {
			t.Fatalf("pending deliveries after replay = %d, want 0", got)
		}
	})
}

type backupFaultFixture struct {
	d   *daemon
	st  *store.Store
	dir string
	cm  client.Commit
	key string
}

func newBackupFaultFixture(t *testing.T) backupFaultFixture {
	t.Helper()
	state := t.TempDir()
	st := store.New(state)
	d := &daemon{
		state:   state,
		name:    "pf-backup",
		store:   st,
		running: map[string]*runningJob{},
	}
	if err := st.CreateRepo("pf-backup-in"); err != nil {
		t.Fatalf("create backup fixture repo: %v", err)
	}
	down := &pipelineRec{
		Pipeline: client.Pipeline{
			Name:      "pf-backup-down",
			Transform: &client.Transform{Image: "alpine"},
			Input:     &client.Input{Repo: "pf-backup-in", Branch: "master", Glob: "/*"},
			Requires:  &client.ContextRequires{Pack: "absent-pack@master", Subject: "subject"},
		},
		State:   stateRunning,
		Version: 1,
	}
	if err := d.savePipeline(down); err != nil {
		t.Fatalf("save backup fixture pipeline: %v", err)
	}
	d.runtime().publicationFault = func(step string, cm client.Commit) error {
		if step == publicationAfterHead {
			return errPersistenceFaultCrash
		}
		return nil
	}
	cm, err := d.publishCommit(&commitPublication{
		Repo:       "pf-backup-in",
		Branch:     "master",
		Notify:     true,
		Provenance: []string{"persist-fault"},
		Write: func(id string) error {
			return st.OverwriteFile(id, "f.txt", []byte("payload"))
		},
	})
	d.runtime().publicationFault = nil
	if err == nil {
		t.Fatal("backup fixture publication did not stop at the injected boundary")
	}
	if cm.ID == "" {
		t.Fatal("backup fixture publication produced no revision")
	}
	key := publicationKey("pf-backup-in", "master", cm.ID)
	if rec, ok := d.loadCommitDelivery(key); !ok || rec.State != deliveryPending {
		t.Fatalf("backup fixture delivery = %+v (found %t), want pending", rec, ok)
	}
	return backupFaultFixture{d: d, st: st, dir: state, cm: cm, key: key}
}

func restoreBackupFault(t *testing.T, dir string, archive []byte) *daemon {
	t.Helper()
	extractBackupForTest(t, dir, archive)
	d := &daemon{
		state:   dir,
		name:    "pf-backup-restored",
		store:   store.New(dir),
		running: map[string]*runningJob{},
	}
	t.Cleanup(func() { waitTerminalDeliveries(t, d) })
	return d
}

func TestPersistenceFaultBackupInterruptedAndShortWrites(t *testing.T) {
	cases := []struct {
		name string
		err  error
	}{
		{name: "enospc", err: syscall.ENOSPC},
		{name: "short-write", err: io.ErrShortWrite},
		{name: "interrupted-write", err: errFaultInterrupted},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fx := newBackupFaultFixture(t)
			rec := httptest.NewRecorder()
			fw := newFaultHTTPWriter(rec, 64, tc.err)
			err := fx.d.backupH(fw, httptest.NewRequest("GET", "/api/v1/backup", nil))
			if err == nil {
				t.Fatal("backup succeeded across an injected stream write fault")
			}
			if !errors.Is(err, tc.err) {
				t.Fatalf("backup error = %v, want %v", err, tc.err)
			}
			if fw.Written() == 0 {
				t.Fatal("stream fault wrote no partial backup bytes")
			}
			partial := rec.Body.Bytes()
			if verifyBackupArchive(bytes.NewReader(partial)) == nil {
				t.Fatal("truncated backup stream verified as a complete archive")
			}

			// The failed backup did not mutate durable state: the revision
			// is still head, its delivery still pending, no job spawned.
			if got := fx.st.HeadCommit("pf-backup-in", "master"); got != fx.cm.ID {
				t.Fatalf("head after failed backup = %q, want %q", got, fx.cm.ID)
			}
			if rec, ok := fx.d.loadCommitDelivery(fx.key); !ok || rec.State != deliveryPending {
				t.Fatalf("delivery after failed backup = %+v (found %t), want pending", rec, ok)
			}
			if op, oerr := fx.d.loadOperationJournal(opKindPublication, fx.cm.ID); oerr != nil || op == nil {
				t.Fatalf("publication operation after failed backup = %+v (err %v), want open", op, oerr)
			}
			if jobs := fx.d.mustListJobs(); len(jobs) != 0 {
				t.Fatalf("failed backup spawned jobs: %v", jobs)
			}

			// Online recovery after the failed backup still delivers once;
			// a retry backup succeeds and restored state replays no job.
			fx.d.reconcileCommitDeliveries()
			job := waitPublicationJob(t, fx.d, "pf-backup-down")
			if job.State != stateFailure {
				t.Fatalf("online recovered job state = %s, want refused-dispatch failure", job.State)
			}
			if !containsEntry(job.InputCommits, fx.cm.ID) {
				t.Fatalf("online recovered job inputs = %v, want %s", job.InputCommits, fx.cm.ID)
			}
			if rec, ok := fx.d.loadCommitDelivery(fx.key); !ok || rec.State != deliveryDelivered {
				t.Fatalf("delivery after online recovery = %+v (found %t), want delivered", rec, ok)
			}
			if jobs := fx.d.mustListJobs(); len(jobs) != 1 {
				t.Fatalf("online recovery created %d jobs, want 1: %v", len(jobs), jobs)
			}
			waitTerminalDeliveries(t, fx.d)

			retry := httptest.NewRecorder()
			if err := fx.d.backupH(retry, httptest.NewRequest("GET", "/api/v1/backup", nil)); err != nil {
				t.Fatalf("retry backup after stream fault: %v", err)
			}
			archive := retry.Body.Bytes()
			if err := verifyBackupArchive(bytes.NewReader(archive)); err != nil {
				t.Fatalf("retry archive verify: %v", err)
			}

			restoreDir := t.TempDir()
			d2 := restoreBackupFault(t, restoreDir, archive)
			if _, err := d2.loadPipeline("pf-backup-down"); err != nil {
				t.Fatalf("restored pipeline missing: %v", err)
			}
			d2.reconcileTransactions()
			d2.reconcileCommitDeliveries()
			if got := d2.mustListJobs(); len(got) != 1 {
				t.Fatalf("restored state has %d jobs, want 1 (no duplicate): %v", len(got), got)
			}
			if rec, ok := d2.loadCommitDelivery(fx.key); !ok || rec.State != deliveryDelivered {
				t.Fatalf("restored delivery = %+v (found %t), want delivered", rec, ok)
			}
			d2.reconcileCommitDeliveries()
			if got := d2.mustListJobs(); len(got) != 1 {
				t.Fatalf("restored reconciliation duplicated jobs: %v", got)
			}
		})
	}
}

func TestPersistenceFaultBackupMetadataReadFailure(t *testing.T) {
	requirePermissionFaults(t)
	fx := newBackupFaultFixture(t)
	h := newFSFaultHarness(t)
	metaPath := fx.d.pipelinePath("pf-backup-down")
	block := h.DenyRead(metaPath)

	rec := httptest.NewRecorder()
	err := fx.d.backupH(rec, httptest.NewRequest("GET", "/api/v1/backup", nil))
	if err == nil {
		t.Fatal("backup silently succeeded with unreadable pipeline metadata")
	}
	if !errors.Is(err, fs.ErrPermission) {
		t.Fatalf("backup metadata error = %v, want permission denied", err)
	}
	if verifyBackupArchive(bytes.NewReader(rec.Body.Bytes())) == nil {
		t.Fatal("backup with unreadable metadata verified as complete")
	}
	if recDelivery, ok := fx.d.loadCommitDelivery(fx.key); !ok || recDelivery.State != deliveryPending {
		t.Fatalf("delivery across failed metadata backup = %+v (found %t), want pending", recDelivery, ok)
	}
	if got := fx.st.HeadCommit("pf-backup-in", "master"); got != fx.cm.ID {
		t.Fatalf("head across failed metadata backup = %q, want %q", got, fx.cm.ID)
	}

	if err := block.Release(); err != nil {
		t.Fatalf("restore pipeline metadata permissions: %v", err)
	}
	if _, err := fx.d.loadPipeline("pf-backup-down"); err != nil {
		t.Fatalf("pipeline metadata after release: %v", err)
	}
	retry := httptest.NewRecorder()
	if err := fx.d.backupH(retry, httptest.NewRequest("GET", "/api/v1/backup", nil)); err != nil {
		t.Fatalf("backup after metadata repair: %v", err)
	}
	archive := retry.Body.Bytes()
	if err := verifyBackupArchive(bytes.NewReader(archive)); err != nil {
		t.Fatalf("repaired backup verify: %v", err)
	}

	restoreDir := t.TempDir()
	d2 := restoreBackupFault(t, restoreDir, archive)
	if _, err := d2.loadPipeline("pf-backup-down"); err != nil {
		t.Fatalf("restored pipeline missing: %v", err)
	}
	d2.reconcileTransactions()
	d2.reconcileCommitDeliveries()
	job := waitPublicationJob(t, d2, "pf-backup-down")
	if !containsEntry(job.InputCommits, fx.cm.ID) {
		t.Fatalf("restored job inputs = %v, want %s", job.InputCommits, fx.cm.ID)
	}
	if recDelivery, ok := d2.loadCommitDelivery(fx.key); !ok || recDelivery.State != deliveryDelivered {
		t.Fatalf("restored delivery = %+v (found %t), want delivered", recDelivery, ok)
	}
	if jobs := d2.mustListJobs(); len(jobs) != 1 {
		t.Fatalf("restored metadata backup created %d jobs, want 1: %v", len(jobs), jobs)
	}
}

// TestPersistenceFaultPartialWriteScratchIgnored leaves truncated tmp scratch
// files (a process stopped mid-write before its atomic rename) in the
// transaction staging and trigger ledger directories, then verifies restarts
// ignore the partial scratch and apply/account exactly the durable records.
func TestPersistenceFaultPartialWriteScratchIgnored(t *testing.T) {
	t.Run("transaction-staging", func(t *testing.T) {
		d := newTxParityDaemon(t)
		txParityRepo(t, d, "in")
		h := newFSFaultHarness(t)
		tx, err := d.startTransaction()
		if err != nil {
			t.Fatalf("start transaction: %v", err)
		}
		scratch := filepath.Join(d.txDir(tx), ".op-interrupted.tmp")
		partial := h.LeaveInterruptedWrite(scratch, []byte(`{"kind":"create","spec":{"name":"pf-partial-ghost"}}`))

		d2 := newRestartedTxFaultDaemon(t, d.state)
		d2.reconcileTransactions()
		ops, err := d2.loadTxOps(tx)
		if err != nil || len(ops) != 0 {
			t.Fatalf("staged ops with partial scratch = %d (err %v), want 0", len(ops), err)
		}
		spec := client.Pipeline{
			Name:      "pf-partial-real",
			Transform: txParityTransform(),
			Input:     &client.Input{Repo: "in", Glob: "/*"},
		}
		if err := d2.stageTxOp(tx, spec); err != nil {
			t.Fatalf("stage with partial scratch present: %v", err)
		}
		ops, err = d2.loadTxOps(tx)
		if err != nil || len(ops) != 1 || ops[0].Spec.Name != spec.Name {
			t.Fatalf("staged ops = %+v (err %v), want one %q", ops, err, spec.Name)
		}
		beforeSpec := txParitySpecCount(d2)
		if err := d2.finishTransaction(tx); err != nil {
			t.Fatalf("finish with partial scratch present: %v", err)
		}
		if _, err := d2.loadPipeline("pf-partial-ghost"); err == nil {
			t.Fatal("partial staging scratch was applied as a pipeline")
		}
		rec, err := d2.loadPipeline(spec.Name)
		if err != nil || rec.Version != 1 {
			t.Fatalf("applied pipeline = %+v (err %v), want version 1", rec, err)
		}
		if got := txParitySpecCount(d2); got != beforeSpec+1 {
			t.Fatalf("spec commits = %d, want %d (only the complete op applied)", got, beforeSpec+1)
		}
		if err := partial.Release(); err != nil {
			t.Fatalf("release partial scratch: %v", err)
		}
	})

	t.Run("trigger-ledger", func(t *testing.T) {
		d, st, dir := newTriggerTestDaemon(t)
		h := newFSFaultHarness(t)
		in := client.Input{Repo: "acc", Branch: "master", Trigger: &client.Trigger{SizeBytes: 10}}
		key := triggerBranch("pipe", 0)

		first := commitTriggerTestRevision(t, st, "src", "master", func(id string) {
			writeTriggerTestFile(t, st, id, "data.txt", "12345")
		})
		if err := d.fireTrigger("pipe", 0, in, first); err != nil {
			t.Fatalf("first firing: %v", err)
		}
		scratch := d.triggerLedgerPath("pipe", 0) + ".tmp"
		partial := h.LeaveInterruptedWrite(scratch, []byte(`{"version":2,"accum":999}`))

		d2, st2 := newRestartedTriggerFaultDaemon(t, dir)
		d2.reconcileTriggerDeliveries()
		if got := d2.loadTriggerAccum("pipe", 0); got != 5 {
			t.Fatalf("accum with partial ledger tmp = %d, want 5 (complete ledger wins)", got)
		}
		second := commitTriggerTestRevision(t, st2, "src", "master", func(id string) {
			writeTriggerTestFile(t, st2, id, "data.txt", "123456789012345") // delta 10
		})
		if err := d2.fireTrigger("pipe", 0, in, second); err != nil {
			t.Fatalf("firing with partial ledger tmp present: %v", err)
		}
		if got := len(st2.ChainFromHead("acc", key, "")); got != 1 {
			t.Fatalf("trigger commits = %d, want 1 (partial accum ignored)", got)
		}
		if got := d2.loadTriggerAccum("pipe", 0); got != 5 {
			t.Fatalf("accum after firing = %d, want 5", got)
		}
		if _, err := os.Stat(scratch); !os.IsNotExist(err) {
			t.Fatalf("stale partial ledger tmp survived atomic save: %v", err)
		}
		if err := d2.fireTrigger("pipe", 0, in, second); err != nil {
			t.Fatalf("source replay: %v", err)
		}
		if got := len(st2.ChainFromHead("acc", key, "")); got != 1 {
			t.Fatalf("source replay created %d trigger commits, want 1", got)
		}
		if err := partial.Release(); err != nil {
			t.Fatalf("release partial ledger tmp: %v", err)
		}
	})
}
