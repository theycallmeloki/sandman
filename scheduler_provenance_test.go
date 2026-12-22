package main

// Correctness pins for the scheduler's publication boundary:
//
//   - Concurrent jobs of one pipeline finish linearly under the expected-head
//     check (repoLock + Reparent), while a general writer still gets a
//     stale-head refusal.
//   - Provenance is part of commit finalization, so a finished commit (and
//     every onFinish observer of it) carries its derivation; there is no
//     separate post-finish provenance write.
//   - Failure propagation resolves the producing job from the job's persisted
//     execution request, never from a re-resolved newer head, and a failure
//     of an older revision never attaches to a request that consumes a newer
//     one.

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"sandman/client"
	"sandman/internal/store"
)

// newPublicationTestDaemon is the minimal daemon a publication/trigger test needs: a
// store, the state directory for job and pipeline records, and an empty
// live-job registry.
func newPublicationTestDaemon(t *testing.T) (*daemon, *store.Store, string) {
	t.Helper()
	dir := t.TempDir()
	st := store.New(filepath.Join(dir, "store"))
	d := &daemon{state: dir, store: st, name: "publication-test", running: map[string]*runningJob{}}
	t.Cleanup(func() { waitTerminalDeliveries(t, d) })
	return d, st, dir
}

func newPublicationTestRepo(t *testing.T, st *store.Store, name string) {
	t.Helper()
	if err := st.CreateRepo(name); err != nil {
		t.Fatalf("create repo %s: %v", name, err)
	}
}

// commitTestRevision finishes one ordinary (job-less) revision on a branch.
func commitTestRevision(t *testing.T, st *store.Store, repo, branch string, files map[string]string) client.Commit {
	t.Helper()
	cm, err := st.StartCommit(repo, branch, "")
	if err != nil {
		t.Fatalf("start commit on %s@%s: %v", repo, branch, err)
	}
	for p, content := range files {
		if err := st.PutFile(cm.ID, p, []byte(content)); err != nil {
			t.Fatalf("put %s in %s: %v", p, repo, err)
		}
	}
	fin, err := st.FinishCommit(cm.ID, "", false)
	if err != nil {
		t.Fatalf("finish commit on %s@%s: %v", repo, branch, err)
	}
	return fin
}

// waitPublicationJob waits for the pipeline's only terminal job record.
func waitPublicationJob(t *testing.T, d *daemon, pipeline string) client.Job {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		for _, j := range d.mustListJobs() {
			if j.Pipeline == pipeline && j.Finished != "" {
				return j
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("pipeline %s never recorded a terminal job", pipeline)
	return client.Job{}
}

func containsEntry(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}

// TestPipelineOutputConcurrentFinishesStayLinear — several jobs of one
// pipeline open their output commits from the same branch head and publish
// concurrently. Every finish must succeed (the pipeline path re-parents
// under its commit lock, so the expected-head check never fails a pipeline
// job), the branch must be one line containing exactly those revisions,
// and the head view must expose every job's output.
func TestPipelineOutputConcurrentFinishesStayLinear(t *testing.T) {
	d, st, dir := newPublicationTestDaemon(t)
	const outRepo = "linear-out"
	const jobs = 6
	newPublicationTestRepo(t, st, outRepo)
	newPublicationTestRepo(t, st, "linear-in")
	in := commitTestRevision(t, st, "linear-in", "master", map[string]string{"in.txt": "input\n"})

	pl := pipelineRec{Pipeline: client.Pipeline{Name: outRepo}, State: stateRunning, Version: 1}
	// every commit is opened before any finishes — the concurrent-start
	// shape of several jobs of one pipeline
	outs := make([]client.Commit, jobs)
	dirs := make([]string, jobs)
	recs := make([]*jobRec, jobs)
	files := make([]string, jobs)
	for i := range jobs {
		out, err := st.StartCommit(outRepo, "master", "")
		if err != nil {
			t.Fatalf("start output commit %d: %v", i, err)
		}
		ours := fmt.Sprintf("f%d.txt", i)
		outDir := filepath.Join(dir, fmt.Sprintf("out-%d", i))
		if err := os.MkdirAll(outDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(outDir, ours), []byte(ours), 0o644); err != nil {
			t.Fatal(err)
		}
		rec := &jobRec{ID: fmt.Sprintf("linear-job-%d", i), Pipeline: outRepo,
			State: stateSuccess, InputCommits: []string{in.ID}, OutputCommit: out.ID,
			Started: now(), Finished: now()}
		if err := d.saveJob(rec); err != nil {
			t.Fatalf("save job %d: %v", i, err)
		}
		outs[i], dirs[i], recs[i], files[i] = out, outDir, rec, ours
	}

	var wg sync.WaitGroup
	errs := make([]error, jobs)
	wg.Add(jobs)
	for i := range jobs {
		go func() {
			defer wg.Done()
			_, errs[i] = d.publishTerminalOutput(pl, recs[i], outs[i], dirs[i], false, false, nil)
		}()
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("concurrent pipeline finish %d failed (%v): pipeline output must never lose the expected-head race to its own jobs", i, err)
		}
	}

	// Walk the branch from the head: exactly the published revisions, each
	// the parent of the next, terminating at the empty base.
	head := st.HeadCommit(outRepo, "master")
	published := map[string]bool{}
	for _, out := range outs {
		published[out.ID] = true
	}
	seen := map[string]bool{}
	cur := head
	for cur != "" {
		if seen[cur] {
			t.Fatalf("branch ancestry cycles at %s", cur)
		}
		seen[cur] = true
		cm, err := st.LoadCommitByID(cur)
		if err != nil {
			t.Fatalf("load commit %s in the branch line: %v", cur, err)
		}
		if !published[cur] {
			t.Fatalf("branch line contains unexpected commit %s (want only the published job outputs)", cur)
		}
		cur = cm.ParentID
	}
	if len(seen) != jobs {
		t.Fatalf("branch line has %d commits, want %d: concurrent outputs must form one line including every job's revision",
			len(seen), jobs)
	}
	// No lost output: every job's file is visible at the head.
	for i, f := range files {
		if _, err := st.GetFile(head, f); err != nil {
			t.Fatalf("head %s lost job %d's file %s: %v (concurrent pipeline output must not drop a job's files)", head, i, f, err)
		}
	}
	for _, out := range outs {
		cm, err := st.LoadCommitByID(out.ID)
		if err != nil {
			t.Fatalf("load published commit %s: %v", out.ID, err)
		}
		if !containsEntry(cm.Provenance, in.ID) {
			t.Fatalf("published commit %s provenance = %v, want the job input %s", out.ID, cm.Provenance, in.ID)
		}
	}
}

// TestGeneralWriterStillConflicts pins the other half of the contract: a
// writer outside the pipeline publish path (two commits forked from one
// head, closed directly through the store) still gets the typed stale-head
// refusal instead of silently orphaning the earlier commit.
func TestGeneralWriterStillConflicts(t *testing.T) {
	_, st, _ := newPublicationTestDaemon(t)
	const repo = "linear-general"
	newPublicationTestRepo(t, st, repo)
	commitTestRevision(t, st, repo, "master", map[string]string{"base.txt": "base\n"})

	a, err := st.StartCommit(repo, "master", "a")
	if err != nil {
		t.Fatalf("start A: %v", err)
	}
	b, err := st.StartCommit(repo, "master", "b")
	if err != nil {
		t.Fatalf("start B: %v", err)
	}
	if err := st.PutFile(a.ID, "a.txt", []byte("a\n")); err != nil {
		t.Fatal(err)
	}
	if err := st.PutFile(b.ID, "b.txt", []byte("b\n")); err != nil {
		t.Fatal(err)
	}
	if _, err := st.FinishCommit(a.ID, "", false); err != nil {
		t.Fatalf("finish A: %v", err)
	}
	if _, err := st.FinishCommit(b.ID, "", false); !errors.Is(err, store.ErrStaleHead) {
		t.Fatalf("finish B error = %v, want store.ErrStaleHead", err)
	}
	if got := st.HeadCommit(repo, "master"); got != a.ID {
		t.Fatalf("head after the refused finish = %q, want A %q", got, a.ID)
	}
	if _, err := st.GetFile(a.ID, "a.txt"); err != nil {
		t.Fatalf("A's file missing after the refusal: %v", err)
	}
	if _, err := st.GetFile(a.ID, "base.txt"); err != nil {
		t.Fatalf("base file missing after the refusal: %v", err)
	}
}

// TestProvenanceFinalizedWithCommit — the store's finalization writes the
// derivation before the record and ref are saved, and the onFinish
// callback (the daemon's state broadcast) already observes it.
func TestProvenanceFinalizedWithCommit(t *testing.T) {
	dir := t.TempDir()
	st := store.New(filepath.Join(dir, "store"))
	newPublicationTestRepo(t, st, "prov-store")
	cm, err := st.StartCommit("prov-store", "master", "")
	if err != nil {
		t.Fatalf("start commit: %v", err)
	}
	if err := st.PutFile(cm.ID, "f", []byte("data")); err != nil {
		t.Fatal(err)
	}
	want := []string{"source-a", "source-b"}
	var finishCalls int
	var seenAtFinish []string
	st.SetOnFinish(func() {
		finishCalls++
		rec, err := st.LoadCommitByID(cm.ID)
		if err != nil {
			return
		}
		seenAtFinish = append([]string(nil), rec.Provenance...)
	})
	fin, err := st.FinishCommitWithProvenance(cm.ID, "", false, want)
	if err != nil {
		t.Fatalf("finish with provenance: %v", err)
	}
	if !fin.Finished || !containsEntry(fin.Provenance, want[0]) || !containsEntry(fin.Provenance, want[1]) {
		t.Fatalf("finished commit = %+v, want both provenance entries %v", fin, want)
	}
	if finishCalls == 0 {
		t.Fatal("onFinish never fired")
	}
	if !containsEntry(seenAtFinish, want[0]) || !containsEntry(seenAtFinish, want[1]) {
		t.Fatalf("onFinish observed provenance %v, want %v: the finish broadcast must come after provenance is durable",
			seenAtFinish, want)
	}
	stored, err := st.LoadCommitByID(cm.ID)
	if err != nil {
		t.Fatalf("reload commit: %v", err)
	}
	if !stored.Finished || !containsEntry(stored.Provenance, want[0]) || !containsEntry(stored.Provenance, want[1]) {
		t.Fatalf("stored commit provenance = %v (finished %t), want %v", stored.Provenance, stored.Finished, want)
	}
}

// TestTerminalPublicationProvenanceFinalized — the pipeline publication
// path hands the job input's derivation to the same finalization that
// finishes the revision; the observable finished commit carries it.
func TestTerminalPublicationProvenanceFinalized(t *testing.T) {
	d, st, dir := newPublicationTestDaemon(t)
	const repo = "prov-out"
	newPublicationTestRepo(t, st, repo)
	newPublicationTestRepo(t, st, "prov-in")
	in := commitTestRevision(t, st, "prov-in", "master", map[string]string{"in.txt": "input\n"})
	out, err := st.StartCommit(repo, "master", "")
	if err != nil {
		t.Fatalf("start output commit: %v", err)
	}
	var observed []string
	st.SetOnFinish(func() {
		rec, err := st.LoadCommitByID(out.ID)
		if err != nil {
			return
		}
		observed = append([]string(nil), rec.Provenance...)
	})
	outDir := filepath.Join(dir, "prov-out-dir")
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outDir, "out.txt"), []byte("result"), 0o644); err != nil {
		t.Fatal(err)
	}
	rec := &jobRec{ID: "prov-job", Pipeline: repo, State: stateSuccess,
		InputCommits: []string{in.ID}, OutputCommit: out.ID, Started: now(), Finished: now()}
	if err := d.saveJob(rec); err != nil {
		t.Fatalf("save job: %v", err)
	}
	pl := pipelineRec{Pipeline: client.Pipeline{Name: repo}, State: stateRunning, Version: 1}
	fin, err := d.publishTerminalOutput(pl, rec, out, outDir, false, false, nil)
	if err != nil {
		t.Fatalf("publish terminal output: %v", err)
	}
	if !fin.Finished {
		t.Fatalf("published commit %s is not finished", fin.ID)
	}
	if !containsEntry(fin.Provenance, in.ID) {
		t.Fatalf("published commit provenance = %v, want the job input %s", fin.Provenance, in.ID)
	}
	if !containsEntry(observed, in.ID) {
		t.Fatalf("onFinish observed provenance %v, want the job input %s", observed, in.ID)
	}
	stored, err := st.LoadCommitByID(fin.ID)
	if err != nil {
		t.Fatalf("reload published commit: %v", err)
	}
	if !stored.Finished || !containsEntry(stored.Provenance, in.ID) {
		t.Fatalf("stored published commit provenance = %v (finished %t), want %s",
			stored.Provenance, stored.Finished, in.ID)
	}
}

// TestPropagationUsesPersistedRequest — a trigger fired by one side of a
// cross must propagate a failure produced by the request's *other* input
// head (resolved from the persisted request), and rapid commits must not
// attach an older failed revision's job to a request that consumes a newer
// successful one.
func TestPropagationUsesPersistedRequest(t *testing.T) {
	d, st, _ := newPublicationTestDaemon(t)
	newPublicationTestRepo(t, st, "up")
	newPublicationTestRepo(t, st, "side")
	newPublicationTestRepo(t, st, "q-cross")

	u1 := commitTestRevision(t, st, "up", "master", map[string]string{"u.txt": "u1\n"})
	// u1 was produced by a failed job: the failure record is the authority
	// for propagation, not the branch head
	if err := d.saveJob(&jobRec{ID: "up-fail", Pipeline: "up-pipe", State: stateFailure,
		Reason: "transform exited 1", OutputCommit: u1.ID, Started: now(), Finished: now()}); err != nil {
		t.Fatalf("save failed producing job: %v", err)
	}
	e1 := commitTestRevision(t, st, "side", "master", map[string]string{"e.txt": "e1\n"})

	q := &pipelineRec{
		Pipeline: client.Pipeline{
			Name:      "q-cross",
			Transform: &client.Transform{Image: "alpine"},
			Input: &client.Input{Cross: []client.Input{
				{Name: "up", Repo: "up", Glob: "/*"},
				{Name: "side", Repo: "side", Glob: "/*"},
			}},
		},
		State: stateRunning, Version: 1,
	}
	if err := d.savePipeline(q); err != nil {
		t.Fatalf("save pipeline: %v", err)
	}

	// Trigger on the side commit: the request pairs the anchored e1 with
	// up's current head u1, whose producing job failed.
	e1cm, err := st.InspectCommit(e1.ID)
	if err != nil {
		t.Fatalf("inspect side commit: %v", err)
	}
	d.triggerForCommit(e1cm)

	j := waitPublicationJob(t, d, "q-cross")
	if j.State != stateFailure {
		t.Fatalf("job state = %s (%q), want failure propagated from the request's failed input head", j.State, j.Reason)
	}
	if !strings.HasPrefix(j.Reason, "upstream job up-fail failed: transform exited 1") {
		t.Fatalf("job reason = %q, want the failed producing job named from the request", j.Reason)
	}
	if j.ExecutionStarted != "" {
		t.Fatalf("propagated job executed (ExecutionStarted %q); it must not run work", j.ExecutionStarted)
	}
	// The terminal job record is durable before the empty output commit is
	// opened/linked/finished. Wait for the durable OutputCommit link and
	// publication instead of racing the two-step propagated settlement.
	deadline := time.Now().Add(10 * time.Second)
	var outID string
	for time.Now().Before(deadline) {
		cur, lerr := d.loadJobRec(j.ID)
		if lerr == nil && cur.OutputCommit != "" {
			outID = cur.OutputCommit
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if outID == "" {
		t.Fatal("propagated failure published no output commit; the DAG must stay continuous")
	}
	var out *store.CommitRec
	for time.Now().Before(deadline) {
		out, err = st.LoadCommitByID(outID)
		if err == nil && out.Finished {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err != nil {
		t.Fatalf("load propagated output: %v", err)
	}
	if out == nil || !out.Finished {
		t.Fatalf("propagated output %s is not finished", outID)
	}
	for _, want := range []string{u1.ID, e1.ID} {
		if !containsEntry(out.Provenance, want) {
			t.Fatalf("propagated output provenance = %v, want the request input %s", out.Provenance, want)
		}
	}

	// Rapid heads: up advances to u2, produced by a successful job. A new
	// request for the same side commit must pair with u2, and the older
	// failed u1 must not fail it.
	u2 := commitTestRevision(t, st, "up", "master", map[string]string{"u2.txt": "u2\n"})
	if err := d.saveJob(&jobRec{ID: "up-ok", Pipeline: "up-pipe", State: stateSuccess,
		OutputCommit: u2.ID, Started: now(), Finished: now()}); err != nil {
		t.Fatalf("save successful producing job: %v", err)
	}
	heads := d.pairHeadsForCommit(q.Pipeline.Input, e1cm)
	req := newJobRec(*q, heads, "probe")
	if !containsEntry(req.InputCommits, u2.ID) {
		t.Fatalf("rapid-head request inputs = %v, want the newer head %s", req.InputCommits, u2.ID)
	}
	if containsEntry(req.InputCommits, u1.ID) {
		t.Fatalf("rapid-head request inputs = %v contain the superseded failed revision %s", req.InputCommits, u1.ID)
	}
	if got := d.propagatedFailure(req.InputCommits); got != "" {
		t.Fatalf("propagated failure = %q for request %v, want none: the newer head's producing job succeeded and the older failure is not consumed",
			got, req.InputCommits)
	}
	// The same resolver still names the failure when the request really
	// holds the failed revision.
	if got := d.propagatedFailure([]string{u1.ID, e1.ID}); !strings.HasPrefix(got, "upstream job up-fail failed:") {
		t.Fatalf("propagated failure for the failed request = %q, want it to name up-fail", got)
	}

	// Deterministic producing-job resolution, independent of record
	// iteration order: a duplicate record for the same output commit does
	// not change which job is selected when one of them failed.
	if err := d.saveJob(&jobRec{ID: "up-fail-dup", Pipeline: "up-pipe", State: stateFailure,
		Reason: "duplicate record", OutputCommit: u1.ID, Started: now(), Finished: now()}); err != nil {
		t.Fatalf("save duplicate producing job: %v", err)
	}
	for range 3 {
		got, ok := d.jobByOutput(u1.ID)
		if !ok || got.ID != "up-fail" {
			t.Fatalf("jobByOutput(%s) = %q, %t; want the deterministic smallest-id producer up-fail", u1.ID, got.ID, ok)
		}
	}
	if _, ok := d.jobByOutput(""); ok {
		t.Fatal("jobByOutput(\"\") matched a job; an absent output commit must never resolve a producer")
	}
}
