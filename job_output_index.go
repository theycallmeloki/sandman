package main

// Output-commit job lookup and the rebuildable output-job index wrapper.

import (
	"sandman/client"
	"sandman/internal/scheduler"
)

func (d *daemon) mustListJobs() []client.Job {
	jobs, _ := d.listJobs()
	return jobs
}

// jobByOutput finds the job that produced a commit, if any. Commits with
// no producing job — user commits and spec commits — are not failures.
// Resolution reads only the output-commit index and the indexed job's
// record, never a branch head and never job history: the producing job of
// a revision is fixed when that revision is published and cannot be
// substituted by a newer one. When several records name the same output
// commit (a repaired or duplicated record), the smallest job id wins, so
// every caller — the failure propagation and the provenance walk —
// resolves the same job regardless of directory iteration order.
func (d *daemon) jobByOutput(commitID string) (client.Job, bool) {
	if commitID == "" {
		return client.Job{}, false
	}
	idx := d.outputJobs()
	for {
		id, ok := idx.Smallest(commitID)
		if !ok {
			return client.Job{}, false
		}
		rec, err := d.loadJobRec(id)
		if err != nil {
			// the record was removed behind the index (an explicit delete
			// that bypassed saveJob): drop the stale entry and fall through
			// to the next duplicate producer, if any.
			idx.Remove(id)
			continue
		}
		return rec.Listing(), true
	}
}

// outputJobs returns this daemon's output-commit index. The index type and
// its semantics live in internal/scheduler.
func (d *daemon) outputJobs() *scheduler.OutputIndex {
	return &d.runtime().outputJobs
}

// observeOutputJob mirrors one saved record's output link into the index. A
// record with no output commit (still running, or a failed job that never
// published) occupies no output key but is still tracked so a later save can
// move it.
func (d *daemon) observeOutputJob(rec *jobRec) {
	d.outputJobs().Observe(rec.ID, rec.OutputCommit)
}

// rebuildOutputJobIndex reconstructs the output index from the durable job
// records (startup, before any provenance lookup runs).
func (d *daemon) rebuildOutputJobIndex() {
	d.outputJobs().Rebuild(d.mustListJobs())
}

// propagatedFailure resolves the upstream failure a job inherits from its
// persisted execution request: the producing job of each commit in the
// request, in request order. The request's commit set is fixed at trigger
// time (InputCommits), so a branch head that advanced afterwards can never
// attach a newer revision's job to this one, and a revision the job does
// not consume can never fail it. The first failed producer in request
// order is the cause; a request commit no job produced is not a failure.
func (d *daemon) propagatedFailure(inputs []string) string {
	seen := map[string]bool{}
	for _, id := range inputs {
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		j, ok := d.jobByOutput(id)
		if !ok || j.State != stateFailure {
			continue
		}
		return "upstream job " + j.ID + " failed: " + j.Reason
	}
	return ""
}
