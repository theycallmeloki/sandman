package main

// Durable backfill metadata scaling benchmark (sandman-9j9.2.23 / B9).
//
// The backfill coordinator persists one JSON record containing every planned
// item under <state>/backfills/<id>.json. Every load decodes and normalizes
// all items; every progress update rewrites the full record. This harness
// measures those operations at increasing item counts so a redesign
// (sandman-9j9.2.24) can compare the same shapes.
//
// Run directly (always use -benchtime=1x; -count repeats the sample):
//
//	go test . -run '^$' -bench '^BenchmarkBackfillScaling$' \
//	  -benchtime=1x -count=1
//
// Default (smoke) sizes are 100, 1,000, and 10,000 items. Set
// SANDMAN_BENCH_MODE=full (or SANDMAN_BENCH_BACKFILL_SIZES=100,1000,10000,100000)
// to include the opt-in 100,000-item case. SANDMAN_BENCH_BACKFILL_LIFECYCLE_OPS
// overrides the bounded lifecycle sample size.
//
// This file adds no production behavior and is only executed under -bench.

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"sandman/client"
)

const backfillBenchID = "bench-backfill"

var benchBackfillSink int

func backfillBenchSizes(b *testing.B) []int {
	b.Helper()
	if raw := strings.TrimSpace(os.Getenv("SANDMAN_BENCH_BACKFILL_SIZES")); raw != "" {
		parts := strings.Split(raw, ",")
		sizes := make([]int, 0, len(parts))
		for _, p := range parts {
			p = strings.TrimSpace(p)
			if p == "" {
				continue
			}
			n, err := strconv.Atoi(p)
			if err != nil || n < 1 {
				b.Fatalf("SANDMAN_BENCH_BACKFILL_SIZES=%q: want comma-separated positive integers", raw)
			}
			sizes = append(sizes, n)
		}
		if len(sizes) == 0 {
			b.Fatalf("SANDMAN_BENCH_BACKFILL_SIZES=%q: no sizes", raw)
		}
		return sizes
	}
	cfg := newBenchConfig(b)
	sizes := []int{100, 1000, 10000}
	if cfg.full() {
		sizes = append(sizes, 100000)
	}
	return sizes
}

// backfillBenchLifecycleOps returns how many single-item progress updates the
// lifecycle sub-benchmark executes for a record of n items. At 100 items the
// full item lifecycle is run (n updates); larger records take a bounded sample
// so the observed quadratic rewrite cost cannot exhaust the run budget. The
// sample size is reported and the projected full-lifecycle cost is a separate,
// clearly labelled extrapolation.
func backfillBenchLifecycleOps(b *testing.B, n int) int {
	b.Helper()
	if raw := strings.TrimSpace(os.Getenv("SANDMAN_BENCH_BACKFILL_LIFECYCLE_OPS")); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil || v < 1 {
			b.Fatalf("SANDMAN_BENCH_BACKFILL_LIFECYCLE_OPS=%q: want a positive integer", raw)
		}
		if v > n {
			v = n
		}
		return v
	}
	switch {
	case n <= 100:
		return n
	case n <= 10000:
		return 10
	default:
		return 3
	}
}

// backfillBenchSnapshot builds a realistic schema-version-2 frozen pipeline
// snapshot. Every item embeds its own copy in production records; JSON
// decoding therefore allocates one copy per item.
func backfillBenchSnapshot() client.BackfillPipelineSnapshot {
	digest := "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	dest := "backfill"
	return client.BackfillPipelineSnapshot{
		Name:        "bench-pipeline",
		Version:     3,
		SpecCommit:  "1111111111111111111111111111111111111111",
		ImageDigest: &digest,
		Pipeline: client.Pipeline{
			Name:        "bench-pipeline",
			Description: "deterministic backfill scaling benchmark pipeline",
			Transform: &client.Transform{
				Image: "alpine:3.20",
				Cmd:   []string{"/bin/sh", "-c", "process"},
				Env:   map[string]string{"BENCH": "1"},
			},
			Input: &client.Input{
				Name:   "src",
				Repo:   "src",
				Branch: "master",
				Glob:   "/*",
			},
			OutputBranch: "master",
			Parallelism:  &client.Parallelism{Constant: 2},
		},
		OutputBranch: "master",
		SideEffects:  client.HistoricalSideEffectPolicy(dest),
	}
}

// backfillBenchItem builds one frozen planned item for revision index i. The
// frozen snapshot pointer is shared while constructing the fixture; JSON
// serialization writes a full copy per item, matching persisted records.
func backfillBenchItem(i int, snap *client.BackfillPipelineSnapshot, state string) client.BackfillItem {
	rev := fmt.Sprintf("%040x", i+1)
	item := client.BackfillItem{
		Pipeline:          snap.Name,
		Revision:          rev,
		Branch:            "master",
		DestinationBranch: "backfill",
		State:             state,
		Provenance:        []string{},
		InputPolicy:       "original",
		InputBindings: []client.BackfillInputBinding{{
			Key:    "src",
			Name:   "src",
			Repo:   "src",
			Branch: "master",
			Commit: rev,
			Source: "historical",
		}},
		PipelineVersion: snap.Version,
		SpecCommit:      snap.SpecCommit,
		ImageDigest:     snap.ImageDigest,
		FrozenPipeline:  snap,
	}
	return item
}

func backfillBenchRecord(n int) *client.BackfillRecord {
	snap := backfillBenchSnapshot()
	items := make([]client.BackfillItem, n)
	for i := range items {
		state := client.BackfillItemPending
		if i == 0 {
			state = client.BackfillItemRunning
		}
		items[i] = backfillBenchItem(i, &snap, state)
	}
	jobID := "bench-job-running-0000"
	items[0].JobID = jobID
	items[0].Started = "2026-01-01T00:00:00Z"
	policy := client.HistoricalSideEffectPolicy("backfill")
	return &client.BackfillRecord{
		SchemaVersion:     client.BackfillSchemaVersion,
		ID:                backfillBenchID,
		State:             client.BackfillStateRunning,
		Repo:              "src",
		Branches:          []string{"master"},
		MaxConcurrency:    2,
		DownstreamPolicy:  "direct",
		DestinationBranch: "backfill",
		FailurePolicy:     "continue",
		InputPolicy:       "original",
		CreatedAt:         "2026-01-01T00:00:00Z",
		StartedAt:         "2026-01-01T00:00:01Z",
		Items:             items,
		Warnings:          []string{},
		SideEffects:       &policy,
		FrozenPipelines:   []client.BackfillPipelineSnapshot{snap},
	}
}

// writeBackfillBenchJob creates the durable job record for the single running
// item so reconcileBackfillItems exercises its per-in-flight job lookup.
func writeBackfillBenchJob(b *testing.B, state, jobID string) {
	b.Helper()
	dir := filepath.Join(state, "jobs", jobID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		b.Fatalf("create benchmark job dir: %v", err)
	}
	body := fmt.Sprintf(`{"id":%q,"pipeline":"bench-pipeline","state":"running","started":"2026-01-01T00:00:00Z"}`, jobID)
	if err := os.WriteFile(filepath.Join(dir, "job.json"), []byte(body), 0o644); err != nil {
		b.Fatalf("write benchmark job record: %v", err)
	}
}

type backfillBenchFixture struct {
	d          *daemon
	loaded     *client.BackfillRecord
	recordPath string
	recordSize int64
	stats      fixtureStats
}

func newBackfillBenchFixture(b *testing.B, n int) backfillBenchFixture {
	b.Helper()
	state := benchTempDir(b)
	d := &daemon{state: state, name: "bench"}
	rec := backfillBenchRecord(n)
	jobID := rec.Items[0].JobID
	writeBackfillBenchJob(b, state, jobID)

	start := time.Now()
	if err := d.saveBackfill(rec); err != nil {
		b.Fatalf("seed backfill record (%d items): %v", n, err)
	}
	recordPath := d.backfillPath(rec.ID)
	info, err := os.Stat(recordPath)
	if err != nil {
		b.Fatalf("stat seeded backfill record: %v", err)
	}
	loaded, err := d.loadBackfill(rec.ID)
	if err != nil {
		b.Fatalf("load seeded backfill record: %v", err)
	}
	setup := time.Since(start)
	return backfillBenchFixture{
		d:          d,
		loaded:     loaded,
		recordPath: recordPath,
		recordSize: info.Size(),
		stats: fixtureStats{
			Files: 1,
			Bytes: info.Size(),
			Setup: setup,
		},
	}
}

// backfillBenchProgressMutation marks one pending item successful with its
// durable job/output evidence, matching the coordinator's item completion
// update. Repeat invocations rewrite the same item values so the record size
// and shape remain stable while the full load-modify-save cycle is measured.
func backfillBenchCompleteItem(r *client.BackfillRecord, idx int) {
	if idx < 0 || idx >= len(r.Items) {
		return
	}
	it := &r.Items[idx]
	it.State = client.BackfillItemSuccess
	it.JobID = fmt.Sprintf("bench-job-%06d", idx)
	it.OutputCommit = fmt.Sprintf("%040x", 1<<40+uint64(idx))
	it.Provenance = []string{it.Revision, it.OutputCommit}
	it.Finished = "2026-01-01T00:00:02Z"
	it.Reason = ""
}

func backfillBenchExtra(fx backfillBenchFixture, n int, itemVisits float64, extra map[string]float64) map[string]float64 {
	if extra == nil {
		extra = map[string]float64{}
	}
	extra["items"] = float64(n)
	extra["record_bytes"] = float64(fx.recordSize)
	extra["record_mb"] = float64(fx.recordSize) / (1 << 20)
	extra["bytes_per_item"] = float64(fx.recordSize) / float64(n)
	extra["item_visits"] = itemVisits
	extra["visits_per_item"] = itemVisits / float64(n)
	return extra
}

func BenchmarkBackfillScaling(b *testing.B) {
	for _, n := range backfillBenchSizes(b) {
		n := n
		b.Run(fmt.Sprintf("items=%d", n), func(b *testing.B) {
			benchmarkBackfillScalingSize(b, n)
		})
	}
}

func benchmarkBackfillScalingSize(b *testing.B, n int) {
	fx := newBackfillBenchFixture(b, n)
	d := fx.d
	id := backfillBenchID

	b.Run("load_decode", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		memBefore := readBenchMem()
		start := time.Now()
		var loaded int
		for range b.N {
			rec, err := d.loadBackfill(id)
			if err != nil {
				b.Fatalf("loadBackfill: %v", err)
			}
			loaded += len(rec.Items)
		}
		wall := time.Since(start)
		memAfter := readBenchMem()
		b.StopTimer()
		benchBackfillSink += loaded
		if loaded != b.N*n {
			b.Fatalf("loaded %d items over %d iterations, want %d", loaded, b.N, b.N*n)
		}
		// Decode (1 pass) + normalize provenance/progress (2 passes).
		reportBenchMetrics(b, wall, fx.stats, memBefore, memAfter,
			backfillBenchExtra(fx, n, float64(3*n*b.N), nil))
	})

	b.Run("state_scan", func(b *testing.B) {
		rec := fx.loaded
		b.ReportAllocs()
		b.ResetTimer()
		memBefore := readBenchMem()
		start := time.Now()
		visits := 0
		for range b.N {
			visits += backfillActiveCount(rec)
			visits += backfillPendingCount(rec)
			if backfillHasFailure(rec) {
				visits += 1000000
			}
			visits += backfillNextPending(rec)
		}
		wall := time.Since(start)
		memAfter := readBenchMem()
		b.StopTimer()
		benchBackfillSink += visits
		// Fixture: item 0 running, rest pending, no failures.
		// active/pending/failure scan n items; nextPending stops at index 1.
		scanVisits := 3*n + 2
		reportBenchMetrics(b, wall, fx.stats, memBefore, memAfter,
			backfillBenchExtra(fx, n, float64(scanVisits*b.N), nil))
	})

	b.Run("reconcile_pass", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		memBefore := readBenchMem()
		start := time.Now()
		for range b.N {
			if err := d.reconcileBackfillItems(id); err != nil {
				b.Fatalf("reconcileBackfillItems: %v", err)
			}
		}
		wall := time.Since(start)
		memAfter := readBenchMem()
		b.StopTimer()
		// Load/decode+norms (3n) + reconcile item scan (n) + one durable job
		// record load (not an item visit). No terminal outcomes => no rewrite.
		reportBenchMetrics(b, wall, fx.stats, memBefore, memAfter,
			backfillBenchExtra(fx, n, float64(4*n*b.N), nil))
	})

	b.Run("update_item_write", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		memBefore := readBenchMem()
		start := time.Now()
		for range b.N {
			_, err := d.updateBackfill(id, func(r *client.BackfillRecord) error {
				backfillBenchCompleteItem(r, len(r.Items)-1)
				return nil
			})
			if err != nil {
				b.Fatalf("updateBackfill: %v", err)
			}
		}
		wall := time.Since(start)
		memAfter := readBenchMem()
		b.StopTimer()
		// load 3n + mutate 1 + encode/normalize 3n + updateBackfill slice copy n.
		reportBenchMetrics(b, wall, fx.stats, memBefore, memAfter,
			backfillBenchExtra(fx, n, float64((7*n+1)*b.N), nil))
	})

	// lifecycle_updates advances one item per update, each doing a full
	// load-modify-save. For larger sizes it runs a bounded sample of updates
	// (see backfillBenchLifecycleOps); projected_full_* extrapolates from the
	// measured per-update cost and is not a measured full-lifecycle run.
	b.Run("lifecycle_updates_sample", func(b *testing.B) {
		ops := backfillBenchLifecycleOps(b, n)
		perIterVisits := float64(ops) * float64(7*n+1)
		b.ReportAllocs()
		b.ResetTimer()
		memBefore := readBenchMem()
		start := time.Now()
		for range b.N {
			for i := range ops {
				idx := i % n
				_, err := d.updateBackfill(id, func(r *client.BackfillRecord) error {
					backfillBenchCompleteItem(r, idx)
					return nil
				})
				if err != nil {
					b.Fatalf("updateBackfill lifecycle item %d: %v", i, err)
				}
			}
		}
		wall := time.Since(start)
		memAfter := readBenchMem()
		b.StopTimer()
		perIter := wall
		if b.N > 0 {
			perIter = wall / time.Duration(b.N)
		}
		fullProjected := perIter * time.Duration(n/ops) // integer ceil below
		if n%ops != 0 {
			fullProjected += perIter
		}
		msPerUpdate := 0.0
		if b.N > 0 && ops > 0 {
			msPerUpdate = wall.Seconds() * 1000 / (float64(b.N) * float64(ops))
		}
		extra := backfillBenchExtra(fx, n, perIterVisits*float64(b.N), map[string]float64{
			"updates":                float64(ops),
			"updates_per_op":         float64(ops),
			"ms_per_update":          msPerUpdate,
			"item_visits_per_op":     perIterVisits,
			"projected_full_updates": float64(n),
			"projected_full_visits":  float64(n) * float64(7*n+1),
			"projected_full_ms":      float64(fullProjected.Microseconds()) / 1000,
			"sample_fraction":        float64(ops) / float64(n),
		})
		reportBenchMetrics(b, wall, fx.stats, memBefore, memAfter, extra)
	})
}
