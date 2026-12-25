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
	// recordDiff optionally requests the additive bounded keyed CSV record
	// comparison for one explicit path/key; nil leaves the document unchanged.
	recordDiff *revision.RecordDiffRequest
	// resolved pins an already resolved head/base pair. When set, the
	// comparison uses it directly and never re-resolves requested refs.
	resolved *revision.ResolvedPair
	// resolvedDestination shares one caller-owned destination resolution so
	// the comparison consumes it without planning the destination again.
	resolvedDestination *revision.DestinationResolution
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
	recordReq, recordRequested, err := parseRecordDiffQuery(q)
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
		recordDiff:  recordDiffRequestPtr(recordRequested, recordReq),
	})
	if err != nil {
		return err
	}
	writeJSON(w, out)
	return nil
}

func (d *daemon) revisionCompare(p revisionComparisonParams) (client.RevisionComparison, error) {
	params := revision.CompareParams{
		Repo:                    p.repo,
		Ref:                     p.ref,
		Base:                    p.base,
		Destination:             p.destination,
		JobsLimit:               p.jobsLimit,
		MaxFiles:                p.maxFiles,
		MaxRows:                 p.maxRows,
		MaxBytes:                p.maxBytes,
		QualityEvaluationsLimit: comparisonQualityEvaluationsLimit,
		Assumptions:             p.assumptions,
		RecordDiff:              p.recordDiff,
		ResolvedDestination:     p.resolvedDestination,
	}
	ports := revision.ComparePorts{
		Resolver:    &revisionComparisonResolver{d: d},
		Sources:     revisionComparisonSourceFactory{d: d},
		Diff:        revisionComparisonDiffSource{d: d},
		Commits:     revisionComparisonCommitChecker{d: d},
		Profile:     revisionComparisonProfiler{d: d},
		Quality:     revisionComparisonQualitySource{d: d},
		Cost:        revisionComparisonCostPort{d: d},
		Impact:      revisionComparisonImpactSource{d: d},
		Destination: revisionComparisonDestinationPlanner{d: d},
		RecordDiff:  revisionComparisonRecordSource{d: d},
	}
	if p.resolved != nil {
		return revision.CompareResolved(params, *p.resolved, ports)
	}
	return revision.Compare(params, ports)
}

func recordDiffRequestPtr(requested bool, req revision.RecordDiffRequest) *revision.RecordDiffRequest {
	if !requested {
		return nil
	}
	out := req
	return &out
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

type revisionComparisonSourceFactory struct{ d *daemon }

func (f revisionComparisonSourceFactory) NewSource() revision.Source {
	return &revisionComparisonSource{d: f.d, jobs: map[string]*jobRec{}}
}

type revisionComparisonDiffSource struct{ d *daemon }

func (s revisionComparisonDiffSource) Diff(fromRepo, fromRef, toRepo, toRef string) (client.DatasetDiff, error) {
	return s.d.datasetDiff(fromRepo, fromRef, toRepo, toRef, 1, 0)
}

type revisionComparisonDestinationPlanner struct{ d *daemon }

func (p revisionComparisonDestinationPlanner) DestinationPlan(headRef client.DatasetRevisionRef, rawDestination string) (*client.RevisionComparisonDestinationPlan, error) {
	return p.d.comparisonDestinationPlan(headRef, rawDestination)
}

func comparisonDatasetResolved(r revision.ResolvedRevision) datasetResolvedRevision {
	return datasetResolvedRevision{Ref: r.Ref, Rec: r.Rec}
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
	d.callJourneyDestinationPlanHook()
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
