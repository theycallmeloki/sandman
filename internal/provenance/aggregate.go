package provenance

import "sandman/internal/assessment"

// ProducerAggregation is the pure revision-level assessment aggregation over
// a revision's producers. Classification and eligibility precedence come from
// internal/assessment; origin, ids, hashes, and reasons are projected here
// without reading any durable record.
type ProducerAggregation struct {
	Classification     string
	ProductionEligible bool
	AssessmentOrigin   string
	AssessmentIDs      []string
	AssessmentHashes   []string
	Reasons            []Reason
}

// AggregateProducers computes the revision-level classification, eligibility,
// assessment origin, sorted unique assessment ids/hashes, and ordered reasons
// for producers. Reasons preserve producer order; an unavailable producer
// contributes an explicit assessment_unavailable reason rather than being
// omitted. Every returned slice is non-nil. Input is not mutated.
func AggregateProducers(producers []Producer) ProducerAggregation {
	inputs := make([]assessment.ProducerAggregateInput, 0, len(producers))
	for _, p := range producers {
		inputs = append(inputs, assessment.ProducerAggregateInput{
			Classification:     p.Assessment.Classification,
			Available:          p.Assessment.Available,
			ProductionEligible: p.Assessment.ProductionEligible,
			Persisted:          p.Assessment.Origin == OriginPersisted,
		})
	}
	agg := assessment.AggregateProducers(inputs)
	origin := OriginAbsent
	switch {
	case agg.AllPersisted:
		origin = OriginPersisted
	case agg.AnyAvailable:
		origin = OriginLegacyDerived
	}
	ids := []string{}
	hashes := []string{}
	reasons := []Reason{}
	for _, p := range producers {
		if p.Assessment.ID != "" {
			ids = append(ids, p.Assessment.ID)
		}
		if p.Assessment.AssessmentHash != "" {
			hashes = append(hashes, p.Assessment.AssessmentHash)
		}
		if p.Assessment.Available {
			reasons = append(reasons, p.Assessment.Reasons...)
		} else {
			reasons = append(reasons, Reason{
				Code:    GapAssessmentUnavailable,
				Message: "producer assessment is unavailable",
			})
		}
	}
	return ProducerAggregation{
		Classification:     agg.Classification,
		ProductionEligible: agg.ProductionEligible,
		AssessmentOrigin:   origin,
		AssessmentIDs:      uniqueSortedStrings(ids),
		AssessmentHashes:   uniqueSortedStrings(hashes),
		Reasons:            reasons,
	}
}
