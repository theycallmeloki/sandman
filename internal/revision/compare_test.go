package revision

import (
	"errors"
	"strings"
	"testing"

	"sandman/client"
	"sandman/internal/provenance"
	"sandman/internal/store"
)

type fakeDiffSource struct {
	diff client.DatasetDiff
	err  error
	args []string
}

func (f *fakeDiffSource) Diff(fromRepo, fromRef, toRepo, toRef string) (client.DatasetDiff, error) {
	f.args = []string{fromRepo, fromRef, toRepo, toRef}
	return f.diff, f.err
}

func TestBuildWhatChangedNoBaseAndDiffSummary(t *testing.T) {
	head := inputTestSide("head")
	got := BuildWhatChanged(head, nil, &fakeDiffSource{})
	if got.Status != client.RevisionComparisonStatusNotApplicable ||
		got.RenameDetection != "none" || len(got.Reasons) != 1 || got.Reasons[0].Code != "no_base" {
		t.Fatalf("no-base whatChanged = %+v", got)
	}

	base := inputTestSide("base")
	src := &fakeDiffSource{diff: client.DatasetDiff{Summary: client.DatasetDiffSummary{
		Added: 2, Modified: 1, Deleted: 1, TotalChanges: 4, AddedBytes: 10,
	}}}
	got = BuildWhatChanged(head, base, src)
	if got.Status != client.RevisionComparisonStatusChanged || !got.Complete ||
		got.Summary != src.diff.Summary || got.RenameDetection != "none" {
		t.Fatalf("changed whatChanged = %+v", got)
	}
	if len(src.args) != 4 || src.args[0] != "data" || src.args[1] != "base" || src.args[2] != "data" || src.args[3] != "head" {
		t.Fatalf("diff args = %v", src.args)
	}
	if len(got.Evidence) != 2 ||
		got.Evidence[0].Kind != "changed-files" || got.Evidence[0].ID != "head" ||
		got.Evidence[0].Target != "/api/v1/datasets/changed-files?base=base&ref=head&repo=data" ||
		got.Evidence[1].Kind != "diff" || got.Evidence[1].ID != "base..head" ||
		got.Evidence[1].Target != "/api/v1/datasets/diff?fromRef=base\u0026fromRepo=data\u0026toRef=head\u0026toRepo=data" {
		t.Fatalf("evidence = %+v", got.Evidence)
	}

	src = &fakeDiffSource{err: errors.New("boom")}
	got = BuildWhatChanged(head, base, src)
	if got.Status != client.RevisionComparisonStatusUnknown || got.Complete ||
		len(got.Gaps) != 1 || got.Gaps[0].Code != "view_unavailable" ||
		len(got.Reasons) != 1 || got.Reasons[0].Code != "diff_unavailable" {
		t.Fatalf("failed whatChanged = %+v", got)
	}
}

func TestAssembleComparisonNormalizesTopLevelSummary(t *testing.T) {
	baseRef := testRevisionRef("base")
	headRef := testRevisionRef("head")
	head := &Side{Resolved: ResolvedRevision{Ref: headRef}}
	base := &Side{Resolved: ResolvedRevision{Ref: baseRef}}
	answers := client.RevisionComparisonAnswers{
		WhatChanged: client.RevisionComparisonWhatChanged{
			RevisionComparisonAnswer: client.RevisionComparisonAnswer{
				Status:    client.RevisionComparisonStatusUnknown,
				Gaps:      []client.DatasetGap{{Code: "z", Subject: "s", Message: "m"}, {Code: "a", Subject: "s", Message: "m"}},
				Reasons:   []client.RevisionComparisonReason{{Code: "z"}, {Code: "a"}},
				Evidence:  []client.RevisionComparisonEvidence{{Kind: "diff", ID: "i", Target: "/t"}, {Kind: "diff", ID: "i", Target: "/t"}},
				Truncated: true,
			},
		},
		Inputs: client.RevisionComparisonInputs{
			RevisionComparisonAnswer: client.RevisionComparisonAnswer{
				Gaps: []client.DatasetGap{{Code: "a", Subject: "s", Message: "m"}, {Code: "m", Subject: "s", Message: "m"}},
			},
		},
	}
	pair := ResolvedPair{Head: ResolvedRevision{Ref: headRef}, Base: &ResolvedRevision{Ref: baseRef}, BaseSource: "explicit"}
	got := AssembleComparison(pair, client.RevisionComparisonBounds{
		JobsLimit: 10, MaxFiles: 5, MaxRows: 20, MaxBytes: 1000,
	}, head, base, answers)
	if got.SchemaVersion != client.RevisionComparisonSchemaVersion ||
		got.Base == nil || got.Base.Commit != "base" ||
		got.Head.Commit != "head" || got.BaseSource != "explicit" ||
		!got.Truncated || got.Complete ||
		len(got.Gaps) != 3 ||
		got.Gaps[0].Code != "a" || got.Gaps[1].Code != "m" ||
		got.Gaps[2].Code != "z" || got.Gaps[2].Subject != "s" {
		t.Fatalf("assembled = %+v", got)
	}
	if got.Bounds != (client.RevisionComparisonBounds{JobsLimit: 10, MaxFiles: 5, MaxRows: 20, MaxBytes: 1000}) {
		t.Fatalf("bounds = %+v", got.Bounds)
	}

	noBasePair := ResolvedPair{Head: ResolvedRevision{Ref: headRef}, BaseSource: "none"}
	noBase := AssembleComparison(noBasePair, client.RevisionComparisonBounds{JobsLimit: 10}, head, nil, client.RevisionComparisonAnswers{})
	if noBase.Base != nil || noBase.BaseSource != "none" || !noBase.Complete || noBase.Gaps == nil {
		t.Fatalf("no-base assembly = %+v", noBase)
	}
	if raw := mustJSON(t, noBase); !strings.Contains(raw, `"base":null`) || !strings.Contains(raw, `"gaps":[]`) {
		t.Fatalf("no-base JSON = %s", raw)
	}
}

type compareTestSourceFactory struct {
	sources []Source
	next    int
}

func (f *compareTestSourceFactory) NewSource() Source {
	s := f.sources[f.next]
	f.next++
	return s
}

func TestCompareAssemblesDeterministicDocument(t *testing.T) {
	baseRec := &store.CommitRec{ID: "base", ManagedJobID: "job-base"}
	headRec := &store.CommitRec{ID: "head", ManagedJobID: "job-head"}
	resolver := &fakeResolver{
		head:    ResolvedRevision{Ref: testRevisionRef("head"), Rec: headRec},
		base:    BaseResolution{Ref: testRevisionRef("base"), HasBase: true, Source: "explicit"},
		commits: map[string]*store.CommitRec{"base": baseRec},
	}
	sources := []Source{
		&fakeSource{
			prov: provenance.RevisionProvenance{Repo: "data", Commit: "head", Found: true},
			jobs: map[string]*JobRecord{},
		},
		&fakeSource{
			prov: provenance.RevisionProvenance{Repo: "data", Commit: "base", Found: true},
			jobs: map[string]*JobRecord{},
		},
	}
	diff := &fakeDiffSource{diff: client.DatasetDiff{Summary: client.DatasetDiffSummary{Added: 1, TotalChanges: 1}}}
	ports := ComparePorts{
		Resolver: resolver,
		Sources:  &compareTestSourceFactory{sources: sources},
		Diff:     diff,
		Commits:  fakeCommitChecker{},
		Profile:  fakeSchemaProfiler{},
		Quality:  fakeQualitySource{},
		Cost:     fakeCostPort{},
		Impact:   fakeImpactSource{},
	}
	params := CompareParams{
		Repo: "data", Ref: "head", Base: "base",
		JobsLimit: 10, MaxFiles: 5, MaxRows: 20, MaxBytes: 1000,
		QualityEvaluationsLimit: 20,
		Assumptions:             client.CostAssumptions{Currency: "USD"},
	}
	got, err := Compare(params, ports)
	if err != nil {
		t.Fatalf("Compare: %v", err)
	}
	if got.SchemaVersion != client.RevisionComparisonSchemaVersion ||
		got.Base == nil || got.Base.Commit != "base" ||
		got.Head.Commit != "head" || got.BaseSource != "explicit" ||
		got.Bounds != (client.RevisionComparisonBounds{JobsLimit: 10, MaxFiles: 5, MaxRows: 20, MaxBytes: 1000}) ||
		got.Answers.WhatChanged.Status != client.RevisionComparisonStatusChanged ||
		got.Answers.WhatChanged.Summary.TotalChanges != 1 {
		t.Fatalf("comparison = %+v", got)
	}
	if got.Assessment.Base == nil || got.Assessment.Head == nil {
		t.Fatalf("assessment = %+v", got.Assessment)
	}
	raw1 := mustJSON(t, got)
	ports.Sources = &compareTestSourceFactory{sources: []Source{
		&fakeSource{
			prov: provenance.RevisionProvenance{Repo: "data", Commit: "head", Found: true},
			jobs: map[string]*JobRecord{},
		},
		&fakeSource{
			prov: provenance.RevisionProvenance{Repo: "data", Commit: "base", Found: true},
			jobs: map[string]*JobRecord{},
		},
	}}
	got2, err := Compare(params, ports)
	if err != nil {
		t.Fatalf("second Compare: %v", err)
	}
	if raw2 := mustJSON(t, got2); raw2 != raw1 {
		t.Fatalf("comparison JSON not deterministic:\n%s\n%s", raw1, raw2)
	}
}

type fakeCommitChecker struct{}

func (fakeCommitChecker) CommitExists(commitID string) bool { return true }
