package index

import (
	"sort"
	"time"
)

// SelectBoundedReadOnly returns at most limit job ids in deterministic
// priority order without modifying durable state: active (queued/running)
// jobs first, then producers of the exact focus commits, then remaining
// jobs in listing order (newest Started first, ties by ascending id).
// truncated reports whether the index holds jobs beyond the selected ids.
// It never rebuilds or writes the durable index; callers fall back to an
// explicit record scan when the index is missing, corrupt, or stale.
func (idx *Index) SelectBoundedReadOnly(limit int, focusCommits ...string) (ids []string, truncated bool, err error) {
	if limit <= 0 {
		return nil, false, nil
	}
	if err := idx.load(false, time.Time{}); err != nil {
		return nil, false, err
	}
	idx.mu.Lock()
	defer idx.mu.Unlock()
	total := len(idx.entries)
	if total == 0 {
		return nil, false, nil
	}
	capacity := limit
	if capacity > total {
		capacity = total
	}
	selected := make([]string, 0, capacity)
	seen := make(map[string]struct{}, capacity)
	add := func(candidates []string) {
		for _, id := range candidates {
			if len(selected) >= limit {
				return
			}
			if _, ok := idx.entries[id]; !ok {
				continue
			}
			if _, dup := seen[id]; dup {
				continue
			}
			seen[id] = struct{}{}
			selected = append(selected, id)
		}
	}

	// Active jobs are preserved ahead of history so queued/running work
	// (and pipeline slot blockers) cannot be sampled away by deep history.
	active := make([]string, 0)
	for _, state := range []string{"queued", "running"} {
		if b := idx.byState[state]; b != nil {
			active = append(active, idx.buildBucketSortedLocked(b)...)
		}
	}
	idx.sortListingOrderLocked(active)
	add(active)

	// Exact commit producers are the jobs whose output is one of the
	// caller's focus commits; branch-head or partial matches never qualify.
	if len(selected) < limit && len(focusCommits) > 0 {
		producers := make([]string, 0)
		focusSeen := make(map[string]struct{}, len(focusCommits))
		for _, commit := range focusCommits {
			if commit == "" {
				continue
			}
			if _, ok := focusSeen[commit]; ok {
				continue
			}
			focusSeen[commit] = struct{}{}
			producers = append(producers, idx.byOutput[commit]...)
		}
		idx.sortListingOrderLocked(producers)
		add(producers)
	}

	// Remaining capacity goes to recent history in the index listing order.
	if len(selected) < limit {
		add(idx.sortedIDs())
	}
	return selected, total > len(selected), nil
}

// sortListingOrderLocked orders ids by the index listing order (newest
// Started first, ties by ascending id), with id as the fallback for an
// entry that has no projection. The caller holds idx.mu.
func (idx *Index) sortListingOrderLocked(ids []string) {
	if len(ids) < 2 {
		return
	}
	sort.Slice(ids, func(i, j int) bool {
		a, aok := idx.entries[ids[i]]
		b, bok := idx.entries[ids[j]]
		if aok && bok {
			return jobOrderLess(a, b)
		}
		if aok != bok {
			return aok
		}
		return ids[i] < ids[j]
	})
}
