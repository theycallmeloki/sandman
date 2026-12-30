package main

// Pipeline record state transitions, serialized under pipelineRecMu. These
// helpers mutate the pipeline's scheduling/health state or last quality on
// non-stopped records; they are separate from job-record lifecycle.

import (
	"log"
	"strings"

	"sandman/client"
	jobrecord "sandman/internal/jobs/record"
)

// markPipelineFailed records a pipeline-level failure with a reason; the
// pipeline stops scheduling until repaired.
func (d *daemon) markPipelineFailed(name, reason string) {
	d.runtime().pipelineRecMu.Lock()
	defer d.runtime().pipelineRecMu.Unlock()
	if rec, err := d.loadPipeline(name); err == nil && !rec.Stopped {
		rec.State = stateFailure
		rec.Reason = reason
		if err := d.persistPipeline(rec, "failure state"); err != nil {
			// persistPipeline logged the failed write.
			log.Printf("pipeline %s: failure state persistence: %v", rec.Pipeline.Name, err)
		}
	}
}

// markPipelineCrashed records that a pipeline's execution environment
// could not be provisioned: the pipeline transitions to the crashed state
// with a non-empty recorded reason rather than hanging in a running
// state, and the system keeps retrying provisioning until the crash
// converges. The reason is queryable through pipeline inspection.
func (d *daemon) markPipelineCrashed(name, reason string) {
	d.runtime().pipelineRecMu.Lock()
	defer d.runtime().pipelineRecMu.Unlock()
	if rec, err := d.loadPipeline(name); err == nil && !rec.Stopped {
		rec.State = stateCrashed
		rec.Reason = reason
		if err := d.persistPipeline(rec, "crashed state"); err != nil {
			// persistPipeline logged the failed write.
			log.Printf("pipeline %s: crashed state persistence: %v", rec.Pipeline.Name, err)
		}
	}
}

// markPipelineRunning clears the placement-outage crash once a host bearing
// the pipeline's label has registered: the crashed state was only the
// unplaced outage, and placement has become possible again.
func (d *daemon) markPipelineRunning(name string) {
	d.runtime().pipelineRecMu.Lock()
	defer d.runtime().pipelineRecMu.Unlock()
	if rec, err := d.loadPipeline(name); err == nil && rec.State == stateCrashed {
		rec.State = stateRunning
		rec.Reason = ""
		if err := d.persistPipeline(rec, "running state"); err != nil {
			// persistPipeline logged the failed write.
			log.Printf("pipeline %s: running state persistence: %v", rec.Pipeline.Name, err)
		}
	}
}

// recordPipelineQuality records the latest live quality-gate outcome on the
// pipeline record without changing its scheduling state. Historical,
// manual, and policy-isolated executions never call this path, so live
// pipeline health/metadata is isolated from replay/backfill quality failures.
func (d *daemon) recordPipelineQuality(name string, q *client.JobQuality) {
	if name == "" || q == nil {
		return
	}
	d.runtime().pipelineRecMu.Lock()
	defer d.runtime().pipelineRecMu.Unlock()
	rec, err := d.loadPipeline(name)
	if err != nil {
		return
	}
	rec.LastQuality = jobrecord.CloneQuality(q)
	if err := d.persistPipeline(rec, "quality status"); err != nil {
		log.Printf("pipeline %s: quality status persistence: %v", rec.Pipeline.Name, err)
	}
}

// clearPipelineFailure clears a pipeline's failure state when the reason
// starts with the given prefix: the failure was a per-event condition
// (e.g. an uncloneable git repository — the repository becoming cloneable
// again is the recovery signal) rather than a persistent structural one
// (output repository missing) that stays failed until an explicit repair.
// It reports whether the state was cleared.
func (d *daemon) clearPipelineFailure(name, reasonPrefix string) bool {
	d.runtime().pipelineRecMu.Lock()
	defer d.runtime().pipelineRecMu.Unlock()
	if rec, err := d.loadPipeline(name); err == nil && rec.State == stateFailure && strings.HasPrefix(rec.Reason, reasonPrefix) {
		rec.State = stateRunning
		rec.Reason = ""
		if err := d.persistPipeline(rec, "cleared failure"); err != nil {
			// persistPipeline logged the failed write; report no durable clear.
			return false
		}
		return true
	}
	return false
}
