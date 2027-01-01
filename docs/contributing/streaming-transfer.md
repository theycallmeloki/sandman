# Streaming transfer benchmark target: 50 GiB file / 8 GiB worker

- Status: design target
- Implementation scope: streaming uploads, worker input materialization/cache,
  and watch/transfer interfaces
- Full measurement: 50 GiB / 1M-file qualification capture (not yet run)
- Related: [`benchmarks.md`](benchmarks.md),
  [`benchmark-baselines.md`](benchmark-baselines.md),
  [`worker-cache.md`](../reference/worker-cache.md),
  [`artifacts-cli.md`](../guides/artifacts-cli.md), and
  [`ADR 0014`](../adr/0014-transfer-and-locality-decision.md) (transfer and
  locality architecture spike decision)

## Status and non-claims

This document defines the workload, fixture, instrumentation, pass condition,
and CI/full split for a worker with an 8 GiB memory limit processing a single
50 GiB file through a streaming transform.

**No 50 GiB run has been performed for this design.** Every numeric threshold
below is an initial **target** (or a clearly labeled illustrative example),
not a measurement. The only full-scale worker-transfer evidence in the
repository is the `BenchmarkWorkerInputTransfer` 10 GiB scenario in
[`benchmark-baselines.md`](benchmark-baselines.md), which uses the old
JSON/base64 in-memory shipment path without a container or worker-disk
materialization:

| Recorded scenario | What it shows | Why it is not a 50 GiB result |
|---|---|---|
| `BenchmarkWorkerInputTransfer` (10 GiB, 16 files, 64 MiB chunks) | 106,068.84 ms wall, 96.54 MiB/s, 1,030.31 MB process peak RSS, ~14.32 GB write syscalls (~1.33× payload base64/JSON), 0 disk writes | Different workload (multi-file, loopback JSON, no container execution, no streaming materialization) and its peak RSS is itself the reason this target exists |
| `BenchmarkLargeObjectTransfer` / `BenchmarkSmallFileTransfer` smoke (64 MiB / 1,000 × 256 B) and `TestTransferQualification*` fault scenarios | Bounded store/client streaming route: 64 MiB upload+download in 125.7 ms with 25.6 MiB process peak RSS; 1,000-file upload in 473.8 ms with 361.5 metadata bytes/file; deterministic fault/cancel/backpressure/cache/disk-pressure shims pass in 0.353 s | Bounded tmpfs/loopback smoke and in-process fault shims; no 50 GiB/100 GiB file, 1M-file, container, cgroup memory limit, or worker materialization under transform; see [`benchmarks.md`](benchmarks.md#transfer-qualification-fixtures-100-gib-object--1m-small-files) |

The full 50 GiB result must come from a real 50 GiB capture and be recorded with
host hardware/OS profile, filesystem, toolchain, fixture digest, and raw JSONL
provenance (hostnames and temporary evidence paths omitted). Until then, this
document must be linked as a design target only; scaled CI runs must never be
reported as a 50 GiB result.

## Current path and gaps addressed by the streaming implementation

The current code (as of this design) buffers large object bytes in memory:

- `PUT /api/v1/commits/{id}/files/{path...}` calls `readBody(r.Body, 1<<30)`
  in `api.go`, so the server holds the full file and rejects bodies over
  1 GiB. The client `PutFileStream` streams the request body, but the
  control-plane handler still reads it all into a `[]byte`.
- Remote worker execution ships `shipFile.Data []byte` inside an
  `execRequest` JSON document (`worker.go`), base64-encoded on the wire;
  `execOnHost` marshals the whole request and the worker decodes it, then
  `writeShippedFiles`/`runExecToWithCache` writes the bytes after holding
  `[]byte` values. Outputs are also returned as `shipFile.Data`.
- The worker input cache (`internal/cache`) stores objects via `Put(digest,
  []byte)` and `Get(digest) ([]byte, bool)`; objects larger than
  `-cache-max-bytes` (default 1 GiB) are uncacheable by design. A 50 GiB
  single file therefore cannot use the default cache; cache hit/miss
  behavior must be tested at the scaled size (and optionally with a
  larger configured cache for the full run).

The streaming work replaces whole-object buffering with bounded-memory
streaming on both sides of each hop, incremental SHA-256 verification, and
atomic temp-file publication for worker materialization and cache objects.
Encryption/compression is not part of this contract unless added separately;
the benchmark records HTTP framing overhead as `wire_bytes`.

## Streaming upload implementation

The control-plane upload path now streams instead of buffering whole objects:

- `putFileH` delegates to the streaming handler in `api_stream_upload.go`.
  The `PUT /api/v1/commits/{id}/files/{path...}` route streams the request
  body to a temp file under the state directory's `.tmp-uploads/` staging
  area using fixed 64 KiB buffers, incrementally computing SHA-256 and exact
  byte count, then atomically renames the completed temp file into
  `repos/.objects/<aa>/<rest>` (deduping an existing object) and appends the
  file op under the store lock. The store lock is never held while the body
  is read, so concurrent uploads overlap I/O and serialize only the short
  object-publication/commit step. The per-upload ceiling defaults to a
  finite 1 TiB (large enough for the 50 GiB target, with no body-size memory
  allocation) and `SANDMAN_MAX_UPLOAD_BYTES` can set a positive byte limit;
  oversized `Content-Length` requests are rejected before reading.
- Ordinary upload compatibility is preserved: `Content-Length` and chunked
  bodies, empty files, plain-PUT replace semantics, `?append=1`,
  `?overwrite=1` (ignored no-op), `?fetch=URL` security checks, existing
  split upload/header replication semantics, closed-commit/path errors,
  auth, and the `{"ok":"true"}` response body all behave as before. New
  response headers `X-Content-SHA256` and `X-Content-Size` report the exact
  committed identity; clients that ignore them are unaffected.
- Optional request integrity headers verify before commit: `X-Content-SHA256`
  (also accepted as `X-Checksum-Sha256` or `?sha256=`) must match the
  streamed lowercase hex digest, and `X-Content-Size` must match the exact
  byte count (a `Content-Length`/body truncation mismatch also fails). Any
  mismatch, read error, over-limit body, or aborted request discards the
  staged temp file and leaves the commit untouched.

### Resumable upload sessions

An additive, idempotent upload-session protocol supports chunked/resumable
transfers (`registerUploadRoutes` called from the API mux):

| Method and path | Purpose |
|---|---|
| `POST /api/v1/uploads` | Create or idempotently reuse a session. JSON body: `id` (optional client idempotency key, `[A-Za-z0-9_-]{1,64}`), `commit` (or `commitId`), `path`, optional `size`, optional `sha256`, optional `append`. New session answers `201` + `Location: /api/v1/uploads/<id>`; same-id/same-parameters retry answers `200`; conflicting parameters answer `409`. |
| `GET`/`HEAD /api/v1/uploads/{id}` | Current session state (`id`, `commit`, `path`, `received`, `size`, `sha256`, `append`, `complete`, `completionOpId`, `completionState`, `expiresAt`) with `Upload-Offset`/`Upload-Length` headers. Reconciling an applied-but-unacknowledged completion updates the session before reporting it. |
| `PATCH` or `PUT /api/v1/uploads/{id}` | Append the next raw chunk at `Upload-Offset` (or `?offset=`; omitted means current offset). A mismatched offset answers `409` with the server's `Upload-Offset`; a truncated/failed chunk is rolled back to the prior offset so the session remains resumable. |
| `POST /api/v1/uploads/{id}/complete` | Verify the declared size and SHA-256 (streamed over the assembled part file), durably prepare the completion operation, then atomically commit and answer `200` with `X-Content-SHA256`/`X-Content-Size`. Repeating complete is idempotent and does not append a second commit op. Incomplete, size-mismatched, or digest-mismatched sessions fail without committing; verification mismatch paths clean up the staged files. A persistence failure leaves the prepared session/bytes recoverable and retrying complete reconciles without re-uploading. |
| `DELETE /api/v1/uploads/{id}` | Abort and remove the part and metadata files (`200`); unknown ids answer `404`. |

Session metadata (`<id>.json`) and part files (`<id>.part`) live in the same
state-root `.tmp-uploads/` directory (an ignored temp prefix, same filesystem
as the CAS, not included in store backups), so a restarted daemon resumes a
session from its recorded byte offset. Sessions expire after 24 hours of
inactivity. `internal/upload` owns session metadata persistence, expiry, and
the durable prepare/ack transitions; the daemon keeps HTTP handling and
commit/store coordination in `api_stream_upload.go`. `Upload-Offset` on
chunk/complete/status responses and
`X-Content-SHA256`/`X-Content-Size` on commit responses are the machine
coordination headers; all error responses keep the standard
`{"error": "..."}` JSON shape.

#### Completion durability, reconciliation, and retry semantics

Each session has a durable completion operation id (`completionOpId`, format
`upl-<32 hex>`). Before moving the staged part into the content-addressed
store or appending the commit record, `complete` persists a prepared intent
(`completionPrepared: true`, `preparedSha256`, `preparedSize`,
`preparedOverwrite`) in the session metadata. The commit file operation
records the same id additively as `operationId` (`ops[].operationId`); legacy
commit records without the field remain readable and ordinary PUTs never set
it. The commit operation is the authority for whether completion applied;
session metadata is the acknowledgement copied from it.

Reconciliation classifies a completion as one of four states:

| State | Durable evidence | Retry/complete behavior |
|---|---|---|
| `never-applied` | Session incomplete; no prepared intent; no matching commit op (includes failures before preparation and verification rejection). | The staged part is still present; complete re-verifies and commits normally. Verification mismatch still fails `400` and removes the staged files. |
| `prepared` | Session metadata carries `completionPrepared` with the verified content identity; the commit operation id is not present. | Complete resumes the same operation id: if the part exists it verifies and commits it; if a crash moved the part into the CAS object store before the commit record was saved, it commits that prepared object directly. No duplicate object or op is created. |
| `applied` | The commit operation with the matching `operationId` exists and the session metadata is acknowledged (`complete: true`). | Complete and status answer the original `200`/`X-Content-SHA256`/`X-Content-Size` identity; no append or overwrite is replayed. |
| `unacknowledged` | The commit operation with the matching `operationId` exists, but the session metadata was not yet acknowledged complete (crash after commit save/before session save, or a lost response). | `GET`/`HEAD`/`POST complete` reconcile by validating path, sha256, size, and append/overwrite against the session and durably writing `complete: true`; repeated complete is idempotent. |

An inspect (`GET`/`HEAD`) or retry after a daemon restart is therefore safe
to repeat with the same session id and payload. Errors are deterministic:
incomplete declared size (`400`), digest/size mismatch at completion (`400`,
session cleaned up), unknown/expired sessions (`404`), and metadata or commit
persistence failures (`500` with session state retained). After any `500`,
callers should inspect the session (`completionState` becomes `prepared` or
`applied`) and retry `POST .../complete` with the same session id; do not
create a new session or re-upload chunks unless the session reports a missing
part and the commit operation is absent.

Example recovery after a completion persistence failure (commit applied,
session acknowledgement lost, staged `.part` already moved):

```text
POST /api/v1/uploads/c6/complete          -> 500 {"error":"save upload metadata: ..."}
# daemon restarts; GET reports complete:true, completionState:"applied",
# completionOpId:"upl-..." because the commit op is durable
POST /api/v1/uploads/c6/complete          -> 200
X-Content-SHA256: <sha256>  X-Content-Size: <bytes>
# commit ops still contain exactly one op for the upload; append bytes unchanged
```

Crash-window failpoints cover verify failure before prepare, CAS move before
commit save, commit save before session acknowledgement, and
session acknowledgement failure, plus commit finalization after an applied
operation; the permanent C6 fixture pins the original persistence-failure
regression and asserts that retrying converges to one operation with unchanged
committed bytes.

### Client and CLI

- `client/stream_upload.go` adds `StreamUpload` (bounded-memory single-request
  streaming with optional size/digest, progress callback, and server-reported
  result identity) and the resumable protocol methods `StartUpload`,
  `UploadStatus`, `UploadChunk`, `CompleteUpload`, `AbortUpload`, plus
  `PutFileResumable` (computes missing digest/size in a bounded-memory pass
  over a seekable source, sends fixed-size chunks, resynchronizes from
  `UploadStatus` after a lost chunk response, and aborts on unrecoverable
  errors unless `KeepPartial` is set). Existing `PutFile`/`PutFileStream`
  methods are unchanged.
- `sandman put` uses `StreamUpload` for normal uploads and exposes
  `--sha256` (expected digest verified by the server) plus `--resumable`
  and `--chunk-size` for chunked sessions (local files only). Progress still
  goes to stderr only for interactive terminals; stdout summaries, exit
  codes, and error redaction are unchanged. Without `--resumable`/`--sha256`
  the CLI remains compatible with older daemons because it still uses the
  original file PUT route and only adds ignorable headers.

## Watch streaming behavior

The watch publisher no longer buffers a source file into a `[]byte` before
uploading it when the remote supports streaming:

- `watch.RemoteStreamer` is the optional streaming surface
  (`PutFileStream(commitID, path, r, size, sha256)`); `watch.ClientRemote`
  implements it by calling `client.StreamUpload` with the source's declared
  size (`Content-Length`/`X-Content-Size`) and lowercase SHA-256
  (`X-Content-SHA256`). Uploads remain plain replaces (`?append` is never
  set), preserving last-write-wins semantics for a path. The original
  `Remote.PutFile([]byte)` remains as a compatibility fallback for custom
  remotes that do not implement `RemoteStreamer`.
- The engine opens and stat-checks the source (same regular-file, symlink,
  `*.tmp`/`*.part`/`*.incomplete` name and sibling `.incomplete` marker
  rules as before), then streams it through a bounded verifying reader that
  caps each read at 64 KiB and incrementally computes SHA-256 and exact byte
  count. Scan-digest ingestion also streams with a fixed hash buffer; memory
  use is independent of file size rather than proportional to it.
- After the streamed request, the engine rechecks the file descriptor and
  path metadata, the incomplete marker, the exact byte count, and the
  incremental digest against the scanned change before finishing the
  commit. A truncated/grown file, same-size content rewrite, replacement
  file, deletion, or newly created marker returns `ErrRescan`; the open
  commit (including any partially uploaded file op) is deleted and the
  journal pending intent is cleared before the next reconciliation rescans.
  Transport/server digest or size mismatches and mid-stream failures abort
  the same way, and the server's staging area removes its temp file on every
  failed or aborted upload.
- Conflict and recovery semantics are unchanged: a stale head at
  `FinishCommit` returns `ErrConflict`, abandons only the open commit, and
  the next sync republishes the local changes from the new head; a finished
  commit whose response was lost is still adopted from the journal pending
  intent without duplicate revisions.
- Limits: watch issues one single-request stream per file (no resumable
  upload session), bounded by the server upload ceiling (default 1 TiB,
  configurable via `SANDMAN_MAX_UPLOAD_BYTES`). Each upload still reads the
  source twice (scan digest pass, then verified streamed upload pass), as
  before, and a file changed during either pass aborts the batch rather
  than publishing mixed content. Unit tests use a scaled bounded-memory
  fixture (not a 50 GiB file) to assert constant-memory streaming.

## Workload definition

One benchmark iteration processes one job containing one datum and one input
side with exactly one file:

| Parameter | Full opt-in run | Scaled CI run |
|---|---|---|
| Input file | `data/blob.bin`, exactly 50 GiB = 53,687,091,200 bytes | `data/blob.bin`, 512 MiB = 536,870,912 bytes (default; env-overridable) |
| Worker / container memory limit | 8 GiB = 8,589,934,592 bytes (`--memory=8g`, swap disabled/limited to the same value) | 256 MiB (file is 2× the limit, so whole-file buffering cannot pass) |
| Streaming buffer / chunk size | 8 MiB default (configurable 1–64 MiB; recorded) | 4 MiB default (recorded) |
| Transform | Streaming SHA-256 + byte count over the entire input, writing a small JSON summary (`bytes`, `sha256`) to `/sandman/out/summary.json` | Same transform |
| Output | Small (~100 B) verified output file returned through the normal result path | Same |
| Cache | Disabled by default (default 1 GiB cache cannot hold 50 GiB); optional cache-enabled cold/warm run with `-cache-max-bytes >= 64 GiB` | Separate cache subcase: 64 MiB file, 256 MiB cache, cold miss then warm hit |
| Topology | One worker process on the same host as the control-plane daemon over loopback HTTP (isolates software/digest/disk overhead; record if a remote host is used instead) | Same host loopback |
| Container | Minimal pinned image containing the streaming transform helper; exact image digest recorded | Same image |

The transform is deliberately a single-file streaming transform:

1. Read `/sandman/in/data/blob.bin` in buffer-sized reads until EOF, updating
   SHA-256 and the byte count; memory usage must not grow with file size.
2. Write `/sandman/out/summary.json` incrementally/atomically with the final
   byte count and lowercase SHA-256 digest.
3. Exit 0 only after the input reached EOF and the summary was flushed.

The input file is mounted read-only into the container after the worker has
stream-materialized it to worker scratch (or resolved it from the verified
cache) and verified its digest. The output summary is small on purpose: this
target measures bounded-memory input ingest, worker materialization, and
bounded-memory transform. Streaming *large outputs* back to the control
plane is a separate interface and is not claimed by this benchmark; a
transform that produces a huge output must not be used to claim a pass here.

### Unconstrained/local vs worker execution

The benchmark requires a worker placement so the control plane streams input
to a separate worker process with the configured memory limit. Use a
placement label (for example `stream-bench`) and register the worker with
that label, or an explicit host override, so placement is deterministic and
does not fall back to the daemon-local executor. The worker container is the
memory-limited execution participant; the worker process and control-plane
daemon are measured separately and must also stay bounded.

## Fixture design

- **Deterministic content.** Generate the file as a sequential stream of
  fixed blocks (default 1 MiB) from a seeded PRNG (for example xorshift64*
  seeded with a recorded constant), mixing the block index into each block so
  no blocks repeat and filesystem/sparse-file compression or hole punching
  cannot shortcut the I/O. A real non-sparse file is written; zeros or a
  sparse file are not acceptable fixtures.
- **Fixture verification.** While generating, compute the fixture SHA-256 and
  byte count and store them in a small sidecar/manifest (for example
  `<fixture-root>/blob.meta.json`). The fixture must be `fsync`ed before the
  measured run. The transform's output digest and byte count must equal this
  manifest; the post-run expected digest is not read from the transform.
- **Storage location.** Put the fixture, the control-plane repository state,
  and worker scratch on a filesystem with enough free space for the full
  pipeline. A 50 GiB run holds at least: fixture (1×), control-plane blob in
  the sandman store (1×), worker materialized input (1×), and optionally the
  worker cache copy (1×). Preflight requires **≥ 3.5× input size free**
  (≥ 175 GiB for 50 GiB) without cache and **≥ 4.5×** (≥ 225 GiB) with cache,
  plus inodes and container image space. If preflight fails, record
  `status: not_run` with the missing capacity; never skip the file silently
  or report a partial run as a pass.
- **Setup exclusion.** Fixture generation and repository ingest setup are
  excluded from `op_ms` (reported separately as `setup_ms` and
  `setup_disk_write_bytes`), but cleanup time and any failure to clean up are
  recorded. The measured operation starts with the job ready to dispatch and
  ends after the result is verified and the attempt settles.
- **Sparse/large-file safety.** Full-run fixture creation is opt-in and
  gated by an explicit full-mode flag or `SANDMAN_BENCH_STREAM_BYTES` set to
  the full size; a default test run never creates a 50 GiB fixture.

## Instrumentation

The harness emits one structured JSONL record per run using the existing
metrics schema conventions (`schemaVersion: 1`, `benchmark`, `mode`,
`metrics`; see [`benchmarks.md`](benchmarks.md)). Proposed benchmark name:
`BenchmarkWorkerStreamingTransform` (with a `cache` subcase or sub-benchmark
names such as `BenchmarkWorkerStreamingTransform/cache=cold` and `cache=warm`).

All metrics are per measured iteration, with setup excluded from `op_ms`
unless stated. "MiB" means bytes/1,048,576, matching existing harness
fields. Metrics marked *required* must be present on Linux; platform-only
sources are marked when missing instead of silently reporting zero.

| Area | Metric fields | Source / definition |
|---|---|---|
| Scale identity | `scale` (`smoke`, `full`, `custom`), `fixture_bytes`, `fixture_sha256`, `chunk_bytes`, `worker_memory_limit_bytes`, `cache_mode` (`disabled`, `cold`, `warm`), `topology` | Harness configuration and verified fixture manifest; `scale=full` only when the verified file is exactly 50 GiB |
| Wall time | `op_ms`, `wall_ms`, `setup_ms`, phase timings `transfer_ms`, `materialize_ms`, `transform_ms`, `result_ms`, `cleanup_ms` | Monotonic harness timer from dispatch to verified settlement; phases measured around the production streaming boundaries |
| Peak RSS | `daemon_peak_rss_mb`, `worker_peak_rss_mb`, `container_peak_rss_mb`, `peak_rss_mb` | `/proc/<pid>/status` `VmHWM` read before process exit for each separate process; container cgroup v2 `memory.peak` (or cgroup v1 `memory.max_usage_in_bytes` / Docker memory stats) read before container removal. `peak_rss_mb` is the maximum across daemon, worker, and container and names its component in `peak_rss_component` |
| Go memory | `daemon_heap_mb`, `worker_heap_mb`, `daemon_op_alloc_mb`, `worker_op_alloc_mb` | Go runtime `HeapAlloc` snapshot after settlement and cumulative allocation delta (reported, not used as the primary memory gate) |
| Disk writes and I/O | `disk_write_bytes`, `disk_read_bytes`, `write_syscall_bytes`, `read_syscall_bytes`, `fixture_bytes`, `bytes_materialized`, `bytes_transferred_payload`, `bytes_transferred_wire`, `scratch_peak_bytes`, `scratch_bytes_after_cleanup` | `/proc/<pid>/io` (`write_bytes`, `read_bytes`, `wchar`, `rchar`) for daemon and worker plus cgroup `io.stat` for the container; harness byte counters around HTTP bodies and materialized files; filesystem usage scan. `disk_*` can lag or read 0 on tmpfs/writeback; syscall counters and harness byte counters are always recorded alongside |
| CPU | `daemon_cpu_ms`, `worker_cpu_ms`, `container_cpu_ms`, `cpu_ms`, `cpu_user_ms`, `cpu_sys_ms`, `cpu_pct` | `getrusage`/`/proc/<pid>/stat` per process and cgroup `cpu.stat usage_usec` for the container; `cpu_pct = cpu_ms / op_ms × 100` (can exceed 100 with concurrency/GC) |
| Cache hit/miss | `cache_enabled`, `cache_max_bytes`, `cache_hits`, `cache_misses`, `cache_bytes_saved`, `cache_evictions`, `cache_evicted_bytes`, `cache_corruptions`, `cache_entries`, `cache_bytes`, `cache_refs_sent`, `cache_ref_misses`, `cache_full_shipments` | Worker's cache report/counters and control-plane shipment counters (cache refs vs full bytes); assert cold vs warm expectations explicitly |
| Correctness | `output_bytes`, `output_sha256`, `expected_bytes`, `expected_sha256`, `correct_bytes`, `correct_sha256`, `attempts`, `retries`, `fallback_shipments`, `digest_verified`, `oom_killed`, `result_ok` | Verified transform result against the fixture manifest, attempt/retry records, worker cache-miss fallback count, container exit/OOM state |
| Host context | `filesystem`, `free_bytes_before`, `free_bytes_after`, `host_cpu_count`, `page_cache_state`, `container_runtime_version`, `go_toolchain`, `commit` | Provenance for comparability; never infer pass/fail from host fields |

Peak RSS must be read from `VmHWM` (high-water mark), not current `VmRSS`,
and each measurement should run in a fresh process where possible so one
scenario's high-water mark does not bleed into another. The worker and
daemon are separate processes in this harness (unlike the in-process
`BenchmarkWorkerInputTransfer` loopback harness) so their peaks and I/O are
attributable.

## Pass condition

A run passes only when all of the following hold. Numeric targets are
**initial targets** to be re-baselined from measured full runs; the target
values are not measurements.

### Full run (50 GiB / 8 GiB limit, opt-in)

1. **Correctness and completion.** Exactly one datum attempt (`attempts == 1`,
   `retries == 0`, `fallback_shipments == 0`), exit 0, `oom_killed == false`,
   `digest_verified == true`; `output_bytes == expected_bytes ==
   53,687,091,200`; `output_sha256 == expected_sha256`; `correct_bytes` and
   `correct_sha256` are `true`; `bytes_materialized == 53,687,091,200`;
   `bytes_transferred_payload` equals the uncached input bytes (50 GiB for a
   cold cache-disabled run; 0 payload bytes for a verified cache hit).
2. **Bounded memory under the 8 GiB limit.** No component OOM-killed under
   the enforced 8 GiB container limit (swap disabled or capped to the same
   value; `memory_limit_enforced == true` is required). Initial targets:
   `daemon_peak_rss_mb <= 512`, `worker_peak_rss_mb <= 512`,
   `container_peak_rss_mb <= 256` (well under 1 GiB total headroom, 1/8 of the
   limit), with a hard failure if any component exceeds **1,024 MiB** or if
   the size-scaling check shows growth: measure the same harness at 1 GiB
   (or the scaled CI size) on the same host and require
   `full_peak_rss_mb <= small_peak_rss_mb + 256 MiB` for each component
   (`peak_rss_mb` uses the component maximum). A host that grows linearly
   with file size fails even if the 8 GiB limit happened not to be reached at
   50 GiB.
3. **Wall time / throughput.** Initial target: `wall_ms <= 1,024,000` ms
   (~17.1 min), equivalent to at least **50 MiB/s** effective throughput over
   the 50 GiB payload on the documented reference host (NVMe/local
   filesystem, loopback worker, recorded CPU count and container runtime).
   Record all phase timings and report achieved MiB/s; a slower host may
   still be a valid memory pass but must be labeled as failing the initial
   throughput target until the reference-host baseline is approved.
4. **Disk and I/O bound.** Worker scratch writes include the one streaming
   materialization of the input plus the small output:
   `worker_disk_write_bytes <= 1.10 × fixture_bytes + 64 MiB` and
   `bytes_materialized == fixture_bytes`; no duplicate whole-file copies. On
   a real (non-tmpfs) filesystem, `worker_write_syscall_bytes >= fixture_bytes`
   and control-plane/worker `read_syscall_bytes` reflect reading the source
   and transform input; `disk_write_bytes`/`disk_read_bytes` are recorded but
   not required to be nonzero on tmpfs or when writeback lags. Scratch is
   removed on exit (`scratch_bytes_after_cleanup == 0`).
5. **Cache expectations.** For the default cache-disabled full run:
   `cache_enabled == false`, `cache_hits == 0`, `cache_misses == 0`,
   `cache_bytes_saved == 0`, `cache_refs_sent == 0`. For the optional
   cache-enabled full run (`-cache-max-bytes >= 64 GiB`): the cold pass has
   `cache_misses >= 1`, `cache_hits == 0`, `cache_full_shipments >= 1`, and
   `cache_bytes_saved == 0`; the immediately following warm pass has
   `cache_hits >= 1`, `cache_misses == 0`, `cache_refs_sent >= 1`, zero
   input payload bytes re-shipped for the cached file (allowing only small
   protocol metadata), `cache_bytes_saved >= fixture_bytes`, and
   `cache_corruptions == 0`.
6. **CPU recorded.** `daemon_cpu_ms`, `worker_cpu_ms`, `container_cpu_ms`,
   and `cpu_pct` must be recorded for every pass; CPU is reported for
   regression comparison rather than having an independent hard ceiling,
   because digesting 50 GiB is intentionally CPU-consuming. A missing Linux
   CPU source is recorded as unavailable, not fabricated as zero.

### Scaled CI run (default bounded target)

The scaled target is the same workload and production code path with small
fixtures; it exists so CI can catch unbounded buffering without 50 GiB of
storage or minutes of runtime:

| Property | Scaled CI target (`smoke`) |
|---|---|
| Input file | 512 MiB single deterministic file (env-overridable for an explicitly labeled custom run) |
| Worker/container limit | 256 MiB; container swap disabled/capped |
| Buffer | 4 MiB |
| Correctness | Same exact byte-count and SHA-256 verification, one attempt, no fallback/retry |
| Memory targets | `daemon_peak_rss_mb <= 128`, `worker_peak_rss_mb <= 128`, `container_peak_rss_mb <= 128`, hard failure if any exceeds 256 MiB or OOMs; size scaling compared with a 64 MiB run requires peak growth ≤ 64 MiB per component |
| Wall time | Initial ceiling `op_ms <= 30,000` ms (512 MiB at ≥ ~17 MiB/s including setup-free transfer, digest, and transform; tighten after the first CI baseline) |
| Disk/IO | Worker materialization writes ≈ 1× input: `<= 1.10 × input + 16 MiB`; scratch cleaned |
| Cache subcase | 64 MiB file with 256 MiB cache: cold pass ships bytes and populates cache; warm pass sends `cacheRef` (zero input payload bytes), verifies digest, `cache_hits == 1`, `cache_misses == 0`, `cache_corruptions == 0`. Corrupt/miss fallback still produces the correct result with bounded memory |

Routine unit tests (`go test ./...`) must **not** run this benchmark or
create large fixtures; the scaled benchmark is an explicit `-bench` selection
(and may be skipped with a recorded reason on hosts without a container
runtime, never counted as a pass). The opt-in full 50 GiB run is never part of
unit CI, the default smoke suite, or release-check.

### Proposed harness interface (implementation follow-up)

The harness and environment knobs are implemented by the streaming work and
full runs exercise them; these commands are the intended interface:

```sh
# Scaled CI benchmark target (bounded ~512 MiB fixture, never 50 GiB):
SANDMAN_BENCH_STREAM_MODE=smoke \
  go test . -run '^$' -bench '^BenchmarkWorkerStreamingTransform$' \
  -benchtime=1x -count=1

# Explicit cache cold/warm subcase (small fixture):
SANDMAN_BENCH_STREAM_MODE=smoke SANDMAN_BENCH_STREAM_CACHE=1 \
  go test . -run '^$' -bench '^BenchmarkWorkerStreamingTransform/cache=' \
  -benchtime=1x -count=1

# Full opt-in run (explicit, heavy; only on a host with >= 3.5x input free
# space, NVMe/local ext4, Docker with 8 GiB memory limit, and several minutes):
SANDMAN_BENCH_STREAM_MODE=full \
SANDMAN_BENCH_STREAM_BYTES=53687091200 \
SANDMAN_BENCH_STREAM_WORKER_MEMORY=8g \
SANDMAN_BENCH_STREAM_METRICS_FILE=/tmp/streaming-full.jsonl \
  go test . -run '^$' -bench '^BenchmarkWorkerStreamingTransform$' \
  -benchtime=1x -count=3
```

A run whose `fixture_bytes` differs from 53,687,091,200 must record
`scale: custom` (or `smoke`) and must not be cited as the 50 GiB target.
Metric output should be evaluable by the existing structured metrics/budget
checker, with separate smoke and full budget sections (a required-record
rule must never require the 50 GiB record in smoke).

## Methodology and caveats

- **Design vs measured.** This document contains targets and illustrative
  threshold numbers only. The 50 GiB workload has not run; the full capture
  must record actual measured peak RSS, wall time, disk writes, I/O, CPU, and
  cache counters, plus limitations of the hardware actually available. Do not
  extrapolate a 512 MiB CI number into a 50 GiB claim or copy the old
  `WorkerInputTransfer` 10 GiB RSS/wire numbers as this workload's result.
- **Filesystem matters.** `disk_write_bytes` is often 0 on tmpfs and can lag
  on ext4; syscall counters and harness byte counters are the primary I/O
  evidence. Full runs should use a real local filesystem (ext4/NVMe or
   equivalent), record free space and filesystem type, and avoid a near-full
   filesystem (the initial large-scale capture showed strong distortion at
   98–99% full). Page cache is not dropped automatically: record free memory
   and whether fixture reads were cached; sequential 50 GiB reads are mostly
   device-bound, but a cached scaled run is representative only of warm I/O.
- **Host and container limits.** The 8 GiB claim requires an enforced cgroup
  memory limit (Docker `--memory=8g` with swap disabled or capped to the
  same limit), and the harness must read the container's cgroup memory peak
  before removal. If the runtime cannot enforce the limit or the container
  cannot be inspected, record `memory_limit_enforced: false` and do not
  qualify the run. The daemon and worker processes are measured separately;
  process-wide `VmHWM` from a combined in-process harness is not sufficient.
- **Single-sample noise.** Full runs are expensive; the initial target is
  one sample with phase timings, or three samples for a median/spread if the
  host time budget allows. Document that one sample is not a distribution.
  CI ceiling values should be generous and re-baselined after the first
  observed smoke/full measurements; never tighten budgets from a single
  noisy run.
- **Topology.** The baseline uses a local host worker over loopback so
  network bandwidth does not dominate or vary; a remote-worker run must
  record link speed/topology and is not directly comparable. The loopback
  HTTP framing still adds wire overhead, which is intentionally measured as
  `bytes_transferred_wire` vs payload bytes.
- **Output scope.** The benchmark's transform writes a small verified
  summary; it does not test streaming large outputs or arbitrary transform
  memory bugs outside the defined helper. A true streaming implementation
  must still be verified by correctness tests for exact digests, partial
  read/write failures, abort/cleanup, and cache corruption/miss fallback in
  the streaming implementation; those unit tests use tiny fixtures and stay
  out of the large benchmark.
- **Preflight and honesty.** The harness must report `status` (`passed`,
  `failed`, `skipped` with reason) and never report a pass when the fixture
  size, byte count, or memory-limit enforcement was not what was requested.
  Cleanup of the multi-tens-of-gigabytes fixture is explicit and timed.

## Relationship to existing benchmark budgets

The existing `WorkerInputTransfer` benchmark remains the record for the old
JSON/base64 loopback transfer path and its 10 GiB baseline. The bounded
transfer qualification fixtures and fault scenarios are implemented in
`transfer_qualification_bench_test.go` and
`transfer_qualification_fault_test.go`; measured bounded results, unrun
full-scale limits, and follow-up architecture choices are recorded in
[`benchmarks.md`](benchmarks.md#transfer-qualification-fixtures-100-gib-object--1m-small-files)
and [`qualification-evidence.md`](qualification-evidence.md). The full 50 GiB /
8 GiB cgroup worker-streaming qualification remains opt-in and unrun; record
its first full measurement with provenance rather than reusing these targets.

## Scaled worker materialization measurement

A scaled, opt-in benchmark now exercises the worker input streaming
materialization path with a generated fixture that is never held in memory:
`BenchmarkStreamingWorkerMaterialization` in
`streaming_transfer_bench_test.go`. It regenerates 4 MiB content-addressed
parts from a deterministic pattern, streams each part through
`materializeShippedFile` into a destination file while incrementally
verifying per-part and full-file SHA-256 and exact size, and records wall
time, throughput, total allocations, fixture size, and process `VmHWM` delta.

Measured on 2026-12-18 on reference capture hardware (AMD Ryzen Threadripper
PRO 5955WX, 32 logical CPUs, Linux x86_64, 1 GiB fixture in `/tmp` tmpfs,
one sample, Go 1.26.5):

```sh
SANDMAN_BENCH_STREAM_BYTES=1073741824 \
  go test -run '^$' -bench '^BenchmarkStreamingWorkerMaterialization$' \
  -benchtime=1x -count=1 -benchmem -v .
```

| Metric | Observed |
|---|---|
| Fixture size | 1024 MiB (1,073,741,824 bytes; 256 parts of 4 MiB) |
| Wall time | 2,498 ms (2.622 s/op) |
| Throughput | 409.86 MB/s |
| Total allocations during materialization | 16.08 MB (`16,864,664 B/op`, 329 allocs/op) |
| Process `VmHWM` delta | 0.5625 MiB |
| Logical bytes written | ~1024 MiB (tmpfs; no block-device write counter) |
| Result | PASS; full-file digest and exact size verified |

This demonstrates bounded memory on the scaled fixture: materializing 1 GiB
allocated about 16 MiB of total object memory and did not grow process peak
RSS by more than about 1 MiB during the measured phase. It is **not** the
full 50 GiB / 8 GiB-cgroup qualification run defined above: the host has
436 GiB RAM, `/tmp` is tmpfs, no enforced 8 GiB cgroup limit was active, and
a streaming transform container was not exercised. Those limitations mean
this result must not be presented as a 50 GiB pass; a full qualification run
still requires the cgroup-enforced 8 GiB worker, 50 GiB fixture on real local
filesystem, container cgroup peak memory readback, and an actual streaming
transform as specified in the workload section.

## Failure, cancellation, and backpressure qualification

The bounded deterministic scenarios in `transfer_qualification_fault_test.go`
exercise the production streaming upload/download routes, worker streaming
materialization, and worker cache against adverse conditions without Docker,
a WAN, or large fixtures:

- `TestTransferQualificationWorkerInterruption` drains a worker during an
  in-flight streamed input download and also interrupts a download mid-part,
  verifying `503 worker_draining` for new work, no partial destination/temp/
  cache residue, and exact retry materialization/cache population.
- `TestTransferQualificationSlowNetwork` throttles `client.StreamUpload` with
  `MaxBytesPerSecond` and holds progress mid-body while fast upload/read
  operations complete, then verifies staging cleanup, monotonic progress, and
  exact digest/size round-trip.
- `TestTransferQualificationBackpressure` gates an upload request body and a
  download response writer, verifying <=64 KiB read/write chunks, no
  whole-object buffering, concurrent progress, and exact resume.
- `TestTransferQualificationFairness` stalls one upload while concurrent
  uploads/downloads complete on the same daemon/commit and verifies no lost
  commit ops or starvation.
- `TestTransferQualificationCancellation` cancels a single-request upload, a
  resumable chunk mid-body, and a download, verifying staging cleanup,
  part/offset rollback, exact retry/resume, and no state damage.
- `TestTransferQualificationCacheReclamation` covers deterministic LRU cache
  eviction, `cacheRef` miss + full reship, stale temp cleanup on reopen, and a
  non-fatal cache write fault during materialization.
- `TestTransferQualificationDiskPressureRecovery` verifies safe reclaim of old
  scratch and unreferenced CAS blobs while preserving committed transfer
  state and active upload staging, critical admission pause, reclaim-fault
  recording/recovery, and a post-recovery streaming store transfer.

Run them with `scripts/benchmarks.sh --transfer-faults` or
`CGO_ENABLED=0 go test -count=1 -run '^TestTransferQualification' -timeout 5m .`.
Observed bounded results, commands, and caveats are recorded in
[`benchmarks.md`](benchmarks.md#transfer-failure-cancellation-backpressure-fairness-and-recovery-scenarios).
These are loopback/in-process fault shims, not a substitute for the opt-in
100 GiB / 1M-file benchmarks or a real WAN/disk-full soak qualification.
