package provenance

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// Index is the durable, rebuildable reverse provenance index over one
// platform state directory. It is a projection only: Set/Delete append
// checksummed operations, Rebuild writes a complete deterministic snapshot
// atomically, and any corrupt/missing/wrong-version file is reported through
// Load/EnsureLoaded so the caller can rebuild it from authoritative records.
type Index struct {
	mu        sync.RWMutex
	path      string
	entries   map[string]Entry
	loaded    bool
	valid     bool
	lastErr   error
	lines     int
	sig       fileSig
	rebuiltAt string
	fault     func(string) error
}

type fileSig struct {
	valid bool
	size  int64
	mod   int64
}

// Status reports derived index state for diagnostics. It never includes
// authoritative data.
type Status struct {
	Path                   string `json:"path"`
	Format                 string `json:"format"`
	Version                int    `json:"version"`
	ProjectionVersion      int    `json:"projectionVersion"`
	ClassifierRulesVersion int    `json:"classifierRulesVersion"`
	Loaded                 bool   `json:"loaded"`
	Valid                  bool   `json:"valid"`
	NeedsRebuild           bool   `json:"needsRebuild"`
	Entries                int    `json:"entries"`
	Lines                  int    `json:"lines"`
	FileSize               int64  `json:"fileSize"`
	RebuiltAt              string `json:"rebuiltAt,omitempty"`
	LastError              string `json:"lastError,omitempty"`
}

// RebuildReport reports one completed deterministic rebuild.
type RebuildReport struct {
	Path      string `json:"path"`
	Entries   int    `json:"entries"`
	Bytes     int64  `json:"bytes"`
	RebuiltAt string `json:"rebuiltAt"`
}

// NewIndex returns an unloaded index bound to path.
func NewIndex(path string) *Index {
	return &Index{
		path:    path,
		entries: map[string]Entry{},
	}
}

// Path returns the durable index file path.
func (ix *Index) Path() string { return ix.path }

// SetFault installs a crash-injection seam for snapshot writes. Production
// leaves it nil.
func (ix *Index) SetFault(fn func(string) error) {
	ix.mu.Lock()
	ix.fault = fn
	ix.mu.Unlock()
}

// SetFaultForTest is the exported equivalent kept for tests in other
// packages.
func (ix *Index) SetFaultForTest(fn func(string) error) { ix.SetFault(fn) }

func indexSig(path string) fileSig {
	st, err := os.Stat(path)
	if err != nil {
		return fileSig{}
	}
	return fileSig{valid: true, size: st.Size(), mod: st.ModTime().UnixNano()}
}

func (ix *Index) sigMatchesLocked() bool {
	cur := indexSig(ix.path)
	return cur.valid && ix.sig.valid && cur.size == ix.sig.size && cur.mod == ix.sig.mod
}

func (ix *Index) updateSigLocked() {
	ix.sig = indexSig(ix.path)
}

// loadLocked reads the durable file. Missing or corrupt files clear the
// in-memory map and mark the index invalid; the file is never repaired here.
func (ix *Index) loadLocked() error {
	entries, lines, err := DecodeFileWithCount(ix.path)
	if err != nil {
		ix.entries = map[string]Entry{}
		ix.loaded = false
		ix.valid = false
		ix.lines = 0
		ix.sig = fileSig{}
		if errors.Is(err, os.ErrNotExist) {
			ix.lastErr = nil
		} else {
			ix.lastErr = err
		}
		return err
	}
	ix.entries = entries
	ix.loaded = true
	ix.valid = true
	ix.lines = lines
	ix.lastErr = nil
	ix.updateSigLocked()
	return nil
}

// Load reads and validates the durable index file, replacing any in-memory
// state. A missing file returns os.ErrNotExist; a corrupt/wrong-version file
// returns an error wrapping ErrCorrupt.
func (ix *Index) Load() error {
	ix.mu.Lock()
	defer ix.mu.Unlock()
	return ix.loadLocked()
}

// EnsureLoaded loads the file when not already loaded and unchanged on disk.
func (ix *Index) EnsureLoaded() error {
	ix.mu.RLock()
	if ix.loaded && ix.valid && ix.sigMatchesLocked() {
		ix.mu.RUnlock()
		return nil
	}
	ix.mu.RUnlock()
	ix.mu.Lock()
	defer ix.mu.Unlock()
	if ix.loaded && ix.valid && ix.sigMatchesLocked() {
		return nil
	}
	return ix.loadLocked()
}

// Ready reports whether a valid, unchanged index is loaded in memory.
func (ix *Index) Ready() bool {
	ix.mu.RLock()
	defer ix.mu.RUnlock()
	return ix.loaded && ix.valid && ix.sigMatchesLocked()
}

// Get returns one entry. The file is loaded lazily if needed; a changed or
// corrupt file surfaces an error so the caller rebuilds.
func (ix *Index) Get(repo, commit string) (Entry, bool, error) {
	if !ValidRepo(repo) || !ValidCommit(commit) {
		return Entry{}, false, fmt.Errorf("invalid provenance key %s/%s", repo, commit)
	}
	if err := ix.EnsureLoaded(); err != nil {
		return Entry{}, false, err
	}
	ix.mu.RLock()
	defer ix.mu.RUnlock()
	e, ok := ix.entries[Key(repo, commit)]
	return e, ok, nil
}

// Entries returns a deterministic sorted copy of every entry.
func (ix *Index) Entries() ([]Entry, error) {
	if err := ix.EnsureLoaded(); err != nil {
		return nil, err
	}
	ix.mu.RLock()
	defer ix.mu.RUnlock()
	out := make([]Entry, 0, len(ix.entries))
	for _, e := range ix.entries {
		out = append(out, e)
	}
	return SortEntries(out), nil
}

// Keys returns the sorted entry keys currently indexed.
func (ix *Index) Keys() ([]string, error) {
	entries, err := ix.Entries()
	if err != nil {
		return nil, err
	}
	keys := make([]string, 0, len(entries))
	for _, e := range entries {
		keys = append(keys, Key(e.Repo, e.Commit))
	}
	return keys, nil
}

// Invalidate removes the durable file and clears in-memory state so the next
// query/observer rebuilds from authoritative records.
func (ix *Index) Invalidate() error {
	ix.mu.Lock()
	defer ix.mu.Unlock()
	return ix.invalidateLocked()
}

func (ix *Index) invalidateLocked() error {
	ix.entries = map[string]Entry{}
	ix.loaded = false
	ix.valid = false
	ix.lines = 0
	ix.sig = fileSig{}
	ix.lastErr = nil
	if err := os.Remove(ix.path); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

// ensureWritableLoadedLocked makes the in-memory index ready for an append.
// A missing file is created with a valid header; a corrupt file is rejected
// so the caller rebuilds instead of appending to garbage.
func (ix *Index) ensureWritableLoadedLocked() error {
	if ix.loaded && ix.valid && ix.sigMatchesLocked() {
		return nil
	}
	// The file disappeared out from under an in-memory valid projection:
	// restore the complete validated projection rather than silently
	// dropping every other entry.
	if ix.loaded && ix.valid && len(ix.entries) > 0 && !indexSig(ix.path).valid {
		entries := make([]Entry, 0, len(ix.entries))
		for _, e := range ix.entries {
			entries = append(entries, e)
		}
		if werr := WriteSnapshot(ix.path, entries, nil); werr != nil {
			return werr
		}
		ix.lines = 1 + len(entries)
		ix.lastErr = nil
		ix.updateSigLocked()
		return nil
	}
	err := ix.loadLocked()
	if err == nil {
		return nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if werr := WriteSnapshot(ix.path, []Entry{}, nil); werr != nil {
		return werr
	}
	ix.entries = map[string]Entry{}
	ix.loaded = true
	ix.valid = true
	ix.lines = 1
	ix.lastErr = nil
	ix.updateSigLocked()
	return nil
}

// Put appends a full-entry replacement after the authoritative record was
// written. Identical recordHash values are a durable no-op. Any failure
// removes and invalidates the derived file; callers must treat index errors
// as best-effort and never fail the authoritative write.
func (ix *Index) Put(entry Entry) error {
	if err := entry.Validate(); err != nil {
		return err
	}
	ix.mu.Lock()
	defer ix.mu.Unlock()
	if err := ix.ensureWritableLoadedLocked(); err != nil {
		_ = ix.invalidateLocked()
		return err
	}
	key := Key(entry.Repo, entry.Commit)
	if old, ok := ix.entries[key]; ok && old.RecordHash == entry.RecordHash {
		return nil
	}
	line, err := EncodeLine(Payload{Op: OpPut, Key: key, Entry: &entry})
	if err != nil {
		return err
	}
	if err := ix.appendLineLocked(line); err != nil {
		_ = ix.invalidateLocked()
		return err
	}
	ix.entries[key] = entry
	ix.lines++
	ix.lastErr = nil
	ix.updateSigLocked()
	if ix.shouldCompactLocked() {
		if err := ix.compactLocked(); err != nil {
			_ = ix.invalidateLocked()
			return err
		}
	}
	return nil
}

// Delete appends a delete tombstone when the key is currently indexed. A
// missing index file is already empty, so deletion is a no-op there.
func (ix *Index) Delete(repo, commit string) error {
	if !ValidRepo(repo) || !ValidCommit(commit) {
		return fmt.Errorf("invalid provenance key %s/%s", repo, commit)
	}
	key := Key(repo, commit)
	ix.mu.Lock()
	defer ix.mu.Unlock()
	if err := ix.loadLocked(); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	if _, ok := ix.entries[key]; !ok {
		return nil
	}
	line, err := EncodeLine(Payload{Op: OpDelete, Key: key})
	if err != nil {
		return err
	}
	if err := ix.appendLineLocked(line); err != nil {
		_ = ix.invalidateLocked()
		return err
	}
	delete(ix.entries, key)
	ix.lines++
	ix.lastErr = nil
	ix.updateSigLocked()
	if ix.shouldCompactLocked() {
		if err := ix.compactLocked(); err != nil {
			_ = ix.invalidateLocked()
			return err
		}
	}
	return nil
}

// RemoveRepo deterministically removes every entry for repo by rewriting a
// compact snapshot of the remaining entries.
func (ix *Index) RemoveRepo(repo string) error {
	if !ValidRepo(repo) {
		return fmt.Errorf("invalid provenance repo %q", repo)
	}
	ix.mu.Lock()
	defer ix.mu.Unlock()
	if err := ix.loadLocked(); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		_ = ix.invalidateLocked()
		return err
	}
	removed := false
	remaining := make([]Entry, 0, len(ix.entries))
	for _, e := range ix.entries {
		if e.Repo == repo {
			removed = true
			continue
		}
		remaining = append(remaining, e)
	}
	if !removed {
		return nil
	}
	if err := WriteSnapshot(ix.path, remaining, nil); err != nil {
		_ = ix.invalidateLocked()
		return err
	}
	next := make(map[string]Entry, len(remaining))
	for _, e := range remaining {
		next[Key(e.Repo, e.Commit)] = e
	}
	ix.entries = next
	ix.loaded = true
	ix.valid = true
	ix.lines = 1 + len(remaining)
	ix.lastErr = nil
	ix.updateSigLocked()
	return nil
}

func (ix *Index) appendLineLocked(line []byte) error {
	f, err := os.OpenFile(ix.path, os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	if _, err := f.Write(line); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

func (ix *Index) shouldCompactLocked() bool {
	if len(ix.entries) == 0 {
		return ix.lines > 64
	}
	limit := 2*len(ix.entries) + 16
	if limit < 64 {
		limit = 64
	}
	return ix.lines > limit
}

func (ix *Index) compactLocked() error {
	entries := make([]Entry, 0, len(ix.entries))
	for _, e := range ix.entries {
		entries = append(entries, e)
	}
	if err := WriteSnapshot(ix.path, entries, nil); err != nil {
		return err
	}
	ix.lines = 1 + len(entries)
	ix.updateSigLocked()
	return nil
}

// Rebuild replaces the durable index with a complete deterministic snapshot
// produced by project. The index write lock is held across projection and
// the atomic swap so concurrent observers cannot append to the old file
// after the snapshot is installed. A crash/failure before rename leaves the
// previous file intact; a failure after rename surfaces an error while the
// new valid snapshot remains on disk.
func (ix *Index) Rebuild(project func() ([]Entry, error)) (RebuildReport, error) {
	ix.mu.Lock()
	defer ix.mu.Unlock()
	entries, err := project()
	if err != nil {
		return RebuildReport{Path: ix.path}, err
	}
	sorted := SortEntries(entries)
	fault := ix.fault
	if err := WriteSnapshot(ix.path, sorted, fault); err != nil {
		return RebuildReport{Path: ix.path}, err
	}
	next := make(map[string]Entry, len(sorted))
	for _, e := range sorted {
		next[Key(e.Repo, e.Commit)] = e
	}
	ix.entries = next
	ix.loaded = true
	ix.valid = true
	ix.lines = 1 + len(sorted)
	ix.lastErr = nil
	ix.updateSigLocked()
	ix.rebuiltAt = time.Now().UTC().Format(time.RFC3339Nano)
	st, _ := os.Stat(ix.path)
	var size int64
	if st != nil {
		size = st.Size()
	}
	return RebuildReport{
		Path:      ix.path,
		Entries:   len(sorted),
		Bytes:     size,
		RebuiltAt: ix.rebuiltAt,
	}, nil
}

// Status inspects the index, loading a valid current file without rebuilding
// and marking an externally modified/corrupt/missing file as needing
// rebuild.
func (ix *Index) Status() Status {
	_ = ix.EnsureLoaded()
	ix.mu.RLock()
	defer ix.mu.RUnlock()
	st, _ := os.Stat(ix.path)
	var size int64
	if st != nil {
		size = st.Size()
	}
	valid := ix.loaded && ix.valid && ix.sigMatchesLocked()
	s := Status{
		Path:                   ix.path,
		Format:                 Format,
		Version:                Version,
		ProjectionVersion:      ProjectionVersion,
		ClassifierRulesVersion: ClassifierRulesVersion,
		Loaded:                 ix.loaded,
		Valid:                  valid,
		Entries:                len(ix.entries),
		Lines:                  ix.lines,
		FileSize:               size,
		RebuiltAt:              ix.rebuiltAt,
	}
	if ix.lastErr != nil {
		s.LastError = ix.lastErr.Error()
	}
	s.NeedsRebuild = !valid
	return s
}

// RebuildFile is a small convenience for directly writing a deterministic
// snapshot (used by migration/backfill fixtures).
func RebuildFile(path string, entries []Entry) (RebuildReport, error) {
	ix := NewIndex(path)
	return ix.Rebuild(func() ([]Entry, error) { return entries, nil })
}

// EnsureParentDir creates the directory holding path (tests/backfill).
func EnsureParentDir(path string) error { return os.MkdirAll(filepath.Dir(path), 0o755) }
