package main

// Index and query benchmark fixtures for the qualification workloads:
//
//   - 100,000 jobs                (job index filtered/input/output pages)
//   - 10,000 revisions            (durable revision rows + provenance index lookups)
//   - 100-stage DAG               (dataset lineage + impact over a 100-pipeline chain)
//   - 1,000 consumers             (dataset consumers/impact direct fan-out)
//   - 1,000,000 compare entries   (dataset diff with a bounded 100-path page validation)
//
// Nothing here runs during a normal `go test .`: every entry point is a
// Benchmark* function. Smoke defaults are bounded and fast; SANDMAN_BENCH_MODE=full
// selects the audited target sizes. Each workload can be sized down (never above
// its documented audited bound) with SANDMAN_BENCH_INDEX_<KNOB>.
//
// The query paths are exercised through the real HTTP handler and verify result
// counts plus index-use invariants (no historical job-directory scans and no
// derived-index rebuilds on the steady-state query path). Timing budgets are
// deliberately not asserted in Go tests; the budget configs evaluate recorded
// metrics instead.

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"sandman/client"
	jobindex "sandman/internal/jobs/index"
	"sandman/internal/provenance"
	"sandman/internal/store"
)

const (
	idxBenchJobsTarget      = 100_000
	idxBenchRevisionsTarget = 10_000
	idxBenchDagTarget       = 100
	idxBenchConsumersTarget = 1_000
	idxBenchCompareTarget   = 1_000_000

	idxBenchJobInputBuckets = 100
	idxBenchDiffPageLimit   = 100
)

func idxBenchBoundedSize(b *testing.B, cfg benchConfig, env string, smoke, full, maximum int) int {
	b.Helper()
	n := cfg.int(b, env, smoke, full)
	if n < 1 {
		b.Fatalf("SANDMAN_BENCH_%s must be positive", env)
	}
	if n > maximum {
		b.Fatalf("SANDMAN_BENCH_%s=%d exceeds the bounded fixture maximum %d", env, n, maximum)
	}
	return n
}

type idxBenchRun struct {
	samples          int
	queriesPerSample int
	fixture          fixtureStats
	extra            map[string]float64
	do               func(sample int) error
	verify           func(extra map[string]float64) error
}

func runIdxBenchmark(b *testing.B, run idxBenchRun) {
	b.Helper()
	if run.samples < 1 {
		b.Fatalf("samples must be positive")
	}
	if run.queriesPerSample < 1 {
		run.queriesPerSample = 1
	}
	if run.extra == nil {
		run.extra = map[string]float64{}
	}
	b.ReportAllocs()
	b.ResetTimer()
	memBefore := readBenchMem()
	start := time.Now()
	latencies := make([]time.Duration, 0, run.samples*run.queriesPerSample*b.N)
	for iter := range b.N {
		for s := range run.samples {
			reqStart := time.Now()
			if err := run.do(iter*run.samples + s); err != nil {
				b.Fatalf("sample %d: %v", s, err)
			}
			latencies = append(latencies, time.Since(reqStart))
		}
	}
	wall := time.Since(start)
	memAfter := readBenchMem()
	b.StopTimer()
	if run.verify != nil {
		if err := run.verify(run.extra); err != nil {
			b.Fatal(err)
		}
	}
	requestsPerOp := run.samples * run.queriesPerSample
	totalRequests := requestsPerOp * b.N
	run.extra["samples_per_op"] = float64(run.samples)
	run.extra["queries_per_sample"] = float64(run.queriesPerSample)
	run.extra["requests"] = float64(requestsPerOp)
	run.extra["total_requests"] = float64(totalRequests)
	run.extra["throughput_ops_per_s"] = float64(totalRequests) / wall.Seconds()
	benchLatencyExtra("latency_", latencies, run.extra)
	reportBenchMetrics(b, wall, run.fixture, memBefore, memAfter, run.extra)
}

func idxBenchGET(b *testing.B, h http.Handler, path string, check func(*httptest.ResponseRecorder) error) error {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		return fmt.Errorf("GET %s: status %d body=%s", path, rec.Code, rec.Body.String())
	}
	if check != nil {
		if err := check(rec); err != nil {
			return fmt.Errorf("GET %s: %w", path, err)
		}
	}
	return nil
}

// ---- 100k jobs ----

func idxBenchGenerateJobs(b *testing.B, state string, n int) fixtureStats {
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
		jobState := stateSuccess
		if i%2 == 1 {
			jobState = stateFailure
		}
		inputCommit := fmt.Sprintf("%016x", uint64(i%idxBenchJobInputBuckets+1))
		outputCommit := fmt.Sprintf("%016x", uint64(0x1000000000000)+uint64(i))
		body := fmt.Sprintf(
			`{"id":%q,"pipeline":"bench-pipeline","state":%q,"started":"2020-01-01T00:00:00Z","finished":"2020-01-01T00:00:01Z","inputCommits":[%q],"outputCommit":%q}`,
			id, jobState, inputCommit, outputCommit,
		)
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

func benchmarkIndexQueryJobs(b *testing.B) {
	cfg := newBenchConfig(b)
	n := idxBenchBoundedSize(b, cfg, "INDEX_JOBS", 2_000, idxBenchJobsTarget, idxBenchJobsTarget)
	samples := cfg.int(b, "INDEX_JOBS_SAMPLES", 20, 50)
	if samples < 1 {
		b.Fatal("SANDMAN_BENCH_INDEX_JOBS_SAMPLES must be positive")
	}
	successCount := (n + 1) / 2
	inputCommit := fmt.Sprintf("%016x", uint64(1))
	inputCount := (n + idxBenchJobInputBuckets - 1) / idxBenchJobInputBuckets
	firstOutputCommit := fmt.Sprintf("%016x", uint64(0x1000000000000))

	state := benchTempDir(b)
	fixture := idxBenchGenerateJobs(b, state, n)
	d := newBenchDaemon(state)
	d.hosts = newHostRegistry(0)
	if err := d.savePipeline(&pipelineRec{
		Pipeline: client.Pipeline{Name: "bench-pipeline"},
		State:    stateRunning,
		Version:  1,
	}); err != nil {
		b.Fatalf("seed pipeline: %v", err)
	}
	if err := d.jobIndex().Ensure(); err != nil {
		b.Fatalf("build job index: %v", err)
	}
	page, err := d.jobIndex().List(jobindex.Query{Limit: 1})
	if err != nil {
		b.Fatalf("seed query: %v", err)
	}
	if page.Total != n {
		b.Fatalf("job index has %d entries, want %d", page.Total, n)
	}
	handler := d.apiHandler()
	d.runtime().jobHistoryListings.Store(0)

	paths := []string{
		"/api/v1/jobs/query?format=page&pipeline=bench-pipeline&state=success&limit=100",
		fmt.Sprintf("/api/v1/jobs/query?format=page&inputCommit=%s&limit=100", inputCommit),
		fmt.Sprintf("/api/v1/jobs/query?format=page&outputCommit=%s&limit=10", firstOutputCommit),
	}
	checkPages := []func(*httptest.ResponseRecorder) error{
		func(rec *httptest.ResponseRecorder) error {
			var p jobindex.Page
			if err := json.Unmarshal(rec.Body.Bytes(), &p); err != nil {
				return fmt.Errorf("decode page: %w", err)
			}
			if p.Total != successCount || len(p.Jobs) != min(100, successCount) || p.HasMore != (successCount > 100) {
				return fmt.Errorf("success page total=%d jobs=%d hasMore=%t; want total=%d", p.Total, len(p.Jobs), p.HasMore, successCount)
			}
			return nil
		},
		func(rec *httptest.ResponseRecorder) error {
			var p jobindex.Page
			if err := json.Unmarshal(rec.Body.Bytes(), &p); err != nil {
				return fmt.Errorf("decode page: %w", err)
			}
			if p.Total != inputCount || len(p.Jobs) != min(100, inputCount) {
				return fmt.Errorf("input page total=%d jobs=%d; want total=%d", p.Total, len(p.Jobs), inputCount)
			}
			return nil
		},
		func(rec *httptest.ResponseRecorder) error {
			var p jobindex.Page
			if err := json.Unmarshal(rec.Body.Bytes(), &p); err != nil {
				return fmt.Errorf("decode page: %w", err)
			}
			if p.Total != 1 || len(p.Jobs) != 1 || p.Jobs[0].ID != "bench-job-0000000" {
				return fmt.Errorf("output page total=%d jobs=%d; want bench-job-0000000", p.Total, len(p.Jobs))
			}
			return nil
		},
	}

	runIdxBenchmark(b, idxBenchRun{
		samples:          samples,
		queriesPerSample: len(paths),
		fixture:          fixture,
		extra: map[string]float64{
			"jobs":                  float64(n),
			"success_jobs":          float64(successCount),
			"historical_jobs_scans": 0,
		},
		do: func(sample int) error {
			for i := range paths {
				if err := idxBenchGET(b, handler, paths[i], checkPages[i]); err != nil {
					return err
				}
			}
			return nil
		},
		verify: func(extra map[string]float64) error {
			scans := d.runtime().jobHistoryListings.Load()
			extra["historical_jobs_scans"] = float64(scans)
			if scans != 0 {
				return fmt.Errorf("job query scanned historical job records %d time(s)", scans)
			}
			return nil
		},
	})
}

// ---- 10k revisions ----

func idxBenchGenerateRevisions(b *testing.B, state string, n int) fixtureStats {
	b.Helper()
	start := time.Now()
	repo := "bench-rev"
	commitsDir := filepath.Join(state, "repos", repo, "commits")
	refsDir := filepath.Join(state, "repos", repo, "refs")
	jobsDir := filepath.Join(state, "jobs")
	for _, dir := range []string{commitsDir, refsDir, jobsDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			b.Fatalf("create fixture dir %s: %v", dir, err)
		}
	}
	var bytesWritten atomic.Int64
	var head atomic.Value
	err := runParallel(n, benchWorkers(), func(i int) error {
		commitID := fmt.Sprintf("%016x", uint64(i+1))
		jobID := fmt.Sprintf("bench-rev-%07d", i)
		parent := ""
		if i > 0 {
			parent = fmt.Sprintf("%016x", uint64(i))
		}
		commitBody := fmt.Sprintf(
			`{"id":%q,"repo":%q,"branch":"master","parentId":%q,"started":true,"finished":true,"createdAt":"2020-01-01T00:00:01Z","managedJobId":%q,"managedPipeline":%q}`,
			commitID, repo, parent, jobID, repo,
		)
		if err := os.WriteFile(filepath.Join(commitsDir, commitID+".json"), []byte(commitBody), 0o644); err != nil {
			return err
		}
		jobDir := filepath.Join(jobsDir, jobID)
		if err := os.MkdirAll(jobDir, 0o755); err != nil {
			return err
		}
		jobBody := fmt.Sprintf(
			`{"id":%q,"pipeline":%q,"state":"success","started":"2020-01-01T00:00:00Z","finished":"2020-01-01T00:00:01Z","version":1,"outputCommit":%q}`,
			jobID, repo, commitID,
		)
		if err := os.WriteFile(filepath.Join(jobDir, "job.json"), []byte(jobBody), 0o644); err != nil {
			return err
		}
		bytesWritten.Add(int64(len(commitBody) + len(jobBody)))
		if i == n-1 {
			head.Store(commitID)
		}
		return nil
	})
	if err != nil {
		b.Fatalf("generate %d revisions: %v", n, err)
	}
	headID, _ := head.Load().(string)
	if headID != "" {
		ref := headID + "\n"
		if err := os.WriteFile(filepath.Join(refsDir, "master"), []byte(ref), 0o644); err != nil {
			b.Fatalf("write branch ref: %v", err)
		}
		bytesWritten.Add(int64(len(ref)))
	}
	return fixtureStats{Files: n * 2, Bytes: bytesWritten.Load(), Setup: time.Since(start)}
}

func benchmarkIndexQueryRevisions(b *testing.B) {
	cfg := newBenchConfig(b)
	n := idxBenchBoundedSize(b, cfg, "INDEX_REVISIONS", 200, idxBenchRevisionsTarget, idxBenchRevisionsTarget)
	samples := cfg.int(b, "INDEX_REVISIONS_SAMPLES", 20, 50)
	if samples < 1 {
		b.Fatal("SANDMAN_BENCH_INDEX_REVISIONS_SAMPLES must be positive")
	}
	state := benchTempDir(b)
	fixture := idxBenchGenerateRevisions(b, state, n)
	d := newBenchDaemon(state)
	if err := d.jobIndex().Ensure(); err != nil {
		b.Fatalf("build job index: %v", err)
	}
	rebuildStart := time.Now()
	report, err := d.rebuildProvenanceIndex()
	rebuildWall := time.Since(rebuildStart)
	if err != nil {
		b.Fatalf("build provenance index: %v", err)
	}
	if report.Entries != n {
		b.Fatalf("provenance index entries = %d, want %d", report.Entries, n)
	}
	handler := d.apiHandler()
	d.runtime().jobHistoryListings.Store(0)
	d.runtime().provenanceRebuilds.Store(0)

	runIdxBenchmark(b, idxBenchRun{
		samples: samples,
		fixture: fixture,
		extra: map[string]float64{
			"revisions":             float64(n),
			"provenance_entries":    float64(report.Entries),
			"provenance_bytes":      float64(report.Bytes),
			"provenance_build_ms":   rebuildWall.Seconds() * 1000,
			"historical_jobs_scans": 0,
			"provenance_rebuilds":   0,
		},
		do: func(sample int) error {
			i := (sample*7919 + 13) % n
			commitID := fmt.Sprintf("%016x", uint64(i+1))
			jobID := fmt.Sprintf("bench-rev-%07d", i)
			path := fmt.Sprintf("/api/v1/repos/bench-rev/commits/%s/provenance", commitID)
			return idxBenchGET(b, handler, path, func(rec *httptest.ResponseRecorder) error {
				var rev provenance.RevisionProvenance
				if err := json.Unmarshal(rec.Body.Bytes(), &rev); err != nil {
					return fmt.Errorf("decode provenance: %w", err)
				}
				if !rev.Found || rev.Repo != "bench-rev" || rev.Commit != commitID ||
					len(rev.Producers) != 1 || rev.Producers[0].JobID != jobID {
					return fmt.Errorf("provenance = found:%t repo:%q commit:%q producers:%d", rev.Found, rev.Repo, rev.Commit, len(rev.Producers))
				}
				return nil
			})
		},
		verify: func(extra map[string]float64) error {
			scans := d.runtime().jobHistoryListings.Load()
			rebuilds := d.runtime().provenanceRebuilds.Load()
			extra["historical_jobs_scans"] = float64(scans)
			extra["provenance_rebuilds"] = float64(rebuilds)
			if scans != 0 {
				return fmt.Errorf("revision lookup scanned historical job records %d time(s)", scans)
			}
			if rebuilds != 0 {
				return fmt.Errorf("steady-state revision lookup rebuilt the provenance index %d time(s)", rebuilds)
			}
			return nil
		},
	})
}

// ---- 100-stage DAG ----

func idxBenchGenerateDAG(b *testing.B, state string, stages int) (fixtureStats, string) {
	b.Helper()
	start := time.Now()
	var bytesWritten atomic.Int64
	writeJSON := func(path string, v any) error {
		b, err := json.Marshal(v)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(path, b, 0o644); err != nil {
			return err
		}
		bytesWritten.Add(int64(len(b)))
		return nil
	}
	repoName := func(i int) string { return fmt.Sprintf("bench-dag-%03d", i) }
	commitID := func(i int) string { return fmt.Sprintf("%016x", uint64(0x2000000000000)+uint64(i)) }

	sourceRepo := repoName(0)
	sourceCommit := commitID(0)
	if err := writeJSON(filepath.Join(state, "repos", sourceRepo, "commits", sourceCommit+".json"), map[string]any{
		"id": sourceCommit, "repo": sourceRepo, "branch": "master",
		"started": true, "finished": true, "createdAt": "2020-01-01T00:00:00Z",
	}); err != nil {
		b.Fatalf("write source commit: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(state, "repos", sourceRepo, "refs"), 0o755); err != nil {
		b.Fatalf("create source refs: %v", err)
	}
	refBytes := []byte(sourceCommit + "\n")
	if err := os.WriteFile(filepath.Join(state, "repos", sourceRepo, "refs", "master"), refBytes, 0o644); err != nil {
		b.Fatalf("write source ref: %v", err)
	}
	bytesWritten.Add(int64(len(refBytes)))

	for i := 1; i <= stages; i++ {
		prevRepo := repoName(i - 1)
		repo := repoName(i)
		prevCommit := commitID(i - 1)
		curCommit := commitID(i)
		jobID := fmt.Sprintf("bench-dag-job-%03d", i)
		pipeline := repo
		commit := map[string]any{
			"id": curCommit, "repo": repo, "branch": "master",
			"started": true, "finished": true, "createdAt": "2020-01-01T00:00:01Z",
			"managedJobId": jobID, "managedPipeline": pipeline,
			"provenance": []string{prevCommit},
		}
		if err := writeJSON(filepath.Join(state, "repos", repo, "commits", curCommit+".json"), commit); err != nil {
			b.Fatalf("write stage %d commit: %v", i, err)
		}
		if err := os.MkdirAll(filepath.Join(state, "repos", repo, "refs"), 0o755); err != nil {
			b.Fatalf("create stage %d refs: %v", i, err)
		}
		ref := []byte(curCommit + "\n")
		if err := os.WriteFile(filepath.Join(state, "repos", repo, "refs", "master"), ref, 0o644); err != nil {
			b.Fatalf("write stage %d ref: %v", i, err)
		}
		bytesWritten.Add(int64(len(ref)))

		binding := inputBinding{Key: fmt.Sprintf("in%d", i), Name: fmt.Sprintf("in%d", i), Repo: prevRepo, Branch: "master", Commit: prevCommit}
		manifest := &client.ReproducibilityManifest{
			SchemaVersion:   1,
			ID:              fmt.Sprintf("bench-dag-manifest-%03d", i),
			JobID:           jobID,
			Pipeline:        pipeline,
			PipelineVersion: 1,
			State:           stateSuccess,
			Inputs:          []client.ManifestInput{{Key: binding.Key, Name: binding.Name, Repo: binding.Repo, Branch: binding.Branch, Commit: binding.Commit}},
			InputCommits:    []string{prevCommit},
			OutputCommit:    curCommit,
			Image:           "alpine",
			Worker:          client.ManifestWorker{Identity: "bench-worker", Kind: "worker"},
			Datums:          client.ManifestDatumSummary{Count: 0, Processed: 0},
			Attempts:        []client.ManifestAttempt{},
			Timestamps:      client.ManifestTimestamps{Finished: "2020-01-01T00:00:01Z"},
			CreatedAt:       "2020-01-01T00:00:00Z",
		}
		job := jobRec{
			ID: jobID, Pipeline: pipeline, State: stateSuccess,
			Started: "2020-01-01T00:00:00Z", Finished: "2020-01-01T00:00:01Z",
			InputCommits: []string{prevCommit}, InputBindingVersion: 1,
			InputBindings: []inputBinding{binding}, OutputCommit: curCommit,
			Version: 1, SpecCommit: fmt.Sprintf("spec-%03d", i),
			Worker: "bench-worker", WorkerKind: "worker",
			Image: "alpine", Manifest: manifest,
		}
		if err := writeJSON(filepath.Join(state, "jobs", jobID, "job.json"), &job); err != nil {
			b.Fatalf("write stage %d job: %v", i, err)
		}
		pl := &pipelineRec{
			Pipeline: client.Pipeline{
				Name:      pipeline,
				Transform: &client.Transform{Image: "alpine"},
				Input:     &client.Input{Repo: prevRepo, Branch: "master", Glob: "/*"},
			},
			State:   stateRunning,
			Version: 1,
		}
		if err := writeJSON(filepath.Join(state, "pipelines", pipeline+".json"), pl); err != nil {
			b.Fatalf("write stage %d pipeline: %v", i, err)
		}
	}
	return fixtureStats{Files: 1 + stages*5, Bytes: bytesWritten.Load(), Setup: time.Since(start)}, sourceRepo
}

func benchmarkIndexQueryDag(b *testing.B) {
	cfg := newBenchConfig(b)
	stages := idxBenchBoundedSize(b, cfg, "INDEX_DAG_STAGES", 20, idxBenchDagTarget, idxBenchDagTarget)
	samples := cfg.int(b, "INDEX_DAG_SAMPLES", 10, 20)
	if samples < 1 {
		b.Fatal("SANDMAN_BENCH_INDEX_DAG_SAMPLES must be positive")
	}
	state := benchTempDir(b)
	fixture, sourceRepo := idxBenchGenerateDAG(b, state, stages)
	d := newBenchDaemon(state)
	if err := d.rebuildPipelineInputIndex(); err != nil {
		b.Fatalf("build pipeline input index: %v", err)
	}
	if err := d.jobIndex().Ensure(); err != nil {
		b.Fatalf("build job index: %v", err)
	}
	handler := d.apiHandler()
	d.runtime().jobHistoryListings.Store(0)
	d.runtime().pipelineInputRebuilds.Store(0)

	headRepo := fmt.Sprintf("bench-dag-%03d", stages)
	lineagePath := fmt.Sprintf("/api/v1/datasets/lineage?repo=%s&ref=master&filesLimit=10", headRepo)
	impactPath := fmt.Sprintf("/api/v1/datasets/impact?repo=%s&ref=master&jobsLimit=10", sourceRepo)
	headCommit := fmt.Sprintf("%016x", uint64(0x2000000000000)+uint64(stages))

	runIdxBenchmark(b, idxBenchRun{
		samples:          samples,
		queriesPerSample: 2,
		fixture:          fixture,
		extra: map[string]float64{
			"stages":                  float64(stages),
			"lineage_nodes":           float64(stages + 1),
			"affected_pipelines":      float64(stages),
			"lineage_gaps":            0,
			"lineage_truncated":       0,
			"pipeline_index_rebuilds": 0,
			"historical_jobs_scans":   0,
		},
		do: func(sample int) error {
			if err := idxBenchGET(b, handler, lineagePath, func(rec *httptest.ResponseRecorder) error {
				var lin client.DatasetLineage
				if err := json.Unmarshal(rec.Body.Bytes(), &lin); err != nil {
					return fmt.Errorf("decode lineage: %w", err)
				}
				if lin.Root != headCommit || lin.Truncated || len(lin.Nodes) != stages+1 || !lin.Complete {
					return fmt.Errorf("lineage root=%q truncated=%t nodes=%d complete=%t gaps=%+v", lin.Root, lin.Truncated, len(lin.Nodes), lin.Complete, lin.Gaps)
				}
				return nil
			}); err != nil {
				return err
			}
			return idxBenchGET(b, handler, impactPath, func(rec *httptest.ResponseRecorder) error {
				var imp client.DatasetImpact
				if err := json.Unmarshal(rec.Body.Bytes(), &imp); err != nil {
					return fmt.Errorf("decode impact: %w", err)
				}
				if len(imp.AffectedPipelines) != stages || imp.Summary.Direct != 1 ||
					imp.Summary.Downstream != stages-1 || imp.Summary.Total != stages {
					return fmt.Errorf("impact pipelines=%d summary=%+v", len(imp.AffectedPipelines), imp.Summary)
				}
				if len(imp.AffectedPipelines) > 0 {
					first := imp.AffectedPipelines[0]
					last := imp.AffectedPipelines[len(imp.AffectedPipelines)-1]
					if first.Role != "direct" || first.Hop != 0 || last.Hop != stages-1 {
						return fmt.Errorf("impact ordering first=%s@%d last=%s@%d", first.Role, first.Hop, last.Role, last.Hop)
					}
				}
				return nil
			})
		},
		verify: func(extra map[string]float64) error {
			scans := d.runtime().jobHistoryListings.Load()
			rebuilds := d.runtime().pipelineInputRebuilds.Load()
			extra["historical_jobs_scans"] = float64(scans)
			extra["pipeline_index_rebuilds"] = float64(rebuilds)
			if scans != 0 {
				return fmt.Errorf("DAG query scanned historical job records %d time(s)", scans)
			}
			if rebuilds != 0 {
				return fmt.Errorf("steady-state DAG query rebuilt the pipeline input index %d time(s)", rebuilds)
			}
			return nil
		},
	})
}

// ---- 1000 consumers ----

func idxBenchGenerateConsumers(b *testing.B, state string, n int) (fixtureStats, string) {
	b.Helper()
	start := time.Now()
	const sourceRepo = "bench-consumers-src"
	sourceCommit := fmt.Sprintf("%016x", uint64(0x2500000000000))
	commitsDir := filepath.Join(state, "repos", sourceRepo, "commits")
	refsDir := filepath.Join(state, "repos", sourceRepo, "refs")
	pipelinesDir := filepath.Join(state, "pipelines")
	for _, dir := range []string{commitsDir, refsDir, pipelinesDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			b.Fatalf("create fixture dir %s: %v", dir, err)
		}
	}
	var bytesWritten atomic.Int64
	commitBody := fmt.Sprintf(
		`{"id":%q,"repo":%q,"branch":"master","started":true,"finished":true,"createdAt":"2020-01-01T00:00:00Z"}`,
		sourceCommit, sourceRepo,
	)
	if err := os.WriteFile(filepath.Join(commitsDir, sourceCommit+".json"), []byte(commitBody), 0o644); err != nil {
		b.Fatalf("write source commit: %v", err)
	}
	ref := sourceCommit + "\n"
	if err := os.WriteFile(filepath.Join(refsDir, "master"), []byte(ref), 0o644); err != nil {
		b.Fatalf("write source ref: %v", err)
	}
	bytesWritten.Add(int64(len(commitBody) + len(ref)))

	err := runParallel(n, benchWorkers(), func(i int) error {
		name := fmt.Sprintf("bench-consumer-%04d", i)
		rec := &pipelineRec{
			Pipeline: client.Pipeline{
				Name:      name,
				Transform: &client.Transform{Image: "alpine"},
				Input:     &client.Input{Repo: sourceRepo, Branch: "master", Glob: "/*"},
			},
			State:   stateRunning,
			Version: 1,
		}
		body, merr := json.Marshal(rec)
		if merr != nil {
			return merr
		}
		if werr := os.WriteFile(filepath.Join(pipelinesDir, name+".json"), body, 0o644); werr != nil {
			return werr
		}
		bytesWritten.Add(int64(len(body)))
		return nil
	})
	if err != nil {
		b.Fatalf("generate %d consumer pipelines: %v", n, err)
	}
	return fixtureStats{Files: 1 + n, Bytes: bytesWritten.Load(), Setup: time.Since(start)}, sourceRepo
}

func benchmarkIndexQueryConsumers(b *testing.B) {
	cfg := newBenchConfig(b)
	n := idxBenchBoundedSize(b, cfg, "INDEX_CONSUMERS", 50, idxBenchConsumersTarget, idxBenchConsumersTarget)
	samples := cfg.int(b, "INDEX_CONSUMERS_SAMPLES", 10, 20)
	if samples < 1 {
		b.Fatal("SANDMAN_BENCH_INDEX_CONSUMERS_SAMPLES must be positive")
	}
	state := benchTempDir(b)
	fixture, sourceRepo := idxBenchGenerateConsumers(b, state, n)
	d := newBenchDaemon(state)
	if err := d.rebuildPipelineInputIndex(); err != nil {
		b.Fatalf("build pipeline input index: %v", err)
	}
	if err := d.jobIndex().Ensure(); err != nil {
		b.Fatalf("build job index: %v", err)
	}
	handler := d.apiHandler()
	d.runtime().jobHistoryListings.Store(0)
	d.runtime().pipelineInputRebuilds.Store(0)

	path := fmt.Sprintf("/api/v1/datasets/consumers?repo=%s&ref=master&jobsLimit=10", sourceRepo)
	runIdxBenchmark(b, idxBenchRun{
		samples: samples,
		fixture: fixture,
		extra: map[string]float64{
			"consumers":               float64(n),
			"affected_pipelines":      float64(n),
			"summary_direct":          float64(n),
			"summary_downstream":      0,
			"warnings":                0,
			"pipeline_index_rebuilds": 0,
			"historical_jobs_scans":   0,
		},
		do: func(sample int) error {
			return idxBenchGET(b, handler, path, func(rec *httptest.ResponseRecorder) error {
				var out client.DatasetConsumers
				if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
					return fmt.Errorf("decode consumers: %w", err)
				}
				if len(out.AffectedPipelines) != n || out.Summary.Direct != n ||
					out.Summary.Downstream != 0 || out.Summary.Total != n || len(out.Warnings) != 0 {
					return fmt.Errorf("consumers pipelines=%d summary=%+v warnings=%+v", len(out.AffectedPipelines), out.Summary, out.Warnings)
				}
				return nil
			})
		},
		verify: func(extra map[string]float64) error {
			scans := d.runtime().jobHistoryListings.Load()
			rebuilds := d.runtime().pipelineInputRebuilds.Load()
			extra["historical_jobs_scans"] = float64(scans)
			extra["pipeline_index_rebuilds"] = float64(rebuilds)
			if scans != 0 {
				return fmt.Errorf("consumer query scanned historical job records %d time(s)", scans)
			}
			if rebuilds != 0 {
				return fmt.Errorf("steady-state consumer query rebuilt the pipeline input index %d time(s)", rebuilds)
			}
			return nil
		},
	})
}

// ---- 1M compare entries ----

func idxBenchGenerateCompare(b *testing.B, state string, entries int) (fixtureStats, *store.Store, string, string, string) {
	b.Helper()
	start := time.Now()
	const repo = "bench-compare"
	dir := filepath.Join(state, "repos", repo, "commits")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		b.Fatalf("create compare commits dir: %v", err)
	}
	st := store.New(state)
	blob := []byte("compare-entry\n")
	sha, err := st.WriteBlob(blob)
	if err != nil {
		b.Fatalf("write compare blob: %v", err)
	}
	baseID := fmt.Sprintf("%016x", uint64(0x3000000000000))
	headID := fmt.Sprintf("%016x", uint64(0x3000000000000)+1)
	baseBody := fmt.Sprintf(
		`{"id":%q,"repo":%q,"branch":"master","started":true,"finished":true,"createdAt":"2020-01-01T00:00:00Z"}`,
		baseID, repo,
	)
	if err := os.WriteFile(filepath.Join(dir, baseID+".json"), []byte(baseBody), 0o644); err != nil {
		b.Fatalf("write compare base commit: %v", err)
	}

	headPath := filepath.Join(dir, headID+".json")
	f, err := os.Create(headPath)
	if err != nil {
		b.Fatalf("create compare head commit: %v", err)
	}
	bw := bufio.NewWriterSize(f, 1<<20)
	writeErr := func() error {
		if _, err := fmt.Fprintf(bw,
			`{"id":%q,"repo":%q,"branch":"master","started":true,"finished":true,"createdAt":"2020-01-01T00:00:01Z","ops":[`,
			headID, repo); err != nil {
			return err
		}
		for i := range entries {
			if i > 0 {
				if err := bw.WriteByte(','); err != nil {
					return err
				}
			}
			if _, err := fmt.Fprintf(bw,
				`{"path":"f%07d","sha":%q,"size":%d,"overwrite":true}`,
				i, sha, len(blob)); err != nil {
				return err
			}
		}
		if _, err := bw.WriteString("]}"); err != nil {
			return err
		}
		return bw.Flush()
	}()
	closeErr := f.Close()
	if writeErr != nil || closeErr != nil {
		b.Fatalf("write compare head commit: write=%v close=%v", writeErr, closeErr)
	}
	stInfo, err := os.Stat(headPath)
	if err != nil {
		b.Fatalf("stat compare head commit: %v", err)
	}
	return fixtureStats{
		Files: 3,
		Bytes: int64(len(baseBody)) + stInfo.Size() + int64(len(blob)),
		Setup: time.Since(start),
	}, st, baseID, headID, sha
}

func benchmarkIndexQueryCompare(b *testing.B) {
	cfg := newBenchConfig(b)
	entries := idxBenchBoundedSize(b, cfg, "INDEX_COMPARE_ENTRIES", 1_000, idxBenchCompareTarget, idxBenchCompareTarget)
	samples := cfg.int(b, "INDEX_COMPARE_SAMPLES", 10, 1)
	if samples < 1 {
		b.Fatal("SANDMAN_BENCH_INDEX_COMPARE_SAMPLES must be positive")
	}
	state := benchTempDir(b)
	fixture, _, baseID, headID, blobSHA := idxBenchGenerateCompare(b, state, entries)
	d := newBenchDaemon(state)
	handler := d.apiHandler()

	path := fmt.Sprintf("/api/v1/datasets/diff?fromRepo=bench-compare&fromRef=%s&toRepo=bench-compare&toRef=%s&limit=%d",
		baseID, headID, idxBenchDiffPageLimit)
	pageChanges := min(idxBenchDiffPageLimit, entries)
	blobHash := sha256.Sum256([]byte("compare-entry\n"))
	blobHex := hex.EncodeToString(blobHash[:])
	if blobHex != blobSHA {
		b.Fatalf("blob digest mismatch: %s != %s", blobHex, blobSHA)
	}

	runIdxBenchmark(b, idxBenchRun{
		samples: samples,
		fixture: fixture,
		extra: map[string]float64{
			"compare_entries": float64(entries),
			"page_changes":    float64(pageChanges),
			"page_limit":      float64(idxBenchDiffPageLimit),
		},
		do: func(sample int) error {
			return idxBenchGET(b, handler, path, func(rec *httptest.ResponseRecorder) error {
				var diff client.DatasetDiff
				if err := json.Unmarshal(rec.Body.Bytes(), &diff); err != nil {
					return fmt.Errorf("decode diff: %w", err)
				}
				if diff.Total != entries || diff.Summary.Added != entries || diff.Summary.TotalChanges != entries ||
					len(diff.Changes) != pageChanges || diff.HasMore != (entries > pageChanges) {
					return fmt.Errorf("diff total=%d added=%d changes=%d hasMore=%t; want entries=%d page=%d",
						diff.Total, diff.Summary.Added, len(diff.Changes), diff.HasMore, entries, pageChanges)
				}
				if len(diff.Changes) > 0 {
					ch := diff.Changes[0]
					if ch.Path != "f0000000" || ch.Status != "added" || ch.NewHash != blobSHA ||
						ch.NewSize == nil || *ch.NewSize != uint64(len("compare-entry\n")) {
						return fmt.Errorf("first diff change = %+v", ch)
					}
				}
				return nil
			})
		},
	})
}

// BenchmarkIndexQuery runs the qualification index/query workloads as
// bounded sub-benchmarks. Use -benchtime=1x, as with the other one-shot
// fixtures in scripts/benchmarks.sh.
func BenchmarkIndexQuery(b *testing.B) {
	b.Run("jobs", benchmarkIndexQueryJobs)
	b.Run("revisions", benchmarkIndexQueryRevisions)
	b.Run("dag", benchmarkIndexQueryDag)
	b.Run("consumers", benchmarkIndexQueryConsumers)
	b.Run("compare", benchmarkIndexQueryCompare)
}
