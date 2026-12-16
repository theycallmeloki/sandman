package main

// Incremental orphan detection checkpoint.
//
// store.OrphanFinishedCommits scans every commit record in every repository.
// That is the right baseline when no checkpoint exists (a fresh state, a
// legacy state, or a corrupt/missing checkpoint), but paying it on every
// startup makes recovery cost proportional to total commit history. Instead a
// durable checkpoint records the branch-ref snapshot observed by the last
// completed scan:
//
//   - unchanged refs + no new incomplete publication candidate: no commit
//     history is scanned;
//   - an append-only branch advance (old head is an ancestor of the new head)
//     cannot strand any previously reachable commit: no repo scan;
//   - a deleted/retargeted branch (or a repository that appeared) scans only
//     that repository's commits;
//   - a publication that crashed after its finished record was saved but
//     before its branch head moved is named by the unresolved-delivery index
//     and/or the publication operation journal, so only those indexed
//     candidates are verified and surfaced.
//
// Orphans already surfaced stay in recovery/orphans.json; the report is the
// durable observation, not this checkpoint. A missing or corrupt checkpoint is
// discarded and rebuilt by the full baseline scan, which can discover every
// finished unreachable commit. The checkpoint is therefore derived state and
// never suppresses unresolved work.

import (
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

const orphanCheckpointVersion = 1

type orphanCheckpoint struct {
	Version   int                          `json:"version"`
	UpdatedAt string                       `json:"updatedAt,omitempty"`
	Refs      map[string]map[string]string `json:"refs"`
}

func (d *daemon) orphanCheckpointPath() string {
	return filepath.Join(d.recoveryDir(), "orphan-checkpoint.json")
}

func (d *daemon) loadOrphanCheckpoint() (orphanCheckpoint, bool) {
	var cp orphanCheckpoint
	b, err := os.ReadFile(d.orphanCheckpointPath())
	if err != nil {
		return orphanCheckpoint{}, false
	}
	if err := json.Unmarshal(b, &cp); err != nil {
		return orphanCheckpoint{}, false
	}
	if cp.Version != orphanCheckpointVersion || cp.Refs == nil {
		return orphanCheckpoint{}, false
	}
	return cp, true
}

func (d *daemon) saveOrphanCheckpoint(refs map[string]map[string]string) error {
	b, err := json.Marshal(orphanCheckpoint{
		Version:   orphanCheckpointVersion,
		UpdatedAt: now(),
		Refs:      refs,
	})
	if err != nil {
		return err
	}
	if err := os.MkdirAll(d.recoveryDir(), 0o755); err != nil {
		return err
	}
	path := d.orphanCheckpointPath()
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// snapshotBranchRefs captures every repository's branch heads for the
// checkpoint diff. Repositories without branches are included so a repository
// appearing later is noticed.
func (d *daemon) snapshotBranchRefs() (map[string]map[string]string, error) {
	repos, err := d.store.ListRepoNames()
	if err != nil {
		return nil, err
	}
	if _, err := os.Stat(d.store.RepoDir("spec")); err == nil {
		repos = append(repos, "spec")
		sort.Strings(repos)
	}
	refs := make(map[string]map[string]string, len(repos))
	for _, repo := range repos {
		branches, err := d.store.BranchRefs(repo)
		if err != nil {
			return nil, err
		}
		m := make(map[string]string, len(branches))
		for _, b := range branches {
			m[b.Branch] = b.Head
		}
		refs[repo] = m
	}
	return refs, nil
}

func (d *daemon) reconcileOrphanCommitsIncremental() {
	current, err := d.snapshotBranchRefs()
	if err != nil {
		log.Printf("recovery: snapshot branch refs: %v", err)
		return
	}
	d.checkIncompleteOrphanCandidates()
	cp, ok := d.loadOrphanCheckpoint()
	if !ok {
		d.scanAllOrphans()
		if err := d.saveOrphanCheckpoint(current); err != nil {
			log.Printf("recovery: write orphan checkpoint: %v", err)
		}
		return
	}
	for _, repo := range d.orphanAffectedRepos(cp.Refs, current) {
		d.scanRepoOrphans(repo, current[repo])
	}
	if err := d.saveOrphanCheckpoint(current); err != nil {
		log.Printf("recovery: write orphan checkpoint: %v", err)
	}
}

// orphanAffectedRepos returns the repositories whose commit histories must be
// rescanned: refs changed in a way that can strand reachable commits (branch
// delete, retarget, or a new repository). Append-only head advances and new
// branches cannot orphan previously reachable commits.
func (d *daemon) orphanAffectedRepos(oldRefs, newRefs map[string]map[string]string) []string {
	repoSet := map[string]bool{}
	for repo := range oldRefs {
		repoSet[repo] = true
	}
	for repo := range newRefs {
		repoSet[repo] = true
	}
	repos := make([]string, 0, len(repoSet))
	for repo := range repoSet {
		repos = append(repos, repo)
	}
	sort.Strings(repos)

	var affected []string
	for _, repo := range repos {
		oldBranches, hadOld := oldRefs[repo]
		newBranches, hasNew := newRefs[repo]
		if !hadOld {
			// Newly appearing repository: scan once so any finished
			// unreachable commit in it is surfaced.
			if hasNew {
				affected = append(affected, repo)
			}
			continue
		}
		if !hasNew {
			affected = append(affected, repo)
			continue
		}
		branchSet := map[string]bool{}
		for branch := range oldBranches {
			branchSet[branch] = true
		}
		for branch := range newBranches {
			branchSet[branch] = true
		}
		needScan := false
		for branch := range branchSet {
			oldHead := oldBranches[branch]
			newHead := newBranches[branch]
			if oldHead == newHead {
				continue
			}
			if oldHead == "" {
				// New branch: its own chain is reachable by definition, and
				// any older unreachable history was already covered by the
				// baseline report.
				continue
			}
			if newHead == "" || !d.commitReachableFrom(repo, oldHead, newHead) {
				needScan = true
				break
			}
		}
		if needScan {
			affected = append(affected, repo)
		}
	}
	return affected
}

func (d *daemon) commitReachableFrom(repo, ancestor, head string) bool {
	seen := map[string]bool{}
	for id := head; id != "" && !seen[id]; {
		if id == ancestor {
			return true
		}
		seen[id] = true
		rec, err := d.store.LoadCommit(repo, id)
		if err != nil {
			return false
		}
		id = rec.ParentID
	}
	return false
}

func (d *daemon) scanAllOrphans() {
	for _, o := range d.store.OrphanFinishedCommits() {
		rec, err := d.store.LoadCommit(o.Repo, o.ID)
		if err != nil {
			continue
		}
		d.surfaceOrphan(o.Repo, o.Branch, rec, "finished commit is not reachable from any branch ref")
	}
}

func (d *daemon) scanRepoOrphans(repo string, refs map[string]string) {
	reachable := map[string]bool{}
	for _, head := range refs {
		for id := head; id != "" && !reachable[id]; {
			reachable[id] = true
			rec, err := d.store.LoadCommit(repo, id)
			if err != nil {
				break
			}
			id = rec.ParentID
		}
	}
	entries, err := os.ReadDir(filepath.Join(d.store.RepoDir(repo), "commits"))
	if err != nil {
		return
	}
	for _, e := range entries {
		if e.IsDir() || filepath.Ext(e.Name()) != ".json" {
			continue
		}
		id := strings.TrimSuffix(e.Name(), ".json")
		if reachable[id] {
			continue
		}
		rec, err := d.store.LoadCommit(repo, id)
		if err != nil || !rec.Finished {
			continue
		}
		d.surfaceOrphan(repo, rec.Branch, rec, "finished commit is not reachable from any branch ref")
	}
}

// checkIncompleteOrphanCandidates uses indexed recovery state only: the
// unresolved-delivery index and the open publication operation journals.
// A crash after the finish record was saved but before the branch head moved
// leaves one of those records naming the commit, so orphan detection does not
// need to rescan historical commits to find it.
func (d *daemon) checkIncompleteOrphanCandidates() {
	if d.store == nil {
		return
	}
	seen := map[string]bool{}
	check := func(repo, branch, commitID string) {
		if commitID == "" {
			return
		}
		stored, err := d.store.LoadCommitByID(commitID)
		if err != nil || stored == nil || !stored.Finished {
			return
		}
		if repo == "" {
			repo = stored.Repo
		}
		if branch == "" {
			branch = stored.Branch
		}
		key := repo + "\x00" + commitID
		if seen[key] {
			return
		}
		seen[key] = true
		if repo != "" && branch != "" &&
			d.commitOnBranch(commitDelivery{Repo: repo, Branch: branch, CommitID: commitID}) {
			return
		}
		d.surfaceOrphan(repo, branch, stored, "publication finished without advancing its branch head")
	}
	for _, rec := range d.unresolvedCommitDeliveries() {
		check(rec.Repo, rec.Branch, rec.CommitID)
	}
	for _, op := range d.allOperationJournals() {
		if op.Kind != opKindPublication {
			continue
		}
		check(op.Repo, op.Branch, op.CommitID)
	}
}
