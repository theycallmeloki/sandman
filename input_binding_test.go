package main

// Input-binding durability and frozen-input tests (sandman-q9y.1.8 /
// sandman-q9y.1.10): watched branch identity and immutable commit bindings
// are recorded at job creation, survive restart/replay, and queued jobs
// never expand to later branch heads.

import (
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"sandman/client"
	"sandman/internal/store"
)

func ibNewDaemon(t *testing.T) (*daemon, *store.Store, string) {
	t.Helper()
	dir := t.TempDir()
	st := store.New(filepath.Join(dir, "store"))
	d := &daemon{
		state:   dir,
		name:    "ib",
		store:   st,
		runner:  &processRunner{},
		running: map[string]*runningJob{},
	}
	t.Cleanup(func() { waitTerminalDeliveries(t, d) })
	return d, st, dir
}

func ibCommit(t *testing.T, st *store.Store, repo, branch string, files map[string]string) client.Commit {
	t.Helper()
	cm, err := st.StartCommit(repo, branch, "")
	if err != nil {
		t.Fatalf("start commit %s@%s: %v", repo, branch, err)
	}
	for p, content := range files {
		if err := st.OverwriteFile(cm.ID, p, []byte(content)); err != nil {
			t.Fatalf("write %s in %s: %v", p, repo, err)
		}
	}
	fin, err := st.FinishCommit(cm.ID, "", false)
	if err != nil {
		t.Fatalf("finish commit %s@%s: %v", repo, branch, err)
	}
	return fin
}

func ibSavePipeline(t *testing.T, d *daemon, p client.Pipeline) {
	t.Helper()
	rec := pipelineRec{Pipeline: p, State: stateRunning, Version: 1}
	if err := d.savePipeline(&rec); err != nil {
		t.Fatalf("save pipeline %s: %v", p.Name, err)
	}
}

func ibHoldGate(t *testing.T, d *daemon, pipeline string) func() {
	t.Helper()
	g := d.jobGate(pipeline)
	holder := &runningJob{cancelCh: make(chan struct{})}
	if !g.enter(holder) {
		t.Fatal("could not hold pipeline gate")
	}
	var once sync.Once
	return func() {
		once.Do(func() { g.release() })
	}
}

func ibWaitTerminal(t *testing.T, d *daemon, id string) *jobRec {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		rec, err := d.loadJobRec(id)
		if err == nil && rec.State != stateQueued && rec.State != stateRunning && rec.Finished != "" {
			return rec
		}
		time.Sleep(5 * time.Millisecond)
	}
	rec, err := d.loadJobRec(id)
	if err != nil {
		t.Fatalf("job %s never became terminal: %v", id, err)
	}
	t.Fatalf("job %s never became terminal: %+v", id, rec)
	return rec
}

func ibJobForPipeline(t *testing.T, d *daemon, pipeline string) *jobRec {
	t.Helper()
	var jobs []client.Job
	for _, j := range d.mustListJobs() {
		if j.Pipeline == pipeline {
			jobs = append(jobs, j)
		}
	}
	if len(jobs) != 1 {
		t.Fatalf("pipeline %s has %d jobs, want 1: %+v", pipeline, len(jobs), jobs)
	}
	rec, err := d.loadJobRec(jobs[0].ID)
	if err != nil {
		t.Fatalf("load job %s: %v", jobs[0].ID, err)
	}
	return rec
}

func ibBindingByKey(t *testing.T, rec *jobRec, key string) inputBinding {
	t.Helper()
	for _, b := range rec.InputBindings {
		if b.Key == key {
			return b
		}
	}
	t.Fatalf("job %s has no input binding for key %q: %+v", rec.ID, key, rec.InputBindings)
	return inputBinding{}
}

// TestInputBindingRetargetPreservesWatchedBranchAndCommit reproduces the
// staging->production retarget audit: the commit record's origin branch is
// staging, but the production input side must reconstruct the exact commit
// with its watched production identity (never an empty side and never a
// newer production head).
func TestInputBindingRetargetPreservesWatchedBranchAndCommit(t *testing.T) {
	d, st, _ := ibNewDaemon(t)
	if err := st.CreateRepo("ds"); err != nil {
		t.Fatal(err)
	}
	cm := ibCommit(t, st, "ds", "staging", map[string]string{"data.txt": "staging-v1"})
	if err := st.SetHead("ds", "production", cm.ID); err != nil {
		t.Fatalf("retarget production: %v", err)
	}
	// A newer production head that must not leak into the job.
	newer := ibCommit(t, st, "ds", "production", map[string]string{"data.txt": "production-v2"})

	ibSavePipeline(t, d, client.Pipeline{
		Name:      "retarget-pipe",
		Transform: &client.Transform{Image: "alpine"},
		Input:     &client.Input{Name: "ds", Repo: "ds", Branch: "production", Glob: "/*"},
	})
	// The trigger keys off the watched branch, while the commit record in
	// the store still says staging.
	if got, err := st.LoadCommitByID(cm.ID); err != nil {
		t.Fatal(err)
	} else if got.Branch != "staging" {
		t.Fatalf("fixture commit branch = %q, want staging", got.Branch)
	}
	retargeted := cm
	retargeted.Branch = "production"
	d.triggerForCommit(retargeted)

	rec := ibJobForPipeline(t, d, "retarget-pipe")
	if rec.InputBindingVersion != inputBindingsVersion {
		t.Fatalf("binding version = %d, want %d", rec.InputBindingVersion, inputBindingsVersion)
	}
	if len(rec.InputBindings) != 1 {
		t.Fatalf("bindings = %+v, want 1 side", rec.InputBindings)
	}
	b := rec.InputBindings[0]
	if b.Repo != "ds" || b.Branch != "production" || b.Commit != cm.ID {
		t.Fatalf("binding = %+v, want ds/production@%s (not empty, not %s)", b, cm.ID, newer.ID)
	}
	loaded, err := d.loadJobRec(rec.ID)
	if err != nil {
		t.Fatal(err)
	}
	heads, err := d.requestHeads(loaded)
	if err != nil {
		t.Fatalf("requestHeads: %v", err)
	}
	if len(heads) != 1 || heads[0].ID != cm.ID || heads[0].Repo != "ds" || heads[0].Branch != "production" {
		t.Fatalf("requestHeads = %+v, want exact ds/production@%s", heads, cm.ID)
	}

	done := ibWaitTerminal(t, d, rec.ID)
	if done.State != stateSuccess || done.OutputCommit == "" {
		t.Fatalf("retarget job = %s (%q), output %q; want success with the retargeted commit",
			done.State, done.Reason, done.OutputCommit)
	}
	got, err := st.GetFile(done.OutputCommit, "data.txt")
	if err != nil || string(got) != "staging-v1" {
		t.Fatalf("retarget output = %q, %v; want staging-v1 from the exact retargeted commit", got, err)
	}
}

// TestQueuedJobDoesNotReadLaterHead pins the removal of queued-time head
// expansion: a long-queued job consumes exactly its frozen binding even
// after its watched branch advances.
func TestQueuedJobDoesNotReadLaterHead(t *testing.T) {
	d, st, _ := ibNewDaemon(t)
	if err := st.CreateRepo("a"); err != nil {
		t.Fatal(err)
	}
	pl := client.Pipeline{
		Name:      "queued-pipe",
		Transform: &client.Transform{Image: "alpine"},
		Input:     &client.Input{Name: "a", Repo: "a", Branch: "master", Glob: "/*"},
	}
	ibSavePipeline(t, d, pl)
	release := ibHoldGate(t, d, pl.Name)
	defer release()

	a1 := ibCommit(t, st, "a", "master", map[string]string{"f": "A1"})
	d.triggerForCommit(a1)
	// wait for the first job to be durably queued
	deadline := time.Now().Add(5 * time.Second)
	for {
		if jobs := d.mustListJobs(); len(jobs) == 1 {
			if rec := readJobRec(t, d.state, jobs[0].ID); rec.State == stateQueued {
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatal("first job never reached queued")
		}
		time.Sleep(5 * time.Millisecond)
	}
	job1 := d.mustListJobs()[0]

	a2 := ibCommit(t, st, "a", "master", map[string]string{"f": "A2"})
	d.triggerForCommit(a2)
	if jobs := d.mustListJobs(); len(jobs) != 2 {
		t.Fatalf("jobs after A2 trigger = %d, want 2", len(jobs))
	}
	rec1, err := d.loadJobRec(job1.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(rec1.InputCommits) != 1 || rec1.InputCommits[0] != a1.ID {
		t.Fatalf("queued job inputs = %v, want only A1 %s", rec1.InputCommits, a1.ID)
	}
	if b := ibBindingByKey(t, rec1, "a"); b.Commit != a1.ID {
		t.Fatalf("queued binding = %+v, want A1 %s", b, a1.ID)
	}
	heads, err := d.requestHeads(rec1)
	if err != nil {
		t.Fatal(err)
	}
	if len(heads) != 1 || heads[0].ID != a1.ID {
		t.Fatalf("queued requestHeads = %+v, want A1 %s despite A2 %s", heads, a1.ID, a2.ID)
	}
	release()
	done1 := ibWaitTerminal(t, d, job1.ID)
	var job2ID string
	for _, j := range d.mustListJobs() {
		if j.ID != job1.ID {
			job2ID = j.ID
		}
	}
	if job2ID == "" {
		t.Fatal("second queued job is missing")
	}
	job2Rec, err := d.loadJobRec(job2ID)
	if err != nil {
		t.Fatal(err)
	}
	if b := ibBindingByKey(t, job2Rec, "a"); b.Commit != a2.ID {
		t.Fatalf("second job binding = %+v, want A2 %s", b, a2.ID)
	}
	done2 := ibWaitTerminal(t, d, job2ID)
	if done1.State != stateSuccess || done2.State != stateSuccess {
		t.Fatalf("states = %s/%s, want success/success", done1.State, done2.State)
	}
	if got, err := st.GetFile(done1.OutputCommit, "f"); err != nil || string(got) != "A1" {
		t.Fatalf("first queued job output = %q (%v), want A1 (must not consume the later A2 binding)", got, err)
	}
	if got, err := st.GetFile(done2.OutputCommit, "f"); err != nil || string(got) != "A2" {
		t.Fatalf("second job output = %q (%v), want A2", got, err)
	}
}

// TestInitiallyEmptySideStaysEmptyAndPairingStillRuns pins the lone/pairing
// behavior without late expansion: an initially empty cross side stays
// bound empty (the lone job settles successful with no output) while the
// later cross pairing job runs once over both frozen commits.
func TestInitiallyEmptySideStaysEmptyAndPairingStillRuns(t *testing.T) {
	d, st, _ := ibNewDaemon(t)
	for _, repo := range []string{"a", "b"} {
		if err := st.CreateRepo(repo); err != nil {
			t.Fatal(err)
		}
	}
	pl := client.Pipeline{
		Name:      "empty-side-pipe",
		Transform: &client.Transform{Image: "alpine"},
		Input: &client.Input{Cross: []client.Input{
			{Name: "a", Repo: "a", Branch: "master", Glob: "/*"},
			{Name: "b", Repo: "b", Branch: "master", Glob: "/*"},
		}},
	}
	ibSavePipeline(t, d, pl)
	release := ibHoldGate(t, d, pl.Name)
	defer release()

	a1 := ibCommit(t, st, "a", "master", map[string]string{"a.txt": "A1"})
	d.triggerForCommit(a1)
	// locate the lone job
	var loneID string
	deadline := time.Now().Add(5 * time.Second)
	for loneID == "" {
		for _, j := range d.mustListJobs() {
			loneID = j.ID
		}
		if loneID == "" {
			if time.Now().After(deadline) {
				t.Fatal("lone job was not recorded")
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	lone, err := d.loadJobRec(loneID)
	if err != nil {
		t.Fatal(err)
	}
	if b := ibBindingByKey(t, lone, "b"); b.Commit != "" {
		t.Fatalf("empty side binding = %+v, want explicit empty commit", b)
	}
	if len(lone.InputCommits) != 1 || lone.InputCommits[0] != a1.ID {
		t.Fatalf("lone job inputs = %v, want only A1", lone.InputCommits)
	}

	b1 := ibCommit(t, st, "b", "master", map[string]string{"b.txt": "B1"})
	d.triggerForCommit(b1)
	if jobs := d.mustListJobs(); len(jobs) != 2 {
		t.Fatalf("jobs after B1 = %d, want lone + pairing (2)", len(jobs))
	}
	// The queued lone job must not pick up B1 while waiting.
	lone, err = d.loadJobRec(loneID)
	if err != nil {
		t.Fatal(err)
	}
	if b := ibBindingByKey(t, lone, "b"); b.Commit != "" {
		t.Fatalf("queued empty side binding changed to %+v after B1", b)
	}
	heads, err := d.requestHeads(lone)
	if err != nil {
		t.Fatal(err)
	}
	if len(heads) != 2 || heads[0].ID != a1.ID || heads[1].ID != "" ||
		heads[1].Repo != "b" || heads[1].Branch != "master" {
		t.Fatalf("lone requestHeads = %+v, want [%s, explicitly empty b/master]", heads, a1.ID)
	}

	release()
	loneDone := ibWaitTerminal(t, d, loneID)
	if loneDone.State != stateSuccess || loneDone.OutputCommit != "" {
		t.Fatalf("lone job = %s output %q, want success with no output (empty side must not expand)", loneDone.State, loneDone.OutputCommit)
	}
	var pairID string
	for _, j := range d.mustListJobs() {
		if j.ID != loneID {
			pairID = j.ID
		}
	}
	if pairID == "" {
		t.Fatal("pairing job is missing")
	}
	pairDone := ibWaitTerminal(t, d, pairID)
	if pairDone.State != stateSuccess || pairDone.OutputCommit == "" {
		t.Fatalf("pairing job = %s output %q, want success with output", pairDone.State, pairDone.OutputCommit)
	}
	if !requestTestCommitIn(pairDone.InputCommits, a1.ID) || !requestTestCommitIn(pairDone.InputCommits, b1.ID) {
		t.Fatalf("pairing job inputs = %v, want A1 and B1", pairDone.InputCommits)
	}
	if got, err := st.GetFile(pairDone.OutputCommit, "a.txt"); err != nil || string(got) != "A1" {
		t.Fatalf("pairing output a.txt = %q (%v), want A1", got, err)
	}
	if got, err := st.GetFile(pairDone.OutputCommit, "b.txt"); err != nil || string(got) != "B1" {
		t.Fatalf("pairing output b.txt = %q (%v), want B1", got, err)
	}
}

// TestCrossDuplicatePairingSuppressedWithBindings pins that duplicate
// pairing suppression works on explicit bindings without the removed
// late-head expansion rescue: two triggers resolving the same cross
// pairing create exactly one job.
func TestCrossDuplicatePairingSuppressedWithBindings(t *testing.T) {
	d, st, _ := ibNewDaemon(t)
	for _, repo := range []string{"a", "b"} {
		if err := st.CreateRepo(repo); err != nil {
			t.Fatal(err)
		}
	}
	pl := client.Pipeline{
		Name:      "dup-pair-pipe",
		Transform: &client.Transform{Image: "alpine"},
		Input: &client.Input{Cross: []client.Input{
			{Name: "a", Repo: "a", Branch: "master", Glob: "/*"},
			{Name: "b", Repo: "b", Branch: "master", Glob: "/*"},
		}},
	}
	ibSavePipeline(t, d, pl)
	a1 := ibCommit(t, st, "a", "master", map[string]string{"a.txt": "A1"})
	b1 := ibCommit(t, st, "b", "master", map[string]string{"b.txt": "B1"})
	release := ibHoldGate(t, d, pl.Name)
	defer release()

	d.triggerForCommit(a1)
	d.triggerForCommit(b1)
	jobs := d.mustListJobs()
	if len(jobs) != 1 {
		t.Fatalf("duplicate pairing created %d jobs, want 1: %+v", len(jobs), jobs)
	}
	rec, err := d.loadJobRec(jobs[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if b := ibBindingByKey(t, rec, "a"); b.Commit != a1.ID {
		t.Fatalf("binding a = %+v, want %s", b, a1.ID)
	}
	if b := ibBindingByKey(t, rec, "b"); b.Commit != b1.ID {
		t.Fatalf("binding b = %+v, want %s", b, b1.ID)
	}
	release()
	done := ibWaitTerminal(t, d, jobs[0].ID)
	if done.State != stateSuccess {
		t.Fatalf("deduped pairing job state = %s (%q), want success", done.State, done.Reason)
	}
}

// TestQueuedJobWithMissingBoundCommitFailsExplicitly pins that a queued
// job whose frozen bound commit cannot be materialized fails explicitly
// instead of substituting a current branch head or settling empty.
func TestQueuedJobWithMissingBoundCommitFailsExplicitly(t *testing.T) {
	d, st, _ := ibNewDaemon(t)
	if err := st.CreateRepo("a"); err != nil {
		t.Fatal(err)
	}
	present := ibCommit(t, st, "a", "master", map[string]string{"f": "live"})
	pl := pipelineRec{
		Pipeline: client.Pipeline{
			Name:      "missing-input-pipe",
			Transform: &client.Transform{Image: "alpine"},
			Input:     &client.Input{Name: "a", Repo: "a", Branch: "master", Glob: "/*"},
		},
		State:   stateRunning,
		Version: 1,
	}
	if err := d.savePipeline(&pl); err != nil {
		t.Fatal(err)
	}
	fake := client.Commit{ID: "0123456789abcdef", Repo: "a", Branch: "master"}
	rec := newJobRec(pl, []client.Commit{fake}, "missing-bound-job")
	rec.State = stateQueued
	if err := d.saveJob(rec); err != nil {
		t.Fatal(err)
	}
	// The branch still has a usable head; the queued job must not fall
	// back to it.
	if head := st.HeadCommit("a", "master"); head != present.ID {
		t.Fatalf("fixture head = %s, want %s", head, present.ID)
	}
	d.spawnJob(&pl, []client.Commit{fake}, "", rec.ID, rec)
	done := ibWaitTerminal(t, d, rec.ID)
	if done.State != stateFailure {
		t.Fatalf("missing bound commit job state = %s (%q), want failure", done.State, done.Reason)
	}
	if !strings.Contains(done.Reason, "materialize input") && !strings.Contains(done.Reason, "execution request") {
		t.Fatalf("missing bound commit reason = %q, want explicit materialize/request failure", done.Reason)
	}
	if done.OutputCommit != "" {
		t.Fatalf("missing bound commit job published output %q; it must not substitute the current head", done.OutputCommit)
	}
}

// TestNestedUnionBindsAllLeavesAndFreezesHeads pins nested-union binding
// reconstruction: every union branch and the cross leg are bound at
// creation, and later branch movement cannot replace them.
func TestNestedUnionBindsAllLeavesAndFreezesHeads(t *testing.T) {
	d, st, _ := ibNewDaemon(t)
	for _, repo := range []string{"down", "ds"} {
		if err := st.CreateRepo(repo); err != nil {
			t.Fatal(err)
		}
	}
	downMain := ibCommit(t, st, "down", "master", map[string]string{"m.txt": "M1"})
	if err := st.SetHead("down", "other", downMain.ID); err != nil {
		t.Fatal(err)
	}
	downOther := ibCommit(t, st, "down", "other", map[string]string{"o.txt": "O1"})
	ds1 := ibCommit(t, st, "ds", "master", map[string]string{"d.txt": "D1"})

	pl := client.Pipeline{
		Name:      "nested-union-pipe",
		Transform: &client.Transform{Image: "alpine"},
		Input: &client.Input{Cross: []client.Input{
			{Name: "u", Union: []client.Input{
				{Name: "m", Repo: "down", Branch: "master", Glob: "/*"},
				{Name: "o", Repo: "down", Branch: "other", Glob: "/*"},
			}},
			{Name: "ds", Repo: "ds", Branch: "master", Glob: "/*"},
		}},
	}
	ibSavePipeline(t, d, pl)
	d.triggerForCommit(downOther)

	rec := ibJobForPipeline(t, d, pl.Name)
	if rec.InputBindingVersion != inputBindingsVersion {
		t.Fatalf("binding version = %d, want %d", rec.InputBindingVersion, inputBindingsVersion)
	}
	if len(rec.InputBindings) != 3 {
		t.Fatalf("bindings = %+v, want 3 leaves (two union branches + cross leg)", rec.InputBindings)
	}
	bm := ibBindingByKey(t, rec, "m@master")
	if bm.Commit != downMain.ID || bm.Repo != "down" || bm.Branch != "master" {
		t.Fatalf("union master binding = %+v, want down/master@%s", bm, downMain.ID)
	}
	bo := ibBindingByKey(t, rec, "o@other")
	if bo.Commit != downOther.ID || bo.Repo != "down" || bo.Branch != "other" {
		t.Fatalf("union other binding = %+v, want down/other@%s", bo, downOther.ID)
	}
	bd := ibBindingByKey(t, rec, "ds")
	if bd.Commit != ds1.ID || bd.Repo != "ds" || bd.Branch != "master" {
		t.Fatalf("ds binding = %+v, want ds/master@%s", bd, ds1.ID)
	}

	// Move every branch after job creation; the frozen request must not.
	downMain2 := ibCommit(t, st, "down", "master", map[string]string{"m.txt": "M2"})
	downOther2 := ibCommit(t, st, "down", "other", map[string]string{"o.txt": "O2"})
	ds2 := ibCommit(t, st, "ds", "master", map[string]string{"d.txt": "D2"})
	loaded, err := d.loadJobRec(rec.ID)
	if err != nil {
		t.Fatal(err)
	}
	heads, err := d.requestHeads(loaded)
	if err != nil {
		t.Fatalf("requestHeads: %v", err)
	}
	if len(heads) != 3 {
		t.Fatalf("requestHeads len = %d, want 3", len(heads))
	}
	for _, h := range heads {
		for _, newer := range []string{downMain2.ID, downOther2.ID, ds2.ID} {
			if h.ID == newer {
				t.Fatalf("requestHeads %+v picked up newer head %s; frozen bindings must win", heads, newer)
			}
		}
	}
	done := ibWaitTerminal(t, d, rec.ID)
	if done.State != stateSuccess || done.OutputCommit == "" {
		t.Fatalf("nested union job = %s (%q), output %q", done.State, done.Reason, done.OutputCommit)
	}
	// down's "other" branch was forked from master, so m.txt appears on
	// both union branches and merges in declaration order.
	if got, err := st.GetFile(done.OutputCommit, "m.txt"); err != nil || string(got) != "M1M1" {
		t.Fatalf("nested union m.txt = %q (%v), want M1M1 (both union branch bindings)", got, err)
	}
	if got, err := st.GetFile(done.OutputCommit, "o.txt"); err != nil || string(got) != "O1" {
		t.Fatalf("nested union o.txt = %q (%v), want O1", got, err)
	}
	// The ds side pairs with both union datums, so its output file
	// concatenates once per cross datum.
	if got, err := st.GetFile(done.OutputCommit, "d.txt"); err != nil || string(got) != "D1D1" {
		t.Fatalf("nested union d.txt = %q (%v), want D1D1 (frozen ds binding paired with both union datums)", got, err)
	}
}

// TestLegacyRequestCompatibilityAndUnsatisfiedBindings pins the documented
// legacy path (no bindings -> frozen InputCommits matched by original
// repo/branch) and the explicit errors for a legacy retarget mismatch, a
// missing binding, and an unresolvable bound commit.
func TestLegacyRequestCompatibilityAndUnsatisfiedBindings(t *testing.T) {
	d, st, _ := ibNewDaemon(t)
	for _, repo := range []string{"a", "b"} {
		if err := st.CreateRepo(repo); err != nil {
			t.Fatal(err)
		}
	}
	a := ibCommit(t, st, "a", "master", map[string]string{"a.txt": "A"})
	b := ibCommit(t, st, "b", "master", map[string]string{"b.txt": "B"})
	in := &client.Input{Cross: []client.Input{
		{Name: "a", Repo: "a", Branch: "master", Glob: "/*"},
		{Name: "b", Repo: "b", Branch: "master", Glob: "/*"},
	}}

	legacy := &jobRec{ID: "legacy", Pipeline: "p", State: stateSuccess, Input: in,
		InputCommits: []string{b.ID, a.ID}}
	heads, err := d.requestHeads(legacy)
	if err != nil {
		t.Fatalf("legacy requestHeads: %v", err)
	}
	if len(heads) != 2 || heads[0].ID != a.ID || heads[1].ID != b.ID ||
		heads[0].Branch != "master" || heads[1].Branch != "master" {
		t.Fatalf("legacy heads = %+v, want a@master=%s, b@master=%s", heads, a.ID, b.ID)
	}

	// Legacy record from the old retarget bug: original branch staging
	// cannot satisfy the production input side; this is now an explicit
	// reconstruction error instead of a silently empty side.
	if err := st.CreateRepo("r"); err != nil {
		t.Fatal(err)
	}
	stg := ibCommit(t, st, "r", "staging", map[string]string{"f": "x"})
	legacyRetarget := &jobRec{ID: "legacy-retarget", Pipeline: "p", State: stateSuccess,
		Input:        &client.Input{Name: "r", Repo: "r", Branch: "production", Glob: "/*"},
		InputCommits: []string{stg.ID}}
	if _, err := d.requestHeads(legacyRetarget); err == nil || !strings.Contains(err.Error(), "matches no input side") {
		t.Fatalf("legacy retarget requestHeads err = %v, want explicit unmatched-input error", err)
	}

	pl := pipelineRec{Pipeline: client.Pipeline{Name: "bind-pipe", Input: in}}
	newRec := newJobRec(pl, []client.Commit{
		{ID: a.ID, Repo: "a", Branch: "master"},
		{ID: b.ID, Repo: "b", Branch: "master"},
	}, "new")
	if newRec.InputBindingVersion != inputBindingsVersion || len(newRec.InputBindings) != 2 {
		t.Fatalf("new record bindings = %d v%d, want 2 v%d",
			len(newRec.InputBindings), newRec.InputBindingVersion, inputBindingsVersion)
	}

	// Missing binding entry is an unsatisfied execution request.
	missing := *newRec
	missing.InputBindings = append([]inputBinding{}, newRec.InputBindings[:1]...)
	if _, err := d.requestHeads(&missing); err == nil {
		t.Fatal("requestHeads accepted a record missing one input binding")
	}
	// A bound commit that cannot load is an explicit failure, not a fallback.
	bad := *newRec
	bad.InputBindings = append([]inputBinding{}, newRec.InputBindings...)
	bad.InputBindings[0].Commit = "0000000000000000"
	if _, err := d.requestHeads(&bad); err == nil || !strings.Contains(err.Error(), "input binding") {
		t.Fatalf("requestHeads missing commit err = %v, want input binding error", err)
	}
	// An explicitly empty binding stays empty even though the branch now has
	// a head (no current-head fallback).
	empty := newJobRec(pl, []client.Commit{
		{ID: a.ID, Repo: "a", Branch: "master"},
	}, "empty-b")
	eh, err := d.requestHeads(empty)
	if err != nil {
		t.Fatalf("requestHeads empty binding: %v", err)
	}
	if len(eh) != 2 || eh[0].ID != a.ID || eh[1].ID != "" ||
		eh[1].Repo != "b" || eh[1].Branch != "master" {
		t.Fatalf("empty binding heads = %+v, want [%s, explicitly empty b/master] even though b head is %s", eh, a.ID, b.ID)
	}
}

// TestRestartAndReplayPreserveBindings pins that a restart repair keeps the
// durable bindings/input snapshot and that replaying a job after a branch
// movement still materializes its original frozen commits.
func TestRestartAndReplayPreserveBindings(t *testing.T) {
	d, st, dir := ibNewDaemon(t)
	for _, repo := range []string{"a", "b"} {
		if err := st.CreateRepo(repo); err != nil {
			t.Fatal(err)
		}
	}
	a1 := ibCommit(t, st, "a", "master", map[string]string{"a.txt": "A1"})
	b1 := ibCommit(t, st, "b", "master", map[string]string{"b.txt": "B1"})
	pl := pipelineRec{
		Pipeline: client.Pipeline{
			Name:      "replay-pipe",
			Transform: &client.Transform{Image: "alpine"},
			Input: &client.Input{Cross: []client.Input{
				{Name: "a", Repo: "a", Branch: "master", Glob: "/*"},
				{Name: "b", Repo: "b", Branch: "master", Glob: "/*"},
			}},
		},
		State:   stateRunning,
		Version: 1,
	}
	if err := d.savePipeline(&pl); err != nil {
		t.Fatal(err)
	}
	heads := d.pairHeads(pl.Pipeline.Input)
	if len(heads) != 2 || heads[0].ID != a1.ID || heads[1].ID != b1.ID {
		t.Fatalf("fixture pairHeads = %+v, want A1/B1", heads)
	}
	rec := newJobRec(pl, heads, "restart-job")
	rec.State = stateRunning
	if err := d.saveJob(rec); err != nil {
		t.Fatal(err)
	}
	before := append([]inputBinding{}, rec.InputBindings...)

	// Restart repair: mark stale jobs failed; bindings and input snapshot
	// survive so requestHeads still reconstructs the exact request.
	d2 := &daemon{
		state:   dir,
		name:    "ib2",
		store:   store.New(filepath.Join(dir, "store")),
		runner:  &processRunner{},
		running: map[string]*runningJob{},
	}
	t.Cleanup(func() { waitTerminalDeliveries(t, d2) })
	d2.markStaleJobsFailed()
	settled, err := d2.loadJobRec(rec.ID)
	if err != nil {
		t.Fatal(err)
	}
	if settled.State != stateFailure || settled.Reason != reasonDaemonRestarted {
		t.Fatalf("restart state = %s (%q), want failure(%q)", settled.State, settled.Reason, reasonDaemonRestarted)
	}
	if settled.InputBindingVersion != inputBindingsVersion || !reflect.DeepEqual(settled.InputBindings, before) {
		t.Fatalf("restart lost bindings: got v%d %+v, want v%d %+v",
			settled.InputBindingVersion, settled.InputBindings, inputBindingsVersion, before)
	}
	rh, err := d2.requestHeads(settled)
	if err != nil {
		t.Fatalf("requestHeads after restart: %v", err)
	}
	if len(rh) != 2 || rh[0].ID != a1.ID || rh[1].ID != b1.ID {
		t.Fatalf("requestHeads after restart = %+v, want A1/B1", rh)
	}

	// Move the branches, then replay the job by ID: provenance is the
	// job's frozen InputCommits, and the replay job's bindings must keep
	// the original commits rather than the new branch heads.
	a2 := ibCommit(t, st, "a", "master", map[string]string{"a.txt": "A2"})
	b2 := ibCommit(t, st, "b", "master", map[string]string{"b.txt": "B2"})
	replay, err := d2.runPipeline(pl.Pipeline.Name, nil, rec.ID)
	if err != nil {
		t.Fatalf("replay job %s: %v", rec.ID, err)
	}
	replayed, err := d2.loadJobRec(replay.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(replayed.InputCommits) != 2 ||
		!requestTestCommitIn(replayed.InputCommits, a1.ID) ||
		!requestTestCommitIn(replayed.InputCommits, b1.ID) ||
		requestTestCommitIn(replayed.InputCommits, a2.ID) ||
		requestTestCommitIn(replayed.InputCommits, b2.ID) {
		t.Fatalf("replay inputs = %v, want frozen A1/B1, not A2/B2", replayed.InputCommits)
	}
	final := ibWaitTerminal(t, d2, replay.ID)
	if final.State != stateSuccess || final.OutputCommit == "" {
		t.Fatalf("replay job = %s (%q), output %q", final.State, final.Reason, final.OutputCommit)
	}
	if got, err := st.GetFile(final.OutputCommit, "a.txt"); err != nil || string(got) != "A1" {
		t.Fatalf("replay a.txt = %q (%v), want A1", got, err)
	}
	if got, err := st.GetFile(final.OutputCommit, "b.txt"); err != nil || string(got) != "B1" {
		t.Fatalf("replay b.txt = %q (%v), want B1", got, err)
	}
}
