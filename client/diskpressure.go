package client

// Disk-pressure contract: configurable used-percent/free-byte thresholds
// with hysteresis, admission pause at critical pressure, safe
// retention/GC reclaim at warning/critical pressure, health/status details,
// and manual reclaim. Shared by GET/PUT /api/v1/disk-pressure,
// GET /api/v1/disk-pressure/status, POST /api/v1/disk-pressure/reclaim, and
// the `sandman disk-pressure` CLI verbs.
const DiskPressureSchemaVersion = 1

// Disk-pressure states.
const (
	DiskPressureStateNormal   = "normal"
	DiskPressureStateWarning  = "warning"
	DiskPressureStateCritical = "critical"
	DiskPressureStateUnknown  = "unknown"
)

// DiskPressureConfig configures disk-pressure detection. Percent thresholds
// are used-percent of the state filesystem; ResumePercent implements
// hysteresis (pressure clears only after usage falls below ResumePercent).
// MinFreeBytes (if > 0) triggers critical pressure when free bytes are at
// or below it. ReclaimMode is "auto" (default; safe retention/GC apply at
// warning/critical throttled by ReclaimInterval) or "none".
type DiskPressureConfig struct {
	SchemaVersion   int     `json:"schemaVersion"`
	Enabled         bool    `json:"enabled"`
	WarningPercent  float64 `json:"warningPercent,omitempty"`
	CriticalPercent float64 `json:"criticalPercent,omitempty"`
	ResumePercent   float64 `json:"resumePercent,omitempty"`
	MinFreeBytes    int64   `json:"minFreeBytes,omitempty"`
	ReclaimMode     string  `json:"reclaimMode,omitempty"`
	ReclaimInterval string  `json:"reclaimInterval,omitempty"`
}

// DiskPressureReclaim records one safe reclaim attempt/result.
type DiskPressureReclaim struct {
	At             string   `json:"at"`
	Trigger        string   `json:"trigger"` // warning | critical | manual
	StateBefore    string   `json:"stateBefore"`
	Applied        bool     `json:"applied"`
	TotalRemoved   int      `json:"totalRemoved"`
	ReclaimedBytes int64    `json:"reclaimedBytes"`
	Errors         []string `json:"errors,omitempty"`
	Skipped        []string `json:"skipped,omitempty"`
	Error          string   `json:"error,omitempty"`
}

// DiskPressureAlert is the status/health-facing alert state.
type DiskPressureAlert struct {
	Code     string `json:"code"`
	Title    string `json:"title"`
	Status   string `json:"status"` // healthy | warning | critical | unknown
	Severity string `json:"severity"`
	Reason   string `json:"reason"`
	Owner    string `json:"owner"`
	Runbook  string `json:"runbook"`
}

// DiskPressureStatus is the complete disk-pressure view.
type DiskPressureStatus struct {
	SchemaVersion    int                  `json:"schemaVersion"`
	GeneratedAt      string               `json:"generatedAt"`
	Enabled          bool                 `json:"enabled"`
	State            string               `json:"state"`
	PreviousState    string               `json:"previousState,omitempty"`
	PausedAdmissions bool                 `json:"pausedAdmissions"`
	Reason           string               `json:"reason,omitempty"`
	Config           DiskPressureConfig   `json:"config"`
	Storage          StorageHealth        `json:"storage"`
	LastEvaluatedAt  string               `json:"lastEvaluatedAt,omitempty"`
	LastTransitionAt string               `json:"lastTransitionAt,omitempty"`
	LastReclaim      *DiskPressureReclaim `json:"lastReclaim,omitempty"`
	ReclaimCount     int                  `json:"reclaimCount"`
	ReclaimFailures  int                  `json:"reclaimFailures"`
	Alerts           []DiskPressureAlert  `json:"alerts"`
}

// DiskPressureDecision is persisted on a job record when admission was
// paused by disk pressure.
type DiskPressureDecision struct {
	SchemaVersion int     `json:"schemaVersion"`
	Paused        bool    `json:"paused"`
	State         string  `json:"state"`
	Reason        string  `json:"reason,omitempty"`
	UsedPercent   float64 `json:"usedPercent"`
	FreeBytes     int64   `json:"freeBytes"`
	ResumePercent float64 `json:"resumePercent,omitempty"`
}

// DiskPressureStatus fetches current disk-pressure state/status.
func (c *Client) DiskPressureStatus() (DiskPressureStatus, error) {
	var out DiskPressureStatus
	err := c.do("GET", "/api/v1/disk-pressure/status", nil, &out)
	return out, err
}

// DiskPressureConfig fetches the disk-pressure config/status.
func (c *Client) DiskPressureConfig() (DiskPressureStatus, error) {
	var out DiskPressureStatus
	err := c.do("GET", "/api/v1/disk-pressure", nil, &out)
	return out, err
}

// SetDiskPressureConfig validates and saves the config, returning status.
func (c *Client) SetDiskPressureConfig(cfg DiskPressureConfig) (DiskPressureStatus, error) {
	var out DiskPressureStatus
	err := c.do("PUT", "/api/v1/disk-pressure", cfg, &out)
	return out, err
}

// ReclaimDiskPressure triggers a safe manual reclaim and returns status.
func (c *Client) ReclaimDiskPressure() (DiskPressureStatus, error) {
	var out DiskPressureStatus
	err := c.do("POST", "/api/v1/disk-pressure/reclaim", nil, &out)
	return out, err
}
