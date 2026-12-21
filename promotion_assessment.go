package main

// Promotion consumer integration for immutable revision assessments.
//
// Producer eligibility is decided by the revision assessment: a persisted
// terminal assessment is loaded and strictly decoded, and legacy records
// without one receive a read-only assessment derived from the promotion
// evidence snapshot. The assessment classifier remains the single decision
// source for C1/C2/C5 eligibility; destination policy and explicit override
// authorization stay in internal/promotion policy resolution.

import (
	"errors"
	"os"
	"sort"

	"sandman/client"
	"sandman/internal/assessment"
	"sandman/internal/quality"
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
// for a producer job when one exists. It fails closed with a blocking reason
// when the persisted record is unreadable, tampered, or bound to a different
// subject; a missing record returns (nil, "", "") so the caller can derive a
// legacy read-only view.
func (d *daemon) loadPromotionProducerAssessment(pj *client.PromotionProducerJob) (*assessment.Assessment, string, string) {
	if d == nil || pj == nil || pj.JobID == "" {
		return nil, "", ""
	}
	a, _, err := d.loadRevisionAssessment(pj.JobID)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, "", ""
		}
		return nil, "", promotionReasonAssessmentUnavailable
	}
	if a.Subject.JobID != pj.JobID {
		return nil, "", promotionReasonAssessmentSubjectMismatch
	}
	if pj.OutputCommit != "" && a.Subject.OutputCommit != pj.OutputCommit {
		return nil, "", promotionReasonAssessmentSubjectMismatch
	}
	if pj.Pipeline != "" && a.Subject.Pipeline != "" && a.Subject.Pipeline != pj.Pipeline {
		return nil, "", promotionReasonAssessmentSubjectMismatch
	}
	if pj.PipelineVersion != 0 && a.Subject.PipelineVersion != 0 && a.Subject.PipelineVersion != pj.PipelineVersion {
		return nil, "", promotionReasonAssessmentSubjectMismatch
	}
	return a, promotionAssessmentPersisted, ""
}

// legacyPromotionAssessment derives the read-only assessment equivalent of a
// terminal producer record that predates persisted assessments. It uses only
// the evidence already verified for promotion (execution state, partial
// output, manifest availability, quality evidence state/contract) and the
// same classifier rules as persisted assessments, without inventing gaps for
// evidence promotion does not require (for example archived pipeline plans).
func legacyPromotionAssessment(pj *client.PromotionProducerJob, qualityState, summaryState string) *assessment.Assessment {
	if pj == nil {
		return nil
	}
	outcome := assessment.OutcomeSuccess
	if pj.State != stateSuccess {
		outcome = assessment.OutcomeFailure
	}
	if pj.PartialOutput {
		outcome = assessment.OutcomePartial
	}
	qualityDeclared := summaryState != "" || pj.QualityContract != nil
	qualityRequired := summaryState != "" || (pj.QualityContract != nil && pj.QualityContract.Required)
	evidenceState := legacyAssessmentQualityState(qualityState)
	summaryRejected := summaryState == client.QualityStateFailed ||
		summaryState == client.QualityStateQuarantined ||
		summaryState == client.QualityStateQuarantineFailed
	if summaryRejected {
		// A rejected job summary is authoritative quality-rejection evidence
		// even when the report itself is missing/unreadable (C1/C2 parity).
		if evidenceState != assessment.QualityFailed && evidenceState != assessment.QualityUnavailable &&
			evidenceState != assessment.QualityWrongRevision && evidenceState != assessment.QualityMismatchedHash {
			evidenceState = assessment.QualityFailed
		}
	}
	q := assessment.Quality{
		Declared:      qualityDeclared,
		Required:      qualityRequired,
		EvidenceState: evidenceState,
		FailedChecks:  []string{},
	}
	if pj.QualityContract != nil {
		q.PolicyHash = assessmentOptString(pj.QualityContract.PolicyHash)
		q.ReportHash = assessmentOptString(pj.QualityContract.ReportHash)
	}
	if summaryState != "" {
		q.State = assessmentOptString(summaryState)
		if summaryRejected {
			q.State = assessmentOptString(client.QualityStateFailed)
		}
	}

	gaps := []assessment.Gap{}
	if !pj.ManifestAvailable {
		gaps = append(gaps, assessmentGap(assessment.ReasonManifestMissing, "manifest", "producing job manifest is unavailable"))
	}
	if summaryRejected {
		// Preserve the underlying evidence taxonomy alongside the rejection.
		switch qualityState {
		case quality.OutcomeUnavailable:
			gaps = append(gaps, assessmentGap(assessment.ReasonQualityEvidenceUnavailable, "quality", "required quality evidence is unavailable"))
		case quality.OutcomeWrongRevision:
			gaps = append(gaps, assessmentGap(assessment.ReasonQualityWrongRevision, "quality", "quality evidence belongs to a different revision or execution identity"))
		case quality.OutcomeMismatchedHash:
			gaps = append(gaps, assessmentGap(assessment.ReasonQualityMismatchedHash, "quality", "quality evidence integrity mismatch"))
		}
		q.EvidenceState = assessment.QualityFailed
	} else {
		switch qualityState {
		case quality.OutcomeUnavailable:
			gaps = append(gaps, assessmentGap(assessment.ReasonQualityEvidenceUnavailable, "quality", "required quality evidence is unavailable"))
		case quality.OutcomeWrongRevision:
			gaps = append(gaps, assessmentGap(assessment.ReasonQualityWrongRevision, "quality", "quality evidence belongs to a different revision or execution identity"))
		case quality.OutcomeMismatchedHash:
			gaps = append(gaps, assessmentGap(assessment.ReasonQualityMismatchedHash, "quality", "quality evidence integrity mismatch"))
		}
	}

	pubOutcome := "published"
	var lifecycle *string
	if pj.OutputCommit != "" {
		lifecycle = assessmentOptString(assessment.LifecycleFinished)
	} else {
		pubOutcome = "not_applicable"
	}
	subjectRepo := pj.Pipeline
	if subjectRepo == "" {
		subjectRepo = "unknown"
	}
	pipelineVersion := pj.PipelineVersion
	if pipelineVersion < 1 {
		pipelineVersion = 1
	}
	a := assessment.Assessment{
		SchemaVersion: assessment.SchemaVersion,
		RulesVersion:  assessment.RulesVersion,
		Subject: assessment.Subject{
			Repo:                 subjectRepo,
			Pipeline:             pj.Pipeline,
			PipelineVersion:      pipelineVersion,
			SpecCommit:           pj.SpecCommit,
			JobID:                pj.JobID,
			OutputCommit:         pj.OutputCommit,
			ExecutionPlanHash:    pj.ExecutionPlanHash,
			ExecutionIdentityKey: pj.ExecutionIdentityKey,
			ManifestID:           pj.ManifestID,
		},
		Execution: assessment.Execution{
			State:   pj.State,
			Outcome: outcome,
		},
		Datums: assessment.Datums{
			Total:         pj.Datums.Total,
			Processed:     pj.Datums.Processed,
			Recovered:     pj.Datums.Recovered,
			Failed:        pj.Datums.Failed,
			Skipped:       pj.Datums.Skipped,
			PartialOutput: pj.PartialOutput,
		},
		Quality: q,
		PublicationPolicy: assessment.PublicationPolicy{
			RequireValidEvidence: true,
			QualityRequired:      qualityRequired,
			PartialOutputPolicy:  "none",
		},
		Publication: assessment.Publication{
			Outcome:               pubOutcome,
			OutputCommitLifecycle: lifecycle,
		},
		Evidence: assessment.Evidence{
			Complete: len(gaps) == 0,
			Gaps:     gaps,
			Digests: assessment.Digests{
				Manifest:        assessmentOptString(pj.ManifestID),
				ExecutionPlan:   assessmentOptString(pj.ExecutionPlanHash),
				Commit:          assessmentOptString(pj.OutputCommit),
				QualityReport:   q.ReportHash,
				QualityContract: assessmentPtrJSONDigest(pj.QualityContract),
			},
		},
	}
	a.SetClassificationHints(false, false, false)
	assessment.Classify(&a)
	a.Normalize()
	sort.Slice(a.Evidence.Gaps, func(i, j int) bool {
		if a.Evidence.Gaps[i].Code != a.Evidence.Gaps[j].Code {
			return a.Evidence.Gaps[i].Code < a.Evidence.Gaps[j].Code
		}
		if a.Evidence.Gaps[i].Source != a.Evidence.Gaps[j].Source {
			return a.Evidence.Gaps[i].Source < a.Evidence.Gaps[j].Source
		}
		return a.Evidence.Gaps[i].Message < a.Evidence.Gaps[j].Message
	})
	return &a
}

func legacyAssessmentQualityState(state string) string {
	switch state {
	case quality.OutcomeAbsentPolicy:
		return assessment.QualityAbsentPolicy
	case quality.OutcomePassed:
		return assessment.QualityPassed
	case quality.OutcomeFailed:
		return assessment.QualityFailed
	case quality.OutcomeWrongRevision:
		return assessment.QualityWrongRevision
	case quality.OutcomeMismatchedHash:
		return assessment.QualityMismatchedHash
	default:
		return assessment.QualityUnavailable
	}
}

func assessmentPtrJSONDigest(v any) *string {
	if v == nil {
		return nil
	}
	if h := assessmentDigestJSON(v); h != "" {
		return &h
	}
	return nil
}
