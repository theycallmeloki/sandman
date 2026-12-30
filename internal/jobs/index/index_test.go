package index

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"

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
