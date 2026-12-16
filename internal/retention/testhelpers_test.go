package retention

import (
	"os"
	"path/filepath"
	"sort"
	"testing"
	"time"

	"sandman/client"
)

type fakeJobSource struct {
	jobs       []client.Job
	live       map[string]bool
	prepareErr error
	batchErr   error
	lookupErr  error
	prepared   int
}

func newFakeJobs(jobs ...client.Job) *fakeJobSource {
	sort.SliceStable(jobs, func(i, j int) bool { return jobs[i].ID < jobs[j].ID })
	return &fakeJobSource{jobs: jobs, live: map[string]bool{}}
}

func (f *fakeJobSource) Prepare() error {
	f.prepared++
	return f.prepareErr
}

func (f *fakeJobSource) Batch(after string, limit int) ([]client.Job, string, error) {
	if f.batchErr != nil {
		return nil, "", f.batchErr
	}
	if limit <= 0 {
		return nil, "", nil
	}
	start := sort.Search(len(f.jobs), func(i int) bool { return f.jobs[i].ID > after })
	if after == "" {
		start = 0
	}
	if start >= len(f.jobs) {
		return nil, "", nil
	}
	end := start + limit
	if end > len(f.jobs) {
		end = len(f.jobs)
	}
	batch := append([]client.Job(nil), f.jobs[start:end]...)
	next := ""
	if end < len(f.jobs) {
		next = batch[len(batch)-1].ID
	}
	return batch, next, nil
}

func (f *fakeJobSource) Lookup(id string) (client.Job, bool, error) {
	if f.lookupErr != nil {
		return client.Job{}, false, f.lookupErr
	}
	idx := sort.Search(len(f.jobs), func(i int) bool { return f.jobs[i].ID >= id })
	if idx < len(f.jobs) && f.jobs[idx].ID == id {
		return f.jobs[idx], true, nil
	}
	return client.Job{}, false, nil
}

func (f *fakeJobSource) Live(id string) bool { return f.live[id] }

func writeTestFile(t *testing.T, path string, data []byte, mod time.Time) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	if !mod.IsZero() {
		if err := os.Chtimes(path, mod, mod); err != nil {
			t.Fatal(err)
		}
	}
}

func writeJobFixture(t *testing.T, stateDir string, j client.Job, mod time.Time) {
	t.Helper()
	dir := filepath.Join(stateDir, "jobs", j.ID)
	for _, sub := range ScratchDirs() {
		writeTestFile(t, filepath.Join(dir, sub, "x"), []byte("data"), time.Time{})
	}
	writeTestFile(t, filepath.Join(dir, "job.json"), []byte(`{}`), mod)
}

func writeLogFixture(t *testing.T, stateDir, id, suffix string, data string, mod time.Time) {
	t.Helper()
	writeTestFile(t, filepath.Join(stateDir, "logs", id+".jsonl"+suffix), []byte(data), mod)
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}
