package cli

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"sandman/client"
)

func recoveryCLISummary() *client.RecoverySummary {
	return &client.RecoverySummary{
		SchemaVersion: 1, JobID: "job-1", Pipeline: "train", PipelineVersion: 2, State: "failure",
		Failure: client.RecoveryFailure{
			Category:       client.RecoveryCategoryDatumFailure,
			Reason:         "datum b.csv failed: exited with status 1; datum c.csv failed: exited with status 1",
			CategorySource: client.RecoveryCategorySourceDerived,
		},
		Counts: client.RecoveryCounts{Total: 4, Processed: 2, Failed: 2},
		Output: client.RecoveryOutput{
			State: client.RecoveryOutputPartial, Commit: "out-1", Branch: "master",
			Lifecycle: client.CommitLifecycleRetained, Publication: client.PublicationOutcomeRetained,
			Partial: true, Reason: "partial output retained by policy",
		},
		Promotion: client.RecoveryPromotion{
			Status: client.RecoveryPromotionBlocked, Classification: "execution_failed",
			ProductionEligible: false, Policy: "require", DestinationEvaluated: false,
			Reasons: []client.RecoveryReason{
				{Code: "not_published", Blocking: true, Message: "output revision was not published"},
				{Code: "partial_output", Blocking: true, Message: "partial output revision"},
				{Code: "producer_failed", Blocking: true, Message: "datum b.csv failed: exited with status 1; datum c.csv failed: exited with status 1"},
			},
			Warnings: []client.RecoveryWarning{},
		},
		Preserved: client.RecoveryPreserved{
			DatumResults: true, SuccessfulDatums: 2, OutputCommit: "out-1",
			OutputLifecycle: client.CommitLifecycleRetained, ManifestID: "man-1", LogsAvailable: true,
		},
		SuggestedActions: []client.RecoveryAction{
			{Kind: client.RecoveryActionInspectInputs, Label: "Inspect inputs and job evidence", Command: "sandman explain job job-1"},
			{Kind: client.RecoveryActionInspectLogs, Label: "Inspect logs", Command: "sandman logs job-1"},
			{Kind: client.RecoveryActionInspectFailedDatums, Label: "Inspect failed datums", Command: "sandman datum list job-1"},
			{Kind: client.RecoveryActionInspectPartialOutput, Label: "Inspect partial output", Command: "sandman explain commit out-1"},
			{Kind: client.RecoveryActionRetryFailed, Label: "Retry failed datums with a failed-only replay", Command: "sandman job replay job-1 --failed-only", SafetyNote: "replay preflight may refuse with unreplayable items if recorded inputs, pipeline version, image digest, carried outputs, or the recorded remote worker are unavailable"},
		},
	}
}

func recoveryCLIJob(recovery *client.RecoverySummary) client.Job {
	return client.Job{
		ID: "job-1", Pipeline: "train", Version: 2, State: "failure",
		Reason:       "datum b.csv failed: exited with status 1; datum c.csv failed: exited with status 1",
		OutputCommit: "out-1", Processed: 2, Failed: 2, Recovery: recovery,
	}
}

func recoveryCLIExplain(recovery *client.RecoverySummary) client.ExplainJob {
	return client.ExplainJob{
		ID: "job-1", Pipeline: "train", PipelineVersion: 2, State: "failure", Outcome: "failed",
		Reason:       "datum b.csv failed: exited with status 1; datum c.csv failed: exited with status 1",
		OutputCommit: "out-1", Recovery: recovery,
		InputBindings: []client.ExplainInputBinding{}, Dependencies: []client.ExplainDependency{},
		Blockers: []string{}, GPUs: []int{},
		Attempts: client.ExplainAttempts{FailedDatums: []client.ExplainFailedDatum{}},
		Logs:     client.ExplainLogTail{Lines: []string{}}, Links: client.ExplainJobLinks{InputCommits: []string{}},
	}
}

func TestRecoverySummaryCLIJSONAndHumanAgreement(t *testing.T) {
	summary := recoveryCLISummary()
	job := recoveryCLIJob(summary)
	explain := recoveryCLIExplain(summary)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/jobs/job-1":
			_ = json.NewEncoder(w).Encode(job)
		case "/api/v1/explain/job/job-1":
			_ = json.NewEncoder(w).Encode(explain)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	var jobRecovery, explainRecovery map[string]any
	for _, tc := range []struct {
		name string
		args []string
		dest *map[string]any
	}{
		{"job inspect --json", []string{"job", "inspect", "job-1", "--json"}, &jobRecovery},
		{"explain job --json", []string{"explain", "job", "job-1", "--json"}, &explainRecovery},
	} {
		out, errOut, code := runAssessmentCLI(t, srv, nil, tc.args...)
		if code != 0 || errOut != "" {
			t.Fatalf("%s exit=%d stderr=%q", tc.name, code, errOut)
		}
		var doc map[string]any
		if err := json.Unmarshal([]byte(out), &doc); err != nil {
			t.Fatalf("%s invalid JSON: %v\n%s", tc.name, err, out)
		}
		if doc["id"] != "job-1" || doc["state"] != "failure" || doc["reason"] == "" {
			t.Fatalf("%s broke existing fields: %v", tc.name, doc)
		}
		rec, ok := doc["recovery"].(map[string]any)
		if !ok {
			t.Fatalf("%s missing recovery: %v", tc.name, doc)
		}
		*tc.dest = rec
	}
	if jobRecovery["schemaVersion"] != float64(1) || jobRecovery["jobId"] != "job-1" {
		t.Fatalf("job recovery identity = %v", jobRecovery)
	}
	if len(jobRecovery) != len(explainRecovery) {
		t.Fatalf("job/explain recovery shape differs: %v vs %v", jobRecovery, explainRecovery)
	}
	for key, want := range jobRecovery {
		got, ok := explainRecovery[key]
		if !ok || !jsonEqual(want, got) {
			t.Fatalf("job/explain recovery mismatch for %q: %v vs %v", key, want, got)
		}
	}
	// Arrays are always arrays, never null.
	promotion := jobRecovery["promotion"].(map[string]any)
	for _, key := range []string{"reasons", "warnings"} {
		if _, ok := promotion[key].([]any); !ok {
			t.Fatalf("promotion.%s not array: %v", key, promotion[key])
		}
	}
	if _, ok := jobRecovery["suggestedActions"].([]any); !ok {
		t.Fatalf("suggestedActions not array: %v", jobRecovery["suggestedActions"])
	}
	actions := jobRecovery["suggestedActions"].([]any)
	retry := actions[len(actions)-1].(map[string]any)
	if retry["kind"] != client.RecoveryActionRetryFailed ||
		retry["safetyNote"] != "replay preflight may refuse with unreplayable items if recorded inputs, pipeline version, image digest, carried outputs, or the recorded remote worker are unavailable" {
		t.Fatalf("retry action safety note = %v", retry)
	}

	for _, args := range [][]string{
		{"job", "inspect", "job-1"},
		{"explain", "job", "job-1"},
	} {
		human, errOut, code := runAssessmentCLI(t, srv, nil, args...)
		if code != 0 || errOut != "" {
			t.Fatalf("%v exit=%d stderr=%q", args, code, errOut)
		}
		order := []string{
			"recovery:",
			"  failure: datum_failure — datum b.csv failed: exited with status 1; datum c.csv failed: exited with status 1",
			"  counts: total=4 processed=2 recovered=0 failed=2 skipped=0 remaining=0",
			"  output: partial (commit=out-1 lifecycle=retained publication=retained)",
			"  promotion: blocked (not_published, partial_output, producer_failed)",
			"    - not_published: output revision was not published",
			"  preserved: successfulDatums=2 output=out-1 (retained) manifest=man-1 logs=available",
			"  suggested actions:",
			"    - Inspect inputs and job evidence: sandman explain job job-1",
			"    - Inspect logs: sandman logs job-1",
			"    - Inspect failed datums: sandman datum list job-1",
			"    - Inspect partial output: sandman explain commit out-1",
			"    - Retry failed datums with a failed-only replay: sandman job replay job-1 --failed-only",
			"      warning: creates a new job on a replay branch; does not retry this job in place",
			"      note: replay preflight may refuse with unreplayable items if recorded inputs, pipeline version, image digest, carried outputs, or the recorded remote worker are unavailable",
		}
		last := -1
		for _, want := range order {
			idx := strings.Index(human, want)
			if idx < 0 {
				t.Fatalf("%v human missing %q:\n%s", args, want, human)
			}
			if idx < last {
				t.Fatalf("%v human order wrong for %q:\n%s", args, want, human)
			}
			last = idx
		}
	}
}

func jsonEqual(a, b any) bool {
	aj, _ := json.Marshal(a)
	bj, _ := json.Marshal(b)
	return string(aj) == string(bj)
}

func TestRecoverySummaryCLIAbsentOnOlderDaemonAndRedactsSecrets(t *testing.T) {
	const sentinel = "sentinel-recovery-secret-91ab"
	// Older daemon: recovery absent, existing output unchanged in JSON and human.
	oldJob := client.Job{ID: "job-old", Pipeline: "train", State: "failure", Reason: "boom", Failed: 1}
	oldExplain := client.ExplainJob{ID: "job-old", Pipeline: "train", State: "failure", Outcome: "failed", Reason: "boom",
		InputBindings: []client.ExplainInputBinding{}, Dependencies: []client.ExplainDependency{}, Blockers: []string{}, GPUs: []int{},
		Attempts: client.ExplainAttempts{FailedDatums: []client.ExplainFailedDatum{}}, Logs: client.ExplainLogTail{Lines: []string{}},
		Links: client.ExplainJobLinks{InputCommits: []string{}}}
	// Redacted summary: sentinel appears in failure and promotion messages.
	redacted := recoveryCLISummary()
	redacted.Failure.Reason = "failed with password=" + sentinel
	redacted.Promotion.Reasons[2].Message = "failed with token=" + sentinel
	redJob := recoveryCLIJob(redacted)
	redJob.ID = "job-red"
	redExplain := recoveryCLIExplain(redacted)
	redExplain.ID = "job-red"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/jobs/job-old":
			_ = json.NewEncoder(w).Encode(oldJob)
		case "/api/v1/explain/job/job-old":
			_ = json.NewEncoder(w).Encode(oldExplain)
		case "/api/v1/jobs/job-red":
			_ = json.NewEncoder(w).Encode(redJob)
		case "/api/v1/explain/job/job-red":
			_ = json.NewEncoder(w).Encode(redExplain)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	for _, args := range [][]string{
		{"job", "inspect", "job-old", "--json"},
		{"explain", "job", "job-old", "--json"},
	} {
		out, errOut, code := runAssessmentCLI(t, srv, nil, args...)
		if code != 0 || errOut != "" {
			t.Fatalf("%v exit=%d stderr=%q", args, code, errOut)
		}
		var doc map[string]any
		if err := json.Unmarshal([]byte(out), &doc); err != nil {
			t.Fatalf("%v invalid JSON: %v", args, err)
		}
		if _, ok := doc["recovery"]; ok {
			t.Fatalf("%v fabricated recovery for older daemon: %v", args, doc["recovery"])
		}
	}
	for _, args := range [][]string{
		{"job", "inspect", "job-old"},
		{"explain", "job", "job-old"},
	} {
		human, errOut, code := runAssessmentCLI(t, srv, nil, args...)
		if code != 0 || errOut != "" {
			t.Fatalf("%v exit=%d stderr=%q", args, code, errOut)
		}
		if strings.Contains(human, "recovery:") {
			t.Fatalf("%v rendered recovery for older daemon:\n%s", args, human)
		}
	}
	env := []string{"SANDMAN_AUTH_PASSWORD=" + sentinel}
	for _, args := range [][]string{
		{"job", "inspect", "job-red", "--json"},
		{"explain", "job", "job-red", "--json"},
		{"job", "inspect", "job-red"},
		{"explain", "job", "job-red"},
	} {
		out, errOut, code := runAssessmentCLI(t, srv, env, args...)
		if code != 0 || errOut != "" {
			t.Fatalf("%v exit=%d stderr=%q", args, code, errOut)
		}
		if strings.Contains(out, sentinel) || strings.Contains(errOut, sentinel) {
			t.Fatalf("%v leaked sentinel: %s%s", args, out, errOut)
		}
		if !strings.Contains(out, "[REDACTED]") {
			t.Fatalf("%v did not redact secret: %s", args, out)
		}
	}
}

func TestRecoverySummaryCLIActionSafetyNotesAndOldDaemonFallback(t *testing.T) {
	base := recoveryCLISummary()
	if len(base.SuggestedActions) == 0 {
		t.Fatal("fixture missing actions")
	}
	var newOut bytes.Buffer
	printRecoverySummary(&newOut, base)
	retry := base.SuggestedActions[len(base.SuggestedActions)-1]
	if !strings.Contains(newOut.String(), "      note: "+retry.SafetyNote) {
		t.Fatalf("human output missing safety note:\n%s", newOut.String())
	}

	// Older daemon: retry action without safetyNote still renders the fixed
	// replay warning and never renders an invented note.
	oldDaemon := recoveryCLISummary()
	oldActions := append([]client.RecoveryAction(nil), oldDaemon.SuggestedActions...)
	oldActions[len(oldActions)-1].SafetyNote = ""
	oldDaemon.SuggestedActions = oldActions
	var oldOut bytes.Buffer
	printRecoverySummary(&oldOut, oldDaemon)
	if !strings.Contains(oldOut.String(), "warning: creates a new job on a replay branch; does not retry this job in place") {
		t.Fatalf("old-daemon retry warning missing:\n%s", oldOut.String())
	}
	if strings.Contains(oldOut.String(), "note:") {
		t.Fatalf("old-daemon output fabricated safety note:\n%s", oldOut.String())
	}

	// Quoted identifiers render verbatim and redact secrets; no actions
	// renders the explicit empty label.
	quoted := recoveryCLISummary()
	quoted.SuggestedActions = []client.RecoveryAction{{
		Kind: client.RecoveryActionInspectLogs, Label: "Inspect logs",
		Command: "sandman logs 'job '\\''1; password=sentinel-cli-action-secret'",
	}}
	var quotedOut bytes.Buffer
	printRecoverySummary(&quotedOut, quoted)
	if !strings.Contains(quotedOut.String(), "sandman logs 'job '\\''1; password=[REDACTED]") {
		t.Fatalf("quoted command not rendered/redacted:\n%s", quotedOut.String())
	}
	empty := recoveryCLISummary()
	empty.SuggestedActions = []client.RecoveryAction{}
	var emptyOut bytes.Buffer
	printRecoverySummary(&emptyOut, empty)
	if !strings.Contains(emptyOut.String(), "  suggested actions: (none)") {
		t.Fatalf("empty action rendering wrong:\n%s", emptyOut.String())
	}
}

func TestRecoverySummaryHumanPromotionWording(t *testing.T) {
	base := recoveryCLISummary()
	base.SuggestedActions = []client.RecoveryAction{}
	// blocked: exact codes and bounded messages.
	var blocked bytes.Buffer
	printRecoverySummary(&blocked, base)
	for _, want := range []string{
		"promotion: blocked (not_published, partial_output, producer_failed)",
		"    - partial_output: partial output revision",
	} {
		if !strings.Contains(blocked.String(), want) {
			t.Fatalf("blocked wording missing %q:\n%s", want, blocked.String())
		}
	}
	// unknown: explicit not-promotable/evidence-unavailable wording, never allowed.
	unknown := *base
	unknown.Promotion = client.RecoveryPromotion{
		Status: client.RecoveryPromotionUnknown, Classification: "unverified",
		Policy: "require", Reasons: []client.RecoveryReason{}, Warnings: []client.RecoveryWarning{},
	}
	var unknownOut bytes.Buffer
	printRecoverySummary(&unknownOut, &unknown)
	if !strings.Contains(unknownOut.String(), "promotion: unknown") ||
		!strings.Contains(unknownOut.String(), "blocked/not promotable") ||
		!strings.Contains(unknownOut.String(), "evidence unavailable") ||
		strings.Contains(unknownOut.String(), "promotion: allowed") {
		t.Fatalf("unknown promotion wording wrong:\n%s", unknownOut.String())
	}
	// allowed: revision-level eligibility under require, points at promote plan.
	allowed := *base
	allowed.Promotion = client.RecoveryPromotion{
		Status: client.RecoveryPromotionAllowed, Classification: "production_ready",
		ProductionEligible: true, Policy: "require", Reasons: []client.RecoveryReason{}, Warnings: []client.RecoveryWarning{},
	}
	var allowedOut bytes.Buffer
	printRecoverySummary(&allowedOut, &allowed)
	if !strings.Contains(allowedOut.String(), "revision-level eligibility under default require") ||
		!strings.Contains(allowedOut.String(), "sandman promote plan") ||
		strings.Contains(allowedOut.String(), "promotion applied") {
		t.Fatalf("allowed promotion wording wrong:\n%s", allowedOut.String())
	}
	// not applicable: zero output never presented as complete.
	none := *base
	none.Output = client.RecoveryOutput{State: client.RecoveryOutputNone}
	none.Promotion = client.RecoveryPromotion{
		Status: client.RecoveryPromotionNotApplicable, Classification: "execution_failed",
		Policy: "require", Reasons: []client.RecoveryReason{}, Warnings: []client.RecoveryWarning{},
	}
	var noneOut bytes.Buffer
	printRecoverySummary(&noneOut, &none)
	if !strings.Contains(noneOut.String(), "output: none") ||
		!strings.Contains(noneOut.String(), "promotion: not_applicable (no output revision)") ||
		strings.Contains(noneOut.String(), "output: complete") {
		t.Fatalf("none output wording wrong:\n%s", noneOut.String())
	}
}
