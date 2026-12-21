// Package scheduler is the pure data layer of the daemon's commit scheduler:
// the canonical exact-input key, the output-commit index, the active-input
// index, and the repo/branch subscriber index.
//
// Every structure here is an in-memory projection of the daemon's durable
// records (jobs and pipelines). The daemon owns the orchestration — loading
// records, deciding when to observe, remove, or rebuild — while this package
// owns the key derivation and the thread-safe index semantics. Nothing here
// touches disk, decides policy, or holds daemon state, so two daemons (or
// one test) can each hold their own instances without sharing anything.
//
// Nested cross/union key behavior is part of the contract: subscriptions are
// resolved by one depth-first walk over the input tree, numbered in walk
// order, because trigger ledgers and accumulation branches address inputs by
// that position.
package scheduler

import (
	"sort"
	"strings"
	"sync"

	"sandman/client"
)

// Job states mirrored from the durable job vocabulary. The active index is
// the only consumer: a job claims a key only while queued or running.
const (
	stateRunning = "running"
	stateQueued  = "queued"
)

// ExactInputKey identifies an active job by its pipeline and its exact input
// set (order- and duplicate-insensitive).
type ExactInputKey string

// NewExactInputKey canonicalizes a pipeline's input set: empty ids are absent
// sides, order carries no meaning, and a revision repeated on two sides is
// one input. The NUL separator cannot occur in an id.
func NewExactInputKey(pipeline string, inputCommits []string) ExactInputKey {
	seen := make(map[string]struct{}, len(inputCommits))
	ids := make([]string, 0, len(inputCommits))
	for _, id := range inputCommits {
		if id == "" {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ExactInputKey(pipeline + "\x00" + strings.Join(ids, "\x00"))
}

// OutputIndex maps a produced output commit to the ids of the jobs that named
// it. It is an in-memory projection of the durable job records, maintained by
// the daemon on save/delete and rebuilt once at startup: resolving a commit's
// producer must never walk the job directory (historical jobs can number in
// the millions, and the provenance walk calls this per hop).
type OutputIndex struct {
	mu sync.RWMutex
	// byOutput maps an output commit id to its producing job ids. More than
	// one record may name the same commit (a duplicate/repaired record);
	// Smallest picks the smallest id deterministically.
	byOutput map[string]map[string]struct{}
	// byJob maps a job id to the output commit it currently names, so a
	// record that first saved without an output and later gained one (or
	// changed it) releases its previous key.
	byJob map[string]string
}

// Observe mirrors one saved record's output link into the index. A record
// with no output commit (still running, or a failed job that never published)
// occupies no output key but is still tracked so a later save can move it.
func (idx *OutputIndex) Observe(id, commit string) {
	if id == "" {
		return
	}
	idx.mu.Lock()
	defer idx.mu.Unlock()
	if prev, ok := idx.byJob[id]; ok {
		if prev == commit {
			return
		}
		idx.removeLocked(id)
	}
	if commit == "" {
		return
	}
	if idx.byJob == nil {
		idx.byJob = map[string]string{}
	}
	if idx.byOutput == nil {
		idx.byOutput = map[string]map[string]struct{}{}
	}
	idx.byJob[id] = commit
	ids := idx.byOutput[commit]
	if ids == nil {
		ids = map[string]struct{}{}
		idx.byOutput[commit] = ids
	}
	ids[id] = struct{}{}
}

func (idx *OutputIndex) removeLocked(id string) {
	commit, ok := idx.byJob[id]
	if !ok {
		return
	}
	delete(idx.byJob, id)
	ids := idx.byOutput[commit]
	delete(ids, id)
	if len(ids) == 0 {
		delete(idx.byOutput, commit)
	}
}

// Remove drops a job id explicitly (record deleted without a save).
func (idx *OutputIndex) Remove(id string) {
	idx.mu.Lock()
	idx.removeLocked(id)
	idx.mu.Unlock()
}

// Clear drops every entry (the whole job set was reset).
func (idx *OutputIndex) Clear() {
	idx.mu.Lock()
	idx.byOutput = map[string]map[string]struct{}{}
	idx.byJob = map[string]string{}
	idx.mu.Unlock()
}

// Smallest returns the deterministically chosen producer id for a commit: the
// smallest job id in the commit's set.
func (idx *OutputIndex) Smallest(commit string) (string, bool) {
	idx.mu.RLock()
	defer idx.mu.RUnlock()
	ids := idx.byOutput[commit]
	best := ""
	for id := range ids {
		if best == "" || id < best {
			best = id
		}
	}
	return best, best != ""
}

// IDs returns the sorted job ids that name commit as their output.
func (idx *OutputIndex) IDs(commit string) []string {
	if commit == "" {
		return nil
	}
	idx.mu.RLock()
	defer idx.mu.RUnlock()
	ids := idx.byOutput[commit]
	if len(ids) == 0 {
		return nil
	}
	out := make([]string, 0, len(ids))
	for id := range ids {
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}

// Commit returns the output commit currently associated with job id.
func (idx *OutputIndex) Commit(id string) string {
	if id == "" {
		return ""
	}
	idx.mu.RLock()
	defer idx.mu.RUnlock()
	return idx.byJob[id]
}

// Rebuild replaces the index with the durable records' output links.
func (idx *OutputIndex) Rebuild(jobs []client.Job) {
	byOutput := map[string]map[string]struct{}{}
	byJob := map[string]string{}
	for _, j := range jobs {
		if j.ID == "" || j.OutputCommit == "" {
			continue
		}
		byJob[j.ID] = j.OutputCommit
		ids := byOutput[j.OutputCommit]
		if ids == nil {
			ids = map[string]struct{}{}
			byOutput[j.OutputCommit] = ids
		}
		ids[j.ID] = struct{}{}
	}
	idx.mu.Lock()
	idx.byOutput = byOutput
	idx.byJob = byJob
	idx.mu.Unlock()
}

// ActiveIndex is the in-memory authority for duplicate suppression: every
// queued/running job, keyed by pipeline + exact input set. The daemon
// maintains it on save and rebuilds it from durable records at startup, so
// the trigger decision never scans job history.
type ActiveIndex struct {
	mu sync.Mutex
	// byKey maps a key to the ids of the active jobs holding it. Trigger
	// jobs never share a key; a background job (spout/service) with no
	// input revisions may legitimately coexist with another, so the value
	// is a set and a job's terminal transition removes only its own id.
	byKey map[ExactInputKey]map[string]struct{}
	// byJob maps a job id to its current key, so a state transition or an
	// input-set correction moves the job in one step instead of leaking its
	// previous key.
	byJob map[string]ExactInputKey
}

// Observe mirrors a saved record into the index: queued/running claims the
// record's current key (dropping any previous key when an input set changed),
// terminal releases it.
func (idx *ActiveIndex) Observe(id, pipeline string, inputs []string, active bool) {
	idx.mu.Lock()
	defer idx.mu.Unlock()
	if !active {
		idx.removeLocked(id)
		return
	}
	key := NewExactInputKey(pipeline, inputs)
	if prev, ok := idx.byJob[id]; ok {
		if prev == key {
			return
		}
		idx.removeLocked(id)
	}
	if idx.byJob == nil {
		idx.byJob = map[string]ExactInputKey{}
	}
	if idx.byKey == nil {
		idx.byKey = map[ExactInputKey]map[string]struct{}{}
	}
	idx.byJob[id] = key
	ids := idx.byKey[key]
	if ids == nil {
		ids = map[string]struct{}{}
		idx.byKey[key] = ids
	}
	ids[id] = struct{}{}
}

func (idx *ActiveIndex) removeLocked(id string) {
	key, ok := idx.byJob[id]
	if !ok {
		return
	}
	delete(idx.byJob, id)
	ids := idx.byKey[key]
	delete(ids, id)
	if len(ids) == 0 {
		delete(idx.byKey, key)
	}
}

// Remove releases a job id explicitly (record deleted without a terminal
// write, e.g. a queued job whose directory is removed before it settles).
func (idx *ActiveIndex) Remove(id string) {
	idx.mu.Lock()
	idx.removeLocked(id)
	idx.mu.Unlock()
}

// Clear drops every entry (the whole job set was reset).
func (idx *ActiveIndex) Clear() {
	idx.mu.Lock()
	idx.byKey = map[ExactInputKey]map[string]struct{}{}
	idx.byJob = map[string]ExactInputKey{}
	idx.mu.Unlock()
}

// Contains reports whether any active job holds the pipeline's exact input
// set.
func (idx *ActiveIndex) Contains(pipeline string, inputs []string) bool {
	key := NewExactInputKey(pipeline, inputs)
	idx.mu.Lock()
	defer idx.mu.Unlock()
	return len(idx.byKey[key]) > 0
}

// Rebuild replaces the index with the durable records' active jobs.
func (idx *ActiveIndex) Rebuild(jobs []client.Job) {
	byKey := map[ExactInputKey]map[string]struct{}{}
	byJob := map[string]ExactInputKey{}
	for _, j := range jobs {
		if j.State != stateRunning && j.State != stateQueued {
			continue
		}
		key := NewExactInputKey(j.Pipeline, j.InputCommits)
		byJob[j.ID] = key
		ids := byKey[key]
		if ids == nil {
			ids = map[string]struct{}{}
			byKey[key] = ids
		}
		ids[j.ID] = struct{}{}
	}
	idx.mu.Lock()
	idx.byKey = byKey
	idx.byJob = byJob
	idx.mu.Unlock()
}
