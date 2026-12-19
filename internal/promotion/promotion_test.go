package promotion

import (
	"reflect"
	"strings"
	"testing"

	"sandman/client"
)

func TestParsePromotionRefs(t *testing.T) {
	srcCases := []struct {
		raw            string
		wantRepo       string
		wantRef        string
		wantCommitOnly bool
	}{
		{"data@staging", "data", "staging", false},
		{"data@v1.0", "data", "v1.0", false},
		{"data@1111222233334444", "data", "1111222233334444", true},
		{"1111222233334444", "", "1111222233334444", true},
	}
	for _, tc := range srcCases {
		got, err := ParseSourceRef(tc.raw)
		if err != nil {
			t.Fatalf("ParseSourceRef(%q): %v", tc.raw, err)
		}
		if got.Repo != tc.wantRepo || got.Ref != tc.wantRef || got.ExplicitCommit != tc.wantCommitOnly {
			t.Fatalf("ParseSourceRef(%q) = %+v", tc.raw, got)
		}
	}
	for _, raw := range []string{
		"", "staging", "data@", "@staging", "data@staging:sub", "data@a@b",
		"spec@master", "data@a/b", "data@..", " data@master", "data@master ",
		"data@master\n",
	} {
		if _, err := ParseSourceRef(raw); err == nil {
			t.Fatalf("ParseSourceRef(%q) succeeded, want error", raw)
		}
	}

	dest, err := ParseDestinationRef("production")
	if err != nil || !dest.Bare || dest.Repo != "" || dest.Branch != "production" {
		t.Fatalf("bare destination = %+v err=%v", dest, err)
	}
	dest, err = ParseDestinationRef("data@production")
	if err != nil || dest.Bare || dest.Repo != "data" || dest.Branch != "production" {
		t.Fatalf("scoped destination = %+v err=%v", dest, err)
	}
	for _, raw := range []string{"", "data@", "@production", "data@p:q", "spec@master", "data@a/b", "data@."} {
		if _, err := ParseDestinationRef(raw); err == nil {
			t.Fatalf("ParseDestinationRef(%q) succeeded, want error", raw)
		}
	}
}

func TestPromotionPlanHashCanonical(t *testing.T) {
	plan := client.PromotionPlan{
		SchemaVersion: 1,
		DryRun:        true,
		Action:        ActionPromote,
		Source:        client.PromotionRevision{Ref: "data@staging", Commit: "1111222233334444"},
		Destination:   client.PromotionDestination{Ref: "data@production", OpenCommits: []string{}},
		Blocking:      []client.PromotionBlocking{},
		Warnings:      []string{},
		Downstream:    []client.PromotionDownstreamEntry{},
		Diff:          client.PromotionDiff{Files: []client.PromotionDiffFile{}},
	}
	hash1, err := PlanHash(plan)
	if err != nil {
		t.Fatal(err)
	}
	if len(hash1) != 64 {
		t.Fatalf("plan hash length = %d", len(hash1))
	}
	// Changing planHash itself does not change the canonical identity.
	planWithHash := plan
	planWithHash.PlanHash = strings.Repeat("f", 64)
	hash2, err := PlanHash(planWithHash)
	if err != nil || hash2 != hash1 {
		t.Fatalf("planHash affected hash: %s vs %s err=%v", hash1, hash2, err)
	}
	// Changing any covered field changes the identity.
	changed := plan
	changed.ResultRevision = "2222333344445555"
	hash3, err := PlanHash(changed)
	if err != nil || hash3 == hash1 {
		t.Fatalf("resultRevision change did not change hash: %s vs %s err=%v", hash3, hash1, err)
	}
}

func TestNormalizeValidationPolicy(t *testing.T) {
	for _, tc := range []struct {
		in      string
		want    string
		wantErr bool
	}{
		{"", PolicyRequire, false},
		{PolicyRequire, PolicyRequire, false},
		{PolicyAdvisory, PolicyAdvisory, false},
		{"strict", "", true},
	} {
		got, err := NormalizeValidationPolicy(tc.in)
		if (err != nil) != tc.wantErr || got != tc.want {
			t.Fatalf("NormalizeValidationPolicy(%q) = %q, %v", tc.in, got, err)
		}
	}
}

func TestNormalizeDownstreamPolicy(t *testing.T) {
	for _, tc := range []struct {
		in      string
		want    string
		wantErr bool
	}{
		{"", DownstreamNone, false},
		{DownstreamNone, DownstreamNone, false},
		{DownstreamRecompute, DownstreamRecompute, false},
		{DownstreamRestore, DownstreamRestore, false},
		{"strict", "", true},
	} {
		got, err := NormalizeDownstreamPolicy(tc.in)
		if (err != nil) != tc.wantErr || got != tc.want {
			t.Fatalf("NormalizeDownstreamPolicy(%q) = %q, %v", tc.in, got, err)
		}
	}
}

func TestAggregateValidationPoliciesAndOrdering(t *testing.T) {
	if val, blocking, warnings := AggregateValidation(PolicyRequire, "c1", nil); val.Outcome != OutcomeSkipped ||
		len(blocking) != 0 || len(warnings) != 0 || val.Checks == nil {
		t.Fatalf("no checks = %+v blocking=%v warnings=%v", val, blocking, warnings)
	}

	checks := []client.PromotionCheck{
		{ID: "z-opt", Kind: "quality", Pipeline: "p", Required: false, Status: OutcomeFailed},
		{ID: "b", Kind: "quality", Pipeline: "p", Required: true, Status: OutcomePassed},
		{ID: "a", Kind: "provenance", Pipeline: "", Required: true, Status: OutcomePassed},
	}
	val, blocking, warnings := AggregateValidation(PolicyRequire, "c1", checks)
	if val.Outcome != OutcomePassed || len(blocking) != 0 || len(warnings) != 0 || val.Overridden {
		t.Fatalf("optional failure aggregate = %+v blocking=%v warnings=%v", val, blocking, warnings)
	}
	wantOrder := []string{"a", "b", "z-opt"} // kind, then pipeline, then id
	for i, want := range wantOrder {
		if val.Checks[i].ID != want {
			t.Fatalf("check order = %v", val.Checks)
		}
	}

	requiredFailed := []client.PromotionCheck{
		{ID: "fail-b", Kind: "quality", Pipeline: "p", Required: true, Status: OutcomeFailed},
		{ID: "fail-a", Kind: "quality", Pipeline: "p", Required: true, Status: OutcomeFailed},
		{ID: "ok", Kind: "quality", Pipeline: "p", Required: true, Status: OutcomePassed},
	}
	val, blocking, warnings = AggregateValidation(PolicyRequire, "c1", requiredFailed)
	if val.Outcome != OutcomeFailed || len(blocking) != 1 || blocking[0].Code != "validation_failed" ||
		!reflect.DeepEqual(blocking[0].CheckIDs, []string{"fail-a", "fail-b"}) || len(warnings) != 0 {
		t.Fatalf("required failed = %+v blocking=%+v warnings=%v", val, blocking, warnings)
	}
	val, blocking, warnings = AggregateValidation(PolicyAdvisory, "c1", requiredFailed)
	if val.Outcome != OutcomeFailed || !val.Overridden || len(blocking) != 0 || len(warnings) != 1 ||
		!strings.Contains(warnings[0], "fail-a") || !strings.Contains(warnings[0], "fail-b") {
		t.Fatalf("advisory failed = %+v blocking=%+v warnings=%v", val, blocking, warnings)
	}

	// A required skipped check aggregates unavailable under require.
	requiredSkipped := []client.PromotionCheck{
		{ID: "req-skip", Kind: "policy", Required: true, Status: OutcomeSkipped},
	}
	val, blocking, _ = AggregateValidation(PolicyRequire, "c1", requiredSkipped)
	if val.Outcome != OutcomeUnavailable || len(blocking) != 1 || blocking[0].Code != "validation_unavailable" ||
		!reflect.DeepEqual(blocking[0].CheckIDs, []string{"req-skip"}) {
		t.Fatalf("required skipped = %+v blocking=%+v", val, blocking)
	}
	// Optional unavailable check does not block.
	optionalUnavailable := []client.PromotionCheck{
		{ID: "opt", Kind: "quality", Required: false, Status: OutcomeUnavailable},
	}
	val, blocking, _ = AggregateValidation(PolicyRequire, "c1", optionalUnavailable)
	if val.Outcome != OutcomePassed || len(blocking) != 0 {
		t.Fatalf("optional unavailable = %+v blocking=%+v", val, blocking)
	}
}
