package index

import (
	"path/filepath"
	"testing"

	"sandman/client"
)

// TestSelectBoundedCandidatesMatchesIndexSelection pins parity between the
// shared priority ordering used by the directory fallback and the durable
// index selection for active jobs, exact commit producers, and recent
// history, including startup-time ties and duplicate/empty focus commits.
func TestSelectBoundedCandidatesMatchesIndexSelection(t *testing.T) {
	jobs := map[string]client.Job{
		"active-q":   {ID: "active-q", State: "queued", Started: "2026-01-01T00:00:01Z"},
		"active-r-a": {ID: "active-r-a", State: "running", Started: "2026-01-01T00:00:02Z"},
		"active-r-b": {ID: "active-r-b", State: "running", Started: "2026-01-01T00:00:02Z"},
		"prod-1":     {ID: "prod-1", State: "success", OutputCommit: "c1", Started: "2020-01-01T00:00:00Z"},
		"prod-2":     {ID: "prod-2", State: "failed", OutputCommit: "c2", Started: "2021-01-01T00:00:00Z"},
		"hist-b":     {ID: "hist-b", State: "success", Started: "2025-01-01T00:00:00Z"},
		"hist-a":     {ID: "hist-a", State: "success", Started: "2025-01-01T00:00:00Z"},
		"hist-c":     {ID: "hist-c", State: "success", Started: "2024-01-01T00:00:00Z"},
	}
	path := filepath.Join(t.TempDir(), "jobs.jsonl")
	if err := WriteFile(path, jobs); err != nil {
		t.Fatal(err)
	}
	idx := New(path, Sources{})
	if err := idx.LoadReadOnly(); err != nil {
		t.Fatal(err)
	}
	candidates := make([]Candidate, 0, len(jobs))
	for id, j := range jobs {
		candidates = append(candidates, Candidate{
			ID: id, State: j.State, OutputCommit: j.OutputCommit, Started: j.Started,
		})
	}
	focus := []string{"c1", "c2", "c1", ""}
	for limit := 1; limit <= len(jobs)+1; limit++ {
		wantIDs, wantTrunc, err := idx.SelectBoundedReadOnly(limit, focus...)
		if err != nil {
			t.Fatalf("limit %d index selection: %v", limit, err)
		}
		gotIDs, gotTrunc := SelectBoundedCandidates(candidates, limit, focus...)
		if gotTrunc != wantTrunc || len(gotIDs) != len(wantIDs) {
			t.Fatalf("limit %d parity mismatch: got (%v,%v) want (%v,%v)", limit, gotIDs, gotTrunc, wantIDs, wantTrunc)
		}
		for i := range wantIDs {
			if gotIDs[i] != wantIDs[i] {
				t.Fatalf("limit %d order[%d] = %q, want %q", limit, i, gotIDs[i], wantIDs[i])
			}
		}
	}
}
