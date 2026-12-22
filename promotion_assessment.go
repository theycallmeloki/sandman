package main

// Promotion consumer integration for immutable revision assessments.
//
// Producer eligibility is decided by the revision assessment: a persisted
// terminal assessment is loaded and strictly decoded, and legacy records
// without one receive a read-only assessment derived from the promotion
// evidence snapshot. The assessment classifier remains the single decision
// source for C1/C2/C5 eligibility; destination policy and explicit override
// authorization stay in internal/promotion policy resolution.
//
// Legacy derivation policy is explicit: promotion calls
// promotion.DeriveLegacyAssessment with only the evidence promotion already
// verified. Provenance and inspect/explain surfaces keep the full legacy
// derivation (buildRevisionAssessment); tests pin both adapters.

import (
	"sandman/client"
	"sandman/internal/assessment"
	"sandman/internal/promotion"
)

const (
	promotionAssessmentPersisted = "persisted"
	promotionAssessmentLegacy    = "legacy_derived"
)

// promotionAssessmentLoadError is a stable blocking reason when a persisted
// assessment exists but cannot be trusted for this producer.
const (
	promotionReasonAssessmentUnavailable     = "assessment_unavailable"
	promotionReasonAssessmentSubjectMismatch = "assessment_subject_mismatch"
)

func promotionAssessmentStateSupported(state string) bool {
	switch state {
	case stateSuccess, stateFailure, stateKilled, stateSkipped:
		return true
	}
	return false
}

// loadPromotionProducerAssessment returns a persisted immutable assessment
// for a producer job when one exists. It routes through the daemon's single
// acquisition/binding boundary, failing closed with a blocking reason when
// the persisted record is unreadable, tampered, referenced-but-missing, or
// bound to a different subject; an absent record returns (nil, "", "") so the
// caller can derive the documented promotion legacy view.
func (d *daemon) loadPromotionProducerAssessment(pj *client.PromotionProducerJob, jobRec *jobRec) (*assessment.Assessment, string, string) {
	if d == nil || pj == nil || pj.JobID == "" {
		return nil, "", ""
	}
	subject := producerAssessmentSubject{
		JobID:           pj.JobID,
		OutputCommit:    pj.OutputCommit,
		Pipeline:        pj.Pipeline,
		PipelineVersion: pj.PipelineVersion,
	}
	if jobRec != nil && jobRec.ID == pj.JobID {
		subject.AssessmentID = jobRec.AssessmentID
		subject.AssessmentHash = jobRec.AssessmentHash
	}
	acq := d.acquireRevisionAssessment(subject)
	switch acq.Status {
	case revisionAssessmentLoaded:
		return acq.Assessment, promotionAssessmentPersisted, ""
	case revisionAssessmentMissing:
		return nil, "", ""
	case revisionAssessmentSubjectMismatch:
		return nil, "", promotionReasonAssessmentSubjectMismatch
	default:
		return nil, "", promotionReasonAssessmentUnavailable
	}
}

// legacyPromotionAssessment projects the client producer snapshot into the
// structured promotion legacy-derivation input and invokes the authoritative
// component. It is a thin documented adapter, not a second rule set.
func legacyPromotionAssessment(pj *client.PromotionProducerJob, qualityState, summaryState string) *assessment.Assessment {
	if pj == nil {
		return nil
	}
	return promotion.DeriveLegacyAssessment(promotion.LegacyAssessmentInput{
		JobID:                pj.JobID,
		Pipeline:             pj.Pipeline,
		PipelineVersion:      pj.PipelineVersion,
		SpecCommit:           pj.SpecCommit,
		ExecutionPlanHash:    pj.ExecutionPlanHash,
		ExecutionIdentityKey: pj.ExecutionIdentityKey,
		ManifestID:           pj.ManifestID,
		State:                pj.State,
		OutputCommit:         pj.OutputCommit,
		PartialOutput:        pj.PartialOutput,
		Datums:               pj.Datums,
		ManifestAvailable:    pj.ManifestAvailable,
		QualityState:         qualityState,
		QualitySummaryState:  summaryState,
		QualityContract:      pj.QualityContract,
	})
}
