package main

// Read-only parser and assembler for POST /api/v1/promotions/plan. Every
// operation here is a read: refs, commits, views, blobs, job records,
// quality sidecars, pipeline specs, and delivery records are loaded without
// creating or mutating control-plane state.

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"sandman/client"
	"sandman/internal/promotion"
	"sandman/internal/store"
)

type promotionResolvedSource struct {
	Rec    *store.CommitRec
	Ref    string
	Repo   string
	Branch string // ref branch; empty for explicit commit or tag refs
}

type promotionFile struct {
	hash string
	size uint64
}

func (d *daemon) buildPromotionPlan(req client.PromotionPlanRequest, sourceRef promotion.SourceRef, destRef promotion.DestinationRef, resolvedPolicy ...promotion.PolicyResolution) (client.PromotionPlan, *promotionAPIError) {
	src, apiErr := d.resolvePromotionSource(sourceRef)
	if apiErr != nil {
		return client.PromotionPlan{}, apiErr
	}
	destRepo, destBranch, destRefCanonical, destHeadID, destHeadRec, apiErr := d.resolvePromotionDestination(destRef, src.Rec.Repo)
	if apiErr != nil {
		return client.PromotionPlan{}, apiErr
	}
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

	// Content-addressed evidence: source ancestry and view blobs, then the
	// destination base view blobs needed for the diff.
	sourceView, viewGaps := d.promotionViewFiles(src.Rec, "source")
	sourceGaps := promotionNormalizeGaps(append(d.promotionAncestryGaps(src.Rec), viewGaps...))
	if len(sourceGaps) > 0 {
		return client.PromotionPlan{}, &promotionAPIError{
			status:  409,
			code:    "source_evidence_unavailable",
			message: "source revision evidence is unavailable: " + sourceGaps[0].Item + " " + sourceGaps[0].ID,
			details: sourceGaps,
		}
	}
	baseView := sourceView
	if src.Rec.ID != destHeadID {
		var baseGaps []client.PromotionGap
		baseView, baseGaps = d.promotionViewFiles(destHeadRec, "base")
		baseGaps = promotionNormalizeGaps(baseGaps)
		if len(baseGaps) > 0 {
			return client.PromotionPlan{}, &promotionAPIError{
				status:  409,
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

	blocking := []client.PromotionBlocking{}
	warnings := []string{}
	if src.Rec.Empty && !req.AllowEmpty {
		blocking = append(blocking, client.PromotionBlocking{
			Code:    "source_empty",
			Message: "source revision is empty; pass allowEmpty to promote it",
		})
	}
	if src.Rec.Empty && req.AllowEmpty {
		warnings = append(warnings, "source revision is empty and allowed by allowEmpty")
	}
	blocking = append(blocking, validationBlocking...)
	warnings = append(warnings, validationWarnings...)
	if len(openCommits) > 0 {
		warnings = append(warnings, fmt.Sprintf("destination branch has %d open commit(s): %s; finishing them after expansion requires rebase",
			len(openCommits), strings.Join(openCommits, ", ")))
	}
	if w := promotion.ManagedCommitWarning(destRepo, managedCommits); w != "" {
		warnings = append(warnings, w)
	}
	blocking = promotionNormalizeBlocking(blocking)
	warnings = promotionNormalizeStrings(warnings)

	diff := promotionBuildDiff(baseView, sourceView, destHeadID, src.Rec.ID, req.MaxDiffFiles)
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
		Diff:                    diff,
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

// ---- source and destination resolution ----

func (d *daemon) promotionRepoExists(repo string) (bool, *promotionAPIError) {
	_, err := d.store.BranchRefs(repo)
	if err == nil {
		return true, nil
	}
	if errors.Is(err, store.ErrNotFound) || promotionIsNotFound(err) {
		return false, nil
	}
	return false, promotionErr(500, "internal_error", "inspect repo %q: %v", repo, err)
}

func (d *daemon) resolvePromotionSource(ref promotion.SourceRef) (promotionResolvedSource, *promotionAPIError) {
	if ref.ExplicitCommit {
		if ref.Repo != "" {
			exists, apiErr := d.promotionRepoExists(ref.Repo)
			if apiErr != nil {
				return promotionResolvedSource{}, apiErr
			}
			if !exists {
				return promotionResolvedSource{}, promotionErr(404, "source_not_found", "source repository %q not found", ref.Repo)
			}
			rec, err := d.store.LoadCommit(ref.Repo, ref.Ref)
			if err != nil {
				return promotionResolvedSource{}, promotionErr(404, "source_not_found", "source commit %q not found in repo %q", ref.Ref, ref.Repo)
			}
			if !rec.Finished {
				return promotionResolvedSource{}, promotionErr(409, "source_unfinished", "source commit %q is not finished", rec.ID)
			}
			return promotionResolvedSource{
				Rec:  rec,
				Ref:  ref.Repo + "@" + ref.Ref,
				Repo: ref.Repo,
			}, nil
		}
		rec, err := d.store.LoadCommitByID(ref.Ref)
		if err != nil {
			return promotionResolvedSource{}, promotionErr(404, "source_not_found", "source commit %q not found", ref.Ref)
		}
		if !store.ValidName(rec.Repo) || rec.Repo == "spec" {
			return promotionResolvedSource{}, promotionErr(400, "invalid_source_ref", "source commit %q is in an internal repository", ref.Ref)
		}
		if !rec.Finished {
			return promotionResolvedSource{}, promotionErr(409, "source_unfinished", "source commit %q is not finished", rec.ID)
		}
		return promotionResolvedSource{
			Rec:  rec,
			Ref:  rec.Repo + "@" + rec.ID,
			Repo: rec.Repo,
		}, nil
	}

	exists, apiErr := d.promotionRepoExists(ref.Repo)
	if apiErr != nil {
		return promotionResolvedSource{}, apiErr
	}
	if !exists {
		return promotionResolvedSource{}, promotionErr(404, "source_not_found", "source repository %q not found", ref.Repo)
	}
	if head, err := d.store.BranchHead(ref.Repo, ref.Ref); err == nil && head != "" {
		rec, lerr := d.store.LoadCommit(ref.Repo, head)
		if lerr != nil {
			return promotionResolvedSource{}, promotionErr(404, "source_not_found", "source branch %q head commit %q not found", ref.Ref, head)
		}
		if !rec.Finished {
			return promotionResolvedSource{}, promotionErr(409, "source_unfinished", "source branch %q head commit %q is not finished", ref.Ref, rec.ID)
		}
		return promotionResolvedSource{
			Rec:    rec,
			Ref:    ref.Repo + "@" + ref.Ref,
			Repo:   ref.Repo,
			Branch: ref.Ref,
		}, nil
	}
	for _, tag := range []string{ref.Repo + "@" + ref.Ref, ref.Ref} {
		data, err := d.store.GetTag(tag)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) || promotionIsNotFound(err) || os.IsNotExist(err) {
				continue
			}
			// The tag ref exists but its payload blob is unreadable.
			if strings.Contains(err.Error(), "tag") {
				continue
			}
			return promotionResolvedSource{}, promotionErr(404, "source_not_found", "source tag %q is unreadable", tag)
		}
		payload := strings.TrimSpace(string(data))
		if !store.IsCommitID(payload) {
			return promotionResolvedSource{}, promotionErr(400, "invalid_source_ref", "tag %q does not reference a 16-hex commit id", tag)
		}
		rec, lerr := d.store.LoadCommit(ref.Repo, payload)
		if lerr != nil {
			return promotionResolvedSource{}, promotionErr(404, "source_not_found", "tag %q references commit %q which is not in repo %q", tag, payload, ref.Repo)
		}
		if !rec.Finished {
			return promotionResolvedSource{}, promotionErr(409, "source_unfinished", "source commit %q is not finished", rec.ID)
		}
		return promotionResolvedSource{
			Rec:  rec,
			Ref:  ref.Repo + "@" + ref.Ref,
			Repo: ref.Repo,
		}, nil
	}
	return promotionResolvedSource{}, promotionErr(404, "source_not_found", "source revision %q not found in repo %q", ref.Ref, ref.Repo)
}

func (d *daemon) resolvePromotionDestination(ref promotion.DestinationRef, sourceRepo string) (repo, branch, canonical, headID string, headRec *store.CommitRec, apiErr *promotionAPIError) {
	repo = ref.Repo
	if ref.Bare {
		if sourceRepo == "" {
			return "", "", "", "", nil, promotionErr(400, "invalid_destination_ref", "bare destination branch requires a source repository")
		}
		repo = sourceRepo
	}
	if !store.ValidName(repo) || repo == "spec" {
		return "", "", "", "", nil, promotionErr(400, "invalid_destination_ref", "invalid destination repository %q", repo)
	}
	branch = ref.Branch
	exists, apiErr := d.promotionRepoExists(repo)
	if apiErr != nil {
		return "", "", "", "", nil, apiErr
	}
	if !exists {
		return "", "", "", "", nil, promotionErr(404, "destination_repo_not_found", "destination repository %q not found", repo)
	}
	head, err := d.store.BranchHead(repo, branch)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) || promotionIsNotFound(err) || os.IsNotExist(err) {
			return "", "", "", "", nil, promotionErr(404, "destination_branch_not_found", "destination branch %q not found in repo %q", branch, repo)
		}
		return "", "", "", "", nil, promotionErr(500, "internal_error", "inspect destination branch %q: %v", branch, err)
	}
	if head == "" {
		return "", "", "", "", nil, promotionErr(404, "destination_branch_not_found", "destination branch %q has no finished head", branch)
	}
	rec, err := d.store.LoadCommit(repo, head)
	if err != nil || !rec.Finished {
		return "", "", "", "", nil, promotionErr(404, "destination_branch_not_found", "destination branch %q has no finished head", branch)
	}
	return repo, branch, repo + "@" + branch, rec.ID, rec, nil
}

// promotionManagedCommitDiagnostics is the read-only destination-repository
// scoped lifecycle count adapter for managed output commits.
func (d *daemon) promotionManagedCommitDiagnostics(repo string) *client.PromotionManagedCommitDiagnostics {
	if d.store == nil {
		return nil
	}
	sum := d.store.ManagedCommitSummaryForRepo(repo)
	if sum.Total == 0 {
		return nil
	}
	return &client.PromotionManagedCommitDiagnostics{
		Total:     sum.Total,
		Open:      sum.Open,
		Abandoned: sum.Abandoned,
		Retained:  sum.Retained,
		Discarded: sum.Discarded,
	}
}
