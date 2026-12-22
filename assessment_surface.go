package main

// Read-only revision-assessment summaries for job inspection, explain, and
// promotion producer evidence. Persisted assessments are loaded and bound to
// the producer job; terminal records without one receive the same read-only
// legacy derivation used by the reverse provenance index, and absent or
// untrustworthy records surface explicit unavailable summaries.

import (
	"errors"
	"os"
	"sort"

	"sandman/client"
	"sandman/internal/assessment"
	"sandman/internal/store"
)

const (
	assessmentSurfaceUnavailable            = "assessment_unavailable"
	assessmentSurfaceSubjectMismatch        = "assessment_subject_mismatch"
	assessmentSurfaceExternalUnassessed     = "external_unassessed"
	assessmentSurfaceClassificationExternal = "external"
)

func assessmentUnavailableSummary(code, message string) *client.AssessmentSummary {
	return &client.AssessmentSummary{
		Available:          false,
		Origin:             client.AssessmentOriginAbsent,
		Persisted:          false,
		RulesVersion:       assessment.RulesVersion,
		Classification:     assessment.ClassificationUnverified,
		ProductionEligible: false,
		Reasons: []client.AssessmentReason{{
			Code:     code,
			Blocking: true,
			Message:  message,
		}},
		Warnings: []client.AssessmentWarning{},
	}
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

func assessmentDocumentMatchesJob(a *assessment.Assessment, rec *jobRec) bool {
	if a == nil || rec == nil {
		return false
	}
	if a.Subject.JobID != rec.ID {
		return false
	}
	if a.Subject.OutputCommit != rec.OutputCommit {
		return false
	}
	if rec.Pipeline != "" && a.Subject.Pipeline != "" && a.Subject.Pipeline != rec.Pipeline {
		return false
	}
	if rec.Version != 0 && a.Subject.PipelineVersion != 0 && a.Subject.PipelineVersion != rec.Version {
		return false
	}
	return true
}

func (d *daemon) assessmentSummaryForJobRec(rec *jobRec) *client.AssessmentSummary {
	if rec == nil || !terminalJobState(rec.State) {
		return nil
	}
	loaded, _, err := d.loadRevisionAssessment(rec.ID)
	switch {
	case err == nil:
		if !assessmentDocumentMatchesJob(loaded, rec) {
			return assessmentUnavailableSummary(assessmentSurfaceSubjectMismatch,
				"persisted assessment does not match the producer job evidence")
		}
		return assessmentSummaryFromDocument(loaded, client.AssessmentOriginPersisted, true)
	case errors.Is(err, os.ErrNotExist):
		if rec.AssessmentID != "" || rec.AssessmentHash != "" {
			return assessmentUnavailableSummary(assessmentSurfaceUnavailable,
				"assessment referenced by the job record is missing")
		}
		cp := cloneJobForProjection(*rec)
		built, berr := d.buildRevisionAssessment(&cp)
		if berr != nil {
			return assessmentUnavailableSummary(assessmentSurfaceUnavailable,
				"legacy assessment derivation failed")
		}
		return assessmentSummaryFromDocument(&built, client.AssessmentOriginLegacyDerived, false)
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
		if loaded, _, err := d.loadRevisionAssessment(jobID); err == nil &&
			loaded.Subject.OutputCommit == commitID {
			return assessmentSummaryFromDocument(loaded, client.AssessmentOriginPersisted, true)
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
	precedence := map[string]int{
		assessment.ClassificationUnverified:      0,
		assessment.ClassificationQualityRejected: 1,
		assessment.ClassificationExecutionFailed: 2,
		assessment.ClassificationNotPublished:    3,
		assessment.ClassificationNoOutput:        4,
		assessment.ClassificationProductionReady: 5,
	}
	bestClass := assessment.ClassificationUnverified
	bestRank := 999
	allAvailable := len(summaries) > 0
	allPersisted := len(summaries) > 0
	allEligible := len(summaries) > 0
	anyAvailable := false
	rulesVersion := 0
	reasons := []client.AssessmentReason{}
	warnings := []client.AssessmentWarning{}
	seenReasons := map[string]bool{}
	seenWarnings := map[string]bool{}
	for _, s := range summaries {
		if s == nil {
			s = assessmentUnavailableSummary(assessmentSurfaceUnavailable, "producer assessment is unavailable")
		}
		cls := s.Classification
		if cls == "" {
			cls = assessment.ClassificationUnverified
		}
		rank, ok := precedence[cls]
		if !ok {
			cls = assessment.ClassificationUnverified
			rank = 0
		}
		if rank < bestRank {
			bestRank = rank
			bestClass = cls
		}
		if !s.Available {
			allAvailable = false
		} else {
			anyAvailable = true
			if s.RulesVersion > rulesVersion {
				rulesVersion = s.RulesVersion
			}
		}
		if !s.Persisted {
			allPersisted = false
		}
		if !s.Available || !s.ProductionEligible || cls != assessment.ClassificationProductionReady {
			allEligible = false
		}
		for _, r := range s.Reasons {
			key := r.Code + "\x00" + r.Message
			if !seenReasons[key] {
				seenReasons[key] = true
				reasons = append(reasons, r)
			}
		}
		for _, w := range s.Warnings {
			key := w.Code + "\x00" + w.Message
			if !seenWarnings[key] {
				seenWarnings[key] = true
				warnings = append(warnings, w)
			}
		}
	}
	if rulesVersion == 0 {
		rulesVersion = assessment.RulesVersion
	}
	origin := client.AssessmentOriginAbsent
	if allAvailable && allPersisted {
		origin = client.AssessmentOriginPersisted
	} else if allAvailable && anyAvailable {
		origin = client.AssessmentOriginLegacyDerived
	}
	sort.Slice(reasons, func(i, j int) bool {
		if reasons[i].Code != reasons[j].Code {
			return reasons[i].Code < reasons[j].Code
		}
		if reasons[i].Message != reasons[j].Message {
			return reasons[i].Message < reasons[j].Message
		}
		return !reasons[i].Blocking && reasons[j].Blocking
	})
	sort.Slice(warnings, func(i, j int) bool {
		if warnings[i].Code != warnings[j].Code {
			return warnings[i].Code < warnings[j].Code
		}
		return warnings[i].Message < warnings[j].Message
	})
	return &client.AssessmentSummary{
		Available:          allAvailable,
		Origin:             origin,
		Persisted:          allAvailable && allPersisted,
		RulesVersion:       rulesVersion,
		Classification:     bestClass,
		ProductionEligible: allAvailable && allEligible,
		Reasons:            reasons,
		Warnings:           warnings,
	}
}
