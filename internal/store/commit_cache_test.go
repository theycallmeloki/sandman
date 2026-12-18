package store

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

// TestOpenCommitCacheObservesExternalRecordEdit verifies the derived
// open-commit cache never masks an out-of-band rewrite of the authoritative
// commit file between two in-store writes.
func TestOpenCommitCacheObservesExternalRecordEdit(t *testing.T) {
	dir := t.TempDir()
	s := New(dir)
	if err := s.CreateRepo("r"); err != nil {
		t.Fatal(err)
	}
	cm, err := s.StartCommit("r", "master", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.OverwriteFile(cm.ID, "first.txt", []byte("one")); err != nil {
		t.Fatal(err)
	}
	// Simulate an external process editing the authoritative open commit:
	// append an op directly to the JSON file, bypassing the store API.
	path := s.CommitPath("r", cm.ID)
	rec, err := s.LoadCommit("r", cm.ID)
	if err != nil {
		t.Fatal(err)
	}
	sha, err := s.WriteBlob([]byte("external"))
	if err != nil {
		t.Fatal(err)
	}
	rec.Ops = append(rec.Ops, fileOp{Path: "external.txt", SHA: sha, Size: uint64(len("external")), Overwrite: true})
	raw, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := s.OverwriteFile(cm.ID, "second.txt", []byte("two")); err != nil {
		t.Fatal(err)
	}
	stored, err := s.LoadCommit("r", cm.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(stored.Ops) != 3 {
		t.Fatalf("stored ops = %d, want 3 (external edit must be preserved)", len(stored.Ops))
	}
	wantPaths := []string{"first.txt", "external.txt", "second.txt"}
	for i, want := range wantPaths {
		if stored.Ops[i].Path != want {
			t.Fatalf("op[%d].Path = %q, want %q", i, stored.Ops[i].Path, want)
		}
	}
	// The cache was refreshed from the merged record: another write builds
	// on it rather than reverting to the stale in-memory ops.
	if err := s.OverwriteFile(cm.ID, "third.txt", []byte("three")); err != nil {
		t.Fatal(err)
	}
	stored, err = s.LoadCommit("r", cm.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(stored.Ops) != 4 || stored.Ops[3].Path != "third.txt" {
		t.Fatalf("ops after third write = %+v", stored.Ops)
	}
}

// TestCommitRepoCacheFallsBackAfterMove verifies a cached commit-id → repo
// mapping is only a shortcut: moving the commit to another repo still
// resolves, and deleting it reports not-found.
func TestCommitRepoCacheFallsBackAfterMove(t *testing.T) {
	dir := t.TempDir()
	s := New(dir)
	for _, name := range []string{"a", "b"} {
		if err := s.CreateRepo(name); err != nil {
			t.Fatal(err)
		}
	}
	cm, err := s.StartCommit("a", "master", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.OverwriteFile(cm.ID, "f.txt", []byte("data")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.LoadCommitByID(cm.ID); err != nil {
		t.Fatal(err)
	}
	src := s.CommitPath("a", cm.ID)
	dst := s.CommitPath("b", cm.ID)
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(src, dst); err != nil {
		t.Fatal(err)
	}
	rec, err := s.LoadCommitByID(cm.ID)
	if err != nil {
		t.Fatalf("LoadCommitByID after move: %v", err)
	}
	if rec.Repo != "a" {
		// The record body still names repo a; the lookup must still find it
		// under b's commit directory by scanning after the stale mapping.
		t.Fatalf("loaded repo = %q, want a", rec.Repo)
	}
	if err := os.Remove(dst); err != nil {
		t.Fatal(err)
	}
	if _, err := s.LoadCommitByID(cm.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("LoadCommitByID after delete error = %v, want ErrNotFound", err)
	}
}

// TestLoadCommitByIDReturnsIndependentRecords verifies a caller mutation of
// a loaded record cannot corrupt the store's cached open-commit snapshot.
func TestLoadCommitByIDReturnsIndependentRecords(t *testing.T) {
	s := New(t.TempDir())
	if err := s.CreateRepo("r"); err != nil {
		t.Fatal(err)
	}
	cm, err := s.StartCommit("r", "master", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.OverwriteFile(cm.ID, "original.txt", []byte("data")); err != nil {
		t.Fatal(err)
	}
	loaded, err := s.LoadCommitByID(cm.ID)
	if err != nil {
		t.Fatal(err)
	}
	loaded.Ops[0].Path = "mutated.txt"
	if err := s.OverwriteFile(cm.ID, "next.txt", []byte("more")); err != nil {
		t.Fatal(err)
	}
	stored, err := s.LoadCommit("r", cm.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(stored.Ops) != 2 || stored.Ops[0].Path != "original.txt" || stored.Ops[1].Path != "next.txt" {
		t.Fatalf("stored ops = %+v, want original.txt then next.txt", stored.Ops)
	}
}

// TestOpenCommitCacheConcurrentWritersAndReaders pins serialization of
// concurrent open-commit writes and concurrent cache-backed lookups.
func TestOpenCommitCacheConcurrentWritersAndReaders(t *testing.T) {
	s := New(t.TempDir())
	for _, repo := range []string{"a", "b"} {
		if err := s.CreateRepo(repo); err != nil {
			t.Fatal(err)
		}
	}
	cm, err := s.StartCommit("a", "master", "")
	if err != nil {
		t.Fatal(err)
	}
	const writers = 4
	const writesEach = 5
	var wg sync.WaitGroup
	errs := make(chan error, writers+2)
	for w := range writers {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := range writesEach {
				path := filepath.Join("files", "w"+string(rune('0'+w)), "f"+string(rune('0'+i))+".txt")
				if err := s.OverwriteFile(cm.ID, path, []byte(path)); err != nil {
					errs <- err
					return
				}
			}
		}(w)
	}
	wg.Add(2)
	go func() {
		defer wg.Done()
		for range 10 {
			if _, err := s.LoadCommitByID(cm.ID); err != nil {
				errs <- err
				return
			}
		}
	}()
	go func() {
		defer wg.Done()
		for i := range 5 {
			cm2, err := s.StartCommit("b", "master", "")
			if err != nil {
				errs <- err
				return
			}
			if err := s.OverwriteFile(cm2.ID, "other.txt", []byte{byte(i)}); err != nil {
				errs <- err
				return
			}
			if _, err := s.FinishCommit(cm2.ID, "", false); err != nil {
				errs <- err
				return
			}
		}
	}()
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent store operation: %v", err)
	}
	stored, err := s.LoadCommit("a", cm.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(stored.Ops) != writers*writesEach {
		t.Fatalf("stored ops = %d, want %d", len(stored.Ops), writers*writesEach)
	}
}
