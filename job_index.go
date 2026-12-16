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
	} else if idx.counts == nil {
		idx.counts = map[string]int64{}
	}
	idx.entries[j.ID] = j
	idx.counts[j.State]++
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
