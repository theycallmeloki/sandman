package store

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
)

func stagedFileCount(t *testing.T, s *Store) int {
	t.Helper()
	entries, err := os.ReadDir(s.StagingDir())
	if err != nil {
		if os.IsNotExist(err) {
			return 0
		}
		t.Fatalf("read staging dir: %v", err)
	}
	n := 0
	for _, e := range entries {
		if !e.IsDir() {
			n++
		}
	}
	return n
}

func TestStageBlobDigestSizeAndBounds(t *testing.T) {
	s := New(t.TempDir())
	data := []byte("streamed-content-for-cas")
	sum := sha256.Sum256(data)
	blob, err := s.StageBlob(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatalf("StageBlob: %v", err)
	}
	if blob.SHA256() != hex.EncodeToString(sum[:]) || blob.Size() != uint64(len(data)) {
		t.Fatalf("blob = %s/%d", blob.SHA256(), blob.Size())
	}
	if _, err := os.Stat(blob.Path()); err != nil {
		t.Fatalf("staged file missing: %v", err)
	}
	s.Discard(blob)
	if _, err := os.Stat(blob.Path()); !os.IsNotExist(err) {
		t.Fatalf("Discard left staged file: %v", err)
	}

	// over-limit stream fails and removes its partial file
	if _, err := s.StageBlob(strings.NewReader("0123456789"), 4); err == nil || !strings.Contains(err.Error(), "exceeds 4 bytes") {
		t.Fatalf("over-limit StageBlob = %v", err)
	}
	if n := stagedFileCount(t, s); n != 0 {
		t.Fatalf("staged files after limit error = %d", n)
	}

	// reader error mid-stream also cleans up
	broken := &brokenReader{data: []byte("abc")}
	if _, err := s.StageBlob(broken, 1024); err == nil {
		t.Fatal("broken reader StageBlob succeeded")
	}
	if n := stagedFileCount(t, s); n != 0 {
		t.Fatalf("staged files after reader error = %d", n)
	}
}

type brokenReader struct {
	data []byte
	off  int
}

func (r *brokenReader) Read(p []byte) (int, error) {
	if r.off < len(r.data) {
		n := copy(p, r.data[r.off:])
		r.off += n
		return n, nil
	}
	return 0, errors.New("broken stream")
}

func TestCommitStagedPathSemantics(t *testing.T) {
	s := New(t.TempDir())
	cm, err := s.StartCommit("r", "master", "")
	if err != nil {
		t.Fatalf("start commit: %v", err)
	}
	stageAndCommit := func(p, content string, overwrite bool) *StagedBlob {
		t.Helper()
		blob, err := s.StageBlob(strings.NewReader(content), 1<<20)
		if err != nil {
			t.Fatalf("stage: %v", err)
		}
		if err := s.CommitStagedPath(cm.ID, p, blob, overwrite); err != nil {
			t.Fatalf("commit staged: %v", err)
		}
		return blob
	}
	stageAndCommit("f", "first", true)
	b, err := s.GetFile(cm.ID, "f")
	if err != nil || string(b) != "first" {
		t.Fatalf("f = %q (%v)", b, err)
	}
	stageAndCommit("f", "second", true)
	b, _ = s.GetFile(cm.ID, "f")
	if string(b) != "second" {
		t.Fatalf("replace f = %q", b)
	}
	stageAndCommit("f", "!", false)
	b, _ = s.GetFile(cm.ID, "f")
	if string(b) != "second!" {
		t.Fatalf("append f = %q", b)
	}
	// identical content dedupes to the existing object and removes temp
	dupe := stageAndCommit("g", "second!", true)
	if _, err := os.Stat(dupe.Path()); !os.IsNotExist(err) {
		t.Fatalf("dedupe left staged file: %v", err)
	}
	if n := stagedFileCount(t, s); n != 0 {
		t.Fatalf("staged files left = %d", n)
	}

	// invalid targets fail without mutating the commit
	blob, err := s.StageBlob(strings.NewReader("orphan"), 1024)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.CommitStagedPath("missing", "x", blob, true); err == nil {
		t.Fatal("commit to missing commit succeeded")
	}
	if _, err := s.StageExistingFile(blob.Path(), 1024); err != nil {
		t.Fatalf("StageExistingFile: %v", err)
	}
	s.Discard(blob)
	if _, err := s.FinishCommit(cm.ID, "", false); err != nil {
		t.Fatalf("finish: %v", err)
	}
	blob2, err := s.StageBlob(strings.NewReader("late"), 1024)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Discard(blob2)
	if err := s.CommitStagedPath(cm.ID, "late", blob2, true); err == nil || !strings.Contains(err.Error(), "not open") {
		t.Fatalf("commit to finished commit = %v", err)
	}
}

func TestStageExistingFileAndConcurrentCommits(t *testing.T) {
	s := New(t.TempDir())
	cm, err := s.StartCommit("r", "master", "")
	if err != nil {
		t.Fatal(err)
	}
	// StageExistingFile hashes an existing part file.
	sw, err := s.NewStagedWriter(1 << 20)
	if err != nil {
		t.Fatal(err)
	}
	content := []byte("existing-part-content")
	if _, err := sw.Write(content); err != nil {
		t.Fatal(err)
	}
	blob, err := sw.Finish()
	if err != nil {
		t.Fatal(err)
	}
	adopted, err := s.StageExistingFile(blob.Path(), 1<<20)
	if err != nil {
		t.Fatalf("StageExistingFile: %v", err)
	}
	if adopted.SHA256() != blob.SHA256() || adopted.Size() != blob.Size() {
		t.Fatalf("adopted = %s/%d, want %s/%d", adopted.SHA256(), adopted.Size(), blob.SHA256(), blob.Size())
	}
	s.Discard(adopted)

	// Concurrent staged commits to distinct paths all land in one open commit.
	const n = 8
	var wg sync.WaitGroup
	errs := make(chan error, n)
	for i := range n {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			data := []byte(strings.Repeat(string(rune('a'+i)), 1024+i))
			b, err := s.StageBlob(bytes.NewReader(data), 1<<20)
			if err != nil {
				errs <- err
				return
			}
			if err := s.CommitStagedPath(cm.ID, "f/"+string(rune('a'+i)), b, true); err != nil {
				s.Discard(b)
				errs <- err
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent commit: %v", err)
	}
	for i := range n {
		p := "f/" + string(rune('a'+i))
		got, err := s.GetFile(cm.ID, p)
		if err != nil {
			t.Fatalf("read %s: %v", p, err)
		}
		want := strings.Repeat(string(rune('a'+i)), 1024+i)
		if string(got) != want {
			t.Fatalf("%s content mismatch", p)
		}
	}
	if n := stagedFileCount(t, s); n != 0 {
		t.Fatalf("staged files left after concurrency = %d", n)
	}
}
