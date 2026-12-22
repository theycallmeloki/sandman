package main

import (
	"net/http"
	"testing"

	"sandman/client"
	"sandman/internal/assessment"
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
