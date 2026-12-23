package store

// Durable transaction primitives: commit-record persistence (tmp+rename and
// checkpoint invalidation), the open-commit write cache handoff, atomic
// branch-ref replacement, and content-addressed blob writes. Callers hold
// the store lock where required; these helpers preserve the exact on-disk
// formats and atomicity boundaries.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
)

// writeCommitRecord is the durable write shared by SaveCommit and the
// open-commit mutation paths: it preserves the checkpoint invalidation and
// tmp+rename atomicity of SaveCommit, and records the commit's repo so a
// later LoadCommitByID need not rescan every repository.
func (s *Store) writeCommitRecord(rec *CommitRec) error {
	// Rewriting an already-finished record changes an ancestry node the
	// graph treats as immutable (garbage collection relinks surviving
	// children of deleted commits this way). Every checkpoint in the repo
	// may have replayed that node, and — unlike a new commit appended at
	// the head — no checkpoint can detect the change from its own record,
	// so invalidate the repo's shortcuts and let the next resolution fall
	// back to the authoritative chain.
	if rec.Finished {
		if old, err := os.ReadFile(s.CommitPath(rec.Repo, rec.ID)); err == nil {
			var prev struct {
				Finished bool `json:"finished"`
			}
			if json.Unmarshal(old, &prev) == nil && prev.Finished {
				s.dropCheckpoints(rec.Repo)
			}
		}
	}
	b, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	dir := filepath.Join(s.RepoDir(rec.Repo), "commits")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp := filepath.Join(dir, rec.ID+".tmp")
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, s.CommitPath(rec.Repo, rec.ID)); err != nil {
		return err
	}
	s.rememberCommitRepo(rec.ID, rec.Repo)
	return nil
}

// SaveCommit persists a commit record and invalidates any cached open-commit
// copy: callers outside the store's mutation paths may hold a record loaded
// elsewhere, so the next write must re-read the authoritative file.
func (s *Store) SaveCommit(rec *CommitRec) error {
	if err := s.writeCommitRecord(rec); err != nil {
		return err
	}
	s.forgetOpenCommit(rec.ID)
	return nil
}

// saveCommitCached persists a record produced by an in-store open-commit
// mutation whose caller started from a shallow copy of the cached record.
// The new immutable snapshot is cached only after the durable write succeeds.
func (s *Store) saveCommitCached(rec *CommitRec) error {
	if err := s.writeCommitRecord(rec); err != nil {
		return err
	}
	if rec.Finished {
		s.forgetOpenCommit(rec.ID)
		return nil
	}
	info, err := os.Stat(s.CommitPath(rec.Repo, rec.ID))
	if err != nil {
		s.forgetOpenCommit(rec.ID)
		return nil
	}
	s.rememberOpenCommit(rec, info)
	return nil
}

// LoadCommitForWrite returns the cached decoded record for an open commit
// while its file identity still matches, otherwise it loads and caches a
// fresh decode. Callers must hold the store write lock and must copy the
// returned record (shallow struct copy) before mutating it; the cached
// record itself is never mutated.
func (s *Store) loadCommitForWrite(commitID string) (*CommitRec, error) {
	if entry, ok := s.cachedOpenCommit(commitID); ok {
		if info, err := os.Stat(s.CommitPath(entry.rec.Repo, commitID)); err == nil && sameCommitFile(entry.info, info) {
			return entry.rec, nil
		}
		s.forgetOpenCommit(commitID)
	}
	rec, err := s.LoadCommitByID(commitID)
	if err != nil {
		return nil, err
	}
	if !rec.Finished {
		if info, statErr := os.Stat(s.CommitPath(rec.Repo, rec.ID)); statErr == nil {
			s.rememberOpenCommit(rec, info)
		}
	}
	return rec, nil
}

// writeBlob stores content under its sha256 and returns the hex digest.
func (s *Store) WriteBlob(data []byte) (string, error) {
	sum := sha256.Sum256(data)
	sha := hex.EncodeToString(sum[:])
	p := s.ObjectPath(sha)
	if _, err := os.Stat(p); err == nil {
		return sha, nil // already stored (dedupe)
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return "", err
	}
	if err := os.WriteFile(p, data, 0o644); err != nil {
		return "", err
	}
	return sha, nil
}

func (s *Store) ReadBlob(sha string) ([]byte, error) {
	return os.ReadFile(s.ObjectPath(sha))
}

// refTempPrefix names the transient file SetHead renames over a ref; a
// branch listing skips it so an in-flight write is never reported as a
// branch.
const refTempPrefix = ".ref-tmp-"

// setHead moves a branch ref, creating the refs dir and default marker on
// the first commit. Callers hold s.mu.
func (s *Store) setHeadLocked(repo, branch, id string) error {
	refs := filepath.Join(s.RepoDir(repo), "refs")
	if err := os.MkdirAll(refs, 0o755); err != nil {
		return err
	}
	// a branch is one ref file: on a case-insensitive filesystem "Feature"
	// and "feature" are one ref, so pointing the second would silently move
	// the first branch's head — and answer success. This is the single funnel
	// for branch writes (commit finish, branch create, job output advance).
	if err := CaseNameCollision("branch", refs, branch, ""); err != nil {
		return err
	}
	// the ref is replaced atomically: readers (HeadCommit, branch listing,
	// workflow triggers) never observe a partially written head, and a
	// crash mid-write leaves the old head intact rather than a truncated id.
	f, err := os.CreateTemp(refs, refTempPrefix+"*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp) // no-op after a successful rename
	if _, err := f.WriteString(id + "\n"); err != nil {
		f.Close()
		return err
	}
	if err := f.Chmod(0o644); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, filepath.Join(refs, branch)); err != nil {
		return err
	}
	if _, err := os.Stat(filepath.Join(s.RepoDir(repo), "default")); os.IsNotExist(err) {
		if err := os.WriteFile(filepath.Join(s.RepoDir(repo), "default"), []byte(branch+"\n"), 0o644); err != nil {
			return err
		}
	}
	return nil
}

// SetHead moves a branch ref under the store's write lock. It is the
// low-level ref primitive; branch-creating API paths use RetargetBranch so
// the target commit is loaded, validated as finished, and made the head
// atomically with respect to commit finalization and open-commit writes.
func (s *Store) SetHead(repo, branch, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.setHeadLocked(repo, branch, id)
}
