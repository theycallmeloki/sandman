package placement

// Immutable placement input model evaluated by the pure scorer.

import (
	"time"

	"sandman/client"
	"sandman/internal/resources"
)

// InputFile is one resolved input file digest and byte size. Only
// counts and byte sizes are reported; no paths or digest lists leak into
// explain output.
type InputFile struct {
	Digest    string `json:"digest,omitempty"`
	SizeBytes int64  `json:"sizeBytes"`
}

// DurationSample is one recent successful datum duration for the
// pipeline (Host empty) or a specific host.
type DurationSample struct {
	Host           string    `json:"host,omitempty"`
	DurationMicros int64     `json:"durationMicros"`
	At             time.Time `json:"at"`
}

// Request is the job/dispatch request evaluated by the scorer.
type Request struct {
	JobID    string `json:"jobId,omitempty"`
	Pipeline string `json:"pipeline,omitempty"`
	// RequiredLabels are hard pipeline-required placement labels.
	RequiredLabels     []string    `json:"requiredLabels,omitempty"`
	GPURequest         int         `json:"gpuRequest,omitempty"`
	CPURequestMillis   int64       `json:"cpuRequestMillis,omitempty"`
	MemoryRequestBytes int64       `json:"memoryRequestBytes,omitempty"`
	DiskRequestBytes   int64       `json:"diskRequestBytes,omitempty"`
	InputFiles         []InputFile `json:"inputFiles,omitempty"`
	// SourceReadBytesPerSec is the configured control-plane source read
	// estimate; 0 uses the policy default.
	SourceReadBytesPerSec int64 `json:"sourceReadBytesPerSec,omitempty"`
	// RequiredAffinity terms are hard constraints; SoftAffinity terms only
	// affect the affinity factor score.
	RequiredAffinity []AffinityTerm `json:"requiredAffinity,omitempty"`
	SoftAffinity     []AffinityTerm `json:"softAffinity,omitempty"`
	// ReferenceHosts maps a referenced job/group/term target to its current
	// host for colocate/spread terms.
	ReferenceHosts map[string]string `json:"referenceHosts,omitempty"`
	History        []DurationSample  `json:"history,omitempty"`
	// Per-execution explicit overrides (layer 3 in ADR 0006).
	HostPin         string   `json:"hostPin,omitempty"`
	RequireLabels   []string `json:"requireLabels,omitempty"`
	AvoidHosts      []string `json:"avoidHosts,omitempty"`
	RequireCapacity bool     `json:"requireCapacity,omitempty"`
	// CapacityHistory is the frozen per-host history slice used by the
	// opt-in placement-policy-v2 prediction factor. Never persisted.
	CapacityHistory []HistorySample `json:"-"`
	// LocalityHints and ObjectStore are deterministic locality/cost inputs
	// for placement-policy-v3. Never persisted; digests in ObjectStore
	// CoveredDigests are consumed internally and never copied to explain.
	LocalityHints []LocalityHint   `json:"-"`
	ObjectStore   *ObjectStoreHint `json:"-"`
}

// Host is the immutable per-host decision snapshot. It is a pure
// data input so tests and explain can evaluate without wall-clock or map
// order nondeterminism.
type Host struct {
	Name                string
	Labels              []string
	Seen                time.Time
	Gpus                []client.GpuInfo
	CacheEnabled        bool
	CacheDigests        []string
	CacheReportedAt     time.Time
	Health              string
	HealthReportedAt    time.Time
	CPUCapacityMillis   int64
	MemoryCapacityBytes int64
	DiskCapacityBytes   int64
	LinkBytesPerSec     int64
	MetricsReportedAt   time.Time
	MaxInFlight         int
	WaitingOnHost       int
	ReservedCPUMillis   int64
	ReservedMemoryBytes int64
	ReservedDiskBytes   int64
	InFlight            int
	Disabled            bool
	Drained             bool
}

type GpuInfo = client.GpuInfo

// PipelineRequest combines pipeline resource requests with the actual GPU
// count needed by this dispatch. Callers may add job-specific overrides.
func PipelineRequest(p client.Pipeline, wantGPU int) Request {
	amounts := resources.Requested(p.Transform)
	req := Request{
		Pipeline: p.Name, GPURequest: max(wantGPU, 0),
		CPURequestMillis:   amounts.CPUMillis,
		MemoryRequestBytes: amounts.MemoryBytes,
		DiskRequestBytes:   amounts.DiskBytes,
	}
	if p.Placement != "" {
		req.RequiredLabels = []string{p.Placement}
	}
	return req
}
