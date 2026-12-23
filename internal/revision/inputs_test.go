package revision

import (
	"encoding/json"
	"testing"

	"sandman/client"
	"sandman/internal/provenance"
)

type mapCommitChecker map[string]bool

func (m mapCommitChecker) CommitExists(commitID string) bool {
	return m[commitID]
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return string(b)
}

func inputTestSide(commit string, producers ...provenance.Producer) *Side {
	return &Side{
		Resolved: ResolvedRevision{Ref: testRevisionRef(commit), Rec: nil},
		Prov:     provenance.RevisionProvenance{Repo: "data", Commit: commit, Found: true, Producers: producers},
		ProvOK:   true,
		Jobs:     map[string]JobRecord{},
	}
}

func TestBuildInputsNoBaseGolden(t *testing.T) {
	head := inputTestSide("head")
	got := BuildInputs(head, nil, 10, mapCommitChecker{})
	want := `{"status":"not_applicable","reasons":[{"code":"no_base","message":"no base revision was resolved"}],"evidence":[{"kind":"provenance","id":"head","target":"/api/v1/repos/data/commits/head/provenance"}],"gaps":[],"truncated":false,"complete":true,"base":null,"head":{"producers":[],"inputCommits":[]},"changes":[],"changedCommits":[],"missingCommits":[]}`
	if raw := mustJSON(t, got); raw != want {
		t.Fatalf("golden mismatch:\n got: %s\nwant: %s", raw, want)
	}
}

func TestBuildInputsDetectsCommitmentAndCommitChanges(t *testing.T) {
	base := inputTestSide("base", provenance.Producer{
		Kind: "job", JobID: "job-base", Pipeline: "data", PipelineVersion: 1,
		OutputCommit: "base", State: "success", ManifestID: "m-base", ManifestAvailable: true,
		SourceCommitments: []provenance.SourceCommitment{{
			Kind: "input", Path: []int{}, Key: "raw", Name: "raw", Repo: "raw", Branch: "master", Commit: "in-base",
		}},
		InputCommits: []string{"in-base"},
	})
	head := inputTestSide("head", provenance.Producer{
		Kind: "job", JobID: "job-head", Pipeline: "data", PipelineVersion: 2,
		OutputCommit: "head", State: "success", ManifestID: "m-head", ManifestAvailable: true,
		SourceCommitments: []provenance.SourceCommitment{{
			Kind: "input", Path: []int{}, Key: "raw", Name: "raw", Repo: "raw", Branch: "master", Commit: "in-head",
		}},
		InputCommits: []string{"in-head"},
	})
	got := BuildInputs(head, base, 10, mapCommitChecker{"in-base": true, "in-head": true})
	if got.Status != client.RevisionComparisonStatusChanged || !got.Complete || got.Truncated {
		t.Fatalf("status = %+v", got.RevisionComparisonAnswer)
	}
	if got.Base == nil || len(got.Base.Producers) != 1 || len(got.Head.Producers) != 1 {
		t.Fatalf("sides = base:%+v head:%+v", got.Base, got.Head)
	}
	if len(got.Changes) != 1 {
		t.Fatalf("changes = %+v", got.Changes)
	}
	ch := got.Changes[0]
	if ch.Pipeline != "data" || ch.Kind != "input" || ch.Key != "raw" || ch.Change != "changed" ||
		len(ch.ChangedFields) != 1 || ch.ChangedFields[0] != "commit" || ch.Base == nil || ch.Head == nil ||
		ch.Base.Commit != "in-base" || ch.Head.Commit != "in-head" {
		t.Fatalf("change = %+v", ch)
	}
	wantCommits := []client.RevisionComparisonCommitChange{
		{Commit: "in-base", Change: "removed"},
		{Commit: "in-head", Change: "added"},
	}
	if len(got.ChangedCommits) != len(wantCommits) ||
		got.ChangedCommits[0] != wantCommits[0] || got.ChangedCommits[1] != wantCommits[1] {
		t.Fatalf("changed commits = %+v", got.ChangedCommits)
	}
	if len(got.MissingCommits) != 0 || len(got.Gaps) != 0 {
		t.Fatalf("missing=%+v gaps=%+v", got.MissingCommits, got.Gaps)
	}
	if len(got.Evidence) != 4 ||
		got.Evidence[0].Kind != "manifest" || got.Evidence[0].ID != "job-base" ||
		got.Evidence[1].Kind != "manifest" || got.Evidence[1].ID != "job-head" ||
		got.Evidence[2].Kind != "provenance" || got.Evidence[2].ID != "base" ||
		got.Evidence[3].Kind != "provenance" || got.Evidence[3].ID != "head" {
		t.Fatalf("evidence = %+v", got.Evidence)
	}
}

func TestBuildInputsProducerPresenceChanges(t *testing.T) {
	base := inputTestSide("base",
		provenance.Producer{Kind: "job", Pipeline: "removed-pipe"},
		provenance.Producer{Kind: "job", Pipeline: "data"},
	)
	head := inputTestSide("head",
		provenance.Producer{Kind: "job", Pipeline: "data"},
		provenance.Producer{Kind: "job", Pipeline: "added-pipe"},
	)
	got := BuildInputs(head, base, 10, mapCommitChecker{})
	if got.Status != client.RevisionComparisonStatusChanged {
		t.Fatalf("status = %+v", got.RevisionComparisonAnswer)
	}
	var producerChanges []client.RevisionComparisonInputChange
	for _, ch := range got.Changes {
		if ch.Kind == "producer" {
			producerChanges = append(producerChanges, ch)
		}
	}
	if len(producerChanges) != 2 ||
		producerChanges[0].Pipeline != "added-pipe" || producerChanges[0].Change != "added" ||
		producerChanges[1].Pipeline != "removed-pipe" || producerChanges[1].Change != "removed" {
		t.Fatalf("producer changes = %+v", producerChanges)
	}
}

func TestBuildInputsMissingCommitFailsClosed(t *testing.T) {
	base := inputTestSide("base")
	head := inputTestSide("head", provenance.Producer{
		Kind: "job", JobID: "job-head", Pipeline: "data",
		InputCommits: []string{"missing-commit"},
	})
	got := BuildInputs(head, base, 10, mapCommitChecker{})
	if got.Status != client.RevisionComparisonStatusUnknown || got.Complete ||
		len(got.MissingCommits) != 1 || got.MissingCommits[0] != "missing-commit" ||
		len(got.Gaps) != 1 || got.Gaps[0].Code != "missing_input_commit" ||
		got.Gaps[0].Subject != "missing-commit" {
		t.Fatalf("inputs = %+v", got)
	}
	if len(got.Reasons) != 1 || got.Reasons[0].Code != "input_evidence_incomplete" {
		t.Fatalf("reasons = %+v", got.Reasons)
	}
}

func TestBuildInputsTruncationIsExplicit(t *testing.T) {
	base := inputTestSide("base")
	head := inputTestSide("head",
		provenance.Producer{Kind: "job", JobID: "job-1", Pipeline: "a"},
		provenance.Producer{Kind: "job", JobID: "job-2", Pipeline: "b"},
	)
	got := BuildInputs(head, base, 1, mapCommitChecker{})
	if got.Status != client.RevisionComparisonStatusUnknown || !got.Truncated || got.Complete ||
		len(got.Head.Producers) != 1 || len(got.Gaps) != 1 ||
		got.Gaps[0].Code != "producer_jobs_truncated" || got.Gaps[0].Subject != "head" ||
		got.Gaps[0].Message != "producer list truncated at 1 of 2" {
		t.Fatalf("inputs = %+v", got)
	}
}

func TestBuildInputsNoProducersNotApplicable(t *testing.T) {
	base := inputTestSide("base")
	head := inputTestSide("head")
	got := BuildInputs(head, base, 10, mapCommitChecker{})
	if got.Status != client.RevisionComparisonStatusNotApplicable || !got.Complete ||
		len(got.Reasons) != 1 || got.Reasons[0].Code != "no_producers" {
		t.Fatalf("inputs = %+v", got)
	}
}
