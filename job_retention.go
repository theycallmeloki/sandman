package main

// Job retention: explicit job-record deletion, cancelling in-flight work and
// guarding durable producer disposition before destructive removal.

import (
	"fmt"
	"os"
)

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
	if err := d.cancelJob(id); err != nil {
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
