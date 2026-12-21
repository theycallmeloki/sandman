package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"sandman/client"
)

// TestFourthAuditC5JobOutcomeIndependentDimensions pins C5-1: execution, data quality,
// and publication are independent dimensions in the result model and JSON
// contract, and no dimension overwrites another.
func TestFourthAuditC5JobOutcomeIndependentDimensions(t *testing.T) {
	cases := []struct {
		name string
		rec  jobRec
		want client.JobOutcome
	}{
		{
			name: "success passed published",
			rec: jobRec{State: stateSuccess, OutputCommit: "out-1",
				Quality: &client.JobQuality{State: client.QualityStatePassed, Passed: true},
				Outcome: &client.JobOutcome{Publication: client.PublicationOutcomePublished}},
			want: client.JobOutcome{Execution: client.ExecutionOutcomeSuccess, DataQuality: client.DataQualityOutcomePassed, Publication: client.PublicationOutcomePublished},
		},
		{
			name: "partial failure passed retained",
			rec: jobRec{State: stateFailure, OutputCommit: "out-2", Processed: 1, Failed: 1,
				Quality: &client.JobQuality{State: client.QualityStatePassed, Passed: true},
				Outcome: &client.JobOutcome{Publication: client.PublicationOutcomeRetained, PartialOutputPolicy: client.PartialOutputPolicyRetain}},
			want: client.JobOutcome{Execution: client.ExecutionOutcomePartialFailure, DataQuality: client.DataQualityOutcomePassed, Publication: client.PublicationOutcomeRetained, PartialOutputPolicy: client.PartialOutputPolicyRetain},
		},
		{
			name: "failure rejected suppressed",
			rec: jobRec{State: stateFailure, OutputCommit: "out-3",
				Quality: &client.JobQuality{State: client.QualityStateFailed, Passed: false},
				Outcome: &client.JobOutcome{Publication: client.PublicationOutcomeSuppressed, PublicationReason: "quality gate failed"}},
			want: client.JobOutcome{Execution: client.ExecutionOutcomeFailure, DataQuality: client.DataQualityOutcomeRejected, Publication: client.PublicationOutcomeSuppressed},
		},
		{
			name: "cancelled unavailable published",
			rec: jobRec{State: stateKilled, OutputCommit: "out-4", TimedOut: true,
				Quality: &client.JobQuality{State: client.QualityStateFailed, Passed: false},
				Outcome: &client.JobOutcome{Publication: client.PublicationOutcomePublished}},
			want: client.JobOutcome{Execution: client.ExecutionOutcomeCancelled, DataQuality: client.DataQualityOutcomeUnavailable, Publication: client.PublicationOutcomePublished},
		},
		{
			name: "success skipped suppressed no output",
			rec: jobRec{State: stateSuccess,
				Outcome: &client.JobOutcome{Publication: client.PublicationOutcomeSuppressed, PublicationReason: "zero-datum job opened no output revision"}},
			want: client.JobOutcome{Execution: client.ExecutionOutcomeSuccess, DataQuality: client.DataQualityOutcomeSkipped, Publication: client.PublicationOutcomeSuppressed},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := tc.rec
			finalizeJobOutcome(&rec)
			if rec.Outcome == nil {
				t.Fatal("finalizeJobOutcome left outcome nil")
			}
			o := rec.Outcome
			if o.SchemaVersion != client.JobOutcomeSchemaVersion ||
				o.Execution != tc.want.Execution || o.DataQuality != tc.want.DataQuality ||
				o.Publication != tc.want.Publication || o.PartialOutputPolicy != tc.want.PartialOutputPolicy {
				t.Fatalf("outcome = %+v, want %+v", o, tc.want)
			}
			raw, err := json.Marshal(rec)
			if err != nil {
				t.Fatal(err)
			}
			var doc map[string]any
			if err := json.Unmarshal(raw, &doc); err != nil {
				t.Fatal(err)
			}
			od, ok := doc["outcome"].(map[string]any)
			if !ok {
				t.Fatalf("job JSON missing outcome object: %s", raw)
			}
			for key, want := range map[string]any{
				"schemaVersion": float64(client.JobOutcomeSchemaVersion),
				"execution":     tc.want.Execution,
				"dataQuality":   tc.want.DataQuality,
				"publication":   tc.want.Publication,
			} {
				if od[key] != want {
					t.Fatalf("outcome.%s = %v, want %v (doc %s)", key, od[key], want, raw)
				}
			}
			// The dimensions are represented independently, never as one
			// conflated status field.
			if strings.Contains(string(raw), `"resultStatus"`) {
				t.Fatalf("outcome conflated dimensions: %s", raw)
			}
		})
	}
}

// TestFourthAuditC5LegacyJobOutcomeDerivedOnRead pins the additive migration/versioning
// rule: legacy durable records without an outcome decode unchanged and
// readers derive the same dimensions without mutating the persisted record.
func TestFourthAuditC5LegacyJobOutcomeDerivedOnRead(t *testing.T) {
	d, _, _ := ibNewDaemon(t)
	dir := d.jobDir("legacy-job")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	legacy := `{"id":"legacy-job","pipeline":"p","state":"failure","reason":"datum failed",` +
		`"outputCommit":"c000000000000001","started":"2026-01-01T00:00:00Z",` +
		`"finished":"2026-01-01T00:00:01Z","processed":1,"failed":1}`
	path := filepath.Join(dir, "job.json")
	if err := os.WriteFile(path, []byte(legacy), 0o644); err != nil {
		t.Fatal(err)
	}
	rec, err := d.loadJobRec("legacy-job")
	if err != nil {
		t.Fatal(err)
	}
	if rec.Outcome != nil {
		t.Fatalf("legacy file decoded an explicit outcome: %+v", rec.Outcome)
	}
	info, err := d.inspectJob("legacy-job")
	if err != nil {
		t.Fatal(err)
	}
	if info.Outcome == nil || info.Outcome.SchemaVersion != client.JobOutcomeSchemaVersion ||
		info.Outcome.Execution != client.ExecutionOutcomePartialFailure ||
		info.Outcome.DataQuality != client.DataQualityOutcomeSkipped ||
		info.Outcome.Publication != client.PublicationOutcomePublished {
		t.Fatalf("legacy derived outcome = %+v", info.Outcome)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), `"outcome"`) {
		t.Fatalf("inspection mutated legacy job.json with derived outcome: %s", raw)
	}
}

// TestFourthAuditC5JobOutcomeManifestAndWireContract pins that the outcome is part of the
// durable job record, reproducibility manifest, and inspected job JSON.
func TestFourthAuditC5JobOutcomeManifestAndWireContract(t *testing.T) {
	d, _, _ := ibNewDaemon(t)
	rec := &jobRec{
		ID: "outcome-job", Pipeline: "outcome-pipe", State: stateFailure,
		Started: now(), Finished: now(), OutputCommit: "c000000000000002",
		Processed: 1, Failed: 1,
		Quality: &client.JobQuality{State: client.QualityStatePassed, Passed: true},
		Outcome: &client.JobOutcome{
			Publication:         client.PublicationOutcomeRetained,
			PartialOutputPolicy: client.PartialOutputPolicyRetain,
			PublicationReason:   "partial output retained by policy",
		},
	}
	if err := d.saveJob(rec); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(d.jobDir(rec.ID), "job.json"))
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	outcome, ok := doc["outcome"].(map[string]any)
	if !ok {
		t.Fatalf("job.json missing outcome: %s", raw)
	}
	if outcome["execution"] != client.ExecutionOutcomePartialFailure ||
		outcome["dataQuality"] != client.DataQualityOutcomePassed ||
		outcome["publication"] != client.PublicationOutcomeRetained ||
		outcome["partialOutputPolicy"] != client.PartialOutputPolicyRetain {
		t.Fatalf("job.json outcome = %v", outcome)
	}
	manifest, ok := doc["manifest"].(map[string]any)
	if !ok {
		t.Fatalf("job.json missing manifest: %s", raw)
	}
	mo, ok := manifest["outcome"].(map[string]any)
	if !ok || mo["execution"] != client.ExecutionOutcomePartialFailure ||
		mo["dataQuality"] != client.DataQualityOutcomePassed ||
		mo["publication"] != client.PublicationOutcomeRetained {
		t.Fatalf("manifest outcome = %v", mo)
	}
	info, err := d.inspectJob(rec.ID)
	if err != nil {
		t.Fatal(err)
	}
	if info.Outcome == nil || info.Outcome.Publication != client.PublicationOutcomeRetained ||
		info.Outcome.OutputCommitLifecycle != client.CommitLifecycleRetained {
		t.Fatalf("inspected outcome = %+v", info.Outcome)
	}
	wire, err := json.Marshal(info)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(wire), `"outcome":{`) ||
		!strings.Contains(string(wire), `"publication":"retained"`) {
		t.Fatalf("job wire JSON missing outcome: %s", wire)
	}
}
