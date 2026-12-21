package promotion

import (
	"sort"

	"sandman/internal/assessment"
)

// AssessmentEligibility is the promotion-consumer projection of one immutable
// revision assessment. It preserves the stable promotion producer reason
// vocabulary (C1/C2) while the assessment remains the authoritative decision
// source.
type AssessmentEligibility struct {
	Eligible        bool
	Classification  string
	Status          string
	QualityState    string
	BlockingReasons []string
}

// EvaluateAssessment projects an assessment's classification, eligibility,
// reasons, and quality evidence state into the promotion producer/validation
// vocabulary. A nil assessment fails closed as unavailable.
func EvaluateAssessment(a *assessment.Assessment) AssessmentEligibility {
	if a == nil {
		return AssessmentEligibility{
			Status:          OutcomeUnavailable,
			BlockingReasons: []string{"assessment_unavailable"},
		}
	}
	out := AssessmentEligibility{
		Eligible:        a.ProductionEligible,
		Classification:  a.Classification,
		QualityState:    promotionQualityState(a.Quality.EvidenceState),
		BlockingReasons: []string{},
	}
	seen := map[string]bool{}
	for _, r := range a.Reasons {
		if !r.Blocking {
			continue
		}
		code := promotionReasonCode(r.Code)
		if code == "" || seen[code] {
			continue
		}
		seen[code] = true
		out.BlockingReasons = append(out.BlockingReasons, code)
	}
	sort.Strings(out.BlockingReasons)
	if !out.Eligible && len(out.BlockingReasons) == 0 {
		out.BlockingReasons = append(out.BlockingReasons, "assessment_unverified")
	}
	out.Status = eligibilityStatus(a, out.BlockingReasons)
	return out
}

func promotionReasonCode(code string) string {
	switch code {
	case assessment.ReasonProducerFailed:
		return "producer_failed"
	case assessment.ReasonProducerKilled:
		return "producer_killed"
	case assessment.ReasonProducerSkipped:
		return "producer_skipped"
	case assessment.ReasonPartialOutput:
		return "partial_output"
	case assessment.ReasonQualityRejected:
		return "quality_rejected"
	case assessment.ReasonQualityEvidenceUnavailable:
		return "quality_evidence_unavailable"
	case assessment.ReasonQualityWrongRevision:
		return "quality_evidence_wrong_revision"
	case assessment.ReasonQualityMismatchedHash:
		return "quality_evidence_mismatched_hash"
	case assessment.ReasonManifestMissing:
		return "manifest_missing"
	case "":
		return ""
	default:
		// Additional assessment evidence/classification codes (for example
		// not_published or output_commit_unfinished) remain stable blocking
		// reasons for the promotion consumer.
		return code
	}
}

func promotionQualityState(evidenceState string) string {
	switch evidenceState {
	case assessment.QualityPassed:
		return OutcomePassed
	case assessment.QualityFailed:
		return OutcomeFailed
	case assessment.QualityUnavailable:
		return OutcomeUnavailable
	case assessment.QualityWrongRevision:
		return OutcomeWrongRevision
	case assessment.QualityMismatchedHash:
		return OutcomeMismatchedHash
	case assessment.QualityAbsentPolicy:
		return OutcomeAbsentPolicy
	default:
		return OutcomeUnavailable
	}
}

func eligibilityStatus(a *assessment.Assessment, reasons []string) string {
	if len(reasons) == 0 && a.ProductionEligible {
		return OutcomePassed
	}
	switch a.Classification {
	case assessment.ClassificationQualityRejected, assessment.ClassificationExecutionFailed:
		return OutcomeFailed
	}
	for _, r := range reasons {
		switch r {
		case "producer_failed", "producer_killed", "producer_skipped", "partial_output",
			"quality_rejected", "not_published", "output_commit_unfinished",
			"output_commit_unpublished", "no_output_commit", "zero_datum_empty":
			return OutcomeFailed
		}
	}
	if a.Classification == assessment.ClassificationNoOutput {
		return OutcomeFailed
	}
	return OutcomeUnavailable
}
