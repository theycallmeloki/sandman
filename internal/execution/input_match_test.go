package execution

import (
	"reflect"
	"testing"

	"sandman/client"
)

func TestConsumesMatchesDirectAndNestedInputs(t *testing.T) {
	in := &client.Input{
		Cross: []client.Input{
			{Repo: "a", Branch: "master"},
			{Union: []client.Input{
				{Repo: "b", Branch: "prod"},
				{Cross: []client.Input{{Repo: "c"}}},
			}},
		},
	}
	for _, tc := range []struct {
		repo, branch string
		want         bool
	}{
		{"a", "master", true},
		{"a", "other", false},
		{"b", "prod", true},
		{"b", "master", false},
		{"c", "master", true},
		{"d", "master", false},
	} {
		if got := Consumes(in, tc.repo, tc.branch); got != tc.want {
			t.Errorf("Consumes(%s,%s) = %t, want %t", tc.repo, tc.branch, got, tc.want)
		}
	}
	if Consumes(nil, "a", "master") {
		t.Fatal("nil input consumed a repo")
	}
	if !ConsumesRepo(in, "b") || !ConsumesRepo(in, "c") || ConsumesRepo(in, "d") {
		t.Fatal("ConsumesRepo did not follow nested cross/union sides")
	}
	if ConsumesRepo(nil, "a") {
		t.Fatal("nil input consumed a repo")
	}
}

func TestPairHeadsUsesLeafIdentityAndCurrentHeads(t *testing.T) {
	in := &client.Input{
		Cross: []client.Input{
			{Repo: "a", Branch: "master"},
			{Repo: "b", Branch: "prod"},
			{Repo: ""},
		},
	}
	lookup := func(repo, branch string) string {
		switch repo + "/" + branch {
		case "a/master":
			return "a-head"
		case "b/prod":
			return "b-head"
		}
		return ""
	}
	got := PairHeads(in, lookup)
	want := []client.Commit{
		{ID: "a-head", Repo: "a", Branch: "master"},
		{ID: "b-head", Repo: "b", Branch: "prod"},
		{},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("PairHeads = %+v, want %+v", got, want)
	}
	// A leaf without a finished head contributes a zero commit.
	got = PairHeads(in, func(repo, branch string) string {
		if repo == "a" {
			return "a-head"
		}
		return ""
	})
	want = []client.Commit{
		{ID: "a-head", Repo: "a", Branch: "master"},
		{},
		{},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("PairHeads with missing head = %+v, want %+v", got, want)
	}
}

func TestPairHeadsForCommitAnchorsTriggeringLeaf(t *testing.T) {
	in := &client.Input{
		Cross: []client.Input{
			{Repo: "a", Branch: "master"},
			{Repo: "b", Branch: "prod"},
		},
	}
	cm := client.Commit{ID: "a-fresh", Repo: "a", Branch: "master"}
	lookup := func(repo, branch string) string {
		if repo == "a" {
			return "a-newer"
		}
		return "b-head"
	}
	got := PairHeadsForCommit(in, cm, lookup)
	want := []client.Commit{
		{ID: "a-fresh", Repo: "a", Branch: "master"},
		{ID: "b-head", Repo: "b", Branch: "prod"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("PairHeadsForCommit = %+v, want %+v", got, want)
	}
	// A commit whose repo/branch matches no leaf leaves every leaf resolved
	// from current heads (identity is carried from the leaf declaration).
	other := client.Commit{ID: "x", Repo: "x", Branch: "master"}
	got = PairHeadsForCommit(in, other, lookup)
	want = []client.Commit{
		{ID: "a-newer", Repo: "a", Branch: "master"},
		{ID: "b-head", Repo: "b", Branch: "prod"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("PairHeadsForCommit unmatched = %+v, want %+v", got, want)
	}
}
