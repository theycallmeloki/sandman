package main

// Dataset promotion apply, audit manifest, and reconciliation
// (POST /api/v1/promotions plus inspect/by-key/list reads). See
// docs/adr/0004-dataset-promotion.md and docs/guides/promotion.md.
//
// Apply is a guarded, idempotent destination branch CAS:
//   - strict request/key/ref/plan/precondition validation;
//   - deterministic promotion id and request hash from the idempotency key;
//   - durable intent record (status=open) with the full reviewed plan
//     snapshot before any ref mutation;
//   - store.RetargetBranchExpected under the store write lock (expected-head
//     CAS on the destination branch in the same repository);
//   - durable delivery intent/consume through the existing publication
//     journal (exactly once per (repo, branch, resultRevision));
//   - terminal immutable audit manifest under <state>/promotions/<id>.json.
//
// Same-key retries and startup/same-key reconciliation never compensate an
// applied CAS and never replay a delivery. Rollback apply is handled by
// separate rollback handlers; this file rejects non-promote actions cleanly.

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"sandman/client"
	"sandman/internal/approvals"
	"sandman/internal/promotion"
	"sandman/internal/stateinventory"
	"sandman/internal/store"
)

const (
	promotionListDefaultLimit = 50
	promotionListMaxLimit     = 200
)

// ---- HTTP handlers ----

// promotionRequestSameOrigin rejects browser-initiated cross-origin apply
// requests. Non-browser clients (CLI/SDK) send neither Origin nor
// Sec-Fetch-Site and remain allowed; same-origin browser requests carry a
// matching Origin/Host. This is CSRF protection layered on top of Basic Auth.
func promotionRequestSameOrigin(r *http.Request) bool {
	if site := strings.ToLower(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site"))); site != "" {
		if site != "same-origin" && site != "none" {
			return false
		}
	}
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin == "" {
		return true
	}
	if origin == "null" {
		return false
	}
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" {
		return false
	}
	return strings.EqualFold(u.Host, r.Host)
}

func (d *daemon) promotionApplyH(w http.ResponseWriter, r *http.Request) {
	if !promotionRequestSameOrigin(r) {
		writePromotionError(w, promotionErr(http.StatusForbidden, "forbidden", "cross-origin promotion apply is not allowed"))
		return
	}
	req, override, apiErr := decodePromotionApplyRequest(r)
	if apiErr != nil {
		writePromotionError(w, apiErr)
		return
	}
	rec, apiErr := d.applyPromotionRequest(req, override)
	if apiErr != nil {
		writePromotionError(w, apiErr)
		return
	}
	writeJSON(w, rec)
}

func (d *daemon) promotionInspectH(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	rec, ok, err := d.loadPromotionRecord(id)
	if err != nil {
		writePromotionError(w, promotionErr(http.StatusInternalServerError, "persistence_failed", "load promotion %q: %v", id, err))
		return
	}
	if !ok {
		writePromotionError(w, promotionErr(http.StatusNotFound, "promotion_not_found", "promotion %q not found", id))
		return
	}
	rec.Replayed = false
	writeJSON(w, rec)
}

func (d *daemon) promotionByKeyH(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	if err := promotion.ValidateIdempotencyKey(key); err != nil {
		writePromotionError(w, promotionErr(http.StatusBadRequest, "invalid_idempotency_key", "%s", err.Error()))
		return
	}
	id := promotion.PromotionID(key)
	rec, ok, err := d.reconcilePromotionByID(id)
	if err != nil {
		writePromotionError(w, promotionErr(http.StatusInternalServerError, "persistence_failed", "reconcile promotion %q: %v", id, err))
		return
	}
	if !ok {
		writePromotionError(w, promotionErr(http.StatusNotFound, "promotion_not_found", "no promotion found for idempotency key"))
		return
	}
	rec.Replayed = false
	writeJSON(w, rec)
}

// reconcilePromotionByID loads one record and reconciles it if it is still
// transient (open/applied). Lost-response discovery via by-key observes the
// terminal outcome after ensuring the delivery exactly once.
func (d *daemon) reconcilePromotionByID(id string) (client.PromotionRecord, bool, error) {
	rt := d.runtime()
	rt.branchRetargetMu.Lock()
	defer rt.branchRetargetMu.Unlock()
	rec, ok, err := d.loadPromotionRecord(id)
	if err != nil || !ok {
		return rec, ok, err
	}
	if rec.Status == promotion.StatusOpen || rec.Status == promotion.StatusApplied {
		if apiErr := d.reconcilePromotionRecordLocked(&rec); apiErr != nil {
			return rec, true, errors.New(apiErr.message)
		}
	}
	rec.Replayed = false
	return rec, true, nil
}

func (d *daemon) promotionListH(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	destination := q.Get("destination")
	status := q.Get("status")
	limit := promotionListDefaultLimit
	if raw := q.Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > promotionListMaxLimit {
			writePromotionError(w, promotionErr(http.StatusBadRequest, "invalid_request", "limit must be between 1 and %d", promotionListMaxLimit))
			return
		}
		limit = n
	}
	recs, err := d.allPromotionRecords()
	if err != nil {
		writePromotionError(w, promotionErr(http.StatusInternalServerError, "persistence_failed", "list promotions: %v", err))
		return
	}
	filtered := make([]client.PromotionRecord, 0, len(recs))
	for _, rec := range recs {
		if destination != "" && rec.Destination.Ref != destination {
			continue
		}
		if status != "" && rec.Status != status {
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
	truncated := len(filtered) > limit
	if truncated {
		filtered = filtered[:limit]
	}
	writeJSON(w, client.PromotionList{
		SchemaVersion: promotion.SchemaVersion,
		Promotions:    filtered,
		Truncated:     truncated,
	})
}

func promotionTime(raw string) time.Time {
	if raw == "" {
		return time.Time{}
	}
	if t, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		return t
	}
	return time.Time{}
}

// ---- strict request decoding ----

type promotionApplyRequestJSON struct {
	Action                  string                           `json:"action"`
	Source                  string                           `json:"source"`
	Destination             string                           `json:"destination"`
	PromotionID             string                           `json:"promotionId"`
	ExpectedDestinationHead string                           `json:"expectedDestinationHead"`
	ExpectedSourceCommit    string                           `json:"expectedSourceCommit"`
	ExpectedPlanHash        string                           `json:"expectedPlanHash"`
	ValidationPolicy        string                           `json:"validationPolicy"`
	DownstreamPolicy        string                           `json:"downstreamPolicy"`
	AllowEmpty              bool                             `json:"allowEmpty"`
	IdempotencyKey          string                           `json:"idempotencyKey"`
	Override                *client.PromotionOverrideRequest `json:"override"`
	ApprovalID              string                           `json:"approvalId"`
	ExpectedApprovalHash    string                           `json:"expectedApprovalHash"`
}

func decodePromotionApplyRequest(r *http.Request) (client.PromotionApplyRequest, *client.PromotionOverrideRequest, *promotionAPIError) {
	var raw promotionApplyRequestJSON
	defer r.Body.Close()
	body, err := io.ReadAll(io.LimitReader(r.Body, promotionPlanMaxBody+1))
	if err != nil {
		return client.PromotionApplyRequest{}, nil, promotionErr(http.StatusBadRequest, "invalid_request", "invalid request body: %v", err)
	}
	if int64(len(body)) > promotionPlanMaxBody {
		return client.PromotionApplyRequest{}, nil, promotionErr(http.StatusBadRequest, "invalid_request", "request body exceeds %d bytes", promotionPlanMaxBody)
	}
	if len(bytes.TrimSpace(body)) == 0 {
		return client.PromotionApplyRequest{}, nil, promotionErr(http.StatusBadRequest, "invalid_request", "request body is required")
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&raw); err != nil {
		return client.PromotionApplyRequest{}, nil, promotionErr(http.StatusBadRequest, "invalid_request", "invalid request body: %v", err)
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		if err == nil {
			return client.PromotionApplyRequest{}, nil, promotionErr(http.StatusBadRequest, "invalid_request", "request body must contain one JSON object")
		}
		return client.PromotionApplyRequest{}, nil, promotionErr(http.StatusBadRequest, "invalid_request", "invalid trailing data: %v", err)
	}
	req := client.PromotionApplyRequest{
		Action:                  raw.Action,
		Source:                  raw.Source,
		Destination:             raw.Destination,
		PromotionID:             raw.PromotionID,
		ExpectedDestinationHead: raw.ExpectedDestinationHead,
		ExpectedSourceCommit:    raw.ExpectedSourceCommit,
		ExpectedPlanHash:        raw.ExpectedPlanHash,
		ValidationPolicy:        raw.ValidationPolicy,
		DownstreamPolicy:        raw.DownstreamPolicy,
		AllowEmpty:              raw.AllowEmpty,
		IdempotencyKey:          raw.IdempotencyKey,
		ApprovalID:              raw.ApprovalID,
		ExpectedApprovalHash:    raw.ExpectedApprovalHash,
	}
	if req.ApprovalID != "" && !approvals.ValidID(req.ApprovalID) {
		return req, nil, promotionErr(http.StatusBadRequest, "invalid_request", "approvalId must be an approval- approval record id")
	}
	if req.ExpectedApprovalHash != "" {
		if !validApprovalHash(req.ExpectedApprovalHash) {
			return req, nil, promotionErr(http.StatusBadRequest, "invalid_request", "expectedApprovalHash must be a 64-hex lowercase SHA-256 hash")
		}
		if req.ApprovalID == "" {
			return req, nil, promotionErr(http.StatusBadRequest, "invalid_request", "expectedApprovalHash requires approvalId")
		}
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
	if err := promotion.ValidateIdempotencyKey(req.IdempotencyKey); err != nil {
		return req, nil, promotionErr(http.StatusBadRequest, "invalid_idempotency_key", "%s", err.Error())
	}
	if req.ExpectedDestinationHead == "" {
		return req, nil, promotionErr(http.StatusBadRequest, "invalid_request", "expectedDestinationHead is required")
	}
	if !store.IsCommitID(req.ExpectedDestinationHead) {
		return req, nil, promotionErr(http.StatusBadRequest, "invalid_request", "expectedDestinationHead must be a 16-hex commit id")
	}
	req.ExpectedDestinationHead = strings.ToLower(req.ExpectedDestinationHead)
	if req.ExpectedSourceCommit != "" {
		if !store.IsCommitID(req.ExpectedSourceCommit) {
			return req, nil, promotionErr(http.StatusBadRequest, "invalid_request", "expectedSourceCommit must be a 16-hex commit id")
		}
		req.ExpectedSourceCommit = strings.ToLower(req.ExpectedSourceCommit)
	}
	if req.ExpectedPlanHash != "" {
		if len(req.ExpectedPlanHash) != 64 || req.ExpectedPlanHash != strings.ToLower(req.ExpectedPlanHash) {
			return req, nil, promotionErr(http.StatusBadRequest, "invalid_request", "expectedPlanHash must be a 64-hex lowercase SHA-256 hash")
		}
		if _, err := hex.DecodeString(req.ExpectedPlanHash); err != nil {
			return req, nil, promotionErr(http.StatusBadRequest, "invalid_request", "expectedPlanHash must be a 64-hex lowercase SHA-256 hash")
		}
	}
	policy, err := promotion.NormalizeRequestValidationPolicy(req.ValidationPolicy)
	if err != nil {
		return req, nil, promotionErr(http.StatusBadRequest, "invalid_validation_policy", "%s", err.Error())
	}
	req.ValidationPolicy = policy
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
	return req, override, nil
}

// ---- apply orchestration ----

func (d *daemon) applyPromotionRequest(req client.PromotionApplyRequest, override *client.PromotionOverrideRequest) (client.PromotionRecord, *promotionAPIError) {
	normOverride, oerr := promotion.NormalizeOverride(override)
	if oerr != nil {
		return client.PromotionRecord{}, promotionErr(http.StatusBadRequest, "invalid_override", "%s", oerr.Error())
	}
	if req.Action == promotion.ActionRollback {
		if normOverride != nil {
			return client.PromotionRecord{}, promotionErr(http.StatusBadRequest, "invalid_override", "promotion override is only valid for promote")
		}
		return d.applyRollbackPromotion(req)
	}
	srcRef, err := promotion.ParseSourceRef(req.Source)
	if err != nil {
		return client.PromotionRecord{}, promotionErr(http.StatusBadRequest, "invalid_source_ref", "%s", err.Error())
	}
	destRef, err := promotion.ParseDestinationRef(req.Destination)
	if err != nil {
		return client.PromotionRecord{}, promotionErr(http.StatusBadRequest, "invalid_destination_ref", "%s", err.Error())
	}
	policyRes, policyErr := d.resolvePromotionEnvironmentPolicy(
		d.promotionPolicyRepo(srcRef, destRef), req.ValidationPolicy, req.AllowEmpty, normOverride != nil)
	if policyErr != nil {
		return client.PromotionRecord{}, policyErr
	}
	req.ValidationPolicy = policyRes.ValidationPolicy
	req.AllowEmpty = policyRes.AllowEmpty
	canonicalSource := srcRef.Ref
	if srcRef.Repo != "" {
		canonicalSource = srcRef.Repo + "@" + srcRef.Ref
	}
	canonicalDestination := destRef.Branch
	if destRef.Repo != "" {
		canonicalDestination = destRef.Repo + "@" + destRef.Branch
	} else if srcRef.Repo != "" {
		canonicalDestination = srcRef.Repo + "@" + destRef.Branch
	}
	identity := promotion.RequestIdentity{
		Action:                  promotion.ActionPromote,
		Source:                  canonicalSource,
		Destination:             canonicalDestination,
		PromotionID:             req.PromotionID,
		ExpectedDestinationHead: req.ExpectedDestinationHead,
		ExpectedSourceCommit:    req.ExpectedSourceCommit,
		ExpectedPlanHash:        req.ExpectedPlanHash,
		ValidationPolicy:        req.ValidationPolicy,
		AllowEmpty:              req.AllowEmpty,
		ApprovalID:              req.ApprovalID,
		ExpectedApprovalHash:    req.ExpectedApprovalHash,
	}
	if normOverride != nil {
		identity.OverrideActor = normOverride.Actor
		identity.OverrideReason = normOverride.Reason
	}
	requestHash, err := promotion.RequestHash(identity)
	if err != nil {
		return client.PromotionRecord{}, promotionErr(http.StatusInternalServerError, "internal_error", "compute request hash: %v", err)
	}
	promoID := promotion.PromotionID(req.IdempotencyKey)

	// Serialize the branch-mutation lifecycle with existing retargets and
	// other promotions; the store CAS still serializes against commit
	// finalization under the store write lock.
	rt := d.runtime()
	rt.branchRetargetMu.Lock()
	defer rt.branchRetargetMu.Unlock()

	existing, found, err := d.loadPromotionRecord(promoID)
	if err != nil {
		return client.PromotionRecord{}, promotionErr(http.StatusInternalServerError, "persistence_failed", "load promotion record: %v", err)
	}
	if found {
		if existing.RequestHash != requestHash {
			pe := promotionErr(http.StatusConflict, "idempotency_conflict",
				"idempotency key was already used for a different promotion request")
			pe.promotionID = promoID
			pe.idempotencyKey = req.IdempotencyKey
			return client.PromotionRecord{}, pe
		}
		return d.handleExistingPromotionLocked(existing, req)
	}
	return d.applyNewPromotionLocked(req, srcRef, destRef, requestHash, promoID, normOverride, policyRes)
}

// promotionPolicyRepo resolves the destination repository whose environment
// policy governs a promotion request. Explicit destination repositories win,
// then the parsed source repository, and an explicit source commit id is
// resolved only to bind a bare destination branch to its repository.
func (d *daemon) promotionPolicyRepo(srcRef promotion.SourceRef, destRef promotion.DestinationRef) string {
	if destRef.Repo != "" {
		return destRef.Repo
	}
	if srcRef.Repo != "" {
		return srcRef.Repo
	}
	if srcRef.ExplicitCommit && srcRef.Ref != "" && d.store != nil {
		if rec, err := d.store.LoadCommitByID(srcRef.Ref); err == nil && rec != nil {
			return rec.Repo
		}
	}
	return ""
}

func (d *daemon) handleExistingPromotionLocked(existing client.PromotionRecord, req client.PromotionApplyRequest) (client.PromotionRecord, *promotionAPIError) {
	rec := existing
	if rec.Status == promotion.StatusOpen || rec.Status == promotion.StatusApplied {
		if apiErr := d.reconcilePromotionRecordLocked(&rec); apiErr != nil {
			return client.PromotionRecord{}, apiErr
		}
	}
	switch rec.Status {
	case promotion.StatusCompleted, promotion.StatusNoop:
		rec.Replayed = true
		return rec, nil
	case promotion.StatusRejected, promotion.StatusConflict, promotion.StatusAborted:
		return client.PromotionRecord{}, d.promotionAPIErrorFromRecord(&rec, true)
	default:
		pe := promotionErr(http.StatusInternalServerError, "persistence_failed", "promotion record %q has unknown status %q", rec.ID, rec.Status)
		pe.promotionID = rec.ID
		pe.idempotencyKey = rec.IdempotencyKey
		return client.PromotionRecord{}, pe
	}
}

// Promotion/rollback crash-injection boundaries used by the workflow
// boundary fault harness. The seam is nil in production.
const (
	promotionFaultAfterIntent  = "after-intent"
	promotionFaultAfterCAS     = "after-cas"
	promotionFaultAfterApplied = "after-applied"
)

func (d *daemon) promotionInjectedFault(step string, rec *client.PromotionRecord) *promotionAPIError {
	f := d.runtime().promotionFault
	if f == nil {
		return nil
	}
	if err := f(step, *rec); err != nil {
		pe := promotionErr(http.StatusInternalServerError, "persistence_failed", "injected promotion fault at %s: %v", step, err)
		pe.promotionID = rec.ID
		pe.idempotencyKey = rec.IdempotencyKey
		return pe
	}
	return nil
}

func (d *daemon) applyNewPromotionLocked(req client.PromotionApplyRequest, srcRef promotion.SourceRef, destRef promotion.DestinationRef, requestHash, promoID string, override *client.PromotionOverrideRequest, policyRes promotion.PolicyResolution) (client.PromotionRecord, *promotionAPIError) {
	planReq := client.PromotionPlanRequest{
		Action:           promotion.ActionPromote,
		Source:           req.Source,
		Destination:      req.Destination,
		ValidationPolicy: req.ValidationPolicy,
		AllowEmpty:       req.AllowEmpty,
		MaxDiffFiles:     promotion.DefaultMaxDiffFiles,
		Override:         override,
	}
	plan, apiErr := d.buildPromotionPlan(planReq, srcRef, destRef, policyRes)
	if apiErr != nil {
		// Plan/evidence/ref-resolution refusals happen before record
		// reservation and therefore create no audit record (ADR 0004 §4.6).
		return client.PromotionRecord{}, apiErr
	}
	createdAt := store.Now()
	rec := promotionRecordFromPlan(plan, req, requestHash, promoID, createdAt)
	var approvalRec client.ApprovalRecord
	if plan.Approval != nil && plan.Approval.RequiresApproval {
		if req.ApprovalID == "" {
			return client.PromotionRecord{}, promotionErr(http.StatusConflict, "approval_required",
				"destination environment policy requires approval for stages: %s", approvalStageIDList(plan.Approval.RequiredStages))
		}
		ar, apiErr := d.approvalForApply(plan, req.ApprovalID, req.ExpectedApprovalHash, false, promoID, requestHash)
		if apiErr != nil {
			return client.PromotionRecord{}, apiErr
		}
		approvalRec = ar
		rec.Approval = approvals.Summary(ar)
	} else if req.ApprovalID != "" {
		return client.PromotionRecord{}, promotionErr(http.StatusConflict, "approval_not_required", "approval is not required for this plan")
	}

	// 1. Expected destination head (required CAS precondition).
	if req.ExpectedDestinationHead != plan.ExpectedDestinationHead {
		d.finalizePromotionConflictLocked(&rec, "destination_head_changed",
			fmt.Sprintf("destination branch head changed: expected %s, current %s", req.ExpectedDestinationHead, plan.ExpectedDestinationHead),
			req.ExpectedDestinationHead, plan.ExpectedDestinationHead)
		return d.persistPromotionRefusal(&rec)
	}
	// 2. Optional source commit pin.
	if req.ExpectedSourceCommit != "" && req.ExpectedSourceCommit != plan.Source.Commit {
		d.finalizePromotionConflictLocked(&rec, "source_revision_changed",
			fmt.Sprintf("resolved source commit %s does not match expected %s", plan.Source.Commit, req.ExpectedSourceCommit),
			"", "")
		return d.persistPromotionRefusal(&rec)
	}
	// 3. Optional reviewed plan hash pin.
	if req.ExpectedPlanHash != "" && req.ExpectedPlanHash != plan.PlanHash {
		d.finalizePromotionConflictLocked(&rec, "plan_stale",
			fmt.Sprintf("recomputed plan hash %s does not match expected %s", plan.PlanHash, req.ExpectedPlanHash),
			"", "")
		return d.persistPromotionRefusal(&rec)
	}
	// 4. Validation policy / empty-source gate.
	if !plan.Applyable {
		code, message := promotionRejection(plan.Blocking)
		rec.Status = promotion.StatusRejected
		rec.Error = &client.PromotionRecordError{
			Code:     code,
			Message:  message,
			Blocking: append([]client.PromotionBlocking{}, plan.Blocking...),
		}
		rec.Result = client.PromotionRecordResult{
			FromHead: rec.Destination.PriorHead,
			ToHead:   rec.Destination.PriorHead,
		}
		rec.Destination.ResultingHead = rec.Destination.PriorHead
		rec.CompletedAt = store.Now()
		return d.persistPromotionRefusal(&rec)
	}
	// 5. No-op: source already equals the destination head. Expected head was
	// checked above; no ref write, no delivery, no jobs.
	if plan.NoChanges {
		rec.Status = promotion.StatusNoop
		rec.Result = client.PromotionRecordResult{
			Applied:             false,
			BranchMoved:         false,
			FromHead:            plan.ExpectedDestinationHead,
			ToHead:              plan.ResultRevision,
			DownstreamTriggered: false,
		}
		rec.Destination.PriorHead = plan.ExpectedDestinationHead
		rec.Destination.ResultingHead = plan.ResultRevision
		rec.RollbackRevision = nil
		rec.NoChanges = true
		rec.Error = nil
		rec.CompletedAt = store.Now()
		rec.Replayed = false
		if err := d.savePromotionRecord(&rec); err != nil {
			return client.PromotionRecord{}, promotionErr(http.StatusInternalServerError, "persistence_failed", "persist no-op promotion: %v", err)
		}
		return rec, nil
	}

	// 6. Persist the durable intent + full plan snapshot before any ref move.
	rec.Status = promotion.StatusOpen
	rec.Destination.PriorHead = plan.ExpectedDestinationHead
	rec.Destination.ResultingHead = plan.ExpectedDestinationHead
	rec.Result = client.PromotionRecordResult{
		FromHead: plan.ExpectedDestinationHead,
		ToHead:   plan.ExpectedDestinationHead,
	}
	rec.Error = nil
	rec.Replayed = false
	if err := d.savePromotionRecord(&rec); err != nil {
		return client.PromotionRecord{}, promotionErr(http.StatusInternalServerError, "persistence_failed", "persist promotion intent: %v", err)
	}
	if apiErr := d.promotionInjectedFault(promotionFaultAfterIntent, &rec); apiErr != nil {
		return client.PromotionRecord{}, apiErr
	}
	if approvalRec.ID != "" {
		consumed, apiErr := d.approvalForApply(plan, req.ApprovalID, req.ExpectedApprovalHash, true, promoID, requestHash)
		if apiErr != nil {
			rec.Status = promotion.StatusRejected
			rec.Error = &client.PromotionRecordError{Code: apiErr.code, Message: apiErr.message}
			rec.Result = client.PromotionRecordResult{FromHead: rec.Destination.PriorHead, ToHead: rec.Destination.PriorHead}
			rec.Destination.ResultingHead = rec.Destination.PriorHead
			rec.CompletedAt = store.Now()
			if serr := d.savePromotionRecord(&rec); serr != nil {
				return client.PromotionRecord{}, promotionErr(http.StatusInternalServerError, "persistence_failed", "persist approval refusal: %v", serr)
			}
			return client.PromotionRecord{}, apiErr
		}
		rec.Approval = approvals.Summary(consumed)
		// Preserve the approved digest pinned by expectedApprovalHash; the
		// summary status/consumption link records the lifecycle advance.
		rec.Approval.ApprovalHash = approvalRec.ApprovalHash
		if err := d.savePromotionRecord(&rec); err != nil {
			return client.PromotionRecord{}, promotionErr(http.StatusInternalServerError, "persistence_failed", "persist consumed approval summary: %v", err)
		}
	}

	// 7. Branch CAS under the store write lock.
	if _, err := d.store.RetargetBranchExpected(rec.Destination.Repo, rec.Destination.Branch, rec.ResultRevision, rec.ExpectedDestinationHead); err != nil {
		var conflict *store.BranchHeadConflictError
		if errors.As(err, &conflict) {
			d.finalizePromotionConflictLocked(&rec, "destination_head_changed",
				fmt.Sprintf("destination branch head changed: expected %s, current %s", conflict.Expected, conflict.Current),
				conflict.Expected, conflict.Current)
			return d.persistPromotionRefusal(&rec)
		}
		code, status, message := promotionCASError(err)
		rec.Status = promotion.StatusRejected
		rec.Error = &client.PromotionRecordError{Code: code, Message: message}
		rec.Result = client.PromotionRecordResult{
			FromHead: rec.Destination.PriorHead,
			ToHead:   rec.Destination.PriorHead,
		}
		rec.Destination.ResultingHead = rec.Destination.PriorHead
		rec.CompletedAt = store.Now()
		if serr := d.savePromotionRecord(&rec); serr != nil {
			return client.PromotionRecord{}, promotionErr(http.StatusInternalServerError, "persistence_failed", "persist promotion refusal: %v", serr)
		}
		pe := d.promotionAPIErrorFromRecord(&rec, false)
		pe.status = status
		pe.message = message
		pe.code = code
		return client.PromotionRecord{}, pe
	}

	if apiErr := d.promotionInjectedFault(promotionFaultAfterCAS, &rec); apiErr != nil {
		return client.PromotionRecord{}, apiErr
	}

	// 8. Record that the CAS succeeded before touching delivery.
	rec.Status = promotion.StatusApplied
	rec.AppliedAt = store.Now()
	rec.Destination.ResultingHead = rec.ResultRevision
	rec.Result = client.PromotionRecordResult{
		Applied:             true,
		BranchMoved:         true,
		FromHead:            rec.ExpectedDestinationHead,
		ToHead:              rec.ResultRevision,
		DownstreamTriggered: false,
	}
	rec.Error = nil
	rec.Replayed = false
	if err := d.savePromotionRecord(&rec); err != nil {
		// Branch already moved: the outcome is ambiguous; retry/recovery
		// reconciles from the durable open record + live head.
		pe := promotionErr(http.StatusInternalServerError, "persistence_failed", "persist applied promotion: %v", err)
		pe.promotionID = rec.ID
		pe.idempotencyKey = rec.IdempotencyKey
		return client.PromotionRecord{}, pe
	}
	if apiErr := d.promotionInjectedFault(promotionFaultAfterApplied, &rec); apiErr != nil {
		return client.PromotionRecord{}, apiErr
	}

	// 9-10. Ensure the durable delivery once and finalize completed.
	if apiErr := d.finalizePromotionCompletedLocked(&rec); apiErr != nil {
		return client.PromotionRecord{}, apiErr
	}
	return rec, nil
}

func (d *daemon) persistPromotionRefusal(rec *client.PromotionRecord) (client.PromotionRecord, *promotionAPIError) {
	rec.Replayed = false
	if err := d.savePromotionRecord(rec); err != nil {
		return client.PromotionRecord{}, promotionErr(http.StatusInternalServerError, "persistence_failed", "persist promotion refusal: %v", err)
	}
	return client.PromotionRecord{}, d.promotionAPIErrorFromRecord(rec, false)
}

func promotionRejection(blocking []client.PromotionBlocking) (string, string) {
	for _, b := range blocking {
		if b.Code == "source_empty" {
			return b.Code, b.Message
		}
	}
	for _, b := range blocking {
		if b.Code == "validation_failed" || b.Code == "validation_unavailable" {
			return b.Code, b.Message
		}
	}
	if len(blocking) > 0 {
		return blocking[0].Code, blocking[0].Message
	}
	return "validation_failed", "promotion is not applyable"
}

func promotionCASError(err error) (string, int, string) {
	var unfinished *store.UnfinishedCommitError
	if errors.As(err, &unfinished) {
		return "source_unfinished", http.StatusConflict, unfinished.Error()
	}
	if errors.Is(err, store.ErrNotFound) || promotionIsNotFound(err) {
		return "source_not_found", http.StatusNotFound, err.Error()
	}
	if strings.Contains(err.Error(), "is not in repo") {
		return "promotion_cross_repo_unsupported", http.StatusUnprocessableEntity, err.Error()
	}
	return "persistence_failed", http.StatusInternalServerError, "branch CAS failed: " + err.Error()
}

// ---- audit record assembly and terminal transitions ----

func promotionRecordFromPlan(plan client.PromotionPlan, req client.PromotionApplyRequest, requestHash, promoID, createdAt string) client.PromotionRecord {
	rec := client.PromotionRecord{
		SchemaVersion:  promotion.SchemaVersion,
		ID:             promoID,
		Action:         plan.Action,
		Status:         promotion.StatusOpen,
		IdempotencyKey: req.IdempotencyKey,
		RequestHash:    requestHash,
		PlanHash:       plan.PlanHash,
		Source:         plan.Source,
		Destination: client.PromotionRecordDestination{
			Ref:           plan.Destination.Ref,
			Repo:          plan.Destination.Repo,
			Branch:        plan.Destination.Branch,
			PriorHead:     plan.ExpectedDestinationHead,
			ResultingHead: plan.ExpectedDestinationHead,
		},
		ExpectedDestinationHead: req.ExpectedDestinationHead,
		ResultRevision:          plan.ResultRevision,
		NoChanges:               plan.NoChanges,
		Diff:                    plan.Diff,
		Provenance:              plan.Provenance,
		Validation:              plan.Validation,
		Downstream:              plan.Downstream,
		Delivery:                plan.Delivery,
		Result: client.PromotionRecordResult{
			FromHead: plan.ExpectedDestinationHead,
			ToHead:   plan.ExpectedDestinationHead,
		},
		CreatedAt: createdAt,
	}
	if plan.RollbackRevision != nil {
		v := *plan.RollbackRevision
		rec.RollbackRevision = &v
	}
	rec.RollbackOf = plan.RollbackOf
	rec.DownstreamPolicy = plan.DownstreamPolicy
	if plan.DownstreamConsistency != nil {
		rec.DownstreamConsistency = append([]client.PromotionDownstreamConsistency{}, plan.DownstreamConsistency...)
	}
	normalizePromotionRecordArrays(&rec)
	return rec
}

func normalizePromotionRecordArrays(rec *client.PromotionRecord) {
	if rec.Diff.Files == nil {
		rec.Diff.Files = []client.PromotionDiffFile{}
	}
	if rec.Provenance.RecordedProvenance == nil {
		rec.Provenance.RecordedProvenance = []string{}
	}
	if rec.Provenance.ProducerJobs == nil {
		rec.Provenance.ProducerJobs = []client.PromotionProducerJob{}
	}
	for i := range rec.Provenance.ProducerJobs {
		j := &rec.Provenance.ProducerJobs[i]
		if j.InputBindings == nil {
			j.InputBindings = []client.PromotionInputBinding{}
		}
		for k := range j.InputBindings {
			if j.InputBindings[k].Path == nil {
				j.InputBindings[k].Path = []int{}
			}
		}
		if j.InputCommits == nil {
			j.InputCommits = []string{}
		}
	}
	if rec.Provenance.Unavailable == nil {
		rec.Provenance.Unavailable = []client.PromotionGap{}
	}
	if rec.Validation.Checks == nil {
		rec.Validation.Checks = []client.PromotionCheck{}
	}
	if rec.Downstream == nil {
		rec.Downstream = []client.PromotionDownstreamEntry{}
	}
}

func (d *daemon) finalizePromotionCompletedLocked(rec *client.PromotionRecord) *promotionAPIError {
	if rec.Action == promotion.ActionPromote && !rec.NoChanges {
		delivery, triggered, state, err := d.ensurePromotionDeliveryLocked(rec)
		if err != nil {
			pe := promotionErr(http.StatusInternalServerError, "persistence_failed", "ensure promotion delivery: %v", err)
			pe.promotionID = rec.ID
			pe.idempotencyKey = rec.IdempotencyKey
			return pe
		}
		rec.Delivery = delivery
		rec.Result.DownstreamTriggered = triggered
		if delivery.Key != "" {
			rec.Result.DeliveryKey = delivery.Key
		}
		if delivery.Action != "" && delivery.Action != "none" {
			rec.Result.DeliveryAction = delivery.Action
		}
		if state != "" {
			rec.Result.DeliveryStateAtCompletion = state
		}
		rec.Result.Applied = true
		rec.Result.BranchMoved = true
		rec.Result.FromHead = rec.ExpectedDestinationHead
		rec.Result.ToHead = rec.ResultRevision
		rec.Destination.ResultingHead = rec.ResultRevision
	} else {
		rec.Result.Applied = true
		rec.Result.BranchMoved = true
		if rec.Action != promotion.ActionRollback || rec.DownstreamPolicy != promotion.DownstreamRecompute {
			rec.Result.DownstreamTriggered = false
		}
		rec.Result.FromHead = rec.ExpectedDestinationHead
		rec.Result.ToHead = rec.ResultRevision
		rec.Destination.ResultingHead = rec.ResultRevision
	}
	if rec.AppliedAt == "" {
		rec.AppliedAt = store.Now()
	}
	rec.Status = promotion.StatusCompleted
	rec.Error = nil
	rec.CompletedAt = store.Now()
	rec.Replayed = false
	if err := d.savePromotionRecord(rec); err != nil {
		pe := promotionErr(http.StatusInternalServerError, "persistence_failed", "persist completed promotion: %v", err)
		pe.promotionID = rec.ID
		pe.idempotencyKey = rec.IdempotencyKey
		return pe
	}
	return nil
}

func (d *daemon) finalizePromotionConflictLocked(rec *client.PromotionRecord, code, message, expected, current string) {
	wasApplied := rec.Status == promotion.StatusApplied
	rec.Status = promotion.StatusConflict
	rec.Error = &client.PromotionRecordError{
		Code:                    code,
		Message:                 message,
		ExpectedDestinationHead: expected,
		CurrentDestinationHead:  current,
	}
	if !wasApplied {
		rec.Result.Applied = false
		rec.Result.BranchMoved = false
		rec.Result.DownstreamTriggered = false
		rec.Result.FromHead = rec.Destination.PriorHead
		rec.Result.ToHead = rec.Destination.PriorHead
	}
	rec.Destination.ResultingHead = rec.Destination.PriorHead
	rec.CompletedAt = store.Now()
	rec.Replayed = false
}

func (d *daemon) finalizePromotionAbortedLocked(rec *client.PromotionRecord, head string) {
	rec.Status = promotion.StatusAborted
	rec.Error = &client.PromotionRecordError{
		Code:    "promotion_aborted",
		Message: "operation was not applied before restart",
	}
	rec.Result = client.PromotionRecordResult{
		Applied:             false,
		BranchMoved:         false,
		FromHead:            head,
		ToHead:              head,
		DownstreamTriggered: false,
	}
	rec.Destination.ResultingHead = rec.Destination.PriorHead
	if rec.Destination.ResultingHead == "" {
		rec.Destination.ResultingHead = head
	}
	rec.CompletedAt = store.Now()
	rec.Replayed = false
}

func (d *daemon) promotionAPIErrorFromRecord(rec *client.PromotionRecord, replayed bool) *promotionAPIError {
	if rec.Error == nil {
		return promotionErr(http.StatusInternalServerError, "internal_error", "promotion record has no error")
	}
	pe := &promotionAPIError{
		status:         promotionStatusForCode(rec.Error.Code),
		code:           rec.Error.Code,
		message:        rec.Error.Message,
		blocking:       rec.Error.Blocking,
		promotionID:    rec.ID,
		idempotencyKey: rec.IdempotencyKey,
		replayed:       replayed,
	}
	if rec.Error.ExpectedDestinationHead != "" {
		pe.expectedDestinationHead = rec.Error.ExpectedDestinationHead
	}
	if rec.Error.CurrentDestinationHead != "" {
		pe.currentDestinationHead = rec.Error.CurrentDestinationHead
	}
	return pe
}

func promotionStatusForCode(code string) int {
	switch code {
	case "invalid_request", "invalid_source_ref", "invalid_destination_ref", "invalid_validation_policy", "invalid_downstream_policy", "invalid_idempotency_key", "invalid_override":
		return http.StatusBadRequest
	case "destination_repo_not_found", "destination_branch_not_found", "source_not_found", "promotion_not_found":
		return http.StatusNotFound
	case "source_unfinished", "destination_head_changed", "source_revision_changed", "plan_stale",
		"idempotency_conflict", "promotion_in_progress", "promotion_aborted",
		"rollback_unavailable", "rollback_stale", "rollback_restore_unavailable", "source_evidence_unavailable",
		"risk_evidence_unavailable", "approval_required", "approval_invalidated", "approval_expired",
		"approval_consumed", "approval_rejected", "approval_cancelled", "approval_revoked",
		"approval_not_required", "approval_evidence_unavailable":
		return http.StatusConflict
	case "promotion_cross_repo_unsupported", "source_empty", "validation_failed", "validation_unavailable", "risk_gate_blocked":
		return http.StatusUnprocessableEntity
	case "persistence_failed", "internal_error", "approval_consume_failed":
		return http.StatusInternalServerError
	default:
		return http.StatusConflict
	}
}

// ---- reconciliation ----

// reconcilePromotionRecords reconciles persisted open/applied records
// against live destination heads and the delivery journal. It never
// auto-applies an open record and never compensates an applied CAS.
// Parent wiring: call from runStartupRecovery after operation-journal and
// delivery reconciliation (or before delivery reconciliation; delivery is
// idempotent either way).
func (d *daemon) reconcilePromotionRecords() {
	rt := d.runtime()
	rt.branchRetargetMu.Lock()
	defer rt.branchRetargetMu.Unlock()
	recs, err := d.allPromotionRecords()
	if err != nil {
		log.Printf("promotion recovery: list records: %v", err)
		return
	}
	for i := range recs {
		rec := recs[i]
		if rec.Status != promotion.StatusOpen && rec.Status != promotion.StatusApplied {
			continue
		}
		if apiErr := d.reconcilePromotionRecordLocked(&rec); apiErr != nil {
			log.Printf("promotion recovery %s: %s", rec.ID, apiErr.message)
		}
	}
}

func (d *daemon) reconcilePromotionRecordLocked(rec *client.PromotionRecord) *promotionAPIError {
	if rec.Status != promotion.StatusOpen && rec.Status != promotion.StatusApplied {
		return nil
	}
	repo, branch := rec.Destination.Repo, rec.Destination.Branch
	head := ""
	if h, err := d.store.BranchHead(repo, branch); err == nil {
		head = h
	}
	expected := rec.ExpectedDestinationHead
	if expected == "" {
		expected = rec.Destination.PriorHead
	}
	result := rec.ResultRevision
	if rec.Action == promotion.ActionPromote {
		switch {
		case result != "" && head == result:
			return d.finalizePromotionCompletedLocked(rec)
		case head == expected:
			if rec.Status == promotion.StatusOpen {
				d.finalizePromotionAbortedLocked(rec, head)
			} else {
				d.finalizePromotionConflictLocked(rec, "destination_head_changed",
					fmt.Sprintf("destination branch head changed after apply: expected %s, current %s", expected, head),
					expected, head)
			}
		default:
			d.finalizePromotionConflictLocked(rec, "destination_head_changed",
				fmt.Sprintf("destination branch head changed: expected %s, current %s", expected, head),
				expected, head)
		}
		return d.savePromotionRecordMaybe(rec)
	}
	// Rollback records (no delivery) reconcile the same way without a
	// downstream step.
	switch {
	case result != "" && head == result:
		rec.Status = promotion.StatusCompleted
		rec.Error = nil
		rec.Result.Applied = true
		rec.Result.BranchMoved = true
		if rec.DownstreamPolicy != promotion.DownstreamRecompute {
			rec.Result.DownstreamTriggered = false
		}
		rec.Result.FromHead = expected
		rec.Result.ToHead = result
		rec.Destination.ResultingHead = result
		if rec.AppliedAt == "" {
			rec.AppliedAt = store.Now()
		}
		rec.CompletedAt = store.Now()
		rec.Replayed = false
	case head == expected:
		if rec.Status == promotion.StatusOpen {
			d.finalizePromotionAbortedLocked(rec, head)
		} else {
			d.finalizePromotionConflictLocked(rec, "destination_head_changed",
				fmt.Sprintf("destination branch head changed after apply: expected %s, current %s", expected, head),
				expected, head)
		}
	default:
		d.finalizePromotionConflictLocked(rec, "destination_head_changed",
			fmt.Sprintf("destination branch head changed: expected %s, current %s", expected, head),
			expected, head)
	}
	return d.savePromotionRecordMaybe(rec)
}

func (d *daemon) savePromotionRecordMaybe(rec *client.PromotionRecord) *promotionAPIError {
	if err := d.savePromotionRecord(rec); err != nil {
		pe := promotionErr(http.StatusInternalServerError, "persistence_failed", "persist promotion record: %v", err)
		pe.promotionID = rec.ID
		pe.idempotencyKey = rec.IdempotencyKey
		return pe
	}
	return nil
}

// ---- durable delivery ensuring (exactly once, existing publication model) ----

func (d *daemon) ensurePromotionDeliveryLocked(rec *client.PromotionRecord) (client.PromotionDelivery, bool, string, error) {
	repo := rec.Destination.Repo
	branch := rec.Destination.Branch
	result := rec.ResultRevision
	key := publicationKey(repo, branch, result)
	preview := client.PromotionDelivery{Key: key, Action: "none"}
	if rec.Action != promotion.ActionPromote {
		preview.Reason = "rollback does not notify downstream"
		return preview, false, "", nil
	}
	if rec.NoChanges {
		preview.Reason = "no-op promotion does not notify downstream"
		return preview, false, "", nil
	}
	current, exists := d.loadCommitDelivery(key)
	preview.Existing = exists
	if exists {
		preview.ExistingState = current.State
	}
	if exists && current.State == deliveryDelivered {
		preview.Notify = false
		preview.Action = "already_delivered"
		preview.Reason = "delivery already delivered for this revision"
		return preview, false, deliveryDelivered, nil
	}
	stored, err := d.store.LoadCommit(repo, result)
	if err != nil {
		return preview, false, "", fmt.Errorf("load result revision %s: %w", result, err)
	}
	cm := stored.Commit()
	cm.Repo = repo
	cm.Branch = branch // trigger carries the watched destination branch identity

	action := ""
	if !exists {
		current = commitDelivery{
			Key:       key,
			CommitID:  result,
			Repo:      repo,
			Branch:    branch,
			Notify:    true,
			State:     deliveryPending,
			CreatedAt: store.Now(),
		}
		if err := d.saveCommitDelivery(current); err != nil {
			return preview, false, "", fmt.Errorf("persist promotion delivery intent: %w", err)
		}
		action = "create"
	} else {
		switch current.State {
		case deliverySuppressed:
			current = current.Promoted()
			action = "promote"
		case deliveryPending, deliveryDelivering:
			if current.Notify {
				action = "resume"
			} else {
				current = current.Promoted()
				action = "promote"
			}
		default:
			current = current.Promoted()
			action = "promote"
		}
		current.Repo = repo
		current.Branch = branch
		if action == "promote" {
			if err := d.saveCommitDelivery(current); err != nil {
				return preview, false, "", fmt.Errorf("persist promoted delivery: %w", err)
			}
		}
	}
	preview.Notify = true
	preview.Action = action

	// Consume through the existing durable claim/ledger path; no delivery
	// consume runs under the store write lock.
	d.consumeCommitDelivery(current, cm)
	state := current.State
	if after, ok := d.loadCommitDelivery(key); ok {
		state = after.State
	}
	return preview, true, state, nil
}

// ---- persisted record store ----

func (d *daemon) promotionsDir() string {
	return filepath.Join(d.state, stateinventory.RootPromotions)
}

func (d *daemon) promotionRecordPath(id string) string {
	return filepath.Join(d.promotionsDir(), id+".json")
}

func validPromotionID(id string) bool {
	if len(id) != len("promo-")+32 || !strings.HasPrefix(id, "promo-") {
		return false
	}
	if id != strings.ToLower(id) {
		return false
	}
	_, err := hex.DecodeString(id[len("promo-"):])
	return err == nil
}

func (d *daemon) savePromotionRecord(rec *client.PromotionRecord) error {
	if rec == nil || !validPromotionID(rec.ID) {
		return fmt.Errorf("invalid promotion record id")
	}
	out := *rec
	out.Replayed = false
	normalizePromotionRecordArrays(&out)
	b, err := json.MarshalIndent(&out, "", "  ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	dir := d.promotionsDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".tmp-promo-*")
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
	if err := os.Rename(tmp, d.promotionRecordPath(rec.ID)); err != nil {
		return err
	}
	d.emitPromotionEvent(rec)
	return nil
}

func (d *daemon) loadPromotionRecord(id string) (client.PromotionRecord, bool, error) {
	if !validPromotionID(id) {
		return client.PromotionRecord{}, false, nil
	}
	b, err := os.ReadFile(d.promotionRecordPath(id))
	if err != nil {
		if os.IsNotExist(err) {
			return client.PromotionRecord{}, false, nil
		}
		return client.PromotionRecord{}, false, err
	}
	var rec client.PromotionRecord
	if err := json.Unmarshal(b, &rec); err != nil {
		return client.PromotionRecord{}, false, fmt.Errorf("decode %s: %w", id, err)
	}
	if rec.ID == "" || rec.ID != id {
		return client.PromotionRecord{}, false, fmt.Errorf("promotion record %s has mismatched id %q", id, rec.ID)
	}
	return rec, true, nil
}

func (d *daemon) allPromotionRecords() ([]client.PromotionRecord, error) {
	entries, err := os.ReadDir(d.promotionsDir())
	if err != nil {
		if os.IsNotExist(err) {
			return []client.PromotionRecord{}, nil
		}
		return nil, err
	}
	out := make([]client.PromotionRecord, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		id := strings.TrimSuffix(e.Name(), ".json")
		if !validPromotionID(id) {
			continue
		}
		rec, ok, err := d.loadPromotionRecord(id)
		if err != nil {
			return nil, err
		}
		if ok {
			out = append(out, rec)
		}
	}
	return out, nil
}
