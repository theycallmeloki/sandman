package events

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	formatVersion = 1
	metaFileName  = "meta.json"
	dedupeFile    = "index.json"
	segmentsDir   = "segments"
	dedupeDir     = "dedupe"
)

// directoryLocks serializes all *Log handles for one state root inside this
// process so a direct caller and a daemon sharing a directory never
// interleave segment appends.
var directoryLocks sync.Map // map[string]*sync.Mutex

func lockFor(dir string) *sync.Mutex {
	abs, err := filepath.Abs(dir)
	if err != nil {
		abs = dir
	}
	v, _ := directoryLocks.LoadOrStore(abs, &sync.Mutex{})
	return v.(*sync.Mutex)
}

// Meta is the durable event log identity and head record.
type Meta struct {
	SchemaVersion int    `json:"schemaVersion"`
	LogID         string `json:"logId"`
	Epoch         int64  `json:"epoch"`
	FormatVersion int    `json:"formatVersion"`
	HeadSeq       int64  `json:"headSeq"`
}

type dedupeEntry struct {
	IdempotencyKey string `json:"idempotencyKey"`
	Type           string `json:"type"`
	SubjectHash    string `json:"subjectHash"`
}

type dedupeFileData struct {
	SchemaVersion int                    `json:"schemaVersion"`
	Entries       map[string]dedupeEntry `json:"entries"`
}

// Log is a durable append-only event log rooted at <state>/events.
type Log struct {
	mu          *sync.Mutex
	dir         string
	meta        Meta
	segmentPath string
	events      []Envelope
	byID        map[string]Envelope
	dedupe      map[string]dedupeEntry
	segmentSize int64
	now         func() time.Time
}

// Open opens or initializes the event log at dir. A torn tail in the active
// segment is truncated to the last complete record; corrupt complete records
// are reported as ErrCorruptLog.
func Open(dir string) (*Log, error) {
	if strings.TrimSpace(dir) == "" {
		return nil, fmt.Errorf("events: empty log directory")
	}
	l := &Log{
		mu:          lockFor(dir),
		dir:         dir,
		segmentPath: filepath.Join(dir, segmentsDir, fmt.Sprintf("%016d.jsonl", 1)),
		byID:        map[string]Envelope{},
		dedupe:      map[string]dedupeEntry{},
		now:         func() time.Time { return time.Now().UTC() },
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := l.initLocked(); err != nil {
		return nil, err
	}
	return l, nil
}

// Dir returns the log's root directory.
func (l *Log) Dir() string { return l.dir }

// Meta returns a copy of the log metadata after refreshing from durable state.
func (l *Log) Meta() (Meta, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := l.reloadLocked(); err != nil {
		return Meta{}, err
	}
	return l.meta, nil
}

// HeadSeq returns the highest assigned sequence in the log.
func (l *Log) HeadSeq() int64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	_ = l.reloadLocked()
	return l.meta.HeadSeq
}

// Events returns a copy of all events ordered by ascending seq.
func (l *Log) Events() []Envelope {
	_, all, _ := l.Snapshot()
	return all
}

// Snapshot reads metadata and retained events from the same log revision.
func (l *Log) Snapshot() (Meta, []Envelope, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := l.reloadLocked(); err != nil {
		return Meta{}, nil, err
	}
	out := make([]Envelope, len(l.events))
	copy(out, l.events)
	return l.meta, out, nil
}

// HasID reports whether an event with the exact deterministic ID exists.
func (l *Log) HasID(id string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := l.reloadLocked(); err != nil {
		return false
	}
	_, ok := l.byID[id]
	return ok
}

// ComputeID derives the deterministic event ID from the transition identity:
// evt- + first 32 lowercase hex of
// sha256("sandman-event" NUL type NUL typeVersion NUL canonical(subject) NUL key).
func ComputeID(typeName string, typeVersion int, subject Subject, idempotencyKey string) string {
	if typeVersion == 0 {
		typeVersion = 1
	}
	subj, _ := json.Marshal(subject)
	h := sha256.New()
	h.Write([]byte("sandman-event"))
	h.Write([]byte{0})
	h.Write([]byte(typeName))
	h.Write([]byte{0})
	h.Write([]byte(strconv.Itoa(typeVersion)))
	h.Write([]byte{0})
	h.Write(subj)
	h.Write([]byte{0})
	h.Write([]byte(idempotencyKey))
	sum := h.Sum(nil)
	return "evt-" + hex.EncodeToString(sum[:16])
}

// Append appends one event, returning the existing event when the same
// transition identity was already recorded. The returned event is durable
// (fsynced) before Append returns.
func (l *Log) Append(em Emission, secrets []string) (Envelope, error) {
	if strings.TrimSpace(em.IdempotencyKey) == "" {
		return Envelope{}, fmt.Errorf("%w: idempotency key is required", ErrInvalidEvent)
	}
	if em.TypeVersion == 0 {
		em.TypeVersion = 1
	}
	if em.TypeVersion < 0 {
		return Envelope{}, fmt.Errorf("%w: typeVersion %d", ErrInvalidEvent, em.TypeVersion)
	}
	if !registered[em.Type] {
		return Envelope{}, fmt.Errorf("%w: %q", ErrUnknownType, em.Type)
	}
	if em.Subject.Kind == "" || em.Subject.ID == "" {
		return Envelope{}, fmt.Errorf("%w: subject kind and id are required", ErrInvalidEvent)
	}
	if em.Data == nil {
		return Envelope{}, fmt.Errorf("%w: data is required", ErrInvalidEvent)
	}
	id := ComputeID(em.Type, em.TypeVersion, em.Subject, em.IdempotencyKey)
	subjHash := subjectDigest(em.Subject)

	l.mu.Lock()
	defer l.mu.Unlock()
	if err := l.reloadLocked(); err != nil {
		return Envelope{}, err
	}
	if existing, ok := l.byID[id]; ok {
		if d, ok := l.dedupe[id]; ok && d.IdempotencyKey != "" {
			if d.IdempotencyKey != em.IdempotencyKey || d.Type != em.Type || d.SubjectHash != subjHash {
				return Envelope{}, fmt.Errorf("%w: %s", ErrIDCollision, id)
			}
		}
		return cloneEnvelope(existing), nil
	}

	nowAt := l.now().UTC()
	occurred := em.OccurredAt
	if occurred.IsZero() {
		occurred = nowAt
	}
	recorded := em.RecordedAt
	if recorded.IsZero() {
		recorded = nowAt
	}
	env := Envelope{
		SchemaVersion: SchemaVersion,
		ID:            id,
		Seq:           l.meta.HeadSeq + 1,
		Type:          em.Type,
		TypeVersion:   em.TypeVersion,
		OccurredAt:    occurred.UTC().Format(time.RFC3339Nano),
		RecordedAt:    recorded.UTC().Format(time.RFC3339Nano),
		Workspace:     em.Workspace,
		Environment:   em.Environment,
		Subject:       em.Subject,
		Actor:         em.Actor,
		CorrelationID: em.CorrelationID,
		CausationID:   em.CausationID,
		Data:          em.Data,
		Links:         em.Links,
	}
	env = redactEnvelope(env, secrets)
	if err := ValidateEnvelope(env); err != nil {
		return Envelope{}, err
	}
	line, err := json.Marshal(env)
	if err != nil {
		return Envelope{}, fmt.Errorf("%w: marshal: %v", ErrInvalidEvent, err)
	}
	if len(line) > MaxPayloadBytes {
		return Envelope{}, fmt.Errorf("%w: %d bytes", ErrPayloadLarge, len(line))
	}
	if err := l.ensureLayoutLocked(); err != nil {
		return Envelope{}, err
	}
	prevSize := l.segmentSize
	if err := appendLineDurable(l.segmentPath, append(line, '\n'), prevSize); err != nil {
		return Envelope{}, err
	}
	if info, statErr := os.Stat(l.segmentPath); statErr == nil {
		l.segmentSize = info.Size()
	} else {
		l.segmentSize = prevSize + int64(len(line)+1)
	}
	l.meta.HeadSeq = env.Seq
	l.events = append(l.events, env)
	l.byID[env.ID] = env
	l.dedupe[env.ID] = dedupeEntry{
		IdempotencyKey: em.IdempotencyKey,
		Type:           env.Type,
		SubjectHash:    subjHash,
	}
	if err := l.writeMetaLocked(); err != nil {
		return cloneEnvelope(env), err
	}
	_ = l.writeDedupeLocked()
	return cloneEnvelope(env), nil
}

func (l *Log) initLocked() error {
	if err := l.ensureLayoutLocked(); err != nil {
		return err
	}
	metaExists := false
	if raw, err := os.ReadFile(filepath.Join(l.dir, metaFileName)); err == nil {
		var meta Meta
		if jerr := json.Unmarshal(raw, &meta); jerr != nil {
			return fmt.Errorf("%w: meta.json: %v", ErrCorruptLog, jerr)
		}
		if meta.SchemaVersion > SchemaVersion || meta.FormatVersion > formatVersion {
			return fmt.Errorf("%w: unsupported event log meta version", ErrCorruptLog)
		}
		if meta.LogID == "" || meta.Epoch < 1 {
			return fmt.Errorf("%w: meta.json missing log identity", ErrCorruptLog)
		}
		l.meta = meta
		metaExists = true
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("events: read meta: %w", err)
	}
	if !metaExists {
		l.meta = Meta{
			SchemaVersion: SchemaVersion,
			LogID:         newLogID(),
			Epoch:         1,
			FormatVersion: formatVersion,
		}
	}
	if err := l.loadEventsLocked(); err != nil {
		return err
	}
	if err := l.loadDedupeLocked(); err != nil {
		return err
	}
	if l.meta.SchemaVersion == 0 {
		l.meta.SchemaVersion = SchemaVersion
	}
	if l.meta.Epoch < 1 {
		l.meta.Epoch = 1
	}
	if l.meta.FormatVersion == 0 {
		l.meta.FormatVersion = formatVersion
	}
	if !metaExists {
		if err := l.writeMetaLocked(); err != nil {
			return err
		}
	} else if l.meta.HeadSeq != l.derivedHeadSeq() {
		l.meta.HeadSeq = l.derivedHeadSeq()
		if err := l.writeMetaLocked(); err != nil {
			return err
		}
	}
	return nil
}

func (l *Log) ensureLayoutLocked() error {
	for _, dir := range []string{l.dir, filepath.Join(l.dir, segmentsDir), filepath.Join(l.dir, dedupeDir)} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return fmt.Errorf("events: create %s: %w", dir, err)
		}
		_ = os.Chmod(dir, 0o700)
	}
	return nil
}

// reloadLocked refreshes in-memory state when another *Log handle for the
// same directory appended since the last read.
func (l *Log) reloadLocked() error {
	if l.segmentPath == "" {
		l.segmentPath = filepath.Join(l.dir, segmentsDir, fmt.Sprintf("%016d.jsonl", 1))
	}
	info, err := os.Stat(l.segmentPath)
	if err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("events: stat segment: %w", err)
	}
	current := int64(0)
	if err == nil {
		current = info.Size()
	}
	if current == l.segmentSize && len(l.byID) > 0 || current == 0 {
		return nil
	}
	if current == l.segmentSize && len(l.events) == 0 && current == 0 {
		return nil
	}
	l.events = nil
	l.byID = map[string]Envelope{}
	if err := l.loadEventsLocked(); err != nil {
		return err
	}
	dedupe := map[string]dedupeEntry{}
	if err := l.loadDedupeIntoLocked(dedupe); err == nil {
		for id, entry := range l.dedupe {
			if _, ok := dedupe[id]; !ok {
				dedupe[id] = entry
			}
		}
		l.dedupe = dedupe
	}
	if meta, merr := readMeta(filepath.Join(l.dir, metaFileName)); merr == nil && meta.LogID != "" {
		l.meta = meta
	}
	if l.derivedHeadSeq() > l.meta.HeadSeq {
		l.meta.HeadSeq = l.derivedHeadSeq()
	}
	return nil
}

func (l *Log) loadEventsLocked() error {
	segDir := filepath.Join(l.dir, segmentsDir)
	entries, err := os.ReadDir(segDir)
	if err != nil {
		if os.IsNotExist(err) {
			l.segmentSize = 0
			return nil
		}
		return fmt.Errorf("events: read segments: %w", err)
	}
	var names []string
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".jsonl") {
			continue
		}
		names = append(names, e.Name())
	}
	sort.Strings(names)
	l.events = nil
	l.byID = map[string]Envelope{}
	l.segmentSize = 0
	for _, name := range names {
		path := filepath.Join(segDir, name)
		if err := l.loadSegmentLocked(path, name == names[len(names)-1]); err != nil {
			return err
		}
	}
	// Keep the single active segment path as the canonical append target.
	l.segmentPath = filepath.Join(segDir, fmt.Sprintf("%016d.jsonl", 1))
	return nil
}

func (l *Log) loadSegmentLocked(path string, active bool) error {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("events: read segment: %w", err)
	}
	start := 0
	for start < len(data) {
		rel := bytes.IndexByte(data[start:], '\n')
		if rel < 0 {
			// A record without a terminating newline was not durably
			// committed. Truncate only on the active segment.
			if !active {
				return fmt.Errorf("%w: %s has unterminated record", ErrCorruptLog, filepath.Base(path))
			}
			if err := truncateAndSync(path, int64(start)); err != nil {
				return fmt.Errorf("events: truncate torn tail: %w", err)
			}
			data = data[:start]
			break
		}
		line := bytes.TrimSpace(data[start : start+rel])
		if len(line) == 0 {
			start += rel + 1
			continue
		}
		var env Envelope
		if err := json.Unmarshal(line, &env); err != nil {
			if active && start+rel+1 == len(data) {
				if terr := truncateAndSync(path, int64(start)); terr != nil {
					return fmt.Errorf("events: truncate torn tail: %w", terr)
				}
				data = data[:start]
				break
			}
			return fmt.Errorf("%w: %s: invalid JSON record: %v", ErrCorruptLog, filepath.Base(path), err)
		}
		if err := ValidateEnvelope(env); err != nil {
			return fmt.Errorf("%w: %s: %v", ErrCorruptLog, filepath.Base(path), err)
		}
		l.events = append(l.events, env)
		l.byID[env.ID] = env
		start += rel + 1
	}
	if len(data) > 0 || filepath.Base(path) == fmt.Sprintf("%016d.jsonl", 1) {
		if info, statErr := os.Stat(path); statErr == nil {
			if info.Size() > int64(len(data)) {
				// Data was truncated above; stat reflects the truncated size.
				l.segmentSize = info.Size()
			} else {
				l.segmentSize = info.Size()
			}
		} else if os.IsNotExist(statErr) {
			l.segmentSize = 0
		}
	}
	sort.Slice(l.events, func(i, j int) bool { return l.events[i].Seq < l.events[j].Seq })
	return nil
}

func (l *Log) derivedHeadSeq() int64 {
	var max int64
	for _, e := range l.events {
		if e.Seq > max {
			max = e.Seq
		}
	}
	return max
}

func (l *Log) loadDedupeLocked() error {
	dedupe := map[string]dedupeEntry{}
	if err := l.loadDedupeIntoLocked(dedupe); err != nil {
		// The dedupe index is derived and rebuildable; a missing or corrupt
		// index never loses events.
		l.dedupe = dedupe
		return nil
	}
	for id := range l.byID {
		if _, ok := dedupe[id]; !ok {
			dedupe[id] = dedupeEntry{Type: l.byID[id].Type}
		}
	}
	l.dedupe = dedupe
	return nil
}

func (l *Log) loadDedupeIntoLocked(dst map[string]dedupeEntry) error {
	raw, err := os.ReadFile(filepath.Join(l.dir, dedupeDir, dedupeFile))
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	var data dedupeFileData
	if err := json.Unmarshal(raw, &data); err != nil {
		return err
	}
	if data.SchemaVersion > SchemaVersion {
		return fmt.Errorf("unsupported dedupe schema version %d", data.SchemaVersion)
	}
	for id, entry := range data.Entries {
		dst[id] = entry
	}
	return nil
}

func (l *Log) writeMetaLocked() error {
	l.meta.SchemaVersion = SchemaVersion
	l.meta.FormatVersion = formatVersion
	if l.meta.LogID == "" {
		l.meta.LogID = newLogID()
	}
	if l.meta.Epoch < 1 {
		l.meta.Epoch = 1
	}
	l.meta.HeadSeq = l.derivedHeadSeq()
	b, err := json.MarshalIndent(l.meta, "", "  ")
	if err != nil {
		return fmt.Errorf("events: marshal meta: %w", err)
	}
	b = append(b, '\n')
	if err := atomicWriteFile(filepath.Join(l.dir, metaFileName), b, 0o600); err != nil {
		return fmt.Errorf("events: persist meta: %w", err)
	}
	return nil
}

func (l *Log) writeDedupeLocked() error {
	data := dedupeFileData{SchemaVersion: SchemaVersion, Entries: l.dedupe}
	b, err := json.Marshal(data)
	if err != nil {
		return err
	}
	b = append(b, '\n')
	return atomicWriteFile(filepath.Join(l.dir, dedupeDir, dedupeFile), b, 0o600)
}

func readMeta(path string) (Meta, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return Meta{}, err
	}
	var meta Meta
	if err := json.Unmarshal(raw, &meta); err != nil {
		return Meta{}, err
	}
	return meta, nil
}

func subjectDigest(s Subject) string {
	b, _ := json.Marshal(s)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:16])
}

func cloneEnvelope(e Envelope) Envelope {
	out := e
	if e.Actor != nil {
		a := *e.Actor
		out.Actor = &a
	}
	if e.Links != nil {
		out.Links = append([]Link(nil), e.Links...)
	}
	if e.Data != nil {
		out.Data = cloneMap(e.Data)
	}
	return out
}

func cloneMap(in map[string]any) map[string]any {
	out := make(map[string]any, len(in))
	for k, v := range in {
		out[k] = cloneValue(v)
	}
	return out
}

func cloneValue(v any) any {
	switch x := v.(type) {
	case map[string]any:
		return cloneMap(x)
	case map[string]string:
		out := make(map[string]any, len(x))
		for k, val := range x {
			out[k] = val
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, item := range x {
			out[i] = cloneValue(item)
		}
		return out
	case []string:
		return append([]string(nil), x...)
	default:
		return v
	}
}

func appendLineDurable(path string, line []byte, prevSize int64) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return fmt.Errorf("events: open segment: %w", err)
	}
	_ = f.Chmod(0o600)
	written, werr := f.Write(line)
	if werr != nil || written != len(line) {
		_ = f.Truncate(prevSize)
		_ = f.Sync()
		_ = f.Close()
		if werr == nil {
			werr = io.ErrShortWrite
		}
		return fmt.Errorf("events: append segment: %w", werr)
	}
	if serr := f.Sync(); serr != nil {
		_ = f.Truncate(prevSize)
		_ = f.Sync()
		_ = f.Close()
		return fmt.Errorf("events: fsync segment: %w", serr)
	}
	if cerr := f.Close(); cerr != nil {
		return fmt.Errorf("events: close segment: %w", cerr)
	}
	return nil
}

func atomicWriteFile(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".tmp-event-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}

func truncateAndSync(path string, size int64) error {
	f, err := os.OpenFile(path, os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := f.Truncate(size); err != nil {
		return err
	}
	return f.Sync()
}

func newLogID() string {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return "log-" + strconv.FormatInt(time.Now().UnixNano(), 16)
	}
	return "log-" + hex.EncodeToString(b)
}

func parseTime(s string) (time.Time, error) {
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return time.Time{}, errors.New("invalid RFC3339 timestamp")
	}
	return t, nil
}
