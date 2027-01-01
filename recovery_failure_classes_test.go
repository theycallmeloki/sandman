package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"sandman/client"
	"sandman/internal/jobs/recovery"
)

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
				if action["kind"] == client.RecoveryActionRetryFailed && action["safetyNote"] != recovery.RetrySafetyNote {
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
