package store

import "fmt"

// BranchHeadConflictError reports a compare-and-swap refusal because the
// branch's current head does not equal the expected head. The ref is not
// modified on conflict; promotion maps this to destination_head_changed.
type BranchHeadConflictError struct {
	Repo     string
	Branch   string
	Expected string
	Current  string
}

func (e *BranchHeadConflictError) Error() string {
	return fmt.Sprintf("branch %q in repo %q head changed: expected %q, current %q",
		e.Branch, e.Repo, e.Expected, e.Current)
}

// RetargetBranchExpected atomically validates a finished commit in repo and
// points branch at it only when the branch's current head equals expectedHead.
// Loading the commit, checking its repo/finished state, reading the current
// head, comparing it, and writing the ref all happen under the same store
// write lock used by commit finalization and open-commit writes, so a
// promotion racing a commit finish, a branch retarget, or another promotion
// is linearizable and a stale writer never overwrites an intervening head.
// On mismatch it returns *BranchHeadConflictError without changing the ref.
func (s *Store) RetargetBranchExpected(repo, branch, head, expectedHead string) (*CommitRec, error) {
	if !ValidName(repo) {
		return nil, fmt.Errorf("invalid repo name %q", repo)
	}
	if !validBranchName(branch) {
		return nil, fmt.Errorf("invalid branch name %q", branch)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, err := s.LoadCommitByID(head)
	if err != nil {
		return nil, notFound("commit %q not found", head)
	}
	if rec.Repo != repo {
		return nil, fmt.Errorf("commit %s is not in repo %q", head, repo)
	}
	if !rec.Started || !rec.Finished {
		return nil, &UnfinishedCommitError{Repo: repo, Branch: branch, CommitID: head}
	}
	current := s.HeadCommit(repo, branch)
	if current != expectedHead {
		return nil, &BranchHeadConflictError{
			Repo:     repo,
			Branch:   branch,
			Expected: expectedHead,
			Current:  current,
		}
	}
	if err := s.setHeadLocked(repo, branch, head); err != nil {
		return nil, err
	}
	return rec, nil
}
