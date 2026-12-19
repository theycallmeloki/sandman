package client

// JobTimeoutSchemaVersion is the schema version of structured job deadline
// evidence persisted on expired job records and reproducibility manifests.
const JobTimeoutSchemaVersion = 1

// JobTimeout records a configured whole-job execution deadline and its
// expiration. When ExpiredAt is non-empty the job's deterministic terminal
// state is killed with Reason carrying the deadline error; DeadlineAt is the
// coordinator's absolute deadline and Configured preserves the pipeline's
// duration string.
type JobTimeout struct {
	SchemaVersion int    `json:"schemaVersion"`
	Configured    string `json:"configured"`
	DeadlineAt    string `json:"deadlineAt,omitempty"`
	ExpiredAt     string `json:"expiredAt,omitempty"`
	Reason        string `json:"reason,omitempty"`
	CancelledBy   string `json:"cancelledBy,omitempty"` // coordinator | worker
	// Phase names the phase deadline that expired (queue, placement,
	// preparation, evaluation, publication). Empty for whole-job deadlines.
	Phase string `json:"phase,omitempty"`
}

// JobPhases reports elapsed durations for each orchestration phase of a job.
// Durations are measured from durable timestamps and are therefore stable
// across read-only job/explain reads. Phases not reached are zero.
type JobPhases struct {
	WaitingSeconds     float64 `json:"waitingSeconds"`
	PlacementSeconds   float64 `json:"placementSeconds,omitempty"`
	PreparationSeconds float64 `json:"preparationSeconds,omitempty"`
	EvaluationSeconds  float64 `json:"evaluationSeconds,omitempty"`
	PublicationSeconds float64 `json:"publicationSeconds,omitempty"`
	TotalSeconds       float64 `json:"totalSeconds,omitempty"`
	TimedOutPhase      string  `json:"timedOutPhase,omitempty"`
}
