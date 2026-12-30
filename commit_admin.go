package main

// Commit graph administration: commit reference resolution, record
// enumeration, and transitive commit/job deletion with ref/parent repair.

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"sandman/internal/store"
)

// resolveCommitRef resolves a commit reference: a commit id, or
// repo@branch meaning that branch's head. A repo@<commit-id> reference
// addresses the commit (the canonical explicit-commit flow, F14): a
// 16-hex ref must not be read as a branch — that branch could only be a
// phantom created by a ref misfire. The commit must belong to the
// addressed repo; otherwise the ref falls through to branch resolution.
func (d *daemon) resolveCommitRef(ref string) (*store.CommitRec, error) {
	if repo, branch, ok := strings.Cut(ref, "@"); ok {
		if store.IsCommitID(branch) {
			if rec, err := d.store.LoadCommitByID(branch); err == nil && rec.Repo == repo {
				return rec, nil
			}
		}
		head, err := d.store.HeadCommitRec(repo, branch)
		if err != nil {
			return nil, err
		}
		return d.store.LoadCommitByID(head.ID)
	}
	return d.store.LoadCommitByID(ref)
}

// allCommitRecs enumerates every commit record in every repository,
// including the internal spec repository (its commits reference spec
// blobs that garbage collection must keep).
func (d *daemon) allCommitRecs() []*store.CommitRec {
	var out []*store.CommitRec
	repos, _ := d.store.ListRepos()
	for _, r := range repos {
		out = append(out, d.repoCommitRecs(r.Name)...)
	}
	// the spec repository is internal and not listed as a user repo,
	// but its commits are still durable references
	out = append(out, d.repoCommitRecs("spec")...)
	return out
}

func (d *daemon) repoCommitRecs(repo string) []*store.CommitRec {
	var out []*store.CommitRec
	dir := filepath.Join(d.store.RepoDir(repo), "commits")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		if b, err := os.ReadFile(filepath.Join(dir, e.Name())); err == nil {
			var rec store.CommitRec
			if json.Unmarshal(b, &rec) == nil {
				out = append(out, &rec)
			}
		}
	}
	return out
}

// deleteCommit removes a commit (by id or repo@branch reference) and
// everything derived from it: the commit's own record, every commit in
// any repository whose provenance includes it (transitively through the
// DAG), and the jobs that consumed any of them. Surviving commits whose
// parent was removed get their parent link cleared — the survivor becomes
// the first commit of its branch — and branch heads that pointed at a
// removed commit move to the nearest surviving ancestor or disappear.
// Deleting a branch-head commit supersedes the in-flight job processing
// it: the job is cancelled and removed, the branch reverts to the prior
// commit (reads at the branch serve the prior commit's data), and later
// commits are still processed normally. Deletion never triggers
// pipelines: the surviving revisions were already processed.
func (d *daemon) deleteCommit(ref string) error {
	rec, err := d.resolveCommitRef(ref)
	if err != nil {
		return err
	}
	// the deletion set: the commit and every commit derived from it.
	// The derived relation is indexed once (input commit -> the outputs
	// of jobs consuming it) and closed by BFS: the historical repeated
	// full scans with a per-hop job-record scan were quadratic — a
	// mid-suite deleteCommit (every job record re-read per hop) wedged
	// the API handler past the client timeout.
	byInput := map[string][]string{}
	for _, j := range d.mustListJobs() {
		for _, ic := range j.InputCommits {
			byInput[ic] = append(byInput[ic], j.OutputCommit)
		}
	}
	deleted := map[string]bool{rec.ID: true}
	for queue := []string{rec.ID}; len(queue) > 0; {
		cur := queue[len(queue)-1]
		queue = queue[:len(queue)-1]
		for _, out := range byInput[cur] {
			if !deleted[out] {
				deleted[out] = true
				queue = append(queue, out)
			}
		}
	}
	// cancel in-flight jobs that consumed a deleted commit, then remove
	// every affected job record (job history reflects the removal; the
	// in-flight job is superseded, not left running). The
	// cancels run concurrently under one shared deadline — sequential
	// per-job 30s waits wedged the handler past the client timeout when
	// several jobs were in flight; the records are removed only
	// after the settle wait so a settling run cannot resurrect one.
	var rjs []*runningJob
	for _, j := range d.mustListJobs() {
		hit := false
		for _, ic := range j.InputCommits {
			if deleted[ic] {
				hit = true
				break
			}
		}
		if !hit {
			continue
		}
		if rj, err := d.jobCancellation().CancelNoWait(j.ID); err == nil && rj != nil {
			rjs = append(rjs, rj)
		}
	}
	d.jobCancellation().WaitSettled(rjs, cancelSettleBudget)
	// Materialize/verify durable producer dispositions before any affected job
	// record is removed. A persistence failure aborts before destructive edits.
	for _, j := range d.mustListJobs() {
		hit := false
		for _, ic := range j.InputCommits {
			if deleted[ic] {
				hit = true
				break
			}
		}
		if !hit {
			continue
		}
		rec, _ := d.loadJobRec(j.ID)
		if err := d.guardProducerDispositionForJobID(j.ID, rec); err != nil {
			return fmt.Errorf("delete commit: job %s: persist producer disposition before deletion: %w", j.ID, err)
		}
	}
	var removedJobKeys [][2]string
	for _, j := range d.mustListJobs() {
		hit := false
		for _, ic := range j.InputCommits {
			if deleted[ic] {
				hit = true
				break
			}
		}
		if !hit {
			continue
		}
		if j.OutputCommit != "" && j.Pipeline != "" {
			removedJobKeys = append(removedJobKeys, [2]string{j.Pipeline, j.OutputCommit})
		}
		os.RemoveAll(d.jobDir(j.ID))
		d.deleteJobArtifacts(j.ID)
		d.removeJobLogs(j.ID)
		d.jobIndex().Remove(j.ID)
		d.activeJobs().Remove(j.ID)
		d.outputJobs().Remove(j.ID)
	}
	// branch heads that point at a removed commit move to the nearest
	// surviving ancestor, or the ref goes away. The repair is computed
	// before the records are removed — a deleted head's parent chain is
	// unrecoverable afterwards.
	type headFix struct {
		repo, branch, newHead string
	}
	var fixes []headFix
	// every repo directory — including the internal "spec" definition
	// repository, which listRepos hides: a deleted spec commit
	// must not leave a stale branch head
	repoDirs, err := os.ReadDir(d.store.Dir())
	if err == nil {
		for _, rd := range repoDirs {
			if !rd.IsDir() || strings.HasPrefix(rd.Name(), ".") {
				continue
			}
			refsDir := filepath.Join(d.store.RepoDir(rd.Name()), "refs")
			entries, err := os.ReadDir(refsDir)
			if err != nil {
				continue
			}
			for _, e := range entries {
				head := d.store.HeadCommit(rd.Name(), e.Name())
				if head == "" || !deleted[head] {
					continue
				}
				newHead := ""
				for cur := head; ; {
					cm, err := d.store.LoadCommit(rd.Name(), cur)
					if err != nil || cm.ParentID == "" {
						break
					}
					cur = cm.ParentID
					if !deleted[cur] {
						newHead = cur
						break
					}
				}
				fixes = append(fixes, headFix{repo: rd.Name(), branch: e.Name(), newHead: newHead})
			}
		}
	}
	// repair surviving commits: a removed parent is relinked to the
	// nearest surviving ancestor (or cleared when none exists), so the
	// branch chain stays connected. The walk needs the removed commits'
	// records, so the fixes are captured before they are removed.
	type parentFix struct {
		cm     *store.CommitRec
		newPar string
	}
	var pfixes []parentFix
	for _, cm := range d.allCommitRecs() {
		if deleted[cm.ID] || cm.ParentID == "" {
			continue
		}
		if deleted[cm.ParentID] {
			newPar := ""
			for cur := cm.ParentID; cur != ""; {
				if !deleted[cur] {
					newPar = cur
					break
				}
				prec, err := d.store.LoadCommit(cm.Repo, cur)
				if err != nil || prec.ParentID == "" {
					break
				}
				cur = prec.ParentID
			}
			pfixes = append(pfixes, parentFix{cm: cm, newPar: newPar})
		}
	}
	// remove the commit records, then apply the parent repairs. These are
	// authoritative graph rewrites: collect failures and report them rather
	// than leaving a silently half-repaired history.
	var repairErrs []error
	var removedCommitKeys [][2]string
	for _, cm := range d.allCommitRecs() {
		if deleted[cm.ID] {
			removedCommitKeys = append(removedCommitKeys, [2]string{cm.Repo, cm.ID})
			if err := os.Remove(d.store.CommitPath(cm.Repo, cm.ID)); err != nil && !os.IsNotExist(err) {
				repairErrs = append(repairErrs, fmt.Errorf("remove commit record %s: %w", cm.ID, err))
			} else {
				// The referenced output commit/record is gone; its disposition
				// directory is no longer an authoritative target.
				d.deleteDispositionForCommit(cm.ID)
			}
		}
	}
	for _, pf := range pfixes {
		pf.cm.ParentID = pf.newPar
		if err := d.store.SaveCommit(pf.cm); err != nil {
			repairErrs = append(repairErrs, fmt.Errorf("repair parent of commit %s: %w", pf.cm.ID, err))
		}
	}
	// apply the captured head repairs
	for _, fx := range fixes {
		if fx.newHead == "" {
			if err := os.Remove(filepath.Join(d.store.RepoDir(fx.repo), "refs", fx.branch)); err != nil && !os.IsNotExist(err) {
				repairErrs = append(repairErrs, fmt.Errorf("clear head %s/%s: %w", fx.repo, fx.branch, err))
			}
		} else if err := d.store.SetHead(fx.repo, fx.branch, fx.newHead); err != nil {
			repairErrs = append(repairErrs, fmt.Errorf("repair head %s/%s: %w", fx.repo, fx.branch, err))
		}
	}
	for _, k := range removedJobKeys {
		d.observeProvenanceKey(k[0], k[1])
	}
	for _, k := range removedCommitKeys {
		d.observeProvenanceKey(k[0], k[1])
	}
	for _, pf := range pfixes {
		d.observeProvenanceKey(pf.cm.Repo, pf.cm.ID)
	}
	return errors.Join(repairErrs...)
}
