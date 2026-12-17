package publication

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Durable derived indexes and terminal-history compaction for the delivery
// journal.
//
// Authoritative state remains one JSON record per delivery key. The unresolved
// index (<dir>/.index/unresolved.json) contains only keys whose record is
// pending or delivering; it is bounded by outstanding work, not total delivery
// history, and is rebuilt from the authoritative records whenever it is
// missing, corrupt, or inconsistent. Terminal records (delivered/suppressed)
// may be compacted after a caller-supplied safe retention boundary into
// <dir>/.compacted/<key>.json: a compact acknowledgement with the same identity
// and terminal state but without the per-subscriber retry ledger. Compaction
// never selects pending/delivering records.
const (
	storeLockStripes = 64
	indexVersion     = 1
	indexDirName     = ".index"
	indexFileName    = "unresolved.json"
	compactedDirName = ".compacted"
)

type unresolvedIndex struct {
	Version int      `json:"version"`
	Keys    []string `json:"keys"`
}

// IndexPath is the derived unresolved-index file path. It is exposed for
// diagnostics, backup/restore verification, and tests that corrupt or remove
// the index to exercise rebuild.
func (s *Store) IndexPath() string {
	return filepath.Join(s.Dir, indexDirName, indexFileName)
}

func (s *Store) compactedDir() string {
	return filepath.Join(s.Dir, compactedDirName)
}

func (s *Store) compactedPath(key string) string {
	return filepath.Join(s.compactedDir(), key+".json")
}

func isActiveState(state string) bool {
	// An empty state is a legacy never-started record; reconciliation has
	// always treated it as unresolved (Promoted/Begin move it to pending or
	// delivering), so keep it indexed while it is not terminal.
	return state == "" || state == StatePending || state == StateDelivering
}

// lockKey serializes mutations for one delivery key without serializing
// independent keys. Lock ordering is always stripe -> indexMu.
func (s *Store) lockKey(key string) func() {
	const offset64 = 14695981039346656037
	const prime64 = 1099511628211
	h := uint64(offset64)
	for i := 0; i < len(key); i++ {
		h ^= uint64(key[i])
		h *= prime64
	}
	m := &s.stripes[h%storeLockStripes]
	m.Lock()
	return m.Unlock
}

func writeAtomic(path string, b []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func readRecordBytes(b []byte) (Record, bool) {
	var rec Record
	if err := json.Unmarshal(b, &rec); err != nil || rec.Key == "" {
		return Record{}, false
	}
	return rec, true
}

func readRecordPath(path string) (Record, []byte, bool) {
	b, err := os.ReadFile(path)
	if err != nil {
		return Record{}, nil, false
	}
	rec, ok := readRecordBytes(b)
	if !ok {
		return Record{}, b, false
	}
	return rec, b, true
}

func (s *Store) loadLiveRecord(key string) (Record, bool) {
	b, err := os.ReadFile(s.Path(key))
	if err != nil {
		return Record{}, false
	}
	return readRecordBytes(b)
}

func (s *Store) loadRecord(key string) (Record, bool) {
	b, err := os.ReadFile(s.Path(key))
	if err == nil {
		return readRecordBytes(b)
	}
	if !os.IsNotExist(err) {
		return Record{}, false
	}
	b, err = os.ReadFile(s.compactedPath(key))
	if err != nil {
		return Record{}, false
	}
	return readRecordBytes(b)
}

func (s *Store) allRecords() []Record {
	seen := map[string]bool{}
	out := make([]Record, 0)
	addDir := func(dir string) {
		entries, err := os.ReadDir(dir)
		if err != nil {
			return
		}
		for _, e := range entries {
			if e.IsDir() || filepath.Ext(e.Name()) != ".json" {
				continue
			}
			rec, _, ok := readRecordPath(filepath.Join(dir, e.Name()))
			if !ok || seen[rec.Key] {
				continue
			}
			seen[rec.Key] = true
			out = append(out, rec)
		}
	}
	addDir(s.Dir)
	addDir(s.compactedDir())
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out
}

func (s *Store) loadIndexLocked() (map[string]bool, bool) {
	b, err := os.ReadFile(s.IndexPath())
	if err != nil {
		return nil, false
	}
	var idx unresolvedIndex
	if err := json.Unmarshal(b, &idx); err != nil {
		return nil, false
	}
	if idx.Version != indexVersion || idx.Keys == nil {
		return nil, false
	}
	keys := make(map[string]bool, len(idx.Keys))
	for _, k := range idx.Keys {
		if k == "" {
			return nil, false
		}
		keys[k] = true
	}
	return keys, true
}

func (s *Store) writeIndexLocked(keys map[string]bool) error {
	list := make([]string, 0, len(keys))
	for k := range keys {
		list = append(list, k)
	}
	sort.Strings(list)
	b, err := json.Marshal(unresolvedIndex{Version: indexVersion, Keys: list})
	if err != nil {
		return err
	}
	return writeAtomic(s.IndexPath(), b)
}

// rebuildIndexLocked scans authoritative live records and derives the active
// key set. A missing or corrupt index is never authoritative.
//
// The scan is read-only and records are independent, so large journals (for
// example a first start after an upgrade with 1M delivered records) fan out
// across a bounded worker pool; each worker derives a local active-key set
// that is merged deterministically before the index is written. Small
// directories stay on the single-goroutine path.
func (s *Store) rebuildIndexLocked() map[string]bool {
	keys := map[string]bool{}
	entries, err := os.ReadDir(s.Dir)
	if err != nil {
		if os.IsNotExist(err) {
			return keys
		}
		return keys
	}
	n := len(entries)
	if n == 0 {
		if err := s.writeIndexLocked(keys); err != nil {
			_ = os.Remove(s.IndexPath())
		}
		return keys
	}
	workers := runtime.GOMAXPROCS(0)
	if workers > 16 {
		workers = 16
	}
	if workers > n {
		workers = n
	}
	scan := func(dir string, entries []os.DirEntry, next *atomic.Int64) map[string]bool {
		local := map[string]bool{}
		for {
			i := int(next.Add(1) - 1)
			if i >= len(entries) {
				break
			}
			e := entries[i]
			if e.IsDir() || filepath.Ext(e.Name()) != ".json" {
				continue
			}
			rec, _, ok := readRecordPath(filepath.Join(dir, e.Name()))
			if ok && isActiveState(rec.State) {
				local[rec.Key] = true
			}
		}
		return local
	}
	if workers <= 1 {
		var next atomic.Int64
		keys = scan(s.Dir, entries, &next)
	} else {
		var next atomic.Int64
		var wg sync.WaitGroup
		parts := make([]map[string]bool, workers)
		wg.Add(workers)
		for w := range workers {
			go func(w int) {
				defer wg.Done()
				parts[w] = scan(s.Dir, entries, &next)
			}(w)
		}
		wg.Wait()
		for _, part := range parts {
			for k := range part {
				keys[k] = true
			}
		}
	}
	if err := s.writeIndexLocked(keys); err != nil {
		_ = os.Remove(s.IndexPath())
	}
	return keys
}

func (s *Store) addActiveKey(key string) {
	s.indexMu.Lock()
	defer s.indexMu.Unlock()
	keys, ok := s.loadIndexLocked()
	if !ok {
		keys = s.rebuildIndexLocked()
	}
	if keys[key] {
		return
	}
	keys[key] = true
	if err := s.writeIndexLocked(keys); err != nil {
		// The index is derived: invalidate it so the next reader rebuilds
		// from authoritative records instead of trusting a stale set.
		_ = os.Remove(s.IndexPath())
	}
}

func (s *Store) removeActiveKey(key string) {
	s.indexMu.Lock()
	defer s.indexMu.Unlock()
	keys, ok := s.loadIndexLocked()
	if !ok || !keys[key] {
		return
	}
	delete(keys, key)
	if err := s.writeIndexLocked(keys); err != nil {
		_ = os.Remove(s.IndexPath())
	}
}

func (s *Store) saveRecord(rec Record, b []byte) error {
	unlock := s.lockKey(rec.Key)
	defer unlock()

	if err := os.MkdirAll(s.Dir, 0o755); err != nil {
		return err
	}
	if isActiveState(rec.State) {
		// Index the pending/delivering key before the record exists. A crash
		// between the two leaves a harmless stale key that reconciliation
		// drops; the reverse order could lose a pending delivery.
		s.addActiveKey(rec.Key)
		if err := writeAtomic(s.Path(rec.Key), b); err != nil {
			return err
		}
	} else {
		// Persist the terminal record first: only then is it safe to stop
		// treating the key as unresolved.
		if err := writeAtomic(s.Path(rec.Key), b); err != nil {
			return err
		}
		s.removeActiveKey(rec.Key)
	}
	// A live record shadows any compacted tombstone; cleanup can wait.
	_ = os.Remove(s.compactedPath(rec.Key))
	return nil
}

func (s *Store) removeRecord(key string) error {
	unlock := s.lockKey(key)
	defer unlock()
	if err := os.Remove(s.Path(key)); err != nil && !os.IsNotExist(err) {
		return err
	}
	if err := os.Remove(s.compactedPath(key)); err != nil && !os.IsNotExist(err) {
		return err
	}
	s.removeActiveKey(key)
	return nil
}

// Unresolved lists every pending/delivering record using the derived index.
// If the index is missing or corrupt it is rebuilt from the authoritative
// records. Stale index entries (no record, or a terminal record) are pruned so
// the index self-heals after crashes. Work is proportional to indexed pending
// state in the normal case, not total delivery history.
func (s *Store) Unresolved() []Record {
	s.indexMu.Lock()
	keys, ok := s.loadIndexLocked()
	if !ok {
		keys = s.rebuildIndexLocked()
	}
	list := make([]string, 0, len(keys))
	for k := range keys {
		list = append(list, k)
	}
	s.indexMu.Unlock()
	sort.Strings(list)

	out := make([]Record, 0, len(list))
	stale := make([]string, 0)
	for _, key := range list {
		unlock := s.lockKey(key)
		rec, ok := s.loadLiveRecord(key)
		if !ok || !isActiveState(rec.State) {
			stale = append(stale, key)
		} else {
			out = append(out, rec)
		}
		unlock()
	}
	for _, key := range stale {
		unlock := s.lockKey(key)
		if rec, ok := s.loadLiveRecord(key); ok && isActiveState(rec.State) {
			unlock()
			continue
		}
		s.indexMu.Lock()
		cur, valid := s.loadIndexLocked()
		if valid && cur[key] {
			delete(cur, key)
			if err := s.writeIndexLocked(cur); err != nil {
				_ = os.Remove(s.IndexPath())
			}
		}
		s.indexMu.Unlock()
		unlock()
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out
}

// CompactionReport summarizes one terminal-history compaction sweep.
type CompactionReport struct {
	Scanned        int   `json:"scanned"`
	Compacted      int   `json:"compacted"`
	Retained       int   `json:"retained"`
	ReclaimedBytes int64 `json:"reclaimedBytes"`
	TombstoneBytes int64 `json:"tombstoneBytes"`
}

// CompactTerminal compacts delivered/suppressed records whose terminal
// timestamp is strictly before cutoff into minimal acknowledgement tombstones.
// Pending and delivering records are never selected, regardless of age, and
// their unresolved index entries are untouched. The live record is replaced
// only after the compacted tombstone is durable, so a crash mid-compaction
// leaves either the full record or the compact acknowledgement (or both, with
// Load preferring the live record) and a retry is idempotent.
func (s *Store) CompactTerminal(cutoff time.Time) (CompactionReport, error) {
	var rep CompactionReport
	if cutoff.IsZero() {
		return rep, errors.New("terminal compaction requires a retention cutoff")
	}
	entries, err := os.ReadDir(s.Dir)
	if err != nil {
		if os.IsNotExist(err) {
			return rep, nil
		}
		return rep, err
	}
	var errs []error
	for _, e := range entries {
		if e.IsDir() || filepath.Ext(e.Name()) != ".json" || strings.HasSuffix(e.Name(), ".tmp") {
			continue
		}
		key := strings.TrimSuffix(e.Name(), ".json")
		unlock := s.lockKey(key)
		rep.Scanned++
		path := filepath.Join(s.Dir, e.Name())
		rec, raw, ok := readRecordPath(path)
		if !ok || rec.Key != key {
			rep.Retained++
			unlock()
			continue
		}
		if rec.State != StateDelivered && rec.State != StateSuppressed {
			rep.Retained++
			unlock()
			continue
		}
		if recordHasRetryableSubscriber(rec) {
			rep.Retained++
			unlock()
			continue
		}
		ts, ok := recordRetentionTime(rec, path)
		if !ok || !ts.Before(cutoff) {
			rep.Retained++
			unlock()
			continue
		}
		tomb := rec
		tomb.Subscribers = nil
		tb, err := json.Marshal(tomb)
		if err != nil {
			rep.Retained++
			errs = append(errs, fmt.Errorf("compact delivery %s: encode tombstone: %w", key, err))
			unlock()
			continue
		}
		if err := writeAtomic(s.compactedPath(key), tb); err != nil {
			rep.Retained++
			errs = append(errs, fmt.Errorf("compact delivery %s: write tombstone: %w", key, err))
			unlock()
			continue
		}
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			rep.Retained++
			errs = append(errs, fmt.Errorf("compact delivery %s: remove live record: %w", key, err))
			unlock()
			continue
		}
		rep.Compacted++
		if int64(len(raw)) > int64(len(tb)) {
			rep.ReclaimedBytes += int64(len(raw) - len(tb))
		}
		rep.TombstoneBytes += int64(len(tb))
		unlock()
	}
	return rep, errors.Join(errs...)
}

// recordHasRetryableSubscriber keeps a terminal delivery with a pending or
// failed subscriber ledger entry: those entries are still retryable and are
// not safe to compact even when the top-level delivery state is terminal.
func recordHasRetryableSubscriber(rec Record) bool {
	for _, out := range rec.Subscribers {
		switch out.State {
		case SubscriberStatePending, SubscriberStateFailed:
			return true
		}
	}
	return false
}

func recordRetentionTime(rec Record, path string) (time.Time, bool) {
	parse := func(v string) (time.Time, bool) {
		if v == "" {
			return time.Time{}, false
		}
		t, err := time.Parse(time.RFC3339Nano, v)
		if err != nil {
			return time.Time{}, false
		}
		return t, true
	}
	if rec.FinishedAt != "" {
		return parse(rec.FinishedAt)
	}
	if rec.CreatedAt != "" {
		return parse(rec.CreatedAt)
	}
	info, err := os.Stat(path)
	if err != nil {
		return time.Time{}, false
	}
	return info.ModTime(), true
}
