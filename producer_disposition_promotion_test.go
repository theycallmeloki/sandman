package main

import (
	"bytes"
	"net/http"
	"strings"
	"testing"

	"sandman/client"
	"sandman/internal/disposition"
	"sandman/internal/promotion"
	"sandman/internal/quality"
)

// TestFifthAuditProducerDeletionCannotBypassPromotionValidation reproduces the
// fifth-audit sequence: a pipeline with no explicit quality policy produces a
// partial output revision when one datum succeeds and another fails. Promotion
// of that revision under the default required validation policy is refused
// because the producing job failed and left only partial output with no quality
// evidence. Deleting the producing job through the normal deletion path must
// not erase that disposition: the output revision and its contents remain
// durable and promotion must remain refused for the same or a sufficient
// reason.
//
// A10 coverage map: this test keeps the original fifth-audit/A1 failed-producer
// and deletion/bypass assertions together with durable-disposition evidence
// established by TestProducerDispositionPartialRetainRecordsPartial and
// producer_disposition_promotion_gate_test.go. The broader invariant matrix
// (failed/partial/abandoned/unknown/manual x delete_job/delete_pipeline/
// delete_commit/retention_gc/restart/backup_restore/backfill) is
// TestProducerDispositionPromotionInvariantMatrix; see the archived planning
// record docs/audits/archive/planning/producer-disposition-implementation-plan-2026-12-21.md
// section "A10 C1 and deletion coverage map".
func TestFifthAuditProducerDeletionCannotBypassPromotionValidation(t *testing.T) {
	d, st, _ := ibNewDaemon(t)
	if err := st.CreateRepo("src"); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateRepo("out"); err != nil {
		t.Fatal(err)
	}
	base := ibCommit(t, st, "out", "production", map[string]string{"base.txt": "base"})
	input := ibCommit(t, st, "src", "master", map[string]string{"good.txt": "good", "bad.txt": "bad"})

	p := client.Pipeline{
		Name: "out",
		Transform: &client.Transform{
			Image: "alpine:3.21",
			Cmd: []string{"sh", "-c",
				`if [ -f "$src/bad.txt" ]; then echo "bad datum"; exit 1; fi; cat "$src/good.txt" > "$OUT/result.txt"`},
		},
		Input: &client.Input{Name: "src", Repo: "src", Branch: "master", Glob: "/*.txt"},
		// No explicit quality policy: the job records no quality summary or
		// report, and the failed datum leaves a partial output revision.
	}
	rpSavePipeline(t, d, p, 1)

	job := qualityWaitJob(t, d, p.Name, input, nil)
	waitTerminalDeliveries(t, d)
	if job.State != stateFailure {
		t.Fatalf("partial job state = %q (%s), want failure", job.State, job.Reason)
	}
	if job.Quality != nil {
		t.Fatalf("no-quality partial job unexpectedly has quality summary: %+v", job.Quality)
	}
	if job.Outcome == nil ||
		job.Outcome.Execution != client.ExecutionOutcomePartialFailure ||
		job.Outcome.DataQuality != client.DataQualityOutcomeSkipped {
		t.Fatalf("no-quality partial job outcome = %+v", job.Outcome)
	}
	outputID := job.OutputCommit
	if outputID == "" {
		t.Fatal("partial job has no output revision")
	}
	outputRec, err := st.LoadCommitByID(outputID)
	if err != nil {
		t.Fatalf("load partial output revision %q: %v", outputID, err)
	}
	if !outputRec.Finished || outputRec.ManagedJobID != job.ID {
		t.Fatalf("partial output revision = %+v", outputRec)
	}
	beforeContents, err := st.GetFile(outputID, "result.txt")
	if err != nil || string(beforeContents) != "good" {
		t.Fatalf("partial output contents = %q, %v; want %q", beforeContents, err, "good")
	}
	if got := st.HeadCommit("out", "master"); got != outputID {
		t.Fatalf("pipeline output branch head = %q, want %q", got, outputID)
	}
	if got := st.HeadCommit("out", "production"); got != base.ID {
		t.Fatalf("destination head before promotion = %q, want %q", got, base.ID)
	}
	dispRec, dispRaw, err := d.loadJobProducerDisposition("out", outputID, job.ID)
	if err != nil {
		t.Fatalf("load durable producer disposition for failed partial job: %v", err)
	}
	if dispRec.Completeness != disposition.CompletenessPartial ||
		dispRec.Execution.State != disposition.StateFailure ||
		dispRec.Execution.Datums.PartialOutput != true ||
		dispRec.Quality.EvidenceState != disposition.QualityAbsentPolicy ||
		dispRec.Publication.Outcome != disposition.PubPublished ||
		dispRec.Publication.OutputCommitLifecycle != disposition.LifecycleFinished ||
		dispRec.Ownership != disposition.OwnershipManaged ||
		dispRec.Producer.JobID != job.ID ||
		dispRec.Reason.Code != "partial_output" ||
		!promotionTestContains(dispRec.BlockingReasons, "partial_output") ||
		!promotionTestContains(dispRec.BlockingReasons, "producer_failed") {
		t.Fatalf("failed partial producer disposition = %+v", dispRec)
	}

	h := promotionTestHandler(d)
	planReq := client.PromotionPlanRequest{
		Source:           "out@master",
		Destination:      "out@production",
		ValidationPolicy: promotion.PolicyRequire,
	}

	// Before deletion: required validation refuses the failed partial producer.
	code, raw := promotionTestPostPlan(t, h, planReq)
	if code != http.StatusOK {
		t.Fatalf("pre-deletion plan status=%d body=%s", code, raw)
	}
	plan := promotionTestDecodePlan(t, raw)
	if plan.Applyable || plan.Validation.Outcome != promotion.OutcomeFailed {
		t.Fatalf("pre-deletion plan = applyable=%t validation=%+v blocking=%+v",
			plan.Applyable, plan.Validation, plan.Blocking)
	}
	if len(plan.Provenance.ProducerJobs) != 1 {
		t.Fatalf("pre-deletion producer jobs = %+v", plan.Provenance.ProducerJobs)
	}
	pj := plan.Provenance.ProducerJobs[0]
	if pj.JobID != job.ID || pj.State != stateFailure || !pj.PartialOutput || pj.Eligible ||
		pj.QualityState != quality.OutcomeAbsentPolicy ||
		pj.Datums.Total != 2 || pj.Datums.Processed != 1 || pj.Datums.Failed != 1 ||
		pj.DispositionID != dispRec.ID || pj.DispositionHash != dispRec.RecordHash ||
		pj.DispositionCompleteness != disposition.CompletenessPartial ||
		pj.DispositionOwnership != disposition.OwnershipManaged ||
		!pj.ProducerRecordAvailable ||
		!promotionTestContains(pj.BlockingReasons, "producer_failed") ||
		!promotionTestContains(pj.BlockingReasons, "partial_output") {
		t.Fatalf("pre-deletion producer eligibility = %+v", pj)
	}
	preCheck := promotionTestFindCheck(t, plan.Validation.Checks, "producer:"+job.ID)
	if preCheck.Kind != "producer" || !preCheck.Required || preCheck.Status != promotion.OutcomeFailed ||
		!strings.Contains(preCheck.Reason, "producer_failed") ||
		!strings.Contains(preCheck.Reason, "partial_output") ||
		!strings.Contains(preCheck.Reason, "quality evidence absent") ||
		preCheck.Evidence.JobID != job.ID ||
		preCheck.Evidence.DispositionID != dispRec.ID ||
		preCheck.Evidence.DispositionHash != dispRec.RecordHash {
		t.Fatalf("pre-deletion producer check = %+v", preCheck)
	}
	if len(plan.Blocking) == 0 || plan.Blocking[0].Code != "validation_failed" ||
		plan.Blocking[0].ProducerJobID != job.ID ||
		len(plan.Blocking[0].Reasons) == 0 ||
		!promotionTestContains(plan.Blocking[0].CheckIDs, "producer:"+job.ID) {
		t.Fatalf("pre-deletion blocking = %+v", plan.Blocking)
	}
	// Prior C1 JSON contract: structured producer state, datum counts,
	// blocking reasons, and blocking reasons array are present with stable
	// field names.
	preDoc := promotionTestReportMap(t, plan)
	preProv := preDoc["provenance"].(map[string]any)
	preJobDoc := preProv["producerJobs"].([]any)[0].(map[string]any)
	if preJobDoc["state"] != stateFailure || preJobDoc["partialOutput"] != true || preJobDoc["eligible"] != false {
		t.Fatalf("pre-deletion producer JSON = %v", preJobDoc)
	}
	preDatums := preJobDoc["datums"].(map[string]any)
	if preDatums["total"] != float64(2) || preDatums["processed"] != float64(1) || preDatums["failed"] != float64(1) {
		t.Fatalf("pre-deletion producer datums JSON = %v", preDatums)
	}
	if reasons, ok := preJobDoc["blockingReasons"].([]any); !ok || len(reasons) == 0 {
		t.Fatalf("pre-deletion producer blockingReasons JSON = %v", preJobDoc["blockingReasons"])
	}
	preBlockDoc := preDoc["blocking"].([]any)[0].(map[string]any)
	if _, ok := preBlockDoc["reasons"].([]any); !ok {
		t.Fatalf("pre-deletion blocking JSON missing reasons: %v", preBlockDoc)
	}

	code, raw = promotionTestPostApply(t, h, promotionApplyRequest(
		"out@master", "out@production", base.ID, "producer-delete-pre"))
	if code != http.StatusUnprocessableEntity {
		t.Fatalf("pre-deletion apply status=%d body=%s", code, raw)
	}
	if body := promotionTestDecodeErr(t, raw); body.Code != "validation_failed" ||
		len(body.Blocking) == 0 ||
		!promotionTestContains(body.Blocking[0].CheckIDs, "producer:"+job.ID) ||
		len(body.Blocking[0].Reasons) == 0 {
		t.Fatalf("pre-deletion apply error = %+v", body)
	}
	if got := st.HeadCommit("out", "production"); got != base.ID {
		t.Fatalf("refused promotion moved destination head to %q", got)
	}
	if _, ok := d.loadCommitDelivery(publicationKey("out", "production", outputID)); ok {
		t.Fatal("pre-deletion refused promotion created a delivery")
	}

	// Delete the producing job through the normal deletion path.
	if err := d.deleteJob(job.ID); err != nil {
		t.Fatalf("delete producing job: %v", err)
	}
	if _, err := d.inspectJob(job.ID); err == nil {
		t.Fatal("deleted job is still inspectable")
	}
	afterDisp, afterDispRaw, err := d.loadJobProducerDisposition("out", outputID, job.ID)
	if err != nil {
		t.Fatalf("load durable producer disposition after job deletion: %v", err)
	}
	if !bytes.Equal(dispRaw, afterDispRaw) ||
		afterDisp.ID != dispRec.ID || afterDisp.RecordHash != dispRec.RecordHash ||
		afterDisp.Completeness != disposition.CompletenessPartial {
		t.Fatalf("producer disposition changed across job deletion: before=%+v after=%+v", dispRec, afterDisp)
	}

	// The output revision and its contents remain identical after deletion.
	if got := st.HeadCommit("out", "master"); got != outputID {
		t.Fatalf("output branch head after job deletion = %q, want %q", got, outputID)
	}
	if got := st.HeadCommit("out", "production"); got != base.ID {
		t.Fatalf("destination head after job deletion = %q, want %q", got, base.ID)
	}
	afterRec, err := st.LoadCommitByID(outputID)
	if err != nil {
		t.Fatalf("load partial output revision after job deletion: %v", err)
	}
	if afterRec.ID != outputRec.ID || !afterRec.Finished || afterRec.ManagedJobID != job.ID {
		t.Fatalf("partial output revision changed after job deletion: before=%+v after=%+v", outputRec, afterRec)
	}
	afterContents, err := st.GetFile(outputID, "result.txt")
	if err != nil || string(afterContents) != string(beforeContents) {
		t.Fatalf("partial output contents after job deletion = %q, %v; want %q", afterContents, err, beforeContents)
	}

	// After deletion: the same promotion must remain refused for the same or a
	// sufficient reason, not become applyable because the producer record is gone.
	code, raw = promotionTestPostPlan(t, h, planReq)
	if code != http.StatusOK {
		t.Fatalf("post-deletion plan status=%d body=%s", code, raw)
	}
	afterPlan := promotionTestDecodePlan(t, raw)
	if afterPlan.Applyable {
		t.Fatalf("producer deletion bypassed promotion validation: plan is applyable; validation=%+v blocking=%+v provenance=%+v checks=%+v",
			afterPlan.Validation, afterPlan.Blocking, afterPlan.Provenance, afterPlan.Validation.Checks)
	}
	if afterPlan.Validation.Outcome == promotion.OutcomePassed ||
		afterPlan.Validation.Outcome == promotion.OutcomeSkipped {
		t.Fatalf("post-deletion validation outcome = %q, want refusal; validation=%+v",
			afterPlan.Validation.Outcome, afterPlan.Validation)
	}
	if len(afterPlan.Blocking) == 0 {
		t.Fatalf("post-deletion plan has no blocking reasons despite not applyable: validation=%+v provenance=%+v",
			afterPlan.Validation, afterPlan.Provenance)
	}
	blockCode := afterPlan.Blocking[0].Code
	if blockCode != "validation_failed" && blockCode != "validation_unavailable" {
		t.Fatalf("post-deletion blocking code = %q, want validation_failed or validation_unavailable; blocking=%+v",
			blockCode, afterPlan.Blocking)
	}
	if len(afterPlan.Provenance.ProducerJobs) != 1 {
		t.Fatalf("post-deletion producer jobs = %+v", afterPlan.Provenance.ProducerJobs)
	}
	pjAfter := afterPlan.Provenance.ProducerJobs[0]
	if pjAfter.JobID != job.ID || pjAfter.State != stateFailure || !pjAfter.PartialOutput || pjAfter.Eligible ||
		pjAfter.QualityState != quality.OutcomeAbsentPolicy ||
		pjAfter.Datums.Total != 2 || pjAfter.Datums.Processed != 1 || pjAfter.Datums.Failed != 1 ||
		pjAfter.DispositionID != dispRec.ID || pjAfter.DispositionHash != dispRec.RecordHash ||
		pjAfter.DispositionCompleteness != disposition.CompletenessPartial ||
		pjAfter.DispositionOwnership != disposition.OwnershipManaged ||
		pjAfter.ProducerRecordAvailable ||
		!promotionTestContains(pjAfter.BlockingReasons, "producer_failed") ||
		!promotionTestContains(pjAfter.BlockingReasons, "partial_output") {
		t.Fatalf("post-deletion producer eligibility = %+v", pjAfter)
	}
	postCheck := promotionTestFindCheck(t, afterPlan.Validation.Checks, "producer:"+job.ID)
	if postCheck.Kind != "producer" || !postCheck.Required || postCheck.Status != promotion.OutcomeFailed ||
		!strings.Contains(postCheck.Reason, "producer_failed") ||
		!strings.Contains(postCheck.Reason, "partial_output") ||
		!strings.Contains(postCheck.Reason, "quality evidence absent") ||
		postCheck.Evidence.JobID != job.ID ||
		postCheck.Evidence.DispositionID != dispRec.ID ||
		postCheck.Evidence.DispositionHash != dispRec.RecordHash {
		t.Fatalf("post-deletion producer check = %+v", postCheck)
	}
	if afterPlan.Blocking[0].ProducerJobID != job.ID ||
		len(afterPlan.Blocking[0].Reasons) == 0 ||
		!promotionTestContains(afterPlan.Blocking[0].CheckIDs, "producer:"+job.ID) {
		t.Fatalf("post-deletion blocking = %+v", afterPlan.Blocking)
	}
	postDoc := promotionTestReportMap(t, afterPlan)
	postProv := postDoc["provenance"].(map[string]any)
	postJobDoc := postProv["producerJobs"].([]any)[0].(map[string]any)
	if postJobDoc["state"] != stateFailure || postJobDoc["partialOutput"] != true || postJobDoc["eligible"] != false {
		t.Fatalf("post-deletion producer JSON = %v", postJobDoc)
	}
	postDatums := postJobDoc["datums"].(map[string]any)
	if postDatums["total"] != float64(2) || postDatums["processed"] != float64(1) || postDatums["failed"] != float64(1) {
		t.Fatalf("post-deletion producer datums JSON = %v", postDatums)
	}
	if reasons, ok := postJobDoc["blockingReasons"].([]any); !ok || len(reasons) == 0 {
		t.Fatalf("post-deletion producer blockingReasons JSON = %v", postJobDoc["blockingReasons"])
	}
	postBlockDoc := postDoc["blocking"].([]any)[0].(map[string]any)
	if _, ok := postBlockDoc["reasons"].([]any); !ok {
		t.Fatalf("post-deletion blocking JSON missing reasons: %v", postBlockDoc)
	}
	var evidence []string
	evidence = append(evidence, afterPlan.Blocking[0].Reasons...)
	for _, c := range afterPlan.Validation.Checks {
		evidence = append(evidence, c.Reason)
	}
	for _, g := range afterPlan.Provenance.Unavailable {
		evidence = append(evidence, g.Item+" "+g.ID+" "+g.Reason)
	}
	for _, pj := range afterPlan.Provenance.ProducerJobs {
		evidence = append(evidence, pj.BlockingReasons...)
	}
	joined := strings.ToLower(strings.Join(evidence, " "))
	if !strings.Contains(joined, "producer") {
		t.Fatalf("post-deletion refusal does not identify the producer: %v", evidence)
	}
	if !strings.Contains(joined, "failed") &&
		!strings.Contains(joined, "partial_output") &&
		!strings.Contains(joined, "missing") &&
		!strings.Contains(joined, "unavailable") {
		t.Fatalf("post-deletion refusal lacks a sufficient producer-disposition reason: %v", evidence)
	}

	code, raw = promotionTestPostApply(t, h, promotionApplyRequest(
		"out@master", "out@production", base.ID, "producer-delete-post"))
	if code != http.StatusUnprocessableEntity {
		t.Fatalf("post-deletion apply status=%d body=%s, want 422 refusal", code, raw)
	}
	if body := promotionTestDecodeErr(t, raw); body.Code != "validation_failed" && body.Code != "validation_unavailable" ||
		len(body.Blocking) == 0 ||
		!promotionTestContains(body.Blocking[0].CheckIDs, "producer:"+job.ID) ||
		len(body.Blocking[0].Reasons) == 0 {
		t.Fatalf("post-deletion apply error = %+v", body)
	}
	if got := st.HeadCommit("out", "production"); got != base.ID {
		t.Fatalf("post-deletion promotion moved destination head to %q, want %q", got, base.ID)
	}
	if _, ok := d.loadCommitDelivery(publicationKey("out", "production", outputID)); ok {
		t.Fatal("post-deletion refused promotion created a delivery")
	}
}

func promotionTestFindCheck(t *testing.T, checks []client.PromotionCheck, id string) client.PromotionCheck {
	t.Helper()
	for _, c := range checks {
		if c.ID == id {
			return c
		}
	}
	t.Fatalf("validation checks %+v missing check %q", checks, id)
	return client.PromotionCheck{}
}
