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

func TestRecoverySummaryCLIFailureClassHumanAndJSONAgreement(t *testing.T) {
	safetyNote := "replay preflight may refuse with unreplayable items if recorded inputs, pipeline version, image digest, carried outputs, or the recorded remote worker are unavailable"
	base := func(jobID, state string) *client.RecoverySummary {
		return &client.RecoverySummary{
			SchemaVersion: 1, JobID: jobID, Pipeline: "train", PipelineVersion: 2, State: state,
			Promotion: client.RecoveryPromotion{
				Status: client.RecoveryPromotionBlocked, Classification: "execution_failed",
				Policy: "require", Reasons: []client.RecoveryReason{}, Warnings: []client.RecoveryWarning{},
			},
			SuggestedActions: []client.RecoveryAction{},
			Preserved:        client.RecoveryPreserved{LogsAvailable: true},
		}
	}

	complete := base("job-complete", "failure")
	complete.Failure = client.RecoveryFailure{Category: client.RecoveryCategoryPublication, Reason: "egress: egress destination unavailable", CategorySource: client.RecoveryCategorySourceDerived}
	complete.Counts = client.RecoveryCounts{Total: 2, Processed: 2}
	complete.Output = client.RecoveryOutput{
		State: client.RecoveryOutputComplete, Commit: "out-complete", Branch: "master",
		Lifecycle: client.CommitLifecycleFinished, Publication: client.PublicationOutcomePublished,
	}
	complete.Promotion.Reasons = []client.RecoveryReason{{Code: "producer_failed", Blocking: true, Message: "egress: egress destination unavailable"}}
	complete.Preserved = client.RecoveryPreserved{DatumResults: true, SuccessfulDatums: 2, OutputCommit: "out-complete", OutputLifecycle: client.CommitLifecycleFinished, ManifestID: "man-complete", LogsAvailable: true}
	complete.SuggestedActions = []client.RecoveryAction{
		{Kind: client.RecoveryActionInspectInputs, Label: "Inspect inputs and job evidence", Command: "sandman explain job job-complete"},
		{Kind: client.RecoveryActionInspectLogs, Label: "Inspect logs", Command: "sandman logs job-complete"},
	}

	killed := base("job-killed", "killed")
	killed.Failure = client.RecoveryFailure{Category: client.RecoveryCategoryCancelled, Reason: "job cancelled", CategorySource: client.RecoveryCategorySourceDerived}
	killed.Counts = client.RecoveryCounts{Total: 3, Processed: 1, Failed: 1, Remaining: 1}
	killed.Output = client.RecoveryOutput{
		State: client.RecoveryOutputAbandoned, Commit: "out-killed", Branch: "master",
		Lifecycle: client.CommitLifecycleFinished, Publication: client.PublicationOutcomePublished,
		Empty: true,
	}
	killed.Promotion.Reasons = []client.RecoveryReason{
		{Code: "producer_cancelled", Blocking: true, Message: "producer execution was cancelled"},
		{Code: "producer_killed", Blocking: true, Message: "job cancelled"},
	}
	killed.Preserved = client.RecoveryPreserved{DatumResults: true, SuccessfulDatums: 1, OutputCommit: "out-killed", OutputLifecycle: client.CommitLifecycleFinished, ManifestID: "man-killed", LogsAvailable: true}
	killed.SuggestedActions = []client.RecoveryAction{
		{Kind: client.RecoveryActionInspectInputs, Label: "Inspect inputs and job evidence", Command: "sandman explain job job-killed"},
		{Kind: client.RecoveryActionInspectLogs, Label: "Inspect logs", Command: "sandman logs job-killed"},
		{Kind: client.RecoveryActionInspectFailedDatums, Label: "Inspect failed datums", Command: "sandman datum list job-killed"},
		{Kind: client.RecoveryActionRetryFailed, Label: "Retry failed datums with a failed-only replay", Command: "sandman job replay job-killed --failed-only", SafetyNote: safetyNote},
	}

	timeout := base("job-timeout", "killed")
	timeout.Failure = client.RecoveryFailure{Category: client.RecoveryCategoryTimeout, Reason: "job_timeout: execution deadline exceeded", CategorySource: client.RecoveryCategorySourceDerived}
	timeout.Output = client.RecoveryOutput{State: client.RecoveryOutputNone}
	timeout.Promotion.Status = client.RecoveryPromotionNotApplicable
	timeout.Promotion.Reasons = []client.RecoveryReason{
		{Code: "producer_killed", Blocking: true, Message: "job_timeout: execution deadline exceeded"},
		{Code: "timeout", Blocking: true, Message: "producer execution exceeded its deadline"},
	}
	timeout.Preserved = client.RecoveryPreserved{ManifestID: "man-timeout", LogsAvailable: false}
	timeout.SuggestedActions = []client.RecoveryAction{
		{Kind: client.RecoveryActionInspectInputs, Label: "Inspect inputs and job evidence", Command: "sandman explain job job-timeout"},
	}

	noOutput := base("job-nooutput", "failure")
	noOutput.Failure = client.RecoveryFailure{Category: client.RecoveryCategoryInputEnvironment, Reason: "context preflight: missing input binding", CategorySource: client.RecoveryCategorySourceDerived}
	noOutput.Output = client.RecoveryOutput{State: client.RecoveryOutputNone}
	noOutput.Promotion.Status = client.RecoveryPromotionNotApplicable
	noOutput.Promotion.Reasons = []client.RecoveryReason{{Code: "producer_failed", Blocking: true, Message: "context preflight: missing input binding"}}
	noOutput.Preserved = client.RecoveryPreserved{ManifestID: "man-nooutput", LogsAvailable: true}
	noOutput.SuggestedActions = []client.RecoveryAction{
		{Kind: client.RecoveryActionInspectInputs, Label: "Inspect inputs and job evidence", Command: "sandman explain job job-nooutput"},
		{Kind: client.RecoveryActionInspectLogs, Label: "Inspect logs", Command: "sandman logs job-nooutput"},
	}

	quality := base("job-quality", "failure")
	quality.Failure = client.RecoveryFailure{Category: client.RecoveryCategoryQualityRejected, Reason: "quality gate failed: row count mismatch", CategorySource: client.RecoveryCategorySourceDerived}
	quality.Counts = client.RecoveryCounts{Total: 2, Processed: 2}
	quality.Output = client.RecoveryOutput{
		State: client.RecoveryOutputAbandoned, Commit: "out-quality", Branch: "master",
		Lifecycle: client.CommitLifecycleAbandoned, Publication: client.PublicationOutcomeQuarantined,
	}
	quality.Promotion.Classification = "quality_rejected"
	quality.Promotion.Reasons = []client.RecoveryReason{
		{Code: "not_published", Blocking: true, Message: "output revision was not published"},
		{Code: "producer_failed", Blocking: true, Message: "quality gate failed: row count mismatch"},
		{Code: "quality_rejected", Blocking: true, Message: "quality gate failed"},
	}
	quality.Preserved = client.RecoveryPreserved{
		DatumResults: true, SuccessfulDatums: 2, OutputCommit: "out-quality",
		OutputLifecycle: client.CommitLifecycleAbandoned, ManifestID: "man-quality", LogsAvailable: true,
		Quarantine: &client.RecoveryQuarantine{
			Repository: "quarantine", Branch: "quarantine-job-quality", PathPrefix: ".quarantine", Commit: "qc1",
		},
	}
	quality.SuggestedActions = []client.RecoveryAction{
		{Kind: client.RecoveryActionInspectInputs, Label: "Inspect inputs and job evidence", Command: "sandman explain job job-quality"},
		{Kind: client.RecoveryActionInspectLogs, Label: "Inspect logs", Command: "sandman logs job-quality"},
	}

	cases := []struct {
		name       string
		summary    *client.RecoverySummary
		wantLines  []string
		notContain []string
	}{
		{
			name:    "complete",
			summary: complete,
			wantLines: []string{
				"recovery:",
				"  failure: publication — egress: egress destination unavailable",
				"  counts: total=2 processed=2 recovered=0 failed=0 skipped=0 remaining=0",
				"  output: complete (commit=out-complete lifecycle=finished publication=published)",
				"  promotion: blocked (producer_failed)",
				"  preserved: successfulDatums=2 output=out-complete (finished) manifest=man-complete logs=available",
				"    - Inspect logs: sandman logs job-complete",
			},
			notContain: []string{"inspect partial", "Retry failed datums", "warning:", "note:"},
		},
		{
			name:    "killed",
			summary: killed,
			wantLines: []string{
				"  failure: cancelled — job cancelled",
				"  counts: total=3 processed=1 recovered=0 failed=1 skipped=0 remaining=1",
				"  output: abandoned (commit=out-killed lifecycle=finished publication=published)",
				"  promotion: blocked (producer_cancelled, producer_killed)",
				"  preserved: successfulDatums=1 output=out-killed (finished) manifest=man-killed logs=available",
				"    - Inspect failed datums: sandman datum list job-killed",
				"    - Retry failed datums with a failed-only replay: sandman job replay job-killed --failed-only",
				"      warning: creates a new job on a replay branch; does not retry this job in place",
				"      note: " + safetyNote,
			},
			notContain: []string{"Inspect partial output", "output: partial"},
		},
		{
			name:    "timeout",
			summary: timeout,
			wantLines: []string{
				"  failure: timeout — job_timeout: execution deadline exceeded",
				"  counts: total=0 processed=0 recovered=0 failed=0 skipped=0 remaining=0",
				"  output: none",
				"  promotion: not_applicable (no output revision)",
				"  preserved: successfulDatums=0 manifest=man-timeout logs=unavailable",
				"    - Inspect inputs and job evidence: sandman explain job job-timeout",
			},
			notContain: []string{"output: complete", "Inspect logs", "Retry failed datums"},
		},
		{
			name:    "no-output",
			summary: noOutput,
			wantLines: []string{
				"  failure: input_or_environment — context preflight: missing input binding",
				"  output: none",
				"  promotion: not_applicable (no output revision)",
				"  preserved: successfulDatums=0 manifest=man-nooutput logs=available",
				"    - Inspect logs: sandman logs job-nooutput",
			},
			notContain: []string{"output: complete", "Retry failed datums"},
		},
		{
			name:    "quality rejection",
			summary: quality,
			wantLines: []string{
				"  failure: quality_rejected — quality gate failed: row count mismatch",
				"  output: abandoned (commit=out-quality lifecycle=abandoned publication=quarantined)",
				"  promotion: blocked (not_published, producer_failed, quality_rejected)",
				"  preserved: successfulDatums=2 output=out-quality (abandoned) quarantine=quarantine@quarantine-job-quality:.quarantine (commit=qc1) manifest=man-quality logs=available",
			},
			notContain: []string{"Inspect partial output", "Retry failed datums", "output: partial"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			summary := tc.summary
			job := recoveryCLIJob(summary)
			job.ID, job.State, job.Reason = summary.JobID, summary.State, summary.Failure.Reason
			job.OutputCommit = summary.Output.Commit
			explain := recoveryCLIExplain(summary)
			explain.ID, explain.State, explain.Reason = summary.JobID, summary.State, summary.Failure.Reason
			explain.OutputCommit = summary.Output.Commit
			if summary.State == "killed" {
				explain.Outcome = "killed"
			}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/api/v1/jobs/" + summary.JobID:
					_ = json.NewEncoder(w).Encode(job)
				case "/api/v1/explain/job/" + summary.JobID:
					_ = json.NewEncoder(w).Encode(explain)
				default:
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()

			var jobRecovery, explainRecovery map[string]any
			for _, tc := range []struct {
				args []string
				dest *map[string]any
			}{
				{[]string{"job", "inspect", summary.JobID, "--json"}, &jobRecovery},
				{[]string{"explain", "job", summary.JobID, "--json"}, &explainRecovery},
			} {
				out, errOut, code := runAssessmentCLI(t, srv, nil, tc.args...)
				if code != 0 || errOut != "" {
					t.Fatalf("%v exit=%d stderr=%q", tc.args, code, errOut)
				}
				var doc map[string]any
				if err := json.Unmarshal([]byte(out), &doc); err != nil {
					t.Fatalf("%v invalid JSON: %v\n%s", tc.args, err, out)
				}
				rec, ok := doc["recovery"].(map[string]any)
				if !ok {
					t.Fatalf("%v missing recovery: %v", tc.args, doc)
				}
				*tc.dest = rec
			}
			if !jsonEqual(jobRecovery, explainRecovery) {
				t.Fatalf("job/explain recovery mismatch:\n%v\n%v", jobRecovery, explainRecovery)
			}
			if jobRecovery["failure"].(map[string]any)["category"] != summary.Failure.Category ||
				jobRecovery["output"].(map[string]any)["state"] != summary.Output.State ||
				jobRecovery["promotion"].(map[string]any)["status"] != summary.Promotion.Status {
				t.Fatalf("recovery JSON does not match expected class: %v", jobRecovery)
			}

			for _, args := range [][]string{
				{"job", "inspect", summary.JobID},
				{"explain", "job", summary.JobID},
			} {
				human, errOut, code := runAssessmentCLI(t, srv, nil, args...)
				if code != 0 || errOut != "" {
					t.Fatalf("%v exit=%d stderr=%q", args, code, errOut)
				}
				for _, want := range tc.wantLines {
					if !strings.Contains(human, want) {
						t.Fatalf("%v human missing %q:\n%s", args, want, human)
					}
				}
				for _, forbidden := range tc.notContain {
					if strings.Contains(human, forbidden) {
						t.Fatalf("%v human contains forbidden %q:\n%s", args, forbidden, human)
					}
				}
			}
		})
	}
}
