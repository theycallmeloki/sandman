package recovery

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"sandman/client"
	"sandman/internal/publication"
	"sandman/internal/store"
)

type testEnv struct {
	t       *testing.T
	state   string
	st      *store.Store
	pub     *publication.Store
	journal *Journal
}

func newTestEnv(t *testing.T) *testEnv {
	t.Helper()
	state := t.TempDir()
	return &testEnv{
		t:       t,
		state:   state,
		st:      store.New(state),
		pub:     publication.NewStore(filepath.Join(state, "deliveries")),
		journal: NewJournal(state),
	}
}

func (e *testEnv) coordinator(h Hooks) *Coordinator {
	return New(Deps{
		StateDir:    e.state,
		Store:       e.st,
		Publication: e.pub,
		Journal:     e.journal,
		Hooks:       h,
	})
}

func (e *testEnv) createRepo(repo string) {
	e.t.Helper()
	if err := e.st.CreateRepo(repo); err != nil {
		e.t.Fatalf("create repo %q: %v", repo, err)
	}
}

func (e *testEnv) finishCommit(repo, branch, file string) string {
	e.t.Helper()
	cm, err := e.st.StartCommit(repo, branch, "")
	if err != nil {
		e.t.Fatalf("start commit on %s@%s: %v", repo, branch, err)
	}
	if err := e.st.PutFile(cm.ID, file, []byte(file)); err != nil {
		e.t.Fatalf("put %s: %v", file, err)
	}
	fin, err := e.st.FinishCommitWithProvenance(cm.ID, "", false, nil)
	if err != nil {
		e.t.Fatalf("finish commit on %s@%s: %v", repo, branch, err)
	}
	return fin.ID
}

func (e *testEnv) deliver(rec publication.Record) error {
	rec = rec.Begin(store.Now())
	if err := e.pub.Save(rec); err != nil {
		return err
	}
	rec = rec.Complete(store.Now())
	return e.pub.Save(rec)
}

func TestInterruptedPublicationRecovery(t *testing.T) {
	t.Run("rebuilds-delivery-and-is-idempotent", func(t *testing.T) {
		e := newTestEnv(t)
		e.createRepo("pub")
		id := e.finishCommit("pub", "master", "f")
		if err := e.journal.Save(&OperationRecord{
			ID: id, Kind: KindPublication, State: StateOpen,
			Steps: []string{StepOpened}, CommitID: id, Repo: "pub", Branch: "master", Notify: true,
		}); err != nil {
			t.Fatal(err)
		}
		calls := 0
		var errSave error
		c := e.coordinator(Hooks{ConsumeDelivery: func(rec publication.Record, cm client.Commit) {
			calls++
			if errSave = e.deliver(rec); errSave != nil {
				t.Errorf("deliver: %v", errSave)
			}
		}})
		c.ReconcileOperations()
		if calls != 1 {
			t.Fatalf("consume calls = %d, want 1", calls)
		}
		rec, ok := e.pub.Load(publication.Key("pub", "master", id))
		if !ok || rec.State != publication.StateDelivered {
			t.Fatalf("rebuilt delivery = %+v (found %t), want delivered", rec, ok)
		}
		if rec, err := e.journal.Load(KindPublication, id); err != nil || rec != nil {
			t.Fatalf("journal after recovery = %+v (err %v), want cleared", rec, err)
		}
		// Repeated recovery must not redeliver or recreate the journal.
		c.ReconcileOperations()
		c.ReconcileDeliveries()
		if calls != 1 {
			t.Fatalf("repeated recovery consume calls = %d, want 1", calls)
		}
	})

	t.Run("unfinished-commit-clears-hint", func(t *testing.T) {
		e := newTestEnv(t)
		e.createRepo("pub-open")
		cm, err := e.st.StartCommit("pub-open", "master", "")
		if err != nil {
			t.Fatal(err)
		}
		if err := e.journal.Save(&OperationRecord{
			ID: cm.ID, Kind: KindPublication, State: StateOpen,
			CommitID: cm.ID, Repo: "pub-open", Branch: "master", Notify: true,
		}); err != nil {
			t.Fatal(err)
		}
		calls := 0
		c := e.coordinator(Hooks{ConsumeDelivery: func(publication.Record, client.Commit) { calls++ }})
		c.ReconcileOperations()
		if calls != 0 {
			t.Fatalf("unfinished commit fired %d deliveries, want 0", calls)
		}
		if _, ok := e.pub.Load(publication.Key("pub-open", "master", cm.ID)); ok {
			t.Fatal("unfinished commit left a delivery intent")
		}
		if rec, err := e.journal.Load(KindPublication, cm.ID); err != nil || rec != nil {
			t.Fatalf("journal after unfinished commit = %+v (err %v), want cleared", rec, err)
		}
	})

	t.Run("finished-without-head-surfaces-orphan", func(t *testing.T) {
		e := newTestEnv(t)
		e.createRepo("pub-orphan")
		e.finishCommit("pub-orphan", "master", "base")
		target := e.finishCommit("pub-orphan", "side", "side")
		if err := e.st.DeleteBranch("pub-orphan", "side"); err != nil {
			t.Fatal(err)
		}
		if err := e.journal.Save(&OperationRecord{
			ID: target, Kind: KindPublication, State: StateOpen,
			CommitID: target, Repo: "pub-orphan", Branch: "side", Notify: true,
		}); err != nil {
			t.Fatal(err)
		}
		calls := 0
		c := e.coordinator(Hooks{ConsumeDelivery: func(publication.Record, client.Commit) { calls++ }})
		c.ReconcileOperations()
		if calls != 0 {
			t.Fatalf("orphaned publication fired %d deliveries, want 0", calls)
		}
		if _, ok := e.pub.Load(publication.Key("pub-orphan", "side", target)); ok {
			t.Fatal("orphaned publication kept a delivery intent")
		}
		if rec, err := e.st.LoadCommitByID(target); err != nil || rec == nil || !rec.Finished {
			t.Fatalf("orphaned commit was altered or removed: %+v (err %v)", rec, err)
		}
		rep, err := LoadOrphanReport(e.state)
		if err != nil {
			t.Fatal(err)
		}
		if len(rep.Orphans) != 1 || rep.Orphans[0].CommitID != target {
			t.Fatalf("orphan report = %+v, want the stranded commit %s", rep, target)
		}
	})
}

func TestPendingDeliveryRecoveryAndIndexRebuild(t *testing.T) {
	cases := []struct {
		name    string
		corrupt func(path string) error
	}{
		{"missing", func(path string) error {
			err := os.Remove(path)
			if os.IsNotExist(err) {
				return nil
			}
			return err
		}},
		{"corrupt", func(path string) error {
			return os.WriteFile(path, []byte("{not-json"), 0o644)
		}},
		{"wrong-version", func(path string) error {
			return os.WriteFile(path, []byte(`{"version":999,"keys":[]}`), 0o644)
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newTestEnv(t)
			e.createRepo("deliver")
			id := e.finishCommit("deliver", "master", "f")
			key := publication.Key("deliver", "master", id)
			if err := e.pub.Save(publication.Record{
				Key: key, CommitID: id, Repo: "deliver", Branch: "master",
				Notify: true, State: publication.StatePending, CreatedAt: store.Now(),
			}); err != nil {
				t.Fatal(err)
			}
			if err := tc.corrupt(e.pub.IndexPath()); err != nil {
				t.Fatalf("corrupt index: %v", err)
			}
			calls := 0
			c := e.coordinator(Hooks{ConsumeDelivery: func(rec publication.Record, cm client.Commit) {
				calls++
				if err := e.deliver(rec); err != nil {
					t.Errorf("deliver: %v", err)
				}
			}})
			c.ReconcileDeliveries()
			if calls != 1 {
				t.Fatalf("pending delivery consume calls = %d, want 1", calls)
			}
			rec, ok := e.pub.Load(key)
			if !ok || rec.State != publication.StateDelivered {
				t.Fatalf("delivery = %+v (found %t), want delivered", rec, ok)
			}
			if unresolved := e.pub.Unresolved(); len(unresolved) != 0 {
				t.Fatalf("unresolved after rebuild = %+v, want none", unresolved)
			}
			// No duplicate replay on a second pass.
			c.ReconcileDeliveries()
			if calls != 1 {
				t.Fatalf("repeated reconcile calls = %d, want 1", calls)
			}
		})
	}

	t.Run("suppressed", func(t *testing.T) {
		e := newTestEnv(t)
		e.createRepo("suppress")
		id := e.finishCommit("suppress", "master", "f")
		key := publication.Key("suppress", "master", id)
		if err := e.pub.Save(publication.Record{
			Key: key, CommitID: id, Repo: "suppress", Branch: "master",
			Notify: false, State: publication.StatePending, CreatedAt: store.Now(),
		}); err != nil {
			t.Fatal(err)
		}
		calls := 0
		c := e.coordinator(Hooks{ConsumeDelivery: func(publication.Record, client.Commit) { calls++ }})
		c.ReconcileDeliveries()
		if calls != 0 {
			t.Fatalf("suppressed delivery fired %d consumers, want 0", calls)
		}
		rec, ok := e.pub.Load(key)
		if !ok || rec.State != publication.StateSuppressed {
			t.Fatalf("suppressed delivery = %+v (found %t), want suppressed", rec, ok)
		}
	})

	t.Run("unpublished-intent-surfaces-orphan-and-drops", func(t *testing.T) {
		e := newTestEnv(t)
		e.createRepo("unpublished")
		e.finishCommit("unpublished", "master", "base")
		id := e.finishCommit("unpublished", "side", "side")
		if err := e.st.DeleteBranch("unpublished", "side"); err != nil {
			t.Fatal(err)
		}
		key := publication.Key("unpublished", "side", id)
		if err := e.pub.Save(publication.Record{
			Key: key, CommitID: id, Repo: "unpublished", Branch: "side",
			Notify: true, State: publication.StatePending, CreatedAt: store.Now(),
		}); err != nil {
			t.Fatal(err)
		}
		calls := 0
		c := e.coordinator(Hooks{ConsumeDelivery: func(publication.Record, client.Commit) { calls++ }})
		c.ReconcileDeliveries()
		if calls != 0 {
			t.Fatalf("unpublished delivery fired %d consumers, want 0", calls)
		}
		if _, ok := e.pub.Load(key); ok {
			t.Fatal("unpublished intent was kept")
		}
		if rec, err := e.st.LoadCommitByID(id); err != nil || rec == nil || !rec.Finished {
			t.Fatalf("stranded finished commit was altered: %+v (err %v)", rec, err)
		}
		rep, err := LoadOrphanReport(e.state)
		if err != nil || len(rep.Orphans) != 1 || rep.Orphans[0].CommitID != id {
			t.Fatalf("orphan report = %+v (err %v), want %s", rep, err, id)
		}
	})
}

func TestInterruptedTransactionReplayNoDuplicates(t *testing.T) {
	e := newTestEnv(t)
	if err := e.journal.Save(&OperationRecord{
		ID: "tx-applied", Kind: KindTransaction, State: StateApplied,
		Pipelines: []string{"a"}, Steps: []string{StepOpened, StepApplied},
	}); err != nil {
		t.Fatal(err)
	}
	if err := e.journal.Save(&OperationRecord{
		ID: "tx-staged", Kind: KindTransaction, State: StateApplied,
	}); err != nil {
		t.Fatal(err)
	}
	if err := e.journal.Save(&OperationRecord{
		ID: "tx-open", Kind: KindTransaction, State: StateOpen,
	}); err != nil {
		t.Fatal(err)
	}
	var c *Coordinator
	resumed := map[string]int{}
	c = e.coordinator(Hooks{
		TransactionStaged: func(id string) bool { return id == "tx-staged" },
		ResumeTransaction: func(id string) bool {
			resumed[id]++
			c.CompleteTransaction(id)
			return true
		},
	})
	c.ReconcileOperations()
	if resumed["tx-applied"] != 1 {
		t.Fatalf("resumed applied transaction %d times, want 1", resumed["tx-applied"])
	}
	if resumed["tx-staged"] != 0 || resumed["tx-open"] != 0 {
		t.Fatalf("unexpected resumes: %+v", resumed)
	}
	if rec, err := e.journal.Load(KindTransaction, "tx-staged"); err != nil || rec == nil {
		t.Fatalf("staged transaction journal = %+v (err %v), want retained", rec, err)
	}
	if rec, err := e.journal.Load(KindTransaction, "tx-open"); err != nil || rec != nil {
		t.Fatalf("open transaction journal = %+v (err %v), want dropped", rec, err)
	}
	// Second pass sees the staged record but must not resume it or replay
	// the completed one.
	c.ReconcileOperations()
	if resumed["tx-applied"] != 1 || resumed["tx-staged"] != 0 {
		t.Fatalf("repeated replay resumed duplicates: %+v", resumed)
	}
}

func TestOrphanDetectionIncrementalAndBounded(t *testing.T) {
	base := newTestEnv(t)
	cs := &countingStore{Store: base.st}
	state := base.state
	pub := base.pub
	journal := base.journal
	e := &testEnv{t: t, state: state, st: base.st, pub: pub, journal: journal}
	storeDep := Store(cs)

	e.createRepo("orph")
	e.finishCommit("orph", "master", "base")
	e.finishCommit("orph", "side", "side")
	e.createRepo("orph-indexed")
	e.finishCommit("orph-indexed", "master", "ibase")

	c := New(Deps{StateDir: state, Store: storeDep, Publication: pub, Journal: journal})

	// Baseline scan writes the checkpoint.
	c.ReconcileOrphans()
	if cs.orphanScans != 1 {
		t.Fatalf("baseline orphan scans = %d, want 1", cs.orphanScans)
	}
	if _, err := os.Stat(OrphanCheckpointPath(state)); err != nil {
		t.Fatalf("checkpoint missing: %v", err)
	}
	if rep, err := LoadOrphanReport(state); err == nil && len(rep.Orphans) != 0 {
		t.Fatalf("clean history produced orphans: %+v", rep)
	}

	// Unchanged refs: no commit-history scan.
	c.ReconcileOrphans()
	if cs.orphanScans != 1 {
		t.Fatalf("unchanged refs rescanned history: %d scans", cs.orphanScans)
	}

	// Branch deletion strands a commit; only that repository is rescanned.
	if err := e.st.DeleteBranch("orph", "side"); err != nil {
		t.Fatal(err)
	}
	c.ReconcileOrphans()
	rep, err := LoadOrphanReport(state)
	if err != nil || len(rep.Orphans) != 1 {
		t.Fatalf("report after delete = %+v (err %v), want one", rep, err)
	}
	deletedOrphan := rep.Orphans[0].CommitID
	scansAfterDelete := cs.orphanScans
	c.ReconcileOrphans()
	if rep2, err := LoadOrphanReport(state); err != nil || len(rep2.Orphans) != 1 || rep2.Orphans[0].CommitID != deletedOrphan {
		t.Fatalf("repeated scan duplicated observation: %+v (err %v)", rep2, err)
	}
	if cs.orphanScans != scansAfterDelete {
		t.Fatalf("unchanged refs rescanned history after delete: %d -> %d", scansAfterDelete, cs.orphanScans)
	}

	// Corrupt checkpoint: full fallback scan rebuilds it without duplicates.
	if err := os.WriteFile(OrphanCheckpointPath(state), []byte("{corrupt"), 0o644); err != nil {
		t.Fatal(err)
	}
	c.ReconcileOrphans()
	if cs.orphanScans != scansAfterDelete+1 {
		t.Fatalf("corrupt checkpoint did not run full baseline: %d -> %d", scansAfterDelete, cs.orphanScans)
	}
	if rep, err := LoadOrphanReport(state); err != nil || len(rep.Orphans) != 1 || rep.Orphans[0].CommitID != deletedOrphan {
		t.Fatalf("report after corrupt checkpoint = %+v (err %v)", rep, err)
	}

	// Missing checkpoint: same full rebuild, no pending loss or duplicate.
	if err := os.Remove(OrphanCheckpointPath(state)); err != nil {
		t.Fatal(err)
	}
	beforeMissing := cs.orphanScans
	c.ReconcileOrphans()
	if cs.orphanScans != beforeMissing+1 {
		t.Fatalf("missing checkpoint did not run full baseline")
	}
	if rep, err := LoadOrphanReport(state); err != nil || len(rep.Orphans) != 1 || rep.Orphans[0].CommitID != deletedOrphan {
		t.Fatalf("report after missing checkpoint = %+v (err %v)", rep, err)
	}

	// Indexed incomplete-publication candidate: finish record saved on disk
	// but branch head never advanced, with refs otherwise unchanged. Recovery
	// finds it through the unresolved-delivery index without a history scan.
	e.st.SetFinishFault(func(step string) error {
		if step == store.FaultAfterSaveCommit {
			return errors.New("injected save-before-head")
		}
		return nil
	})
	cm, err := e.st.StartCommit("orph-indexed", "master", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := e.st.PutFile(cm.ID, "cand.txt", []byte("cand")); err != nil {
		t.Fatal(err)
	}
	if _, err := e.st.FinishCommitWithProvenance(cm.ID, "", false, nil); err == nil {
		t.Fatal("finish crossed the save-before-head fault")
	}
	e.st.SetFinishFault(nil)
	if got := e.st.HeadCommit("orph-indexed", "master"); got == cm.ID {
		t.Fatal("faulted finish moved the branch head")
	}
	key := publication.Key("orph-indexed", "master", cm.ID)
	if err := e.pub.Save(publication.Record{
		Key: key, CommitID: cm.ID, Repo: "orph-indexed", Branch: "master",
		Notify: true, State: publication.StatePending, CreatedAt: store.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	scansBeforeCandidate := cs.orphanScans
	c.ReconcileOrphans()
	if cs.orphanScans != scansBeforeCandidate {
		t.Fatalf("indexed candidate rescanned history: %d -> %d", scansBeforeCandidate, cs.orphanScans)
	}
	rep, err = LoadOrphanReport(state)
	if err != nil || len(rep.Orphans) != 2 {
		t.Fatalf("report after indexed candidate = %+v (err %v), want two", rep, err)
	}
	found := false
	for _, o := range rep.Orphans {
		if o.CommitID == cm.ID {
			found = true
		}
	}
	if !found {
		t.Fatalf("indexed candidate %s not surfaced: %+v", cm.ID, rep.Orphans)
	}
}

type countingStore struct {
	*store.Store
	orphanScans int
}

func (s *countingStore) OrphanFinishedCommits() []store.OrphanCommit {
	s.orphanScans++
	return s.Store.OrphanFinishedCommits()
}

type failingPublication struct {
	*publication.Store
	err error
}

func (p *failingPublication) Save(rec publication.Record) error {
	return p.err
}

func TestAuthoritativeWriteErrorsNotSwallowed(t *testing.T) {
	e := newTestEnv(t)
	c := e.coordinator(Hooks{})
	if err := c.SaveJournal(nil); err == nil {
		t.Fatal("SaveJournal(nil) returned nil error")
	}
	if err := c.SaveJournal(&OperationRecord{ID: "x"}); err == nil {
		t.Fatal("SaveJournal without kind returned nil error")
	}
	if err := c.MarkTransactionApplied("missing"); err == nil {
		t.Fatal("MarkTransactionApplied on missing record returned nil error")
	}

	// A failed suppressed-delivery save must not clear the journal or pretend
	// the delivery settled.
	e.createRepo("failwrite")
	id := e.finishCommit("failwrite", "master", "f")
	key := publication.Key("failwrite", "master", id)
	if err := e.pub.Save(publication.Record{
		Key: key, CommitID: id, Repo: "failwrite", Branch: "master",
		Notify: false, State: publication.StatePending, CreatedAt: store.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	if err := e.journal.Save(&OperationRecord{
		ID: id, Kind: KindPublication, State: StateOpen,
		CommitID: id, Repo: "failwrite", Branch: "master",
	}); err != nil {
		t.Fatal(err)
	}
	failErr := errors.New("injected save failure")
	fc := New(Deps{
		StateDir:    e.state,
		Store:       e.st,
		Publication: &failingPublication{Store: e.pub, err: failErr},
		Journal:     e.journal,
	})
	fc.ReconcileDeliveries()
	if err := fc.ResolveSuppressed(publication.Record{Key: key, CommitID: id}); err == nil || !errors.Is(err, failErr) {
		t.Fatalf("ResolveSuppressed error = %v, want %v", err, failErr)
	}
	if rec, ok := e.pub.Load(key); !ok || rec.State != publication.StatePending {
		t.Fatalf("failed save changed delivery = %+v (found %t)", rec, ok)
	}
	if rec, err := e.journal.Load(KindPublication, id); err != nil || rec == nil {
		t.Fatalf("failed suppressed save cleared publication journal: %+v (err %v)", rec, err)
	}
}

func TestInterruptedBranchRetargetRecovery(t *testing.T) {
	e := newTestEnv(t)
	e.createRepo("retarget")
	e.finishCommit("retarget", "master", "base")
	target := e.finishCommit("retarget", "staging", "target")
	if err := e.journal.Save(&OperationRecord{
		ID: BranchRetargetOpID("retarget", "master"), Kind: KindBranchRetarget, State: StateOpen,
		CommitID: target, Repo: "retarget", Branch: "master", Notify: true,
	}); err != nil {
		t.Fatal(err)
	}
	var triggered []string
	c := e.coordinator(Hooks{TriggerCommit: func(cm client.Commit) {
		triggered = append(triggered, cm.ID)
		// A real trigger persists the delivery intent; the retarget journal
		// is only cleared once both the head move and that intent exist.
		rec := publication.Record{
			Key: publication.Key("retarget", "master", cm.ID), CommitID: cm.ID,
			Repo: "retarget", Branch: "master", Notify: true,
			State: publication.StatePending, CreatedAt: store.Now(),
		}
		if err := e.pub.Save(rec); err != nil {
			t.Errorf("save delivery intent: %v", err)
		}
	}})
	c.ReconcileOperations()
	if got := e.st.HeadCommit("retarget", "master"); got != target {
		t.Fatalf("retargeted head = %q, want %q", got, target)
	}
	if len(triggered) != 1 || triggered[0] != target {
		t.Fatalf("triggered commits = %v, want [%s]", triggered, target)
	}
	if rec, err := e.journal.Load(KindBranchRetarget, BranchRetargetOpID("retarget", "master")); err != nil || rec != nil {
		t.Fatalf("retarget journal after recovery = %+v (err %v), want cleared", rec, err)
	}
	// Replaying is idempotent: the delivery exists, no second trigger fires.
	c.ReconcileOperations()
	if len(triggered) != 1 {
		t.Fatalf("repeated recovery triggered %d times, want 1", len(triggered))
	}
	// An unfinished target is never made visible and drops the hint.
	e.createRepo("retarget-bad")
	base := e.finishCommit("retarget-bad", "master", "base")
	open, err := e.st.StartCommit("retarget-bad", "draft", "open")
	if err != nil {
		t.Fatal(err)
	}
	if err := e.journal.Save(&OperationRecord{
		ID: BranchRetargetOpID("retarget-bad", "master"), Kind: KindBranchRetarget, State: StateOpen,
		CommitID: open.ID, Repo: "retarget-bad", Branch: "master", Notify: true, PrevHead: base,
	}); err != nil {
		t.Fatal(err)
	}
	c.ReconcileOperations()
	if got := e.st.HeadCommit("retarget-bad", "master"); got != base {
		t.Fatalf("invalid retarget moved head to %q, want %q", got, base)
	}
	if rec, err := e.journal.Load(KindBranchRetarget, BranchRetargetOpID("retarget-bad", "master")); err != nil || rec != nil {
		t.Fatalf("invalid retarget journal = %+v (err %v), want dropped", rec, err)
	}
}

func TestRunStartupOrchestrationOrder(t *testing.T) {
	e := newTestEnv(t)
	e.createRepo("startup")
	e.finishCommit("startup", "master", "base")
	orphan := e.finishCommit("startup", "side", "side")
	if err := e.st.DeleteBranch("startup", "side"); err != nil {
		t.Fatal(err)
	}
	// Make the side commit observable only via the orphan scan, and add a
	// pending delivery that must be consumed after trigger reconciliation.
	head := e.finishCommit("startup", "master", "next")
	key := publication.Key("startup", "master", head)
	if err := e.pub.Save(publication.Record{
		Key: key, CommitID: head, Repo: "startup", Branch: "master",
		Notify: true, State: publication.StatePending, CreatedAt: store.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	var order []string
	orphanSeenAtBackground := false
	c := e.coordinator(Hooks{
		ConsumeDelivery: func(rec publication.Record, cm client.Commit) {
			order = append(order, "consume")
			if err := e.deliver(rec); err != nil {
				t.Errorf("deliver: %v", err)
			}
		},
	})
	c.RunStartup(StartupHooks{
		ReconcileTransactions: func() { order = append(order, "tx") },
		RebuildIndexes:        func() { order = append(order, "index") },
		RestoreBackground: func() {
			order = append(order, "background")
			if rep, err := LoadOrphanReport(e.state); err == nil && len(rep.Orphans) == 1 {
				orphanSeenAtBackground = true
			}
		},
		ReconcileTriggerDeliveries: func() { order = append(order, "trigger") },
	})
	want := []string{"tx", "index", "background", "trigger", "consume"}
	if !reflect.DeepEqual(order, want) {
		t.Fatalf("startup order = %v, want %v", order, want)
	}
	if !orphanSeenAtBackground {
		t.Fatal("orphan reconciliation did not run before background restore")
	}
	rep, err := LoadOrphanReport(e.state)
	if err != nil || len(rep.Orphans) != 1 || rep.Orphans[0].CommitID != orphan {
		t.Fatalf("orphan report = %+v (err %v), want %s", rep, err, orphan)
	}
}
