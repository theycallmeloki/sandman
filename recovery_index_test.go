package main

import (
	"errors"
	"os"
	"testing"
	"time"

	"sandman/client"
	"sandman/internal/store"
)

func TestPublicationIndexRebuildNoPendingLoss(t *testing.T) {
	cases := []struct {
		name    string
		corrupt func(path string) error
	}{
		{name: "missing", corrupt: func(path string) error {
			err := os.Remove(path)
			if os.IsNotExist(err) {
				return nil
			}
			return err
		}},
		{name: "corrupt-json", corrupt: func(path string) error {
			return os.WriteFile(path, []byte("{not-a-json-index"), 0o644)
		}},
		{name: "wrong-version", corrupt: func(path string) error {
			return os.WriteFile(path, []byte(`{"version":999,"keys":[]}`), 0o644)
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newPublicationFix(t, "idx-in")
			withPublicationFault(t, f.d, func(step string, cm client.Commit) error {
				if step == publicationAfterHead {
					return errors.New("injected crash after head")
				}
				return nil
			})
			cm, err := f.d.publishCommit(&commitPublication{
				Repo:       "idx-in",
				Branch:     "master",
				Provenance: []string{"index-source"},
				Notify:     true,
				Write:      publicationWrite(t, f.st, "f.txt", "payload"),
			})
			if err == nil {
				t.Fatal("publication crossed the injected after-head crash boundary")
			}
			key := publicationKey("idx-in", "master", cm.ID)
			if rec, ok := f.d.loadCommitDelivery(key); !ok || rec.State != deliveryPending {
				t.Fatalf("delivery after crash = %+v (found %t), want pending", rec, ok)
			}
			indexPath := f.d.runtime().deliveryStore.IndexPath()
			if err := tc.corrupt(indexPath); err != nil {
				t.Fatalf("corrupt index: %v", err)
			}

			d2 := restartPublicationDaemon(t, f.d.state)
			d2.reconcileCommitDeliveries()
			job := waitPublicationJob(t, d2, "pub-down")
			if !containsEntry(job.InputCommits, cm.ID) {
				t.Fatalf("recovered job inputs = %v, want %s", job.InputCommits, cm.ID)
			}
			if rec, ok := d2.loadCommitDelivery(key); !ok || rec.State != deliveryDelivered {
				t.Fatalf("recovered delivery = %+v (found %t), want delivered", rec, ok)
			}
			if unresolved := d2.unresolvedCommitDeliveries(); len(unresolved) != 0 {
				t.Fatalf("unresolved deliveries after recovery = %+v, want none", unresolved)
			}
			d2.reconcileCommitDeliveries()
			if jobs := d2.mustListJobs(); len(jobs) != 1 {
				t.Fatalf("repeated reconciliation spawned %d jobs, want 1: %v", len(jobs), jobs)
			}
		})
	}
}

func TestPublicationCompactionPreservesUnresolvedAndIdempotency(t *testing.T) {
	f := newPublicationFix(t, "compact-in")
	cm, err := f.d.publishCommit(&commitPublication{
		Repo:       "compact-in",
		Branch:     "master",
		Provenance: []string{"compact-source"},
		Notify:     true,
		Write:      publicationWrite(t, f.st, "f.txt", "payload"),
	})
	if err != nil {
		t.Fatalf("publish first revision: %v", err)
	}
	waitPublicationJob(t, f.d, "pub-down")
	key := publicationKey("compact-in", "master", cm.ID)
	rec, ok := f.d.loadCommitDelivery(key)
	if !ok || rec.State != deliveryDelivered {
		t.Fatalf("first delivery = %+v (found %t), want delivered", rec, ok)
	}
	old := "2026-01-01T00:00:00Z"
	rec.CreatedAt = old
	rec.FinishedAt = old
	if err := f.d.saveCommitDelivery(rec); err != nil {
		t.Fatalf("age delivered record: %v", err)
	}

	// An old unresolved delivery on an unrelated repo must survive compaction
	// and still be reconciled.
	newPublicationTestRepo(t, f.st, "compact-pending")
	pendingCommit := commitTestRevision(t, f.st, "compact-pending", "master", map[string]string{"p.txt": "pending"})
	pendingKey := publicationKey("compact-pending", "master", pendingCommit.ID)
	if err := f.d.saveCommitDelivery(commitDelivery{
		Key:       pendingKey,
		CommitID:  pendingCommit.ID,
		Repo:      "compact-pending",
		Branch:    "master",
		Notify:    true,
		State:     deliveryPending,
		CreatedAt: old,
	}); err != nil {
		t.Fatalf("save old pending delivery: %v", err)
	}

	rep, err := f.d.runtime().deliveryStore.CompactTerminal(time.Now().UTC().Add(time.Hour))
	if err != nil {
		t.Fatalf("CompactTerminal: %v", err)
	}
	if rep.Compacted != 1 {
		t.Fatalf("compaction report = %+v, want 1 terminal record compacted", rep)
	}
	if _, err := os.Stat(f.d.deliveryPath(pendingKey)); err != nil {
		t.Fatalf("pending delivery live record was removed by compaction: %v", err)
	}
	if _, err := os.Stat(f.d.deliveryPath(key)); !os.IsNotExist(err) {
		t.Fatalf("compacted delivered live file still present (err %v)", err)
	}
	if got, ok := f.d.loadCommitDelivery(key); !ok || got.State != deliveryDelivered || got.Subscribers != nil {
		t.Fatalf("compacted delivered record = %+v, %t; want delivered tombstone", got, ok)
	}
	if unresolved := f.d.unresolvedCommitDeliveries(); len(unresolved) != 1 || unresolved[0].Key != pendingKey {
		t.Fatalf("unresolved after compaction = %+v, want only %s", unresolved, pendingKey)
	}

	f.d.reconcileCommitDeliveries()
	if got, ok := f.d.loadCommitDelivery(pendingKey); !ok || got.State != deliveryDelivered {
		t.Fatalf("pending delivery after reconciliation = %+v, %t; want delivered", got, ok)
	}
	if jobs := f.d.mustListJobs(); len(jobs) != 1 {
		t.Fatalf("reconciling old pending delivery spawned jobs: %v", jobs)
	}

	// A repeated notification for the compacted delivered revision remains
	// idempotent through its acknowledgement tombstone.
	f.d.notifyCommit(cm)
	if jobs := f.d.mustListJobs(); len(jobs) != 1 {
		t.Fatalf("notify of compacted delivered revision spawned %d jobs, want 1: %v", len(jobs), jobs)
	}
}

func TestPublicationJournalClearedForTerminalDelivery(t *testing.T) {
	f := newPublicationFix(t, "terminal-journal")
	cm, err := f.d.publishCommit(&commitPublication{
		Repo:       "terminal-journal",
		Branch:     "master",
		Provenance: []string{"journal-source"},
		Notify:     true,
		Write:      publicationWrite(t, f.st, "f.txt", "payload"),
	})
	if err != nil {
		t.Fatalf("publish revision: %v", err)
	}
	waitPublicationJob(t, f.d, "pub-down")
	if rec, ok := f.d.loadCommitDelivery(publicationKey("terminal-journal", "master", cm.ID)); !ok || rec.State != deliveryDelivered {
		t.Fatalf("delivery = %+v (found %t), want delivered", rec, ok)
	}
	// Simulate a crash between the delivered record save and removal of the
	// publication operation journal.
	if err := f.d.beginPublicationOperation(cm, "terminal-journal", "master", true); err != nil {
		t.Fatalf("recreate publication journal: %v", err)
	}
	d2 := restartPublicationDaemon(t, f.d.state)
	d2.reconcileOperationJournal()
	if !noRecoveryJournal(d2, opKindPublication, cm.ID) {
		t.Fatal("terminal delivery did not clear its publication operation journal")
	}
	d2.reconcileCommitDeliveries()
	if jobs := d2.mustListJobs(); len(jobs) != 1 {
		t.Fatalf("terminal journal recovery spawned %d jobs, want 1: %v", len(jobs), jobs)
	}
}

func TestOrphanCheckpointRebuildAndIndexedCandidates(t *testing.T) {
	d, st, _ := newPublicationTestDaemon(t)
	newPublicationTestRepo(t, st, "orphan-index")
	base := commitTestRevision(t, st, "orphan-index", "master", map[string]string{"base.txt": "base"})
	commitTestRevision(t, st, "orphan-index", "side", map[string]string{"side.txt": "side"})

	// Baseline checkpoint over reachable history.
	d.reconcileOrphanCommits()
	if _, err := os.Stat(d.orphanCheckpointPath()); err != nil {
		t.Fatalf("orphan checkpoint not written: %v", err)
	}
	if rep, err := d.loadOrphanReport(); err == nil && len(rep.Orphans) != 0 {
		t.Fatalf("clean history produced orphan report: %+v", rep)
	}

	// Branch deletion strands a finished commit; the ref diff rescans that
	// repository and surfaces it.
	if err := st.DeleteBranch("orphan-index", "side"); err != nil {
		t.Fatalf("delete side branch: %v", err)
	}
	d.reconcileOrphanCommits()
	rep, err := d.loadOrphanReport()
	if err != nil || len(rep.Orphans) != 1 {
		t.Fatalf("orphan report after branch delete = %+v (err %v), want one entry", rep, err)
	}
	deletedOrphanID := rep.Orphans[0].CommitID

	// Corrupt and missing checkpoints both fall back to the full baseline scan
	// and never duplicate the existing observation.
	if err := os.WriteFile(d.orphanCheckpointPath(), []byte("{corrupt-checkpoint"), 0o644); err != nil {
		t.Fatal(err)
	}
	d.reconcileOrphanCommits()
	if rep, err := d.loadOrphanReport(); err != nil || len(rep.Orphans) != 1 || rep.Orphans[0].CommitID != deletedOrphanID {
		t.Fatalf("orphan report after corrupt checkpoint = %+v (err %v)", rep, err)
	}
	if err := os.Remove(d.orphanCheckpointPath()); err != nil {
		t.Fatal(err)
	}
	d.reconcileOrphanCommits()
	if rep, err := d.loadOrphanReport(); err != nil || len(rep.Orphans) != 1 || rep.Orphans[0].CommitID != deletedOrphanID {
		t.Fatalf("orphan report after missing checkpoint = %+v (err %v)", rep, err)
	}

	// A retarget that abandons a newer commit changes the refs and surfaces it.
	newer := commitTestRevision(t, st, "orphan-index", "master", map[string]string{"newer.txt": "newer"})
	d.reconcileOrphanCommits()
	if _, err := st.RetargetBranch("orphan-index", "master", base.ID); err != nil {
		t.Fatalf("retarget master back to base: %v", err)
	}
	d.reconcileOrphanCommits()
	rep, err = d.loadOrphanReport()
	if err != nil || len(rep.Orphans) != 2 {
		t.Fatalf("orphan report after retarget = %+v (err %v), want two entries", rep, err)
	}
	foundNewer := false
	for _, o := range rep.Orphans {
		if o.CommitID == newer.ID {
			foundNewer = true
		}
	}
	if !foundNewer {
		t.Fatalf("retargeted commit %s not surfaced: %+v", newer.ID, rep.Orphans)
	}

	// A publication crash after saving the finished record but before moving
	// the branch head leaves refs unchanged. The indexed unresolved delivery
	// and publication journal identify the commit without rescanning history.
	st.SetFinishFault(func(step string) error {
		if step == store.FaultAfterSaveCommit {
			return errors.New("injected save-before-head crash")
		}
		return nil
	})
	cm, err := d.publishCommit(&commitPublication{
		Repo:       "orphan-index",
		Branch:     "master",
		Provenance: []string{"candidate-source"},
		Notify:     true,
		Write:      publicationWrite(t, st, "candidate.txt", "candidate"),
	})
	st.SetFinishFault(nil)
	if err == nil {
		t.Fatal("publication crossed the injected save-before-head boundary")
	}
	d.reconcileOrphanCommits()
	rep, err = d.loadOrphanReport()
	if err != nil || len(rep.Orphans) != 3 {
		t.Fatalf("orphan report after indexed candidate = %+v (err %v), want three entries", rep, err)
	}
	foundCandidate := false
	for _, o := range rep.Orphans {
		if o.CommitID == cm.ID {
			foundCandidate = true
		}
	}
	if !foundCandidate {
		t.Fatalf("incomplete publication commit %s not surfaced from indexed state: %+v", cm.ID, rep.Orphans)
	}
	// Settle the injected crash state so the daemon test cleanup observes no
	// active deliveries.
	d.reconcileCommitDeliveries()
}
