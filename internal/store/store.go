package store

// The data store: repositories, revisions (commits), and files, stored as
// plain files under <state>/repos/<repo>/ — Rule of Transparency. The
// layout is git-like: branch refs are one-line files, every commit is a
// JSON record listing the files written in it, and file content is stored
// once, content-addressed by sha256.
//
//	repos/<repo>/default          primary branch name (first committed)
//	repos/<repo>/refs/<branch>    commit id at the branch head
//	repos/<repo>/commits/<id>.json
//	repos/<repo>/objects/<aa>/<bbbb…>   blob content
//
// A commit's files are the paths written during it; the readable view at a
// commit merges its parents' files (child wins). A commit finished with the
// empty flag has no view at all: nothing is readable through it, even at
// the branch head.
import (
	"archive/tar"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"sandman/client"
)

// Store is the daemon's data-plane store. One global mutex is plenty:
// the API surface is a single writer and readers resolve views from
// immutable commit records.
type Store struct {
	dir string
	// state is the daemon's state directory — dir's parent. The
	// case-sensitivity guards probe it: it is the filesystem the job
	// staging directories (which views are materialized into) also live on.
	state string
	mu    sync.RWMutex
	// onFinish, when set, is called after every commit finish — the
	// daemon's state-change broadcast for the blocking waits.
	onFinish func()
	// onCommitEvent, when set, is called after durable commit lifecycle
	// changes with the store lock released: "finish" (managed commits),
	// "lifecycle" (abandoned/retained/discarded), or "delete_repo". It is a
	// best-effort observer (the provenance index) and never runs under mu.
	eventMu       sync.RWMutex
	onCommitEvent func(kind, repo, commitID string)
	// finishFault, when non-nil, is the crash-injection seam at the
	// finalization boundary: tests stop after the finished record is saved
	// (before the head moves) or after the head advanced. Production
	// leaves it nil.
	finishFault func(step string) error
	// stagedCommitFault, when non-nil, is the crash-injection seam at the
	// staged upload publication boundary: tests stop after the CAS object
	// moved (before the commit operation is saved) or after the commit
	// record is saved. Production leaves it nil.
	stagedCommitFault func(step string) error
	// checkpointEvery is the ancestry depth interval at which a finished
	// commit's resolved view is materialized as a checkpoint. The commit
	// records remain authoritative: a checkpoint is only a replay
	// shortcut, validated against the commit record and discarded on any
	// failure or record rewrite. Zero means the default.
	checkpointEvery int
	// noCheckpoints disables reading and writing view checkpoints. It is
	// a test/benchmark seam (the benchmark measures the authoritative
	// fallback path); production leaves it false.
	noCheckpoints bool
	// ckMu guards ckIndex and checkpoint file writes. ResolveView is a
	// read path (callers may hold only RLock), so the checkpoint index
	// cannot ride the store mutex.
	ckMu    sync.Mutex
	ckIndex map[string]map[string]struct{}

	// cacheMu guards the two derived in-memory shortcuts: resolved
	// commit-id → repo locations and the last decoded open-commit records.
	// Both are bounded and validated against the authoritative file before
	// use; a miss or mismatch falls back to the directory scan/read path.
	cacheMu     sync.Mutex
	commitRepos map[string]string
	openCommits map[string]openCommitCache
}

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

// defaultCheckpointInterval is the ancestry distance between materialized
// view checkpoints: resolving a head replays at most this many commit
// records when the chain is longer than the interval.
const defaultCheckpointInterval = 100

// Finalization crash-injection steps: the two non-atomic halves of a
// finish (record saved, then branch head moved).
const (
	FaultAfterSaveCommit = "after-save-commit"
	FaultAfterSetHead    = "after-set-head"
)

// fileEntry is one file written in a commit (legacy supersede model,
// decoded only for pre-append records).
type fileEntry struct {
	Path string `json:"path"`
	SHA  string `json:"sha"` // hex sha256 of the content
	Size uint64 `json:"size"`
}

// fileOp is one write operation in a commit, in write order: an append
// an overwrite that replaces accumulated content, or a
// delete tombstone. Order within the commit is load-bearing — a
// delete then a write leaves only the write; a write then a delete leaves
// nothing.
type fileOp struct {
	Path      string `json:"path"`
	SHA       string `json:"sha"` // hex sha256 of the written bytes ("" for a delete)
	Size      uint64 `json:"size"`
	Overwrite bool   `json:"overwrite,omitempty"` // replace accumulated content
	Delete    bool   `json:"delete,omitempty"`    // tombstone
	// OperationID is the durable idempotency identity of an operation-backed
	// write (resumable upload completion). It is additive and absent on
	// legacy/ordinary file writes; a retried upload completion finds the
	// applied operation by this id instead of appending a duplicate.
	OperationID string `json:"operationId,omitempty"`
}

// ViewPart is one contribution to a path's accumulated content in the
// resolved view: an append contributes its bytes, an overwrite resets the
// accumulation and starts a new one ().
type ViewPart struct {
	SHA       string
	Size      uint64
	Overwrite bool
}

// ViewEntry is a path's accumulated content in a resolved view. Content
// is resolved lazily (bytes/hash on demand): the view itself only records
// the ordered contributions, so path-only consumers (globs, sizes) never
// pay for concatenation.
type ViewEntry struct {
	parts []ViewPart
}

// Parts is the entry's write history: the file parts (overwrite/append
// segments) that produced its current content, in order.
func (e ViewEntry) Parts() []ViewPart { return e.parts }

// NewViewEntry constructs a ViewEntry from ordered parts. It is used by
// dataset replication materialization to publish a verified origin view by
// reference without re-reading or rewriting blob bytes.
func NewViewEntry(parts []ViewPart) ViewEntry {
	return ViewEntry{parts: append([]ViewPart(nil), parts...)}
}

// size is the accumulated byte count: an overwrite resets the sum, an
// append adds to it (zero-byte parts are no-ops either way.
func (e ViewEntry) Size() uint64 {
	var n uint64
	for _, p := range e.parts {
		if p.Overwrite {
			n = p.Size
		} else {
			n += p.Size
		}
	}
	return n
}

// bytes concatenates the accumulated content in order, resetting the
// buffer at each overwrite contribution.
func (e ViewEntry) Bytes(s *Store) ([]byte, error) {
	var buf []byte
	for _, p := range e.parts {
		b, err := s.ReadBlob(p.SHA)
		if err != nil {
			return nil, err
		}
		if p.Overwrite {
			buf = buf[:0]
		}
		buf = append(buf, b...)
	}
	return buf, nil
}

// hash is the hex sha256 of the accumulated content — the path's content
// identity at this revision (datum dedup keys, hash equality).
func (e ViewEntry) Hash(s *Store) (string, error) {
	b, err := e.Bytes(s)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), nil
}

// CommitRec is the persisted form of a commit.
type CommitRec struct {
	ID          string `json:"id"`
	Repo        string `json:"repo"`
	Branch      string `json:"branch"`
	Description string `json:"description,omitempty"`
	ParentID    string `json:"parentId,omitempty"`
	Started     bool   `json:"started"`
	// CreatedAt is the commit's creation time (UTC RFC3339Nano), the
	// ordering key for schedules like cron ticks.
	CreatedAt string   `json:"createdAt,omitempty"`
	Finished  bool     `json:"finished"`
	Empty     bool     `json:"empty"`
	Ops       []fileOp `json:"ops,omitempty"`
	// Provenance is the revision's derivation: the source commits it
	// consumes, transitively. A spout commit records its pipeline's
	// specification commit (the epoch it belongs to); a job's
	// output commit records its input commits and their own provenance.
	// Inspect exposes it so epochs and subvenance are observable.
	Provenance []string `json:"provenance,omitempty"`
	// Managed lifecycle fields are additive and only set for job-managed
	// output commits. Lifecycle is "abandoned", "retained", or "discarded"
	// for terminal non-published revisions; those records are Finished so
	// they are never open-commit leaks and never advance a branch head.
	Lifecycle       string `json:"lifecycle,omitempty"`
	LifecycleReason string `json:"lifecycleReason,omitempty"`
	LifecycleAt     string `json:"lifecycleAt,omitempty"`
	ManagedJobID    string `json:"managedJobId,omitempty"`
	ManagedPipeline string `json:"managedPipeline,omitempty"`
	// Files/Deleted are the legacy supersede-model fields, decoded only
	// for records written before the append model (loadCommit converts
	// them to ops; new records never set them).
	Files   []fileEntry `json:"files,omitempty"`
	Deleted []string    `json:"deleted,omitempty"`
}

const DefaultBranch = "master"

func New(stateDir string) *Store {
	return &Store{
		dir:             filepath.Join(stateDir, "repos"),
		state:           stateDir,
		checkpointEvery: defaultCheckpointInterval,
		ckIndex:         map[string]map[string]struct{}{},
	}
}

// SetOnFinish installs the callback invoked after every commit finish
// (the daemon's state-change broadcast for the blocking waits).
func (s *Store) SetOnFinish(fn func()) { s.onFinish = fn }

// SetOnCommitEvent installs the durable commit lifecycle observer. The
// callback always runs after the store write lock is released.
func (s *Store) SetOnCommitEvent(fn func(kind, repo, commitID string)) {
	s.eventMu.Lock()
	s.onCommitEvent = fn
	s.eventMu.Unlock()
}

func (s *Store) notifyCommitEvent(kind, repo, commitID string) {
	s.eventMu.RLock()
	fn := s.onCommitEvent
	s.eventMu.RUnlock()
	if fn != nil {
		fn(kind, repo, commitID)
	}
}

// SetFinishFault installs the finalization crash-injection hook. It is a
// test seam: production never sets it, and a nil hook is a no-op.
func (s *Store) SetFinishFault(fn func(step string) error) { s.finishFault = fn }

// Dir is the store's root: the parent of every repo directory, including
// the hidden internal repositories (the consistency check walks all of
// them, not just the visible listing).
func (s *Store) Dir() string { return s.dir }

// ---- name and path validation ----

// ErrNotFound marks a store error as "the named resource does not exist".
// The daemon's HTTP classifier maps it to 404 by type (errors.Is), never
// by message text.
var ErrNotFound = errors.New("not found")

// notFound marks a store error as not-found. The returned error's message
// is the caller's message, byte-identical to an unwrapped fmt.Errorf.
func notFound(format string, args ...any) error {
	return &markerError{msg: fmt.Sprintf(format, args...), marker: ErrNotFound}
}

type markerError struct {
	msg    string
	marker error
}

func (e *markerError) Error() string { return e.msg }
func (e *markerError) Unwrap() error { return e.marker }

// ErrStaleHead marks a FinishCommit refusal: the branch head moved since
// the commit was opened, so closing it would orphan the commit that moved
// the head. The commit stays open; the caller inspects its diff, rebases it
// onto the current head (when clean), and finishes it again.
var ErrStaleHead = errors.New("stale branch head")

// StaleHeadError reports a commit whose expected parent is no longer the
// branch head. Expected is the commit's parent (the head it was opened on,
// empty for a branch with no head); Actual is the branch head at finish.
// CommitID identifies the open commit for the recovery commands.
type StaleHeadError struct {
	Repo     string
	Branch   string
	Expected string
	Actual   string
	CommitID string
}

func (e *StaleHeadError) Error() string {
	id := e.CommitID
	if id == "" {
		id = "COMMIT_ID"
	}
	return fmt.Sprintf("stale branch head in repo %q branch %q for commit %s: expected head %q, actual head %q — inspect with `sandman commit diff %s --against %s`, rebase with `sandman commit rebase %s --onto %s --expect %s`, then finish with `sandman commit finish %s` (or recover in one step with `sandman commit recover %s --expect %s`)",
		e.Repo, e.Branch, id, e.Expected, e.Actual,
		id, e.Branch, id, e.Branch, e.Actual, id, id, e.Actual)
}

func (e *StaleHeadError) Unwrap() error { return ErrStaleHead }

// ErrCommitNotFinished marks a branch retarget refusal: a branch head may
// only point at a finished commit, so an open commit cannot become visible
// through a branch ref and later writes to it cannot alter that head.
var ErrCommitNotFinished = errors.New("commit not finished")

// UnfinishedCommitError reports an attempt to point a branch at a commit
// that has not finished. The commit stays open and the branch ref is not
// modified.
type UnfinishedCommitError struct {
	Repo     string
	Branch   string
	CommitID string
}

func (e *UnfinishedCommitError) Error() string {
	return fmt.Sprintf("commit %q in repo %q is not finished; cannot point branch %q at it",
		e.CommitID, e.Repo, e.Branch)
}

func (e *UnfinishedCommitError) Unwrap() error { return ErrCommitNotFinished }

// Now returns the current UTC time in the wire format every durable
// record timestamp uses (RFC3339Nano).
func Now() string { return time.Now().UTC().Format(time.RFC3339Nano) }

// ValidName rejects names that could escape the store directory or collide
// with store internals. It accepts any name that is a safe state-dir path
// component — no path separators, not "..", no leading dot — so pipeline
// names may contain hyphens and underscores: names like "my-pipeline_01"
// are legal.
func ValidName(name string) bool {
	return name != "" && name != "." && name != ".." &&
		!strings.HasPrefix(name, ".") &&
		!strings.ContainsAny(name, `/\`)
}

// validPath rejects file paths that could escape a directory when
// materialized on disk.
func validPath(p string) bool {
	if p == "" || strings.HasPrefix(p, "/") {
		return false
	}
	for _, comp := range strings.Split(p, "/") {
		if comp == "" || comp == "." || comp == ".." {
			return false
		}
	}
	return true
}

// ---- low-level record I/O ----

// TarDir writes dir's tree to tw as tar entries rooted at prefix. Missing
// dirs and non-dir roots are skipped; files ending in .tmp (mid-rename
// scratch) never enter an archive.
func (s *Store) TarDir(tw *tar.Writer, dir, prefix string) error {
	return s.TarDirFiltered(tw, dir, prefix, nil)
}

// TarDirFiltered is TarDir with a skip predicate: skip is called with each
// path relative to dir (slash-separated) and whether it is a directory. A
// skipped directory prunes its whole subtree. A nil predicate skips
// nothing.
func (s *Store) TarDirFiltered(tw *tar.Writer, dir, prefix string, skip func(rel string, isDir bool) bool) error {
	return s.TarDirFilteredWithHashes(tw, dir, prefix, skip, nil)
}

// TarDirFilteredWithHashes is TarDirFiltered with a callback for every
// regular file actually written to the archive. The callback receives the
// archive path, byte size and SHA-256 of the exact bytes copied into the
// tar stream, so a backup manifest can verify archive integrity without a
// second read of a changing source tree.
func (s *Store) TarDirFilteredWithHashes(tw *tar.Writer, dir, prefix string, skip func(rel string, isDir bool) bool, record func(path string, size int64, sha string) error) error {
	info, err := os.Stat(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	if !info.IsDir() {
		return nil
	}
	prev := ""
	return filepath.Walk(dir, func(p string, fi os.FileInfo, err error) error {
		if err != nil {
			// Unlocked roots are captured while writers and retention may
			// rename or remove entries after the parent listing was read.
			// A vanished entry is omitted from the snapshot; the capture
			// of the archive metadata stays internally consistent because
			// every emitted file was read successfully.
			if errors.Is(err, os.ErrNotExist) {
				return nil
			}
			return err
		}
		if fi.IsDir() && p == dir {
			return nil // children carry the prefix
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if skip != nil && skip(rel, fi.IsDir()) {
			if fi.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if !fi.IsDir() && strings.HasSuffix(fi.Name(), ".tmp") {
			return nil
		}
		defer func() { prev = p }()
		if fi.IsDir() {
			hdr := &tar.Header{
				Name:     prefix + "/" + rel + "/",
				Mode:     int64(fi.Mode().Perm()),
				ModTime:  fi.ModTime(),
				Typeflag: tar.TypeDir,
			}
			if err := tw.WriteHeader(hdr); err != nil {
				return fmt.Errorf("backup %s (after %s): %w", p, prev, err)
			}
			return nil
		}
		// Open the regular file before writing its tar header so a file
		// renamed or unlinked after the parent listing can be omitted
		// cleanly instead of emitting a size-bearing header with no
		// payload. Once open, an unlink/rename of the path does not affect
		// the descriptor.
		f, err := os.Open(p)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return nil
			}
			return err
		}
		opened, err := f.Stat()
		if err != nil {
			_ = f.Close()
			if errors.Is(err, os.ErrNotExist) {
				return nil
			}
			return err
		}
		if opened.IsDir() {
			_ = f.Close()
			return nil
		}
		if strings.HasSuffix(opened.Name(), ".tmp") {
			_ = f.Close()
			return nil
		}
		// Copy exactly the stat'd size: the daemon-owned dirs are not
		// under the store lock, and a transform writing into a job's out
		// dir can change a file between stat and copy. A grown file is
		// snapshotted at its stat-time prefix (consistent point-in-time
		// semantics).
		size := opened.Size()
		hdr := &tar.Header{
			Name:     prefix + "/" + rel,
			Mode:     int64(opened.Mode().Perm()),
			ModTime:  opened.ModTime(),
			Typeflag: tar.TypeReg,
			Size:     size,
		}
		if err := tw.WriteHeader(hdr); err != nil {
			_ = f.Close()
			return fmt.Errorf("backup %s (after %s): %w", p, prev, err)
		}
		h := sha256.New()
		_, copyErr := io.CopyN(io.MultiWriter(tw, h), f, size)
		_ = f.Close()
		if copyErr != nil {
			return fmt.Errorf("backup %s (after %s): %w", p, prev, copyErr)
		}
		if record != nil {
			if err := record(hdr.Name, size, hex.EncodeToString(h.Sum(nil))); err != nil {
				return err
			}
		}
		return nil
	})
}

// BackupTar writes the store's durable state — repositories and tags —
// into tw (the caller owns the tar stream). The store's write lock is
// held for the whole copy: in the single-writer design the mutex is the
// buffer — pending repo writes queue on it and land after the snapshot,
// so a captured ref can never point at a commit missing from the archive.
func (s *Store) BackupTar(tw *tar.Writer) error {
	return s.BackupTarWithHashes(tw, nil)
}

// BackupTarWithHashes is BackupTar with the per-file hash callback from
// TarDirFilteredWithHashes. The store's write lock still covers both the
// repository and tag subtrees so a captured ref always points at a commit
// present in the same archive.
func (s *Store) BackupTarWithHashes(tw *tar.Writer, record func(path string, size int64, sha string) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.TarDirFilteredWithHashes(tw, s.dir, "repos", nil, record); err != nil {
		return err
	}
	if err := s.TarDirFilteredWithHashes(tw, filepath.Join(filepath.Dir(s.dir), "tags"), "tags", nil, record); err != nil {
		return err
	}
	return nil
}

func (s *Store) RepoDir(name string) string {
	return filepath.Join(s.dir, name)
}

func (s *Store) CommitPath(repo, id string) string {
	return filepath.Join(s.RepoDir(repo), "commits", id+".json")
}

func (s *Store) ObjectPath(sha string) string {
	return filepath.Join(s.dir, ".objects", sha[:2], sha[2:])
}

// loadCommit reads a commit record, converting the legacy supersede
// model (Files + Deleted) to the ordered-ops model on the way in: old
// records wrote child-wins, which the op model expresses as overwrites
// with the deletions applied first (matching the old resolveView order).
func (s *Store) LoadCommit(repo, id string) (*CommitRec, error) {
	b, err := os.ReadFile(s.CommitPath(repo, id))
	if err != nil {
		return nil, err
	}
	var rec CommitRec
	if err := json.Unmarshal(b, &rec); err != nil {
		return nil, err
	}
	if len(rec.Ops) == 0 && (len(rec.Files) > 0 || len(rec.Deleted) > 0) {
		for _, d := range rec.Deleted {
			rec.Ops = append(rec.Ops, fileOp{Path: d, Delete: true})
		}
		for _, f := range rec.Files {
			rec.Ops = append(rec.Ops, fileOp{Path: f.Path, SHA: f.SHA, Size: f.Size, Overwrite: true})
		}
		rec.Files = nil
		rec.Deleted = nil
	}
	return &rec, nil
}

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

// ---- repositories ----

func (s *Store) CreateRepo(name string) error {
	if !ValidName(name) {
		return fmt.Errorf("invalid repo name %q", name)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	dir := s.RepoDir(name)
	if _, err := os.Stat(dir); err == nil {
		// a case-insensitive filesystem resolves "foo" to an existing
		// "Foo": name the colliding repo instead of claiming this one exists
		if err := CaseNameCollision("repo", s.dir, name, ""); err != nil {
			return err
		}
		return fmt.Errorf("repo %q already exists", name)
	}
	return os.MkdirAll(dir, 0o755)
}

// DeleteRepo removes a repository. Deletion must not depend on the serving
// membership that existed at creation: a repo with a finished commit remains
// deletable after the set of serving instances has changed, because the
// registry retains no stale placement that breaks the delete, and non-forced
// deletion succeeds and removes the repo from listing. The internal
// pipeline-specification repository is protected unconditionally: any
// deletion attempt through the public repository API is rejected with an
// error, it is never listed as a user repo, it is recreated empty on daemon
// start and reset, and its commits remain durable references.
func (s *Store) DeleteRepo(name string, force bool) (err error) {
	if !ValidName(name) {
		return fmt.Errorf("invalid repo name %q", name)
	}
	if name == "spec" {
		// the internal pipeline-specification repository is protected
		// unconditionally
		return fmt.Errorf("the spec repo cannot be deleted")
	}
	s.mu.Lock()
	deleted := false
	defer func() {
		s.mu.Unlock()
		if deleted {
			s.notifyCommitEvent("delete_repo", name, "")
		}
	}()
	if _, err := os.Stat(s.RepoDir(name)); err != nil {
		return notFound("repo %q not found", name)
	}
	if !force {
		// a pipeline's output repository is protected from accidental
		// deletion; force is the explicit override
		if _, err := os.Stat(filepath.Join(filepath.Dir(s.dir), "pipelines", name+".json")); err == nil {
			return fmt.Errorf("repo %q is the output of pipeline %q; force required", name, name)
		}
	}
	if err := os.RemoveAll(s.RepoDir(name)); err != nil {
		return err
	}
	s.dropCheckpoints(name)
	deleted = true
	return nil
}

// branches lists the branch names of a repo from its refs directory.
func (s *Store) Branches(name string) []string {
	entries, err := os.ReadDir(filepath.Join(s.RepoDir(name), "refs"))
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		if !e.IsDir() {
			out = append(out, e.Name())
		}
	}
	sort.Strings(out)
	return out
}

// inspectRepo reports the repo with its primary branch's head size: the
// reported size is the total byte count of the files in the primary branch's
// head revision — the head commit's resolved view is summed, so files on
// other branches never count and files written through implicit commits do.
// Pipeline output repositories report the same accounting, so an output repo
// reports the size of its head (never 0 after processing); deleting a head
// commit shrinks both the input and the output repository by exactly the
// contributed bytes.
func (s *Store) InspectRepo(name string) (client.Repo, error) {
	if !ValidName(name) {
		return client.Repo{}, fmt.Errorf("invalid repo name %q", name)
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	dir := s.RepoDir(name)
	if _, err := os.Stat(dir); err != nil {
		return client.Repo{}, notFound("repo %q not found", name)
	}
	r := client.Repo{Name: name, Branches: s.Branches(name)}
	if headID := s.PrimaryHead(name); headID != "" {
		if rec, err := s.LoadCommit(name, headID); err == nil {
			for _, f := range s.ResolveView(rec) {
				r.SizeBytes += f.Size()
			}
		}
	}
	return r, nil
}

// ListRepoNames lists user repositories without inspecting a head view.
// The DAG endpoint needs repo refs (branches are read separately), not the
// head's recursively resolved size — ListRepos would walk commit ancestry
// for every repo.
func (s *Store) ListRepoNames() ([]string, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var out []string
	for _, e := range entries {
		if e.IsDir() && !strings.HasPrefix(e.Name(), ".") && e.Name() != "spec" {
			out = append(out, e.Name())
		}
	}
	sort.Strings(out)
	return out, nil
}

func (s *Store) ListRepos() ([]client.Repo, error) {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var out []client.Repo
	for _, e := range entries {
		if e.IsDir() && !strings.HasPrefix(e.Name(), ".") && e.Name() != "spec" {
			// "spec" is the internal pipeline-definition repository and is
			// not a user repository
			if r, err := s.InspectRepo(e.Name()); err == nil {
				out = append(out, r)
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// primaryHead returns the id of the head commit of the primary branch.
func (s *Store) PrimaryHead(repo string) string {
	b, err := os.ReadFile(filepath.Join(s.RepoDir(repo), "default"))
	if err != nil {
		return ""
	}
	return s.HeadCommit(repo, strings.TrimSpace(string(b)))
}

func (s *Store) HeadCommit(repo, branch string) string {
	b, err := os.ReadFile(filepath.Join(s.RepoDir(repo), "refs", branch))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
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

// RetargetBranch atomically validates a finished commit in repo and points
// branch at it. Loading the commit, checking its repo and finished state,
// and moving the ref all happen under the same store write lock that
// finalization uses to save a finished record and advance its own branch
// head, so a retarget racing a commit finish is linearizable and an open
// commit can never become a branch head. On refusal the ref is untouched;
// an unfinished target returns *UnfinishedCommitError (wrapping
// ErrCommitNotFinished).
func (s *Store) RetargetBranch(repo, branch, head string) (*CommitRec, error) {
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
	if err := s.setHeadLocked(repo, branch, head); err != nil {
		return nil, err
	}
	return rec, nil
}

// validBranchName rejects names that would escape the refs dir or embed a
// path separator: a branch is exactly one ref file.
func validBranchName(b string) bool {
	return b != "" && b != "." && b != ".." && !strings.ContainsAny(b, "/\\")
}

// branchRefs lists the repo's branches with their head commit ids (one
// ref file per branch). A fresh repo with no finished commit has no refs
// dir and lists empty.
func (s *Store) BranchRefs(repo string) ([]client.Branch, error) {
	if !ValidName(repo) {
		return nil, fmt.Errorf("invalid repo name %q", repo)
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if _, err := os.Stat(s.RepoDir(repo)); err != nil {
		return nil, notFound("repo %q not found", repo)
	}
	entries, err := os.ReadDir(filepath.Join(s.RepoDir(repo), "refs"))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	out := make([]client.Branch, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() || strings.HasPrefix(e.Name(), refTempPrefix) {
			continue
		}
		id, err := os.ReadFile(filepath.Join(s.RepoDir(repo), "refs", e.Name()))
		if err != nil {
			continue
		}
		out = append(out, client.Branch{Repo: repo, Branch: e.Name(), Head: strings.TrimSpace(string(id))})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Branch < out[j].Branch })
	return out, nil
}

// branchHead reads one branch's head commit id.
func (s *Store) BranchHead(repo, branch string) (string, error) {
	if !ValidName(repo) {
		return "", fmt.Errorf("invalid repo name %q", repo)
	}
	if !validBranchName(branch) {
		return "", fmt.Errorf("invalid branch name %q", branch)
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if _, err := os.Stat(s.RepoDir(repo)); err != nil {
		return "", notFound("repo %q not found", repo)
	}
	id, err := os.ReadFile(filepath.Join(s.RepoDir(repo), "refs", branch))
	if err != nil {
		return "", notFound("branch %q not found", branch)
	}
	return strings.TrimSpace(string(id)), nil
}

// deleteBranch removes the branch ref. The repo's default branch is
// protected: the default marker must keep pointing at an existing ref.
// The branch's commits stay addressable by id.
func (s *Store) DeleteBranch(repo, branch string) error {
	if !ValidName(repo) {
		return fmt.Errorf("invalid repo name %q", repo)
	}
	if !validBranchName(branch) {
		return fmt.Errorf("invalid branch name %q", branch)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := os.Stat(s.RepoDir(repo)); err != nil {
		return notFound("repo %q not found", repo)
	}
	if def, err := os.ReadFile(filepath.Join(s.RepoDir(repo), "default")); err == nil && strings.TrimSpace(string(def)) == branch {
		return fmt.Errorf("cannot delete the default branch %q", branch)
	}
	path := filepath.Join(s.RepoDir(repo), "refs", branch)
	if _, err := os.Stat(path); err != nil {
		return notFound("branch %q not found", branch)
	}
	return os.Remove(path)
}

// ---- commits ----

func newCommitID() string {
	b := make([]byte, 8)
	rand.Read(b)
	return hex.EncodeToString(b)
}

// IsCommitID reports whether s has the commit-id shape (16 hex chars —
// newCommitID). It disambiguates a ref segment between a commit id and a
// branch name: a commit-id ref must address the commit, never
// materialize a phantom branch of that name (F14 — the CLI open-commit
// flow misplaced data by treating the started commit's id as a branch).
func IsCommitID(s string) bool {
	if len(s) != 16 {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

// startCommit opens a new revision on the branch. The repo is created if it
// does not exist (pipeline output repos are born this way). The parent is
// the branch's finished head at start time.
func (s *Store) StartCommit(repo, branch, description string) (client.Commit, error) {
	return s.startCommit(repo, branch, description, "", "")
}

// StartManagedCommit opens a job-managed output commit. The commit records
// its owning job/pipeline so terminal non-publication paths and startup
// recovery can abandon or retain it explicitly without touching user
// commits.
func (s *Store) StartManagedCommit(repo, branch, description, jobID, pipeline string) (client.Commit, error) {
	return s.startCommit(repo, branch, description, jobID, pipeline)
}

func (s *Store) startCommit(repo, branch, description, jobID, pipeline string) (client.Commit, error) {
	if !ValidName(repo) {
		return client.Commit{}, fmt.Errorf("invalid repo name %q", repo)
	}
	if branch == "" {
		branch = DefaultBranch
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := os.MkdirAll(s.RepoDir(repo), 0o755); err != nil {
		return client.Commit{}, err
	}
	rec := &CommitRec{
		ID:              newCommitID(),
		Repo:            repo,
		Branch:          branch,
		Description:     description,
		ParentID:        s.HeadCommit(repo, branch),
		Started:         true,
		CreatedAt:       Now(),
		ManagedJobID:    jobID,
		ManagedPipeline: pipeline,
	}
	if err := s.saveCommitCached(rec); err != nil {
		return client.Commit{}, err
	}
	return rec.Commit(), nil
}

// AbandonManagedCommit transitions an open job-managed output commit to the
// terminal "abandoned" lifecycle state: the record is marked finished so it
// is no longer an open commit, no branch head is advanced, and the record
// and its blobs remain readable as non-destructive evidence. It is
// idempotent for an already-abandoned commit.
func (s *Store) AbandonManagedCommit(commitID, reason string) (client.Commit, error) {
	return s.transitionManagedCommit(commitID, client.CommitLifecycleAbandoned, reason)
}

// RetainManagedCommit transitions an open job-managed output commit to the
// terminal "retained" lifecycle state: the revision is preserved (its staged
// output must already have been written into it) without advancing any
// branch head. It is idempotent for an already-retained commit.
func (s *Store) RetainManagedCommit(commitID, reason string) (client.Commit, error) {
	return s.transitionManagedCommit(commitID, client.CommitLifecycleRetained, reason)
}

// DiscardAbandonedCommit records the non-destructive cleanup acknowledgement
// for an abandoned managed commit: the record, operations, and blobs remain
// intact as evidence, and the lifecycle state becomes "discarded" so it is
// no longer reported as merely abandoned. Only abandoned (or already
// discarded) commits may be discarded.
func (s *Store) DiscardAbandonedCommit(commitID, reason string) (cm client.Commit, err error) {
	s.mu.Lock()
	changed := false
	var repo string
	defer func() {
		s.mu.Unlock()
		if changed {
			s.notifyCommitEvent("lifecycle", repo, commitID)
		}
	}()
	rec, err := s.loadCommitForWrite(commitID)
	if err != nil {
		return client.Commit{}, notFound("commit %q not found", commitID)
	}
	if rec.Lifecycle == client.CommitLifecycleDiscarded {
		return rec.Commit(), nil
	}
	if rec.Lifecycle != client.CommitLifecycleAbandoned {
		return client.Commit{}, fmt.Errorf("commit %q is %s, not abandoned", commitID, managedLifecycleLabel(rec))
	}
	next := *rec
	next.Lifecycle = client.CommitLifecycleDiscarded
	next.LifecycleReason = reason
	next.LifecycleAt = Now()
	if err := s.saveCommitCached(&next); err != nil {
		return client.Commit{}, err
	}
	repo = next.Repo
	changed = true
	return next.Commit(), nil
}

func (s *Store) transitionManagedCommit(commitID, target, reason string) (cm client.Commit, err error) {
	s.mu.Lock()
	changed := false
	var repo string
	defer func() {
		s.mu.Unlock()
		if changed {
			s.notifyCommitEvent("lifecycle", repo, commitID)
		}
	}()
	rec, err := s.loadCommitForWrite(commitID)
	if err != nil {
		return client.Commit{}, notFound("commit %q not found", commitID)
	}
	if rec.Lifecycle == target {
		return rec.Commit(), nil
	}
	if rec.Lifecycle != "" && rec.Lifecycle != client.CommitLifecycleOpen {
		return client.Commit{}, fmt.Errorf("commit %q lifecycle is %s, cannot transition to %s", commitID, rec.Lifecycle, target)
	}
	if !rec.Started || rec.Finished {
		return client.Commit{}, fmt.Errorf("commit %q is not an open managed commit", commitID)
	}
	if target != client.CommitLifecycleAbandoned && target != client.CommitLifecycleRetained {
		return client.Commit{}, fmt.Errorf("invalid managed lifecycle target %q", target)
	}
	next := *rec
	next.Lifecycle = target
	next.LifecycleReason = reason
	next.LifecycleAt = Now()
	// The terminal managed state is also a finished record: it is never an
	// open commit, writes/finish/rebase are refused, and branch refs stay
	// untouched (finishCommitLocked is not called).
	next.Finished = true
	if err := s.saveCommitCached(&next); err != nil {
		return client.Commit{}, err
	}
	repo = next.Repo
	changed = true
	return next.Commit(), nil
}

func managedLifecycleLabel(rec *CommitRec) string {
	if rec.Lifecycle != "" {
		return rec.Lifecycle
	}
	if rec.Finished {
		return client.CommitLifecycleFinished
	}
	return client.CommitLifecycleOpen
}

// ManagedCommitSummary summarizes job-managed commit lifecycle states for
// non-destructive diagnostics.
type ManagedCommitSummary struct {
	Total     int            `json:"total"`
	Open      int            `json:"open"`
	Abandoned int            `json:"abandoned"`
	Retained  int            `json:"retained"`
	Discarded int            `json:"discarded"`
	Reasons   map[string]int `json:"reasons,omitempty"`
}

// ManagedCommitSummary scans all durable commit records and counts managed
// output commit lifecycle states and abandonment/retention reasons. It is
// read-only and never mutates commit history.
func (s *Store) ManagedCommitSummary() ManagedCommitSummary {
	return s.managedCommitSummary("")
}

// ManagedCommitSummaryForRepo is the read-only managed-commit lifecycle
// summary scoped to one repository, used by promotion diagnostics.
func (s *Store) ManagedCommitSummaryForRepo(repo string) ManagedCommitSummary {
	return s.managedCommitSummary(repo)
}

func (s *Store) managedCommitSummary(repo string) ManagedCommitSummary {
	s.mu.RLock()
	defer s.mu.RUnlock()
	sum := ManagedCommitSummary{Reasons: map[string]int{}}
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return sum
	}
	for _, e := range entries {
		if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		if repo != "" && e.Name() != repo {
			continue
		}
		commits, err := os.ReadDir(filepath.Join(s.RepoDir(e.Name()), "commits"))
		if err != nil {
			continue
		}
		for _, ce := range commits {
			if ce.IsDir() || !strings.HasSuffix(ce.Name(), ".json") {
				continue
			}
			b, err := os.ReadFile(filepath.Join(s.RepoDir(e.Name()), "commits", ce.Name()))
			if err != nil {
				continue
			}
			var rec CommitRec
			if err := json.Unmarshal(b, &rec); err != nil || rec.ManagedJobID == "" {
				continue
			}
			sum.Total++
			switch rec.Lifecycle {
			case client.CommitLifecycleAbandoned:
				sum.Abandoned++
			case client.CommitLifecycleRetained:
				sum.Retained++
			case client.CommitLifecycleDiscarded:
				sum.Discarded++
			default:
				if !rec.Finished {
					sum.Open++
				}
			}
			if rec.LifecycleReason != "" {
				sum.Reasons[rec.LifecycleReason]++
			}
		}
	}
	return sum
}

// putFile writes one file into an open commit as an append: a
// path already holding content — in this commit or its ancestry — grows
// by the new bytes at this revision. This is the accumulation
// primitive: the API exposes it only through an explicit ?append=1 (or a
// split upload's fresh numbered record paths) — a plain PUT is the
// replace below, so a repeated upload never grows content nobody asked
// to keep.
func (s *Store) PutFile(commitID, p string, data []byte) error {
	if !validPath(p) {
		return fmt.Errorf("invalid file path %q", p)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, err := s.loadCommitForWrite(commitID)
	if err != nil {
		return notFound("commit %q not found", commitID)
	}
	if !rec.Started || rec.Finished {
		return fmt.Errorf("commit %q is not open for writes", commitID)
	}
	if err := s.checkCommitCase(rec, p); err != nil {
		return err
	}
	sha, err := s.WriteBlob(data)
	if err != nil {
		return err
	}
	next := *rec
	next.Ops = append(next.Ops, fileOp{Path: p, SHA: sha, Size: uint64(len(data))})
	return s.saveCommitCached(&next)
}

// overwriteFile writes one file into an open commit replacing any
// accumulated content at the path: the path's prior content — in
// this commit or its ancestry — is removed and the new bytes become the
// entire content at this revision. This is what a plain PUT of a file
// means (idempotent replace); PutFile is the explicit-append opt-in.
func (s *Store) OverwriteFile(commitID, p string, data []byte) error {
	if !validPath(p) {
		return fmt.Errorf("invalid file path %q", p)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, err := s.loadCommitForWrite(commitID)
	if err != nil {
		return notFound("commit %q not found", commitID)
	}
	if !rec.Started || rec.Finished {
		return fmt.Errorf("commit %q is not open for writes", commitID)
	}
	if err := s.checkCommitCase(rec, p); err != nil {
		return err
	}
	sha, err := s.WriteBlob(data)
	if err != nil {
		return err
	}
	next := *rec
	next.Ops = append(next.Ops, fileOp{Path: p, SHA: sha, Size: uint64(len(data)), Overwrite: true})
	return s.saveCommitCached(&next)
}

// deleteFile tombstones a path in an open commit: the path is
// removed from the branch's view at this revision, whether its content
// came from this commit or the ancestry. Write order within the commit
// decides conflicts — a later write recreates the path with only its own
// content; a later delete removes it again.
func (s *Store) DeleteFile(commitID, p string) error {
	if !validPath(p) {
		return fmt.Errorf("invalid file path %q", p)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, err := s.loadCommitForWrite(commitID)
	if err != nil {
		return notFound("commit %q not found", commitID)
	}
	if !rec.Started || rec.Finished {
		return fmt.Errorf("commit %q is not open for writes", commitID)
	}
	next := *rec
	next.Ops = append(next.Ops, fileOp{Path: p, Delete: true})
	return s.saveCommitCached(&next)
}

// tombstoneRemoved records in a commit the paths that vanished from its
// parent's view: the output side of a deletion. The output revision reflects
// input modifications — a replaced file carries the new content, an added
// file appears, and a deleted file is genuinely absent (tombstoned), never
// stale. Paths present in the parent's view but absent from this output are
// recorded as deletions, so reading the deleted path errors rather than
// returning old or empty content; one output commit is produced per input
// commit, including deletion-only commits.
func (s *Store) TombstoneRemoved(commitID, outDir string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, err := s.loadCommitForWrite(commitID)
	if err != nil {
		return err
	}
	var parent map[string]ViewEntry
	if rec.ParentID != "" {
		if p, err := s.LoadCommit(rec.Repo, rec.ParentID); err == nil {
			parent = s.ResolveView(p)
		}
	}
	newPaths := map[string]bool{}
	_ = WalkFiles(outDir, nil, func(rel string, _ []byte) error {
		newPaths[rel] = true
		return nil
	})
	var removed []string
	for p := range parent {
		if !newPaths[p] {
			removed = append(removed, p)
		}
	}
	sort.Strings(removed)
	next := *rec
	for _, p := range removed {
		next.Ops = append(next.Ops, fileOp{Path: p, Delete: true})
	}
	return s.saveCommitCached(&next)
}

// walkFiles visits every file under dir with its content, following
// symlinks: a symlink to a file yields the target's content at the link's
// path, and a symlink to a directory yields the target's files under the
// link's path prefix (a pipeline may emit symlinked output). A
// depth cap breaks link cycles. linkTarget maps a symlink's target to a
// host path when the target is container-internal (e.g. /sandman/in/...);
// an empty result falls back to the native resolution.
func WalkFiles(dir string, linkTarget func(string) string, visit func(rel string, data []byte) error) error {
	return walkFilesDepth(dir, "", 0, linkTarget, visit)
}

// walkFilesDepth visits files under p with their content, following
// symlinks. Output collection must reject any non-regular file (pipe,
// socket, device) before uploading: reading a FIFO would block forever and
// its content is not storable, so the walk fails with a reason naming the
// special file rather than hanging or uploading garbage.
func walkFilesDepth(p, rel string, depth int, linkTarget func(string) string, visit func(rel string, data []byte) error) error {
	if depth > 64 {
		return fmt.Errorf("symlink depth exceeded at %q", p)
	}
	entries, err := os.ReadDir(p) // follows a symlinked directory
	if err != nil {
		return err
	}
	for _, e := range entries {
		child := filepath.Join(p, e.Name())
		crel := filepath.ToSlash(filepath.Join(rel, e.Name()))
		info, err := os.Lstat(child)
		if err != nil {
			return err
		}
		resolved := child
		if info.Mode()&os.ModeSymlink != 0 {
			target, err := os.Readlink(child)
			if err != nil {
				return err
			}
			if linkTarget != nil {
				if mapped := linkTarget(target); mapped != "" {
					resolved = mapped
				}
			}
			info, err = os.Stat(resolved) // follows the (possibly mapped) target
			if err != nil {
				return err
			}
		}
		if info.IsDir() {
			if err := walkFilesDepth(resolved, crel, depth+1, linkTarget, visit); err != nil {
				return err
			}
			continue
		}
		if !info.Mode().IsRegular() {
			// pipes, sockets, devices: reading a FIFO would block forever
			// and the content is not storable — the job must fail rather
			// than hang or upload garbage
			return fmt.Errorf("output contains special file %q", crel)
		}
		data, err := os.ReadFile(resolved)
		if err != nil {
			return err
		}
		if err := visit(crel, data); err != nil {
			return err
		}
	}
	return nil
}

// addFilesFromDir stores every file under dir into an open commit in one
// batch — the job output uploader (a single job can produce tens of
// thousands of files). Each path is written as an overwrite: job
// output assembly replaces a path's prior content with the job's fresh
// output (a a reprocessed datum's output replaces its prior output;
// unchanged datums' paths are absent from the job's output and carry
// forward through the ancestry). The directory holds the fully assembled
// output, so it must not accumulate over the parent's.
func (s *Store) AddFilesFromDir(commitID, dir string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, err := s.loadCommitForWrite(commitID)
	if err != nil {
		return notFound("commit %q not found", commitID)
	}
	if !rec.Started || rec.Finished {
		return fmt.Errorf("commit %q is not open for writes", commitID)
	}
	var entries []fileOp
	walkErr := WalkFiles(dir, nil, func(rel string, data []byte) error {
		sha, err := s.WriteBlob(data)
		if err != nil {
			return err
		}
		entries = append(entries, fileOp{Path: rel, SHA: sha, Size: uint64(len(data)), Overwrite: true})
		return nil
	})
	if walkErr != nil {
		return walkErr
	}
	// a job's output can introduce a path that differs only in case from an
	// inherited one; on a case-insensitive filesystem the two are the same
	// file, so the assembled revision could not be read back faithfully. The
	// guard builds its path list inside its own gate (nothing is allocated on
	// a case-sensitive filesystem).
	if err := s.checkCommitEntriesCase(rec, entries); err != nil {
		return err
	}
	next := *rec
	next.Ops = append(next.Ops, entries...)
	return s.saveCommitCached(&next)
}

// copyFile copies a file or directory subtree from srcCommit into an open
// dstCommit at dstPath, landing each contained file at dstPath/<relative
// path>. An existing destination path is protected: without overwrite, a
// copy onto a path already in the destination's view (parents included) is
// rejected, while new paths are always writable; with overwrite the copy
// replaces the destination's accumulated content.
func (s *Store) CopyFile(dstCommitID, dstPath, srcCommitID, srcPath string, overwrite bool) error {
	if !validPath(dstPath) {
		return fmt.Errorf("invalid file path %q", dstPath)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	dstRec, err := s.loadCommitForWrite(dstCommitID)
	if err != nil {
		return notFound("commit %q not found", dstCommitID)
	}
	if !dstRec.Started || dstRec.Finished {
		return fmt.Errorf("commit %q is not open for writes", dstCommitID)
	}
	srcView, err := s.ResolveViewByID(srcCommitID)
	if err != nil {
		return err
	}
	type move struct{ src, dst string }
	var moves []move
	if f, ok := srcView[srcPath]; ok && !strings.HasSuffix(srcPath, "/") {
		moves = append(moves, move{src: srcPath, dst: dstPath})
		_ = f
	} else {
		prefix := srcPath + "/"
		found := false
		for p := range srcView {
			if strings.HasPrefix(p, prefix) {
				moves = append(moves, move{src: p, dst: dstPath + "/" + p[len(prefix):]})
				found = true
			}
		}
		if !found {
			return notFound("path %q not found", srcPath)
		}
	}
	dstView := s.ResolveView(dstRec)
	dstPaths := make([]string, 0, len(moves))
	for _, m := range moves {
		dstPaths = append(dstPaths, m.dst)
	}
	if err := s.checkPathsCase(dstView, dstPaths); err != nil {
		return err
	}
	for _, m := range moves {
		if _, exists := dstView[m.dst]; exists && !overwrite {
			return fmt.Errorf("path %q already exists in commit %q", m.dst, dstCommitID)
		}
	}
	next := *dstRec
	for _, m := range moves {
		e := srcView[m.src]
		data, err := e.Bytes(s)
		if err != nil {
			return err
		}
		sha, err := s.WriteBlob(data) // dedupes: identical content, same object
		if err != nil {
			return err
		}
		op := fileOp{Path: m.dst, SHA: sha, Size: e.Size()}
		if overwrite {
			op.Overwrite = true
		}
		next.Ops = append(next.Ops, op)
	}
	return s.saveCommitCached(&next)
}

// PublishView replaces an open commit's resolved view with src: every
// source entry's existing blob parts become the commit's ops, and every
// path in the commit's prior view that src lacks is tombstoned. Content
// is published by reference — a part's SHA already names stored bytes, so
// nothing is read back or rewritten (WriteBlob would dedupe the same
// SHA, but reusing the parts avoids even the read). Paths whose
// accumulated content is already identical are left untouched, so
// re-publishing an unchanged source adds no ops. Nested paths need no
// special case: "a/b" is just a path, and the resolved view decides the
// final tree.
//
// The whole view is validated and assembled before the commit record is
// saved, so a rejected publish leaves the open commit unchanged.
//
// Follow-up (owners of runjob_orchestration.go/job_recovery.go and spout.go): pipeline output
// assembly (AddFilesFromDir + TombstoneRemoved) and the spout cycle
// (OverwriteFile per changed file) still write file-by-file. Where they
// have a resolved source view in hand, they can call PublishView instead
// and publish by reference.
func (s *Store) PublishView(commitID string, src map[string]ViewEntry) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, err := s.loadCommitForWrite(commitID)
	if err != nil {
		return notFound("commit %q not found", commitID)
	}
	if !rec.Started || rec.Finished {
		return fmt.Errorf("commit %q is not open for writes", commitID)
	}
	view := s.ResolveView(rec)
	paths := make([]string, 0, len(src))
	for p := range src {
		if !validPath(p) {
			return fmt.Errorf("invalid file path %q", p)
		}
		paths = append(paths, p)
	}
	sort.Strings(paths)
	var deleted []string
	for p := range view {
		if _, ok := src[p]; !ok {
			deleted = append(deleted, p)
		}
	}
	sort.Strings(deleted)
	entries := make([]fileOp, 0, len(deleted)+len(src))
	for _, p := range deleted {
		entries = append(entries, fileOp{Path: p, Delete: true})
	}
	for _, p := range paths {
		parts := src[p].parts
		if len(parts) == 0 {
			return fmt.Errorf("path %q has no content parts to publish", p)
		}
		if sameViewContent(view[p].parts, parts) {
			continue // the path already holds exactly this content
		}
		// The first part resets any inherited content; the rest append in
		// the source's own order, preserving its accumulated segments.
		for i, part := range parts {
			entries = append(entries, fileOp{
				Path:      p,
				SHA:       part.SHA,
				Size:      part.Size,
				Overwrite: i == 0 || part.Overwrite,
			})
		}
	}
	// The final view is what materializes on disk, so judge case collisions
	// against it: a tombstoned path is gone and must not veto a surviving
	// differently-cased path.
	if s.caseInsensitive() {
		final := make(map[string]ViewEntry, len(view)+len(paths))
		for p, e := range view {
			final[p] = e
		}
		for _, p := range deleted {
			delete(final, p)
		}
		for _, p := range paths {
			final[p] = src[p]
		}
		if err := s.checkPathsCase(final, paths); err != nil {
			return err
		}
	}
	next := *rec
	next.Ops = append(next.Ops, entries...)
	return s.saveCommitCached(&next)
}

// sameViewContent reports whether two ordered part sequences accumulate the
// same bytes. Only the parts from the last overwrite on contribute (earlier
// parts are reset away), and the overwrite bit itself carries no bytes, so
// the remaining blob references can be compared directly — no content is
// read. Different segmentations of equal bytes (one blob vs two) are not
// detected; the path is simply republished by reference.
func sameViewContent(a, b []ViewPart) bool {
	a, b = viewContentParts(a), viewContentParts(b)
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].SHA != b[i].SHA || a[i].Size != b[i].Size {
			return false
		}
	}
	return true
}

// viewContentParts is the part sequence from the last overwrite on: what the
// entry's accumulated content is made of.
func viewContentParts(parts []ViewPart) []ViewPart {
	for i := len(parts) - 1; i >= 0; i-- {
		if parts[i].Overwrite {
			return parts[i:]
		}
	}
	return parts
}

// finishCommit closes the commit, advances the branch ref, and reports the
// final record. An explicitly empty commit (empty=true) is a real commit
// whose view is nothing — parent files are not readable through it.
// reparent retargets an open commit's parent to the current branch head.
// Output commits are opened at job start, before the head is final; the
// last writer must re-parent so the branch stays linear and no finished
// commit is orphaned off the chain (concurrent jobs of one pipeline).
func (s *Store) Reparent(commitID, parentID string) error {
	if parentID == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, err := s.loadCommitForWrite(commitID)
	if err != nil {
		return err
	}
	if rec.Finished {
		return fmt.Errorf("commit %q already finished", commitID)
	}
	if rec.ParentID == parentID {
		return nil
	}
	next := *rec
	next.ParentID = parentID
	return s.saveCommitCached(&next)
}

// finishCommit closes a commit as a real revision or as an explicit empty
// barrier, advancing the branch head. Finishing with the empty flag produces
// a real revision that introduces no file content of its own: paths that
// existed in its parent are not readable through it — the empty commit's
// resolved view is nothing, so reads at the empty head fail with not-found
// rather than falling through to the parent. A commit also carries an
// optional user description attachable at start and at finish: a description
// supplied at either lifecycle point is persisted, and when both are
// supplied the finish-time description deterministically replaces (never
// concatenates with) the start-time one; inspection returns the effective
// description.
func (s *Store) FinishCommit(commitID, description string, empty bool) (client.Commit, error) {
	return s.FinishCommitWithProvenance(commitID, description, empty, nil)
}

// FinishCommitWithProvenance is FinishCommit with the revision's
// derivation supplied to the finalization itself: provenance, when
// non-empty, is stamped on the record before it is saved, so the finished
// commit becomes observable only together with its provenance. There is
// no window in which a finished head is readable without its derivation,
// and no separate post-finish write that a crash or a store error can
// lose. The onFinish callback runs after both the record and the ref are
// durable, so every observer of the finish sees the provenance too.
func (s *Store) FinishCommitWithProvenance(commitID, description string, empty bool, provenance []string) (fin client.Commit, err error) {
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
		return client.Commit{}, notFound("commit %q not found", commitID)
	}
	if !rec.Started {
		return client.Commit{}, fmt.Errorf("commit %q is not open", commitID)
	}
	if rec.Finished {
		return client.Commit{}, fmt.Errorf("commit %q already finished", commitID)
	}
	next := *rec
	fin, err = s.finishCommitLocked(&next, description, empty, provenance)
	if err == nil && (next.ManagedJobID != "" || next.ManagedPipeline != "") {
		notify = true
		repo = next.Repo
		id = next.ID
	}
	return fin, err
}

// finishCommitLocked closes an open commit and advances its branch head.
// The caller holds the store write lock and has already loaded/validated rec
// as open. Recover/rebase may have just moved rec.ParentID onto the current
// head under that same lock, so the expected-head check is still the single
// guard that prevents a blind finish from orphaning an intervening commit.
func (s *Store) finishCommitLocked(rec *CommitRec, description string, empty bool, provenance []string) (client.Commit, error) {
	// A commit may only close onto the branch head it was opened on. If
	// the head moved meanwhile (a concurrent finish on the same branch), a
	// blind finish would advance the ref to a commit that does not include
	// the intervening one, silently dropping it from the branch view. The
	// commit stays open: the caller inspects its diff, rebases it onto the
	// current head when clean, and retries. An empty parent means the
	// branch must have no head.
	if head := s.HeadCommit(rec.Repo, rec.Branch); head != rec.ParentID {
		return client.Commit{}, &StaleHeadError{Repo: rec.Repo, Branch: rec.Branch, Expected: rec.ParentID, Actual: head, CommitID: rec.ID}
	}
	if description != "" {
		rec.Description = description
	}
	// the resolved view is computed once and shared by the marker
	// normalization and the type-conflict check below; its replay distance
	// gates whether the finished commit advances its branch's checkpoint
	view, _, replay := s.resolveView(rec)
	// An authored head records itself. The .git/HEAD marker names the
	// external revision a head's tree was last delivered as — a push or
	// delta commits one explicitly. A commit authored in the control
	// plane (the per-file commit API) carries no such op and inherits
	// its ancestry's marker file unchanged; the authored tree is a new
	// delivery baseline, so the inherited marker is stale: two
	// workspaces bootstrapped from heads on opposite sides of the
	// authoring would both record the old revision as their base, and
	// the delta base guard — the only thing stopping a stale-tree edit
	// from silently overwriting the authored work — could not tell them
	// apart. Recording the authored head's own id resets the baseline:
	// a base of the old revision no longer matches, while a bootstrap of
	// this head (marker fallback == head id) still does.
	if !commitWritesMarker(rec) {
		if e, ok := view[".git/HEAD"]; ok {
			if b, err := e.Bytes(s); err == nil && string(b) != rec.ID {
				if sha, err := s.WriteBlob([]byte(rec.ID)); err == nil {
					rec.Ops = append(rec.Ops, fileOp{
						Path:      ".git/HEAD",
						SHA:       sha,
						Size:      uint64(len(rec.ID)),
						Overwrite: true,
					})
				}
			}
		}
	}
	// a path that is both a file and a directory prefix of another path is
	// a type conflict; finishing fails ("x" then "x/y" type conflict)
	if conflict := pathConflict(view); conflict != "" {
		return client.Commit{}, fmt.Errorf("type conflict at path %q", conflict)
	}
	if len(provenance) > 0 {
		// the record owns its derivation: never alias a caller-owned slice
		rec.Provenance = append([]string(nil), provenance...)
	}
	rec.Empty = empty
	rec.Finished = true
	if err := s.saveCommitCached(rec); err != nil {
		return client.Commit{}, err
	}
	if s.finishFault != nil {
		if err := s.finishFault(FaultAfterSaveCommit); err != nil {
			// the finished record is durable but the head has not moved:
			// the revision is unreachable from its branch
			return client.Commit{}, err
		}
	}
	if err := s.setHeadLocked(rec.Repo, rec.Branch, rec.ID); err != nil {
		return client.Commit{}, err
	}
	if s.finishFault != nil {
		if err := s.finishFault(FaultAfterSetHead); err != nil {
			// the head and provenance are durable; the caller never saw
			// the successful finish
			return client.Commit{}, err
		}
	}
	// Advance the materialized-view shortcut once the chain has grown an
	// interval past the nearest checkpoint. The checkpoint is derived from
	// the finished record (after the marker normalization above) and is
	// never allowed to fail the commit.
	if !empty && replay >= s.checkpointInterval() {
		s.maybeCheckpoint(rec)
	}
	if s.onFinish != nil {
		s.onFinish()
	}
	return rec.Commit(), nil
}

// commitWritesMarker reports whether the commit's own write operations
// touch the .git/HEAD marker path — the explicit revision record a push
// or delta carries. Authored commits (per-file commit API) never do, and
// FinishCommit normalizes their inherited marker instead.
func commitWritesMarker(rec *CommitRec) bool {
	for _, op := range rec.Ops {
		if op.Path == ".git/HEAD" {
			return true
		}
	}
	return false
}

func (s *Store) InspectCommit(commitID string) (client.Commit, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	rec, err := s.LoadCommitByID(commitID)
	if err != nil {
		return client.Commit{}, notFound("commit %q not found", commitID)
	}
	return rec.Commit(), nil
}

func (s *Store) HeadCommitRec(repo, branch string) (client.Commit, error) {
	if !ValidName(repo) {
		return client.Commit{}, fmt.Errorf("invalid repo name %q", repo)
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if _, err := os.Stat(s.RepoDir(repo)); err != nil {
		return client.Commit{}, notFound("repo %q not found", repo)
	}
	id := s.HeadCommit(repo, branch)
	if id == "" {
		return client.Commit{}, fmt.Errorf("branch %q has no head", branch)
	}
	rec, err := s.LoadCommit(repo, id)
	if err != nil {
		return client.Commit{}, err
	}
	return rec.Commit(), nil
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

func (rec *CommitRec) Commit() client.Commit {
	return client.Commit{
		ID:              rec.ID,
		Repo:            rec.Repo,
		Branch:          rec.Branch,
		Description:     rec.Description,
		Started:         rec.Started,
		CreatedAt:       rec.CreatedAt,
		Finished:        rec.Finished,
		Empty:           rec.Empty,
		ParentID:        rec.ParentID,
		Provenance:      rec.Provenance,
		Lifecycle:       rec.Lifecycle,
		LifecycleReason: rec.LifecycleReason,
		LifecycleAt:     rec.LifecycleAt,
		ManagedJobID:    rec.ManagedJobID,
		ManagedPipeline: rec.ManagedPipeline,
	}
}

// PathConflict reports a path that is both a file and a directory prefix
// of another path in the commit's resolved view — a type conflict that
// must fail finishing ("x" then "x/y" in one commit;
// a child writing "x/y" over an inherited file "x").
func (s *Store) PathConflict(rec *CommitRec) string {
	return pathConflict(s.ResolveView(rec))
}

// pathConflict is the pure view check behind PathConflict; FinishCommit
// resolves the view once and shares it with the marker normalization.
func pathConflict(view map[string]ViewEntry) string {
	paths := make([]string, 0, len(view))
	for p := range view {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	for i := 1; i < len(paths); i++ {
		if strings.HasPrefix(paths[i], paths[i-1]+"/") {
			return paths[i-1]
		}
	}
	return ""
}

// resolveView resolves a commit's accumulated view: walking
// the ancestry oldest first, each commit's write operations replay in
// order — an append contributes its bytes to the path's accumulated
// content, an overwrite resets it, a delete removes the path (removing
// inherited content too). An explicitly empty commit is a barrier: its
// view is nothing and nothing below it merges in — a child of an empty
// commit shows only its own ops.
//
// Materialized view checkpoints are a replay shortcut only: while walking
// the chain, the nearest finished commit with a valid checkpoint starts the
// replay from its materialized view, and the commit records of the newer
// commits (including the requested one) still replay on top. The internal
// resolver also reports the absolute depth and the number of records
// replayed since the nearest checkpoint; that distance decides where the
// next checkpoint is advanced.
func (s *Store) ResolveView(rec *CommitRec) map[string]ViewEntry {
	view, _, _ := s.resolveView(rec)
	return view
}

// resolveView is ResolveView with the resolved ancestry depth and the number
// of commit records replayed since the nearest checkpoint (the full chain
// when there is none). The view is the fully resolved view either way;
// checkpoints are never authoritative.
func (s *Store) resolveView(rec *CommitRec) (map[string]ViewEntry, int, int) {
	if rec == nil {
		return map[string]ViewEntry{}, 0, 0
	}
	var chain []*CommitRec
	var view map[string]ViewEntry
	depth := 0
	for cur := rec; cur != nil && !cur.Empty; {
		if !s.noCheckpoints && cur.Finished && s.hasCheckpoint(cur.Repo, cur.ID) {
			if cv, cd, ok := s.loadCheckpoint(cur); ok {
				view = cv
				depth = cd
				break
			}
		}
		chain = append(chain, cur)
		if cur.ParentID == "" {
			break
		}
		parent, err := s.LoadCommit(cur.Repo, cur.ParentID)
		if err != nil {
			break
		}
		cur = parent
	}
	if view == nil {
		view = map[string]ViewEntry{}
	}
	for i := len(chain) - 1; i >= 0; i-- { // oldest first, so the newest ops apply last
		applyViewOps(view, chain[i].Ops)
	}
	return view, depth + len(chain), len(chain)
}

// applyViewOps replays one commit's ordered write operations onto a view.
func applyViewOps(view map[string]ViewEntry, ops []fileOp) {
	for _, op := range ops {
		switch {
		case op.Delete:
			delete(view, op.Path)
		case op.Overwrite:
			view[op.Path] = ViewEntry{parts: []ViewPart{{SHA: op.SHA, Size: op.Size, Overwrite: true}}}
		default:
			e := view[op.Path]
			e.parts = append(e.parts, ViewPart{SHA: op.SHA, Size: op.Size})
			view[op.Path] = e
		}
	}
}

// ---- resolved-view checkpoints ----
//
// A checkpoint is a materialized ResolveView result stored next to the
// repository's commit records. It is pure derived state: the commit graph
// is authoritative, every load is validated against the commit record it
// claims to represent (commit id, parent link, own ops digest, and an
// entries digest), and any read/parse/digest failure falls back to a full
// ancestry replay. Checkpoints may be deleted at any time; rebuildCheckpoints
// reconstructs them, and the next finish after a deletion rewrites them.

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

// resolveViewByID is resolveView for a commit id (must be called under the
// store lock).
func (s *Store) ResolveViewByID(commitID string) (map[string]ViewEntry, error) {
	rec, err := s.LoadCommitByID(commitID)
	if err != nil {
		return nil, err
	}
	return s.ResolveView(rec), nil
}

// ---- file access ----

// ResolveViewAt resolves a commit record the caller already loaded, without
// a commit-id to repository lookup. It is the indexed query path's bounded
// file-view resolver when the repository is already known.
func (s *Store) ResolveViewAt(rec *CommitRec) map[string]ViewEntry {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.ResolveView(rec)
}

// ListFilesAt lists a commit record the caller already loaded. It has the
// same contents and error behavior as ListFiles without the commit-id
// repository scan.
func (s *Store) ListFilesAt(rec *CommitRec) ([]client.FileInfo, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	view := s.ResolveView(rec)
	return listViewFiles(s, view)
}

// ListFiles returns the complete set of files in a commit's resolved view:
// a single commit may hold thousands of files, and every path written before
// finishing appears exactly once in the listing, with no loss or
// duplication. Each listed file remains readable with its own content.
func (s *Store) ListFiles(commitID string) ([]client.FileInfo, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	view, err := s.ResolveViewByID(commitID)
	if err != nil {
		return nil, err
	}
	return listViewFiles(s, view)
}

func listViewFiles(s *Store, view map[string]ViewEntry) ([]client.FileInfo, error) {
	out := make([]client.FileInfo, 0, len(view))
	for p, f := range view {
		h, err := f.Hash(s)
		if err != nil {
			return nil, err
		}
		out = append(out, client.FileInfo{Path: p, Size: f.Size(), Hash: h})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out, nil
}

func (s *Store) GetFile(commitID, p string) ([]byte, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	view, err := s.ResolveViewByID(commitID)
	if err != nil {
		return nil, err
	}
	f, ok := view[p]
	if !ok {
		return nil, notFound("file %q not found", p)
	}
	return f.Bytes(s)
}

// materializeInput writes the full view of a commit into dir, preserving
// relative paths — the job's view of its input.
func (s *Store) MaterializeInput(commitID, dir string) error {
	s.mu.RLock()
	defer s.mu.RUnlock()
	view, err := s.ResolveViewByID(commitID)
	if err != nil {
		return err
	}
	return s.MaterializeView(view, dir)
}

// materializeView writes an already-resolved view into dir.
//
// On a case-insensitive filesystem two paths of one revision that differ only
// in case would be written to the same file, so the second silently replaces
// the first and the job sees one file where the revision holds two. Ingest
// refuses to create such a revision, but a state directory can already hold
// one (written by an older binary, or synced from a case-sensitive host), so
// the materializer is also the last place that can refuse instead of losing
// content: it names both paths rather than writing one of them twice.
//
// The filesystem that decides is the one being written — a job's staging
// directory under the state directory, or an egress destination the caller
// chose, which can be a different mount — so the check asks about dir rather
// than assuming the store's own state directory (a staging directory inside
// it reuses the cached answer; see caseInsensitiveDest).
func (s *Store) MaterializeView(view map[string]ViewEntry, dir string) error {
	if s.caseInsensitiveDest(dir) {
		if a, b := viewCaseConflict(view); a != "" {
			return fmt.Errorf("revision holds %q and %q, which differ only in case: %s is on a case-insensitive filesystem, where they are one file — rename one of them", a, b, dir)
		}
	}
	for p, f := range view {
		data, err := f.Bytes(s)
		if err != nil {
			return err
		}
		dst := filepath.Join(dir, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(dst, data, 0o644); err != nil {
			return err
		}
	}
	return nil
}

// DatumRef is one input file of a revision — its path and content hash —
// the per-file handle for log filters. A job's datum set is the
// input revision's full view.
type DatumRef struct {
	Path string `json:"path"`
	Hash string `json:"hash"`
}

// ViewDatums lists the input files of a commit with their content hashes —
// the datum set of a job processing that commit (log filters). The
// whole view is the datum set: a job runs over the full input revision.
func (s *Store) ViewDatums(commitID string) ([]DatumRef, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	view, err := s.ResolveViewByID(commitID)
	if err != nil {
		return nil, err
	}
	out := make([]DatumRef, 0, len(view))
	for p, f := range view {
		h, err := f.Hash(s)
		if err != nil {
			return nil, err
		}
		out = append(out, DatumRef{Path: p, Hash: h})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out, nil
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

// ---- tags ----
//
// Tags are durable global names bound to file content: <state>/tags/<name>
// holds the sha of the tagged blob, which lives in the content-addressed
// object store. Listing a tag yields its reference; retrieval resolves it
// byte-for-byte.

type tagInfo struct {
	Name string `json:"name"`
	Ref  string `json:"ref"`
}

func (s *Store) TagPath(name string) string {
	return filepath.Join(filepath.Dir(s.dir), "tags", name)
}

// PutTag binds a durable global name to file content: the content's
// reference is stored under the tag name, and getting the tag returns the
// exact bytes. Listing enumerates every stored tag, each with a non-empty
// object reference. Tagged objects survive garbage collection — a tag holds
// a reference to its blob, so collection never reclaims reachable tagged
// data.
func (s *Store) PutTag(name string, data []byte) error {
	if !ValidName(name) {
		return fmt.Errorf("invalid tag name %q", name)
	}
	// a tag is one file per name under tags/: on a case-insensitive
	// filesystem "V1" and "v1" are the same tag, and the second put would
	// silently retarget the first
	if err := CaseNameCollision("tag", filepath.Dir(s.TagPath(name)), name, ""); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	sha, err := s.WriteBlob(data)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(s.TagPath(name)), 0o755); err != nil {
		return err
	}
	return os.WriteFile(s.TagPath(name), []byte(sha), 0o644)
}

func (s *Store) GetTag(name string) ([]byte, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	sha, err := os.ReadFile(s.TagPath(name))
	if err != nil {
		return nil, notFound("tag %q not found", name)
	}
	return s.ReadBlob(strings.TrimSpace(string(sha)))
}

// deleteTag removes the tag ref; the blob it pointed at becomes
// unreferenced and is reclaimed by the next GC (a tag holds a reference to
// its blob, so collection never reclaims reachable tagged data).
func (s *Store) DeleteTag(name string) error {
	if !ValidName(name) {
		return fmt.Errorf("invalid tag name %q", name)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	path := s.TagPath(name)
	if _, err := os.Stat(path); err != nil {
		return notFound("tag %q not found", name)
	}
	return os.Remove(path)
}

func (s *Store) ListTags() ([]tagInfo, error) {
	entries, err := os.ReadDir(filepath.Dir(s.dir) + "/tags")
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	out := make([]tagInfo, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		ref, err := os.ReadFile(filepath.Join(filepath.Dir(s.dir), "tags", e.Name()))
		if err != nil {
			continue
		}
		out = append(out, tagInfo{Name: e.Name(), Ref: strings.TrimSpace(string(ref))})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}
