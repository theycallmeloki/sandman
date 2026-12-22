# Log retention, bounded queries, and the job index

 This document defines the operational bounds for job logs and job/metrics
 queries, and the checked-in 100k-job benchmark that proves dispatch and API
 cost stays bounded as job history grows. The `logs` and `indexes` roots are
 declared (authority, backup inclusion, restore, retention, reset, GC, checks,
 and schema contract) in [state-ownership.md](state-ownership.md).

## Log rotation and retention

Each job's captured output is a JSONL file at `<state>/logs/<jobid>.jsonl`.

- **Rotation**: when appending a line would grow the active file past
  `MaxBytes`, the active file is renamed to `.1`, older archives shift
  (`.1` → `.2`, …), and archives beyond `MaxBackups` are removed. A job's
  on-disk log is therefore bounded by `MaxBytes * (MaxBackups + 1)`.
  Opening an already-oversized log (from an earlier release) rotates it
  before appending, so existing logs are brought into bounds safely.
- **Retention**: logs (active and rotated) older than `Retention` are
  deleted for terminal jobs and for log files whose job record is already
  gone. Logs of running, queued, standby, paused, or otherwise live jobs
  are always preserved, as are logs whose job or file timestamp falls
  inside the retention window. The sweep is applied lazily before a log
  query (`maybeSweepLogs`) and runs at startup/hourly through
  `startLogRetention`, which `startJobRetention` invokes (the daemon's
  existing retention lifecycle hook in `cmdDaemon`).
- `POST /api/v1/logs/prune` (and `client.PruneLogs`) runs an explicit
  retention sweep. The JSON body accepts `olderThan`, `dryRun`, `limit`
  (bounded page of job ids, 0 = all), and `after` (cursor); the response
  reports `logs`, `hasMore`, and `next`.

Defaults and configuration (environment variables; per-daemon tests may
use `configureLogs`):

| Setting | Env var | Default | Meaning |
|---|---|---:|---|
| `Retention` | `SANDMAN_LOG_RETENTION` | `168h` | keep logs for terminal jobs this long |
| `MaxBytes` | `SANDMAN_LOG_MAX_BYTES` | `16 MiB` | rotate a job's active log past this size |
| `MaxBackups` | `SANDMAN_LOG_MAX_BACKUPS` | `3` | archives kept per job |
| `QueryLimit` | `SANDMAN_LOG_QUERY_LIMIT` | `10000` | default lines for job/pipeline/datum queries |
| `QueryGlobalLimit` | `SANDMAN_LOG_QUERY_GLOBAL_LIMIT` | `1000` | default lines for an unfiltered global query |
| `QueryMaxLimit` | `SANDMAN_LOG_QUERY_MAX_LIMIT` | `100000` | hard cap on an explicit `limit`/`tail` |
| `QueryMaxBytes` | `SANDMAN_LOG_QUERY_MAX_BYTES` | `8 MiB` | bytes read per query |
| `QueryTimeout` | `SANDMAN_LOG_QUERY_TIMEOUT` | `10s` | wall-time budget per query |
| `QueryMaxJobs` | `SANDMAN_LOG_QUERY_MAX_JOBS` | `256` | candidate jobs inspected per query |

## Log query bounds

`GET /api/v1/logs` keeps the existing response shape (`{"lines": [...]}`)
and existing filters (`pipeline`, `job`, `datumPath`, `datum`, `since`,
`follow`) and adds bounded controls:

- `since=<duration>` / `until=<duration>`: relative time range (exclude
  lines older than `now-since` / newer than `now-until`).
- `limit=<n>`: return the oldest-first slice starting after `offset`,
  capped by `QueryMaxLimit` (default `QueryLimit` or `QueryGlobalLimit`).
- `offset=<n>`: skip matching lines for explicit pagination.
- `tail=<n>`: return the newest `n` matching lines (oldest-first order).
- `timeout=<duration>`: per-query deadline (also bounded by the request
  context deadline).

When a bound stops a query early the response carries
`X-Sandman-Logs-Truncated: true` and
`X-Sandman-Logs-Truncated-Reason: limit|bytes|timeout`.
`client.QueryLogs` exposes the same parameters and returns the headers as
`LogResult{Truncated, Reason}`.

An unfiltered query never loads every line of every job: candidate jobs
are capped (`QueryMaxJobs`, newest first), the global default is a bounded
tail, each file read is bounded by line/byte/time budgets, and tail reads
seek only the end of each active/rotated file. Queries over a job's chain
include rotated archives in chronological order. Follow mode remains a
live NDJSON stream bounded by client disconnect.

## Rebuildable job index

Every job listing, metrics count, and retention sweep reads the durable
index at `<state>/indexes/jobs.jsonl` instead of scanning every
`<state>/jobs/*/job.json`:

- Format: a JSON header line (`{"format":"sandman.job.index","version":1}`)
  followed by one checksummed line per put/delete (`crc` over the payload
  JSON). A delete is a tombstone.
- Updates: `saveJob` appends a put after the authoritative record is
  written; `deleteJob`, `deleteCommit`, `deletePipeline`, and `reset`
  remove/tombstone entries. An index write failure logs/removes the index
  file and never fails the authoritative job save; the next query rebuilds.
- Rebuild: if the index file is missing, unreadable, has a bad header, a
  torn trailing line, malformed JSON, or a checksum mismatch, the daemon
  scans the authoritative job records, rebuilds the in-memory projection,
  and atomically rewrites the index file.
- Authority: job records remain authoritative. A full listing reloads the
  page's records for transform/input snapshots; a page validates that each
  indexed job still has a parseable record and removes ghosts lazily.
- Secondary posting lists: output commit, pipeline (with version counts),
  pipeline-active (`queued`/`running`), state, and input commit (the
  prerequisite list consumed by impact queries) select the smallest
  applicable bucket for filtered listings instead of scanning the whole
  index. Trace/lineage producer lookup and comparison output-commit
  resolution use the output/job indexes with an explicit sorted-directory
  fallback only when the durable index is missing or the job directory
  changed after it.
- Listing limits: `GET /api/v1/jobs` and `/api/v1/jobs/query` accept
  `limit` (default 1000, max 10000), `offset`, and `cursor` (keyset cursor
  from `nextCursor`). The legacy route returns the JSON array and reports
  `X-Sandman-Total`, `X-Sandman-Limit`, `X-Sandman-Offset`,
  `X-Sandman-Truncated`, and `X-Sandman-Next-Cursor`; `format=page` or
  `/api/v1/jobs/query` returns `{jobs,total,limit,offset,nextCursor,hasMore}`.
  Existing filters (`pipeline`, `outputCommit`, `state`, `inputCommit`,
  `full`, `history`) and newest-first sort order are preserved.
- Job retention (`pruneJobScratch`/`pruneJobsH`) walks the index in
  id-sorted bounded batches, accepts `limit`/`after` for paged sweeps, and
  never loads all historical job records.
- Metrics (`GET /api/v1/metrics`) derives `sandman_jobs{state=...}` from
  the index's per-state counts (still TTL-cached) and GC/state lookups use
  the index, so dispatch and scrapes do not walk historical job records.

## 100k-job benchmark

Run the focused benchmark with:

```sh
export PATH="$HOME/.local/bin:$PATH"
export GOTOOLCHAIN=go1.26.5
go test . -run '^$' -bench '^BenchmarkJobQueryBounds$' -benchtime=1x -count=1
```

It generates 100,000 terminal job records deterministically in a temp
directory, builds the index once before timing, and measures four
operations over that history:

- `dispatch`: the trigger duplicate check (`hasRunningJobWithInputs`).
- `api_list_page`: `GET /api/v1/jobs?limit=100` (legacy array route).
- `api_page_query`: `GET /api/v1/jobs/query?pipeline=bench-pipeline&state=success&limit=100`.
- `metrics`: `GET /api/v1/metrics` with the gauge cache invalidated each
  iteration so counts are re-derived from the index.

Measured baseline (2026-12-16, Linux x64, AMD Ryzen Threadripper PRO
5955WX; 100,000 jobs; fixture generation excluded; `-benchtime=1x`):

| Operation | `op_ms` | `op_alloc_mb` | `B/op` | `allocs/op` |
|---|---:|---:|---:|---:|
| `dispatch` | 0.00275 | 0.006 | 12,568 | 21 |
| `api_list_page` | 14.11 | 0.322 | 343,400 | 1,923 |
| `api_page_query` | 11.33 | 0.282 | 301,736 | 1,933 |
| `metrics` | 0.289 | 0.076 | 86,144 | 481 |

Fixture: 100,000 files, ~45 MB generated record payload; `setup_ms`
~162 ms; heap after ~45 MB; peak RSS ~964 MB (includes the test process
and fixture generation). Index build is a one-time startup/rebuild cost,
not part of any query path; list/page cost scales with the fixed page
size plus one index scan, and dispatch/metrics stay sub-millisecond.

The benchmark is a Go `Benchmark*` function, so a routine `go test .`
never runs it; default tests use small fixtures and remain fast.
