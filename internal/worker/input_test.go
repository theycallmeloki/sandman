package worker

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	cachepkg "sandman/internal/cache"
	"sandman/internal/execution"
)

type memoryPartFetcher struct {
	parts     map[string][]byte
	calls     int
	failAfter int // fail on this 1-based call when > 0
	truncate  int // write at most this many bytes per part when > 0
}

func (f *memoryPartFetcher) FetchPart(_ context.Context, digest string, w io.Writer) error {
	f.calls++
	if f.failAfter > 0 && f.calls >= f.failAfter {
		return errors.New("injected fetch failure")
	}
	data, ok := f.parts[digest]
	if !ok {
		return errors.New("missing part " + digest)
	}
	if f.truncate > 0 && len(data) > f.truncate {
		data = data[:f.truncate]
	}
	_, err := w.Write(data)
	return err
}

func shippedPartsFixture(t *testing.T, parts [][]byte) ([]execution.ShipPart, string, int64, *memoryPartFetcher) {
	t.Helper()
	fetcher := &memoryPartFetcher{parts: map[string][]byte{}}
	var full bytes.Buffer
	out := make([]execution.ShipPart, 0, len(parts))
	for _, data := range parts {
		sum := sha256.Sum256(data)
		digest := hex.EncodeToString(sum[:])
		fetcher.parts[digest] = data
		out = append(out, execution.ShipPart{Digest: digest, Size: int64(len(data))})
		full.Write(data)
	}
	sum := sha256.Sum256(full.Bytes())
	return out, hex.EncodeToString(sum[:]), int64(full.Len()), fetcher
}

func TestMaterializeShippedFileStreamsPartsAndCaches(t *testing.T) {
	partA := bytes.Repeat([]byte("alpha-"), 4096)
	partB := bytes.Repeat([]byte("bravo-"), 4096)
	parts, digest, size, fetcher := shippedPartsFixture(t, [][]byte{partA, partB})
	cache, err := cachepkg.Open(cachepkg.Config{Dir: t.TempDir(), MaxBytes: 1 << 20})
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	dst := filepath.Join(dir, "nested", "input.bin")

	missing, err := MaterializeFile(dst, execution.ShipFile{
		Path:   "input.bin",
		Digest: digest,
		Size:   size,
		Parts:  parts,
	}, InputOptions{Cache: cache, Fetcher: fetcher, NodeName: "worker-1"})
	if err != nil || missing {
		t.Fatalf("materialize parts: missing=%t err=%v", missing, err)
	}
	got, err := os.ReadFile(dst)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != int(size) || !bytes.Equal(got, append(append([]byte{}, partA...), partB...)) {
		t.Fatalf("materialized content mismatch: len=%d want=%d", len(got), size)
	}
	if fetcher.calls != len(parts) {
		t.Fatalf("fetch calls = %d, want %d", fetcher.calls, len(parts))
	}

	// The verified file entered the cache; a CacheRef materializes without
	// touching the network.
	dst2 := filepath.Join(dir, "from-cache.bin")
	missing, err = MaterializeFile(dst2, execution.ShipFile{
		Path:     "from-cache.bin",
		Digest:   digest,
		Size:     size,
		CacheRef: true,
	}, InputOptions{Cache: cache, Fetcher: fetcher, NodeName: "worker-1"})
	if err != nil || missing {
		t.Fatalf("materialize from cache: missing=%t err=%v", missing, err)
	}
	if fetcher.calls != len(parts) {
		t.Fatalf("cache hit still fetched: calls=%d", fetcher.calls)
	}
	got2, err := os.ReadFile(dst2)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got2, got) {
		t.Fatal("cache materialization differs from streamed content")
	}

	// A missing CacheRef reports missing so the control plane re-ships it.
	dst3 := filepath.Join(dir, "miss.bin")
	missing, err = MaterializeFile(dst3, execution.ShipFile{
		Path:     "miss.bin",
		Digest:   cachepkg.Digest([]byte("never-cached")),
		Size:     12,
		CacheRef: true,
	}, InputOptions{Cache: cache, NodeName: "worker-1"})
	if err != nil || !missing {
		t.Fatalf("cache miss = missing=%t err=%v, want missing", missing, err)
	}
	if _, err := os.Stat(dst3); !os.IsNotExist(err) {
		t.Fatalf("cache miss left destination: %v", err)
	}
}

func TestMaterializeShippedFileFailuresLeaveNoPartial(t *testing.T) {
	payload := bytes.Repeat([]byte("x"), 8192)
	parts, digest, size, _ := shippedPartsFixture(t, [][]byte{payload})
	cases := []struct {
		name    string
		f       execution.ShipFile
		fetcher *memoryPartFetcher
	}{
		{
			name: "truncated part",
			f:    execution.ShipFile{Path: "f", Digest: digest, Size: size, Parts: parts},
			fetcher: &memoryPartFetcher{
				parts:    map[string][]byte{parts[0].Digest: payload},
				truncate: 1024,
			},
		},
		{
			name: "fetch error",
			f:    execution.ShipFile{Path: "f", Digest: digest, Size: size, Parts: parts},
			fetcher: &memoryPartFetcher{
				parts:     map[string][]byte{parts[0].Digest: payload},
				failAfter: 1,
			},
		},
		{
			name: "digest mismatch",
			f:    execution.ShipFile{Path: "f", Digest: cachepkg.Digest([]byte("other")), Size: size, Parts: parts},
			fetcher: &memoryPartFetcher{
				parts: map[string][]byte{parts[0].Digest: payload},
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			dst := filepath.Join(dir, "out.bin")
			missing, err := MaterializeFile(dst, tc.f, InputOptions{
				Fetcher:  tc.fetcher,
				NodeName: "worker-1",
			})
			if err == nil || missing {
				t.Fatalf("materialize = missing=%t err=%v, want error", missing, err)
			}
			if _, statErr := os.Stat(dst); !os.IsNotExist(statErr) {
				t.Fatalf("failure left destination: %v", statErr)
			}
			entries, _ := os.ReadDir(dir)
			if len(entries) != 0 {
				t.Fatalf("failure left temp files: %v", entries)
			}
		})
	}
}

func TestMaterializeShippedFileLargeFixtureBoundedMemory(t *testing.T) {
	// 8 MiB fixture split into parts. Materialization must stream through
	// the fixed buffer rather than retaining the whole input.
	partSize := 1 << 20
	partsData := make([][]byte, 0, 8)
	for i := range 8 {
		partsData = append(partsData, bytes.Repeat([]byte{byte('a' + i)}, partSize))
	}
	parts, digest, size, fetcher := shippedPartsFixture(t, partsData)
	dir := t.TempDir()
	dst := filepath.Join(dir, "large.bin")

	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	missing, err := MaterializeFile(dst, execution.ShipFile{
		Path:   "large.bin",
		Digest: digest,
		Size:   size,
		Parts:  parts,
	}, InputOptions{Fetcher: fetcher, NodeName: "worker-1"})
	if err != nil || missing {
		t.Fatalf("large materialize: missing=%t err=%v", missing, err)
	}
	runtime.ReadMemStats(&after)
	allocDelta := after.TotalAlloc - before.TotalAlloc
	if allocDelta > 4<<20 {
		t.Fatalf("materializing %d bytes allocated %d bytes; streaming path should stay bounded", size, allocDelta)
	}
	info, err := os.Stat(dst)
	if err != nil {
		t.Fatal(err)
	}
	if info.Size() != size {
		t.Fatalf("large fixture size = %d, want %d", info.Size(), size)
	}
}
