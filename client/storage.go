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
	ReclaimableKnown   bool                     `json:"reclaimableKnown"`
	ReclaimableBytes   int64                    `json:"reclaimableBytes"`
	ReclaimableObjects int                      `json:"reclaimableObjects"`
	Capacity           StorageCapacity          `json:"capacity"`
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
