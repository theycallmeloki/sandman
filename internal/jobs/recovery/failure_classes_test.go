package recovery

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"sandman/client"
	"sandman/internal/jobs"
	jobrecord "sandman/internal/jobs/record"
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
			if action.SafetyNote != RetrySafetyNote {
				t.Fatalf("retry safety note = %q, want %q", action.SafetyNote, RetrySafetyNote)
			}
			continue
		}
		if action.SafetyNote != "" {
			t.Fatalf("non-retry action %+v unexpectedly carries a safety note", action)
		}
	}
}

func recoveryFailureClassDeterministic(t *testing.T, ev Evidence) *client.RecoverySummary {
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
		rec := &jobrecord.Job{
			ID: "job-partial", Pipeline: "train", Version: 3, State: jobs.StateFailure,
			Reason:       "datum b.csv failed: exit 1; datum c.csv failed: exit 1",
			OutputCommit: "out-partial",
			DatumIDs:     []string{"a.csv", "b.csv", "c.csv", "d.csv"},
			DatumStates:  map[string]string{"a.csv": jobs.StateSuccess, "b.csv": jobs.StateFailure, "c.csv": jobs.StateFailure, "d.csv": jobs.StateSuccess},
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
		got := recoveryFailureClassDeterministic(t, Evidence{
			Rec: rec, Assessment: assessment, Disposition: disp, Commit: commit, LogsAvailable: true,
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
		rec := &jobrecord.Job{
			ID: "job-complete", Pipeline: "train", Version: 3, State: jobs.StateFailure,
			Reason: "egress: egress destination unavailable", OutputCommit: "out-complete",
			DatumIDs:    []string{"d1", "d2"},
			DatumStates: map[string]string{"d1": jobs.StateSuccess, "d2": jobs.StateSuccess},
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
		got := recoveryFailureClassDeterministic(t, Evidence{
			Rec: rec, Assessment: assessment, Disposition: disp, Commit: commit, LogsAvailable: true,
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
		rec := &jobrecord.Job{
			ID: "job-killed", Pipeline: "train", Version: 2, State: jobs.StateKilled,
			Reason: "job cancelled", OutputCommit: "out-killed",
			DatumIDs:    []string{"d1", "d2", "d3"},
			DatumStates: map[string]string{"d1": jobs.StateSuccess, "d2": jobs.StateFailure, "d3": "running"},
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
		got := recoveryFailureClassDeterministic(t, Evidence{
			Rec: rec, Assessment: assessment, Disposition: disp, Commit: commit, LogsAvailable: true,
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
		rec := &jobrecord.Job{
			ID: "job-timeout", Pipeline: "train", Version: 1, State: jobs.StateKilled,
			Reason: "phase_timeout: execution deadline exceeded at 2026-12-16T12:00:00Z", TimedOut: true,
			Timeout: &client.JobTimeout{
				SchemaVersion: client.JobTimeoutSchemaVersion, Configured: "1m",
				DeadlineAt: "2026-12-16T12:00:00Z", ExpiredAt: "2026-12-16T12:00:00Z",
				Reason: "phase_timeout: execution deadline exceeded at 2026-12-16T12:00:00Z", Phase: "evaluation",
			},
			OutputCommit: "out-timeout",
			DatumIDs:     []string{"d1", "d2", "d3"},
			DatumStates:  map[string]string{"d1": jobs.StateSuccess, "d2": "running"},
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
		got := recoveryFailureClassDeterministic(t, Evidence{
			Rec: rec, Assessment: assessment, Disposition: disp, Commit: commit, LogsAvailable: true,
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
		rec := &jobrecord.Job{
			ID: "job-nooutput", Pipeline: "train", Version: 2, State: jobs.StateFailure,
			Reason:   "context preflight: missing input binding",
			Manifest: &client.ReproducibilityManifest{ID: "man-nooutput", JobID: "job-nooutput"},
		}
		got := recoveryFailureClassDeterministic(t, Evidence{Rec: rec, LogsAvailable: true})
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
		rec := &jobrecord.Job{
			ID: "job-quality", Pipeline: "train", Version: 2, State: jobs.StateFailure,
			Reason: "quality gate failed: row count mismatch", OutputCommit: "out-quality",
			DatumIDs:    []string{"d1", "d2"},
			DatumStates: map[string]string{"d1": jobs.StateSuccess, "d2": jobs.StateSuccess},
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
		got := recoveryFailureClassDeterministic(t, Evidence{
			Rec: rec, Assessment: assessment, Disposition: disp, Commit: commit, LogsAvailable: true,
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
		rec := &jobrecord.Job{
			ID: "job-both", Pipeline: "train", Version: 2, State: jobs.StateFailure,
			Reason: "datum b.csv failed: exited with status 1", OutputCommit: "out-both",
			DatumIDs:    []string{"a.csv", "b.csv"},
			DatumStates: map[string]string{"a.csv": jobs.StateSuccess, "b.csv": jobs.StateFailure},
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
		got := recoveryFailureClassDeterministic(t, Evidence{
			Rec: rec, Assessment: assessment, Disposition: disp, Commit: commit, LogsAvailable: true,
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
