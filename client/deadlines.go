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
}
