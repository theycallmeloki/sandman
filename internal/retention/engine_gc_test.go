package retention

import (
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"sandman/client"
	"sandman/internal/publication"
)

func TestPlanGCDeterministicAndSafety(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	old := now.Add(-48 * time.Hour).Format(time.RFC3339Nano)
	recent := now.Add(-time.Hour).Format(time.RFC3339Nano)
	stateDir := t.TempDir()

	shaRef := testSHA('a')
	shaTag := testSHA('b')
	shaFree1 := testSHA('1')
	shaFree2 := testSHA('2')
	writeObject(t, stateDir, shaRef, 11)
	writeObject(t, stateDir, shaTag, 12)
	free1 := writeObject(t, stateDir, shaFree1, 13)
	free2 := writeObject(t, stateDir, shaFree2, 14)

	jobs := []client.Job{
		{ID: "j-run", Pipeline: "p", State: "running", Finished: old},
		{ID: "j-live", Pipeline: "p", State: "success", Finished: old},
		{ID: "j-recent", Pipeline: "p", State: "success", Finished: recent},
		{ID: "j-old", Pipeline: "p", State: "success", Finished: old},
	}
	for _, j := range jobs {
		writeJobFixture(t, stateDir, j, time.Time{})
	}
	writeTestFile(t, filepath.Join(stateDir, "jobs", "j-old", "out", "f"), []byte("12345"), time.Time{})
	writeTestFile(t, filepath.Join(stateDir, "jobs", "j-old", "in", "f"), []byte("123"), time.Time{})
	live := map[string]bool{"j-live": true}
	refs := ReferencesInput{
		Commits:     []CommitRef{{ID: "cHead", Repo: "r", Finished: true, SHAs: []string{shaRef}}},
		BranchHeads: []BranchHead{{Repo: "r", Head: "cHead"}},
		Tags:        []string{shaTag},
	}
	in := GCInput{
		StateDir:      stateDir,
		Now:           now,
		Policy:        Policy{JobScratch: 24 * time.Hour, JobViews: 6 * time.Hour},
		Jobs:          jobs,
		JobIndexKnown: true,
		Live:          func(id string) bool { return live[id] },
		ActiveJobs:    1,
		References:    refs,
	}
	plan1, err := PlanGC(in)
	if err != nil {
		t.Fatalf("PlanGC: %v", err)
	}
	plan2, err := PlanGC(in)
	if err != nil {
		t.Fatalf("PlanGC second: %v", err)
	}
	if !reflect.DeepEqual(plan1, plan2) {
		t.Fatalf("PlanGC not deterministic:\n%#v\n%#v", plan1, plan2)
	}
	if !plan1.DryRun || !plan1.ReclaimableKnown || plan1.GeneratedAt != now.Format(time.RFC3339Nano) {
		t.Fatalf("gc plan flags = %+v", plan1)
	}
	if len(plan1.BlobCandidates) != 2 ||
		plan1.BlobCandidates[0].SHA != shaFree1 || plan1.BlobCandidates[0].Bytes != 13 ||
		plan1.BlobCandidates[0].Reason != GCBlobCandidateReason ||
		plan1.BlobCandidates[1].SHA != shaFree2 || plan1.BlobCandidates[1].Bytes != 14 {
		t.Fatalf("blob candidates = %+v", plan1.BlobCandidates)
	}
	if len(plan1.ScratchCandidates) != 5 ||
		plan1.ScratchCandidates[0].JobID != "j-old" || plan1.ScratchCandidates[0].Category != "in" ||
		plan1.ScratchCandidates[0].Bytes != 7 || plan1.ScratchCandidates[1].Category != "out" ||
		plan1.ScratchCandidates[1].Bytes != 9 ||
		plan1.ScratchCandidates[2].Category != "view" || plan1.ScratchCandidates[3].Category != "datum" ||
		plan1.ScratchCandidates[4].Category != "tmp" {
		t.Fatalf("scratch candidates = %+v", plan1.ScratchCandidates)
	}
	if plan1.Reachability.BranchHeads.Roots != 1 || plan1.Reachability.BranchHeads.ProtectedObjects != 1 ||
		plan1.Reachability.Tags.Roots != 1 || plan1.Reachability.Tags.ProtectedObjects != 1 {
		t.Fatalf("reachability = %+v", plan1.Reachability)
	}
	if plan1.ActiveJobs != 1 || !notesContain(plan1.Notes, "deferred while active jobs exist") {
		t.Fatalf("active job note missing: %+v", plan1)
	}

	// Dry-run never deletes candidates.
	for _, p := range []string{free1, free2} {
		if !fileExists(p) {
			t.Fatalf("PlanGC deleted candidate %s", p)
		}
	}

	// Unknown job index omits scratch candidates with an explicit note.
	noIndex := in
	noIndex.JobIndexKnown = false
	noIndex.ActiveJobs = 0
	planNoIndex, err := PlanGC(noIndex)
	if err != nil {
		t.Fatal(err)
	}
	if len(planNoIndex.ScratchCandidates) != 0 || !notesContain(planNoIndex.Notes, "job index unavailable") {
		t.Fatalf("no-index plan = %+v", planNoIndex)
	}
	if planNoIndex.BlobCandidates == nil || planNoIndex.ScratchCandidates == nil {
		t.Fatal("GC plan arrays must be non-nil")
	}

	// Collection removes exactly unreferenced blobs.
	removed, err := CollectGarbage(stateDir, BuildReferences(refs))
	if err != nil || removed != 2 {
		t.Fatalf("CollectGarbage = (%d, %v), want (2, nil)", removed, err)
	}
	if fileExists(free1) || fileExists(free2) {
		t.Fatal("collect removed unreferenced blob failed")
	}
	if !fileExists(filepath.Join(stateDir, "repos", ".objects", shaRef[:2], shaRef[2:])) ||
		!fileExists(filepath.Join(stateDir, "repos", ".objects", shaTag[:2], shaTag[2:])) {
		t.Fatal("collect removed referenced blob")
	}
}

func notesContain(notes []string, substr string) bool {
	for _, n := range notes {
		if strings.Contains(n, substr) {
			return true
		}
	}
	return false
}

func TestEnginePlanDryRunApplyAndActiveJobGate(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	old := now.Add(-72 * time.Hour)
	oldStr := old.Format(time.RFC3339Nano)
	recentStr := now.Add(-time.Hour).Format(time.RFC3339Nano)
	stateDir := t.TempDir()

	jobs := newFakeJobs(
		client.Job{ID: "old-job", Pipeline: "p", State: "success", Finished: oldStr},
		client.Job{ID: "recent-job", Pipeline: "p", State: "success", Finished: recentStr},
	)
	writeJobFixture(t, stateDir, jobs.jobs[0], time.Time{})
	writeJobFixture(t, stateDir, jobs.jobs[1], time.Time{})

	writeLogFixture(t, stateDir, "old-job", "", "line\n", old)
	writeLogFixture(t, stateDir, "recent-job", "", "line\n", now.Add(-time.Minute))

	store := publication.NewStore(filepath.Join(t.TempDir(), "deliveries"))
	if err := store.Save(publication.Record{
		Key: "old-delivered", Repo: "r", Branch: "master", CommitID: "c1",
		State: publication.StateDelivered, FinishedAt: oldStr,
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.Save(publication.Record{
		Key: "pending", Repo: "r", Branch: "master", CommitID: "c2",
		State: publication.StatePending, CreatedAt: oldStr,
	}); err != nil {
		t.Fatal(err)
	}

	shaRef := testSHA('c')
	shaFree := testSHA('d')
	shaActiveFree := testSHA('e')
	refBlob := writeObject(t, stateDir, shaRef, 21)
	freeBlob := writeObject(t, stateDir, shaFree, 22)
	refs := ReferencesInput{
		Commits: []CommitRef{{ID: "c1", Repo: "r", Finished: true, SHAs: []string{shaRef}}},
	}
	active := 0
	logs := 0
	engine := &Engine{
		StateDir: stateDir,
		Policy: Policy{
			JobScratch: 24 * time.Hour,
			JobViews:   6 * time.Hour,
			Logs:       24 * time.Hour,
			Deliveries: 24 * time.Hour,
		},
		Jobs:              jobs,
		Deliveries:        store,
		ActiveJobs:        func() int { return active },
		PendingDeliveries: func() int { return 1 },
		References:        func() (ReferencesInput, error) { return refs, nil },
		Logf: func(format string, args ...any) {
			logs++
		},
	}

	plan, err := engine.Plan(now)
	if err != nil {
		t.Fatalf("Engine.Plan: %v", err)
	}
	if plan.ActiveJobs != 0 || plan.PendingDeliveries != 1 {
		t.Fatalf("plan safety counts = active %d pending %d", plan.ActiveJobs, plan.PendingDeliveries)
	}
	cats := map[string]client.RetentionCategory{}
	for _, c := range plan.Categories {
		cats[c.Name] = c
	}
	if cats["terminal_jobs_scratch"].Remove != 1 || cats["logs"].Remove != 1 ||
		cats["terminal_deliveries"].Remove != 1 || cats["unreferenced_blobs"].Remove != 1 {
		t.Fatalf("plan categories = %+v", plan.Categories)
	}
	if plan.TotalRemove != 4 || plan.TotalRemoveBytes <= 0 {
		t.Fatalf("plan totals = %d/%d", plan.TotalRemove, plan.TotalRemoveBytes)
	}
	if len(plan.Notes) == 0 || !notesContain(plan.Notes, "1 pending delivery record(s)") {
		t.Fatalf("pending note missing: %+v", plan.Notes)
	}

	// Plan is read-only.
	for _, p := range []string{
		filepath.Join(stateDir, "jobs", "old-job", "out", "x"),
		filepath.Join(stateDir, "logs", "old-job.jsonl"),
		store.Path("old-delivered"),
		refBlob,
		freeBlob,
	} {
		if !fileExists(p) {
			t.Fatalf("Plan mutated/removed %s", p)
		}
	}

	if _, err := engine.Apply(false, now); err == nil {
		t.Fatal("Apply without confirmation returned nil error")
	}
	if !fileExists(freeBlob) || !fileExists(store.Path("old-delivered")) {
		t.Fatal("unconfirmed Apply mutated state")
	}

	res, err := engine.Apply(true, now)
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if !res.Applied || len(res.Errors) != 0 || len(res.Skipped) != 0 {
		t.Fatalf("apply result = %+v", res)
	}
	if res.TotalRemoved != plan.TotalRemove || res.ReclaimedBytes != plan.TotalRemoveBytes {
		t.Fatalf("apply totals = %d/%d, want %d/%d", res.TotalRemoved, res.ReclaimedBytes, plan.TotalRemove, plan.TotalRemoveBytes)
	}
	if logs == 0 {
		t.Fatal("blob collection did not log")
	}
	if fileExists(filepath.Join(stateDir, "jobs", "old-job", "out")) {
		t.Fatal("apply kept old scratch")
	}
	if !fileExists(filepath.Join(stateDir, "jobs", "old-job", "job.json")) {
		t.Fatal("apply removed job.json")
	}
	if !fileExists(filepath.Join(stateDir, "jobs", "recent-job", "out")) {
		t.Fatal("apply removed recent scratch")
	}
	if fileExists(filepath.Join(stateDir, "logs", "old-job.jsonl")) {
		t.Fatal("apply kept old log")
	}
	if !fileExists(filepath.Join(stateDir, "logs", "recent-job.jsonl")) {
		t.Fatal("apply removed recent log")
	}
	if fileExists(store.Path("old-delivered")) {
		t.Fatal("apply did not compact old delivery")
	}
	if !fileExists(store.Path("pending")) {
		t.Fatal("apply removed pending delivery")
	}
	if fileExists(freeBlob) {
		t.Fatal("apply did not remove unreferenced blob")
	}
	if !fileExists(refBlob) {
		t.Fatal("apply removed referenced blob")
	}

	// Active jobs block blob GC while leaving other categories runnable.
	activeBlob := writeObject(t, stateDir, shaActiveFree, 23)
	active = 1
	activePlan, err := engine.Plan(now)
	if err != nil {
		t.Fatal(err)
	}
	if activePlan.ActiveJobs != 1 || !notesContain(activePlan.Notes, "active job(s)") {
		t.Fatalf("active plan = %+v", activePlan)
	}
	res2, err := engine.Apply(true, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(res2.Skipped) == 0 || !strings.Contains(strings.Join(res2.Skipped, " "), "unreferenced_blobs") {
		t.Fatalf("active job did not skip blob GC: %+v", res2.Skipped)
	}
	if !fileExists(activeBlob) {
		t.Fatal("active job allowed blob GC")
	}
}

func TestEngineErrorPropagation(t *testing.T) {
	sentinel := errors.New("boom")
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

	// Delivery persistence failure is reported in the apply result.
	engine := &Engine{
		StateDir:          t.TempDir(),
		Policy:            Policy{Deliveries: 24 * time.Hour},
		Deliveries:        errDeliveryStore{err: sentinel},
		PendingDeliveries: func() int { return 0 },
		References:        func() (ReferencesInput, error) { return ReferencesInput{}, nil },
	}
	res, err := engine.Apply(true, now)
	if err != nil {
		t.Fatalf("Apply returned error instead of result: %v", err)
	}
	if res.Applied || len(res.Errors) == 0 || !strings.Contains(strings.Join(res.Errors, " "), sentinel.Error()) {
		t.Fatalf("apply error result = %+v", res)
	}

	// Reference read failure propagates from plan.
	engineRef := &Engine{
		StateDir:   t.TempDir(),
		References: func() (ReferencesInput, error) { return ReferencesInput{}, sentinel },
	}
	if _, err := engineRef.Plan(now); err == nil || !errors.Is(err, sentinel) ||
		!strings.Contains(err.Error(), "retention plan: blobs") {
		t.Fatalf("reference error = %v", err)
	}

	// Job source preparation failure propagates from plan.
	jobs := newFakeJobs()
	jobs.prepareErr = sentinel
	engineJobs := &Engine{
		StateDir:   t.TempDir(),
		Policy:     Policy{JobScratch: time.Hour},
		Jobs:       jobs,
		References: func() (ReferencesInput, error) { return ReferencesInput{}, nil },
	}
	if _, err := engineJobs.Plan(now); err == nil || !errors.Is(err, sentinel) ||
		!strings.Contains(err.Error(), "retention plan: job scratch") {
		t.Fatalf("job prepare error = %v", err)
	}

	// Log lookup failure propagates from prune.
	jobs2 := newFakeJobs(client.Job{ID: "j", State: "success", Finished: now.Format(time.RFC3339Nano)})
	jobs2.lookupErr = sentinel
	stateDir := t.TempDir()
	writeLogFixture(t, stateDir, "j", "", "line\n", now.Add(-48*time.Hour))
	if _, _, err := PruneLogs(stateDir, jobs2, now, time.Hour, false, 0, ""); !errors.Is(err, sentinel) {
		t.Fatalf("log lookup error = %v", err)
	}
}
