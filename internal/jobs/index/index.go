// Package index maintains a rebuildable listing of jobs and secondary lookup buckets.
// The daemon owns the authoritative job records and supplies their projections.
package index

import (
	"errors"
	"log"
	"os"
	"sort"
	"time"

	"sandman/client"
)

// ErrDeadlineExceeded reports that an index load/rebuild or page validation
// ran out of its caller-supplied time budget. Callers map it to an explicit
// unavailable result instead of blocking indefinitely on a large history.
var ErrDeadlineExceeded = errors.New("job index operation exceeded its deadline")

// Sources supplies job and pipeline data. Scan is used only for rebuilds;
// ScanWithin is the optional bounded variant. Load reads an authoritative
// record for a full listing; Exists validates a lightweight page member
// without reading its (potentially large) record payload.
type Sources struct {
	Scan            func() (map[string]client.Job, error)
	ScanWithin      func(deadline time.Time) (map[string]client.Job, error)
	Load            func(id string, full bool) (client.Job, error)
	Exists          func(id string) bool
	RequirePipeline func(string) error
	Versions        func(string) map[string]int
}

func New(path string, src Sources) *Index { return &Index{path: path, src: src} }

func expiredDeadline(deadline time.Time) bool {
	return !deadline.IsZero() && !time.Now().Before(deadline)
}
func (idx *Index) Path() string { return idx.path }

// Lookup returns a projection from an already loaded index.
func (idx *Index) Lookup(id string) (client.Job, bool) {
	idx.mu.RLock()
	defer idx.mu.RUnlock()
	j, ok := idx.entries[id]
	return j, ok
}

type Index struct {
	path    string
	src     Sources
	mu      rwMutex
	entries map[string]client.Job
	counts  map[string]int64
	ids     []string // sorted by started desc, id asc; rebuilt lazily
	dirty   bool     // ids needs rebuild
	idOrder []string // sorted by id asc for retention batches
	idDirty bool
	loaded  bool
	sig     fileSig

	// Secondary lookup buckets avoid scanning the whole index for the
	// common history/list filters. Members remain the same projection as
	// entries; bucket order is cached lazily and invalidated on mutation.
	// byInput is the prerequisite posting list (input commit -> consuming
	// jobs) used by impact and the input-commit listing filter;
	// byPipelineActive holds queued/running jobs per pipeline so impact's
	// affected-job query stays bounded even with deep historical pipelines.
	byOutput         map[string][]string
	byPipeline       map[string]*bucket
	byPipelineActive map[string]*bucket
	byState          map[string]*bucket
	byInput          map[string]*bucket
}

func (idx *Index) replace(entries map[string]client.Job) {
	if entries == nil {
		entries = map[string]client.Job{}
	}
	counts := map[string]int64{}
	for _, j := range entries {
		counts[j.State]++
	}
	idx.entries = entries
	idx.counts = counts
	idx.ids = nil
	idx.dirty = true
	idx.idOrder = nil
	idx.idDirty = true
	idx.byOutput = map[string][]string{}
	idx.byPipeline = map[string]*bucket{}
	idx.byPipelineActive = map[string]*bucket{}
	idx.byState = map[string]*bucket{}
	idx.byInput = map[string]*bucket{}
	for _, j := range entries {
		idx.addToBucketsLocked(j)
	}
}

// listingIDsWithin returns the global listing-order snapshot without taking
// the write lock on the common cached path. The caller deadline bounds both
// lock acquisitions; zero means wait indefinitely.
func (idx *Index) listingIDsWithin(deadline time.Time) ([]string, error) {
	if err := idx.mu.RLockWithin(deadline); err != nil {
		return nil, err
	}
	if !idx.dirty && idx.ids != nil {
		ids := idx.ids
		idx.mu.RUnlock()
		return ids, nil
	}
	idx.mu.RUnlock()
	if err := idx.mu.LockWithin(deadline); err != nil {
		return nil, err
	}
	ids := idx.sortedIDs()
	idx.mu.Unlock()
	return ids, nil
}

func (idx *Index) sortedByIDLocked() []string {
	if !idx.idDirty && idx.idOrder != nil {
		return idx.idOrder
	}
	ids := make([]string, 0, len(idx.entries))
	for id := range idx.entries {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	idx.idOrder = ids
	idx.idDirty = false
	return idx.idOrder
}

func (idx *Index) sortedIDs() []string {
	if !idx.dirty && idx.ids != nil {
		return idx.ids
	}
	ids := make([]string, 0, len(idx.entries))
	for id := range idx.entries {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool {
		a, b := idx.entries[ids[i]], idx.entries[ids[j]]
		return jobOrderLess(a, b)
	})
	idx.ids = ids
	idx.dirty = false
	return idx.ids
}

// jobOrderLess defines the stable listing order: newest Started first,
// ties broken by ascending id so pagination cannot skip or duplicate a
// job whose timestamp equals another's.
func jobOrderLess(a, b client.Job) bool {
	if a.Started != b.Started {
		return a.Started > b.Started
	}
	return a.ID < b.ID
}

// Put mirrors one authoritative job save into the index.
func (idx *Index) Put(j client.Job) {
	if j.ID == "" {
		return
	}
	if err := idx.Ensure(); err != nil {
		log.Printf("sandman: job index load: %v", err)
		return
	}
	j.InputCommits = append([]string(nil), j.InputCommits...)
	idx.mu.Lock()
	defer idx.mu.Unlock()
	if idx.entries == nil {
		idx.entries = map[string]client.Job{}
	}
	old, had := idx.entries[j.ID]
	if had {
		idx.counts[old.State]--
		idx.removeFromBucketsLocked(old)
	} else if idx.counts == nil {
		idx.counts = map[string]int64{}
	}
	idx.entries[j.ID] = j
	idx.counts[j.State]++
	idx.addToBucketsLocked(j)
	idx.dirty = true
	idx.idDirty = true
	idx.appendLocked(payload{ID: j.ID, Job: &j})
}

// Remove drops a deleted job from the index and appends a durable
// tombstone.
func (idx *Index) Remove(id string) {
	if id == "" {
		return
	}
	if err := idx.remove(id, time.Time{}); err != nil {
		log.Printf("sandman: job index load: %v", err)
	}
}

func (idx *Index) remove(id string, deadline time.Time) error {
	if id == "" {
		return nil
	}
	if err := idx.ensureWithin(deadline); err != nil {
		return err
	}
	if err := idx.mu.LockWithin(deadline); err != nil {
		return err
	}
	defer idx.mu.Unlock()
	if old, ok := idx.entries[id]; ok {
		delete(idx.entries, id)
		idx.counts[old.State]--
		idx.removeFromBucketsLocked(old)
		idx.dirty = true
		idx.idDirty = true
	}
	idx.appendLocked(payload{ID: id, Delete: true})
	return nil
}

// Clear resets the in-memory index and removes the durable file
// (reset wipes the state directory as well).
func (idx *Index) Clear() {
	idx.mu.Lock()
	idx.replace(map[string]client.Job{})
	idx.loaded = false
	idx.sig = fileSig{}
	_ = os.Remove(idx.path)
	idx.mu.Unlock()
}

// StateCounts returns a copy of the indexed jobs-by-state counts used
// by the metrics endpoint. It never walks historical job records.
func (idx *Index) StateCounts() (map[string]int64, error) {
	if err := idx.Ensure(); err != nil {
		return nil, err
	}
	idx.mu.RLock()
	defer idx.mu.RUnlock()
	out := make(map[string]int64, len(idx.counts))
	for st, n := range idx.counts {
		out[st] = n
	}
	return out, nil
}

// Batch returns one deterministic batch of indexed jobs in id
// order, plus the next batch cursor ("" when done). Retention uses this
// cursor to bound memory and time per sweep.
func (idx *Index) Batch(after string, limit int) (batch []client.Job, next string, err error) {
	if err := idx.Ensure(); err != nil {
		return nil, "", err
	}
	if limit <= 0 {
		return nil, "", errors.New("job index batch limit must be positive")
	}
	idx.mu.Lock()
	all := idx.sortedByIDLocked()
	idx.mu.Unlock()
	start := sort.SearchStrings(all, after)
	if after != "" && start < len(all) && all[start] == after {
		start++
	}
	if start >= len(all) {
		return nil, "", nil
	}
	end := start + limit
	if end > len(all) {
		end = len(all)
	}
	selected := all[start:end]
	idx.mu.RLock()
	for _, id := range selected {
		if j, ok := idx.entries[id]; ok {
			batch = append(batch, j)
		}
	}
	idx.mu.RUnlock()
	if end < len(all) {
		next = selected[len(selected)-1]
	}
	return batch, next, nil
}

// FindState returns the newest indexed job in any of states.
func (idx *Index) FindState(states ...string) (client.Job, bool, error) {
	if err := idx.Ensure(); err != nil {
		return client.Job{}, false, err
	}
	idx.mu.Lock()
	ids := idx.sortedIDs()
	idx.mu.Unlock()
	idx.mu.RLock()
	defer idx.mu.RUnlock()
	for _, id := range ids {
		j, ok := idx.entries[id]
		if !ok {
			continue
		}
		for _, st := range states {
			if j.State == st {
				return j, true, nil
			}
		}
	}
	return client.Job{}, false, nil
}

// JobsByPipeline returns the lightweight indexed jobs for a
// pipeline, newest first.
func (idx *Index) JobsByPipeline(pipeline string, max int) ([]client.Job, error) {
	if err := idx.Ensure(); err != nil {
		return nil, err
	}
	idx.mu.Lock()
	ids := idx.sortedIDs()
	idx.mu.Unlock()
	idx.mu.RLock()
	defer idx.mu.RUnlock()
	out := make([]client.Job, 0, 8)
	for _, id := range ids {
		j, ok := idx.entries[id]
		if !ok || (pipeline != "" && j.Pipeline != pipeline) {
			continue
		}
		out = append(out, j)
		if max > 0 && len(out) >= max {
			break
		}
	}
	return out, nil
}
