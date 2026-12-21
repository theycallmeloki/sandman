package main

// Durable, rebuildable job index.
//
// The authoritative job records remain <state>/jobs/<id>/job.json. Every
// listing, metrics count, and retention sweep reads the compact index at
// <state>/indexes/jobs.jsonl instead of scanning every historical job
// record. The index is a projection only: if it is missing, truncated,
// corrupt (bad header, bad checksum, torn line), or out of sync with the
// state directory, it is rebuilt from the job records and atomically
// rewritten. Save/delete paths update it in place; an index write failure
// never fails the authoritative job save — the file is invalidated so the
// next query rebuilds it.

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"log"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"sandman/client"
)

const (
	jobIndexFormat  = "sandman.job.index"
	jobIndexVersion = 1
)

// opsState is the daemon-scoped operations state added by the log/index
// retention work: the rebuildable job index and the log retention/query
// configuration. It lives in a per-daemon registry in this new file so the
// shared daemon/runtime_state definitions do not need to change for the
// index to work; a directly constructed test daemon gets the same lazy
// initialization as the production constructor.
type opsState struct {
	cfgMu   sync.Mutex
	logCfg  *logConfig
	sweepMu sync.Mutex
	swept   bool
	idx     jobIndex
}

var opsStates sync.Map // *daemon -> *opsState

func (d *daemon) ops() *opsState {
	if s, ok := opsStates.Load(d); ok {
		return s.(*opsState)
	}
	s, _ := opsStates.LoadOrStore(d, &opsState{})
	return s.(*opsState)
}

// jobIndexHeader is the first line of the index file.
type jobIndexHeader struct {
	Format  string `json:"format"`
	Version int    `json:"version"`
}

// jobIndexPayload is the checksummed unit of an index log line. A put
// carries the complete lightweight listing projection; a delete is a
// tombstone so a deleted job can never remain visible after a reload.
type jobIndexPayload struct {
	ID     string      `json:"id,omitempty"`
	Delete bool        `json:"delete,omitempty"`
	Job    *client.Job `json:"job,omitempty"`
}

type jobIndexFileSig struct {
	valid bool
	size  int64
	mod   int64
}

type jobIndex struct {
	mu      sync.RWMutex
	entries map[string]client.Job
	counts  map[string]int64
	ids     []string // sorted by started desc, id asc; rebuilt lazily
	dirty   bool     // ids needs rebuild
	idOrder []string // sorted by id asc for retention batches
	idDirty bool
	loaded  bool
	sig     jobIndexFileSig

	// Secondary lookup buckets avoid scanning the whole index for the
	// common history/list filters. Members remain the same projection as
	// entries; bucket order is cached lazily and invalidated on mutation.
	// byInput is the prerequisite posting list (input commit -> consuming
	// jobs) used by impact and the input-commit listing filter;
	// byPipelineActive holds queued/running jobs per pipeline so impact's
	// affected-job query stays bounded even with deep historical pipelines.
	byOutput         map[string][]string
	byPipeline       map[string]*jobBucket
	byPipelineActive map[string]*jobBucket
	byState          map[string]*jobBucket
	byInput          map[string]*jobBucket
}

// jobBucket is one secondary-index posting list. ids is the authority for
// membership; sorted caches ids in listing order until a mutation marks it
// dirty. versions is maintained only for pipeline buckets so a history-depth
// total can be computed without walking every pipeline job.
type jobBucket struct {
	ids      map[string]struct{}
	sorted   []string
	dirty    bool
	versions map[int]int
}

func (d *daemon) jobIndexPath() string {
	return filepath.Join(d.state, "indexes", "jobs.jsonl")
}

func (idx *jobIndex) replace(entries map[string]client.Job) {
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
	idx.byPipeline = map[string]*jobBucket{}
	idx.byPipelineActive = map[string]*jobBucket{}
	idx.byState = map[string]*jobBucket{}
	idx.byInput = map[string]*jobBucket{}
	for _, j := range entries {
		idx.addToBucketsLocked(j)
	}
}

func (idx *jobIndex) addToBucketsLocked(j client.Job) {
	if idx.byOutput == nil {
		idx.byOutput = map[string][]string{}
	}
	if idx.byPipeline == nil {
		idx.byPipeline = map[string]*jobBucket{}
	}
	if idx.byState == nil {
		idx.byState = map[string]*jobBucket{}
	}
	if idx.byPipelineActive == nil {
		idx.byPipelineActive = map[string]*jobBucket{}
	}
	if idx.byInput == nil {
		idx.byInput = map[string]*jobBucket{}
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
	return state == stateQueued || state == stateRunning
}

func (idx *jobIndex) removeFromBucketsLocked(j client.Job) {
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

func bucketAdd(m map[string]*jobBucket, key, id string, version int, trackVersions bool) {
	if key == "" || id == "" {
		return
	}
	b := m[key]
	if b == nil {
		b = &jobBucket{ids: map[string]struct{}{}, dirty: true}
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

func bucketRemove(m map[string]*jobBucket, key, id string, version int, trackVersions bool) {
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
func (idx *jobIndex) buildBucketSortedLocked(b *jobBucket) []string {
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
// rebuilds the lazy sort at most once after the bucket changes.
func (idx *jobIndex) stateBucketSnapshot(state string) []string {
	idx.mu.RLock()
	b := idx.byState[state]
	if b != nil && !b.dirty && b.sorted != nil {
		ids := b.sorted
		idx.mu.RUnlock()
		return ids
	}
	idx.mu.RUnlock()
	idx.mu.Lock()
	defer idx.mu.Unlock()
	b = idx.byState[state]
	if b == nil {
		return nil
	}
	return idx.buildBucketSortedLocked(b)
}

// outputBucketSnapshot returns the jobs that produced an output commit in
// listing order. The backing map stores id slices without per-key buckets
// because most commits have a single producer; duplicate producers are
// sorted on demand.
func (idx *jobIndex) outputBucketSnapshot(commit string) []string {
	idx.mu.RLock()
	ids := idx.byOutput[commit]
	if len(ids) <= 1 {
		idx.mu.RUnlock()
		return ids
	}
	idx.mu.RUnlock()
	idx.mu.Lock()
	defer idx.mu.Unlock()
	ids = idx.byOutput[commit]
	if len(ids) <= 1 {
		return ids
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
	return sorted
}

// pipelineBucketSnapshot returns a pipeline's jobs in listing order plus the
// number that satisfy a history floor (when useFloor is true). allMatch
// reports that every member satisfies the floor, letting callers page over
// ids without per-job version checks.
func (idx *jobIndex) pipelineBucketSnapshot(pipeline string, floor int, useFloor bool) (ids []string, total int, allMatch bool) {
	idx.mu.RLock()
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
		return ids, total, total == len(ids)
	}
	idx.mu.RUnlock()
	idx.mu.Lock()
	defer idx.mu.Unlock()
	b = idx.byPipeline[pipeline]
	if b == nil {
		return nil, 0, true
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
	return ids, total, total == len(ids)
}

// outputProducerIDsSorted returns every indexed job id that names commit as
// its output, sorted ascending so producer selection is deterministic.
func (idx *jobIndex) outputProducerIDsSorted(commit string) []string {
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
func (idx *jobIndex) candidateSnapshot(q jobQuery) ([]string, bool) {
	idx.mu.Lock()
	defer idx.mu.Unlock()

	type candidate struct {
		bucket  *jobBucket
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
			return nil, true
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
				return nil, true
			}
			candidates = append(candidates, candidate{bucket: b, members: len(b.ids)})
		} else {
			b := idx.byPipeline[q.Pipeline]
			if b == nil || len(b.ids) == 0 {
				return nil, true
			}
			candidates = append(candidates, candidate{bucket: b, members: len(b.ids)})
		}
	}
	if len(q.States) == 1 && q.States[0] != "" {
		b := idx.byState[q.States[0]]
		if b == nil || len(b.ids) == 0 {
			return nil, true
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
				return nil, true
			}
			candidates = append(candidates, candidate{bucket: b, members: len(b.ids)})
		}
	}
	if len(candidates) == 0 {
		return nil, false
	}
	best := candidates[0]
	for _, c := range candidates[1:] {
		if c.members < best.members {
			best = c
		}
	}
	if best.bucket != nil {
		return idx.buildBucketSortedLocked(best.bucket), true
	}
	if len(best.output) <= 1 {
		return best.output, true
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
	return sorted, true
}

// listingIDs returns the global listing-order snapshot without taking the
// write lock on the common cached path.
func (idx *jobIndex) listingIDs() []string {
	idx.mu.RLock()
	if !idx.dirty && idx.ids != nil {
		ids := idx.ids
		idx.mu.RUnlock()
		return ids
	}
	idx.mu.RUnlock()
	idx.mu.Lock()
	ids := idx.sortedIDs()
	idx.mu.Unlock()
	return ids
}

func (idx *jobIndex) sortedByIDLocked() []string {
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

func (idx *jobIndex) sortedIDs() []string {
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

func indexSig(path string) jobIndexFileSig {
	st, err := os.Stat(path)
	if err != nil {
		return jobIndexFileSig{}
	}
	return jobIndexFileSig{valid: true, size: st.Size(), mod: st.ModTime().UnixNano()}
}

func indexEntryFromRec(rec *jobRec) client.Job {
	j := rec.job()
	// The index is shared across goroutines; copy the slice so a later
	// mutation of the live record cannot race a reader of the index.
	if j.InputCommits != nil {
		j.InputCommits = append([]string(nil), j.InputCommits...)
	}
	return j
}

// ensureJobIndex loads the durable index or rebuilds it from the
// authoritative job records when missing or corrupt.
func (d *daemon) ensureJobIndex() error {
	s := d.ops()
	idx := &s.idx
	path := d.jobIndexPath()
	sig := indexSig(path)
	idx.mu.RLock()
	if idx.loaded && idx.sig == sig {
		idx.mu.RUnlock()
		return nil
	}
	idx.mu.RUnlock()

	idx.mu.Lock()
	defer idx.mu.Unlock()
	// Re-check after taking the write lock: another query may have loaded
	// or rebuilt while this one waited.
	if idx.loaded && idx.sig == sig {
		return nil
	}
	if sig.valid {
		entries, err := loadJobIndexFile(path)
		if err == nil {
			idx.replace(entries)
			idx.loaded = true
			idx.sig = sig
			return nil
		}
		log.Printf("sandman: job index %s unusable (%v); rebuilding from job records", path, err)
	}
	entries, err := scanJobRecords(d)
	if err != nil {
		return err
	}
	idx.replace(entries)
	idx.loaded = true
	if werr := writeJobIndexFile(path, entries); werr != nil {
		// The index is derived state: a failed rewrite must not fail the
		// query or lose authoritative records. Invalidate so the next
		// query retries the rebuild rather than trusting a half-written
		// file.
		log.Printf("sandman: write job index %s: %v", path, werr)
		_ = os.Remove(path)
		idx.sig = jobIndexFileSig{}
		return nil
	}
	idx.sig = indexSig(path)
	return nil
}

func loadJobIndexFile(path string) (map[string]client.Job, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	rd := bufio.NewReaderSize(f, 64*1024)
	line, err := rd.ReadBytes('\n')
	if err != nil {
		return nil, fmt.Errorf("read header: %w", err)
	}
	var hdr jobIndexHeader
	if err := json.Unmarshal(line, &hdr); err != nil || hdr.Format != jobIndexFormat || hdr.Version != jobIndexVersion {
		return nil, fmt.Errorf("invalid header")
	}
	entries := map[string]client.Job{}
	for {
		raw, err := rd.ReadBytes('\n')
		if err == io.EOF {
			if len(raw) > 0 {
				return nil, fmt.Errorf("torn trailing index line")
			}
			break
		}
		if err != nil {
			return nil, err
		}
		if len(raw) == 0 || (len(raw) == 1 && raw[0] == '\n') {
			continue
		}
		payload, perr := parseJobIndexLine(raw)
		if perr != nil {
			return nil, perr
		}
		if payload.Delete {
			if payload.ID != "" {
				delete(entries, payload.ID)
			}
			continue
		}
		if payload.Job == nil || payload.Job.ID == "" {
			return nil, fmt.Errorf("index line missing job")
		}
		entries[payload.Job.ID] = *payload.Job
	}
	return entries, nil
}

func parseJobIndexLine(raw []byte) (jobIndexPayload, error) {
	var line struct {
		CRC     uint32          `json:"crc"`
		Payload json.RawMessage `json:"payload"`
	}
	if err := json.Unmarshal(raw, &line); err != nil {
		return jobIndexPayload{}, fmt.Errorf("index line: %w", err)
	}
	if len(line.Payload) == 0 {
		return jobIndexPayload{}, fmt.Errorf("index line missing payload")
	}
	if crc32.ChecksumIEEE(line.Payload) != line.CRC {
		return jobIndexPayload{}, fmt.Errorf("index line checksum mismatch")
	}
	var p jobIndexPayload
	if err := json.Unmarshal(line.Payload, &p); err != nil {
		return jobIndexPayload{}, fmt.Errorf("index payload: %w", err)
	}
	return p, nil
}

func encodeJobIndexLine(p jobIndexPayload) ([]byte, error) {
	payload, err := json.Marshal(p)
	if err != nil {
		return nil, err
	}
	line := struct {
		CRC     uint32          `json:"crc"`
		Payload json.RawMessage `json:"payload"`
	}{CRC: crc32.ChecksumIEEE(payload), Payload: payload}
	b, err := json.Marshal(line)
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

func writeJobIndexFile(path string, entries map[string]client.Job) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, "jobs-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	ok := false
	defer func() {
		if !ok {
			_ = tmp.Close()
			_ = os.Remove(tmpName)
		}
	}()
	w := bufio.NewWriterSize(tmp, 64*1024)
	hdr, _ := json.Marshal(jobIndexHeader{Format: jobIndexFormat, Version: jobIndexVersion})
	if _, err := w.Write(append(hdr, '\n')); err != nil {
		return err
	}
	ids := make([]string, 0, len(entries))
	for id := range entries {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		j := entries[id]
		line, err := encodeJobIndexLine(jobIndexPayload{ID: id, Job: &j})
		if err != nil {
			return err
		}
		if _, err := w.Write(line); err != nil {
			return err
		}
	}
	if err := w.Flush(); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmpName, 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	ok = true
	return nil
}

func scanJobRecords(d *daemon) (map[string]client.Job, error) {
	d.runtime().jobHistoryListings.Add(1)
	root := filepath.Join(d.state, "jobs")
	entries, err := os.ReadDir(root)
	if err != nil {
		if os.IsNotExist(err) {
			return map[string]client.Job{}, nil
		}
		return nil, err
	}
	out := make(map[string]client.Job, len(entries))
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		b, err := os.ReadFile(filepath.Join(root, e.Name(), "job.json"))
		if err != nil {
			continue
		}
		var rec jobRec
		if json.Unmarshal(b, &rec) != nil {
			continue
		}
		if rec.ID == "" {
			rec.ID = e.Name()
		}
		out[rec.ID] = indexEntryFromRec(&rec)
	}
	return out, nil
}

func (d *daemon) appendJobIndexLine(p jobIndexPayload) {
	s := d.ops()
	idx := &s.idx
	path := d.jobIndexPath()
	line, err := encodeJobIndexLine(p)
	if err != nil {
		return
	}
	idx.mu.Lock()
	defer idx.mu.Unlock()
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		_ = os.Remove(path)
		idx.sig = jobIndexFileSig{}
		return
	}
	if _, err := f.Write(line); err != nil {
		_ = f.Close()
		_ = os.Remove(path)
		idx.sig = jobIndexFileSig{}
		return
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(path)
		idx.sig = jobIndexFileSig{}
		return
	}
	idx.sig = indexSig(path)
}

// observeJobIndex mirrors one authoritative job save into the index.
func (d *daemon) observeJobIndex(rec *jobRec) {
	if rec == nil || rec.ID == "" {
		return
	}
	if err := d.ensureJobIndex(); err != nil {
		log.Printf("sandman: job index load: %v", err)
		return
	}
	j := indexEntryFromRec(rec)
	s := d.ops()
	idx := &s.idx
	idx.mu.Lock()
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
	idx.mu.Unlock()
	d.appendJobIndexLine(jobIndexPayload{ID: j.ID, Job: &j})
}

// removeJobIndex drops a deleted job from the index and appends a durable
// tombstone.
func (d *daemon) removeJobIndex(id string) {
	if id == "" {
		return
	}
	if err := d.ensureJobIndex(); err != nil {
		log.Printf("sandman: job index load: %v", err)
		return
	}
	s := d.ops()
	idx := &s.idx
	idx.mu.Lock()
	if old, ok := idx.entries[id]; ok {
		delete(idx.entries, id)
		idx.counts[old.State]--
		idx.removeFromBucketsLocked(old)
		idx.dirty = true
		idx.idDirty = true
	}
	idx.mu.Unlock()
	d.appendJobIndexLine(jobIndexPayload{ID: id, Delete: true})
}

// clearJobIndex resets the in-memory index and removes the durable file
// (reset wipes the state directory as well).
func (d *daemon) clearJobIndex() {
	s := d.ops()
	idx := &s.idx
	idx.mu.Lock()
	idx.replace(map[string]client.Job{})
	idx.loaded = false
	idx.sig = jobIndexFileSig{}
	idx.mu.Unlock()
	_ = os.Remove(d.jobIndexPath())
}

// jobStateCounts returns a copy of the indexed jobs-by-state counts used
// by the metrics endpoint. It never walks historical job records.
func (d *daemon) jobStateCounts() (map[string]int64, error) {
	if err := d.ensureJobIndex(); err != nil {
		return nil, err
	}
	s := d.ops()
	idx := &s.idx
	idx.mu.RLock()
	defer idx.mu.RUnlock()
	out := make(map[string]int64, len(idx.counts))
	for st, n := range idx.counts {
		out[st] = n
	}
	return out, nil
}

// jobIndexBatch returns one deterministic batch of indexed jobs in id
// order, plus the next batch cursor ("" when done). Retention uses this
// cursor to bound memory and time per sweep.
func (d *daemon) jobIndexBatch(after string, limit int) (batch []client.Job, next string, err error) {
	if err := d.ensureJobIndex(); err != nil {
		return nil, "", err
	}
	if limit <= 0 {
		return nil, "", errors.New("job index batch limit must be positive")
	}
	s := d.ops()
	idx := &s.idx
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

// jobIndexFindState returns the newest indexed job in any of states.
func (d *daemon) jobIndexFindState(states ...string) (client.Job, bool, error) {
	if err := d.ensureJobIndex(); err != nil {
		return client.Job{}, false, err
	}
	s := d.ops()
	idx := &s.idx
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

// jobIndexJobsByPipeline returns the lightweight indexed jobs for a
// pipeline, newest first.
func (d *daemon) jobIndexJobsByPipeline(pipeline string, max int) ([]client.Job, error) {
	if err := d.ensureJobIndex(); err != nil {
		return nil, err
	}
	s := d.ops()
	idx := &s.idx
	idx.mu.Lock()
	ids := idx.sortedIDs()
	idx.mu.Unlock()
	idx.mu.RLock()
	defer idx.mu.RUnlock()
	out := make([]client.Job, 0, 8)
	for _, id := range ids {
		j := idx.entries[id]
		if pipeline != "" && j.Pipeline != pipeline {
			continue
		}
		out = append(out, j)
		if max > 0 && len(out) >= max {
			break
		}
	}
	return out, nil
}

func (d *daemon) jobIndexRemoveMissing(id string) {
	d.removeJobIndex(id)
}

// timeStart parses a job timestamp, returning zero for missing/invalid.
func timeStart(s string) time.Time {
	if s == "" {
		return time.Time{}
	}
	t, _ := time.Parse(time.RFC3339Nano, s)
	return t
}
