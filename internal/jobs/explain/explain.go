// Package explain owns pure job explain projections: immutable datum
// evidence precedence, sorted datum-result formatting, and per-job attempt
// aggregation. The daemon keeps live state lookups (such as the legacy
// pipeline dedup table) and supplies their results through the callbacks and
// arguments here.
package explain

import (
	"sort"

	"sandman/client"
	"sandman/internal/jobs"
	"sandman/internal/jobs/record"
)

// MaxFailedDatums bounds the failed-datum detail retained by ExplainAttempts.
const MaxFailedDatums = 10

// DatumDedup selects the job's immutable per-datum evidence when recorded;
// only legacy records with no DatumResults fall back to the supplied live
// dedup view. The live lookup stays owned by the daemon and is not invoked
// when immutable evidence exists.
func DatumDedup(rec *record.Job, live func() map[string]record.DatumState) map[string]record.DatumState {
	if rec != nil && len(rec.DatumResults) > 0 {
		return rec.DatumResults
	}
	if live != nil {
		return live()
	}
	return map[string]record.DatumState{}
}

// DatumResults projects a job's per-datum evidence into the stable sorted
// manifest/explain array. Recorded immutable DatumResults always take
// precedence over the supplied legacy dedup view. The union of the job's
// recorded datum ids, states, and results is considered so an old record
// with only DatumStates still reports an outcome entry without fabricated
// outputs.
func DatumResults(rec *record.Job, dedup map[string]record.DatumState) []client.ManifestDatumResult {
	out := []client.ManifestDatumResult{}
	if rec == nil {
		return out
	}
	if len(rec.DatumResults) > 0 {
		dedup = rec.DatumResults
	}
	idSet := map[string]bool{}
	for _, id := range rec.DatumIDs {
		idSet[id] = true
	}
	for id := range rec.DatumStates {
		idSet[id] = true
	}
	for id := range rec.DatumResults {
		idSet[id] = true
	}
	ids := make([]string, 0, len(idSet))
	for id := range idSet {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		st, ok := dedup[id]
		outcome := st.Outcome
		if outcome == "" {
			outcome = rec.DatumStates[id]
		}
		if !ok && outcome == "" {
			continue
		}
		out = append(out, datumResult(id, st, outcome, rec.OutputCommit))
	}
	return out
}

// Attempts aggregates the job's per-datum outcomes and retry evidence into
// the explain attempt summary, retaining at most MaxFailedDatums failed
// datum details in datum-id order.
func Attempts(rec *record.Job, dedup map[string]record.DatumState) client.ExplainAttempts {
	out := client.ExplainAttempts{FailedDatums: []client.ExplainFailedDatum{}}
	if rec == nil {
		return out
	}
	idSet := map[string]bool{}
	for _, id := range rec.DatumIDs {
		idSet[id] = true
	}
	for id := range rec.DatumStates {
		idSet[id] = true
	}
	ids := make([]string, 0, len(idSet))
	for id := range idSet {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	if len(ids) == 0 {
		out.Succeeded = rec.Processed
		out.Recovered = rec.Recovered
		out.Failed = rec.Failed
		out.Skipped = rec.Skipped
		out.DatumCount = rec.Processed + rec.Recovered + rec.Failed + rec.Skipped
		if out.DatumCount > 0 && out.Failed > 0 {
			out.MaxTries = 1
		}
		return out
	}
	out.DatumCount = len(ids)
	for _, id := range ids {
		st := dedup[id]
		outcome := rec.DatumStates[id]
		if outcome == "" {
			outcome = st.Outcome
		}
		tries := st.Tries
		if tries <= 0 && outcome != "" && outcome != jobs.StateSkipped && outcome != "running" {
			tries = 1
		}
		if tries > out.MaxTries {
			out.MaxTries = tries
		}
		if tries > 1 {
			out.Retried++
		}
		switch outcome {
		case jobs.StateSuccess:
			out.Succeeded++
		case "recovered":
			out.Recovered++
		case "failed", jobs.StateFailure:
			out.Failed++
			if len(out.FailedDatums) < MaxFailedDatums {
				out.FailedDatums = append(out.FailedDatums, client.ExplainFailedDatum{
					ID:      id,
					Outcome: outcome,
					Tries:   tries,
					Reason:  st.Reason,
				})
			} else {
				out.FailedDatumsTruncated = true
			}
		case jobs.StateSkipped:
			out.Skipped++
		}
	}
	return out
}

// datumFileRefs converts persisted datum file refs into the stable manifest
// shape. Arrays are always non-nil so JSON emits [].
func datumFileRefs(files []record.FileRef) []client.ManifestDatumFile {
	out := make([]client.ManifestDatumFile, 0, len(files))
	for _, f := range files {
		out = append(out, client.ManifestDatumFile{Path: f.Path, Hash: f.Hash, Size: f.Size})
	}
	return out
}

// datumResult builds one manifest datum result from a persisted datumState.
// jobOutputCommit is the fallback owning commit for legacy results recorded
// before per-datum commit stamping.
func datumResult(id string, st record.DatumState, outcome, jobOutputCommit string) client.ManifestDatumResult {
	if outcome == "" {
		outcome = st.Outcome
	}
	outputCommit := st.OutputCommit
	if outputCommit == "" {
		outputCommit = jobOutputCommit
	}
	out := client.ManifestDatumResult{
		DatumID:                 id,
		Outcome:                 outcome,
		InputHash:               st.Hash,
		InputFiles:              datumFileRefs(st.InputFiles),
		OutputFiles:             datumFileRefs(st.Files),
		OutputCommit:            outputCommit,
		CarriedFromJob:          st.CarriedFromJob,
		CarriedFromOutputCommit: st.CarriedFromOutputCommit,
		Tries:                   st.Tries,
		Started:                 st.Started,
		Finished:                st.Finished,
		ProcessTime:             st.ProcessTime,
		Reason:                  st.Reason,
	}
	idn := st.ExecutionIdentity()
	if idn.PipelineVersion != 0 || idn.SpecCommit != "" || idn.TransformHash != "" ||
		idn.ImageDigest != "" || idn.ExecutionConfigHash != "" {
		out.ExecutionIdentity = &idn
	}
	return out
}
