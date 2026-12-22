package main

// Transfer qualification fixtures for the 100 GiB large-object and 1M
// small-file workloads.
//
// Both benchmarks run only under `-bench` and are one-shot (`-benchtime=1x`):
// they create and verify realistic state through the production HTTP streaming
// upload/download routes and the real store, then remove it before reporting.
// Smoke mode is bounded (64 MiB object, 1,000 files) and safe for local
// validation; full mode selects the qualification sizes (100 GiB object,
// 1,000,000 files) and is opt-in. The size knobs are documented in
// docs/contributing/benchmarks.md ("Transfer qualification fixtures").
//
// No fixture payload is kept in memory or checked in. The large object is
// generated deterministically block-by-block during the upload and verified by
// an end-to-end SHA-256 (client source, committed object header, streamed
// download); small files are generated deterministically per index so every
// file produces a distinct CAS object. Output metrics include peak process RSS
// (plus the delta across the measured operation), upload/download/wall time,
// per-file latency, on-disk metadata overhead, and explicit cleanup cost and
// residue.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"sandman/client"
)

const (
	qualSmokeLargeObjectBytes = int64(64 << 20)
	qualFullLargeObjectBytes  = int64(100 << 30)
	qualSmokeSmallFiles       = 1_000
	qualFullSmallFiles        = 1_000_000
	qualSmokeSmallFileBytes   = 256
	qualFullSmallFileBytes    = 256
	qualSmokeCommitFiles      = 100
	qualFullCommitFiles       = 1_000

	// qualPatternBlockSize is the deterministic generated-fixture block size.
	qualPatternBlockSize = 4096
	// tmpfsMagic is Linux's TMPFS_MAGIC statfs type.
	qualTmpfsMagic = 0x01021994
	// qualPatternSeed seeds the deterministic block/payload patterns.
	qualPatternSeed = uint64(0x9e3779b97f4a7c15)
)

// qualPatternBase is a fixed pseudo-random block; each generated block copies
// it and stamps the block index into the leading bytes so consecutive blocks
// are distinct and the fixture is never sparse, zero-filled, or repeated.
var qualPatternBase = func() [qualPatternBlockSize]byte {
	var block [qualPatternBlockSize]byte
	x := qualPatternSeed
	for i := range block {
		x ^= x << 13
		x ^= x >> 7
		x ^= x << 17
		block[i] = byte(x)
	}
	return block
}()

func qualFillPatternBlock(dst []byte, idx int64) {
	copy(dst, qualPatternBase[:])
	if len(dst) >= 8 {
		binary.LittleEndian.PutUint64(dst[:8], uint64(idx)^qualPatternSeed)
	}
	if len(dst) >= 16 {
		binary.LittleEndian.PutUint64(dst[8:16], (uint64(idx)*0x9e3779b97f4a7c15)^qualPatternSeed)
	}
}

// qualPatternReader streams total deterministic bytes without retaining the
// fixture in memory. Reads may use any buffer size; the byte at a given offset
// is independent of read boundaries.
type qualPatternReader struct {
	total   int64
	off     int64
	inBlock int
	block   [qualPatternBlockSize]byte
}

func (r *qualPatternReader) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if r.off >= r.total {
		return 0, io.EOF
	}
	n := 0
	for n < len(p) && r.off < r.total {
		if r.inBlock == 0 {
			qualFillPatternBlock(r.block[:], r.off/qualPatternBlockSize)
		}
		avail := qualPatternBlockSize - r.inBlock
		want := len(p) - n
		if want > avail {
			want = avail
		}
		if rem := int(r.total - r.off); want > rem {
			want = rem
		}
		copy(p[n:n+want], r.block[r.inBlock:r.inBlock+want])
		r.inBlock += want
		if r.inBlock == qualPatternBlockSize {
			r.inBlock = 0
		}
		r.off += int64(want)
		n += want
	}
	return n, nil
}

// qualFillSmallFilePayload fills dst with deterministic content unique to idx.
func qualFillSmallFilePayload(dst []byte, idx int) {
	for j := range dst {
		dst[j] = byte((idx*131 + j*17) ^ (idx >> 8))
	}
	if len(dst) >= 8 {
		binary.LittleEndian.PutUint64(dst[:8], uint64(idx)^qualPatternSeed)
	}
}

func qualSmallFilePayload(idx, size int) []byte {
	buf := make([]byte, size)
	qualFillSmallFilePayload(buf, idx)
	return buf
}

func qualIsSHA256Hex(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := range len(s) {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

type qualStorageCapacity struct {
	FreeBytes  int64
	FreeInodes int64
	BlockSize  int64
	Tmpfs      bool
}

func qualReadStorageCapacity(path string) (qualStorageCapacity, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return qualStorageCapacity{}, fmt.Errorf("statfs %s: %w", path, err)
	}
	blockSize := int64(st.Bsize)
	if blockSize <= 0 {
		blockSize = 4096
	}
	return qualStorageCapacity{
		FreeBytes:  int64(st.Bavail) * blockSize,
		FreeInodes: int64(st.Ffree),
		BlockSize:  blockSize,
		Tmpfs:      int64(st.Type) == qualTmpfsMagic,
	}, nil
}

// qualCheckStorageCapacity enforces the fixture's free-space/inode
// prerequisites and fails with actionable guidance instead of partially
// running and hitting ENOSPC. Large fixtures also require a non-tmpfs local
// filesystem unless explicitly overridden (SANDMAN_BENCH_ALLOW_TMPFS=1).
func qualCheckStorageCapacity(cap qualStorageCapacity, needBytes, needInodes int64, allowTmpfs, large bool, label, path string) error {
	if large && cap.Tmpfs && !allowTmpfs {
		return fmt.Errorf("%s requires a local (non-tmpfs) filesystem with >= %d free bytes and >= %d free inodes; %s is tmpfs (set SANDMAN_BENCH_TMPDIR to a qualified filesystem, or SANDMAN_BENCH_ALLOW_TMPFS=1 to override)", label, needBytes, needInodes, path)
	}
	if needBytes > 0 && cap.FreeBytes < needBytes {
		return fmt.Errorf("%s requires >= %d free bytes on %s; available %d (set SANDMAN_BENCH_TMPDIR to a filesystem with enough space)", label, needBytes, path, cap.FreeBytes)
	}
	if needInodes > 0 && cap.FreeInodes < needInodes {
		return fmt.Errorf("%s requires >= %d free inodes on %s; available %d (set SANDMAN_BENCH_TMPDIR to a filesystem with enough inodes)", label, needInodes, path, cap.FreeInodes)
	}
	return nil
}

func qualChooseTempDir(b *testing.B) string {
	b.Helper()
	dir := benchTempDir(b)
	capacity, err := qualReadStorageCapacity(dir)
	if err != nil {
		b.Fatalf("read fixture filesystem capacity: %v", err)
	}
	if capacity.Tmpfs {
		b.Logf("fixture directory %s is on tmpfs (%d free bytes, %d free inodes)", dir, capacity.FreeBytes, capacity.FreeInodes)
	}
	return dir
}

type qualStateStats struct {
	MetadataFiles int
	MetadataBytes int64
	ObjectFiles   int
	ObjectBytes   int64
	StagingFiles  int
	StagingBytes  int64
	TotalFiles    int
	TotalBytes    int64
}

// qualWalkState classifies every regular file under stateRoot. CAS payload
// objects live under repos/.objects/; upload staging lives under
// .tmp-uploads/; everything else (commit records, refs/default markers,
// checkpoints, publication deliveries, operation journals) is metadata.
func qualWalkState(stateRoot string) (qualStateStats, error) {
	var out qualStateStats
	err := filepath.WalkDir(stateRoot, func(path string, de fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if de.IsDir() {
			return nil
		}
		info, ierr := de.Info()
		if ierr != nil {
			return ierr
		}
		rel, rerr := filepath.Rel(stateRoot, path)
		if rerr != nil {
			return rerr
		}
		rel = filepath.ToSlash(rel)
		size := info.Size()
		out.TotalFiles++
		out.TotalBytes += size
		switch {
		case strings.HasPrefix(rel, ".tmp-uploads/"):
			out.StagingFiles++
			out.StagingBytes += size
		case strings.HasPrefix(rel, "repos/.objects/"):
			out.ObjectFiles++
			out.ObjectBytes += size
		default:
			out.MetadataFiles++
			out.MetadataBytes += size
		}
		return nil
	})
	return out, err
}

func qualPeakRSSDeltaMB(before, after benchMemSnapshot) float64 {
	delta := after.PeakRSS - before.PeakRSS
	if delta < 0 {
		delta = 0
	}
	return float64(delta) / (1 << 20)
}

// qualCleanupState removes the benchmark state tree while the timer is stopped
// and verifies no bytes remain. It returns the measured cleanup duration.
func qualCleanupState(b *testing.B, stateRoot string) (time.Duration, int64) {
	b.Helper()
	start := time.Now()
	if err := os.RemoveAll(stateRoot); err != nil {
		b.Fatalf("cleanup %s: %v", stateRoot, err)
	}
	elapsed := time.Since(start)
	var remaining int64
	if _, err := os.Stat(stateRoot); err == nil {
		stats, werr := qualWalkState(stateRoot)
		if werr != nil {
			b.Fatalf("verify cleanup %s: %v", stateRoot, werr)
		}
		remaining = stats.TotalBytes
	} else if !os.IsNotExist(err) {
		b.Fatalf("verify cleanup %s: %v", stateRoot, err)
	}
	if remaining != 0 {
		b.Fatalf("cleanup left %d bytes under %s", remaining, stateRoot)
	}
	return elapsed, remaining
}

func qualStartServer(b *testing.B, state string) (*daemon, *httptest.Server, *client.Client) {
	b.Helper()
	d := newBenchDaemon(state)
	srv := httptest.NewServer(d.apiHandler())
	b.Cleanup(srv.Close)
	c := client.New(strings.TrimPrefix(srv.URL, "http://"))
	return d, srv, c
}

// BenchmarkLargeObjectTransfer exercises the production bounded-memory upload
// and download path for one large generated object:
//
//   - client.StreamUpload -> PUT /api/v1/commits/{id}/files/{path} streaming
//     handler -> staged temp file -> atomic CAS rename -> commit finish;
//   - a raw streaming GET /api/v1/commits/{id}/files/{path} read into a
//     SHA-256 verifier (the server route streams all CAS parts with a fixed
//     buffer).
//
// Smoke mode transfers 64 MiB; full mode transfers 100 GiB
// (107,374,182,400 bytes), opt-in via -bench and mode=full or
// SANDMAN_BENCH_LARGE_OBJECT_BYTES. It requires free space >= payload + 5% +
// 256 MiB and a non-tmpfs filesystem for large runs (see docs/contributing/benchmarks.md).
// The generated source is streamed on demand, so process memory stays bounded
// independently of the object size. Requires -benchtime=1x.
func BenchmarkLargeObjectTransfer(b *testing.B) {
	cfg := newBenchConfig(b)
	total := cfg.int64(b, "LARGE_OBJECT_BYTES", qualSmokeLargeObjectBytes, qualFullLargeObjectBytes)
	if total < 1 {
		b.Fatal("SANDMAN_BENCH_LARGE_OBJECT_BYTES must be positive")
	}
	if b.N != 1 {
		b.Fatalf("BenchmarkLargeObjectTransfer is one-shot and requires -benchtime=1x (b.N=%d)", b.N)
	}

	setupStart := time.Now()
	stateRoot := qualChooseTempDir(b)
	capacity, err := qualReadStorageCapacity(stateRoot)
	if err != nil {
		b.Fatalf("read storage capacity: %v", err)
	}
	needBytes := total + total/20 + (256 << 20)
	allowTmpfs := strings.TrimSpace(os.Getenv("SANDMAN_BENCH_ALLOW_TMPFS")) == "1"
	if err := qualCheckStorageCapacity(capacity, needBytes, 1024, allowTmpfs, total >= 1<<30,
		fmt.Sprintf("large-object transfer fixture (%d bytes)", total), stateRoot); err != nil {
		b.Fatal(err)
	}
	_, srv, c := qualStartServer(b, stateRoot)
	dlClient := &http.Client{
		Transport: &http.Transport{DisableCompression: true},
		Timeout:   0,
	}
	b.Cleanup(dlClient.CloseIdleConnections)
	setup := fixtureStats{Files: 1, Bytes: total, Setup: time.Since(setupStart)}

	b.ReportAllocs()
	b.ResetTimer()
	memBefore := readBenchMem()

	const repo = "bench-large-object"
	const branch = "master"
	const objPath = "blob.bin"

	iterStart := time.Now()
	if err := c.CreateRepo(repo); err != nil {
		b.Fatalf("create repo: %v", err)
	}
	adminStart := time.Now()
	cm, err := c.StartCommit(repo, branch, "")
	if err != nil {
		b.Fatalf("start commit: %v", err)
	}
	startDur := time.Since(adminStart)

	uploadHash := sha256.New()
	uploadStart := time.Now()
	upload := &client.StreamUploadOptions{Size: &total}
	res, err := c.StreamUpload(cm.ID, objPath, io.TeeReader(&qualPatternReader{total: total}, uploadHash), upload)
	uploadDur := time.Since(uploadStart)
	if err != nil {
		b.Fatalf("upload %d bytes: %v", total, err)
	}
	clientSHA := hex.EncodeToString(uploadHash.Sum(nil))
	if res.Size != total {
		b.Fatalf("upload reported size %d, want %d", res.Size, total)
	}
	if res.SHA256 != clientSHA {
		b.Fatalf("server sha256 %q != client streamed sha256 %q", res.SHA256, clientSHA)
	}

	adminStart = time.Now()
	finished, err := c.FinishCommit(cm.ID, "", false)
	finishDur := time.Since(adminStart)
	if err != nil {
		b.Fatalf("finish commit: %v", err)
	}
	if !finished.Finished || finished.ID != cm.ID {
		b.Fatalf("finish commit returned finished=%t id=%q, want true/%q", finished.Finished, finished.ID, cm.ID)
	}

	downloadStart := time.Now()
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet,
		fmt.Sprintf("%s/api/v1/commits/%s/files/%s", srv.URL, cm.ID, objPath), nil)
	if err != nil {
		b.Fatalf("build download request: %v", err)
	}
	resp, err := dlClient.Do(req)
	if err != nil {
		b.Fatalf("download request: %v", err)
	}
	downloadHash := sha256.New()
	downloadBuf := make([]byte, 1<<20)
	downloaded, copyErr := io.CopyBuffer(downloadHash, resp.Body, downloadBuf)
	closeErr := resp.Body.Close()
	if copyErr != nil {
		b.Fatalf("stream download: %v", copyErr)
	}
	if closeErr != nil {
		b.Fatalf("close download body: %v", closeErr)
	}
	downloadDur := time.Since(downloadStart)
	if resp.StatusCode != http.StatusOK {
		b.Fatalf("download status %d, want 200", resp.StatusCode)
	}
	if downloaded != total {
		b.Fatalf("downloaded %d bytes, want %d", downloaded, total)
	}
	downloadSHA := hex.EncodeToString(downloadHash.Sum(nil))
	if downloadSHA != clientSHA {
		b.Fatalf("downloaded sha256 %q != uploaded %q", downloadSHA, clientSHA)
	}
	wall := time.Since(iterStart)
	memAfter := readBenchMem()
	b.StopTimer()

	stats, err := qualWalkState(stateRoot)
	if err != nil {
		b.Fatalf("walk state: %v", err)
	}
	if stats.ObjectFiles != 1 || stats.ObjectBytes != total {
		b.Fatalf("stored objects = %d files / %d bytes, want 1 / %d", stats.ObjectFiles, stats.ObjectBytes, total)
	}
	if stats.StagingFiles != 0 {
		b.Fatalf("staging left %d file(s) / %d bytes after successful transfer", stats.StagingFiles, stats.StagingBytes)
	}
	if stats.MetadataFiles < 1 || stats.MetadataBytes < 1 {
		b.Fatalf("transfer produced no durable metadata: files=%d bytes=%d", stats.MetadataFiles, stats.MetadataBytes)
	}
	cleanupDur, cleanupRemaining := qualCleanupState(b, stateRoot)

	transferDur := uploadDur + downloadDur
	extra := map[string]float64{
		"transfer_bytes":            float64(total),
		"transfer_mb":               float64(total) / (1 << 20),
		"object_bytes":              float64(stats.ObjectBytes),
		"object_files":              float64(stats.ObjectFiles),
		"upload_ms":                 uploadDur.Seconds() * 1000,
		"download_ms":               downloadDur.Seconds() * 1000,
		"transfer_ms":               transferDur.Seconds() * 1000,
		"start_ms":                  startDur.Seconds() * 1000,
		"finish_ms":                 finishDur.Seconds() * 1000,
		"metadata_files":            float64(stats.MetadataFiles),
		"metadata_bytes":            float64(stats.MetadataBytes),
		"metadata_mb":               float64(stats.MetadataBytes) / (1 << 20),
		"metadata_bytes_per_object": float64(stats.MetadataBytes),
		"metadata_ratio_pct":        float64(stats.MetadataBytes) / float64(total) * 100,
		"total_state_files":         float64(stats.TotalFiles),
		"total_state_bytes":         float64(stats.TotalBytes),
		"staging_residue_files":     float64(stats.StagingFiles),
		"staging_residue_bytes":     float64(stats.StagingBytes),
		"throughput_mb_s":           float64(total) / wall.Seconds() / (1 << 20),
		"upload_throughput_mb_s":    float64(total) / uploadDur.Seconds() / (1 << 20),
		"download_throughput_mb_s":  float64(total) / downloadDur.Seconds() / (1 << 20),
		"peak_rss_delta_mb":         qualPeakRSSDeltaMB(memBefore, memAfter),
		"cleanup_ms":                cleanupDur.Seconds() * 1000,
		"cleanup_remaining_bytes":   float64(cleanupRemaining),
		"verified_bytes":            float64(downloaded),
		"repositories":              1,
		"commits":                   1,
	}
	reportBenchMetrics(b, wall, setup, memBefore, memAfter, extra)
}

type qualSampleFile struct {
	idx      int
	commitID string
	path     string
}

// BenchmarkSmallFileTransfer uploads a generated tree of small files through
// the production streaming upload route into the real store and verifies the
// resulting objects and metadata overhead.
//
// Smoke mode transfers 1,000 files of 256 B (10 revisions of 100 files); full
// mode transfers 1,000,000 files of 256 B (1,000 revisions of 1,000 files),
// opt-in via -bench and mode=full or SANDMAN_BENCH_SMALL_FILES. Each batch is
// written into its own repository revision through
// client.CreateRepo/StartCommit/StreamUpload/FinishCommit so the fixture
// exercises real HTTP and store persistence without cross-revision view /
// checkpoint amplification. Requires -benchtime=1x and a filesystem with
// enough free bytes and inodes (1.25x the file count plus overhead; tmpfs is
// usually too small for the full 1M-file run).
func BenchmarkSmallFileTransfer(b *testing.B) {
	cfg := newBenchConfig(b)
	files := cfg.int(b, "SMALL_FILES", qualSmokeSmallFiles, qualFullSmallFiles)
	fileBytes := cfg.int(b, "SMALL_FILE_BYTES", qualSmokeSmallFileBytes, qualFullSmallFileBytes)
	batchFiles := cfg.int(b, "SMALL_FILE_COMMIT_FILES", qualSmokeCommitFiles, qualFullCommitFiles)
	if files < 1 {
		b.Fatal("SANDMAN_BENCH_SMALL_FILES must be positive")
	}
	if fileBytes < 1 {
		b.Fatal("SANDMAN_BENCH_SMALL_FILE_BYTES must be positive")
	}
	if batchFiles < 1 {
		b.Fatal("SANDMAN_BENCH_SMALL_FILE_COMMIT_FILES must be positive")
	}
	if b.N != 1 {
		b.Fatalf("BenchmarkSmallFileTransfer is one-shot and requires -benchtime=1x (b.N=%d)", b.N)
	}
	batches := (files + batchFiles - 1) / batchFiles
	payloadBytes := int64(files) * int64(fileBytes)

	setupStart := time.Now()
	stateRoot := qualChooseTempDir(b)
	capacity, err := qualReadStorageCapacity(stateRoot)
	if err != nil {
		b.Fatalf("read storage capacity: %v", err)
	}
	blockSize := capacity.BlockSize
	if blockSize < 4096 {
		blockSize = 4096
	}
	// Per-file objects occupy at least one filesystem block; commit records,
	// refs, deliveries, and repo directories add metadata. Keep margins
	// generous and fail with guidance before writing anything.
	needBytes := int64(files)*blockSize + int64(files)*512 + int64(batches)*4096 + (256 << 20)
	needInodes := int64(files) + int64(files)/4 + int64(batches)*8 + 4096
	allowTmpfs := strings.TrimSpace(os.Getenv("SANDMAN_BENCH_ALLOW_TMPFS")) == "1"
	if err := qualCheckStorageCapacity(capacity, needBytes, needInodes, allowTmpfs, files >= 100_000,
		fmt.Sprintf("small-file transfer fixture (%d files)", files), stateRoot); err != nil {
		b.Fatal(err)
	}
	_, _, c := qualStartServer(b, stateRoot)
	setup := fixtureStats{Files: files, Bytes: payloadBytes, Setup: time.Since(setupStart)}

	sampleIndexes := map[int]bool{
		0:         true,
		files / 2: true,
		files - 1: true,
	}
	stride := files / 16
	if stride < 1 {
		stride = 1
	}
	for i := stride; i < files; i += stride {
		sampleIndexes[i] = true
	}
	samples := make([]qualSampleFile, 0, len(sampleIndexes))

	b.ReportAllocs()
	b.ResetTimer()
	memBefore := readBenchMem()

	iterStart := time.Now()
	var uploadDur, adminDur time.Duration
	perFileLat := make([]time.Duration, 0, files)
	payloadBuf := make([]byte, fileBytes)
	var verifiedBytes int64
	for batch := 0; batch < batches; batch++ {
		repo := fmt.Sprintf("bench-small-%06d", batch)
		adminStart := time.Now()
		if err := c.CreateRepo(repo); err != nil {
			b.Fatalf("batch %d create repo: %v", batch, err)
		}
		cm, err := c.StartCommit(repo, "master", "")
		adminDur += time.Since(adminStart)
		if err != nil {
			b.Fatalf("batch %d start commit: %v", batch, err)
		}
		first := batch * batchFiles
		last := first + batchFiles
		if last > files {
			last = files
		}
		for i := first; i < last; i++ {
			qualFillSmallFilePayload(payloadBuf, i)
			p := fmt.Sprintf("d%04d/file-%07d.dat", i/256, i)
			size := int64(fileBytes)
			upStart := time.Now()
			res, err := c.StreamUpload(cm.ID, p, bytes.NewReader(payloadBuf), &client.StreamUploadOptions{Size: &size})
			dur := time.Since(upStart)
			if err != nil {
				b.Fatalf("file %d upload: %v", i, err)
			}
			if res.Size != size {
				b.Fatalf("file %d reported size %d, want %d", i, res.Size, fileBytes)
			}
			if !qualIsSHA256Hex(res.SHA256) {
				b.Fatalf("file %d reported invalid sha256 %q", i, res.SHA256)
			}
			uploadDur += dur
			perFileLat = append(perFileLat, dur)
			if sampleIndexes[i] {
				samples = append(samples, qualSampleFile{idx: i, commitID: cm.ID, path: p})
			}
		}
		adminStart = time.Now()
		finished, err := c.FinishCommit(cm.ID, "", false)
		adminDur += time.Since(adminStart)
		if err != nil {
			b.Fatalf("batch %d finish commit: %v", batch, err)
		}
		if !finished.Finished || finished.ID != cm.ID {
			b.Fatalf("batch %d finish returned finished=%t id=%q", batch, finished.Finished, finished.ID)
		}
	}
	wall := time.Since(iterStart)
	memAfter := readBenchMem()
	b.StopTimer()

	stats, err := qualWalkState(stateRoot)
	if err != nil {
		b.Fatalf("walk state: %v", err)
	}
	expectedObjects := files
	if stats.ObjectFiles != expectedObjects || stats.ObjectBytes != payloadBytes {
		b.Fatalf("stored objects = %d files / %d bytes, want %d / %d", stats.ObjectFiles, stats.ObjectBytes, expectedObjects, payloadBytes)
	}
	if stats.StagingFiles != 0 {
		b.Fatalf("staging left %d file(s) / %d bytes after successful transfer", stats.StagingFiles, stats.StagingBytes)
	}
	if stats.MetadataFiles < batches || stats.MetadataBytes < 1 {
		b.Fatalf("small-file transfer metadata = %d files / %d bytes, want >= %d files", stats.MetadataFiles, stats.MetadataBytes, batches)
	}
	if len(samples) == 0 {
		b.Fatal("small-file transfer collected no verification samples")
	}
	for _, sample := range samples {
		got, err := c.GetFile(sample.commitID, sample.path)
		if err != nil {
			b.Fatalf("verify sample file %d: %v", sample.idx, err)
		}
		want := qualSmallFilePayload(sample.idx, fileBytes)
		if !bytes.Equal(got, want) {
			b.Fatalf("sample file %d content mismatch (got %d bytes, want %d)", sample.idx, len(got), len(want))
		}
		verifiedBytes += int64(len(got))
	}
	cleanupDur, cleanupRemaining := qualCleanupState(b, stateRoot)

	_, p50, p95, p99, maxMs := benchDurationStats(perFileLat)
	extra := map[string]float64{
		"files":                   float64(files),
		"small_file_bytes":        float64(fileBytes),
		"payload_bytes":           float64(payloadBytes),
		"payload_mb":              float64(payloadBytes) / (1 << 20),
		"batches":                 float64(batches),
		"repositories":            float64(batches),
		"commits":                 float64(batches),
		"files_per_commit":        float64(batchFiles),
		"upload_ms":               uploadDur.Seconds() * 1000,
		"admin_ms":                adminDur.Seconds() * 1000,
		"upload_latency_p50_ms":   p50,
		"upload_latency_p95_ms":   p95,
		"upload_latency_p99_ms":   p99,
		"upload_latency_max_ms":   maxMs,
		"throughput_mb_s":         float64(payloadBytes) / wall.Seconds() / (1 << 20),
		"files_per_second":        float64(files) / wall.Seconds(),
		"object_files":            float64(stats.ObjectFiles),
		"object_bytes":            float64(stats.ObjectBytes),
		"metadata_files":          float64(stats.MetadataFiles),
		"metadata_bytes":          float64(stats.MetadataBytes),
		"metadata_mb":             float64(stats.MetadataBytes) / (1 << 20),
		"metadata_bytes_per_file": float64(stats.MetadataBytes) / float64(files),
		"metadata_ratio_pct":      float64(stats.MetadataBytes) / float64(payloadBytes) * 100,
		"total_state_files":       float64(stats.TotalFiles),
		"total_state_bytes":       float64(stats.TotalBytes),
		"staging_residue_files":   float64(stats.StagingFiles),
		"staging_residue_bytes":   float64(stats.StagingBytes),
		"peak_rss_delta_mb":       qualPeakRSSDeltaMB(memBefore, memAfter),
		"cleanup_ms":              cleanupDur.Seconds() * 1000,
		"cleanup_remaining_bytes": float64(cleanupRemaining),
		"verified_bytes":          float64(verifiedBytes),
		"verified_samples":        float64(len(samples)),
	}
	reportBenchMetrics(b, wall, setup, memBefore, memAfter, extra)
}
