package approvals

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"sandman/client"
	"sandman/internal/promotion"
)

// Refusal is a structured, fail-closed approval refusal. Code maps to a
// stable API error code.
type Refusal struct {
	Code    string
	Reason  string
	Message string
}

func (e *Refusal) Error() string {
	if e == nil {
		return "approval request refused"
	}
	if e.Message != "" {
		return e.Message
	}
	if e.Code != "" {
		return e.Code
	}
	return "approval request refused"
}

func refusal(code, format string, args ...any) *Refusal {
	return &Refusal{Code: code, Message: fmt.Sprintf(format, args...)}
}

// ApprovalID derives the deterministic approval record id from an
// idempotency key: approval- + first 32 lowercase hex chars of
// sha256("sandman-approval" || NUL || idempotencyKey).
func ApprovalID(idempotencyKey string) string {
	sum := sha256.Sum256([]byte("sandman-approval\x00" + idempotencyKey))
	return "approval-" + hex.EncodeToString(sum[:])[:32]
}

// ValidID reports whether id is a canonical approval record id.
func ValidID(id string) bool {
	if len(id) != len("approval-")+32 || !strings.HasPrefix(id, "approval-") || id != strings.ToLower(id) {
		return false
	}
	_, err := hex.DecodeString(id[len("approval-"):])
	return err == nil
}

// RequestIdentity is the normalized request identity hashed into
// requestHash for one approval request.
type RequestIdentity struct {
	Action                  string `json:"action"`
	Workspace               string `json:"workspace,omitempty"`
	Environment             string `json:"environment,omitempty"`
	PolicySource            string `json:"policySource,omitempty"`
	Source                  string `json:"source"`
	Destination             string `json:"destination"`
	PromotionID             string `json:"promotionId,omitempty"`
	ExpectedDestinationHead string `json:"expectedDestinationHead"`
	ExpectedSourceCommit    string `json:"expectedSourceCommit,omitempty"`
	PlanHash                string `json:"planHash"`
	PolicyHash              string `json:"policyHash"`
	EvidenceDigest          string `json:"evidenceDigest"`
	ValidationPolicy        string `json:"validationPolicy"`
	DownstreamPolicy        string `json:"downstreamPolicy,omitempty"`
	AllowEmpty              bool   `json:"allowEmpty"`
	OverrideActor           string `json:"overrideActor,omitempty"`
	OverrideReason          string `json:"overrideReason,omitempty"`
}

// RequestHash is the lower-case hex SHA-256 of the canonical compact JSON of
// the normalized request identity.
func RequestHash(identity RequestIdentity) (string, error) {
	b, err := json.Marshal(identity)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), nil
}

func canonicalRecordBytes(rec client.ApprovalRecord) ([]byte, error) {
	b, err := json.Marshal(rec)
	if err != nil {
		return nil, err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(b, &fields); err != nil {
		return nil, err
	}
	delete(fields, "approvalHash")
	delete(fields, "replayed")
	return json.Marshal(fields)
}

// Seal computes and sets ApprovalHash over the canonical record excluding
// response-only replayed state and the hash field itself.
func Seal(rec *client.ApprovalRecord) {
	if rec == nil {
		return
	}
	b, err := canonicalRecordBytes(*rec)
	if err != nil {
		rec.ApprovalHash = ""
		return
	}
	sum := sha256.Sum256(b)
	rec.ApprovalHash = hex.EncodeToString(sum[:])
}

// ValidateRecord verifies schema version, identity, required timestamps, and
// the sealed record hash. Unknown newer schema versions are refused.
func ValidateRecord(rec client.ApprovalRecord) *Refusal {
	if rec.SchemaVersion != client.ApprovalSchemaVersion {
		return refusal("approval_evidence_unavailable", "unsupported approval record schemaVersion %d", rec.SchemaVersion)
	}
	if !ValidID(rec.ID) {
		return refusal("approval_evidence_unavailable", "approval record has an invalid id")
	}
	if err := promotion.ValidateIdempotencyKey(rec.IdempotencyKey); err != nil {
		return refusal("approval_evidence_unavailable", "approval record idempotency key is invalid: %v", err)
	}
	if !validStatus(rec.Status) {
		return refusal("approval_evidence_unavailable", "approval record has unknown status %q", rec.Status)
	}
	if _, err := time.Parse(time.RFC3339Nano, rec.CreatedAt); err != nil {
		return refusal("approval_evidence_unavailable", "approval record createdAt is invalid")
	}
	if _, err := time.Parse(time.RFC3339Nano, rec.ExpiresAt); err != nil {
		return refusal("approval_evidence_unavailable", "approval record expiresAt is invalid")
	}
	if len(rec.Stages) == 0 {
		return refusal("approval_evidence_unavailable", "approval record has no approval stages")
	}
	expected := rec
	expected.ApprovalHash = ""
	expected.Replayed = false
	Seal(&expected)
	if rec.ApprovalHash == "" || rec.ApprovalHash != expected.ApprovalHash {
		return refusal("approval_evidence_unavailable", "approval record hash does not match its contents")
	}
	return nil
}

func validStatus(status string) bool {
	switch status {
	case client.ApprovalStatusPending, client.ApprovalStatusApproved, client.ApprovalStatusConsumed,
		client.ApprovalStatusRejected, client.ApprovalStatusCancelled, client.ApprovalStatusExpired,
		client.ApprovalStatusInvalidated, client.ApprovalStatusRevoked:
		return true
	}
	return false
}

func formatTime(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }

// NormalizeDecision validates and normalizes a decision value. "deny" is
// accepted as an alias for the canonical "reject".
func NormalizeDecision(raw string) (string, *Refusal) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case client.ApprovalDecisionApprove:
		return client.ApprovalDecisionApprove, nil
	case client.ApprovalDecisionReject, "deny":
		return client.ApprovalDecisionReject, nil
	case "":
		return "", refusal("invalid_request", "decision is required (approve or reject)")
	default:
		return "", refusal("invalid_request", "decision must be approve or reject")
	}
}

// NormalizeReason validates a bounded free-text approval reason: trimmed,
// valid UTF-8, no control characters, and at most MaxApprovalReasonBytes.
func NormalizeReason(raw string) (string, *Refusal) {
	reason := strings.TrimSpace(raw)
	if reason == "" {
		return "", nil
	}
	if len(reason) > MaxApprovalReasonBytes {
		return "", refusal("invalid_request", "approval reason exceeds %d bytes", MaxApprovalReasonBytes)
	}
	if !utf8.ValidString(reason) {
		return "", refusal("invalid_request", "approval reason must be valid UTF-8")
	}
	if hasControl(reason) {
		return "", refusal("invalid_request", "approval reason must not contain control characters")
	}
	return reason, nil
}

// PrepareNew builds a pending approval record with ordered stages bound to
// the frozen plan evidence and the requester principal.
func PrepareNew(id, idempotencyKey, requestHash string, plan client.PromotionPlan, approval client.PromotionPlanApproval, requester Actor, override *client.PromotionOverrideRequest, expectedSourceCommit string, now time.Time) (client.ApprovalRecord, *Refusal) {
	if !ValidID(id) {
		return client.ApprovalRecord{}, refusal("invalid_request", "invalid approval id")
	}
	if len(approval.RequiredStages) == 0 {
		return client.ApprovalRecord{}, refusal("approval_not_required", "no approval stages are required for this plan")
	}
	actor, aerr := NormalizeActor(requester)
	if aerr != nil {
		if ref, ok := aerr.(*Refusal); ok {
			return client.ApprovalRecord{}, ref
		}
		return client.ApprovalRecord{}, refusal("approvals_require_identity", "an authenticated requester is required")
	}
	ts := formatTime(now)
	minTTL := time.Duration(0)
	stages := make([]client.ApprovalStage, 0, len(approval.RequiredStages))
	for i, req := range approval.RequiredStages {
		ttl, err := StageTTL(client.WorkspaceApprovalStage{ExpiresAfter: req.ExpiresAfter})
		if err != nil {
			return client.ApprovalRecord{}, refusal("invalid_approval_policy", "approval stage %q: %v", req.ID, err)
		}
		if minTTL == 0 || ttl < minTTL {
			minTTL = ttl
		}
		status := client.ApprovalStageWaiting
		if i == 0 {
			status = client.ApprovalStageActive
		}
		stages = append(stages, client.ApprovalStage{
			ID:                    req.ID,
			RequiredApprovals:     req.RequiredApprovals,
			Approvers:             client.WorkspaceApprovalApprovers{Permissions: append([]string{}, req.Approvers.Permissions...), Roles: append([]string{}, req.Approvers.Roles...)},
			DistinctFromRequester: req.DistinctFromRequester,
			DistinctAcrossStages:  req.DistinctAcrossStages,
			ExpiresAfter:          req.ExpiresAfter,
			Status:                status,
			Decisions:             []client.ApprovalDecision{},
		})
	}
	findings := append([]client.ApprovalRiskFinding{}, approval.Findings...)
	rec := client.ApprovalRecord{
		SchemaVersion:           client.ApprovalSchemaVersion,
		ID:                      id,
		IdempotencyKey:          idempotencyKey,
		RequestHash:             requestHash,
		Action:                  plan.Action,
		Workspace:               approval.Workspace,
		Environment:             approval.Environment,
		PolicySource:            approval.PolicySource,
		PolicyHash:              approval.PolicyHash,
		EvidenceDigest:          approval.EvidenceDigest,
		PlanHash:                plan.PlanHash,
		Source:                  plan.Source,
		Destination:             client.ApprovalDestination{Ref: plan.Destination.Ref, Repo: plan.Destination.Repo, Branch: plan.Destination.Branch},
		ExpectedDestinationHead: plan.ExpectedDestinationHead,
		ExpectedSourceCommit:    expectedSourceCommit,
		ResultRevision:          plan.ResultRevision,
		RollbackOf:              plan.RollbackOf,
		DownstreamPolicy:        plan.DownstreamPolicy,
		ValidationPolicy:        plan.ValidationPolicy,
		AllowEmpty:              plan.AllowEmpty,
		ProtectedBranch:         plan.ProtectedBranch,
		RequesterID:             actor.ID,
		RequesterKind:           actor.Kind,
		RiskFindings:            findings,
		Stages:                  stages,
		Status:                  client.ApprovalStatusPending,
		CreatedAt:               ts,
		UpdatedAt:               ts,
		ExpiresAt:               formatTime(now.Add(minTTL)),
	}
	if plan.RollbackRevision != nil {
		v := *plan.RollbackRevision
		rec.RollbackRevision = &v
	}
	if override != nil {
		rec.Override = &client.PromotionOverrideRequest{Actor: override.Actor, Reason: override.Reason}
	} else if plan.Validation.Override != nil {
		rec.Override = &client.PromotionOverrideRequest{Actor: plan.Validation.Override.Actor, Reason: plan.Validation.Override.Reason}
	}
	normalizeRecordArrays(&rec)
	Seal(&rec)
	return rec, nil
}

func normalizeRecordArrays(rec *client.ApprovalRecord) {
	if rec.RiskFindings == nil {
		rec.RiskFindings = []client.ApprovalRiskFinding{}
	}
	if rec.Stages == nil {
		rec.Stages = []client.ApprovalStage{}
	}
	for i := range rec.Stages {
		if rec.Stages[i].Decisions == nil {
			rec.Stages[i].Decisions = []client.ApprovalDecision{}
		}
		for j := range rec.Stages[i].Decisions {
			if rec.Stages[i].Decisions[j].Roles == nil {
				rec.Stages[i].Decisions[j].Roles = []string{}
			}
		}
	}
}

// NormalizeRecord ensures slices are non-nil without altering logical state.
func NormalizeRecord(rec *client.ApprovalRecord) {
	normalizeRecordArrays(rec)
}

// ActiveStage returns the single active stage of a pending request.
func ActiveStage(rec *client.ApprovalRecord) (*client.ApprovalStage, int) {
	for i := range rec.Stages {
		if rec.Stages[i].Status == client.ApprovalStageActive {
			return &rec.Stages[i], i
		}
	}
	return nil, -1
}

// DecisionResult reports idempotent replay and the lifecycle event names that
// should be emitted after the durable write completes.
type DecisionResult struct {
	Replayed bool
	Events   []string
}

func findDecisionByKey(rec *client.ApprovalRecord, key string) (*client.ApprovalDecision, int, int) {
	for si := range rec.Stages {
		for di := range rec.Stages[si].Decisions {
			if rec.Stages[si].Decisions[di].IdempotencyKey == key {
				return &rec.Stages[si].Decisions[di], si, di
			}
		}
	}
	return nil, -1, -1
}

// ApplyDecision applies one approve/reject decision to the active stage of a
// pending request. It is pure aside from the returned updated copy and
// expects the caller to persist the result atomically before responding or
// emitting events.
func ApplyDecision(rec client.ApprovalRecord, actor Actor, stageID, rawDecision, reason, idempotencyKey string, now time.Time) (client.ApprovalRecord, DecisionResult, *Refusal) {
	out := rec
	normalizeRecordArrays(&out)
	if err := promotion.ValidateIdempotencyKey(idempotencyKey); err != nil {
		return out, DecisionResult{}, refusal("invalid_idempotency_key", "%s", err.Error())
	}
	decision, derr := NormalizeDecision(rawDecision)
	if derr != nil {
		return out, DecisionResult{}, derr
	}
	normReason, rerr := NormalizeReason(reason)
	if rerr != nil {
		return out, DecisionResult{}, rerr
	}
	normActor, aerr := NormalizeActor(actor)
	if aerr != nil {
		if ref, ok := aerr.(*Refusal); ok {
			return out, DecisionResult{}, ref
		}
		return out, DecisionResult{}, refusal("approvals_require_identity", "an authenticated approver is required")
	}
	stageID = strings.TrimSpace(stageID)
	if stageID == "" {
		return out, DecisionResult{}, refusal("invalid_request", "stage is required")
	}
	// A decision idempotency key is scoped to this approval record. Same key
	// with the same content replays; conflicting content is a 409.
	if existing, _, _ := findDecisionByKey(&out, idempotencyKey); existing != nil {
		if existing.Stage == stageID && existing.Principal == normActor.ID &&
			existing.Decision == decision && existing.Reason == normReason {
			return out, DecisionResult{Replayed: true}, nil
		}
		return out, DecisionResult{}, refusal("idempotency_conflict", "idempotency key was already used for a different approval decision")
	}
	if out.Status != client.ApprovalStatusPending {
		return out, DecisionResult{}, statusDecisionRefusal(out.Status)
	}
	stage, idx := ActiveStage(&out)
	if stage == nil || idx < 0 {
		return out, DecisionResult{}, refusal("approval_evidence_unavailable", "pending approval %s has no active stage", out.ID)
	}
	if stage.ID != stageID {
		return out, DecisionResult{}, refusal("approval_stage_not_active", "stage %q is not active; active stage is %q", stageID, stage.ID)
	}
	if !normActor.IsHuman() {
		return out, DecisionResult{}, refusal("approval_forbidden", "principal kind %q cannot satisfy a human approval stage", normActor.Kind)
	}
	if !normActor.HasPermission(ApprovePermission) {
		return out, DecisionResult{}, refusal("approval_forbidden", "principal lacks the %s permission", ApprovePermission)
	}
	if !normActor.MatchesApprovers(stage.Approvers) {
		return out, DecisionResult{}, refusal("approval_forbidden", "principal does not match the approver selector for stage %q", stage.ID)
	}
	if stage.DistinctFromRequester {
		if out.RequesterID == "" {
			return out, DecisionResult{}, refusal("approval_forbidden", "requester identity is unavailable; distinctness cannot be proven")
		}
		if normActor.ID == out.RequesterID {
			return out, DecisionResult{}, refusal("approval_forbidden", "approver must differ from the requester")
		}
	}
	if out.Override != nil && normActor.ID == out.Override.Actor {
		return out, DecisionResult{}, refusal("approval_forbidden", "approver must differ from the promotion override actor")
	}
	if stage.DistinctAcrossStages {
		for si := range idx {
			for _, d := range out.Stages[si].Decisions {
				if d.Principal == normActor.ID {
					return out, DecisionResult{}, refusal("approval_forbidden", "principal already satisfied an earlier stage; distinct principals are required across stages")
				}
			}
		}
	}
	// A duplicate principal in the active stage never double-counts quorum.
	for _, d := range stage.Decisions {
		if d.Principal == normActor.ID {
			if d.Decision == decision {
				return out, DecisionResult{Replayed: true}, nil
			}
			return out, DecisionResult{}, refusal("idempotency_conflict", "principal already recorded a different decision for stage %q", stage.ID)
		}
	}
	ts := formatTime(now)
	out.Stages[idx].Decisions = append(out.Stages[idx].Decisions, client.ApprovalDecision{
		Stage:          stage.ID,
		Principal:      normActor.ID,
		PrincipalKind:  normActor.Kind,
		Roles:          append([]string{}, normActor.Roles...),
		Decision:       decision,
		Reason:         normReason,
		IdempotencyKey: idempotencyKey,
		RecordedAt:     ts,
	})
	out.UpdatedAt = ts
	result := DecisionResult{Events: []string{}}
	if decision == client.ApprovalDecisionReject {
		out.Stages[idx].Status = client.ApprovalStageRejected
		out.Status = client.ApprovalStatusRejected
		out.RejectedAt = ts
		out.StatusReason = normReason
		normalizeRecordArrays(&out)
		Seal(&out)
		result.Events = append(result.Events, "approval.stage.rejected", "approval.rejected")
		return out, result, nil
	}
	result.Events = append(result.Events, "approval.stage.approved")
	if distinctApprovers(out.Stages[idx]) >= out.Stages[idx].RequiredApprovals {
		out.Stages[idx].Status = client.ApprovalStageApproved
		next := -1
		for si := idx + 1; si < len(out.Stages); si++ {
			if out.Stages[si].Status != client.ApprovalStageApproved {
				next = si
				break
			}
		}
		if next == -1 {
			out.Status = client.ApprovalStatusApproved
			out.ApprovedAt = ts
			out.StatusReason = ""
			result.Events = append(result.Events, "approval.approved")
		} else {
			out.Stages[next].Status = client.ApprovalStageActive
		}
	}
	normalizeRecordArrays(&out)
	Seal(&out)
	return out, result, nil
}

func statusDecisionRefusal(status string) *Refusal {
	switch status {
	case client.ApprovalStatusApproved:
		return refusal("approval_already_approved", "approval is already approved; no further decisions are accepted")
	case client.ApprovalStatusConsumed:
		return refusal("approval_consumed", "approval has already been consumed")
	case client.ApprovalStatusRejected:
		return refusal("approval_rejected", "approval was rejected; remaining decisions cannot reopen it")
	case client.ApprovalStatusCancelled:
		return refusal("approval_cancelled", "approval was cancelled")
	case client.ApprovalStatusExpired:
		return refusal("approval_expired", "approval has expired")
	case client.ApprovalStatusInvalidated:
		return refusal("approval_invalidated", "approval has been invalidated")
	case client.ApprovalStatusRevoked:
		return refusal("approval_revoked", "approval has been revoked")
	}
	return refusal("approval_not_pending", "approval is not pending")
}

func distinctApprovers(stage client.ApprovalStage) int {
	seen := map[string]bool{}
	for _, d := range stage.Decisions {
		if d.Decision == client.ApprovalDecisionApprove {
			seen[d.Principal] = true
		}
	}
	return len(seen)
}

// Expire lazily applies the request TTL. Expiry invalidates all remaining
// stages and is terminal.
func Expire(rec *client.ApprovalRecord, now time.Time) bool {
	if rec == nil {
		return false
	}
	if rec.Status != client.ApprovalStatusPending && rec.Status != client.ApprovalStatusApproved {
		return false
	}
	expires, err := time.Parse(time.RFC3339Nano, rec.ExpiresAt)
	if err != nil {
		return false
	}
	if now.Before(expires) {
		return false
	}
	ts := formatTime(now)
	rec.Status = client.ApprovalStatusExpired
	rec.ExpiredAt = ts
	rec.UpdatedAt = ts
	rec.StatusReason = "ttl_elapsed"
	for i := range rec.Stages {
		if rec.Stages[i].Status == client.ApprovalStageActive || rec.Stages[i].Status == client.ApprovalStageWaiting {
			rec.Stages[i].Status = client.ApprovalStageExpired
		}
	}
	normalizeRecordArrays(rec)
	Seal(rec)
	return true
}

// AuthorizeCancel checks that actor may replay/observe a cancelled request.
func AuthorizeCancel(rec client.ApprovalRecord, actor Actor) *Refusal {
	normActor, err := NormalizeActor(actor)
	if err != nil {
		if ref, ok := err.(*Refusal); ok {
			return ref
		}
		return refusal("approvals_require_identity", "an authenticated principal is required")
	}
	if !normActor.IsHuman() || (normActor.ID != rec.RequesterID && !normActor.IsPolicyOwner()) {
		return refusal("approval_forbidden", "only the requester or a policy owner may cancel an approval")
	}
	return nil
}

// AuthorizeRevoke checks that actor may replay/observe a revoked request.
func AuthorizeRevoke(rec client.ApprovalRecord, actor Actor) *Refusal {
	normActor, err := NormalizeActor(actor)
	if err != nil {
		if ref, ok := err.(*Refusal); ok {
			return ref
		}
		return refusal("approvals_require_identity", "an authenticated principal is required")
	}
	if !normActor.IsHuman() || !normActor.IsPolicyOwner() {
		return refusal("approval_forbidden", "only a policy owner may revoke an approval")
	}
	return nil
}

// Cancel terminates a pending/approved request before consumption. Allowed
// for the requester or a policy owner/admin.
func Cancel(rec client.ApprovalRecord, actor Actor, reason string, now time.Time) (client.ApprovalRecord, *Refusal) {
	out := rec
	normActor, err := NormalizeActor(actor)
	if err != nil {
		if ref, ok := err.(*Refusal); ok {
			return out, ref
		}
		return out, refusal("approvals_require_identity", "an authenticated principal is required")
	}
	normReason, rerr := NormalizeReason(reason)
	if rerr != nil {
		return out, rerr
	}
	if !normActor.IsHuman() {
		return out, refusal("approval_forbidden", "principal kind %q cannot cancel an approval", normActor.Kind)
	}
	if normActor.ID != out.RequesterID && !normActor.IsPolicyOwner() {
		return out, refusal("approval_forbidden", "only the requester or a policy owner may cancel an approval")
	}
	if out.Status != client.ApprovalStatusPending && out.Status != client.ApprovalStatusApproved {
		return out, refusal("approval_not_cancellable", "approval status %q cannot be cancelled", out.Status)
	}
	ts := formatTime(now)
	out.Status = client.ApprovalStatusCancelled
	out.CancelledAt = ts
	out.UpdatedAt = ts
	out.StatusReason = normReason
	for i := range out.Stages {
		if out.Stages[i].Status == client.ApprovalStageActive || out.Stages[i].Status == client.ApprovalStageWaiting {
			out.Stages[i].Status = client.ApprovalStageCancelled
		}
	}
	normalizeRecordArrays(&out)
	Seal(&out)
	return out, nil
}

// Revoke terminates a pending/approved request by policy owner/admin action.
func Revoke(rec client.ApprovalRecord, actor Actor, reason string, now time.Time) (client.ApprovalRecord, *Refusal) {
	out := rec
	normActor, err := NormalizeActor(actor)
	if err != nil {
		if ref, ok := err.(*Refusal); ok {
			return out, ref
		}
		return out, refusal("approvals_require_identity", "an authenticated principal is required")
	}
	normReason, rerr := NormalizeReason(reason)
	if rerr != nil {
		return out, rerr
	}
	if !normActor.IsHuman() || !normActor.IsPolicyOwner() {
		return out, refusal("approval_forbidden", "only a policy owner may revoke an approval")
	}
	if out.Status != client.ApprovalStatusPending && out.Status != client.ApprovalStatusApproved {
		return out, refusal("approval_not_revocable", "approval status %q cannot be revoked", out.Status)
	}
	ts := formatTime(now)
	out.Status = client.ApprovalStatusRevoked
	out.RevokedAt = ts
	out.UpdatedAt = ts
	out.StatusReason = normReason
	for i := range out.Stages {
		if out.Stages[i].Status == client.ApprovalStageActive || out.Stages[i].Status == client.ApprovalStageWaiting {
			out.Stages[i].Status = client.ApprovalStageRevoked
		}
	}
	normalizeRecordArrays(&out)
	Seal(&out)
	return out, nil
}

// Invalidate terminates a pending/approved request when bound evidence,
// policy, plan, heads, or rollback context changed before consumption.
func Invalidate(rec client.ApprovalRecord, reason string, now time.Time) (client.ApprovalRecord, bool, *Refusal) {
	out := rec
	if out.Status != client.ApprovalStatusPending && out.Status != client.ApprovalStatusApproved {
		return out, false, refusal("approval_not_invalidatable", "approval status %q cannot be invalidated", out.Status)
	}
	ts := formatTime(now)
	out.Status = client.ApprovalStatusInvalidated
	out.InvalidatedAt = ts
	out.UpdatedAt = ts
	out.StatusReason = strings.TrimSpace(reason)
	for i := range out.Stages {
		if out.Stages[i].Status == client.ApprovalStageActive || out.Stages[i].Status == client.ApprovalStageWaiting {
			out.Stages[i].Status = client.ApprovalStageInvalidated
		}
	}
	normalizeRecordArrays(&out)
	Seal(&out)
	return out, true, nil
}

// Consume atomically marks an approved request consumed and bound to one
// promotion apply attempt. A consumed approval is terminal and never
// released or reused.
func Consume(rec client.ApprovalRecord, promotionID, requestHash string, now time.Time) (client.ApprovalRecord, *Refusal) {
	out := rec
	if out.Status == client.ApprovalStatusConsumed {
		return out, refusal("approval_consumed", "approval %s has already been consumed", out.ID)
	}
	if out.Status != client.ApprovalStatusApproved {
		return out, statusDecisionRefusal(out.Status)
	}
	ts := formatTime(now)
	out.Status = client.ApprovalStatusConsumed
	out.ConsumedAt = ts
	out.UpdatedAt = ts
	out.ConsumedBy = &client.ApprovalConsumption{PromotionID: promotionID, RequestHash: requestHash}
	normalizeRecordArrays(&out)
	Seal(&out)
	return out, nil
}

// BindingDiff compares an approval request's frozen bindings with a freshly
// recomputed plan. Any non-empty return invalidates the approval before CAS.
func BindingDiff(rec client.ApprovalRecord, plan client.PromotionPlan) []string {
	var diff []string
	add := func(field string) { diff = append(diff, field) }
	if rec.Action != plan.Action {
		add("action")
	}
	if rec.PlanHash != plan.PlanHash {
		add("planHash")
	}
	if plan.Approval == nil {
		add("approvalPolicy")
	} else {
		if rec.PolicyHash != plan.Approval.PolicyHash {
			add("policyHash")
		}
		if rec.EvidenceDigest != plan.Approval.EvidenceDigest {
			add("evidenceDigest")
		}
		if rec.Workspace != plan.Approval.Workspace || rec.Environment != plan.Approval.Environment {
			add("workspaceEnvironment")
		}
		if !stageSetsEqual(rec.Stages, plan.Approval.RequiredStages) {
			add("approvalStages")
		}
	}
	if rec.ExpectedDestinationHead != plan.ExpectedDestinationHead {
		add("expectedDestinationHead")
	}
	if rec.ResultRevision != plan.ResultRevision {
		add("resultRevision")
	}
	if rec.Source.Commit != plan.Source.Commit {
		add("sourceCommit")
	}
	if rec.RollbackOf != plan.RollbackOf {
		add("rollbackOf")
	}
	if !sameOptionalString(rec.RollbackRevision, plan.RollbackRevision) {
		add("rollbackRevision")
	}
	if normalizeDownstream(rec.DownstreamPolicy) != normalizeDownstream(plan.DownstreamPolicy) {
		add("downstreamPolicy")
	}
	if rec.ProtectedBranch != plan.ProtectedBranch {
		add("protectedBranch")
	}
	if rec.ValidationPolicy != plan.ValidationPolicy {
		add("validationPolicy")
	}
	if rec.AllowEmpty != plan.AllowEmpty {
		add("allowEmpty")
	}
	if !overrideMatches(rec.Override, plan.Validation.Override) {
		add("override")
	}
	return diff
}

func normalizeDownstream(v string) string {
	if v == "" {
		return "none"
	}
	return v
}

func sameOptionalString(a, b *string) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

func overrideMatches(rec *client.PromotionOverrideRequest, plan *client.PromotionOverrideEvidence) bool {
	if rec == nil || plan == nil {
		return rec == nil && plan == nil
	}
	return rec.Actor == plan.Actor && rec.Reason == plan.Reason
}

func stageSetsEqual(recStages []client.ApprovalStage, required []client.ApprovalStageRequirement) bool {
	if len(recStages) != len(required) {
		return false
	}
	for i := range required {
		r := recStages[i]
		q := required[i]
		if r.ID != q.ID || r.RequiredApprovals != q.RequiredApprovals ||
			r.DistinctFromRequester != q.DistinctFromRequester ||
			r.DistinctAcrossStages != q.DistinctAcrossStages {
			return false
		}
		if !sameStringSet(r.Approvers.Permissions, q.Approvers.Permissions) ||
			!sameStringSet(r.Approvers.Roles, q.Approvers.Roles) {
			return false
		}
	}
	return true
}

func sameStringSet(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	am := map[string]int{}
	for _, v := range a {
		am[v]++
	}
	for _, v := range b {
		if am[v] == 0 {
			return false
		}
		am[v]--
	}
	for _, n := range am {
		if n != 0 {
			return false
		}
	}
	return true
}

// Summary returns the additive approval evidence embedded in a promotion
// audit manifest.
func Summary(rec client.ApprovalRecord) *client.PromotionApprovalSummary {
	stages := make([]client.ApprovalStage, len(rec.Stages))
	for i := range rec.Stages {
		stages[i] = rec.Stages[i]
		stages[i].Decisions = append([]client.ApprovalDecision{}, rec.Stages[i].Decisions...)
		for j := range stages[i].Decisions {
			stages[i].Decisions[j].Roles = append([]string{}, rec.Stages[i].Decisions[j].Roles...)
		}
	}
	findings := append([]client.ApprovalRiskFinding{}, rec.RiskFindings...)
	sum := &client.PromotionApprovalSummary{
		ID:             rec.ID,
		ApprovalHash:   rec.ApprovalHash,
		RequestHash:    rec.RequestHash,
		PolicyHash:     rec.PolicyHash,
		EvidenceDigest: rec.EvidenceDigest,
		PlanHash:       rec.PlanHash,
		Status:         rec.Status,
		RiskFindings:   findings,
		Stages:         stages,
		ConsumedAt:     rec.ConsumedAt,
	}
	if rec.ConsumedBy != nil {
		sum.ConsumedByPromotion = rec.ConsumedBy.PromotionID
	}
	return sum
}
