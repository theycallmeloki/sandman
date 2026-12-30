package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"sandman/internal/execution"
	"sandman/internal/worker"
)

// benchmarkStreamBytes returns the fixture size; default 64 MiB so an
// accidental -bench run stays quick. Set SANDMAN_BENCH_STREAM_BYTES for the
// scaled qualification run (for example 1073741824 for 1 GiB).
func benchmarkStreamBytes() int64 {
	if raw := strings.TrimSpace(os.Getenv("SANDMAN_BENCH_STREAM_BYTES")); raw != "" {
		if n, err := strconv.ParseInt(raw, 10, 64); err == nil && n > 0 {
			return n
		}
	}
	return 64 << 20
}

type benchPatternPart struct {
	offset int64
	size   int64
}

// benchPatternFetcher regenerates each part from the deterministic pattern
// instead of holding the entire fixture in memory.
type benchPatternFetcher struct {
	parts map[string]benchPatternPart
}

func (f *benchPatternFetcher) FetchPart(_ context.Context, digest string, w io.Writer) error {
	part, ok := f.parts[digest]
	if !ok {
		return fmt.Errorf("benchmark part %s not found", digest)
	}
	buf := make([]byte, worker.InputBufferSize)
	for off := int64(0); off < part.size; {
		n := int64(len(buf))
		if part.size-off < n {
			n = part.size - off
		}
		for i := range int(n) {
			buf[i] = patternByte(part.offset + off + int64(i))
		}
		if _, err := w.Write(buf[:n]); err != nil {
			return err
		}
		off += n
	}
	return nil
}

func benchWritePattern(h io.Writer, start, size int64) error {
	buf := make([]byte, worker.InputBufferSize)
	for off := int64(0); off < size; {
		n := int64(len(buf))
		if size-off < n {
			n = size - off
		}
		for i := range int(n) {
			buf[i] = patternByte(start + off + int64(i))
		}
		if _, err := h.Write(buf[:n]); err != nil {
			return err
		}
		off += n
	}
	return nil
}

func readProcStatusKB(field string) int64 {
	b, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return -1
	}
	for _, line := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(line, field+":") {
			fields := strings.Fields(line)
			if len(fields) >= 2 {
				n, _ := strconv.ParseInt(fields[1], 10, 64)
				return n
			}
		}
	}
	return -1
}

// BenchmarkStreamingWorkerMaterialization measures the bounded-memory
// worker input materialization path with a generated large fixture: parts
// are streamed from a fetcher into the destination while SHA-256 and size
// are verified incrementally. The fixture itself is not retained in memory.
func BenchmarkStreamingWorkerMaterialization(b *testing.B) {
	total := benchmarkStreamBytes()
	const partSize = 4 << 20
	count := int((total + partSize - 1) / partSize)
	fetcher := &benchPatternFetcher{parts: map[string]benchPatternPart{}}
	fullHash := sha256.New()
	parts := make([]execution.ShipPart, 0, count)
	for i := range count {
		offset := int64(i) * partSize
		size := int64(partSize)
		if total-offset < size {
			size = total - offset
		}
		partHash := sha256.New()
		if err := benchWritePattern(io.MultiWriter(partHash, fullHash), offset, size); err != nil {
			b.Fatal(err)
		}
		digest := hex.EncodeToString(partHash.Sum(nil))
		fetcher.parts[digest] = benchPatternPart{offset: offset, size: size}
		parts = append(parts, execution.ShipPart{Digest: digest, Size: size})
	}
	fullDigest := hex.EncodeToString(fullHash.Sum(nil))

	b.SetBytes(total)
	b.ResetTimer()
	for b.Loop() {
		dir := b.TempDir()
		dst := filepath.Join(dir, "input.bin")
		runtime.GC()
		var before runtime.MemStats
		runtime.ReadMemStats(&before)
		ioBefore := readProcStatusKB("VmHWM")
		start := time.Now()
		missing, err := worker.MaterializeFile(dst, execution.ShipFile{
			Path:   "input.bin",
			Digest: fullDigest,
			Size:   total,
			Parts:  parts,
		}, worker.InputOptions{Fetcher: fetcher, NodeName: "bench-worker"})
		elapsed := time.Since(start)
		if err != nil || missing {
			b.Fatalf("materialize: missing=%t err=%v", missing, err)
		}
		ioAfter := readProcStatusKB("VmHWM")
		var after runtime.MemStats
		runtime.ReadMemStats(&after)
		info, err := os.Stat(dst)
		if err != nil || info.Size() != total {
			b.Fatalf("materialized size %v, err %v, want %d", info, err, total)
		}
		b.ReportMetric(float64(elapsed.Microseconds())/1000.0, "wall_ms")
		b.ReportMetric(float64(total)/elapsed.Seconds()/(1<<20), "MB/s")
		b.ReportMetric(float64(after.TotalAlloc-before.TotalAlloc)/(1<<20), "alloc_mb")
		if ioBefore >= 0 && ioAfter >= 0 {
			b.ReportMetric(float64(ioAfter-ioBefore)/1024.0, "peak_rss_mb")
		}
		b.ReportMetric(float64(total)/(1<<20), "fixture_mb")
		_ = os.Remove(dst)
	}
}
