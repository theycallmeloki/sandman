package main

// Read-only revision-assessment summaries for job inspection, explain, and
// promotion producer evidence. Persisted assessments are loaded and bound to
// the producer job; terminal records without one receive the same read-only
// legacy derivation used by the reverse provenance index, and absent or
// untrustworthy records surface explicit unavailable summaries.

import (
	"sort"

	"sandman/client"
	"sandman/internal/assessment"
	"sandman/internal/revision"
	"sandman/internal/store"
)

const (
	assessmentSurfaceUnavailable            = "assessment_unavailable"
	assessmentSurfaceSubjectMismatch        = "assessment_subject_mismatch"
	assessmentSurfaceExternalUnassessed     = "external_unassessed"
	assessmentSurfaceClassificationExternal = "external"
)

func assessmentUnavailableSummary(code, message string) *client.AssessmentSummary {
	return revision.UnavailableSummary(code, message)
}

func assessmentSummaryFromDocument(a *assessment.Assessment, origin string, persisted bool) *client.AssessmentSummary {
	if a == nil {
		return assessmentUnavailableSummary(assessmentSurfaceUnavailable, "revision assessment is unavailable")
	}
	s := &client.AssessmentSummary{
		Available:          true,
		Origin:             origin,
		Persisted:          persisted,
		RulesVersion:       a.RulesVersion,
		Classification:     a.Classification,
		ProductionEligible: a.ProductionEligible,
		Reasons:            make([]client.AssessmentReason, 0, len(a.Reasons)),
		Warnings:           make([]client.AssessmentWarning, 0, len(a.Warnings)),
	}
	if persisted {
		s.ID = a.ID
		s.AssessmentHash = a.AssessmentHash
	}
	for _, r := range a.Reasons {
		s.Reasons = append(s.Reasons, client.AssessmentReason{
			Code:     r.Code,
			Blocking: r.Blocking,
			Message:  r.Message,
		})
	}
	for _, w := range a.Warnings {
		s.Warnings = append(s.Warnings, client.AssessmentWarning{
			Code:    w.Code,
			Message: w.Message,
		})
	}
	return s
}

func (d *daemon) assessmentSummaryForJobRec(rec *jobRec) *client.AssessmentSummary {
	if rec == nil || !terminalJobState(rec.State) {
		return nil
	}
	acq := d.acquireRevisionAssessment(producerAssessmentSubject{
		JobID:           rec.ID,
		OutputCommit:    rec.OutputCommit,
		Pipeline:        rec.Pipeline,
		PipelineVersion: rec.Version,
		AssessmentID:    rec.AssessmentID,
		AssessmentHash:  rec.AssessmentHash,
	})
	switch acq.Status {
	case revisionAssessmentLoaded:
		return assessmentSummaryFromDocument(acq.Assessment, client.AssessmentOriginPersisted, true)
	case revisionAssessmentMissing:
		cp := cloneJobForProjection(*rec)
		built, berr := d.buildRevisionAssessment(&cp)
		if berr != nil {
			return assessmentUnavailableSummary(assessmentSurfaceUnavailable,
				"legacy assessment derivation failed")
		}
		return assessmentSummaryFromDocument(&built, client.AssessmentOriginLegacyDerived, false)
	case revisionAssessmentReferencedMissing:
		return assessmentUnavailableSummary(assessmentSurfaceUnavailable,
			"assessment referenced by the job record is missing")
	case revisionAssessmentSubjectMismatch:
		return assessmentUnavailableSummary(assessmentSurfaceSubjectMismatch,
			"persisted assessment does not match the producer job evidence")
	default:
		return assessmentUnavailableSummary(assessmentSurfaceUnavailable,
			"persisted assessment is unreadable or invalid")
	}
}

func assessmentSummaryExternal() *client.AssessmentSummary {
	return &client.AssessmentSummary{
		Available:          false,
		Origin:             client.AssessmentOriginExternal,
		Persisted:          false,
		RulesVersion:       assessment.RulesVersion,
		Classification:     assessmentSurfaceClassificationExternal,
		ProductionEligible: false,
		Reasons: []client.AssessmentReason{{
			Code:     assessmentSurfaceExternalUnassessed,
			Blocking: true,
			Message:  "no producing job is associated with this revision",
		}},
		Warnings: []client.AssessmentWarning{},
	}
}

// explainCommitAssessment builds the read-only revision-assessment summary
// for a commit. When a managed output revision's producer job record is
// deleted, the persisted assessment (when present) or durable producer
// disposition keeps the revision classified fail-closed rather than
// reclassifying it as external/manual.
func (d *daemon) explainCommitAssessment(cm *store.CommitRec, commitID string, recs []jobRec, disp *client.DispositionSummary) *client.AssessmentSummary {
	producers := make([]jobRec, 0)
	for i := range recs {
		if recs[i].OutputCommit == commitID {
			producers = append(producers, recs[i])
		}
	}
	if len(producers) == 0 {
		return d.assessmentSummaryNoProducerJob(cm, commitID, disp)
	}
	sort.Slice(producers, func(i, j int) bool {
		if producers[i].ID != producers[j].ID {
			return producers[i].ID < producers[j].ID
		}
		return producers[i].Pipeline < producers[j].Pipeline
	})
	if len(producers) == 1 {
		s := d.assessmentSummaryForJobRec(&producers[0])
		if s == nil {
			return assessmentUnavailableSummary(assessmentSurfaceUnavailable,
				"producer job is not terminal; assessment is unavailable")
		}
		return s
	}
	summaries := make([]*client.AssessmentSummary, 0, len(producers))
	for i := range producers {
		s := d.assessmentSummaryForJobRec(&producers[i])
		if s == nil {
			s = assessmentUnavailableSummary(assessmentSurfaceUnavailable,
				"producer job is not terminal; assessment is unavailable")
		}
		summaries = append(summaries, s)
	}
	return aggregateAssessmentSummaries(summaries)
}

// assessmentSummaryNoProducerJob keeps a managed output revision fail-closed
// when its producer job record was deleted. The immutable persisted assessment
// (when still present) is authoritative; otherwise the explicit unavailable
// summary names the disposition/missing evidence instead of reporting
// external/manual.
func (d *daemon) assessmentSummaryNoProducerJob(cm *store.CommitRec, commitID string, disp *client.DispositionSummary) *client.AssessmentSummary {
	managed := false
	jobID := ""
	if cm != nil {
		managed = cm.ManagedJobID != "" || cm.ManagedPipeline != "" || cm.Lifecycle != ""
		jobID = cm.ManagedJobID
	}
	if disp != nil {
		if disp.Ownership == client.DispositionOwnershipManaged {
			managed = true
		}
		if jobID == "" {
			jobID = disp.ProducerJobID
		}
	}
	if !managed {
		return assessmentSummaryExternal()
	}
	if jobID != "" {
		acq := d.acquireRevisionAssessment(producerAssessmentSubject{
			JobID:        jobID,
			OutputCommit: commitID,
		})
		if acq.Status == revisionAssessmentLoaded {
			return assessmentSummaryFromDocument(acq.Assessment, client.AssessmentOriginPersisted, true)
		}
	}
	code := assessmentSurfaceUnavailable
	message := "producer job record is unavailable"
	if disp != nil && disp.Origin == client.DispositionOriginPersisted && disp.Reason.Code != "" &&
		disp.Reason.Code != "producer_complete" {
		code = disp.Reason.Code
		message = "producer job record is unavailable; durable producer disposition reports " + code
	} else if disp != nil && disp.Origin == client.DispositionOriginPersisted {
		code = dispositionSurfaceRecordDeletedCode
		message = "producer job record is unavailable; durable producer disposition is preserved"
	} else if disp != nil && disp.Reason.Code != "" {
		code = disp.Reason.Code
		message = "producer job record is unavailable; " + disp.Reason.Message
	}
	return assessmentUnavailableSummary(code, message)
}

func aggregateAssessmentSummaries(summaries []*client.AssessmentSummary) *client.AssessmentSummary {
	return revision.AggregateAssessmentSummaries(summaries)
}
