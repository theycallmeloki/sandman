package promotion

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"sandman/client"
)

func storageTestRecord(key string) client.PromotionRecord {
	id := PromotionID(key)
	return client.PromotionRecord{
		SchemaVersion:  SchemaVersion,
		ID:             id,
		Action:         ActionPromote,
		Status:         StatusCompleted,
		IdempotencyKey: key,
		Source:         client.PromotionRevision{Ref: "data@staging", Repo: "data", Commit: "src-1"},
		Destination:    client.PromotionRecordDestination{Ref: "data@production", Repo: "data", Branch: "production"},
		ResultRevision: "src-1",
		Result:         client.PromotionRecordResult{Applied: true, BranchMoved: true, FromHead: "base", ToHead: "src-1"},
		CreatedAt:      "2026-12-21T01:00:00Z",
		CompletedAt:    "2026-12-21T02:00:00Z",
	}
}

func TestStorageValidID(t *testing.T) {
	valid := PromotionID("storage-key")
	if !ValidID(valid) {
		t.Fatalf("ValidID(%q) = false, want true", valid)
	}
	for _, id := range []string{
		"",
		"promo-",
		"promo-1234",
		"promo-" + strings.Repeat("0", 31),
		"promo-" + strings.Repeat("0", 33),
		"promo-" + strings.Repeat("A", 32),
		"promo-" + strings.Repeat("g", 32),
		"PROMO-" + strings.Repeat("0", 32),
		"promo-" + strings.Repeat("0", 31) + "z",
		"../promo-" + strings.Repeat("0", 32),
		"promo-" + strings.Repeat("0", 32) + ".json",
	} {
		if ValidID(id) {
			t.Fatalf("ValidID(%q) = true, want false", id)
		}
	}
}

func TestStorageMissingAndCorruptIDs(t *testing.T) {
	state := t.TempDir()
	rec, ok, err := Load(state, PromotionID("missing-key"))
	if err != nil || ok || rec.ID != "" {
		t.Fatalf("missing load = rec=%+v ok=%v err=%v", rec, ok, err)
	}
	// Non-canonical ids never resolve to a path and never error.
	for _, id := range []string{"../escape", "promo-short", "promo-" + strings.Repeat("A", 32)} {
		if _, ok, err := Load(state, id); err != nil || ok {
			t.Fatalf("invalid id %q load = ok=%v err=%v", id, ok, err)
		}
	}
	recs, err := List(state)
	if err != nil || recs == nil || len(recs) != 0 {
		t.Fatalf("missing list = recs=%+v err=%v", recs, err)
	}
}

func TestStorageCorruptAndMismatchedRecords(t *testing.T) {
	state := t.TempDir()
	id := PromotionID("corrupt-key")
	if err := os.MkdirAll(Dir(state), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(RecordPath(state, id), []byte("{not-json"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := Load(state, id); err == nil || ok {
		t.Fatalf("corrupt load = ok=%v err=%v", ok, err)
	}
	if recs, err := List(state); err == nil {
		t.Fatalf("corrupt list = recs=%+v err=nil", recs)
	} else if !strings.Contains(err.Error(), "decode promotion") && !strings.Contains(err.Error(), "decode "+id) {
		t.Fatalf("corrupt list error = %v", err)
	}

	// A record stored under a different valid id is rejected.
	other := storageTestRecord("other-key")
	b, err := json.Marshal(other)
	if err != nil {
		t.Fatal(err)
	}
	wrongID := PromotionID("expected-key")
	if err := os.WriteFile(RecordPath(state, wrongID), b, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := Load(state, wrongID); err == nil || ok {
		t.Fatalf("mismatched load = ok=%v err=%v", ok, err)
	} else if !strings.Contains(err.Error(), "mismatched id") {
		t.Fatalf("mismatched load error = %v", err)
	}
}

func TestStorageRoundTripNormalizationAndListing(t *testing.T) {
	state := t.TempDir()
	rec := storageTestRecord("storage-key")
	rec.Replayed = true
	if err := Save(state, &rec); err != nil {
		t.Fatalf("save: %v", err)
	}
	rec2 := storageTestRecord("storage-key-2")
	if err := Save(state, &rec2); err != nil {
		t.Fatalf("save second: %v", err)
	}

	wantPath := filepath.Join(state, "promotions", rec.ID+".json")
	if RecordPath(state, rec.ID) != wantPath {
		t.Fatalf("RecordPath = %q, want %q", RecordPath(state, rec.ID), wantPath)
	}
	raw, err := os.ReadFile(wantPath)
	if err != nil {
		t.Fatalf("read saved record: %v", err)
	}
	if !strings.HasSuffix(string(raw), "\n") {
		t.Fatal("saved record missing trailing newline")
	}
	var onDisk client.PromotionRecord
	if err := json.Unmarshal(raw, &onDisk); err != nil {
		t.Fatalf("decode saved record: %v", err)
	}
	if onDisk.Replayed {
		t.Fatal("save persisted response-only replayed state")
	}
	if onDisk.Diff.Files == nil || onDisk.Provenance.RecordedProvenance == nil ||
		onDisk.Provenance.ProducerJobs == nil || onDisk.Provenance.Unavailable == nil ||
		onDisk.Validation.Checks == nil || onDisk.Downstream == nil {
		t.Fatalf("save did not normalize nil record arrays: %s", raw)
	}
	entries, err := os.ReadDir(Dir(state))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".tmp-promo-") {
			t.Fatalf("leftover temp promotion file %s", e.Name())
		}
	}
	info, err := os.Stat(wantPath)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o644 {
		t.Fatalf("saved mode = %v", info.Mode().Perm())
	}

	loaded, ok, err := Load(state, rec.ID)
	if err != nil || !ok {
		t.Fatalf("load = ok=%v err=%v", ok, err)
	}
	if loaded.ID != rec.ID || loaded.Status != rec.Status || loaded.ResultRevision != rec.ResultRevision ||
		loaded.Replayed || len(loaded.Diff.Files) != 0 || len(loaded.Validation.Checks) != 0 {
		t.Fatalf("round trip mismatch = %+v", loaded)
	}

	// Listing ignores non-record files and returns valid records.
	if err := os.WriteFile(filepath.Join(Dir(state), "notes.json"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(Dir(state), ".hidden.json"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(Dir(state), "nested.json"), 0o755); err != nil {
		t.Fatal(err)
	}
	recs, err := List(state)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(recs) != 2 {
		t.Fatalf("listed = %d records: %+v", len(recs), recs)
	}
	seen := map[string]bool{}
	for _, r := range recs {
		seen[r.ID] = true
	}
	if !seen[rec.ID] || !seen[rec2.ID] {
		t.Fatalf("listed ids = %v", seen)
	}

	// Invalid record ids are never written.
	bad := rec
	bad.ID = "not-a-promotion-id"
	if err := Save(state, &bad); err == nil {
		t.Fatal("save accepted invalid record id")
	}
	if err := Save(state, nil); err == nil {
		t.Fatal("save accepted nil record")
	}
}
