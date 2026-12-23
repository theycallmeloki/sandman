# ADR 0014: Transfer and locality architecture decision (spike)

- Status: Proposed (spike decision note). Follow-up bounded slices now exist:
  deterministic locality scheduling/placement policy v1 and opt-in v2/v3,
  verified worker cache, control-plane streaming/resumable uploads, and an
  opt-in daemon-written filesystem object-store mirror/migration; shared
  worker read transports and worker-to-worker transfer remain unimplemented
  and gated (see
  [feature-boundaries.md](../architecture/feature-boundaries.md#shared-object-storage-and-worker-transfer)).
- Date: 2026-12-21
- Scope: Transfer and locality architecture decision, with bounded
  qualification evidence.
- Related: [`streaming-transfer.md`](../contributing/streaming-transfer.md),
  [`worker-cache.md`](../reference/worker-cache.md),
  [`worker-placement.md`](../operations/worker-placement.md),
  [`adr/0006-worker-placement-scoring.md`](0006-worker-placement-scoring.md),
  [`adr/0008-source-connectors.md`](0008-source-connectors.md),
  [`benchmarks.md`](../contributing/benchmarks.md),
  [`benchmark-baselines.md`](../contributing/benchmark-baselines.md),
  [`qualification-evidence.md`](../contributing/qualification-evidence.md),
  [`security/sandman-threat-model.md`](../concepts/sandman-threat-model.md)

## Summary and recommendation

This note compares three ways to reduce worker input transfer cost and
latency as Sandman fleets grow beyond a single host:

1. **Shared read-only object storage** — workers read immutable,
   digest-addressed commit objects from a shared filesystem or read-only
   object-store endpoint instead of receiving them from the control plane.
2. **Worker-to-worker transfer** — a worker that already holds a verified
   cached object serves it to peer workers, with the control plane continuing
   as authority and fallback.
3. **Locality scheduling** — place eligible jobs on workers that already
   hold verified input bytes (or are otherwise a better match by load,
   transfer estimate, queue, history, health, and affinity), while keeping
   the existing control-plane streaming path as the data transport.

**Recommendation: choose locality scheduling first; do not implement shared
read-only object storage or worker-to-worker transfer in this spike.** The
repository already has the foundation for locality: a content-addressed
store, verified local worker caches with `cacheRef` and digest-verified
fallback, and the deterministic `placement-policy-v1` scheduler with explain
output. Shared storage and peer transfer add new infrastructure, security
boundaries, and operational failure modes without repository evidence that
the current control-plane transfer path or worker-cache hit behavior is the
limiting factor at fleet scale.

The three options are not mutually exclusive. The recommended sequence is:

1. **Now:** validate and operate locality scheduling and the existing verified
   worker cache; instrument real fleet transfer and cache-hit behavior.
2. **After measured gates are met:** evaluate a read-only shared-object
   read path as an additive, capability-negotiated transport option if
   control-plane relay bandwidth/latency or repeated cold reads are measured
   bottlenecks.
3. **Later, only with strong evidence and security hardening:** evaluate
   worker-to-worker transfer for warm-cache fleets on constrained links,
   after worker identity/transport hardening and peer-protocol failure tests.

This is a **decision note only**. No runtime behavior, wire contract,
configuration, or production code changes are part of this decision note.

## Scope, evidence standard, and non-claims

This spike bases its comparison on repository documentation, source
assumptions, and the measured evidence checked in under
`testdata/benchmarks/` and the bounded qualification harnesses. It does not
claim:

- that a 100 GiB large-object run, 1M-file transfer run, 50 GiB / 8 GiB
  cgroup worker-streaming run, or real multi-host/WAN transfer has been
  completed — see the explicit unrun limits in
  [`benchmarks.md`](../contributing/benchmarks.md) and
  [`streaming-transfer.md`](../contributing/streaming-transfer.md);
- that a shared read path (worker direct read of shared storage) or
  worker-to-worker transfer has been prototyped or measured. The opt-in
  filesystem object-store mirror/migration is daemon-written derived storage
  only and provides no worker read path
  ([shared-object-storage.md](../operations/shared-object-storage.md));
- that the bounded loopback smoke/fault results predict multi-host throughput
  or WAN behavior;
- that worker caches have a measured hit-rate or bytes-saved benefit at
  large scale (the 64 MiB cache subcase in
  [`streaming-transfer.md`](../contributing/streaming-transfer.md) is a design target,
  not a recorded measurement);
- that source connectors are absent: they are implemented runtime features
  ([source connectors](../connectors/README.md), ADR 0008, and
  [ADR 0025](0025-cloud-object-storage-connector-abstraction.md)); this spike
  does not treat them as a shared-storage transport, and provider-specific
  real-cloud/workload-identity qualification remains optional/operator-managed.

All benchmark numbers cited below are single-sample or bounded-fixture
evidence unless stated otherwise. Where a number is a target or design
threshold, it is labeled as such. Do not turn a tmpfs, loopback, in-process
smoke result into a multi-host or full-scale claim.

## Measured workload evidence available today

### Transfer and materialization measurements

| Evidence | What was measured | Representative result | Caveats and what it does **not** show |
|---|---|---|---|
| `BenchmarkWorkerInputTransfer` full baseline (10 GiB, 16 files, 64 MiB chunks) | Legacy JSON/base64 inline `shipFile.Data` shipment over loopback, old path without container or worker-disk materialization | 106,068.84 ms wall; 96.54 MiB/s; 1,030.31 MB process peak RSS; ~14.32 GB write syscalls (~1.33× payload base64/JSON); 0 disk writes in the capture | In-memory JSON path, single loopback host, no streaming materialization or cgroup limit; its peak RSS motivated the streaming target; it is **not** a 50 GiB result |
| Legacy inline optimization (64 MiB, 4 × 16 MiB shipments) | `execOnHost` streamed JSON/base64 writer; before/after comparison | 628.3 ms vs 694.3 ms; 101.9 MiB/s vs 92.17 MiB/s; peak RSS 155.8 MB vs 234.4 MB; ~89.5 MB wire bytes per 64 MiB payload | Receiver still decodes base64 JSON; not the streaming-parts contract; loopback |
| `BenchmarkStreamingWorkerMaterialization` (1 GiB, scaled) | Streaming materialization of 256 content-addressed 4 MiB parts with per-part/full SHA-256 and exact size verification | 2,498 ms; 409.86 MB/s; 16.08 MB total allocations (`16,864,664 B/op`); 0.5625 MiB `VmHWM` delta; PASS | Scaled tmpfs fixture on a 436 GiB host; no enforced 8 GiB cgroup, no container transform, no 50 GiB fixture; **not** a 50 GiB qualification |
| `BenchmarkLargeObjectTransfer` smoke (64 MiB) | Production HTTP streaming upload/download via the real commit/store path, bounded staging and atomic CAS rename | op 125.7 ms; upload 75.9 ms (~843.5 MiB/s); download 46.1 ms (~1,388.5 MiB/s); peak RSS 25.6 MB (delta 4.9 MB); 1 object; 9 metadata files / 2,133 B; 0 staging residue | Generated loopback source on tmpfs; no NIC/WAN; no 100 GiB run (full preflight requires non-tmpfs and failed on `/tmp` by design) |
| `BenchmarkSmallFileTransfer` smoke (1,000 × 256 B) | Production HTTP streaming upload, commit/per-file metadata, spot-check downloads | op 473.8 ms; upload 440.3 ms + admin 30.9 ms; p50/p95 upload latency 0.416/0.662 ms; 2,110.8 files/s; peak RSS 27.5 MB; metadata 45 files / 361.5 B per file (141.22% of payload); 0 residue | Loopback tmpfs; 256 B payload is metadata-dominated; 1M-file full run is unrun; single-revision 1M-file open-commit path is a separate metadata-scaling risk |
| Bounded transfer fault suite (`TestTransferQualification*`) | Worker drain/interruption, slow network, backpressure, fairness, cancellation, cache LRU/reship, disk-pressure recovery | All passed in 0.353 s; upload reads and download writes ≤ 64 KiB; drain keeps in-flight work and returns `503 worker_draining` for new work; cache eviction + `cacheRef` miss + full reship; disk-pressure recovery preserves committed/active state | Deterministic loopback/in-process shims with 8–512 KiB payloads; no packet loss, DNS failure, TCP resets, real ENOSPC, or multi-host WAN |
| Streaming worker target (50 GiB / 8 GiB) | Design target for bounded-memory streaming transform and worker materialization | Targets only (no 50 GiB run recorded) | Must be qualified by the transfer qualification work; scaled results must never be reported as the 50 GiB pass |

Related evidence lives in
[`benchmarks.md`](../contributing/benchmarks.md#transfer-qualification-fixtures-100-gib-object--1m-small-files),
[`streaming-transfer.md`](../contributing/streaming-transfer.md), and
[`qualification-evidence.md`](../contributing/qualification-evidence.md) (E14).

### Worker cache and locality measurements

The worker cache is implemented as a local, rebuildable content-addressed
store with digest verification, LRU/age eviction, atomic temp-file
publication, and `cacheRef` shipment where the control plane sends a digest
reference instead of bytes only to workers that advertised the digest. A
miss returns `missingInputs` and the control plane re-ships the full bytes
once. The default cache is disabled; when enabled, the default maximum is
1 GiB (`SANDMAN_WORKER_CACHE_MAX_BYTES`), so a single 50 GiB input cannot be
cached under the default limit. Cache counters and digests are advertised to
the control plane via `POST /api/v1/hosts/cache`; digest verification is the
correctness guard and cache contents are never proof of correctness.

What is **measured**:

- A bounded 96 KiB cache reclamation scenario proves deterministic LRU
  eviction, stale temp cleanup, `cacheRef` miss + full reship, and a
  non-fatal cache write fault during materialization
  (`TestTransferQualificationCacheReclamation`).
- 64 MiB large-object and 1,000-file transfer smoke runs show the control
  plane/store path stays bounded in memory; they do not exercise a
  cache-enabled warm hit at fleet scale.
- Placement scoring and cache affinity have deterministic unit/explain/parity
  tests (`placement_score_test.go`, `placement_scoring_parity_test.go`,
  `placement_eligibility_resources_test.go`, `placement_layout_parity_test.go`,
  `placement_v2_test.go`, `locality_cost_test.go`,
  `placement_explain_test.go`, `cache_affinity_test.go`): hard constraints and
  overrides win, stale reports contribute zero cached bytes, cache misses fall
  back, ties break deterministically, and explain renders the stored decision
  without rescoring. Fixed-snapshot synthetic microbenchmarks
  (`placement_benchmark_test.go`, documented in
  [`benchmarks.md`](../contributing/benchmarks.md)) report `ns/op` and
  allocations for v1/v2/v3 evaluation and registry snapshots; fleet-scale
  placement latency remains unmeasured.

What is **not measured**:

- warm-cache hit rate, bytes saved, eviction pressure, or tail latency across
  a multi-worker fleet;
- cache advertising/report payload and control-plane overhead for large
  digest sets;
- placement queue/load balancing under real heterogeneous fleets;
- the 50 GiB cache-enabled cold/warm target (design only) or a 100 GiB
  large-object full run.

### Placement, source, and security assumptions

- [`placement-policy-v1`](../operations/worker-placement.md) is deterministic and
  explainable: administrative drain/disable and hard constraints (liveness,
  health, labels, GPUs, known capacity fit, required affinity/anti-affinity,
  `avoidHosts`, host pin) are applied before scoring; eligible workers are
  scored on load (250), cached input bytes (250), transfer estimate (150),
  queue delay (150), historical duration (100), health (50), and soft affinity
  (50). Stale/missing metrics are explicitly landed in `unknownMetrics` or
  defaults rather than fabricated. Unconstrained jobs keep local execution.
  The policy and explain surfaces exist in this tree, but there is no
  fleet-scale performance measurement of the resulting scheduling decisions.
- Transfer currently goes worker ← control plane over HTTP. For a worker that
  advertises `streamInputs`, the control plane sends an ordered list of CAS
  part digests and the worker streams each part from
  `/api/v1/objects/<digest>` with 64 KiB buffers, verifies per-part and
  full-file SHA-256/size, and publishes atomically. Older workers keep the
  legacy inline `shipFile.Data` JSON/base64 contract. Workers never share
  daemon state files.
- Source connectors are implemented compiled-in control-plane adapters
  (ADR 0008 / ADR 0025; [connector guides](../connectors/README.md)):
  adapter code resolves credentials from secret references, streams verified
  content into content-addressed staging, and commits through the normal
  commit/publication path. Any shared storage or peer transfer must not
  become a connector credential path or expose source credentials to
  workers/containers.
- Security baseline is a single-team trusted LAN with explicit auth modes:
  optional Basic Auth, an opt-in bounded `rbac`/session/OIDC slice with
  partial route authorization, an optional shared worker token
  (`SANDMAN_WORKER_TOKEN`, default off, additive header), no TLS by default,
  no per-worker identity/mTLS, no complete RBAC or tenancy, and `/exec` has
  no authentication unless the shared worker token is configured. Secrets are
  excluded from backups/logs and
  worker cache files are created `0600` under `0700` directories. Any new
  worker-reachable data endpoint or shared-store credential broadens this
  boundary and must be assessed against the
  [threat model](../concepts/sandman-threat-model.md) and its deferral
  conditions.

## Current path in one picture

```text
control-plane CAS (authoritative, immutable blobs)
        │  HTTP streaming /api/v1/objects/<digest> (64 KiB buffers, digest verify)
        ▼
remote worker scratch  ──► optional local cache (verified, LRU, rebuildable)
        │
        ▼
transform container (read-only input mount)

Placement today: hard constraints → placement-policy-v1 score → stored/explained decision
Cache hint:      worker advertises digests → control plane may send cacheRef
Fallback:        cache miss/corruption → control plane re-ships full bytes once
```

The data path is control-plane mediated. The locality mechanism currently
only influences **which** worker is chosen; it does not move bytes off the
control-plane path and does not assume any peer or shared filesystem.

## Option A: Shared read-only object storage

### Option A design shape

The control plane remains the publication and GC authority. Immutable
commit blobs identified by SHA-256 are exposed through a read-only shared
store that workers can read directly — for example a read-only shared
filesystem view of the object tree, or a read-only object-store endpoint
keyed by digest. Workers resolve the ordered part digests from the existing
`streamInputs` request and read the bytes from the shared store instead of
`/api/v1/objects/<digest>`, then perform the same per-part/full digest,
size, and atomic-publication checks. Workers that lack the shared-store
capability or that see a read error fall back to the existing control-plane
HTTP streaming path.

This option changes only the **read transport**, not object identity,
commit publication, replay, manifests, or the worker cache contract. A
shared store must be read-only from the worker's perspective; the control
plane continues to own writes, atomic publication, deduplication, retention,
and GC.

### Option A benefits

- Removes the control plane from the bulk data path and can fan out reads
  across workers without consuming daemon CPU, memory, or HTTP connection
  slots for every byte.
- Fits the existing content-addressed model: objects are immutable and
  digest-verified, so a stale or corrupt read is detectable and retriable
  with the existing HTTP fallback.
- Supports large objects and many readers naturally if the shared storage
  has the required bandwidth, with no whole-object buffering on the worker.
- Does not require worker-to-worker trust or peer discovery; the trust
  boundary is between each worker and the shared store.
- Composes with locality scheduling and the local worker cache: the cache
  can absorb repeated local reads, while the shared store absorbs
  cross-worker reads.

### Option A costs, tradeoffs, and risks

- **New infrastructure and operational dependency.** Operators need a
  shared filesystem or object store, mounts/endpoints, capacity planning,
  monitoring, backup/restore expectations, and an outage story. A shared
  store is an additional availability domain; if it is slow or unavailable,
  workers must fall back to control-plane HTTP or fail clearly.
- **Security exposure.** A shared store readable by every worker broadens
  data access beyond the current control-plane-mediated path. It requires
  least-privilege read credentials (or read-only mount permissions),
  transport security for remote object endpoints, credential rotation, and
  an explicit decision on whether any worker may read any repository object
  or only authorized repositories/tenants. Current deployments have no
  per-worker identity/mTLS/RBAC. Connector/source credentials must never be
  placed in or resolved through the shared store.
- **GC and retention races.** A shared read can race with object deletion
  or retention. The control plane's GC must respect active reads (leases or
  read markers) or publication must guarantee immutability until readers
  finish; otherwise fallback/retry is required. Worker-local cache remains
  rebuildable derived state and is not a substitute for authority.
- **Consistency and performance.** Filesystem page-cache behavior, NFS
  semantics, object-store request latency/TLS overhead, hot-object contention,
  inode/metadata scaling, and failure modes differ from the local loopback
  measurements. None of these have been benchmarked in this repository.
- **Environment support.** Kubernetes workers use `hostNetwork` and
  privileged/dind setups; binding shared storage or maintaining object-store
  clients/credentials increases deployment and node-policy complexity.
- **Evidence gap.** There is currently no measured multi-host control-plane
  egress/CPU bottleneck, no WAN/link measurement, and no measured repeated
  cold-transfer fanout that would justify the operational cost. The
  64 MiB/100 GiB fixtures are loopback/generated and do not establish it.

### Option A compatibility and migration path (if later accepted)

- Additive worker capability negotiation and opt-in worker configuration;
  never require a shared mount for existing workers. Older workers and
  daemon combinations retain HTTP streaming and legacy inline behavior.
- Keep `/api/v1/objects/<digest>` and streaming materialization as the
  authoritative fallback, with identical digest/size verification and
  `cacheRef` semantics. A shared-store read failure must not fail an attempt
  when fallback is available; record fallback metrics without classifying
  it as a correctness failure.
- Do not make the shared store authoritative or add it to daemon backup as
  a new authority. If any read-lease/GC coordination marker is introduced,
  register it explicitly in the state inventory and add migration/rollback
  tests; until then, keep it out of authoritative state.
- Roll out behind a capability flag/config with a canary subset of workers,
  measure direct-read share, latency, error/fallback rate, and GC overlap,
  and roll back by disabling the capability and mount/endpoint. A policy
  version bump is required if placement weights change as a result.

## Option B: Worker-to-worker transfer

### Option B design shape

A worker with a verified cache entry for digest `D` exposes a read-only
digest endpoint (or the control plane brokers a peer lookup) for other
workers. When the control plane ships a datum input, it can tell a target
worker to fetch part `D` from an eligible peer that advertised `D`,
falling back to the control plane's `/api/v1/objects/<digest>` stream on a
miss, eviction, corruption, timeout, or protocol error. Every received byte
is digest/size verified before use.

### Option B benefits

- Uses existing local caches and content-addressed identities; no shared
  storage infrastructure is required.
- Can reduce control-plane egress and WAN duplication when many workers
  consume the same input and at least one worker is already warm.
- Can be combined with locality scheduling: place work near warm data and
  let peers serve additional readers.
- Falls back naturally to the already-tested control-plane streaming path;
  no change to commit or cache correctness contracts if peer reads remain
  advisory and digest-verified.

### Option B costs, tradeoffs, and risks

- **Trust and attack surface.** Every participating worker becomes a server
  on the network. Current security is single-team trusted LAN with optional
  shared worker token and no per-worker identity/mTLS/RBAC; peer endpoints
  would need authentication/authorization, TLS or explicit trusted-LAN
  acceptance, firewall/port rules, rate limiting, request bounds, and DOS
  protection. Digest verification prevents accepting corrupt bytes, but not
  unauthorized reads, SSRF/resource exhaustion, or metadata disclosure.
- **Topology and availability.** Workers may be behind NAT, have asymmetric
  links, or leave/drain mid-transfer. Peer selection requires liveness and
  cache freshness, and a stalled peer must not block a datum; bounded
  timeouts and fallback are mandatory. Cache eviction during a transfer
  must be handled without partial destination residue.
- **Coordination complexity.** The control plane must avoid hot-spotting a
  single warm worker, bound concurrent peer transfers per worker, preserve
  job fairness, and decide how peer bandwidth competes with transforms and
  cache writes. Cache reports have freshness TTLs and can still be stale by
  the time a peer fetch starts, and an entry can be evicted after selection;
  peer selection must treat them as advisory and fall back.
- **Limited benefit for large cold objects.** The default cache max is 1 GiB;
  a worker normally cannot cache a 50 GiB input. Peer transfer helps only
  when the object is already resident and within cache limits or a larger
  cache is configured, and only after the first worker has fetched it.
- **Observability and debugging.** Peer failures, evictions, and fallback
  paths add new metrics and failure states. Without fleet measurements of
  warm-cache overlap and link topology, the payoff is speculative.
- **Security precedent.** Adding worker-to-worker read endpoints before
  per-worker identity/transport hardening would deepen the existing
  trusted-LAN assumptions and requires an explicit threat-model update.

### Option B compatibility and migration path (if later accepted)

- Make peer serving and peer fetching separate opt-in capabilities negotiated
  at worker registration; default off. Old workers and daemons continue to
  use control-plane HTTP/inline paths. Never require peer availability for a
  job to run.
- Keep the control plane as the authoritative directory/fallback and source
  of truth for commit objects. Peer endpoints serve only immutable,
  digest-addressed cache contents and never authoritative daemon state or
  credentials.
- Bound peer protocol versions and validate digests/sizes on receive; use
  the same atomic temp-file publication and abort cleanup as streaming
  downloads. Add fault tests for stale cache reports, eviction mid-fetch,
  peer drain, truncation, digest mismatch, and fallback.
- Before any production rollout, scope worker identity/transport work
  (per-worker credentials/mTLS and access policy) and update the threat
  model; stage behind a capability flag and compare against the
  control-plane path with recorded metrics.

## Option C: Locality scheduling (recommended first investment)

### Option C design shape

Use the existing scheduling and cache signals to route eligible work to the
worker where its inputs are already verified (or where load, queue, link,
history, health, and affinity make it cheaper), while keeping the
control-plane streaming path as the only data transport. Hard constraints
and explicit overrides remain authoritative. This is already represented by
`placement-policy-v1` in
[`worker-placement.md`](../operations/worker-placement.md) and
[`adr/0006-worker-placement-scoring.md`](0006-worker-placement-scoring.md):
the cache factor and transfer-time factor reward cached bytes, but eligibility
is never relaxed, stale cache reports contribute zero, and misses/corruption
fall back to a full shipment.

### Option C benefits

- Lowest implementation and operational risk: no new network listener,
  shared mount, credential, or authoritative state. It builds on the
  existing digest-verified cache and streaming transfer paths.
- Deterministic, explainable, and testable decisions: `placementDecision` is
  stored on the job and rendered by explain; weights and freshness rules are
  versioned (`placement-policy-v1`); stale metrics are explicitly reported
  rather than guessed.
- Respects operator control: drain/disable, labels, GPUs, capacity, pins,
  and required affinity remain hard constraints; unconstrained jobs keep the
  local default.
- Preserves compatibility: legacy inline and streaming workers remain
  eligible, cache remains disabled by default, and cache hints are advisory
  only. No new state root or backup format is introduced.
- Provides the measurement surface needed to decide whether shared storage
  or peer transfer is justified: cache hit/miss/bytes-saved, transfer
  estimate, per-host link/capacity/queue/history metrics, and explainable
  decisions can be observed first.

### Option C costs, tradeoffs, and risks

- **Cold-start and cache-size limits.** Locality only helps after a worker
  has verified input bytes in its cache. The default 1 GiB cache cannot hold
  a 50 GiB input; large inputs still cross the control plane on first use
  and on eviction/misses. Operators may need to size cache capacity or accept
  cold transfers.
- **Stale or incomplete hints.** Cache and metrics reports can be stale
  within their TTL; a cache eviction after scheduling causes a miss and
  full reship (correct, but slower). Digest advertising cost and report size
  for large input sets are not yet measured. Placement decisions must stay
  advisory and deterministic under missing data.
- **Hotspots and imbalance.** Over-weighting cached bytes can send many jobs
  to one warm worker, increasing queue delay, memory/disk pressure, or
  starving faster workers. Load, queue, transfer rate, and history factors
  must remain visible/tunable; cache weights are a policy decision and need
  fleet evidence before tuning.
- **Heterogeneous fleet defaults.** The policy uses default link/source
  rates (100 MiB/s) and default duration (60 s) until workers report
  measurements or history accumulates. Estimates may mis-rank hosts early;
  defaults and sources are recorded in the decision document.
- **Security is unchanged but not solved.** Cache reports contain digests
  and counters, not content or paths; metrics are label-free and redact host
  names/paths/addresses in explain. Any future per-host capacity/link
  reporting must keep the same redaction rules and not expose credentials
  or data. This option does not address worker authentication/tenancy gaps
  beyond the current trust model.

### Option C compatibility and migration path

- Ship no breaking wire change: existing `shipInputs`, `cacheRef`,
  `missingInputs`, and legacy inline paths remain unchanged; only
  placement-scoring inputs and persisted/explained decision snapshots are
  additive (existing job records without a decision stay readable and
  explain returns the documented structured error).
- Treat every cache and metric as a hint with fallback. New workers can join
  with unknown capacity/metrics and remain eligible by the documented
  compatibility rules; old workers ignore additive fields.
- Roll out by enabling/observing placement decisions, verifying explain and
  stored decisions match, and measuring cache hit/miss, bytes saved,
  transfer bytes/time, queue delay, and fallback rates. A policy weight or
  formula change requires a new policy version and updated examples/tests.
  Rollback is configuration/policy rollback; no daemon state migration is
  required by this option.
- Preserve cache state ownership: worker cache remains rebuildable and
  excluded from daemon backups; no new authoritative state root is created.

## Comparison matrix

| Dimension | A. Shared read-only object storage | B. Worker-to-worker transfer | C. Locality scheduling (recommended first) |
|---|---|---|---|
| Primary effect | Moves bulk reads off control plane via shared store | Moves reads to already-warm peers | Chooses warmer/cheaper worker; transport unchanged |
| New infrastructure | Shared filesystem/object store, mounts/clients, credentials, monitoring | Peer listeners/ports, discovery/broker, firewall/auth policy | None beyond existing scheduler/cache features |
| New security boundary | Worker-to-shared-store read path; broader data access; new credentials/TLS decisions | Worker acts as server; needs per-worker authn/TLS/rate limits/access control | Minimal; uses existing cache permissions and placement explain |
| Correctness model | Cold store bytes still digest/size verified; control plane authoritative fallback | Peer bytes digest/size verified; control plane fallback; peer advisory | Existing verified cache and streaming fallback; hints advisory |
| Large-object suitability | Good, if storage capacity/bandwidth supports it | Limited by cache capacity (default 1 GiB) and warm peer availability | Limited by cache capacity; transport remains bounded streaming |
| Obstacles | New ops dependency, GC races, consistency/perf unknowns, deployment support | NAT/firewall, stale/evicted cache, peer load/fairness, identity hardening | Cold misses, cache size, hint staleness, weight tuning |
| Compatibility/migration | Additive capability + fallback; shared store not authoritative | Additive capabilities + fallback; default off; identity work first | Additive policy/explain; no wire break; policy-versionable |
| Evidence today | No shared-store or multi-host measurement; smoke only | No peer prototype/measurement | Bounded cache/fault tests and deterministic placement tests; no fleet-scale perf evidence |
| Recommended timing | Second, after measured relay/fanout gate | Later, only after locality data + security hardening | First, now |

## Security and operational risk register

| Risk | Applies to | Mitigation / gate |
|---|---|---|
| Unauthorized object read or credential exposure | A, B | Read-only least-privilege credentials or mounted read-only view; never place connector/source credentials in shared/peer paths; TLS/mTLS or documented trusted-LAN boundary; threat-model update before exposure |
| Worker becomes a network server / lateral movement | B | Default off; authenticated peer protocol, remote worker identity/mTLS, firewall policy, request/rate limits, restricted digest-only read surface; explicit security review before enabling |
| Corrupt/truncated/poisoned input | A, B, C | Keep per-part and full SHA-256 + exact size verification on every read/materialization; atomic temp publication; treat cache/peer/shared reads as untrusted; fallback to control-plane stream |
| GC/retention deletes object during read | A | Read leases/markers or GC protocol coordinated with control plane; fallback/retry; verify no partial publication |
| Shared storage outage or slow mount | A | Timeout + HTTP fallback; health/error metrics; do not make storage a job-placement hard dependency unless operator explicitly requests |
| Peer eviction/drain/unavailability mid-transfer | B | Bounded timeouts, abort cleanup, no destination residue, fallback once, metrics; test with fault shims |
| Stale cache/metrics causing wrong placement | C | TTLs and explicit `stale`/`unknownMetrics`; cache/transfer hints never relax hard constraints; explain decision; tune with fleet evidence; policy versioning |
| Hotspot/imbalance from cache weighting | C | Keep load/queue/transfer/history factors; observe per-host in-flight/queue; adjust weights only through a new policy version |
| Worker disk pressure / cache fill | C (and B) | Bounded cache max bytes/age, LRU/age eviction, disk-pressure admission pause already exists; cache remains rebuildable; no backup dependency |
| Metadata/privacy leakage in reports/explain | C (and future A/B) | No host paths/addresses/credentials in metrics/explain/cache reports; keep digest redaction/report rules; review any new fields |
| Deployment/platform mismatch | A, B | Capability negotiation + opt-in config; keep HTTP fallback; do not assume shared mounts or peer connectivity in default deployment |
| Measurement overclaim | All | Preserve single-sample/tmpfs/loopback caveats; record provenance and full-scale artifacts before budgets; do not claim unrun 100 GiB/1M/50 GiB or fleet results |

## Follow-up architecture choices and decision gates

The next steps are ordered so each one produces evidence for the next:

1. **Operate and qualify locality scheduling.**
   - Exercise `placement-policy-v1` and explain across a multi-worker test
     fleet (labels, GPU requests, drained/unavailable hosts, stale reports,
     cache hits/misses, pins/overrides) and verify persisted decisions match
     explain.
   - Record bounded multi-worker transfer/cache telemetry: cache hit/miss,
     bytes saved, evictions, `cacheRef` vs full shipment, transfer bytes/time,
     fallback count, queue delay, and control-plane CPU/egress. Keep labels
     and emitted fields consistent with `docs/operations/metrics.md` redaction rules.
   - Run the scaled cold/warm cache subcase and record actual cache savings;
     do not rely on the design target.
2. **Complete unrun transfer qualification on a qualified runner.**
   - Run the 50 GiB / 8 GiB cgroup worker-streaming qualification
     and the 100 GiB large-object / 1M-file fixtures on
     a non-tmpfs local ext4/NVMe host with recorded provenance, free
     bytes/inodes, page-cache state, and JSONL artifacts.
   - Add a multi-host/WAN qualification (real link or throttled remote worker)
     recording link speed, topology, transfer throughput, daemon egress,
     retries, and failure/fallback behavior before any transport redesign.
   - Keep fault scopes distinct: real ENOSPC, packet loss/TCP reset, and
     multi-host failures remain separate opt-in harnesses with their own
     provenance.
3. **Locality tuning and cache policy follow-ups.**
   - Decide cache capacity defaults/guidance for large inputs (the default
     1 GiB cannot cache a 50 GiB file), cache admission/eviction policy, and
     whether cache reports need batching/limits for many-file jobs.
   - Validate policy weights and freshness behavior against measured fleet
     outcomes; any change requires a new policy version, examples, and tests.
4. **Shared read-only object storage — decision gate only.**
   - Consider a design/prototype only if measured multi-host data shows
     control-plane transfer relay bandwidth/CPU/connection pressure, repeated
     cold reads of the same large objects across workers, or a deployment
     that already provides a reliable least-privilege shared read store.
   - If explored, define capability negotiation, read-only credential/mount
     boundary, GC read-lease semantics, timeout/fallback metrics, failure
     injection, and an opt-in configuration path before any production
     change.
5. **Worker-to-worker transfer — decision gate only.**
   - Consider only if locality telemetry shows meaningful warm-cache overlap
     and constrained links where peer reads would beat control-plane
     delivery; first scope per-worker identity, transport security/access
     policy, peer protocol versioning, rate limits, eviction/drain handling,
     and hot-peer fairness.
   - Prototype behind default-off capabilities with deterministic fault tests
     and fallback to control-plane streaming; do not make peers a
     correctness or availability dependency.

### Decision gate summary

| Gate | Evidence required before proceeding |
|---|---|
| Locality scheduling tuning | Multi-worker placement/explain tests pass; measured cache hit/miss, bytes saved, transfer time, queue/load outcomes; no correctness/fallback regressions |
| Shared read-only object storage design | Recorded multi-host transfer bottleneck (control-plane CPU/egress/connection saturation or repeated cold-read fanout) plus qualified full-scale transfer results; operational/security review of read credentials, GC leases, outage fallback |
| Worker-to-worker transfer design | Measured warm-cache reuse/locality demand on constrained links; per-worker identity/auth/transport plan accepted; bounded peer protocol with fault/fallback tests; no dependency on cache presence for correctness |
| Any new option production rollout | Capability negotiation + default-off opt-in + HTTP/inline fallback + rollback test + updated threat model/state inventory as applicable + recorded provenance/qualification evidence |

## Open questions to resolve with measurements

1. At what fleet size and link topology does control-plane relay (daemon CPU,
   HTTP connection slots, egress bandwidth) become the limiting factor?
2. What are real cache hit rates, bytes saved, eviction rates, and cache
   miss/fallback tails for representative workloads, including many-file
   jobs?
3. How much of the 50 GiB / 8 GiB worker-streaming target is transfer-bound
   vs digest/IO/transform-bound, and how does it behave with a cache-enabled
   large-file configuration?
4. What does a real multi-host worker transfer cost in wall time and daemon
   resources compared with the loopback smoke path?
5. Can shared storage provide the required read availability/consistency with
   an acceptable credential/GC/tenancy model, or does it add more risk than
   value for the current single-team trusted-LAN deployment?
6. Would peer transfer need per-worker identity/TLS and protocol work that
   is larger than the transfer savings justify?

## Consequences

- No runtime changes, generated state, schema migrations, or compatibility
  obligations follow from this decision note itself; the existing
  streaming/cache/placement behavior remains the supported path.
- Future work should first close the evidence gaps and operate locality
  scheduling. Any subsequent shared-storage or peer-transfer proposal must
  update this decision, the threat model, the affected docs, and its own
  qualification evidence before implementation.
