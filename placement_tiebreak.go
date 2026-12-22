package main

// Deterministic placement tie-breaking and explain value projection.
//
// Ordering is fixed: total score, cache points/bytes, effective transfer time,
// load ratio, queue delay, history duration, health rank, soft affinity ratio,
// free GPUs (for GPU requests), prediction presence/lower ratio, locality
// match, and finally worker name. Each step maps to an observable decidedBy
// and explain tie-break value string.

import (
	"math/big"
)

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
