package main

// Job record persistence: the single durable job-record writer, its
// error-propagating and worker-facing wrappers, and the job.json reader.

import (
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
)

func (d *daemon) jobDir(id string) string {
	return filepath.Join(d.state, "jobs", id)
}

func (d *daemon) loadJobRec(id string) (*jobRec, error) {
	b, err := os.ReadFile(filepath.Join(d.jobDir(id), "job.json"))
	if err != nil {
		return nil, err
	}
	return decodeJobRec(b)
}

func (d *daemon) saveJob(rec *jobRec) (err error) {
	defer func() {
		if err != nil && !jobIsHistoricalRec(rec) {
			// Historical executions isolate health/pipeline-level
			// mutations, including metadata failure counters.
			d.recordMetadataWriteFailure()
		}
	}()
	// A persisted plan must be valid and carry its recorded identity hash
	// before any manifest or record bytes are derived from it.
	if rec.ExecutionPlan != nil {
		if err := rec.ExecutionPlan.Validate(); err != nil {
			return fmt.Errorf("job %s: invalid executionPlan: %w", rec.ID, err)
		}
		hash := rec.ExecutionPlan.IdentityHash()
		if hash == "" {
			return fmt.Errorf("job %s: executionPlan has no identity hash", rec.ID)
		}
		if rec.ExecutionPlanHash != "" && rec.ExecutionPlanHash != hash {
			return fmt.Errorf("job %s: executionPlanHash mismatch: got %s, want %s", rec.ID, rec.ExecutionPlanHash, hash)
		}
		rec.ExecutionPlanHash = hash
	} else if rec.ExecutionPlanHash != "" {
		return fmt.Errorf("job %s: executionPlanHash is present without executionPlan", rec.ID)
	}
	// Stamp the job's published output commit onto each recorded per-datum
	// result that does not already carry one. The per-datum mapping stays
	// owned by this job; a carried replay result keeps its original source
	// fields and only gains this job's output commit when it had none.
	if rec.OutputCommit != "" {
		for id, st := range rec.DatumResults {
			if st.OutputCommit == "" {
				st.OutputCommit = rec.OutputCommit
				rec.DatumResults[id] = st
			}
		}
	}
	// Every terminal job carries the explicit three-dimensional outcome
	// and an immutable reproducibility manifest, assigned once and
	// preserved across retries/restarts by subsequent saves.
	if terminalJobState(rec.State) {
		finalizeJobOutcome(rec)
		if rec.Manifest == nil {
			rec.Manifest = d.buildJobManifest(rec)
		}
		if rec.Usage == nil {
			rec.Usage = computeJobUsage(rec)
			if rec.Usage != nil && !jobIsHistoricalRec(rec) {
				if err := d.accumulatePipelineUsage(rec.Pipeline, rec.Usage); err != nil {
					log.Printf("job %s: accumulate pipeline usage: %v", rec.ID, err)
				}
			}
		}
		// Capture declared artifacts before fixing the immutable assessment so
		// its artifact-manifest digest anchors the durable manifest.
		if len(rec.ArtifactDeclarations) > 0 {
			if _, aerr := d.ensureJobArtifacts(rec); aerr != nil {
				log.Printf("job %s: capture artifacts: %v", rec.ID, aerr)
			}
		}
		// The immutable revision assessment is persisted before the terminal
		// job record naming it becomes visible. A persistence/conflict error
		// fails the save closed.
		if err := d.ensureRevisionAssessment(rec); err != nil {
			return err
		}
		// The durable producer disposition is fixed before the terminal job
		// record (and any managed output revision lifecycle) becomes visible.
		if err := d.ensureProducerDisposition(rec); err != nil {
			return err
		}
	}
	b, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	// atomic write: a concurrent reader (the trigger dedup's mustListJobs,
	// flushes, listings) must see the record complete or not at all — a
	// plain WriteFile lets a racing read decode a half-written record and
	// silently drop the job, which makes the duplicate-pairing guard miss
	// (two triggers for the same input set)
	dir := d.jobDir(rec.ID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp := filepath.Join(dir, "job.json.tmp")
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, filepath.Join(dir, "job.json")); err != nil {
		return err
	}
	// mirror the record's activity into the in-memory indexes before any
	// waiter runs: a queue/running record claims its pipeline+input-set
	// key, a terminal record releases it, and a produced output commit is
	// resolvable without rescanning job history. Every state write funnels
	// here, so the trigger's duplicate guard never rescans job history.
	prevOutput := d.outputJobs().Commit(rec.ID)
	d.observeActiveJob(rec)
	d.observeOutputJob(rec)
	d.observeJobIndex(rec)
	// Keep the reverse provenance index fresh after the durable job record
	// (and any assessment/quality/artifact evidence it references) is
	// written. Non-terminal saves that did not move the output link skip the
	// projection to keep datum saves off the evidence path.
	if terminalJobState(rec.State) || rec.OutputCommit != prevOutput {
		d.observeProvenanceForJob(rec, prevOutput)
	}
	// Emit the durable lifecycle event only after the job record write is
	// durable; duplicate state saves collapse onto the same deterministic
	// event identity.
	d.emitJobLifecycleEvent(rec)
	// every job-record change can advance a flush (a new job, a datum
	// state, a terminal transition): wake the blocking waits
	d.stateChanged.signal()
	// Terminal jobs with explicit artifact declarations capture them into
	// durable artifact storage before scratch retention can remove the
	// source. Capture failure is observable through the artifact endpoint
	// (which retries); job persistence itself must not fail because a
	// declared source is absent yet.
	if terminalJobState(rec.State) && len(rec.ArtifactDeclarations) > 0 {
		if _, aerr := d.ensureJobArtifacts(rec); aerr != nil {
			log.Printf("job %s: capture artifacts: %v", rec.ID, aerr)
		}
	}
	return nil
}

// persistJob saves an authoritative job record from a worker or lifecycle
// path that cannot return an error to its caller. A failed write is logged
// with context and, when the pipeline record is writable, recorded as a
// durable pipeline failure so authoritative state loss is observable rather
// than silently swallowed. Callers that can propagate an error (manual run,
// trigger dispatch) use saveJob directly and return the error.
func (d *daemon) persistJob(rec *jobRec, stage string) error {
	if err := d.saveJob(rec); err != nil {
		wrapped := fmt.Errorf("job %s (%s): persist %s: %w", rec.ID, rec.Pipeline, stage, err)
		d.recordPersistenceFailure(rec.Pipeline, wrapped.Error())
		return wrapped
	}
	d.emitJobTerminalNotification(rec)
	return nil
}

// recordPersistenceFailure logs an authoritative write failure and records
// it durably on the pipeline record when that record is writable. It must
// not be called while holding pipelineRecMu.
func (d *daemon) recordPersistenceFailure(pipeline, reason string) {
	log.Printf("persistence failure: %s", reason)
	if pipeline == "" {
		return
	}
	d.runtime().pipelineRecMu.Lock()
	defer d.runtime().pipelineRecMu.Unlock()
	rec, err := d.loadPipeline(pipeline)
	if err != nil || rec.Stopped {
		return
	}
	rec.State = stateFailure
	rec.Reason = reason
	if err := d.savePipeline(rec); err != nil {
		d.recordMetadataWriteFailure()
		log.Printf("persistence failure: pipeline %s: record failed state: %v", pipeline, err)
	}
}
