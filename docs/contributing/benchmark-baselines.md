# Benchmark baselines (dated evidence)

Status: Historical — dated measured baselines retained for traceability; the
reproducible methodology and budgets remain in [`benchmarks.md`](benchmarks.md).

This document records sanitized dated measured baselines for the large-scale
qualification scenarios in [`benchmarks.md`](benchmarks.md). The reproducible
harness, workloads, commands, structured metrics schema, and budget rules are
in [`benchmarks.md`](benchmarks.md); release-over-release history tooling is
in [`benchmark-history.md`](benchmark-history.md). The measurements below are
the initial baseline values that informed the first regression budgets; this
document does **not** itself add thresholds or change benchmark/production
behaviour.

Raw structured metrics are checked in under `testdata/benchmarks/` as JSONL
(schema from `docs/contributing/benchmarks.md` "Structured metrics output").
Each file is one measurement session and can be re-read with `jq`; the commands
below reproduce it. Values in this document are taken directly from those
files.

Bounded transfer qualification smoke measurements (not full-scale baselines)
and their unrun 100 GiB / 1M-file limits are recorded in
[`benchmarks.md`](benchmarks.md#transfer-qualification-fixtures-100-gib-object--1m-small-files);
full transfer qualification artifacts should be added here only after a
qualified-runner capture.

## Provenance and capture environment

Host fields in this document and in checked-in provenance artifacts record the
hardware/OS/toolchain profile only; hostnames, user names, device paths, and
temporary evidence paths are omitted or redacted.

- **Date:** 2026-12-17 (UTC `recordedAt` in the JSONL spans
  `2026-12-17T10:24:03Z`–`2026-12-17T10:54:48Z`).
- **Repository:** base HEAD `73b557c09ebf494027b2d025b3bd196b109ea2f1`
  (`chore(release): pin worker-v0.3.25`). The capture working tree also
  contained uncommitted changes at capture time (`backfill_exec.go`,
  `backfill_frozen.go`, `backfill_scaling_bench_test.go`,
  `client/sideeffects.go`, `datum_engine.go`, and documentation files); the
  benchmark binary was built from that working tree, not from bare `73b557c`.
- **Host hardware/OS:** Linux x86_64; AMD Ryzen Threadripper PRO 5955WX
  16-Cores (32 logical CPUs); 436 GiB RAM.
- **Toolchain:** Go `go1.26.5 linux/amd64` (`GOTOOLCHAIN=go1.26.5`).
- **Filesystems:**
  - Full-mode runs used `scripts/benchmarks.sh --mode full`, which creates its
    fixture root on the repository ext4 filesystem (468 GiB total but **only
    ~11–12 GiB free (98–99% full)** during capture, with ~29.7M free inodes).
    This near-full state is a material caveat, especially for 1M-file fixtures
    and file creation/cleanup latency.
  - `/tmp` is tmpfs (219 GiB, 1,048,576 inodes); the smoke suite and the two
    explicit size-override runs below used `/tmp` via `b.TempDir()`.
- **Method:** one isolated Go benchmark process per scenario, `-benchtime=1x
  -count=1` (one sample, not a statistical distribution). The combined smoke
  suite ran all benchmarks in one process, so its `peak_rss_mb` is a shared
  process-wide high-water mark. Full-mode peak RSS values below are from
  isolated processes (except the five `HistoricalJobLookup` sub-benchmarks and
  the `BackfillScaling` sub-benchmarks, which share one process each).
- **Metric definitions:** `wall_ms` equals `op_ms` for one-iteration runs.
  `peak_rss_mb` is process `VmHWM`; `heap_mb` is the Go runtime memory snapshot
  after the operation; `op_alloc_mb` is cumulative allocation delta (not live
  heap); `cpu_ms`/`cpu_user_ms`/`cpu_sys_ms` are process `getrusage` deltas and
  `cpu_pct` = CPU/wall × 100 (can exceed 100 with concurrency/GC);
  `disk_write_bytes` is `/proc/self/io` `write_bytes` (storage-layer, often 0
  on tmpfs or when writeback lags); `write_syscall_bytes`/`read_syscall_bytes`
  are `wchar`/`rchar` (include loopback sockets/pipes); latency percentiles are
  nearest-index over observed samples; `cost_usd` is wall time × the default
  reference rate `SANDMAN_BENCH_COST_PER_HOUR=0.50`, not a provider quote.
  "MiB" in prose is bytes/1,048,576, matching the harness's `*_mb` fields.

### Raw artifacts

| File | Records | Contents |
|---|---:|---|
| `testdata/benchmarks/smoke-73b557c.jsonl` | 35 | Combined smoke suite (`SANDMAN_BENCH_MODE=smoke`, `ok sandman 7.660s`) |
| `testdata/benchmarks/historical-job-lookup-full-73b557c.jsonl` | 5 | Full 100k jobs × 500 samples, 5 sub-benchmarks |
| `testdata/benchmarks/publication-recovery-full-73b557c.jsonl` | 1 | Full 1M delivered + 10 pending (see cleanup caveat) |
| `testdata/benchmarks/backfill-planning-full-73b557c.jsonl` | 1 | Full 100k revisions |
| `testdata/benchmarks/backfill-scaling-full-73b557c.jsonl` | 20 | Full 100/1k/10k/100k items × 5 sub-benchmarks |
| `testdata/benchmarks/repository-startup-full-73b557c.jsonl` | 1 | Full 100 repos × 1,000 commits |
| `testdata/benchmarks/publication-scale-full-73b557c.jsonl` | 3 | Full 32/64/128 publishers, 512-file producer |
| `testdata/benchmarks/worker-input-transfer-full-73b557c.jsonl` | 1 | Full 10 GiB transfer, 64 MiB chunks, 16 files |
| `testdata/benchmarks/directory-ingestion-full-73b557c.jsonl` | 1 | Full 100k files × 256 B |
| `testdata/benchmarks/dashboard-queries-full-73b557c.jsonl` | 1 | Full 100 clients, 5,000 jobs, 32 pipelines, 16 hosts |
| `testdata/benchmarks/backup-under-load-full-73b557c.jsonl` | 1 | Full 20k CAS objects, 20 repos × 25 commits, 8 writers |
| `testdata/benchmarks/backup-with-cas-full-73b557c.jsonl` | 1 | Full 20k CAS objects + 500 commits |
| `testdata/benchmarks/cold-daemon-startup-full-73b557c.jsonl` | 1 | Full 100k terminal jobs |
| `testdata/benchmarks/publication-recovery-100k-override-73b557c.jsonl` | 1 | Intermediate 100k delivered + 10 pending on tmpfs (override, not full) |
| `testdata/benchmarks/retention-100k-override-73b557c.jsonl` | 1 | Intermediate 100k terminal jobs on tmpfs (override, not full) |

## Reproducible commands

Run from the repository root. `scripts/benchmarks.sh` sets `GOTOOLCHAIN` and
always passes `-benchtime=1x`. Commands used for the captured files:

```sh
export PATH="$HOME/.local/bin:$PATH"
export GOTOOLCHAIN=go1.26.5

# Combined smoke suite:
scripts/benchmarks.sh --mode smoke \
  --metrics testdata/benchmarks/smoke-73b557c.jsonl

# Full scenarios (each in its own process for an isolated peak RSS):
scripts/benchmarks.sh --mode full --bench '^BenchmarkHistoricalJobLookup$' \
  --metrics testdata/benchmarks/historical-job-lookup-full-73b557c.jsonl
scripts/benchmarks.sh --mode full --bench '^BenchmarkPublicationRecovery$' \
  --metrics testdata/benchmarks/publication-recovery-full-73b557c.jsonl
scripts/benchmarks.sh --mode full --bench '^BenchmarkBackfillPlanning$' \
  --metrics testdata/benchmarks/backfill-planning-full-73b557c.jsonl
scripts/benchmarks.sh --mode full --bench '^BenchmarkBackfillScaling$' \
  --metrics testdata/benchmarks/backfill-scaling-full-73b557c.jsonl
scripts/benchmarks.sh --mode full --bench '^BenchmarkRepositoryStartup$' \
  --metrics testdata/benchmarks/repository-startup-full-73b557c.jsonl
scripts/benchmarks.sh --mode full --bench '^BenchmarkConcurrentPublicationScale$' \
  --metrics testdata/benchmarks/publication-scale-full-73b557c.jsonl
scripts/benchmarks.sh --mode full --bench '^BenchmarkWorkerInputTransfer$' \
  --metrics testdata/benchmarks/worker-input-transfer-full-73b557c.jsonl
scripts/benchmarks.sh --mode full --bench '^BenchmarkDirectoryIngestion$' \
  --metrics testdata/benchmarks/directory-ingestion-full-73b557c.jsonl
scripts/benchmarks.sh --mode full --bench '^BenchmarkDashboardQueries$' \
  --metrics testdata/benchmarks/dashboard-queries-full-73b557c.jsonl
scripts/benchmarks.sh --mode full --bench '^BenchmarkBackupUnderLoad$' \
  --metrics testdata/benchmarks/backup-under-load-full-73b557c.jsonl
scripts/benchmarks.sh --mode full --bench '^BenchmarkBackupWithCAS$' \
  --metrics testdata/benchmarks/backup-with-cas-full-73b557c.jsonl
scripts/benchmarks.sh --mode full --bench '^BenchmarkColdDaemonStartup$' \
  --metrics testdata/benchmarks/cold-daemon-startup-full-73b557c.jsonl

# Intermediate override runs on /tmp tmpfs (explicit size overrides, not full):
SANDMAN_BENCH_MODE=smoke \
SANDMAN_BENCH_DELIVERIES=100000 SANDMAN_BENCH_PENDING_DELIVERIES=10 \
SANDMAN_BENCH_METRICS_FILE=testdata/benchmarks/publication-recovery-100k-override-73b557c.jsonl \
  go test . -run '^$' -bench '^BenchmarkPublicationRecovery$' \
  -benchtime=1x -count=1

SANDMAN_BENCH_MODE=smoke SANDMAN_BENCH_RETENTION_JOBS=100000 \
SANDMAN_BENCH_METRICS_FILE=testdata/benchmarks/retention-100k-override-73b557c.jsonl \
  go test . -run '^$' -bench '^BenchmarkRetentionSweep$' \
  -benchtime=1x -count=1
```

## Measured full-scale baselines (2026-12-17)

All rows below are measured from the JSONL artifacts unless explicitly marked
"not measured" or "extrapolated". Cost values are in `testdata/benchmarks/`.

### 1. Historical job lookup — 100,000 jobs, 500 requests per sub-benchmark

Fixture: 100,000 files / 16.50 MiB; `setup_ms` 47,133.70 ms; process peak RSS
199.17 MB; disk writes 0 (read-only). `op_ms` is the full 500-request batch;
latency columns are per request. `throughput` is requests/s.

| Sub-benchmark | op_ms | request p50 / p95 / p99 / max ms | req/s | heap MB | op_alloc MB | CPU ms (user / sys; %) | read_syscall B |
|---|---:|---|---:|---:|---:|---|---:|
| `inspect_by_id` | 16.61 | 0.030 / 0.054 / 0.070 / 0.165 | 30,098.5 | 85.74 | 4.84 | 21.46 (6.30 / 15.16; 129.2%) | 87,907 |
| `inspect_by_output_commit` | 17.02 | 0.032 / 0.046 / 0.065 / 0.141 | 29,380.3 | 85.94 | 5.02 | 20.93 (5.19 / 15.74; 123.0%) | 87,907 |
| `list_history_page` | 4,728.33 | 9.195 / 11.178 / 13.398 / 16.781 | 105.75 | 142.91 | 136.10 | 4,849.10 (4,534.15 / 314.95; 102.6%) | 8,810,407 |
| `query_by_output_commit` | 3,615.54 | 6.928 / 8.941 / 11.069 / 14.921 | 138.29 | 87.33 | 6.32 | 3,623.30 (3,623.30 / 0; 100.2%) | 87,907 |
| `query_success_page` | 4,456.66 | 8.513 / 11.002 / 14.960 / 16.537 | 112.19 | 150.18 | 143.65 | 4,587.12 (4,287.26 / 299.87; 102.9%) | 8,651,407 |

Caveat: all five sub-benchmarks ran in one process and share `peak_rss_mb`
199.17 MB; setup is the shared fixture. The page/query scans are the dominant
cost (seconds for 500 requests; p95 ~9–11 ms), while direct id/output-commit
lookups stay sub-0.1 ms p95. Whole `go test` wall time was 147.4 s.

### 2. Delivery recovery — 1,000,000 delivered + 10 pending deliveries

Fixture: 1,000,020 files / 243.19 MiB on ext4; `setup_ms` 263,547.29 ms.

| Run | op/wall ms | setup ms | peak RSS MB | heap MB | op_alloc MB | CPU ms (user / sys; %) | disk_write B | write_syscall B | read_syscall B | cost USD |
|---|---:|---:|---:|---:|---:|---|---:|---:|---:|---:|
| Full 1M + 10 (ext4) | 311,456.99 | 263,547.29 | 343.21 | 222.56 | 1,808.68 | 20,545.80 (11,304.13 / 9,241.66; 6.60%) | 126,976 | 8,758 | 255,033,945 | 0.043258 |
| Intermediate 100k + 10 (tmpfs override) | 1,378.65 | 871.52 | 53.06 | 23.38 | 175.26 | 1,565.76 (937.78 / 627.97; 113.57%) | 0 | 8,757 | 25,533,928 | 0.000191 |

Verification: both runs resolved all 10 pending deliveries to `delivered`;
full run reports `completed_deliveries=1000000`, `journal_files=1000010`,
`resolved_deliveries=10`.

Caveats:

- The full 1M run emitted its verified JSONL record, but its Go test process was
  terminated by the external 1,200 s wrapper timeout while deleting the
  1M-file tmpdir, so no final `PASS`/`ok` line was captured. The operation,
  verification, and metrics report had already completed before cleanup; the
  leftover fixture directory was removed manually and the filesystem was
  checked clean.
- The two rows are not directly comparable: the full row is on a 98% full ext4
  (~311 s operation + 263 s setup + multi-minute cleanup), whereas the 100k
  override is on tmpfs. The prior `docs/contributing/benchmarks.md` full baseline on the
  same host with ~53 GiB free was ~80 s op / ~37 s setup / 941.6 MB peak RSS.

### 3. Backfill planning — 100,000 revisions

Fixture: 100,001 files / 15.54 MiB; one linear repo history and one consuming
pipeline; `setup_ms` 8,054.29 ms; verified
`revisions=100000`, `planned_jobs=100000`, `affected_pipes=1`; `plan_bytes`
88,300,435 B (84.21 MiB), derived outside `op_ms`.

| op/wall ms | peak RSS MB | heap MB | op_alloc MB | CPU ms (user / sys; %) | disk_write B | write_syscall B | read_syscall B | cost USD |
|---:|---:|---:|---:|---|---:|---:|---:|---:|
| 4,304.19 | 134.39 | 90.12 | 671.85 | 4,779.86 (2,334.77 / 2,445.09; 111.05%) | 0 | 0 | 32,601,698 | 0.000598 |

Whole `go test` wall time was 19.0 s. `disk_write_bytes=0` reflects writeback
lag/accounting on the read-only measured phase; fixture setup wrote the 100k
commit files.

### 4. Backfill execution metadata — 100 / 1k / 10k / 100k items

Fixture setup per size: 4.06 ms (100), 36.98 ms (1k), 308.88 ms (10k),
3,081.10 ms (100k). Record sizes: 0.191 / 1.890 / 18.885 / 188.830 MiB.
Each size ran in one process; peak RSS grew with record/sub-benchmark state.

| Items | `load_decode` op_ms / alloc MB | `state_scan` op_ms | `reconcile_pass` op_ms / alloc MB | `update_item_write` op_ms / alloc MB / disk MiB | `lifecycle_updates_sample` op_ms (updates) / disk MiB |
|---:|---|---:|---|---|---|
| 100 | 2.59 / 0.49 | 0.0046 | 3.12 / 0.61 | 4.41 / 1.16 / 0.191 | 1,358.1 (100) / 20.53 |
| 1,000 | 21.26 / 4.85 | 0.0366 | 24.87 / 4.85 | 42.02 / 12.85 / 1.895 | 4,583.9 (10) / 18.95 |
| 10,000 | 181.09 / 52.56 | 0.3478 | 194.75 / 52.55 | 292.76 / 124.21 / 18.887 | 6,881.2 (10) / 188.88 |
| 100,000 | 1,759.04 / 543.98 | 5.769 | 1,838.62 / 543.99 | 16,989.46 / 1,196.18 / 188.832 | 39,706.6 (3) / 566.50 |

Detailed 100k sub-benchmark resources:

| Sub-benchmark | op_ms | heap MB | op_alloc MB | CPU ms (user / sys; %) | disk_write B | write_syscall B | read_syscall B |
|---|---:|---:|---:|---|---:|---:|---:|
| `load_decode` | 1,759.04 | 761.73 | 543.98 | 1,955.50 (1,748.15 / 207.35; 111.17%) | 0 | 0 | 198,003,653 |
| `state_scan` | 5.769 | 228.70 | 0.008 | 5.883 (5.883 / 0; 101.97%) | 0 | 0 | 1,403 |
| `reconcile_pass` | 1,838.62 | 761.73 | 543.99 | 2,053.31 (1,833.06 / 220.25; 111.68%) | 0 | 0 | 198,003,763 |
| `update_item_write` | 16,989.46 | 1,074.31 | 1,196.18 | 3,372.46 (3,118.18 / 254.28; 19.85%) | 198,004,736 | 198,002,503 | 198,003,653 |
| `lifecycle_updates_sample` (3 updates) | 39,706.56 | 972.70 | 3,588.52 | 10,112.36 (9,402.41 / 709.96; 25.47%) | 594,014,208 | 594,008,796 | 594,009,519 |

Caveat: at 100k the single-item update took ~17.0 s and wrote ~188.8 MiB on
ext4 (low CPU 19.9%, I/O dominated), versus the prior tmpfs measurement of
~2.91 s in `docs/contributing/benchmarks.md`. Peak RSS for the 100k process reached
2,007.25 MB during the 3-update lifecycle sample. Whole `go test` wall time
for full backfill scaling was 85.0 s.

### 5. Repository history — 100 repositories × 1,000 commits (100,000)

Fixture: 100,100 files / 15.54 MiB; `setup_ms` 3,029.77 ms; verified no orphan
report (`commits=100000`, `repositories=100`).

| op/wall ms | peak RSS MB | heap MB | op_alloc MB | CPU ms (user / sys; %) | disk_write B | write_syscall B | read_syscall B | cost USD |
|---:|---:|---:|---:|---|---:|---:|---:|---:|
| 1,595.10 | 19.98 | 2.86 | 189.09 | 1,705.29 (850.28 / 855.01; 106.91%) | 8,192 | 4,766 | 16,303,197 | 0.000222 |

### 6. Concurrent publications — 32 / 64 / 128 publishers, 512-file producer

Each publisher has its own repo/branch/subscriber; the large producer writes
512 files × 256 B; the other 31/63/127 are single-file metadata producers.
`small_done_before_large_end` = 31 / 63 / 127; `small_blocked_behind_large` =
0; `correct_commits`/`correct_deliveries`/`correct_jobs` = 32 / 64 / 128 for
all. `throughput_ops_per_s` is publications/s.

| Publishers | op/wall ms | setup ms | peak RSS MB | heap MB | op_alloc MB | CPU ms (user / sys; %) | disk_write B | write_syscall B | read_syscall B | throughput ops/s | cost USD |
|---:|---:|---:|---:|---:|---:|---|---:|---:|---:|---:|---:|
| 32 | 3,557.05 | 15.29 | 21.29 | 3.19 | 85.65 | 710.97 (448.28 / 262.69; 19.99%) | 22,749,184 | 17,883,100 | 18,153,330 | 8.996 | 0.000494 |
| 64 | 1,574.12 | 22.36 | 22.67 | 2.12 | 105.49 | 1,018.01 (574.96 / 443.05; 64.67%) | 24,887,296 | 18,290,698 | 19,561,782 | 40.658 | 0.000219 |
| 128 | 1,781.83 | 50.45 | 24.26 | 3.64 | 159.57 | 1,919.84 (1,145.08 / 774.76; 107.75%) | 29,687,808 | 19,511,641 | 23,258,214 | 71.836 | 0.000247 |

Latency/contention details:

| Publishers | large latency ms (write ms) | small p50 / p95 / p99 / max ms | pre-Write wait p50 / max ms | avg concurrency | parallel utilization |
|---:|---|---|---|---:|---:|
| 32 | 3,556.32 (3,538.12) | 88.03 / 110.96 / 111.76 / 112.54 | 1.91 / 5.20 | 1.786 | 0.056 |
| 64 | 1,572.67 (1,553.72) | 166.78 / 219.00 / 224.43 / 224.56 | 5.62 / 8.73 | 7.757 | 0.121 |
| 128 | 1,781.79 (1,758.97) | 336.45 / 442.82 / 447.49 / 450.72 | 11.98 / 18.57 | 22.526 | 0.176 |

Caveat: these runs are dominated by the large producer's 512-file ext4 writes
on the near-full filesystem and show order-dependent/variable large-write
latency (32 publishers took longer than 64/128); the prior recorded full
baseline for 32 publishers with a 512-file producer was 596.9 ms op. The
correctness/blocking invariants (`small_blocked_behind_large=0`) are stable.
Fixture payload is small (0.133–0.156 MiB reported; `large_dir_files=512`).
Whole `go test` wall time was 8.3 s.

### 7. Worker input transfer — 10 GiB, 64 MiB chunks, 16 files (160 shipments)

Production `execOnHost` JSON/base64 request over loopback HTTP to a
digest-verifying receiver; sequential bounded-memory shipments reuse payload
buffers. Verified receiver totals 10,737,418,240 B / 2,560 files
(16 files × 160 transfers).

| op/wall ms | setup ms | throughput MiB/s | shipment p50 / p95 / p99 / max ms | peak RSS MB | heap MB | op_alloc MB | CPU ms (user / sys; %) | disk_write B | write_syscall B | read_syscall B | cost USD |
|---:|---:|---:|---|---:|---:|---:|---|---:|---:|---:|---:|
| 106,068.84 | 70.64 | 96.54 | 650.65 / 724.39 / 751.75 / 814.22 | 1,030.31 | 492.03 | 92,938.37 | 115,736.75 (103,701.35 / 12,035.41; 109.11%) | 0 | 14,316,966,730 | 14,316,968,104 | 0.014732 |

Caveat: `write_syscall_bytes` (~14.32 GB) is the base64/JSON wire volume
(~1.33× the 10 GiB payload); no worker-disk materialization or container
execution is included. Peak RSS 1,030 MB is the highest steady-state memory of
the full qualification scenarios and the key memory budget target. Whole `go test` wall
time was 106.3 s.

### 8. Directory ingestion — 100,000 files × 256 B

Production `watch.Engine.Sync` over nested source tree with an in-memory
`watch.Remote`; verified 100,000 changes/published commit and journal.
Fixture: 100,000 files / 24.41 MiB; `setup_ms` 3,965.81 ms. `journal_bytes` =
25,800,144 B; `remote_puts` = 100,000 / 25,600,000 B; `files_per_second` =
15,576.1.

| op/wall ms | peak RSS MB | heap MB | op_alloc MB | CPU ms (user / sys; %) | disk_write B | write_syscall B | read_syscall B | cost USD |
|---:|---:|---:|---:|---|---:|---:|---:|---:|
| 6,420.10 | 207.67 | 136.28 | 4,078.92 | 8,196.61 (4,705.90 / 3,490.71; 127.67%) | 52,801,536 | 52,800,413 | 51,201,391 | 0.000892 |

Caveat: remote is in-memory counters/validator (no blob/commit persistence,
HTTP, deliveries, or jobs), so this excludes production upload persistence
cost. Whole `go test` wall time was 15.8 s.

### 9. Dashboard querying — 100 simultaneous clients × 1 refresh

Loopback `httptest` server over production `apiHandler`; 100 clients × 8
requests = 800 requests, 5,000 jobs, 32 pipelines, 16 hosts. Fixture: 5,060
files / 0.903 MiB; `setup_ms` 351.43 ms. All responses verified HTTP 200 and
non-empty; `response_bytes` = 6,616,591 B (~6.31 MiB).

| op/wall ms | throughput req/s | request p50 / p95 / p99 / max ms | refresh p50 / p95 / p99 / max ms | peak RSS MB | heap MB | op_alloc MB | CPU ms (user / sys; %) | write_syscall B | read_syscall B | cost USD |
|---:|---:|---|---|---:|---:|---:|---|---:|---:|---:|
| 302.27 | 2,646.66 | 4.210 / 160.633 / 186.550 / 191.364 | 291.98 / 300.76 / 301.18 / 301.84 | 90.50 | 16.33 | 768.36 | 2,530.91 (1,862.32 / 668.59; 837.31%) | 6,832,259 | 12,882,850 | 0.000042 |

Caveat: p95 request latency is dominated by 100-client concurrency and
loopback/server scheduling; no browser JSON parsing/rendering. Whole `go test`
wall time was 1.65 s.

### 10. Backup under write load — 20k CAS objects, 20 repos × 25 commits, 8 writers

Fixture: 22,000 files / 20.51 MiB; `setup_ms` 6,559.40 ms (includes writer
warm-up). Archive streamed and counted, not persisted: 2,121,114 B (2.02 MiB),
`archive_mb_s` = 3.35. Writers: 8, 4,096 B payload, 37 commits / 151,552 B
during the run; 37 writes started, 29 completed during backup, 37 overlapping.
Write latency includes queueing behind the store lock held during backup
capture.

| op/wall ms | peak RSS MB | heap MB | op_alloc MB | CPU ms (user / sys; %) | disk_write B | write_syscall B | read_syscall B | write latency p50 / p95 / p99 / max ms | cost USD |
|---:|---:|---:|---:|---|---:|---:|---:|---|---:|
| 604.05 | 41.63 | 14.57 | 76.62 | 667.30 (409.72 / 257.58; 110.47%) | 520,192 | 29,808 | 21,817,037 | 11.110 / 573.516 / 574.172 / 574.890 | 0.000084 |

Caveat: backup and store writes are in-process; no HTTP/delivery/job creation,
and writers stop when backup finishes. Whole `go test` wall time was 8.6 s.

### 11. Retention sweep — 1,000,000 target NOT MEASURED; 100,000 override measured

The full 1M-terminal-directory retention scenario was **not run** in this
capture. It needs ~3M inodes and several GiB on the repository filesystem,
which had only ~11–12 GiB free and was 98–99% full; the prior full attempt in
`docs/contributing/benchmarks.md` also did not complete on host/time budget. Do not record a
full 1M retention baseline until it runs on a host with sufficient space,
inodes, and a raised test timeout.

Measured intermediate override (100,000 terminal job dirs on `/tmp` tmpfs;
`fixture_files=200000`, `fixture_mb=10.204`, `setup_ms=976.72`, verified
`pruned_jobs=100000`, `terminal_jobs=100000`):

| op/wall ms | peak RSS MB | heap MB | op_alloc MB | CPU ms (user / sys; %) | disk_write B | write_syscall B | read_syscall B | cost USD |
|---:|---:|---:|---:|---|---:|---:|---:|---:|
| 7,713.21 | 116.94 | 44.70 | 688.54 | 6,045.74 (2,612.23 / 3,433.50; 78.38%) | 0 | 18,874,159 | 10,701,385 | 0.001071 |

Whole `go test` wall time was 16.9 s. Extrapolation only: the operation appears
linear in terminal directories from the 1,000-dir smoke result (~79 ms) and
this 100k result (~7.7 s), so full 1M prune is roughly ~77 s, plus multi-minute
fixture generation and cleanup on ext4; the total wall time is dominated by
file creation/deletion, not prune.

### Additional existing full-scale scenarios measured

| Benchmark (size) | op/wall ms | setup ms | peak RSS MB | heap MB | op_alloc MB | CPU ms (user / sys; %) | disk_write B | write_syscall B | read_syscall B | cost USD |
|---|---:|---:|---:|---:|---:|---|---:|---:|---:|---:|
| `ColdDaemonStartup` (100k jobs) | 11,627.55 | 34,528.95 | 245.73 | 207.40 | 879.08 | 3,246.10 (2,333.40 / 912.70; 27.92%) | 25,481,216 | 25,474,214 | 17,301,392 | 0.001615 |
| `BackupWithCAS` (20k objects, 500 commits, 20 repos) | 575.12 | 8,160.51 | 42.66 | 22.71 | 74.83 | 613.31 (371.01 / 242.31; 106.64%) | 4,096 | 62 | 21,725,721 | 0.000080 |

`BackupWithCAS` archive stream = 2,112,902 B (2.02 MiB).
`ColdDaemonStartup` was much slower than the prior recorded full baseline
(4,082 ms op / 4,677 ms setup with ~53 GiB free on ext4); the difference is
consistent with the near-full filesystem and concurrent load during this
capture, and should be re-measured on a clean qualification runner before
setting a cold-startup budget. Whole `go test` wall times were 151.9 s and
10.1 s respectively.

## Smoke suite baseline (CI default, 2026-12-17)

Command: `scripts/benchmarks.sh --mode smoke --metrics
testdata/benchmarks/smoke-73b557c.jsonl`. Result: `PASS`,
`ok sandman 7.660s`, 35 JSONL records. All fixtures used `/tmp` tmpfs; combine
run's `peak_rss_mb` is process-wide high-water 230.83 MB (the 10k backfill
sub-benchmarks ran first), so isolated peaks are lower. Full details, including
all latency and syscall fields, are in the JSONL.

| Benchmark (smoke size) | Key measured values |
|---|---|
| `HistoricalJobLookup` (2k jobs, 50 samples) | `inspect_by_id` op 1.90 ms, req p50/p95 0.035/0.047 ms; `inspect_by_output_commit` 2.05 ms, 0.040/0.051 ms; `list_history_page` 74.69 ms, p50/p95 1.452/2.040 ms; `query_by_output_commit` 8.15 ms, 0.153/0.236 ms; `query_success_page` 81.73 ms, 1.621/2.036 ms; setup 20.72 ms; op_alloc 0.49–14.36 MB. |
| `PublicationRecovery` (5k + 10 pending) | op 79.08 ms, setup 41.90 ms, 10/10 resolved, op_alloc 8.97 MB, CPU 87.19 ms (110.3%), write_syscall 8,754 B. |
| `BackfillPlanning` (1,000 revisions) | op 49.11 ms, setup 39.95 ms, 1,000 planned jobs, plan_bytes 883,431 B, op_alloc 5.69 MB, CPU 56.56 ms (115.2%). |
| `BackfillScaling` (100/1k/10k items) | 10k: `load_decode` 192.09 ms, `state_scan` 0.361 ms, `reconcile_pass` 182.95 ms, `update_item_write` 307.17 ms, lifecycle sample (10 updates) 2,987.16 ms; record 18.88 MiB, op_alloc up to 1,210.05 MB; 100k not in smoke. |
| `RepositoryStartup` (100 × 20 = 2,000 commits) | op 33.84 ms, setup 18.78 ms, no orphan report, op_alloc 4.03 MB, CPU 39.01 ms (115.3%). |
| `TriggerRecovery` (0/10/100 unresolved) | op 0.022 / 0.798 / 10.76 ms; op_alloc 0.023 / 0.104 / 2.37 MB; superlinear rescan remains as documented in `benchmarks.md`. |
| `BackupWithCAS` (500 objects, 8 commits) | op 21.77 ms, setup 34.81 ms, op_alloc 2.76 MB, CPU 22.20 ms. |
| `RetentionSweep` (1,000 dirs) | op 79.02 ms, setup 11.13 ms, op_alloc 6.97 MB, pruned 1,000. |
| `ConcurrentPublication` (32, 64-file producer) | op 54.40 ms, setup 5.06 ms, 32/32/32 verified, op_alloc 11.45 MB, CPU 154.83 ms (284.6%), small p50/p95 26.16/39.23 ms, 588.25 ops/s. |
| `ConcurrentPublicationScale/publishers=32` (smoke) | op 48.00 ms, setup 5.30 ms, 32/32/32, small p50/p95 21.21/32.57 ms, 666.71 ops/s. |
| `WorkerInputTransfer` (16 MiB, 4 × 4 MiB, 16 files) | op 221.93 ms, setup 5.09 ms, 72.10 MiB/s, shipment p50/p95/p99 50.89/56.23/56.23 ms, op_alloc 158.20 MB, CPU 268.24 ms (120.9%). |
| `DirectoryIngestion` (1,000 files × 256 B) | op 62.52 ms, setup 10.58 ms, 15,995 files/s, journal 258,144 B, ingest 1,000 files / 256,000 B (0.244 MiB), op_alloc 40.11 MB, CPU 94.60 ms (151.3%). |
| `DashboardQueries` (8 clients × 1 refresh) | op 12.74 ms, setup 11.46 ms, request p50/p95 0.736/5.397 ms, refresh p50/p95 12.16/12.48 ms, 5,022 req/s, op_alloc 10.30 MB, CPU 95.04 ms (745.8%). |
| `BackupUnderLoad` (500 objects, 4 repos × 2 commits, 2 writers) | op 21.58 ms, setup 29.40 ms, op_alloc 3.01 MB, CPU 28.50 ms, 9 writes started / 7 completed during, 7 overlapping; archive/handler metrics in JSONL. |
| `ColdDaemonStartup` (2,000 jobs) | op 122.58 ms, setup 22.79 ms, op_alloc 26.68 MB, CPU 143.18 ms (116.8%). |

Note: the smoke `DirectoryIngestion` fixture is 1,000 × 256 B = 256,000 B
(0.244 MiB; `fixture_files=1000`). The smoke `BackfillScaling` 10k process
peak is the source of the combined 230.83 MB high-water mark.

## Caveats and comparability

- **Single-sample baselines.** Each full scenario is one `-benchtime=1x
  -count=1` sample; run-to-run variance is not characterized here. Latency
  percentiles come from 160–800 observed samples depending on the scenario
  (dashboard: 800 requests; historical lookup: 500 per sub-benchmark; transfer:
  160 shipments; backup writes: 37), so p99 is near the maximum for small
  sample sets.
- **Near-full ext4 distorts full-mode numbers.** The repository filesystem had
  only ~11–12 GiB free (98–99% full) during capture. File creation/deletion and
  journal/writeback latency were visibly slower than prior baselines in
  `docs/contributing/benchmarks.md` (e.g. cold startup, 1M delivery recovery, backfill
  single-item writes, publication large producer). Re-measure on the
  qualification runner with adequate free space/inodes before setting tight
  budgets; use these values as an upper-envelope initial baseline.
- **Uncommitted changes in the capture tree.** The capture working tree
  contained uncommitted changes (listed above); exact values can shift as those
  changes land. Re-capture from a clean commit for release baselines.
- **Disk metrics are noisy.** `disk_write_bytes` was 0 on tmpfs and frequently
  lagged writes on ext4 (writeback accounting); use `write_syscall_bytes`,
  `disk_write_bytes`, and latency/op time together, and never require
  `disk_write_bytes > 0` for correctness. `peak_rss_mb` is process-wide; run a
  single benchmark in isolation for a clean peak. `op_alloc_mb` is cumulative
  allocation, not live memory.
- **Scope boundaries** match the scenario matrix in `docs/contributing/benchmarks.md`:
  worker transfer excludes container/worker-disk writes; directory ingestion
  uses an in-memory remote; dashboard excludes browser rendering; backup under
  load uses direct store writers and a counted archive stream; publication
  recovery full run's cleanup exceeded the wrapper timeout after metrics were
  emitted (recorded as measured, no final PASS line).
- **Unrun full scenario:** `RetentionSweep` at 1,000,000 terminal dirs. Do not
  report the 100k override as the full baseline or invent a 1M measurement.

## Initial regression-budget recommendations (historical design note)

These recommendations are preserved for design rationale and are superseded by
the implemented budget configs in the next section; use the configs under
`scripts/benchmark-budgets/` as the authoritative rules.

1. **Re-baseline on the qualification runner first.** Run each scenario 3
   times (or at least the noisy/small ones) from a clean, idle host with ext4
   ≥15% free space/inodes, `-benchtime=1x`, and the same Go/toolchain settings.
   Record medians and p95/p99 spread; use this document's values only as the
   initial smoke/CI ceilings until that capture lands.
2. **Budget correctness invariants as hard exact checks, not tolerances:**
   - `PublicationRecovery.resolved_deliveries == pending_deliveries == 10`
     and `completed_deliveries == 1000000` (full).
   - `ConcurrentPublicationScale.correct_commits/deliveries/jobs ==
     publishers` and `small_blocked_behind_large == 0` remain hard; the
     scheduler-sensitive `small_done_before_large_end` (32/64/128) is a soft
     observation because CPU contention can delay small publishers even when
     the publication lock is not blocking them.
   - `BackfillPlanning.revisions == planned_jobs == 100000`,
     `affected_pipes == 1`.
   - `BackfillScaling`: expected item counts/visits per sub-benchmark.
   - `DirectoryIngestion.changes == ingested_files == 100000`,
     `remote_puts == 100000`, journal exists/nonzero.
   - `DashboardQueries.requests == 800` (100 clients × 8) and all HTTP 200.
   - `BackupUnderLoad.writes_started_during >= 1`, `archive_bytes > 0`; writers
     overlap.
   - `WorkerInputTransfer` receiver verified 10 GiB / 2,560 files / digests.
3. **Suggested initial ceilings** (generous ~2× this single near-full-disk
   capture; tighten after the clean 3-run qualification baseline). Use full
   benchmark/sub-benchmark names in threshold files:
   - Latency (p95): `BenchmarkHistoricalJobLookup/inspect_by_id.latency_p95_ms
     <= 1`, `.../inspect_by_output_commit.latency_p95_ms <= 1`,
     `.../list_history_page.latency_p95_ms <= 25`,
     `.../query_by_output_commit.latency_p95_ms <= 20`,
     `.../query_success_page.latency_p95_ms <= 25`;
     `BenchmarkDashboardQueries.latency_p95_ms <= 350`,
     `BenchmarkDashboardQueries.refresh_p95_ms <= 650`;
     `BenchmarkConcurrentPublicationScale/publishers=32.small_latency_p95_ms <= 225`
     and publishers 64 / 128 `<= 450` / `<= 900`;
     `BenchmarkWorkerInputTransfer.latency_p95_ms <= 1500`;
     `BenchmarkBackupUnderLoad.write_latency_p95_ms <= 1200`.
   - Wall/op: `BenchmarkBackfillPlanning.op_ms <= 9000`;
     `BenchmarkRepositoryStartup.op_ms <= 4000`;
     `BenchmarkDirectoryIngestion.op_ms <= 13000`;
     `BenchmarkDashboardQueries.op_ms <= 1000`;
     `BenchmarkBackupUnderLoad.op_ms <= 1500`;
     `BenchmarkBackupWithCAS.op_ms <= 1500`;
     `BenchmarkColdDaemonStartup.op_ms <= 25000`;
     `BenchmarkHistoricalJobLookup/list_history_page.op_ms <= 10000` (and
     `query_success_page` similarly);
     `BenchmarkWorkerInputTransfer.op_ms <= 220000` with
     `throughput_mb_s >= 50`;
     `BenchmarkPublicationRecovery.op_ms <= 600000` (only as a non-flaky
     ceiling while ext4 state is variable; tighten to ~2× clean baseline);
     `BenchmarkConcurrentPublicationScale/publishers=32/64/128.op_ms <=
     7000/4000/5000`;
     `BenchmarkBackfillScaling/items=100000/load_decode.op_ms <= 5000`,
     `.../reconcile_pass.op_ms <= 5000`,
     `.../update_item_write.op_ms <= 40000`,
     `.../lifecycle_updates_sample.op_ms <= 90000`;
     `BenchmarkRetentionSweep.op_ms` only set after a full 1M run (and keep the
     1k smoke threshold in the meantime).
   - Memory (`peak_rss_mb`, isolated runs): `BenchmarkWorkerInputTransfer <=
     2048`; `BenchmarkBackfillScaling/items=100000/lifecycle_updates_sample <=
     3072`; `BenchmarkPublicationRecovery <= 1024`;
     `BenchmarkHistoricalJobLookup <= 512`; `BenchmarkDashboardQueries <= 256`;
     `BenchmarkDirectoryIngestion <= 512`; `BenchmarkColdDaemonStartup <= 512`;
     other scenarios `<= 256`.
   - Disk/IO sanity: require `write_syscall_bytes >= 1` where writes occur
     (journal/publication/backup/setup scenarios), and for backfill 100k
     `update_item_write` / `lifecycle_updates_sample` assert disk/write bytes
     stay O(N) (e.g. `disk_write_bytes <= 300000000` per update, lifecycle
     sample `<= 800000000` for 3 updates) to catch accidental full-record
     rewrite increases. Do not gate on `disk_write_bytes` alone on tmpfs.
4. **Separate CI smoke gates from full qualification gates.** Keep the ~8 s
   smoke suite as the per-PR gate with generous ceilings (or invariant checks
   only for one-shot scenarios); run full scenarios in a scheduled/release job
   with its own thresholds and clean storage. `RetentionSweep` full and any
   extreme-scale additions should require an explicit host capability check.
5. **Make regression policy reproducible:** check in a threshold file per
   runner (hardware/filesystem class), record the runner fingerprint and
   baseline JSONL alongside it, and define regression as (a) any invariant
   mismatch, (b) any metric above its ceiling, or (c) a sustained (>configurable
   %) median regression across repeated runs. Revisit all budgets after
   the chunked backfill storage redesign and the 2026-12-18 storage/CAS/transfer
   optimization land, since those intentionally change the backfill baseline.

## Implemented budgets and qualification policy

The measurements above are preserved unchanged as the recorded baseline
evidence. The first machine-readable budget configs derived from them are:

- `scripts/benchmark-budgets/smoke.yaml` — per-PR smoke gate (bounded fixtures,
  hard invariants/memory/disk bounds, hard hang envelopes, soft performance
  budgets with generous tolerance).
- `scripts/benchmark-budgets/full.yaml` — full release qualification on a
  clean runner (hard invariants/bounds and generous median performance
  ceilings, tighter soft early-warning budgets, plus soft backfill growth
  comparisons).
- `scripts/benchmark-budgets/qualification.yaml` — bounded qualification
  profile for the transfer/indexed smoke fixtures plus the bounded
  `BenchmarkIndexQuery` and `BenchmarkOperationsMatrix` workloads (hard
  structural/resource/index invariants, soft timing ceilings); run with
  `make benchmark-qualification`. The index/query
  measured smoke/full results, raw `testdata/benchmarks/index-query-*.jsonl`
  artifacts, and limits/caveats are recorded in
  [`benchmarks.md`](benchmarks.md#indexquery-benchmark-fixtures)
  and are preserved as separate evidence rather than rewriting the initial
  tables above.
- `scripts/check-benchmark-budgets` (`scripts/benchmarkbudgets/`) — consumes
  this JSONL schema, reports scenario/metric/observed/limit, exits nonzero on
  hard violations, and can validate configs without running benchmarks.
- `scripts/release-check.sh` validates the smoke, full, and qualification
  configs on every release check, runs the bounded
  `make benchmark-qualification` profile, and
  optionally evaluates captured full JSONL metrics via
  `SANDMAN_BENCH_QUALIFY_METRICS` (routine release-check never runs the
  10 GiB/full suite).

Policy details, metric coverage (peak memory, wall time, disk writes, CPU, p95
latency), smoke-vs-full separation, runner caveats, and the budget update
process are documented in [`benchmarks.md`](benchmarks.md) under "Regression
budgets and release qualification".

Notes on baseline mapping (no recorded value above is rewritten):

- The smoke and full configs use the recorded smoke/full JSONL values above
  (and the "Additional existing full-scale scenarios" rows) for their
  `baseline` fields; windows for hard envelopes and explicit memory/disk bounds
  are documented inline in the YAML.
- `BackfillScaling` configs target the current chunked-layout harness
  (`load_manifest`, `item_lookup`, `state_scan`, `reconcile_pass`,
  `update_item_write`, `lifecycle_updates_sample`), using the post-change
  medians in `benchmarks.md` ("Post-change baseline"). The
  `testdata/benchmarks/backfill-scaling-*.jsonl` artifacts above were captured
  before that harness change and remain historical evidence; the legacy
  `load_decode` measurements are not used as current thresholds, and the
  chunked disk bounds (<=16 MiB per update, <=64 MiB per bounded lifecycle
  sample) intentionally reject a return to legacy full-record rewrites
  (188.8 MiB/update at 100k).
- `RetentionSweep` at 1,000,000 terminal directories remains unmeasured: its
  full-config rule is optional and checks only `pruned_jobs == terminal_jobs`,
  with no invented timing/memory ceiling. The smoke rule uses the 1,000-dir
  baseline.
- Full `TriggerRecovery` 1000/10000 remain optional invariants-only rules until
  the known superlinear scan is addressed; the full publication base scenario
  is optional because the scale rules are the primary qualification gate.
- Budgets should be re-baselined on the qualification runner (and after
  approved optimization/toolchain/runner changes) following the update process
  in `benchmarks.md`; preserve this file's measurement history by appending new
  dated provenance rather than overwriting these tables.

## Index/scan optimization measurements (2026-12-17)

This section records before/after measurements for the 2026-12-17 index/scan
optimization pass; all tables above remain the initial baseline and are
unchanged. Detailed investigation notes are preserved in the frozen
[benchmark optimization investigations archive](../audits/archive/benchmarks/optimization-investigations-2026-12-18.md).

### Provenance and method for the optimization pair

- **Date:** 2026-12-17.
- **Host/toolchain:** same reference capture hardware (Linux x86_64; AMD Ryzen
  Threadripper PRO 5955WX, 32 logical CPUs, 436 GiB RAM) and Go `go1.26.5`
  (`GOTOOLCHAIN=go1.26.5`).
- **Filesystem:** `/tmp` tmpfs (219 GiB, 1,048,576 inodes). The repository
  ext4 was 98% full (~11 GiB free) during this pass, so the pair runs used
  explicit tmpfs sizes instead of the near-full ext4 full-mode fixtures.
- **Before/after source:** "before" was a clean `HEAD a6e0102` checkout
  extracted with `git archive HEAD` into a temporary tree (with the same
  checked-in benchmark harness); "after" was the working tree containing the
  optimization changes. Both binaries were built with the same toolchain
  and run with one isolated Go benchmark process per command, one sample
  (`-benchtime=1x -count=1`, with `-benchmem`).
- **Caveats:** single-sample values are not a distribution; run-to-run noise is
  visible in the unchanged inspection sub-benchmarks (17.0→13.3 ms and
  16.6→18.7 ms) and in setup times. Values are not directly comparable to the
  near-full ext4 initial tables above; compare each before/after pair on the
  same tmpfs. CPU profiles are process-wide and include fixture setup/cleanup.
- **Profiles captured from the before tree:** `-cpuprofile` for
  `BenchmarkHistoricalJobLookup` at 10k jobs × 200 samples,
  `BenchmarkTriggerRecovery/unresolved_1000` in full mode, and
  `BenchmarkPublicationRecovery` at 100k delivered + 10 pending.

### Before/after: HistoricalJobLookup (100k jobs, 500 samples per sub-benchmark)

Fixture: 100,000 files / 16.50 MiB on tmpfs; fixture setup excluded from
`op_ms` (before 945.7 ms, after 893.7 ms; shared process peak RSS below).
All five sub-benchmarks ran in one process per side; latency percentiles are
per request; `op_ms`/metric rows are for 500 requests. `read_syscall_bytes` is
total `rchar` for the measured operation.

| Sub-benchmark | side | op_ms | p50 / p95 / p99 / max ms | req/s | heap MB | op_alloc MB | read syscall B |
|---|---|---:|---|---:|---:|---:|---:|
| `inspect_by_id` | before | 17.04 | 0.032 / 0.047 / 0.060 / 0.120 | 29,339 | 85.63 | 4.720 | 87,884 |
|  | after | 13.32 | 0.025 / 0.034 / 0.042 / 0.145 | 37,543 | 99.83 | 4.720 | 87,884 |
| `inspect_by_output_commit` | before | 16.63 | 0.032 / 0.043 / 0.052 / 0.129 | 30,060 | 85.78 | 4.853 | 87,884 |
|  | after | 18.74 | 0.036 / 0.057 / 0.077 / 0.129 | 26,675 | 99.98 | 4.853 | 87,884 |
| `list_history_page` | before | 4,771.0 | 9.277 / 11.03 / 15.26 / 17.17 | 104.8 | 138.4 | 131.5 | 8,810,384 |
|  | after | 610.6 | 1.203 / 1.289 / 1.782 / 9.106 | 818.8 | 142.0 | 132.9 | 8,810,384 |
| `query_by_output_commit` | before | 3,457.0 | 6.772 / 7.619 / 8.883 / 13.64 | 144.6 | 87.30 | 6.241 | 87,884 |
|  | after | 11.10 | 0.021 / 0.029 / 0.041 / 0.118 | 45,065 | 101.7 | 4.928 | 87,884 |
| `query_success_page` | before | 4,255.0 | 8.356 / 9.632 / 11.01 / 15.66 | 117.5 | 145.7 | 139.1 | 8,651,384 |
|  | after | 615.2 | 1.199 / 1.591 / 1.737 / 7.922 | 812.7 | 149.4 | 140.5 | 8,651,384 |

Process `peak_rss_mb` for the combined five-sub-benchmark process rose from
200.6 MB to 232.5 MB (+31.9 MB) after adding the secondary posting buckets; the
after heap after the fixture/index load is ~99.8 MB versus ~85.6 MB. Per-query
`list_history_page` and `query_success_page` throughput rose ~7.8×/~6.9× and
`query_by_output_commit` ~311×. Page validation read volume is unchanged
(`loadJobRec` still reads/parses each returned record).

### Before/after: TriggerRecovery (full mode, unresolved 0–10,000, tmpfs)

Fixture files = unresolved records under `triggers/`; each remaining delivery
is unresolved after reconciliation (fixture has no ledger credit), preserving
`remaining_deliveries == unresolved_deliveries`. `op_alloc_mb` and `B/op` are
per measured reconcile call.

| Unresolved | side | op_ms | op_alloc MB | B/op | allocs/op |
|---:|---|---:|---:|---:|---:|
| 0 | before | 0.038 | 0.023 | 32,384 | 61 |
|  | after | 0.040 | 0.023 | 32,384 | 61 |
| 10 | before | 0.90 | 0.104 | 117,736 | 1,117 |
|  | after | 0.52 | 0.070 | 81,352 | 617 |
| 100 | before | 12.48 | 2.371 | 2,494,600 | 27,880 |
|  | after | 3.43 | 0.413 | 441,080 | 4,507 |
| 1,000 | before | 493.8 | 177.1 | 185,670,784 | 2,081,540 |
|  | after | 34.67 | 4.017 | 4,220,096 | 44,148 |
| 10,000 | before | 40,285 | 20,182 | 21,162,244,856 | 200,903,641 |
|  | after | 310.0 | 42.74 | 44,819,912 | 440,332 |

At 10,000 unresolved deliveries, `op_ms` fell ~130×, cumulative `op_alloc_mb`
fell ~472×, `read_syscall_bytes` fell from 4,299,159 B to 2,150,266 B, and
`remaining_deliveries` remained 10,000. This addresses the superlinear trigger
recovery risk described above.

### Before/after: PublicationRecovery with missing unresolved index (tmpfs)

Fixture: N delivered records + 10 pending delivery records with a matching
finished 10-commit branch, written directly (so `.index/unresolved.json` is
absent and `Unresolved()` rebuilds it from authoritative records). All 10
pending deliveries resolved to `delivered` on both sides.

| Completed + pending | side | op_ms | CPU ms (user / sys; %) | heap MB | op_alloc MB | peak RSS MB | read syscall B | write syscall B |
|---:|---|---:|---|---:|---:|---:|---:|---:|
| 100,000 + 10 | before | 1,307 | 1,449 (798 / 651; 110.9%) | 28.13 | 176.8 | 52.26 | 25,533,920 | 8,757 |
|  | after | 229.5 | 2,239 (1,372 / 867; 975.4%) | 17.88 | 176.8 | 54.38 | 25,533,921 | 8,758 |
| 500,000 + 10 | before | 6,739 | 8,708 (5,619 / 3,089; 129.2%) | 139.9 | 882.3 | 181.0 | 127,533,923 | 8,755 |
|  | after | 1,111.5 | 11,327 (7,295 / 4,032; 1,019%) | 130.0 | 882.3 | 196.8 | 127,533,923 | 8,756 |

The 100k operation wall time fell 5.7× and 500k fell 6.1×; CPU rose ~1.3–1.5×
from parallel fan-out, heap after the operation fell (17.9/130.0 MB), and
peak RSS rose 2.1/15.8 MB from concurrent worker state and the directory-entry
slice. Per-op allocation bytes and read/write syscall volume were otherwise
unchanged. The full 1M + 10 ext4 baseline above (311 s wall / 20.5 s CPU) was
not re-run in this pass because the repository filesystem remained near full;
the same parallel rebuild path applies but a clean-runner re-measure is needed
before tightening its budget. Remaining bottlenecks and follow-ups are listed
in the [benchmark optimization investigations archive](../audits/archive/benchmarks/optimization-investigations-2026-12-18.md).

## Storage/CAS/transfer optimization measurements (2026-12-18)

This section records before/after measurements for the follow-up
storage/CAS/transfer optimization pass; all tables above remain the initial
baseline and are unchanged. Detailed investigation notes are preserved in the
frozen
[benchmark optimization investigations archive](../audits/archive/benchmarks/optimization-investigations-2026-12-18.md).

### Provenance and method for this optimization pair

- **Date:** 2026-12-18.
- **Host/toolchain:** same reference capture hardware (Linux x86_64; AMD Ryzen
  Threadripper PRO 5955WX 16-Cores / 32 logical CPUs, 436 GiB RAM) and Go
  `go1.26.5` (`GOTOOLCHAIN=go1.26.5`).
- **Filesystem:** `/tmp` tmpfs (219 GiB). The repository ext4 filesystem was
  still near full, so this pass used scaled tmpfs fixtures and did not re-run
  the near-full ext4 full-mode tables. Compare rows only within each pair.
- **Before/after source:** "before" is a clean `HEAD 8be0a45` checkout
  extracted with `git archive HEAD` into a temporary tree, with
  `internal/store/write_bench_test.go` copied in so both sides ran the same
  bench entry point. "After" is the working tree containing this pass (other
  uncommitted changes in unrelated files were present; the measured code paths
  were changed only by this pass). Both used the same
  toolchain, one isolated benchmark process per command, `-benchtime=1x
  -count=1 -benchmem` (the store write benchmark used `-count=3`; values are
  medians).
- **Profiles captured from the clean before tree:** `-cpuprofile`/
  `-memprofile` for `BenchmarkOpenCommitWrites` (`internal/store`),
  `BenchmarkPublicationRecovery` at 100k + 10 pending, and
  `BenchmarkWorkerInputTransfer` at 64 MiB in 4 × 16 MiB shipments.
- **Caveats:** one-shot `-benchtime=1x` samples are not a statistical
  distribution; run-to-run noise is visible in the fixed 32-repo/one-repo
  ordering and in CPU/system counters. Values include the benchmark
  receiver/decoder for worker transfer and the generated fixture only in
  `setup_ms` (excluded from `op_ms`). Other unrelated work was still landing in
  the working tree during capture.

### Before/after: open-commit writes and commit-id lookup

Fixture: 32 (or 1) repositories, one open commit in the last repository, 256
sequential `OverwriteFile` calls per operation (128-byte payload). `B/op` and
`allocs/op` are per 256-write wave. Command:

```sh
go test ./internal/store -run '^$' -bench '^BenchmarkOpenCommitWrites$' \
  -benchtime=1x -count=3 -benchmem
```

| Fixture | side | op_ms (median) | B/op | allocs/op |
|---|---|---:|---:|---:|
| `repos=1/files=256` | before | 88.94 | 17,695,384 | 81,482 |
|  | after | 33.54 | 5,630,688 | 8,773 |
| `repos=32/files=256` | before | 113.81 | 21,860,736 | 138,344 |
|  | after | 31.57 | 5,635,544 | 8,774 |

The before CPU profile was ~50% `Syscall6`, ~18% JSON decode, ~9% JSON
encode; the allocation profile attributed ~7.3 MB to `os.readFileContents`,
~8.7 MB to `decodeState.literalStore`, ~7.2 MB to `reflect.growslice`, and
~6.8 MB to `json.Marshal` in the process profile. The optimization caches
decoded open commit records (validated by file size, mtime, and `os.SameFile`)
and commit-id → repo mappings; each mutation still writes the authoritative
record atomically through tmp+rename, and external file edits invalidate the
cache.

End-to-end `BenchmarkConcurrentPublication` smoke (32 publishers, 64-file
large producer):

| side | op_ms | large_write_ms | small_latency p50 / p95 ms | heap MB | op_alloc MB | B/op | allocs/op | read_syscall B |
|---|---:|---:|---|---:|---:|---:|---:|---:|
| before | 53.33 | 49.22 | 28.41 / 41.94 | 4.145 | 12.51 | 13,114,872 | 113,410 | 959,463 |
| after | 46.26 | 41.52 | 25.78 / 36.98 | 1.632 | 9.162 | 9,607,776 | 71,385 | 590,012 |

Both sides verified 32/32 commits, deliveries, and jobs,
`small_blocked_behind_large=0`, and `small_done_before_large_end=31`.

**Remaining:** per-write commit record growth is still O(N²) bytes for a commit
with N single-op writes because the transparent JSON commit record remains the
authoritative format. Further reduction needs a batch/journal format change or
callers publishing by reference through existing batch APIs; no format change
was made in this pass.

### Before/after: publication delivery recovery with missing index

Fixture: N delivered delivery records + 10 pending records written directly so
`.index/unresolved.json` is absent and rebuilt from authoritative records. Both
sides resolved all 10 pending deliveries to `delivered`. Command:

```sh
SANDMAN_BENCH_MODE=smoke SANDMAN_BENCH_DELIVERIES=N \
SANDMAN_BENCH_PENDING_DELIVERIES=10 \
  go test . -run '^$' -bench '^BenchmarkPublicationRecovery$' \
  -benchtime=1x -count=1 -benchmem
```

| Completed + pending | side | op/wall ms | setup ms | heap MB | op_alloc MB | peak RSS MB | B/op | allocs/op | CPU ms (user / sys; %) | read_syscall B |
|---:|---|---:|---:|---:|---:|---:|---:|---:|---|---:|
| 100,000 + 10 | before | 220.5 | 896.6 | 18.47 | 176.8 | 58.53 | 185,394,088 | 2,004,434 | 2,227 (1,363 / 864.1; 1,010%) | 25,533,922 |
|  | after | 148.3 | 816.1 | 6.212 | 104.4 | 39.40 | 109,435,376 | 1,805,062 | 1,807 (1,064 / 743.0; 1,218%) | 25,533,920 |
| 500,000 + 10 | before | 1,225.0 | 4,688 | 143.2 | 874.7 | 212.7 | 917,198,200 | 10,004,467 | 11,676 (7,375 / 4,301; 952.9%) | 127,533,923 |
|  | after | 673.0 | 4,489 | 6.072 | 519.8 | 42.07 | 545,080,240 | 9,007,656 | 9,563 (5,431 / 4,132; 1,421%) | 127,533,923 |

The before 100k CPU profile was dominated by `Syscall6` (69.3% flat), with
`os.readFileContents`, `os.readdir`, and `os.newFile` prominent in the
allocation profile. The change streams directory entries in bounded batches
through the existing bounded worker pool and reuses a per-worker record read
buffer; record filtering and index write format are unchanged. Read syscall
volume is unchanged, confirming all authoritative records are still read once.

**Remaining:** a missing/corrupt index still requires reading every
authoritative record (inherent without trusting derived state); streaming now
bounds directory-listing memory, and per-record JSON decode/string allocation
remains the leading CPU allocator. Full 1M ext4 re-measurement was not run
because the repository filesystem remained near full.

### Before/after: legacy inline worker input transfer

Fixture: production `execOnHost` over loopback HTTP with inline `shipFile.Data`
JSON; 64 MiB total in 4 × 16 MiB shipments, 4 files per shipment. Values are
one-shot per command:

```sh
SANDMAN_BENCH_MODE=smoke \
SANDMAN_BENCH_WORKER_TRANSFER_BYTES=$((64<<20)) \
SANDMAN_BENCH_WORKER_TRANSFER_CHUNK_BYTES=$((16<<20)) \
SANDMAN_BENCH_WORKER_TRANSFER_FILES=4 \
  go test . -run '^$' -bench '^BenchmarkWorkerInputTransfer$' \
  -benchtime=1x -count=1 -benchmem
```

| side | op/wall ms | throughput MiB/s | shipment p50 / p95 / max ms | heap MB | op_alloc MB | peak RSS MB | B/op | allocs/op | CPU ms (user / sys; %) | read / write syscall B |
|---|---:|---:|---|---:|---:|---:|---:|---:|---|---|
| before | 694.3 | 92.17 | 168.1 / 175.6 / 192.3 | 125.0 | 619.5 | 234.4 | 649,570,592 | 1,508 | 775.8 (642.5 / 133.3; 111.7%) | 89,483,677 / 89,482,312 |
| after | 628.3 | 101.9 | 146.8 / 155.3 / 179.6 | 81.30 | 320.8 | 155.8 | 336,410,152 | 4,604 | 790.1 (662.8 / 125.8; 127.3%) | 89,505,496 / 89,504,132 |

The before a 644 MB process allocation profile attributed 256 MB to
`Decoder.refill`, 149 MB to `bytes.growSlice`, 85 MB to `json.Marshal` (plus
encode state), and 64 MB to base64 `slices.Grow`. Large inline requests now
stream JSON/base64 into an `io.Pipe` body (`writeExecRequestJSON`) with bounded
buffers; small requests keep one-shot `json.Marshal`, and a byte-equivalence
test pins the streamed JSON to `encoding/json` output for representative
request shapes. Wire bytes are unchanged (~89.5 MB of base64 JSON per 64 MiB
payload) and all file counts/bytes/digests verified. The after op allocation
count rose (4,604 vs 1,508 allocs/op) because the streaming path allocates
small metadata/field chunks and pipe/buffer objects instead of a few huge
buffers, while total allocated bytes fell 48%, heap 35%, and peak RSS 33%.

**Remaining:** receiver-side `encoding/json` base64 decoding still dominates
wall time and decoded-payload memory; eliminating it requires a receiver
streaming decoder or the existing `streamInputs` parts path for capable
workers. Staged-upload/cache 64 KiB buffers remain per-call and pooling is a
smaller follow-up.

### Verification recorded for this pass

- `go test ./internal/store ./internal/publication -count=1`
- `go test -race ./internal/store ./internal/publication -count=1`
- `go test . -count=1` (full root package suite passed)
- `go test . -run 'Test(WriteExecRequestJSONMatchesMarshal|NewExecRequestBody|ExecOnHostLarge|WorkerCache|Compatibility|PersistenceAuthoritativeWriteGuard)' -count=1`
- `go test -race . -run 'Test(WriteExecRequestJSONMatchesMarshal|NewExecRequestBody|ExecOnHostLarge|Compatibility|PersistenceAuthoritativeWriteGuard)' -count=1`
- Focused root tests include `TestWriteExecRequestJSONMatchesMarshal`,
  `TestNewExecRequestBodyStreamsAndVerifiesLargePayload`,
  `TestNewExecRequestBodyFinishUnblocksAbortedStream`,
  `TestExecOnHostLargeInlinePayloadDelivers`,
  `TestExecOnHostLargeInvalidRequestReportsEncoderError`, worker/token and
  compatibility tests, and `TestPersistenceAuthoritativeWriteGuard`.
- `go vet ./...` clean. `golangci-lint run --timeout=5m .` and
  `golangci-lint run --timeout=5m ./internal/store ./internal/publication`:
  0 issues (whole-repo lint reported only concurrent issues in unrelated files
  `internal/cli/host_drain.go` / `internal/cli/backup_schedule.go`).
- New regressions: `internal/store/commit_cache_test.go`,
  `internal/publication/index_stream_test.go`,
  `worker_exec_json_test.go`; benchmark entry point
  `BenchmarkOpenCommitWrites` in `internal/store/write_bench_test.go`.

## Operations baselines (2026-12-21)

Bounded smoke and full-size measurements for
`BenchmarkOperationsMatrix` (provenance indexes, deep check, connectors, events,
dataset explorer, usage queries).

- **Date:** 2026-12-21.
- **Repository:** working tree at base HEAD `b5ebb5a` plus uncommitted
  benchmark/budget/documentation changes.
- **Host/toolchain:** Linux x86_64; AMD Ryzen Threadripper PRO 5955WX (32
  logical CPUs); 436 GiB RAM; Go `go1.26.5` (`GOTOOLCHAIN=go1.26.5`).
- **Filesystem:** `/tmp` tmpfs (219 GiB). The repository ext4 filesystem was
  100% full (~3.5 GiB free) during capture, so all fixtures (including the
  full qualification sizes) ran on tmpfs; this is a material caveat and not a
  clean-runner release baseline.
- **Method:** one Go benchmark process per mode, `-benchtime=1x -count=1`;
  single-sample values. Fixtures are deterministic and bounded. Commands:

```sh
export PATH="$HOME/.local/bin:$PATH"
export GOTOOLCHAIN=go1.26.5

SANDMAN_BENCH_MODE=smoke \
SANDMAN_BENCH_METRICS_FILE=testdata/benchmarks/operations-smoke-b5ebb5a.jsonl \
  go test . -run '^$' -bench '^BenchmarkOperationsMatrix$' \
  -benchtime=1x -count=1 -timeout 3m

SANDMAN_BENCH_MODE=full \
SANDMAN_BENCH_METRICS_FILE=testdata/benchmarks/operations-full-b5ebb5a.jsonl \
  go test . -run '^$' -bench '^BenchmarkOperationsMatrix$' \
  -benchtime=1x -count=1 -timeout 8m
```

### Raw artifacts (operations)

| File | Records | Contents |
|---|---:|---|
| `testdata/benchmarks/operations-smoke-b5ebb5a.jsonl` | 6 | Smoke sizes: 200 revisions, 100 deep-check jobs, 25 connectors, 500 events, 100 dataset files, 200 usage jobs |
| `testdata/benchmarks/operations-full-b5ebb5a.jsonl` | 6 | Full sizes: 10k revisions, 2k deep-check jobs, 500 connectors, 10k events, 1k dataset files, 5k usage jobs |

### Measured vs estimated

Both smoke and full qualification target sizes were measured; no full-size
timing is extrapolated. The only estimated field is `cost_usd`, derived from measured
wall time and the documented reference rate `SANDMAN_BENCH_COST_PER_HOUR=0.50`
(not a provider quote). Measured summary (detailed per-sub-benchmark tables and
caveats are in [`benchmarks.md`](benchmarks.md#operations-benchmarks)):

| Sub-benchmark | Mode | Fixture | Measured `op_ms` | Measured latency p95 ms | Measured `peak_rss_mb` | Measured `op_alloc_mb` | Estimated `cost_usd` |
|---|---|---|---:|---:|---:|---:|---:|
| `provenance_indexes` | smoke | 200 revisions, 10 requests | 1.501 | 0.354 | 42.19 | 0.177 | 0.0000002 |
| `provenance_indexes` | full | 10,000 revisions, 20 requests | 1.470 | 0.151 | 133.59 | 0.340 | 0.0000002 |
| `deep_check` | smoke | 100 jobs, 3 requests | 30.824 | 10.227 | 43.27 | 8.088 | 0.0000043 |
| `deep_check` | full | 2,000 jobs, 3 requests | 1,711.962 | 571.091 | 149.79 | 983.859 | 0.0002378 |
| `connectors` | smoke | 25 connectors, 12 requests | 8.908 | 2.901 | 43.33 | 1.568 | 0.0000012 |
| `connectors` | full | 500 connectors, 20 requests | 115.568 | 25.409 | 144.31 | 24.153 | 0.0000161 |
| `events` | smoke | 500 events, 20 requests | 13.181 | 2.806 | 46.98 | 7.128 | 0.0000018 |
| `events` | full | 10,000 events, 20 requests | 35.345 | 6.735 | 183.77 | 50.718 | 0.0000049 |
| `dataset_explorer` | smoke | 100 files, 21 requests | 32.369 | 11.020 | 46.27 | 6.104 | 0.0000045 |
| `dataset_explorer` | full | 1,000 files, 21 requests | 224.522 | 72.916 | 178.83 | 43.527 | 0.0000312 |
| `usage_queries` | smoke | 200 jobs, 6 requests | 90.953 | 30.601 | 47.59 | 13.852 | 0.0000126 |
| `usage_queries` | full | 5,000 jobs, 6 requests | 913.498 | 305.759 | 178.83 | 173.663 | 0.0001269 |

Budget rules for all six workloads were added to
`scripts/benchmark-budgets/{smoke,full,qualification}.yaml` using these measured
single-sample baselines with smoke soft tolerances (500%), full soft
tolerances (100%; 200% for the sub-millisecond provenance lookup), generous
hard wall/allocation/RSS envelopes, and hard fixture-count/invariant checks.
`scripts/check-benchmark-budgets --validate-config` validates all three
configs; re-baseline on the release runner before tightening.
