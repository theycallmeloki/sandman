package watch

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeClock drives the runner's debounce, poll, and reconcile timers
// deterministically so tests never depend on wall-clock sleeps.
type fakeClock struct {
	mu      sync.Mutex
	now     time.Time
	timers  []*fakeTimer
	tickers []*fakeTicker
}

func newFakeClock() *fakeClock {
	return &fakeClock{now: time.Unix(0, 0)}
}

func (c *fakeClock) NewTimer(d time.Duration) runnerTimer {
	c.mu.Lock()
	defer c.mu.Unlock()
	t := &fakeTimer{
		clk:      c,
		ch:       make(chan time.Time, 1),
		d:        d,
		deadline: c.now.Add(d),
		active:   true,
	}
	c.timers = append(c.timers, t)
	return t
}

func (c *fakeClock) NewTicker(d time.Duration) runnerTicker {
	c.mu.Lock()
	defer c.mu.Unlock()
	t := &fakeTicker{
		clk:      c,
		ch:       make(chan time.Time, 1),
		d:        d,
		deadline: c.now.Add(d),
		active:   true,
	}
	c.tickers = append(c.tickers, t)
	return t
}

// Advance moves the fake clock forward, firing any due one-shot timers and
// one tick per due ticker.
func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
	for _, t := range c.timers {
		if t.active && !t.deadline.After(c.now) {
			t.active = false
			select {
			case t.ch <- c.now:
			default:
			}
		}
	}
	for _, t := range c.tickers {
		if t.active && !t.deadline.After(c.now) {
			t.deadline = c.now.Add(t.d)
			select {
			case t.ch <- c.now:
			default:
			}
		}
	}
}

type fakeTimer struct {
	clk      *fakeClock
	ch       chan time.Time
	d        time.Duration
	deadline time.Time
	active   bool
}

func (t *fakeTimer) C() <-chan time.Time { return t.ch }

func (t *fakeTimer) Reset(d time.Duration) bool {
	t.clk.mu.Lock()
	defer t.clk.mu.Unlock()
	was := t.active
	t.d = d
	t.deadline = t.clk.now.Add(d)
	t.active = true
	return was
}

func (t *fakeTimer) Stop() bool {
	t.clk.mu.Lock()
	defer t.clk.mu.Unlock()
	was := t.active
	t.active = false
	if was {
		select {
		case <-t.ch:
		default:
		}
	}
	return was
}

type fakeTicker struct {
	clk      *fakeClock
	ch       chan time.Time
	d        time.Duration
	deadline time.Time
	active   bool
}

func (t *fakeTicker) C() <-chan time.Time { return t.ch }

func (t *fakeTicker) Stop() {
	t.clk.mu.Lock()
	defer t.clk.mu.Unlock()
	t.active = false
}

func assertHeadContent(t *testing.T, remote *fakeRemote, prefix string, want map[string]string) {
	t.Helper()
	view := remote.headView(t, "in", "master")
	got := make(map[string]string, len(view))
	for k, v := range view {
		got[k] = string(v)
	}
	wantKeyed := make(map[string]string, len(want))
	for rel, content := range want {
		wantKeyed[prefix+"/"+rel] = content
	}
	if len(got) != len(wantKeyed) {
		t.Fatalf("remote view = %v, want %v", got, wantKeyed)
	}
	for k, v := range wantKeyed {
		if got[k] != v {
			t.Fatalf("remote[%s] = %q, want %q (view=%v)", k, got[k], v, got)
		}
	}
}

func hasPermissionError(err error) bool {
	return errors.Is(err, fs.ErrPermission)
}

func TestCorruptJournalDetectedAndRebuiltConverges(t *testing.T) {
	root := t.TempDir()
	writeSource(t, root, "a.txt", "alpha")
	writeSource(t, root, "b.txt", "beta")
	remote := newFakeRemote()
	eng := newTestEngine(t, root, remote, nil)
	if _, err := eng.Sync(); err != nil {
		t.Fatalf("initial Sync: %v", err)
	}
	journal := eng.JournalPath()

	// Change the directory while the journal is unreadable/corrupt.
	writeSource(t, root, "a.txt", "alpha2")
	if err := os.Remove(filepath.Join(root, "b.txt")); err != nil {
		t.Fatal(err)
	}
	writeSource(t, root, "c.txt", "gamma")
	if err := os.WriteFile(journal, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}

	_, err := New(Config{Root: root, Target: testTarget(), Delete: true}, remote)
	if !errors.Is(err, ErrJournalCorrupt) {
		t.Fatalf("corrupt journal err = %v, want ErrJournalCorrupt", err)
	}
	if !strings.Contains(err.Error(), journal) || !strings.Contains(err.Error(), "--rebuild-state") {
		t.Fatalf("corrupt journal error is not actionable: %v", err)
	}

	rebuilt, err := New(Config{Root: root, Target: testTarget(), Delete: true, RebuildState: true}, remote)
	if err != nil {
		t.Fatalf("rebuild New: %v", err)
	}
	res, err := rebuilt.Sync()
	if err != nil || !res.Published {
		t.Fatalf("rebuild Sync = %+v, %v", res, err)
	}
	if len(res.Changes) != 3 {
		t.Fatalf("rebuild changes = %+v, want update a, delete b, add c", res.Changes)
	}
	assertHeadContent(t, remote, "data", map[string]string{
		"a.txt": "alpha2",
		"c.txt": "gamma",
	})
	if _, err := os.Stat(journal + ".corrupt"); err != nil {
		t.Fatalf("corrupt journal was not quarantined: %v", err)
	}
	view := remote.headView(t, "in", "master")
	if _, leaked := view["data/.sandman-watch.json.corrupt"]; leaked {
		t.Fatalf("quarantined journal was published: %v", view)
	}

	// The rebuilt journal is ordinary, valid state and publishes nothing
	// further even after a clean restart.
	res, err = rebuilt.Sync()
	if err != nil || res.Published {
		t.Fatalf("post-rebuild sync = %+v, %v", res, err)
	}
	again, err := New(Config{Root: root, Target: testTarget(), Delete: true}, remote)
	if err != nil {
		t.Fatalf("clean New after rebuild: %v", err)
	}
	res, err = again.Sync()
	if err != nil || res.Published {
		t.Fatalf("clean restart sync = %+v, %v", res, err)
	}
}

func TestCorruptJournalDetectionVariants(t *testing.T) {
	badStates := map[string][]byte{}
	badStates["binary"] = []byte{0x00, 0xff, 0xfe, '{'}
	badStates["empty"] = []byte{}
	badStates["wrong-version"] = mustJSON(t, State{
		Version: 99,
		Target:  testTarget(),
		Entries: map[string]Entry{},
	})
	badStates["bad-digest"] = mustJSON(t, State{
		Version: StateVersion,
		Target:  testTarget(),
		Entries: map[string]Entry{
			"a.txt": {Path: "a.txt", Size: 1, ModTime: 1, Digest: "not-a-digest"},
		},
	})
	badStates["bad-pending"] = mustJSON(t, State{
		Version: StateVersion,
		Target:  testTarget(),
		Entries: map[string]Entry{},
		Pending: &Pending{CommitID: "", Changes: nil},
	})

	for name, data := range badStates {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			if err := os.WriteFile(filepath.Join(root, journalBaseName), data, 0o600); err != nil {
				t.Fatal(err)
			}
			_, err := New(Config{Root: root, Target: testTarget()}, newFakeRemote())
			if !errors.Is(err, ErrJournalCorrupt) {
				t.Fatalf("err = %v, want ErrJournalCorrupt", err)
			}
		})
	}
}

func TestTargetMismatchIsNotSilentlyRebuilt(t *testing.T) {
	root := t.TempDir()
	writeSource(t, root, "a.txt", "alpha")
	journalPath := filepath.Join(root, journalBaseName)
	other := mustJSON(t, State{
		Version: StateVersion,
		Target:  Target{Repo: "in", Branch: "dev", Prefix: "data"},
		Entries: map[string]Entry{},
	})
	if err := os.WriteFile(journalPath, other, 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := New(Config{
		Root:         root,
		Target:       testTarget(),
		RebuildState: true,
	}, newFakeRemote())
	if err == nil {
		t.Fatalf("target mismatch accepted with RebuildState")
	}
	if errors.Is(err, ErrJournalCorrupt) {
		t.Fatalf("target mismatch must stay distinct from corruption: %v", err)
	}
	if _, statErr := os.Stat(journalPath); statErr != nil {
		t.Fatalf("target-mismatch journal was moved: %v", statErr)
	}
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestMissingJournalRebuildsFromRemoteHeadAndConverges(t *testing.T) {
	root := t.TempDir()
	writeSource(t, root, "keep.txt", "same")
	writeSource(t, root, "change.txt", "before")
	writeSource(t, root, "gone.txt", "bye")
	remote := newFakeRemote()
	eng := newTestEngine(t, root, remote, nil)
	if _, err := eng.Sync(); err != nil {
		t.Fatalf("initial Sync: %v", err)
	}
	if err := os.Remove(eng.JournalPath()); err != nil {
		t.Fatal(err)
	}

	writeSource(t, root, "change.txt", "after")
	if err := os.Remove(filepath.Join(root, "gone.txt")); err != nil {
		t.Fatal(err)
	}
	writeSource(t, root, "new.txt", "hello")

	restarted := newTestEngine(t, root, remote, nil)
	res, err := restarted.Sync()
	if err != nil || !res.Published {
		t.Fatalf("rebuild sync = %+v, %v", res, err)
	}
	if len(res.Changes) != 3 {
		t.Fatalf("changes = %+v, want change/delete/new only (keep.txt unchanged)", res.Changes)
	}
	for _, c := range res.Changes {
		if c.Path == "keep.txt" {
			t.Fatalf("unchanged file was republished after rebuild: %+v", res.Changes)
		}
	}
	if remote.finishedCount("in") != 2 {
		t.Fatalf("finished commits = %d, want 2", remote.finishedCount("in"))
	}
	assertHeadContent(t, remote, "data", map[string]string{
		"keep.txt":   "same",
		"change.txt": "after",
		"new.txt":    "hello",
	})
	if _, err := os.Stat(restarted.JournalPath()); err != nil {
		t.Fatalf("rebuilt journal was not written: %v", err)
	}
}

func TestRebuildListFailureRetriesWithoutPublishing(t *testing.T) {
	root := t.TempDir()
	writeSource(t, root, "a.txt", "alpha")
	remote := newFakeRemote()
	eng := newTestEngine(t, root, remote, nil)
	if _, err := eng.Sync(); err != nil {
		t.Fatalf("initial Sync: %v", err)
	}
	if err := os.Remove(eng.JournalPath()); err != nil {
		t.Fatal(err)
	}
	writeSource(t, root, "b.txt", "beta")
	remote.failListOnce = true

	restarted := newTestEngine(t, root, remote, nil)
	_, err := restarted.Sync()
	if err == nil {
		t.Fatalf("expected list failure")
	}
	if !strings.Contains(err.Error(), "rebuild journal") || !strings.Contains(err.Error(), "list branch") {
		t.Fatalf("error is not actionable: %v", err)
	}
	if remote.finishedCount("in") != 1 || remote.openCommitCount() != 0 {
		t.Fatalf("failed rebuild published: finished=%d open=%d", remote.finishedCount("in"), remote.openCommitCount())
	}
	if restarted.State().Pending != nil {
		t.Fatalf("failed rebuild left pending intent")
	}

	res, err := restarted.Sync()
	if err != nil || !res.Published || len(res.Changes) != 1 || res.Changes[0].Path != "b.txt" {
		t.Fatalf("retry sync = %+v, %v", res, err)
	}
	assertHeadContent(t, remote, "data", map[string]string{"a.txt": "alpha", "b.txt": "beta"})
}

func TestPermissionErrorDuringScanIsActionableAndRecovers(t *testing.T) {
	root := t.TempDir()
	writeSource(t, root, "a.txt", "alpha")
	locked := writeSource(t, root, "b.txt", "beta")
	remote := newFakeRemote()
	eng := newTestEngine(t, root, remote, nil)
	eng.openHook = func(full string) error {
		if full == locked {
			return &fs.PathError{Op: "open", Path: full, Err: fs.ErrPermission}
		}
		return nil
	}

	_, err := eng.Sync()
	if err == nil {
		t.Fatalf("expected permission error")
	}
	if !hasPermissionError(err) || !strings.Contains(err.Error(), "b.txt") {
		t.Fatalf("permission error is not actionable: %v", err)
	}
	if remote.finishedCount("in") != 0 || len(remote.started) != 0 {
		t.Fatalf("scan failure started/finished a commit: started=%v finished=%d", remote.started, remote.finishedCount("in"))
	}
	if eng.State().Pending != nil {
		t.Fatalf("scan failure left a pending intent")
	}

	eng.openHook = nil
	res, err := eng.Sync()
	if err != nil || !res.Published || len(res.Changes) != 2 {
		t.Fatalf("recovery sync = %+v, %v", res, err)
	}
	assertHeadContent(t, remote, "data", map[string]string{"a.txt": "alpha", "b.txt": "beta"})
}

func TestPermissionErrorDuringUploadAbortsBatchAndRecovers(t *testing.T) {
	root := t.TempDir()
	writeSource(t, root, "a.txt", "alpha")
	locked := writeSource(t, root, "b.txt", "beta")
	remote := newFakeRemote()
	eng := newTestEngine(t, root, remote, nil)
	opens := 0
	eng.openHook = func(full string) error {
		if full != locked {
			return nil
		}
		opens++
		if opens == 2 { // first open is the scan; the second is the upload read
			return &fs.PathError{Op: "open", Path: full, Err: fs.ErrPermission}
		}
		return nil
	}

	_, err := eng.Sync()
	if err == nil {
		t.Fatalf("expected permission error")
	}
	if !hasPermissionError(err) || !strings.Contains(err.Error(), "b.txt") || !strings.Contains(err.Error(), "source file") {
		t.Fatalf("upload permission error is not actionable: %v", err)
	}
	if remote.finishedCount("in") != 0 || remote.openCommitCount() != 0 {
		t.Fatalf("partial commit left behind: finished=%d open=%d", remote.finishedCount("in"), remote.openCommitCount())
	}
	if eng.State().Pending != nil {
		t.Fatalf("pending intent was not cleared")
	}

	eng.openHook = nil
	res, err := eng.Sync()
	if err != nil || !res.Published || len(res.Changes) != 2 {
		t.Fatalf("recovery sync = %+v, %v", res, err)
	}
	assertHeadContent(t, remote, "data", map[string]string{"a.txt": "alpha", "b.txt": "beta"})
}

func TestJournalWriteFailureIsPropagatedAndRecovers(t *testing.T) {
	t.Run("pending write", func(t *testing.T) {
		root := t.TempDir()
		writeSource(t, root, "a.txt", "alpha")
		remote := newFakeRemote()
		eng := newTestEngine(t, root, remote, nil)
		eng.beforeWriteStateHook = func(st *State) error {
			if st.Pending != nil {
				return &fs.PathError{Op: "write", Path: eng.JournalPath(), Err: fs.ErrPermission}
			}
			return nil
		}

		_, err := eng.Sync()
		if err == nil || !hasPermissionError(err) || !strings.Contains(err.Error(), "persist journal") {
			t.Fatalf("pending journal write error = %v", err)
		}
		if remote.finishedCount("in") != 0 || remote.openCommitCount() != 0 {
			t.Fatalf("journal failure left commit state: finished=%d open=%d", remote.finishedCount("in"), remote.openCommitCount())
		}
		if len(remote.started) != 1 || len(remote.deleted) != 1 {
			t.Fatalf("open commit was not abandoned: started=%v deleted=%v", remote.started, remote.deleted)
		}
		if eng.State().Pending != nil {
			t.Fatalf("pending intent should not be retained when it was never persisted")
		}

		eng.beforeWriteStateHook = nil
		res, err := eng.Sync()
		if err != nil || !res.Published {
			t.Fatalf("recovery sync = %+v, %v", res, err)
		}
		assertHeadContent(t, remote, "data", map[string]string{"a.txt": "alpha"})
	})

	t.Run("published record write", func(t *testing.T) {
		root := t.TempDir()
		writeSource(t, root, "a.txt", "alpha")
		remote := newFakeRemote()
		eng := newTestEngine(t, root, remote, nil)
		eng.beforeWriteStateHook = func(st *State) error {
			if st.Pending == nil && len(st.Entries) > 0 {
				return &fs.PathError{Op: "write", Path: eng.JournalPath(), Err: fs.ErrPermission}
			}
			return nil
		}
		res, err := eng.Sync()
		if err == nil || !hasPermissionError(err) || !strings.Contains(err.Error(), "record published commit") {
			t.Fatalf("final journal write error = %v (result %+v)", err, res)
		}
		if !res.Published || remote.finishedCount("in") != 1 {
			t.Fatalf("revision not published cleanly: result=%+v finished=%d", res, remote.finishedCount("in"))
		}
		if remote.openCommitCount() != 0 {
			t.Fatalf("open commit leaked")
		}
		if eng.State().Pending == nil {
			t.Fatalf("in-memory pending intent lost after final journal write failure")
		}
		// The on-disk journal still holds the pending intent, so a restart
		// adopts the finished commit instead of republishing it.
		onDisk, readErr := os.ReadFile(eng.JournalPath())
		if readErr != nil {
			t.Fatal(readErr)
		}
		var diskState State
		if err := json.Unmarshal(onDisk, &diskState); err != nil {
			t.Fatal(err)
		}
		if diskState.Pending == nil {
			t.Fatalf("on-disk pending intent missing after failed final write: %s", onDisk)
		}

		restarted := newTestEngine(t, root, remote, nil)
		res, err = restarted.Sync()
		if err != nil || res.Published {
			t.Fatalf("restart sync = %+v, %v (must adopt without a new revision)", res, err)
		}
		if remote.finishedCount("in") != 1 {
			t.Fatalf("restart duplicated the revision: finished=%d", remote.finishedCount("in"))
		}
		st := restarted.State()
		if st.Pending != nil || st.Entries["a.txt"].Digest == "" {
			t.Fatalf("restart did not adopt pending intent: %+v", st)
		}
		assertHeadContent(t, remote, "data", map[string]string{"a.txt": "alpha"})
	})
}

func TestDeletionDuringTransferAbortsBatchAndConverges(t *testing.T) {
	root := t.TempDir()
	writeSource(t, root, "a.txt", "a1")
	bPath := writeSource(t, root, "b.txt", "b1")
	remote := newFakeRemote()
	eng := newTestEngine(t, root, remote, nil)
	if _, err := eng.Sync(); err != nil {
		t.Fatalf("initial Sync: %v", err)
	}

	writeSource(t, root, "a.txt", "a2")
	writeSource(t, root, "b.txt", "b2")
	reads := 0
	eng.beforeReadHook = func(full string) {
		if full != bPath {
			return
		}
		reads++
		if reads == 2 { // scan read is #1; upload read is #2
			_ = os.Remove(full)
		}
	}

	res, err := eng.Sync()
	if !errors.Is(err, ErrRescan) {
		t.Fatalf("Sync = %+v, %v; want ErrRescan", res, err)
	}
	if res.Published {
		t.Fatalf("aborted batch reported Published: %+v", res)
	}
	if remote.finishedCount("in") != 1 {
		t.Fatalf("partial batch was finished: finished=%d", remote.finishedCount("in"))
	}
	if remote.openCommitCount() != 0 || eng.State().Pending != nil {
		t.Fatalf("abandoned batch left state: open=%d pending=%+v", remote.openCommitCount(), eng.State().Pending)
	}
	assertHeadContent(t, remote, "data", map[string]string{"a.txt": "a1", "b.txt": "b1"})

	eng.beforeReadHook = nil
	res, err = eng.Sync()
	if err != nil || !res.Published || len(res.Changes) != 2 {
		t.Fatalf("recovery sync = %+v, %v", res, err)
	}
	assertHeadContent(t, remote, "data", map[string]string{"a.txt": "a2"})
}

func TestDeletionBeforeUploadReadAbortsBatchAndConverges(t *testing.T) {
	root := t.TempDir()
	aPath := writeSource(t, root, "a.txt", "a1")
	bPath := writeSource(t, root, "b.txt", "b1")
	remote := newFakeRemote()
	eng := newTestEngine(t, root, remote, nil)
	if _, err := eng.Sync(); err != nil {
		t.Fatalf("initial Sync: %v", err)
	}

	writeSource(t, root, "a.txt", "a2")
	writeSource(t, root, "b.txt", "b2")
	reads := 0
	eng.beforeReadHook = func(full string) {
		if full != aPath {
			return
		}
		reads++
		if reads == 2 {
			// Upload read of a.txt runs before b.txt is read; deleting b
			// here makes its upload-time lstat fail.
			_ = os.Remove(bPath)
		}
	}
	res, err := eng.Sync()
	if !errors.Is(err, ErrRescan) || res.Published {
		t.Fatalf("Sync = %+v, %v; want aborted rescan", res, err)
	}
	if remote.finishedCount("in") != 1 || remote.openCommitCount() != 0 {
		t.Fatalf("partial batch finished: finished=%d open=%d", remote.finishedCount("in"), remote.openCommitCount())
	}
	eng.beforeReadHook = nil
	res, err = eng.Sync()
	if err != nil || !res.Published || len(res.Changes) != 2 {
		t.Fatalf("recovery sync = %+v, %v", res, err)
	}
	assertHeadContent(t, remote, "data", map[string]string{"a.txt": "a2"})
}

func TestIncompleteMarkerDuringUploadAbortsAndSuppressesDelete(t *testing.T) {
	root := t.TempDir()
	docPath := writeSource(t, root, "doc.txt", "v1")
	remote := newFakeRemote()
	eng := newTestEngine(t, root, remote, nil)
	if _, err := eng.Sync(); err != nil {
		t.Fatalf("initial Sync: %v", err)
	}
	marker := docPath + ".incomplete"
	writeSource(t, root, "doc.txt", "v2")
	reads := 0
	eng.beforeReadHook = func(full string) {
		if full != docPath {
			return
		}
		reads++
		if reads == 2 { // upload read; scan read was #1
			if err := os.WriteFile(marker, []byte("in progress"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	res, err := eng.Sync()
	if !errors.Is(err, ErrRescan) || res.Published {
		t.Fatalf("Sync = %+v, %v; want rescan when marker appears", res, err)
	}
	if remote.finishedCount("in") != 1 || remote.openCommitCount() != 0 {
		t.Fatalf("batch with newly incomplete file was published: finished=%d open=%d",
			remote.finishedCount("in"), remote.openCommitCount())
	}
	assertHeadContent(t, remote, "data", map[string]string{"doc.txt": "v1"})
	if _, ok := eng.State().Entries["doc.txt"]; !ok {
		t.Fatalf("journal lost entry for incomplete file")
	}

	eng.beforeReadHook = nil
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	res, err = eng.Sync()
	if err != nil || !res.Published {
		t.Fatalf("sync after marker removal = %+v, %v", res, err)
	}
	assertHeadContent(t, remote, "data", map[string]string{"doc.txt": "v2"})

	// A marker introduced over an already-published file suppresses the
	// delete of its remote copy until it is publishable again.
	writeSource(t, root, "doc.txt", "v3")
	if err := os.WriteFile(marker, []byte("in progress"), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err = eng.Sync()
	if err != nil || res.Published {
		t.Fatalf("marked file should not publish or delete: %+v, %v", res, err)
	}
	assertHeadContent(t, remote, "data", map[string]string{"doc.txt": "v2"})
	if _, ok := eng.State().Entries["doc.txt"]; !ok {
		t.Fatalf("journal entry deleted while file was marked incomplete")
	}
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	res, err = eng.Sync()
	if err != nil || !res.Published {
		t.Fatalf("sync after clearing marker = %+v, %v", res, err)
	}
	assertHeadContent(t, remote, "data", map[string]string{"doc.txt": "v3"})
}

func TestSameSizeSameMtimeRewriteDetectedAtUpload(t *testing.T) {
	root := t.TempDir()
	docPath := writeSource(t, root, "doc.txt", "aaaa")
	remote := newFakeRemote()
	eng := newTestEngine(t, root, remote, nil)
	if _, err := eng.Sync(); err != nil {
		t.Fatalf("initial Sync: %v", err)
	}

	writeSource(t, root, "doc.txt", "bbbb")
	scanInfo, err := os.Stat(docPath)
	if err != nil {
		t.Fatal(err)
	}
	reads := 0
	eng.beforeReadHook = func(full string) {
		if full != docPath {
			return
		}
		reads++
		if reads == 2 {
			if err := os.WriteFile(docPath, []byte("cccc"), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.Chtimes(docPath, scanInfo.ModTime(), scanInfo.ModTime()); err != nil {
				t.Fatal(err)
			}
		}
	}
	res, err := eng.Sync()
	if !errors.Is(err, ErrRescan) || res.Published {
		t.Fatalf("Sync = %+v, %v; want digest mismatch rescan", res, err)
	}
	if remote.finishedCount("in") != 1 {
		t.Fatalf("stale content entered a revision: finished=%d", remote.finishedCount("in"))
	}
	assertHeadContent(t, remote, "data", map[string]string{"doc.txt": "aaaa"})

	eng.beforeReadHook = nil
	res, err = eng.Sync()
	if err != nil || !res.Published {
		t.Fatalf("recovery sync = %+v, %v", res, err)
	}
	assertHeadContent(t, remote, "data", map[string]string{"doc.txt": "cccc"})
}

func TestDaemonRestartMidBatchRecoversWithoutPartialRevision(t *testing.T) {
	root := t.TempDir()
	writeSource(t, root, "a.txt", "alpha")
	writeSource(t, root, "b.txt", "beta")
	writeSource(t, root, "c.txt", "gamma")
	remote := newFakeRemote()
	eng := newTestEngine(t, root, remote, nil)
	remote.failPutOnAttempt = 2 // first put lands, second fails
	remote.failDeleteAll = true // cleanup also fails while daemon is down

	_, err := eng.Sync()
	if err == nil {
		t.Fatalf("expected mid-batch failure")
	}
	if remote.finishedCount("in") != 0 {
		t.Fatalf("mid-batch failure finished a revision")
	}
	if remote.openCommitCount() != 1 {
		t.Fatalf("expected one abandoned open commit, got %d", remote.openCommitCount())
	}
	if eng.State().Pending == nil {
		t.Fatalf("pending intent should remain while the open commit could not be deleted")
	}

	// The daemon restarts and has lost its in-flight open commit.
	remote.failDeleteAll = false
	remote.dropOpenCommits()
	if remote.openCommitCount() != 0 {
		t.Fatalf("simulated restart left open commits")
	}

	restarted := newTestEngine(t, root, remote, nil)
	res, err := restarted.Sync()
	if err != nil || !res.Published || len(res.Changes) != 3 {
		t.Fatalf("restart sync = %+v, %v", res, err)
	}
	if remote.finishedCount("in") != 1 {
		t.Fatalf("finished commits = %d, want 1 complete revision", remote.finishedCount("in"))
	}
	if remote.openCommitCount() != 0 || restarted.State().Pending != nil {
		t.Fatalf("restart left open commits=%d pending=%+v", remote.openCommitCount(), restarted.State().Pending)
	}
	assertHeadContent(t, remote, "data", map[string]string{
		"a.txt": "alpha",
		"b.txt": "beta",
		"c.txt": "gamma",
	})
}
