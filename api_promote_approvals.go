package main

// Durable multi-stage promotion approvals and risk gates.
// See docs/architecture/deployment-approvals-and-risk-gates.md.
//
// Approval requests are authoritative durable records under
// <state>/approvals/<approvalId>.json, sealed with an approvalHash over the
// frozen policy/evidence/plan snapshot and ordered stage decisions. Promotion
// and rollback apply recompute the plan server-side, compare every binding,
// consume the approval durably before any branch CAS, and embed the approval
// summary in the immutable promotion audit manifest. Risk gates evaluate
// existing plan evidence fail-closed and never weaken validation, override,
// rollback restore evidence, CAS, or protected-branch rules.

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"sandman/client"
	"sandman/internal/approvals"
	"sandman/internal/events"
	"sandman/internal/promotion"
	"sandman/internal/stateinventory"
	"sandman/internal/store"
)

const (
	approvalListDefaultLimit = 50
	approvalListMaxLimit     = 200
	approvalActionMaxBody    = 64 << 10
)

// ---- routing ----

func (d *daemon) registerApprovalRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/v1/promotions/approvals", d.instrument("promotions.approvals.create", d.promotionApprovalCreateH))
	mux.HandleFunc("GET /api/v1/promotions/approvals", d.instrument("promotions.approvals.list", d.promotionApprovalListH))
	mux.HandleFunc("GET /api/v1/promotions/approvals/by-key/{key}", d.instrument("promotions.approvals.byKey", d.promotionApprovalByKeyH))
	mux.HandleFunc("GET /api/v1/promotions/approvals/{id}", d.instrument("promotions.approvals.inspect", d.promotionApprovalInspectH))
	mux.HandleFunc("POST /api/v1/promotions/approvals/{id}/decisions", d.instrument("promotions.approvals.decision", d.promotionApprovalDecisionH))
	mux.HandleFunc("POST /api/v1/promotions/approvals/{id}/cancel", d.instrument("promotions.approvals.cancel", d.promotionApprovalCancelH))
	mux.HandleFunc("POST /api/v1/promotions/approvals/{id}/revoke", d.instrument("promotions.approvals.revoke", d.promotionApprovalRevokeH))
}

// ---- plan/apply integration ----

func (d *daemon) approvalTime() time.Time {
	if f := d.runtime().approvalNow; f != nil {
		return f().UTC()
	}
	return time.Now().UTC()
}

func approvalRefusalError(ref *approvals.Refusal) *promotionAPIError {
	if ref == nil {
		return promotionErr(http.StatusInternalServerError, "internal_error", "approval request failed")
	}
	pe := promotionErr(approvalStatusForCode(ref.Code), ref.Code, "%s", ref.Message)
	pe.reason = ref.Reason
	return pe
}

func approvalStatusForCode(code string) int {
	switch code {
	case "invalid_request", "invalid_approval_policy", "invalid_idempotency_key", "invalid_override":
		return http.StatusBadRequest
	case "approvals_require_identity", "approval_forbidden":
		return http.StatusForbidden
	case "approval_not_found":
		return http.StatusNotFound
	case "approval_evidence_unavailable", "approval_required", "approval_invalidated", "approval_expired",
		"approval_consumed", "approval_stage_not_active", "approval_not_pending", "approval_already_approved",
		"approval_rejected", "approval_cancelled", "approval_revoked", "approval_not_required",
		"approval_not_cancellable", "approval_not_revocable", "approval_not_invalidatable", "idempotency_conflict":
		return http.StatusConflict
	case "persistence_failed", "internal_error":
		return http.StatusInternalServerError
	default:
		return http.StatusConflict
	}
}

// evaluatePromotionApprovalPlan evaluates destination approval/risk policy
// against a freshly built plan. It only adds blocking findings; it never
// removes an existing block.
func (d *daemon) evaluatePromotionApprovalPlan(plan *client.PromotionPlan, policyRes promotion.PolicyResolution) *promotionAPIError {
	if plan == nil || plan.NoChanges {
		return nil
	}
	policy := approvals.Policy{
		Present: policyRes.PolicySource == "destination_environment" || len(policyRes.ApprovalStages) > 0 || len(policyRes.RiskGates) > 0,
		Owner:   policyRes.Owner,
		Source:  policyRes.PolicySource,
		Stages:  policyRes.ApprovalStages,
		Gates:   policyRes.RiskGates,
	}
	if !policy.HasPolicy() {
		plan.Approval = nil
		return nil
	}
	if ref := approvals.ValidateRuntimePolicy(policy); ref != nil {
		return approvalRefusalError(ref)
	}
	block, blocking, err := approvals.EvaluatePlan(*plan, policy)
	if err != nil {
		var ref *approvals.Refusal
		if errors.As(err, &ref) {
			return approvalRefusalError(ref)
		}
		return promotionErr(http.StatusInternalServerError, "internal_error", "evaluate approval risk gates: %v", err)
	}
	plan.Approval = &block
	if len(blocking) > 0 {
		plan.Blocking = promotionNormalizeBlocking(append(plan.Blocking, blocking...))
		plan.Applyable = false
	}
	return nil
}

// approvalForApply validates an approval reference against the recomputed
// plan and, when consume is true, atomically marks it consumed for this
// promotion attempt. Binding mismatches terminally invalidate the approval
// before any branch mutation.
func (d *daemon) approvalForApply(plan client.PromotionPlan, approvalID, expectedHash string, consume bool, promoID, requestHash string) (client.ApprovalRecord, *promotionAPIError) {
	if !approvals.ValidID(approvalID) {
		return client.ApprovalRecord{}, promotionErr(http.StatusBadRequest, "invalid_request", "approvalId must be an approval- approval record id")
	}
	if expectedHash != "" && !validApprovalHash(expectedHash) {
		return client.ApprovalRecord{}, promotionErr(http.StatusBadRequest, "invalid_request", "expectedApprovalHash must be a 64-hex lowercase SHA-256 hash")
	}
	rt := d.runtime()
	rt.approvalMu.Lock()
	defer rt.approvalMu.Unlock()
	rec, ok, err := d.loadApprovalRecord(approvalID)
	if err != nil {
		var ref *approvals.Refusal
		if errors.As(err, &ref) {
			return client.ApprovalRecord{}, approvalRefusalError(ref)
		}
		return client.ApprovalRecord{}, promotionErr(http.StatusInternalServerError, "persistence_failed", "load approval %q: %v", approvalID, err)
	}
	if !ok {
		return client.ApprovalRecord{}, promotionErr(http.StatusNotFound, "approval_not_found", "approval %q not found", approvalID)
	}
	if _, apiErr := d.expireApprovalLocked(&rec); apiErr != nil {
		return client.ApprovalRecord{}, apiErr
	}
	switch rec.Status {
	case client.ApprovalStatusApproved:
	case client.ApprovalStatusConsumed:
		return client.ApprovalRecord{}, promotionErr(http.StatusConflict, "approval_consumed", "approval %s has already been consumed", approvalID)
	case client.ApprovalStatusPending:
		return client.ApprovalRecord{}, promotionErr(http.StatusConflict, "approval_required", "approval %s is still pending", approvalID)
	case client.ApprovalStatusExpired:
		return client.ApprovalRecord{}, promotionErr(http.StatusConflict, "approval_expired", "approval %s has expired", approvalID)
	case client.ApprovalStatusInvalidated:
		return client.ApprovalRecord{}, promotionErr(http.StatusConflict, "approval_invalidated", "approval %s has been invalidated", approvalID)
	case client.ApprovalStatusRejected:
		return client.ApprovalRecord{}, promotionErr(http.StatusConflict, "approval_rejected", "approval %s was rejected", approvalID)
	case client.ApprovalStatusCancelled:
		return client.ApprovalRecord{}, promotionErr(http.StatusConflict, "approval_cancelled", "approval %s was cancelled", approvalID)
	case client.ApprovalStatusRevoked:
		return client.ApprovalRecord{}, promotionErr(http.StatusConflict, "approval_revoked", "approval %s was revoked", approvalID)
	default:
		return client.ApprovalRecord{}, promotionErr(http.StatusConflict, "approval_evidence_unavailable", "approval %s has unknown status %q", approvalID, rec.Status)
	}
	if expectedHash != "" && rec.ApprovalHash != expectedHash {
		pe := promotionErr(http.StatusConflict, "approval_invalidated", "approval %s hash does not match expectedApprovalHash", approvalID)
		pe.reason = "expected_approval_hash_mismatch"
		return client.ApprovalRecord{}, pe
	}
	if diff := approvals.BindingDiff(rec, plan); len(diff) > 0 {
		reason := "binding_mismatch:" + strings.Join(diff, ",")
		if inv, changed, ref := approvals.Invalidate(rec, reason, d.approvalTime()); ref == nil && changed {
			if err := d.saveApprovalRecord(&inv); err != nil {
				return client.ApprovalRecord{}, promotionErr(http.StatusInternalServerError, "persistence_failed", "persist approval invalidation: %v", err)
			}
			d.emitApprovalEvent(&inv, "approval.invalidated", "", nil, "", map[string]any{"reason": reason})
		}
		pe := promotionErr(http.StatusConflict, "approval_invalidated",
			"approval %s no longer matches the recomputed plan (%s)", approvalID, strings.Join(diff, ", "))
		pe.reason = reason
		return client.ApprovalRecord{}, pe
	}
	if !consume {
		return rec, nil
	}
	consumed, ref := approvals.Consume(rec, promoID, requestHash, d.approvalTime())
	if ref != nil {
		return client.ApprovalRecord{}, approvalRefusalError(ref)
	}
	if err := d.saveApprovalRecord(&consumed); err != nil {
		return client.ApprovalRecord{}, promotionErr(http.StatusInternalServerError, "persistence_failed", "persist approval consumption: %v", err)
	}
	d.emitApprovalEvent(&consumed, "approval.consumed", "", nil, "", map[string]any{
		"promotionId": promoID, "requestHash": requestHash,
	})
	return consumed, nil
}

func approvalStageIDList(stages []client.ApprovalStageRequirement) string {
	ids := make([]string, 0, len(stages))
	for _, s := range stages {
		ids = append(ids, s.ID)
	}
	return strings.Join(ids, ", ")
}

func validApprovalHash(s string) bool {
	if len(s) != 64 || s != strings.ToLower(s) {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

// ---- actor resolution ----

func (d *daemon) approvalActorFromRequest(r *http.Request) (approvals.Actor, bool) {
	if r != nil {
		if a, ok := approvals.ActorFromContext(r.Context()); ok {
			if n, err := approvals.NormalizeActor(a); err == nil {
				return n, true
			}
			return approvals.Actor{}, false
		}
	}
	rt := d.runtime()
	if rt.approvalActorResolver != nil {
		if a, ok := rt.approvalActorResolver(r); ok {
			if n, err := approvals.NormalizeActor(a); err == nil {
				return n, true
			}
		}
		return approvals.Actor{}, false
	}
	// Existing single-principal HTTP Basic Auth fallback: the middleware (or
	// this constant-time re-check for direct handlers) authenticates one
	// credential. It maps to one operator principal; distinct requester/
	// approver policies still fail closed for self-approval.
	if r != nil && d.auth.enabled() {
		if user, pass, ok := r.BasicAuth(); ok && user != "" &&
			sameCredential(user, d.auth.User) && sameCredential(pass, d.auth.Password) {
			if n, err := approvals.NormalizeActor(approvals.Actor{
				ID:          user,
				Kind:        approvals.ActorOperator,
				Roles:       []string{"admin", "operator", "owner"},
				Permissions: []string{approvals.ApprovePermission},
			}); err == nil {
				return n, true
			}
		}
	}
	return approvals.Actor{}, false
}

// ---- HTTP handlers ----

func (d *daemon) promotionApprovalCreateH(w http.ResponseWriter, r *http.Request) {
	if !promotionRequestSameOrigin(r) {
		writePromotionError(w, promotionErr(http.StatusForbidden, "forbidden", "cross-origin promotion approval request is not allowed"))
		return
	}
	req, override, apiErr := decodeApprovalCreateRequest(r)
	if apiErr != nil {
		writePromotionError(w, apiErr)
		return
	}
	actor, ok := d.approvalActorFromRequest(r)
	if !ok {
		writePromotionError(w, promotionErr(http.StatusForbidden, "approvals_require_identity", "an authenticated requester principal is required to request approval"))
		return
	}
	rec, apiErr := d.createApprovalRequest(req, override, actor)
	if apiErr != nil {
		writePromotionError(w, apiErr)
		return
	}
	writeJSON(w, rec)
}

func (d *daemon) promotionApprovalDecisionH(w http.ResponseWriter, r *http.Request) {
	if !promotionRequestSameOrigin(r) {
		writePromotionError(w, promotionErr(http.StatusForbidden, "forbidden", "cross-origin approval decision is not allowed"))
		return
	}
	id := r.PathValue("id")
	if !approvals.ValidID(id) {
		writePromotionError(w, promotionErr(http.StatusNotFound, "approval_not_found", "approval %q not found", id))
		return
	}
	req, apiErr := decodeApprovalDecisionRequest(r)
	if apiErr != nil {
		writePromotionError(w, apiErr)
		return
	}
	actor, ok := d.approvalActorFromRequest(r)
	if !ok {
		writePromotionError(w, promotionErr(http.StatusForbidden, "approvals_require_identity", "an authenticated approver principal is required to record a decision"))
		return
	}
	rec, apiErr := d.decideApproval(id, actor, req)
	if apiErr != nil {
		writePromotionError(w, apiErr)
		return
	}
	writeJSON(w, rec)
}

func (d *daemon) promotionApprovalCancelH(w http.ResponseWriter, r *http.Request) {
	if !promotionRequestSameOrigin(r) {
		writePromotionError(w, promotionErr(http.StatusForbidden, "forbidden", "cross-origin approval cancellation is not allowed"))
		return
	}
	d.handleApprovalLifecycleAction(w, r, "cancel")
}

func (d *daemon) promotionApprovalRevokeH(w http.ResponseWriter, r *http.Request) {
	if !promotionRequestSameOrigin(r) {
		writePromotionError(w, promotionErr(http.StatusForbidden, "forbidden", "cross-origin approval revocation is not allowed"))
		return
	}
	d.handleApprovalLifecycleAction(w, r, "revoke")
}

func (d *daemon) handleApprovalLifecycleAction(w http.ResponseWriter, r *http.Request, action string) {
	id := r.PathValue("id")
	if !approvals.ValidID(id) {
		writePromotionError(w, promotionErr(http.StatusNotFound, "approval_not_found", "approval %q not found", id))
		return
	}
	req, apiErr := decodeApprovalActionRequest(r)
	if apiErr != nil {
		writePromotionError(w, apiErr)
		return
	}
	actor, ok := d.approvalActorFromRequest(r)
	if !ok {
		writePromotionError(w, promotionErr(http.StatusForbidden, "approvals_require_identity", "an authenticated principal is required"))
		return
	}
	reason, apiErr := d.approvalRedactReason(req.Reason)
	if apiErr != nil {
		writePromotionError(w, apiErr)
		return
	}
	var rec client.ApprovalRecord
	if action == "cancel" {
		rec, apiErr = d.cancelApproval(id, actor, reason)
	} else {
		rec, apiErr = d.revokeApproval(id, actor, reason)
	}
	if apiErr != nil {
		writePromotionError(w, apiErr)
		return
	}
	writeJSON(w, rec)
}

func (d *daemon) promotionApprovalInspectH(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !approvals.ValidID(id) {
		writePromotionError(w, promotionErr(http.StatusNotFound, "approval_not_found", "approval %q not found", id))
		return
	}
	rec, apiErr := d.inspectApproval(id)
	if apiErr != nil {
		writePromotionError(w, apiErr)
		return
	}
	rec.Replayed = false
	writeJSON(w, rec)
}

func (d *daemon) promotionApprovalByKeyH(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	if err := promotion.ValidateIdempotencyKey(key); err != nil {
		writePromotionError(w, promotionErr(http.StatusBadRequest, "invalid_idempotency_key", "%s", err.Error()))
		return
	}
	rec, apiErr := d.inspectApproval(approvals.ApprovalID(key))
	if apiErr != nil {
		if apiErr.code == "approval_not_found" {
			apiErr.message = "no approval found for idempotency key"
		}
		writePromotionError(w, apiErr)
		return
	}
	rec.Replayed = false
	writeJSON(w, rec)
}

func (d *daemon) promotionApprovalListH(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit := approvalListDefaultLimit
	if raw := q.Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > approvalListMaxLimit {
			writePromotionError(w, promotionErr(http.StatusBadRequest, "invalid_request", "limit must be between 1 and %d", approvalListMaxLimit))
			return
		}
		limit = n
	}
	filter := approvalListFilter{
		Status:      q.Get("status"),
		Action:      q.Get("action"),
		Destination: q.Get("destination"),
		Workspace:   q.Get("workspace"),
		Environment: q.Get("environment"),
		Limit:       limit,
	}
	res, apiErr := d.listApprovals(filter)
	if apiErr != nil {
		writePromotionError(w, apiErr)
		return
	}
	writeJSON(w, res)
}

// ---- request decoders ----

type approvalCreateRequestJSON struct {
	Action                  string                           `json:"action"`
	Source                  string                           `json:"source"`
	Destination             string                           `json:"destination"`
	PromotionID             string                           `json:"promotionId"`
	ValidationPolicy        string                           `json:"validationPolicy"`
	DownstreamPolicy        string                           `json:"downstreamPolicy"`
	AllowEmpty              bool                             `json:"allowEmpty"`
	Override                *client.PromotionOverrideRequest `json:"override"`
	ExpectedDestinationHead string                           `json:"expectedDestinationHead"`
	ExpectedPlanHash        string                           `json:"expectedPlanHash"`
	IdempotencyKey          string                           `json:"idempotencyKey"`
}

func decodeApprovalCreateRequest(r *http.Request) (client.ApprovalCreateRequest, *client.PromotionOverrideRequest, *promotionAPIError) {
	var raw approvalCreateRequestJSON
	defer r.Body.Close()
	body, err := io.ReadAll(io.LimitReader(r.Body, promotionPlanMaxBody+1))
	if err != nil {
		return client.ApprovalCreateRequest{}, nil, promotionErr(http.StatusBadRequest, "invalid_request", "invalid request body: %v", err)
	}
	if int64(len(body)) > promotionPlanMaxBody {
		return client.ApprovalCreateRequest{}, nil, promotionErr(http.StatusBadRequest, "invalid_request", "request body exceeds %d bytes", promotionPlanMaxBody)
	}
	if len(bytes.TrimSpace(body)) == 0 {
		return client.ApprovalCreateRequest{}, nil, promotionErr(http.StatusBadRequest, "invalid_request", "request body is required")
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&raw); err != nil {
		return client.ApprovalCreateRequest{}, nil, promotionErr(http.StatusBadRequest, "invalid_request", "invalid request body: %v", err)
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		if err == nil {
			return client.ApprovalCreateRequest{}, nil, promotionErr(http.StatusBadRequest, "invalid_request", "request body must contain one JSON object")
		}
		return client.ApprovalCreateRequest{}, nil, promotionErr(http.StatusBadRequest, "invalid_request", "invalid trailing data: %v", err)
	}
	req := client.ApprovalCreateRequest{
		Action:                  raw.Action,
		Source:                  raw.Source,
		Destination:             raw.Destination,
		PromotionID:             raw.PromotionID,
		ValidationPolicy:        raw.ValidationPolicy,
		DownstreamPolicy:        raw.DownstreamPolicy,
		AllowEmpty:              raw.AllowEmpty,
		ExpectedDestinationHead: raw.ExpectedDestinationHead,
		ExpectedPlanHash:        raw.ExpectedPlanHash,
		IdempotencyKey:          raw.IdempotencyKey,
	}
	if req.IdempotencyKey == "" {
		req.IdempotencyKey = strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	}
	if req.Action == "" {
		req.Action = promotion.ActionPromote
	}
	if req.Action != promotion.ActionPromote && req.Action != promotion.ActionRollback {
		return req, nil, promotionErr(http.StatusBadRequest, "invalid_request", "action must be %q or %q", promotion.ActionPromote, promotion.ActionRollback)
	}
	if strings.TrimSpace(req.Destination) == "" {
		return req, nil, promotionErr(http.StatusBadRequest, "invalid_request", "destination is required")
	}
	if req.Action == promotion.ActionPromote {
		if strings.TrimSpace(req.Source) == "" {
			return req, nil, promotionErr(http.StatusBadRequest, "invalid_request", "source is required")
		}
		if req.PromotionID != "" {
			return req, nil, promotionErr(http.StatusBadRequest, "invalid_request", "promotionId is only valid for rollback")
		}
	} else {
		if strings.TrimSpace(req.Source) != "" {
			return req, nil, promotionErr(http.StatusBadRequest, "invalid_request", "source is not valid for rollback")
		}
		if req.PromotionID != "" && !validPromotionID(req.PromotionID) {
			return req, nil, promotionErr(http.StatusBadRequest, "invalid_request", "promotionId must be a promo- promotion record id")
		}
	}
	policy, err := promotion.NormalizeValidationPolicy(req.ValidationPolicy)
	if err != nil {
		return req, nil, promotionErr(http.StatusBadRequest, "invalid_validation_policy", "%s", err.Error())
	}
	if strings.TrimSpace(req.ValidationPolicy) != "" {
		req.ValidationPolicy = policy
	}
	downstreamPolicy, derr := promotion.NormalizeDownstreamPolicy(req.DownstreamPolicy)
	if derr != nil {
		return req, nil, promotionErr(http.StatusBadRequest, "invalid_downstream_policy", "%s", derr.Error())
	}
	if req.Action != promotion.ActionRollback && downstreamPolicy != promotion.DownstreamNone {
		return req, nil, promotionErr(http.StatusBadRequest, "invalid_downstream_policy", "downstreamPolicy is only valid for rollback")
	}
	req.DownstreamPolicy = downstreamPolicy
	override, oerr := promotion.NormalizeOverride(raw.Override)
	if oerr != nil {
		return req, nil, promotionErr(http.StatusBadRequest, "invalid_override", "%s", oerr.Error())
	}
	if override != nil && req.Action != promotion.ActionPromote {
		return req, nil, promotionErr(http.StatusBadRequest, "invalid_override", "promotion override is only valid for promote")
	}
	if req.ExpectedDestinationHead == "" {
		return req, nil, promotionErr(http.StatusBadRequest, "invalid_request", "expectedDestinationHead is required")
	}
	if !store.IsCommitID(req.ExpectedDestinationHead) {
		return req, nil, promotionErr(http.StatusBadRequest, "invalid_request", "expectedDestinationHead must be a 16-hex commit id")
	}
	req.ExpectedDestinationHead = strings.ToLower(req.ExpectedDestinationHead)
	if req.ExpectedPlanHash != "" && !validApprovalHash(req.ExpectedPlanHash) {
		return req, nil, promotionErr(http.StatusBadRequest, "invalid_request", "expectedPlanHash must be a 64-hex lowercase SHA-256 hash")
	}
	if err := promotion.ValidateIdempotencyKey(req.IdempotencyKey); err != nil {
		return req, nil, promotionErr(http.StatusBadRequest, "invalid_idempotency_key", "%s", err.Error())
	}
	return req, override, nil
}

func decodeApprovalDecisionRequest(r *http.Request) (client.ApprovalDecisionRequest, *promotionAPIError) {
	var req client.ApprovalDecisionRequest
	defer r.Body.Close()
	body, err := io.ReadAll(io.LimitReader(r.Body, approvalActionMaxBody+1))
	if err != nil {
		return req, promotionErr(http.StatusBadRequest, "invalid_request", "invalid request body: %v", err)
	}
	if int64(len(body)) > approvalActionMaxBody {
		return req, promotionErr(http.StatusBadRequest, "invalid_request", "request body exceeds %d bytes", approvalActionMaxBody)
	}
	if len(bytes.TrimSpace(body)) == 0 {
		return req, promotionErr(http.StatusBadRequest, "invalid_request", "request body is required")
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		return req, promotionErr(http.StatusBadRequest, "invalid_request", "invalid request body: %v", err)
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		if err == nil {
			return req, promotionErr(http.StatusBadRequest, "invalid_request", "request body must contain one JSON object")
		}
		return req, promotionErr(http.StatusBadRequest, "invalid_request", "invalid trailing data: %v", err)
	}
	if req.IdempotencyKey == "" {
		req.IdempotencyKey = strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	}
	if err := promotion.ValidateIdempotencyKey(req.IdempotencyKey); err != nil {
		return req, promotionErr(http.StatusBadRequest, "invalid_idempotency_key", "%s", err.Error())
	}
	return req, nil
}

func decodeApprovalActionRequest(r *http.Request) (client.ApprovalActionRequest, *promotionAPIError) {
	var req client.ApprovalActionRequest
	defer r.Body.Close()
	body, err := io.ReadAll(io.LimitReader(r.Body, approvalActionMaxBody+1))
	if err != nil {
		return req, promotionErr(http.StatusBadRequest, "invalid_request", "invalid request body: %v", err)
	}
	if int64(len(body)) > approvalActionMaxBody {
		return req, promotionErr(http.StatusBadRequest, "invalid_request", "request body exceeds %d bytes", approvalActionMaxBody)
	}
	if len(bytes.TrimSpace(body)) > 0 {
		dec := json.NewDecoder(bytes.NewReader(body))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&req); err != nil {
			return req, promotionErr(http.StatusBadRequest, "invalid_request", "invalid request body: %v", err)
		}
		var trailing any
		if err := dec.Decode(&trailing); err != io.EOF {
			if err == nil {
				return req, promotionErr(http.StatusBadRequest, "invalid_request", "request body must contain one JSON object")
			}
			return req, promotionErr(http.StatusBadRequest, "invalid_request", "invalid trailing data: %v", err)
		}
	}
	if req.IdempotencyKey == "" {
		req.IdempotencyKey = strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	}
	if req.IdempotencyKey != "" {
		if err := promotion.ValidateIdempotencyKey(req.IdempotencyKey); err != nil {
			return req, promotionErr(http.StatusBadRequest, "invalid_idempotency_key", "%s", err.Error())
		}
	}
	return req, nil
}

// ---- service operations ----

func (d *daemon) createApprovalRequest(req client.ApprovalCreateRequest, override *client.PromotionOverrideRequest, actor approvals.Actor) (client.ApprovalRecord, *promotionAPIError) {
	plan, apiErr := d.buildApprovalPlan(req, override)
	if apiErr != nil {
		return client.ApprovalRecord{}, apiErr
	}
	if req.ExpectedDestinationHead != plan.ExpectedDestinationHead {
		pe := promotionErr(http.StatusConflict, "destination_head_changed",
			"destination branch head changed: expected %s, current %s", req.ExpectedDestinationHead, plan.ExpectedDestinationHead)
		pe.expectedDestinationHead = req.ExpectedDestinationHead
		pe.currentDestinationHead = plan.ExpectedDestinationHead
		return client.ApprovalRecord{}, pe
	}
	if req.ExpectedPlanHash != "" && req.ExpectedPlanHash != plan.PlanHash {
		return client.ApprovalRecord{}, promotionErr(http.StatusConflict, "plan_stale",
			"recomputed plan hash %s does not match expected %s", plan.PlanHash, req.ExpectedPlanHash)
	}
	if !plan.Applyable {
		code, message := promotionRejection(plan.Blocking)
		pe := promotionErr(promotionStatusForCode(code), code, "%s", message)
		pe.blocking = plan.Blocking
		return client.ApprovalRecord{}, pe
	}
	if plan.Approval == nil || !plan.Approval.RequiresApproval {
		return client.ApprovalRecord{}, promotionErr(http.StatusConflict, "approval_not_required", "destination environment policy does not require approval for this plan")
	}
	normActor, aerr := approvals.NormalizeActor(actor)
	if aerr != nil {
		if ref, ok := aerr.(*approvals.Refusal); ok {
			return client.ApprovalRecord{}, approvalRefusalError(ref)
		}
		return client.ApprovalRecord{}, promotionErr(http.StatusForbidden, "approvals_require_identity", "an authenticated requester principal is required")
	}
	canonicalSource := ""
	if plan.Action == promotion.ActionPromote {
		canonicalSource = plan.Source.Ref
	}
	identity := approvals.RequestIdentity{
		Action:                  plan.Action,
		Workspace:               plan.Approval.Workspace,
		Environment:             plan.Approval.Environment,
		PolicySource:            plan.Approval.PolicySource,
		Source:                  canonicalSource,
		Destination:             plan.Destination.Ref,
		PromotionID:             req.PromotionID,
		ExpectedDestinationHead: req.ExpectedDestinationHead,
		ExpectedSourceCommit:    plan.Source.Commit,
		PlanHash:                plan.PlanHash,
		PolicyHash:              plan.Approval.PolicyHash,
		EvidenceDigest:          plan.Approval.EvidenceDigest,
		ValidationPolicy:        plan.ValidationPolicy,
		DownstreamPolicy:        plan.DownstreamPolicy,
		AllowEmpty:              plan.AllowEmpty,
	}
	if override != nil {
		identity.OverrideActor = override.Actor
		identity.OverrideReason = override.Reason
	} else if plan.Validation.Override != nil {
		identity.OverrideActor = plan.Validation.Override.Actor
		identity.OverrideReason = plan.Validation.Override.Reason
	}
	requestHash, err := approvals.RequestHash(identity)
	if err != nil {
		return client.ApprovalRecord{}, promotionErr(http.StatusInternalServerError, "internal_error", "compute approval request hash: %v", err)
	}
	id := approvals.ApprovalID(req.IdempotencyKey)
	rt := d.runtime()
	rt.approvalMu.Lock()
	defer rt.approvalMu.Unlock()
	existing, found, lerr := d.loadApprovalRecord(id)
	if lerr != nil {
		var ref *approvals.Refusal
		if errors.As(lerr, &ref) {
			return client.ApprovalRecord{}, approvalRefusalError(ref)
		}
		return client.ApprovalRecord{}, promotionErr(http.StatusInternalServerError, "persistence_failed", "load approval record: %v", lerr)
	}
	if found {
		if existing.RequestHash != requestHash {
			return client.ApprovalRecord{}, promotionErr(http.StatusConflict, "idempotency_conflict",
				"idempotency key was already used for a different approval request")
		}
		if _, apiErr := d.expireApprovalLocked(&existing); apiErr != nil {
			return client.ApprovalRecord{}, apiErr
		}
		existing.Replayed = true
		return existing, nil
	}
	now := d.approvalTime()
	rec, ref := approvals.PrepareNew(id, req.IdempotencyKey, requestHash, plan, *plan.Approval, normActor, override, plan.Source.Commit, now)
	if ref != nil {
		return client.ApprovalRecord{}, approvalRefusalError(ref)
	}
	if err := d.saveApprovalRecord(&rec); err != nil {
		return client.ApprovalRecord{}, promotionErr(http.StatusInternalServerError, "persistence_failed", "persist approval request: %v", err)
	}
	d.emitApprovalEvent(&rec, "approval.requested", "", &normActor, "", map[string]any{
		"stageCount": len(rec.Stages),
	})
	return rec, nil
}

func (d *daemon) buildApprovalPlan(req client.ApprovalCreateRequest, override *client.PromotionOverrideRequest) (client.PromotionPlan, *promotionAPIError) {
	if req.Action == promotion.ActionRollback {
		destRef, err := promotion.ParseDestinationRef(req.Destination)
		if err != nil {
			return client.PromotionPlan{}, promotionErr(http.StatusBadRequest, "invalid_destination_ref", "%s", err.Error())
		}
		if destRef.Bare {
			return client.PromotionPlan{}, promotionErr(http.StatusBadRequest, "invalid_destination_ref", "rollback destination must be repo@branch")
		}
		return d.buildRollbackPromotionPlan(client.PromotionPlanRequest{
			Action:           promotion.ActionRollback,
			Destination:      req.Destination,
			PromotionID:      req.PromotionID,
			ValidationPolicy: req.ValidationPolicy,
			DownstreamPolicy: req.DownstreamPolicy,
			AllowEmpty:       req.AllowEmpty,
			MaxDiffFiles:     promotion.DefaultMaxDiffFiles,
		}, destRef)
	}
	srcRef, err := promotion.ParseSourceRef(req.Source)
	if err != nil {
		return client.PromotionPlan{}, promotionErr(http.StatusBadRequest, "invalid_source_ref", "%s", err.Error())
	}
	destRef, err := promotion.ParseDestinationRef(req.Destination)
	if err != nil {
		return client.PromotionPlan{}, promotionErr(http.StatusBadRequest, "invalid_destination_ref", "%s", err.Error())
	}
	return d.buildPromotionPlan(client.PromotionPlanRequest{
		Action:           promotion.ActionPromote,
		Source:           req.Source,
		Destination:      req.Destination,
		ValidationPolicy: req.ValidationPolicy,
		DownstreamPolicy: req.DownstreamPolicy,
		AllowEmpty:       req.AllowEmpty,
		MaxDiffFiles:     promotion.DefaultMaxDiffFiles,
		Override:         override,
	}, srcRef, destRef)
}

func (d *daemon) decideApproval(id string, actor approvals.Actor, req client.ApprovalDecisionRequest) (client.ApprovalRecord, *promotionAPIError) {
	reason, apiErr := d.approvalRedactReason(req.Reason)
	if apiErr != nil {
		return client.ApprovalRecord{}, apiErr
	}
	rt := d.runtime()
	rt.approvalMu.Lock()
	defer rt.approvalMu.Unlock()
	rec, ok, err := d.loadApprovalRecord(id)
	if err != nil {
		var ref *approvals.Refusal
		if errors.As(err, &ref) {
			return client.ApprovalRecord{}, approvalRefusalError(ref)
		}
		return client.ApprovalRecord{}, promotionErr(http.StatusInternalServerError, "persistence_failed", "load approval %q: %v", id, err)
	}
	if !ok {
		return client.ApprovalRecord{}, promotionErr(http.StatusNotFound, "approval_not_found", "approval %q not found", id)
	}
	if _, apiErr := d.expireApprovalLocked(&rec); apiErr != nil {
		return client.ApprovalRecord{}, apiErr
	}
	now := d.approvalTime()
	updated, result, ref := approvals.ApplyDecision(rec, actor, req.Stage, req.Decision, reason, req.IdempotencyKey, now)
	if ref != nil {
		return client.ApprovalRecord{}, approvalRefusalError(ref)
	}
	if result.Replayed {
		updated.Replayed = true
		return updated, nil
	}
	if err := d.saveApprovalRecord(&updated); err != nil {
		return client.ApprovalRecord{}, promotionErr(http.StatusInternalServerError, "persistence_failed", "persist approval decision: %v", err)
	}
	decision, _ := approvals.NormalizeDecision(req.Decision)
	for _, eventType := range result.Events {
		key := fmt.Sprintf("approval:%s:%s", updated.ID, eventType)
		extra := map[string]any{}
		if strings.HasPrefix(eventType, "approval.stage.") {
			key = fmt.Sprintf("approval:%s:stage:%s:%s:%s", updated.ID, req.Stage, actor.ID, req.IdempotencyKey)
			extra["stage"] = req.Stage
			extra["decision"] = decision
			extra["principal"] = actor.ID
			if reason != "" {
				extra["reason"] = reason
			}
		} else if eventType == "approval.rejected" && reason != "" {
			extra["reason"] = reason
		}
		d.emitApprovalEvent(&updated, eventType, key, &actor, reason, extra)
	}
	return updated, nil
}

func (d *daemon) inspectApproval(id string) (client.ApprovalRecord, *promotionAPIError) {
	rt := d.runtime()
	rt.approvalMu.Lock()
	defer rt.approvalMu.Unlock()
	rec, ok, err := d.loadApprovalRecord(id)
	if err != nil {
		var ref *approvals.Refusal
		if errors.As(err, &ref) {
			return client.ApprovalRecord{}, approvalRefusalError(ref)
		}
		return client.ApprovalRecord{}, promotionErr(http.StatusInternalServerError, "persistence_failed", "load approval %q: %v", id, err)
	}
	if !ok {
		return client.ApprovalRecord{}, promotionErr(http.StatusNotFound, "approval_not_found", "approval %q not found", id)
	}
	if _, apiErr := d.expireApprovalLocked(&rec); apiErr != nil {
		return client.ApprovalRecord{}, apiErr
	}
	return rec, nil
}

type approvalListFilter struct {
	Status      string
	Action      string
	Destination string
	Workspace   string
	Environment string
	Limit       int
}

func (d *daemon) listApprovals(filter approvalListFilter) (client.ApprovalList, *promotionAPIError) {
	rt := d.runtime()
	rt.approvalMu.Lock()
	defer rt.approvalMu.Unlock()
	recs, err := d.allApprovalRecordsLocked()
	if err != nil {
		var ref *approvals.Refusal
		if errors.As(err, &ref) {
			return client.ApprovalList{}, approvalRefusalError(ref)
		}
		return client.ApprovalList{}, promotionErr(http.StatusInternalServerError, "persistence_failed", "list approvals: %v", err)
	}
	filtered := make([]client.ApprovalRecord, 0, len(recs))
	for i := range recs {
		rec := recs[i]
		if _, apiErr := d.expireApprovalLocked(&rec); apiErr != nil {
			return client.ApprovalList{}, apiErr
		}
		if filter.Status != "" && rec.Status != filter.Status {
			continue
		}
		if filter.Action != "" && rec.Action != filter.Action {
			continue
		}
		if filter.Destination != "" && rec.Destination.Ref != filter.Destination {
			continue
		}
		if filter.Workspace != "" && rec.Workspace != filter.Workspace {
			continue
		}
		if filter.Environment != "" && rec.Environment != filter.Environment {
			continue
		}
		rec.Replayed = false
		filtered = append(filtered, rec)
	}
	sort.SliceStable(filtered, func(i, j int) bool {
		ti, tj := promotionTime(filtered[i].CreatedAt), promotionTime(filtered[j].CreatedAt)
		if !ti.Equal(tj) {
			return ti.After(tj)
		}
		return filtered[i].ID < filtered[j].ID
	})
	limit := filter.Limit
	if limit < 1 || limit > approvalListMaxLimit {
		limit = approvalListDefaultLimit
	}
	truncated := len(filtered) > limit
	if truncated {
		filtered = filtered[:limit]
	}
	return client.ApprovalList{SchemaVersion: client.ApprovalSchemaVersion, Approvals: filtered, Truncated: truncated}, nil
}

func (d *daemon) cancelApproval(id string, actor approvals.Actor, reason string) (client.ApprovalRecord, *promotionAPIError) {
	rt := d.runtime()
	rt.approvalMu.Lock()
	defer rt.approvalMu.Unlock()
	rec, ok, err := d.loadApprovalRecord(id)
	if err != nil {
		var ref *approvals.Refusal
		if errors.As(err, &ref) {
			return client.ApprovalRecord{}, approvalRefusalError(ref)
		}
		return client.ApprovalRecord{}, promotionErr(http.StatusInternalServerError, "persistence_failed", "load approval %q: %v", id, err)
	}
	if !ok {
		return client.ApprovalRecord{}, promotionErr(http.StatusNotFound, "approval_not_found", "approval %q not found", id)
	}
	if _, apiErr := d.expireApprovalLocked(&rec); apiErr != nil {
		return client.ApprovalRecord{}, apiErr
	}
	if rec.Status == client.ApprovalStatusExpired {
		return client.ApprovalRecord{}, promotionErr(http.StatusConflict, "approval_expired", "approval %s has expired", id)
	}
	if rec.Status == client.ApprovalStatusCancelled {
		if err := approvals.AuthorizeCancel(rec, actor); err != nil {
			return client.ApprovalRecord{}, approvalRefusalError(err)
		}
		rec.Replayed = true
		return rec, nil
	}
	updated, ref := approvals.Cancel(rec, actor, reason, d.approvalTime())
	if ref != nil {
		return client.ApprovalRecord{}, approvalRefusalError(ref)
	}
	if err := d.saveApprovalRecord(&updated); err != nil {
		return client.ApprovalRecord{}, promotionErr(http.StatusInternalServerError, "persistence_failed", "persist approval cancellation: %v", err)
	}
	extra := map[string]any{}
	if reason != "" {
		extra["reason"] = reason
	}
	d.emitApprovalEvent(&updated, "approval.cancelled", "", &actor, reason, extra)
	return updated, nil
}

func (d *daemon) revokeApproval(id string, actor approvals.Actor, reason string) (client.ApprovalRecord, *promotionAPIError) {
	rt := d.runtime()
	rt.approvalMu.Lock()
	defer rt.approvalMu.Unlock()
	rec, ok, err := d.loadApprovalRecord(id)
	if err != nil {
		var ref *approvals.Refusal
		if errors.As(err, &ref) {
			return client.ApprovalRecord{}, approvalRefusalError(ref)
		}
		return client.ApprovalRecord{}, promotionErr(http.StatusInternalServerError, "persistence_failed", "load approval %q: %v", id, err)
	}
	if !ok {
		return client.ApprovalRecord{}, promotionErr(http.StatusNotFound, "approval_not_found", "approval %q not found", id)
	}
	if _, apiErr := d.expireApprovalLocked(&rec); apiErr != nil {
		return client.ApprovalRecord{}, apiErr
	}
	if rec.Status == client.ApprovalStatusExpired {
		return client.ApprovalRecord{}, promotionErr(http.StatusConflict, "approval_expired", "approval %s has expired", id)
	}
	if rec.Status == client.ApprovalStatusRevoked {
		if err := approvals.AuthorizeRevoke(rec, actor); err != nil {
			return client.ApprovalRecord{}, approvalRefusalError(err)
		}
		rec.Replayed = true
		return rec, nil
	}
	updated, ref := approvals.Revoke(rec, actor, reason, d.approvalTime())
	if ref != nil {
		return client.ApprovalRecord{}, approvalRefusalError(ref)
	}
	if err := d.saveApprovalRecord(&updated); err != nil {
		return client.ApprovalRecord{}, promotionErr(http.StatusInternalServerError, "persistence_failed", "persist approval revocation: %v", err)
	}
	extra := map[string]any{}
	if reason != "" {
		extra["reason"] = reason
	}
	d.emitApprovalEvent(&updated, "approval.revoked", "", &actor, reason, extra)
	return updated, nil
}

// ---- redaction, events, persistence ----

func (d *daemon) approvalSecretValues() []string {
	seen := map[string]bool{}
	var out []string
	add := func(v string) {
		if v != "" && !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	for _, v := range d.eventSecretValues() {
		add(v)
	}
	add(d.auth.Password)
	sort.SliceStable(out, func(i, j int) bool {
		if len(out[i]) != len(out[j]) {
			return len(out[i]) > len(out[j])
		}
		return out[i] < out[j]
	})
	return out
}

func (d *daemon) approvalRedactReason(raw string) (string, *promotionAPIError) {
	norm, ref := approvals.NormalizeReason(raw)
	if ref != nil {
		return "", approvalRefusalError(ref)
	}
	if norm == "" {
		return "", nil
	}
	redacted := events.RedactText(norm, d.approvalSecretValues())
	if redacted != "" {
		if again, ref := approvals.NormalizeReason(redacted); ref != nil {
			return "", approvalRefusalError(ref)
		} else {
			redacted = again
		}
	}
	return redacted, nil
}

func (d *daemon) emitApprovalEvent(rec *client.ApprovalRecord, typeName, idempotencyKey string, actor *approvals.Actor, reason string, extra map[string]any) {
	if d == nil || d.state == "" || rec == nil || rec.ID == "" {
		return
	}
	subj := events.Subject{Kind: "approval", ID: rec.ID, Repo: rec.Destination.Repo, Branch: rec.Destination.Branch, Commit: rec.ResultRevision}
	key := idempotencyKey
	if key == "" {
		key = "approval:" + rec.ID + ":" + typeName
	}
	if d.eventSeen(typeName, subj, key) {
		return
	}
	data := map[string]any{
		"approvalId":  rec.ID,
		"action":      rec.Action,
		"status":      rec.Status,
		"destination": rec.Destination.Ref,
	}
	if rec.PolicyHash != "" {
		data["policyHash"] = rec.PolicyHash
	}
	if rec.ApprovalHash != "" {
		data["approvalHash"] = rec.ApprovalHash
	}
	if reason != "" {
		data["reason"] = events.RedactText(reason, d.approvalSecretValues())
	}
	for k, v := range extra {
		if k == "reason" {
			if s, ok := v.(string); ok {
				v = events.RedactText(s, d.approvalSecretValues())
			}
		}
		data[k] = v
	}
	var evActor *events.Actor
	if actor != nil && strings.TrimSpace(actor.ID) != "" {
		kind := actor.Kind
		if kind == "" {
			kind = approvals.ActorOperator
		}
		evActor = &events.Actor{Kind: kind, ID: actor.ID, Principal: actor.ID}
	}
	d.emitEventBestEffort(events.Emission{
		Type:           typeName,
		OccurredAt:     d.approvalTime(),
		Workspace:      rec.Workspace,
		Environment:    rec.Environment,
		Subject:        subj,
		Actor:          evActor,
		Data:           data,
		IdempotencyKey: key,
	})
}

func (d *daemon) approvalsDir() string {
	return filepath.Join(d.state, stateinventory.RootApprovals)
}

func (d *daemon) approvalRecordPath(id string) string {
	return filepath.Join(d.approvalsDir(), id+".json")
}

func (d *daemon) saveApprovalRecord(rec *client.ApprovalRecord) error {
	if rec == nil || !approvals.ValidID(rec.ID) {
		return fmt.Errorf("invalid approval record id")
	}
	out := *rec
	out.Replayed = false
	approvals.NormalizeRecord(&out)
	b, err := json.MarshalIndent(&out, "", "  ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	dir := d.approvalsDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".tmp-approval-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if _, err := f.Write(b); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Chmod(0o644); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, d.approvalRecordPath(rec.ID))
}

func (d *daemon) loadApprovalRecord(id string) (client.ApprovalRecord, bool, error) {
	if !approvals.ValidID(id) {
		return client.ApprovalRecord{}, false, nil
	}
	b, err := os.ReadFile(d.approvalRecordPath(id))
	if err != nil {
		if os.IsNotExist(err) {
			return client.ApprovalRecord{}, false, nil
		}
		return client.ApprovalRecord{}, false, err
	}
	var rec client.ApprovalRecord
	if err := json.Unmarshal(b, &rec); err != nil {
		return client.ApprovalRecord{}, false, fmt.Errorf("decode approval %s: %w", id, err)
	}
	if rec.ID != id {
		return client.ApprovalRecord{}, false, &approvals.Refusal{
			Code:    "approval_evidence_unavailable",
			Message: fmt.Sprintf("approval record %s has mismatched id %q", id, rec.ID),
		}
	}
	if ref := approvals.ValidateRecord(rec); ref != nil {
		return client.ApprovalRecord{}, false, ref
	}
	approvals.NormalizeRecord(&rec)
	return rec, true, nil
}

func (d *daemon) allApprovalRecordsLocked() ([]client.ApprovalRecord, error) {
	entries, err := os.ReadDir(d.approvalsDir())
	if err != nil {
		if os.IsNotExist(err) {
			return []client.ApprovalRecord{}, nil
		}
		return nil, err
	}
	out := make([]client.ApprovalRecord, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		id := strings.TrimSuffix(e.Name(), ".json")
		if !approvals.ValidID(id) {
			continue
		}
		rec, ok, err := d.loadApprovalRecord(id)
		if err != nil {
			return nil, err
		}
		if ok {
			out = append(out, rec)
		}
	}
	return out, nil
}

// approvalHealthForEnvironment derives bounded approval counts for one
// workspace environment. Missing or unreadable approval state is reported as
// an explicit warning, never fabricated as zero.
func (d *daemon) approvalHealthForEnvironment(wsName, envName string, now time.Time) *client.WorkspaceApprovalHealth {
	h := &client.WorkspaceApprovalHealth{SchemaVersion: client.ApprovalSchemaVersion, PolicyWarnings: []string{}}
	if d.state == "" {
		h.PolicyWarnings = append(h.PolicyWarnings, "approval state is unavailable")
		return h
	}
	rt := d.runtime()
	rt.approvalMu.Lock()
	defer rt.approvalMu.Unlock()
	recs, err := d.allApprovalRecordsLocked()
	if err != nil {
		h.PolicyWarnings = append(h.PolicyWarnings, fmt.Sprintf("approval state is unavailable: %v", err))
		return h
	}
	var oldest time.Time
	for i := range recs {
		rec := recs[i]
		if _, apiErr := d.expireApprovalLocked(&rec); apiErr != nil {
			h.PolicyWarnings = append(h.PolicyWarnings, apiErr.message)
			continue
		}
		if rec.Workspace != wsName || rec.Environment != envName {
			if !(rec.Workspace == "" && wsName == client.DefaultWorkspaceName && envName == client.DefaultEnvironmentName) {
				continue
			}
		}
		switch rec.Status {
		case client.ApprovalStatusPending:
			h.Pending++
			if t := promotionTime(rec.CreatedAt); !t.IsZero() && (oldest.IsZero() || t.Before(oldest)) {
				oldest = t
			}
		case client.ApprovalStatusApproved:
			h.Approved++
		case client.ApprovalStatusConsumed:
			h.Consumed++
		case client.ApprovalStatusRejected:
			h.Rejected++
		case client.ApprovalStatusCancelled:
			h.Cancelled++
		case client.ApprovalStatusExpired:
			h.Expired++
		case client.ApprovalStatusInvalidated:
			h.Invalidated++
		case client.ApprovalStatusRevoked:
			h.Revoked++
		}
	}
	if !oldest.IsZero() {
		h.OldestPendingCreatedAt = oldest.UTC().Format(time.RFC3339Nano)
		age := now.Sub(oldest)
		if age < 0 {
			age = 0
		}
		secs := int64(age.Seconds())
		h.OldestPendingAgeSeconds = &secs
	}
	return h
}

// reconcileApprovalRecords lazily applies TTL expiry to persisted pending or
// approved requests at startup. Expiry is terminal and never mutates branch
// state; a missed timer can never leave an expired approval usable.
func (d *daemon) reconcileApprovalRecords() {
	if d == nil || d.state == "" {
		return
	}
	rt := d.runtime()
	rt.approvalMu.Lock()
	defer rt.approvalMu.Unlock()
	recs, err := d.allApprovalRecordsLocked()
	if err != nil {
		log.Printf("approval recovery: list records: %v", err)
		return
	}
	for i := range recs {
		rec := recs[i]
		if _, apiErr := d.expireApprovalLocked(&rec); apiErr != nil {
			log.Printf("approval recovery %s: %s", rec.ID, apiErr.message)
		}
	}
}

func (d *daemon) expireApprovalLocked(rec *client.ApprovalRecord) (bool, *promotionAPIError) {
	if !approvals.Expire(rec, d.approvalTime()) {
		return false, nil
	}
	if err := d.saveApprovalRecord(rec); err != nil {
		return false, promotionErr(http.StatusInternalServerError, "persistence_failed", "persist approval expiry: %v", err)
	}
	d.emitApprovalEvent(rec, "approval.expired", "", nil, "", map[string]any{"reason": "ttl_elapsed"})
	return true, nil
}
