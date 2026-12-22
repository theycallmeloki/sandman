package main

import (
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"

	"sandman/client"
	"sandman/internal/disposition"
)

func recoveryTestAssessment(classification string, eligible bool, reasons ...client.AssessmentReason) *client.AssessmentSummary {
	if reasons == nil {
		reasons = []client.AssessmentReason{}
	}
	return &client.AssessmentSummary{
		Available:          true,
		Origin:             client.AssessmentOriginLegacyDerived,
		Classification:     classification,
		ProductionEligible: eligible,
		Reasons:            reasons,
		Warnings:           []client.AssessmentWarning{},
	}
}

func recoveryTestDisposition(completeness, reason, message string, blocking ...string) *client.DispositionSummary {
	if blocking == nil {
		blocking = []string{}
	}
	return &client.DispositionSummary{
		Available:       true,
		Origin:          client.DispositionOriginPersisted,
		Persisted:       true,
		Required:        true,
		Ownership:       client.DispositionOwnershipManaged,
		Completeness:    completeness,
		Reason:          client.DispositionReason{Code: reason, Message: message},
		BlockingReasons: blocking,
		ProducerCount:   1,
	}
}

func recoveryTestSummary(t *testing.T, ev recoveryEvidence) *client.RecoverySummary {
	t.Helper()
	s := buildRecoverySummary(ev)
	if s == nil {
		t.Fatal("buildRecoverySummary returned nil for terminal failure/killed job")
	}
	if s.SchemaVersion != 1 {
		t.Fatalf("schemaVersion = %d, want 1", s.SchemaVersion)
	}
	if s.Promotion.Reasons == nil || s.Promotion.Warnings == nil || s.SuggestedActions == nil {
		t.Fatalf("summary arrays must be non-nil: %+v", s)
	}
	c := s.Counts
	if c.Total != c.Processed+c.Recovered+c.Failed+c.Skipped+c.Remaining {
		t.Fatalf("count conservation violated: %+v", c)
	}
	if c.Total < 0 || c.Processed < 0 || c.Recovered < 0 || c.Failed < 0 || c.Skipped < 0 || c.Remaining < 0 {
		t.Fatalf("negative count: %+v", c)
	}
	return s
}

func recoveryReasonCodesOf(reasons []client.RecoveryReason) []string {
	out := make([]string, 0, len(reasons))
	for _, r := range reasons {
		out = append(out, r.Code)
	}
	return out
}

func recoveryActionKinds(actions []client.RecoveryAction) []string {
	out := make([]string, 0, len(actions))
	for _, a := range actions {
		out = append(out, a.Kind)
	}
	return out
}

func TestRecoverySummaryPartialDatumFailureRetainedOutput(t *testing.T) {
	rec := &jobRec{
		ID: "job-1", Pipeline: "train", Version: 2, State: stateFailure,
		Reason:       "datum b.csv failed: exited with status 1; datum c.csv failed: exited with status 1",
		OutputCommit: "out-1",
		DatumIDs:     []string{"a.csv", "b.csv", "c.csv", "d.csv"},
		DatumStates:  map[string]string{"a.csv": stateSuccess, "b.csv": stateFailure, "c.csv": stateFailure, "d.csv": stateSuccess},
		Processed:    2, Failed: 2,
		Manifest: &client.ReproducibilityManifest{ID: "man-1", JobID: "job-1"},
		Outcome: &client.JobOutcome{
			SchemaVersion: 1, Execution: "partial_failure", DataQuality: "passed",
			Publication:           client.PublicationOutcomeRetained,
			OutputCommitLifecycle: client.CommitLifecycleRetained,
			PartialOutputPolicy:   "retain",
			PublicationReason:     "partial output retained by policy",
		},
	}
	assessment := recoveryTestAssessment("execution_failed", false,
		client.AssessmentReason{Code: "producer_failed", Blocking: true, Message: rec.Reason},
		client.AssessmentReason{Code: "not_published", Blocking: true, Message: "output revision was not published"},
		client.AssessmentReason{Code: "partial_output", Blocking: true, Message: "partial output revision"},
	)
	disp := recoveryTestDisposition(client.DispositionCompletenessPartial, "partial_output", "partial output retained by policy", "partial_output", "producer_failed")
	commit := &client.Commit{ID: "out-1", Repo: "train", Branch: "master", Finished: true, Lifecycle: client.CommitLifecycleRetained}
	got := recoveryTestSummary(t, recoveryEvidence{
		rec: rec, assessment: assessment, disposition: disp, commit: commit, logsAvailable: true,
	})
	if got.JobID != "job-1" || got.Pipeline != "train" || got.PipelineVersion != 2 || got.State != stateFailure {
		t.Fatalf("identity = %+v", got)
	}
	if got.Failure.Category != client.RecoveryCategoryDatumFailure || got.Failure.CategorySource != client.RecoveryCategorySourceDerived || got.Failure.Reason != rec.Reason {
		t.Fatalf("failure = %+v", got.Failure)
	}
	if got.Counts != (client.RecoveryCounts{Total: 4, Processed: 2, Failed: 2}) {
		t.Fatalf("counts = %+v", got.Counts)
	}
	wantOutput := client.RecoveryOutput{
		State: client.RecoveryOutputPartial, Commit: "out-1", Branch: "master",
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
	if got.Promotion.Reasons[0].Message != "output revision was not published" ||
		got.Promotion.Reasons[1].Message != "partial output revision" ||
		got.Promotion.Reasons[2].Message != rec.Reason ||
		!got.Promotion.Reasons[0].Blocking {
		t.Fatalf("promotion reason messages = %+v", got.Promotion.Reasons)
	}
	wantPreserved := client.RecoveryPreserved{
		DatumResults: true, SuccessfulDatums: 2, OutputCommit: "out-1",
		OutputLifecycle: client.CommitLifecycleRetained, ManifestID: "man-1", LogsAvailable: true,
	}
	if !reflect.DeepEqual(got.Preserved, wantPreserved) {
		t.Fatalf("preserved = %+v, want %+v", got.Preserved, wantPreserved)
	}
	wantActions := []client.RecoveryAction{
		{Kind: client.RecoveryActionInspectInputs, Label: "Inspect inputs and job evidence", Command: "sandman explain job job-1"},
		{Kind: client.RecoveryActionInspectLogs, Label: "Inspect logs", Command: "sandman logs job-1"},
		{Kind: client.RecoveryActionInspectFailedDatums, Label: "Inspect failed datums", Command: "sandman datum list job-1"},
		{Kind: client.RecoveryActionInspectPartialOutput, Label: "Inspect partial output", Command: "sandman explain commit out-1"},
		{Kind: client.RecoveryActionRetryFailed, Label: "Retry failed datums with a failed-only replay", Command: "sandman job replay job-1 --failed-only", SafetyNote: recoveryRetrySafetyNote},
	}
	if !reflect.DeepEqual(got.SuggestedActions, wantActions) {
		t.Fatalf("actions = %+v", got.SuggestedActions)
	}
	// Deterministic JSON projection.
	a, _ := json.Marshal(got)
	b, _ := json.Marshal(buildRecoverySummary(recoveryEvidence{
		rec: rec, assessment: assessment, disposition: disp, commit: commit, logsAvailable: true,
	}))
	if string(a) != string(b) {
		t.Fatalf("summary JSON is not deterministic:\n%s\n%s", a, b)
	}
}

func TestRecoverySummaryCancelledKilledUnfinishedDatums(t *testing.T) {
	rec := &jobRec{
		ID: "job-2", Pipeline: "train", Version: 2, State: stateKilled,
		Reason: "job cancelled", OutputCommit: "out-2",
		DatumIDs:    []string{"d1", "d2", "d3", "d4", "d5"},
		DatumStates: map[string]string{"d1": stateSuccess, "d2": stateSuccess},
		Manifest:    &client.ReproducibilityManifest{ID: "man-2", JobID: "job-2"},
		Outcome: &client.JobOutcome{
			SchemaVersion: 1, Execution: "cancelled", DataQuality: "skipped",
			Publication:           client.PublicationOutcomePublished,
			OutputCommitLifecycle: client.CommitLifecycleFinished,
		},
	}
	assessment := recoveryTestAssessment("execution_failed", false,
		client.AssessmentReason{Code: "producer_killed", Blocking: true, Message: "job cancelled"},
	)
	disp := recoveryTestDisposition(client.DispositionCompletenessAbandoned, "producer_cancelled", "producer execution was cancelled", "producer_cancelled", "producer_killed")
	commit := &client.Commit{ID: "out-2", Repo: "train", Branch: "master", Finished: true, Empty: true, Lifecycle: client.CommitLifecycleFinished}
	got := recoveryTestSummary(t, recoveryEvidence{rec: rec, assessment: assessment, disposition: disp, commit: commit, logsAvailable: true})
	if got.Failure.Category != client.RecoveryCategoryCancelled || got.Failure.CategorySource != client.RecoveryCategorySourceDerived {
		t.Fatalf("failure = %+v", got.Failure)
	}
	if got.Counts != (client.RecoveryCounts{Total: 5, Processed: 2, Remaining: 3}) {
		t.Fatalf("counts = %+v", got.Counts)
	}
	if got.Output.State != client.RecoveryOutputAbandoned || got.Output.Empty != true || got.Output.Partial ||
		got.Output.Lifecycle != client.CommitLifecycleFinished || got.Output.Publication != client.PublicationOutcomePublished {
		t.Fatalf("output = %+v", got.Output)
	}
	if got.Promotion.Status != client.RecoveryPromotionBlocked {
		t.Fatalf("promotion = %+v", got.Promotion)
	}
	if codes := recoveryReasonCodesOf(got.Promotion.Reasons); !reflect.DeepEqual(codes, []string{"producer_cancelled", "producer_killed"}) {
		t.Fatalf("reasons = %v", codes)
	}
	if got.Promotion.Reasons[0].Message != "producer execution was cancelled" ||
		got.Promotion.Reasons[1].Message != "job cancelled" {
		t.Fatalf("reason messages = %+v", got.Promotion.Reasons)
	}
	if got.Preserved.SuccessfulDatums != 2 || got.Preserved.OutputCommit != "out-2" || got.Preserved.OutputLifecycle != client.CommitLifecycleFinished {
		t.Fatalf("preserved = %+v", got.Preserved)
	}
	if kinds := recoveryActionKinds(got.SuggestedActions); !reflect.DeepEqual(kinds, []string{client.RecoveryActionInspectInputs, client.RecoveryActionInspectLogs}) {
		t.Fatalf("actions = %v", kinds)
	}
}

func TestRecoverySummaryTimeoutAndQueuedCancel(t *testing.T) {
	timeout := &jobRec{
		ID: "job-timeout", Pipeline: "train", Version: 1, State: stateKilled,
		Reason:   "job_timeout: execution deadline exceeded at 2026-12-16T12:00:00Z",
		TimedOut: true,
		Timeout:  &client.JobTimeout{Configured: "1m", ExpiredAt: "2026-12-16T12:00:00Z", Reason: "job_timeout: execution deadline exceeded at 2026-12-16T12:00:00Z"},
	}
	timeoutAssessment := recoveryTestAssessment("execution_failed", false,
		client.AssessmentReason{Code: "producer_killed", Blocking: true, Message: timeout.Reason},
	)
	got := recoveryTestSummary(t, recoveryEvidence{rec: timeout, assessment: timeoutAssessment})
	if got.Failure.Category != client.RecoveryCategoryTimeout || got.Counts.Total != 0 || got.Counts.Remaining != 0 {
		t.Fatalf("timeout summary = %+v", got)
	}
	if got.Output.State != client.RecoveryOutputNone || got.Promotion.Status != client.RecoveryPromotionNotApplicable {
		t.Fatalf("zero-output timeout output/promotion = %+v / %+v", got.Output, got.Promotion)
	}
	if !containsString(recoveryReasonCodesOf(got.Promotion.Reasons), "producer_killed") || !containsString(recoveryReasonCodesOf(got.Promotion.Reasons), "timeout") {
		t.Fatalf("timeout reasons = %+v", got.Promotion.Reasons)
	}
	if kinds := recoveryActionKinds(got.SuggestedActions); !reflect.DeepEqual(kinds, []string{client.RecoveryActionInspectInputs}) {
		t.Fatalf("timeout actions = %v", kinds)
	}

	// A queued cancel opens no output revision and has no failed datums.
	queued := &jobRec{ID: "job-qcancel", Pipeline: "train", State: stateKilled, Reason: "cancelled while queued"}
	qgot := recoveryTestSummary(t, recoveryEvidence{rec: queued, assessment: recoveryTestAssessment("execution_failed", false,
		client.AssessmentReason{Code: "producer_killed", Blocking: true, Message: queued.Reason})})
	if qgot.Failure.Category != client.RecoveryCategoryCancelled || qgot.Output.State != client.RecoveryOutputNone ||
		qgot.Promotion.Status != client.RecoveryPromotionNotApplicable {
		t.Fatalf("queued cancel = %+v", qgot)
	}
	if len(qgot.SuggestedActions) != 1 || qgot.SuggestedActions[0].Kind != client.RecoveryActionInspectInputs {
		t.Fatalf("queued cancel actions = %+v", qgot.SuggestedActions)
	}
}

func TestRecoverySummaryRemoteWorkerLoss(t *testing.T) {
	for name, reason := range map[string]string{
		"direct":  "execution host: dial tcp 10.0.0.5:9000: connect: connection refused",
		"wrapped": "datum d2 failed: execution host: dial tcp 10.0.0.5:9000: connect: connection refused",
	} {
		t.Run(name, func(t *testing.T) {
			rec := &jobRec{
				ID: "job-3", Pipeline: "train", Version: 2, State: stateFailure, Reason: reason,
				OutputCommit: "out-3",
				DatumIDs:     []string{"d1", "d2"}, DatumStates: map[string]string{"d1": stateSuccess, "d2": stateFailure},
				Processed: 1, Failed: 1,
				Outcome: &client.JobOutcome{
					SchemaVersion: 1, Execution: "partial_failure", DataQuality: "passed",
					Publication: client.PublicationOutcomeRetained, OutputCommitLifecycle: client.CommitLifecycleRetained,
					PublicationReason: "partial output retained by policy",
				},
			}
			assessment := recoveryTestAssessment("execution_failed", false,
				client.AssessmentReason{Code: "not_published", Blocking: true, Message: "output revision was not published"},
				client.AssessmentReason{Code: "partial_output", Blocking: true, Message: "partial output revision"},
				client.AssessmentReason{Code: "producer_failed", Blocking: true, Message: reason},
			)
			disp := recoveryTestDisposition(client.DispositionCompletenessPartial, "partial_output", "partial output retained or settled after producer failure", "partial_output", "producer_failed")
			commit := &client.Commit{ID: "out-3", Repo: "train", Branch: "master", Finished: true, Lifecycle: client.CommitLifecycleRetained}
			got := recoveryTestSummary(t, recoveryEvidence{rec: rec, assessment: assessment, disposition: disp, commit: commit})
			if got.Failure.Category != client.RecoveryCategoryWorkerLost || got.Failure.CategorySource != client.RecoveryCategorySourceDerived {
				t.Fatalf("category = %+v", got.Failure)
			}
			if got.Output.State != client.RecoveryOutputPartial || got.Promotion.Status != client.RecoveryPromotionBlocked {
				t.Fatalf("output/promotion = %+v / %+v", got.Output, got.Promotion)
			}
		})
	}
}

func TestRecoverySummaryUpstreamDaemonRestartEgressQualityUpload(t *testing.T) {
	t.Run("upstream failure", func(t *testing.T) {
		rec := &jobRec{ID: "job-up", Pipeline: "train", State: stateFailure,
			Reason: "upstream job prev failed: datum x failed: exit 1", OutputCommit: "out-up"}
		assessment := recoveryTestAssessment("execution_failed", false,
			client.AssessmentReason{Code: "producer_failed", Blocking: true, Message: rec.Reason})
		commit := &client.Commit{ID: "out-up", Repo: "train", Branch: "master", Finished: true, Empty: true, Lifecycle: client.CommitLifecycleFinished}
		got := recoveryTestSummary(t, recoveryEvidence{rec: rec, assessment: assessment, commit: commit})
		if got.Failure.Category != client.RecoveryCategoryUpstreamFailure {
			t.Fatalf("category = %+v", got.Failure)
		}
		if got.Output.State != client.RecoveryOutputAbandoned || got.Output.Empty != true {
			t.Fatalf("output = %+v", got.Output)
		}
		if containsString(recoveryActionKinds(got.SuggestedActions), client.RecoveryActionRetryFailed) {
			t.Fatalf("upstream failure offered retry action: %+v", got.SuggestedActions)
		}
	})
	t.Run("daemon restart open commit unknown output", func(t *testing.T) {
		rec := &jobRec{ID: "job-restart", Pipeline: "train", State: stateFailure,
			Reason: "daemon restarted mid-job", OutputCommit: "out-open"}
		assessment := recoveryTestAssessment("unverified", false,
			client.AssessmentReason{Code: "producer_failed", Blocking: true, Message: rec.Reason},
			client.AssessmentReason{Code: "output_commit_unfinished", Blocking: true, Message: "output commit is not finished and published"},
		)
		commit := &client.Commit{ID: "out-open", Repo: "train", Branch: "master", Finished: false}
		got := recoveryTestSummary(t, recoveryEvidence{rec: rec, assessment: assessment, commit: commit})
		if got.Failure.Category != client.RecoveryCategoryDaemonRestart || got.Output.State != client.RecoveryOutputUnknown {
			t.Fatalf("summary = %+v", got)
		}
		if got.Promotion.Status != client.RecoveryPromotionBlocked {
			t.Fatalf("promotion = %+v", got.Promotion)
		}
		if containsString(recoveryActionKinds(got.SuggestedActions), client.RecoveryActionRetryFailed) {
			t.Fatalf("restart failure offered retry: %+v", got.SuggestedActions)
		}
	})
	t.Run("post-publication egress failure complete output blocked", func(t *testing.T) {
		rec := &jobRec{
			ID: "job-egress", Pipeline: "train", State: stateFailure, Reason: "egress: egress down",
			OutputCommit: "out-complete", DatumIDs: []string{"d1", "d2"}, DatumStates: map[string]string{"d1": stateSuccess, "d2": stateSuccess},
			Processed: 2,
			Outcome: &client.JobOutcome{SchemaVersion: 1, Execution: "success", DataQuality: "passed",
				Publication: client.PublicationOutcomePublished, OutputCommitLifecycle: client.CommitLifecycleFinished},
		}
		assessment := recoveryTestAssessment("execution_failed", false,
			client.AssessmentReason{Code: "producer_failed", Blocking: true, Message: rec.Reason})
		disp := recoveryTestDisposition(client.DispositionCompletenessFailed, "producer_failed", "producer execution failed", "producer_failed")
		commit := &client.Commit{ID: "out-complete", Repo: "train", Branch: "master", Finished: true, Lifecycle: client.CommitLifecycleFinished}
		got := recoveryTestSummary(t, recoveryEvidence{rec: rec, assessment: assessment, disposition: disp, commit: commit})
		if got.Failure.Category != client.RecoveryCategoryPublication {
			t.Fatalf("category = %+v", got.Failure)
		}
		if got.Output.State != client.RecoveryOutputComplete || got.Output.Publication != client.PublicationOutcomePublished {
			t.Fatalf("output = %+v", got.Output)
		}
		if got.Promotion.Status != client.RecoveryPromotionBlocked {
			t.Fatalf("complete output after failure must stay blocked: %+v", got.Promotion)
		}
		if codes := recoveryReasonCodesOf(got.Promotion.Reasons); !reflect.DeepEqual(codes, []string{"producer_failed"}) {
			t.Fatalf("egress reasons = %v", codes)
		}
	})
	t.Run("quality rejection quarantined abandoned output", func(t *testing.T) {
		rec := &jobRec{
			ID: "job-quality", Pipeline: "train", State: stateFailure, Reason: "quality gate failed: missing.txt",
			OutputCommit: "out-q", DatumIDs: []string{"d1"}, DatumStates: map[string]string{"d1": stateSuccess}, Processed: 1,
			Quality: &client.JobQuality{State: client.QualityStateQuarantined, Passed: false, Quarantined: true, Reason: "quality gate failed: missing.txt",
				Quarantine: &client.QualityQuarantineEvidence{Attempted: true, Repository: "quarantine", Branch: "quarantine-job-quality", PathPrefix: ".quarantine", Commit: "qc1"}},
			Outcome: &client.JobOutcome{SchemaVersion: 1, Execution: "success", DataQuality: "rejected",
				Publication: client.PublicationOutcomeQuarantined, OutputCommitLifecycle: client.CommitLifecycleAbandoned,
				Quarantine: &client.QualityQuarantineEvidence{Attempted: true, Repository: "quarantine", Branch: "quarantine-job-quality", PathPrefix: ".quarantine", Commit: "qc1"}},
		}
		assessment := recoveryTestAssessment("quality_rejected", false,
			client.AssessmentReason{Code: "not_published", Blocking: true, Message: "output revision was not published"},
			client.AssessmentReason{Code: "producer_failed", Blocking: true, Message: rec.Reason},
			client.AssessmentReason{Code: "quality_rejected", Blocking: true, Message: "quality gate failed"},
		)
		disp := recoveryTestDisposition(client.DispositionCompletenessFailed, "quality_rejected", "quality gate rejected the produced revision", "not_published", "producer_failed", "quality_rejected")
		commit := &client.Commit{ID: "out-q", Repo: "train", Branch: "master", Finished: true, Lifecycle: client.CommitLifecycleAbandoned}
		got := recoveryTestSummary(t, recoveryEvidence{rec: rec, assessment: assessment, disposition: disp, commit: commit})
		if got.Failure.Category != client.RecoveryCategoryQualityRejected {
			t.Fatalf("category = %+v", got.Failure)
		}
		if got.Output.State != client.RecoveryOutputAbandoned || got.Output.Publication != client.PublicationOutcomeQuarantined ||
			got.Output.Partial || got.Output.Empty {
			t.Fatalf("output = %+v", got.Output)
		}
		if got.Promotion.Status != client.RecoveryPromotionBlocked || !containsString(recoveryReasonCodesOf(got.Promotion.Reasons), "quality_rejected") {
			t.Fatalf("promotion = %+v", got.Promotion)
		}
		q := got.Preserved.Quarantine
		if q == nil || q.Repository != "quarantine" || q.Branch != "quarantine-job-quality" || q.PathPrefix != ".quarantine" || q.Commit != "qc1" {
			t.Fatalf("quarantine = %+v", got.Preserved.Quarantine)
		}
		if containsString(recoveryActionKinds(got.SuggestedActions), client.RecoveryActionRetryFailed) {
			t.Fatalf("quality failure without failed datums offered retry: %+v", got.SuggestedActions)
		}
	})
	t.Run("upload failure closes empty published revision abandoned", func(t *testing.T) {
		rec := &jobRec{
			ID: "job-upload", Pipeline: "train", State: stateFailure, Reason: "upload output: upload boom",
			OutputCommit: "out-up", DatumIDs: []string{"d1"}, DatumStates: map[string]string{"d1": stateSuccess}, Processed: 1,
			Outcome: &client.JobOutcome{SchemaVersion: 1, Execution: "success", DataQuality: "passed",
				Publication: client.PublicationOutcomePublished, OutputCommitLifecycle: client.CommitLifecycleFinished},
		}
		assessment := recoveryTestAssessment("unverified", false,
			client.AssessmentReason{Code: "producer_failed", Blocking: true, Message: rec.Reason})
		commit := &client.Commit{ID: "out-up", Repo: "train", Branch: "master", Finished: true, Empty: true, Lifecycle: client.CommitLifecycleFinished}
		got := recoveryTestSummary(t, recoveryEvidence{rec: rec, assessment: assessment, commit: commit})
		if got.Failure.Category != client.RecoveryCategoryPublication {
			t.Fatalf("category = %+v", got.Failure)
		}
		if got.Output.State != client.RecoveryOutputAbandoned || got.Output.Empty != true ||
			got.Output.Lifecycle != client.CommitLifecycleFinished || got.Output.Publication != client.PublicationOutcomePublished {
			t.Fatalf("output = %+v", got.Output)
		}
		if got.Promotion.Status != client.RecoveryPromotionBlocked {
			t.Fatalf("promotion = %+v", got.Promotion)
		}
	})
}

func TestRecoverySummaryExplicitPartialPublishAndCommunityEdges(t *testing.T) {
	rec := &jobRec{
		ID: "job-pp", Pipeline: "train", State: stateFailure, Reason: "datum d2 failed: exit 2",
		OutputCommit: "out-pp", DatumIDs: []string{"d1", "d2"}, DatumStates: map[string]string{"d1": stateSuccess, "d2": stateFailure},
		Processed: 1, Failed: 1,
		Outcome: &client.JobOutcome{SchemaVersion: 1, Execution: "partial_failure", DataQuality: "passed",
			Publication: client.PublicationOutcomePublished, OutputCommitLifecycle: client.CommitLifecycleFinished,
			PartialOutputPolicy: "publish", PublicationReason: "partial output published by explicit policy"},
	}
	assessment := recoveryTestAssessment("execution_failed", false,
		client.AssessmentReason{Code: "partial_output", Blocking: true, Message: "partial output revision"},
		client.AssessmentReason{Code: "producer_failed", Blocking: true, Message: rec.Reason},
	)
	disp := recoveryTestDisposition(client.DispositionCompletenessPartial, "partial_output", "partial output retained or settled after producer failure", "partial_output", "producer_failed")
	commit := &client.Commit{ID: "out-pp", Repo: "train", Branch: "replay-job-pp", Finished: true, Lifecycle: client.CommitLifecycleFinished}
	got := recoveryTestSummary(t, recoveryEvidence{rec: rec, assessment: assessment, disposition: disp, commit: commit})
	if got.Output.State != client.RecoveryOutputPartial || got.Output.Publication != client.PublicationOutcomePublished ||
		got.Output.Lifecycle != client.CommitLifecycleFinished || got.Output.Branch != "replay-job-pp" {
		t.Fatalf("output = %+v", got.Output)
	}
	if codes := recoveryReasonCodesOf(got.Promotion.Reasons); !reflect.DeepEqual(codes, []string{"partial_output", "producer_failed"}) {
		t.Fatalf("reasons = %v", codes)
	}
}

func TestRecoverySummaryLegacyMissingEvidenceAndMultiProducer(t *testing.T) {
	t.Run("legacy record derives outcome and counters without mutation", func(t *testing.T) {
		rec := &jobRec{
			ID: "job-legacy", Pipeline: "train", State: stateFailure, Reason: "datum d1 failed: exit 1",
			OutputCommit: "out-legacy", Processed: 2, Recovered: 1, Failed: 1, Skipped: 1,
		}
		commit := &client.Commit{ID: "out-legacy", Repo: "train", Branch: "master", Finished: true, Lifecycle: client.CommitLifecycleFinished}
		got := recoveryTestSummary(t, recoveryEvidence{rec: rec, commit: commit})
		if rec.Outcome != nil {
			t.Fatal("summary derivation mutated the persisted outcome")
		}
		if got.Failure.Category != client.RecoveryCategoryDatumFailure ||
			got.Counts != (client.RecoveryCounts{Total: 5, Processed: 2, Recovered: 1, Failed: 1, Skipped: 1}) {
			t.Fatalf("legacy summary = %+v / counts=%+v", got.Failure, got.Counts)
		}
		if got.Output.State != client.RecoveryOutputPartial || got.Output.Publication != client.PublicationOutcomePublished {
			t.Fatalf("legacy output = %+v", got.Output)
		}
		if got.Preserved.DatumResults || got.Preserved.LogsAvailable || got.Preserved.ManifestID != "" ||
			got.Preserved.SuccessfulDatums != 3 {
			t.Fatalf("legacy preserved = %+v", got.Preserved)
		}
		if got.Promotion.Status == client.RecoveryPromotionAllowed {
			t.Fatalf("legacy failure summary reported allowed: %+v", got.Promotion)
		}
	})

	t.Run("missing commit assessment and disposition fail closed", func(t *testing.T) {
		rec := &jobRec{
			ID: "job-missing", Pipeline: "train", State: stateFailure, Reason: "datum d1 failed: exit 1",
			OutputCommit: "out-missing", DatumIDs: []string{"d1"}, DatumStates: map[string]string{"d1": stateFailure}, Failed: 1,
		}
		got := recoveryTestSummary(t, recoveryEvidence{rec: rec})
		if got.Output.State != client.RecoveryOutputUnknown || got.Output.Lifecycle != "unknown" || got.Output.Publication != "unknown" {
			t.Fatalf("missing commit output = %+v", got.Output)
		}
		if got.Promotion.Status != client.RecoveryPromotionBlocked {
			t.Fatalf("missing evidence promotion = %+v", got.Promotion)
		}
		if containsString(recoveryReasonCodesOf(got.Promotion.Reasons), "assessment_unavailable") {
			t.Fatalf("unexpected assessment reason when no assessment supplied: %+v", got.Promotion.Reasons)
		}
	})

	t.Run("unavailable assessment and missing disposition never allow", func(t *testing.T) {
		rec := &jobRec{
			ID: "job-unavail", Pipeline: "train", State: stateFailure, Reason: "datum d1 failed: exit 1",
			OutputCommit: "out-u", DatumIDs: []string{"d1"}, DatumStates: map[string]string{"d1": stateFailure}, Failed: 1,
		}
		assessment := &client.AssessmentSummary{
			Available: false, Origin: client.AssessmentOriginAbsent, Classification: "unverified",
			Reasons:  []client.AssessmentReason{{Code: "assessment_unavailable", Blocking: true, Message: "revision assessment is unavailable"}},
			Warnings: []client.AssessmentWarning{},
		}
		disp := &client.DispositionSummary{
			Available: false, Origin: client.DispositionOriginUnavailable, Required: true, Ownership: client.DispositionOwnershipManaged,
			Completeness:    client.DispositionCompletenessUnknown,
			Reason:          client.DispositionReason{Code: "producer_disposition_unreadable", Message: "producer disposition is unreadable"},
			BlockingReasons: []string{"producer_disposition_unreadable"},
		}
		commit := &client.Commit{ID: "out-u", Repo: "train", Branch: "master", Finished: true, Lifecycle: client.CommitLifecycleFinished}
		got := recoveryTestSummary(t, recoveryEvidence{rec: rec, assessment: assessment, disposition: disp, commit: commit})
		if got.Promotion.Status == client.RecoveryPromotionAllowed {
			t.Fatalf("unavailable evidence must never allow: %+v", got.Promotion)
		}
		for _, want := range []string{"assessment_unavailable", "producer_disposition_unreadable", "producer_failed"} {
			if !containsString(recoveryReasonCodesOf(got.Promotion.Reasons), want) {
				t.Fatalf("missing reason %q in %+v", want, got.Promotion.Reasons)
			}
		}
	})

	t.Run("multi-producer revision never reports job-scoped allowed", func(t *testing.T) {
		rec := &jobRec{
			ID: "job-mp", Pipeline: "train", State: stateFailure, Reason: "datum d1 failed: exit 1",
			OutputCommit: "out-mp", DatumIDs: []string{"d1"}, DatumStates: map[string]string{"d1": stateFailure}, Failed: 1,
		}
		assessment := recoveryTestAssessment("production_ready", true)
		disp := recoveryTestDisposition(client.DispositionCompletenessComplete, "producer_complete", "producer published a complete revision")
		commit := &client.Commit{ID: "out-mp", Repo: "train", Branch: "master", Finished: true, Lifecycle: client.CommitLifecycleFinished}
		got := recoveryTestSummary(t, recoveryEvidence{
			rec: rec, assessment: assessment, disposition: disp, commit: commit,
			multiProducer: true, commitBlockers: []string{"producer_disposition_conflict"},
		})
		if got.Promotion.Status == client.RecoveryPromotionAllowed {
			t.Fatalf("multi-producer summary reported allowed: %+v", got.Promotion)
		}
		if !containsString(recoveryReasonCodesOf(got.Promotion.Reasons), "producer_disposition_conflict") {
			t.Fatalf("commit blocker missing: %+v", got.Promotion.Reasons)
		}
	})
}

func TestRecoverySummaryUnsafeIdentifiersOmitActions(t *testing.T) {
	rec := &jobRec{ID: "job 1; rm -rf /", Pipeline: "train", State: stateFailure, Reason: "datum d failed: exit 1",
		OutputCommit: "../out", DatumIDs: []string{"d"}, DatumStates: map[string]string{"d": stateFailure}, Failed: 1}
	got := recoveryTestSummary(t, recoveryEvidence{rec: rec, commit: &client.Commit{ID: "../out", Finished: true}})
	if len(got.SuggestedActions) != 0 {
		t.Fatalf("unsafe identifiers produced actions: %+v", got.SuggestedActions)
	}
}

func TestRecoverySummaryActionSafetyConditionsAndOrdering(t *testing.T) {
	partialEvidence := func(rec *jobRec) recoveryEvidence {
		assessment := recoveryTestAssessment("execution_failed", false,
			client.AssessmentReason{Code: "producer_failed", Blocking: true, Message: "producer failed"},
		)
		disp := recoveryTestDisposition(client.DispositionCompletenessPartial, "partial_output", "partial output", "partial_output", "producer_failed")
		commit := &client.Commit{ID: "out-1", Repo: "train", Branch: "master", Finished: true, Lifecycle: client.CommitLifecycleRetained}
		return recoveryEvidence{rec: rec, assessment: assessment, disposition: disp, commit: commit, logsAvailable: true}
	}
	basePartial := func() *jobRec {
		return &jobRec{
			ID: "job-1", Pipeline: "train", Version: 2, State: stateFailure,
			Reason: "datum d2 failed: exit 1", OutputCommit: "out-1",
			DatumIDs: []string{"d1", "d2"}, DatumStates: map[string]string{"d1": stateSuccess, "d2": stateFailure},
			Processed: 1, Failed: 1,
			Outcome: &client.JobOutcome{SchemaVersion: 1, Execution: "partial_failure", DataQuality: "passed",
				Publication: client.PublicationOutcomeRetained, OutputCommitLifecycle: client.CommitLifecycleRetained,
				PartialOutputPolicy: "retain", PublicationReason: "partial output retained by policy"},
		}
	}

	t.Run("ordering and retry safety note", func(t *testing.T) {
		got := recoveryTestSummary(t, partialEvidence(basePartial()))
		wantKinds := []string{
			client.RecoveryActionInspectInputs,
			client.RecoveryActionInspectLogs,
			client.RecoveryActionInspectFailedDatums,
			client.RecoveryActionInspectPartialOutput,
			client.RecoveryActionRetryFailed,
		}
		if kinds := recoveryActionKinds(got.SuggestedActions); !reflect.DeepEqual(kinds, wantKinds) {
			t.Fatalf("actions order = %v, want %v", kinds, wantKinds)
		}
		for i, action := range got.SuggestedActions {
			if action.Kind == client.RecoveryActionRetryFailed {
				if action.SafetyNote != recoveryRetrySafetyNote {
					t.Fatalf("retry safety note = %q", action.SafetyNote)
				}
			} else if action.SafetyNote != "" {
				t.Fatalf("action %d unexpectedly has safety note %q", i, action.SafetyNote)
			}
		}
		// Determinism includes safety notes.
		a, _ := json.Marshal(got)
		b, _ := json.Marshal(buildRecoverySummary(partialEvidence(basePartial())))
		if string(a) != string(b) {
			t.Fatalf("summary JSON not deterministic:\n%s\n%s", a, b)
		}
	})

	t.Run("legacy counter-only record does not offer retry", func(t *testing.T) {
		rec := &jobRec{ID: "job-legacy-counters", Pipeline: "train", State: stateFailure,
			Reason: "datum failed: exit 1", OutputCommit: "out-1", Failed: 1}
		got := recoveryTestSummary(t, recoveryEvidence{rec: rec, commit: &client.Commit{ID: "out-1", Repo: "train", Branch: "master", Finished: true, Lifecycle: client.CommitLifecycleFinished}})
		kinds := recoveryActionKinds(got.SuggestedActions)
		if !containsString(kinds, client.RecoveryActionInspectFailedDatums) {
			t.Fatalf("legacy failed count missing inspect_failed_datums: %v", kinds)
		}
		if containsString(kinds, client.RecoveryActionRetryFailed) {
			t.Fatalf("legacy counter-only record offered retry: %+v", got.SuggestedActions)
		}
	})

	t.Run("datum result failure without datum state does not offer retry", func(t *testing.T) {
		rec := &jobRec{ID: "job-result-only", Pipeline: "train", State: stateFailure,
			Reason: "datum failed: exit 1", OutputCommit: "out-1",
			DatumIDs: []string{"d1"}, DatumResults: map[string]datumState{"d1": {Outcome: stateFailure}}, Failed: 1}
		got := recoveryTestSummary(t, recoveryEvidence{rec: rec, commit: &client.Commit{ID: "out-1", Repo: "train", Branch: "master", Finished: true, Lifecycle: client.CommitLifecycleFinished}})
		if containsString(recoveryActionKinds(got.SuggestedActions), client.RecoveryActionRetryFailed) {
			t.Fatalf("unselectable datum result offered retry: %+v", got.SuggestedActions)
		}
	})

	t.Run("upstream propagation never offers retry", func(t *testing.T) {
		rec := &jobRec{ID: "job-up-synthetic", Pipeline: "train", State: stateFailure,
			Reason: "upstream job prev failed: datum x failed: exit 1", OutputCommit: "out-up",
			DatumIDs: []string{"d1"}, DatumStates: map[string]string{"d1": stateFailure}, Failed: 1}
		assessment := recoveryTestAssessment("execution_failed", false,
			client.AssessmentReason{Code: "producer_failed", Blocking: true, Message: rec.Reason})
		commit := &client.Commit{ID: "out-up", Repo: "train", Branch: "master", Finished: true, Lifecycle: client.CommitLifecycleFinished}
		got := recoveryTestSummary(t, recoveryEvidence{rec: rec, assessment: assessment, commit: commit})
		kinds := recoveryActionKinds(got.SuggestedActions)
		if containsString(kinds, client.RecoveryActionRetryFailed) {
			t.Fatalf("upstream failure offered retry: %+v", got.SuggestedActions)
		}
		if !containsString(kinds, client.RecoveryActionInspectInputs) {
			t.Fatalf("upstream failure missing inspection action: %v", kinds)
		}
	})

	t.Run("killed and quality rejection without failed datums offer no retry", func(t *testing.T) {
		killed := &jobRec{ID: "job-killed", Pipeline: "train", State: stateKilled, Reason: "job cancelled",
			OutputCommit: "out-k", DatumIDs: []string{"d1", "d2"}, DatumStates: map[string]string{"d1": stateSuccess, "d2": stateRunning}}
		commit := &client.Commit{ID: "out-k", Repo: "train", Branch: "master", Finished: true, Empty: true, Lifecycle: client.CommitLifecycleFinished}
		kgot := recoveryTestSummary(t, recoveryEvidence{rec: killed, assessment: recoveryTestAssessment("execution_failed", false,
			client.AssessmentReason{Code: "producer_killed", Blocking: true, Message: killed.Reason}), commit: commit})
		if containsString(recoveryActionKinds(kgot.SuggestedActions), client.RecoveryActionRetryFailed) {
			t.Fatalf("killed job offered retry: %+v", kgot.SuggestedActions)
		}
		quality := &jobRec{ID: "job-quality", Pipeline: "train", State: stateFailure, Reason: "quality gate failed",
			OutputCommit: "out-q", DatumIDs: []string{"d1"}, DatumStates: map[string]string{"d1": stateSuccess}, Processed: 1,
			Quality: &client.JobQuality{State: client.QualityStateFailed, Passed: false}}
		qcommit := &client.Commit{ID: "out-q", Repo: "train", Branch: "master", Finished: true, Lifecycle: client.CommitLifecycleAbandoned}
		qgot := recoveryTestSummary(t, recoveryEvidence{rec: quality, commit: qcommit})
		qkinds := recoveryActionKinds(qgot.SuggestedActions)
		if containsString(qkinds, client.RecoveryActionRetryFailed) || containsString(qkinds, client.RecoveryActionInspectFailedDatums) {
			t.Fatalf("quality rejection without failed datums offered retry/datum actions: %v", qkinds)
		}
	})

	t.Run("missing logs and non-partial output omit their actions", func(t *testing.T) {
		rec := basePartial()
		rec.Outcome = &client.JobOutcome{SchemaVersion: 1, Execution: "partial_failure", DataQuality: "passed",
			Publication: client.PublicationOutcomePublished, OutputCommitLifecycle: client.CommitLifecycleFinished}
		ev := partialEvidence(rec)
		ev.logsAvailable = false
		commit := &client.Commit{ID: "out-1", Repo: "train", Branch: "master", Finished: true, Lifecycle: client.CommitLifecycleFinished}
		// Publish partial output (still partial) but drop logs.
		ev.commit = commit
		got := recoveryTestSummary(t, ev)
		kinds := recoveryActionKinds(got.SuggestedActions)
		if containsString(kinds, client.RecoveryActionInspectLogs) {
			t.Fatalf("missing logs offered inspect_logs: %v", kinds)
		}
		// Complete output with a failed job cannot be partial; no partial action.
		rec.Processed, rec.Failed = 2, 0
		rec.DatumStates = map[string]string{"d1": stateSuccess, "d2": stateSuccess}
		complete := recoveryTestSummary(t, recoveryEvidence{rec: rec, commit: commit})
		if containsString(recoveryActionKinds(complete.SuggestedActions), client.RecoveryActionInspectPartialOutput) {
			t.Fatalf("non-partial output offered partial action: %+v", complete.SuggestedActions)
		}
	})
}

func TestRecoverySummaryActionIdentifierQuoting(t *testing.T) {
	t.Run("valid shell-unsafe identifiers are single-quoted", func(t *testing.T) {
		jobID := `job '1"; touch pwned`
		commitID := `out '1; echo pwned`
		rec := &jobRec{
			ID: jobID, Pipeline: "train", Version: 2, State: stateFailure,
			Reason: "datum d2 failed: exit 1", OutputCommit: commitID,
			DatumIDs: []string{"d1", "d2"}, DatumStates: map[string]string{"d1": stateSuccess, "d2": stateFailure},
			Processed: 1, Failed: 1,
			Outcome: &client.JobOutcome{SchemaVersion: 1, Execution: "partial_failure", DataQuality: "passed",
				Publication: client.PublicationOutcomeRetained, OutputCommitLifecycle: client.CommitLifecycleRetained,
				PartialOutputPolicy: "retain"},
		}
		assessment := recoveryTestAssessment("execution_failed", false,
			client.AssessmentReason{Code: "producer_failed", Blocking: true, Message: rec.Reason})
		disp := recoveryTestDisposition(client.DispositionCompletenessPartial, "partial_output", "partial output", "partial_output", "producer_failed")
		commit := &client.Commit{ID: commitID, Repo: "train", Branch: "master", Finished: true, Lifecycle: client.CommitLifecycleRetained}
		got := recoveryTestSummary(t, recoveryEvidence{rec: rec, assessment: assessment, disposition: disp, commit: commit, logsAvailable: true})
		wantJob := `'job '\''1"; touch pwned'`
		wantCommit := `'out '\''1; echo pwned'`
		want := []client.RecoveryAction{
			{Kind: client.RecoveryActionInspectInputs, Label: "Inspect inputs and job evidence", Command: "sandman explain job " + wantJob},
			{Kind: client.RecoveryActionInspectLogs, Label: "Inspect logs", Command: "sandman logs " + wantJob},
			{Kind: client.RecoveryActionInspectFailedDatums, Label: "Inspect failed datums", Command: "sandman datum list " + wantJob},
			{Kind: client.RecoveryActionInspectPartialOutput, Label: "Inspect partial output", Command: "sandman explain commit " + wantCommit},
			{Kind: client.RecoveryActionRetryFailed, Label: "Retry failed datums with a failed-only replay", Command: "sandman job replay " + wantJob + " --failed-only", SafetyNote: recoveryRetrySafetyNote},
		}
		if !reflect.DeepEqual(got.SuggestedActions, want) {
			t.Fatalf("quoted actions = %+v, want %+v", got.SuggestedActions, want)
		}
		if got.JobID != jobID || got.Output.Commit != commitID {
			t.Fatalf("summary identifiers not preserved verbatim: %+v", got)
		}
	})

	t.Run("invalid identifiers omit only affected actions", func(t *testing.T) {
		baseRec := func(id, commitID string) *jobRec {
			return &jobRec{
				ID: id, Pipeline: "train", Version: 2, State: stateFailure,
				Reason: "datum d2 failed: exit 1", OutputCommit: commitID,
				DatumIDs: []string{"d1", "d2"}, DatumStates: map[string]string{"d1": stateSuccess, "d2": stateFailure},
				Processed: 1, Failed: 1,
				Outcome: &client.JobOutcome{SchemaVersion: 1, Execution: "partial_failure", DataQuality: "passed",
					Publication: client.PublicationOutcomeRetained, OutputCommitLifecycle: client.CommitLifecycleRetained,
					PartialOutputPolicy: "retain"},
			}
		}
		assessment := recoveryTestAssessment("execution_failed", false,
			client.AssessmentReason{Code: "producer_failed", Blocking: true, Message: "producer failed"})
		disp := recoveryTestDisposition(client.DispositionCompletenessPartial, "partial_output", "partial output", "partial_output", "producer_failed")
		commit := func(id string) *client.Commit {
			return &client.Commit{ID: id, Repo: "train", Branch: "master", Finished: true, Lifecycle: client.CommitLifecycleRetained}
		}
		for _, badJob := range []string{"../job", "job/1", "job\\1", "job\n1", ".hidden", "", strings.Repeat("j", 257)} {
			rec := baseRec(badJob, "out-ok")
			got := recoveryTestSummary(t, recoveryEvidence{rec: rec, assessment: assessment, disposition: disp, commit: commit("out-ok"), logsAvailable: true})
			kinds := recoveryActionKinds(got.SuggestedActions)
			if !reflect.DeepEqual(kinds, []string{client.RecoveryActionInspectPartialOutput}) {
				t.Fatalf("job id %q actions = %v, want only partial output", badJob, kinds)
			}
		}
		for _, badCommit := range []string{"../out", "out/1", "out\n1", ".out", strings.Repeat("o", 257)} {
			rec := baseRec("job-ok", badCommit)
			got := recoveryTestSummary(t, recoveryEvidence{rec: rec, assessment: assessment, disposition: disp, commit: commit(badCommit), logsAvailable: true})
			kinds := recoveryActionKinds(got.SuggestedActions)
			want := []string{
				client.RecoveryActionInspectInputs,
				client.RecoveryActionInspectLogs,
				client.RecoveryActionInspectFailedDatums,
				client.RecoveryActionRetryFailed,
			}
			if !reflect.DeepEqual(kinds, want) {
				t.Fatalf("commit id %q actions = %v, want %v", badCommit, kinds, want)
			}
		}
	})

	t.Run("commands and safety notes never include secret material", func(t *testing.T) {
		const sentinel = "sentinel-recovery-command-secret-42"
		rec := &jobRec{
			ID: "job-ok", Pipeline: "train", Version: 2, State: stateFailure,
			Reason: "datum d2 failed: token=" + sentinel, OutputCommit: "out-ok",
			DatumIDs: []string{"d1", "d2"}, DatumStates: map[string]string{"d1": stateSuccess, "d2": stateFailure},
			Processed: 1, Failed: 1,
			Outcome: &client.JobOutcome{SchemaVersion: 1, Execution: "partial_failure", DataQuality: "passed",
				Publication: client.PublicationOutcomeRetained, OutputCommitLifecycle: client.CommitLifecycleRetained,
				PartialOutputPolicy: "retain"},
		}
		got := recoveryTestSummary(t, recoveryEvidence{rec: rec, commit: &client.Commit{ID: "out-ok", Repo: "train", Finished: true, Lifecycle: client.CommitLifecycleRetained}, logsAvailable: true})
		raw, _ := json.Marshal(got.SuggestedActions)
		if strings.Contains(string(raw), sentinel) {
			t.Fatalf("secret sentinel leaked into recovery actions: %s", raw)
		}
		for _, action := range got.SuggestedActions {
			if strings.Contains(action.Command, sentinel) || strings.Contains(action.SafetyNote, sentinel) {
				t.Fatalf("secret sentinel leaked into action %+v", action)
			}
		}
	})
}

// API/client surface coverage: recovery is present on failed/killed job
// inspection and explain with identical values, omitted for healthy/other
// terminal states, and never breaks existing fields.
func TestRecoverySummaryAPISurfaces(t *testing.T) {
	f := newPromotionDispositionFixture(t)
	h := f.d.apiHandler()
	jobID := "job-recovery-api"
	commitID := f.managedCommit(t, jobID, "train", "retained")
	spec := promotionDispositionSpec{
		jobID: jobID, pipeline: "train", commitID: commitID,
		completeness: disposition.CompletenessPartial, state: disposition.StateFailure, outcome: "partial_failure",
		pub: disposition.PubRetained, lifecycle: disposition.LifecycleRetained,
		reasonCode: "partial_output", blocking: []string{"partial_output", "producer_failed"}, partial: true,
	}
	saved := dispositionInspectionSave(t, f, spec.record())
	job := f.writeJob(t, jobID, "train", commitID, stateFailure, true)
	job.Reason = "datum datum-fail failed: exit 1"
	job.Outcome = &client.JobOutcome{
		SchemaVersion: 1, Execution: "partial_failure", DataQuality: "skipped",
		Publication: client.PublicationOutcomeRetained, OutputCommitLifecycle: client.CommitLifecycleRetained,
		PartialOutputPolicy: "retain", PublicationReason: "partial output retained by policy",
	}
	job.DispositionID = saved.ID
	job.DispositionHash = saved.RecordHash
	f.writeJobRecord(t, job)
	if err := os.MkdirAll(f.d.state+"/logs", 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f.d.logPath(jobID), []byte(`{"t":"2026-12-16T12:00:00Z","line":"boom"}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	jobDoc := dispositionInspectionGetMap(t, h, "/api/v1/jobs/"+jobID)
	explainDoc := dispositionInspectionGetMap(t, h, "/api/v1/explain/job/"+jobID)
	if _, ok := jobDoc["reason"]; !ok {
		t.Fatalf("existing job reason field missing: %v", jobDoc)
	}
	if jobDoc["id"] != jobID || jobDoc["outputCommit"] != commitID {
		t.Fatalf("existing fields changed: %v", jobDoc)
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
	if jobRecovery["schemaVersion"] != float64(1) || jobRecovery["jobId"] != jobID || jobRecovery["state"] != stateFailure {
		t.Fatalf("recovery identity = %v", jobRecovery)
	}
	output := jobRecovery["output"].(map[string]any)
	if output["state"] != client.RecoveryOutputPartial || output["commit"] != commitID ||
		output["lifecycle"] != client.CommitLifecycleRetained || output["publication"] != client.PublicationOutcomeRetained {
		t.Fatalf("recovery output = %v", output)
	}
	promotion := jobRecovery["promotion"].(map[string]any)
	if promotion["status"] != client.RecoveryPromotionBlocked {
		t.Fatalf("recovery promotion = %v", promotion)
	}
	if _, ok := promotion["reasons"].([]any); !ok {
		t.Fatalf("promotion reasons is not array: %v", promotion["reasons"])
	}
	preserved := jobRecovery["preserved"].(map[string]any)
	if preserved["logsAvailable"] != true {
		t.Fatalf("preserved logs = %v", preserved)
	}
	actions := jobRecovery["suggestedActions"].([]any)
	if len(actions) == 0 {
		t.Fatalf("recovery actions empty: %v", jobRecovery)
	}
	last := actions[len(actions)-1].(map[string]any)
	if last["kind"] != client.RecoveryActionRetryFailed || last["command"] != "sandman job replay "+jobID+" --failed-only" ||
		last["safetyNote"] != recoveryRetrySafetyNote {
		t.Fatalf("last action = %v", last)
	}
	if actions[0].(map[string]any)["command"] != "sandman explain job "+jobID {
		t.Fatalf("first action = %v", actions[0])
	}
	var decodedJob client.Job
	raw := mustMarshalInspect(t, jobDoc)
	if err := json.Unmarshal(raw, &decodedJob); err != nil {
		t.Fatal(err)
	}
	if decodedJob.Recovery == nil || decodedJob.Recovery.SchemaVersion != 1 || decodedJob.Disposition == nil || decodedJob.Assessment == nil {
		t.Fatalf("decoded job = %+v", decodedJob)
	}
	var decodedExplain client.ExplainJob
	raw = mustMarshalInspect(t, explainDoc)
	if err := json.Unmarshal(raw, &decodedExplain); err != nil {
		t.Fatal(err)
	}
	if decodedExplain.Recovery == nil || !reflect.DeepEqual(decodedExplain.Recovery, decodedJob.Recovery) {
		t.Fatalf("decoded explain recovery = %+v, job = %+v", decodedExplain.Recovery, decodedJob.Recovery)
	}

	// Recovery is omitted for success, skipped, running, and queued jobs.
	for _, state := range []string{stateSuccess, stateSkipped, stateRunning, stateQueued} {
		id := "job-norecovery-" + state
		other := f.writeJob(t, id, "train", "", state, false)
		other.OutputCommit = ""
		f.writeJobRecord(t, other)
		doc := dispositionInspectionGetMap(t, h, "/api/v1/jobs/"+id)
		if _, ok := doc["recovery"]; ok {
			t.Fatalf("state %s unexpectedly emitted recovery: %v", state, doc["recovery"])
		}
		edoc := dispositionInspectionGetMap(t, h, "/api/v1/explain/job/"+id)
		if _, ok := edoc["recovery"]; ok {
			t.Fatalf("state %s explain unexpectedly emitted recovery: %v", state, edoc["recovery"])
		}
	}
}

func TestRecoverySummaryDeletionKeepsDurableDisposition(t *testing.T) {
	f := newPromotionDispositionFixture(t)
	h := f.d.apiHandler()
	jobID := "job-recovery-delete"
	commitID := f.managedCommit(t, jobID, "train", "retained")
	spec := promotionDispositionSpec{
		jobID: jobID, pipeline: "train", commitID: commitID,
		completeness: disposition.CompletenessPartial, state: disposition.StateFailure, outcome: "partial_failure",
		pub: disposition.PubRetained, lifecycle: disposition.LifecycleRetained,
		reasonCode: "partial_output", blocking: []string{"partial_output", "producer_failed"}, partial: true,
	}
	saved := dispositionInspectionSave(t, f, spec.record())
	job := f.writeJob(t, jobID, "train", commitID, stateFailure, true)
	job.DispositionID = saved.ID
	job.DispositionHash = saved.RecordHash
	f.writeJobRecord(t, job)
	if err := f.d.deleteJob(jobID); err != nil {
		t.Fatalf("delete job: %v", err)
	}
	code, raw := assessmentSurfaceGet(t, h, "/api/v1/jobs/"+jobID)
	if code == 200 || !strings.Contains(string(raw), "not found") {
		t.Fatalf("deleted job inspection = %d %s, want not found", code, raw)
	}
	cdoc := dispositionInspectionGetMap(t, h, "/api/v1/commits/"+commitID)
	disp := dispositionInspectionDoc(t, "deleted producer commit", cdoc)
	if disp["completeness"] != client.DispositionCompletenessPartial {
		t.Fatalf("durable disposition changed after job deletion: %v", disp)
	}
}

func TestRecoverySummaryNoOutputStateInflation(t *testing.T) {
	// Upstream propagation and daemon restart never fabricate complete output
	// even when a synthetic commit record claims a finished revision.
	for _, tc := range []struct {
		name   string
		reason string
	}{
		{"upstream", "upstream job prev failed: datum x failed"},
		{"restart", "daemon restarted mid-job"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := &jobRec{ID: "job-" + tc.name, Pipeline: "train", State: stateFailure, Reason: tc.reason,
				OutputCommit: "out-" + tc.name, DatumIDs: []string{"d1"}, DatumStates: map[string]string{"d1": stateSuccess}, Processed: 1}
			commit := &client.Commit{ID: "out-" + tc.name, Repo: "train", Branch: "master", Finished: true, Lifecycle: client.CommitLifecycleFinished}
			got := recoveryTestSummary(t, recoveryEvidence{rec: rec, commit: commit})
			if got.Output.State == client.RecoveryOutputComplete || got.Output.State == client.RecoveryOutputPartial {
				t.Fatalf("%s inflated output state: %+v", tc.name, got.Output)
			}
			if got.Promotion.Status == client.RecoveryPromotionAllowed {
				t.Fatalf("%s promotion allowed: %+v", tc.name, got.Promotion)
			}
		})
	}

	// All-failed non-empty output evidence is not partial or complete.
	rec := &jobRec{ID: "job-allfail", Pipeline: "train", State: stateFailure, Reason: "datum d1 failed: exit 1",
		OutputCommit: "out-allfail", DatumIDs: []string{"d1"}, DatumStates: map[string]string{"d1": stateFailure}, Failed: 1}
	commit := &client.Commit{ID: "out-allfail", Repo: "train", Branch: "master", Finished: true, Lifecycle: client.CommitLifecycleFinished}
	commit.Empty = false
	got := recoveryTestSummary(t, recoveryEvidence{rec: rec, commit: commit})
	if got.Output.State == client.RecoveryOutputComplete || got.Output.State == client.RecoveryOutputPartial {
		t.Fatalf("all-failed output inflated state: %+v", got.Output)
	}
	if got.Promotion.Status != client.RecoveryPromotionBlocked {
		t.Fatalf("all-failed promotion = %+v", got.Promotion)
	}

	// A failed quality gate never presents partial/complete output even when
	// synthetic commit/outcome evidence contradicts the rejection.
	recQ := &jobRec{ID: "job-qbad", Pipeline: "train", State: stateFailure, Reason: "quality gate failed",
		OutputCommit: "out-qbad", DatumIDs: []string{"d1"}, DatumStates: map[string]string{"d1": stateSuccess}, Processed: 1,
		Quality: &client.JobQuality{State: client.QualityStateFailed, Passed: false}}
	commitQ := &client.Commit{ID: "out-qbad", Repo: "train", Branch: "master", Finished: true, Lifecycle: client.CommitLifecycleFinished}
	gotQ := recoveryTestSummary(t, recoveryEvidence{rec: recQ, commit: commitQ})
	if gotQ.Output.State != client.RecoveryOutputAbandoned {
		t.Fatalf("quality-rejected output state = %+v, want abandoned", gotQ.Output)
	}
}
