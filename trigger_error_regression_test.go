package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"sandman/client"
	"sandman/internal/store"
)

// triggerErrCommit creates and finishes one source revision carrying files.
func triggerErrCommit(t *testing.T, st *store.Store, repo, branch string, files map[string]string) client.Commit {
	t.Helper()
	cm, err := st.StartCommit(repo, branch, "")
	if err != nil {
		t.Fatalf("start commit: %v", err)
	}
	for p, content := range files {
		if err := st.OverwriteFile(cm.ID, p, []byte(content)); err != nil {
			t.Fatalf("write %s: %v", p, err)
		}
	}
	fin, err := st.FinishCommit(cm.ID, "", false)
	if err != nil {
		t.Fatalf("finish commit: %v", err)
	}
	return fin
}

// TestTriggerFireOnceMissingSourceIsObservable pins that an unresolvable
// source revision is a distinguished error, not a silent skip: the firing
// must not claim to have delivered a trigger revision.
func TestTriggerFireOnceMissingSourceIsObservable(t *testing.T) {
	dir := t.TempDir()
	st := store.New(dir)
	d := &daemon{state: dir, store: st, name: "test"}
	in := client.Input{Repo: "src", Branch: "master"}

	err := d.fireOnce("pipe", "pipe-0", in, client.Commit{ID: "0123456789abcdef"})
	if err == nil {
		t.Fatal("fireOnce with a missing source commit returned nil")
	}
	if !errors.Is(err, errTriggerSource) {
		t.Fatalf("error = %v, want errors.Is(errTriggerSource)", err)
	}
	if errors.Is(err, errTriggerCommit) {
		t.Fatalf("error = %v, also classified as a publication failure", err)
	}
	if head := st.HeadCommit("src", "pipe-0"); head != "" {
		t.Fatalf("accumulation branch head = %q after a failed firing, want none", head)
	}
}

// TestTriggerFireOncePublishFailureIsObservable injects a publication
// failure into the source view (a path PublishView rejects) and pins that
// fireOnce reports it as a publication error and abandons the revision.
func TestTriggerFireOncePublishFailureIsObservable(t *testing.T) {
	dir := t.TempDir()
	st := store.New(dir)
	d := &daemon{state: dir, store: st, name: "test"}
	in := client.Input{Repo: "acc", Branch: "master"}

	src := triggerErrCommit(t, st, "src", "master", map[string]string{"keep.txt": "data"})
	// Corrupt the finished revision's recorded path so the resolved view
	// carries a path PublishView refuses; the source still resolves.
	path := st.CommitPath("src", src.ID)
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read source commit: %v", err)
	}
	if !strings.Contains(string(b), `"path":"keep.txt"`) {
		t.Fatalf("source commit lacks the injected path: %s", b)
	}
	b = []byte(strings.ReplaceAll(string(b), `"path":"keep.txt"`, `"path":"../escape.txt"`))
	if err := os.WriteFile(path, b, 0o644); err != nil {
		t.Fatalf("inject bad path: %v", err)
	}

	err = d.fireOnce("pipe", "pipe-0", in, src)
	if err == nil {
		t.Fatal("fireOnce with a rejected publication returned nil")
	}
	if !errors.Is(err, errTriggerCommit) {
		t.Fatalf("error = %v, want errors.Is(errTriggerCommit)", err)
	}
	if errors.Is(err, errTriggerSource) {
		t.Fatalf("error = %v, also classified as a source failure", err)
	}
	if head := st.HeadCommit("acc", "pipe-0"); head != "" {
		t.Fatalf("accumulation branch head = %q after a rejected publication, want none (the commit must be abandoned)", head)
	}
}

// TestTriggerFireTriggerMissingSourceIsObservable pins the accumulation
// side: an unresolvable source commit fails the firing before any ledger
// change, instead of silently accumulating zero bytes.
func TestTriggerFireTriggerMissingSourceIsObservable(t *testing.T) {
	dir := t.TempDir()
	st := store.New(dir)
	d := &daemon{state: dir, store: st, name: "test"}
	in := client.Input{Repo: "src", Branch: "master", Trigger: &client.Trigger{SizeBytes: 10}}

	err := d.fireTrigger("pipe", 0, in, client.Commit{ID: "0123456789abcdef"})
	if !errors.Is(err, errTriggerSource) {
		t.Fatalf("fireTrigger error = %v, want errors.Is(errTriggerSource)", err)
	}
	if got := d.loadTriggerAccum("pipe", 0); got != 0 {
		t.Fatalf("ledger after an unresolvable source = %d, want 0", got)
	}
	if seen := d.loadTriggerSeen("pipe", 0); len(seen) != 0 {
		t.Fatalf("replay guard after an unresolvable source = %v, want empty", seen)
	}
	if head := st.HeadCommit("src", "pipe-0"); head != "" {
		t.Fatalf("accumulation branch head = %q after a failed firing, want none", head)
	}
}

// TestTriggerFireTriggerFailureRetainsLedgerAndRetriesSafely pins the
// ledger arithmetic across a failed delivery: the debited threshold unit
// returns to the ledger (not counted as delivered), retrying the same
// source revision delivers exactly one trigger commit, and replaying it
// again neither re-adds its delta nor fires a second time.
func TestTriggerFireTriggerFailureRetainsLedgerAndRetriesSafely(t *testing.T) {
	dir := t.TempDir()
	st := store.New(dir)
	d := &daemon{state: dir, store: st, name: "test"}
	// 10 newly committed bytes cross the 10-byte threshold exactly once
	src := triggerErrCommit(t, st, "src", "master", map[string]string{"data.txt": "0123456789"})
	in := client.Input{Repo: "bad/repo", Branch: "master", Trigger: &client.Trigger{SizeBytes: 10}}

	err := d.fireTrigger("pipe", 0, in, src)
	if err == nil {
		t.Fatal("fireTrigger with an unusable trigger repo returned nil")
	}
	if !errors.Is(err, errTriggerCommit) {
		t.Fatalf("error = %v, want errors.Is(errTriggerCommit)", err)
	}
	if got := d.loadTriggerAccum("pipe", 0); got != 10 {
		t.Fatalf("ledger after failed delivery = %d, want 10 (the unit is not delivered)", got)
	}
	if head := st.HeadCommit("acc", "pipe-0"); head != "" {
		t.Fatalf("accumulation branch head = %q after failed delivery, want none", head)
	}

	// retry the same source revision against a usable trigger repo: its
	// delta is already counted, so the restored unit fires exactly once
	in.Repo = "acc"
	if err := d.fireTrigger("pipe", 0, in, src); err != nil {
		t.Fatalf("retry after failed delivery: %v", err)
	}
	if got := d.loadTriggerAccum("pipe", 0); got != 0 {
		t.Fatalf("ledger after retry = %d, want 0", got)
	}
	head, err := st.HeadCommitRec("acc", "pipe-0")
	if err != nil {
		t.Fatalf("accumulation head after retry: %v", err)
	}
	if head.ParentID != "" {
		t.Fatalf("accumulation head parent = %q, want none (retry double-fired)", head.ParentID)
	}
	if b, err := st.GetFile(head.ID, "data.txt"); err != nil || string(b) != "0123456789" {
		t.Fatalf("delivered data.txt = %q, %v; want %q", b, err, "0123456789")
	}

	// a further replay of the same commit must not add its delta again or
	// create another trigger commit
	if err := d.fireTrigger("pipe", 0, in, src); err != nil {
		t.Fatalf("replay after delivery: %v", err)
	}
	if got := d.loadTriggerAccum("pipe", 0); got != 0 {
		t.Fatalf("ledger after replay = %d, want 0", got)
	}
	head2, err := st.HeadCommitRec("acc", "pipe-0")
	if err != nil {
		t.Fatalf("accumulation head after replay: %v", err)
	}
	if head2.ID != head.ID {
		t.Fatalf("replay created another trigger commit (%s -> %s)", head.ID, head2.ID)
	}
}

// TestClearTriggerLedgersRemovesReplayGuard pins the cleanup's handling of
// the replay-guard sidecar: it goes with its own pipeline's ledger and
// never with another pipeline's whose name shares the prefix.
func TestClearTriggerLedgersRemovesReplayGuard(t *testing.T) {
	dir := t.TempDir()
	d := &daemon{state: dir}
	trig := filepath.Join(dir, "triggers")
	if err := os.MkdirAll(trig, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"foo-0.json", "foo-0.seen.json", "foo-bar-0.seen.json"} {
		if err := os.WriteFile(filepath.Join(trig, n), []byte("[]"), 0o644); err != nil {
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
	if len(got) != 1 || got[0] != "foo-bar-0.seen.json" {
		t.Fatalf("after foo cleanup: %v, want [foo-bar-0.seen.json]", got)
	}
}
