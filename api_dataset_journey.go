package main

// Read-only dataset investigation journey aggregation. GET
// /api/v1/datasets/journey composes the existing overview, diff, lineage,
// quality, revision-comparison, promotion-plan, provenance, job/recovery,
// and explain derivations into one deterministic nine-stage document. It
// never mutates control-plane state, never fabricates a passing stage, and
// reports explicit closed statuses, counts, reasons, gaps, evidence
// targets, and console links. See docs/reference/dataset-page-api.md.

import (
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"

	"sandman/client"
	"sandman/internal/promotion"
	"sandman/internal/revision"
)

const (
	journeyDefaultMaxFiles = 50
	journeyDefaultMaxRows  = 500
	journeyDefaultMaxBytes = 1048576
)

type journeyParams struct {
	repo             string
	ref              string
	base             string
	destination      string
	job              string
	pipeline         string
	jobsLimit        int
	evaluationsLimit int
	maxFiles         int
	maxRows          int
	maxBytes         int
}

func (d *daemon) registerJourneyRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/datasets/journey", d.instrument("datasets.journey", hErr(d.datasetJourneyH)))
}

func (d *daemon) datasetJourneyH(w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()
	repo := strings.TrimSpace(q.Get("repo"))
	ref := strings.TrimSpace(q.Get("ref"))
	if repo == "" || ref == "" {
		return fmt.Errorf("repo and ref are required")
	}
	jobsLimit, err := datasetQueryLimit(q, "jobsLimit", datasetOverviewDefaultJobsLimit, datasetOverviewMaxJobsLimit)
	if err != nil {
		return err
	}
	evaluationsLimit, err := datasetQueryLimit(q, "evaluationsLimit", datasetOverviewDefaultEvaluationsLimit, datasetOverviewMaxEvaluationsLimit)
	if err != nil {
		return err
	}
	maxFiles, err := datasetQueryLimit(q, "maxFiles", journeyDefaultMaxFiles, profileMaxMaxFiles)
	if err != nil {
		return err
	}
	maxRows, err := datasetQueryLimit(q, "maxRows", journeyDefaultMaxRows, profileMaxMaxRows)
	if err != nil {
		return err
	}
	maxBytes, err := datasetQueryLimit(q, "maxBytes", journeyDefaultMaxBytes, profileMaxMaxBytes)
	if err != nil {
		return err
	}
	out, err := d.datasetJourney(journeyParams{
		repo:             repo,
		ref:              ref,
		base:             strings.TrimSpace(q.Get("base")),
		destination:      strings.TrimSpace(q.Get("destination")),
		job:              strings.TrimSpace(q.Get("job")),
		pipeline:         strings.TrimSpace(q.Get("pipeline")),
		jobsLimit:        jobsLimit,
		evaluationsLimit: evaluationsLimit,
		maxFiles:         maxFiles,
		maxRows:          maxRows,
		maxBytes:         maxBytes,
	})
	if err != nil {
		return err
	}
	writeJSON(w, out)
	return nil
}

func journeyShortID(id string) string {
	if len(id) <= 10 {
		return id
	}
	return id[:4] + "…" + id[len(id)-4:]
}

func journeyDatasetHash(repo, ref, tab string, query url.Values) string {
	href := "#/datasets/" + url.PathEscape(repo) + "/" + url.PathEscape(ref) + "/" + tab
	if len(query) > 0 {
		href += "?" + query.Encode()
	}
	return href
}

func journeyJobHash(pipeline, jobID string, query url.Values) string {
	href := "#/pipelines/" + url.PathEscape(pipeline) + "/jobs/" + url.PathEscape(jobID)
	if len(query) > 0 {
		href += "?" + query.Encode()
	}
	return href
}

func journeyDatumHash(pipeline, jobID, datumID string) string {
	return "#/pipelines/" + url.PathEscape(pipeline) + "/jobs/" + url.PathEscape(jobID) + "/datums/" + url.PathEscape(datumID)
}

func journeyPipelineHash(name string) string {
	return "#/pipelines/" + url.PathEscape(name)
}

func journeyTarget(path string, q url.Values) string {
	if len(q) == 0 {
		return path
	}
	return path + "?" + q.Encode()
}

func journeyEvidence(kind, id, target string) client.DatasetJourneyEvidence {
	return client.DatasetJourneyEvidence{Kind: kind, ID: id, Target: target}
}

func journeyLink(rel, label, href string) client.DatasetJourneyLink {
	return client.DatasetJourneyLink{Rel: rel, Label: label, Href: href}
}

func newJourneyStage(key string, order int, label string) client.DatasetJourneyStage {
	return client.DatasetJourneyStage{
		Key:      key,
		Order:    order,
		Label:    label,
		Counts:   map[string]int64{},
		Reasons:  []client.DatasetJourneyReason{},
		Gaps:     []client.DatasetGap{},
		Evidence: []client.DatasetJourneyEvidence{},
		Links:    []client.DatasetJourneyLink{},
	}
}

func journeyAddReason(stage *client.DatasetJourneyStage, code string, blocking bool, message string) {
	stage.Reasons = append(stage.Reasons, client.DatasetJourneyReason{Code: code, Blocking: blocking, Message: message})
}

func journeyAddGap(stage *client.DatasetJourneyStage, code, subject, message string) {
	stage.Gaps = append(stage.Gaps, client.DatasetGap{Code: code, Subject: subject, Message: message})
}

func journeySortDedupeEvidence(in []client.DatasetJourneyEvidence) []client.DatasetJourneyEvidence {
	seen := map[string]bool{}
	out := make([]client.DatasetJourneyEvidence, 0, len(in))
	for _, e := range in {
		k := e.Kind + "\x00" + e.ID + "\x00" + e.Target
		if e.Kind == "" || e.ID == "" || e.Target == "" || seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, e)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Kind != out[j].Kind {
			return out[i].Kind < out[j].Kind
		}
		if out[i].ID != out[j].ID {
			return out[i].ID < out[j].ID
		}
		return out[i].Target < out[j].Target
	})
	return out
}

func journeyFinalizeStage(stage *client.DatasetJourneyStage, declared string) client.DatasetJourneyStage {
	if stage.Counts == nil {
		stage.Counts = map[string]int64{}
	}
	if stage.Reasons == nil {
		stage.Reasons = []client.DatasetJourneyReason{}
	}
	sort.SliceStable(stage.Reasons, func(i, j int) bool {
		if stage.Reasons[i].Code != stage.Reasons[j].Code {
			return stage.Reasons[i].Code < stage.Reasons[j].Code
		}
		if stage.Reasons[i].Blocking != stage.Reasons[j].Blocking {
			return stage.Reasons[i].Blocking
		}
		return stage.Reasons[i].Message < stage.Reasons[j].Message
	})
	gaps := make([]client.DatasetGap, 0, len(stage.Gaps))
	seenGaps := map[string]bool{}
	for _, g := range stage.Gaps {
		k := g.Code + "\x00" + g.Subject + "\x00" + g.Message
		if g.Code == "" || seenGaps[k] {
			continue
		}
		seenGaps[k] = true
		gaps = append(gaps, g)
	}
	stage.Gaps = datasetPageNormalizeGaps(gaps)
	stage.Evidence = journeySortDedupeEvidence(stage.Evidence)
	if stage.Links == nil {
		stage.Links = []client.DatasetJourneyLink{}
	}
	sort.SliceStable(stage.Links, func(i, j int) bool {
		if stage.Links[i].Rel != stage.Links[j].Rel {
			return stage.Links[i].Rel < stage.Links[j].Rel
		}
		if stage.Links[i].Href != stage.Links[j].Href {
			return stage.Links[i].Href < stage.Links[j].Href
		}
		return stage.Links[i].Label < stage.Links[j].Label
	})
	hasBlocking := false
	hasAttention := false
	for _, r := range stage.Reasons {
		if r.Blocking {
			hasBlocking = true
		} else {
			hasAttention = true
		}
	}
	status := declared
	switch {
	case declared == client.DatasetJourneyStatusBlocked || hasBlocking:
		status = client.DatasetJourneyStatusBlocked
	case len(stage.Gaps) > 0 || stage.Truncated:
		status = client.DatasetJourneyStatusUnknown
	case declared == client.DatasetJourneyStatusNotApplicable:
		status = client.DatasetJourneyStatusNotApplicable
	case declared == client.DatasetJourneyStatusUnknown:
		status = client.DatasetJourneyStatusUnknown
	case hasAttention || declared == client.DatasetJourneyStatusAttention:
		status = client.DatasetJourneyStatusAttention
	default:
		status = client.DatasetJourneyStatusOK
	}
	stage.Status = status
	return *stage
}

type journeyProducer struct {
	job  *client.PromotionProducerJob
	rec  *jobRec
	load bool
}

func (d *daemon) datasetJourney(p journeyParams) (client.DatasetJourney, error) {
	ctx, err := d.resolveJourneyContext(p)
	if err != nil {
		return client.DatasetJourney{}, err
	}
	resolved := ctx.Subject
	// Deterministic seamed boundary: subject/base are resolved once and
	// pinned; the test hook may advance a branch here without mixing facts.
	d.callJourneyStageHook("resolved")
	var subjectHeadTracker *journeyHeadTracker
	if resolved.Ref.Kind == "branch" {
		subjectHeadTracker = newJourneyHeadTracker(resolved.Ref.Repo, datasetEffectiveBranch(resolved.Ref.Branch), resolved.Ref.Commit)
		subjectHeadTracker.observe(d.observeJourneyHead(resolved.Ref.Repo, datasetEffectiveBranch(resolved.Ref.Branch)))
	}
	overview, err := d.datasetOverviewForResolved(ctx.Subject, ctx.Base, p.jobsLimit, p.evaluationsLimit)
	if err != nil {
		return client.DatasetJourney{}, err
	}
	pair := ctx.comparisonPair()
	compare, err := d.revisionCompare(revisionComparisonParams{
		repo:        p.repo,
		ref:         p.ref,
		base:        p.base,
		destination: p.destination,
		jobsLimit:   p.jobsLimit,
		maxFiles:    p.maxFiles,
		maxRows:     p.maxRows,
		maxBytes:    p.maxBytes,
		assumptions: client.DefaultCostAssumptions(),
		resolved:    &pair,
	})
	if err != nil {
		return client.DatasetJourney{}, err
	}
	qualityDoc, _, qerr := d.datasetQualityForResolved(resolved, p.jobsLimit, p.evaluationsLimit)

	// Producer jobs and their durable records (bounded by jobsLimit).
	prov, provAPIErr := d.promotionProvenance(resolved.Rec)
	producers := make([]journeyProducer, 0, len(prov.ProducerJobs))
	provTruncated := false
	if provAPIErr == nil {
		if len(prov.ProducerJobs) > p.jobsLimit {
			provTruncated = true
		}
		for i := range prov.ProducerJobs {
			if i >= p.jobsLimit {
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
	// Focus job validation (producer or output-commit job for this revision).
	focus := client.DatasetJourneyFocus{Stage: "dataset"}
	if p.job != "" {
		focusJob := p.job
		var rec *jobRec
		if r, err := d.loadJobRec(focusJob); err == nil && r != nil {
			rec = r
		}
		if rec == nil {
			if all, _ := d.scanJobRecsBounded(); all != nil {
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
				if pr.job.JobID == rec.ID {
					related = true
					break
				}
			}
		}
		if !related {
			return client.DatasetJourney{}, fmt.Errorf("job_not_related: job %q is not a producer or output-commit job for %s@%s", p.job, resolved.Ref.Repo, resolved.Ref.Commit)
		}
		focus.Stage = "job"
		focus.JobID = rec.ID
		focus.Pipeline = rec.Pipeline
	}
	if p.pipeline != "" {
		focus.Pipeline = p.pipeline
		if focus.JobID == "" && focus.Stage == "dataset" {
			focus.Stage = "pipeline"
		}
	}

	out := client.DatasetJourney{
		SchemaVersion: client.DatasetJourneySchemaVersion,
		Requested: &client.DatasetJourneyRequest{
			Repo:        ctx.Requested.Repo,
			Ref:         ctx.Requested.Ref,
			Base:        ctx.Requested.Base,
			Destination: ctx.Requested.Destination,
		},
		Subject: resolved.Ref,
		Focus:   focus,
		Stages:  make([]client.DatasetJourneyStage, 0, 9),
		Gaps:    []client.DatasetGap{},
	}
	if ctx.Base != nil {
		baseCopy := ctx.Base.Ref
		out.Base = &baseCopy
	}

	// Resolve the destination plan (requested or inferred) once for the
	// promotion stage.
	destRaw := p.destination
	if destRaw == "" {
		destRaw = overview.Promotion.Destination
	}
	if destRaw == "" {
		destRaw = resolved.Ref.Repo + "@" + datasetEffectiveBranch(resolved.Ref.Branch)
	}
	var destPlan *client.RevisionComparisonDestinationPlan
	var destErr error
	if destRaw != "" {
		destPlan, destErr = d.comparisonDestinationPlan(resolved.Ref, destRaw)
	}
	if destPlan != nil {
		out.Destination = &client.DatasetJourneyDestination{
			Repo:   destPlan.Repo,
			Ref:    destPlan.Ref,
			Commit: destPlan.ExpectedDestinationHead,
		}
	}
	d.callJourneyStageHook("plan")
	var destHeadTracker *journeyHeadTracker
	if destPlan != nil {
		destHeadTracker = newJourneyHeadTracker(destPlan.Repo, destPlan.Branch, destPlan.ExpectedDestinationHead)
		destHeadTracker.observe(d.observeJourneyHead(destPlan.Repo, destPlan.Branch))
	}
	if subjectHeadTracker != nil {
		subjectHeadTracker.observe(d.observeJourneyHead(resolved.Ref.Repo, datasetEffectiveBranch(resolved.Ref.Branch)))
	}

	// ---- 1. dataset ----
	st := newJourneyStage(client.DatasetJourneyStageDataset, 1, "Dataset")
	st.Summary = fmt.Sprintf("%s@%s has %d files at commit %s", resolved.Ref.Repo, resolved.Ref.Ref, overview.Files.Count, journeyShortID(resolved.Ref.Commit))
	st.Counts["files"] = int64(overview.Files.Count)
	st.Counts["bytes"] = int64(overview.Files.TotalBytes)
	st.Evidence = append(st.Evidence,
		journeyEvidence("dataset-overview", resolved.Ref.Commit, journeyTarget("/api/v1/datasets/overview", url.Values{
			"repo": {resolved.Ref.Repo}, "ref": {resolved.Ref.Commit}, "base": {p.base},
			"jobsLimit": {strconv.Itoa(p.jobsLimit)}, "evaluationsLimit": {strconv.Itoa(p.evaluationsLimit)},
		})),
		journeyEvidence("dataset-files", resolved.Ref.Commit, journeyTarget("/api/v1/datasets/files", url.Values{
			"repo": {resolved.Ref.Repo}, "ref": {resolved.Ref.Commit}, "sort": {"path"},
		})),
		journeyEvidence("dataset-history", resolved.Ref.Commit, journeyTarget("/api/v1/datasets/history", url.Values{
			"repo": {resolved.Ref.Repo}, "ref": {resolved.Ref.Commit},
		})),
	)
	st.Links = append(st.Links,
		journeyLink("browse", "Browse files", journeyDatasetHash(resolved.Ref.Repo, resolved.Ref.Ref, "browse", nil)),
		journeyLink("preview", "Preview file", journeyDatasetHash(resolved.Ref.Repo, resolved.Ref.Ref, "preview", nil)),
		journeyLink("history", "History", journeyDatasetHash(resolved.Ref.Repo, resolved.Ref.Ref, "history", nil)),
	)
	if overview.Files.Truncated {
		st.Truncated = true
		journeyAddGap(&st, "view_truncated", resolved.Ref.Commit, "resolved file view was truncated")
	}
	for _, g := range overview.Gaps {
		if strings.HasPrefix(g.Code, "view_") {
			journeyAddGap(&st, g.Code, g.Subject, g.Message)
		}
	}
	out.Stages = append(out.Stages, journeyFinalizeStage(&st, client.DatasetJourneyStatusOK))

	// ---- 2. revision ----
	st = newJourneyStage(client.DatasetJourneyStageRevision, 2, "Revision")
	lifecycle := overview.Commit.Lifecycle
	if lifecycle == "" {
		lifecycle = datasetEffectiveLifecycle(resolved.Rec)
	}
	st.Summary = fmt.Sprintf("commit %s (%s, parent %s)", journeyShortID(resolved.Ref.Commit), lifecycle, journeyShortID(firstNonEmpty(overview.Commit.ParentID, "none")))
	st.Counts["provenance"] = int64(len(overview.Commit.Provenance))
	st.Counts["changedFiles"] = int64(overview.ChangedFiles.Summary.TotalChanges)
	if overview.ChangedFiles.HasBase {
		st.Counts["hasBase"] = 1
		st.Evidence = append(st.Evidence, journeyEvidence("compare", resolved.Ref.Commit, journeyTarget("/api/v1/datasets/compare", url.Values{
			"repo": {resolved.Ref.Repo}, "ref": {resolved.Ref.Commit}, "base": {p.base},
			"jobsLimit": {strconv.Itoa(p.jobsLimit)}, "maxFiles": {strconv.Itoa(p.maxFiles)},
			"maxRows": {strconv.Itoa(p.maxRows)}, "maxBytes": {strconv.Itoa(p.maxBytes)},
		})))
	}
	st.Evidence = append(st.Evidence,
		journeyEvidence("dataset-overview", resolved.Ref.Commit, journeyTarget("/api/v1/datasets/overview", url.Values{"repo": {resolved.Ref.Repo}, "ref": {resolved.Ref.Commit}})),
		journeyEvidence("explain-commit", resolved.Ref.Commit, "/api/v1/explain/commit/"+url.PathEscape(resolved.Ref.Commit)),
	)
	st.Links = append(st.Links,
		journeyLink("history", "Revision history", journeyDatasetHash(resolved.Ref.Repo, resolved.Ref.Ref, "history", nil)),
		journeyLink("compare", "Compare revisions", journeyDatasetHash(resolved.Ref.Repo, resolved.Ref.Ref, "compare", url.Values{"base": {p.base}})),
	)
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
	out.Stages = append(out.Stages, journeyFinalizeStage(&st, declared))

	// ---- 3. job ----
	st = newJourneyStage(client.DatasetJourneyStageJob, 3, "Producing job")
	jobStates := map[string]int64{}
	failedProducers := []journeyProducer{}
	var jobGaps []client.DatasetGap
	if provAPIErr != nil {
		jobGaps = append(jobGaps, client.DatasetGap{Code: "provenance_unavailable", Subject: resolved.Ref.Commit, Message: "producer provenance evidence is unavailable"})
	}
	if provTruncated {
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
				jobGaps = append(jobGaps, client.DatasetGap{Code: "producer_job_unreadable", Subject: jobID, Message: fmt.Sprintf("producer job %s evidence could not be read", jobID)})
			}
			st.Evidence = append(st.Evidence,
				journeyEvidence("job", jobID, "/api/v1/jobs/"+url.PathEscape(jobID)),
				journeyEvidence("explain-job", jobID, "/api/v1/explain/job/"+url.PathEscape(jobID)),
			)
			if pr.rec != nil && pr.rec.Manifest != nil {
				st.Evidence = append(st.Evidence, journeyEvidence("manifest", pr.rec.Manifest.ID, "/api/v1/jobs/"+url.PathEscape(jobID)+"/manifest"))
			}
			if pj.Pipeline != "" {
				st.Links = append(st.Links,
					journeyLink("job", "Producing job "+jobID, journeyJobHash(pj.Pipeline, jobID, nil)),
					journeyLink("pipeline", "Pipeline "+pj.Pipeline, journeyPipelineHash(pj.Pipeline)),
					journeyLink("manifest", "Job manifest", journeyJobHash(pj.Pipeline, jobID, nil)),
				)
			}
		}
		switch state {
		case stateFailure, stateKilled:
			failedProducers = append(failedProducers, pr)
		}
	}
	for state, n := range jobStates {
		st.Counts[state] = n
	}
	declared = client.DatasetJourneyStatusOK
	if len(producers) == 0 {
		if manual {
			st.Summary = "unmanaged/manual commit has no producing job"
			journeyAddReason(&st, "no_producer_job", false, "revision has no managed producing job")
			declared = client.DatasetJourneyStatusNotApplicable
		} else if provAPIErr != nil {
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
	out.Stages = append(out.Stages, journeyFinalizeStage(&st, declared))

	// ---- 4. inputs ----
	st = newJourneyStage(client.DatasetJourneyStageInputs, 4, "Input revisions")
	inAns := compare.Answers.Inputs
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
		journeyEvidence("compare", resolved.Ref.Commit, journeyTarget("/api/v1/datasets/compare", url.Values{
			"repo": {resolved.Ref.Repo}, "ref": {resolved.Ref.Commit}, "base": {p.base},
			"jobsLimit": {strconv.Itoa(p.jobsLimit)}, "maxFiles": {strconv.Itoa(p.maxFiles)},
			"maxRows": {strconv.Itoa(p.maxRows)}, "maxBytes": {strconv.Itoa(p.maxBytes)},
		})),
		journeyEvidence("lineage", resolved.Ref.Commit, journeyTarget("/api/v1/datasets/lineage", url.Values{
			"repo": {resolved.Ref.Repo}, "ref": {resolved.Ref.Commit},
		})),
	)
	st.Links = append(st.Links,
		journeyLink("lineage", "Input lineage", journeyDatasetHash(resolved.Ref.Repo, resolved.Ref.Ref, "lineage", nil)),
		journeyLink("compare", "Compare inputs", journeyDatasetHash(resolved.Ref.Repo, resolved.Ref.Ref, "compare", url.Values{"base": {p.base}})),
	)
	for _, pr := range producers {
		if pr.job != nil && pr.job.Pipeline != "" && pr.job.JobID != "" {
			st.Links = append(st.Links, journeyLink("job", "Producer "+pr.job.JobID, journeyJobHash(pr.job.Pipeline, pr.job.JobID, nil)))
		}
	}
	declared = client.DatasetJourneyStatusOK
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
	out.Stages = append(out.Stages, journeyFinalizeStage(&st, declared))

	// ---- 5. pipeline ----
	st = newJourneyStage(client.DatasetJourneyStagePipeline, 5, "Pipeline definition")
	pipeAns := compare.Answers.Pipeline
	st.Summary = fmt.Sprintf("%d pipeline producer(s), %d change(s)", len(pipeAns.Head.Producers), len(pipeAns.Changes))
	st.Counts["producers"] = int64(len(pipeAns.Head.Producers))
	st.Counts["changes"] = int64(len(pipeAns.Changes))
	st.Truncated = pipeAns.Truncated
	st.Gaps = append(st.Gaps, pipeAns.Gaps...)
	if pipeAns.Status == client.RevisionComparisonStatusUnknown {
		declared = client.DatasetJourneyStatusUnknown
	} else if pipeAns.Status == client.RevisionComparisonStatusNotApplicable {
		declared = client.DatasetJourneyStatusNotApplicable
	} else {
		declared = client.DatasetJourneyStatusOK
	}
	if len(pipeAns.Head.Producers) == 0 && len(producers) == 0 {
		declared = client.DatasetJourneyStatusNotApplicable
	}
	// Drift versus the live pipeline definition: a persisted producer's
	// version/spec/transform differing from the current pipeline is
	// reported as an explicit non-blocking reason, never silently ok.
	seenPipelines := map[string]bool{}
	for _, pr := range producers {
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
		if pl, err := d.loadPipeline(name); err == nil && pr.rec != nil {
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
	out.Stages = append(out.Stages, journeyFinalizeStage(&st, declared))

	// ---- 6. quality ----
	st = newJourneyStage(client.DatasetJourneyStageQuality, 6, "Quality assessment")
	declared = client.DatasetJourneyStatusOK
	if qerr != nil {
		st.Summary = "quality evidence is unavailable"
		journeyAddGap(&st, "quality_unavailable", resolved.Ref.Commit, fmt.Sprintf("quality evidence is unavailable: %v", qerr))
		declared = client.DatasetJourneyStatusUnknown
	} else {
		q := qualityDoc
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
			"jobsLimit": {strconv.Itoa(p.jobsLimit)}, "evaluationsLimit": {strconv.Itoa(p.evaluationsLimit)},
		})))
		st.Links = append(st.Links, journeyLink("quality", "Quality", journeyDatasetHash(resolved.Ref.Repo, resolved.Ref.Ref, "quality", nil)))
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
	out.Stages = append(out.Stages, journeyFinalizeStage(&st, declared))

	// ---- 7. comparison ----
	st = newJourneyStage(client.DatasetJourneyStageComparison, 7, "Comparison")
	st.Counts["answers"] = 8
	st.Counts["gaps"] = int64(len(compare.Gaps))
	if compare.Answers.WhatChanged.Summary.TotalChanges > 0 || compare.Base != nil {
		st.Counts["changedFiles"] = int64(compare.Answers.WhatChanged.Summary.TotalChanges)
	}
	st.Truncated = compare.Truncated
	st.Gaps = append(st.Gaps, compare.Gaps...)
	st.Evidence = append(st.Evidence, journeyEvidence("compare", resolved.Ref.Commit, journeyTarget("/api/v1/datasets/compare", url.Values{
		"repo": {resolved.Ref.Repo}, "ref": {resolved.Ref.Commit}, "base": {p.base},
		"jobsLimit": {strconv.Itoa(p.jobsLimit)}, "maxFiles": {strconv.Itoa(p.maxFiles)},
		"maxRows": {strconv.Itoa(p.maxRows)}, "maxBytes": {strconv.Itoa(p.maxBytes)},
	})))
	st.Links = append(st.Links, journeyLink("compare", "Compare revisions", journeyDatasetHash(resolved.Ref.Repo, resolved.Ref.Ref, "compare", url.Values{"base": {p.base}})))
	declared = client.DatasetJourneyStatusOK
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
	out.Stages = append(out.Stages, journeyFinalizeStage(&st, declared))

	// ---- 8. promotion ----
	st = newJourneyStage(client.DatasetJourneyStagePromotion, 8, "Promotion eligibility")
	declared = client.DatasetJourneyStatusOK
	st.Counts["blocking"] = 0
	st.Counts["warnings"] = 0
	if destPlan != nil {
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
		st.Summary = fmt.Sprintf("destination %s plan evidence is unavailable", destRaw)
		journeyAddGap(&st, "promotion_plan_unavailable", destRaw, fmt.Sprintf("destination promotion plan is unavailable: %v", destErr))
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
	for _, pr := range producers {
		if pr.job != nil && pr.job.JobID != "" {
			st.Links = append(st.Links, journeyLink("job", "Producer "+pr.job.JobID, journeyJobHash(pr.job.Pipeline, pr.job.JobID, nil)))
		}
	}
	st.Links = append(st.Links, journeyLink("promote", "Promote revision", journeyDatasetHash(resolved.Ref.Repo, resolved.Ref.Ref, "promote", url.Values{"destination": {destRaw}})))
	st.Links = append(st.Links, journeyLink("rollback", "Rollback", journeyDatasetHash(resolved.Ref.Repo, resolved.Ref.Ref, "rollback", nil)))
	out.Stages = append(out.Stages, journeyFinalizeStage(&st, declared))

	// ---- 9. recovery_rollback ----
	st = newJourneyStage(client.DatasetJourneyStageRecoveryRollback, 9, "Recovery and rollback")
	declared = client.DatasetJourneyStatusOK
	recoverySummaries := map[string]*client.RecoverySummary{}
	unreplayable := false
	retryAvailable := false
	for _, pr := range failedProducers {
		if pr.rec == nil || pr.job == nil {
			continue
		}
		rec := pr.rec
		var ass *client.AssessmentSummary
		if d != nil {
			ass = d.assessmentSummaryForJobRec(rec)
		}
		var disp *client.DispositionSummary
		if ass != nil {
			disp = d.dispositionSummaryForJobRec(rec)
			ass.Disposition = disp
		}
		summary := d.recoverySummaryForJobRec(rec, ass, disp)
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
		for _, s := range recoverySummaries {
			st.Counts["reusableDatums"] += int64(s.Counts.Processed + s.Counts.Recovered)
			st.Counts["failedDatums"] += int64(s.Counts.Failed)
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
	if destPlan != nil && destPlan.DownstreamSummary.Inconsistent > 0 {
		journeyAddReason(&st, "downstream_inconsistent", false, fmt.Sprintf("%d downstream dataset(s) are inconsistent", destPlan.DownstreamSummary.Inconsistent))
		if declared == client.DatasetJourneyStatusOK {
			declared = client.DatasetJourneyStatusAttention
		}
	}
	if len(failedProducers) == 0 && !overview.Promotion.RollbackAvailable {
		declared = client.DatasetJourneyStatusNotApplicable
		if len(st.Gaps) == 0 {
			journeyAddReason(&st, "no_recovery_action", false, "no failed/killed producer and no rollback candidate exist")
		}
	}
	if retryAvailable {
		st.Summary = fmt.Sprintf("%d failed producer(s); failed-only replay action available, %d rollback candidate(s)", len(failedProducers), boolInt(overview.Promotion.RollbackAvailable))
	} else if len(failedProducers) > 0 {
		st.Summary = fmt.Sprintf("%d failed producer(s); no replay action available", len(failedProducers))
	} else {
		st.Summary = fmt.Sprintf("no failed producer; rollback available=%t", overview.Promotion.RollbackAvailable)
	}
	for _, pr := range producers {
		if pr.job != nil && pr.job.JobID != "" && !failedProducerContains(failedProducers, pr.job.JobID) {
			st.Evidence = append(st.Evidence, journeyEvidence("job", pr.job.JobID, "/api/v1/jobs/"+url.PathEscape(pr.job.JobID)))
		}
	}
	if overview.Promotion.LatestRecordID != "" {
		st.Evidence = append(st.Evidence, journeyEvidence("promotion-record", overview.Promotion.LatestRecordID, "/api/v1/promotions/"+url.PathEscape(overview.Promotion.LatestRecordID)))
	}
	if destPlan != nil {
		st.Evidence = append(st.Evidence, journeyEvidence("promotion-plan", destPlan.PlanHash, "/api/v1/promotions/plan"))
	}
	st.Links = append(st.Links, journeyLink("rollback", "Rollback", journeyDatasetHash(resolved.Ref.Repo, resolved.Ref.Ref, "rollback", nil)))
	out.Stages = append(out.Stages, journeyFinalizeStage(&st, declared))

	// Observe mutable branch heads only after all stages are derived; these
	// observations never alter the resolved subject/base snapshot facts.
	if subjectHeadTracker != nil {
		subjectHeadTracker.observe(d.observeJourneyHead(resolved.Ref.Repo, datasetEffectiveBranch(resolved.Ref.Branch)))
	}
	if destHeadTracker != nil {
		destHeadTracker.observe(d.observeJourneyHead(destPlan.Repo, destPlan.Branch))
	}
	var observed client.DatasetJourneyObserved
	if subjectHeadTracker != nil {
		head := subjectHeadTracker.snapshot()
		observed.SubjectHead = &head
		ds := &out.Stages[0]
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
	if destHeadTracker != nil && destPlan != nil {
		head := destHeadTracker.snapshot()
		observed.DestinationHead = &head
		ps := &out.Stages[7]
		if head.ChangedDuringRequest {
			switch {
			case !head.Available:
				journeyAddGap(ps, "destination_head_unavailable", head.Repo+"@"+head.Branch, fmt.Sprintf("observed destination branch %s@%s no longer resolves; promotion plan expected head %s", head.Repo, head.Branch, journeyShortID(head.SnapshotCommit)))
			case head.Commit != head.SnapshotCommit && head.SnapshotCommit != "":
				journeyAddGap(ps, "destination_head_moved", head.Repo+"@"+head.Branch, fmt.Sprintf("destination head moved to %s after the plan expected %s", journeyShortID(head.Commit), journeyShortID(head.SnapshotCommit)))
			default:
				journeyAddGap(ps, "destination_moved_during_request", head.Repo+"@"+head.Branch, fmt.Sprintf("destination branch %s@%s moved during the request", head.Repo, head.Branch))
			}
			*ps = journeyFinalizeStage(ps, ps.Status)
		}
	}
	if observed.SubjectHead != nil || observed.DestinationHead != nil {
		out.Observed = &observed
	}

	// Cross-stage rollup.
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
	return out, nil
}

func boolInt(v bool) int {
	if v {
		return 1
	}
	return 0
}

func failedProducerContains(list []journeyProducer, jobID string) bool {
	for _, pr := range list {
		if pr.job != nil && pr.job.JobID == jobID {
			return true
		}
	}
	return false
}
