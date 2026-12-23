package main

// Dataset promotion rollback planning. Rollback restores the destination
// branch to the active promotion's recorded rollbackRevision through the same
// deterministic plan shape, preconditions, CAS, and audit path, without
// notifying downstream pipelines. See docs/adr/0004-dataset-promotion.md §5
// and docs/guides/promotion.md.

import (
	"errors"
	"fmt"
	"net/http"
	"strings"

	"sandman/client"
	"sandman/internal/approvals"
	"sandman/internal/execution"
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
func (d *daemon) buildRollbackPromotionPlan(req client.PromotionPlanRequest, destRef promotion.DestinationRef, resolvedPolicy ...promotion.PolicyResolution) (client.PromotionPlan, *promotionAPIError) {
	if destRef.Bare || destRef.Repo == "" {
		return client.PromotionPlan{}, promotionErr(http.StatusBadRequest, "invalid_destination_ref",
			"rollback destination must be repo@branch")
	}
	downstreamPolicy, policyErr := promotion.NormalizeDownstreamPolicy(req.DownstreamPolicy)
	if policyErr != nil {
		return client.PromotionPlan{}, promotionErr(http.StatusBadRequest, "invalid_downstream_policy", "%s", policyErr.Error())
	}
	req.DownstreamPolicy = downstreamPolicy
	destRepo, destBranch, canonical, headID, headRec, apiErr := d.resolvePromotionDestination(destRef, "")
	if apiErr != nil {
		return client.PromotionPlan{}, apiErr
	}
	var policyRes promotion.PolicyResolution
	if len(resolvedPolicy) > 0 {
		policyRes = resolvedPolicy[0]
	} else {
		var envPolicyErr *promotionAPIError
		policyRes, envPolicyErr = d.resolvePromotionEnvironmentPolicy(destRepo, req.ValidationPolicy, req.AllowEmpty, false)
		if envPolicyErr != nil {
			return client.PromotionPlan{}, envPolicyErr
		}
	}
	req.ValidationPolicy = policyRes.ValidationPolicy
	req.AllowEmpty = policyRes.AllowEmpty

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
	if w := promotion.ManagedCommitWarning(destRepo, managedCommits); w != "" {
		warnings = append(warnings, w)
	}
	blocking = promotionNormalizeBlocking(blocking)
	warnings = promotionNormalizeStrings(warnings)

	diff := promotionBuildDiff(baseView, sourceView, headID, targetRec.ID, req.MaxDiffFiles)
	delivery := d.promotionDeliveryPreview(destRepo, destBranch, targetRec.ID, false)
	delivery.Notify = false
	delivery.Action = "none"
	switch downstreamPolicy {
	case promotion.DownstreamRecompute:
		delivery.Reason = "rollback recompute schedules downstream recomputation without a destination delivery"
	case promotion.DownstreamRestore:
		delivery.Reason = "rollback restore does not notify downstream"
	default:
		delivery.Reason = "rollback does not notify downstream"
	}

	downstream, summary, apiErr := d.promotionDownstream(destRepo, destBranch, "rollback does not notify downstream")
	if apiErr != nil {
		return client.PromotionPlan{}, apiErr
	}
	d.annotateRollbackDownstreamImpact(destRepo, destBranch, headID, targetRec.ID, downstream, &summary)
	if apiErr := d.applyRollbackDownstreamPolicyToPlan(destRepo, destBranch, headID, targetRec.ID, downstreamPolicy, selected, downstream, &summary); apiErr != nil {
		return client.PromotionPlan{}, apiErr
	}
	protectedBranch, protErr := d.protectedBranchForRepo(destRepo, destBranch)
	if protErr != nil {
		return client.PromotionPlan{}, promotionErr(http.StatusInternalServerError, "internal_error", "resolve protected branch policy: %v", protErr)
	}

	plan := client.PromotionPlan{
		SchemaVersion:    promotion.SchemaVersion,
		DryRun:           true,
		Action:           promotion.ActionRollback,
		ValidationPolicy: req.ValidationPolicy,
		DownstreamPolicy: downstreamPolicy,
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
		ProtectedBranch:         protectedBranch,
	}
	if apiErr := d.evaluatePromotionApprovalPlan(&plan, policyRes); apiErr != nil {
		return client.PromotionPlan{}, apiErr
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
	downstreamPolicy, policyErr := promotion.NormalizeDownstreamPolicy(req.DownstreamPolicy)
	if policyErr != nil {
		return client.PromotionRecord{}, promotionErr(http.StatusBadRequest, "invalid_downstream_policy", "%s", policyErr.Error())
	}
	req.DownstreamPolicy = downstreamPolicy
	policyRes, envPolicyErr := d.resolvePromotionEnvironmentPolicy(destRef.Repo, req.ValidationPolicy, req.AllowEmpty, false)
	if envPolicyErr != nil {
		return client.PromotionRecord{}, envPolicyErr
	}
	req.ValidationPolicy = policyRes.ValidationPolicy
	req.AllowEmpty = policyRes.AllowEmpty
	canonicalDestination := destRef.Repo + "@" + destRef.Branch
	identityPolicy := ""
	if downstreamPolicy != promotion.DownstreamNone {
		identityPolicy = downstreamPolicy
	}
	requestHash, err := promotion.RequestHash(promotion.RequestIdentity{
		Action:                  promotion.ActionRollback,
		Source:                  "",
		Destination:             canonicalDestination,
		PromotionID:             req.PromotionID,
		ExpectedDestinationHead: req.ExpectedDestinationHead,
		ExpectedSourceCommit:    req.ExpectedSourceCommit,
		ExpectedPlanHash:        req.ExpectedPlanHash,
		ValidationPolicy:        req.ValidationPolicy,
		DownstreamPolicy:        identityPolicy,
		AllowEmpty:              req.AllowEmpty,
		ApprovalID:              req.ApprovalID,
		ExpectedApprovalHash:    req.ExpectedApprovalHash,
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
	return d.applyNewRollbackLocked(req, destRef, requestHash, promoID, policyRes)
}

func (d *daemon) applyNewRollbackLocked(req client.PromotionApplyRequest, destRef promotion.DestinationRef, requestHash, promoID string, policyRes promotion.PolicyResolution) (client.PromotionRecord, *promotionAPIError) {
	plan, apiErr := d.buildRollbackPromotionPlan(client.PromotionPlanRequest{
		Action:           promotion.ActionRollback,
		Destination:      req.Destination,
		PromotionID:      req.PromotionID,
		ValidationPolicy: req.ValidationPolicy,
		DownstreamPolicy: req.DownstreamPolicy,
		AllowEmpty:       req.AllowEmpty,
		MaxDiffFiles:     promotion.DefaultMaxDiffFiles,
	}, destRef, policyRes)
	if apiErr != nil {
		// Selection/evidence/ref-resolution refusals happen before record
		// reservation and therefore create no audit record.
		return client.PromotionRecord{}, apiErr
	}
	createdAt := store.Now()
	rec := promotionRecordFromPlan(plan, req, requestHash, promoID, createdAt)
	var approvalRec client.ApprovalRecord
	if plan.Approval != nil && plan.Approval.RequiresApproval {
		if req.ApprovalID == "" {
			return client.PromotionRecord{}, promotionErr(http.StatusConflict, "approval_required",
				"destination environment policy requires rollback approval for stages: %s", approvalStageIDList(plan.Approval.RequiredStages))
		}
		ar, apiErr := d.approvalForApply(plan, req.ApprovalID, req.ExpectedApprovalHash, false, promoID, requestHash)
		if apiErr != nil {
			return client.PromotionRecord{}, apiErr
		}
		approvalRec = ar
		rec.Approval = approvals.Summary(ar)
	} else if req.ApprovalID != "" {
		return client.PromotionRecord{}, promotionErr(http.StatusConflict, "approval_not_required", "approval is not required for this rollback plan")
	}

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
				return client.PromotionRecord{}, promotionErr(http.StatusInternalServerError, "persistence_failed", "persist rollback approval refusal: %v", serr)
			}
			return client.PromotionRecord{}, apiErr
		}
		rec.Approval = approvals.Summary(consumed)
		rec.Approval.ApprovalHash = approvalRec.ApprovalHash
		if err := d.savePromotionRecord(&rec); err != nil {
			return client.PromotionRecord{}, promotionErr(http.StatusInternalServerError, "persistence_failed", "persist rollback consumed approval summary: %v", err)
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
			return client.PromotionRecord{}, promotionErr(http.StatusInternalServerError, "persistence_failed", "persist rollback refusal: %v", serr)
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
	if apiErr := d.promotionInjectedFault(promotionFaultAfterApplied, &rec); apiErr != nil {
		return client.PromotionRecord{}, apiErr
	}

	// 9. Apply the selected downstream policy, then finalize the audit record.
	if apiErr := d.executeRollbackDownstreamActions(&rec); apiErr != nil {
		return client.PromotionRecord{}, apiErr
	}
	if apiErr := d.finalizePromotionCompletedLocked(&rec); apiErr != nil {
		return client.PromotionRecord{}, apiErr
	}
	return rec, nil
}

// applyRollbackDownstreamPolicyToPlan annotates every downstream entry with
// the selected policy outcome. none preserves the no-op rollback behavior;
// recompute marks inconsistent datasets for recomputation; restore resolves
// and verifies a prior consistent output revision for each inconsistent
// dataset and refuses explicitly when evidence/targets are missing.
func (d *daemon) applyRollbackDownstreamPolicyToPlan(destRepo, destBranch, removedHead, restoredHead, policy string, selected client.PromotionRecord, entries []client.PromotionDownstreamEntry, summary *client.PromotionDownstreamSummary) *promotionAPIError {
	var restoreGaps []client.PromotionGap
	for i := range entries {
		e := &entries[i]
		if policy == promotion.DownstreamNone {
			e.DownstreamOutcome = promotion.DownstreamNone
			continue
		}
		if !e.Inconsistent {
			e.DownstreamOutcome = promotion.DownstreamNone
			e.WillTrigger = false
			e.EstimatedJobs = 0
			if e.CurrentOutputRevision != "" {
				e.Reason = "downstream dataset is consistent with restored revision"
			} else {
				e.Reason = "no downstream output derived from removed revision"
			}
			continue
		}
		switch policy {
		case promotion.DownstreamRecompute:
			e.DownstreamOutcome = promotion.DownstreamRecompute
			e.WillTrigger = false
			e.EstimatedJobs = 0
			summary.Recompute++
			if e.Role != "direct" {
				e.Reason = "rollback recompute policy will recompute after upstream recomputation"
				continue
			}
			pl, err := d.loadPipeline(e.Pipeline)
			if err != nil || pl == nil || pl.Pipeline.Input == nil {
				e.Reason = "rollback recompute policy cannot schedule recomputation: pipeline unavailable"
				continue
			}
			matched := promotionMatchWatches(promotionPipelineWatches(pl.Pipeline.Input), destRepo, destBranch)
			info := client.PipelineInfo{
				Name:    pl.Pipeline.Name,
				State:   pl.State,
				Stopped: pl.Stopped,
				Input:   pl.Pipeline.Input,
				Service: pl.Pipeline.Service,
			}
			will, reason := promotionEntryReason(info, matched)
			if !will {
				e.Reason = "rollback recompute policy cannot schedule recomputation: " + reason
				continue
			}
			e.WillTrigger = true
			e.EstimatedJobs = 1
			e.Reason = "rollback recompute policy will schedule downstream recomputation"
			summary.WillTrigger++
			summary.EstimatedJobs++
		case promotion.DownstreamRestore:
			pl, err := d.loadPipeline(e.Pipeline)
			if err != nil || pl == nil {
				restoreGaps = append(restoreGaps, client.PromotionGap{
					Item:     "restore_target",
					ID:       e.Pipeline,
					Pipeline: e.Pipeline,
					Reason:   "downstream pipeline is unavailable for restore",
				})
				continue
			}
			outBranch := pl.Pipeline.OutputBranch
			if outBranch == "" {
				outBranch = store.DefaultBranch
			}
			var target string
			var gaps []client.PromotionGap
			if selected.DownstreamConsistency != nil {
				// New records carry durable per-promotion evidence; restore
				// selects the recorded consistent revision and refuses
				// missing, mismatched, or unreadable evidence.
				ev, ok := findPromotionDownstreamConsistency(selected.DownstreamConsistency, e.Pipeline)
				switch {
				case !ok:
					gaps = []client.PromotionGap{{
						Item: "restore_evidence", ID: e.Pipeline, Pipeline: e.Pipeline,
						Reason: fmt.Sprintf("promotion %s has no downstream consistency evidence for pipeline %s", selected.ID, e.Pipeline),
					}}
				case ev.OutputBranch != outBranch:
					gaps = []client.PromotionGap{{
						Item: "restore_evidence", ID: e.Pipeline, Pipeline: e.Pipeline,
						Reason: fmt.Sprintf("recorded consistency evidence targets branch %q, current pipeline output branch is %q", ev.OutputBranch, outBranch),
					}}
				case !ev.Consistent || ev.Revision == "":
					reason := ev.Reason
					if reason == "" {
						reason = "promotion record has no consistent prior downstream revision"
					}
					gaps = []client.PromotionGap{{
						Item: "restore_target", ID: e.Pipeline, Pipeline: e.Pipeline, Reason: reason,
					}}
				case ev.DestinationRevision != "" && ev.DestinationRevision != restoredHead:
					gaps = []client.PromotionGap{{
						Item: "restore_evidence", ID: ev.Revision, Pipeline: e.Pipeline,
						Reason: fmt.Sprintf("recorded consistency evidence targets destination revision %s, not restored revision %s", ev.DestinationRevision, restoredHead),
					}}
				default:
					target, gaps = d.verifyRecordedRestoreTarget(e.Pipeline, outBranch, ev.Revision, removedHead, restoredHead)
				}
			} else {
				// Legacy promotion records predating consistency evidence keep
				// the verified ancestry walk.
				target, gaps = d.rollbackRestoreTarget(e.Pipeline, outBranch, e.CurrentOutputRevision, removedHead, restoredHead)
			}
			if len(gaps) > 0 {
				restoreGaps = append(restoreGaps, gaps...)
				continue
			}
			e.DownstreamOutcome = promotion.DownstreamRestore
			e.RestoreTargetRevision = target
			e.WillTrigger = false
			e.EstimatedJobs = 0
			e.Reason = fmt.Sprintf("rollback restore policy will restore downstream dataset to %s", target)
			summary.Restore++
		}
	}
	if len(restoreGaps) == 0 {
		return nil
	}
	restoreGaps = promotionNormalizeGaps(restoreGaps)
	reason := "restore_target_missing"
	for _, g := range restoreGaps {
		if g.Item != "restore_target" {
			reason = "restore_evidence_unavailable"
			break
		}
	}
	return &promotionAPIError{
		status:  http.StatusConflict,
		code:    "rollback_restore_unavailable",
		message: fmt.Sprintf("rollback restore policy cannot restore downstream dataset %s: %s", restoreGaps[0].Pipeline, restoreGaps[0].Reason),
		reason:  reason,
		details: restoreGaps,
	}
}

// rollbackRestoreTarget walks the downstream output branch's parent chain
// from the current (inconsistent) head to the nearest finished prior revision
// derived from restoredHead and not derived from removedHead, verifying its
// content-addressed evidence. Missing targets/history or unreadable evidence
// are returned as structured gaps; planning never guesses a target.
func (d *daemon) rollbackRestoreTarget(pipeline, outBranch, currentOutput, removedHead, restoredHead string) (string, []client.PromotionGap) {
	if currentOutput == "" {
		return "", []client.PromotionGap{{
			Item: "restore_target", ID: pipeline, Pipeline: pipeline,
			Reason: "downstream output current revision is unavailable",
		}}
	}
	cur, err := d.store.LoadCommitByID(currentOutput)
	if err != nil || cur == nil {
		return "", []client.PromotionGap{{
			Item: "restore_target", ID: currentOutput, Pipeline: pipeline,
			Reason: "current downstream output commit is unavailable",
		}}
	}
	visited := map[string]bool{}
	for !visited[cur.ID] {
		visited[cur.ID] = true
		if cur.ParentID == "" {
			break
		}
		next, err := d.store.LoadCommitByID(cur.ParentID)
		if err != nil || next == nil {
			return "", []client.PromotionGap{{
				Item: "restore_target", ID: cur.ParentID, Pipeline: pipeline,
				Reason: "prior downstream output commit in restore history is unavailable",
			}}
		}
		if !next.Finished {
			return "", []client.PromotionGap{{
				Item: "restore_target", ID: next.ID, Pipeline: pipeline,
				Reason: "candidate restore target is not a finished commit",
			}}
		}
		if next.Repo != pipeline {
			return "", []client.PromotionGap{{
				Item: "restore_target", ID: next.ID, Pipeline: pipeline,
				Reason: fmt.Sprintf("candidate restore target belongs to repo %q, not %q", next.Repo, pipeline),
			}}
		}
		cur = next
		if !d.commitProvenanceContains(cur.ID, restoredHead, map[string]bool{}) {
			continue
		}
		if d.commitProvenanceContains(cur.ID, removedHead, map[string]bool{}) {
			continue
		}
		_, viewGaps := d.promotionViewFiles(cur, "restore")
		gaps := promotionNormalizeGaps(append(d.promotionAncestryGaps(cur), viewGaps...))
		if len(gaps) > 0 {
			for i := range gaps {
				if gaps[i].Pipeline == "" {
					gaps[i].Pipeline = pipeline
				}
			}
			return "", gaps
		}
		return cur.ID, nil
	}
	return "", []client.PromotionGap{{
		Item: "restore_target", ID: currentOutput, Pipeline: pipeline,
		Reason: fmt.Sprintf("no prior finished downstream output derived from restored revision %s is available in branch %s@%s", restoredHead, pipeline, outBranch),
	}}
}

// executeRollbackDownstreamActions performs only the actions selected by the
// applied rollback policy. none does nothing; recompute schedules durable
// normal jobs for direct inconsistent downstream pipelines; restore CASes the
// downstream output branches to their verified prior consistent revisions
// without creating deliveries or notifications.
func (d *daemon) executeRollbackDownstreamActions(rec *client.PromotionRecord) *promotionAPIError {
	switch rec.DownstreamPolicy {
	case "", promotion.DownstreamNone:
		return nil
	case promotion.DownstreamRecompute:
		restored := client.Commit{ID: rec.ResultRevision, Repo: rec.Destination.Repo, Branch: rec.Destination.Branch}
		recomputed := 0
		for i := range rec.Downstream {
			e := &rec.Downstream[i]
			if e.DownstreamOutcome != promotion.DownstreamRecompute || e.Role != "direct" || !e.WillTrigger {
				continue
			}
			id, spawned, err := d.scheduleRollbackRecompute(*e, restored)
			if err != nil {
				pe := promotionErr(http.StatusInternalServerError, "persistence_failed", "schedule recompute for %s: %v", e.Pipeline, err)
				pe.promotionID = rec.ID
				pe.idempotencyKey = rec.IdempotencyKey
				return pe
			}
			if spawned {
				e.RecomputeJobID = id
				recomputed++
			}
		}
		rec.Result.DownstreamRecomputed = recomputed
		rec.Result.DownstreamTriggered = recomputed > 0
		return nil
	case promotion.DownstreamRestore:
		restored := 0
		for i := range rec.Downstream {
			e := &rec.Downstream[i]
			if e.DownstreamOutcome != promotion.DownstreamRestore {
				continue
			}
			if e.RestoreTargetRevision == "" {
				return rollbackRestoreActionError(rec, e.Pipeline, "restore target revision is missing")
			}
			pl, err := d.loadPipeline(e.Pipeline)
			if err != nil || pl == nil {
				return rollbackRestoreActionError(rec, e.Pipeline, "downstream pipeline is unavailable")
			}
			outBranch := pl.Pipeline.OutputBranch
			if outBranch == "" {
				outBranch = store.DefaultBranch
			}
			if _, err := d.store.RetargetBranchExpected(e.Pipeline, outBranch, e.RestoreTargetRevision, e.CurrentOutputRevision); err != nil {
				return rollbackRestoreActionError(rec, e.Pipeline, err.Error())
			}
			restored++
		}
		rec.Result.DownstreamRestored = restored
		return nil
	default:
		pe := promotionErr(http.StatusBadRequest, "invalid_downstream_policy", "unknown rollback downstream policy %q", rec.DownstreamPolicy)
		pe.promotionID = rec.ID
		pe.idempotencyKey = rec.IdempotencyKey
		return pe
	}
}

func rollbackRestoreActionError(rec *client.PromotionRecord, pipeline, reason string) *promotionAPIError {
	pe := rollbackUnavailableErr("restore_target_conflict",
		"rollback restore could not restore downstream dataset %s: %s", pipeline, reason)
	pe.code = "rollback_restore_unavailable"
	pe.promotionID = rec.ID
	pe.idempotencyKey = rec.IdempotencyKey
	return pe
}

// scheduleRollbackRecompute creates and dispatches one durable normal job for
// a direct inconsistent downstream pipeline bound to the restored watched
// branch. Existing active input pairings are reused (no duplicate job).
func (d *daemon) scheduleRollbackRecompute(entry client.PromotionDownstreamEntry, restored client.Commit) (string, bool, error) {
	pl, err := d.loadPipeline(entry.Pipeline)
	if err != nil || pl == nil || pl.Pipeline.Input == nil {
		return "", false, nil
	}
	if pl.Stopped || pl.State == stateFailure || pl.State == stateCrashed || pl.Pipeline.Service != nil {
		return "", false, nil
	}
	if !pipelineConsumes(pl.Pipeline.Input, restored.Repo, restored.Branch) {
		return "", false, nil
	}
	heads := d.pairHeadsForCommit(pl.Pipeline.Input, restored)
	rt := d.runtime()
	rt.triggerMu.Lock()
	if d.hasRunningJobWithInputs(pl.Pipeline.Name, heads) || !d.crossPairingConsistent(heads) {
		rt.triggerMu.Unlock()
		return "", false, nil
	}
	id := newJobID(d.name)
	jr, planErr := newJobRecForMode(*pl, heads, id, execution.ModeNormal, jobPlanOptions{})
	if planErr != nil {
		rt.triggerMu.Unlock()
		return "", false, nil
	}
	if err := d.saveJob(jr); err != nil {
		rt.triggerMu.Unlock()
		return "", false, err
	}
	rt.triggerMu.Unlock()
	reqHeads, err := d.requestHeads(jr)
	if err != nil {
		_ = d.saveJobRecorder(jr).Fail("execution request: "+err.Error(), "execution request failure")
		return id, true, nil
	}
	propagated := d.propagatedFailure(jr.InputCommits)
	d.spawnJob(pl, reqHeads, propagated, id, jr)
	return id, true, nil
}
