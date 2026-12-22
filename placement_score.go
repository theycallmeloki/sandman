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
	"math"
	"math/big"
	"sort"
	"strconv"
	"strings"
	"time"

	"sandman/client"
	"sandman/internal/execution"
)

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
		if policy.Version == PlacementPolicyVersionV2 {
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
			waitingReason = placementHostPinNotRegisteredReason(pin)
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
			waitingReason = placementHostPinIneligibleReason(pin, reasonCode, detail)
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
