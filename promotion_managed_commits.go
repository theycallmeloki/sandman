package main

// Promotion managed-commit diagnostics are read-only, destination-repository
// scoped lifecycle counts. Abandoned managed commits are terminal evidence:
// they never advance a branch and are retained non-destructively.

import (
	"fmt"

	"sandman/client"
)

func (d *daemon) promotionManagedCommitDiagnostics(repo string) *client.PromotionManagedCommitDiagnostics {
	if d.store == nil {
		return nil
	}
	sum := d.store.ManagedCommitSummaryForRepo(repo)
	if sum.Total == 0 {
		return nil
	}
	return &client.PromotionManagedCommitDiagnostics{
		Total:     sum.Total,
		Open:      sum.Open,
		Abandoned: sum.Abandoned,
		Retained:  sum.Retained,
		Discarded: sum.Discarded,
	}
}

func promotionManagedCommitWarning(repo string, diag *client.PromotionManagedCommitDiagnostics) string {
	if diag == nil || diag.Abandoned == 0 {
		return ""
	}
	return fmt.Sprintf("destination repository %q has %d abandoned managed output commit(s) retained non-destructively; inspect with sandman check/doctor/gc",
		repo, diag.Abandoned)
}
