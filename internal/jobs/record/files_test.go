package record

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"sandman/client"
)

func TestLegacyRecoveryAndListing(t *testing.T) {
	f := NewFiles(t.TempDir())
	dir := f.Dir("legacy")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	raw := []byte(`{"pipeline":"p","state":"running","inputCommits":["frozen"],"delivery":"event","transform":{"image":"image"},"datumResults":{"d":{"producerJobId":"prior","cacheDecision":{"reason":"reuse"}}}}`)
	if err := os.WriteFile(filepath.Join(dir, "job.json"), raw, 0o644); err != nil {
		t.Fatal(err)
	}
	jobs, err := f.Scan()
	if err != nil || jobs["legacy"].ID != "legacy" || jobs["legacy"].Transform != nil {
		t.Fatalf("scan %v %v", jobs, err)
	}
	listing, err := f.Listing("legacy", true)
	if err != nil || listing.Transform == nil || listing.Transform.Image != "image" {
		t.Fatalf("full listing %v %v", listing, err)
	}
	listing.InputCommits = []string{"other"}
	rec := f.RestartRecord(listing)
	if rec.ID != "legacy" || rec.Delivery != "event" || len(rec.InputCommits) != 1 || rec.InputCommits[0] != "frozen" {
		t.Fatalf("lost restart evidence %+v", rec)
	}
	rec.AssessmentDeferred = true
	rec.ManifestFromDurableOnly = true
	if err := f.Write(&rec); err != nil {
		t.Fatal(err)
	}
	saved, err := os.ReadFile(filepath.Join(dir, "job.json"))
	if err != nil || bytes.Contains(bytes.ToLower(saved), []byte("assessmentdeferred")) || bytes.Contains(bytes.ToLower(saved), []byte("manifestfromdurableonly")) {
		t.Fatalf("builder flags persisted: %s %v", saved, err)
	}
	loaded, err := f.Load("legacy")
	if err != nil {
		t.Fatal(err)
	}
	datum := loaded.DatumResults["d"]
	if datum.SourceJobID() != "prior" || datum.CacheDecision == nil || datum.CacheDecision.Reason != "reuse" {
		t.Fatalf("lost datum evidence %+v", datum)
	}
}

func TestRecoveryPreservesInvalidPlanEvidence(t *testing.T) {
	f := NewFiles(t.TempDir())
	dir := f.Dir("broken")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "job.json"), []byte(`{"id":"broken","executionPlanHash":"orphan"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Load("broken"); err == nil {
		t.Fatal("strict read accepted orphan plan hash")
	}
	rec := f.RestartRecord(client.Job{ID: "broken", Pipeline: "p"})
	if rec.ExecutionPlanHash != "orphan" || rec.Prepare() == nil {
		t.Fatal("recovery discarded or accepted invalid plan")
	}
	fallback := f.RestartRecord(client.Job{ID: "missing", Pipeline: "p", OutputCommit: "output"})
	if fallback.OutputCommit != "output" || fallback.ID != "missing" {
		t.Fatal("lost fallback evidence")
	}
}

func TestConcurrentWritesPublishCompleteRecords(t *testing.T) {
	f := NewFiles(t.TempDir())
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			name := fmt.Sprint(i)
			rec := Job{ID: "same", Pipeline: name, Reason: strings.Repeat(name, 4096)}
			for range 12 {
				if err := f.Write(&rec); err != nil {
					t.Error(err)
					return
				}
				got, err := f.Load(rec.ID)
				if err != nil {
					t.Error(err)
					return
				}
				if got.Reason != strings.Repeat(got.Pipeline, 4096) {
					t.Error("mixed writes")
					return
				}
			}
		})
	}
	wg.Wait()
	entries, err := os.ReadDir(f.Dir("same"))
	if err != nil || len(entries) != 1 || entries[0].Name() != "job.json" {
		t.Fatalf("unexpected files %v %v", entries, err)
	}
}

func TestFailedRenameCleansStagingFile(t *testing.T) {
	f := NewFiles(t.TempDir())
	target := filepath.Join(f.Dir("blocked"), "job.json")
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := f.Write(&Job{ID: "blocked"}); err == nil {
		t.Fatal("replaced a directory with a file")
	}
	entries, err := os.ReadDir(f.Dir("blocked"))
	if err != nil || len(entries) != 1 || !entries[0].IsDir() || entries[0].Name() != "job.json" {
		t.Fatalf("unexpected contents after failed rename %v %v", entries, err)
	}
}
