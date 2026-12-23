package revision

import (
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"sandman/client"
)

const (
	// BranchScopedConsumerNote explains why static pipeline-set equality on
	// the same branch is not sufficient to conclude identical consumers.
	BranchScopedConsumerNote = "consumer matching is repository+branch scoped; identical pipeline sets on the same branch can still consume different revision commits"
	// ImpactIncompleteWarningMarker identifies impact warnings emitted for
	// pipelines with no stored input definition.
	ImpactIncompleteWarningMarker = "has no stored input definition and was skipped"
)

// ImpactSource is the narrow daemon port exposing downstream impact and
// effective-branch derivation.
type ImpactSource interface {
	Impact(resolved ResolvedRevision, jobsLimit int) (client.DatasetImpact, error)
	EffectiveBranch(branch string) string
}

func comparisonDownstreamSide(side *Side, jobsLimit int, source ImpactSource) (client.RevisionComparisonDownstreamSide, []client.DatasetGap, bool, bool) {
	out := client.RevisionComparisonDownstreamSide{
		Revision:          side.Resolved.Ref,
		EffectiveBranch:   source.EffectiveBranch(side.Resolved.Ref.Branch),
		AffectedPipelines: []client.ImpactPipeline{},
		AffectedBranches:  []string{},
		Warnings:          []string{},
	}
	impact, err := source.Impact(side.Resolved, jobsLimit)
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
				Message: fmt.Sprintf("affected job listing for pipeline %s was truncated at %d jobs", pipeline.Pipeline, jobsLimit),
			})
		}
	}
	for _, w := range out.Warnings {
		if strings.Contains(w, ImpactIncompleteWarningMarker) {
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
	return SortedSet(names)
}

// BuildDownstream derives the Q8 downstream impact comparison over head and
// optional base sides plus an optional destination plan projection.
func BuildDownstream(head, base *Side, dest *client.RevisionComparisonDestinationPlan, jobsLimit int, source ImpactSource) client.RevisionComparisonDownstream {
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
	headSide, headGaps, _, headIncomplete := comparisonDownstreamSide(head, jobsLimit, source)
	out.Head = headSide
	out.Gaps = append(out.Gaps, headGaps...)
	if headSide.Truncated {
		out.Truncated = true
	}
	impactValues := func(resolved ResolvedRevision) url.Values {
		v := url.Values{}
		v.Set("repo", resolved.Ref.Repo)
		v.Set("ref", resolved.Ref.Commit)
		v.Set("jobsLimit", strconv.Itoa(jobsLimit))
		return v
	}
	addSideEvidence := func(resolved ResolvedRevision) {
		v := impactValues(resolved)
		out.Evidence = append(out.Evidence, Evidence("impact", resolved.Ref.Commit,
			"/api/v1/datasets/impact", v))
		out.Evidence = append(out.Evidence, Evidence("consumers", resolved.Ref.Commit,
			"/api/v1/datasets/consumers", v))
	}
	addSideEvidence(head.Resolved)
	var baseSide client.RevisionComparisonDownstreamSide
	baseIncomplete := false
	if base != nil {
		var baseGaps []client.DatasetGap
		baseSide, baseGaps, _, baseIncomplete = comparisonDownstreamSide(base, jobsLimit, source)
		out.Base = &baseSide
		out.Gaps = append(out.Gaps, baseGaps...)
		if baseSide.Truncated {
			out.Truncated = true
		}
		addSideEvidence(base.Resolved)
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
		out.Evidence = append(out.Evidence, Evidence("promotion-plan", dest.PlanHash,
			"/api/v1/promotions/plan", url.Values{}))
	}

	if base != nil {
		basePipes := comparisonImpactSet(baseSide.AffectedPipelines)
		headPipes := comparisonImpactSet(headSide.AffectedPipelines)
		out.Delta.PipelinesAdded = SetDifference(headPipes, basePipes)
		out.Delta.PipelinesRemoved = SetDifference(basePipes, headPipes)
		out.Delta.PipelinesRetained = SetIntersection(basePipes, headPipes)
		baseBranches := SortedSet(baseSide.AffectedBranches)
		headBranches := SortedSet(headSide.AffectedBranches)
		out.Delta.BranchesAdded = SetDifference(headBranches, baseBranches)
		out.Delta.BranchesRemoved = SetDifference(baseBranches, headBranches)
		out.Delta.BranchesRetained = SetIntersection(baseBranches, headBranches)
		out.Delta.AffectedJobsDelta = headSide.Summary.AffectedJobs - baseSide.Summary.AffectedJobs
		out.Delta.SameEffectiveBranch = baseSide.Revision.Repo == headSide.Revision.Repo &&
			baseSide.EffectiveBranch == headSide.EffectiveBranch
		out.Delta.StaticPipelineSetsEqual = len(out.Delta.PipelinesAdded) == 0 && len(out.Delta.PipelinesRemoved) == 0
		if out.Delta.SameEffectiveBranch {
			out.Delta.Note = BranchScopedConsumerNote
			AppendReason(&out.RevisionComparisonAnswer, "branch_scoped_consumer_matching", BranchScopedConsumerNote)
		}
	}

	incomplete := headIncomplete || baseIncomplete || out.Truncated || len(out.Gaps) > 0
	switch {
	case incomplete:
		out.Status = client.RevisionComparisonStatusUnknown
		AppendReason(&out.RevisionComparisonAnswer, "downstream_evidence_incomplete", "downstream impact evidence is unavailable, truncated, or incomplete")
	case len(headSide.AffectedPipelines) > 0:
		out.Status = client.RevisionComparisonStatusAffected
	default:
		out.Status = client.RevisionComparisonStatusNone
	}
	FinalizeAnswer(&out.RevisionComparisonAnswer)
	return out
}
