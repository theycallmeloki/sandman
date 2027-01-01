package main

import (
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"

	"sandman/client"
	"sandman/internal/disposition"
	"sandman/internal/jobs/recovery"
)

func recoveryActionKinds(actions []client.RecoveryAction) []string {
	out := make([]string, 0, len(actions))
	for _, a := range actions {
		out = append(out, a.Kind)
	}
	return out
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
		last["safetyNote"] != recovery.RetrySafetyNote {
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
