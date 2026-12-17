package retention

import (
	"strings"
	"testing"
	"time"
)

func TestGCProtectsJobManifestAndDatumEvidence(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	stateDir := t.TempDir()
	shaCommit := testSHA('a')
	shaDatum := testSHA('b')
	shaFree := testSHA('f')
	commitBlob := writeObject(t, stateDir, shaCommit, 10)
	datumBlob := writeObject(t, stateDir, shaDatum, 11)
	freeBlob := writeObject(t, stateDir, shaFree, 12)

	refs := ReferencesInput{
		Commits: []CommitRef{{ID: "c1", Repo: "r", Finished: true, SHAs: []string{shaCommit}}},
		JobEvidence: []JobEvidenceRef{{
			JobID: "job-1",
			SHAs:  []string{shaDatum},
		}},
	}
	set := BuildReferences(refs)
	if !set.Referenced(shaCommit) || !set.Referenced(shaDatum) || set.Referenced(shaFree) {
		t.Fatalf("reference set = commit %t datum %t free %t", set.Referenced(shaCommit), set.Referenced(shaDatum), set.Referenced(shaFree))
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
	if !plan.ReclaimableKnown || len(plan.BlobCandidates) != 1 || plan.BlobCandidates[0].SHA != shaFree {
		t.Fatalf("blob candidates = %+v known=%t", plan.BlobCandidates, plan.ReclaimableKnown)
	}
	if plan.Reachability.JobEvidence.Roots != 1 || plan.Reachability.JobEvidence.ProtectedObjects != 1 ||
		plan.Reachability.JobEvidence.ProtectedBytes != 11 {
		t.Fatalf("job evidence reachability = %+v", plan.Reachability.JobEvidence)
	}
	removed, err := CollectGarbage(stateDir, set)
	if err != nil || removed != 1 {
		t.Fatalf("CollectGarbage = (%d, %v), want (1, nil)", removed, err)
	}
	if !fileExists(commitBlob) || !fileExists(datumBlob) || fileExists(freeBlob) {
		t.Fatalf("collect result commit=%t datum=%t free=%t", fileExists(commitBlob), fileExists(datumBlob), fileExists(freeBlob))
	}
}

func TestUnreadableJobEvidenceDefersBlobGCAndReports(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	stateDir := t.TempDir()
	shaFree := testSHA('c')
	freeBlob := writeObject(t, stateDir, shaFree, 21)

	refs := ReferencesInput{JobEvidenceUnavailable: 2}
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
		t.Fatal("plan claims reclaimable blob reachability despite unreadable job evidence")
	}
	if len(plan.BlobCandidates) != 0 {
		t.Fatalf("blob candidates listed with unreadable job evidence: %+v", plan.BlobCandidates)
	}
	if !notesContain(plan.Notes, "job record(s) unreadable") {
		t.Fatalf("missing unreadable job evidence note: %+v", plan.Notes)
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
		t.Fatal("GC deleted a blob while job evidence was unreadable")
	}
}
