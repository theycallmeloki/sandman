package main

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"sandman/client"
	"sandman/internal/promotion"
	"sandman/internal/quality"
)

func promotionRollbackDownstreamPipeline(t *testing.T, d *daemon, name, inRepo, inBranch string) {
	t.Helper()
	rec := &pipelineRec{
		Pipeline: client.Pipeline{
			Name:      name,
			Transform: &client.Transform{Image: "alpine"},
			Input:     &client.Input{Repo: inRepo, Glob: "*", Branch: inBranch},
			Requires:  &client.ContextRequires{Pack: "absent-pack@master", Subject: "subject"},
		},
		State:   stateRunning,
		Version: 1,
	}
	if err := d.savePipeline(rec); err != nil {
		t.Fatalf("save pipeline %s: %v", name, err)
	}
}

func promotionRollbackPlanRequestWithPolicy(destination, promotionID, policy string) client.PromotionPlanRequest {
	req := promotionRollbackPlanRequest(destination, promotionID)
	req.DownstreamPolicy = policy
	return req
}

func promotionRollbackApplyRequestWithPolicy(destination, expectedHead, key, policy string) client.PromotionApplyRequest {
	req := promotionRollbackApplyRequest(destination, expectedHead, key)
	req.DownstreamPolicy = policy
	return req
}

func TestPromoteRollbackDownstreamPolicyValidation(t *testing.T) {
	d, h, base, source := promotionApplyFixture(t, quality.StatusPassed, false)
	promotionTestPromote(t, h, "data@production", base.ID, "promote-policy-validation")

	// Invalid rollback downstream policy on plan and apply.
	code, raw := promotionTestPostPlan(t, h, promotionRollbackPlanRequestWithPolicy("data@production", "", "strict"))
	if body := promotionTestDecodeErr(t, raw); code != http.StatusBadRequest || body.Code != "invalid_downstream_policy" {
		t.Fatalf("invalid rollback plan policy status=%d body=%s", code, raw)
	}
	code, raw = promotionTestPostApply(t, h, promotionRollbackApplyRequestWithPolicy("data@production", source.ID, "rollback-bad-policy", "strict"))
	if body := promotionTestDecodeErr(t, raw); code != http.StatusBadRequest || body.Code != "invalid_downstream_policy" {
		t.Fatalf("invalid rollback apply policy status=%d body=%s", code, raw)
	}
	// Non-none downstream policy is rollback-only and rejected for promote.
	badPromote := client.PromotionPlanRequest{
		Source:           "data@staging",
		Destination:      "data@production",
		DownstreamPolicy: promotion.DownstreamRecompute,
	}
	code, raw = promotionTestPostPlan(t, h, badPromote)
	if body := promotionTestDecodeErr(t, raw); code != http.StatusBadRequest || body.Code != "invalid_downstream_policy" {
		t.Fatalf("promote with rollback policy status=%d body=%s", code, raw)
	}
	if head, _ := d.store.BranchHead("data", "production"); head != source.ID {
		t.Fatalf("validation refusals moved head to %q", head)
	}
}

func TestPromoteRollbackDownstreamNonePreservesNoOpBehavior(t *testing.T) {
	d, h, base, source := promotionApplyFixture(t, quality.StatusPassed, true)
	promoted := promotionTestPromote(t, h, "data@production", base.ID, "promote-before-none-policy")

	// Materialize a consistent prior output and an inconsistent current
	// output derived from the removed revision.
	baseOut := promotionTestCommit(t, d, "serve", "master", promotionCommitOpts{
		Writes:     map[string]string{"served.txt": "base"},
		Provenance: []string{base.ID},
	})
	currentOut := promotionTestCommit(t, d, "serve", "master", promotionCommitOpts{
		Writes:     map[string]string{"served.txt": "source"},
		Provenance: []string{source.ID},
	})
	jobsBefore := promotionTestJobsFor(d, "serve")

	planReq := promotionRollbackPlanRequestWithPolicy("data@production", promoted.ID, promotion.DownstreamNone)
	code, raw := promotionTestPostPlan(t, h, planReq)
	if code != http.StatusOK {
		t.Fatalf("none rollback plan status=%d body=%s", code, raw)
	}
	plan := promotionTestDecodePlan(t, raw)
	if plan.DownstreamPolicy != promotion.DownstreamNone || len(plan.Downstream) != 1 {
		t.Fatalf("none rollback plan = %+v", plan)
	}
	e := plan.Downstream[0]
	if e.Pipeline != "serve" || !e.Inconsistent || e.DownstreamOutcome != promotion.DownstreamNone ||
		e.WillTrigger || e.EstimatedJobs != 0 || e.Reason != "rollback does not notify downstream" ||
		e.RestoreTargetRevision != "" || plan.DownstreamSummary.Recompute != 0 || plan.DownstreamSummary.Restore != 0 {
		t.Fatalf("none rollback entry = %+v summary=%+v", e, plan.DownstreamSummary)
	}

	applyReq := promotionRollbackApplyRequestWithPolicy("data@production", source.ID, "rollback-none-policy", promotion.DownstreamNone)
	code, raw = promotionTestPostApply(t, h, applyReq)
	if code != http.StatusOK {
		t.Fatalf("none rollback apply status=%d body=%s", code, raw)
	}
	rec := promotionTestDecodeRecord(t, raw)
	if rec.DownstreamPolicy != promotion.DownstreamNone || rec.Result.DownstreamTriggered ||
		rec.Result.DownstreamRecomputed != 0 || rec.Result.DownstreamRestored != 0 {
		t.Fatalf("none rollback record = %+v", rec)
	}
	if len(rec.Downstream) != 1 || rec.Downstream[0].DownstreamOutcome != promotion.DownstreamNone {
		t.Fatalf("none rollback record downstream = %+v", rec.Downstream)
	}
	if head, _ := d.store.BranchHead("data", "production"); head != base.ID {
		t.Fatalf("none rollback destination head = %q, want %s", head, base.ID)
	}
	if head, _ := d.store.BranchHead("serve", "master"); head != currentOut.ID {
		t.Fatalf("none rollback mutated downstream output to %q, want %s", head, currentOut.ID)
	}
	if _, ok := d.loadCommitDelivery(publicationKey("serve", "master", baseOut.ID)); ok {
		t.Fatal("none rollback created a downstream delivery")
	}
	if jobs := promotionTestJobsFor(d, "serve"); len(jobs) != len(jobsBefore) {
		t.Fatalf("none rollback changed jobs: %d -> %d", len(jobsBefore), len(jobs))
	}
}

func TestPromoteRollbackDownstreamRecomputeSchedulesDeterministically(t *testing.T) {
	d, h, base, source := promotionApplyFixture(t, quality.StatusPassed, true)
	promoted := promotionTestPromote(t, h, "data@production", base.ID, "promote-before-recompute")

	// Direct inconsistent output plus a transitive downstream dataset.
	baseOut := promotionTestCommit(t, d, "serve", "master", promotionCommitOpts{
		Writes:     map[string]string{"served.txt": "base"},
		Provenance: []string{base.ID},
	})
	currentOut := promotionTestCommit(t, d, "serve", "master", promotionCommitOpts{
		Writes:     map[string]string{"served.txt": "source"},
		Provenance: []string{source.ID},
	})
	promotionRollbackDownstreamPipeline(t, d, "report", "serve", "master")
	reportOut := promotionTestCommit(t, d, "report", "master", promotionCommitOpts{
		Writes:     map[string]string{"report.txt": "source"},
		Provenance: []string{currentOut.ID},
	})
	jobsBefore := promotionTestJobsFor(d, "serve")
	reportJobsBefore := promotionTestJobsFor(d, "report")

	planReq := promotionRollbackPlanRequestWithPolicy("data@production", promoted.ID, promotion.DownstreamRecompute)
	code, raw1 := promotionTestPostPlan(t, h, planReq)
	if code != http.StatusOK {
		t.Fatalf("recompute rollback plan status=%d body=%s", code, raw1)
	}
	code, raw2 := promotionTestPostPlan(t, h, planReq)
	if code != http.StatusOK || string(raw1) != string(raw2) {
		t.Fatalf("recompute rollback plan not deterministic: status=%d", code)
	}
	plan := promotionTestDecodePlan(t, raw1)
	if plan.DownstreamPolicy != promotion.DownstreamRecompute || plan.DownstreamSummary.Recompute != 2 ||
		plan.DownstreamSummary.WillTrigger != 1 || plan.DownstreamSummary.EstimatedJobs != 1 {
		t.Fatalf("recompute rollback plan summary policy=%s summary=%+v", plan.DownstreamPolicy, plan.DownstreamSummary)
	}
	byName := map[string]client.PromotionDownstreamEntry{}
	for _, e := range plan.Downstream {
		byName[e.Pipeline] = e
	}
	serve := byName["serve"]
	if !serve.Inconsistent || serve.DownstreamOutcome != promotion.DownstreamRecompute || !serve.WillTrigger ||
		serve.EstimatedJobs != 1 || serve.RestoreTargetRevision != "" {
		t.Fatalf("recompute serve entry = %+v", serve)
	}
	report := byName["report"]
	if !report.Inconsistent || report.DownstreamOutcome != promotion.DownstreamRecompute ||
		report.WillTrigger || report.EstimatedJobs != 0 {
		t.Fatalf("recompute report entry = %+v", report)
	}

	key := "rollback-recompute-policy"
	applyReq := promotionRollbackApplyRequestWithPolicy("data@production", source.ID, key, promotion.DownstreamRecompute)
	code, raw := promotionTestPostApply(t, h, applyReq)
	if code != http.StatusOK {
		t.Fatalf("recompute rollback apply status=%d body=%s", code, raw)
	}
	rec := promotionTestDecodeRecord(t, raw)
	if rec.DownstreamPolicy != promotion.DownstreamRecompute || !rec.Result.DownstreamTriggered ||
		rec.Result.DownstreamRecomputed != 1 || rec.Result.DownstreamRestored != 0 {
		t.Fatalf("recompute rollback record = %+v result=%+v", rec, rec.Result)
	}
	if head, _ := d.store.BranchHead("data", "production"); head != base.ID {
		t.Fatalf("recompute rollback destination head = %q, want %s", head, base.ID)
	}
	// Recompute notifies/recomputes but never rewrites downstream branches.
	if head, _ := d.store.BranchHead("serve", "master"); head != currentOut.ID {
		t.Fatalf("recompute rollback mutated serve head to %q, want %s", head, currentOut.ID)
	}
	if head, _ := d.store.BranchHead("report", "master"); head != reportOut.ID {
		t.Fatalf("recompute rollback mutated report head to %q, want %s", head, reportOut.ID)
	}
	serveRec := rec.Downstream[0]
	if serveRec.Pipeline != "serve" || serveRec.DownstreamOutcome != promotion.DownstreamRecompute ||
		serveRec.RecomputeJobID == "" {
		t.Fatalf("recompute record serve entry = %+v", serveRec)
	}
	jobsAfter := promotionTestJobsFor(d, "serve")
	if len(jobsAfter) != len(jobsBefore)+1 {
		t.Fatalf("recompute serve jobs = %d, want %d", len(jobsAfter), len(jobsBefore)+1)
	}
	foundRecompute := false
	for _, j := range jobsAfter {
		if j.ID == serveRec.RecomputeJobID {
			foundRecompute = true
			jr := promotionTestReadJobRec(t, d, j.ID)
			if !promotionTestContainsSubstring(jr.InputCommits, base.ID) {
				t.Fatalf("recompute job input commits = %v, want restored %s", jr.InputCommits, base.ID)
			}
		}
	}
	if !foundRecompute {
		t.Fatalf("recompute job %s not found in jobs %+v", serveRec.RecomputeJobID, jobsAfter)
	}
	if jobs := promotionTestJobsFor(d, "report"); len(jobs) != len(reportJobsBefore) {
		t.Fatalf("recompute scheduled transitive report jobs directly: %d -> %d", len(reportJobsBefore), len(jobs))
	}
	if _, ok := d.loadCommitDelivery(publicationKey("data", "production", base.ID)); ok {
		t.Fatal("recompute rollback created a destination delivery record")
	}
	if _, ok := d.loadCommitDelivery(publicationKey("serve", "master", baseOut.ID)); ok {
		t.Fatal("recompute rollback created a downstream delivery record")
	}

	// Same-key replay reuses the completed audit record and spawns no job.
	code, raw = promotionTestPostApply(t, h, applyReq)
	if code != http.StatusOK {
		t.Fatalf("recompute rollback replay status=%d body=%s", code, raw)
	}
	replayed := promotionTestDecodeRecord(t, raw)
	if !replayed.Replayed || replayed.ID != rec.ID || replayed.Result.DownstreamRecomputed != 1 {
		t.Fatalf("recompute rollback replay = %+v", replayed)
	}
	if jobs := promotionTestJobsFor(d, "serve"); len(jobs) != len(jobsAfter) {
		t.Fatalf("recompute replay spawned jobs: %d -> %d", len(jobsAfter), len(jobs))
	}
}

func TestPromoteRollbackDownstreamRestoreRevertsDerivedDatasets(t *testing.T) {
	d, h, base, source := promotionApplyFixture(t, quality.StatusPassed, true)

	// Prior consistent downstream outputs exist before promotion; their
	// revisions are captured as durable per-promotion consistency evidence.
	serveBase := promotionTestCommit(t, d, "serve", "master", promotionCommitOpts{
		Writes:     map[string]string{"served.txt": "base"},
		Provenance: []string{base.ID},
	})
	promotionRollbackDownstreamPipeline(t, d, "report", "serve", "master")
	reportBase := promotionTestCommit(t, d, "report", "master", promotionCommitOpts{
		Writes:     map[string]string{"report.txt": "base"},
		Provenance: []string{serveBase.ID},
	})
	promoted := promotionTestPromote(t, h, "data@production", base.ID, "promote-before-restore")
	evByName := map[string]client.PromotionDownstreamConsistency{}
	for _, ev := range promoted.DownstreamConsistency {
		evByName[ev.Pipeline] = ev
	}
	if e := evByName["serve"]; !e.Consistent || e.Revision != serveBase.ID || e.DestinationRevision != base.ID || e.OutputBranch != "master" {
		t.Fatalf("promoted serve consistency evidence = %+v", e)
	}
	if e := evByName["report"]; !e.Consistent || e.Revision != reportBase.ID || e.DestinationRevision != base.ID || e.OutputBranch != "master" {
		t.Fatalf("promoted report consistency evidence = %+v", e)
	}
	persisted, ok, err := promotion.Load(d.state, promoted.ID)
	if err != nil || !ok || len(persisted.DownstreamConsistency) != 2 {
		t.Fatalf("persisted consistency evidence = ok=%t err=%v record=%+v", ok, err, persisted.DownstreamConsistency)
	}

	serveCurrent := promotionTestCommit(t, d, "serve", "master", promotionCommitOpts{
		Writes:     map[string]string{"served.txt": "source"},
		Provenance: []string{source.ID},
	})
	reportCurrent := promotionTestCommit(t, d, "report", "master", promotionCommitOpts{
		Writes:     map[string]string{"report.txt": "source"},
		Provenance: []string{serveCurrent.ID},
	})
	jobsBefore := promotionTestJobsFor(d, "serve")
	reportJobsBefore := promotionTestJobsFor(d, "report")

	planReq := promotionRollbackPlanRequestWithPolicy("data@production", promoted.ID, promotion.DownstreamRestore)
	code, raw := promotionTestPostPlan(t, h, planReq)
	if code != http.StatusOK {
		t.Fatalf("restore rollback plan status=%d body=%s", code, raw)
	}
	plan := promotionTestDecodePlan(t, raw)
	if plan.DownstreamPolicy != promotion.DownstreamRestore || plan.DownstreamSummary.Restore != 2 ||
		plan.DownstreamSummary.WillTrigger != 0 || plan.DownstreamSummary.EstimatedJobs != 0 {
		t.Fatalf("restore rollback plan policy=%s summary=%+v", plan.DownstreamPolicy, plan.DownstreamSummary)
	}
	byName := map[string]client.PromotionDownstreamEntry{}
	for _, e := range plan.Downstream {
		byName[e.Pipeline] = e
	}
	if e := byName["serve"]; e.DownstreamOutcome != promotion.DownstreamRestore ||
		e.RestoreTargetRevision != serveBase.ID || e.WillTrigger || e.EstimatedJobs != 0 {
		t.Fatalf("restore serve entry = %+v", e)
	}
	if e := byName["report"]; e.DownstreamOutcome != promotion.DownstreamRestore ||
		e.RestoreTargetRevision != reportBase.ID || e.CurrentOutputRevision != reportCurrent.ID ||
		e.WillTrigger || e.EstimatedJobs != 0 {
		t.Fatalf("restore report entry = %+v", e)
	}

	key := "rollback-restore-policy"
	applyReq := promotionRollbackApplyRequestWithPolicy("data@production", source.ID, key, promotion.DownstreamRestore)
	code, raw = promotionTestPostApply(t, h, applyReq)
	if code != http.StatusOK {
		t.Fatalf("restore rollback apply status=%d body=%s", code, raw)
	}
	rec := promotionTestDecodeRecord(t, raw)
	if rec.DownstreamPolicy != promotion.DownstreamRestore || rec.Result.DownstreamTriggered ||
		rec.Result.DownstreamRestored != 2 || rec.Result.DownstreamRecomputed != 0 {
		t.Fatalf("restore rollback record = %+v result=%+v", rec, rec.Result)
	}
	if head, _ := d.store.BranchHead("data", "production"); head != base.ID {
		t.Fatalf("restore rollback destination head = %q, want %s", head, base.ID)
	}
	if head, _ := d.store.BranchHead("serve", "master"); head != serveBase.ID {
		t.Fatalf("restore rollback serve head = %q, want %s", head, serveBase.ID)
	}
	if head, _ := d.store.BranchHead("report", "master"); head != reportBase.ID {
		t.Fatalf("restore rollback report head = %q, want %s", head, reportBase.ID)
	}
	if jobs := promotionTestJobsFor(d, "serve"); len(jobs) != len(jobsBefore) {
		t.Fatalf("restore rollback changed serve jobs: %d -> %d", len(jobsBefore), len(jobs))
	}
	if jobs := promotionTestJobsFor(d, "report"); len(jobs) != len(reportJobsBefore) {
		t.Fatalf("restore rollback changed report jobs: %d -> %d", len(reportJobsBefore), len(jobs))
	}
	if _, ok := d.loadCommitDelivery(publicationKey("data", "production", base.ID)); ok {
		t.Fatal("restore rollback created a destination delivery")
	}
	if _, ok := d.loadCommitDelivery(publicationKey("serve", "master", serveBase.ID)); ok {
		t.Fatal("restore rollback created a downstream delivery")
	}
	for _, e := range rec.Downstream {
		if e.DownstreamOutcome != promotion.DownstreamRestore || e.RestoreTargetRevision == "" || e.RecomputeJobID != "" {
			t.Fatalf("restore record downstream entry = %+v", e)
		}
	}
}

func TestPromoteRollbackDownstreamRestoreRefusesMissingEvidence(t *testing.T) {
	// Missing restore target: an inconsistent current output with no prior
	// finished revision derived from the restored head.
	d, h, base, source := promotionApplyFixture(t, quality.StatusPassed, true)
	promoted := promotionTestPromote(t, h, "data@production", base.ID, "promote-before-restore-refusal")
	currentOut := promotionTestCommit(t, d, "serve", "master", promotionCommitOpts{
		Writes:     map[string]string{"served.txt": "source"},
		Provenance: []string{source.ID},
	})
	planReq := promotionRollbackPlanRequestWithPolicy("data@production", promoted.ID, promotion.DownstreamRestore)
	code, raw := promotionTestPostPlan(t, h, planReq)
	body := promotionTestDecodeErr(t, raw)
	if code != http.StatusConflict || body.Code != "rollback_restore_unavailable" ||
		body.Reason != "restore_target_missing" || len(body.Details) == 0 || body.Details[0].Pipeline != "serve" {
		t.Fatalf("missing restore target plan status=%d body=%s", code, raw)
	}
	key := "rollback-restore-missing-target"
	applyReq := promotionRollbackApplyRequestWithPolicy("data@production", source.ID, key, promotion.DownstreamRestore)
	code, raw = promotionTestPostApply(t, h, applyReq)
	body = promotionTestDecodeErr(t, raw)
	if code != http.StatusConflict || body.Code != "rollback_restore_unavailable" || body.Reason != "restore_target_missing" {
		t.Fatalf("missing restore target apply status=%d body=%s", code, raw)
	}
	if head, _ := d.store.BranchHead("data", "production"); head != source.ID {
		t.Fatalf("restore refusal moved destination head to %q", head)
	}
	if head, _ := d.store.BranchHead("serve", "master"); head != currentOut.ID {
		t.Fatalf("restore refusal moved downstream head to %q", head)
	}
	if _, err := os.Stat(filepath.Join(d.state, "promotions", promotion.PromotionID(key)+".json")); !os.IsNotExist(err) {
		t.Fatalf("restore refusal created an audit record: %v", err)
	}

	// Missing restore evidence: the selected prior target's blob is gone.
	dEv, hEv, baseEv, sourceEv := promotionApplyFixture(t, quality.StatusPassed, true)
	content := "unique-restore-target-content"
	target := promotionTestCommit(t, dEv, "serve", "master", promotionCommitOpts{
		Writes:     map[string]string{"served.txt": content},
		Provenance: []string{baseEv.ID},
	})
	promotedEv := promotionTestPromote(t, hEv, "data@production", baseEv.ID, "promote-before-restore-evidence")
	promotionTestCommit(t, dEv, "serve", "master", promotionCommitOpts{
		Writes:     map[string]string{"served.txt": "source"},
		Provenance: []string{sourceEv.ID},
	})
	if err := os.Remove(dEv.store.ObjectPath(promotionTestHash(content))); err != nil {
		t.Fatalf("remove restore target blob: %v", err)
	}
	planReqEv := promotionRollbackPlanRequestWithPolicy("data@production", promotedEv.ID, promotion.DownstreamRestore)
	code, raw = promotionTestPostPlan(t, hEv, planReqEv)
	body = promotionTestDecodeErr(t, raw)
	if code != http.StatusConflict || body.Code != "rollback_restore_unavailable" ||
		body.Reason != "restore_evidence_unavailable" || len(body.Details) == 0 ||
		!strings.HasPrefix(body.Details[0].Item, "restore_") || body.Details[0].ID != promotionTestHash(content) {
		t.Fatalf("missing restore evidence plan status=%d body=%s", code, raw)
	}
	evKey := "rollback-restore-missing-evidence"
	code, raw = promotionTestPostApply(t, hEv, promotionRollbackApplyRequestWithPolicy("data@production", sourceEv.ID, evKey, promotion.DownstreamRestore))
	body = promotionTestDecodeErr(t, raw)
	if code != http.StatusConflict || body.Code != "rollback_restore_unavailable" || body.Reason != "restore_evidence_unavailable" {
		t.Fatalf("missing restore evidence apply status=%d body=%s", code, raw)
	}
	if head, _ := dEv.store.BranchHead("data", "production"); head != sourceEv.ID {
		t.Fatalf("restore evidence refusal moved destination head to %q", head)
	}
	if head, _ := dEv.store.BranchHead("serve", "master"); head == target.ID || head == "" {
		t.Fatalf("restore evidence refusal changed downstream head to %q", head)
	}
	if _, err := os.Stat(filepath.Join(dEv.state, "promotions", promotion.PromotionID(evKey)+".json")); !os.IsNotExist(err) {
		t.Fatalf("restore evidence refusal created an audit record: %v", err)
	}
}

func TestPromoteRollbackRestoreRefusesCorruptOrMissingConsistencyEvidence(t *testing.T) {
	d, h, base, source := promotionApplyFixture(t, quality.StatusPassed, true)
	serveBase := promotionTestCommit(t, d, "serve", "master", promotionCommitOpts{
		Writes:     map[string]string{"served.txt": "base"},
		Provenance: []string{base.ID},
	})
	promoted := promotionTestPromote(t, h, "data@production", base.ID, "promote-before-corrupt-evidence")
	promotionTestCommit(t, d, "serve", "master", promotionCommitOpts{
		Writes:     map[string]string{"served.txt": "source"},
		Provenance: []string{source.ID},
	})

	// Mismatched destination revision in persisted evidence is refused.
	rec, ok, err := promotion.Load(d.state, promoted.ID)
	if err != nil || !ok || len(rec.DownstreamConsistency) != 1 {
		t.Fatalf("load promotion evidence = ok=%t err=%v rec=%+v", ok, err, rec.DownstreamConsistency)
	}
	bad := rec
	bad.DownstreamConsistency = append([]client.PromotionDownstreamConsistency{}, rec.DownstreamConsistency...)
	bad.DownstreamConsistency[0].DestinationRevision = source.ID
	if err := d.savePromotionRecord(&bad); err != nil {
		t.Fatalf("save corrupt evidence: %v", err)
	}
	code, raw := promotionTestPostPlan(t, h, promotionRollbackPlanRequestWithPolicy("data@production", promoted.ID, promotion.DownstreamRestore))
	body := promotionTestDecodeErr(t, raw)
	if code != http.StatusConflict || body.Code != "rollback_restore_unavailable" ||
		body.Reason != "restore_evidence_unavailable" || len(body.Details) == 0 || body.Details[0].Item != "restore_evidence" {
		t.Fatalf("mismatched evidence plan status=%d body=%s", code, raw)
	}

	// Missing pipeline evidence entry is refused; restore never guesses.
	missing := rec
	missing.DownstreamConsistency = []client.PromotionDownstreamConsistency{{
		Pipeline: "unrelated", OutputBranch: "master", Revision: serveBase.ID,
		DestinationRevision: base.ID, Consistent: true,
	}}
	if err := d.savePromotionRecord(&missing); err != nil {
		t.Fatalf("save missing evidence: %v", err)
	}
	code, raw = promotionTestPostPlan(t, h, promotionRollbackPlanRequestWithPolicy("data@production", promoted.ID, promotion.DownstreamRestore))
	body = promotionTestDecodeErr(t, raw)
	if code != http.StatusConflict || body.Code != "rollback_restore_unavailable" ||
		body.Reason != "restore_evidence_unavailable" || len(body.Details) == 0 || body.Details[0].Item != "restore_evidence" {
		t.Fatalf("missing evidence plan status=%d body=%s", code, raw)
	}
	if head, _ := d.store.BranchHead("serve", "master"); head == serveBase.ID {
		t.Fatalf("evidence refusal mutated downstream head to %q", head)
	}
}
