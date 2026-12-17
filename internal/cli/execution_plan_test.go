package cli

import (
	"bytes"
	"strings"
	"testing"

	"sandman/client"
)

func TestExplainJobSurfacesExecutionPlanComparison(t *testing.T) {
	report := client.ExplainJob{
		ID: "j-plan", Pipeline: "p", PipelineVersion: 2, PipelineVersionRef: "pipeline:p@2",
		State: "success", Outcome: "succeeded",
		ExecutionPlanHash: "abc123",
		ExecutionPlan: &client.ExecutionPlanSummary{
			SchemaVersion: 1, Hash: "abc123", Mode: "replay", Pipeline: "p", PipelineVersion: 2,
			SpecCommit: "spec-2", OutputBranch: "replay-j0", CachePolicy: "isolated-historical",
			SideEffects: client.PlanSideEffects{LiveDedup: false}, TransformHash: "thash",
		},
		PlanComparison: &client.PlanComparison{
			PlanHash: "abc123", Mode: "replay", Matches: false,
			Mismatches: []client.PlanMismatch{{
				Field: "transform.hash", Plan: "thash", Manifest: "tampered",
			}},
		},
		Attempts:     client.ExplainAttempts{FailedDatums: []client.ExplainFailedDatum{}},
		DatumResults: []client.ManifestDatumResult{},
		Logs:         client.ExplainLogTail{},
		Links:        client.ExplainJobLinks{},
	}
	var buf bytes.Buffer
	printExplainJob(&buf, report)
	out := buf.String()
	for _, want := range []string{
		"execution plan: hash=abc123 mode=replay outputBranch=replay-j0 cachePolicy=isolated-historical",
		"plan comparison: matches=false mismatches=1",
		"transform.hash plan=\"thash\" manifest=\"tampered\"",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("human explain output missing %q:\n%s", want, out)
		}
	}
}

func TestReplayEvidenceSummarySurfacesPlanComparison(t *testing.T) {
	res := client.ReplayResult{
		ExecutionPlanHash: "planhash",
		PlanComparison: &client.PlanComparison{
			PlanHash: "origplan", Mode: "normal", Matches: false,
			Mismatches: []client.PlanMismatch{
				{Field: "image", Plan: "a", Manifest: "b"},
				{Field: "input", Plan: "x", Manifest: "y"},
			},
		},
	}
	got := replayEvidenceSummary(res)
	for _, want := range []string{"planHash=planhash", "planMatches=false", "planMismatches=image,input"} {
		if !strings.Contains(got, want) {
			t.Fatalf("replay summary missing %q: %q", want, got)
		}
	}
}
