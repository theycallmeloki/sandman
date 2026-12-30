package main

// 100k-job benchmark for bounded dispatch/API query cost. Run directly:
//
//	go test . -run '^$' -bench '^BenchmarkJobQueryBounds$' -benchtime=1x -count=1
//
// SANDMAN_BENCH_QUERY_JOBS overrides the fixture size (default 100,000).

import (
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"sandman/client"
)

func benchQueryJobsDefault() int {
	if raw := strings.TrimSpace(os.Getenv("SANDMAN_BENCH_QUERY_JOBS")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			return n
		}
	}
	return 100000
}

func BenchmarkJobQueryBounds(b *testing.B) {
	n := benchQueryJobsDefault()
	state := benchTempDir(b)
	fixture := generateBenchJobs(b, state, n, true)
	d := newBenchDaemon(state)
	d.hosts = newHostRegistry(30 * time.Second)
	if err := d.savePipeline(&pipelineRec{Pipeline: client.Pipeline{Name: "bench-pipeline"}, State: stateRunning, Version: 1}); err != nil {
		b.Fatalf("seed pipeline: %v", err)
	}
	if err := d.jobIndex().Ensure(); err != nil {
		b.Fatalf("build job index: %v", err)
	}
	if got := len(d.mustListJobs()); got != n {
		b.Fatalf("index has %d jobs, want %d", got, n)
	}

	b.Run("dispatch", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		memBefore := readBenchMem()
		start := time.Now()
		for range b.N {
			if d.hasRunningJobWithInputs("bench-pipeline", []client.Commit{{ID: "none"}}) {
				b.Fatal("unexpected active job")
			}
		}
		wall := time.Since(start)
		memAfter := readBenchMem()
		b.StopTimer()
		reportBenchMetrics(b, wall, fixture, memBefore, memAfter, map[string]float64{
			"jobs": float64(n),
		})
	})

	b.Run("api_list_page", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		memBefore := readBenchMem()
		start := time.Now()
		for range b.N {
			rec := httptest.NewRecorder()
			req := httptest.NewRequest("GET", "/api/v1/jobs?limit=100", nil)
			if err := d.listJobsH(rec, req); err != nil {
				b.Fatalf("listJobsH: %v", err)
			}
			if rec.Header().Get("X-Sandman-Total") != strconv.Itoa(n) {
				b.Fatalf("total = %q, want %d", rec.Header().Get("X-Sandman-Total"), n)
			}
		}
		wall := time.Since(start)
		memAfter := readBenchMem()
		b.StopTimer()
		reportBenchMetrics(b, wall, fixture, memBefore, memAfter, map[string]float64{
			"jobs": float64(n),
		})
	})

	b.Run("api_page_query", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		memBefore := readBenchMem()
		start := time.Now()
		for range b.N {
			rec := httptest.NewRecorder()
			req := httptest.NewRequest("GET", "/api/v1/jobs/query?pipeline=bench-pipeline&state=success&limit=100", nil)
			if err := d.listJobsH(rec, req); err != nil {
				b.Fatalf("listJobsH: %v", err)
			}
			if !strings.Contains(rec.Body.String(), `"hasMore":true`) {
				b.Fatal("page response missing hasMore")
			}
		}
		wall := time.Since(start)
		memAfter := readBenchMem()
		b.StopTimer()
		reportBenchMetrics(b, wall, fixture, memBefore, memAfter, map[string]float64{
			"jobs": float64(n),
		})
	})

	b.Run("metrics", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		memBefore := readBenchMem()
		start := time.Now()
		for range b.N {
			rec := httptest.NewRecorder()
			if err := d.metricsH(rec, httptest.NewRequest("GET", "/api/v1/metrics", nil)); err != nil {
				b.Fatalf("metricsH: %v", err)
			}
			// Invalidate the 5s gauge cache so every iteration exercises
			// the index-derived counts rather than a cached map.
			d.metricCounts.mu.Lock()
			d.metricCounts.at = time.Time{}
			d.metricCounts.mu.Unlock()
		}
		wall := time.Since(start)
		memAfter := readBenchMem()
		b.StopTimer()
		reportBenchMetrics(b, wall, fixture, memBefore, memAfter, map[string]float64{
			"jobs": float64(n),
		})
	})
}
