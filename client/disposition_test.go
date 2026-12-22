package client

import (
	"encoding/json"
	"testing"
)

func TestProducerDispositionSummaryJSONShape(t *testing.T) {
	disp := &DispositionSummary{
		Available: true, Origin: DispositionOriginPersisted, Persisted: true, Required: true,
		ID: "pd-0123456789abcdef0123456789abcdef", DispositionHash: "hash-disp",
		Repo: "data", OutputCommit: "commit-1",
		Ownership: DispositionOwnershipManaged, Completeness: DispositionCompletenessPartial,
		State: "failure", Outcome: "partial_failure", Source: "settlement",
		ProducerKind: "job", ProducerJobID: "job-1", Pipeline: "train", PipelineVersion: 2,
		Reason:             DispositionReason{Code: "partial_output", Message: "partial output retained"},
		BlockingReasons:    []string{"partial_output", "producer_failed"},
		PublicationOutcome: "retained", OutputCommitLifecycle: "retained",
		QualityEvidenceState: "passed",
		Digests: DispositionDigestSummary{
			Present: true, Scheme: "sha256-raw-v1",
			Commit: true, Job: true, Manifest: true, Assessment: true, Bindings: true,
		},
		RecordedAt:    "2026-12-16T12:00:00Z",
		ProducerCount: 1,
	}
	assessment := &AssessmentSummary{
		Available: true, Origin: AssessmentOriginPersisted, Persisted: true,
		ID: "ra-job", AssessmentHash: "ahash", RulesVersion: 1,
		Classification: "execution_failed", ProductionEligible: false,
		Reasons: []AssessmentReason{}, Warnings: []AssessmentWarning{},
		Disposition: disp,
	}
	surfaces := map[string]any{
		"job": Job{
			ID: "j1", AssessmentID: "ra-job", AssessmentHash: "ahash",
			DispositionID: disp.ID, DispositionHash: disp.DispositionHash,
			Assessment: assessment, Disposition: disp,
		},
		"commit":         Commit{ID: "c1", Repo: "data", Disposition: disp},
		"explain job":    ExplainJob{ID: "j1", Assessment: assessment, Disposition: disp},
		"explain commit": ExplainCommit{ID: "c1", Repo: "data", Assessment: assessment, Disposition: disp},
	}
	for name, v := range surfaces {
		raw := mustJSON(t, v)
		var doc map[string]any
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatalf("%s JSON invalid: %v", name, err)
		}
		dispDoc, ok := doc["disposition"].(map[string]any)
		if !ok {
			t.Fatalf("%s missing disposition object: %s", name, raw)
		}
		for _, key := range []string{
			"available", "origin", "persisted", "required", "id", "dispositionHash",
			"repo", "outputCommit", "ownership", "completeness", "state", "outcome",
			"source", "producerKind", "producerJobId", "pipeline", "pipelineVersion",
			"reason", "blockingReasons", "publicationOutcome", "outputCommitLifecycle",
			"qualityEvidenceState", "digests", "recordedAt", "producerCount",
		} {
			if _, ok := dispDoc[key]; !ok {
				t.Fatalf("%s disposition missing %q: %v", name, key, dispDoc)
			}
		}
		if dispDoc["origin"] != "persisted" || dispDoc["ownership"] != "managed" ||
			dispDoc["completeness"] != "partial" || dispDoc["id"] != disp.ID ||
			dispDoc["dispositionHash"] != "hash-disp" {
			t.Fatalf("%s disposition = %v", name, dispDoc)
		}
		reasons := dispDoc["blockingReasons"].([]any)
		if len(reasons) != 2 || reasons[0] != "partial_output" || reasons[1] != "producer_failed" {
			t.Fatalf("%s blockingReasons = %v", name, dispDoc["blockingReasons"])
		}
		digests := dispDoc["digests"].(map[string]any)
		if digests["present"] != true || digests["commit"] != true || digests["qualityReport"] != false {
			t.Fatalf("%s digests = %v", name, digests)
		}
	}

	// Assessment summaries carry the additive disposition object when present.
	raw := mustJSON(t, Job{ID: "j1", Assessment: assessment})
	var jobDoc map[string]any
	if err := json.Unmarshal(raw, &jobDoc); err != nil {
		t.Fatal(err)
	}
	assessmentDoc := jobDoc["assessment"].(map[string]any)
	assessDisp, ok := assessmentDoc["disposition"].(map[string]any)
	if !ok || assessDisp["id"] != disp.ID || assessDisp["completeness"] != "partial" {
		t.Fatalf("assessment disposition JSON = %v", assessmentDoc["disposition"])
	}
}

func TestProducerDispositionSummaryBackwardCompatibleOmissionAndDecode(t *testing.T) {
	// Nil summaries are omitted from every additive surface, preserving the
	// older JSON doc shape for non-terminal jobs/manual commits/old daemons.
	for name, v := range map[string]any{
		"job":            Job{ID: "j1"},
		"commit":         Commit{ID: "c1", Repo: "data"},
		"explain job":    ExplainJob{ID: "j1"},
		"explain commit": ExplainCommit{ID: "c1", Repo: "data"},
		"assessment":     AssessmentSummary{Origin: AssessmentOriginPersisted, Reasons: []AssessmentReason{}, Warnings: []AssessmentWarning{}},
	} {
		raw := mustJSON(t, v)
		var doc map[string]any
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatal(err)
		}
		if _, ok := doc["disposition"]; ok {
			t.Fatalf("%s unexpectedly emitted nil disposition: %s", name, raw)
		}
	}
	// Empty reason/blocking arrays/digests remain explicit when a summary is
	// present, and old documents without disposition decode cleanly.
	empty := &DispositionSummary{
		Origin: DispositionOriginManual, Ownership: DispositionOwnershipManual,
		Reason: DispositionReason{Code: "manual_commit"}, BlockingReasons: []string{},
	}
	raw := mustJSON(t, Commit{ID: "c1", Disposition: empty})
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if _, ok := doc["disposition"].(map[string]any)["blockingReasons"].([]any); !ok {
		t.Fatalf("blockingReasons is not an array: %s", raw)
	}
	if _, ok := doc["disposition"].(map[string]any)["digests"].(map[string]any); !ok {
		t.Fatalf("digests is not an object: %s", raw)
	}
	var oldCommit Commit
	if err := json.Unmarshal([]byte(`{"id":"c-old","repo":"data","finished":true}`), &oldCommit); err != nil {
		t.Fatalf("legacy commit decode: %v", err)
	}
	if oldCommit.Disposition != nil || oldCommit.ID != "c-old" {
		t.Fatalf("legacy commit = %+v", oldCommit)
	}
	var oldJob Job
	if err := json.Unmarshal([]byte(`{"id":"j-old","pipeline":"train","state":"success"}`), &oldJob); err != nil {
		t.Fatalf("legacy job decode: %v", err)
	}
	if oldJob.Disposition != nil || oldJob.ID != "j-old" {
		t.Fatalf("legacy job = %+v", oldJob)
	}
}
