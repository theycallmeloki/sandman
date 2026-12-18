package watch

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// boundedStreamRemote consumes the source stream in a fixed buffer, hashes
// and discards it, and stores only a tiny marker in the fake commit so a
// large-file test can distinguish bounded-memory streaming from a whole
// []byte upload.
type boundedStreamRemote struct {
	*fakeRemote
	legacyPutCalled bool
	streamCalls     int
	bytesRead       int64
	digest          string
	maxReadChunk    int
}

func (r *boundedStreamRemote) PutFile(commitID, p string, data []byte) error {
	r.legacyPutCalled = true
	return errors.New("legacy PutFile([]byte) must not be used for a streaming remote")
}

func (r *boundedStreamRemote) PutFileStream(commitID, p string, src io.Reader, size int64, sha string) error {
	r.streamCalls++
	h := sha256.New()
	buf := make([]byte, 256*1024)
	var total int64
	for {
		n, err := src.Read(buf)
		if n > len(buf) {
			return fmt.Errorf("reader returned %d bytes for a %d-byte buffer", n, len(buf))
		}
		if n > r.maxReadChunk {
			r.maxReadChunk = n
		}
		if n > 0 {
			total += int64(n)
			_, _ = h.Write(buf[:n])
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
	}
	r.bytesRead = total
	r.digest = hex.EncodeToString(h.Sum(nil))
	if total != size {
		return fmt.Errorf("streamed size mismatch: got %d, want %d", total, size)
	}
	if r.digest != strings.ToLower(sha) {
		return fmt.Errorf("streamed digest mismatch: got %s, want %s", r.digest, sha)
	}
	// Keep the commit/finish semantics realistic without retaining the
	// large payload in memory.
	return r.fakeRemote.PutFile(commitID, p, []byte(r.digest))
}

func writeLargeFixture(t *testing.T, root, rel string, size int64) string {
	t.Helper()
	full := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(full)
	if err != nil {
		t.Fatal(err)
	}
	h := sha256.New()
	buf := make([]byte, 64*1024)
	var written int64
	for written < size {
		n := int64(len(buf))
		if size-written < n {
			n = size - written
		}
		chunk := buf[:n]
		for i := int64(0); i < n; i++ {
			off := written + i
			chunk[i] = byte((off*31 + off/4096) % 251)
		}
		if _, err := h.Write(chunk); err != nil {
			t.Fatal(err)
		}
		if _, err := f.Write(chunk); err != nil {
			_ = f.Close()
			t.Fatal(err)
		}
		written += n
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// TestWatchLargeFileStreamsBoundedMemory publishes a deterministic
// multi-megabyte fixture and asserts that watch streams it with bounded
// allocations rather than reading the file into a full []byte.
func TestWatchLargeFileStreamsBoundedMemory(t *testing.T) {
	const fileSize = 16 << 20
	root := t.TempDir()
	wantSHA := writeLargeFixture(t, root, "big.bin", fileSize)
	remote := &boundedStreamRemote{fakeRemote: newFakeRemote()}
	eng := newTestEngine(t, root, remote, nil)

	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	res, err := eng.Sync()
	runtime.ReadMemStats(&after)
	if err != nil {
		t.Fatalf("Sync: %v", err)
	}
	if !res.Published || len(res.Changes) != 1 {
		t.Fatalf("Sync = %+v, want one published change", res)
	}
	if remote.legacyPutCalled {
		t.Fatalf("watch fell back to PutFile([]byte) despite RemoteStreamer")
	}
	if remote.streamCalls != 1 || remote.bytesRead != fileSize {
		t.Fatalf("stream calls=%d bytes=%d, want 1/%d", remote.streamCalls, remote.bytesRead, fileSize)
	}
	if remote.digest != wantSHA {
		t.Fatalf("streamed digest = %s, want %s", remote.digest, wantSHA)
	}
	if remote.maxReadChunk <= 0 || remote.maxReadChunk > streamReadLimit {
		t.Fatalf("max read chunk = %d, want 1..%d", remote.maxReadChunk, streamReadLimit)
	}
	ch := res.Changes[0]
	if ch.Path != "big.bin" || ch.Size != fileSize || ch.Digest != wantSHA {
		t.Fatalf("change = %+v, want size=%d digest=%s", ch, fileSize, wantSHA)
	}
	if ent := eng.State().Entries["big.bin"]; ent.Size != fileSize || ent.Digest != wantSHA {
		t.Fatalf("journal entry = %+v", ent)
	}
	delta := after.TotalAlloc - before.TotalAlloc
	if limit := uint64(fileSize / 8); delta > limit {
		t.Fatalf("Sync allocated %d bytes for a %d-byte file (limit %d): upload is not streaming", delta, fileSize, limit)
	}
}

// partialFailStreamRemote consumes only a prefix of the stream and fails,
// modeling a remote or transport error partway through a streamed upload.
type partialFailStreamRemote struct {
	*fakeRemote
	failAfter    int64
	partialRead  int64
	failureCount int
}

func (r *partialFailStreamRemote) PutFileStream(commitID, p string, src io.Reader, size int64, sha string) error {
	if r.failureCount == 0 {
		r.failureCount++
		buf := make([]byte, 4096)
		var n int64
		for n < r.failAfter {
			k, err := src.Read(buf)
			n += int64(k)
			if err != nil {
				break
			}
		}
		r.partialRead = n
		return errors.New("injected mid-stream upload failure")
	}
	return r.fakeRemote.PutFileStream(commitID, p, src, size, sha)
}

func TestWatchStreamPartialUploadFailureCleansUpAndRecovers(t *testing.T) {
	root := t.TempDir()
	content := strings.Repeat("streamed-partial-test-", 8192)
	writeSource(t, root, "doc.txt", content)
	remote := &partialFailStreamRemote{
		fakeRemote: newFakeRemote(),
		failAfter:  8 * 1024,
	}
	eng := newTestEngine(t, root, remote, nil)

	_, err := eng.Sync()
	if err == nil || !strings.Contains(err.Error(), "injected mid-stream upload failure") {
		t.Fatalf("Sync err = %v, want injected mid-stream failure", err)
	}
	if remote.partialRead != 8*1024 {
		t.Fatalf("partial bytes read = %d, want %d", remote.partialRead, 8*1024)
	}
	if remote.finishedCount("in") != 0 {
		t.Fatalf("partial upload finished a revision")
	}
	if remote.openCommitCount() != 0 {
		t.Fatalf("partial upload left an open commit")
	}
	if eng.State().Pending != nil {
		t.Fatalf("partial upload left pending intent: %+v", eng.State().Pending)
	}
	if len(remote.started) != 1 || len(remote.deleted) != 1 || remote.deleted[0] != remote.started[0] {
		t.Fatalf("aborted commit not cleaned up: started=%v deleted=%v", remote.started, remote.deleted)
	}
	if view := remote.headView(t, "in", "master"); len(view) != 0 {
		t.Fatalf("partial upload published data: %v", view)
	}

	res, err := eng.Sync()
	if err != nil || !res.Published || len(res.Changes) != 1 {
		t.Fatalf("recovery Sync = %+v, %v", res, err)
	}
	if remote.finishedCount("in") != 1 || remote.openCommitCount() != 0 {
		t.Fatalf("recovery finished=%d open=%d, want 1/0", remote.finishedCount("in"), remote.openCommitCount())
	}
	if got := string(remote.headView(t, "in", "master")["data/doc.txt"]); got != content {
		t.Fatalf("published content length = %d, want %d", len(got), len(content))
	}
}

func TestWatchStreamDigestAndSizeMismatchAbortCleanup(t *testing.T) {
	t.Run("digest mismatch same size and mtime", func(t *testing.T) {
		root := t.TempDir()
		full := writeSource(t, root, "doc.txt", "aaaa")
		info, err := os.Stat(full)
		if err != nil {
			t.Fatal(err)
		}
		remote := newFakeRemote()
		eng := newTestEngine(t, root, remote, nil)
		reads := 0
		eng.beforeReadHook = func(p string) {
			if p != full {
				return
			}
			reads++
			if reads == 2 { // scan read is #1; upload read is #2
				if err := os.WriteFile(full, []byte("bbbb"), 0o644); err != nil {
					t.Fatal(err)
				}
				if err := os.Chtimes(full, info.ModTime(), info.ModTime()); err != nil {
					t.Fatal(err)
				}
			}
		}
		_, err = eng.Sync()
		if !errors.Is(err, ErrRescan) {
			t.Fatalf("Sync err = %v, want ErrRescan", err)
		}
		if remote.putAttempts != 0 {
			t.Fatalf("mismatched stream reached PutFile: attempts=%d", remote.putAttempts)
		}
		if remote.finishedCount("in") != 0 || remote.openCommitCount() != 0 || eng.State().Pending != nil {
			t.Fatalf("mismatch cleanup failed: finished=%d open=%d pending=%+v",
				remote.finishedCount("in"), remote.openCommitCount(), eng.State().Pending)
		}
		if len(remote.deleted) != 1 {
			t.Fatalf("open commit not deleted after digest mismatch: %v", remote.deleted)
		}

		eng.beforeReadHook = nil
		res, err := eng.Sync()
		if err != nil || !res.Published || len(res.Changes) != 1 {
			t.Fatalf("recovery Sync = %+v, %v", res, err)
		}
		if got := string(remote.headView(t, "in", "master")["data/doc.txt"]); got != "bbbb" {
			t.Fatalf("recovered content = %q, want bbbb", got)
		}
	})

	t.Run("size mismatch during upload", func(t *testing.T) {
		root := t.TempDir()
		full := writeSource(t, root, "doc.txt", "aaaa")
		remote := newFakeRemote()
		eng := newTestEngine(t, root, remote, nil)
		reads := 0
		eng.beforeReadHook = func(p string) {
			if p != full {
				return
			}
			reads++
			if reads == 2 {
				if err := os.WriteFile(full, []byte("aa"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
		}
		_, err := eng.Sync()
		if !errors.Is(err, ErrRescan) {
			t.Fatalf("Sync err = %v, want ErrRescan", err)
		}
		if remote.putAttempts != 0 {
			t.Fatalf("size-mismatched stream reached PutFile: attempts=%d", remote.putAttempts)
		}
		if remote.finishedCount("in") != 0 || remote.openCommitCount() != 0 || eng.State().Pending != nil {
			t.Fatalf("size-mismatch cleanup failed: finished=%d open=%d pending=%+v",
				remote.finishedCount("in"), remote.openCommitCount(), eng.State().Pending)
		}
		if len(remote.deleted) != 1 {
			t.Fatalf("open commit not deleted after size mismatch: %v", remote.deleted)
		}

		eng.beforeReadHook = nil
		res, err := eng.Sync()
		if err != nil || !res.Published || len(res.Changes) != 1 {
			t.Fatalf("recovery Sync = %+v, %v", res, err)
		}
		if got := string(remote.headView(t, "in", "master")["data/doc.txt"]); got != "aa" {
			t.Fatalf("recovered content = %q, want aa", got)
		}
	})
}

func TestWatchStreamOverwriteAndConflictRetry(t *testing.T) {
	root := t.TempDir()
	writeSource(t, root, "doc.txt", "v1")
	remote := newFakeRemote()
	eng := newTestEngine(t, root, remote, nil)

	if res, err := eng.Sync(); err != nil || !res.Published {
		t.Fatalf("initial Sync = %+v, %v", res, err)
	}
	if got := string(remote.headView(t, "in", "master")["data/doc.txt"]); got != "v1" {
		t.Fatalf("initial content = %q", got)
	}

	// Plain streamed puts replace the path: the later write wins without
	// accumulating or duplicating content.
	writeSource(t, root, "doc.txt", "v2")
	if res, err := eng.Sync(); err != nil || !res.Published {
		t.Fatalf("overwrite Sync = %+v, %v", res, err)
	}
	if got := string(remote.headView(t, "in", "master")["data/doc.txt"]); got != "v2" {
		t.Fatalf("overwritten content = %q, want v2", got)
	}
	if remote.finishedCount("in") != 2 || remote.openCommitCount() != 0 {
		t.Fatalf("after overwrite finished=%d open=%d, want 2/0", remote.finishedCount("in"), remote.openCommitCount())
	}

	// A stale-head conflict abandons only the open commit; the retry
	// streams the latest local content from the new head.
	remote.conflictOnce = true
	writeSource(t, root, "doc.txt", "v3")
	if _, err := eng.Sync(); !errors.Is(err, ErrConflict) {
		t.Fatalf("conflict Sync err = %v, want ErrConflict", err)
	}
	if remote.openCommitCount() != 0 || eng.State().Pending != nil {
		t.Fatalf("conflict cleanup failed: open=%d pending=%+v", remote.openCommitCount(), eng.State().Pending)
	}
	view := remote.headView(t, "in", "master")
	if string(view["data/doc.txt"]) != "v2" || string(view["external.txt"]) != "concurrent" {
		t.Fatalf("head after conflict = %v", view)
	}

	res, err := eng.Sync()
	if err != nil || !res.Published || len(res.Changes) != 1 {
		t.Fatalf("conflict retry Sync = %+v, %v", res, err)
	}
	if res.Changes[0].Path != "doc.txt" || res.Changes[0].Digest == "" || res.Changes[0].Size != 2 {
		t.Fatalf("conflict retry change = %+v", res.Changes[0])
	}
	view = remote.headView(t, "in", "master")
	if string(view["data/doc.txt"]) != "v3" || string(view["external.txt"]) != "concurrent" {
		t.Fatalf("head after retry = %v", view)
	}
	if remote.openCommitCount() != 0 {
		t.Fatalf("open commits remain after retry: %d", remote.openCommitCount())
	}

	// The journal records the last-write digest/size and a steady-state
	// sync publishes nothing new.
	ent := eng.State().Entries["doc.txt"]
	want := sha256.Sum256([]byte("v3"))
	if ent.Digest != hex.EncodeToString(want[:]) || ent.Size != 2 {
		t.Fatalf("journal entry = %+v", ent)
	}
	before := remote.finishedCount("in")
	time.Sleep(time.Millisecond)
	if res, err := eng.Sync(); err != nil || res.Published {
		t.Fatalf("steady Sync = %+v, %v", res, err)
	}
	if remote.finishedCount("in") != before {
		t.Fatalf("steady sync published a duplicate revision")
	}
}
