package main

// Operational trust benchmarks (sandman-q9y.2.9): cold daemon startup,
// publication recovery, repository history startup, trigger recovery,
// backup with an active CAS, and job retention.
//
// Run the smoke suite with:
//
//	go test . -run '^$' -bench '^Benchmark(ColdDaemonStartup|PublicationRecovery|RepositoryStartup|TriggerRecovery|BackupWithCAS|RetentionSweep)$' -benchtime=1x
//
// Set SANDMAN_BENCH_MODE=full for release-review target sizes. Mutating
// benchmarks (retention) require -benchtime=1x; the documented scripts always
// pass it.

import (
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
)

func BenchmarkColdDaemonStartup(b *testing.B) {
	cfg := newBenchConfig(b)
	n := cfg.int(b, "COLD_JOBS", 2_000, 100_000)
	state := benchTempDir(b)
	fixture := generateBenchJobs(b, state, n, true)

	b.ReportAllocs()
	b.ResetTimer()
	memBefore := readBenchMem()
	start := time.Now()
	var last *daemon
	for i := 0; i < b.N; i++ {
		last = runBenchDaemonStartup(b, state)
	}
	wall := time.Since(start)
	memAfter := readBenchMem()
	b.StopTimer()
	if last == nil {
		b.Fatal("startup benchmark ran no iterations")
	}
	if got := len(last.mustListJobs()); got != n {
		b.Fatalf("startup indexed %d jobs, want %d", got, n)
	}
	reportBenchMetrics(b, wall, fixture, memBefore, memAfter, map[string]float64{
		"jobs":   float64(n),
		"sys_mb": float64(memAfter.HeapAlloc) / (1 << 20),
	})
}

func BenchmarkPublicationRecovery(b *testing.B) {
	cfg := newBenchConfig(b)
	completed := cfg.int(b, "DELIVERIES", 5_000, 1_000_000)
	pending := cfg.int(b, "PENDING_DELIVERIES", 10, 10)
	state := benchTempDir(b)
	fixture, pendingKeys, restore := generatePublicationDeliveries(b, state, completed, pending)

	b.ReportAllocs()
	b.ResetTimer()
	memBefore := readBenchMem()
	var wall time.Duration
	var last *daemon
	for i := 0; i < b.N; i++ {
		if i > 0 {
			b.StopTimer()
			restore()
			b.StartTimer()
		}
		start := time.Now()
		d := newBenchDaemon(state)
		d.reconcileCommitDeliveries()
		wall += time.Since(start)
		last = d
	}
	memAfter := readBenchMem()
	b.StopTimer()
	if last == nil {
		b.Fatal("publication recovery benchmark ran no iterations")
	}
	for _, key := range pendingKeys {
		rec, ok := last.loadCommitDelivery(key)
		if !ok {
			b.Fatalf("pending delivery %s disappeared during recovery", key)
		}
		if rec.State != deliveryDelivered {
			b.Fatalf("pending delivery %s state = %q, want %q", key, rec.State, deliveryDelivered)
		}
	}
	reportBenchMetrics(b, wall, fixture, memBefore, memAfter, map[string]float64{
		"completed_deliveries": float64(completed),
		"pending_deliveries":   float64(pending),
		"resolved_deliveries":  float64(pending),
		"journal_files":        float64(completed + pending),
	})
}

func BenchmarkRepositoryStartup(b *testing.B) {
	cfg := newBenchConfig(b)
	repos := cfg.int(b, "REPOS", 100, 100)
	commitsPerRepo := cfg.int(b, "COMMITS_PER_REPO", 20, 1_000)
	commits := repos * commitsPerRepo
	state := benchTempDir(b)
	fixture := generateRepoHistory(b, state, repos, commitsPerRepo)

	b.ReportAllocs()
	b.ResetTimer()
	memBefore := readBenchMem()
	start := time.Now()
	var last *daemon
	for i := 0; i < b.N; i++ {
		d := newBenchDaemon(state)
		d.reconcileOrphanCommits()
		last = d
	}
	wall := time.Since(start)
	memAfter := readBenchMem()
	b.StopTimer()
	if last == nil {
		b.Fatal("repository startup benchmark ran no iterations")
	}
	if _, err := os.Stat(last.orphanReportPath()); err == nil {
		b.Fatal("reachable history produced an orphan report")
	}
	reportBenchMetrics(b, wall, fixture, memBefore, memAfter, map[string]float64{
		"repositories": float64(repos),
		"commits":      float64(commits),
	})
}

func BenchmarkTriggerRecovery(b *testing.B) {
	cfg := newBenchConfig(b)
	if cfg.full() {
		for _, n := range []int{0, 10, 100, 1_000, 10_000} {
			benchTriggerRecoveryCase(b, n)
		}
		return
	}
	for _, n := range []int{0, 10, 100} {
		benchTriggerRecoveryCase(b, n)
	}
}

func benchTriggerRecoveryCase(b *testing.B, unresolved int) {
	b.Run("unresolved_"+strconv.Itoa(unresolved), func(b *testing.B) {
		state := benchTempDir(b)
		spread := benchTriggerSpread(b, unresolved)
		fixture := generateTriggerPending(b, state, unresolved, spread)
		b.ReportAllocs()
		b.ResetTimer()
		memBefore := readBenchMem()
		start := time.Now()
		var last *daemon
		for i := 0; i < b.N; i++ {
			d := newBenchDaemon(state)
			d.reconcileTriggerDeliveries()
			last = d
		}
		wall := time.Since(start)
		memAfter := readBenchMem()
		b.StopTimer()
		if last == nil {
			b.Fatal("trigger recovery benchmark ran no iterations")
		}
		recs, err := last.allTriggerDeliveriesChecked()
		if err != nil {
			b.Fatalf("list pending trigger deliveries after recovery: %v", err)
		}
		if len(recs) != unresolved {
			b.Fatalf("trigger recovery left %d pending deliveries, want %d", len(recs), unresolved)
		}
		reportBenchMetrics(b, wall, fixture, memBefore, memAfter, map[string]float64{
			"unresolved_deliveries": float64(unresolved),
			"remaining_deliveries":  float64(len(recs)),
		})
	})
}

// benchTriggerSpread chooses how many distinct trigger pipelines the pending
// deliveries are spread across. The default spreads one delivery per
// pipeline for large counts (realistic independent triggers); set
// SANDMAN_BENCH_TRIGGER_SPREAD=1 to model one pipeline's pending burst,
// which exposes the recovery path's per-record rescan of that pipeline's
// pending set.
func benchTriggerSpread(b *testing.B, unresolved int) int {
	b.Helper()
	if unresolved <= 0 {
		return 1
	}
	if raw := strings.TrimSpace(os.Getenv("SANDMAN_BENCH_TRIGGER_SPREAD")); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil || v < 1 {
			b.Fatalf("SANDMAN_BENCH_TRIGGER_SPREAD=%q: want a positive integer", raw)
		}
		return v
	}
	return unresolved
}

func BenchmarkBackupWithCAS(b *testing.B) {
	cfg := newBenchConfig(b)
	blobs := cfg.int(b, "BACKUP_OBJECTS", 500, 20_000)
	blobSize := cfg.int(b, "BACKUP_OBJECT_SIZE", 1024, 1024)
	repos := cfg.int(b, "BACKUP_REPOS", 4, 20)
	commitsPerRepo := cfg.int(b, "BACKUP_COMMITS_PER_REPO", 2, 25)
	state := benchTempDir(b)
	fixture, st := generateBackupState(b, state, blobs, blobSize, repos, commitsPerRepo)
	req := newBenchBackupRequest()

	b.ReportAllocs()
	b.ResetTimer()
	memBefore := readBenchMem()
	start := time.Now()
	var totalArchiveBytes int64
	for i := 0; i < b.N; i++ {
		d := &daemon{state: state, store: st, running: map[string]*runningJob{}}
		w := &benchBackupWriter{}
		if err := d.backupH(w, req); err != nil {
			b.Fatalf("backup: %v", err)
		}
		if w.bytes == 0 {
			b.Fatal("backup produced an empty archive")
		}
		totalArchiveBytes += w.bytes
	}
	wall := time.Since(start)
	memAfter := readBenchMem()
	b.StopTimer()
	var archiveBytes float64
	if b.N > 0 {
		archiveBytes = float64(totalArchiveBytes) / float64(b.N)
	}
	reportBenchMetrics(b, wall, fixture, memBefore, memAfter, map[string]float64{
		"cas_objects":   float64(blobs),
		"repos":         float64(repos),
		"commits":       float64(repos * commitsPerRepo),
		"archive_bytes": archiveBytes,
		"archive_mb":    archiveBytes / (1 << 20),
	})
}

func BenchmarkRetentionSweep(b *testing.B) {
	cfg := newBenchConfig(b)
	jobs := cfg.int(b, "RETENTION_JOBS", 1_000, 1_000_000)
	state := benchTempDir(b)
	fixture := generateRetentionJobs(b, state, jobs)
	d := &daemon{state: state, running: map[string]*runningJob{}}

	b.ReportAllocs()
	b.ResetTimer()
	memBefore := readBenchMem()
	start := time.Now()
	pruned := 0
	for i := 0; i < b.N; i++ {
		n, err := d.pruneJobScratch(24*time.Hour, false)
		if i == 0 {
			if err != nil {
				b.Fatalf("retention sweep: %v", err)
			}
			pruned = n
		} else if err != nil {
			b.Fatalf("retention sweep iteration %d: %v", i, err)
		}
	}
	wall := time.Since(start)
	memAfter := readBenchMem()
	b.StopTimer()
	if pruned != jobs {
		b.Fatalf("retention pruned %d job dirs, want %d (run mutating benchmarks with -benchtime=1x)", pruned, jobs)
	}
	reportBenchMetrics(b, wall, fixture, memBefore, memAfter, map[string]float64{
		"terminal_jobs": float64(jobs),
		"pruned_jobs":   float64(pruned),
	})
}
