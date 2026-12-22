package main

import (
	"net/http"
	"strings"
	"testing"

	"sandman/client"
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
		!promotionTestContains(pj.BlockingReasons, "producer_failed") ||
		!promotionTestContains(pj.BlockingReasons, "partial_output") {
		t.Fatalf("pre-deletion producer eligibility = %+v", pj)
	}
	if len(plan.Blocking) == 0 || plan.Blocking[0].Code != "validation_failed" ||
		!promotionTestContains(plan.Blocking[0].CheckIDs, "producer:"+job.ID) {
		t.Fatalf("pre-deletion blocking = %+v", plan.Blocking)
	}

	code, raw = promotionTestPostApply(t, h, promotionApplyRequest(
		"out@master", "out@production", base.ID, "producer-delete-pre"))
	if code != http.StatusUnprocessableEntity {
		t.Fatalf("pre-deletion apply status=%d body=%s", code, raw)
	}
	if body := promotionTestDecodeErr(t, raw); body.Code != "validation_failed" {
		t.Fatalf("pre-deletion apply error = %+v", body)
	}
	if got := st.HeadCommit("out", "production"); got != base.ID {
		t.Fatalf("refused promotion moved destination head to %q", got)
	}

	// Delete the producing job through the normal deletion path.
	if err := d.deleteJob(job.ID); err != nil {
		t.Fatalf("delete producing job: %v", err)
	}
	if _, err := d.inspectJob(job.ID); err == nil {
		t.Fatal("deleted job is still inspectable")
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
	if body := promotionTestDecodeErr(t, raw); body.Code != "validation_failed" && body.Code != "validation_unavailable" {
		t.Fatalf("post-deletion apply error = %+v", body)
	}
	if got := st.HeadCommit("out", "production"); got != base.ID {
		t.Fatalf("post-deletion promotion moved destination head to %q, want %q", got, base.ID)
	}
}
