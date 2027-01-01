package index

import (
	"sort"
	"time"

	"sandman/client"
)

// bucket is one secondary-index posting list. ids is the authority for
// membership; sorted caches ids in listing order until a mutation marks it
// dirty. versions is maintained only for pipeline buckets so a history-depth
// total can be computed without walking every pipeline job.
type bucket struct {
	ids      map[string]struct{}
	sorted   []string
	dirty    bool
	versions map[int]int
}

func (idx *Index) addToBucketsLocked(j client.Job) {
	if idx.byOutput == nil {
		idx.byOutput = map[string][]string{}
	}
	if idx.byPipeline == nil {
		idx.byPipeline = map[string]*bucket{}
	}
	if idx.byState == nil {
		idx.byState = map[string]*bucket{}
	}
	if idx.byPipelineActive == nil {
		idx.byPipelineActive = map[string]*bucket{}
	}
	if idx.byInput == nil {
		idx.byInput = map[string]*bucket{}
	}
	if j.OutputCommit != "" && j.ID != "" {
		out := idx.byOutput[j.OutputCommit]
		found := false
		for _, id := range out {
			if id == j.ID {
				found = true
				break
			}
		}
		if !found {
			idx.byOutput[j.OutputCommit] = append(out, j.ID)
		}
	}
	bucketAdd(idx.byPipeline, j.Pipeline, j.ID, j.Version, true)
	if jobStateIsActive(j.State) {
		bucketAdd(idx.byPipelineActive, j.Pipeline, j.ID, 0, false)
	}
	bucketAdd(idx.byState, j.State, j.ID, 0, false)
	for _, input := range j.InputCommits {
		bucketAdd(idx.byInput, input, j.ID, 0, false)
	}
}

func jobStateIsActive(state string) bool {
	return state == "queued" || state == "running"
}

func (idx *Index) removeFromBucketsLocked(j client.Job) {
	if j.OutputCommit != "" && j.ID != "" {
		if out, ok := idx.byOutput[j.OutputCommit]; ok {
			kept := out[:0]
			for _, id := range out {
				if id != j.ID {
					kept = append(kept, id)
				}
			}
			if len(kept) == 0 {
				delete(idx.byOutput, j.OutputCommit)
			} else {
				idx.byOutput[j.OutputCommit] = kept
			}
		}
	}
	bucketRemove(idx.byPipeline, j.Pipeline, j.ID, j.Version, true)
	if jobStateIsActive(j.State) {
		bucketRemove(idx.byPipelineActive, j.Pipeline, j.ID, 0, false)
	}
	bucketRemove(idx.byState, j.State, j.ID, 0, false)
	inputSeen := map[string]bool{}
	for _, input := range j.InputCommits {
		if input == "" || inputSeen[input] {
			continue
		}
		inputSeen[input] = true
		bucketRemove(idx.byInput, input, j.ID, 0, false)
	}
}

func bucketAdd(m map[string]*bucket, key, id string, version int, trackVersions bool) {
	if key == "" || id == "" {
		return
	}
	b := m[key]
	if b == nil {
		b = &bucket{ids: map[string]struct{}{}, dirty: true}
		if trackVersions {
			b.versions = map[int]int{}
		}
		m[key] = b
	}
	if _, ok := b.ids[id]; ok {
		return
	}
	b.ids[id] = struct{}{}
	b.dirty = true
	b.sorted = nil
	if trackVersions {
		b.versions[version]++
	}
}

func bucketRemove(m map[string]*bucket, key, id string, version int, trackVersions bool) {
	if key == "" || id == "" {
		return
	}
	b := m[key]
	if b == nil {
		return
	}
	if _, ok := b.ids[id]; !ok {
		return
	}
	delete(b.ids, id)
	if trackVersions {
		b.versions[version]--
		if b.versions[version] <= 0 {
			delete(b.versions, version)
		}
	}
	if len(b.ids) == 0 {
		delete(m, key)
		return
	}
	b.dirty = true
	b.sorted = nil
}

// buildBucketSortedLocked returns the bucket's ids in listing order. The
// caller holds idx.mu for writing. When the global listing order is already
// cached, filtering it by bucket membership is a linear pass with no sort;
// otherwise only the bucket is ordered, by extracted Started/ID keys rather
// than repeated map lookups inside the comparator.
func (idx *Index) buildBucketSortedLocked(b *bucket) []string {
	if !b.dirty && b.sorted != nil {
		return b.sorted
	}
	if !idx.dirty && idx.ids != nil {
		ids := make([]string, 0, len(b.ids))
		for _, id := range idx.ids {
			if _, ok := b.ids[id]; ok {
				ids = append(ids, id)
			}
		}
		b.sorted = ids
		b.dirty = false
		return ids
	}
	type bucketOrderKey struct {
		id      string
		started string
		ok      bool
	}
	items := make([]bucketOrderKey, 0, len(b.ids))
	for id := range b.ids {
		j, ok := idx.entries[id]
		items = append(items, bucketOrderKey{id: id, started: j.Started, ok: ok})
	}
	sort.Slice(items, func(i, j int) bool {
		a, c := items[i], items[j]
		if a.ok && c.ok {
			if a.started != c.started {
				return a.started > c.started
			}
			return a.id < c.id
		}
		if a.ok != c.ok {
			return a.ok
		}
		return a.id < c.id
	})
	ids := make([]string, len(items))
	for i, item := range items {
		ids[i] = item.id
	}
	b.sorted = ids
	b.dirty = false
	return ids
}

// stateBucketSnapshot returns one state's job ids in listing order and
// rebuilds the lazy sort at most once after the bucket changes. The deadline
// bounds its lock acquisitions; zero means wait indefinitely.
func (idx *Index) stateBucketSnapshot(state string, deadline time.Time) ([]string, error) {
	if err := idx.mu.RLockWithin(deadline); err != nil {
		return nil, err
	}
	b := idx.byState[state]
	if b != nil && !b.dirty && b.sorted != nil {
		ids := b.sorted
		idx.mu.RUnlock()
		return ids, nil
	}
	idx.mu.RUnlock()
	if err := idx.mu.LockWithin(deadline); err != nil {
		return nil, err
	}
	defer idx.mu.Unlock()
	b = idx.byState[state]
	if b == nil {
		return nil, nil
	}
	return idx.buildBucketSortedLocked(b), nil
}

// outputBucketSnapshot returns the jobs that produced an output commit in
// listing order. The backing map stores id slices without per-key buckets
// because most commits have a single producer; duplicate producers are
// sorted on demand. The deadline bounds its lock acquisitions; zero means
// wait indefinitely.
func (idx *Index) outputBucketSnapshot(commit string, deadline time.Time) ([]string, error) {
	if err := idx.mu.RLockWithin(deadline); err != nil {
		return nil, err
	}
	ids := idx.byOutput[commit]
	if len(ids) <= 1 {
		idx.mu.RUnlock()
		return ids, nil
	}
	idx.mu.RUnlock()
	if err := idx.mu.LockWithin(deadline); err != nil {
		return nil, err
	}
	defer idx.mu.Unlock()
	ids = idx.byOutput[commit]
	if len(ids) <= 1 {
		return ids, nil
	}
	sorted := append([]string(nil), ids...)
	sort.Slice(sorted, func(i, j int) bool {
		a, aok := idx.entries[sorted[i]]
		b, bok := idx.entries[sorted[j]]
		if aok && bok {
			return jobOrderLess(a, b)
		}
		if aok != bok {
			return aok
		}
		return sorted[i] < sorted[j]
	})
	return sorted, nil
}

// pipelineBucketSnapshot returns a pipeline's jobs in listing order plus the
// number that satisfy a history floor (when useFloor is true). allMatch
// reports that every member satisfies the floor, letting callers page over
// ids without per-job version checks. The deadline bounds its lock
// acquisitions; zero means wait indefinitely.
func (idx *Index) pipelineBucketSnapshot(pipeline string, floor int, useFloor bool, deadline time.Time) (ids []string, total int, allMatch bool, err error) {
	if err := idx.mu.RLockWithin(deadline); err != nil {
		return nil, 0, false, err
	}
	b := idx.byPipeline[pipeline]
	if b != nil && !b.dirty && b.sorted != nil {
		ids = b.sorted
		total = len(ids)
		if useFloor {
			total = 0
			for v, n := range b.versions {
				if v >= floor {
					total += n
				}
			}
		}
		idx.mu.RUnlock()
		return ids, total, total == len(ids), nil
	}
	idx.mu.RUnlock()
	if err := idx.mu.LockWithin(deadline); err != nil {
		return nil, 0, false, err
	}
	defer idx.mu.Unlock()
	b = idx.byPipeline[pipeline]
	if b == nil {
		return nil, 0, true, nil
	}
	ids = idx.buildBucketSortedLocked(b)
	total = len(ids)
	if useFloor {
		total = 0
		for v, n := range b.versions {
			if v >= floor {
				total += n
			}
		}
	}
	return ids, total, total == len(ids), nil
}

// ProducerIDs returns every indexed job id that names commit as
// its output, sorted ascending so producer selection is deterministic.
func (idx *Index) ProducerIDs(commit string) []string {
	if commit == "" {
		return nil
	}
	idx.mu.RLock()
	src := idx.byOutput[commit]
	if len(src) == 0 {
		idx.mu.RUnlock()
		return nil
	}
	out := append([]string(nil), src...)
	idx.mu.RUnlock()
	sort.Strings(out)
	return out
}

// candidateSnapshot returns a posting-list snapshot that is a superset of
// every job matching q, or bounded=false when no secondary bucket applies.
// It chooses the smallest applicable bucket among output, pipeline, active
// pipeline, state, and input-commit posting lists so filtered queries stay
// proportional to the selective dimension instead of scanning the whole
// index. A missing required bucket proves there are no matches and returns
// an empty snapshot with bounded=true.
func (idx *Index) candidateSnapshot(q Query) ([]string, bool, error) {
	if err := idx.mu.LockWithin(q.Deadline); err != nil {
		return nil, false, err
	}
	defer idx.mu.Unlock()

	type candidate struct {
		bucket  *bucket
		output  []string
		commit  string
		members int
	}
	var candidates []candidate

	// Each filter below contributes at least one required superset bucket or
	// output slice. Missing keys mean the filter cannot match any job.
	if q.OutputCommit != "" {
		ids := idx.byOutput[q.OutputCommit]
		if len(ids) == 0 {
			return nil, true, nil
		}
		candidates = append(candidates, candidate{output: ids, commit: q.OutputCommit, members: len(ids)})
	}
	statesActiveOnly := len(q.States) > 0
	for _, st := range q.States {
		if !jobStateIsActive(st) {
			statesActiveOnly = false
			break
		}
	}
	if q.Pipeline != "" {
		if statesActiveOnly {
			b := idx.byPipelineActive[q.Pipeline]
			if b == nil || len(b.ids) == 0 {
				return nil, true, nil
			}
			candidates = append(candidates, candidate{bucket: b, members: len(b.ids)})
		} else {
			b := idx.byPipeline[q.Pipeline]
			if b == nil || len(b.ids) == 0 {
				return nil, true, nil
			}
			candidates = append(candidates, candidate{bucket: b, members: len(b.ids)})
		}
	}
	if len(q.States) == 1 && q.States[0] != "" {
		b := idx.byState[q.States[0]]
		if b == nil || len(b.ids) == 0 {
			return nil, true, nil
		}
		candidates = append(candidates, candidate{bucket: b, members: len(b.ids)})
	}
	if len(q.InputCommits) > 0 {
		seen := map[string]bool{}
		for _, input := range q.InputCommits {
			if input == "" || seen[input] {
				continue
			}
			seen[input] = true
			b := idx.byInput[input]
			if b == nil || len(b.ids) == 0 {
				return nil, true, nil
			}
			candidates = append(candidates, candidate{bucket: b, members: len(b.ids)})
		}
	}
	if len(candidates) == 0 {
		return nil, false, nil
	}
	best := candidates[0]
	for _, c := range candidates[1:] {
		if c.members < best.members {
			best = c
		}
	}
	if best.bucket != nil {
		return idx.buildBucketSortedLocked(best.bucket), true, nil
	}
	if len(best.output) <= 1 {
		return best.output, true, nil
	}
	sorted := append([]string(nil), best.output...)
	sort.Slice(sorted, func(i, j int) bool {
		a, aok := idx.entries[sorted[i]]
		b, bok := idx.entries[sorted[j]]
		if aok && bok {
			return jobOrderLess(a, b)
		}
		if aok != bok {
			return aok
		}
		return sorted[i] < sorted[j]
	})
	return sorted, true, nil
}
