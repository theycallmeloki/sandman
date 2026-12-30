package main

import (
	"sandman/client"
	"sandman/internal/promotion"
	"sandman/internal/promotion/evidence"
)

func (d *daemon) buildPromotionPlan(req client.PromotionPlanRequest, sourceRef promotion.SourceRef, destRef promotion.DestinationRef, resolvedPolicy ...promotion.PolicyResolution) (client.PromotionPlan, *promotionAPIError) {
	reader := d.promotionEvidence()
	src, errSource := reader.ResolveSource(sourceRef)
	if errSource != nil {
		return client.PromotionPlan{}, promotionEvidenceError(errSource)
	}
	dest, errDest := reader.ResolveDestination(destRef, src.Rec.Repo)
	if errDest != nil {
		return client.PromotionPlan{}, promotionEvidenceError(errDest)
	}
	destRepo, destBranch, destRefCanonical, destHeadID := dest.Repo, dest.Branch, dest.Ref, dest.Head.ID
	if src.Rec.Repo != destRepo {
		return client.PromotionPlan{}, promotionErr(422, "promotion_cross_repo_unsupported",
			"source commit %s belongs to repo %q; destination is repo %q", src.Rec.ID, src.Rec.Repo, destRepo)
	}
	var policyRes promotion.PolicyResolution
	if len(resolvedPolicy) > 0 {
		policyRes = resolvedPolicy[0]
	} else {
		var policyErr *promotionAPIError
		policyRes, policyErr = d.resolvePromotionEnvironmentPolicy(destRepo, req.ValidationPolicy, req.AllowEmpty, req.Override != nil)
		if policyErr != nil {
			return client.PromotionPlan{}, policyErr
		}
	}
	req.ValidationPolicy = policyRes.ValidationPolicy
	req.AllowEmpty = policyRes.AllowEmpty

	verified, errEvidence := reader.Inspect(src.Rec, dest, promotion.ActionPromote, req.MaxDiffFiles)
	if errEvidence != nil {
		return client.PromotionPlan{}, promotionEvidenceError(errEvidence)
	}
	openCommits, managedCommits := verified.OpenCommits, verified.ManagedCommits
	provenance, apiErr := d.promotionProvenance(src.Rec)
	if apiErr != nil {
		return client.PromotionPlan{}, apiErr
	}
	checks := d.promotionValidationChecks(src.Rec, provenance)
	validation, validationBlocking, validationWarnings, overrideErr := promotion.AggregateValidationWithOverride(req.ValidationPolicy, src.Rec.ID, checks, req.Override)
	if overrideErr != nil {
		return client.PromotionPlan{}, promotionErr(400, "invalid_override", "%s", overrideErr.Error())
	}
	promotion.AnnotateOverridePolicy(&validation, req.Override != nil, policyRes.PolicySource)

	noChanges := src.Rec.ID == destHeadID
	rollbackRevision := (*string)(nil)
	if !noChanges {
		rollbackRevision = new(destHeadID)
	}

	blocking, warnings := promotion.PlanNotices(promotion.ActionPromote, destRepo, src.Rec.Empty, req.AllowEmpty,
		openCommits, managedCommits, validationBlocking, validationWarnings)

	delivery := d.promotionDeliveryPreview(destRepo, destBranch, src.Rec.ID, noChanges)

	gateReason := ""
	if noChanges {
		gateReason = "no-op promotion does not notify downstream"
	} else if delivery.Action == "already_delivered" {
		gateReason = "delivery already delivered for this revision"
	}
	downstream, summary, apiErr := d.promotionDownstream(destRepo, destBranch, gateReason)
	if apiErr != nil {
		return client.PromotionPlan{}, apiErr
	}
	downstreamConsistency := d.capturePromotionDownstreamConsistency(destHeadID, src.Rec.ID, destRepo, destBranch, downstream)
	protectedBranch, protErr := d.protectedBranchForRepo(destRepo, destBranch)
	if protErr != nil {
		return client.PromotionPlan{}, promotionErr(500, "internal_error", "resolve protected branch policy: %v", protErr)
	}

	plan := client.PromotionPlan{
		SchemaVersion:    promotion.SchemaVersion,
		DryRun:           true,
		Action:           promotion.ActionPromote,
		ValidationPolicy: req.ValidationPolicy,
		AllowEmpty:       req.AllowEmpty,
		Source: client.PromotionRevision{
			Ref:          src.Ref,
			Repo:         src.Rec.Repo,
			Branch:       src.Branch,
			Commit:       src.Rec.ID,
			OriginBranch: src.Rec.Branch,
			Parent:       src.Rec.ParentID,
			Description:  src.Rec.Description,
			CreatedAt:    src.Rec.CreatedAt,
			Finished:     src.Rec.Finished,
			Empty:        src.Rec.Empty,
		},
		Destination: client.PromotionDestination{
			Ref:         destRefCanonical,
			Repo:        destRepo,
			Branch:      destBranch,
			OpenCommits: openCommits,
		},
		ExpectedDestinationHead: destHeadID,
		ResultRevision:          src.Rec.ID,
		RollbackRevision:        rollbackRevision,
		NoChanges:               noChanges,
		Applyable:               len(blocking) == 0,
		Blocking:                blocking,
		Warnings:                warnings,
		Diff:                    verified.Diff,
		Provenance:              provenance,
		Validation:              validation,
		Downstream:              downstream,
		DownstreamSummary:       summary,
		DownstreamConsistency:   downstreamConsistency,
		ManagedCommits:          managedCommits,
		Delivery:                delivery,
		ProtectedBranch:         protectedBranch,
	}
	if apiErr := d.evaluatePromotionApprovalPlan(&plan, policyRes); apiErr != nil {
		return client.PromotionPlan{}, apiErr
	}
	planHash, err := promotion.PlanHash(plan)
	if err != nil {
		return client.PromotionPlan{}, promotionErr(500, "internal_error", "compute plan hash: %v", err)
	}
	plan.PlanHash = planHash
	return plan, nil
}

func (d *daemon) promotionEvidence() evidence.Reader { return evidence.Reader{Store: d.store} }

func promotionEvidenceError(err *evidence.Error) *promotionAPIError {
	return &promotionAPIError{status: err.Status, code: err.Code, message: err.Message, details: err.Details}
}

func (d *daemon) promotionDownstream(destRepo, destBranch, gateReason string) ([]client.PromotionDownstreamEntry, client.PromotionDownstreamSummary, *promotionAPIError) {
	summary := client.PromotionDownstreamSummary{}
	infos, err := d.listPipelinesFiltered(nil, "", true)
	if err != nil {
		return nil, summary, promotionErr(500, "internal_error", "list pipelines: %v", err)
	}
	entries, summary := promotion.Downstream(infos, destRepo, destBranch, gateReason)
	return entries, summary, nil
}

func (d *daemon) promotionDeliveryPreview(repo, branch, resultRevision string, noChanges bool) client.PromotionDelivery {
	key := publicationKey(repo, branch, resultRevision)
	rec, existing := d.loadCommitDelivery(key)
	preview := client.PromotionDelivery{
		Key:      key,
		Existing: existing,
		Action:   "none",
	}
	if existing {
		preview.ExistingState = rec.State
	}
	if noChanges {
		preview.Notify = false
		preview.Action = "none"
		preview.Reason = "no-op promotion does not notify downstream"
		return preview
	}
	if !existing {
		preview.Notify = true
		preview.Action = "create"
		return preview
	}
	switch rec.State {
	case deliveryDelivered:
		preview.Notify = false
		preview.Action = "already_delivered"
		preview.Reason = "delivery already delivered for this revision"
	case deliverySuppressed:
		preview.Notify = true
		preview.Action = "promote"
	case deliveryPending, deliveryDelivering:
		if rec.Notify {
			preview.Notify = true
			preview.Action = "resume"
		} else {
			preview.Notify = true
			preview.Action = "promote"
		}
	default:
		// Legacy/never-started record: Promoted() makes it pending+notify.
		preview.Notify = true
		preview.Action = "promote"
	}
	return preview
}
