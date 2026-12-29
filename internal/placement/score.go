// Package placement scores candidate workers using frozen host and workload snapshots.
package placement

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
// `explain` can render the same snapshot the scheduler used.

import (
	"math/big"
	"sort"
	"strings"
	"time"

	"sandman/client"
)

// ---- evaluation ----

type placementEval struct {
	analysis          placementHostAnalysis
	factors           Factors
	freshness         Freshness
	constraints       []ConstraintResult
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

// Evaluate runs the full two-phase decision against an explicit
// host snapshot at a frozen time. It performs no I/O and no clock reads.
func Evaluate(hosts []Host, req Request, at time.Time, policy Policy) Decision {
	policy = normalizePolicy(policy)
	n := placementNormalizeRequest(req)
	dec := Decision{
		SchemaVersion:        SchemaVersionV1,
		ScoringPolicyVersion: policy.Version,
		EvaluatedAt:          at.UTC().Format(time.RFC3339Nano),
		Mode:                 "unplaceable",
		JobID:                req.JobID,
		Pipeline:             req.Pipeline,
		Overrides:            []Override{},
		Weights:              policy.Weights,
		Candidates:           []Candidate{},
		RejectedCandidates:   []RejectedCandidate{},
		Constraints: Constraints{
			RequiredLabels:     n.requiredLabels,
			GPURequest:         max(req.GPURequest, 0),
			CPURequestMillis:   max(req.CPURequestMillis, 0),
			MemoryRequestBytes: max(req.MemoryRequestBytes, 0),
			DiskRequestBytes:   max(req.DiskRequestBytes, 0),
			RequiredAffinity:   n.hardTerms,
			SoftAffinity:       n.softTerms,
			RequireCapacity:    req.RequireCapacity,
		},
	}
	if placementIsLocalDefault(&n) {
		dec.Mode = "local_default"
		return dec
	}

	sortedHosts := append([]Host(nil), hosts...)
	sort.Slice(sortedHosts, func(i, j int) bool { return sortedHosts[i].Name < sortedHosts[j].Name })

	var adminOverrides []Override
	strictReason := ""
	strictLocalityReason := ""
	rejectedByName := map[string]RejectedCandidate{}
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
				adminOverrides = append(adminOverrides, Override{Source: "admin", Type: "disable", Value: h.Name, Applied: true, Reason: "administrative disable"})
			}
			if h.Drained {
				failures = append(failures, placementFailure{Name: "admin_drained", Detail: "administrative drain", Observed: h.Name, Requested: "schedulable", Source: "admin"})
				adminOverrides = append(adminOverrides, Override{Source: "admin", Type: "drain", Value: h.Name, Applied: true, Reason: "administrative drain"})
			}
			rejectedByName[h.Name] = placementRejectedFromFailures(h.Name, failures)
			continue
		}
		failures := checkPlacementHard(&a, &n, policy)
		if len(failures) > 0 {
			rejectedByName[h.Name] = placementRejectedFromFailures(h.Name, failures)
			continue
		}
		if policy.Version == PolicyVersionV3 && policy.LocalityEnabled && policy.LocalityMode == client.CapacityLocalityStrict {
			if lf := placementLocalityStrictFailures(&a, &n, policy, at); len(lf) > 0 {
				rejectedByName[h.Name] = placementRejectedFromFailures(h.Name, lf)
				if strictLocalityReason == "" {
					strictLocalityReason = placementLocalityStrictRefusalReason(lf[0].Name, lf[0].Detail)
				}
				continue
			}
		}

		historyMicros, historySource, historySamples := placementHistoryFor(h.Name, n.req.History, at, policy)
		loadFactor, loadFrac := buildPlacementLoadFactor(&a, n.req, policy)
		var predFactor *client.PlacementPredictionFactor
		var predRatio *big.Rat
		predStatus := ""
		if policy.Version == PolicyVersionV2 {
			var rejectCode string
			predFactor, predRatio, predStatus, rejectCode = buildPlacementPredictionFactor(h, &a, loadFactor, n.req, historyMicros, at, policy)
			if policy.PredictionMode == client.CapacityPredictionStrict && predStatus != "known" {
				name := rejectCode
				if name == "" {
					name = "prediction_unknown"
				}
				if strictReason == "" {
					strictReason = placementPredictionStrictRefusalReason(name, predFactor.Reason)
				}
				rejectedByName[h.Name] = placementRejectedFromFailures(h.Name, []placementFailure{{Name: name, Detail: predFactor.Reason}})
				continue
			}
		}
		cacheFactor := buildPlacementCacheFactor(&a, n.inputs, n.inputBytes, policy)
		transferFactor, transferFrac := buildPlacementTransferFactor(&a, &n, cacheFactor.CachedBytes, policy)
		var localityPlan *LocalityPlan
		localityMatch := false
		localityZone := ""
		var localityTime *big.Rat
		if policy.Version == PolicyVersionV3 && policy.LocalityEnabled {
			var plan LocalityPlan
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
		historyFactor := HistoryFactor{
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
			factors: Factors{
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
	var hostPinOverride *Override
	if pin != "" {
		registered := false
		for _, h := range sortedHosts {
			if h.Name == pin {
				registered = true
				break
			}
		}
		if !registered {
			waitingReason = placementHostPinNotRegisteredReason(pin)
			hostPinOverride = &Override{Source: "job", Type: "host", Value: pin, Applied: false, Reason: waitingReason}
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
			hostPinOverride = &Override{Source: "job", Type: "host", Value: pin, Applied: true, Reason: "strict host pin selected"}
		} else {
			reasonCode := "ineligible"
			detail := ""
			if rej, ok := rejectedByName[pin]; ok {
				if rej.FailedConstraint != "" {
					reasonCode = rej.FailedConstraint
				}
				detail = rej.Detail
			}
			waitingReason = placementHostPinIneligibleReason(pin, reasonCode, detail)
			hostPinOverride = &Override{Source: "job", Type: "host", Value: pin, Applied: false, Reason: waitingReason}
			for _, e := range evals {
				e.overriddenBy = "explicit_host_override:host=" + pin
			}
		}
	}

	var tieBreak TieBreak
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
					tieBreak = TieBreak{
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
	candidates := make([]Candidate, 0, len(sortedHosts))
	var chosen *Candidate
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
			cand := Candidate{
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

	rejected := make([]RejectedCandidate, 0, len(rejectedByName))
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

	overrides := make([]Override, 0, len(adminOverrides)+4)
	overrides = append(overrides, adminOverrides...)
	if hostPinOverride != nil {
		overrides = append(overrides, *hostPinOverride)
	}
	if len(n.requireLabels) > 0 {
		overrides = append(overrides, Override{
			Source: "job", Type: "requireLabels", Value: strings.Join(n.requireLabels, ","),
			Applied: true, Reason: "additive required labels enforced",
		})
	}
	if len(n.avoidList) > 0 {
		overrides = append(overrides, Override{
			Source: "job", Type: "avoidHosts", Value: strings.Join(n.avoidList, ","),
			Applied: true, Reason: "hard host exclusions enforced",
		})
	}
	if req.RequireCapacity {
		overrides = append(overrides, Override{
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
