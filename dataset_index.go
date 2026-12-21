package main

// Bounded pipeline-input dependency index for dataset impact queries.
//
// The authoritative pipeline records remain <state>/pipelines/<name>.json.
// This derived in-memory index maps each (repo, branch) input subscription to
// the pipelines and input leaves that consume it, including stopped pipelines
// (impact reports them) and the names of incomplete/spout records. It is
// rebuilt once at startup (or lazily on first impact query in tests) and
// maintained on pipeline save/delete, so impact resolves direct consumers and
// downstream fan-out from posting lists instead of listing and decoding every
// pipeline record on each query.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
)

type impactPipelineIndex struct {
	mu         sync.RWMutex
	rebuildMu  sync.Mutex
	byKey      map[subscriberKey]map[string][]impactPipelineLeaf
	byPipeline map[string][]subscriberKey
	incomplete map[string]struct{}
	ready      bool
}

func (d *daemon) pipelineInputs() *impactPipelineIndex {
	return &d.runtime().pipelineInputs
}

// observePipelineInputs replaces one saved pipeline's dependency entries.
func (d *daemon) observePipelineInputs(rec *pipelineRec) {
	if d == nil || rec == nil || rec.Pipeline.Name == "" {
		return
	}
	d.pipelineInputs().observe(rec)
}

func (d *daemon) clearPipelineInputIndex() {
	if d == nil {
		return
	}
	d.pipelineInputs().clear()
}

func (d *daemon) ensurePipelineInputIndex() error {
	idx := d.pipelineInputs()
	if idx.isReady() {
		return nil
	}
	idx.rebuildMu.Lock()
	defer idx.rebuildMu.Unlock()
	if idx.isReady() {
		return nil
	}
	return d.rebuildPipelineInputIndexLocked()
}

// rebuildPipelineInputIndex reconstructs the dependency index from the
// durable pipeline records (startup, after restore/reset recovery, or lazy
// first use in tests).
func (d *daemon) rebuildPipelineInputIndex() error {
	idx := d.pipelineInputs()
	idx.rebuildMu.Lock()
	defer idx.rebuildMu.Unlock()
	return d.rebuildPipelineInputIndexLocked()
}

func (d *daemon) rebuildPipelineInputIndexLocked() error {
	d.runtime().pipelineInputRebuilds.Add(1)
	dir := filepath.Join(d.state, "pipelines")
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			d.pipelineInputs().swap(
				map[subscriberKey]map[string][]impactPipelineLeaf{},
				map[string][]subscriberKey{},
				map[string]struct{}{},
			)
			return nil
		}
		return err
	}

	byKey := map[subscriberKey]map[string][]impactPipelineLeaf{}
	byPipeline := map[string][]subscriberKey{}
	incomplete := map[string]struct{}{}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		names = append(names, strings.TrimSuffix(e.Name(), ".json"))
	}
	sort.Strings(names)
	for _, name := range names {
		b, err := os.ReadFile(filepath.Join(dir, name+".json"))
		if err != nil {
			incomplete[name] = struct{}{}
			continue
		}
		var rec pipelineRec
		if err := json.Unmarshal(b, &rec); err != nil {
			incomplete[name] = struct{}{}
			continue
		}
		if rec.Pipeline.Name == "" {
			rec.Pipeline.Name = name
		}
		impactIndexObserveLocked(byKey, byPipeline, incomplete, &rec)
	}
	d.pipelineInputs().swap(byKey, byPipeline, incomplete)
	return nil
}

func (idx *impactPipelineIndex) observe(rec *pipelineRec) {
	idx.mu.Lock()
	defer idx.mu.Unlock()
	if idx.byKey == nil {
		idx.byKey = map[subscriberKey]map[string][]impactPipelineLeaf{}
	}
	if idx.byPipeline == nil {
		idx.byPipeline = map[string][]subscriberKey{}
	}
	if idx.incomplete == nil {
		idx.incomplete = map[string]struct{}{}
	}
	impactIndexObserveLocked(idx.byKey, idx.byPipeline, idx.incomplete, rec)
}

func impactIndexObserveLocked(byKey map[subscriberKey]map[string][]impactPipelineLeaf, byPipeline map[string][]subscriberKey, incomplete map[string]struct{}, rec *pipelineRec) {
	name := rec.Pipeline.Name
	if name == "" {
		return
	}
	// Remove any previous subscription set for this pipeline name.
	delete(incomplete, name)
	if keys, ok := byPipeline[name]; ok {
		for _, key := range keys {
			pls := byKey[key]
			delete(pls, name)
			if len(pls) == 0 {
				delete(byKey, key)
			}
		}
		delete(byPipeline, name)
	}
	if rec.Pipeline.Spout != nil {
		return
	}
	if rec.Pipeline.Input == nil {
		incomplete[name] = struct{}{}
		return
	}
	leaves := impactLeaves(rec.Pipeline.Input)
	if len(leaves) == 0 {
		return
	}
	keySet := map[subscriberKey]bool{}
	for _, leaf := range leaves {
		key := makeSubscriberKey(leaf.repo, leaf.branch)
		pls := byKey[key]
		if pls == nil {
			pls = map[string][]impactPipelineLeaf{}
			byKey[key] = pls
		}
		pls[name] = append(pls[name], leaf)
		keySet[key] = true
	}
	keys := make([]subscriberKey, 0, len(keySet))
	for key := range keySet {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i] < keys[j] })
	byPipeline[name] = keys
}

func (idx *impactPipelineIndex) remove(name string) {
	if name == "" {
		return
	}
	idx.mu.Lock()
	defer idx.mu.Unlock()
	idx.removeLocked(name)
}

func (idx *impactPipelineIndex) removeLocked(name string) {
	delete(idx.incomplete, name)
	if keys, ok := idx.byPipeline[name]; ok {
		for _, key := range keys {
			pls := idx.byKey[key]
			delete(pls, name)
			if len(pls) == 0 {
				delete(idx.byKey, key)
			}
		}
		delete(idx.byPipeline, name)
	}
}

func (idx *impactPipelineIndex) clear() {
	idx.rebuildMu.Lock()
	defer idx.rebuildMu.Unlock()
	idx.mu.Lock()
	idx.byKey = nil
	idx.byPipeline = nil
	idx.incomplete = nil
	idx.ready = false
	idx.mu.Unlock()
}

func (idx *impactPipelineIndex) swap(byKey map[subscriberKey]map[string][]impactPipelineLeaf, byPipeline map[string][]subscriberKey, incomplete map[string]struct{}) {
	idx.mu.Lock()
	idx.byKey = byKey
	idx.byPipeline = byPipeline
	idx.incomplete = incomplete
	idx.ready = true
	idx.mu.Unlock()
}

func (idx *impactPipelineIndex) isReady() bool {
	idx.mu.RLock()
	defer idx.mu.RUnlock()
	return idx.ready
}

// lookup returns the consuming pipelines and their matching input leaves for
// one (repo, branch) pair. Returned slices are owned by the index and must not
// be mutated by callers.
func (idx *impactPipelineIndex) lookup(repo, branch string) map[string][]impactPipelineLeaf {
	idx.mu.RLock()
	defer idx.mu.RUnlock()
	pls := idx.byKey[makeSubscriberKey(repo, branch)]
	if len(pls) == 0 {
		return nil
	}
	out := make(map[string][]impactPipelineLeaf, len(pls))
	for name, leaves := range pls {
		out[name] = leaves
	}
	return out
}

// incompleteNames returns the sorted pipeline names whose records have no
// usable input definition.
func (idx *impactPipelineIndex) incompleteNames() []string {
	idx.mu.RLock()
	defer idx.mu.RUnlock()
	out := make([]string, 0, len(idx.incomplete))
	for name := range idx.incomplete {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}
