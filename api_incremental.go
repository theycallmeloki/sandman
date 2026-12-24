package main

// Read-only incremental execution/cache explanation derivation. The
// additive `incremental` block on ExplainJob and per-datum on DatumInfo is
// computed from existing durable evidence: the job's recorded DatumStates
// and immutable DatumResults, its persisted execution plan/identity and
// side-effect policy, and prior job records for the same pipeline. It never
// reads or mutates the live dedup table for historical executions, never
// guesses a cache hit from `skipped` alone, and never invents worker
// transfer-cache counters. See docs/reference/json-contracts.md.

import (
	"fmt"
	"net/url"
	"sort"
	"strings"
	"time"

	"sandman/client"
)

const incrementalDatumsLimit = 200

type incrementalPriorEntry struct {
	state datumState
	jobID string
}

type incrementalDatumResult struct {
	datum client.IncrementalDatum
	gap   *client.DatasetGap
}

func incrementalJobHistorical(rec *jobRec) bool {
	if rec == nil {
		return false
	}
	return rec.SideEffects != nil && rec.SideEffects.Historical ||
		rec.ReplayOf != "" || rec.BackfillID != "" || jobIsHistoricalRec(rec)
}

func (d *daemon) incrementalCachePolicy(rec *jobRec, pl *pipelineRec) client.IncrementalCachePolicy {
	out := client.IncrementalCachePolicy{Mode: "live"}
	if rec != nil && rec.ExecutionPlan != nil {
		if m := strings.TrimSpace(rec.ExecutionPlan.CachePolicy.Mode); m != "" {
			out.Mode = m
		}
		out.Namespace = rec.ExecutionPlan.CachePolicy.Namespace
		return out
	}
	if pl != nil && (pl.Pipeline.Service != nil || pl.Pipeline.Spout != nil) {
		out.Mode = "none"
		return out
	}
	if rec != nil && incrementalJobHistorical(rec) {
		out.Mode = "isolated-historical"
		out.Namespace = dedupNamespaceForJob(rec)
	}
	return out
}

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
		id.TransformHash = transformHash(rec.Transform)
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

func incrementalIdentityClient(in client.IncrementalExecutionIdentity) client.ExecutionIdentity {
	return client.ExecutionIdentity{
		PipelineVersion:     in.PipelineVersion,
		SpecCommit:          in.SpecCommit,
		TransformHash:       in.TransformHash,
		ImageDigest:         in.ImageDigest,
		ExecutionConfigHash: in.ExecConfigHash,
	}
}

// incrementalHistory is the bounded, reconstructible predecessor evidence
// for one job. only prior entries from provably earlier executions in the
// same pipeline and cache namespace are populated; ambiguous ordering is
// flagged so absence is never reported as new_datum.
type incrementalHistory struct {
	prior          map[string]incrementalPriorEntry
	scanTruncated  bool
	ambiguous      bool
	currentUntimed bool
	recordsRead    int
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

// incrementalDecisionComplete reports whether a recorded execution-time
// cache decision carries every field required to explain its datum without
// consulting job history. new_datum records an intentionally absent
// predecessor and is complete without a prior job identity; reasons that
// depend on a predecessor require the recorded prior job identity.
func incrementalDecisionComplete(dec *datumCacheDecision) bool {
	if dec == nil || dec.Reason == "" || dec.Source == "" {
		return false
	}
	switch dec.Reason {
	case client.IncrementalReasonCarriedReplayResult,
		client.IncrementalReasonLiveDedupHit,
		client.IncrementalReasonHistoricalDedupHit,
		client.IncrementalReasonCacheMissInputChanged,
		client.IncrementalReasonCacheMissPrevFailure,
		client.IncrementalReasonCacheMissIdentityUnavail,
		client.IncrementalReasonCacheMissIdentityMismatch,
		client.IncrementalReasonCacheEntryUnavailable:
		return dec.PriorJobID != ""
	}
	return true
}

func incrementalDatumIDs(rec *jobRec) []string {
	idSet := map[string]bool{}
	for _, id := range rec.DatumIDs {
		if id != "" {
			idSet[id] = true
		}
	}
	for id := range rec.DatumStates {
		if id != "" {
			idSet[id] = true
		}
	}
	for id := range rec.DatumResults {
		if id != "" {
			idSet[id] = true
		}
	}
	ids := make([]string, 0, len(idSet))
	for id := range idSet {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

func incrementalTerminalLegacyRecord(rec *jobRec, terminal bool) bool {
	return len(rec.DatumStates) == 0 && len(rec.DatumResults) == 0 && terminal &&
		(rec.Processed+rec.Recovered+rec.Failed+rec.Skipped) > 0
}

// incrementalNeedsHistory reports whether at least one dispatched datum
// lacks complete recorded cache decision evidence and therefore requires
// bounded history reconstruction. Fully recorded jobs skip the scan.
func incrementalNeedsHistory(rec *jobRec, dedup map[string]datumState, terminal bool) bool {
	if rec == nil || incrementalTerminalLegacyRecord(rec, terminal) {
		return false
	}
	for _, id := range incrementalDatumIDs(rec) {
		st := dedup[id]
		rawOutcome := rec.DatumStates[id]
		if rawOutcome == "" {
			rawOutcome = st.Outcome
		}
		if incrementalNormalizedOutcome(rawOutcome, terminal) == client.IncrementalOutcomeRemaining {
			continue
		}
		if !incrementalDecisionComplete(st.CacheDecision) {
			return true
		}
	}
	return false
}

func (d *daemon) incrementalRecNeedsHistory(rec *jobRec) bool {
	if rec == nil {
		return false
	}
	return incrementalNeedsHistory(rec, d.explainJobDatumDedup(rec), terminalJobState(rec.State))
}

// incrementalCacheNamespace returns the cache namespace a job's execution
// evidence belongs to: "" for the live dedup table and a non-empty
// isolated namespace for replay/backfill/historical jobs. Replay and
// backfill executions are never predecessors of live history and vice
// versa.
func incrementalCacheNamespace(rec *jobRec) string {
	if rec == nil {
		return ""
	}
	if incrementalJobHistorical(rec) || jobIsHistoricalRec(rec) {
		if ns := dedupNamespaceForJob(rec); ns != "" {
			return ns
		}
		return historicalDedupNamespace(rec)
	}
	return ""
}

func incrementalJobStartTime(rec *jobRec) time.Time {
	if rec == nil {
		return time.Time{}
	}
	if t := parseExplainTime(rec.ExecutionStarted); !t.IsZero() {
		return t
	}
	return parseExplainTime(rec.Started)
}

func incrementalJobEndTime(rec *jobRec) time.Time {
	if rec == nil {
		return time.Time{}
	}
	return parseExplainTime(rec.Finished)
}

// incrementalPriorIndex collects, for each datum id, the most recent
// eligible durable predecessor result observed for the same pipeline and
// cache namespace. Eligibility is strict: the predecessor must be
// historical-class compatible, in the same cache namespace, have a
// recorded finish timestamp strictly before this job's execution start,
// and never be the current job, a future job, a concurrent job, or an
// equal-boundary tie. Untimed same-scope jobs are excluded and flagged
// ambiguous; ordering among eligible predecessors is deterministic by
// finish time, start time, then id (the latest wins).
func (d *daemon) incrementalPriorIndex(rec *jobRec, jobs []jobRec, scanTruncated bool) incrementalHistory {
	hist := incrementalHistory{prior: map[string]incrementalPriorEntry{}, scanTruncated: scanTruncated}
	if rec == nil {
		return hist
	}
	if jobs == nil {
		if scanned, trunc := d.incrementalScanRecs(); scanned != nil || trunc {
			jobs = scanned
			if trunc {
				hist.scanTruncated = true
			}
		}
	}
	curStart := incrementalJobStartTime(rec)
	if curStart.IsZero() {
		hist.currentUntimed = true
	}
	curHistorical := incrementalJobHistorical(rec)
	curNamespace := incrementalCacheNamespace(rec)
	type candidate struct {
		j       *jobRec
		end     time.Time
		started string
	}
	candidates := make([]candidate, 0, len(jobs))
	seen := map[string]bool{}
	for i := range jobs {
		j := &jobs[i]
		if j.ID == "" || j.ID == rec.ID || j.Pipeline != rec.Pipeline || seen[j.ID] {
			continue
		}
		if incrementalJobHistorical(j) != curHistorical {
			continue
		}
		if incrementalCacheNamespace(j) != curNamespace {
			continue
		}
		seen[j.ID] = true
		if curStart.IsZero() {
			hist.ambiguous = true
			continue
		}
		end := incrementalJobEndTime(j)
		if end.IsZero() {
			hist.ambiguous = true
			continue
		}
		// Strictly earlier execution only: a job finishing at or after
		// this job's execution start is future, concurrent, or an equal
		// boundary tie and can never be its predecessor.
		if !end.Before(curStart) {
			continue
		}
		started := j.ExecutionStarted
		if started == "" {
			started = j.Started
		}
		candidates = append(candidates, candidate{j: j, end: end, started: started})
	}
	hist.recordsRead = len(candidates)
	sort.SliceStable(candidates, func(i, j int) bool {
		if !candidates[i].end.Equal(candidates[j].end) {
			return candidates[i].end.Before(candidates[j].end)
		}
		if candidates[i].started != candidates[j].started {
			return candidates[i].started < candidates[j].started
		}
		return candidates[i].j.ID < candidates[j].j.ID
	})
	for _, c := range candidates {
		for id, st := range c.j.DatumResults {
			hist.prior[id] = incrementalPriorEntry{state: st, jobID: c.j.ID}
		}
	}
	return hist
}

func incrementalJobEvidence(jobID string) client.IncrementalEvidence {
	return client.IncrementalEvidence{
		Kind:   "job",
		ID:     jobID,
		Target: "/api/v1/explain/job/" + url.PathEscape(jobID),
	}
}

func incrementalSortEvidence(in []client.IncrementalEvidence) {
	sort.SliceStable(in, func(i, j int) bool {
		if in[i].Kind != in[j].Kind {
			return in[i].Kind < in[j].Kind
		}
		if in[i].ID != in[j].ID {
			return in[i].ID < in[j].ID
		}
		return in[i].Target < in[j].Target
	})
}

func incrementalDatumEvidence(jobID, datumID string) []client.IncrementalEvidence {
	out := []client.IncrementalEvidence{
		{Kind: "datum", ID: datumID, Target: "/api/v1/jobs/" + url.PathEscape(jobID) + "/datums/" + url.PathEscape(datumID)},
		{Kind: "job", ID: jobID, Target: "/api/v1/explain/job/" + url.PathEscape(jobID)},
	}
	incrementalSortEvidence(out)
	return out
}

func incrementalContains(in []string, v string) bool {
	for _, s := range in {
		if s == v {
			return true
		}
	}
	return false
}

func incrementalNormalizedOutcome(raw string, terminal bool) string {
	switch raw {
	case stateSuccess:
		return client.IncrementalOutcomeProcessed
	case stateRecovered:
		return client.IncrementalOutcomeRecovered
	case stateFailed, stateFailure:
		return client.IncrementalOutcomeFailed
	case stateSkipped:
		return client.IncrementalOutcomeSkipped
	}
	if !terminal {
		return client.IncrementalOutcomeRemaining
	}
	return ""
}

func incrementalGap(subject, message string) *client.DatasetGap {
	return &client.DatasetGap{Code: "cache_reason_unavailable", Subject: subject, Message: message}
}

func incrementalRelatedHistory(p incrementalPriorEntry) *client.IncrementalRelatedHistory {
	if p.jobID == "" && p.state.Outcome == "" && p.state.OutputCommit == "" && p.state.CarriedFromOutputCommit == "" {
		return nil
	}
	return &client.IncrementalRelatedHistory{
		Provenance:   client.IncrementalProvenanceInferred,
		JobID:        p.jobID,
		Outcome:      p.state.Outcome,
		OutputCommit: firstNonEmpty(p.state.OutputCommit, p.state.CarriedFromOutputCommit),
	}
}

func incrementalDecisionIncompleteGap(id, message string) *client.DatasetGap {
	return &client.DatasetGap{Code: "cache_decision_incomplete", Subject: id, Message: message}
}

func incrementalDecisionReconstructedGap(id string) *client.DatasetGap {
	return &client.DatasetGap{
		Code:    "cache_decision_reconstructed",
		Subject: id,
		Message: "no recorded execution-time cache decision; reason and predecessor fields were reconstructed from durable job history (inferred)",
	}
}

func (d *daemon) incrementalDatumReason(rec *jobRec, pl *pipelineRec, id, outcome string, st datumState, hist incrementalHistory, policy client.IncrementalCachePolicy, identity client.IncrementalExecutionIdentity) incrementalDatumResult {
	ev := incrementalDatumEvidence(rec.ID, id)
	res := incrementalDatumResult{datum: client.IncrementalDatum{
		DatumID:        id,
		Outcome:        outcome,
		Source:         "job",
		InputHash:      st.Hash,
		MismatchFields: []string{},
		Evidence:       ev,
	}}
	res.datum.CarriedFromJob = st.CarriedFromJob
	res.datum.CarriedFromOutputCommit = st.CarriedFromOutputCommit
	setReason := func(code, source, provenance string) {
		res.datum.ReasonCode = code
		res.datum.Source = source
		res.datum.Provenance = provenance
	}

	// 0. Recorded execution-time evidence is processed first and wins over
	// any predecessor derivation. Only recorded values populate the primary
	// observed fields; an intentionally absent predecessor stays absent and
	// reconstructed history is kept in RelatedHistory.
	if dec := st.CacheDecision; dec != nil && dec.Reason != "" {
		setReason(dec.Reason, dec.Source, client.IncrementalProvenanceObserved)
		observed := &client.IncrementalObservedDecision{
			Recorded:             true,
			Reason:               dec.Reason,
			Source:               dec.Source,
			PriorJobID:           dec.PriorJobID,
			PreviousOutcome:      dec.PreviousOutcome,
			PreviousOutputCommit: dec.PreviousOutputCommit,
			MismatchFields:       []string{},
		}
		if len(dec.MismatchFields) > 0 {
			observed.MismatchFields = append([]string{}, dec.MismatchFields...)
			res.datum.MismatchFields = append([]string{}, dec.MismatchFields...)
		}
		res.datum.ObservedDecision = observed
		res.datum.PreviousOutcome = dec.PreviousOutcome
		res.datum.PreviousOutputCommit = dec.PreviousOutputCommit
		if dec.PriorJobID != "" {
			res.datum.PreviousJobID = dec.PriorJobID
			res.datum.Evidence = append(res.datum.Evidence, incrementalJobEvidence(dec.PriorJobID))
			incrementalSortEvidence(res.datum.Evidence)
		}
		if !incrementalDecisionComplete(dec) {
			if p, ok := hist.prior[id]; ok {
				res.datum.RelatedHistory = incrementalRelatedHistory(p)
			}
			msg := "recorded execution-time cache decision lacks required predecessor identity; supplementary related history is inferred from durable job history"
			if res.datum.RelatedHistory == nil {
				msg = "recorded execution-time cache decision lacks required predecessor identity and no eligible earlier durable predecessor was found"
			}
			res.gap = incrementalDecisionIncompleteGap(id, msg)
		}
		if dec.Reason == client.IncrementalReasonUnknown {
			res.gap = incrementalGap(id, "recorded execution-time cache decision is unknown; no reason is inferred")
		}
		return res
	}

	// 1. Not dispatched / no terminal outcome.
	if outcome == client.IncrementalOutcomeRemaining {
		setReason(client.IncrementalReasonNotDispatched, "job", client.IncrementalProvenanceObserved)
		return res
	}

	// 2. Skipped (reused) datums.
	if outcome == client.IncrementalOutcomeSkipped || st.Outcome == stateSkipped {
		if outcome == "" {
			res.datum.Outcome = client.IncrementalOutcomeSkipped
		}
		if p, ok := hist.prior[id]; ok {
			// Supplementary inferred history only; primary observed fields
			// are never populated from reconstructed history.
			res.datum.RelatedHistory = incrementalRelatedHistory(p)
		}
		switch {
		case st.CarriedFromJob != "":
			setReason(client.IncrementalReasonCarriedReplayResult, "carried_replay", client.IncrementalProvenanceObserved)
			res.datum.PreviousOutcome = firstNonEmpty(res.datum.PreviousOutcome, stateSuccess)
			res.datum.PreviousOutputCommit = firstNonEmpty(res.datum.PreviousOutputCommit, st.CarriedFromOutputCommit)
		case policy.Mode == "live":
			if st.Outcome == stateSuccess && strings.TrimSpace(st.Hash) != "" {
				setReason(client.IncrementalReasonLiveDedupHit, "live_dedup", client.IncrementalProvenanceObserved)
			} else {
				setReason(client.IncrementalReasonUnknown, "none", client.IncrementalProvenanceUnknown)
				res.gap = incrementalGap(id, "skipped datum has no complete live-cache evidence; a cache hit is not inferred from skipped state alone")
			}
		case policy.Mode == "isolated-historical":
			got := st.executionIdentity()
			completeEqual := got.Complete() && identity.Complete && len(identityMismatchReasons(got, incrementalIdentityClient(identity))) == 0
			if st.Outcome == stateSuccess && strings.TrimSpace(st.Hash) != "" && completeEqual {
				if d.historicalCacheEntryAvailable(st) {
					setReason(client.IncrementalReasonHistoricalDedupHit, "historical_dedup", client.IncrementalProvenanceObserved)
				} else {
					setReason(client.IncrementalReasonUnknown, "none", client.IncrementalProvenanceUnknown)
					res.gap = incrementalGap(id, "skipped historical datum references unavailable output blobs; a cache hit is not inferred")
				}
			} else {
				setReason(client.IncrementalReasonUnknown, "none", client.IncrementalProvenanceUnknown)
				res.gap = incrementalGap(id, "skipped historical datum lacks a complete equal execution identity; a cache hit is not inferred from skipped state alone")
			}
		default:
			setReason(client.IncrementalReasonUnknown, "none", client.IncrementalProvenanceUnknown)
			res.gap = incrementalGap(id, "skipped datum has no cache policy evidence; a cache hit is not inferred from skipped state alone")
		}
		return res
	}

	// 3. Executed datums (processed, recovered, failed).
	if rec.ReplayMode == client.ReplayModeFailedOnly && rec.ReplayOf != "" && incrementalContains(rec.ReplayOnlyDatums, id) {
		setReason(client.IncrementalReasonFailedOnlySelected, "replay", client.IncrementalProvenanceObserved)
		if p, ok := hist.prior[id]; ok {
			res.datum.RelatedHistory = incrementalRelatedHistory(p)
		}
		return res
	}
	if rec.ReplayOf != "" {
		setReason(client.IncrementalReasonReplayForceExecute, "replay", client.IncrementalProvenanceObserved)
		if p, ok := hist.prior[id]; ok {
			res.datum.RelatedHistory = incrementalRelatedHistory(p)
		}
		return res
	}
	if policy.Mode == "live" && !incrementalJobHistorical(rec) && pl != nil && pl.Pipeline.Reprocess && (rec.Version == 0 || rec.Version == pl.Version) {
		setReason(client.IncrementalReasonReprocessRequested, "pipeline", client.IncrementalProvenanceObserved)
		if p, ok := hist.prior[id]; ok {
			res.datum.RelatedHistory = incrementalRelatedHistory(p)
		}
		return res
	}
	p, hasPrior := hist.prior[id]
	if !hasPrior {
		// Absence of a recorded execution-time decision and absence of an
		// eligible predecessor is not evidence of a new datum: history may
		// have been pruned, truncated, or the timing unorderable.
		setReason(client.IncrementalReasonInsufficientHistory, "history", client.IncrementalProvenanceUnknown)
		msg := "no recorded execution-time cache decision and no eligible earlier durable predecessor; absence may reflect pruned or legacy history"
		switch {
		case hist.scanTruncated:
			msg = "bounded job history scan was truncated before reaching all jobs; absence of an eligible predecessor is not new-datum evidence"
		case hist.ambiguous || hist.currentUntimed:
			msg = "same-scope job records lack comparable execution timestamps; predecessor ordering is ambiguous and absence is not new-datum evidence"
		}
		res.gap = incrementalGap(id, msg)
		return res
	}
	res.datum.RelatedHistory = incrementalRelatedHistory(p)
	inferredPrior := func(code, source string) {
		setReason(code, source, client.IncrementalProvenanceInferred)
		res.datum.PreviousJobID = p.jobID
		res.datum.PreviousOutcome = p.state.Outcome
		res.datum.PreviousOutputCommit = firstNonEmpty(p.state.OutputCommit, p.state.CarriedFromOutputCommit)
		if p.jobID != "" {
			res.datum.Evidence = append(res.datum.Evidence, incrementalJobEvidence(p.jobID))
			incrementalSortEvidence(res.datum.Evidence)
		}
		res.gap = incrementalDecisionReconstructedGap(id)
	}
	if p.state.Hash != "" && st.Hash != "" && p.state.Hash != st.Hash {
		inferredPrior(client.IncrementalReasonCacheMissInputChanged, "cache")
		return res
	}
	if p.state.Outcome != "" && p.state.Outcome != stateSuccess {
		inferredPrior(client.IncrementalReasonCacheMissPrevFailure, "cache")
		return res
	}
	if policy.Mode == "isolated-historical" {
		got := p.state.executionIdentity()
		if !got.Complete() || !identity.Complete {
			inferredPrior(client.IncrementalReasonCacheMissIdentityUnavail, "historical_dedup")
			return res
		}
		fields := identityMismatchReasons(got, incrementalIdentityClient(identity))
		if len(fields) > 0 {
			res.datum.MismatchFields = fields
			inferredPrior(client.IncrementalReasonCacheMissIdentityMismatch, "historical_dedup")
			return res
		}
	}
	if !d.historicalCacheEntryAvailable(p.state) {
		inferredPrior(client.IncrementalReasonCacheEntryUnavailable, "historical_dedup")
		return res
	}
	if policy.Mode == "none" {
		setReason(client.IncrementalReasonCachePolicyNone, "policy", client.IncrementalProvenanceObserved)
		return res
	}
	setReason(client.IncrementalReasonUnknown, "none", client.IncrementalProvenanceUnknown)
	res.gap = incrementalGap(id, "prior durable evidence is insufficient to attribute this execution to a cache miss reason")
	return res
}

func incrementalNormalizeGaps(in []client.DatasetGap) []client.DatasetGap {
	if len(in) == 0 {
		return []client.DatasetGap{}
	}
	seen := map[string]bool{}
	out := make([]client.DatasetGap, 0, len(in))
	for _, g := range in {
		k := g.Code + "\x00" + g.Subject + "\x00" + g.Message
		if seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, g)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Subject != out[j].Subject {
			return out[i].Subject < out[j].Subject
		}
		if out[i].Code != out[j].Code {
			return out[i].Code < out[j].Code
		}
		return out[i].Message < out[j].Message
	})
	return out
}

func (d *daemon) incrementalLegacyResult(rec *jobRec, policy client.IncrementalCachePolicy, identity client.IncrementalExecutionIdentity) *client.JobIncremental {
	total := rec.Processed + rec.Recovered + rec.Failed + rec.Skipped
	out := &client.JobIncremental{
		SchemaVersion:     client.IncrementalSchemaVersion,
		Available:         false,
		CachePolicy:       policy,
		ExecutionIdentity: identity,
		Counts: client.IncrementalCounts{
			Total:     total,
			Processed: rec.Processed,
			Recovered: rec.Recovered,
			Failed:    rec.Failed,
			Skipped:   rec.Skipped,
			ByReason:  []client.IncrementalReasonCount{},
		},
		Datums:        []client.IncrementalDatum{},
		TransferCache: incrementalTransferCacheUnavailable(),
		Gaps:          []client.DatasetGap{},
	}
	if total > 0 {
		out.Counts.ByReason = []client.IncrementalReasonCount{{Code: client.IncrementalReasonUnknown, Count: total}}
	}
	out.Gaps = incrementalNormalizeGaps(append(out.Gaps, client.DatasetGap{
		Code:    "datum_evidence_unavailable",
		Subject: rec.ID,
		Message: "legacy job record has no per-datum execution evidence; reasons are not guessed",
	}))
	out.Complete = false
	return out
}

func incrementalTransferCacheUnavailable() client.IncrementalTransferCache {
	return client.IncrementalTransferCache{
		Available: false,
		Known:     false,
		Source:    "none",
		Gaps: incrementalNormalizeGaps([]client.DatasetGap{{
			Code:    "worker_cache_evidence_unavailable",
			Subject: "transferCache",
			Message: "no per-job worker transfer-cache evidence is recorded; fleet counters are not attributed to a single job",
		}}),
	}
}

// buildJobIncrementalWithJobs derives the incremental explanation for one
// job. jobs is an optional bounded scan used for prior event attribution;
// historyTruncated carries the scanner's truncation indicator so cut-off
// history becomes an explicit evidence gap instead of new-datum evidence.
func (d *daemon) buildJobIncrementalWithJobs(rec *jobRec, pl *pipelineRec, jobs []jobRec, historyTruncated bool) *client.JobIncremental {
	if rec == nil {
		return nil
	}
	policy := d.incrementalCachePolicy(rec, pl)
	identity := d.incrementalExecutionIdentity(rec, pl)
	dedup := d.explainJobDatumDedup(rec)
	terminal := terminalJobState(rec.State)

	ids := incrementalDatumIDs(rec)

	// Legacy terminal record: counters exist but no per-datum evidence at
	// all. Fail closed rather than guessing reason codes.
	if incrementalTerminalLegacyRecord(rec, terminal) {
		return d.incrementalLegacyResult(rec, policy, identity)
	}

	// Decision-first: when every dispatched datum carries complete recorded
	// decision evidence, the bounded history scan is not consulted at all.
	needHistory := incrementalNeedsHistory(rec, dedup, terminal)
	hist := incrementalHistory{prior: map[string]incrementalPriorEntry{}}
	if needHistory {
		hist = d.incrementalPriorIndex(rec, jobs, historyTruncated)
	}
	out := &client.JobIncremental{
		SchemaVersion:          client.IncrementalSchemaVersion,
		Available:              true,
		CachePolicy:            policy,
		ExecutionIdentity:      identity,
		HistoryScanTruncated:   hist.scanTruncated,
		HistoryScanUsed:        needHistory,
		HistoryScanNotNeeded:   !needHistory,
		HistoryScanRecordsRead: hist.recordsRead,
		Counts: client.IncrementalCounts{
			ByReason: []client.IncrementalReasonCount{},
		},
		Datums:        []client.IncrementalDatum{},
		TransferCache: incrementalTransferCacheUnavailable(),
		Gaps:          []client.DatasetGap{},
	}
	reasonCounts := map[string]int{}
	var gaps []client.DatasetGap
	reconstructionUsed := false
	for _, id := range ids {
		st := dedup[id]
		rawOutcome := rec.DatumStates[id]
		if rawOutcome == "" {
			rawOutcome = st.Outcome
		}
		outcome := incrementalNormalizedOutcome(rawOutcome, terminal)
		res := d.incrementalDatumReason(rec, pl, id, outcome, st, hist, policy, identity)
		if !incrementalDecisionComplete(st.CacheDecision) && res.datum.Outcome != client.IncrementalOutcomeRemaining {
			reconstructionUsed = true
		}
		switch res.datum.Outcome {
		case client.IncrementalOutcomeProcessed:
			out.Counts.Processed++
		case client.IncrementalOutcomeRecovered:
			out.Counts.Recovered++
		case client.IncrementalOutcomeFailed:
			out.Counts.Failed++
		case client.IncrementalOutcomeSkipped:
			out.Counts.Skipped++
		default:
			out.Counts.Remaining++
			res.datum.Outcome = client.IncrementalOutcomeRemaining
			if res.datum.ReasonCode == "" {
				res.datum.ReasonCode = client.IncrementalReasonNotDispatched
				res.datum.Source = "job"
			}
		}
		out.Counts.Total++
		reasonCounts[res.datum.ReasonCode]++
		if res.gap != nil {
			gaps = append(gaps, *res.gap)
		}
		if len(out.Datums) < incrementalDatumsLimit {
			out.Datums = append(out.Datums, res.datum)
		} else {
			out.DatumsTruncated = true
		}
	}
	codes := make([]string, 0, len(reasonCounts))
	for code := range reasonCounts {
		codes = append(codes, code)
	}
	sort.Strings(codes)
	for _, code := range codes {
		if reasonCounts[code] > 0 {
			out.Counts.ByReason = append(out.Counts.ByReason, client.IncrementalReasonCount{Code: code, Count: reasonCounts[code]})
		}
	}
	if out.DatumsTruncated {
		gaps = append(gaps, client.DatasetGap{
			Code:    "datums_truncated",
			Subject: "datums",
			Message: fmt.Sprintf("incremental datum explanations are bounded to %d entries; counts cover all datums", incrementalDatumsLimit),
		})
	}
	if hist.scanTruncated && reconstructionUsed {
		gaps = append(gaps, client.DatasetGap{
			Code:    "history_scan_truncated",
			Subject: "history",
			Message: "bounded job history scan was truncated; predecessor evidence may be incomplete and absence is not reported as new_datum",
		})
	}
	if hist.ambiguous && reconstructionUsed {
		gaps = append(gaps, client.DatasetGap{
			Code:    "history_ordering_ambiguous",
			Subject: "history",
			Message: "same-scope job records lack comparable execution timestamps; ambiguous ordering was excluded from predecessor evidence",
		})
	}
	out.Gaps = incrementalNormalizeGaps(gaps)
	out.Complete = len(out.Gaps) == 0 && !out.DatumsTruncated
	return out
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
