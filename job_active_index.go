package main

// Active-job index, cross-pairing consistency, and provenance expansion
// wrappers over internal/scheduler and the output-job index.

import (
	"sandman/client"
	"sandman/internal/scheduler"
)

// activeJobKey identifies an active job by its pipeline and its exact input
// set. The key's canonicalization and the index live in internal/scheduler.
type activeJobKey = scheduler.ExactInputKey

// makeActiveJobKey canonicalizes a pipeline's input set: empty ids are absent
// sides, order carries no meaning, and a revision repeated on two sides is
// one input.
func makeActiveJobKey(pipeline string, inputCommits []string) activeJobKey {
	return scheduler.NewExactInputKey(pipeline, inputCommits)
}

// activeJobs returns this daemon's active-job index. The index type and its
// semantics live in internal/scheduler.
func (d *daemon) activeJobs() *scheduler.ActiveIndex {
	return &d.runtime().activeJobs
}

// observeActiveJob mirrors a saved record into the index: queued/running
// claims the record's current key (dropping any previous key when an input
// set changed), terminal releases it.
func (d *daemon) observeActiveJob(rec *jobRec) {
	active := rec.State == stateRunning || rec.State == stateQueued
	d.activeJobs().Observe(rec.ID, rec.Pipeline, rec.InputCommits, active)
}

// rebuildActiveJobIndex reconstructs the active-job index from the
// durable job records (startup, before the trigger path accepts work).
func (d *daemon) rebuildActiveJobIndex() {
	d.activeJobs().Rebuild(d.mustListJobs())
}

// hasRunningJobWithInputs reports whether the pipeline already has a
// non-terminal job consuming exactly this input set — the guard against
// duplicate pairing jobs when two input sides' commits land together. It
// consults the in-memory active-job index only; historical job records
// are never scanned on the trigger path.
func (d *daemon) hasRunningJobWithInputs(pipeline string, heads []client.Commit) bool {
	ids := make([]string, 0, len(heads))
	for _, h := range heads {
		if h.ID != "" {
			ids = append(ids, h.ID)
		}
	}
	return d.activeJobs().Contains(pipeline, ids)
}

// crossPairingConsistent reports whether a cross pairing's sides reference
// each source branch at exactly one revision. Two sides deriving from the
// same source must pair at the same source revision — pairing a fresh
// commit with the other side's stale head would process a mismatched
// revision pair and is deferred until the catch-up trigger forms the
// coherent pairing. The rule yields exactly one downstream commit per
// source revision, never one per dependency path, at every stage of a DAG
// with multiple provenance routes or a diamond, so the downstream diff
// always sees matched revisions. Disjoint sources are always consistent.
func (d *daemon) crossPairingConsistent(heads []client.Commit) bool {
	sources := map[string]string{} // repo+branch → source commit
	for _, h := range heads {
		if h.ID == "" {
			continue // an empty side contributes no source
		}
		for _, leaf := range d.provenanceOf(h.ID, map[string]bool{}) {
			rec, err := d.store.LoadCommitByID(leaf)
			if err != nil {
				continue
			}
			key := rec.Repo + "/" + rec.Branch
			if prev, ok := sources[key]; ok && prev != leaf {
				return false
			}
			sources[key] = leaf
		}
	}
	return true
}

// provenanceOf expands a commit to the leaf source commits it derives
// from: the commit itself when no job produced it, otherwise its producing
// job's inputs, recursively.
func (d *daemon) provenanceOf(commitID string, seen map[string]bool) []string {
	if seen[commitID] {
		return nil
	}
	seen[commitID] = true
	if j, ok := d.jobByOutput(commitID); ok {
		var out []string
		for _, ic := range j.InputCommits {
			out = append(out, d.provenanceOf(ic, seen)...)
		}
		return out
	}
	return []string{commitID}
}
