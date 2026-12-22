package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"sandman/client"
	"sandman/internal/store"
)

// newTriggerTestDaemon builds a trigger daemon over a fresh state directory.
func newTriggerTestDaemon(t *testing.T) (*daemon, *store.Store, string) {
	t.Helper()
	dir := t.TempDir()
	st := store.New(dir)
	return &daemon{state: dir, store: st, name: "test"}, st, dir
}

// commitTriggerTestRevision creates and finishes one source revision.
func commitTriggerTestRevision(t *testing.T, st *store.Store, repo, branch string, write func(id string), deletes ...string) client.Commit {
	t.Helper()
	cm, err := st.StartCommit(repo, branch, "")
	if err != nil {
		t.Fatalf("start %s@%s: %v", repo, branch, err)
	}
	if write != nil {
		write(cm.ID)
	}
	for _, p := range deletes {
		if err := st.DeleteFile(cm.ID, p); err != nil {
			t.Fatalf("delete %s: %v", p, err)
		}
	}
	fin, err := st.FinishCommit(cm.ID, "", false)
	if err != nil {
		t.Fatalf("finish %s@%s: %v", repo, branch, err)
	}
	return fin
}

func writeTriggerTestFile(t *testing.T, st *store.Store, id, path, content string) {
	t.Helper()
	if err := st.OverwriteFile(id, path, []byte(content)); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func readTriggerTestFile(t *testing.T, st *store.Store, commit, path string) string {
	t.Helper()
	b, err := st.GetFile(commit, path)
	if err != nil {
		t.Fatalf("read %s at %s: %v", path, commit, err)
	}
	return string(b)
}

// seedTriggerPending writes one pending delivery and the matching ledger state,
// simulating a process that died between two durable writes.
func seedTriggerPending(t *testing.T, d *daemon, rec triggerDelivery, accum int64, debited bool) {
	t.Helper()
	if err := d.saveTriggerDelivery(rec); err != nil {
		t.Fatalf("save pending delivery: %v", err)
	}
	st := triggerLedgerState{Accum: accum}
	if debited {
		st.Debits = []string{rec.ID}
	}
	if err := d.saveTriggerLedger(rec.Pipeline, rec.Position, st); err != nil {
		t.Fatalf("save ledger: %v", err)
	}
}

func triggerDeliveryRecord(pipeline string, pos int, repo, source string, threshold int64) triggerDelivery {
	return triggerDelivery{
		ID:        "trigger-" + pipeline + "-0",
		Pipeline:  pipeline,
		Position:  pos,
		InputKey:  triggerBranch(pipeline, pos),
		Repo:      repo,
		Branch:    triggerBranch(pipeline, pos),
		Source:    source,
		Threshold: threshold,
	}
}

// TestTriggerDurabilityMultipleUnitsAndSnapshotSemantics fires multiple
// threshold units out of one oversized source commit, then verifies the
// following firing's snapshot reflects deletions, replacements, and
// nested paths — with no pending records left behind.
func TestTriggerDurabilityMultipleUnitsAndSnapshotSemantics(t *testing.T) {
	d, st, _ := newTriggerTestDaemon(t)
	in := client.Input{Repo: "acc", Branch: "master", Trigger: &client.Trigger{SizeBytes: 10}}
	key := triggerBranch("pipe", 0)

	first := commitTriggerTestRevision(t, st, "src", "master", func(id string) {
		writeTriggerTestFile(t, st, id, "nested/deep/a.txt", "0123456789")
		writeTriggerTestFile(t, st, id, "top.txt", "0123456789")
		writeTriggerTestFile(t, st, id, "replace.txt", "abcde")
	})
	if err := d.fireTrigger("pipe", 0, in, first); err != nil {
		t.Fatalf("first firing: %v", err)
	}
	if got := d.loadTriggerAccum("pipe", 0); got != 5 {
		t.Fatalf("ledger after 25 bytes against a 10-byte threshold = %d, want 5", got)
	}
	chain := st.ChainFromHead("acc", key, "")
	if len(chain) != 2 {
		t.Fatalf("trigger commits for two threshold units = %d, want 2", len(chain))
	}
	if got := len(d.allTriggerDeliveries()); got != 0 {
		t.Fatalf("pending deliveries after successful firing = %d, want 0", got)
	}
	head, err := st.HeadCommitRec("acc", key)
	if err != nil {
		t.Fatalf("accumulation head: %v", err)
	}
	for p, want := range map[string]string{
		"nested/deep/a.txt": "0123456789",
		"top.txt":           "0123456789",
		"replace.txt":       "abcde",
	} {
		if got := readTriggerTestFile(t, st, head.ID, p); got != want {
			t.Fatalf("first snapshot %q = %q, want %q", p, got, want)
		}
	}

	// top.txt is deleted and replace.txt grows by five bytes, completing
	// the next threshold unit from the leftover five accumulated bytes.
	second := commitTriggerTestRevision(t, st, "src", "master", func(id string) {
		writeTriggerTestFile(t, st, id, "replace.txt", "abcdefghij")
	}, "top.txt")
	if err := d.fireTrigger("pipe", 0, in, second); err != nil {
		t.Fatalf("second firing: %v", err)
	}
	if got := d.loadTriggerAccum("pipe", 0); got != 0 {
		t.Fatalf("ledger after second firing = %d, want 0", got)
	}
	chain = st.ChainFromHead("acc", key, "")
	if len(chain) != 3 {
		t.Fatalf("trigger commits after second firing = %d, want 3", len(chain))
	}
	head, err = st.HeadCommitRec("acc", key)
	if err != nil {
		t.Fatalf("accumulation head after second firing: %v", err)
	}
	if got := readTriggerTestFile(t, st, head.ID, "replace.txt"); got != "abcdefghij" {
		t.Fatalf("replacement content = %q, want %q", got, "abcdefghij")
	}
	if got := readTriggerTestFile(t, st, head.ID, "nested/deep/a.txt"); got != "0123456789" {
		t.Fatalf("nested path after replacement = %q, want %q", got, "0123456789")
	}
	if _, err := st.GetFile(head.ID, "top.txt"); err == nil {
		t.Fatal("second snapshot still exposes source-deleted top.txt")
	}
	if got := len(d.allTriggerDeliveries()); got != 0 {
		t.Fatalf("pending deliveries after second firing = %d, want 0", got)
	}
}

// TestTriggerDurabilityCrashAfterDebitBeforePublish simulates a process
// dying after the ledger was debited and the pending record was written,
// but before the trigger commit was published. Reconciliation must retry
// the firing exactly once.
func TestTriggerDurabilityCrashAfterDebitBeforePublish(t *testing.T) {
	d, st, _ := newTriggerTestDaemon(t)
	src := commitTriggerTestRevision(t, st, "src", "master", func(id string) {
		writeTriggerTestFile(t, st, id, "data.txt", "0123456789")
	})
	rec := triggerDeliveryRecord("pipe", 0, "acc", src.ID, 10)
	seedTriggerPending(t, d, rec, 0, true)

	d.reconcileTriggerDeliveries()

	head, err := st.HeadCommitRec("acc", rec.Branch)
	if err != nil {
		t.Fatalf("reconciled accumulation head: %v", err)
	}
	if head.Description != triggerDeliveryDescription(rec.ID) {
		t.Fatalf("trigger commit description = %q, want %q", head.Description, triggerDeliveryDescription(rec.ID))
	}
	if got := readTriggerTestFile(t, st, head.ID, "data.txt"); got != "0123456789" {
		t.Fatalf("reconciled snapshot data.txt = %q", got)
	}
	if got := len(d.allTriggerDeliveries()); got != 0 {
		t.Fatalf("pending deliveries after reconciliation = %d, want 0", got)
	}
	lg := d.loadTriggerLedger(rec.Pipeline, rec.Position)
	if lg.Accum != 0 || len(lg.Debits) != 0 {
		t.Fatalf("ledger after reconciliation = %+v, want zero accum and no debits", lg)
	}

	// a second reconciliation must not publish a duplicate
	d.reconcileTriggerDeliveries()
	if again := st.HeadCommit("acc", rec.Branch); again != head.ID {
		t.Fatalf("second reconciliation published %s, want head %s unchanged", again, head.ID)
	}
}

// TestTriggerDurabilityCrashBeforeDebitPersisted simulates a crash after
// the pending record was written but before the ledger debit was stored.
// Recovery must apply the debit and then deliver, never double-debit.
func TestTriggerDurabilityCrashBeforeDebitPersisted(t *testing.T) {
	d, st, _ := newTriggerTestDaemon(t)
	src := commitTriggerTestRevision(t, st, "src", "master", func(id string) {
		writeTriggerTestFile(t, st, id, "data.txt", "0123456789")
	})
	rec := triggerDeliveryRecord("pipe", 0, "acc", src.ID, 10)
	seedTriggerPending(t, d, rec, 10, false)

	d.reconcileTriggerDeliveries()

	if head := st.HeadCommit("acc", rec.Branch); head == "" {
		t.Fatal("reconciliation did not deliver the pending unit")
	}
	lg := d.loadTriggerLedger(rec.Pipeline, rec.Position)
	if lg.Accum != 0 {
		t.Fatalf("ledger accum after recovery debit = %d, want 0", lg.Accum)
	}
	if len(lg.Debits) != 0 {
		t.Fatalf("ledger still debits a delivered record: %v", lg.Debits)
	}
}

// TestTriggerDurabilityCrashAfterPublishBeforeMark simulates a crash after
// the trigger commit finished but before its pending record was removed.
// Reconciliation must recognize the published commit by its recoverable
// description and mark it delivered without publishing again.
func TestTriggerDurabilityCrashAfterPublishBeforeMark(t *testing.T) {
	d, st, _ := newTriggerTestDaemon(t)
	src := commitTriggerTestRevision(t, st, "src", "master", func(id string) {
		writeTriggerTestFile(t, st, id, "data.txt", "0123456789")
	})
	rec := triggerDeliveryRecord("pipe", 0, "acc", src.ID, 10)
	seedTriggerPending(t, d, rec, 0, true)

	view, err := st.ResolveViewByID(src.ID)
	if err != nil {
		t.Fatalf("resolve source view: %v", err)
	}
	cm, err := st.StartCommit(rec.Repo, rec.Branch, triggerDeliveryDescription(rec.ID))
	if err != nil {
		t.Fatalf("start trigger commit: %v", err)
	}
	if err := st.PublishView(cm.ID, view); err != nil {
		t.Fatalf("publish trigger view: %v", err)
	}
	fin, err := st.FinishCommit(cm.ID, triggerDeliveryDescription(rec.ID), false)
	if err != nil {
		t.Fatalf("finish trigger commit: %v", err)
	}

	d.reconcileTriggerDeliveries()

	if head := st.HeadCommit("acc", rec.Branch); head != fin.ID {
		t.Fatalf("reconciliation published a second trigger commit (%s -> %s)", fin.ID, head)
	}
	if got := len(d.allTriggerDeliveries()); got != 0 {
		t.Fatalf("pending deliveries after marking published commit = %d, want 0", got)
	}
	lg := d.loadTriggerLedger(rec.Pipeline, rec.Position)
	if lg.Accum != 0 || len(lg.Debits) != 0 {
		t.Fatalf("ledger after marking published commit = %+v, want empty", lg)
	}
}

// TestTriggerDurabilityPublishedWithPrunedDebitMark covers the recovery
// window where the trigger commit finished and the ledger debit marker was
// pruned, but the pending record's removal did not happen. The record is
// delivered already and must be cleared without debiting another unit or
// publishing again.
func TestTriggerDurabilityPublishedWithPrunedDebitMark(t *testing.T) {
	d, st, _ := newTriggerTestDaemon(t)
	src := commitTriggerTestRevision(t, st, "src", "master", func(id string) {
		writeTriggerTestFile(t, st, id, "data.txt", "0123456789")
	})
	rec := triggerDeliveryRecord("pipe", 0, "acc", src.ID, 10)
	seedTriggerPending(t, d, rec, 0, false)

	view, err := st.ResolveViewByID(src.ID)
	if err != nil {
		t.Fatalf("resolve source view: %v", err)
	}
	fin, err := func() (client.Commit, error) {
		cm, err := st.StartCommit(rec.Repo, rec.Branch, triggerDeliveryDescription(rec.ID))
		if err != nil {
			return client.Commit{}, err
		}
		if err := st.PublishView(cm.ID, view); err != nil {
			return client.Commit{}, err
		}
		return st.FinishCommit(cm.ID, triggerDeliveryDescription(rec.ID), false)
	}()
	if err != nil {
		t.Fatalf("publish trigger commit: %v", err)
	}

	d.reconcileTriggerDeliveries()

	if head := st.HeadCommit("acc", rec.Branch); head != fin.ID {
		t.Fatalf("reconciliation republished (%s -> %s)", fin.ID, head)
	}
	if got := len(d.allTriggerDeliveries()); got != 0 {
		t.Fatalf("pending deliveries after clearing published record = %d, want 0", got)
	}
	if got := d.loadTriggerAccum("pipe", 0); got != 0 {
		t.Fatalf("ledger accum after clearing published record = %d, want 0", got)
	}
}

// TestTriggerDurabilityFailedDeliveryRetainsPending pins the failure path:
// a publication failure restores the threshold unit to the ledger and
// keeps the pending record, and a later retry through the same trigger
// delivers exactly one commit.
func TestTriggerDurabilityFailedDeliveryRetainsPending(t *testing.T) {
	d, st, _ := newTriggerTestDaemon(t)
	src := commitTriggerTestRevision(t, st, "src", "master", func(id string) {
		writeTriggerTestFile(t, st, id, "data.txt", "0123456789")
	})
	in := client.Input{Repo: "bad/repo", Branch: "master", Trigger: &client.Trigger{SizeBytes: 10}}

	err := d.fireTrigger("pipe", 0, in, src)
	if err == nil || !errors.Is(err, errTriggerCommit) {
		t.Fatalf("fireTrigger into an unusable repo = %v, want errTriggerCommit", err)
	}
	if got := d.loadTriggerAccum("pipe", 0); got != 10 {
		t.Fatalf("ledger after failed delivery = %d, want the restored unit 10", got)
	}
	if got := len(d.allTriggerDeliveries()); got != 1 {
		t.Fatalf("pending deliveries after failed delivery = %d, want 1", got)
	}

	in.Repo = "acc"
	if err := d.fireTrigger("pipe", 0, in, src); err != nil {
		t.Fatalf("retry after failed delivery: %v", err)
	}
	if got := d.loadTriggerAccum("pipe", 0); got != 0 {
		t.Fatalf("ledger after retry = %d, want 0", got)
	}
	if got := len(d.allTriggerDeliveries()); got != 0 {
		t.Fatalf("pending deliveries after retry = %d, want 0", got)
	}
	head, err := st.HeadCommitRec("acc", triggerBranch("pipe", 0))
	if err != nil {
		t.Fatalf("accumulation head after retry: %v", err)
	}
	if head.ParentID != "" {
		t.Fatalf("retry double-fired: head parent = %q", head.ParentID)
	}
	if got := readTriggerTestFile(t, st, head.ID, "data.txt"); got != "0123456789" {
		t.Fatalf("retried snapshot data.txt = %q", got)
	}
}

// TestTriggerDurabilityWriteFailureDoesNotDebit pins the journal's write
// failure behavior: when the state directory cannot hold the pending
// record or ledger, the firing reports an error and leaves no debit or
// pending record behind.
func TestTriggerDurabilityWriteFailureDoesNotDebit(t *testing.T) {
	d, st, dir := newTriggerTestDaemon(t)
	src := commitTriggerTestRevision(t, st, "src", "master", func(id string) {
		writeTriggerTestFile(t, st, id, "data.txt", "0123456789")
	})
	// A regular file where the triggers directory belongs makes every
	// durable write in this path fail.
	if err := os.WriteFile(filepath.Join(dir, "triggers"), []byte("not a directory"), 0o644); err != nil {
		t.Fatal(err)
	}
	in := client.Input{Repo: "acc", Branch: "master", Trigger: &client.Trigger{SizeBytes: 10}}
	err := d.fireTrigger("pipe", 0, in, src)
	if err == nil {
		t.Fatal("fireTrigger with an unwritable trigger state directory returned nil")
	}
	if got := d.loadTriggerAccum("pipe", 0); got != 0 {
		t.Fatalf("ledger after write failure = %d, want 0", got)
	}
	if got := len(d.allTriggerDeliveries()); got != 0 {
		t.Fatalf("pending deliveries after write failure = %d, want 0", got)
	}
	if head := st.HeadCommit("acc", triggerBranch("pipe", 0)); head != "" {
		t.Fatalf("write failure published trigger commit %s", head)
	}

	// The pending writer itself must report the failure, not silently
	// claim a durable record.
	rec := triggerDeliveryRecord("pipe", 0, "acc", src.ID, 10)
	if err := d.saveTriggerDelivery(rec); err == nil {
		t.Fatal("saveTriggerDelivery with an unwritable state directory returned nil")
	}
}

// TestTriggerDurabilityClearRemovesPending pins deletion cleanup: a
// pipeline's pending delivery journal goes with its own ledger and never
// with another pipeline's whose name shares the prefix.
func TestTriggerDurabilityClearRemovesPending(t *testing.T) {
	d, _, dir := newTriggerTestDaemon(t)
	trig := filepath.Join(dir, "triggers")
	if err := os.MkdirAll(trig, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{
		"foo-0.pending.aaaa.json",
		"foo-bar-0.pending.bbbb.json",
		"foo-0.json",
	} {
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
	if len(got) != 1 || got[0] != "foo-bar-0.pending.bbbb.json" {
		t.Fatalf("after foo cleanup: %v, want only foo-bar's pending journal", got)
	}
}
