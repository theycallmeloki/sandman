package client

import (
	"net/url"
)

// CapacitySchemaVersion is the schema version of the deterministic
// capacity-planning report returned by GET /api/v1/capacity and
// `sandman capacity report --json`.
const CapacitySchemaVersion = 1

// Capacity config/history wire schema versions and policy identities.
const (
	CapacityConfigSchemaVersion  = 1
	CapacityHistorySchemaVersion = 1
	CapacityForecastPolicyV1     = "capacity-forecast-v1"
	CapacitySchedulingV1         = "placement-policy-v1"
	CapacitySchedulingV2         = "placement-policy-v2"
	CapacitySchedulingV3         = "placement-policy-v3"
	CapacityPredictionAdvisory   = "advisory"
	CapacityPredictionStrict     = "strict"
	CapacityLocalityAdvisory     = "advisory"
	CapacityLocalityStrict       = "strict"
	CapacityMeasurementMeasured  = "measured"
	CapacityEstimateEstimated    = "estimated"
)

// CapacityConfig is the strict schema-version-1 capacity history,
// forecast, and placement-scheduling configuration.
type CapacityConfig struct {
	SchemaVersion int                      `json:"schemaVersion"`
	History       CapacityHistoryConfig    `json:"history"`
	Forecast      CapacityForecastConfig   `json:"forecast"`
	Scheduling    CapacitySchedulingConfig `json:"scheduling"`
}

type CapacityHistoryConfig struct {
	Enabled        bool   `json:"enabled"`
	SampleInterval string `json:"sampleInterval"`
	MaxAge         string `json:"maxAge"`
	MaxBytes       int64  `json:"maxBytes"`
	SegmentBytes   int64  `json:"segmentBytes"`
	MaxScopes      int    `json:"maxScopes"`
	MaxHosts       int    `json:"maxHosts"`
}

type CapacityForecastConfig struct {
	Window     string `json:"window"`
	Horizon    string `json:"horizon"`
	MinSamples int    `json:"minSamples"`
}

type CapacitySchedulingConfig struct {
	PolicyVersion  string                  `json:"policyVersion"`
	PredictionMode string                  `json:"predictionMode"`
	Locality       *CapacityLocalityConfig `json:"locality,omitempty"`
}

// CapacityLocalityConfig is the opt-in placement-policy-v3 locality-aware
// scheduling and transfer cost model configuration. It is nil/disabled by
// default, preserving placement-policy-v1 and placement-policy-v2 behavior.
// HostZones and PreferredZone are explicit operator locality hints bounded to
// 256 host→zone entries; no new worker protocol or state root is required.
type CapacityLocalityConfig struct {
	Enabled       bool              `json:"enabled"`
	Mode          string            `json:"mode,omitempty"`
	PreferredZone string            `json:"preferredZone,omitempty"`
	HostZones     map[string]string `json:"hostZones,omitempty"`
}

// CapacityReport is built deterministically from a point-in-time snapshot;
// missing observations are listed explicitly in Missing rather than
// reported as healthy zeros. Trends require historical samples and are
// explicitly marked unknown when none are available. History, forecast
// projections, and diagnosis are additive schemaVersion-1 fields.
type CapacityReport struct {
	SchemaVersion         int                   `json:"schemaVersion"`
	GeneratedAt           string                `json:"generatedAt"`
	Status                string                `json:"status"` // ok | warning | critical | unknown
	ForecastPolicyVersion string                `json:"forecastPolicyVersion,omitempty"`
	ProjectedStatus       string                `json:"projectedStatus,omitempty"`
	Usage                 CapacityUsage         `json:"usage"`
	Queue                 CapacityQueue         `json:"queue"`
	Disk                  CapacityDisk          `json:"disk"`
	Cache                 CapacityCache         `json:"cache"`
	GPU                   CapacityGPU           `json:"gpu"`
	Workers               CapacityWorkers       `json:"workers"`
	Quota                 CapacityQuota         `json:"quota"`
	Forecasts             []CapacityForecast    `json:"forecasts"`
	Warnings              []string              `json:"warnings"`
	Missing               []string              `json:"missing"`
	History               CapacityHistoryStatus `json:"history"`
	Diagnosis             CapacityDiagnosis     `json:"diagnosis"`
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
	Enabled           bool                   `json:"enabled"`
	DefaultAdmission  string                 `json:"defaultAdmission,omitempty"`
	FleetLimits       QuotaLimits            `json:"fleetLimits"`
	ProjectLimits     map[string]QuotaLimits `json:"projectLimits,omitempty"`
	PipelineLimits    map[string]QuotaLimits `json:"pipelineLimits,omitempty"`
	WorkspaceLimits   map[string]QuotaLimits `json:"workspaceLimits,omitempty"`
	EnvironmentLimits map[string]QuotaLimits `json:"environmentLimits,omitempty"`
	OverrideCount     int                    `json:"overrideCount,omitempty"`
}

type CapacityForecast struct {
	Resource        string                      `json:"resource"`
	Metric          string                      `json:"metric"`
	Current         float64                     `json:"current"`
	Threshold       float64                     `json:"threshold"`
	Unit            string                      `json:"unit,omitempty"`
	Status          string                      `json:"status"` // ok | warning | critical | unknown
	ProjectedStatus string                      `json:"projectedStatus,omitempty"`
	Horizon         string                      `json:"horizon"` // snapshot | unknown | duration
	Trend           string                      `json:"trend"`   // explicit unknown when no history
	Reason          string                      `json:"reason"`
	CurrentSource   string                      `json:"currentSource,omitempty"` // measured | unknown
	Projection      *CapacityForecastProjection `json:"projection,omitempty"`
}

// CapacityForecastProjection is the deterministic bounded linear trend
// projection over measured history samples. Estimate is explicitly
// "estimated" when a projection was computed and "unknown" otherwise.
type CapacityForecastProjection struct {
	PolicyVersion            string   `json:"policyVersion"`
	Status                   string   `json:"status"` // ok | warning | critical | unknown
	Reason                   string   `json:"reason,omitempty"`
	Estimate                 string   `json:"estimate"` // estimated | unknown
	Source                   string   `json:"source,omitempty"`
	SamplesUsed              int      `json:"samplesUsed"`
	SamplesMeasured          int      `json:"samplesMeasured,omitempty"`
	WindowSeconds            int64    `json:"windowSeconds"`
	HorizonSeconds           int64    `json:"horizonSeconds"`
	FirstSampleAt            string   `json:"firstSampleAt,omitempty"`
	LastSampleAt             string   `json:"lastSampleAt,omitempty"`
	SlopePerUnitSeconds      float64  `json:"slopePerUnitSeconds"`
	SlopeExact               string   `json:"slopeExact,omitempty"`
	Direction                string   `json:"direction,omitempty"` // rising | falling | flat
	ProjectedValue           *float64 `json:"projectedValue,omitempty"`
	EtaSeconds               *int64   `json:"etaSeconds,omitempty"`
	ThresholdCrossing        bool     `json:"thresholdCrossing"`
	LimitChangedDuringWindow bool     `json:"limitChangedDuringWindow,omitempty"`
	Limitations              []string `json:"limitations,omitempty"`
}

// CapacityHistoryStatus summarizes the frozen history slice used by a
// capacity report.
type CapacityHistoryStatus struct {
	SchemaVersion        int      `json:"schemaVersion"`
	Configured           bool     `json:"configured"`
	Enabled              bool     `json:"enabled"`
	Status               string   `json:"status"` // disabled | unknown | stale | insufficient | gaps | known
	Known                bool     `json:"known"`
	Samples              int      `json:"samples"`
	TotalSamples         int      `json:"totalSamples"`
	Window               string   `json:"window,omitempty"`
	WindowSeconds        int64    `json:"windowSeconds"`
	SampleInterval       string   `json:"sampleInterval,omitempty"`
	LastSampleAt         string   `json:"lastSampleAt,omitempty"`
	LastSampleAgeSeconds *int64   `json:"lastSampleAgeSeconds,omitempty"`
	Gaps                 int      `json:"gaps"`
	Truncated            bool     `json:"truncated"`
	Missing              []string `json:"missing"`
	RetentionWarning     string   `json:"retentionWarning,omitempty"`
}

// CapacitySample is one bounded history observation. All numeric
// observations were measured from authoritative daemon state at CollectedAt;
// the top-level measurement label makes that provenance explicit.
type CapacitySample struct {
	SchemaVersion int                        `json:"schemaVersion"`
	CollectedAt   string                     `json:"collectedAt"`
	Trigger       string                     `json:"trigger"` // scheduled | manual
	Measurement   string                     `json:"measurement"`
	Missing       []string                   `json:"missing"`
	Truncated     bool                       `json:"truncated"`
	Storage       CapacitySampleStorage      `json:"storage"`
	Queue         CapacitySampleQueue        `json:"queue"`
	GPU           CapacitySampleGPU          `json:"gpu"`
	Workers       CapacitySampleWorkers      `json:"workers"`
	DiskPressure  CapacitySampleDiskPressure `json:"diskPressure"`
	Quota         CapacitySampleQuota        `json:"quota"`
	Hosts         []CapacitySampleHost       `json:"hosts"`
	Scopes        []CapacitySampleScope      `json:"scopes"`
}

type CapacitySampleStorage struct {
	Known                       bool  `json:"known"`
	UsedPercentBasisPoints      int64 `json:"usedPercentBasisPoints"`
	TotalBytes                  int64 `json:"totalBytes,omitempty"`
	FreeBytes                   int64 `json:"freeBytes,omitempty"`
	InodesKnown                 bool  `json:"inodesKnown"`
	UsedInodePercentBasisPoints int64 `json:"usedInodePercentBasisPoints"`
	ReclaimableKnown            bool  `json:"reclaimableKnown"`
	ReclaimableBytes            int64 `json:"reclaimableBytes,omitempty"`
}

type CapacitySampleQueue struct {
	Known            bool  `json:"known"`
	Queued           int   `json:"queued"`
	Running          int   `json:"running"`
	OldestAgeKnown   bool  `json:"oldestAgeKnown"`
	OldestAgeSeconds int64 `json:"oldestAgeSeconds"`
}

type CapacitySampleGPU struct {
	Known                bool  `json:"known"`
	Total                int   `json:"total"`
	Busy                 int   `json:"busy"`
	BusyRatioBasisPoints int64 `json:"busyRatioBasisPoints"`
}

type CapacitySampleWorkers struct {
	Known       bool `json:"known"`
	Registered  int  `json:"registered"`
	Live        int  `json:"live"`
	Unavailable int  `json:"unavailable"`
	Drained     int  `json:"drained"`
	ActiveJobs  int  `json:"activeJobs"`
	MaxInFlight int  `json:"maxInFlight,omitempty"`
}

type CapacitySampleDiskPressure struct {
	Enabled          bool   `json:"enabled"`
	State            string `json:"state"`
	AdmissionsPaused bool   `json:"admissionsPaused"`
}

type CapacitySampleQuota struct {
	Enabled          bool       `json:"enabled"`
	DefaultAdmission string     `json:"defaultAdmission,omitempty"`
	FleetUsage       QuotaUsage `json:"fleetUsage"`
}

type CapacitySampleHost struct {
	Name                string `json:"name"`
	Live                bool   `json:"live"`
	Drained             bool   `json:"drained"`
	Disabled            bool   `json:"disabled,omitempty"`
	Health              string `json:"health,omitempty"`
	CPUCapacityMillis   int64  `json:"cpuCapacityMillis,omitempty"`
	MemoryCapacityBytes int64  `json:"memoryCapacityBytes,omitempty"`
	DiskCapacityBytes   int64  `json:"diskCapacityBytes,omitempty"`
	MaxInFlight         int    `json:"maxInFlight,omitempty"`
	Gpus                int    `json:"gpus,omitempty"`
	GpuBusy             int    `json:"gpuBusy,omitempty"`
	InFlight            int    `json:"inFlight,omitempty"`
	ReservedCPUMillis   int64  `json:"reservedCpuMillis,omitempty"`
	ReservedMemoryBytes int64  `json:"reservedMemoryBytes,omitempty"`
	ReservedDiskBytes   int64  `json:"reservedDiskBytes,omitempty"`
}

type CapacitySampleScope struct {
	Scope  string      `json:"scope"`
	Name   string      `json:"name,omitempty"`
	Limits QuotaLimits `json:"limits"`
	Usage  QuotaUsage  `json:"usage"`
}

type CapacityHistoryGap struct {
	After      string  `json:"after"`
	Before     string  `json:"before"`
	GapSeconds float64 `json:"gapSeconds"`
}

type CapacityHistoryResponse struct {
	SchemaVersion  int                  `json:"schemaVersion"`
	GeneratedAt    string               `json:"generatedAt"`
	Since          string               `json:"since,omitempty"`
	Until          string               `json:"until,omitempty"`
	Scope          string               `json:"scope,omitempty"`
	Limit          int                  `json:"limit"`
	SampleInterval string               `json:"sampleInterval,omitempty"`
	Points         []CapacitySample     `json:"points"`
	Missing        []string             `json:"missing"`
	Gaps           []CapacityHistoryGap `json:"gaps"`
	Truncated      bool                 `json:"truncated"`
}

type CapacityHistoryQuery struct {
	Since string
	Until string
	Scope string
	Limit int
}

type CapacitySampleResult struct {
	SchemaVersion int      `json:"schemaVersion"`
	CollectedAt   string   `json:"collectedAt"`
	Trigger       string   `json:"trigger"`
	Measurement   string   `json:"measurement"`
	SizeBytes     int64    `json:"sizeBytes"`
	Segment       int64    `json:"segment"`
	Missing       []string `json:"missing"`
	Truncated     bool     `json:"truncated"`
}

// CapacityDiagnosis is a bounded deterministic explanation of observed
// current capacity pressure and waiting evidence.
type CapacityDiagnosis struct {
	SchemaVersion int                        `json:"schemaVersion"`
	GeneratedAt   string                     `json:"generatedAt"`
	Status        string                     `json:"status"` // ok | warning | critical | unknown
	Findings      []CapacityDiagnosisFinding `json:"findings"`
	Missing       []string                   `json:"missing"`
	Truncated     bool                       `json:"truncated"`
}

type CapacityDiagnosisFinding struct {
	Code            string         `json:"code"`
	Severity        string         `json:"severity"` // info | warning | critical | unknown
	Scope           string         `json:"scope"`
	Evidence        map[string]any `json:"evidence,omitempty"`
	Missing         []string       `json:"missing,omitempty"`
	Since           string         `json:"since,omitempty"`
	AgeSeconds      *int64         `json:"ageSeconds,omitempty"`
	AffectedCount   int            `json:"affectedCount,omitempty"`
	AffectedNames   []string       `json:"affectedNames,omitempty"`
	NamesTruncated  bool           `json:"namesTruncated,omitempty"`
	AdvisoryActions []string       `json:"advisoryActions,omitempty"`
	Source          string         `json:"source"` // measured
}

// Capacity fetches the deterministic capacity-planning report.
func (c *Client) Capacity() (CapacityReport, error) {
	var out CapacityReport
	err := c.do("GET", "/api/v1/capacity", nil, &out)
	return out, err
}

// CapacityConfig fetches the current capacity config (with defaults).
func (c *Client) CapacityConfig() (CapacityConfig, error) {
	var out CapacityConfig
	err := c.do("GET", "/api/v1/capacity/config", nil, &out)
	return out, err
}

// SetCapacityConfig replaces the full capacity config after server
// validation and returns the saved config.
func (c *Client) SetCapacityConfig(cfg CapacityConfig) (CapacityConfig, error) {
	var out CapacityConfig
	err := c.do("PUT", "/api/v1/capacity/config", cfg, &out)
	return out, err
}

// CapacityHistory fetches bounded ascending capacity history points.
func (c *Client) CapacityHistory(q CapacityHistoryQuery) (CapacityHistoryResponse, error) {
	v := url.Values{}
	if q.Since != "" {
		v.Set("since", q.Since)
	}
	if q.Until != "" {
		v.Set("until", q.Until)
	}
	if q.Scope != "" {
		v.Set("scope", q.Scope)
	}
	if q.Limit > 0 {
		v.Set("limit", itoa(q.Limit))
	}
	p := "/api/v1/capacity/history"
	if enc := v.Encode(); enc != "" {
		p += "?" + enc
	}
	var out CapacityHistoryResponse
	err := c.do("GET", p, nil, &out)
	return out, err
}

// CapacitySample captures one manual capacity history sample when history
// collection is enabled.
func (c *Client) CapacitySample() (CapacitySampleResult, error) {
	var out CapacitySampleResult
	err := c.do("POST", "/api/v1/capacity/history/sample", nil, &out)
	return out, err
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}
