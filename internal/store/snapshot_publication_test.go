package store

import (
	"os"
	"path/filepath"
	"slices"
	"sort"
	"testing"

	"sandman/client"
)

// mustStartCommit starts a commit and fails the test on error.
func mustStartCommit(t *testing.T, s *Store, repo, branch string) client.Commit {
	t.Helper()
	cm, err := s.StartCommit(repo, branch, "")
	if err != nil {
		t.Fatalf("start commit on %s/%s: %v", repo, branch, err)
	}
	return cm
}

// mustFinishCommit finishes a commit and fails the test on error.
func mustFinishCommit(t *testing.T, s *Store, id string) client.Commit {
	t.Helper()
	cm, err := s.FinishCommit(id, "", false)
	if err != nil {
		t.Fatalf("finish commit %s: %v", id, err)
	}
	return cm
}

// mustResolveView resolves a commit's view and fails the test on error.
func mustResolveView(t *testing.T, s *Store, id string) map[string]ViewEntry {
	t.Helper()
	view, err := s.ResolveViewByID(id)
	if err != nil {
		t.Fatalf("resolve view of %s: %v", id, err)
	}
	return view
}

// blobFiles lists the store's stored object files, sorted, so a test can
// assert that a publish added no new content.
func blobFiles(t *testing.T, dir string) []string {
	t.Helper()
	root := filepath.Join(dir, ".objects")
	var out []string
	err := filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			out = append(out, p)
		}
		return nil
	})
	if err != nil && !os.IsNotExist(err) {
		t.Fatalf("walk blobs: %v", err)
	}
	sort.Strings(out)
	return out
}

// TestPublishViewAddsReplacesDeletesNested pins the primitive's full view
// semantics: the open commit ends with exactly the source view — new paths
// added, differing paths replaced (not appended), source-absent paths
// tombstoned, and nested paths carried through unchanged.
func TestPublishViewAddsReplacesDeletesNested(t *testing.T) {
	s := New(t.TempDir())
	const repo = "repo"

	base := mustStartCommit(t, s, repo, "dest")
	for p, data := range map[string]string{
		"stale.txt":     "old",
		"replace.txt":   "v1",
		"keep.txt":      "keep",
		"dir/old.txt":   "old-nested",
		"gone/deep.txt": "deep-old",
	} {
		if err := s.OverwriteFile(base.ID, p, []byte(data)); err != nil {
			t.Fatalf("write %s: %v", p, err)
		}
	}
	mustFinishCommit(t, s, base.ID)

	src := mustStartCommit(t, s, repo, "source")
	for p, data := range map[string]string{
		"added.txt":      "new",
		"replace.txt":    "v2",
		"keep.txt":       "keep",
		"dir/new.txt":    "nested-new",
		"dir/deep/b.txt": "nested-deep",
	} {
		if err := s.OverwriteFile(src.ID, p, []byte(data)); err != nil {
			t.Fatalf("write source %s: %v", p, err)
		}
	}
	srcDone := mustFinishCommit(t, s, src.ID)
	want := mustResolveView(t, s, srcDone.ID)

	dst := mustStartCommit(t, s, repo, "dest")
	if err := s.PublishView(dst.ID, want); err != nil {
		t.Fatalf("publish view: %v", err)
	}
	dstDone := mustFinishCommit(t, s, dst.ID)

	got := mustResolveView(t, s, dstDone.ID)
	if len(got) != len(want) {
		gotPaths, wantPaths := make([]string, 0, len(got)), make([]string, 0, len(want))
		for p := range got {
			gotPaths = append(gotPaths, p)
		}
		for p := range want {
			wantPaths = append(wantPaths, p)
		}
		sort.Strings(gotPaths)
		sort.Strings(wantPaths)
		t.Fatalf("published view has %v, want %v", gotPaths, wantPaths)
	}
	for p, we := range want {
		ge, ok := got[p]
		if !ok {
			t.Fatalf("published view is missing %q", p)
		}
		gb, err := ge.Bytes(s)
		if err != nil {
			t.Fatalf("read published %q: %v", p, err)
		}
		wb, err := we.Bytes(s)
		if err != nil {
			t.Fatalf("read source %q: %v", p, err)
		}
		if string(gb) != string(wb) {
			t.Fatalf("published %q = %q, want source %q", p, gb, wb)
		}
		if !slices.Equal(ge.Parts(), we.Parts()) {
			t.Fatalf("published %q parts = %+v, want the source's own parts %+v", p, ge.Parts(), we.Parts())
		}
	}
	for _, gone := range []string{"stale.txt", "dir/old.txt", "gone/deep.txt"} {
		if _, err := s.GetFile(dstDone.ID, gone); err == nil {
			t.Fatalf("published view still exposes source-absent path %q", gone)
		}
	}
	// replacement must not retain the old content as an appended segment
	if b, err := s.GetFile(dstDone.ID, "replace.txt"); err != nil || string(b) != "v2" {
		t.Fatalf("replace.txt = %q, %v; want %q", b, err, "v2")
	}
}

// TestPublishViewReusesBlobParts pins publication by reference: a source
// path accumulated from several writes becomes several destination ops
// carrying the source's own blob SHAs, and no new object is written (a
// read-and-rewrite implementation would store the concatenated bytes as
// one new blob).
func TestPublishViewReusesBlobParts(t *testing.T) {
	dir := t.TempDir()
	s := New(dir)
	const repo = "repo"

	src := mustStartCommit(t, s, repo, "src")
	if err := s.PutFile(src.ID, "data.txt", []byte("part-one")); err != nil {
		t.Fatalf("append part one: %v", err)
	}
	if err := s.PutFile(src.ID, "data.txt", []byte("-part-two")); err != nil {
		t.Fatalf("append part two: %v", err)
	}
	srcDone := mustFinishCommit(t, s, src.ID)
	srcView := mustResolveView(t, s, srcDone.ID)
	srcParts := srcView["data.txt"].Parts()
	if len(srcParts) != 2 {
		t.Fatalf("fixture: source parts = %+v, want two accumulated parts", srcParts)
	}

	base := mustStartCommit(t, s, repo, "dst")
	if err := s.PutFile(base.ID, "data.txt", []byte("prior")); err != nil {
		t.Fatalf("write prior: %v", err)
	}
	if err := s.PutFile(base.ID, "data.txt", []byte("-prior")); err != nil {
		t.Fatalf("append prior: %v", err)
	}
	mustFinishCommit(t, s, base.ID)

	dst := mustStartCommit(t, s, repo, "dst")
	before := blobFiles(t, s.Dir())
	if err := s.PublishView(dst.ID, srcView); err != nil {
		t.Fatalf("publish view: %v", err)
	}
	if after := blobFiles(t, s.Dir()); !slices.Equal(before, after) {
		t.Fatalf("publish wrote blobs: before %v, after %v", before, after)
	}

	rec, err := s.LoadCommitByID(dst.ID)
	if err != nil {
		t.Fatalf("load published commit: %v", err)
	}
	var ops []fileOp
	for _, op := range rec.Ops {
		if op.Path == "data.txt" {
			ops = append(ops, op)
		}
	}
	if len(ops) != len(srcParts) {
		t.Fatalf("published data.txt in %d ops %+v, want one per source part (%d)", len(ops), ops, len(srcParts))
	}
	for i, op := range ops {
		if op.SHA != srcParts[i].SHA || op.Size != srcParts[i].Size {
			t.Fatalf("op %d = sha %s size %d, want source part sha %s size %d",
				i, op.SHA, op.Size, srcParts[i].SHA, srcParts[i].Size)
		}
		if wantOverwrite := i == 0; op.Overwrite != wantOverwrite {
			t.Fatalf("op %d overwrite = %v, want %v (only the first part resets inherited content)",
				i, op.Overwrite, wantOverwrite)
		}
		if op.Delete {
			t.Fatalf("op %d is a delete; want a content op", i)
		}
	}

	dstDone := mustFinishCommit(t, s, dst.ID)
	if b, err := s.GetFile(dstDone.ID, "data.txt"); err != nil || string(b) != "part-one-part-two" {
		t.Fatalf("published data.txt = %q, %v; want %q", b, err, "part-one-part-two")
	}
}

// TestPublishViewUnchangedViewAddsNoOps pins the idempotent republish: when
// a path already holds exactly the source content, the publish records no
// op for it, and a fully unchanged source adds no ops at all.
func TestPublishViewUnchangedViewAddsNoOps(t *testing.T) {
	s := New(t.TempDir())
	const repo = "repo"

	src := mustStartCommit(t, s, repo, "src")
	if err := s.PutFile(src.ID, "nested/data.txt", []byte("one")); err != nil {
		t.Fatalf("append one: %v", err)
	}
	if err := s.PutFile(src.ID, "nested/data.txt", []byte("-two")); err != nil {
		t.Fatalf("append two: %v", err)
	}
	srcDone := mustFinishCommit(t, s, src.ID)
	srcView := mustResolveView(t, s, srcDone.ID)

	first := mustStartCommit(t, s, repo, "acc")
	if err := s.PublishView(first.ID, srcView); err != nil {
		t.Fatalf("first publish: %v", err)
	}
	mustFinishCommit(t, s, first.ID)
	firstView := mustResolveView(t, s, first.ID)

	second := mustStartCommit(t, s, repo, "acc")
	if err := s.PublishView(second.ID, srcView); err != nil {
		t.Fatalf("second publish: %v", err)
	}
	rec, err := s.LoadCommitByID(second.ID)
	if err != nil {
		t.Fatalf("load second commit: %v", err)
	}
	if len(rec.Ops) != 0 {
		t.Fatalf("republishing an unchanged view added %d ops: %+v", len(rec.Ops), rec.Ops)
	}
	mustFinishCommit(t, s, second.ID)

	got := mustResolveView(t, s, second.ID)
	if !slices.Equal(got["nested/data.txt"].Parts(), firstView["nested/data.txt"].Parts()) {
		t.Fatalf("unchanged publish altered nested/data.txt parts: %+v, want %+v",
			got["nested/data.txt"].Parts(), firstView["nested/data.txt"].Parts())
	}
}
