package store

// Resolved-view checkpoints: a materialized ResolveView result stored next
// to the repository's commit records. A checkpoint is pure derived indexing
// state: the commit graph is authoritative, every load is validated against
// the commit record it claims to represent (commit id, parent link, own ops
// digest, and an entries digest), and any read/parse/digest failure falls
// back to a full ancestry replay. Checkpoints may be deleted at any time;
// rebuildCheckpoints reconstructs them, and the next finish after a deletion
// rewrites them.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// defaultCheckpointInterval is the ancestry distance between materialized
// view checkpoints: resolving a head replays at most this many commit
// records when the chain is longer than the interval.
const defaultCheckpointInterval = 100

// checkpointVersion is the on-disk checkpoint format version. A mismatch
// invalidates the file (checked before its contents are trusted).
const checkpointVersion = 1

// checkpointEntry is one path's materialized view entry: the same ordered
// parts ViewEntry records, in a form JSON can round-trip.
type checkpointEntry struct {
	Path  string     `json:"path"`
	Parts []ViewPart `json:"parts"`
}

// checkpointFile is the persisted form of a materialized view. CommitDigest
// binds it to the exact commit record (parent link + ops + empty flag) that
// was resolved; Digest covers the entries so a truncated or partially
// rewritten file cannot be mistaken for a valid checkpoint.
type checkpointFile struct {
	Version      int               `json:"version"`
	Commit       string            `json:"commit"`
	Repo         string            `json:"repo"`
	Depth        int               `json:"depth"`
	CommitDigest string            `json:"commitDigest"`
	Entries      []checkpointEntry `json:"entries"`
	Digest       string            `json:"digest"`
}

func (s *Store) checkpointInterval() int {
	if s.checkpointEvery <= 0 {
		return defaultCheckpointInterval
	}
	return s.checkpointEvery
}

func (s *Store) checkpointDir(repo string) string {
	return filepath.Join(s.RepoDir(repo), "checkpoints")
}

func (s *Store) checkpointPath(repo, id string) string {
	return filepath.Join(s.checkpointDir(repo), id+".json")
}

// commitStateDigest fingerprints the parts of a commit record that define
// its contribution to a resolved view. A checkpoint built from a different
// version of the record (a garbage-collection reparent, a record rewrite)
// is rejected.
func commitStateDigest(rec *CommitRec) string {
	h := sha256.New()
	fmt.Fprintf(h, "parent=%s\nempty=%t\n", rec.ParentID, rec.Empty)
	ops, _ := json.Marshal(rec.Ops) // fileOp is JSON-safe; a store error is impossible here
	h.Write(ops)
	return hex.EncodeToString(h.Sum(nil))
}

// checkpointIndexLocked returns the repo's set of checkpoint ids, building
// it from the directory the first time (a restart starts with an empty
// in-memory index; the files are the durable truth).
func (s *Store) checkpointIndexLocked(repo string) map[string]struct{} {
	if s.ckIndex == nil {
		s.ckIndex = map[string]map[string]struct{}{}
	}
	if m, ok := s.ckIndex[repo]; ok {
		return m
	}
	m := map[string]struct{}{}
	entries, err := os.ReadDir(s.checkpointDir(repo))
	if err == nil {
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
				continue
			}
			m[strings.TrimSuffix(e.Name(), ".json")] = struct{}{}
		}
	}
	s.ckIndex[repo] = m
	return m
}

func (s *Store) hasCheckpoint(repo, id string) bool {
	s.ckMu.Lock()
	defer s.ckMu.Unlock()
	_, ok := s.checkpointIndexLocked(repo)[id]
	return ok
}

// forgetCheckpoint drops one unusable checkpoint from the index and disk, so
// a corrupt file is not retried on every resolve. Deletion is safe: the
// commit ancestry is authoritative and rebuildCheckpoints can recreate it.
func (s *Store) forgetCheckpoint(repo, id string) {
	s.ckMu.Lock()
	defer s.ckMu.Unlock()
	if m, ok := s.ckIndex[repo]; ok {
		delete(m, id)
	}
	os.Remove(s.checkpointPath(repo, id))
}

// dropCheckpoints invalidates every checkpoint of a repo: called when an
// already-finished commit record is rewritten, because its contribution (or
// its ancestry) may differ from what any descendant checkpoint replayed.
func (s *Store) dropCheckpoints(repo string) {
	s.ckMu.Lock()
	defer s.ckMu.Unlock()
	delete(s.ckIndex, repo)
	os.RemoveAll(s.checkpointDir(repo))
}

func checkpointEntries(view map[string]ViewEntry) []checkpointEntry {
	paths := make([]string, 0, len(view))
	for p := range view {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	entries := make([]checkpointEntry, 0, len(paths))
	for _, p := range paths {
		entries = append(entries, checkpointEntry{
			Path:  p,
			Parts: append([]ViewPart(nil), view[p].parts...),
		})
	}
	return entries
}

func checkpointEntriesDigest(entries []checkpointEntry) (string, error) {
	b, err := json.Marshal(entries)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), nil
}

// loadCheckpoint materializes a checkpoint if, and only if, it is valid for
// this exact commit record. Any mismatch is treated as a cache miss and the
// offending file is discarded; the caller then replays the ancestry.
func (s *Store) loadCheckpoint(rec *CommitRec) (map[string]ViewEntry, int, bool) {
	b, err := os.ReadFile(s.checkpointPath(rec.Repo, rec.ID))
	if err != nil {
		return nil, 0, false
	}
	var cf checkpointFile
	if err := json.Unmarshal(b, &cf); err != nil ||
		cf.Version != checkpointVersion ||
		cf.Commit != rec.ID ||
		cf.Repo != rec.Repo ||
		cf.Depth <= 0 ||
		cf.CommitDigest != commitStateDigest(rec) {
		s.forgetCheckpoint(rec.Repo, rec.ID)
		return nil, 0, false
	}
	digest, err := checkpointEntriesDigest(cf.Entries)
	if err != nil || digest != cf.Digest {
		s.forgetCheckpoint(rec.Repo, rec.ID)
		return nil, 0, false
	}
	view := make(map[string]ViewEntry, len(cf.Entries))
	for _, e := range cf.Entries {
		view[e.Path] = ViewEntry{parts: append([]ViewPart(nil), e.Parts...)}
	}
	return view, cf.Depth, true
}

// writeCheckpoint atomically stores a materialized view (tmp + rename; a
// crash leaves the previous file or no file, never a half-written one).
func (s *Store) writeCheckpoint(rec *CommitRec, view map[string]ViewEntry, depth int) error {
	if s.noCheckpoints || rec.Empty || !rec.Finished || depth <= 0 {
		return nil
	}
	entries := checkpointEntries(view)
	digest, err := checkpointEntriesDigest(entries)
	if err != nil {
		return err
	}
	cf := checkpointFile{
		Version:      checkpointVersion,
		Commit:       rec.ID,
		Repo:         rec.Repo,
		Depth:        depth,
		CommitDigest: commitStateDigest(rec),
		Entries:      entries,
		Digest:       digest,
	}
	b, err := json.Marshal(cf)
	if err != nil {
		return err
	}
	dir := s.checkpointDir(rec.Repo)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, rec.ID+".tmp-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name)
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(name, s.checkpointPath(rec.Repo, rec.ID)); err != nil {
		return err
	}
	s.ckMu.Lock()
	s.checkpointIndexLocked(rec.Repo)[rec.ID] = struct{}{}
	s.ckMu.Unlock()
	return nil
}

// maybeCheckpoint advances the materialized view for a newly finished commit
// once its chain has grown an interval past the nearest checkpoint.
// Checkpoint I/O never fails a commit: the records are authoritative and any
// error only loses a future replay shortcut.
func (s *Store) maybeCheckpoint(rec *CommitRec) {
	if s.noCheckpoints || rec.Empty || !rec.Finished {
		return
	}
	interval := s.checkpointInterval()
	if interval <= 0 || s.hasCheckpoint(rec.Repo, rec.ID) {
		return
	}
	view, depth, replay := s.resolveView(rec)
	if depth == 0 || replay < interval {
		return
	}
	_ = s.writeCheckpoint(rec, view, depth)
}

// rebuildCheckpoints discards a repo's checkpoints and reconstructs them
// from the commit records in ancestry order, keeping every replayed chain
// within one interval. It is the maintenance/test path after a checkpoint
// loss or corruption: the commit records alone determine every materialized
// view.
func (s *Store) rebuildCheckpoints(repo string) error {
	if !ValidName(repo) {
		return fmt.Errorf("invalid repo name %q", repo)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := os.Stat(s.RepoDir(repo)); err != nil {
		return notFound("repo %q not found", repo)
	}
	s.dropCheckpoints(repo)
	entries, err := os.ReadDir(filepath.Join(s.RepoDir(repo), "commits"))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	recs := make(map[string]*CommitRec, len(entries))
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		id := strings.TrimSuffix(e.Name(), ".json")
		rec, err := s.LoadCommit(repo, id)
		if err != nil {
			continue
		}
		recs[id] = rec
	}
	depths := make(map[string]int, len(recs))
	// depthOf computes a commit's non-empty ancestry length iteratively and
	// memoizes every commit on the way up (no recursion over long chains).
	depthOf := func(start *CommitRec) int {
		var path []*CommitRec
		cur := start
		base := 0
		for cur != nil && !cur.Empty {
			if d, ok := depths[cur.ID]; ok {
				base = d
				break
			}
			path = append(path, cur)
			if cur.ParentID == "" {
				break
			}
			parent, ok := recs[cur.ParentID]
			if !ok {
				break
			}
			cur = parent
		}
		for i := len(path) - 1; i >= 0; i-- {
			base++
			depths[path[i].ID] = base
		}
		return depths[start.ID]
	}
	ids := make([]string, 0, len(recs))
	for id := range recs {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool {
		di, dj := depthOf(recs[ids[i]]), depthOf(recs[ids[j]])
		if di != dj {
			return di < dj
		}
		return ids[i] < ids[j]
	})
	interval := s.checkpointInterval()
	for _, id := range ids {
		rec := recs[id]
		if !rec.Finished || rec.Empty {
			continue
		}
		if depthOf(rec) == 0 {
			continue
		}
		view, depth, replay := s.resolveView(rec)
		if depth == 0 || replay < interval {
			continue
		}
		if err := s.writeCheckpoint(rec, view, depth); err != nil {
			return err
		}
	}
	return nil
}
