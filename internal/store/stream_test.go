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

func TestCommitStagedPathOperationIDIdempotencyAndRecovery(t *testing.T) {
	s := New(t.TempDir())
	cm, err := s.StartCommit("r", "master", "")
	if err != nil {
		t.Fatalf("start commit: %v", err)
	}
	stage := func(content string) *StagedBlob {
		t.Helper()
		b, err := s.StageBlob(strings.NewReader(content), 1<<20)
		if err != nil {
			t.Fatalf("stage: %v", err)
		}
		return b
	}
	opCount := func() int {
		t.Helper()
		rec, err := s.LoadCommitByID(cm.ID)
		if err != nil {
			t.Fatalf("load commit: %v", err)
		}
		return len(rec.Ops)
	}

	b1 := stage("operation-backed")
	if err := s.CommitStagedPathWithOperation(cm.ID, "op.txt", b1, true, "upl-op-1"); err != nil {
		t.Fatalf("commit with operation: %v", err)
	}
	if opCount() != 1 {
		t.Fatalf("ops after first commit = %d, want 1", opCount())
	}
	op, found, err := s.CommitOperationByID(cm.ID, "upl-op-1")
	if err != nil || !found {
		t.Fatalf("lookup operation = %+v found=%t err=%v", op, found, err)
	}
	if op.Path != "op.txt" || op.SHA != b1.SHA256() || op.Size != b1.Size() || !op.Overwrite || op.OperationID != "upl-op-1" {
		t.Fatalf("operation = %+v", op)
	}
	raw, err := os.ReadFile(s.CommitPath(cm.Repo, cm.ID))
	if err != nil {
		t.Fatalf("read raw commit: %v", err)
	}
	if !strings.Contains(string(raw), `"operationId":"upl-op-1"`) {
		t.Fatalf("raw commit record did not persist operationId: %s", raw)
	}

	// Same operation id and identity retries idempotently with no duplicate op
	// and consumes the retried staged copy.
	b2 := stage("operation-backed")
	if err := s.CommitStagedPathWithOperation(cm.ID, "op.txt", b2, true, "upl-op-1"); err != nil {
		t.Fatalf("idempotent retry: %v", err)
	}
	if opCount() != 1 {
		t.Fatalf("ops after idempotent retry = %d, want 1", opCount())
	}
	if _, err := os.Stat(b2.Path()); !os.IsNotExist(err) {
		t.Fatalf("idempotent retry left staged file: %v", err)
	}
	got, err := s.GetFile(cm.ID, "op.txt")
	if err != nil || string(got) != "operation-backed" {
		t.Fatalf("content after retry = %q (%v)", got, err)
	}

	// Conflicting reuse of the same operation id is rejected without mutation.
	b3 := stage("different-content")
	if err := s.CommitStagedPathWithOperation(cm.ID, "op.txt", b3, true, "upl-op-1"); err == nil ||
		!strings.Contains(err.Error(), "already applied") {
		t.Fatalf("conflicting retry error = %v", err)
	}
	s.Discard(b3)
	b4 := stage("operation-backed")
	if err := s.CommitStagedPathWithOperation(cm.ID, "other.txt", b4, true, "upl-op-1"); err == nil {
		t.Fatal("operation id reused for another path succeeded")
	}
	s.Discard(b4)
	if opCount() != 1 {
		t.Fatalf("ops after conflicting retries = %d, want 1", opCount())
	}

	// A legacy/ordinary write has no operationId and remains readable.
	b5 := stage("legacy")
	if err := s.CommitStagedPath(cm.ID, "legacy.txt", b5, true); err != nil {
		t.Fatalf("legacy commit: %v", err)
	}
	if _, found, err := s.CommitOperationByID(cm.ID, "not-present"); err != nil || found {
		t.Fatalf("unexpected legacy operation lookup found=%t err=%v", found, err)
	}
	rec, err := s.LoadCommitByID(cm.ID)
	if err != nil || len(rec.Ops) != 2 || rec.Ops[1].OperationID != "" {
		t.Fatalf("legacy op = %+v (%v)", rec, err)
	}

	// Crash after CAS object move but before the commit operation save:
	// CommitPreparedObject rolls the prepared operation forward exactly once.
	prepared := stage("prepared-object")
	sha := prepared.SHA256()
	size := prepared.Size()
	if _, err := s.WriteBlob([]byte("prepared-object")); err != nil {
		t.Fatalf("write CAS object: %v", err)
	}
	preparedPath := prepared.Path()
	s.Discard(prepared)
	if _, err := os.Stat(preparedPath); !os.IsNotExist(err) {
		t.Fatalf("staged prepared copy remained: %v", err)
	}
	if err := s.CommitPreparedObject(cm.ID, "prep.txt", sha, size, true, "upl-prep-1"); err != nil {
		t.Fatalf("CommitPreparedObject: %v", err)
	}
	if err := s.CommitPreparedObject(cm.ID, "prep.txt", sha, size, true, "upl-prep-1"); err != nil {
		t.Fatalf("idempotent CommitPreparedObject: %v", err)
	}
	if opCount() != 3 {
		t.Fatalf("ops after prepared object recovery = %d, want 3", opCount())
	}
	if got, err := s.GetFile(cm.ID, "prep.txt"); err != nil || string(got) != "prepared-object" {
		t.Fatalf("prepared content = %q (%v)", got, err)
	}
	if err := s.CommitPreparedObject(cm.ID, "prep.txt", sha, size, false, "upl-prep-1"); err == nil {
		t.Fatal("conflicting prepared object reuse succeeded")
	}

	// Before-save fault: object moved, commit op not applied.
	s.SetStagedCommitFault(func(step string) error {
		if step == StagedCommitFaultBeforeSave {
			return errors.New("injected stop after move")
		}
		return nil
	})
	b6 := stage("after-move")
	if err := s.CommitStagedPathWithOperation(cm.ID, "moved.txt", b6, true, "upl-move-1"); err == nil ||
		!strings.Contains(err.Error(), "injected stop after move") {
		t.Fatalf("before-save fault error = %v", err)
	}
	if _, found, err := s.CommitOperationByID(cm.ID, "upl-move-1"); err != nil || found {
		t.Fatalf("operation applied despite before-save fault found=%t err=%v", found, err)
	}
	if _, err := os.Stat(s.ObjectPath(b6.SHA256())); err != nil {
		t.Fatalf("CAS object missing after move fault: %v", err)
	}
	if opCount() != 3 {
		t.Fatalf("ops after move fault = %d, want 3", opCount())
	}
	s.SetStagedCommitFault(nil)
	if err := s.CommitPreparedObject(cm.ID, "moved.txt", b6.SHA256(), b6.Size(), true, "upl-move-1"); err != nil {
		t.Fatalf("recover move fault: %v", err)
	}
	if opCount() != 4 {
		t.Fatalf("ops after move recovery = %d, want 4", opCount())
	}

	// After-save fault: commit op durable, caller sees error; retry is
	// idempotent and does not append again.
	s.SetStagedCommitFault(func(step string) error {
		if step == StagedCommitFaultAfterSave {
			return errors.New("injected stop after commit save")
		}
		return nil
	})
	b7 := stage("after-save")
	if err := s.CommitStagedPathWithOperation(cm.ID, "saved.txt", b7, true, "upl-save-1"); err == nil ||
		!strings.Contains(err.Error(), "injected stop after commit save") {
		t.Fatalf("after-save fault error = %v", err)
	}
	s.SetStagedCommitFault(nil)
	if _, found, err := s.CommitOperationByID(cm.ID, "upl-save-1"); err != nil || !found {
		t.Fatalf("operation missing after after-save fault found=%t err=%v", found, err)
	}
	if opCount() != 5 {
		t.Fatalf("ops after after-save fault = %d, want 5", opCount())
	}
	b8 := stage("after-save")
	if err := s.CommitStagedPathWithOperation(cm.ID, "saved.txt", b8, true, "upl-save-1"); err != nil {
		t.Fatalf("retry after applied operation: %v", err)
	}
	if opCount() != 5 {
		t.Fatalf("ops after applied retry = %d, want 5", opCount())
	}
}
