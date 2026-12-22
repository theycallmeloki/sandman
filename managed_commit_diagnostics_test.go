package main

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"sandman/client"
	"sandman/internal/quality"
)

func TestManagedOutputCommitLifecycleManagedCommitDiagnosticsAcrossHealthGCAndPromotion(t *testing.T) {
	d, h, base, _ := promotionApplyFixture(t, quality.StatusPassed, false)
	mc, err := d.store.StartManagedCommit("data", "master", "rejected output", "job-jmx", "train")
	if err != nil {
		t.Fatalf("start managed commit: %v", err)
	}
	abandoned, err := d.store.AbandonManagedCommit(mc.ID, "quality gate rejected")
	if err != nil {
		t.Fatalf("abandon managed commit: %v", err)
	}
	if !abandoned.Finished || abandoned.Lifecycle != client.CommitLifecycleAbandoned {
		t.Fatalf("abandoned commit = %+v", abandoned)
	}

	rep, err := d.healthReport(time.Now().UTC())
	if err != nil {
		t.Fatalf("health report: %v", err)
	}
	if rep.ManagedCommits != 1 || rep.AbandonedCommits != 1 || rep.OpenManagedCommits != 0 || rep.RetainedCommits != 0 || rep.DiscardedCommits != 0 {
		t.Fatalf("health managed commits = total=%d open=%d abandoned=%d retained=%d discarded=%d",
			rep.ManagedCommits, rep.OpenManagedCommits, rep.AbandonedCommits, rep.RetainedCommits, rep.DiscardedCommits)
	}
	foundIssue := false
	for _, issue := range rep.Issues {
		if issue.Code == "abandoned_commits" && issue.Severity == "warning" && strings.Contains(issue.Message, "non-destructively") {
			foundIssue = true
		}
	}
	if !foundIssue {
		t.Fatalf("health issues missing abandoned_commits warning: %+v", rep.Issues)
	}

	// Destination names still promote normally; diagnostics do not block or
	// mutate the branch.
	code, raw := promotionTestPostPlan(t, h, client.PromotionPlanRequest{
		Source:           "data@staging",
		Destination:      "data@production",
		ValidationPolicy: "require",
	})
	if code != http.StatusOK {
		t.Fatalf("promotion plan status=%d body=%s", code, raw)
	}
	plan := promotionTestDecodePlan(t, raw)
	if plan.ManagedCommits == nil || plan.ManagedCommits.Total != 1 || plan.ManagedCommits.Abandoned != 1 || plan.ManagedCommits.Open != 0 {
		t.Fatalf("plan managed commits = %+v", plan.ManagedCommits)
	}
	foundWarning := false
	for _, w := range plan.Warnings {
		if strings.Contains(w, "abandoned managed output commit") && strings.Contains(w, "non-destructively") {
			foundWarning = true
		}
	}
	if !foundWarning {
		t.Fatalf("plan warnings missing abandoned managed commit diagnostic: %+v", plan.Warnings)
	}
	if head, err := d.store.BranchHead("data", "production"); err != nil || head != base.ID {
		t.Fatalf("plan mutated destination head = %q err=%v, want %s", head, err, base.ID)
	}

	gc, err := d.gcPlan(time.Now().UTC())
	if err != nil {
		t.Fatalf("gc plan: %v", err)
	}
	if gc.ManagedCommits != 1 || gc.AbandonedCommits != 1 || gc.OpenManagedCommits != 0 || gc.RetainedCommits != 0 || gc.DiscardedCommits != 0 {
		t.Fatalf("gc managed commits = %+v", gc)
	}
	foundNote := false
	for _, n := range gc.Notes {
		if strings.Contains(n, "abandoned managed output commit") && strings.Contains(n, "non-destructively") {
			foundNote = true
		}
	}
	if !foundNote {
		t.Fatalf("gc notes missing abandoned managed commit diagnostic: %+v", gc.Notes)
	}
	// Diagnostics and planning are non-destructive: the abandoned record
	// remains readable with its reason intact.
	after, err := d.store.LoadCommitByID(mc.ID)
	if err != nil || after == nil || after.Lifecycle != client.CommitLifecycleAbandoned || after.LifecycleReason != "quality gate rejected" {
		t.Fatalf("abandoned managed commit after diagnostics = %+v err=%v", after, err)
	}
}
