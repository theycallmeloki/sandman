package revision

import (
	"fmt"
	"net/url"

	"sandman/client"
)

// DiffSource supplies the bounded deterministic diff summary for one
// revision pair. The daemon adapter pins the diff page bounds.
type DiffSource interface {
	Diff(fromRepo, fromRef, toRepo, toRef string) (client.DatasetDiff, error)
}

// RecordDiffSource supplies the optional additive bounded keyed CSV record
// comparison for one explicit path/key across the resolved base and head
// commits. It is consulted only when CompareParams.RecordDiff is set.
type RecordDiffSource interface {
	RecordDiff(baseRepo, baseCommit, headRepo, headCommit string, req RecordDiffRequest) (client.RecordDiff, error)
}

// ApplyRecordDiff attaches the additive record comparison to the Q1 answer.
// Incomplete record evidence adds an explicit answer gap so the top-level
// comparison complete flag is truthful; the file-level whatChanged status is
// unchanged by record content.
func ApplyRecordDiff(out client.RevisionComparisonWhatChanged, base, head *Side, req RecordDiffRequest, source RecordDiffSource) client.RevisionComparisonWhatChanged {
	norm, err := NormalizeRecordDiffRequest(req)
	if err != nil {
		rd := client.RecordDiff{
			SchemaVersion:  client.RecordDiffSchemaVersion,
			Path:           req.Path,
			KeyColumn:      req.Key,
			Bounds:         recordDiffBounds(req),
			Added:          []client.RecordDiffEntry{},
			Removed:        []client.RecordDiffEntry{},
			Modified:       []client.RecordDiffChange{},
			LargestChanges: []client.RecordDiffChange{},
			Reasons: []client.RecordDiffReason{{
				Code: "invalid_request", Message: err.Error(), Count: 1,
			}},
		}
		out.RecordDiff = &rd
		return appendRecordDiffGap(out)
	}
	req = norm
	if base == nil {
		rd := client.RecordDiff{
			SchemaVersion:  client.RecordDiffSchemaVersion,
			Path:           req.Path,
			KeyColumn:      req.Key,
			HeadFound:      false,
			Bounds:         recordDiffBounds(req),
			Added:          []client.RecordDiffEntry{},
			Removed:        []client.RecordDiffEntry{},
			Modified:       []client.RecordDiffChange{},
			LargestChanges: []client.RecordDiffChange{},
			Reasons: []client.RecordDiffReason{{
				Code: "no_base", Message: "no base revision was resolved for record comparison", Count: 1,
			}},
		}
		out.RecordDiff = &rd
		return appendRecordDiffGap(out)
	}
	if source == nil {
		rd := client.RecordDiff{
			SchemaVersion:  client.RecordDiffSchemaVersion,
			Path:           req.Path,
			KeyColumn:      req.Key,
			BaseFound:      true,
			HeadFound:      true,
			Bounds:         recordDiffBounds(req),
			Added:          []client.RecordDiffEntry{},
			Removed:        []client.RecordDiffEntry{},
			Modified:       []client.RecordDiffChange{},
			LargestChanges: []client.RecordDiffChange{},
			Reasons: []client.RecordDiffReason{{
				Code: "unavailable", Message: "record comparison source is unavailable", Count: 1,
			}},
		}
		out.RecordDiff = &rd
		return appendRecordDiffGap(out)
	}
	rd, err := source.RecordDiff(base.Resolved.Ref.Repo, base.Resolved.Ref.Commit, head.Resolved.Ref.Repo, head.Resolved.Ref.Commit, req)
	if err != nil {
		rd = client.RecordDiff{
			SchemaVersion:  client.RecordDiffSchemaVersion,
			Path:           req.Path,
			KeyColumn:      req.Key,
			BaseFound:      true,
			HeadFound:      true,
			Bounds:         recordDiffBounds(req),
			Added:          []client.RecordDiffEntry{},
			Removed:        []client.RecordDiffEntry{},
			Modified:       []client.RecordDiffChange{},
			LargestChanges: []client.RecordDiffChange{},
			Reasons: []client.RecordDiffReason{{
				Code: "unavailable", Message: fmt.Sprintf("record comparison is unavailable: %v", err), Count: 1,
			}},
		}
	}
	out.RecordDiff = &rd
	if !rd.Complete {
		return appendRecordDiffGap(out)
	}
	return out
}

func appendRecordDiffGap(out client.RevisionComparisonWhatChanged) client.RevisionComparisonWhatChanged {
	code := "record_diff_incomplete"
	if out.RecordDiff != nil && len(out.RecordDiff.Reasons) > 0 {
		code = out.RecordDiff.Reasons[0].Code
	}
	out.Gaps = append(out.Gaps, client.DatasetGap{
		Code:    "record_diff_incomplete",
		Subject: out.RecordDiff.Path,
		Message: fmt.Sprintf("record comparison is incomplete (%s); changes cover only successfully read records", code),
	})
	out.Complete = false
	return out
}

// BuildWhatChanged derives the Q1 what-changed answer from the bounded diff
// summary and pins the diff/changed-files evidence targets.
func BuildWhatChanged(head, base *Side, source DiffSource) client.RevisionComparisonWhatChanged {
	out := client.RevisionComparisonWhatChanged{
		RenameDetection: "none",
	}
	if base == nil {
		out.Status = client.RevisionComparisonStatusNotApplicable
		AppendReason(&out.RevisionComparisonAnswer, "no_base", "no base revision was resolved")
		FinalizeAnswer(&out.RevisionComparisonAnswer)
		return out
	}
	diffTarget := url.Values{}
	diffTarget.Set("fromRepo", head.Resolved.Ref.Repo)
	diffTarget.Set("fromRef", base.Resolved.Ref.Commit)
	diffTarget.Set("toRepo", head.Resolved.Ref.Repo)
	diffTarget.Set("toRef", head.Resolved.Ref.Commit)
	out.Evidence = append(out.Evidence,
		Evidence("diff", base.Resolved.Ref.Commit+".."+head.Resolved.Ref.Commit, "/api/v1/datasets/diff", diffTarget))
	changedTarget := url.Values{}
	changedTarget.Set("repo", head.Resolved.Ref.Repo)
	changedTarget.Set("ref", head.Resolved.Ref.Commit)
	changedTarget.Set("base", base.Resolved.Ref.Commit)
	out.Evidence = append(out.Evidence,
		Evidence("changed-files", head.Resolved.Ref.Commit, "/api/v1/datasets/changed-files", changedTarget))

	diff, err := source.Diff(head.Resolved.Ref.Repo, base.Resolved.Ref.Commit, head.Resolved.Ref.Repo, head.Resolved.Ref.Commit)
	if err != nil {
		out.Status = client.RevisionComparisonStatusUnknown
		out.Gaps = append(out.Gaps, client.DatasetGap{
			Code: "view_unavailable", Subject: head.Resolved.Ref.Commit,
			Message: fmt.Sprintf("revision diff could not be resolved: %v", err),
		})
		AppendReason(&out.RevisionComparisonAnswer, "diff_unavailable", "revision file diff evidence is unavailable")
		FinalizeAnswer(&out.RevisionComparisonAnswer)
		return out
	}
	out.Summary = diff.Summary
	if diff.Summary.TotalChanges > 0 {
		out.Status = client.RevisionComparisonStatusChanged
	} else {
		out.Status = client.RevisionComparisonStatusUnchanged
	}
	FinalizeAnswer(&out.RevisionComparisonAnswer)
	return out
}

// FinalizeComparison derives the deterministic top-level summary from the
// eight answers: sorted deduplicated gap union, truncation union, and
// complete only when there are no gaps and nothing was truncated.
func FinalizeComparison(out client.RevisionComparison) client.RevisionComparison {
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
	out.Gaps = NormalizeGaps(gaps)
	out.Truncated = truncated
	out.Complete = len(out.Gaps) == 0 && !out.Truncated
	return out
}

// AssembleComparison builds the top-level comparison document from one
// resolved pair, bounds, loaded sides, and the eight derived answers.
func AssembleComparison(pair ResolvedPair, bounds client.RevisionComparisonBounds, head, base *Side, answers client.RevisionComparisonAnswers) client.RevisionComparison {
	out := client.RevisionComparison{
		SchemaVersion: client.RevisionComparisonSchemaVersion,
		Head:          pair.Head.Ref,
		BaseSource:    pair.BaseSource,
		Bounds:        bounds,
		Assessment: client.RevisionComparisonAssessment{
			Base: comparisonAssessmentSide(base),
			Head: comparisonAssessmentSide(head),
		},
		Answers: answers,
		Gaps:    []client.DatasetGap{},
	}
	if base != nil {
		baseCopy := base.Resolved.Ref
		out.Base = &baseCopy
	}
	return FinalizeComparison(out)
}

// SourceFactory creates one narrow side source per comparison side.
type SourceFactory interface {
	NewSource() Source
}

// DestinationPlanner builds the optional compact destination plan projection
// through the existing promotion plan builder.
type DestinationPlanner interface {
	DestinationPlan(head client.DatasetRevisionRef, rawDestination string) (*client.RevisionComparisonDestinationPlan, error)
}

// DestinationResolution carries an optional destination plan already resolved
// once by a caller (such as the investigation journey) so comparison answers
// consume the shared result instead of resolving/planning the destination a
// second time. A nil Plan means the destination was resolved but is currently
// unavailable; comparison answers stay historical and omit destination plans.
type DestinationResolution struct {
	Raw  string
	Plan *client.RevisionComparisonDestinationPlan
}

// CompareParams carries the resolved HTTP/CLI request parameters for one
// unified revision comparison.
type CompareParams struct {
	Repo                    string
	Ref                     string
	Base                    string
	Destination             string
	JobsLimit               int
	MaxFiles                int
	MaxRows                 int
	MaxBytes                int
	QualityEvaluationsLimit int
	Assumptions             client.CostAssumptions
	// RecordDiff optionally requests the additive bounded keyed CSV record
	// comparison. Nil leaves the comparison document unchanged.
	RecordDiff *RecordDiffRequest
	// ResolvedDestination, when non-nil, supplies the destination resolution
	// already performed by the caller and suppresses the Destination port.
	ResolvedDestination *DestinationResolution
}

// ComparePorts are the narrow daemon ports used by one comparison.
type ComparePorts struct {
	Resolver    Resolver
	Sources     SourceFactory
	Diff        DiffSource
	Commits     CommitChecker
	Profile     SchemaProfiler
	Quality     QualitySource
	Cost        CostPort
	Impact      ImpactSource
	Destination DestinationPlanner
	RecordDiff  RecordDiffSource
}

// Compare resolves one base/head revision pair, loads both sides through the
// narrow source port, derives all eight answers, and assembles the finalized
// deterministic comparison document.
func Compare(p CompareParams, ports ComparePorts) (client.RevisionComparison, error) {
	pair, err := ResolvePair(ports.Resolver, p.Repo, p.Ref, p.Base)
	if err != nil {
		return client.RevisionComparison{}, err
	}
	return CompareResolved(p, pair, ports)
}

// CompareResolved derives the comparison document over an immutable pair the
// caller resolved once. No branch or ref is re-resolved here, so concurrent
// branch movement cannot mix revisions across comparison answers.
func CompareResolved(p CompareParams, pair ResolvedPair, ports ComparePorts) (client.RevisionComparison, error) {
	head := LoadSide(ports.Sources.NewSource(), pair.Head)
	var base *Side
	if pair.Base != nil {
		base = LoadSide(ports.Sources.NewSource(), *pair.Base)
	}
	var destPlan *client.RevisionComparisonDestinationPlan
	if p.ResolvedDestination != nil {
		destPlan = p.ResolvedDestination.Plan
	} else if p.Destination != "" {
		var err error
		destPlan, err = ports.Destination.DestinationPlan(pair.Head.Ref, p.Destination)
		if err != nil {
			return client.RevisionComparison{}, err
		}
	}
	whatChanged := BuildWhatChanged(head, base, ports.Diff)
	if p.RecordDiff != nil {
		whatChanged = ApplyRecordDiff(whatChanged, base, head, *p.RecordDiff, ports.RecordDiff)
	}
	answers := client.RevisionComparisonAnswers{
		WhatChanged: whatChanged,
		Inputs:      BuildInputs(head, base, p.JobsLimit, ports.Commits),
		Pipeline:    BuildPipeline(head, base, p.JobsLimit),
		Schema:      BuildSchema(head, base, ports.Profile, p.MaxFiles, p.MaxRows, p.MaxBytes),
		Quality:     BuildQuality(head, base, p.JobsLimit, p.QualityEvaluationsLimit, ports.Quality),
		Cost:        BuildCost(head, base, p.Assumptions, ports.Cost),
		Promotion:   BuildPromotion(head, base, destPlan),
		Downstream:  BuildDownstream(head, base, destPlan, p.JobsLimit, ports.Impact),
	}
	bounds := client.RevisionComparisonBounds{
		JobsLimit: p.JobsLimit,
		MaxFiles:  p.MaxFiles,
		MaxRows:   p.MaxRows,
		MaxBytes:  p.MaxBytes,
	}
	return AssembleComparison(pair, bounds, head, base, answers), nil
}
