package index

import (
	"sort"
	"time"
)

// Candidate is the minimal listing projection needed to order a bounded job
// selection. The durable index and the read-only directory fallback both
// order jobs through SelectBoundedCandidates so their selection is identical.
type Candidate struct {
	ID           string
	State        string
	OutputCommit string
	Started      string
}

func candidateListingLess(a, b Candidate) bool {
	if a.Started != b.Started {
		return a.Started > b.Started
	}
	return a.ID < b.ID
}

// SelectBoundedCandidates returns at most limit candidate ids in
// deterministic priority order: active (queued/running) jobs first, then
// producers of the exact focus commits, then remaining jobs in listing order
// (newest Started first, ties by ascending id). truncated reports whether
// candidates holds jobs beyond the selected ids. Selection is read-only and
// independent of candidate slice order.
func SelectBoundedCandidates(candidates []Candidate, limit int, focusCommits ...string) (ids []string, truncated bool) {
	if limit <= 0 || len(candidates) == 0 {
		return nil, false
	}
	byID := make(map[string]Candidate, len(candidates))
	for _, c := range candidates {
		if c.ID == "" {
			continue
		}
		if _, dup := byID[c.ID]; dup {
			continue
		}
		byID[c.ID] = c
	}
	total := len(byID)
	if total == 0 {
		return nil, false
	}
	capacity := limit
	if capacity > total {
		capacity = total
	}
	selected := make([]string, 0, capacity)
	seen := make(map[string]struct{}, capacity)
	add := func(group []Candidate) {
		sort.Slice(group, func(i, j int) bool { return candidateListingLess(group[i], group[j]) })
		for _, c := range group {
			if len(selected) >= limit {
				return
			}
			if _, dup := seen[c.ID]; dup {
				continue
			}
			seen[c.ID] = struct{}{}
			selected = append(selected, c.ID)
		}
	}

	// Active jobs are preserved ahead of history so queued/running work
	// (and pipeline slot blockers) cannot be sampled away by deep history.
	active := make([]Candidate, 0)
	for _, c := range byID {
		if c.State == "queued" || c.State == "running" {
			active = append(active, c)
		}
	}
	add(active)

	// Exact commit producers are the jobs whose output is one of the
	// caller's focus commits; branch-head or partial matches never qualify.
	if len(selected) < limit && len(focusCommits) > 0 {
		focus := make(map[string]struct{}, len(focusCommits))
		for _, commit := range focusCommits {
			if commit != "" {
				focus[commit] = struct{}{}
			}
		}
		producers := make([]Candidate, 0)
		if len(focus) > 0 {
			for _, c := range byID {
				if _, ok := focus[c.OutputCommit]; ok {
					producers = append(producers, c)
				}
			}
		}
		add(producers)
	}

	// Remaining capacity goes to recent history in listing order.
	if len(selected) < limit {
		all := make([]Candidate, 0, len(byID))
		for _, c := range byID {
			all = append(all, c)
		}
		add(all)
	}
	return selected, total > len(selected)
}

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
	if len(idx.entries) == 0 {
		return nil, false, nil
	}
	candidates := make([]Candidate, 0, len(idx.entries))
	for id, j := range idx.entries {
		candidates = append(candidates, Candidate{
			ID:           id,
			State:        j.State,
			OutputCommit: j.OutputCommit,
			Started:      j.Started,
		})
	}
	ids, truncated = SelectBoundedCandidates(candidates, limit, focusCommits...)
	return ids, truncated, nil
}
