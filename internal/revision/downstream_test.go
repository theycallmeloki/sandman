package revision

import (
	"testing"

	"sandman/client"
)

type fakeImpactSource struct {
	impacts map[string]client.DatasetImpact
	errs    map[string]error
}

func (f fakeImpactSource) Impact(resolved ResolvedRevision, jobsLimit int) (client.DatasetImpact, error) {
	if err := f.errs[resolved.Ref.Commit]; err != nil {
		return client.DatasetImpact{}, err
	}
	return f.impacts[resolved.Ref.Commit], nil
}

func (f fakeImpactSource) EffectiveBranch(branch string) string {
	if branch == "" {
		return "master"
	}
	return branch
}

func TestBuildDownstreamAffectedDeltaAndNote(t *testing.T) {
	baseRef := testRevisionRef("base")
	baseRef.Branch = "master"
	headRef := testRevisionRef("head")
	headRef.Branch = "master"
	base := &Side{Resolved: ResolvedRevision{Ref: baseRef}}
	head := &Side{Resolved: ResolvedRevision{Ref: headRef}}
	src := fakeImpactSource{impacts: map[string]client.DatasetImpact{
		"base": {
			Summary: client.ImpactSummary{AffectedJobs: 1},
			AffectedPipelines: []client.ImpactPipeline{
				{Pipeline: "b", JobCount: 1},
				{Pipeline: "a", JobCount: 1},
			},
			AffectedBranches: []string{"master"},
		},
		"head": {
			Summary: client.ImpactSummary{AffectedJobs: 3},
			AffectedPipelines: []client.ImpactPipeline{
				{Pipeline: "a"},
				{Pipeline: "c", JobsTruncated: true},
			},
			AffectedBranches: []string{"dev", "master"},
		},
	}}
	dest := &client.RevisionComparisonDestinationPlan{
		Repo: "data", Branch: "production", PlanHash: "planhash",
		Delivery:          client.PromotionDelivery{Action: "trigger", Notify: true},
		DownstreamSummary: client.PromotionDownstreamSummary{Direct: 1},
	}
	got := BuildDownstream(head, base, dest, 5, src)
	if got.Status != client.RevisionComparisonStatusUnknown || !got.Truncated || got.Complete {
		t.Fatalf("downstream should be unknown on truncated jobs: %+v", got.RevisionComparisonAnswer)
	}
	if !GapPresent(got.Gaps, "impact_jobs_truncated") ||
		!comparisonHasReason(got.RevisionComparisonAnswer, "downstream_evidence_incomplete") {
		t.Fatalf("gaps=%+v reasons=%+v", got.Gaps, got.Reasons)
	}
	if got.Base == nil || got.Base.EffectiveBranch != "master" || got.Head.EffectiveBranch != "master" {
		t.Fatalf("sides = base:%+v head:%+v", got.Base, got.Head)
	}
	wantAdded := []string{"c"}
	wantRemoved := []string{"b"}
	wantRetained := []string{"a"}
	if len(got.Delta.PipelinesAdded) != 1 || got.Delta.PipelinesAdded[0] != wantAdded[0] ||
		len(got.Delta.PipelinesRemoved) != 1 || got.Delta.PipelinesRemoved[0] != wantRemoved[0] ||
		len(got.Delta.PipelinesRetained) != 1 || got.Delta.PipelinesRetained[0] != wantRetained[0] ||
		len(got.Delta.BranchesAdded) != 1 || got.Delta.BranchesAdded[0] != "dev" ||
		got.Delta.AffectedJobsDelta != 2 || !got.Delta.SameEffectiveBranch ||
		got.Delta.StaticPipelineSetsEqual || got.Delta.Note != BranchScopedConsumerNote {
		t.Fatalf("delta = %+v", got.Delta)
	}
	if !comparisonHasReason(got.RevisionComparisonAnswer, "branch_scoped_consumer_matching") {
		t.Fatalf("reasons = %+v", got.Reasons)
	}
	if got.Destination == nil || got.Destination.DeliveryAction != "trigger" || !got.Destination.Notify ||
		got.Destination.Summary.Direct != 1 {
		t.Fatalf("destination = %+v", got.Destination)
	}
	if len(got.Evidence) != 5 {
		t.Fatalf("evidence = %+v", got.Evidence)
	}
}

func TestBuildDownstreamNoneAndIncompleteDefinition(t *testing.T) {
	base := inputTestSide("base")
	head := inputTestSide("head")
	empty := client.DatasetImpact{
		AffectedPipelines: []client.ImpactPipeline{}, AffectedBranches: []string{}, Warnings: []string{},
	}
	got := BuildDownstream(head, base, nil, 5, fakeImpactSource{impacts: map[string]client.DatasetImpact{"base": empty, "head": empty}})
	if got.Status != client.RevisionComparisonStatusNone || !got.Complete || got.Truncated ||
		got.Delta.Note != BranchScopedConsumerNote || !got.Delta.SameEffectiveBranch ||
		!got.Delta.StaticPipelineSetsEqual {
		t.Fatalf("downstream none = %+v delta=%+v", got.RevisionComparisonAnswer, got.Delta)
	}

	warning := `pipeline "orphan" has no stored input definition and was skipped`
	withWarning := client.DatasetImpact{
		AffectedPipelines: []client.ImpactPipeline{}, AffectedBranches: []string{}, Warnings: []string{warning},
	}
	got = BuildDownstream(head, base, nil, 5, fakeImpactSource{impacts: map[string]client.DatasetImpact{"base": withWarning, "head": withWarning}})
	if got.Status != client.RevisionComparisonStatusUnknown || got.Complete ||
		!GapPresent(got.Gaps, "incomplete_pipeline_definition") {
		t.Fatalf("incomplete downstream = %+v gaps=%+v", got.RevisionComparisonAnswer, got.Gaps)
	}
}
