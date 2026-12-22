package main

// Reproducible benchmark harness for operational trust and concurrency work.
//
// Nothing in this file (or the other *_bench_test.go files) runs during a
// routine `go test .`: Go only executes Benchmark* functions with -bench.
// Fixtures are generated deterministically under a temporary directory from
// the index of each object, so no large state is checked in.
//
// Mode selection:
//   SANDMAN_BENCH_MODE=smoke (default) or full.
//   SANDMAN_BENCH_<KNOB> overrides an individual fixture size (see
//   docs/contributing/benchmarks.md) for release-review or custom scaling runs.
//
// Every benchmark reports the operation time (op_ms), fixture generation
// cost (setup_ms), fixture payload size (fixture_mb/files, which are
// generated, not measured transfer), peak process RSS, heap allocation delta
// during the measured operation, process CPU time where the platform exposes
// it (cpu_ms/cpu_user_ms/cpu_sys_ms/cpu_pct), procfs I/O counters where
// available (disk_write_bytes from /proc/self/io write_bytes,
// write_syscall_bytes from wchar), and an estimated cost in USD using
// SANDMAN_BENCH_COST_PER_HOUR (default 0.50 USD/hour; a documented reference
// rate, not a provider quote). When SANDMAN_BENCH_METRICS_FILE is set, every
// report is also appended as one JSON line for structured baseline capture.

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"sandman/internal/publication"
	"sandman/internal/store"
)

const (
	benchModeSmoke = "smoke"
	benchModeFull  = "full"

	defaultBenchCostPerHour = 0.50
)

type benchConfig struct {
	Mode string
}

func newBenchConfig(b *testing.B) benchConfig {
	b.Helper()
	mode := strings.ToLower(strings.TrimSpace(os.Getenv("SANDMAN_BENCH_MODE")))
	if mode == "" {
		mode = benchModeSmoke
	}
	if mode != benchModeSmoke && mode != benchModeFull {
		b.Fatalf("SANDMAN_BENCH_MODE=%q: want %q or %q", mode, benchModeSmoke, benchModeFull)
	}
	return benchConfig{Mode: mode}
}

func (c benchConfig) full() bool { return c.Mode == benchModeFull }

// int returns the smoke or full default, unless SANDMAN_BENCH_<ENVNAME>
// overrides it. A zero/negative override is rejected.
func (c benchConfig) int(b *testing.B, envName string, smoke, full int) int {
	b.Helper()
	if raw := strings.TrimSpace(os.Getenv("SANDMAN_BENCH_" + envName)); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil || v < 0 {
			b.Fatalf("SANDMAN_BENCH_%s=%q: want a non-negative integer", envName, raw)
		}
		return v
	}
	if c.full() {
		return full
	}
	return smoke
}

// int64 is int with a 64-bit result for byte/transfer sizes that exceed a
// 32-bit int on small architectures.
func (c benchConfig) int64(b *testing.B, envName string, smoke, full int64) int64 {
	b.Helper()
	if raw := strings.TrimSpace(os.Getenv("SANDMAN_BENCH_" + envName)); raw != "" {
		v, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || v < 0 {
			b.Fatalf("SANDMAN_BENCH_%s=%q: want a non-negative 64-bit integer", envName, raw)
		}
		return v
	}
	if c.full() {
		return full
	}
	return smoke
}

// benchTempDir creates a fixture directory under SANDMAN_BENCH_TMPDIR when
// set, or b.TempDir() by default. Full-mode retention needs ~3M inodes for
// 1M terminal job directories; /tmp is often a small-inode tmpfs, so the
// full-mode script points SANDMAN_BENCH_TMPDIR at a temporary directory on
// the repository's filesystem and cleans it up on exit.
func benchTempDir(b *testing.B) string {
	b.Helper()
	root := strings.TrimSpace(os.Getenv("SANDMAN_BENCH_TMPDIR"))
	if root == "" {
		return b.TempDir()
	}
	if err := os.MkdirAll(root, 0o755); err != nil {
		b.Fatalf("create SANDMAN_BENCH_TMPDIR %s: %v", root, err)
	}
	dir, err := os.MkdirTemp(root, "sandman-bench-")
	if err != nil {
		b.Fatalf("create benchmark temp dir under %s: %v", root, err)
	}
	b.Cleanup(func() {
		if err := os.RemoveAll(dir); err != nil {
			b.Logf("cleanup benchmark temp dir %s: %v", dir, err)
		}
	})
	return dir
}

func benchWorkers() int {
	n := runtime.NumCPU()
	if n > 16 {
		n = 16
	}
	if n < 1 {
		n = 1
	}
	return n
}

func runParallel(n, workers int, fn func(i int) error) error {
	if n <= 0 {
		return nil
	}
	if workers < 1 {
		workers = 1
	}
	if workers > n {
		workers = n
	}
	var next atomic.Int64
	var mu sync.Mutex
	var firstErr error
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				i := int(next.Add(1) - 1)
				if i >= n {
					return
				}
				if err := fn(i); err != nil {
					mu.Lock()
					if firstErr == nil {
						firstErr = fmt.Errorf("fixture item %d: %w", i, err)
					}
					mu.Unlock()
					return
				}
			}
		}()
	}
	wg.Wait()
	return firstErr
}

// fixtureStats records what was generated (as opposed to what the measured
// operation read or wrote). Bytes is the intended payload volume; record
// metadata and filesystem allocation are not included.
type fixtureStats struct {
	Files int
	Bytes int64
	Setup time.Duration
}

func benchPayload(seed, size int) []byte {
	if size < 0 {
		size = 0
	}
	out := make([]byte, size)
	if size == 0 {
		return out
	}
	pattern := fmt.Sprintf("sandman-bench-%08d|", seed)
	for off := 0; off < size; {
		off += copy(out[off:], pattern)
	}
	return out
}

type benchProcIO struct {
	Available  bool
	ReadBytes  int64 // storage layer bytes read (/proc/self/io read_bytes)
	WriteBytes int64 // storage layer bytes written (/proc/self/io write_bytes)
	Rchar      int64 // characters read via read syscalls
	Wchar      int64 // characters written via write syscalls
}

func readBenchProcIO() benchProcIO {
	data, err := os.ReadFile("/proc/self/io")
	if err != nil {
		return benchProcIO{}
	}
	out := benchProcIO{Available: true}
	for _, line := range strings.Split(string(data), "\n") {
		key, raw, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		v, perr := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
		if perr != nil {
			continue
		}
		switch key {
		case "read_bytes":
			out.ReadBytes = v
		case "write_bytes":
			out.WriteBytes = v
		case "rchar":
			out.Rchar = v
		case "wchar":
			out.Wchar = v
		}
	}
	return out
}

type benchMemSnapshot struct {
	TotalAlloc uint64
	HeapAlloc  uint64
	PeakRSS    int64
	CPUUser    time.Duration
	CPUSys     time.Duration
	HasCPU     bool
	IO         benchProcIO
}

func readBenchMem() benchMemSnapshot {
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	user, sys, cpuOK := readProcessCPUTime()
	return benchMemSnapshot{
		TotalAlloc: ms.TotalAlloc,
		HeapAlloc:  ms.HeapAlloc,
		PeakRSS:    readPeakRSSBytes(),
		CPUUser:    user,
		CPUSys:     sys,
		HasCPU:     cpuOK,
		IO:         readBenchProcIO(),
	}
}

// readPeakRSSBytes reads VmHWM from /proc/self/status; on other platforms
// (or unreadable procfs) it falls back to the Go runtime's Sys footprint.
func readPeakRSSBytes() int64 {
	if data, err := os.ReadFile("/proc/self/status"); err == nil {
		for _, line := range strings.Split(string(data), "\n") {
			if !strings.HasPrefix(line, "VmHWM:") {
				continue
			}
			fields := strings.Fields(line)
			if len(fields) >= 2 {
				if kb, perr := strconv.ParseInt(fields[1], 10, 64); perr == nil {
					return kb * 1024
				}
			}
		}
	}
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	if ms.Sys > 1<<62 {
		return 1 << 62
	}
	return int64(ms.Sys)
}

func benchCostPerHour() float64 {
	raw := strings.TrimSpace(os.Getenv("SANDMAN_BENCH_COST_PER_HOUR"))
	if raw == "" {
		return defaultBenchCostPerHour
	}
	v, err := strconv.ParseFloat(raw, 64)
	if err != nil || v < 0 {
		return defaultBenchCostPerHour
	}
	return v
}

// benchMetricsSinkMu serializes appends when SANDMAN_BENCH_METRICS_FILE is
// configured (sub-benchmarks may report from parallel/sequential contexts).
var benchMetricsSinkMu sync.Mutex

// benchMetricsRecord is the JSONL schema written when
// SANDMAN_BENCH_METRICS_FILE is set.
type benchMetricsRecord struct {
	SchemaVersion int                `json:"schemaVersion"`
	Benchmark     string             `json:"benchmark"`
	Mode          string             `json:"mode"`
	RecordedAt    string             `json:"recordedAt"`
	Metrics       map[string]float64 `json:"metrics"`
}

func appendBenchMetricsJSON(name string, metrics map[string]float64) error {
	path := strings.TrimSpace(os.Getenv("SANDMAN_BENCH_METRICS_FILE"))
	if path == "" {
		return nil
	}
	mode := strings.ToLower(strings.TrimSpace(os.Getenv("SANDMAN_BENCH_MODE")))
	if mode == "" {
		mode = benchModeSmoke
	}
	rec := benchMetricsRecord{
		SchemaVersion: 1,
		Benchmark:     name,
		Mode:          mode,
		RecordedAt:    time.Now().UTC().Format(time.RFC3339Nano),
		Metrics:       metrics,
	}
	line, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	line = append(line, '\n')
	benchMetricsSinkMu.Lock()
	defer benchMetricsSinkMu.Unlock()
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	if _, err := f.Write(line); err != nil {
		return err
	}
	return f.Sync()
}

// benchLatencyExtra adds p50/p95/p99/max latency metrics (milliseconds) under
// prefix (e.g. "latency_" or "refresh_"). Percentiles use the same sorted
// nearest-index method as the concurrent-publication benchmark.
func benchLatencyExtra(prefix string, durations []time.Duration, extra map[string]float64) {
	_, p50, p95, p99, maxMs := benchDurationStats(durations)
	extra[prefix+"p50_ms"] = p50
	extra[prefix+"p95_ms"] = p95
	extra[prefix+"p99_ms"] = p99
	extra[prefix+"max_ms"] = maxMs
}

// reportBenchMetrics reports a benchmark's time, memory, CPU, I/O,
// generated-fixture, and cost metrics. wall is the total measured operation
// time across b.N iterations; setup is excluded.
func reportBenchMetrics(b *testing.B, wall time.Duration, fixture fixtureStats, before, after benchMemSnapshot, extra map[string]float64) {
	b.Helper()
	iters := float64(b.N)
	if iters < 1 {
		iters = 1
	}
	rate := benchCostPerHour()
	allocDelta := uint64(0)
	if after.TotalAlloc >= before.TotalAlloc {
		allocDelta = after.TotalAlloc - before.TotalAlloc
	}
	metrics := map[string]float64{
		"op_ms":                wall.Seconds() * 1000 / iters,
		"wall_ms":              wall.Seconds() * 1000,
		"iterations":           iters,
		"setup_ms":             fixture.Setup.Seconds() * 1000,
		"fixture_files":        float64(fixture.Files),
		"fixture_mb":           float64(fixture.Bytes) / (1 << 20),
		"op_alloc_mb":          float64(allocDelta) / float64(iters) / (1 << 20),
		"heap_mb":              float64(after.HeapAlloc) / (1 << 20),
		"peak_rss_mb":          float64(after.PeakRSS) / (1 << 20),
		"cost_usd":             wall.Seconds() * rate / 3600,
		"cost_rate_usd_per_hr": rate,
	}
	if before.HasCPU && after.HasCPU {
		userDelta := after.CPUUser - before.CPUUser
		sysDelta := after.CPUSys - before.CPUSys
		if userDelta < 0 {
			userDelta = 0
		}
		if sysDelta < 0 {
			sysDelta = 0
		}
		total := userDelta + sysDelta
		metrics["cpu_ms"] = total.Seconds() * 1000 / iters
		metrics["cpu_user_ms"] = userDelta.Seconds() * 1000 / iters
		metrics["cpu_sys_ms"] = sysDelta.Seconds() * 1000 / iters
		if wall > 0 {
			metrics["cpu_pct"] = total.Seconds() / wall.Seconds() * 100
		}
	}
	if before.IO.Available && after.IO.Available {
		writeDelta := after.IO.WriteBytes - before.IO.WriteBytes
		wcharDelta := after.IO.Wchar - before.IO.Wchar
		rcharDelta := after.IO.Rchar - before.IO.Rchar
		if writeDelta < 0 {
			writeDelta = 0
		}
		if wcharDelta < 0 {
			wcharDelta = 0
		}
		if rcharDelta < 0 {
			rcharDelta = 0
		}
		metrics["disk_write_bytes"] = float64(writeDelta) / iters
		metrics["disk_write_mb"] = float64(writeDelta) / iters / (1 << 20)
		metrics["write_syscall_bytes"] = float64(wcharDelta) / iters
		metrics["read_syscall_bytes"] = float64(rcharDelta) / iters
	}
	for k, v := range extra {
		metrics[k] = v
	}
	keys := make([]string, 0, len(metrics))
	for k := range metrics {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		b.ReportMetric(metrics[k], k)
	}
	if err := appendBenchMetricsJSON(b.Name(), metrics); err != nil {
		b.Fatalf("write SANDMAN_BENCH_METRICS_FILE: %v", err)
	}
}

// ---- fixture generators ----

// generateBenchJobs writes n completed job directories under <state>/jobs,
// each with a deterministic terminal job.json (and optional output commit).
func generateBenchJobs(b *testing.B, state string, n int, withOutput bool) fixtureStats {
	b.Helper()
	start := time.Now()
	jobsDir := filepath.Join(state, "jobs")
	if err := os.MkdirAll(jobsDir, 0o755); err != nil {
		b.Fatalf("create jobs dir: %v", err)
	}
	var bytesWritten atomic.Int64
	err := runParallel(n, benchWorkers(), func(i int) error {
		id := fmt.Sprintf("bench-job-%07d", i)
		dir := filepath.Join(jobsDir, id)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
		output := ""
		if withOutput {
			output = fmt.Sprintf(`,"outputCommit":"%016x"`, i+1)
		}
		body := fmt.Sprintf(`{"id":%q,"pipeline":"bench-pipeline","state":"success","started":"2020-01-01T00:00:00Z","finished":"2020-01-01T00:00:01Z"%s}`, id, output)
		if err := os.WriteFile(filepath.Join(dir, "job.json"), []byte(body), 0o644); err != nil {
			return err
		}
		bytesWritten.Add(int64(len(body)))
		return nil
	})
	if err != nil {
		b.Fatalf("generate %d jobs: %v", n, err)
	}
	return fixtureStats{Files: n, Bytes: bytesWritten.Load(), Setup: time.Since(start)}
}

// generatePublicationDeliveries writes completedCount delivered records and
// pendingCount pending records (backed by finished commits on one branch) in
// the daemon delivery journal at <state>/deliveries.
func generatePublicationDeliveries(b *testing.B, state string, completedCount, pendingCount int) (fixtureStats, []string, func()) {
	b.Helper()
	start := time.Now()
	deliveriesDir := filepath.Join(state, "deliveries")
	if err := os.MkdirAll(deliveriesDir, 0o755); err != nil {
		b.Fatalf("create deliveries dir: %v", err)
	}
	var bytesWritten atomic.Int64
	err := runParallel(completedCount, benchWorkers(), func(i int) error {
		repo := fmt.Sprintf("bench-completed-%02d", i%16)
		branch := "master"
		commitID := fmt.Sprintf("%016x", i+1)
		key := publication.Key(repo, branch, commitID)
		rec := publication.Record{
			Key:        key,
			CommitID:   commitID,
			Repo:       repo,
			Branch:     branch,
			Notify:     true,
			State:      publication.StateDelivered,
			CreatedAt:  "2020-01-01T00:00:00Z",
			FinishedAt: "2020-01-01T00:00:01Z",
		}
		body, merr := json.Marshal(rec)
		if merr != nil {
			return merr
		}
		if werr := os.WriteFile(filepath.Join(deliveriesDir, key+".json"), body, 0o644); werr != nil {
			return werr
		}
		bytesWritten.Add(int64(len(body)))
		return nil
	})
	if err != nil {
		b.Fatalf("generate %d completed deliveries: %v", completedCount, err)
	}

	// Pending deliveries need real finished commits on the branch so startup
	// reconciliation verifies the branch head and delivers them exactly once.
	const pendingRepo = "bench-pub-pending"
	const pendingBranch = "master"
	commitsDir := filepath.Join(state, "repos", pendingRepo, "commits")
	refsDir := filepath.Join(state, "repos", pendingRepo, "refs")
	if err := os.MkdirAll(commitsDir, 0o755); err != nil {
		b.Fatalf("create pending repo commits: %v", err)
	}
	if err := os.MkdirAll(refsDir, 0o755); err != nil {
		b.Fatalf("create pending repo refs: %v", err)
	}
	pendingKeys := make([]string, 0, pendingCount)
	pendingBodies := make(map[string][]byte, pendingCount)
	parent := ""
	for i := 0; i < pendingCount; i++ {
		commitID := fmt.Sprintf("feed%012x", i+1)
		body := fmt.Sprintf(`{"id":%q,"repo":%q,"branch":%q,"parentId":%q,"started":true,"createdAt":"2020-01-01T00:00:00Z","finished":true}`, commitID, pendingRepo, pendingBranch, parent)
		if err := os.WriteFile(filepath.Join(commitsDir, commitID+".json"), []byte(body), 0o644); err != nil {
			b.Fatalf("write pending commit %d: %v", i, err)
		}
		bytesWritten.Add(int64(len(body)))
		parent = commitID
		key := publication.Key(pendingRepo, pendingBranch, commitID)
		rec := publication.Record{
			Key:       key,
			CommitID:  commitID,
			Repo:      pendingRepo,
			Branch:    pendingBranch,
			Notify:    true,
			State:     publication.StatePending,
			CreatedAt: "2020-01-01T00:00:00Z",
		}
		recBody, merr := json.Marshal(rec)
		if merr != nil {
			b.Fatalf("encode pending delivery %d: %v", i, merr)
		}
		if err := os.WriteFile(filepath.Join(deliveriesDir, key+".json"), recBody, 0o644); err != nil {
			b.Fatalf("write pending delivery %d: %v", i, err)
		}
		bytesWritten.Add(int64(len(recBody)))
		pendingKeys = append(pendingKeys, key)
		pendingBodies[key] = recBody
	}
	if pendingCount > 0 {
		if err := os.WriteFile(filepath.Join(refsDir, pendingBranch), []byte(parent+"\n"), 0o644); err != nil {
			b.Fatalf("write pending branch ref: %v", err)
		}
	}
	restore := func() {
		for key, body := range pendingBodies {
			if werr := os.WriteFile(filepath.Join(deliveriesDir, key+".json"), body, 0o644); werr != nil {
				b.Fatalf("restore pending delivery %s: %v", key, werr)
			}
		}
	}
	return fixtureStats{
		Files: completedCount + pendingCount + pendingCount, // deliveries + pending commits
		Bytes: bytesWritten.Load(),
		Setup: time.Since(start),
	}, pendingKeys, restore
}

// generateRepoHistory writes repoCount repositories with commitsPerRepo
// finished commits each (one linear branch), matching the store's on-disk
// layout without the random ids or file ops of the write API.
func generateRepoHistory(b *testing.B, state string, repoCount, commitsPerRepo int) fixtureStats {
	b.Helper()
	start := time.Now()
	reposRoot := filepath.Join(state, "repos")
	if err := os.MkdirAll(reposRoot, 0o755); err != nil {
		b.Fatalf("create repos root: %v", err)
	}
	var bytesWritten atomic.Int64
	err := runParallel(repoCount, benchWorkers(), func(r int) error {
		repo := fmt.Sprintf("bench-repo-%03d", r)
		repoDir := filepath.Join(reposRoot, repo)
		commitsDir := filepath.Join(repoDir, "commits")
		refsDir := filepath.Join(repoDir, "refs")
		if err := os.MkdirAll(commitsDir, 0o755); err != nil {
			return err
		}
		if err := os.MkdirAll(refsDir, 0o755); err != nil {
			return err
		}
		parent := ""
		for i := 0; i < commitsPerRepo; i++ {
			id := fmt.Sprintf("%016x", (uint64(r+1)<<32)|uint64(i+1))
			body := fmt.Sprintf(`{"id":%q,"repo":%q,"branch":"master","parentId":%q,"started":true,"createdAt":"2020-01-01T00:00:00Z","finished":true}`, id, repo, parent)
			if err := os.WriteFile(filepath.Join(commitsDir, id+".json"), []byte(body), 0o644); err != nil {
				return err
			}
			bytesWritten.Add(int64(len(body)))
			parent = id
		}
		if parent != "" {
			if err := os.WriteFile(filepath.Join(refsDir, "master"), []byte(parent+"\n"), 0o644); err != nil {
				return err
			}
			bytesWritten.Add(int64(len(parent) + 1))
		}
		return nil
	})
	if err != nil {
		b.Fatalf("generate %d repos x %d commits: %v", repoCount, commitsPerRepo, err)
	}
	return fixtureStats{
		Files: repoCount*commitsPerRepo + repoCount,
		Bytes: bytesWritten.Load(),
		Setup: time.Since(start),
	}
}

// generateTriggerPending writes n unresolved trigger delivery journals for
// one pipeline/input position. The ledger file is intentionally absent with
// zero accumulated bytes, so startup reconciliation visits every record,
// leaves it pending, and performs no compaction; the fixture is therefore
// repeatable and linear in the unresolved record count.
func generateTriggerPending(b *testing.B, state string, n, spread int) fixtureStats {
	b.Helper()
	start := time.Now()
	triggersDir := filepath.Join(state, "triggers")
	if err := os.MkdirAll(triggersDir, 0o755); err != nil {
		b.Fatalf("create triggers dir: %v", err)
	}
	if spread < 1 {
		spread = 1
	}
	if spread > n {
		spread = n
	}
	if spread < 1 {
		spread = 1
	}
	var bytesWritten atomic.Int64
	err := runParallel(n, benchWorkers(), func(i int) error {
		pipeline := "bench-trigger"
		pos := 0
		if spread > 1 {
			pipeline = fmt.Sprintf("bench-trigger-%05d", i%spread)
			pos = i / spread
		}
		id := fmt.Sprintf("bench-trigger-delivery-%08d", i)
		body := fmt.Sprintf(`{"id":%q,"pipeline":%q,"position":%d,"repo":"bench-trigger-source","branch":"master","source":"%016x","sourceBranch":"master","threshold":1,"ordinal":%d}`, id, pipeline, pos, i+1, i)
		prefix := triggerBranch(pipeline, pos) + triggerPendingMarker
		path := filepath.Join(triggersDir, prefix+id+".json")
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			return err
		}
		bytesWritten.Add(int64(len(body)))
		return nil
	})
	if err != nil {
		b.Fatalf("generate %d trigger pending records: %v", n, err)
	}
	return fixtureStats{Files: n, Bytes: bytesWritten.Load(), Setup: time.Since(start)}
}

// generateBackupState creates an active content-addressed object set plus a
// handful of finished commits across repositories, then returns the store
// whose repos subtree the backup archives.
func generateBackupState(b *testing.B, state string, blobs, blobSize, repos, commitsPerRepo int) (fixtureStats, *store.Store) {
	b.Helper()
	start := time.Now()
	st := store.New(state)
	var files int
	var payloadBytes int64
	for i := 0; i < blobs; i++ {
		data := benchPayload(i, blobSize)
		if _, err := st.WriteBlob(data); err != nil {
			b.Fatalf("write CAS blob %d: %v", i, err)
		}
		files++
		payloadBytes += int64(len(data))
	}
	for r := 0; r < repos; r++ {
		repo := fmt.Sprintf("bench-backup-%03d", r)
		for c := 0; c < commitsPerRepo; c++ {
			cm, err := st.StartCommit(repo, "master", "")
			if err != nil {
				b.Fatalf("start backup commit %s/%d: %v", repo, c, err)
			}
			for f := 0; f < 2; f++ {
				seed := 1_000_000 + r*10000 + c*10 + f
				data := benchPayload(seed, blobSize)
				name := fmt.Sprintf("f-%02d.txt", f)
				if err := st.OverwriteFile(cm.ID, name, data); err != nil {
					b.Fatalf("write backup file %s: %v", repo, err)
				}
				files++
				payloadBytes += int64(len(data))
			}
			if _, err := st.FinishCommit(cm.ID, "", false); err != nil {
				b.Fatalf("finish backup commit %s/%d: %v", repo, c, err)
			}
			files += 2 // commit record + ref
		}
	}
	return fixtureStats{Files: files, Bytes: payloadBytes, Setup: time.Since(start)}, st
}

// generateRetentionJobs writes n terminal job directories, each with an old
// finished timestamp and a single disposable scratch subtree <job>/in.
func generateRetentionJobs(b *testing.B, state string, n int) fixtureStats {
	b.Helper()
	start := time.Now()
	jobsDir := filepath.Join(state, "jobs")
	if err := os.MkdirAll(jobsDir, 0o755); err != nil {
		b.Fatalf("create retention jobs dir: %v", err)
	}
	var bytesWritten atomic.Int64
	err := runParallel(n, benchWorkers(), func(i int) error {
		id := fmt.Sprintf("bench-ret-%07d", i)
		dir := filepath.Join(jobsDir, id)
		inDir := filepath.Join(dir, "in")
		if err := os.MkdirAll(inDir, 0o755); err != nil {
			return err
		}
		body := fmt.Sprintf(`{"id":%q,"pipeline":"bench-retention","state":"success","finished":"2020-01-01T00:00:00Z"}`, id)
		if err := os.WriteFile(filepath.Join(dir, "job.json"), []byte(body), 0o644); err != nil {
			return err
		}
		bytesWritten.Add(int64(len(body)))
		return nil
	})
	if err != nil {
		b.Fatalf("generate %d retention job dirs: %v", n, err)
	}
	return fixtureStats{Files: n * 2, Bytes: bytesWritten.Load(), Setup: time.Since(start)}
}

// newBenchDaemon constructs a lightweight daemon over state, the same shape
// the test helpers and the production constructor use for control-plane
// hooks (no listener/network/background retention goroutine).
func newBenchDaemon(state string) *daemon {
	d := &daemon{
		state:   state,
		name:    "bench",
		store:   store.New(state),
		running: map[string]*runningJob{},
	}
	d.runtime()
	return d
}

// runBenchDaemonStartup invokes the daemon's control-plane startup hooks in
// production order (excluding listeners and background tickers).
func runBenchDaemonStartup(b *testing.B, state string) *daemon {
	b.Helper()
	d := newBenchDaemon(state)
	d.markStaleJobsFailed()
	d.reconcileTransactions()
	d.rebuildPipelineSubscriberIndex()
	d.reconcileOrphanCommits()
	d.reconcileOperationJournal()
	d.reconcileTriggerDeliveries()
	d.reconcileCommitDeliveries()
	return d
}

// benchBackupWriter discards the backup stream while counting bytes, so the
// benchmark measures tar+gzip+hashing without buffering the archive.
type benchBackupWriter struct {
	header http.Header
	bytes  int64
}

func (w *benchBackupWriter) Header() http.Header {
	if w.header == nil {
		w.header = http.Header{}
	}
	return w.header
}

func (w *benchBackupWriter) WriteHeader(int) {}

func (w *benchBackupWriter) Write(p []byte) (int, error) {
	w.bytes += int64(len(p))
	return len(p), nil
}

func newBenchBackupRequest() *http.Request {
	return httptest.NewRequest(http.MethodGet, "/api/v1/backup", nil)
}
