package main

// Finish/recovery for an open commit after a stale-head conflict.
//
// The store's FinishRecoverCommit performs the conflict check, parent move,
// finalization, and branch-head advance atomically under its write lock.
// This daemon wrapper preserves the publication contract around that
// finalization: the delivery intent is journaled before the head moves,
// the branch publication lock serializes concurrent publishers, and the
// downstream wave is notified (with startup reconciliation) only after the
// finished revision is durable on its branch. Conflicting recovery drops
// the intent and leaves both the commit record and the branch ref
// unchanged.

import (
	"errors"
	"fmt"
	"sandman/client"
	"sandman/internal/store"
)

// recoverCommit finishes an open commit, rebasing it onto its branch's
// current head first when conflict-free. A clean commit (including one
// whose parent already matches the branch head) advances the branch and
// publishes its delivery; unresolved conflicts return
// *store.RebaseConflictError with the full diff and resolution guidance
// without changing durable state.
func (d *daemon) recoverCommit(commitID string, req client.RecoverRequest) (client.RecoverResult, error) {
	if d.store == nil {
		return client.RecoverResult{}, fmt.Errorf("commit %q not found", commitID)
	}
	rec, err := d.store.LoadCommitByID(commitID)
	if err != nil {
		return client.RecoverResult{}, err
	}
	if !rec.Started {
		return client.RecoverResult{}, fmt.Errorf("commit %q is not open", commitID)
	}
	if rec.Finished {
		return client.RecoverResult{}, fmt.Errorf("commit %q already finished", commitID)
	}
	rt := d.runtime()
	// Lock ordering matches publishCommit: per-commit lock, then the
	// per-(repo, branch) publication lock, then the store's write lock.
	unlockCommit := rt.publicationCommitLocks.lock(rec.ID)
	defer unlockCommit()
	rec, err = d.store.LoadCommitByID(commitID)
	if err != nil {
		return client.RecoverResult{}, err
	}
	if !rec.Started {
		return client.RecoverResult{}, fmt.Errorf("commit %q is not open", commitID)
	}
	if rec.Finished {
		return client.RecoverResult{}, fmt.Errorf("commit %q already finished", commitID)
	}
	branch := rec.Branch
	unlockBranch := rt.publicationBranchLocks.lock(publicationBranchLockKey(rec.Repo, branch))
	locked := true
	release := func() {
		if locked {
			unlockBranch()
			locked = false
		}
	}
	defer release()

	cm := rec.Commit()
	if err := d.beginPublicationOperation(cm, rec.Repo, branch, true); err != nil {
		return client.RecoverResult{}, fmt.Errorf("journal publication operation: %w", err)
	}
	if f := rt.publicationFault; f != nil {
		if ferr := f(publicationAfterJournal, cm); ferr != nil {
			return client.RecoverResult{}, ferr
		}
	}
	key := publicationKey(rec.Repo, branch, rec.ID)
	if prev, ok := d.loadCommitDelivery(key); ok && prev.State == deliveryDelivered {
		d.completePublicationOperation(rec.ID)
		return client.RecoverResult{}, fmt.Errorf("commit %q already published", rec.ID)
	}
	drec := commitDelivery{
		Key:       key,
		CommitID:  rec.ID,
		Repo:      rec.Repo,
		Branch:    branch,
		Notify:    true,
		State:     deliveryPending,
		CreatedAt: now(),
	}
	if err := d.saveCommitDelivery(drec); err != nil {
		d.completePublicationOperation(rec.ID)
		return client.RecoverResult{}, fmt.Errorf("journal publication: %w", err)
	}
	if f := rt.publicationFault; f != nil {
		if ferr := f(publicationAfterIntent, cm); ferr != nil {
			_ = d.removeCommitDelivery(key)
			d.completePublicationOperation(rec.ID)
			return client.RecoverResult{}, ferr
		}
	}
	fin, diff, err := d.store.FinishRecoverCommit(rec.ID, req, nil)
	release()
	if err != nil {
		var conflict *store.RebaseConflictError
		if errors.As(err, &conflict) {
			_ = d.removeCommitDelivery(key)
			d.completePublicationOperation(rec.ID)
			return client.RecoverResult{Commit: rec.Commit(), Diff: diff}, err
		}
		if stored, lerr := d.store.LoadCommitByID(rec.ID); lerr == nil && stored.Finished {
			// The finished record is durable but the head move or return
			// path failed; keep the intent for startup reconciliation as
			// publishCommit does.
			if fin.ID == "" {
				fin = stored.Commit()
			}
			d.emitCommitFinishedEvent(fin)
			return client.RecoverResult{Commit: fin, Diff: diff}, err
		}
		_ = d.removeCommitDelivery(key)
		d.completePublicationOperation(rec.ID)
		return client.RecoverResult{Commit: rec.Commit(), Diff: diff}, err
	}
	d.emitCommitFinishedEvent(fin)
	d.markOperationStep(opKindPublication, rec.ID, opStepPublished)
	if f := rt.publicationFault; f != nil {
		if ferr := f(publicationAfterHead, fin); ferr != nil {
			return client.RecoverResult{Commit: fin, Diff: diff, Rebased: diff.HeadMoved}, ferr
		}
	}
	d.notifyCommit(fin)
	return client.RecoverResult{Commit: fin, Diff: diff, Rebased: diff.HeadMoved}, nil
}
