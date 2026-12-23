package main

// Job retention: explicit job-record deletion, cancelling in-flight work and
// guarding durable producer disposition before destructive removal.

import (
	"fmt"
	"os"
)

// jobRetentionService is the narrow explicit-deletion boundary: cancelling
// in-flight work, guarding durable producer disposition before destructive
// removal, removing job logs/scratch/artifacts/indexes, and observing the
// deletion. The production adapter preserves the existing ordering.
type jobRetentionService interface {
	Delete(id string) error
}

// daemonJobRetention is the production adapter over the daemon's explicit
// job-deletion path.
type daemonJobRetention struct{ d *daemon }

func (r daemonJobRetention) Delete(id string) error { return r.d.deleteJobDirect(id) }

// jobRetention returns the daemon's production retention service.
func (d *daemon) jobRetentionService() jobRetentionService {
	return daemonJobRetention{d: d}
}

// deleteJob is the retention-service adapter for explicit job deletion.
func (d *daemon) deleteJob(id string) error {
	return d.jobRetentionService().Delete(id)
}

// deleteJobDirect removes a job's record. Deleting a job — even one whose
// execution is still running — must not leave its output commit stuck
// open: the job is first cancelled so its in-flight work settles and the
// output revision is finalized with whatever output was produced so far,
// then the job's record and logs are removed. A deleted job is no longer
// inspectable, and its output commit transitions to the finished state
// within a short window after the deletion.
func (d *daemon) deleteJobDirect(id string) error {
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
	d.removeJobIndex(id)
	// a job deleted while still queued never writes a terminal record (its
	// settle path refuses to resurrect a removed record), so release its
	// active key and its output-commit link here: an explicitly deleted
	// job must neither suppress a later wave nor resolve a producer.
	d.activeJobs().Remove(id)
	d.outputJobs().Remove(id)
	d.observeProvenanceJobDeleted(rec)
	return err
}
