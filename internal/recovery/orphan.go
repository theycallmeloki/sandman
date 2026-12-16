package recovery

// Orphan detection and incremental checkpoint.
//
// store.OrphanFinishedCommits scans every commit record in every repository.
// That is the right baseline when no checkpoint exists (a fresh state, a
// legacy state, or a corrupt/missing checkpoint), but paying it on every
// startup makes recovery cost proportional to total commit history. Instead
// a durable checkpoint records the branch-ref snapshot observed by the last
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

	"sandman/internal/publication"
	"sandman/internal/store"
)

const orphanCheckpointVersion = 1

// OrphanEntry is one finished-but-unreachable revision observation.
type OrphanEntry struct {
	Repo       string `json:"repo"`
	CommitID   string `json:"commitId"`
	Branch     string `json:"branch,omitempty"`
	ParentID   string `json:"parentId,omitempty"`
	BranchHead string `json:"branchHead,omitempty"`
	Reason     string `json:"reason"`
	DetectedAt string `json:"detectedAt"`
}

// OrphanReport is the durable observation file.
type OrphanReport struct {
	GeneratedAt string        `json:"generatedAt"`
	Orphans     []OrphanEntry `json:"orphans,omitempty"`
}

type orphanCheckpoint struct {
	Version   int                          `json:"version"`
	UpdatedAt string                       `json:"updatedAt,omitempty"`
	Refs      map[string]map[string]string `json:"refs"`
}

// RecoveryDir is the recovery state directory.
func RecoveryDir(stateDir string) string {
	return filepath.Join(stateDir, "recovery")
}

// OrphanReportPath is the durable orphan report path.
func OrphanReportPath(stateDir string) string {
	return filepath.Join(RecoveryDir(stateDir), "orphans.json")
}

// OrphanCheckpointPath is the derived incremental orphan checkpoint path.
func OrphanCheckpointPath(stateDir string) string {
	return filepath.Join(RecoveryDir(stateDir), "orphan-checkpoint.json")
}

// LoadOrphanReport reads the durable orphan report.
func LoadOrphanReport(stateDir string) (OrphanReport, error) {
	var rep OrphanReport
	b, err := os.ReadFile(OrphanReportPath(stateDir))
	if err != nil {
		return rep, err
	}
	err = json.Unmarshal(b, &rep)
	return rep, err
}

func (c *Coordinator) loadOrphanCheckpoint() (orphanCheckpoint, bool) {
	var cp orphanCheckpoint
	b, err := os.ReadFile(OrphanCheckpointPath(c.stateDir))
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

func (c *Coordinator) saveOrphanCheckpoint(refs map[string]map[string]string) error {
	b, err := json.Marshal(orphanCheckpoint{
		Version:   orphanCheckpointVersion,
		UpdatedAt: store.Now(),
		Refs:      refs,
	})
	if err != nil {
		return err
	}
	if err := os.MkdirAll(RecoveryDir(c.stateDir), 0o755); err != nil {
		return err
	}
	path := OrphanCheckpointPath(c.stateDir)
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// snapshotBranchRefs captures every repository's branch heads for the
// checkpoint diff. Repositories without branches are included so a repository
// appearing later is noticed.
func (c *Coordinator) snapshotBranchRefs() (map[string]map[string]string, error) {
	repos, err := c.store.ListRepoNames()
	if err != nil {
		return nil, err
	}
	if _, err := os.Stat(c.store.RepoDir("spec")); err == nil {
		repos = append(repos, "spec")
		sort.Strings(repos)
	}
	refs := make(map[string]map[string]string, len(repos))
	for _, repo := range repos {
		branches, err := c.store.BranchRefs(repo)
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

// ReconcileOrphans surfaces finished commits that no branch ref reaches. It
// uses the durable orphan checkpoint and indexed incomplete-publication
// candidates so steady-state cost scales with ref changes and unresolved
// work rather than total commit history; a missing or corrupt checkpoint
// falls back to the full store scan and rebuilds the checkpoint. Startup-only:
// a live writer may legitimately be between the store's two finalization
// halves.
func (c *Coordinator) ReconcileOrphans() {
	if c.store == nil {
		return
	}
	c.reconcileOrphanCommitsIncremental()
}

func (c *Coordinator) reconcileOrphanCommitsIncremental() {
	current, err := c.snapshotBranchRefs()
	if err != nil {
		log.Printf("recovery: snapshot branch refs: %v", err)
		return
	}
	c.checkIncompleteOrphanCandidates()
	cp, ok := c.loadOrphanCheckpoint()
	if !ok {
		c.scanAllOrphans()
		if err := c.saveOrphanCheckpoint(current); err != nil {
			log.Printf("recovery: write orphan checkpoint: %v", err)
		}
		return
	}
	for _, repo := range c.orphanAffectedRepos(cp.Refs, current) {
		c.scanRepoOrphans(repo, current[repo])
	}
	if err := c.saveOrphanCheckpoint(current); err != nil {
		log.Printf("recovery: write orphan checkpoint: %v", err)
	}
}

// orphanAffectedRepos returns the repositories whose commit histories must be
// rescanned: refs changed in a way that can strand reachable commits (branch
// delete, retarget, or a new repository). Append-only head advances and new
// branches cannot orphan previously reachable commits.
func (c *Coordinator) orphanAffectedRepos(oldRefs, newRefs map[string]map[string]string) []string {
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
			if newHead == "" || !c.commitReachableFrom(repo, oldHead, newHead) {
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

func (c *Coordinator) commitReachableFrom(repo, ancestor, head string) bool {
	seen := map[string]bool{}
	for id := head; id != "" && !seen[id]; {
		if id == ancestor {
			return true
		}
		seen[id] = true
		rec, err := c.store.LoadCommit(repo, id)
		if err != nil {
			return false
		}
		id = rec.ParentID
	}
	return false
}

func (c *Coordinator) scanAllOrphans() {
	for _, o := range c.store.OrphanFinishedCommits() {
		rec, err := c.store.LoadCommit(o.Repo, o.ID)
		if err != nil {
			continue
		}
		c.SurfaceOrphan(o.Repo, o.Branch, rec, "finished commit is not reachable from any branch ref")
	}
}

func (c *Coordinator) scanRepoOrphans(repo string, refs map[string]string) {
	reachable := map[string]bool{}
	for _, head := range refs {
		for id := head; id != "" && !reachable[id]; {
			reachable[id] = true
			rec, err := c.store.LoadCommit(repo, id)
			if err != nil {
				break
			}
			id = rec.ParentID
		}
	}
	entries, err := os.ReadDir(filepath.Join(c.store.RepoDir(repo), "commits"))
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
		rec, err := c.store.LoadCommit(repo, id)
		if err != nil || !rec.Finished {
			continue
		}
		c.SurfaceOrphan(repo, rec.Branch, rec, "finished commit is not reachable from any branch ref")
	}
}

// checkIncompleteOrphanCandidates uses indexed recovery state only: the
// unresolved-delivery index and the open publication operation journals.
// A crash after the finish record was saved but before the branch head moved
// leaves one of those records naming the commit, so orphan detection does not
// need to rescan historical commits to find it.
func (c *Coordinator) checkIncompleteOrphanCandidates() {
	if c.store == nil {
		return
	}
	seen := map[string]bool{}
	check := func(repo, branch, commitID string) {
		if commitID == "" {
			return
		}
		stored, err := c.store.LoadCommitByID(commitID)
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
			c.commitOnBranch(publication.Record{Repo: repo, Branch: branch, CommitID: commitID}) {
			return
		}
		c.SurfaceOrphan(repo, branch, stored, "publication finished without advancing its branch head")
	}
	if c.publication != nil {
		for _, rec := range c.publication.Unresolved() {
			check(rec.Repo, rec.Branch, rec.CommitID)
		}
	}
	for _, op := range c.journal.All() {
		if op.Kind != KindPublication {
			continue
		}
		check(op.Repo, op.Branch, op.CommitID)
	}
}

// SurfaceOrphan records a finished-but-unreachable revision in the durable
// recovery report and the log. It never removes the commit, its objects, or
// any ref: the observation is the remedy.
func (c *Coordinator) SurfaceOrphan(repo, branch string, rec *store.CommitRec, reason string) {
	if rec == nil || rec.ID == "" {
		return
	}
	release := func() {}
	if c.hooks.LockOrphanReport != nil {
		release = c.hooks.LockOrphanReport()
	}
	defer release()

	var rep OrphanReport
	if b, err := os.ReadFile(OrphanReportPath(c.stateDir)); err == nil {
		if json.Unmarshal(b, &rep) != nil {
			rep = OrphanReport{}
		}
	}
	for _, o := range rep.Orphans {
		if o.Repo == repo && o.CommitID == rec.ID {
			return
		}
	}
	head := ""
	if c.store != nil && branch != "" {
		head = c.store.HeadCommit(repo, branch)
	}
	rep.GeneratedAt = store.Now()
	rep.Orphans = append(rep.Orphans, OrphanEntry{
		Repo:       repo,
		CommitID:   rec.ID,
		Branch:     branch,
		ParentID:   rec.ParentID,
		BranchHead: head,
		Reason:     reason,
		DetectedAt: store.Now(),
	})
	b, err := json.MarshalIndent(rep, "", "  ")
	if err != nil {
		log.Printf("orphan %s/%s: encode report: %v", repo, rec.ID, err)
		return
	}
	if err := os.MkdirAll(RecoveryDir(c.stateDir), 0o755); err != nil {
		log.Printf("orphan %s/%s: report dir: %v", repo, rec.ID, err)
		return
	}
	path := OrphanReportPath(c.stateDir)
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		log.Printf("orphan %s/%s: write report: %v", repo, rec.ID, err)
		return
	}
	if err := os.Rename(tmp, path); err != nil {
		log.Printf("orphan %s/%s: publish report: %v", repo, rec.ID, err)
		return
	}
	log.Printf("recovery: finished commit %s in repo %q is not reachable from any branch ref (%s); surfaced, not deleted", rec.ID, repo, reason)
}
