// Package watch turns a local source directory into deterministic,
// immutable repository revisions.
//
// The watched directory is treated as untrusted: symlinks and special
// files are skipped, relative paths are validated, temporary and
// incomplete files are never published, and each file is read with a
// before/after metadata check and a content digest verification before
// its bytes enter a commit. The journal records the content-addressed
// state last published (path, size, mtime, digest, commit) and a pending
// commit intent so a restart adopts an already-finished commit instead of
// republishing it or abandons an unfinished one before rescanning.
package watch

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
)

const (
	// StateVersion is the watch journal format version.
	StateVersion = 1

	journalBaseName = ".sandman-watch.json"
	maxRelPathLen   = 4096

	kindPut    = "put"
	kindDelete = "delete"
)

var (
	// ErrConflict marks a commit-finish refusal because the target branch
	// head moved. The watch clears its abandoned open commit and retries
	// from the new head on the next reconciliation.
	ErrConflict = errors.New("watch: branch head moved during publish")
	// ErrRescan marks a source file that changed while it was being
	// published (or an abandoned concurrent head). The batch is aborted
	// and the watcher rescans.
	ErrRescan = errors.New("watch: source changed during publish; rescan required")
)

// Target is the destination the watched directory publishes to. It is
// the only destination metadata stored in the journal; no host path is
// persisted.
type Target struct {
	Repo   string `json:"repo"`
	Branch string `json:"branch"`
	Prefix string `json:"prefix,omitempty"`
}

// Label renders the target as repo@branch[:prefix].
func (t Target) Label() string {
	if t.Prefix == "" {
		return t.Repo + "@" + t.Branch
	}
	return t.Repo + "@" + t.Branch + ":" + t.Prefix
}

// Entry is the last published state of one source file.
type Entry struct {
	Path            string `json:"path"`
	Size            int64  `json:"size"`
	ModTime         int64  `json:"mtime"`
	Digest          string `json:"digest"`
	PublishedCommit string `json:"publishedCommit,omitempty"`
}

// Change is one pending put or delete in a batch. Path is relative to
// the watched directory; the target prefix is applied at publish time.
type Change struct {
	Path       string `json:"path"`
	Kind       string `json:"kind"`
	Size       int64  `json:"size,omitempty"`
	ModTime    int64  `json:"mtime,omitempty"`
	Digest     string `json:"digest,omitempty"`
	TargetPath string `json:"targetPath,omitempty"`
}

// Pending is the durable intent written between starting a commit and
// finishing it. On restart, a finished pending commit is adopted into
// Entries; an unfinished one is deleted and the directory rescanned.
type Pending struct {
	CommitID    string   `json:"commitId"`
	Description string   `json:"description,omitempty"`
	Changes     []Change `json:"changes"`
}

// State is the durable watch journal: the last published entries,
// the last published commit, and any in-flight commit intent.
type State struct {
	Version    int              `json:"version"`
	Target     Target           `json:"target"`
	LastCommit string           `json:"lastCommit,omitempty"`
	Entries    map[string]Entry `json:"entries"`
	Pending    *Pending         `json:"pending,omitempty"`
}

func (s *State) clone() *State {
	next := &State{
		Version:    s.Version,
		Target:     s.Target,
		LastCommit: s.LastCommit,
		Entries:    make(map[string]Entry, len(s.Entries)),
	}
	for k, v := range s.Entries {
		next.Entries[k] = v
	}
	if s.Pending != nil {
		p := *s.Pending
		p.Changes = append([]Change(nil), s.Pending.Changes...)
		next.Pending = &p
	}
	return next
}

// Result reports one reconciliation pass.
type Result struct {
	Published bool     `json:"published"`
	CommitID  string   `json:"commitId,omitempty"`
	Changes   []Change `json:"changes,omitempty"`
	// Retry is set when an incomplete or changing file was skipped; the
	// runner should reconcile again after the debounce window.
	Retry bool `json:"retry,omitempty"`
}

// CommitState is the minimal commit inspection the watch needs.
type CommitState struct {
	ID       string
	Finished bool
}

// Remote is the publication surface the watch drives. Implementations
// must publish through the control plane's normal commit lifecycle so
// immutable revisions and downstream publication guarantees hold.
// DeleteCommit must be idempotent for a missing commit.
type Remote interface {
	StartCommit(repo, branch, description string) (commitID string, err error)
	PutFile(commitID, path string, data []byte) error
	DeleteFile(commitID, path string) error
	FinishCommit(commitID, description string) (finishedID string, err error)
	InspectCommit(commitID string) (CommitState, bool, error)
	DeleteCommit(commitID string) error
}

// Config configures an Engine.
type Config struct {
	Root        string
	Target      Target
	JournalPath string   // default: <root>/.sandman-watch.json
	Ignore      []string // glob patterns relative to the root
	Delete      bool     // delete remote files whose local source vanished
}

type ignoreRule struct {
	pattern   string
	dirPrefix string // non-empty when the pattern names a directory subtree
	hasSlash  bool
}

// Engine owns the watch state for one source directory.
type Engine struct {
	root       string
	journalAbs string
	target     Target
	delete     bool
	remote     Remote
	rules      []ignoreRule
	state      *State

	// beforeReadHook is a test seam invoked after the first file stat and
	// before its bytes are read, to simulate a concurrently changing file.
	beforeReadHook func(fullPath string)
}

// New validates the configuration, loads any existing journal, and
// returns an Engine. The journal is validated on load so a corrupted or
// path-escaping state file fails loudly instead of causing silent
// deletions or republishes.
func New(cfg Config, remote Remote) (*Engine, error) {
	if remote == nil {
		return nil, fmt.Errorf("watch: remote is required")
	}
	if strings.TrimSpace(cfg.Root) == "" {
		return nil, fmt.Errorf("watch: source directory is required")
	}
	absRoot, err := filepath.Abs(cfg.Root)
	if err != nil {
		return nil, fmt.Errorf("watch: source directory: %w", err)
	}
	root, err := filepath.EvalSymlinks(absRoot)
	if err != nil {
		return nil, fmt.Errorf("watch: source directory: %w", err)
	}
	info, err := os.Stat(root)
	if err != nil {
		return nil, fmt.Errorf("watch: source directory: %w", err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("watch: %s is not a directory", cfg.Root)
	}
	target, err := normalizeTarget(cfg.Target)
	if err != nil {
		return nil, err
	}
	rules := make([]ignoreRule, 0, len(cfg.Ignore))
	for _, raw := range cfg.Ignore {
		rule, err := compileIgnore(raw)
		if err != nil {
			return nil, err
		}
		rules = append(rules, rule)
	}
	journalAbs := cfg.JournalPath
	if journalAbs == "" {
		journalAbs = filepath.Join(root, journalBaseName)
	} else if !filepath.IsAbs(journalAbs) {
		journalAbs, err = filepath.Abs(journalAbs)
		if err != nil {
			return nil, fmt.Errorf("watch: journal path: %w", err)
		}
	}
	journalAbs = filepath.Clean(journalAbs)
	e := &Engine{
		root:       root,
		journalAbs: journalAbs,
		target:     target,
		delete:     cfg.Delete,
		remote:     remote,
		rules:      rules,
	}
	state, err := e.loadOrNewState()
	if err != nil {
		return nil, err
	}
	e.state = state
	return e, nil
}

// Root returns the resolved source directory (not persisted in state).
func (e *Engine) Root() string { return e.root }

// JournalPath returns the resolved journal file path.
func (e *Engine) JournalPath() string { return e.journalAbs }

// Target returns the normalized destination.
func (e *Engine) Target() Target { return e.target }

// State returns a deep copy of the current durable state.
func (e *Engine) State() State {
	s := *e.state.clone()
	if s.Entries == nil {
		s.Entries = map[string]Entry{}
	}
	return s
}

// Sync performs one reconciliation: resolve any in-flight commit from a
// previous attempt, scan the directory, and publish all changed and
// deleted paths as one commit. Files that are incomplete or changing
// during the read are skipped (never half-published) and set Retry.
func (e *Engine) Sync() (Result, error) {
	if err := e.resolvePending(); err != nil {
		return Result{}, err
	}
	snap, seen, unstable, err := e.scan()
	if err != nil {
		return Result{}, err
	}
	changes, err := e.diff(snap, seen)
	if err != nil {
		return Result{}, err
	}
	if len(changes) == 0 {
		return Result{Retry: unstable}, nil
	}
	res, err := e.publish(changes)
	res.Retry = unstable
	return res, err
}

func (e *Engine) diff(snap map[string]Entry, seen map[string]bool) ([]Change, error) {
	changes := make([]Change, 0)
	for rel, cur := range snap {
		prev, ok := e.state.Entries[rel]
		if ok && prev.Digest == cur.Digest && prev.Size == cur.Size {
			continue
		}
		targetPath, err := joinTarget(e.target.Prefix, rel)
		if err != nil {
			return nil, err
		}
		changes = append(changes, Change{
			Path:       rel,
			Kind:       kindPut,
			Size:       cur.Size,
			ModTime:    cur.ModTime,
			Digest:     cur.Digest,
			TargetPath: targetPath,
		})
	}
	if e.delete {
		for rel := range e.state.Entries {
			if _, ok := snap[rel]; ok {
				continue
			}
			// A path that still exists locally but is currently blocked
			// (changing, partial, marked incomplete, or ignored) is not a
			// deletion: the remote copy stays intact until the file is
			// publishable again or actually disappears.
			if seen[rel] || e.ignored(rel) || isPartialName(path.Base(rel)) {
				continue
			}
			targetPath, err := joinTarget(e.target.Prefix, rel)
			if err != nil {
				return nil, err
			}
			if targetPath == "" {
				return nil, fmt.Errorf("watch: empty target path for %q", rel)
			}
			changes = append(changes, Change{
				Path:       rel,
				Kind:       kindDelete,
				TargetPath: targetPath,
			})
		}
	}
	sort.Slice(changes, func(i, j int) bool { return changes[i].Path < changes[j].Path })
	return changes, nil
}

func batchDescription(target Target, changes []Change) string {
	h := sha256.New()
	for _, c := range changes {
		fmt.Fprintf(h, "%s\x00%s\x00%s\n", c.Kind, c.Path, c.Digest)
	}
	id := hex.EncodeToString(h.Sum(nil))[:16]
	return fmt.Sprintf("watch %s: %d change(s) [%s]", target.Label(), len(changes), id)
}

func (e *Engine) publish(changes []Change) (Result, error) {
	description := batchDescription(e.target, changes)
	commitID, err := e.remote.StartCommit(e.target.Repo, e.target.Branch, description)
	if err != nil {
		return Result{}, fmt.Errorf("watch: start commit: %w", err)
	}
	pending := &Pending{
		CommitID:    commitID,
		Description: description,
		Changes:     append([]Change(nil), changes...),
	}
	withPending := e.state.clone()
	withPending.Pending = pending
	if err := e.writeState(withPending); err != nil {
		// The open commit was never filled or finished; abandon it so it
		// cannot leak, then report the journal failure.
		if derr := e.remote.DeleteCommit(commitID); derr != nil {
			return Result{}, errors.Join(fmt.Errorf("watch: persist journal: %w", err), derr)
		}
		return Result{}, fmt.Errorf("watch: persist journal: %w", err)
	}
	e.state = withPending

	for _, c := range changes {
		switch c.Kind {
		case kindPut:
			data, rerr := e.readVerified(c)
			if rerr != nil {
				if errors.Is(rerr, ErrRescan) {
					aerr := e.abortPending()
					return Result{}, errors.Join(ErrRescan, aerr)
				}
				aerr := e.abortPending()
				return Result{}, errors.Join(fmt.Errorf("watch: read %s: %w", c.Path, rerr), aerr)
			}
			if err := e.remote.PutFile(commitID, c.TargetPath, data); err != nil {
				aerr := e.abortPending()
				return Result{}, errors.Join(fmt.Errorf("watch: put %s: %w", c.Path, err), aerr)
			}
		case kindDelete:
			if err := e.remote.DeleteFile(commitID, c.TargetPath); err != nil {
				aerr := e.abortPending()
				return Result{}, errors.Join(fmt.Errorf("watch: delete %s: %w", c.Path, err), aerr)
			}
		default:
			aerr := e.abortPending()
			return Result{}, errors.Join(fmt.Errorf("watch: unknown change kind %q", c.Kind), aerr)
		}
	}
	finishedID, err := e.remote.FinishCommit(commitID, description)
	if err != nil {
		if errors.Is(err, ErrConflict) {
			aerr := e.abortPending()
			return Result{}, errors.Join(ErrConflict, aerr)
		}
		// The finish response may have been lost after the daemon
		// committed it. Keep the pending intent so the next Sync (or a
		// restart) inspects the commit and adopts it if finished.
		return Result{}, fmt.Errorf("watch: finish commit %s: %w", commitID, err)
	}
	if finishedID == "" {
		finishedID = commitID
	}
	next := e.state.clone()
	next.LastCommit = finishedID
	applyChanges(next.Entries, changes, finishedID)
	next.Pending = nil
	if err := e.writeState(next); err != nil {
		// The revision is published but the journal write failed; the
		// on-disk pending intent lets the next Sync adopt it.
		return Result{Published: true, CommitID: finishedID, Changes: changes}, fmt.Errorf("watch: record published commit: %w", err)
	}
	e.state = next
	return Result{Published: true, CommitID: finishedID, Changes: changes}, nil
}

func applyChanges(entries map[string]Entry, changes []Change, commitID string) {
	for _, c := range changes {
		if c.Kind == kindDelete {
			delete(entries, c.Path)
			continue
		}
		entries[c.Path] = Entry{
			Path:            c.Path,
			Size:            c.Size,
			ModTime:         c.ModTime,
			Digest:          c.Digest,
			PublishedCommit: commitID,
		}
	}
}

// resolvePending settles a commit intent left by an interrupted publish:
// a finished commit is adopted as published (no duplicate revision), an
// unfinished commit is deleted and cleared (the directory is rescanned),
// and a missing commit is cleared.
func (e *Engine) resolvePending() error {
	p := e.state.Pending
	if p == nil {
		return nil
	}
	st, found, err := e.remote.InspectCommit(p.CommitID)
	if err != nil {
		return fmt.Errorf("watch: inspect pending commit %s: %w", p.CommitID, err)
	}
	if found && st.Finished {
		next := e.state.clone()
		next.LastCommit = p.CommitID
		applyChanges(next.Entries, p.Changes, p.CommitID)
		next.Pending = nil
		return e.writeAndAssign(next)
	}
	if found && !st.Finished {
		if err := e.remote.DeleteCommit(p.CommitID); err != nil {
			return fmt.Errorf("watch: delete abandoned commit %s: %w", p.CommitID, err)
		}
	}
	next := e.state.clone()
	next.Pending = nil
	return e.writeAndAssign(next)
}

// abortPending deletes the open pending commit and clears the intent.
func (e *Engine) abortPending() error {
	p := e.state.Pending
	if p == nil {
		return nil
	}
	if err := e.remote.DeleteCommit(p.CommitID); err != nil {
		return fmt.Errorf("watch: delete abandoned commit %s: %w", p.CommitID, err)
	}
	next := e.state.clone()
	next.Pending = nil
	return e.writeAndAssign(next)
}

func (e *Engine) writeAndAssign(next *State) error {
	if err := e.writeState(next); err != nil {
		return err
	}
	e.state = next
	return nil
}

func (e *Engine) readVerified(c Change) ([]byte, error) {
	full, err := e.fullPath(c.Path)
	if err != nil {
		return nil, err
	}
	pre, err := os.Lstat(full)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, ErrRescan
		}
		return nil, err
	}
	if !pre.Mode().IsRegular() {
		return nil, ErrRescan
	}
	f, err := os.Open(full)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, ErrRescan
		}
		return nil, err
	}
	defer f.Close()
	info1, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !os.SameFile(pre, info1) || !info1.Mode().IsRegular() {
		return nil, ErrRescan
	}
	if e.beforeReadHook != nil {
		e.beforeReadHook(full)
	}
	data, err := io.ReadAll(f)
	if err != nil {
		return nil, err
	}
	info2, err := f.Stat()
	if err != nil {
		return nil, err
	}
	post, lerr := os.Stat(full)
	if lerr != nil {
		if os.IsNotExist(lerr) {
			return nil, ErrRescan
		}
		return nil, lerr
	}
	stable := int64(len(data)) == info1.Size() &&
		info2.Size() == info1.Size() &&
		info2.ModTime().Equal(info1.ModTime()) &&
		post.Size() == info2.Size() &&
		post.ModTime().Equal(info2.ModTime()) &&
		os.SameFile(info2, post)
	if !stable {
		return nil, ErrRescan
	}
	sum := sha256.Sum256(data)
	digest := hex.EncodeToString(sum[:])
	if digest != c.Digest || int64(len(data)) != c.Size {
		return nil, ErrRescan
	}
	return data, nil
}

func (e *Engine) fullPath(rel string) (string, error) {
	if err := validateRelPath(rel); err != nil {
		return "", err
	}
	full := filepath.Join(e.root, filepath.FromSlash(rel))
	if !isWithinRoot(e.root, full) {
		return "", fmt.Errorf("watch: path %q escapes source directory", rel)
	}
	return full, nil
}

func isWithinRoot(root, full string) bool {
	rel, err := filepath.Rel(root, full)
	if err != nil {
		return false
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}
	return true
}

// scan walks the source directory and returns the stable publishable
// entries, the set of local paths that exist (including blocked ones),
// and whether any file was skipped as changing.
func (e *Engine) scan() (map[string]Entry, map[string]bool, bool, error) {
	snap := make(map[string]Entry)
	seen := make(map[string]bool)
	unstable := false
	err := filepath.WalkDir(e.root, func(full string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			if os.IsNotExist(walkErr) {
				return nil
			}
			return walkErr
		}
		if full == e.root {
			return nil
		}
		rel, rerr := filepath.Rel(e.root, full)
		if rerr != nil {
			return rerr
		}
		relSlash := filepath.ToSlash(rel)
		if err := validateRelPath(relSlash); err != nil {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if filepath.Clean(full) == e.journalAbs {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.Type()&fs.ModeSymlink != 0 {
			return nil
		}
		if d.IsDir() {
			if e.ignored(relSlash) {
				return filepath.SkipDir
			}
			return nil
		}
		info, ierr := d.Info()
		if ierr != nil {
			if os.IsNotExist(ierr) {
				return nil
			}
			return ierr
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		seen[relSlash] = true
		if e.ignored(relSlash) {
			return nil
		}
		base := path.Base(relSlash)
		if isPartialName(base) {
			return nil
		}
		marker, merr := incompleteMarker(full)
		if merr != nil {
			return merr
		}
		if marker {
			return nil
		}
		entry, stable, rerr := readStableEntry(e, full, relSlash)
		if rerr != nil {
			return rerr
		}
		if !stable {
			unstable = true
			return nil
		}
		snap[relSlash] = entry
		return nil
	})
	if err != nil {
		return nil, nil, false, fmt.Errorf("watch: scan %s: %w", e.root, err)
	}
	return snap, seen, unstable, nil
}

func readStableEntry(e *Engine, full, rel string) (Entry, bool, error) {
	pre, err := os.Lstat(full)
	if err != nil {
		if os.IsNotExist(err) {
			return Entry{}, false, nil
		}
		return Entry{}, false, err
	}
	if !pre.Mode().IsRegular() {
		return Entry{}, false, nil
	}
	f, err := os.Open(full)
	if err != nil {
		if os.IsNotExist(err) {
			return Entry{}, false, nil
		}
		return Entry{}, false, err
	}
	defer f.Close()
	info1, err := f.Stat()
	if err != nil {
		if os.IsNotExist(err) {
			return Entry{}, false, nil
		}
		return Entry{}, false, err
	}
	if !os.SameFile(pre, info1) || !info1.Mode().IsRegular() {
		return Entry{}, false, nil
	}
	if e.beforeReadHook != nil {
		e.beforeReadHook(full)
	}
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return Entry{}, false, err
	}
	info2, err := f.Stat()
	if err != nil {
		if os.IsNotExist(err) {
			return Entry{}, false, nil
		}
		return Entry{}, false, err
	}
	post, lerr := os.Stat(full)
	if lerr != nil {
		if os.IsNotExist(lerr) {
			return Entry{}, false, nil
		}
		return Entry{}, false, lerr
	}
	stable := n == info1.Size() &&
		info2.Size() == info1.Size() &&
		info2.ModTime().Equal(info1.ModTime()) &&
		post.Size() == info2.Size() &&
		post.ModTime().Equal(info2.ModTime()) &&
		os.SameFile(info2, post)
	if !stable {
		return Entry{}, false, nil
	}
	return Entry{
		Path:    rel,
		Size:    info2.Size(),
		ModTime: info2.ModTime().UnixNano(),
		Digest:  hex.EncodeToString(h.Sum(nil)),
	}, true, nil
}

func incompleteMarker(full string) (bool, error) {
	_, err := os.Stat(full + ".incomplete")
	if err == nil {
		return true, nil
	}
	if os.IsNotExist(err) {
		return false, nil
	}
	return false, err
}

func isPartialName(name string) bool {
	if name == "" {
		return false
	}
	lower := strings.ToLower(name)
	for _, suffix := range []string{
		".tmp", ".temp", ".part", ".partial", ".incomplete",
		".swp", ".swx", ".swpx", ".crdownload", ".download", "~",
	} {
		if strings.HasSuffix(lower, suffix) {
			return true
		}
	}
	if strings.HasPrefix(name, ".~") || strings.HasPrefix(name, ".#") {
		return true
	}
	if len(name) > 2 && strings.HasPrefix(name, "#") && strings.HasSuffix(name, "#") {
		return true
	}
	return false
}

// PollSignature returns a cheap metadata fingerprint of the publishable
// source tree; the runner uses it to synthesize change events without
// assuming inotify delivered every event. Content-only changes with
// identical size and mtime are caught by periodic reconciliation.
func (e *Engine) PollSignature() (string, error) {
	type meta struct {
		size   int64
		mtime  int64
		marker bool
	}
	entries := make(map[string]meta)
	err := filepath.WalkDir(e.root, func(full string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			if os.IsNotExist(walkErr) {
				return nil
			}
			return walkErr
		}
		if full == e.root {
			return nil
		}
		rel, rerr := filepath.Rel(e.root, full)
		if rerr != nil {
			return rerr
		}
		relSlash := filepath.ToSlash(rel)
		if err := validateRelPath(relSlash); err != nil {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if filepath.Clean(full) == e.journalAbs {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.Type()&fs.ModeSymlink != 0 {
			return nil
		}
		if d.IsDir() {
			if e.ignored(relSlash) {
				return filepath.SkipDir
			}
			return nil
		}
		if e.ignored(relSlash) || isPartialName(path.Base(relSlash)) {
			return nil
		}
		info, ierr := d.Info()
		if ierr != nil {
			if os.IsNotExist(ierr) {
				return nil
			}
			return ierr
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		marker, merr := incompleteMarker(full)
		if merr != nil {
			return merr
		}
		entries[relSlash] = meta{size: info.Size(), mtime: info.ModTime().UnixNano(), marker: marker}
		return nil
	})
	if err != nil {
		return "", err
	}
	keys := make([]string, 0, len(entries))
	for k := range entries {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	h := sha256.New()
	for _, k := range keys {
		m := entries[k]
		fmt.Fprintf(h, "%s\x00%d\x00%d\x00%t\n", k, m.size, m.mtime, m.marker)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func normalizeTarget(t Target) (Target, error) {
	t.Repo = strings.TrimSpace(t.Repo)
	t.Branch = strings.TrimSpace(t.Branch)
	if t.Repo == "" {
		return Target{}, fmt.Errorf("watch: repository is required")
	}
	if t.Repo == "." || t.Repo == ".." || strings.HasPrefix(t.Repo, ".") ||
		strings.ContainsAny(t.Repo, "/\\\x00@") {
		return Target{}, fmt.Errorf("watch: invalid repository name %q", t.Repo)
	}
	if t.Branch == "" {
		t.Branch = "master"
	}
	if t.Branch == "." || t.Branch == ".." || strings.ContainsAny(t.Branch, "/\\\x00") {
		return Target{}, fmt.Errorf("watch: invalid branch name %q", t.Branch)
	}
	prefix := strings.Trim(t.Prefix, "/")
	if prefix == "." {
		prefix = ""
	}
	if prefix != "" {
		if err := validateRelPath(prefix); err != nil {
			return Target{}, fmt.Errorf("watch: invalid target path %q: %w", t.Prefix, err)
		}
	}
	t.Prefix = prefix
	return t, nil
}

func joinTarget(prefix, rel string) (string, error) {
	if err := validateRelPath(rel); err != nil {
		return "", err
	}
	full := rel
	if prefix != "" {
		full = prefix + "/" + rel
	}
	if err := validateRelPath(full); err != nil {
		return "", err
	}
	return full, nil
}

func validateRelPath(p string) error {
	if p == "" {
		return fmt.Errorf("empty path")
	}
	if len(p) > maxRelPathLen {
		return fmt.Errorf("path too long")
	}
	if strings.ContainsRune(p, '\x00') || strings.HasPrefix(p, "/") || strings.Contains(p, "\\") {
		return fmt.Errorf("path %q is not a clean relative slash path", p)
	}
	for _, comp := range strings.Split(p, "/") {
		if comp == "" || comp == "." || comp == ".." {
			return fmt.Errorf("path %q contains an unsafe component", p)
		}
	}
	return nil
}

func compileIgnore(raw string) (ignoreRule, error) {
	pat := strings.TrimSpace(raw)
	pat = strings.TrimPrefix(pat, "./")
	if pat == "" {
		return ignoreRule{}, fmt.Errorf("watch: empty ignore pattern")
	}
	pat = strings.ReplaceAll(pat, "\\", "/")
	pat = strings.TrimPrefix(pat, "/")
	rule := ignoreRule{pattern: pat, hasSlash: strings.Contains(pat, "/")}
	if strings.HasSuffix(pat, "/") {
		rule.dirPrefix = strings.TrimSuffix(pat, "/")
		rule.pattern = rule.dirPrefix
	} else if strings.HasSuffix(pat, "/**") {
		rule.dirPrefix = strings.TrimSuffix(pat, "/**")
		rule.pattern = rule.dirPrefix
	}
	if rule.dirPrefix == "**" || rule.dirPrefix == "*" {
		rule.dirPrefix = ""
		rule.pattern = "**"
	}
	if rule.dirPrefix != "" || rule.pattern != "**" {
		if _, err := path.Match(rule.pattern, "probe"); err != nil {
			return ignoreRule{}, fmt.Errorf("watch: invalid ignore pattern %q: %w", raw, err)
		}
	}
	return rule, nil
}

func (r ignoreRule) matches(rel string) bool {
	if r.dirPrefix != "" {
		return rel == r.dirPrefix || strings.HasPrefix(rel, r.dirPrefix+"/")
	}
	if r.pattern == "**" {
		return true
	}
	if !r.hasSlash {
		return matchBase(r.pattern, rel)
	}
	if ok, err := path.Match(r.pattern, rel); err == nil && ok {
		return true
	}
	for cur := path.Dir(rel); cur != "." && cur != "/" && cur != ""; cur = path.Dir(cur) {
		if ok, err := path.Match(r.pattern, cur); err == nil && ok {
			return true
		}
		if cur == path.Dir(cur) {
			break
		}
	}
	return false
}

func matchBase(pattern, rel string) bool {
	if ok, err := path.Match(pattern, path.Base(rel)); err == nil && ok {
		return true
	}
	// Walk ancestors too so a directory matched by a basename pattern
	// ignores its whole subtree.
	for cur := path.Dir(rel); cur != "." && cur != "/" && cur != ""; cur = path.Dir(cur) {
		if ok, err := path.Match(pattern, path.Base(cur)); err == nil && ok {
			return true
		}
		if cur == path.Dir(cur) {
			break
		}
	}
	return false
}

func (e *Engine) ignored(rel string) bool {
	for _, rule := range e.rules {
		if rule.matches(rel) {
			return true
		}
	}
	return false
}

func (e *Engine) loadOrNewState() (*State, error) {
	b, err := os.ReadFile(e.journalAbs)
	if err != nil {
		if os.IsNotExist(err) {
			return &State{
				Version: StateVersion,
				Target:  e.target,
				Entries: map[string]Entry{},
			}, nil
		}
		return nil, fmt.Errorf("watch: read journal: %w", err)
	}
	var st State
	if err := json.Unmarshal(b, &st); err != nil {
		return nil, fmt.Errorf("watch: invalid journal %s: %w", e.journalAbs, err)
	}
	if err := validateState(&st, e.target); err != nil {
		return nil, fmt.Errorf("watch: invalid journal %s: %w", e.journalAbs, err)
	}
	if st.Entries == nil {
		st.Entries = map[string]Entry{}
	}
	return &st, nil
}

func validateState(st *State, target Target) error {
	if st.Version != StateVersion {
		return fmt.Errorf("unsupported version %d", st.Version)
	}
	if st.Target != target {
		return fmt.Errorf("journal target %s does not match %s (use a different --state file)",
			st.Target.Label(), target.Label())
	}
	for rel, ent := range st.Entries {
		if err := validateRelPath(rel); err != nil {
			return fmt.Errorf("entry %q: %w", rel, err)
		}
		if ent.Path != "" && ent.Path != rel {
			return fmt.Errorf("entry %q has mismatched path %q", rel, ent.Path)
		}
		if !isHexDigest(ent.Digest) {
			return fmt.Errorf("entry %q has invalid digest", rel)
		}
		if ent.Size < 0 {
			return fmt.Errorf("entry %q has negative size", rel)
		}
		ent.Path = rel
		st.Entries[rel] = ent
	}
	if p := st.Pending; p != nil {
		if p.CommitID == "" {
			return fmt.Errorf("pending intent has no commit id")
		}
		for _, c := range p.Changes {
			if err := validateRelPath(c.Path); err != nil {
				return fmt.Errorf("pending change %q: %w", c.Path, err)
			}
			switch c.Kind {
			case kindPut:
				if !isHexDigest(c.Digest) || c.Size < 0 {
					return fmt.Errorf("pending put %q has invalid digest or size", c.Path)
				}
			case kindDelete:
			default:
				return fmt.Errorf("pending change %q has invalid kind %q", c.Path, c.Kind)
			}
			if c.TargetPath != "" {
				if err := validateRelPath(c.TargetPath); err != nil {
					return fmt.Errorf("pending target %q: %w", c.TargetPath, err)
				}
			}
		}
	}
	return nil
}

func isHexDigest(d string) bool {
	if len(d) != sha256.Size*2 {
		return false
	}
	_, err := hex.DecodeString(d)
	return err == nil
}

func (e *Engine) writeState(st *State) error {
	if st.Entries == nil {
		st.Entries = map[string]Entry{}
	}
	b, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return fmt.Errorf("watch: encode journal: %w", err)
	}
	b = append(b, '\n')
	dir := filepath.Dir(e.journalAbs)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("watch: create journal dir: %w", err)
	}
	tmp, err := os.CreateTemp(dir, ".sandman-watch-state-*.tmp")
	if err != nil {
		return fmt.Errorf("watch: create journal temp: %w", err)
	}
	tmpName := tmp.Name()
	renamed := false
	defer func() {
		if !renamed {
			_ = os.Remove(tmpName)
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("watch: chmod journal temp: %w", err)
	}
	if _, err := tmp.Write(b); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("watch: write journal temp: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("watch: sync journal temp: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("watch: close journal temp: %w", err)
	}
	if err := os.Rename(tmpName, e.journalAbs); err != nil {
		return fmt.Errorf("watch: rename journal: %w", err)
	}
	renamed = true
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}
