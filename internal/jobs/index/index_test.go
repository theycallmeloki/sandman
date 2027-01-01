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
