package main

// Immutable placement input model evaluated by the pure scorer.

import (
	"time"
)

// PlacementInputFile is one resolved input file digest and byte size. Only
// counts and byte sizes are reported; no paths or digest lists leak into
// explain output.
type PlacementInputFile struct {
	Digest    string `json:"digest,omitempty"`
	SizeBytes int64  `json:"sizeBytes"`
}

// PlacementDurationSample is one recent successful datum duration for the
// pipeline (Host empty) or a specific host.
type PlacementDurationSample struct {
	Host           string    `json:"host,omitempty"`
	DurationMicros int64     `json:"durationMicros"`
	At             time.Time `json:"at"`
}

// PlacementRequest is the job/dispatch request evaluated by the scorer.
type PlacementRequest struct {
	JobID    string `json:"jobId,omitempty"`
	Pipeline string `json:"pipeline,omitempty"`
	// RequiredLabels are hard pipeline-required placement labels.
	RequiredLabels     []string             `json:"requiredLabels,omitempty"`
	GPURequest         int                  `json:"gpuRequest,omitempty"`
	CPURequestMillis   int64                `json:"cpuRequestMillis,omitempty"`
	MemoryRequestBytes int64                `json:"memoryRequestBytes,omitempty"`
	DiskRequestBytes   int64                `json:"diskRequestBytes,omitempty"`
	InputFiles         []PlacementInputFile `json:"inputFiles,omitempty"`
	// SourceReadBytesPerSec is the configured control-plane source read
	// estimate; 0 uses the policy default.
	SourceReadBytesPerSec int64 `json:"sourceReadBytesPerSec,omitempty"`
	// RequiredAffinity terms are hard constraints; SoftAffinity terms only
	// affect the affinity factor score.
	RequiredAffinity []PlacementAffinityTerm `json:"requiredAffinity,omitempty"`
	SoftAffinity     []PlacementAffinityTerm `json:"softAffinity,omitempty"`
	// ReferenceHosts maps a referenced job/group/term target to its current
	// host for colocate/spread terms.
	ReferenceHosts map[string]string         `json:"referenceHosts,omitempty"`
	History        []PlacementDurationSample `json:"history,omitempty"`
	// Per-execution explicit overrides (layer 3 in ADR 0006).
	HostPin         string   `json:"hostPin,omitempty"`
	RequireLabels   []string `json:"requireLabels,omitempty"`
	AvoidHosts      []string `json:"avoidHosts,omitempty"`
	RequireCapacity bool     `json:"requireCapacity,omitempty"`
	// CapacityHistory is the frozen per-host history slice used by the
	// opt-in placement-policy-v2 prediction factor. Never persisted.
	CapacityHistory []PlacementHistorySample `json:"-"`
	// LocalityHints and ObjectStore are deterministic locality/cost inputs
	// for placement-policy-v3. Never persisted; digests in ObjectStore
	// CoveredDigests are consumed internally and never copied to explain.
	LocalityHints []PlacementLocalityHint   `json:"-"`
	ObjectStore   *PlacementObjectStoreHint `json:"-"`
}

// PlacementHost is the immutable per-host decision snapshot. It is a pure
// data input so tests and explain can evaluate without wall-clock or map
// order nondeterminism.
type PlacementHost struct {
	Name                string
	Labels              []string
	Seen                time.Time
	Gpus                []GpuInfo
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
