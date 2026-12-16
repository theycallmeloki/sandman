package retention

import (
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"sandman/internal/publication"
)

func TestDeliveryRetentionSafetyDryRunAndApply(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	old := now.Add(-72 * time.Hour).Format(time.RFC3339Nano)
	recent := now.Add(-time.Hour).Format(time.RFC3339Nano)
	store := publication.NewStore(filepath.Join(t.TempDir(), "deliveries"))

	seed := func(key string, rec publication.Record) {
		t.Helper()
		rec.Key = key
		rec.Repo = "r"
		rec.Branch = "master"
		rec.CommitID = "commit-" + key
		if err := store.Save(rec); err != nil {
			t.Fatalf("seed %s: %v", key, err)
		}
	}
	seed("old-delivered", publication.Record{State: publication.StateDelivered, FinishedAt: old})
	seed("old-suppressed", publication.Record{State: publication.StateSuppressed, FinishedAt: old})
	seed("old-delivered-subs-done", publication.Record{
		State: publication.StateDelivered, FinishedAt: old,
		Subscribers: map[string]publication.SubscriberOutcome{
			"p": {State: publication.SubscriberStateDelivered},
		},
	})
	seed("old-pending", publication.Record{State: publication.StatePending, CreatedAt: old})
	seed("old-delivering", publication.Record{State: publication.StateDelivering, CreatedAt: old})
	seed("old-empty-state", publication.Record{CreatedAt: old})
	seed("old-failed-subscriber", publication.Record{
		State: publication.StateDelivered, FinishedAt: old,
		Subscribers: map[string]publication.SubscriberOutcome{
			"p": {State: publication.SubscriberStateFailed, Attempts: 2},
		},
	})
	seed("old-pending-subscriber", publication.Record{
		State: publication.StateDelivered, FinishedAt: old,
		Subscribers: map[string]publication.SubscriberOutcome{
			"p": {State: publication.SubscriberStatePending},
		},
	})
	seed("recent-delivered", publication.Record{State: publication.StateDelivered, FinishedAt: recent})

	// Predicate coverage: pending/delivering/retryable records are protected;
	// only terminal records without retryable subscribers are eligible.
	for _, rec := range store.All() {
		switch rec.Key {
		case "old-delivered", "old-suppressed", "old-delivered-subs-done", "recent-delivered":
			if !DeliveryCompactionEligible(rec) || DeliveryCompactionProtected(rec) {
				t.Fatalf("eligible record %s classified wrong", rec.Key)
			}
		default:
			if DeliveryCompactionEligible(rec) || !DeliveryCompactionProtected(rec) {
				t.Fatalf("protected record %s classified wrong", rec.Key)
			}
		}
	}
	if !DeliveryRetryable(publication.Record{Subscribers: map[string]publication.SubscriberOutcome{
		"p": {State: publication.SubscriberStateFailed},
	}}) {
		t.Fatal("failed subscriber not reported retryable")
	}

	cat, err := PlanDeliveries(store, now, 24*time.Hour)
	if err != nil {
		t.Fatalf("PlanDeliveries: %v", err)
	}
	if cat.Name != "terminal_deliveries" || cat.Remove != 3 || cat.Protected != 5 || cat.Retained != 1 {
		t.Fatalf("delivery plan = %+v, want remove 3 protected 5 retained 1", cat)
	}
	if cat.RemoveBytes <= 0 {
		t.Fatalf("delivery plan bytes = %d, want >0", cat.RemoveBytes)
	}
	for _, key := range []string{"old-delivered", "old-suppressed", "old-delivered-subs-done"} {
		if !fileExists(store.Path(key)) {
			t.Fatalf("dry-run removed live record %s", key)
		}
	}

	if _, err := CompactDeliveries(store, time.Time{}); err == nil {
		t.Fatal("zero cutoff returned nil")
	}
	rep, err := CompactDeliveries(store, now.Add(-24*time.Hour))
	if err != nil {
		t.Fatalf("CompactDeliveries: %v", err)
	}
	if rep.Compacted != 3 {
		t.Fatalf("compacted = %d, want 3", rep.Compacted)
	}
	for _, key := range []string{"old-delivered", "old-suppressed", "old-delivered-subs-done"} {
		if fileExists(store.Path(key)) {
			t.Fatalf("compacted record %s still has live file", key)
		}
		if rec, ok := store.Load(key); !ok || rec.Key != key {
			t.Fatalf("compacted tombstone %s not loadable", key)
		}
	}
	for _, key := range []string{"old-pending", "old-delivering", "old-empty-state", "old-failed-subscriber", "old-pending-subscriber", "recent-delivered"} {
		if !fileExists(store.Path(key)) {
			t.Fatalf("protected record %s lost live file", key)
		}
	}
	if rec, ok := store.Load("old-failed-subscriber"); !ok || rec.Subscribers["p"].State != publication.SubscriberStateFailed {
		t.Fatalf("retryable subscriber lost: %+v ok=%v", rec, ok)
	}
	disabled, err := PlanDeliveries(store, now, 0)
	if err != nil {
		t.Fatal(err)
	}
	if disabled.Detail != "delivery retention disabled" {
		t.Fatalf("disabled delivery plan = %+v", disabled)
	}
}

type errDeliveryStore struct {
	err error
}

func (e errDeliveryStore) All() []publication.Record { return nil }
func (e errDeliveryStore) Path(key string) string    { return key }
func (e errDeliveryStore) CompactTerminal(time.Time) (publication.CompactionReport, error) {
	return publication.CompactionReport{}, e.err
}

func TestCompactDeliveriesPropagatesPersistenceError(t *testing.T) {
	sentinel := errors.New("journal write failed")
	_, err := CompactDeliveries(errDeliveryStore{err: sentinel}, time.Now())
	if !errors.Is(err, sentinel) {
		t.Fatalf("CompactDeliveries error = %v, want sentinel", err)
	}
}

func testSHA(c byte) string { return strings.Repeat(string(c), 64) }

func writeObject(t *testing.T, stateDir, sha string, size int) string {
	t.Helper()
	p := filepath.Join(stateDir, "repos", ".objects", sha[:2], sha[2:])
	writeTestFile(t, p, []byte(strings.Repeat("x", size)), time.Time{})
	return p
}

func TestReferencesSafetyAndDeterministicPlans(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	oldCreated := now.Add(-48 * time.Hour).Format(time.RFC3339Nano)
	recentCreated := now.Add(-time.Hour).Format(time.RFC3339Nano)

	shaHead := testSHA('a')
	shaParent := testSHA('b')
	shaOpen := testSHA('c')
	shaOpenRecent := testSHA('d')
	shaJournal := testSHA('e')
	shaSpec := testSHA('f')
	shaDelivery := testSHA('g')
	shaTrigger := testSHA('h')
	shaTag := testSHA('i')
	shaFree := testSHA('1')

	input := ReferencesInput{
		Commits: []CommitRef{
			{ID: "cHead", Repo: "r", ParentID: "cParent", Finished: true, SHAs: []string{shaHead}},
			{ID: "cParent", Repo: "r", Finished: true, SHAs: []string{shaParent}},
			{ID: "cOpen", Repo: "r", Finished: false, CreatedAt: oldCreated, SHAs: []string{shaOpen}},
			{ID: "cOpenRecent", Repo: "r", Finished: false, CreatedAt: recentCreated, SHAs: []string{shaOpenRecent}},
			{ID: "cJournal", Repo: "r", Finished: true, SHAs: []string{shaJournal}},
			{ID: "cSpec", Repo: "spec", Finished: true, SHAs: []string{shaSpec}},
			{ID: "cDelivery", Repo: "r", Finished: true, SHAs: []string{shaDelivery}},
			{ID: "cTrigger", Repo: "r", Finished: true, Description: "trigger:td-1", SHAs: []string{shaTrigger}},
		},
		BranchHeads: []BranchHead{{Repo: "r", Head: "cHead"}},
		Tags:        []string{shaTag},
		Journals: []JournalRef{
			{CommitID: "cJournal", Repo: "r", Pipelines: []string{"p"}},
			{SpecCommits: []string{"cSpec"}},
		},
		Pipelines: []PipelineRef{{Name: "p", SpecCommit: "cSpec"}},
		PendingDeliveries: []DeliveryRef{
			{Repo: "r", CommitID: "cDelivery"},
			{Repo: "r", Description: "trigger:td-1"},
		},
	}
	stateDir := t.TempDir()
	objectSizes := map[string]int64{}
	for _, sha := range []string{shaHead, shaParent, shaOpen, shaOpenRecent, shaJournal, shaSpec, shaDelivery, shaTrigger, shaTag, shaFree} {
		size := 10
		if sha == shaFree {
			size = 33
		}
		writeObject(t, stateDir, sha, size)
		objectSizes[sha] = int64(size)
	}

	refs := BuildReferences(input)
	for _, sha := range []string{shaHead, shaParent, shaOpen, shaOpenRecent, shaJournal, shaSpec, shaDelivery, shaTrigger} {
		if !refs.Referenced(sha) {
			t.Fatalf("sha %c not referenced", sha[0])
		}
	}
	if !refs.Referenced(shaTag) {
		t.Fatal("tag root did not protect its blob")
	}
	if refs.Referenced(shaFree) {
		t.Fatal("unreferenced blob reported referenced")
	}
	reach := refs.Reachability(objectSizes)
	if reach.BranchHeads.Roots != 1 || reach.BranchHeads.ProtectedObjects != 2 {
		t.Fatalf("branch head reachability = %+v, want ancestry of 2 blobs", reach.BranchHeads)
	}
	if reach.OpenCommits.Roots != 2 || reach.OpenCommits.ProtectedObjects != 2 {
		t.Fatalf("open commit reachability = %+v", reach.OpenCommits)
	}
	if reach.RecoveryJournals.Roots != 2 || reach.RecoveryJournals.ProtectedObjects != 2 {
		t.Fatalf("journal reachability = %+v", reach.RecoveryJournals)
	}
	if reach.PendingDeliveries.Roots != 2 || reach.PendingDeliveries.ProtectedObjects != 2 {
		t.Fatalf("pending delivery reachability = %+v", reach.PendingDeliveries)
	}
	if reach.CommitRecords.Roots != 8 || reach.CommitRecords.ProtectedObjects != 8 {
		t.Fatalf("commit record reachability = %+v", reach.CommitRecords)
	}
	if reach.Tags.Roots != 1 || reach.Tags.ProtectedObjects != 1 {
		t.Fatalf("tag reachability = %+v", reach.Tags)
	}

	// Deterministic: identical inputs produce identical reference sets.
	refs2 := BuildReferences(input)
	if !reflect.DeepEqual(refs.Reachability(objectSizes), refs2.Reachability(objectSizes)) {
		t.Fatal("references reachability not deterministic")
	}
	if CountStaleOpenCommits(input.Commits, now, DefaultStaleOpenCommitAge) != 1 {
		t.Fatal("stale open commit count != 1")
	}

	cat := PlanUnreferencedBlobs(stateDir, input, now)
	if cat.Name != "unreferenced_blobs" || cat.Remove != 1 || cat.RemoveBytes != 33 {
		t.Fatalf("unreferenced blob category = %+v, want 1 object/33 bytes", cat)
	}
	if !strings.Contains(cat.Detail, "1 stale open commit(s)") {
		t.Fatalf("stale open detail = %q", cat.Detail)
	}
	reclaim := ReclaimableBlobs(stateDir, refs)
	if !reclaim.Known || reclaim.Objects != 1 || reclaim.Bytes != 33 {
		t.Fatalf("reclaimable = %+v", reclaim)
	}

	// Existing object + tag root: tag blob is excluded.
	tagState := t.TempDir()
	writeObject(t, tagState, shaTag, 7)
	writeObject(t, tagState, shaFree, 9)
	cat2 := PlanUnreferencedBlobs(tagState, ReferencesInput{Tags: []string{shaTag}}, now)
	if cat2.Remove != 1 || cat2.RemoveBytes != 9 {
		t.Fatalf("tag-protected category = %+v", cat2)
	}

	// Unreadable object store reports unknown, not zero.
	badState := t.TempDir()
	writeTestFile(t, filepath.Join(badState, "repos", ".objects"), []byte("not a dir"), time.Time{})
	if _, known := ScanObjects(badState); known {
		t.Fatal("ScanObjects reported known for unreadable object store")
	}
	unknown := PlanUnreferencedBlobs(badState, ReferencesInput{}, now)
	if unknown.Detail != "object store unknown" || unknown.Remove != 0 {
		t.Fatalf("unknown blob category = %+v", unknown)
	}
}
