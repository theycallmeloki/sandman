# Operational benchmarks

This document describes the reproducible benchmark harnesses for operational
trust (sandman-q9y.2.9), concurrent publication (sandman-q9y.2.10), and durable
backfill record metadata scaling (M6 B9, sandman-9j9.2.23). They are Go
`Benchmark*` functions in the root `sandman` package, so a routine
`go test .` never runs them: they only execute when `-bench` is passed. All
fixtures are generated deterministically from integer indices into a temporary
directory; no large state is checked in.

## Quick start

```sh
# Smoke suite (CI/developer default; bounded fixtures, a few seconds):
scripts/benchmarks.sh

# Focused concurrent-publication run (post-A9 baseline):
scripts/benchmarks.sh --focused

# Full release-review suite (100k jobs/commits, 1M deliveries/retention dirs,
# 10k unresolved trigger deliveries):
scripts/benchmarks.sh --mode full

# Equivalent direct commands (always pass -benchtime=1x: several benchmarks
# are one-shot/mutating or have large generated fixtures):
export PATH="$HOME/.local/bin:$PATH"
export GOTOOLCHAIN=go1.26.5
SANDMAN_BENCH_MODE=smoke \
  go test . -run '^$' \
  -bench '^Benchmark(ColdDaemonStartup|PublicationRecovery|RepositoryStartup|TriggerRecovery|BackupWithCAS|RetentionSweep|ConcurrentPublication)$' \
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

## Recorded baseline (measured 2026-12-15)

Host and toolchain:

- Linux `miladyos-r42` 7.3.0-1004-oem, x86_64; AMD Ryzen Threadripper PRO
  5955WX 16-Cores (32 logical CPUs); 436 GiB RAM.
- Go `go1.26.5 linux/amd64` (`GOTOOLCHAIN=go1.26.5`).
- Repository HEAD `ef6158b` (A9 locking landed earlier in `c839d06`).
- Full fixtures used a temporary root on the repository filesystem
  (`/dev/nvme0n1p2`, ext4, 53 GiB free, ~30M free inodes); smoke fixtures used
  `/tmp` (tmpfs). Single-run `-benchtime=1x`; numbers are one sample, not a
  statistical distribution.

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
The second attempt on the repository ext4 filesystem (`/dev/nvme0n1p2`, ~53
GiB free, ~30M free inodes) ran ~9 minutes without completing the 1M-dir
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

## Concurrent publication baseline (post-A9, current HEAD)

The current baseline is **post-A9**: commit `c839d06` ("fix(publication):
scope locks by commit and branch") is already in this checkout. No claim is
made that the numbers below predate that change.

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

## Backfill record metadata scaling (M6 B9)

`sandman-9j9.2.23` measures the current full-record metadata layout before the
`sandman-9j9.2.24` redesign. The production paths under test are
`loadBackfill`/`saveBackfill`/`updateBackfill`, `normalizeBackfillRecord`,
`backfillActiveCount`/`backfillPendingCount`/`backfillHasFailure`/
`backfillNextPending`, `reconcileBackfillItems`, and the coordinator's
`dispatchBackfillItem`/`runBackfill` rewrite pattern in `backfill_exec.go`.
No production code is changed by this benchmark.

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

The fixture is one deterministic schema-version-2 durable backfill record:
one frozen pipeline snapshot and one `src/master` historical input binding per
item (embedded in each item, as production records store it), item 0 `running`
with a durable `jobs/<id>/job.json`, and the remaining items `pending`. The
record is written once with `saveBackfill` before timing; fixture setup time is
reported as `setup_ms` and excluded from `op_ms`. The resulting pretty-printed
JSON records are 0.191 MB (100 items), 1.89 MB (1,000), 18.88 MB (10,000), and
188.8 MB (100,000) — about 1,980 bytes per item. `op_ms` is wall time per
operation, `op_alloc_mb` is the harness's Go `TotalAlloc` allocation delta per
operation (cumulative allocation including garbage, not live heap), and
standard Go `B/op`/`allocs/op` are also emitted. `peak_rss_mb` is the
process-wide `VmHWM` high-water mark and can carry over between sub-benchmarks.

| Sub-benchmark | Production work measured | Logical item visits | Per-operation complexity |
|---|---|---|---|
| `load_decode` | `loadBackfill`: `os.ReadFile` + `json.Unmarshal` + migration/normalize (provenance and progress loops) | 3N (decode, provenance, progress) | O(N) time, O(N) heap allocation, full record read |
| `state_scan` | Production state predicates over an already-loaded in-memory record: `backfillActiveCount`, `backfillPendingCount`, `backfillHasFailure`, `backfillNextPending` | 3N + 2 (active/pending/failure scan N each; `nextPending` stops at index 1) | O(N) CPU, no I/O, no item allocation |
| `reconcile_pass` | `reconcileBackfillItems`: full load/scan plus one durable job record lookup for the running item; no terminal outcome, so no rewrite | 4N + 1 job lookup | O(N) read/decode/scan; a settling item adds the full `updateBackfill` rewrite below (7N+1) |
| `update_item_write` | `updateBackfill`: full load + mutate one item + `saveBackfill` (`MarshalIndent`, normalize, write `.tmp`, atomic rename) + returned-record item slice copy | 7N + 1 (load 3N, mutate 1, encode/normalize 3N, copy N) | O(N) time and allocation, full O(record) write per single-item progress |
| `lifecycle_updates_sample` | Sequential single-item progress updates (one full load-modify-save per item); 100 items runs all 100 updates, larger sizes run a bounded sample (10 updates at 1k/10k, 3 at 100k) | M × (7N + 1) for M updates | Full lifecycle with M=N is Θ(N²) item visits, allocation and disk writes |

These visit counts are derived from the current production loops, not runtime
instrumentation. `projected_full_ms` / `projected_full_visits` in the
lifecycle output multiply the measured per-update cost by N; they are
extrapolations for sizes above 100 where only a sample was measured.

### Recorded baseline (measured 2026-12-17)

Host and toolchain:

- Linux `miladyos-r42` 7.3.0-1004-oem, x86_64; AMD Ryzen Threadripper PRO
  5955WX (32 logical CPUs); 436 GiB RAM.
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

Comparison with the B9 audit expectation:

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

### Caveats

- The fixture is a single backfill record on tmpfs (`/tmp`). Ext4/journaled
  storage will make full-record writes slower, and `saveBackfill` writes a
  temporary full copy before rename, so transient disk space is up to ~2× the
  record size. `listBackfills`/multi-record scans, backup/restore, and actual
  job spawning are not part of this benchmark.
- The fixture has one pipeline snapshot per item and one input binding; real
  records with multiple pipelines/bindings or resource-heavy transforms may
  have larger per-item JSON, while very minimal pipelines may be smaller. Disk
  sizes are the actual pretty-printed record sizes written by `saveBackfill`,
  not block allocation.
- `state_scan` is in-memory (no load) and its sub-millisecond timings are
  noisy at small sizes; its allocation is fixed benchmark/runtime overhead.
  `reconcile_pass` has no terminal outcome; settling a terminal job adds one
  full `updateBackfill` write (captured by `update_item_write`).
- `-benchtime=1x` makes every sample a one-shot operation (`b.N=1`), so
  medians over `-count=3` show run-to-run variance, page-cache state and host
  load; 100k lifecycle has only 3 measured updates per sample. `peak_rss_mb`
  is process-wide and is dominated by later/large sub-benchmarks in the same
  run (100k `heap_mb` reached ~1 GB, `peak_rss_mb` ~2.1 GB during lifecycle).

### Recommendations for sandman-9j9.2.24

1. **Separate immutable plan chunks from mutable progress.** Persist immutable
   frozen items/snapshots in bounded chunks (e.g., per pipeline or fixed-size
   chunk files) and mutable per-item progress separately, keyed by item
   index/id. Load/decode only the chunk or progress shard needed; single-item
   progress should be O(1) or O(chunk), not O(total items).
2. **Stop rewriting the whole record per transition.** Use per-item/per-chunk
   progress files or an append-only progress journal with atomic checkpointing
   so pending→dispatching→running→terminal and reconcile updates touch only the
   changed entries; preserve the existing durable job-id-before-job-record
   invariant and atomic rename/crash recovery guarantees.
3. **Index/cursor coordinator state.** Track pending/active counts, the next
   pending cursor, running job ids, and failure flag in the progress header or
   derive them from a small mutable index so `runBackfill`,
   `reconcileBackfillItems`, `backfillNextPending`, `backfillActiveCount`, and
   `dispatchBackfillItem` do not repeatedly load/scan all items. Avoid
   duplicate `FrozenPipeline` storage per item by referencing the snapshot
   table.
4. **Re-run this harness as the acceptance gate** at 100/1k/10k (and opt-in
   100k) to show single-item update/reconcile no longer grows with total item
   count and the full lifecycle becomes linear in N; set generous regression
   thresholds only after the redesign's measured baseline on the release
   runner.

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
