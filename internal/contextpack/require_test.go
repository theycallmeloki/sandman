package contextpack

import (
	"strings"
	"testing"

	"sandman/client"
	"sandman/internal/store"
)

func TestParsePackRefAndValidatePackPath(t *testing.T) {
	ref, err := ParsePackRef("ctx@master")
	if err != nil || ref.Repo != "ctx" || ref.Branch != "master" {
		t.Fatalf("ParsePackRef = (%+v, %v), want ctx/master", ref, err)
	}
	for _, tc := range []struct {
		in   string
		want string
	}{
		{"context", "repo@branch"},
		{"@master", "repo@branch"},
		{"ctx@", "repo@branch"},
		{"ctx@master@x", "exactly one"},
		{"../ctx@master", "invalid pack repo"},
		{"ctx@mas/ter", "invalid pack branch"},
		{"ctx@..", "invalid pack branch"},
	} {
		if _, err := ParsePackRef(tc.in); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("ParsePackRef(%q) error = %v, want substring %q", tc.in, err, tc.want)
		}
	}

	for _, p := range []string{"", "context", "a/b"} {
		if err := ValidatePackPath(p); err != nil {
			t.Fatalf("ValidatePackPath(%q) = %v, want nil", p, err)
		}
	}
	for _, tc := range []struct {
		in   string
		want string
	}{
		{"/context", "relative slash path"},
		{`a\b`, "relative slash path"},
		{"../context", "must not contain"},
		{"a//b", "must not contain"},
		{"a/./b", "must not contain"},
		{".", "must not contain"},
		{"..", "must not contain"},
		{"a/", "must not contain"},
	} {
		if err := ValidatePackPath(tc.in); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("ValidatePackPath(%q) error = %v, want substring %q", tc.in, err, tc.want)
		}
	}
}

func TestValidatePipelineRequiresPrecedenceAndText(t *testing.T) {
	valid := client.Pipeline{Requires: &client.ContextRequires{
		Pack: "ctx@master", Path: "context", Subject: "dataset.example",
	}}
	if err := ValidatePipelineRequires(valid); err != nil {
		t.Fatalf("valid requires rejected: %v", err)
	}
	if err := ValidatePipelineRequires(client.Pipeline{}); err != nil {
		t.Fatalf("absent requires rejected: %v", err)
	}

	spout := valid
	spout.Spout = &client.Spout{}
	if err := ValidatePipelineRequires(spout); err == nil || err.Error() != "pipeline requires is not supported on spout or service pipelines" {
		t.Fatalf("spout requires error = %v", err)
	}
	service := valid
	service.Service = &client.Service{InternalPort: 1, ExternalPort: 2}
	if err := ValidatePipelineRequires(service); err == nil || err.Error() != "pipeline requires is not supported on spout or service pipelines" {
		t.Fatalf("service requires error = %v", err)
	}

	badPath := client.Pipeline{Requires: &client.ContextRequires{Pack: "ctx@master", Path: "/context", Subject: "example"}}
	if err := ValidatePipelineRequires(badPath); err == nil || !strings.Contains(err.Error(), "invalid pipeline requires: pack path") {
		t.Fatalf("bad path error = %v", err)
	}
	badSubject := client.Pipeline{Requires: &client.ContextRequires{Pack: "ctx@master", Subject: "a/b"}}
	if err := ValidatePipelineRequires(badSubject); err == nil || !strings.Contains(err.Error(), `invalid pipeline requires: invalid subject id "a/b"`) {
		t.Fatalf("bad subject error = %v", err)
	}
}

func TestPackSubviewNarrowsToDirectory(t *testing.T) {
	packEntry := store.NewViewEntry([]store.ViewPart{{SHA: "a", Size: 3, Overwrite: true}})
	view := map[string]store.ViewEntry{
		"context/pack.json":         packEntry,
		"context/nested/terms.json": store.NewViewEntry([]store.ViewPart{{SHA: "b", Size: 5, Overwrite: true}}),
		"context2/other.json":       store.NewViewEntry([]store.ViewPart{{SHA: "c", Size: 7, Overwrite: true}}),
		"root.txt":                  store.NewViewEntry([]store.ViewPart{{SHA: "d", Size: 9, Overwrite: true}}),
	}
	all := PackSubview(view, "")
	if len(all) != len(view) {
		t.Fatalf("empty dir subview = %d entries, want %d", len(all), len(view))
	}
	sub := PackSubview(view, "context")
	if len(sub) != 2 || sub["pack.json"].Size() != packEntry.Size() || sub["nested/terms.json"].Size() != 5 {
		t.Fatalf("context subview = %+v", sub)
	}
	if got := PackSubview(view, "empty"); len(got) != 0 {
		t.Fatalf("missing dir subview = %+v, want empty", got)
	}
}

func TestRequirementGapsRendering(t *testing.T) {
	r := &client.ContextRequires{Pack: "ctx@master", Path: "context", Subject: "example"}
	report := &Report{
		Required:  8,
		Satisfied: 2,
		Items: []Item{
			{ID: "ok", Status: StatusSatisfied},
			{ID: "a", Status: StatusMissing, Reason: "no value"},
			{ID: "b", Status: StatusUnknown},
			{ID: "c", Status: StatusStale, Reason: "old"},
			{ID: "d", Status: StatusRevoked},
			{ID: "e", Status: StatusMissing, Reason: "e missing"},
			{ID: "f", Status: StatusMissing, Reason: "truncated"},
		},
	}
	want := `pack ctx@master subject example: 6 of 8 requirements not satisfied; a: missing (no value); b: unknown; c: stale (old); d: revoked; e: missing (e missing); ...`
	if got := RequirementGaps(r, report); got != want {
		t.Fatalf("RequirementGaps = %q, want %q", got, want)
	}
}
