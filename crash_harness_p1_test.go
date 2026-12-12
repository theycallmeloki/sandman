package main

// P1 crash/restart harness (sandman-wcb.1.5).
//
// Every boundary that separates two durable steps is injected as an abrupt
// process stop: the operation is performed against a real state directory,
// the seam kills it at the boundary, and a new daemon/state is built over
// the same directory and run through startup reconciliation. The harness
// then pins the invariants of the durable designs:
//
//   - a finished revision always carries its provenance;
//   - a downstream delivery is fired exactly once (never lost, never
//     double-fired), including a crash after its jobs were spawned;
//   - a transaction apply is never left half-applied: startup rolls the
//     journal back before background work restarts, and a retried finish
//     applies it exactly once.
//
// The publication seam is publicationFault (extended with the delivery
// boundary); the store finalization boundary is Store.SetFinishFault; the
// transaction apply steps use transactionFault. All three are nil in
// production, so the seams add no behavior.

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"sandman/client"
	"sandman/internal/store"
)

var errCrashInjected = errors.New("injected crash")

// crashHarness is one publishing daemon plus the downstream pipeline that
// makes a delivery observable as a durable job record without a container
// runtime (the missing context pack refuses dispatch synchronously).
type crashHarness struct {
	d    *daemon
	st   *store.Store
	dir  string
	repo string
}

const crashDownstream = "crash-down"

func newCrashHarness(t *testing.T, repo string) crashHarness {
	t.Helper()
	dir := t.TempDir()
	st := store.New(filepath.Join(dir, "store"))
	d := &daemon{
		state:   dir,
		name:    "crash",
		store:   st,
		running: map[string]*runningJob{},
	}
	if err := st.CreateRepo(repo); err != nil {
		t.Fatalf("create repo %s: %v", repo, err)
	}
	down := &pipelineRec{
		Pipeline: client.Pipeline{
			Name:      crashDownstream,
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
	return crashHarness{d: d, st: st, dir: dir, repo: repo}
}

// restartCrashChild simulates process death and a fresh daemon startup over
// the same state directory: a new store, empty live-job registry, cleared
// in-memory transaction holds, then the startup reconciliation hooks.
func restartCrashChild(t *testing.T, h crashHarness) crashHarness {
	t.Helper()
	resetCrashTxHolds()
	st := store.New(filepath.Join(h.dir, "store"))
	d := &daemon{
		state:   h.dir,
		name:    "crash-restarted",
		store:   st,
		runner:  processRunner{},
		running: map[string]*runningJob{},
	}
	d.reconcileTransactions()
	d.reconcileCommitDeliveries()
	return crashHarness{d: d, st: st, dir: h.dir, repo: h.repo}
}

// resetCrashTxHolds clears the process-global transaction hold maps, which
// a real process death would discard. It changes nothing durable.
func resetCrashTxHolds() {
	txHoldMu.Lock()
	txHold = map[string]bool{}
	txPending = map[string]bool{}
	txHoldMu.Unlock()
}

// crashFinishedCommitsHaveProvenance fails when any finished commit in the
// repo lacks its derivation. The crash harness runs it after every
// boundary so a reopened store cannot hide a provenance-less revision.
func crashFinishedCommitsHaveProvenance(t *testing.T, h crashHarness) {
	t.Helper()
	dir := filepath.Join(h.st.RepoDir(h.repo), "commits")
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return
		}
		t.Fatalf("read commits of %s: %v", h.repo, err)
	}
	for _, e := range entries {
		if e.IsDir() || strings.HasSuffix(e.Name(), ".tmp") {
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatalf("read commit record %s: %v", e.Name(), err)
		}
		var rec store.CommitRec
		if err := json.Unmarshal(b, &rec); err != nil {
			t.Fatalf("decode commit record %s: %v", e.Name(), err)
		}
		if rec.Finished && len(rec.Provenance) == 0 {
			t.Fatalf("finished commit %s has no provenance", rec.ID)
		}
	}
}

type publicationCrashCase struct {
	name string
	// install arms exactly one seam for this boundary.
	install    func(h crashHarness, seen *string)
	expectErr  bool
	finished   bool
	onBranch   bool
	delivery   bool
	jobs       int
	afterCrash func(t *testing.T, h crashHarness, id string)
}

// TestPublicationCrashHarnessStopsAtEveryBoundary publishes one revision,
// stops at each durability boundary, restarts over the same state, and
// pins the finished revision/provenance and exactly-once delivery.
func TestPublicationCrashHarnessStopsAtEveryBoundary(t *testing.T) {
	pubFault := func(step string) func(crashHarness, *string) {
		return func(_ crashHarness, seen *string) {
			publicationFault = func(got string, cm client.Commit) error {
				if got == step {
					*seen = cm.ID
					return errCrashInjected
				}
				return nil
			}
		}
	}
	storeFault := func(step string) func(crashHarness, *string) {
		return func(h crashHarness, _ *string) {
			h.st.SetFinishFault(func(got string) error {
				if got == step {
					return errCrashInjected
				}
				return nil
			})
		}
	}

	cases := []publicationCrashCase{
		{
			name:      "before-intent",
			install:   pubFault(publicationAfterIntent),
			expectErr: true,
			finished:  false,
			onBranch:  false,
			delivery:  false,
			jobs:      0,
			afterCrash: func(t *testing.T, h crashHarness, id string) {
				t.Helper()
				if head := h.st.HeadCommit(h.repo, "master"); head != "" {
					t.Fatalf("head after pre-intent crash = %q, want none", head)
				}
				if _, ok := h.d.loadCommitDelivery(publicationKey(h.repo, "master", id)); ok {
					t.Fatal("pre-intent crash left a delivery record")
				}
			},
		},
		{
			name:      "after-save-commit",
			install:   storeFault(store.FaultAfterSaveCommit),
			expectErr: true,
			finished:  true,
			onBranch:  false,
			delivery:  false,
			jobs:      0,
			afterCrash: func(t *testing.T, h crashHarness, id string) {
				t.Helper()
				if head := h.st.HeadCommit(h.repo, "master"); head != "" {
					t.Fatalf("head after save-before-set-head crash = %q, want none", head)
				}
				rec, ok := h.d.loadCommitDelivery(publicationKey(h.repo, "master", id))
				if !ok || rec.State != deliveryPending {
					t.Fatalf("delivery after save-before-set-head crash = %+v (found %t), want pending", rec, ok)
				}
			},
		},
		{
			name:      "after-set-head",
			install:   storeFault(store.FaultAfterSetHead),
			expectErr: true,
			finished:  true,
			onBranch:  true,
			delivery:  true,
			jobs:      1,
			afterCrash: func(t *testing.T, h crashHarness, id string) {
				t.Helper()
				if head := h.st.HeadCommit(h.repo, "master"); head != id {
					t.Fatalf("head after set-head crash = %q, want %q", head, id)
				}
			},
		},
		{
			name:      "publication-to-delivery",
			install:   pubFault(publicationAfterHead),
			expectErr: true,
			finished:  true,
			onBranch:  true,
			delivery:  true,
			jobs:      1,
			afterCrash: func(t *testing.T, h crashHarness, id string) {
				t.Helper()
				if head := h.st.HeadCommit(h.repo, "master"); head != id {
					t.Fatalf("head after publication crash = %q, want %q", head, id)
				}
			},
		},
		{
			name:      "during-delivery-after-jobs",
			install:   pubFault(publicationAfterDelivery),
			expectErr: false,
			finished:  true,
			onBranch:  true,
			delivery:  true,
			jobs:      1,
			afterCrash: func(t *testing.T, h crashHarness, id string) {
				t.Helper()
				rec, ok := h.d.loadCommitDelivery(publicationKey(h.repo, "master", id))
				if !ok || rec.State != deliveryDelivering {
					t.Fatalf("delivery after mid-delivery crash = %+v (found %t), want delivering", rec, ok)
				}
				if jobs := h.d.mustListJobs(); len(jobs) != 1 {
					t.Fatalf("mid-delivery crash produced %d job(s), want 1", len(jobs))
				}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			defer func() {
				publicationFault = nil
				transactionFault = nil
			}()
			h := newCrashHarness(t, "crash-source")
			var seen string
			tc.install(h, &seen)

			cm, err := h.d.publishCommit(&commitPublication{
				Repo:       h.repo,
				Branch:     "master",
				Provenance: []string{"crash-source"},
				Notify:     true,
				Write:      publicationWrite(t, h.st, "f.txt", "payload"),
				Prepare: func(id string) error {
					seen = id
					return nil
				},
			})
			if tc.expectErr && err == nil {
				t.Fatal("publication succeeded across an injected crash boundary")
			}
			if !tc.expectErr && err != nil {
				t.Fatalf("publication failed outside the injected boundary: %v", err)
			}
			if seen == "" {
				t.Fatal("harness did not observe the commit id")
			}
			if cm.ID != "" && cm.ID != seen {
				t.Fatalf("publication returned commit %q, observed %q", cm.ID, seen)
			}

			publicationFault = nil
			h.st.SetFinishFault(nil)
			tc.afterCrash(t, h, seen)

			h = restartCrashChild(t, h)

			stored, lerr := h.st.LoadCommitByID(seen)
			if tc.finished {
				if lerr != nil || !stored.Finished {
					t.Fatalf("restarted revision = %+v (err %v), want finished", stored, lerr)
				}
				if !containsP1(stored.Provenance, "crash-source") {
					t.Fatalf("restarted revision provenance = %v, want crash-source", stored.Provenance)
				}
			} else if lerr == nil && stored.Finished {
				t.Fatalf("revision finished across a pre-publication crash: %+v", stored)
			}
			head := h.st.HeadCommit(h.repo, "master")
			if tc.onBranch && head != seen {
				t.Fatalf("restarted head = %q, want %q", head, seen)
			}
			if !tc.onBranch && head != "" {
				t.Fatalf("restarted head = %q, want none", head)
			}

			if tc.jobs > 0 {
				job := waitP1Job(t, h.d, crashDownstream)
				if !containsP1(job.InputCommits, seen) {
					t.Fatalf("downstream inputs = %v, want the delivered revision %s", job.InputCommits, seen)
				}
			}
			if jobs := h.d.mustListJobs(); len(jobs) != tc.jobs {
				t.Fatalf("downstream jobs = %d, want %d: %v", len(jobs), tc.jobs, jobs)
			}

			rec, ok := h.d.loadCommitDelivery(publicationKey(h.repo, "master", seen))
			if tc.delivery {
				if !ok || rec.State != deliveryDelivered {
					t.Fatalf("restarted delivery = %+v (found %t), want delivered", rec, ok)
				}
			} else if ok {
				t.Fatalf("restarted delivery = %+v, want none", rec)
			}

			// A second startup reconciliation must not deliver again.
			h.d.reconcileCommitDeliveries()
			if jobs := h.d.mustListJobs(); len(jobs) != tc.jobs {
				t.Fatalf("redelivery produced %d jobs, want %d: %v", len(jobs), tc.jobs, jobs)
			}
			crashFinishedCommitsHaveProvenance(t, h)
		})
	}
}

// TestTransactionCrashApplyRecoversExactlyOnce stops a two-op transaction
// at each apply boundary, restarts, and pins that startup rolls the partial
// attempt back (nothing observable) before a retried finish applies every
// op exactly once.
func TestTransactionCrashApplyRecoversExactlyOnce(t *testing.T) {
	cases := []struct {
		name string
		step string
	}{
		{name: "after-journal", step: txFaultAfterJournal},
		{name: "after-apply", step: txFaultAfterApply},
		{name: "after-journal-mark", step: txFaultAfterMark},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			defer func() { transactionFault = nil }()

			dir := t.TempDir()
			st := store.New(filepath.Join(dir, "store"))
			d := &daemon{
				state:   dir,
				name:    "crash-tx",
				store:   st,
				runner:  processRunner{},
				running: map[string]*runningJob{},
			}
			t.Cleanup(func() {
				waitTerminalDeliveries(t, d)
				waitTxJournalIdle(t, d)
			})
			if err := st.CreateRepo("spec"); err != nil {
				t.Fatalf("create spec repo: %v", err)
			}
			if err := st.CreateRepo("in"); err != nil {
				t.Fatalf("create input repo: %v", err)
			}

			tx, err := d.startTransaction()
			if err != nil {
				t.Fatalf("start transaction: %v", err)
			}
			names := []string{"crash-tx-a", "crash-tx-b"}
			for _, name := range names {
				spec := client.Pipeline{
					Name:      name,
					Transform: txParityTransform(),
					Input:     &client.Input{Name: "in", Repo: "in", Glob: "/*"},
				}
				if err := d.stageTxOp(tx, spec); err != nil {
					t.Fatalf("stage %s: %v", name, err)
				}
			}
			beforeSpec := txParitySpecCount(d)

			transactionFault = func(step string) error {
				if step == tc.step {
					return errCrashInjected
				}
				return nil
			}
			if err := d.finishTransaction(tx); err == nil {
				t.Fatalf("transaction applied across an injected crash at %s", tc.step)
			}
			transactionFault = nil

			if err := d.txExists(tx); err != nil {
				t.Fatalf("crashed transaction directory disappeared: %v", err)
			}
			if _, err := os.Stat(d.txJournalPath(tx)); err != nil {
				t.Fatalf("crashed apply left no journal: %v", err)
			}
			appliedBeforeCrash := 0
			for _, name := range names {
				if _, err := d.loadPipeline(name); err == nil {
					appliedBeforeCrash++
				}
			}
			if tc.step == txFaultAfterJournal && appliedBeforeCrash != 0 {
				t.Fatalf("%d pipeline(s) applied before the journal boundary", appliedBeforeCrash)
			}
			if tc.step != txFaultAfterJournal && appliedBeforeCrash == 0 {
				t.Fatalf("no side effect at the %s boundary (the crash did not stop mid-apply)", tc.step)
			}

			// Restart over the same state: startup recovers the journal
			// before any background work can observe the residue.
			resetCrashTxHolds()
			st2 := store.New(filepath.Join(dir, "store"))
			d2 := &daemon{
				state:   dir,
				name:    "crash-tx-restarted",
				store:   st2,
				runner:  processRunner{},
				running: map[string]*runningJob{},
			}
			d2.reconcileTransactions()

			for _, name := range names {
				if _, err := d2.loadPipeline(name); err == nil {
					t.Fatalf("recovered transaction still exposes half-applied pipeline %q", name)
				}
				if _, err := os.Stat(st2.RepoDir(name)); err == nil {
					t.Fatalf("recovered transaction still exposes output repo %q", name)
				}
			}
			if _, err := os.Stat(d2.txJournalPath(tx)); err == nil {
				t.Fatal("recovery left the journal behind")
			}
			if err := d2.txExists(tx); err != nil {
				t.Fatalf("recovery removed the open transaction: %v", err)
			}
			if got := txParitySpecCount(d2); got != beforeSpec {
				t.Fatalf("spec commits after recovery = %d, want %d (attempt fully rolled back)", got, beforeSpec)
			}

			// A retried finish sees the pre-apply state and applies once.
			if err := d2.finishTransaction(tx); err != nil {
				t.Fatalf("retried finish: %v", err)
			}
			for _, name := range names {
				rec, err := d2.loadPipeline(name)
				if err != nil {
					t.Fatalf("retried finish did not create %q: %v", name, err)
				}
				if rec.Version != 1 {
					t.Fatalf("%s version = %d, want 1 (no duplicate apply)", name, rec.Version)
				}
				entries, err := os.ReadDir(filepath.Join(dir, "pipelines", "versions", name))
				if err != nil || len(entries) != 1 {
					t.Fatalf("%s version archives = %d (err %v), want 1", name, len(entries), err)
				}
			}
			if got := txParitySpecCount(d2); got != beforeSpec+len(names) {
				t.Fatalf("spec commits after retry = %d, want %d (exactly one apply)", got, beforeSpec+len(names))
			}
			if err := d2.txExists(tx); err == nil {
				t.Fatal("finished transaction directory still exists")
			}

			// Let the coordinator clear its holds before the temp dir is
			// removed (bounded; it has no heads to schedule).
			deadline := time.Now().Add(5 * time.Second)
			for time.Now().Before(deadline) {
				txHoldMu.Lock()
				held := false
				for _, name := range names {
					if txHold[name] {
						held = true
					}
				}
				txHoldMu.Unlock()
				if !held {
					break
				}
				time.Sleep(10 * time.Millisecond)
			}
		})
	}
}
