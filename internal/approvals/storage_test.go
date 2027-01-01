package approvals

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"sandman/client"
)

func TestStorageMissingRecord(t *testing.T) {
	state := t.TempDir()
	id := ApprovalID("missing-key")
	rec, ok, err := Load(state, id)
	if err != nil || ok || rec.ID != "" {
		t.Fatalf("missing load = rec=%+v ok=%v err=%v", rec, ok, err)
	}
	// Non-canonical ids never resolve to a path and never error.
	if _, ok, err := Load(state, "../escape"); err != nil || ok {
		t.Fatalf("invalid id load = ok=%v err=%v", ok, err)
	}
	recs, err := List(state)
	if err != nil || recs == nil || len(recs) != 0 {
		t.Fatalf("missing list = recs=%+v err=%v", recs, err)
	}
}

func TestStorageCorruptRecord(t *testing.T) {
	state := t.TempDir()
	id := ApprovalID("corrupt-key")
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
	} else if strings.Contains(err.Error(), "decode approval") == false {
		t.Fatalf("corrupt list error = %v", err)
	}

	// A structurally valid JSON document with a broken seal is refused too.
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	rec, _ := prepareTestApproval(t, now)
	rec.ApprovalHash = strings.Repeat("0", 64)
	raw, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(RecordPath(state, id), raw, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := Load(state, id); err == nil || ok {
		t.Fatalf("unsealed load = ok=%v err=%v", ok, err)
	} else {
		var ref *Refusal
		if !errors.As(err, &ref) || ref.Code != "approval_evidence_unavailable" {
			t.Fatalf("unsealed load error = %v", err)
		}
	}
}

func TestStorageMismatchedRecord(t *testing.T) {
	state := t.TempDir()
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	rec, _ := prepareTestApproval(t, now)
	otherID := ApprovalID("other-key")
	rec.ID = otherID
	Seed := rec
	Seal(&Seed)
	b, err := json.Marshal(Seed)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(Dir(state), 0o755); err != nil {
		t.Fatal(err)
	}
	wrongPath := RecordPath(state, ApprovalID("req-key-1"))
	if err := os.WriteFile(wrongPath, b, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := Load(state, ApprovalID("req-key-1")); err == nil || ok {
		t.Fatalf("mismatched load = ok=%v err=%v", ok, err)
	} else {
		var ref *Refusal
		if !errors.As(err, &ref) || ref.Code != "approval_evidence_unavailable" || !strings.Contains(ref.Message, "mismatched id") {
			t.Fatalf("mismatched load error = %v", err)
		}
	}
}

func TestStorageRoundTripAtomicAndListing(t *testing.T) {
	state := t.TempDir()
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	rec, _ := prepareTestApproval(t, now)
	rec.Replayed = true
	if err := Save(state, &rec); err != nil {
		t.Fatalf("save: %v", err)
	}
	rec2 := rec
	rec2.ID = ApprovalID("req-key-2")
	rec2.IdempotencyKey = "req-key-2"
	rec2.Replayed = false
	Seal(&rec2)
	if err := Save(state, &rec2); err != nil {
		t.Fatalf("save second: %v", err)
	}

	// Atomic save leaves the target file with only record JSON and no temp files.
	raw, err := os.ReadFile(RecordPath(state, rec.ID))
	if err != nil {
		t.Fatalf("read saved record: %v", err)
	}
	var onDisk client.ApprovalRecord
	if err := json.Unmarshal(raw, &onDisk); err != nil {
		t.Fatalf("decode saved record: %v", err)
	}
	if onDisk.Replayed {
		t.Fatal("save persisted response-only replayed state")
	}
	if !strings.HasSuffix(string(raw), "\n") {
		t.Fatal("saved record missing trailing newline")
	}
	entries, err := os.ReadDir(Dir(state))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".tmp-approval-") {
			t.Fatalf("leftover temp approval file %s", e.Name())
		}
	}
	info, err := os.Stat(RecordPath(state, rec.ID))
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
	if loaded.ID != rec.ID || loaded.ApprovalHash != rec.ApprovalHash || loaded.Status != rec.Status ||
		loaded.Replayed || len(loaded.Stages) != len(rec.Stages) {
		t.Fatalf("round trip mismatch = %+v", loaded)
	}
	if err := ValidateRecord(loaded); err != nil {
		t.Fatalf("loaded record invalid: %v", err)
	}

	// Listing ignores non-record files and returns all valid records.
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
	bad.ID = "not-an-approval-id"
	if err := Save(state, &bad); err == nil {
		t.Fatal("save accepted invalid record id")
	}
}
