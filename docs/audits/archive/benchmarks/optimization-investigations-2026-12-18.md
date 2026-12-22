# Benchmark optimization investigations (archived)

Status: **frozen historical evidence**. This archive record preserves the
detailed optimization investigation notes that were originally appended to
`docs/contributing/benchmarks.md`. The reproducible benchmark harness,
workloads, commands, schemas, and budgets remain in
[`benchmarks.md`](../../../contributing/benchmarks.md); sanitized dated
measurements, hardware/OS/toolchain provenance, and per-scenario caveats remain
in [`benchmark-baselines.md`](../../../contributing/benchmark-baselines.md).

The notes below retain their original dates, base commits, investigation
narrative, and local measurement details as historical evidence. They are not
current methodology or current budget rules.

## Optimization pass (2026-12-17 index/scan)

This pass profiled three large-scale bottlenecks and landed behavior-preserving
index/scan optimizations. Measured before/after tables, provenance, and
caveats are appended in [`benchmark-baselines.md`](../../../contributing/benchmark-baselines.md);
the trigger-recovery risk noted in the harness doc is addressed by item 2 below.

### Method

- **Host/toolchain:** the same host and Go `go1.26.5 linux/amd64` toolchain as
  the initial baselines (Linux `7.3.0-1004-oem`, AMD Ryzen Threadripper PRO
  5955WX 16-Cores / 32 logical CPUs, 436 GiB RAM).
- **Filesystem:** the repository ext4 filesystem was still 98% full (~11 GiB
  free), so before/after comparisons ran on `/tmp` tmpfs (219 GiB) using
  explicit sizes and `-benchtime=1x -count=1`. "Before" is a clean `HEAD
  a6e0102` checkout extracted with `git archive HEAD`; "after" is this working
  tree. Both used the same fixtures, commands, and sample counts. Do not
  compare these tmpfs values directly to the near-full ext4 tables above;
  compare each before/after pair.
- **Profiles:** before/after roots were profiled with `-cpuprofile` at 10k
  historical jobs × 200 samples, full-mode `TriggerRecovery/unresolved_1000`,
  and 100k `PublicationRecovery`. CPU profiles cover the whole test process
  (including fixture setup/cleanup), while the harness `op_*` metrics isolate
  the measured operation.

### 1. Historical job lookup pages (100k jobs, 500 requests per sub-benchmark)

**Findings.** The before CPU profile showed `queryJobsIndex` at 40% of process
CPU (0.78 s of 1.94 s), including `loadJobRec` 0.49 s, map lookups 0.16 s, and
`os.ReadFile`/`Syscall6` dominating the remainder; allocations concentrated in
`queryJobsIndex` (117 MB of 212 MB). The three page/query sub-benchmarks walked
all 100k sorted entries for every request, including `outputCommit` queries
that have a direct producer key and `state`/`pipeline` listings whose match set
is already a posting list. Page validation also reloads up to 100 records.

**Change.** `jobIndex` now maintains secondary posting buckets for state,
pipeline (with per-version counts for history-depth totals), and output commit,
updated on replace/observe/remove. Listing order is cached lazily per bucket
(filtering the cached global order when clean, or sorting extracted keys). A
compiled per-query matcher hoists input-commit dedup and the single-pipeline
history floor out of the per-job loop, and state/output/pipeline-only pages use
the posting lists directly. Authoritative record validation, ghost removal,
ordering, cursor/offset semantics, and response shapes are unchanged.

| Sub-benchmark | before op_ms / p95 ms | after op_ms / p95 ms | speedup | after alloc MB / read syscall B |
|---|---|---|---|---:|
| `inspect_by_id` | 17.04 / 0.047 | 13.32 / 0.034 | noise (unchanged path) | 4.72 / 87,884 |
| `inspect_by_output_commit` | 16.63 / 0.043 | 18.74 / 0.057 | noise (unchanged path) | 4.85 / 87,884 |
| `list_history_page` | 4,771.0 / 11.03 | 610.6 / 1.29 | 7.8× | 132.9 / 8,810,384 |
| `query_by_output_commit` | 3,457.0 / 7.62 | 11.10 / 0.029 | 311× | 4.93 / 87,884 |
| `query_success_page` | 4,255.0 / 9.63 | 615.2 / 1.59 | 6.9× | 140.5 / 8,651,384 |

**Tradeoffs and remaining bottleneck.** Process `peak_rss_mb` in the shared
100k-job process rose from 200.6 MB to 232.5 MB (+32 MB; post-load heap
85.6→99.8 MB), still well under the 512 MB baseline ceiling. The remaining page
cost is authoritative `loadJobRec` validation of up to `limit` records per
request (unchanged read syscall volume 8.81 MB / 8.65 MB across 500 requests);
caching decoded records was deliberately not added because pages must detect
deleted/corrupt records and external record changes. Bucket ordering is
invalidated by mutations: the first filtered query after a write re-orders the
affected bucket (worst case O(N) filter/keyed sort), versus the old repeated
full scan on every query; this is accepted as the safer bounded improvement.
Single-sample first-request outliers in the lazy bucket warmup were 9.1 ms /
7.9 ms (p99 1.78 / 1.74 ms).

### 2. Trigger recovery (startup reconciliation, full mode, distinct pipelines)

**Findings.** `reconcileTriggerDeliveries` iterated every pending record and
called `retryTriggerDeliveries(pipeline, pos)`, which re-listed the shared
`triggers/` directory and re-read/sorted that trigger's pending files on every
call. With one record per pipeline this is O(R²) directory entries (10,000
records → reading ~10,000 directory listings), and worse when many records
share one trigger. The before CPU profile at 1,000 unresolved deliveries showed
`os.(*File).readdir` at ~57% cumulative CPU (Syscall6 50% flat).

**Change.** Startup reconciliation now reads all pending records once
(`allTriggerDeliveriesChecked`), groups them by `(pipeline, position)`, sorts
each group by ordinal/id with the same comparator, loads each pipeline input
once, and drains the snapshot through `retryTriggerDeliveriesLoaded` without
re-listing the directory. `retryTriggerDeliveries` keeps its existing reload
behavior for commit-time callers. Recognition, retry, failure retention, and
`remaining_deliveries == unresolved_deliveries` invariants are preserved.

| Unresolved | before op_ms / alloc MB | after op_ms / alloc MB | speedup (op) | after B/op |
|---:|---|---|---:|---:|
| 0 | 0.038 / 0.023 | 0.040 / 0.023 | — | 32,384 |
| 10 | 0.90 / 0.104 | 0.52 / 0.070 | 1.7× | 81,352 |
| 100 | 12.48 / 2.37 | 3.43 / 0.413 | 3.6× | 441,080 |
| 1,000 | 493.8 / 177.1 | 34.67 / 4.02 | 14.2× | 4,220,096 |
| 10,000 | 40,285 / 20,182 | 310.0 / 42.7 | 130× | 44,819,912 |

At 10,000 pending records cumulative allocation fell from 21.16 GB to
44.8 MB (~472× less) and `read_syscall_bytes` from 4.30 MB to 2.15 MB.
**Remaining:** each reconcile still reads/decodes every pending journal file
once and sorts the recovered set; a durable pending index would avoid that O(R)
file read if pending backlogs grow far beyond 10k, but is not needed for the
measured range and would add another derived-state failure mode.

### 3. Publication delivery recovery with a missing index (100k / 500k tmpfs)

**Findings.** The fixture writes completed (`delivered`) and pending records
directly to the authoritative delivery directory without the derived
`.index/unresolved.json`, so startup legitimately rebuilds the unresolved index
by scanning every authoritative record. `rebuildIndexLocked` did that scan
serially (`os.ReadDir` + `readRecordPath`/`os.ReadFile` + JSON decode per
file). At 100k the measured operation used 1,307 ms wall and 1,449 ms CPU with
25.5 MB of read syscalls; the before process CPU profile was 71.6% Syscall6.
At full 1M on near-full ext4 the documented operation was 311 s wall with only
20.5 s CPU — serial I/O latency bound.

**Change.** `rebuildIndexLocked` fans the read-only per-record scan out over a
bounded pool of `min(16, GOMAXPROCS)` workers when the directory has more than
one eligible entry; each worker derives a local active-key set, merged before
the existing deterministic index write. Small directories keep the
single-goroutine path, and filtering/error tolerance (skip dirs/non-JSON/corrupt
records, keep only active states) is unchanged. A valid unresolved index is
unaffected and recovery remains proportional to pending work.

| Completed deliveries | before op_ms / CPU ms / peak RSS MB | after op_ms / CPU ms / peak RSS MB | wall speedup |
|---:|---|---|---:|
| 100,000 (+10 pending) | 1,307 / 1,449 / 52.26 | 229.5 / 2,239 / 54.38 | 5.7× |
| 500,000 (+10 pending) | 6,739 / 8,708 / 181.0 | 1,111.5 / 11,327 / 196.8 | 6.1× |

All 10 pending deliveries resolved in both sizes; per-op allocations were
unchanged (176.8 MB at 100k, 882.3 MB at 500k), read syscall bytes were
unchanged, and the 500k heap after the operation fell from 139.9 MB to
130.0 MB while peak RSS rose 15.8 MB from concurrent workers and the `os.ReadDir`
entry slice. **Remaining:** the scan still reads every authoritative record
once (inherent to a missing/corrupt index), holds all directory entries in
memory, and spends more total CPU (parallel workers); a full 1M re-measurement
was not run because the repository ext4 remained near full, so the full-write
latency improvement is expected from the same fan-out but unmeasured. Streaming
`ReadDir` batches is a safe follow-up to lower peak memory for million-record
journals.

### Verification for this pass

- `go test . ./internal/publication ./internal/recovery -count=1`
- `go test -race` on the affected job-index, pagination, trigger-ledger,
  trigger-decision, and persistence-authoritative tests plus
  `./internal/publication`
- `TestPersistenceAuthoritativeWriteGuard` (included in the root suite)
- `go vet ./...` and `golangci-lint run --timeout=5m` (v2.12.2)
- Focused before/after benchmark commands (same host, tmpfs, `-benchtime=1x
  -count=1 -benchmem`):
  - `SANDMAN_BENCH_MODE=smoke SANDMAN_BENCH_JOB_LOOKUP_JOBS=100000
    SANDMAN_BENCH_JOB_LOOKUP_SAMPLES=500 go test . -run '^$' -bench
    '^BenchmarkHistoricalJobLookup$' -benchtime=1x -count=1 -benchmem`
  - `SANDMAN_BENCH_MODE=smoke SANDMAN_BENCH_DELIVERIES={100000,500000}
    SANDMAN_BENCH_PENDING_DELIVERIES=10 go test . -run '^$' -bench
    '^BenchmarkPublicationRecovery$' -benchtime=1x -count=1 -benchmem`
  - `SANDMAN_BENCH_MODE=full go test . -run '^$' -bench
    '^BenchmarkTriggerRecovery$' -benchtime=1x -count=1 -benchmem`
- Added focused regressions: `TestJobIndexBucketsReflectUpdatesAndRemovals`
  (root) and `TestUnresolvedIndexParallelRebuildMixedRecords`
  (`internal/publication`). Default tests remain fast; no new benchmark entry
  points were added.
- Not addressed here (accepted/documentation only): backfill planning/execution
  metadata and directory-ingestion/retention costs remain as recorded in the
  initial baseline; they are separate storage-engine changes (2026-12-18
  follow-up and retention work).

## Optimization pass (2026-12-18 storage/CAS/transfer)

This pass profiles and optimizes three storage/CAS/transfer bottlenecks found
by the large-scale baselines: open-commit record writes and commit-id lookup
across repositories (the storage path behind publication and per-file commit
uploads), publication delivery recovery with a missing derived index, and
legacy inline worker input transfer JSON encoding. Before/after tables,
provenance, and caveats are appended in
[`benchmark-baselines.md`](../../../contributing/benchmark-baselines.md). The
authoritative file and wire formats, request/response contracts, and
persistence/atomicity ordering are unchanged.

### Method (2026-12-18)

- **Host/toolchain:** the same host and Go `go1.26.5 linux/amd64` toolchain as
  the initial baselines (Linux `7.3.0-1004-oem`, AMD Ryzen Threadripper PRO
  5955WX 16-Cores / 32 logical CPUs, 436 GiB RAM).
- **Filesystem:** `/tmp` tmpfs (219 GiB). The repository ext4 filesystem was
  still near full, so the before/after pairs used scaled explicit-size tmpfs
  fixtures rather than full-mode fixtures. Compare each pair on the same
  fixture; do not compare these values directly with the near-full ext4
  full-mode tables above.
- **Before/after source:** "before" was a clean `HEAD 8be0a45` checkout
  extracted with `git archive HEAD` into a temporary tree (with the new
  `internal/store/write_bench_test.go` copied in so both trees ran the same
  benchmark); "after" is this working tree. Both binaries used the same
  toolchain, one isolated process per command, `-benchtime=1x -count=1`
  (`-benchmem`), and `-count=3` for the store write benchmark (medians below).
  Other uncommitted sibling edits were present in the shared after tree in
  unrelated files; the measured paths were changed only by this pass.
- **Profiles:** before profiles were captured with `-cpuprofile` and
  `-memprofile` from the clean before tree: `BenchmarkOpenCommitWrites`
  (store), `BenchmarkPublicationRecovery` at 100k + 10 pending deliveries, and
  `BenchmarkWorkerInputTransfer` at 64 MiB in 4 × 16 MiB shipments.

### 1. Open-commit record writes and commit-id lookup

**Findings.** The store before profile for `BenchmarkOpenCommitWrites` (256
`OverwriteFile` calls into one open commit) found ~50% of CPU in `Syscall6`,
with the rest split between `encoding/json` decode (~18% cumulative) and
encode (~9%). Per-write allocations came from `os.ReadFile` (7.3 MB in the
profile), JSON decode (`literalStore` 8.7 MB, `reflect.growslice` 7.2 MB), and
`json.Marshal` (6.8 MB). Two avoidable costs dominated beyond the unavoidable
commit-record rewrite:

- `LoadCommitByID` scanned every repository directory and attempted
  `LoadCommit` in each repo until the commit id matched; with 32 repositories a
  write paid up to 32 failed reads/opens and the 32-repo case added ~40% wall
  time and ~20 MB/op of cumulative allocations.
- Every `PutFile`/`OverwriteFile`/`DeleteFile`/`CommitStagedPath` call read and
  JSON-decoded the whole growing open commit record before appending one op
  and rewriting it. The decoded record was discarded after each call.

**Change.** `Store` now keeps two bounded derived shortcuts: a commit-id → repo
mapping (so `LoadCommitByID` checks the known repo first and still falls back
to the full scan and refreshes/drops the mapping on any miss) and an
open-commit record cache validated against the authoritative file identity
(size, mtime, `os.SameFile`). In-store write paths copy the cached record
shallowly before mutating and only replace the cache snapshot after the
existing `tmp`+`rename` durable write succeeds; on any error the previous
snapshot still matches disk. External edits/replacements of the commit file
invalidate the cache automatically. The exported `SaveCommit` invalidates the
cache, and `LoadCommitByID` still returns fresh decoded records, so callers
cannot mutate store-owned cache state. Both caches are bounded (4096 repo
mappings, 1024 open commits) and are pure shortcuts. File format, per-write
atomicity, checkpoint invalidation, and write-guard behavior are unchanged.

| Fixture (`BenchmarkOpenCommitWrites`) | side | op_ms (median of 3) | B/op | allocs/op |
|---|---|---:|---:|---:|
| `repos=1/files=256` | before | 88.94 | 17,695,384 | 81,482 |
|  | after | 33.54 | 5,630,688 | 8,773 |
| `repos=32/files=256` | before | 113.81 | 21,860,736 | 138,344 |
|  | after | 31.57 | 5,635,544 | 8,774 |

`repos=1` wall time fell ~2.7×, allocation bytes ~3.1×, and allocation count
~9.3×; `repos=32` fell ~3.6× time, ~3.9× bytes, and ~15.8× allocations.
End-to-end `BenchmarkConcurrentPublication` (smoke, 32 publishers, 64-file
large producer) improved from 53.33 ms op / 49.22 ms large write / 12.51 MB
op_alloc / 113,410 allocs/op to 46.26 ms / 41.52 ms / 9.16 MB / 71,385
allocs/op, with all 32 commits/deliveries/jobs verified and
`small_blocked_behind_large=0` still holding.

**Remaining bottleneck.** Each write still serializes and rewrites the entire
authoritative JSON commit record atomically, so the bytes written for a commit
with N sequential single-op writes remain O(N²). That is inherent to the
current transparent JSON commit file format; reducing it further would need a
new durable append/journal format (or callers batching through `PublishView` /
`AddFilesFromDir`, already available to output assembly). This pass did not
change the on-disk format, so the quadratic write volume remains and is
recorded as an accepted next-step candidate rather than hidden. Checkpoint
writes and resolved-view materialization are not on this per-file write path.

### 2. Publication delivery recovery (missing unresolved index)

**Findings.** `BenchmarkPublicationRecovery` with the derived
`.index/unresolved.json` absent rebuilds the active key set from authoritative
delivery records. The before CPU profile at 100k + 10 pending deliveries showed
69.3% of CPU flat in `Syscall6` (readdir/open/read/stat). The allocation
profile showed `os.readFileContents` 52 MB, `os.File.readdir` + `os.newFile` +
`Status`/Dirent state, and JSON decode/formatting; all directory entries were
read into one slice (`os.ReadDir`) before fan-out, and every record allocated a
fresh read buffer. At 500k records the process heap after the operation was
143.2 MB and peak RSS 212.7 MB.

**Change.** `rebuildIndexLocked` now opens the directory and streams entries
in bounded batches (`rebuildIndexBatchSize = 2048`) through the same bounded
worker pool (up to 16 workers) instead of materializing the full directory
listing. Each worker reuses a read scratch buffer for record files and merges
its active-key set deterministically before the existing sorted index write.
Filtering tolerance (skip dirs/non-JSON/corrupt records, keep only active
states), missing-directory behavior, error handling, and index file format are
unchanged. All batches are drained before the index is written.

| Completed + pending | side | op_ms | heap MB | op_alloc MB | peak RSS MB | B/op | allocs/op |
|---:|---|---:|---:|---:|---:|---:|---:|
| 100,000 + 10 | before | 220.5 | 18.47 | 176.8 | 58.53 | 185,394,088 | 2,004,434 |
|  | after | 148.3 | 6.21 | 104.4 | 39.40 | 109,435,376 | 1,805,062 |
| 500,000 + 10 | before | 1,225.0 | 143.2 | 874.7 | 212.7 | 917,198,200 | 10,004,467 |
|  | after | 673.0 | 6.07 | 519.8 | 42.07 | 545,080,240 | 9,007,656 |

All 10 pending deliveries resolved to `delivered` in both sizes and all runs.
At 100k, wall time fell 1.5×, heap after the operation 3.0×, peak RSS 1.5×,
and cumulative allocations 1.7×; at 500k wall fell 1.8×, heap 23.6×, peak RSS
5.1×, and allocations 1.7×. Read syscall bytes are unchanged (25,533,923 B at
100k; 127,533,923 B at 500k), confirming recovery still reads every
authoritative record once when the derived index is missing.

### 3. Legacy inline worker input transfer

**Findings.** `BenchmarkWorkerInputTransfer` sends production `execOnHost`
requests carrying legacy inline `shipFile.Data` (base64 in JSON). The before
CPU profile at 64 MiB in 4 × 16 MiB shipments was dominated by the test
receiver's `encoding/json` decode (`Decoder.readValue`, `stateInString`,
`unquoteBytes`, `rescanLiteral`) at roughly 40% of process CPU; client
`json.Marshal` and `base64.Encode` accounted for most of the remaining
relevant cost. The allocation profile (644 MB total for the 64 MiB transfer)
showed `Decoder.refill` 256 MB, `bytes.growSlice` 149 MB, `json.Marshal` 85 MB
+ its encode state, and base64 `slices.Grow` 64 MB. On the sender side,
`json.Marshal(req)` built the complete base64 JSON document in a growing
buffer, effectively holding multiple copies of the payload and adding
serialization latency before the POST could start.

**Change.** `execOnHost` now builds large inline requests (> 64 KiB total
`File.Data`) incrementally with `writeExecRequestJSON`: metadata fields are
encoded with `encoding/json` per field (preserving exact escaping, omission,
null/empty-slice semantics, and errors), each `shipFile.Data` is base64-streamed
into a `bufio.Writer` attached to an `io.Pipe` request body, and the remainder
of the request is streamed while the HTTP client sends it. The helper
`finishBody` always closes the read side and waits for the encoder goroutine
before `execOnHost` returns, so caller-owned payload buffers are never read
after return. Requests below the threshold still use one-shot `json.Marshal`,
keeping common metadata-only execs unchanged. The emitted JSON is byte-for-byte
identical to `json.Marshal` for the covered request shapes (asserted by tests).

| Metric (64 MiB total, 4 × 16 MiB shipments, 4 files) | before | after |
|---|---:|---:|
| op_ms / wall_ms | 694.3 | 628.3 |
| throughput (MiB/s) | 92.17 | 101.9 |
| op_alloc MB | 619.5 | 320.8 |
| heap MB | 125.0 | 81.3 |
| peak_rss MB | 234.4 | 155.8 |
| latency p50 / p95 / max ms | 168.1 / 175.6 / 192.3 | 146.8 / 155.3 / 179.6 |
| read / write syscall bytes | 89,483,677 / 89,482,312 | 89,505,496 / 89,504,132 |

Wall time improved ~9.5%, throughput ~10.5%, cumulative allocation ~48%,
heap ~35%, and peak RSS ~33%. Wire bytes and JSON payload semantics are
unchanged (~89.5 MB of base64 JSON per 64 MiB payload). All received files,
bytes, and digests matched.

**Remaining bottleneck.** The receiver (production `/exec` handler and the
benchmark receiver) still decodes the base64 JSON with `encoding/json`, so
receiver JSON scanning and decoded payload allocation dominate the remaining
wall time and memory. The wire contract keeps base64 JSON; eliminating that
would require a receiver-side streaming/base64 decoder or using the existing
streaming-parts path (`shipPart` + object endpoint) for large inputs, which is
only used when a worker advertises `streamInputs` and was not measured by this
legacy-inline scenario. Staging buffers in `internal/store/stream.go` and
`internal/cache/stream.go` remain bounded at 64 KiB per call; pool reuse there
is a smaller follow-up.

### Verification for this pass (2026-12-18)

- `go test ./internal/store ./internal/publication -count=1`
- `go test -race ./internal/store ./internal/publication -count=1`
- `go test . -count=1` (full root package suite passed)
- `go test . -run 'Test(WriteExecRequestJSONMatchesMarshal|NewExecRequestBody|ExecOnHostLarge|WorkerCache|Compatibility|PersistenceAuthoritativeWriteGuard)' -count=1`
- `go test -race . -run 'Test(WriteExecRequestJSONMatchesMarshal|NewExecRequestBody|ExecOnHostLarge|Compatibility|PersistenceAuthoritativeWriteGuard)' -count=1`
- `go vet ./...`
- `golangci-lint run --timeout=5m .` and
  `golangci-lint run --timeout=5m ./internal/store ./internal/publication`
  (0 issues). Whole-repo `golangci-lint run --timeout=5m` reported only
  concurrent sibling issues in `internal/cli/host_drain.go` and
  `internal/cli/backup_schedule.go`, not files changed by this pass.
- New focused regressions:
  - `internal/store/commit_cache_test.go`:
    `TestOpenCommitCacheObservesExternalRecordEdit`,
    `TestCommitRepoCacheFallsBackAfterMove`,
    `TestLoadCommitByIDReturnsIndependentRecords` (cache freshness, fallback,
    and independence).
  - `internal/store/write_bench_test.go`: `BenchmarkOpenCommitWrites`
    (benchmark-only, deterministic, not run by default tests).
  - `internal/publication/index_stream_test.go`:
    `TestUnresolvedIndexStreamingBatchesMultiBatch` (multi-batch mixed
    active/terminal/corrupt/non-JSON/subdirectory scan).
  - `worker_exec_json_test.go`: byte-equivalence to `json.Marshal`, streamed
    large body verification, aborted-stream unblocking, and end-to-end
    `execOnHost` large inline delivery/error handling.
- Default tests remain fast; no new test downloads or sleeps.
