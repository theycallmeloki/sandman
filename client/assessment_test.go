package client

import (
	"encoding/json"
	"testing"
)

func TestRevisionAssessmentSummaryJSONShape(t *testing.T) {
	summary := &AssessmentSummary{
		Available: true, Origin: AssessmentOriginPersisted, Persisted: true,
		ID: "ra-job", AssessmentHash: "abc123", RulesVersion: 1,
		Classification: "execution_failed", ProductionEligible: false,
		Reasons:  []AssessmentReason{{Code: "producer_failed", Blocking: true, Message: "boom"}},
		Warnings: []AssessmentWarning{},
	}
	jobRaw, err := json.Marshal(Job{ID: "j1", AssessmentID: "ra-job", AssessmentHash: "abc123", Assessment: summary})
	if err != nil {
		t.Fatal(err)
	}
	var jobDoc map[string]any
	if err := json.Unmarshal(jobRaw, &jobDoc); err != nil {
		t.Fatal(err)
	}
	assessment, ok := jobDoc["assessment"].(map[string]any)
	if !ok {
		t.Fatalf("job assessment JSON = %v", jobDoc["assessment"])
	}
	if assessment["available"] != true || assessment["origin"] != "persisted" ||
		assessment["persisted"] != true || assessment["id"] != "ra-job" ||
		assessment["assessmentHash"] != "abc123" || assessment["rulesVersion"] != float64(1) ||
		assessment["classification"] != "execution_failed" || assessment["productionEligible"] != false {
		t.Fatalf("assessment JSON = %v", assessment)
	}
	reasons, ok := assessment["reasons"].([]any)
	if !ok || len(reasons) != 1 {
		t.Fatalf("assessment reasons JSON = %v", assessment["reasons"])
	}
	reason := reasons[0].(map[string]any)
	if reason["code"] != "producer_failed" || reason["blocking"] != true || reason["message"] != "boom" {
		t.Fatalf("assessment reason JSON = %v", reason)
	}
	if warnings, ok := assessment["warnings"].([]any); !ok || len(warnings) != 0 {
		t.Fatalf("assessment warnings JSON = %v", assessment["warnings"])
	}

	// Nil summaries are omitted from all three additive surfaces.
	for name, raw := range map[string][]byte{
		"job":         mustJSON(t, Job{ID: "j1"}),
		"explain job": mustJSON(t, ExplainJob{ID: "j1"}),
		"commit":      mustJSON(t, ExplainCommit{ID: "c1"}),
	} {
		var doc map[string]any
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatal(err)
		}
		if _, ok := doc["assessment"]; ok {
			t.Fatalf("%s unexpectedly emitted nil assessment: %s", name, raw)
		}
	}
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
