package approvals

import (
	"strings"
	"testing"
	"time"

	"sandman/client"
)

func testPlan() client.PromotionPlan {
	base := "aaaabbbbccccdddd"
	src := "1111222233334444"
	return client.PromotionPlan{
		SchemaVersion:           client.PromotionSchemaVersion,
		DryRun:                  true,
		Action:                  "promote",
		PlanHash:                strings.Repeat("a", 64),
		ValidationPolicy:        "require",
		AllowEmpty:              false,
		Source:                  client.PromotionRevision{Ref: "data@staging", Repo: "data", Branch: "staging", Commit: src, Finished: true},
		Destination:             client.PromotionDestination{Ref: "data@production", Repo: "data", Branch: "production"},
		ExpectedDestinationHead: base,
		ResultRevision:          src,
		NoChanges:               false,
		Applyable:               true,
		Blocking:                []client.PromotionBlocking{},
		Warnings:                []string{},
		Diff: client.PromotionDiff{
			BaseRevision: base, HeadRevision: src, BaseBytes: 10, HeadBytes: 20, DeltaBytes: 10,
			Counts: client.PromotionDiffCounts{Added: 1, Modified: 1}, TotalChanges: 2,
			Files: []client.PromotionDiffFile{},
		},
		Provenance: client.PromotionProvenance{
			SourceCommit:       src,
			RecordedProvenance: []string{},
			ProducerJobs: []client.PromotionProducerJob{{
				JobID: "job-1", OutputCommit: src, Eligible: true, ProductionEligible: true,
			}},
			Complete:    true,
			Unavailable: []client.PromotionGap{},
		},
		Validation: client.PromotionValidation{
			Policy: "require", Outcome: "passed", Revision: src,
			Checks: []client.PromotionCheck{{ID: "c1", Kind: "quality", Required: true, Status: "passed"}},
		},
		Downstream:        []client.PromotionDownstreamEntry{},
		DownstreamSummary: client.PromotionDownstreamSummary{},
		Delivery:          client.PromotionDelivery{Key: "d", Action: "create", Notify: true},
	}
}

func testPolicy() Policy {
	return Policy{
		Present: true,
		Owner:   client.WorkspaceOwner{Workspace: "ml", Environment: "prod"},
		Source:  "destination_environment",
		Stages: []client.WorkspaceApprovalStage{
			{ID: "data-owner", RequiredApprovals: 2, Approvers: client.WorkspaceApprovalApprovers{Permissions: []string{ApprovePermission}}, ExpiresAfter: "1h"},
			{ID: "release-owner", RequiredApprovals: 1, Approvers: client.WorkspaceApprovalApprovers{Roles: []string{"owner", "admin"}}, ExpiresAfter: "1h"},
		},
		Gates: []client.WorkspaceRiskGate{
			{ID: "promote-small", Action: "require-stage", Stage: "data-owner", When: client.WorkspaceRiskCriteria{Any: []client.WorkspaceRiskCondition{{ActionIn: []string{"promote"}}}}},
			{ID: "large-change", Action: "require-stage", Stage: "release-owner", When: client.WorkspaceRiskCriteria{Any: []client.WorkspaceRiskCondition{{TotalChangesAtLeast: new(1)}}}},
		},
	}
}

func TestPolicyValidationProblems(t *testing.T) {
	bad := []client.WorkspaceApprovalStage{
		{ID: "dup", RequiredApprovals: 0, Approvers: client.WorkspaceApprovalApprovers{Roles: []string{"wizard"}}, ExpiresAfter: "0s"},
		{ID: "dup", RequiredApprovals: 99, Approvers: client.WorkspaceApprovalApprovers{Permissions: []string{"nope"}}, ExpiresAfter: "9999h"},
	}
	gates := []client.WorkspaceRiskGate{
		{ID: "g1", Action: "require-stage", Stage: "missing", When: client.WorkspaceRiskCriteria{}},
		{ID: "g1", Action: "explode", Stage: "dup", When: client.WorkspaceRiskCriteria{Any: []client.WorkspaceRiskCondition{{}}}},
		{ID: "g2", Action: "block", When: client.WorkspaceRiskCriteria{Any: []client.WorkspaceRiskCondition{{ActionIn: []string{"delete"}}}}},
	}
	problems := ValidatePolicyProblems(bad, gates)
	joined := strings.Join(problems, "\n")
	for _, want := range []string{
		"duplicate stage id", "requiredApprovals", "unsupported role", "must be greater than zero",
		"must not exceed", "unsupported permission", "unknown approval stage", "duplicate risk gate id",
		"unsupported action", "condition must specify", "unsupported value",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("problems missing %q:\n%s", want, joined)
		}
	}
	if got := ValidatePolicyProblems([]client.WorkspaceApprovalStage{{ID: "ok", RequiredApprovals: 1, Approvers: client.WorkspaceApprovalApprovers{}}}, nil); len(got) != 0 {
		t.Fatalf("valid policy problems = %v", got)
	}
}

func TestPolicyHashNormalized(t *testing.T) {
	p := testPolicy()
	h1 := PolicyHash(p)
	p2 := testPolicy()
	p2.Stages[0].Approvers.Permissions = []string{ApprovePermission}
	if PolicyHash(p2) != h1 {
		t.Fatal("policy hash changed for equivalent reordered approvers")
	}
	p2.Stages[1].RequiredApprovals = 2
	if PolicyHash(p2) == h1 {
		t.Fatal("policy hash did not change when policy changed")
	}
}

func TestRiskEvaluationBlockAndUnavailableFailClosed(t *testing.T) {
	plan := testPlan()
	policy := Policy{
		Present: true, Owner: client.WorkspaceOwner{Workspace: "ml", Environment: "prod"}, Source: "destination_environment",
		Gates: []client.WorkspaceRiskGate{
			{ID: "big", Action: "block", When: client.WorkspaceRiskCriteria{Any: []client.WorkspaceRiskCondition{{TotalChangesAtLeast: new(1)}}}},
			{ID: "advisory", Action: "advisory", When: client.WorkspaceRiskCriteria{Any: []client.WorkspaceRiskCondition{{ActionIn: []string{"promote"}}}}},
			{ID: "nomatch", Action: "block", When: client.WorkspaceRiskCriteria{Any: []client.WorkspaceRiskCondition{{ActionIn: []string{"rollback"}}}}},
		},
	}
	block, blocking, err := EvaluatePlan(plan, policy)
	if err != nil {
		t.Fatal(err)
	}
	if len(blocking) != 1 || blocking[0].Code != "risk_gate_blocked" {
		t.Fatalf("blocking = %+v", blocking)
	}
	if len(block.Findings) != 3 || block.Findings[0].Outcome != FindingOutcomeMatched ||
		block.Findings[1].Outcome != FindingOutcomeMatched || block.Findings[2].Outcome != FindingOutcomeNotMatched {
		t.Fatalf("findings = %+v", block.Findings)
	}
	if block.EvidenceDigest == "" || block.PolicyHash == "" || block.RequiresApproval {
		t.Fatalf("block header = %+v", block)
	}

	// Unavailable validation evidence fails closed even for an advisory gate.
	skipped := testPlan()
	skipped.Validation.Outcome = "skipped"
	policy2 := Policy{
		Present: true, Owner: client.WorkspaceOwner{Workspace: "ml", Environment: "prod"}, Source: "destination_environment",
		Gates: []client.WorkspaceRiskGate{{
			ID: "needs-outcome", Action: "advisory",
			When: client.WorkspaceRiskCriteria{Any: []client.WorkspaceRiskCondition{{ValidationOutcomeIn: []string{"passed"}}}},
		}},
	}
	block, blocking, err = EvaluatePlan(skipped, policy2)
	if err != nil {
		t.Fatal(err)
	}
	if len(blocking) != 1 || blocking[0].Code != "risk_evidence_unavailable" {
		t.Fatalf("unavailable blocking = %+v", blocking)
	}
	if block.Findings[0].Outcome != FindingOutcomeUnavailable || block.Findings[0].Action != "block" {
		t.Fatalf("unavailable finding = %+v", block.Findings[0])
	}

	// Missing producer evidence fails closed for producer/assessment criteria.
	noProducers := testPlan()
	noProducers.Provenance.ProducerJobs = nil
	policy3 := Policy{
		Present: true, Owner: client.WorkspaceOwner{Workspace: "ml", Environment: "prod"}, Source: "destination_environment",
		Gates: []client.WorkspaceRiskGate{{
			ID: "ineligible", Action: "block",
			When: client.WorkspaceRiskCriteria{Any: []client.WorkspaceRiskCondition{{ProducerIneligible: new(true)}}},
		}},
	}
	_, blocking, err = EvaluatePlan(noProducers, policy3)
	if err != nil || len(blocking) != 1 || blocking[0].Code != "risk_evidence_unavailable" {
		t.Fatalf("producer unavailable = blocking=%+v err=%v", blocking, err)
	}

	// Mismatched diff evidence fails closed.
	staleDiff := testPlan()
	staleDiff.Diff.HeadRevision = "9999888877776666"
	policy4 := Policy{
		Present: true, Owner: client.WorkspaceOwner{Workspace: "ml", Environment: "prod"}, Source: "destination_environment",
		Gates: []client.WorkspaceRiskGate{{
			ID: "changes", Action: "block",
			When: client.WorkspaceRiskCriteria{Any: []client.WorkspaceRiskCondition{{TotalChangesAtLeast: new(1)}}},
		}},
	}
	_, blocking, err = EvaluatePlan(staleDiff, policy4)
	if err != nil || len(blocking) != 1 || blocking[0].Code != "risk_evidence_unavailable" {
		t.Fatalf("diff unavailable = blocking=%+v err=%v", blocking, err)
	}
}

func TestRiskEvaluationRequiredStagesOrdered(t *testing.T) {
	plan := testPlan()
	policy := testPolicy()
	// Gate order is reverse of declared stage order; requirements must follow
	// declared stage order.
	block, blocking, err := EvaluatePlan(plan, policy)
	if err != nil {
		t.Fatal(err)
	}
	if len(blocking) != 0 || !block.RequiresApproval || len(block.RequiredStages) != 2 {
		t.Fatalf("evaluation = block=%+v blocking=%+v", block, blocking)
	}
	if block.RequiredStages[0].ID != "data-owner" || block.RequiredStages[1].ID != "release-owner" {
		t.Fatalf("required stage order = %+v", block.RequiredStages)
	}
	if !block.RequiredStages[0].DistinctFromRequester || !block.RequiredStages[0].DistinctAcrossStages {
		t.Fatalf("default distinctness not resolved: %+v", block.RequiredStages[0])
	}
	if block.RequiredStages[0].ExpiresAfter != "1h" {
		t.Fatalf("ttl = %q", block.RequiredStages[0].ExpiresAfter)
	}
}

func prepareTestApproval(t *testing.T, now time.Time) (client.ApprovalRecord, client.PromotionPlan) {
	t.Helper()
	plan := testPlan()
	policy := testPolicy()
	block, blocking, err := EvaluatePlan(plan, policy)
	if err != nil || len(blocking) != 0 {
		t.Fatalf("evaluate: block=%+v blocking=%+v err=%v", block, blocking, err)
	}
	plan.Approval = &block
	id := ApprovalID("req-key-1")
	hash, _ := RequestHash(RequestIdentity{Action: plan.Action, Destination: plan.Destination.Ref, ExpectedDestinationHead: plan.ExpectedDestinationHead, PlanHash: plan.PlanHash})
	requester := Actor{ID: "alice", Kind: ActorOperator, Roles: []string{"operator"}, Permissions: []string{ApprovePermission}}
	rec, ref := PrepareNew(id, "req-key-1", hash, plan, block, requester, nil, plan.Source.Commit, now)
	if ref != nil {
		t.Fatalf("prepare: %v", ref)
	}
	return rec, plan
}

func TestApprovalStateMachineApproveRejectConsume(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	rec, plan := prepareTestApproval(t, now)
	if rec.Status != client.ApprovalStatusPending || len(rec.Stages) != 2 ||
		rec.Stages[0].Status != client.ApprovalStageActive || rec.Stages[1].Status != client.ApprovalStageWaiting {
		t.Fatalf("prepared record = %+v", rec)
	}
	if rec.ExpiresAt != now.Add(time.Hour).Format(time.RFC3339Nano) {
		t.Fatalf("expiresAt = %q", rec.ExpiresAt)
	}
	requester := Actor{ID: "alice", Kind: ActorOperator, Permissions: []string{ApprovePermission}}
	bob := Actor{ID: "bob", Kind: ActorOperator, Roles: []string{"owner"}, Permissions: []string{ApprovePermission}}
	carol := Actor{ID: "carol", Kind: ActorOperator, Roles: []string{"admin"}, Permissions: []string{ApprovePermission}}
	dave := Actor{ID: "dave", Kind: ActorOperator, Roles: []string{"admin"}, Permissions: []string{ApprovePermission}}
	noPerm := Actor{ID: "eve", Kind: ActorOperator}
	service := Actor{ID: "svc", Kind: ActorService}

	// Self approval and missing permission are refused.
	if _, _, ref := ApplyDecision(rec, requester, "data-owner", "approve", "", "k1", now); ref == nil || ref.Code != "approval_forbidden" {
		t.Fatalf("self approval refusal = %v", ref)
	}
	if _, _, ref := ApplyDecision(rec, noPerm, "data-owner", "approve", "", "k1", now); ref == nil || ref.Code != "approval_forbidden" {
		t.Fatalf("missing permission refusal = %v", ref)
	}
	if _, _, ref := ApplyDecision(rec, service, "data-owner", "approve", "", "k1", now); ref == nil || ref.Code != "approval_forbidden" {
		t.Fatalf("service default selector refusal = %v", ref)
	}
	// Later stage is not active yet.
	if _, _, ref := ApplyDecision(rec, bob, "release-owner", "approve", "", "k1", now); ref == nil || ref.Code != "approval_stage_not_active" {
		t.Fatalf("inactive stage refusal = %v", ref)
	}
	// Quorum 2 requires distinct principals.
	rec, res, ref := ApplyDecision(rec, bob, "data-owner", "approve", "ok", "k1", now)
	if ref != nil || res.Replayed || rec.Status != client.ApprovalStatusPending || rec.Stages[0].Status != client.ApprovalStageActive {
		t.Fatalf("first approval = rec=%+v res=%+v ref=%v", rec, res, ref)
	}
	decisionCount := len(rec.Stages[0].Decisions)
	_, res, ref = ApplyDecision(rec, bob, "data-owner", "approve", "ok", "k1", now)
	if ref != nil || !res.Replayed || len(rec.Stages[0].Decisions) != decisionCount {
		t.Fatalf("same-key replay = res=%+v ref=%v", res, ref)
	}
	_, res, ref = ApplyDecision(rec, bob, "data-owner", "approve", "ok", "k-other", now)
	if ref != nil || !res.Replayed || len(rec.Stages[0].Decisions) != decisionCount {
		t.Fatalf("duplicate principal replay = res=%+v ref=%v", res, ref)
	}
	if _, _, ref = ApplyDecision(rec, bob, "data-owner", "reject", "changed", "k1", now); ref == nil || ref.Code != "idempotency_conflict" {
		t.Fatalf("conflicting key refusal = %v", ref)
	}
	rec, res, ref = ApplyDecision(rec, carol, "data-owner", "approve", "ok", "k2", now)
	if ref != nil || rec.Stages[0].Status != client.ApprovalStageApproved || rec.Stages[1].Status != client.ApprovalStageActive ||
		rec.Status != client.ApprovalStatusPending || len(res.Events) != 1 || res.Events[0] != "approval.stage.approved" {
		t.Fatalf("quorum approval = rec=%+v res=%+v ref=%v", rec, res, ref)
	}
	// Distinct across stages blocks bob from satisfying stage 2.
	if _, _, ref = ApplyDecision(rec, bob, "release-owner", "approve", "", "k3", now); ref == nil || ref.Code != "approval_forbidden" {
		t.Fatalf("distinct across stages refusal = %v", ref)
	}
	rec, res, ref = ApplyDecision(rec, dave, "release-owner", "approve", "ship", "k4", now)
	if ref != nil || rec.Status != client.ApprovalStatusApproved || rec.ApprovedAt == "" ||
		len(res.Events) != 2 || res.Events[1] != "approval.approved" {
		t.Fatalf("final approval = rec=%+v res=%+v ref=%v", rec, res, ref)
	}
	// Binding diff detects plan change.
	changed := plan
	changed.PlanHash = strings.Repeat("b", 64)
	if diff := BindingDiff(rec, changed); len(diff) == 0 || !containsString(diff, "planHash") {
		t.Fatalf("binding diff = %v", diff)
	}
	// Consume is single-use and bound to one promotion attempt.
	consumed, ref := Consume(rec, "promo-1", "reqhash-1", now.Add(time.Minute))
	if ref != nil || consumed.Status != client.ApprovalStatusConsumed || consumed.ConsumedBy == nil ||
		consumed.ConsumedBy.PromotionID != "promo-1" || consumed.ConsumedAt == "" {
		t.Fatalf("consume = %+v ref=%v", consumed, ref)
	}
	if _, ref = Consume(consumed, "promo-2", "reqhash-2", now.Add(2*time.Minute)); ref == nil || ref.Code != "approval_consumed" {
		t.Fatalf("second consume refusal = %v", ref)
	}
	if _, _, ref = ApplyDecision(consumed, dave, "release-owner", "approve", "", "k5", now); ref == nil || ref.Code != "approval_consumed" {
		t.Fatalf("decision after consume refusal = %v", ref)
	}
	if err := ValidateRecord(consumed); err != nil {
		t.Fatalf("sealed consumed record invalid: %v", err)
	}
	// Tampering breaks the seal.
	tampered := consumed
	tampered.Status = client.ApprovalStatusApproved
	if ref := ValidateRecord(tampered); ref == nil || ref.Code != "approval_evidence_unavailable" {
		t.Fatalf("tamper validation = %v", ref)
	}

	// Rejection terminates the request immediately.
	rejRec, _ := prepareTestApproval(t, now)
	rejRec, res, ref = ApplyDecision(rejRec, bob, "data-owner", "reject", "bad data", "r1", now)
	if ref != nil || rejRec.Status != client.ApprovalStatusRejected || rejRec.Stages[0].Status != client.ApprovalStageRejected ||
		len(res.Events) != 2 || res.Events[1] != "approval.rejected" {
		t.Fatalf("reject = rec=%+v res=%+v ref=%v", rejRec, res, ref)
	}
	if _, _, ref = ApplyDecision(rejRec, carol, "data-owner", "approve", "", "r2", now); ref == nil || ref.Code != "approval_rejected" {
		t.Fatalf("decision after reject = %v", ref)
	}
}

func TestApprovalExpiryCancelRevokeAndOverrideDistinctness(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	rec, _ := prepareTestApproval(t, now)
	// Expiry is lazy and terminal for all remaining stages.
	expired := rec
	if Expire(&expired, now.Add(30*time.Minute)) {
		t.Fatal("record expired before TTL")
	}
	if !Expire(&expired, now.Add(2*time.Hour)) || expired.Status != client.ApprovalStatusExpired {
		t.Fatalf("expiry = %+v", expired)
	}
	for _, stage := range expired.Stages {
		if stage.Status != client.ApprovalStageExpired {
			t.Fatalf("stage not expired: %+v", stage)
		}
	}

	// Cancel: requester allowed, another non-owner forbidden.
	requester := Actor{ID: "alice", Kind: ActorOperator, Permissions: []string{ApprovePermission}}
	other := Actor{ID: "bob", Kind: ActorOperator, Permissions: []string{ApprovePermission}}
	owner := Actor{ID: "olivia", Kind: ActorOperator, Roles: []string{"owner"}}
	if _, ref := Cancel(rec, other, "", now); ref == nil || ref.Code != "approval_forbidden" {
		t.Fatalf("non-requester cancel = %v", ref)
	}
	cancelled, ref := Cancel(rec, requester, "not needed", now)
	if ref != nil || cancelled.Status != client.ApprovalStatusCancelled || cancelled.CancelledAt == "" {
		t.Fatalf("cancel = %+v ref=%v", cancelled, ref)
	}
	if _, ref := Cancel(cancelled, requester, "", now); ref == nil || ref.Code != "approval_not_cancellable" {
		t.Fatalf("recancel = %v", ref)
	}

	// Revoke requires policy owner/admin.
	if _, ref := Revoke(rec, requester, "", now); ref == nil || ref.Code != "approval_forbidden" {
		t.Fatalf("non-owner revoke = %v", ref)
	}
	revoked, ref := Revoke(rec, owner, "policy changed", now)
	if ref != nil || revoked.Status != client.ApprovalStatusRevoked {
		t.Fatalf("revoke = %+v ref=%v", revoked, ref)
	}

	// Override actor cannot approve and invalidates binding when changed.
	plan := testPlan()
	policy := testPolicy()
	// Require only the single stage to keep the override test focused.
	policy.Gates = []client.WorkspaceRiskGate{{
		ID: "override", Action: "require-stage", Stage: "data-owner",
		When: client.WorkspaceRiskCriteria{Any: []client.WorkspaceRiskCondition{{OverridePresent: new(true)}}},
	}}
	policy.Stages = policy.Stages[:1]
	policy.Stages[0].RequiredApprovals = 1
	plan.Validation.Override = &client.PromotionOverrideEvidence{Actor: "override-ops", Reason: "recovery"}
	block, blocking, err := EvaluatePlan(plan, policy)
	if err != nil || len(blocking) != 0 {
		t.Fatalf("override evaluate: %+v %+v %v", block, blocking, err)
	}
	plan.Approval = &block
	override := &client.PromotionOverrideRequest{Actor: "override-ops", Reason: "recovery"}
	hash, _ := RequestHash(RequestIdentity{Action: plan.Action, Destination: plan.Destination.Ref, PlanHash: plan.PlanHash})
	overrideReq := Actor{ID: "alice", Kind: ActorOperator, Permissions: []string{ApprovePermission}}
	overrideRec, prepRef := PrepareNew(ApprovalID("override-key"), "override-key", hash, plan, block, overrideReq, override, plan.Source.Commit, now)
	if prepRef != nil {
		t.Fatal(prepRef)
	}
	if overrideRec.Override == nil || overrideRec.Override.Actor != "override-ops" {
		t.Fatalf("override snapshot = %+v", overrideRec.Override)
	}
	overrideActor := Actor{ID: "override-ops", Kind: ActorOperator, Permissions: []string{ApprovePermission}}
	if _, _, ref := ApplyDecision(overrideRec, overrideActor, "data-owner", "approve", "", "k1", now); ref == nil || ref.Code != "approval_forbidden" {
		t.Fatalf("override actor approval = %v", ref)
	}
	approver := Actor{ID: "bob", Kind: ActorOperator, Permissions: []string{ApprovePermission}}
	approved, _, ref := ApplyDecision(overrideRec, approver, "data-owner", "approve", "", "k2", now)
	if ref != nil || approved.Status != client.ApprovalStatusApproved {
		t.Fatalf("override approval = %+v ref=%v", approved, ref)
	}
	changedOverride := plan
	changedOverride.Validation.Override = &client.PromotionOverrideEvidence{Actor: "different", Reason: "recovery"}
	if diff := BindingDiff(approved, changedOverride); !containsString(diff, "override") {
		t.Fatalf("override binding diff = %v", diff)
	}
	// Invalidation is terminal.
	invalidated, changed, ref := Invalidate(approved, "binding_mismatch:override", now)
	if ref != nil || !changed || invalidated.Status != client.ApprovalStatusInvalidated || invalidated.InvalidatedAt == "" {
		t.Fatalf("invalidate = %+v changed=%t ref=%v", invalidated, changed, ref)
	}
	if _, changed, ref := Invalidate(invalidated, "again", now); ref == nil || changed {
		t.Fatalf("double invalidate = changed=%t ref=%v", changed, ref)
	}
}

func containsString(values []string, want string) bool {
	for _, v := range values {
		if v == want {
			return true
		}
	}
	return false
}
