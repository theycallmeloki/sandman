package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"sandman/client"
	"sandman/internal/promotion"
	"sandman/internal/quality"
	"sandman/internal/store"
)

func promotionRollbackPlanRequest(destination, promotionID string) client.PromotionPlanRequest {
	return client.PromotionPlanRequest{
		Action:           promotion.ActionRollback,
		Destination:      destination,
		PromotionID:      promotionID,
		ValidationPolicy: promotion.PolicyRequire,
	}
}

func promotionRollbackApplyRequest(destination, expectedHead, key string) client.PromotionApplyRequest {
	return client.PromotionApplyRequest{
		Action:                  promotion.ActionRollback,
		Destination:             destination,
		ExpectedDestinationHead: expectedHead,
		ValidationPolicy:        promotion.PolicyRequire,
		IdempotencyKey:          key,
	}
}

func promotionTestPromote(t *testing.T, h http.Handler, destination, expectedHead, key string) client.PromotionRecord {
	t.Helper()
	req := promotionApplyRequest("data@staging", destination, expectedHead, key)
	code, raw := promotionTestPostApply(t, h, req)
	if code != http.StatusOK {
		t.Fatalf("promote %s status=%d body=%s", key, code, raw)
	}
	return promotionTestDecodeRecord(t, raw)
}

func promotionTestReadFile(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return b
}

func promotionRollbackSeedRecord(t *testing.T, d *daemon, key, destRef, resultingHead, rollbackRevision, completedAt string) client.PromotionRecord {
	t.Helper()
	repo, branch, ok := strings.Cut(destRef, "@")
	if !ok {
		t.Fatalf("bad destRef %q", destRef)
	}
	rec := client.PromotionRecord{
		SchemaVersion:           promotion.SchemaVersion,
		ID:                      promotion.PromotionID(key),
		Action:                  promotion.ActionPromote,
		Status:                  promotion.StatusCompleted,
		IdempotencyKey:          key,
		RequestHash:             "seed-request-hash",
		PlanHash:                "seed-plan-hash",
		Source:                  client.PromotionRevision{Ref: destRef, Repo: repo, Commit: resultingHead, Finished: true},
		Destination:             client.PromotionRecordDestination{Ref: destRef, Repo: repo, Branch: branch, PriorHead: resultingHead, ResultingHead: resultingHead},
		ExpectedDestinationHead: resultingHead,
		ResultRevision:          resultingHead,
		RollbackRevision:        new(rollbackRevision),
		CreatedAt:               completedAt,
		CompletedAt:             completedAt,
		Delivery:                client.PromotionDelivery{Action: "none"},
		Result: client.PromotionRecordResult{
			Applied: true, BranchMoved: true, FromHead: resultingHead, ToHead: resultingHead,
		},
	}
	if err := d.savePromotionRecord(&rec); err != nil {
		t.Fatalf("save seeded record: %v", err)
	}
	return rec
}

func TestPromoteRollbackRestoresPriorRevisionOnce(t *testing.T) {
	d, h, base, source := promotionApplyFixture(t, quality.StatusPassed, true)
	promoted := promotionTestPromote(t, h, "data@production", base.ID, "promote-for-rollback")
	promoteFile := filepath.Join(d.state, "promotions", promoted.ID+".json")
	promoteBefore := promotionTestReadFile(t, promoteFile)
	jobsBefore := promotionTestJobsFor(d, "serve")
	if len(jobsBefore) != 1 {
		t.Fatalf("promotion jobs = %d, want 1", len(jobsBefore))
	}

	// Rollback plan is read-only, deterministic, and previews the restore.
	stateBefore := promotionTestSnapshotState(t, d)
	reqPlan := promotionRollbackPlanRequest("data@production", "")
	code, raw1 := promotionTestPostPlan(t, h, reqPlan)
	if code != http.StatusOK {
		t.Fatalf("rollback plan status=%d body=%s", code, raw1)
	}
	code, raw2 := promotionTestPostPlan(t, h, reqPlan)
	if code != http.StatusOK || !bytes.Equal(raw1, raw2) {
		t.Fatalf("rollback plan not deterministic: status=%d\n%s\n%s", code, raw1, raw2)
	}
	plan := promotionTestDecodePlan(t, raw1)
	if plan.SchemaVersion != promotion.SchemaVersion || !plan.DryRun || plan.Action != promotion.ActionRollback ||
		plan.RollbackOf != promoted.ID || plan.RollbackRevision != nil || plan.NoChanges || !plan.Applyable ||
		plan.Source.Commit != base.ID || plan.Source.Repo != "data" || plan.Source.Ref != "data@"+base.ID ||
		plan.Destination.Ref != "data@production" || plan.ExpectedDestinationHead != source.ID ||
		plan.ResultRevision != base.ID || plan.PlanHash == "" {
		t.Fatalf("rollback plan = %+v", plan)
	}
	if plan.Diff.BaseRevision != source.ID || plan.Diff.HeadRevision != base.ID || plan.Diff.TotalChanges != 3 {
		t.Fatalf("rollback plan diff = %+v", plan.Diff)
	}
	if len(plan.Downstream) == 0 {
		t.Fatalf("rollback plan missing downstream impact preview")
	}
	for _, e := range plan.Downstream {
		if e.WillTrigger || e.EstimatedJobs != 0 || e.Reason != "rollback does not notify downstream" {
			t.Fatalf("rollback downstream entry = %+v", e)
		}
	}
	if plan.Delivery.Action != "none" || plan.Delivery.Notify || plan.Delivery.Reason != "rollback does not notify downstream" {
		t.Fatalf("rollback delivery preview = %+v", plan.Delivery)
	}
	stateAfterPlan := promotionTestSnapshotState(t, d)
	if len(stateBefore) != len(stateAfterPlan) {
		t.Fatalf("rollback plan mutated state")
	}
	for k, v := range stateBefore {
		if stateAfterPlan[k] != v {
			t.Fatalf("rollback plan mutated %s", k)
		}
	}

	// Apply rollback: destination returns to the recorded prior head exactly
	// once, no downstream delivery/job is created or replayed, and the
	// original promotion record remains untouched.
	key := "rollback-happy-key"
	req := promotionRollbackApplyRequest("data@production", source.ID, key)
	code, raw := promotionTestPostApply(t, h, req)
	if code != http.StatusOK {
		t.Fatalf("rollback apply status=%d body=%s", code, raw)
	}
	rec := promotionTestDecodeRecord(t, raw)
	wantID := promotion.PromotionID(key)
	if rec.ID != wantID || rec.Action != promotion.ActionRollback || rec.Status != promotion.StatusCompleted || rec.Replayed ||
		rec.RollbackOf != promoted.ID || rec.RollbackRevision != nil || rec.NoChanges ||
		rec.Source.Commit != base.ID || rec.ExpectedDestinationHead != source.ID ||
		rec.ResultRevision != base.ID || rec.Destination.PriorHead != source.ID || rec.Destination.ResultingHead != base.ID {
		t.Fatalf("rollback record = %+v", rec)
	}
	if !rec.Result.Applied || !rec.Result.BranchMoved || rec.Result.DownstreamTriggered ||
		rec.Result.FromHead != source.ID || rec.Result.ToHead != base.ID || rec.Result.DeliveryKey != "" || rec.Result.DeliveryAction != "" {
		t.Fatalf("rollback result = %+v", rec.Result)
	}
	if rec.Delivery.Action != "none" || rec.Delivery.Notify || rec.Error != nil {
		t.Fatalf("rollback delivery/error = %+v / %+v", rec.Delivery, rec.Error)
	}
	if head, _ := d.store.BranchHead("data", "production"); head != base.ID {
		t.Fatalf("head after rollback = %q, want %s", head, base.ID)
	}
	if jobs := promotionTestJobsFor(d, "serve"); len(jobs) != 1 || jobs[0].ID != jobsBefore[0].ID {
		t.Fatalf("rollback changed downstream jobs: %+v", jobs)
	}
	if got := promotionTestReadFile(t, promoteFile); !bytes.Equal(promoteBefore, got) {
		t.Fatal("rollback modified the original promotion audit record")
	}
	rollbackFile := filepath.Join(d.state, "promotions", wantID+".json")
	rollbackBytes := promotionTestReadFile(t, rollbackFile)
	if bytes.Contains(rollbackBytes, []byte(`"replayed"`)) {
		t.Fatalf("replayed persisted in rollback audit manifest: %s", rollbackBytes)
	}
	var disk client.PromotionRecord
	if err := json.Unmarshal(rollbackBytes, &disk); err != nil {
		t.Fatalf("decode rollback audit manifest: %v", err)
	}
	if disk.Action != promotion.ActionRollback || disk.Status != promotion.StatusCompleted || disk.RollbackOf != promoted.ID ||
		disk.Destination.PriorHead != source.ID || disk.Destination.ResultingHead != base.ID ||
		disk.Result.Applied != true || disk.Result.BranchMoved != true || disk.Result.DownstreamTriggered ||
		disk.CompletedAt == "" || disk.AppliedAt == "" {
		t.Fatalf("disk rollback audit manifest = %+v", disk)
	}
	for _, ts := range []string{disk.CreatedAt, disk.AppliedAt, disk.CompletedAt} {
		if _, err := time.Parse(time.RFC3339Nano, ts); err != nil {
			t.Fatalf("rollback audit timestamp %q: %v", ts, err)
		}
	}

	// Same key replay returns the terminal record with replayed:true and
	// never rewrites the audit manifest or moves the ref/jobs again.
	code, raw = promotionTestPostApply(t, h, req)
	if code != http.StatusOK {
		t.Fatalf("rollback replay status=%d body=%s", code, raw)
	}
	replayed := promotionTestDecodeRecord(t, raw)
	if !replayed.Replayed || replayed.ID != rec.ID || replayed.Status != promotion.StatusCompleted ||
		replayed.ResultRevision != base.ID || replayed.Result.ToHead != base.ID {
		t.Fatalf("rollback replay = %+v", replayed)
	}
	if got := promotionTestReadFile(t, rollbackFile); !bytes.Equal(rollbackBytes, got) {
		t.Fatal("rollback replay rewrote the terminal audit record")
	}
	if head, _ := d.store.BranchHead("data", "production"); head != base.ID {
		t.Fatalf("head after replay = %q", head)
	}
	if jobs := promotionTestJobsFor(d, "serve"); len(jobs) != 1 {
		t.Fatalf("rollback replay created jobs: %d", len(jobs))
	}

	// A second rollback is refused until a new promotion is applied.
	secondKey := "rollback-second-key"
	code, raw = promotionTestPostApply(t, h, promotionRollbackApplyRequest("data@production", base.ID, secondKey))
	if code != http.StatusConflict {
		t.Fatalf("second rollback status=%d body=%s", code, raw)
	}
	body := promotionTestDecodeErr(t, raw)
	if body.Code != "rollback_unavailable" || body.Reason != promotion.ReasonAlreadyRolledBack {
		t.Fatalf("second rollback error = %+v", body)
	}
	if head, _ := d.store.BranchHead("data", "production"); head != base.ID {
		t.Fatalf("second rollback moved head to %q", head)
	}
	if _, err := os.Stat(filepath.Join(d.state, "promotions", promotion.PromotionID(secondKey)+".json")); !os.IsNotExist(err) {
		t.Fatalf("second rollback created an audit record: %v", err)
	}
	code, raw = promotionTestPostPlan(t, h, promotionRollbackPlanRequest("data@production", ""))
	if code != http.StatusConflict || promotionTestDecodeErr(t, raw).Reason != promotion.ReasonAlreadyRolledBack {
		t.Fatalf("plan after rollback status=%d body=%s", code, raw)
	}
	code, raw = promotionTestPostPlan(t, h, promotionRollbackPlanRequest("data@production", promoted.ID))
	if code != http.StatusConflict || promotionTestDecodeErr(t, raw).Reason != promotion.ReasonPromotionNotLatest {
		t.Fatalf("explicit stale promotion plan status=%d body=%s", code, raw)
	}

	// A new promotion after rollback works and remains the active operation.
	promoted2 := promotionTestPromote(t, h, "data@production", base.ID, "promote-after-rollback")
	if promoted2.Status != promotion.StatusCompleted || promoted2.ResultRevision != source.ID ||
		promoted2.Result.DownstreamTriggered || promoted2.Result.DeliveryAction != "already_delivered" ||
		promoted2.RollbackRevision == nil || *promoted2.RollbackRevision != base.ID {
		t.Fatalf("post-rollback promotion = %+v", promoted2)
	}
	if head, _ := d.store.BranchHead("data", "production"); head != source.ID {
		t.Fatalf("post-rollback promotion head = %q, want %s", head, source.ID)
	}
	if jobs := promotionTestJobsFor(d, "serve"); len(jobs) != 1 {
		t.Fatalf("post-rollback promotion replayed delivery jobs: %d", len(jobs))
	}
	code, raw = promotionTestPostPlan(t, h, promotionRollbackPlanRequest("data@production", promoted.ID))
	if code != http.StatusConflict {
		t.Fatalf("old explicit promotion plan status=%d body=%s", code, raw)
	}
	code, raw = promotionTestPostPlan(t, h, promotionRollbackPlanRequest("data@production", promoted2.ID))
	if code != http.StatusOK {
		t.Fatalf("new explicit promotion plan status=%d body=%s", code, raw)
	}
	newPlan := promotionTestDecodePlan(t, raw)
	if newPlan.RollbackOf != promoted2.ID || newPlan.ResultRevision != base.ID {
		t.Fatalf("new explicit rollback plan = %+v", newPlan)
	}
}

func TestPromoteRollbackSelectionStaleAndErrors(t *testing.T) {
	// No promotion at all.
	d, h, base, _ := promotionApplyFixture(t, quality.StatusPassed, false)
	code, raw := promotionTestPostPlan(t, h, promotionRollbackPlanRequest("data@production", ""))
	if code != http.StatusConflict || promotionTestDecodeErr(t, raw).Code != "rollback_unavailable" ||
		promotionTestDecodeErr(t, raw).Reason != promotion.ReasonNoActivePromotion {
		t.Fatalf("no-promotion plan status=%d body=%s", code, raw)
	}
	code, raw = promotionTestPostApply(t, h, promotionRollbackApplyRequest("data@production", base.ID, "no-promo-key"))
	if code != http.StatusConflict || promotionTestDecodeErr(t, raw).Reason != promotion.ReasonNoActivePromotion {
		t.Fatalf("no-promotion apply status=%d body=%s", code, raw)
	}
	if head, _ := d.store.BranchHead("data", "production"); head != base.ID {
		t.Fatalf("no-promotion apply moved head to %q", head)
	}
	if _, err := os.Stat(filepath.Join(d.state, "promotions", promotion.PromotionID("no-promo-key")+".json")); !os.IsNotExist(err) {
		t.Fatalf("selection failure created audit record: %v", err)
	}

	// External head movement after promotion.
	promoted := promotionTestPromote(t, h, "data@production", base.ID, "promote-head-moved")
	moved := promotionTestCommit(t, d, "data", "production", promotionCommitOpts{Writes: map[string]string{"external.txt": "x"}})
	code, raw = promotionTestPostPlan(t, h, promotionRollbackPlanRequest("data@production", ""))
	if code != http.StatusConflict {
		t.Fatalf("head-moved plan status=%d body=%s", code, raw)
	}
	if body := promotionTestDecodeErr(t, raw); body.Code != "rollback_unavailable" || body.Reason != promotion.ReasonDestinationHeadMoved {
		t.Fatalf("head-moved plan error = %+v", body)
	}
	code, raw = promotionTestPostPlan(t, h, promotionRollbackPlanRequest("data@production", promoted.ID))
	if body := promotionTestDecodeErr(t, raw); code != http.StatusConflict || body.Code != "rollback_stale" ||
		body.Reason != promotion.ReasonDestinationHeadMoved {
		t.Fatalf("head-moved explicit plan status=%d body=%s", code, raw)
	}
	code, raw = promotionTestPostApply(t, h, promotionRollbackApplyRequest("data@production", moved.ID, "head-moved-key"))
	if code != http.StatusConflict || promotionTestDecodeErr(t, raw).Reason != promotion.ReasonDestinationHeadMoved {
		t.Fatalf("head-moved apply status=%d body=%s", code, raw)
	}
	if head, _ := d.store.BranchHead("data", "production"); head != moved.ID {
		t.Fatalf("head-moved apply changed head to %q", head)
	}

	// Explicit old promotion after a newer promotion.
	d2, h2, base2, _ := promotionApplyFixture(t, quality.StatusPassed, false)
	p1 := promotionTestPromote(t, h2, "data@production", base2.ID, "promote-p1")
	source2 := promotionTestCommit(t, d2, "data", "staging", promotionCommitOpts{Writes: map[string]string{"v2.txt": "v2"}})
	p2 := promotionTestPromote(t, h2, "data@production", p1.ResultRevision, "promote-p2")
	if head, _ := d2.store.BranchHead("data", "production"); head != source2.ID {
		t.Fatalf("second promotion head = %q, want %s", head, source2.ID)
	}
	code, raw = promotionTestPostPlan(t, h2, promotionRollbackPlanRequest("data@production", p1.ID))
	if body := promotionTestDecodeErr(t, raw); code != http.StatusConflict || body.Code != "rollback_stale" ||
		body.Reason != promotion.ReasonPromotionNotLatest {
		t.Fatalf("old promotion plan status=%d body=%s", code, raw)
	}
	code, raw = promotionTestPostPlan(t, h2, promotionRollbackPlanRequest("data@production", p2.ID))
	if code != http.StatusOK {
		t.Fatalf("latest explicit promotion plan status=%d body=%s", code, raw)
	}
	latestPlan := promotionTestDecodePlan(t, raw)
	if latestPlan.RollbackOf != p2.ID || latestPlan.ResultRevision != p1.ResultRevision {
		t.Fatalf("latest explicit plan = %+v", latestPlan)
	}

	// Stale expected head on apply: structured destination_head_changed,
	// persisted conflict record, no ref movement, replayed refusal.
	staleKey := "rollback-stale-head"
	code, raw = promotionTestPostApply(t, h2, promotionRollbackApplyRequest("data@production", base2.ID, staleKey))
	if body := promotionTestDecodeErr(t, raw); code != http.StatusConflict || body.Code != "destination_head_changed" ||
		body.ExpectedDestinationHead != base2.ID || body.CurrentDestinationHead != source2.ID ||
		body.PromotionID != promotion.PromotionID(staleKey) || body.IdempotencyKey != staleKey {
		t.Fatalf("stale rollback apply status=%d body=%s", code, raw)
	}
	if head, _ := d2.store.BranchHead("data", "production"); head != source2.ID {
		t.Fatalf("stale rollback moved head to %q", head)
	}
	staleRec, ok, err := promotion.Load(d2.state, promotion.PromotionID(staleKey))
	if err != nil || !ok || staleRec.Status != promotion.StatusConflict || staleRec.RollbackOf != p2.ID ||
		staleRec.Error == nil || staleRec.Error.Code != "destination_head_changed" {
		t.Fatalf("stale rollback record = %+v ok=%t err=%v", staleRec, ok, err)
	}
	staleFile, _ := os.ReadFile(filepath.Join(d2.state, "promotions", promotion.PromotionID(staleKey)+".json"))
	code, raw = promotionTestPostApply(t, h2, promotionRollbackApplyRequest("data@production", base2.ID, staleKey))
	if body := promotionTestDecodeErr(t, raw); code != http.StatusConflict || body.Code != "destination_head_changed" || !body.Replayed {
		t.Fatalf("stale rollback replay status=%d body=%s", code, raw)
	}
	staleFileAfter, _ := os.ReadFile(filepath.Join(d2.state, "promotions", promotion.PromotionID(staleKey)+".json"))
	if !bytes.Equal(staleFile, staleFileAfter) {
		t.Fatal("stale rollback replay rewrote conflict record")
	}

	// Source/target pin mismatch and plan hash pin mismatch.
	pinKey := "rollback-target-pin"
	reqPin := promotionRollbackApplyRequest("data@production", source2.ID, pinKey)
	reqPin.ExpectedSourceCommit = base2.ID
	code, raw = promotionTestPostApply(t, h2, reqPin)
	if body := promotionTestDecodeErr(t, raw); code != http.StatusConflict || body.Code != "source_revision_changed" {
		t.Fatalf("rollback target pin status=%d body=%s", code, raw)
	}
	planKey := "rollback-plan-pin"
	reqPlan := promotionRollbackApplyRequest("data@production", source2.ID, planKey)
	reqPlan.ExpectedPlanHash = strings.Repeat("0", 64)
	code, raw = promotionTestPostApply(t, h2, reqPlan)
	if body := promotionTestDecodeErr(t, raw); code != http.StatusConflict || body.Code != "plan_stale" {
		t.Fatalf("rollback plan pin status=%d body=%s", code, raw)
	}
	if head, _ := d2.store.BranchHead("data", "production"); head != source2.ID {
		t.Fatalf("pin refusals moved head to %q", head)
	}

	// Bare destination is invalid for rollback.
	code, raw = promotionTestPostApplyRaw(t, h2, `{"action":"rollback","destination":"production","expectedDestinationHead":"`+source2.ID+`","idempotencyKey":"bare-key"}`)
	if code != http.StatusBadRequest || promotionTestDecodeErr(t, raw).Code != "invalid_destination_ref" {
		t.Fatalf("bare rollback destination status=%d body=%s", code, raw)
	}
	// Source is forbidden for rollback.
	code, raw = promotionTestPostApplyRaw(t, h2, `{"action":"rollback","source":"data@staging","destination":"data@production","expectedDestinationHead":"`+source2.ID+`","idempotencyKey":"source-key"}`)
	if code != http.StatusBadRequest || promotionTestDecodeErr(t, raw).Code != "invalid_request" {
		t.Fatalf("rollback with source status=%d body=%s", code, raw)
	}

	// Explicit missing record, corrupt record, and missing rollback target.
	missingID := "promo-" + strings.Repeat("0", 32)
	code, raw = promotionTestPostPlan(t, h2, promotionRollbackPlanRequest("data@production", missingID))
	if code != http.StatusNotFound || promotionTestDecodeErr(t, raw).Code != "promotion_not_found" {
		t.Fatalf("missing promotion plan status=%d body=%s", code, raw)
	}
	code, raw = promotionTestPostApply(t, h2, func() client.PromotionApplyRequest {
		r := promotionRollbackApplyRequest("data@production", source2.ID, "missing-promo-key")
		r.PromotionID = missingID
		return r
	}())
	if code != http.StatusNotFound || promotionTestDecodeErr(t, raw).Code != "promotion_not_found" {
		t.Fatalf("missing promotion apply status=%d body=%s", code, raw)
	}
	if _, err := os.Stat(filepath.Join(d2.state, "promotions", promotion.PromotionID("missing-promo-key")+".json")); !os.IsNotExist(err) {
		t.Fatalf("missing promotion apply created audit record: %v", err)
	}

	dCorrupt, hCorrupt, baseC, _ := promotionApplyFixture(t, quality.StatusPassed, false)
	promotedC := promotionTestPromote(t, hCorrupt, "data@production", baseC.ID, "promote-corrupt")
	corruptPath := filepath.Join(dCorrupt.state, "promotions", promotedC.ID+".json")
	if err := os.WriteFile(corruptPath, []byte("{not-json"), 0o644); err != nil {
		t.Fatal(err)
	}
	code, raw = promotionTestPostPlan(t, hCorrupt, promotionRollbackPlanRequest("data@production", ""))
	if code != http.StatusInternalServerError || promotionTestDecodeErr(t, raw).Code != "persistence_failed" {
		t.Fatalf("corrupt record plan status=%d body=%s", code, raw)
	}
	code, raw = promotionTestPostApply(t, hCorrupt, promotionRollbackApplyRequest("data@production", promotedC.ResultRevision, "corrupt-key"))
	if code != http.StatusInternalServerError || promotionTestDecodeErr(t, raw).Code != "persistence_failed" {
		t.Fatalf("corrupt record apply status=%d body=%s", code, raw)
	}
	if head, _ := dCorrupt.store.BranchHead("data", "production"); head != promotedC.ResultRevision {
		t.Fatalf("corrupt record apply moved head to %q", head)
	}

	dMissing, hMissing, baseM, _ := promotionApplyFixture(t, quality.StatusPassed, false)
	promotedM := promotionTestPromote(t, hMissing, "data@production", baseM.ID, "promote-target-gone")
	commitPath := filepath.Join(dMissing.store.RepoDir("data"), "commits", baseM.ID+".json")
	if err := os.Remove(commitPath); err != nil {
		t.Fatalf("remove rollback target commit: %v", err)
	}
	code, raw = promotionTestPostPlan(t, hMissing, promotionRollbackPlanRequest("data@production", ""))
	if body := promotionTestDecodeErr(t, raw); code != http.StatusConflict || body.Code != "rollback_unavailable" ||
		body.Reason != promotion.ReasonRollbackRevisionUnavailable {
		t.Fatalf("missing rollback target plan status=%d body=%s", code, raw)
	}
	code, raw = promotionTestPostApply(t, hMissing, promotionRollbackApplyRequest("data@production", promotedM.ResultRevision, "missing-target-key"))
	if body := promotionTestDecodeErr(t, raw); code != http.StatusConflict || body.Code != "rollback_unavailable" ||
		body.Reason != promotion.ReasonRollbackRevisionUnavailable {
		t.Fatalf("missing rollback target apply status=%d body=%s", code, raw)
	}
	if head, _ := dMissing.store.BranchHead("data", "production"); head != promotedM.ResultRevision {
		t.Fatalf("missing rollback target moved head to %q", head)
	}
}

func TestPromoteRollbackPreviewValidationPinsAndEmptyTarget(t *testing.T) {
	// Rollback target carries failed quality evidence: require refuses,
	// advisory applies with recorded override.
	d, h, base, source := promotionApplyFixture(t, quality.StatusPassed, false)
	baseJob := promotionTestJobRec("job-base", "train", base.ID, "manifest-base", nil)
	promotionTestWriteJob(t, d, baseJob)
	if err := quality.SaveReport(d.jobDir(baseJob.ID), quality.Report{
		SchemaVersion: quality.SchemaVersion, JobID: baseJob.ID, Pipeline: baseJob.Pipeline,
		OutputCommit: base.ID, Passed: false,
		Checks: []quality.CheckResult{{Name: "requiredPaths", Type: quality.TypeBuiltin, Status: quality.StatusFailed, Passed: false, Reason: "rollback target failed"}},
	}); err != nil {
		t.Fatalf("save base quality report: %v", err)
	}
	promoted := promotionTestPromote(t, h, "data@production", base.ID, "promote-before-rollback-validation")
	code, raw := promotionTestPostPlan(t, h, promotionRollbackPlanRequest("data@production", ""))
	if code != http.StatusOK {
		t.Fatalf("failed-target rollback plan status=%d body=%s", code, raw)
	}
	blocked := promotionTestDecodePlan(t, raw)
	if blocked.Applyable || blocked.Validation.Outcome != promotion.OutcomeFailed ||
		len(blocked.Blocking) == 0 || blocked.Blocking[0].Code != "validation_failed" || blocked.RollbackOf != promoted.ID {
		t.Fatalf("blocked rollback plan = %+v", blocked)
	}
	requireKey := "rollback-require-failed"
	code, raw = promotionTestPostApply(t, h, promotionRollbackApplyRequest("data@production", source.ID, requireKey))
	if body := promotionTestDecodeErr(t, raw); code != http.StatusUnprocessableEntity || body.Code != "validation_failed" {
		t.Fatalf("rollback require failed status=%d body=%s", code, raw)
	}
	if head, _ := d.store.BranchHead("data", "production"); head != source.ID {
		t.Fatalf("validation refusal moved head to %q", head)
	}
	rejected, ok, err := promotion.Load(d.state, promotion.PromotionID(requireKey))
	if err != nil || !ok || rejected.Status != promotion.StatusRejected || rejected.Action != promotion.ActionRollback ||
		rejected.RollbackOf != promoted.ID || rejected.Error == nil || rejected.Error.Code != "validation_failed" {
		t.Fatalf("rejected rollback record = %+v ok=%t err=%v", rejected, ok, err)
	}

	advisoryPlanReq := promotionRollbackPlanRequest("data@production", "")
	advisoryPlanReq.ValidationPolicy = promotion.PolicyAdvisory
	code, raw = promotionTestPostPlan(t, h, advisoryPlanReq)
	if code != http.StatusOK {
		t.Fatalf("advisory rollback plan status=%d body=%s", code, raw)
	}
	advisoryPlan := promotionTestDecodePlan(t, raw)
	if !advisoryPlan.Applyable || !advisoryPlan.Validation.Overridden || advisoryPlan.Validation.Policy != promotion.PolicyAdvisory ||
		len(advisoryPlan.Warnings) == 0 {
		t.Fatalf("advisory rollback plan = %+v", advisoryPlan)
	}
	advisoryReq := promotionRollbackApplyRequest("data@production", source.ID, "rollback-advisory")
	advisoryReq.ValidationPolicy = promotion.PolicyAdvisory
	advisoryReq.ExpectedPlanHash = advisoryPlan.PlanHash
	code, raw = promotionTestPostApply(t, h, advisoryReq)
	if code != http.StatusOK {
		t.Fatalf("advisory rollback apply status=%d body=%s", code, raw)
	}
	advisoryRec := promotionTestDecodeRecord(t, raw)
	if advisoryRec.Status != promotion.StatusCompleted || !advisoryRec.Validation.Overridden ||
		advisoryRec.Validation.Outcome != promotion.OutcomeFailed || advisoryRec.PlanHash != advisoryPlan.PlanHash {
		t.Fatalf("advisory rollback record = %+v", advisoryRec)
	}
	if head, _ := d.store.BranchHead("data", "production"); head != base.ID {
		t.Fatalf("advisory rollback head = %q, want %s", head, base.ID)
	}

	// Rollback target with missing blob refuses source_evidence_unavailable
	// without moving the ref.
	dBlob, hBlob, baseB, sourceB := promotionApplyFixture(t, quality.StatusPassed, false)
	promotedB := promotionTestPromote(t, hBlob, "data@production", baseB.ID, "promote-before-blob-rollback")
	if err := os.Remove(dBlob.store.ObjectPath(promotionTestHash("old"))); err != nil {
		t.Fatalf("remove rollback target blob: %v", err)
	}
	code, raw = promotionTestPostPlan(t, hBlob, promotionRollbackPlanRequest("data@production", ""))
	if body := promotionTestDecodeErr(t, raw); code != http.StatusConflict || body.Code != "source_evidence_unavailable" ||
		len(body.Details) == 0 || body.Details[0].Item != "source_blob" {
		t.Fatalf("rollback missing blob plan status=%d body=%s", code, raw)
	}
	code, raw = promotionTestPostApply(t, hBlob, promotionRollbackApplyRequest("data@production", sourceB.ID, "rollback-missing-blob"))
	if body := promotionTestDecodeErr(t, raw); code != http.StatusConflict || body.Code != "source_evidence_unavailable" {
		t.Fatalf("rollback missing blob apply status=%d body=%s", code, raw)
	}
	if head, _ := dBlob.store.BranchHead("data", "production"); head != sourceB.ID {
		t.Fatalf("missing blob rollback moved head to %q", head)
	}
	_ = promotedB

	// Empty rollback target requires explicit allowEmpty.
	dEmpty := newExplainTestDaemon(t)
	emptyBase := promotionTestCommit(t, dEmpty, "data", "master", promotionCommitOpts{Empty: true})
	promotionTestBranch(t, dEmpty, "data", "production", emptyBase.ID)
	promotionTestBranch(t, dEmpty, "data", "staging", emptyBase.ID)
	sourceEmptyFixture := promotionTestCommit(t, dEmpty, "data", "staging", promotionCommitOpts{Writes: map[string]string{"x.txt": "x"}})
	hEmpty := promotionTestHandler(dEmpty)
	promotedEmpty := promotionTestPromote(t, hEmpty, "data@production", emptyBase.ID, "promote-before-empty-rollback")
	code, raw = promotionTestPostPlan(t, hEmpty, promotionRollbackPlanRequest("data@production", ""))
	if code != http.StatusOK {
		t.Fatalf("empty target plan status=%d body=%s", code, raw)
	}
	emptyPlan := promotionTestDecodePlan(t, raw)
	if emptyPlan.Applyable || len(emptyPlan.Blocking) == 0 || emptyPlan.Blocking[0].Code != "source_empty" || emptyPlan.RollbackOf != promotedEmpty.ID {
		t.Fatalf("empty target plan = %+v", emptyPlan)
	}
	code, raw = promotionTestPostApply(t, hEmpty, promotionRollbackApplyRequest("data@production", sourceEmptyFixture.ID, "rollback-empty-denied"))
	if body := promotionTestDecodeErr(t, raw); code != http.StatusUnprocessableEntity || body.Code != "source_empty" {
		t.Fatalf("empty target apply status=%d body=%s", code, raw)
	}
	if head, _ := dEmpty.store.BranchHead("data", "production"); head != sourceEmptyFixture.ID {
		t.Fatalf("empty rollback refusal moved head to %q", head)
	}
	allowReq := promotionRollbackApplyRequest("data@production", sourceEmptyFixture.ID, "rollback-empty-allowed")
	allowReq.AllowEmpty = true
	code, raw = promotionTestPostApply(t, hEmpty, allowReq)
	if code != http.StatusOK {
		t.Fatalf("empty target allowEmpty apply status=%d body=%s", code, raw)
	}
	allowRec := promotionTestDecodeRecord(t, raw)
	if allowRec.Status != promotion.StatusCompleted || allowRec.ResultRevision != emptyBase.ID || allowRec.Source.Empty != true {
		t.Fatalf("empty target allowEmpty record = %+v", allowRec)
	}
	if head, _ := dEmpty.store.BranchHead("data", "production"); head != emptyBase.ID {
		t.Fatalf("empty allowEmpty rollback head = %q, want %s", head, emptyBase.ID)
	}
}

func TestPromoteRollbackLostResponseRecoveryAndNoop(t *testing.T) {
	// Open rollback record + unchanged head → startup recovery marks aborted;
	// same-key retry returns promotion_aborted (replayed) and never applies.
	d, h, base, source := promotionApplyFixture(t, quality.StatusPassed, false)
	promoted := promotionTestPromote(t, h, "data@production", base.ID, "promote-lost-open")
	plan, apiErr := d.buildRollbackPromotionPlan(promotionRollbackPlanRequest("data@production", ""), mustPromotionDestRef(t, "data@production"))
	if apiErr != nil {
		t.Fatalf("build rollback plan: %v", apiErr)
	}
	key := "rollback-lost-open-key"
	req := promotionRollbackApplyRequest("data@production", source.ID, key)
	hash, err := promotion.RequestHash(promotion.RequestIdentity{
		Action: promotion.ActionRollback, Destination: "data@production", ExpectedDestinationHead: source.ID,
		ValidationPolicy: promotion.PolicyRequire,
	})
	if err != nil {
		t.Fatal(err)
	}
	rec := promotionRecordFromPlan(plan, req, hash, promotion.PromotionID(key), store.Now())
	rec.Status = promotion.StatusOpen
	rec.Destination.PriorHead = source.ID
	rec.Destination.ResultingHead = source.ID
	rec.Result = client.PromotionRecordResult{FromHead: source.ID, ToHead: source.ID}
	if err := d.savePromotionRecord(&rec); err != nil {
		t.Fatal(err)
	}
	d.reconcilePromotionRecords()
	aborted, ok, err := promotion.Load(d.state, promotion.PromotionID(key))
	if err != nil || !ok || aborted.Status != promotion.StatusAborted || aborted.Error == nil ||
		aborted.Error.Code != "promotion_aborted" || aborted.RollbackOf != promoted.ID {
		t.Fatalf("aborted rollback record = %+v ok=%t err=%v", aborted, ok, err)
	}
	code, raw := promotionTestPostApply(t, h, req)
	if body := promotionTestDecodeErr(t, raw); code != http.StatusConflict || body.Code != "promotion_aborted" || !body.Replayed {
		t.Fatalf("aborted rollback retry status=%d body=%s", code, raw)
	}
	if head, _ := d.store.BranchHead("data", "production"); head != source.ID {
		t.Fatalf("aborted rollback moved head to %q", head)
	}

	// Open record + CAS already moved: recovery/first retry finalizes
	// completed without re-moving or creating a delivery; by-key discovers it.
	d2, h2, base2, source2 := promotionApplyFixture(t, quality.StatusPassed, true)
	promoted2 := promotionTestPromote(t, h2, "data@production", base2.ID, "promote-lost-cas")
	promoteFile2 := filepath.Join(d2.state, "promotions", promoted2.ID+".json")
	promoteBefore2 := promotionTestReadFile(t, promoteFile2)
	jobsBefore := promotionTestJobsFor(d2, "serve")
	plan2, apiErr := d2.buildRollbackPromotionPlan(promotionRollbackPlanRequest("data@production", ""), mustPromotionDestRef(t, "data@production"))
	if apiErr != nil {
		t.Fatalf("build rollback plan 2: %v", apiErr)
	}
	key2 := "rollback-lost-cas-key"
	req2 := promotionRollbackApplyRequest("data@production", source2.ID, key2)
	hash2, _ := promotion.RequestHash(promotion.RequestIdentity{
		Action: promotion.ActionRollback, Destination: "data@production", ExpectedDestinationHead: source2.ID,
		ValidationPolicy: promotion.PolicyRequire,
	})
	rec2 := promotionRecordFromPlan(plan2, req2, hash2, promotion.PromotionID(key2), store.Now())
	rec2.Status = promotion.StatusOpen
	if _, err := d2.store.RetargetBranchExpected("data", "production", base2.ID, source2.ID); err != nil {
		t.Fatalf("simulate rollback CAS: %v", err)
	}
	if err := d2.savePromotionRecord(&rec2); err != nil {
		t.Fatal(err)
	}
	byKeyReq := httptest.NewRequest(http.MethodGet, "/api/v1/promotions/by-key/"+key2, nil)
	byKeyRR := httptest.NewRecorder()
	h2.ServeHTTP(byKeyRR, byKeyReq)
	if byKeyRR.Code != http.StatusOK {
		t.Fatalf("by-key rollback recovery status=%d body=%s", byKeyRR.Code, byKeyRR.Body.Bytes())
	}
	discovered := promotionTestDecodeRecord(t, byKeyRR.Body.Bytes())
	if discovered.Status != promotion.StatusCompleted || discovered.Action != promotion.ActionRollback ||
		discovered.ResultRevision != base2.ID || discovered.RollbackOf != promoted2.ID ||
		discovered.Result.DownstreamTriggered || discovered.Result.BranchMoved != true {
		t.Fatalf("by-key recovered rollback = %+v", discovered)
	}
	code, raw = promotionTestPostApply(t, h2, req2)
	if code != http.StatusOK {
		t.Fatalf("recovered rollback retry status=%d body=%s", code, raw)
	}
	replayed := promotionTestDecodeRecord(t, raw)
	if !replayed.Replayed || replayed.Status != promotion.StatusCompleted || replayed.ResultRevision != base2.ID {
		t.Fatalf("recovered rollback thread = %+v", replayed)
	}
	if head, _ := d2.store.BranchHead("data", "production"); head != base2.ID {
		t.Fatalf("recovered rollback head = %q, want %s", head, base2.ID)
	}
	if _, ok := d2.loadCommitDelivery(publicationKey("data", "production", base2.ID)); ok {
		t.Fatal("rollback recovery created a delivery for the restored revision")
	}
	if jobs := promotionTestJobsFor(d2, "serve"); len(jobs) != len(jobsBefore) {
		t.Fatalf("rollback recovery changed jobs: %d -> %d", len(jobsBefore), len(jobs))
	}
	if got := promotionTestReadFile(t, promoteFile2); !bytes.Equal(promoteBefore2, got) {
		t.Fatal("rollback recovery modified the original promotion record")
	}

	// No-op rollback: a completed promotion whose recorded rollbackRevision
	// equals the live head produces noChanges and a terminal noop record.
	d3, h3, base3, source3 := promotionApplyFixture(t, quality.StatusPassed, false)
	promoted3 := promotionTestPromote(t, h3, "data@production", base3.ID, "promote-before-noop-rollback")
	seed := promotionRollbackSeedRecord(t, d3, "seed-noop-promotion", "data@production", source3.ID, source3.ID, "2099-01-01T00:00:00Z")
	_ = promoted3
	sourceKey3 := publicationKey("data", "production", source3.ID)
	deliveryBefore3, ok := d3.loadCommitDelivery(sourceKey3)
	if !ok {
		t.Fatal("promotion delivery missing before noop rollback")
	}
	code, raw = promotionTestPostPlan(t, h3, promotionRollbackPlanRequest("data@production", ""))
	if code != http.StatusOK {
		t.Fatalf("noop rollback plan status=%d body=%s", code, raw)
	}
	noopPlan := promotionTestDecodePlan(t, raw)
	if !noopPlan.NoChanges || !noopPlan.Applyable || noopPlan.RollbackOf != seed.ID || noopPlan.ResultRevision != source3.ID ||
		noopPlan.RollbackRevision != nil || noopPlan.Diff.TotalChanges != 0 || noopPlan.Delivery.Action != "none" {
		t.Fatalf("noop rollback plan = %+v", noopPlan)
	}
	noopKey := "rollback-noop-key"
	code, raw = promotionTestPostApply(t, h3, promotionRollbackApplyRequest("data@production", source3.ID, noopKey))
	if code != http.StatusOK {
		t.Fatalf("noop rollback apply status=%d body=%s", code, raw)
	}
	noop := promotionTestDecodeRecord(t, raw)
	if noop.Status != promotion.StatusNoop || !noop.NoChanges || noop.Result.Applied || noop.Result.BranchMoved ||
		noop.Result.DownstreamTriggered || noop.RollbackRevision != nil || noop.RollbackOf != seed.ID ||
		noop.Delivery.Action != "none" {
		t.Fatalf("noop rollback record = %+v", noop)
	}
	if head, _ := d3.store.BranchHead("data", "production"); head != source3.ID {
		t.Fatalf("noop rollback moved head to %q", head)
	}
	deliveryAfter3, ok := d3.loadCommitDelivery(sourceKey3)
	if !ok || deliveryAfter3.State != deliveryBefore3.State || deliveryAfter3.CreatedAt != deliveryBefore3.CreatedAt ||
		deliveryAfter3.FinishedAt != deliveryBefore3.FinishedAt {
		t.Fatalf("noop rollback changed existing delivery: %+v -> %+v", deliveryBefore3, deliveryAfter3)
	}
	if _, ok := d3.loadCommitDelivery(publicationKey("data", "production", base3.ID)); ok {
		t.Fatal("noop rollback created a delivery for the prior base revision")
	}
	if jobs := promotionTestJobsFor(d3, "serve"); len(jobs) != 0 {
		t.Fatalf("noop rollback created jobs: %+v", jobs)
	}
}

func mustPromotionDestRef(t *testing.T, raw string) promotion.DestinationRef {
	t.Helper()
	ref, err := promotion.ParseDestinationRef(raw)
	if err != nil {
		t.Fatalf("parse destination %q: %v", raw, err)
	}
	return ref
}

func TestPromoteRollbackNoDownstreamReplay(t *testing.T) {
	d, h, base, source := promotionApplyFixture(t, quality.StatusPassed, true)
	baseKey := publicationKey("data", "production", base.ID)
	baseCreated := "2026-12-16T10:00:00Z"
	if err := d.saveCommitDelivery(commitDelivery{
		Key: baseKey, CommitID: base.ID, Repo: "data", Branch: "production",
		Notify: true, State: deliveryDelivered, CreatedAt: baseCreated, FinishedAt: baseCreated,
	}); err != nil {
		t.Fatal(err)
	}
	promoted := promotionTestPromote(t, h, "data@production", base.ID, "promote-before-no-replay")
	sourceKey := publicationKey("data", "production", source.ID)
	sourceBefore, ok := d.loadCommitDelivery(sourceKey)
	if !ok || sourceBefore.State != deliveryDelivered {
		t.Fatalf("promotion delivery = %+v ok=%t", sourceBefore, ok)
	}
	jobsBefore := promotionTestJobsFor(d, "serve")
	if len(jobsBefore) != 1 {
		t.Fatalf("promotion jobs = %d, want 1", len(jobsBefore))
	}
	code, raw := promotionTestPostApply(t, h, promotionRollbackApplyRequest("data@production", source.ID, "rollback-no-replay-key"))
	if code != http.StatusOK {
		t.Fatalf("rollback status=%d body=%s", code, raw)
	}
	rec := promotionTestDecodeRecord(t, raw)
	if rec.RollbackOf != promoted.ID || rec.Result.DownstreamTriggered || rec.Result.DeliveryKey != "" ||
		rec.Result.DeliveryAction != "" || rec.Delivery.Action != "none" {
		t.Fatalf("rollback record = %+v delivery=%+v", rec, rec.Delivery)
	}
	baseAfter, ok := d.loadCommitDelivery(baseKey)
	if !ok || baseAfter.State != deliveryDelivered || baseAfter.CreatedAt != baseCreated || baseAfter.FinishedAt != baseCreated || !baseAfter.Notify {
		t.Fatalf("restored revision delivery changed: %+v ok=%t", baseAfter, ok)
	}
	sourceAfter, ok := d.loadCommitDelivery(sourceKey)
	if !ok || sourceAfter.State != sourceBefore.State || sourceAfter.CreatedAt != sourceBefore.CreatedAt ||
		sourceAfter.FinishedAt != sourceBefore.FinishedAt || sourceAfter.Notify != sourceBefore.Notify {
		t.Fatalf("promotion delivery changed during rollback: %+v -> %+v", sourceBefore, sourceAfter)
	}
	jobsAfter := promotionTestJobsFor(d, "serve")
	if len(jobsAfter) != len(jobsBefore) || jobsAfter[0].ID != jobsBefore[0].ID {
		t.Fatalf("rollback changed downstream jobs: %+v -> %+v", jobsBefore, jobsAfter)
	}

	// A pending delivery for the promoted revision remains governed by the
	// normal delivery path: rollback neither consumes nor cancels it.
	d2, h2, base2, source2 := promotionApplyFixture(t, quality.StatusPassed, true)
	promoted2 := promotionTestPromote(t, h2, "data@production", base2.ID, "promote-before-pending-rollback")
	sourceKey2 := publicationKey("data", "production", source2.ID)
	pending := commitDelivery{
		Key: sourceKey2, CommitID: source2.ID, Repo: "data", Branch: "production",
		Notify: true, State: deliveryPending, CreatedAt: store.Now(),
	}
	if err := d2.saveCommitDelivery(pending); err != nil {
		t.Fatal(err)
	}
	jobsBefore2 := promotionTestJobsFor(d2, "serve")
	code, raw = promotionTestPostApply(t, h2, promotionRollbackApplyRequest("data@production", source2.ID, "rollback-pending-key"))
	if code != http.StatusOK {
		t.Fatalf("pending rollback status=%d body=%s", code, raw)
	}
	rec2 := promotionTestDecodeRecord(t, raw)
	if rec2.RollbackOf != promoted2.ID || rec2.Result.DownstreamTriggered || rec2.Delivery.Action != "none" {
		t.Fatalf("pending rollback record = %+v", rec2)
	}
	afterPending, ok := d2.loadCommitDelivery(sourceKey2)
	if !ok || afterPending.State != deliveryPending || !afterPending.Notify || afterPending.Key != pending.Key {
		t.Fatalf("pending delivery changed during rollback: %+v ok=%t", afterPending, ok)
	}
	if jobs := promotionTestJobsFor(d2, "serve"); len(jobs) != len(jobsBefore2) {
		t.Fatalf("pending rollback spawned jobs: %d -> %d", len(jobsBefore2), len(jobs))
	}
}
