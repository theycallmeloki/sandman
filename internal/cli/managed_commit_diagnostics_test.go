package cli

import (
	"encoding/json"
	"strings"
	"testing"

	"sandman/client"
)

func TestCheckAndDoctorRenderManagedCommitDiagnostics(t *testing.T) {
	rep := healthyTestReport()
	rep.ManagedCommits = 3
	rep.OpenManagedCommits = 1
	rep.AbandonedCommits = 2
	rep.RetainedCommits = 0
	rep.DiscardedCommits = 0
	h := healthHandler(t, rep)

	checkOut, errOut, code := runDoctorBinary(t, h, nil, "check")
	if code != 0 {
		t.Fatalf("check exit %d stderr=%q stdout=%q", code, errOut, checkOut)
	}
	for _, want := range []string{"managed commits: 3 total, 1 open, 2 abandoned, 0 retained, 0 discarded (non-destructive)"} {
		if !strings.Contains(checkOut, want) {
			t.Fatalf("check output = %q, missing %q", checkOut, want)
		}
	}

	doctorOut, errOut, code := runDoctorBinary(t, h, nil, "doctor")
	if code != 0 {
		t.Fatalf("doctor exit %d stderr=%q stdout=%q", code, errOut, doctorOut)
	}
	if !strings.Contains(doctorOut, "managed     3 commit(s): 1 open, 2 abandoned, 0 retained, 0 discarded (non-destructive)") {
		t.Fatalf("doctor output = %q", doctorOut)
	}
	jsonOut, errOut, code := runDoctorBinary(t, h, nil, "doctor", "--json")
	if code != 0 {
		t.Fatalf("doctor --json exit %d stderr=%q", code, errOut)
	}
	var decoded client.HealthReport
	if err := json.Unmarshal([]byte(jsonOut), &decoded); err != nil {
		t.Fatalf("decode doctor json: %v (%q)", err, jsonOut)
	}
	if decoded.ManagedCommits != 3 || decoded.OpenManagedCommits != 1 || decoded.AbandonedCommits != 2 {
		t.Fatalf("decoded managed commit diagnostics = %+v", decoded)
	}
}
