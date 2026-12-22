package retention

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"sandman/client"
)

func TestDispositionReferencesProtectCommitsAndReportReachability(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	stateDir := t.TempDir()
	outSHA := testSHA('a')
	inSHA := testSHA('b')
	freeSHA := testSHA('c')
	outBlob := writeObject(t, stateDir, outSHA, 10)
	inBlob := writeObject(t, stateDir, inSHA, 11)
	freeBlob := writeObject(t, stateDir, freeSHA, 12)

	refs := ReferencesInput{
		Commits: []CommitRef{
			{ID: "c-out", Repo: "out", Finished: true, SHAs: []string{outSHA}},
			{ID: "c-in", Repo: "src", Finished: true, SHAs: []string{inSHA}},
		},
		Dispositions: []DispositionRef{{
			Repo:         "out",
			OutputCommit: "c-out",
			InputCommits: []string{"c-in"},
			Bindings:     []DispositionBindingRef{{Repo: "src", Commit: "c-in"}},
		}},
	}
	set := BuildReferences(refs)
	if !set.Referenced(outSHA) || !set.Referenced(inSHA) || set.Referenced(freeSHA) {
		t.Fatalf("reference set out=%t in=%t free=%t", set.Referenced(outSHA), set.Referenced(inSHA), set.Referenced(freeSHA))
	}
	plan, err := PlanGC(GCInput{
		StateDir:      stateDir,
		Now:           now,
		References:    refs,
		JobIndexKnown: true,
		Jobs:          nil,
	})
	if err != nil {
		t.Fatalf("PlanGC: %v", err)
	}
	if !plan.ReclaimableKnown || len(plan.BlobCandidates) != 1 || plan.BlobCandidates[0].SHA != freeSHA {
		t.Fatalf("blob candidates = %+v known=%t", plan.BlobCandidates, plan.ReclaimableKnown)
	}
	if plan.Reachability.ProducerDispositions.Roots != 1 ||
		plan.Reachability.ProducerDispositions.ProtectedObjects != 2 ||
		plan.Reachability.ProducerDispositions.ProtectedBytes != 21 {
		t.Fatalf("producer disposition reachability = %+v", plan.Reachability.ProducerDispositions)
	}
	removed, err := CollectGarbage(stateDir, set)
	if err != nil || removed != 1 {
		t.Fatalf("CollectGarbage = (%d, %v), want (1, nil)", removed, err)
	}
	if !fileExists(outBlob) || !fileExists(inBlob) || fileExists(freeBlob) {
		t.Fatalf("collect result out=%t in=%t free=%t", fileExists(outBlob), fileExists(inBlob), fileExists(freeBlob))
	}
}

func TestUnreadableDispositionDefersBlobGCAndReports(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	stateDir := t.TempDir()
	shaFree := testSHA('d')
	freeBlob := writeObject(t, stateDir, shaFree, 21)

	refs := ReferencesInput{DispositionUnavailable: 2}
	plan, err := PlanGC(GCInput{
		StateDir:      stateDir,
		Now:           now,
		References:    refs,
		JobIndexKnown: true,
	})
	if err != nil {
		t.Fatalf("PlanGC: %v", err)
	}
	if plan.ReclaimableKnown {
		t.Fatal("plan claims reclaimable blob reachability despite unreadable disposition evidence")
	}
	if len(plan.BlobCandidates) != 0 {
		t.Fatalf("blob candidates listed with unreadable disposition: %+v", plan.BlobCandidates)
	}
	if !notesContain(plan.Notes, "disposition record(s) unreadable") {
		t.Fatalf("missing unreadable disposition note: %+v", plan.Notes)
	}
	cat := PlanUnreferencedBlobs(stateDir, refs, now)
	if cat.Remove != 0 || cat.RemoveBytes != 0 || !strings.Contains(cat.Detail, "deferred") {
		t.Fatalf("unreferenced blobs category = %+v", cat)
	}
	engine := &Engine{
		StateDir:   stateDir,
		References: func() (ReferencesInput, error) { return refs, nil },
	}
	res, err := engine.Apply(true, now)
	if err != nil {
		t.Fatalf("Apply returned error instead of result: %v", err)
	}
	if res.Applied || !strings.Contains(strings.Join(res.Errors, " "), "refusing blob GC") {
		t.Fatalf("apply result = %+v", res)
	}
	if !fileExists(freeBlob) {
		t.Fatal("GC deleted a blob while disposition evidence was unreadable")
	}
}

func TestRetentionPruningPreservesDispositionAndRejectsNonScratchDirs(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	old := now.Add(-72 * time.Hour).Format(time.RFC3339Nano)
	stateDir := t.TempDir()
	jobs := newFakeJobs(client.Job{ID: "job1", Pipeline: "p", State: "success", Finished: old})
	writeJobFixture(t, stateDir, jobs.jobs[0], time.Time{})
	writeLogFixture(t, stateDir, "job1", "", `{"line":"old"}`+"\n", now.Add(-72*time.Hour))

	dispDir := filepath.Join(stateDir, "dispositions", "0123456789abcdef")
	if err := os.MkdirAll(dispDir, 0o755); err != nil {
		t.Fatal(err)
	}
	dispPath := filepath.Join(dispDir, "job-job1.json")
	dispData := []byte(`{"sealed":true}`)
	if err := os.WriteFile(dispPath, dispData, 0o644); err != nil {
		t.Fatal(err)
	}

	if _, _, err := PruneJobDirs(stateDir, jobs, now, 24*time.Hour, false, []string{"dispositions"}, 0, "", nil); err == nil {
		t.Fatal("scratch retention accepted the dispositions root")
	}
	if _, _, err := PruneJobDirs(stateDir, jobs, now, 24*time.Hour, false, []string{"../dispositions"}, 0, "", nil); err == nil {
		t.Fatal("scratch retention accepted a traversal path")
	}
	if raw, err := os.ReadFile(dispPath); err != nil || string(raw) != string(dispData) {
		t.Fatalf("invalid retention request altered disposition: %q, %v", raw, err)
	}

	if n, _, err := PruneJobDirs(stateDir, jobs, now, 24*time.Hour, false, ScratchDirs(), 0, "", nil); err != nil || n != 1 {
		t.Fatalf("scratch prune = (%d, %v), want (1, nil)", n, err)
	}
	if fileExists(filepath.Join(stateDir, "jobs", "job1", "out")) {
		t.Fatal("scratch prune left old out tree")
	}
	if !fileExists(filepath.Join(stateDir, "jobs", "job1", "job.json")) {
		t.Fatal("scratch prune removed job.json")
	}
	if raw, err := os.ReadFile(dispPath); err != nil || string(raw) != string(dispData) {
		t.Fatalf("scratch prune altered disposition: %q, %v", raw, err)
	}

	if n, _, err := PruneLogs(stateDir, jobs, now, 24*time.Hour, false, 0, ""); err != nil || n != 1 {
		t.Fatalf("log prune = (%d, %v), want (1, nil)", n, err)
	}
	if fileExists(filepath.Join(stateDir, "logs", "job1.jsonl")) {
		t.Fatal("log prune left old log")
	}
	if raw, err := os.ReadFile(dispPath); err != nil || string(raw) != string(dispData) {
		t.Fatalf("log prune altered disposition: %q, %v", raw, err)
	}
}
