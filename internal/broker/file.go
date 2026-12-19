package broker

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"
)

// FileBroker is a single-daemon durable file-backed broker spike. It is an
// implementation of the optional adapter contract, not a replacement for an
// external broker: it offers durable append on publish, bounded batches,
// partition filtering, leased at-least-once delivery, durable group cursors,
// and dead-letter records. Multi-daemon replication is out of scope.
type FileBroker struct {
	mu        sync.Mutex
	dir       string
	opts      Options
	file      *os.File
	messages  []Message
	byID      map[string]int64 // message ID -> offset
	consumers map[string]*fileConsumer
	closed    bool
	now       func() time.Time
}

type fileEnvelope struct {
	CRC      uint32  `json:"crc"`
	Offset   int64   `json:"offset"`
	Accepted string  `json:"acceptedAt"`
	Message  Message `json:"message"`
}

type cursorFile struct {
	SchemaVersion int    `json:"schemaVersion"`
	Group         string `json:"group"`
	Committed     int64  `json:"committed"`
}

type deadLetterRecord struct {
	SchemaVersion int     `json:"schemaVersion"`
	Group         string  `json:"group"`
	Reason        string  `json:"reason"`
	Attempt       int     `json:"attempt"`
	DeadAt        string  `json:"deadAt"`
	Message       Message `json:"message"`
	Offset        int64   `json:"offset"`
}

// OpenFile opens or creates a durable file broker rooted at dir. A torn
// trailing record (crash during append) is truncated back to the last
// complete checksummed record; corruption of a complete record fails with
// ErrCorruptLog.
func OpenFile(dir string, opts Options) (*FileBroker, error) {
	opts, err := opts.Normalize()
	if err != nil {
		return nil, err
	}
	if dir == "" {
		return nil, fmt.Errorf("%w: directory is required", ErrInvalidMessage)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("broker: create directory: %w", err)
	}
	path := filepath.Join(dir, "log.jsonl")
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		return nil, fmt.Errorf("broker: open log: %w", err)
	}
	b := &FileBroker{
		dir:       dir,
		opts:      opts,
		file:      f,
		byID:      map[string]int64{},
		consumers: map[string]*fileConsumer{},
		now:       time.Now,
	}
	if err := b.loadLog(); err != nil {
		_ = f.Close()
		return nil, err
	}
	return b, nil
}

func (b *FileBroker) loadLog() error {
	data, err := os.ReadFile(filepath.Join(b.dir, "log.jsonl"))
	if err != nil {
		return fmt.Errorf("broker: read log: %w", err)
	}
	var validEnd int64
	remaining := data
	lineNo := 0
	for len(remaining) > 0 {
		idx := bytes.IndexByte(remaining, '\n')
		if idx < 0 {
			// Torn trailing record from a crash during append: discard it
			// and truncate to the last complete newline-terminated record.
			break
		}
		lineNo++
		line := remaining[:idx]
		lineLen := int64(idx + 1)
		if trimmed := bytes.TrimSpace(line); len(trimmed) > 0 {
			var env fileEnvelope
			if err := json.Unmarshal(trimmed, &env); err != nil {
				return fmt.Errorf("%w: line %d: %v", ErrCorruptLog, lineNo, err)
			}
			payload, err := json.Marshal(env.Message)
			if err != nil || crc32.ChecksumIEEE(payload) != env.CRC {
				return fmt.Errorf("%w: line %d: checksum mismatch", ErrCorruptLog, lineNo)
			}
			if err := ValidateMessage(env.Message, b.opts); err != nil {
				return fmt.Errorf("%w: line %d: %v", ErrCorruptLog, lineNo, err)
			}
			wantOffset := int64(len(b.messages) + 1)
			if env.Offset != wantOffset {
				return fmt.Errorf("%w: line %d: offset %d, want %d", ErrCorruptLog, lineNo, env.Offset, wantOffset)
			}
			if _, dup := b.byID[env.Message.ID]; dup {
				return fmt.Errorf("%w: line %d: duplicate message id %q", ErrCorruptLog, lineNo, env.Message.ID)
			}
			b.messages = append(b.messages, env.Message)
			b.byID[env.Message.ID] = wantOffset
		}
		validEnd += lineLen
		remaining = remaining[lineLen:]
	}
	size := int64(len(data))
	if validEnd < size {
		if err := b.file.Truncate(validEnd); err != nil {
			return fmt.Errorf("broker: truncate torn tail: %w", err)
		}
	}
	if _, err := b.file.Seek(validEnd, io.SeekStart); err != nil {
		return fmt.Errorf("broker: seek log end: %w", err)
	}
	return nil
}

// Close flushes and closes the broker. Active consumers are closed.
func (b *FileBroker) Close() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return nil
	}
	for _, c := range b.consumers {
		c.closed = true
	}
	b.consumers = map[string]*fileConsumer{}
	b.closed = true
	if err := b.file.Sync(); err != nil {
		_ = b.file.Close()
		return fmt.Errorf("broker: sync log: %w", err)
	}
	return b.file.Close()
}

// Publish appends a batch durably (one fsync) and returns receipts in input
// order. Duplicate IDs with identical content are idempotent and return the
// existing offset with Deduplicated=true; conflicting content fails before
// any message in the batch is appended.
func (b *FileBroker) Publish(ctx context.Context, messages []Message) ([]Receipt, error) {
	if ctx != nil {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		default:
		}
	}
	if len(messages) == 0 {
		return []Receipt{}, nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return nil, errors.New("broker: closed")
	}
	if len(messages) > b.opts.MaxBatchMessages {
		return nil, fmt.Errorf("%w: %d messages > %d", ErrBatchTooLarge, len(messages), b.opts.MaxBatchMessages)
	}
	totalBytes := 0
	for _, m := range messages {
		if err := ValidateMessage(m, b.opts); err != nil {
			return nil, err
		}
		totalBytes += len(m.Payload)
	}
	if totalBytes > b.opts.MaxBatchBytes {
		return nil, fmt.Errorf("%w: payload bytes %d > %d", ErrBatchTooLarge, totalBytes, b.opts.MaxBatchBytes)
	}
	// Validate duplicates/conflicts before writing anything.
	batchSeen := map[string]Message{}
	dedupFlags := make([]bool, len(messages))
	toAppend := make([]Message, 0, len(messages))
	newInBatch := map[string]bool{}
	for i, m := range messages {
		if prev, ok := batchSeen[m.ID]; ok {
			if !SameMessageContent(prev, m) {
				return nil, fmt.Errorf("%w: id %q", ErrIDConflict, m.ID)
			}
			dedupFlags[i] = true
			continue
		}
		batchSeen[m.ID] = m
		if off, ok := b.byID[m.ID]; ok {
			if !SameMessageContent(b.messages[off-1], m) {
				return nil, fmt.Errorf("%w: id %q", ErrIDConflict, m.ID)
			}
			dedupFlags[i] = true
			continue
		}
		if newInBatch[m.ID] {
			dedupFlags[i] = true
			continue
		}
		newInBatch[m.ID] = true
		toAppend = append(toAppend, m)
	}
	originalSize, err := b.file.Seek(0, io.SeekCurrent)
	if err != nil {
		return nil, fmt.Errorf("broker: locate log end: %w", err)
	}
	acceptedAt := b.now().UTC().Format(time.RFC3339Nano)
	var written []byte
	for _, m := range toAppend {
		payload, err := json.Marshal(m)
		if err != nil {
			return nil, fmt.Errorf("broker: marshal message: %w", err)
		}
		offset := int64(len(b.messages) + 1)
		env := fileEnvelope{CRC: crc32.ChecksumIEEE(payload), Offset: offset, Accepted: acceptedAt, Message: m}
		line, err := json.Marshal(env)
		if err != nil {
			return nil, fmt.Errorf("broker: marshal envelope: %w", err)
		}
		written = append(written, line...)
		written = append(written, '\n')
		b.messages = append(b.messages, m)
		b.byID[m.ID] = offset
	}
	if len(written) > 0 {
		_, writeErr := b.file.Write(written)
		var syncErr error
		if writeErr == nil {
			syncErr = b.file.Sync()
		}
		if writeErr != nil || syncErr != nil {
			err := writeErr
			if err == nil {
				err = syncErr
			}
			// Roll back in-memory and file append on failure.
			_ = b.file.Truncate(originalSize)
			_, _ = b.file.Seek(originalSize, io.SeekStart)
			for _, m := range toAppend {
				delete(b.byID, m.ID)
			}
			b.messages = b.messages[:len(b.messages)-len(toAppend)]
			return nil, fmt.Errorf("broker: append log: %w", err)
		}
	}
	receipts := make([]Receipt, len(messages))
	for i, m := range messages {
		off := b.byID[m.ID]
		receipts[i] = Receipt{
			SchemaVersion: SchemaVersion,
			ID:            m.ID,
			Partition:     m.Partition,
			Offset:        off,
			Deduplicated:  dedupFlags[i],
		}
	}
	return receipts, nil
}

// Subscribe opens a consumer group. Only one active consumer per group is
// allowed; restarting after Close resumes from the durable committed cursor.
func (b *FileBroker) Subscribe(ctx context.Context, cfg SubscriptionConfig) (Consumer, error) {
	if ctx != nil {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		default:
		}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return nil, errors.New("broker: closed")
	}
	if err := ValidateSubscription(cfg, b.opts); err != nil {
		return nil, err
	}
	if _, active := b.consumers[cfg.Group]; active {
		return nil, fmt.Errorf("%w: consumer group %q already active", ErrInvalidMessage, cfg.Group)
	}
	if cfg.MaxMessages == 0 {
		cfg.MaxMessages = b.opts.MaxBatchMessages
	}
	if cfg.Lease == 0 {
		cfg.Lease = 30 * time.Second
	}
	parts := append([]int(nil), cfg.Partitions...)
	sort.Ints(parts)
	cfg.Partitions = parts
	c := &fileConsumer{
		b:        b,
		cfg:      cfg,
		acked:    map[int64]bool{},
		leased:   map[int64]leaseRecord{},
		attempts: map[int64]int{},
	}
	if err := c.loadCursor(); err != nil {
		return nil, err
	}
	b.consumers[cfg.Group] = c
	return c, nil
}

type leaseRecord struct {
	attempt int
	expires time.Time
}

type fileConsumer struct {
	b         *FileBroker
	cfg       SubscriptionConfig
	committed int64
	acked     map[int64]bool
	leased    map[int64]leaseRecord
	attempts  map[int64]int
	closed    bool
}

func (c *fileConsumer) cursorPath() string {
	return filepath.Join(c.b.dir, "cursors", c.cfg.Group+".json")
}

func (c *fileConsumer) loadCursor() error {
	path := c.cursorPath()
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("broker: read cursor: %w", err)
	}
	var cf cursorFile
	if err := json.Unmarshal(data, &cf); err != nil || cf.SchemaVersion != SchemaVersion || cf.Group != c.cfg.Group || cf.Committed < 0 {
		return fmt.Errorf("%w: invalid cursor file for group %q", ErrCorruptLog, c.cfg.Group)
	}
	if cf.Committed > int64(len(c.b.messages)) {
		return fmt.Errorf("%w: cursor %d beyond log end %d", ErrCorruptLog, cf.Committed, len(c.b.messages))
	}
	c.committed = cf.Committed
	return nil
}

func (c *fileConsumer) saveCursor() error {
	path := c.cursorPath()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("broker: create cursor dir: %w", err)
	}
	body, err := json.Marshal(cursorFile{SchemaVersion: SchemaVersion, Group: c.cfg.Group, Committed: c.committed})
	if err != nil {
		return fmt.Errorf("broker: marshal cursor: %w", err)
	}
	tmp := path + ".tmp-" + randomSuffix()
	if err := os.WriteFile(tmp, body, 0o644); err != nil {
		return fmt.Errorf("broker: write cursor: %w", err)
	}
	f, err := os.OpenFile(tmp, os.O_RDWR, 0)
	if err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("broker: open cursor temp: %w", err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return fmt.Errorf("broker: sync cursor: %w", err)
	}
	_ = f.Close()
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("broker: replace cursor: %w", err)
	}
	return nil
}

func randomSuffix() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func (c *fileConsumer) partitionAllowed(p int) bool {
	if len(c.cfg.Partitions) == 0 {
		return true
	}
	for _, want := range c.cfg.Partitions {
		if want == p {
			return true
		}
	}
	return false
}

func (c *fileConsumer) Poll(ctx context.Context, limit int) ([]Delivery, error) {
	if ctx != nil {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		default:
		}
	}
	c.b.mu.Lock()
	defer c.b.mu.Unlock()
	if c.closed || c.b.closed {
		return nil, errors.New("broker: consumer closed")
	}
	if limit <= 0 {
		limit = c.cfg.MaxMessages
	}
	if limit > c.b.opts.MaxBatchMessages {
		limit = c.b.opts.MaxBatchMessages
	}
	if c.cfg.MaxMessages > 0 && limit > c.cfg.MaxMessages {
		limit = c.cfg.MaxMessages
	}
	nowT := c.b.now()
	for off, lease := range c.leased {
		if !lease.expires.After(nowT) {
			delete(c.leased, off)
		}
	}
	out := []Delivery{}
	totalBytes := 0
	for off := c.committed + 1; off <= int64(len(c.b.messages)); off++ {
		if len(out) >= limit {
			break
		}
		if !c.partitionAllowed(c.b.messages[off-1].Partition) {
			continue
		}
		if c.acked[off] {
			continue
		}
		if _, leased := c.leased[off]; leased {
			continue
		}
		m := c.b.messages[off-1]
		if c.cfg.MaxBytes > 0 && totalBytes+len(m.Payload) > c.cfg.MaxBytes && len(out) > 0 {
			break
		}
		attempt := c.attempts[off] + 1
		c.attempts[off] = attempt
		expires := nowT.Add(c.cfg.Lease)
		c.leased[off] = leaseRecord{attempt: attempt, expires: expires}
		totalBytes += len(m.Payload)
		out = append(out, Delivery{
			Message:        m,
			Offset:         off,
			Attempt:        attempt,
			LeaseExpiresAt: expires.UTC().Format(time.RFC3339Nano),
		})
	}
	return out, nil
}

func (c *fileConsumer) Ack(ctx context.Context, d Delivery) error {
	if ctx != nil {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}
	}
	c.b.mu.Lock()
	defer c.b.mu.Unlock()
	if c.closed || c.b.closed {
		return errors.New("broker: consumer closed")
	}
	lease, ok := c.leased[d.Offset]
	if !ok || lease.attempt != d.Attempt {
		return fmt.Errorf("%w: offset %d attempt %d", ErrLeaseLost, d.Offset, d.Attempt)
	}
	delete(c.leased, d.Offset)
	delete(c.attempts, d.Offset)
	c.acked[d.Offset] = true
	return nil
}

func (c *fileConsumer) deadLetter(offset int64, m Message, attempt int, reason string) error {
	path := filepath.Join(c.b.dir, "dead-letters", c.cfg.Group+".jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("broker: create dead-letter dir: %w", err)
	}
	rec := deadLetterRecord{
		SchemaVersion: SchemaVersion,
		Group:         c.cfg.Group,
		Reason:        reason,
		Attempt:       attempt,
		DeadAt:        c.b.now().UTC().Format(time.RFC3339Nano),
		Message:       m,
		Offset:        offset,
	}
	line, err := json.Marshal(rec)
	if err != nil {
		return fmt.Errorf("broker: marshal dead letter: %w", err)
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o644)
	if err != nil {
		return fmt.Errorf("broker: open dead-letter log: %w", err)
	}
	defer f.Close()
	if _, err := f.Write(append(line, '\n')); err != nil {
		return fmt.Errorf("broker: write dead letter: %w", err)
	}
	if err := f.Sync(); err != nil {
		return fmt.Errorf("broker: sync dead letter: %w", err)
	}
	return nil
}

func (c *fileConsumer) Nack(ctx context.Context, d Delivery, reason string) error {
	if ctx != nil {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}
	}
	c.b.mu.Lock()
	defer c.b.mu.Unlock()
	if c.closed || c.b.closed {
		return errors.New("broker: consumer closed")
	}
	lease, ok := c.leased[d.Offset]
	if !ok || lease.attempt != d.Attempt {
		return fmt.Errorf("%w: offset %d attempt %d", ErrLeaseLost, d.Offset, d.Attempt)
	}
	delete(c.leased, d.Offset)
	attempts := c.attempts[d.Offset]
	if c.cfg.MaxAttempts > 0 && attempts >= c.cfg.MaxAttempts {
		if err := c.deadLetter(d.Offset, c.b.messages[d.Offset-1], attempts, reason); err != nil {
			// Keep the lease released for retry if dead-letter persistence
			// failed; the caller can Nack again after another delivery.
			return err
		}
		delete(c.attempts, d.Offset)
		c.acked[d.Offset] = true
	}
	return nil
}

func (c *fileConsumer) Commit(ctx context.Context) (int64, error) {
	if ctx != nil {
		select {
		case <-ctx.Done():
			return 0, ctx.Err()
		default:
		}
	}
	c.b.mu.Lock()
	defer c.b.mu.Unlock()
	if c.closed || c.b.closed {
		return 0, errors.New("broker: consumer closed")
	}
	next := c.committed
	for c.acked[next+1] {
		delete(c.acked, next+1)
		next++
	}
	if next != c.committed {
		prev := c.committed
		c.committed = next
		if err := c.saveCursor(); err != nil {
			c.committed = prev
			return prev, err
		}
	}
	return c.committed, nil
}

func (c *fileConsumer) Close() error {
	c.b.mu.Lock()
	defer c.b.mu.Unlock()
	if c.closed {
		return nil
	}
	c.closed = true
	// Uncommitted messages (including acknowledged-but-uncommitted ones)
	// remain after the committed cursor and are redelivered after reopen.
	c.leased = map[int64]leaseRecord{}
	c.acked = map[int64]bool{}
	c.attempts = map[int64]int{}
	delete(c.b.consumers, c.cfg.Group)
	return nil
}
