package datum

import (
	"testing"

	"sandman/client"
	"sandman/internal/execution"
	"sandman/internal/jobs"
	"sandman/internal/jobs/record"
)

func TestCacheSelection(t *testing.T) {
	id := client.ExecutionIdentity{PipelineVersion: 1, SpecCommit: "spec", TransformHash: "tr", ImageDigest: "image", ExecutionConfigHash: "cfg"}
	inputs := &Inputs{Datums: []Datum{{ID: "d", Hash: "same"}}}
	for _, tc := range []struct {
		name                                string
		historical, disabled, missing, skip bool
		reason                              string
	}{
		{"live", false, false, false, true, client.IncrementalReasonLiveDedupHit},
		{"disabled", false, true, false, false, client.IncrementalReasonCachePolicyNone},
		{"historical", true, false, false, true, client.IncrementalReasonHistoricalDedupHit},
		{"missing output", true, false, true, false, client.IncrementalReasonCacheEntryUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := &record.Job{ID: "current"}
			if tc.disabled {
				rec.ExecutionPlan = &execution.Plan{CachePolicy: execution.CachePolicy{Mode: execution.CachePolicyNone}}
			}
			prior := record.DatumState{Hash: "same", ProducerJobID: "previous", Outcome: jobs.StateSuccess, Files: []record.FileRef{{Hash: "blob"}}}
			prior.SetExecutionIdentity(id)
			checks := 0
			req := CacheRequest{Identity: id, Policy: client.SideEffectPolicy{Historical: tc.historical}, Table: map[string]record.DatumState{"d": prior}, Available: func(record.DatumState) bool { checks++; return !tc.missing }}
			plan := req.Select(nil, rec, inputs)
			dec := plan.Decisions["d"]
			if plan.Err != nil || plan.Skipped["d"] != tc.skip || (len(plan.Todo) == 0) != tc.skip || dec.Reason != tc.reason || dec.PriorJobID != "previous" {
				t.Fatalf("plan %+v", plan)
			}
			if tc.historical && checks != 1 || !tc.historical && checks != 0 {
				t.Fatalf("availability checks %d", checks)
			}
			if tc.missing && len(plan.Table["d"].Files) > 0 {
				t.Fatal("historical miss retained stale output")
			}
		})
	}
}
