package main

import (
	"bytes"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// TestFSFaultHarnessModesAndCleanup proves every harness injection mode is
// deterministic and its release restores the original directory/tree/mode.
func TestFSFaultHarnessModesAndCleanup(t *testing.T) {
	t.Run("unavailable-dir", func(t *testing.T) {
		root := t.TempDir()
		h := newFSFaultHarness(t)
		dir := filepath.Join(root, "state", "jobs")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		marker := filepath.Join(dir, "job.json")
		if err := os.WriteFile(marker, []byte("keep"), 0o644); err != nil {
			t.Fatal(err)
		}

		r := h.UnavailableDir(dir)
		if err := os.Mkdir(filepath.Join(dir, "child"), 0o755); err == nil {
			t.Fatal("child directory created under unavailable dir")
		}
		if _, err := os.Stat(marker); err == nil {
			t.Fatal("original child remained visible through the placeholder file")
		}
		if err := r.Release(); err != nil {
			t.Fatalf("release unavailable dir: %v", err)
		}
		if err := r.Release(); err != nil {
			t.Fatalf("second release must be idempotent: %v", err)
		}
		got, err := os.ReadFile(marker)
		if err != nil || string(got) != "keep" {
			t.Fatalf("restored marker = %q (err %v), want keep", got, err)
		}
		if err := os.Mkdir(filepath.Join(dir, "child"), 0o755); err != nil {
			t.Fatalf("restored dir is not usable: %v", err)
		}
	})

	t.Run("write-permission", func(t *testing.T) {
		requirePermissionFaults(t)
		root := t.TempDir()
		h := newFSFaultHarness(t)
		dir := filepath.Join(root, "readonly")
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		r := h.DenyWrite(dir)
		err := os.WriteFile(filepath.Join(dir, "new"), []byte("x"), 0o644)
		if !errors.Is(err, fs.ErrPermission) {
			t.Fatalf("write error = %v, want permission denied", err)
		}
		if err := r.Release(); err != nil {
			t.Fatalf("release write deny: %v", err)
		}
		if err := os.WriteFile(filepath.Join(dir, "new"), []byte("x"), 0o644); err != nil {
			t.Fatalf("write after release: %v", err)
		}
	})

	t.Run("read-permission", func(t *testing.T) {
		requirePermissionFaults(t)
		root := t.TempDir()
		h := newFSFaultHarness(t)
		path := filepath.Join(root, "meta.json")
		if err := os.WriteFile(path, []byte(`{"ok":true}`), 0o644); err != nil {
			t.Fatal(err)
		}
		r := h.DenyRead(path)
		if _, err := os.ReadFile(path); !errors.Is(err, fs.ErrPermission) {
			t.Fatalf("read error = %v, want permission denied", err)
		}
		if err := r.Release(); err != nil {
			t.Fatalf("release read deny: %v", err)
		}
		got, err := os.ReadFile(path)
		if err != nil || string(got) != `{"ok":true}` {
			t.Fatalf("restored metadata = %q (err %v)", got, err)
		}
	})

	t.Run("failed-rename", func(t *testing.T) {
		root := t.TempDir()
		h := newFSFaultHarness(t)
		target := filepath.Join(root, "000000.json")
		r := h.BlockRename(target)
		src := filepath.Join(root, "src.json")
		if err := os.WriteFile(src, []byte("new"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(src, target); err == nil {
			t.Fatal("rename onto blocked target succeeded")
		}
		if err := r.Release(); err != nil {
			t.Fatalf("release rename blocker: %v", err)
		}
		if _, err := os.Stat(target); !os.IsNotExist(err) {
			t.Fatalf("blocked target still exists after release: %v", err)
		}
		if err := os.Rename(src, target); err != nil {
			t.Fatalf("rename after release: %v", err)
		}

		// Existing target content is preserved across the block.
		existing := filepath.Join(root, "existing.json")
		if err := os.WriteFile(existing, []byte("original"), 0o644); err != nil {
			t.Fatal(err)
		}
		r2 := h.BlockRename(existing)
		tmp := filepath.Join(root, "other.json")
		if err := os.WriteFile(tmp, []byte("replacement"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(tmp, existing); err == nil {
			t.Fatal("rename onto existing blocked target succeeded")
		}
		if err := r2.Release(); err != nil {
			t.Fatalf("release existing rename blocker: %v", err)
		}
		got, err := os.ReadFile(existing)
		if err != nil || string(got) != "original" {
			t.Fatalf("restored existing target = %q (err %v), want original", got, err)
		}
	})

	t.Run("metadata-read-failure", func(t *testing.T) {
		root := t.TempDir()
		h := newFSFaultHarness(t)
		path := filepath.Join(root, "ledger.json")
		if err := os.WriteFile(path, []byte(`{"version":2}`), 0o644); err != nil {
			t.Fatal(err)
		}
		r := h.UnreadableMetadata(path)
		if _, err := os.ReadFile(path); err == nil {
			t.Fatal("metadata remained readable")
		}
		if err := r.Release(); err != nil {
			t.Fatalf("release metadata fault: %v", err)
		}
		got, err := os.ReadFile(path)
		if err != nil || string(got) != `{"version":2}` {
			t.Fatalf("restored metadata = %q (err %v)", got, err)
		}
	})

	t.Run("interrupted-write", func(t *testing.T) {
		root := t.TempDir()
		h := newFSFaultHarness(t)
		path := filepath.Join(root, "op.json.tmp")
		full := []byte("complete-payload")
		r := h.LeaveInterruptedWrite(path, full)
		got, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read partial: %v", err)
		}
		if want := string(full[:len(full)/2]); string(got) != want {
			t.Fatalf("partial bytes = %q, want %q", got, want)
		}
		if err := r.Release(); err != nil {
			t.Fatalf("release interrupted write: %v", err)
		}
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("partial file still exists after release: %v", err)
		}

		existing := filepath.Join(root, "existing.json")
		if err := os.WriteFile(existing, []byte("old"), 0o644); err != nil {
			t.Fatal(err)
		}
		r2 := h.LeaveInterruptedWrite(existing, full)
		if got, err := os.ReadFile(existing); err != nil || len(got) == 0 || len(got) >= len(full) {
			t.Fatalf("existing file partial = %q (err %v)", got, err)
		}
		if err := r2.Release(); err != nil {
			t.Fatalf("release existing partial: %v", err)
		}
		if got, err := os.ReadFile(existing); err != nil || string(got) != "old" {
			t.Fatalf("restored existing = %q (err %v), want old", got, err)
		}
	})

	t.Run("fault-writers", func(t *testing.T) {
		var buf bytes.Buffer
		w := newENOSPCWriter(&buf, 4)
		n, err := w.Write([]byte("abcdef"))
		if n != 4 || !errors.Is(err, syscall.ENOSPC) || buf.String() != "abcd" || w.Written() != 4 {
			t.Fatalf("ENOSPC writer: n=%d err=%v buf=%q written=%d", n, err, buf.String(), w.Written())
		}
		if n, err := w.Write([]byte("x")); n != 0 || !errors.Is(err, syscall.ENOSPC) {
			t.Fatalf("post-limit ENOSPC write: n=%d err=%v", n, err)
		}

		buf.Reset()
		sw := newShortWriter(&buf, 3)
		n, err = sw.Write([]byte("abcdef"))
		if n != 3 || !errors.Is(err, io.ErrShortWrite) || buf.String() != "abc" {
			t.Fatalf("short writer: n=%d err=%v buf=%q", n, err, buf.String())
		}

		buf.Reset()
		iw := newInterruptedWriter(&buf, 2)
		n, err = iw.Write([]byte("abcdef"))
		if n != 2 || !errors.Is(err, errFaultInterrupted) || buf.String() != "ab" {
			t.Fatalf("interrupted writer: n=%d err=%v buf=%q", n, err, buf.String())
		}

		// A write exactly filling the limit succeeds; the next write fails.
		buf.Reset()
		exact := newENOSPCWriter(&buf, 4)
		if n, err := exact.Write([]byte("abcd")); n != 4 || err != nil {
			t.Fatalf("exact-limit write: n=%d err=%v", n, err)
		}
		if n, err := exact.Write([]byte("e")); n != 0 || !errors.Is(err, syscall.ENOSPC) {
			t.Fatalf("write past exact limit: n=%d err=%v", n, err)
		}
	})

	t.Run("cleanup-restores-everything", func(t *testing.T) {
		root := t.TempDir()
		h := newFSFaultHarness(t)
		dir := filepath.Join(root, "dir")
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "f"), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		meta := filepath.Join(root, "meta.json")
		if err := os.WriteFile(meta, []byte("m"), 0o644); err != nil {
			t.Fatal(err)
		}
		_ = h.UnreadableMetadata(meta)
		_ = h.UnavailableDir(dir)
		h.RestoreAll()
		if got, err := os.ReadFile(meta); err != nil || string(got) != "m" {
			t.Fatalf("RestoreAll metadata = %q (err %v)", got, err)
		}
		if got, err := os.ReadFile(filepath.Join(dir, "f")); err != nil || string(got) != "x" {
			t.Fatalf("RestoreAll dir file = %q (err %v)", got, err)
		}
	})
}
