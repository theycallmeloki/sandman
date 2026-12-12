package store

import (
	"sort"
	"testing"
)

// TestConcurrentCommitsDoNotSilentlyLoseChanges pins the expected-head
// guarantee for commit finishing. Two commits started from the same branch
// head write distinct files and finish in turn; the second finish must not
// silently drop the first commit from the branch view.
//
// The guarantee is satisfied in one of two ways:
//   - the second finish refuses because the branch head moved since the
//     commit started (the intended seam is a typed stale-head/conflict
//     error; any refusal counts here, and the ref must stay on the first
//     commit), or
//   - the second finish succeeds only by producing a view that still
//     contains both files (an explicit merge).
//
// It must never be the case that both finishes report success and the
// resulting head view is missing one of the two files.
func TestConcurrentCommitsDoNotSilentlyLoseChanges(t *testing.T) {
	s := New(t.TempDir())
	const repo = "r"
	const branch = DefaultBranch

	if err := s.CreateRepo(repo); err != nil {
		t.Fatalf("create repo: %v", err)
	}

	// An initial finished commit gives both forks a common parent.
	base, err := s.StartCommit(repo, branch, "base")
	if err != nil {
		t.Fatalf("start base commit: %v", err)
	}
	if err := s.PutFile(base.ID, "base.txt", []byte("base\n")); err != nil {
		t.Fatalf("write base file: %v", err)
	}
	baseDone, err := s.FinishCommit(base.ID, "", false)
	if err != nil {
		t.Fatalf("finish base commit: %v", err)
	}

	// Both commits are opened from the same branch head before either
	// finishes — the concurrent-start shape.
	a, err := s.StartCommit(repo, branch, "a")
	if err != nil {
		t.Fatalf("start commit A: %v", err)
	}
	b, err := s.StartCommit(repo, branch, "b")
	if err != nil {
		t.Fatalf("start commit B: %v", err)
	}
	if a.ParentID != baseDone.ID || b.ParentID != baseDone.ID {
		t.Fatalf("commits did not fork from the same parent: A parent %q, B parent %q, want %q",
			a.ParentID, b.ParentID, baseDone.ID)
	}

	if err := s.PutFile(a.ID, "a.txt", []byte("only in A\n")); err != nil {
		t.Fatalf("write A's file: %v", err)
	}
	if err := s.PutFile(b.ID, "b.txt", []byte("only in B\n")); err != nil {
		t.Fatalf("write B's file: %v", err)
	}

	if _, err := s.FinishCommit(a.ID, "", false); err != nil {
		t.Fatalf("finish commit A: %v", err)
	}
	if got := s.HeadCommit(repo, branch); got != a.ID {
		t.Fatalf("branch head after finishing A = %q, want A %q", got, a.ID)
	}

	_, errB := s.FinishCommit(b.ID, "", false)
	if errB != nil {
		// Refused: the head must remain on A and A's file must still be
		// visible, while B's file must not have leaked into the ref.
		head := s.HeadCommit(repo, branch)
		if head != a.ID {
			t.Fatalf("finish B was refused (%v) but branch head = %q, want A %q", errB, head, a.ID)
		}
		if _, err := s.GetFile(head, "a.txt"); err != nil {
			t.Fatalf("finish B was refused (%v) but head %s lost A's file: %v", errB, head, err)
		}
		if _, err := s.GetFile(head, "b.txt"); err == nil {
			t.Fatalf("finish B was refused (%v) but B's file is readable at head %s", errB, head)
		}
		if _, err := s.GetFile(head, "base.txt"); err != nil {
			t.Fatalf("finish B was refused (%v) but head %s lost the base file: %v", errB, head, err)
		}
		return
	}

	// Both reported success: the ref must expose the union of their writes
	// (whether B's commit fast-forwards or an explicit merge is interposed).
	head := s.HeadCommit(repo, branch)
	if head == "" {
		t.Fatalf("both finishes succeeded (A=%s, B=%s) but the branch has no head", a.ID, b.ID)
	}
	files, err := s.ListFiles(head)
	if err != nil {
		t.Fatalf("list files at head %s: %v", head, err)
	}
	paths := make([]string, 0, len(files))
	for _, f := range files {
		paths = append(paths, f.Path)
	}
	sort.Strings(paths)

	if _, err := s.GetFile(head, "base.txt"); err != nil {
		t.Errorf("both finishes succeeded but head %s lost the base file; visible files: %v", head, paths)
	}
	if data, err := s.GetFile(head, "a.txt"); err != nil {
		t.Fatalf("both finishes succeeded (A=%s finished first, then B=%s) but head %s silently lost A's file %q: %v; visible files: %v",
			a.ID, b.ID, head, "a.txt", err, paths)
	} else if string(data) != "only in A\n" {
		t.Errorf("A's file at head %s = %q, want %q", head, data, "only in A\n")
	}
	if data, err := s.GetFile(head, "b.txt"); err != nil {
		t.Errorf("both finishes succeeded but head %s is missing B's file: %v; visible files: %v", head, err, paths)
	} else if string(data) != "only in B\n" {
		t.Errorf("B's file at head %s = %q, want %q", head, data, "only in B\n")
	}
}
