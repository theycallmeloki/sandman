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
	"strconv"
	"strings"

	"sandman/client"
	"sandman/internal/assessment"
	"sandman/internal/promotion"
	"sandman/internal/provenance"
)

const (
	comparisonSchemaScope                = "csv_tsv_only"
	comparisonQualityEvaluationsLimit    = datasetQualityDefaultEvaluationsLimit
	comparisonBranchScopedConsumerNote   = "consumer matching is repository+branch scoped; identical pipeline sets on the same branch can still consume different revision commits"
	comparisonDestinationApplyableReason = "destination promotion plan is applyable"
	comparisonDestinationBlockedReason   = "destination promotion plan is not applyable"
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
	head, err := d.resolveDatasetRevision(p.repo, p.ref)
	if err != nil {
		return client.RevisionComparison{}, err
	}
	baseRef, hasBase, baseSource, _, err := d.datasetResolveBase(head, p.base)
	if err != nil {
		return client.RevisionComparison{}, err
	}
	var baseResolved *datasetResolvedRevision
	if hasBase {
		rec, lerr := d.store.LoadCommit(head.Ref.Repo, baseRef.Commit)
		if lerr != nil {
			return client.RevisionComparison{}, internal("base commit %q could not be read: %v", baseRef.Commit, lerr)
		}
		br := datasetResolvedRevision{Ref: baseRef, Rec: rec}
		baseResolved = &br
	} else {
		baseSource = "none"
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
		baseCopy := baseSide.resolved.Ref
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
	return side.assessment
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
	out.Gaps = datasetPageNormalizeGaps(gaps)
	out.Truncated = truncated
	out.Complete = len(out.Gaps) == 0 && !out.Truncated
	return out
}

// ---- shared normalization and evidence helpers ----

func comparisonNormalizeReasons(in []client.RevisionComparisonReason) []client.RevisionComparisonReason {
	seen := map[string]bool{}
	out := make([]client.RevisionComparisonReason, 0, len(in))
	for _, r := range in {
		if r.Code == "" && r.Message == "" {
			continue
		}
		key := r.Code + "\x00" + r.Message
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Code != out[j].Code {
			return out[i].Code < out[j].Code
		}
		return out[i].Message < out[j].Message
	})
	return out
}

func comparisonNormalizeEvidence(in []client.RevisionComparisonEvidence) []client.RevisionComparisonEvidence {
	seen := map[string]bool{}
	out := make([]client.RevisionComparisonEvidence, 0, len(in))
	for _, e := range in {
		if e.Kind == "" || e.Target == "" {
			continue
		}
		key := e.Kind + "\x00" + e.ID + "\x00" + e.Target
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, e)
	}
	sort.Slice(out, func(i, j int) bool {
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

func comparisonEvidence(kind, id, path string, values url.Values) client.RevisionComparisonEvidence {
	target := path
	if len(values) > 0 {
		target += "?" + values.Encode()
	}
	return client.RevisionComparisonEvidence{Kind: kind, ID: id, Target: target}
}

func comparisonAppendReason(ans *client.RevisionComparisonAnswer, code, message string) {
	ans.Reasons = append(ans.Reasons, client.RevisionComparisonReason{Code: code, Message: message})
}

func comparisonFinalizeAnswer(ans *client.RevisionComparisonAnswer) {
	ans.Reasons = comparisonNormalizeReasons(ans.Reasons)
	ans.Evidence = comparisonNormalizeEvidence(ans.Evidence)
	ans.Gaps = datasetPageNormalizeGaps(ans.Gaps)
	ans.Complete = len(ans.Gaps) == 0 && !ans.Truncated
}

func comparisonGapPresent(gaps []client.DatasetGap, code string) bool {
	for _, g := range gaps {
		if g.Code == code {
			return true
		}
	}
	return false
}

func comparisonIntsEqual(a, b []int) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func comparisonSortedSet(items []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(items))
	for _, s := range items {
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	sort.Strings(out)
	return out
}

func comparisonSetDifference(left, right []string) []string {
	rightSet := map[string]bool{}
	for _, s := range right {
		rightSet[s] = true
	}
	out := []string{}
	for _, s := range comparisonSortedSet(left) {
		if !rightSet[s] {
			out = append(out, s)
		}
	}
	return out
}

func comparisonSetIntersection(left, right []string) []string {
	rightSet := map[string]bool{}
	for _, s := range right {
		rightSet[s] = true
	}
	out := []string{}
	for _, s := range comparisonSortedSet(left) {
		if rightSet[s] {
			out = append(out, s)
		}
	}
	return out
}

// ---- revision side context ----

type revisionComparisonSide struct {
	resolved   datasetResolvedRevision
	prov       provenance.RevisionProvenance
	provOK     bool
	provGaps   []client.DatasetGap
	jobRecs    map[string]*jobRec
	assessment *client.AssessmentSummary
}

func (d *daemon) loadComparisonSide(resolved datasetResolvedRevision) *revisionComparisonSide {
	side := &revisionComparisonSide{resolved: resolved, jobRecs: map[string]*jobRec{}}
	rev, err := d.lookupProvenanceReadOnly(resolved.Ref.Repo, resolved.Ref.Commit)
	if err != nil {
		side.provGaps = []client.DatasetGap{{
			Code:    "provenance_unavailable",
			Subject: resolved.Ref.Commit,
			Message: err.Error(),
		}}
	} else {
		side.provOK = true
		side.prov = rev
		for _, g := range rev.Gaps {
			side.provGaps = append(side.provGaps, client.DatasetGap{Code: g.Code, Subject: g.Subject, Message: g.Message})
		}
		for _, p := range rev.Producers {
			kind := p.Kind
			if kind == "" {
				kind = "job"
			}
			if kind != "job" || p.JobID == "" {
				continue
			}
			rec, lerr := d.loadJobRec(p.JobID)
			if lerr == nil {
				side.jobRecs[p.JobID] = rec
			}
		}
	}
	side.provGaps = datasetPageNormalizeGaps(side.provGaps)
	side.assessment = d.comparisonSideAssessment(side)
	return side
}

func comparisonAssessmentExternal(s *client.AssessmentSummary) bool {
	return s != nil && (s.Origin == client.AssessmentOriginExternal || s.Classification == "external")
}

func normalizeAssessmentSummary(s *client.AssessmentSummary) {
	if s == nil {
		return
	}
	if s.Reasons == nil {
		s.Reasons = []client.AssessmentReason{}
	}
	if s.Warnings == nil {
		s.Warnings = []client.AssessmentWarning{}
	}
}

func comparisonAssessmentFromProvenanceProducer(p provenance.Producer) *client.AssessmentSummary {
	origin := p.Assessment.Origin
	if origin == "" {
		origin = client.AssessmentOriginAbsent
	}
	classification := p.Assessment.Classification
	if classification == "" {
		classification = assessment.ClassificationUnverified
	}
	rulesVersion := p.Assessment.RulesVersion
	if rulesVersion == 0 {
		rulesVersion = assessment.RulesVersion
	}
	reasons := make([]client.AssessmentReason, 0, len(p.Assessment.Reasons))
	for _, r := range p.Assessment.Reasons {
		reasons = append(reasons, client.AssessmentReason{
			Code: r.Code, Blocking: !p.Assessment.ProductionEligible, Message: r.Message,
		})
	}
	if len(reasons) == 0 && !p.Assessment.Available {
		reasons = append(reasons, client.AssessmentReason{
			Code: "assessment_unavailable", Blocking: true, Message: "producer assessment is unavailable",
		})
	}
	return &client.AssessmentSummary{
		Available:          p.Assessment.Available,
		Origin:             origin,
		Persisted:          origin == client.AssessmentOriginPersisted,
		ID:                 p.Assessment.ID,
		AssessmentHash:     p.Assessment.AssessmentHash,
		RulesVersion:       rulesVersion,
		Classification:     classification,
		ProductionEligible: p.Assessment.ProductionEligible,
		Reasons:            reasons,
		Warnings:           []client.AssessmentWarning{},
	}
}

func (d *daemon) comparisonMissingProducerAssessment(jobID, commit string, disp *client.DispositionSummary) *client.AssessmentSummary {
	acq := d.acquireRevisionAssessment(producerAssessmentSubject{JobID: jobID, OutputCommit: commit})
	if acq.Status == revisionAssessmentLoaded {
		return assessmentSummaryFromDocument(acq.Assessment, client.AssessmentOriginPersisted, true)
	}
	code := assessmentSurfaceUnavailable
	message := "producer job record is unavailable"
	if disp != nil {
		if disp.Origin == client.DispositionOriginPersisted && disp.Reason.Code != "" && disp.Reason.Code != "producer_complete" {
			code = disp.Reason.Code
			message = "producer job record is unavailable; durable producer disposition reports " + code
		} else if disp.Origin == client.DispositionOriginPersisted {
			code = dispositionSurfaceRecordDeletedCode
			message = "producer job record is unavailable; durable producer disposition is preserved"
		} else if disp.Reason.Code != "" {
			code = disp.Reason.Code
			message = "producer job record is unavailable; " + disp.Reason.Message
		}
	}
	return assessmentUnavailableSummary(code, message)
}

func (d *daemon) comparisonSideAssessment(side *revisionComparisonSide) *client.AssessmentSummary {
	rec := side.resolved.Rec
	disp := d.dispositionSummaryForCommitRec(rec)
	if !side.provOK {
		s := assessmentUnavailableSummary("provenance_unavailable", "revision provenance is unavailable")
		s.Disposition = disp
		normalizeAssessmentSummary(s)
		return s
	}
	var summaries []*client.AssessmentSummary
	for _, p := range side.prov.Producers {
		kind := p.Kind
		if kind == "" {
			kind = "job"
		}
		if kind != "job" || p.JobID == "" {
			summaries = append(summaries, comparisonAssessmentFromProvenanceProducer(p))
			continue
		}
		if job := side.jobRecs[p.JobID]; job != nil {
			s := d.assessmentSummaryForJobRec(job)
			if s == nil {
				s = assessmentUnavailableSummary(assessmentSurfaceUnavailable,
					"producer job is not terminal; assessment is unavailable")
			}
			summaries = append(summaries, s)
			continue
		}
		summaries = append(summaries, d.comparisonMissingProducerAssessment(p.JobID, side.resolved.Ref.Commit, disp))
	}
	var out *client.AssessmentSummary
	switch {
	case len(summaries) == 0:
		out = d.assessmentSummaryNoProducerJob(rec, side.resolved.Ref.Commit, disp)
	case len(summaries) == 1:
		cp := *summaries[0]
		out = &cp
	default:
		out = aggregateAssessmentSummaries(summaries)
	}
	if disp != nil {
		out.Disposition = disp
	}
	normalizeAssessmentSummary(out)
	return out
}

// ---- Q1 whatChanged ----

func (d *daemon) buildComparisonWhatChanged(head, base *revisionComparisonSide, p revisionComparisonParams) client.RevisionComparisonWhatChanged {
	out := client.RevisionComparisonWhatChanged{
		RenameDetection: "none",
	}
	if base == nil {
		out.Status = client.RevisionComparisonStatusNotApplicable
		comparisonAppendReason(&out.RevisionComparisonAnswer, "no_base", "no base revision was resolved")
		comparisonFinalizeAnswer(&out.RevisionComparisonAnswer)
		return out
	}
	diffTarget := url.Values{}
	diffTarget.Set("fromRepo", head.resolved.Ref.Repo)
	diffTarget.Set("fromRef", base.resolved.Ref.Commit)
	diffTarget.Set("toRepo", head.resolved.Ref.Repo)
	diffTarget.Set("toRef", head.resolved.Ref.Commit)
	out.Evidence = append(out.Evidence,
		comparisonEvidence("diff", base.resolved.Ref.Commit+".."+head.resolved.Ref.Commit, "/api/v1/datasets/diff", diffTarget))
	changedTarget := url.Values{}
	changedTarget.Set("repo", head.resolved.Ref.Repo)
	changedTarget.Set("ref", head.resolved.Ref.Commit)
	changedTarget.Set("base", base.resolved.Ref.Commit)
	out.Evidence = append(out.Evidence,
		comparisonEvidence("changed-files", head.resolved.Ref.Commit, "/api/v1/datasets/changed-files", changedTarget))

	diff, err := d.datasetDiff(head.resolved.Ref.Repo, base.resolved.Ref.Commit, head.resolved.Ref.Repo, head.resolved.Ref.Commit, 1, 0)
	if err != nil {
		out.Status = client.RevisionComparisonStatusUnknown
		out.Gaps = append(out.Gaps, client.DatasetGap{
			Code: "view_unavailable", Subject: head.resolved.Ref.Commit,
			Message: fmt.Sprintf("revision diff could not be resolved: %v", err),
		})
		comparisonAppendReason(&out.RevisionComparisonAnswer, "diff_unavailable", "revision file diff evidence is unavailable")
		comparisonFinalizeAnswer(&out.RevisionComparisonAnswer)
		return out
	}
	out.Summary = diff.Summary
	if diff.Summary.TotalChanges > 0 {
		out.Status = client.RevisionComparisonStatusChanged
	} else {
		out.Status = client.RevisionComparisonStatusUnchanged
	}
	comparisonFinalizeAnswer(&out.RevisionComparisonAnswer)
	return out
}

// ---- Q2 inputs ----

func comparisonCommitmentFromProvenance(c provenance.SourceCommitment) client.RevisionComparisonCommitment {
	path := append([]int{}, c.Path...)
	if path == nil {
		path = []int{}
	}
	return client.RevisionComparisonCommitment{
		Kind:                   c.Kind,
		Path:                   path,
		Key:                    c.Key,
		Name:                   c.Name,
		Repo:                   c.Repo,
		Branch:                 c.Branch,
		Commit:                 c.Commit,
		Connector:              c.Connector,
		Version:                c.Version,
		SpecHash:               c.SpecHash,
		SourceIdentityHash:     c.SourceIdentityHash,
		RunID:                  c.RunID,
		ManifestDigest:         c.ManifestDigest,
		BeforeCheckpointDigest: c.BeforeCheckpointDigest,
		AfterCheckpointDigest:  c.AfterCheckpointDigest,
	}
}

func comparisonCommitmentIdentity(pipeline string, c client.RevisionComparisonCommitment) string {
	kind := c.Kind
	if kind == "" {
		kind = "input"
	}
	pathParts := make([]string, len(c.Path))
	for i, v := range c.Path {
		pathParts[i] = strconv.Itoa(v)
	}
	return strings.Join([]string{
		pipeline, kind, c.Connector, c.Repo, c.Branch, c.Key, c.Name, strings.Join(pathParts, ","),
	}, "\x00")
}

type comparisonCommitmentEntry struct {
	pipeline   string
	commitment client.RevisionComparisonCommitment
}

func comparisonCommitmentMap(side *client.RevisionComparisonInputSide) map[string]comparisonCommitmentEntry {
	out := map[string]comparisonCommitmentEntry{}
	if side == nil {
		return out
	}
	seen := map[string]int{}
	for _, p := range side.Producers {
		for _, c := range p.SourceCommitments {
			ident := comparisonCommitmentIdentity(p.Pipeline, c)
			n := seen[ident]
			seen[ident] = n + 1
			out[ident+"\x00"+strconv.Itoa(n)] = comparisonCommitmentEntry{pipeline: p.Pipeline, commitment: c}
		}
	}
	return out
}

func comparisonCommitmentChangedFields(base, head client.RevisionComparisonCommitment) []string {
	fields := []struct {
		name string
		eq   bool
	}{
		{"kind", base.Kind == head.Kind},
		{"path", comparisonIntsEqual(base.Path, head.Path)},
		{"key", base.Key == head.Key},
		{"name", base.Name == head.Name},
		{"repo", base.Repo == head.Repo},
		{"branch", base.Branch == head.Branch},
		{"commit", base.Commit == head.Commit},
		{"connector", base.Connector == head.Connector},
		{"version", base.Version == head.Version},
		{"specHash", base.SpecHash == head.SpecHash},
		{"sourceIdentityHash", base.SourceIdentityHash == head.SourceIdentityHash},
		{"runId", base.RunID == head.RunID},
		{"manifestDigest", base.ManifestDigest == head.ManifestDigest},
		{"beforeCheckpointDigest", base.BeforeCheckpointDigest == head.BeforeCheckpointDigest},
		{"afterCheckpointDigest", base.AfterCheckpointDigest == head.AfterCheckpointDigest},
	}
	changed := []string{}
	for _, f := range fields {
		if !f.eq {
			changed = append(changed, f.name)
		}
	}
	return changed
}

func (d *daemon) buildComparisonInputs(head, base *revisionComparisonSide, p revisionComparisonParams) client.RevisionComparisonInputs {
	out := client.RevisionComparisonInputs{
		Head:           client.RevisionComparisonInputSide{Producers: []client.RevisionComparisonProducer{}, InputCommits: []string{}},
		Changes:        []client.RevisionComparisonInputChange{},
		ChangedCommits: []client.RevisionComparisonCommitChange{},
		MissingCommits: []string{},
	}
	headSide, headGaps := comparisonInputSideFor(d, head, p.jobsLimit)
	out.Head = headSide
	out.Gaps = append(out.Gaps, headGaps...)
	var baseSide client.RevisionComparisonInputSide
	var baseGaps []client.DatasetGap
	if base != nil {
		baseSide, baseGaps = comparisonInputSideFor(d, base, p.jobsLimit)
		out.Base = &baseSide
		out.Gaps = append(out.Gaps, baseGaps...)
	}
	if comparisonGapPresent(out.Gaps, "producer_jobs_truncated") {
		out.Truncated = true
	}
	missingSet := map[string]bool{}
	for _, g := range out.Gaps {
		if g.Code == "missing_input_commit" && g.Subject != "" {
			missingSet[g.Subject] = true
		}
	}
	for id := range missingSet {
		out.MissingCommits = append(out.MissingCommits, id)
	}
	sort.Strings(out.MissingCommits)

	out.Evidence = append(out.Evidence, comparisonEvidence("provenance", head.resolved.Ref.Commit,
		"/api/v1/repos/"+url.PathEscape(head.resolved.Ref.Repo)+"/commits/"+url.PathEscape(head.resolved.Ref.Commit)+"/provenance", url.Values{}))
	for _, pr := range headSide.Producers {
		if pr.JobID != "" && pr.ManifestAvailable && pr.ManifestID != "" {
			out.Evidence = append(out.Evidence, comparisonEvidence("manifest", pr.JobID,
				"/api/v1/jobs/"+url.PathEscape(pr.JobID)+"/manifest", url.Values{}))
		}
	}
	if base != nil {
		out.Evidence = append(out.Evidence, comparisonEvidence("provenance", base.resolved.Ref.Commit,
			"/api/v1/repos/"+url.PathEscape(base.resolved.Ref.Repo)+"/commits/"+url.PathEscape(base.resolved.Ref.Commit)+"/provenance", url.Values{}))
		for _, pr := range baseSide.Producers {
			if pr.JobID != "" && pr.ManifestAvailable && pr.ManifestID != "" {
				out.Evidence = append(out.Evidence, comparisonEvidence("manifest", pr.JobID,
					"/api/v1/jobs/"+url.PathEscape(pr.JobID)+"/manifest", url.Values{}))
			}
		}
	}

	if base == nil {
		out.Status = client.RevisionComparisonStatusNotApplicable
		comparisonAppendReason(&out.RevisionComparisonAnswer, "no_base", "no base revision was resolved")
		comparisonFinalizeAnswer(&out.RevisionComparisonAnswer)
		return out
	}

	// Producer presence changes (without job identity, so a re-run of the
	// same pipeline does not look like an input change by itself).
	baseProducerKeys := comparisonProducerPresenceSet(baseSide.Producers)
	headProducerKeys := comparisonProducerPresenceSet(headSide.Producers)
	producerChanges := comparisonSetDifference(baseProducerKeys, headProducerKeys)
	producerAdded := comparisonSetDifference(headProducerKeys, baseProducerKeys)
	for _, key := range producerChanges {
		parts := strings.SplitN(key, "\x00", 3)
		out.Changes = append(out.Changes, client.RevisionComparisonInputChange{
			Pipeline: parts[1], Kind: "producer", Path: []int{}, Change: "removed", ChangedFields: []string{},
		})
	}
	for _, key := range producerAdded {
		parts := strings.SplitN(key, "\x00", 3)
		out.Changes = append(out.Changes, client.RevisionComparisonInputChange{
			Pipeline: parts[1], Kind: "producer", Path: []int{}, Change: "added", ChangedFields: []string{},
		})
	}

	baseMap := comparisonCommitmentMap(&baseSide)
	headMap := comparisonCommitmentMap(&headSide)
	keySet := map[string]bool{}
	for k := range baseMap {
		keySet[k] = true
	}
	for k := range headMap {
		keySet[k] = true
	}
	keys := make([]string, 0, len(keySet))
	for k := range keySet {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, key := range keys {
		be, bok := baseMap[key]
		he, hok := headMap[key]
		var change client.RevisionComparisonInputChange
		change.Path = []int{}
		change.ChangedFields = []string{}
		switch {
		case !bok && hok:
			change.Change = "added"
			change.Pipeline = he.pipeline
		case bok && !hok:
			change.Change = "removed"
			change.Pipeline = be.pipeline
		default:
			cf := comparisonCommitmentChangedFields(be.commitment, he.commitment)
			change.Pipeline = he.pipeline
			change.ChangedFields = cf
			if len(cf) == 0 {
				change.Change = "unchanged"
			} else {
				change.Change = "changed"
			}
		}
		pick := he.commitment
		if !hok {
			pick = be.commitment
		}
		change.Kind = pick.Kind
		if change.Kind == "" {
			change.Kind = "input"
		}
		change.Path = append([]int{}, pick.Path...)
		if change.Path == nil {
			change.Path = []int{}
		}
		change.Key = pick.Key
		change.Name = pick.Name
		change.Repo = pick.Repo
		change.Branch = pick.Branch
		change.Connector = pick.Connector
		if bok {
			cp := be.commitment
			cp.Path = append([]int{}, cp.Path...)
			if cp.Path == nil {
				cp.Path = []int{}
			}
			change.Base = &cp
		}
		if hok {
			cp := he.commitment
			cp.Path = append([]int{}, cp.Path...)
			if cp.Path == nil {
				cp.Path = []int{}
			}
			change.Head = &cp
		}
		out.Changes = append(out.Changes, change)
	}
	sort.SliceStable(out.Changes, func(i, j int) bool {
		a, b := out.Changes[i], out.Changes[j]
		if a.Pipeline != b.Pipeline {
			return a.Pipeline < b.Pipeline
		}
		if a.Kind != b.Kind {
			return a.Kind < b.Kind
		}
		if a.Key != b.Key {
			return a.Key < b.Key
		}
		if a.Name != b.Name {
			return a.Name < b.Name
		}
		if a.Repo != b.Repo {
			return a.Repo < b.Repo
		}
		if a.Branch != b.Branch {
			return a.Branch < b.Branch
		}
		return a.Change < b.Change
	})

	baseCommits := map[string]bool{}
	for _, id := range baseSide.InputCommits {
		baseCommits[id] = true
	}
	headCommits := map[string]bool{}
	for _, id := range headSide.InputCommits {
		headCommits[id] = true
	}
	commitSet := map[string]bool{}
	for id := range baseCommits {
		commitSet[id] = true
	}
	for id := range headCommits {
		commitSet[id] = true
	}
	commits := make([]string, 0, len(commitSet))
	for id := range commitSet {
		commits = append(commits, id)
	}
	sort.Strings(commits)
	for _, id := range commits {
		switch {
		case baseCommits[id] && !headCommits[id]:
			out.ChangedCommits = append(out.ChangedCommits, client.RevisionComparisonCommitChange{Commit: id, Change: "removed"})
		case !baseCommits[id] && headCommits[id]:
			out.ChangedCommits = append(out.ChangedCommits, client.RevisionComparisonCommitChange{Commit: id, Change: "added"})
		}
	}

	unresolved := false
	for _, g := range out.Gaps {
		if comparisonInputsCriticalGap(g.Code) {
			unresolved = true
			break
		}
	}
	if unresolved {
		out.Status = client.RevisionComparisonStatusUnknown
		comparisonAppendReason(&out.RevisionComparisonAnswer, "input_evidence_incomplete", "producer or input evidence is unavailable or truncated")
	} else if len(headSide.Producers) == 0 && len(baseSide.Producers) == 0 {
		out.Status = client.RevisionComparisonStatusNotApplicable
		comparisonAppendReason(&out.RevisionComparisonAnswer, "no_producers", "neither revision has recorded producers")
	} else if comparisonInputsChanged(out.Changes, out.ChangedCommits) {
		out.Status = client.RevisionComparisonStatusChanged
	} else {
		out.Status = client.RevisionComparisonStatusUnchanged
	}
	comparisonFinalizeAnswer(&out.RevisionComparisonAnswer)
	return out
}

// comparisonInputSideFor is a small daemon-bound wrapper so the input side
// builder can check missing input commits against the store.
func comparisonInputSideFor(d *daemon, side *revisionComparisonSide, jobsLimit int) (client.RevisionComparisonInputSide, []client.DatasetGap) {
	out := client.RevisionComparisonInputSide{
		Producers:    []client.RevisionComparisonProducer{},
		InputCommits: []string{},
	}
	if side == nil {
		return out, nil
	}
	gaps := append([]client.DatasetGap{}, side.provGaps...)
	if !side.provOK {
		return out, gaps
	}
	producers := side.prov.Producers
	if len(producers) > jobsLimit {
		gaps = append(gaps, client.DatasetGap{
			Code:    "producer_jobs_truncated",
			Subject: side.resolved.Ref.Commit,
			Message: fmt.Sprintf("producer list truncated at %d of %d", jobsLimit, len(producers)),
		})
		producers = producers[:jobsLimit]
	}
	commitSet := map[string]bool{}
	for _, p := range producers {
		origin := p.Kind
		if origin == "" {
			origin = "job"
		}
		commitments := make([]client.RevisionComparisonCommitment, 0, len(p.SourceCommitments))
		for _, c := range p.SourceCommitments {
			cm := comparisonCommitmentFromProvenance(c)
			if cm.Commit != "" {
				commitSet[cm.Commit] = true
			}
			commitments = append(commitments, cm)
		}
		inputCommits := append([]string{}, p.InputCommits...)
		if inputCommits == nil {
			inputCommits = []string{}
		}
		for _, id := range inputCommits {
			if id != "" {
				commitSet[id] = true
			}
		}
		out.Producers = append(out.Producers, client.RevisionComparisonProducer{
			Origin:             origin,
			JobID:              p.JobID,
			Pipeline:           p.Pipeline,
			PipelineVersion:    p.PipelineVersion,
			PipelineVersionRef: p.PipelineVersionRef,
			SpecCommit:         p.SpecCommit,
			OutputCommit:       p.OutputCommit,
			State:              p.State,
			ManifestID:         p.ManifestID,
			ManifestAvailable:  p.ManifestAvailable,
			SourceCommitments:  commitments,
			InputCommits:       inputCommits,
		})
	}
	commits := make([]string, 0, len(commitSet))
	for id := range commitSet {
		commits = append(commits, id)
	}
	sort.Strings(commits)
	out.InputCommits = commits
	for _, id := range commits {
		if _, err := d.store.LoadCommitByID(id); err != nil {
			gaps = append(gaps, client.DatasetGap{
				Code:    "missing_input_commit",
				Subject: id,
				Message: fmt.Sprintf("input commit %s referenced by revision %s is not present", id, side.resolved.Ref.Commit),
			})
		}
	}
	return out, gaps
}

func comparisonInputsCriticalGap(code string) bool {
	switch code {
	case "provenance_unavailable", "missing_producer_job", "job_record_unreadable",
		"commit_record_missing", "commit_provenance_incomplete",
		"missing_input_commit", "missing_input_bindings", "producer_jobs_truncated":
		return true
	default:
		return false
	}
}

func comparisonInputsChanged(changes []client.RevisionComparisonInputChange, commits []client.RevisionComparisonCommitChange) bool {
	if len(commits) > 0 {
		return true
	}
	for _, c := range changes {
		if c.Change != "unchanged" {
			return true
		}
	}
	return false
}

func comparisonProducerPresenceSet(producers []client.RevisionComparisonProducer) []string {
	counts := map[string]int{}
	out := []string{}
	for _, p := range producers {
		base := p.Origin + "\x00" + p.Pipeline
		n := counts[base]
		counts[base] = n + 1
		out = append(out, base+"\x00"+strconv.Itoa(n))
	}
	sort.Strings(out)
	return out
}

// ---- Q3 pipeline ----

var comparisonPipelineFields = []string{
	"pipeline", "pipelineVersion", "pipelineVersionRef", "specCommit",
	"pipelineVersionAvailable", "pipelineVersionDigest",
	"executionPlanHash", "executionPlanAvailable", "executionPlanMode",
	"executionIdentityKey", "image", "imageDigest",
	"manifestId", "manifestAvailable", "manifestDigest",
	"transformHash", "worker", "workerKind", "workerLabels",
}

func comparisonPipelineFieldValue(p *client.RevisionComparisonPipelineProducer, field string) string {
	if p == nil {
		return ""
	}
	switch field {
	case "pipeline":
		return p.Pipeline
	case "pipelineVersion":
		return strconv.Itoa(p.PipelineVersion)
	case "pipelineVersionRef":
		return p.PipelineVersionRef
	case "specCommit":
		return p.SpecCommit
	case "pipelineVersionAvailable":
		return strconv.FormatBool(p.PipelineVersionAvailable)
	case "pipelineVersionDigest":
		return p.PipelineVersionDigest
	case "executionPlanHash":
		return p.ExecutionPlanHash
	case "executionPlanAvailable":
		return strconv.FormatBool(p.ExecutionPlanAvailable)
	case "executionPlanMode":
		return p.ExecutionPlanMode
	case "executionIdentityKey":
		return p.ExecutionIdentityKey
	case "image":
		return p.Image
	case "imageDigest":
		return p.ImageDigest
	case "manifestId":
		return p.ManifestID
	case "manifestAvailable":
		return strconv.FormatBool(p.ManifestAvailable)
	case "manifestDigest":
		return p.ManifestDigest
	case "transformHash":
		return p.TransformHash
	case "worker":
		return p.Worker
	case "workerKind":
		return p.WorkerKind
	case "workerLabels":
		return strings.Join(p.WorkerLabels, ",")
	default:
		return ""
	}
}

func (d *daemon) comparisonPipelineSide(side *revisionComparisonSide, jobsLimit int) (client.RevisionComparisonPipelineSide, []client.DatasetGap) {
	out := client.RevisionComparisonPipelineSide{Producers: []client.RevisionComparisonPipelineProducer{}}
	if side == nil {
		return out, nil
	}
	gaps := append([]client.DatasetGap{}, side.provGaps...)
	if !side.provOK {
		return out, gaps
	}
	producers := side.prov.Producers
	if len(producers) > jobsLimit {
		gaps = append(gaps, client.DatasetGap{
			Code:    "producer_jobs_truncated",
			Subject: side.resolved.Ref.Commit,
			Message: fmt.Sprintf("producer list truncated at %d of %d", jobsLimit, len(producers)),
		})
		producers = producers[:jobsLimit]
	}
	for _, p := range producers {
		origin := p.Kind
		if origin == "" {
			origin = "job"
		}
		digest := ""
		if p.PipelineVersionDigest != nil {
			digest = *p.PipelineVersionDigest
		}
		imageDigest := ""
		if p.ImageDigest != nil {
			imageDigest = *p.ImageDigest
		}
		manifestDigest := ""
		if p.ManifestDigest != nil {
			manifestDigest = *p.ManifestDigest
		}
		transformHash := ""
		worker := ""
		workerKind := ""
		workerLabels := []string{}
		if rec := side.jobRecs[p.JobID]; rec != nil && p.JobID != "" {
			if rec.Manifest != nil {
				transformHash = rec.Manifest.Transform.Hash
				if rec.Manifest.Worker.Identity != "" {
					worker = rec.Manifest.Worker.Identity
				} else {
					worker = rec.Worker
				}
				if rec.Manifest.Worker.Kind != "" {
					workerKind = rec.Manifest.Worker.Kind
				} else {
					workerKind = rec.WorkerKind
				}
				workerLabels = append([]string{}, rec.Manifest.Worker.Labels...)
			} else {
				worker = rec.Worker
				workerKind = rec.WorkerKind
				workerLabels = append([]string{}, rec.WorkerLabels...)
			}
		}
		workerLabels = promotionNormalizeStrings(workerLabels)
		out.Producers = append(out.Producers, client.RevisionComparisonPipelineProducer{
			Origin:                   origin,
			JobID:                    p.JobID,
			Pipeline:                 p.Pipeline,
			PipelineVersion:          p.PipelineVersion,
			PipelineVersionRef:       p.PipelineVersionRef,
			SpecCommit:               p.SpecCommit,
			OutputCommit:             p.OutputCommit,
			PipelineVersionAvailable: p.PipelineVersionAvailable,
			PipelineVersionDigest:    digest,
			ExecutionPlanHash:        p.ExecutionPlanHash,
			ExecutionPlanAvailable:   p.ExecutionPlanAvailable,
			ExecutionPlanMode:        p.ExecutionPlanMode,
			ExecutionIdentityKey:     p.ExecutionIdentityKey,
			Image:                    p.Image,
			ImageDigest:              imageDigest,
			ManifestID:               p.ManifestID,
			ManifestAvailable:        p.ManifestAvailable,
			ManifestDigest:           manifestDigest,
			TransformHash:            transformHash,
			Worker:                   worker,
			WorkerKind:               workerKind,
			WorkerLabels:             workerLabels,
		})
	}
	return out, gaps
}

func comparisonPipelineProducerMap(side *client.RevisionComparisonPipelineSide) map[string]client.RevisionComparisonPipelineProducer {
	out := map[string]client.RevisionComparisonPipelineProducer{}
	if side == nil {
		return out
	}
	counts := map[string]int{}
	for _, p := range side.Producers {
		base := p.Origin + "\x00" + p.Pipeline
		n := counts[base]
		counts[base] = n + 1
		out[base+"\x00"+strconv.Itoa(n)] = p
	}
	return out
}

func comparisonPipelineCriticalGap(code string) bool {
	switch code {
	case "provenance_unavailable", "commit_record_missing", "commit_provenance_incomplete",
		"missing_producer_job", "job_record_unreadable", "pipeline_version_unavailable",
		"manifest_missing", "execution_plan_missing", "producer_output_mismatch",
		"producer_jobs_truncated":
		return true
	default:
		return false
	}
}

func (d *daemon) buildComparisonPipeline(head, base *revisionComparisonSide, p revisionComparisonParams) client.RevisionComparisonPipeline {
	out := client.RevisionComparisonPipeline{
		Head:    client.RevisionComparisonPipelineSide{Producers: []client.RevisionComparisonPipelineProducer{}},
		Changes: []client.RevisionComparisonPipelineChange{},
	}
	headSide, headGaps := d.comparisonPipelineSide(head, p.jobsLimit)
	out.Head = headSide
	out.Gaps = append(out.Gaps, headGaps...)
	var baseSide client.RevisionComparisonPipelineSide
	if base != nil {
		var baseGaps []client.DatasetGap
		baseSide, baseGaps = d.comparisonPipelineSide(base, p.jobsLimit)
		out.Base = &baseSide
		out.Gaps = append(out.Gaps, baseGaps...)
	}
	if comparisonGapPresent(out.Gaps, "producer_jobs_truncated") {
		out.Truncated = true
	}
	for _, side := range []*revisionComparisonSide{head, base} {
		if side == nil {
			continue
		}
		out.Evidence = append(out.Evidence, comparisonEvidence("provenance", side.resolved.Ref.Commit,
			"/api/v1/repos/"+url.PathEscape(side.resolved.Ref.Repo)+"/commits/"+url.PathEscape(side.resolved.Ref.Commit)+"/provenance", url.Values{}))
	}
	for _, pr := range append(append([]client.RevisionComparisonPipelineProducer{}, baseSide.Producers...), headSide.Producers...) {
		if pr.JobID == "" {
			continue
		}
		out.Evidence = append(out.Evidence, comparisonEvidence("job", pr.JobID,
			"/api/v1/jobs/"+url.PathEscape(pr.JobID), url.Values{}))
		if pr.ManifestAvailable && pr.ManifestID != "" {
			out.Evidence = append(out.Evidence, comparisonEvidence("manifest", pr.JobID,
				"/api/v1/jobs/"+url.PathEscape(pr.JobID)+"/manifest", url.Values{}))
		}
	}

	if base == nil {
		out.Status = client.RevisionComparisonStatusNotApplicable
		comparisonAppendReason(&out.RevisionComparisonAnswer, "no_base", "no base revision was resolved")
		comparisonFinalizeAnswer(&out.RevisionComparisonAnswer)
		return out
	}
	baseMap := comparisonPipelineProducerMap(&baseSide)
	headMap := comparisonPipelineProducerMap(&headSide)
	keySet := map[string]bool{}
	for k := range baseMap {
		keySet[k] = true
	}
	for k := range headMap {
		keySet[k] = true
	}
	keys := make([]string, 0, len(keySet))
	for k := range keySet {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, key := range keys {
		be, bok := baseMap[key]
		he, hok := headMap[key]
		var bp, hp *client.RevisionComparisonPipelineProducer
		if bok {
			cp := be
			bp = &cp
		}
		if hok {
			cp := he
			hp = &cp
		}
		change := client.RevisionComparisonPipelineChange{
			ChangedFields: []string{},
			Fields:        []client.RevisionComparisonPipelineField{},
			Base:          bp,
			Head:          hp,
		}
		if bok {
			change.Origin = be.Origin
			change.Pipeline = be.Pipeline
		}
		if hok {
			change.Origin = he.Origin
			change.Pipeline = he.Pipeline
		}
		for _, field := range comparisonPipelineFields {
			bv := comparisonPipelineFieldValue(bp, field)
			hv := comparisonPipelineFieldValue(hp, field)
			changed := bv != hv
			change.Fields = append(change.Fields, client.RevisionComparisonPipelineField{
				Field: field, Base: bv, Head: hv, Changed: changed,
			})
			if changed {
				change.ChangedFields = append(change.ChangedFields, field)
			}
		}
		switch {
		case !bok && hok:
			change.Change = "added"
		case bok && !hok:
			change.Change = "removed"
		case len(change.ChangedFields) > 0:
			change.Change = "changed"
		default:
			change.Change = "unchanged"
		}
		out.Changes = append(out.Changes, change)
	}

	unresolved := false
	for _, g := range out.Gaps {
		if comparisonPipelineCriticalGap(g.Code) {
			unresolved = true
			break
		}
	}
	if unresolved {
		out.Status = client.RevisionComparisonStatusUnknown
		comparisonAppendReason(&out.RevisionComparisonAnswer, "pipeline_evidence_incomplete", "pipeline identity evidence is unavailable or truncated")
	} else if len(headSide.Producers) == 0 && len(baseSide.Producers) == 0 {
		out.Status = client.RevisionComparisonStatusNotApplicable
		comparisonAppendReason(&out.RevisionComparisonAnswer, "no_producers", "neither revision has recorded producers")
	} else if comparisonPipelineChanged(out.Changes) {
		out.Status = client.RevisionComparisonStatusChanged
	} else {
		out.Status = client.RevisionComparisonStatusUnchanged
	}
	comparisonFinalizeAnswer(&out.RevisionComparisonAnswer)
	return out
}

func comparisonPipelineChanged(changes []client.RevisionComparisonPipelineChange) bool {
	for _, c := range changes {
		if c.Change != "unchanged" {
			return true
		}
	}
	return false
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

func comparisonSchemaSide(base, head comparisonProfileResult) (client.RevisionComparisonSchemaSide, client.RevisionComparisonSchemaDelta, []client.DatasetGap, bool) {
	headSide := head.side
	gaps := []client.DatasetGap{}
	truncated := head.truncated
	delta := client.RevisionComparisonSchemaDelta{
		SchemaChanges:      []client.DatasetProfileSchemaChange{},
		Formats:            []client.RevisionComparisonSchemaFormatDelta{},
		TotalFilesDelta:    head.side.Summary.TotalFiles - base.side.Summary.TotalFiles,
		TotalBytesDelta:    int64(head.side.Summary.TotalBytes) - int64(base.side.Summary.TotalBytes),
		TabularFilesDelta:  head.side.Summary.TabularFiles - base.side.Summary.TabularFiles,
		FilesProfiledDelta: head.side.Summary.FilesProfiled - base.side.Summary.FilesProfiled,
	}
	gaps = append(gaps, base.gaps...)
	gaps = append(gaps, head.gaps...)
	if base.truncated {
		truncated = true
	}

	baseSet := map[string]bool{}
	for _, p := range base.tabularPaths {
		baseSet[p] = true
	}
	headSet := map[string]bool{}
	for _, p := range head.tabularPaths {
		headSet[p] = true
	}
	changes := []client.DatasetProfileSchemaChange{}
	for _, p := range base.tabularPaths {
		if !headSet[p] {
			changes = append(changes, client.DatasetProfileSchemaChange{Path: p, Kind: "removed_file"})
		}
	}
	for _, p := range head.tabularPaths {
		if !baseSet[p] {
			changes = append(changes, client.DatasetProfileSchemaChange{Path: p, Kind: "added_file"})
			continue
		}
		baseCols, bok := base.profiles[p]
		headCols, hok := head.profiles[p]
		if !bok || !hok {
			truncated = true
			gaps = append(gaps, client.DatasetGap{
				Code: "schema_comparison_incomplete", Subject: p,
				Message: "tabular profiles are unavailable for base/head schema comparison",
			})
			continue
		}
		changes = append(changes, profileCompareSchemas(p, baseCols, headCols)...)
	}
	sort.SliceStable(changes, func(i, j int) bool {
		a, b := changes[i], changes[j]
		if a.Path != b.Path {
			return a.Path < b.Path
		}
		if a.Kind != b.Kind {
			return a.Kind < b.Kind
		}
		if a.Column != b.Column {
			return a.Column < b.Column
		}
		if a.From != b.From {
			return a.From < b.From
		}
		return a.To < b.To
	})
	delta.SchemaChanges = changes

	baseFormat := map[string]client.DatasetProfileFormat{}
	for _, f := range base.side.Formats {
		baseFormat[f.Format] = f
	}
	headFormat := map[string]client.DatasetProfileFormat{}
	for _, f := range head.side.Formats {
		headFormat[f.Format] = f
	}
	formatSet := map[string]bool{}
	for name := range baseFormat {
		formatSet[name] = true
	}
	for name := range headFormat {
		formatSet[name] = true
	}
	formatNames := make([]string, 0, len(formatSet))
	for name := range formatSet {
		formatNames = append(formatNames, name)
	}
	sort.Strings(formatNames)
	for _, name := range formatNames {
		bf := baseFormat[name]
		hf := headFormat[name]
		delta.Formats = append(delta.Formats, client.RevisionComparisonSchemaFormatDelta{
			Format:     name,
			BaseFiles:  bf.Files,
			HeadFiles:  hf.Files,
			BaseBytes:  bf.Bytes,
			HeadBytes:  hf.Bytes,
			FilesDelta: hf.Files - bf.Files,
			BytesDelta: int64(hf.Bytes) - int64(bf.Bytes),
		})
	}
	return headSide, delta, gaps, truncated
}

func (d *daemon) buildComparisonSchema(head, base *revisionComparisonSide, p revisionComparisonParams) client.RevisionComparisonSchema {
	out := client.RevisionComparisonSchema{
		Scope: comparisonSchemaScope,
		Delta: client.RevisionComparisonSchemaDelta{
			SchemaChanges: []client.DatasetProfileSchemaChange{},
			Formats:       []client.RevisionComparisonSchemaFormatDelta{},
		},
	}
	headProf := d.comparisonProfile(head.resolved, p.maxFiles, p.maxRows, p.maxBytes)
	out.Head = headProf.side
	out.Gaps = append(out.Gaps, headProf.gaps...)
	if headProf.truncated {
		out.Truncated = true
	}
	evidenceValues := func(resolved datasetResolvedRevision) url.Values {
		v := url.Values{}
		v.Set("repo", resolved.Ref.Repo)
		v.Set("ref", resolved.Ref.Commit)
		v.Set("maxFiles", strconv.Itoa(p.maxFiles))
		v.Set("maxRows", strconv.Itoa(p.maxRows))
		v.Set("maxBytes", strconv.Itoa(p.maxBytes))
		return v
	}
	out.Evidence = append(out.Evidence, comparisonEvidence("profile", head.resolved.Ref.Commit,
		"/api/v1/datasets/profile", evidenceValues(head.resolved)))
	var baseProf comparisonProfileResult
	if base != nil {
		baseProf = d.comparisonProfile(base.resolved, p.maxFiles, p.maxRows, p.maxBytes)
		out.Base = &baseProf.side
		out.Gaps = append(out.Gaps, baseProf.gaps...)
		if baseProf.truncated {
			out.Truncated = true
		}
		out.Evidence = append(out.Evidence, comparisonEvidence("profile", base.resolved.Ref.Commit,
			"/api/v1/datasets/profile", evidenceValues(base.resolved)))
		_, delta, deltaGaps, deltaTrunc := comparisonSchemaSide(baseProf, headProf)
		out.Delta = delta
		out.Gaps = append(out.Gaps, deltaGaps...)
		if deltaTrunc {
			out.Truncated = true
		}
	}

	if base == nil {
		out.Status = client.RevisionComparisonStatusNotApplicable
		comparisonAppendReason(&out.RevisionComparisonAnswer, "no_base", "no base revision was resolved")
		comparisonFinalizeAnswer(&out.RevisionComparisonAnswer)
		return out
	}
	headTabular := out.Head.Summary.TabularFiles
	baseTabular := 0
	if out.Base != nil {
		baseTabular = out.Base.Summary.TabularFiles
	}
	if !baseProf.viewOK || !headProf.viewOK {
		out.Status = client.RevisionComparisonStatusUnknown
		comparisonAppendReason(&out.RevisionComparisonAnswer, "profile_unavailable", "revision profile view is unavailable")
	} else if headTabular == 0 && baseTabular == 0 {
		out.Status = client.RevisionComparisonStatusNotApplicable
		comparisonAppendReason(&out.RevisionComparisonAnswer, "no_tabular_files", "neither revision has CSV/TSV tabular files to compare")
	} else if out.Truncated || len(out.Gaps) > 0 {
		out.Status = client.RevisionComparisonStatusUnknown
		comparisonAppendReason(&out.RevisionComparisonAnswer, "profile_incomplete", "schema profiling evidence is incomplete or truncated")
	} else if comparisonSchemaChanged(out.Delta) {
		out.Status = client.RevisionComparisonStatusChanged
	} else {
		out.Status = client.RevisionComparisonStatusUnchanged
	}
	comparisonFinalizeAnswer(&out.RevisionComparisonAnswer)
	return out
}

func comparisonSchemaChanged(delta client.RevisionComparisonSchemaDelta) bool {
	if len(delta.SchemaChanges) > 0 || delta.TotalFilesDelta != 0 || delta.TotalBytesDelta != 0 ||
		delta.TabularFilesDelta != 0 || delta.FilesProfiledDelta != 0 {
		return true
	}
	for _, f := range delta.Formats {
		if f.FilesDelta != 0 || f.BytesDelta != 0 {
			return true
		}
	}
	return false
}

// ---- Q5 quality ----

func comparisonQualityProducerKey(pipeline string, ordinal int) string {
	return pipeline + "\x00" + strconv.Itoa(ordinal)
}

func comparisonQualityProducerMap(jobs []client.DatasetQualityProducerJob) map[string]client.DatasetQualityProducerJob {
	sorted := append([]client.DatasetQualityProducerJob{}, jobs...)
	sort.SliceStable(sorted, func(i, j int) bool {
		if sorted[i].Pipeline != sorted[j].Pipeline {
			return sorted[i].Pipeline < sorted[j].Pipeline
		}
		return sorted[i].JobID < sorted[j].JobID
	})
	out := map[string]client.DatasetQualityProducerJob{}
	counts := map[string]int{}
	for _, j := range sorted {
		n := counts[j.Pipeline]
		counts[j.Pipeline] = n + 1
		out[comparisonQualityProducerKey(j.Pipeline, n)] = j
	}
	return out
}

func comparisonQualityProducerFields(base, head client.DatasetQualityProducerJob) []string {
	changed := []string{}
	if base.Quality.State != head.Quality.State {
		changed = append(changed, "state")
	}
	if base.Quality.ReportAvailable != head.Quality.ReportAvailable {
		changed = append(changed, "reportAvailable")
	}
	if base.Quality.ReportHash != head.Quality.ReportHash {
		changed = append(changed, "reportHash")
	}
	if base.Quality.PolicyHash != head.Quality.PolicyHash {
		changed = append(changed, "policyHash")
	}
	if base.Quality.ContractOutcome != head.Quality.ContractOutcome {
		changed = append(changed, "contractOutcome")
	}
	if base.Quality.Quarantined != head.Quality.Quarantined {
		changed = append(changed, "quarantined")
	}
	if base.Quality.Checks != head.Quality.Checks {
		changed = append(changed, "checks")
	}
	return changed
}

func comparisonQualityContractEvaluationMap(evals []client.DatasetQualityContractEvaluation) map[string]client.DatasetQualityContractEvaluation {
	sorted := append([]client.DatasetQualityContractEvaluation{}, evals...)
	sort.SliceStable(sorted, func(i, j int) bool {
		a, b := sorted[i], sorted[j]
		if a.Contract.Name != b.Contract.Name {
			return a.Contract.Name < b.Contract.Name
		}
		if a.PathGlob != b.PathGlob {
			return a.PathGlob < b.PathGlob
		}
		if a.Contract.Version != b.Contract.Version {
			return a.Contract.Version < b.Contract.Version
		}
		if a.Contract.Hash != b.Contract.Hash {
			return a.Contract.Hash < b.Contract.Hash
		}
		return a.EvaluationID < b.EvaluationID
	})
	out := map[string]client.DatasetQualityContractEvaluation{}
	counts := map[string]int{}
	for _, ev := range sorted {
		baseKey := ev.Contract.Name + "\x00" + ev.PathGlob
		n := counts[baseKey]
		counts[baseKey] = n + 1
		out[baseKey+"\x00"+strconv.Itoa(n)] = ev
	}
	return out
}

func comparisonQualityContractFields(base, head client.DatasetQualityContractEvaluation) []string {
	changed := []string{}
	if base.Contract.Version != head.Contract.Version {
		changed = append(changed, "contractVersion")
	}
	if base.Contract.Hash != head.Contract.Hash {
		changed = append(changed, "contractHash")
	}
	if base.Outcome != head.Outcome {
		changed = append(changed, "outcome")
	}
	baseBaseline := comparisonQualityBaselineText(base.Baseline)
	headBaseline := comparisonQualityBaselineText(head.Baseline)
	if baseBaseline != headBaseline {
		changed = append(changed, "baseline")
	}
	if base.Findings != head.Findings {
		changed = append(changed, "findings")
	}
	if base.Complete != head.Complete {
		changed = append(changed, "complete")
	}
	if base.Truncated != head.Truncated {
		changed = append(changed, "truncated")
	}
	if base.ReportHash != head.ReportHash {
		changed = append(changed, "reportHash")
	}
	if base.State != head.State {
		changed = append(changed, "state")
	}
	return changed
}

func comparisonQualityBaselineText(b *client.DatasetQualityBaseline) string {
	if b == nil {
		return ""
	}
	out := b.Kind
	if b.Revision != nil {
		out += ":" + b.Revision.Repo + "@" + b.Revision.Ref + "@" + b.Revision.Commit
	}
	return out
}

func (d *daemon) comparisonQualitySide(side *revisionComparisonSide, p revisionComparisonParams) (client.DatasetQuality, []client.DatasetGap, bool) {
	if side == nil {
		return client.DatasetQuality{}, nil, true
	}
	doc, _, err := d.datasetQualityForResolved(side.resolved, p.jobsLimit, comparisonQualityEvaluationsLimit)
	if err != nil {
		gap := client.DatasetGap{
			Code: "quality_unavailable", Subject: side.resolved.Ref.Commit,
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

func (d *daemon) buildComparisonQuality(head, base *revisionComparisonSide, p revisionComparisonParams) client.RevisionComparisonQuality {
	out := client.RevisionComparisonQuality{
		Delta: client.RevisionComparisonQualityDelta{
			ProducerChanges: []client.RevisionComparisonQualityProducerChange{},
			ContractChanges: []client.RevisionComparisonQualityContractChange{},
		},
	}
	headDoc, headGaps, headOK := d.comparisonQualitySide(head, p)
	out.Head = headDoc
	out.Gaps = append(out.Gaps, headGaps...)
	if headDoc.Truncated {
		out.Truncated = true
	}
	qualityValues := func(resolved datasetResolvedRevision) url.Values {
		v := url.Values{}
		v.Set("repo", resolved.Ref.Repo)
		v.Set("ref", resolved.Ref.Commit)
		v.Set("jobsLimit", strconv.Itoa(p.jobsLimit))
		v.Set("evaluationsLimit", strconv.Itoa(comparisonQualityEvaluationsLimit))
		return v
	}
	addSideEvidence := func(resolved datasetResolvedRevision, doc client.DatasetQuality) {
		out.Evidence = append(out.Evidence, comparisonEvidence("quality", resolved.Ref.Commit,
			"/api/v1/datasets/quality", qualityValues(resolved)))
		for _, pj := range doc.ProducerJobs {
			if pj.JobID != "" && pj.Quality.ReportAvailable {
				out.Evidence = append(out.Evidence, comparisonEvidence("job-quality", pj.JobID,
					"/api/v1/jobs/"+url.PathEscape(pj.JobID)+"/quality", url.Values{}))
			}
		}
		for _, ev := range doc.ContractEvaluations {
			if ev.EvaluationID != "" {
				out.Evidence = append(out.Evidence, comparisonEvidence("contract-evaluation", ev.EvaluationID,
					"/api/v1/contracts/evaluations/"+url.PathEscape(ev.EvaluationID), url.Values{}))
			}
		}
	}
	addSideEvidence(head.resolved, headDoc)

	var baseDoc client.DatasetQuality
	baseOK := false
	if base != nil {
		var baseGaps []client.DatasetGap
		baseDoc, baseGaps, baseOK = d.comparisonQualitySide(base, p)
		out.Base = &baseDoc
		out.Gaps = append(out.Gaps, baseGaps...)
		if baseDoc.Truncated {
			out.Truncated = true
		}
		addSideEvidence(base.resolved, baseDoc)
	}
	if base == nil {
		out.Status = client.RevisionComparisonStatusNotApplicable
		comparisonAppendReason(&out.RevisionComparisonAnswer, "no_base", "no base revision was resolved")
		comparisonFinalizeAnswer(&out.RevisionComparisonAnswer)
		return out
	}

	out.Delta.BaseOutcome = baseDoc.Outcome
	out.Delta.HeadOutcome = headDoc.Outcome
	out.Delta.OutcomeChanged = baseDoc.Outcome != headDoc.Outcome

	baseProducers := comparisonQualityProducerMap(baseDoc.ProducerJobs)
	headProducers := comparisonQualityProducerMap(headDoc.ProducerJobs)
	producerKeys := map[string]bool{}
	for k := range baseProducers {
		producerKeys[k] = true
	}
	for k := range headProducers {
		producerKeys[k] = true
	}
	keys := make([]string, 0, len(producerKeys))
	for k := range producerKeys {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, key := range keys {
		bj, bok := baseProducers[key]
		hj, hok := headProducers[key]
		change := client.RevisionComparisonQualityProducerChange{ChangedFields: []string{}}
		if bok {
			change.Pipeline = bj.Pipeline
			change.BaseJobID = bj.JobID
			change.BaseState = bj.Quality.State
			checks := bj.Quality.Checks
			change.BaseChecks = &checks
		}
		if hok {
			change.Pipeline = hj.Pipeline
			change.HeadJobID = hj.JobID
			change.HeadState = hj.Quality.State
			checks := hj.Quality.Checks
			change.HeadChecks = &checks
		}
		switch {
		case !bok && hok:
			change.Change = "added"
		case bok && !hok:
			change.Change = "removed"
		default:
			change.ChangedFields = comparisonQualityProducerFields(bj, hj)
			if len(change.ChangedFields) > 0 {
				change.Change = "changed"
			} else {
				change.Change = "unchanged"
			}
		}
		out.Delta.ProducerChanges = append(out.Delta.ProducerChanges, change)
	}

	baseEvals := comparisonQualityContractEvaluationMap(baseDoc.ContractEvaluations)
	headEvals := comparisonQualityContractEvaluationMap(headDoc.ContractEvaluations)
	evalKeys := map[string]bool{}
	for k := range baseEvals {
		evalKeys[k] = true
	}
	for k := range headEvals {
		evalKeys[k] = true
	}
	ek := make([]string, 0, len(evalKeys))
	for k := range evalKeys {
		ek = append(ek, k)
	}
	sort.Strings(ek)
	var baseFindings, headFindings client.DatasetQualityFindingCounts
	for _, ev := range baseDoc.ContractEvaluations {
		baseFindings.Breaking += ev.Findings.Breaking
		baseFindings.Warning += ev.Findings.Warning
		baseFindings.Info += ev.Findings.Info
	}
	for _, ev := range headDoc.ContractEvaluations {
		headFindings.Breaking += ev.Findings.Breaking
		headFindings.Warning += ev.Findings.Warning
		headFindings.Info += ev.Findings.Info
	}
	out.Delta.FindingsDelta = client.RevisionComparisonQualityFindingDelta{
		Breaking: headFindings.Breaking - baseFindings.Breaking,
		Warning:  headFindings.Warning - baseFindings.Warning,
		Info:     headFindings.Info - baseFindings.Info,
	}
	for _, key := range ek {
		be, bok := baseEvals[key]
		he, hok := headEvals[key]
		change := client.RevisionComparisonQualityContractChange{ChangedFields: []string{}}
		if bok {
			change.Contract = be.Contract
			change.PathGlob = be.PathGlob
			change.BaseOutcome = be.Outcome
			f := be.Findings
			change.BaseFindings = &f
			c := be.Contract
			change.BaseContract = &c
		}
		if hok {
			change.Contract = he.Contract
			change.PathGlob = he.PathGlob
			change.HeadOutcome = he.Outcome
			f := he.Findings
			change.HeadFindings = &f
			c := he.Contract
			change.HeadContract = &c
		}
		switch {
		case !bok && hok:
			change.Change = "added"
		case bok && !hok:
			change.Change = "removed"
		default:
			change.ChangedFields = comparisonQualityContractFields(be, he)
			if len(change.ChangedFields) > 0 {
				change.Change = "changed"
			} else {
				change.Change = "unchanged"
			}
		}
		out.Delta.ContractChanges = append(out.Delta.ContractChanges, change)
	}

	anyProducerChange := false
	for _, c := range out.Delta.ProducerChanges {
		if c.Change != "unchanged" {
			anyProducerChange = true
			break
		}
	}
	anyContractChange := false
	for _, c := range out.Delta.ContractChanges {
		if c.Change != "unchanged" {
			anyContractChange = true
			break
		}
	}
	noEvidence := baseDoc.Outcome == "absent" && headDoc.Outcome == "absent" &&
		len(baseDoc.ContractBindings) == 0 && len(headDoc.ContractBindings) == 0 &&
		len(baseDoc.ContractEvaluations) == 0 && len(headDoc.ContractEvaluations) == 0
	switch {
	case !headOK || !baseOK || baseDoc.Outcome == "unavailable" || headDoc.Outcome == "unavailable" ||
		out.Truncated || len(out.Gaps) > 0:
		out.Status = client.RevisionComparisonStatusUnknown
		comparisonAppendReason(&out.RevisionComparisonAnswer, "quality_evidence_incomplete", "quality or contract evidence is unavailable or truncated")
	case noEvidence:
		out.Status = client.RevisionComparisonStatusNotApplicable
		comparisonAppendReason(&out.RevisionComparisonAnswer, "no_quality_evidence", "neither revision has quality policy or contract evidence")
	case out.Delta.OutcomeChanged || anyProducerChange || anyContractChange ||
		out.Delta.FindingsDelta != (client.RevisionComparisonQualityFindingDelta{}):
		out.Status = client.RevisionComparisonStatusChanged
	default:
		out.Status = client.RevisionComparisonStatusUnchanged
	}
	comparisonFinalizeAnswer(&out.RevisionComparisonAnswer)
	return out
}

// ---- Q6 cost ----

func comparisonCostDeltaLines(left, right client.CostBreakdown) client.CostComparison {
	return client.CostComparison{
		Total:       costLineDelta(left.Total, right.Total),
		CPUCompute:  costLineDelta(left.CPUCompute, right.CPUCompute),
		GPUCompute:  costLineDelta(left.GPUCompute, right.GPUCompute),
		Electricity: costLineDelta(left.Electricity, right.Electricity),
		Storage:     costLineDelta(left.Storage, right.Storage),
	}
}

func (d *daemon) comparisonCostSide(side *revisionComparisonSide, assumptions client.CostAssumptions) (client.RevisionComparisonCostSide, []client.DatasetGap, int) {
	out := client.RevisionComparisonCostSide{
		Items:                []client.CostEstimateItem{},
		MissingUsageJobs:     []string{},
		UnavailableProducers: []client.RevisionComparisonCostUnavailable{},
	}
	if side == nil {
		out.Estimate = costUnavailableBreakdown("no_base")
		return out, nil, 0
	}
	gaps := []client.DatasetGap{}
	if !side.provOK {
		gaps = append(gaps, client.DatasetGap{
			Code: "provenance_unavailable", Subject: side.resolved.Ref.Commit,
			Message: "revision provenance is unavailable; producer cost evidence cannot be resolved",
		})
		out.Estimate = costUnavailableBreakdown("provenance_unavailable")
		return out, gaps, 0
	}
	producers := side.prov.Producers
	jobProducerCount := 0
	for _, p := range producers {
		kind := p.Kind
		if kind == "" {
			kind = "job"
		}
		if kind == "job" && p.JobID != "" {
			jobProducerCount++
		}
	}
	if len(producers) > costReportMaxItems {
		out.Truncated = true
		gaps = append(gaps, client.DatasetGap{
			Code: "cost_producers_truncated", Subject: side.resolved.Ref.Commit,
			Message: fmt.Sprintf("producer cost aggregation stopped after %d producers", costReportMaxItems),
		})
		producers = producers[:costReportMaxItems]
	}
	var cpu, gpu, elec, storage, total costLineAccumulator
	for _, p := range producers {
		kind := p.Kind
		if kind == "" {
			kind = "job"
		}
		if kind != "job" || p.JobID == "" {
			id := p.JobID
			if id == "" {
				id = p.Pipeline
			}
			if id == "" {
				id = kind
			}
			reason := "producer_job_unavailable"
			code := "producer_job_unavailable"
			if kind != "job" {
				reason = "connector_usage_not_applicable"
				code = "connector_usage_not_applicable"
			}
			out.UnavailableProducers = append(out.UnavailableProducers, client.RevisionComparisonCostUnavailable{
				Kind: kind, ID: id, Pipeline: p.Pipeline, Reason: reason,
			})
			gaps = append(gaps, client.DatasetGap{
				Code: code, Subject: id,
				Message: fmt.Sprintf("producer %s has no job usage document for revision cost aggregation", id),
			})
			continue
		}
		meta := client.CostEstimateItem{
			Kind:     client.CostTargetJob,
			ID:       p.JobID,
			JobID:    p.JobID,
			Pipeline: p.Pipeline,
			State:    p.State,
			Revision: side.resolved.Ref.Commit,
		}
		rec := side.jobRecs[p.JobID]
		var item client.CostEstimateItem
		if rec == nil {
			item = costItemFromJobUsage(assumptions, meta, nil, costJobRecordMissingReason)
			out.MissingUsageJobs = append(out.MissingUsageJobs, p.JobID)
			gaps = append(gaps, client.DatasetGap{
				Code: "job_record_missing", Subject: p.JobID,
				Message: "producer job record is missing; usage is unavailable",
			})
		} else {
			if meta.Pipeline == "" {
				meta.Pipeline = rec.Pipeline
			}
			if meta.State == "" {
				meta.State = rec.State
			}
			if rec.Usage == nil {
				item = costItemFromJobUsage(assumptions, meta, nil, usageMissingReason)
				out.MissingUsageJobs = append(out.MissingUsageJobs, p.JobID)
				gaps = append(gaps, client.DatasetGap{
					Code: usageMissingReason, Subject: p.JobID,
					Message: "producer job has no persisted usage document",
				})
			} else {
				item = costItemFromJobUsage(assumptions, meta, rec.Usage, "")
				if !item.Estimate.Total.Available {
					gaps = append(gaps, client.DatasetGap{
						Code: "cost_estimate_unavailable", Subject: p.JobID,
						Message: "cost estimate is incomplete: " + item.Estimate.Total.Reason,
					})
				}
			}
		}
		if len(out.Items) >= costReportMaxItems {
			out.Truncated = true
			gaps = append(gaps, client.DatasetGap{
				Code: "cost_items_truncated", Subject: side.resolved.Ref.Commit,
				Message: fmt.Sprintf("cost items truncated after %d jobs", costReportMaxItems),
			})
			continue
		}
		out.Items = append(out.Items, item)
		addCostMeasuredUsage(&out.MeasuredUsage, item.MeasuredUsage)
		cpu.add(item.Estimate.CPUCompute)
		gpu.add(item.Estimate.GPUCompute)
		elec.add(item.Estimate.Electricity)
		storage.add(item.Estimate.Storage)
		total.add(item.Estimate.Total)
	}
	out.Estimate = client.CostBreakdown{
		CPUCompute:  cpu.line("sum_of_measured_cpu_costs"),
		GPUCompute:  gpu.line("sum_of_gpu_costs"),
		Electricity: elec.line("sum_of_electricity_costs"),
		Storage:     storage.line("sum_of_storage_costs"),
		Total:       total.line("sum_of_component_costs"),
	}
	allTotalsAvailable := len(out.Items) > 0
	for _, item := range out.Items {
		if !item.Estimate.Total.Available || !item.UsageKnown {
			allTotalsAvailable = false
		}
	}
	out.Complete = allTotalsAvailable && len(out.MissingUsageJobs) == 0 &&
		len(out.UnavailableProducers) == 0 && !out.Truncated
	sort.Strings(out.MissingUsageJobs)
	out.MissingUsageJobs = promotionNormalizeStrings(out.MissingUsageJobs)
	out.UnavailableProducers = comparisonSortCostUnavailable(out.UnavailableProducers)
	return out, gaps, jobProducerCount
}

func comparisonSortCostUnavailable(in []client.RevisionComparisonCostUnavailable) []client.RevisionComparisonCostUnavailable {
	out := append([]client.RevisionComparisonCostUnavailable{}, in...)
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Kind != out[j].Kind {
			return out[i].Kind < out[j].Kind
		}
		if out[i].ID != out[j].ID {
			return out[i].ID < out[j].ID
		}
		return out[i].Pipeline < out[j].Pipeline
	})
	return out
}

func comparisonUsageDelta(base, head client.RevisionComparisonCostSide, hasBase bool) client.RevisionComparisonUsageDelta {
	out := client.RevisionComparisonUsageDelta{}
	if !hasBase {
		out.Reason = "no_base"
		return out
	}
	if base.Complete && head.Complete {
		out.Available = true
		out.CPUSeconds = head.MeasuredUsage.CPUSeconds - base.MeasuredUsage.CPUSeconds
		out.GPUSeconds = head.MeasuredUsage.GPUSeconds - base.MeasuredUsage.GPUSeconds
		out.ExecutionSeconds = head.MeasuredUsage.ExecutionSeconds - base.MeasuredUsage.ExecutionSeconds
		out.WallSeconds = head.MeasuredUsage.WallSeconds - base.MeasuredUsage.WallSeconds
		out.IncrementalStorageBytes = head.MeasuredUsage.IncrementalStorageBytes - base.MeasuredUsage.IncrementalStorageBytes
		return out
	}
	switch {
	case !base.Complete && !head.Complete:
		out.Reason = "both_unavailable"
	case !base.Complete:
		out.Reason = "left_unavailable"
	default:
		out.Reason = "right_unavailable"
	}
	return out
}

func (d *daemon) buildComparisonCost(head, base *revisionComparisonSide, p revisionComparisonParams) client.RevisionComparisonCost {
	out := client.RevisionComparisonCost{
		Assumptions: p.assumptions,
		Notes:       costEstimateNotes(),
	}
	headSide, headGaps, headJobs := d.comparisonCostSide(head, p.assumptions)
	out.Head = headSide
	out.Gaps = append(out.Gaps, headGaps...)
	if headSide.Truncated {
		out.Truncated = true
	}
	var baseSide client.RevisionComparisonCostSide
	baseJobs := 0
	if base != nil {
		var baseGaps []client.DatasetGap
		baseSide, baseGaps, baseJobs = d.comparisonCostSide(base, p.assumptions)
		out.Base = &baseSide
		out.Gaps = append(out.Gaps, baseGaps...)
		if baseSide.Truncated {
			out.Truncated = true
		}
	}
	addEvidence := func(side client.RevisionComparisonCostSide) {
		for _, item := range side.Items {
			if item.JobID == "" {
				continue
			}
			v := url.Values{}
			v.Set("target", "job:"+item.JobID)
			out.Evidence = append(out.Evidence, comparisonEvidence("cost-estimate", item.JobID,
				"/api/v1/cost/estimate", v))
		}
		pipelines := []string{}
		for _, item := range side.Items {
			if item.Pipeline != "" {
				pipelines = append(pipelines, item.Pipeline)
			}
		}
		for _, pipeline := range promotionNormalizeStrings(pipelines) {
			v := url.Values{}
			v.Set("pipeline", pipeline)
			out.Evidence = append(out.Evidence, comparisonEvidence("usage", pipeline, "/api/v1/usage", v))
		}
	}
	addEvidence(headSide)
	if base != nil {
		addEvidence(baseSide)
	}

	out.Delta.Currency = p.assumptions.Currency
	if base == nil {
		out.Delta.Total = client.CostDelta{Available: false, Reason: "no_base"}
		out.Delta.CPUCompute = client.CostDelta{Available: false, Reason: "no_base"}
		out.Delta.GPUCompute = client.CostDelta{Available: false, Reason: "no_base"}
		out.Delta.Electricity = client.CostDelta{Available: false, Reason: "no_base"}
		out.Delta.Storage = client.CostDelta{Available: false, Reason: "no_base"}
		out.Delta.MeasuredUsage = comparisonUsageDelta(baseSide, headSide, false)
	} else {
		cmp := comparisonCostDeltaLines(baseSide.Estimate, headSide.Estimate)
		out.Delta.CostComparison = cmp
		out.Delta.Currency = p.assumptions.Currency
		out.Delta.MeasuredUsage = comparisonUsageDelta(baseSide, headSide, true)
	}

	switch {
	case base == nil:
		out.Status = client.RevisionComparisonStatusNotApplicable
		comparisonAppendReason(&out.RevisionComparisonAnswer, "no_base", "no base revision was resolved")
	case headJobs == 0 && baseJobs == 0:
		out.Status = client.RevisionComparisonStatusNotApplicable
		comparisonAppendReason(&out.RevisionComparisonAnswer, "no_producing_jobs", "neither revision has producing jobs with usage")
	case !headSide.Complete || !baseSide.Complete:
		out.Status = client.RevisionComparisonStatusUnknown
		comparisonAppendReason(&out.RevisionComparisonAnswer, "cost_evidence_incomplete", "usage or cost estimate evidence is unavailable or incomplete")
	case comparisonCostChanged(out.Delta):
		out.Status = client.RevisionComparisonStatusChanged
	default:
		out.Status = client.RevisionComparisonStatusUnchanged
	}
	comparisonFinalizeAnswer(&out.RevisionComparisonAnswer)
	return out
}

func comparisonCostChanged(delta client.RevisionComparisonCostDelta) bool {
	for _, d := range []client.CostDelta{delta.Total, delta.CPUCompute, delta.GPUCompute, delta.Electricity, delta.Storage} {
		if !d.Available || d.Amount != 0 {
			return true
		}
	}
	return delta.MeasuredUsage.CPUSeconds != 0 || delta.MeasuredUsage.GPUSeconds != 0 ||
		delta.MeasuredUsage.ExecutionSeconds != 0 || delta.MeasuredUsage.WallSeconds != 0 ||
		delta.MeasuredUsage.IncrementalStorageBytes != 0
}

// ---- Q7 promotion ----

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

func comparisonBoolText(v bool) string {
	if v {
		return "true"
	}
	return "false"
}

func comparisonReasonCodes(reasons []client.AssessmentReason) string {
	codes := []string{}
	for _, r := range reasons {
		if r.Code != "" {
			codes = append(codes, r.Code)
		}
	}
	return strings.Join(promotionNormalizeStrings(codes), ",")
}

func comparisonAssessmentChanges(base, head *client.AssessmentSummary) []client.RevisionComparisonAssessmentChange {
	out := []client.RevisionComparisonAssessmentChange{}
	if base == nil || head == nil {
		return out
	}
	type field struct {
		name string
		base string
		head string
	}
	fields := []field{
		{"available", comparisonBoolText(base.Available), comparisonBoolText(head.Available)},
		{"classification", base.Classification, head.Classification},
		{"origin", base.Origin, head.Origin},
		{"productionEligible", comparisonBoolText(base.ProductionEligible), comparisonBoolText(head.ProductionEligible)},
		{"reasons", comparisonReasonCodes(base.Reasons), comparisonReasonCodes(head.Reasons)},
	}
	for _, f := range fields {
		if f.base != f.head {
			out = append(out, client.RevisionComparisonAssessmentChange{Field: f.name, Base: f.base, Head: f.head})
		}
	}
	return out
}

func (d *daemon) buildComparisonPromotion(head, base *revisionComparisonSide, dest *client.RevisionComparisonDestinationPlan, p revisionComparisonParams) client.RevisionComparisonPromotion {
	headAssess := comparisonAssessmentSide(head)
	baseAssess := comparisonAssessmentSide(base)
	out := client.RevisionComparisonPromotion{
		Assessment:        client.RevisionComparisonAssessment{Base: baseAssess, Head: headAssess},
		AssessmentChanges: comparisonAssessmentChanges(baseAssess, headAssess),
		Destination:       dest,
	}
	if headAssess != nil {
		out.HeadClassification = headAssess.Classification
		out.HeadProductionEligible = headAssess.ProductionEligible
	}
	out.Evidence = append(out.Evidence, comparisonEvidence("provenance", head.resolved.Ref.Commit,
		"/api/v1/repos/"+url.PathEscape(head.resolved.Ref.Repo)+"/commits/"+url.PathEscape(head.resolved.Ref.Commit)+"/provenance", url.Values{}))
	if base != nil {
		out.Evidence = append(out.Evidence, comparisonEvidence("provenance", base.resolved.Ref.Commit,
			"/api/v1/repos/"+url.PathEscape(base.resolved.Ref.Repo)+"/commits/"+url.PathEscape(base.resolved.Ref.Commit)+"/provenance", url.Values{}))
	}
	if dest != nil {
		out.Evidence = append(out.Evidence, comparisonEvidence("promotion-plan", dest.PlanHash,
			"/api/v1/promotions/plan", url.Values{}))
		if dest.Applyable {
			comparisonAppendReason(&out.RevisionComparisonAnswer, "destination_applyable", comparisonDestinationApplyableReason)
		} else {
			comparisonAppendReason(&out.RevisionComparisonAnswer, "destination_blocked", comparisonDestinationBlockedReason)
		}
	}

	unknown := false
	if headAssess == nil {
		unknown = true
	} else if !headAssess.Available && !comparisonAssessmentExternal(headAssess) {
		unknown = true
		out.Gaps = append(out.Gaps, client.DatasetGap{
			Code: "assessment_unavailable", Subject: head.resolved.Ref.Commit,
			Message: "head revision assessment evidence is unavailable",
		})
	}
	if base != nil && baseAssess != nil && !baseAssess.Available && !comparisonAssessmentExternal(baseAssess) {
		unknown = true
		out.Gaps = append(out.Gaps, client.DatasetGap{
			Code: "assessment_unavailable", Subject: base.resolved.Ref.Commit,
			Message: "base revision assessment evidence is unavailable",
		})
	}
	switch {
	case comparisonAssessmentExternal(headAssess):
		out.Status = client.RevisionComparisonStatusNotApplicable
		comparisonAppendReason(&out.RevisionComparisonAnswer, "external_unassessed", "head revision has no producing job and is not assessed")
	case unknown || headAssess == nil || !headAssess.Available:
		out.Status = client.RevisionComparisonStatusUnknown
		comparisonAppendReason(&out.RevisionComparisonAnswer, "assessment_unavailable", "revision assessment evidence is unavailable")
	case headAssess.Classification == assessment.ClassificationProductionReady && headAssess.ProductionEligible:
		out.Status = client.RevisionComparisonStatusEligible
	default:
		out.Status = client.RevisionComparisonStatusBlocked
	}
	comparisonFinalizeAnswer(&out.RevisionComparisonAnswer)
	return out
}

// ---- Q8 downstream ----

const comparisonImpactIncompleteWarningMarker = "has no stored input definition and was skipped"

func comparisonDownstreamSide(d *daemon, side *revisionComparisonSide, p revisionComparisonParams) (client.RevisionComparisonDownstreamSide, []client.DatasetGap, bool, bool) {
	out := client.RevisionComparisonDownstreamSide{
		Revision:          side.resolved.Ref,
		EffectiveBranch:   datasetEffectiveBranch(side.resolved.Ref.Branch),
		AffectedPipelines: []client.ImpactPipeline{},
		AffectedBranches:  []string{},
		Warnings:          []string{},
	}
	impact, err := d.datasetImpactForResolved(side.resolved, p.jobsLimit)
	if err != nil {
		return out, []client.DatasetGap{{
			Code: "impact_unavailable", Subject: side.resolved.Ref.Commit,
			Message: fmt.Sprintf("downstream impact is unavailable: %v", err),
		}}, false, true
	}
	out.Summary = impact.Summary
	if impact.AffectedPipelines != nil {
		out.AffectedPipelines = impact.AffectedPipelines
	}
	if impact.AffectedBranches != nil {
		out.AffectedBranches = impact.AffectedBranches
	}
	if impact.Warnings != nil {
		out.Warnings = impact.Warnings
	}
	gaps := []client.DatasetGap{}
	incomplete := false
	for _, pipeline := range out.AffectedPipelines {
		if pipeline.JobsTruncated {
			out.Truncated = true
			gaps = append(gaps, client.DatasetGap{
				Code: "impact_jobs_truncated", Subject: pipeline.Pipeline,
				Message: fmt.Sprintf("affected job listing for pipeline %s was truncated at %d jobs", pipeline.Pipeline, p.jobsLimit),
			})
		}
	}
	for _, w := range out.Warnings {
		if strings.Contains(w, comparisonImpactIncompleteWarningMarker) {
			incomplete = true
			gaps = append(gaps, client.DatasetGap{
				Code: "incomplete_pipeline_definition", Subject: side.resolved.Ref.Commit,
				Message: w,
			})
		}
	}
	return out, gaps, out.Truncated, incomplete
}

func comparisonImpactSet(pipelines []client.ImpactPipeline) []string {
	names := make([]string, 0, len(pipelines))
	for _, p := range pipelines {
		names = append(names, p.Pipeline)
	}
	return comparisonSortedSet(names)
}

func (d *daemon) buildComparisonDownstream(head, base *revisionComparisonSide, dest *client.RevisionComparisonDestinationPlan, p revisionComparisonParams) client.RevisionComparisonDownstream {
	out := client.RevisionComparisonDownstream{
		Delta: client.RevisionComparisonDownstreamDelta{
			PipelinesAdded:    []string{},
			PipelinesRemoved:  []string{},
			PipelinesRetained: []string{},
			BranchesAdded:     []string{},
			BranchesRemoved:   []string{},
			BranchesRetained:  []string{},
		},
	}
	headSide, headGaps, _, headIncomplete := comparisonDownstreamSide(d, head, p)
	out.Head = headSide
	out.Gaps = append(out.Gaps, headGaps...)
	if headSide.Truncated {
		out.Truncated = true
	}
	impactValues := func(resolved datasetResolvedRevision) url.Values {
		v := url.Values{}
		v.Set("repo", resolved.Ref.Repo)
		v.Set("ref", resolved.Ref.Commit)
		v.Set("jobsLimit", strconv.Itoa(p.jobsLimit))
		return v
	}
	addSideEvidence := func(resolved datasetResolvedRevision) {
		v := impactValues(resolved)
		out.Evidence = append(out.Evidence, comparisonEvidence("impact", resolved.Ref.Commit,
			"/api/v1/datasets/impact", v))
		out.Evidence = append(out.Evidence, comparisonEvidence("consumers", resolved.Ref.Commit,
			"/api/v1/datasets/consumers", v))
	}
	addSideEvidence(head.resolved)
	var baseSide client.RevisionComparisonDownstreamSide
	baseIncomplete := false
	if base != nil {
		var baseGaps []client.DatasetGap
		baseSide, baseGaps, _, baseIncomplete = comparisonDownstreamSide(d, base, p)
		out.Base = &baseSide
		out.Gaps = append(out.Gaps, baseGaps...)
		if baseSide.Truncated {
			out.Truncated = true
		}
		addSideEvidence(base.resolved)
	}
	if dest != nil {
		out.Destination = &client.RevisionComparisonDownstreamDestination{
			Repo:           dest.Repo,
			Branch:         dest.Branch,
			Summary:        dest.DownstreamSummary,
			DeliveryAction: dest.Delivery.Action,
			DeliveryReason: dest.Delivery.Reason,
			Notify:         dest.Delivery.Notify,
		}
		out.Evidence = append(out.Evidence, comparisonEvidence("promotion-plan", dest.PlanHash,
			"/api/v1/promotions/plan", url.Values{}))
	}

	if base != nil {
		basePipes := comparisonImpactSet(baseSide.AffectedPipelines)
		headPipes := comparisonImpactSet(headSide.AffectedPipelines)
		out.Delta.PipelinesAdded = comparisonSetDifference(headPipes, basePipes)
		out.Delta.PipelinesRemoved = comparisonSetDifference(basePipes, headPipes)
		out.Delta.PipelinesRetained = comparisonSetIntersection(basePipes, headPipes)
		baseBranches := comparisonSortedSet(baseSide.AffectedBranches)
		headBranches := comparisonSortedSet(headSide.AffectedBranches)
		out.Delta.BranchesAdded = comparisonSetDifference(headBranches, baseBranches)
		out.Delta.BranchesRemoved = comparisonSetDifference(baseBranches, headBranches)
		out.Delta.BranchesRetained = comparisonSetIntersection(baseBranches, headBranches)
		out.Delta.AffectedJobsDelta = headSide.Summary.AffectedJobs - baseSide.Summary.AffectedJobs
		out.Delta.SameEffectiveBranch = baseSide.Revision.Repo == headSide.Revision.Repo &&
			baseSide.EffectiveBranch == headSide.EffectiveBranch
		out.Delta.StaticPipelineSetsEqual = len(out.Delta.PipelinesAdded) == 0 && len(out.Delta.PipelinesRemoved) == 0
		if out.Delta.SameEffectiveBranch {
			out.Delta.Note = comparisonBranchScopedConsumerNote
			comparisonAppendReason(&out.RevisionComparisonAnswer, "branch_scoped_consumer_matching", comparisonBranchScopedConsumerNote)
		}
	}

	incomplete := headIncomplete || baseIncomplete || out.Truncated || len(out.Gaps) > 0
	switch {
	case incomplete:
		out.Status = client.RevisionComparisonStatusUnknown
		comparisonAppendReason(&out.RevisionComparisonAnswer, "downstream_evidence_incomplete", "downstream impact evidence is unavailable, truncated, or incomplete")
	case len(headSide.AffectedPipelines) > 0:
		out.Status = client.RevisionComparisonStatusAffected
	default:
		out.Status = client.RevisionComparisonStatusNone
	}
	comparisonFinalizeAnswer(&out.RevisionComparisonAnswer)
	return out
}
