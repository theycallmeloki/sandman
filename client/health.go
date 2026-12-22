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

// Alert status values. Unknown is distinct from healthy: an indicator that
// could not be observed never reads as clear.
const (
	AlertStatusHealthy  = "healthy"
	AlertStatusWarning  = "warning"
	AlertStatusCritical = "critical"
	AlertStatusUnknown  = "unknown"
)

// Alert severity values (what the current alert condition asks of an owner).
const (
	AlertSeverityInfo     = "info"
	AlertSeverityWarning  = "warning"
	AlertSeverityCritical = "critical"
)

// HealthIssue is one actionable condition discovered while building a
// health report. Codes are stable identifiers for automation.
type HealthIssue struct {
	Severity string `json:"severity"` // warning | critical
	Code     string `json:"code"`
	Message  string `json:"message"`
}

// HealthAlert is one named operational alert with its current state and
// the action metadata an operator or automation needs: severity, reason,
// owning team/role, and the runbook section that maps it to a procedure.
// Reason strings contain counts, names, and timestamps only — never secret
// material or host-private paths.
type HealthAlert struct {
	Code     string `json:"code"`
	Title    string `json:"title"`
	Status   string `json:"status"`   // healthy | warning | critical | unknown
	Severity string `json:"severity"` // info | warning | critical
	Reason   string `json:"reason"`
	Owner    string `json:"owner"`
	Runbook  string `json:"runbook"`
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
	// QualityFailed counts pipelines whose latest live quality-gate outcome
	// was a failure (failed or quarantine_failed, or unavailable evidence);
	// Quarantined counts pipelines whose latest outcome was quarantined.
	// QualityFailing names the quality-failed pipelines (sorted).
	QualityFailed  int      `json:"qualityFailed"`
	Quarantined    int      `json:"quarantined"`
	QualityFailing []string `json:"qualityFailing"`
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
// is false when capacity could not be read; InodesKnown is false when the
// filesystem exposes no inode accounting or cannot be read. Unknown is not
// zero for either dimension.
type StorageHealth struct {
	Known            bool    `json:"known"`
	TotalBytes       int64   `json:"totalBytes"`
	FreeBytes        int64   `json:"freeBytes"`
	UsedPercent      float64 `json:"usedPercent"`
	InodesKnown      bool    `json:"inodesKnown"`
	TotalInodes      int64   `json:"totalInodes"`
	FreeInodes       int64   `json:"freeInodes"`
	UsedInodePercent float64 `json:"usedInodePercent"`
}

// QueueHealth reports the live job queue. Queued jobs exist only in the
// daemon's active registry, so this indicator is derived from that bounded
// in-memory set rather than a scan of historical job records. Known is
// false when the queue could not be observed.
type QueueHealth struct {
	Known            bool   `json:"known"`
	Queued           int    `json:"queued"`
	OldestAgeSeconds *int64 `json:"oldestAgeSeconds"`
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
	// Managed commit lifecycle diagnostics are non-destructive counts of
	// job-managed output commits. Abandoned/retained/discarded records remain
	// readable evidence and are never deleted by these diagnostics.
	ManagedCommits     int `json:"managedCommits,omitempty"`
	OpenManagedCommits int `json:"openManagedCommits,omitempty"`
	AbandonedCommits   int `json:"abandonedCommits,omitempty"`
	RetainedCommits    int `json:"retainedCommits,omitempty"`
	DiscardedCommits   int `json:"discardedCommits,omitempty"`

	UnavailableWorkers             int     `json:"unavailableWorkers"`
	DrainedHosts                   int     `json:"drainedHosts,omitempty"`
	FailedMetadataWrites           int     `json:"failedMetadataWrites"`
	LastMetadataWriteFailureAt     *string `json:"lastMetadataWriteFailureAt"`
	LastSuccessfulBackup           *string `json:"lastSuccessfulBackup"`
	LastSuccessfulBackupAgeSeconds *int64  `json:"lastSuccessfulBackupAgeSeconds"`

	ReclaimableStorage           ReclaimableStorage `json:"reclaimableStorage"`
	Storage                      StorageHealth      `json:"storage"`
	DiskPressureState            string             `json:"diskPressureState,omitempty"`
	AdmissionsPaused             bool               `json:"admissionsPaused,omitempty"`
	Queue                        QueueHealth        `json:"queue"`
	QuotaEnabled                 bool               `json:"quotaEnabled"`
	QuotaActiveJobs              int                `json:"quotaActiveJobs"`
	QuotaWaitingJobs             int                `json:"quotaWaitingJobs"`
	NotificationsEnabled         bool               `json:"notificationsEnabled"`
	NotificationPending          int                `json:"notificationPending"`
	NotificationDelivered        int                `json:"notificationDelivered"`
	NotificationDead             int                `json:"notificationDead"`
	BackupScheduleEnabled        bool               `json:"backupScheduleEnabled"`
	BackupScheduleFailures       int                `json:"backupScheduleFailures"`
	BackupScheduleArtifacts      int                `json:"backupScheduleArtifacts"`
	ShutdownState                string             `json:"shutdownState,omitempty"`
	CapacityHistoryEnabled       bool               `json:"capacityHistoryEnabled,omitempty"`
	CapacityHistoryStatus        string             `json:"capacityHistoryStatus,omitempty"`
	CapacityHistoryLastSampleAt  *string            `json:"capacityHistoryLastSampleAt,omitempty"`
	CapacityHistoryAgeSeconds    *int64             `json:"capacityHistoryAgeSeconds,omitempty"`
	CapacityHistorySamplesTotal  int64              `json:"capacityHistorySamplesTotal,omitempty"`
	CapacityHistoryDroppedTotal  int64              `json:"capacityHistoryDroppedTotal,omitempty"`
	CapacityHistoryTruncated     bool               `json:"capacityHistoryTruncated,omitempty"`
	CapacityHistoryLastErrorCode string             `json:"capacityHistoryLastErrorCode,omitempty"`
	// ProducerDispositions reports bounded, redacted durable
	// producer-disposition coverage for managed output revisions. Manual
	// revisions are counted separately and never reported as violations.
	ProducerDispositions ProducerDispositionDiagnostics `json:"producerDispositions"`
	Alerts               []HealthAlert                  `json:"alerts"`
	Issues               []HealthIssue                  `json:"issues"`
}

// Health fetches the control plane's operational health snapshot.
func (c *Client) Health() (HealthReport, error) {
	var out HealthReport
	err := c.do("GET", "/api/v1/health", nil, &out)
	return out, err
}
