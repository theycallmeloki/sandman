package client

import (
	"encoding/json"
	"io"
	"net/http"
	"net/url"
)

// Placement* are the placement-policy-v1 wire models shared by the
// scheduler's persisted job decision and the explain/placement API. The
// daemon aliases these types, so the document explain renders is the same
// struct that was snapshotted at dispatch (never re-scored on read).

// PlacementWeights is the versioned scoring weight table.
type PlacementWeights struct {
	Load              int `json:"load"`
	Cache             int `json:"cache"`
	Transfer          int `json:"transfer"`
	Queue             int `json:"queue"`
	History           int `json:"history"`
	Health            int `json:"health"`
	Affinity          int `json:"affinity"`
	PredictedHeadroom int `json:"predictedHeadroom,omitempty"`
}

// PlacementLoadDimension records one known or unknown utilization ratio.
type PlacementLoadDimension struct {
	Known            bool   `json:"known"`
	Ratio            string `json:"ratio,omitempty"`
	RatioBasisPoints int    `json:"ratioBasisPoints,omitempty"`
	Used             int64  `json:"used,omitempty"`
	Request          int64  `json:"request,omitempty"`
	Capacity         int64  `json:"capacity,omitempty"`
}

type PlacementLoadFactor struct {
	Utilization            string                            `json:"utilization,omitempty"`
	UtilizationBasisPoints int                               `json:"utilizationBasisPoints"`
	Dimensions             map[string]PlacementLoadDimension `json:"dimensions,omitempty"`
	UnknownMetrics         []string                          `json:"unknownMetrics,omitempty"`
	InFlight               int                               `json:"inFlight"`
	MaxInFlight            int                               `json:"maxInFlight,omitempty"`
	MaxDimension           string                            `json:"maxDimension,omitempty"`
	Fallback               bool                              `json:"fallback,omitempty"`
	Points                 int                               `json:"points"`
	Weight                 int                               `json:"weight"`
}

type PlacementCacheFactor struct {
	InputBytes    int64   `json:"inputBytes"`
	CachedBytes   int64   `json:"cachedBytes"`
	CachedPercent float64 `json:"cachedPercent"`
	CacheStatus   string  `json:"cacheStatus"`
	Points        int     `json:"points"`
	Weight        int     `json:"weight"`
}

type PlacementTransferFactor struct {
	UncachedBytes         int64   `json:"uncachedBytes"`
	HostRateBytesPerSec   int64   `json:"hostRateBytesPerSec"`
	SourceRateBytesPerSec int64   `json:"sourceRateBytesPerSec"`
	RateBytesPerSec       int64   `json:"rateBytesPerSec"`
	RateSource            string  `json:"rateSource"`
	HostRateSource        string  `json:"hostRateSource,omitempty"`
	SourceRateSource      string  `json:"sourceRateSource,omitempty"`
	Seconds               float64 `json:"seconds"`
	SecondsExact          string  `json:"secondsExact,omitempty"`
	EstimateSource        string  `json:"estimateSource"`
	Stale                 bool    `json:"stale,omitempty"`
	// Additive placement-policy-v3 modeled transfer cost evidence. When the
	// locality cost model is disabled these fields are omitted.
	Measurement              string  `json:"measurement,omitempty"`
	ModeledTransferBytes     int64   `json:"modeledTransferBytes,omitempty"`
	ModeledControlPlaneBytes int64   `json:"modeledControlPlaneBytes,omitempty"`
	ModeledBytesSaved        int64   `json:"modeledBytesSaved,omitempty"`
	ModeledSeconds           float64 `json:"modeledSeconds,omitempty"`
	ModeledSecondsExact      string  `json:"modeledSecondsExact,omitempty"`
	Points                   int     `json:"points"`
	Weight                   int     `json:"weight"`
}

type PlacementQueueFactor struct {
	InFlight                 int     `json:"inFlight"`
	WaitingOnHost            int     `json:"waitingOnHost"`
	MaxInFlight              int     `json:"maxInFlight,omitempty"`
	ConcurrencyKnown         bool    `json:"concurrencyKnown"`
	PendingAhead             int     `json:"pendingAhead"`
	EstimatedDurationSeconds float64 `json:"estimatedDurationSeconds"`
	DurationSource           string  `json:"durationSource"`
	QueueDelaySeconds        float64 `json:"queueDelaySeconds"`
	QueueDelayMicros         int64   `json:"queueDelayMicros,omitempty"`
	Points                   int     `json:"points"`
	Weight                   int     `json:"weight"`
}

type PlacementHistoryFactor struct {
	Samples       int     `json:"samples"`
	Source        string  `json:"source"`
	MedianSeconds float64 `json:"medianSeconds"`
	MedianMicros  int64   `json:"medianMicros,omitempty"`
	Points        int     `json:"points"`
	Weight        int     `json:"weight"`
}

type PlacementHealthFactor struct {
	State      string   `json:"state"`
	ReportedAt string   `json:"reportedAt,omitempty"`
	AgeSeconds *float64 `json:"ageSeconds,omitempty"`
	Stale      bool     `json:"stale,omitempty"`
	Rank       int      `json:"rank"`
	Points     int      `json:"points"`
	Weight     int      `json:"weight"`
}

type PlacementAffinityTermResult struct {
	Kind      string `json:"kind"`
	Target    string `json:"target"`
	Satisfied bool   `json:"satisfied"`
}

type PlacementAffinityFactor struct {
	Terms     []PlacementAffinityTermResult `json:"terms,omitempty"`
	Satisfied int                           `json:"satisfied"`
	Total     int                           `json:"total"`
	Ratio     float64                       `json:"ratio"`
	Points    int                           `json:"points"`
	Weight    int                           `json:"weight"`
}

// PlacementPredictionDimension is one per-host dimension of the
// placement-policy-v2 predictive headroom factor. Slopes are over measured
// history ratios; the predicted ratio is explicitly an estimate.
type PlacementPredictionDimension struct {
	Known                           bool   `json:"known"`
	CurrentUtilizationBasisPoints   int    `json:"currentUtilizationBasisPoints,omitempty"`
	SlopePerUnitSeconds             string `json:"slopePerUnitSeconds,omitempty"`
	SlopeExact                      string `json:"slopeExact,omitempty"`
	NegativeSlopeNotApplied         bool   `json:"negativeSlopeNotApplied,omitempty"`
	PredictedUtilizationBasisPoints int    `json:"predictedUtilizationBasisPoints,omitempty"`
	Samples                         int    `json:"samples,omitempty"`
	Estimate                        string `json:"estimate,omitempty"`
	Reason                          string `json:"reason,omitempty"`
}

// PlacementPredictionFactor is the placement-policy-v2 predicted-headroom
// factor: a bounded projected reservation utilization over fresh contiguous
// per-host history. Unknown/stale/insufficient history receives zero points
// (advisory) or a deterministic strict rejection.
type PlacementPredictionFactor struct {
	Status                          string                                  `json:"status"` // known | unknown
	Reason                          string                                  `json:"reason,omitempty"`
	EstimateSource                  string                                  `json:"estimateSource,omitempty"`
	CurrentSource                   string                                  `json:"currentSource,omitempty"`
	PredictionMode                  string                                  `json:"predictionMode,omitempty"`
	WindowSeconds                   float64                                 `json:"windowSeconds,omitempty"`
	HorizonSeconds                  float64                                 `json:"horizonSeconds,omitempty"`
	EffectiveHorizonSeconds         float64                                 `json:"effectiveHorizonSeconds,omitempty"`
	SamplesUsed                     int                                     `json:"samplesUsed"`
	FirstSampleAt                   string                                  `json:"firstSampleAt,omitempty"`
	LastSampleAt                    string                                  `json:"lastSampleAt,omitempty"`
	LatestSampleAgeSeconds          *float64                                `json:"latestSampleAgeSeconds,omitempty"`
	PredictedUtilization            string                                  `json:"predictedUtilization,omitempty"`
	PredictedUtilizationBasisPoints int                                     `json:"predictedUtilizationBasisPoints"`
	CurrentUtilizationBasisPoints   int                                     `json:"currentUtilizationBasisPoints,omitempty"`
	Dimensions                      map[string]PlacementPredictionDimension `json:"dimensions,omitempty"`
	UnknownMetrics                  []string                                `json:"unknownMetrics,omitempty"`
	Points                          int                                     `json:"points"`
	Weight                          int                                     `json:"weight"`
}

// PlacementTransferPath is one bounded modeled transfer path option for a
// candidate under placement-policy-v3: worker_cache, shared_object_store, or
// the authoritative control_plane_stream. Bytes counts input bytes routed via
// the path; TransferBytes counts bytes moved over a network/shared transport
// (zero for a local verified cache). All seconds are modeled estimates, not
// observed measurements.
type PlacementTransferPath struct {
	Name             string  `json:"name"`
	Status           string  `json:"status"` // planned | fallback | unavailable
	Reason           string  `json:"reason,omitempty"`
	Bytes            int64   `json:"bytes"`
	TransferBytes    int64   `json:"transferBytes"`
	RateBytesPerSec  int64   `json:"rateBytesPerSec,omitempty"`
	RateSource       string  `json:"rateSource,omitempty"`
	EstimatedSeconds float64 `json:"estimatedSeconds"`
	SecondsExact     string  `json:"secondsExact,omitempty"`
	EstimateSource   string  `json:"estimateSource,omitempty"`
}

// PlacementLocalityInputs records deterministic locality/cost input status
// and sources for one candidate. Unknown/stale inputs are never credited as
// optimistic locality and are named explicitly.
type PlacementLocalityInputs struct {
	WorkerHint              string `json:"workerHint"` // known | stale | unknown
	CacheHint               string `json:"cacheHint"`  // fresh | stale | disabled
	ObjectStoreHint         string `json:"objectStoreHint"`
	ObjectStoreReason       string `json:"objectStoreReason,omitempty"`
	LocalityHint            string `json:"localityHint"`
	LocalityZone            string `json:"localityZone,omitempty"`
	LocalitySource          string `json:"localitySource,omitempty"`
	PreferredZone           string `json:"preferredZone,omitempty"`
	BaselineRateBytesPerSec int64  `json:"baselineRateBytesPerSec"`
	BaselineRateSource      string `json:"baselineRateSource"`
	BaselineRateStale       bool   `json:"baselineRateStale,omitempty"`
}

// PlacementLocalityPlan is the placement-policy-v3 modeled transfer-path plan
// and cost-reduction estimate for one candidate. Measurement is always
// "modeled" and Observed is false: numbers are derived from declared/measured
// hints and configured/default rates, never from observed fleet transfer
// samples. Digests, paths, and worker addresses are never included.
type PlacementLocalityPlan struct {
	PolicyVersion                    string                  `json:"policyVersion"`
	Measurement                      string                  `json:"measurement"`
	Observed                         bool                    `json:"observed"`
	Caveat                           string                  `json:"caveat"`
	Inputs                           PlacementLocalityInputs `json:"inputs"`
	Paths                            []PlacementTransferPath `json:"paths"`
	InputBytes                       int64                   `json:"inputBytes"`
	BaselineBytes                    int64                   `json:"baselineBytes"`
	BaselineControlPlaneBytes        int64                   `json:"baselineControlPlaneBytes"`
	ModeledBytes                     int64                   `json:"modeledBytes"`
	ModeledControlPlaneBytes         int64                   `json:"modeledControlPlaneBytes"`
	ModeledBytesSaved                int64                   `json:"modeledBytesSaved"`
	ModeledControlPlaneBytesSaved    int64                   `json:"modeledControlPlaneBytesSaved"`
	BaselineSeconds                  float64                 `json:"baselineSeconds"`
	BaselineSecondsExact             string                  `json:"baselineSecondsExact"`
	ModeledSeconds                   float64                 `json:"modeledSeconds"`
	ModeledSecondsExact              string                  `json:"modeledSecondsExact"`
	ModeledSecondsSaved              float64                 `json:"modeledSecondsSaved"`
	ModeledSecondsSavedExact         string                  `json:"modeledSecondsSavedExact"`
	ModeledBytesReductionBasisPoints int                     `json:"modeledBytesReductionBasisPoints"`
	ModeledTimeReductionBasisPoints  int                     `json:"modeledTimeReductionBasisPoints"`
	LocalityMatch                    bool                    `json:"localityMatch,omitempty"`
}

type PlacementFactors struct {
	Load              PlacementLoadFactor        `json:"load"`
	Cache             PlacementCacheFactor       `json:"cache"`
	Transfer          PlacementTransferFactor    `json:"transfer"`
	Locality          *PlacementLocalityPlan     `json:"locality,omitempty"`
	Queue             PlacementQueueFactor       `json:"queue"`
	History           PlacementHistoryFactor     `json:"history"`
	Health            PlacementHealthFactor      `json:"health"`
	Affinity          PlacementAffinityFactor    `json:"affinity"`
	PredictedHeadroom *PlacementPredictionFactor `json:"predictedHeadroom,omitempty"`
}

type PlacementConstraintResult struct {
	Name      string `json:"name"`
	Status    string `json:"status"` // pass | fail | unknown
	Observed  string `json:"observed,omitempty"`
	Requested string `json:"requested,omitempty"`
	Reason    string `json:"reason,omitempty"`
}

type PlacementFreshness struct {
	HeartbeatAgeSeconds *float64 `json:"heartbeatAgeSeconds,omitempty"`
	CapacityAgeSeconds  *float64 `json:"capacityAgeSeconds,omitempty"`
	CacheAgeSeconds     *float64 `json:"cacheAgeSeconds,omitempty"`
	HealthAgeSeconds    *float64 `json:"healthAgeSeconds,omitempty"`
	LinkAgeSeconds      *float64 `json:"linkAgeSeconds,omitempty"`
	CapacityStatus      string   `json:"capacityStatus,omitempty"`
	CacheStatus         string   `json:"cacheStatus,omitempty"`
	HealthStatus        string   `json:"healthStatus,omitempty"`
	LinkStatus          string   `json:"linkStatus,omitempty"`
}

type PlacementCandidate struct {
	Name             string                      `json:"name"`
	Eligible         bool                        `json:"eligible"`
	Selected         bool                        `json:"selected"`
	TotalScore       *int                        `json:"totalScore,omitempty"`
	Rank             int                         `json:"rank,omitempty"`
	DecidedBy        string                      `json:"decidedBy,omitempty"`
	OverriddenBy     string                      `json:"overriddenBy,omitempty"`
	ConstraintStatus string                      `json:"constraintStatus,omitempty"`
	UnknownMetrics   []string                    `json:"unknownMetrics,omitempty"`
	Factors          *PlacementFactors           `json:"factors,omitempty"`
	Constraints      []PlacementConstraintResult `json:"constraints,omitempty"`
	MetricsFreshness PlacementFreshness          `json:"metricsFreshness"`
}

type PlacementRejectedCandidate struct {
	Name             string   `json:"name"`
	Reasons          []string `json:"reasons"`
	FailedConstraint string   `json:"failedConstraint,omitempty"`
	Observed         string   `json:"observed,omitempty"`
	Requested        string   `json:"requested,omitempty"`
	OverrideSource   string   `json:"overrideSource,omitempty"`
	Detail           string   `json:"detail,omitempty"`
}

type PlacementOverride struct {
	Source  string `json:"source"` // admin | pipeline | job
	Type    string `json:"type"`
	Value   string `json:"value"`
	Applied bool   `json:"applied"`
	Reason  string `json:"reason,omitempty"`
}

type PlacementConstraints struct {
	RequiredLabels     []string                `json:"requiredLabels,omitempty"`
	GPURequest         int                     `json:"gpuRequest"`
	CPURequestMillis   int64                   `json:"cpuRequestMillis,omitempty"`
	MemoryRequestBytes int64                   `json:"memoryRequestBytes,omitempty"`
	DiskRequestBytes   int64                   `json:"diskRequestBytes,omitempty"`
	RequiredAffinity   []PlacementAffinityTerm `json:"requiredAffinity,omitempty"`
	SoftAffinity       []PlacementAffinityTerm `json:"softAffinity,omitempty"`
	RequireCapacity    bool                    `json:"requireCapacity,omitempty"`
	UnknownMetrics     []string                `json:"unknownMetrics,omitempty"`
}

// PlacementAffinityTerm is a soft preference or hard required
// affinity/anti-affinity term.
type PlacementAffinityTerm struct {
	Kind   string `json:"kind"`
	Target string `json:"target"`
}

type PlacementTieBreakValues struct {
	CachePoints                     int    `json:"cachePoints"`
	CachedBytes                     int64  `json:"cachedBytes"`
	TransferSeconds                 string `json:"transferSeconds"`
	LoadRatio                       string `json:"loadRatio"`
	QueueDelayMicros                int64  `json:"queueDelayMicros"`
	HistoryMicros                   int64  `json:"historyMicros"`
	HealthRank                      int    `json:"healthRank"`
	AffinitySatisfied               int    `json:"affinitySatisfied"`
	AffinityTotal                   int    `json:"affinityTotal"`
	FreeGPUs                        int    `json:"freeGpus"`
	PredictedUtilizationBasisPoints int    `json:"predictedUtilizationBasisPoints,omitempty"`
	PredictionStatus                string `json:"predictionStatus,omitempty"`
	LocalityMatch                   bool   `json:"localityMatch,omitempty"`
	LocalityZone                    string `json:"localityZone,omitempty"`
	Host                            string `json:"host"`
}

type PlacementTieBreak struct {
	Applied      bool                     `json:"applied"`
	Step         string                   `json:"step,omitempty"`
	Winner       string                   `json:"winner,omitempty"`
	RunnerUp     string                   `json:"runnerUp,omitempty"`
	WinnerValues *PlacementTieBreakValues `json:"winnerValues,omitempty"`
	RunnerValues *PlacementTieBreakValues `json:"runnerValues,omitempty"`
}

type PlacementDecision struct {
	SchemaVersion        int                          `json:"schemaVersion"`
	ScoringPolicyVersion string                       `json:"scoringPolicyVersion"`
	EvaluatedAt          string                       `json:"evaluatedAt"`
	Mode                 string                       `json:"mode"` // local_default | worker | unplaceable
	JobID                string                       `json:"jobId,omitempty"`
	Pipeline             string                       `json:"pipeline,omitempty"`
	Constraints          PlacementConstraints         `json:"constraints"`
	Overrides            []PlacementOverride          `json:"overrides"`
	Weights              PlacementWeights             `json:"weights"`
	Chosen               *PlacementCandidate          `json:"chosen,omitempty"`
	Candidates           []PlacementCandidate         `json:"candidates"`
	RejectedCandidates   []PlacementRejectedCandidate `json:"rejectedCandidates"`
	WaitingReason        string                       `json:"waitingReason,omitempty"`
	MetricsFreshness     *PlacementFreshness          `json:"metricsFreshness,omitempty"`
	TieBreak             PlacementTieBreak            `json:"tieBreak"`
}

// Stable structured error codes for the job placement explain endpoint.
const (
	PlacementExplainCodeJobNotFound = "placement_job_not_found"
	PlacementExplainCodeLegacyJob   = "placement_legacy_job"
	PlacementExplainCodeNoDecision  = "placement_no_decision"
	PlacementExplainCodeUnknown     = "placement_unknown"
)

// ExplainJobPlacement is the explain/placement response: job identity plus
// the exact placement decision persisted at dispatch.
type ExplainJobPlacement struct {
	SchemaVersion     int                `json:"schemaVersion"`
	JobID             string             `json:"jobId"`
	Pipeline          string             `json:"pipeline"`
	JobState          string             `json:"jobState"`
	Worker            string             `json:"worker,omitempty"`
	WorkerKind        string             `json:"workerKind,omitempty"`
	PlacementDecision *PlacementDecision `json:"placementDecision"`
}

// PlacementExplainError is a structured failure of the placement explain
// endpoint: missing job, legacy job without a decision, job not yet
// evaluated, or an unknown/corrupt decision document.
type PlacementExplainError struct {
	Status  int
	Code    string
	Message string
	JobID   string
}

func (e *PlacementExplainError) Error() string { return e.Message }

// ExplainJobPlacement fetches the placement decision persisted for a job.
// The server returns the stored dispatch snapshot verbatim; this client
// never recomputes placement.
func (c *Client) ExplainJobPlacement(jobID string) (ExplainJobPlacement, error) {
	var out ExplainJobPlacement
	req, err := http.NewRequest("GET", c.base+"/api/v1/explain/placement/"+url.PathEscape(jobID), nil)
	if err != nil {
		return out, err
	}
	c.setAuth(req)
	resp, err := c.hc.Do(req)
	if err != nil {
		return out, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		var body struct {
			Error string `json:"error"`
			Code  string `json:"code"`
			JobID string `json:"jobId"`
		}
		if json.Unmarshal(b, &body) == nil && body.Error != "" {
			return out, &PlacementExplainError{
				Status:  resp.StatusCode,
				Code:    body.Code,
				Message: body.Error,
				JobID:   body.JobID,
			}
		}
		return out, decodeError(resp.StatusCode, b)
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return out, err
	}
	return out, nil
}
