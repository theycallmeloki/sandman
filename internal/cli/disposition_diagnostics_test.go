package cli

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"sandman/client"
)

func degradedDispositionReport() client.HealthReport {
	rep := healthyTestReport()
	rep.Status = client.HealthStatusDegraded
	rep.ProducerDispositions = client.ProducerDispositionDiagnostics{
		Known:      true,
		Managed:    3,
		Valid:      2,
		Unknown:    1,
		Missing:    1,
		Unreadable: 0,
		Truncated:  true,
		Samples: []client.DispositionDiagnosticSample{
			{
				Repo: "data", OutputCommit: "aaaaaaaaaaaaaaaa", JobID: "job-unknown-1",
				Code: "producer_disposition_unknown", Severity: "warning",
				Path:        "dispositions/aaaaaaaaaaaaaaaa/job-job-unknown-1.json",
				Message:     "producer disposition is an explicit fail-closed unknown requiring review or backfill",
				Remediation: "review_producer_disposition",
			},
			{
				Repo: "data", OutputCommit: "bbbbbbbbbbbbbbbb", JobID: "job-missing-1",
				Code: "missing_producer_disposition", Severity: "violation",
				Path:        "dispositions/bbbbbbbbbbbbbbbb",
				Message:     "managed output revision has no durable producer disposition; promotion stays fail-closed until backfill or restore",
				Remediation: "backfill_producer_disposition",
			},
		},
		Remediations: []client.DispositionRemediation{
			{Code: "backfill_producer_disposition", Hint: "Run `sandman dispositions backfill` (bounded/resumable) or restore authoritative dispositions from a verified backup; never delete job records, commits, or dispositions to silence a finding."},
			{Code: "review_producer_disposition", Hint: "Inspect with `sandman explain commit <id>` or `sandman promote inspect`; restore missing producer evidence and rerun bounded `sandman dispositions backfill` or keep the revision ineligible. Do not delete job history."},
		},
	}
	rep.Issues = []client.HealthIssue{
		{Severity: "warning", Code: "producer_disposition_unknown", Message: "1 managed output revision(s) have an explicit fail-closed unknown producer disposition; inspect and rerun bounded `sandman dispositions backfill`; do not delete job history"},
	}
	return rep
}

func TestDoctorReportsUnknownDisposition(t *testing.T) {
	rep := degradedDispositionReport()
	h := healthHandler(t, rep)

	out, errOut, code := runDoctorBinary(t, h, nil, "doctor")
	if code != 0 || errOut != "" {
		t.Fatalf("doctor exit=%d stderr=%q", code, errOut)
	}
	for _, want := range []string{
		"dispositions", "3 managed", "1 unknown", "1 missing",
		"producer_disposition_unknown", "missing_producer_disposition",
		"remediation [backfill_producer_disposition]", "sandman dispositions backfill",
		"samples truncated",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("doctor output = %q, missing %q", out, want)
		}
	}
	if !strings.Contains(out, "Do not delete job history") && !strings.Contains(out, "never delete") {
		t.Fatalf("doctor output lacks non-deletion guidance: %q", out)
	}

	out, errOut, code = runDoctorBinary(t, h, nil, "doctor", "--json")
	if code != 0 || errOut != "" {
		t.Fatalf("doctor --json exit=%d stderr=%q", code, errOut)
	}
	var decoded client.HealthReport
	if err := json.Unmarshal([]byte(out), &decoded); err != nil {
		t.Fatalf("decode doctor json: %v (%q)", err, out)
	}
	if !decoded.ProducerDispositions.Known || decoded.ProducerDispositions.Unknown != 1 ||
		decoded.ProducerDispositions.Missing != 1 || len(decoded.ProducerDispositions.Samples) != 2 ||
		len(decoded.ProducerDispositions.Remediations) != 2 || !decoded.ProducerDispositions.Truncated {
		t.Fatalf("decoded diagnostics = %+v", decoded.ProducerDispositions)
	}

	// check consumes the same health snapshot and renders the same actionable
	// diagnostics without changing exit semantics for warnings.
	checkOut, errOut, code := runDoctorBinary(t, h, nil, "check")
	if code != 0 || errOut != "" {
		t.Fatalf("check exit=%d stderr=%q stdout=%q", code, errOut, checkOut)
	}
	for _, want := range []string{"dispositions:", "1 unknown", "remediation [backfill_producer_disposition]", "sandman dispositions backfill"} {
		if !strings.Contains(checkOut, want) {
			t.Fatalf("check output = %q, missing %q", checkOut, want)
		}
	}
	checkOut, _, code = runDoctorBinary(t, h, nil, "check", "--json")
	if code != 0 {
		t.Fatalf("check --json exit=%d stdout=%q", code, checkOut)
	}
	var checkDecoded client.HealthReport
	if err := json.Unmarshal([]byte(checkOut), &checkDecoded); err != nil {
		t.Fatalf("decode check --json: %v", err)
	}
	if !strings.Contains(checkOut, `"producerDispositions"`) || checkDecoded.ProducerDispositions.Unknown != 1 ||
		checkDecoded.ProducerDispositions.Missing != 1 {
		t.Fatalf("check --json missing disposition diagnostics: %s", checkOut)
	}

	out, errOut, code = runDoctorBinary(t, h, nil, "doctor", "--fail-on-critical")
	if code != 0 || errOut != "" {
		t.Fatalf("degraded disposition report failed critical gate: exit=%d stderr=%q stdout=%q", code, errOut, out)
	}
}

func TestDoctorAndCheckHealthyFixtureNoDispositionNoise(t *testing.T) {
	h := healthHandler(t, healthyTestReport())
	for _, args := range [][]string{{"doctor"}, {"check"}} {
		out, errOut, code := runDoctorBinary(t, h, nil, args...)
		if code != 0 || errOut != "" {
			t.Fatalf("%v exit=%d stderr=%q", args, code, errOut)
		}
		for _, unwanted := range []string{"dispositions", "remediation [", "sample ["} {
			if strings.Contains(out, unwanted) {
				t.Fatalf("%v healthy fixture emitted %q: %q", args, unwanted, out)
			}
		}
	}
}

func TestStatusCommandReportsDispositionDiagnostics(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/version":
			_ = json.NewEncoder(w).Encode(map[string]string{"version": "v-test"})
		case "/api/v1/hosts":
			_ = json.NewEncoder(w).Encode([]client.HostInfo{})
		case "/api/v1/pipelines":
			_ = json.NewEncoder(w).Encode([]client.PipelineInfo{})
		case "/api/v1/jobs":
			_ = json.NewEncoder(w).Encode([]client.Job{})
		case "/api/v1/health":
			_ = json.NewEncoder(w).Encode(degradedDispositionReport())
		default:
			http.NotFound(w, r)
		}
	})
	out, errOut, code := runDoctorBinary(t, handler, nil, "status")
	if code != 0 || errOut != "" {
		t.Fatalf("status exit=%d stderr=%q stdout=%q", code, errOut, out)
	}
	for _, want := range []string{"dispositions", "1 unknown", "1 missing", "sandman dispositions backfill"} {
		if !strings.Contains(out, want) {
			t.Fatalf("status output = %q, missing %q", out, want)
		}
	}

	healthy := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/version":
			_ = json.NewEncoder(w).Encode(map[string]string{"version": "v-test"})
		case "/api/v1/hosts":
			_ = json.NewEncoder(w).Encode([]client.HostInfo{})
		case "/api/v1/pipelines":
			_ = json.NewEncoder(w).Encode([]client.PipelineInfo{})
		case "/api/v1/jobs":
			_ = json.NewEncoder(w).Encode([]client.Job{})
		case "/api/v1/health":
			_ = json.NewEncoder(w).Encode(healthyTestReport())
		default:
			http.NotFound(w, r)
		}
	})
	out, errOut, code = runDoctorBinary(t, healthy, nil, "status")
	if code != 0 || errOut != "" {
		t.Fatalf("healthy status exit=%d stderr=%q stdout=%q", code, errOut, out)
	}
	if strings.Contains(out, "dispositions") || strings.Contains(out, "remediation [") {
		t.Fatalf("healthy status emitted disposition noise: %q", out)
	}
}
