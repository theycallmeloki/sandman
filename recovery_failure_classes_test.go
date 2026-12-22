package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"sandman/client"
)

// Failure-class recovery coverage. Each terminal failure class is derived
// from durable evidence alone and pins the full user-visible projection:
// failure category/source, counts, output disposition, promotion status and
// blocking codes, preserved work, suggested actions, and safety notes.

func recoveryFailureClassActions(t *testing.T, got []client.RecoveryAction, wantKinds ...string) {
	t.Helper()
	if kinds := recoveryActionKinds(got); !reflect.DeepEqual(kinds, wantKinds) {
		t.Fatalf("actions = %v, want %v", kinds, wantKinds)
	}
	for _, action := range got {
		if action.Kind == client.RecoveryActionRetryFailed {
			if action.SafetyNote != recoveryRetrySafetyNote {
				t.Fatalf("retry safety note = %q, want %q", action.SafetyNote, recoveryRetrySafetyNote)
			}
			continue
		}
		if action.SafetyNote != "" {
			t.Fatalf("non-retry action %+v unexpectedly carries a safety note", action)
		}
	}
}

func recoveryFailureClassDeterministic(t *testing.T, ev recoveryEvidence) *client.RecoverySummary {
	t.Helper()
	first := recoveryTestSummary(t, ev)
	second := recoveryTestSummary(t, ev)
	a, err := json.Marshal(first)
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(second)
	if err != nil {
		t.Fatal(err)
	}
	if string(a) != string(b) {
		t.Fatalf("summary JSON is not deterministic:\n%s\n%s", a, b)
	}
	// Arrays are always JSON arrays, never null.
	var doc map[string]any
	if err := json.Unmarshal(a, &doc); err != nil {
		t.Fatal(err)
	}
	for _, path := range [][]string{{"promotion", "reasons"}, {"promotion", "warnings"}, {"suggestedActions"}} {
		var cur any = doc
		for _, key := range path {
			cur = cur.(map[string]any)[key]
		}
		if _, ok := cur.([]any); !ok {
			t.Fatalf("%s is not a JSON array: %v", strings.Join(path, "."), cur)
		}
	}
	return first
}

func TestRecoverySummaryFailureClassMatrix(t *testing.T) {
	t.Run("partial datum failure retained output", func(t *testing.T) {
		rec := &jobRec{
			ID: "job-partial", Pipeline: "train", Version: 3, State: stateFailure,
			Reason:       "datum b.csv failed: exit 1; datum c.csv failed: exit 1",
			OutputCommit: "out-partial",
			DatumIDs:     []string{"a.csv", "b.csv", "c.csv", "d.csv"},
			DatumStates:  map[string]string{"a.csv": stateSuccess, "b.csv": stateFailure, "c.csv": stateFailure, "d.csv": stateSuccess},
			Processed:    2, Failed: 2,
			Manifest: &client.ReproducibilityManifest{ID: "man-partial", JobID: "job-partial"},
			Outcome: &client.JobOutcome{
				SchemaVersion: 1, Execution: "partial_failure", DataQuality: "passed",
				Publication: client.PublicationOutcomeRetained, OutputCommitLifecycle: client.CommitLifecycleRetained,
				PartialOutputPolicy: "retain", PublicationReason: "partial output retained by policy",
			},
		}
		assessment := recoveryTestAssessment("execution_failed", false,
			client.AssessmentReason{Code: "not_published", Blocking: true, Message: "output revision was not published"},
			client.AssessmentReason{Code: "partial_output", Blocking: true, Message: "partial output revision"},
			client.AssessmentReason{Code: "producer_failed", Blocking: true, Message: rec.Reason},
		)
		disp := recoveryTestDisposition(client.DispositionCompletenessPartial, "partial_output", "partial output retained by policy", "partial_output", "producer_failed")
		commit := &client.Commit{ID: "out-partial", Repo: "train", Branch: "master", Finished: true, Lifecycle: client.CommitLifecycleRetained}
		got := recoveryFailureClassDeterministic(t, recoveryEvidence{
			rec: rec, assessment: assessment, disposition: disp, commit: commit, logsAvailable: true,
		})
		if got.Failure != (client.RecoveryFailure{Category: client.RecoveryCategoryDatumFailure, Reason: rec.Reason, CategorySource: client.RecoveryCategorySourceDerived}) {
			t.Fatalf("failure = %+v", got.Failure)
		}
		if got.Counts != (client.RecoveryCounts{Total: 4, Processed: 2, Failed: 2}) {
			t.Fatalf("counts = %+v", got.Counts)
		}
		wantOutput := client.RecoveryOutput{
			State: client.RecoveryOutputPartial, Commit: "out-partial", Branch: "master",
			Lifecycle: client.CommitLifecycleRetained, Publication: client.PublicationOutcomeRetained,
			Partial: true, Empty: false, Reason: "partial output retained by policy",
		}
		if got.Output != wantOutput {
			t.Fatalf("output = %+v, want %+v", got.Output, wantOutput)
		}
		if got.Promotion.Status != client.RecoveryPromotionBlocked || got.Promotion.Classification != "execution_failed" ||
			got.Promotion.ProductionEligible || got.Promotion.Policy != "require" || got.Promotion.DestinationEvaluated {
			t.Fatalf("promotion = %+v", got.Promotion)
		}
		if codes := recoveryReasonCodesOf(got.Promotion.Reasons); !reflect.DeepEqual(codes, []string{"not_published", "partial_output", "producer_failed"}) {
			t.Fatalf("promotion reasons = %v", codes)
		}
		wantPreserved := client.RecoveryPreserved{
			DatumResults: true, SuccessfulDatums: 2, OutputCommit: "out-partial",
			OutputLifecycle: client.CommitLifecycleRetained, ManifestID: "man-partial", LogsAvailable: true,
		}
		if !reflect.DeepEqual(got.Preserved, wantPreserved) {
			t.Fatalf("preserved = %+v, want %+v", got.Preserved, wantPreserved)
		}
		recoveryFailureClassActions(t, got.SuggestedActions,
			client.RecoveryActionInspectInputs, client.RecoveryActionInspectLogs,
			client.RecoveryActionInspectFailedDatums, client.RecoveryActionInspectPartialOutput,
			client.RecoveryActionRetryFailed,
		)
	})

	t.Run("complete output after post-publication failure stays blocked", func(t *testing.T) {
		rec := &jobRec{
			ID: "job-complete", Pipeline: "train", Version: 3, State: stateFailure,
			Reason: "egress: egress destination unavailable", OutputCommit: "out-complete",
			DatumIDs:    []string{"d1", "d2"},
			DatumStates: map[string]string{"d1": stateSuccess, "d2": stateSuccess},
			Processed:   2,
			Manifest:    &client.ReproducibilityManifest{ID: "man-complete", JobID: "job-complete"},
			Outcome: &client.JobOutcome{
				SchemaVersion: 1, Execution: "success", DataQuality: "passed",
				Publication: client.PublicationOutcomePublished, OutputCommitLifecycle: client.CommitLifecycleFinished,
			},
		}
		assessment := recoveryTestAssessment("execution_failed", false,
			client.AssessmentReason{Code: "producer_failed", Blocking: true, Message: rec.Reason})
		disp := recoveryTestDisposition(client.DispositionCompletenessFailed, "producer_failed", "producer execution failed", "producer_failed")
		commit := &client.Commit{ID: "out-complete", Repo: "train", Branch: "master", Finished: true, Lifecycle: client.CommitLifecycleFinished}
		got := recoveryFailureClassDeterministic(t, recoveryEvidence{
			rec: rec, assessment: assessment, disposition: disp, commit: commit, logsAvailable: true,
		})
		if got.Failure.Category != client.RecoveryCategoryPublication || got.Failure.CategorySource != client.RecoveryCategorySourceDerived ||
			got.Failure.Reason != rec.Reason {
			t.Fatalf("failure = %+v", got.Failure)
		}
		if got.Counts != (client.RecoveryCounts{Total: 2, Processed: 2}) {
			t.Fatalf("counts = %+v", got.Counts)
		}
		wantOutput := client.RecoveryOutput{
			State: client.RecoveryOutputComplete, Commit: "out-complete", Branch: "master",
			Lifecycle: client.CommitLifecycleFinished, Publication: client.PublicationOutcomePublished,
		}
		if got.Output != wantOutput {
			t.Fatalf("output = %+v, want %+v", got.Output, wantOutput)
		}
		if got.Promotion.Status != client.RecoveryPromotionBlocked || got.Promotion.Classification != "execution_failed" {
			t.Fatalf("complete output must still be blocked: %+v", got.Promotion)
		}
		if codes := recoveryReasonCodesOf(got.Promotion.Reasons); !reflect.DeepEqual(codes, []string{"producer_failed"}) {
			t.Fatalf("promotion reasons = %v", codes)
		}
		if got.Promotion.Reasons[0].Message != rec.Reason || !got.Promotion.Reasons[0].Blocking {
			t.Fatalf("promotion reason = %+v", got.Promotion.Reasons[0])
		}
		wantPreserved := client.RecoveryPreserved{
			DatumResults: true, SuccessfulDatums: 2, OutputCommit: "out-complete",
			OutputLifecycle: client.CommitLifecycleFinished, ManifestID: "man-complete", LogsAvailable: true,
		}
		if !reflect.DeepEqual(got.Preserved, wantPreserved) {
			t.Fatalf("preserved = %+v, want %+v", got.Preserved, wantPreserved)
		}
		recoveryFailureClassActions(t, got.SuggestedActions,
			client.RecoveryActionInspectInputs, client.RecoveryActionInspectLogs,
		)
	})

	t.Run("killed with failed and unfinished datums offers only recorded replay", func(t *testing.T) {
		rec := &jobRec{
			ID: "job-killed", Pipeline: "train", Version: 2, State: stateKilled,
			Reason: "job cancelled", OutputCommit: "out-killed",
			DatumIDs:    []string{"d1", "d2", "d3"},
			DatumStates: map[string]string{"d1": stateSuccess, "d2": stateFailure, "d3": stateRunning},
			Processed:   1, Failed: 1,
			Manifest: &client.ReproducibilityManifest{ID: "man-killed", JobID: "job-killed"},
			Outcome: &client.JobOutcome{
				SchemaVersion: 1, Execution: "cancelled", DataQuality: "skipped",
				Publication: client.PublicationOutcomePublished, OutputCommitLifecycle: client.CommitLifecycleFinished,
			},
		}
		assessment := recoveryTestAssessment("execution_failed", false,
			client.AssessmentReason{Code: "producer_killed", Blocking: true, Message: rec.Reason})
		disp := recoveryTestDisposition(client.DispositionCompletenessAbandoned, "producer_cancelled", "producer execution was cancelled", "producer_cancelled", "producer_killed")
		commit := &client.Commit{ID: "out-killed", Repo: "train", Branch: "master", Finished: true, Empty: true, Lifecycle: client.CommitLifecycleFinished}
		got := recoveryFailureClassDeterministic(t, recoveryEvidence{
			rec: rec, assessment: assessment, disposition: disp, commit: commit, logsAvailable: true,
		})
		if got.Failure.Category != client.RecoveryCategoryCancelled || got.Failure.CategorySource != client.RecoveryCategorySourceDerived {
			t.Fatalf("failure = %+v", got.Failure)
		}
		if got.Counts != (client.RecoveryCounts{Total: 3, Processed: 1, Failed: 1, Remaining: 1}) {
			t.Fatalf("counts = %+v", got.Counts)
		}
		wantOutput := client.RecoveryOutput{
			State: client.RecoveryOutputAbandoned, Commit: "out-killed", Branch: "master",
			Lifecycle: client.CommitLifecycleFinished, Publication: client.PublicationOutcomePublished,
			Empty: true,
		}
		if got.Output != wantOutput {
			t.Fatalf("output = %+v, want %+v", got.Output, wantOutput)
		}
		if got.Promotion.Status != client.RecoveryPromotionBlocked {
			t.Fatalf("promotion = %+v", got.Promotion)
		}
		if codes := recoveryReasonCodesOf(got.Promotion.Reasons); !reflect.DeepEqual(codes, []string{"producer_cancelled", "producer_killed"}) {
			t.Fatalf("promotion reasons = %v", codes)
		}
		if got.Promotion.Reasons[0].Message != "producer execution was cancelled" || got.Promotion.Reasons[1].Message != rec.Reason {
			t.Fatalf("promotion messages = %+v", got.Promotion.Reasons)
		}
		wantPreserved := client.RecoveryPreserved{
			DatumResults: true, SuccessfulDatums: 1, OutputCommit: "out-killed",
			OutputLifecycle: client.CommitLifecycleFinished, ManifestID: "man-killed", LogsAvailable: true,
		}
		if !reflect.DeepEqual(got.Preserved, wantPreserved) {
			t.Fatalf("preserved = %+v, want %+v", got.Preserved, wantPreserved)
		}
		recoveryFailureClassActions(t, got.SuggestedActions,
			client.RecoveryActionInspectInputs, client.RecoveryActionInspectLogs,
			client.RecoveryActionInspectFailedDatums, client.RecoveryActionRetryFailed,
		)
	})

	t.Run("timeout takes precedence over late kill and unfinished datums", func(t *testing.T) {
		rec := &jobRec{
			ID: "job-timeout", Pipeline: "train", Version: 1, State: stateKilled,
			Reason: "phase_timeout: execution deadline exceeded at 2026-12-16T12:00:00Z", TimedOut: true,
			Timeout: &client.JobTimeout{
				SchemaVersion: client.JobTimeoutSchemaVersion, Configured: "1m",
				DeadlineAt: "2026-12-16T12:00:00Z", ExpiredAt: "2026-12-16T12:00:00Z",
				Reason: "phase_timeout: execution deadline exceeded at 2026-12-16T12:00:00Z", Phase: "evaluation",
			},
			OutputCommit: "out-timeout",
			DatumIDs:     []string{"d1", "d2", "d3"},
			DatumStates:  map[string]string{"d1": stateSuccess, "d2": stateRunning},
			Processed:    1,
			Manifest:     &client.ReproducibilityManifest{ID: "man-timeout", JobID: "job-timeout"},
			Outcome: &client.JobOutcome{
				SchemaVersion: 1, Execution: "cancelled", DataQuality: "skipped",
				Publication: client.PublicationOutcomePublished, OutputCommitLifecycle: client.CommitLifecycleFinished,
			},
		}
		assessment := recoveryTestAssessment("execution_failed", false,
			client.AssessmentReason{Code: "producer_killed", Blocking: true, Message: rec.Reason})
		disp := recoveryTestDisposition(client.DispositionCompletenessAbandoned, "producer_cancelled", "producer execution was cancelled", "producer_cancelled", "producer_killed")
		commit := &client.Commit{ID: "out-timeout", Repo: "train", Branch: "master", Finished: true, Empty: true, Lifecycle: client.CommitLifecycleFinished}
		got := recoveryFailureClassDeterministic(t, recoveryEvidence{
			rec: rec, assessment: assessment, disposition: disp, commit: commit, logsAvailable: true,
		})
		if got.Failure.Category != client.RecoveryCategoryTimeout || got.Failure.CategorySource != client.RecoveryCategorySourceDerived {
			t.Fatalf("failure = %+v", got.Failure)
		}
		if got.Counts != (client.RecoveryCounts{Total: 3, Processed: 1, Remaining: 2}) {
			t.Fatalf("counts = %+v", got.Counts)
		}
		if got.Output.State != client.RecoveryOutputAbandoned || got.Output.Empty != true ||
			got.Output.Lifecycle != client.CommitLifecycleFinished || got.Output.Publication != client.PublicationOutcomePublished ||
			got.Output.Partial {
			t.Fatalf("output = %+v", got.Output)
		}
		if got.Promotion.Status != client.RecoveryPromotionBlocked {
			t.Fatalf("promotion = %+v", got.Promotion)
		}
		if codes := recoveryReasonCodesOf(got.Promotion.Reasons); !reflect.DeepEqual(codes, []string{"producer_cancelled", "producer_killed", "timeout"}) {
			t.Fatalf("promotion reasons = %v", codes)
		}
		if got.Promotion.Reasons[2].Message != "producer execution exceeded its deadline" || !got.Promotion.Reasons[2].Blocking {
			t.Fatalf("timeout reason = %+v", got.Promotion.Reasons[2])
		}
		wantPreserved := client.RecoveryPreserved{
			DatumResults: true, SuccessfulDatums: 1, OutputCommit: "out-timeout",
			OutputLifecycle: client.CommitLifecycleFinished, ManifestID: "man-timeout", LogsAvailable: true,
		}
		if !reflect.DeepEqual(got.Preserved, wantPreserved) {
			t.Fatalf("preserved = %+v, want %+v", got.Preserved, wantPreserved)
		}
		if containsString(recoveryActionKinds(got.SuggestedActions), client.RecoveryActionRetryFailed) {
			t.Fatalf("timeout with zero failed datums offered retry: %+v", got.SuggestedActions)
		}
		recoveryFailureClassActions(t, got.SuggestedActions,
			client.RecoveryActionInspectInputs, client.RecoveryActionInspectLogs,
		)
	})

	t.Run("no-output preflight failure is not applicable for promotion", func(t *testing.T) {
		rec := &jobRec{
			ID: "job-nooutput", Pipeline: "train", Version: 2, State: stateFailure,
			Reason:   "context preflight: missing input binding",
			Manifest: &client.ReproducibilityManifest{ID: "man-nooutput", JobID: "job-nooutput"},
		}
		got := recoveryFailureClassDeterministic(t, recoveryEvidence{rec: rec, logsAvailable: true})
		if rec.Outcome != nil {
			t.Fatal("summary derivation mutated a legacy record without outcome")
		}
		if got.Failure.Category != client.RecoveryCategoryInputEnvironment || got.Failure.CategorySource != client.RecoveryCategorySourceDerived {
			t.Fatalf("failure = %+v", got.Failure)
		}
		if got.Counts != (client.RecoveryCounts{}) {
			t.Fatalf("counts = %+v", got.Counts)
		}
		if got.Output != (client.RecoveryOutput{State: client.RecoveryOutputNone}) {
			t.Fatalf("output = %+v, want bare none state", got.Output)
		}
		if got.Promotion.Status != client.RecoveryPromotionNotApplicable || got.Promotion.Classification != "unverified" ||
			got.Promotion.ProductionEligible {
			t.Fatalf("promotion = %+v", got.Promotion)
		}
		if codes := recoveryReasonCodesOf(got.Promotion.Reasons); !reflect.DeepEqual(codes, []string{"producer_failed"}) {
			t.Fatalf("promotion reasons = %v", codes)
		}
		wantPreserved := client.RecoveryPreserved{ManifestID: "man-nooutput", LogsAvailable: true}
		if !reflect.DeepEqual(got.Preserved, wantPreserved) {
			t.Fatalf("preserved = %+v, want %+v", got.Preserved, wantPreserved)
		}
		recoveryFailureClassActions(t, got.SuggestedActions,
			client.RecoveryActionInspectInputs, client.RecoveryActionInspectLogs,
		)
	})

	t.Run("quality rejection abandons output and blocks promotion", func(t *testing.T) {
		rec := &jobRec{
			ID: "job-quality", Pipeline: "train", Version: 2, State: stateFailure,
			Reason: "quality gate failed: row count mismatch", OutputCommit: "out-quality",
			DatumIDs:    []string{"d1", "d2"},
			DatumStates: map[string]string{"d1": stateSuccess, "d2": stateSuccess},
			Processed:   2,
			Quality:     &client.JobQuality{State: client.QualityStateFailed, Passed: false, Reason: "quality gate failed: row count mismatch"},
			Manifest:    &client.ReproducibilityManifest{ID: "man-quality", JobID: "job-quality"},
			Outcome: &client.JobOutcome{
				SchemaVersion: 1, Execution: "success", DataQuality: "rejected",
				Publication: client.PublicationOutcomeSuppressed, OutputCommitLifecycle: client.CommitLifecycleAbandoned,
			},
		}
		assessment := recoveryTestAssessment("quality_rejected", false,
			client.AssessmentReason{Code: "not_published", Blocking: true, Message: "output revision was not published"},
			client.AssessmentReason{Code: "producer_failed", Blocking: true, Message: rec.Reason},
			client.AssessmentReason{Code: "quality_rejected", Blocking: true, Message: "quality gate failed"},
		)
		disp := recoveryTestDisposition(client.DispositionCompletenessFailed, "quality_rejected", "quality gate rejected the produced revision", "not_published", "producer_failed", "quality_rejected")
		commit := &client.Commit{ID: "out-quality", Repo: "train", Branch: "master", Finished: true, Lifecycle: client.CommitLifecycleAbandoned}
		got := recoveryFailureClassDeterministic(t, recoveryEvidence{
			rec: rec, assessment: assessment, disposition: disp, commit: commit, logsAvailable: true,
		})
		if got.Failure.Category != client.RecoveryCategoryQualityRejected || got.Failure.CategorySource != client.RecoveryCategorySourceDerived {
			t.Fatalf("failure = %+v", got.Failure)
		}
		if got.Counts != (client.RecoveryCounts{Total: 2, Processed: 2}) {
			t.Fatalf("counts = %+v", got.Counts)
		}
		wantOutput := client.RecoveryOutput{
			State: client.RecoveryOutputAbandoned, Commit: "out-quality", Branch: "master",
			Lifecycle: client.CommitLifecycleAbandoned, Publication: client.PublicationOutcomeSuppressed,
		}
		if got.Output != wantOutput {
			t.Fatalf("output = %+v, want %+v", got.Output, wantOutput)
		}
		if got.Promotion.Status != client.RecoveryPromotionBlocked || got.Promotion.Classification != "quality_rejected" ||
			got.Promotion.ProductionEligible {
			t.Fatalf("promotion = %+v", got.Promotion)
		}
		if codes := recoveryReasonCodesOf(got.Promotion.Reasons); !reflect.DeepEqual(codes, []string{"not_published", "producer_failed", "quality_rejected"}) {
			t.Fatalf("promotion reasons = %v", codes)
		}
		if got.Promotion.Reasons[2].Message != "quality gate failed" || !got.Promotion.Reasons[2].Blocking {
			t.Fatalf("quality reason = %+v", got.Promotion.Reasons[2])
		}
		wantPreserved := client.RecoveryPreserved{
			DatumResults: true, SuccessfulDatums: 2, OutputCommit: "out-quality",
			OutputLifecycle: client.CommitLifecycleAbandoned, ManifestID: "man-quality", LogsAvailable: true,
		}
		if !reflect.DeepEqual(got.Preserved, wantPreserved) {
			t.Fatalf("preserved = %+v, want %+v", got.Preserved, wantPreserved)
		}
		recoveryFailureClassActions(t, got.SuggestedActions,
			client.RecoveryActionInspectInputs, client.RecoveryActionInspectLogs,
		)
	})

	t.Run("quality rejection with failed datums keeps datum_failure category", func(t *testing.T) {
		rec := &jobRec{
			ID: "job-both", Pipeline: "train", Version: 2, State: stateFailure,
			Reason: "datum b.csv failed: exited with status 1", OutputCommit: "out-both",
			DatumIDs:    []string{"a.csv", "b.csv"},
			DatumStates: map[string]string{"a.csv": stateSuccess, "b.csv": stateFailure},
			Processed:   1, Failed: 1,
			Quality:  &client.JobQuality{State: client.QualityStateFailed, Passed: false, Reason: "quality gate failed"},
			Manifest: &client.ReproducibilityManifest{ID: "man-both", JobID: "job-both"},
			Outcome: &client.JobOutcome{
				SchemaVersion: 1, Execution: "partial_failure", DataQuality: "rejected",
				Publication: client.PublicationOutcomeSuppressed, OutputCommitLifecycle: client.CommitLifecycleAbandoned,
			},
		}
		assessment := recoveryTestAssessment("quality_rejected", false,
			client.AssessmentReason{Code: "not_published", Blocking: true, Message: "output revision was not published"},
			client.AssessmentReason{Code: "partial_output", Blocking: true, Message: "partial output revision"},
			client.AssessmentReason{Code: "producer_failed", Blocking: true, Message: rec.Reason},
			client.AssessmentReason{Code: "quality_rejected", Blocking: true, Message: "quality gate failed"},
		)
		disp := recoveryTestDisposition(client.DispositionCompletenessPartial, "quality_rejected", "quality gate rejected the produced revision", "not_published", "partial_output", "producer_failed", "quality_rejected")
		commit := &client.Commit{ID: "out-both", Repo: "train", Branch: "master", Finished: true, Lifecycle: client.CommitLifecycleAbandoned}
		got := recoveryFailureClassDeterministic(t, recoveryEvidence{
			rec: rec, assessment: assessment, disposition: disp, commit: commit, logsAvailable: true,
		})
		if got.Failure.Category != client.RecoveryCategoryDatumFailure {
			t.Fatalf("failure category = %+v, want datum_failure precedence", got.Failure)
		}
		if got.Counts != (client.RecoveryCounts{Total: 2, Processed: 1, Failed: 1}) {
			t.Fatalf("counts = %+v", got.Counts)
		}
		if got.Output.State != client.RecoveryOutputAbandoned || !got.Output.Partial ||
			got.Output.Lifecycle != client.CommitLifecycleAbandoned {
			t.Fatalf("output = %+v", got.Output)
		}
		if codes := recoveryReasonCodesOf(got.Promotion.Reasons); !reflect.DeepEqual(codes, []string{"not_published", "partial_output", "producer_failed", "quality_rejected"}) {
			t.Fatalf("promotion reasons = %v", codes)
		}
		recoveryFailureClassActions(t, got.SuggestedActions,
			client.RecoveryActionInspectInputs, client.RecoveryActionInspectLogs,
			client.RecoveryActionInspectFailedDatums, client.RecoveryActionInspectPartialOutput,
			client.RecoveryActionRetryFailed,
		)
	})
}

// Every failure class must reach both API inspection surfaces identically,
// preserving existing fields and the recovery action/safety-note contract.
func TestRecoverySummaryFailureClassesAPIConsistency(t *testing.T) {
	f := newPromotionDispositionFixture(t)
	h := f.d.apiHandler()

	type wantRecovery struct {
		category    string
		counts      client.RecoveryCounts
		outputState string
		outputPub   string
		lifecycle   string
		promoStatus string
		hasLogs     bool
		manifestID  string
		successful  int
		actions     []string
	}
	cases := []struct {
		name string
		job  *jobRec
		want wantRecovery
	}{
		{
			name: "complete",
			job: &jobRec{
				ID: "job-api-complete", Pipeline: "train", Version: 2, State: stateFailure,
				Reason: "egress: egress destination unavailable", OutputCommit: "",
				DatumIDs: []string{"d1", "d2"}, DatumStates: map[string]string{"d1": stateSuccess, "d2": stateSuccess},
				Processed: 2,
				Outcome: &client.JobOutcome{
					SchemaVersion: 1, Execution: "success", DataQuality: "passed",
					Publication: client.PublicationOutcomePublished, OutputCommitLifecycle: client.CommitLifecycleFinished,
				},
			},
			want: wantRecovery{
				category: client.RecoveryCategoryPublication, counts: client.RecoveryCounts{Total: 2, Processed: 2},
				outputState: client.RecoveryOutputComplete, outputPub: client.PublicationOutcomePublished,
				lifecycle: client.CommitLifecycleFinished, promoStatus: client.RecoveryPromotionBlocked,
				hasLogs: true, manifestID: "manifest-job-api-complete", successful: 2,
				actions: []string{client.RecoveryActionInspectInputs, client.RecoveryActionInspectLogs},
			},
		},
		{
			name: "killed",
			job: &jobRec{
				ID: "job-api-killed", Pipeline: "train", Version: 2, State: stateKilled,
				Reason: "job cancelled", DatumIDs: []string{"d1", "d2", "d3"},
				DatumStates: map[string]string{"d1": stateSuccess, "d2": stateRunning},
				Processed:   1,
				Outcome: &client.JobOutcome{
					SchemaVersion: 1, Execution: "cancelled", DataQuality: "skipped",
					Publication: client.PublicationOutcomePublished, OutputCommitLifecycle: client.CommitLifecycleFinished,
				},
			},
			want: wantRecovery{
				category: client.RecoveryCategoryCancelled, counts: client.RecoveryCounts{Total: 3, Processed: 1, Remaining: 2},
				outputState: client.RecoveryOutputAbandoned, outputPub: client.PublicationOutcomePublished,
				lifecycle: client.CommitLifecycleFinished, promoStatus: client.RecoveryPromotionBlocked,
				hasLogs: true, manifestID: "manifest-job-api-killed", successful: 1,
				actions: []string{client.RecoveryActionInspectInputs, client.RecoveryActionInspectLogs},
			},
		},
		{
			name: "timeout",
			job: &jobRec{
				ID: "job-api-timeout", Pipeline: "train", Version: 2, State: stateKilled,
				Reason: "job_timeout: execution deadline exceeded at 2026-12-16T12:00:00Z", TimedOut: true,
				Timeout: &client.JobTimeout{
					SchemaVersion: client.JobTimeoutSchemaVersion, Configured: "1m",
					ExpiredAt: "2026-12-16T12:00:00Z", Reason: "job_timeout: execution deadline exceeded at 2026-12-16T12:00:00Z",
				},
			},
			want: wantRecovery{
				category: client.RecoveryCategoryTimeout, counts: client.RecoveryCounts{},
				outputState: client.RecoveryOutputNone, outputPub: "",
				lifecycle: "", promoStatus: client.RecoveryPromotionNotApplicable,
				hasLogs: true, manifestID: "manifest-job-api-timeout", successful: 0,
				actions: []string{client.RecoveryActionInspectInputs, client.RecoveryActionInspectLogs},
			},
		},
		{
			name: "no-output",
			job: &jobRec{
				ID: "job-api-nooutput", Pipeline: "train", Version: 2, State: stateFailure,
				Reason: "context preflight: missing input binding", OutputCommit: "",
			},
			want: wantRecovery{
				category: client.RecoveryCategoryInputEnvironment, counts: client.RecoveryCounts{},
				outputState: client.RecoveryOutputNone, outputPub: "",
				lifecycle: "", promoStatus: client.RecoveryPromotionNotApplicable,
				hasLogs: true, manifestID: "manifest-job-api-nooutput", successful: 0,
				actions: []string{client.RecoveryActionInspectInputs, client.RecoveryActionInspectLogs},
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			jobID := tc.job.ID
			if tc.name == "complete" || tc.name == "killed" {
				commitID := f.managedCommit(t, jobID, "train", "finished")
				tc.job.OutputCommit = commitID
			}
			tc.job.Manifest = &client.ReproducibilityManifest{ID: "manifest-" + jobID, JobID: jobID}
			f.writeJobRecord(t, tc.job)
			if err := os.MkdirAll(filepath.Join(f.d.state, "logs"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(f.d.logPath(jobID), []byte(`{"line":"boom"}`+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}

			jobDoc := dispositionInspectionGetMap(t, h, "/api/v1/jobs/"+jobID)
			explainDoc := dispositionInspectionGetMap(t, h, "/api/v1/explain/job/"+jobID)
			if jobDoc["state"] != tc.job.State || jobDoc["reason"] != tc.job.Reason {
				t.Fatalf("existing job fields changed: %v", jobDoc)
			}
			jobRecovery, ok := jobDoc["recovery"].(map[string]any)
			if !ok {
				t.Fatalf("job inspect missing recovery: %v", jobDoc)
			}
			explainRecovery, ok := explainDoc["recovery"].(map[string]any)
			if !ok {
				t.Fatalf("explain job missing recovery: %v", explainDoc)
			}
			if !reflect.DeepEqual(jobRecovery, explainRecovery) {
				t.Fatalf("job inspect and explain recovery differ:\n%v\n%v", jobRecovery, explainRecovery)
			}
			failure := jobRecovery["failure"].(map[string]any)
			if failure["category"] != tc.want.category {
				t.Fatalf("failure category = %v, want %s", failure, tc.want.category)
			}
			counts := jobRecovery["counts"].(map[string]any)
			if counts["total"] != float64(tc.want.counts.Total) ||
				counts["processed"] != float64(tc.want.counts.Processed) ||
				counts["failed"] != float64(tc.want.counts.Failed) ||
				counts["remaining"] != float64(tc.want.counts.Remaining) {
				t.Fatalf("counts = %v, want %+v", counts, tc.want.counts)
			}
			output := jobRecovery["output"].(map[string]any)
			if output["state"] != tc.want.outputState {
				t.Fatalf("output state = %v, want %s", output, tc.want.outputState)
			}
			if tc.want.outputState != client.RecoveryOutputNone {
				if output["publication"] != tc.want.outputPub || output["lifecycle"] != tc.want.lifecycle ||
					output["commit"] != tc.job.OutputCommit {
					t.Fatalf("output = %v", output)
				}
			} else if _, ok := output["lifecycle"]; ok {
				t.Fatalf("no-output summary emitted lifecycle: %v", output)
			}
			promotion := jobRecovery["promotion"].(map[string]any)
			if promotion["status"] != tc.want.promoStatus || promotion["policy"] != "require" ||
				promotion["destinationEvaluated"] != false {
				t.Fatalf("promotion = %v", promotion)
			}
			if promotion["status"] == client.RecoveryPromotionBlocked {
				reasons, _ := promotion["reasons"].([]any)
				if len(reasons) == 0 {
					t.Fatalf("blocked promotion has no reasons: %v", promotion)
				}
			}
			for _, key := range []string{"reasons", "warnings"} {
				if _, ok := promotion[key].([]any); !ok {
					t.Fatalf("promotion.%s not array: %v", key, promotion[key])
				}
			}
			preserved := jobRecovery["preserved"].(map[string]any)
			if preserved["logsAvailable"] != tc.want.hasLogs || preserved["manifestId"] != tc.want.manifestID ||
				preserved["successfulDatums"] != float64(tc.want.successful) {
				t.Fatalf("preserved = %v", preserved)
			}
			if tc.want.outputState != client.RecoveryOutputNone && preserved["outputCommit"] != tc.job.OutputCommit {
				t.Fatalf("preserved outputCommit = %v", preserved)
			}
			actions, ok := jobRecovery["suggestedActions"].([]any)
			if !ok {
				t.Fatalf("suggestedActions not array: %v", jobRecovery["suggestedActions"])
			}
			var gotKinds []string
			for _, raw := range actions {
				action := raw.(map[string]any)
				gotKinds = append(gotKinds, action["kind"].(string))
				if action["kind"] == client.RecoveryActionRetryFailed && action["safetyNote"] != recoveryRetrySafetyNote {
					t.Fatalf("retry action missing safety note: %v", action)
				}
				if action["kind"] != client.RecoveryActionRetryFailed {
					if _, ok := action["safetyNote"]; ok {
						t.Fatalf("non-retry action carries safety note: %v", action)
					}
				}
			}
			if !reflect.DeepEqual(gotKinds, tc.want.actions) {
				t.Fatalf("action kinds = %v, want %v", gotKinds, tc.want.actions)
			}

			var decodedJob client.Job
			raw := mustMarshalInspect(t, jobDoc)
			if err := json.Unmarshal(raw, &decodedJob); err != nil {
				t.Fatal(err)
			}
			var decodedExplain client.ExplainJob
			raw = mustMarshalInspect(t, explainDoc)
			if err := json.Unmarshal(raw, &decodedExplain); err != nil {
				t.Fatal(err)
			}
			if decodedJob.Recovery == nil || decodedExplain.Recovery == nil ||
				!reflect.DeepEqual(decodedJob.Recovery, decodedExplain.Recovery) {
				t.Fatalf("decoded recovery mismatch: job=%+v explain=%+v", decodedJob.Recovery, decodedExplain.Recovery)
			}
			if decodedJob.Recovery.Failure.Category != tc.want.category ||
				decodedJob.Recovery.Counts != tc.want.counts ||
				decodedJob.Recovery.Output.State != tc.want.outputState ||
				decodedJob.Recovery.Promotion.Status != tc.want.promoStatus {
				t.Fatalf("decoded recovery = %+v", decodedJob.Recovery)
			}
		})
	}

	// Quality rejection through the durable quality block: abandoned output,
	// blocked promotion, no retry action.
	t.Run("quality rejection", func(t *testing.T) {
		jobID := "job-api-quality"
		commitID := f.managedCommit(t, jobID, "train", "abandoned")
		job := promotionTestJobRec(jobID, "train", commitID, "manifest-"+jobID, nil)
		job.State = stateFailure
		job.Reason = "quality gate failed: row count mismatch"
		job.DatumIDs = []string{"d1"}
		job.DatumStates = map[string]string{"d1": stateSuccess}
		job.Processed = 1
		job.Quality = &client.JobQuality{State: client.QualityStateFailed, Passed: false, Reason: "quality gate failed: row count mismatch"}
		job.Outcome = &client.JobOutcome{
			SchemaVersion: 1, Execution: "success", DataQuality: "rejected",
			Publication: client.PublicationOutcomeSuppressed, OutputCommitLifecycle: client.CommitLifecycleAbandoned,
		}
		f.writeJobRecord(t, job)

		jobDoc := dispositionInspectionGetMap(t, h, "/api/v1/jobs/"+jobID)
		explainDoc := dispositionInspectionGetMap(t, h, "/api/v1/explain/job/"+jobID)
		jobRecovery, ok := jobDoc["recovery"].(map[string]any)
		if !ok {
			t.Fatalf("job inspect missing recovery: %v", jobDoc)
		}
		explainRecovery, ok := explainDoc["recovery"].(map[string]any)
		if !ok {
			t.Fatalf("explain job missing recovery: %v", explainDoc)
		}
		if !reflect.DeepEqual(jobRecovery, explainRecovery) {
			t.Fatalf("job inspect and explain recovery differ:\n%v\n%v", jobRecovery, explainRecovery)
		}
		if failure := jobRecovery["failure"].(map[string]any); failure["category"] != client.RecoveryCategoryQualityRejected {
			t.Fatalf("failure = %v", failure)
		}
		output := jobRecovery["output"].(map[string]any)
		if output["state"] != client.RecoveryOutputAbandoned || output["lifecycle"] != client.CommitLifecycleAbandoned ||
			output["publication"] != client.PublicationOutcomeSuppressed {
			t.Fatalf("output = %v", output)
		}
		promotion := jobRecovery["promotion"].(map[string]any)
		if promotion["status"] != client.RecoveryPromotionBlocked || promotion["productionEligible"] != false {
			t.Fatalf("promotion = %v", promotion)
		}
		reasons, _ := promotion["reasons"].([]any)
		foundQuality := false
		for _, raw := range reasons {
			if reason := raw.(map[string]any); reason["code"] == "quality_rejected" {
				foundQuality = true
			}
		}
		if !foundQuality {
			t.Fatalf("quality_rejected reason missing: %v", promotion["reasons"])
		}
		actions, _ := jobRecovery["suggestedActions"].([]any)
		for _, raw := range actions {
			action := raw.(map[string]any)
			if action["kind"] == client.RecoveryActionRetryFailed || action["kind"] == client.RecoveryActionInspectPartialOutput {
				t.Fatalf("quality rejection offered retry/partial action: %v", action)
			}
		}
	})
}
