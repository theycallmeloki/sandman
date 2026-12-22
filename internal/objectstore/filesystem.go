package objectstore

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// FilesystemOptions configures a filesystem-backed digest store.
type FilesystemOptions struct {
	Layout         string
	ReadOnly       bool
	MaxObjectBytes int64
}

// Filesystem is a durable, digest-addressed object backend over a local or
// mounted filesystem. The local CAS constructor uses the existing
// repos/.objects/<aa>/<rest> layout; the shared constructor uses
// <root>/objects/sha256/<aa>/<rest>.
type Filesystem struct {
	root           string
	base           string
	layout         string
	readOnly       bool
	maxObjectBytes int64
}

// NewLocalBackend returns a writable backend over the authoritative local CAS
// object directory (for example <state>/repos/.objects).
func NewLocalBackend(objectsDir string) *Filesystem {
	return &Filesystem{
		root:   objectsDir,
		base:   objectsDir,
		layout: LayoutLocalCAS,
	}
}

// NewSharedBackend returns a backend over a configured shared root. Writes go
// under <root>/objects/sha256/<aa>/<rest>; ReadOnly models a worker-facing
// read-only credential or mount.
func NewSharedBackend(root string, opts FilesystemOptions) *Filesystem {
	layout := opts.Layout
	if layout == "" {
		layout = LayoutShared
	}
	base := root
	if layout == LayoutShared {
		base = filepath.Join(root, filepath.FromSlash(SharedNamespace))
	}
	return &Filesystem{
		root:           root,
		base:           base,
		layout:         layout,
		readOnly:       opts.ReadOnly,
		maxObjectBytes: opts.MaxObjectBytes,
	}
}

func (b *Filesystem) Name() string { return "filesystem-" + b.layout }

func (b *Filesystem) TargetID() string {
	cleaned := filepath.Clean(b.root)
	if abs, err := filepath.Abs(cleaned); err == nil {
		cleaned = abs
	}
	sum := sha256.Sum256([]byte(b.layout + "\x00" + cleaned))
	return "fs:" + hex.EncodeToString(sum[:])
}

func (b *Filesystem) Capabilities() Capabilities {
	c := Capabilities{
		Backend:                "filesystem",
		Layout:                 b.layout,
		Durable:                true,
		ImmutableKeys:          true,
		ChecksumVerifiedReads:  true,
		List:                   true,
		ReadOnly:               b.readOnly,
		MaxObjectBytes:         b.maxObjectBytes,
		AtomicPublish:          !b.readOnly,
		ChecksumVerifiedWrites: !b.readOnly,
		Delete:                 !b.readOnly,
	}
	return c
}

func (b *Filesystem) path(sha string) string {
	aa, rest := objPrefix(sha)
	return filepath.Join(b.base, aa, rest)
}

func (b *Filesystem) Put(ctx context.Context, sha string, size int64, r io.Reader) (PutResult, error) {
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
	final := b.path(sha)
	dir := filepath.Dir(final)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return PutResult{}, ioErr("mkdir", sha, err)
	}
	if _, err := os.Stat(final); err == nil {
		if verr := VerifyObject(ctx, b, sha, size); verr != nil {
			return PutResult{}, classifyExisting(sha, verr)
		}
		return PutResult{SHA256: sha, Size: size, Created: false, Verified: true}, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return PutResult{}, ioErr("stat", sha, err)
	}

	f, err := os.CreateTemp(dir, ".tmp-"+sha[:8]+"-*.tmp")
	if err != nil {
		return PutResult{}, ioErr("stage", sha, err)
	}
	tmp := f.Name()
	published := false
	defer func() {
		if !published {
			_ = os.Remove(tmp)
		}
	}()
	h := sha256.New()
	n, err := stageStream(ctx, f, h, r, size)
	if err == nil {
		if n != size {
			err = fmt.Errorf("%w: %s staged %d bytes, want %d", ErrSizeMismatch, sha, n, size)
		} else if got := hex.EncodeToString(h.Sum(nil)); got != sha {
			err = fmt.Errorf("%w: %s bytes hash to %s", ErrDigestMismatch, sha, got)
		}
	}
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); cerr != nil && err == nil {
		err = cerr
	}
	if err != nil {
		_ = os.Remove(tmp)
		return PutResult{}, ioErr("put", sha, err)
	}
	if err := os.Link(tmp, final); err != nil {
		if errors.Is(err, fs.ErrExist) || errors.Is(err, os.ErrExist) {
			_ = os.Remove(tmp)
			if verr := VerifyObject(ctx, b, sha, size); verr != nil {
				return PutResult{}, classifyExisting(sha, verr)
			}
			return PutResult{SHA256: sha, Size: size, Created: false, Verified: true}, nil
		}
		_ = os.Remove(tmp)
		return PutResult{}, ioErr("publish", sha, err)
	}
	published = true
	_ = os.Remove(tmp)
	syncDir(dir)
	return PutResult{SHA256: sha, Size: size, Created: true, Verified: true}, nil
}

func classifyExisting(sha string, err error) error {
	if errors.Is(err, ErrDigestMismatch) || errors.Is(err, ErrSizeMismatch) {
		return fmt.Errorf("%w: %s (%w)", ErrCorrupt, sha, err)
	}
	return err
}

func (b *Filesystem) Open(ctx context.Context, sha string) (ObjectReader, error) {
	if err := checkContext(ctx); err != nil {
		return nil, err
	}
	if err := ValidateDigest(sha); err != nil {
		return nil, err
	}
	f, err := os.Open(b.path(sha))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("%w: %s", ErrNotFound, sha)
		}
		return nil, ioErr("open", sha, err)
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, ioErr("stat", sha, err)
	}
	if !info.Mode().IsRegular() {
		_ = f.Close()
		return nil, fmt.Errorf("%w: %s is not a regular object", ErrCorrupt, sha)
	}
	return NewVerifiedReader(f, ObjectInfo{SHA256: sha, Size: info.Size()})
}

func (b *Filesystem) Stat(ctx context.Context, sha string) (ObjectInfo, error) {
	if err := checkContext(ctx); err != nil {
		return ObjectInfo{}, err
	}
	if err := ValidateDigest(sha); err != nil {
		return ObjectInfo{}, err
	}
	info, err := os.Stat(b.path(sha))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return ObjectInfo{}, fmt.Errorf("%w: %s", ErrNotFound, sha)
		}
		return ObjectInfo{}, ioErr("stat", sha, err)
	}
	if !info.Mode().IsRegular() {
		return ObjectInfo{}, fmt.Errorf("%w: %s is not a regular object", ErrCorrupt, sha)
	}
	return ObjectInfo{SHA256: sha, Size: info.Size()}, nil
}

func (b *Filesystem) Delete(ctx context.Context, sha string) error {
	if err := checkContext(ctx); err != nil {
		return err
	}
	if err := ValidateDigest(sha); err != nil {
		return err
	}
	if b.readOnly {
		return ErrReadOnly
	}
	p := b.path(sha)
	if err := os.Remove(p); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return ioErr("delete", sha, err)
	}
	_ = os.Remove(filepath.Dir(p))
	return nil
}

func (b *Filesystem) List(ctx context.Context, opts ListOptions, fn func(ObjectInfo) error) error {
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
	entries, err := os.ReadDir(b.base)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return ioErr("list", "", err)
	}
	count := 0
	for _, prefix := range entries {
		if err := checkContext(ctx); err != nil {
			return err
		}
		if !prefix.IsDir() || len(prefix.Name()) != 2 || !isLowerHexPair(prefix.Name()) {
			continue
		}
		sub, err := os.ReadDir(filepath.Join(b.base, prefix.Name()))
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return ioErr("list", "", err)
		}
		for _, entry := range sub {
			if entry.IsDir() {
				continue
			}
			name := entry.Name()
			if strings.HasPrefix(name, ".") || strings.HasSuffix(name, ".tmp") {
				continue
			}
			sha := prefix.Name() + name
			if !ValidDigest(sha) {
				continue
			}
			if opts.After != "" && sha <= opts.After {
				continue
			}
			info, err := entry.Info()
			if err != nil {
				if errors.Is(err, os.ErrNotExist) {
					continue
				}
				return ioErr("list", sha, err)
			}
			if !info.Mode().IsRegular() {
				continue
			}
			if opts.Limit > 0 && count >= opts.Limit {
				return nil
			}
			if err := fn(ObjectInfo{SHA256: sha, Size: info.Size()}); err != nil {
				return err
			}
			count++
			if opts.Limit > 0 && count >= opts.Limit {
				return nil
			}
		}
	}
	return nil
}

func (b *Filesystem) Close() error { return nil }

func isLowerHexPair(s string) bool {
	for i := range len(s) {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return len(s) == 2
}

func ioErr(op, sha string, err error) error {
	var pe *os.PathError
	if errors.As(err, &pe) {
		err = pe.Err
	}
	var le *os.LinkError
	if errors.As(err, &le) {
		err = le.Err
	}
	if sha != "" {
		return fmt.Errorf("objectstore %s %s: %w", op, sha, err)
	}
	return fmt.Errorf("objectstore %s: %w", op, err)
}

// stageStream streams r to w with a fixed buffer while hashing, enforcing
// exactly expectedSize bytes. It never writes a chunk that would exceed the
// expected size, bounding scratch use and rejecting oversized sources early.
func stageStream(ctx context.Context, w io.Writer, h hash.Hash, r io.Reader, expectedSize int64) (int64, error) {
	buf := make([]byte, ReadBufferSize)
	var total int64
	emptyReads := 0
	for {
		if err := checkContext(ctx); err != nil {
			return total, err
		}
		n, rerr := r.Read(buf)
		if n > 0 {
			emptyReads = 0
			if total+int64(n) > expectedSize {
				return total, fmt.Errorf("%w: source exceeds expected %d bytes", ErrSizeMismatch, expectedSize)
			}
			wn, werr := w.Write(buf[:n])
			if wn > 0 {
				_, _ = h.Write(buf[:wn])
				total += int64(wn)
			}
			if werr != nil {
				return total, werr
			}
			if wn != n {
				return total, io.ErrShortWrite
			}
		} else if rerr == nil {
			emptyReads++
			if emptyReads >= 100 {
				return total, io.ErrNoProgress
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

func syncDir(dir string) {
	d, err := os.Open(dir)
	if err != nil {
		return
	}
	defer func() { _ = d.Close() }()
	_ = d.Sync()
}
