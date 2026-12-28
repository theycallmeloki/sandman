# Operational benchmarks

This document is the reproducible benchmark methodology: harnesses, scenario
matrices, commands, structured metrics output, methodology, deterministic
budgets, and artifact schemas. Measured results, hardware/OS/toolchain
provenance, raw JSONL artifacts, and per-scenario caveats are consolidated in
[`benchmark-baselines.md`](benchmark-baselines.md) (initial baselines and
optimization measurements) and [`benchmark-history.md`](benchmark-history.md)
(release-over-release history tooling and checked-in entries). Real
daemon/CLI/operator qualification evidence is in
[`qualification-evidence.md`](qualification-evidence.md); detailed temporary
investigation notes are preserved in the frozen
[engineering archive](../audits/archive/benchmarks/optimization-investigations-2026-12-18.md).

Dated reference measurements kept below for scenario context use the same
sanitized provenance convention: record dates, commits, toolchain, OS/arch,
CPU/logical-CPU/RAM profile, filesystem class, and free-space/inode caveats;
omit hostnames, user names, device paths, and temporary evidence paths.

Benchmarks are Go `Benchmark*` functions in the root `sandman` package, plus
opt-in package-local microbenchmarks (for example `internal/contracts`, see
their sections below). A routine `go test ./...` never runs them: they only
execute when `-bench` is passed. All fixtures are generated deterministically
from integer indices into a temporary directory; no large state is checked in.
Machine-readable regression budgets/qualification checks live in
`scripts/benchmark-budgets/` (see "Regression budgets and release
qualification" below).

## Document roles

| Layer | Location | Contents |
| --- | --- | --- |
| Reproducible methodology | this document, `scripts/benchmarks.sh`, `scripts/benchmark-history.sh`, `scripts/benchmark-budgets/` | Workloads, env knobs, commands, scenario/invariant matrices, structured JSONL schema, deterministic budgets, capture/evaluation process, and hardware-profile examples. |
| Sanitized release evidence | [`benchmark-baselines.md`](benchmark-baselines.md), `testdata/benchmarks/`, [`benchmark-history.md`](benchmark-history.md), `testdata/benchmarks/history/`, [`qualification-evidence.md`](qualification-evidence.md), `testdata/qualification/` | Dated versions/commits, hardware/OS/toolchain profiles, commands, raw artifacts/checksums, results, and limitations. |
| Temporary investigation notes | [`docs/audits/archive/benchmarks/`](../audits/archive/benchmarks/) | Frozen optimization-pass findings, change narratives, tradeoffs, and follow-up notes that are not current methodology or budget rules. |

## Quick start

```sh
# Smoke suite (CI/developer default; bounded fixtures, a few seconds):
scripts/benchmarks.sh

# Focused concurrent-publication run (post-A9 baseline):
scripts/benchmarks.sh --focused

# Full release-review suite (100k jobs/commits/revisions, 1M deliveries/
# retention dirs, 10k backfill items, 10 GiB worker input transfer, 100k
# ingestion files, 100 dashboard clients, backup under write load, and the
# existing full-scale scenarios):
scripts/benchmarks.sh --mode full

# Any single qualification scenario, with structured JSONL metrics capture:
scripts/benchmarks.sh --mode smoke --metrics /tmp/sandman-bench.jsonl \
  --bench '^BenchmarkWorkerInputTransfer$'
scripts/benchmarks.sh --mode full --metrics /tmp/sandman-full.jsonl \
  --bench '^BenchmarkBackfillPlanning$'

# Equivalent direct commands (always pass -benchtime=1x: several benchmarks
# are one-shot/mutating or have large generated fixtures):
export PATH="$HOME/.local/bin:$PATH"
export GOTOOLCHAIN=go1.26.5
SANDMAN_BENCH_MODE=smoke \
  go test . -run '^$' \
  -bench '^Benchmark(ColdDaemonStartup|HistoricalJobLookup|PublicationRecovery|BackfillPlanning|BackfillScaling|RepositoryStartup|TriggerRecovery|BackupWithCAS|BackupUnderLoad|RetentionSweep|ConcurrentPublication|ConcurrentPublicationScale|WorkerInputTransfer|DirectoryIngestion|DashboardQueries)$' \
  -benchtime=1x -count=1

# A single new scenario with explicit size overrides (smoke-scale shown):
SANDMAN_BENCH_MODE=smoke \
SANDMAN_BENCH_JOB_LOOKUP_JOBS=100000 \
SANDMAN_BENCH_JOB_LOOKUP_SAMPLES=500 \
  go test . -run '^$' -bench '^BenchmarkHistoricalJobLookup$' \
  -benchtime=1x -count=1

SANDMAN_BENCH_MODE=smoke \
  go test . -run '^$' -bench '^BenchmarkConcurrentPublication$' \
  -benchtime=1x -count=1

# Backfill record metadata scaling (default 100/1k/10k; full mode adds 100k):
go test . -run '^$' -bench '^BenchmarkBackfillScaling$' \
  -benchtime=1x -count=3
SANDMAN_BENCH_MODE=full \
  go test . -run '^$' -bench '^BenchmarkBackfillScaling$' \
  -benchtime=1x -count=1

# Or select sizes/sample sizes explicitly:
SANDMAN_BENCH_BACKFILL_SIZES=100,1000,10000,100000 \
SANDMAN_BENCH_BACKFILL_LIFECYCLE_OPS=3 \
  go test . -run '^$' -bench '^BenchmarkBackfillScaling$' \
  -benchtime=1x -count=3
```

`scripts/benchmarks.sh` defaults `GOTOOLCHAIN` to `go1.26.5` when unset and
prepends `$HOME/.local/bin` to `PATH` when present. In full mode it creates a
temporary fixture root on the repository's filesystem (via
`SANDMAN_BENCH_TMPDIR`) and removes it on exit, because the 1M-job retention
fixture needs roughly 3M inodes and `/tmp` is commonly a small-inode tmpfs.
`--metrics FILE` (or `SANDMAN_BENCH_METRICS_FILE`) truncates `FILE` before the
run and appends one JSON object per reported benchmark/sub-benchmark; see
"Structured metrics output" below.

## Modes, knobs, and env vars

`SANDMAN_BENCH_MODE=smoke|full` (default `smoke`). Individual fixture sizes can
be overridden by environment variables; this is useful for release review at an
intermediate scale.

| Env var | Smoke | Full | Meaning |
|---|---:|---:|---|
| `SANDMAN_BENCH_MODE` | `smoke` | `full` | Default fixture scale |
| `SANDMAN_BENCH_COLD_JOBS` | 2,000 | 100,000 | Completed job dirs for cold startup |
| `SANDMAN_BENCH_DELIVERIES` | 5,000 | 1,000,000 | Completed delivery records |
| `SANDMAN_BENCH_PENDING_DELIVERIES` | 10 | 10 | Pending deliveries resolved at startup |
| `SANDMAN_BENCH_REPOS` | 100 | 100 | Repositories with history |
| `SANDMAN_BENCH_COMMITS_PER_REPO` | 20 | 1,000 | Commits per repository (100k full total) |
| `SANDMAN_BENCH_TRIGGER_SPREAD` | `unresolved` | `unresolved` | Distinct trigger pipelines (1 models one pipeline's pending burst; default spreads one delivery per pipeline) |
| `SANDMAN_BENCH_BACKUP_OBJECTS` | 500 | 20,000 | CAS objects |
| `SANDMAN_BENCH_BACKUP_OBJECT_SIZE` | 1,024 B | 1,024 B | CAS object payload bytes |
| `SANDMAN_BENCH_BACKUP_REPOS` | 4 | 20 | Repositories included in backup |
| `SANDMAN_BENCH_BACKUP_COMMITS_PER_REPO` | 2 | 25 | Commits per repository in backup |
| `SANDMAN_BENCH_RETENTION_JOBS` | 1,000 | 1,000,000 | Terminal job directories |
| `SANDMAN_BENCH_PUB_LARGE_FILES` | 64 | 512 | Files written by the large-directory publisher |
| `SANDMAN_BENCH_PUB_FILE_BYTES` | 128 | 256 | Payload bytes per file |
| `SANDMAN_BENCH_TMPDIR` | unset | repo-filesystem temp root via script | Parent dir for generated fixtures |
| `SANDMAN_BENCH_COST_PER_HOUR` | 0.50 | 0.50 | Reference USD/hour used for the estimated `cost_usd` metric (not a provider quote) |
| `SANDMAN_BENCH_BACKFILL_SIZES` | unset (100,1000,10000) | unset (100,1000,10000,100000) | Comma-separated item counts for `BenchmarkBackfillScaling`; overrides mode defaults |
| `SANDMAN_BENCH_BACKFILL_LIFECYCLE_OPS` | unset (see lifecycle note) | unset | Bounded number of sequential single-item updates in `lifecycle_updates_sample` |

Trigger recovery scaling sub-benchmarks in smoke mode are `unresolved_0`,
`unresolved_10`, and `unresolved_100`; full mode adds `unresolved_1000` and
`unresolved_10000`.

## What each benchmark generates and measures

| Benchmark | Generated fixture (setup excluded from `op_ms`) | Measured operation |
|---|---|---|
| `BenchmarkColdDaemonStartup` | 100k terminal job directories with `job.json` (full; 2k smoke), including output commit ids | Control-plane startup hooks in production order: `markStaleJobsFailed`, `reconcileTransactions`, `rebuildPipelineSubscriberIndex`, `reconcileOrphanCommits`, `reconcileOperationJournal`, `reconcileTriggerDeliveries`, `reconcileCommitDeliveries` |
| `BenchmarkPublicationRecovery` | 1M delivered delivery records + 10 pending records backed by a finished 10-commit branch (full; 5k smoke) | `reconcileCommitDeliveries`; verifies the 10 pending records become `delivered` |
| `BenchmarkRepositoryStartup` | 100 repositories × 1,000 finished commits (full; 2k total smoke), one branch each | `reconcileOrphanCommits` (the startup scan over every repo's commits/refs); verifies no orphan report |
| `BenchmarkTriggerRecovery/...` | 0/10/100/1k/10k pending trigger delivery files, spread across distinct pipelines by default | `reconcileTriggerDeliveries`; verifies all pending records remain unresolved (fixture has no ledger credit) |
| `BenchmarkBackupWithCAS` | 20,000 CAS objects (1 KiB each) + 20 repos × 25 commits (full; 500 objects / 8 commits smoke) | `backupH` streaming tar+gzip+SHA-256 manifest to a discarding writer |
| `BenchmarkRetentionSweep` | 1M terminal job dirs, each with an old `job.json` and one disposable `in/` scratch dir (full; 1k smoke) | One `pruneJobScratch(24h, false)` deletion sweep (requires `-benchtime=1x`) |
| `BenchmarkConcurrentPublication` | 32 independent repos/open commits and 32 subscriber pipelines; one large-directory producer (64 files smoke / 512 full), 31 single-file metadata producers | One concurrent wave of 32 `publishCommit` calls with the absent context-pack preflight creating one durable job per commit; verifies all 32 commits, deliveries, and jobs |

`fixture_files` / `fixture_mb` report what the generator intended to write
(payload bytes plus generated record payloads, not filesystem block/inode
usage). `setup_ms` is fixture generation time and is excluded from `op_ms`.
`archive_bytes` for backup is measured from the archive stream. `op_alloc_mb`
is the Go heap allocation delta during the measured operation divided by
iterations; `peak_rss_mb` is process `VmHWM` at the end. `cost_usd` is derived
from measured wall time × `SANDMAN_BENCH_COST_PER_HOUR` / 3600. All benchmarks
also report standard Go `ns/op` (`B/op`, `allocs/op` via `b.ReportAllocs`).

## Regression thresholds

Thresholds are optional and configured in a simple file passed with
`--thresholds FILE` (or `SANDMAN_BENCH_THRESHOLDS`). Each non-comment line is
`BenchmarkName.metric=MAX_VALUE`; the script fails if an observed metric is
greater than the maximum. Keys use the sub-benchmark name for sub-benchmarks.

```ini
# scripts/benchmark-thresholds.example
BenchmarkColdDaemonStartup.op_ms=250
BenchmarkPublicationRecovery.op_ms=1000
BenchmarkConcurrentPublication.small_write_after_large_end=0
BenchmarkConcurrentPublication.correct_commits=32
```

```sh
scripts/benchmarks.sh --mode smoke --thresholds scripts/benchmark-thresholds.example
scripts/benchmarks.sh --focused --thresholds /path/to/ci-thresholds.env
```

Configured keys that do not appear in the run only warn by default (useful
when a focused run uses a subset file). Pass `--strict-thresholds` to turn
missing keys / zero matched thresholds into failures. Threshold values should
be set generously above the recorded baseline for the runner's hardware; see
the measured baseline below.

## Reference baseline snapshot (measured 2026-12-15)

Reference capture environment (hardware example spec; hostname and device paths
are intentionally omitted):

- Linux x86_64; AMD Ryzen Threadripper PRO 5955WX 16-Cores (32 logical CPUs);
  436 GiB RAM.
- Go `go1.26.5 linux/amd64` (`GOTOOLCHAIN=go1.26.5`).
- Repository HEAD `ef6158b` (A9 locking landed earlier in `c839d06`).
- Full fixtures used a temporary root on the repository ext4 filesystem
  (53 GiB free, ~30M free inodes); smoke fixtures used `/tmp` (tmpfs).
  Single-run `-benchtime=1x`; numbers are one sample, not a statistical
  distribution.

### Full mode (release-review target sizes)

| Benchmark | Scenario | op_ms | setup_ms | op_alloc_mb | fixture | peak_rss_mb | cost_usd | Notes |
|---|---|---:|---:|---:|---|---:|---:|---|
| `BenchmarkColdDaemonStartup` | 100,000 completed jobs | 4,082 | 4,677 | 675.5 | 100,000 files / 16.50 MB payload | 178.6 | 0.000567 | `markStaleJobsFailed` + startup hooks; 709 MB total B/op |
| `BenchmarkPublicationRecovery` | 1,000,000 delivered + 10 pending deliveries | 80,190 | 36,907 | 2,556 | 1,000,020 files / 243.2 MB | 941.6 | 0.011140 | 10/10 pending resolved to delivered; 2.68 GB total B/op |
| `BenchmarkRepositoryStartup` | 100 repos × 1,000 commits (100,000) | 1,474 | 2,718 | 190.3 | 100,100 files / 15.54 MB | 938.1* | 0.000205 | Orphan scan; no orphan report |
| `BenchmarkTriggerRecovery/unresolved_10000` | 10,000 unresolved deliveries | 67,982 | 330 | 20,185 | 10,000 files / 2.05 MB | 938.1* | 0.009442 | 10,000 remain unresolved (fixture has no ledger credit); superlinear, see scaling table |
| `BenchmarkBackupWithCAS` | 20,000 CAS objects + 500 commits, 20 repos | 551.8 | 2,447 | 74.73 | 22,000 files / 20.51 MB payload | 938.1* | 0.000077 | Streamed archive = 2,110,203 B (2.012 MB) |
| `BenchmarkRetentionSweep` | 1,000,000 terminal job dirs | not completed† | — | — | ~1M job dirs + `in/` (~3M inodes) | — | — | Full run stopped on host/time budget; see scale/host note below |
| `BenchmarkConcurrentPublication` | 32 publications, 512-file large producer | 596.9 | 14.96 | 79.33 | 96 files / 0.133 MB | 20.01 | 0.000083 | 53.61 ops/s; 32/32 commits/deliveries/jobs; small p50 88.12 ms, p95 104.8 ms, max 106.8 ms; large 596.8 ms; 31/31 small done before large end |

\* `peak_rss_mb` is the process `VmHWM` high-water mark at the end of that benchmark; because Go runs the selected benchmarks in one process, later benchmarks can inherit an earlier benchmark's peak. Use `op_alloc_mb` for per-benchmark allocation cost, or run a single benchmark in isolation for its own RSS peak.

† **Full retention host limitation:** the first full attempt used `/tmp`
(tmpfs, 1,048,576 inodes) and failed at fixture item 261,952 with `no space
left on device (ENOSPC)` because 1M terminal job directories need ~3M inodes.
The second attempt on the repository ext4 filesystem (~53 GiB free, ~30M free
inodes) ran ~9 minutes without completing the 1M-dir
fixture/prune and was cancelled under the run time budget; cleanup of the
partially generated temporary tree (~5.0 GB) took 56 s. Smoke retention
(1,000 dirs) measured `op_ms` 66.86–88.06 ms, `setup_ms` 10.6–13.5 ms,
`op_alloc_mb` 4.69 MB, `fixture_mb` 0.102, `cost_usd` ~0.000009–0.000012.
The operation is linear in terminal directories, so a linear extrapolation
from smoke is ~67–88 s of prune time plus multi-minute fixture generation and
cleanup on ext4; this is an estimate, not a measured full baseline. Run
`scripts/benchmarks.sh --mode full --bench '^BenchmarkRetentionSweep$'` on a
host with enough inode/space/time budget for the measured release baseline.

### Smoke mode (CI sizes)

| Benchmark | Scenario | op_ms | setup_ms | op_alloc_mb | fixture | peak_rss_mb | cost_usd | Notes |
|---|---|---:|---:|---:|---|---:|---:|---|
| `BenchmarkColdDaemonStartup` | 2,000 completed jobs | 78.67 | 19.19 | 13.17 | 2,000 files / 0.33 MB | 21.36 | 0.000011 | `B/op` 13,813,256; 118,198 allocs/op |
| `BenchmarkPublicationRecovery` | 5,000 delivered + 10 pending | 242.2 | 54.49 | 12.02 | 5,020 files / 1.22 MB | 21.34 | 0.000034 | 10/10 pending resolved |
| `BenchmarkRepositoryStartup` | 100 repos × 20 commits (2,000) | 24.84 | 17.45 | 3.72 | 2,100 files / 0.31 MB | 22.70 | 0.000004 | Orphan scan; no orphan report |
| `BenchmarkTriggerRecovery/unresolved_0` | 0 unresolved | 0.013 | 0.011 | 0.021 | 0 files | 20.07 | ~0 | — |
| `BenchmarkTriggerRecovery/unresolved_10` | 10 unresolved | 0.610 | 0.260 | 0.101 | 10 files / 0.002 MB | 20.07 | ~0 | 10 remain pending |
| `BenchmarkTriggerRecovery/unresolved_100` | 100 unresolved | 10.45 | 0.894 | 2.38 | 100 files / 0.020 MB | 20.34* | 0.000002 | 100 remain pending |
| `BenchmarkBackupWithCAS` | 500 CAS objects + 8 commits | 20.40 | 30.70 | 2.75 | 532 files / 0.504 MB | 20.97 | 0.000003 | Archive 55,542 B |
| `BenchmarkRetentionSweep` | 1,000 terminal job dirs | 66.86 | 10.60 | 4.69 | 2,000 files / 0.102 MB | 20.70 | 0.000009 | 1,000 pruned |
| `BenchmarkConcurrentPublication` | 32 publications, 64-file large producer | 42.85 | 5.28 | 6.04 | 96 files / 0.012 MB | 18.44 | 0.000006 | 746.8 ops/s; small p50 18.53 ms, p95 25.06 ms, max 26.21 ms; large 42.82 ms; 31/31 small done before large end |

\* Peak RSS can carry over from an earlier benchmark in the same process;
see the full-table note.

### Trigger recovery scaling (full mode, distinct pipelines)

| Unresolved deliveries | op_ms | op_alloc_mb | B/op | allocs/op |
|---:|---:|---:|---:|---:|
| 0 | 0.032 | 0.021 | 27,960 | 45 |
| 10 | 0.716 | 0.105 | 115,896 | 1,081 |
| 100 | 14.77 | 2.42 | 2,540,384 | 27,872 |
| 1,000 | 720.8 | 177.4 | 186,035,696 | 2,081,536 |
| 10,000 | 67,982 | 20,185 | 21,165,638,352 | 200,903,690 |

These full-mode runs spread one pending delivery per pipeline
(`SANDMAN_BENCH_TRIGGER_SPREAD` defaults to the record count). The observed
growth from 1,000 → 10,000 records is ~94× time and ~114× allocation for a 10×
record increase, confirming the per-record rescan of the trigger pending
directory described under Risks.

## Reference concurrent publication snapshot (post-A9)

The reference snapshot below is **post-A9**: commit `c839d06`
("fix(publication): scope locks by commit and branch") was already in this
checkout. No claim is made that the numbers below predate that change.

Large-directory producer = 512 files × 256 B; 31 small metadata producers =
one file each; all 32 publish in one concurrent wave. Each publisher has its
own repository/branch and subscriber pipeline.

| Metric | Full (512 files) | Smoke (64 files) |
|---|---:|---:|
| Wall / op_ms | 596.9 | 42.85 |
| Throughput (publications/s) | 53.61 | 746.8 |
| Large producer latency / Write ms | 596.8 / 545.6 | 42.82 / 39.56 |
| Small producer latency p50 / p95 / max ms | 88.12 / 104.8 / 106.8 | 18.53 / 25.06 / 26.21 |
| Pre-Write delay p50 / max ms (all) | 43.38 / 44.35 | 1.53 / 2.59 |
| Small publications done before large end | 31 / 31 | 31 / 31 |
| Small write callbacks started after large end (`small_blocked_behind_large`) | 0 | 0 |
| Average concurrency / parallel utilization | 5.59 / 0.175 | 14.19 / 0.443 |
| Commits / deliveries / jobs verified | 32 / 32 / 32 | 32 / 32 / 32 |
| `op_alloc_mb` / `peak_rss_mb` | 79.33 / 20.01 | 6.04 / 18.44 |
| `cost_usd` (0.50 USD/hr reference) | 0.000083 | 0.000006 |

The slower full-mode absolute latencies are on the ext4 repository
filesystem (journal + store writes), while the smoke values are on `/tmp`
tmpfs; the blocking result (`small_write_after_large_end=0`, 31/31 before the
large end) is identical in both.

Interpretation:

- Small publications are **not blocked behind the large one**: 31/31 small
  publications completed before the large publication finished, and
  `small_write_after_large_end=0` (none had to wait for the large Write
  callback/branch lock to release). `small_blocked_behind_large=0`.
- All 32 commits are present and finished at their branch heads, all 32
  delivery records are `delivered`, and exactly 32 durable downstream jobs
  exist (one per publisher, matching the delivery's subscriber ledger job id);
  no duplicates or losses.
- Shared contention does exist at the store write mutex: each small
  publication's Write phase shares the store mutex with the large producer's
  512 successive `OverwriteFile` calls, so full-mode small latency (p50 88.12
  ms, p95 104.8 ms, max 106.8 ms) is higher than its pre-Write delay (p50
  43.38 ms, max 44.35 ms; that delay also includes the per-publication
  operation-journal write and lock acquisition). That is store-level
  serialization of individual file writes plus journal/store I/O, not the
  publication branch lock serializing whole publications. Smoke mode shows
  the same shape on tmpfs (small p50 18.53 ms vs pre-Write p50 1.53 ms).
- **Historical pre-A9 comparison context (not measured here):** before A9,
  already-open-commit publications shared one daemon-wide publication mutex;
  the regression test in `publication_lock_test.go` and the code comment in
  `publication.go` record that a large/slow Write callback could serialize all
  independent repositories behind it. Under that historical design we would
  expect the 31 small publications to start their Write callbacks only after
  the large one released (i.e. `small_write_after_large_end` near 31). Those
  pre-A9 numbers are not reproduced because the change is already landed;
  they are descriptive comparison context only.

## Backfill record metadata scaling

The initial baseline measured the legacy single-record metadata layout
(`backfills/<id>.json` containing every item, full load/rewrite per transition).
The chunked layout replaced it with a compact manifest, immutable plan chunks,
and bounded mutable progress chunks (`internal/backfill/store.go`). This
harness exercises the chunked production paths — manifest load,
single-item chunk lookup, O(1) manifest state reads, active-only
`reconcileBackfillItems`, and bounded `applyBackfillItemOutcomes`
(single-item progress chunk + manifest commit) — and records the historical
pre-change baseline, post-change baseline, before/after comparison, and
proposed budgets below.

Run it directly (Go benchmarks still only run with `-bench`; always pass
`-benchtime=1x`):

```sh
export PATH="$HOME/.local/bin:$PATH"
export GOTOOLCHAIN=go1.26.5

# Default sizes 100, 1,000, 10,000; three samples each:
go test . -run '^$' -bench '^BenchmarkBackfillScaling$' \
  -benchtime=1x -count=3

# Opt-in 100,000-item case (or SANDMAN_BENCH_BACKFILL_SIZES=...,100000):
SANDMAN_BENCH_MODE=full \
  go test . -run '^$' -bench '^BenchmarkBackfillScaling$' \
  -benchtime=1x -count=1

# Existing script wrapper; full mode places the fixture on the repository
# filesystem instead of /tmp:
scripts/benchmarks.sh --mode full --bench '^BenchmarkBackfillScaling$'
```

`SANDMAN_BENCH_BACKFILL_SIZES` overrides the size list and
`SANDMAN_BENCH_BACKFILL_LIFECYCLE_OPS` overrides the bounded lifecycle update
sample. Fixtures use `SANDMAN_BENCH_TMPDIR` when set, otherwise `b.TempDir()`
(`/tmp`).

### Fixture and operations

The post-change fixture is one deterministic schema-version-2 durable backfill
record stored in the chunked layout: one frozen pipeline snapshot in
`plan/meta.json` (referenced by 256-item plan chunks), one `src/master`
historical input binding per item, item 0 `running` with a durable
`jobs/<id>/job.json`, and the remaining items `pending`. It is written once
with `saveBackfill` (chunk size 256) before timing; fixture setup time is
reported as `setup_ms` and excluded from `op_ms`. Total layout bytes are
measured by walking `backfills/` (manifest + plan meta/chunks + progress
chunks): 0.050 MB (100 items / 4 files), 0.481 MB (1,000 / 7 files), 4.791 MB
(10,000 / 43 files), and 47.89 MB (100,000 / 394 files) — about 502–524 bytes
per item, with a ~1.15 KB manifest independent of item count. The historical
pre-change single-record fixture was 0.191 MB / 1.89 MB / 18.88 MB / 188.8 MB
(about 1,980 bytes per item).

`op_ms` is wall time per operation, `op_alloc_mb` is the harness's Go
`TotalAlloc` allocation delta per operation (cumulative allocation including
garbage, not live heap), and standard Go `B/op`/`allocs/op` are also emitted.
`peak_rss_mb` is the process-wide `VmHWM` high-water mark and can carry over
between sub-benchmarks.

| Sub-benchmark | Production work measured | Logical item visits | Per-operation complexity |
|---|---|---|---|
| `load_manifest` | `loadBackfillManifestLocked`: stat/read/decode compact manifest + plan metadata (including legacy/kind check) | 1 fixed operation | O(manifest + frozen snapshots), independent of N |
| `item_lookup` | `Store.LoadItem`: decode one plan chunk + one progress chunk and merge active/skip overlays | 2 × min(N, 256) bounded chunk entries | O(chunk size = 256), independent of N above one chunk |
| `state_scan` | Manifest state predicates: `ActiveCount`, `PendingCount`, `HasFailure`, `NextPendingIndex` | 1 fixed layout read | O(1) CPU, no item loop |
| `reconcile_pass` | `reconcileBackfillItems`: manifest+meta load, one active item plan-chunk lookup, one durable job lookup; no terminal outcome, so no rewrite | min(N, 256) + active lookup | O(active + chunk), independent of N |
| `update_item_write` | `applyBackfillItemOutcomes`: load target item, write one bounded progress chunk (≤256 entries), atomically rewrite compact manifest; terminal evidence written before manifest commit | 2 × min(N, 256) + 1 | O(chunk size + manifest), bounded and independent of N above one chunk |
| `lifecycle_updates_sample` | Sequential bounded single-item progress updates; 100 items runs all 100 updates, larger sizes run a bounded sample (10 at 1k/10k, 3 at 100k) | M × (2 × min(N, 256) + 1) | Full lifecycle M=N is O(N × chunk size), linear in N |

The `item_visits` metric is derived from these production loops, not runtime
instrumentation; it stays bounded by the 256-item chunk for per-item
operations and by the manifest for state reads. `projected_full_ms` /
`projected_full_visits` in the lifecycle output multiply the measured
per-update cost by N; they are extrapolations for sizes above 100 where only a
bounded sample was measured. The historical pre-change operations were
`load_decode` (3N), `state_scan` (3N+2), `reconcile_pass` (4N+1),
`update_item_write` (7N+1), and `lifecycle_updates_sample` (M × (7N+1)).

### Pre-change baseline (measured 2026-12-17)

The historical numbers below measure the legacy single-record layout
(`backfills/<id>.json` containing every item). They are kept for the
before/after comparison; the updated harness no longer emits `load_decode`.

Host and toolchain:

- Linux x86_64; AMD Ryzen Threadripper PRO 5955WX (32 logical CPUs); 436 GiB
  RAM.
- Go `go1.26.5 linux/amd64` (`GOTOOLCHAIN=go1.26.5`), repository base HEAD
  `e5ba3ff`.
- Fixtures and records on `/tmp` (tmpfs, 219 GiB). `-benchtime=1x
  -count=3`; values below are medians of 3 samples (100k: 3 samples; each
  `-count` iteration creates a fresh temporary fixture). One operation per
  iteration; not a throughput distribution.

Per-record operations (median `op_ms` / median `op_alloc_mb`):

| Items | Record MB | `load_decode` ms / alloc MB | `state_scan` ms | `reconcile_pass` ms / alloc MB | `update_item_write` ms / alloc MB |
|---:|---:|---:|---:|---:|---:|
| 100 | 0.191 | 2.47 / 0.487 | 0.0027 | 2.38 / 0.489 | 3.93 / 1.16 |
| 1,000 | 1.89 | 21.98 / 4.85 | 0.023 | 21.12 / 4.85 | 35.45 / 12.86 |
| 10,000 | 18.88 | 166.3 / 52.55 | 0.417 | 166.8 / 52.55 | 297.2 / 124.2 |
| 100,000 | 188.8 | 1,660 / 544.0 | 6.27 | 1,660 / 544.0 | 2,908 / 1,196 |

Standard Go allocation figures at 100k were: `load_decode` 570 MB/op and
4.70M allocs/op; `update_item_write` 1.254 GB/op and 5.00M allocs/op;
`state_scan` 12.5 KB/op and 20 allocs/op (fixed overhead independent of item
count). Per-operation scaling from 100 → 1k → 10k → 100k is roughly 8–10× per
10× item increase for load/decode and update/write time, allocation and record
size: linear in N, with a large constant factor from decoding/normalizing all
items twice and pretty-printing the whole record on every write. Even a
100-only fixture rewrites ~0.19 MB for one item progress; 100k rewrites
~188.8 MB and allocates ~1.2 GB per single-item update.

Lifecycle of sequential single-item updates (measured sample and extrapolation):

| Items | Updates measured | Sample ms / ms per update | Projected full lifecycle | Projected full item visits | Sample alloc MB / per-update MB |
|---:|---:|---:|---:|---:|---:|
| 100 | 100 (full) | 453.6 / 4.54 | 453.6 ms (measured full) | 70,100 | 128.6 / 1.29 |
| 1,000 | 10 (sample) | 308.4 / 30.84 | 30,845 ms (~30.8 s, extrapolated) | 7,001,000 | 116.5 / 11.65 |
| 10,000 | 10 (sample) | 2,932 / 293.2 | 2,932,340 ms (~48.9 min, extrapolated) | 700,010,000 | 1,178 / 117.8 |
| 100,000 | 3 (sample) | 8,593 / 2,864 | 286,429,000 ms (~79.6 h, extrapolated) | 70,000,100,000 | 3,333 / 1,111 |

The 100-item full run is measured end to end. Larger lifecycle rows are
bounded samples and the full column is derived from `ms_per_update × N`; the
near-100× growth in total lifecycle time for each 10× item increase confirms
the quadratic aggregate rewrite cost. The per-update time itself is linear
(4.5 → 30.8 → 293 → 2,864 ms), matching `update_item_write`.

Comparison with the pre-change design expectation:

- Each individual coordinator metadata operation is **O(N)** in record size
  and item count, not sublinear, as expected from a single full JSON record.
  At 100k, one load/decode/scan takes ~1.66 s and ~544 MB allocated; one
  single-item progress write takes ~2.91 s, ~1.2 GB allocated and writes
  ~188.8 MB.
- The **full backfill lifecycle is quadratic**: N item transitions each
  rewrite a full O(N) record. Extrapolated full lifecycle at 10k items is
  ~49 minutes and at 100k items ~80 hours even on tmpfs; cumulative disk
  writes scale as N² (10k × 18.88 MB ≈ 189 GB; 100k × 188.8 MB ≈ 18.0 TiB,
  extrapolated). The measured `update_item_write` is a lower bound on the
  production dispatch path: `runBackfill` re-loads the record multiple times
  per loop (lines 423, 436, 504, 526), `reconcileBackfillItems` loads and
  scans again (lines 603–681), `dispatchBackfillItem` loads under the lock and
  saves pending→dispatching (lines 742, 789), then updates running (line 978),
  and terminal settlement updates again (line 681), so a real active backfill
  performs several full decodes/rewrites per item in addition to the single
  `updateBackfill` proxy measured here.

### Post-change baseline (chunked layout, measured 2026-12-17)

Host and toolchain: same reference capture hardware as the pre-change baseline
above (AMD Ryzen Threadripper PRO 5955WX, 436 GiB RAM; Go `go1.26.5
linux/amd64`); fixtures on `/tmp` (tmpfs). `-benchtime=1x -count=3`; values
below are medians
of 3 samples, each iteration creating a fresh fixture. One operation per
iteration; not a throughput distribution.

Per-record operations (median `op_ms` / median `op_alloc_mb`):

| Items | Layout MB / files | Manifest bytes | `load_manifest` ms / alloc MB | `item_lookup` ms / alloc MB | `state_scan` ms / alloc MB | `reconcile_pass` ms / alloc MB | `update_item_write` ms / alloc MB |
|---:|---:|---:|---:|---:|---:|---:|---:|
| 100 | 0.050 / 4 | 1,147 | 0.142 / 0.022 | 0.836 / 0.161 | 0.0001 / 0.008 | 0.877 / 0.170 | 1.866 / 0.335 |
| 1,000 | 0.481 / 7 | 1,149 | 0.143 / 0.022 | 1.694 / 0.327 | 0.0001 / 0.008 | 1.812 / 0.356 | 3.678 / 0.685 |
| 10,000 | 4.791 / 43 | 1,152 | 0.161 / 0.022 | 0.187 / 0.036 | 0.0001 / 0.008 | 1.903 / 0.356 | 2.335 / 0.392 |
| 100,000 | 47.891 / 394 | 1,155 | 0.132 / 0.022 | 1.033 / 0.256 | 0.0001 / 0.008 | 1.785 / 0.356 | 3.167 / 0.615 |

`item_lookup`/`reconcile_pass` timings are dominated by fixed syscall/page
cache noise at one-shot `b.N=1` (`item_lookup` medians fluctuate between
0.19–1.69 ms across sizes, with no growth trend). `update_item_write` stays
~2–4 ms from 100 to 100,000 items (the 100-item median includes first-touch
overhead), and allocates ≤0.7 MB per update. Manifest bytes stay ~1.15 KB
constant, and layout size grows linearly at ~502–524 bytes/item because the
frozen snapshot is stored once and plan chunks omit per-item snapshot copies.

Lifecycle of sequential single-item updates (measured sample and extrapolation):

| Items | Updates measured | Sample ms / ms per update | Projected full lifecycle | Projected full item visits | Sample alloc MB / per-update MB |
|---:|---:|---:|---:|---:|---:|
| 100 | 100 (full) | 181.1 / 1.81 | 181.1 ms (measured full) | 20,100 | 38.19 / 0.382 |
| 1,000 | 10 (sample) | 32.84 / 3.28 | 3,284 ms (~3.3 s, extrapolated) | 51,300 | 7.20 / 0.720 |
| 10,000 | 10 (sample) | 37.10 / 3.71 | 37,102 ms (~37.1 s, extrapolated) | 513,000 | 7.22 / 0.722 |
| 100,000 | 3 (sample) | 10.90 / 3.63 | 363,212 ms (~6.1 min, extrapolated) | 5,130,000 | 2.09 / 0.697 |

The measured 100-item full lifecycle is ~181 ms (vs 453.6 ms pre-change,
despite measuring full bounded writes rather than a single full-record rewrite
proxy). The projection grows linearly (~10× lifecycle cost for 10× items);
100k projected full lifecycle is ~6.1 minutes vs ~79.6 hours pre-change
(~790×), and cumulative lifecycle disk writes are O(N × chunk size) instead of
O(N²) full-record writes. The projection for 100k uses only the 3 measured
updates per sample as before and is clearly labelled extrapolated.

Before/after comparison:

| Operation | Before (legacy single-record) | After (chunked layout) | Improvement |
|---|---:|---:|---:|
| Record/layout size at 100k items | 188.8 MB | 47.89 MB | ~3.9× smaller |
| Manifest/metadata read at 100k | 1,660 ms (`load_decode` full record) / 544 MB | 0.13 ms (`load_manifest`) / 0.022 MB | ~12,000× time / ~24,000× alloc (not equivalent: legacy read materialized every item; API inspect still does) |
| Single-item update at 100k | 2,908 ms / 1,196 MB | 3.17 ms / 0.615 MB | ~918× time / ~1,940× alloc |
| Reconcile pass at 100k | 1,660 ms / 544 MB | 1.78 ms / 0.356 MB | ~930× time / ~1,530× alloc |
| Projected full lifecycle at 100k | 286,429,000 ms (~79.6 h) | 363,212 ms (~6.1 min) | ~789× |
| Per-item updates vs item count | O(N) each, lifecycle Θ(N²) | bounded by 256-item chunk, lifecycle O(N) | removes quadratic rewrite |

### Caveats and proposed budgets / regression thresholds

- The fixture is one running backfill on tmpfs (`/tmp`) with a single pipeline
  and input binding. Ext4/journaled storage will be slower; every bounded
  update still writes one progress chunk plus the small manifest plus a
  temporary copy before rename. `listBackfills`/multi-record scans, full
  `BackfillRecord` API materialization (inherently O(N) because it returns all
  items), backup/restore, and actual job spawning are not part of this
  benchmark. Legacy single-record files remain full-record O(N) on read until
  migrated.
- `reconcile_pass` has no terminal outcome; settling an active item performs
  one bounded progress-chunk + manifest commit (captured by
  `update_item_write`). `state_scan` timings are sub-microsecond and noisy;
  its allocation is fixed benchmark/runtime overhead. `-benchtime=1x` samples
  are one-shot (`b.N=1`), so medians over `-count=3` show page-cache/run
  variance; 100k lifecycle has only 3 measured updates. `peak_rss_mb` is
  process-wide and dominated by the 100k fixture/setup.
- **Proposed regression thresholds** (generous over the recorded tmpfs
  baseline; suitable for a release-review threshold file, not tight CI):
  - `items=100000/load_manifest`: `op_ms <= 2` and `op_alloc_mb <= 0.25`;
    `manifest_bytes <= 16384`.
  - `items=100000/state_scan`: `op_ms <= 1` and `op_alloc_mb <= 0.05`.
  - `items=100000/item_lookup`: `op_ms <= 25` and `op_alloc_mb <= 4`.
  - `items=100000/reconcile_pass`: `op_ms <= 25` and `op_alloc_mb <= 8`.
  - `items=100000/update_item_write`: `op_ms <= 25` and `op_alloc_mb <= 8`;
    `items=1000/update_item_write`/`items=100000/update_item_write` ratio
    should stay within ~3× (no O(N) growth); plan chunk files must remain
    byte-identical across progress updates (asserted by tests).
  - `items=100000/lifecycle_updates_sample`: `ms_per_update <= 15`
    (≤25 ms/update budget); `projected_full_ms <= 900000` (15 min) and
    `items=100000/projected_full_ms` / `items=10000/projected_full_ms`
    ratio within ~15× for a 10× item increase.
  - Layout size: `bytes_per_item <= 1024`; `items=100000/record_mb <= 64`
    (measured 47.89 MB).
  - Example threshold-file entries (keys must match sub-benchmark names when
    present; missing keys only warn without `--strict-thresholds`):
    `BenchmarkBackfillScaling/items=100000/load_manifest.op_ms=2`,
    `BenchmarkBackfillScaling/items=100000/update_item_write.op_ms=25`,
    `BenchmarkBackfillScaling/items=100000/lifecycle_updates_sample.projected_full_ms=900000`,
    `BenchmarkBackfillScaling/items=100000/record_mb=64`.

## Placement scoring microbenchmarks

Synthetic fixed-snapshot placement microbenchmarks live in
`placement_benchmark_test.go`. They are not part of the default smoke suite and
are not registered in `scripts/benchmark-budgets/*` (no placement timing budget
is gated, so unrelated CI runs do not depend on noisy microsecond timings).
Each benchmark uses deterministic fixtures (16 hosts, 2 GPUs per host, 8 input
files, 3 duration history samples per host, 6 contiguous v2 capacity-history
samples, and v3 configured zones plus a covered object-store hint) and
exercises the full `EvaluatePlacement` path: host sorting, analysis/freshness,
hard constraints, factor builders, v2 prediction and v3 locality modeling,
cross-candidate normalization, tie-break ranking, and explain projection.
`BenchmarkPlacementRegistrySnapshot` measures the locked registry snapshot copy
and lease aggregation. Fixture shape/candidate invariants are verified before
timing, no timing threshold is asserted in Go, and standard
`ns/op`/`B/op`/`allocs/op` are reported via `b.ReportAllocs`.

Command:

```sh
export PATH="$HOME/.local/bin:$PATH"
export GOTOOLCHAIN=go1.26.5
go test . -run '^$' -bench '^BenchmarkPlacement(EvaluateV[123]|RegistrySnapshot)$' \
  -benchtime=200ms -count=3
```

Recorded evidence (2026-12-23, x86_64 Linux, AMD Ryzen Threadripper PRO
5955WX 32 logical CPUs, Go `go1.26.5 linux/amd64`; medians of 3 samples):

| Benchmark | Median ns/op | B/op | allocs/op | Fixture |
|---|---:|---:|---:|---|
| `BenchmarkPlacementEvaluateV1` | 212,546 | 217,179 | 1,892 | 16 hosts, full v1 decision |
| `BenchmarkPlacementEvaluateV2` | 1,387,218 | 761,169 | 24,908 | 16 hosts, v2 prediction per host |
| `BenchmarkPlacementEvaluateV3` | 433,511 | 324,520 | 4,509 | 16 hosts, modeled locality plan |
| `BenchmarkPlacementRegistrySnapshot` | 10,035 | 7,560 | 52 | 16 hosts + 8 leases |

These are synthetic whole-function measurements on one process, not
fleet-scale latency evidence: registry lock hold time, v2 history scanning
growth with host/dimension/sample counts, and real multi-worker fleet behavior
remain unmeasured. Treat the values as regression context only; registering a
placement timing budget later requires the budget update process above,
including `scripts/benchmark-budgets/*`, `scripts/benchmarkbudgets/budget_test.go`,
and this document.

## Contract evaluation microbenchmarks

Synthetic deterministic dataset-contract evaluator microbenchmarks live in
`internal/contracts/evaluate_bench_test.go`. They are not part of the default
smoke suite and are not registered in `scripts/benchmark-budgets/*` (no
contract-evaluator timing budget is gated, so CI runs do not depend on noisy
microsecond/millisecond timings). `BenchmarkEvaluateContractReport` has four
sub-benchmarks: `csv-conformance` (200 CSV rows with expectations and a unique
key), `csv-compatibility` (200 CSV rows with an explicit compatible contract
baseline), `null-jsonl` (200 JSONL rows with nullable columns), and
`statistical-drift` (80 JSONL rows plus a fixed baseline revision covering
schema and distribution drift). Each sub-benchmark builds a fixed synthetic
request once (file contents via closures, fixed evaluation time/revision) and
measures the full `Evaluate` path: file selection/sorting, parsing, schema
validation, profiling, expectations/compatibility, drift/PSI when configured,
report sorting, and key assembly. Fixture outcome and evaluation-key invariants
are verified before and after timing, no timing threshold is asserted in Go,
and standard `ns/op`/`B/op`/`allocs/op` are reported via `b.ReportAllocs`.

Command:

```sh
export PATH="$HOME/.local/bin:$PATH"
export GOTOOLCHAIN=go1.26.5
go test ./internal/contracts -run '^$' \
  -bench '^BenchmarkEvaluateContractReport$' -benchtime=200ms -count=3
```

Recorded evidence (2026-12-23, x86_64 Linux, AMD Ryzen Threadripper PRO
5955WX 32 logical CPUs, Go `go1.26.5 linux/amd64`; medians of 3 samples):

| Sub-benchmark | Median ns/op | B/op | allocs/op | Fixture |
|---|---:|---:|---:|---|
| `csv-conformance` | 900,084 | 639,818 | 15,856 | 200 CSV rows, pass |
| `csv-compatibility` | 981,855 | 641,407 | 15,869 | 200 CSV rows, compatible baseline |
| `null-jsonl` | 16,015 | 24,096 | 83 | 200 JSONL rows, fail |
| `statistical-drift` | 1,120,763 | 707,960 | 16,402 | 80 JSONL rows + baseline drift, warn |

These are synthetic whole-function measurements for bounded fixtures on one
process, not scale or qualification evidence: larger record counts, other
contract shapes, baseline sizes, and real quality-hook/API paths remain
unmeasured. Treat the values as regression context only; registering a
contract timing budget later requires the budget update process above,
including `scripts/benchmark-budgets/*`, `scripts/benchmarkbudgets/budget_test.go`,
and this document.

## Large-scale qualification scenarios

These scenarios extend the operational harness to large-scale qualification
targets. This section defines the runnable harness and scenarios; it does
**not** establish final baseline budgets. Default `smoke` sizes are bounded
and fast; the full qualification target sizes are selected with
`SANDMAN_BENCH_MODE=full` or per-scenario env knobs. Every benchmark runs only
under `-bench`, and the script always passes `-benchtime=1x`.

### Scenario matrix

The ten full qualification scenarios map to existing and new root-package
benchmarks:

| Qualification scenario | Benchmark | Smoke default | Full default (qualification target) | Measured operation and verification | Knobs |
|---|---|---|---|---|---|
| Historical job lookup (100k jobs) | `BenchmarkHistoricalJobLookup` | 2,000 jobs × 50 samples | 100,000 jobs × 500 samples | HTTP handler through `d.apiHandler()` for `inspect_by_id`, `inspect_by_output_commit`, `list_history_page`, `query_by_output_commit`, `query_success_page`; verifies status/body/headers. Job and output indexes are warmed before timing. | `JOB_LOOKUP_JOBS`, `JOB_LOOKUP_SAMPLES` |
| Delivery recovery (1M deliveries) | `BenchmarkPublicationRecovery` (existing) | 5,000 delivered + 10 pending | 1,000,000 delivered + 10 pending | `reconcileCommitDeliveries`; verifies 10/10 pending deliveries resolve to delivered. | `DELIVERIES`, `PENDING_DELIVERIES` |
| Backfill planning (100k revisions) | `BenchmarkBackfillPlanning` | 1,000 revisions | 100,000 revisions | `backfill.BuildPlan` via `daemonBackfillClient` over one linear repo history and one consuming pipeline; verifies revision/planned-job/estimated counts; `plan_bytes` is a derived JSON size measured after the timed operation. | `BACKFILL_PLAN_REVISIONS` |
| Backfill execution metadata (10k items) | `BenchmarkBackfillScaling` (existing) | 100 / 1k / 10k items | adds 100,000 items | `load_decode`, `state_scan`, `reconcile_pass`, `update_item_write`, bounded `lifecycle_updates_sample`; verifies item counts and visit accounting. 10k items are included in the smoke suite. | `BACKFILL_SIZES`, `BACKFILL_LIFECYCLE_OPS` |
| Repository history (100k revisions) | `BenchmarkRepositoryStartup` (existing) | 100 repos × 20 commits (2,000) | 100 repos × 1,000 commits (100,000) | `reconcileOrphanCommits` startup scan over generated history; verifies no orphan report. (The separate `BenchmarkRepositoryStartupIndexed` covers the warm-checkpoint path.) | `REPOS`, `COMMITS_PER_REPO` |
| Concurrent publications (32–128 publishers) | `BenchmarkConcurrentPublicationScale`; `BenchmarkConcurrentPublication` (existing base) | 32 publishers, 64-file large producer | 32, 64, 128 publishers, 512-file large producer | One concurrent publication wave per publisher count; verifies every commit, delivery, and downstream job exists exactly once; reports per-publication latency, contention, throughput, and `correct_*` counts. Base benchmark stays at 32 unless `PUB_PUBLISHERS` overrides. | `PUB_SCALE_PUBLISHERS` (comma list), `PUB_PUBLISHERS`, `PUB_LARGE_FILES`, `PUB_FILE_BYTES` |
| Worker input transfer (10 GiB) | `BenchmarkWorkerInputTransfer` | 16 MiB total, 4 MiB chunk, 4 files | 10 GiB total, 64 MiB chunk, 16 files (160 shipments) | Production `execOnHost` JSON/base64 `execRequest` + loopback HTTP to a test receiver that decodes the request, verifies every file digest, counts files/bytes, and replies `execResult{PrimaryCode:0}`; verifies receiver totals. Bounded-memory sequential shipments reuse deterministic payload buffers. Excludes container execution and worker disk materialization. | `WORKER_TRANSFER_BYTES`, `WORKER_TRANSFER_CHUNK_BYTES`, `WORKER_TRANSFER_FILES` |
| Directory ingestion (100k files) | `BenchmarkDirectoryIngestion` | 1,000 files × 256 B | 100,000 files × 256 B | Production `watch.Engine.Sync` over a nested generated source tree: stable-read scan, SHA-256 hashing, diff, durable journal writes, and one batch commit through the `watch.Remote` lifecycle; verifies published changes, remote put/byte counts, and journal existence. Remote is an in-memory counter/validator (no blob/commit persistence, HTTP, deliveries, or jobs). | `INGEST_FILES`, `INGEST_FILE_BYTES` |
| Dashboard querying (100 simultaneous clients) | `BenchmarkDashboardQueries` | 8 clients × 1 refresh, 200 jobs, 8 pipelines, 4 hosts | 100 clients × 1 refresh, 5,000 jobs, 32 pipelines, 16 hosts | Real loopback `httptest` server using `d.apiHandler()`; each client performs 8 read-only dashboard API requests per refresh (`/pipelines`, `/jobs?history=0&limit=100`, `/hosts`, `/health`, `/dag`, `/version`, `/services`, filtered jobs page). Verifies HTTP 200 and non-empty bodies; reports p50/p95/p99 per request and per refresh, throughput, response bytes. Excludes browser JSON parsing/rendering. Job index warmed before timing. | `DASHBOARD_CLIENTS`, `DASHBOARD_REFRESHES`, `DASHBOARD_JOBS`, `DASHBOARD_PIPELINES`, `DASHBOARD_HOSTS` |
| Backup under write load (sustained ingestion) | `BenchmarkBackupUnderLoad` | 500 CAS objects, 4 repos × 2 commits, 2 writers × 512 B | 20,000 CAS objects, 20 repos × 25 commits, 8 writers × 4 KiB | Production `backupH` tar+gzip+SHA-256 archive while writer goroutines continuously start/write/finish commits in the same store. Each writer performs one warm-up commit, then loops until backup finishes; report archive bytes, writes started/completed/overlapping, writer commits/bytes, and write latency p50/p95/p99/max (includes queueing behind the store lock backup holds for its capture). Writers call the store API directly (no HTTP/delivery/job creation); backup stream is counted, not persisted. | `BACKUP_LOAD_WRITERS`, `BACKUP_LOAD_WRITE_BYTES` plus the `BACKUP_*` fixture knobs |

Existing scenarios not in the ten (cold daemon startup, trigger recovery,
backup with idle CAS, retention sweep) remain in the default smoke suite and
full mode for regression coverage.

### Commands and prerequisites

```sh
export PATH="$HOME/.local/bin:$PATH"
export GOTOOLCHAIN=go1.26.5

# Full smoke catalog (bounded; ~8s on the reference capture hardware), JSON metrics:
scripts/benchmarks.sh --mode smoke --metrics /tmp/sandman-smoke.jsonl

# Full qualification suite (opt-in; heavy; see estimates below):
scripts/benchmarks.sh --mode full --metrics /tmp/sandman-full.jsonl

# Selected full scenarios:
scripts/benchmarks.sh --mode full --bench '^Benchmark(BackfillPlanning|ConcurrentPublicationScale)$'

# Worker transfer at an intermediate size:
SANDMAN_BENCH_MODE=full \
SANDMAN_BENCH_WORKER_TRANSFER_BYTES=$((1<<30)) \
  go test . -run '^$' -bench '^BenchmarkWorkerInputTransfer$' -benchtime=1x -count=1

# Publication scale across 32/64/128 with smoke file sizes:
SANDMAN_BENCH_MODE=smoke SANDMAN_BENCH_PUB_SCALE_PUBLISHERS=32,64,128 \
  go test . -run '^$' -bench '^BenchmarkConcurrentPublicationScale$' \
  -benchtime=1x -count=1
```

Prerequisites and environment:

- Go `1.26.5` (`GOTOOLCHAIN=go1.26.5`); no Docker, Kubernetes, or external
  network access is needed by any scenario.
- Linux provides `getrusage` CPU time and `/proc/self/io` counters; on other
  platforms `cpu_*` and procfs I/O metrics are omitted rather than fabricated.
  On Linux, `disk_write_bytes` comes from `/proc/self/io` `write_bytes`
  (storage-layer accounting; often 0 on tmpfs/page-cache-only writes) and
  `write_syscall_bytes`/`read_syscall_bytes` come from `wchar`/`rchar`
  (including loopback sockets/pipes, not just files).
- Full mode needs a filesystem with enough space/inodes: 1M deliveries plus
  the retention fixture uses >4M files/inodes across the suite, backfill
  planning writes 100k commit files, and directory ingestion writes 100k
  source files. `scripts/benchmarks.sh --mode full` creates a temporary root
  under the repository filesystem via `SANDMAN_BENCH_TMPDIR` and removes it on
  exit; set `SANDMAN_BENCH_TMPDIR` explicitly to place fixtures elsewhere.
- Worker input transfer bounds live memory to roughly one chunk plus its JSON
  encoding; it does not allocate the full 10 GiB. Dashboard uses loopback HTTP
  sockets and the native `d.apiHandler()`; backup under load runs tar/gzip and
  store writes in-process.
- Mutating/one-shot scenarios (retention, publication, under-load backup,
  directory ingestion resets its journal between `b.N` iterations) should be
  run with `-benchtime=1x`; the script always does.

### Structured metrics output

Standard Go benchmark output reports each metric as a `value metric` pair.
In addition to the existing fields (`op_ms`, `wall_ms`, `iterations`,
`setup_ms`, `fixture_files`, `fixture_mb`, `op_alloc_mb`, `heap_mb`,
`peak_rss_mb`, `cost_usd`, `cost_rate_usd_per_hr`, plus scenario-specific
operation counts/bytes and standard `ns/op`/`B/op`/`allocs/op`), every
scenario reports where available:

- CPU: `cpu_ms`, `cpu_user_ms`, `cpu_sys_ms` (process-wide user+system
  `getrusage` delta per iteration) and `cpu_pct` (`cpu`/wall × 100; values
  above 100 reflect parallel workers/GC, and sub-millisecond scenarios are
  noisy because of clock granularity).
- I/O: `disk_write_bytes`/`disk_write_mb` (procfs `write_bytes` delta),
  `write_syscall_bytes`, `read_syscall_bytes` (procfs `wchar`/`rchar` delta,
  when procfs is readable).
- Latency: `latency_p50_ms`, `latency_p95_ms`, `latency_p99_ms`,
  `latency_max_ms` for per-request/shipment query scenarios and
  `refresh_p50_ms`/`refresh_p95_ms`/`refresh_p99_ms`/`refresh_max_ms` for
  dashboard client refreshes; backup under load reports `write_latency_*`.
  Percentiles sort all samples ascending and use nearest index
  `int((n-1)*p)` (see `benchPercentile`/`benchDurationStats`); an empty sample
  set reports 0.
- Scenario metrics: e.g. `jobs`, `requests`, `throughput_ops_per_s`,
  `throughput_rps`, `transfer_bytes`/`transfer_mb`/`throughput_mb_s`,
  `ingested_files`/`journal_bytes`, `revisions`/`planned_jobs`/`plan_bytes`,
  `archive_bytes`/`archive_mb`/`writes_started_during`/`writes_completed_during`.

`--metrics FILE` (or `SANDMAN_BENCH_METRICS_FILE=FILE`) appends one JSON object
per `Benchmark*`/sub-benchmark report (the script truncates `FILE` first):

```json
{
  "schemaVersion": 1,
  "benchmark": "BenchmarkHistoricalJobLookup/inspect_by_id",
  "mode": "smoke",
  "recordedAt": "2026-12-17T10:01:07.123456789Z",
  "metrics": {
    "op_ms": 1.37,
    "wall_ms": 1.37,
    "setup_ms": 21.58,
    "peak_rss_mb": 223.5,
    "cpu_ms": 1.47,
    "cpu_pct": 107.3,
    "disk_write_bytes": 0,
    "write_syscall_bytes": 0,
    "latency_p95_ms": 0.0328
  }
}
```

The `metrics` map contains exactly the numeric values reported by that
benchmark; missing optional keys (CPU/procfs unavailable, or metrics that do
not apply to a scenario) are simply absent. This is the intended input for
baseline capture/tooling in `.2.32`/`.33`; it is not a thresholds file until
the release runner baseline is recorded.

### Methodology and boundaries

- All fixtures are generated deterministically from integer indices into
  `benchTempDir` (`SANDMAN_BENCH_TMPDIR` or `b.TempDir()`); setup time is
  measured separately as `setup_ms` and excluded from `op_ms`/`wall_ms`.
- Indexes that production warms on startup or on first access in an
  operational steady state (job index, output-commit index in historical
  lookup; job index in dashboard) are built before timing and called out in the
  scenario table. Cold index rebuilding is covered by
  `BenchmarkColdDaemonStartup`.
- Every scenario verifies its own invariants before reporting; a verification
  failure aborts the benchmark instead of emitting a misleading metric.
- The dashboard is exercised with real loopback HTTP (`httptest.NewServer`)
  and concurrent clients; historical job lookup uses the production HTTP
  handler chain in-process. Worker transfer uses production `execOnHost` and
  the production `execRequest` JSON wire contract with a digest-verifying test
  receiver (no container, no worker-local disk writes). Directory ingestion
  uses production `watch.Engine.Sync` against an in-memory `watch.Remote`
  validator (no control-plane blob/commit persistence, HTTP, deliveries, or
  jobs). Backup under load runs production `backupH` and store commit writes
  directly (no HTTP/delivery/job creation) and counts the archive stream
  rather than writing it to disk.
- `peak_rss_mb` is process-wide `VmHWM`; running multiple benchmarks in one
  process can carry an earlier benchmark's high-water mark. Run a single
  scenario in isolation for its own RSS peak. `op_alloc_mb`/`B/op` are
  cumulative allocation deltas, not live heap. `plan_bytes` is derived after
  the timed planning operation (JSON marshal outside `op_ms`).

### Reference smoke evidence snapshot (2026-12-17)

This section records only smoke/fixture-scale runs actually executed from a
working tree (x86_64 Linux, AMD Ryzen Threadripper PRO 5955WX 32 logical CPUs,
Go `go1.26.5`). It is **not** a full-scale baseline; no full-mode numbers are
claimed here. Sanitized provenance and artifacts are recorded in
[`benchmark-baselines.md`](benchmark-baselines.md). Command:

```sh
scripts/benchmarks.sh --mode smoke --metrics /tmp/sandman-smoke-metrics.jsonl
```

Result: `PASS`, `ok sandman 7.21s` (7.2–7.3 s across repeated smoke runs),
35 JSONL metric records; the wall time includes fixture setup/cleanup for all
scenarios. (Peak RSS values in that combined run reflect process-wide
high-water carryover; isolated single-scenario runs were lower.)

| Scenario (smoke size) | Key observed metrics |
|---|---|
| `HistoricalJobLookup` (2,000 jobs, 50 samples/sub-benchmark) | `inspect_by_id` op 1.37 ms, request p50/p95/p99 0.025/0.033/0.048 ms; `inspect_by_output_commit` op 1.90 ms, p50/p95/p99 0.034/0.046/0.057 ms; `list_history_page` 50-request batch 87.28 ms (p50/p95/p99 1.75/2.32/2.65 ms); `query_by_output_commit` 7.01 ms (0.142/0.161/0.164 ms); `query_success_page` 75.44 ms (1.51/1.83/1.99 ms); fixture 0.33 MB, setup 21.6 ms, heap 3.6–5.1 MB; CPU 86–100 ms. |
| `PublicationRecovery` (5,000 + 10 pending) | op 79.87 ms, setup 49.52 ms, 10/10 pending resolved to delivered, heap 7.41 MB, CPU 85.6 ms (107% CPU), write-syscall bytes 8,755. |
| `BackfillPlanning` (1,000 revisions) | op 45.75 ms, setup 43.29 ms, 1,000 planned jobs, derived plan 883,431 B, op_alloc 5.65 MB, heap 4.10 MB, CPU 51.6 ms (113%). |
| `BackfillScaling` (pre-chunked layout, 100 / 1k / 10k items) | 10k items: `load_decode` 190.6 ms, `state_scan` 0.372 ms, `reconcile_pass` 202.1 ms, `update_item_write` 314.3 ms, bounded lifecycle sample (10 updates) 3,005.7 ms; record 18.88 MB; 100k full case is not claimed as run here. Current chunked-layout smoke/full measurements are in the post-change baseline above and `benchmark-baselines.md`. |
| `RepositoryStartup` (100 repos × 20 = 2,000 commits) | op 33.75 ms, setup 22.17 ms, no orphan report, heap 6.75 MB, CPU 37.4 ms (111%). |
| `ConcurrentPublication` (32 publishers) | op 52.41 ms, setup 6.30 ms, 32/32 commits/deliveries/jobs, heap 5.15 MB, CPU 142.9 ms (273% CPU). |
| `ConcurrentPublicationScale` (scale check, smoke files) | With `SANDMAN_BENCH_PUB_SCALE_PUBLISHERS=32,64,128`: 53.1 ms / 134.0 ms / 310.9 ms wall, 32/64/128 commits/deliveries/jobs verified; default smoke runs `publishers=32` (50.32 ms). |
| `WorkerInputTransfer` (16 MiB total, 4 × 4 MiB shipments, 16 files) | wall 205.97 ms (4,194,304-byte chunks), 77.7 MiB/s, shipment p50/p95/p99 49.35/57.87/57.87 ms, heap 29.92 MB, CPU 242.9 ms (118%); receiver verified 16 MiB/16 files and digests; write-syscall bytes 22,373,428 (JSON/base64 wire volume). |
| `DirectoryIngestion` (1,000 files × 256 B) | op 62.99 ms, setup 11.33 ms, 15,875 files/s, journal 258,144 B, remote puts 1,000 / 256,000 B, op_alloc 40.11 MB, heap 5.02 MB, CPU 97.2 ms (154%); verified one published commit and all changes. |
| `DashboardQueries` (8 clients × 1 refresh, 200 jobs, 8 pipelines, 4 hosts) | wall 14.13 ms, 64 requests, 4,531 rps, request p50/p95/p99 0.845/6.465/6.933 ms, refresh p50/p95/p99 13.80/13.94/13.94 ms, 276,496 response bytes, heap 6.51 MB, CPU 108.8 ms (770%). Scaled smoke check with `SANDMAN_BENCH_DASHBOARD_CLIENTS=100` (200 jobs) passed at 115.72 ms wall. |
| `BackupUnderLoad` (500 objects, 4 repos × 2 commits, 2 writers × 512 B) | backup wall 20.57 ms, setup 36.87 ms (includes writer warm-up), archive 56,664 B, 8 writer operations started / 6 completed during / 8 overlapping, 4,096 writer bytes; write latency p50/p95/p99/max 0.72/17.41/17.41/19.87 ms (writers queued behind the store lock during backup capture); op_alloc 2.96 MB, heap 6.28 MB, CPU 26.1 ms. |

Observed smoke caveat: the combined run's `peak_rss_mb` reached ~223.2 MB
because the 10k-item backfill sub-benchmarks ran earlier in the same process;
isolated runs of the new scenarios were much lower (e.g. historical lookup
~20–23 MB, dashboard ~24.6 MB, directory ingestion ~19 MB, transfer ~69 MB).
`disk_write_bytes` was 0 on the tmpfs smoke fixtures while `write_syscall_bytes`
captured journal/file writes; full-mode ext4 runs may populate `write_bytes`
depending on writeback timing.

### Recorded large-scale baselines

Full and intermediate measured baselines, raw JSONL metrics under
`testdata/benchmarks/`, capture provenance, caveats, and initial budget
recommendations are recorded in
[`benchmark-baselines.md`](benchmark-baselines.md). `RetentionSweep` at 1M
remains unrun; its 100k override is labeled separately.

### Regression budgets and release qualification

Machine-readable budgets live in `scripts/benchmark-budgets/smoke.yaml`,
`scripts/benchmark-budgets/full.yaml`, and
`scripts/benchmark-budgets/qualification.yaml` (YAML; JSON is accepted because YAML is
a superset). All are evaluated by `scripts/check-benchmark-budgets` (a thin
wrapper around `go run ./scripts/benchmarkbudgets`), which consumes the JSONL
metrics schema documented above.

```sh
export PATH="$HOME/.local/bin:$PATH"
export GOTOOLCHAIN=go1.26.5

# Structure check only (non-flaky; no benchmark run; used by release-check):
scripts/check-benchmark-budgets --validate-config \
  --config scripts/benchmark-budgets/smoke.yaml \
  --config scripts/benchmark-budgets/full.yaml \
  --config scripts/benchmark-budgets/qualification.yaml

# Smoke CI gate: capture the bounded ~2-8 s suite and evaluate smoke budgets:
scripts/benchmarks.sh --mode smoke --metrics /tmp/sandman-smoke.jsonl
scripts/check-benchmark-budgets \
  --config scripts/benchmark-budgets/smoke.yaml \
  --metrics /tmp/sandman-smoke.jsonl

# Bounded qualification benchmark gate (CI, nightly, release-qualify,
# release-check): transfer/indexed smoke fixtures plus the bounded
# index/query fixtures, their budget config, and the deterministic transfer
# fault scenarios. The make target wraps the benchmark capture in a 5m
# wall-clock timeout and removes the metrics file.
make benchmark-qualification
# Equivalent direct commands:
SANDMAN_BENCH_MODE=smoke SANDMAN_BENCH_METRICS_FILE=/tmp/sandman-qualification.jsonl \
  go test . -run '^$' \
  -bench '^Benchmark(LargeObjectTransfer|SmallFileTransfer|PublicationRecoveryIndexed|RepositoryStartupIndexed|IndexQuery|OperationsMatrix)$' \
  -benchtime=1x -count=1 -timeout 5m
scripts/check-benchmark-budgets --config scripts/benchmark-budgets/qualification.yaml \
  --metrics /tmp/sandman-qualification.jsonl
scripts/benchmarks.sh --transfer-faults

# Full release qualification (opt-in, heavy; never run by routine
# release-check): capture full JSONL files and evaluate the full profile.
# Repeat noisy scenarios or pass multiple files; budgets use the median and
# hard invariants check every record.
scripts/benchmarks.sh --mode full --metrics /tmp/sandman-full-1.jsonl
scripts/benchmarks.sh --mode full --metrics /tmp/sandman-full-2.jsonl
scripts/benchmarks.sh --mode full --metrics /tmp/sandman-full-3.jsonl
scripts/check-benchmark-budgets \
  --config scripts/benchmark-budgets/full.yaml \
  --metrics /tmp/sandman-full-1.jsonl \
  --metrics /tmp/sandman-full-2.jsonl \
  --metrics /tmp/sandman-full-3.jsonl

# Escalate soft budget warnings to failures when tightening a gate:
scripts/check-benchmark-budgets --fail-soft --config ... --metrics ...
```

Exit codes: `0` = no hard failures (soft warnings may be printed), `1` = a
hard invariant/budget failed, a required benchmark is missing, or a soft
budget failed with `--fail-soft`, `2` = usage/config/metrics input error.
Each line names scenario, metric, operation, observed value, and limit, e.g.
`[FAIL] hard budget BenchmarkDashboardQueries.op_ms: op=lte
observed=1250 limit=1000 ...`.

#### Config model and anti-flake strategy

Each rule targets one exact reported benchmark/sub-benchmark name (for example
`BenchmarkConcurrentPublicationScale/publishers=64` or
`BenchmarkBackfillScaling/items=100000/update_item_write`) and a list of
checks. A check has:

- `severity: hard|soft`: hard failures exit nonzero; soft budgets are
  regression warnings unless `--fail-soft` (or `policy.softViolations: fail`).
- `kind: invariant|budget`: invariants are count/equality/ordering/layout/disk
  checks; budgets are performance/resource ceilings or floors. `kind` is
  derived when omitted for readability.
- `op: lte|lt|gte|gt|eq|neq|eq_metric|lte_metric|gte_metric`.
  `eq_metric`/`lte_metric`/`gte_metric` compare one metric to another in the
  same record (e.g. `correct_commits == publishers`,
  `changes == ingested_files`, `write_syscall_bytes >= transfer_bytes`).
- `value` (fixed limit, used for invariants, memory/disk bounds, and explicit
  hard ceilings) **or** `baseline` + `tolerance_pct` (ceiling is
  `baseline * (1 + tolerance_pct/100)` for `lte`/`lt`; floor is
  `baseline * (1 - tolerance_pct/100)` for `gte`/`gt`). The output shows the
  resolved limit, baseline, and tolerance.
- `aggregation`: `all` for every invariant/relational check (every sample must
  satisfy; a single bad sample fails), and `median` by default for budgets
  (single-sample runs evaluate that sample; multi-sample runs aggregate
  medians so one outlier does not flip a generous ceiling). `max`/`min`/`mean`
  are also supported for numeric budgets.
- `if_missing: skip` for platform-optional metrics (procfs `disk_*`/`*_syscall_*`
  and `cpu_*` are Linux-only): the check is skipped on hosts without them.
  Missing required metrics fail.
- Optional growth `comparisons` compare medians across two scenarios/records
  as a ratio (e.g. 100k vs 1k backfill update time `<= 15x`, projected 100k vs
  10k lifecycle `<= 15x`) as soft signals without replacing hard absolute
  bounds.

Public-schema records also must carry `schemaVersion: 1`, a nonempty
`benchmark`, `mode`, and `metrics` map; malformed lines fail input parsing with
`file:line` context. Records whose `mode` differs from the config `profile` are
ignored and counted in the summary.

The checks cover all requested metrics:

| Metric family | How it is gated |
|---|---|
| Correctness/count invariants | Hard exact or cross-metric checks: pending/resolved/completed deliveries and journal counts; repository/commit/revision/planned-job/affected-pipe counts; publisher commit/delivery/job counts, `small_blocked_behind_large == 0` (`small_done_before_large_end` is a soft observation because scheduler delay can reduce it without lock blocking); ingestion changes/files/puts/bytes/journal; dashboard clients/requests/response bytes; worker transfer bytes/files/transfers/chunks; backup archive bytes and writer overlap; retention pruned == terminal. Benchmark verification failures abort before emitting JSONL, so a missing required record is itself a hard coverage failure. |
| Peak memory (`peak_rss_mb`) | Hard bounds with generous headroom and documented baseline: smoke combined process high-water baseline 230.83 MB capped ~1 GB; full isolated bounds (WorkerInputTransfer <=2048 MB, 100k BackfillScaling lifecycle <=3072 MB, PublicationRecovery <=1536 MB, BackfillPlanning/RepositoryStartup/DirectoryIngestion/DashboardQueries/BackupUnderLoad/BackupWithCAS/ColdDaemonStartup/publication scale <=512 MB, etc.). Full bounds are run in isolation so process high-water carryover is avoided. |
| Wall/op time (`op_ms`; equals `wall_ms` for `-benchtime=1x`) | Smoke: soft budgets at ~3x baseline (or explicit noisy-tier values) plus hard envelope ceilings for hangs. Full: hard generous ceilings (2-10x baseline, storage-bound/known-noisy scenarios wider) plus tighter soft early-warning budgets. Multi-sample medians are used for budgets; invariants always use all samples. |
| Disk writes / I/O | Hard sanity + O(chunk) bounds with `if_missing: skip` on non-Linux: `write_syscall_bytes >= journal_bytes` (ingestion), `>= transfer_bytes` (worker wire volume), `>= 1` where durable writes occur; ingestion journal <=128 MB and write syscalls <=512 MB; BackfillScaling single-item update <=16 MiB (`write_syscall_bytes` and `disk_write_bytes`) and lifecycle sample <=64 MiB — catching a regression back to full-record rewrites (the legacy 100k layout wrote ~188.8 MB per update); worker transfer disk writes <=1 MiB (must stay in memory). Never gate on `disk_write_bytes > 0` on tmpfs. |
| CPU (`cpu_ms`) | Soft ceilings at 2x baseline (smoke) or 2x (full), `if_missing: skip` on platforms without `getrusage`; CPU is noisy/parallel so it is a warning signal rather than a hard gate. |
| p95 latency | For historical lookups, worker transfer, dashboard requests/refreshes, publication small-producer latency, and backup-under-load writer latency: hard full ceilings (e.g. historical inspect <=1 ms, page queries <=20-25 ms, dashboard request <=350 ms / refresh <=650 ms, publication small p95 <=300/600/1200 ms for 32/64/128, worker <=1500 ms, backup write <=1200 ms), tighter soft budgets, and hard percentile-ordering invariants (`p50 <= p95 <= p99 <= max`). Smoke latency budgets are soft with wider tolerance because smoke sample counts are small (50-800). |

#### Smoke CI vs full release qualification

| | Smoke profile (`smoke.yaml`) | Full profile (`full.yaml`) |
|---|---|---|
| Purpose | Per-PR/developer CI gate | Release qualification / scheduled runner |
| Run | `scripts/benchmarks.sh --mode smoke` (~2-8 s, bounded fixtures, `/tmp`) | `scripts/benchmarks.sh --mode full` (heavy: 1M deliveries/retention, 10 GiB transfer, 100k files; run selected scenarios or the full catalog on a clean runner) |
| Required records | All default smoke records: HistoricalJobLookup (5), PublicationRecovery, BackfillPlanning, BackfillScaling (6 sub-benchmarks × 100/1k/10k), RepositoryStartup, TriggerRecovery (0/10/100), BackupWithCAS, BackupUnderLoad, RetentionSweep (1k), ConcurrentPublication, ConcurrentPublicationScale/32, WorkerInputTransfer, DirectoryIngestion, DashboardQueries, IndexQuery (5 index/query workloads), ColdDaemonStartup | Full qualification scenarios (HistoricalJobLookup 5 sub-benchmarks, PublicationRecovery 1M, BackfillPlanning 100k, BackfillScaling 100k + scaling references, RepositoryStartup 100k, ConcurrentPublicationScale 32/64/128, WorkerInputTransfer 10 GiB, DirectoryIngestion 100k, DashboardQueries 100 clients, BackupUnderLoad 20k), IndexQuery at the full qualification sizes (100k jobs, 10k revisions, 100-stage DAG, 1,000 consumers, 1M compare entries), plus ColdDaemonStartup 100k and BackupWithCAS 20k. TriggerRecovery full sizes, base `ConcurrentPublication` full mode, and RetentionSweep 1M are optional (`required: false`) rules. |
| Gate style | Hard invariants + hard memory/disk bounds + hard hang envelopes; soft performance budgets warn (single-sample timing noise). | Hard invariants/bounds + hard generous median performance ceilings; soft tighter budgets warn. |
| Unbaselined | None for default smoke sizes (BackfillScaling uses post-chunked smoke medians). | `RetentionSweep` 1M is invariants-only/optional (not yet measured); TriggerRecovery 1000/10000 optional invariants only (known superlinear scan); BackfillScaling 100/1k/10k not required (100k required). |
| Host caveats | CI runner may be slower/noisier; smoke peak RSS is process-wide. | Needs Linux, ext4 >=15% free with >5M inodes for 1M fixtures; near-full ext4 capture distorted cold startup/recovery; re-baseline on an idle runner. |

The separate bounded qualification profile
(`scripts/benchmark-budgets/qualification.yaml`, `make benchmark-qualification`)
targets the bounded smoke fixtures (`BenchmarkLargeObjectTransfer`,
`BenchmarkSmallFileTransfer`, `BenchmarkPublicationRecoveryIndexed`,
`BenchmarkRepositoryStartupIndexed`), the bounded `BenchmarkIndexQuery`
workloads, and the bounded operations `BenchmarkOperationsMatrix` workloads,
gates fixture counts/verified bytes/residue/cleanup/resource/index invariants
hard, and keeps single-sample timing ceilings soft with generous hard
envelopes. It is wired into `make qualify-consistency`, `make release-qualify`
(via `make qualify-consistency`), `scripts/release-check.sh`, CI
`correctness`, nightly, and release publication; heavy 100 GiB / 1M-file and
full-scale runs remain opt-in.

#### Capture, evaluation, and budget update process

1. **Capture** on the approved runner after an approved optimization or runner
   change: `scripts/benchmarks.sh --mode smoke --metrics FILE` for smoke; for
   full, capture each noisy scenario 3 times (separate JSONL files or
   `SANDMAN_BENCH_METRICS_FILE` with direct `go test ... -benchtime=1x
   -count=3`), recording host/toolchain/filesystem/free-space/commit
   provenance. Keep raw JSONL artifacts under `testdata/benchmarks/`.
2. **Check invariants first**: run the checker against the recorded files. Hard
   failures must be explained (bug, harness change, or host state); never
   loosen an invariant just to pass. Inspect medians and spread for
   performance metrics.
3. **Update budgets** only from measured medians and with reviewer approval:
   edit `baseline` values and, only with a documented reason, widen/narrow
   `tolerance_pct`; update fixed `value` bounds only when fixture/model
   invariants change. Preserve prior measurements in
   `docs/contributing/benchmark-baselines.md` (append new provenance/date rather than
   overwriting), and keep the change with its baseline JSONL.
4. **Validate and record**: run `scripts/check-benchmark-budgets
   --validate-config --config smoke.yaml --config full.yaml --config qualification.yaml`,
   evaluate the new JSONL, then run the smoke and qualification gates. Commit config,
   baselines, and docs together with the runner fingerprint.
5. **Re-baseline triggers**: new hardware/CI runner class, filesystem free-space
   class change, Go/toolchain upgrade, or an approved optimization that
   intentionally changes a baseline (e.g. backfill metadata layout or a
   recorded optimization pass). Use a separate config/runner fingerprint
   rather than silently copying smoke budgets to full; never mix one-shot
   timing noise with hard gates—widen the tolerance or use repeated-run
   medians/invariants instead.

#### Release-check and CI wiring

`scripts/release-check.sh` validates the smoke, full, and qualification budget
configs on every run (non-flaky, no benchmark execution), and runs the bounded
`make benchmark-qualification` profile as a labeled qualification gate. Routine
release-check never runs the 10 GiB/full suite. When full metrics have been
captured, opt in with:

```sh
SANDMAN_BENCH_QUALIFY_METRICS=/tmp/full-1.jsonl,/tmp/full-2.jsonl \
  scripts/release-check.sh 0.3.26
```

Optional `SANDMAN_BENCH_QUALIFY_FAIL_SOFT=1` also fails on soft warnings. The
smoke CI hook should run `scripts/benchmarks.sh --mode smoke --metrics ...`
followed by `scripts/check-benchmark-budgets --config
scripts/benchmark-budgets/smoke.yaml --metrics ...`; the qualification gate
(`make benchmark-qualification`) captures the bounded smoke fixtures
(including `BenchmarkIndexQuery` and `BenchmarkOperationsMatrix` workloads),
evaluates `scripts/benchmark-budgets/qualification.yaml`, and runs
`scripts/benchmarks.sh --transfer-faults`. Full qualification stays in a
scheduled/release job with the full config and its captured JSONL files.

### Full-scale runtime estimates and caveats (not measured here)

The following are engineering estimates for `--mode full` from smoke scaling
and the pre-existing recorded full baselines; they are **not** measured results
and should be replaced by a baseline capture on the approved runner:

| Scenario | Full-size estimate / caveat |
|---|---|
| `HistoricalJobLookup` (100k jobs, 500 samples) | Fixture ~5 s; request loop roughly 1–3 min because each history/query page scans the 100k-entry index and page validation loads up to 100 job records; `peak_rss_mb` of the job index may be hundreds of MB. |
| `PublicationRecovery` (1M + 10 deliveries) | Recorded prior full baseline: ~80 s op + ~37 s setup on ext4 (~2 min); needs ~1M files/inodes and ~243 MB payload. |
| `BackfillPlanning` (100k revisions) | Fixture writes 100k linear commit files sequentially (estimate tens of seconds on ext4); planning reads the commit chain, builds 100k frozen jobs, and can allocate hundreds of MB; derived plan JSON is ~88 MB extrapolated from smoke (~883 B/revision). |
| `BackfillScaling` (adds 100k items) | Prior full baseline measured 100k load ~1.66 s, update ~2.91 s, 3-update lifecycle sample ~8.6 s; expect tens of seconds total with setup and all sub-benchmarks; record JSON ~189 MB and temporary write up to ~2×. |
| `RepositoryStartup` (100 repos × 1,000 commits) | Prior full baseline ~1.5 s op + ~2.7 s setup, 100k files. |
| `ConcurrentPublicationScale` (32/64/128, 512-file producer) | Prior full baseline for 32 publishers ~0.6 s op; expect a few seconds for the three counts plus ext4 setup/writes; 128 publishers create 128 repos/subscribers/deliveries/jobs. |
| `WorkerInputTransfer` (10 GiB, 64 MiB chunks) | At observed ~78 MiB/s loopback JSON+digest throughput, ~130–150 s (2–3 min) plus setup; memory bounded near one chunk + JSON (~200–400 MB); wire bytes are ~1.33× payload due to base64 JSON framing; no container/disk materialization measured. |
| `DirectoryIngestion` (100k files) | Fixture write + scan/publish estimate <1 min on ext4 (linear from ~63 ms/1k files ~6–10 s for scan/publish, journal ~25 MB, hundreds of MB heap); in-memory remote excludes production blob/commit persistence. Note `Store.OverwriteFile` rewrites the open commit record per file, so a real single-commit 100k-file upload can have different (quadratic) persistence cost not captured by this in-memory-remote scenario. |
| `DashboardQueries` (100 clients, 5,000 jobs) | Scaled smoke with 100 clients/200 jobs took ~116 ms; with 5,000 jobs `/health`, `/jobs`, and `/dag` can grow with job index/record state; expect seconds to tens of seconds and more response bytes; no browser rendering time measured. |
| `BackupUnderLoad` (20k objects, 20×25 commits, 8 writers) | Existing idle backup fixture setup ~2.4 s + backup ~0.55 s; writers add commits/bytes and may queue behind the store lock; expect <10 s plus temp cleanup; archive includes writer warm-up repos and is counted, not persisted. |
| `RetentionSweep` (1M terminal dirs) | Unchanged from the pre-existing caveat above: ~3M inodes and multi-minute fixture/prune/cleanup on ext4; prior full run did not complete on the available host/time budget. |

General caveats:

- Wall-clock, RSS, and disk metrics vary with host load, page cache, filesystem,
  and Go GC; one sample is not a distribution. CPU/procfs counters are
  process-wide and include background fixture/writer goroutines where the
  scenario runs them concurrently.
- Latency percentiles use nearest-index on observed samples; smoke sample
  counts (e.g. 50 requests) make p99 equal or near max. Raise sample/clients/
  refreshes knobs for a meaningful tail baseline.
- In-memory test boundaries (worker receiver, watch remote, dashboard API
  loopback, direct store writers) are deliberate to keep full scenarios
  runnable and deterministic; production persistence/network overheads that
  are excluded are stated per scenario in the matrix.
- Do not copy thresholds from smoke evidence; record full baselines on the
  release runner first.

## Index/query benchmark fixtures

`BenchmarkIndexQuery` adds deterministic bounded fixtures for the
proposed index/query workloads. Like the other root benchmarks it never runs
during a normal `go test .`; invoke it with `-bench` (and `-benchtime=1x`, as
`scripts/benchmarks.sh` does). Each sub-benchmark drives the real HTTP handler
and verifies result counts plus steady-state index invariants: zero
historical job-directory scans, zero query-time derived-index rebuilds, exact
lineage/consumer/page bounds, and explicit gap/truncation counts.

| Sub-benchmark | Smoke size | Full size (qualification target + hard fixture cap) | Knob | Measured path and hard invariants |
|---|---|---|---|---|
| `BenchmarkIndexQuery/jobs` | 2,000 jobs | 100,000 jobs | `INDEX_JOBS` | Three bounded pages per sample: pipeline+state success page, input-commit posting-list page, and exact output-commit page through `GET /api/v1/jobs/query`. Verifies exact totals/pages, `historical_jobs_scans == 0`, `success_jobs == (jobs+1)/2`. |
| `BenchmarkIndexQuery/revisions` | 200 revisions | 10,000 revisions | `INDEX_REVISIONS` | Generates revision commit+job records, deterministically builds the reverse provenance index once (reported as `provenance_build_ms`, excluded from `op_ms`), then performs point lookups via `GET /api/v1/repos/bench-rev/commits/{commit}/provenance`. Verifies `provenance_entries == revisions`, `provenance_rebuilds == 0` during lookup, `historical_jobs_scans == 0`, and each entry resolves its producing job. |
| `BenchmarkIndexQuery/dag` | 20 stages | 100 stages | `INDEX_DAG_STAGES` | Generates a chain of pipelines/commits/jobs and queries both `GET /api/v1/datasets/lineage` (from the head) and `GET /api/v1/datasets/impact` (from the source). Verifies `lineage_nodes == stages+1`, `affected_pipelines == stages`, zero lineage gaps/truncation, `pipeline_index_rebuilds == 0`, `historical_jobs_scans == 0`. |
| `BenchmarkIndexQuery/consumers` | 50 consumers | 1,000 consumers | `INDEX_CONSUMERS` | Generates direct consumer pipelines and queries `GET /api/v1/datasets/consumers` with a bounded jobs limit. Verifies `affected_pipelines == consumers`, `summary_direct == consumers`, `summary_downstream == 0`, zero warnings, `pipeline_index_rebuilds == 0`, `historical_jobs_scans == 0`. |
| `BenchmarkIndexQuery/compare` | 1,000 entries | 1,000,000 entries | `INDEX_COMPARE_ENTRIES` | Writes two revisions directly (one 1-byte shared blob, base empty, head with N write ops) and queries `GET /api/v1/datasets/diff` with `limit=100`. Verifies `compare_entries == total == summary.totalChanges`, exact bounded page (`page_changes == min(100, entries)`), `hasMore`, and the first changed path/hash/size. |

Fixture sizes are bounded both ways: a zero/negative or above-target override
fails before generating files. Default smoke sizes keep the smoke suite fast;
the full sizes are explicit opt-in (`SANDMAN_BENCH_MODE=full` or a per-knob
override up to the target). Sample counts are fixed per profile (smoke:
20/20/10/10/10; full: 50/50/20/20/1) and recorded in `samples_per_op`,
`queries_per_sample`, `requests`, and `total_requests`; timing is not asserted
in Go tests, and budget configs keep invariants/memory/disk hard while timing
budgets are soft.

Commands:

```sh
# Bounded smoke run of the five workloads:
scripts/benchmarks.sh --mode smoke --metrics /tmp/index-smoke.jsonl \
  --bench '^BenchmarkIndexQuery$'
scripts/check-benchmark-budgets --config scripts/benchmark-budgets/smoke.yaml \
  --metrics /tmp/index-smoke.jsonl   # full smoke profile needs the whole smoke suite

# Audited full-size run (100k jobs, 10k revisions, 100-stage DAG, 1,000 consumers, 1M compare entries):
SANDMAN_BENCH_MODE=full \
  go test . -run '^$' -bench '^BenchmarkIndexQuery$' -benchtime=1x -count=1 \
  -timeout 10m

# Bounded qualification gate now includes the smoke index/query fixtures:
make benchmark-qualification
```

### Budget profiles and resource limits

Rules for all five sub-benchmarks are present in all three profiles:

- `scripts/benchmark-budgets/smoke.yaml`: smoke sizes; hard counts/zero-scan/
  zero-rebuild/page invariants, hard `peak_rss_mb`/`op_alloc_mb` bounds and
  hard hang envelopes; soft `op_ms`/latency/alloc baselines.
- `scripts/benchmark-budgets/full.yaml`: full qualification sizes; same hard
  invariants and measured-baseline soft ceilings with generous hard envelopes
  (`compare` `op_ms <= 300000`, `op_alloc_mb <= 4096`,
  `peak_rss_mb <= 3072`; other workloads `op_ms <= 30000-60000`,
  `peak_rss_mb <= 1536`).
- `scripts/benchmark-budgets/qualification.yaml` and `make benchmark-qualification`:
  bounded smoke profile covering the qualification fixtures plus `BenchmarkIndexQuery`.

### Reference index/query measurement snapshot (2026-12-21)

Captured from a working tree on Linux x86_64; AMD Ryzen Threadripper PRO
5955WX (32 logical CPUs), 436 GiB RAM; Go `go1.26.5`, `/tmp` tmpfs, one
benchmark process per mode, `-benchtime=1x -count=1`. Raw JSONL artifacts:
`testdata/benchmarks/index-query-smoke-cd3f1a2.jsonl` and
`testdata/benchmarks/index-query-full-cd3f1a2.jsonl`. These are single-sample
fixture measurements, not a clean-runner release baseline.

Smoke (`SANDMAN_BENCH_MODE=smoke`, 0.6 s total):

| Sub-benchmark | Fixture | `op_ms` | latency p50 / p95 / p99 ms | `peak_rss_mb` | `op_alloc_mb` | Other |
|---|---|---:|---|---:|---:|---|
| `jobs` | 2,000 jobs, 60 queries | 44.76 | 2.276 / 2.792 / 2.792 | 40.46 | 12.28 | setup 24.06 ms; `historical_jobs_scans=0` |
| `revisions` | 200 revisions, 20 lookups | 2.343 | 0.105 / 0.178 / 0.178 | 43.18 | 0.438 | build 51.78 ms; index 727,206 B |
| `dag` | 20 stages, 20 queries | 32.936 | 3.234 / 3.473 / 3.473 | 43.56 | 5.286 | 21 lineage nodes; 20 affected pipelines |
| `consumers` | 50 consumers, 10 queries | 20.656 | 1.946 / 2.170 / 2.170 | 45.84 | 4.727 | direct=50, downstream=0 |
| `compare` | 1,000 entries, 10 queries | 113.936 | 11.037 / 13.006 / 13.006 | 45.71 | 17.91 | page=100; 1,344,111 read syscall B |

Full (`SANDMAN_BENCH_MODE=full`, 29.8 s total):

| Sub-benchmark | Fixture | `op_ms` | latency p50 / p95 / p99 ms | `peak_rss_mb` | `op_alloc_mb` | Other |
|---|---|---:|---|---:|---:|---|
| `jobs` | 100,000 jobs, 150 queries | 557.50 | 10.730 / 12.997 / 13.758 | 206.74 | 44.77 | setup 959.5 ms; 19.93 MB fixture; `historical_jobs_scans=0` |
| `revisions` | 10,000 revisions, 50 lookups | 4.716 | 0.093 / 0.112 / 0.114 | 310.32 | 1.044 | build 2,095.9 ms; index 36,357,463 B; rebuilds=0 |
| `dag` | 100 stages, 40 queries | 556.61 | 25.132 / 39.894 / 39.894 | 305.11 | 45.87 | 101 lineage nodes; 100 affected pipelines |
| `consumers` | 1,000 consumers, 20 queries | 909.57 | 45.010 / 52.462 / 52.462 | 309.19 | 191.82 | direct=1,000, downstream=0 |
| `compare` | 1,000,000 entries, 1 query | 11,092.93 | 11,092.93 / 11,092.93 / 11,092.93 | 858.87 | 1,875.95 | setup 558.7 ms; 114.44 MB fixture; page=100; 134,001,671 read syscall B |

Caveats and limits:

- Single-sample full `compare` (one query) makes its p50/p95/p99 identical by
  construction; smoke samples are small (10-20) so p99 is near max. Treat
  timing ceilings as regression signals, not quality-of-service percentiles.
- `peak_rss_mb` is process-wide `VmHWM`; the full values carry over between
  sub-benchmarks in the combined run. Full `compare` peaked at ~859 MB and
  allocated ~1.876 GB cumulatively while building the 1M-entry view and
  hashing every path (134M read syscall bytes, ~114 MB fixture on tmpfs).
- The full run writes 100k job files (~20 MB) and a ~36 MB provenance index
  (2.1 s build, excluded from lookup `op_ms`), and the 1M-entry compare fixture
  is ~114 MB. These sizes are why the 1M compare workload and the full suite
  stay opt-in and why full `compare` has a 3072 MB RSS / 300 s envelope.
- The full numbers were captured on `/tmp` tmpfs from this working tree, not on
  the release-qualification ext4 runner; re-capture on that runner before
  tightening bounds. No timing assertion exists in `go test`.
- DAG and consumers measure the bounded steady-state index paths with no
  rebuilds or historical job scans; cold index builds remain covered by their
  own startup/recovery fixtures.

## Operations benchmarks

`BenchmarkOperationsMatrix` adds deterministic bounded fixtures and budget
profiles for the operations workloads: provenance index status/lookups,
deep semantic consistency check, source connector control plane, durable event
log reads, dataset explorer pages/preview/profile, and usage reports. Like the
other root benchmarks it is only executed with `-bench` and uses
`-benchtime=1x`; fixtures are generated deterministically under `b.TempDir()`
(or `SANDMAN_BENCH_TMPDIR`) and never run during a normal `go test .`.

| Sub-benchmark | Smoke default | Full qualification size (cap) | Knob | Measured path and hard invariants |
|---|---|---|---|---|
| `BenchmarkOperationsMatrix/provenance_indexes` | 200 revisions | 10,000 revisions | `OPERATIONS_PROVENANCE_REVISIONS` | Builds the reverse provenance index once (`provenance_build_ms`, excluded from `op_ms`), then per sample calls `GET /api/v1/provenance/status` and a point lookup via `GET /api/v1/repos/bench-rev/commits/{commit}/provenance`. Verifies loaded/valid status, `provenance_entries == revisions`, `provenance_rebuilds == 0`, `historical_jobs_scans == 0`, and the expected producer job. |
| `BenchmarkOperationsMatrix/deep_check` | 100 jobs | 2,000 jobs | `OPERATIONS_DEEP_JOBS` | Generates a clean pipeline/spec/version/commit/job graph and posts `{}` to `POST /api/v1/check/deep`. Verifies the response is a complete, untruncated, passed read-only report with zero violations and the expected job/commit/pipeline counts. |
| `BenchmarkOperationsMatrix/connectors` | 25 connectors | 500 connectors | `OPERATIONS_CONNECTORS` | Creates valid parquet connectors (no network/secrets) plus 32 bounded run records, then per sample calls list, inspect, status, and run history (`limit=20`). Verifies counts, source/target metadata, idle status without warnings, and bounded run history. |
| `BenchmarkOperationsMatrix/events` | 500 events | 10,000 events | `OPERATIONS_EVENTS` | Writes one durable event segment and opens the real daemon event log/subscription manager. Per sample reads `GET /api/v1/events` (bounded limit 100), the same page filtered by `types=job.failure`, `GET /api/v1/events/log`, and `GET /api/v1/events/types`. Verifies head sequence, page size/hasMore, retention floor, log segment/count, and registry. |
| `BenchmarkOperationsMatrix/dataset_explorer` | 100 files | 1,000 files | `OPERATIONS_EXPLORER_FILES` | Generates a base/head commit pair (10 modified CSV files with a schema change), a passing producer job/quality report, pipeline/version/spec evidence, and warms derived indexes. Per sample queries overview, files, changed-files, file preview, profile, history, and quality through the real HTTP handlers. Verifies file/change/page counts, bounded preview rows, bounded profile truncation/schema changes, history, passing quality, and zero job scans/rebuilds. |
| `BenchmarkOperationsMatrix/usage_queries` | 200 jobs | 5,000 jobs | `OPERATIONS_USAGE_JOBS` | Generates terminal jobs across 8 pipelines with persisted usage documents (every 10th job missing usage) and pipeline usage files, then queries `GET /api/v1/usage` and `GET /api/v1/usage?pipeline=usage-pipe-00`. Verifies counts, missing-usage counts, bounded `jobs_returned` (1,000 cap), truncation, filtered pipeline row/live usage. |

All knobs are bounded both ways (positive and at or below the qualification
target); invalid values fail before fixture generation. Sample counts are fixed per
profile (smoke/full: provenance 5/10, deep check 3/3, connectors 3/5, events
5/5, dataset explorer 3/3, usage 3/3) and recorded in `samples_per_op`,
`queries_per_sample`, `requests`, and `total_requests`. Timing is not asserted
inside `go test`; budget configs gate fixture counts/invariants and resource
bounds hard, with timing ceilings soft (smoke/qualification) or
measured-baseline soft plus generous hard envelopes (full).

```sh
export PATH="$HOME/.local/bin:$PATH"
export GOTOOLCHAIN=go1.26.5

# Bounded smoke run of the six operations workloads:
SANDMAN_BENCH_MODE=smoke \
SANDMAN_BENCH_METRICS_FILE=testdata/benchmarks/operations-smoke-b5ebb5a.jsonl \
  go test . -run '^$' -bench '^BenchmarkOperationsMatrix$' -benchtime=1x -count=1 -timeout 3m

# Full-size run (10k revisions, 2k deep-check jobs, 500 connectors,
# 10k events, 1k explorer files, 5k usage jobs):
SANDMAN_BENCH_MODE=full \
SANDMAN_BENCH_METRICS_FILE=testdata/benchmarks/operations-full-b5ebb5a.jsonl \
  go test . -run '^$' -bench '^BenchmarkOperationsMatrix$' -benchtime=1x -count=1 -timeout 8m

# Focused wrapper / bounded qualification gate (includes these workloads):
scripts/benchmarks.sh --mode smoke --bench '^BenchmarkOperationsMatrix$'
make benchmark-qualification
```

### Operations budget profiles and resource limits

Rules for all six sub-benchmarks are present in all three profiles:

- `scripts/benchmark-budgets/smoke.yaml`: smoke sizes; hard fixture counts,
  zero-scan/zero-rebuild/passed-report/page invariants, hard `peak_rss_mb`
  (combined-process bound) and `op_alloc_mb`/wall envelopes; soft `op_ms`,
  latency, allocation, and provenance-build baselines from the 2026-12-21
  smoke capture.
- `scripts/benchmark-budgets/full.yaml`: full qualification sizes; same hard
  invariants and measured-baseline soft ceilings with generous hard envelopes
  (`peak_rss_mb <= 512`, deep check `op_alloc_mb <= 4096`, wall envelopes
  30-120 s).
- `scripts/benchmark-budgets/qualification.yaml` and
  `make benchmark-qualification`: bounded smoke profile covering the
  qualification fixtures, `BenchmarkIndexQuery`, and
  `BenchmarkOperationsMatrix`.

### Reference operations measurement snapshot (2026-12-21)

Captured from a working tree on Linux x86_64; AMD Ryzen Threadripper PRO
5955WX (32 logical CPUs), 436 GiB RAM; Go `go1.26.5`, `/tmp` tmpfs (the
repository ext4 filesystem was 100% full with ~3.5 GiB free, so full-mode
fixtures were captured from the working tree on `/tmp`, not the release ext4
runner). Base HEAD `b5ebb5a` plus uncommitted operations benchmark/budget/doc
changes; one benchmark process per mode,
`-benchtime=1x -count=1`, single-sample observations. Raw JSONL artifacts:
`testdata/benchmarks/operations-smoke-b5ebb5a.jsonl` (6 records) and
`testdata/benchmarks/operations-full-b5ebb5a.jsonl` (6 records). Both smoke and
full qualification target sizes were measured; no full-size values are
extrapolated. `cost_usd` remains an estimate derived from measured wall time ×
the reference `SANDMAN_BENCH_COST_PER_HOUR=0.50` rate (not a provider quote).

Smoke (`SANDMAN_BENCH_MODE=smoke`, 0.40 s total):

| Sub-benchmark | Fixture | `op_ms` | latency p50 / p95 ms | `peak_rss_mb` | `op_alloc_mb` | `cpu_ms` | setup ms | Other |
|---|---|---:|---|---:|---:|---:|---:|---|
| `provenance_indexes` | 200 revisions, 10 requests | 1.501 | 0.245 / 0.354 | 42.19 | 0.177 | 1.69 | 5.26 | build 55.86 ms; index 727,206 B; rebuilds=0 |
| `deep_check` | 100 jobs, 3 requests | 30.824 | 10.227 / 10.227 | 43.27 | 8.088 | 41.42 | 3.05 | 54 checks; 306 nodes / 603 edges; 204 files; violations=0; warnings=101 |
| `connectors` | 25 connectors, 12 requests | 8.908 | 2.901 / 2.901 | 43.33 | 1.568 | 13.69 | 9.71 | 32 run records; runs returned 20 |
| `events` | 500 events, 20 requests | 13.181 | 2.574 / 2.806 | 46.98 | 7.128 | 23.23 | 2.55 | page 100; head_seq=500; 1 segment |
| `dataset_explorer` | 100 files, 21 requests | 32.369 | 11.020 / 11.020 | 46.27 | 6.104 | 42.25 | 3.18 | 10 changed; profile profiled 10, schema changes 10, truncated; preview rows 5 |
| `usage_queries` | 200 jobs / 8 pipelines, 6 requests | 90.953 | 30.601 / 30.601 | 47.59 | 13.852 | 105.71 | 3.15 | missing 20; jobs returned 200; filtered jobs 25/missing 5 |

Full (`SANDMAN_BENCH_MODE=full`, 8.49 s total):

| Sub-benchmark | Fixture | `op_ms` | latency p50 / p95 ms | `peak_rss_mb` | `op_alloc_mb` | `cpu_ms` | setup ms | Other |
|---|---|---:|---|---:|---:|---:|---:|---|
| `provenance_indexes` | 10,000 revisions, 20 requests | 1.470 | 0.129 / 0.151 | 133.59 | 0.340 | 2.57 | 182.30 | build 2,291.8 ms; index 36,357,463 B; rebuilds=0 |
| `deep_check` | 2,000 jobs, 3 requests | 1,711.962 | 571.091 / 571.091 | 149.79 | 983.859 | 3,063.21 | 36.12 | 54 checks; 6,006 nodes / 12,003 edges; 4,004 files; violations=0; warnings=2,001 |
| `connectors` | 500 connectors, 20 requests | 115.568 | 21.976 / 25.409 | 144.31 | 24.153 | 115.54 | 183.73 | 32 run records; runs returned 20 |
| `events` | 10,000 events, 20 requests | 35.345 | 6.567 / 6.735 | 183.77 | 50.718 | 120.64 | 39.86 | page 100; head_seq=10000; 1 segment |
| `dataset_explorer` | 1,000 files, 21 requests | 224.522 | 72.916 / 72.916 | 178.83 | 43.527 | 282.18 | 18.42 | 10 changed; profile profiled 10, schema changes 10, truncated; preview rows 5 |
| `usage_queries` | 5,000 jobs / 8 pipelines, 6 requests | 913.498 | 305.759 / 305.759 | 178.83 | 173.663 | 1,159.97 | 48.78 | missing 500; jobs returned 1,000/truncated; filtered jobs 625/missing 125 |

Caveats and limits:

- Single-sample `/tmp` tmpfs observations on one host, not a clean-runner
  release baseline; `peak_rss_mb` is process-wide `VmHWM` shared across the six
  sub-benchmarks in one process (so later rows can inherit an earlier high
  water mark). Re-capture on the release runner before tightening full budgets.
- Deep check intentionally has warnings for this legacy-shaped fixture
  (100/2,000 `job.bindings_legacy` warnings plus the absent backup schedule
  observation) while reporting `status=passed`, `violations=0`, `complete=true`;
  the Go benchmark and budget invariants gate those fields, not warnings=0.
- Connector fixtures use local parquet declarations only (no network/secret
  resolution) and stop the scheduler before timing. Event fixtures write one
  deterministic segment directly; no append/SSE/subscription workload is
  measured. Dataset explorer warms its derived indexes and measures the
  bounded pages/preview/profile (the profile deliberately truncates at its
  `maxFiles`/schema-comparison bounds). Usage reports use a fixed unfiltered and
  pipeline-filtered query, with the 1,000-row report cap exercised at full
  size.
- `deep_check` allocates ~984 MB cumulatively at 2,000 jobs (cumulative
  allocation delta, not live heap) and takes ~1.7 s per request in the combined
  full run; the full profile keeps a 4,096 MB allocation envelope and 120 s
  wall envelope.

## Transfer qualification fixtures (100 GiB object / 1M small files)

These fixtures exercise the production HTTP streaming transfer path at two
qualification workloads:

- `BenchmarkLargeObjectTransfer`: one generated large object uploaded with
  `client.StreamUpload` into an open commit via
  `PUT /api/v1/commits/{id}/files/{path}` (bounded staging + atomic CAS
  rename), commit finish, then streamed back through
  `GET /api/v1/commits/{id}/files/{path}` while SHA-256 and exact byte count
  are verified end to end.
- `BenchmarkSmallFileTransfer`: a generated tree of small files uploaded
  through the same production HTTP route into the real store, with per-file
  latency, object count, commit/delivery metadata, and cleanup measured
  (`client.CreateRepo`/`StartCommit`/`StreamUpload`/`FinishCommit`,
  `client.GetFile` spot checks).

Both are one-shot (`-benchtime=1x`) and opt-in under Go's `-bench` flag;
`go test .` never runs or creates them. No fixture payload is stored in the
repository or materialized as a 100 GiB source file: content is generated
deterministically from the file/block index while streaming, and process
memory stays bounded independently of object size.

### Sizes, knobs, and commands

| Knob | Smoke default | Full qualification target | Meaning |
|---|---:|---:|---|
| `SANDMAN_BENCH_LARGE_OBJECT_BYTES` | 64 MiB (`67108864`) | 100 GiB (`107374182400`) | Single-object payload bytes |
| `SANDMAN_BENCH_SMALL_FILES` | 1,000 | 1,000,000 | Small files transferred |
| `SANDMAN_BENCH_SMALL_FILE_BYTES` | 256 | 256 | Bytes per small file |
| `SANDMAN_BENCH_SMALL_FILE_COMMIT_FILES` | 100 | 1,000 | Files per batch/repository revision |
| `SANDMAN_BENCH_ALLOW_TMPFS` | unset | unset | Set `1` to override the non-tmpfs requirement for large fixtures (not recommended) |

```sh
export PATH="$HOME/.local/bin:$PATH"
export GOTOOLCHAIN=go1.26.5

# Bounded smoke validation (also part of the default smoke suite):
scripts/benchmarks.sh --mode smoke \
  --bench '^Benchmark(LargeObjectTransfer|SmallFileTransfer)$'

# Bounded deterministic failure/cancellation/backpressure/fairness/cache/
# disk-pressure scenarios (fault injection; no Docker or external disk):
scripts/benchmarks.sh --transfer-faults

# 100 GiB large-object qualification (opt-in; heavy; needs >= 105% of payload
# free on a local non-tmpfs filesystem and a host/time budget for 100 GiB I/O):
SANDMAN_BENCH_MODE=full \
SANDMAN_BENCH_TMPDIR=/path/to/large/local/filesystem \
  scripts/benchmarks.sh --mode full \
  --bench '^BenchmarkLargeObjectTransfer$' \
  --metrics /tmp/sandman-large-object-full.jsonl

# 1M small-file qualification (opt-in; needs ~5 GiB free and >= 1.25M free
# inodes; tmpfs usually has too few inodes, so point SANDMAN_BENCH_TMPDIR at
# ext4/NVMe or another qualified filesystem):
SANDMAN_BENCH_MODE=full \
SANDMAN_BENCH_TMPDIR=/path/to/large/local/filesystem \
  scripts/benchmarks.sh --mode full \
  --bench '^BenchmarkSmallFileTransfer$' \
  --metrics /tmp/sandman-small-files-full.jsonl
```

The full-mode defaults are deliberately **not** part of the default full
benchmark regex: `scripts/benchmarks.sh --mode full` keeps its existing
100k/1M-delivery/10 GiB catalog unless one of these fixtures is selected
explicitly with `--bench` (or run directly with `go test . -run '^$' -bench
'^BenchmarkLargeObjectTransfer$' -benchtime=1x`). Smoke mode includes the
bounded 64 MiB / 1,000-file validation.

### Environment prerequisites

- **Large object (full):** 100 GiB = 107,374,182,400 bytes. The benchmark
  preflights free space as payload + 5% + 256 MiB (113,011,326,976 bytes for
  the full target) and requires a local non-tmpfs filesystem for runs at or
  above 1 GiB (`SANDMAN_BENCH_TMPDIR` selects the filesystem; `b.TempDir()`
  otherwise). No large RAM is required: client and server stream with fixed
  64 KiB/1 MiB buffers. A tmpfs run must be explicitly opted into with
  `SANDMAN_BENCH_ALLOW_TMPFS=1`.
- **Small files (full):** 1,000,000 files × 256 B = 256,000,000 payload bytes
  in 1,000 repository revisions of 1,000 files. Preflight requires roughly
  one filesystem block per object plus metadata/margin (4,880,531,456 bytes
  and 1,262,096 inodes for the full target on a 4 KiB-block filesystem) and
  requires non-tmpfs for runs with >= 100,000 files unless
  `SANDMAN_BENCH_ALLOW_TMPFS=1`. `/tmp` tmpfs commonly caps inodes near 1M, so
  use `SANDMAN_BENCH_TMPDIR` on ext4/NVMe.
- **Common:** Linux for `/proc` peak-RSS/CPU/I/O metrics (`peak_rss_mb` is
  process `VmHWM`; `peak_rss_delta_mb` is the change from before to after the
  measured operation; non-Linux hosts omit procfs counters rather than
  fabricating them), Go `go1.26.5`, and no external network/Docker/Kubernetes.
  Run one fixture per process (or selected with `--bench`) when an isolated
  RSS peak is needed.

Preflight failures happen before any payload is written and report the
required vs available bytes/inodes and the `SANDMAN_BENCH_TMPDIR` hint. The
benchmarks are one-shot and refuse to run without `-benchtime=1x` so an
accidental default `-benchtime` loop cannot create multi-terabyte traffic.

### Metrics, cleanup, and caveats

Reported metrics (in addition to the standard harness fields and the JSONL
schema in "Structured metrics output"):

- **Peak memory:** `peak_rss_mb` (process `VmHWM`),
  `peak_rss_delta_mb` (minus the pre-operation high-water mark), `heap_mb`,
  `op_alloc_mb`.
- **Transfer time:** `op_ms`/`wall_ms`; for the large object `upload_ms`,
  `download_ms`, `transfer_ms`, `start_ms`, `finish_ms`,
  `upload_throughput_mb_s`, `download_throughput_mb_s`,
  `throughput_mb_s`, and `verified_bytes`; for small files `upload_ms`,
  `admin_ms`, `throughput_mb_s`, `files_per_second`, and per-file
  `upload_latency_{p50,p95,p99,max}_ms`.
- **Metadata overhead:** `metadata_files`/`metadata_bytes`/`metadata_mb`
  (all non-CAS files under the state tree: commit records, refs/default
  markers, checkpoints, publication deliveries, operation journals),
  `object_files`/`object_bytes` (CAS payload objects), plus
  `metadata_bytes_per_file` (or `metadata_bytes_per_object` for the large
  object), `metadata_ratio_pct`, `total_state_files`, and
  `total_state_bytes`. `staging_residue_files`/`staging_residue_bytes` must be
  0 after a successful transfer; a non-zero residue fails the benchmark.
- **Cleanup:** each iteration removes its generated state tree while the timer
  is stopped and reports `cleanup_ms` and verified `cleanup_remaining_bytes`
  (0). `SANDMAN_BENCH_TMPDIR`/`b.TempDir()` cleanup is also registered as a
  fallback for failed runs.

### Reference transfer smoke evidence snapshot (2026-12-21)

Observed bounded smoke validation (2026-12-21, single sample, repository
revision `e9b85f399f6c514eae0f0c45095cf317675c0f8f`; AMD Ryzen Threadripper
PRO 5955WX 16-Cores / 32 logical CPUs, 436 GiB RAM, Linux x86_64, Go `1.26.5`
via `GOTOOLCHAIN=go1.26.5`, `/tmp` tmpfs 219 GiB with 1,048,576 inodes):

```sh
GOTOOLCHAIN=go1.26.5 \
SANDMAN_BENCH_METRICS_FILE=/tmp/transfer-smoke.jsonl \
  go test . -run '^$' \
  -bench '^Benchmark(LargeObjectTransfer|SmallFileTransfer)$' \
  -benchtime=1x -count=1 -benchmem
```

| Metric | Large object smoke (64 MiB) | Small files smoke (1,000 × 256 B) |
|---|---:|---:|
| `op_ms` | 125.7 | 473.8 |
| `upload_ms` / `download_ms` | 75.9 / 46.1 | 440.3 upload + 30.9 admin |
| `upload_throughput_mb_s` / `download_throughput_mb_s` | 843.5 / 1,388.5 | — |
| `throughput_mb_s` / `files_per_second` | 509.3 / — | 0.515 / 2,110.8 |
| `upload_latency_p50/p95/p99/max_ms` | — | 0.416 / 0.662 / 0.842 / 1.275 |
| `peak_rss_mb` / `peak_rss_delta_mb` | 25.6 / 4.9 | 27.5 / 3.2 |
| `op_alloc_mb` / `heap_mb` | 1.68 / 3.03 | 100.49 / 3.09 |
| `object_files` / `object_bytes` | 1 / 67,108,864 | 1,000 / 256,000 |
| `metadata_files` / `metadata_bytes` | 9 / 2,133 | 45 / 361,519 |
| `metadata_bytes_per_file` (or `_per_object`) | 2,133 | 361.5 |
| `metadata_ratio_pct` | 0.00318 | 141.22 |
| `cleanup_ms` / `staging_residue_files` | 10.8 / 0 | 46.7 / 0 |
| `verified_bytes` | 67,108,864 | 4,864 across 19 samples |

Both runs reported `disk_write_bytes=0` (tmpfs), `setup_ms` 1.28/1.25, no
staging residue, and cleanup remaining bytes 0. This smoke table is a single
tmpfs sample for fixture validation and must not be cited as a 100 GiB or
1M-file result. The full-size fixtures are opt-in and their provenance must
record host, Linux version, Go toolchain, base commit, filesystem type/free
bytes/inodes, `SANDMAN_BENCH_TMPDIR`, and exact knobs alongside the JSONL
artifact; the deterministic fixture definition is fully captured by
`payload_bytes`/`files`/`batches` in the metrics.

Caveats and limits:

- **Generated streamed source.** The large-object source is generated on the
  fly, not read from a physical file, so local source-disk read throughput is
  excluded while loopback HTTP, server staging, CAS persistence, commit
  metadata, and streaming download are measured. On tmpfs `disk_write_bytes`
  is 0; use `write_syscall_bytes`/`read_syscall_bytes` and a real filesystem
  for storage-bound qualification.
- **Client download cap.** The benchmark download uses a raw streaming HTTP
  GET against the production file route because `client.FetchFileTo` retains
  a 1 GiB client-side response cap (`maxFetchBytes`); this is a documented
  caveat of the current streaming client surface, not hidden by the fixture.
- **Small-file batching.** Each batch of `SANDMAN_BENCH_SMALL_FILE_COMMIT_FILES`
  files is written into its own repository/revision to keep the 1M-file fixture
  tractable and avoid cross-revision view/checkpoint amplification. The
  single-revision "all 1M files in one commit" CLI path has an O(N²) open-commit
  JSON rewrite per file and is not exercised by the full default; treat that
  case as a separate metadata-scaling risk, not as covered by this fixture.
- **In-process loopback and single sample.** The daemon and client run in one
  process over loopback HTTP; there is no NIC/network latency and `peak_rss_mb`
  is process-wide (`VmHWM`), so run each fixture in isolation for an isolated
  peak. Full-sized runs are expensive; record page-cache state and free space,
  and do not compare tmpfs smoke numbers directly to full ext4/NVMe runs.

### Unrun full-scale qualification and follow-up architecture choices

**Measured:** only the bounded 64 MiB large-object and 1,000-file smoke
fixtures plus the deterministic fault scenarios below. **Not run:** the full
100 GiB `BenchmarkLargeObjectTransfer` (107,374,182,400 bytes) and 1,000,000
file `BenchmarkSmallFileTransfer` qualification runs; the full 50 GiB / 8 GiB
cgroup worker-streaming qualification in
[`streaming-transfer.md`](streaming-transfer.md); and real WAN, packet-loss,
TCP-reset, or host disk-full runs. No full-scale throughput, RSS, storage
overhead, or cleanup numbers are claimed here.

On the 2026-12-21 measurement host, full-mode preflight was probed and failed
before writing payload as designed:

- Large object (100 GiB) preflight: `/tmp` tmpfs had 231,921,180,672 free
  bytes and 1,037,169 free inodes; it requires a non-tmpfs filesystem with at
  least 113,011,326,976 free bytes and 1,024 free inodes.
- Small files (1,000,000 files) preflight: `/tmp` tmpfs had 231,919,300,608
  free bytes and 1,037,066 free inodes; it requires a non-tmpfs filesystem
  with at least 4,880,531,456 free bytes and 1,262,096 free inodes. The
  default `/tmp` tmpfs inode ceiling (1,048,576) is below the small-file full
  requirement even though it has ample bytes.

Follow-up architecture choices (not implemented in this change; transfer
versus locality tradeoffs and decision gates are recorded in
[ADR 0014](../adr/0014-transfer-and-locality-decision.md)):

- **Dedicated qualification runner and filesystem.** Run full fixtures on a
  local ext4/NVMe host with recorded free bytes/inodes, `SANDMAN_BENCH_TMPDIR`,
  page-cache state, and exact knobs; keep the non-tmpfs preflight and do not
  qualify full runs through `SANDMAN_BENCH_ALLOW_TMPFS=1`.
- **Optional source-backed large object.** The generated source streams
  deterministically without a checked-in payload but excludes source-device
  reads. If storage-bound qualification is needed, add an opt-in generated
  disk-backed source with its own setup timing and manifest digest, keeping
  setup excluded from `op_ms` and provenance recorded.
- **Client streaming sink before 100 GiB client claims.** The benchmark
  download uses a raw HTTP GET because `client.FetchFileTo` currently caps
  client-side responses at 1 GiB (`maxFetchBytes`). Add or raise the streaming
  client sink and qualify it separately before claiming client-level 100 GiB
  qualification.
- **Keep batching and metadata-scaling separate.** Batches of
  `SANDMAN_BENCH_SMALL_FILE_COMMIT_FILES` per repository/revision are what make
  the 1M-file fixture tractable; qualify the single-revision open-commit JSON
  rewrite path with a separate metadata-scaling benchmark rather than folding
  it into this fixture.
- **Keep fault scopes distinct.** Loopback/in-process fault shims are the
  bounded CI evidence; real ENOSPC/disk-full, multi-host WAN faults, and
  enforced-cgroup container memory should be separate opt-in qualification
  harnesses with their own provenance, not default-test shims.
- **Record full artifacts before budgets.** After the full runs, check in the
  JSONL artifacts and provenance under `testdata/benchmarks/` and record
  baselines/history; do not derive budgets from tmpfs smoke numbers.

### Transfer failure, cancellation, backpressure, fairness, and recovery scenarios

The bounded scenarios in `transfer_qualification_fault_test.go` extend the
transfer qualification fixtures to failure and adverse conditions. They run
in the default `go test .` suite and through the benchmark script; they do not
replace the opt-in 100 GiB / 1M-file size benchmarks or a real WAN / real
disk-full qualification.

| Scenario | Fault injection | Observed result (asserted by the test) |
|---|---|---|
| Worker interruption (graceful drain) | A streaming worker `/exec` download is held mid-part; the worker drain mark starts before release. | In-flight transfer stays tracked (`inFlight=1`), new work is rejected `503` with `worker_draining`, then the original request completes with exact bytes and one verified cache entry. |
| Worker interruption (abrupt) | The input download context is canceled after a partial part is written. | Materialization returns a context error, leaves no destination/temp/cache residue, and a retry materializes and caches the exact content. |
| Slow network | A production `StreamUpload` is throttled with `MaxBytesPerSecond` and its progress callback holds the body mid-stream. | Fast upload/read operations complete while the slow transfer is staged; progress is monotonic, exact bytes/SHA-256 round-trip, and staging is empty when done. |
| Backpressure | A gated request body blocks the streaming upload source; a gated response writer blocks the streaming download sink after the first chunk. | Handlers stay blocked without buffering the whole object; upload reads stay <=64 KiB, download writes stay <=64 KiB, partial staging exists only while in flight, and release resumes exact content. |
| Fairness | One 192 KiB upload is held blocked while 12 uploads and 4 downloads run concurrently on the same daemon/commit. | All fast transfers complete while the stalled upload remains blocked; after release the stalled upload completes, all contents verify, and the commit has all 14 operations (no lost updates/starvation). |
| Cancellation | (a) HTTP upload context canceled after a partial body; (b) resumable chunk returns `context.Canceled` mid-body; (c) download context canceled after a 1 KiB prefix. | (a) staging is removed, no commit op is written, and retry succeeds; (b) offset/part roll back to the prior chunk, resume completes with one op; (c) the post-cancel full download remains exact. |
| Cache reclamation | Deterministic clock advances on a 96 KiB cache holding three 32 KiB objects; reopen with a stale `.tmp-*`; cache `objects/` made unavailable during materialization. | LRU payload is evicted (`entries=3`, `bytes=98304`, `evictions=1`, `evicted_bytes=32768`), evicted `cacheRef` reports missing and full reshipping restores it, stale temp is removed on reopen, and a cache write fault never fails worker materialization or corrupts scratch. |
| Disk-pressure recovery | Real committed state, old job scratch, unreferenced CAS blob, and active upload staging are evaluated at warning/critical thresholds; a reclaim failure is injected; storage recovers below resume. | Warning reclaim deletes old scratch + 1 unreferenced blob while preserving committed/referenced data, job record, and active staging; critical pauses admission with structured evidence; the fault increments failures without deleting protected state; recovery returns `normal`, resumes admission, and a fresh streaming store transfer succeeds. |

Commands and prerequisites:

```sh
# Bounded deterministic scenarios (default toolchain/no Docker/no network):
scripts/benchmarks.sh --transfer-faults
# Equivalent direct command:
CGO_ENABLED=0 go test -count=1 -run '^TestTransferQualification' -timeout 5m -v .

# Focused single scenario, e.g. cancellation:
CGO_ENABLED=0 go test -count=1 -run '^TestTransferQualificationCancellation$' -v .
```

Observed bounded run (2026-12-21, revision `e9b85f3`; AMD Ryzen Threadripper
PRO 5955WX 16-Cores, Linux x86_64, Go 1.26.5 via `GOTOOLCHAIN=go1.26.5`, one
sample; equivalent direct command
`CGO_ENABLED=0 go test -count=1 -run '^TestTransferQualification' -timeout 5m -v .`):
all `TestTransferQualification*` tests passed in `0.353s` wall (`ok sandman
0.353s`). Selected observed test results from that run:

- worker drain: `in-flight bytes=65536 output_bytes=65536 cache_entries=1 new_work_status=503`
- worker interruption: `destination_residue=0 cache_temp_residue=0 retry_bytes=65536 cache_entries=1`
- slow network: `payload_bytes=24576 rate_bytes_s=98304 elapsed=251ms fast_ops=1ms staged_during_stall=4044 progress_samples=5234`
- backpressure: upload `staged_bytes=32768 max_read_buffer=65536 payload_bytes=262144 handlers_blocked=1`, download `max_write_chunk=65536 writes=9 payload_bytes=524288 handlers_blocked=1`
- fairness: `fast_uploads=12 fast_downloads=4 fast_elapsed=4ms commit_ops=14`
- cancellation: `staging_residue=0 commit_ops_before_retry=0 retry_bytes=131072`; chunk rollback `rolled_back_offset=8192 chunks=1 resumed_bytes=24576 commit_ops=1`; download cancellation `prefix_bytes=1024 post_cancel_bytes=524288 state_residue=0`
- cache reclamation: `entries=3 bytes=98304 evictions=1 evicted_bytes=32768 reshipped=true stale_temps_reclaimed=1 cache_fault_nonfatal=true`
- disk-pressure recovery: `warning_removed=2 warning_bytes=16414 streaming_failures=1 recovery_state=normal post_recovery_transfer_bytes=16384`

Caveats and limits:

- **Bounded in-process/loopback faults.** Slow-network, backpressure, drain,
  and cancellation scenarios use deterministic gates, rate limiting, and
  context cancellation over loopback HTTP; they do not simulate packet loss,
  DNS failure, TCP resets, or a multi-host WAN. Those remain manual/soak
  qualification work.
- **Filesystem faults are unprivileged shims.** The cache write fault uses
  the existing fault harness (`UnavailableDir`) and disk-pressure capacity is
  injected via `storageHealthFn`; real ENOSPC on a full volume is not created
  by the default test. The retention/GC deletion path itself runs against
  real state directories and verifies protected transfer state survives.
- **Scenario scale.** Payloads are 8-512 KiB and cache limits are tens of
  KiB so the whole set is bounded to a few seconds and suitable for default
  CI. The opt-in full-size transfer benchmarks remain the source for
  100 GiB / 1M-file throughput, RSS, and storage-overhead measurements and
  require the filesystem/host provenance listed in the section above.
- **No production behavior changes.** These scenarios pin the existing
  streaming, worker, cache, and disk-pressure contracts; they are
  qualification evidence, not a new runtime tuning or threshold claim.

## Risks and follow-up notes

- **Trigger recovery is superlinear in unresolved records.** The scaling
  table above shows the startup hook calls `retryTriggerDeliveries` once per
  pending record and each call re-lists/sorts/decodes the trigger pending
  directory for that pipeline, so 10,000 unresolved deliveries took ~68 s and
  ~21 GB of cumulative allocations in the full baseline on ext4. Spreading records
  across distinct pipelines (the default) only reduces per-pipeline decoding;
  the directory scan still scales with the total pending file count. A
  follow-up should load/index pending deliveries once per reconcile or per
  pipeline. `SANDMAN_BENCH_TRIGGER_SPREAD=1` reproduces the single-pipeline
  burst shape, which is worse.
- **Full retention fixture is heavy.** 1M terminal job directories consume
  roughly 3M inodes and several GB on the filesystem. Use
  `SANDMAN_BENCH_TMPDIR` (or the script) on a filesystem with enough inodes
  and space; smoke mode is the CI default.
- **Mutating benchmarks require `-benchtime=1x`.** Retention deletes its
  fixture, and concurrent publication is a one-shot wave; the script always
  passes `-benchtime=1x`.
- **Baseline variance.** One-shot wall-clock and RSS values vary with host
  load, page cache state, and filesystem; thresholds should be reviewed on the
  release runner rather than copied from this single sample.

## Optimization investigation archive

The detailed temporary investigation notes for the 2026-12-17 index/scan pass
and the 2026-12-18 storage/CAS/transfer pass are preserved in the frozen
engineering archive at
[`optimization-investigations-2026-12-18.md`](../audits/archive/benchmarks/optimization-investigations-2026-12-18.md).
Their sanitized before/after measurement tables and provenance caveats remain
in [`benchmark-baselines.md`](benchmark-baselines.md).
