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
	"strings"

	"sandman/client"
	"sandman/internal/dataset"
	"sandman/internal/promotion"
	"sandman/internal/provenance"
	"sandman/internal/report"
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
	jobsLimit, err := dataset.QueryLimit(q, "jobsLimit", datasetDefaultJobsLimit, datasetMaxJobsLimit)
	if err != nil {
		return err
	}
	maxFiles, err := dataset.QueryLimit(q, "maxFiles", dataset.DefaultProfileFiles, dataset.MaxProfileFiles)
	if err != nil {
		return err
	}
	maxRows, err := dataset.QueryLimit(q, "maxRows", dataset.DefaultProfileRows, dataset.MaxProfileRows)
	if err != nil {
		return err
	}
	maxBytes, err := dataset.QueryLimit(q, "maxBytes", dataset.DefaultProfileBytes, dataset.MaxProfileBytes)
	if err != nil {
		return err
	}
	recordReq, recordRequested, err := dataset.ParseRecordDiffQuery(q)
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
		Diff:        d.datasets(),
		Commits:     revisionComparisonCommitChecker{d: d},
		Profile:     d.datasets(),
		Quality:     revisionComparisonQualitySource{d: d},
		Cost:        revisionComparisonCostPort{d: d},
		Impact:      revisionComparisonImpactSource{d: d},
		Destination: revisionComparisonDestinationPlanner{d: d},
		RecordDiff:  d.datasets(),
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
	return r.d.datasets().ResolveRevision(repo, ref)
}

func (r *revisionComparisonResolver) ResolveBase(head revision.ResolvedRevision, baseRaw string) (revision.BaseResolution, error) {
	ref, hasBase, source, _, err := r.d.datasetResolveBase(head, baseRaw)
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

type revisionComparisonDestinationPlanner struct{ d *daemon }

func (p revisionComparisonDestinationPlanner) DestinationPlan(headRef client.DatasetRevisionRef, rawDestination string) (*client.RevisionComparisonDestinationPlan, error) {
	return p.d.comparisonDestinationPlan(headRef, rawDestination)
}

type revisionComparisonQualitySource struct{ d *daemon }

func (s revisionComparisonQualitySource) Quality(resolved revision.ResolvedRevision, jobsLimit, evaluationsLimit int) (client.DatasetQuality, []client.DatasetGap, bool) {
	doc, _, err := s.d.datasetQualityForResolved(resolved, jobsLimit, evaluationsLimit)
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
	return report.UnavailableBreakdown(reason)
}

func (p revisionComparisonCostPort) Item(assumptions client.CostAssumptions, meta client.CostEstimateItem, usage *client.JobUsage, missingReason string) client.CostEstimateItem {
	return report.CostItem(assumptions, meta, usage, missingReason)
}

func (p revisionComparisonCostPort) AddMeasuredUsage(dst *client.CostMeasuredUsage, src client.CostMeasuredUsage) {
	report.AddMeasuredUsage(dst, src)
}

func (p revisionComparisonCostPort) Notes() []string {
	return report.CostNotes()
}

type revisionComparisonImpactSource struct{ d *daemon }

func (s revisionComparisonImpactSource) Impact(resolved revision.ResolvedRevision, jobsLimit int) (client.DatasetImpact, error) {
	return s.d.datasetImpactForResolved(resolved, jobsLimit)
}

func (s revisionComparisonImpactSource) EffectiveBranch(branch string) string {
	return dataset.EffectiveBranch(branch)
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
	dest, errDest := d.promotionEvidence().ResolveDestination(destRef, headRef.Repo)
	if errDest != nil {
		return nil, comparisonPromotionAPIErr(promotionEvidenceError(errDest))
	}
	destRepo := dest.Repo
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
