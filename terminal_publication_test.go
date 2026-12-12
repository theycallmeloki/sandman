package main

// The terminal publication path is shared by a job's three settlement
// shapes — success, execution failure, and a failure propagated from an
// upstream stage — so none of them can publish an unprovenanced output or
// forget to notify downstream. Killed and manual runs are the explicit
// exceptions: they publish their terminal revision (the DAG stays
// continuous) but never notify. These tests exercise the helper directly,
// with a downstream pipeline whose missing context pack refuses dispatch,
// or which settles immediately from the propagated failure, so the
// notification is observable without a container runtime.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"sandman/client"
	"sandman/internal/store"
)

// terminalFixture is one publishing job's world: an input revision, an
// open output commit, and a downstream pipeline consuming the output repo.
type terminalFixture struct {
	d   *daemon
	st  *store.Store
	dir string
	pl  pipelineRec
	in  client.Commit
	out client.Commit
}

const terminalDownstream = "pub-down"

// newTerminalFixture builds the fixture. requires controls whether the
// downstream pipeline refuses dispatch synchronously (a missing context
// pack) or runs the job for real — the latter is used for a propagated
// failure, which executes the propagated branch without any input work.
func newTerminalFixture(t *testing.T, requires bool) terminalFixture {
	t.Helper()
	dir := t.TempDir()
	st := store.New(filepath.Join(dir, "store"))
	d := &daemon{state: dir, store: st, name: "test", running: map[string]*runningJob{}}
	for _, repo := range []string{"pub-in", "pub-out", terminalDownstream} {
		if err := st.CreateRepo(repo); err != nil {
			t.Fatalf("create repo %s: %v", repo, err)
		}
	}
	start, err := st.StartCommit("pub-in", "master", "")
	if err != nil {
		t.Fatalf("start input commit: %v", err)
	}
	if err := st.OverwriteFile(start.ID, "in.txt", []byte("input")); err != nil {
		t.Fatalf("write input: %v", err)
	}
	in, err := st.FinishCommit(start.ID, "", false)
	if err != nil {
		t.Fatalf("finish input commit: %v", err)
	}

	down := &pipelineRec{
		Pipeline: client.Pipeline{
			Name:      terminalDownstream,
			Transform: &client.Transform{Image: "alpine"},
			Input:     &client.Input{Name: "pub-out", Repo: "pub-out", Branch: "master", Glob: "/*"},
		},
		State:   stateRunning,
		Version: 1,
	}
	if requires {
		// a syntactically valid pack that does not resolve: spawnJob
		// records the refused job synchronously, so the trigger's
		// notification is observable with no runner involved.
		down.Pipeline.Requires = &client.ContextRequires{Pack: "absent-pack@master", Subject: "subject"}
	}
	if err := d.savePipeline(down); err != nil {
		t.Fatalf("save downstream pipeline: %v", err)
	}

	out, err := st.StartCommit("pub-out", "master", "")
	if err != nil {
		t.Fatalf("start output commit: %v", err)
	}
	// The test's TempDir cleanup is registered before this one. Wait for
	// publication deliveries before the directory is removed: a downstream
	// job can publish its terminal revision just after the test stops
	// looking, and the delivery file must not race RemoveAll.
	t.Cleanup(func() { waitTerminalDeliveries(t, d) })
	return terminalFixture{
		d: d, st: st, dir: dir,
		pl:  pipelineRec{Pipeline: client.Pipeline{Name: "pub-out"}, State: stateRunning, Version: 1},
		in:  in,
		out: out,
	}
}

// waitTerminalDeliveries drains the publication journal's in-flight state so
// a test's temp directory is not removed under an asynchronous delivery.
func waitTerminalDeliveries(t *testing.T, d *daemon) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		deliveryClaims.Lock()
		active := len(deliveryClaims.ids) > 0
		deliveryClaims.Unlock()
		if !active {
			for _, rec := range d.allCommitDeliveries() {
				if rec.State == deliveryPending || rec.State == deliveryDelivering {
					active = true
					break
				}
			}
		}
		if !active {
			// A downstream job records its terminal state before it publishes
			// that terminal revision. Stay here until the job leaves the
			// registry: the publication (and its delivery file) follows.
			d.jobsMu.Lock()
			active = len(d.running) > 0
			d.jobsMu.Unlock()
		}
		if !active {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("deliveries still active during cleanup: %+v", d.allCommitDeliveries())
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// terminalJob records (and saves) the job whose terminal output is being
// published. The helper's callers save the terminal record first; the
// downstream trigger reads it to decide whether the output propagates a
// failure.
func (f terminalFixture) terminalJob(t *testing.T, state, reason string, manual bool) *jobRec {
	t.Helper()
	rec := &jobRec{
		ID:           "pub-job",
		Pipeline:     "pub-out",
		State:        state,
		Reason:       reason,
		Manual:       manual,
		Started:      now(),
		Finished:     now(),
		InputCommits: []string{f.in.ID},
		OutputCommit: f.out.ID,
	}
	if err := f.d.saveJob(rec); err != nil {
		t.Fatalf("save terminal job: %v", err)
	}
	return rec
}

func (f terminalFixture) writeOutput(t *testing.T, name, content string) string {
	t.Helper()
	dir := filepath.Join(f.dir, "out")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

// assertPublished pins the publication contract: the commit is finished
// and carries the producing job's input as provenance.
func (f terminalFixture) assertPublished(t *testing.T, id string) *store.CommitRec {
	t.Helper()
	cm, err := f.st.LoadCommitByID(id)
	if err != nil {
		t.Fatalf("load terminal commit: %v", err)
	}
	if !cm.Finished {
		t.Fatalf("terminal output commit %s is not finished", id)
	}
	found := false
	for _, p := range cm.Provenance {
		if p == f.in.ID {
			found = true
		}
	}
	if !found {
		t.Fatalf("terminal output commit provenance = %v, want the job input %s", cm.Provenance, f.in.ID)
	}
	return cm
}

// downstreamJob returns the recorded downstream job, if any.
func (f terminalFixture) downstreamJob(t *testing.T) (client.Job, bool) {
	t.Helper()
	for _, j := range f.d.mustListJobs() {
		if j.Pipeline == terminalDownstream {
			return j, true
		}
	}
	return client.Job{}, false
}

// awaitDownstreamSettled waits for the downstream job's terminal record —
// a propagated-failure job runs its short-circuit in a goroutine.
func (f terminalFixture) awaitDownstreamSettled(t *testing.T) client.Job {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if j, ok := f.downstreamJob(t); ok && j.Finished != "" {
			return j
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("downstream pipeline %s never recorded a terminal job", terminalDownstream)
	return client.Job{}
}

func TestTerminalPublication(t *testing.T) {
	t.Run("success", func(t *testing.T) {
		f := newTerminalFixture(t, true)
		outDir := f.writeOutput(t, "out.txt", "result")
		rec := f.terminalJob(t, stateSuccess, "", false)

		fin, err := f.d.publishTerminalOutput(f.pl, rec, f.out, outDir, false, false, nil)
		if err != nil {
			t.Fatalf("publish success: %v", err)
		}
		f.assertPublished(t, fin.ID)
		if b, err := f.st.GetFile(fin.ID, "out.txt"); err != nil || string(b) != "result" {
			t.Fatalf("output file = %q, %v; want %q", b, err, "result")
		}
		j, ok := f.downstreamJob(t)
		if !ok {
			t.Fatal("successful terminal output did not notify downstream")
		}
		if len(j.InputCommits) != 1 || j.InputCommits[0] != fin.ID {
			t.Fatalf("downstream job inputs = %v, want the published commit %s", j.InputCommits, fin.ID)
		}
	})

	t.Run("execution failure", func(t *testing.T) {
		f := newTerminalFixture(t, false)
		rec := f.terminalJob(t, stateFailure, "transform exited 1", false)

		fin, err := f.d.publishTerminalOutput(f.pl, rec, f.out, "", true, false, nil)
		if err != nil {
			t.Fatalf("publish failure: %v", err)
		}
		f.assertPublished(t, fin.ID)
		j := f.awaitDownstreamSettled(t)
		if j.State != stateFailure {
			t.Fatalf("downstream job state = %s, want failure", j.State)
		}
		if !strings.HasPrefix(j.Reason, "upstream job ") {
			t.Fatalf("downstream job reason = %q, want an upstream-job propagation", j.Reason)
		}
	})

	t.Run("propagated failure", func(t *testing.T) {
		f := newTerminalFixture(t, false)
		rec := f.terminalJob(t, stateFailure, "upstream job prev failed: transform exited 1", false)

		fin, err := f.d.publishTerminalOutput(f.pl, rec, f.out, "", true, false, nil)
		if err != nil {
			t.Fatalf("publish propagated failure: %v", err)
		}
		f.assertPublished(t, fin.ID)
		j := f.awaitDownstreamSettled(t)
		if j.State != stateFailure {
			t.Fatalf("downstream job state = %s, want failure", j.State)
		}
		if !strings.HasPrefix(j.Reason, "upstream job ") {
			t.Fatalf("downstream job reason = %q, want an upstream-job propagation", j.Reason)
		}
	})

	t.Run("killed", func(t *testing.T) {
		f := newTerminalFixture(t, false)
		rec := f.terminalJob(t, stateKilled, reasonJobCancelled, false)

		fin, err := f.d.publishTerminalOutput(f.pl, rec, f.out, "", true, true, nil)
		if err != nil {
			t.Fatalf("publish killed: %v", err)
		}
		// a killed job's empty output is not a processing event, but the
		// revision is still published with its provenance
		f.assertPublished(t, fin.ID)
		if j, ok := f.downstreamJob(t); ok {
			t.Fatalf("killed terminal output notified downstream: %+v", j)
		}
	})

	t.Run("manual", func(t *testing.T) {
		f := newTerminalFixture(t, false)
		outDir := f.writeOutput(t, "out.txt", "manual")
		rec := f.terminalJob(t, stateSuccess, "", true)

		fin, err := f.d.publishTerminalOutput(f.pl, rec, f.out, outDir, false, false, nil)
		if err != nil {
			t.Fatalf("publish manual: %v", err)
		}
		f.assertPublished(t, fin.ID)
		if b, err := f.st.GetFile(fin.ID, "out.txt"); err != nil || string(b) != "manual" {
			t.Fatalf("manual output file = %q, %v; want %q", b, err, "manual")
		}
		if j, ok := f.downstreamJob(t); ok {
			t.Fatalf("manual terminal output notified downstream: %+v", j)
		}
	})
}
