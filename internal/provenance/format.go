package provenance

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"path/filepath"
	"sort"
)

// ErrCorrupt reports an unusable provenance index file (bad header, format
// or version mismatch, torn line, invalid checksum, or malformed payload).
// Every corrupt file is discarded and rebuilt from authoritative records.
var ErrCorrupt = errors.New("provenance index corrupt")

// Header is the first line of the index file.
type Header struct {
	Format                 string `json:"format"`
	Version                int    `json:"version"`
	ProjectionVersion      int    `json:"projectionVersion"`
	ClassifierRulesVersion int    `json:"classifierRulesVersion"`
}

// CurrentHeader returns the header written by this binary.
func CurrentHeader() Header {
	return Header{
		Format:                 Format,
		Version:                Version,
		ProjectionVersion:      ProjectionVersion,
		ClassifierRulesVersion: ClassifierRulesVersion,
	}
}

func (h Header) validate() error {
	if h.Format != Format {
		return fmt.Errorf("%w: unsupported format %q", ErrCorrupt, h.Format)
	}
	if h.Version != Version {
		return fmt.Errorf("%w: unsupported version %d", ErrCorrupt, h.Version)
	}
	if h.ProjectionVersion != ProjectionVersion {
		return fmt.Errorf("%w: unsupported projectionVersion %d", ErrCorrupt, h.ProjectionVersion)
	}
	if h.ClassifierRulesVersion != ClassifierRulesVersion {
		return fmt.Errorf("%w: unsupported classifierRulesVersion %d", ErrCorrupt, h.ClassifierRulesVersion)
	}
	return nil
}

// Op values for log payloads.
const (
	OpPut    = "put"
	OpDelete = "delete"
)

// Payload is one checksummed log operation. Put replaces the full entry for
// Key; delete removes it deterministically.
type Payload struct {
	Op    string `json:"op"`
	Key   string `json:"key"`
	Entry *Entry `json:"entry,omitempty"`
}

// EncodeLine returns one checksummed newline-terminated log line.
func EncodeLine(p Payload) ([]byte, error) {
	if err := validatePayload(p); err != nil {
		return nil, err
	}
	raw, err := json.Marshal(p)
	if err != nil {
		return nil, err
	}
	line := struct {
		CRC     uint32          `json:"crc"`
		Payload json.RawMessage `json:"payload"`
	}{CRC: crc32.ChecksumIEEE(raw), Payload: raw}
	b, err := json.Marshal(line)
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

func validatePayload(p Payload) error {
	repo, commit, err := ParseKey(p.Key)
	if err != nil {
		return err
	}
	switch p.Op {
	case OpPut:
		if p.Entry == nil {
			return fmt.Errorf("%w: put payload missing entry", ErrCorrupt)
		}
		if p.Entry.Repo != repo || p.Entry.Commit != commit {
			return fmt.Errorf("%w: entry identity (%s/%s) does not match key %s", ErrCorrupt, p.Entry.Repo, p.Entry.Commit, p.Key)
		}
		return p.Entry.Validate()
	case OpDelete:
		if p.Entry != nil {
			return fmt.Errorf("%w: delete payload must not carry an entry", ErrCorrupt)
		}
		return nil
	default:
		return fmt.Errorf("%w: unsupported op %q", ErrCorrupt, p.Op)
	}
}

// DecodeLine parses and verifies one log line (with or without trailing
// newline). Blank lines return (Payload{}, false, nil).
func DecodeLine(raw []byte) (Payload, bool, error) {
	trimmed := trimLine(raw)
	if len(trimmed) == 0 {
		return Payload{}, false, nil
	}
	var env struct {
		CRC     *uint32         `json:"crc"`
		Payload json.RawMessage `json:"payload"`
	}
	if err := json.Unmarshal(trimmed, &env); err != nil {
		return Payload{}, false, fmt.Errorf("%w: line: %v", ErrCorrupt, err)
	}
	if env.CRC == nil {
		return Payload{}, false, fmt.Errorf("%w: line missing crc", ErrCorrupt)
	}
	if len(env.Payload) == 0 || string(env.Payload) == "null" {
		return Payload{}, false, fmt.Errorf("%w: line missing payload", ErrCorrupt)
	}
	if crc32.ChecksumIEEE(env.Payload) != *env.CRC {
		return Payload{}, false, fmt.Errorf("%w: line checksum mismatch", ErrCorrupt)
	}
	var p Payload
	if err := json.Unmarshal(env.Payload, &p); err != nil {
		return Payload{}, false, fmt.Errorf("%w: payload: %v", ErrCorrupt, err)
	}
	if err := validatePayload(p); err != nil {
		return Payload{}, false, err
	}
	return p, true, nil
}

func trimLine(raw []byte) []byte {
	for len(raw) > 0 && (raw[len(raw)-1] == '\n' || raw[len(raw)-1] == '\r') {
		raw = raw[:len(raw)-1]
	}
	return raw
}

// DecodeFile reads and validates one provenance index file, applying put and
// delete operations in file order (last put wins). Any malformed header,
// torn trailing line, checksum failure, or invalid entry rejects the whole
// file: partial trust is never allowed.
func DecodeFile(path string) (map[string]Entry, error) {
	entries, _, err := DecodeFileWithCount(path)
	return entries, err
}

// DecodeFileWithCount is DecodeFile plus the number of physical lines in
// the file (including the header and blank lines), used to bound log growth.
func DecodeFileWithCount(path string) (map[string]Entry, int, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, 0, err
	}
	defer f.Close()
	return decodeStream(f)
}

// Decode reads a provenance index stream. It applies the same integrity
// rules as DecodeFile.
func Decode(r io.Reader) (map[string]Entry, error) {
	entries, _, err := decodeStream(r)
	return entries, err
}

func decodeStream(r io.Reader) (map[string]Entry, int, error) {
	rd := bufio.NewReaderSize(r, 64*1024)
	first, err := rd.ReadBytes('\n')
	if err != nil {
		if errors.Is(err, io.EOF) {
			return nil, 0, fmt.Errorf("%w: missing header", ErrCorrupt)
		}
		return nil, 0, fmt.Errorf("%w: header: %v", ErrCorrupt, err)
	}
	var hdr Header
	if err := json.Unmarshal(trimLine(first), &hdr); err != nil {
		return nil, 0, fmt.Errorf("%w: header: %v", ErrCorrupt, err)
	}
	if err := hdr.validate(); err != nil {
		return nil, 0, err
	}
	entries := map[string]Entry{}
	lineCount := 1
	for {
		raw, rerr := rd.ReadBytes('\n')
		if errors.Is(rerr, io.EOF) {
			if len(raw) > 0 {
				return nil, 0, fmt.Errorf("%w: torn trailing line", ErrCorrupt)
			}
			break
		}
		if rerr != nil {
			return nil, 0, fmt.Errorf("%w: read: %v", ErrCorrupt, rerr)
		}
		lineCount++
		p, ok, perr := DecodeLine(raw)
		if perr != nil {
			return nil, 0, perr
		}
		if !ok {
			continue
		}
		switch p.Op {
		case OpPut:
			entries[p.Key] = *p.Entry
		case OpDelete:
			delete(entries, p.Key)
		}
	}
	return entries, lineCount, nil
}

// SortEntries returns entries in deterministic (repo, commit) key order.
func SortEntries(entries []Entry) []Entry {
	out := append([]Entry(nil), entries...)
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Repo != out[j].Repo {
			return out[i].Repo < out[j].Repo
		}
		return out[i].Commit < out[j].Commit
	})
	return out
}

// WriteSnapshot deterministically writes a complete index file containing
// one put line per entry in sorted key order, fsyncs it, and atomically
// renames it over path. fault, when non-nil, is a crash-injection seam at
// the named boundaries ("after-temp-write", "before-rename", "after-rename").
func WriteSnapshot(path string, entries []Entry, fault func(string) error) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	sorted := SortEntries(entries)
	seen := map[string]bool{}
	for i := range sorted {
		e := &sorted[i]
		if err := e.Validate(); err != nil {
			return fmt.Errorf("write provenance index %s: %w", path, err)
		}
		key := Key(e.Repo, e.Commit)
		if seen[key] {
			return fmt.Errorf("write provenance index %s: duplicate key %s", path, key)
		}
		seen[key] = true
	}
	tmp, err := os.CreateTemp(dir, ".provenance-*.tmp")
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
	hdr, err := json.Marshal(CurrentHeader())
	if err != nil {
		return err
	}
	if _, err := w.Write(append(hdr, '\n')); err != nil {
		return err
	}
	for i := range sorted {
		line, err := EncodeLine(Payload{Op: OpPut, Key: Key(sorted[i].Repo, sorted[i].Commit), Entry: &sorted[i]})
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
	if err := tmp.Sync(); err != nil {
		return err
	}
	if err := tmp.Chmod(0o644); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if fault != nil {
		if err := fault("after-temp-write"); err != nil {
			return err
		}
		if err := fault("before-rename"); err != nil {
			return err
		}
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	ok = true
	syncDir(dir)
	if fault != nil {
		if err := fault("after-rename"); err != nil {
			return err
		}
	}
	return nil
}

func syncDir(dir string) {
	if f, err := os.Open(dir); err == nil {
		_ = f.Sync()
		_ = f.Close()
	}
}
