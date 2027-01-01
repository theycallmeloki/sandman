package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"sandman/client"
	"sandman/internal/disposition"
	jobindex "sandman/internal/jobs/index"
)

// TestJobListingExistenceValidationSkipsFullRecordReads pins the bounded
// listing path: a lightweight page validates record existence (so a removed
// record is still detected as a ghost) without decoding every job record,
// which scales with the per-job datum payload on large pipelines.
func TestJobListingExistenceValidationSkipsFullRecordReads(t *testing.T) {
	d := &daemon{state: t.TempDir(), running: map[string]*runningJob{}}
	base := time.Now().UTC().Add(-time.Hour)
	for i := range 3 {
		writeDirectJob(t, d, makeJobRec(fmt.Sprintf("j%02d", i), "p", stateSuccess, i, base))
	}
	if err := d.jobIndex().Ensure(); err != nil {
		t.Fatalf("build job index: %v", err)
	}
	before := d.runtime().jobRecordLoads.Load()

	rec := httptest.NewRecorder()
	if err := d.listJobsH(rec, httptest.NewRequest("GET", "/api/v1/jobs", nil)); err != nil {
		t.Fatalf("listJobsH: %v", err)
	}
	if got := d.runtime().jobRecordLoads.Load(); got != before {
		t.Fatalf("lightweight listing loaded %d job record(s), want 0", got-before)
	}
	var jobs []client.Job
	if err := json.Unmarshal(rec.Body.Bytes(), &jobs); err != nil {
		t.Fatalf("decode listing: %v", err)
	}
	if len(jobs) != 3 {
		t.Fatalf("listing returned %d jobs, want 3", len(jobs))
	}

	// A removed authoritative record is still detected and pruned as a ghost
	// by the existence check.
	if err := os.RemoveAll(d.jobDir("j01")); err != nil {
		t.Fatal(err)
	}
	rec = httptest.NewRecorder()
	if err := d.listJobsH(rec, httptest.NewRequest("GET", "/api/v1/jobs", nil)); err != nil {
		t.Fatalf("listJobsH after removal: %v", err)
	}
	if got := d.runtime().jobRecordLoads.Load(); got != before {
		t.Fatalf("ghost validation loaded %d job record(s), want 0", got-before)
	}
	var after []client.Job
	if err := json.Unmarshal(rec.Body.Bytes(), &after); err != nil {
		t.Fatalf("decode listing after removal: %v", err)
	}
	if len(after) != 2 {
		t.Fatalf("listing after removal returned %d jobs, want 2: %v", len(after), listIDs(after))
	}
	for _, j := range after {
		if j.ID == "j01" {
			t.Fatal("removed job remained in the listing")
		}
	}
}

// TestJobListingRebuildDeadlineReturnsExplicitUnavailable pins the bounded
// rebuild failure mode: when the index cannot be built within the request
// budget the handler returns an explicit 503 instead of blocking on the
// full job history.
func TestJobListingRebuildDeadlineReturnsExplicitUnavailable(t *testing.T) {
	state := t.TempDir()
	d := &daemon{state: state, running: map[string]*runningJob{}}
	d.runtime()
	d.runtime().jobIndex = jobindex.New(filepath.Join(state, "indexes", "jobs.jsonl"), jobindex.Sources{
		ScanWithin: func(time.Time) (map[string]client.Job, error) {
			return nil, context.DeadlineExceeded
		},
		Scan: func() (map[string]client.Job, error) {
			return map[string]client.Job{}, nil
		},
	})

	rec := httptest.NewRecorder()
	hErr(d.listJobsH).ServeHTTP(rec, httptest.NewRequest("GET", "/api/v1/jobs", nil))
	if rec.Code != 503 {
		t.Fatalf("status = %d, want 503; body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "job_listing_unavailable") {
		t.Fatalf("error body missing stable code: %s", rec.Body.String())
	}
}

// TestJobListingConcurrentRebuildDeadlineReturns503 pins a listing racing a
// blocked rebuild: the HTTP handler respects its request budget and returns
// an explicit 503 without waiting for the rebuild to release.
func TestJobListingConcurrentRebuildDeadlineReturns503(t *testing.T) {
	state := t.TempDir()
	d := &daemon{state: state, running: map[string]*runningJob{}}
	d.runtime()
	started := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	d.runtime().jobIndex = jobindex.New(filepath.Join(state, "indexes", "jobs.jsonl"), jobindex.Sources{
		Scan: func() (map[string]client.Job, error) {
			once.Do(func() { close(started) })
			<-release
			return map[string]client.Job{}, nil
		},
	})
	released := false
	defer func() {
		if !released {
			close(release)
		}
	}()

	first := httptest.NewRecorder()
	firstDone := make(chan struct{})
	go func() {
		hErr(d.listJobsH).ServeHTTP(first, httptest.NewRequest("GET", "/api/v1/jobs", nil))
		close(firstDone)
	}()
	<-started

	rec := httptest.NewRecorder()
	hErr(d.listJobsH).ServeHTTP(rec, httptest.NewRequest("GET", "/api/v1/jobs", nil))
	if rec.Code != 503 {
		t.Fatalf("status = %d, want 503; body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "job_listing_unavailable") {
		t.Fatalf("error body missing stable code: %s", rec.Body.String())
	}
	select {
	case <-firstDone:
		t.Fatal("first request finished before rebuild release")
	default:
	}

	released = true
	close(release)
	<-firstDone
	if first.Code != 200 {
		t.Fatalf("first status = %d, want 200; body=%s", first.Code, first.Body.String())
	}
	normal := httptest.NewRecorder()
	hErr(d.listJobsH).ServeHTTP(normal, httptest.NewRequest("GET", "/api/v1/jobs", nil))
	if normal.Code != 200 {
		t.Fatalf("normal status = %d, want 200; body=%s", normal.Code, normal.Body.String())
	}
}

// TestJobListingContentionAfterEnsureReturns503 holds index write contention
// during ghost cleanup, after the listing's Ensure already succeeded, and
// verifies the HTTP handler still returns its explicit 503 within the request
// budget instead of hanging behind the writer.
func TestJobListingContentionAfterEnsureReturns503(t *testing.T) {
	state := t.TempDir()
	d := &daemon{state: state, running: map[string]*runningJob{}}
	d.runtime()
	indexPath := filepath.Join(state, "indexes", "jobs.jsonl")
	if err := jobindex.WriteFile(indexPath, map[string]client.Job{
		"ghost": {ID: "ghost", State: stateSuccess, Started: now()},
	}); err != nil {
		t.Fatal(err)
	}
	scanStarted := make(chan struct{})
	release := make(chan struct{})
	ensureDone := make(chan error, 1)
	var triggerOnce sync.Once
	var idx *jobindex.Index
	idx = jobindex.New(indexPath, jobindex.Sources{
		Scan: func() (map[string]client.Job, error) {
			close(scanStarted)
			<-release
			return map[string]client.Job{"ghost": {ID: "ghost", State: stateSuccess}}, nil
		},
		Exists: func(string) bool {
			triggered := false
			triggerOnce.Do(func() {
				triggered = true
				if err := os.Remove(indexPath); err != nil {
					t.Errorf("remove index: %v", err)
				}
				go func() { ensureDone <- idx.Ensure() }()
				<-scanStarted
			})
			return !triggered
		},
	})
	d.runtime().jobIndex = idx
	if err := idx.Ensure(); err != nil {
		t.Fatalf("warm index: %v", err)
	}
	released := false
	defer func() {
		if !released {
			close(release)
			if err := <-ensureDone; err != nil {
				t.Errorf("background rebuild err = %v", err)
			}
		}
	}()

	rec := httptest.NewRecorder()
	hErr(d.listJobsH).ServeHTTP(rec, httptest.NewRequest("GET", "/api/v1/jobs", nil))
	if rec.Code != 503 {
		t.Fatalf("status = %d, want 503; body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "job_listing_unavailable") {
		t.Fatalf("error body missing stable code: %s", rec.Body.String())
	}
	released = true
	close(release)
	if err := <-ensureDone; err != nil {
		t.Fatalf("background rebuild err = %v", err)
	}
}

// TestHealthReportDeadlineReturnsExplicitPartial pins the health fail-open
// contract: once the scan budget is exhausted the report still returns, but
// dependent indicators are unknown and the incompleteness is an explicit
// issue (status degraded, never healthy-as-if-complete).
func TestHealthReportDeadlineReturnsExplicitPartial(t *testing.T) {
	d := newHealthTestDaemon(t)
	dispositionTestCommit(t, d, "out", defaultBranch, map[string]string{"r.txt": "complete"}, "")

	rep, err := d.healthReportWithin(time.Now().UTC(), time.Now().Add(-time.Second))
	if err != nil {
		t.Fatalf("healthReportWithin: %v", err)
	}
	if rep.ReclaimableStorage.Known {
		t.Fatalf("expired scan reported reclaimable storage known: %+v", rep.ReclaimableStorage)
	}
	if rep.ProducerDispositions.Known {
		t.Fatalf("expired scan reported producer dispositions known: %+v", rep.ProducerDispositions)
	}
	found := false
	for _, issue := range rep.Issues {
		if issue.Code == "health_scan_incomplete" {
			found = true
		}
	}
	if !found {
		t.Fatalf("expired scan missing health_scan_incomplete issue: %+v", rep.Issues)
	}
	if rep.Status != client.HealthStatusDegraded {
		t.Fatalf("expired scan status = %q, want degraded", rep.Status)
	}

	// A normal small-state report is complete and carries no such issue.
	normal, err := d.healthReport(time.Now().UTC())
	if err != nil {
		t.Fatalf("healthReport: %v", err)
	}
	if !normal.ReclaimableStorage.Known || !normal.ProducerDispositions.Known {
		t.Fatalf("normal report indicators unknown: reclaim=%+v dispositions=%+v", normal.ReclaimableStorage, normal.ProducerDispositions)
	}
	for _, issue := range normal.Issues {
		if issue.Code == "health_scan_incomplete" {
			t.Fatalf("normal report marked incomplete: %+v", normal.Issues)
		}
	}
}

// TestHealthDoesNotLoadJobRecordsForDispositionAnchors pins the health path
// off full job-record loads: with the job index warm, disposition anchor
// verification uses the index projection instead of reading each (possibly
// huge) job record.
func TestHealthDoesNotLoadJobRecordsForDispositionAnchors(t *testing.T) {
	d := newHealthTestDaemon(t)
	const jobID = "job-health-anchor"
	cm := dispositionTestCommit(t, d, "out", defaultBranch, map[string]string{"r.txt": "complete"}, jobID)
	mustSaveDisposition(t, d, dispositionLifecycleRecord(t, "out", cm.ID, jobID, nil,
		disposition.CompletenessComplete, disposition.PubPublished, disposition.LifecycleFinished,
		"producer_complete", nil))
	writeDirectJob(t, d, jobRec{
		ID: jobID, Pipeline: "out", State: stateSuccess,
		Started: now(), Finished: now(), OutputCommit: cm.ID,
	})
	if err := d.jobIndex().Ensure(); err != nil {
		t.Fatalf("build job index: %v", err)
	}
	before := d.runtime().jobRecordLoads.Load()
	rep, err := d.healthReport(time.Now().UTC())
	if err != nil {
		t.Fatalf("healthReport: %v", err)
	}
	if got := d.runtime().jobRecordLoads.Load(); got != before {
		t.Fatalf("health loaded %d full job record(s), want 0", got-before)
	}
	diag := rep.ProducerDispositions
	if diag.Valid != 1 || diag.Conflict != 0 || diag.Missing != 0 {
		t.Fatalf("producer dispositions = %+v, want valid=1 conflict=0 missing=0", diag)
	}
}
