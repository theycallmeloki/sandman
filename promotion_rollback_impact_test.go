package main

import (
	"net/http"
	"strings"
	"testing"

	"sandman/client"
	"sandman/internal/quality"
)

func promotionRollbackTestPipeline(t *testing.T, d *daemon, name, inRepo, inBranch string) {
	t.Helper()
	rec := &pipelineRec{
		Pipeline: client.Pipeline{
			Name:      name,
			Transform: &client.Transform{Image: "alpine"},
			Input:     &client.Input{Repo: inRepo, Glob: "*", Branch: inBranch},
		},
		State:   stateRunning,
		Version: 1,
	}
	if err := d.savePipeline(rec); err != nil {
		t.Fatalf("save pipeline %s: %v", name, err)
	}
}

func TestPromoteRollbackReportsInconsistentDownstreamDatasets(t *testing.T) {
	d, h, base, source := promotionApplyFixture(t, quality.StatusPassed, true)
	promoted := promotionTestPromote(t, h, "data@production", base.ID, "promote-before-rollback-impact")

	// Direct downstream dataset derived from the promoted revision.
	derived := promotionTestCommit(t, d, "serve", "master", promotionCommitOpts{
		Writes:     map[string]string{"served.txt": "from-promoted"},
		Provenance: []string{source.ID},
	})
	// Transitive downstream dataset derived from the direct dataset.
	promotionRollbackTestPipeline(t, d, "report", "serve", "master")
	reportOut := promotionTestCommit(t, d, "report", "master", promotionCommitOpts{
		Writes:     map[string]string{"report.txt": "from-serve"},
		Provenance: []string{derived.ID},
	})
	// Direct downstream dataset still derived from the restored base revision.
	promotionRollbackTestPipeline(t, d, "base-serve", "data", "production")
	baseOut := promotionTestCommit(t, d, "base-serve", "master", promotionCommitOpts{
		Writes:     map[string]string{"base.txt": "from-base"},
		Provenance: []string{base.ID},
	})

	code, raw := promotionTestPostPlan(t, h, promotionRollbackPlanRequest("data@production", ""))
	if code != http.StatusOK {
		t.Fatalf("rollback plan status=%d body=%s", code, raw)
	}
	plan := promotionTestDecodePlan(t, raw)
	if plan.RollbackOf != promoted.ID || plan.ResultRevision != base.ID {
		t.Fatalf("rollback plan revisions = %+v", plan)
	}
	byName := map[string]client.PromotionDownstreamEntry{}
	for _, e := range plan.Downstream {
		byName[e.Pipeline] = e
	}
	if len(byName) != 3 {
		t.Fatalf("downstream entries = %+v", plan.Downstream)
	}
	if e := byName["serve"]; !e.Inconsistent || e.CurrentOutputRevision != derived.ID ||
		!strings.Contains(e.InconsistentReason, source.ID) || !strings.Contains(e.InconsistentReason, base.ID) {
		t.Fatalf("direct inconsistent entry = %+v", e)
	}
	if e := byName["report"]; !e.Inconsistent || e.CurrentOutputRevision != reportOut.ID ||
		!strings.Contains(e.InconsistentReason, source.ID) || !strings.Contains(e.InconsistentReason, base.ID) {
		t.Fatalf("transitive inconsistent entry = %+v", e)
	}
	if e := byName["base-serve"]; e.Inconsistent || e.InconsistentReason != "" || e.CurrentOutputRevision != baseOut.ID {
		t.Fatalf("consistent downstream entry = %+v", e)
	}
	if plan.DownstreamSummary.Inconsistent != 2 || plan.DownstreamSummary.Direct != 2 || plan.DownstreamSummary.Downstream != 1 {
		t.Fatalf("downstream summary = %+v", plan.DownstreamSummary)
	}
	for _, e := range plan.Downstream {
		if e.WillTrigger || e.EstimatedJobs != 0 || e.Reason != "rollback does not notify downstream" {
			t.Fatalf("rollback entry trigger fields = %+v", e)
		}
	}

	// Rollback apply does not recompute downstream outputs; the affected
	// datasets remain at their removed-revision-derived heads for explicit
	// recompute or restore.
	code, raw = promotionTestPostApply(t, h, promotionRollbackApplyRequest("data@production", source.ID, "rollback-impact-key"))
	if code != http.StatusOK {
		t.Fatalf("rollback apply status=%d body=%s", code, raw)
	}
	if head, err := d.store.BranchHead("data", "production"); err != nil || head != base.ID {
		t.Fatalf("destination head after rollback = %q err=%v, want %s", head, err, base.ID)
	}
	if head, err := d.store.BranchHead("serve", "master"); err != nil || head != derived.ID {
		t.Fatalf("serve output head after rollback = %q err=%v, want %s", head, err, derived.ID)
	}
	if head, err := d.store.BranchHead("report", "master"); err != nil || head != reportOut.ID {
		t.Fatalf("report output head after rollback = %q err=%v, want %s", head, err, reportOut.ID)
	}
}
