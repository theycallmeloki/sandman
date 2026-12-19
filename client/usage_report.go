package client

import (
	"fmt"
	"net/url"
	"strings"
	"time"
)

// UsageReportSchemaVersion is the schema version for the deterministic
// usage report returned by GET /api/v1/usage and `sandman usage --json`.
const UsageReportSchemaVersion = 1

// UsageQuery selects the filters for a usage report. Since accepts either
// an RFC3339 timestamp or a Go duration (relative to the server's current
// time); Pipeline matches an exact pipeline name. Empty values mean no
// filter.
type UsageQuery struct {
	Since    string
	Pipeline string
}

// UsageReportFilters echoes the applied filters and the resolved window
// start. SinceKind is "none", "duration", or "timestamp".
type UsageReportFilters struct {
	Since          string `json:"since"`
	SinceKind      string `json:"sinceKind"`
	EffectiveSince string `json:"effectiveSince"`
	Pipeline       string `json:"pipeline"`
}

// UsageReportLabels carries the provenance labels for usage numbers.
//
//   - CPU: "measured" or "unknown" (per job); aggregate rows may also use
//     "mixed" when some usage jobs lack measured CPU time.
//   - GPU: "allocated_wall" (allocated GPU wall-seconds derived from the
//     persisted request and measured execution window, not kernel
//     utilization), "not_requested", or "unknown".
//   - Energy: "unknown" — energy is not measured or estimated here.
//   - Rate: "configured" or "unconfigured" — no rates or costs are
//     invented.
type UsageReportLabels struct {
	CPU    string `json:"cpu"`
	GPU    string `json:"gpu"`
	Energy string `json:"energy"`
	Rate   string `json:"rate"`
}

// UsageReportTotals aggregates persisted job usage over the matched jobs
// that carry a usage document. Missing-usage jobs are counted explicitly
// outside these totals and are never treated as zero measured usage.
type UsageReportTotals struct {
	UsageJobs                      int     `json:"usageJobs"`
	MeasuredJobs                   int     `json:"measuredJobs"`
	ExecutionSeconds               float64 `json:"executionSeconds"`
	WallSeconds                    float64 `json:"wallSeconds"`
	ProcessSeconds                 float64 `json:"processSeconds"`
	CPUSeconds                     float64 `json:"cpuSeconds"`
	CPUKnownJobs                   int     `json:"cpuKnownJobs"`
	CPUUnknownJobs                 int     `json:"cpuUnknownJobs"`
	GPUSeconds                     float64 `json:"gpuSeconds"`
	GPUAllocatedJobs               int     `json:"gpuAllocatedJobs"`
	GPURequestPerDatumMax          int     `json:"gpuRequestPerDatumMax"`
	GPUDevicesMax                  int     `json:"gpuDevicesMax"`
	FailedExecutionOverheadSeconds float64 `json:"failedExecutionOverheadSeconds"`
	InputTransferredBytes          int64   `json:"inputTransferredBytes"`
	CacheAvoidedTransferBytes      int64   `json:"cacheAvoidedTransferBytes"`
	IncrementalStorageBytes        int64   `json:"incrementalStorageBytes"`
	RateConfiguredJobs             int     `json:"rateConfiguredJobs"`
}

// UsageReportJob is one terminal job row. Usage is null and UsageKnown is
// false for legacy job records without a durable usage document; the
// MissingReason code explains the gap instead of reporting measured zeros.
type UsageReportJob struct {
	ID               string            `json:"id"`
	Pipeline         string            `json:"pipeline"`
	State            string            `json:"state"`
	Started          string            `json:"started"`
	ExecutionStarted string            `json:"executionStarted"`
	Finished         string            `json:"finished"`
	Version          int               `json:"version"`
	Historical       bool              `json:"historical"`
	Manual           bool              `json:"manual"`
	UsageKnown       bool              `json:"usageKnown"`
	MissingReason    string            `json:"missingReason"`
	Labels           UsageReportLabels `json:"labels"`
	Usage            *JobUsage         `json:"usage"`
}

// UsageReportMissing records one explicit usage gap.
type UsageReportMissing struct {
	JobID      string `json:"jobId"`
	Pipeline   string `json:"pipeline"`
	State      string `json:"state"`
	Historical bool   `json:"historical"`
	Reason     string `json:"reason"`
}

// UsageReportPipeline is one per-pipeline row. JobsCount and Totals cover
// all terminal jobs matching the report filters (including historical
// executions, which are marked per job and counted in HistoricalJobs).
// LiveUsage is the separately persisted cumulative attribution of live
// pipeline jobs only, read without mutation.
type UsageReportPipeline struct {
	Pipeline         string            `json:"pipeline"`
	JobsCount        int               `json:"jobsCount"`
	UsageJobs        int               `json:"usageJobs"`
	MissingUsageJobs int               `json:"missingUsageJobs"`
	LiveJobs         int               `json:"liveJobs"`
	HistoricalJobs   int               `json:"historicalJobs"`
	Labels           UsageReportLabels `json:"labels"`
	Totals           UsageReportTotals `json:"totals"`
	LiveUsage        *PipelineUsage    `json:"liveUsage"`
}

// UsageReport is the schema-versioned deterministic usage report. Arrays
// are always present (never JSON null). JobsCount and MissingUsageCount
// are exact matches; Jobs and MissingUsage rows are bounded and Truncated
// is set when rows were omitted. Totals always cover every matched job.
type UsageReport struct {
	SchemaVersion     int                   `json:"schemaVersion"`
	GeneratedAt       string                `json:"generatedAt"`
	Filters           UsageReportFilters    `json:"filters"`
	JobsCount         int                   `json:"jobsCount"`
	JobsReturned      int                   `json:"jobsReturned"`
	MissingUsageCount int                   `json:"missingUsageCount"`
	MissingUsage      []UsageReportMissing  `json:"missingUsage"`
	Labels            UsageReportLabels     `json:"labels"`
	Totals            UsageReportTotals     `json:"totals"`
	Pipelines         []UsageReportPipeline `json:"pipelines"`
	Jobs              []UsageReportJob      `json:"jobs"`
	Truncated         bool                  `json:"truncated"`
}

// ParseUsageSince resolves a --since filter value. An empty value means no
// window (kind "none"). Otherwise it accepts an RFC3339 timestamp or a
// non-negative Go duration relative to now. Invalid values return a
// descriptive error.
func ParseUsageSince(raw string, now time.Time) (time.Time, string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return time.Time{}, "none", nil
	}
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t.UTC(), "timestamp", nil
	}
	if d, err := time.ParseDuration(s); err == nil {
		if d < 0 {
			return time.Time{}, "", fmt.Errorf("invalid since %q: duration must not be negative", raw)
		}
		return now.UTC().Add(-d), "duration", nil
	}
	return time.Time{}, "", fmt.Errorf("invalid since %q: expected an RFC3339 timestamp or Go duration (for example 24h)", raw)
}

// UsageReport fetches the usage report from GET /api/v1/usage with the
// supplied filters.
func (c *Client) UsageReport(q UsageQuery) (UsageReport, error) {
	v := url.Values{}
	if s := strings.TrimSpace(q.Since); s != "" {
		v.Set("since", s)
	}
	if q.Pipeline != "" {
		v.Set("pipeline", q.Pipeline)
	}
	path := "/api/v1/usage"
	if len(v) > 0 {
		path += "?" + v.Encode()
	}
	var out UsageReport
	err := c.do("GET", path, nil, &out)
	return out, err
}
