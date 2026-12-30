package main

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"sandman/client"
	jobindex "sandman/internal/jobs/index"
)

func makeJobRec(id, pipeline, state string, i int, base time.Time) jobRec {
	started := base.Add(time.Duration(i) * time.Second).UTC().Format(time.RFC3339Nano)
	return jobRec{
		ID:           id,
		Pipeline:     pipeline,
		State:        state,
		Started:      started,
		OutputCommit: fmt.Sprintf("out-%02d", i),
		InputCommits: []string{fmt.Sprintf("in-%02d", i)},
		Version:      1 + i%3,
	}
}

func listIDs(js []client.Job) []string {
	out := make([]string, len(js))
	for i, j := range js {
		out[i] = j.ID
	}
	return out
}

func TestJobIndexRebuildOnMissingAndCorrupt(t *testing.T) {
	state := t.TempDir()
	d := &daemon{state: state, running: map[string]*runningJob{}}
	base := time.Now().UTC().Add(-time.Hour)
	for i := range 5 {
		writeDirectJob(t, d, makeJobRec(fmt.Sprintf("j%02d", i), "p", stateSuccess, i, base))
	}
	jobs, err := d.listJobsFiltered("", "", nil, false, nil, nil)
	if err != nil {
		t.Fatalf("initial listing: %v", err)
	}
	if len(jobs) != 5 {
		t.Fatalf("initial listing = %d jobs, want 5", len(jobs))
	}
	if _, err := os.Stat(d.jobIndex().Path()); err != nil {
		t.Fatalf("index file was not written: %v", err)
	}
	if _, err := jobindex.LoadFile(d.jobIndex().Path()); err != nil {
		t.Fatalf("fresh index file invalid: %v", err)
	}

	// Corruption (including a checksum mismatch) triggers a full rebuild
	// from the authoritative job records.
	if err := os.WriteFile(d.jobIndex().Path(), []byte("not an index\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	writeDirectJob(t, d, makeJobRec("j05", "p", stateSuccess, 5, base))
	jobs, err = d.listJobsFiltered("", "", nil, false, nil, nil)
	if err != nil || len(jobs) != 6 {
		t.Fatalf("listing after corrupt index = %d (%v), want 6", len(jobs), err)
	}
	if _, err := jobindex.LoadFile(d.jobIndex().Path()); err != nil {
		t.Fatalf("index not repaired after corruption: %v", err)
	}

	// Same JSON shape, wrong checksum.
	b, err := os.ReadFile(d.jobIndex().Path())
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(string(b), "\n")
	if len(lines) < 3 {
		t.Fatalf("index too short: %q", b)
	}
	if !strings.Contains(lines[1], `"crc":`) {
		t.Fatalf("index line missing crc: %s", lines[1])
	}
	lines[1] = strings.Replace(lines[1], `"state":"success"`, `"state":"failure"`, 1)
	if err := os.WriteFile(d.jobIndex().Path(), []byte(strings.Join(lines, "\n")), 0o644); err != nil {
		t.Fatal(err)
	}
	jobs, err = d.listJobsFiltered("", "", []string{stateSuccess}, false, nil, nil)
	if err != nil || len(jobs) != 6 {
		t.Fatalf("listing after checksum tamper = %d (%v), want 6 success jobs", len(jobs), err)
	}

	// Missing index rebuilds from records, and a deleted authoritative
	// record is authoritative over any cached index entry.
	if err := os.Remove(d.jobIndex().Path()); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(d.jobDir("j00")); err != nil {
		t.Fatal(err)
	}
	writeDirectJob(t, d, makeJobRec("j06", "p", stateSuccess, 6, base))
	jobs, err = d.listJobsFiltered("", "", nil, false, nil, nil)
	if err != nil || len(jobs) != 6 {
		t.Fatalf("listing after missing index = %d (%v), want 6", len(jobs), err)
	}
	for _, j := range jobs {
		if j.ID == "j00" {
			t.Fatal("deleted record resurfaced from stale index")
		}
	}

	// Observe/remove tombstones survive a direct reload.
	if err := d.saveJob(&jobRec{ID: "j07", Pipeline: "p", State: stateQueued, Started: base.Format(time.RFC3339Nano)}); err != nil {
		t.Fatalf("saveJob: %v", err)
	}
	jobs, err = d.listJobsFiltered("", "", nil, false, nil, nil)
	if err != nil || !containsID(jobs, "j07") {
		t.Fatalf("saved job missing from index listing: %v (%v)", listIDs(jobs), err)
	}
	if err := os.RemoveAll(d.jobDir("j07")); err != nil {
		t.Fatal(err)
	}
	d.jobIndex().Remove("j07")
	entries, err := jobindex.LoadFile(d.jobIndex().Path())
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := entries["j07"]; ok {
		t.Fatal("removed job still present in durable index")
	}
}

func containsID(js []client.Job, id string) bool {
	for _, j := range js {
		if j.ID == id {
			return true
		}
	}
	return false
}

func TestJobIndexWriteFailureKeepsAuthoritativeRecord(t *testing.T) {
	state := t.TempDir()
	// Make the index parent path a file so index creation/append fails.
	if err := os.WriteFile(filepath.Join(state, "indexes"), []byte("blocked"), 0o644); err != nil {
		t.Fatal(err)
	}
	d := &daemon{state: state, running: map[string]*runningJob{}}
	rec := &jobRec{ID: "keep", Pipeline: "p", State: stateQueued, Started: now()}
	if err := d.saveJob(rec); err != nil {
		t.Fatalf("authoritative save failed because derived index failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(d.jobDir("keep"), "job.json")); err != nil {
		t.Fatalf("authoritative job record missing: %v", err)
	}
	jobs, err := d.listJobsFiltered("", "", nil, false, nil, nil)
	if err != nil {
		t.Fatalf("listing over failed index write: %v", err)
	}
	if !containsID(jobs, "keep") {
		t.Fatalf("job missing from rebuilt in-memory index: %v", listIDs(jobs))
	}
}

func TestJobPaginationFilterAndHistoryCompatibility(t *testing.T) {
	state := t.TempDir()
	d := &daemon{state: state, running: map[string]*runningJob{}}
	base := time.Now().UTC().Add(-time.Hour)
	for i := range 25 {
		st := stateSuccess
		if i%5 == 0 {
			st = stateFailure
		}
		pipe := "p1"
		if i%2 == 1 {
			pipe = "p2"
		}
		rec := makeJobRec(fmt.Sprintf("j%02d", i), pipe, st, i, base)
		if i == 10 {
			rec.Transform = &client.Transform{Image: "img:1", Cmd: []string{"true"}}
			rec.Input = &client.Input{Repo: "r", Glob: "/*"}
		}
		writeDirectJob(t, d, rec)
	}
	for _, p := range []struct {
		name string
		ver  int
	}{{"p1", 3}, {"p2", 2}} {
		b, _ := json.Marshal(&pipelineRec{Pipeline: client.Pipeline{Name: p.name}, Version: p.ver, State: stateRunning})
		if err := os.MkdirAll(filepath.Join(state, "pipelines"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(d.pipelinePath(p.name), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	all, err := d.listJobsFiltered("", "", nil, false, nil, nil)
	if err != nil || len(all) != 25 {
		t.Fatalf("all = %d (%v), want 25", len(all), err)
	}
	if all[0].ID != "j24" || all[24].ID != "j00" {
		t.Fatalf("sort order = %s..%s, want j24..j00", all[0].ID, all[24].ID)
	}

	// Cursor pagination yields every job once in order.
	var seen []string
	cursor := ""
	for pages := 0; pages < 10; pages++ {
		page, err := d.jobIndex().List(jobindex.Query{Limit: 7, Cursor: cursor})
		if err != nil {
			t.Fatalf("page %d: %v", pages, err)
		}
		if page.Total != 25 {
			t.Fatalf("page %d total = %d, want 25", pages, page.Total)
		}
		seen = append(seen, listIDs(page.Jobs)...)
		if !page.HasMore {
			if page.NextCursor != "" {
				t.Fatalf("final page has next cursor %q", page.NextCursor)
			}
			break
		}
		if page.NextCursor == "" {
			t.Fatalf("page %d hasMore without nextCursor", pages)
		}
		cursor = page.NextCursor
	}
	if len(seen) != 25 {
		t.Fatalf("pagination produced %d jobs, want 25: %v", len(seen), seen)
	}
	uniq := map[string]bool{}
	for _, id := range seen {
		if uniq[id] {
			t.Fatalf("pagination duplicated %s", id)
		}
		uniq[id] = true
	}
	for i := range 25 {
		if seen[i] != fmt.Sprintf("j%02d", 24-i) {
			t.Fatalf("pagination order[%d] = %s, want j%02d", i, seen[i], 24-i)
		}
	}

	off, err := d.jobIndex().List(jobindex.Query{Limit: 5, Offset: 10})
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(listIDs(off.Jobs), ","); got != "j14,j13,j12,j11,j10" {
		t.Fatalf("offset page = %s", got)
	}

	succ, err := d.listJobsFiltered("", "", []string{stateSuccess}, false, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, j := range succ {
		if j.State != stateSuccess {
			t.Fatalf("state filter returned %s", j.State)
		}
	}
	if len(succ) != 20 {
		t.Fatalf("state filter = %d success jobs, want 20", len(succ))
	}

	byOut, err := d.listJobsFiltered("", "out-10", nil, true, nil, nil)
	if err != nil || len(byOut) != 1 || byOut[0].ID != "j10" {
		t.Fatalf("output filter = %v (%v)", listIDs(byOut), err)
	}
	if byOut[0].Transform == nil || byOut[0].Input == nil {
		t.Fatalf("full listing missing specs: %+v", byOut[0])
	}
	light, err := d.listJobsFiltered("", "out-10", nil, false, nil, nil)
	if err != nil || len(light) != 1 || light[0].Transform != nil || light[0].Input != nil {
		t.Fatalf("light listing = %+v (%v)", light, err)
	}

	byInput, err := d.listJobsFiltered("", "", nil, false, nil, []string{"in-10"})
	if err != nil || len(byInput) != 1 || byInput[0].ID != "j10" {
		t.Fatalf("input filter = %v (%v)", listIDs(byInput), err)
	}

	p1, err := d.listJobsFiltered("p1", "", nil, false, nil, nil)
	if err != nil || len(p1) != 13 {
		t.Fatalf("p1 = %d (%v), want 13", len(p1), err)
	}
	if _, err := d.listJobsFiltered("missing", "", nil, false, nil, nil); err == nil {
		t.Fatal("missing pipeline listing did not error")
	}

	for _, tc := range []struct {
		depth int
		want  int
	}{{0, 4}, {1, 8}, {-1, 13}} {
		h := tc.depth
		js, err := d.listJobsFiltered("p1", "", nil, false, &h, nil)
		if err != nil {
			t.Fatal(err)
		}
		if len(js) != tc.want {
			t.Fatalf("p1 history=%d = %d jobs, want %d", tc.depth, len(js), tc.want)
		}
	}

	// HTTP compatibility: legacy array route is bounded and reports page
	// metadata in headers; /api/v1/jobs/query and format=page return the
	// envelope.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/api/v1/jobs?pipeline=p1&limit=3&offset=1", nil)
	if err := d.listJobsH(rec, req); err != nil {
		t.Fatal(err)
	}
	var arr []client.Job
	if err := json.Unmarshal(rec.Body.Bytes(), &arr); err != nil {
		t.Fatal(err)
	}
	if len(arr) != 3 {
		t.Fatalf("legacy bounded route returned %d jobs, want 3", len(arr))
	}
	if rec.Header().Get("X-Sandman-Total") != "13" || rec.Header().Get("X-Sandman-Truncated") != "true" {
		t.Fatalf("legacy headers = total %q truncated %q", rec.Header().Get("X-Sandman-Total"), rec.Header().Get("X-Sandman-Truncated"))
	}
	rec = httptest.NewRecorder()
	if err := d.listJobsH(rec, httptest.NewRequest("GET", "/api/v1/jobs/query?limit=3", nil)); err != nil {
		t.Fatal(err)
	}
	var pg jobindex.Page
	if err := json.Unmarshal(rec.Body.Bytes(), &pg); err != nil {
		t.Fatalf("page envelope decode: %v (%s)", err, rec.Body.String())
	}
	if len(pg.Jobs) != 3 || pg.Total != 25 || !pg.HasMore || pg.NextCursor == "" {
		t.Fatalf("page envelope = %+v", pg)
	}
	for _, raw := range []string{"/api/v1/jobs?limit=0", "/api/v1/jobs?offset=-1", "/api/v1/jobs?cursor=not_a_cursor"} {
		rec = httptest.NewRecorder()
		if err := d.listJobsH(rec, httptest.NewRequest("GET", raw, nil)); err == nil {
			t.Fatalf("%s: expected validation error", raw)
		}
	}
}

func TestMetricsCountsUseIndexWithoutScanningJobs(t *testing.T) {
	d := newHealthTestDaemon(t)
	base := time.Now().UTC().Add(-time.Hour)
	for i := range 300 {
		st := stateSuccess
		if i%3 == 0 {
			st = stateFailure
		}
		writeDirectJob(t, d, makeJobRec(fmt.Sprintf("m%03d", i), "p", st, i, base))
	}
	// Build the index once (from records).
	counts, err := d.jobIndex().StateCounts()
	if err != nil {
		t.Fatalf("initial counts: %v", err)
	}
	if counts[stateSuccess] != 200 || counts[stateFailure] != 100 {
		t.Fatalf("counts = %v, want 200 success / 100 failure", counts)
	}
	listings := d.runtime().jobHistoryListings.Load()

	// Move the authoritative job directory aside: a metrics scrape that
	// used the index must still report the counts and must not scan.
	jobsDir := filepath.Join(d.state, "jobs")
	hidden := filepath.Join(d.state, "jobs.hidden")
	if err := os.Rename(jobsDir, hidden); err != nil {
		t.Fatal(err)
	}
	defer os.Rename(hidden, jobsDir)

	fcJobs, _, _, _, _, _ := d.fleetCounts()
	if fcJobs[stateSuccess] != 200 || fcJobs[stateFailure] != 100 {
		t.Fatalf("fleetCounts = %v, want 200/100 from index", fcJobs)
	}
	if got := d.runtime().jobHistoryListings.Load(); got != listings {
		t.Fatalf("metrics scanned job history: %d -> %d", listings, got)
	}
	rec := httptest.NewRecorder()
	if err := d.metricsH(rec, httptest.NewRequest("GET", "/api/v1/metrics", nil)); err != nil {
		t.Fatalf("metricsH: %v", err)
	}
	out := rec.Body.String()
	for _, want := range []string{
		`sandman_jobs{state="success"} 200`,
		`sandman_jobs{state="failure"} 100`,
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("metrics missing %q", want)
		}
	}
	if got := d.runtime().jobHistoryListings.Load(); got != listings {
		t.Fatalf("metricsH scanned job history: %d -> %d", listings, got)
	}

	// Status/dispatch lookup stays on the indexes too.
	if _, ok, err := d.jobIndex().FindState(stateFailure); err != nil || !ok {
		t.Fatal("indexed state lookup missed failure jobs")
	}
	if got := d.runtime().jobHistoryListings.Load(); got != listings {
		t.Fatalf("state lookup scanned job history: %d -> %d", listings, got)
	}
}
