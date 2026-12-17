package main

// Durable backfill metadata scaling benchmark (sandman-9j9.2.23 / B9,
// updated for the chunked layout in sandman-9j9.2.24).
//
// A backfill is stored as a compact manifest (<state>/backfills/<id>.json),
// immutable plan chunks, and bounded mutable progress chunks. This harness
// measures the chunked representation's bounded operations at increasing item
// counts: manifest load, single-item chunk lookup, O(1) manifest state reads,
// active-only reconcile, and single-item progress update (chunk rewrite +
// manifest write). The full lifecycle should be linear in N instead of
// quadratic because each transition is bounded by the plan chunk size.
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
	"sandman/internal/backfill"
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
// so the run budget stays small. The new chunked updates are already bounded
// per item; the projection multiplies the measured per-update cost by N.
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
// snapshot. The chunked layout stores this snapshot once in PlanMeta instead
// of duplicating it per item.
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

// backfillBenchItem builds one frozen planned item for revision index i.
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
	for idx := range n {
		state := client.BackfillItemPending
		if idx == 0 {
			state = client.BackfillItemRunning
		}
		items[idx] = backfillBenchItem(idx, &snap, state)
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
	d            *daemon
	manifest     *backfill.Manifest
	meta         *backfill.PlanMeta
	recordPath   string
	recordSize   int64
	manifestSize int64
	stats        fixtureStats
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
	st := d.backfillStore()
	manifest, err := st.LoadManifest(rec.ID)
	if err != nil {
		b.Fatalf("load seeded backfill manifest: %v", err)
	}
	meta, err := st.LoadPlanMeta(rec.ID, manifest.Generation)
	if err != nil {
		b.Fatalf("load seeded backfill plan meta: %v", err)
	}
	recordPath := d.backfillPath(rec.ID)
	manifestInfo, err := os.Stat(recordPath)
	if err != nil {
		b.Fatalf("stat seeded backfill manifest: %v", err)
	}
	files, bytes := int64(0), int64(0)
	if err := filepath.Walk(filepath.Join(state, "backfills"), func(_ string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if !info.IsDir() {
			files++
			bytes += info.Size()
		}
		return nil
	}); err != nil {
		b.Fatalf("walk seeded backfill layout: %v", err)
	}
	setup := time.Since(start)
	return backfillBenchFixture{
		d:            d,
		manifest:     manifest,
		meta:         meta,
		recordPath:   recordPath,
		recordSize:   bytes,
		manifestSize: manifestInfo.Size(),
		stats: fixtureStats{
			Files: int(files),
			Bytes: bytes,
			Setup: setup,
		},
	}
}

func backfillBenchOutcome(idx int) backfillItemOutcome {
	rev := fmt.Sprintf("%040x", idx+1)
	out := fmt.Sprintf("%040x", 1<<40+uint64(idx))
	return backfillItemOutcome{
		Index:        idx,
		State:        client.BackfillItemSuccess,
		JobID:        fmt.Sprintf("bench-job-%06d", idx),
		OutputCommit: out,
		Provenance:   []string{rev, out},
		Started:      "2026-01-01T00:00:01Z",
		Finished:     "2026-01-01T00:00:02Z",
	}
}

func backfillBenchChunkWork(n int) int {
	if n < backfill.DefaultPlanChunkSize {
		return n
	}
	return backfill.DefaultPlanChunkSize
}

func backfillBenchExtra(fx backfillBenchFixture, n int, itemVisits float64, extra map[string]float64) map[string]float64 {
	if extra == nil {
		extra = map[string]float64{}
	}
	extra["items"] = float64(n)
	extra["record_bytes"] = float64(fx.recordSize)
	extra["record_mb"] = float64(fx.recordSize) / (1 << 20)
	extra["bytes_per_item"] = float64(fx.recordSize) / float64(n)
	extra["manifest_bytes"] = float64(fx.manifestSize)
	extra["plan_chunks"] = float64(fx.manifest.Plan.Chunks)
	extra["chunk_items"] = float64(backfillBenchChunkWork(n))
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
	st := d.backfillStore()
	chunkWork := backfillBenchChunkWork(n)

	b.Run("load_manifest", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		memBefore := readBenchMem()
		start := time.Now()
		loaded := 0
		for range b.N {
			backfillStateMu.Lock()
			m, meta, err := d.loadBackfillManifestLocked(id)
			backfillStateMu.Unlock()
			if err != nil {
				b.Fatalf("loadBackfillManifestLocked: %v", err)
			}
			loaded += m.Plan.Total + len(meta.FrozenPipelines)
		}
		wall := time.Since(start)
		memAfter := readBenchMem()
		b.StopTimer()
		benchBackfillSink += loaded
		if loaded < b.N*n {
			b.Fatalf("loaded %d items over %d iterations, want >= %d", loaded, b.N, b.N*n)
		}
		reportBenchMetrics(b, wall, fx.stats, memBefore, memAfter,
			backfillBenchExtra(fx, n, float64(b.N), nil))
	})

	b.Run("item_lookup", func(b *testing.B) {
		lookupIdx := n - 1
		b.ReportAllocs()
		b.ResetTimer()
		memBefore := readBenchMem()
		start := time.Now()
		loaded := 0
		for range b.N {
			it, err := st.LoadItem(id, fx.manifest, fx.meta, lookupIdx)
			if err != nil {
				b.Fatalf("LoadItem: %v", err)
			}
			loaded += len(it.Revision)
		}
		wall := time.Since(start)
		memAfter := readBenchMem()
		b.StopTimer()
		benchBackfillSink += loaded
		if loaded != b.N*40 {
			b.Fatalf("loaded revision bytes %d, want %d", loaded, b.N*40)
		}
		// Bounded: one plan chunk + one progress chunk (<= chunk size).
		reportBenchMetrics(b, wall, fx.stats, memBefore, memAfter,
			backfillBenchExtra(fx, n, float64(2*chunkWork*b.N), nil))
	})

	b.Run("state_scan", func(b *testing.B) {
		m := fx.manifest
		b.ReportAllocs()
		b.ResetTimer()
		memBefore := readBenchMem()
		start := time.Now()
		visits := 0
		for range b.N {
			visits += m.ActiveCount()
			visits += m.PendingCount()
			if m.HasFailure() {
				visits += 1000000
			}
			visits += m.NextPendingIndex()
		}
		wall := time.Since(start)
		memAfter := readBenchMem()
		b.StopTimer()
		benchBackfillSink += visits
		// Manifest counters/cursor are O(1): no item loop.
		reportBenchMetrics(b, wall, fx.stats, memBefore, memAfter,
			backfillBenchExtra(fx, n, float64(1*b.N), nil))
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
		// Active-only: manifest+meta, one active item plan chunk, one job
		// lookup. No full-record scan and no rewrite when nothing settled.
		reportBenchMetrics(b, wall, fx.stats, memBefore, memAfter,
			backfillBenchExtra(fx, n, float64((chunkWork+1)*b.N), nil))
	})

	b.Run("update_item_write", func(b *testing.B) {
		idx := n - 1
		outcome := backfillBenchOutcome(idx)
		b.ReportAllocs()
		b.ResetTimer()
		memBefore := readBenchMem()
		start := time.Now()
		for range b.N {
			if _, err := d.applyBackfillItemOutcomes(id, []backfillItemOutcome{outcome}); err != nil {
				b.Fatalf("applyBackfillItemOutcomes: %v", err)
			}
		}
		wall := time.Since(start)
		memAfter := readBenchMem()
		b.StopTimer()
		// Bounded: load item (plan+progress chunk) + rewrite one progress
		// chunk (<= chunk size entries) + compact manifest write.
		reportBenchMetrics(b, wall, fx.stats, memBefore, memAfter,
			backfillBenchExtra(fx, n, float64((2*chunkWork+1)*b.N), nil))
	})

	// lifecycle_updates advances one item per bounded update. At 100 items
	// it runs all 100 updates; larger sizes run a bounded sample. The
	// projected full lifecycle multiplies the measured per-update cost by N.
	b.Run("lifecycle_updates_sample", func(b *testing.B) {
		ops := backfillBenchLifecycleOps(b, n)
		perUpdateVisits := float64(2*chunkWork + 1)
		perIterVisits := float64(ops) * perUpdateVisits
		b.ReportAllocs()
		b.ResetTimer()
		memBefore := readBenchMem()
		start := time.Now()
		for range b.N {
			for i := range ops {
				idx := i % n
				if _, err := d.applyBackfillItemOutcomes(id, []backfillItemOutcome{backfillBenchOutcome(idx)}); err != nil {
					b.Fatalf("applyBackfillItemOutcomes lifecycle item %d: %v", i, err)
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
		fullProjected := perIter * time.Duration(n/ops)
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
			"projected_full_visits":  float64(n) * perUpdateVisits,
			"projected_full_ms":      float64(fullProjected.Microseconds()) / 1000,
			"sample_fraction":        float64(ops) / float64(n),
		})
		reportBenchMetrics(b, wall, fx.stats, memBefore, memAfter, extra)
	})
}
