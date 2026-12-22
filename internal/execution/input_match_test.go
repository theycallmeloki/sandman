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

func TestPairHeadsForCommitAnchorsNestedLeafByWatchedIdentity(t *testing.T) {
	in := &client.Input{Cross: []client.Input{
		{Name: "a", Repo: "a", Branch: "production", Glob: "/*"},
		{Name: "union", Union: []client.Input{
			{Name: "b", Repo: "b", Branch: "prod", Glob: "/*"},
			{Name: "c", Repo: "c", Glob: "/*"},
		}},
	}}
	current := func(repo, branch string) string {
		switch repo + "/" + branch {
		case "a/production":
			return "a-head"
		case "b/prod":
			return "b-current"
		case "c/master":
			return "c-current"
		}
		return ""
	}
	if got := PairHeads(in, current); !reflect.DeepEqual(got, []client.Commit{
		{ID: "a-head", Repo: "a", Branch: "production"},
		{ID: "b-current", Repo: "b", Branch: "prod"},
		{ID: "c-current", Repo: "c", Branch: "master"},
	}) {
		t.Fatalf("PairHeads nested = %+v", got)
	}
	// A trigger from a nested union leaf anchors that leaf even when the
	// branch has already advanced; sibling leaves keep their current heads.
	cm := client.Commit{ID: "b-trigger", Repo: "b", Branch: "prod"}
	if got := PairHeadsForCommit(in, cm, current); !reflect.DeepEqual(got, []client.Commit{
		{ID: "a-head", Repo: "a", Branch: "production"},
		{ID: "b-trigger", Repo: "b", Branch: "prod"},
		{ID: "c-current", Repo: "c", Branch: "master"},
	}) {
		t.Fatalf("PairHeadsForCommit nested = %+v", got)
	}
	// A commit from an unwatched branch of the same repository must not
	// replace the watched branch's head.
	otherBranch := client.Commit{ID: "b-staging", Repo: "b", Branch: "staging"}
	if got := PairHeadsForCommit(in, otherBranch, current); got[1].ID != "b-current" || got[1].Branch != "prod" {
		t.Fatalf("PairHeadsForCommit branch mismatch = %+v", got)
	}
	if got := PairHeadsForCommit(nil, cm, current); len(got) != 0 {
		t.Fatalf("PairHeadsForCommit(nil) = %+v, want no leaves", got)
	}
}
