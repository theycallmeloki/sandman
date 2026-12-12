package main

import (
	"os"
	"path/filepath"
	"slices"
	"sort"
	"testing"

	"sandman/client"
	"sandman/internal/store"
)

// TestSizeTriggerPublishesSnapshotByReference pins fireOnce's use of the
// store's publication primitive: one firing publishes the source view
// (additions, replacements, deletions, nested paths) onto the accumulation
// branch without rewriting content — every blob it references already
// exists, so no object file is added.
func TestSizeTriggerPublishesSnapshotByReference(t *testing.T) {
	dir := t.TempDir()
	st := store.New(dir)
	d := &daemon{state: dir, store: st, name: "test"}
	in := client.Input{Repo: "src", Branch: "master"}
	const accBranch = "pipe-0"

	commit := func(ops func(commitID string)) client.Commit {
		t.Helper()
		cm, err := st.StartCommit("src", "master", "")
		if err != nil {
			t.Fatalf("start source commit: %v", err)
		}
		ops(cm.ID)
		fin, err := st.FinishCommit(cm.ID, "", false)
		if err != nil {
			t.Fatalf("finish source commit: %v", err)
		}
		return fin
	}
	write := func(id, p, content string) {
		t.Helper()
		if err := st.OverwriteFile(id, p, []byte(content)); err != nil {
			t.Fatalf("write %s: %v", p, err)
		}
	}

	first := commit(func(id string) {
		write(id, "nested/a.txt", "alpha")
		write(id, "top.txt", "one")
		write(id, "keep.txt", "k")
	})
	if err := d.fireOnce("pipe", accBranch, in, first); err != nil {
		t.Fatalf("first firing: %v", err)
	}

	head, err := st.HeadCommitRec("src", accBranch)
	if err != nil {
		t.Fatalf("accumulation head after first firing: %v", err)
	}
	if b, err := st.GetFile(head.ID, "nested/a.txt"); err != nil || string(b) != "alpha" {
		t.Fatalf("first firing nested/a.txt = %q, %v; want %q", b, err, "alpha")
	}

	second := commit(func(id string) {
		write(id, "nested/a.txt", "alpha2")
		if err := st.DeleteFile(id, "top.txt"); err != nil {
			t.Fatalf("delete top.txt: %v", err)
		}
		write(id, "nested/deep/b.txt", "beta")
		write(id, "keep.txt", "k")
	})

	// Every blob the second snapshot needs was written by the source commit;
	// publishing it by reference must add none.
	before := objectFiles(t, dir)
	if err := d.fireOnce("pipe", accBranch, in, second); err != nil {
		t.Fatalf("second firing: %v", err)
	}
	if after := objectFiles(t, dir); !slices.Equal(before, after) {
		t.Fatalf("firing rewrote content: objects before %v, after %v", before, after)
	}

	head, err = st.HeadCommitRec("src", accBranch)
	if err != nil {
		t.Fatalf("accumulation head after second firing: %v", err)
	}
	for p, want := range map[string]string{
		"nested/a.txt":      "alpha2",
		"nested/deep/b.txt": "beta",
		"keep.txt":          "k",
	} {
		b, err := st.GetFile(head.ID, p)
		if err != nil {
			t.Fatalf("accumulation head missing %q: %v", p, err)
		}
		if string(b) != want {
			t.Fatalf("accumulation head %q = %q, want %q", p, b, want)
		}
	}
	if _, err := st.GetFile(head.ID, "top.txt"); err == nil {
		t.Fatal("accumulation head still exposes source-deleted path top.txt")
	}
}

// objectFiles lists the store's stored blobs, sorted.
func objectFiles(t *testing.T, stateDir string) []string {
	t.Helper()
	root := filepath.Join(stateDir, "repos", ".objects")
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
		t.Fatalf("walk objects: %v", err)
	}
	sort.Strings(out)
	return out
}
