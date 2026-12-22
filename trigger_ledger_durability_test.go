package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"sandman/client"
	"sandman/internal/store"
)

var errTriggerLedgerCrash = errors.New("injected trigger crash")

func restartTriggerLedger(dir string) (*daemon, *store.Store) {
	st := store.New(dir)
	return &daemon{state: dir, store: st, name: "test-restart"}, st
}

func failTriggerAt(step string, occurrence int) func(string) error {
	count := 0
	return func(got string) error {
		if got != step {
			return nil
		}
		count++
		if occurrence <= 0 || count == occurrence {
			return errTriggerLedgerCrash
		}
		return nil
	}
}

func triggerSources(t *testing.T, st *store.Store, n int) []client.Commit {
	t.Helper()
	out := make([]client.Commit, 0, n)
	for i := range n {
		p := fmt.Sprintf("f-%03d.txt", i)
		cm := commitTriggerTestRevision(t, st, "src", "master", func(id string) {
			writeTriggerTestFile(t, st, id, p, "x")
		})
		out = append(out, cm)
	}
	return out
}

// TestTriggerLedgerReplayAfterManyRevisions is the audit regression: 65
// one-byte revisions against a 100-byte threshold accumulate 65 bytes, and
// replaying the first revision after more than the old 64-entry window must
// not count it again.
func TestTriggerLedgerReplayAfterManyRevisions(t *testing.T) {
	d, st, _ := newTriggerTestDaemon(t)
	in := client.Input{Repo: "acc", Branch: "master", Trigger: &client.Trigger{SizeBytes: 100}}
	var first client.Commit
	for i := range 65 {
		p := fmt.Sprintf("r-%03d.txt", i)
		cm := commitTriggerTestRevision(t, st, "src", "master", func(id string) {
			writeTriggerTestFile(t, st, id, p, "x")
		})
		if i == 0 {
			first = cm
		}
		if err := d.fireTrigger("pipe", 0, in, cm); err != nil {
			t.Fatalf("fire revision %d: %v", i, err)
		}
	}
	if got := d.loadTriggerAccum("pipe", 0); got != 65 {
		t.Fatalf("accum after 65 one-byte revisions = %d, want 65", got)
	}
	if got := len(d.loadTriggerSeen("pipe", 0)); got != 65 {
		t.Fatalf("processed entries = %d, want 65", got)
	}
	for replay := 0; replay < 2; replay++ {
		if err := d.fireTrigger("pipe", 0, in, first); err != nil {
			t.Fatalf("replay %d of first revision: %v", replay, err)
		}
	}
	if got := d.loadTriggerAccum("pipe", 0); got != 65 {
		t.Fatalf("accum after replaying first revision = %d, want 65 (not 66)", got)
	}

	next := commitTriggerTestRevision(t, st, "src", "master", func(id string) {
		writeTriggerTestFile(t, st, id, "after.txt", "x")
	})
	if err := d.fireTrigger("pipe", 0, in, next); err != nil {
		t.Fatalf("fire after replay: %v", err)
	}
	if got := d.loadTriggerAccum("pipe", 0); got != 66 {
		t.Fatalf("accum after new revision = %d, want 66", got)
	}
}

// TestTriggerLedgerRecoveryBacklogOver64 replays a recovery backlog larger
// than the old replay window: pending deliveries journaled before a crash
// (with their units still in Accum and no debit markers) are debited and
// delivered exactly once, and replaying an old source revision afterwards
// adds nothing.
func TestTriggerLedgerRecoveryBacklogOver64(t *testing.T) {
	d, st, _ := newTriggerTestDaemon(t)
	sources := triggerSources(t, st, 70)
	in := client.Input{Repo: "acc", Branch: "master", Trigger: &client.Trigger{SizeBytes: 1}}
	key := triggerBranch("pipe", 0)

	st0 := triggerLedgerState{Accum: 70}
	for i, src := range sources {
		triggerProcessedAdd(&st0, src.Repo, src.Branch, src.ID)
		rec := triggerDelivery{
			ID:             fmt.Sprintf("backlog-%03d", i),
			Pipeline:       "pipe",
			Position:       0,
			InputKey:       key,
			Repo:           "acc",
			Branch:         key,
			Source:         src.ID,
			SourceBranch:   "master",
			SourceDelivery: triggerSourceDeliveryKey(src.Repo, src.Branch, src.ID),
			Threshold:      1,
			Ordinal:        i,
		}
		if err := d.saveTriggerDelivery(rec); err != nil {
			t.Fatalf("save pending %d: %v", i, err)
		}
	}
	if err := d.saveTriggerLedger("pipe", 0, st0); err != nil {
		t.Fatalf("save backlog ledger: %v", err)
	}

	d.reconcileTriggerDeliveries()
	chain := st.ChainFromHead("acc", key, "")
	if len(chain) != 70 {
		t.Fatalf("recovered trigger commits = %d, want 70", len(chain))
	}
	if got := len(d.allTriggerDeliveries()); got != 0 {
		t.Fatalf("pending deliveries after recovery = %d, want 0", got)
	}
	lg := d.loadTriggerLedger("pipe", 0)
	if lg.Accum != 0 || len(lg.Debits) != 0 {
		t.Fatalf("ledger after recovery = %+v, want zero accum and no debits", lg)
	}
	if len(lg.Processed) != 70 {
		t.Fatalf("processed entries after recovery = %d, want 70", len(lg.Processed))
	}

	d.reconcileTriggerDeliveries()
	if again := len(st.ChainFromHead("acc", key, "")); again != 70 {
		t.Fatalf("second recovery produced %d trigger commits, want 70", again)
	}
	if err := d.fireTrigger("pipe", 0, in, sources[0]); err != nil {
		t.Fatalf("replay old source: %v", err)
	}
	if got := len(st.ChainFromHead("acc", key, "")); got != 70 {
		t.Fatalf("replay old source produced %d trigger commits, want 70", got)
	}
	if got := d.loadTriggerAccum("pipe", 0); got != 0 {
		t.Fatalf("accum after replay = %d, want 0", got)
	}
}

// TestTriggerLedgerFaultAtEveryStep stops a firing at each ledger/journal
// durability boundary, restarts over the same state, and verifies the two
// threshold units are delivered exactly once total. This includes partial
// pending-journal writes and both ledger transitions (accumulate+processed
// and debit).
func TestTriggerLedgerFaultAtEveryStep(t *testing.T) {
	cases := []struct {
		name       string
		step       string
		occurrence int
	}{
		{name: "ledger1-before-mkdir", step: triggerStepLedgerBeforeMkdir, occurrence: 1},
		{name: "ledger1-before-write", step: triggerStepLedgerBeforeWrite, occurrence: 1},
		{name: "ledger1-after-temp", step: triggerStepLedgerAfterTemp, occurrence: 1},
		{name: "ledger1-before-rename", step: triggerStepLedgerBeforeRename, occurrence: 1},
		{name: "ledger1-after-rename", step: triggerStepLedgerAfterRename, occurrence: 1},
		{name: "after-accumulate-ledger", step: triggerStepAfterAccumLedger, occurrence: 0},
		{name: "pending-before-write", step: triggerStepPendingBeforeWrite, occurrence: 0},
		{name: "pending-after-temp", step: triggerStepPendingAfterTemp, occurrence: 0},
		{name: "pending-before-rename", step: triggerStepPendingBeforeRename, occurrence: 0},
		{name: "pending-after-rename", step: triggerStepPendingAfterRename, occurrence: 0},
		{name: "pending-record", step: triggerStepAfterPendingRecord, occurrence: 0},
		{name: "ledger2-before-mkdir", step: triggerStepLedgerBeforeMkdir, occurrence: 2},
		{name: "ledger2-before-write", step: triggerStepLedgerBeforeWrite, occurrence: 2},
		{name: "ledger2-after-temp", step: triggerStepLedgerAfterTemp, occurrence: 2},
		{name: "ledger2-before-rename", step: triggerStepLedgerBeforeRename, occurrence: 2},
		{name: "ledger2-after-rename", step: triggerStepLedgerAfterRename, occurrence: 2},
		{name: "after-debit-ledger", step: triggerStepAfterDebitLedger, occurrence: 0},
		{name: "after-publish", step: triggerStepAfterPublish, occurrence: 0},
		{name: "after-complete-ledger", step: triggerStepAfterCompleteLedger, occurrence: 0},
		{name: "after-pending-remove", step: triggerStepAfterPendingRemove, occurrence: 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d, st, dir := newTriggerTestDaemon(t)
			src := commitTriggerTestRevision(t, st, "src", "master", func(id string) {
				writeTriggerTestFile(t, st, id, "data.txt", "01234567890123456789") // 20 bytes = 2 units
			})
			in := client.Input{Repo: "acc", Branch: "master", Trigger: &client.Trigger{SizeBytes: 10}}
			d.setTriggerFault(failTriggerAt(tc.step, tc.occurrence))
			err := d.fireTrigger("pipe", 0, in, src)
			d.setTriggerFault(nil)
			if err == nil {
				t.Fatalf("fireTrigger succeeded across injected boundary %s", tc.step)
			}

			d2, st2 := restartTriggerLedger(dir)
			t.Cleanup(func() { d2.setTriggerFault(nil) })
			d2.reconcileTriggerDeliveries()
			d2.reconcileTriggerDeliveries()
			if err := d2.fireTrigger("pipe", 0, in, src); err != nil {
				t.Fatalf("replay after restart: %v", err)
			}
			if err := d2.fireTrigger("pipe", 0, in, src); err != nil {
				t.Fatalf("second replay after restart: %v", err)
			}
			key := triggerBranch("pipe", 0)
			if got := len(st2.ChainFromHead("acc", key, "")); got != 2 {
				t.Fatalf("trigger commits after crash recovery = %d, want 2", got)
			}
			if got := len(d2.allTriggerDeliveries()); got != 0 {
				t.Fatalf("pending deliveries after recovery = %d, want 0", got)
			}
			lg := d2.loadTriggerLedger("pipe", 0)
			if lg.Accum != 0 || len(lg.Debits) != 0 {
				t.Fatalf("ledger after recovery = %+v, want zero accum and no debits", lg)
			}
		})
	}
}

// TestTriggerLedgerFaultAfterEnsureDebit stops recovery after the debit
// transition but before delivery. A restart must resume the pending unit
// without debiting it again.
func TestTriggerLedgerFaultAfterEnsureDebit(t *testing.T) {
	d, st, dir := newTriggerTestDaemon(t)
	src := commitTriggerTestRevision(t, st, "src", "master", func(id string) {
		writeTriggerTestFile(t, st, id, "data.txt", "0123456789")
	})
	rec := triggerDeliveryRecord("pipe", 0, "acc", src.ID, 10)
	if err := d.saveTriggerDelivery(rec); err != nil {
		t.Fatalf("save pending: %v", err)
	}
	st0 := triggerLedgerState{Accum: 10}
	triggerProcessedAdd(&st0, src.Repo, src.Branch, src.ID)
	if err := d.saveTriggerLedger("pipe", 0, st0); err != nil {
		t.Fatalf("save ledger: %v", err)
	}

	d.setTriggerFault(failTriggerAt(triggerStepAfterEnsureDebit, 0))
	d.reconcileTriggerDeliveries()
	d.setTriggerFault(nil)

	lg := d.loadTriggerLedger("pipe", 0)
	if lg.Accum != 0 || !triggerLedgerHasDebit(lg, rec.ID) {
		t.Fatalf("ledger after failed ensure = %+v, want debited unit", lg)
	}
	if head := st.HeadCommit("acc", rec.Branch); head != "" {
		t.Fatalf("delivery happened across ensure-debit fault: %s", head)
	}

	d2, st2 := restartTriggerLedger(dir)
	d2.reconcileTriggerDeliveries()
	if got := len(st2.ChainFromHead("acc", rec.Branch, "")); got != 1 {
		t.Fatalf("trigger commits after restart = %d, want 1", got)
	}
	if got := len(d2.allTriggerDeliveries()); got != 0 {
		t.Fatalf("pending deliveries after restart = %d, want 0", got)
	}
	lg = d2.loadTriggerLedger("pipe", 0)
	if lg.Accum != 0 || len(lg.Debits) != 0 {
		t.Fatalf("ledger after restart = %+v, want zero accum and no debits", lg)
	}
	in := client.Input{Repo: "acc", Branch: "master", Trigger: &client.Trigger{SizeBytes: 10}}
	if err := d2.fireTrigger("pipe", 0, in, src); err != nil {
		t.Fatalf("replay source: %v", err)
	}
	if got := len(st2.ChainFromHead("acc", rec.Branch, "")); got != 1 {
		t.Fatalf("replay source created %d trigger commits, want 1", got)
	}
}

// TestTriggerLedgerFaultAfterRestore stops a failed delivery after its
// restore transition. The unit must return once (not twice), and a restart
// with a fixed destination must deliver exactly one commit.
func TestTriggerLedgerFaultAfterRestore(t *testing.T) {
	d, st, dir := newTriggerTestDaemon(t)
	src := commitTriggerTestRevision(t, st, "src", "master", func(id string) {
		writeTriggerTestFile(t, st, id, "data.txt", "0123456789")
	})
	bad := client.Input{Repo: "bad/repo", Branch: "master", Trigger: &client.Trigger{SizeBytes: 10}}
	d.setTriggerFault(failTriggerAt(triggerStepAfterRestoreLedger, 0))
	err := d.fireTrigger("pipe", 0, bad, src)
	d.setTriggerFault(nil)
	if err == nil {
		t.Fatal("fireTrigger with restore fault returned nil")
	}
	if got := d.loadTriggerAccum("pipe", 0); got != 10 {
		t.Fatalf("accum after restore fault = %d, want 10", got)
	}
	if got := len(d.allTriggerDeliveries()); got != 1 {
		t.Fatalf("pending after restore fault = %d, want 1", got)
	}
	if head := st.HeadCommit("acc", triggerBranch("pipe", 0)); head != "" {
		t.Fatalf("failed delivery published %s", head)
	}

	d2, st2 := restartTriggerLedger(dir)
	good := bad
	good.Repo = "acc"
	if err := d2.fireTrigger("pipe", 0, good, src); err != nil {
		t.Fatalf("retry after restart: %v", err)
	}
	if got := len(st2.ChainFromHead("acc", triggerBranch("pipe", 0), "")); got != 1 {
		t.Fatalf("trigger commits after retry = %d, want 1", got)
	}
	if got := d2.loadTriggerAccum("pipe", 0); got != 0 {
		t.Fatalf("accum after retry = %d, want 0", got)
	}
	if got := len(d2.allTriggerDeliveries()); got != 0 {
		t.Fatalf("pending after retry = %d, want 0", got)
	}
	if err := d2.fireTrigger("pipe", 0, good, src); err != nil {
		t.Fatalf("replay after retry: %v", err)
	}
	if got := len(st2.ChainFromHead("acc", triggerBranch("pipe", 0), "")); got != 1 {
		t.Fatalf("replay after retry created %d trigger commits, want 1", got)
	}
}

// TestTriggerRestartBeforeAndAfterRetry covers both restart orders around a
// failed delivery retry: restarting before retry resumes the pending unit,
// and restarting after retry finds nothing to duplicate.
func TestTriggerRestartBeforeAndAfterRetry(t *testing.T) {
	t.Run("restart-before-retry", func(t *testing.T) {
		d, st, dir := newTriggerTestDaemon(t)
		src := commitTriggerTestRevision(t, st, "src", "master", func(id string) {
			writeTriggerTestFile(t, st, id, "data.txt", "0123456789")
		})
		bad := client.Input{Repo: "bad/repo", Branch: "master", Trigger: &client.Trigger{SizeBytes: 10}}
		if err := d.fireTrigger("pipe", 0, bad, src); err == nil {
			t.Fatal("expected failed delivery")
		}
		d2, st2 := restartTriggerLedger(dir)
		good := bad
		good.Repo = "acc"
		if err := d2.fireTrigger("pipe", 0, good, src); err != nil {
			t.Fatalf("retry after restart: %v", err)
		}
		if got := len(st2.ChainFromHead("acc", triggerBranch("pipe", 0), "")); got != 1 {
			t.Fatalf("trigger commits = %d, want 1", got)
		}
		if got := d2.loadTriggerAccum("pipe", 0); got != 0 {
			t.Fatalf("accum = %d, want 0", got)
		}
		d3, st3 := restartTriggerLedger(dir)
		d3.reconcileTriggerDeliveries()
		if got := len(st3.ChainFromHead("acc", triggerBranch("pipe", 0), "")); got != 1 {
			t.Fatalf("trigger commits after second restart = %d, want 1", got)
		}
	})
	t.Run("restart-after-retry", func(t *testing.T) {
		d, st, dir := newTriggerTestDaemon(t)
		src := commitTriggerTestRevision(t, st, "src", "master", func(id string) {
			writeTriggerTestFile(t, st, id, "data.txt", "0123456789")
		})
		in := client.Input{Repo: "bad/repo", Branch: "master", Trigger: &client.Trigger{SizeBytes: 10}}
		if err := d.fireTrigger("pipe", 0, in, src); err == nil {
			t.Fatal("expected failed delivery")
		}
		in.Repo = "acc"
		if err := d.fireTrigger("pipe", 0, in, src); err != nil {
			t.Fatalf("retry: %v", err)
		}
		d2, st2 := restartTriggerLedger(dir)
		d2.reconcileTriggerDeliveries()
		if got := len(st2.ChainFromHead("acc", triggerBranch("pipe", 0), "")); got != 1 {
			t.Fatalf("trigger commits after restart = %d, want 1", got)
		}
		if err := d2.fireTrigger("pipe", 0, in, src); err != nil {
			t.Fatalf("replay after restart: %v", err)
		}
		if got := len(st2.ChainFromHead("acc", triggerBranch("pipe", 0), "")); got != 1 {
			t.Fatalf("replay after restart produced %d trigger commits, want 1", got)
		}
	})
}

// TestTriggerLedgerWriteFailuresVisible pins that read-only state and a
// failed ledger rename surface errors and leave accounting unchanged.
func TestTriggerLedgerWriteFailuresVisible(t *testing.T) {
	t.Run("failed-rename", func(t *testing.T) {
		d, _, dir := newTriggerTestDaemon(t)
		trig := filepath.Join(dir, "triggers")
		if err := os.MkdirAll(trig, 0o755); err != nil {
			t.Fatal(err)
		}
		target := d.triggerLedgerPath("pipe", 0)
		if err := os.Mkdir(target, 0o755); err != nil {
			t.Fatal(err)
		}
		// non-empty directory makes rename fail even for a writable parent
		if err := os.WriteFile(filepath.Join(target, "keep"), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := d.saveTriggerLedger("pipe", 0, triggerLedgerState{Accum: 5}); err == nil {
			t.Fatal("saveTriggerLedger with a directory at its target returned nil")
		}
		rec := triggerDeliveryRecord("pipe", 1, "acc", "src", 10)
		pendingPath := d.triggerPendingPath(rec.Pipeline, rec.Position, rec.ID)
		if err := os.Mkdir(pendingPath, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(pendingPath, "keep"), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := d.saveTriggerDelivery(rec); err == nil {
			t.Fatal("saveTriggerDelivery with a directory at its target returned nil")
		}
	})
	t.Run("read-only-triggers-dir", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("root bypasses directory permissions")
		}
		d, st, dir := newTriggerTestDaemon(t)
		src := commitTriggerTestRevision(t, st, "src", "master", func(id string) {
			writeTriggerTestFile(t, st, id, "data.txt", "0123456789")
		})
		trig := filepath.Join(dir, "triggers")
		if err := os.MkdirAll(trig, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(trig, 0o555); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(trig, 0o755) })
		in := client.Input{Repo: "acc", Branch: "master", Trigger: &client.Trigger{SizeBytes: 10}}
		if err := d.fireTrigger("pipe", 0, in, src); err == nil {
			t.Fatal("fireTrigger with a read-only triggers directory returned nil")
		}
		if got := d.loadTriggerAccum("pipe", 0); got != 0 {
			t.Fatalf("ledger accum after write failure = %d, want 0", got)
		}
		if got := len(d.loadTriggerSeen("pipe", 0)); got != 0 {
			t.Fatalf("processed entries after write failure = %d, want 0", got)
		}
		if got := len(d.allTriggerDeliveries()); got != 0 {
			t.Fatalf("pending deliveries after write failure = %d, want 0", got)
		}
		if head := st.HeadCommit("acc", triggerBranch("pipe", 0)); head != "" {
			t.Fatalf("write failure published %s", head)
		}
	})
}

// TestTriggerLegacyLedgerMigration pins explicit migration of both legacy
// files: the bare byte-count ledger, the versionless object ledger, and the
// bounded `.seen.json` sidecar (which must be merged then removed).
func TestTriggerLegacyLedgerMigration(t *testing.T) {
	t.Run("bare-count-and-seen", func(t *testing.T) {
		d, st, dir := newTriggerTestDaemon(t)
		src := commitTriggerTestRevision(t, st, "src", "master", func(id string) {
			writeTriggerTestFile(t, st, id, "data.txt", "0123456789")
		})
		trig := filepath.Join(dir, "triggers")
		if err := os.MkdirAll(trig, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(d.triggerLedgerPath("pipe", 0), []byte("10"), 0o644); err != nil {
			t.Fatal(err)
		}
		seen, _ := json.Marshal([]string{src.ID})
		if err := os.WriteFile(d.triggerSeenPath("pipe", 0), seen, 0o644); err != nil {
			t.Fatal(err)
		}
		in := client.Input{Repo: "acc", Branch: "master", Trigger: &client.Trigger{SizeBytes: 10}}
		if err := d.fireTrigger("pipe", 0, in, src); err != nil {
			t.Fatalf("fire after legacy state: %v", err)
		}
		// The seen id was migrated, so the replay did not re-add the delta:
		// only one unit fired.
		if got := len(st.ChainFromHead("acc", triggerBranch("pipe", 0), "")); got != 1 {
			t.Fatalf("trigger commits after legacy replay = %d, want 1", got)
		}
		if _, err := os.Stat(d.triggerSeenPath("pipe", 0)); !os.IsNotExist(err) {
			t.Fatalf("legacy seen sidecar still exists (err=%v)", err)
		}
		b, err := os.ReadFile(d.triggerLedgerPath("pipe", 0))
		if err != nil {
			t.Fatal(err)
		}
		var raw triggerLedgerState
		if err := json.Unmarshal(b, &raw); err != nil {
			t.Fatalf("decode migrated ledger: %v", err)
		}
		if raw.Version != triggerLedgerVersion {
			t.Fatalf("migrated ledger version = %d, want %d", raw.Version, triggerLedgerVersion)
		}
		found := false
		for _, p := range raw.Processed {
			if p.CommitID == src.ID {
				found = true
			}
		}
		if !found {
			t.Fatalf("migrated ledger processed = %+v, want legacy commit %s", raw.Processed, src.ID)
		}
		if err := d.fireTrigger("pipe", 0, in, src); err != nil {
			t.Fatalf("replay after migration: %v", err)
		}
		if got := len(st.ChainFromHead("acc", triggerBranch("pipe", 0), "")); got != 1 {
			t.Fatalf("replay after migration produced %d commits, want 1", got)
		}
	})
	t.Run("versionless-object", func(t *testing.T) {
		d, st, dir := newTriggerTestDaemon(t)
		src := commitTriggerTestRevision(t, st, "src", "master", func(id string) {
			writeTriggerTestFile(t, st, id, "data.txt", "0123456789")
		})
		rec := triggerDeliveryRecord("pipe", 0, "acc", src.ID, 10)
		if err := d.saveTriggerDelivery(rec); err != nil {
			t.Fatalf("save pending: %v", err)
		}
		trig := filepath.Join(dir, "triggers")
		if err := os.MkdirAll(trig, 0o755); err != nil {
			t.Fatal(err)
		}
		legacy := fmt.Sprintf(`{"accum":0,"debits":[%q]}`, rec.ID)
		if err := os.WriteFile(d.triggerLedgerPath("pipe", 0), []byte(legacy), 0o644); err != nil {
			t.Fatal(err)
		}
		d.reconcileTriggerDeliveries()
		if got := len(st.ChainFromHead("acc", rec.Branch, "")); got != 1 {
			t.Fatalf("trigger commits after versionless migration = %d, want 1", got)
		}
		b, err := os.ReadFile(d.triggerLedgerPath("pipe", 0))
		if err != nil {
			t.Fatal(err)
		}
		var raw triggerLedgerState
		if err := json.Unmarshal(b, &raw); err != nil {
			t.Fatalf("decode migrated ledger: %v", err)
		}
		if raw.Version != triggerLedgerVersion {
			t.Fatalf("migrated ledger version = %d, want %d", raw.Version, triggerLedgerVersion)
		}
		if raw.Accum != 0 || len(raw.Debits) != 0 {
			t.Fatalf("migrated ledger after delivery = %+v, want zero accum/debits", raw)
		}
	})
}

// TestTriggerLedgerCompactionRetainsUnresolved pins safe compaction: once
// the processed set exceeds the floor, acknowledged (delivered,
// non-pending) source deliveries may be pruned, while unresolved and
// pending-referenced source ids keep their replay protection. Orphan
// debit markers are pruned and live ones retained.
func TestTriggerLedgerCompactionRetainsUnresolved(t *testing.T) {
	d, _, _ := newTriggerTestDaemon(t)
	key := triggerBranch("pipe", 0)

	unresolvedKey := publicationKey("src", "master", "unresolved")
	pendingKey := publicationKey("src", "master", "pending-src")
	st := triggerLedgerState{}
	st.Processed = append(st.Processed,
		triggerProcessed{Delivery: unresolvedKey, CommitID: "unresolved"},
		triggerProcessed{Delivery: pendingKey, CommitID: "pending-src"},
	)
	if err := d.saveCommitDelivery(commitDelivery{
		Key: pendingKey, CommitID: "pending-src", Repo: "src", Branch: "master",
		Notify: true, State: deliveryDelivered,
	}); err != nil {
		t.Fatalf("save pending-connected delivery: %v", err)
	}
	rec := triggerDelivery{
		ID: "pending-unit", Pipeline: "pipe", Position: 0, InputKey: key,
		Repo: "acc", Branch: key, Source: "pending-src",
		SourceDelivery: pendingKey, Threshold: 10,
	}
	if err := d.saveTriggerDelivery(rec); err != nil {
		t.Fatalf("save pending unit: %v", err)
	}
	st.Debits = []string{rec.ID, "orphan-debit"}

	const acked = 1200
	for i := range acked {
		commitID := fmt.Sprintf("acked-%04d", i)
		dk := publicationKey("src", "master", commitID)
		if err := d.saveCommitDelivery(commitDelivery{
			Key: dk, CommitID: commitID, Repo: "src", Branch: "master",
			Notify: true, State: deliveryDelivered,
		}); err != nil {
			t.Fatalf("save delivered record %d: %v", i, err)
		}
		st.Processed = append(st.Processed, triggerProcessed{Delivery: dk, CommitID: commitID})
	}
	st.Processed = append(st.Processed, triggerProcessed{Delivery: pendingKey, CommitID: "pending-src"})

	d.compactTriggerLedger(&st, "pipe", 0)
	if len(st.Processed) > triggerProcessedCompactionFloor+1 {
		t.Fatalf("processed entries after compaction = %d, want <= %d", len(st.Processed), triggerProcessedCompactionFloor+1)
	}
	var hasUnresolved, hasPending bool
	for _, p := range st.Processed {
		if p.Delivery == unresolvedKey {
			hasUnresolved = true
		}
		if p.Delivery == pendingKey {
			hasPending = true
		}
	}
	if !hasUnresolved {
		t.Fatal("compaction dropped unresolved (unacknowledged) replay protection")
	}
	if !hasPending {
		t.Fatal("compaction dropped pending-referenced replay protection")
	}
	if !st.processedHas("src", "master", "unresolved") {
		t.Fatal("unresolved commit no longer recognized as processed")
	}
	if len(st.Debits) != 1 || st.Debits[0] != rec.ID {
		t.Fatalf("debits after compaction = %v, want only live %q", st.Debits, rec.ID)
	}
}

// TestTriggerCleanupNamingAllArtifacts pins deletion cleanup across every
// trigger artifact name: ledger, crash-leftover tmp, legacy seen sidecar,
// and pending journal (with tmp), without touching a prefix-sharing pipeline.
func TestTriggerCleanupNamingAllArtifacts(t *testing.T) {
	dir := t.TempDir()
	d := &daemon{state: dir}
	trig := filepath.Join(dir, "triggers")
	if err := os.MkdirAll(trig, 0o755); err != nil {
		t.Fatal(err)
	}
	names := []string{
		"foo-0.json",
		"foo-0.json.tmp",
		"foo-0.seen.json",
		"foo-0.pending.aaaa.json",
		"foo-0.pending.aaaa.json.tmp",
		"foo-bar-0.json",
		"foo-bar-0.seen.json",
		"foo-bar-0.pending.bbbb.json",
	}
	for _, n := range names {
		if err := os.WriteFile(filepath.Join(trig, n), []byte("{}"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	d.clearTriggerLedgers("foo")
	entries, err := os.ReadDir(trig)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range entries {
		got = append(got, e.Name())
	}
	want := []string{"foo-bar-0.json", "foo-bar-0.pending.bbbb.json", "foo-bar-0.seen.json"}
	if len(got) != len(want) {
		t.Fatalf("after foo cleanup: %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("after foo cleanup: %v, want %v", got, want)
		}
	}
}
