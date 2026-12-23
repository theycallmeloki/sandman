package promotion

import (
	"testing"

	"sandman/client"
)

func TestManagedCommitWarning(t *testing.T) {
	if got := ManagedCommitWarning("data", nil); got != "" {
		t.Fatalf("ManagedCommitWarning(nil) = %q, want empty", got)
	}
	if got := ManagedCommitWarning("data", &client.PromotionManagedCommitDiagnostics{Total: 2, Open: 1, Retained: 1}); got != "" {
		t.Fatalf("ManagedCommitWarning(no abandoned) = %q, want empty", got)
	}
	got := ManagedCommitWarning("data", &client.PromotionManagedCommitDiagnostics{Total: 2, Abandoned: 2})
	want := `destination repository "data" has 2 abandoned managed output commit(s) retained non-destructively; inspect with sandman check/doctor/gc`
	if got != want {
		t.Fatalf("ManagedCommitWarning = %q, want %q", got, want)
	}
}
