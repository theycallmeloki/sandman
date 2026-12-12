package main

// The trigger's duplicate guard is backed by an in-memory active-job index
// keyed by pipeline + exact input set. These tests pin the index contract:
// an exact set is unique among active jobs, a terminal record releases its
// key, the index rebuilds from durable records at startup, the trigger
// decision consults the index rather than job history, and two input sides
// landing near-simultaneously still produce exactly one job per wave.

import (
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"sandman/client"
	"sandman/internal/store"
)

func indexTestCommit(t *testing.T, st *store.Store, repo, name, content string) client.Commit {
	t.Helper()
	cm, err := st.StartCommit(repo, "master", "")
	if err != nil {
		t.Fatalf("start %s commit: %v", repo, err)
	}
	if err := st.OverwriteFile(cm.ID, name, []byte(content)); err != nil {
		t.Fatalf("write %s: %v", repo, err)
	}
	fin, err := st.FinishCommit(cm.ID, "", false)
	if err != nil {
		t.Fatalf("finish %s commit: %v", repo, err)
	}
	return fin
}

func indexTestHeads(ids ...string) []client.Commit {
	heads := make([]client.Commit, len(ids))
	for i, id := range ids {
		heads[i] = client.Commit{ID: id}
	}
	return heads
}

// cleanupIndexTestJobs cancels every in-flight job the test spawned and
// waits for the goroutines to settle. The cancels are non-blocking (a
// queued job is settled by the gate hand-off), so the wait is one shared
// deadline instead of one per job.
func cleanupIndexTestJobs(t *testing.T, d *daemon) {
	t.Helper()
	d.jobsMu.Lock()
	ids := make([]string, 0, len(d.running))
	for id := range d.running {
		ids = append(ids, id)
	}
	d.jobsMu.Unlock()
	for _, id := range ids {
		if _, err := d.cancelJobNoWait(id); err != nil {
			t.Logf("cancel job %s: %v", id, err)
		}
	}
	deadline := time.Now().Add(10 * time.Second)
	for d.countRunningJobs() > 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if n := d.countRunningJobs(); n > 0 {
		t.Logf("%d job(s) still settling at cleanup", n)
	}
}

// TestActiveJobIndexTracksExactSetAndTerminal pins the key semantics: the
// exact input set (order- and duplicate-insensitive) matches, a different
// set or pipeline does not, and only an active job holds the key — one
// job's terminal transition must not release a key another active job
// still occupies.
func TestActiveJobIndexTracksExactSetAndTerminal(t *testing.T) {
	dir := t.TempDir()
	d := &daemon{state: dir, store: store.New(filepath.Join(dir, "store"))}

	first := &jobRec{ID: "index-first", Pipeline: "p", State: stateRunning, InputCommits: []string{"c2", "c1"}}
	if err := d.saveJob(first); err != nil {
		t.Fatal(err)
	}
	if !d.hasRunningJobWithInputs("p", indexTestHeads("c1", "c2")) {
		t.Fatal("exact input set {c1,c2} is not reported active")
	}
	if d.hasRunningJobWithInputs("p", indexTestHeads("c1")) {
		t.Fatal("subset {c1} must not match the active set {c1,c2}")
	}
	if d.hasRunningJobWithInputs("p", indexTestHeads("c1", "c2", "c3")) {
		t.Fatal("superset {c1,c2,c3} must not match the active set {c1,c2}")
	}
	if d.hasRunningJobWithInputs("other", indexTestHeads("c1", "c2")) {
		t.Fatal("the same input set under another pipeline must not match")
	}

	// A second exact set would violate uniqueness, but the index keeps the
	// ids apart so releasing one never releases the other's key.
	second := &jobRec{ID: "index-second", Pipeline: "p", State: stateRunning, InputCommits: []string{"c1", "c2"}}
	if err := d.saveJob(second); err != nil {
		t.Fatal(err)
	}
	first.State = stateSuccess
	if err := d.saveJob(first); err != nil {
		t.Fatal(err)
	}
	if !d.hasRunningJobWithInputs("p", indexTestHeads("c2", "c1")) {
		t.Fatal("terminalizing one job released the key still held by another active job")
	}
	second.State = stateFailure
	if err := d.saveJob(second); err != nil {
		t.Fatal(err)
	}
	if d.hasRunningJobWithInputs("p", indexTestHeads("c1", "c2")) {
		t.Fatal("terminal jobs still occupy the active input set")
	}
}

// TestActiveJobIndexReleasesDeletedJob pins that an explicitly deleted job
// no longer suppresses its input set: a queued job removed before it ever
// reaches the gate writes no terminal record, so deletion must release the
// active key itself.
func TestActiveJobIndexReleasesDeletedJob(t *testing.T) {
	dir := t.TempDir()
	d := &daemon{state: dir, store: store.New(filepath.Join(dir, "store"))}
	rec := &jobRec{ID: "index-deleted", Pipeline: "p", State: stateQueued, InputCommits: []string{"x"}}
	if err := d.saveJob(rec); err != nil {
		t.Fatal(err)
	}
	if !d.hasRunningJobWithInputs("p", indexTestHeads("x")) {
		t.Fatal("queued job is not in the active index")
	}
	if err := d.deleteJob(rec.ID); err != nil {
		t.Fatal(err)
	}
	if d.hasRunningJobWithInputs("p", indexTestHeads("x")) {
		t.Fatal("a deleted job still suppresses its input set")
	}
}

// TestActiveJobIndexRebuildsFromDurableRecords pins startup recovery: a
// fresh daemon over the same state directory rebuilds the active set from
// queued/running records and ignores terminal history, and markStale-
// JobsFailed then removes the stale active record (its job died with the
// old process).
func TestActiveJobIndexRebuildsFromDurableRecords(t *testing.T) {
	dir := t.TempDir()
	st := store.New(filepath.Join(dir, "store"))
	d1 := &daemon{state: dir, store: st}
	live := &jobRec{ID: "index-live", Pipeline: "p", State: stateRunning, InputCommits: []string{"a", "b"}}
	done := &jobRec{ID: "index-done", Pipeline: "p", State: stateSuccess, InputCommits: []string{"a", "b"}}
	for _, rec := range []*jobRec{live, done} {
		if err := d1.saveJob(rec); err != nil {
			t.Fatal(err)
		}
	}

	d2 := &daemon{state: dir, store: store.New(filepath.Join(dir, "store"))}
	d2.rebuildActiveJobIndex()
	if !d2.hasRunningJobWithInputs("p", indexTestHeads("a", "b")) {
		t.Fatal("rebuilt index is missing the durable running job")
	}

	// A daemon that never rebuilt has no active jobs: the trigger path
	// must not lazily rescan history for them.
	d3 := &daemon{state: dir, store: store.New(filepath.Join(dir, "store"))}
	if d3.hasRunningJobWithInputs("p", indexTestHeads("a", "b")) {
		t.Fatal("the duplicate guard scanned job history instead of the active index")
	}

	// Startup marks the previous process's in-flight jobs failed, so the
	// rebuilt entry is released as it becomes terminal.
	d2.markStaleJobsFailed()
	if d2.hasRunningJobWithInputs("p", indexTestHeads("a", "b")) {
		t.Fatal("a stale job survived startup as active")
	}
}

// TestTriggerDecisionUsesActiveIndexNotHistory pins that the trigger's
// duplicate decision reads the index only: the in-flight job's durable
// record is removed, and the trigger still suppresses the duplicate input
// set instead of finding the record absent by rescanning history.
func TestTriggerDecisionUsesActiveIndexNotHistory(t *testing.T) {
	dir := t.TempDir()
	st := store.New(filepath.Join(dir, "store"))
	if err := st.CreateRepo("a"); err != nil {
		t.Fatal(err)
	}
	cm := indexTestCommit(t, st, "a", "f", "A")
	d := &daemon{state: dir, store: st, runner: &blockingRunner{}, running: map[string]*runningJob{}}
	defer cleanupIndexTestJobs(t, d)
	rec := pipelineRec{
		Pipeline: client.Pipeline{
			Name:      "index-history",
			Transform: &client.Transform{Image: "alpine", Cmd: []string{"sh", "-c", "true"}},
			Input:     &client.Input{Name: "a", Repo: "a", Branch: "master", Glob: "/*"},
		},
		State:   stateRunning,
		Version: 1,
	}
	if err := d.savePipeline(&rec); err != nil {
		t.Fatal(err)
	}
	if err := d.saveJob(&jobRec{ID: "index-history-job", Pipeline: "index-history", State: stateRunning, InputCommits: []string{cm.ID}}); err != nil {
		t.Fatal(err)
	}
	// Remove the durable record: only the active index still knows about
	// the in-flight job.
	if err := os.RemoveAll(d.jobDir("index-history-job")); err != nil {
		t.Fatal(err)
	}

	d.triggerForCommit(cm)

	if jobs := d.mustListJobs(); len(jobs) != 0 {
		t.Fatalf("trigger rescanned history and spawned %d job(s): %v", len(jobs), jobs)
	}
}

// TestRapidTwoSideTriggersSpawnOneJobPerWave pins the duplicate index
// against two input sides finishing near-simultaneously: both triggers
// resolve the same exact set, exactly one job runs for that wave, and a
// later revision on one side forms a distinct wave that is not dropped.
func TestRapidTwoSideTriggersSpawnOneJobPerWave(t *testing.T) {
	dir := t.TempDir()
	st := store.New(filepath.Join(dir, "store"))
	for _, repo := range []string{"a", "b"} {
		if err := st.CreateRepo(repo); err != nil {
			t.Fatal(err)
		}
	}
	a1 := indexTestCommit(t, st, "a", "a.txt", "A1")
	b1 := indexTestCommit(t, st, "b", "b.txt", "B1")

	d := &daemon{state: dir, store: st, runner: &blockingRunner{}, running: map[string]*runningJob{}}
	defer cleanupIndexTestJobs(t, d)
	rec := pipelineRec{
		Pipeline: client.Pipeline{
			Name:      "index-rapid",
			Transform: &client.Transform{Image: "alpine", Cmd: []string{"sh", "-c", "true"}},
			Input: &client.Input{Cross: []client.Input{
				{Name: "a", Repo: "a", Branch: "master", Glob: "/*"},
				{Name: "b", Repo: "b", Branch: "master", Glob: "/*"},
			}},
		},
		State:   stateRunning,
		Version: 1,
	}
	if err := d.savePipeline(&rec); err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	for _, cm := range []client.Commit{a1, b1} {
		cm := cm
		wg.Add(1)
		go func() {
			defer wg.Done()
			d.triggerForCommit(cm)
		}()
	}
	wg.Wait()

	assertInputSetCount := func(inputs []string, want int) {
		t.Helper()
		got := 0
		for _, j := range d.mustListJobs() {
			if j.State != stateRunning && j.State != stateQueued {
				continue
			}
			if len(j.InputCommits) == len(inputs) && requestTestCommitIn(j.InputCommits, inputs[0]) &&
				(len(inputs) == 1 || requestTestCommitIn(j.InputCommits, inputs[1])) {
				got++
			}
		}
		if got != want {
			t.Fatalf("active jobs consuming %v = %d, want %d", inputs, got, want)
		}
	}
	assertInputSetCount([]string{a1.ID, b1.ID}, 1)

	// The first wave is still running (the runner blocks); a newer commit
	// on side a forms a distinct pairing that must still spawn.
	a2 := indexTestCommit(t, st, "a", "a.txt", "A2")
	d.triggerForCommit(a2)
	assertInputSetCount([]string{a1.ID, b1.ID}, 1)
	assertInputSetCount([]string{a2.ID, b1.ID}, 1)

	// Each firing revision is represented once; b1 pairs with both a1's
	// and a2's wave, so count only the commits that fired.
	seen := map[string]int{}
	for _, j := range d.mustListJobs() {
		if j.State != stateRunning && j.State != stateQueued {
			continue
		}
		for _, id := range j.InputCommits {
			seen[id]++
		}
	}
	for _, id := range []string{a1.ID, a2.ID} {
		if seen[id] != 1 {
			t.Fatalf("firing commit %s appears in %d jobs, want exactly 1", id, seen[id])
		}
	}
}
