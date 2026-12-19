package main

// Dataset promotion rollback planning. Rollback restores the destination
// branch to the active promotion's recorded rollbackRevision through the same
// deterministic plan shape, preconditions, CAS, and audit path, without
// notifying downstream pipelines. See docs/adr/0004-dataset-promotion.md §5
// and docs/promotion.md.

import (
	"errors"
	"fmt"
	"net/http"
	"strings"

	"sandman/client"
	"sandman/internal/promotion"
	"sandman/internal/store"
)

func rollbackSelectionAPIError(selErr *promotion.RollbackSelectError) *promotionAPIError {
	if selErr == nil {
		return promotionErr(http.StatusConflict, "rollback_unavailable", "rollback is unavailable")
	}
	code := selErr.Code
	status := http.StatusConflict
	switch code {
	case "promotion_not_found":
		status = http.StatusNotFound
	case "rollback_stale", "rollback_unavailable":
	default:
		code = "rollback_unavailable"
	}
	pe := promotionErr(status, code, "%s", selErr.Message)
	pe.reason = selErr.Reason
	return pe
}

func rollbackUnavailableErr(reason, format string, args ...any) *promotionAPIError {
	pe := promotionErr(http.StatusConflict, "rollback_unavailable", format, args...)
	pe.reason = reason
	return pe
}

// buildRollbackPromotionPlan computes the read-only rollback plan for a
// canonical destination ref. Selection is based on persisted completed
// operation records and the live destination head; the target revision is
// validated for finished state, repository membership, and complete readable
// content-addressed evidence.
func (d *daemon) buildRollbackPromotionPlan(req client.PromotionPlanRequest, destRef promotion.DestinationRef) (client.PromotionPlan, *promotionAPIError) {
	if destRef.Bare || destRef.Repo == "" {
		return client.PromotionPlan{}, promotionErr(http.StatusBadRequest, "invalid_destination_ref",
			"rollback destination must be repo@branch")
	}
	destRepo, destBranch, canonical, headID, headRec, apiErr := d.resolvePromotionDestination(destRef, "")
	if apiErr != nil {
		return client.PromotionPlan{}, apiErr
	}

	records, err := d.allPromotionRecords()
	if err != nil {
		return client.PromotionPlan{}, promotionErr(http.StatusInternalServerError, "persistence_failed",
			"load promotion records: %v", err)
	}
	selected, selErr := promotion.SelectRollbackPromotion(records, canonical, req.PromotionID, headID)
	if selErr != nil {
		return client.PromotionPlan{}, rollbackSelectionAPIError(selErr)
	}
	targetID := *selected.RollbackRevision

	targetRec, err := d.store.LoadCommit(destRepo, targetID)
	if err != nil {
		return client.PromotionPlan{}, rollbackUnavailableErr(promotion.ReasonRollbackRevisionUnavailable,
			"rollback revision %s is not available in repo %q", targetID, destRepo)
	}
	if !targetRec.Finished {
		return client.PromotionPlan{}, rollbackUnavailableErr(promotion.ReasonRollbackRevisionUnavailable,
			"rollback revision %s is not finished", targetID)
	}
	if targetRec.Repo != "" && targetRec.Repo != destRepo {
		return client.PromotionPlan{}, rollbackUnavailableErr(promotion.ReasonRollbackRevisionUnavailable,
			"rollback revision %s belongs to repo %q, not %q", targetID, targetRec.Repo, destRepo)
	}

	sourceView, viewGaps := d.promotionViewFiles(targetRec, "source")
	sourceGaps := promotionNormalizeGaps(append(d.promotionAncestryGaps(targetRec), viewGaps...))
	if len(sourceGaps) > 0 {
		return client.PromotionPlan{}, &promotionAPIError{
			status:  http.StatusConflict,
			code:    "source_evidence_unavailable",
			message: "rollback revision evidence is unavailable: " + sourceGaps[0].Item + " " + sourceGaps[0].ID,
			details: sourceGaps,
		}
	}
	baseView := sourceView
	if targetRec.ID != headID {
		var baseGaps []client.PromotionGap
		baseView, baseGaps = d.promotionViewFiles(headRec, "base")
		baseGaps = promotionNormalizeGaps(baseGaps)
		if len(baseGaps) > 0 {
			return client.PromotionPlan{}, &promotionAPIError{
				status:  http.StatusConflict,
				code:    "source_evidence_unavailable",
				message: "destination base revision evidence is unavailable: " + baseGaps[0].Item + " " + baseGaps[0].ID,
				details: baseGaps,
			}
		}
	}

	openCommits, apiErr := d.promotionOpenCommits(destRepo, destBranch)
	if apiErr != nil {
		return client.PromotionPlan{}, apiErr
	}
	managedCommits := d.promotionManagedCommitDiagnostics(destRepo)
	provenance, apiErr := d.promotionProvenance(targetRec)
	if apiErr != nil {
		return client.PromotionPlan{}, apiErr
	}
	checks := d.promotionValidationChecks(targetRec, provenance)
	validation, validationBlocking, validationWarnings := promotion.AggregateValidation(req.ValidationPolicy, targetRec.ID, checks)

	noChanges := targetRec.ID == headID
	blocking := []client.PromotionBlocking{}
	warnings := []string{}
	if targetRec.Empty && !req.AllowEmpty {
		blocking = append(blocking, client.PromotionBlocking{
			Code:    "source_empty",
			Message: "rollback revision is empty; pass allowEmpty to restore it",
		})
	}
	if targetRec.Empty && req.AllowEmpty {
		warnings = append(warnings, "rollback revision is empty and allowed by allowEmpty")
	}
	blocking = append(blocking, validationBlocking...)
	warnings = append(warnings, validationWarnings...)
	if len(openCommits) > 0 {
		warnings = append(warnings, fmt.Sprintf("destination branch has %d open commit(s): %s; finishing them after rollback requires rebase",
			len(openCommits), strings.Join(openCommits, ", ")))
	}
	if w := promotionManagedCommitWarning(destRepo, managedCommits); w != "" {
		warnings = append(warnings, w)
	}
	blocking = promotionNormalizeBlocking(blocking)
	warnings = promotionNormalizeStrings(warnings)

	diff := promotionBuildDiff(baseView, sourceView, headID, targetRec.ID, req.MaxDiffFiles)
	delivery := d.promotionDeliveryPreview(destRepo, destBranch, targetRec.ID, false)
	delivery.Notify = false
	delivery.Action = "none"
	delivery.Reason = "rollback does not notify downstream"

	downstream, summary, apiErr := d.promotionDownstream(destRepo, destBranch, "rollback does not notify downstream")
	if apiErr != nil {
		return client.PromotionPlan{}, apiErr
	}
	d.annotateRollbackDownstreamImpact(destRepo, destBranch, headID, targetRec.ID, downstream, &summary)

	plan := client.PromotionPlan{
		SchemaVersion:    promotion.SchemaVersion,
		DryRun:           true,
		Action:           promotion.ActionRollback,
		ValidationPolicy: req.ValidationPolicy,
		AllowEmpty:       req.AllowEmpty,
		Source: client.PromotionRevision{
			Ref:          destRepo + "@" + targetRec.ID,
			Repo:         targetRec.Repo,
			Commit:       targetRec.ID,
			OriginBranch: targetRec.Branch,
			Parent:       targetRec.ParentID,
			Description:  targetRec.Description,
			CreatedAt:    targetRec.CreatedAt,
			Finished:     targetRec.Finished,
			Empty:        targetRec.Empty,
		},
		Destination: client.PromotionDestination{
			Ref:         canonical,
			Repo:        destRepo,
			Branch:      destBranch,
			OpenCommits: openCommits,
		},
		ExpectedDestinationHead: headID,
		ResultRevision:          targetRec.ID,
		RollbackRevision:        nil,
		RollbackOf:              selected.ID,
		NoChanges:               noChanges,
		Applyable:               len(blocking) == 0,
		Blocking:                blocking,
		Warnings:                warnings,
		Diff:                    diff,
		Provenance:              provenance,
		Validation:              validation,
		Downstream:              downstream,
		DownstreamSummary:       summary,
		ManagedCommits:          managedCommits,
		Delivery:                delivery,
	}
	planHash, err := promotion.PlanHash(plan)
	if err != nil {
		return client.PromotionPlan{}, promotionErr(http.StatusInternalServerError, "internal_error", "compute plan hash: %v", err)
	}
	plan.PlanHash = planHash
	return plan, nil
}

// applyRollbackPromotion handles POST /api/v1/promotions with action
// rollback: the same idempotency, precondition, CAS, and audit flow as
// promote, but the target is the active promotion's recorded rollback
// revision and downstream delivery is never created, promoted, or consumed.
func (d *daemon) applyRollbackPromotion(req client.PromotionApplyRequest) (client.PromotionRecord, *promotionAPIError) {
	destRef, err := promotion.ParseDestinationRef(req.Destination)
	if err != nil {
		return client.PromotionRecord{}, promotionErr(http.StatusBadRequest, "invalid_destination_ref", "%s", err.Error())
	}
	if destRef.Bare || destRef.Repo == "" {
		return client.PromotionRecord{}, promotionErr(http.StatusBadRequest, "invalid_destination_ref", "rollback destination must be repo@branch")
	}
	canonicalDestination := destRef.Repo + "@" + destRef.Branch
	requestHash, err := promotion.RequestHash(promotion.RequestIdentity{
		Action:                  promotion.ActionRollback,
		Source:                  "",
		Destination:             canonicalDestination,
		PromotionID:             req.PromotionID,
		ExpectedDestinationHead: req.ExpectedDestinationHead,
		ExpectedSourceCommit:    req.ExpectedSourceCommit,
		ExpectedPlanHash:        req.ExpectedPlanHash,
		ValidationPolicy:        req.ValidationPolicy,
		AllowEmpty:              req.AllowEmpty,
	})
	if err != nil {
		return client.PromotionRecord{}, promotionErr(http.StatusInternalServerError, "internal_error", "compute request hash: %v", err)
	}
	promoID := promotion.PromotionID(req.IdempotencyKey)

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
	return d.applyNewRollbackLocked(req, destRef, requestHash, promoID)
}

func (d *daemon) applyNewRollbackLocked(req client.PromotionApplyRequest, destRef promotion.DestinationRef, requestHash, promoID string) (client.PromotionRecord, *promotionAPIError) {
	plan, apiErr := d.buildRollbackPromotionPlan(client.PromotionPlanRequest{
		Action:           promotion.ActionRollback,
		Destination:      req.Destination,
		PromotionID:      req.PromotionID,
		ValidationPolicy: req.ValidationPolicy,
		AllowEmpty:       req.AllowEmpty,
		MaxDiffFiles:     promotion.DefaultMaxDiffFiles,
	}, destRef)
	if apiErr != nil {
		// Selection/evidence/ref-resolution refusals happen before record
		// reservation and therefore create no audit record.
		return client.PromotionRecord{}, apiErr
	}
	createdAt := store.Now()
	rec := promotionRecordFromPlan(plan, req, requestHash, promoID, createdAt)

	// 1. Expected destination head (required CAS precondition).
	if req.ExpectedDestinationHead != plan.ExpectedDestinationHead {
		d.finalizePromotionConflictLocked(&rec, "destination_head_changed",
			fmt.Sprintf("destination branch head changed: expected %s, current %s", req.ExpectedDestinationHead, plan.ExpectedDestinationHead),
			req.ExpectedDestinationHead, plan.ExpectedDestinationHead)
		return d.persistPromotionRefusal(&rec)
	}
	// 2. Optional rollback target commit pin.
	if req.ExpectedSourceCommit != "" && req.ExpectedSourceCommit != plan.Source.Commit {
		d.finalizePromotionConflictLocked(&rec, "source_revision_changed",
			fmt.Sprintf("rollback target commit %s does not match expected %s", plan.Source.Commit, req.ExpectedSourceCommit),
			"", "")
		return d.persistPromotionRefusal(&rec)
	}
	// 3. Optional reviewed plan hash pin.
	if req.ExpectedPlanHash != "" && req.ExpectedPlanHash != plan.PlanHash {
		d.finalizePromotionConflictLocked(&rec, "plan_stale",
			fmt.Sprintf("recomputed rollback plan hash %s does not match expected %s", plan.PlanHash, req.ExpectedPlanHash),
			"", "")
		return d.persistPromotionRefusal(&rec)
	}
	// 4. Validation policy / empty-target gate.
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
	// 5. No-op: rollback target already equals the destination head.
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
			return client.PromotionRecord{}, promotionErr(http.StatusInternalServerError, "persistence_failed", "persist no-op rollback: %v", err)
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
		return client.PromotionRecord{}, promotionErr(http.StatusInternalServerError, "persistence_failed", "persist rollback intent: %v", err)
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
			return client.PromotionRecord{}, promotionErr(http.StatusInternalServerError, "persistence_failed", "persist rollback refusal: %v", serr)
		}
		pe := d.promotionAPIErrorFromRecord(&rec, false)
		pe.status = status
		pe.message = message
		pe.code = code
		return client.PromotionRecord{}, pe
	}

	// 8. Record that the CAS succeeded before finalizing the audit record.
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
		pe := promotionErr(http.StatusInternalServerError, "persistence_failed", "persist applied rollback: %v", err)
		pe.promotionID = rec.ID
		pe.idempotencyKey = rec.IdempotencyKey
		return client.PromotionRecord{}, pe
	}

	// 9. Rollback never notifies downstream; finalize the audit record.
	if apiErr := d.finalizePromotionCompletedLocked(&rec); apiErr != nil {
		return client.PromotionRecord{}, apiErr
	}
	return rec, nil
}
