// Package objectstore defines the bounded, digest-addressed object backend
// abstraction shared by the authoritative local CAS and optional, opt-in
// shared object-store mirror backends.
//
// Object identity is the lowercase hex SHA-256 of the exact bytes plus the
// exact byte size. Keys are immutable and write-once: publishing the same
// digest with identical bytes is idempotent, while a conflicting digest/size
// or corrupted existing object is reported rather than overwritten. Reads
// verify both digest and size incrementally as the caller consumes the stream;
// writes stage to a temporary object, verify the source bytes, and atomically
// publish without ever exposing a partial key as complete. Every transfer uses
// a fixed 64 KiB buffer, so memory use does not grow with object size.
//
// The local CAS under <state>/repos/.objects remains the single authority for
// publication, backup/restore, retention, and GC. Shared backends are derived
// mirrors: losing or disabling them never changes object identity or local
// state, and restored local CAS objects are never imported from a mirror.
package objectstore

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
)

const (
	// ReadBufferSize bounds every streaming read/write buffer in this package.
	ReadBufferSize = 64 * 1024
	// DigestHexLength is the lowercase hex length of a SHA-256 digest.
	DigestHexLength = sha256.Size * 2

	// LayoutLocalCAS is the authoritative local CAS layout:
	// <objects-dir>/<aa>/<rest>.
	LayoutLocalCAS = "local-cas-v1"
	// LayoutShared is the shared mirror layout:
	// <root>/objects/sha256/<aa>/<rest>.
	LayoutShared = "shared-digest-v1"
	// SharedNamespace is the digest namespace inside a configured shared root.
	SharedNamespace = "objects/sha256"
)

var (
	// ErrInvalidDigest reports a malformed object digest.
	ErrInvalidDigest = errors.New("invalid object digest")
	// ErrNotFound reports an absent object.
	ErrNotFound = errors.New("object not found")
	// ErrDigestMismatch reports bytes whose SHA-256 differs from the expected
	// digest (a correctness/security event, never a cacheable object).
	ErrDigestMismatch = errors.New("object digest mismatch")
	// ErrSizeMismatch reports an object whose byte count differs from the
	// expected exact size.
	ErrSizeMismatch = errors.New("object size mismatch")
	// ErrCorrupt reports an existing immutable target whose contents do not
	// match its digest-addressed identity; it is never silently overwritten.
	ErrCorrupt = errors.New("corrupt object")
	// ErrReadOnly reports a write/delete attempt against a read-only backend.
	ErrReadOnly = errors.New("object store backend is read-only")
	// ErrTooLarge reports an object above a backend's declared size limit.
	ErrTooLarge = errors.New("object exceeds backend size limit")
	// ErrUnsupportedBackend reports a backend missing a capability the caller
	// requires (for example atomic verified publish for a mirror target).
	ErrUnsupportedBackend = errors.New("object store backend lacks required capability")
	// ErrDisabled reports an operation that needs an enabled shared store.
	ErrDisabled = errors.New("object store is disabled")
	// ErrNewerVersion reports object-store state written by a newer release.
	ErrNewerVersion = errors.New("object store state written by a newer release")
	// ErrCorruptJournal reports an unreadable migration journal. The journal is
	// never authoritative; migration may safely restart from the beginning.
	ErrCorruptJournal = errors.New("corrupt object store migration journal")
)

// ObjectInfo describes one immutable digest-addressed object. Size is the
// exact byte count. Version is optional provider/backend metadata and is
// never used as the content digest.
type ObjectInfo struct {
	SHA256  string `json:"sha256"`
	Size    int64  `json:"size"`
	Version string `json:"version,omitempty"`
}

// PutResult reports the outcome of an idempotent write-once publish.
type PutResult struct {
	SHA256   string `json:"sha256"`
	Size     int64  `json:"size"`
	Created  bool   `json:"created"`
	Verified bool   `json:"verified"`
}

// Capabilities honestly declares what a backend supports. Callers must check
// required capabilities rather than assuming all providers behave alike.
type Capabilities struct {
	Backend                string `json:"backend"`
	Layout                 string `json:"layout"`
	Durable                bool   `json:"durable"`
	ImmutableKeys          bool   `json:"immutableKeys"`
	AtomicPublish          bool   `json:"atomicPublish"`
	ChecksumVerifiedWrites bool   `json:"checksumVerifiedWrites"`
	ChecksumVerifiedReads  bool   `json:"checksumVerifiedReads"`
	Delete                 bool   `json:"delete"`
	List                   bool   `json:"list"`
	ReadOnly               bool   `json:"readOnly"`
	MaxObjectBytes         int64  `json:"maxObjectBytes"`
}

// ObjectReader streams an object's exact bytes and verifies digest and size
// as it reaches EOF. Callers must consume it to completion (for example with
// VerifyObject) before accepting the object.
type ObjectReader interface {
	io.ReadCloser
	Info() ObjectInfo
}

// ListOptions bounds deterministic listing. After is an exclusive digest
// cursor; Limit <= 0 means no item limit.
type ListOptions struct {
	After string
	Limit int
}

// Backend is one bounded, immutable, digest-addressed object store. All
// methods honor ctx cancellation; Put/Open/List stream with bounded memory.
type Backend interface {
	Name() string
	// TargetID returns a stable, non-secret identifier for the physical
	// namespace. Migration journals are bound to it so switching roots never
	// skips objects by reusing an old cursor.
	TargetID() string
	Capabilities() Capabilities
	// Put verifies that r contains exactly size bytes hashing to sha, stages
	// them atomically, and publishes the object once. Existing identical
	// objects return Created=false; a conflicting or corrupt existing object
	// returns ErrCorrupt and is never overwritten.
	Put(ctx context.Context, sha string, size int64, r io.Reader) (PutResult, error)
	Open(ctx context.Context, sha string) (ObjectReader, error)
	Stat(ctx context.Context, sha string) (ObjectInfo, error)
	// Delete removes one object idempotently (missing is success).
	Delete(ctx context.Context, sha string) error
	// List calls fn for objects in ascending digest order, honoring After and
	// Limit. Callback errors stop the scan and are returned.
	List(ctx context.Context, opts ListOptions, fn func(ObjectInfo) error) error
	Close() error
}

// ValidDigest reports whether sha is a lowercase 64-character hex SHA-256.
func ValidDigest(sha string) bool {
	if len(sha) != DigestHexLength {
		return false
	}
	for i := range len(sha) {
		c := sha[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// ValidateDigest validates a canonical object digest.
func ValidateDigest(sha string) error {
	if !ValidDigest(sha) {
		return fmt.Errorf("%w: %q", ErrInvalidDigest, sha)
	}
	return nil
}

// ValidateInfo validates a digest identity and non-negative exact size.
func ValidateInfo(info ObjectInfo) error {
	if err := ValidateDigest(info.SHA256); err != nil {
		return err
	}
	if info.Size < 0 {
		return fmt.Errorf("%w: negative object size %d", ErrInvalidDigest, info.Size)
	}
	return nil
}

func checkContext(ctx context.Context) error {
	if ctx == nil {
		return nil
	}
	return ctx.Err()
}

func objPrefix(sha string) (string, string) {
	return sha[:2], sha[2:]
}

// NewVerifiedReader wraps a raw read stream with incremental digest and exact
// size verification. Pluggable backends can reuse it to satisfy the
// ObjectReader contract.
func NewVerifiedReader(rc io.ReadCloser, info ObjectInfo) (ObjectReader, error) {
	if err := ValidateInfo(info); err != nil {
		_ = rc.Close()
		return nil, err
	}
	return &verifiedReader{rc: rc, info: info, h: sha256.New()}, nil
}

type verifiedReader struct {
	rc     io.ReadCloser
	info   ObjectInfo
	h      hash.Hash
	n      int64
	done   bool
	failed error
}

func (r *verifiedReader) Info() ObjectInfo { return r.info }

func (r *verifiedReader) Read(p []byte) (int, error) {
	if r.done {
		if r.failed != nil {
			return 0, r.failed
		}
		return 0, io.EOF
	}
	n, err := r.rc.Read(p)
	if n > 0 {
		if r.info.Size >= 0 && r.n+int64(n) > r.info.Size {
			r.done = true
			r.failed = fmt.Errorf("%w: %s exceeds %d bytes", ErrSizeMismatch, r.info.SHA256, r.info.Size)
			return 0, r.failed
		}
		_, _ = r.h.Write(p[:n])
		r.n += int64(n)
	}
	if err == io.EOF {
		r.done = true
		if r.n != r.info.Size {
			r.failed = fmt.Errorf("%w: %s read %d bytes, want %d", ErrSizeMismatch, r.info.SHA256, r.n, r.info.Size)
			return n, r.failed
		}
		if got := hex.EncodeToString(r.h.Sum(nil)); got != r.info.SHA256 {
			r.failed = fmt.Errorf("%w: %s bytes hash to %s", ErrDigestMismatch, r.info.SHA256, got)
			return n, r.failed
		}
		return n, io.EOF
	}
	if err != nil {
		r.done = true
		r.failed = err
		return n, err
	}
	return n, nil
}

func (r *verifiedReader) Close() error {
	r.done = true
	if r.rc == nil {
		return nil
	}
	return r.rc.Close()
}

// CopyStream copies src to dst with a fixed 64 KiB buffer and context
// cancellation checks between chunks.
func CopyStream(ctx context.Context, dst io.Writer, src io.Reader) (int64, error) {
	buf := make([]byte, ReadBufferSize)
	var total int64
	for {
		if err := checkContext(ctx); err != nil {
			return total, err
		}
		n, rerr := src.Read(buf)
		if n > 0 {
			wn, werr := dst.Write(buf[:n])
			total += int64(wn)
			if werr != nil {
				return total, werr
			}
			if wn != n {
				return total, io.ErrShortWrite
			}
		}
		if rerr == io.EOF {
			return total, nil
		}
		if rerr != nil {
			return total, rerr
		}
	}
}

// VerifyObject streams the object from backend and verifies its exact digest
// and size. Errors classify missing (ErrNotFound), digest mismatch
// (ErrDigestMismatch), or size mismatch (ErrSizeMismatch).
func VerifyObject(ctx context.Context, backend Backend, sha string, size int64) error {
	if backend == nil {
		return fmt.Errorf("%w: nil backend", ErrUnsupportedBackend)
	}
	if err := ValidateDigest(sha); err != nil {
		return err
	}
	if size < 0 {
		return fmt.Errorf("%w: negative object size %d", ErrSizeMismatch, size)
	}
	r, err := backend.Open(ctx, sha)
	if err != nil {
		return err
	}
	info := r.Info()
	if info.Size != size {
		_ = r.Close()
		return fmt.Errorf("%w: %s backend reports %d bytes, want %d", ErrSizeMismatch, sha, info.Size, size)
	}
	_, copyErr := CopyStream(ctx, io.Discard, r)
	closeErr := r.Close()
	if copyErr != nil {
		return copyErr
	}
	return closeErr
}

// RequireMirrorBackend checks the capabilities required of a derived mirror
// target: immutable keys, atomic publication, checksum-verified writes and
// reads, listing, and delete, and not read-only.
func RequireMirrorBackend(backend Backend) error {
	if backend == nil {
		return fmt.Errorf("%w: nil backend", ErrUnsupportedBackend)
	}
	c := backend.Capabilities()
	var missing []string
	if backend.TargetID() == "" {
		missing = append(missing, "target-id")
	}
	if c.ReadOnly {
		missing = append(missing, "writable")
	}
	if !c.ImmutableKeys {
		missing = append(missing, "immutable-keys")
	}
	if !c.AtomicPublish {
		missing = append(missing, "atomic-publish")
	}
	if !c.ChecksumVerifiedWrites {
		missing = append(missing, "checksum-verified-writes")
	}
	if !c.ChecksumVerifiedReads {
		missing = append(missing, "checksum-verified-reads")
	}
	if !c.Delete {
		missing = append(missing, "delete")
	}
	if !c.List {
		missing = append(missing, "list")
	}
	if len(missing) > 0 {
		return fmt.Errorf("%w: %s missing %v", ErrUnsupportedBackend, backend.Name(), missing)
	}
	return nil
}

// readOnlyBackend wraps any backend and rejects writes/deletes while keeping
// verified reads and listing available. It models a worker-facing read-only
// shared store credential or mount.
type readOnlyBackend struct {
	base Backend
}

// NewReadOnlyBackend returns a read-only view over base.
func NewReadOnlyBackend(base Backend) Backend {
	if base == nil {
		return nil
	}
	return readOnlyBackend{base: base}
}

func (b readOnlyBackend) Name() string     { return b.base.Name() + "-readonly" }
func (b readOnlyBackend) TargetID() string { return b.base.TargetID() + ":readonly" }
func (b readOnlyBackend) Capabilities() Capabilities {
	c := b.base.Capabilities()
	c.ReadOnly = true
	c.AtomicPublish = false
	c.ChecksumVerifiedWrites = false
	c.Delete = false
	return c
}
func (b readOnlyBackend) Put(context.Context, string, int64, io.Reader) (PutResult, error) {
	return PutResult{}, ErrReadOnly
}
func (b readOnlyBackend) Open(ctx context.Context, sha string) (ObjectReader, error) {
	return b.base.Open(ctx, sha)
}
func (b readOnlyBackend) Stat(ctx context.Context, sha string) (ObjectInfo, error) {
	return b.base.Stat(ctx, sha)
}
func (b readOnlyBackend) Delete(context.Context, string) error { return ErrReadOnly }
func (b readOnlyBackend) List(ctx context.Context, opts ListOptions, fn func(ObjectInfo) error) error {
	return b.base.List(ctx, opts, fn)
}
func (b readOnlyBackend) Close() error { return b.base.Close() }
