package client

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestRecoverySummaryJSONShape(t *testing.T) {
	summary := &RecoverySummary{
		SchemaVersion: RecoverySummarySchemaVersion,
		JobID:         "job-1", Pipeline: "train", PipelineVersion: 2, State: "failure",
		Failure: RecoveryFailure{
			Category: RecoveryCategoryDatumFailure, Reason: "datum b.csv failed",
			CategorySource: RecoveryCategorySourceDerived,
		},
		Counts: RecoveryCounts{Total: 4, Processed: 2, Failed: 2},
		Output: RecoveryOutput{
			State: RecoveryOutputPartial, Commit: "out-1", Branch: "master",
			Lifecycle: CommitLifecycleRetained, Publication: PublicationOutcomeRetained,
			Partial: true, Reason: "partial output retained by policy",
		},
		Promotion: RecoveryPromotion{
			Status: RecoveryPromotionBlocked, Classification: "execution_failed",
			ProductionEligible: false, Policy: "require", DestinationEvaluated: false,
			Reasons: []RecoveryReason{
				{Code: "not_published", Blocking: true, Message: "output revision was not published"},
			},
			Warnings: []RecoveryWarning{},
		},
		Preserved: RecoveryPreserved{
			DatumResults: true, SuccessfulDatums: 2, OutputCommit: "out-1",
			OutputLifecycle: CommitLifecycleRetained, ManifestID: "man-1", LogsAvailable: true,
		},
		SuggestedActions: []RecoveryAction{{
			Kind: RecoveryActionRetryFailed, Label: "Retry failed datums with a failed-only replay",
			Command:    "sandman job replay job-1 --failed-only",
			SafetyNote: "replay preflight may refuse with unreplayable items",
		}},
	}
	for name, v := range map[string]any{
		"job":         Job{ID: "job-1", Recovery: summary},
		"explain job": ExplainJob{ID: "job-1", Recovery: summary},
	} {
		raw := mustJSON(t, v)
		var doc map[string]any
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatalf("%s invalid JSON: %v", name, err)
		}
		rec, ok := doc["recovery"].(map[string]any)
		if !ok {
			t.Fatalf("%s missing recovery object: %s", name, raw)
		}
		if rec["schemaVersion"] != float64(1) || rec["jobId"] != "job-1" || rec["pipeline"] != "train" ||
			rec["pipelineVersion"] != float64(2) || rec["state"] != "failure" {
			t.Fatalf("%s recovery identity = %v", name, rec)
		}
		failure := rec["failure"].(map[string]any)
		if failure["category"] != "datum_failure" || failure["reason"] != "datum b.csv failed" ||
			failure["categorySource"] != "derived" {
			t.Fatalf("%s failure = %v", name, failure)
		}
		counts := rec["counts"].(map[string]any)
		for _, key := range []string{"total", "processed", "recovered", "failed", "skipped", "remaining"} {
			if _, ok := counts[key]; !ok {
				t.Fatalf("%s counts missing %q: %v", name, key, counts)
			}
		}
		output := rec["output"].(map[string]any)
		if output["state"] != "partial" || output["commit"] != "out-1" || output["branch"] != "master" ||
			output["lifecycle"] != "retained" || output["publication"] != "retained" ||
			output["partial"] != true || output["empty"] != false || output["reason"] != "partial output retained by policy" {
			t.Fatalf("%s output = %v", name, output)
		}
		promotion := rec["promotion"].(map[string]any)
		if promotion["status"] != "blocked" || promotion["classification"] != "execution_failed" ||
			promotion["productionEligible"] != false || promotion["policy"] != "require" ||
			promotion["destinationEvaluated"] != false {
			t.Fatalf("%s promotion = %v", name, promotion)
		}
		if reasons, ok := promotion["reasons"].([]any); !ok || len(reasons) != 1 {
			t.Fatalf("%s promotion reasons = %v", name, promotion["reasons"])
		}
		if warnings, ok := promotion["warnings"].([]any); !ok || len(warnings) != 0 {
			t.Fatalf("%s promotion warnings = %v", name, promotion["warnings"])
		}
		preserved := rec["preserved"].(map[string]any)
		if preserved["datumResults"] != true || preserved["successfulDatums"] != float64(2) ||
			preserved["outputCommit"] != "out-1" || preserved["outputLifecycle"] != "retained" ||
			preserved["manifestId"] != "man-1" || preserved["logsAvailable"] != true {
			t.Fatalf("%s preserved = %v", name, preserved)
		}
		actions, ok := rec["suggestedActions"].([]any)
		if !ok || len(actions) != 1 {
			t.Fatalf("%s suggestedActions = %v", name, rec["suggestedActions"])
		}
		action := actions[0].(map[string]any)
		if action["kind"] != "retry_failed" || action["command"] != "sandman job replay job-1 --failed-only" ||
			action["safetyNote"] != "replay preflight may refuse with unreplayable items" {
			t.Fatalf("%s action = %v", name, action)
		}
	}
}

func TestRecoverySummaryBackwardCompatibleOmissionAndDecode(t *testing.T) {
	for name, v := range map[string]any{
		"job":         Job{ID: "job-1"},
		"explain job": ExplainJob{ID: "job-1"},
	} {
		raw := mustJSON(t, v)
		var doc map[string]any
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatal(err)
		}
		if _, ok := doc["recovery"]; ok {
			t.Fatalf("%s unexpectedly emitted nil recovery: %s", name, raw)
		}
	}
	// Older daemons and older clients omit the additive field cleanly.
	var oldJob Job
	if err := json.Unmarshal([]byte(`{"id":"j-old","pipeline":"train","state":"failure","reason":"boom"}`), &oldJob); err != nil {
		t.Fatalf("legacy job decode: %v", err)
	}
	if oldJob.Recovery != nil || oldJob.ID != "j-old" || oldJob.State != "failure" {
		t.Fatalf("legacy job = %+v", oldJob)
	}
	var oldExplain ExplainJob
	if err := json.Unmarshal([]byte(`{"id":"j-old","pipeline":"train","state":"failure","reason":"boom"}`), &oldExplain); err != nil {
		t.Fatalf("legacy explain decode: %v", err)
	}
	if oldExplain.Recovery != nil || oldExplain.ID != "j-old" {
		t.Fatalf("legacy explain = %+v", oldExplain)
	}
	// A decoded recovery summary round-trips the wire shape.
	var roundTrip Job
	raw := `{"id":"j1","state":"failure","recovery":{"schemaVersion":1,"jobId":"j1","pipeline":"train","pipelineVersion":2,"state":"failure","failure":{"category":"unknown","categorySource":"unknown"},"counts":{"total":0,"processed":0,"recovered":0,"failed":0,"skipped":0,"remaining":0},"output":{"state":"none","partial":false,"empty":false},"promotion":{"status":"not_applicable","classification":"unverified","productionEligible":false,"policy":"require","destinationEvaluated":false,"reasons":[],"warnings":[]},"preserved":{"datumResults":false,"successfulDatums":0,"logsAvailable":false},"suggestedActions":[]}}`
	if err := json.Unmarshal([]byte(raw), &roundTrip); err != nil {
		t.Fatalf("decode recovery: %v", err)
	}
	if roundTrip.Recovery == nil || roundTrip.Recovery.SchemaVersion != 1 ||
		roundTrip.Recovery.Output.State != RecoveryOutputNone ||
		!reflect.DeepEqual(roundTrip.Recovery.Promotion.Reasons, []RecoveryReason{}) {
		t.Fatalf("round-trip recovery = %+v", roundTrip.Recovery)
	}
	// An action without a safetyNote omits the additive field (old daemons and
	// non-retry actions remain wire-compatible).
	noNote := mustJSON(t, RecoveryAction{Kind: RecoveryActionInspectLogs, Label: "Inspect logs", Command: "sandman logs j1"})
	var actionDoc map[string]any
	if err := json.Unmarshal(noNote, &actionDoc); err != nil {
		t.Fatal(err)
	}
	if _, ok := actionDoc["safetyNote"]; ok {
		t.Fatalf("empty safetyNote was not omitted: %s", noNote)
	}
	var oldAction RecoveryAction
	if err := json.Unmarshal([]byte(`{"kind":"retry_failed","label":"Retry","command":"sandman job replay j1 --failed-only"}`), &oldAction); err != nil {
		t.Fatalf("legacy action decode: %v", err)
	}
	if oldAction.SafetyNote != "" || oldAction.Kind != RecoveryActionRetryFailed {
		t.Fatalf("legacy action = %+v", oldAction)
	}
}
