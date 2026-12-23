package main

// Unified read-only revision comparison backend: one deterministic document
// over a resolved (base, head) revision pair answering what changed, input
// causes, pipeline identity, schema deltas, quality deltas, cost
// differences, promotion suitability, and downstream impact. Every answer
// reuses existing authoritative derivations (diff, reverse provenance,
// profile, quality, impact, cost estimation, assessment, promotion planning)
// and reports explicit bounds, gaps, and fail-closed availability.

import (
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"

	"sandman/client"
	"sandman/internal/promotion"
	"sandman/internal/provenance"
	"sandman/internal/revision"
	"sandman/internal/store"
)

const (
	comparisonSchemaScope              = revision.SchemaScope
	comparisonQualityEvaluationsLimit  = datasetQualityDefaultEvaluationsLimit
	comparisonBranchScopedConsumerNote = revision.BranchScopedConsumerNote
)

type revisionComparisonParams struct {
	repo        string
	ref         string
	base        string
	destination string
	jobsLimit   int
	maxFiles    int
	maxRows     int
	maxBytes    int
	assumptions client.CostAssumptions
}

func (d *daemon) registerRevisionCompareRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/datasets/compare", d.instrument("datasets.compare", hErr(d.revisionCompareH)))
}

func (d *daemon) revisionCompareH(w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()
	repo := strings.TrimSpace(q.Get("repo"))
	ref := strings.TrimSpace(q.Get("ref"))
	if repo == "" || ref == "" {
		return fmt.Errorf("repo and ref are required")
	}
	jobsLimit, err := datasetQueryLimit(q, "jobsLimit", datasetDefaultJobsLimit, datasetMaxJobsLimit)
	if err != nil {
		return err
	}
	maxFiles, err := datasetQueryLimit(q, "maxFiles", profileDefaultMaxFiles, profileMaxMaxFiles)
	if err != nil {
		return err
	}
	maxRows, err := datasetQueryLimit(q, "maxRows", profileDefaultMaxRows, profileMaxMaxRows)
	if err != nil {
		return err
	}
	maxBytes, err := datasetQueryLimit(q, "maxBytes", profileDefaultMaxBytes, profileMaxMaxBytes)
	if err != nil {
		return err
	}
	in, err := parseCostAssumptionsQuery(q)
	if err != nil {
		return err
	}
	assumptions, err := client.ResolveCostAssumptions(in)
	if err != nil {
		return err
	}
	out, err := d.revisionCompare(revisionComparisonParams{
		repo:        repo,
		ref:         ref,
		base:        strings.TrimSpace(q.Get("base")),
		destination: strings.TrimSpace(q.Get("destination")),
		jobsLimit:   jobsLimit,
		maxFiles:    maxFiles,
		maxRows:     maxRows,
		maxBytes:    maxBytes,
		assumptions: assumptions,
	})
	if err != nil {
		return err
	}
	writeJSON(w, out)
	return nil
}

func (d *daemon) revisionCompare(p revisionComparisonParams) (client.RevisionComparison, error) {
	pair, err := revision.ResolvePair(&revisionComparisonResolver{d: d}, p.repo, p.ref, p.base)
	if err != nil {
		return client.RevisionComparison{}, err
	}
	head := datasetResolvedRevision{Ref: pair.Head.Ref, Rec: pair.Head.Rec}
	baseSource := pair.BaseSource
	var baseResolved *datasetResolvedRevision
	if pair.Base != nil {
		baseResolved = &datasetResolvedRevision{Ref: pair.Base.Ref, Rec: pair.Base.Rec}
	}

	headSide := d.loadComparisonSide(head)
	var baseSide *revisionComparisonSide
	if baseResolved != nil {
		baseSide = d.loadComparisonSide(*baseResolved)
	}

	var destPlan *client.RevisionComparisonDestinationPlan
	if p.destination != "" {
		destPlan, err = d.comparisonDestinationPlan(head.Ref, p.destination)
		if err != nil {
			return client.RevisionComparison{}, err
		}
	}

	out := client.RevisionComparison{
		SchemaVersion: client.RevisionComparisonSchemaVersion,
		Head:          head.Ref,
		BaseSource:    baseSource,
		Bounds: client.RevisionComparisonBounds{
			JobsLimit: p.jobsLimit,
			MaxFiles:  p.maxFiles,
			MaxRows:   p.maxRows,
			MaxBytes:  p.maxBytes,
		},
		Assessment: client.RevisionComparisonAssessment{
			Base: comparisonAssessmentSide(baseSide),
			Head: comparisonAssessmentSide(headSide),
		},
		Gaps: []client.DatasetGap{},
	}
	if baseSide != nil {
		baseCopy := baseSide.Resolved.Ref
		out.Base = &baseCopy
	}
	out.Answers = client.RevisionComparisonAnswers{
		WhatChanged: d.buildComparisonWhatChanged(headSide, baseSide, p),
		Inputs:      d.buildComparisonInputs(headSide, baseSide, p),
		Pipeline:    d.buildComparisonPipeline(headSide, baseSide, p),
		Schema:      d.buildComparisonSchema(headSide, baseSide, p),
		Quality:     d.buildComparisonQuality(headSide, baseSide, p),
		Cost:        d.buildComparisonCost(headSide, baseSide, p),
		Promotion:   d.buildComparisonPromotion(headSide, baseSide, destPlan, p),
		Downstream:  d.buildComparisonDownstream(headSide, baseSide, destPlan, p),
	}
	return finalizeRevisionComparison(out), nil
}

func comparisonAssessmentSide(side *revisionComparisonSide) *client.AssessmentSummary {
	if side == nil {
		return nil
	}
	return side.Assessment
}

func finalizeRevisionComparison(out client.RevisionComparison) client.RevisionComparison {
	var gaps []client.DatasetGap
	truncated := false
	collect := func(ans client.RevisionComparisonAnswer) {
		if ans.Truncated {
			truncated = true
		}
		gaps = append(gaps, ans.Gaps...)
	}
	collect(out.Answers.WhatChanged.RevisionComparisonAnswer)
	collect(out.Answers.Inputs.RevisionComparisonAnswer)
	collect(out.Answers.Pipeline.RevisionComparisonAnswer)
	collect(out.Answers.Schema.RevisionComparisonAnswer)
	collect(out.Answers.Quality.RevisionComparisonAnswer)
	collect(out.Answers.Cost.RevisionComparisonAnswer)
	collect(out.Answers.Promotion.RevisionComparisonAnswer)
	collect(out.Answers.Downstream.RevisionComparisonAnswer)
	out.Gaps = revision.NormalizeGaps(gaps)
	out.Truncated = truncated
	out.Complete = len(out.Gaps) == 0 && !out.Truncated
	return out
}

// ---- revision resolution and side-loading adapters ----

type revisionComparisonResolver struct{ d *daemon }

func (r *revisionComparisonResolver) ResolveRevision(repo, ref string) (revision.ResolvedRevision, error) {
	res, err := r.d.resolveDatasetRevision(repo, ref)
	if err != nil {
		return revision.ResolvedRevision{}, err
	}
	return revision.ResolvedRevision{Ref: res.Ref, Rec: res.Rec}, nil
}

func (r *revisionComparisonResolver) ResolveBase(head revision.ResolvedRevision, baseRaw string) (revision.BaseResolution, error) {
	ref, hasBase, source, _, err := r.d.datasetResolveBase(datasetResolvedRevision{Ref: head.Ref, Rec: head.Rec}, baseRaw)
	if err != nil {
		return revision.BaseResolution{}, err
	}
	return revision.BaseResolution{Ref: ref, HasBase: hasBase, Source: source}, nil
}

func (r *revisionComparisonResolver) LoadCommit(repo, commit string) (*store.CommitRec, error) {
	rec, err := r.d.store.LoadCommit(repo, commit)
	if err != nil {
		return nil, internal("base commit %q could not be read: %v", commit, err)
	}
	return rec, nil
}

type revisionComparisonSource struct {
	d    *daemon
	jobs map[string]*jobRec
}

func (s *revisionComparisonSource) Provenance(repo, commit string) (provenance.RevisionProvenance, error) {
	return s.d.lookupProvenanceReadOnly(repo, commit)
}

func (s *revisionComparisonSource) JobRecord(jobID string) (*revision.JobRecord, error) {
	rec, err := s.d.loadJobRec(jobID)
	if err != nil {
		return nil, err
	}
	s.jobs[jobID] = rec
	return &revision.JobRecord{
		ID:             rec.ID,
		Pipeline:       rec.Pipeline,
		State:          rec.State,
		OutputCommit:   rec.OutputCommit,
		Version:        rec.Version,
		SpecCommit:     rec.SpecCommit,
		Worker:         rec.Worker,
		WorkerKind:     rec.WorkerKind,
		WorkerLabels:   rec.WorkerLabels,
		Manifest:       rec.Manifest,
		AssessmentID:   rec.AssessmentID,
		AssessmentHash: rec.AssessmentHash,
		Usage:          rec.Usage,
	}, nil
}

func (s *revisionComparisonSource) cachedJob(jobID string) *jobRec {
	if rec := s.jobs[jobID]; rec != nil {
		return rec
	}
	rec, err := s.d.loadJobRec(jobID)
	if err != nil {
		return nil
	}
	s.jobs[jobID] = rec
	return rec
}

func (s *revisionComparisonSource) JobAssessment(jobID string) *client.AssessmentSummary {
	rec := s.cachedJob(jobID)
	if rec == nil {
		return nil
	}
	return s.d.assessmentSummaryForJobRec(rec)
}

func (s *revisionComparisonSource) PersistedAssessment(jobID, commit string) *client.AssessmentSummary {
	acq := s.d.acquireRevisionAssessment(producerAssessmentSubject{JobID: jobID, OutputCommit: commit})
	if acq.Status == revisionAssessmentLoaded {
		return assessmentSummaryFromDocument(acq.Assessment, client.AssessmentOriginPersisted, true)
	}
	return nil
}

func (s *revisionComparisonSource) Disposition(rec *store.CommitRec) *client.DispositionSummary {
	return s.d.dispositionSummaryForCommitRec(rec)
}

func (s *revisionComparisonSource) NoProducerAssessment(rec *store.CommitRec, commit string, disp *client.DispositionSummary) *client.AssessmentSummary {
	return s.d.assessmentSummaryNoProducerJob(rec, commit, disp)
}

type revisionComparisonCommitChecker struct{ d *daemon }

func (c revisionComparisonCommitChecker) CommitExists(commitID string) bool {
	_, err := c.d.store.LoadCommitByID(commitID)
	return err == nil
}

type revisionComparisonSide = revision.Side

func (d *daemon) loadComparisonSide(resolved datasetResolvedRevision) *revisionComparisonSide {
	src := &revisionComparisonSource{d: d, jobs: map[string]*jobRec{}}
	return revision.LoadSide(src, revision.ResolvedRevision{Ref: resolved.Ref, Rec: resolved.Rec})
}

func comparisonDatasetResolved(r revision.ResolvedRevision) datasetResolvedRevision {
	return datasetResolvedRevision{Ref: r.Ref, Rec: r.Rec}
}

func (d *daemon) buildComparisonInputs(head, base *revisionComparisonSide, p revisionComparisonParams) client.RevisionComparisonInputs {
	return revision.BuildInputs(head, base, p.jobsLimit, revisionComparisonCommitChecker{d: d})
}

func (d *daemon) buildComparisonPipeline(head, base *revisionComparisonSide, p revisionComparisonParams) client.RevisionComparisonPipeline {
	return revision.BuildPipeline(head, base, p.jobsLimit)
}

type revisionComparisonProfiler struct{ d *daemon }

func (p revisionComparisonProfiler) SchemaProfile(resolved revision.ResolvedRevision, maxFiles, maxRows, maxBytes int) revision.SchemaProfile {
	prof := p.d.comparisonProfile(comparisonDatasetResolved(resolved), maxFiles, maxRows, maxBytes)
	return revision.SchemaProfile{
		Side:         prof.side,
		Profiles:     prof.profiles,
		TabularPaths: prof.tabularPaths,
		Gaps:         prof.gaps,
		Truncated:    prof.truncated,
		ViewOK:       prof.viewOK,
	}
}

type revisionComparisonQualitySource struct{ d *daemon }

func (s revisionComparisonQualitySource) Quality(resolved revision.ResolvedRevision, jobsLimit, evaluationsLimit int) (client.DatasetQuality, []client.DatasetGap, bool) {
	doc, _, err := s.d.datasetQualityForResolved(comparisonDatasetResolved(resolved), jobsLimit, evaluationsLimit)
	if err != nil {
		gap := client.DatasetGap{
			Code: "quality_unavailable", Subject: resolved.Ref.Commit,
			Message: fmt.Sprintf("quality evidence is unavailable: %v", err),
		}
		return client.DatasetQuality{}, []client.DatasetGap{gap}, false
	}
	if doc.ProducerJobs == nil {
		doc.ProducerJobs = []client.DatasetQualityProducerJob{}
	}
	if doc.ContractBindings == nil {
		doc.ContractBindings = []client.DatasetQualityContractBinding{}
	}
	if doc.ContractEvaluations == nil {
		doc.ContractEvaluations = []client.DatasetQualityContractEvaluation{}
	}
	if doc.Gaps == nil {
		doc.Gaps = []client.DatasetGap{}
	}
	return doc, append([]client.DatasetGap{}, doc.Gaps...), true
}

type revisionComparisonCostPort struct{ d *daemon }

func (p revisionComparisonCostPort) UnavailableBreakdown(reason string) client.CostBreakdown {
	return costUnavailableBreakdown(reason)
}

func (p revisionComparisonCostPort) Item(assumptions client.CostAssumptions, meta client.CostEstimateItem, usage *client.JobUsage, missingReason string) client.CostEstimateItem {
	return costItemFromJobUsage(assumptions, meta, usage, missingReason)
}

func (p revisionComparisonCostPort) AddMeasuredUsage(dst *client.CostMeasuredUsage, src client.CostMeasuredUsage) {
	addCostMeasuredUsage(dst, src)
}

func (p revisionComparisonCostPort) Notes() []string {
	return costEstimateNotes()
}

type revisionComparisonImpactSource struct{ d *daemon }

func (s revisionComparisonImpactSource) Impact(resolved revision.ResolvedRevision, jobsLimit int) (client.DatasetImpact, error) {
	return s.d.datasetImpactForResolved(comparisonDatasetResolved(resolved), jobsLimit)
}

func (s revisionComparisonImpactSource) EffectiveBranch(branch string) string {
	return datasetEffectiveBranch(branch)
}

func (d *daemon) buildComparisonSchema(head, base *revisionComparisonSide, p revisionComparisonParams) client.RevisionComparisonSchema {
	return revision.BuildSchema(head, base, revisionComparisonProfiler{d: d}, p.maxFiles, p.maxRows, p.maxBytes)
}

func (d *daemon) buildComparisonQuality(head, base *revisionComparisonSide, p revisionComparisonParams) client.RevisionComparisonQuality {
	return revision.BuildQuality(head, base, p.jobsLimit, comparisonQualityEvaluationsLimit, revisionComparisonQualitySource{d: d})
}

func (d *daemon) buildComparisonCost(head, base *revisionComparisonSide, p revisionComparisonParams) client.RevisionComparisonCost {
	return revision.BuildCost(head, base, p.assumptions, revisionComparisonCostPort{d: d})
}

func (d *daemon) buildComparisonPromotion(head, base *revisionComparisonSide, dest *client.RevisionComparisonDestinationPlan, p revisionComparisonParams) client.RevisionComparisonPromotion {
	return revision.BuildPromotion(head, base, dest)
}

func (d *daemon) buildComparisonDownstream(head, base *revisionComparisonSide, dest *client.RevisionComparisonDestinationPlan, p revisionComparisonParams) client.RevisionComparisonDownstream {
	return revision.BuildDownstream(head, base, dest, p.jobsLimit, revisionComparisonImpactSource{d: d})
}

// ---- Q1 whatChanged ----

func (d *daemon) buildComparisonWhatChanged(head, base *revisionComparisonSide, p revisionComparisonParams) client.RevisionComparisonWhatChanged {
	out := client.RevisionComparisonWhatChanged{
		RenameDetection: "none",
	}
	if base == nil {
		out.Status = client.RevisionComparisonStatusNotApplicable
		revision.AppendReason(&out.RevisionComparisonAnswer, "no_base", "no base revision was resolved")
		revision.FinalizeAnswer(&out.RevisionComparisonAnswer)
		return out
	}
	diffTarget := url.Values{}
	diffTarget.Set("fromRepo", head.Resolved.Ref.Repo)
	diffTarget.Set("fromRef", base.Resolved.Ref.Commit)
	diffTarget.Set("toRepo", head.Resolved.Ref.Repo)
	diffTarget.Set("toRef", head.Resolved.Ref.Commit)
	out.Evidence = append(out.Evidence,
		revision.Evidence("diff", base.Resolved.Ref.Commit+".."+head.Resolved.Ref.Commit, "/api/v1/datasets/diff", diffTarget))
	changedTarget := url.Values{}
	changedTarget.Set("repo", head.Resolved.Ref.Repo)
	changedTarget.Set("ref", head.Resolved.Ref.Commit)
	changedTarget.Set("base", base.Resolved.Ref.Commit)
	out.Evidence = append(out.Evidence,
		revision.Evidence("changed-files", head.Resolved.Ref.Commit, "/api/v1/datasets/changed-files", changedTarget))

	diff, err := d.datasetDiff(head.Resolved.Ref.Repo, base.Resolved.Ref.Commit, head.Resolved.Ref.Repo, head.Resolved.Ref.Commit, 1, 0)
	if err != nil {
		out.Status = client.RevisionComparisonStatusUnknown
		out.Gaps = append(out.Gaps, client.DatasetGap{
			Code: "view_unavailable", Subject: head.Resolved.Ref.Commit,
			Message: fmt.Sprintf("revision diff could not be resolved: %v", err),
		})
		revision.AppendReason(&out.RevisionComparisonAnswer, "diff_unavailable", "revision file diff evidence is unavailable")
		revision.FinalizeAnswer(&out.RevisionComparisonAnswer)
		return out
	}
	out.Summary = diff.Summary
	if diff.Summary.TotalChanges > 0 {
		out.Status = client.RevisionComparisonStatusChanged
	} else {
		out.Status = client.RevisionComparisonStatusUnchanged
	}
	revision.FinalizeAnswer(&out.RevisionComparisonAnswer)
	return out
}

// ---- Q4 schema ----

type comparisonProfileResult struct {
	side         client.RevisionComparisonSchemaSide
	profiles     map[string][]client.DatasetProfileColumn
	tabularPaths []string
	gaps         []client.DatasetGap
	truncated    bool
	viewOK       bool
}

func (d *daemon) comparisonProfile(resolved datasetResolvedRevision, maxFiles, maxRows, maxBytes int) comparisonProfileResult {
	out := comparisonProfileResult{
		side: client.RevisionComparisonSchemaSide{
			Formats: []client.DatasetProfileFormat{},
			Limits: client.DatasetProfileLimits{
				MaxFiles: maxFiles, MaxRows: maxRows, MaxBytes: maxBytes,
			},
		},
		profiles:     map[string][]client.DatasetProfileColumn{},
		tabularPaths: []string{},
		gaps:         []client.DatasetGap{},
	}
	view, err := d.store.ResolveViewByID(resolved.Ref.Commit)
	if err != nil {
		out.gaps = append(out.gaps, client.DatasetGap{
			Code: "view_unavailable", Subject: resolved.Ref.Commit,
			Message: fmt.Sprintf("resolved file view could not be read: %v", err),
		})
		return out
	}
	out.viewOK = true
	paths := make([]string, 0, len(view))
	for p := range view {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	formats := map[string]*client.DatasetProfileFormat{}
	for _, p := range paths {
		entry := view[p]
		size := entry.Size()
		out.side.Summary.TotalFiles++
		out.side.Summary.TotalBytes += size
		format := profileFileFormat(p)
		fm := formats[format]
		if fm == nil {
			fm = &client.DatasetProfileFormat{Format: format}
			formats[format] = fm
		}
		fm.Files++
		fm.Bytes += size
		if datasetProfileTabularExt(p) != "" {
			out.side.Summary.TabularFiles++
			out.tabularPaths = append(out.tabularPaths, p)
		}
	}
	formatNames := make([]string, 0, len(formats))
	for name := range formats {
		formatNames = append(formatNames, name)
	}
	sort.Strings(formatNames)
	for _, name := range formatNames {
		out.side.Formats = append(out.side.Formats, *formats[name])
	}

	budget := &profileBudget{}
	addGap := func(code, subject, message string) {
		out.gaps = append(out.gaps, client.DatasetGap{Code: code, Subject: subject, Message: message})
	}
	for _, p := range out.tabularPaths {
		ext := datasetProfileTabularExt(p)
		if ext == "" {
			continue
		}
		if out.side.Summary.FilesProfiled >= maxFiles {
			out.truncated = true
			addGap("budget_files", p, fmt.Sprintf("tabular profiling stopped after maxFiles=%d", maxFiles))
			break
		}
		remaining := budget.remaining(maxBytes)
		if remaining <= 0 {
			out.truncated = true
			addGap("budget_bytes", p, fmt.Sprintf("profiling stopped after maxBytes=%d", maxBytes))
			break
		}
		out.side.Summary.FilesProfiled++
		entry := view[p]
		size := entry.Size()
		hash := profileEntryHash(entry, d.store)
		if hash == "" {
			addGap("file_unreadable", p, "file content is unreadable")
			continue
		}
		limit := remaining
		if size > 0 && size < uint64(limit) {
			limit = int(size)
		}
		data, rerr := readPreviewBytes(d.store.ObjectPath(hash), int64(limit))
		if rerr != nil {
			addGap("file_unreadable", p, "file content is unreadable")
			continue
		}
		budget.bytesRead += len(data)
		table, gaps, truncated := profileTabularData(p, ext, size, data, maxRows)
		out.profiles[p] = table.Columns
		for _, g := range gaps {
			addGap(g.Code, g.Subject, g.Message)
		}
		if truncated {
			out.truncated = true
		}
	}
	out.side.Summary.BytesRead = budget.bytesRead
	return out
}

func comparisonPromotionAPIErr(apiErr *promotionAPIError) error {
	if apiErr == nil {
		return nil
	}
	status := apiErr.status
	if status == 0 {
		status = http.StatusBadRequest
	}
	return &apiStatusError{status: status, code: apiErr.code, msg: apiErr.message}
}

func (d *daemon) comparisonDestinationPlan(headRef client.DatasetRevisionRef, rawDestination string) (*client.RevisionComparisonDestinationPlan, error) {
	destRef, err := promotion.ParseDestinationRef(rawDestination)
	if err != nil {
		return nil, fmt.Errorf("invalid destination: %w", err)
	}
	destRepo, _, _, _, _, apiErr := d.resolvePromotionDestination(destRef, headRef.Repo)
	if apiErr != nil {
		return nil, comparisonPromotionAPIErr(apiErr)
	}
	policyRes, policyErr := d.resolvePromotionEnvironmentPolicy(destRepo, "", false, false)
	if policyErr != nil {
		return nil, comparisonPromotionAPIErr(policyErr)
	}
	srcRaw := headRef.Repo + "@" + headRef.Commit
	srcRef := promotion.SourceRef{
		Raw:            srcRaw,
		Repo:           headRef.Repo,
		Ref:            headRef.Commit,
		ExplicitCommit: true,
	}
	req := client.PromotionPlanRequest{
		Source:       srcRaw,
		Destination:  rawDestination,
		MaxDiffFiles: promotion.DefaultMaxDiffFiles,
	}
	plan, planErr := d.buildPromotionPlan(req, srcRef, destRef, policyRes)
	if planErr != nil {
		return nil, comparisonPromotionAPIErr(planErr)
	}
	out := &client.RevisionComparisonDestinationPlan{
		Ref:                     plan.Destination.Ref,
		Repo:                    plan.Destination.Repo,
		Branch:                  plan.Destination.Branch,
		DestinationPolicySource: policyRes.PolicySource,
		ValidationPolicy:        plan.ValidationPolicy,
		AllowEmpty:              plan.AllowEmpty,
		ExpectedDestinationHead: plan.ExpectedDestinationHead,
		ResultRevision:          plan.ResultRevision,
		RollbackRevision:        plan.RollbackRevision,
		NoChanges:               plan.NoChanges,
		PlanHash:                plan.PlanHash,
		Applyable:               plan.Applyable,
		Blocking:                append([]client.PromotionBlocking{}, plan.Blocking...),
		Warnings:                append([]string{}, plan.Warnings...),
		Validation:              plan.Validation,
		Delivery:                plan.Delivery,
		DownstreamSummary:       plan.DownstreamSummary,
	}
	if out.Blocking == nil {
		out.Blocking = []client.PromotionBlocking{}
	}
	if out.Warnings == nil {
		out.Warnings = []string{}
	}
	if out.Validation.Checks == nil {
		out.Validation.Checks = []client.PromotionCheck{}
	}
	return out, nil
}
