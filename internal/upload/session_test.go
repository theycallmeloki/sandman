package upload_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"sandman/internal/upload"
)

func TestSessionMetadataRoundTripPreservesDiskFormat(t *testing.T) {
	dir := t.TempDir()
	m := &upload.Manager{}
	h := m.Handle("sess-1", dir)
	size := int64(5)
	h.Lock()
	h.SetMeta(upload.Meta{
		ID:                 "sess-1",
		CommitID:           "cm-1",
		Path:               "data.bin",
		Size:               &size,
		SHA256:             "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		Append:             true,
		Received:           2,
		Complete:           true,
		Chunks:             []upload.ChunkDigest{{Offset: 0, Size: 2, SHA256: "bbbb"}},
		CreatedAt:          "2026-01-01T00:00:00Z",
		UpdatedAt:          "2026-01-01T00:01:00Z",
		CompletionOpID:     "upl-1",
		CompletionPrepared: true,
		PreparedSHA256:     "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		PreparedSize:       5,
		PreparedOverwrite:  true,
	})
	if err := h.SaveLocked(); err != nil {
		h.Unlock()
		t.Fatalf("save metadata: %v", err)
	}
	h.Unlock()

	want := `{"id":"sess-1","commitId":"cm-1","path":"data.bin","size":5,"sha256":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","append":true,"received":2,"complete":true,"chunks":[{"offset":0,"size":2,"sha256":"bbbb"}],"createdAt":"2026-01-01T00:00:00Z","updatedAt":"2026-01-01T00:01:00Z","completionOpId":"upl-1","completionPrepared":true,"preparedSha256":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","preparedSize":5,"preparedOverwrite":true}`
	raw, err := os.ReadFile(filepath.Join(dir, "sess-1.json"))
	if err != nil {
		t.Fatalf("read metadata: %v", err)
	}
	if string(raw) != want {
		t.Fatalf("metadata format changed:\n got: %s\nwant: %s", raw, want)
	}

	// A fresh manager/session reloads the durable session and view.
	restarted := &upload.Manager{}
	h2 := restarted.Handle("sess-1", dir)
	h2.Lock()
	if !h2.LoadLocked() {
		h2.Unlock()
		t.Fatal("restart did not load session metadata")
	}
	meta := *h2.Meta()
	view := meta.View()
	h2.Unlock()
	if meta.CommitID != "cm-1" || meta.Received != 2 || !meta.Complete || len(meta.Chunks) != 1 {
		t.Fatalf("loaded metadata = %+v", meta)
	}
	if view.CompletionState != upload.CompletionApplied || view.ExpiresAt != "2026-01-02T00:01:00Z" {
		t.Fatalf("view = %+v", view)
	}

	// Wrong-id metadata is not accepted as this session.
	other := &upload.Manager{}
	h3 := other.Handle("sess-2", dir)
	if err := os.WriteFile(filepath.Join(dir, "sess-2.json"), raw, 0o644); err != nil {
		t.Fatalf("write mismatched metadata: %v", err)
	}
	h3.Lock()
	if h3.LoadLocked() {
		h3.Unlock()
		t.Fatal("loaded metadata with mismatched id")
	}
	h3.Unlock()
}

func TestPrepareAndAckCompletionTransitions(t *testing.T) {
	dir := t.TempDir()
	m := &upload.Manager{}
	h := m.Handle("prep", dir)
	h.Lock()
	defer h.Unlock()
	h.SetMeta(upload.Meta{
		ID:        "prep",
		CommitID:  "cm-1",
		Path:      "a.bin",
		Received:  3,
		CreatedAt: "2026-01-01T00:00:00Z",
		UpdatedAt: "2026-01-01T00:00:00Z",
	})
	if err := h.SaveLocked(); err != nil {
		t.Fatal(err)
	}
	if err := h.PrepareCompletionLocked("deadbeef", 3, true); err != nil {
		t.Fatalf("prepare: %v", err)
	}
	meta := *h.Meta()
	if meta.CompletionOpID == "" || !meta.CompletionPrepared || meta.PreparedSHA256 != "deadbeef" ||
		meta.PreparedSize != 3 || !meta.PreparedOverwrite || meta.Complete {
		t.Fatalf("prepared metadata = %+v", meta)
	}
	opID := meta.CompletionOpID

	// Preparing again reuses the durable operation id.
	if err := h.PrepareCompletionLocked("deadbeef", 3, true); err != nil {
		t.Fatalf("re-prepare: %v", err)
	}
	if got := h.Meta().CompletionOpID; got != opID {
		t.Fatalf("completion op id changed: %q -> %q", opID, got)
	}

	if err := h.AckCompletionLocked("deadbeef", 3); err != nil {
		t.Fatalf("ack: %v", err)
	}
	meta = *h.Meta()
	if !meta.Complete || meta.CompletionPrepared || meta.PreparedSHA256 != "" ||
		meta.PreparedSize != 0 || meta.PreparedOverwrite || meta.SHA256 != "deadbeef" ||
		meta.Received != 3 || meta.Size == nil || *meta.Size != 3 {
		t.Fatalf("acked metadata = %+v", meta)
	}
	if meta.CompletionOpID != opID {
		t.Fatalf("ack changed completion op id: %q -> %q", opID, meta.CompletionOpID)
	}

	// The acknowledged state is durable.
	restarted := &upload.Manager{}
	h2 := restarted.Handle("prep", dir)
	h2.Lock()
	defer h2.Unlock()
	if !h2.LoadLocked() {
		t.Fatal("restart did not load acknowledged metadata")
	}
	if got := *h2.Meta(); !got.Complete || got.SHA256 != "deadbeef" || got.PreparedSHA256 != "" {
		t.Fatalf("reloaded metadata = %+v", got)
	}
}

func TestCompletionSaveFailureLeavesMetadataUnchanged(t *testing.T) {
	dir := t.TempDir()
	m := &upload.Manager{}
	h := m.Handle("fail", dir)
	h.Lock()
	defer h.Unlock()
	h.SetMeta(upload.Meta{
		ID:        "fail",
		CommitID:  "cm-1",
		Path:      "a.bin",
		Received:  3,
		CreatedAt: "2026-01-01T00:00:00Z",
		UpdatedAt: "2026-01-01T00:00:00Z",
	})
	if err := h.SaveLocked(); err != nil {
		t.Fatal(err)
	}
	blocked := h.MetaPath() + ".tmp"
	if err := os.Mkdir(blocked, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := h.PrepareCompletionLocked("deadbeef", 3, false); err == nil {
		t.Fatal("prepare succeeded with blocked metadata temp path")
	}
	if meta := h.Meta(); meta.CompletionPrepared || meta.CompletionOpID != "" {
		t.Fatalf("failed prepare mutated metadata: %+v", meta)
	}

	if err := os.Remove(blocked); err != nil {
		t.Fatal(err)
	}
	if err := h.PrepareCompletionLocked("deadbeef", 3, false); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(blocked, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := h.AckCompletionLocked("deadbeef", 3); err == nil {
		t.Fatal("ack succeeded with blocked metadata temp path")
	}
	meta := h.Meta()
	if meta.Complete || !meta.CompletionPrepared || meta.PreparedSHA256 != "deadbeef" {
		t.Fatalf("failed ack mutated metadata: %+v", meta)
	}
	raw, err := os.ReadFile(h.MetaPath())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"completionPrepared":true`) || strings.Contains(string(raw), `"complete":true`) {
		t.Fatalf("durable metadata after failed ack = %s", raw)
	}
}

func TestSessionExpiryAndCleanup(t *testing.T) {
	dir := t.TempDir()
	m := &upload.Manager{}
	old := time.Now().UTC().Add(-upload.SessionTTL - time.Hour).Format(time.RFC3339Nano)
	fresh := time.Now().UTC().Format(time.RFC3339Nano)
	for _, tc := range []struct {
		id        string
		updatedAt string
	}{
		{"old", old},
		{"new", fresh},
	} {
		h := m.Handle(tc.id, dir)
		h.Lock()
		h.SetMeta(upload.Meta{ID: tc.id, CommitID: "cm", Path: tc.id + ".bin", CreatedAt: tc.updatedAt, UpdatedAt: tc.updatedAt})
		if err := h.SaveLocked(); err != nil {
			h.Unlock()
			t.Fatal(err)
		}
		if err := os.WriteFile(h.PartPath(), []byte("part"), 0o644); err != nil {
			h.Unlock()
			t.Fatal(err)
		}
		if got := h.ExpiredLocked(time.Now().UTC()); got != (tc.id == "old") {
			h.Unlock()
			t.Fatalf("ExpiredLocked(%s) = %t", tc.id, got)
		}
		h.Unlock()
	}
	orphan := filepath.Join(dir, "orphan.part")
	if err := os.WriteFile(orphan, []byte("orphan"), 0o644); err != nil {
		t.Fatal(err)
	}
	oldTime := time.Now().Add(-upload.SessionTTL - time.Hour)
	if err := os.Chtimes(orphan, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}

	if removed := m.CleanupExpired(dir, time.Now().UTC()); removed != 1 {
		t.Fatalf("CleanupExpired removed %d, want 1 orphan part", removed)
	}
	if _, err := os.Stat(filepath.Join(dir, "old.json")); !os.IsNotExist(err) {
		t.Fatalf("expired metadata survived: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "old.part")); !os.IsNotExist(err) {
		t.Fatalf("expired part survived: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "new.json")); err != nil {
		t.Fatalf("active metadata removed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "new.part")); err != nil {
		t.Fatalf("active part removed: %v", err)
	}
	if _, err := os.Stat(orphan); !os.IsNotExist(err) {
		t.Fatalf("orphan part survived: %v", err)
	}
}
