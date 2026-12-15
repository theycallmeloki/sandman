package main

// Filesystem fault-injection harness for persistence regressions
// (sandman-q9y.1.16, sandman-q9y.1.17).
//
// The harness injects ordinary filesystem failures into a selected path
// using only unprivileged operations that work without root:
//
//   - UnavailableDir: replaces a directory (or missing path) with a regular
//     file, so creating/opening children fails with ENOTDIR;
//   - DenyWrite / DenyRead: clears write/read permission bits (EACCES) on a
//     non-root account;
//   - BlockRename: installs a non-empty directory at the rename target, so
//     the atomic tmp+rename fails with EISDIR/ENOTEMPTY;
//   - UnreadableMetadata: preserves a metadata file aside and replaces it
//     with a directory, so open/read fails with EISDIR for every user;
//   - LeaveInterruptedWrite: leaves a truncated prefix at a target path,
//     modeling a process killed mid-write before its atomic rename;
//   - fault writers: short/ENOSPC-like/interrupted stream writes.
//
// Every injection returns a release handle. Releasing restores the original
// path/mode/content and is idempotent; t.Cleanup releases anything a test
// forgot, newest first.

import (
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"testing"
)

var errFaultInterrupted = errors.New("injected interrupted write")

type fsFaultHarness struct {
	t      *testing.T
	mu     sync.Mutex
	nextID int
	active map[int]func() error
}

func newFSFaultHarness(t *testing.T) *fsFaultHarness {
	t.Helper()
	h := &fsFaultHarness{t: t, active: map[int]func() error{}}
	t.Cleanup(h.RestoreAll)
	return h
}

type faultRestore struct {
	h    *fsFaultHarness
	id   int
	once sync.Once
	err  error
}

// Release undoes this injection. It is safe to call more than once.
func (r *faultRestore) Release() error {
	if r == nil {
		return nil
	}
	r.once.Do(func() {
		r.h.mu.Lock()
		fn, ok := r.h.active[r.id]
		delete(r.h.active, r.id)
		r.h.mu.Unlock()
		if ok {
			r.err = fn()
		}
	})
	return r.err
}

func (h *fsFaultHarness) register(fn func() error) *faultRestore {
	h.mu.Lock()
	h.nextID++
	id := h.nextID
	h.active[id] = fn
	h.mu.Unlock()
	return &faultRestore{h: h, id: id}
}

// RestoreAll releases every still-active injection, newest first.
func (h *fsFaultHarness) RestoreAll() {
	h.mu.Lock()
	next := h.nextID
	h.mu.Unlock()
	for id := next; id >= 1; id-- {
		h.mu.Lock()
		fn, ok := h.active[id]
		delete(h.active, id)
		h.mu.Unlock()
		if !ok {
			continue
		}
		if err := fn(); err != nil {
			h.t.Errorf("fs fault harness: restore #%d: %v", id, err)
		}
	}
}

// requirePermissionFaults skips permission-bit tests when running as root,
// where chmod cannot deny access. All other harness modes work as root.
func requirePermissionFaults(t *testing.T) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("permission-bit filesystem faults require a non-root user")
	}
}

func (h *fsFaultHarness) mustParent(path string) {
	h.t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		h.t.Fatalf("fs fault harness: create parent of %s: %v", path, err)
	}
}

func faultHiddenPath(path string) string { return path + ".fsfault-backup" }

func preserveExisting(path string) (hidden string, had bool, err error) {
	hidden = faultHiddenPath(path)
	if err := os.RemoveAll(hidden); err != nil {
		return "", false, err
	}
	if _, statErr := os.Lstat(path); statErr == nil {
		if err := os.Rename(path, hidden); err != nil {
			return "", false, err
		}
		return hidden, true, nil
	} else if !os.IsNotExist(statErr) {
		return "", false, statErr
	}
	return hidden, false, nil
}

func restorePreserved(path, hidden string, had bool) error {
	if err := os.RemoveAll(path); err != nil {
		return err
	}
	if had {
		return os.Rename(hidden, path)
	}
	return nil
}

// UnavailableDir makes path unavailable as a directory by placing a regular
// file there. Existing tree/content is preserved and restored on release.
func (h *fsFaultHarness) UnavailableDir(path string) *faultRestore {
	h.t.Helper()
	path = filepath.Clean(path)
	h.mustParent(path)
	hidden, had, err := preserveExisting(path)
	if err != nil {
		h.t.Fatalf("fs fault harness: preserve %s: %v", path, err)
	}
	if err := os.WriteFile(path, []byte("fs fault: unavailable directory\n"), 0o644); err != nil {
		_ = restorePreserved(path, hidden, had)
		h.t.Fatalf("fs fault harness: block %s: %v", path, err)
	}
	if err := os.Mkdir(filepath.Join(path, "probe"), 0o755); err == nil {
		_ = os.Remove(filepath.Join(path, "probe"))
		_ = restorePreserved(path, hidden, had)
		h.t.Fatalf("fs fault harness: %s is still usable as a directory", path)
	}
	return h.register(func() error { return restorePreserved(path, hidden, had) })
}

func (h *fsFaultHarness) chmodMode(path string, clear os.FileMode) *faultRestore {
	h.t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		h.t.Fatalf("fs fault harness: stat %s: %v", path, err)
	}
	old := info.Mode().Perm()
	next := old &^ clear
	if next == old {
		h.t.Fatalf("fs fault harness: mode %o of %s cannot clear %o", old, path, clear)
	}
	if err := os.Chmod(path, next); err != nil {
		h.t.Fatalf("fs fault harness: chmod %s: %v", path, err)
	}
	return h.register(func() error { return os.Chmod(path, old) })
}

// DenyWrite clears write permission bits on path (a directory or file),
// producing EACCES for non-root writes/creates inside it.
func (h *fsFaultHarness) DenyWrite(path string) *faultRestore {
	h.t.Helper()
	if os.Geteuid() == 0 {
		h.t.Fatalf("fs fault harness: DenyWrite requires a non-root user")
	}
	return h.chmodMode(path, 0o222)
}

// DenyRead clears read permission bits on path (a directory or file),
// producing EACCES for non-root reads/listings.
func (h *fsFaultHarness) DenyRead(path string) *faultRestore {
	h.t.Helper()
	if os.Geteuid() == 0 {
		h.t.Fatalf("fs fault harness: DenyRead requires a non-root user")
	}
	return h.chmodMode(path, 0o444)
}

// UnreadableMetadata preserves the file at path and puts a directory at
// path instead, so os.ReadFile/decoders fail with EISDIR regardless of user.
func (h *fsFaultHarness) UnreadableMetadata(path string) *faultRestore {
	h.t.Helper()
	path = filepath.Clean(path)
	h.mustParent(path)
	hidden, had, err := preserveExisting(path)
	if err != nil {
		h.t.Fatalf("fs fault harness: preserve %s: %v", path, err)
	}
	if err := os.Mkdir(path, 0o755); err != nil {
		_ = restorePreserved(path, hidden, had)
		h.t.Fatalf("fs fault harness: make metadata unreadable %s: %v", path, err)
	}
	if _, err := os.ReadFile(path); err == nil {
		_ = restorePreserved(path, hidden, had)
		h.t.Fatalf("fs fault harness: %s is still readable as a file", path)
	}
	return h.register(func() error { return restorePreserved(path, hidden, had) })
}

// BlockRename makes renaming onto target fail by ensuring target is a
// non-empty directory. Existing target content is preserved for release.
func (h *fsFaultHarness) BlockRename(target string) *faultRestore {
	h.t.Helper()
	target = filepath.Clean(target)
	h.mustParent(target)
	hidden, had, err := preserveExisting(target)
	if err != nil {
		h.t.Fatalf("fs fault harness: preserve rename target %s: %v", target, err)
	}
	if err := os.Mkdir(target, 0o755); err != nil {
		_ = restorePreserved(target, hidden, had)
		h.t.Fatalf("fs fault harness: block rename target %s: %v", target, err)
	}
	if err := os.WriteFile(filepath.Join(target, ".blocker"), []byte("blocked\n"), 0o644); err != nil {
		_ = restorePreserved(target, hidden, had)
		h.t.Fatalf("fs fault harness: populate rename blocker %s: %v", target, err)
	}
	// Prove the target now refuses a file rename.
	probe, err := os.CreateTemp(filepath.Dir(target), ".fsfault-rename-probe-*")
	if err != nil {
		_ = restorePreserved(target, hidden, had)
		h.t.Fatalf("fs fault harness: rename probe temp: %v", err)
	}
	probeName := probe.Name()
	_ = probe.Close()
	renameErr := os.Rename(probeName, target)
	_ = os.Remove(probeName)
	if renameErr == nil {
		_ = restorePreserved(target, hidden, had)
		h.t.Fatalf("fs fault harness: rename onto blocked target %s succeeded", target)
	}
	return h.register(func() error { return restorePreserved(target, hidden, had) })
}

// LeaveInterruptedWrite writes only a truncated prefix of full at path,
// modeling a process stopped before its atomic rename. Existing path content
// is restored on release; otherwise path is removed.
func (h *fsFaultHarness) LeaveInterruptedWrite(path string, full []byte) *faultRestore {
	h.t.Helper()
	path = filepath.Clean(path)
	h.mustParent(path)
	hidden, had, err := preserveExisting(path)
	if err != nil {
		h.t.Fatalf("fs fault harness: preserve %s: %v", path, err)
	}
	prefix := len(full) / 2
	if len(full) > 0 && prefix == len(full) {
		prefix = len(full) - 1
	}
	if err := os.WriteFile(path, full[:prefix], 0o644); err != nil {
		_ = restorePreserved(path, hidden, had)
		h.t.Fatalf("fs fault harness: leave partial write at %s: %v", path, err)
	}
	return h.register(func() error { return restorePreserved(path, hidden, had) })
}

// faultWriter writes at most limit bytes and then returns err. A write that
// crosses the limit returns a short count together with err, matching a
// short/ENOSPC-like filesystem write.
type faultWriter struct {
	dst       io.Writer
	remaining int64
	err       error
	written   int64
}

func newFaultWriter(dst io.Writer, limit int64, err error) *faultWriter {
	if limit < 0 {
		limit = 0
	}
	if err == nil {
		err = errFaultInterrupted
	}
	return &faultWriter{dst: dst, remaining: limit, err: err}
}

func newENOSPCWriter(dst io.Writer, limit int64) *faultWriter {
	return newFaultWriter(dst, limit, syscall.ENOSPC)
}

func newShortWriter(dst io.Writer, limit int64) *faultWriter {
	return newFaultWriter(dst, limit, io.ErrShortWrite)
}

func newInterruptedWriter(dst io.Writer, limit int64) *faultWriter {
	return newFaultWriter(dst, limit, errFaultInterrupted)
}

func (w *faultWriter) Write(p []byte) (int, error) {
	if w.remaining <= 0 {
		return 0, w.err
	}
	if int64(len(p)) <= w.remaining {
		n, err := w.dst.Write(p)
		w.remaining -= int64(n)
		w.written += int64(n)
		return n, err
	}
	allowed := int(w.remaining)
	if allowed > 0 {
		n, err := w.dst.Write(p[:allowed])
		w.remaining -= int64(n)
		w.written += int64(n)
		if err != nil {
			return n, err
		}
		return n, w.err
	}
	return 0, w.err
}

func (w *faultWriter) Written() int64 { return w.written }

// faultHTTPWriter wraps an http.ResponseWriter with a faultWriter so a
// streaming response (backup) can fail mid-transfer deterministically.
type faultHTTPWriter struct {
	dst http.ResponseWriter
	fw  *faultWriter
}

func newFaultHTTPWriter(dst http.ResponseWriter, limit int64, err error) *faultHTTPWriter {
	return &faultHTTPWriter{dst: dst, fw: newFaultWriter(dst, limit, err)}
}

func (w *faultHTTPWriter) Header() http.Header         { return w.dst.Header() }
func (w *faultHTTPWriter) WriteHeader(code int)        { w.dst.WriteHeader(code) }
func (w *faultHTTPWriter) Write(p []byte) (int, error) { return w.fw.Write(p) }
func (w *faultHTTPWriter) Written() int64              { return w.fw.Written() }
