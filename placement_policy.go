package main

// Versioned placement policy constants, builders, and normalization.
//
// Policy versions and weights are a compatibility contract: v1 weights total
// 1000 and v2 splits load into current load 200 plus predicted headroom 50.
// v3 keeps the v1 weight table and adds locality/cost inputs. Changing any
// value requires a new policy version.

import (
	"time"

	"sandman/client"
)

const (
	PlacementPolicyVersionV1 = "placement-policy-v1"
	PlacementPolicyVersionV2 = "placement-policy-v2"
	PlacementPolicyVersionV3 = "placement-policy-v3"
	PlacementSchemaVersionV1 = 1
)

const (
	placementWeightLoad       = 250
	placementWeightLoadV2     = 200
	placementWeightPrediction = 50
	placementWeightCache      = 250
	placementWeightTransfer   = 150
	placementWeightQueue      = 150
	placementWeightHistory    = 100
	placementWeightHealth     = 50
	placementWeightAffinity   = 50
)

const (
	placementDefaultForecastWindow   = time.Hour
	placementDefaultForecastHorizon  = time.Hour
	placementDefaultForecastMin      = 3
	placementDefaultForecastInterval = time.Minute
)

const (
	placementDefaultDatumDurationMicros = int64(60 * time.Second / time.Microsecond)
	placementDefaultLinkRateBytes       = int64(100 << 20) // 100 MiB/s
	placementDefaultSourceReadBytes     = int64(100 << 20) // 100 MiB/s
	placementDefaultHeartbeatTTL        = 30 * time.Second
	placementDefaultMetricsTTL          = 60 * time.Second
	placementHistoryWindow              = 30 * 24 * time.Hour
	placementHistoryMaxSamples          = 50
	placementHistoryMinSamples          = 3
)

const (
	placementDecidedByOverride     = "explicit_host_override"
	placementDecidedByScore        = "score"
	placementDecidedByCache        = "tie_break_cache"
	placementDecidedByTransfer     = "tie_break_transfer_time"
	placementDecidedByLoad         = "tie_break_load"
	placementDecidedByQueue        = "tie_break_queue_delay"
	placementDecidedByHistory      = "tie_break_history_duration"
	placementDecidedByHealth       = "tie_break_health"
	placementDecidedByAffinity     = "tie_break_affinity"
	placementDecidedByFreeGPUs     = "tie_break_free_gpus"
	placementDecidedByPrediction   = "tie_break_predicted_headroom"
	placementDecidedByLocality     = "tie_break_locality"
	placementDecidedByHostName     = "tie_break_host_name"
	placementDecidedByUnplaceable  = "unplaceable"
	placementDecidedByLocalDefault = "local_default"
)

// Placement decision wire types are owned by the client package so the
// persisted job snapshot and the explain API decode the same struct.
type PlacementWeights = client.PlacementWeights
type PlacementAffinityTerm = client.PlacementAffinityTerm
type PlacementLoadDimension = client.PlacementLoadDimension
type PlacementLoadFactor = client.PlacementLoadFactor
type PlacementCacheFactor = client.PlacementCacheFactor
type PlacementTransferFactor = client.PlacementTransferFactor
type PlacementTransferPath = client.PlacementTransferPath
type PlacementLocalityInputs = client.PlacementLocalityInputs
type PlacementLocalityPlan = client.PlacementLocalityPlan
type PlacementQueueFactor = client.PlacementQueueFactor
type PlacementHistoryFactor = client.PlacementHistoryFactor
type PlacementHealthFactor = client.PlacementHealthFactor
type PlacementAffinityTermResult = client.PlacementAffinityTermResult
type PlacementAffinityFactor = client.PlacementAffinityFactor
type PlacementFactors = client.PlacementFactors
type PlacementConstraintResult = client.PlacementConstraintResult
type PlacementFreshness = client.PlacementFreshness
type PlacementCandidate = client.PlacementCandidate
type PlacementRejectedCandidate = client.PlacementRejectedCandidate
type PlacementOverride = client.PlacementOverride
type PlacementConstraints = client.PlacementConstraints
type PlacementTieBreakValues = client.PlacementTieBreakValues
type PlacementTieBreak = client.PlacementTieBreak
type PlacementDecision = client.PlacementDecision

// PlacementPolicy fixes every weight, threshold, and fallback used by the
// scorer. Changing any value requires a new policy version.
type PlacementPolicy struct {
	Version                      string
	Weights                      PlacementWeights
	HeartbeatTTL                 time.Duration
	MetricsTTL                   time.Duration
	CacheTTL                     time.Duration
	DefaultDatumDurationMicros   int64
	DefaultLinkBytesPerSec       int64
	DefaultSourceReadBytesPerSec int64
	HistoryWindow                time.Duration
	HistoryMaxSamples            int
	HistoryMinSamples            int
	// Predictive placement (placement-policy-v2) inputs. v1/v3 ignore them.
	PredictionMode         string
	ForecastWindow         time.Duration
	ForecastHorizon        time.Duration
	ForecastMinSamples     int
	ForecastSampleInterval time.Duration
	// Locality-aware scheduling and modeled transfer cost inputs
	// (placement-policy-v3). Disabled by default; v1/v2 ignore them.
	LocalityEnabled       bool
	LocalityMode          string
	LocalityPreferredZone string
	LocalityHostZones     map[string]string
}

// PlacementPolicyForTTL builds placement-policy-v1 with freshness windows
// derived from the host registry TTL (2x TTL for metrics/cache, 60s default).
func PlacementPolicyForTTL(heartbeatTTL time.Duration) PlacementPolicy {
	metricsTTL := 2 * heartbeatTTL
	if heartbeatTTL <= 0 || metricsTTL <= 0 {
		metricsTTL = placementDefaultMetricsTTL
	}
	return PlacementPolicy{
		Version: PlacementPolicyVersionV1,
		Weights: PlacementWeights{
			Load: placementWeightLoad, Cache: placementWeightCache,
			Transfer: placementWeightTransfer, Queue: placementWeightQueue,
			History: placementWeightHistory, Health: placementWeightHealth,
			Affinity: placementWeightAffinity,
		},
		HeartbeatTTL:                 heartbeatTTL,
		MetricsTTL:                   metricsTTL,
		CacheTTL:                     metricsTTL,
		DefaultDatumDurationMicros:   placementDefaultDatumDurationMicros,
		DefaultLinkBytesPerSec:       placementDefaultLinkRateBytes,
		DefaultSourceReadBytesPerSec: placementDefaultSourceReadBytes,
		HistoryWindow:                placementHistoryWindow,
		HistoryMaxSamples:            placementHistoryMaxSamples,
		HistoryMinSamples:            placementHistoryMinSamples,
		PredictionMode:               client.CapacityPredictionAdvisory,
		ForecastWindow:               placementDefaultForecastWindow,
		ForecastHorizon:              placementDefaultForecastHorizon,
		ForecastMinSamples:           placementDefaultForecastMin,
		ForecastSampleInterval:       placementDefaultForecastInterval,
	}
}

// PlacementHistorySample is one frozen per-host capacity history observation
// passed to the pure placement evaluator. Hosts are matched by name; no
// addresses, paths, or digests are included.
type PlacementHistorySample struct {
	At    time.Time
	Hosts []PlacementHostSample
}

type PlacementHostSample struct {
	Name          string
	CPUKnown      bool
	CPURatioBP    int
	MemoryKnown   bool
	MemoryRatioBP int
	DiskKnown     bool
	DiskRatioBP   int
	GPUKnown      bool
	GPURatioBP    int
	SlotsKnown    bool
	SlotsRatioBP  int
}

// PlacementPolicyForCapacity builds the placement policy selected by the
// capacity config. With v1 (or empty config) it returns the unchanged
// placement-policy-v1 policy.
func PlacementPolicyForCapacity(heartbeatTTL time.Duration, cfg client.CapacityConfig) PlacementPolicy {
	p := PlacementPolicyForTTL(heartbeatTTL)
	switch cfg.Scheduling.PolicyVersion {
	case client.CapacitySchedulingV2:
		p.Version = PlacementPolicyVersionV2
		p.Weights = PlacementWeights{
			Load: placementWeightLoadV2, Cache: placementWeightCache,
			Transfer: placementWeightTransfer, Queue: placementWeightQueue,
			History: placementWeightHistory, Health: placementWeightHealth,
			Affinity: placementWeightAffinity, PredictedHeadroom: placementWeightPrediction,
		}
		p.PredictionMode = cfg.Scheduling.PredictionMode
		if p.PredictionMode == "" {
			p.PredictionMode = client.CapacityPredictionAdvisory
		}
	case client.CapacitySchedulingV3:
		p.Version = PlacementPolicyVersionV3
		p.PredictionMode = client.CapacityPredictionAdvisory
		if loc := cfg.Scheduling.Locality; loc != nil && loc.Enabled {
			p.LocalityEnabled = true
			p.LocalityMode = loc.Mode
			if p.LocalityMode == "" {
				p.LocalityMode = client.CapacityLocalityAdvisory
			}
			p.LocalityPreferredZone = loc.PreferredZone
			if len(loc.HostZones) > 0 {
				p.LocalityHostZones = make(map[string]string, len(loc.HostZones))
				for k, v := range loc.HostZones {
					p.LocalityHostZones[k] = v
				}
			}
		}
	default:
		p.Version = PlacementPolicyVersionV1
		p.PredictionMode = client.CapacityPredictionAdvisory
	}
	if d, err := time.ParseDuration(cfg.Forecast.Window); err == nil && d > 0 {
		p.ForecastWindow = d
	}
	if d, err := time.ParseDuration(cfg.Forecast.Horizon); err == nil && d > 0 {
		p.ForecastHorizon = d
	}
	if cfg.Forecast.MinSamples > 0 {
		p.ForecastMinSamples = cfg.Forecast.MinSamples
	}
	if d, err := time.ParseDuration(cfg.History.SampleInterval); err == nil && d > 0 {
		p.ForecastSampleInterval = d
	}
	return p
}

func placementPolicyNormalize(p PlacementPolicy) PlacementPolicy {
	defaults := PlacementPolicyForTTL(placementDefaultHeartbeatTTL)
	if p.Version == "" {
		p.Version = defaults.Version
		if p.HeartbeatTTL == 0 {
			p.HeartbeatTTL = defaults.HeartbeatTTL
		}
	}
	if p.Weights.Load+p.Weights.Cache+p.Weights.Transfer+p.Weights.Queue+p.Weights.History+p.Weights.Health+p.Weights.Affinity+p.Weights.PredictedHeadroom == 0 {
		if p.Version == PlacementPolicyVersionV2 {
			p.Weights = PlacementWeights{
				Load: placementWeightLoadV2, Cache: placementWeightCache,
				Transfer: placementWeightTransfer, Queue: placementWeightQueue,
				History: placementWeightHistory, Health: placementWeightHealth,
				Affinity: placementWeightAffinity, PredictedHeadroom: placementWeightPrediction,
			}
		} else {
			p.Weights = defaults.Weights
		}
	}
	if p.PredictionMode == "" {
		p.PredictionMode = client.CapacityPredictionAdvisory
	}
	if p.LocalityEnabled && p.LocalityMode == "" {
		p.LocalityMode = client.CapacityLocalityAdvisory
	}
	if p.LocalityHostZones != nil {
		cp := make(map[string]string, len(p.LocalityHostZones))
		for k, v := range p.LocalityHostZones {
			cp[k] = v
		}
		p.LocalityHostZones = cp
	}
	if p.ForecastWindow <= 0 {
		p.ForecastWindow = defaults.ForecastWindow
	}
	if p.ForecastHorizon <= 0 {
		p.ForecastHorizon = defaults.ForecastHorizon
	}
	if p.ForecastMinSamples <= 0 {
		p.ForecastMinSamples = defaults.ForecastMinSamples
	}
	if p.ForecastSampleInterval <= 0 {
		p.ForecastSampleInterval = defaults.ForecastSampleInterval
	}
	if p.MetricsTTL <= 0 {
		p.MetricsTTL = defaults.MetricsTTL
	}
	if p.CacheTTL <= 0 {
		p.CacheTTL = defaults.CacheTTL
	}
	if p.DefaultDatumDurationMicros <= 0 {
		p.DefaultDatumDurationMicros = defaults.DefaultDatumDurationMicros
	}
	if p.DefaultLinkBytesPerSec <= 0 {
		p.DefaultLinkBytesPerSec = defaults.DefaultLinkBytesPerSec
	}
	if p.DefaultSourceReadBytesPerSec <= 0 {
		p.DefaultSourceReadBytesPerSec = defaults.DefaultSourceReadBytesPerSec
	}
	if p.HistoryWindow <= 0 {
		p.HistoryWindow = defaults.HistoryWindow
	}
	if p.HistoryMaxSamples <= 0 {
		p.HistoryMaxSamples = defaults.HistoryMaxSamples
	}
	if p.HistoryMinSamples <= 0 {
		p.HistoryMinSamples = defaults.HistoryMinSamples
	}
	return p
}
