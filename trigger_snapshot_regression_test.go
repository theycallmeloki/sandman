package main

import (
	"testing"

	"sandman/client"
	"sandman/internal/store"
)

// TestSizeTriggerSnapshotReflectsDeletions pins the trigger snapshot's
// deletion semantics: a firing copies the watched branch's resolved view
// onto the accumulation branch, so a path deleted from the source must be
// tombstoned there too — not left readable from the accumulation branch's
// previous firing. Overwriting only the paths that still exist in the
// source view leaves stale files behind.
func TestSizeTriggerSnapshotReflectsDeletions(t *testing.T) {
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

	// first source revision: two files, both accumulated by the first firing
	first := commit(func(id string) {
		if err := st.OverwriteFile(id, "keep.txt", []byte("v1")); err != nil {
			t.Fatalf("write keep.txt: %v", err)
		}
		if err := st.OverwriteFile(id, "gone.txt", []byte("old")); err != nil {
			t.Fatalf("write gone.txt: %v", err)
		}
	})
	if err := d.fireOnce("pipe", accBranch, in, first); err != nil {
		t.Fatalf("first firing: %v", err)
	}

	head, err := st.HeadCommitRec("src", accBranch)
	if err != nil {
		t.Fatalf("accumulation branch head after first firing: %v", err)
	}
	if _, err := st.GetFile(head.ID, "gone.txt"); err != nil {
		t.Fatalf("fixture: gone.txt should be readable after the first firing: %v", err)
	}

	// second source revision: gone.txt is deleted, keep.txt is replaced
	second := commit(func(id string) {
		if err := st.DeleteFile(id, "gone.txt"); err != nil {
			t.Fatalf("delete gone.txt: %v", err)
		}
		if err := st.OverwriteFile(id, "keep.txt", []byte("v2")); err != nil {
			t.Fatalf("rewrite keep.txt: %v", err)
		}
	})
	if err := d.fireOnce("pipe", accBranch, in, second); err != nil {
		t.Fatalf("second firing: %v", err)
	}

	head, err = st.HeadCommitRec("src", accBranch)
	if err != nil {
		t.Fatalf("accumulation branch head after second firing: %v", err)
	}
	view, err := st.ResolveViewByID(head.ID)
	if err != nil {
		t.Fatalf("resolve accumulation head view: %v", err)
	}
	keep, ok := view["keep.txt"]
	if !ok {
		t.Fatalf("accumulation head is missing retained path keep.txt")
	}
	b, err := keep.Bytes(st)
	if err != nil {
		t.Fatalf("read retained path keep.txt: %v", err)
	}
	if got := string(b); got != "v2" {
		t.Fatalf("retained path keep.txt = %q, want %q", got, "v2")
	}
	if _, err := st.GetFile(head.ID, "gone.txt"); err == nil {
		content, _ := st.GetFile(head.ID, "gone.txt")
		t.Fatalf("accumulation head still exposes source-deleted path gone.txt (%q); a deleted path must be tombstoned, not inherited from the prior firing", content)
	}
}
