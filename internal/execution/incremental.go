package execution

// Read-only incremental execution/cache explanation domain rules.
//
// This package owns the pure decision-first derivation: execution-time cache
// decision completeness and precedence, historical predecessor eligibility
// (same pipeline, cache namespace and live/historical class, strictly earlier
// finish time, deterministic tie ordering), isolation cache namespace rules,
// reason selection, evidence completeness, gaps, truncation flags and
// conserved aggregate counts. The root API adapter (api_incremental.go) stays
// responsible for reading durable job records and blobs, supplying bounded
// history records, response formatting and navigation link targets. The
// domain holds no daemon state, globals, storage access, or wire transport.
// See docs/reference/json-contracts.md and docs/contributing/package-boundaries.md.

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"sandman/client"
)

// IncrementalDatumsLimit bounds the per-datum explanation list; counts still
// cover every datum.
const IncrementalDatumsLimit = 200

const (
	incrementalStateSuccess   = "success"
	incrementalStateRecovered = "recovered"
	incrementalStateFailed    = "failed"
	incrementalStateFailure   = "failure"
	incrementalStateSkipped   = "skipped"
)

// IncrementalCacheDecision is the durable execution-time decision recorded on
// a datum state.
type IncrementalCacheDecision struct {
	Reason               string
	Source               string
	PreviousOutcome      string
	PreviousOutputCommit string
	PriorJobID           string
	MismatchFields       []string
}

// IncrementalDatumState is the neutral view of one durable datum result.
// BlobHashes are the output blob content hashes needed to verify historical
// cache-entry availability; the caller performs the storage check.
type IncrementalDatumState struct {
	Hash                    string
	Outcome                 string
	OutputCommit            string
	CarriedFromJob          string
	CarriedFromOutputCommit string
	ExecutionIdentity       client.ExecutionIdentity
	BlobHashes              []string
	CacheDecision           *IncrementalCacheDecision
}

// IncrementalJob is the neutral view of one durable job record needed to
// derive its incremental explanation or to classify it as predecessor
// history. Pipeline-derived plan facts (historical mode, cache policy,
// reprocess) are projected by the caller from the persisted record.
type IncrementalJob struct {
	ID       string
	Pipeline string
	State    string

	Started          string
	ExecutionStarted string
	Finished         string

	Version          int
	ReplayOf         string
	ReplayMode       string
	ReplayOnlyDatums []string
	BackfillID       string

	HasPlan                  bool
	PlanMode                 string
	PlanCachePolicyMode      string
	PlanCachePolicyNamespace string
	SideEffectsHistorical    bool

	PipelineVersion   int
	PipelineReprocess bool
	ServiceOrSpout    bool

	DatumIDs     []string
	DatumStates  map[string]string
	DatumResults map[string]IncrementalDatumState

	Processed int
	Recovered int
	Failed    int
	Skipped   int
}

// IncrementalPriorEntry is the latest eligible durable predecessor result for
// one datum.
type IncrementalPriorEntry struct {
	State IncrementalDatumState
	JobID string
}

// IncrementalHistory is the bounded, reconstructible predecessor evidence.
type IncrementalHistory struct {
	Prior          map[string]IncrementalPriorEntry
	ScanTruncated  bool
	Ambiguous      bool
	CurrentUntimed bool
	RecordsRead    int
}

// IncrementalInput is the pure data/callbacks needed to build one job's
// explanation. Jobs is an optional supplied bounded scan; when nil and the
// decision is not complete, Scan is called once. EntryAvailable performs the
// historical output-blob storage check; EvidenceTarget formats navigation
// links. Neither callback may mutate domain state.
type IncrementalInput struct {
	Job              IncrementalJob
	Terminal         bool
	Dedup            map[string]IncrementalDatumState
	Identity         client.IncrementalExecutionIdentity
	Jobs             []IncrementalJob
	HistoryTruncated bool
	Scan             func() ([]IncrementalJob, bool)
	EntryAvailable   func(blobHashes []string) bool
	EvidenceTarget   func(jobID, kind, id string) string
}

// IncrementalSummary exposes domain result counters independent of wire
// rendering: recorded/inferred/unknown decisions, gaps, reconstruction and
// truncation evidence.
type IncrementalSummary struct {
	Total                  int
	Recorded               int
	Inferred               int
	Unknown                int
	Gaps                   int
	ReconstructionUsed     bool
	HistoryScanUsed        bool
	HistoryScanNotNeeded   bool
	HistoryScanTruncated   bool
	HistoryScanRecordsRead int
	DatumsTruncated        bool
	Available              bool
	Complete               bool
}

// IncrementalResult is the domain result: the wire-compatible explanation
// block plus the summary counters.
type IncrementalResult struct {
	Incremental *client.JobIncremental
	Summary     IncrementalSummary
}

// SanitizeCacheNamespace makes a cache namespace a safe single path
// component, matching replay branch sanitization.
func SanitizeCacheNamespace(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_', r == '.':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	out := strings.TrimLeft(b.String(), ".")
	if out == "" {
		return "historical"
	}
	return out
}

func incrementalPlanModeHistorical(mode string) bool {
	switch PlanMode(mode) {
	case ModeReplay, ModeFailedOnly, ModeBackfill:
		return true
	}
	return false
}

// IncrementalJobHistorical reports whether a job record represents a
// historical execution (replay, failed-only replay, or backfill), including
// legacy records classified by lineage or side-effect policy.
func IncrementalJobHistorical(job IncrementalJob) bool {
	if job.SideEffectsHistorical || job.ReplayOf != "" || job.BackfillID != "" {
		return true
	}
	if job.ReplayMode != "" {
		return true
	}
	return job.HasPlan && incrementalPlanModeHistorical(job.PlanMode)
}

// IncrementalHistoricalDedupNamespace returns the isolated cache namespace
// for a historical job record. Live jobs return "" (the live dedup table).
func IncrementalHistoricalDedupNamespace(job IncrementalJob) string {
	if job.ReplayOf != "" {
		return SanitizeCacheNamespace("replay-" + job.ReplayOf)
	}
	if job.BackfillID != "" {
		return SanitizeCacheNamespace("backfill-" + job.BackfillID)
	}
	if job.ID != "" {
		return SanitizeCacheNamespace("job-" + job.ID)
	}
	return "historical"
}

// IncrementalScope is a job's history classification and cache namespace.
// Replay and backfill executions are isolated from live history and from each
// other.
type IncrementalScope struct {
	Historical bool
	Namespace  string
}

// IncrementalScopeFor classifies a job's live/historical history scope and
// cache namespace using the persisted execution-plan cache policy, isolated
// historical namespace rules and legacy lineage fields.
func IncrementalScopeFor(job IncrementalJob) IncrementalScope {
	if !IncrementalJobHistorical(job) {
		return IncrementalScope{}
	}
	if job.HasPlan && job.PlanCachePolicyMode == CachePolicyIsolatedHistorical {
		if ns := strings.TrimSpace(job.PlanCachePolicyNamespace); ns != "" {
			return IncrementalScope{Historical: true, Namespace: SanitizeCacheNamespace(ns)}
		}
	}
	return IncrementalScope{Historical: true, Namespace: IncrementalHistoricalDedupNamespace(job)}
}

// IncrementalCachePolicyFor derives the explanation cache policy from the
// persisted plan, cacheless pipeline kinds, or isolated historical scope.
func IncrementalCachePolicyFor(job IncrementalJob) client.IncrementalCachePolicy {
	out := client.IncrementalCachePolicy{Mode: "live"}
	if job.HasPlan {
		if m := strings.TrimSpace(job.PlanCachePolicyMode); m != "" {
			out.Mode = m
		}
		out.Namespace = job.PlanCachePolicyNamespace
		return out
	}
	if job.ServiceOrSpout {
		out.Mode = "none"
		return out
	}
	if IncrementalJobHistorical(job) {
		out.Mode = "isolated-historical"
		out.Namespace = IncrementalScopeFor(job).Namespace
	}
	return out
}

// IncrementalDecisionComplete reports whether a recorded execution-time
// cache decision carries every field required to explain its datum without
// consulting job history. new_datum records an intentionally absent
// predecessor and is complete without a prior job identity; reasons that
// depend on a predecessor require the recorded prior job identity.
func IncrementalDecisionComplete(dec *IncrementalCacheDecision) bool {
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

// IncrementalDatumIDs returns the sorted union of datum ids known to a job.
func IncrementalDatumIDs(job IncrementalJob) []string {
	idSet := map[string]bool{}
	for _, id := range job.DatumIDs {
		if id != "" {
			idSet[id] = true
		}
	}
	for id := range job.DatumStates {
		if id != "" {
			idSet[id] = true
		}
	}
	for id := range job.DatumResults {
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

// IncrementalTerminalLegacyRecord reports a terminal job whose counters exist
// but that has no per-datum evidence at all; reasons must fail closed.
func IncrementalTerminalLegacyRecord(job IncrementalJob, terminal bool) bool {
	return len(job.DatumStates) == 0 && len(job.DatumResults) == 0 && terminal &&
		(job.Processed+job.Recovered+job.Failed+job.Skipped) > 0
}

// IncrementalNormalizedOutcome maps a durable datum outcome onto the closed
// incremental outcome vocabulary.
func IncrementalNormalizedOutcome(raw string, terminal bool) string {
	switch raw {
	case incrementalStateSuccess:
		return client.IncrementalOutcomeProcessed
	case incrementalStateRecovered:
		return client.IncrementalOutcomeRecovered
	case incrementalStateFailed, incrementalStateFailure:
		return client.IncrementalOutcomeFailed
	case incrementalStateSkipped:
		return client.IncrementalOutcomeSkipped
	}
	if !terminal {
		return client.IncrementalOutcomeRemaining
	}
	return ""
}

// IncrementalNeedsHistory reports whether at least one dispatched datum
// lacks complete recorded cache decision evidence and therefore requires
// bounded history reconstruction. Fully recorded jobs skip the scan.
func IncrementalNeedsHistory(job IncrementalJob, dedup map[string]IncrementalDatumState, terminal bool) bool {
	if IncrementalTerminalLegacyRecord(job, terminal) {
		return false
	}
	for _, id := range IncrementalDatumIDs(job) {
		st := dedup[id]
		rawOutcome := job.DatumStates[id]
		if rawOutcome == "" {
			rawOutcome = st.Outcome
		}
		if IncrementalNormalizedOutcome(rawOutcome, terminal) == client.IncrementalOutcomeRemaining {
			continue
		}
		if !IncrementalDecisionComplete(st.CacheDecision) {
			return true
		}
	}
	return false
}

func incrementalParseTime(s string) time.Time {
	if s == "" {
		return time.Time{}
	}
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t
	}
	return time.Time{}
}

// IncrementalJobStartTime returns the job's execution start (falling back to
// queue-entry time for legacy records).
func IncrementalJobStartTime(job IncrementalJob) time.Time {
	if t := incrementalParseTime(job.ExecutionStarted); !t.IsZero() {
		return t
	}
	return incrementalParseTime(job.Started)
}

// IncrementalJobEndTime returns the job's recorded finish time.
func IncrementalJobEndTime(job IncrementalJob) time.Time {
	return incrementalParseTime(job.Finished)
}

// IncrementalPriorIndex collects, for each datum id, the most recent eligible
// durable predecessor result observed for the same pipeline and cache
// namespace. Eligibility is strict: the predecessor must be historical-class
// compatible, in the same cache namespace, have a recorded finish timestamp
// strictly before this job's execution start, and never be the current job, a
// future job, a concurrent job, or an equal-boundary tie. Untimed same-scope
// jobs are excluded and flagged ambiguous; ordering among eligible
// predecessors is deterministic by finish time, start time, then id (the
// latest wins).
func IncrementalPriorIndex(current IncrementalJob, jobs []IncrementalJob, scanTruncated bool) IncrementalHistory {
	hist := IncrementalHistory{Prior: map[string]IncrementalPriorEntry{}, ScanTruncated: scanTruncated}
	curStart := IncrementalJobStartTime(current)
	if curStart.IsZero() {
		hist.CurrentUntimed = true
	}
	curHistorical := IncrementalJobHistorical(current)
	curNamespace := IncrementalScopeFor(current).Namespace
	type candidate struct {
		job     *IncrementalJob
		end     time.Time
		started string
	}
	candidates := make([]candidate, 0, len(jobs))
	seen := map[string]bool{}
	for i := range jobs {
		j := &jobs[i]
		if j.ID == "" || j.ID == current.ID || j.Pipeline != current.Pipeline || seen[j.ID] {
			continue
		}
		if IncrementalJobHistorical(*j) != curHistorical {
			continue
		}
		if IncrementalScopeFor(*j).Namespace != curNamespace {
			continue
		}
		seen[j.ID] = true
		if curStart.IsZero() {
			hist.Ambiguous = true
			continue
		}
		end := IncrementalJobEndTime(*j)
		if end.IsZero() {
			hist.Ambiguous = true
			continue
		}
		// Strictly earlier execution only: a job finishing at or after this
		// job's execution start is future, concurrent, or an equal boundary
		// tie and can never be its predecessor.
		if !end.Before(curStart) {
			continue
		}
		started := j.ExecutionStarted
		if started == "" {
			started = j.Started
		}
		candidates = append(candidates, candidate{job: j, end: end, started: started})
	}
	hist.RecordsRead = len(candidates)
	sort.SliceStable(candidates, func(i, j int) bool {
		if !candidates[i].end.Equal(candidates[j].end) {
			return candidates[i].end.Before(candidates[j].end)
		}
		if candidates[i].started != candidates[j].started {
			return candidates[i].started < candidates[j].started
		}
		return candidates[i].job.ID < candidates[j].job.ID
	})
	for _, c := range candidates {
		for id, st := range c.job.DatumResults {
			hist.Prior[id] = IncrementalPriorEntry{State: st, JobID: c.job.ID}
		}
	}
	return hist
}

// IncrementalIdentityMismatchReasons builds the fixed-order human-readable
// evidence for a cache identity mismatch.
func IncrementalIdentityMismatchReasons(got, want client.ExecutionIdentity) []string {
	var out []string
	if got.PipelineVersion != want.PipelineVersion {
		out = append(out, "pipelineVersion")
	}
	if got.SpecCommit != want.SpecCommit {
		out = append(out, "specCommit")
	}
	if got.TransformHash != want.TransformHash {
		out = append(out, "transformHash")
	}
	if got.ImageDigest != want.ImageDigest {
		out = append(out, "imageDigest")
	}
	if got.ExecutionConfigHash != want.ExecutionConfigHash {
		out = append(out, "execConfigHash")
	}
	return out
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

// IncrementalNormalizeGaps returns a deterministic, de-duplicated, sorted gap
// list.
func IncrementalNormalizeGaps(in []client.DatasetGap) []client.DatasetGap {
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

// IncrementalTransferCacheUnavailable reports the explicit worker
// transfer-cache unavailable evidence; fleet counters are never attributed to
// one job.
func IncrementalTransferCacheUnavailable() client.IncrementalTransferCache {
	return client.IncrementalTransferCache{
		Available: false,
		Known:     false,
		Source:    "none",
		Gaps: IncrementalNormalizeGaps([]client.DatasetGap{{
			Code:    "worker_cache_evidence_unavailable",
			Subject: "transferCache",
			Message: "no per-job worker transfer-cache evidence is recorded; fleet counters are not attributed to a single job",
		}}),
	}
}

func incrementalGap(subject, message string) *client.DatasetGap {
	return &client.DatasetGap{Code: "cache_reason_unavailable", Subject: subject, Message: message}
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

func incrementalRelatedHistory(p IncrementalPriorEntry) *client.IncrementalRelatedHistory {
	if p.JobID == "" && p.State.Outcome == "" && p.State.OutputCommit == "" && p.State.CarriedFromOutputCommit == "" {
		return nil
	}
	return &client.IncrementalRelatedHistory{
		Provenance:   client.IncrementalProvenanceInferred,
		JobID:        p.JobID,
		Outcome:      p.State.Outcome,
		OutputCommit: incrementalFirstNonEmpty(p.State.OutputCommit, p.State.CarriedFromOutputCommit),
	}
}

func incrementalFirstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

func incrementalContains(in []string, v string) bool {
	for _, s := range in {
		if s == v {
			return true
		}
	}
	return false
}

func incrementalTarget(in IncrementalInput, jobID, kind, id string) string {
	if in.EvidenceTarget == nil {
		return ""
	}
	return in.EvidenceTarget(jobID, kind, id)
}

func incrementalJobEvidence(in IncrementalInput, jobID string) client.IncrementalEvidence {
	return client.IncrementalEvidence{
		Kind:   "job",
		ID:     jobID,
		Target: incrementalTarget(in, jobID, "job", jobID),
	}
}

func incrementalSortEvidence(ev []client.IncrementalEvidence) {
	sort.SliceStable(ev, func(i, j int) bool {
		if ev[i].Kind != ev[j].Kind {
			return ev[i].Kind < ev[j].Kind
		}
		if ev[i].ID != ev[j].ID {
			return ev[i].ID < ev[j].ID
		}
		return ev[i].Target < ev[j].Target
	})
}

func incrementalDatumEvidence(in IncrementalInput, jobID, datumID string) []client.IncrementalEvidence {
	out := []client.IncrementalEvidence{
		{Kind: "datum", ID: datumID, Target: incrementalTarget(in, jobID, "datum", datumID)},
		{Kind: "job", ID: jobID, Target: incrementalTarget(in, jobID, "job", jobID)},
	}
	incrementalSortEvidence(out)
	return out
}

func incrementalEntryAvailable(in IncrementalInput, st IncrementalDatumState) bool {
	if in.EntryAvailable == nil {
		return false
	}
	return in.EntryAvailable(st.BlobHashes)
}

type incrementalDatumResult struct {
	datum client.IncrementalDatum
	gap   *client.DatasetGap
}

func incrementalDatumReason(in IncrementalInput, job IncrementalJob, id, outcome string, st IncrementalDatumState, hist IncrementalHistory, policy client.IncrementalCachePolicy, identity client.IncrementalExecutionIdentity) incrementalDatumResult {
	ev := incrementalDatumEvidence(in, job.ID, id)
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
			res.datum.Evidence = append(res.datum.Evidence, incrementalJobEvidence(in, dec.PriorJobID))
			incrementalSortEvidence(res.datum.Evidence)
		}
		if !IncrementalDecisionComplete(dec) {
			if p, ok := hist.Prior[id]; ok {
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
	if outcome == client.IncrementalOutcomeSkipped || st.Outcome == incrementalStateSkipped {
		if outcome == "" {
			res.datum.Outcome = client.IncrementalOutcomeSkipped
		}
		if p, ok := hist.Prior[id]; ok {
			// Supplementary inferred history only; primary observed fields
			// are never populated from reconstructed history.
			res.datum.RelatedHistory = incrementalRelatedHistory(p)
		}
		switch {
		case st.CarriedFromJob != "":
			setReason(client.IncrementalReasonCarriedReplayResult, "carried_replay", client.IncrementalProvenanceObserved)
			res.datum.PreviousOutcome = incrementalFirstNonEmpty(res.datum.PreviousOutcome, incrementalStateSuccess)
			res.datum.PreviousOutputCommit = incrementalFirstNonEmpty(res.datum.PreviousOutputCommit, st.CarriedFromOutputCommit)
		case policy.Mode == "live":
			if st.Outcome == incrementalStateSuccess && strings.TrimSpace(st.Hash) != "" {
				setReason(client.IncrementalReasonLiveDedupHit, "live_dedup", client.IncrementalProvenanceObserved)
			} else {
				setReason(client.IncrementalReasonUnknown, "none", client.IncrementalProvenanceUnknown)
				res.gap = incrementalGap(id, "skipped datum has no complete live-cache evidence; a cache hit is not inferred from skipped state alone")
			}
		case policy.Mode == "isolated-historical":
			got := st.ExecutionIdentity
			completeEqual := got.Complete() && identity.Complete && len(IncrementalIdentityMismatchReasons(got, incrementalIdentityClient(identity))) == 0
			if st.Outcome == incrementalStateSuccess && strings.TrimSpace(st.Hash) != "" && completeEqual {
				if incrementalEntryAvailable(in, st) {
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
	if job.ReplayMode == client.ReplayModeFailedOnly && job.ReplayOf != "" && incrementalContains(job.ReplayOnlyDatums, id) {
		setReason(client.IncrementalReasonFailedOnlySelected, "replay", client.IncrementalProvenanceObserved)
		if p, ok := hist.Prior[id]; ok {
			res.datum.RelatedHistory = incrementalRelatedHistory(p)
		}
		return res
	}
	if job.ReplayOf != "" {
		setReason(client.IncrementalReasonReplayForceExecute, "replay", client.IncrementalProvenanceObserved)
		if p, ok := hist.Prior[id]; ok {
			res.datum.RelatedHistory = incrementalRelatedHistory(p)
		}
		return res
	}
	if policy.Mode == "live" && !IncrementalJobHistorical(job) && job.PipelineReprocess && (job.Version == 0 || job.Version == job.PipelineVersion) {
		setReason(client.IncrementalReasonReprocessRequested, "pipeline", client.IncrementalProvenanceObserved)
		if p, ok := hist.Prior[id]; ok {
			res.datum.RelatedHistory = incrementalRelatedHistory(p)
		}
		return res
	}
	p, hasPrior := hist.Prior[id]
	if !hasPrior {
		// Absence of a recorded execution-time decision and absence of an
		// eligible predecessor is not evidence of a new datum: history may
		// have been pruned, truncated, or the timing unorderable.
		setReason(client.IncrementalReasonInsufficientHistory, "history", client.IncrementalProvenanceUnknown)
		msg := "no recorded execution-time cache decision and no eligible earlier durable predecessor; absence may reflect pruned or legacy history"
		switch {
		case hist.ScanTruncated:
			msg = "bounded job history scan was truncated before reaching all jobs; absence of an eligible predecessor is not new-datum evidence"
		case hist.Ambiguous || hist.CurrentUntimed:
			msg = "same-scope job records lack comparable execution timestamps; predecessor ordering is ambiguous and absence is not new-datum evidence"
		}
		res.gap = incrementalGap(id, msg)
		return res
	}
	res.datum.RelatedHistory = incrementalRelatedHistory(p)
	inferredPrior := func(code, source string) {
		setReason(code, source, client.IncrementalProvenanceInferred)
		res.datum.PreviousJobID = p.JobID
		res.datum.PreviousOutcome = p.State.Outcome
		res.datum.PreviousOutputCommit = incrementalFirstNonEmpty(p.State.OutputCommit, p.State.CarriedFromOutputCommit)
		if p.JobID != "" {
			res.datum.Evidence = append(res.datum.Evidence, incrementalJobEvidence(in, p.JobID))
			incrementalSortEvidence(res.datum.Evidence)
		}
		res.gap = incrementalDecisionReconstructedGap(id)
	}
	if p.State.Hash != "" && st.Hash != "" && p.State.Hash != st.Hash {
		inferredPrior(client.IncrementalReasonCacheMissInputChanged, "cache")
		return res
	}
	if p.State.Outcome != "" && p.State.Outcome != incrementalStateSuccess {
		inferredPrior(client.IncrementalReasonCacheMissPrevFailure, "cache")
		return res
	}
	if policy.Mode == "isolated-historical" {
		got := p.State.ExecutionIdentity
		if !got.Complete() || !identity.Complete {
			inferredPrior(client.IncrementalReasonCacheMissIdentityUnavail, "historical_dedup")
			return res
		}
		fields := IncrementalIdentityMismatchReasons(got, incrementalIdentityClient(identity))
		if len(fields) > 0 {
			res.datum.MismatchFields = fields
			inferredPrior(client.IncrementalReasonCacheMissIdentityMismatch, "historical_dedup")
			return res
		}
	}
	if !incrementalEntryAvailable(in, p.State) {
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

// IncrementalLegacyResult returns the explicit unavailable explanation for
// a terminal legacy record with counters but no per-datum evidence.
func IncrementalLegacyResult(job IncrementalJob, policy client.IncrementalCachePolicy, identity client.IncrementalExecutionIdentity) IncrementalResult {
	total := job.Processed + job.Recovered + job.Failed + job.Skipped
	out := &client.JobIncremental{
		SchemaVersion:     client.IncrementalSchemaVersion,
		Available:         false,
		CachePolicy:       policy,
		ExecutionIdentity: identity,
		Counts: client.IncrementalCounts{
			Total:     total,
			Processed: job.Processed,
			Recovered: job.Recovered,
			Failed:    job.Failed,
			Skipped:   job.Skipped,
			ByReason:  []client.IncrementalReasonCount{},
		},
		Datums:        []client.IncrementalDatum{},
		TransferCache: IncrementalTransferCacheUnavailable(),
		Gaps:          []client.DatasetGap{},
	}
	if total > 0 {
		out.Counts.ByReason = []client.IncrementalReasonCount{{Code: client.IncrementalReasonUnknown, Count: total}}
	}
	out.Gaps = IncrementalNormalizeGaps(append(out.Gaps, client.DatasetGap{
		Code:    "datum_evidence_unavailable",
		Subject: job.ID,
		Message: "legacy job record has no per-datum execution evidence; reasons are not guessed",
	}))
	out.Complete = false
	return IncrementalResult{
		Incremental: out,
		Summary: IncrementalSummary{
			Total:     total,
			Unknown:   total,
			Gaps:      len(out.Gaps),
			Available: false,
			Complete:  false,
		},
	}
}

// BuildIncremental derives one job's incremental explanation with the
// decision-first early path: complete recorded decisions never invoke the
// history scan; partial legacy records reconstruct only missing pieces from
// one bounded scan; unavailable evidence yields explicit gaps, never
// new_datum. Aggregate counts, gap normalization and truncation flags are
// derived here.
func BuildIncremental(in IncrementalInput) IncrementalResult {
	job := in.Job
	policy := IncrementalCachePolicyFor(job)
	identity := in.Identity
	terminal := in.Terminal
	ids := IncrementalDatumIDs(job)

	if IncrementalTerminalLegacyRecord(job, terminal) {
		return IncrementalLegacyResult(job, policy, identity)
	}

	// Decision-first: when every dispatched datum carries complete recorded
	// decision evidence, the bounded history scan is not consulted at all.
	needHistory := IncrementalNeedsHistory(job, in.Dedup, terminal)
	hist := IncrementalHistory{Prior: map[string]IncrementalPriorEntry{}}
	if needHistory {
		jobs := in.Jobs
		historyTruncated := in.HistoryTruncated
		if jobs == nil && in.Scan != nil {
			scanned, truncated := in.Scan()
			if scanned != nil || truncated {
				jobs = scanned
				if truncated {
					historyTruncated = true
				}
			}
		}
		hist = IncrementalPriorIndex(job, jobs, historyTruncated)
	}
	out := &client.JobIncremental{
		SchemaVersion:          client.IncrementalSchemaVersion,
		Available:              true,
		CachePolicy:            policy,
		ExecutionIdentity:      identity,
		HistoryScanTruncated:   hist.ScanTruncated,
		HistoryScanUsed:        needHistory,
		HistoryScanNotNeeded:   !needHistory,
		HistoryScanRecordsRead: hist.RecordsRead,
		Counts: client.IncrementalCounts{
			ByReason: []client.IncrementalReasonCount{},
		},
		Datums:        []client.IncrementalDatum{},
		TransferCache: IncrementalTransferCacheUnavailable(),
		Gaps:          []client.DatasetGap{},
	}
	reasonCounts := map[string]int{}
	var gaps []client.DatasetGap
	reconstructionUsed := false
	summary := IncrementalSummary{Total: len(ids), Available: true}
	for _, id := range ids {
		st := in.Dedup[id]
		rawOutcome := job.DatumStates[id]
		if rawOutcome == "" {
			rawOutcome = st.Outcome
		}
		outcome := IncrementalNormalizedOutcome(rawOutcome, terminal)
		res := incrementalDatumReason(in, job, id, outcome, st, hist, policy, identity)
		if !IncrementalDecisionComplete(st.CacheDecision) && res.datum.Outcome != client.IncrementalOutcomeRemaining {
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
		switch res.datum.Provenance {
		case client.IncrementalProvenanceObserved:
			summary.Recorded++
		case client.IncrementalProvenanceInferred:
			summary.Inferred++
		case client.IncrementalProvenanceUnknown:
			summary.Unknown++
		}
		if res.gap != nil {
			gaps = append(gaps, *res.gap)
		}
		if len(out.Datums) < IncrementalDatumsLimit {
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
			Message: fmt.Sprintf("incremental datum explanations are bounded to %d entries; counts cover all datums", IncrementalDatumsLimit),
		})
	}
	if hist.ScanTruncated && reconstructionUsed {
		gaps = append(gaps, client.DatasetGap{
			Code:    "history_scan_truncated",
			Subject: "history",
			Message: "bounded job history scan was truncated; predecessor evidence may be incomplete and absence is not reported as new_datum",
		})
	}
	if hist.Ambiguous && reconstructionUsed {
		gaps = append(gaps, client.DatasetGap{
			Code:    "history_ordering_ambiguous",
			Subject: "history",
			Message: "same-scope job records lack comparable execution timestamps; ambiguous ordering was excluded from predecessor evidence",
		})
	}
	out.Gaps = IncrementalNormalizeGaps(gaps)
	out.Complete = len(out.Gaps) == 0 && !out.DatumsTruncated

	summary.Gaps = len(out.Gaps)
	summary.ReconstructionUsed = reconstructionUsed
	summary.HistoryScanUsed = out.HistoryScanUsed
	summary.HistoryScanNotNeeded = out.HistoryScanNotNeeded
	summary.HistoryScanTruncated = out.HistoryScanTruncated
	summary.HistoryScanRecordsRead = out.HistoryScanRecordsRead
	summary.DatumsTruncated = out.DatumsTruncated
	summary.Complete = out.Complete
	return IncrementalResult{Incremental: out, Summary: summary}
}
