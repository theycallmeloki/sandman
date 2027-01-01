package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"sandman/client"
	jobindex "sandman/internal/jobs/index"
)

// TestJobIndexBucketsReflectUpdatesAndRemovals pins the secondary listing
// buckets used by the bounded query fast paths: exact totals, ordering,
// pagination, and history-depth counts must track saves, state/version
// changes, deletes, and lazily removed ghost records.
func TestJobIndexBucketsReflectUpdatesAndRemovals(t *testing.T) {
	state := t.TempDir()
	d := &daemon{state: state, running: map[string]*runningJob{}}
	base := time.Now().UTC().Add(-time.Hour)
	for _, p := range []struct {
		name string
		ver  int
	}{{"p1", 3}, {"p2", 2}} {
		b, err := json.Marshal(&pipelineRec{Pipeline: client.Pipeline{Name: p.name}, Version: p.ver, State: stateRunning})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(state, "pipelines"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(d.pipelinePath(p.name), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	recs := []jobRec{
		{ID: "j0", Pipeline: "p1", State: stateSuccess, Started: base.Add(0 * time.Second).Format(time.RFC3339Nano), OutputCommit: "dup", Version: 2},
		{ID: "j1", Pipeline: "p1", State: stateSuccess, Started: base.Add(1 * time.Second).Format(time.RFC3339Nano), OutputCommit: "dup", Version: 1},
		{ID: "j2", Pipeline: "p1", State: stateFailure, Started: base.Add(2 * time.Second).Format(time.RFC3339Nano), OutputCommit: "o3", Version: 3},
		{ID: "j3", Pipeline: "p2", State: stateSuccess, Started: base.Add(3 * time.Second).Format(time.RFC3339Nano), OutputCommit: "o4", Version: 1},
		{ID: "j4", Pipeline: "p2", State: stateSuccess, Started: base.Add(4 * time.Second).Format(time.RFC3339Nano), OutputCommit: "o5", Version: 0},
		{ID: "j5", Pipeline: "p1", State: stateSuccess, Started: base.Add(5 * time.Second).Format(time.RFC3339Nano), OutputCommit: "o6", Version: 3},
	}
	for _, rec := range recs {
		writeDirectJob(t, d, rec)
	}

	ids := func(js []client.Job) []string { return listIDs(js) }
	expect := func(label string, got []client.Job, want ...string) {
		t.Helper()
		gotIDs := ids(got)
		if len(gotIDs) != len(want) {
			t.Fatalf("%s = %v, want %v", label, gotIDs, want)
		}
		for i := range want {
			if gotIDs[i] != want[i] {
				t.Fatalf("%s = %v, want %v", label, gotIDs, want)
			}
		}
	}

	h0, h1, hAll := 0, 1, -1
	got, err := d.listJobsFiltered("p1", "", nil, false, &h0, nil)
	if err != nil {
		t.Fatal(err)
	}
	expect("p1 history=0", got, "j5", "j2")
	got, err = d.listJobsFiltered("p1", "", nil, false, &h1, nil)
	if err != nil {
		t.Fatal(err)
	}
	expect("p1 history=1", got, "j5", "j2", "j0")
	got, err = d.listJobsFiltered("p1", "", nil, false, &hAll, nil)
	if err != nil {
		t.Fatal(err)
	}
	expect("p1 history=-1", got, "j5", "j2", "j1", "j0")

	got, err = d.listJobsFiltered("", "", []string{stateSuccess}, false, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	expect("success", got, "j5", "j4", "j3", "j1", "j0")

	got, err = d.listJobsFiltered("", "dup", nil, false, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	expect("output dup", got, "j1", "j0")

	// Cursor pagination over the state bucket returns every matching job
	// once in order, and offset uses the same ordering.
	var paged []client.Job
	cursor := ""
	for range 5 {
		page, err := d.jobIndex().List(jobindex.Query{States: []string{stateSuccess}, Limit: 2, Cursor: cursor})
		if err != nil {
			t.Fatal(err)
		}
		if page.Total != 5 {
			t.Fatalf("paged total = %d, want 5", page.Total)
		}
		paged = append(paged, page.Jobs...)
		if !page.HasMore {
			if page.NextCursor != "" {
				t.Fatalf("final page has next cursor %q", page.NextCursor)
			}
			break
		}
		if page.NextCursor == "" {
			t.Fatal("non-final page missing next cursor")
		}
		cursor = page.NextCursor
	}
	expect("paged success", paged, "j5", "j4", "j3", "j1", "j0")
	off, err := d.jobIndex().List(jobindex.Query{States: []string{stateSuccess}, Limit: 2, Offset: 2})
	if err != nil {
		t.Fatal(err)
	}
	expect("offset success", off.Jobs, "j3", "j1")
	if off.Total != 5 || !off.HasMore {
		t.Fatalf("offset page total/hasMore = %d/%t, want 5/true", off.Total, off.HasMore)
	}

	// Move j2 to another pipeline/state/version: both buckets and the
	// pipeline version counts must follow the authoritative save.
	updated := recs[2]
	updated.Pipeline = "p2"
	updated.State = stateSuccess
	updated.Version = 0
	// Synthetic index fixture: prevent immutable assessment identity checks
	// from blocking the later output-commit correction this test exercises.
	updated.AssessmentDeferred = true
	if err := d.saveJob(&updated); err != nil {
		t.Fatalf("save updated job: %v", err)
	}
	got, err = d.listJobsFiltered("p1", "", nil, false, &hAll, nil)
	if err != nil {
		t.Fatal(err)
	}
	expect("p1 history=-1 after move", got, "j5", "j1", "j0")
	got, err = d.listJobsFiltered("p1", "", nil, false, &h1, nil)
	if err != nil {
		t.Fatal(err)
	}
	expect("p1 history=1 after move", got, "j5", "j0")
	got, err = d.listJobsFiltered("", "", []string{stateFailure}, false, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	expect("failure after move", got)
	got, err = d.listJobsFiltered("", "", []string{stateSuccess}, false, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	expect("success after move", got, "j5", "j4", "j3", "j2", "j1", "j0")
	got, err = d.listJobsFiltered("p2", "o3", nil, false, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	expect("moved output", got, "j2")

	// Save j2's output correction to a different commit; the old output
	// bucket must no longer find it.
	updated.OutputCommit = "o3b"
	if err := d.saveJob(&updated); err != nil {
		t.Fatalf("save output correction: %v", err)
	}
	got, err = d.listJobsFiltered("", "o3", nil, false, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	expect("old output after correction", got)
	got, err = d.listJobsFiltered("", "o3b", nil, false, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	expect("new output after correction", got, "j2")

	// Delete one job normally and remove another record behind the index:
	// the second must be detected lazily as a ghost and removed from both
	// the entries and the state bucket.
	if err := os.RemoveAll(d.jobDir("j0")); err != nil {
		t.Fatal(err)
	}
	d.jobIndex().Remove("j0")
	if err := os.RemoveAll(d.jobDir("j1")); err != nil {
		t.Fatal(err)
	}
	page, err := d.jobIndex().List(jobindex.Query{States: []string{stateSuccess}, Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	expect("success after delete and ghost", page.Jobs, "j5", "j4", "j3", "j2")
	if page.Total != 4 {
		t.Fatalf("total after delete and ghost = %d, want 4", page.Total)
	}
	if _, ok := d.jobIndex().Lookup("j1"); ok {
		t.Fatal("ghost job j1 remains in the index after query")
	}
}
