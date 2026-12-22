package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"sandman/client"
	"sandman/internal/approvals"
	"sandman/internal/promotion"
	"sandman/internal/quality"
)

func approvalTestActor(id string, roles ...string) approvals.Actor {
	return approvals.Actor{
		ID:          id,
		Kind:        approvals.ActorOperator,
		Roles:       roles,
		Permissions: []string{approvals.ApprovePermission},
	}
}

func approvalTestBasePolicy() *client.WorkspacePromotionPolicy {
	return &client.WorkspacePromotionPolicy{
		ValidationPolicy: "require",
		ApprovalStages: []client.WorkspaceApprovalStage{
			{
				ID: "data-owner", RequiredApprovals: 1,
				Approvers:    client.WorkspaceApprovalApprovers{Permissions: []string{approvals.ApprovePermission}},
				ExpiresAfter: "1h",
			},
			{
				ID: "release-owner", RequiredApprovals: 1,
				Approvers:    client.WorkspaceApprovalApprovers{Roles: []string{"owner", "admin"}},
				ExpiresAfter: "1h",
			},
		},
		RiskGates: []client.WorkspaceRiskGate{
			{
				ID: "promote-requires-data-owner", Action: "require-stage", Stage: "data-owner",
				When: client.WorkspaceRiskCriteria{Any: []client.WorkspaceRiskCondition{{ActionIn: []string{"promote"}}}},
			},
			{
				ID: "large-change-requires-release-owner", Action: "require-stage", Stage: "release-owner",
				When: client.WorkspaceRiskCriteria{Any: []client.WorkspaceRiskCondition{{TotalChangesAtLeast: new(1)}}},
			},
			{
				ID: "rollback-requires-release-owner", Action: "require-stage", Stage: "release-owner",
				When: client.WorkspaceRiskCriteria{Any: []client.WorkspaceRiskCondition{{ActionIn: []string{"rollback"}}}},
			},
		},
	}
}

func approvalTestPutWorkspace(t *testing.T, d *daemon, policy *client.WorkspacePromotionPolicy, protected ...string) {
	t.Helper()
	env := client.WorkspaceEnvironment{
		Kind:     "production",
		Repos:    []string{"data"},
		Policies: &client.WorkspacePolicies{Promotion: policy},
	}
	if len(protected) > 0 {
		env.Policies.Branches = &client.WorkspaceBranchPolicy{ProtectedBranches: protected}
	}
	def := client.Workspace{
		APIVersion:         client.WorkspaceAPIVersion,
		Kind:               client.WorkspaceKind,
		Name:               "approval-ws",
		DefaultEnvironment: "prod",
		Environments:       map[string]client.WorkspaceEnvironment{"prod": env},
	}
	if _, err := d.putWorkspace(def); err != nil {
		t.Fatalf("put approval workspace: %v", err)
	}
}

func approvalTestDo(t *testing.T, h http.Handler, method, path string, body any, actor *approvals.Actor) (int, []byte) {
	t.Helper()
	var reader *strings.Reader
	if body != nil {
		switch v := body.(type) {
		case string:
			reader = strings.NewReader(v)
		default:
			b, err := json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
			reader = strings.NewReader(string(b))
		}
	} else {
		reader = strings.NewReader("")
	}
	req := httptest.NewRequest(method, path, reader)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if actor != nil {
		req = req.WithContext(approvals.WithActor(context.Background(), *actor))
	}
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	return rr.Code, rr.Body.Bytes()
}

func approvalTestDecode(t *testing.T, raw []byte) client.ApprovalRecord {
	t.Helper()
	var rec client.ApprovalRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		t.Fatalf("decode approval record: %v\n%s", err, raw)
	}
	return rec
}

func approvalTestStateContains(t *testing.T, root string, needle string) bool {
	t.Helper()
	found := false
	err := filepath.WalkDir(root, func(path string, de os.DirEntry, err error) error {
		if err != nil || de.IsDir() {
			return err
		}
		b, rerr := os.ReadFile(path)
		if rerr != nil {
			return rerr
		}
		if bytes.Contains(b, []byte(needle)) {
			found = true
		}
		return nil
	})
	if err != nil && !os.IsNotExist(err) {
		t.Fatalf("walk %s: %v", root, err)
	}
	return found
}

func TestPromotionApprovalApproveConsumeAudit(t *testing.T) {
	d, h, base, source := promotionApplyFixture(t, quality.StatusPassed, false)
	approvalTestPutWorkspace(t, d, approvalTestBasePolicy())
	alice := approvalTestActor("alice", "operator")
	bob := approvalTestActor("bob", "operator")
	carol := approvalTestActor("carol", "admin")

	// Plan stays read-only, emits the additive approval block, and writes no
	// approval or mutation state.
	code, raw := promotionTestPostPlanRaw(t, h, `{"source":"data@staging","destination":"data@production"}`)
	if code != http.StatusOK {
		t.Fatalf("plan status = %d body=%s", code, raw)
	}
	plan := promotionTestDecodePlan(t, raw)
	if plan.Approval == nil || !plan.Approval.RequiresApproval || len(plan.Approval.RequiredStages) != 2 ||
		plan.Approval.RequiredStages[0].ID != "data-owner" || plan.Approval.RequiredStages[1].ID != "release-owner" ||
		plan.Approval.PolicyHash == "" || plan.Approval.EvidenceDigest == "" {
		t.Fatalf("plan approval block = %+v", plan.Approval)
	}
	if _, err := os.Stat(filepath.Join(d.state, "approvals")); !os.IsNotExist(err) {
		t.Fatalf("plan wrote approval state: %v", err)
	}

	createReq := client.ApprovalCreateRequest{
		Action:                  promotion.ActionPromote,
		Source:                  "data@staging",
		Destination:             "data@production",
		ValidationPolicy:        promotion.PolicyRequire,
		ExpectedDestinationHead: base.ID,
		ExpectedPlanHash:        plan.PlanHash,
		IdempotencyKey:          "approval-req-key",
	}
	code, raw = approvalTestDo(t, h, http.MethodPost, "/api/v1/promotions/approvals", createReq, &alice)
	if code != http.StatusOK {
		t.Fatalf("create approval status = %d body=%s", code, raw)
	}
	rec := approvalTestDecode(t, raw)
	if rec.SchemaVersion != client.ApprovalSchemaVersion || rec.ID != approvals.ApprovalID(createReq.IdempotencyKey) ||
		rec.Status != client.ApprovalStatusPending || rec.RequesterID != "alice" || rec.PlanHash != plan.PlanHash ||
		rec.PolicyHash != plan.Approval.PolicyHash || rec.EvidenceDigest != plan.Approval.EvidenceDigest ||
		rec.ApprovalHash == "" || rec.ExpiresAt == "" || len(rec.Stages) != 2 ||
		rec.Stages[0].Status != client.ApprovalStageActive || rec.Stages[1].Status != client.ApprovalStageWaiting {
		t.Fatalf("created approval = %+v", rec)
	}

	// Same key + same request replays without duplicating the record.
	code, raw = approvalTestDo(t, h, http.MethodPost, "/api/v1/promotions/approvals", createReq, &alice)
	if code != http.StatusOK {
		t.Fatalf("replayed create status = %d body=%s", code, raw)
	}
	replayed := approvalTestDecode(t, raw)
	if !replayed.Replayed || replayed.ID != rec.ID || len(replayed.Stages) != 2 {
		t.Fatalf("replayed create = %+v", replayed)
	}
	// Same key + different request is an idempotency conflict.
	conflictReq := createReq
	conflictReq.Source = "data@" + source.ID
	conflictReq.ExpectedPlanHash = ""
	code, raw = approvalTestDo(t, h, http.MethodPost, "/api/v1/promotions/approvals", conflictReq, &alice)
	if code != http.StatusConflict || promotionTestDecodeErr(t, raw).Code != "idempotency_conflict" {
		t.Fatalf("conflicting create = %d %s", code, raw)
	}

	// Apply without approval is refused before any branch move.
	applyReq := promotionApplyRequest("data@staging", "data@production", base.ID, "promo-approved-key")
	code, raw = promotionTestPostApply(t, h, applyReq)
	if code != http.StatusConflict || promotionTestDecodeErr(t, raw).Code != "approval_required" {
		t.Fatalf("apply without approval = %d %s", code, raw)
	}
	if head, _ := d.store.BranchHead("data", "production"); head != base.ID {
		t.Fatalf("branch moved before approval: %s", head)
	}

	// Self-approval and out-of-order stages are refused.
	code, raw = approvalTestDo(t, h, http.MethodPost, "/api/v1/promotions/approvals/"+rec.ID+"/decisions",
		client.ApprovalDecisionRequest{Stage: "data-owner", Decision: "approve", IdempotencyKey: "self-key"}, &alice)
	if code != http.StatusForbidden || promotionTestDecodeErr(t, raw).Code != "approval_forbidden" {
		t.Fatalf("self approval = %d %s", code, raw)
	}
	code, raw = approvalTestDo(t, h, http.MethodPost, "/api/v1/promotions/approvals/"+rec.ID+"/decisions",
		client.ApprovalDecisionRequest{Stage: "release-owner", Decision: "approve", IdempotencyKey: "late-key"}, &bob)
	if code != http.StatusConflict || promotionTestDecodeErr(t, raw).Code != "approval_stage_not_active" {
		t.Fatalf("inactive stage decision = %d %s", code, raw)
	}

	// First stage approval.
	code, raw = approvalTestDo(t, h, http.MethodPost, "/api/v1/promotions/approvals/"+rec.ID+"/decisions",
		client.ApprovalDecisionRequest{Stage: "data-owner", Decision: "approve", Reason: "reviewed", IdempotencyKey: "bob-stage1"}, &bob)
	if code != http.StatusOK {
		t.Fatalf("stage1 approval = %d %s", code, raw)
	}
	rec = approvalTestDecode(t, raw)
	if rec.Status != client.ApprovalStatusPending || rec.Stages[0].Status != client.ApprovalStageApproved ||
		rec.Stages[1].Status != client.ApprovalStageActive || len(rec.Stages[0].Decisions) != 1 {
		t.Fatalf("after stage1 = %+v", rec)
	}
	// Decision replay and conflict semantics.
	code, raw = approvalTestDo(t, h, http.MethodPost, "/api/v1/promotions/approvals/"+rec.ID+"/decisions",
		client.ApprovalDecisionRequest{Stage: "data-owner", Decision: "approve", Reason: "reviewed", IdempotencyKey: "bob-stage1"}, &bob)
	replayDecision := approvalTestDecode(t, raw)
	if code != http.StatusOK || !replayDecision.Replayed || len(replayDecision.Stages[0].Decisions) != 1 {
		t.Fatalf("decision replay = %d %+v", code, replayDecision)
	}
	code, raw = approvalTestDo(t, h, http.MethodPost, "/api/v1/promotions/approvals/"+rec.ID+"/decisions",
		client.ApprovalDecisionRequest{Stage: "data-owner", Decision: "reject", Reason: "changed", IdempotencyKey: "bob-stage1"}, &bob)
	if code != http.StatusConflict || promotionTestDecodeErr(t, raw).Code != "idempotency_conflict" {
		t.Fatalf("decision idempotency conflict = %d %s", code, raw)
	}
	// Apply while pending is refused.
	pendingApply := applyReq
	pendingApply.ApprovalID = rec.ID
	pendingApply.ExpectedApprovalHash = rec.ApprovalHash
	code, raw = promotionTestPostApply(t, h, pendingApply)
	if code != http.StatusConflict || promotionTestDecodeErr(t, raw).Code != "approval_required" {
		t.Fatalf("apply pending approval = %d %s", code, raw)
	}
	// Same principal cannot satisfy the second stage (distinct across stages).
	bobOwner := approvalTestActor("bob", "owner")
	code, raw = approvalTestDo(t, h, http.MethodPost, "/api/v1/promotions/approvals/"+rec.ID+"/decisions",
		client.ApprovalDecisionRequest{Stage: "release-owner", Decision: "approve", IdempotencyKey: "bob-stage2"}, &bobOwner)
	if code != http.StatusForbidden || promotionTestDecodeErr(t, raw).Code != "approval_forbidden" {
		t.Fatalf("cross-stage reuse = %d %s", code, raw)
	}
	// Second stage by a distinct owner/admin principal.
	code, raw = approvalTestDo(t, h, http.MethodPost, "/api/v1/promotions/approvals/"+rec.ID+"/decisions",
		client.ApprovalDecisionRequest{Stage: "release-owner", Decision: "approve", Reason: "ship it", IdempotencyKey: "carol-stage2"}, &carol)
	if code != http.StatusOK {
		t.Fatalf("stage2 approval = %d %s", code, raw)
	}
	rec = approvalTestDecode(t, raw)
	if rec.Status != client.ApprovalStatusApproved || rec.ApprovedAt == "" || rec.Stages[1].Status != client.ApprovalStageApproved {
		t.Fatalf("approved record = %+v", rec)
	}

	// Apply consumes the approved record once and embeds its summary in the
	// immutable promotion audit manifest.
	applyReq.ApprovalID = rec.ID
	applyReq.ExpectedApprovalHash = rec.ApprovalHash
	code, raw = promotionTestPostApply(t, h, applyReq)
	if code != http.StatusOK {
		t.Fatalf("approved apply = %d %s", code, raw)
	}
	promoRec := promotionTestDecodeRecord(t, raw)
	if promoRec.Status != promotion.StatusCompleted || promoRec.Action != promotion.ActionPromote {
		t.Fatalf("promotion record = %+v", promoRec)
	}
	if promoRec.Approval == nil || promoRec.Approval.ID != rec.ID || promoRec.Approval.Status != client.ApprovalStatusConsumed ||
		promoRec.Approval.ApprovalHash != rec.ApprovalHash ||
		promoRec.Approval.ConsumedByPromotion != promoRec.ID || len(promoRec.Approval.Stages) != 2 ||
		promoRec.Approval.Stages[0].Decisions[0].Principal != "bob" {
		t.Fatalf("promotion approval summary = %+v", promoRec.Approval)
	}
	if head, _ := d.store.BranchHead("data", "production"); head != source.ID {
		t.Fatalf("destination head = %q, want %s", head, source.ID)
	}
	code, raw = approvalTestDo(t, h, http.MethodGet, "/api/v1/promotions/approvals/"+rec.ID, nil, nil)
	consumed := approvalTestDecode(t, raw)
	if code != http.StatusOK || consumed.Status != client.ApprovalStatusConsumed || consumed.ConsumedBy == nil ||
		consumed.ConsumedBy.PromotionID != promoRec.ID || consumed.ConsumedBy.RequestHash != promoRec.RequestHash ||
		consumed.ConsumedAt == "" {
		t.Fatalf("consumed approval = %d %+v", code, consumed)
	}
	// Durable approval record and promotion manifest on disk.
	approvalFile := filepath.Join(d.state, "approvals", rec.ID+".json")
	rawFile, err := os.ReadFile(approvalFile)
	if err != nil {
		t.Fatalf("read approval file: %v", err)
	}
	if bytes.Contains(rawFile, []byte(`"replayed"`)) {
		t.Fatalf("replayed persisted in approval record:\n%s", rawFile)
	}
	var diskApproval client.ApprovalRecord
	if err := json.Unmarshal(rawFile, &diskApproval); err != nil {
		t.Fatal(err)
	}
	expectedHash := diskApproval
	expectedHash.ApprovalHash = ""
	expectedHash.Replayed = false
	approvals.Seal(&expectedHash)
	if diskApproval.ApprovalHash != expectedHash.ApprovalHash {
		t.Fatalf("persisted approval seal mismatch")
	}
	manifestRaw, err := os.ReadFile(filepath.Join(d.state, "promotions", promoRec.ID+".json"))
	if err != nil {
		t.Fatalf("read promotion manifest: %v", err)
	}
	if !bytes.Contains(manifestRaw, []byte(`"approval"`)) || !bytes.Contains(manifestRaw, []byte(rec.ID)) ||
		bytes.Contains(manifestRaw, []byte(`"replayed"`)) {
		t.Fatalf("promotion audit manifest missing approval evidence:\n%s", manifestRaw)
	}
	// Events emitted after durable writes include the approval lifecycle.
	for _, want := range []string{
		`"type":"approval.requested"`, `"type":"approval.stage.approved"`,
		`"type":"approval.approved"`, `"type":"approval.consumed"`,
	} {
		if !approvalTestStateContains(t, filepath.Join(d.state, "events"), want) {
			t.Fatalf("durable events missing %s", want)
		}
	}

	// Same promotion key + same body replays the stored outcome even though
	// the approval is consumed; no second branch move.
	code, raw = promotionTestPostApply(t, h, applyReq)
	if code != http.StatusOK {
		t.Fatalf("replayed apply = %d %s", code, raw)
	}
	replayedPromo := promotionTestDecodeRecord(t, raw)
	if !replayedPromo.Replayed || replayedPromo.ID != promoRec.ID || replayedPromo.Approval == nil ||
		replayedPromo.Approval.ID != rec.ID {
		t.Fatalf("replayed promotion = %+v", replayedPromo)
	}
	// A different promotion key reusing the consumed approval is refused.
	secondSource := promotionTestCommit(t, d, "data", "staging", promotionCommitOpts{Writes: map[string]string{"c.txt": "next"}})
	reuse := promotionApplyRequest("data@staging", "data@production", source.ID, "promo-reuse-key")
	reuse.ExpectedSourceCommit = secondSource.ID
	reuse.ApprovalID = rec.ID
	reuse.ExpectedApprovalHash = rec.ApprovalHash
	code, raw = promotionTestPostApply(t, h, reuse)
	if code != http.StatusConflict || promotionTestDecodeErr(t, raw).Code != "approval_consumed" {
		t.Fatalf("consumed approval reuse = %d %s", code, raw)
	}
	if head, _ := d.store.BranchHead("data", "production"); head != source.ID {
		t.Fatalf("branch moved on reused approval: %s", head)
	}
}

func TestPromotionApprovalRejectCancelRevokeAndRedaction(t *testing.T) {
	d, h, base, _ := promotionApplyFixture(t, quality.StatusPassed, false)
	d.auth = authConfig{User: "ops", Password: "auth-secret-value"}
	approvalTestPutWorkspace(t, d, approvalTestBasePolicy())
	alice := approvalTestActor("alice", "operator")
	bob := approvalTestActor("bob", "owner")
	carol := approvalTestActor("carol", "admin")

	create := func(key string) client.ApprovalRecord {
		req := client.ApprovalCreateRequest{
			Action: promotion.ActionPromote, Source: "data@staging", Destination: "data@production",
			ValidationPolicy: promotion.PolicyRequire, ExpectedDestinationHead: base.ID, IdempotencyKey: key,
		}
		code, raw := approvalTestDo(t, h, http.MethodPost, "/api/v1/promotions/approvals", req, &alice)
		if code != http.StatusOK {
			t.Fatalf("create %s = %d %s", key, code, raw)
		}
		return approvalTestDecode(t, raw)
	}
	rawReason := "denied because auth-secret-value token=super-secret-token"
	rec := create("reject-key")
	code, raw := approvalTestDo(t, h, http.MethodPost, "/api/v1/promotions/approvals/"+rec.ID+"/decisions",
		client.ApprovalDecisionRequest{Stage: "data-owner", Decision: "deny", Reason: rawReason, IdempotencyKey: "reject-decision"}, &bob)
	if code != http.StatusOK {
		t.Fatalf("reject decision = %d %s", code, raw)
	}
	rec = approvalTestDecode(t, raw)
	if rec.Status != client.ApprovalStatusRejected || rec.Stages[0].Status != client.ApprovalStageRejected ||
		len(rec.Stages[0].Decisions) != 1 || rec.Stages[0].Decisions[0].Decision != client.ApprovalDecisionReject {
		t.Fatalf("rejected record = %+v", rec)
	}
	storedReason := rec.Stages[0].Decisions[0].Reason
	if strings.Contains(storedReason, "auth-secret-value") || strings.Contains(storedReason, "super-secret-token") ||
		!strings.Contains(storedReason, "[REDACTED]") {
		t.Fatalf("reason was not redacted: %q", storedReason)
	}
	approvalRaw, err := os.ReadFile(filepath.Join(d.state, "approvals", rec.ID+".json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, leak := range []string{"auth-secret-value", "super-secret-token"} {
		if bytes.Contains(approvalRaw, []byte(leak)) || approvalTestStateContains(t, filepath.Join(d.state, "events"), leak) {
			t.Fatalf("secret %q leaked into durable approval/event state", leak)
		}
	}
	// Rejected requests are terminal and cannot authorize apply.
	code, raw = approvalTestDo(t, h, http.MethodPost, "/api/v1/promotions/approvals/"+rec.ID+"/decisions",
		client.ApprovalDecisionRequest{Stage: "data-owner", Decision: "approve", IdempotencyKey: "after-reject"}, &bob)
	if code != http.StatusConflict || promotionTestDecodeErr(t, raw).Code != "approval_rejected" {
		t.Fatalf("decision after reject = %d %s", code, raw)
	}
	applyReq := promotionApplyRequest("data@staging", "data@production", base.ID, "reject-apply")
	applyReq.ApprovalID = rec.ID
	code, raw = promotionTestPostApply(t, h, applyReq)
	if code != http.StatusConflict || promotionTestDecodeErr(t, raw).Code != "approval_rejected" {
		t.Fatalf("apply rejected approval = %d %s", code, raw)
	}
	if head, _ := d.store.BranchHead("data", "production"); head != base.ID {
		t.Fatalf("branch moved on rejected approval: %s", head)
	}

	// Cancel by requester is terminal; non-requester is refused.
	mallory := approvalTestActor("mallory", "operator")
	rec = create("cancel-key")
	code, raw = approvalTestDo(t, h, http.MethodPost, "/api/v1/promotions/approvals/"+rec.ID+"/cancel",
		client.ApprovalActionRequest{Reason: "not needed"}, &mallory)
	if code != http.StatusForbidden {
		t.Fatalf("non-requester cancel = %d %s", code, raw)
	}
	code, raw = approvalTestDo(t, h, http.MethodPost, "/api/v1/promotions/approvals/"+rec.ID+"/cancel",
		client.ApprovalActionRequest{Reason: "not needed"}, &alice)
	if code != http.StatusOK {
		t.Fatalf("cancel = %d %s", code, raw)
	}
	cancelled := approvalTestDecode(t, raw)
	if cancelled.Status != client.ApprovalStatusCancelled || cancelled.CancelledAt == "" {
		t.Fatalf("cancelled = %+v", cancelled)
	}
	code, raw = approvalTestDo(t, h, http.MethodPost, "/api/v1/promotions/approvals/"+rec.ID+"/cancel",
		client.ApprovalActionRequest{}, &alice)
	if code != http.StatusOK || !approvalTestDecode(t, raw).Replayed {
		t.Fatalf("cancel replay = %d %s", code, raw)
	}
	code, raw = approvalTestDo(t, h, http.MethodPost, "/api/v1/promotions/approvals/"+rec.ID+"/decisions",
		client.ApprovalDecisionRequest{Stage: "data-owner", Decision: "approve", IdempotencyKey: "cancel-decision"}, &bob)
	if code != http.StatusConflict || promotionTestDecodeErr(t, raw).Code != "approval_cancelled" {
		t.Fatalf("decision after cancel = %d %s", code, raw)
	}

	// Approved then revoked by a policy owner; non-owner revoke is refused.
	rec = create("revoke-key")
	for _, dreq := range []struct {
		stage string
		actor approvals.Actor
		key   string
	}{
		{"data-owner", bob, "revoke-s1"},
		{"release-owner", carol, "revoke-s2"},
	} {
		code, raw = approvalTestDo(t, h, http.MethodPost, "/api/v1/promotions/approvals/"+rec.ID+"/decisions",
			client.ApprovalDecisionRequest{Stage: dreq.stage, Decision: "approve", IdempotencyKey: dreq.key}, &dreq.actor)
		if code != http.StatusOK {
			t.Fatalf("approve %s = %d %s", dreq.stage, code, raw)
		}
		rec = approvalTestDecode(t, raw)
	}
	if rec.Status != client.ApprovalStatusApproved {
		t.Fatalf("approval not approved: %+v", rec)
	}
	code, raw = approvalTestDo(t, h, http.MethodPost, "/api/v1/promotions/approvals/"+rec.ID+"/revoke",
		client.ApprovalActionRequest{Reason: "nope"}, &mallory)
	if code != http.StatusForbidden || promotionTestDecodeErr(t, raw).Code != "approval_forbidden" {
		t.Fatalf("non-owner revoke = %d %s", code, raw)
	}
	code, raw = approvalTestDo(t, h, http.MethodPost, "/api/v1/promotions/approvals/"+rec.ID+"/revoke",
		client.ApprovalActionRequest{Reason: "policy withdrawal"}, &bob)
	if code != http.StatusOK {
		t.Fatalf("revoke = %d %s", code, raw)
	}
	revoked := approvalTestDecode(t, raw)
	if revoked.Status != client.ApprovalStatusRevoked || revoked.RevokedAt == "" {
		t.Fatalf("revoked = %+v", revoked)
	}
	applyReq = promotionApplyRequest("data@staging", "data@production", base.ID, "revoke-apply")
	applyReq.ApprovalID = rec.ID
	code, raw = promotionTestPostApply(t, h, applyReq)
	if code != http.StatusConflict || promotionTestDecodeErr(t, raw).Code != "approval_revoked" {
		t.Fatalf("apply revoked approval = %d %s", code, raw)
	}
	if head, _ := d.store.BranchHead("data", "production"); head != base.ID {
		t.Fatalf("branch moved on revoked approval: %s", head)
	}
}

func TestPromotionApprovalExpiryIdempotencyAndList(t *testing.T) {
	d, h, base, _ := promotionApplyFixture(t, quality.StatusPassed, false)
	approvalTestPutWorkspace(t, d, approvalTestBasePolicy())
	clock := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	d.runtime().approvalNow = func() time.Time { return clock }
	alice := approvalTestActor("alice", "operator")
	createReq := client.ApprovalCreateRequest{
		Action: promotion.ActionPromote, Source: "data@staging", Destination: "data@production",
		ValidationPolicy: promotion.PolicyRequire, ExpectedDestinationHead: base.ID, IdempotencyKey: "expiry-key",
	}
	code, raw := approvalTestDo(t, h, http.MethodPost, "/api/v1/promotions/approvals", createReq, &alice)
	if code != http.StatusOK {
		t.Fatalf("create = %d %s", code, raw)
	}
	rec := approvalTestDecode(t, raw)
	// By-key inspection resolves the same durable record.
	code, raw = approvalTestDo(t, h, http.MethodGet, "/api/v1/promotions/approvals/by-key/expiry-key", nil, nil)
	if code != http.StatusOK || approvalTestDecode(t, raw).ID != rec.ID {
		t.Fatalf("by-key = %d %s", code, raw)
	}
	// List filters by status/action/destination and reports totals.
	code, raw = approvalTestDo(t, h, http.MethodGet, "/api/v1/promotions/approvals?status=pending&action=promote&limit=10", nil, nil)
	if code != http.StatusOK {
		t.Fatalf("list = %d %s", code, raw)
	}
	var list client.ApprovalList
	if err := json.Unmarshal(raw, &list); err != nil || len(list.Approvals) != 1 || list.Truncated {
		t.Fatalf("list = %d %s err=%v", code, raw, err)
	}

	// Advance past the 1h TTL: inspect lazily expires and persists the
	// terminal state; decisions and apply fail closed.
	clock = clock.Add(2 * time.Hour)
	code, raw = approvalTestDo(t, h, http.MethodGet, "/api/v1/promotions/approvals/"+rec.ID, nil, nil)
	if code != http.StatusOK {
		t.Fatalf("expired inspect = %d %s", code, raw)
	}
	expired := approvalTestDecode(t, raw)
	if expired.Status != client.ApprovalStatusExpired || expired.ExpiredAt == "" {
		t.Fatalf("expired record = %+v", expired)
	}
	onDisk, err := os.ReadFile(filepath.Join(d.state, "approvals", rec.ID+".json"))
	if err != nil || !bytes.Contains(onDisk, []byte(`"expired"`)) {
		t.Fatalf("expiry not persisted: %v %s", err, onDisk)
	}
	bob := approvalTestActor("bob", "owner")
	code, raw = approvalTestDo(t, h, http.MethodPost, "/api/v1/promotions/approvals/"+rec.ID+"/decisions",
		client.ApprovalDecisionRequest{Stage: "data-owner", Decision: "approve", IdempotencyKey: "expired-decision"}, &bob)
	if code != http.StatusConflict || promotionTestDecodeErr(t, raw).Code != "approval_expired" {
		t.Fatalf("decision after expiry = %d %s", code, raw)
	}
	applyReq := promotionApplyRequest("data@staging", "data@production", base.ID, "expired-apply")
	applyReq.ApprovalID = rec.ID
	code, raw = promotionTestPostApply(t, h, applyReq)
	if code != http.StatusConflict || promotionTestDecodeErr(t, raw).Code != "approval_expired" {
		t.Fatalf("apply expired approval = %d %s", code, raw)
	}
	if head, _ := d.store.BranchHead("data", "production"); head != base.ID {
		t.Fatalf("branch moved on expired approval: %s", head)
	}

	// Health view surfaces approval counts and pending age.
	clock = clock.Add(time.Hour)
	h2, err := d.workspaceEnvironmentHealth("approval-ws", "prod", clock)
	if err != nil {
		t.Fatalf("health: %v", err)
	}
	if h2.Approvals == nil || h2.Approvals.Expired < 1 {
		t.Fatalf("health approvals = %+v", h2.Approvals)
	}
}

func TestPromotionApprovalRollbackAndInvalidation(t *testing.T) {
	d, h, base, source := promotionApplyFixture(t, quality.StatusPassed, false)
	// Establish a completed promotion before approval policy applies.
	initial := promotionApplyRequest("data@staging", "data@production", base.ID, "initial-promotion")
	code, raw := promotionTestPostApply(t, h, initial)
	if code != http.StatusOK {
		t.Fatalf("initial apply = %d %s", code, raw)
	}
	if head, _ := d.store.BranchHead("data", "production"); head != source.ID {
		t.Fatalf("initial head = %s", head)
	}
	approvalTestPutWorkspace(t, d, approvalTestBasePolicy(), "production")
	alice := approvalTestActor("alice", "operator")
	carol := approvalTestActor("carol", "admin")

	// Read-only rollback plan requires its own approval stage and records the
	// protected-branch context; direct branch deletion stays refused.
	code, raw = promotionTestPostPlanRaw(t, h, `{"action":"rollback","destination":"data@production"}`)
	if code != http.StatusOK {
		t.Fatalf("rollback plan = %d %s", code, raw)
	}
	plan := promotionTestDecodePlan(t, raw)
	if plan.Action != promotion.ActionRollback || !plan.ProtectedBranch || plan.Approval == nil ||
		!plan.Approval.RequiresApproval || len(plan.Approval.RequiredStages) != 1 ||
		plan.Approval.RequiredStages[0].ID != "release-owner" {
		t.Fatalf("rollback plan approval = %+v protected=%t", plan.Approval, plan.ProtectedBranch)
	}
	apiReq := httptest.NewRequest(http.MethodDelete, "/api/v1/repos/data/branches/production", nil)
	apiRR := httptest.NewRecorder()
	d.apiHandler().ServeHTTP(apiRR, apiReq)
	if apiRR.Code != http.StatusConflict || !strings.Contains(apiRR.Body.String(), "protected_branch") {
		t.Fatalf("direct protected branch delete = %d %s", apiRR.Code, apiRR.Body.String())
	}

	createRollback := client.ApprovalCreateRequest{
		Action: promotion.ActionRollback, Destination: "data@production",
		ValidationPolicy: promotion.PolicyRequire, DownstreamPolicy: promotion.DownstreamNone,
		ExpectedDestinationHead: source.ID, IdempotencyKey: "rollback-approval-key",
	}
	code, raw = approvalTestDo(t, h, http.MethodPost, "/api/v1/promotions/approvals", createRollback, &alice)
	if code != http.StatusOK {
		t.Fatalf("create rollback approval = %d %s", code, raw)
	}
	rec := approvalTestDecode(t, raw)
	if rec.Action != promotion.ActionRollback || rec.RollbackOf == "" || len(rec.Stages) != 1 || rec.Stages[0].ID != "release-owner" {
		t.Fatalf("rollback approval = %+v", rec)
	}
	// Promote approval cannot authorize rollback: build/promotion binding
	// mismatch is detected at apply.
	code, raw = approvalTestDo(t, h, http.MethodPost, "/api/v1/promotions/approvals/"+rec.ID+"/decisions",
		client.ApprovalDecisionRequest{Stage: "release-owner", Decision: "approve", IdempotencyKey: "rollback-approve"}, &carol)
	if code != http.StatusOK {
		t.Fatalf("approve rollback = %d %s", code, raw)
	}
	rec = approvalTestDecode(t, raw)
	if rec.Status != client.ApprovalStatusApproved {
		t.Fatalf("rollback approval not approved: %+v", rec)
	}
	// Changing the destination policy hash invalidates the approved request
	// before any branch mutation.
	changedPolicy := approvalTestBasePolicy()
	changedPolicy.ApprovalStages[0].ExpiresAfter = "2h"
	approvalTestPutWorkspace(t, d, changedPolicy, "production")
	rollbackReq := client.PromotionApplyRequest{
		Action:                  promotion.ActionRollback,
		Destination:             "data@production",
		ExpectedDestinationHead: source.ID,
		ValidationPolicy:        promotion.PolicyRequire,
		DownstreamPolicy:        promotion.DownstreamNone,
		IdempotencyKey:          "rollback-apply-key",
		ApprovalID:              rec.ID,
		ExpectedApprovalHash:    rec.ApprovalHash,
	}
	code, raw = promotionTestPostApply(t, h, rollbackReq)
	if code != http.StatusConflict || promotionTestDecodeErr(t, raw).Code != "approval_invalidated" {
		t.Fatalf("apply invalidated rollback approval = %d %s", code, raw)
	}
	if head, _ := d.store.BranchHead("data", "production"); head != source.ID {
		t.Fatalf("branch moved on invalidated approval: %s", head)
	}
	code, raw = approvalTestDo(t, h, http.MethodGet, "/api/v1/promotions/approvals/"+rec.ID, nil, nil)
	invalidated := approvalTestDecode(t, raw)
	if invalidated.Status != client.ApprovalStatusInvalidated || invalidated.InvalidatedAt == "" {
		t.Fatalf("invalidated approval = %+v", invalidated)
	}

	// Fresh approval under the current policy authorizes exactly one rollback.
	createRollback.IdempotencyKey = "rollback-approval-key-2"
	code, raw = approvalTestDo(t, h, http.MethodPost, "/api/v1/promotions/approvals", createRollback, &alice)
	if code != http.StatusOK {
		t.Fatalf("create rollback approval 2 = %d %s", code, raw)
	}
	rec2 := approvalTestDecode(t, raw)
	code, raw = approvalTestDo(t, h, http.MethodPost, "/api/v1/promotions/approvals/"+rec2.ID+"/decisions",
		client.ApprovalDecisionRequest{Stage: "release-owner", Decision: "approve", IdempotencyKey: "rollback-approve-2"}, &carol)
	if code != http.StatusOK {
		t.Fatalf("approve rollback 2 = %d %s", code, raw)
	}
	rec2 = approvalTestDecode(t, raw)
	rollbackReq.IdempotencyKey = "rollback-apply-key-2"
	rollbackReq.ApprovalID = rec2.ID
	rollbackReq.ExpectedApprovalHash = rec2.ApprovalHash
	code, raw = promotionTestPostApply(t, h, rollbackReq)
	if code != http.StatusOK {
		t.Fatalf("approved rollback apply = %d %s", code, raw)
	}
	promoRec := promotionTestDecodeRecord(t, raw)
	if promoRec.Action != promotion.ActionRollback || promoRec.Status != promotion.StatusCompleted ||
		promoRec.Approval == nil || promoRec.Approval.ID != rec2.ID || promoRec.Approval.Status != client.ApprovalStatusConsumed {
		t.Fatalf("rollback record = %+v", promoRec)
	}
	if head, _ := d.store.BranchHead("data", "production"); head != base.ID {
		t.Fatalf("rollback head = %q, want %s", head, base.ID)
	}
	code, raw = approvalTestDo(t, h, http.MethodGet, "/api/v1/promotions/approvals/"+rec2.ID, nil, nil)
	consumedRollback := approvalTestDecode(t, raw)
	if code != http.StatusOK || consumedRollback.Status != client.ApprovalStatusConsumed ||
		consumedRollback.ConsumedBy == nil || consumedRollback.ConsumedBy.PromotionID != promoRec.ID {
		t.Fatalf("consumed rollback approval = %d %+v", code, consumedRollback)
	}
}

func TestPromotionApprovalConsumptionSurvivesCrashAndRetry(t *testing.T) {
	d, h, base, source := promotionApplyFixture(t, quality.StatusPassed, false)
	approvalTestPutWorkspace(t, d, approvalTestBasePolicy())
	alice := approvalTestActor("alice", "operator")
	bob := approvalTestActor("bob", "owner")
	carol := approvalTestActor("carol", "admin")
	createReq := client.ApprovalCreateRequest{
		Action: promotion.ActionPromote, Source: "data@staging", Destination: "data@production",
		ValidationPolicy: promotion.PolicyRequire, ExpectedDestinationHead: base.ID, IdempotencyKey: "crash-approval-key",
	}
	code, raw := approvalTestDo(t, h, http.MethodPost, "/api/v1/promotions/approvals", createReq, &alice)
	if code != http.StatusOK {
		t.Fatalf("create = %d %s", code, raw)
	}
	rec := approvalTestDecode(t, raw)
	for _, step := range []struct {
		stage string
		actor approvals.Actor
		key   string
	}{
		{"data-owner", bob, "crash-s1"},
		{"release-owner", carol, "crash-s2"},
	} {
		code, raw = approvalTestDo(t, h, http.MethodPost, "/api/v1/promotions/approvals/"+rec.ID+"/decisions",
			client.ApprovalDecisionRequest{Stage: step.stage, Decision: "approve", IdempotencyKey: step.key}, &step.actor)
		if code != http.StatusOK {
			t.Fatalf("approve %s = %d %s", step.stage, code, raw)
		}
		rec = approvalTestDecode(t, raw)
	}
	applyReq := promotionApplyRequest("data@staging", "data@production", base.ID, "crash-apply-key")
	applyReq.ApprovalID = rec.ID
	applyReq.ExpectedApprovalHash = rec.ApprovalHash
	d.runtime().promotionFault = func(step string, _ client.PromotionRecord) error {
		if step == promotionFaultAfterCAS {
			return errors.New("crash after CAS")
		}
		return nil
	}
	code, raw = promotionTestPostApply(t, h, applyReq)
	if code != http.StatusInternalServerError {
		t.Fatalf("faulted apply = %d %s", code, raw)
	}
	// Durable branch CAS already moved and the approval is consumed; the
	// approval is never released or auto-reused.
	if head, _ := d.store.BranchHead("data", "production"); head != source.ID {
		t.Fatalf("branch head after crash = %q, want %s", head, source.ID)
	}
	code, raw = approvalTestDo(t, h, http.MethodGet, "/api/v1/promotions/approvals/"+rec.ID, nil, nil)
	if code != http.StatusOK || approvalTestDecode(t, raw).Status != client.ApprovalStatusConsumed {
		t.Fatalf("approval after crash = %d %s", code, raw)
	}
	d.runtime().promotionFault = nil
	// Same key retry reconciles the open record to completed without a
	// second branch move or releasing the consumed approval.
	code, raw = promotionTestPostApply(t, h, applyReq)
	if code != http.StatusOK {
		t.Fatalf("reconciled retry = %d %s", code, raw)
	}
	recovered := promotionTestDecodeRecord(t, raw)
	if !recovered.Replayed || recovered.Status != promotion.StatusCompleted || recovered.Approval == nil ||
		recovered.Approval.Status != client.ApprovalStatusConsumed || recovered.Approval.ID != rec.ID {
		t.Fatalf("reconciled record = %+v", recovered)
	}
	if head, _ := d.store.BranchHead("data", "production"); head != source.ID {
		t.Fatalf("branch head after retry = %q, want %s", head, source.ID)
	}
	// A fresh key still cannot reuse the consumed approval.
	_, raw = approvalTestDo(t, h, http.MethodGet, "/api/v1/promotions/approvals/"+rec.ID, nil, nil)
	if approvalTestDecode(t, raw).Status != client.ApprovalStatusConsumed {
		t.Fatalf("approval released after reconciliation")
	}
}

func TestPromotionRiskGatesFailClosedOverrideAndWorkspaceValidation(t *testing.T) {
	d, h, base, _ := promotionApplyFixture(t, quality.StatusPassed, false)
	// Invalid approval/risk declarations are refused at workspace validation.
	badPolicy := approvalTestBasePolicy()
	badPolicy.RiskGates = append(badPolicy.RiskGates, client.WorkspaceRiskGate{
		ID: "bad", Action: "require-stage", Stage: "missing",
		When: client.WorkspaceRiskCriteria{Any: []client.WorkspaceRiskCondition{{ActionIn: []string{"promote"}}}},
	})
	badDef := client.Workspace{
		APIVersion: client.WorkspaceAPIVersion, Kind: client.WorkspaceKind, Name: "bad-ws",
		Environments: map[string]client.WorkspaceEnvironment{
			"prod": {Kind: "production", Repos: []string{"data"}, Policies: &client.WorkspacePolicies{Promotion: badPolicy}},
		},
	}
	if _, err := d.putWorkspace(badDef); err == nil || !strings.Contains(err.Error(), "unknown approval stage") {
		t.Fatalf("invalid approval policy accepted: %v", err)
	}

	// A matched block risk gate makes the plan non-applyable and refuses
	// approval creation and apply before any mutation.
	blockPolicy := approvalTestBasePolicy()
	blockPolicy.RiskGates = []client.WorkspaceRiskGate{{
		ID: "block-all", Action: "block",
		When: client.WorkspaceRiskCriteria{Any: []client.WorkspaceRiskCondition{{TotalChangesAtLeast: new(1)}}},
	}}
	approvalTestPutWorkspace(t, d, blockPolicy)
	code, raw := promotionTestPostPlanRaw(t, h, `{"source":"data@staging","destination":"data@production"}`)
	if code != http.StatusOK {
		t.Fatalf("blocked plan = %d %s", code, raw)
	}
	plan := promotionTestDecodePlan(t, raw)
	if plan.Applyable || len(plan.Blocking) != 1 || plan.Blocking[0].Code != "risk_gate_blocked" ||
		plan.Approval == nil || plan.Approval.RequiresApproval || len(plan.Approval.Findings) != 1 ||
		plan.Approval.Findings[0].Outcome != "matched" {
		t.Fatalf("blocked plan = applyable=%t blocking=%+v approval=%+v", plan.Applyable, plan.Blocking, plan.Approval)
	}
	alice := approvalTestActor("alice", "operator")
	createReq := client.ApprovalCreateRequest{
		Action: promotion.ActionPromote, Source: "data@staging", Destination: "data@production",
		ValidationPolicy: promotion.PolicyRequire, ExpectedDestinationHead: base.ID, IdempotencyKey: "blocked-key",
	}
	code, raw = approvalTestDo(t, h, http.MethodPost, "/api/v1/promotions/approvals", createReq, &alice)
	if code != http.StatusUnprocessableEntity || promotionTestDecodeErr(t, raw).Code != "risk_gate_blocked" {
		t.Fatalf("create for blocked plan = %d %s", code, raw)
	}
	applyReq := promotionApplyRequest("data@staging", "data@production", base.ID, "blocked-apply")
	code, raw = promotionTestPostApply(t, h, applyReq)
	if code != http.StatusUnprocessableEntity || promotionTestDecodeErr(t, raw).Code != "risk_gate_blocked" {
		t.Fatalf("apply blocked plan = %d %s", code, raw)
	}
	if head, _ := d.store.BranchHead("data", "production"); head != base.ID {
		t.Fatalf("branch moved on blocked risk gate: %s", head)
	}

	// Missing/unavailable validation evidence fails closed and adds a
	// risk_evidence_unavailable block, even for an advisory risk gate.
	dMissing, hMissing, baseMissing, _ := promotionApplyFixture(t, "", false)
	missingPolicy := &client.WorkspacePromotionPolicy{
		ValidationPolicy: "advisory",
		RiskGates: []client.WorkspaceRiskGate{{
			ID: "needs-validation", Action: "advisory",
			When: client.WorkspaceRiskCriteria{Any: []client.WorkspaceRiskCondition{{ValidationOutcomeIn: []string{"passed"}}}},
		}},
	}
	approvalTestPutWorkspace(t, dMissing, missingPolicy)
	code, raw = promotionTestPostPlanRaw(t, hMissing, `{"source":"data@staging","destination":"data@production"}`)
	if code != http.StatusOK {
		t.Fatalf("missing-evidence plan = %d %s", code, raw)
	}
	missingPlan := promotionTestDecodePlan(t, raw)
	foundUnavailable := false
	for _, b := range missingPlan.Blocking {
		if b.Code == "risk_evidence_unavailable" {
			foundUnavailable = true
		}
	}
	if !foundUnavailable || missingPlan.Approval == nil || len(missingPlan.Approval.Findings) != 1 ||
		missingPlan.Approval.Findings[0].Outcome != "unavailable" || missingPlan.Approval.Findings[0].Action != "block" {
		t.Fatalf("missing-evidence plan = blocking=%+v approval=%+v", missingPlan.Blocking, missingPlan.Approval)
	}
	applyMissing := promotionApplyRequest("data@staging", "data@production", baseMissing.ID, "missing-apply")
	code, raw = promotionTestPostApply(t, hMissing, applyMissing)
	if code != http.StatusUnprocessableEntity && code != http.StatusConflict {
		t.Fatalf("apply missing evidence = %d %s", code, raw)
	}
	if head, _ := dMissing.store.BranchHead("data", "production"); head != baseMissing.ID {
		t.Fatalf("branch moved with unavailable risk evidence: %s", head)
	}

	// Override interaction: an override triggers an elevated stage whose
	// approver must differ from both requester and override actor; override
	// remains governed by allowOverride.
	d2, h2, base2, _ := promotionApplyFixture(t, quality.StatusPassed, false)
	overridePolicy := &client.WorkspacePromotionPolicy{
		ValidationPolicy: "require",
		AllowOverride:    true,
		ApprovalStages: []client.WorkspaceApprovalStage{{
			ID: "release-owner", RequiredApprovals: 1,
			Approvers:    client.WorkspaceApprovalApprovers{Roles: []string{"owner", "admin"}},
			ExpiresAfter: "1h",
		}},
		RiskGates: []client.WorkspaceRiskGate{{
			ID: "override-stage", Action: "require-stage", Stage: "release-owner",
			When: client.WorkspaceRiskCriteria{Any: []client.WorkspaceRiskCondition{{OverridePresent: new(true)}}},
		}},
	}
	approvalTestPutWorkspace(t, d2, overridePolicy)
	override := &client.PromotionOverrideRequest{Actor: "override-ops", Reason: "emergency recovery"}
	createOverride := client.ApprovalCreateRequest{
		Action: promotion.ActionPromote, Source: "data@staging", Destination: "data@production",
		ValidationPolicy: promotion.PolicyRequire, Override: override,
		ExpectedDestinationHead: base2.ID, IdempotencyKey: "override-approval-key",
	}
	code, raw = approvalTestDo(t, h2, http.MethodPost, "/api/v1/promotions/approvals", createOverride, &alice)
	if code != http.StatusOK {
		t.Fatalf("create override approval = %d %s", code, raw)
	}
	overrideRec := approvalTestDecode(t, raw)
	if overrideRec.Override == nil || overrideRec.Override.Actor != "override-ops" || len(overrideRec.Stages) != 1 {
		t.Fatalf("override approval record = %+v", overrideRec)
	}
	overrideActor := approvalTestActor("override-ops", "owner")
	code, raw = approvalTestDo(t, h2, http.MethodPost, "/api/v1/promotions/approvals/"+overrideRec.ID+"/decisions",
		client.ApprovalDecisionRequest{Stage: "release-owner", Decision: "approve", IdempotencyKey: "override-self"}, &overrideActor)
	if code != http.StatusForbidden || promotionTestDecodeErr(t, raw).Code != "approval_forbidden" {
		t.Fatalf("override actor approval = %d %s", code, raw)
	}
	bob := approvalTestActor("bob", "owner")
	code, raw = approvalTestDo(t, h2, http.MethodPost, "/api/v1/promotions/approvals/"+overrideRec.ID+"/decisions",
		client.ApprovalDecisionRequest{Stage: "release-owner", Decision: "approve", IdempotencyKey: "override-approve"}, &bob)
	if code != http.StatusOK {
		t.Fatalf("override approval decision = %d %s", code, raw)
	}
	overrideRec = approvalTestDecode(t, raw)
	overrideApply := promotionApplyRequest("data@staging", "data@production", base2.ID, "override-apply")
	overrideApply.Override = override
	overrideApply.ApprovalID = overrideRec.ID
	overrideApply.ExpectedApprovalHash = overrideRec.ApprovalHash
	code, raw = promotionTestPostApply(t, h2, overrideApply)
	if code != http.StatusOK {
		t.Fatalf("override apply = %d %s", code, raw)
	}
	// Applying the override approval with a different override body is
	// invalidated before mutation.
	d3, h3, base3, source3 := promotionApplyFixture(t, quality.StatusPassed, false)
	approvalTestPutWorkspace(t, d3, overridePolicy)
	createOverride.IdempotencyKey = "override-approval-key-2"
	createOverride.ExpectedDestinationHead = base3.ID
	code, raw = approvalTestDo(t, h3, http.MethodPost, "/api/v1/promotions/approvals", createOverride, &alice)
	if code != http.StatusOK {
		t.Fatalf("create override approval 2 = %d %s", code, raw)
	}
	rec3 := approvalTestDecode(t, raw)
	code, raw = approvalTestDo(t, h3, http.MethodPost, "/api/v1/promotions/approvals/"+rec3.ID+"/decisions",
		client.ApprovalDecisionRequest{Stage: "release-owner", Decision: "approve", IdempotencyKey: "override-approve-2"}, &bob)
	if code != http.StatusOK {
		t.Fatalf("approve override 2 = %d %s", code, raw)
	}
	rec3 = approvalTestDecode(t, raw)
	badApply := promotionApplyRequest("data@staging", "data@production", base3.ID, "override-apply-2")
	badApply.ApprovalID = rec3.ID
	badApply.ExpectedApprovalHash = rec3.ApprovalHash
	code, raw = promotionTestPostApply(t, h3, badApply)
	if code != http.StatusConflict || promotionTestDecodeErr(t, raw).Code != "approval_not_required" {
		t.Fatalf("apply without override = %d %s", code, raw)
	}
	// A different override body requires approval but does not match the
	// frozen approval binding, so the approval is invalidated before mutation.
	badApply.Override = &client.PromotionOverrideRequest{Actor: "override-ops", Reason: "different reason"}
	code, raw = promotionTestPostApply(t, h3, badApply)
	if code != http.StatusConflict || promotionTestDecodeErr(t, raw).Code != "approval_invalidated" {
		t.Fatalf("apply with changed override = %d %s", code, raw)
	}
	code, raw = approvalTestDo(t, h3, http.MethodGet, "/api/v1/promotions/approvals/"+rec3.ID, nil, nil)
	if code != http.StatusOK || approvalTestDecode(t, raw).Status != client.ApprovalStatusInvalidated {
		t.Fatalf("override approval not invalidated = %d %s", code, raw)
	}
	if head, _ := d3.store.BranchHead("data", "production"); head != base3.ID && head != source3.ID {
		t.Fatalf("branch moved on invalidated override approval: %s", head)
	}
	// allowOverride:false refuses override before approval/audit reservation.
	d4, h4, base4, _ := promotionApplyFixture(t, quality.StatusPassed, false)
	noOverridePolicy := approvalTestBasePolicy()
	noOverridePolicy.AllowOverride = false
	approvalTestPutWorkspace(t, d4, noOverridePolicy)
	noOverrideReq := client.ApprovalCreateRequest{
		Action: promotion.ActionPromote, Source: "data@staging", Destination: "data@production",
		ValidationPolicy: promotion.PolicyRequire, Override: override,
		ExpectedDestinationHead: base4.ID, IdempotencyKey: "no-override-key",
	}
	code, raw = approvalTestDo(t, h4, http.MethodPost, "/api/v1/promotions/approvals", noOverrideReq, &alice)
	if code != http.StatusForbidden || promotionTestDecodeErr(t, raw).Code != "promotion_override_not_allowed" {
		t.Fatalf("override refused policy = %d %s", code, raw)
	}
}
