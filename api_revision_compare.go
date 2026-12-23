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
	"sandman/internal/revision"
	"sandman/internal/store"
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
	headProf := d.comparisonProfile(comparisonDatasetResolved(head.Resolved), p.maxFiles, p.maxRows, p.maxBytes)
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
	out.Evidence = append(out.Evidence, revision.Evidence("profile", head.Resolved.Ref.Commit,
		"/api/v1/datasets/profile", evidenceValues(comparisonDatasetResolved(head.Resolved))))
	var baseProf comparisonProfileResult
	if base != nil {
		baseProf = d.comparisonProfile(comparisonDatasetResolved(base.Resolved), p.maxFiles, p.maxRows, p.maxBytes)
		out.Base = &baseProf.side
		out.Gaps = append(out.Gaps, baseProf.gaps...)
		if baseProf.truncated {
			out.Truncated = true
		}
		out.Evidence = append(out.Evidence, revision.Evidence("profile", base.Resolved.Ref.Commit,
			"/api/v1/datasets/profile", evidenceValues(comparisonDatasetResolved(base.Resolved))))
		_, delta, deltaGaps, deltaTrunc := comparisonSchemaSide(baseProf, headProf)
		out.Delta = delta
		out.Gaps = append(out.Gaps, deltaGaps...)
		if deltaTrunc {
			out.Truncated = true
		}
	}

	if base == nil {
		out.Status = client.RevisionComparisonStatusNotApplicable
		revision.AppendReason(&out.RevisionComparisonAnswer, "no_base", "no base revision was resolved")
		revision.FinalizeAnswer(&out.RevisionComparisonAnswer)
		return out
	}
	headTabular := out.Head.Summary.TabularFiles
	baseTabular := 0
	if out.Base != nil {
		baseTabular = out.Base.Summary.TabularFiles
	}
	if !baseProf.viewOK || !headProf.viewOK {
		out.Status = client.RevisionComparisonStatusUnknown
		revision.AppendReason(&out.RevisionComparisonAnswer, "profile_unavailable", "revision profile view is unavailable")
	} else if headTabular == 0 && baseTabular == 0 {
		out.Status = client.RevisionComparisonStatusNotApplicable
		revision.AppendReason(&out.RevisionComparisonAnswer, "no_tabular_files", "neither revision has CSV/TSV tabular files to compare")
	} else if out.Truncated || len(out.Gaps) > 0 {
		out.Status = client.RevisionComparisonStatusUnknown
		revision.AppendReason(&out.RevisionComparisonAnswer, "profile_incomplete", "schema profiling evidence is incomplete or truncated")
	} else if comparisonSchemaChanged(out.Delta) {
		out.Status = client.RevisionComparisonStatusChanged
	} else {
		out.Status = client.RevisionComparisonStatusUnchanged
	}
	revision.FinalizeAnswer(&out.RevisionComparisonAnswer)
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
	doc, _, err := d.datasetQualityForResolved(comparisonDatasetResolved(side.Resolved), p.jobsLimit, comparisonQualityEvaluationsLimit)
	if err != nil {
		gap := client.DatasetGap{
			Code: "quality_unavailable", Subject: side.Resolved.Ref.Commit,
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
		out.Evidence = append(out.Evidence, revision.Evidence("quality", resolved.Ref.Commit,
			"/api/v1/datasets/quality", qualityValues(resolved)))
		for _, pj := range doc.ProducerJobs {
			if pj.JobID != "" && pj.Quality.ReportAvailable {
				out.Evidence = append(out.Evidence, revision.Evidence("job-quality", pj.JobID,
					"/api/v1/jobs/"+url.PathEscape(pj.JobID)+"/quality", url.Values{}))
			}
		}
		for _, ev := range doc.ContractEvaluations {
			if ev.EvaluationID != "" {
				out.Evidence = append(out.Evidence, revision.Evidence("contract-evaluation", ev.EvaluationID,
					"/api/v1/contracts/evaluations/"+url.PathEscape(ev.EvaluationID), url.Values{}))
			}
		}
	}
	addSideEvidence(comparisonDatasetResolved(head.Resolved), headDoc)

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
		addSideEvidence(comparisonDatasetResolved(base.Resolved), baseDoc)
	}
	if base == nil {
		out.Status = client.RevisionComparisonStatusNotApplicable
		revision.AppendReason(&out.RevisionComparisonAnswer, "no_base", "no base revision was resolved")
		revision.FinalizeAnswer(&out.RevisionComparisonAnswer)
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
		revision.AppendReason(&out.RevisionComparisonAnswer, "quality_evidence_incomplete", "quality or contract evidence is unavailable or truncated")
	case noEvidence:
		out.Status = client.RevisionComparisonStatusNotApplicable
		revision.AppendReason(&out.RevisionComparisonAnswer, "no_quality_evidence", "neither revision has quality policy or contract evidence")
	case out.Delta.OutcomeChanged || anyProducerChange || anyContractChange ||
		out.Delta.FindingsDelta != (client.RevisionComparisonQualityFindingDelta{}):
		out.Status = client.RevisionComparisonStatusChanged
	default:
		out.Status = client.RevisionComparisonStatusUnchanged
	}
	revision.FinalizeAnswer(&out.RevisionComparisonAnswer)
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
	if !side.ProvOK {
		gaps = append(gaps, client.DatasetGap{
			Code: "provenance_unavailable", Subject: side.Resolved.Ref.Commit,
			Message: "revision provenance is unavailable; producer cost evidence cannot be resolved",
		})
		out.Estimate = costUnavailableBreakdown("provenance_unavailable")
		return out, gaps, 0
	}
	producers := side.Prov.Producers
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
			Code: "cost_producers_truncated", Subject: side.Resolved.Ref.Commit,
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
			Revision: side.Resolved.Ref.Commit,
		}
		rec, recOK := side.Jobs[p.JobID]
		var item client.CostEstimateItem
		if !recOK {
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
				Code: "cost_items_truncated", Subject: side.Resolved.Ref.Commit,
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
			out.Evidence = append(out.Evidence, revision.Evidence("cost-estimate", item.JobID,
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
			out.Evidence = append(out.Evidence, revision.Evidence("usage", pipeline, "/api/v1/usage", v))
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
		revision.AppendReason(&out.RevisionComparisonAnswer, "no_base", "no base revision was resolved")
	case headJobs == 0 && baseJobs == 0:
		out.Status = client.RevisionComparisonStatusNotApplicable
		revision.AppendReason(&out.RevisionComparisonAnswer, "no_producing_jobs", "neither revision has producing jobs with usage")
	case !headSide.Complete || !baseSide.Complete:
		out.Status = client.RevisionComparisonStatusUnknown
		revision.AppendReason(&out.RevisionComparisonAnswer, "cost_evidence_incomplete", "usage or cost estimate evidence is unavailable or incomplete")
	case comparisonCostChanged(out.Delta):
		out.Status = client.RevisionComparisonStatusChanged
	default:
		out.Status = client.RevisionComparisonStatusUnchanged
	}
	revision.FinalizeAnswer(&out.RevisionComparisonAnswer)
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
	out.Evidence = append(out.Evidence, revision.Evidence("provenance", head.Resolved.Ref.Commit,
		"/api/v1/repos/"+url.PathEscape(head.Resolved.Ref.Repo)+"/commits/"+url.PathEscape(head.Resolved.Ref.Commit)+"/provenance", url.Values{}))
	if base != nil {
		out.Evidence = append(out.Evidence, revision.Evidence("provenance", base.Resolved.Ref.Commit,
			"/api/v1/repos/"+url.PathEscape(base.Resolved.Ref.Repo)+"/commits/"+url.PathEscape(base.Resolved.Ref.Commit)+"/provenance", url.Values{}))
	}
	if dest != nil {
		out.Evidence = append(out.Evidence, revision.Evidence("promotion-plan", dest.PlanHash,
			"/api/v1/promotions/plan", url.Values{}))
		if dest.Applyable {
			revision.AppendReason(&out.RevisionComparisonAnswer, "destination_applyable", comparisonDestinationApplyableReason)
		} else {
			revision.AppendReason(&out.RevisionComparisonAnswer, "destination_blocked", comparisonDestinationBlockedReason)
		}
	}

	unknown := false
	if headAssess == nil {
		unknown = true
	} else if !headAssess.Available && !revision.AssessmentExternal(headAssess) {
		unknown = true
		out.Gaps = append(out.Gaps, client.DatasetGap{
			Code: "assessment_unavailable", Subject: head.Resolved.Ref.Commit,
			Message: "head revision assessment evidence is unavailable",
		})
	}
	if base != nil && baseAssess != nil && !baseAssess.Available && !revision.AssessmentExternal(baseAssess) {
		unknown = true
		out.Gaps = append(out.Gaps, client.DatasetGap{
			Code: "assessment_unavailable", Subject: base.Resolved.Ref.Commit,
			Message: "base revision assessment evidence is unavailable",
		})
	}
	switch {
	case revision.AssessmentExternal(headAssess):
		out.Status = client.RevisionComparisonStatusNotApplicable
		revision.AppendReason(&out.RevisionComparisonAnswer, "external_unassessed", "head revision has no producing job and is not assessed")
	case unknown || headAssess == nil || !headAssess.Available:
		out.Status = client.RevisionComparisonStatusUnknown
		revision.AppendReason(&out.RevisionComparisonAnswer, "assessment_unavailable", "revision assessment evidence is unavailable")
	case headAssess.Classification == assessment.ClassificationProductionReady && headAssess.ProductionEligible:
		out.Status = client.RevisionComparisonStatusEligible
	default:
		out.Status = client.RevisionComparisonStatusBlocked
	}
	revision.FinalizeAnswer(&out.RevisionComparisonAnswer)
	return out
}

// ---- Q8 downstream ----

const comparisonImpactIncompleteWarningMarker = "has no stored input definition and was skipped"

func comparisonDownstreamSide(d *daemon, side *revisionComparisonSide, p revisionComparisonParams) (client.RevisionComparisonDownstreamSide, []client.DatasetGap, bool, bool) {
	out := client.RevisionComparisonDownstreamSide{
		Revision:          side.Resolved.Ref,
		EffectiveBranch:   datasetEffectiveBranch(side.Resolved.Ref.Branch),
		AffectedPipelines: []client.ImpactPipeline{},
		AffectedBranches:  []string{},
		Warnings:          []string{},
	}
	impact, err := d.datasetImpactForResolved(comparisonDatasetResolved(side.Resolved), p.jobsLimit)
	if err != nil {
		return out, []client.DatasetGap{{
			Code: "impact_unavailable", Subject: side.Resolved.Ref.Commit,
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
				Code: "incomplete_pipeline_definition", Subject: side.Resolved.Ref.Commit,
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
	return revision.SortedSet(names)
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
		out.Evidence = append(out.Evidence, revision.Evidence("impact", resolved.Ref.Commit,
			"/api/v1/datasets/impact", v))
		out.Evidence = append(out.Evidence, revision.Evidence("consumers", resolved.Ref.Commit,
			"/api/v1/datasets/consumers", v))
	}
	addSideEvidence(comparisonDatasetResolved(head.Resolved))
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
		addSideEvidence(comparisonDatasetResolved(base.Resolved))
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
		out.Evidence = append(out.Evidence, revision.Evidence("promotion-plan", dest.PlanHash,
			"/api/v1/promotions/plan", url.Values{}))
	}

	if base != nil {
		basePipes := comparisonImpactSet(baseSide.AffectedPipelines)
		headPipes := comparisonImpactSet(headSide.AffectedPipelines)
		out.Delta.PipelinesAdded = revision.SetDifference(headPipes, basePipes)
		out.Delta.PipelinesRemoved = revision.SetDifference(basePipes, headPipes)
		out.Delta.PipelinesRetained = revision.SetIntersection(basePipes, headPipes)
		baseBranches := revision.SortedSet(baseSide.AffectedBranches)
		headBranches := revision.SortedSet(headSide.AffectedBranches)
		out.Delta.BranchesAdded = revision.SetDifference(headBranches, baseBranches)
		out.Delta.BranchesRemoved = revision.SetDifference(baseBranches, headBranches)
		out.Delta.BranchesRetained = revision.SetIntersection(baseBranches, headBranches)
		out.Delta.AffectedJobsDelta = headSide.Summary.AffectedJobs - baseSide.Summary.AffectedJobs
		out.Delta.SameEffectiveBranch = baseSide.Revision.Repo == headSide.Revision.Repo &&
			baseSide.EffectiveBranch == headSide.EffectiveBranch
		out.Delta.StaticPipelineSetsEqual = len(out.Delta.PipelinesAdded) == 0 && len(out.Delta.PipelinesRemoved) == 0
		if out.Delta.SameEffectiveBranch {
			out.Delta.Note = comparisonBranchScopedConsumerNote
			revision.AppendReason(&out.RevisionComparisonAnswer, "branch_scoped_consumer_matching", comparisonBranchScopedConsumerNote)
		}
	}

	incomplete := headIncomplete || baseIncomplete || out.Truncated || len(out.Gaps) > 0
	switch {
	case incomplete:
		out.Status = client.RevisionComparisonStatusUnknown
		revision.AppendReason(&out.RevisionComparisonAnswer, "downstream_evidence_incomplete", "downstream impact evidence is unavailable, truncated, or incomplete")
	case len(headSide.AffectedPipelines) > 0:
		out.Status = client.RevisionComparisonStatusAffected
	default:
		out.Status = client.RevisionComparisonStatusNone
	}
	revision.FinalizeAnswer(&out.RevisionComparisonAnswer)
	return out
}
