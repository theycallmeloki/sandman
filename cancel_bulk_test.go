package main

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"sandman/client"
	"sandman/internal/store"
)

// TestCancelLargeQueuedJobSettlesInOnePass — cancelling a job with a large
// queued datum set must not settle every queued datum through an individual
// full dedup snapshot. The old path wrote the pipeline dedup table once per
// cancelled datum, so a 5k-datum queue took minutes to drain and held the
// pipeline gate. With cancellation already requested, runDatums must return
// promptly and leave all queued datums failed/cancelled in the dedup table.
func TestCancelLargeQueuedJobSettlesInOnePass(t *testing.T) {
	dir := t.TempDir()
	d := &daemon{
		state:   dir,
		store:   store.New(filepath.Join(dir, "store")),
		runner:  &processRunner{},
		running: map[string]*runningJob{},
	}
	const jobID = "cancel-bulk-job"
	if err := os.MkdirAll(d.jobDir(jobID), 0o755); err != nil {
		t.Fatal(err)
	}
	rj := &runningJob{cancelCh: make(chan struct{})}
	rj.cancelled.Store(true)
	close(rj.cancelCh)
	jx := &jobExec{
		d:     d,
		id:    jobID,
		rj:    rj,
		dedup: map[string]datumState{},
		pl: pipelineRec{Pipeline: client.Pipeline{
			Name:      "cancel-bulk",
			Transform: &client.Transform{},
		}},
	}
	const n = 5004
	todo := make([]datum, n)
	for i := range n {
		todo[i] = datum{ID: fmt.Sprintf("d%04d", i), Hash: "hash"}
	}

	start := time.Now()
	failed := d.runDatums(jx, todo)
	elapsed := time.Since(start)
	if !failed {
		t.Fatal("cancelled job with queued datums returned failed=false")
	}
	// One bulk dedup write for 5k datums is milliseconds; the old per-datum
	// snapshot loop is orders of magnitude slower.
	if elapsed > 5*time.Second {
		t.Fatalf("cancelled %d queued datums took %v; cancellation is settling datums one by one", n, elapsed)
	}
	if len(jx.dedup) != n {
		t.Fatalf("dedup entries = %d, want %d", len(jx.dedup), n)
	}
	for _, dt := range todo {
		st, ok := jx.dedup[dt.ID]
		if !ok || st.Outcome != stateFailed || st.Reason != reasonJobCancelled || st.ProducerJobID != jobID {
			t.Fatalf("cancelled datum %s = %+v, want failed/%s for %s", dt.ID, st, reasonJobCancelled, jobID)
		}
	}
}

// TestRestartStaleJobManifestDoesNotReadLiveDedup — startup recovery must
// build a stale job's manifest from durable job evidence only. Loading the
// pipeline dedup table in buildJobManifest made restart parse a large dedup
// JSON once per stale job.
func TestRestartStaleJobManifestDoesNotReadLiveDedup(t *testing.T) {
	d, _, dir := ibNewDaemon(t)
	const pipeline = "restart-bounded"
	const jobID = "restart-bounded-job"
	rec := &jobRec{
		ID:       jobID,
		Pipeline: pipeline,
		State:    stateRunning,
		DatumIDs: []string{"d1"},
		Started:  now(),
	}
	if err := d.saveJob(rec); err != nil {
		t.Fatalf("save running job: %v", err)
	}
	if err := d.saveDedup(pipeline, map[string]datumState{
		"d1": {Hash: "h1", Outcome: stateSuccess, ProducerJobID: "previous-job"},
	}); err != nil {
		t.Fatalf("seed live dedup: %v", err)
	}

	d2 := &daemon{
		state:   dir,
		name:    "restart-recovery",
		store:   store.New(filepath.Join(dir, "store")),
		runner:  &processRunner{},
		running: map[string]*runningJob{},
	}
	t.Cleanup(func() { waitTerminalDeliveries(t, d2) })
	d2.markStaleJobsFailed()

	got, err := d2.loadJobRec(jobID)
	if err != nil {
		t.Fatalf("load recovered job: %v", err)
	}
	if got.State != stateFailure || got.Reason != reasonDaemonRestarted {
		t.Fatalf("recovered job = state %q reason %q, want %q/%q", got.State, got.Reason, stateFailure, reasonDaemonRestarted)
	}
	if got.Manifest == nil {
		t.Fatal("recovered job has no manifest")
	}
	if len(got.Manifest.DatumResults) != 0 {
		t.Fatalf("restart manifest pulled live dedup datum results: %+v", got.Manifest.DatumResults)
	}
}
