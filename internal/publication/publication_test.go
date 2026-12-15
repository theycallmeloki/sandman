package publication

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
)

func TestKeyIdentity(t *testing.T) {
	base := Key("repo", "master", "commit-1")
	if got := Key("repo", "master", "commit-1"); got != base {
		t.Fatalf("Key is not deterministic: %q != %q", got, base)
	}
	if base == "" || len(base) != 64 {
		t.Fatalf("Key = %q, want a hex sha256", base)
	}
	for _, other := range []string{
		Key("other", "master", "commit-1"),
		Key("repo", "dev", "commit-1"),
		Key("repo", "master", "commit-2"),
	} {
		if other == base {
			t.Fatalf("distinct identities collided on %q", base)
		}
	}
}

func TestRecordTransitionsAreIdempotent(t *testing.T) {
	rec := Record{Key: "k", State: StatePending}
	rec, changed := rec.Transition(StatePending, "t1")
	if changed || rec.State != StatePending {
		t.Fatalf("pending → pending changed the record: %+v, %t", rec, changed)
	}

	rec, changed = rec.Transition(StateDelivering, "t1")
	if !changed || rec.State != StateDelivering || rec.FinishedAt != "" {
		t.Fatalf("pending → delivering = %+v, %t", rec, changed)
	}
	if next, changed := rec.Transition(StatePending, "t2"); changed || next.State != StateDelivering {
		t.Fatalf("delivering was downgraded to pending: %+v, %t", next, changed)
	}
	if next, changed := rec.Transition(StateSuppressed, "t2"); changed || next.State != StateDelivering {
		t.Fatalf("delivering was downgraded to suppressed: %+v, %t", next, changed)
	}

	rec, changed = rec.Transition(StateDelivered, "t2")
	if !changed || rec.State != StateDelivered || rec.FinishedAt != "t2" {
		t.Fatalf("delivering → delivered = %+v, %t", rec, changed)
	}
	for _, state := range []string{StatePending, StateDelivering, StateSuppressed, StateDelivered} {
		next, changed := rec.Transition(state, "t3")
		if changed || !reflect.DeepEqual(next, rec) {
			t.Fatalf("delivered → %s was not a no-op: %+v, %t", state, next, changed)
		}
	}
}

func TestRecordPromoteBeginComplete(t *testing.T) {
	suppressed := Record{State: StateSuppressed, FinishedAt: "t1"}
	promoted := suppressed.Promoted()
	if promoted.State != StatePending || !promoted.Notify {
		t.Fatalf("Promoted(suppressed) = %+v", promoted)
	}
	if promoted.FinishedAt != "t1" {
		t.Fatalf("Promoted dropped the finish stamp: %+v", promoted)
	}

	zero := Record{}.Promoted()
	if zero.State != StatePending || !zero.Notify {
		t.Fatalf("Promoted(zero) = %+v", zero)
	}

	delivering := Record{State: StateDelivering, CreatedAt: "t0"}
	if got := delivering.Promoted(); got.State != StateDelivering || got.CreatedAt != "t0" {
		t.Fatalf("Promoted(delivering) = %+v", got)
	}

	delivered := Record{State: StateDelivered, Notify: true, FinishedAt: "t2"}
	if got := delivered.Promoted(); !reflect.DeepEqual(got, delivered) {
		t.Fatalf("Promoted(delivered) changed the record: %+v", got)
	}

	begun := Record{State: StatePending}.Begin("t1")
	if begun.State != StateDelivering || !begun.Notify || begun.CreatedAt != "t1" {
		t.Fatalf("Begin = %+v", begun)
	}
	kept := Record{State: StatePending, CreatedAt: "t0"}.Begin("t1")
	if kept.CreatedAt != "t0" {
		t.Fatalf("Begin replaced an existing CreatedAt: %+v", kept)
	}
	if got := delivered.Begin("t3"); !reflect.DeepEqual(got, delivered) {
		t.Fatalf("Begin(delivered) changed the record: %+v", got)
	}

	completed := begun.Complete("t2")
	if completed.State != StateDelivered || completed.FinishedAt != "t2" {
		t.Fatalf("Complete = %+v", completed)
	}
}

func TestStoreRoundTripAndFileNaming(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "deliveries")
	st := NewStore(dir)
	key := Key("repo", "master", "cm-1")
	if got, want := st.Path(key), filepath.Join(dir, key+".json"); got != want {
		t.Fatalf("Path(%q) = %q, want %q", key, got, want)
	}
	if _, ok := st.Load(key); ok {
		t.Fatal("an empty store returned a record")
	}
	if got := st.All(); len(got) != 0 {
		t.Fatalf("an empty store listed %v", got)
	}

	rec := Record{
		Key: key, CommitID: "cm-1", Repo: "repo", Branch: "master",
		Notify: true, State: StatePending, CreatedAt: "2026-01-02T03:04:05Z",
	}
	if err := st.Save(rec); err != nil {
		t.Fatalf("save: %v", err)
	}
	got, ok := st.Load(key)
	if !ok || !reflect.DeepEqual(got, rec) {
		t.Fatalf("load = %+v, %t; want %+v", got, ok, rec)
	}

	// The persisted JSON is the wire format: field names are pinned so a
	// refactor cannot silently change the on-disk contract.
	b, err := os.ReadFile(st.Path(key))
	if err != nil {
		t.Fatal(err)
	}
	var raw map[string]any
	if err := json.Unmarshal(b, &raw); err != nil {
		t.Fatalf("record is not valid JSON: %v", err)
	}
	for _, field := range []string{"key", "commitId", "repo", "branch", "notify", "state", "createdAt"} {
		if _, ok := raw[field]; !ok {
			t.Fatalf("persisted record lacks %q: %s", field, b)
		}
	}
	if _, ok := raw["finishedAt"]; ok {
		t.Fatalf("empty finishedAt was persisted: %s", b)
	}

	// A second save replaces the record atomically.
	rec.State = StateDelivered
	rec.FinishedAt = "2026-01-02T04:00:00Z"
	if err := st.Save(rec); err != nil {
		t.Fatalf("resave: %v", err)
	}
	got, ok = st.Load(key)
	if !ok || got.State != StateDelivered || got.FinishedAt != rec.FinishedAt {
		t.Fatalf("reload after replace = %+v, %t", got, ok)
	}

	// Other files (temporaries, directories) are not records.
	if err := os.WriteFile(filepath.Join(dir, "note.tmp"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "sub.json"), 0o755); err != nil {
		t.Fatal(err)
	}
	key2 := Key("repo", "master", "cm-2")
	if err := st.Save(Record{Key: key2, CommitID: "cm-2", Repo: "repo", Branch: "master", State: StatePending}); err != nil {
		t.Fatal(err)
	}
	all := st.All()
	if len(all) != 2 {
		t.Fatalf("All() listed %d records, want 2: %+v", len(all), all)
	}
	seen := map[string]bool{}
	for _, r := range all {
		seen[r.Key] = true
	}
	if !seen[key] || !seen[key2] {
		t.Fatalf("All() = %+v, want both keys", all)
	}

	// An unreadable/incomplete record is not listed or loaded.
	if err := os.WriteFile(st.Path("broken"), []byte("{"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, ok := st.Load("broken"); ok {
		t.Fatal("a corrupt record loaded")
	}
	if got := len(st.All()); got != 2 {
		t.Fatalf("All() counted a corrupt record: %d", got)
	}

	if err := st.Remove(key); err != nil {
		t.Fatalf("remove: %v", err)
	}
	if _, ok := st.Load(key); ok {
		t.Fatal("removed record still loads")
	}
	if err := st.Remove(key); err != nil {
		t.Fatalf("removing a missing record must be a no-op: %v", err)
	}
}

func TestSubscriberLedgerOutcomes(t *testing.T) {
	rec := Record{Key: "k", State: StateDelivering}
	if !rec.SubscribersResolved() {
		t.Fatal("an empty subscriber ledger should be resolved")
	}
	if !rec.EnsureSubscriber("a") {
		t.Fatal("EnsureSubscriber did not add a new subscriber")
	}
	if rec.EnsureSubscriber("a") {
		t.Fatal("EnsureSubscriber added a duplicate")
	}
	if out, ok := rec.Subscriber("a"); !ok || out.State != SubscriberStatePending {
		t.Fatalf("new subscriber = %+v, %t; want pending", out, ok)
	}
	if rec.SubscribersResolved() {
		t.Fatal("pending subscriber resolved")
	}

	rec.MarkSubscriberFailed("a", "disk full", "t1", "t2")
	out, _ := rec.Subscriber("a")
	if out.State != SubscriberStateFailed || out.Attempts != 1 || out.LastError != "disk full" ||
		out.UpdatedAt != "t1" || out.NextAttemptAt != "t2" {
		t.Fatalf("failed outcome = %+v", out)
	}
	rec.MarkSubscriberFailed("a", "still full", "t3", "t4")
	out, _ = rec.Subscriber("a")
	if out.Attempts != 2 || out.LastError != "still full" || out.NextAttemptAt != "t4" {
		t.Fatalf("second failed outcome = %+v", out)
	}

	rec.MarkSubscriberDelivered("a", "job-1", "t5")
	out, _ = rec.Subscriber("a")
	if out.State != SubscriberStateDelivered || out.JobID != "job-1" || out.Attempts != 3 ||
		out.LastError != "" || out.NextAttemptAt != "" {
		t.Fatalf("delivered outcome = %+v", out)
	}
	if !rec.SubscriberResolved("a") || !rec.SubscribersResolved() {
		t.Fatal("delivered subscriber did not resolve the ledger")
	}
	// A repeated delivered mark is idempotent and preserves the attempt count.
	rec.MarkSubscriberDelivered("a", "job-1", "t6")
	out, _ = rec.Subscriber("a")
	if out.Attempts != 3 || out.JobID != "job-1" || out.UpdatedAt != "t6" {
		t.Fatalf("repeated delivered mark = %+v", out)
	}

	rec.EnsureSubscriber("b")
	rec.MarkSubscriberSkipped("b", "service pipeline", "t7")
	out, _ = rec.Subscriber("b")
	if out.State != SubscriberStateSkipped || out.Reason != "service pipeline" || out.UpdatedAt != "t7" {
		t.Fatalf("skipped outcome = %+v", out)
	}
	if !rec.SubscriberResolved("b") || !rec.SubscribersResolved() {
		t.Fatal("skipped subscriber did not resolve the ledger")
	}
}

func TestStoreLoadsLegacyRecordAndPersistsSubscribers(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "deliveries")
	st := NewStore(dir)
	key := Key("repo", "master", "legacy-commit")
	// A record written before per-subscriber outcomes existed has no
	// subscribers field at all.
	legacy := `{"key":"` + key + `","commitId":"legacy-commit","repo":"repo","branch":"master","notify":true,"state":"delivering","createdAt":"2026-01-02T03:04:05Z"}`
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(st.Path(key), []byte(legacy), 0o644); err != nil {
		t.Fatal(err)
	}
	rec, ok := st.Load(key)
	if !ok {
		t.Fatal("legacy delivery record did not load")
	}
	if rec.Subscribers != nil {
		t.Fatalf("legacy record subscribers = %+v, want nil", rec.Subscribers)
	}
	if !rec.SubscribersResolved() {
		t.Fatal("legacy record with no ledger should be resolved")
	}

	rec.EnsureSubscriber("pipe-a")
	rec.MarkSubscriberFailed("pipe-a", "job dir unavailable", "t1", "t2")
	rec.EnsureSubscriber("pipe-b")
	rec.MarkSubscriberDelivered("pipe-b", "job-b", "t1")
	if err := st.Save(rec); err != nil {
		t.Fatalf("save ledged record: %v", err)
	}
	got, ok := st.Load(key)
	if !ok || !reflect.DeepEqual(got, rec) {
		t.Fatalf("reloaded = %+v, %t; want %+v", got, ok, rec)
	}
	b, err := os.ReadFile(st.Path(key))
	if err != nil {
		t.Fatal(err)
	}
	var raw map[string]any
	if err := json.Unmarshal(b, &raw); err != nil {
		t.Fatal(err)
	}
	if _, ok := raw["subscribers"]; !ok {
		t.Fatalf("ledger was not persisted: %s", b)
	}
	subs, ok := raw["subscribers"].(map[string]any)
	if !ok {
		t.Fatalf("subscribers field = %T, want object", raw["subscribers"])
	}
	a, ok := subs["pipe-a"].(map[string]any)
	if !ok {
		t.Fatalf("pipe-a outcome = %T, want object", subs["pipe-a"])
	}
	for _, field := range []string{"state", "attempts", "lastError", "updatedAt", "nextAttemptAt"} {
		if _, ok := a[field]; !ok {
			t.Fatalf("failed outcome lacks %q: %s", field, b)
		}
	}
	if got, _ := a["attempts"].(float64); got != 1 {
		t.Fatalf("attempts = %v, want 1", a["attempts"])
	}
}

func TestClaimSetSingleOwner(t *testing.T) {
	var set ClaimSet
	if set.Active() {
		t.Fatal("a zero claim set is active")
	}
	if !set.Claim("k") {
		t.Fatal("first claim was refused")
	}
	if set.Claim("k") {
		t.Fatal("a held claim was granted twice")
	}
	if !set.Active() {
		t.Fatal("Active() is false with a held claim")
	}
	set.Release("k")
	if !set.Claim("k") {
		t.Fatal("a released claim was not reclaimable")
	}
	set.Release("k")
	if set.Active() {
		t.Fatal("Active() is true after releasing the only claim")
	}
	set.Release("never-claimed")
}

func TestClaimSetConcurrent(t *testing.T) {
	var set ClaimSet
	const goroutines = 32
	const keys = 8

	var wg sync.WaitGroup
	wins := make([][]bool, goroutines)
	for i := range goroutines {
		wins[i] = make([]bool, keys)
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			for k := range keys {
				wins[i][k] = set.Claim(string(rune('a' + k)))
			}
		}(i)
	}
	wg.Wait()

	for k := range keys {
		n := 0
		for i := range goroutines {
			if wins[i][k] {
				n++
			}
		}
		if n != 1 {
			t.Fatalf("key %d was granted %d times, want exactly one", k, n)
		}
	}

	// Concurrent release/claim cycles never leave the set with more than one
	// owner per key.
	for i := range goroutines {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			for k := range keys {
				id := string(rune('a' + k))
				if wins[i][k] {
					set.Release(id)
				}
			}
		}(i)
	}
	wg.Wait()
	if set.Active() {
		t.Fatal("claims survived their owners' release")
	}
}
