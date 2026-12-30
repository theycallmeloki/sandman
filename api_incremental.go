package main

// Adapter for read-only incremental execution/cache explanations. The pure
// decision-first rules (recorded-vs-inferred precedence, predecessor
// eligibility/history classification/ordering/cache namespace, reason
// selection, evidence completeness, gaps, truncation flags and conserved
// aggregate counts) live in internal/execution/incremental.go. This file only
// reads durable job records and blobs, supplies the bounded history scan,
// projects root records into domain views, formats navigation links, and
// returns the wire-compatible client.JobIncremental block. See
// docs/reference/json-contracts.md and docs/contributing/package-boundaries.md.

import (
	"net/url"
	"strings"

	"sandman/client"
	datumplan "sandman/internal/datum"
	"sandman/internal/execution"
)

const incrementalDatumsLimit = execution.IncrementalDatumsLimit

func (d *daemon) incrementalExecutionIdentity(rec *jobRec, pl *pipelineRec) client.IncrementalExecutionIdentity {
	var id client.ExecutionIdentity
	switch {
	case rec != nil && rec.ExecutionIdentity != nil:
		id = *rec.ExecutionIdentity
		if pl != nil {
			id = computeJobExecutionIdentity(*pl, rec)
		}
	case pl != nil:
		id = computeJobExecutionIdentity(*pl, rec)
	case rec != nil:
		id.PipelineVersion = rec.Version
		id.SpecCommit = rec.SpecCommit
		if rec.ImageDigest != nil {
			id.ImageDigest = strings.TrimSpace(*rec.ImageDigest)
		}
		id.TransformHash = datumplan.TransformHash(rec.Transform)
	}
	return client.IncrementalExecutionIdentity{
		PipelineVersion: id.PipelineVersion,
		SpecCommit:      id.SpecCommit,
		TransformHash:   id.TransformHash,
		ImageDigest:     id.ImageDigest,
		ExecConfigHash:  id.ExecutionConfigHash,
		Complete:        id.Complete(),
	}
}

// incrementalScanRecs is the single bounded job-history scan entry point
// used by incremental explanation reconstruction. It is only called when
// required recorded decision evidence is missing or incomplete.
func (d *daemon) incrementalScanRecs() ([]jobRec, bool) {
	if d == nil {
		return nil, false
	}
	recs, truncated := d.scanJobRecsBounded()
	if d.incrementalScanProbe != nil {
		d.incrementalScanProbe(len(recs), truncated)
	}
	return recs, truncated
}

func incrementalCacheDecisionView(dec *datumCacheDecision) *execution.IncrementalCacheDecision {
	if dec == nil {
		return nil
	}
	return &execution.IncrementalCacheDecision{
		Reason:               dec.Reason,
		Source:               dec.Source,
		PreviousOutcome:      dec.PreviousOutcome,
		PreviousOutputCommit: dec.PreviousOutputCommit,
		PriorJobID:           dec.PriorJobID,
		MismatchFields:       dec.MismatchFields,
	}
}

func incrementalDatumStateView(st datumState) execution.IncrementalDatumState {
	blobs := make([]string, 0, len(st.Files))
	for _, f := range st.Files {
		blobs = append(blobs, f.Hash)
	}
	return execution.IncrementalDatumState{
		Hash:                    st.Hash,
		Outcome:                 st.Outcome,
		OutputCommit:            st.OutputCommit,
		CarriedFromJob:          st.CarriedFromJob,
		CarriedFromOutputCommit: st.CarriedFromOutputCommit,
		ExecutionIdentity:       st.ExecutionIdentity(),
		BlobHashes:              blobs,
		CacheDecision:           incrementalCacheDecisionView(st.CacheDecision),
	}
}

func incrementalDatumStateMap(in map[string]datumState) map[string]execution.IncrementalDatumState {
	out := make(map[string]execution.IncrementalDatumState, len(in))
	for id, st := range in {
		out[id] = incrementalDatumStateView(st)
	}
	return out
}

// incrementalJobView projects a persisted job record (and optionally its
// pipeline snapshot) into the neutral execution domain view.
func incrementalJobView(rec *jobRec, pl *pipelineRec) execution.IncrementalJob {
	if rec == nil {
		return execution.IncrementalJob{}
	}
	view := execution.IncrementalJob{
		ID:               rec.ID,
		Pipeline:         rec.Pipeline,
		State:            rec.State,
		Started:          rec.Started,
		ExecutionStarted: rec.ExecutionStarted,
		Finished:         rec.Finished,
		Version:          rec.Version,
		ReplayOf:         rec.ReplayOf,
		ReplayMode:       rec.ReplayMode,
		ReplayOnlyDatums: rec.ReplayOnlyDatums,
		BackfillID:       rec.BackfillID,
		DatumIDs:         rec.DatumIDs,
		DatumStates:      rec.DatumStates,
		Processed:        rec.Processed,
		Recovered:        rec.Recovered,
		Failed:           rec.Failed,
		Skipped:          rec.Skipped,
	}
	if rec.SideEffects != nil {
		view.SideEffectsHistorical = rec.SideEffects.Historical
	}
	if rec.ExecutionPlan != nil {
		view.HasPlan = true
		view.PlanMode = string(rec.ExecutionPlan.Mode)
		view.PlanCachePolicyMode = rec.ExecutionPlan.CachePolicy.Mode
		view.PlanCachePolicyNamespace = rec.ExecutionPlan.CachePolicy.Namespace
	}
	if len(rec.DatumResults) > 0 {
		view.DatumResults = make(map[string]execution.IncrementalDatumState, len(rec.DatumResults))
		for id, st := range rec.DatumResults {
			view.DatumResults[id] = incrementalDatumStateView(st)
		}
	}
	if pl != nil {
		view.PipelineVersion = pl.Version
		view.PipelineReprocess = pl.Pipeline.Reprocess
		view.ServiceOrSpout = pl.Pipeline.Service != nil || pl.Pipeline.Spout != nil
	}
	return view
}

func incrementalJobViews(recs []jobRec) []execution.IncrementalJob {
	if recs == nil {
		return nil
	}
	out := make([]execution.IncrementalJob, len(recs))
	for i := range recs {
		out[i] = incrementalJobView(&recs[i], nil)
	}
	return out
}

func (d *daemon) incrementalRecNeedsHistory(rec *jobRec) bool {
	if rec == nil {
		return false
	}
	view := incrementalJobView(rec, nil)
	dedup := incrementalDatumStateMap(d.explainJobDatumDedup(rec))
	return execution.IncrementalNeedsHistory(view, dedup, terminalJobState(rec.State))
}

// incrementalEvidenceTarget formats stable navigation links; the domain
// supplies the kind, id and owning job id.
func incrementalEvidenceTarget(jobID, kind, id string) string {
	switch kind {
	case "job":
		return "/api/v1/explain/job/" + url.PathEscape(id)
	case "datum":
		return "/api/v1/jobs/" + url.PathEscape(jobID) + "/datums/" + url.PathEscape(id)
	}
	return ""
}

func (d *daemon) incrementalHistoricalEntryAvailable(blobHashes []string) bool {
	return d.historicalBlobHashesAvailable(blobHashes)
}

// buildJobIncrementalWithJobs derives the incremental explanation for one
// job. jobs is an optional bounded scan used for prior event attribution;
// historyTruncated carries the scanner's truncation indicator so cut-off
// history becomes an explicit evidence gap instead of new-datum evidence.
func (d *daemon) buildJobIncrementalWithJobs(rec *jobRec, pl *pipelineRec, jobs []jobRec, historyTruncated bool) *client.JobIncremental {
	if rec == nil {
		return nil
	}
	view := incrementalJobView(rec, pl)
	dedup := incrementalDatumStateMap(d.explainJobDatumDedup(rec))
	terminal := terminalJobState(rec.State)
	in := execution.IncrementalInput{
		Job:              view,
		Terminal:         terminal,
		Dedup:            dedup,
		Identity:         d.incrementalExecutionIdentity(rec, pl),
		HistoryTruncated: historyTruncated,
		Scan: func() ([]execution.IncrementalJob, bool) {
			scanned, truncated := d.incrementalScanRecs()
			return incrementalJobViews(scanned), truncated
		},
		EntryAvailable: d.incrementalHistoricalEntryAvailable,
		EvidenceTarget: incrementalEvidenceTarget,
	}
	// Only project supplied history when the domain rules require history;
	// fully recorded decisions never pay for history mapping or scanning.
	if execution.IncrementalNeedsHistory(view, dedup, terminal) && jobs != nil {
		in.Jobs = incrementalJobViews(jobs)
	}
	return execution.BuildIncremental(in).Incremental
}

// buildJobIncremental derives the incremental explanation using a bounded
// job scan for prior durable datum results.
func (d *daemon) buildJobIncremental(rec *jobRec, pl *pipelineRec) *client.JobIncremental {
	return d.buildJobIncrementalWithJobs(rec, pl, nil, false)
}

// incrementalDatumMap returns the per-datum incremental entries keyed by id.
func (d *daemon) incrementalDatumMap(rec *jobRec, pl *pipelineRec) map[string]client.IncrementalDatum {
	inc := d.buildJobIncremental(rec, pl)
	out := map[string]client.IncrementalDatum{}
	if inc == nil {
		return out
	}
	for _, dtu := range inc.Datums {
		out[dtu.DatumID] = dtu
	}
	return out
}
