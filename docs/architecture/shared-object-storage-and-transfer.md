# Shared distributed object storage and worker-to-worker object transfer

Status: Design — architecture design record for shared distributed object
storage and worker-to-worker object transfer; the shared read/peer transports
below are not implemented and remain gated. The
implementation gates in [ADR 0014](../adr/0014-transfer-and-locality-decision.md)
remain in force; this document defines the bounded architecture to use
*if and when* those gates are satisfied. A bounded slice implementing only
the opt-in **filesystem** backend abstraction and daemon-written local-CAS
mirror migration/verify/rollback (no worker direct read, peer transport,
capability negotiation, or cloud driver) is documented in
[shared-object-storage.md](../operations/shared-object-storage.md) and
[feature-boundaries.md](feature-boundaries.md#shared-object-storage-and-worker-transfer).

- Date: 2026-12-21
- Scope: Shared distributed object storage and worker-to-worker object
  transfer design.
- Related:
  [`adr/0014-transfer-and-locality-decision.md`](../adr/0014-transfer-and-locality-decision.md),
  [`expansion-priorities.md`](expansion-priorities.md),
  [`worker-cache.md`](../reference/worker-cache.md),
  [`streaming-transfer.md`](../contributing/streaming-transfer.md),
  [`worker-placement.md`](../operations/worker-placement.md),
  [`worker-draining.md`](../operations/worker-draining.md),
  [`backup.md`](../operations/backup.md),
  [`state-ownership.md`](../operations/state-ownership.md),
  [`storage-retention.md`](../operations/storage-retention.md),
  [`disk-pressure.md`](../operations/disk-pressure.md),
  [`adr/0006-worker-placement-scoring.md`](../adr/0006-worker-placement-scoring.md),
  [`adr/0008-source-connectors.md`](../adr/0008-source-connectors.md),
  [`cloud-connector-abstraction.md`](../connectors/cloud-connector-abstraction.md),
  [`cloud-object-storage-connectors.md`](../connectors/cloud-object-storage-connectors.md),
  [`s3-connector.md`](../connectors/s3-connector.md),
  [`security/sandman-threat-model.md`](../concepts/sandman-threat-model.md),
  [`compatibility.md`](../reference/compatibility.md),
  [`migrations.md`](../operations/migrations.md), and
  [`metrics.md`](../operations/metrics.md)

## Decision summary

Sandman's authoritative objects stay in the control plane's local
content-addressed store (`repos/.objects/<aa>/<rest>`). This design keeps
that authority and the existing verified control-plane streaming path
(`GET /api/v1/objects/{sha}`) as the default, correctness baseline, and
universal fallback. Two additive, default-off read transports may be
introduced behind capability negotiation and explicit operator configuration:

1. **Shared read-only object storage**: the control plane mirrors immutable,
   digest-addressed input objects to an external read-only-accessible store
   (a mounted read-only shared filesystem or a read-only object-store
   endpoint). Workers that opt in read objects directly from that store; the
   control plane remains the only writer and publication/GC authority.
2. **Worker-to-worker transfer**: a worker with a verified local cache object
   may serve that object to peer workers over an authenticated, digest-only
   read endpoint, brokered by the control-plane cache/peer directory. Every
   byte is verified, and control-plane streaming remains the fallback.

Both transports are **read optimizations only**. They do not change object
identity, commit publication, replay, manifests, backups, retention, worker
cache authority, or connector semantics. Workers never write to the shared
store, never become publication authorities for peers, and never share
daemon state files. Nothing in this design authorizes implementation before
the evidence and security gates below are met.

## Context and evidence baseline

### What exists today

- **Authoritative local object store.** Repository blobs live at
  `repos/.objects/<aa>/<rest>` (`Store.ObjectPath` in
  [`internal/store/store.go`](../../internal/store/store.go)). Streaming
  uploads stage to `.tmp-uploads/` on the same filesystem with a fixed
  64 KiB buffer, compute SHA-256 and exact byte size incrementally, then
  atomically rename into the digest path and dedupe an existing object;
  the store lock is held only for the short publication step
  ([`internal/store/stream.go`](../../internal/store/stream.go)). Objects are
  immutable content-addressed bytes referenced by commit operations, branch
  heads, tags, jobs, journals, deliveries, and job evidence.
- **Current worker transfer path.** Workers advertise streaming support at
  registration. The control plane sends ordered CAS part digests and sizes;
  workers stream each part from `GET /api/v1/objects/{sha}` with 64 KiB
  buffers, verify per-part and full-file SHA-256 and exact size, and publish
  atomically into a temp file before rename
  ([`api_stream_download.go`](../../api_stream_download.go),
  [`worker_input.go`](../../worker_input.go)). Older workers keep the legacy
  inline `shipFile.Data` JSON/base64 path. The object route is gated by the
  optional shared worker token when configured and validates the digest
  before path construction
  ([`workertoken.go`](../../workertoken.go),
  [`api_stream_download.go`](../../api_stream_download.go)).
- **Verified local worker cache.** The cache is disabled by default, stores
  objects under `<cache-dir>/objects/<sha256>` with 0600 files and 0700
  directories, atomically renames writes, verifies SHA-256 on every read,
  treats corruption as a miss, and evicts deterministically by age and LRU
  ([`internal/cache/cache.go`](../../internal/cache/cache.go),
  [`worker-cache.md`](../reference/worker-cache.md)). The default maximum is 1 GiB. A
  worker advertises only digests and counters through
  `POST /api/v1/hosts/cache`; the control plane may send `cacheRef` only to
  a worker that advertised the digest, and a miss returns `missingInputs`
  with one full re-ship fallback
  ([`worker_cache.go`](../../worker_cache.go), [`api.go`](../../api.go)).
- **Locality scheduling.** `placement-policy-v1` already scores eligible
  workers on cached input bytes (250), transfer estimate (150), load (250),
  queue delay (150), history duration (100), health (50), and soft affinity
  (50); stale cache reports contribute zero, hints never relax hard
  constraints, and the persisted decision is rendered by explain
  ([`worker-placement.md`](../operations/worker-placement.md),
  [`adr/0006-worker-placement-scoring.md`](../adr/0006-worker-placement-scoring.md)).
  The scorer is split across [`placement_policy.go`](../../placement_policy.go),
  [`placement_host.go`](../../placement_host.go),
  [`placement_eligibility.go`](../../placement_eligibility.go),
  [`placement_factors.go`](../../placement_factors.go),
  [`placement_predict.go`](../../placement_predict.go),
  [`locality_cost.go`](../../locality_cost.go),
  [`placement_tiebreak.go`](../../placement_tiebreak.go),
  [`placement_explain_refusal.go`](../../placement_explain_refusal.go), and
  [`placement_score.go`](../../placement_score.go); `EvaluatePlacement` is pure
  over frozen snapshots and [`client/placement.go`](../../client/placement.go)
  remains the only persisted/explain wire model.
- **Worker lifecycle and draining.** Drain removes a host from new placement
  before scoring and never interrupts in-flight leases unless a timeout or
  `cancelPolicy: cancel` is selected; drain marks are durable in
  `health/worker-drains.json`; graceful shutdown rejects new work with
  `503` draining responses and waits for in-flight work
  ([`worker-draining.md`](../operations/worker-draining.md), [`shutdown.md`](../operations/shutdown.md)).
- **Backup and restore.** Backups capture `repos` and `tags` under the store
  write lock, include every `repos/.objects/aa/rest` blob with a per-file
  manifest SHA-256, and verify the semantic reference graph, failing
  `missing_cas_object` when a commit or job-evidence blob is absent. Restore
  is off-line extract, verify, start, check/doctor; deep-check can optionally
  verify blob bytes in bounded scope. Secrets and worker caches are excluded
  ([`backup.go`](../../backup.go), [`internal/backup/backup.go`](../../internal/backup/backup.go),
  [`docs/operations/backup.md`](../operations/backup.md), [`deep-check.md`](../operations/deep-check.md),
  [`state-ownership.md`](../operations/state-ownership.md)).
- **GC and retention.** Only unreferenced blobs in `repos/.objects` are GC
  candidates; retention protects branch heads, open commits, tags, journals,
  pending deliveries, commit records, and job manifest/evidence references.
  Apply collects unreferenced blobs only when no active jobs exist, and
  defers GC if a job record that must enumerate references is unreadable
  ([`storage-retention.md`](../operations/storage-retention.md),
  [`internal/retention`](../../internal/retention)).
- **Object-store connector abstraction is source-only.** The shared
  cloud/object-store abstraction defines compiled-in provider drivers and a
  read/list/GET `ObjectClient` (`List`, `OpenObject`, `Close`) behind an
  `ObjectStoreAdapter` that stages verified bytes into the local CAS
  ([`internal/connectors/objectstore.go`](../../internal/connectors/objectstore.go),
  [`internal/connectors/objectstore_adapter.go`](../../internal/connectors/objectstore_adapter.go),
  [`cloud-connector-abstraction.md`](../connectors/cloud-connector-abstraction.md)). S3,
  GCS, and Azure Blob source drivers exist with strict endpoint/SSRF rules,
  secret-reference-only credentials, redaction, and bounded retry/limits
  ([`s3-connector.md`](../connectors/s3-connector.md),
  [`cloud-object-storage-connectors.md`](../connectors/cloud-object-storage-connectors.md)).
  There is no write/put/delete destination interface and no shared input
  store backend in the source-connector abstraction.
- **Bounded object-store mirror slice (opt-in).** `internal/objectstore`
  now provides digest-addressed backend interfaces and a daemon-written
  verified write-once **filesystem** mirror under an operator-supplied root
  outside daemon state, with resumable migration/verify/rollback via API/CLI
  and a test-only bounded memory backend. Local CAS remains sole authority;
  there is no worker direct-read transport, peer listener, capability
  negotiation, or cloud mirror driver. Implementation, config, limits, and
  non-claims are in
  [shared-object-storage.md](../operations/shared-object-storage.md) and
  [feature-boundaries.md](feature-boundaries.md#shared-object-storage-and-worker-transfer).
- **Trust baseline.** The deployment is a single-team trusted LAN with
  explicit auth modes: optional Basic Auth, an opt-in bounded
  `rbac`/session/OIDC slice with partial route authorization, an optional
  shared worker token (`SANDMAN_WORKER_TOKEN`, default off), no TLS by
  default, no per-worker identity/mTLS, and no complete RBAC or tenancy. The
  seven deferral conditions in the
  [threat model](../concepts/sandman-threat-model.md) still govern; any new
  worker-reachable listener or shared-store credential widens this boundary.

### Transfer, cache, and qualification evidence

The recorded evidence is bounded and single-host. Per
[ADR 0014](../adr/0014-transfer-and-locality-decision.md) and
[`benchmarks.md`](../contributing/benchmarks.md#transfer-qualification-fixtures-100-gib-object--1m-small-files):

- `BenchmarkLargeObjectTransfer` smoke (64 MiB) recorded roughly 125.7 ms
  operation time, ~843.5 MiB/s upload, ~1,388.5 MiB/s download, and 25.6 MB
  process peak RSS on loopback tmpfs.
- `BenchmarkSmallFileTransfer` smoke (1,000 x 256 B) recorded ~473.8 ms,
  ~2,110.8 files/s, and metadata overhead around 141% of payload bytes.
- Bounded transfer qualification fixtures (worker interruption, slow
  network, backpressure, fairness, cancellation, cache reclamation, disk
  pressure recovery) passed deterministically in-process with 8-512 KiB
  payloads; the 96 KiB cache reclamation fixture proves LRU eviction,
  `cacheRef` miss plus full reship, and non-fatal cache write failure
  ([`transfer_qualification_fault_test.go`](../../transfer_qualification_fault_test.go)).
- Scaled 1 GiB materialization (`Test`/benchmark evidence in ADR 0014) shows
  bounded memory behavior, but full 50 GiB / 8 GiB cgroup, 100 GiB object,
  and 1M-file runs are unrun; multi-host/WAN measurements do not exist.
- Cache affinity, placement parity/fail-closed behavior, and placement explain
  are covered by deterministic tests (`cache_affinity_test.go`,
  `placement_explain_test.go`, `placement_scoring_parity_test.go`,
  `placement_eligibility_resources_test.go`, `placement_layout_parity_test.go`,
  `placement_v2_test.go`, `locality_cost_test.go`) and fixed-snapshot
  synthetic microbenchmarks (`placement_benchmark_test.go`; see
  [`benchmarks.md`](../contributing/benchmarks.md)), but fleet-scale hit rate,
  bytes saved, report payload, and hotspot behavior are not measured. The
  default 1 GiB cache cannot hold a 50 GiB input.
- The expansion ranking explicitly **deferred** shared distributed object storage and recorded
  the ADR 0014 activation gates: measured multi-host bottleneck, qualified
  full-scale transfer results, and accepted operational/security review of
  read credentials, GC leases, fallback, and any new transport boundary
  ([`expansion-priorities.md`](expansion-priorities.md)). The archived operations
  [verification record](../audits/archive/fourth/verification-evidence.md)
  likewise preserves these qualification limits; they remain current limits,
  not historical claims.

## Goals and non-goals

### Goals

1. Reduce control-plane relay CPU, memory, connection, and egress pressure
   for repeated or cross-worker reads of immutable input objects, and reduce
   repeated WAN/LAN transfer when warm peers exist, without changing object
   identity or correctness rules.
2. Preserve the control plane as the single authority for object
   publication, commit ordering, retention/GC, backup/restore, and job
   placement and leases.
3. Preserve the current verified streaming path as the default and as a
   fallback whose failure semantics and digest guarantees are unchanged.
4. Make every new read path opt-in, capability-negotiated, bounded in
   memory/disk/concurrency, observable with label-free redacted metrics, and
   operator-disableable without state migration.
5. Define how to migrate from the local object store and the existing
   source-only S3/cloud object-store abstraction without breaking existing
   workers, connectors, checkpoints, backups, or restored state.
6. Enforce the security boundary explicitly: a worker read path must not
   expose connector/source credentials, authoritative daemon state, or
   arbitrary filesystem paths, and peer serving must not become an
   unauthenticated general-purpose network service.

### Non-goals

- Making an external/shared object store authoritative, the only copy of
  objects, or part of backup/restore truth.
- Cross-installation replication, cross-daemon object federation, or
  multi-cluster storage.
- Worker-to-worker *writes*, mutable objects, peer-hosted commit state, or
  distributed consensus/coordination.
- Multi-tenant authorization, per-repo/per-project RBAC, or per-worker
  identity design beyond stating the prerequisite and boundary (governed by
  [ADR 0013](../adr/0013-workspace-environments.md) and the threat model).
- Changing retention policy, GC semantics, job/datum API payloads, commit
  formats, placement policy version 1 weights, or connector declarations.
- Streaming large *outputs* back from transforms, encryption-at-rest
  redesign, client-side object encryption, compression, or provider
  billing/cost optimization.
- Implementing any of the above before the ADR 0014 gates and the open
  decisions below are resolved.

## Architecture overview

```text
                   control plane (authority: publish, commit, GC, backup)
                   ┌────────────────────────────────────────────────────┐
                   │ local CAS: repos/.objects/<aa>/<rest>              │
                   │ GET /api/v1/objects/{sha} (authoritative stream)   │
                   └───────────────┬──────────────────┬─────────────────┘
                                   │ optional mirror   │ broker/directory + fallback
                    (write-only from control plane)    │
                                   ▼                  ▼
                   shared read-only object store    peer worker cache (verified,
                   (mount or object endpoint)       read-only digest endpoint)
                                   │                  │
                                   └───────┬──────────┘
                                           ▼
                                   target worker scratch
                    (stream to temp, per-part/full SHA-256 + exact size,
                     atomic rename, optional local cache, read-only mount)
```

Ownership rules:

- **Control plane owns writes and references.** Only the daemon publishes a
  blob into its local CAS, records commit/reference state, or deletes an
  unreferenced blob through retention/GC. A shared-store mirror is written
  only by the daemon (or an operator-run daemon-owned mirror process) and
  is never written by workers.
- **Digest identity is the addressing contract.** Every path, request,
  cache key, peer directory entry, and mirror key is the lowercase hex
  SHA-256 plus exact size of the immutable bytes. No mutable aliases,
  commit ids, job ids, or paths are used as object addresses.
- **Verification is unconditional.** Every worker read from any transport
  (control plane, shared store, peer cache, local cache) verifies per-part
  and full-object SHA-256 and exact byte counts before atomic publication.
  A transport or cache hint is never proof of correctness.
- **Derived reads remain rebuildable.** Worker cache entries and mirror
  objects are derived read copies of authoritative local CAS bytes. Losing
  them costs re-transfer, not correctness or recoverability.

## Consistency and immutable content-addressed addressing

### Identity and keys

- Canonical object identity is `sha256` lowercase hex of the exact bytes
  plus `size`. The control plane already uses the digest path
  `repos/.objects/<aa>/<rest>` and validates digest names before path
  construction. A shared store uses an equivalent flat, digest-only key
  namespace (for example `objects/sha256/<aa>/<rest>`); the mapping is
  configuration, not a new identity.
- Objects are immutable and write-once by digest. Re-publishing the same
  digest is idempotent because it carries identical bytes; a conflicting
  size or digest for the same key is treated as corruption, never an
  overwrite.
- Remote provider metadata (`ETag`, timestamps, listing markers) is not a
  content digest. The existing connector contract already treats ETags as
  change detectors only and pins immutable provider version/generation
  identities where available; the mirror publisher should require a
  checksum/version capability where the provider offers it, verify size
  and digest on publish where practical, and never key correctness on ETag
  equality.

### Publication ordering and atomicity

- Local CAS ordering is unchanged: bytes are fully staged, hashed, and
  atomically renamed into place before a commit operation or reference
  records the digest; backup capture uses reference-before-target ordering
  and captures the store under its write lock
  ([`backup.md`](../operations/backup.md), [`internal/backup/snapshot.go`](../../internal/backup/snapshot.go)).
- A shared-store mirror is published **after** the authoritative local blob
  exists and before workers are directed to it; it is a best-effort derived
  copy. Mirror upload uses a provider atomic single-object completion where
  available (or multipart with abort on failure) and never exposes a
  partial key as complete. If publication fails, the control-plane stream
  remains the read path and the mirror reports degraded.
- Workers publish materialized input files atomically into scratch as they
  do today: unique temp file in the destination directory, incremental hash
  and size, verification, optional cache store, then rename. Any abort,
  truncation, digest mismatch, or size mismatch removes the temp file and
  leaves no final input.
- There is no read-after-write ordering dependency on the mirror for
  correctness: a worker that cannot find or verify a mirror object falls
  back to the control-plane stream.

### GC, retention, and read races

- Existing local GC rules remain authoritative: only unreferenced
  `repos/.objects` blobs are eligible; tags, branch heads, open commits,
  journals, pending deliveries, commit records, and job evidence protect
  blobs; apply skips blob collection while active jobs exist and defers on
  unreadable evidence ([`storage-retention.md`](../operations/storage-retention.md)).
- Mirror deletion follows the same reference protection, with an additional
  bounded grace interval for in-flight reads. The daemon must not mirror an
  object while it is unreferenced and eligible for deletion, and must not
  delete a mirror key ahead of the protection decision used for local CAS.
  Provider lifecycle rules (bucket expiration, versioning, soft delete) must
  be disabled or aligned so the provider cannot delete objects that the
  daemon still treats as protected; operator documentation must state the
  required bucket lifecycle settings.
- Peer serving is bounded to verified cache entries. An object may be
  evicted at any time; an in-flight serve is pinned against eviction (or
  completes from an already-open file descriptor on POSIX) and a new request
  after eviction answers not-found and falls back. A peer fetch that races
  eviction must fail cleanly and discard its temp file.
- If a durable read-lease/marker state is ever introduced for shared-store
  reads, it must be declared in `internal/stateinventory`, regenerated into
  [`state-ownership.md`](../operations/state-ownership.md), and covered by lifecycle,
  backup/restore, deep-check, and GC tests. This design's preferred v1 has
  no durable read-lease state: active job/attempt lifecycles plus existing
  reference protection and a bounded grace window cover normal reads. Any
  non-job external reader (for example mirror tooling) must use a bounded,
  control-plane-coordinated operation, not an unmanaged raw bucket client.
- After restore, the mirror is not an authority and is not imported
  automatically. The restored local CAS from the verified archive is the
  source of truth; the mirror is reconciled or rebuilt from local CAS.
  Extra mirror keys are stale derived data, and missing mirror keys simply
  trigger fallback. This preserves the existing backup/restore contract and
  semantic `missing_cas_object` checks.

### Failure and corruption semantics

- Digest or size mismatch from any transport is a correctness/security
  event: discard the temp bytes, do not cache them, do not start a
  container, record a redacted counter, and fall back once to the next
  transport or fail the attempt with the existing digest error shape.
- Missing object, HTTP 4xx, timeout, truncation, connection reset, or
  provider throttling is an availability event: bounded retry/fallback, not
  a silent success and not a commit/checkpoint advance.
- Corruption detected in a local cache entry already increments the cache
  corruption counter, removes the bad entry, and is treated as a miss;
  shared/peer paths must preserve that behavior without weakening the
  control-plane fallback.

## Trust and authentication boundaries

The current trust model is documented in
[`security/sandman-threat-model.md`](../concepts/sandman-threat-model.md):
trusted single-team LAN, optional Basic Auth on the HTTP API, optional shared
worker token, no TLS by default, and no per-worker identity, mTLS, RBAC, or
tenancy. Both new read paths expand that boundary and therefore require
explicit review and default-off opt-in.

### Shared read-only object store boundary

- **Read-only by construction.** Workers receive only read permission to a
  digest-keyed namespace (read-only mount or read-only object credentials).
  The mirror writer credentials stay on the control plane and are never
  distributed to workers, containers, or job payloads.
- **Credential separation and redaction.** Shared-store credentials are
  distinct from source-connector secrets and from the worker token. If
  secret references are used, follow the connector secret-reference pattern:
  only secret names/outcomes appear in config, status, logs, and errors;
  resolved values stay in daemon or worker process memory for the attempt
  and never enter state, backups, cache entries, manifests, checkpoints, or
  metrics. Source connectors must never read or write through the shared
  worker input store, and connector credentials must never be placed in it.
- **Network and endpoint rules.** Reuse the validated URL/SSRF rules from
  the connector abstraction: HTTPS remote endpoints by default, loopback
  plaintext only with an explicit opt-in, no URL userinfo/query secrets,
  no link-local/cloud-metadata hosts, and no cross-origin redirects carrying
  credentials. A read-only mount should be scoped to the object namespace,
  not the daemon state directory or filesystem root.
- **Authorization scope.** Today there is one trusted operator role and no
  per-repo/per-project access control. A worker/store credential therefore
  gives every participating worker read access to every object in the
  mirrored namespace if it knows the digest. That is acceptable only under
  the current single-team threat model; any multi-team, untrusted-worker,
  or regulated-data trigger requires identity/RBAC/tenancy work first. A
  per-repo namespace or per-worker minted credential is a future decision,
  not assumed here.
- **Transform isolation.** Containers receive only materialized read-only
  input mounts. They never receive store endpoints, credentials, peer
  tokens, object digest lists, or a network path to the shared store through
  this feature.

### Worker-to-worker boundary

- **Worker becomes a server only when explicitly enabled.** Peer serving
  and peer fetching are separate default-off capabilities advertised at
  registration; no listener is opened for serving unless configured. The
  listener is separate from `/exec` and serves only authenticated
  digest-addressed cache reads (no listing, no arbitrary paths, no daemon
  state, no secrets, no writes).
- **Authentication prerequisite.** ADR 0014 requires per-worker identity
  and transport hardening before production peer deployment. At minimum,
  the design requires authenticated peer requests with a worker-bound
  identity or mutually authenticated transport (not merely the existing
  single shared LAN token), source allow-listing to registered peers, and
  rate/request bounds. Until that work is accepted, peer transfer remains
  a design behind the gate and must not be exposed beyond the documented
  trusted-LAN boundary.
- **Control-plane brokering.** The control plane supplies the candidate
  peer list/addresses from its registry and fresh cache reports; a worker
  does not accept arbitrary peer URLs from pipeline input or transform
  output. Peer responses are verified against the requested digest/size
  regardless of peer identity, so a compromised or buggy peer can cause
  denial of service or fallback but cannot poison accepted input bytes.
- **Network policy.** Enabling a peer listener adds a new port/service that
  the existing host firewall rules (4242/9595) do not cover. Operators must
  add explicit peer-only firewall/CNI rules and verify them off-host;
  enabling peer serving without firewall rules weakens the seven deferral
  conditions and is disallowed by the rollout checklist.
- **Drain and shutdown.** Draining stops new placement and should stop new
  peer serve requests (existing pinned serves finish or time out within
  bounds). Graceful shutdown uses the same bounded drain behavior as
  existing worker shutdown, rejecting new peer requests with a structured
  draining response while allowing bounded in-flight work to finish.

## Shared read-only object store path

### Publish and read shape

1. The daemon commits bytes to local CAS as today.
2. An optional mirror publisher copies immutable digest-addressed objects
   to the configured shared store (read-only filesystem view or object
   endpoint), verifying size/digest and recording only redacted mirror
   status/counters. The mirror can be populated lazily on publication,
   bounded backfill/scan, or on demand when a worker requests a missing
   mirror object; backfill must be bounded and must not hold the store lock
   while doing network I/O.
3. A worker that advertises shared-store support receives the same ordered
   part digests/sizes in the input shipment, plus either the configured
   store reference or a capability flag; it reads objects directly from the
   shared store through a read-only client/mount abstraction, using bounded
   streaming reads, per-part/full SHA-256 and size verification, atomic
   temp publication, and the existing cache semantics.
4. On any mirror error, miss, unsupported capability, or verification
   failure, the worker uses the existing control-plane
   `GET /api/v1/objects/{sha}` stream. Older workers and workers without
   the capability never see a shared-store requirement.

### Consistency and failure behavior

- The shared store is immutable and read-only from workers, so there are no
  worker write conflicts or cross-worker coordination requirements.
- A slow or unavailable shared store must not block a datum indefinitely:
  connect/read/idle timeouts and bounded retries apply, then fallback.
  Mirror outages are visible as health/metrics degradation, not job
  correctness failures while the control plane path works.
- A mirror object that exists but fails digest/size verification is treated
  as corrupted: discard, record a redacted counter, do not cache, fall back
  to control plane, and do not attempt to overwrite from the worker.
- Shared-store reads must not become a placement hard constraint. The
  existing scheduler chooses a worker ignoring mirror availability; a
  worker that lacks or loses the shared path still runs via fallback unless
  the operator explicitly declares a deployment policy (out of scope for
  this design).

## Worker-to-worker object transfer path

### Capabilities and directory

- Workers advertise separate `peerServe` and `peerFetch` capabilities at
  registration, default off. The daemon's existing cache reports provide
  the digest directory and cache counters; peer candidates are derived from
  fresh, cache-enabled, live workers that advertised the digest, excluding
  the target itself and hosts that are draining/disabled or unhealthy.
- Cache reports are advisory and TTL-bounded. A peer may have evicted or
  expired the object before a fetch starts, and a report may be stale. The
  target treats every peer candidate as an optimization and falls back.
- Candidate selection is deterministic and bounded (for example a small
  ranked candidate list using report freshness and the existing placement
  policy factors, capped per part). The control plane must not hot-spot a
  single warm peer: enforce per-peer and per-worker concurrent serve/fetch
  caps, bounded queueing, and fairness against normal transform work.
  Any scoring/weight change to placement policy requires a new policy
  version and updated explain/tests; this design does not change
  `placement-policy-v1` weights.

### Fetch flow and protocol versioning

1. The control plane builds the datum input plan as today: ordered parts,
   each with digest and size, plus a bounded peer-candidate list per part
   (or a per-peer candidate set) and the control-plane fallback base.
2. For each part, the target worker attempts up to a bounded number of
   peer candidates over the versioned peer protocol. Peer serving is
   read-only and accepts only a validated digest (and optional expected
   size), returning the immutable bytes with content length/digest headers.
3. The target streams the response into a unique temp file with a fixed
   buffer, computes SHA-256 and exact size incrementally, verifies against
   the requested part digest/size, and only then proceeds to the next part
   or publishes the verified full input and optional cache copy.
4. On peer miss/eviction/drain/timeout/truncation/mismatch/protocol error,
   discard the temp file, mark that candidate failed for the attempt, try
   the next bounded candidate, then fall back to the control-plane stream
   for that part. If the control-plane stream also fails, the attempt fails
   with the existing structured error; no partial final input remains.
5. Protocol versions are negotiated/validated at registration and at
   request handling. Unknown versions fail explicitly (not by guessing),
   request/response framing is size-bounded, and the peer endpoint never
   accepts methods or paths outside its digest-read contract.

### Failure semantics

| Condition | Detection | Target behavior | Attempt result |
|---|---|---|---|
| Stale cache report / peer evicted before fetch | Peer returns 404/not-found | Try next peer candidate, then control-plane stream | Succeeds via fallback; count peer miss/eviction |
| Peer drains or shuts down | Connection refused/503 draining/timeout | Stop trying that peer for this attempt; fallback | Succeeds if fallback works |
| Peer leaves mid-transfer | Truncated body / connection reset / content-length mismatch | Discard temp, candidate failed, fallback | Succeeds via fallback or fails if all paths fail |
| Peer returns wrong bytes | Per-part or full SHA-256/size mismatch | Discard temp, never cache, record corruption, fallback | Succeeds via fallback; security counter increments |
| Eviction during serve | Pinned serve completes or open descriptor remains; otherwise not-found/abort | Complete verified transfer or clean fallback | No partial residue |
| Peer overload / rate limit | 429/503 or bounded timeout | Back off that candidate; try other peer or control plane | Succeeds via fallback within deadline |
| Control-plane fallback fails | HTTP error/timeout/digest mismatch | Abort attempt, remove temp files | Attempt fails with structured error |
| Job deadline/cancellation | Context cancellation propagated to all fetches | Abort transfers and temp cleanup | Attempt cancelled per existing semantics |

Peer failures never cause acceptance of unverified bytes and never make a
job unplaceable; they may only delay or fail an attempt when all
authoritative fallback paths also fail.

## Caching, eviction, and locality

- **Local cache remains derived and bounded.** Cache entries remain keyed
  by digest, verified on every read, created 0600 under 0700, evicted by
  age then LRU with digest tie-break, and excluded from backups and reset
  authority. Cache write failures remain non-fatal to materialization.
- **Admission and sizing.** The default 1 GiB cache cannot hold 50 GiB
  inputs; operators configure `-cache-max-bytes`/`-cache-max-age` per
  worker. Cache admission should remain bounded by the configured budget
  (no oversize object evicting everything), and large-object workloads must
  not assume caching unless sized and measured. Whether to add a separate
  admission policy is an open decision; this design does not change the
  default.
- **Pinning for peer serves.** An in-flight peer serve pins the entry until
  completion or timeout, with a bounded pin count/time so a slow peer cannot
  prevent eviction indefinitely. Eviction selection skips pinned entries;
  if all entries are pinned, new cache stores may fail/skip as best-effort
  derived state rather than growing without bound.
- **Shared store is not a worker cache.** Shared store objects are
  authoritative-derived immutable copies with their own lifecycle/GC
  coordination; worker cache remains local and rebuildable. A worker must
  still verify every shared read and must not copy unverified bytes into
  its cache.
- **Locality scheduling composes but stays advisory.** Existing
  `placement-policy-v1` already rewards cached bytes and lower transfer
  estimate, persists/explains decisions, and zeroes stale cache reports.
  Shared-store access and peer warmth may be surfaced as additional
  advisory factors only through a new policy version with deterministic
  explain/tests and measured fleet evidence; they never relax hard
  constraints (drain, labels, GPUs, capacity, health, pins) or make peer
  presence required for correctness.

## Bounded resource and backpressure behavior

All transport work must be streaming and bounded, in the same spirit as the
existing 64 KiB streaming/materialization path and fault fixtures:

- **Memory:** fixed 64 KiB read/write buffers (or the documented bounded
  streaming chunk size), no whole-object buffering, no JSON/base64
  re-encoding of large payloads on new paths; mirror/peer metadata and
  candidate lists are bounded.
- **Disk/scratch:** worker materialization writes to bounded temp files in
  the destination directory, verifies before rename, and cleans up on every
  failure/cancel path. Preflight/disk-pressure rules apply before large
  fetches; a full scratch/cache filesystem must produce a clear error or
  skip cache storage, never partial final inputs. Disk-pressure
  `critical` continues to pause new admissions and safe reclaim preserves
  protected state ([`disk-pressure.md`](../operations/disk-pressure.md)).
- **Concurrency and fairness:** bound concurrent peer serves per worker,
  concurrent peer fetches per worker and per peer, concurrent mirror
  uploads/downloads, and total in-flight bytes. Peer work must not starve
  job execution, transform containers, leases, or cache writes; use
  separate bounded pools/queues and per-request deadlines. Existing lease
  accounting and drain status remain the visibility point for in-flight
  job work.
- **Timeouts and retries:** connect, request, idle/read, whole-transfer,
  and job-deadline contexts are all bounded; context cancellation from job
  timeout/cancel/deadline propagates to every fetch. Retries are bounded
  (small candidate/fallback count) with bounded backoff and jitter where
  appropriate; no unbounded retry loop or infinite stall.
- **Backpressure:** HTTP flow control and fixed-buffer copying propagate
  slow peers/consumers without unbounded buffering; server-side handlers
  limit request body/header sizes and reject oversized/unknown operations
  early. A slow shared store or peer must consume bounded goroutines/bytes
  and release slots on timeout/cancellation.
- **Authentication/DoS bounds:** rate-limit unauthenticated/unauthorized
  attempts and per-peer request rates, cap concurrent requests and total
  served bytes per window, and fail closed on auth/validation errors
  without leaking object existence beyond the authenticated digest read
  contract.

## Migration and compatibility path

This design requires **no data migration** and changes no existing persisted
record, schema, commit format, checkpoint, backup format, or connector
declaration. The migration is an additive, capability-negotiated rollout.

### From current local object stores

1. **Local CAS stays default and authority.** Existing deployments continue
   using `repos/.objects` and the control-plane `/api/v1/objects/{sha}`
   streaming path unchanged. No worker is required to configure a shared
   store or peer capability.
2. **Phased rollout (each phase independently reversible):**
   - Phase 0: operate locality scheduling and instrument transfer/cache/
     relay metrics; satisfy ADR 0014 evidence gates (full-scale and
     multi-host qualification, threat-model/security review).
   - Phase 1: add optional shared-store mirror publication and shadow
     verification/metrics while workers still read the control plane.
   - Phase 2: enable shared-store reads on an opt-in canary subset of
     workers with control-plane fallback; compare direct-read share,
     latency/errors/fallback, and GC overlap. Roll back by disabling the
     capability and/or removing the mount/endpoint.
   - Phase 3: only after per-worker identity/transport hardening and peer
     fault tests are accepted, enable peer serve/fetch separately on opt-in
     workers with bounded candidate lists and fallback.
3. **Backfill/migration of existing objects:** existing blobs are already
   content-addressed in local CAS; the mirror publisher copies them by
   digest (bounded scan/on-publish/on-demand), verifying size/digest.
   Nothing is imported from the mirror into local CAS as authority; restore
   reconstructs local CAS from the verified backup. If a future design makes
   the external store authoritative or adds durable mirror/lease state, it
   must declare root ownership in `internal/stateinventory`, regenerate
   [`state-ownership.md`](../operations/state-ownership.md), extend backup/restore/
   retention/GC/deep-check, and add migration/rollback tests per
   [`migrations.md`](../operations/migrations.md).
4. **Wire compatibility:** additive fields only. Older daemons ignore new
   capability/fields; older workers retain legacy inline/streaming paths;
   new daemons send shared/peer references only to advertisement-capable
   workers. Mixed fleets must keep working exactly as the compatibility
   matrix expects ([`compatibility.md`](../reference/compatibility.md)).
5. **Rollback:** disable operator config/capability (and firewall/mount or
   bucket access) to return to control-plane streaming with no state
   rewrite. Worker cache remains rebuildable; mirror leftovers are
   garbage-collected/reconciled outside authority.

### From the S3-compatible and cloud object-store abstraction

- **Do not overload source connectors.** The existing `ObjectStoreDriver`/
  `ObjectClient` abstraction is compiled-in and read/list/GET-oriented for
  source synchronization into local CAS; connector declarations, spec hashes,
  source identity hashes, checkpoints, leases, schedules, redaction, and
  tests are tied to that source contract
  ([`cloud-connector-abstraction.md`](../connectors/cloud-connector-abstraction.md)).
  Worker input sharing needs a separate daemon/worker configuration and,
  if external object stores are used, a separate internal capability
  interface that adds verified immutable put/head/read/delete semantics
  (and provider versioning/checksum/conditional-put capabilities) without
  changing ADR 0008 connector declarations or checkpoint bytes.
- **Reuse provider safety rules, not connector state.** Reuse endpoint
  validation, SSRF/metadata blocking, redirect restrictions, TLS rules,
  bounded timeouts/retries, secret-reference handling, and redaction from
  the object-store connectors. Keep source connector credentials, leases,
  checkpoints, and run journals out of the worker input storage path.
- **Provider capability honesty.** S3, GCS, and Azure differ in immutable
  identity, versioning, delete semantics, checksums, and pagination
  ([`cloud-object-storage-connectors.md`](../connectors/cloud-object-storage-connectors.md)).
  The mirror backend must advertise and validate required capabilities
  (immutable key addressing, checksum/size verification, atomic object
  publication, lifecycle rules) rather than assuming S3 compatibility or
  ETag-as-digest. S3/MinIO compatibility remains an implementation option,
  not a semantic guarantee.
- **No worker-side provider SDK requirement.** Workers may use a small
  read-only HTTP client or a read-only filesystem mount behind one internal
  read abstraction; provider-specific credentials/SDKs stay on the control
  plane where possible, and workers never receive source connector secrets.

## Observability and operator controls

- **Metrics:** additive label-free, low-cardinality counters/gauges in the
  existing `/api/v1/metrics` style (no worker names, addresses, paths, or
  digests), covering shared-store reads/bytes/errors/fallbacks, mirror
  publish successes/failures/bytes, peer serves/fetches/bytes, peer
  fallbacks/evictions/pins, peer auth denials/rate limits, corruption
  detections, and transfer latency outcomes. Existing
  `sandman_worker_cache_*` metrics and placement explain/cache report data
  remain the baseline; keep counters documented as operational indicators,
  not durable billing, because live-worker reports disappear when a worker
  leaves.
- **Status and diagnostics:** expose redacted additive status through
  existing host status/capabilities/cache report surfaces (for example
  capability enabled/disabled, persistence/peers config, mirror health,
  fallback counts, last redacted error class) and keep `sandman explain
  placement` faithful to the stored decision without recomputing. Errors
  name digest/part and error class, never content, paths, tokens, or signed
  URLs.
- **Operator controls:** default-off configuration/capability flags per
  worker and daemon; explicit enable/disable of mirror publish, shared
  read, peer serve, and peer fetch; ability to drain a host (stops new
  placement and new peer serves; existing leases follow drain policy) and
  to disable the feature fleet-wide as a kill switch without state
  migration. Firewall/mount/bucket access changes are documented as part
  of enablement/rollback.
- **Health and alerts:** distinguish availability fallback (degraded,
  non-fatal while control-plane path works) from correctness/security
  failures (digest/size mismatch, repeated auth denials, corruption). Add
  redacted health fields and operator runbook entries/alerts with clear
  owner roles (`fleet-on-call`/`storage-on-call`, security reviewer for
  boundary changes) only when implementation is approved; no new alert
  codes are claimed by this design.
- **Audit:** configuration/enablement mutations follow the existing
  mutation audit convention (op, actor/source, timestamp, status, no
  bodies/secrets). Do not log digests lists or object bytes in audit
  records.

## Risks and mitigations

| Risk | Affected path | Mitigation / gate |
|---|---|---|
| Unauthorized object read / broader data access | Shared store, peer | Read-only least-privilege credentials/mount; digest-only namespace; separate credentials; TLS/mTLS or accepted trusted-LAN boundary; identity/RBAC prerequisite for multi-team; threat-model update |
| Worker acts as network server / lateral movement | Peer | Default off separate listener; authenticated peer identity/transport; firewall peer-only rules; only digest GET, no listing/state/secrets; rate/request/byte caps; explicit security review |
| Corrupt/truncated/poisoned input accepted | All | Per-part/full SHA-256 + exact size on every transport; atomic temp publication; discard+cache-evict+fallback on mismatch; digest/size failure counters |
| GC/retention deletes object during read or mirror outlives authority | Shared store, peer | Existing reference protection; no GC while active jobs; bounded grace for mirror deletes; disabled/aligned provider lifecycle; optional durable read leases only with state-inventory/backup/GC work |
| Stale cache reports / eviction mid-fetch / drain mid-fetch | Peer | Advisory TTL reports; bounded candidates; per-serve pin/open-fd; timeouts, abort cleanup, deterministic fallback; fault tests |
| Hot peer / fairness / worker overload | Peer | Per-peer/per-worker concurrency and byte caps; separate pools; bounded candidate ranking; load/queue factors remain; policy versioning for weight changes |
| Shared store outage/slow mount/provider throttling | Shared store | Timeouts, bounded retries, fallback to control plane; health/metrics degradation; not a placement hard dependency |
| Credential or metadata leakage through logs/metrics/state | All | Secret references and redaction; memory-only resolved credentials; no paths/tokens/URLs/digests in labels; audit without secrets; backups exclude secrets |
| Mirror credentials source-connector confusion | Shared store | Separate configuration/identity from source connectors; no connector credential reuse or worker exposure; shared adapter only if capabilities are explicit |
| State/backup/restore divergence | All | Local CAS remains authority; mirror/peer/cache derived and excluded from backup; restored local CAS verified; no automatic mirror import |
| Resource exhaustion (disk, memory, connections, DoS) | All | Fixed buffers, bounded scratch/cache, cancellation/deadline propagation, rate/byte/request limits, disk-pressure pause, non-fatal best-effort cache writes |
| Measurement overclaim | All | Preserve single-sample/tmpfs/loopback caveats; require qualified full-scale/multi-host evidence before rollout; no fleet claims from bounded fixtures |

## Explicit non-claims

- Nothing here is implemented, benchmarked, or security-audited for shared
  storage or peer transfer. There is no production code, wire protocol,
  configuration schema, or migration in this change.
- No 50 GiB / 8 GiB cgroup, 100 GiB object, 1M-file, or real multi-host/WAN
  measurement is claimed; the recorded transfer evidence is bounded
  loopback/tmpfs smoke and fault-fixture evidence, and the 64 MiB cache
  subcase in `streaming-transfer.md` is a design target, not a measured
  fleet result.
- No claim that control-plane relay is currently a measured bottleneck, that
  warm-cache overlap is measured at fleet scale, or that shared storage or
  peer transfer will improve a particular deployment without measurement.
- No claim that S3-compatible connectors or the current cloud object-store
  abstraction can serve as a shared input store; they are source connectors
  with read/list/GET semantics and local CAS staging.
- No claim that an external store is durable authority, backup target,
  cross-installation replica, or disaster-recovery source.
- No claim of multi-tenant isolation, per-worker identity, mTLS, at-rest
  object encryption, or security suitability beyond the documented
  single-team trusted-LAN threat model.
- No change to retention/GC policy, worker cache defaults, placement policy
  version 1 weights, backups, restore semantics, or connector behavior.

## Assumptions and deferred/out-of-scope items

- **Assumption:** control-plane local CAS remains the single source of
  truth and remains available for fallback in all deployments where these
  transports are enabled; a deployment without that fallback is a different
  availability design and out of scope.
- **Assumption:** shared storage is an operator-provided, read-only input
  plane with reliable immutable object semantics and sufficient bandwidth;
  its availability/capacity are operational responsibilities.
- **Assumption:** job/attempt lifecycle and existing reference protection
  bound reads for normal workloads; non-job raw readers are out of scope
  unless coordinated through the control plane.
- **Deferred:** per-worker identity/mTLS and access-control policy (required
  before peer production rollout; the bounded opt-in `rbac` slice is not
  complete per-repo/worker authorization); per-repo tenant-scoped store
  authorization; a shared read/peer transport, capability negotiation, or
  live cloud mirror driver (the filesystem backend/migration slice exists);
  authoritative external storage and its backup/GC/migration story;
  resumable/range peer transfers and multi-source chunk assembly;
  large-output streaming; encryption-at-rest/key-management design;
  cross-installation replication and federation; autoscaling/capacity
  federation.

## Open questions and decision points

1. **ADR 0014 gate validation:** what exact multi-host/WAN bottleneck
   thresholds and full-scale qualification artifacts justify proceeding
   beyond locality scheduling for shared storage, and separately for peer
   transfer?
2. **Shared-store backend contract:** read-only mount, S3-compatible
   endpoint, native GCS/Azure endpoint, or multiple drivers; which provider
   capabilities (immutable identity, checksum, conditional put, lifecycle
   control) are mandatory, and what is the minimal separate internal
   write/read interface that does not disturb source connectors?
3. **Authorization scope:** is one read-only credential for all mirrored
   objects acceptable under the trusted single-team model, or is per-repo/
   per-worker scoped access required before any rollout? This depends on the
   bounded opt-in `rbac` slice being extended to complete route/resource
   authorization and per-worker identity (both still deferred/incomplete).
4. **GC/read coordination:** is bounded grace plus existing active-job
   protection sufficient for shared-store reads, or are durable read
   leases/markers required? If durable, what state root, backup, restore,
   deep-check, and GC protocol applies?
5. **Peer identity/transport:** which per-worker credential/handshake and
   transport security mechanism is acceptable, and how are peer addresses
   discovered/validated behind NAT/firewalls without widening the seven
   threat-model conditions?
6. **Peer protocol details:** full-object GET versus bounded range/resume,
   candidate count, timeout/backoff values, per-peer fairness limits, and
   cache pin/serve accounting; what deterministic fault tests are required
   before enabling by default?
7. **Cache policy for large objects:** should cache default/maximum
   guidance, admission policy, or pinning behavior change for large inputs,
   and how will warm-hit/bytes-saved evidence be recorded without overclaim?
8. **Placement integration:** whether shared/peer warmth becomes a
   new `placement-policy-v2` factor after measurement, what weights/explain
   fields are needed, and how stale/missing signals are represented.
9. **Observability/capacity:** exact metric names/cardinality budgets,
   mirror status reporting without expensive bucket walks, and how external
   mirror capacity/cost enters capacity planning without local disk
   pressure confusion.
10. **Rollout/qualification:** canary size, rollback tests, and which
    operator/security roles sign off each phase; what evidence is required
    to move from shadow reads to peer serving on constrained links.

## Consequences

- Positive: documents a bounded, additive architecture that preserves
  current correctness, backup/restore, locality, and connector contracts
  while defining safe shared-read and peer-transfer paths if measurements
  justify them.
- Cost: any approved implementation adds new configuration, credentials,
  network/mount dependencies, concurrency/backpressure controls, metrics,
  and security review work; workers remain able to fall back to the
  control plane by design.
- Immediate effect of this record: none on runtime behavior or state. The
  existing verified control-plane streaming path, local CAS, worker cache,
  and locality scheduling remain the supported implementation; ADR 0014
  and the expansion deferral remain the decision of record until the gates and
  open questions above are resolved.
