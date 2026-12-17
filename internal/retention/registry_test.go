package retention

import (
	"path/filepath"
	"testing"
	"time"

	"sandman/internal/publication"
	"sandman/internal/stateinventory"
)

// TestRetentionPlanAndGCPathsUseRegistry pins that every declared retention
// category is produced by the planner and that GC resolves the content store
// from the root declared eligible for unreferenced-blob collection.
func TestRetentionPlanAndGCPathsUseRegistry(t *testing.T) {
	if err := stateinventory.Validate(); err != nil {
		t.Fatalf("state registry: %v", err)
	}
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	stateDir := t.TempDir()
	engine := &Engine{
		StateDir: stateDir,
		Policy: Policy{
			JobScratch: 24 * time.Hour,
			JobViews:   6 * time.Hour,
			Logs:       24 * time.Hour,
			Deliveries: 24 * time.Hour,
		},
		Jobs:       newFakeJobs(),
		Deliveries: publication.NewStore(filepath.Join(t.TempDir(), "deliveries")),
		References: func() (ReferencesInput, error) { return ReferencesInput{}, nil },
	}
	plan, err := engine.Plan(now)
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	got := map[string]bool{}
	for _, c := range plan.Categories {
		got[c.Name] = true
	}
	for _, mode := range []stateinventory.RetentionMode{
		stateinventory.RetentionScratch,
		stateinventory.RetentionLogs,
		stateinventory.RetentionDeliveryCompaction,
		stateinventory.RetentionUnreferencedBlobs,
	} {
		policy, ok := stateinventory.RetentionPolicyFor(mode)
		if !ok {
			t.Fatalf("retention mode %q not declared", mode)
		}
		if !got[policy.Category] {
			t.Errorf("plan categories %v missing declared category %q for %s", got, policy.Category, mode)
		}
	}

	roots := stateinventory.GCEligibleRoots(stateinventory.GCEligibleUnreferencedBlobs)
	if len(roots) != 1 {
		t.Fatalf("blob GC eligible roots = %v", roots)
	}
	sha := testSHA('f')
	writeObject(t, stateDir, sha, 42)
	blobPath := filepath.Join(stateDir, roots[0], ".objects", sha[:2], sha[2:])
	if !fileExists(blobPath) {
		t.Fatalf("fixture blob missing at registry GC root path %s", blobPath)
	}
	planGC, err := PlanGC(GCInput{
		StateDir:      stateDir,
		Now:           now,
		Policy:        Policy{JobScratch: 24 * time.Hour, JobViews: 6 * time.Hour},
		JobIndexKnown: true,
		References:    ReferencesInput{},
	})
	if err != nil {
		t.Fatalf("PlanGC: %v", err)
	}
	if len(planGC.BlobCandidates) != 1 || planGC.BlobCandidates[0].SHA != sha {
		t.Fatalf("GC did not scan registry-eligible blob root: %+v", planGC.BlobCandidates)
	}
	removed, err := CollectGarbage(stateDir, BuildReferences(ReferencesInput{}))
	if err != nil || removed != 1 {
		t.Fatalf("CollectGarbage = (%d, %v), want (1, nil)", removed, err)
	}
	if fileExists(blobPath) {
		t.Fatal("GC left undeclared blob behind")
	}
}
