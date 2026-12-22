# Benchmark baseline history report

Generated deterministically by `scripts/benchmark-history.sh report` from checked-in provenance and metrics JSONL artifacts. No generated timestamp is embedded; entry order is captured_at ascending, then entry id.

## Inventory

| Entry | Release | Commit | Profile | Label | Captured at | Records | Artifact | sha256 |
|---|---|---|---|---|---|---:|---|---|
| `v0.3.25-73b557c-smoke` | `v0.3.25` | `73b557c09ebf494027b2d025b3bd196b109ea2f1` | `smoke` | `smoke` | `2026-12-17T10:24:03.020779176Z..2026-12-17T10:24:10.50364362Z` | 35 | `metrics.jsonl` | `7901afcfa1312256e9ff78a8eb00d19570b92b765b8a93e16321734ea448880b` |
| `v0.3.25-73b557c-full` | `v0.3.25` | `73b557c09ebf494027b2d025b3bd196b109ea2f1` | `full` | `full` | `2026-12-17T10:25:06.028948051Z..2026-12-17T10:54:28.610940615Z` | 37 | `metrics.jsonl` | `974ec527fa077c3917ec72b24e34a2fee60b40112e502668370e928f955ee5f6` |
| `v0.3.25-73b557c-override-publication-recovery-100k` | `v0.3.25` | `73b557c09ebf494027b2d025b3bd196b109ea2f1` | `smoke` | `override-publication-recovery-100k` | `2026-12-17T10:54:35.66884923Z` | 1 | `metrics.jsonl` | `49c18f48967a2809a76941350d0324b19f64077278515eb3a8c2705cfb82305a` |
| `v0.3.25-73b557c-override-retention-100k` | `v0.3.25` | `73b557c09ebf494027b2d025b3bd196b109ea2f1` | `smoke` | `override-retention-100k` | `2026-12-17T10:54:47.7863999Z` | 1 | `metrics.jsonl` | `74071d7aaabf35c21a704d2a9dbc3e48d15c259df8e1a99e2cfb71c3b3daa183` |

## Entry `v0.3.25-73b557c-smoke`

- **Release:** `v0.3.25`
- **Commit:** `73b557c09ebf494027b2d025b3bd196b109ea2f1`
- **Profile:** `smoke`
- **Label:** `smoke`
- **Captured at:** `2026-12-17T10:24:03.020779176Z..2026-12-17T10:24:10.50364362Z`
- **Host:** benchmark-host Linux 7.3.0-1004-oem x86_64; AMD Ryzen Threadripper PRO 5955WX 16-Cores (32 logical CPUs); 436 GiB RAM
- **Toolchain:** go1.26.5 linux/amd64 (GOTOOLCHAIN=go1.26.5)
- **Purpose:** M6 smoke baseline capture for release v0.3.25 (commit 73b557c), starting point for regression budgets
- **Artifact:** `metrics.jsonl` (35 records, sha256 `7901afcfa1312256e9ff78a8eb00d19570b92b765b8a93e16321734ea448880b`)
- **Sources:**
  - `testdata/benchmarks/smoke-73b557c.jsonl`
- **Caveats:**
  - Base HEAD 73b557c09ebf494027b2d025b3bd196b109ea2f1 (v0.3.25) in a shared M6 worktree with uncommitted sibling edits at capture time (backfill_exec.go, backfill_frozen.go, backfill_scaling_bench_test.go, client/sideeffects.go, datum_engine.go, docs); the benchmark binary was built from that working tree, not bare 73b557c.
  - Raw metrics copied unmodified from testdata/benchmarks/smoke-73b557c.jsonl; see docs/contributing/benchmark-baselines.md for scenario definitions and per-scenario caveats.
  - One-shot -benchtime=1x -count=1 samples in a combined smoke process; peak_rss_mb is the shared process-wide VmHWM high-water mark (230.83 MB) and carries across scenarios.
  - Smoke fixtures ran on /tmp tmpfs; disk_write_bytes may be 0 from writeback accounting. Single-sample timings are host and load dependent.
  - Later optimization passes changed some benchmark harnesses (for example BackfillScaling chunked layout); compare only matching fixtures/profiles and do not directly compare pre-chunked records to post-chunked runs.

### Baseline metrics (medians across records)

| Benchmark | Records | op_ms | peak_rss_mb | latency_p95_ms | cpu_ms | op_alloc_mb | files_per_second | throughput_ops_per_s | throughput_mb_s | archive_mb_s |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| `BenchmarkBackfillPlanning` | 1 | 49.1095 | 230.828 | - | 56.555 | 5.69493 | - | - | - | - |
| `BenchmarkBackfillScaling/items=100/lifecycle_updates_sample` | 1 | 417.94 | 18.7891 | - | 489.207 | 118.318 | - | - | - | - |
| `BenchmarkBackfillScaling/items=100/load_decode` | 1 | 1.86145 | 15.7852 | - | 2.013 | 0.48864 | - | - | - | - |
| `BenchmarkBackfillScaling/items=100/reconcile_pass` | 1 | 2.90016 | 15.707 | - | 3.214 | 0.606812 | - | - | - | - |
| `BenchmarkBackfillScaling/items=100/state_scan` | 1 | 0.00277 | 15.3633 | - | 0.138 | 0.00786591 | - | - | - | - |
| `BenchmarkBackfillScaling/items=100/update_item_write` | 1 | 4.25254 | 16.5195 | - | 4.356 | 1.16337 | - | - | - | - |
| `BenchmarkBackfillScaling/items=1000/lifecycle_updates_sample` | 1 | 312.627 | 36.7969 | - | 361.261 | 124.517 | - | - | - | - |
| `BenchmarkBackfillScaling/items=1000/load_decode` | 1 | 22.6405 | 25.2656 | - | 25.97 | 4.84948 | - | - | - | - |
| `BenchmarkBackfillScaling/items=1000/reconcile_pass` | 1 | 25.7491 | 25.2656 | - | 29.449 | 4.85147 | - | - | - | - |
| `BenchmarkBackfillScaling/items=1000/state_scan` | 1 | 0.029521 | 25.2656 | - | 0.139 | 0.00786591 | - | - | - | - |
| `BenchmarkBackfillScaling/items=1000/update_item_write` | 1 | 39.115 | 30.5547 | - | 45.182 | 12.8529 | - | - | - | - |
| `BenchmarkBackfillScaling/items=10000/lifecycle_updates_sample` | 1 | 2987.16 | 230.828 | - | 3433.22 | 1210.05 | - | - | - | - |
| `BenchmarkBackfillScaling/items=10000/load_decode` | 1 | 192.094 | 111.902 | - | 211.733 | 52.5566 | - | - | - | - |
| `BenchmarkBackfillScaling/items=10000/reconcile_pass` | 1 | 182.953 | 108.617 | - | 203.866 | 52.5533 | - | - | - | - |
| `BenchmarkBackfillScaling/items=10000/state_scan` | 1 | 0.360721 | 108.617 | - | 1.171 | 0.00786591 | - | - | - | - |
| `BenchmarkBackfillScaling/items=10000/update_item_write` | 1 | 307.168 | 141.82 | - | 345.66 | 124.21 | - | - | - | - |
| `BenchmarkBackupUnderLoad` | 1 | 21.5767 | 230.828 | - | 28.502 | 3.00854 | - | - | - | 2.50901 |
| `BenchmarkBackupWithCAS` | 1 | 21.7686 | 230.828 | - | 22.197 | 2.75597 | - | - | - | - |
| `BenchmarkColdDaemonStartup` | 1 | 122.583 | 230.828 | - | 143.176 | 26.6751 | - | - | - | - |
| `BenchmarkConcurrentPublication` | 1 | 54.3987 | 230.828 | 39.2265 | 154.833 | 11.4484 | - | 588.249 | - | - |
| `BenchmarkConcurrentPublicationScale/publishers=32` | 1 | 47.9972 | 230.828 | 32.5696 | 126.357 | 9.63126 | - | 666.706 | - | - |
| `BenchmarkDashboardQueries` | 1 | 12.7431 | 230.828 | 5.3969 | 95.044 | 10.2987 | - | - | - | - |
| `BenchmarkDirectoryIngestion` | 1 | 62.5178 | 230.828 | - | 94.595 | 40.1062 | 15995.4 | - | 3.90514 | - |
| `BenchmarkHistoricalJobLookup/inspect_by_id` | 1 | 1.89582 | 230.828 | 0.047381 | 2.019 | 0.493217 | - | 26373.9 | - | - |
| `BenchmarkHistoricalJobLookup/inspect_by_output_commit` | 1 | 2.05387 | 230.828 | 0.051152 | 3.28 | 0.504745 | - | 24344.3 | - | - |
| `BenchmarkHistoricalJobLookup/list_history_page` | 1 | 74.6942 | 230.828 | 2.04025 | 89.14 | 13.4858 | - | 669.396 | - | - |
| `BenchmarkHistoricalJobLookup/query_by_output_commit` | 1 | 8.14737 | 230.828 | 0.236197 | 8.826 | 0.647865 | - | 6136.95 | - | - |
| `BenchmarkHistoricalJobLookup/query_success_page` | 1 | 81.7334 | 230.828 | 2.03582 | 93.884 | 14.3632 | - | 611.745 | - | - |
| `BenchmarkPublicationRecovery` | 1 | 79.0804 | 230.828 | - | 87.192 | 8.96653 | - | - | - | - |
| `BenchmarkRepositoryStartup` | 1 | 33.8407 | 230.828 | - | 39.011 | 4.02876 | - | - | - | - |
| `BenchmarkRetentionSweep` | 1 | 79.0213 | 230.828 | - | 57.827 | 6.97392 | - | - | - | - |
| `BenchmarkTriggerRecovery/unresolved_0` | 1 | 0.021571 | 230.828 | - | 0.121 | 0.0230179 | - | - | - | - |
| `BenchmarkTriggerRecovery/unresolved_10` | 1 | 0.797514 | 230.828 | - | 0.893 | 0.104004 | - | - | - | - |
| `BenchmarkTriggerRecovery/unresolved_100` | 1 | 10.7604 | 230.828 | - | 10.926 | 2.36971 | - | - | - | - |
| `BenchmarkWorkerInputTransfer` | 1 | 221.926 | 230.828 | 56.2288 | 268.239 | 158.203 | - | - | 72.0961 | - |

## Entry `v0.3.25-73b557c-full`

- **Release:** `v0.3.25`
- **Commit:** `73b557c09ebf494027b2d025b3bd196b109ea2f1`
- **Profile:** `full`
- **Label:** `full`
- **Captured at:** `2026-12-17T10:25:06.028948051Z..2026-12-17T10:54:28.610940615Z`
- **Host:** benchmark-host Linux 7.3.0-1004-oem x86_64; AMD Ryzen Threadripper PRO 5955WX 16-Cores (32 logical CPUs); 436 GiB RAM
- **Toolchain:** go1.26.5 linux/amd64 (GOTOOLCHAIN=go1.26.5)
- **Purpose:** M6 full-scale release qualification baseline capture for release v0.3.25 (commit 73b557c)
- **Artifact:** `metrics.jsonl` (37 records, sha256 `974ec527fa077c3917ec72b24e34a2fee60b40112e502668370e928f955ee5f6`)
- **Sources:**
  - `testdata/benchmarks/backfill-planning-full-73b557c.jsonl`
  - `testdata/benchmarks/backfill-scaling-full-73b557c.jsonl`
  - `testdata/benchmarks/backup-under-load-full-73b557c.jsonl`
  - `testdata/benchmarks/backup-with-cas-full-73b557c.jsonl`
  - `testdata/benchmarks/cold-daemon-startup-full-73b557c.jsonl`
  - `testdata/benchmarks/dashboard-queries-full-73b557c.jsonl`
  - `testdata/benchmarks/directory-ingestion-full-73b557c.jsonl`
  - `testdata/benchmarks/historical-job-lookup-full-73b557c.jsonl`
  - `testdata/benchmarks/publication-recovery-full-73b557c.jsonl`
  - `testdata/benchmarks/publication-scale-full-73b557c.jsonl`
  - `testdata/benchmarks/repository-startup-full-73b557c.jsonl`
  - `testdata/benchmarks/worker-input-transfer-full-73b557c.jsonl`
- **Caveats:**
  - Base HEAD 73b557c09ebf494027b2d025b3bd196b109ea2f1 (v0.3.25) in a shared M6 worktree with uncommitted sibling edits at capture time (backfill_exec.go, backfill_frozen.go, backfill_scaling_bench_test.go, client/sideeffects.go, datum_engine.go, docs); the benchmark binary was built from that working tree, not bare 73b557c.
  - Raw metrics concatenated unmodified from testdata/benchmarks/*-full-73b557c.jsonl; source= lines preserve each original artifact. See docs/contributing/benchmark-baselines.md for scenario definitions and per-scenario caveats.
  - Full-mode runs used the repository ext4 filesystem while it was 98-99% full (~11-12 GiB free); this materially distorted publication recovery, backfill writes, concurrent publication, and cold startup. The 1M PublicationRecovery process was stopped by an external wrapper timeout during fixture cleanup after verification and JSONL emission completed.
  - One-shot -benchtime=1x -count=1 samples (no statistical distribution). Full-mode peak_rss_mb is isolated per process except HistoricalJobLookup sub-benchmarks and BackfillScaling sub-benchmarks, which share one process each.
  - BackfillScaling records from 73b557c predate the chunked harness layout; budget configs use post-chunked medians from docs/contributing/benchmarks.md. RetentionSweep 1M and full TriggerRecovery were not captured in this set and are not synthesized.

### Baseline metrics (medians across records)

| Benchmark | Records | op_ms | peak_rss_mb | latency_p95_ms | cpu_ms | op_alloc_mb | files_per_second | throughput_ops_per_s | throughput_mb_s | archive_mb_s |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| `BenchmarkBackfillPlanning` | 1 | 4304.19 | 134.387 | - | 4779.86 | 671.846 | - | - | - | - |
| `BenchmarkBackfillScaling/items=100/lifecycle_updates_sample` | 1 | 1358.06 | 18.1953 | - | 600.131 | 119.218 | - | - | - | - |
| `BenchmarkBackfillScaling/items=100/load_decode` | 1 | 2.59287 | 15.5977 | - | 2.787 | 0.488716 | - | - | - | - |
| `BenchmarkBackfillScaling/items=100/reconcile_pass` | 1 | 3.11976 | 15.3984 | - | 3.718 | 0.606232 | - | - | - | - |
| `BenchmarkBackfillScaling/items=100/state_scan` | 1 | 0.00461 | 15.3672 | - | 0.191 | 0.00786591 | - | - | - | - |
| `BenchmarkBackfillScaling/items=100/update_item_write` | 1 | 4.40965 | 16.2969 | - | 4.671 | 1.16367 | - | - | - | - |
| `BenchmarkBackfillScaling/items=1000/lifecycle_updates_sample` | 1 | 4583.85 | 39.5273 | - | 389.403 | 128.503 | - | - | - | - |
| `BenchmarkBackfillScaling/items=1000/load_decode` | 1 | 21.2625 | 23.3633 | - | 24.013 | 4.84956 | - | - | - | - |
| `BenchmarkBackfillScaling/items=1000/reconcile_pass` | 1 | 24.8673 | 22.5469 | - | 28.23 | 4.85175 | - | - | - | - |
| `BenchmarkBackfillScaling/items=1000/state_scan` | 1 | 0.036561 | 22.7227 | - | 0.292 | 0.00788116 | - | - | - | - |
| `BenchmarkBackfillScaling/items=1000/update_item_write` | 1 | 42.022 | 29.9922 | - | 48.853 | 12.8531 | - | - | - | - |
| `BenchmarkBackfillScaling/items=10000/lifecycle_updates_sample` | 1 | 6881.17 | 226.941 | - | 3421.35 | 1146.05 | - | - | - | - |
| `BenchmarkBackfillScaling/items=10000/load_decode` | 1 | 181.086 | 111.707 | - | 199.899 | 52.5567 | - | - | - | - |
| `BenchmarkBackfillScaling/items=10000/reconcile_pass` | 1 | 194.754 | 109.188 | - | 214.789 | 52.5535 | - | - | - | - |
| `BenchmarkBackfillScaling/items=10000/state_scan` | 1 | 0.347811 | 109.188 | - | 1.122 | 0.00788116 | - | - | - | - |
| `BenchmarkBackfillScaling/items=10000/update_item_write` | 1 | 292.757 | 141.73 | - | 333.215 | 124.21 | - | - | - | - |
| `BenchmarkBackfillScaling/items=100000/lifecycle_updates_sample` | 1 | 39706.6 | 2007.25 | - | 10112.4 | 3588.52 | - | - | - | - |
| `BenchmarkBackfillScaling/items=100000/load_decode` | 1 | 1759.04 | 1043.11 | - | 1955.5 | 543.984 | - | - | - | - |
| `BenchmarkBackfillScaling/items=100000/reconcile_pass` | 1 | 1838.62 | 1043.11 | - | 2053.31 | 543.986 | - | - | - | - |
| `BenchmarkBackfillScaling/items=100000/state_scan` | 1 | 5.76923 | 1043.11 | - | 5.883 | 0.00788116 | - | - | - | - |
| `BenchmarkBackfillScaling/items=100000/update_item_write` | 1 | 16989.5 | 1247.64 | - | 3372.46 | 1196.18 | - | - | - | - |
| `BenchmarkBackupUnderLoad` | 1 | 604.054 | 41.6289 | - | 667.297 | 76.6214 | - | - | - | 3.34879 |
| `BenchmarkBackupWithCAS` | 1 | 575.116 | 42.6562 | - | 613.312 | 74.8256 | - | - | - | - |
| `BenchmarkColdDaemonStartup` | 1 | 11627.6 | 245.73 | - | 3246.09 | 879.081 | - | - | - | - |
| `BenchmarkConcurrentPublicationScale/publishers=128` | 1 | 1781.83 | 24.2578 | 443.009 | 1919.84 | 159.569 | - | 71.8363 | - | - |
| `BenchmarkConcurrentPublicationScale/publishers=32` | 1 | 3557.05 | 21.293 | 111.756 | 710.967 | 85.6457 | - | 8.99623 | - | - |
| `BenchmarkConcurrentPublicationScale/publishers=64` | 1 | 1574.12 | 22.668 | 219.402 | 1018.01 | 105.492 | - | 40.6577 | - | - |
| `BenchmarkDashboardQueries` | 1 | 302.268 | 90.4961 | 160.633 | 2530.91 | 768.36 | - | - | - | - |
| `BenchmarkDirectoryIngestion` | 1 | 6420.1 | 207.672 | - | 8196.61 | 4078.92 | 15576.1 | - | 3.80275 | - |
| `BenchmarkHistoricalJobLookup/inspect_by_id` | 1 | 16.6121 | 199.172 | 0.053941 | 21.459 | 4.84153 | - | 30098.5 | - | - |
| `BenchmarkHistoricalJobLookup/inspect_by_output_commit` | 1 | 17.0182 | 199.172 | 0.046382 | 20.933 | 5.02032 | - | 29380.3 | - | - |
| `BenchmarkHistoricalJobLookup/list_history_page` | 1 | 4728.33 | 199.172 | 11.1776 | 4849.1 | 136.1 | - | 105.745 | - | - |
| `BenchmarkHistoricalJobLookup/query_by_output_commit` | 1 | 3615.54 | 199.172 | 8.94086 | 3623.3 | 6.31648 | - | 138.292 | - | - |
| `BenchmarkHistoricalJobLookup/query_success_page` | 1 | 4456.66 | 199.172 | 11.0021 | 4587.12 | 143.651 | - | 112.192 | - | - |
| `BenchmarkPublicationRecovery` | 1 | 311457 | 343.215 | - | 20545.8 | 1808.68 | - | - | - | - |
| `BenchmarkRepositoryStartup` | 1 | 1595.1 | 19.9805 | - | 1705.29 | 189.089 | - | - | - | - |
| `BenchmarkWorkerInputTransfer` | 1 | 106069 | 1030.31 | 724.393 | 115737 | 92938.4 | - | - | 96.5411 | - |

## Entry `v0.3.25-73b557c-override-publication-recovery-100k`

- **Release:** `v0.3.25`
- **Commit:** `73b557c09ebf494027b2d025b3bd196b109ea2f1`
- **Profile:** `smoke`
- **Label:** `override-publication-recovery-100k`
- **Captured at:** `2026-12-17T10:54:35.66884923Z`
- **Host:** benchmark-host Linux 7.3.0-1004-oem x86_64; AMD Ryzen Threadripper PRO 5955WX 16-Cores (32 logical CPUs); 436 GiB RAM
- **Toolchain:** go1.26.5 linux/amd64 (GOTOOLCHAIN=go1.26.5)
- **Purpose:** Intermediate 100k delivery recovery override capture on tmpfs (not part of the canonical smoke or full profile)
- **Artifact:** `metrics.jsonl` (1 records, sha256 `49c18f48967a2809a76941350d0324b19f64077278515eb3a8c2705cfb82305a`)
- **Sources:**
  - `testdata/benchmarks/publication-recovery-100k-override-73b557c.jsonl`
- **Caveats:**
  - Base HEAD 73b557c09ebf494027b2d025b3bd196b109ea2f1 (v0.3.25) in a shared M6 worktree with uncommitted sibling edits at capture time (backfill_exec.go, backfill_frozen.go, backfill_scaling_bench_test.go, client/sideeffects.go, datum_engine.go, docs); the benchmark binary was built from that working tree, not bare 73b557c.
  - Raw metrics copied unmodified from testdata/benchmarks/publication-recovery-100k-override-73b557c.jsonl. Captured with SANDMAN_BENCH_MODE=smoke SANDMAN_BENCH_DELIVERIES=100000 SANDMAN_BENCH_PENDING_DELIVERIES=10 on /tmp tmpfs, not full mode.
  - Not auto-selected as a smoke or full baseline (label != profile); not directly comparable to the full 1M ext4 baseline because fixture size and filesystem differ.

### Baseline metrics (medians across records)

| Benchmark | Records | op_ms | peak_rss_mb | latency_p95_ms | cpu_ms | op_alloc_mb | files_per_second | throughput_ops_per_s | throughput_mb_s | archive_mb_s |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| `BenchmarkPublicationRecovery` | 1 | 1378.65 | 53.0586 | - | 1565.76 | 175.258 | - | - | - | - |

## Entry `v0.3.25-73b557c-override-retention-100k`

- **Release:** `v0.3.25`
- **Commit:** `73b557c09ebf494027b2d025b3bd196b109ea2f1`
- **Profile:** `smoke`
- **Label:** `override-retention-100k`
- **Captured at:** `2026-12-17T10:54:47.7863999Z`
- **Host:** benchmark-host Linux 7.3.0-1004-oem x86_64; AMD Ryzen Threadripper PRO 5955WX 16-Cores (32 logical CPUs); 436 GiB RAM
- **Toolchain:** go1.26.5 linux/amd64 (GOTOOLCHAIN=go1.26.5)
- **Purpose:** Intermediate 100k retention override capture on tmpfs (not part of the canonical smoke or full profile)
- **Artifact:** `metrics.jsonl` (1 records, sha256 `74071d7aaabf35c21a704d2a9dbc3e48d15c259df8e1a99e2cfb71c3b3daa183`)
- **Sources:**
  - `testdata/benchmarks/retention-100k-override-73b557c.jsonl`
- **Caveats:**
  - Base HEAD 73b557c09ebf494027b2d025b3bd196b109ea2f1 (v0.3.25) in a shared M6 worktree with uncommitted sibling edits at capture time (backfill_exec.go, backfill_frozen.go, backfill_scaling_bench_test.go, client/sideeffects.go, datum_engine.go, docs); the benchmark binary was built from that working tree, not bare 73b557c.
  - Raw metrics copied unmodified from testdata/benchmarks/retention-100k-override-73b557c.jsonl. Captured with SANDMAN_BENCH_MODE=smoke SANDMAN_BENCH_RETENTION_JOBS=100000 on /tmp tmpfs, not full mode.
  - Not auto-selected as a smoke or full baseline (label != profile); full 1M RetentionSweep was not measured, so no full retention baseline exists.

### Baseline metrics (medians across records)

| Benchmark | Records | op_ms | peak_rss_mb | latency_p95_ms | cpu_ms | op_alloc_mb | files_per_second | throughput_ops_per_s | throughput_mb_s | archive_mb_s |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| `BenchmarkRetentionSweep` | 1 | 7713.21 | 116.938 | - | 6045.73 | 688.544 | - | - | - | - |

## Release-over-release trend

- Captured releases in this report: 1 (`v0.3.25`)
- Benchmark/metric pairs captured in more than one release: 0
- No metric currently has baselines in more than one captured release; release-over-release trend comparison is unavailable. Missing release captures are never synthesized; use `record` after capturing real metrics for a new release and `compare` to evaluate it.
