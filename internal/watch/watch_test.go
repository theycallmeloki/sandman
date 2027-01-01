package watch

import (
	"bytes"
	"context"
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
	"testing"
	"time"
)

type fakeOp struct {
	path string
	data []byte
	del  bool
}

type fakeCommit struct {
	id          string
	repo        string
	branch      string
	description string
	parent      string
	finished    bool
	ops         []fakeOp
}

type fakeRemote struct {
	mu       sync.Mutex
	commits  map[string]*fakeCommit
	heads    map[string]string
	next     int
	deleted  []string
	started  []string
	finished []string

	dropFinishResponseOnce bool
	conflictOnce           bool
	failPutOnce            bool
	failDeleteCommitOnce   bool
	failPutOnAttempt       int
	putAttempts            int
	failDeleteAll          bool
	failListOnce           bool
}

func newFakeRemote() *fakeRemote {
	return &fakeRemote{
		commits: map[string]*fakeCommit{},
		heads:   map[string]string{},
	}
}

func headKey(repo, branch string) string { return repo + "\x00" + branch }

func (f *fakeRemote) newIDLocked() string {
	f.next++
	return fmt.Sprintf("%016x", f.next)
}

func (f *fakeRemote) StartCommit(repo, branch, description string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	id := f.newIDLocked()
	c := &fakeCommit{
		id:          id,
		repo:        repo,
		branch:      branch,
		description: description,
		parent:      f.heads[headKey(repo, branch)],
	}
	f.commits[id] = c
	f.started = append(f.started, id)
	return id, nil
}

func (f *fakeRemote) PutFileStream(commitID, p string, r io.Reader, size int64, expectedSHA string) error {
	data, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	if size >= 0 && int64(len(data)) != size {
		return fmt.Errorf("streamed upload size mismatch: got %d, want %d", len(data), size)
	}
	if expectedSHA != "" {
		sum := sha256.Sum256(data)
		if got := hex.EncodeToString(sum[:]); got != strings.ToLower(expectedSHA) {
			return fmt.Errorf("streamed upload digest mismatch: got %s, want %s", got, expectedSHA)
		}
	}
	return f.PutFile(commitID, p, data)
}

func (f *fakeRemote) PutFile(commitID, p string, data []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.putAttempts++
	if f.failPutOnce {
		f.failPutOnce = false
		return errors.New("injected put failure")
	}
	if f.failPutOnAttempt > 0 && f.putAttempts == f.failPutOnAttempt {
		return errors.New("injected put failure")
	}
	c, ok := f.commits[commitID]
	if !ok {
		return fmt.Errorf("commit %s not found", commitID)
	}
	if c.finished {
		return fmt.Errorf("commit %s is not open", commitID)
	}
	c.ops = append(c.ops, fakeOp{path: p, data: append([]byte(nil), data...)})
	return nil
}

func (f *fakeRemote) DeleteFile(commitID, p string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	c, ok := f.commits[commitID]
	if !ok {
		return fmt.Errorf("commit %s not found", commitID)
	}
	if c.finished {
		return fmt.Errorf("commit %s is not open", commitID)
	}
	c.ops = append(c.ops, fakeOp{path: p, del: true})
	return nil
}

func (f *fakeRemote) FinishCommit(commitID, description string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c, ok := f.commits[commitID]
	if !ok {
		return "", fmt.Errorf("commit %s not found", commitID)
	}
	if c.finished {
		return "", fmt.Errorf("commit %s already finished", commitID)
	}
	key := headKey(c.repo, c.branch)
	if f.conflictOnce {
		f.conflictOnce = false
		ext := &fakeCommit{
			id:          f.newIDLocked(),
			repo:        c.repo,
			branch:      c.branch,
			description: "concurrent",
			parent:      f.heads[key],
			finished:    true,
			ops:         []fakeOp{{path: "external.txt", data: []byte("concurrent")}},
		}
		f.commits[ext.id] = ext
		f.heads[key] = ext.id
		f.finished = append(f.finished, ext.id)
	}
	if head := f.heads[key]; head != c.parent {
		return "", fmt.Errorf("%w: expected head %s, actual %s", ErrConflict, c.parent, head)
	}
	c.finished = true
	c.description = description
	f.heads[key] = c.id
	f.finished = append(f.finished, c.id)
	if f.dropFinishResponseOnce {
		f.dropFinishResponseOnce = false
		return "", errors.New("injected lost finish response")
	}
	return c.id, nil
}

func (f *fakeRemote) InspectCommit(commitID string) (CommitState, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c, ok := f.commits[commitID]
	if !ok {
		return CommitState{}, false, nil
	}
	return CommitState{ID: c.id, Finished: c.finished}, true, nil
}

func (f *fakeRemote) DeleteCommit(commitID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failDeleteAll {
		return errors.New("injected delete failure")
	}
	if f.failDeleteCommitOnce {
		f.failDeleteCommitOnce = false
		return errors.New("injected delete failure")
	}
	if c, ok := f.commits[commitID]; ok {
		if c.finished {
			return fmt.Errorf("refusing to delete finished commit %s", commitID)
		}
		delete(f.commits, commitID)
		f.deleted = append(f.deleted, commitID)
	}
	return nil
}

// ListBranch implements RemoteLister by hashing the files visible at the
// branch head, mirroring the daemon's ListFiles response.
func (f *fakeRemote) ListBranch(repo, branch string) (string, []RemoteFile, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failListOnce {
		f.failListOnce = false
		return "", nil, errors.New("injected list failure")
	}
	id := f.heads[headKey(repo, branch)]
	if id == "" {
		return "", nil, nil
	}
	view := f.viewLocked(id, map[string]bool{})
	files := make([]RemoteFile, 0, len(view))
	for p, data := range view {
		sum := sha256.Sum256(data)
		files = append(files, RemoteFile{
			Path:   p,
			Size:   int64(len(data)),
			Digest: hex.EncodeToString(sum[:]),
		})
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Path < files[j].Path })
	return id, files, nil
}

// dropOpenCommits simulates a daemon restart that loses in-flight open
// commits while keeping finished revisions and branch heads.
func (f *fakeRemote) dropOpenCommits() {
	f.mu.Lock()
	defer f.mu.Unlock()
	for id, c := range f.commits {
		if !c.finished {
			delete(f.commits, id)
		}
	}
}

func (f *fakeRemote) viewLocked(id string, seen map[string]bool) map[string][]byte {
	out := map[string][]byte{}
	c, ok := f.commits[id]
	if !ok {
		return out
	}
	if seen[id] {
		return out
	}
	seen[id] = true
	if c.parent != "" {
		for k, v := range f.viewLocked(c.parent, seen) {
			out[k] = append([]byte(nil), v...)
		}
	}
	for _, op := range c.ops {
		if op.del {
			delete(out, op.path)
			continue
		}
		out[op.path] = append([]byte(nil), op.data...)
	}
	return out
}

func (f *fakeRemote) headView(t *testing.T, repo, branch string) map[string][]byte {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	id := f.heads[headKey(repo, branch)]
	if id == "" {
		return map[string][]byte{}
	}
	return f.viewLocked(id, map[string]bool{})
}

func (f *fakeRemote) headID(repo, branch string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.heads[headKey(repo, branch)]
}

func (f *fakeRemote) finishedCount(repo string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, id := range f.finished {
		if c := f.commits[id]; c != nil && c.repo == repo {
			n++
		}
	}
	return n
}

func (f *fakeRemote) commitDescription(id string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if c := f.commits[id]; c != nil {
		return c.description
	}
	return ""
}

func (f *fakeRemote) openCommitCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.commits {
		if !c.finished {
			n++
		}
	}
	return n
}

func writeSource(t *testing.T, root, rel, content string) string {
	t.Helper()
	// Engine.New resolves symlinks in the source root (notably /var ->
	// /private/var on macOS). Return the same canonical path so hook-path
	// comparisons in tests are platform-independent.
	if resolved, err := filepath.EvalSymlinks(root); err == nil {
		root = resolved
	}
	full := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return full
}

func testTarget() Target { return Target{Repo: "in", Branch: "master", Prefix: "data"} }

func newTestEngine(t *testing.T, root string, remote Remote, mutate func(*Config)) *Engine {
	t.Helper()
	cfg := Config{Root: root, Target: testTarget(), Delete: true}
	if mutate != nil {
		mutate(&cfg)
	}
	eng, err := New(cfg, remote)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return eng
}

func TestSyncBatchesDeterministicRevisionsAndJournal(t *testing.T) {
	root := t.TempDir()
	writeSource(t, root, "a.txt", "alpha")
	writeSource(t, root, "sub/b.txt", "beta")
	writeSource(t, root, "z.bin", "gamma")
	remote := newFakeRemote()
	eng := newTestEngine(t, root, remote, nil)

	res, err := eng.Sync()
	if err != nil {
		t.Fatalf("Sync: %v", err)
	}
	if !res.Published || len(res.Changes) != 3 {
		t.Fatalf("first sync result = %+v", res)
	}
	var paths []string
	for _, c := range res.Changes {
		paths = append(paths, c.Path)
		if c.Kind != kindPut || len(c.Digest) != 64 || c.Size == 0 || c.ModTime == 0 {
			t.Fatalf("unexpected change %+v", c)
		}
	}
	wantOrder := []string{"a.txt", "sub/b.txt", "z.bin"}
	if strings.Join(paths, ",") != strings.Join(wantOrder, ",") {
		t.Fatalf("change order = %v, want %v", paths, wantOrder)
	}
	view := remote.headView(t, "in", "master")
	wantFiles := map[string]string{
		"data/a.txt":     "alpha",
		"data/sub/b.txt": "beta",
		"data/z.bin":     "gamma",
	}
	if len(view) != len(wantFiles) {
		t.Fatalf("view = %v", view)
	}
	for k, want := range wantFiles {
		if string(view[k]) != want {
			t.Fatalf("view[%s] = %q, want %q", k, view[k], want)
		}
	}
	st := eng.State()
	if st.LastCommit != res.CommitID || len(st.Entries) != 3 || st.Pending != nil {
		t.Fatalf("state = %+v", st)
	}
	sum := sha256.Sum256([]byte("alpha"))
	if got := st.Entries["a.txt"].Digest; got != hex.EncodeToString(sum[:]) {
		t.Fatalf("journal digest = %s", got)
	}
	if got := st.Entries["a.txt"].PublishedCommit; got != res.CommitID {
		t.Fatalf("entry published commit = %q, want %q", got, res.CommitID)
	}
	journal, err := os.ReadFile(eng.JournalPath())
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(journal, []byte(root)) {
		t.Fatalf("journal leaks absolute host path: %s", journal)
	}
	if view["data/.sandman-watch.json"] != nil {
		t.Fatalf("journal was published")
	}

	// A second reconcile with unchanged content publishes nothing.
	res, err = eng.Sync()
	if err != nil || res.Published {
		t.Fatalf("second sync = %+v, %v", res, err)
	}
	if remote.finishedCount("in") != 1 {
		t.Fatalf("finished commits = %d, want 1", remote.finishedCount("in"))
	}

	// Rewriting identical content (mtime-only change) is not a new revision.
	writeSource(t, root, "a.txt", "alpha")
	res, err = eng.Sync()
	if err != nil || res.Published {
		t.Fatalf("touch sync = %+v, %v", res, err)
	}

	// Modify one file and add another: one batched commit for both.
	writeSource(t, root, "sub/b.txt", "beta2")
	writeSource(t, root, "sub/c.txt", "delta")
	res, err = eng.Sync()
	if err != nil || !res.Published || len(res.Changes) != 2 {
		t.Fatalf("modify sync = %+v, %v", res, err)
	}
	if res.Changes[0].Path != "sub/b.txt" || res.Changes[1].Path != "sub/c.txt" {
		t.Fatalf("modify changes = %+v", res.Changes)
	}

	// Delete handling.
	if err := os.Remove(filepath.Join(root, "z.bin")); err != nil {
		t.Fatal(err)
	}
	res, err = eng.Sync()
	if err != nil || !res.Published || len(res.Changes) != 1 {
		t.Fatalf("delete sync = %+v, %v", res, err)
	}
	if res.Changes[0].Kind != kindDelete || res.Changes[0].Path != "z.bin" {
		t.Fatalf("delete change = %+v", res.Changes[0])
	}
	view = remote.headView(t, "in", "master")
	if _, ok := view["data/z.bin"]; ok {
		t.Fatalf("deleted file still visible: %v", view)
	}
	if _, ok := eng.State().Entries["z.bin"]; ok {
		t.Fatalf("deleted entry still in journal state")
	}

	// Without --delete, removals leave remote content and entries alone.
	if err := os.Remove(filepath.Join(root, "sub/c.txt")); err != nil {
		t.Fatal(err)
	}
	engNoDelete := newTestEngine(t, root, remote, func(c *Config) { c.Delete = false })
	res, err = engNoDelete.Sync()
	if err != nil || res.Published {
		t.Fatalf("no-delete sync = %+v, %v", res, err)
	}
	if _, ok := remote.headView(t, "in", "master")["data/sub/c.txt"]; !ok {
		t.Fatalf("without --delete the remote file must remain")
	}

	// Same content in a different directory produces the same deterministic
	// batch description.
	writeSource(t, root, "sub/c.txt", "delta")
	rootA := t.TempDir()
	rootB := t.TempDir()
	for _, p := range []string{"x.txt", "y.txt"} {
		writeSource(t, rootA, p, p+"-content")
		writeSource(t, rootB, p, p+"-content")
	}
	ra, rb := newFakeRemote(), newFakeRemote()
	ea := newTestEngine(t, rootA, ra, nil)
	eb := newTestEngine(t, rootB, rb, nil)
	resa, err := ea.Sync()
	if err != nil {
		t.Fatal(err)
	}
	resb, err := eb.Sync()
	if err != nil {
		t.Fatal(err)
	}
	if ra.commitDescription(resa.CommitID) != rb.commitDescription(resb.CommitID) {
		t.Fatalf("non-deterministic descriptions: %q vs %q",
			ra.commitDescription(resa.CommitID), rb.commitDescription(resb.CommitID))
	}
	if !strings.Contains(ra.commitDescription(resa.CommitID), "watch in@master:data: 2 change(s) [") {
		t.Fatalf("description = %q", ra.commitDescription(resa.CommitID))
	}
}

func TestIgnorePartialAndIncompleteFiles(t *testing.T) {
	root := t.TempDir()
	writeSource(t, root, "keep.txt", "keep")
	writeSource(t, root, "clean.txt", "clean")
	writeSource(t, root, "a.log", "ignored")
	writeSource(t, root, "sub/b.log", "ignored")
	writeSource(t, root, "secret/key.txt", "ignored")
	writeSource(t, root, "build/out.o", "ignored")
	writeSource(t, root, "build/sub/deep.o", "ignored")
	for _, name := range []string{
		"x.tmp", "y.part", "z.partial", "w.incomplete", "data~",
		".~lock", ".#autosave", "#autosave#", ".hidden.tmp",
	} {
		writeSource(t, root, name, "partial")
	}
	writeSource(t, root, "marked.txt", "incomplete content")
	writeSource(t, root, "marked.txt.incomplete", "marker")
	writeSource(t, root, "sub/notes.txt", "note")

	remote := newFakeRemote()
	eng := newTestEngine(t, root, remote, func(c *Config) {
		c.Ignore = []string{"*.log", "secret/", "build/**"}
	})
	res, err := eng.Sync()
	if err != nil {
		t.Fatalf("Sync: %v", err)
	}
	if !res.Published || len(res.Changes) != 3 {
		t.Fatalf("result = %+v", res)
	}
	view := remote.headView(t, "in", "master")
	want := map[string]string{
		"data/clean.txt":     "clean",
		"data/keep.txt":      "keep",
		"data/sub/notes.txt": "note",
	}
	if len(view) != len(want) {
		t.Fatalf("view = %v (want %v)", view, want)
	}
	for k, content := range want {
		if string(view[k]) != content {
			t.Fatalf("view[%s] = %q, want %q", k, view[k], content)
		}
	}
	for k := range view {
		if strings.HasSuffix(k, ".log") || strings.Contains(k, "secret") ||
			strings.Contains(k, "build") || strings.Contains(k, "marked") ||
			strings.Contains(k, "partial") || strings.Contains(k, ".tmp") {
			t.Fatalf("excluded file was published: %s", k)
		}
	}

	// Removing the incomplete marker makes the file publishable; the marker
	// itself was never published.
	if err := os.Remove(filepath.Join(root, "marked.txt.incomplete")); err != nil {
		t.Fatal(err)
	}
	res, err = eng.Sync()
	if err != nil || !res.Published || len(res.Changes) != 1 || res.Changes[0].Path != "marked.txt" {
		t.Fatalf("after marker removal: %+v, %v", res, err)
	}
	view = remote.headView(t, "in", "master")
	if string(view["data/marked.txt"]) != "incomplete content" {
		t.Fatalf("marked content = %q", view["data/marked.txt"])
	}

	// Ignored files are never deleted even when --delete is on.
	if err := os.Remove(filepath.Join(root, "a.log")); err != nil {
		t.Fatal(err)
	}
	res, err = eng.Sync()
	if err != nil || res.Published {
		t.Fatalf("ignored removal should not publish: %+v, %v", res, err)
	}
}

func TestUnstableFileIsSkippedNeverHalfPublished(t *testing.T) {
	root := t.TempDir()
	race := writeSource(t, root, "race.txt", "part1")
	remote := newFakeRemote()
	eng := newTestEngine(t, root, remote, nil)
	fired := false
	eng.beforeReadHook = func(full string) {
		if full == race && !fired {
			fired = true
			f, err := os.OpenFile(full, os.O_APPEND|os.O_WRONLY, 0o644)
			if err != nil {
				t.Fatal(err)
			}
			_, _ = f.WriteString("part2")
			_ = f.Close()
		}
	}
	res, err := eng.Sync()
	if err != nil {
		t.Fatalf("Sync: %v", err)
	}
	if res.Published || !res.Retry {
		t.Fatalf("unstable sync = %+v, want retry without publish", res)
	}
	if remote.finishedCount("in") != 0 {
		t.Fatalf("half-written file was published")
	}
	eng.beforeReadHook = nil
	res, err = eng.Sync()
	if err != nil || !res.Published || len(res.Changes) != 1 {
		t.Fatalf("stable sync = %+v, %v", res, err)
	}
	view := remote.headView(t, "in", "master")
	if string(view["data/race.txt"]) != "part1part2" {
		t.Fatalf("published content = %q", view["data/race.txt"])
	}
}

func TestChangeDuringUploadAbortsBatchAndRescans(t *testing.T) {
	root := t.TempDir()
	race := writeSource(t, root, "a.txt", "before")
	writeSource(t, root, "b.txt", "steady")
	remote := newFakeRemote()
	eng := newTestEngine(t, root, remote, nil)
	reads := 0
	eng.beforeReadHook = func(full string) {
		if full != race {
			return
		}
		reads++
		if reads == 2 { // scan read was #1; upload-time read is #2
			if err := os.WriteFile(full, []byte("after"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	res, err := eng.Sync()
	if !errors.Is(err, ErrRescan) {
		t.Fatalf("Sync err = %v (result %+v), want ErrRescan", err, res)
	}
	if remote.finishedCount("in") != 0 {
		t.Fatalf("stale batch was finished")
	}
	if remote.openCommitCount() != 0 {
		t.Fatalf("abandoned open commit was not deleted")
	}
	if eng.State().Pending != nil {
		t.Fatalf("pending intent was not cleared")
	}
	eng.beforeReadHook = nil
	res, err = eng.Sync()
	if err != nil || !res.Published || len(res.Changes) != 2 {
		t.Fatalf("rescan = %+v, %v", res, err)
	}
	view := remote.headView(t, "in", "master")
	if string(view["data/a.txt"]) != "after" || string(view["data/b.txt"]) != "steady" {
		t.Fatalf("view = %v", view)
	}
}

func TestRestartRecoveryAdoptsFinishedCommitWithoutDuplicate(t *testing.T) {
	root := t.TempDir()
	writeSource(t, root, "a.txt", "alpha")
	writeSource(t, root, "b.txt", "beta")
	writeSource(t, root, "c.txt", "gamma")
	remote := newFakeRemote()
	eng := newTestEngine(t, root, remote, nil)
	remote.dropFinishResponseOnce = true
	res, err := eng.Sync()
	if err == nil {
		t.Fatalf("expected lost-finish error, result=%+v", res)
	}
	if remote.finishedCount("in") != 1 {
		t.Fatalf("fake should have finished one commit despite response loss")
	}
	if eng.State().Pending == nil {
		t.Fatalf("pending intent missing after lost finish response")
	}
	firstCommit := remote.headID("in", "master")

	// Simulate a source change during downtime.
	writeSource(t, root, "b.txt", "beta-updated")

	eng2 := newTestEngine(t, root, remote, nil)
	res, err = eng2.Sync()
	if err != nil {
		t.Fatalf("restart Sync: %v", err)
	}
	if !res.Published || len(res.Changes) != 1 || res.Changes[0].Path != "b.txt" {
		t.Fatalf("restart result = %+v, want only b.txt", res)
	}
	if remote.finishedCount("in") != 2 {
		t.Fatalf("finished commits = %d, want 2 (no duplicate initial revision)", remote.finishedCount("in"))
	}
	st := eng2.State()
	if st.Pending != nil {
		t.Fatalf("pending not cleared after adopt")
	}
	if st.Entries["a.txt"].PublishedCommit != firstCommit {
		t.Fatalf("a.txt should stay attributed to adopted commit %s, got %s", firstCommit, st.Entries["a.txt"].PublishedCommit)
	}
	if st.Entries["b.txt"].PublishedCommit != res.CommitID {
		t.Fatalf("b.txt published commit = %s", st.Entries["b.txt"].PublishedCommit)
	}
	view := remote.headView(t, "in", "master")
	want := map[string]string{"data/a.txt": "alpha", "data/b.txt": "beta-updated", "data/c.txt": "gamma"}
	for k, v := range want {
		if string(view[k]) != v {
			t.Fatalf("view[%s] = %q, want %q", k, view[k], v)
		}
	}
	if remote.openCommitCount() != 0 {
		t.Fatalf("open commits remain: %d", remote.openCommitCount())
	}

	// A clean restart publishes nothing further.
	eng3 := newTestEngine(t, root, remote, nil)
	res, err = eng3.Sync()
	if err != nil || res.Published {
		t.Fatalf("clean restart sync = %+v, %v", res, err)
	}
	if remote.finishedCount("in") != 2 {
		t.Fatalf("clean restart duplicated commits")
	}
}

func TestRestartAbandonsUnfinishedCommitAndRepublishes(t *testing.T) {
	root := t.TempDir()
	writeSource(t, root, "x.txt", "ex")
	writeSource(t, root, "y.txt", "why")
	remote := newFakeRemote()
	eng := newTestEngine(t, root, remote, nil)
	remote.failPutOnce = true
	remote.failDeleteCommitOnce = true
	if _, err := eng.Sync(); err == nil {
		t.Fatalf("expected put failure")
	}
	if eng.State().Pending == nil {
		t.Fatalf("pending should remain when cleanup could not delete the open commit")
	}
	openID := eng.State().Pending.CommitID
	if remote.openCommitCount() != 1 {
		t.Fatalf("open commits = %d, want 1", remote.openCommitCount())
	}
	if remote.finishedCount("in") != 0 {
		t.Fatalf("no commit should be finished")
	}

	eng2 := newTestEngine(t, root, remote, nil)
	res, err := eng2.Sync()
	if err != nil || !res.Published || len(res.Changes) != 2 {
		t.Fatalf("restart sync = %+v, %v", res, err)
	}
	if remote.openCommitCount() != 0 {
		t.Fatalf("abandoned open commit not deleted")
	}
	foundDeleted := false
	for _, id := range remote.deleted {
		if id == openID {
			foundDeleted = true
		}
	}
	if !foundDeleted {
		t.Fatalf("abandoned commit %s was not deleted (deleted=%v)", openID, remote.deleted)
	}
	if remote.finishedCount("in") != 1 {
		t.Fatalf("finished commits = %d, want 1", remote.finishedCount("in"))
	}
	view := remote.headView(t, "in", "master")
	if string(view["data/x.txt"]) != "ex" || string(view["data/y.txt"]) != "why" {
		t.Fatalf("view = %v", view)
	}
}

func TestConflictAbandonsOpenCommitAndRetriesFromNewHead(t *testing.T) {
	root := t.TempDir()
	writeSource(t, root, "a.txt", "alpha")
	remote := newFakeRemote()
	eng := newTestEngine(t, root, remote, nil)
	remote.conflictOnce = true
	_, err := eng.Sync()
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("err = %v, want ErrConflict", err)
	}
	if remote.openCommitCount() != 0 {
		t.Fatalf("conflicted open commit not deleted")
	}
	if eng.State().Pending != nil {
		t.Fatalf("pending not cleared after conflict")
	}
	if remote.finishedCount("in") != 1 { // only the injected concurrent commit
		t.Fatalf("finished commits = %d, want 1 concurrent", remote.finishedCount("in"))
	}

	res, err := eng.Sync()
	if err != nil || !res.Published {
		t.Fatalf("retry sync = %+v, %v", res, err)
	}
	if remote.finishedCount("in") != 2 {
		t.Fatalf("finished commits = %d, want 2", remote.finishedCount("in"))
	}
	view := remote.headView(t, "in", "master")
	if string(view["data/a.txt"]) != "alpha" || string(view["external.txt"]) != "concurrent" {
		t.Fatalf("view = %v", view)
	}
}

func TestPathSafetySymlinksAndJournalValidation(t *testing.T) {
	// Unsafe targets and bad ignore patterns are rejected.
	if _, err := New(Config{Root: t.TempDir(), Target: Target{Repo: "in", Branch: "master", Prefix: "../escape"}}, newFakeRemote()); err == nil {
		t.Fatalf("path-escaping target prefix accepted")
	}
	if _, err := New(Config{Root: t.TempDir(), Target: testTarget(), Ignore: []string{"["}}, newFakeRemote()); err == nil {
		t.Fatalf("invalid ignore pattern accepted")
	}
	if _, err := New(Config{Root: filepath.Join(t.TempDir(), "missing"), Target: testTarget()}, newFakeRemote()); err == nil {
		t.Fatalf("missing root accepted")
	}

	outside := t.TempDir()
	outsideFile := writeSource(t, outside, "secret.txt", "outside")
	root := t.TempDir()
	writeSource(t, root, "ok.txt", "ok")
	if err := os.Symlink(outsideFile, filepath.Join(root, "link.txt")); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "dirlink")); err != nil {
		t.Skipf("dir symlink unsupported: %v", err)
	}
	remote := newFakeRemote()
	eng := newTestEngine(t, root, remote, nil)
	res, err := eng.Sync()
	if err != nil || !res.Published {
		t.Fatalf("Sync = %+v, %v", res, err)
	}
	view := remote.headView(t, "in", "master")
	if len(view) != 1 || string(view["data/ok.txt"]) != "ok" {
		t.Fatalf("symlink content escaped or was published: %v", view)
	}

	// A tampered journal with an escaping entry fails validation.
	badRoot := t.TempDir()
	writeSource(t, badRoot, "ok.txt", "ok")
	bad := State{
		Version: StateVersion,
		Target:  testTarget(),
		Entries: map[string]Entry{
			"../evil": {Path: "../evil", Size: 1, ModTime: 1, Digest: strings.Repeat("a", 64)},
		},
	}
	b, err := json.Marshal(bad)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(badRoot, journalBaseName), b, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := New(Config{Root: badRoot, Target: testTarget()}, newFakeRemote()); err == nil {
		t.Fatalf("tampered journal path accepted")
	}

	// A journal from a different target is refused rather than silently
	// retargeted.
	engTarget := newTestEngine(t, root, newFakeRemote(), nil)
	if _, err := engTarget.Sync(); err != nil {
		t.Fatal(err)
	}
	if _, err := New(Config{
		Root:   root,
		Target: Target{Repo: "in", Branch: "dev", Prefix: "data"},
	}, newFakeRemote()); err == nil {
		t.Fatalf("journal target mismatch accepted")
	}
}

func waitResult(t *testing.T, ch <-chan Result, timeout time.Duration) Result {
	t.Helper()
	select {
	case r := <-ch:
		return r
	case <-time.After(timeout):
		t.Fatalf("timed out waiting for watch result")
		return Result{}
	}
}

func waitArmed(t *testing.T, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for debounce arm")
	}
}

func TestRunnerDebounceBatchesEventsIntoOneCommit(t *testing.T) {
	root := t.TempDir()
	writeSource(t, root, "base.txt", "base")
	remote := newFakeRemote()
	eng := newTestEngine(t, root, remote, nil)
	events := make(chan struct{})
	results := make(chan Result, 16)
	errs := make(chan error, 16)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	clk := newFakeClock()
	armed := make(chan struct{}, 16)
	runner := NewRunner(eng, RunnerOptions{
		Debounce:  time.Second,
		Reconcile: time.Hour,
		Events:    events,
		OnResult:  func(r Result) { results <- r },
		OnError:   func(err error) { errs <- err },
		clock:     clk,
		afterArm:  func(time.Duration) { armed <- struct{}{} },
	})
	done := make(chan error, 1)
	go func() { done <- runner.Run(ctx) }()

	first := waitResult(t, results, 2*time.Second)
	if len(first.Changes) != 1 || first.Changes[0].Path != "base.txt" {
		t.Fatalf("initial result = %+v", first)
	}

	// Three events inside one quiet window arm the debounce; advancing the
	// fake clock publishes one batch for all three files.
	writeSource(t, root, "a.txt", "a")
	events <- struct{}{}
	waitArmed(t, armed)
	writeSource(t, root, "b.txt", "b")
	events <- struct{}{}
	waitArmed(t, armed)
	writeSource(t, root, "c.txt", "c")
	events <- struct{}{}
	waitArmed(t, armed)
	clk.Advance(time.Second)
	r := waitResult(t, results, 2*time.Second)
	if len(r.Changes) != 3 {
		t.Fatalf("batched changes = %+v, want 3", r.Changes)
	}
	if remote.finishedCount("in") != 2 {
		t.Fatalf("finished commits = %d, want 2", remote.finishedCount("in"))
	}

	// An event part-way through the window resets the timer; nothing
	// publishes at the original deadline, and the later batch still
	// coalesces all three changes.
	writeSource(t, root, "a.txt", "a2")
	events <- struct{}{}
	waitArmed(t, armed)
	clk.Advance(600 * time.Millisecond)
	writeSource(t, root, "b.txt", "b2")
	events <- struct{}{}
	waitArmed(t, armed)
	clk.Advance(600 * time.Millisecond)
	select {
	case extra := <-results:
		t.Fatalf("debounce timer was not reset: %+v", extra)
	case err := <-errs:
		t.Fatalf("unexpected runner error: %v", err)
	default:
	}
	writeSource(t, root, "c.txt", "c2")
	events <- struct{}{}
	waitArmed(t, armed)
	clk.Advance(600 * time.Millisecond)
	select {
	case extra := <-results:
		t.Fatalf("debounce timer fired too early: %+v", extra)
	case err := <-errs:
		t.Fatalf("unexpected runner error: %v", err)
	default:
	}
	clk.Advance(400 * time.Millisecond)
	r = waitResult(t, results, 2*time.Second)
	if len(r.Changes) != 3 {
		t.Fatalf("debounced changes = %+v, want 3", r.Changes)
	}
	if remote.finishedCount("in") != 3 {
		t.Fatalf("finished commits = %d, want 3", remote.finishedCount("in"))
	}
	select {
	case extra := <-results:
		t.Fatalf("unexpected extra commit: %+v", extra)
	case err := <-errs:
		t.Fatalf("unexpected runner error: %v", err)
	default:
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("runner did not stop")
	}
}

func TestRunnerReconcilesMissedEventsPeriodically(t *testing.T) {
	root := t.TempDir()
	writeSource(t, root, "base.txt", "base")
	remote := newFakeRemote()
	eng := newTestEngine(t, root, remote, nil)
	results := make(chan Result, 4)
	errs := make(chan error, 4)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	clk := newFakeClock()
	runner := NewRunner(eng, RunnerOptions{
		Debounce:  time.Hour,
		Reconcile: time.Minute,
		OnResult:  func(r Result) { results <- r },
		OnError:   func(err error) { errs <- err },
		clock:     clk,
	})
	done := make(chan error, 1)
	go func() { done <- runner.Run(ctx) }()
	initial := waitResult(t, results, 2*time.Second)
	if len(initial.Changes) != 1 || initial.Changes[0].Path != "base.txt" {
		t.Fatalf("initial result = %+v", initial)
	}

	// Write with no event at all: only periodic reconciliation can see it.
	writeSource(t, root, "missed.txt", "missed event")
	clk.Advance(time.Minute)
	r := waitResult(t, results, 2*time.Second)
	if len(r.Changes) != 1 || r.Changes[0].Path != "missed.txt" {
		t.Fatalf("reconciled result = %+v", r)
	}
	if remote.finishedCount("in") != 2 {
		t.Fatalf("finished commits = %d, want 2", remote.finishedCount("in"))
	}
	select {
	case err := <-errs:
		t.Fatalf("unexpected error: %v", err)
	default:
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("runner did not stop")
	}
}

func TestRunnerPollSynthesizesChangeEvents(t *testing.T) {
	root := t.TempDir()
	writeSource(t, root, "base.txt", "base")
	remote := newFakeRemote()
	eng := newTestEngine(t, root, remote, nil)
	results := make(chan Result, 4)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	clk := newFakeClock()
	armed := make(chan struct{}, 4)
	runner := NewRunner(eng, RunnerOptions{
		Debounce:  time.Second,
		Reconcile: 0,
		Poll:      time.Minute,
		OnResult:  func(r Result) { results <- r },
		OnError:   func(error) {},
		clock:     clk,
		afterArm:  func(time.Duration) { armed <- struct{}{} },
	})
	done := make(chan error, 1)
	go func() { done <- runner.Run(ctx) }()
	initial := waitResult(t, results, 2*time.Second)
	if len(initial.Changes) != 1 || initial.Changes[0].Path != "base.txt" {
		t.Fatalf("initial result = %+v", initial)
	}

	writeSource(t, root, "p1.txt", "one")
	writeSource(t, root, "p2.txt", "two")
	clk.Advance(time.Minute)
	waitArmed(t, armed)
	clk.Advance(time.Second)
	r := waitResult(t, results, 2*time.Second)
	if len(r.Changes) != 2 {
		t.Fatalf("poll-batched changes = %+v, want 2", r.Changes)
	}
	if remote.finishedCount("in") != 2 {
		t.Fatalf("finished commits = %d, want 2", remote.finishedCount("in"))
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("runner did not stop")
	}
}
