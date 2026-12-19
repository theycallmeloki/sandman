package client

// CapacitySchemaVersion is the schema version of the deterministic
// capacity-planning report returned by GET /api/v1/capacity and
// `sandman capacity report --json`.
const CapacitySchemaVersion = 1

// CapacityReport is built deterministically from a point-in-time snapshot;
// missing observations are listed explicitly in Missing rather than
// reported as healthy zeros. Trends require historical samples and are
// explicitly marked unknown when none are available.
type CapacityReport struct {
	SchemaVersion int                `json:"schemaVersion"`
	GeneratedAt   string             `json:"generatedAt"`
	Status        string             `json:"status"` // ok | warning | critical | unknown
	Usage         CapacityUsage      `json:"usage"`
	Queue         CapacityQueue      `json:"queue"`
	Disk          CapacityDisk       `json:"disk"`
	Cache         CapacityCache      `json:"cache"`
	GPU           CapacityGPU        `json:"gpu"`
	Workers       CapacityWorkers    `json:"workers"`
	Quota         CapacityQuota      `json:"quota"`
	Forecasts     []CapacityForecast `json:"forecasts"`
	Warnings      []string           `json:"warnings"`
	Missing       []string           `json:"missing"`
}

type CapacityUsage struct {
	ActiveJobs int                   `json:"activeJobs"`
	Fleet      QuotaUsage            `json:"fleet"`
	Projects   map[string]QuotaUsage `json:"projects,omitempty"`
	Pipelines  map[string]QuotaUsage `json:"pipelines,omitempty"`
}

type CapacityQueue struct {
	Known             bool           `json:"known"`
	Queued            int            `json:"queued"`
	Running           int            `json:"running"`
	OldestAgeSeconds  *int64         `json:"oldestAgeSeconds"`
	BacklogByPipeline map[string]int `json:"backlogByPipeline,omitempty"`
}

type CapacityDisk struct {
	Known             bool    `json:"known"`
	TotalBytes        int64   `json:"totalBytes,omitempty"`
	FreeBytes         int64   `json:"freeBytes,omitempty"`
	UsedPercent       float64 `json:"usedPercent,omitempty"`
	InodesKnown       bool    `json:"inodesKnown,omitempty"`
	UsedInodePercent  float64 `json:"usedInodePercent,omitempty"`
	ReclaimableKnown  bool    `json:"reclaimableKnown"`
	ReclaimableBytes  int64   `json:"reclaimableBytes,omitempty"`
	DiskPressureState string  `json:"diskPressureState,omitempty"`
	AdmissionsPaused  bool    `json:"admissionsPaused,omitempty"`
	WarningPercent    float64 `json:"warningPercent,omitempty"`
	CriticalPercent   float64 `json:"criticalPercent,omitempty"`
	ResumePercent     float64 `json:"resumePercent,omitempty"`
}

type CapacityCache struct {
	Known          bool   `json:"known"`
	WorkersEnabled int    `json:"workersEnabled"`
	Digests        int    `json:"digests"`
	Hits           uint64 `json:"hits"`
	Misses         uint64 `json:"misses"`
	BytesSaved     uint64 `json:"bytesSaved"`
}

type CapacityGPU struct {
	Known bool `json:"known"`
	Total int  `json:"total"`
	Busy  int  `json:"busy"`
	Free  int  `json:"free"`
}

type CapacityWorkers struct {
	Known       bool `json:"known"`
	Registered  int  `json:"registered"`
	Live        int  `json:"live"`
	Unavailable int  `json:"unavailable"`
	Drained     int  `json:"drained"`
	ActiveJobs  int  `json:"activeJobs"`
	MaxInFlight int  `json:"maxInFlight,omitempty"`
}

type CapacityQuota struct {
	Enabled          bool                   `json:"enabled"`
	DefaultAdmission string                 `json:"defaultAdmission,omitempty"`
	FleetLimits      QuotaLimits            `json:"fleetLimits"`
	ProjectLimits    map[string]QuotaLimits `json:"projectLimits,omitempty"`
	PipelineLimits   map[string]QuotaLimits `json:"pipelineLimits,omitempty"`
	OverrideCount    int                    `json:"overrideCount,omitempty"`
}

type CapacityForecast struct {
	Resource  string  `json:"resource"`
	Metric    string  `json:"metric"`
	Current   float64 `json:"current"`
	Threshold float64 `json:"threshold"`
	Unit      string  `json:"unit,omitempty"`
	Status    string  `json:"status"`  // ok | warning | critical | unknown
	Horizon   string  `json:"horizon"` // snapshot | unknown
	Trend     string  `json:"trend"`   // explicit unknown when no history
	Reason    string  `json:"reason"`
}

// Capacity fetches the deterministic capacity-planning report.
func (c *Client) Capacity() (CapacityReport, error) {
	var out CapacityReport
	err := c.do("GET", "/api/v1/capacity", nil, &out)
	return out, err
}
