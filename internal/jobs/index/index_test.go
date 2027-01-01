package index

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"sandman/client"
)

func TestReadOnlyNeverRebuilds(t *testing.T) {
	path := filepath.Join(t.TempDir(), "jobs.jsonl")
	scans := 0
	idx := New(path, Sources{Scan: func() (map[string]client.Job, error) {
		scans++
		return map[string]client.Job{"j": {ID: "j"}}, nil
	}})
	if idx.LoadReadOnly() == nil {
		t.Fatal("accepted missing index")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("unexpected stat result %v", err)
	}
	if err := os.WriteFile(path, []byte("bad"), 0600); err != nil {
		t.Fatal(err)
	}
	if idx.LoadReadOnly() == nil {
		t.Fatal("accepted corrupt index")
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "bad" || scans != 0 {
		t.Fatalf("read-only changed state: %q %v scans=%d", data, err, scans)
	}
	if err := idx.Ensure(); err != nil {
		t.Fatal(err)
	}
	fresh := New(path, Sources{})
	if err := fresh.LoadReadOnly(); err != nil {
		t.Fatal(err)
	}
	if _, ok := fresh.Lookup("j"); !ok || scans != 1 {
		t.Fatalf("rebuild missing job or wrong scan count %d", scans)
	}
}

// TestListDeadlineIsExplicitAndDoesNotScan pins deadline enforcement in the
// index: an expired budget fails with ErrDeadlineExceeded instead of
// silently returning an empty page or rebuilding unbounded history.
func TestListDeadlineIsExplicitAndDoesNotScan(t *testing.T) {
	dir := t.TempDir()
	scans := 0
	idx := New(filepath.Join(dir, "jobs.jsonl"), Sources{
		Scan: func() (map[string]client.Job, error) {
			scans++
			return map[string]client.Job{}, nil
		},
	})
	if _, err := idx.List(Query{Limit: 10, Deadline: time.Now().Add(-time.Second)}); !errors.Is(err, ErrDeadlineExceeded) {
		t.Fatalf("expired rebuild err = %v, want ErrDeadlineExceeded", err)
	}
	if scans != 0 {
		t.Fatalf("expired rebuild ran %d scan(s), want 0", scans)
	}

	// A loaded index with an expired deadline fails during page validation
	// rather than returning an unvalidated partial page.
	path := filepath.Join(dir, "loaded.jsonl")
	loaded := New(path, Sources{
		Scan: func() (map[string]client.Job, error) {
			return map[string]client.Job{"j1": {ID: "j1", State: "success"}}, nil
		},
		Exists: func(string) bool { return true },
	})
	if err := loaded.Ensure(); err != nil {
		t.Fatalf("Ensure: %v", err)
	}
	if _, err := loaded.List(Query{Limit: 10, Deadline: time.Now().Add(-time.Second)}); !errors.Is(err, ErrDeadlineExceeded) {
		t.Fatalf("expired validation err = %v, want ErrDeadlineExceeded", err)
	}
}

// TestListDeadlineWhileRebuildBlocked verifies a listing racing a blocked
// index rebuild gives up with ErrDeadlineExceeded without waiting for the
// rebuild to complete, while unbounded callers still wait and succeed.
func TestListDeadlineWhileRebuildBlocked(t *testing.T) {
	path := filepath.Join(t.TempDir(), "jobs.jsonl")
	started := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	idx := New(path, Sources{
		Scan: func() (map[string]client.Job, error) {
			once.Do(func() { close(started) })
			<-release
			return map[string]client.Job{"j1": {ID: "j1", State: "success"}}, nil
		},
		Exists: func(string) bool { return true },
	})
	released := false
	defer func() {
		if !released {
			close(release)
		}
	}()

	ensureDone := make(chan error, 1)
	go func() { ensureDone <- idx.Ensure() }()
	<-started

	// The bounded listing must return well before the blocked rebuild ends.
	bounded := make(chan error, 1)
	go func() {
		_, err := idx.List(Query{Limit: 10, Deadline: time.Now().Add(100 * time.Millisecond)})
		bounded <- err
	}()
	select {
	case err := <-bounded:
		if !errors.Is(err, ErrDeadlineExceeded) {
			t.Fatalf("bounded listing err = %v, want ErrDeadlineExceeded", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("bounded listing did not return while rebuild was blocked")
	}

	// The rebuild is still blocked and an unbounded caller keeps waiting.
	select {
	case err := <-ensureDone:
		t.Fatalf("rebuild finished before release: %v", err)
	default:
	}
	unbounded := make(chan error, 1)
	go func() {
		_, err := idx.List(Query{Limit: 10})
		unbounded <- err
	}()
	select {
	case err := <-unbounded:
		t.Fatalf("unbounded listing returned before rebuild release: %v", err)
	case <-time.After(50 * time.Millisecond):
	}

	released = true
	close(release)
	if err := <-ensureDone; err != nil {
		t.Fatalf("rebuild err = %v", err)
	}
	if err := <-unbounded; err != nil {
		t.Fatalf("unbounded listing err = %v", err)
	}
	page, err := idx.List(Query{Limit: 10, Deadline: time.Now().Add(time.Second)})
	if err != nil || len(page.Jobs) != 1 || page.Jobs[0].ID != "j1" {
		t.Fatalf("listing after rebuild = %+v (%v)", page, err)
	}
}

func TestConcurrentMutationsSurviveRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "jobs.jsonl")
	idx := New(path, Sources{Scan: func() (map[string]client.Job, error) { return map[string]client.Job{}, nil }})
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			for n := range 24 {
				id := fmt.Sprint(n)
				if (i+n)%3 == 0 {
					idx.Remove(id)
				} else {
					idx.Put(client.Job{ID: id, State: fmt.Sprint(i)})
				}
			}
		})
	}
	wg.Wait()
	disk, err := LoadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for n := range 24 {
		id := fmt.Sprint(n)
		j, ok := idx.Lookup(id)
		saved, exists := disk[id]
		if ok != exists || j.State != saved.State {
			t.Fatalf("job %s in memory (%t,%q) on disk (%t,%q)", id, ok, j.State, exists, saved.State)
		}
	}
}

func loadedIndexForDeadlineTest(t *testing.T, exists func(string) bool) *Index {
	t.Helper()
	path := filepath.Join(t.TempDir(), "jobs.jsonl")
	if err := WriteFile(path, map[string]client.Job{
		"j1": {ID: "j1", Pipeline: "p1", State: "success", OutputCommit: "c1", Started: "2026-01-01T00:00:00Z"},
		"j2": {ID: "j2", Pipeline: "p1", State: "failed", InputCommits: []string{"in1"}, Started: "2026-01-01T00:00:01Z"},
	}); err != nil {
		t.Fatal(err)
	}
	if exists == nil {
		exists = func(string) bool { return true }
	}
	idx := New(path, Sources{
		RequirePipeline: func(string) error { return nil },
		Exists:          exists,
	})
	if err := idx.Ensure(); err != nil {
		t.Fatalf("Ensure: %v", err)
	}
	return idx
}

// TestIndexBarrierLocksRespectDeadline pins that every lock acquisition used
// after Ensure (bucket selection, validation, and ghost removal) honours the
// caller deadline instead of blocking behind a writer.
func TestIndexBarrierLocksRespectDeadline(t *testing.T) {
	idx := loadedIndexForDeadlineTest(t, nil)
	const budget = 50 * time.Millisecond
	ops := []struct {
		name string
		run  func(deadline time.Time) error
	}{
		{"state bucket snapshot", func(deadline time.Time) error {
			_, err := idx.stateBucketSnapshot("success", deadline)
			return err
		}},
		{"output bucket snapshot", func(deadline time.Time) error {
			_, err := idx.outputBucketSnapshot("c1", deadline)
			return err
		}},
		{"pipeline bucket snapshot", func(deadline time.Time) error {
			_, _, _, err := idx.pipelineBucketSnapshot("p1", 0, false, deadline)
			return err
		}},
		{"candidate snapshot", func(deadline time.Time) error {
			_, _, err := idx.candidateSnapshot(Query{Deadline: deadline, Pipeline: "p1"})
			return err
		}},
		{"listing ids", func(deadline time.Time) error {
			_, err := idx.listingIDsWithin(deadline)
			return err
		}},
		{"select bucket page", func(deadline time.Time) error {
			_, _, err := selectBucketPageIDs(idx, []string{"j1"}, &Query{Deadline: deadline, Cursor: "c", Limit: 10}, cursorKey{}, nil)
			return err
		}},
		{"validate listings", func(deadline time.Time) error {
			_, _, err := idx.validateJobListings([]string{"j1"}, false, deadline)
			return err
		}},
		{"ghost remove", func(deadline time.Time) error {
			return idx.remove("j1", deadline)
		}},
	}
	for _, op := range ops {
		t.Run(op.name, func(t *testing.T) {
			deadline := time.Now().Add(budget)
			idx.mu.Lock()
			start := time.Now()
			err := op.run(deadline)
			elapsed := time.Since(start)
			idx.mu.Unlock()
			if !errors.Is(err, ErrDeadlineExceeded) {
				t.Fatalf("err = %v, want ErrDeadlineExceeded", err)
			}
			if elapsed > time.Second {
				t.Fatalf("deadline surfaced after %v", elapsed)
			}
		})
	}
}

// TestListGhostCleanupDeadlineAfterEnsure holds write contention during ghost
// cleanup, after the listing's Ensure has already succeeded.
func TestListGhostCleanupDeadlineAfterEnsure(t *testing.T) {
	var idx *Index
	var lockOnce sync.Once
	locked := false
	idx = loadedIndexForDeadlineTest(t, func(string) bool {
		lockOnce.Do(func() {
			idx.mu.Lock()
			locked = true
		})
		return false
	})
	defer func() {
		if locked {
			idx.mu.Unlock()
		}
	}()
	start := time.Now()
	_, err := idx.List(Query{Limit: 10, Deadline: time.Now().Add(50 * time.Millisecond)})
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("ghost cleanup deadline surfaced after %v", elapsed)
	}
	if !errors.Is(err, ErrDeadlineExceeded) {
		t.Fatalf("err = %v, want ErrDeadlineExceeded", err)
	}
}

// TestListUnboundedGhostCleanupWaitsForContention verifies zero-deadline
// listings still wait for lock contention and complete once it clears.
func TestListUnboundedGhostCleanupWaitsForContention(t *testing.T) {
	locked := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	var idx *Index
	idx = loadedIndexForDeadlineTest(t, func(string) bool {
		once.Do(func() {
			go func() {
				idx.mu.Lock()
				close(locked)
				<-release
				idx.mu.Unlock()
			}()
			<-locked
		})
		return false
	})
	done := make(chan error, 1)
	go func() {
		_, err := idx.List(Query{Limit: 10})
		done <- err
	}()
	select {
	case err := <-done:
		close(release)
		t.Fatalf("unbounded listing returned before release: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatalf("unbounded listing err = %v", err)
	}
	if _, ok := idx.Lookup("j1"); ok {
		t.Fatal("ghost remained in the index after unbounded cleanup")
	}
}
