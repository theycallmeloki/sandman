package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"sandman/client"
	jobindex "sandman/internal/jobs/index"
	"sandman/internal/publication"
)

func testObjectSHA(c byte) string {
	return strings.Repeat(string(c), 64)
}

func writeObjectFixture(t *testing.T, state, sha string, size int) string {
	t.Helper()
	p := filepath.Join(state, "repos", ".objects", sha[:2], sha[2:])
	writeStorageFixture(t, p, size, time.Time{})
	return p
}

func writeCommitFixture(t *testing.T, state, repo, id, body string) {
	t.Helper()
	p := filepath.Join(state, "repos", repo, "commits", id+".json")
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func sumAttrEntries(entries []client.StorageAttributionEntry) client.StorageAttributionTotals {
	var sum client.StorageAttributionTotals
	for _, e := range entries {
		sum.Commits += e.Commits
		sum.LogicalBytes += e.LogicalBytes
		sum.UniqueBlobBytes += e.UniqueBlobBytes
		sum.DedupSavingsBytes += e.DedupSavingsBytes
		sum.Blobs += e.Blobs
		sum.MetadataBytes += e.MetadataBytes
		sum.JobScratchBytes += e.JobScratchBytes
		sum.LogsBytes += e.LogsBytes
		sum.PendingDeliveries += e.PendingDeliveries
		sum.PendingDeliveryBytes += e.PendingDeliveryBytes
	}
	return sum
}

func assertBreakdownReconciles(t *testing.T, label string, b client.StorageAttributionBreakdown, report client.StorageReport) {
	t.Helper()
	sum := sumAttrEntries(b.Entries)
	reconciled := client.StorageAttributionTotals{
		Commits:              sum.Commits + b.Unattributed.Commits,
		LogicalBytes:         sum.LogicalBytes + b.Unattributed.LogicalBytes,
		UniqueBlobBytes:      sum.UniqueBlobBytes + b.Unattributed.UniqueBlobBytes,
		DedupSavingsBytes:    sum.DedupSavingsBytes + b.Unattributed.DedupSavingsBytes,
		Blobs:                sum.Blobs + b.Unattributed.Blobs,
		MetadataBytes:        sum.MetadataBytes + b.Unattributed.MetadataBytes,
		JobScratchBytes:      sum.JobScratchBytes + b.Unattributed.JobScratchBytes,
		LogsBytes:            sum.LogsBytes + b.Unattributed.LogsBytes,
		PendingDeliveries:    sum.PendingDeliveries + b.Unattributed.PendingDeliveries,
		PendingDeliveryBytes: sum.PendingDeliveryBytes + b.Unattributed.PendingDeliveryBytes,
	}
	if reconciled != b.Totals {
		t.Fatalf("%s entries+unattributed = %+v, totals = %+v", label, reconciled, b.Totals)
	}
	if b.Totals.LogicalBytes != report.Repositories.LogicalBytes ||
		b.Totals.UniqueBlobBytes != report.Repositories.UniqueBlobBytes ||
		b.Totals.DedupSavingsBytes != report.Repositories.DedupSavingsBytes ||
		b.Totals.Blobs != report.Repositories.Blobs ||
		b.Totals.MetadataBytes != report.MetadataBytes ||
		b.Totals.JobScratchBytes != report.JobScratchBytes ||
		b.Totals.LogsBytes != report.LogsBytes ||
		b.Totals.PendingDeliveries != report.PendingDeliveries.Count ||
		b.Totals.PendingDeliveryBytes != report.PendingDeliveries.Bytes {
		t.Fatalf("%s totals = %+v do not reconcile to report %+v", label, b.Totals, report)
	}
}

func TestStorageAttributionReconcilesAndAttributesOwners(t *testing.T) {
	d := newHealthTestDaemon(t)
	now := time.Now().UTC()
	state := d.state

	// Pipelines and their spec commits.
	writeStorageFixture(t, filepath.Join(state, "pipelines", "p1.json"), 0, time.Time{})
	pl := `{"pipeline":{"name":"p1"},"state":"running","version":1,"specCommit":"spec000000000001"}`
	if err := os.WriteFile(filepath.Join(state, "pipelines", "p1.json"), []byte(pl), 0o644); err != nil {
		t.Fatal(err)
	}

	shaA := testObjectSHA('a')
	shaB := testObjectSHA('b')
	shaC := testObjectSHA('c')
	shaSpec := testObjectSHA('d')
	writeObjectFixture(t, state, shaA, 100)
	writeObjectFixture(t, state, shaB, 50)
	writeObjectFixture(t, state, shaC, 30) // unreferenced
	writeObjectFixture(t, state, shaSpec, 20)

	writeCommitFixture(t, state, "p1", "c1",
		`{"id":"c1","repo":"p1","branch":"master","finished":true,"ops":[{"path":"a","sha":"`+shaA+`","size":100},{"path":"b","sha":"`+shaA+`","size":100}]}`)
	writeCommitFixture(t, state, "input", "c2",
		`{"id":"c2","repo":"input","branch":"master","finished":true,"ops":[{"path":"x","sha":"`+shaA+`","size":100},{"path":"y","sha":"`+shaB+`","size":50}]}`)
	writeCommitFixture(t, state, "spec", "spec000000000001",
		`{"id":"spec000000000001","repo":"spec","branch":"master","finished":true,"ops":[{"path":"spec.json","sha":"`+shaSpec+`","size":20}]}`)

	// Bounded job index for job metadata/scratch/log attribution.
	old := now.Add(-48 * time.Hour)
	if err := jobindex.WriteFile(d.jobIndex().Path(), map[string]client.Job{
		"j1": {ID: "j1", Pipeline: "p1", State: "success", Finished: old.Format(time.RFC3339Nano)},
	}); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(state, "jobs", "j1"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(state, "jobs", "j1", "job.json"), []byte(`{"id":"j1"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	writeStorageFixture(t, filepath.Join(state, "jobs", "j1", "out", "file"), 10, time.Time{})
	writeStorageFixture(t, filepath.Join(state, "logs", "j1.jsonl"), 7, time.Time{})

	// Pending commit delivery with a single subscriber pipeline.
	if err := d.runtime().deliveryStore.Save(publication.Record{
		Key: "pend1", Repo: "p1", Branch: "master", CommitID: "c1",
		State: publication.StatePending, CreatedAt: old.Format(time.RFC3339Nano),
		Subscribers: map[string]publication.SubscriberOutcome{
			"p1": {State: publication.SubscriberStatePending},
		},
	}); err != nil {
		t.Fatal(err)
	}

	rep, err := d.storageReport(now)
	if err != nil {
		t.Fatalf("storageReport: %v", err)
	}
	assertBreakdownReconciles(t, "byRepository", rep.Attribution.ByRepository, rep)
	assertBreakdownReconciles(t, "byPipeline", rep.Attribution.ByPipeline, rep)
	if rep.Attribution.ByRepository.Totals.LogicalBytes != 370 {
		t.Fatalf("logical bytes = %d, want 370", rep.Attribution.ByRepository.Totals.LogicalBytes)
	}
	if rep.Attribution.ByRepository.Totals.UniqueBlobBytes != 200 || rep.Attribution.ByRepository.Totals.Blobs != 4 {
		t.Fatalf("unique blob accounting = %+v", rep.Attribution.ByRepository.Totals)
	}
	if rep.Attribution.ByRepository.Totals.DedupSavingsBytes != 170 {
		t.Fatalf("dedup savings = %d, want 170", rep.Attribution.ByRepository.Totals.DedupSavingsBytes)
	}

	repoByName := map[string]client.StorageAttributionEntry{}
	for _, e := range rep.Attribution.ByRepository.Entries {
		repoByName[e.Name] = e
	}
	if e := repoByName["input"]; e.LogicalBytes != 150 || e.UniqueBlobBytes != 150 {
		t.Fatalf("input attribution = %+v", e)
	}
	if e := repoByName["p1"]; e.LogicalBytes != 200 || e.Pipeline != "p1" {
		t.Fatalf("p1 repo attribution = %+v", e)
	}
	if e := repoByName["spec"]; e.LogicalBytes != 20 || e.UniqueBlobBytes != 20 {
		t.Fatalf("spec attribution = %+v", e)
	}
	if rep.Attribution.ByRepository.Unattributed.UniqueBlobBytes != 30 {
		t.Fatalf("unattributed unique blob bytes = %+v", rep.Attribution.ByRepository.Unattributed)
	}

	pipeByName := map[string]client.StorageAttributionEntry{}
	for _, e := range rep.Attribution.ByPipeline.Entries {
		pipeByName[e.Name] = e
	}
	p1 := pipeByName["p1"]
	if p1.LogicalBytes != 220 || p1.UniqueBlobBytes != 120 || p1.JobScratchBytes != 10 ||
		p1.LogsBytes != 7 || p1.PendingDeliveries != 1 || p1.PendingDeliveryBytes == 0 || p1.MetadataBytes == 0 {
		t.Fatalf("p1 pipeline attribution = %+v", p1)
	}
	if len(p1.Repositories) != 2 || p1.Repositories[0] != "p1" || p1.Repositories[1] != "spec" {
		t.Fatalf("p1 repositories = %+v", p1.Repositories)
	}
	if rep.Attribution.ByPipeline.Unattributed.LogicalBytes != 150 {
		t.Fatalf("pipeline unattributed = %+v", rep.Attribution.ByPipeline.Unattributed)
	}

	// The report must stay side-effect-free and not scan job history.
	if got := d.runtime().jobHistoryListings.Load(); got != 0 {
		t.Fatalf("storage report scanned job history (%d listings)", got)
	}
	b, err := json.Marshal(rep)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{`"attribution"`, `"byRepository"`, `"byPipeline"`, `"entries"`, `"unattributed"`, `"totals"`, `"dedupSavingsBytes"`, `"pendingDeliveryBytes"`} {
		if !strings.Contains(string(b), key) {
			t.Errorf("storage attribution JSON missing %s", key)
		}
	}
	if strings.Contains(string(b), state) {
		t.Fatal("storage report leaked a host state path")
	}
	// Stable field shape: arrays must not be null.
	var decoded map[string]any
	if err := json.Unmarshal(b, &decoded); err != nil {
		t.Fatal(err)
	}
	attr := decoded["attribution"].(map[string]any)
	for _, dim := range []string{"byRepository", "byPipeline"} {
		bd := attr[dim].(map[string]any)
		if _, ok := bd["entries"].([]any); !ok {
			t.Fatalf("%s entries is not a JSON array: %T", dim, bd["entries"])
		}
	}
}

func TestStorageAttributionEmptyStateShapes(t *testing.T) {
	d := newHealthTestDaemon(t)
	rep, err := d.storageReport(time.Now().UTC())
	if err != nil {
		t.Fatalf("storageReport: %v", err)
	}
	for _, b := range []client.StorageAttributionBreakdown{rep.Attribution.ByRepository, rep.Attribution.ByPipeline} {
		if b.Entries == nil || len(b.Entries) != 0 {
			t.Fatalf("entries = %#v, want empty non-nil slice", b.Entries)
		}
	}
	var want client.StorageAttributionTotals
	if !reflect.DeepEqual(rep.Attribution.ByRepository.Totals, want) {
		t.Fatalf("empty totals = %+v", rep.Attribution.ByRepository.Totals)
	}
}
