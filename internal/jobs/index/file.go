package index

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"log"
	"os"
	"path/filepath"
	"sort"
	"time"

	"sandman/client"
)

const (
	fileFormat  = "sandman.job.index"
	fileVersion = 1
)

// header is the first line of the index file.
type header struct {
	Format  string `json:"format"`
	Version int    `json:"version"`
}

// payload is the checksummed unit of an index log line. A put
// carries the complete lightweight listing projection; a delete is a
// tombstone so a deleted job can never remain visible after a reload.
type payload struct {
	ID     string      `json:"id,omitempty"`
	Delete bool        `json:"delete,omitempty"`
	Job    *client.Job `json:"job,omitempty"`
}

type fileSig struct {
	valid bool
	size  int64
	mod   int64
}

func indexSig(path string) fileSig {
	st, err := os.Stat(path)
	if err != nil {
		return fileSig{}
	}
	return fileSig{valid: true, size: st.Size(), mod: st.ModTime().UnixNano()}
}

// Ensure loads the durable index or rebuilds it from the
// authoritative job records when missing or corrupt.
func (idx *Index) Ensure() error { return idx.load(true, time.Time{}) }

// EnsureWithin is Ensure with a caller time budget for a missing/corrupt
// index rebuild. A cached in-memory index still satisfies the call
// immediately; a rebuild stops with ErrDeadlineExceeded when the budget is
// exhausted instead of blocking an operator request on unbounded history.
func (idx *Index) EnsureWithin(deadline time.Time) error {
	return idx.load(true, deadline)
}

// LoadReadOnly never scans history or repairs the file. Promotion planning
// and provenance checks must not cause durable state changes.
func (idx *Index) LoadReadOnly() error { return idx.load(false, time.Time{}) }

// LoadReadOnlyWithin is LoadReadOnly bounded by a caller deadline.
func (idx *Index) LoadReadOnlyWithin(deadline time.Time) error {
	return idx.load(false, deadline)
}

func (idx *Index) load(rebuild bool, deadline time.Time) error {
	path := idx.path
	sig := indexSig(path)
	if err := idx.mu.RLockWithin(deadline); err != nil {
		return err
	}
	if idx.loaded && idx.sig == sig {
		idx.mu.RUnlock()
		return nil
	}
	idx.mu.RUnlock()

	if err := idx.mu.LockWithin(deadline); err != nil {
		return err
	}
	defer idx.mu.Unlock()
	// Re-check after taking the write lock: another query may have loaded
	// or rebuilt while this one waited.
	sig = indexSig(path)
	if idx.loaded && idx.sig == sig {
		return nil
	}
	if sig.valid || !rebuild {
		entries, err := loadFile(path, deadline)
		if err == nil {
			idx.replace(entries)
			idx.loaded = true
			idx.sig = sig
			return nil
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return ErrDeadlineExceeded
		}
		if !rebuild {
			return err
		}
		log.Printf("sandman: job index %s unusable (%v); rebuilding from job records", path, err)
	}
	if expiredDeadline(deadline) {
		return ErrDeadlineExceeded
	}
	var entries map[string]client.Job
	var err error
	if !deadline.IsZero() && idx.src.ScanWithin != nil {
		entries, err = idx.src.ScanWithin(deadline)
	} else {
		entries, err = idx.src.Scan()
	}
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrDeadlineExceeded) {
			return ErrDeadlineExceeded
		}
		return err
	}
	idx.replace(entries)
	idx.loaded = true
	if werr := WriteFile(path, entries); werr != nil {
		// The index is derived state: a failed rewrite must not fail the
		// query or lose authoritative records. Invalidate so the next
		// query retries the rebuild rather than trusting a half-written
		// file.
		log.Printf("sandman: write job index %s: %v", path, werr)
		_ = os.Remove(path)
		idx.loaded = false
		idx.sig = fileSig{}
		return nil
	}
	idx.sig = indexSig(path)
	return nil
}

func LoadFile(path string) (map[string]client.Job, error) {
	return loadFile(path, time.Time{})
}

func loadFile(path string, deadline time.Time) (map[string]client.Job, error) {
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
	var hdr header
	if err := json.Unmarshal(line, &hdr); err != nil || hdr.Format != fileFormat || hdr.Version != fileVersion {
		return nil, fmt.Errorf("invalid header")
	}
	entries := map[string]client.Job{}
	lines := 0
	for {
		lines++
		if lines%256 == 0 && expiredDeadline(deadline) {
			return nil, context.DeadlineExceeded
		}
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

func parseJobIndexLine(raw []byte) (payload, error) {
	var line struct {
		CRC     uint32          `json:"crc"`
		Payload json.RawMessage `json:"payload"`
	}
	if err := json.Unmarshal(raw, &line); err != nil {
		return payload{}, fmt.Errorf("index line: %w", err)
	}
	if len(line.Payload) == 0 {
		return payload{}, fmt.Errorf("index line missing payload")
	}
	if crc32.ChecksumIEEE(line.Payload) != line.CRC {
		return payload{}, fmt.Errorf("index line checksum mismatch")
	}
	var p payload
	if err := json.Unmarshal(line.Payload, &p); err != nil {
		return payload{}, fmt.Errorf("index payload: %w", err)
	}
	return p, nil
}

func encodeJobIndexLine(p payload) ([]byte, error) {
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

func WriteFile(path string, entries map[string]client.Job) error {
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
	hdr, _ := json.Marshal(header{Format: fileFormat, Version: fileVersion})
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
		line, err := encodeJobIndexLine(payload{ID: id, Job: &j})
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

func (idx *Index) appendLocked(p payload) {
	path := idx.path
	// Keep the projection and durable log in the same mutation order.
	line, err := encodeJobIndexLine(p)
	if err == nil {
		var f *os.File
		f, err = os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0o644)
		if err == nil {
			_, err = f.Write(line)
			if closeErr := f.Close(); err == nil {
				err = closeErr
			}
		}
	}
	if err != nil {
		_ = os.Remove(path)
		idx.loaded = false
		idx.sig = fileSig{}
		return
	}
	idx.sig = indexSig(path)
}
