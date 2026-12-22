package provenance

import (
	"os"
	"path/filepath"
	"testing"
)

func writeProducerJob(t *testing.T, dir, content string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "job.json"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestReadCorruptProducerHint(t *testing.T) {
	t.Run("reads output commit and identity from readable JSON", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "job-1")
		writeProducerJob(t, dir, `{"id":"job-1","pipeline":"p","outputCommit":"c1","unrelated":{"decoded":false}}`)
		commit, cp, ok := ReadCorruptProducerHint(dir, "dir-id")
		if !ok || commit != "c1" || cp.ID != "job-1" || cp.Pipeline != "p" {
			t.Fatalf("ReadCorruptProducerHint = (%q, %+v, %v), want (c1, job-1/p, true)", commit, cp, ok)
		}
	})
	t.Run("falls back to directory id", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "job-2")
		writeProducerJob(t, dir, `{"pipeline":"p","outputCommit":"c2"}`)
		commit, cp, ok := ReadCorruptProducerHint(dir, "dir-id")
		if !ok || commit != "c2" || cp.ID != "dir-id" {
			t.Fatalf("ReadCorruptProducerHint = (%q, %+v, %v), want (c2, dir-id, true)", commit, cp, ok)
		}
	})
	t.Run("missing file is not a hint", func(t *testing.T) {
		if _, _, ok := ReadCorruptProducerHint(filepath.Join(t.TempDir(), "missing"), "dir-id"); ok {
			t.Fatal("missing job record attributed to a commit")
		}
	})
	t.Run("malformed JSON is not a hint", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "job-3")
		writeProducerJob(t, dir, `{"outputCommit":`)
		if _, _, ok := ReadCorruptProducerHint(dir, "dir-id"); ok {
			t.Fatal("malformed record attributed to a commit")
		}
	})
	t.Run("missing output commit is not a hint", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "job-4")
		writeProducerJob(t, dir, `{"id":"job-4","pipeline":"p"}`)
		if _, _, ok := ReadCorruptProducerHint(dir, "dir-id"); ok {
			t.Fatal("record without output commit attributed to a commit")
		}
	})
}
