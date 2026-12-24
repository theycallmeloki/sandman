package client

// Incremental execution and cache explanation wire contract (schema
// version 1). The document is attached additively to ExplainJob
// (`GET /api/v1/explain/job/{id}`) and per-datum on DatumInfo
// (`GET /api/v1/jobs/{id}/datums` and `/datums/{datumID}`). It explains
// reused (skipped) versus executed/new/changed/retried work from existing
// durable execution evidence without fabricating cache hits. See
// docs/reference/json-contracts.md and docs/reference/worker-cache.md.

// IncrementalSchemaVersion is the schema version of JobIncremental and
// DatumIncremental.
const IncrementalSchemaVersion = 1

// Closed incremental datum outcome vocabulary.
const (
	IncrementalOutcomeProcessed = "processed"
	IncrementalOutcomeRecovered = "recovered"
	IncrementalOutcomeFailed    = "failed"
	IncrementalOutcomeSkipped   = "skipped"
	IncrementalOutcomeRemaining = "remaining"
)

// Closed incremental reason code vocabulary. Precedence is deterministic:
// first match wins as documented in the reference contract.
const (
	IncrementalReasonNotDispatched             = "not_dispatched"
	IncrementalReasonCarriedReplayResult       = "carried_replay_result"
	IncrementalReasonLiveDedupHit              = "live_dedup_hit"
	IncrementalReasonHistoricalDedupHit        = "historical_dedup_hit"
	IncrementalReasonFailedOnlySelected        = "failed_only_selected"
	IncrementalReasonReplayForceExecute        = "replay_force_execute"
	IncrementalReasonReprocessRequested        = "reprocess_requested"
	IncrementalReasonNewDatum                  = "new_datum"
	IncrementalReasonCacheMissInputChanged     = "cache_miss_input_changed"
	IncrementalReasonCacheMissPrevFailure      = "cache_miss_previous_failure"
	IncrementalReasonCacheMissIdentityUnavail  = "cache_miss_identity_unavailable"
	IncrementalReasonCacheMissIdentityMismatch = "cache_miss_identity_mismatch"
	IncrementalReasonCacheEntryUnavailable     = "cache_entry_unavailable"
	IncrementalReasonCachePolicyNone           = "cache_policy_none"
	// IncrementalReasonInsufficientHistory marks an executed datum whose
	// reason cannot be established from recorded execution evidence or a
	// complete, orderable history scan (for example truncated/pruned
	// history, missing timestamps, or ambiguous ordering). Absence of
	// evidence is never reported as new_datum.
	IncrementalReasonInsufficientHistory = "insufficient_history"
	IncrementalReasonUnknown             = "unknown"
)

// Provenance values distinguish recorded execution-time facts from reasons
// reconstructed out of durable job history and honest unknowns.
const (
	IncrementalProvenanceObserved = "observed"
	IncrementalProvenanceInferred = "inferred"
	IncrementalProvenanceUnknown  = "unknown"
)

// IncrementalCachePolicy mirrors the persisted plan cache policy.
type IncrementalCachePolicy struct {
	Mode      string `json:"mode"`
	Namespace string `json:"namespace,omitempty"`
}

// IncrementalExecutionIdentity projects the job's execution identity plus a
// closed completeness flag. An incomplete identity can never prove cache
// equivalence.
type IncrementalExecutionIdentity struct {
	PipelineVersion int    `json:"pipelineVersion"`
	SpecCommit      string `json:"specCommit"`
	TransformHash   string `json:"transformHash"`
	ImageDigest     string `json:"imageDigest"`
	ExecConfigHash  string `json:"execConfigHash"`
	Complete        bool   `json:"complete"`
}

// IncrementalReasonCount is one reason code and its datum count.
type IncrementalReasonCount struct {
	Code  string `json:"code"`
	Count int    `json:"count"`
}

// IncrementalCounts are the datum conservation counts plus by-reason totals.
// Invariants: Total = Processed + Recovered + Failed + Skipped + Remaining;
// ByReason counts sum to Total; zero-count reasons are omitted.
type IncrementalCounts struct {
	Total     int                      `json:"total"`
	Processed int                      `json:"processed"`
	Recovered int                      `json:"recovered"`
	Failed    int                      `json:"failed"`
	Skipped   int                      `json:"skipped"`
	Remaining int                      `json:"remaining"`
	ByReason  []IncrementalReasonCount `json:"byReason"`
}

// IncrementalEvidence is one stable read-only evidence reference.
type IncrementalEvidence struct {
	Kind   string `json:"kind"`
	ID     string `json:"id"`
	Target string `json:"target"`
}

// IncrementalObservedDecision is the recorded execution-time cache/reuse
// decision stamped onto the datum result at plan time. It is additive and
// present only when the durable datum result carries recorded decision
// evidence; it never contains reconstructed history.
type IncrementalObservedDecision struct {
	Recorded             bool     `json:"recorded"`
	Reason               string   `json:"reason"`
	Source               string   `json:"source"`
	PriorJobID           string   `json:"priorJobId,omitempty"`
	PreviousOutcome      string   `json:"previousOutcome,omitempty"`
	PreviousOutputCommit string   `json:"previousOutputCommit,omitempty"`
	MismatchFields       []string `json:"mismatchFields"`
}

// IncrementalRelatedHistory is supplementary predecessor evidence
// reconstructed from a bounded scan of durable earlier job records. It is
// always inferred and is kept separate from the primary observed decision
// fields so reconstructed history can never overwrite recorded evidence.
type IncrementalRelatedHistory struct {
	Provenance   string `json:"provenance"`
	JobID        string `json:"jobId"`
	Outcome      string `json:"outcome,omitempty"`
	OutputCommit string `json:"outputCommit,omitempty"`
}

// IncrementalDatum explains one datum's primary reason code and evidence.
// MismatchFields uses the fixed order pipelineVersion, specCommit,
// transformHash, imageDigest, execConfigHash. ObservedDecision carries the
// recorded execution-time decision when present; RelatedHistory carries
// supplementary inferred predecessor evidence separately.
type IncrementalDatum struct {
	DatumID                 string                       `json:"datumId"`
	Outcome                 string                       `json:"outcome"`
	ReasonCode              string                       `json:"reasonCode"`
	Source                  string                       `json:"source"`
	Provenance              string                       `json:"provenance"`
	InputHash               string                       `json:"inputHash"`
	PreviousJobID           string                       `json:"previousJobId"`
	PreviousOutcome         string                       `json:"previousOutcome"`
	PreviousOutputCommit    string                       `json:"previousOutputCommit"`
	CarriedFromJob          string                       `json:"carriedFromJob"`
	CarriedFromOutputCommit string                       `json:"carriedFromOutputCommit"`
	MismatchFields          []string                     `json:"mismatchFields"`
	Evidence                []IncrementalEvidence        `json:"evidence"`
	ObservedDecision        *IncrementalObservedDecision `json:"observedDecision,omitempty"`
	RelatedHistory          *IncrementalRelatedHistory   `json:"relatedHistory,omitempty"`
}

// IncrementalTransferCache reports fleet/attempt worker input-cache
// evidence only when available for the job. It is always explicit
// unavailable with a gap when no per-job evidence exists; values are null
// (not zero) when unknown.
type IncrementalTransferCache struct {
	Available   bool         `json:"available"`
	Known       bool         `json:"known"`
	Source      string       `json:"source"`
	Hits        *uint64      `json:"hits"`
	Misses      *uint64      `json:"misses"`
	BytesSaved  *uint64      `json:"bytesSaved"`
	Corruptions *uint64      `json:"corruptions"`
	Evictions   *uint64      `json:"evictions"`
	Gaps        []DatasetGap `json:"gaps"`
}

// JobIncremental is the additive incremental explanation block embedded on
// ExplainJob. HistoryScanNotNeeded reports that required cache decision
// evidence was complete for every datum and the bounded job-history scan
// was skipped; HistoryScanUsed reports that it was consulted and
// HistoryScanRecordsRead counts the job records read.
type JobIncremental struct {
	SchemaVersion          int                          `json:"schemaVersion"`
	Available              bool                         `json:"available"`
	CachePolicy            IncrementalCachePolicy       `json:"cachePolicy"`
	ExecutionIdentity      IncrementalExecutionIdentity `json:"executionIdentity"`
	Counts                 IncrementalCounts            `json:"counts"`
	Datums                 []IncrementalDatum           `json:"datums"`
	DatumsTruncated        bool                         `json:"datumsTruncated"`
	HistoryScanTruncated   bool                         `json:"historyScanTruncated"`
	HistoryScanUsed        bool                         `json:"historyScanUsed"`
	HistoryScanNotNeeded   bool                         `json:"historyScanNotNeeded"`
	HistoryScanRecordsRead int                          `json:"historyScanRecordsRead"`
	TransferCache          IncrementalTransferCache     `json:"transferCache"`
	Gaps                   []DatasetGap                 `json:"gaps"`
	Complete               bool                         `json:"complete"`
}
