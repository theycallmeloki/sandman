package main

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"sandman/client"
	"sandman/internal/assessment"
	"sandman/internal/promotion"
	"sandman/internal/quality"
)

func promotionPolicyWorkspace(env client.WorkspacePromotionPolicy, repos ...string) client.Workspace {
	if len(repos) == 0 {
		repos = []string{"data"}
	}
	return client.Workspace{
		APIVersion:         client.WorkspaceAPIVersion,
		Kind:               client.WorkspaceKind,
		Name:               "promo-policy-ws",
		DefaultEnvironment: "dev",
		Environments: map[string]client.WorkspaceEnvironment{
			"dev": {
				Kind:  "development",
				Repos: repos,
				Policies: &client.WorkspacePolicies{
					Promotion: &env,
				},
			},
		},
	}
}

func promotionTestPersistAssessment(t *testing.T, d *daemon, rec *jobRec, executionState string) *assessment.Assessment {
	t.Helper()
	outcome := assessment.OutcomeSuccess
	if executionState != stateSuccess {
		outcome = assessment.OutcomeFailure
	}
	lifecycle := assessment.LifecycleFinished
	manifestID := ""
	if rec.Manifest != nil {
		manifestID = rec.Manifest.ID
	}
	a := assessment.Assessment{
		SchemaVersion: assessment.SchemaVersion,
		RulesVersion:  assessment.RulesVersion,
		AssessedAt:    rec.Finished,
		Subject: assessment.Subject{
			Repo:                 rec.Pipeline,
			Pipeline:             rec.Pipeline,
			PipelineVersion:      rec.Version,
			SpecCommit:           rec.SpecCommit,
			JobID:                rec.ID,
			OutputCommit:         rec.OutputCommit,
			ExecutionPlanHash:    rec.ExecutionPlanHash,
			ExecutionIdentityKey: "",
			ManifestID:           manifestID,
		},
		Execution:         assessment.Execution{State: executionState, Outcome: outcome},
		Quality:           assessment.Quality{EvidenceState: assessment.QualityAbsentPolicy, FailedChecks: []string{}},
		PublicationPolicy: assessment.PublicationPolicy{RequireValidEvidence: true, PartialOutputPolicy: "none"},
		Publication: assessment.Publication{
			Outcome:               "published",
			OutputCommitLifecycle: &lifecycle,
		},
		Evidence: assessment.Evidence{Complete: true, Gaps: []assessment.Gap{}},
	}
	a.SetClassificationHints(false, false, false)
	assessment.Classify(&a)
	a.Normalize()
	if err := a.Seal(); err != nil {
		t.Fatalf("seal assessment: %v", err)
	}
	if _, err := assessment.Save(assessment.Root(d.state), &a); err != nil {
		t.Fatalf("save assessment: %v", err)
	}
	return &a
}

func TestPromotionEligibilityConsumesPersistedAssessment(t *testing.T) {
	d, h, base, source := promotionEligibilityFixture(t)
	job := promotionTestJobRec("job-assessed-fail", "train", source.ID, "manifest-job-assessed-fail", nil)
	promotionTestWriteJob(t, d, job)
	assessmentRec := promotionTestPersistAssessment(t, d, job, stateFailure)
	if assessmentRec.ProductionEligible || assessmentRec.Classification != assessment.ClassificationExecutionFailed {
		t.Fatalf("assessment = %+v", assessmentRec)
	}

	// The job record state is success, but the sealed assessment is the
	// authoritative promotion eligibility decision and must block.
	code, raw := promotionTestPostPlan(t, h, client.PromotionPlanRequest{Source: "data@staging", Destination: "data@production"})
	if code != http.StatusOK {
		t.Fatalf("plan status=%d body=%s", code, raw)
	}
	plan := promotionTestDecodePlan(t, raw)
	if plan.Applyable || plan.Validation.Outcome != promotion.OutcomeFailed || len(plan.Blocking) != 1 ||
		plan.Blocking[0].Code != "validation_failed" {
		t.Fatalf("assessed plan = applyable=%t validation=%+v blocking=%+v", plan.Applyable, plan.Validation, plan.Blocking)
	}
	pj := plan.Provenance.ProducerJobs[0]
	if pj.Eligible || !promotionTestContains(pj.BlockingReasons, "producer_failed") {
		t.Fatalf("producer eligibility from assessment = %+v", pj)
	}
	if pj.AssessmentID != assessmentRec.ID || pj.AssessmentHash != assessmentRec.AssessmentHash ||
		pj.AssessmentOrigin != promotionAssessmentPersisted ||
		pj.Classification != assessment.ClassificationExecutionFailed || pj.ProductionEligible {
		t.Fatalf("producer assessment fields from persisted assessment = %+v", pj)
	}
	foundProducerCheck := false
	for _, c := range plan.Validation.Checks {
		if c.ID == "producer:"+job.ID && c.Kind == "producer" && c.Required && c.Status == promotion.OutcomeFailed &&
			strings.Contains(c.Reason, "producer_failed") {
			foundProducerCheck = true
		}
	}
	if !foundProducerCheck {
		t.Fatalf("assessment blocking check missing: %+v", plan.Validation.Checks)
	}

	// Explicit audited override permits recovery and records the destination
	// policy authorization in the plan and durable audit manifest.
	override := &client.PromotionOverrideRequest{Actor: "release-eng", Reason: "recover assessed failed staging output"}
	code, raw = promotionTestPostPlan(t, h, client.PromotionPlanRequest{
		Source: "data@staging", Destination: "data@production", Override: override,
	})
	if code != http.StatusOK {
		t.Fatalf("override plan status=%d body=%s", code, raw)
	}
	overridePlan := promotionTestDecodePlan(t, raw)
	if !overridePlan.Applyable || overridePlan.Validation.Override == nil ||
		!overridePlan.Validation.Override.Applied || !overridePlan.Validation.Override.PolicyAllowed ||
		overridePlan.Validation.Override.PolicySource != "destination_default" {
		t.Fatalf("override plan validation = %+v", overridePlan.Validation)
	}

	key := "assessed-override-key"
	code, raw = promotionTestPostApplyRawJSON(t, h, map[string]any{
		"source": "data@staging", "destination": "data@production",
		"expectedDestinationHead": base.ID, "validationPolicy": promotion.PolicyRequire,
		"idempotencyKey": key, "expectedPlanHash": overridePlan.PlanHash,
		"override": map[string]any{"actor": override.Actor, "reason": override.Reason},
	})
	if code != http.StatusOK {
		t.Fatalf("override apply status=%d body=%s", code, raw)
	}
	rec := promotionTestDecodeRecord(t, raw)
	if rec.Status != promotion.StatusCompleted || rec.Validation.Override == nil ||
		!rec.Validation.Override.PolicyAllowed || rec.Validation.Override.PolicySource != "destination_default" {
		t.Fatalf("override record validation = %+v status=%s", rec.Validation, rec.Status)
	}
	auditRaw, err := os.ReadFile(filepath.Join(d.state, "promotions", rec.ID+".json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"policyAllowed": true`, `"policySource": "destination_default"`, override.Actor, override.Reason} {
		if !strings.Contains(string(auditRaw), want) {
			t.Fatalf("audit manifest missing %q:\n%s", want, auditRaw)
		}
	}
}

func TestPromotionAssessmentFailClosed(t *testing.T) {
	t.Run("unreadable persisted assessment blocks", func(t *testing.T) {
		d, h, _, source := promotionEligibilityFixture(t)
		job := promotionTestJobRec("job-bad-assessment", "train", source.ID, "manifest-job-bad-assessment", nil)
		promotionTestWriteJob(t, d, job)
		dir := filepath.Join(d.state, "assessments")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, job.ID+".json"), []byte("{not-json"), 0o644); err != nil {
			t.Fatal(err)
		}
		code, raw := promotionTestPostPlan(t, h, client.PromotionPlanRequest{Source: "data@staging", Destination: "data@production"})
		if code != http.StatusOK {
			t.Fatalf("plan status=%d body=%s", code, raw)
		}
		plan := promotionTestDecodePlan(t, raw)
		if plan.Applyable || len(plan.Blocking) != 1 || plan.Blocking[0].Code != "validation_unavailable" {
			t.Fatalf("bad assessment plan = applyable=%t blocking=%+v", plan.Applyable, plan.Blocking)
		}
		pj := plan.Provenance.ProducerJobs[0]
		if pj.Eligible || !promotionTestContains(pj.BlockingReasons, "assessment_unavailable") {
			t.Fatalf("bad assessment producer = %+v", pj)
		}
		if pj.AssessmentOrigin != client.AssessmentOriginAbsent ||
			pj.Classification != assessment.ClassificationUnverified ||
			pj.ProductionEligible || pj.AssessmentID != "" || pj.AssessmentHash != "" {
			t.Fatalf("bad assessment producer assessment fields = %+v", pj)
		}
	})

	t.Run("assessment subject mismatch blocks", func(t *testing.T) {
		d, h, _, source := promotionEligibilityFixture(t)
		job := promotionTestJobRec("job-mismatch-assessment", "train", source.ID, "manifest-job-mismatch-assessment", nil)
		promotionTestWriteJob(t, d, job)
		dir := filepath.Join(d.state, "assessments")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		other := promotionTestJobRec("job-mismatch-assessment", "train", "ffff0000ffff0000", "manifest-job-mismatch-assessment", nil)
		// Build a valid assessment sealed for another output revision under
		// the same job id to simulate subject tampering.
		a := promotionTestPersistAssessment(t, d, other, stateSuccess)
		if a.Subject.JobID != job.ID {
			t.Fatalf("fixture assessment subject = %+v", a.Subject)
		}
		_ = dir
		code, raw := promotionTestPostPlan(t, h, client.PromotionPlanRequest{Source: "data@staging", Destination: "data@production"})
		if code != http.StatusOK {
			t.Fatalf("plan status=%d body=%s", code, raw)
		}
		plan := promotionTestDecodePlan(t, raw)
		if plan.Applyable || len(plan.Blocking) != 1 || plan.Blocking[0].Code != "validation_unavailable" {
			t.Fatalf("mismatched assessment plan = applyable=%t blocking=%+v", plan.Applyable, plan.Blocking)
		}
		pj := plan.Provenance.ProducerJobs[0]
		if pj.Eligible || !promotionTestContains(pj.BlockingReasons, "assessment_subject_mismatch") {
			t.Fatalf("mismatched assessment producer = %+v", pj)
		}
		if pj.AssessmentOrigin != client.AssessmentOriginAbsent ||
			pj.Classification != assessment.ClassificationUnverified ||
			pj.ProductionEligible {
			t.Fatalf("mismatched assessment producer assessment fields = %+v", pj)
		}
	})
}

func TestPromotionPlanProducerAssessmentFieldsJSONShape(t *testing.T) {
	t.Run("persisted", func(t *testing.T) {
		d, h, _, source := promotionEligibilityFixture(t)
		job := promotionTestJobRec("job-assess-fields-persisted", "train", source.ID, "manifest-persisted-fields", nil)
		promotionTestWriteJob(t, d, job)
		a := promotionTestPersistAssessment(t, d, job, stateSuccess)
		job.AssessmentID, job.AssessmentHash = a.ID, a.AssessmentHash
		promotionTestWriteJob(t, d, job)

		code, raw := promotionTestPostPlan(t, h, client.PromotionPlanRequest{Source: "data@staging", Destination: "data@production"})
		if code != http.StatusOK {
			t.Fatalf("plan status=%d body=%s", code, raw)
		}
		plan := promotionTestDecodePlan(t, raw)
		pj := plan.Provenance.ProducerJobs[0]
		if pj.AssessmentOrigin != client.AssessmentOriginPersisted ||
			pj.AssessmentID != a.ID || pj.AssessmentHash != a.AssessmentHash ||
			pj.Classification != assessment.ClassificationProductionReady || !pj.ProductionEligible {
			t.Fatalf("persisted producer assessment fields = %+v", pj)
		}
		doc := promotionTestReportMap(t, plan)
		prov := doc["provenance"].(map[string]any)
		jobDoc := prov["producerJobs"].([]any)[0].(map[string]any)
		if jobDoc["assessmentOrigin"] != client.AssessmentOriginPersisted ||
			jobDoc["assessmentId"] != a.ID || jobDoc["assessmentHash"] != a.AssessmentHash ||
			jobDoc["classification"] != assessment.ClassificationProductionReady ||
			jobDoc["productionEligible"] != true {
			t.Fatalf("persisted producer assessment JSON = %v", jobDoc)
		}
	})

	t.Run("legacy_derived", func(t *testing.T) {
		d, h, _, source := promotionEligibilityFixture(t)
		job := promotionTestJobRec("job-assess-fields-legacy", "train", source.ID, "manifest-legacy-fields", nil)
		promotionTestWriteJob(t, d, job)

		code, raw := promotionTestPostPlan(t, h, client.PromotionPlanRequest{Source: "data@staging", Destination: "data@production"})
		if code != http.StatusOK {
			t.Fatalf("plan status=%d body=%s", code, raw)
		}
		plan := promotionTestDecodePlan(t, raw)
		pj := plan.Provenance.ProducerJobs[0]
		if pj.AssessmentOrigin != client.AssessmentOriginLegacyDerived ||
			pj.AssessmentID != "" || pj.AssessmentHash != "" ||
			pj.Classification != assessment.ClassificationProductionReady || !pj.ProductionEligible {
			t.Fatalf("legacy producer assessment fields = %+v", pj)
		}
	})

	t.Run("non_terminal_omits_assessment", func(t *testing.T) {
		d, h, _, source := promotionEligibilityFixture(t)
		job := promotionTestJobRec("job-assess-fields-running", "train", source.ID, "manifest-running-fields", nil)
		job.State = stateRunning
		job.Finished = ""
		promotionTestWriteJob(t, d, job)

		code, raw := promotionTestPostPlan(t, h, client.PromotionPlanRequest{Source: "data@staging", Destination: "data@production"})
		if code != http.StatusOK {
			t.Fatalf("plan status=%d body=%s", code, raw)
		}
		plan := promotionTestDecodePlan(t, raw)
		pj := plan.Provenance.ProducerJobs[0]
		if pj.AssessmentOrigin != "" || pj.AssessmentID != "" || pj.AssessmentHash != "" ||
			pj.Classification != "" || pj.ProductionEligible {
			t.Fatalf("running producer assessment fields = %+v", pj)
		}
		doc := promotionTestReportMap(t, plan)
		prov := doc["provenance"].(map[string]any)
		jobDoc := prov["producerJobs"].([]any)[0].(map[string]any)
		for _, key := range []string{"assessmentOrigin", "assessmentId", "assessmentHash", "classification"} {
			if _, ok := jobDoc[key]; ok {
				t.Fatalf("running producer JSON unexpectedly has %s: %v", key, jobDoc)
			}
		}
		if jobDoc["productionEligible"] != false {
			t.Fatalf("running producer productionEligible = %v", jobDoc["productionEligible"])
		}
	})
}

func TestPromotionDestinationPolicyMatrix(t *testing.T) {
	t.Run("environment require forbids explicit override", func(t *testing.T) {
		d, h, base, source := promotionEligibilityFixture(t)
		promotionTestSetPartialFailedProducer(t, d, source.ID, "job-policy-deny")
		ws := promotionPolicyWorkspace(client.WorkspacePromotionPolicy{ValidationPolicy: "require", AllowOverride: false})
		if _, err := d.putWorkspace(ws); err != nil {
			t.Fatalf("put workspace: %v", err)
		}
		code, raw := promotionTestPostPlan(t, h, client.PromotionPlanRequest{
			Source: "data@staging", Destination: "data@production", ValidationPolicy: promotion.PolicyAdvisory,
		})
		if code != http.StatusOK {
			t.Fatalf("plan status=%d body=%s", code, raw)
		}
		plan := promotionTestDecodePlan(t, raw)
		if plan.ValidationPolicy != promotion.PolicyRequire || plan.Applyable {
			t.Fatalf("require floor plan = %+v", plan)
		}
		body, _ := json.Marshal(map[string]any{
			"source": "data@staging", "destination": "data@production",
			"override": map[string]any{"actor": "ops", "reason": "emergency recovery"},
		})
		code, raw = promotionTestPostPlanRaw(t, h, string(body))
		if code != http.StatusForbidden || promotionTestDecodeErr(t, raw).Code != "promotion_override_not_allowed" {
			t.Fatalf("override denial = %d %s", code, raw)
		}
		code, raw = promotionTestPostApplyRawJSON(t, h, map[string]any{
			"source": "data@staging", "destination": "data@production",
			"expectedDestinationHead": base.ID, "idempotencyKey": "policy-deny-key",
			"override": map[string]any{"actor": "ops", "reason": "emergency recovery"},
		})
		if code != http.StatusForbidden || promotionTestDecodeErr(t, raw).Code != "promotion_override_not_allowed" {
			t.Fatalf("override apply denial = %d %s", code, raw)
		}
	})

	t.Run("environment require allows audited explicit override", func(t *testing.T) {
		d, h, base, source := promotionEligibilityFixture(t)
		promotionTestSetPartialFailedProducer(t, d, source.ID, "job-policy-allow")
		ws := promotionPolicyWorkspace(client.WorkspacePromotionPolicy{ValidationPolicy: "require", AllowOverride: true})
		if _, err := d.putWorkspace(ws); err != nil {
			t.Fatalf("put workspace: %v", err)
		}
		override := &client.PromotionOverrideRequest{Actor: "release-eng", Reason: "emergency recovery under allowed policy"}
		code, raw := promotionTestPostPlan(t, h, client.PromotionPlanRequest{
			Source: "data@staging", Destination: "data@production", Override: override,
		})
		if code != http.StatusOK {
			t.Fatalf("override plan status=%d body=%s", code, raw)
		}
		plan := promotionTestDecodePlan(t, raw)
		if !plan.Applyable || plan.ValidationPolicy != promotion.PolicyRequire ||
			plan.Validation.Override == nil || !plan.Validation.Override.Applied ||
			!plan.Validation.Override.PolicyAllowed || plan.Validation.Override.PolicySource != "destination_environment" {
			t.Fatalf("allowed override plan = applyable=%t validation=%+v", plan.Applyable, plan.Validation)
		}
		key := "policy-allow-key"
		code, raw = promotionTestPostApplyRawJSON(t, h, map[string]any{
			"source": "data@staging", "destination": "data@production",
			"expectedDestinationHead": base.ID, "validationPolicy": promotion.PolicyRequire,
			"idempotencyKey": key, "expectedPlanHash": plan.PlanHash,
			"override": map[string]any{"actor": override.Actor, "reason": override.Reason},
		})
		if code != http.StatusOK {
			t.Fatalf("override apply status=%d body=%s", code, raw)
		}
		rec := promotionTestDecodeRecord(t, raw)
		if rec.Status != promotion.StatusCompleted || rec.Validation.Override == nil ||
			!rec.Validation.Override.PolicyAllowed || rec.Validation.Override.PolicySource != "destination_environment" {
			t.Fatalf("allowed override record = %+v", rec.Validation)
		}
		if head, _ := d.store.BranchHead("data", "production"); head != source.ID {
			t.Fatalf("allowed override head = %q, want %s", head, source.ID)
		}
	})

	t.Run("environment advisory overrides failed validation without override request", func(t *testing.T) {
		d, h, _, source := promotionEligibilityFixture(t)
		promotionTestSetPartialFailedProducer(t, d, source.ID, "job-policy-advisory")
		ws := promotionPolicyWorkspace(client.WorkspacePromotionPolicy{ValidationPolicy: "advisory", AllowOverride: false})
		if _, err := d.putWorkspace(ws); err != nil {
			t.Fatalf("put workspace: %v", err)
		}
		code, raw := promotionTestPostPlan(t, h, client.PromotionPlanRequest{
			Source: "data@staging", Destination: "data@production",
		})
		if code != http.StatusOK {
			t.Fatalf("advisory plan status=%d body=%s", code, raw)
		}
		plan := promotionTestDecodePlan(t, raw)
		if plan.ValidationPolicy != promotion.PolicyAdvisory || !plan.Applyable ||
			!plan.Validation.Overridden || plan.Validation.Override != nil {
			t.Fatalf("advisory plan = %+v", plan)
		}
		if plan.Provenance.ProducerJobs[0].Eligible {
			t.Fatalf("advisory policy erased ineligible producer evidence: %+v", plan.Provenance.ProducerJobs[0])
		}
	})

	t.Run("explicit commit and bare destination resolve environment policy once", func(t *testing.T) {
		d, h, base, source := promotionEligibilityFixture(t)
		promotionTestSetPartialFailedProducer(t, d, source.ID, "job-policy-bare")
		ws := promotionPolicyWorkspace(client.WorkspacePromotionPolicy{ValidationPolicy: "advisory", AllowOverride: false})
		if _, err := d.putWorkspace(ws); err != nil {
			t.Fatalf("put workspace: %v", err)
		}
		req := promotionApplyRequest(source.ID, "production", base.ID, "bare-explicit-policy-key")
		req.ValidationPolicy = ""
		code, raw := promotionTestPostApply(t, h, req)
		if code != http.StatusOK {
			t.Fatalf("apply status=%d body=%s", code, raw)
		}
		rec := promotionTestDecodeRecord(t, raw)
		if rec.Status != promotion.StatusCompleted || rec.Validation.Policy != promotion.PolicyAdvisory ||
			!rec.Validation.Overridden {
			t.Fatalf("apply record = %+v validation=%+v", rec, rec.Validation)
		}
		wantHash, err := promotion.RequestHash(promotion.RequestIdentity{
			Action:                  promotion.ActionPromote,
			Source:                  source.ID,
			Destination:             "production",
			ExpectedDestinationHead: base.ID,
			ValidationPolicy:        promotion.PolicyAdvisory,
		})
		if err != nil {
			t.Fatal(err)
		}
		if rec.RequestHash != wantHash {
			t.Fatalf("requestHash = %q, want resolved-policy identity %q", rec.RequestHash, wantHash)
		}
	})

	t.Run("advisory with requireContracts still forbids override", func(t *testing.T) {
		d, h, _, source := promotionEligibilityFixture(t)
		promotionTestSetPartialFailedProducer(t, d, source.ID, "job-policy-contracts")
		ws := promotionPolicyWorkspace(client.WorkspacePromotionPolicy{
			ValidationPolicy: "advisory", RequireContracts: true, AllowOverride: false,
		})
		if _, err := d.putWorkspace(ws); err != nil {
			t.Fatalf("put workspace: %v", err)
		}
		body, _ := json.Marshal(map[string]any{
			"source": "data@staging", "destination": "data@production",
			"override": map[string]any{"actor": "ops", "reason": "override contracts"},
		})
		code, raw := promotionTestPostPlanRaw(t, h, string(body))
		if code != http.StatusForbidden || promotionTestDecodeErr(t, raw).Code != "promotion_override_not_allowed" {
			t.Fatalf("requireContracts override = %d %s", code, raw)
		}
	})

	t.Run("environment allowEmpty is inherited", func(t *testing.T) {
		d, h, _, _ := promotionEligibilityFixture(t)
		ws := promotionPolicyWorkspace(client.WorkspacePromotionPolicy{ValidationPolicy: "advisory", AllowEmpty: true})
		if _, err := d.putWorkspace(ws); err != nil {
			t.Fatalf("put workspace: %v", err)
		}
		empty := promotionTestCommit(t, d, "data", "empty", promotionCommitOpts{Empty: true})
		promotionTestBranch(t, d, "data", "empty", empty.ID)
		code, raw := promotionTestPostPlan(t, h, client.PromotionPlanRequest{
			Source: "data@empty", Destination: "data@production",
		})
		if code != http.StatusOK {
			t.Fatalf("empty plan status=%d body=%s", code, raw)
		}
		plan := promotionTestDecodePlan(t, raw)
		if !plan.AllowEmpty || !plan.Applyable {
			t.Fatalf("empty environment allowEmpty plan = %+v", plan)
		}
	})
}

func TestPromotionPersistedAssessmentQualityAnchorTamper(t *testing.T) {
	d, h, base, source := promotionEligibilityFixture(t)
	rec, _ := promotionTestQualityEvidenceJob(t, d, "job-anchor", "train", source.ID, true)
	report, err := quality.LoadReport(d.jobDir(rec.ID))
	if err != nil {
		t.Fatal(err)
	}
	reportHash, err := quality.ReportHash(report)
	if err != nil {
		t.Fatal(err)
	}
	lifecycle := assessment.LifecycleFinished
	sealed := assessment.Assessment{
		SchemaVersion: assessment.SchemaVersion,
		RulesVersion:  assessment.RulesVersion,
		AssessedAt:    rec.Finished,
		Subject: assessment.Subject{
			Repo: rec.Pipeline, Pipeline: rec.Pipeline, PipelineVersion: rec.Version,
			SpecCommit: rec.SpecCommit, JobID: rec.ID, OutputCommit: rec.OutputCommit,
			ExecutionPlanHash: rec.ExecutionPlanHash, ManifestID: rec.Manifest.ID,
		},
		Execution: assessment.Execution{State: assessment.ExecutionSuccess, Outcome: assessment.OutcomeSuccess},
		Quality: assessment.Quality{
			Declared: true, Required: true, EvidenceState: assessment.QualityPassed,
			ReportHash: &reportHash, FailedChecks: []string{},
		},
		PublicationPolicy: assessment.PublicationPolicy{RequireValidEvidence: true, QualityRequired: true, PartialOutputPolicy: "none"},
		Publication:       assessment.Publication{Outcome: "published", OutputCommitLifecycle: &lifecycle},
		Evidence:          assessment.Evidence{Complete: true, Gaps: []assessment.Gap{}},
	}
	sealed.SetClassificationHints(false, false, false)
	assessment.Classify(&sealed)
	sealed.Normalize()
	if err := sealed.Seal(); err != nil {
		t.Fatal(err)
	}
	if _, err := assessment.Save(assessment.Root(d.state), &sealed); err != nil {
		t.Fatal(err)
	}
	code, raw := promotionTestPostPlan(t, h, client.PromotionPlanRequest{Source: "data@staging", Destination: "data@production"})
	if code != http.StatusOK {
		t.Fatalf("plan status=%d body=%s", code, raw)
	}
	plan := promotionTestDecodePlan(t, raw)
	if !plan.Applyable {
		t.Fatalf("anchored assessment plan unexpectedly blocked: %+v", plan.Validation)
	}
	// Tamper the durable quality report after the assessment was sealed.
	report.Checks[0].Reason = "tampered after assessment"
	if err := quality.SaveReport(d.jobDir(rec.ID), report); err != nil {
		t.Fatal(err)
	}
	code, raw = promotionTestPostPlan(t, h, client.PromotionPlanRequest{Source: "data@staging", Destination: "data@production", MaxDiffFiles: promotion.DefaultMaxDiffFiles})
	if code != http.StatusOK {
		t.Fatalf("tampered plan status=%d body=%s", code, raw)
	}
	plan = promotionTestDecodePlan(t, raw)
	if plan.Applyable || len(plan.Blocking) == 0 {
		t.Fatalf("tampered report after assessment was not blocked: %+v", plan.Validation)
	}
	pj := plan.Provenance.ProducerJobs[0]
	if pj.Eligible || !promotionTestContains(pj.BlockingReasons, "quality_evidence_mismatched_hash") {
		t.Fatalf("tampered anchor producer = %+v", pj)
	}
	_ = base
}
