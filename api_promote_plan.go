package main

// Read-only parser and assembler for POST /api/v1/promotions/plan. Every
// operation here is a read: refs, commits, views, blobs, job records,
// quality sidecars, pipeline specs, and delivery records are loaded without
// creating or mutating control-plane state.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode/utf8"

	"sandman/client"
	"sandman/internal/assessment"
	"sandman/internal/disposition"
	"sandman/internal/promotion"
	"sandman/internal/provenance"
	"sandman/internal/quality"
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

func (d *daemon) buildPromotionPlan(req client.PromotionPlanRequest, sourceRef promotion.SourceRef, destRef promotion.DestinationRef) (client.PromotionPlan, *promotionAPIError) {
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
	policyRes, policyErr := d.resolvePromotionEnvironmentPolicy(destRepo, req.ValidationPolicy, req.AllowEmpty, req.Override != nil)
	if policyErr != nil {
		return client.PromotionPlan{}, policyErr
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
	if w := promotionManagedCommitWarning(destRepo, managedCommits); w != "" {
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

// ---- evidence and diff ----

func (d *daemon) promotionAncestryGaps(rec *store.CommitRec) []client.PromotionGap {
	gaps := []client.PromotionGap{}
	seen := map[string]bool{rec.ID: true}
	for cur := rec; cur != nil; {
		if cur.Empty {
			break
		}
		parentID := cur.ParentID
		if parentID == "" {
			break
		}
		if seen[parentID] {
			gaps = append(gaps, client.PromotionGap{Item: "ancestor_commit", ID: parentID, Reason: "commit ancestry contains a cycle"})
			break
		}
		parent, err := d.store.LoadCommit(cur.Repo, parentID)
		if err != nil {
			gaps = append(gaps, client.PromotionGap{Item: "ancestor_commit", ID: parentID, Reason: "view ancestor commit is not readable"})
			break
		}
		if parent.Repo != "" && cur.Repo != "" && parent.Repo != cur.Repo {
			gaps = append(gaps, client.PromotionGap{Item: "ancestor_commit", ID: parentID, Reason: "view ancestor commit belongs to another repository"})
			break
		}
		if !parent.Finished {
			gaps = append(gaps, client.PromotionGap{Item: "ancestor_commit", ID: parentID, Reason: "view ancestor commit is not finished"})
		}
		seen[parentID] = true
		cur = parent
	}
	return gaps
}

// promotionViewFiles resolves rec's view and verifies every referenced blob
// (readable, size-matching, content-addressed) while computing cached
// content hashes used by the diff. role prefixes gap items ("source_blob"
// or "base_blob").
func (d *daemon) promotionViewFiles(rec *store.CommitRec, role string) (map[string]promotionFile, []client.PromotionGap) {
	out := map[string]promotionFile{}
	view, err := d.store.ResolveViewByID(rec.ID)
	if err != nil {
		return out, []client.PromotionGap{{
			Item:   role + "_view",
			ID:     rec.ID,
			Reason: "resolved view is unavailable",
		}}
	}
	gaps := []client.PromotionGap{}
	for path, entry := range view {
		h := sha256.New()
		var total uint64
		broken := false
		for _, part := range entry.Parts() {
			if part.Overwrite {
				h = sha256.New()
				total = 0
			}
			b, err := d.store.ReadBlob(part.SHA)
			if err != nil {
				gaps = append(gaps, client.PromotionGap{
					Item:   role + "_blob",
					ID:     part.SHA,
					Reason: "blob is not readable",
				})
				broken = true
				continue
			}
			if uint64(len(b)) != part.Size {
				gaps = append(gaps, client.PromotionGap{
					Item:   role + "_blob",
					ID:     part.SHA,
					Reason: "blob size does not match the content-addressed record",
				})
				broken = true
				continue
			}
			sum := sha256.Sum256(b)
			if hex.EncodeToString(sum[:]) != part.SHA {
				gaps = append(gaps, client.PromotionGap{
					Item:   role + "_blob",
					ID:     part.SHA,
					Reason: "blob content does not match its content address",
				})
				broken = true
				continue
			}
			_, _ = h.Write(b)
			total += part.Size
		}
		if broken {
			continue
		}
		out[path] = promotionFile{hash: hex.EncodeToString(h.Sum(nil)), size: total}
	}
	return out, promotionNormalizeGaps(gaps)
}

func promotionBuildDiff(base, head map[string]promotionFile, baseRevision, headRevision string, maxFiles int) client.PromotionDiff {
	diff := client.PromotionDiff{
		BaseRevision: baseRevision,
		HeadRevision: headRevision,
		Files:        []client.PromotionDiffFile{},
	}
	for _, f := range base {
		diff.BaseBytes += f.size
	}
	for _, f := range head {
		diff.HeadBytes += f.size
	}
	diff.DeltaBytes = int64(diff.HeadBytes) - int64(diff.BaseBytes)

	pathSet := make(map[string]struct{}, len(base)+len(head))
	for p := range base {
		pathSet[p] = struct{}{}
	}
	for p := range head {
		pathSet[p] = struct{}{}
	}
	paths := make([]string, 0, len(pathSet))
	for p := range pathSet {
		paths = append(paths, p)
	}
	sort.Strings(paths)

	for _, p := range paths {
		b, bok := base[p]
		h, hok := head[p]
		var entry client.PromotionDiffFile
		switch {
		case bok && hok:
			if b.hash == h.hash && b.size == h.size {
				continue
			}
			entry = client.PromotionDiffFile{
				Path:       p,
				Change:     "modified",
				BaseHash:   b.hash,
				NewHash:    h.hash,
				BaseSize:   b.size,
				NewSize:    h.size,
				DeltaBytes: int64(h.size) - int64(b.size),
			}
			diff.Counts.Modified++
		case hok:
			entry = client.PromotionDiffFile{
				Path:       p,
				Change:     "added",
				NewHash:    h.hash,
				BaseSize:   0,
				NewSize:    h.size,
				DeltaBytes: int64(h.size),
			}
			diff.Counts.Added++
		case bok:
			entry = client.PromotionDiffFile{
				Path:       p,
				Change:     "deleted",
				BaseHash:   b.hash,
				BaseSize:   b.size,
				NewSize:    0,
				DeltaBytes: -int64(b.size),
			}
			diff.Counts.Deleted++
		}
		diff.TotalChanges++
		if len(diff.Files) < maxFiles {
			diff.Files = append(diff.Files, entry)
		}
	}
	diff.Truncated = diff.TotalChanges > len(diff.Files)
	return diff
}

func (d *daemon) promotionOpenCommits(repo, branch string) ([]string, *promotionAPIError) {
	out := []string{}
	dir := filepath.Join(d.store.RepoDir(repo), "commits")
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return out, nil
		}
		return nil, promotionErr(500, "internal_error", "list destination commits: %v", err)
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		id := strings.TrimSuffix(e.Name(), ".json")
		rec, err := d.store.LoadCommit(repo, id)
		if err != nil {
			continue
		}
		if rec.Branch == branch && rec.Started && !rec.Finished {
			out = append(out, id)
		}
	}
	sort.Strings(out)
	return out, nil
}

// ---- provenance ----

func (d *daemon) promotionProvenance(sourceRec *store.CommitRec) (client.PromotionProvenance, *promotionAPIError) {
	prov := client.PromotionProvenance{
		SourceCommit:       sourceRec.ID,
		RecordedProvenance: append([]string{}, sourceRec.Provenance...),
		ProducerJobs:       []client.PromotionProducerJob{},
		Unavailable:        []client.PromotionGap{},
	}
	scan := d.scanPromotionDispositions(sourceRec.Repo, sourceRec.ID)
	managedSource := promotionSourceManaged(sourceRec, scan)
	gaps := []client.PromotionGap{}
	addGap := func(item, id, pipeline, reason string) {
		gaps = append(gaps, client.PromotionGap{Item: item, ID: id, Pipeline: pipeline, Reason: reason})
	}
	for _, id := range sourceRec.Provenance {
		if id == "" {
			continue
		}
		rec, err := d.store.LoadCommitByID(id)
		if err != nil {
			addGap("provenance_commit", id, "", "recorded provenance commit is unavailable")
			continue
		}
		if !rec.Finished {
			addGap("provenance_commit", id, rec.Branch, "recorded provenance commit is not finished")
		}
	}

	// Producer membership comes from the reverse provenance index for the
	// selected revision (verified and re-projected for this key when stale),
	// never from a scan of historical job directories.
	rev, lerr := d.lookupProvenanceReadOnly(sourceRec.Repo, sourceRec.ID)
	if lerr != nil {
		return prov, promotionErr(500, "internal_error", "resolve revision provenance: %v", lerr)
	}
	candidateSet := map[string]bool{}
	for _, p := range rev.Producers {
		if p.Kind == "job" && p.JobID != "" {
			candidateSet[p.JobID] = true
		}
	}
	for _, g := range rev.Gaps {
		if g.Code == provenance.GapMissingProducerJob && g.Subject != "" {
			candidateSet[g.Subject] = true
		}
	}
	if rev.CommitRecord.ManagedJobID != "" {
		candidateSet[rev.CommitRecord.ManagedJobID] = true
	}
	if sourceRec.ManagedJobID != "" {
		candidateSet[sourceRec.ManagedJobID] = true
	}
	if managedSource {
		for _, rec := range scan.Valid {
			if id := dispositionRecordJobID(rec); id != "" {
				candidateSet[id] = true
			}
		}
		for _, issue := range scan.Issues {
			if issue.JobID != "" {
				candidateSet[issue.JobID] = true
			}
		}
		if len(candidateSet) == 0 {
			id := sourceRec.ManagedJobID
			if id == "" {
				id = sourceRec.ID
			}
			candidateSet[id] = true
		}
	}
	candidates := make([]string, 0, len(candidateSet))
	for id := range candidateSet {
		if id != "" {
			candidates = append(candidates, id)
		}
	}
	sort.Strings(candidates)
	seenProducerJobs := map[string]bool{}
	for _, dirID := range candidates {
		b, err := os.ReadFile(filepath.Join(d.jobDir(dirID), "job.json"))
		if err != nil {
			continue
		}
		rec, derr := decodeJobRec(b)
		if derr != nil {
			var minimal struct {
				OutputCommit string `json:"outputCommit"`
				Pipeline     string `json:"pipeline"`
			}
			if json.Unmarshal(b, &minimal) == nil && minimal.OutputCommit == sourceRec.ID {
				addGap("job_record", dirID, minimal.Pipeline, "producing job record is unreadable")
			}
			continue
		}
		if rec.OutputCommit != sourceRec.ID {
			continue
		}
		jobID := rec.ID
		if jobID == "" {
			jobID = dirID
		}
		seenProducerJobs[jobID] = true
		planHash := rec.ExecutionPlanHash
		if planHash == "" && rec.ExecutionPlan != nil {
			planHash = rec.ExecutionPlan.IdentityHash()
		}
		bindings := []client.PromotionInputBinding{}
		if len(rec.InputBindings) > 0 {
			for _, b := range rec.InputBindings {
				p := append([]int{}, b.Path...)
				if p == nil {
					p = []int{}
				}
				bindings = append(bindings, client.PromotionInputBinding{
					Path: p, Key: b.Key, Name: b.Name, Repo: b.Repo, Branch: b.Branch, Commit: b.Commit,
				})
			}
		} else if rec.Input != nil {
			manifestInputs, berr := d.lineageBindings(rec)
			if berr != nil {
				addGap("input_bindings", jobID, rec.Pipeline, "input bindings could not be reconstructed")
			}
			for _, b := range manifestInputs {
				p := append([]int{}, b.Path...)
				if p == nil {
					p = []int{}
				}
				bindings = append(bindings, client.PromotionInputBinding{
					Path: p, Key: b.Key, Name: b.Name, Repo: b.Repo, Branch: b.Branch, Commit: b.Commit,
				})
			}
		}
		inputCommits := append([]string{}, rec.InputCommits...)
		if inputCommits == nil {
			inputCommits = []string{}
		}
		manifestAvailable := rec.Manifest != nil
		manifestID := ""
		if manifestAvailable {
			manifestID = rec.Manifest.ID
		} else {
			addGap("manifest", jobID, rec.Pipeline, "producing job manifest is unavailable")
		}
		image := rec.Image
		var digest *string
		if rec.ImageDigest != nil {
			digest = new(*rec.ImageDigest)
		}
		if rec.Manifest != nil {
			if image == "" {
				image = rec.Manifest.Image
			}
			if digest == nil && rec.Manifest.ImageDigest != nil {
				digest = new(*rec.Manifest.ImageDigest)
			}
		}
		if image == "" && rec.Transform != nil {
			image = rec.Transform.Image
		}
		execIdentityKey := ""
		if rec.ExecutionIdentity != nil {
			execIdentityKey = rec.ExecutionIdentity.Key()
		}
		qualitySummaryState := ""
		if rec.Quality != nil {
			qualitySummaryState = rec.Quality.State
		}
		pj := client.PromotionProducerJob{
			JobID:                   jobID,
			Pipeline:                rec.Pipeline,
			PipelineVersion:         rec.Version,
			SpecCommit:              rec.SpecCommit,
			ExecutionPlanHash:       planHash,
			ExecutionIdentityKey:    execIdentityKey,
			ManifestID:              manifestID,
			ManifestAvailable:       manifestAvailable,
			State:                   rec.State,
			OutputCommit:            rec.OutputCommit,
			Image:                   image,
			ImageDigest:             digest,
			InputBindings:           bindings,
			InputCommits:            inputCommits,
			Finished:                rec.Finished,
			Datums:                  promotionDatumCounts(rec),
			PartialOutput:           promotionProducerPartialOutput(rec),
			Eligible:                true,
			BlockingReasons:         []string{},
			QualityState:            qualitySummaryState,
			QualityContract:         promotionQualityContract(rec.QualityContract),
			ProducerRecordAvailable: true,
		}
		if managedSource {
			recs := scan.validForJob(jobID)
			issues := scan.issuesForJob(jobID)
			if len(recs) == 1 && len(issues) == 0 {
				drec := recs[0]
				pj.DispositionID = drec.ID
				pj.DispositionHash = drec.RecordHash
				pj.DispositionSource = drec.Source
				pj.DispositionCompleteness = drec.Completeness
				pj.DispositionOwnership = drec.Ownership
				if (rec.DispositionID != "" && rec.DispositionID != drec.ID) ||
					(rec.DispositionHash != "" && rec.DispositionHash != drec.RecordHash) {
					addGap("producer_disposition", jobID, rec.Pipeline, "job disposition anchors do not match the durable producer disposition")
				}
			} else {
				pj.DispositionSource = "missing"
				pj.DispositionCompleteness = disposition.CompletenessUnknown
				pj.DispositionOwnership = disposition.OwnershipManaged
			}
		}
		prov.ProducerJobs = append(prov.ProducerJobs, pj)
	}
	if managedSource {
		for _, jobID := range candidates {
			if jobID == "" || seenProducerJobs[jobID] {
				continue
			}
			recs := scan.validForJob(jobID)
			issues := scan.issuesForJob(jobID)
			if len(recs) == 1 && len(issues) == 0 {
				drec := recs[0]
				pj := d.dispositionSynthesizedProducer(drec, sourceRec.ID)
				addGap("job_record", jobID, pj.Pipeline, "producing job record is unavailable; durable producer disposition exists")
				prov.ProducerJobs = append(prov.ProducerJobs, pj)
				seenProducerJobs[jobID] = true
				continue
			}
			if len(issues) > 0 {
				issue := issues[0]
				pj := dispositionIssueProducer(issue, sourceRec.ID)
				addGap("producer_disposition", jobID, pj.Pipeline, issue.Code+": "+issue.Reason)
				prov.ProducerJobs = append(prov.ProducerJobs, pj)
				seenProducerJobs[jobID] = true
				continue
			}
			if len(recs) == 0 {
				pj := client.PromotionProducerJob{
					JobID:                   jobID,
					Pipeline:                sourceRec.ManagedPipeline,
					ManifestID:              "",
					ManifestAvailable:       false,
					State:                   stateValueMissing,
					OutputCommit:            sourceRec.ID,
					InputBindings:           []client.PromotionInputBinding{},
					InputCommits:            []string{},
					Eligible:                false,
					BlockingReasons:         []string{},
					DispositionSource:       "missing",
					DispositionCompleteness: disposition.CompletenessUnknown,
					DispositionOwnership:    disposition.OwnershipManaged,
					ProducerRecordAvailable: false,
				}
				addGap("producer_disposition", jobID, sourceRec.ManagedPipeline, "required durable producer disposition is missing for managed output revision")
				prov.ProducerJobs = append(prov.ProducerJobs, pj)
				seenProducerJobs[jobID] = true
			}
		}
		for i := range prov.ProducerJobs {
			pj := &prov.ProducerJobs[i]
			if !pj.ProducerRecordAvailable {
				continue
			}
			issues := scan.issuesForJob(pj.JobID)
			if len(issues) > 0 {
				for _, issue := range issues {
					addGap("producer_disposition", pj.JobID, pj.Pipeline, issue.Code+": "+issue.Reason)
				}
				continue
			}
			if pj.DispositionID == "" {
				addGap("producer_disposition", pj.JobID, pj.Pipeline, "required durable producer disposition is missing for managed output revision")
			}
		}
	}
	// Retained protected quality evidence can outlive a removed job record.
	// Never let that turn into "no producer / skipped": synthesize a blocked
	// producer entry and provenance gap so required evidence loss is explicit.
	// Candidates are bounded to the indexed producer set for this revision.
	for _, jobID := range candidates {
		if jobID == "" || seenProducerJobs[jobID] {
			continue
		}
		rep, rerr := quality.LoadProtectedReport(d.state, jobID)
		if rerr != nil || rep.Contract == nil || rep.Contract.OutputCommit != sourceRec.ID {
			continue
		}
		c := rep.Contract
		addGap("job_record", jobID, c.Pipeline, "producing job record is unavailable; retained quality evidence exists")
		prov.ProducerJobs = append(prov.ProducerJobs, client.PromotionProducerJob{
			JobID:                jobID,
			Pipeline:             c.Pipeline,
			PipelineVersion:      c.PipelineVersion,
			SpecCommit:           c.SpecCommit,
			ExecutionPlanHash:    c.ExecutionPlanHash,
			ExecutionIdentityKey: c.ExecutionIdentityKey,
			ManifestID:           "",
			ManifestAvailable:    false,
			State:                "missing",
			OutputCommit:         sourceRec.ID,
			InputBindings:        []client.PromotionInputBinding{},
			InputCommits:         []string{},
			Eligible:             false,
			BlockingReasons:      []string{"manifest_missing", "producer_state_missing"},
			QualityState:         c.Outcome,
			QualityContract:      promotionQualityContract(c),
		})
	}
	if !managedSource {
		for _, drec := range scan.Valid {
			if drec.Ownership != disposition.OwnershipManual {
				continue
			}
			jobID := dispositionRecordJobID(drec)
			if jobID == "" {
				jobID = sourceRec.ID
			}
			if seenProducerJobs[jobID] {
				continue
			}
			pj := d.dispositionSynthesizedProducer(drec, sourceRec.ID)
			pj.Eligible = false
			pj.BlockingReasons = []string{}
			pj.DispositionOwnership = disposition.OwnershipManual
			prov.ProducerJobs = append(prov.ProducerJobs, pj)
			seenProducerJobs[jobID] = true
		}
	}
	sort.Slice(prov.ProducerJobs, func(i, j int) bool {
		if prov.ProducerJobs[i].JobID != prov.ProducerJobs[j].JobID {
			return prov.ProducerJobs[i].JobID < prov.ProducerJobs[j].JobID
		}
		return prov.ProducerJobs[i].Pipeline < prov.ProducerJobs[j].Pipeline
	})
	prov.Unavailable = promotionNormalizeGaps(gaps)
	prov.Complete = len(prov.Unavailable) == 0
	return prov, nil
}

// ---- validation ----

func (d *daemon) promotionValidationChecks(sourceRec *store.CommitRec, prov client.PromotionProvenance) []client.PromotionCheck {
	scan := d.scanPromotionDispositions(sourceRec.Repo, sourceRec.ID)
	managedSource := promotionSourceManaged(sourceRec, scan)
	checks := []client.PromotionCheck{}
	if len(prov.Unavailable) > 0 {
		parts := make([]string, 0, len(prov.Unavailable))
		for _, g := range prov.Unavailable {
			label := g.Item
			if g.ID != "" {
				label += " " + g.ID
			}
			if g.Reason != "" {
				label += ": " + g.Reason
			}
			parts = append(parts, label)
		}
		checks = append(checks, client.PromotionCheck{
			ID:       "pipeline_provenance",
			Kind:     "provenance",
			Required: true,
			Status:   promotion.OutcomeUnavailable,
			Reason:   promotionBoundReason("provenance evidence gaps: " + strings.Join(parts, "; ")),
			Evidence: client.PromotionEvidence{
				OutputCommit: sourceRec.ID,
				State:        promotion.OutcomeUnavailable,
			},
		})
	}
	for i := range prov.ProducerJobs {
		pj := &prov.ProducerJobs[i]
		if pj.DispositionOwnership == disposition.OwnershipManual &&
			pj.DispositionSource == disposition.SourceManual && !pj.ProducerRecordAvailable {
			// Optional read-only manual disposition summary: manual revisions
			// remain governed by existing allowEmpty/validation policy and are
			// never promoted to managed job eligibility by a disposition.
			pj.Eligible = false
			pj.BlockingReasons = []string{}
			continue
		}
		summaryState := pj.QualityState
		if summaryState == quality.OutcomeAbsentPolicy {
			summaryState = ""
		}
		qualityChecked := false
		qualityState := ""
		currentReportHash := ""
		reportHashAvailable := false
		blockingCheckAdded := len(prov.Unavailable) > 0 && !managedSource
		producerCheckAdded := false

		addQualityCheck := func(id string, status string, reason string, ev client.PromotionEvidence) {
			qualityChecked = true
			if status != promotion.OutcomePassed {
				blockingCheckAdded = true
			}
			if ev.JobID == "" {
				ev.JobID = pj.JobID
			}
			if ev.OutputCommit == "" {
				ev.OutputCommit = pj.OutputCommit
			}
			if ev.ManifestID == "" {
				ev.ManifestID = pj.ManifestID
			}
			ev.QualityState = qualityState
			checks = append(checks, client.PromotionCheck{
				ID:       id,
				Kind:     "quality",
				Pipeline: pj.Pipeline,
				Required: true,
				Status:   status,
				Reason:   promotionBoundReason(reason),
				Evidence: ev,
			})
		}

		report, readErr := quality.LoadReport(d.jobDir(pj.JobID))
		switch {
		case readErr != nil && errors.Is(readErr, os.ErrNotExist):
			if (pj.QualityContract != nil && pj.QualityContract.Required) || summaryState != "" {
				qualityState = quality.OutcomeUnavailable
				addQualityCheck("quality_report", promotion.OutcomeUnavailable,
					"required quality evidence is unavailable: quality report is missing",
					client.PromotionEvidence{State: promotion.OutcomeUnavailable})
			} else {
				qualityState = quality.OutcomeAbsentPolicy
			}
		case readErr != nil:
			qualityState = quality.OutcomeUnavailable
			addQualityCheck("quality_report", promotion.OutcomeUnavailable,
				"quality report is unreadable: "+readErr.Error(),
				client.PromotionEvidence{State: promotion.OutcomeUnavailable})
		default:
			actualReportHash, hashErr := quality.ReportHash(report)
			if hashErr == nil {
				currentReportHash = actualReportHash
				reportHashAvailable = true
			}
			rc := report.Contract
			expectedContract := pj.QualityContract

			wrongRev := []string{}
			if report.OutputCommit != "" && report.OutputCommit != sourceRec.ID {
				wrongRev = append(wrongRev, "quality report output commit does not match the source revision")
			}
			if report.JobID != "" && report.JobID != pj.JobID {
				wrongRev = append(wrongRev, "quality report job id does not match the producer job")
			}
			checkIdentity := func(c *client.PromotionQualityContract, source string) {
				if c == nil {
					return
				}
				if c.JobID != "" && c.JobID != pj.JobID {
					wrongRev = append(wrongRev, source+" job id does not match the producer job")
				}
				if c.OutputCommit != "" && c.OutputCommit != sourceRec.ID {
					wrongRev = append(wrongRev, source+" output commit does not match the source revision")
				}
				if c.OutputCommit != "" && pj.OutputCommit != "" && c.OutputCommit != pj.OutputCommit {
					wrongRev = append(wrongRev, source+" output commit does not match the producer job output")
				}
				if c.PipelineVersion != 0 && pj.PipelineVersion != 0 && c.PipelineVersion != pj.PipelineVersion {
					wrongRev = append(wrongRev, source+" pipeline version does not match the producer job")
				}
				if c.SpecCommit != "" && pj.SpecCommit != "" && c.SpecCommit != pj.SpecCommit {
					wrongRev = append(wrongRev, source+" spec commit does not match the producer job")
				}
				if c.ExecutionPlanHash != "" && pj.ExecutionPlanHash != "" && c.ExecutionPlanHash != pj.ExecutionPlanHash {
					wrongRev = append(wrongRev, source+" execution plan hash does not match the producer job")
				}
				if c.ExecutionIdentityKey != "" && pj.ExecutionIdentityKey != "" && c.ExecutionIdentityKey != pj.ExecutionIdentityKey {
					wrongRev = append(wrongRev, source+" execution identity does not match the producer job")
				}
			}
			checkIdentity(expectedContract, "job quality contract")
			checkIdentity(promotionQualityContractFromReport(rc), "quality report contract")

			mismatch := []string{}
			if hashErr != nil {
				mismatch = append(mismatch, "quality report cannot be hashed: "+hashErr.Error())
			}
			if rc != nil {
				if err := quality.VerifyReportContract(report); err != nil {
					mismatch = append(mismatch, err.Error())
				}
				if rc.ReportHash != "" && rc.ReportHash != actualReportHash {
					mismatch = append(mismatch, fmt.Sprintf("quality report hash mismatch: computed %s, recorded %s", actualReportHash, rc.ReportHash))
				}
			}
			if expectedContract != nil {
				if expectedContract.ReportHash != "" && expectedContract.ReportHash != actualReportHash {
					mismatch = append(mismatch, fmt.Sprintf("job quality contract report hash mismatch: computed %s, recorded %s", actualReportHash, expectedContract.ReportHash))
				}
				if expectedContract.Required && expectedContract.ReportHash == "" {
					mismatch = append(mismatch, "job quality contract is missing its expected report hash")
				}
				if rc == nil && expectedContract.Required {
					mismatch = append(mismatch, "quality report is missing its contract binding")
				}
				if expectedContract.PolicyHash != "" {
					if rc != nil && rc.PolicyHash != "" && rc.PolicyHash != expectedContract.PolicyHash {
						mismatch = append(mismatch, fmt.Sprintf("quality policy hash mismatch: computed %s, recorded %s", expectedContract.PolicyHash, rc.PolicyHash))
					}
					if rc != nil && rc.PolicyHash == "" && expectedContract.Required {
						mismatch = append(mismatch, "quality report contract is missing its policy hash")
					}
				}
			}
			if rc != nil && expectedContract == nil {
				mismatch = append(mismatch, "job record is missing the expected quality contract")
			}
			// When the archived/current pipeline version is available, verify
			// the contract's policy hash against the authoritative declared
			// quality block as well as the report binding.
			if len(mismatch) == 0 && expectedContract != nil && expectedContract.PolicyHash != "" {
				pjRec := &jobRec{ID: pj.JobID, Pipeline: pj.Pipeline, Version: pj.PipelineVersion, SpecCommit: pj.SpecCommit}
				if pl, perr := d.replayPipelineVersion(pjRec); perr == nil {
					q, qerr := decodePipelineQuality(pl.Pipeline.Quality)
					if qerr == nil {
						actualPolicyHash, herr := quality.PolicyHash(q)
						if herr == nil && actualPolicyHash != expectedContract.PolicyHash {
							mismatch = append(mismatch, fmt.Sprintf("quality policy hash does not match the recorded pipeline quality declaration: computed %s, contract %s", actualPolicyHash, expectedContract.PolicyHash))
						}
					}
				}
			}
			// Compare the durable job summary outcome with the verified report.
			if mismatch == nil && summaryState != "" {
				summaryPassed := summaryState == client.QualityStatePassed
				summaryFailed := summaryState == client.QualityStateFailed || summaryState == client.QualityStateQuarantined || summaryState == client.QualityStateQuarantineFailed
				if (summaryPassed && !report.Passed) || (summaryFailed && report.Passed) {
					mismatch = append(mismatch, fmt.Sprintf("quality report outcome does not match the persisted job quality summary %q", summaryState))
				}
			}
			if len(mismatch) == 0 && expectedContract != nil && expectedContract.Outcome != "" {
				reportOutcome := quality.OutcomePassed
				if !report.Passed {
					reportOutcome = quality.OutcomeFailed
				}
				if expectedContract.Outcome != reportOutcome {
					mismatch = append(mismatch, fmt.Sprintf("quality contract outcome mismatch: recorded %s, report %s", expectedContract.Outcome, reportOutcome))
				}
			}
			if len(mismatch) == 0 {
				// The durable protected mirror, when present, must agree with
				// the primary report. A missing mirror is tolerated for legacy
				// records; an unreadable or differing mirror is tampering/loss.
				if mirror, merr := quality.LoadProtectedReport(d.state, pj.JobID); merr == nil {
					if mh, herr := quality.ReportHash(mirror); herr != nil || mh != actualReportHash {
						mismatch = append(mismatch, "protected quality evidence mirror does not match the primary quality report")
					}
				} else if !errors.Is(merr, os.ErrNotExist) {
					mismatch = append(mismatch, "protected quality evidence mirror is unreadable")
				}
			}

			switch {
			case len(wrongRev) > 0:
				qualityState = quality.OutcomeWrongRevision
				addQualityCheck("quality_report", promotion.OutcomeUnavailable,
					"quality evidence belongs to a different revision or execution identity: "+strings.Join(wrongRev, "; "),
					client.PromotionEvidence{
						State:        promotion.OutcomeUnavailable,
						ReportHash:   actualReportHash,
						QualityState: quality.OutcomeWrongRevision,
					})
			case len(mismatch) > 0:
				qualityState = quality.OutcomeMismatchedHash
				ev := client.PromotionEvidence{
					State:        promotion.OutcomeUnavailable,
					ReportHash:   actualReportHash,
					QualityState: quality.OutcomeMismatchedHash,
				}
				if expectedContract != nil {
					ev.PolicyHash = expectedContract.PolicyHash
					ev.ExpectedReportHash = expectedContract.ReportHash
				}
				addQualityCheck("quality_report", promotion.OutcomeUnavailable,
					"quality evidence integrity mismatch: "+strings.Join(mismatch, "; "), ev)
			default:
				if report.Passed {
					qualityState = quality.OutcomePassed
				} else {
					qualityState = quality.OutcomeFailed
				}
				policyHash := ""
				expectedReportHash := ""
				if expectedContract != nil {
					policyHash = expectedContract.PolicyHash
					expectedReportHash = expectedContract.ReportHash
				} else if rc != nil {
					policyHash = rc.PolicyHash
				}
				if policyHash == "" && rc != nil {
					policyHash = rc.PolicyHash
				}
				if expectedReportHash == "" && rc != nil {
					expectedReportHash = rc.ReportHash
				}
				baseEv := client.PromotionEvidence{
					State:              promotion.OutcomePassed,
					QualityState:       qualityState,
					PolicyHash:         policyHash,
					ReportHash:         actualReportHash,
					ExpectedReportHash: expectedReportHash,
				}
				if !report.Passed {
					baseEv.State = promotion.OutcomeFailed
				}
				if len(report.Checks) == 0 {
					if expectedContract != nil || !report.Passed {
						status := promotion.OutcomePassed
						reason := "quality report passed with no declared checks"
						if !report.Passed {
							status = promotion.OutcomeFailed
							reason = "quality report did not pass and recorded no checks"
						}
						addQualityCheck("quality", status, reason, baseEv)
					}
				} else {
					for _, c := range report.Checks {
						status := c.Status
						switch status {
						case quality.StatusPassed, quality.StatusFailed, promotion.OutcomeUnavailable, promotion.OutcomeSkipped:
						default:
							status = promotion.OutcomeUnavailable
						}
						id := c.Name
						if id == "" {
							id = "quality"
						}
						ev := baseEv
						ev.CheckID = id
						ev.State = status
						if c.ExitCode != nil {
							ev.ExitCode = new(*c.ExitCode)
						}
						if report.Quarantined {
							ev.State = "quarantined"
						}
						addQualityCheck(id, status, c.Reason, ev)
					}
				}
			}
		}

		// Producer execution eligibility (C1/C2/C5) is routed through the
		// immutable revision assessment: persisted assessments are authoritative,
		// legacy terminal records receive a read-only derived assessment, and
		// running/queued producers remain unavailable because they are not
		// terminal and have no assessment yet.
		reasons := []string{}
		eligible := true
		addReason := func(reason string) {
			for _, existing := range reasons {
				if existing == reason {
					return
				}
			}
			reasons = append(reasons, reason)
		}
		assessmentStatus := promotion.OutcomeUnavailable
		var persistedAssessment *assessment.Assessment
		if promotionAssessmentStateSupported(pj.State) {
			producerAssessment, assessmentSource, assessmentLoadReason := d.loadPromotionProducerAssessment(pj)
			if assessmentLoadReason != "" {
				eligible = false
				addReason(assessmentLoadReason)
				pj.AssessmentOrigin = client.AssessmentOriginAbsent
				pj.Classification = assessment.ClassificationUnverified
				pj.ProductionEligible = false
			} else if producerAssessment == nil {
				producerAssessment = legacyPromotionAssessment(pj, qualityState, summaryState)
				assessmentSource = promotionAssessmentLegacy
			}
			if producerAssessment != nil {
				eval := promotion.EvaluateAssessment(producerAssessment)
				assessmentStatus = eval.Status
				if !eval.Eligible {
					eligible = false
				}
				pj.AssessmentOrigin = assessmentSource
				pj.Classification = producerAssessment.Classification
				pj.ProductionEligible = producerAssessment.ProductionEligible
				if assessmentSource == promotionAssessmentPersisted {
					pj.AssessmentID = producerAssessment.ID
					pj.AssessmentHash = producerAssessment.AssessmentHash
					persistedAssessment = producerAssessment
				}
				for _, reason := range eval.BlockingReasons {
					addReason(reason)
				}
				// A persisted assessment anchors the evidence it evaluated. If
				// the durable quality report was replaced or removed after the
				// assessment was sealed, fail closed rather than trusting the
				// stale eligibility decision.
				if assessmentSource == promotionAssessmentPersisted &&
					producerAssessment.Quality.ReportHash != nil && *producerAssessment.Quality.ReportHash != "" {
					switch {
					case !reportHashAvailable:
						eligible = false
						addReason("quality_evidence_unavailable")
					case currentReportHash != *producerAssessment.Quality.ReportHash:
						eligible = false
						addReason("quality_evidence_mismatched_hash")
						if qualityState == "" || qualityState == quality.OutcomePassed || qualityState == quality.OutcomeAbsentPolicy {
							qualityState = quality.OutcomeMismatchedHash
						}
					}
				}
			}
		}
		dispositionBlocked := false
		dispositionStatus := ""
		dispositionDetail := ""
		if managedSource {
			jobForEval, _ := d.loadJobRec(pj.JobID)
			if jobForEval != nil && jobForEval.OutputCommit != "" && jobForEval.OutputCommit != sourceRec.ID {
				jobForEval = nil
			}
			if pj.ProducerRecordAvailable && jobForEval == nil {
				pj.ProducerRecordAvailable = false
			}
			dBlocked, dStatus, dReasons, dDetail := d.evaluateProducerDisposition(sourceRec, scan, pj, jobForEval, persistedAssessment)
			if dBlocked {
				dispositionBlocked = true
				dispositionStatus = dStatus
				dispositionDetail = dDetail
				eligible = false
				for _, reason := range dReasons {
					addReason(reason)
				}
			}
		}
		if pj.State != stateSuccess {
			eligible = false
			code := "producer_state_" + pj.State
			status := promotion.OutcomeFailed
			switch pj.State {
			case stateFailure:
				code = "producer_failed"
				if summaryState == client.QualityStateFailed || summaryState == client.QualityStateQuarantined || summaryState == client.QualityStateQuarantineFailed ||
					qualityState == quality.OutcomeFailed {
					addReason("quality_rejected")
				}
			case stateKilled:
				code = "producer_killed"
			case stateSkipped:
				code = "producer_skipped"
			case stateRunning:
				code = "producer_running"
				status = promotion.OutcomeUnavailable
			case stateQueued:
				code = "producer_queued"
				status = promotion.OutcomeUnavailable
			default:
				if pj.State == "" {
					code = "producer_state_unknown"
				}
				status = promotion.OutcomeUnavailable
			}
			addReason(code)
			if pj.PartialOutput {
				addReason("partial_output")
			}
			detail := fmt.Sprintf("%s (state=%s, datums total=%d processed=%d recovered=%d failed=%d skipped=%d)",
				code, pj.State, pj.Datums.Total, pj.Datums.Processed, pj.Datums.Recovered, pj.Datums.Failed, pj.Datums.Skipped)
			if pj.PartialOutput {
				detail += "; partial_output: partial output revision"
			}
			if summaryState == "" {
				detail += "; quality evidence absent"
			}
			if len(reasons) > 0 {
				detail += "; assessment reasons: " + strings.Join(reasons, ", ")
			}
			if dispositionDetail != "" {
				detail += "; disposition: " + dispositionDetail
			}
			checks = append(checks, client.PromotionCheck{
				ID:       "producer:" + pj.JobID,
				Kind:     "producer",
				Pipeline: pj.Pipeline,
				Required: true,
				Status:   status,
				Reason:   promotionBoundReason(detail),
				Evidence: client.PromotionEvidence{
					JobID:           pj.JobID,
					OutputCommit:    pj.OutputCommit,
					ManifestID:      pj.ManifestID,
					State:           pj.State,
					QualityState:    qualityState,
					DispositionID:   pj.DispositionID,
					DispositionHash: pj.DispositionHash,
				},
			})
			blockingCheckAdded = true
			producerCheckAdded = true
		}
		if qualityState == quality.OutcomeFailed ||
			summaryState == client.QualityStateFailed || summaryState == client.QualityStateQuarantined || summaryState == client.QualityStateQuarantineFailed {
			eligible = false
			addReason("quality_rejected")
			if !qualityChecked {
				addQualityCheck("quality", promotion.OutcomeFailed,
					"producer quality gate failed: "+summaryState,
					client.PromotionEvidence{State: promotion.OutcomeFailed})
				qualityChecked = true
			}
		}
		switch qualityState {
		case quality.OutcomeUnavailable:
			eligible = false
			addReason("quality_evidence_unavailable")
		case quality.OutcomeWrongRevision:
			eligible = false
			addReason("quality_evidence_wrong_revision")
		case quality.OutcomeMismatchedHash:
			eligible = false
			addReason("quality_evidence_mismatched_hash")
		}
		if !pj.ManifestAvailable {
			eligible = false
			addReason("manifest_missing")
		}
		if !eligible && !producerCheckAdded && (!blockingCheckAdded || dispositionBlocked) {
			status := assessmentStatus
			if dispositionBlocked && dispositionStatus != "" {
				status = dispositionStatus
			}
			if status == "" || status == promotion.OutcomePassed {
				status = promotion.OutcomeUnavailable
			}
			detail := "producer ineligible under revision assessment"
			if len(reasons) > 0 {
				detail += ": " + strings.Join(reasons, ", ")
			}
			if dispositionBlocked && dispositionDetail != "" {
				detail += "; disposition: " + dispositionDetail
			}
			if pj.State == stateSuccess && assessmentStatus == promotion.OutcomeFailed && !dispositionBlocked {
				status = promotion.OutcomeFailed
			}
			checks = append(checks, client.PromotionCheck{
				ID:       "producer:" + pj.JobID,
				Kind:     "producer",
				Pipeline: pj.Pipeline,
				Required: true,
				Status:   status,
				Reason:   promotionBoundReason(detail),
				Evidence: client.PromotionEvidence{
					JobID:           pj.JobID,
					OutputCommit:    pj.OutputCommit,
					ManifestID:      pj.ManifestID,
					State:           pj.State,
					QualityState:    qualityState,
					DispositionID:   pj.DispositionID,
					DispositionHash: pj.DispositionHash,
				},
			})
			blockingCheckAdded = true
		}
		pj.QualityState = qualityState
		pj.Eligible = eligible
		sort.Strings(reasons)
		pj.BlockingReasons = reasons
	}
	return checks
}

func promotionDatumCounts(rec *jobRec) client.PromotionDatumCounts {
	counts := client.PromotionDatumCounts{
		Processed: rec.Processed,
		Recovered: rec.Recovered,
		Failed:    rec.Failed,
		Skipped:   rec.Skipped,
	}
	ids := map[string]bool{}
	for _, id := range rec.DatumIDs {
		if id != "" {
			ids[id] = true
		}
	}
	for id := range rec.DatumStates {
		if id != "" {
			ids[id] = true
		}
	}
	for id := range rec.DatumResults {
		if id != "" {
			ids[id] = true
		}
	}
	counts.Total = len(ids)
	if counts.Total == 0 {
		counts.Total = counts.Processed + counts.Recovered + counts.Failed + counts.Skipped
	}
	if counts.Processed+counts.Recovered+counts.Failed+counts.Skipped == 0 {
		for id := range ids {
			outcome := rec.DatumStates[id]
			if outcome == "" {
				outcome = rec.DatumResults[id].Outcome
			}
			switch outcome {
			case stateSuccess:
				counts.Processed++
			case stateRecovered:
				counts.Recovered++
			case stateFailure, stateFailed:
				counts.Failed++
			case stateSkipped:
				counts.Skipped++
			}
		}
	}
	return counts
}

func promotionProducerPartialOutput(rec *jobRec) bool {
	if rec == nil || rec.OutputCommit == "" {
		return false
	}
	// Killed/abandoned outputs are all-or-nothing empty, and a terminal
	// failure without any failed datum (for example a quality rejection of a
	// fully processed revision) is not partial datum output.
	if rec.State != stateFailure {
		return false
	}
	counts := promotionDatumCounts(rec)
	if counts.Processed+counts.Recovered == 0 {
		return false
	}
	return counts.Failed > 0
}

func promotionQualityContract(c *quality.Contract) *client.PromotionQualityContract {
	if c == nil {
		return nil
	}
	return &client.PromotionQualityContract{
		SchemaVersion:        c.SchemaVersion,
		Required:             c.Required,
		PolicyHash:           c.PolicyHash,
		ReportHash:           c.ReportHash,
		Outcome:              c.Outcome,
		JobID:                c.JobID,
		Pipeline:             c.Pipeline,
		PipelineVersion:      c.PipelineVersion,
		SpecCommit:           c.SpecCommit,
		OutputCommit:         c.OutputCommit,
		ExecutionPlanHash:    c.ExecutionPlanHash,
		ExecutionIdentityKey: c.ExecutionIdentityKey,
		DatasetContract:      qualityDatasetContractClient(c.DatasetContract),
	}
}

func qualityDatasetContractClient(ev *quality.DatasetContractEvidence) *client.QualityDatasetContract {
	if ev == nil {
		return nil
	}
	return &client.QualityDatasetContract{
		Name: ev.Name, Version: ev.Version, Hash: ev.Hash,
		BindingSource: ev.BindingSource, Enforcement: ev.Enforcement,
		Outcome: ev.Outcome, EvaluationID: ev.EvaluationID,
		ReportPath: ev.ReportPath, Findings: ev.Findings,
	}
}

func promotionQualityContractFromReport(c *quality.Contract) *client.PromotionQualityContract {
	if c == nil {
		return nil
	}
	return promotionQualityContract(c)
}

// ---- downstream impact and delivery preview ----

type promotionWatch struct {
	key         string
	repo        string
	branch      string
	sizeTrigger bool
}

func promotionPipelineWatches(in *client.Input) []promotionWatch {
	leaves := inputLeaves(in)
	out := []promotionWatch{}
	for _, leaf := range leaves {
		if leaf.Input.Repo == "" {
			continue
		}
		branch := inputBranch(leaf.Input)
		isSizeTrigger := leaf.Input.Trigger != nil && leaf.Input.Trigger.SizeBytes > 0
		if !isSizeTrigger {
			out = append(out, promotionWatch{
				key:         leaf.Key,
				repo:        leaf.Input.Repo,
				branch:      branch,
				sizeTrigger: false,
			})
			continue
		}
		watched := leaf.Input.Trigger.Branch
		if watched == "" {
			watched = branch
		}
		if watched == branch {
			// A directly configured size trigger watching this branch:
			// commits accumulate bytes and only create a job when a
			// threshold unit fires.
			out = append(out, promotionWatch{
				key:         leaf.Key,
				repo:        leaf.Input.Repo,
				branch:      watched,
				sizeTrigger: true,
			})
			continue
		}
		// Saved pipelines keep the trigger's accumulation branch as the
		// leaf's Branch and the watched branch in Trigger.Branch. The
		// accumulation branch is a normal subscription; the watched branch
		// only accumulates bytes.
		out = append(out,
			promotionWatch{key: leaf.Key, repo: leaf.Input.Repo, branch: branch, sizeTrigger: false},
			promotionWatch{key: leaf.Key, repo: leaf.Input.Repo, branch: watched, sizeTrigger: true},
		)
	}
	return out
}

func promotionMatchWatches(watches []promotionWatch, repo, branch string) []promotionWatch {
	out := []promotionWatch{}
	for _, w := range watches {
		if w.repo == repo && w.branch == branch {
			out = append(out, w)
		}
	}
	return out
}

func promotionUniqueKeys(watches []promotionWatch) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, w := range watches {
		if w.key == "" || seen[w.key] {
			continue
		}
		seen[w.key] = true
		out = append(out, w.key)
	}
	sort.Strings(out)
	return out
}

func promotionEntryReason(info client.PipelineInfo, watches []promotionWatch) (bool, string) {
	if info.Stopped {
		return false, "pipeline is stopped"
	}
	if info.State == stateFailure || info.State == stateCrashed {
		return false, "pipeline is not running (state: " + info.State + ")"
	}
	if info.Service != nil {
		return false, "service pipeline does not trigger per commit"
	}
	hasNonSize := false
	for _, w := range watches {
		if !w.sizeTrigger {
			hasNonSize = true
			break
		}
	}
	if !hasNonSize {
		return false, "size-trigger input accumulates bytes and only creates a job when a threshold unit fires"
	}
	return true, ""
}

func (d *daemon) promotionDownstream(destRepo, destBranch, gateReason string) ([]client.PromotionDownstreamEntry, client.PromotionDownstreamSummary, *promotionAPIError) {
	summary := client.PromotionDownstreamSummary{}
	infos, err := d.listPipelinesFiltered(nil, "", true)
	if err != nil {
		return nil, summary, promotionErr(500, "internal_error", "list pipelines: %v", err)
	}
	byName := map[string]client.PipelineInfo{}
	watches := map[string][]promotionWatch{}
	names := []string{}
	for _, info := range infos {
		if info.Input == nil {
			continue
		}
		byName[info.Name] = info
		watches[info.Name] = promotionPipelineWatches(info.Input)
		names = append(names, info.Name)
	}
	sort.Strings(names)

	type entryState struct {
		role    string
		hop     int
		repo    string
		branch  string
		watches []promotionWatch
	}
	entries := map[string]*entryState{}
	for _, name := range names {
		matched := promotionMatchWatches(watches[name], destRepo, destBranch)
		if len(matched) == 0 {
			continue
		}
		entries[name] = &entryState{
			role:    "direct",
			hop:     0,
			repo:    destRepo,
			branch:  destBranch,
			watches: matched,
		}
	}

	// Shortest-hop propagation through each affected pipeline's output
	// repository (named after the pipeline) and output branch.
	for changed := true; changed; {
		changed = false
		upstreams := make([]string, 0, len(entries))
		for name := range entries {
			upstreams = append(upstreams, name)
		}
		sort.Slice(upstreams, func(i, j int) bool {
			if entries[upstreams[i]].hop != entries[upstreams[j]].hop {
				return entries[upstreams[i]].hop < entries[upstreams[j]].hop
			}
			return upstreams[i] < upstreams[j]
		})
		for _, upName := range upstreams {
			up := entries[upName]
			outBranch := byName[upName].OutputBranch
			if outBranch == "" {
				outBranch = store.DefaultBranch
			}
			for _, name := range names {
				if name == upName {
					continue
				}
				matched := promotionMatchWatches(watches[name], upName, outBranch)
				if len(matched) == 0 {
					continue
				}
				newHop := up.hop + 1
				cur := entries[name]
				if cur != nil && cur.role == "direct" {
					continue
				}
				if cur == nil || newHop < cur.hop {
					entries[name] = &entryState{
						role:    "downstream",
						hop:     newHop,
						repo:    upName,
						branch:  outBranch,
						watches: matched,
					}
					changed = true
					continue
				}
				if newHop == cur.hop {
					before := len(cur.watches)
					for _, w := range matched {
						dup := false
						for _, existing := range cur.watches {
							if existing == w {
								dup = true
								break
							}
						}
						if !dup {
							cur.watches = append(cur.watches, w)
						}
					}
					if upName < cur.repo || (upName == cur.repo && outBranch < cur.branch) {
						cur.repo, cur.branch = upName, outBranch
					}
					if len(cur.watches) != before {
						changed = true
					}
				}
			}
		}
	}

	out := make([]client.PromotionDownstreamEntry, 0, len(entries))
	entryNames := make([]string, 0, len(entries))
	for name := range entries {
		entryNames = append(entryNames, name)
	}
	sort.Slice(entryNames, func(i, j int) bool {
		a, b := entries[entryNames[i]], entries[entryNames[j]]
		if a.role != b.role {
			return a.role < b.role
		}
		if a.hop != b.hop {
			return a.hop < b.hop
		}
		return entryNames[i] < entryNames[j]
	})
	for _, name := range entryNames {
		st := entries[name]
		info := byName[name]
		willTrigger := false
		reason := ""
		if gateReason != "" {
			reason = gateReason
		} else {
			willTrigger, reason = promotionEntryReason(info, st.watches)
		}
		inputKeys := []string{}
		if st.role == "direct" {
			inputKeys = promotionUniqueKeys(st.watches)
		}
		estimated := 0
		if willTrigger {
			estimated = 1
		}
		out = append(out, client.PromotionDownstreamEntry{
			Pipeline:      name,
			Role:          st.role,
			Hop:           st.hop,
			Repo:          st.repo,
			Branch:        st.branch,
			State:         info.State,
			Stopped:       info.Stopped,
			WillTrigger:   willTrigger,
			Reason:        reason,
			InputKeys:     inputKeys,
			EstimatedJobs: estimated,
		})
		if st.role == "direct" {
			summary.Direct++
		} else {
			summary.Downstream++
		}
		if willTrigger {
			summary.WillTrigger++
			summary.EstimatedJobs++
		}
	}
	return out, summary, nil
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

// ---- deterministic normalization helpers ----

func promotionNormalizeGaps(gaps []client.PromotionGap) []client.PromotionGap {
	seen := map[string]bool{}
	out := make([]client.PromotionGap, 0, len(gaps))
	for _, g := range gaps {
		key := g.Item + "\x00" + g.ID + "\x00" + g.Pipeline + "\x00" + g.Reason
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, g)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Item != b.Item {
			return a.Item < b.Item
		}
		if a.ID != b.ID {
			return a.ID < b.ID
		}
		if a.Pipeline != b.Pipeline {
			return a.Pipeline < b.Pipeline
		}
		return a.Reason < b.Reason
	})
	return out
}

func promotionNormalizeBlocking(blocking []client.PromotionBlocking) []client.PromotionBlocking {
	out := make([]client.PromotionBlocking, 0, len(blocking))
	for _, b := range blocking {
		if len(b.CheckIDs) > 0 {
			sorted := append([]string{}, b.CheckIDs...)
			sort.Strings(sorted)
			b.CheckIDs = sorted
		}
		if len(b.Reasons) > 0 {
			sorted := append([]string{}, b.Reasons...)
			sort.Strings(sorted)
			b.Reasons = sorted
		}
		out = append(out, b)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Code != out[j].Code {
			return out[i].Code < out[j].Code
		}
		return out[i].Message < out[j].Message
	})
	return out
}

func promotionNormalizeStrings(in []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(in))
	for _, s := range in {
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	sort.Strings(out)
	return out
}

func promotionBoundReason(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	const maxReasonBytes = 512
	if len(s) <= maxReasonBytes {
		return s
	}
	cut := maxReasonBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "..."
}
