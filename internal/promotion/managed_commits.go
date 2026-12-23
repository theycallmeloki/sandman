package promotion

import (
	"fmt"

	"sandman/client"
)

// ManagedCommitWarning formats the read-only diagnostic warning for
// destination-repository managed output commits. Abandoned managed commits
// are terminal evidence: they never advance a branch and are retained
// non-destructively, so the warning names the count and the inspection
// surfaces instead of suggesting deletion.
func ManagedCommitWarning(repo string, diag *client.PromotionManagedCommitDiagnostics) string {
	if diag == nil || diag.Abandoned == 0 {
		return ""
	}
	return fmt.Sprintf("destination repository %q has %d abandoned managed output commit(s) retained non-destructively; inspect with sandman check/doctor/gc",
		repo, diag.Abandoned)
}
