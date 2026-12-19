package client

// UsageSchemaVersion is the schema generation for job/pipeline usage
// attribution documents.
const UsageSchemaVersion = 1

// UsageProvenance records how usage values were obtained. Measured means at
// least one field derives from durable execution/evidence measurements; it
// never implies that unavailable fields (for example container CPU time or
// configured monetary rates) were fabricated.
type UsageProvenance struct {
	Measured bool     `json:"measured"`
	Sources  []string `json:"sources"`
	Notes    []string `json:"notes,omitempty"`
}

// UsageCPU reports CPU-time attribution. Seconds is a measured runner CPU
// time (user+system) when the backend exfiltrated it; nil is explicit
// unknown. ProcessSeconds is the measured sum of datum process wall time.
type UsageCPU struct {
	Seconds        *float64 `json:"seconds"`
	ProcessSeconds float64  `json:"processSeconds"`
	Measured       bool     `json:"measured"`
	Source         string   `json:"source"`
}

// UsageGPU reports GPU attribution as allocated GPU wall-seconds derived
// from the persisted placement GPU request and measured execution wall time.
// It is allocation time, not hardware kernel utilization.
type UsageGPU struct {
	GPURequestPerDatum int     `json:"gpuRequestPerDatum"`
	Devices            int     `json:"devices"`
	Seconds            float64 `json:"seconds"`
	Measured           bool    `json:"measured"`
	Source             string  `json:"source"`
}

// UsageHardware records the execution hardware/placement identity used for
// attribution. Labels are sorted; no addresses or secrets are included.
type UsageHardware struct {
	Worker          string   `json:"worker,omitempty"`
	WorkerKind      string   `json:"workerKind,omitempty"`
	WorkerLabels    []string `json:"workerLabels"`
	Image           string   `json:"image,omitempty"`
	ImageDigest     *string  `json:"imageDigest"`
	PipelineVersion int      `json:"pipelineVersion,omitempty"`
}

// UsageRate is optional monetary rate metadata. It is nil until rates are
// explicitly configured; usage never invents a currency or price.
type UsageRate struct {
	Currency         string  `json:"currency"`
	CPUSecond        float64 `json:"cpuSecond,omitempty"`
	GPUSecond        float64 `json:"gpuSecond,omitempty"`
	StorageByteMonth float64 `json:"storageByteMonth,omitempty"`
	Source           string  `json:"source"`
}

// JobUsage is the durable per-job resource/usage attribution document.
type JobUsage struct {
	SchemaVersion                  int             `json:"schemaVersion"`
	Provenance                     UsageProvenance `json:"provenance"`
	CPU                            UsageCPU        `json:"cpu"`
	GPU                            UsageGPU        `json:"gpu"`
	ExecutionSeconds               float64         `json:"executionSeconds"`
	WallSeconds                    float64         `json:"wallSeconds"`
	ProcessSeconds                 float64         `json:"processSeconds"`
	FailedExecutionOverheadSeconds float64         `json:"failedExecutionOverheadSeconds"`
	InputTransferredBytes          int64           `json:"inputTransferredBytes"`
	CacheAvoidedTransferBytes      int64           `json:"cacheAvoidedTransferBytes"`
	IncrementalStorageBytes        int64           `json:"incrementalStorageBytes"`
	Hardware                       UsageHardware   `json:"hardware"`
	Rate                           *UsageRate      `json:"rate"`
}

// PipelineUsage is the cumulative live-pipeline attribution projected from
// terminal live job usage records (historical executions never mutate live
// pipeline attribution). Counts are totals of completed jobs.
type PipelineUsage struct {
	SchemaVersion                  int       `json:"schemaVersion"`
	Jobs                           int       `json:"jobs"`
	ExecutionSeconds               float64   `json:"executionSeconds"`
	WallSeconds                    float64   `json:"wallSeconds"`
	ProcessSeconds                 float64   `json:"processSeconds"`
	CPUSeconds                     float64   `json:"cpuSeconds"`
	CPUKnownJobs                   int       `json:"cpuKnownJobs"`
	GPURequestPerDatum             int       `json:"gpuRequestPerDatum,omitempty"`
	GPUDevices                     int       `json:"gpuDevices,omitempty"`
	GPUSeconds                     float64   `json:"gpuSeconds"`
	FailedExecutionOverheadSeconds float64   `json:"failedExecutionOverheadSeconds"`
	InputTransferredBytes          int64     `json:"inputTransferredBytes"`
	CacheAvoidedTransferBytes      int64     `json:"cacheAvoidedTransferBytes"`
	IncrementalStorageBytes        int64     `json:"incrementalStorageBytes"`
	LastUsage                      *JobUsage `json:"lastUsage,omitempty"`
}
