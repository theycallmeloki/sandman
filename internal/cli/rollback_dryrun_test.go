package cli

import (
	"bytes"
	"strings"
	"testing"

	"sandman/client"
)

func TestPrintRollbackPlanShowsPolicyOutcomesAndCounts(t *testing.T) {
	plan := client.PromotionPlan{
		SchemaVersion:    1,
		DryRun:           true,
		Action:           "rollback",
		PlanHash:         strings.Repeat("a", 64),
		ValidationPolicy: "require",
		DownstreamPolicy: "restore",
		Source:           client.PromotionRevision{Ref: "data@base", Commit: "basecommit"},
		Destination:      client.PromotionDestination{Ref: "data@production", Repo: "data", Branch: "production"},
		ResultRevision:   "basecommit",
		RollbackOf:       "promo-1",
		Downstream: []client.PromotionDownstreamEntry{
			{
				Pipeline: "serve", Role: "direct", Hop: 0, Repo: "data", Branch: "production",
				State: "running", WillTrigger: false, EstimatedJobs: 0,
				CurrentOutputRevision: "current", Inconsistent: true, InconsistentReason: "derived from removed",
				DownstreamOutcome: "restore", RestoreTargetRevision: "target",
			},
			{
				Pipeline: "report", Role: "downstream", Hop: 1, Repo: "serve", Branch: "master",
				State: "running", WillTrigger: false, EstimatedJobs: 0,
				CurrentOutputRevision: "current2", Inconsistent: true,
				DownstreamOutcome: "recompute",
			},
		},
		DownstreamSummary: client.PromotionDownstreamSummary{
			Direct: 1, Downstream: 1, Inconsistent: 2, Restore: 1, Recompute: 1,
		},
		Delivery: client.PromotionDelivery{Action: "none", Reason: "rollback does not notify downstream"},
	}
	var buf bytes.Buffer
	printPromotionPlan(&buf, plan)
	out := buf.String()
	for _, want := range []string{
		"downstream policy: restore",
		"inconsistent=2 recompute=1 restore=1",
		"outcome=restore restoreTarget=target",
		"outcome=recompute",
		"inconsistent: currentOutput=current derived from removed",
		"action=none", "reason=rollback does not notify downstream",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("rollback dry-run output missing %q:\n%s", want, out)
		}
	}
}
