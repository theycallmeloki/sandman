package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"sandman/internal/publication"
)

func writeStorageFixture(t *testing.T, path string, size int, mtime time.Time) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(strings.Repeat("x", size)), 0o644); err != nil {
		t.Fatal(err)
	}
	if !mtime.IsZero() {
		if err := os.Chtimes(path, mtime, mtime); err != nil {
			t.Fatal(err)
		}
	}
}

func TestStorageAccountingCategories(t *testing.T) {
	d := newHealthTestDaemon(t)
	now := time.Now().UTC()
	state := d.state
	writeStorageFixture(t, filepath.Join(state, "repos", "r", "commits", "c1.json"), 0, time.Time{})
	commit := `{"id":"c1","repo":"r","branch":"master","finished":true,"ops":[{"path":"a","sha":"deadbeef","size":100},{"path":"b","sha":"deadbeef","size":100}]}`
	if err := os.WriteFile(filepath.Join(state, "repos", "r", "commits", "c1.json"), []byte(commit), 0o644); err != nil {
		t.Fatal(err)
	}
	writeStorageFixture(t, filepath.Join(state, "repos", ".objects", "aa", "bb"), 150, time.Time{})
	writeStorageFixture(t, filepath.Join(state, "jobs", "j1", "out", "file"), 10, time.Time{})
	if err := os.MkdirAll(filepath.Join(state, "jobs", "j1"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(state, "jobs", "j1", "job.json"), []byte(`{"id":"j1"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	writeStorageFixture(t, filepath.Join(state, "logs", "j1.jsonl"), 7, time.Time{})
	writeStorageFixture(t, filepath.Join(state, "pipelines", "p.json"), 3, time.Time{})
	old := now.Add(-48 * time.Hour).Format(time.RFC3339Nano)
	if err := d.runtime().deliveryStore.Save(publication.Record{
		Key: "pending", Repo: "r", Branch: "master", CommitID: "c", State: publication.StatePending, CreatedAt: old,
	}); err != nil {
		t.Fatal(err)
	}

	rep, err := d.storageReport(now)
	if err != nil {
		t.Fatalf("storageReport: %v", err)
	}
	if rep.Repositories.Repos != 1 || rep.Repositories.LogicalBytes != 200 ||
		rep.Repositories.UniqueBlobBytes != 150 || rep.Repositories.DedupSavingsBytes != 50 ||
		rep.Repositories.Blobs != 1 {
		t.Fatalf("repository accounting = %+v", rep.Repositories)
	}
	if rep.JobScratchBytes != 10 || rep.LogsBytes != 7 || rep.MetadataBytes == 0 {
		t.Fatalf("state category bytes = scratch %d logs %d metadata %d", rep.JobScratchBytes, rep.LogsBytes, rep.MetadataBytes)
	}
	if rep.PendingDeliveries.Count != 1 || rep.PendingDeliveries.Bytes == 0 {
		t.Fatalf("pending deliveries = %+v", rep.PendingDeliveries)
	}
	if !rep.ReclaimableKnown || rep.ReclaimableObjects != 1 || rep.ReclaimableBytes != 150 {
		t.Fatalf("reclaimable = known=%v objects=%d bytes=%d", rep.ReclaimableKnown, rep.ReclaimableObjects, rep.ReclaimableBytes)
	}
	if !rep.Capacity.Known {
		t.Fatal("capacity should be known for a real temp directory")
	}
	b, err := json.Marshal(rep)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{`"repositories"`, `"jobScratchBytes"`, `"logsBytes"`, `"metadataBytes"`, `"pendingDeliveries"`, `"reclaimableBytes"`, `"capacity"`} {
		if !strings.Contains(string(b), key) {
			t.Errorf("storage JSON missing %s", key)
		}
	}
}

func TestRetentionPlanDryRunAndGatedApply(t *testing.T) {
	d := newHealthTestDaemon(t)
	now := time.Now().UTC()
	old := now.Add(-72 * time.Hour)
	d.configureLogs(func(c *logConfig) { c.Retention = 24 * time.Hour })
	t.Setenv("SANDMAN_DELIVERY_RETENTION", "24h")

	store := d.runtime().deliveryStore
	if err := store.Save(publication.Record{
		Key: "old-delivered", Repo: "r", Branch: "master", CommitID: "c1",
		State: publication.StateDelivered, FinishedAt: old.Format(time.RFC3339Nano),
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.Save(publication.Record{
		Key: "pending", Repo: "r", Branch: "master", CommitID: "c2",
		State: publication.StatePending, CreatedAt: old.Format(time.RFC3339Nano),
	}); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(d.state, "logs", "old-job.jsonl")
	writeStorageFixture(t, logPath, 9, old)
	blobPath := filepath.Join(d.state, "repos", ".objects", "cc", "dd")
	writeStorageFixture(t, blobPath, 33, old)

	before, err := os.ReadFile(store.Path("old-delivered"))
	if err != nil {
		t.Fatal(err)
	}
	plan, err := d.retentionPlan(now)
	if err != nil {
		t.Fatalf("retentionPlan: %v", err)
	}
	cats := map[string]int{}
	for _, c := range plan.Categories {
		cats[c.Name] = c.Remove
	}
	if cats["terminal_deliveries"] != 1 || cats["logs"] != 1 || cats["unreferenced_blobs"] != 1 {
		t.Fatalf("retention plan categories = %+v", plan.Categories)
	}
	if plan.TotalRemove < 3 || plan.TotalRemoveBytes < 42 {
		t.Fatalf("retention plan totals = %d/%d", plan.TotalRemove, plan.TotalRemoveBytes)
	}
	// Dry-run must not mutate any state.
	if _, err := os.Stat(store.Path("old-delivered")); err != nil {
		t.Fatalf("plan removed delivery: %v", err)
	}
	if _, err := os.Stat(logPath); err != nil {
		t.Fatalf("plan removed log: %v", err)
	}
	if _, err := os.Stat(blobPath); err != nil {
		t.Fatalf("plan removed blob: %v", err)
	}
	if after, _ := os.ReadFile(store.Path("old-delivered")); string(after) != string(before) {
		t.Fatal("plan changed delivery record bytes")
	}

	if _, err := d.applyRetention(false, now); err == nil {
		t.Fatal("applyRetention without confirmation returned nil")
	}
	res, err := d.applyRetention(true, now)
	if err != nil {
		t.Fatalf("applyRetention: %v", err)
	}
	if !res.Applied || len(res.Errors) > 0 {
		t.Fatalf("apply result = %+v", res)
	}
	if _, err := os.Stat(store.Path("old-delivered")); !os.IsNotExist(err) {
		t.Fatalf("applied retention did not compact old delivery (err=%v)", err)
	}
	if _, err := os.Stat(logPath); !os.IsNotExist(err) {
		t.Fatalf("applied retention did not remove log (err=%v)", err)
	}
	if _, err := os.Stat(blobPath); !os.IsNotExist(err) {
		t.Fatalf("applied retention did not reclaim blob (err=%v)", err)
	}
	if _, err := os.Stat(store.Path("pending")); err != nil {
		t.Fatalf("applied retention removed pending delivery: %v", err)
	}

	// Active jobs protect blob GC (and scratch/log retention paths).
	blob2 := filepath.Join(d.state, "repos", ".objects", "ee", "ff")
	writeStorageFixture(t, blob2, 44, old)
	d.jobsMu.Lock()
	d.running["active-job"] = &runningJob{pipeline: "p", cancelCh: make(chan struct{}), done: make(chan struct{})}
	d.jobsMu.Unlock()
	plan2, err := d.retentionPlan(now)
	if err != nil {
		t.Fatalf("retentionPlan with active job: %v", err)
	}
	if plan2.ActiveJobs != 1 {
		t.Fatalf("activeJobs = %d, want 1", plan2.ActiveJobs)
	}
	res2, err := d.applyRetention(true, now)
	if err != nil {
		t.Fatalf("apply with active job: %v", err)
	}
	if len(res2.Skipped) == 0 || !strings.Contains(strings.Join(res2.Skipped, " "), "unreferenced_blobs") {
		t.Fatalf("active job did not block blob GC: %+v", res2.Skipped)
	}
	if _, err := os.Stat(blob2); err != nil {
		t.Fatalf("active job allowed blob GC: %v", err)
	}
	d.jobsMu.Lock()
	delete(d.running, "active-job")
	d.jobsMu.Unlock()
}

func TestStorageAndRetentionAPI(t *testing.T) {
	d := newHealthTestDaemon(t)
	srv := httptest.NewServer(d.apiHandler())
	defer srv.Close()

	resp, err := http.Get(srv.URL + "/api/v1/storage")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET storage = %d", resp.StatusCode)
	}
	var report map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&report); err != nil {
		t.Fatalf("decode storage: %v", err)
	}
	if _, ok := report["repositories"]; !ok {
		t.Fatalf("storage response missing repositories: %v", report)
	}

	resp2, err := http.Get(srv.URL + "/api/v1/retention/plan")
	if err != nil {
		t.Fatal(err)
	}
	defer resp2.Body.Close()
	if resp2.StatusCode != http.StatusOK {
		t.Fatalf("GET retention plan = %d", resp2.StatusCode)
	}
	resp3, err := http.Post(srv.URL+"/api/v1/retention/apply", "application/json", strings.NewReader(`{"confirm":false}`))
	if err != nil {
		t.Fatal(err)
	}
	defer resp3.Body.Close()
	if resp3.StatusCode == http.StatusOK {
		t.Fatal("retention apply without confirmation succeeded")
	}
}
