package explain

import (
	"fmt"
	"testing"

	"sandman/internal/jobs/record"
)

func TestDatumDedupPrefersImmutableEvidence(t *testing.T) {
	immutable := map[string]record.DatumState{
		"a": {Outcome: "success", OutputCommit: "out-orig"},
	}
	rec := &record.Job{DatumResults: immutable}
	liveCalled := false
	got := DatumDedup(rec, func() map[string]record.DatumState {
		liveCalled = true
		return map[string]record.DatumState{
			"a": {Outcome: "success", OutputCommit: "out-live"},
		}
	})
	if liveCalled {
		t.Fatal("live lookup called despite immutable datum results")
	}
	if got["a"].OutputCommit != "out-orig" {
		t.Fatalf("selected datum results = %+v, want immutable out-orig", got)
	}

	legacy := map[string]record.DatumState{"a": {Outcome: "failed", Reason: "exit 1"}}
	got = DatumDedup(&record.Job{}, func() map[string]record.DatumState { return legacy })
	if got["a"].Reason != "exit 1" || got["a"].Outcome != "failed" {
		t.Fatalf("legacy datum results = %+v", got)
	}
	if got := DatumDedup(nil, nil); len(got) != 0 {
		t.Fatalf("nil datum results = %+v, want empty", got)
	}
}

func TestDatumResultsSortedUnionAndImmutablePrecedence(t *testing.T) {
	rec := &record.Job{
		OutputCommit: "out-job",
		DatumIDs:     []string{"c"},
		DatumStates:  map[string]string{"b": "failed", "a": "success"},
		DatumResults: map[string]record.DatumState{
			"c": {
				Hash:            "in-c",
				Outcome:         "success",
				OutputCommit:    "out-c",
				Files:           []record.FileRef{{Path: "out/c", Hash: "blob-c", Size: 7}},
				PipelineVersion: 3,
				SpecCommit:      "spec-3",
				ExecConfigHash:  "cfg",
			},
		},
	}
	// The live dedup view carries a newer result for a and an extra datum d;
	// immutable jobs must still project only the job's recorded evidence.
	dedup := map[string]record.DatumState{
		"a": {Outcome: "success", Files: []record.FileRef{{Path: "out/a", Hash: "blob-new", Size: 99}}},
		"c": {Outcome: "success", OutputCommit: "out-new"},
		"d": {Outcome: "success"},
	}
	got := DatumResults(rec, dedup)
	if len(got) != 3 {
		t.Fatalf("datum results = %+v, want 3", got)
	}
	if got[0].DatumID != "a" || got[1].DatumID != "b" || got[2].DatumID != "c" {
		t.Fatalf("datum result order = %q,%q,%q", got[0].DatumID, got[1].DatumID, got[2].DatumID)
	}
	if got[0].OutputCommit != "out-job" || got[0].Outcome != "success" {
		t.Fatalf("legacy datum result a = %+v", got[0])
	}
	if got[1].Outcome != "failed" || got[1].OutputFiles == nil || len(got[1].OutputFiles) != 0 {
		t.Fatalf("state-only datum result b = %+v", got[1])
	}
	c := got[2]
	if c.OutputCommit != "out-c" || c.InputHash != "in-c" || len(c.OutputFiles) != 1 ||
		c.OutputFiles[0].Hash != "blob-c" || c.OutputFiles[0].Size != 7 ||
		c.ExecutionIdentity == nil || c.ExecutionIdentity.PipelineVersion != 3 ||
		c.ExecutionIdentity.ExecutionConfigHash != "cfg" {
		t.Fatalf("datum result c = %+v", c)
	}
	if got := DatumResults(nil, dedup); len(got) != 0 {
		t.Fatalf("nil record datum results = %+v, want empty", got)
	}
}

func TestAttemptsAggregationAndFailedDatumTruncation(t *testing.T) {
	rec := &record.Job{
		Processed:   3,
		Recovered:   1,
		Failed:      2,
		Skipped:     4,
		DatumIDs:    []string{},
		DatumStates: map[string]string{},
	}
	got := Attempts(rec, nil)
	if got.Succeeded != 3 || got.Recovered != 1 || got.Failed != 2 || got.Skipped != 4 ||
		got.DatumCount != 10 || got.MaxTries != 1 || got.FailedDatums == nil {
		t.Fatalf("counter-only attempts = %+v", got)
	}

	states := map[string]string{}
	dedup := map[string]record.DatumState{}
	for i := range MaxFailedDatums + 2 {
		id := fmt.Sprintf("d%02d", i+1)
		states[id] = "failed"
		dedup[id] = record.DatumState{Outcome: "success", Tries: 2, Reason: "first"}
	}
	states["ok"] = "success"
	dedup["ok"] = record.DatumState{Outcome: "failed", Tries: 1, Reason: "ignored"}
	states["recovered"] = "recovered"
	dedup["recovered"] = record.DatumState{Outcome: "recovered", Tries: 3}
	states["skipped"] = "skipped"
	dedup["skipped"] = record.DatumState{Outcome: "skipped", Tries: 1}
	rec2 := &record.Job{DatumIDs: []string{"ok"}, DatumStates: states}
	got = Attempts(rec2, dedup)
	if got.DatumCount != MaxFailedDatums+5 || got.Succeeded != 1 || got.Recovered != 1 ||
		got.Skipped != 1 || got.Failed != MaxFailedDatums+2 ||
		got.MaxTries != 3 || got.Retried != MaxFailedDatums+3 {
		t.Fatalf("attempt aggregation = %+v", got)
	}
	if len(got.FailedDatums) != MaxFailedDatums || !got.FailedDatumsTruncated {
		t.Fatalf("failed datum truncation = len %d truncated %v", len(got.FailedDatums), got.FailedDatumsTruncated)
	}
	if got.FailedDatums[0].ID != "d01" || got.FailedDatums[0].Reason != "first" ||
		got.FailedDatums[0].Tries != 2 || got.FailedDatums[0].Outcome != "failed" {
		t.Fatalf("first failed datum = %+v", got.FailedDatums[0])
	}
	if got.FailedDatums[MaxFailedDatums-1].ID != fmt.Sprintf("d%02d", MaxFailedDatums) {
		t.Fatalf("last retained failed datum = %+v", got.FailedDatums[MaxFailedDatums-1])
	}
	if got := Attempts(nil, dedup); got.FailedDatums == nil || got.DatumCount != 0 {
		t.Fatalf("nil attempts = %+v", got)
	}
}
