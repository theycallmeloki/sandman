package main

// Stage builders for the dataset investigation journey. Each builder derives
// one ordered journey stage from the request-scoped resolved investigation
// context and the facts loaded once for that context; builders never
// re-resolve the subject/base refs or repeat provenance/quality queries.

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"

	"sandman/client"
	"sandman/internal/dataset"
	"sandman/internal/promotion"
	"sandman/internal/revision"
)

func firstNonEmptyString(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

// journeyState is the request-scoped fact set shared by every stage builder:
// resolved subject/base snapshots, overview, comparison, quality document,
// producer provenance/jobs, focus selection, and destination plan.
type journeyState struct {
	d         *daemon
	ctx       journeyResolvedContext
	resolved  revision.ResolvedRevision
	limits    journeyLimits
	requested journeyRequestedRef

	focusJob      string
	focusPipeline string
	focus         client.DatasetJourneyFocus

	overview   client.DatasetOverview
	compare    client.RevisionComparison
	prov       client.PromotionProvenance
	provErr    *promotionAPIError
	qualityDoc client.DatasetQuality
	qerr       error

	producers       []journeyProducer
	failedProducers []journeyProducer
	provTruncated   bool

	// dest is the single shared destination resolution consumed by the
	// comparison stage and the promotion/recovery stages.
	dest journeyDestinationResolution

	connectionAddr string

	subjectHeadTracker *journeyHeadTracker
	destHeadTracker    *journeyHeadTracker
}

// destAvailable reports whether the shared destination plan resolved.
func (s *journeyState) destAvailable() bool {
	return s != nil && s.dest.Plan != nil
}

// resolveJourneyDestination resolves the destination identity and promotion
// plan once. A malformed ref is a validation error; an unresolvable/missing
// destination branch is captured as an explicit unavailable resolution so
// historical investigation stages remain available.
func (d *daemon) resolveJourneyDestination(headRef client.DatasetRevisionRef, raw, pinnedCommit string) (journeyDestinationResolution, error) {
	res := journeyDestinationResolution{Raw: raw, PinnedCommit: pinnedCommit}
	if raw == "" {
		return res, nil
	}
	destRef, perr := promotion.ParseDestinationRef(raw)
	if perr != nil {
		return res, fmt.Errorf("invalid destination: %w", perr)
	}
	res.Repo = destRef.Repo
	if destRef.Bare {
		res.Repo = headRef.Repo
	}
	res.Branch = destRef.Branch
	plan, planErr := d.comparisonDestinationPlan(headRef, raw)
	if planErr != nil {
		var statusErr *apiStatusError
		if errors.As(planErr, &statusErr) && statusErr.status == http.StatusBadRequest {
			return res, planErr
		}
		res.Err = planErr
		return res, nil
	}
	res.Plan = plan
	res.Repo = plan.Repo
	res.Branch = plan.Branch
	return res, nil
}

// relevantPipelines returns the pipeline names tied to this revision's
// producing jobs (provenance producers and comparison head producers).
func journeyRelevantPipelines(producers []journeyProducer, compare client.RevisionComparison) map[string]bool {
	out := map[string]bool{}
	for _, pr := range producers {
		if pr.job != nil && pr.job.Pipeline != "" {
			out[pr.job.Pipeline] = true
		}
	}
	for _, p := range compare.Answers.Pipeline.Head.Producers {
		if p.Pipeline != "" {
			out[p.Pipeline] = true
		}
	}
	return out
}

// pinnedBaseCommit returns the immutable comparison base commit for
// revision-specific query parameters and evidence URLs. An absent resolved
// base yields an empty parameter (never a mutable requested ref).
func (s *journeyState) pinnedBaseCommit() string {
	if s.ctx.Base != nil {
		return s.ctx.Base.Ref.Commit
	}
	return ""
}

// compareQuery builds the commit-pinned comparison query for the resolved
// subject and resolved base.
func (s *journeyState) compareQuery() url.Values {
	q := url.Values{"repo": {s.resolved.Ref.Repo}, "ref": {s.resolved.Ref.Commit}}
	if base := s.pinnedBaseCommit(); base != "" {
		q.Set("base", base)
	}
	q.Set("jobsLimit", strconv.Itoa(s.limits.JobsLimit))
	q.Set("maxFiles", strconv.Itoa(s.limits.MaxFiles))
	q.Set("maxRows", strconv.Itoa(s.limits.MaxRows))
	q.Set("maxBytes", strconv.Itoa(s.limits.MaxBytes))
	return q
}

// snapshotDatasetLink creates a revision-specific link pinned to the resolved
// subject commit.
func (s *journeyState) snapshotDatasetLink(rel, label, tab string, query url.Values) client.DatasetJourneyLink {
	return journeySnapshotLink(rel, label, s.resolved.Ref.Repo, s.resolved.Ref.Commit, tab, query)
}

// liveBranchLink creates an explicitly labelled live link to the requested
// mutable branch ref; it is only emitted for branch subjects.
func (s *journeyState) liveBranchLink(rel, label, tab string) (client.DatasetJourneyLink, bool) {
	if s.resolved.Ref.Kind != "branch" {
		return client.DatasetJourneyLink{}, false
	}
	ref := s.resolved.Ref.Ref
	if ref == "" {
		ref = s.requested.Ref
	}
	return journeyLiveLink(rel, label, s.resolved.Ref.Repo, ref, tab, nil), true
}

// buildJourneyState resolves the request context once and loads each
// investigation fact once: provenance, quality evidence, overview,
// revision comparison, producer job records, focus validation, and the
// destination promotion plan.
func (d *daemon) buildJourneyState(ctx journeyResolvedContext, p journeyParams) (*journeyState, error) {
	s := &journeyState{
		d:              d,
		ctx:            ctx,
		resolved:       ctx.Subject,
		limits:         ctx.Limits,
		requested:      ctx.Requested,
		focusJob:       p.job,
		focusPipeline:  p.pipeline,
		connectionAddr: p.connectionAddr,
	}
	resolved := s.resolved
	// Deterministic seamed boundary: subject/base are resolved once and
	// pinned; the test hook may advance a branch here without mixing facts.
	d.callJourneyStageHook("resolved")
	if resolved.Ref.Kind == "branch" {
		s.subjectHeadTracker = newJourneyHeadTracker(resolved.Ref.Repo, dataset.EffectiveBranch(resolved.Ref.Branch), resolved.Ref.Commit)
		s.subjectHeadTracker.observe(d.observeJourneyHead(resolved.Ref.Repo, dataset.EffectiveBranch(resolved.Ref.Branch)))
	}

	// Producer provenance is resolved once and shared by the quality
	// document, overview, and producer-job stages.
	prov, provErr := d.promotionProvenance(resolved.Rec)
	s.prov = prov
	s.provErr = provErr
	var qualityDoc client.DatasetQuality
	var producerTotal int
	var qerr error
	if provErr != nil {
		qerr = internal("quality provenance could not be resolved: %s", provErr.message)
	} else {
		qualityDoc, producerTotal, qerr = d.datasetQualityWithProvenance(resolved, prov, s.limits.JobsLimit, s.limits.EvaluationsLimit)
	}
	s.qualityDoc = qualityDoc
	s.qerr = qerr

	overview, err := d.datasetOverviewWithResolvedQuality(s.resolved, ctx.Base, qualityDoc, producerTotal, qerr)
	if err != nil {
		return nil, err
	}
	s.overview = overview

	// Resolve the destination identity and optional promotion plan exactly
	// once. Comparison and promotion/recovery stages consume this shared
	// resolution; an unavailable destination degrades explicitly instead of
	// failing the historical investigation.
	destRaw := s.requested.Destination
	if destRaw == "" {
		destRaw = overview.Promotion.Destination
	}
	if destRaw == "" {
		destRaw = resolved.Ref.Repo + "@" + dataset.EffectiveBranch(resolved.Ref.Branch)
	}
	destResolution, derr := d.resolveJourneyDestination(resolved.Ref, destRaw, p.destinationCommit)
	if derr != nil {
		return nil, derr
	}
	s.dest = destResolution

	pair := ctx.comparisonPair()
	compare, err := d.revisionCompare(revisionComparisonParams{
		repo:                s.requested.Repo,
		ref:                 s.requested.Ref,
		base:                s.requested.Base,
		destination:         s.dest.Raw,
		jobsLimit:           s.limits.JobsLimit,
		maxFiles:            s.limits.MaxFiles,
		maxRows:             s.limits.MaxRows,
		maxBytes:            s.limits.MaxBytes,
		assumptions:         client.DefaultCostAssumptions(),
		resolved:            &pair,
		resolvedDestination: &revision.DestinationResolution{Raw: s.dest.Raw, Plan: s.dest.Plan},
	})
	if err != nil {
		return nil, err
	}
	s.compare = compare

	// Producer jobs and their durable records (bounded by jobsLimit).
	producers := make([]journeyProducer, 0, len(prov.ProducerJobs))
	provTruncated := false
	if provErr == nil {
		if len(prov.ProducerJobs) > s.limits.JobsLimit {
			provTruncated = true
		}
		for i := range prov.ProducerJobs {
			if i >= s.limits.JobsLimit {
				break
			}
			pj := prov.ProducerJobs[i]
			jp := &pj
			jpCopy := *jp
			producers = append(producers, journeyProducer{job: &jpCopy})
		}
	}
	for i := range producers {
		if producers[i].job.JobID == "" {
			continue
		}
		rec, err := d.loadJobRec(producers[i].job.JobID)
		if err == nil && rec != nil {
			producers[i].rec = rec
			producers[i].load = true
		}
	}
	s.producers = producers
	s.provTruncated = provTruncated

	// Focus job validation (producer or output-commit job for this revision).
	// A job record that no longer exists is still accepted as a historical
	// producer focus when durable producer disposition/provenance/managed-output
	// evidence proves the relationship to the resolved subject commit; the
	// explicit unavailable-focus status below reports the missing record
	// without fabricating execution details. Unrelated or unprovable jobs stay
	// rejected with a revision-only recovery link.
	focus := client.DatasetJourneyFocus{Stage: "dataset", Available: true}
	if s.focusJob != "" {
		focusJob := s.focusJob
		var rec *jobRec
		if r, err := d.loadJobRec(focusJob); err == nil && r != nil {
			rec = r
		}
		if rec == nil {
			if all, _ := d.scanJobRecsBounded(focusJob); all != nil {
				for i := range all {
					if all[i].OutputCommit == focusJob {
						if r, err := d.loadJobRec(all[i].ID); err == nil && r != nil {
							rec = r
							break
						}
					}
				}
			}
		}
		related := false
		if rec != nil {
			related = rec.OutputCommit == resolved.Ref.Commit
			for _, pr := range producers {
				if pr.job != nil && pr.job.JobID == rec.ID {
					related = true
					break
				}
			}
		}
		var historicalProducer *client.PromotionProducerJob
		if !related && rec == nil {
			if pj, ok := s.verifiedDeletedProducer(focusJob); ok {
				related = true
				historicalProducer = &pj
			}
		}
		if !related {
			msg := fmt.Sprintf("job_not_related: job %q is not a producer or output-commit job for %s@%s",
				s.focusJob, resolved.Ref.Repo, resolved.Ref.Commit)
			if rec == nil {
				msg = fmt.Sprintf("job_not_related: job %q has no verified producer relationship (durable producer disposition, provenance, or managed-output evidence) for %s@%s",
					s.focusJob, resolved.Ref.Repo, resolved.Ref.Commit)
			}
			return nil, journeyFocusRejection(resolved, "job_not_related", msg)
		}
		focus.Stage = "job"
		if rec != nil {
			focus.JobID = rec.ID
			focus.Pipeline = rec.Pipeline
			focus.Available = true
			if s.focusPipeline != "" && s.focusPipeline != rec.Pipeline {
				msg := fmt.Sprintf("focus_mismatch: requested pipeline %q does not match producing job %q pipeline %q for %s@%s; omit --pipeline or use the producing pipeline",
					s.focusPipeline, rec.ID, rec.Pipeline, resolved.Ref.Repo, resolved.Ref.Commit)
				return nil, journeyFocusRejection(resolved, "focus_mismatch", msg)
			}
		} else {
			focus.JobID = historicalProducer.JobID
			focus.Pipeline = historicalProducer.Pipeline
			focus.Available = false
			focus.Historical = true
			focus.UnavailableReason = fmt.Sprintf("producing job record %q is unavailable; relationship verified from durable producer disposition/provenance evidence", historicalProducer.JobID)
			if s.focusPipeline != "" && s.focusPipeline != historicalProducer.Pipeline {
				msg := fmt.Sprintf("focus_mismatch: requested pipeline %q does not match historical producing job %q pipeline %q for %s@%s; omit --pipeline or use the producing pipeline",
					s.focusPipeline, historicalProducer.JobID, historicalProducer.Pipeline, resolved.Ref.Repo, resolved.Ref.Commit)
				return nil, journeyFocusRejection(resolved, "focus_mismatch", msg)
			}
		}
	}
	if s.focusPipeline != "" && focus.JobID == "" {
		relevant := journeyRelevantPipelines(producers, compare)
		if !relevant[s.focusPipeline] {
			names := make([]string, 0, len(relevant))
			for name := range relevant {
				names = append(names, name)
			}
			sort.Strings(names)
			known := "none"
			if len(names) > 0 {
				known = strings.Join(names, ", ")
			}
			msg := fmt.Sprintf("pipeline_not_related: pipeline %q is not a producer pipeline for %s@%s (relevant pipelines: %s)",
				s.focusPipeline, resolved.Ref.Repo, resolved.Ref.Commit, known)
			return nil, journeyFocusRejection(resolved, "pipeline_not_related", msg)
		}
		focus.Stage = "pipeline"
		focus.Pipeline = s.focusPipeline
		focus.Available = true
	}
	s.focus = focus

	d.callJourneyStageHook("plan")
	pin := ""
	if s.dest.Plan != nil {
		pin = s.dest.Plan.ExpectedDestinationHead
	} else if s.dest.PinnedCommit != "" {
		pin = s.dest.PinnedCommit
	}
	if s.dest.Repo != "" && s.dest.Branch != "" {
		s.destHeadTracker = newJourneyHeadTracker(s.dest.Repo, s.dest.Branch, pin)
		s.destHeadTracker.observe(d.observeJourneyHead(s.dest.Repo, s.dest.Branch))
	}
	if s.subjectHeadTracker != nil {
		s.subjectHeadTracker.observe(d.observeJourneyHead(resolved.Ref.Repo, dataset.EffectiveBranch(resolved.Ref.Branch)))
	}
	return s, nil
}

// verifiedDeletedProducer resolves durable producer evidence for a focus job
// whose live job record no longer exists. The relationship is proven only when
// the producer entry belongs to this resolved output commit and is backed by
// durable producer disposition evidence or a managed-output commit link; an
// unreadable/missing disposition without either is rejected.
func (s *journeyState) verifiedDeletedProducer(focusJob string) (client.PromotionProducerJob, bool) {
	if s == nil || s.provErr != nil || s.prov.ProducerJobs == nil || focusJob == "" {
		return client.PromotionProducerJob{}, false
	}
	for _, pj := range s.prov.ProducerJobs {
		if pj.JobID != focusJob || pj.OutputCommit != s.resolved.Ref.Commit {
			continue
		}
		if s.resolved.Rec != nil && s.resolved.Rec.ManagedJobID == pj.JobID {
			return pj, true
		}
		if pj.DispositionID != "" && pj.DispositionHash != "" &&
			pj.DispositionSource != "" && pj.DispositionSource != "missing" &&
			pj.DispositionOwnership != "manual" {
			return pj, true
		}
	}
	return client.PromotionProducerJob{}, false
}

// journeyRevisionOnlyRoute is the focus-free recovery route for the resolved
// subject commit.
func journeyRevisionOnlyRoute(resolved revision.ResolvedRevision) string {
	return "#/investigate/" + url.PathEscape(resolved.Ref.Repo) + "/" + url.PathEscape(resolved.Ref.Commit)
}

// journeyFocusRejection returns an actionable focus validation error carrying
// the revision-only recovery link in both the message and the stable
// recoveryLink error field.
func journeyFocusRejection(resolved revision.ResolvedRevision, code, msg string) error {
	link := journeyRevisionOnlyRoute(resolved)
	return &apiStatusError{
		status:       http.StatusBadRequest,
		code:         code,
		msg:          msg + "; reopen the revision without focus at " + link,
		recoveryLink: link,
	}
}

// datasetStage builds stage 1: dataset overview files and view gaps.
func (s *journeyState) datasetStage() client.DatasetJourneyStage {
	resolved := s.resolved
	overview := s.overview
	st := newJourneyStage(client.DatasetJourneyStageDataset)
	st.Summary = fmt.Sprintf("%s@%s has %d files at commit %s", resolved.Ref.Repo, resolved.Ref.Ref, overview.Files.Count, journeyShortID(resolved.Ref.Commit))
	st.Counts["files"] = int64(overview.Files.Count)
	st.Counts["bytes"] = int64(overview.Files.TotalBytes)
	overviewQuery := url.Values{
		"repo": {resolved.Ref.Repo}, "ref": {resolved.Ref.Commit},
		"jobsLimit": {strconv.Itoa(s.limits.JobsLimit)}, "evaluationsLimit": {strconv.Itoa(s.limits.EvaluationsLimit)},
	}
	if base := s.pinnedBaseCommit(); base != "" {
		overviewQuery.Set("base", base)
	}
	st.Evidence = append(st.Evidence,
		journeyEvidence("dataset-overview", resolved.Ref.Commit, journeyTarget("/api/v1/datasets/overview", overviewQuery)),
		journeyEvidence("dataset-files", resolved.Ref.Commit, journeyTarget("/api/v1/datasets/files", url.Values{
			"repo": {resolved.Ref.Repo}, "ref": {resolved.Ref.Commit}, "sort": {"path"},
		})),
		journeyEvidence("dataset-history", resolved.Ref.Commit, journeyTarget("/api/v1/datasets/history", url.Values{
			"repo": {resolved.Ref.Repo}, "ref": {resolved.Ref.Commit},
		})),
	)
	st.Links = append(st.Links,
		s.snapshotDatasetLink("browse", "Browse files", "browse", nil),
		s.snapshotDatasetLink("preview", "Preview file", "preview", nil),
		s.snapshotDatasetLink("history", "History", "history", nil),
	)
	if lk, ok := s.liveBranchLink("latest-browse", "Browse latest branch head", "browse"); ok {
		st.Links = append(st.Links, lk)
	}
	if lk, ok := s.liveBranchLink("branch-history", "Branch history", "history"); ok {
		st.Links = append(st.Links, lk)
	}
	if overview.Files.Truncated {
		st.Truncated = true
		journeyAddGap(&st, "view_truncated", resolved.Ref.Commit, "resolved file view was truncated")
	}
	for _, g := range overview.Gaps {
		if strings.HasPrefix(g.Code, "view_") {
			journeyAddGap(&st, g.Code, g.Subject, g.Message)
		}
	}
	return journeyFinalizeStage(&st, client.DatasetJourneyStatusOK)
}

// revisionStage builds stage 2: commit lifecycle, provenance, and assessment.
func (s *journeyState) revisionStage() client.DatasetJourneyStage {
	resolved := s.resolved
	overview := s.overview
	compare := s.compare
	st := newJourneyStage(client.DatasetJourneyStageRevision)
	lifecycle := overview.Commit.Lifecycle
	if lifecycle == "" {
		lifecycle = datasetEffectiveLifecycle(resolved.Rec)
	}
	st.Summary = fmt.Sprintf("commit %s (%s, parent %s)", journeyShortID(resolved.Ref.Commit), lifecycle, journeyShortID(firstNonEmpty(overview.Commit.ParentID, "none")))
	st.Counts["provenance"] = int64(len(overview.Commit.Provenance))
	st.Counts["changedFiles"] = int64(overview.ChangedFiles.Summary.TotalChanges)
	if overview.ChangedFiles.HasBase {
		st.Counts["hasBase"] = 1
		st.Evidence = append(st.Evidence, journeyEvidence("compare", resolved.Ref.Commit, journeyTarget("/api/v1/datasets/compare", s.compareQuery())))
	}
	st.Evidence = append(st.Evidence,
		journeyEvidence("dataset-overview", resolved.Ref.Commit, journeyTarget("/api/v1/datasets/overview", url.Values{"repo": {resolved.Ref.Repo}, "ref": {resolved.Ref.Commit}})),
		journeyEvidence("explain-commit", resolved.Ref.Commit, "/api/v1/explain/commit/"+url.PathEscape(resolved.Ref.Commit)),
	)
	compareQuery := url.Values{}
	if base := s.pinnedBaseCommit(); base != "" {
		compareQuery.Set("base", base)
	}
	st.Links = append(st.Links,
		s.snapshotDatasetLink("history", "Revision history", "history", nil),
		s.snapshotDatasetLink("compare", "Compare revisions", "compare", compareQuery),
	)
	if lk, ok := s.liveBranchLink("branch-history", "Branch history", "history"); ok {
		st.Links = append(st.Links, lk)
	}
	for _, g := range overview.Gaps {
		if g.Code == "changed_files_unavailable" || g.Code == "view_unreadable" || g.Code == "parent_not_found" {
			journeyAddGap(&st, g.Code, g.Subject, g.Message)
		}
	}
	declared := client.DatasetJourneyStatusOK
	if !overview.Commit.Finished || lifecycle == "open" {
		journeyAddReason(&st, "commit_open", false, "revision commit is not finished")
		declared = client.DatasetJourneyStatusAttention
	}
	if overview.Commit.Empty {
		journeyAddReason(&st, "commit_empty", false, "revision commit is empty")
		declared = client.DatasetJourneyStatusAttention
	}
	headAssess := compare.Assessment.Head
	if headAssess == nil || !headAssess.Available {
		if headAssess != nil && revision.AssessmentExternal(headAssess) {
			journeyAddReason(&st, "external_unassessed", false, "revision is an external/unmanaged commit without a producer assessment")
			declared = client.DatasetJourneyStatusNotApplicable
		} else {
			journeyAddGap(&st, "assessment_unavailable", resolved.Ref.Commit, "revision assessment evidence is unavailable")
		}
	}
	return journeyFinalizeStage(&st, declared)
}

// jobStage builds stage 3: producing job records, states, and failures.
func (s *journeyState) jobStage() client.DatasetJourneyStage {
	resolved := s.resolved
	producers := s.producers
	st := newJourneyStage(client.DatasetJourneyStageJob)
	jobStates := map[string]int64{}
	failedProducers := []journeyProducer{}
	var jobGaps []client.DatasetGap
	if s.provErr != nil {
		jobGaps = append(jobGaps, client.DatasetGap{Code: "provenance_unavailable", Subject: resolved.Ref.Commit, Message: "producer provenance evidence is unavailable"})
	}
	if s.provTruncated {
		st.Truncated = true
	}
	manual := resolved.Rec.ManagedJobID == "" && len(resolved.Rec.Provenance) == 0
	for _, pr := range producers {
		pj := pr.job
		if pj == nil {
			continue
		}
		state := pj.State
		if state == "" {
			state = "unknown"
		}
		jobStates[state]++
		st.Counts["producers"]++
		jobID := pj.JobID
		if jobID != "" {
			if pr.rec == nil {
				if pj.DispositionID != "" || (pj.DispositionSource != "" && pj.DispositionSource != "missing") {
					jobGaps = append(jobGaps, client.DatasetGap{Code: "producer_job_unreadable", Subject: jobID, Message: fmt.Sprintf("producer job record %s is unavailable; durable producer disposition evidence remains", jobID)})
				} else {
					jobGaps = append(jobGaps, client.DatasetGap{Code: "producer_job_unreadable", Subject: jobID, Message: fmt.Sprintf("producer job %s evidence could not be read", jobID)})
				}
			}
			if pr.rec != nil {
				st.Evidence = append(st.Evidence,
					journeyEvidence("job", jobID, "/api/v1/jobs/"+url.PathEscape(jobID)),
					journeyEvidence("explain-job", jobID, "/api/v1/explain/job/"+url.PathEscape(jobID)),
				)
				if pr.rec.Manifest != nil {
					st.Evidence = append(st.Evidence, journeyEvidence("manifest", pr.rec.Manifest.ID, "/api/v1/jobs/"+url.PathEscape(jobID)+"/manifest"))
				}
			} else if pj.DispositionID != "" || (pj.DispositionSource != "" && pj.DispositionSource != "missing") {
				st.Evidence = append(st.Evidence, journeyEvidence("producer-disposition", firstNonEmptyString(pj.DispositionID, jobID),
					"/api/v1/explain/commit/"+url.PathEscape(resolved.Ref.Commit)))
			}
			if pj.Pipeline != "" {
				st.Links = append(st.Links, journeyLink("pipeline", "Pipeline "+pj.Pipeline, journeyPipelineHash(pj.Pipeline)))
				if pr.rec != nil {
					st.Links = append(st.Links,
						journeyLink("job", "Producing job "+jobID, journeyJobHash(pj.Pipeline, jobID, nil)),
						journeyLink("manifest", "Job manifest", journeyJobHash(pj.Pipeline, jobID, nil)),
					)
				}
			}
		}
		switch state {
		case stateFailure, stateKilled:
			failedProducers = append(failedProducers, pr)
		}
	}
	s.failedProducers = failedProducers
	for state, n := range jobStates {
		st.Counts[state] = n
	}
	declared := client.DatasetJourneyStatusOK
	if len(producers) == 0 {
		if manual {
			st.Summary = "unmanaged/manual commit has no producing job"
			journeyAddReason(&st, "no_producer_job", false, "revision has no managed producing job")
			declared = client.DatasetJourneyStatusNotApplicable
		} else if s.provErr != nil {
			st.Summary = "producer evidence is unavailable"
		} else {
			st.Summary = "no producer job record was found for this revision"
			jobGaps = append(jobGaps, client.DatasetGap{Code: "producer_job_missing", Subject: resolved.Ref.Commit, Message: "revision claims managed provenance but no producer job record was found"})
		}
	} else {
		successes := int64(0)
		blocked := false
		inProgress := false
		for _, pr := range producers {
			if pr.job == nil {
				continue
			}
			switch pr.job.State {
			case stateSuccess:
				successes++
			case stateFailure, stateKilled:
				blocked = true
				journeyAddReason(&st, "producer_job_failed", true, fmt.Sprintf("producer job %s is %s", pr.job.JobID, pr.job.State))
			case stateQueued, stateRunning:
				inProgress = true
				journeyAddReason(&st, "producer_job_in_progress", false, fmt.Sprintf("producer job %s is %s", pr.job.JobID, pr.job.State))
			}
		}
		st.Summary = fmt.Sprintf("%d producer job(s): success=%d failed/killed=%d", len(producers), successes, jobStates[stateFailure]+jobStates[stateKilled])
		if blocked {
			declared = client.DatasetJourneyStatusBlocked
		} else if inProgress {
			declared = client.DatasetJourneyStatusAttention
		}
	}
	for _, g := range jobGaps {
		journeyAddGap(&st, g.Code, g.Subject, g.Message)
	}
	return journeyFinalizeStage(&st, declared)
}

// inputsStage builds stage 4: input revisions and lineage.
func (s *journeyState) inputsStage() client.DatasetJourneyStage {
	resolved := s.resolved
	inAns := s.compare.Answers.Inputs
	st := newJourneyStage(client.DatasetJourneyStageInputs)
	st.Summary = fmt.Sprintf("%d input commit(s), %d producer(s), %d changed binding(s), %d missing commit(s)",
		len(inAns.Head.InputCommits), len(inAns.Head.Producers), len(inAns.Changes), len(inAns.MissingCommits))
	st.Counts["inputCommits"] = int64(len(inAns.Head.InputCommits))
	st.Counts["producers"] = int64(len(inAns.Head.Producers))
	st.Counts["changes"] = int64(len(inAns.Changes))
	st.Counts["missingCommits"] = int64(len(inAns.MissingCommits))
	st.Truncated = inAns.Truncated
	st.Gaps = append(st.Gaps, inAns.Gaps...)
	for _, c := range inAns.MissingCommits {
		journeyAddGap(&st, "missing_input_commit", c, fmt.Sprintf("input commit %s is referenced but not present in the store", c))
	}
	st.Evidence = append(st.Evidence,
		journeyEvidence("compare", resolved.Ref.Commit, journeyTarget("/api/v1/datasets/compare", s.compareQuery())),
		journeyEvidence("lineage", resolved.Ref.Commit, journeyTarget("/api/v1/datasets/lineage", url.Values{
			"repo": {resolved.Ref.Repo}, "ref": {resolved.Ref.Commit},
		})),
	)
	inputCompareQuery := url.Values{}
	if base := s.pinnedBaseCommit(); base != "" {
		inputCompareQuery.Set("base", base)
	}
	st.Links = append(st.Links,
		s.snapshotDatasetLink("lineage", "Input lineage", "lineage", nil),
		s.snapshotDatasetLink("compare", "Compare inputs", "compare", inputCompareQuery),
	)
	for _, pr := range s.producers {
		if pr.job != nil && pr.job.Pipeline != "" && pr.job.JobID != "" {
			st.Links = append(st.Links, journeyLink("job", "Producer "+pr.job.JobID, journeyJobHash(pr.job.Pipeline, pr.job.JobID, nil)))
		}
	}
	declared := client.DatasetJourneyStatusOK
	switch inAns.Status {
	case client.RevisionComparisonStatusUnknown:
		declared = client.DatasetJourneyStatusUnknown
	case client.RevisionComparisonStatusNotApplicable:
		declared = client.DatasetJourneyStatusNotApplicable
	}
	if len(st.Gaps) > 0 || inAns.Truncated {
		if declared != client.DatasetJourneyStatusNotApplicable {
			declared = client.DatasetJourneyStatusUnknown
		}
	}
	return journeyFinalizeStage(&st, declared)
}

// pipelineStage builds stage 5: pipeline definition, producer links, and drift.
func (s *journeyState) pipelineStage() client.DatasetJourneyStage {
	resolved := s.resolved
	pipeAns := s.compare.Answers.Pipeline
	st := newJourneyStage(client.DatasetJourneyStagePipeline)
	st.Summary = fmt.Sprintf("%d pipeline producer(s), %d change(s)", len(pipeAns.Head.Producers), len(pipeAns.Changes))
	st.Counts["producers"] = int64(len(pipeAns.Head.Producers))
	st.Counts["changes"] = int64(len(pipeAns.Changes))
	st.Truncated = pipeAns.Truncated
	st.Gaps = append(st.Gaps, pipeAns.Gaps...)
	var declared string
	switch pipeAns.Status {
	case client.RevisionComparisonStatusUnknown:
		declared = client.DatasetJourneyStatusUnknown
	case client.RevisionComparisonStatusNotApplicable:
		declared = client.DatasetJourneyStatusNotApplicable
	default:
		declared = client.DatasetJourneyStatusOK
	}
	if len(pipeAns.Head.Producers) == 0 && len(s.producers) == 0 {
		declared = client.DatasetJourneyStatusNotApplicable
	}
	// Drift versus the live pipeline definition: a persisted producer's
	// version/spec/transform differing from the current pipeline is
	// reported as an explicit non-blocking reason, never silently ok.
	seenPipelines := map[string]bool{}
	for _, pr := range s.producers {
		if pr.job == nil || pr.job.Pipeline == "" || seenPipelines[pr.job.Pipeline] {
			continue
		}
		seenPipelines[pr.job.Pipeline] = true
		name := pr.job.Pipeline
		st.Evidence = append(st.Evidence, journeyEvidence("compare", resolved.Ref.Commit, journeyTarget("/api/v1/datasets/compare", url.Values{"repo": {resolved.Ref.Repo}, "ref": {resolved.Ref.Commit}})))
		st.Links = append(st.Links,
			journeyLink("pipeline", "Pipeline "+name, journeyPipelineHash(name)),
			journeyLink("job", "Producer jobs", journeyJobHash(name, firstNonEmpty(pr.job.JobID, "none"), nil)),
		)
		if pl, err := s.d.loadPipeline(name); err == nil && pr.rec != nil {
			if pl.Version != pr.rec.Version || (pr.rec.SpecCommit != "" && pl.SpecCommit != "" && pl.SpecCommit != pr.rec.SpecCommit) {
				journeyAddReason(&st, "pipeline_drifted", false, fmt.Sprintf("live pipeline %s (v%d) differs from producing version v%d", name, pl.Version, pr.rec.Version))
			}
		} else if err != nil {
			journeyAddReason(&st, "live_pipeline_unavailable", false, fmt.Sprintf("live pipeline %s definition is unavailable", name))
		}
	}
	if len(pipeAns.Head.Producers) > 0 {
		st.Evidence = append(st.Evidence, journeyEvidence("manifest", resolved.Ref.Commit, journeyTarget("/api/v1/datasets/lineage", url.Values{"repo": {resolved.Ref.Repo}, "ref": {resolved.Ref.Commit}})))
	}
	return journeyFinalizeStage(&st, declared)
}

// qualityStage builds stage 6: quality evidence, reports, and contract evaluations.
func (s *journeyState) qualityStage() client.DatasetJourneyStage {
	resolved := s.resolved
	st := newJourneyStage(client.DatasetJourneyStageQuality)
	declared := client.DatasetJourneyStatusOK
	if s.qerr != nil {
		st.Summary = "quality evidence is unavailable"
		journeyAddGap(&st, "quality_unavailable", resolved.Ref.Commit, fmt.Sprintf("quality evidence is unavailable: %v", s.qerr))
		declared = client.DatasetJourneyStatusUnknown
	} else {
		q := s.qualityDoc
		st.Gaps = append(st.Gaps, q.Gaps...)
		st.Truncated = q.Truncated || q.JobsTruncated
		st.Counts["producerJobs"] = int64(len(q.ProducerJobs))
		st.Counts["contracts"] = int64(len(q.ContractBindings))
		st.Counts["evaluations"] = int64(len(q.ContractEvaluations))
		reports := int64(0)
		quarantined := int64(0)
		for _, pj := range q.ProducerJobs {
			if pj.Quality.ReportAvailable {
				reports++
				st.Evidence = append(st.Evidence, journeyEvidence("job-quality", pj.JobID, "/api/v1/jobs/"+url.PathEscape(pj.JobID)+"/quality"))
			}
			if pj.Quality.Quarantined {
				quarantined++
			}
			if pj.JobID != "" && pj.Pipeline != "" {
				st.Links = append(st.Links, journeyLink("job", "Producer "+pj.JobID, journeyJobHash(pj.Pipeline, pj.JobID, nil)))
			}
		}
		st.Counts["qualityReports"] = reports
		st.Counts["quarantined"] = quarantined
		for _, ev := range q.ContractEvaluations {
			if ev.EvaluationID != "" {
				st.Evidence = append(st.Evidence, journeyEvidence("contract-evaluation", ev.EvaluationID, "/api/v1/contracts/evaluations/"+url.PathEscape(ev.EvaluationID)))
			}
		}
		st.Summary = fmt.Sprintf("quality outcome %s: %d producer job(s), %d report(s), %d contract evaluation(s)", q.Outcome, len(q.ProducerJobs), reports, len(q.ContractEvaluations))
		st.Evidence = append(st.Evidence, journeyEvidence("quality", resolved.Ref.Commit, journeyTarget("/api/v1/datasets/quality", url.Values{
			"repo": {resolved.Ref.Repo}, "ref": {resolved.Ref.Commit},
			"jobsLimit": {strconv.Itoa(s.limits.JobsLimit)}, "evaluationsLimit": {strconv.Itoa(s.limits.EvaluationsLimit)},
		})))
		st.Links = append(st.Links, s.snapshotDatasetLink("quality", "Quality", "quality", nil))
		switch q.Outcome {
		case "passed":
			// explicit pass evidence only
		case "failed":
			journeyAddReason(&st, "quality_failed", true, "quality reports or contract evaluations failed")
			declared = client.DatasetJourneyStatusBlocked
		case "warned":
			journeyAddReason(&st, "quality_warned", false, "quality evidence has non-blocking warnings")
			declared = client.DatasetJourneyStatusAttention
		case "unavailable":
			journeyAddGap(&st, "quality_unavailable", resolved.Ref.Commit, "quality evidence is incomplete or unavailable")
			declared = client.DatasetJourneyStatusUnknown
		default:
			if len(q.ProducerJobs) == 0 && len(q.ContractBindings) == 0 && len(q.ContractEvaluations) == 0 {
				journeyAddReason(&st, "no_quality_policy", false, "no quality policy, contract, or producer quality evidence applies")
				declared = client.DatasetJourneyStatusNotApplicable
			} else {
				journeyAddGap(&st, "quality_unavailable", resolved.Ref.Commit, "quality evidence is absent for a revision with quality policy/contract evidence")
				declared = client.DatasetJourneyStatusUnknown
			}
		}
	}
	return journeyFinalizeStage(&st, declared)
}

// comparisonStage builds stage 7: revision comparison answers and gaps.
func (s *journeyState) comparisonStage() client.DatasetJourneyStage {
	resolved := s.resolved
	compare := s.compare
	st := newJourneyStage(client.DatasetJourneyStageComparison)
	st.Counts["answers"] = 8
	st.Counts["gaps"] = int64(len(compare.Gaps))
	if compare.Answers.WhatChanged.Summary.TotalChanges > 0 || compare.Base != nil {
		st.Counts["changedFiles"] = int64(compare.Answers.WhatChanged.Summary.TotalChanges)
	}
	st.Truncated = compare.Truncated
	st.Gaps = append(st.Gaps, compare.Gaps...)
	st.Evidence = append(st.Evidence, journeyEvidence("compare", resolved.Ref.Commit, journeyTarget("/api/v1/datasets/compare", s.compareQuery())))
	comparisonQuery := url.Values{}
	if base := s.pinnedBaseCommit(); base != "" {
		comparisonQuery.Set("base", base)
	}
	st.Links = append(st.Links, s.snapshotDatasetLink("compare", "Compare revisions", "compare", comparisonQuery))
	declared := client.DatasetJourneyStatusOK
	if compare.Base == nil && compare.BaseSource == "none" {
		st.Summary = "no base revision resolved; comparison answers are not applicable"
		journeyAddReason(&st, "no_base", false, "no base revision was resolved for comparison")
		declared = client.DatasetJourneyStatusNotApplicable
	} else {
		baseCommit := resolved.Ref.Commit
		if compare.Base != nil && compare.Base.Commit != "" {
			baseCommit = compare.Base.Commit
		}
		st.Summary = fmt.Sprintf("comparison over %s..%s: %d changed file(s), %d answer gap(s)", journeyShortID(baseCommit), journeyShortID(resolved.Ref.Commit), compare.Answers.WhatChanged.Summary.TotalChanges, len(compare.Gaps))
	}
	if len(st.Gaps) > 0 && declared != client.DatasetJourneyStatusNotApplicable {
		declared = client.DatasetJourneyStatusUnknown
	}
	return journeyFinalizeStage(&st, declared)
}

// promotionStage builds stage 8: destination promotion eligibility and links.
func (s *journeyState) promotionStage() client.DatasetJourneyStage {
	overview := s.overview
	headAssess := s.compare.Assessment.Head
	st := newJourneyStage(client.DatasetJourneyStagePromotion)
	declared := client.DatasetJourneyStatusOK
	st.Counts["blocking"] = 0
	st.Counts["warnings"] = 0
	if s.dest.Plan != nil {
		destPlan := s.dest.Plan
		if s.dest.PinnedCommit != "" && destPlan.ExpectedDestinationHead != s.dest.PinnedCommit {
			journeyAddGap(&st, "destination_head_moved", s.dest.Raw, fmt.Sprintf("destination head is %s; captured destination commit is %s",
				journeyShortID(destPlan.ExpectedDestinationHead), journeyShortID(s.dest.PinnedCommit)))
		}
		st.Counts["blocking"] = int64(len(destPlan.Blocking))
		st.Counts["warnings"] = int64(len(destPlan.Warnings))
		if destPlan.Applyable {
			st.Counts["applyable"] = 1
		}
		st.Evidence = append(st.Evidence, journeyEvidence("promotion-plan", destPlan.PlanHash, "/api/v1/promotions/plan"))
		st.Summary = fmt.Sprintf("destination %s@%s: applyable=%t blocking=%d warnings=%d", destPlan.Repo, destPlan.Branch, destPlan.Applyable, len(destPlan.Blocking), len(destPlan.Warnings))
		if !destPlan.Applyable {
			declared = client.DatasetJourneyStatusBlocked
			journeyAddReason(&st, "promotion_blocked", true, fmt.Sprintf("destination promotion plan is not applyable (%d blocking check(s))", len(destPlan.Blocking)))
			for i, b := range destPlan.Blocking {
				if i >= 5 {
					break
				}
				journeyAddReason(&st, firstNonEmpty(b.Code, "promotion_blocking"), true, b.Message)
			}
		}
		if len(destPlan.Warnings) > 0 {
			journeyAddReason(&st, "promotion_warnings", false, fmt.Sprintf("promotion plan has %d warning(s)", len(destPlan.Warnings)))
			if declared == client.DatasetJourneyStatusOK {
				declared = client.DatasetJourneyStatusAttention
			}
		}
		if destPlan.DownstreamSummary.Inconsistent > 0 {
			journeyAddReason(&st, "downstream_inconsistent", false, fmt.Sprintf("%d downstream dataset(s) are inconsistent with the destination revision", destPlan.DownstreamSummary.Inconsistent))
			if declared == client.DatasetJourneyStatusOK {
				declared = client.DatasetJourneyStatusAttention
			}
		}
	} else {
		st.Summary = fmt.Sprintf("promotion unavailable for destination %s: plan evidence could not be resolved", s.dest.Raw)
		if destResolutionErr := s.dest.Err; destResolutionErr != nil {
			journeyAddGap(&st, "promotion_plan_unavailable", s.dest.Raw, fmt.Sprintf("destination promotion plan is unavailable: %v", destResolutionErr))
		} else {
			journeyAddGap(&st, "promotion_plan_unavailable", s.dest.Raw, "destination promotion plan is unavailable")
		}
		declared = client.DatasetJourneyStatusUnknown
	}
	if overview.Promotion.LatestRecordID != "" {
		st.Counts["records"] = 1
		st.Evidence = append(st.Evidence, journeyEvidence("promotion-record", overview.Promotion.LatestRecordID, "/api/v1/promotions/"+url.PathEscape(overview.Promotion.LatestRecordID)))
	}
	if overview.Promotion.ActivePromotionID != "" {
		journeyAddReason(&st, "promotion_pending", false, fmt.Sprintf("active promotion %s is %s", overview.Promotion.ActivePromotionID, overview.Promotion.LatestStatus))
		if declared == client.DatasetJourneyStatusOK {
			declared = client.DatasetJourneyStatusAttention
		}
	}
	if overview.Promotion.RollbackAvailable {
		st.Counts["rollbackAvailable"] = 1
	}
	if headAssess != nil && headAssess.Available {
		st.Counts["productionEligible"] = 0
		if headAssess.ProductionEligible {
			st.Counts["productionEligible"] = 1
		}
	}
	for _, pr := range s.producers {
		if pr.job != nil && pr.job.JobID != "" {
			st.Links = append(st.Links, journeyLink("job", "Producer "+pr.job.JobID, journeyJobHash(pr.job.Pipeline, pr.job.JobID, nil)))
		}
	}
	promoteQuery := url.Values{}
	if s.dest.Raw != "" {
		promoteQuery.Set("destination", s.dest.Raw)
	}
	st.Links = append(st.Links, s.snapshotDatasetLink("promote", "Promote revision", "promote", promoteQuery))
	st.Links = append(st.Links, s.snapshotDatasetLink("rollback", "Rollback", "rollback", nil))
	if s.dest.Repo != "" && s.dest.Branch != "" {
		st.Links = append(st.Links, journeyLiveLink("destination-live", "Observe destination head", s.dest.Repo, s.dest.Branch, "browse", nil))
	}
	return journeyFinalizeStage(&st, declared)
}

// recoveryStage builds stage 9: failed-producer recovery and rollback evidence.
func (s *journeyState) recoveryStage() client.DatasetJourneyStage {
	overview := s.overview
	st := newJourneyStage(client.DatasetJourneyStageRecoveryRollback)
	declared := client.DatasetJourneyStatusOK
	recoverySummaries := map[string]*client.RecoverySummary{}
	unreplayable := false
	retryAvailable := false
	for _, pr := range s.failedProducers {
		if pr.rec == nil || pr.job == nil {
			continue
		}
		rec := pr.rec
		var ass *client.AssessmentSummary
		if s.d != nil {
			ass = s.d.assessmentSummaryForJobRec(rec)
		}
		var disp *client.DispositionSummary
		if ass != nil {
			disp = s.d.dispositionSummaryForJobRec(rec)
			ass.Disposition = disp
		}
		summary := s.d.recoverySummaryForJobRec(rec, ass, disp)
		recoverySummaries[rec.ID] = summary
		st.Counts["failedProducers"]++
		st.Evidence = append(st.Evidence,
			journeyEvidence("recovery", rec.ID, "/api/v1/explain/job/"+url.PathEscape(rec.ID)),
			journeyEvidence("explain-job", rec.ID, "/api/v1/explain/job/"+url.PathEscape(rec.ID)),
			journeyEvidence("job", rec.ID, "/api/v1/jobs/"+url.PathEscape(rec.ID)),
		)
		st.Links = append(st.Links,
			journeyLink("job", "Failed job "+rec.ID, journeyJobHash(rec.Pipeline, rec.ID, nil)),
			journeyLink("replay", "Inspect replay options", journeyJobHash(rec.Pipeline, rec.ID, url.Values{"replay": {"failed-only"}})),
		)
		if summary == nil {
			journeyAddGap(&st, "recovery_unavailable", rec.ID, fmt.Sprintf("recovery evidence for failed job %s is unavailable", rec.ID))
			continue
		}
		hasRetry := false
		for _, a := range summary.SuggestedActions {
			if a.Kind == client.RecoveryActionRetryFailed {
				hasRetry = true
				retryAvailable = true
				journeyAddReason(&st, "retry_available", false, fmt.Sprintf("failed-only replay action is available for job %s: %s", rec.ID, a.Command))
			}
		}
		if !hasRetry && summary.Counts.Failed > 0 {
			unreplayable = true
			journeyAddReason(&st, "producer_unreplayable", true, fmt.Sprintf("failed job %s has failed datums but no replay action is available", rec.ID))
		}
	}
	if len(recoverySummaries) > 0 {
		st.Counts["reusableDatums"] = 0
		st.Counts["failedDatums"] = 0
		for _, summary := range recoverySummaries {
			st.Counts["reusableDatums"] += int64(summary.Counts.Processed + summary.Counts.Recovered)
			st.Counts["failedDatums"] += int64(summary.Counts.Failed)
		}
	}
	if unreplayable {
		declared = client.DatasetJourneyStatusBlocked
	}
	// Rollback candidate/availability evidence.
	if overview.Promotion.RollbackAvailable {
		st.Counts["rollbackAvailable"] = 1
		journeyAddReason(&st, "rollback_available", false, "a rollback promotion candidate is available for the destination branch")
		if declared == client.DatasetJourneyStatusOK {
			declared = client.DatasetJourneyStatusAttention
		}
	} else if overview.Promotion.LatestStatus == promotion.StatusApplied && overview.Promotion.LatestRecordID != "" {
		st.Counts["rollbackRefused"] = 1
		journeyAddReason(&st, "rollback_refused", true, fmt.Sprintf("latest applied promotion %s has no available rollback candidate", overview.Promotion.LatestRecordID))
		declared = client.DatasetJourneyStatusBlocked
	}
	if s.dest.Plan != nil && s.dest.Plan.DownstreamSummary.Inconsistent > 0 {
		journeyAddReason(&st, "downstream_inconsistent", false, fmt.Sprintf("%d downstream dataset(s) are inconsistent", s.dest.Plan.DownstreamSummary.Inconsistent))
		if declared == client.DatasetJourneyStatusOK {
			declared = client.DatasetJourneyStatusAttention
		}
	}
	if s.dest.Raw != "" && (s.dest.Plan == nil || (s.destHeadTracker != nil && !s.destHeadTracker.snapshot().Available)) {
		reason := "destination plan is unavailable"
		if s.dest.Err != nil {
			reason = s.dest.Err.Error()
		} else if s.destHeadTracker != nil {
			reason = "destination branch is no longer observable"
		}
		journeyAddGap(&st, "recovery_target_unavailable", s.dest.Raw, fmt.Sprintf("recovery target destination %s is unavailable: %s", s.dest.Raw, reason))
	}
	if len(s.failedProducers) == 0 && !overview.Promotion.RollbackAvailable {
		declared = client.DatasetJourneyStatusNotApplicable
		if len(st.Gaps) == 0 {
			journeyAddReason(&st, "no_recovery_action", false, "no failed/killed producer and no rollback candidate exist")
		}
	}
	if retryAvailable {
		st.Summary = fmt.Sprintf("%d failed producer(s); failed-only replay action available, %d rollback candidate(s)", len(s.failedProducers), boolInt(overview.Promotion.RollbackAvailable))
	} else if len(s.failedProducers) > 0 {
		st.Summary = fmt.Sprintf("%d failed producer(s); no replay action available", len(s.failedProducers))
	} else {
		st.Summary = fmt.Sprintf("no failed producer; rollback available=%t", overview.Promotion.RollbackAvailable)
	}
	for _, pr := range s.producers {
		if pr.job != nil && pr.job.JobID != "" && !failedProducerContains(s.failedProducers, pr.job.JobID) {
			st.Evidence = append(st.Evidence, journeyEvidence("job", pr.job.JobID, "/api/v1/jobs/"+url.PathEscape(pr.job.JobID)))
		}
	}
	if overview.Promotion.LatestRecordID != "" {
		st.Evidence = append(st.Evidence, journeyEvidence("promotion-record", overview.Promotion.LatestRecordID, "/api/v1/promotions/"+url.PathEscape(overview.Promotion.LatestRecordID)))
	}
	if s.dest.Plan != nil {
		st.Evidence = append(st.Evidence, journeyEvidence("promotion-plan", s.dest.Plan.PlanHash, "/api/v1/promotions/plan"))
	}
	st.Links = append(st.Links, s.snapshotDatasetLink("rollback", "Rollback", "rollback", nil))
	return journeyFinalizeStage(&st, declared)
}

// observeJourneyHeads records mutable branch-head observations after all
// stages are derived; these observations never alter the resolved
// subject/base snapshot facts.
func (s *journeyState) observeJourneyHeads(out *client.DatasetJourney) {
	resolved := s.resolved
	if s.subjectHeadTracker != nil {
		s.subjectHeadTracker.observe(s.d.observeJourneyHead(resolved.Ref.Repo, dataset.EffectiveBranch(resolved.Ref.Branch)))
	}
	if s.destHeadTracker != nil {
		s.destHeadTracker.observe(s.d.observeJourneyHead(s.dest.Repo, s.dest.Branch))
	}
	var observed client.DatasetJourneyObserved
	if s.subjectHeadTracker != nil {
		head := s.subjectHeadTracker.snapshot()
		observed.SubjectHead = &head
		ds := journeyStageByKey(out, client.DatasetJourneyStageDataset)
		if ds == nil {
			ds = &client.DatasetJourneyStage{Key: client.DatasetJourneyStageDataset}
		}
		switch {
		case !head.Available:
			journeyAddReason(ds, "branch_moved", false, fmt.Sprintf("current head of %s@%s is unavailable", head.Repo, head.Branch))
			journeyAddGap(ds, "current_head_unavailable", head.Repo+"@"+head.Branch, fmt.Sprintf("observed branch %s@%s no longer resolves; stage facts remain pinned to commit %s", head.Repo, head.Branch, journeyShortID(head.SnapshotCommit)))
		case head.Moved:
			journeyAddReason(ds, "branch_moved", false, fmt.Sprintf("current head of %s@%s is %s", head.Repo, head.Branch, journeyShortID(head.Commit)))
			journeyAddGap(ds, "current_head_moved", head.Repo+"@"+head.Branch, fmt.Sprintf("current head %s differs from resolved subject commit %s; stage facts use the resolved commit", journeyShortID(head.Commit), journeyShortID(head.SnapshotCommit)))
		}
		if head.ChangedDuringRequest {
			journeyAddGap(ds, "branch_moved_during_request", head.Repo+"@"+head.Branch, fmt.Sprintf("branch %s@%s moved during the request; stage facts remain pinned to commit %s", head.Repo, head.Branch, journeyShortID(head.SnapshotCommit)))
		}
		*ds = journeyFinalizeStage(ds, ds.Status)
	}
	if s.destHeadTracker != nil {
		head := s.destHeadTracker.snapshot()
		observed.DestinationHead = &head
		ps := journeyStageByKey(out, client.DatasetJourneyStagePromotion)
		if ps != nil {
			changed := false
			switch {
			case !head.Available:
				journeyAddGap(ps, "destination_head_unavailable", head.Repo+"@"+head.Branch, fmt.Sprintf("observed destination branch %s@%s no longer resolves; promotion plan expected head %s", head.Repo, head.Branch, journeyShortID(head.SnapshotCommit)))
				changed = true
			case head.ChangedDuringRequest && head.Commit != head.SnapshotCommit && head.SnapshotCommit != "":
				journeyAddGap(ps, "destination_head_moved", head.Repo+"@"+head.Branch, fmt.Sprintf("destination head moved to %s after the plan expected %s", journeyShortID(head.Commit), journeyShortID(head.SnapshotCommit)))
				changed = true
			case head.ChangedDuringRequest:
				journeyAddGap(ps, "destination_moved_during_request", head.Repo+"@"+head.Branch, fmt.Sprintf("destination branch %s@%s moved during the request", head.Repo, head.Branch))
				changed = true
			}
			if changed {
				*ps = journeyFinalizeStage(ps, ps.Status)
			}
		}
	}
	if observed.SubjectHead != nil || observed.DestinationHead != nil {
		out.Observed = &observed
	}
}

// finalizeJourneyRollup computes the cross-stage gap/truncation rollup.
func finalizeJourneyRollup(out *client.DatasetJourney) {
	var allGaps []client.DatasetGap
	truncated := false
	for i := range out.Stages {
		if out.Stages[i].Truncated {
			truncated = true
		}
		allGaps = append(allGaps, out.Stages[i].Gaps...)
	}
	out.Gaps = datasetPageNormalizeGaps(allGaps)
	if out.Gaps == nil {
		out.Gaps = []client.DatasetGap{}
	}
	out.Truncated = truncated
	out.Complete = len(out.Gaps) == 0 && !truncated
}
