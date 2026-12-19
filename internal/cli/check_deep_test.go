package cli

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"sandman/client"
)

func deepCLIReport(status string, complete bool, findings []client.DeepFinding) client.DeepCheckReport {
	summary := client.DeepCheckSummary{ChecksRun: 2, FilesRead: 1, BytesRead: 10}
	if !complete {
		summary.ChecksFailed = 1
	}
	for _, f := range findings {
		if f.Severity == "violation" {
			summary.Violations++
		}
	}
	checks := []client.DeepCheckCheck{{ID: "record.parse", Status: "passed", Findings: 0}}
	if len(findings) > 0 {
		checks[0].Status = "violations"
		checks[0].Findings = len(findings)
		checks[0].Reason = findings[0].Message
	}
	if !complete {
		checks = append(checks, client.DeepCheckCheck{ID: "scan_budget_exceeded", Status: "incomplete", Findings: 1})
	}
	return client.DeepCheckReport{
		SchemaVersion: client.DeepCheckSchemaVersion,
		GeneratedAt:   "2026-12-19T12:00:00Z",
		Mode:          "full",
		Scope:         client.DeepCheckScope{},
		Status:        status,
		Complete:      complete,
		Truncated:     !complete,
		Limits: client.DeepCheckLimits{
			MaxNodes: 1000000, MaxEdges: 4000000, MaxFindings: 10000,
			MaxBytesRead: 64 << 20, MaxDurationMs: 60000, MaxHistoryDepth: 100000,
		},
		Summary:  summary,
		Checks:   checks,
		Findings: findings,
	}
}

func deepCLIHandler(t *testing.T, rep client.DeepCheckReport) http.Handler {
	t.Helper()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.Path != "/api/v1/check/deep" {
			w.WriteHeader(404)
			_, _ = w.Write([]byte(`{"error":"no such endpoint"}`))
			return
		}
		var req client.DeepCheckRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		if req.Repo == "missing" || req.Job == "missing" {
			w.WriteHeader(404)
			_, _ = w.Write([]byte(`{"error":"not found","code":"not_found"}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(rep)
	})
}

func TestCheckDeepCLIContract(t *testing.T) {
	violation := client.DeepFinding{
		Code: "record.parse", Severity: "violation", Subject: "pipelines/bad.json",
		Related: []string{}, Message: "authoritative record is unreadable",
		Remediation: client.DeepCheckRemediation{Code: "restore_authoritative_record", Hint: "restore from backup"},
	}
	failed := deepCLIReport("failed", true, []client.DeepFinding{violation})
	h := deepCLIHandler(t, failed)

	out, errOut, code := runDoctorBinary(t, h, nil, "check", "--deep", "--json")
	if code != 1 {
		t.Fatalf("failed --json exit=%d stderr=%q", code, errOut)
	}
	var rep client.DeepCheckReport
	if err := json.Unmarshal([]byte(out), &rep); err != nil {
		t.Fatalf("stdout report: %v (%q)", err, out)
	}
	if rep.Status != "failed" || rep.SchemaVersion != 1 || len(rep.Findings) != 1 {
		t.Fatalf("report = %+v", rep)
	}
	var env struct {
		Error struct {
			Code     string `json:"code"`
			ExitCode int    `json:"exitCode"`
		} `json:"error"`
	}
	if err := json.Unmarshal([]byte(errOut), &env); err != nil {
		t.Fatalf("stderr envelope: %v (%q)", err, errOut)
	}
	if env.Error.Code != "consistency_failed" || env.Error.ExitCode != 1 {
		t.Fatalf("envelope = %+v", env)
	}

	out, errOut, code = runDoctorBinary(t, h, nil, "check", "--deep")
	if code != 1 {
		t.Fatalf("failed human exit=%d stderr=%q", code, errOut)
	}
	for _, want := range []string{"deep check: status=failed", "record.parse", "restore_authoritative_record", "findings: 1"} {
		if !strings.Contains(out, want) {
			t.Fatalf("human output missing %q: %q", want, out)
		}
	}
	if strings.Contains(out, "\nok\n") || strings.HasPrefix(out, "ok") {
		t.Fatalf("failed human output printed ok: %q", out)
	}

	// Passed report with warning/allowed exits 0.
	passed := deepCLIReport("passed", true, []client.DeepFinding{{
		Code: "delivery.commit_open", Severity: "warning", Subject: "delivery:k", Related: []string{},
		Message: "in flight", Remediation: client.DeepCheckRemediation{Code: "reconcile_delivery", Hint: "wait"},
		AllowedReason: "in_flight_publication",
	}})
	out, errOut, code = runDoctorBinary(t, deepCLIHandler(t, passed), nil, "check", "--deep", "--json")
	if code != 0 || errOut != "" {
		t.Fatalf("warning report exit=%d stderr=%q out=%q", code, errOut, out)
	}
	var prep client.DeepCheckReport
	if err := json.Unmarshal([]byte(out), &prep); err != nil || prep.Status != "passed" {
		t.Fatalf("warning report = %+v err=%v", prep, err)
	}

	// Incomplete report must not print clean; human contains incomplete line.
	incomplete := deepCLIReport("failed", false, []client.DeepFinding{{
		Code: "scan_budget_exceeded", Severity: "violation", Subject: "scan", Related: []string{},
		Message: "budget", Remediation: client.DeepCheckRemediation{Code: "investigate_state_store", Hint: "scope"},
	}})
	out, errOut, code = runDoctorBinary(t, deepCLIHandler(t, incomplete), nil, "check", "--deep")
	if code != 1 || !strings.Contains(out, "incomplete") || !strings.Contains(out, "truncated: true") {
		t.Fatalf("incomplete human exit=%d out=%q stderr=%q", code, out, errOut)
	}

	// Usage errors: --repo/--job require --deep and are mutually exclusive.
	for _, args := range [][]string{
		{"check", "--repo", "data"},
		{"check", "--job", "job-1"},
		{"check", "--deep", "--repo", "data", "--job", "job-1"},
	} {
		_, errOut, code = runDoctorBinary(t, h, nil, append(args, "--json")...)
		if code != 2 {
			t.Fatalf("%v exit=%d want 2 stderr=%q", args, code, errOut)
		}
		if !strings.Contains(errOut, "usage_error") {
			t.Fatalf("%v stderr missing usage_error: %q", args, errOut)
		}
	}

	// Unknown target: not_found envelope, no clean report fabricated.
	out, errOut, code = runDoctorBinary(t, h, nil, "check", "--deep", "--repo", "missing", "--json")
	if code != 1 || strings.TrimSpace(out) != "" || !strings.Contains(errOut, `"not_found"`) {
		t.Fatalf("missing target code=%d out=%q stderr=%q", code, out, errOut)
	}
}
