package publication

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"testing"
	"time"
)

func mustSave(t *testing.T, st *Store, rec Record) {
	t.Helper()
	if err := st.Save(rec); err != nil {
		t.Fatalf("save %s (%s): %v", rec.Key, rec.State, err)
	}
}

func recordKeys(recs []Record) []string {
	out := make([]string, 0, len(recs))
	for _, r := range recs {
		out = append(out, r.Key)
	}
	return out
}

func TestUnresolvedIndexTracksActiveAndRebuilds(t *testing.T) {
	st := NewStore(filepath.Join(t.TempDir(), "deliveries"))
	pending := Record{Key: Key("r", "m", "p"), CommitID: "p", Repo: "r", Branch: "m", Notify: true, State: StatePending}
	delivering := Record{Key: Key("r", "m", "d"), CommitID: "d", Repo: "r", Branch: "m", Notify: true, State: StateDelivering}
	delivered := Record{Key: Key("r", "m", "done"), CommitID: "done", Repo: "r", Branch: "m", Notify: true, State: StateDelivered, FinishedAt: "2026-01-02T00:00:00Z"}
	suppressed := Record{Key: Key("r", "m", "sup"), CommitID: "sup", Repo: "r", Branch: "m", State: StateSuppressed, CreatedAt: "2026-01-02T00:00:00Z"}
	mustSave(t, st, pending)
	mustSave(t, st, delivering)
	mustSave(t, st, delivered)
	mustSave(t, st, suppressed)

	got := st.Unresolved()
	wantKeys := []string{pending.Key, delivering.Key}
	sort.Strings(wantKeys)
	if len(got) != 2 || got[0].Key != wantKeys[0] || got[1].Key != wantKeys[1] {
		t.Fatalf("Unresolved = %v, want %v", recordKeys(got), wantKeys)
	}
	if _, err := os.Stat(st.IndexPath()); err != nil {
		t.Fatalf("index was not written: %v", err)
	}

	// Missing index: rebuilt from authoritative records.
	if err := os.Remove(st.IndexPath()); err != nil {
		t.Fatal(err)
	}
	if got := st.Unresolved(); len(got) != 2 {
		t.Fatalf("Unresolved after index removal = %v, want 2 pending records", recordKeys(got))
	}

	// Corrupt index: rebuilt, and the rebuilt file is valid JSON.
	if err := os.WriteFile(st.IndexPath(), []byte("{not-json"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := st.Unresolved(); len(got) != 2 {
		t.Fatalf("Unresolved after corrupt index = %v, want 2 pending records", recordKeys(got))
	}
	raw, err := os.ReadFile(st.IndexPath())
	if err != nil {
		t.Fatal(err)
	}
	var idx unresolvedIndex
	if err := json.Unmarshal(raw, &idx); err != nil || idx.Version != indexVersion || len(idx.Keys) != 2 {
		t.Fatalf("rebuilt index = %s (err %v), want version %d with 2 keys", raw, err, indexVersion)
	}

	// Stale entries (missing record and terminal record) are pruned without
	// losing the live pending key.
	stale := unresolvedIndex{Version: indexVersion, Keys: []string{pending.Key, delivering.Key, Key("r", "m", "ghost"), delivered.Key}}
	b, err := json.Marshal(stale)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(st.IndexPath(), b, 0o644); err != nil {
		t.Fatal(err)
	}
	got = st.Unresolved()
	if len(got) != 2 || got[0].Key != wantKeys[0] || got[1].Key != wantKeys[1] {
		t.Fatalf("Unresolved with stale entries = %v, want %v", recordKeys(got), wantKeys)
	}
	raw, err = os.ReadFile(st.IndexPath())
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &idx); err != nil {
		t.Fatal(err)
	}
	if len(idx.Keys) != 2 || idx.Keys[0] != wantKeys[0] || idx.Keys[1] != wantKeys[1] {
		t.Fatalf("self-healed index keys = %v, want %v", idx.Keys, wantKeys)
	}

	// Terminal transitions remove the key; Remove clears both record and key.
	pending.State = StateDelivered
	pending.FinishedAt = "2026-01-03T00:00:00Z"
	mustSave(t, st, pending)
	if got := st.Unresolved(); len(got) != 1 || got[0].Key != delivering.Key {
		t.Fatalf("Unresolved after delivery = %v, want only %s", recordKeys(got), delivering.Key)
	}
	if err := st.Remove(delivering.Key); err != nil {
		t.Fatal(err)
	}
	if got := st.Unresolved(); len(got) != 0 {
		t.Fatalf("Unresolved after Remove = %v, want none", recordKeys(got))
	}

	// A committed legacy record with no index is found by rebuild.
	legacy := Record{Key: Key("r", "m", "legacy"), CommitID: "legacy", Repo: "r", Branch: "m", State: StatePending}
	lb, err := json.Marshal(legacy)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(st.Path(legacy.Key), lb, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(st.IndexPath()); err != nil {
		t.Fatal(err)
	}
	if got := st.Unresolved(); len(got) != 1 || got[0].Key != legacy.Key {
		t.Fatalf("Unresolved after legacy rebuild = %v, want %s", recordKeys(got), legacy.Key)
	}
}

func TestUnresolvedIndexParallelRebuildMixedRecords(t *testing.T) {
	st := NewStore(filepath.Join(t.TempDir(), "deliveries"))
	if err := os.MkdirAll(st.Dir, 0o755); err != nil {
		t.Fatal(err)
	}
	var want []string
	for i := range 260 {
		key := Key("r", "m", fmt.Sprintf("c%04d", i))
		var rec Record
		switch i % 7 {
		case 0, 1:
			rec = Record{Key: key, CommitID: key, Repo: "r", Branch: "m", State: StatePending}
			want = append(want, key)
		case 2:
			rec = Record{Key: key, CommitID: key, Repo: "r", Branch: "m", State: StateDelivering}
			want = append(want, key)
		case 3:
			rec = Record{Key: key, CommitID: key, Repo: "r", Branch: "m", State: StateDelivered, FinishedAt: "2026-01-02T00:00:00Z"}
		case 4:
			rec = Record{Key: key, CommitID: key, Repo: "r", Branch: "m", State: StateSuppressed}
		default:
			// Corrupt JSON records are skipped, matching the existing
			// single-record scan semantics.
			body := []byte(`{"key":`)
			if i%2 == 0 {
				body = []byte("{not-json")
			}
			if err := os.WriteFile(filepath.Join(st.Dir, key+".json"), body, 0o644); err != nil {
				t.Fatal(err)
			}
			continue
		}
		b, err := json.Marshal(rec)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(st.Dir, key+".json"), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(st.Dir, "not-a-record"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(st.Dir, "ignored.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	sort.Strings(want)

	got := st.Unresolved()
	var gotKeys []string
	for _, rec := range got {
		gotKeys = append(gotKeys, rec.Key)
	}
	if len(gotKeys) != len(want) {
		t.Fatalf("Unresolved = %d keys, want %d", len(gotKeys), len(want))
	}
	for i := range want {
		if gotKeys[i] != want[i] {
			t.Fatalf("Unresolved[%d] = %s, want %s", i, gotKeys[i], want[i])
		}
	}
	raw, err := os.ReadFile(st.IndexPath())
	if err != nil {
		t.Fatalf("rebuilt index missing: %v", err)
	}
	var idx unresolvedIndex
	if err := json.Unmarshal(raw, &idx); err != nil {
		t.Fatalf("rebuilt index invalid: %v", err)
	}
	if idx.Version != indexVersion || len(idx.Keys) != len(want) {
		t.Fatalf("rebuilt index = version %d keys %d, want %d/%d", idx.Version, len(idx.Keys), indexVersion, len(want))
	}
	if again := st.Unresolved(); len(again) != len(want) {
		t.Fatalf("second Unresolved = %d, want %d", len(again), len(want))
	}
}

func TestUnresolvedDropsPhantomIndexEntryAfterCrash(t *testing.T) {
	st := NewStore(filepath.Join(t.TempDir(), "deliveries"))
	key := Key("r", "m", "phantom")
	idx := unresolvedIndex{Version: indexVersion, Keys: []string{key}}
	b, err := json.Marshal(idx)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(st.Dir, indexDirName), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(st.IndexPath(), b, 0o644); err != nil {
		t.Fatal(err)
	}
	if got := st.Unresolved(); len(got) != 0 {
		t.Fatalf("Unresolved(phantom) = %v, want none", recordKeys(got))
	}
	raw, err := os.ReadFile(st.IndexPath())
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &idx); err != nil || len(idx.Keys) != 0 {
		t.Fatalf("phantom index was not pruned: %s (err %v)", raw, err)
	}
}

func TestCompactTerminalRetentionBoundaryAndCrashSafe(t *testing.T) {
	st := NewStore(filepath.Join(t.TempDir(), "deliveries"))
	cutoff := time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)
	oldDeliveredKey := Key("r", "m", "old-delivered")
	oldSuppressedKey := Key("r", "m", "old-suppressed")
	oldPendingKey := Key("r", "m", "old-pending")
	oldDeliveringKey := Key("r", "m", "old-delivering")
	newDeliveredKey := Key("r", "m", "new-delivered")
	boundaryDeliveredKey := Key("r", "m", "boundary-delivered")

	oldDelivered := Record{
		Key: oldDeliveredKey, CommitID: "old-delivered", Repo: "r", Branch: "m",
		Notify: true, State: StateDelivered,
		CreatedAt: "2026-01-01T00:00:00Z", FinishedAt: "2026-01-01T01:00:00Z",
		Subscribers: map[string]SubscriberOutcome{
			"pipe-a": {State: SubscriberStateDelivered, Attempts: 1, JobID: "job-a", UpdatedAt: "2026-01-01T01:00:00Z"},
		},
	}
	oldSuppressed := Record{
		Key: oldSuppressedKey, CommitID: "old-suppressed", Repo: "r", Branch: "m",
		State: StateSuppressed, CreatedAt: "2026-01-01T00:00:00Z", FinishedAt: "2026-01-01T02:00:00Z",
	}
	oldPending := Record{
		Key: oldPendingKey, CommitID: "old-pending", Repo: "r", Branch: "m",
		Notify: true, State: StatePending, CreatedAt: "2026-01-01T00:00:00Z",
	}
	oldDelivering := Record{
		Key: oldDeliveringKey, CommitID: "old-delivering", Repo: "r", Branch: "m",
		Notify: true, State: StateDelivering, CreatedAt: "2026-01-01T00:00:00Z",
	}
	newDelivered := Record{
		Key: newDeliveredKey, CommitID: "new-delivered", Repo: "r", Branch: "m",
		Notify: true, State: StateDelivered,
		CreatedAt: "2026-03-01T00:00:00Z", FinishedAt: "2026-03-01T01:00:00Z",
	}
	boundaryDelivered := Record{
		Key: boundaryDeliveredKey, CommitID: "boundary-delivered", Repo: "r", Branch: "m",
		Notify: true, State: StateDelivered,
		CreatedAt: "2026-01-01T00:00:00Z", FinishedAt: cutoff.Format(time.RFC3339Nano),
	}
	for _, rec := range []Record{oldDelivered, oldSuppressed, oldPending, oldDelivering, newDelivered, boundaryDelivered} {
		mustSave(t, st, rec)
	}

	if _, err := st.CompactTerminal(time.Time{}); err == nil {
		t.Fatal("compaction accepted a zero retention cutoff")
	}
	rep, err := st.CompactTerminal(cutoff)
	if err != nil {
		t.Fatalf("CompactTerminal: %v", err)
	}
	if rep.Compacted != 2 || rep.Retained != 4 {
		t.Fatalf("report = %+v, want 2 compacted and 4 retained", rep)
	}
	if rep.ReclaimedBytes <= 0 {
		t.Fatalf("reclaimed bytes = %d, want positive for trimmed subscriber ledger", rep.ReclaimedBytes)
	}

	for _, key := range []string{oldPendingKey, oldDeliveringKey, newDeliveredKey, boundaryDeliveredKey} {
		if _, err := os.Stat(st.Path(key)); err != nil {
			t.Fatalf("retained record %s live file missing: %v", key, err)
		}
		if _, err := os.Stat(st.compactedPath(key)); err == nil {
			t.Fatalf("retained record %s was compacted", key)
		}
	}
	for _, key := range []string{oldDeliveredKey, oldSuppressedKey} {
		if _, err := os.Stat(st.Path(key)); !os.IsNotExist(err) {
			t.Fatalf("compacted record %s live file still present (err %v)", key, err)
		}
		if _, err := os.Stat(st.compactedPath(key)); err != nil {
			t.Fatalf("compacted tombstone %s missing: %v", key, err)
		}
	}

	got, ok := st.Load(oldDeliveredKey)
	if !ok || got.State != StateDelivered || got.Key != oldDeliveredKey || got.CommitID != "old-delivered" || got.Subscribers != nil {
		t.Fatalf("compacted delivered Load = %+v, %t; want minimal delivered tombstone", got, ok)
	}
	if got, ok := st.Load(oldSuppressedKey); !ok || got.State != StateSuppressed || got.Subscribers != nil {
		t.Fatalf("compacted suppressed Load = %+v, %t; want minimal suppressed tombstone", got, ok)
	}
	if got := st.Unresolved(); len(got) != 2 {
		t.Fatalf("Unresolved after compaction = %v, want the 2 old active records", recordKeys(got))
	}
	if all := st.All(); len(all) != 6 {
		t.Fatalf("All after compaction = %d records, want 6 (live + compacted)", len(all))
	}

	// Second sweep is idempotent and selects nothing already compacted.
	rep2, err := st.CompactTerminal(cutoff)
	if err != nil {
		t.Fatalf("second CompactTerminal: %v", err)
	}
	if rep2.Compacted != 0 || rep2.Scanned != 4 {
		t.Fatalf("second report = %+v, want 0 compacted of 4 live", rep2)
	}

	// Crash window: tombstone written but live record not yet removed. Load
	// prefers the live record with its ledger and a retry completes cleanly.
	liveJSON, err := json.Marshal(oldDelivered)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(st.Path(oldDeliveredKey), liveJSON, 0o644); err != nil {
		t.Fatal(err)
	}
	got, ok = st.Load(oldDeliveredKey)
	if !ok || got.Subscribers == nil {
		t.Fatalf("Load during crash window = %+v, %t; want live record", got, ok)
	}
	rep3, err := st.CompactTerminal(cutoff)
	if err != nil {
		t.Fatalf("crash retry CompactTerminal: %v", err)
	}
	if rep3.Compacted != 1 {
		t.Fatalf("crash retry report = %+v, want 1 compacted", rep3)
	}
	if _, err := os.Stat(st.Path(oldDeliveredKey)); !os.IsNotExist(err) {
		t.Fatalf("crash retry left live file: %v", err)
	}
	if got, ok := st.Load(oldDeliveredKey); !ok || got.Subscribers != nil {
		t.Fatalf("Load after crash retry = %+v, %t; want compacted tombstone", got, ok)
	}

	// Remove deletes a compacted record and its index state.
	if err := st.Remove(oldDeliveredKey); err != nil {
		t.Fatal(err)
	}
	if _, ok := st.Load(oldDeliveredKey); ok {
		t.Fatal("compacted record still loads after Remove")
	}
	if err := st.Remove(oldDeliveredKey); err != nil {
		t.Fatalf("repeated Remove must be a no-op: %v", err)
	}
}
