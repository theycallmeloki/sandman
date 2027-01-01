package main

// The daemon coordinates job saves and deletions with evidence, indexes,
// lifecycle events, and worker notifications.

import (
	"fmt"
	"log"
	"os"

	jobrecord "sandman/internal/jobs/record"
	"sandman/internal/store"
)

type jobRec = jobrecord.Job
type datumRef = store.DatumRef
type datumState = jobrecord.DatumState
type datumCacheDecision = jobrecord.CacheDecision
type fileRef = jobrecord.FileRef

func (d *daemon) jobFiles() jobrecord.Files { return jobrecord.NewFiles(d.state) }
func (d *daemon) jobDir(id string) string   { return d.jobFiles().Dir(id) }
func (d *daemon) loadJobRec(id string) (*jobRec, error) {
	d.runtime().jobRecordLoads.Add(1)
	return d.jobFiles().Load(id)
}

func (d *daemon) saveJob(rec *jobRec) (err error) {
	defer func() {
		if err != nil && !jobIsHistoricalRec(rec) {
			// Historical executions isolate health/pipeline-level
			// mutations, including metadata failure counters.
			d.recordMetadataWriteFailure()
		}
	}()
	if err := rec.Prepare(); err != nil {
		return err
	}
	// Every terminal job carries the explicit three-dimensional outcome
	// and an immutable reproducibility manifest, assigned once and
	// preserved across retries/restarts by subsequent saves.
	if terminalJobState(rec.State) {
		jobrecord.FinalizeOutcome(rec)
		if rec.Manifest == nil {
			rec.Manifest = d.buildJobManifest(rec)
		}
		if rec.Usage == nil {
			rec.Usage = jobrecord.ComputeUsage(rec)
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
	if err := d.jobFiles().Write(rec); err != nil {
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

func (d *daemon) observeJobIndex(rec *jobRec) {
	if rec != nil && rec.ID != "" {
		d.jobIndex().Put(rec.Listing())
	}
}

// deleteJob removes a job's record. Deleting a job — even one whose
// execution is still running — must not leave its output commit stuck
// open: the job is first cancelled so its in-flight work settles and the
// output revision is finalized with whatever output was produced so far,
// then the job's record and logs are removed. A deleted job is no longer
// inspectable, and its output commit transitions to the finished state
// within a short window after the deletion.
func (d *daemon) deleteJob(id string) error {
	if _, err := d.inspectJob(id); err != nil {
		return err
	}
	if err := d.jobCancellation().Cancel(id); err != nil {
		return err
	}
	rec, _ := d.loadJobRec(id)
	if err := d.guardProducerDispositionForJobID(id, rec); err != nil {
		return fmt.Errorf("job %s: persist producer disposition before deletion: %w", id, err)
	}
	d.removeJobLogs(id)
	err := os.RemoveAll(d.jobDir(id))
	d.deleteJobArtifacts(id)
	d.jobIndex().Remove(id)
	// a job deleted while still queued never writes a terminal record (its
	// settle path refuses to resurrect a removed record), so release its
	// active key and its output-commit link here: an explicitly deleted
	// job must neither suppress a later wave nor resolve a producer.
	d.activeJobs().Remove(id)
	d.outputJobs().Remove(id)
	d.observeProvenanceJobDeleted(rec)
	return err
}
