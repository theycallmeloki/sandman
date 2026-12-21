package store

// Commit recovery: diff an open commit against a target branch/head,
// reparent (rebase) it when clean, and finish it after resolving a
// stale-head conflict. All branch-head reads, conflict checks, commit
// record updates, and finalization happen under the store's write lock, so
// a concurrent branch move is either observed (and refused with a typed
// stale-head conflict) or the operation is linearizable with it. Rebase
// never touches a branch ref; finish uses the same expected-head guard and
// atomic ref rename as ordinary finalization.

import (
	"fmt"
	"sort"
	"strings"

	"sandman/client"
)

// RebaseConflictError reports that an open commit cannot be reparented
// onto the target without resolving conflicting paths. The commit stays
// open, its parent and the branch head are unchanged, and Diff lists what
// remains unresolved and the working commands to resolve it.
type RebaseConflictError struct {
	CommitID   string
	Repo       string
	Branch     string
	ParentID   string
	TargetHead string
	Conflicts  []client.CommitConflict
	Unresolved []string
	Diff       client.CommitDiff
}

func (e *RebaseConflictError) Error() string {
	target := e.TargetHead
	if target == "" {
		target = e.Diff.TargetRef
	}
	if target == "" {
		target = e.Branch
	}
	paths := make([]string, 0, len(e.Conflicts))
	for _, c := range e.Conflicts {
		if c.Path != "" {
			paths = append(paths, c.Path)
		}
	}
	sort.Strings(paths)
	paths = uniqueStrings(paths)
	msg := fmt.Sprintf("rebase conflict for commit %s in repo %q branch %q onto %s: %d unresolved conflict(s)",
		e.CommitID, e.Repo, e.Branch, target, len(e.Conflicts))
	if len(paths) > 0 {
		msg += " on " + strings.Join(paths, ", ")
	}
	if e.Diff.Resolution != "" {
		msg += " — " + e.Diff.Resolution
	} else {
		msg += fmt.Sprintf(" — resolve the conflicts in the open commit, then rerun `sandman commit rebase %s --onto %s` or `sandman commit recover %s`",
			e.CommitID, e.Diff.TargetRef, e.CommitID)
	}
	return msg
}

func newRebaseConflictError(rec *CommitRec, diff client.CommitDiff) *RebaseConflictError {
	return &RebaseConflictError{
		CommitID:   rec.ID,
		Repo:       rec.Repo,
		Branch:     rec.Branch,
		ParentID:   rec.ParentID,
		TargetHead: diff.TargetHead,
		Conflicts:  diff.Conflicts,
		Unresolved: diff.Unresolved,
		Diff:       diff,
	}
}

func uniqueStrings(in []string) []string {
	if len(in) < 2 {
		return in
	}
	out := in[:1]
	for _, s := range in[1:] {
		if s != out[len(out)-1] {
			out = append(out, s)
		}
	}
	return out
}

// DiffCommit computes the diff of an open commit against against (a branch
// name or commit id in the same repo; empty means the commit's own branch
// head). The diff compares both the open commit and the target against the
// open commit's recorded parent, reports conflicting paths, and never
// changes state.
func (s *Store) DiffCommit(commitID, against string) (client.CommitDiff, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	rec, err := s.LoadCommitByID(commitID)
	if err != nil {
		return client.CommitDiff{}, notFound("commit %q not found", commitID)
	}
	targetHead, targetRef, targetBranch, err := s.resolveDiffTargetLocked(rec, against)
	if err != nil {
		return client.CommitDiff{}, err
	}
	return s.computeCommitDiffLocked(rec, targetRef, targetBranch, targetHead)
}

// RebaseCommit reparents an open commit onto a target branch/head,
// preserving the commit's id and write operations. It is atomic under the
// store lock: conflicting rebases leave the record unchanged and return
// *RebaseConflictError; a target branch that moved past ExpectedHead
// returns *StaleHeadError. A clean rebase only updates the open commit's
// parent link (the branch ref is not moved).
func (s *Store) RebaseCommit(commitID string, req client.RebaseRequest) (client.RebaseResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, err := s.loadCommitForWrite(commitID)
	if err != nil {
		return client.RebaseResult{}, notFound("commit %q not found", commitID)
	}
	if !rec.Started {
		return client.RebaseResult{}, fmt.Errorf("commit %q is not open", commitID)
	}
	if rec.Finished {
		return client.RebaseResult{}, fmt.Errorf("commit %q already finished; finished commits are immutable", commitID)
	}
	targetHead, targetRef, targetBranch, err := s.resolveRebaseTargetLocked(rec, req)
	if err != nil {
		return client.RebaseResult{}, err
	}
	diff, err := s.computeCommitDiffLocked(rec, targetRef, targetBranch, targetHead)
	if err != nil {
		return client.RebaseResult{}, err
	}
	if len(diff.Conflicts) > 0 {
		return client.RebaseResult{Commit: rec.Commit(), Diff: diff}, newRebaseConflictError(rec, diff)
	}
	next := *rec
	rebased := false
	if rec.ParentID != targetHead {
		next.ParentID = targetHead
		if err := s.saveCommitCached(&next); err != nil {
			return client.RebaseResult{}, err
		}
		rebased = true
	}
	// Recompute against the new base so the response describes the
	// post-rebase commit (clean, with its own changes relative to the new
	// parent) rather than the pre-rebase conflict comparison.
	if post, perr := s.computeCommitDiffLocked(&next, targetRef, targetBranch, targetHead); perr == nil {
		diff = post
	}
	return client.RebaseResult{Rebased: rebased, Commit: next.Commit(), Diff: diff}, nil
}

// FinishRecoverCommit atomically rebases an open commit onto its branch's
// current head (when conflict-free) and finishes it, advancing the branch
// head under the same store lock. Unresolved conflicts leave both the
// commit record and branch ref unchanged and return *RebaseConflictError.
// The commit id and its write operations are preserved.
func (s *Store) FinishRecoverCommit(commitID string, req client.RecoverRequest, provenance []string) (fin client.Commit, diff client.CommitDiff, err error) {
	s.mu.Lock()
	var notify bool
	var repo, id string
	defer func() {
		s.mu.Unlock()
		if notify {
			s.notifyCommitEvent("finish", repo, id)
		}
	}()
	rec, err := s.loadCommitForWrite(commitID)
	if err != nil {
		return client.Commit{}, client.CommitDiff{}, notFound("commit %q not found", commitID)
	}
	if !rec.Started {
		return client.Commit{}, client.CommitDiff{}, fmt.Errorf("commit %q is not open", commitID)
	}
	if rec.Finished {
		return client.Commit{}, client.CommitDiff{}, fmt.Errorf("commit %q already finished", commitID)
	}
	targetHead := s.HeadCommit(rec.Repo, rec.Branch)
	if req.ExpectedHead != "" && targetHead != req.ExpectedHead {
		return client.Commit{}, client.CommitDiff{}, &StaleHeadError{
			Repo: rec.Repo, Branch: rec.Branch, Expected: req.ExpectedHead, Actual: targetHead, CommitID: rec.ID,
		}
	}
	if targetHead == "" && rec.ParentID != "" {
		return client.Commit{}, client.CommitDiff{}, fmt.Errorf("branch %q has no head; cannot recover commit %q onto an empty branch (retarget the branch or recreate the commit)",
			rec.Branch, rec.ID)
	}
	diff, err = s.computeCommitDiffLocked(rec, rec.Branch, rec.Branch, targetHead)
	if err != nil {
		return client.Commit{}, client.CommitDiff{}, err
	}
	if len(diff.Conflicts) > 0 {
		return client.Commit{}, diff, newRebaseConflictError(rec, diff)
	}
	// The parent move is in memory only until finishCommitLocked saves the
	// finished record, so a failed finish leaves the durable open commit
	// unchanged.
	next := *rec
	if rec.ParentID != targetHead {
		next.ParentID = targetHead
	}
	fin, err = s.finishCommitLocked(&next, req.Description, req.Empty, provenance)
	if err != nil {
		return client.Commit{}, diff, err
	}
	if next.ManagedJobID != "" || next.ManagedPipeline != "" {
		notify = true
		repo = next.Repo
		id = next.ID
	}
	return fin, diff, nil
}

// resolveDiffTargetLocked resolves a diff's against argument. Caller holds
// s.mu (read or write).
func (s *Store) resolveDiffTargetLocked(rec *CommitRec, against string) (targetHead, targetRef, targetBranch string, err error) {
	if against == "" {
		targetBranch = rec.Branch
		targetRef = rec.Branch
		return s.HeadCommit(rec.Repo, rec.Branch), targetRef, targetBranch, nil
	}
	if IsCommitID(against) {
		if _, lerr := s.LoadCommit(rec.Repo, against); lerr != nil {
			return "", "", "", notFound("commit %q not found in repo %q", against, rec.Repo)
		}
		return against, against, "", nil
	}
	if !validBranchName(against) {
		return "", "", "", fmt.Errorf("invalid target branch or commit id %q", against)
	}
	head := s.HeadCommit(rec.Repo, against)
	if head == "" && against != rec.Branch {
		return "", "", "", notFound("branch %q not found or has no head", against)
	}
	return head, against, against, nil
}

// resolveRebaseTargetLocked resolves a rebase target and enforces the
// expected-head concurrency check. Caller holds the store write lock.
func (s *Store) resolveRebaseTargetLocked(rec *CommitRec, req client.RebaseRequest) (targetHead, targetRef, targetBranch string, err error) {
	targetBranch = req.Branch
	if targetBranch == "" {
		targetBranch = rec.Branch
	}
	if !validBranchName(targetBranch) {
		return "", "", "", fmt.Errorf("invalid branch name %q", targetBranch)
	}
	if req.Onto != "" && IsCommitID(req.Onto) {
		tc, lerr := s.LoadCommit(rec.Repo, req.Onto)
		if lerr != nil {
			return "", "", "", notFound("target commit %q not found in repo %q", req.Onto, rec.Repo)
		}
		if !tc.Started || !tc.Finished {
			return "", "", "", fmt.Errorf("target commit %q is not finished; rebase onto a finished revision or branch head", req.Onto)
		}
		targetHead = req.Onto
		targetRef = req.Onto
	} else {
		if req.Onto != "" {
			if !validBranchName(req.Onto) {
				return "", "", "", fmt.Errorf("invalid target branch or commit id %q", req.Onto)
			}
			targetBranch = req.Onto
			targetRef = req.Onto
		} else {
			targetRef = targetBranch
		}
		targetHead = s.HeadCommit(rec.Repo, targetBranch)
		if targetHead == "" && rec.ParentID != "" {
			// A branch that lost its head cannot absorb a commit that was
			// opened on a real parent; refusing keeps history from being
			// silently detached onto an empty root.
			return "", "", "", fmt.Errorf("branch %q has no head", targetBranch)
		}
	}
	currentHead := s.HeadCommit(rec.Repo, targetBranch)
	if req.ExpectedHead != "" && currentHead != req.ExpectedHead {
		return "", "", "", &StaleHeadError{
			Repo: rec.Repo, Branch: targetBranch, Expected: req.ExpectedHead, Actual: currentHead, CommitID: rec.ID,
		}
	}
	if targetHead != "" {
		tc, lerr := s.LoadCommit(rec.Repo, targetHead)
		if lerr != nil {
			return "", "", "", notFound("target commit %q not found in repo %q", targetHead, rec.Repo)
		}
		if !tc.Started || !tc.Finished {
			return "", "", "", fmt.Errorf("target commit %q is not finished; rebase onto a finished revision or branch head", targetHead)
		}
		if targetHead == rec.ID || s.descendsFromLocked(rec.Repo, targetHead, rec.ID) {
			return "", "", "", fmt.Errorf("cannot rebase commit %q onto itself or one of its descendants (%s)", rec.ID, targetHead)
		}
	}
	return targetHead, targetRef, targetBranch, nil
}

// descendsFromLocked reports whether commit id has ancestor as an ancestor
// (used to refuse a reparent that would create a cycle).
func (s *Store) descendsFromLocked(repo, id, ancestor string) bool {
	seen := map[string]bool{}
	for cur := id; cur != "" && !seen[cur]; {
		if cur == ancestor {
			return true
		}
		seen[cur] = true
		rec, err := s.LoadCommit(repo, cur)
		if err != nil {
			return false
		}
		cur = rec.ParentID
	}
	return false
}

// computeCommitDiffLocked compares rec and targetHead against rec's
// recorded parent. Caller holds s.mu (read or write).
func (s *Store) computeCommitDiffLocked(rec *CommitRec, targetRef, targetBranch, targetHead string) (client.CommitDiff, error) {
	baseView := map[string]ViewEntry{}
	if rec.ParentID != "" {
		parent, err := s.LoadCommit(rec.Repo, rec.ParentID)
		if err != nil {
			return client.CommitDiff{}, notFound("parent commit %q of commit %q not found in repo %q", rec.ParentID, rec.ID, rec.Repo)
		}
		baseView = s.ResolveView(parent)
	}
	openView := s.ResolveView(rec)
	targetView := map[string]ViewEntry{}
	if targetHead != "" {
		targetRec, err := s.LoadCommit(rec.Repo, targetHead)
		if err != nil {
			return client.CommitDiff{}, notFound("target commit %q not found in repo %q", targetHead, rec.Repo)
		}
		targetView = s.ResolveView(targetRec)
	}
	openChanges, err := s.diffViews(baseView, openView)
	if err != nil {
		return client.CommitDiff{}, err
	}
	targetChanges, err := s.diffViews(baseView, targetView)
	if err != nil {
		return client.CommitDiff{}, err
	}

	openByPath := make(map[string]client.CommitChange, len(openChanges))
	for _, c := range openChanges {
		openByPath[c.Path] = c
	}
	targetByPath := make(map[string]client.CommitChange, len(targetChanges))
	for _, c := range targetChanges {
		targetByPath[c.Path] = c
	}

	var conflicts []client.CommitConflict
	seen := map[string]bool{}
	addConflict := func(c client.CommitConflict) {
		key := c.Path + "\x00" + c.OtherPath + "\x00" + c.Reason
		if seen[key] {
			return
		}
		seen[key] = true
		conflicts = append(conflicts, c)
	}
	targetName := targetRef
	if targetName == "" {
		targetName = targetBranch
	}
	if targetName == "" {
		targetName = rec.Branch
	}

	// Same-path conflicts: both sides changed the path relative to the
	// open commit's parent and their resulting content differs. If both
	// ended with identical content (including both deleted), the rebase is
	// conflict-free for that path.
	paths := make([]string, 0, len(openByPath))
	for p := range openByPath {
		if _, ok := targetByPath[p]; ok {
			paths = append(paths, p)
		}
	}
	sort.Strings(paths)
	for _, p := range paths {
		oc := openByPath[p]
		tc := targetByPath[p]
		if sameFinalChange(oc, tc) {
			continue
		}
		targetDeleted := tc.Kind == "deleted"
		reason := "both the open commit and target changed the path to different content"
		switch {
		case oc.Kind == "deleted":
			reason = "delete/modify conflict: the open commit deletes the path while the target changed it"
		case tc.Kind == "deleted":
			reason = "modify/delete conflict: the target deletes the path while the open commit changed it"
		}
		addConflict(client.CommitConflict{
			Path:       p,
			Reason:     reason,
			OpenKind:   oc.Kind,
			TargetKind: tc.Kind,
			OpenHash:   oc.NewHash,
			TargetHash: tc.NewHash,
			Resolution: conflictResolution(rec.ID, targetName, p, targetDeleted),
		})
	}

	// Type conflicts in the would-be rebased view: applying the open
	// commit's operations on top of the target must not leave a path that
	// is both a file and a directory prefix.
	rebasedView := cloneView(targetView)
	applyViewOps(rebasedView, rec.Ops)
	for _, pair := range viewPathConflicts(rebasedView) {
		prefix, child := pair[0], pair[1]
		conflictPath := prefix
		otherPath := child
		if _, ok := openByPath[prefix]; !ok {
			if _, ok := openByPath[child]; ok {
				conflictPath = child
				otherPath = prefix
			}
		}
		addConflict(client.CommitConflict{
			Path:      conflictPath,
			OtherPath: otherPath,
			Reason:    fmt.Sprintf("type conflict: %q is a file while %q is nested under it", prefix, child),
			Resolution: fmt.Sprintf("remove or rename the conflicting path (%q) in open commit %s (DELETE /api/v1/commits/%s/files/%s), then rerun `sandman commit rebase %s --onto %s`",
				conflictPath, rec.ID, rec.ID, conflictPath, rec.ID, targetName),
		})
	}
	if s.caseInsensitive() {
		if a, b := viewCaseConflict(rebasedView); a != "" {
			addConflict(client.CommitConflict{
				Path:       a,
				OtherPath:  b,
				Reason:     fmt.Sprintf("case collision: paths %q and %q differ only by case", a, b),
				Resolution: fmt.Sprintf("rename or remove one of the case-colliding paths in open commit %s, then rerun `sandman commit rebase %s --onto %s`", rec.ID, rec.ID, targetName),
			})
		}
	}

	sort.Slice(conflicts, func(i, j int) bool {
		if conflicts[i].Path != conflicts[j].Path {
			return conflicts[i].Path < conflicts[j].Path
		}
		if conflicts[i].OtherPath != conflicts[j].OtherPath {
			return conflicts[i].OtherPath < conflicts[j].OtherPath
		}
		return conflicts[i].Reason < conflicts[j].Reason
	})
	unresolved := make([]string, 0, len(conflicts))
	for _, c := range conflicts {
		if c.Path != "" {
			unresolved = append(unresolved, c.Path)
		}
	}
	sort.Strings(unresolved)
	unresolved = uniqueStrings(unresolved)

	currentHead := s.HeadCommit(rec.Repo, rec.Branch)
	headMoved := currentHead != rec.ParentID
	resolution := ""
	switch {
	case len(conflicts) > 0:
		resolution = fmt.Sprintf("resolve the listed conflict(s) in open commit %s (make a conflicting path match target %s with `sandman put <file> %s:<path>`, or remove it from the open commit), then rerun `sandman commit rebase %s --onto %s` or `sandman commit recover %s`",
			rec.ID, targetName, rec.ID, rec.ID, targetName, rec.ID)
	case headMoved && rec.Started && !rec.Finished:
		resolution = fmt.Sprintf("no conflicts; the commit's parent is stale (expected %q, current branch head %q): run `sandman commit rebase %s --onto %s --expect %s`, then `sandman commit finish %s` (or finish and recover in one step with `sandman commit recover %s --expect %s`)",
			rec.ParentID, currentHead, rec.ID, rec.Branch, currentHead, rec.ID, rec.ID, currentHead)
	}

	return client.CommitDiff{
		CommitID:      rec.ID,
		Repo:          rec.Repo,
		Branch:        rec.Branch,
		ParentID:      rec.ParentID,
		TargetRef:     targetRef,
		TargetBranch:  targetBranch,
		TargetHead:    targetHead,
		CurrentHead:   currentHead,
		HeadMoved:     headMoved,
		Open:          rec.Started && !rec.Finished,
		Finished:      rec.Finished,
		Dirty:         len(openChanges) > 0,
		Clean:         len(conflicts) == 0,
		Changes:       openChanges,
		TargetChanges: targetChanges,
		Conflicts:     conflicts,
		Unresolved:    unresolved,
		Resolution:    resolution,
	}, nil
}

func sameFinalChange(open, target client.CommitChange) bool {
	if open.Kind == "deleted" || target.Kind == "deleted" {
		return open.Kind == "deleted" && target.Kind == "deleted"
	}
	return open.NewHash == target.NewHash
}

func conflictResolution(commitID, targetName, path string, targetDeleted bool) string {
	if targetDeleted {
		return fmt.Sprintf("remove %q from open commit %s (DELETE /api/v1/commits/%s/files/%s) to accept the target's deletion, then rerun `sandman commit rebase %s --onto %s`",
			path, commitID, commitID, path, commitID, targetName)
	}
	return fmt.Sprintf("overwrite %q in open commit %s with the target content (e.g. `sandman put <file> %s:%s`), then rerun `sandman commit rebase %s --onto %s`",
		path, commitID, commitID, path, commitID, targetName)
}

// diffViews computes the changed paths from base to other, with content
// hashes for the differing entries. Unchanged paths are skipped even if
// their rendered content is byte-identical through different blob parts.
func (s *Store) diffViews(base, other map[string]ViewEntry) ([]client.CommitChange, error) {
	pathSet := make(map[string]struct{}, len(base)+len(other))
	for p := range base {
		pathSet[p] = struct{}{}
	}
	for p := range other {
		pathSet[p] = struct{}{}
	}
	paths := make([]string, 0, len(pathSet))
	for p := range pathSet {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	out := make([]client.CommitChange, 0)
	for _, p := range paths {
		be, bok := base[p]
		oe, ook := other[p]
		switch {
		case bok && ook:
			same, err := s.viewEntriesEqual(be, oe)
			if err != nil {
				return nil, err
			}
			if same {
				continue
			}
			bh, err := be.Hash(s)
			if err != nil {
				return nil, err
			}
			oh, err := oe.Hash(s)
			if err != nil {
				return nil, err
			}
			out = append(out, client.CommitChange{Path: p, Kind: "modified", BaseHash: bh, NewHash: oh})
		case !bok && ook:
			oh, err := oe.Hash(s)
			if err != nil {
				return nil, err
			}
			out = append(out, client.CommitChange{Path: p, Kind: "added", NewHash: oh})
		case bok && !ook:
			bh, err := be.Hash(s)
			if err != nil {
				return nil, err
			}
			out = append(out, client.CommitChange{Path: p, Kind: "deleted", BaseHash: bh})
		}
	}
	return out, nil
}

// viewEntriesEqual compares two resolved view entries for equal content.
// Equal part sequences compare without reading blobs; only differing
// segmentations fall back to hashing the accumulated bytes.
func (s *Store) viewEntriesEqual(a, b ViewEntry) (bool, error) {
	ap, bp := viewContentParts(a.parts), viewContentParts(b.parts)
	if len(ap) == len(bp) {
		same := true
		for i := range ap {
			if ap[i].SHA != bp[i].SHA || ap[i].Size != bp[i].Size {
				same = false
				break
			}
		}
		if same {
			return true, nil
		}
	}
	ah, err := a.Hash(s)
	if err != nil {
		return false, err
	}
	bh, err := b.Hash(s)
	if err != nil {
		return false, err
	}
	return ah == bh, nil
}

func cloneView(v map[string]ViewEntry) map[string]ViewEntry {
	out := make(map[string]ViewEntry, len(v))
	for p, e := range v {
		cp := e
		cp.parts = append([]ViewPart(nil), e.parts...)
		out[p] = cp
	}
	return out
}

// viewPathConflicts reports every file/directory-prefix pair in view.
func viewPathConflicts(view map[string]ViewEntry) [][2]string {
	paths := make([]string, 0, len(view))
	for p := range view {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	var out [][2]string
	for _, p := range paths {
		for i := range len(p) {
			if p[i] != '/' {
				continue
			}
			prefix := p[:i]
			if _, ok := view[prefix]; ok {
				out = append(out, [2]string{prefix, p})
			}
		}
	}
	return out
}
