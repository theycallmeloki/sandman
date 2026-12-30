package main

// Large-scale qualification scenarios.
//
// These benchmarks accompany the existing operational scenarios and cover the
// ten audited large-scale paths:
//
//   - BenchmarkHistoricalJobLookup      historical job lookup over 100k jobs
//   - BenchmarkPublicationRecovery      delivery recovery over 1M deliveries
//   - BenchmarkBackfillPlanning         backfill planning over 100k revisions
//   - BenchmarkBackfillScaling          backfill execution metadata at 10k items
//   - BenchmarkRepositoryStartup        repository history over 100k revisions
//   - BenchmarkConcurrentPublicationScale concurrent publications, 32-128
//   - BenchmarkWorkerInputTransfer      worker input transfer, 10 GiB full
//   - BenchmarkDirectoryIngestion       directory ingestion over 100k files
//   - BenchmarkDashboardQueries         dashboard querying by 100 clients
//   - BenchmarkBackupUnderLoad          backup under sustained write load
//
// Nothing here runs during normal `go test .`: every entry point is a
// Benchmark* function. Default sizes are the smoke mode; SANDMAN_BENCH_MODE=full
// selects the audited scales and each scenario can be sized with its env knob
// (see docs/contributing/benchmarks.md). Always run one-shot/mutating scenarios with
// -benchtime=1x (scripts/benchmarks.sh does this).

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"sandman/client"
	"sandman/internal/backfill"
	"sandman/internal/cache"
	"sandman/internal/execution"
	"sandman/internal/store"
	"sandman/internal/watch"
)

// ---- historical job lookup ----

// BenchmarkHistoricalJobLookup measures steady-state historical job reads over
// a generated job history: inspection by job id, inspection by output commit,
// a bounded history listing page, and a bounded output-commit query page.
// Fixture generation and the one-time job/output index build are excluded from
// the timed operation; cold index rebuild is covered by
// BenchmarkColdDaemonStartup.
func BenchmarkHistoricalJobLookup(b *testing.B) {
	cfg := newBenchConfig(b)
	jobs := cfg.int(b, "JOB_LOOKUP_JOBS", 2_000, 100_000)
	samples := cfg.int(b, "JOB_LOOKUP_SAMPLES", 50, 500)
	if jobs < 1 {
		b.Fatal("JOB_LOOKUP_JOBS must be positive")
	}
	if samples < 1 {
		b.Fatal("JOB_LOOKUP_SAMPLES must be positive")
	}
	state := benchTempDir(b)
	fixture := generateBenchJobs(b, state, jobs, true)
	d := newBenchDaemon(state)
	d.hosts = newHostRegistry(0)
	if err := d.savePipeline(&pipelineRec{
		Pipeline: client.Pipeline{Name: "bench-pipeline", Transform: &client.Transform{Image: "alpine"}, Input: &client.Input{Repo: "bench-repo", Branch: "master", Glob: "/*"}},
		State:    stateRunning,
		Version:  1,
	}); err != nil {
		b.Fatalf("seed pipeline: %v", err)
	}
	if err := d.jobIndex().Ensure(); err != nil {
		b.Fatalf("build job index: %v", err)
	}
	d.rebuildOutputJobIndex()
	handler := d.apiHandler()

	type querySpec struct {
		name  string
		path  func(i int) string
		check func(rec *httptest.ResponseRecorder) error
	}
	specs := []querySpec{
		{
			name: "inspect_by_id",
			path: func(i int) string { return "/api/v1/jobs/" + fmt.Sprintf("bench-job-%07d", i) },
			check: func(rec *httptest.ResponseRecorder) error {
				if rec.Code != http.StatusOK {
					return fmt.Errorf("status %d", rec.Code)
				}
				if !strings.Contains(rec.Body.String(), `"id":"bench-job-`) {
					return fmt.Errorf("body missing job id")
				}
				return nil
			},
		},
		{
			name: "inspect_by_output_commit",
			path: func(i int) string { return "/api/v1/jobs/" + fmt.Sprintf("%016x", i+1) },
			check: func(rec *httptest.ResponseRecorder) error {
				if rec.Code != http.StatusOK {
					return fmt.Errorf("status %d", rec.Code)
				}
				body := rec.Body.String()
				if !strings.Contains(body, `"id":"bench-job-`) || !strings.Contains(body, `"outputCommit":"`) {
					return fmt.Errorf("body missing job/output commit")
				}
				return nil
			},
		},
		{
			name: "list_history_page",
			path: func(int) string { return "/api/v1/jobs?history=1&pipeline=bench-pipeline&limit=100" },
			check: func(rec *httptest.ResponseRecorder) error {
				if rec.Code != http.StatusOK {
					return fmt.Errorf("status %d", rec.Code)
				}
				if got := rec.Header().Get("X-Sandman-Total"); got != strconv.Itoa(jobs) {
					return fmt.Errorf("X-Sandman-Total=%q want %d", got, jobs)
				}
				return nil
			},
		},
		{
			name: "query_by_output_commit",
			path: func(i int) string {
				return "/api/v1/jobs/query?format=page&outputCommit=" + fmt.Sprintf("%016x", i+1) + "&limit=10"
			},
			check: func(rec *httptest.ResponseRecorder) error {
				if rec.Code != http.StatusOK {
					return fmt.Errorf("status %d", rec.Code)
				}
				if !strings.Contains(rec.Body.String(), `"total":1`) {
					return fmt.Errorf("page total not 1")
				}
				return nil
			},
		},
		{
			name: "query_success_page",
			path: func(int) string { return "/api/v1/jobs/query?format=page&state=success&limit=100" },
			check: func(rec *httptest.ResponseRecorder) error {
				if rec.Code != http.StatusOK {
					return fmt.Errorf("status %d", rec.Code)
				}
				if !strings.Contains(rec.Body.String(), `"hasMore":true`) {
					return fmt.Errorf("page missing hasMore")
				}
				return nil
			},
		},
	}

	for _, spec := range specs {
		spec := spec
		b.Run(spec.name, func(b *testing.B) {
			b.ReportAllocs()
			b.ResetTimer()
			memBefore := readBenchMem()
			var wall time.Duration
			latencies := make([]time.Duration, 0, samples*b.N)
			for iter := 0; iter < b.N; iter++ {
				start := time.Now()
				for s := 0; s < samples; s++ {
					idx := ((iter*samples+s)*7919 + s) % jobs
					reqStart := time.Now()
					rec := httptest.NewRecorder()
					req := httptest.NewRequest(http.MethodGet, spec.path(idx), nil)
					handler.ServeHTTP(rec, req)
					if err := spec.check(rec); err != nil {
						b.Fatalf("%s sample %d: %v", spec.name, s, err)
					}
					latencies = append(latencies, time.Since(reqStart))
				}
				wall += time.Since(start)
			}
			memAfter := readBenchMem()
			b.StopTimer()
			requests := samples * b.N
			extra := map[string]float64{
				"jobs":                 float64(jobs),
				"samples_per_op":       float64(samples),
				"requests":             float64(samples),
				"total_requests":       float64(requests),
				"throughput_ops_per_s": float64(requests) / wall.Seconds(),
			}
			benchLatencyExtra("latency_", latencies, extra)
			reportBenchMetrics(b, wall, fixture, memBefore, memAfter, extra)
		})
	}
}

// ---- backfill planning ----

// BenchmarkBackfillPlanning measures BuildPlan over a linear repository history
// using the same daemon-backed read client the control plane uses when a
// backfill is submitted. The fixture has one pipeline consuming the selected
// repository/branch, so every commit becomes one frozen planned job.
func BenchmarkBackfillPlanning(b *testing.B) {
	cfg := newBenchConfig(b)
	revisions := cfg.int(b, "BACKFILL_PLAN_REVISIONS", 1_000, 100_000)
	if revisions < 1 {
		b.Fatal("BACKFILL_PLAN_REVISIONS must be positive")
	}
	state := benchTempDir(b)
	fixture := generateRepoHistory(b, state, 1, revisions)
	d := newBenchDaemon(state)
	d.hosts = newHostRegistry(0)
	const repo = "bench-repo-000"
	if err := d.savePipeline(&pipelineRec{
		Pipeline: client.Pipeline{
			Name:      "bench-plan",
			Transform: &client.Transform{Image: "alpine"},
			Input:     &client.Input{Repo: repo, Branch: "master", Glob: "/*"},
		},
		State:   stateRunning,
		Version: 2,
	}); err != nil {
		b.Fatalf("seed planning pipeline: %v", err)
	}
	if _, err := d.store.HeadCommitRec(repo, "master"); err != nil {
		b.Fatalf("fixture head for %s: %v", repo, err)
	}
	req := backfill.Request{
		Repo:              repo,
		Branches:          []string{"master"},
		MaxConcurrency:    4,
		DestinationBranch: "backfill",
		Downstream:        backfill.PolicyNone,
	}
	clientImpl := daemonBackfillClient{d: d}

	b.ReportAllocs()
	b.ResetTimer()
	memBefore := readBenchMem()
	var wall time.Duration
	var last *backfill.Plan
	for i := 0; i < b.N; i++ {
		start := time.Now()
		plan, perr := backfill.BuildPlan(clientImpl, req)
		wall += time.Since(start)
		if perr != nil {
			b.Fatalf("BuildPlan over %d revisions: %v", revisions, perr)
		}
		last = plan
	}
	memAfter := readBenchMem()
	b.StopTimer()
	if last == nil {
		b.Fatal("backfill planning benchmark ran no operations")
	}
	if got := len(last.Revisions); got != revisions {
		b.Fatalf("plan revisions = %d, want %d", got, revisions)
	}
	if got := len(last.PlannedJobs); got != revisions {
		b.Fatalf("plan planned jobs = %d, want %d", got, revisions)
	}
	if last.EstimatedJobCount != revisions {
		b.Fatalf("plan estimated jobs = %d, want %d", last.EstimatedJobCount, revisions)
	}
	planBytes := 0
	if raw, err := json.Marshal(last); err == nil {
		planBytes = len(raw)
	}
	reportBenchMetrics(b, wall, fixture, memBefore, memAfter, map[string]float64{
		"revisions":      float64(revisions),
		"planned_jobs":   float64(len(last.PlannedJobs)),
		"plan_bytes":     float64(planBytes),
		"plan_mb":        float64(planBytes) / (1 << 20),
		"affected_pipes": float64(len(last.AffectedPipelines)),
	})
}

// ---- worker input transfer ----

// benchTransferReceiver is the test-side worker endpoint for the transfer
// scenario. It decodes the production ExecRequest wire payload (JSON with
// base64 file contents), verifies every file digest when present, and replies
// with a zero-exit execution.ExecResult. It deliberately does not run a container or
// materialize files to disk; those worker-local steps are outside the measured
// control-plane-to-worker transfer boundary.
type benchTransferReceiver struct {
	mu    sync.Mutex
	err   string
	files atomic.Int64
	bytes atomic.Int64
}

func (r *benchTransferReceiver) setErr(msg string) {
	r.mu.Lock()
	if r.err == "" {
		r.err = msg
	}
	r.mu.Unlock()
}

func (r *benchTransferReceiver) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	defer req.Body.Close()
	var payload execution.ExecRequest
	if err := json.NewDecoder(req.Body).Decode(&payload); err != nil {
		r.setErr("decode exec request: " + err.Error())
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	var files, bytes int64
	for _, side := range payload.Sides {
		for _, f := range side.Files {
			files++
			bytes += int64(len(f.Data))
			if f.Digest != "" {
				if got := cache.Digest(f.Data); got != f.Digest {
					r.setErr(fmt.Sprintf("digest mismatch for %s", f.Path))
					http.Error(w, "digest mismatch", http.StatusBadRequest)
					return
				}
			}
		}
	}
	if files == 0 || bytes == 0 {
		r.setErr("empty input shipment")
		http.Error(w, "empty shipment", http.StatusBadRequest)
		return
	}
	r.files.Add(files)
	r.bytes.Add(bytes)
	writeJSON(w, execution.ExecResult{PrimaryCode: 0})
}

func (r *benchTransferReceiver) getErr() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.err
}

type benchTransferFile struct {
	name   string
	data   []byte
	digest string
}

func benchTransferPattern(size int64, maxFiles, seed int) []benchTransferFile {
	if size <= 0 || maxFiles <= 0 {
		return nil
	}
	files := maxFiles
	if int64(files) > size {
		files = int(size)
	}
	out := make([]benchTransferFile, files)
	per := size / int64(files)
	extra := int(size % int64(files))
	for i := 0; i < files; i++ {
		sz := per
		if i == files-1 {
			sz += int64(extra)
		}
		data := benchPayload(seed+i, int(sz))
		out[i] = benchTransferFile{
			name:   fmt.Sprintf("input-%04d.dat", i),
			data:   data,
			digest: cache.Digest(data),
		}
	}
	return out
}

// BenchmarkWorkerInputTransfer models the control-plane-to-worker input
// shipment path: production execOnHost JSON-marshals an ExecRequest containing
// file bytes (base64 in JSON), POSTs it to the /exec endpoint, and decodes the
// reply. To bound live memory the configured total is sent as a sequence of
// shipments of at most WORKER_TRANSFER_CHUNK_BYTES; deterministic payload
// buffers are reused across shipments, so the wire volume equals the target
// (10 GiB full mode) while memory stays bounded to roughly one chunk plus its
// JSON encoding. Default full mode transfers 10 GiB in 160 64 MiB shipments.
func BenchmarkWorkerInputTransfer(b *testing.B) {
	cfg := newBenchConfig(b)
	totalBytes := cfg.int64(b, "WORKER_TRANSFER_BYTES", 16<<20, 10<<30)
	chunkBytes := cfg.int64(b, "WORKER_TRANSFER_CHUNK_BYTES", 4<<20, 64<<20)
	filesPer := cfg.int(b, "WORKER_TRANSFER_FILES", 4, 16)
	if totalBytes < 1 {
		b.Fatal("WORKER_TRANSFER_BYTES must be positive")
	}
	if chunkBytes < 1 {
		b.Fatal("WORKER_TRANSFER_CHUNK_BYTES must be positive")
	}
	if filesPer < 1 {
		b.Fatal("WORKER_TRANSFER_FILES must be positive")
	}
	if chunkBytes > totalBytes {
		chunkBytes = totalBytes
	}

	setupStart := time.Now()
	patterns := map[int64][]benchTransferFile{}
	uniqueBytes := int64(0)
	uniqueFiles := 0
	for remaining := totalBytes; remaining > 0; {
		size := chunkBytes
		if remaining < size {
			size = remaining
		}
		if _, ok := patterns[size]; !ok {
			pattern := benchTransferPattern(size, filesPer, uniqueFiles*1000)
			patterns[size] = pattern
			uniqueFiles += len(pattern)
			for _, f := range pattern {
				uniqueBytes += int64(len(f.data))
			}
		}
		remaining -= size
	}
	shipments := int64(0)
	filesPerOp := int64(0)
	for remaining := totalBytes; remaining > 0; {
		size := chunkBytes
		if remaining < size {
			size = remaining
		}
		shipments++
		filesPerOp += int64(len(patterns[size]))
		remaining -= size
	}

	receiver := &benchTransferReceiver{}
	srv := httptest.NewServer(receiver)
	b.Cleanup(srv.Close)
	host := &execHost{Name: "bench-transfer-worker", Addr: strings.TrimPrefix(srv.URL, "http://")}
	d := &daemon{name: "bench"}
	setupDur := time.Since(setupStart)
	fixture := fixtureStats{Files: uniqueFiles, Bytes: uniqueBytes, Setup: setupDur}

	b.ReportAllocs()
	b.ResetTimer()
	memBefore := readBenchMem()
	var wall time.Duration
	latencies := make([]time.Duration, 0, int(shipments)*b.N)
	for iter := 0; iter < b.N; iter++ {
		iterStart := time.Now()
		remaining := totalBytes
		shipmentIdx := 0
		for remaining > 0 {
			size := chunkBytes
			if remaining < size {
				size = remaining
			}
			pattern := patterns[size]
			files := make([]execution.ShipFile, len(pattern))
			for i, f := range pattern {
				files[i] = execution.ShipFile{
					Path:   fmt.Sprintf("shipment-%06d/%s", shipmentIdx, f.name),
					Data:   f.data,
					Digest: f.digest,
				}
			}
			req := execution.ExecRequest{
				JobID: fmt.Sprintf("bench-transfer-%d", iter),
				Index: shipmentIdx,
				Image: "alpine",
				Sides: []execution.ExecSide{{Name: "in", Files: files}},
			}
			shipStart := time.Now()
			res, err := d.execOnHost(context.Background(), host, req)
			lat := time.Since(shipStart)
			if err != nil {
				b.Fatalf("shipment %d (%d bytes): %v", shipmentIdx, size, err)
			}
			if res.Error != "" || res.PrimaryCode != 0 {
				b.Fatalf("shipment %d: primary=%d error=%q", shipmentIdx, res.PrimaryCode, res.Error)
			}
			latencies = append(latencies, lat)
			remaining -= size
			shipmentIdx++
		}
		wall += time.Since(iterStart)
	}
	memAfter := readBenchMem()
	b.StopTimer()
	if got := receiver.getErr(); got != "" {
		b.Fatalf("receiver: %s", got)
	}
	if got := receiver.bytes.Load(); got != totalBytes*int64(b.N) {
		b.Fatalf("receiver bytes = %d, want %d", got, totalBytes*int64(b.N))
	}
	if got := receiver.files.Load(); got != filesPerOp*int64(b.N) {
		b.Fatalf("receiver files = %d, want %d", got, filesPerOp*int64(b.N))
	}
	extra := map[string]float64{
		"transfer_bytes":  float64(totalBytes),
		"transfer_mb":     float64(totalBytes) / (1 << 20),
		"chunk_bytes":     float64(chunkBytes),
		"transfers":       float64(shipments),
		"files":           float64(filesPerOp),
		"throughput_mb_s": float64(totalBytes) * float64(b.N) / wall.Seconds() / (1 << 20),
	}
	benchLatencyExtra("latency_", latencies, extra)
	reportBenchMetrics(b, wall, fixture, memBefore, memAfter, extra)
}

// ---- directory ingestion ----

// benchWatchRemote is an in-memory watch.Remote that verifies commit lifecycle
// ordering and counts published files/bytes without storing content. It models
// the watch publication contract (start commit -> put/delete files -> finish)
// while bounding full-mode memory; it does not persist blobs/commit records or
// run HTTP/delivery/job creation, so the measured boundary is watch scan,
// stability checks, hashing, journal writes, and batch publication calls.
type benchWatchRemote struct {
	mu       sync.Mutex
	next     int
	commits  map[string]bool // commit id -> finished
	puts     int64
	bytes    int64
	deletes  int64
	finished int64
}

func newBenchWatchRemote() *benchWatchRemote {
	return &benchWatchRemote{commits: map[string]bool{}}
}

func (r *benchWatchRemote) StartCommit(repo, branch, description string) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.next++
	id := fmt.Sprintf("%016x", r.next)
	r.commits[id] = false
	return id, nil
}

func (r *benchWatchRemote) PutFile(commitID, path string, data []byte) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	finished, ok := r.commits[commitID]
	if !ok || finished {
		return fmt.Errorf("commit %s is not open", commitID)
	}
	if path == "" {
		return fmt.Errorf("empty path")
	}
	r.puts++
	r.bytes += int64(len(data))
	return nil
}

func (r *benchWatchRemote) DeleteFile(commitID, path string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	finished, ok := r.commits[commitID]
	if !ok || finished {
		return fmt.Errorf("commit %s is not open", commitID)
	}
	r.deletes++
	return nil
}

func (r *benchWatchRemote) FinishCommit(commitID, description string) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	finished, ok := r.commits[commitID]
	if !ok {
		return "", fmt.Errorf("commit %s not found", commitID)
	}
	if finished {
		return "", fmt.Errorf("commit %s already finished", commitID)
	}
	r.commits[commitID] = true
	r.finished++
	return commitID, nil
}

func (r *benchWatchRemote) InspectCommit(commitID string) (watch.CommitState, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	finished, ok := r.commits[commitID]
	if !ok {
		return watch.CommitState{}, false, nil
	}
	return watch.CommitState{ID: commitID, Finished: finished}, true, nil
}

func (r *benchWatchRemote) DeleteCommit(commitID string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.commits[commitID]; ok {
		r.commits[commitID] = true
		r.deletes++
	}
	return nil
}

// BenchmarkDirectoryIngestion runs production watch Engine.Sync over a
// generated source tree: stable-read scan, hashing, diff, durable journal
// writes, and one batched publication through the Remote lifecycle. Smoke
// defaults to 1,000 files; full mode ingests 100,000 files in one revision.
func BenchmarkDirectoryIngestion(b *testing.B) {
	cfg := newBenchConfig(b)
	files := cfg.int(b, "INGEST_FILES", 1_000, 100_000)
	fileBytes := cfg.int(b, "INGEST_FILE_BYTES", 256, 256)
	if files < 1 {
		b.Fatal("INGEST_FILES must be positive")
	}
	if fileBytes < 0 {
		b.Fatal("INGEST_FILE_BYTES must be non-negative")
	}
	state := benchTempDir(b)
	source := filepath.Join(state, "source")
	if err := os.MkdirAll(source, 0o755); err != nil {
		b.Fatalf("create source dir: %v", err)
	}
	journal := filepath.Join(state, "watch-journal.json")
	setupStart := time.Now()
	var bytesWritten atomic.Int64
	err := runParallel(files, benchWorkers(), func(i int) error {
		dir := filepath.Join(source, fmt.Sprintf("d%03d", i/256))
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
		data := benchPayload(i, fileBytes)
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("file-%06d.dat", i)), data, 0o644); err != nil {
			return err
		}
		bytesWritten.Add(int64(len(data)))
		return nil
	})
	if err != nil {
		b.Fatalf("generate %d ingestion files: %v", files, err)
	}
	fixture := fixtureStats{Files: files, Bytes: bytesWritten.Load(), Setup: time.Since(setupStart)}

	b.ReportAllocs()
	b.ResetTimer()
	memBefore := readBenchMem()
	var wall time.Duration
	var lastRes watch.Result
	var lastRemote *benchWatchRemote
	for iter := 0; iter < b.N; iter++ {
		if iter > 0 {
			b.StopTimer()
			_ = os.Remove(journal)
			b.StartTimer()
		}
		remote := newBenchWatchRemote()
		engine, err := watch.New(watch.Config{
			Root:        source,
			Target:      watch.Target{Repo: "bench-ingest", Branch: "master"},
			JournalPath: journal,
		}, remote)
		if err != nil {
			b.Fatalf("watch.New: %v", err)
		}
		start := time.Now()
		res, err := engine.Sync()
		wall += time.Since(start)
		if err != nil {
			b.Fatalf("watch Sync over %d files: %v", files, err)
		}
		lastRes = res
		lastRemote = remote
	}
	memAfter := readBenchMem()
	b.StopTimer()
	if lastRemote == nil {
		b.Fatal("directory ingestion benchmark ran no operations")
	}
	if !lastRes.Published || len(lastRes.Changes) != files {
		b.Fatalf("watch result published=%t changes=%d, want true/%d", lastRes.Published, len(lastRes.Changes), files)
	}
	if lastRemote.puts != int64(files) || lastRemote.bytes != int64(files)*int64(fileBytes) {
		b.Fatalf("remote puts=%d bytes=%d, want %d/%d", lastRemote.puts, lastRemote.bytes, files, int64(files)*int64(fileBytes))
	}
	if lastRemote.deletes != 0 || lastRemote.finished != 1 {
		b.Fatalf("remote deletes=%d finished=%d, want 0/1", lastRemote.deletes, lastRemote.finished)
	}
	var journalBytes int64
	if st, err := os.Stat(journal); err == nil {
		journalBytes = st.Size()
	} else {
		b.Fatalf("watch journal missing: %v", err)
	}
	reportBenchMetrics(b, wall, fixture, memBefore, memAfter, map[string]float64{
		"ingested_files":   float64(files),
		"ingest_bytes":     float64(fixture.Bytes),
		"ingest_mb":        float64(fixture.Bytes) / (1 << 20),
		"changes":          float64(len(lastRes.Changes)),
		"remote_puts":      float64(lastRemote.puts),
		"remote_bytes":     float64(lastRemote.bytes),
		"journal_bytes":    float64(journalBytes),
		"throughput_mb_s":  float64(fixture.Bytes) * float64(b.N) / wall.Seconds() / (1 << 20),
		"files_per_second": float64(files) * float64(b.N) / wall.Seconds(),
	})
}

// ---- dashboard queries ----

func generateDashboardJobs(b *testing.B, state string, jobs int, pipelines []string) fixtureStats {
	b.Helper()
	start := time.Now()
	jobsDir := filepath.Join(state, "jobs")
	if err := os.MkdirAll(jobsDir, 0o755); err != nil {
		b.Fatalf("create dashboard jobs dir: %v", err)
	}
	var bytesWritten atomic.Int64
	err := runParallel(jobs, benchWorkers(), func(i int) error {
		id := fmt.Sprintf("bench-dash-job-%07d", i)
		dir := filepath.Join(jobsDir, id)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
		pipe := pipelines[i%len(pipelines)]
		stateName := stateSuccess
		if i%10 == 0 {
			stateName = stateFailure
		}
		body := fmt.Sprintf(`{"id":%q,"pipeline":%q,"state":%q,"started":"2026-01-01T00:00:00Z","finished":"2026-01-01T00:00:01Z","version":1,"outputCommit":"%016x"}`, id, pipe, stateName, i+1)
		if err := os.WriteFile(filepath.Join(dir, "job.json"), []byte(body), 0o644); err != nil {
			return err
		}
		bytesWritten.Add(int64(len(body)))
		return nil
	})
	if err != nil {
		b.Fatalf("generate %d dashboard jobs: %v", jobs, err)
	}
	return fixtureStats{Files: jobs, Bytes: bytesWritten.Load(), Setup: time.Since(start)}
}

// BenchmarkDashboardQueries drives the read-only dashboard API through a real
// loopback HTTP server with concurrent clients. Each client performs a
// dashboard refresh sequence: pipelines, recent jobs, hosts, health, DAG,
// version, services, and a filtered jobs page. It reports per-request and
// per-refresh p50/p95/p99 latencies, throughput, and response bytes.
func BenchmarkDashboardQueries(b *testing.B) {
	cfg := newBenchConfig(b)
	clients := cfg.int(b, "DASHBOARD_CLIENTS", 8, 100)
	refreshes := cfg.int(b, "DASHBOARD_REFRESHES", 1, 1)
	jobs := cfg.int(b, "DASHBOARD_JOBS", 200, 5_000)
	pipelines := cfg.int(b, "DASHBOARD_PIPELINES", 8, 32)
	hosts := cfg.int(b, "DASHBOARD_HOSTS", 4, 16)
	if clients < 1 || refreshes < 1 || jobs < 1 || pipelines < 1 || hosts < 1 {
		b.Fatal("dashboard client, refresh, job, pipeline, and host counts must be positive")
	}

	setupStart := time.Now()
	state := benchTempDir(b)
	repoFixture := generateRepoHistory(b, state, 2, 5)
	d := newBenchDaemon(state)
	d.hosts = newHostRegistry(30 * time.Minute)
	for i := 0; i < hosts; i++ {
		d.hosts.register(fmt.Sprintf("bench-host-%03d", i), fmt.Sprintf("127.0.0.1:%d", 18000+i), []string{"bench"}, nil)
	}
	pipeNames := make([]string, pipelines)
	for i := 0; i < pipelines; i++ {
		name := fmt.Sprintf("bench-pipe-%02d", i)
		pipeNames[i] = name
		repo := fmt.Sprintf("bench-repo-%03d", i%2)
		if err := d.savePipeline(&pipelineRec{
			Pipeline: client.Pipeline{
				Name:      name,
				Transform: &client.Transform{Image: "alpine"},
				Input:     &client.Input{Repo: repo, Branch: "master", Glob: "/*"},
			},
			State:   stateRunning,
			Version: 1,
		}); err != nil {
			b.Fatalf("save dashboard pipeline %s: %v", name, err)
		}
	}
	jobFixture := generateDashboardJobs(b, state, jobs, pipeNames)
	if err := d.jobIndex().Ensure(); err != nil {
		b.Fatalf("build dashboard job index: %v", err)
	}
	d.rebuildOutputJobIndex()
	fixture := fixtureStats{
		Files: repoFixture.Files + jobFixture.Files + pipelines + hosts,
		Bytes: repoFixture.Bytes + jobFixture.Bytes,
		Setup: time.Since(setupStart),
	}

	paths := []string{
		"/api/v1/pipelines",
		"/api/v1/jobs?history=0&limit=100",
		"/api/v1/hosts",
		"/api/v1/health",
		"/api/v1/dag?format=json",
		"/api/v1/version",
		"/api/v1/services",
		"/api/v1/jobs/query?format=page&pipeline=" + pipeNames[0] + "&history=0&limit=100",
	}
	srv := httptest.NewServer(d.apiHandler())
	b.Cleanup(srv.Close)
	tr := &http.Transport{
		MaxIdleConns:        clients * 2,
		MaxIdleConnsPerHost: clients * 2,
		MaxConnsPerHost:     clients * 2,
		DisableCompression:  true,
	}
	b.Cleanup(tr.CloseIdleConnections)
	httpClient := &http.Client{Transport: tr, Timeout: 5 * time.Minute}

	type dashClientResult struct {
		refreshLat []time.Duration
		reqLat     []time.Duration
		bytes      int64
		err        error
	}

	requestsPerRefresh := len(paths)
	perIterRequests := clients * refreshes * requestsPerRefresh
	b.ReportAllocs()
	b.ResetTimer()
	memBefore := readBenchMem()
	var wall time.Duration
	var allReqLat, allRefreshLat []time.Duration
	var totalBytes int64
	for iter := 0; iter < b.N; iter++ {
		results := make([]dashClientResult, clients)
		startBarrier := make(chan struct{})
		var ready sync.WaitGroup
		var wg sync.WaitGroup
		for i := 0; i < clients; i++ {
			wg.Add(1)
			ready.Add(1)
			go func(idx int) {
				defer wg.Done()
				res := dashClientResult{
					refreshLat: make([]time.Duration, 0, refreshes),
					reqLat:     make([]time.Duration, 0, refreshes*requestsPerRefresh),
				}
				ready.Done()
				<-startBarrier
				for r := 0; r < refreshes; r++ {
					refreshStart := time.Now()
					for _, p := range paths {
						reqStart := time.Now()
						resp, err := httpClient.Get(srv.URL + p)
						if err != nil {
							res.err = fmt.Errorf("client %d refresh %d %s: %w", idx, r, p, err)
							return
						}
						n, rerr := io.Copy(io.Discard, resp.Body)
						_ = resp.Body.Close()
						if rerr != nil {
							res.err = fmt.Errorf("client %d refresh %d %s read: %w", idx, r, p, rerr)
							return
						}
						if resp.StatusCode != http.StatusOK {
							res.err = fmt.Errorf("client %d refresh %d %s status %d", idx, r, p, resp.StatusCode)
							return
						}
						if n == 0 {
							res.err = fmt.Errorf("client %d refresh %d %s empty response", idx, r, p)
							return
						}
						res.bytes += n
						res.reqLat = append(res.reqLat, time.Since(reqStart))
					}
					res.refreshLat = append(res.refreshLat, time.Since(refreshStart))
				}
				results[idx] = res
			}(i)
		}
		ready.Wait()
		waveStart := time.Now()
		close(startBarrier)
		wg.Wait()
		wall += time.Since(waveStart)
		for _, res := range results {
			if res.err != nil {
				b.Fatalf("dashboard wave: %v", res.err)
			}
			allReqLat = append(allReqLat, res.reqLat...)
			allRefreshLat = append(allRefreshLat, res.refreshLat...)
			totalBytes += res.bytes
		}
	}
	memAfter := readBenchMem()
	b.StopTimer()
	if len(allReqLat) != perIterRequests*b.N {
		b.Fatalf("dashboard requests = %d, want %d", len(allReqLat), perIterRequests*b.N)
	}
	extra := map[string]float64{
		"clients":              float64(clients),
		"refreshes_per_client": float64(refreshes),
		"requests":             float64(perIterRequests),
		"total_requests":       float64(len(allReqLat)),
		"response_bytes":       float64(totalBytes) / float64(b.N),
		"response_mb":          float64(totalBytes) / float64(b.N) / (1 << 20),
		"throughput_rps":       float64(len(allReqLat)) / wall.Seconds(),
		"jobs":                 float64(jobs),
		"job_pipelines":        float64(pipelines),
		"job_hosts":            float64(hosts),
	}
	benchLatencyExtra("latency_", allReqLat, extra)
	benchLatencyExtra("refresh_", allRefreshLat, extra)
	reportBenchMetrics(b, wall, fixture, memBefore, memAfter, extra)
}

// ---- backup under sustained write load ----

type benchLoadWriterStats struct {
	started         int64
	completedDuring int64
	overlap         int64
	commits         int64
	bytes           int64
	latencies       []time.Duration
}

type benchLoadWriter struct {
	index   int
	repo    string
	payload []byte
	seq     int
	stats   benchLoadWriterStats
}

func benchLoadWriteCommit(st *store.Store, w *benchLoadWriter) error {
	cm, err := st.StartCommit(w.repo, "master", "backup-load")
	if err != nil {
		return err
	}
	if err := st.OverwriteFile(cm.ID, fmt.Sprintf("f-%06d.dat", w.seq), w.payload); err != nil {
		return err
	}
	if _, err := st.FinishCommit(cm.ID, "", false); err != nil {
		return err
	}
	return nil
}

// benchBackupLoadSession owns the writer goroutines for one backup-under-load
// measurement. Writers warm up one commit first, then wait on resume; begin
// marks measurement active and releases them, and end stops and joins them
// while collecting any writer errors.
type benchBackupLoadSession struct {
	writerList []*benchLoadWriter
	wg         sync.WaitGroup
	warm       chan error
	resume     chan struct{}
	stop       chan struct{}
	measuring  atomic.Bool
}

func startBackupLoadSession(b *testing.B, st *store.Store, prefix string, writers, payloadBytes, seedBase int) *benchBackupLoadSession {
	b.Helper()
	s := &benchBackupLoadSession{
		writerList: make([]*benchLoadWriter, writers),
		warm:       make(chan error, writers),
		resume:     make(chan struct{}),
		stop:       make(chan struct{}),
	}
	for w := 0; w < writers; w++ {
		wr := &benchLoadWriter{
			index:   w,
			repo:    fmt.Sprintf("%s-%02d", prefix, w),
			payload: benchPayload(seedBase+w, payloadBytes),
		}
		s.writerList[w] = wr
		s.wg.Add(1)
		go func(wr *benchLoadWriter) {
			defer s.wg.Done()
			wr.seq++
			if err := benchLoadWriteCommit(st, wr); err != nil {
				s.warm <- fmt.Errorf("writer %d warmup: %w", wr.index, err)
				<-s.stop
				return
			}
			s.warm <- nil
			<-s.resume
			for {
				select {
				case <-s.stop:
					return
				default:
				}
				startEpoch := s.measuring.Load()
				start := time.Now()
				wr.seq++
				err := benchLoadWriteCommit(st, wr)
				lat := time.Since(start)
				endEpoch := s.measuring.Load()
				if err != nil {
					s.warm <- fmt.Errorf("writer %d commit: %w", wr.index, err)
					return
				}
				if startEpoch || endEpoch {
					wr.stats.overlap++
					if startEpoch {
						wr.stats.started++
					}
					if endEpoch {
						wr.stats.completedDuring++
					}
					wr.stats.commits++
					wr.stats.bytes += int64(len(wr.payload))
					wr.stats.latencies = append(wr.stats.latencies, lat)
				}
			}
		}(wr)
	}
	var warmErr error
	for w := 0; w < writers; w++ {
		if err := <-s.warm; err != nil && warmErr == nil {
			warmErr = err
		}
	}
	if warmErr != nil {
		close(s.resume)
		close(s.stop)
		s.wg.Wait()
		b.Fatalf("backup write load warmup: %v", warmErr)
	}
	return s
}

func (s *benchBackupLoadSession) begin() {
	s.measuring.Store(true)
	close(s.resume)
}

// end stops measurement, stops/joins writers, and returns any writer error
// reported after warm-up.
func (s *benchBackupLoadSession) end() []error {
	s.measuring.Store(false)
	close(s.stop)
	s.wg.Wait()
	var errs []error
	for {
		select {
		case err := <-s.warm:
			if err != nil {
				errs = append(errs, err)
			}
		default:
			return errs
		}
	}
}

// BenchmarkBackupUnderLoad runs production backupH (tar+gzip+SHA-256
// manifest, store capture under the store write lock) while writer goroutines
// continuously commit and overwrite files in the same store. Each writer does
// one warm-up commit before measurement; during measurement they loop until
// the backup finishes. The metrics report backup wall/archive bytes and the
// overlapping writer operations, payload bytes, and write-operation latency
// (including time queued behind the store lock held by backup).
func BenchmarkBackupUnderLoad(b *testing.B) {
	cfg := newBenchConfig(b)
	blobs := cfg.int(b, "BACKUP_OBJECTS", 500, 20_000)
	blobSize := cfg.int(b, "BACKUP_OBJECT_SIZE", 1024, 1024)
	repos := cfg.int(b, "BACKUP_REPOS", 4, 20)
	commitsPerRepo := cfg.int(b, "BACKUP_COMMITS_PER_REPO", 2, 25)
	writers := cfg.int(b, "BACKUP_LOAD_WRITERS", 2, 8)
	payloadBytes := cfg.int(b, "BACKUP_LOAD_WRITE_BYTES", 512, 4096)
	if writers < 1 {
		b.Fatal("BACKUP_LOAD_WRITERS must be positive")
	}
	if payloadBytes < 1 {
		b.Fatal("BACKUP_LOAD_WRITE_BYTES must be positive")
	}
	state := benchTempDir(b)
	fixture, st := generateBackupState(b, state, blobs, blobSize, repos, commitsPerRepo)
	if fixture.Setup == 0 {
		b.Fatal("backup fixture produced no setup measurement")
	}

	prepStart := time.Now()
	prepared := startBackupLoadSession(b, st, "bench-load-0", writers, payloadBytes, 1_000_000)
	fixture.Setup += time.Since(prepStart)

	b.ReportAllocs()
	b.ResetTimer()
	memBefore := readBenchMem()
	var memAfter benchMemSnapshot
	var wall time.Duration
	var totalArchiveBytes int64
	var totalStarted, totalCompletedDuring, totalOverlap, totalCommits, totalWriteBytes int64
	var allLatencies []time.Duration

	for iter := 0; iter < b.N; iter++ {
		session := prepared
		prepared = nil
		if session == nil {
			b.StopTimer()
			session = startBackupLoadSession(b, st, fmt.Sprintf("bench-load-%d", iter), writers, payloadBytes, 1_000_000+iter*100)
			b.StartTimer()
		}
		backupDaemon := &daemon{state: state, store: st, running: map[string]*runningJob{}}
		bw := &benchBackupWriter{}
		session.begin()
		start := time.Now()
		backupErr := backupDaemon.backupH(bw, newBenchBackupRequest())
		wall += time.Since(start)
		// Snapshot resources at backup completion, before stopping/joining
		// any writers still finishing their last overlapping operation.
		if iter == b.N-1 {
			memAfter = readBenchMem()
		}
		writerErrs := session.end()
		if backupErr != nil {
			b.Fatalf("backup under write load: %v", backupErr)
		}
		if len(writerErrs) > 0 {
			b.Fatalf("backup write load: %v", writerErrs[0])
		}
		if bw.bytes == 0 {
			b.Fatal("backup produced an empty archive")
		}
		totalArchiveBytes += bw.bytes
		for _, wr := range session.writerList {
			totalStarted += wr.stats.started
			totalCompletedDuring += wr.stats.completedDuring
			totalOverlap += wr.stats.overlap
			totalCommits += wr.stats.commits
			totalWriteBytes += wr.stats.bytes
			allLatencies = append(allLatencies, wr.stats.latencies...)
		}
	}
	b.StopTimer()

	iters := float64(b.N)
	if iters < 1 {
		iters = 1
	}
	if totalStarted < int64(writers)*int64(b.N) {
		b.Fatalf("writer load did not run during backup: started=%d want >= %d", totalStarted, int64(writers)*int64(b.N))
	}
	archiveBytes := float64(totalArchiveBytes) / iters
	extra := map[string]float64{
		"archive_bytes":           archiveBytes,
		"archive_mb":              archiveBytes / (1 << 20),
		"archive_mb_s":            float64(totalArchiveBytes) / (1 << 20) / wall.Seconds(),
		"writers":                 float64(writers),
		"write_payload_bytes":     float64(payloadBytes),
		"writes_started_during":   float64(totalStarted) / iters,
		"writes_completed_during": float64(totalCompletedDuring) / iters,
		"writes_overlapping":      float64(totalOverlap) / iters,
		"writer_commits":          float64(totalCommits) / iters,
		"writer_bytes":            float64(totalWriteBytes) / iters,
	}
	benchLatencyExtra("write_latency_", allLatencies, extra)
	reportBenchMetrics(b, wall, fixture, memBefore, memAfter, extra)
}
