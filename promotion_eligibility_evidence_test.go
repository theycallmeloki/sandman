package main

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"sandman/client"
	"sandman/internal/project"
	"sandman/internal/promotion"
	"sandman/internal/quality"
)

func promotionEligibilityFixture(t *testing.T) (*daemon, http.Handler, client.Commit, client.Commit) {
	t.Helper()
	d := newExplainTestDaemon(t)
	d.name = "promo-evidence-test"
	base := promotionTestCommit(t, d, "data", "master", promotionCommitOpts{Writes: map[string]string{"base.txt": "base"}})
	promotionTestBranch(t, d, "data", "production", base.ID)
	promotionTestBranch(t, d, "data", "staging", base.ID)
	source := promotionTestCommit(t, d, "data", "staging", promotionCommitOpts{Writes: map[string]string{"out.txt": "partial"}})
	return d, promotionTestHandler(d), base, source
}

func promotionTestPostPlanRawJSON(t *testing.T, h http.Handler, body map[string]any) (int, []byte) {
	t.Helper()
	b, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	return promotionTestPostPlanRaw(t, h, string(b))
}

func promotionTestPostApplyRawJSON(t *testing.T, h http.Handler, body map[string]any) (int, []byte) {
	t.Helper()
	b, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	return promotionTestPostApplyRaw(t, h, string(b))
}

func promotionTestReportMap(t *testing.T, v any) map[string]any {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func promotionTestContains(values []string, want string) bool {
	for _, v := range values {
		if v == want {
			return true
		}
	}
	return false
}

func promotionTestSetPartialFailedProducer(t *testing.T, d *daemon, sourceCommit, jobID string) *jobRec {
	t.Helper()
	rec := promotionTestJobRec(jobID, "train", sourceCommit, "manifest-"+jobID, nil)
	rec.State = stateFailure
	rec.Reason = "datum failed"
	rec.DatumIDs = []string{"datum-ok", "datum-fail"}
	rec.DatumStates = map[string]string{"datum-ok": stateSuccess, "datum-fail": stateFailure}
	rec.Processed = 1
	rec.Failed = 1
	rec.Manifest.State = stateFailure
	// No quality declaration/report: quality evidence is absent.
	rec.Quality = nil
	rec.QualityContract = nil
	promotionTestWriteJob(t, d, rec)
	return rec
}

func TestFourthAuditC1PromotionFailedProducerFixtureBlockedByDefault(t *testing.T) {
	d, h, base, source := promotionEligibilityFixture(t)
	job := promotionTestSetPartialFailedProducer(t, d, source.ID, "job-partial")

	code, raw := promotionTestPostPlan(t, h, client.PromotionPlanRequest{Source: "data@staging", Destination: "data@production"})
	if code != http.StatusOK {
		t.Fatalf("plan status=%d body=%s", code, raw)
	}
	plan := promotionTestDecodePlan(t, raw)
	if plan.Applyable || plan.Validation.Outcome != promotion.OutcomeFailed {
		t.Fatalf("failed-producer plan = applyable=%t validation=%+v blocking=%+v", plan.Applyable, plan.Validation, plan.Blocking)
	}
	if len(plan.Validation.Checks) != 1 {
		t.Fatalf("validation checks = %+v", plan.Validation.Checks)
	}
	pc := plan.Validation.Checks[0]
	if pc.ID != "producer:"+job.ID || pc.Kind != "producer" || !pc.Required || pc.Status != promotion.OutcomeFailed ||
		!strings.Contains(pc.Reason, "producer_failed") || !strings.Contains(pc.Reason, "partial_output") ||
		!strings.Contains(pc.Reason, "quality evidence absent") {
		t.Fatalf("producer eligibility check = %+v", pc)
	}
	if len(plan.Blocking) != 1 || plan.Blocking[0].Code != "validation_failed" ||
		len(plan.Blocking[0].Reasons) == 0 || !promotionTestContains(plan.Blocking[0].CheckIDs, "producer:"+job.ID) ||
		plan.Blocking[0].ProducerJobID != job.ID {
		t.Fatalf("blocking = %+v", plan.Blocking)
	}
	if len(plan.Provenance.ProducerJobs) != 1 {
		t.Fatalf("producer jobs = %+v", plan.Provenance.ProducerJobs)
	}
	pj := plan.Provenance.ProducerJobs[0]
	if pj.State != stateFailure || !pj.PartialOutput || pj.Eligible ||
		pj.Datums.Total != 2 || pj.Datums.Processed != 1 || pj.Datums.Failed != 1 ||
		pj.QualityState != quality.OutcomeAbsentPolicy ||
		!promotionTestContains(pj.BlockingReasons, "producer_failed") ||
		!promotionTestContains(pj.BlockingReasons, "partial_output") {
		t.Fatalf("producer eligibility evidence = %+v", pj)
	}

	// JSON contract: structured producer state, datum counts, reasons, and
	// blocking reasons are present with stable field names.
	doc := promotionTestReportMap(t, plan)
	prov := doc["provenance"].(map[string]any)
	jobDoc := prov["producerJobs"].([]any)[0].(map[string]any)
	if jobDoc["state"] != stateFailure || jobDoc["partialOutput"] != true || jobDoc["eligible"] != false {
		t.Fatalf("producer JSON state = %v", jobDoc)
	}
	datums := jobDoc["datums"].(map[string]any)
	if datums["total"] != float64(2) || datums["processed"] != float64(1) || datums["failed"] != float64(1) {
		t.Fatalf("producer datums JSON = %v", datums)
	}
	reasons, ok := jobDoc["blockingReasons"].([]any)
	if !ok || len(reasons) == 0 {
		t.Fatalf("producer blockingReasons JSON = %v", jobDoc["blockingReasons"])
	}
	blockDoc := doc["blocking"].([]any)[0].(map[string]any)
	if _, ok := blockDoc["reasons"].([]any); !ok {
		t.Fatalf("blocking JSON missing structured reasons: %v", blockDoc)
	}

	// Apply under default require refuses without moving the branch or
	// creating a delivery.
	code, raw = promotionTestPostApply(t, h, promotionApplyRequest("data@staging", "data@production", base.ID, "c1-failed-producer"))
	if code != http.StatusUnprocessableEntity {
		t.Fatalf("apply status=%d body=%s", code, raw)
	}
	body := promotionTestDecodeErr(t, raw)
	if body.Code != "validation_failed" || len(body.Blocking) == 0 ||
		!promotionTestContains(body.Blocking[0].CheckIDs, "producer:"+job.ID) || len(body.Blocking[0].Reasons) == 0 {
		t.Fatalf("apply error = %+v", body)
	}
	if head, _ := d.store.BranchHead("data", "production"); head != base.ID {
		t.Fatalf("failed producer moved production head to %q", head)
	}
	if _, ok := d.loadCommitDelivery(publicationKey("data", "production", source.ID)); ok {
		t.Fatal("failed producer created a delivery")
	}
}

func TestFourthAuditC1PromotionProducerEligibilityStateMatrix(t *testing.T) {
	type tc struct {
		name         string
		setup        func(t *testing.T, d *daemon, sourceCommit, jobID string) *jobRec
		wantApply    bool
		wantOutcome  string
		wantBlocking string
		wantReasons  []string
		wantQuality  string
	}
	cases := []tc{
		{
			name: "success",
			setup: func(t *testing.T, d *daemon, sourceCommit, jobID string) *jobRec {
				rec := promotionTestJobRec(jobID, "train", sourceCommit, "manifest-"+jobID, nil)
				promotionTestWriteJob(t, d, rec)
				return rec
			},
			wantApply:   true,
			wantOutcome: promotion.OutcomeSkipped,
			wantQuality: quality.OutcomeAbsentPolicy,
		},
		{
			name: "failure-partial",
			setup: func(t *testing.T, d *daemon, sourceCommit, jobID string) *jobRec {
				return promotionTestSetPartialFailedProducer(t, d, sourceCommit, jobID)
			},
			wantOutcome:  promotion.OutcomeFailed,
			wantBlocking: "validation_failed",
			wantReasons:  []string{"producer_failed", "partial_output"},
			wantQuality:  quality.OutcomeAbsentPolicy,
		},
		{
			name: "killed",
			setup: func(t *testing.T, d *daemon, sourceCommit, jobID string) *jobRec {
				rec := promotionTestJobRec(jobID, "train", sourceCommit, "manifest-"+jobID, nil)
				rec.State = stateKilled
				rec.OutputCommit = sourceCommit
				rec.DatumIDs = []string{"d1"}
				rec.DatumStates = map[string]string{"d1": stateSuccess}
				rec.Processed = 1
				promotionTestWriteJob(t, d, rec)
				return rec
			},
			wantOutcome:  promotion.OutcomeFailed,
			wantBlocking: "validation_failed",
			wantReasons:  []string{"producer_killed"},
			wantQuality:  quality.OutcomeAbsentPolicy,
		},
		{
			name: "running",
			setup: func(t *testing.T, d *daemon, sourceCommit, jobID string) *jobRec {
				rec := promotionTestJobRec(jobID, "train", sourceCommit, "manifest-"+jobID, nil)
				rec.State = stateRunning
				rec.OutputCommit = sourceCommit
				rec.DatumIDs = []string{"d1"}
				rec.DatumStates = map[string]string{"d1": "running"}
				promotionTestWriteJob(t, d, rec)
				return rec
			},
			wantOutcome:  promotion.OutcomeUnavailable,
			wantBlocking: "validation_unavailable",
			wantReasons:  []string{"producer_running"},
			wantQuality:  quality.OutcomeAbsentPolicy,
		},
		{
			name: "queued",
			setup: func(t *testing.T, d *daemon, sourceCommit, jobID string) *jobRec {
				rec := promotionTestJobRec(jobID, "train", sourceCommit, "manifest-"+jobID, nil)
				rec.State = stateQueued
				rec.OutputCommit = sourceCommit
				rec.DatumIDs = []string{"d1"}
				rec.DatumStates = map[string]string{"d1": "queued"}
				promotionTestWriteJob(t, d, rec)
				return rec
			},
			wantOutcome:  promotion.OutcomeUnavailable,
			wantBlocking: "validation_unavailable",
			wantReasons:  []string{"producer_queued"},
			wantQuality:  quality.OutcomeAbsentPolicy,
		},
		{
			name: "quality-rejected",
			setup: func(t *testing.T, d *daemon, sourceCommit, jobID string) *jobRec {
				rec := promotionTestJobRec(jobID, "train", sourceCommit, "manifest-"+jobID, nil)
				rec.State = stateFailure
				rec.Quality = &client.JobQuality{State: client.QualityStateFailed, Passed: false}
				promotionTestWriteJob(t, d, rec)
				return rec
			},
			wantOutcome:  promotion.OutcomeFailed,
			wantBlocking: "validation_failed",
			wantReasons:  []string{"producer_failed", "quality_rejected"},
			wantQuality:  quality.OutcomeUnavailable,
		},
		{
			name: "missing-evidence",
			setup: func(t *testing.T, d *daemon, sourceCommit, jobID string) *jobRec {
				rec := promotionTestJobRec(jobID, "train", sourceCommit, "", nil)
				rec.Manifest = nil
				promotionTestWriteJob(t, d, rec)
				return rec
			},
			wantOutcome:  promotion.OutcomeUnavailable,
			wantBlocking: "validation_unavailable",
			wantReasons:  []string{"manifest_missing"},
			wantQuality:  quality.OutcomeAbsentPolicy,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d, h, base, source := promotionEligibilityFixture(t)
			job := tc.setup(t, d, source.ID, "job-"+tc.name)
			code, raw := promotionTestPostPlan(t, h, client.PromotionPlanRequest{Source: "data@staging", Destination: "data@production"})
			if code != http.StatusOK {
				t.Fatalf("plan status=%d body=%s", code, raw)
			}
			plan := promotionTestDecodePlan(t, raw)
			if plan.Applyable != tc.wantApply || plan.Validation.Outcome != tc.wantOutcome {
				t.Fatalf("plan applyable=%t outcome=%s, want applyable=%t outcome=%s validation=%+v blocking=%+v",
					plan.Applyable, plan.Validation.Outcome, tc.wantApply, tc.wantOutcome, plan.Validation, plan.Blocking)
			}
			if tc.wantBlocking != "" {
				if len(plan.Blocking) != 1 || plan.Blocking[0].Code != tc.wantBlocking {
					t.Fatalf("blocking = %+v, want %s", plan.Blocking, tc.wantBlocking)
				}
			}
			pj := plan.Provenance.ProducerJobs[0]
			if pj.JobID != job.ID || pj.QualityState != tc.wantQuality {
				t.Fatalf("producer = %+v, want qualityState %s", pj, tc.wantQuality)
			}
			if tc.wantApply && (!pj.Eligible || len(pj.BlockingReasons) != 0) {
				t.Fatalf("eligible producer = %+v", pj)
			}
			if !tc.wantApply && pj.Eligible {
				t.Fatalf("blocked producer marked eligible: %+v", pj)
			}
			for _, want := range tc.wantReasons {
				if !promotionTestContains(pj.BlockingReasons, want) {
					t.Fatalf("producer reasons = %v, want %q", pj.BlockingReasons, want)
				}
			}
			if !tc.wantApply {
				code, raw = promotionTestPostApply(t, h, promotionApplyRequest("data@staging", "data@production", base.ID, "apply-"+tc.name))
				if code != http.StatusUnprocessableEntity {
					t.Fatalf("apply status=%d body=%s", code, raw)
				}
				if head, _ := d.store.BranchHead("data", "production"); head != base.ID {
					t.Fatalf("blocked producer moved head to %q", head)
				}
			}
		})
	}
}

func TestFourthAuditC1PromotionAuditedOverride(t *testing.T) {
	d, h, base, source := promotionEligibilityFixture(t)
	job := promotionTestSetPartialFailedProducer(t, d, source.ID, "job-override")

	// Invalid override (missing actor/reason) is denied at plan and apply.
	for _, override := range []any{
		map[string]any{"actor": "release-eng", "reason": "   "},
		map[string]any{"actor": "", "reason": "emergency recovery"},
	} {
		code, raw := promotionTestPostPlanRawJSON(t, h, map[string]any{
			"source": "data@staging", "destination": "data@production", "override": override,
		})
		if code != http.StatusBadRequest || promotionTestDecodeErr(t, raw).Code != "invalid_override" {
			t.Fatalf("invalid override plan status=%d body=%s", code, raw)
		}
	}

	// Default plan remains blocked; explicit override makes it applyable and
	// records actor/reason/applied/overridden checks.
	code, raw := promotionTestPostPlan(t, h, client.PromotionPlanRequest{Source: "data@staging", Destination: "data@production"})
	if code != http.StatusOK {
		t.Fatalf("default plan status=%d body=%s", code, raw)
	}
	blocked := promotionTestDecodePlan(t, raw)
	if blocked.Applyable || blocked.Validation.Override != nil {
		t.Fatalf("default plan unexpectedly overridden: %+v", blocked.Validation)
	}

	override := &client.PromotionOverrideRequest{Actor: "release-eng", Reason: "recover partial staging output after failed datum"}
	code, raw = promotionTestPostPlan(t, h, client.PromotionPlanRequest{
		Source: "data@staging", Destination: "data@production", Override: override,
	})
	if code != http.StatusOK {
		t.Fatalf("override plan status=%d body=%s", code, raw)
	}
	plan := promotionTestDecodePlan(t, raw)
	if !plan.Applyable || !plan.Validation.Overridden || len(plan.Blocking) != 0 ||
		plan.Validation.Outcome != promotion.OutcomeFailed || plan.Validation.Override == nil {
		t.Fatalf("override plan = applyable=%t validation=%+v blocking=%+v", plan.Applyable, plan.Validation, plan.Blocking)
	}
	if plan.Validation.Override.Actor != override.Actor || plan.Validation.Override.Reason != override.Reason ||
		!plan.Validation.Override.Applied || !promotionTestContains(plan.Validation.Override.OverriddenChecks, "producer:"+job.ID) {
		t.Fatalf("override evidence = %+v", plan.Validation.Override)
	}
	if !promotionTestContains(plan.Provenance.ProducerJobs[0].BlockingReasons, "producer_failed") {
		t.Fatalf("override erased producer evidence: %+v", plan.Provenance.ProducerJobs[0])
	}
	if !promotionTestContainsSubstring(plan.Warnings, "override applied") || !promotionTestContainsSubstring(plan.Warnings, override.Actor) {
		t.Fatalf("override warnings = %v", plan.Warnings)
	}

	// Apply without override still refuses.
	code, raw = promotionTestPostApply(t, h, promotionApplyRequest("data@staging", "data@production", base.ID, "override-denied-key"))
	if code != http.StatusUnprocessableEntity || promotionTestDecodeErr(t, raw).Code != "validation_failed" {
		t.Fatalf("non-override apply status=%d body=%s", code, raw)
	}

	// Invalid override on apply refuses before audit reservation/mutation.
	code, raw = promotionTestPostApplyRawJSON(t, h, map[string]any{
		"source": "data@staging", "destination": "data@production",
		"expectedDestinationHead": base.ID, "validationPolicy": promotion.PolicyRequire,
		"idempotencyKey": "override-invalid-key",
		"override":       map[string]any{"actor": "release-eng"},
	})
	if code != http.StatusBadRequest || promotionTestDecodeErr(t, raw).Code != "invalid_override" {
		t.Fatalf("invalid override apply status=%d body=%s", code, raw)
	}
	if _, ok, _ := d.loadPromotionRecord(promotion.PromotionID("override-invalid-key")); ok {
		t.Fatal("invalid override created an audit record")
	}

	// Valid override applies, persists actor/reason in the audit manifest,
	// and moves the branch.
	key := "override-allowed-key"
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
	if rec.Status != promotion.StatusCompleted || !rec.Result.BranchMoved ||
		!rec.Validation.Overridden || rec.Validation.Override == nil ||
		rec.Validation.Override.Actor != override.Actor || rec.Validation.Override.Reason != override.Reason ||
		!rec.Validation.Override.Applied {
		t.Fatalf("override record = %+v validation=%+v", rec, rec.Validation)
	}
	if head, _ := d.store.BranchHead("data", "production"); head != source.ID {
		t.Fatalf("override apply head = %q, want %s", head, source.ID)
	}
	auditRaw, err := os.ReadFile(filepath.Join(d.state, "promotions", rec.ID+".json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"override"`, override.Actor, override.Reason, `"applied": true`} {
		if !strings.Contains(string(auditRaw), want) {
			t.Fatalf("audit manifest missing %q:\n%s", want, auditRaw)
		}
	}

	// Reusing the key with a different override request is an idempotency
	// conflict, not a silent replay.
	code, raw = promotionTestPostApplyRawJSON(t, h, map[string]any{
		"source": "data@staging", "destination": "data@production",
		"expectedDestinationHead": base.ID, "validationPolicy": promotion.PolicyRequire,
		"idempotencyKey": key,
		"override":       map[string]any{"actor": "other-actor", "reason": "different"},
	})
	if code != http.StatusConflict || promotionTestDecodeErr(t, raw).Code != "idempotency_conflict" {
		t.Fatalf("override replay conflict status=%d body=%s", code, raw)
	}
}

func promotionTestQualityEvidenceJob(t *testing.T, d *daemon, id, pipeline, sourceCommit string, passed bool) (*jobRec, quality.Report) {
	t.Helper()
	rec := promotionTestJobRec(id, pipeline, sourceCommit, "manifest-"+id, nil)
	identity := &client.ExecutionIdentity{
		PipelineVersion: rec.Version, SpecCommit: rec.SpecCommit,
		TransformHash: "transform-" + pipeline, ImageDigest: "sha256:" + strings.Repeat("a", 64),
		ExecutionConfigHash: "cfg-" + pipeline,
	}
	rec.ExecutionIdentity = identity
	q := &project.Quality{MinFiles: new(1), RequiredPaths: []string{"result.txt"}}
	policyHash, err := quality.PolicyHash(q)
	if err != nil {
		t.Fatal(err)
	}
	status := quality.StatusPassed
	repPassed := passed
	reason := "quality check passed"
	if !passed {
		status = quality.StatusFailed
		reason = "output has too few files"
	}
	report := quality.Report{
		SchemaVersion: quality.SchemaVersion,
		JobID:         id,
		Pipeline:      pipeline,
		OutputCommit:  sourceCommit,
		Passed:        passed,
		Checks: []quality.CheckResult{{
			Name: "requiredPaths", Type: quality.TypeBuiltin, Status: status, Passed: repPassed, Reason: reason,
		}},
	}
	contract := &quality.Contract{
		SchemaVersion:        quality.ContractSchemaVersion,
		Required:             true,
		PolicyHash:           policyHash,
		JobID:                id,
		Pipeline:             pipeline,
		PipelineVersion:      rec.Version,
		SpecCommit:           rec.SpecCommit,
		OutputCommit:         sourceCommit,
		ExecutionPlanHash:    rec.ExecutionPlanHash,
		ExecutionIdentityKey: identity.Key(),
	}
	if err := quality.PrepareContract(contract, &report); err != nil {
		t.Fatal(err)
	}
	if err := quality.SaveReport(d.jobDir(id), report); err != nil {
		t.Fatal(err)
	}
	if err := quality.SaveProtectedReport(d.state, id, report); err != nil {
		t.Fatal(err)
	}
	rec.QualityContract = contract
	state := client.QualityStatePassed
	if !passed {
		state = client.QualityStateFailed
	}
	rec.Quality = &client.JobQuality{State: state, Passed: passed, ReportAvailable: true}
	promotionTestWriteJob(t, d, rec)
	return rec, report
}

func TestFourthAuditC2PromotionQualityContractPersistedAndPlanEvidence(t *testing.T) {
	d, h, base, source := promotionEligibilityFixture(t)
	rec, _ := promotionTestQualityEvidenceJob(t, d, "job-qpass", "train", source.ID, true)

	// The quality evaluation hook binds/persists the expected contract on the
	// job record, report, and protected durable copy.
	dHook, _, baseHook, sourceHook := promotionEligibilityFixture(t)
	outDir := filepath.Join(t.TempDir(), "out")
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outDir, "result.txt"), []byte("ok"), 0o644); err != nil {
		t.Fatal(err)
	}
	pl := pipelineRec{
		Pipeline: client.Pipeline{
			Name:    "hook-pipe",
			Quality: json.RawMessage(`{"minFiles":1,"requiredPaths":["result.txt"]}`),
		},
		Version: 3,
	}
	hookRec := &jobRec{
		ID: "job-hook", Pipeline: "hook-pipe", State: stateSuccess, Version: 3, SpecCommit: "spec-3",
		OutputCommit: sourceHook.ID,
		ExecutionIdentity: &client.ExecutionIdentity{
			PipelineVersion: 3, SpecCommit: "spec-3", TransformHash: "t", ImageDigest: "sha256:" + strings.Repeat("b", 64), ExecutionConfigHash: "c",
		},
	}
	hookReport, err := (daemonJobQualityEvaluator{d: dHook}).EvaluateJobQuality(pl, hookRec, outDir)
	if err != nil {
		t.Fatalf("evaluate quality hook: %v", err)
	}
	if !hookReport.Passed {
		t.Fatalf("hook report failed: %+v", hookReport)
	}
	if hookRec.QualityContract == nil {
		t.Fatal("hook did not set rec.QualityContract")
	}
	hc := hookRec.QualityContract
	if !hc.Required || len(hc.PolicyHash) != 64 || len(hc.ReportHash) != 64 || hc.Outcome != quality.OutcomePassed ||
		hc.JobID != "job-hook" || hc.Pipeline != "hook-pipe" || hc.PipelineVersion != 3 ||
		hc.SpecCommit != "spec-3" || hc.OutputCommit != sourceHook.ID ||
		hc.ExecutionIdentityKey != hookRec.ExecutionIdentity.Key() {
		t.Fatalf("hook quality contract = %+v", hc)
	}
	if hookReport.Contract == nil || hookReport.Contract.ReportHash != hc.ReportHash || hookReport.Contract.PolicyHash != hc.PolicyHash {
		t.Fatalf("hook report contract = %+v", hookReport.Contract)
	}
	if err := quality.VerifyReportContract(hookReport); err != nil {
		t.Fatalf("verify hook report contract: %v", err)
	}
	loaded, err := quality.LoadReport(dHook.jobDir("job-hook"))
	if err != nil {
		t.Fatal(err)
	}
	if err := quality.VerifyReportContract(loaded); err != nil || loaded.Contract == nil || loaded.Contract.ReportHash != hc.ReportHash {
		t.Fatalf("reloaded report contract = %+v err=%v", loaded.Contract, err)
	}
	protected, err := quality.LoadProtectedReport(dHook.state, "job-hook")
	if err != nil || protected.Contract == nil || protected.Contract.ReportHash != hc.ReportHash {
		t.Fatalf("protected hook report = %+v err=%v", protected, err)
	}
	promotionTestWriteJob(t, dHook, hookRec)
	jobRaw, err := os.ReadFile(filepath.Join(dHook.jobDir("job-hook"), "job.json"))
	if err != nil {
		t.Fatal(err)
	}
	var jobDoc map[string]any
	if err := json.Unmarshal(jobRaw, &jobDoc); err != nil {
		t.Fatal(err)
	}
	qcDoc, ok := jobDoc["qualityContract"].(map[string]any)
	if !ok {
		t.Fatalf("job.json missing persisted qualityContract: %s", jobRaw)
	}
	for _, key := range []string{"required", "policyHash", "reportHash", "outcome", "jobId", "pipelineVersion", "specCommit", "outputCommit", "executionIdentityKey"} {
		if _, ok := qcDoc[key]; !ok {
			t.Fatalf("job.json qualityContract missing %q: %v", key, qcDoc)
		}
	}

	// Promotion plan carries the contract and verified hashes in producer
	// and validation evidence.
	code, raw := promotionTestPostPlan(t, h, client.PromotionPlanRequest{Source: "data@staging", Destination: "data@production"})
	if code != http.StatusOK {
		t.Fatalf("plan status=%d body=%s", code, raw)
	}
	plan := promotionTestDecodePlan(t, raw)
	if !plan.Applyable || plan.Validation.Outcome != promotion.OutcomePassed {
		t.Fatalf("passed quality plan = %+v", plan)
	}
	pj := plan.Provenance.ProducerJobs[0]
	if !pj.Eligible || pj.QualityState != quality.OutcomePassed || pj.QualityContract == nil ||
		pj.QualityContract.PolicyHash != rec.QualityContract.PolicyHash ||
		pj.QualityContract.ReportHash != rec.QualityContract.ReportHash {
		t.Fatalf("plan producer quality contract = %+v", pj)
	}
	if plan.Validation.Checks[0].Evidence.ReportHash != rec.QualityContract.ReportHash ||
		plan.Validation.Checks[0].Evidence.PolicyHash != rec.QualityContract.PolicyHash ||
		plan.Validation.Checks[0].Evidence.QualityState != quality.OutcomePassed {
		t.Fatalf("plan check evidence = %+v", plan.Validation.Checks[0].Evidence)
	}
	_ = base
	_ = baseHook
}

func TestFourthAuditC2PromotionEvidenceFailureTaxonomyAndApply(t *testing.T) {
	mutateCases := []struct {
		name       string
		mutate     func(t *testing.T, d *daemon, rec *jobRec, rep quality.Report)
		wantState  string
		wantReason string
		wantBlock  string
		wantApply  bool
	}{
		{
			name: "deleted-report",
			mutate: func(t *testing.T, d *daemon, rec *jobRec, rep quality.Report) {
				if err := os.Remove(quality.ReportPath(d.jobDir(rec.ID))); err != nil {
					t.Fatal(err)
				}
			},
			wantState: quality.OutcomeUnavailable, wantReason: "missing", wantBlock: "validation_unavailable",
		},
		{
			name: "corrupt-report",
			mutate: func(t *testing.T, d *daemon, rec *jobRec, rep quality.Report) {
				if err := os.WriteFile(quality.ReportPath(d.jobDir(rec.ID)), []byte("{not-json"), 0o644); err != nil {
					t.Fatal(err)
				}
			},
			wantState: quality.OutcomeUnavailable, wantReason: "unreadable", wantBlock: "validation_unavailable",
		},
		{
			name: "tampered-report-content",
			mutate: func(t *testing.T, d *daemon, rec *jobRec, rep quality.Report) {
				rep.Checks[0].Passed = false
				rep.Checks[0].Status = quality.StatusFailed
				rep.Checks[0].Reason = "tampered"
				if err := quality.SaveReport(d.jobDir(rec.ID), rep); err != nil {
					t.Fatal(err)
				}
			},
			wantState: quality.OutcomeMismatchedHash, wantReason: "hash mismatch", wantBlock: "validation_unavailable",
		},
		{
			name: "policy-hash-mismatch",
			mutate: func(t *testing.T, d *daemon, rec *jobRec, rep quality.Report) {
				rec.QualityContract.PolicyHash = strings.Repeat("0", 64)
				promotionTestWriteJob(t, d, rec)
			},
			wantState: quality.OutcomeMismatchedHash, wantReason: "policy hash mismatch", wantBlock: "validation_unavailable",
		},
		{
			name: "wrong-revision",
			mutate: func(t *testing.T, d *daemon, rec *jobRec, rep quality.Report) {
				rep.OutputCommit = "ffff0000ffff0000"
				if err := quality.SaveReport(d.jobDir(rec.ID), rep); err != nil {
					t.Fatal(err)
				}
				rec.QualityContract.OutputCommit = "ffff0000ffff0000"
				promotionTestWriteJob(t, d, rec)
			},
			wantState: quality.OutcomeWrongRevision, wantReason: "different revision", wantBlock: "validation_unavailable",
		},
		{
			name: "execution-identity-mismatch",
			mutate: func(t *testing.T, d *daemon, rec *jobRec, rep quality.Report) {
				rec.QualityContract.ExecutionIdentityKey = strings.Repeat("c", 64)
				promotionTestWriteJob(t, d, rec)
			},
			wantState: quality.OutcomeWrongRevision, wantReason: "execution identity", wantBlock: "validation_unavailable",
		},
		{
			name: "protected-mirror-tamper",
			mutate: func(t *testing.T, d *daemon, rec *jobRec, rep quality.Report) {
				mirror, err := quality.LoadProtectedReport(d.state, rec.ID)
				if err != nil {
					t.Fatal(err)
				}
				mirror.Checks[0].Reason = "mirror tampered"
				if err := quality.SaveProtectedReport(d.state, rec.ID, mirror); err != nil {
					t.Fatal(err)
				}
			},
			wantState: quality.OutcomeMismatchedHash, wantReason: "mirror", wantBlock: "validation_unavailable",
		},
		{
			name: "failed-report",
			mutate: func(t *testing.T, d *daemon, rec *jobRec, rep quality.Report) {
				// Already created as a failed report; no mutation needed.
			},
			wantState: quality.OutcomeFailed, wantBlock: "validation_failed",
		},
	}
	for _, tc := range mutateCases {
		t.Run(tc.name, func(t *testing.T) {
			d, h, base, source := promotionEligibilityFixture(t)
			passed := tc.name != "failed-report"
			rec, rep := promotionTestQualityEvidenceJob(t, d, "job-"+tc.name, "train", source.ID, passed)
			tc.mutate(t, d, rec, rep)
			code, raw := promotionTestPostPlan(t, h, client.PromotionPlanRequest{Source: "data@staging", Destination: "data@production"})
			if code != http.StatusOK {
				t.Fatalf("plan status=%d body=%s", code, raw)
			}
			plan := promotionTestDecodePlan(t, raw)
			if plan.Applyable {
				t.Fatalf("plan unexpectedly applyable: validation=%+v blocking=%+v", plan.Validation, plan.Blocking)
			}
			if len(plan.Blocking) != 1 || plan.Blocking[0].Code != tc.wantBlock || len(plan.Blocking[0].Reasons) == 0 {
				t.Fatalf("blocking = %+v, want %s with structured reasons", plan.Blocking, tc.wantBlock)
			}
			pj := plan.Provenance.ProducerJobs[0]
			if pj.QualityState != tc.wantState {
				t.Fatalf("producer qualityState = %q (reasons=%v), want %q", pj.QualityState, pj.BlockingReasons, tc.wantState)
			}
			if tc.wantReason != "" {
				found := false
				for _, c := range plan.Validation.Checks {
					if strings.Contains(strings.ToLower(c.Reason), strings.ToLower(tc.wantReason)) {
						found = true
					}
				}
				if !found {
					t.Fatalf("validation checks missing reason %q: %+v", tc.wantReason, plan.Validation.Checks)
				}
			}
			code, raw = promotionTestPostApply(t, h, promotionApplyRequest("data@staging", "data@production", base.ID, "apply-"+tc.name))
			if code != http.StatusUnprocessableEntity {
				t.Fatalf("apply status=%d body=%s", code, raw)
			}
			body := promotionTestDecodeErr(t, raw)
			if body.Code != tc.wantBlock || len(body.Blocking) == 0 || body.Blocking[0].Code != tc.wantBlock ||
				len(body.Blocking[0].Reasons) == 0 {
				t.Fatalf("apply error = %+v, want %s with reasons", body, tc.wantBlock)
			}
			if head, _ := d.store.BranchHead("data", "production"); head != base.ID {
				t.Fatalf("blocked evidence moved head to %q", head)
			}
		})
	}

	// A producer with no declared quality policy is explicitly absent_policy
	// and does not block; failed evidence is the observable difference.
	d, h, _, source := promotionEligibilityFixture(t)
	rec := promotionTestJobRec("job-noquality", "train", source.ID, "manifest-noquality", nil)
	promotionTestWriteJob(t, d, rec)
	code, raw := promotionTestPostPlan(t, h, client.PromotionPlanRequest{Source: "data@staging", Destination: "data@production"})
	if code != http.StatusOK {
		t.Fatalf("absent policy plan status=%d body=%s", code, raw)
	}
	plan := promotionTestDecodePlan(t, raw)
	if !plan.Applyable || plan.Provenance.ProducerJobs[0].QualityState != quality.OutcomeAbsentPolicy ||
		!plan.Provenance.ProducerJobs[0].Eligible {
		t.Fatalf("absent policy plan = applyable=%t producer=%+v", plan.Applyable, plan.Provenance.ProducerJobs[0])
	}
}

func TestFourthAuditC2PromotionRetainedQualityEvidenceSurvivesRetentionAndGC(t *testing.T) {
	d, h, base, source := promotionEligibilityFixture(t)
	rec, _ := promotionTestQualityEvidenceJob(t, d, "job-retained", "train", source.ID, true)
	// Age the job and create disposable scratch so retention selects it.
	old := time.Now().UTC().Add(-72 * time.Hour).Format(time.RFC3339Nano)
	rec.Started, rec.ExecutionStarted, rec.Finished = old, old, old
	promotionTestWriteJob(t, d, rec)
	scratchOut := filepath.Join(d.jobDir(rec.ID), "out")
	if err := os.MkdirAll(scratchOut, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(scratchOut, "scratch.txt"), []byte("scratch"), 0o644); err != nil {
		t.Fatal(err)
	}
	d.jobRetention = 24 * time.Hour
	d.jobViewRetention = 12 * time.Hour
	now := time.Now().UTC()
	if _, err := d.retentionPlan(now); err != nil {
		t.Fatalf("retention plan: %v", err)
	}
	res, err := d.applyRetention(true, now)
	if err != nil {
		t.Fatalf("retention apply: %v", err)
	}
	if !res.Applied || len(res.Errors) != 0 {
		t.Fatalf("retention result = %+v", res)
	}
	if _, err := os.Stat(scratchOut); !os.IsNotExist(err) {
		t.Fatalf("retention did not prune scratch out dir: %v", err)
	}
	if _, err := os.Stat(quality.ReportPath(d.jobDir(rec.ID))); err != nil {
		t.Fatalf("retention removed primary quality evidence: %v", err)
	}
	if _, err := os.Stat(quality.ProtectedReportPath(d.state, rec.ID)); err != nil {
		t.Fatalf("retention removed protected quality evidence: %v", err)
	}
	// GC protects referenced blobs and never touches job/quality evidence.
	if _, err := d.store.WriteBlob([]byte("orphan-quality-test")); err != nil {
		t.Fatal(err)
	}
	if err := d.collectGarbageSafe(); err != nil {
		t.Fatalf("collectGarbageSafe: %v", err)
	}
	if _, err := os.Stat(quality.ReportPath(d.jobDir(rec.ID))); err != nil {
		t.Fatalf("GC removed primary quality evidence: %v", err)
	}
	if _, err := os.Stat(quality.ProtectedReportPath(d.state, rec.ID)); err != nil {
		t.Fatalf("GC removed protected quality evidence: %v", err)
	}
	// Promotion still verifies retained evidence after retention/GC.
	code, raw := promotionTestPostPlan(t, h, client.PromotionPlanRequest{Source: "data@staging", Destination: "data@production"})
	if code != http.StatusOK {
		t.Fatalf("post-retention plan status=%d body=%s", code, raw)
	}
	plan := promotionTestDecodePlan(t, raw)
	if !plan.Applyable || plan.Validation.Outcome != promotion.OutcomePassed ||
		plan.Provenance.ProducerJobs[0].QualityState != quality.OutcomePassed {
		t.Fatalf("post-retention plan = %+v", plan)
	}
	_ = base
}

func TestFourthAuditC2PromotionRetainedQualityEvidenceBlocksWhenJobRecordMissing(t *testing.T) {
	d, h, _, source := promotionEligibilityFixture(t)
	rec, _ := promotionTestQualityEvidenceJob(t, d, "job-history-gone", "train", source.ID, true)
	// Simulate ordinary job history removal of the record directory while
	// the independently durable protected quality evidence remains.
	if err := os.RemoveAll(d.jobDir(rec.ID)); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(quality.ProtectedReportPath(d.state, rec.ID)); err != nil {
		t.Fatalf("protected quality evidence missing: %v", err)
	}
	code, raw := promotionTestPostPlan(t, h, client.PromotionPlanRequest{Source: "data@staging", Destination: "data@production"})
	if code != http.StatusOK {
		t.Fatalf("plan status=%d body=%s", code, raw)
	}
	plan := promotionTestDecodePlan(t, raw)
	if plan.Applyable || plan.Validation.Outcome == promotion.OutcomeSkipped {
		t.Fatalf("missing job record with retained evidence was not blocked: %+v", plan.Validation)
	}
	if len(plan.Provenance.ProducerJobs) != 1 || plan.Provenance.Complete {
		t.Fatalf("provenance = %+v", plan.Provenance)
	}
	pj := plan.Provenance.ProducerJobs[0]
	if pj.JobID != rec.ID || pj.State != "missing" || pj.Eligible || pj.ManifestAvailable {
		t.Fatalf("synthesized retained producer = %+v", pj)
	}
	foundGap := false
	for _, g := range plan.Provenance.Unavailable {
		if g.Item == "job_record" && g.ID == rec.ID {
			foundGap = true
		}
	}
	if !foundGap {
		t.Fatalf("provenance gaps = %+v, want job_record %s", plan.Provenance.Unavailable, rec.ID)
	}
	if len(plan.Blocking) == 0 || plan.Blocking[0].Code != "validation_unavailable" {
		t.Fatalf("blocking = %+v, want validation_unavailable", plan.Blocking)
	}
}
