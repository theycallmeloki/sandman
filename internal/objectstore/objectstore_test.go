package objectstore

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func shaHex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func testPayload(size int, seed byte) []byte {
	b := make([]byte, size)
	for i := range b {
		b[i] = byte((int(seed) + i*31) % 251)
	}
	return b
}

func backendCases(t *testing.T) []struct {
	name    string
	backend Backend
	root    string
} {
	t.Helper()
	localRoot := filepath.Join(t.TempDir(), "objects")
	sharedRoot := t.TempDir()
	return []struct {
		name    string
		backend Backend
		root    string
	}{
		{"local", NewLocalBackend(localRoot), localRoot},
		{"shared", NewSharedBackend(sharedRoot, FilesystemOptions{Layout: LayoutShared}), sharedRoot},
		{"memory", NewMemoryBackend(MemoryOptions{}), ""},
	}
}

func TestBackendParity(t *testing.T) {
	ctx := context.Background()
	for _, tc := range backendCases(t) {
		t.Run(tc.name, func(t *testing.T) {
			b := tc.backend
			caps := b.Capabilities()
			if !caps.ImmutableKeys || !caps.AtomicPublish || !caps.ChecksumVerifiedWrites ||
				!caps.ChecksumVerifiedReads || !caps.Delete || !caps.List || caps.ReadOnly {
				t.Fatalf("capabilities = %+v", caps)
			}
			if err := RequireMirrorBackend(b); err != nil {
				t.Fatalf("RequireMirrorBackend: %v", err)
			}
			if b.TargetID() == "" || b.Name() == "" {
				t.Fatalf("missing identity: name=%q target=%q", b.Name(), b.TargetID())
			}

			payloads := [][]byte{
				{},
				[]byte("hello object store"),
				testPayload(ReadBufferSize+123, 7),
			}
			shas := make([]string, len(payloads))
			for i, data := range payloads {
				sha := shaHex(data)
				shas[i] = sha
				res, err := b.Put(ctx, sha, int64(len(data)), bytes.NewReader(data))
				if err != nil {
					t.Fatalf("put %d: %v", i, err)
				}
				if !res.Created || !res.Verified || res.SHA256 != sha || res.Size != int64(len(data)) {
					t.Fatalf("put result %d = %+v", i, res)
				}
				// Idempotent re-publish yields Created=false and verifies existing bytes.
				res, err = b.Put(ctx, sha, int64(len(data)), bytes.NewReader(data))
				if err != nil {
					t.Fatalf("re-put %d: %v", i, err)
				}
				if res.Created || !res.Verified {
					t.Fatalf("re-put result %d = %+v", i, res)
				}
				info, err := b.Stat(ctx, sha)
				if err != nil || info.SHA256 != sha || info.Size != int64(len(data)) {
					t.Fatalf("stat %d = %+v, %v", i, info, err)
				}
				if err := VerifyObject(ctx, b, sha, int64(len(data))); err != nil {
					t.Fatalf("verify %d: %v", i, err)
				}
				r, err := b.Open(ctx, sha)
				if err != nil {
					t.Fatalf("open %d: %v", i, err)
				}
				got, err := io.ReadAll(r)
				closeErr := r.Close()
				if err != nil || closeErr != nil {
					t.Fatalf("read %d: %v / close %v", i, err, closeErr)
				}
				if !bytes.Equal(got, data) {
					t.Fatalf("read %d content mismatch", i)
				}
				if r.Info().SHA256 != sha || r.Info().Size != int64(len(data)) {
					t.Fatalf("reader info %d = %+v", i, r.Info())
				}
			}

			// Digest and size mismatches are rejected without publishing a key.
			wrongData := []byte("not the expected digest")
			wrongSHA := shaHex([]byte("other"))
			if _, err := b.Put(ctx, wrongSHA, int64(len(wrongData)), bytes.NewReader(wrongData)); !errors.Is(err, ErrDigestMismatch) {
				t.Fatalf("put wrong digest error = %v, want ErrDigestMismatch", err)
			}
			if _, err := b.Stat(ctx, wrongSHA); !errors.Is(err, ErrNotFound) {
				t.Fatalf("stat after mismatch = %v, want ErrNotFound", err)
			}
			good := []byte("size-check")
			goodSHA := shaHex(good)
			if _, err := b.Put(ctx, goodSHA, int64(len(good)+1), bytes.NewReader(good)); !errors.Is(err, ErrSizeMismatch) {
				t.Fatalf("put short error = %v, want ErrSizeMismatch", err)
			}
			if _, err := b.Put(ctx, goodSHA, int64(len(good)-1), bytes.NewReader(good)); !errors.Is(err, ErrSizeMismatch) {
				t.Fatalf("put long error = %v, want ErrSizeMismatch", err)
			}
			if _, err := b.Stat(ctx, goodSHA); !errors.Is(err, ErrNotFound) {
				t.Fatalf("stat after size mismatch = %v, want ErrNotFound", err)
			}

			// Deterministic listing ordering, cursor, and limit.
			sortedSHAs := append([]string(nil), shas...)
			slices.Sort(sortedSHAs)
			var listed []string
			if err := b.List(ctx, ListOptions{}, func(info ObjectInfo) error {
				listed = append(listed, info.SHA256)
				return nil
			}); err != nil {
				t.Fatalf("list: %v", err)
			}
			if strings.Join(listed, ",") != strings.Join(sortedSHAs, ",") {
				t.Fatalf("list = %v, want %v", listed, sortedSHAs)
			}
			var after []string
			if err := b.List(ctx, ListOptions{After: sortedSHAs[0]}, func(info ObjectInfo) error {
				after = append(after, info.SHA256)
				return nil
			}); err != nil {
				t.Fatalf("list after: %v", err)
			}
			if strings.Join(after, ",") != strings.Join(sortedSHAs[1:], ",") {
				t.Fatalf("list after = %v, want %v", after, sortedSHAs[1:])
			}
			var limited []string
			if err := b.List(ctx, ListOptions{Limit: 1}, func(info ObjectInfo) error {
				limited = append(limited, info.SHA256)
				return nil
			}); err != nil {
				t.Fatalf("list limited: %v", err)
			}
			if len(limited) != 1 || limited[0] != sortedSHAs[0] {
				t.Fatalf("list limit = %v, want first %s", limited, sortedSHAs[0])
			}

			// Delete is idempotent and removes access.
			if err := b.Delete(ctx, shas[1]); err != nil {
				t.Fatalf("delete: %v", err)
			}
			if err := b.Delete(ctx, shas[1]); err != nil {
				t.Fatalf("delete idempotent: %v", err)
			}
			if _, err := b.Stat(ctx, shas[1]); !errors.Is(err, ErrNotFound) {
				t.Fatalf("stat deleted = %v, want ErrNotFound", err)
			}
			if _, err := b.Open(ctx, shas[1]); !errors.Is(err, ErrNotFound) {
				t.Fatalf("open deleted = %v, want ErrNotFound", err)
			}
			if err := VerifyObject(ctx, b, shas[1], int64(len(payloads[1]))); !errors.Is(err, ErrNotFound) {
				t.Fatalf("verify deleted = %v, want ErrNotFound", err)
			}

			// Read-only view rejects mutation and advertises read-only honest caps.
			ro := NewReadOnlyBackend(b)
			if ro.Capabilities().ReadOnly != true || ro.Capabilities().Delete {
				t.Fatalf("readonly capabilities = %+v", ro.Capabilities())
			}
			if _, err := ro.Put(ctx, shas[0], int64(len(payloads[0])), bytes.NewReader(payloads[0])); !errors.Is(err, ErrReadOnly) {
				t.Fatalf("readonly put = %v, want ErrReadOnly", err)
			}
			if err := ro.Delete(ctx, shas[0]); !errors.Is(err, ErrReadOnly) {
				t.Fatalf("readonly delete = %v, want ErrReadOnly", err)
			}
			if err := RequireMirrorBackend(ro); !errors.Is(err, ErrUnsupportedBackend) {
				t.Fatalf("RequireMirrorBackend(readonly) = %v, want ErrUnsupportedBackend", err)
			}
			info, err := ro.Stat(ctx, shas[2])
			if err != nil || info.Size != int64(len(payloads[2])) {
				t.Fatalf("readonly stat = %+v, %v", info, err)
			}
			if err := VerifyObject(ctx, ro, shas[2], int64(len(payloads[2]))); err != nil {
				t.Fatalf("readonly verify: %v", err)
			}

			if tc.root != "" {
				assertNoTempObjects(t, tc.root)
			}
		})
	}
}

func TestBackendBoundsAndContext(t *testing.T) {
	ctx := context.Background()
	b := NewMemoryBackend(MemoryOptions{MaxObjectBytes: 16})
	data := testPayload(17, 1)
	if _, err := b.Put(ctx, shaHex(data), int64(len(data)), bytes.NewReader(data)); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("oversize memory put = %v, want ErrTooLarge", err)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := b.Put(canceled, shaHex([]byte("x")), 1, bytes.NewReader([]byte("x"))); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled put = %v, want context.Canceled", err)
	}
	if _, err := b.Open(canceled, shaHex([]byte("x"))); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled open = %v, want context.Canceled", err)
	}
	if err := b.List(canceled, ListOptions{}, func(ObjectInfo) error { return nil }); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled list = %v, want context.Canceled", err)
	}
}

func TestFilesystemCorruptionDetectionAndRepairSurface(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	b := NewSharedBackend(root, FilesystemOptions{Layout: LayoutShared})
	data := []byte("authoritative payload")
	sha := shaHex(data)
	if _, err := b.Put(ctx, sha, int64(len(data)), bytes.NewReader(data)); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "objects", "sha256", sha[:2], sha[2:])

	corrupt := bytes.Repeat([]byte("x"), len(data))
	if err := os.WriteFile(path, corrupt, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := VerifyObject(ctx, b, sha, int64(len(data))); !errors.Is(err, ErrDigestMismatch) {
		t.Fatalf("verify corrupt = %v, want ErrDigestMismatch", err)
	}
	if _, err := b.Put(ctx, sha, int64(len(data)), bytes.NewReader(data)); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("put over corrupt = %v, want ErrCorrupt", err)
	}
	// The corrupt object was never silently overwritten.
	got, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(got, corrupt) {
		t.Fatalf("corrupt object overwritten: err=%v", err)
	}

	// Truncation is a size event.
	if err := os.WriteFile(path, data[:len(data)-2], 0o644); err != nil {
		t.Fatal(err)
	}
	if err := VerifyObject(ctx, b, sha, int64(len(data))); !errors.Is(err, ErrSizeMismatch) {
		t.Fatalf("verify truncated = %v, want ErrSizeMismatch", err)
	}
	// List ignores hidden temp objects and invalid names.
	if err := os.WriteFile(filepath.Join(filepath.Dir(path), ".tmp-ignored.tmp"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	var listed []string
	if err := b.List(ctx, ListOptions{}, func(info ObjectInfo) error {
		listed = append(listed, info.SHA256)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(listed) != 1 || listed[0] != sha {
		t.Fatalf("list with temp = %v, want [%s]", listed, sha)
	}
}

func TestVerifiedReaderRejectsMismatch(t *testing.T) {
	data := []byte("verified bytes")
	good := shaHex(data)
	r, err := NewVerifiedReader(io.NopCloser(bytes.NewReader(data)), ObjectInfo{SHA256: good, Size: int64(len(data))})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadAll(r); err != nil {
		t.Fatalf("good reader: %v", err)
	}
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}

	badDigest := shaHex([]byte("different"))
	r, _ = NewVerifiedReader(io.NopCloser(bytes.NewReader(data)), ObjectInfo{SHA256: badDigest, Size: int64(len(data))})
	if _, err := io.ReadAll(r); !errors.Is(err, ErrDigestMismatch) {
		t.Fatalf("digest mismatch read = %v, want ErrDigestMismatch", err)
	}
	r, _ = NewVerifiedReader(io.NopCloser(bytes.NewReader(data)), ObjectInfo{SHA256: good, Size: int64(len(data) + 1)})
	if _, err := io.ReadAll(r); !errors.Is(err, ErrSizeMismatch) {
		t.Fatalf("size mismatch read = %v, want ErrSizeMismatch", err)
	}
	if _, err := NewVerifiedReader(io.NopCloser(bytes.NewReader(data)), ObjectInfo{SHA256: "not-a-digest", Size: 1}); !errors.Is(err, ErrInvalidDigest) {
		t.Fatalf("invalid info = %v, want ErrInvalidDigest", err)
	}
}

func assertNoTempObjects(t *testing.T, root string) {
	t.Helper()
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		name := d.Name()
		if strings.HasPrefix(name, ".tmp-") || strings.HasSuffix(name, ".tmp") {
			t.Errorf("leftover temp object %s", path)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", root, err)
	}
}
