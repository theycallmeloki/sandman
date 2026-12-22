package client

// Storage accounting and retention planning types shared by the API, CLI,
// and tests. All sizes are bytes; counts are object/file/record counts.

type StorageRepositories struct {
	Repos             int   `json:"repos"`
	LogicalBytes      int64 `json:"logicalBytes"`
	UniqueBlobBytes   int64 `json:"uniqueBlobBytes"`
	DedupSavingsBytes int64 `json:"dedupSavingsBytes"`
	Blobs             int   `json:"blobs"`
}

type StoragePendingDeliveries struct {
	Count int   `json:"count"`
	Bytes int64 `json:"bytes"`
}

type StorageCapacity struct {
	Known            bool    `json:"known"`
	TotalBytes       int64   `json:"totalBytes"`
	FreeBytes        int64   `json:"freeBytes"`
	UsedPercent      float64 `json:"usedPercent"`
	InodesKnown      bool    `json:"inodesKnown"`
	TotalInodes      int64   `json:"totalInodes"`
	FreeInodes       int64   `json:"freeInodes"`
	UsedInodePercent float64 `json:"usedInodePercent"`
}

type StorageReport struct {
	GeneratedAt        string                   `json:"generatedAt"`
	Repositories       StorageRepositories      `json:"repositories"`
	JobScratchBytes    int64                    `json:"jobScratchBytes"`
	LogsBytes          int64                    `json:"logsBytes"`
	MetadataBytes      int64                    `json:"metadataBytes"`
	PendingDeliveries  StoragePendingDeliveries `json:"pendingDeliveries"`
	Dispositions       StorageDispositionRoot   `json:"dispositions"`
	ReclaimableKnown   bool                     `json:"reclaimableKnown"`
	ReclaimableBytes   int64                    `json:"reclaimableBytes"`
	ReclaimableObjects int                      `json:"reclaimableObjects"`
	Capacity           StorageCapacity          `json:"capacity"`
	Attribution        StorageAttribution       `json:"attribution"`
}

// StorageDispositionRoot reports the durable producer-disposition root's
// aggregate footprint. Root is the registered state-relative root name; no
// file paths or contents are exposed.
type StorageDispositionRoot struct {
	Root    string `json:"root"`
	Commits int    `json:"commits"`
	Records int    `json:"records"`
	Bytes   int64  `json:"bytes"`
}

type RetentionPolicies struct {
	JobScratch         string `json:"jobScratch"`
	JobViews           string `json:"jobViews"`
	Logs               string `json:"logs"`
	TerminalDeliveries string `json:"terminalDeliveries"`
}

type RetentionCategory struct {
	Name        string `json:"name"`
	Retained    int    `json:"retained"`
	Remove      int    `json:"remove"`
	Protected   int    `json:"protected,omitempty"`
	RemoveBytes int64  `json:"removeBytes"`
	Detail      string `json:"detail,omitempty"`
}

type RetentionPlan struct {
	GeneratedAt       string              `json:"generatedAt"`
	Policies          RetentionPolicies   `json:"policies"`
	Categories        []RetentionCategory `json:"categories"`
	TotalRemove       int                 `json:"totalRemove"`
	TotalRemoveBytes  int64               `json:"totalRemoveBytes"`
	ActiveJobs        int                 `json:"activeJobs"`
	PendingDeliveries int                 `json:"pendingDeliveries"`
	Notes             []string            `json:"notes,omitempty"`
}

type RetentionApplyResult struct {
	Applied         bool                `json:"applied"`
	Categories      []RetentionCategory `json:"categories"`
	TotalRemoved    int                 `json:"totalRemoved"`
	ReclaimedBytes  int64               `json:"reclaimedBytes"`
	Skipped         []string            `json:"skipped,omitempty"`
	Errors          []string            `json:"errors,omitempty"`
	PlanGeneratedAt string              `json:"planGeneratedAt,omitempty"`
}

func (c *Client) Storage() (StorageReport, error) {
	var out StorageReport
	err := c.do("GET", "/api/v1/storage", nil, &out)
	return out, err
}

func (c *Client) RetentionPlan() (RetentionPlan, error) {
	var out RetentionPlan
	err := c.do("GET", "/api/v1/retention/plan", nil, &out)
	return out, err
}

func (c *Client) ApplyRetention(confirm bool) (RetentionApplyResult, error) {
	var out RetentionApplyResult
	err := c.do("POST", "/api/v1/retention/apply", map[string]any{"confirm": confirm}, &out)
	return out, err
}

// StorageAttribution breaks storage bytes down by repository and by pipeline.
// Each breakdown is additive: entries plus unattributed reconcile exactly to
// the corresponding StorageReport totals. Blob bytes are assigned to one
// deterministic owner (the lexicographically first referencing repository or
// pipeline); unreferenced blobs land in unattributed. DedupSavingsBytes are
// signed contributions to the report's deduplication savings: unreferenced
// object bytes can make the unattributed contribution negative.
type StorageAttributionTotals struct {
	Commits              int   `json:"commits"`
	LogicalBytes         int64 `json:"logicalBytes"`
	UniqueBlobBytes      int64 `json:"uniqueBlobBytes"`
	DedupSavingsBytes    int64 `json:"dedupSavingsBytes"`
	Blobs                int   `json:"blobs"`
	MetadataBytes        int64 `json:"metadataBytes"`
	JobScratchBytes      int64 `json:"jobScratchBytes"`
	LogsBytes            int64 `json:"logsBytes"`
	PendingDeliveries    int   `json:"pendingDeliveries"`
	PendingDeliveryBytes int64 `json:"pendingDeliveryBytes"`
}

type StorageAttributionEntry struct {
	Name                 string   `json:"name"`
	Pipeline             string   `json:"pipeline,omitempty"`
	Repositories         []string `json:"repositories,omitempty"`
	Commits              int      `json:"commits"`
	LogicalBytes         int64    `json:"logicalBytes"`
	UniqueBlobBytes      int64    `json:"uniqueBlobBytes"`
	DedupSavingsBytes    int64    `json:"dedupSavingsBytes"`
	Blobs                int      `json:"blobs"`
	MetadataBytes        int64    `json:"metadataBytes"`
	JobScratchBytes      int64    `json:"jobScratchBytes"`
	LogsBytes            int64    `json:"logsBytes"`
	PendingDeliveries    int      `json:"pendingDeliveries"`
	PendingDeliveryBytes int64    `json:"pendingDeliveryBytes"`
}

type StorageAttributionBreakdown struct {
	Entries      []StorageAttributionEntry `json:"entries"`
	Unattributed StorageAttributionTotals  `json:"unattributed"`
	Totals       StorageAttributionTotals  `json:"totals"`
}

type StorageAttribution struct {
	ByRepository StorageAttributionBreakdown `json:"byRepository"`
	ByPipeline   StorageAttributionBreakdown `json:"byPipeline"`
}

// GCPlan is the read-only reclaim plan produced by sandman gc --dry-run.
// Nothing is deleted when a plan is generated. Candidates are sorted
// deterministically; reasons are stable machine strings.
type GCBlobCandidate struct {
	SHA    string `json:"sha"`
	Bytes  int64  `json:"bytes"`
	Reason string `json:"reason"`
}

type GCScratchCandidate struct {
	JobID    string `json:"jobId"`
	Pipeline string `json:"pipeline,omitempty"`
	Category string `json:"category"`
	Bytes    int64  `json:"bytes"`
	Reason   string `json:"reason"`
}

// GCReachSource summarizes one reachability root set. ProtectedObjects and
// ProtectedBytes count distinct present object-store files reachable from
// that source; a blob reachable from several sources is counted by each.
type GCReachSource struct {
	Roots            int   `json:"roots"`
	ProtectedObjects int   `json:"protectedObjects"`
	ProtectedBytes   int64 `json:"protectedBytes"`
}

type GCReachability struct {
	BranchHeads        GCReachSource `json:"branchHeads"`
	OpenCommits        GCReachSource `json:"openCommits"`
	RecoveryJournals   GCReachSource `json:"recoveryJournals"`
	PendingDeliveries  GCReachSource `json:"pendingDeliveries"`
	CommitRecords      GCReachSource `json:"commitRecords"`
	Tags               GCReachSource `json:"tags"`
	JobEvidence        GCReachSource `json:"jobEvidence"`
	ReplicationRecords GCReachSource `json:"replicationRecords"`
	// ProducerDispositions counts durable disposition records and the present
	// output/input commit blobs they protect.
	ProducerDispositions GCReachSource `json:"producerDispositions"`
}

type GCPlan struct {
	GeneratedAt             string               `json:"generatedAt"`
	DryRun                  bool                 `json:"dryRun"`
	ReclaimableKnown        bool                 `json:"reclaimableKnown"`
	EstimatedReclaimBytes   int64                `json:"estimatedReclaimBytes"`
	EstimatedReclaimObjects int                  `json:"estimatedReclaimObjects"`
	EstimatedBlobBytes      int64                `json:"estimatedBlobBytes"`
	EstimatedBlobObjects    int                  `json:"estimatedBlobObjects"`
	EstimatedScratchBytes   int64                `json:"estimatedScratchBytes"`
	EstimatedScratchObjects int                  `json:"estimatedScratchObjects"`
	BlobCandidates          []GCBlobCandidate    `json:"blobCandidates"`
	ScratchCandidates       []GCScratchCandidate `json:"scratchCandidates"`
	Reachability            GCReachability       `json:"reachability"`
	ActiveJobs              int                  `json:"activeJobs"`
	// Managed commit lifecycle diagnostics. These records are protected by
	// commit-record reachability and are never candidates for deletion.
	ManagedCommits     int      `json:"managedCommits,omitempty"`
	OpenManagedCommits int      `json:"openManagedCommits,omitempty"`
	AbandonedCommits   int      `json:"abandonedCommits,omitempty"`
	RetainedCommits    int      `json:"retainedCommits,omitempty"`
	DiscardedCommits   int      `json:"discardedCommits,omitempty"`
	Notes              []string `json:"notes,omitempty"`
}

func (c *Client) GCPlan() (GCPlan, error) {
	var out GCPlan
	err := c.do("GET", "/api/v1/gc/plan", nil, &out)
	return out, err
}
