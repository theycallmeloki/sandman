package cli

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"sandman/client"
)

func dispositionInspectCLISummary() *client.DispositionSummary {
	return &client.DispositionSummary{
		Available: true, Origin: client.DispositionOriginPersisted, Persisted: true, Required: true,
		ID: "pd-cli-0001", DispositionHash: "disp-hash-cli",
		Repo: "data", OutputCommit: "c-disp",
		Ownership: client.DispositionOwnershipManaged, Completeness: client.DispositionCompletenessPartial,
		State: "failure", Outcome: "partial_failure", Source: "settlement",
		ProducerKind: "job", ProducerJobID: "j-disp", Pipeline: "train", PipelineVersion: 2,
		Reason:             client.DispositionReason{Code: "partial_output", Message: "partial output retained"},
		BlockingReasons:    []string{"partial_output", "producer_failed"},
		PublicationOutcome: "retained", OutputCommitLifecycle: "retained",
		QualityEvidenceState: "passed",
		Digests: client.DispositionDigestSummary{
			Present: true, Scheme: "sha256-raw-v1",
			Commit: true, Job: true, Manifest: true, Assessment: true, PipelineVersion: true, Bindings: true,
		},
		RecordedAt:    "2026-12-16T12:00:00Z",
		ProducerCount: 1,
	}
}

func TestProducerDispositionInspectionCLI(t *testing.T) {
	disp := dispositionInspectCLISummary()
	assessment := &client.AssessmentSummary{
		Available: true, Origin: client.AssessmentOriginPersisted, Persisted: true,
		ID: "ra-j-disp", AssessmentHash: "assessment-hash-cli", RulesVersion: 1,
		Classification: "execution_failed", ProductionEligible: false,
		Reasons: []client.AssessmentReason{}, Warnings: []client.AssessmentWarning{},
		Disposition: disp,
	}
	job := client.Job{
		ID: "j-disp", Pipeline: "train", State: "failure", Reason: "partial failure",
		OutputCommit: "c-disp", Version: 2, Failed: 1, Processed: 1,
		DispositionID: disp.ID, DispositionHash: disp.DispositionHash,
		Assessment: assessment, Disposition: disp,
	}
	commit := client.Commit{
		ID: "c-disp", Repo: "data", Branch: "staging", Started: true, Finished: true,
		ManagedJobID: "j-disp", ManagedPipeline: "train", Lifecycle: "retained",
		Disposition: disp,
	}
	missingDisp := &client.DispositionSummary{
		Origin: client.DispositionOriginManual, Ownership: client.DispositionOwnershipManual,
		Required: false, Repo: "data", OutputCommit: "c-manual",
		Completeness:    client.DispositionCompletenessUnknown,
		Reason:          client.DispositionReason{Code: "manual_commit", Message: "no disposition is required"},
		BlockingReasons: []string{}, Digests: client.DispositionDigestSummary{},
	}
	manualCommit := client.Commit{
		ID: "c-manual", Repo: "data", Branch: "master", Started: true, Finished: true,
		Disposition: missingDisp,
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/jobs/j-disp":
			_ = json.NewEncoder(w).Encode(job)
		case "/api/v1/commits/c-disp":
			_ = json.NewEncoder(w).Encode(commit)
		case "/api/v1/commits/c-manual":
			_ = json.NewEncoder(w).Encode(manualCommit)
		case "/api/v1/explain/job/j-disp":
			_ = json.NewEncoder(w).Encode(client.ExplainJob{
				ID: "j-disp", Pipeline: "train", State: "failure", Outcome: "failed",
				Reason: "partial failure", Terminal: true, OutputCommit: "c-disp",
				Assessment: assessment, Disposition: disp,
				InputBindings: []client.ExplainInputBinding{}, Dependencies: []client.ExplainDependency{},
				Blockers: []string{}, GPUs: []int{},
				Attempts: client.ExplainAttempts{FailedDatums: []client.ExplainFailedDatum{}},
				Logs:     client.ExplainLogTail{Lines: []string{}},
				Links:    client.ExplainJobLinks{InputCommits: []string{}},
			})
		case "/api/v1/explain/commit/c-disp":
			_ = json.NewEncoder(w).Encode(client.ExplainCommit{
				ID: "c-disp", Repo: "data", Branch: "staging", Branches: []string{},
				Finished: true, Assessment: assessment, Disposition: disp,
				Deliveries: []client.ExplainDelivery{}, DownstreamJobs: []client.ExplainDownstreamJob{},
				Provenance: []string{}, StaleReasons: []string{}, Warnings: []string{},
				Changes: client.ExplainCommitChanges{Files: []client.ExplainFileChange{}},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	// job inspect --json: additive disposition anchors, summary, and assessment attachment.
	out, errOut, code := runAssessmentCLI(t, srv, nil, "job", "inspect", "j-disp", "--json")
	if code != 0 || errOut != "" {
		t.Fatalf("job inspect --json exit=%d stderr=%q", code, errOut)
	}
	var doc map[string]any
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("job inspect --json invalid: %v\n%s", err, out)
	}
	if doc["dispositionId"] != disp.ID || doc["dispositionHash"] != disp.DispositionHash {
		t.Fatalf("job inspect anchors = %v/%v", doc["dispositionId"], doc["dispositionHash"])
	}
	m, ok := doc["disposition"].(map[string]any)
	if !ok {
		t.Fatalf("job inspect missing disposition object: %v", doc)
	}
	if m["origin"] != "persisted" || m["ownership"] != "managed" || m["completeness"] != "partial" ||
		m["id"] != disp.ID || m["dispositionHash"] != disp.DispositionHash ||
		m["reason"].(map[string]any)["code"] != "partial_output" {
		t.Fatalf("job inspect disposition = %v", m)
	}
	assessmentDoc := doc["assessment"].(map[string]any)
	assessDisp, ok := assessmentDoc["disposition"].(map[string]any)
	if !ok || assessDisp["id"] != disp.ID || assessDisp["completeness"] != "partial" {
		t.Fatalf("job inspect assessment disposition = %v", assessmentDoc["disposition"])
	}

	// job inspect human output includes disposition anchors and bounded summary.
	human, errOut, code := runAssessmentCLI(t, srv, nil, "job", "inspect", "j-disp")
	if code != 0 || errOut != "" {
		t.Fatalf("job inspect human exit=%d stderr=%q", code, errOut)
	}
	for _, want := range []string{
		"dispositionId", "pd-cli-0001", "dispositionHash", "disp-hash-cli",
		"origin=persisted available=true persisted=true required=true id=pd-cli-0001 hash=disp-hash-cli ownership=managed completeness=partial state=failure outcome=partial_failure source=settlement",
		"reason=partial_output blocking=partial_output,producer_failed",
		"digests=commit,job,manifest,assessment,pipelineVersion,bindings",
		"partial output retained",
	} {
		if !strings.Contains(human, want) {
			t.Fatalf("job inspect human missing %q:\n%s", want, human)
		}
	}

	// commit inspect human output shows the same read-only summary.
	human, errOut, code = runAssessmentCLI(t, srv, nil, "commit", "inspect", "c-disp")
	if code != 0 || errOut != "" {
		t.Fatalf("commit inspect exit=%d stderr=%q", code, errOut)
	}
	for _, want := range []string{
		"disposition", "origin=persisted available=true persisted=true required=true id=pd-cli-0001",
		"ownership=managed completeness=partial", "blocking=partial_output,producer_failed",
		"partial output retained",
	} {
		if !strings.Contains(human, want) {
			t.Fatalf("commit inspect human missing %q:\n%s", want, human)
		}
	}

	// Manual/external commit: inspected read-only as manual, not managed-missing.
	human, errOut, code = runAssessmentCLI(t, srv, nil, "commit", "inspect", "c-manual")
	if code != 0 || errOut != "" {
		t.Fatalf("manual commit inspect exit=%d stderr=%q", code, errOut)
	}
	if !strings.Contains(human, "origin=manual") || !strings.Contains(human, "ownership=manual") ||
		!strings.Contains(human, "required=false") || !strings.Contains(human, "reason=manual_commit") {
		t.Fatalf("manual commit inspect output:\n%s", human)
	}

	// explain commit --json and explain job --json expose the same additive summary.
	for _, args := range [][]string{
		{"explain", "commit", "c-disp", "--json"},
		{"explain", "job", "j-disp", "--json"},
	} {
		out, errOut, code = runAssessmentCLI(t, srv, nil, args...)
		if code != 0 || errOut != "" {
			t.Fatalf("%v exit=%d stderr=%q", args, code, errOut)
		}
		var explainDoc map[string]any
		if err := json.Unmarshal([]byte(out), &explainDoc); err != nil {
			t.Fatalf("%v invalid JSON: %v\n%s", args, err, out)
		}
		m, ok := explainDoc["disposition"].(map[string]any)
		if !ok || m["id"] != disp.ID || m["completeness"] != "partial" ||
			m["reason"].(map[string]any)["code"] != "partial_output" {
			t.Fatalf("%v disposition = %v", args, explainDoc["disposition"])
		}
		a, ok := explainDoc["assessment"].(map[string]any)
		if !ok {
			t.Fatalf("%v missing assessment: %v", args, explainDoc)
		}
		ad, ok := a["disposition"].(map[string]any)
		if !ok || ad["id"] != disp.ID {
			t.Fatalf("%v assessment disposition = %v", args, a["disposition"])
		}
	}

	// explain human output renders the disposition line and reason message.
	for _, args := range [][]string{
		{"explain", "commit", "c-disp"},
		{"explain", "job", "j-disp"},
	} {
		human, errOut, code = runAssessmentCLI(t, srv, nil, args...)
		if code != 0 || errOut != "" {
			t.Fatalf("%v exit=%d stderr=%q", args, code, errOut)
		}
		for _, want := range []string{
			"disposition:", "id=pd-cli-0001", "completeness=partial",
			"blocking=partial_output,producer_failed", "partial output retained",
		} {
			if !strings.Contains(human, want) {
				t.Fatalf("%v human missing %q:\n%s", args, want, human)
			}
		}
	}
}

func TestProducerDispositionInspectionCLIRedaction(t *testing.T) {
	const sentinel = "sentinel-disposition-secret-a11"
	disp := dispositionInspectCLISummary()
	disp.Reason.Message = "producer failed with password=" + sentinel
	job := client.Job{
		ID: "j-redact", Pipeline: "train", State: "failure", Reason: "partial failure",
		OutputCommit: "c-disp", DispositionID: disp.ID, DispositionHash: disp.DispositionHash,
		Disposition: disp,
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/jobs/j-redact":
			_ = json.NewEncoder(w).Encode(job)
		case "/api/v1/explain/job/j-redact":
			_ = json.NewEncoder(w).Encode(client.ExplainJob{
				ID: "j-redact", Pipeline: "train", State: "failure", Outcome: "failed",
				Reason: "partial failure", Terminal: true, OutputCommit: "c-disp",
				Disposition:   disp,
				InputBindings: []client.ExplainInputBinding{}, Dependencies: []client.ExplainDependency{},
				Blockers: []string{}, GPUs: []int{},
				Attempts: client.ExplainAttempts{FailedDatums: []client.ExplainFailedDatum{}},
				Logs:     client.ExplainLogTail{Lines: []string{}},
				Links:    client.ExplainJobLinks{InputCommits: []string{}},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	env := []string{"SANDMAN_AUTH_USER=sandman", "SANDMAN_AUTH_PASSWORD=" + sentinel}
	for _, args := range [][]string{
		{"job", "inspect", "j-redact", "--json"},
		{"job", "inspect", "j-redact"},
		{"explain", "job", "j-redact", "--json"},
		{"explain", "job", "j-redact"},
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
