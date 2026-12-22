package assessment

// Conservative multi-producer assessment aggregation.
//
// A revision can be produced by more than one job. Both the reverse
// provenance index and the inspect/explain assessment surface must rank the
// per-producer classifications identically; this helper is the single
// authoritative precedence table. It follows the documented classification
// precedence from most severe to least severe:
//
//	unverified -> quality_rejected -> execution_failed -> no_output ->
//	not_published -> production_ready
//
// Unknown classifications fail closed as unverified.

// ProducerAggregateInput is the minimal per-producer decision projection
// needed to aggregate a revision's assessment. Consumers that carry richer
// producer records project them into this shape.
type ProducerAggregateInput struct {
	Classification     string
	Available          bool
	ProductionEligible bool
	Persisted          bool
}

// ProducerAggregate is the conservative aggregate assessment decision for one
// revision. Origin and reason projection remain consumer concerns; the
// classification and eligibility decision is authoritative here.
type ProducerAggregate struct {
	Classification     string
	ProductionEligible bool
	AllAvailable       bool
	AnyAvailable       bool
	AllPersisted       bool
}

var classificationPrecedence = map[string]int{
	ClassificationUnverified:      0,
	ClassificationQualityRejected: 1,
	ClassificationExecutionFailed: 2,
	ClassificationNoOutput:        3,
	ClassificationNotPublished:    4,
	ClassificationProductionReady: 5,
}

// ClassificationRank returns the severity rank of a classification code. A
// lower rank is more severe. Unknown or empty classifications rank as
// unverified.
func ClassificationRank(classification string) (string, int) {
	if rank, ok := classificationPrecedence[classification]; ok {
		return classification, rank
	}
	return ClassificationUnverified, classificationPrecedence[ClassificationUnverified]
}

// AggregateProducers computes the conservative classification and eligibility
// for a non-empty set of producers. Each producer is eligible only when its
// assessment is available, production-eligible, and production_ready; the
// revision is eligible only when every producer is. An empty producer set
// fails closed as unverified and ineligible.
func AggregateProducers(producers []ProducerAggregateInput) ProducerAggregate {
	out := ProducerAggregate{
		Classification:     ClassificationUnverified,
		ProductionEligible: false,
		AllAvailable:       len(producers) > 0,
		AnyAvailable:       false,
		AllPersisted:       len(producers) > 0,
	}
	if len(producers) == 0 {
		return out
	}
	out.ProductionEligible = true
	bestRank := classificationPrecedence[ClassificationUnverified]
	bestSet := false
	for _, p := range producers {
		cls, rank := ClassificationRank(p.Classification)
		if !bestSet || rank < bestRank {
			bestRank = rank
			out.Classification = cls
			bestSet = true
		}
		if !p.Available {
			out.AllAvailable = false
		} else {
			out.AnyAvailable = true
		}
		if !p.Persisted {
			out.AllPersisted = false
		}
		if !p.Available || !p.ProductionEligible || cls != ClassificationProductionReady {
			out.ProductionEligible = false
		}
	}
	return out
}
