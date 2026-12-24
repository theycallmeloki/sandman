package main

// Benchmark harness for incremental explanation latency and job records read.
// It compares a fully recorded decision (no history scan) against a legacy
// datum that requires bounded history reconstruction. Run:
//
//	go test . -run '^$' -bench '^BenchmarkIncrementalExplanation$' -benchmem -benchtime=200ms -count=1
//
// SANDMAN_BENCH_INCREMENTAL_HISTORY overrides the prior job count (default
// 64, bounded by the scanner cap).

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"sandman/client"
)

func incrementalBenchHistoryCount(b *testing.B) int {
	n := 64
	if raw := strings.TrimSpace(os.Getenv("SANDMAN_BENCH_INCREMENTAL_HISTORY")); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 1 {
			b.Fatalf("SANDMAN_BENCH_INCREMENTAL_HISTORY must be a positive integer, got %q", raw)
		}
		n = parsed
	}
	if n > explainMaxJobScan {
		b.Fatalf("SANDMAN_BENCH_INCREMENTAL_HISTORY=%d exceeds scanner cap %d", n, explainMaxJobScan)
	}
	return n
}

func incrementalBenchWriteJob(b *testing.B, d *daemon, rec *jobRec) {
	b.Helper()
	dir := d.jobDir(rec.ID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		b.Fatalf("create job dir %s: %v", rec.ID, err)
	}
	data, err := json.Marshal(rec)
	if err != nil {
		b.Fatalf("marshal job %s: %v", rec.ID, err)
	}
	if err := os.WriteFile(filepath.Join(dir, "job.json"), data, 0o644); err != nil {
		b.Fatalf("write job %s: %v", rec.ID, err)
	}
	prevOutput := d.outputJobs().Commit(rec.ID)
	d.observeOutputJob(rec)
	d.observeProvenanceForJob(rec, prevOutput)
}

func incrementalBenchRecord(id, pipeline, started, finished string, datums int, recorded bool) *jobRec {
	rec := &jobRec{
		ID: id, Pipeline: pipeline, State: stateSuccess, Version: 1, OutputCommit: "out-" + id,
		Started: started, ExecutionStarted: started, Finished: finished,
		Processed: datums,
	}
	rec.DatumIDs = make([]string, 0, datums)
	rec.DatumStates = make(map[string]string, datums)
	rec.DatumResults = make(map[string]datumState, datums)
	for i := range datums {
		datumID := "d-" + strconv.Itoa(i)
		rec.DatumIDs = append(rec.DatumIDs, datumID)
		rec.DatumStates[datumID] = stateSuccess
		st := datumState{Hash: "h-" + id + "-" + strconv.Itoa(i), Outcome: stateSuccess, OutputCommit: "out-" + id}
		if recorded {
			st.CacheDecision = &datumCacheDecision{Reason: client.IncrementalReasonNewDatum, Source: "cache"}
		}
		rec.DatumResults[datumID] = st
	}
	return rec
}

// BenchmarkIncrementalExplanation measures recorded (complete decision, no
// history scan) versus reconstructed (missing legacy decision, bounded scan)
// explanation derivation and reports scan calls plus job records read.
func BenchmarkIncrementalExplanation(b *testing.B) {
	state := benchTempDir(b)
	d := newBenchDaemon(state)
	d.hosts = newHostRegistry(30 * time.Second)
	const pipeline = "bench-incremental"
	if err := d.savePipeline(&pipelineRec{Pipeline: client.Pipeline{Name: pipeline}, State: stateRunning, Version: 1}); err != nil {
		b.Fatalf("seed pipeline: %v", err)
	}
	historyCount := incrementalBenchHistoryCount(b)
	base := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	for i := range historyCount {
		start := base.Add(time.Duration(i) * time.Hour)
		end := start.Add(10 * time.Minute)
		prior := incrementalBenchRecord("bench-history-"+strconv.Itoa(i), pipeline, start.Format(time.RFC3339), end.Format(time.RFC3339), 1, true)
		prior.DatumIDs = []string{"d-0"}
		prior.DatumStates = map[string]string{"d-0": stateSuccess}
		prior.DatumResults = map[string]datumState{
			"d-0": {Hash: "old", Outcome: stateSuccess, OutputCommit: "out-old"},
		}
		incrementalBenchWriteJob(b, d, prior)
	}
	curStart := base.Add(time.Duration(historyCount+1) * time.Hour)
	curEnd := curStart.Add(10 * time.Minute)
	const datums = 8
	recorded := incrementalBenchRecord("bench-recorded", pipeline, curStart.Format(time.RFC3339), curEnd.Format(time.RFC3339), datums, true)
	incrementalBenchWriteJob(b, d, recorded)
	reconstructed := incrementalBenchRecord("bench-reconstructed", pipeline, curStart.Format(time.RFC3339), curEnd.Format(time.RFC3339), datums, false)
	incrementalBenchWriteJob(b, d, reconstructed)
	pl, err := d.loadPipeline(pipeline)
	if err != nil {
		b.Fatalf("load pipeline: %v", err)
	}
	b.Logf("history jobs=%d datums=%d", historyCount, datums)

	run := func(name string, rec *jobRec) {
		b.Run(name, func(b *testing.B) {
			b.ReportAllocs()
			scanCalls, scanRecords := 0, 0
			d.incrementalScanProbe = func(n int, truncated bool) {
				scanCalls++
				scanRecords += n
			}
			defer func() { d.incrementalScanProbe = nil }()
			inc := d.buildJobIncremental(rec, pl)
			if inc == nil {
				b.Fatal("nil incremental explanation")
			}
			eligible := inc.HistoryScanRecordsRead
			scanCalls, scanRecords = 0, 0
			b.ResetTimer()
			for b.Loop() {
				if d.buildJobIncremental(rec, pl) == nil {
					b.Fatal("nil incremental explanation")
				}
			}
			b.StopTimer()
			iterations := float64(b.N)
			b.ReportMetric(float64(scanCalls)/iterations, "scans/op")
			b.ReportMetric(float64(scanRecords)/iterations, "job-records/op")
			b.ReportMetric(float64(eligible), "eligible-records/op")
			b.ReportMetric(float64(historyCount), "history-jobs")
		})
	}
	run("recorded", recorded)
	run("reconstructed", reconstructed)
}
