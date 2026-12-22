package main

// Deterministic, data-aware worker placement scoring (ADR 0006,
// placement-policy-v1).
//
// Placement is two-phase: administrative overrides and hard constraints
// produce the eligible candidate set first (explicit host pins, required
// labels, and avoidHosts can only shrink that set, never relax a hard
// constraint), then eligible candidates receive an integer score in
// [0,1000]. Cache locality, transfer time, live load/in-flight, queue
// delay, historical duration, health, and soft affinity order equivalent
// workers; ties break deterministically and finally by worker name.
//
// Unavailable or stale metrics are never fabricated: unknown capacity
// dimensions are omitted from load ratios, stale cache reports contribute
// zero cached bytes, stale health is unknown, missing link rates use the
// policy default, and missing history uses the documented default
// duration. Every such fallback is recorded in the decision document so
// `explain` (sandman-9j9.3.42) can render the same snapshot the scheduler
// used.

import (
	"fmt"
	"math"
	"math/big"
	"sort"
	"strconv"
	"strings"
	"time"

	"sandman/client"
	"sandman/internal/execution"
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

// ---- exact integer/fixed-point helpers ----

type placementFraction struct {
	num int64
	den int64
}

func (f placementFraction) String() string {
	return fmt.Sprintf("%d/%d", f.num, f.den)
}

func (f placementFraction) basisPoints() int {
	return placementRoundHalfUp(f.num, 10000, f.den)
}

func cmpPlacementFraction(a, b placementFraction) int {
	// Exact cross-multiplication, arbitrary-width so large byte/rate
	// products can never overflow.
	left := new(big.Int).Mul(big.NewInt(a.num), big.NewInt(b.den))
	right := new(big.Int).Mul(big.NewInt(b.num), big.NewInt(a.den))
	return left.Cmp(right)
}

func placementRoundHalfUp(num, mul, den int64) int {
	if den <= 0 {
		return 0
	}
	if num <= 0 || mul <= 0 {
		return 0
	}
	n := new(big.Int).Mul(big.NewInt(num), big.NewInt(mul))
	d := big.NewInt(den)
	n.Add(n, new(big.Int).Rsh(d, 1))
	n.Quo(n, d)
	return int(n.Int64())
}

func placementLowerBetterFractionPoints(x, min, max placementFraction, weight int) int {
	if cmpPlacementFraction(min, max) == 0 {
		return weight
	}
	// (max - x) / (max - min) in exact integer arithmetic:
	// max=a/b, min=c/d, x=e/f => (a*f - e*b)*d / (f*(a*d - c*b)).
	a, b := big.NewInt(max.num), big.NewInt(max.den)
	c, d := big.NewInt(min.num), big.NewInt(min.den)
	e, f := big.NewInt(x.num), big.NewInt(x.den)
	num := new(big.Int).Mul(a, f)
	num.Sub(num, new(big.Int).Mul(e, b))
	num.Mul(num, d)
	den := new(big.Int).Mul(a, d)
	den.Sub(den, new(big.Int).Mul(c, b))
	den.Mul(den, f)
	if den.Sign() <= 0 {
		return 0
	}
	num.Mul(num, big.NewInt(int64(weight)))
	num.Add(num, new(big.Int).Rsh(den, 1))
	num.Quo(num, den)
	return int(num.Int64())
}

func placementDurationText(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	if d < time.Second {
		return fmt.Sprintf("%dms", d/time.Millisecond)
	}
	return d.Round(time.Second).String()
}

// ---- normalization ----

type placementInput struct {
	Digest    string
	SizeBytes int64
}

type placementNormalizedRequest struct {
	req            PlacementRequest
	requiredLabels []string
	requireLabels  []string
	avoidList      []string
	avoidSet       map[string]struct{}
	hardTerms      []PlacementAffinityTerm
	softTerms      []PlacementAffinityTerm
	inputs         []placementInput
	inputBytes     int64
	referenceHosts map[string]string
}

func placementNormalizeLabels(in []string) []string {
	set := map[string]struct{}{}
	var out []string
	for _, l := range in {
		l = strings.TrimSpace(l)
		if l == "" {
			continue
		}
		if _, ok := set[l]; ok {
			continue
		}
		set[l] = struct{}{}
		out = append(out, l)
	}
	sort.Strings(out)
	return out
}

func placementNormalizeHostList(in []string) []string {
	return placementNormalizeLabels(in)
}

func placementCanonicalKind(kind string) string {
	k := strings.ToLower(strings.TrimSpace(kind))
	k = strings.ReplaceAll(k, "-", "_")
	switch k {
	case "host", "prefer_host", "preferred_host", "required_host":
		return "prefer_host"
	case "avoid_host", "avoidhost", "anti_host", "anti_affinity_host":
		return "avoid_host"
	case "label", "prefer_label", "preferred_label", "required_label":
		return "prefer_label"
	case "avoid_label", "avoidlabel", "anti_label":
		return "avoid_label"
	case "colocate", "co_locate", "colocated":
		return "colocate"
	case "spread":
		return "spread"
	default:
		return k
	}
}

func placementNormalizeTerms(in []PlacementAffinityTerm) []PlacementAffinityTerm {
	type key struct{ kind, target string }
	seen := map[key]struct{}{}
	var out []PlacementAffinityTerm
	for _, t := range in {
		t.Kind = placementCanonicalKind(t.Kind)
		t.Target = strings.TrimSpace(t.Target)
		if t.Kind == "" || t.Target == "" {
			continue
		}
		k := key{t.Kind, t.Target}
		if _, ok := seen[k]; ok {
			continue
		}
		seen[k] = struct{}{}
		out = append(out, t)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Kind != out[j].Kind {
			return out[i].Kind < out[j].Kind
		}
		return out[i].Target < out[j].Target
	})
	return out
}

func placementBuildInputs(files []PlacementInputFile) ([]placementInput, int64) {
	seen := map[string]int64{}
	for i, f := range files {
		if f.SizeBytes < 0 {
			continue
		}
		key := f.Digest
		if key == "" {
			key = fmt.Sprintf("#%d", i)
		}
		if prev, ok := seen[key]; !ok || f.SizeBytes > prev {
			seen[key] = f.SizeBytes
		}
	}
	keys := make([]string, 0, len(seen))
	for k := range seen {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]placementInput, 0, len(keys))
	var total int64
	for _, k := range keys {
		in := placementInput{SizeBytes: seen[k]}
		if !strings.HasPrefix(k, "#") {
			in.Digest = k
		}
		out = append(out, in)
		total += in.SizeBytes
	}
	return out, total
}

func placementNormalizeRequest(req PlacementRequest) placementNormalizedRequest {
	requireLabels := placementNormalizeLabels(req.RequireLabels)
	combined := append(append([]string{}, req.RequiredLabels...), requireLabels...)
	requiredLabels := placementNormalizeLabels(combined)
	avoidList := placementNormalizeHostList(req.AvoidHosts)
	avoidSet := map[string]struct{}{}
	for _, h := range avoidList {
		avoidSet[h] = struct{}{}
	}
	inputs, inputBytes := placementBuildInputs(req.InputFiles)
	refs := make(map[string]string, len(req.ReferenceHosts))
	for k, v := range req.ReferenceHosts {
		refs[k] = v
	}
	return placementNormalizedRequest{
		req:            req,
		requiredLabels: requiredLabels,
		requireLabels:  requireLabels,
		avoidList:      avoidList,
		avoidSet:       avoidSet,
		hardTerms:      placementNormalizeTerms(req.RequiredAffinity),
		softTerms:      placementNormalizeTerms(req.SoftAffinity),
		inputs:         inputs,
		inputBytes:     inputBytes,
		referenceHosts: refs,
	}
}

func placementIsLocalDefault(n *placementNormalizedRequest) bool {
	return len(n.requiredLabels) == 0 && n.req.GPURequest <= 0 && strings.TrimSpace(n.req.HostPin) == ""
}

// ---- evaluation ----

type placementEval struct {
	analysis          placementHostAnalysis
	factors           PlacementFactors
	freshness         PlacementFreshness
	constraints       []PlacementConstraintResult
	totalScore        int
	cachePoints       int
	cachedBytes       int64
	transfer          placementFraction
	load              placementFraction
	queueMicros       int64
	durationMicros    int64
	healthRank        int
	affinity          placementFraction
	affinitySatisfied int
	affinityTotal     int
	freeGPUs          int
	prediction        *big.Rat
	predictedBP       int
	predictionStatus  string
	localityMatch     bool
	localityZone      string
	localityTime      *big.Rat
	rank              int
	decidedBy         string
	selected          bool
	overriddenBy      string
}

func placementCandidateConstraints(a *placementHostAnalysis, n *placementNormalizedRequest) []PlacementConstraintResult {
	var out []PlacementConstraintResult
	out = append(out, PlacementConstraintResult{Name: "heartbeat", Status: "pass"})
	if a.healthState == "unknown" {
		out = append(out, PlacementConstraintResult{Name: "health", Status: "unknown", Observed: "unknown", Requested: "healthy or degraded"})
	} else {
		out = append(out, PlacementConstraintResult{Name: "health", Status: "pass", Observed: a.healthState})
	}
	for _, l := range n.requiredLabels {
		out = append(out, PlacementConstraintResult{Name: "label:" + l, Status: "pass"})
	}
	wantGPU := n.req.GPURequest
	if wantGPU < 0 {
		wantGPU = 0
	}
	out = append(out, PlacementConstraintResult{Name: "gpu", Status: "pass", Observed: strconv.Itoa(a.freeGPUs), Requested: strconv.Itoa(wantGPU)})
	capacity := []struct {
		name    string
		cap     int64
		res     int64
		request int64
	}{
		{"cpu", a.host.CPUCapacityMillis, a.host.ReservedCPUMillis, maxInt64(n.req.CPURequestMillis, 0)},
		{"memory", a.host.MemoryCapacityBytes, a.host.ReservedMemoryBytes, maxInt64(n.req.MemoryRequestBytes, 0)},
		{"disk", a.host.DiskCapacityBytes, a.host.ReservedDiskBytes, maxInt64(n.req.DiskRequestBytes, 0)},
	}
	for _, d := range capacity {
		c := PlacementConstraintResult{Name: d.name, Requested: strconv.FormatInt(d.request, 10)}
		if d.cap > 0 && a.metricsFresh {
			c.Status = "pass"
			c.Observed = strconv.FormatInt(d.cap-d.res, 10)
		} else {
			c.Status = "unknown"
			c.Observed = "unknown"
		}
		out = append(out, c)
	}
	for _, term := range n.hardTerms {
		out = append(out, PlacementConstraintResult{Name: "required_affinity", Status: "pass", Requested: term.Kind + ":" + term.Target})
	}
	return out
}

func placementCandidateFromEval(e *placementEval) PlacementCandidate {
	total := e.totalScore
	factors := e.factors
	unknownMetrics := append([]string(nil), e.factors.Load.UnknownMetrics...)
	if e.factors.PredictedHeadroom != nil {
		unknownMetrics = append(unknownMetrics, e.factors.PredictedHeadroom.UnknownMetrics...)
	}
	unknownMetrics = uniquePlacementStrings(unknownMetrics)
	sort.Strings(unknownMetrics)
	c := PlacementCandidate{
		Name:             e.analysis.host.Name,
		Eligible:         true,
		Selected:         e.selected,
		TotalScore:       &total,
		Rank:             e.rank,
		DecidedBy:        e.decidedBy,
		OverriddenBy:     e.overriddenBy,
		UnknownMetrics:   unknownMetrics,
		Factors:          &factors,
		Constraints:      e.constraints,
		MetricsFreshness: e.freshness,
		ConstraintStatus: "pass",
	}
	if len(unknownMetrics) > 0 {
		c.ConstraintStatus = "unknown"
	}
	return c
}

func placementEffectiveTransferRat(e *placementEval) *big.Rat {
	if e == nil {
		return new(big.Rat)
	}
	if e.localityTime != nil {
		return e.localityTime
	}
	if e.transfer.den <= 0 {
		return new(big.Rat)
	}
	return new(big.Rat).SetFrac(big.NewInt(e.transfer.num), big.NewInt(e.transfer.den))
}

func placementEffectiveTransferString(e *placementEval) string {
	if e != nil && e.localityTime != nil {
		return placementRatString(e.localityTime)
	}
	return e.transfer.String()
}

func placementCompareOrder(a, b *placementEval, req PlacementRequest) (better bool, step string) {
	if a.totalScore != b.totalScore {
		return a.totalScore > b.totalScore, placementDecidedByScore
	}
	if a.cachePoints != b.cachePoints {
		return a.cachePoints > b.cachePoints, placementDecidedByCache
	}
	if a.cachedBytes != b.cachedBytes {
		return a.cachedBytes > b.cachedBytes, placementDecidedByCache
	}
	if c := placementCmpRat(placementEffectiveTransferRat(a), placementEffectiveTransferRat(b)); c != 0 {
		return c < 0, placementDecidedByTransfer
	}
	if c := cmpPlacementFraction(a.load, b.load); c != 0 {
		return c < 0, placementDecidedByLoad
	}
	if a.queueMicros != b.queueMicros {
		return a.queueMicros < b.queueMicros, placementDecidedByQueue
	}
	if a.durationMicros != b.durationMicros {
		return a.durationMicros < b.durationMicros, placementDecidedByHistory
	}
	if a.healthRank != b.healthRank {
		return a.healthRank > b.healthRank, placementDecidedByHealth
	}
	if c := cmpPlacementFraction(a.affinity, b.affinity); c != 0 {
		return c > 0, placementDecidedByAffinity
	}
	if req.GPURequest > 0 && a.freeGPUs != b.freeGPUs {
		return a.freeGPUs > b.freeGPUs, placementDecidedByFreeGPUs
	}
	if a.prediction != nil || b.prediction != nil {
		switch {
		case a.prediction != nil && b.prediction == nil:
			return true, placementDecidedByPrediction
		case a.prediction == nil && b.prediction != nil:
			return false, placementDecidedByPrediction
		default:
			if c := a.prediction.Cmp(b.prediction); c != 0 {
				return c < 0, placementDecidedByPrediction
			}
		}
	}
	if a.localityMatch != b.localityMatch {
		return a.localityMatch, placementDecidedByLocality
	}
	if a.analysis.host.Name != b.analysis.host.Name {
		return a.analysis.host.Name < b.analysis.host.Name, placementDecidedByHostName
	}
	return false, placementDecidedByHostName
}

func placementTieBreakValues(e *placementEval) *PlacementTieBreakValues {
	return &PlacementTieBreakValues{
		CachePoints:                     e.cachePoints,
		CachedBytes:                     e.cachedBytes,
		TransferSeconds:                 placementEffectiveTransferString(e),
		LoadRatio:                       e.load.String(),
		QueueDelayMicros:                e.queueMicros,
		HistoryMicros:                   e.durationMicros,
		HealthRank:                      e.healthRank,
		AffinitySatisfied:               e.affinitySatisfied,
		AffinityTotal:                   e.affinityTotal,
		FreeGPUs:                        e.freeGPUs,
		PredictedUtilizationBasisPoints: e.predictedBP,
		PredictionStatus:                e.predictionStatus,
		LocalityMatch:                   e.localityMatch,
		LocalityZone:                    e.localityZone,
		Host:                            e.analysis.host.Name,
	}
}

func placementWaitingReason(req PlacementRequest, requiredLabels []string) string {
	label := ""
	if len(requiredLabels) > 0 {
		label = requiredLabels[0]
	}
	gpu := req.GPURequest
	if gpu < 0 {
		gpu = 0
	}
	switch {
	case gpu > 0 && label != "":
		return fmt.Sprintf("no execution host bearing placement label %q with %d free GPUs", label, gpu)
	case gpu > 0:
		return fmt.Sprintf("no execution host with %d free GPUs", gpu)
	case label != "":
		return fmt.Sprintf("no execution host bearing placement label %q", label)
	default:
		return "no eligible execution host"
	}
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

// EvaluatePlacement runs the full two-phase decision against an explicit
// host snapshot at a frozen time. It performs no I/O and no clock reads.
func EvaluatePlacement(hosts []PlacementHost, req PlacementRequest, at time.Time, policy PlacementPolicy) PlacementDecision {
	policy = placementPolicyNormalize(policy)
	n := placementNormalizeRequest(req)
	dec := PlacementDecision{
		SchemaVersion:        PlacementSchemaVersionV1,
		ScoringPolicyVersion: policy.Version,
		EvaluatedAt:          at.UTC().Format(time.RFC3339Nano),
		Mode:                 "unplaceable",
		JobID:                req.JobID,
		Pipeline:             req.Pipeline,
		Overrides:            []PlacementOverride{},
		Weights:              policy.Weights,
		Candidates:           []PlacementCandidate{},
		RejectedCandidates:   []PlacementRejectedCandidate{},
		Constraints: PlacementConstraints{
			RequiredLabels:     n.requiredLabels,
			GPURequest:         maxInt(req.GPURequest, 0),
			CPURequestMillis:   maxInt64(req.CPURequestMillis, 0),
			MemoryRequestBytes: maxInt64(req.MemoryRequestBytes, 0),
			DiskRequestBytes:   maxInt64(req.DiskRequestBytes, 0),
			RequiredAffinity:   n.hardTerms,
			SoftAffinity:       n.softTerms,
			RequireCapacity:    req.RequireCapacity,
		},
	}
	if placementIsLocalDefault(&n) {
		dec.Mode = "local_default"
		return dec
	}

	sortedHosts := append([]PlacementHost(nil), hosts...)
	sort.Slice(sortedHosts, func(i, j int) bool { return sortedHosts[i].Name < sortedHosts[j].Name })

	var adminOverrides []PlacementOverride
	strictReason := ""
	strictLocalityReason := ""
	rejectedByName := map[string]PlacementRejectedCandidate{}
	analyses := map[string]*placementHostAnalysis{}
	evalByName := map[string]*placementEval{}
	var evals []*placementEval

	for i := range sortedHosts {
		h := sortedHosts[i]
		a := analyzePlacementHost(h, at, policy)
		analyses[h.Name] = &a
		if h.Disabled || h.Drained {
			var failures []placementFailure
			if h.Disabled {
				failures = append(failures, placementFailure{Name: "admin_disabled", Detail: "administrative disable", Observed: h.Name, Requested: "enabled", Source: "admin"})
				adminOverrides = append(adminOverrides, PlacementOverride{Source: "admin", Type: "disable", Value: h.Name, Applied: true, Reason: "administrative disable"})
			}
			if h.Drained {
				failures = append(failures, placementFailure{Name: "admin_drained", Detail: "administrative drain", Observed: h.Name, Requested: "schedulable", Source: "admin"})
				adminOverrides = append(adminOverrides, PlacementOverride{Source: "admin", Type: "drain", Value: h.Name, Applied: true, Reason: "administrative drain"})
			}
			rejectedByName[h.Name] = placementRejectedFromFailures(h.Name, failures)
			continue
		}
		failures := checkPlacementHard(&a, &n, policy)
		if len(failures) > 0 {
			rejectedByName[h.Name] = placementRejectedFromFailures(h.Name, failures)
			continue
		}
		if policy.Version == PlacementPolicyVersionV3 && policy.LocalityEnabled && policy.LocalityMode == client.CapacityLocalityStrict {
			if lf := placementLocalityStrictFailures(&a, &n, policy, at); len(lf) > 0 {
				rejectedByName[h.Name] = placementRejectedFromFailures(h.Name, lf)
				if strictLocalityReason == "" {
					strictLocalityReason = fmt.Sprintf("no eligible execution host with known locality/cost inputs (%s: %s)", lf[0].Name, lf[0].Detail)
				}
				continue
			}
		}

		historyMicros, historySource, historySamples := placementHistoryFor(h.Name, n.req.History, at, policy)
		loadFactor, loadFrac := buildPlacementLoadFactor(&a, n.req, policy)
		var predFactor *client.PlacementPredictionFactor
		var predRatio *big.Rat
		predStatus := ""
		if policy.Version == PlacementPolicyVersionV2 {
			var rejectCode string
			predFactor, predRatio, predStatus, rejectCode = buildPlacementPredictionFactor(h, &a, loadFactor, n.req, historyMicros, at, policy)
			if policy.PredictionMode == client.CapacityPredictionStrict && predStatus != "known" {
				name := rejectCode
				if name == "" {
					name = "prediction_unknown"
				}
				if strictReason == "" {
					strictReason = fmt.Sprintf("no eligible execution host with known capacity prediction (%s: %s)", name, predFactor.Reason)
				}
				rejectedByName[h.Name] = placementRejectedFromFailures(h.Name, []placementFailure{{Name: name, Detail: predFactor.Reason}})
				continue
			}
		}
		cacheFactor := buildPlacementCacheFactor(&a, n.inputs, n.inputBytes, policy)
		transferFactor, transferFrac := buildPlacementTransferFactor(&a, &n, cacheFactor.CachedBytes, policy)
		var localityPlan *PlacementLocalityPlan
		localityMatch := false
		localityZone := ""
		var localityTime *big.Rat
		if policy.Version == PlacementPolicyVersionV3 && policy.LocalityEnabled {
			var plan PlacementLocalityPlan
			var modeledRat *big.Rat
			plan, modeledRat, localityMatch, localityZone = buildPlacementLocalityPlan(&a, &n, policy, cacheFactor, transferFactor, at)
			localityPlan = &plan
			localityTime = modeledRat
			transferFactor.Measurement = plan.Measurement
			transferFactor.ModeledTransferBytes = plan.ModeledBytes
			transferFactor.ModeledControlPlaneBytes = plan.ModeledControlPlaneBytes
			transferFactor.ModeledBytesSaved = plan.ModeledBytesSaved
			transferFactor.ModeledSeconds = plan.ModeledSeconds
			transferFactor.ModeledSecondsExact = plan.ModeledSecondsExact
			transferFactor.Seconds = plan.ModeledSeconds
			transferFactor.SecondsExact = plan.ModeledSecondsExact
			if plan.ModeledBytes > 0 && plan.BaselineBytes > 0 {
				transferFrac = placementFraction{num: plan.ModeledBytes, den: plan.Inputs.BaselineRateBytesPerSec}
			} else {
				transferFrac = placementFraction{num: 0, den: 1}
			}
		}
		queueFactor, queueMicros := buildPlacementQueueFactor(&a, n.req, historyMicros, historySource, policy)
		historyFactor := PlacementHistoryFactor{
			Samples:       historySamples,
			Source:        historySource,
			MedianSeconds: float64(historyMicros) / 1e6,
			MedianMicros:  historyMicros,
			Weight:        placementWeightHistory,
		}
		healthFactor := buildPlacementHealthFactor(&a)
		affinityFactor, affinityFrac, satisfied, total := buildPlacementAffinityFactor(h, n.softTerms, n.referenceHosts)
		e := &placementEval{
			analysis:          a,
			freshness:         placementFreshness(&a),
			constraints:       placementCandidateConstraints(&a, &n),
			cachePoints:       cacheFactor.Points,
			cachedBytes:       cacheFactor.CachedBytes,
			transfer:          transferFrac,
			load:              loadFrac,
			queueMicros:       queueMicros,
			durationMicros:    historyMicros,
			healthRank:        a.healthRank,
			affinity:          affinityFrac,
			affinitySatisfied: satisfied,
			affinityTotal:     total,
			freeGPUs:          a.freeGPUs,
			prediction:        predRatio,
			predictionStatus:  predStatus,
			localityMatch:     localityMatch,
			localityZone:      localityZone,
			localityTime:      localityTime,
			factors: PlacementFactors{
				Load:              loadFactor,
				Cache:             cacheFactor,
				Transfer:          transferFactor,
				Locality:          localityPlan,
				Queue:             queueFactor,
				History:           historyFactor,
				Health:            healthFactor,
				Affinity:          affinityFactor,
				PredictedHeadroom: predFactor,
			},
		}
		if predFactor != nil {
			e.predictedBP = predFactor.PredictedUtilizationBasisPoints
		}
		evalByName[h.Name] = e
		evals = append(evals, e)
	}

	// Cross-candidate normalization for the lower-is-better factors.
	if len(evals) > 0 {
		minTransfer, maxTransfer := evals[0].transfer, evals[0].transfer
		minQueue := placementFraction{num: evals[0].queueMicros, den: 1}
		maxQueue := minQueue
		minHistory := placementFraction{num: evals[0].durationMicros, den: 1}
		maxHistory := minHistory
		useRatTransfer := false
		for _, e := range evals {
			if e.localityTime != nil {
				useRatTransfer = true
				break
			}
		}
		var minTransferRat, maxTransferRat *big.Rat
		if useRatTransfer {
			minTransferRat = placementEffectiveTransferRat(evals[0])
			maxTransferRat = placementEffectiveTransferRat(evals[0])
			for _, e := range evals[1:] {
				r := placementEffectiveTransferRat(e)
				if placementCmpRat(r, minTransferRat) < 0 {
					minTransferRat = r
				}
				if placementCmpRat(r, maxTransferRat) > 0 {
					maxTransferRat = r
				}
			}
		}
		for _, e := range evals[1:] {
			if !useRatTransfer {
				if cmpPlacementFraction(e.transfer, minTransfer) < 0 {
					minTransfer = e.transfer
				}
				if cmpPlacementFraction(e.transfer, maxTransfer) > 0 {
					maxTransfer = e.transfer
				}
			}
			q := placementFraction{num: e.queueMicros, den: 1}
			if cmpPlacementFraction(q, minQueue) < 0 {
				minQueue = q
			}
			if cmpPlacementFraction(q, maxQueue) > 0 {
				maxQueue = q
			}
			hist := placementFraction{num: e.durationMicros, den: 1}
			if cmpPlacementFraction(hist, minHistory) < 0 {
				minHistory = hist
			}
			if cmpPlacementFraction(hist, maxHistory) > 0 {
				maxHistory = hist
			}
		}
		for _, e := range evals {
			transferPoints := 0
			if useRatTransfer {
				transferPoints = placementLowerBetterRatPoints(placementEffectiveTransferRat(e), minTransferRat, maxTransferRat, placementWeightTransfer)
			} else {
				transferPoints = placementLowerBetterFractionPoints(e.transfer, minTransfer, maxTransfer, placementWeightTransfer)
			}
			e.factors.Transfer.Points = transferPoints
			queueFrac := placementFraction{num: e.queueMicros, den: 1}
			queuePoints := placementLowerBetterFractionPoints(queueFrac, minQueue, maxQueue, placementWeightQueue)
			e.factors.Queue.Points = queuePoints
			historyFrac := placementFraction{num: e.durationMicros, den: 1}
			historyPoints := placementLowerBetterFractionPoints(historyFrac, minHistory, maxHistory, placementWeightHistory)
			e.factors.History.Points = historyPoints
			e.totalScore = e.factors.Load.Points + e.factors.Cache.Points + e.factors.Transfer.Points +
				e.factors.Queue.Points + e.factors.History.Points + e.factors.Health.Points + e.factors.Affinity.Points
			if e.factors.PredictedHeadroom != nil {
				e.totalScore += e.factors.PredictedHeadroom.Points
			}
		}
	}

	// Explicit host pin is a strict filter on the hard-eligible set.
	pin := strings.TrimSpace(req.HostPin)
	var chosenEval *placementEval
	var waitingReason string
	var hostPinOverride *PlacementOverride
	if pin != "" {
		registered := false
		for _, h := range sortedHosts {
			if h.Name == pin {
				registered = true
				break
			}
		}
		if !registered {
			waitingReason = fmt.Sprintf("explicit host override %q rejected: not_registered", pin)
			hostPinOverride = &PlacementOverride{Source: "job", Type: "host", Value: pin, Applied: false, Reason: waitingReason}
			for _, e := range evals {
				e.overriddenBy = "explicit_host_override:host=" + pin
			}
		} else if e, ok := evalByName[pin]; ok {
			chosenEval = e
			e.selected = true
			e.rank = 1
			e.decidedBy = placementDecidedByOverride
			others := make([]*placementEval, 0, len(evals)-1)
			for _, other := range evals {
				if other != e {
					others = append(others, other)
				}
			}
			sort.SliceStable(others, func(i, j int) bool {
				better, _ := placementCompareOrder(others[i], others[j], n.req)
				return better
			})
			for i, other := range others {
				other.rank = i + 2
				other.overriddenBy = "explicit_host_override:host=" + pin
			}
			hostPinOverride = &PlacementOverride{Source: "job", Type: "host", Value: pin, Applied: true, Reason: "strict host pin selected"}
		} else {
			reasonCode := "ineligible"
			detail := ""
			if rej, ok := rejectedByName[pin]; ok {
				if rej.FailedConstraint != "" {
					reasonCode = rej.FailedConstraint
				}
				detail = rej.Detail
			}
			waitingReason = fmt.Sprintf("explicit host override %q rejected: %s", pin, reasonCode)
			if detail != "" {
				waitingReason += " (" + detail + ")"
			}
			hostPinOverride = &PlacementOverride{Source: "job", Type: "host", Value: pin, Applied: false, Reason: waitingReason}
			for _, e := range evals {
				e.overriddenBy = "explicit_host_override:host=" + pin
			}
		}
	}

	var tieBreak PlacementTieBreak
	if pin == "" {
		if len(evals) == 0 {
			if strictReason != "" {
				waitingReason = strictReason
			} else if strictLocalityReason != "" {
				waitingReason = strictLocalityReason
			} else {
				waitingReason = placementWaitingReason(n.req, n.requiredLabels)
			}
		} else {
			sort.SliceStable(evals, func(i, j int) bool {
				better, _ := placementCompareOrder(evals[i], evals[j], n.req)
				return better
			})
			winner := evals[0]
			chosenEval = winner
			winner.selected = true
			winner.rank = 1
			if len(evals) == 1 {
				winner.decidedBy = placementDecidedByScore
			} else {
				better, step := placementCompareOrder(winner, evals[1], n.req)
				if !better {
					step = placementDecidedByScore
				}
				winner.decidedBy = step
				if winner.totalScore == evals[1].totalScore {
					tieBreak = PlacementTieBreak{
						Applied:      true,
						Step:         step,
						Winner:       winner.analysis.host.Name,
						RunnerUp:     evals[1].analysis.host.Name,
						WinnerValues: placementTieBreakValues(winner),
						RunnerValues: placementTieBreakValues(evals[1]),
					}
				}
			}
			for i := 1; i < len(evals); i++ {
				evals[i].rank = i + 1
			}
		}
	}

	// Build deterministic output ordered by host name.
	candidates := make([]PlacementCandidate, 0, len(sortedHosts))
	var chosen *PlacementCandidate
	for _, h := range sortedHosts {
		if e, ok := evalByName[h.Name]; ok {
			c := placementCandidateFromEval(e)
			if e == chosenEval {
				cp := c
				chosen = &cp
			}
			candidates = append(candidates, c)
			continue
		}
		if _, ok := rejectedByName[h.Name]; ok {
			cand := PlacementCandidate{
				Name:             h.Name,
				Eligible:         false,
				ConstraintStatus: "fail",
			}
			if a, ok := analyses[h.Name]; ok {
				cand.MetricsFreshness = placementFreshness(a)
			}
			candidates = append(candidates, cand)
		}
	}
	sort.Slice(candidates, func(i, j int) bool { return candidates[i].Name < candidates[j].Name })

	rejected := make([]PlacementRejectedCandidate, 0, len(rejectedByName))
	for _, h := range sortedHosts {
		if r, ok := rejectedByName[h.Name]; ok {
			rejected = append(rejected, r)
		}
	}
	sort.Slice(rejected, func(i, j int) bool { return rejected[i].Name < rejected[j].Name })

	var unknownUnion []string
	for _, a := range analyses {
		unknownUnion = append(unknownUnion, placementUnknownMetrics(a, n.req)...)
	}
	sort.Strings(unknownUnion)
	unknownUnion = uniquePlacementStrings(unknownUnion)

	overrides := make([]PlacementOverride, 0, len(adminOverrides)+4)
	overrides = append(overrides, adminOverrides...)
	if hostPinOverride != nil {
		overrides = append(overrides, *hostPinOverride)
	}
	if len(n.requireLabels) > 0 {
		overrides = append(overrides, PlacementOverride{
			Source: "job", Type: "requireLabels", Value: strings.Join(n.requireLabels, ","),
			Applied: true, Reason: "additive required labels enforced",
		})
	}
	if len(n.avoidList) > 0 {
		overrides = append(overrides, PlacementOverride{
			Source: "job", Type: "avoidHosts", Value: strings.Join(n.avoidList, ","),
			Applied: true, Reason: "hard host exclusions enforced",
		})
	}
	if req.RequireCapacity {
		overrides = append(overrides, PlacementOverride{
			Source: "job", Type: "requireCapacity", Value: "true",
			Applied: true, Reason: "unknown/stale capacity rejected",
		})
	}

	dec.Candidates = candidates
	dec.RejectedCandidates = rejected
	dec.Overrides = overrides
	dec.Constraints.UnknownMetrics = unknownUnion
	dec.TieBreak = tieBreak
	dec.WaitingReason = waitingReason
	if chosenEval != nil && chosen != nil {
		dec.Mode = "worker"
		dec.Chosen = chosen
		f := chosen.MetricsFreshness
		dec.MetricsFreshness = &f
	} else {
		dec.Mode = "unplaceable"
	}
	return dec
}

// ---- registry integration ----

type placementLease struct {
	id          uint64
	host        string
	jobID       string
	pipeline    string
	gpus        []int
	cpuMillis   int64
	memoryBytes int64
	diskBytes   int64
	acquiredAt  string
}

func parsePlacementTimestamp(s string) time.Time {
	if s == "" {
		return time.Time{}
	}
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return time.Time{}
	}
	return t
}

// placementHostsLocked snapshots the registry under its lock; callers must
// hold r.mu. Reserved resources and in-flight attempt counts come from the
// live lease map, not worker-reported estimates.
func (r *hostRegistry) placementHostsLocked() []PlacementHost {
	type reserved struct {
		cpu, mem, disk int64
		inFlight       int
	}
	res := map[string]reserved{}
	for _, l := range r.leases {
		cur := res[l.host]
		cur.cpu += l.cpuMillis
		cur.mem += l.memoryBytes
		cur.disk += l.diskBytes
		cur.inFlight++
		res[l.host] = cur
	}
	out := make([]PlacementHost, 0, len(r.hosts))
	for name, h := range r.hosts {
		drained := h.Drained
		if st, ok := r.drains[name]; ok && st != nil {
			drained = true
		}
		ph := PlacementHost{
			Name:                h.Name,
			Labels:              append([]string(nil), h.Labels...),
			Seen:                parsePlacementTimestamp(h.Seen),
			CacheEnabled:        h.CacheEnabled,
			CacheDigests:        append([]string(nil), h.CacheDigests...),
			CacheReportedAt:     parsePlacementTimestamp(h.CacheReportedAt),
			Health:              h.Health,
			HealthReportedAt:    parsePlacementTimestamp(h.HealthReportedAt),
			CPUCapacityMillis:   h.CPUCapacityMillis,
			MemoryCapacityBytes: h.MemoryCapacityBytes,
			DiskCapacityBytes:   h.DiskCapacityBytes,
			LinkBytesPerSec:     h.LinkBytesPerSec,
			MetricsReportedAt:   parsePlacementTimestamp(h.MetricsReportedAt),
			MaxInFlight:         h.MaxInFlight,
			WaitingOnHost:       h.WaitingOnHost,
			ReservedCPUMillis:   res[name].cpu,
			ReservedMemoryBytes: res[name].mem,
			ReservedDiskBytes:   res[name].disk,
			InFlight:            res[name].inFlight,
			Disabled:            h.Disabled,
			Drained:             drained,
		}
		if len(h.Gpus) > 0 {
			ph.Gpus = make([]GpuInfo, len(h.Gpus))
			copy(ph.Gpus, h.Gpus)
			busy := r.busy[name]
			for i := range ph.Gpus {
				ph.Gpus[i].Busy = busy[ph.Gpus[i].Index]
			}
		}
		out = append(out, ph)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// placementLocalDecision records the local_default decision for an
// unconstrained job without snapshotting the fleet (the request never
// reaches host scoring).
func (r *hostRegistry) placementLocalDecision(req PlacementRequest) PlacementDecision {
	if r == nil {
		return EvaluatePlacement(nil, req, time.Now(), PlacementPolicyForTTL(placementDefaultHeartbeatTTL))
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return EvaluatePlacement(nil, req, r.clock(), PlacementPolicyForTTL(r.ttl))
}

// placementDecision returns the pure decision for the current registry
// snapshot without reserving anything (the stable input for explain).
func (r *hostRegistry) placementDecision(req PlacementRequest) (PlacementDecision, time.Time) {
	return r.placementDecisionWith(req, PlacementPolicyForTTL(r.ttl), nil)
}

func (r *hostRegistry) placementDecisionWith(req PlacementRequest, policy PlacementPolicy, history []PlacementHistorySample) (PlacementDecision, time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	at := r.clock()
	hosts := r.placementHostsLocked()
	if len(history) > 0 {
		req.CapacityHistory = history
	}
	dec := EvaluatePlacement(hosts, req, at, policy)
	return dec, at
}

func (r *hostRegistry) placementLocalDecisionWith(req PlacementRequest, policy PlacementPolicy) PlacementDecision {
	if r == nil {
		return EvaluatePlacement(nil, req, time.Now(), policy)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return EvaluatePlacement(nil, req, r.clock(), policy)
}

// pickAndReserveScored evaluates the placement policy and, on a winner,
// reserves concrete GPU indices plus the job's resource/attempt lease. A
// pinned ineligible host or exhausted candidate set reserves nothing.
func (r *hostRegistry) pickAndReserveScored(req PlacementRequest) (execHost, []int, *placementLease, PlacementDecision, bool) {
	return r.pickAndReserveScoredWith(req, PlacementPolicyForTTL(r.ttl), nil)
}

func (r *hostRegistry) pickAndReserveScoredWith(req PlacementRequest, policy PlacementPolicy, history []PlacementHistorySample) (execHost, []int, *placementLease, PlacementDecision, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	at := r.clock()
	hosts := r.placementHostsLocked()
	if len(history) > 0 {
		req.CapacityHistory = history
	}
	dec := EvaluatePlacement(hosts, req, at, policy)
	if dec.Chosen == nil {
		return execHost{}, nil, nil, dec, false
	}
	name := dec.Chosen.Name
	h, ok := r.hosts[name]
	if !ok {
		return execHost{}, nil, nil, dec, false
	}
	want := req.GPURequest
	if want < 0 {
		want = 0
	}
	var free []int
	for _, hp := range hosts {
		if hp.Name != name {
			continue
		}
		for _, g := range hp.Gpus {
			if !g.Busy {
				free = append(free, g.Index)
			}
		}
		break
	}
	sort.Ints(free)
	if len(free) < want {
		return execHost{}, nil, nil, dec, false
	}
	got := append([]int(nil), free[:want]...)
	if len(got) > 0 {
		if r.busy[name] == nil {
			r.busy[name] = map[int]bool{}
		}
		for _, g := range got {
			r.busy[name][g] = true
		}
	}
	if r.leases == nil {
		r.leases = map[uint64]*placementLease{}
	}
	r.leaseSeq++
	lease := &placementLease{
		id:          r.leaseSeq,
		host:        name,
		jobID:       req.JobID,
		pipeline:    req.Pipeline,
		gpus:        got,
		cpuMillis:   maxInt64(req.CPURequestMillis, 0),
		memoryBytes: maxInt64(req.MemoryRequestBytes, 0),
		diskBytes:   maxInt64(req.DiskRequestBytes, 0),
		acquiredAt:  at.UTC().Format(time.RFC3339Nano),
	}
	r.leases[lease.id] = lease
	return cloneHost(h), got, lease, dec, true
}

// releasePlacementLease frees a scored placement exactly once. Repeated
// release calls are safe no-ops, so settle and cancel paths cannot double
// decrement load.
func (r *hostRegistry) releasePlacementLease(lease *placementLease) {
	if lease == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.leases[lease.id]; !ok {
		return
	}
	delete(r.leases, lease.id)
	if len(lease.gpus) > 0 {
		b := r.busy[lease.host]
		for _, g := range lease.gpus {
			delete(b, g)
		}
		if len(b) == 0 {
			delete(r.busy, lease.host)
		}
	}
}

// ---- daemon request/input helpers ----

// placementInputFiles resolves the job's materialized input views into
// distinct content digests and byte sizes for cache/transfer scoring. A
// resolution failure yields no score inputs, never an alternate placement
// path: input preparation reports the real error later.
func (d *daemon) placementInputFiles(pl pipelineRec, rec *jobRec) []PlacementInputFile {
	if d == nil || d.store == nil {
		return nil
	}
	mat, err := execution.Materialize(pl.Pipeline.Input, jobExecutionRequest(rec), d.store, d.store)
	if err != nil {
		return nil
	}
	byDigest := map[string]int64{}
	for _, view := range mat.Views {
		for _, e := range view {
			h, err := e.Hash(d.store)
			if err != nil || h == "" {
				continue
			}
			size := e.Size()
			if size > math.MaxInt64 {
				size = math.MaxInt64
			}
			s := int64(size)
			if prev, ok := byDigest[h]; !ok || s > prev {
				byDigest[h] = s
			}
		}
	}
	digests := make([]string, 0, len(byDigest))
	for dg := range byDigest {
		digests = append(digests, dg)
	}
	sort.Strings(digests)
	out := make([]PlacementInputFile, 0, len(digests))
	for _, dg := range digests {
		out = append(out, PlacementInputFile{Digest: dg, SizeBytes: byDigest[dg]})
	}
	return out
}

func parsePlacementByteSize(s string) int64 {
	s = strings.TrimSpace(strings.ToLower(s))
	if s == "" {
		return 0
	}
	i := 0
	for i < len(s) && ((s[i] >= '0' && s[i] <= '9') || s[i] == '.' || s[i] == '+' || s[i] == '-') {
		i++
	}
	if i == 0 {
		return 0
	}
	n, err := strconv.ParseFloat(strings.TrimSpace(s[:i]), 64)
	if err != nil || n <= 0 || math.IsNaN(n) || math.IsInf(n, 0) {
		return 0
	}
	unit := strings.TrimSpace(s[i:])
	unit = strings.TrimSuffix(unit, "ib")
	unit = strings.TrimSuffix(unit, "b")
	var mult float64
	switch unit {
	case "":
		mult = 1
	case "k":
		mult = 1 << 10
	case "m":
		mult = 1 << 20
	case "g":
		mult = 1 << 30
	case "t":
		mult = 1 << 40
	default:
		return 0
	}
	v := n * mult
	if v >= float64(math.MaxInt64) {
		return math.MaxInt64
	}
	return int64(math.Round(v))
}

// placementRequestForJob projects the pipeline/job placement inputs onto
// the scoring request. Explicit job overrides are layered in by callers
// that have them; legacy pipeline placement and GPU requests remain the
// routing conditions.
func placementRequestForJob(pl pipelineRec, rec *jobRec, wantGPU int) PlacementRequest {
	req := PlacementRequest{
		Pipeline:   pl.Pipeline.Name,
		GPURequest: maxInt(wantGPU, 0),
	}
	if rec != nil {
		req.JobID = rec.ID
		if rec.Pipeline != "" {
			req.Pipeline = rec.Pipeline
		}
	}
	if pl.Pipeline.Placement != "" {
		req.RequiredLabels = []string{pl.Pipeline.Placement}
	}
	if tr := pl.Pipeline.Transform; tr != nil && tr.ResourceRequests != nil {
		rr := tr.ResourceRequests
		if rr.CPU > 0 {
			req.CPURequestMillis = int64(math.Round(rr.CPU * 1000))
		}
		req.MemoryRequestBytes = parsePlacementByteSize(rr.Memory)
		req.DiskRequestBytes = parsePlacementByteSize(rr.Disk)
	}
	return req
}

// ---- small numeric helpers ----

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func maxInt64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}
