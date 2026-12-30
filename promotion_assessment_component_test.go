package main

import (
	"net/http"
	"os"
	"strings"
	"testing"

	"sandman/client"
	"sandman/internal/assessment"
	"sandman/internal/promotion"
	"sandman/internal/provenance"
	"sandman/internal/quality"
)

// TestPromotionLegacyAssessmentDerivationExplicitDivergence documents the
// deliberate legacy adapter boundary: promotion uses the narrow evidence it
// has already verified (so a terminal legacy record is production_ready),
// while inspect/explain keep the full legacy revision assessment (which
// reports the missing archived pipeline version as unverified). Both paths
// call assessment.Classify; neither silently invents the other's evidence.
func TestPromotionLegacyAssessmentDerivationExplicitDivergence(t *testing.T) {
	d, h, _, source := promotionEligibilityFixture(t)
	api := d.apiHandler()
	job := promotionTestJobRec("job-assess-divergence", "train", source.ID, "manifest-divergence", nil)
	promotionTestWriteJob(t, d, job)

	code, raw := promotionTestPostPlan(t, h, client.PromotionPlanRequest{
		Source: "data@staging", Destination: "data@production",
	})
	if code != http.StatusOK {
		t.Fatalf("plan status=%d body=%s", code, raw)
	}
	plan := promotionTestDecodePlan(t, raw)
	pj := plan.Provenance.ProducerJobs[0]
	if pj.AssessmentOrigin != promotionAssessmentLegacy ||
		pj.Classification != assessment.ClassificationProductionReady || !pj.ProductionEligible {
		t.Fatalf("promotion legacy assessment = %+v", pj)
	}

	code, raw = assessmentSurfaceGet(t, api, "/api/v1/jobs/"+job.ID)
	if code != http.StatusOK {
		t.Fatalf("inspect status=%d body=%s", code, raw)
	}
	m := assessmentSurfaceSummaryMap(t, "legacy divergence", assessmentSurfaceDecodeMap(t, "legacy divergence", raw))
	if m["origin"] != client.AssessmentOriginLegacyDerived ||
		m["classification"] != assessment.ClassificationUnverified || m["productionEligible"] != false {
		t.Fatalf("inspect legacy assessment = %v", m)
	}
	assertAssessmentSurfaceReason(t, "legacy divergence", m, assessment.ReasonPipelineVersionUnavailable)
}

// TestPromotionQualityEvidenceParitySharedVerifier proves the plan and the
// revision assessment builder reach the same quality evidence decision for
// the same tampered report.
func TestPromotionQualityEvidenceParitySharedVerifier(t *testing.T) {
	d, h, _, source := promotionEligibilityFixture(t)
	rec, report := promotionTestQualityEvidenceJob(t, d, "job-qparity", "train", source.ID, true)

	code, raw := promotionTestPostPlan(t, h, client.PromotionPlanRequest{
		Source: "data@staging", Destination: "data@production",
	})
	if code != http.StatusOK {
		t.Fatalf("plan status=%d body=%s", code, raw)
	}
	plan := promotionTestDecodePlan(t, raw)
	pj := plan.Provenance.ProducerJobs[0]
	if !pj.Eligible || pj.QualityState != quality.OutcomePassed {
		t.Fatalf("baseline producer = %+v", pj)
	}

	report.Checks[0].Reason = "tampered after quality evaluation"
	if err := quality.SaveReport(d.jobDir(rec.ID), report); err != nil {
		t.Fatal(err)
	}

	loaded, err := d.loadJobRec(rec.ID)
	if err != nil {
		t.Fatal(err)
	}
	qres := d.buildAssessmentQuality(loaded, nil)
	if qres.quality.EvidenceState != assessment.QualityMismatchedHash {
		t.Fatalf("assessment quality state = %q, want mismatched_hash (gaps %+v)", qres.quality.EvidenceState, qres.gaps)
	}

	code, raw = promotionTestPostPlan(t, h, client.PromotionPlanRequest{
		Source: "data@staging", Destination: "data@production",
	})
	if code != http.StatusOK {
		t.Fatalf("tampered plan status=%d body=%s", code, raw)
	}
	plan = promotionTestDecodePlan(t, raw)
	pj = plan.Provenance.ProducerJobs[0]
	if pj.Eligible || pj.QualityState != quality.OutcomeMismatchedHash ||
		!promotionTestContains(pj.BlockingReasons, "quality_evidence_mismatched_hash") {
		t.Fatalf("tampered producer = %+v", pj)
	}
}

func provenanceProducerForJob(entry provenance.Entry, jobID string) *provenance.Producer {
	for i := range entry.Producers {
		if entry.Producers[i].JobID == jobID {
			return &entry.Producers[i]
		}
	}
	return nil
}

// TestAssessmentAcquisitionParityAcrossPromotionInspectAndProvenance proves
// plan, inspect, and provenance share one persisted-assessment acquisition
// and subject-binding boundary: a mismatched producer subject or a job-record
// anchor referencing a missing record fails closed identically everywhere
// instead of silently falling back to legacy derivation.
func TestAssessmentAcquisitionParityAcrossPromotionInspectAndProvenance(t *testing.T) {
	t.Run("pipeline version subject mismatch", func(t *testing.T) {
		d, h, _, source := promotionEligibilityFixture(t)
		job := promotionTestJobRec("job-assess-version-mismatch", "train", source.ID, "manifest-version-mismatch", nil)
		promotionTestWriteJob(t, d, job)
		other := *job
		other.Version = job.Version + 1
		promotionTestPersistAssessment(t, d, &other, stateSuccess)

		code, raw := promotionTestPostPlan(t, h, client.PromotionPlanRequest{
			Source: "data@staging", Destination: "data@production",
		})
		if code != http.StatusOK {
			t.Fatalf("plan status=%d body=%s", code, raw)
		}
		plan := promotionTestDecodePlan(t, raw)
		pj := plan.Provenance.ProducerJobs[0]
		if pj.Eligible || !promotionTestContains(pj.BlockingReasons, "assessment_subject_mismatch") ||
			pj.AssessmentOrigin != client.AssessmentOriginAbsent ||
			pj.Classification != assessment.ClassificationUnverified || pj.ProductionEligible {
			t.Fatalf("plan producer = %+v", pj)
		}

		summary := d.assessmentSummaryForJobRec(job)
		if summary == nil || summary.Available || len(summary.Reasons) != 1 ||
			summary.Reasons[0].Code != assessmentSurfaceSubjectMismatch ||
			summary.Classification != assessment.ClassificationUnverified || summary.ProductionEligible {
			t.Fatalf("inspect summary = %+v", summary)
		}

		entry, ok, err := d.projectProvenanceEntry("data", source.ID, nil)
		if err != nil || !ok {
			t.Fatalf("project provenance: ok=%t err=%v", ok, err)
		}
		prod := provenanceProducerForJob(entry, job.ID)
		if prod == nil || prod.Assessment.Available ||
			prod.Assessment.Classification != provenance.ClassificationUnverified {
			t.Fatalf("provenance producer = %+v", prod)
		}
		foundGap := false
		for _, g := range entry.Gaps {
			if g.Code == provenance.GapAssessmentUnavailable &&
				strings.Contains(g.Message, "pipeline version") {
				foundGap = true
			}
		}
		if !foundGap {
			t.Fatalf("provenance gaps = %+v", entry.Gaps)
		}
	})

	t.Run("job record anchors reference missing assessment", func(t *testing.T) {
		d, h, _, source := promotionEligibilityFixture(t)
		job := promotionTestJobRec("job-assess-missing-anchor", "train", source.ID, "manifest-missing-anchor", nil)
		job.AssessmentID = "ra-missing"
		job.AssessmentHash = strings.Repeat("a", 64)
		promotionTestWriteJob(t, d, job)

		code, raw := promotionTestPostPlan(t, h, client.PromotionPlanRequest{
			Source: "data@staging", Destination: "data@production",
		})
		if code != http.StatusOK {
			t.Fatalf("plan status=%d body=%s", code, raw)
		}
		plan := promotionTestDecodePlan(t, raw)
		pj := plan.Provenance.ProducerJobs[0]
		if pj.Eligible || !promotionTestContains(pj.BlockingReasons, "assessment_unavailable") ||
			pj.AssessmentOrigin != client.AssessmentOriginAbsent ||
			pj.Classification != assessment.ClassificationUnverified || pj.ProductionEligible {
			t.Fatalf("plan producer = %+v", pj)
		}

		summary := d.assessmentSummaryForJobRec(job)
		if summary == nil || summary.Available || len(summary.Reasons) != 1 ||
			summary.Reasons[0].Code != assessmentSurfaceUnavailable ||
			summary.Classification != assessment.ClassificationUnverified || summary.ProductionEligible {
			t.Fatalf("inspect summary = %+v", summary)
		}

		entry, ok, err := d.projectProvenanceEntry("data", source.ID, nil)
		if err != nil || !ok {
			t.Fatalf("project provenance: ok=%t err=%v", ok, err)
		}
		prod := provenanceProducerForJob(entry, job.ID)
		if prod == nil || prod.Assessment.Available ||
			prod.Assessment.Classification != provenance.ClassificationUnverified {
			t.Fatalf("provenance producer = %+v", prod)
		}
		foundGap := false
		for _, g := range entry.Gaps {
			if g.Code == provenance.GapAssessmentUnavailable &&
				strings.Contains(g.Message, "referenced by the job record is missing") {
				foundGap = true
			}
		}
		if !foundGap {
			t.Fatalf("provenance gaps = %+v", entry.Gaps)
		}
	})
}

// TestQualityEvidenceUnknownAndOptionalContractParity proves plan and
// revision-assessment consumers share quality evidence acquisition and
// fail-closed classification: an unknown summary state with missing evidence
// is unavailable everywhere, while an explicitly non-required contract with
// no report remains absent_policy rather than becoming a spurious block.
func TestQualityEvidenceUnknownAndOptionalContractParity(t *testing.T) {
	t.Run("unknown summary state fails closed", func(t *testing.T) {
		d, h, _, source := promotionEligibilityFixture(t)
		rec := promotionTestJobRec("job-quality-unknown", "train", source.ID, "manifest-quality-unknown", nil)
		rec.Quality = &client.JobQuality{State: "bogus", Passed: true}
		promotionTestWriteJob(t, d, rec)

		loaded, err := d.loadJobRec(rec.ID)
		if err != nil {
			t.Fatal(err)
		}
		qr := d.buildAssessmentQuality(loaded, nil)
		if qr.quality.EvidenceState != assessment.QualityUnavailable ||
			len(qr.gaps) == 0 || qr.gaps[0].Code != assessment.ReasonQualityEvidenceUnavailable {
			t.Fatalf("assessment quality = %+v gaps=%+v", qr.quality, qr.gaps)
		}

		code, raw := promotionTestPostPlan(t, h, client.PromotionPlanRequest{
			Source: "data@staging", Destination: "data@production",
		})
		if code != http.StatusOK {
			t.Fatalf("plan status=%d body=%s", code, raw)
		}
		plan := promotionTestDecodePlan(t, raw)
		if plan.Applyable {
			t.Fatalf("unknown quality plan unexpectedly applyable: %+v", plan.Validation)
		}
		pj := plan.Provenance.ProducerJobs[0]
		if pj.Eligible || pj.QualityState != quality.OutcomeUnavailable ||
			!promotionTestContains(pj.BlockingReasons, "quality_evidence_unavailable") {
			t.Fatalf("plan producer = %+v", pj)
		}
		foundCheck := false
		for _, c := range plan.Validation.Checks {
			if c.ID == "quality_report" && c.Status == promotion.OutcomeUnavailable {
				foundCheck = true
			}
		}
		if !foundCheck {
			t.Fatalf("plan checks = %+v", plan.Validation.Checks)
		}
	})

	t.Run("optional contract missing report stays absent policy", func(t *testing.T) {
		d, h, _, source := promotionEligibilityFixture(t)
		rec := promotionTestJobRec("job-quality-optional", "train", source.ID, "manifest-quality-optional", nil)
		rec.QualityContract = &quality.Contract{
			SchemaVersion: quality.ContractSchemaVersion,
			Required:      false,
		}
		promotionTestWriteJob(t, d, rec)

		loaded, err := d.loadJobRec(rec.ID)
		if err != nil {
			t.Fatal(err)
		}
		qr := d.buildAssessmentQuality(loaded, nil)
		if qr.quality.EvidenceState != assessment.QualityAbsentPolicy ||
			qr.quality.Required || len(qr.gaps) != 0 {
			t.Fatalf("assessment quality = %+v gaps=%+v", qr.quality, qr.gaps)
		}

		code, raw := promotionTestPostPlan(t, h, client.PromotionPlanRequest{
			Source: "data@staging", Destination: "data@production",
		})
		if code != http.StatusOK {
			t.Fatalf("plan status=%d body=%s", code, raw)
		}
		plan := promotionTestDecodePlan(t, raw)
		pj := plan.Provenance.ProducerJobs[0]
		if !plan.Applyable || !pj.Eligible || pj.QualityState != quality.OutcomeAbsentPolicy ||
			len(pj.BlockingReasons) != 0 {
			t.Fatalf("plan producer = %+v plan=%+v", pj, plan.Validation)
		}
	})
}

// TestPromotionAssessmentModelDispositionPrecedenceAndDeletion pins the
// integrated producer assessment model: durable disposition evidence is part
// of the central eligibility verdict, failed outcomes outrank unavailable
// evidence, and deleting a managed producer never turns missing disposition
// evidence into a passing or skipped result.
func TestPromotionAssessmentModelDispositionPrecedenceAndDeletion(t *testing.T) {
	t.Run("failed producer outranks missing disposition", func(t *testing.T) {
		f := newPromotionDispositionFixture(t)
		jobID := "job-model-failed-missing-disp"
		commitID := f.managedCommit(t, jobID, "train", "abandoned")
		job := f.writeJob(t, jobID, "train", commitID, stateFailure, false)
		f.writeJobRecord(t, job)
		plan := dispositionPlan(t, f.h, "data@"+commitID, "data@production")
		if plan.Applyable || plan.Validation.Outcome != promotion.OutcomeFailed ||
			len(plan.Blocking) == 0 || plan.Blocking[0].Code != "validation_failed" {
			t.Fatalf("plan = applyable=%t validation=%+v blocking=%+v",
				plan.Applyable, plan.Validation, plan.Blocking)
		}
		var pj *client.PromotionProducerJob
		for i := range plan.Provenance.ProducerJobs {
			if plan.Provenance.ProducerJobs[i].JobID == jobID {
				pj = &plan.Provenance.ProducerJobs[i]
			}
		}
		if pj == nil || pj.Eligible ||
			!promotionTestContains(pj.BlockingReasons, "producer_failed") ||
			!promotionTestContains(pj.BlockingReasons, "producer_disposition_missing") {
			t.Fatalf("producer = %+v", pj)
		}
		check := promotionTestFindCheck(t, plan.Validation.Checks, "producer:"+jobID)
		if check.Status != promotion.OutcomeFailed ||
			!strings.Contains(check.Reason, "producer_failed") ||
			!strings.Contains(check.Reason, "producer_disposition_missing") {
			t.Fatalf("producer check = %+v", check)
		}
	})

	t.Run("deleted producer with missing disposition stays fail-closed", func(t *testing.T) {
		f := newPromotionDispositionFixture(t)
		jobID := "job-model-delete-missing-disp"
		commitID := f.managedCommit(t, jobID, "train", "finished")
		job := f.writeJob(t, jobID, "train", commitID, stateSuccess, false)
		f.writeJobRecord(t, job)
		source := "data@" + commitID

		before := dispositionPlan(t, f.h, source, "data@production")
		if before.Applyable || before.Validation.Outcome != promotion.OutcomeUnavailable {
			t.Fatalf("before-deletion plan = %+v", before)
		}
		if err := os.RemoveAll(f.d.jobDir(job.ID)); err != nil {
			t.Fatalf("remove job dir: %v", err)
		}
		f.d.jobIndex().Remove(job.ID)
		f.d.observeProvenanceJobDeleted(job)

		after := dispositionPlan(t, f.h, source, "data@production")
		if after.Applyable || after.Validation.Outcome != promotion.OutcomeUnavailable ||
			len(after.Blocking) == 0 || after.Blocking[0].Code != "validation_unavailable" {
			t.Fatalf("after-deletion plan = %+v", after)
		}
		var pj *client.PromotionProducerJob
		for i := range after.Provenance.ProducerJobs {
			if after.Provenance.ProducerJobs[i].JobID == jobID {
				pj = &after.Provenance.ProducerJobs[i]
			}
		}
		if pj == nil || pj.Eligible || pj.ProducerRecordAvailable {
			t.Fatalf("after-deletion producer = %+v", pj)
		}
		for _, want := range []string{
			"producer_disposition_missing", "producer_state_missing",
			"producer_record_deleted", "manifest_missing",
		} {
			if !promotionTestContains(pj.BlockingReasons, want) {
				t.Fatalf("after-deletion producer missing reason %q: %+v", want, pj)
			}
		}
		check := promotionTestFindCheck(t, after.Validation.Checks, "producer:"+jobID)
		if check.Status != promotion.OutcomeUnavailable ||
			!strings.Contains(check.Reason, "producer_disposition_missing") ||
			!strings.Contains(check.Reason, "producer_record_deleted") {
			t.Fatalf("after-deletion producer check = %+v", check)
		}
	})
}
