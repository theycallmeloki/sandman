package client

// Operational health: the stable JSON contract shared by
// GET /api/v1/health, `sandman check --json`, `sandman doctor --json`, and
// the read-only dashboard. The daemon computes every indicator from durable
// metadata/counters (never by scanning the job history); a missing or
// unreadable health endpoint is an error, never a fabricated zero report.

// HealthSchemaVersion is the version of the health report JSON contract.
const HealthSchemaVersion = 1

// Health status values, ordered by severity.
const (
	HealthStatusHealthy  = "healthy"
	HealthStatusDegraded = "degraded"
	HealthStatusCritical = "critical"
)

// HealthIssue is one actionable condition discovered while building a
// health report. Codes are stable identifiers for automation.
type HealthIssue struct {
	Severity string `json:"severity"` // warning | critical
	Code     string `json:"code"`
	Message  string `json:"message"`
}

// DaemonHealth identifies the control plane that produced the report.
type DaemonHealth struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

// HostsHealth summarizes the registered execution-host fleet.
type HostsHealth struct {
	Registered  int `json:"registered"`
	Live        int `json:"live"`
	Unavailable int `json:"unavailable"`
	GPUs        int `json:"gpus"`
}

// PipelinesHealth summarizes the durable pipeline records by state.
type PipelinesHealth struct {
	Total   int      `json:"total"`
	Running int      `json:"running"`
	Stopped int      `json:"stopped"`
	Failed  int      `json:"failed"`
	Crashed int      `json:"crashed"`
	Standby int      `json:"standby"`
	Paused  int      `json:"paused"`
	Other   int      `json:"other"`
	Failing []string `json:"failing"`
}

// UndeliveredRevision identifies the oldest pending delivery record.
type UndeliveredRevision struct {
	Kind       string `json:"kind"` // commit | trigger
	Repo       string `json:"repo,omitempty"`
	Branch     string `json:"branch,omitempty"`
	CommitID   string `json:"commitId,omitempty"`
	DeliveryID string `json:"deliveryId,omitempty"`
	CreatedAt  string `json:"createdAt,omitempty"`
	AgeSeconds int64  `json:"ageSeconds"`
}

// OpenCommit identifies the oldest stale open commit.
type OpenCommit struct {
	Repo       string `json:"repo"`
	Branch     string `json:"branch,omitempty"`
	CommitID   string `json:"commitId"`
	CreatedAt  string `json:"createdAt,omitempty"`
	AgeSeconds int64  `json:"ageSeconds"`
}

// ReclaimableStorage is the read-only estimate of blobs the garbage
// collector could reclaim. Known is false when the object store could not
// be inspected: unknown is not zero.
type ReclaimableStorage struct {
	Known   bool  `json:"known"`
	Bytes   int64 `json:"bytes"`
	Objects int   `json:"objects"`
}

// StorageHealth reports filesystem capacity for the state filesystem. Known
// is false when capacity could not be read.
type StorageHealth struct {
	Known       bool    `json:"known"`
	TotalBytes  int64   `json:"totalBytes"`
	FreeBytes   int64   `json:"freeBytes"`
	UsedPercent float64 `json:"usedPercent"`
}

// HealthReport is the complete operational health snapshot.
type HealthReport struct {
	SchemaVersion int             `json:"schemaVersion"`
	GeneratedAt   string          `json:"generatedAt"`
	Status        string          `json:"status"`
	Daemon        DaemonHealth    `json:"daemon"`
	Hosts         HostsHealth     `json:"hosts"`
	Pipelines     PipelinesHealth `json:"pipelines"`

	PendingDeliveries         int                  `json:"pendingDeliveries"`
	PendingCommitDeliveries   int                  `json:"pendingCommitDeliveries"`
	PendingTriggerDeliveries  int                  `json:"pendingTriggerDeliveries"`
	OldestUndeliveredRevision *UndeliveredRevision `json:"oldestUndeliveredRevision"`

	InterruptedTransactions        int      `json:"interruptedTransactions"`
	InterruptedTransactionIDs      []string `json:"interruptedTransactionIds"`
	OldestInterruptedTransactionAt *string  `json:"oldestInterruptedTransactionAt"`

	OrphanedCommits        int         `json:"orphanedCommits"`
	OrphanedCommitReportAt *string     `json:"orphanedCommitReportAt"`
	StaleOpenCommits       int         `json:"staleOpenCommits"`
	OldestOpenCommit       *OpenCommit `json:"oldestOpenCommit"`

	UnavailableWorkers             int     `json:"unavailableWorkers"`
	FailedMetadataWrites           int     `json:"failedMetadataWrites"`
	LastMetadataWriteFailureAt     *string `json:"lastMetadataWriteFailureAt"`
	LastSuccessfulBackup           *string `json:"lastSuccessfulBackup"`
	LastSuccessfulBackupAgeSeconds *int64  `json:"lastSuccessfulBackupAgeSeconds"`

	ReclaimableStorage ReclaimableStorage `json:"reclaimableStorage"`
	Storage            StorageHealth      `json:"storage"`
	Issues             []HealthIssue      `json:"issues"`
}

// Health fetches the control plane's operational health snapshot.
func (c *Client) Health() (HealthReport, error) {
	var out HealthReport
	err := c.do("GET", "/api/v1/health", nil, &out)
	return out, err
}
