package main

// Two daemons in one process must never share control-plane runtime state:
// indexes, duplicate suppression, delivery claims, crash-injection seams,
// standby counters, transaction holds, and trigger ledgers are all owned by
// one daemon instance. This test runs one instance's operations and checks
// the sibling observes none of them.

import (
	"errors"
	"path/filepath"
	"testing"

	"sandman/client"
	"sandman/internal/store"
)

var errIsolationInjected = errors.New("isolation fault")

func newIsolationDaemon(t *testing.T, name string) *daemon {
	t.Helper()
	dir := t.TempDir()
	return &daemon{
		state:   dir,
		name:    name,
		store:   store.New(filepath.Join(dir, "store")),
		running: map[string]*runningJob{},
	}
}

func TestTwoDaemonsRuntimeStateIsolated(t *testing.T) {
	a := newIsolationDaemon(t, "iso-a")
	b := newIsolationDaemon(t, "iso-b")

	a.jobIndex().Put(client.Job{ID: "iso-job", State: "running"})
	if err := b.jobIndex().Ensure(); err != nil {
		t.Fatal(err)
	}
	if _, ok := b.jobIndex().Lookup("iso-job"); ok {
		t.Fatal("job leaked to sibling")
	}
	if a.jobGate("iso").Gate == b.jobGate("iso").Gate {
		t.Fatal("pipeline gates shared between daemons")
	}
	if a.provIndex().idx == b.provIndex().idx || a.uploadManager() == b.uploadManager() || a.backupScheduler() == b.backupScheduler() {
		t.Fatal("shared provenance, upload, or backup state")
	}
	a.setBackupCaptureHooks(backupCaptureHooks{beforeStore: func() {}})
	if b.backupCaptureHooks().beforeStore != nil {
		t.Fatal("backup capture hook leaked to sibling")
	}
	original := b.logConfig()
	a.configureLogs(func(cfg *logConfig) { cfg.MaxBackups = original.MaxBackups + 1 })
	if b.logConfig() != original {
		t.Fatal("log settings leaked to sibling")
	}

	// Fault seams: arming one daemon must not arm its sibling.
	a.runtime().publicationFault = func(string, client.Commit) error { return errIsolationInjected }
	a.runtime().transactionFault = func(string) error { return errIsolationInjected }
	a.runtime().promotionFault = func(string, client.PromotionRecord) error { return errIsolationInjected }
	a.runtime().backfillFault = func(string) error { return errIsolationInjected }
	if b.runtime().publicationFault != nil {
		t.Fatal("publication fault seam leaked to the sibling daemon")
	}
	if b.runtime().transactionFault != nil {
		t.Fatal("transaction fault seam leaked to the sibling daemon")
	}
	if b.runtime().promotionFault != nil {
		t.Fatal("promotion fault seam leaked to the sibling daemon")
	}
	if b.runtime().backfillFault != nil {
		t.Fatal("backfill fault seam leaked to the sibling daemon")
	}

	// Delivery claims: the same key may be held by each daemon, and each
	// daemon still refuses its own second claim.
	for _, key := range []string{"iso-delivery", "iso-trigger"} {
		claim := func(d *daemon, key string) bool {
			if key == "iso-delivery" {
				return d.claimCommitDelivery(key)
			}
			return d.claimTriggerDelivery(key)
		}
		if !claim(a, key) {
			t.Fatalf("daemon a could not claim %q", key)
		}
		if !claim(b, key) {
			t.Fatalf("daemon b's claim on %q was blocked by daemon a", key)
		}
		if claim(a, key) {
			t.Fatalf("daemon a re-claimed %q while it held the claim", key)
		}
	}
	a.releaseCommitDelivery("iso-delivery")
	if !a.claimCommitDelivery("iso-delivery") {
		t.Fatal("daemon a could not re-claim after releasing")
	}

	// Output/active indexes and the subscriber index are per-daemon
	// projections: observing a record on a must not suppress or dispatch
	// anything on b.
	a.observeOutputJob(&jobRec{ID: "iso-job-a", OutputCommit: "iso-out"})
	a.observeActiveJob(&jobRec{
		ID:           "iso-active-a",
		Pipeline:     "iso-pipe",
		State:        stateRunning,
		InputCommits: []string{"iso-input"},
	})
	a.observePipelineSubscriptions(&pipelineRec{
		Pipeline: client.Pipeline{
			Name:  "iso-pipe",
			Input: &client.Input{Repo: "iso-repo", Branch: "master", Glob: "/*"},
		},
		State: stateRunning,
	})

	if _, ok := a.outputJobs().Smallest("iso-out"); !ok {
		t.Fatal("daemon a lost its own output index entry")
	}
	if _, ok := b.outputJobs().Smallest("iso-out"); ok {
		t.Fatal("daemon b observed daemon a's output index entry")
	}
	if !a.hasRunningJobWithInputs("iso-pipe", []client.Commit{{ID: "iso-input"}}) {
		t.Fatal("daemon a lost its own active-job entry")
	}
	if b.hasRunningJobWithInputs("iso-pipe", []client.Commit{{ID: "iso-input"}}) {
		t.Fatal("daemon b observed daemon a's active-job entry")
	}
	if got := b.subscribersFor("iso-repo", "master"); len(got) != 0 {
		t.Fatalf("daemon b observed daemon a's subscriber index: %v", got)
	}

	// Trigger ledgers are independent per daemon (state directory), so the
	// same pipeline/position can hold different accumulated bytes.
	if err := a.saveTriggerLedger("iso-pipe", 0, triggerLedgerState{Accum: 10}); err != nil {
		t.Fatalf("save daemon a ledger: %v", err)
	}
	if err := b.saveTriggerLedger("iso-pipe", 0, triggerLedgerState{Accum: 99}); err != nil {
		t.Fatalf("save daemon b ledger: %v", err)
	}
	if got := a.loadTriggerLedger("iso-pipe", 0).Accum; got != 10 {
		t.Fatalf("daemon a ledger accum = %d, want 10", got)
	}
	if got := b.loadTriggerLedger("iso-pipe", 0).Accum; got != 99 {
		t.Fatalf("daemon b ledger accum = %d, want 99", got)
	}
}
