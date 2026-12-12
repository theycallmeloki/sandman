package scheduler

import (
	"sort"
	"sync"

	"sandman/client"
)

// SubscriberKey identifies one (repo, branch) pair a pipeline consumes. Runs
// of NULs are impossible in a repository or branch name, so the
// concatenation is unambiguous.
type SubscriberKey string

// NewSubscriberKey builds the key for a repo/branch pair; an empty branch is
// the default branch.
func NewSubscriberKey(repo, branch string) SubscriberKey {
	return SubscriberKey(repo + "\x00" + client.InputBranch(client.Input{Branch: branch}))
}

// PipelineSubscriber is one pipeline's subscription-bearing record entry, as
// handed to the index rebuild: a stopped pipeline is not a subscriber.
type PipelineSubscriber struct {
	Name    string
	Input   *client.Input
	Stopped bool
}

// Subscriptions resolves a pipeline's input tree to the (repo, branch) pairs
// it subscribes to. Every repo-bearing input node contributes its branch,
// nested crosses/unions included; a size trigger additionally subscribes to
// the branch it watches (its own branch field is the derived accumulation
// branch after trigger derivation). The position is the node's walk index —
// the same numbering trigger ledgers and accumulation branches use.
func Subscriptions(in *client.Input) map[SubscriberKey][]int {
	out := map[SubscriberKey][]int{}
	if in == nil {
		return out
	}
	add := func(repo, branch string, pos int) {
		if repo == "" {
			return
		}
		key := NewSubscriberKey(repo, branch)
		for _, p := range out[key] {
			if p == pos {
				return
			}
		}
		out[key] = append(out[key], pos)
	}
	pos := 0
	WalkInputs(in, func(cur *client.Input) {
		if cur.Repo != "" {
			add(cur.Repo, client.InputBranch(*cur), pos)
			if cur.Trigger != nil && cur.Trigger.SizeBytes > 0 {
				branch := cur.Trigger.Branch
				if branch == "" {
					branch = client.InputBranch(*cur)
				}
				add(cur.Repo, branch, pos)
			}
		}
		pos++
	})
	return out
}

// WalkInputs visits every input node of a pipeline's input tree, depth-first:
// each combiner's members (cross, union, join, group, in declaration order)
// are visited before the node itself. Every input derivation shares this
// single walker so a side nested under any combiner is seen by every
// derivation, and the position counter stays in lock step across them.
func WalkInputs(in *client.Input, visit func(*client.Input)) {
	if in == nil {
		return
	}
	for i := range in.Cross {
		WalkInputs(&in.Cross[i], visit)
	}
	for i := range in.Union {
		WalkInputs(&in.Union[i], visit)
	}
	for i := range in.Join {
		WalkInputs(&in.Join[i], visit)
	}
	for i := range in.Group {
		WalkInputs(&in.Group[i], visit)
	}
	visit(in)
}

// SubscriberIndex maps a (repo, branch) pair to the pipelines that subscribe
// to it and the input positions responsible. It is the trigger path's only
// view of consumers: a finished commit looks up its subscribers instead of
// listing (and loading) every pipeline, so a large pipeline fleet does not
// slow dispatch. The index is an in-memory projection of the durable
// pipeline records, maintained on save and rebuilt once at startup.
type SubscriberIndex struct {
	mu sync.RWMutex
	// byKey maps a subscription to pipeline name → input positions.
	byKey map[SubscriberKey]map[string]map[int]struct{}
	// byPipeline maps a pipeline to every key it currently holds, so a
	// replacement or deletion removes exactly its old subscriptions.
	byPipeline map[string][]SubscriberKey
	// ready is set once the index reflects the durable pipeline set. A
	// daemon constructed without the startup hook (tests, recovery
	// helpers) rebuilds on first trigger instead of serving an empty
	// index; a live daemon is rebuilt before it accepts commits.
	ready bool
}

// Observe replaces a saved pipeline's subscription set. Callers pass nil
// subscriptions (or Remove) for a stopped pipeline: commits made while it is
// paused must not fire it.
func (idx *SubscriberIndex) Observe(name string, subs map[SubscriberKey][]int) {
	if name == "" {
		return
	}
	idx.mu.Lock()
	defer idx.mu.Unlock()
	idx.removeLocked(name)
	if idx.byKey == nil {
		idx.byKey = map[SubscriberKey]map[string]map[int]struct{}{}
	}
	keys := make([]SubscriberKey, 0, len(subs))
	for key, positions := range subs {
		keys = append(keys, key)
		pls := idx.byKey[key]
		if pls == nil {
			pls = map[string]map[int]struct{}{}
			idx.byKey[key] = pls
		}
		set := make(map[int]struct{}, len(positions))
		for _, pos := range positions {
			set[pos] = struct{}{}
		}
		pls[name] = set
	}
	if len(keys) > 0 {
		sort.Slice(keys, func(i, j int) bool { return keys[i] < keys[j] })
		if idx.byPipeline == nil {
			idx.byPipeline = map[string][]SubscriberKey{}
		}
		idx.byPipeline[name] = keys
	}
}

func (idx *SubscriberIndex) removeLocked(name string) {
	keys, ok := idx.byPipeline[name]
	if !ok {
		return
	}
	delete(idx.byPipeline, name)
	for _, key := range keys {
		pls := idx.byKey[key]
		delete(pls, name)
		if len(pls) == 0 {
			delete(idx.byKey, key)
		}
	}
}

// Remove drops a pipeline explicitly (deleting its record without a save).
func (idx *SubscriberIndex) Remove(name string) {
	idx.mu.Lock()
	idx.removeLocked(name)
	idx.mu.Unlock()
}

// Clear drops every entry (the whole pipeline set was reset).
func (idx *SubscriberIndex) Clear() {
	idx.mu.Lock()
	idx.byKey = map[SubscriberKey]map[string]map[int]struct{}{}
	idx.byPipeline = map[string][]SubscriberKey{}
	idx.ready = false
	idx.mu.Unlock()
}

// Lookup returns the pipelines subscribed to a key and their input positions.
// The returned slices are copies, safe to use without the lock.
func (idx *SubscriberIndex) Lookup(key SubscriberKey) map[string][]int {
	idx.mu.RLock()
	defer idx.mu.RUnlock()
	pls := idx.byKey[key]
	out := make(map[string][]int, len(pls))
	for name, positions := range pls {
		ps := make([]int, 0, len(positions))
		for pos := range positions {
			ps = append(ps, pos)
		}
		sort.Ints(ps)
		out[name] = ps
	}
	return out
}

// Ready reports whether the index reflects the durable pipeline set.
func (idx *SubscriberIndex) Ready() bool {
	idx.mu.RLock()
	defer idx.mu.RUnlock()
	return idx.ready
}

// Rebuild replaces the index with the durable pipeline records' current
// subscriptions and marks it ready. Stopped pipelines and entries without a
// definition contribute nothing.
func (idx *SubscriberIndex) Rebuild(entries []PipelineSubscriber) {
	byKey := map[SubscriberKey]map[string]map[int]struct{}{}
	byPipeline := map[string][]SubscriberKey{}
	for _, entry := range entries {
		if entry.Name == "" || entry.Stopped || entry.Input == nil {
			continue
		}
		subs := Subscriptions(entry.Input)
		keys := make([]SubscriberKey, 0, len(subs))
		for key, positions := range subs {
			keys = append(keys, key)
			pls := byKey[key]
			if pls == nil {
				pls = map[string]map[int]struct{}{}
				byKey[key] = pls
			}
			set := make(map[int]struct{}, len(positions))
			for _, pos := range positions {
				set[pos] = struct{}{}
			}
			pls[entry.Name] = set
		}
		sort.Slice(keys, func(i, j int) bool { return keys[i] < keys[j] })
		byPipeline[entry.Name] = keys
	}
	idx.mu.Lock()
	idx.byKey = byKey
	idx.byPipeline = byPipeline
	idx.ready = true
	idx.mu.Unlock()
}
