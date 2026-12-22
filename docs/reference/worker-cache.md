 # Worker input caching and scheduler affinity

Status: Stable — current local content-addressed worker input-cache and
scheduler-affinity contract; the cache is rebuildable derived state and
disabled by default.

See [`ADR 0014`](../adr/0014-transfer-and-locality-decision.md) for the
transfer/locality architecture decision comparing locality scheduling,
shared read-only object storage, and worker-to-worker transfer.

Worker cache ownership and lifecycle (local worker state, rebuildable
authority, no daemon backup, eviction retention, reset, GC eligibility,
consistency, diagnostics, and schema contract) are declared separately in the
[state-ownership.md](../operations/state-ownership.md#worker-local-state-outside-the-daemon-state-directory)
registry table.

Execution hosts can keep a local content-addressed cache of the input file
blobs their datums read. The cache is **rebuildable derived state**: it is
never treated as proof of correctness, and every read is verified against
the requested SHA-256 digest. The default worker has no cache configured and
behaves exactly as before.

## Configuration

The cache is disabled unless a directory is configured. Configure it with
worker flags or environment variables (flags take precedence):

| Flag | Environment variable | Default | Meaning |
|---|---|---|---|
| `-cache-dir` | `SANDMAN_WORKER_CACHE_DIR` | empty (disabled) | Local cache directory. A non-empty value enables caching. |
| `-cache-max-bytes` | `SANDMAN_WORKER_CACHE_MAX_BYTES` | `1073741824` (1 GiB) | Total cached object bytes. Larger shipments are not cached; LRU eviction enforces the limit. |
| `-cache-max-age` | `SANDMAN_WORKER_CACHE_MAX_AGE` | `0` (no age limit) | Evict entries whose last use is older than this Go duration (for example `24h`). |

Invalid numeric/duration environment values fail worker startup with a clear
configuration error. The cache directory is local to the worker and is never
reported to the control plane; only content digests and counters are
reported.

## Behavior

- **Storage layout.** Objects live under `<cache-dir>/objects/` named by the
  lowercase hex SHA-256 of their content. Entries are written to unique temp
  files in the same directory and atomically renamed, so concurrent writers
  (goroutines or processes) cannot tear or partially overwrite an entry.
- **Verification.** On a cache hit the worker reads the object, recomputes
  its SHA-256, and only materializes data whose digest matches. A mismatch
  (corruption or tampering) increments the corruption counter, removes the
  bad entry, and is treated as a miss. Shipped files carrying a digest are
  also digest-checked before materialization; a mismatch fails the attempt.
- **Eviction.** Limits are enforced deterministically on open, after each
  store, and on access for expired entries. Age-expired entries are removed
  first; then least-recently-used entries (last-use timestamp) are removed
  until total bytes fit the size limit. Ties break by digest order.
- **Transfer savings.** A cache-enabled worker advertises its digests and
  counters to the control plane (`POST /api/v1/hosts/cache`). When the
  control plane ships a datum attempt to an eligible host that advertised a
  file digest, it sends a digest reference (`cacheRef=true`, no bytes)
  instead of the file content. The worker must resolve it from its verified
  cache. If the entry was evicted, expired, or corrupted, the worker returns
  `missingInputs` without starting a container; the control plane re-ships
  the full bytes once and retries. Workers that never advertised caching are
  never sent digest references.
- **Scheduler affinity.** When a job must be placed on a registered worker
  (placement label and/or GPU request), the scheduler computes the job's
  input content digests as hints and prefers, among hosts that already
  satisfy every hard constraint, the host advertising the most matching
  digests. Placement labels, GPU capacity/allocation, heartbeat liveness, and
  resource constraints always take precedence; hints never make an
  ineligible host eligible. With no hints (or no cached hosts) ordering is
  unchanged and deterministic.

- **Locality cost model (opt-in).** `placement-policy-v3`
  (`scheduling.locality.enabled=true`) models the verified cache path first:
  a fresh cache report turns matching input bytes into a `worker_cache` path
  with zero transferred bytes and an explicitly `modeled` (never observed)
  savings/time estimate; stale reports route over the control-plane stream
  with no optimistic credit. See
  [worker-placement.md](../operations/worker-placement.md#opt-in-locality-aware-scheduling-and-transfer-cost-model-v3).

## Metrics

`GET /api/v1/metrics` emits fleet-wide, label-free series aggregated across
live workers reporting a cache:

| Metric | Type | Meaning |
|---|---|---|
| `sandman_worker_cache_enabled_hosts` | gauge | Live workers with input caching enabled. |
| `sandman_worker_cache_entries` | gauge | Cached objects across live workers. |
| `sandman_worker_cache_bytes` | gauge | Cached bytes across live workers. |
| `sandman_worker_cache_hits_total` | counter | Verified cache hits. |
| `sandman_worker_cache_misses_total` | counter | Cache misses (absent, expired, or corrupted). |
| `sandman_worker_cache_bytes_saved_total` | counter | Input bytes not re-transferred due to verified hits. |
| `sandman_worker_cache_evictions_total` | counter | Entries evicted by size or age limits. |
| `sandman_worker_cache_evicted_bytes_total` | counter | Bytes evicted from worker caches. |
| `sandman_worker_cache_corruptions_total` | counter | Stored entries failing digest verification and discarded. |

No worker names, addresses, paths, or digests appear as metric labels or
values. Counters are summed from the reports of live workers, so a worker
leaving the fleet removes its contribution; treat them as operational
indicators rather than durable billing counters.

## API

`POST /api/v1/hosts/cache` (authenticated with the shared worker token when
configured) accepts:

```json
{
  "name": "worker-1",
  "enabled": true,
  "digests": ["<sha256-hex>"],
  "hits": 10,
  "misses": 2,
  "bytesSaved": 4096,
  "evictions": 1,
  "evictedBytes": 1024,
  "corruptions": 0,
  "entries": 4,
  "bytes": 8192,
  "maxBytes": 1073741824
}
```

Only valid 64-character lowercase hex digests are retained; reports for
unregistered hosts are rejected. A report with `enabled: false` clears any
previously advertised digests (for example after a worker restarts without a
cache). Heartbeat registration preserves cache state across refreshes and
cache reports are not heartbeats: liveness still comes only from
`POST /api/v1/hosts`.

## Safety notes

- Cache presence is only a scheduling/transfer hint. Correctness rests on
  SHA-256 verification of every cached or shipped file, and any miss or
  corruption falls back to a normal full shipment.
- Cached data is rebuildable derived state: deleting the cache directory is
  always safe and costs only re-transfer on the next run.
- `TestTransferQualificationCacheReclamation` (`transfer_qualification_fault_test.go`)
  covers deterministic LRU eviction during worker streaming materialization,
  `cacheRef` miss + full reship after eviction, stale `.tmp-*` reclamation on
  reopen, and a cache-directory write fault that remains non-fatal to input
  materialization. Run it with
  `CGO_ENABLED=0 go test -count=1 -run '^TestTransferQualificationCacheReclamation$' .`
  or `scripts/benchmarks.sh --transfer-faults`.
- No secrets or host paths are stored in cache reports or metrics; cached
  objects are created with owner-only permissions (`0600` files, `0700`
  directories) under the operator-chosen cache directory.
