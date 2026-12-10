package cli

import (
	"strings"
	"testing"
)

func TestJobPruneCLI(t *testing.T) {
	f := newFakeDaemon()
	out, errOut, code := runCLI(t, f, nil, "job", "prune", "--older-than", "24h", "--dry-run")
	if code != 0 {
		t.Fatalf("dry-run exit=%d stderr=%s", code, errOut)
	}
	if !strings.Contains(out, "would prune scratch for 2 job(s) older than 24h0m0s") {
		t.Fatalf("dry-run output = %q", out)
	}

	out, errOut, code = runCLI(t, f, nil, "job", "prune", "--older-than", "24h")
	if code != 0 {
		t.Fatalf("prune exit=%d stderr=%s", code, errOut)
	}
	if !strings.Contains(out, "pruned scratch for 2 job(s) older than 24h0m0s") {
		t.Fatalf("prune output = %q", out)
	}

	if _, errOut, code = runCLI(t, f, nil, "job", "prune", "--older-than", "0s"); code == 0 {
		t.Fatalf("zero retention should fail; stderr=%s", errOut)
	}
}
