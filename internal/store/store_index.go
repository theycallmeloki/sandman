package store

// Derived indexing: bounded in-memory shortcuts over the authoritative
// commit/ref files and graph scans built from them. Every index entry is
// validated against or recomputed from the durable state, so dropping one
// only costs a rescan and never changes store behavior.

import (
	"os"
	"path/filepath"
	"sort"
	"strings"

	"sandman/client"
)

// Bounds for the derived commit lookup caches. They are pure shortcuts:
// dropping entries only costs a rescan/re-read and never changes state.
const (
	commitRepoCacheMax = 4096
	openCommitCacheMax = 1024
)

// openCommitCache holds a decoded open commit record together with the
// file identity it was loaded from (or last saved to). A write path reuses
// the record only while the on-disk file still matches that identity, so an
// external edit or replacement is observed exactly as before.
type openCommitCache struct {
	rec  *CommitRec
	info os.FileInfo
}

func commitFileSig(info os.FileInfo) (size int64, mod int64) {
	if info == nil {
		return -1, 0
	}
	return info.Size(), info.ModTime().UnixNano()
}

func sameCommitFile(old, current os.FileInfo) bool {
	if old == nil || current == nil {
		return false
	}
	oldSize, oldMod := commitFileSig(old)
	curSize, curMod := commitFileSig(current)
	return oldSize == curSize && oldMod == curMod && os.SameFile(old, current)
}

func (s *Store) rememberCommitRepo(id, repo string) {
	if id == "" || repo == "" {
		return
	}
	s.cacheMu.Lock()
	if s.commitRepos == nil || len(s.commitRepos) >= commitRepoCacheMax {
		s.commitRepos = map[string]string{}
	}
	s.commitRepos[id] = repo
	s.cacheMu.Unlock()
}

func (s *Store) forgetCommitRepo(id string) {
	s.cacheMu.Lock()
	delete(s.commitRepos, id)
	s.cacheMu.Unlock()
}

func (s *Store) cachedCommitRepo(id string) (string, bool) {
	s.cacheMu.Lock()
	repo, ok := s.commitRepos[id]
	s.cacheMu.Unlock()
	return repo, ok
}

func (s *Store) rememberOpenCommit(rec *CommitRec, info os.FileInfo) {
	if rec == nil || rec.ID == "" || rec.Finished {
		return
	}
	s.cacheMu.Lock()
	if s.openCommits == nil || len(s.openCommits) >= openCommitCacheMax {
		s.openCommits = map[string]openCommitCache{}
	}
	s.openCommits[rec.ID] = openCommitCache{rec: rec, info: info}
	s.cacheMu.Unlock()
}

func (s *Store) forgetOpenCommit(id string) {
	s.cacheMu.Lock()
	delete(s.openCommits, id)
	s.cacheMu.Unlock()
}

func (s *Store) cachedOpenCommit(id string) (openCommitCache, bool) {
	s.cacheMu.Lock()
	entry, ok := s.openCommits[id]
	s.cacheMu.Unlock()
	return entry, ok
}

// loadCommitByID finds a commit record across all repos by id. A resolved
// commit-id → repo mapping short-circuits the directory scan; a stale entry
// (deleted/moved commit) falls back to the scan and is refreshed or dropped.
func (s *Store) LoadCommitByID(commitID string) (*CommitRec, error) {
	if repo, ok := s.cachedCommitRepo(commitID); ok {
		if rec, err := s.LoadCommit(repo, commitID); err == nil {
			return rec, nil
		}
		s.forgetCommitRepo(commitID)
	}
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		if rec, err := s.LoadCommit(e.Name(), commitID); err == nil {
			s.rememberCommitRepo(commitID, e.Name())
			return rec, nil
		}
	}
	return nil, notFound("commit %q not found", commitID)
}

// OrphanCommit is a finished revision that no branch ref reaches. It is a
// recovery observation, never an automatic collection candidate: a branch
// retarget can legitimately leave an old revision off every ref, and a
// collector would discard durable data that a later retarget (or a tag-like
// reference) could re-expose. Recovery surfaces these instead.
type OrphanCommit struct {
	Repo     string
	ID       string
	Branch   string
	ParentID string
}

// OrphanFinishedCommits lists every finished commit in every repository
// (including the internal spec repo) that is not reachable by parent links
// from any branch head. The scan holds the store's read lock, so it observes
// one consistent ref/record state. It only reads: nothing is deleted.
func (s *Store) OrphanFinishedCommits() []OrphanCommit {
	s.mu.RLock()
	defer s.mu.RUnlock()
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return nil
	}
	var out []OrphanCommit
	for _, e := range entries {
		if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		repo := e.Name()
		reachable := map[string]bool{}
		refs, err := os.ReadDir(filepath.Join(s.RepoDir(repo), "refs"))
		if err == nil {
			for _, ref := range refs {
				if ref.IsDir() || strings.HasPrefix(ref.Name(), refTempPrefix) {
					continue
				}
				b, err := os.ReadFile(filepath.Join(s.RepoDir(repo), "refs", ref.Name()))
				if err != nil {
					continue
				}
				id := strings.TrimSpace(string(b))
				for id != "" && !reachable[id] {
					reachable[id] = true
					rec, err := s.LoadCommit(repo, id)
					if err != nil {
						break
					}
					id = rec.ParentID
				}
			}
		}
		commits, err := os.ReadDir(filepath.Join(s.RepoDir(repo), "commits"))
		if err != nil {
			continue
		}
		for _, ce := range commits {
			if ce.IsDir() || !strings.HasSuffix(ce.Name(), ".json") {
				continue
			}
			id := strings.TrimSuffix(ce.Name(), ".json")
			if reachable[id] {
				continue
			}
			rec, err := s.LoadCommit(repo, id)
			if err != nil || !rec.Finished {
				continue
			}
			// Terminal managed non-publication states are intentional
			// dispositions, not orphaned publication failures.
			if client.IsTerminalManagedLifecycle(rec.Lifecycle) {
				continue
			}
			out = append(out, OrphanCommit{Repo: repo, ID: rec.ID, Branch: rec.Branch, ParentID: rec.ParentID})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Repo != out[j].Repo {
			return out[i].Repo < out[j].Repo
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// chainFromHead lists the commit ids of a branch from the head down to
// (excluding) stopAt, oldest first — the backlog a stopped pipeline must
// process on restart.
func (s *Store) ChainFromHead(repo, branch, stopAt string) []string {
	var chain []string
	id := s.HeadCommit(repo, branch)
	for id != "" && id != stopAt {
		chain = append(chain, id)
		rec, err := s.LoadCommit(repo, id)
		if err != nil {
			break
		}
		id = rec.ParentID
	}
	for i, j := 0, len(chain)-1; i < j; i, j = i+1, j-1 {
		chain[i], chain[j] = chain[j], chain[i]
	}
	return chain
}
