package promotion

import (
	"strings"
	"testing"

	"sandman/client"
	"sandman/internal/assessment"
	"sandman/internal/disposition"
	"sandman/internal/quality"
)

func testEligibleAssessment() *assessment.Assessment {
	lifecycle := assessment.LifecycleFinished
	a := &assessment.Assessment{
		SchemaVersion: assessment.SchemaVersion,
		RulesVersion:  assessment.RulesVersion,
		Subject: assessment.Subject{
			Repo: "train", Pipeline: "train", PipelineVersion: 2, JobID: "job-1", OutputCommit: "aaaa1111bbbb2222",
		},
		Execution:         assessment.Execution{State: assessment.ExecutionSuccess, Outcome: assessment.OutcomeSuccess},
		Quality:           assessment.Quality{EvidenceState: assessment.QualityPassed, FailedChecks: []string{}},
		PublicationPolicy: assessment.PublicationPolicy{RequireValidEvidence: true, PartialOutputPolicy: "none"},
		Publication:       assessment.Publication{Outcome: "published", OutputCommitLifecycle: &lifecycle},
		Evidence:          assessment.Evidence{Complete: true, Gaps: []assessment.Gap{}},
	}
	assessment.Classify(a)
	a.Normalize()
	return a
}

func hasEligibilityReason(res ProducerEligibilityResult, code string, source EligibilityReasonSource) bool {
	for _, r := range res.Reasons {
		if r.Code == code && (source == "" || r.Source == source) {
			return true
		}
	}
	return false
}

func TestEvaluateProducerEligibilityMatrix(t *testing.T) {
	base := ProducerEligibilityInput{
		JobID:               "job-1",
		State:               "success",
		ManifestAvailable:   true,
		QualityState:        quality.OutcomePassed,
		QualityChecked:      true,
		ReportHashAvailable: true,
		CurrentReportHash:   "report-hash",
		Assessment:          testEligibleAssessment(),
		AssessmentPersisted: true,
	}
	t.Run("production ready", func(t *testing.T) {
		res := EvaluateProducerEligibility(base)
		if !res.Eligible || res.AssessmentOrigin != client.AssessmentOriginPersisted ||
			res.Classification != assessment.ClassificationProductionReady || !res.ProductionEligible ||
			res.Check != nil || len(res.BlockingReasons) != 0 || res.QualityState != quality.OutcomePassed {
			t.Fatalf("result = %+v", res)
		}
	})
	t.Run("persisted assessment failed", func(t *testing.T) {
		a := testEligibleAssessment()
		lifecycle := assessment.LifecycleAbandon
		a.Execution = assessment.Execution{State: assessment.ExecutionFailure, Outcome: assessment.OutcomeFailure}
		a.Publication = assessment.Publication{Outcome: "suppressed", OutputCommitLifecycle: &lifecycle}
		a.PublicationPolicy.RequireValidEvidence = false
		assessment.Classify(a)
		in := base
		in.Assessment = a
		res := EvaluateProducerEligibility(in)
		if res.Eligible || res.Check == nil || res.Check.Status != OutcomeFailed ||
			!strings.Contains(res.Check.Detail, "producer_failed") ||
			!hasEligibilityReason(res, "producer_failed", ReasonSourceAssessment) {
			t.Fatalf("result = %+v", res)
		}
	})
	t.Run("anchored report hash replaced", func(t *testing.T) {
		a := testEligibleAssessment()
		old := "old-report-hash"
		a.Quality.ReportHash = &old
		in := base
		in.Assessment = a
		in.CurrentReportHash = "new-report-hash"
		res := EvaluateProducerEligibility(in)
		if res.Eligible || res.QualityState != quality.OutcomeMismatchedHash ||
			!hasEligibilityReason(res, "quality_evidence_mismatched_hash", ReasonSourceQuality) ||
			res.Check == nil || res.Check.Status != OutcomeUnavailable {
			t.Fatalf("result = %+v", res)
		}
	})
	t.Run("anchored report removed", func(t *testing.T) {
		a := testEligibleAssessment()
		old := "old-report-hash"
		a.Quality.ReportHash = &old
		in := base
		in.Assessment = a
		in.ReportHashAvailable = false
		res := EvaluateProducerEligibility(in)
		if res.Eligible || !hasEligibilityReason(res, "quality_evidence_unavailable", ReasonSourceQuality) {
			t.Fatalf("result = %+v", res)
		}
	})
	t.Run("failed partial producer check detail", func(t *testing.T) {
		in := base
		in.State = "failure"
		in.PartialOutput = true
		in.Datums = client.PromotionDatumCounts{Total: 2, Processed: 1, Failed: 1}
		in.SummaryState = ""
		in.QualityState = quality.OutcomeAbsentPolicy
		in.QualityChecked = false
		in.Assessment = nil
		in.AssessmentPersisted = false
		res := EvaluateProducerEligibility(in)
		if res.Eligible || res.Check == nil || res.Check.Status != OutcomeFailed ||
			!strings.Contains(res.Check.Detail, "producer_failed (state=failure, datums total=2 processed=1") ||
			!strings.Contains(res.Check.Detail, "partial_output: partial output revision") ||
			!strings.Contains(res.Check.Detail, "quality evidence absent") ||
			!hasEligibilityReason(res, "partial_output", ReasonSourceProducer) {
			t.Fatalf("result = %+v", res)
		}
	})
	t.Run("quality rejected synthesizes check", func(t *testing.T) {
		in := base
		in.QualityState = quality.OutcomeFailed
		in.QualityChecked = false
		in.Assessment = testEligibleAssessment()
		res := EvaluateProducerEligibility(in)
		if res.Eligible || !res.SynthesizeQualityFailureCheck ||
			!hasEligibilityReason(res, "quality_rejected", ReasonSourceQuality) || res.Check != nil {
			t.Fatalf("result = %+v", res)
		}
	})
	t.Run("manifest missing", func(t *testing.T) {
		in := base
		in.ManifestAvailable = false
		res := EvaluateProducerEligibility(in)
		if res.Eligible || !hasEligibilityReason(res, "manifest_missing", ReasonSourceManifest) || res.Check == nil {
			t.Fatalf("result = %+v", res)
		}
	})
	t.Run("disposition blocked", func(t *testing.T) {
		in := base
		rec := testDispositionRecord()
		rec.Completeness = disposition.CompletenessAbandoned
		rec.Execution.State = disposition.StateKilled
		rec.Execution.Outcome = "cancelled"
		rec.Reason = disposition.Reason{Code: "producer_cancelled"}
		rec.BlockingReasons = []string{"producer_cancelled"}
		rec.Publication.Outcome = disposition.PubSuppressed
		rec.Publication.OutputCommitLifecycle = disposition.LifecycleAbandoned
		gateIn := testDispositionGateInput(rec)
		gateIn.CommitLifecycle = disposition.LifecycleAbandoned
		gateIn.Job.State = disposition.StateKilled
		gateIn.Assessment.ExecutionState = disposition.StateKilled
		gateIn.Assessment.ExecutionOutcome = "failure"
		in.ProducerManaged = true
		in.DispositionEvidence = &gateIn
		res := EvaluateProducerEligibility(in)
		if res.Eligible || res.Check == nil || res.Check.Status != OutcomeFailed ||
			!hasEligibilityReason(res, "producer_cancelled", ReasonSourceDisposition) ||
			!strings.Contains(res.Check.Detail, "disposition: producer disposition blocks promotion") {
			t.Fatalf("result = %+v", res)
		}
	})
	t.Run("assessment load failure fails closed", func(t *testing.T) {
		in := base
		in.Assessment = nil
		in.AssessmentLoadReason = "assessment_subject_mismatch"
		res := EvaluateProducerEligibility(in)
		if res.Eligible || res.AssessmentOrigin != client.AssessmentOriginAbsent ||
			res.Classification != assessment.ClassificationUnverified || res.ProductionEligible ||
			!hasEligibilityReason(res, "assessment_subject_mismatch", ReasonSourceAssessment) {
			t.Fatalf("result = %+v", res)
		}
	})
	t.Run("non-terminal producer", func(t *testing.T) {
		in := base
		in.State = "running"
		in.Assessment = nil
		in.AssessmentPersisted = false
		in.QualityState = quality.OutcomeAbsentPolicy
		in.QualityChecked = false
		res := EvaluateProducerEligibility(in)
		if res.Eligible || res.Check == nil || res.Check.Status != OutcomeUnavailable ||
			!hasEligibilityReason(res, "producer_running", ReasonSourceProducer) ||
			res.AssessmentOrigin != "" || res.Classification != "" {
			t.Fatalf("result = %+v", res)
		}
	})
}

func TestEvaluateProducerEligibilityDispositionIntegration(t *testing.T) {
	base := ProducerEligibilityInput{
		JobID:               "job-1",
		State:               "success",
		ManifestAvailable:   true,
		QualityState:        quality.OutcomePassed,
		QualityChecked:      true,
		ReportHashAvailable: true,
		CurrentReportHash:   "report-hash",
		Assessment:          testEligibleAssessment(),
		AssessmentPersisted: true,
		ProducerManaged:     true,
	}
	completeGate := func() DispositionGateInput {
		return testDispositionGateInput(testDispositionRecord())
	}

	t.Run("managed producer missing disposition evidence fails closed", func(t *testing.T) {
		for name, evidence := range map[string]*DispositionGateInput{
			"nil evidence": nil,
			"empty records": func() *DispositionGateInput {
				in := completeGate()
				in.Records = nil
				return &in
			}(),
		} {
			t.Run(name, func(t *testing.T) {
				in := base
				in.DispositionEvidence = evidence
				res := EvaluateProducerEligibility(in)
				if res.Eligible || res.Check == nil || res.Check.Status != OutcomeUnavailable ||
					!hasEligibilityReason(res, "producer_disposition_missing", ReasonSourceDisposition) {
					t.Fatalf("result = %+v", res)
				}
			})
		}
	})

	t.Run("managed producer complete disposition allows eligibility", func(t *testing.T) {
		in := base
		gate := completeGate()
		in.DispositionEvidence = &gate
		res := EvaluateProducerEligibility(in)
		if !res.Eligible || res.Check != nil || len(res.BlockingReasons) != 0 {
			t.Fatalf("result = %+v", res)
		}
	})

	t.Run("unmanaged producer needs no disposition", func(t *testing.T) {
		in := base
		in.ProducerManaged = false
		res := EvaluateProducerEligibility(in)
		if !res.Eligible || res.Check != nil {
			t.Fatalf("result = %+v", res)
		}
	})

	t.Run("unknown disposition evidence blocks unavailable", func(t *testing.T) {
		rec := testDispositionRecord()
		rec.Completeness = disposition.CompletenessUnknown
		rec.Reason = disposition.Reason{Code: "producer_record_deleted"}
		rec.BlockingReasons = []string{"producer_disposition_unknown"}
		in := base
		gate := testDispositionGateInput(rec)
		in.DispositionEvidence = &gate
		res := EvaluateProducerEligibility(in)
		if res.Eligible || res.Check == nil || res.Check.Status != OutcomeUnavailable ||
			!hasEligibilityReason(res, "producer_disposition_unknown", ReasonSourceDisposition) {
			t.Fatalf("result = %+v", res)
		}
	})

	t.Run("mismatched disposition evidence blocks unavailable", func(t *testing.T) {
		in := base
		gate := completeGate()
		gate.Issues = []DispositionGateIssue{{
			Code: "producer_disposition_mismatch", Reason: "subject does not match",
		}}
		in.DispositionEvidence = &gate
		res := EvaluateProducerEligibility(in)
		if res.Eligible || res.Check == nil || res.Check.Status != OutcomeUnavailable ||
			!hasEligibilityReason(res, "producer_disposition_mismatch", ReasonSourceDisposition) ||
			!strings.Contains(res.Check.Detail, "producer_disposition_mismatch: subject does not match") {
			t.Fatalf("result = %+v", res)
		}
	})

	t.Run("deleted producing job with complete disposition fails closed", func(t *testing.T) {
		in := base
		gate := completeGate()
		gate.ProducerRecordAvailable = false
		gate.Job = &DispositionGateJob{Present: false}
		in.DispositionEvidence = &gate
		res := EvaluateProducerEligibility(in)
		if res.Eligible || res.Check == nil || res.Check.Status != OutcomeUnavailable ||
			!hasEligibilityReason(res, "producer_record_deleted", ReasonSourceDisposition) {
			t.Fatalf("result = %+v", res)
		}
	})

	t.Run("deleted producing job with missing disposition fails closed", func(t *testing.T) {
		in := base
		gate := DispositionGateInput{
			JobID:                   "job-1",
			SourceRepo:              "data",
			SourceCommit:            "aaaa1111bbbb2222",
			ProducerOutputCommit:    "aaaa1111bbbb2222",
			ProducerRecordAvailable: false,
			CommitLifecycle:         disposition.LifecycleFinished,
		}
		in.DispositionEvidence = &gate
		res := EvaluateProducerEligibility(in)
		if res.Eligible || res.Check == nil || res.Check.Status != OutcomeUnavailable ||
			!hasEligibilityReason(res, "producer_disposition_missing", ReasonSourceDisposition) ||
			!hasEligibilityReason(res, "producer_state_missing", ReasonSourceDisposition) ||
			!hasEligibilityReason(res, "producer_record_deleted", ReasonSourceDisposition) {
			t.Fatalf("result = %+v", res)
		}
	})

	t.Run("assessment reasons take precedence for duplicate codes", func(t *testing.T) {
		a := testEligibleAssessment()
		a.Execution = assessment.Execution{State: assessment.ExecutionFailure, Outcome: assessment.OutcomeFailure}
		a.PublicationPolicy.RequireValidEvidence = false
		assessment.Classify(a)
		rec := testDispositionRecord()
		rec.Completeness = disposition.CompletenessFailed
		rec.Execution.State = disposition.StateFailure
		rec.Execution.Outcome = "failure"
		rec.Reason = disposition.Reason{Code: "producer_failed"}
		rec.BlockingReasons = []string{"producer_failed", "not_published"}
		rec.Publication.Outcome = disposition.PubSuppressed
		rec.Publication.OutputCommitLifecycle = disposition.LifecycleAbandoned
		gate := testDispositionGateInput(rec)
		gate.CommitLifecycle = disposition.LifecycleAbandoned
		gate.Job.State = disposition.StateFailure
		gate.Assessment.ExecutionState = disposition.StateFailure
		gate.Assessment.ExecutionOutcome = "failure"
		in := base
		in.Assessment = a
		in.State = "failure"
		in.DispositionEvidence = &gate
		res := EvaluateProducerEligibility(in)
		if res.Eligible || res.Check == nil || res.Check.Status != OutcomeFailed ||
			!hasEligibilityReason(res, "producer_failed", ReasonSourceAssessment) ||
			!hasEligibilityReason(res, "not_published", ReasonSourceDisposition) {
			t.Fatalf("result = %+v", res)
		}
	})

	t.Run("failed status outranks unavailable disposition status", func(t *testing.T) {
		a := testEligibleAssessment()
		a.Classification = assessment.ClassificationExecutionFailed
		a.ProductionEligible = false
		a.Reasons = []assessment.Reason{{Code: assessment.ReasonProducerFailed, Blocking: true, Message: "producer failed"}}
		in := base
		in.Assessment = a
		gate := DispositionGateInput{
			JobID:                   "job-1",
			SourceRepo:              "data",
			SourceCommit:            "aaaa1111bbbb2222",
			ProducerOutputCommit:    "aaaa1111bbbb2222",
			ProducerRecordAvailable: true,
			CommitLifecycle:         disposition.LifecycleFinished,
		}
		in.DispositionEvidence = &gate
		res := EvaluateProducerEligibility(in)
		if res.Eligible || res.Check == nil || res.Check.Status != OutcomeFailed ||
			!hasEligibilityReason(res, "producer_failed", ReasonSourceAssessment) ||
			!hasEligibilityReason(res, "producer_disposition_missing", ReasonSourceDisposition) {
			t.Fatalf("result = %+v", res)
		}
	})
}
