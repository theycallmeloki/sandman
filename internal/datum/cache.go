package datum

import (
	"cmp"
	"fmt"

	"sandman/client"
	"sandman/internal/execution"
	"sandman/internal/jobs"
	"sandman/internal/jobs/record"
	"sandman/internal/store"
)

// CachePlan is the job's execution plan over the pipeline's dedup table:
// the table itself (shared with the live execution context so the merge and
// settlement see one map), the datums still to run, and the carried-forward
// skipped set.
type CachePlan struct {
	Table   map[string]record.DatumState
	Todo    []Datum
	Skipped map[string]bool
	// Policy is the job's effective side-effect policy, Identity its
	// recorded execution identity, DedupNamespace the isolated cache
	// namespace for historical jobs ("" for live), and Err any dispatch-time
	// policy/carried-output verification failure that must settle the job
	// before execution.
	Policy         *client.SideEffectPolicy
	Identity       client.ExecutionIdentity
	DedupNamespace string
	Err            error
	// Decisions records the cache/reuse decision observed for each datum
	// when this plan ran. Finalization stamps each decision onto the job's
	// immutable DatumResults so historical explanation reads observed
	// execution-time evidence instead of reconstructing it.
	Decisions map[string]record.CacheDecision
}

// datumDecision builds a recorded decision, carrying the prior durable
// result and its producing job identity still visible in the cache table
// at planning time. The identity stays absent for legacy cache entries that
// did not record one.
func datumDecision(reason, source string, prior *record.DatumState) record.CacheDecision {
	dec := record.CacheDecision{Reason: reason, Source: source}
	if prior != nil {
		dec.PreviousOutcome = prior.Outcome
		dec.PreviousOutputCommit = cmp.Or(prior.OutputCommit, prior.CarriedFromOutputCommit)
		dec.PriorJobID = prior.SourceJobID()
	}
	return dec
}

// dedupSkip reports whether a datum may be carried forward from the
// pipeline dedup table instead of re-executed.
func dedupSkip(dedup map[string]record.DatumState, reprocess bool, dt Datum) bool {
	st, ok := dedup[dt.ID]
	return ok && !reprocess && st.Outcome == jobs.StateSuccess && st.Hash == dt.Hash
}

// HistoricalHit reports whether a historical/backfill cache entry
// may be reused for dt under identity. Unlike live dedup (content-based),
// a reused historical result requires exact identity equivalence.
func HistoricalHit(dedup map[string]record.DatumState, reprocess bool, dt Datum, identity client.ExecutionIdentity) bool {
	if !identity.Complete() || !dedupSkip(dedup, reprocess, dt) {
		return false
	}
	got := dedup[dt.ID].ExecutionIdentity()
	return got.Complete() && got.Equal(identity)
}

// CacheRequest supplies the job snapshot and the cache selected by the daemon.
type CacheRequest struct {
	Pipeline  client.Pipeline
	Version   int
	Policy    client.SideEffectPolicy
	Identity  client.ExecutionIdentity
	Namespace string
	Table     map[string]record.DatumState
	Original  *record.Job
	Available func(record.DatumState) bool
}

// Select records observed decisions and seeds the working cache for execution.
func (req CacheRequest) Select(s *store.Store, rec *record.Job, inputs *Inputs) *CachePlan {
	if req.Table == nil {
		req.Table = make(map[string]record.DatumState)
	}
	plan := &CachePlan{
		Policy: &req.Policy, Identity: req.Identity, DedupNamespace: req.Namespace,
		Table: req.Table, Skipped: make(map[string]bool), Decisions: make(map[string]record.CacheDecision),
	}
	rec.DatumStates = make(map[string]string)
	cacheNone := (rec.ExecutionPlan != nil && rec.ExecutionPlan.CachePolicy.Mode == execution.CachePolicyNone) ||
		(rec.ExecutionPlan == nil && (req.Pipeline.Service != nil || req.Pipeline.Spout != nil))

	// Failed-only replay: only the explicitly selected failed datums from
	// the original execution are executed. Every other datum is carried
	// from the original job's immutable per-datum results (validated
	// against the recorded identity), never from the live dedup table.
	// Full replay executes every selected datum (no live dedup skip).
	var replayOnly map[string]bool
	if rec.ReplayMode == client.ReplayModeFailedOnly && rec.ReplayOf != "" {
		replayOnly = make(map[string]bool, len(rec.ReplayOnlyDatums))
		for _, id := range rec.ReplayOnlyDatums {
			replayOnly[id] = true
		}
	}
	for _, dt := range inputs.Datums {
		if replayOnly != nil && !replayOnly[dt.ID] {
			if req.Original == nil {
				plan.Err = fmt.Errorf("datum %s: original job %s is unavailable for carried replay outputs", dt.ID, rec.ReplayOf)
				return plan
			}
			st, _, err := CarryResult(req.Original, req.Identity, dt.ID)
			if err != nil {
				plan.Err = err
				return plan
			}
			st.Outcome = jobs.StateSkipped
			dec := datumDecision(client.IncrementalReasonCarriedReplayResult, "carried_replay", &st)
			dec.PriorJobID = rec.ReplayOf
			plan.Decisions[dt.ID] = dec
			plan.Table[dt.ID] = st
		} else {
			dec, skip := req.decision(rec, dt, cacheNone)
			plan.Decisions[dt.ID] = dec
			if !skip {
				plan.Todo = append(plan.Todo, dt)
				if req.Policy.Historical {
					// Never merge stale files from a historical miss into a new output.
					fresh := record.DatumState{Hash: dt.Hash, ProducerJobID: rec.ID}
					fresh.SetExecutionIdentity(req.Identity)
					plan.Table[dt.ID] = fresh
				} else if _, ok := plan.Table[dt.ID]; !ok {
					plan.Table[dt.ID] = record.DatumState{Hash: dt.Hash, ProducerJobID: rec.ID, InputFiles: dt.InputFiles(s, inputs.Views)}
				}
				continue
			}
		}
		rec.DatumStates[dt.ID] = jobs.StateSkipped
		plan.Skipped[dt.ID] = true
	}
	return plan
}

// decision selects a reason and whether the cached output can be reused.
// Replay overrides normal cache selection for all datums left to execute.
func (req *CacheRequest) decision(rec *record.Job, dt Datum, cacheNone bool) (record.CacheDecision, bool) {
	prior, ok := req.Table[dt.ID]
	historical := req.Policy.Historical
	switch {
	case historical && rec.ReplayOf != "" && rec.ReplayMode == client.ReplayModeFailedOnly:
		return datumDecision(client.IncrementalReasonFailedOnlySelected, "replay", &prior), false
	case historical && rec.ReplayOf != "":
		return datumDecision(client.IncrementalReasonReplayForceExecute, "replay", &prior), false
	case !historical && !cacheNone && req.Pipeline.Reprocess && (rec.Version == 0 || rec.Version == req.Version):
		return datumDecision(client.IncrementalReasonReprocessRequested, "pipeline", &prior), false
	case !ok:
		return datumDecision(client.IncrementalReasonNewDatum, "cache", nil), false
	case prior.Hash != "" && dt.Hash != "" && prior.Hash != dt.Hash:
		return datumDecision(client.IncrementalReasonCacheMissInputChanged, "cache", &prior), false
	case prior.Outcome != "" && prior.Outcome != jobs.StateSuccess:
		return datumDecision(client.IncrementalReasonCacheMissPrevFailure, "cache", &prior), false
	case cacheNone:
		return datumDecision(client.IncrementalReasonCachePolicyNone, "policy", &prior), false
	}
	if historical {
		got := prior.ExecutionIdentity()
		if !got.Complete() || !req.Identity.Complete() {
			return datumDecision(client.IncrementalReasonCacheMissIdentityUnavail, "historical_dedup", &prior), false
		}
		if fields := execution.IncrementalIdentityMismatchReasons(got, req.Identity); len(fields) > 0 {
			dec := datumDecision(client.IncrementalReasonCacheMissIdentityMismatch, "historical_dedup", &prior)
			dec.MismatchFields = fields
			return dec, false
		}
		if req.Available == nil || !req.Available(prior) {
			return datumDecision(client.IncrementalReasonCacheEntryUnavailable, "historical_dedup", &prior), false
		}
		if HistoricalHit(req.Table, req.Pipeline.Reprocess, dt, req.Identity) {
			return datumDecision(client.IncrementalReasonHistoricalDedupHit, "historical_dedup", &prior), true
		}
	} else if dedupSkip(req.Table, req.Pipeline.Reprocess, dt) {
		return datumDecision(client.IncrementalReasonLiveDedupHit, "live_dedup", &prior), true
	}
	return datumDecision(client.IncrementalReasonUnknown, "none", &prior), false
}
