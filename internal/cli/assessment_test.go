package cli

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"

	"sandman/client"
)

func runAssessmentCLI(t *testing.T, srv *httptest.Server, extraEnv []string, args ...string) (string, string, int) {
	t.Helper()
	full := append([]string{"-addr", strings.TrimPrefix(srv.URL, "http://")}, args...)
	cmd := exec.Command(binPath, full...)
	if len(extraEnv) > 0 {
		cmd.Env = append(os.Environ(), extraEnv...)
	}
	var outB, errB bytes.Buffer
	cmd.Stdout = &outB
	cmd.Stderr = &errB
	err := cmd.Run()
	code := 0
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		} else {
			t.Fatalf("running %s %v: %v", binPath, args, err)
		}
	}
	return outB.String(), errB.String(), code
}

func assessmentCLIJob(id string, summary *client.AssessmentSummary) client.Job {
	job := client.Job{
		ID: id, Pipeline: "train", State: "success", Reason: "done",
		OutputCommit: "1111222233334444", Processed: 1,
	}
	if summary != nil {
		job.Assessment = summary
		if summary.Persisted {
			job.AssessmentID = summary.ID
			job.AssessmentHash = summary.AssessmentHash
		}
	}
	return job
}

func TestJobInspectRevisionAssessmentCLI(t *testing.T) {
	persisted := &client.AssessmentSummary{
		Available: true, Origin: client.AssessmentOriginPersisted, Persisted: true,
		ID: "ra-job-cli", AssessmentHash: "hash-cli", RulesVersion: 1,
		Classification: "production_ready", ProductionEligible: true,
		Reasons: []client.AssessmentReason{},
		Warnings: []client.AssessmentWarning{{
			Code: "quality_policy_absent", Message: "no quality policy was declared",
		}},
	}
	nonTerminal := assessmentCLIJob("j-nonterm", nil)
	nonTerminal.State = "running"
	nonTerminal.Reason = ""
	jobs := map[string]client.Job{
		"j1":        assessmentCLIJob("j1", persisted),
		"j-nonterm": nonTerminal,
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/v1/jobs/"):
			id := strings.TrimPrefix(r.URL.Path, "/api/v1/jobs/")
			job, ok := jobs[id]
			if !ok {
				http.NotFound(w, r)
				return
			}
			_ = json.NewEncoder(w).Encode(job)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	out, errOut, code := runAssessmentCLI(t, srv, nil, "job", "inspect", "j1", "--json")
	if code != 0 || errOut != "" {
		t.Fatalf("job inspect --json exit=%d stderr=%q", code, errOut)
	}
	var doc map[string]any
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("job inspect --json invalid: %v\n%s", err, out)
	}
	assessment, ok := doc["assessment"].(map[string]any)
	if !ok {
		t.Fatalf("job inspect --json missing assessment object: %v", doc)
	}
	for _, key := range []string{"available", "origin", "persisted", "rulesVersion", "classification", "productionEligible", "reasons", "warnings"} {
		if _, ok := assessment[key]; !ok {
			t.Fatalf("assessment missing %q: %v", key, assessment)
		}
	}
	if assessment["origin"] != "persisted" || assessment["persisted"] != true || assessment["available"] != true ||
		assessment["id"] != "ra-job-cli" || assessment["assessmentHash"] != "hash-cli" ||
		assessment["classification"] != "production_ready" || assessment["productionEligible"] != true {
		t.Fatalf("assessment summary = %v", assessment)
	}
	if _, ok := assessment["reasons"].([]any); !ok {
		t.Fatalf("assessment reasons is not an array: %v", assessment["reasons"])
	}
	warnings, ok := assessment["warnings"].([]any)
	if !ok || len(warnings) != 1 {
		t.Fatalf("assessment warnings = %v", assessment["warnings"])
	}
	for _, forbidden := range []string{"subject", "evidence", "publicationPolicy", "provenance"} {
		if _, ok := assessment[forbidden]; ok {
			t.Fatalf("assessment summary unexpectedly embeds %q: %v", forbidden, assessment)
		}
	}

	human, errOut, code := runAssessmentCLI(t, srv, nil, "job", "inspect", "j1")
	if code != 0 || errOut != "" {
		t.Fatalf("job inspect human exit=%d stderr=%q", code, errOut)
	}
	for _, want := range []string{
		"assessmentId",
		"ra-job-cli",
		"origin=persisted persisted=true available=true rulesVersion=1 id=ra-job-cli hash=hash-cli classification=production_ready productionEligible=true",
		"quality_policy_absent: no quality policy was declared",
	} {
		if !strings.Contains(human, want) {
			t.Fatalf("job inspect human missing %q:\n%s", want, human)
		}
	}

	// Absence case: non-terminal jobs omit the assessment in JSON and render
	// an explicit not-available line in human output.
	out, errOut, code = runAssessmentCLI(t, srv, nil, "job", "inspect", "j-nonterm", "--json")
	if code != 0 || errOut != "" {
		t.Fatalf("job inspect non-terminal exit=%d stderr=%q", code, errOut)
	}
	var absent map[string]any
	if err := json.Unmarshal([]byte(out), &absent); err != nil {
		t.Fatalf("job inspect non-terminal invalid: %v\n%s", err, out)
	}
	if _, ok := absent["assessment"]; ok {
		t.Fatalf("non-terminal job inspect should omit assessment: %v", absent)
	}
	human, errOut, code = runAssessmentCLI(t, srv, nil, "job", "inspect", "j-nonterm")
	if code != 0 || errOut != "" {
		t.Fatalf("job inspect non-terminal human exit=%d stderr=%q", code, errOut)
	}
	if !strings.Contains(human, "not available (job is not terminal)") {
		t.Fatalf("job inspect non-terminal missing assessment absence:\n%s", human)
	}
}

func TestRevisionAssessmentCLIRedaction(t *testing.T) {
	const sentinel = "sentinel-assessment-secret-7c1d"
	summary := &client.AssessmentSummary{
		Available: true, Origin: client.AssessmentOriginPersisted, Persisted: true,
		ID: "ra-redact", AssessmentHash: "hash-redact", RulesVersion: 1,
		Classification: "execution_failed", ProductionEligible: false,
		Reasons: []client.AssessmentReason{{
			Code: "producer_failed", Blocking: true,
			Message: "failed with password=" + sentinel,
		}},
		Warnings: []client.AssessmentWarning{},
	}
	job := assessmentCLIJob("j-redact", summary)
	job.State = "failure"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/jobs/j-redact":
			_ = json.NewEncoder(w).Encode(job)
		case "/api/v1/explain/job/j-redact":
			_ = json.NewEncoder(w).Encode(client.ExplainJob{
				ID: "j-redact", Pipeline: "train", State: "failure", Outcome: "failed",
				Reason: "failed", Assessment: summary,
				InputBindings: []client.ExplainInputBinding{}, Dependencies: []client.ExplainDependency{},
				Blockers: []string{}, GPUs: []int{}, Attempts: client.ExplainAttempts{FailedDatums: []client.ExplainFailedDatum{}},
				Logs: client.ExplainLogTail{Lines: []string{}}, Links: client.ExplainJobLinks{InputCommits: []string{}},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	env := []string{"SANDMAN_AUTH_USER=sandman", "SANDMAN_AUTH_PASSWORD=" + sentinel}

	for _, args := range [][]string{
		{"job", "inspect", "j-redact", "--json"},
		{"explain", "job", "j-redact", "--json"},
	} {
		out, errOut, code := runAssessmentCLI(t, srv, env, args...)
		if code != 0 || errOut != "" {
			t.Fatalf("%v exit=%d stderr=%q", args, code, errOut)
		}
		if strings.Contains(out, sentinel) || strings.Contains(errOut, sentinel) {
			t.Fatalf("%v leaked sentinel: stdout=%s stderr=%s", args, out, errOut)
		}
		if !strings.Contains(out, "[REDACTED]") {
			t.Fatalf("%v did not redact echoed credential: %s", args, out)
		}
	}
}
