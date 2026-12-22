package client

// RecoverySummarySchemaVersion is the only recovery-summary schema version
// defined by the contract. Readers that require version 1 treat any other
// value as unavailable.
const RecoverySummarySchemaVersion = 1

// Recovery failure categories (closed vocabulary).
const (
	RecoveryCategoryDatumFailure     = "datum_failure"
	RecoveryCategoryQualityRejected  = "quality_rejected"
	RecoveryCategoryTimeout          = "timeout"
	RecoveryCategoryCancelled        = "cancelled"
	RecoveryCategoryWorkerLost       = "worker_lost"
	RecoveryCategoryDaemonRestart    = "daemon_restart"
	RecoveryCategoryUpstreamFailure  = "upstream_failure"
	RecoveryCategoryPublication      = "publication"
	RecoveryCategoryInputEnvironment = "input_or_environment"
	RecoveryCategoryInternal         = "internal"
	RecoveryCategoryUnknown          = "unknown"
)

// Recovery category sources.
const (
	RecoveryCategorySourceSettlement = "settlement"
	RecoveryCategorySourceDerived    = "derived"
	RecoveryCategorySourceUnknown    = "unknown"
)

// Recovery output usability states.
const (
	RecoveryOutputComplete  = "complete"
	RecoveryOutputPartial   = "partial"
	RecoveryOutputAbandoned = "abandoned"
	RecoveryOutputNone      = "none"
	RecoveryOutputUnknown   = "unknown"
)

// Recovery promotion statuses.
const (
	RecoveryPromotionAllowed       = "allowed"
	RecoveryPromotionBlocked       = "blocked"
	RecoveryPromotionUnknown       = "unknown"
	RecoveryPromotionNotApplicable = "not_applicable"
)

// Recovery suggested-action kinds.
const (
	RecoveryActionInspectInputs        = "inspect_inputs"
	RecoveryActionInspectLogs          = "inspect_logs"
	RecoveryActionInspectFailedDatums  = "inspect_failed_datums"
	RecoveryActionInspectPartialOutput = "inspect_partial_output"
	RecoveryActionRetryFailed          = "retry_failed"
)

// RecoverySummary is the additive, read-only recovery view for terminal
// failed or killed jobs exposed on job inspection and explain job. It is
// derived from existing durable evidence on each bounded read; it never
// performs actions or replaces the revision assessment and producer
// disposition records.
type RecoverySummary struct {
	SchemaVersion    int               `json:"schemaVersion"`
	JobID            string            `json:"jobId"`
	Pipeline         string            `json:"pipeline"`
	PipelineVersion  int               `json:"pipelineVersion"`
	State            string            `json:"state"`
	Failure          RecoveryFailure   `json:"failure"`
	Counts           RecoveryCounts    `json:"counts"`
	Output           RecoveryOutput    `json:"output"`
	Promotion        RecoveryPromotion `json:"promotion"`
	Preserved        RecoveryPreserved `json:"preserved"`
	SuggestedActions []RecoveryAction  `json:"suggestedActions"`
}

// RecoveryFailure is the closed failure category, durable job reason, and
// category provenance.
type RecoveryFailure struct {
	Category       string `json:"category"`
	Reason         string `json:"reason,omitempty"`
	CategorySource string `json:"categorySource"`
}

// RecoveryCounts is the conserved datum accounting: processed, recovered,
// failed, skipped, and remaining sum to total.
type RecoveryCounts struct {
	Total     int `json:"total"`
	Processed int `json:"processed"`
	Recovered int `json:"recovered"`
	Failed    int `json:"failed"`
	Skipped   int `json:"skipped"`
	Remaining int `json:"remaining"`
}

// RecoveryOutput describes the output revision's usability state plus the
// exact managed-commit lifecycle and publication disposition.
type RecoveryOutput struct {
	State       string `json:"state"`
	Commit      string `json:"commit,omitempty"`
	Branch      string `json:"branch,omitempty"`
	Lifecycle   string `json:"lifecycle,omitempty"`
	Publication string `json:"publication,omitempty"`
	Partial     bool   `json:"partial"`
	Empty       bool   `json:"empty"`
	Reason      string `json:"reason,omitempty"`
}

// RecoveryPromotion is the revision-level, advisory promotion projection
// under the default strict (require) policy.
type RecoveryPromotion struct {
	Status               string            `json:"status"`
	Classification       string            `json:"classification"`
	ProductionEligible   bool              `json:"productionEligible"`
	Policy               string            `json:"policy"`
	DestinationEvaluated bool              `json:"destinationEvaluated"`
	Reasons              []RecoveryReason  `json:"reasons"`
	Warnings             []RecoveryWarning `json:"warnings"`
}

// RecoveryReason is one blocking promotion reason in the existing
// assessment/disposition vocabulary.
type RecoveryReason struct {
	Code     string `json:"code"`
	Blocking bool   `json:"blocking"`
	Message  string `json:"message,omitempty"`
}

// RecoveryWarning is one non-blocking observation.
type RecoveryWarning struct {
	Code    string `json:"code"`
	Message string `json:"message,omitempty"`
}

// RecoveryPreserved reports durable work/evidence that remains inspectable.
type RecoveryPreserved struct {
	DatumResults     bool                `json:"datumResults"`
	SuccessfulDatums int                 `json:"successfulDatums"`
	OutputCommit     string              `json:"outputCommit,omitempty"`
	OutputLifecycle  string              `json:"outputLifecycle,omitempty"`
	Quarantine       *RecoveryQuarantine `json:"quarantine,omitempty"`
	ManifestID       string              `json:"manifestId,omitempty"`
	LogsAvailable    bool                `json:"logsAvailable"`
}

// RecoveryQuarantine is durable quarantine destination/commit evidence.
type RecoveryQuarantine struct {
	Repository string `json:"repository,omitempty"`
	Branch     string `json:"branch,omitempty"`
	PathPrefix string `json:"pathPrefix,omitempty"`
	Commit     string `json:"commit,omitempty"`
	Error      string `json:"error,omitempty"`
}

// RecoveryAction is one advisory, deterministic inspection/recovery hint.
// SafetyNote is an optional bounded fixed caveat (for example, the replay
// preflight conditions that can still refuse a failed-only retry); it is
// never free-form reason text or secret material.
type RecoveryAction struct {
	Kind       string `json:"kind"`
	Label      string `json:"label"`
	Command    string `json:"command"`
	SafetyNote string `json:"safetyNote,omitempty"`
}
