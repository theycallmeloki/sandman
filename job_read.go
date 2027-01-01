package main

// Job listing, inspection, and live progress read model.

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"sandman/client"
	jobindex "sandman/internal/jobs/index"
	"sandman/internal/jobs/recovery"
)

// jobListRequestBudget bounds HTTP job listing work (index rebuild and page
// validation) so an operator status/doctor probe cannot hang indefinitely
// on a large job history or large per-job datum payloads.
const jobListRequestBudget = 2 * time.Second

func (d *daemon) listJobs() ([]client.Job, error) {
	return d.listJobsFiltered("", "", nil, false, nil, nil)
}

// requirePipeline fails when the named pipeline does not exist or its
// definition record is corrupted (the listing of jobs or logs of a missing
// pipeline is an error, not an empty result).
func (d *daemon) requirePipeline(pipeline string) error {
	if _, err := d.loadPipeline(pipeline); err != nil {
		if _, statErr := os.Stat(d.pipelinePath(pipeline)); statErr == nil {
			return fmt.Errorf("pipeline %q is incomplete", pipeline)
		}
		return notFound("pipeline %q not found", pipeline)
	}
	return nil
}

// listJobsFiltered lists jobs, applying the pipeline, output-commit, and
// inclusive state-set filters, plus a history depth (0 = current version
// only, N = N most recent versions, -1 = every version). The output-commit
// filter accepts an exact commit id or a commit reference on the
// pipeline's output branch — the branch-head reference resolves to the
// same producing job as the concrete commit filter — and works without a
// pipeline filter, so jobs across all pipelines are searched. The
// state-set filter is inclusive: only jobs whose state is in the set are
// returned, and a job matches only filters containing its actual state.
// Full listings carry each job's own version's transform and input
// snapshots; lightweight listings omit those spec-heavy fields while core
// identity stays populated, and both modes return the same set of jobs.
// Listing jobs for a pipeline that does not exist is an error, not an
// empty list.
func (d *daemon) listJobsFiltered(pipeline, outputCommit string, states []string, full bool, history *int, inputCommits []string) ([]client.Job, error) {
	page, err := d.jobIndex().List(jobindex.Query{
		Pipeline:     pipeline,
		OutputCommit: outputCommit,
		States:       states,
		Full:         full,
		History:      history,
		InputCommits: inputCommits,
	})
	if err != nil {
		return nil, err
	}
	return page.Jobs, nil
}

// inspectJob is keyed by a job id or the output commit it produced: an
// empty request — neither a job nor an output commit — is rejected with an
// error stating that one of the two must be specified, and a commit that
// exists but was never processed by any pipeline is reported as not found
// rather than as an empty job. The live per-worker status is attached when
// present.
func (d *daemon) inspectJob(id string) (client.Job, error) {
	var info client.Job
	var rec *jobRec
	if r, err := d.loadJobRec(id); err == nil {
		rec = r
		info = rec.Listing()
	}
	// a job may also be keyed by the output commit it produced
	if info.ID == "" {
		if jid, ok := d.outputJobs().Smallest(id); ok {
			if r, err := d.loadJobRec(jid); err == nil {
				rec = r
				info = rec.Listing()
			}
		}
	}
	if info.ID == "" {
		for _, j := range d.mustListJobs() {
			if j.OutputCommit == id {
				info = j
				break
			}
		}
	}
	if info.ID == "" {
		return client.Job{}, notFound("job %q not found: specify a Job or an OutputCommit", id)
	}
	// keyed by output commit: load the record so the progress snapshot
	// (below) still has the datum set and states
	if rec == nil {
		if r, err := d.loadJobRec(info.ID); err == nil {
			rec = r
		}
	}
	// the live per-worker status
	if b, err := os.ReadFile(filepath.Join(d.jobDir(info.ID), "workers.json")); err == nil {
		var ws []workerStatus
		if json.Unmarshal(b, &ws) == nil {
			for _, w := range ws {
				info.Workers = append(info.Workers, client.WorkerStatus{
					Worker: w.Worker, Datum: w.Datum, Started: w.Started, Queue: w.Queue,
				})
			}
		}
	}
	// the live progress snapshot
	if rec != nil {
		info.Progress = d.jobProgress(rec, info.Workers)
		// quality report evidence: attach the durable sidecar or expose its
		// missing/corrupt state explicitly (never as a passed report).
		d.attachJobQuality(&info, rec)
		// terminal revision-assessment summary (persisted or read-only
		// legacy-derived); non-terminal jobs omit it.
		info.Assessment = d.assessmentSummaryForJobRec(rec)
		// read-only producer-disposition summary for terminal jobs with an
		// output revision; non-terminal and zero-output jobs omit it.
		if terminalJobState(rec.State) {
			info.Disposition = d.dispositionSummaryForJobRec(rec)
			if info.Assessment != nil {
				info.Assessment.Disposition = info.Disposition
			}
		}
		if recovery.Eligible(rec.State) {
			info.Recovery = d.recoverySummaryForJobRec(rec, info.Assessment, info.Disposition)
		}
	}
	return info, nil
}

// jobProgress derives a job's live progress snapshot. Terminal datums
// are counted from the job record's datum states or the pipeline dedup
// outcomes (setDatum persists each datum's outcome as it finishes, so
// the dedup on disk is live mid-run); running datums are the workers'
// active datums; the remainder is queued. AvgProcessTime is the mean
// process time of the finished non-skipped datums so far.
func (d *daemon) jobProgress(rec *jobRec, workers []client.WorkerStatus) *client.JobProgress {
	dedup := d.loadJobDedup(rec)
	p := &client.JobProgress{Total: len(rec.DatumIDs)}
	running := map[string]bool{}
	for _, w := range workers {
		if w.Datum != "" {
			running[w.Datum] = true
		}
	}
	p.Running = len(running)
	sum, n := 0.0, 0
	for _, id := range rec.DatumIDs {
		st, ok := rec.DatumStates[id]
		if !ok {
			st = dedup[id].Outcome
		}
		switch st {
		case stateSuccess, stateRecovered, stateFailure, stateFailed, stateSkipped:
			p.Done++
			if st == stateFailure || st == stateFailed {
				p.Failed++
			}
		}
		if st != stateSkipped {
			if pt := dedup[id].ProcessTime; pt > 0 {
				sum += pt
				n++
			}
		}
	}
	p.Queued = p.Total - p.Done - p.Running
	if n > 0 {
		p.AvgProcessTime = sum / float64(n)
	}
	return p
}

func (d *daemon) currentPipelineVersions(only string) map[string]int {
	out := map[string]int{}
	if only != "" {
		rec, err := d.loadPipeline(only)
		if err == nil {
			out[only] = rec.Version
		}
		return out
	}
	dir := filepath.Join(d.state, "pipelines")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return out
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		name := strings.TrimSuffix(e.Name(), ".json")
		rec, err := d.loadPipeline(name)
		if err == nil {
			out[name] = rec.Version
		}
	}
	return out
}

// recoverySummaryForJobRec gathers bounded evidence for one terminal
// failed/killed job and derives the additive recovery summary. It returns nil
// only when the job is not a terminal failure/kill.
func (d *daemon) recoverySummaryForJobRec(rec *jobRec, assessment *client.AssessmentSummary, disposition *client.DispositionSummary) *client.RecoverySummary {
	if rec == nil || !recovery.Eligible(rec.State) {
		return nil
	}
	ev := recovery.Evidence{
		Rec:         rec,
		Assessment:  assessment,
		Disposition: disposition,
	}
	if rec.OutputCommit != "" && d != nil && d.store != nil {
		if cmRec, err := d.store.LoadCommitByID(rec.OutputCommit); err == nil && cmRec != nil {
			cm := cmRec.Commit()
			ev.Commit = &cm
			scan := d.scanPromotionDispositions(cm.Repo, rec.OutputCommit)
			jobIDs := map[string]bool{}
			for _, r := range scan.Valid {
				if id := dispositionRecordJobID(r); id != "" {
					jobIDs[id] = true
				}
			}
			if len(scan.Valid) > 1 || len(jobIDs) > 1 || (len(jobIDs) == 1 && !jobIDs[rec.ID]) {
				ev.MultiProducer = true
			}
			// Commit-level scanner issues attributable to another producer
			// or to the whole revision keep the projection fail-closed.
			jobIssues := len(scan.issuesForJob(rec.ID))
			if len(scan.Issues) > jobIssues {
				ev.MultiProducer = true
				for _, issue := range scan.Issues {
					if issue.JobID == rec.ID {
						continue
					}
					ev.CommitBlockers = append(ev.CommitBlockers, issue.Code)
				}
			}
			if len(scan.Valid) > 1 {
				if agg := dispositionSummaryAggregate(scan.Valid); agg != nil {
					ev.CommitBlockers = append(ev.CommitBlockers, agg.BlockingReasons...)
				}
			}
		}
	}
	if d != nil {
		ev.LogsAvailable = d.recoveryLogsAvailable(rec.ID)
	}
	return recovery.Build(ev)
}

// recoveryLogsAvailable reports retained, readable, non-empty job log
// evidence. It never reads log content into the summary.
func (d *daemon) recoveryLogsAvailable(jobID string) bool {
	if d == nil || !storeValidJobID(jobID) {
		return false
	}
	f, err := os.Open(d.logPath(jobID))
	if err != nil {
		return false
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return false
	}
	return fi.Mode().IsRegular() && fi.Size() > 0
}
func (d *daemon) jobIndex() *jobindex.Index { return d.runtime().jobIndex }

func (d *daemon) scanJobRecords() (map[string]client.Job, error) {
	d.runtime().jobHistoryListings.Add(1)
	return d.jobFiles().Scan()
}

func (d *daemon) scanJobRecordsWithin(deadline time.Time) (map[string]client.Job, error) {
	d.runtime().jobHistoryListings.Add(1)
	return d.jobFiles().ScanWithin(deadline)
}
