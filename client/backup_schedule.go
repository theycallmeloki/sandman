package client

// Scheduled backup contract: configuration, durable run state, verification
// results, retained local artifacts, and failure alerting. The wire types are
// shared by GET/PUT /api/v1/backup/schedule, GET
// /api/v1/backup/schedule/status, POST /api/v1/backup/schedule/run, and the
// `sandman backup-schedule` CLI verbs.

// BackupScheduleSchemaVersion is the schema version of schedule status and
// run-result documents.
const BackupScheduleSchemaVersion = 1

// BackupScheduleConfig is the durable schedule configuration. Interval and
// RetentionAge are Go duration strings; validation rejects non-positive
// values, retention counts outside 1..1000, negative/oversized byte caps, and
// unknown fields.
type BackupScheduleConfig struct {
	Enabled        bool   `json:"enabled"`
	Interval       string `json:"interval"`
	RetentionCount int    `json:"retentionCount"`
	RetentionAge   string `json:"retentionAge"`
	MaxTotalBytes  int64  `json:"maxTotalBytes"`
	Verify         bool   `json:"verify"`
}

// BackupScheduleRun describes one completed run attempt. Artifact holds only
// the archive basename; host-private paths never appear in schedule status.
type BackupScheduleRun struct {
	StartedAt     string `json:"startedAt"`
	FinishedAt    string `json:"finishedAt"`
	Trigger       string `json:"trigger"`                // scheduled | manual
	Status        string `json:"status"`                 // success | failed
	Verification  string `json:"verification,omitempty"` // passed | failed | disabled | not_run
	Artifact      string `json:"artifact,omitempty"`
	ArtifactBytes int64  `json:"artifactBytes,omitempty"`
	Pruned        int    `json:"pruned,omitempty"`
	DurationMS    int64  `json:"durationMs"`
	FailureCode   string `json:"failureCode,omitempty"`
	Error         string `json:"error,omitempty"`
}

// BackupScheduleArtifact describes one retained scheduled archive.
type BackupScheduleArtifact struct {
	Name       string `json:"name"`
	Bytes      int64  `json:"bytes"`
	ModifiedAt string `json:"modifiedAt"`
}

// BackupScheduleAlert is the schedule's failure alert state, using the same
// code/status/severity/owner/runbook vocabulary as health alerts.
type BackupScheduleAlert struct {
	Code     string `json:"code"`
	Title    string `json:"title"`
	Status   string `json:"status"`   // healthy | warning | critical | unknown
	Severity string `json:"severity"` // info | warning | critical
	Reason   string `json:"reason"`
	Owner    string `json:"owner"`
	Runbook  string `json:"runbook"`
}

// BackupScheduleStatus is the complete schedule view returned by GET
// /api/v1/backup/schedule, GET /api/v1/backup/schedule/status, and
// PUT /api/v1/backup/schedule.
type BackupScheduleStatus struct {
	SchemaVersion       int                      `json:"schemaVersion"`
	GeneratedAt         string                   `json:"generatedAt"`
	Config              BackupScheduleConfig     `json:"config"`
	Running             bool                     `json:"running"`
	NextRunAt           string                   `json:"nextRunAt,omitempty"`
	LastRunAt           string                   `json:"lastRunAt,omitempty"`
	LastRunTrigger      string                   `json:"lastRunTrigger,omitempty"`
	LastRunStatus       string                   `json:"lastRunStatus,omitempty"`
	LastSuccessAt       string                   `json:"lastSuccessAt,omitempty"`
	LastFailureAt       string                   `json:"lastFailureAt,omitempty"`
	LastFailureCode     string                   `json:"lastFailureCode,omitempty"`
	LastFailureReason   string                   `json:"lastFailureReason,omitempty"`
	LastVerification    string                   `json:"lastVerification,omitempty"`
	LastArtifact        string                   `json:"lastArtifact,omitempty"`
	LastArtifactBytes   int64                    `json:"lastArtifactBytes,omitempty"`
	LastDurationMs      int64                    `json:"lastDurationMs,omitempty"`
	LastPruned          int                      `json:"lastPruned,omitempty"`
	ConsecutiveFailures int                      `json:"consecutiveFailures"`
	Runs                []BackupScheduleRun      `json:"runs"`
	Artifacts           []BackupScheduleArtifact `json:"artifacts"`
	Alert               BackupScheduleAlert      `json:"alert"`
}

// BackupScheduleRunResult is returned by POST /api/v1/backup/schedule/run.
// Execution failures are reported in Status/FailureCode/Error with HTTP 200;
// only a concurrent-run rejection (409) or request/daemon failure returns an
// HTTP error.
type BackupScheduleRunResult struct {
	SchemaVersion       int    `json:"schemaVersion"`
	StartedAt           string `json:"startedAt"`
	FinishedAt          string `json:"finishedAt"`
	Trigger             string `json:"trigger"`
	Status              string `json:"status"`
	Verification        string `json:"verification,omitempty"`
	Artifact            string `json:"artifact,omitempty"`
	ArtifactBytes       int64  `json:"artifactBytes,omitempty"`
	Pruned              int    `json:"pruned,omitempty"`
	DurationMS          int64  `json:"durationMs"`
	FailureCode         string `json:"failureCode,omitempty"`
	Error               string `json:"error,omitempty"`
	ConsecutiveFailures int    `json:"consecutiveFailures"`
	NextRunAt           string `json:"nextRunAt,omitempty"`
}

// BackupScheduleStatus fetches the configured schedule, durable run state,
// retained artifacts, and current failure alert.
func (c *Client) BackupScheduleStatus() (BackupScheduleStatus, error) {
	var out BackupScheduleStatus
	err := c.do("GET", "/api/v1/backup/schedule/status", nil, &out)
	return out, err
}

// SetBackupSchedule replaces the schedule configuration after server-side
// validation and returns the updated schedule status.
func (c *Client) SetBackupSchedule(cfg BackupScheduleConfig) (BackupScheduleStatus, error) {
	var out BackupScheduleStatus
	err := c.do("PUT", "/api/v1/backup/schedule", cfg, &out)
	return out, err
}

// RunBackupSchedule triggers one backup run immediately and waits for its
// result. A concurrent run is rejected with a 409 *Error.
func (c *Client) RunBackupSchedule() (BackupScheduleRunResult, error) {
	var out BackupScheduleRunResult
	err := c.do("POST", "/api/v1/backup/schedule/run", nil, &out)
	return out, err
}
