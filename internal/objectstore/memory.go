package objectstore

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"sort"
	"sync"
)

// DefaultMemoryMaxObjectBytes bounds the in-process test/fake backend so it
// cannot be used accidentally as an unbounded object cache.
const DefaultMemoryMaxObjectBytes = 8 << 20

// MemoryOptions configures the in-process backend.
type MemoryOptions struct {
	ReadOnly       bool
	MaxObjectBytes int64
}

// MemoryBackend is a bounded in-process backend used for parity tests and
// local/embedded fakes. It is not durable and is never eligible for daemon
// configuration, backups, or authority.
type MemoryBackend struct {
	mu             sync.RWMutex
	objects        map[string][]byte
	readOnly       bool
	maxObjectBytes int64
}

// NewMemoryBackend returns a bounded in-process backend with the same
// write-once, verified read, list, and delete semantics as the filesystem
// backends.
func NewMemoryBackend(opts MemoryOptions) *MemoryBackend {
	maxBytes := opts.MaxObjectBytes
	if maxBytes <= 0 {
		maxBytes = DefaultMemoryMaxObjectBytes
	}
	return &MemoryBackend{
		objects:        map[string][]byte{},
		readOnly:       opts.ReadOnly,
		maxObjectBytes: maxBytes,
	}
}

func (b *MemoryBackend) Name() string { return "memory" }

func (b *MemoryBackend) TargetID() string { return fmt.Sprintf("memory:%p", b) }

func (b *MemoryBackend) Capabilities() Capabilities {
	return Capabilities{
		Backend:                "memory",
		Layout:                 "memory-digest-v1",
		Durable:                false,
		ImmutableKeys:          true,
		AtomicPublish:          !b.readOnly,
		ChecksumVerifiedWrites: !b.readOnly,
		ChecksumVerifiedReads:  true,
		Delete:                 !b.readOnly,
		List:                   true,
		ReadOnly:               b.readOnly,
		MaxObjectBytes:         b.maxObjectBytes,
	}
}

func (b *MemoryBackend) Put(ctx context.Context, sha string, size int64, r io.Reader) (PutResult, error) {
	if err := checkContext(ctx); err != nil {
		return PutResult{}, err
	}
	if err := ValidateDigest(sha); err != nil {
		return PutResult{}, err
	}
	if size < 0 {
		return PutResult{}, fmt.Errorf("%w: negative object size %d", ErrSizeMismatch, size)
	}
	if r == nil {
		return PutResult{}, fmt.Errorf("objectstore put %s: nil reader", sha)
	}
	if b.readOnly {
		return PutResult{}, ErrReadOnly
	}
	if b.maxObjectBytes > 0 && size > b.maxObjectBytes {
		return PutResult{}, fmt.Errorf("%w: %d > %d", ErrTooLarge, size, b.maxObjectBytes)
	}
	var buf bytes.Buffer
	h := sha256.New()
	n, err := stageStream(ctx, &buf, h, r, size)
	if err == nil {
		if n != size {
			err = fmt.Errorf("%w: %s staged %d bytes, want %d", ErrSizeMismatch, sha, n, size)
		} else if got := hex.EncodeToString(h.Sum(nil)); got != sha {
			err = fmt.Errorf("%w: %s bytes hash to %s", ErrDigestMismatch, sha, got)
		}
	}
	if err != nil {
		return PutResult{}, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if existing, ok := b.objects[sha]; ok {
		if int64(len(existing)) != size || sha256Hex(existing) != sha {
			return PutResult{}, fmt.Errorf("%w: %s memory object is corrupt", ErrCorrupt, sha)
		}
		return PutResult{SHA256: sha, Size: size, Created: false, Verified: true}, nil
	}
	b.objects[sha] = append([]byte(nil), buf.Bytes()...)
	return PutResult{SHA256: sha, Size: size, Created: true, Verified: true}, nil
}

func (b *MemoryBackend) Open(ctx context.Context, sha string) (ObjectReader, error) {
	if err := checkContext(ctx); err != nil {
		return nil, err
	}
	if err := ValidateDigest(sha); err != nil {
		return nil, err
	}
	b.mu.RLock()
	data, ok := b.objects[sha]
	var copyBytes []byte
	if ok {
		copyBytes = append([]byte(nil), data...)
	}
	b.mu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrNotFound, sha)
	}
	return NewVerifiedReader(io.NopCloser(bytes.NewReader(copyBytes)), ObjectInfo{SHA256: sha, Size: int64(len(copyBytes))})
}

func (b *MemoryBackend) Stat(ctx context.Context, sha string) (ObjectInfo, error) {
	if err := checkContext(ctx); err != nil {
		return ObjectInfo{}, err
	}
	if err := ValidateDigest(sha); err != nil {
		return ObjectInfo{}, err
	}
	b.mu.RLock()
	data, ok := b.objects[sha]
	size := int64(len(data))
	b.mu.RUnlock()
	if !ok {
		return ObjectInfo{}, fmt.Errorf("%w: %s", ErrNotFound, sha)
	}
	return ObjectInfo{SHA256: sha, Size: size}, nil
}

func (b *MemoryBackend) Delete(ctx context.Context, sha string) error {
	if err := checkContext(ctx); err != nil {
		return err
	}
	if err := ValidateDigest(sha); err != nil {
		return err
	}
	if b.readOnly {
		return ErrReadOnly
	}
	b.mu.Lock()
	delete(b.objects, sha)
	b.mu.Unlock()
	return nil
}

func (b *MemoryBackend) List(ctx context.Context, opts ListOptions, fn func(ObjectInfo) error) error {
	if err := checkContext(ctx); err != nil {
		return err
	}
	if fn == nil {
		return fmt.Errorf("objectstore list: nil callback")
	}
	if opts.Limit < 0 {
		return fmt.Errorf("objectstore list: negative limit %d", opts.Limit)
	}
	if opts.After != "" {
		if err := ValidateDigest(opts.After); err != nil {
			return err
		}
	}
	b.mu.RLock()
	shas := make([]string, 0, len(b.objects))
	sizes := make(map[string]int64, len(b.objects))
	for sha, data := range b.objects {
		shas = append(shas, sha)
		sizes[sha] = int64(len(data))
	}
	b.mu.RUnlock()
	sort.Strings(shas)
	count := 0
	for _, sha := range shas {
		if err := checkContext(ctx); err != nil {
			return err
		}
		if opts.After != "" && sha <= opts.After {
			continue
		}
		if opts.Limit > 0 && count >= opts.Limit {
			return nil
		}
		if err := fn(ObjectInfo{SHA256: sha, Size: sizes[sha]}); err != nil {
			return err
		}
		count++
		if opts.Limit > 0 && count >= opts.Limit {
			return nil
		}
	}
	return nil
}

func (b *MemoryBackend) Close() error { return nil }

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}
