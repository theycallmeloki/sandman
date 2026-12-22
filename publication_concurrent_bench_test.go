package main

// Concurrent publication benchmark (sandman-q9y.2.10).
//
// 32 independent pipelines publish in one wave: one large-directory producer
// and 31 small metadata producers. Each publisher has its own repository,
// branch, and downstream subscriber pipeline, so the wave exercises the
// current per-(repo,branch) publication locking rather than deliberately
// conflicting branches. The harness records per-publication latency, the
// delay before the producer's Write callback runs (a lock/journal contention
// proxy), throughput, effective concurrency, and whether small publications
// were blocked behind the large one. It also verifies that every commit,
// delivery record, and downstream job exists exactly once.
//
// This is the CURRENT post-A9 baseline (A9 locking landed in c839d06). The
// historical pre-A9 daemon-wide publicationOpenMu is comparison context in
// docs/contributing/benchmarks.md only; it is not measured by this benchmark.
//
// Focused run:
//
//	go test . -run '^$' -bench '^BenchmarkConcurrentPublication$' -benchtime=1x

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"sandman/client"
)

const defaultBenchPublicationPublishers = 32

type pubTaskResult struct {
	index      int
	large      bool
	start      time.Time
	writeStart time.Time
	writeEnd   time.Time
	end        time.Time
	err        error
	commitID   string
}

func writeBenchOpenCommit(b *testing.B, state, repo, id string) client.Commit {
	b.Helper()
	dir := filepath.Join(state, "repos", repo, "commits")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		b.Fatalf("create open commit dir %s: %v", repo, err)
	}
	body := fmt.Sprintf(`{"id":%q,"repo":%q,"branch":"master","started":true,"createdAt":"2020-01-01T00:00:00Z","finished":false}`, id, repo)
	if err := os.WriteFile(filepath.Join(dir, id+".json"), []byte(body), 0o644); err != nil {
		b.Fatalf("write open commit %s: %v", id, err)
	}
	return client.Commit{ID: id, Repo: repo, Branch: "master", Started: true, CreatedAt: "2020-01-01T00:00:00Z"}
}

func benchPercentile(sorted []float64, p float64) float64 {
	if len(sorted) == 0 {
		return 0
	}
	if p <= 0 {
		return sorted[0]
	}
	if p >= 1 {
		return sorted[len(sorted)-1]
	}
	idx := int(float64(len(sorted)-1) * p)
	return sorted[idx]
}

func benchDurationStats(durations []time.Duration) (min, p50, p95, p99, maxMs float64) {
	if len(durations) == 0 {
		return 0, 0, 0, 0, 0
	}
	vals := make([]float64, len(durations))
	for i, d := range durations {
		vals[i] = float64(d) / float64(time.Millisecond)
	}
	sort.Float64s(vals)
	return vals[0], benchPercentile(vals, 0.50), benchPercentile(vals, 0.95), benchPercentile(vals, 0.99), vals[len(vals)-1]
}

func BenchmarkConcurrentPublication(b *testing.B) {
	cfg := newBenchConfig(b)
	largeFiles := cfg.int(b, "PUB_LARGE_FILES", 64, 512)
	fileSize := cfg.int(b, "PUB_FILE_BYTES", 128, 256)
	publishers := cfg.int(b, "PUB_PUBLISHERS", defaultBenchPublicationPublishers, defaultBenchPublicationPublishers)
	runConcurrentPublication(b, publishers, largeFiles, fileSize)
}

// BenchmarkConcurrentPublicationScale exercises the audited 32-128 publisher
// range. Smoke mode runs 32 publishers; full mode runs 32, 64, and 128 unless
// SANDMAN_BENCH_PUB_SCALE_PUBLISHERS overrides the comma-separated list.
func BenchmarkConcurrentPublicationScale(b *testing.B) {
	cfg := newBenchConfig(b)
	largeFiles := cfg.int(b, "PUB_LARGE_FILES", 64, 512)
	fileSize := cfg.int(b, "PUB_FILE_BYTES", 128, 256)
	counts := []int{defaultBenchPublicationPublishers}
	if cfg.full() {
		counts = []int{32, 64, 128}
	}
	if raw := strings.TrimSpace(os.Getenv("SANDMAN_BENCH_PUB_SCALE_PUBLISHERS")); raw != "" {
		counts = nil
		for _, field := range strings.Split(raw, ",") {
			v, err := strconv.Atoi(strings.TrimSpace(field))
			if err != nil || v < 2 || v > 512 {
				b.Fatalf("SANDMAN_BENCH_PUB_SCALE_PUBLISHERS=%q: want comma-separated integers in 2..512", raw)
			}
			counts = append(counts, v)
		}
		if len(counts) == 0 {
			b.Fatal("SANDMAN_BENCH_PUB_SCALE_PUBLISHERS: no publisher counts")
		}
	}
	for _, publishers := range counts {
		publishers := publishers
		b.Run(fmt.Sprintf("publishers=%d", publishers), func(b *testing.B) {
			runConcurrentPublication(b, publishers, largeFiles, fileSize)
		})
	}
}

func runConcurrentPublication(b *testing.B, publishers, largeFiles, fileSize int) {
	b.Helper()
	if publishers < 2 || publishers > 512 {
		b.Fatalf("publishers=%d: want 2..512", publishers)
	}
	const largeIdx = 0
	b.StopTimer()

	setupStart := time.Now()
	stateDir := benchTempDir(b)
	d := newBenchDaemon(stateDir)
	d.runner = &processRunner{}

	repos := make([]string, publishers)
	opens := make([]client.Commit, publishers)
	for i := 0; i < publishers; i++ {
		repos[i] = fmt.Sprintf("bench-pub-%02d", i)
		subName := fmt.Sprintf("bench-sub-%02d", i)
		rec := &pipelineRec{
			Pipeline: client.Pipeline{
				Name:      subName,
				Transform: &client.Transform{Image: "alpine"},
				Input:     &client.Input{Repo: repos[i], Branch: "master", Glob: "/*"},
				// An unavailable context pack fails the job synchronously at
				// preflight: the durable job record is created and persisted
				// without launching a process or runner goroutine.
				Requires: &client.ContextRequires{Pack: "bench-absent-pack@master", Subject: "subject"},
			},
			State:   stateRunning,
			Version: 1,
		}
		if err := d.savePipeline(rec); err != nil {
			b.Fatalf("save subscriber pipeline %s: %v", subName, err)
		}
		opens[i] = writeBenchOpenCommit(b, stateDir, repos[i], fmt.Sprintf("%016x", 0x2000000000000000+uint64(i)))
	}
	d.rebuildPipelineSubscriberIndex()
	fixture := fixtureStats{
		Files: publishers * (1 + 1 + 1), // open commit + pipeline + subscriber job (per pipeline)
		Bytes: int64(publishers+largeFiles) * int64(fileSize),
		Setup: time.Since(setupStart),
	}

	results := make([]pubTaskResult, publishers)
	startBarrier := make(chan struct{})
	var ready sync.WaitGroup
	var wg sync.WaitGroup
	// Launch all publishers; each records its own timeline relative to the
	// barrier release.
	for i := 0; i < publishers; i++ {
		wg.Add(1)
		ready.Add(1)
		go func(idx int) {
			defer wg.Done()
			large := idx == largeIdx
			files := 1
			if large {
				files = largeFiles
			}
			ready.Done()
			<-startBarrier
			res := pubTaskResult{index: idx, large: large, start: time.Now()}
			seedBase := idx * 100_000
			cm, err := d.publishCommit(&commitPublication{
				Repo:        repos[idx],
				Branch:      "master",
				Open:        opens[idx],
				Linear:      true,
				LockRepo:    true,
				Notify:      true,
				Description: "benchmark publication",
				Write: func(commitID string) error {
					res.writeStart = time.Now()
					for f := 0; f < files; f++ {
						name := "metadata.json"
						if large {
							name = fmt.Sprintf("large/file-%04d.dat", f)
						}
						payload := benchPayload(seedBase+f, fileSize)
						if werr := d.store.OverwriteFile(commitID, name, payload); werr != nil {
							return werr
						}
					}
					res.writeEnd = time.Now()
					return nil
				},
			})
			res.end = time.Now()
			res.err = err
			res.commitID = cm.ID
			results[idx] = res
		}(i)
	}
	ready.Wait()
	memBefore := readBenchMem()
	b.StartTimer()
	waveStart := time.Now()
	close(startBarrier)
	wg.Wait()
	wall := time.Since(waveStart)
	memAfter := readBenchMem()
	b.StopTimer()

	// Correctness first: a failure here invalidates any timing report.
	verifyConcurrentPublication(b, d, stateDir, repos, opens, results, largeIdx)

	var largeWriteEnd, largeEnd time.Time
	allLat := make([]time.Duration, 0, len(results))
	smallLat := make([]time.Duration, 0, len(results))
	allPreWrite := make([]time.Duration, 0, len(results))
	smallPreWrite := make([]time.Duration, 0, len(results))
	var sumLatency time.Duration
	smallWriteAfterLargeEnd := 0
	smallDoneBeforeLargeEnd := 0
	for _, r := range results {
		if r.large {
			largeWriteEnd = r.writeEnd
			largeEnd = r.end
			continue
		}
		lat := r.end.Sub(r.start)
		smallLat = append(smallLat, lat)
		allLat = append(allLat, lat)
		sumLatency += lat
		pre := r.writeStart.Sub(r.start)
		allPreWrite = append(allPreWrite, pre)
		smallPreWrite = append(smallPreWrite, pre)
		if r.writeStart.After(largeWriteEnd) {
			smallWriteAfterLargeEnd++
		}
		if r.end.Before(largeEnd) {
			smallDoneBeforeLargeEnd++
		}
	}
	var largeLat, largeWrite, largePrewrite time.Duration
	for _, r := range results {
		if !r.large {
			continue
		}
		largeLat = r.end.Sub(r.start)
		largeWrite = r.writeEnd.Sub(r.writeStart)
		largePrewrite = r.writeStart.Sub(r.start)
		allLat = append(allLat, largeLat)
		pre := largePrewrite
		allPreWrite = append(allPreWrite, pre)
		sumLatency += largeLat
	}
	_, allP50, allP95, allP99, allMax := benchDurationStats(allLat)
	_, smallP50, smallP95, smallP99, smallMax := benchDurationStats(smallLat)
	_, preP50, preP95, preP99, preMax := benchDurationStats(allPreWrite)
	_, smallPreP50, smallPreP95, smallPreP99, smallPreMax := benchDurationStats(smallPreWrite)
	var parallelUtil float64
	if wall > 0 {
		parallelUtil = float64(sumLatency) / float64(wall) / float64(publishers)
	}
	var wallOverLarge float64
	if largeLat > 0 {
		wallOverLarge = float64(wall) / float64(largeLat)
	}

	extra := map[string]float64{
		"ops":                         float64(publishers),
		"throughput_ops_per_s":        float64(publishers) / wall.Seconds(),
		"latency_p50_ms":              allP50,
		"latency_p95_ms":              allP95,
		"latency_p99_ms":              allP99,
		"latency_max_ms":              allMax,
		"small_latency_p50_ms":        smallP50,
		"small_latency_p95_ms":        smallP95,
		"small_latency_p99_ms":        smallP99,
		"small_latency_max_ms":        smallMax,
		"large_latency_ms":            float64(largeLat) / float64(time.Millisecond),
		"large_write_ms":              float64(largeWrite) / float64(time.Millisecond),
		"large_prewrite_ms":           float64(largePrewrite) / float64(time.Millisecond),
		"prewrite_wait_p50_ms":        preP50,
		"prewrite_wait_p95_ms":        preP95,
		"prewrite_wait_p99_ms":        preP99,
		"prewrite_wait_max_ms":        preMax,
		"small_prewrite_wait_p50_ms":  smallPreP50,
		"small_prewrite_wait_p95_ms":  smallPreP95,
		"small_prewrite_wait_p99_ms":  smallPreP99,
		"small_prewrite_wait_max_ms":  smallPreMax,
		"small_write_after_large_end": float64(smallWriteAfterLargeEnd),
		"small_done_before_large_end": float64(smallDoneBeforeLargeEnd),
		"small_blocked_behind_large":  float64(smallWriteAfterLargeEnd),
		"average_concurrency":         parallelUtil * float64(publishers),
		"parallel_utilization":        parallelUtil,
		"wall_over_large_latency":     wallOverLarge,
		"correct_commits":             float64(publishers),
		"correct_deliveries":          float64(publishers),
		"correct_jobs":                float64(publishers),
		"large_dir_files":             float64(largeFiles),
		"small_metadata_files":        float64(publishers - 1),
		"publishers":                  float64(publishers),
	}
	// The wave is a single one-shot operation; report standard ns/op via
	// b.ReportMetric as well as the explicit wall_ms/op_ms metrics.
	b.ReportMetric(float64(wall.Nanoseconds()), "ns/wave")
	reportBenchMetrics(b, wall, fixture, memBefore, memAfter, extra)
}

// verifyConcurrentPublication proves the wave lost nothing: every branch head
// is its publisher's finished commit, every delivery is delivered with its
// subscriber's job id, and there is exactly one durable job per pipeline with
// no duplicates.
func verifyConcurrentPublication(b *testing.B, d *daemon, state string, repos []string, opens []client.Commit, results []pubTaskResult, largeIdx int) {
	b.Helper()
	for i, r := range results {
		if r.err != nil {
			b.Fatalf("publication %d failed: %v", i, r.err)
		}
		if r.commitID != opens[i].ID {
			b.Fatalf("publication %d returned commit %q, want %q", i, r.commitID, opens[i].ID)
		}
	}
	// 1. Every commit record exists, is finished, and is the branch head.
	for i := range results {
		repo := repos[i]
		entry := results[i]
		rec, err := d.store.LoadCommitByID(entry.commitID)
		if err != nil {
			b.Fatalf("commit %s (%s) missing: %v", entry.commitID, repo, err)
		}
		if !rec.Finished {
			b.Fatalf("commit %s (%s) is not finished", entry.commitID, repo)
		}
		if head := d.store.HeadCommit(repo, "master"); head != entry.commitID {
			b.Fatalf("%s head = %q, want %q", repo, head, entry.commitID)
		}
		commitsDir := filepath.Join(state, "repos", repo, "commits")
		entries, err := os.ReadDir(commitsDir)
		if err != nil {
			b.Fatalf("list commits for %s: %v", repo, err)
		}
		jsonCount := 0
		for _, e := range entries {
			if !e.IsDir() && strings.HasSuffix(e.Name(), ".json") {
				jsonCount++
			}
		}
		if jsonCount != 1 {
			b.Fatalf("%s has %d commit records, want 1", repo, jsonCount)
		}
	}

	// 2. Every delivery record exists exactly once and is delivered with the
	// subscriber's durable job id.
	deliveriesDir := filepath.Join(state, "deliveries")
	dentries, err := os.ReadDir(deliveriesDir)
	if err != nil {
		b.Fatalf("list deliveries: %v", err)
	}
	deliveryFiles := 0
	for _, e := range dentries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".json") {
			deliveryFiles++
		}
	}
	if deliveryFiles != len(repos) {
		b.Fatalf("delivery journal has %d records, want %d", deliveryFiles, len(repos))
	}
	deliveryJob := map[string]string{} // delivery key -> subscriber job id
	for i := range results {
		repo := repos[i]
		key := publicationKey(repo, "master", results[i].commitID)
		rec, ok := d.loadCommitDelivery(key)
		if !ok {
			b.Fatalf("delivery for %s/%s missing", repo, results[i].commitID)
		}
		if rec.State != deliveryDelivered {
			b.Fatalf("delivery for %s state = %q, want %q", repo, rec.State, deliveryDelivered)
		}
		sub := fmt.Sprintf("bench-sub-%02d", i)
		out, ok := rec.Subscriber(sub)
		if !ok || out.State != subscriberDelivered || out.JobID == "" {
			b.Fatalf("delivery for %s subscriber %s outcome = %+v (found %t), want delivered with job id", repo, sub, out, ok)
		}
		deliveryJob[key] = out.JobID
	}

	// 3. Exactly one durable job per pipeline, each tied to its own delivery,
	// with the preflight failure recorded synchronously.
	jobsDir := filepath.Join(state, "jobs")
	jentries, err := os.ReadDir(jobsDir)
	if err != nil {
		b.Fatalf("list jobs: %v", err)
	}
	jobDirs := 0
	seenPipelines := map[string]bool{}
	seenJobs := map[string]bool{}
	for _, e := range jentries {
		if !e.IsDir() {
			continue
		}
		jobDirs++
		body, err := os.ReadFile(filepath.Join(jobsDir, e.Name(), "job.json"))
		if err != nil {
			b.Fatalf("read job %s: %v", e.Name(), err)
		}
		var rec jobRec
		if err := json.Unmarshal(body, &rec); err != nil {
			b.Fatalf("decode job %s: %v", e.Name(), err)
		}
		if seenPipelines[rec.Pipeline] {
			b.Fatalf("duplicate job for pipeline %s", rec.Pipeline)
		}
		seenPipelines[rec.Pipeline] = true
		if seenJobs[rec.ID] {
			b.Fatalf("duplicate job id %s", rec.ID)
		}
		seenJobs[rec.ID] = true
		if rec.State != stateFailure || rec.Finished == "" {
			b.Fatalf("job %s state=%q finished=%q, want terminal preflight failure", rec.ID, rec.State, rec.Finished)
		}
		if rec.Delivery == "" {
			b.Fatalf("job %s has no delivery key", rec.ID)
		}
		jobID, ok := deliveryJob[rec.Delivery]
		if !ok {
			b.Fatalf("job %s references unknown delivery %s", rec.ID, rec.Delivery)
		}
		if jobID != rec.ID {
			b.Fatalf("job %s delivery subscriber points at %s", rec.ID, jobID)
		}
	}
	if jobDirs != len(repos) {
		b.Fatalf("state has %d job dirs, want %d", jobDirs, len(repos))
	}
	if len(seenPipelines) != len(repos) {
		b.Fatalf("state has %d distinct job pipelines, want %d", len(seenPipelines), len(repos))
	}
	_ = largeIdx
}
