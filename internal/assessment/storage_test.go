package assessment

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func storageSealedDoc(t *testing.T, assessedAt string) *Assessment {
	t.Helper()
	a := readyDoc()
	if assessedAt != "" {
		a.AssessedAt = assessedAt
	}
	Classify(&a)
	if err := a.Seal(); err != nil {
		t.Fatalf("seal assessment: %v", err)
	}
	return &a
}

func TestStorageRoundTripAndIdempotentWrite(t *testing.T) {
	root := Root(t.TempDir())
	a := storageSealedDoc(t, "")
	want, err := CanonicalJSON(*a)
	if err != nil {
		t.Fatal(err)
	}
	want = append(want, '\n')

	got, err := Save(root, a)
	if err != nil {
		t.Fatalf("save: %v", err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("saved bytes = %q, want canonical %q", got, want)
	}
	path := Path(root, a.Subject.JobID)
	if path != filepath.Join(root, a.Subject.JobID+".json") {
		t.Fatalf("path = %q", path)
	}
	onDisk, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(onDisk, want) {
		t.Fatalf("on-disk bytes = %q, want canonical %q", onDisk, want)
	}

	loaded, raw, err := Load(root, a.Subject.JobID)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if loaded.ID != a.ID || loaded.AssessmentHash != a.AssessmentHash || loaded.Classification != a.Classification {
		t.Fatalf("loaded = %+v, want id/hash/classification %s/%s/%s", loaded, a.ID, a.AssessmentHash, a.Classification)
	}
	if !bytes.Equal(raw, want) {
		t.Fatalf("loaded raw = %q, want canonical %q", raw, want)
	}

	again, err := Save(root, a)
	if err != nil {
		t.Fatalf("idempotent save: %v", err)
	}
	if !bytes.Equal(again, want) {
		t.Fatalf("idempotent save bytes = %q, want %q", again, want)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(after, want) {
		t.Fatal("idempotent save rewrote persisted bytes")
	}
}

func TestStorageConflictPreservesExistingRecord(t *testing.T) {
	root := Root(t.TempDir())
	first := storageSealedDoc(t, "2026-12-21T00:00:00Z")
	orig, err := Save(root, first)
	if err != nil {
		t.Fatalf("save first: %v", err)
	}
	conflict := storageSealedDoc(t, "2026-12-22T00:00:00Z")
	if conflict.ID != first.ID || conflict.AssessmentHash == first.AssessmentHash {
		t.Fatalf("fixture did not produce same id/different hash: %s/%s vs %s/%s",
			conflict.ID, conflict.AssessmentHash, first.ID, first.AssessmentHash)
	}
	if _, err := Save(root, conflict); err == nil || !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "integrity conflict") {
		t.Fatalf("conflicting save error = %v, want ErrConflict", err)
	}
	raw, err := os.ReadFile(Path(root, first.Subject.JobID))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(raw, orig) {
		t.Fatal("conflicting save overwrote immutable record")
	}
}

func TestStorageCorruptExistingFileRefused(t *testing.T) {
	root := Root(t.TempDir())
	doc := storageSealedDoc(t, "")
	path := Path(root, doc.Subject.JobID)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	corrupt := []byte("{not-json")
	if err := os.WriteFile(path, corrupt, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := Load(root, doc.Subject.JobID); err == nil {
		t.Fatal("load accepted corrupt existing file")
	}
	if _, err := Save(root, doc); err == nil || !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "unreadable") {
		t.Fatalf("save over corrupt file error = %v, want ErrConflict unreadable", err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(raw, corrupt) {
		t.Fatal("save overwrote corrupt existing file")
	}
}

func TestStorageConcurrentIdenticalSaves(t *testing.T) {
	root := Root(t.TempDir())
	base := storageSealedDoc(t, "")
	want, err := CanonicalJSON(*base)
	if err != nil {
		t.Fatal(err)
	}
	want = append(want, '\n')

	const writers = 8
	var wg sync.WaitGroup
	errs := make(chan error, writers)
	results := make(chan []byte, writers)
	for i := 0; i < writers; i++ {
		cp := *base
		wg.Add(1)
		go func() {
			defer wg.Done()
			b, err := Save(root, &cp)
			if err != nil {
				errs <- err
				return
			}
			results <- b
		}()
	}
	wg.Wait()
	close(errs)
	close(results)
	for err := range errs {
		t.Fatalf("concurrent identical save: %v", err)
	}
	for b := range results {
		if !bytes.Equal(b, want) {
			t.Fatalf("concurrent identical save bytes = %q, want %q", b, want)
		}
	}
	raw, err := os.ReadFile(Path(root, base.Subject.JobID))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(raw, want) {
		t.Fatalf("persisted bytes = %q, want %q", raw, want)
	}
}

func TestStorageConcurrentConflictingSaves(t *testing.T) {
	root := Root(t.TempDir())
	const writers = 8
	docs := make([]*Assessment, writers)
	for i := 0; i < writers; i++ {
		docs[i] = storageSealedDoc(t, "2026-12-2"+string(rune('1'+i))+"T00:00:00Z")
	}
	var wg sync.WaitGroup
	type result struct {
		b   []byte
		err error
	}
	results := make(chan result, writers)
	for _, doc := range docs {
		wg.Add(1)
		go func(a *Assessment) {
			defer wg.Done()
			b, err := Save(root, a)
			results <- result{b: b, err: err}
		}(doc)
	}
	wg.Wait()
	close(results)
	var winner []byte
	successes, conflicts := 0, 0
	for res := range results {
		switch {
		case res.err == nil:
			successes++
			winner = res.b
		case errors.Is(res.err, ErrConflict):
			conflicts++
		default:
			t.Fatalf("concurrent conflicting save unexpected error: %v", res.err)
		}
	}
	if successes != 1 || conflicts != writers-1 {
		t.Fatalf("concurrent conflicting saves successes=%d conflicts=%d, want 1/%d", successes, conflicts, writers-1)
	}
	raw, err := os.ReadFile(Path(root, docs[0].Subject.JobID))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(raw, winner) {
		t.Fatalf("persisted bytes = %q, want winning save %q", raw, winner)
	}
	if _, _, err := Load(root, docs[0].Subject.JobID); err != nil {
		t.Fatalf("load after concurrent saves: %v", err)
	}
}

func TestStorageRejectsInvalidJobID(t *testing.T) {
	root := Root(t.TempDir())
	for _, id := range []string{"", ".", "..", ".hidden", "a/b", "a\\b"} {
		if got := Path(root, id); got != "" {
			t.Errorf("Path(%q) = %q, want empty", id, got)
		}
		if _, _, err := Load(root, id); err == nil || !strings.Contains(err.Error(), "invalid job id") {
			t.Errorf("Load(%q) error = %v, want invalid job id", id, err)
		}
	}
	bad := readyDoc()
	bad.Subject.JobID = "../escape"
	Classify(&bad)
	if _, err := Save(root, &bad); err == nil || !strings.Contains(err.Error(), "invalid job id") {
		t.Fatalf("Save invalid job id error = %v, want invalid job id", err)
	}
}
