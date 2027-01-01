package main

import (
	"testing"

	"sandman/client"
)

// TestLiveInFlightJobDedupViewExcludesPriorJobOutcomes is the regression
// for GH #47: a new in-flight job over datums a prior killed job left in the
// pipeline-wide dedup table must report queued/running datums as not done,
// never inherit the prior failed/success outcomes.
func TestLiveInFlightJobDedupViewExcludesPriorJobOutcomes(t *testing.T) {
	d := newExplainTestDaemon(t)
	incrementalTestPipeline(t, d, "p")
	if err := d.saveDedup("p", map[string]datumState{
		"prior-failed":  {Hash: "hp1", Outcome: stateFailed, Reason: reasonJobCancelled, ProducerJobID: "job-prior", ProcessTime: 100},
		"prior-success": {Hash: "hp2", Outcome: stateSuccess, ProducerJobID: "job-prior", ProcessTime: 50},
		"skip":          {Hash: "hs", Outcome: stateSuccess, ProducerJobID: "job-prior", ProcessTime: 30},
		"done":          {Hash: "hd", Outcome: stateSuccess, ProducerJobID: "job-new", ProcessTime: 4},
		"running":       {Hash: "hr", ProducerJobID: "job-new"},
	}); err != nil {
		t.Fatalf("seed dedup: %v", err)
	}
	rec := &jobRec{
		ID: "job-new", Pipeline: "p", State: stateRunning, Version: 1,
		Started: "2026-01-02T00:00:00Z",
		DatumIDs: []string{
			"prior-failed", "prior-success", "skip", "skip-absent",
			"done", "running", "queued",
		},
		DatumStates: map[string]string{"skip": stateSkipped, "skip-absent": stateSkipped},
	}
	if err := d.saveJob(rec); err != nil {
		t.Fatalf("save in-flight job: %v", err)
	}
	loaded, err := d.loadJobRec("job-new")
	if err != nil {
		t.Fatalf("load job: %v", err)
	}

	progress := d.jobProgress(loaded, []client.WorkerStatus{{Datum: "running"}})
	if progress.Total != 7 || progress.Done != 3 || progress.Failed != 0 ||
		progress.Running != 1 || progress.Queued != 3 {
		t.Fatalf("progress = %+v, want total=7 done=3 failed=0 running=1 queued=3", progress)
	}
	if progress.AvgProcessTime != 4 {
		t.Fatalf("avgProcessTime = %v, want 4 (current-job datum only)", progress.AvgProcessTime)
	}

	page, err := d.listDatums("job-new", 0, 0)
	if err != nil {
		t.Fatalf("list datums: %v", err)
	}
	states := map[string]string{}
	for _, dt := range page.Datums {
		states[dt.ID] = dt.State
	}
	want := map[string]string{
		"prior-failed":  stateRunning,
		"prior-success": stateRunning,
		"skip":          stateSkipped,
		"skip-absent":   stateSkipped,
		"done":          stateSuccess,
		"running":       stateRunning,
		"queued":        stateRunning,
	}
	for id, state := range want {
		if states[id] != state {
			t.Fatalf("datum %s state = %q, want %q (all=%v)", id, states[id], state, states)
		}
	}

	for _, id := range []string{"prior-failed", "prior-success", "queued"} {
		insp, err := d.inspectDatum("job-new", id)
		if err != nil {
			t.Fatalf("inspect queued datum %s: %v", id, err)
		}
		if insp.State != stateRunning {
			t.Fatalf("inspect queued datum %s state = %q, want %q", id, insp.State, stateRunning)
		}
	}
	insp, err := d.inspectDatum("job-new", "skip-absent")
	if err != nil {
		t.Fatalf("inspect skipped datum: %v", err)
	}
	if insp.State != stateSkipped {
		t.Fatalf("inspect skipped datum state = %q, want %q", insp.State, stateSkipped)
	}
}
