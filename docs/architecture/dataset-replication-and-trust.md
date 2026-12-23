# Cross-installation dataset replication and trust model

Status: Design — design contract for full cross-installation dataset
replication activation and trust only. A bounded selected one-way pull
implementation exists under `replication/` and is documented in
[dataset-replication.md](../guides/dataset-replication.md) and
[feature-boundaries.md](feature-boundaries.md#cross-installation-replication); it
remains non-production-qualified and does not close the deferred full
trust/transport/qualification scope. This note defines the contract that an
implementation must satisfy once its activation gate is met.

- Date: 2026-12-21
- Scope: Cross-installation dataset replication design and trust model.
- Owners: `release owner` + architecture owner + `data owner`, with security
  reviewer review (matching the expansion ranking owner list in
  [`expansion-priorities.md`](expansion-priorities.md))
- Related:
  [`expansion-priorities.md`](expansion-priorities.md),
  [`promotion.md`](../guides/promotion.md) and
  [`adr/0004-dataset-promotion.md`](../adr/0004-dataset-promotion.md),
  [`dataset-contracts.md`](../guides/dataset-contracts.md),
  [`dataset-contract.schema.json`](../dataset-contract.schema.json),
  [`dataset-drift.schema.json`](../dataset-drift.schema.json), and
  [`adr/0011-dataset-contracts.md`](../adr/0011-dataset-contracts.md),
  [`revision-assessment.md`](../guides/revision-assessment.md),
  [`revision-assessment.schema.json`](../revision-assessment.schema.json), and
  [`adr/0009-revision-assessment.md`](../adr/0009-revision-assessment.md),
  [`dataset-analysis-contracts.md`](../reference/dataset-analysis-contracts.md) and
  [`adr/0010-reverse-provenance-index.md`](../adr/0010-reverse-provenance-index.md),
  [`backup.md`](../operations/backup.md) and [`state-ownership.md`](../operations/state-ownership.md),
  [`events.md`](../reference/events.md) and
  [`adr/0012-event-bus.md`](../adr/0012-event-bus.md),
  [`broker-adapter.md`](broker-adapter.md),
  [`cloud-object-storage-connectors.md`](../connectors/cloud-object-storage-connectors.md)
  and [`cloud-connector-abstraction.md`](../connectors/cloud-connector-abstraction.md),
  [`streaming-transfer.md`](../contributing/streaming-transfer.md),
  [`adr/0008-source-connectors.md`](../adr/0008-source-connectors.md),
  [`workspace-model.md`](../concepts/workspace-model.md) and
  [`adr/0013-workspace-environments.md`](../adr/0013-workspace-environments.md),
  [`migrations.md`](../operations/migrations.md), [`compatibility.md`](../reference/compatibility.md),
  [`quotas.md`](../operations/quotas.md), [`disk-pressure.md`](../operations/disk-pressure.md),
  [`adr/0014-transfer-and-locality-decision.md`](../adr/0014-transfer-and-locality-decision.md),
  [`security/sandman-threat-model.md`](../concepts/sandman-threat-model.md), and
  [`security/public-private-boundary.md`](../contributing/public-private-boundary.md)

## Contents

- [Summary and decision](#summary-and-decision)
- [Context and evidence](#context-and-evidence)
- [Scope, assumptions, and non-goals](#scope-assumptions-and-non-goals)
- [Invariants](#invariants)
- [Identity and immutable revision addressing](#identity-and-immutable-revision-addressing)
- [Replication protocol](#replication-protocol)
- [Trust, authentication, keys, principals, and tokens](#trust-authentication-keys-principals-and-tokens)
- [Provenance, verification, and quality evidence](#provenance-verification-and-quality-evidence)
- [Conflict resolution, promotions, and deletes](#conflict-resolution-promotions-and-deletes)
- [Offline and intermittent networks, retries, idempotency, and partial transfer](#offline-and-intermittent-networks-retries-idempotency-and-partial-transfer)
- [Quotas, limits, backpressure, and retention](#quotas-limits-backpressure-and-retention)
- [Compatibility and versioning](#compatibility-and-versioning)
- [Security and threat model](#security-and-threat-model)
- [State, configuration, and manifest sketch](#state-configuration-and-manifest-sketch)
- [Evidence citations](#evidence-citations)
- [Risks and mitigations](#risks-and-mitigations)
- [Open questions and deferred decisions](#open-questions-and-deferred-decisions)
- [Acceptance/test matrix sketch](#acceptancetest-matrix-sketch)
- [Activation gate and next actions](#activation-gate-and-next-actions)

## Summary and decision

**Decision:** the bounded selected path implements
**one-way, single-writer, immutable-revision pull replication** with explicit
origin-qualified identity, pinned peer trust, signed manifests, verified
streamed object transfer, and fail-closed evidence handling
([dataset-replication.md](../guides/dataset-replication.md),
[ADR 0024](../adr/0024-cross-installation-dataset-replication.md)); full
activation and remaining trust/transport/qualification scope stay deferred.

1. **One authority per repository.** Each replicated repository has exactly
   one authoritative `origin` installation. Replicas are read-only mirrors of
   immutable commits, blobs, and selected evidence. There is no active-active
   multi-writer replication, no automatic merge, and no cross-installation
   promotion. This preserves the single-control-plane consistency model and
   the existing same-repository branch CAS in
   [ADR 0004](../adr/0004-dataset-promotion.md).
2. **Pull-based protocol.** The destination initiates outbound HTTPS requests
   to the source, fetches a source-signed manifest, then fetches missing
   immutable objects and evidence. The source grants only scoped, read-only
   access. The destination never exposes an inbound replication listener, and
   the source never needs credentials to mutate the destination. Pull also
   naturally tolerates destination restarts and source/destination downtime.
3. **Immutable truths travel; mutable control-plane state does not.** Blobs,
   commit records, resolved-view manifests, promotion evidence, contracts,
   quality evaluations, producer assessments, and explicit tombstones are
   replicated as immutable, digest-addressed records. Live state such as
   secrets, jobs/scratch, logs, workers, fleet registry, quotas, notifications,
   backup archives, and event cursors is not replicated.
4. **Origin-qualified identity.** Existing commit ids are 16-lowercase-hex
   installation-local ids; blob ids are SHA-256 content digests. Replicated
   revisions are addressed as
   `(originInstallationId, repo, commitId, recordDigest, viewDigest)` and never
   as a bare commit id. A destination stores them in a read-only replica
   namespace and keeps them separate from local repositories.
5. **Explicit local materialization.** A destination may explicitly
   materialize a verified replica revision into a local repository and branch
   as a **new local commit** with its own local commit id and an immutable
   replication provenance sidecar. Materialization does not claim source
   evidence is local production eligibility; local validation/promotion policy
   applies. Existing promotion remains same-repository branch CAS.
6. **Trust is pinned out of band.** Each installation has a stable
   `installationId` and an Ed25519 signing key. Peers are enrolled by
   comparing installation id and key fingerprint out of band; there is no
   silent trust-on-first-use. Destination-to-source access uses scoped,
   read-only, revocable tokens stored only as secret references; source
   manifests and bundles are signed and verified before anything becomes
   visible.
7. **Data verification is end to end and bounded.** Every object is streamed
   with incremental SHA-256 and exact-size verification into isolated staging,
   then atomically promoted into the content-addressed store. Commit-record
   digests, view digests, provenance closure, and evidence digests are
   checked before a sync commits its cursor. Partial or failed transfers are
   invisible and resumable.
8. **Reuse existing primitives where they already exist.** The design builds
   on the content-addressed store (`repos/.objects`, commit ops and resolved
   views), connector bounds/checkpoint/retry/lease patterns, the streaming
   upload/digest/crash-reconciliation contract, deep-check/backup consistency rules,
   immutable assessment and contract evidence, promotion audit manifests, the
   event bus as an observation surface only, and the object-store driver port
   only as an optional blob transport.

This is an architecture decision and threat-model extension, not a claim of
implementation or qualification. It satisfies no expansion prerequisite by itself.

## Context and evidence

The repository currently has deliberately single-installation authority:

- Promotion v1 moves a destination branch pointer to an existing finished
  commit in the **same repository** by expected-head CAS and explicitly
  refuses cross-repository promotion with
  `promotion_cross_repo_unsupported` ([`promotion.md`](../guides/promotion.md),
  [ADR 0004](../adr/0004-dataset-promotion.md)). The plan records source
  commit/provenance/validation evidence and apply writes an immutable audit
  manifest; downstream delivery is exactly-once through the local delivery
  ledger keyed by `(repo, branch, commit)`.
- Workspaces/environments are ownership and policy scopes on one control
  plane. ADR 0013 explicitly does not add cross-daemon resource references,
  cross-daemon promotion, per-principal identity, RBAC enforcement, or tenant
  isolation; those are deferred designs
  ([`workspace-model.md`](../concepts/workspace-model.md#identity-rbac-and-multi-tenancy-boundary),
  [ADR 0013](../adr/0013-workspace-environments.md)).
- The durable event bus has no cross-daemon global ordering or federation,
  events are emitted after authoritative domain writes as an observation
  surface, and delivery is at-least-once with receiver deduplication
  ([`events.md`](../reference/events.md), [ADR 0012](../adr/0012-event-bus.md#9-explicit-non-goals-and-test-matrix)).
  The broker file adapter is not a distributed broker (no multi-writer lock,
  replication, or network transport) ([`broker-adapter.md`](broker-adapter.md)).
- Backup/restore is single-installation with an off-host archive copy and a
  documented offline restore procedure; live restore remains manual/stopwatch
  ([`backup.md`](../operations/backup.md), [`state-ownership.md`](../operations/state-ownership.md),
  [`qualification-evidence.md`](../contributing/qualification-evidence.md) E19). Backup is
  not replication and does not carry secrets.
- Dataset contracts are immutable, versioned, canonically hashed documents;
  mutable state is limited to selector bindings and immutable derived
  evaluation records. Contract evidence is folded into quality report hashes
  and promotion validation ([`dataset-contracts.md`](../guides/dataset-contracts.md),
  [ADR 0011](../adr/0011-dataset-contracts.md)).
- Revision assessments are write-once job-keyed documents with subject
  binding, evidence anchors, policy snapshots, and fail-closed verification
  ([`revision-assessment.md`](../guides/revision-assessment.md),
  [ADR 0009](../adr/0009-revision-assessment.md)). Promotion planning refuses
  unreadable, tampered, or subject-mismatched assessments.
- The reverse provenance index is a rebuildable projection keyed by
  `(repo, 16-hex commit id)` that verifies entries against bounded
  authoritative record digests; it is never authority
  ([ADR 0010](../adr/0010-reverse-provenance-index.md),
  [`dataset-analysis-contracts.md`](../reference/dataset-analysis-contracts.md)).
- Source connectors already define a durable, bounded, checkpoint-after-commit
  immutable revision protocol, secret references, retry bounds, and complete
  scan semantics ([ADR 0008](../adr/0008-source-connectors.md)). The cloud
  object-store abstraction separates provider transport/auth from shared
  sync semantics and keeps credentials out of declarations, logs, records,
  and backups ([`cloud-connector-abstraction.md`](../connectors/cloud-connector-abstraction.md),
  [`cloud-object-storage-connectors.md`](../connectors/cloud-object-storage-connectors.md)).
- Streaming upload/worker transfer has bounded-memory streaming, incremental
  digest verification, resumable sessions, idempotent completion, crash
  reconciliation, and artifact-level fault coverage. Full multi-host/WAN
  measurement is not present ([`streaming-transfer.md`](../contributing/streaming-transfer.md),
  [`adr/0014-transfer-and-locality-decision.md`](../adr/0014-transfer-and-locality-decision.md)).
- The threat model is a trusted-LAN single-team deployment with explicit auth
  modes including an opt-in bounded `rbac`/session/OIDC slice (partial route
  authorization), an optional shared worker token, no mTLS, no per-worker
  identity, and an explicit rule that full identity/RBAC/tenancy becomes
  required when the deployment becomes multi-cluster or multi-tenant
  ([`security/sandman-threat-model.md`](../concepts/sandman-threat-model.md),
  [`feature-boundaries.md`](feature-boundaries.md#identity-and-access)).
- The expansion ranking ranks full cross-installation replication activation as deferred and
  sets its activation trigger and prerequisites: per-installation identity
  and authorization; explicit ownership, conflict/idempotency/precedence,
  durable cursor/tombstone/GC, authenticated encrypted transport,
  outage/split-brain tests, provenance across installations, and operator
  migration/backup surfaces
  ([`expansion-priorities.md`](expansion-priorities.md#5-deferred-cross-installation-dataset-replication)).
  A bounded selected one-way pull path is now implemented and
  non-production-qualified in
  [dataset-replication.md](../guides/dataset-replication.md) and
  [ADR 0024](../adr/0024-cross-installation-dataset-replication.md); the
  full design below remains the contract for remaining activation scope.

## Scope, assumptions, and non-goals

### Assumptions

- The bounded selected path uses per-installation Ed25519 identity, pinned
  peers, scoped read-only source grants, and signed manifests as documented
  in the operator guide. The full design additionally requires the complete
  scoped principal/RBAC authorization boundary designed in ADR 0013/0015/0016
  (bounded opt-in `rbac` exists with partial route coverage); this design
  specifies the additive peer principal, keys, grants, and transport on top
  of that boundary and does not itself implement full ADR 0013 enforcement.
- Source and destination run compatible Sandman binaries that negotiate the
  replication protocol explicitly. No compatibility with a nonexistent earlier
  replication protocol is assumed.
- Repositories are the unit of replication. Datasets inside one repository
  share its authority; branches are replicated as ref observations, not as
  independent authorities.
- The destination operator accepts that replicated bytes are untrusted input
  until structure, digests, closure, signatures, and local policy have been
  verified. Signature verifies origin authenticity, not data safety.
- No multi-hop trust delegation is assumed for v1. A revision's identity is
  the origin installation that signed the manifest and commit evidence; a
  replica that re-exports to a third installation is not implied and requires
  a future decision.

### Explicit non-goals (v1)

- Active-active or multi-writer replication, bidirectional sync, automatic
  conflict merging, CRDTs, global ordering, and cross-installation atomicity.
- Cross-installation promotion or transparent branch federation. Promotion
  remains a same-repository local CAS; destination uses explicit
  materialization plus local policy if it wants a local revision.
- Federated execution, remote worker attachment, cross-daemon scheduling,
  leases, or job cancellation. Workers remain attached to one control plane.
- Replicating secrets, service tokens, private keys, per-job secret mounts,
  job scratch, logs, worker registry/capabilities, fleet `peers`, quotas
  config/state, notifications config/delivery, event log/cursors, backup
  archives, or scheduled backup state.
- Using the event bus or webhooks as the replication transport, ordering
  authority, or delivery guarantee. They are local observation/notification
  surfaces only.
- Using shared distributed object storage as a coordination authority, lock
  service, or replacement for a signed manifest. Consistent with
  [ADR 0014](../adr/0014-transfer-and-locality-decision.md), an object store can
  only be a dumb optional blob transport for immutable bundles.
- Presenting backup/restore, off-host archive copies, or restore drills as
  disaster replication. Those remain single-installation procedures.
- Guaranteeing deletion from a peer once bytes have been copied. Tombstones
  and retention are cooperative; legal/confidentiality erasure requires
  operator action and cannot be cryptographically guaranteed after transfer.
- Automatic acceptance of remote assessments as local production eligibility,
  or automatic re-trigger of local downstream jobs from replicated ref
  observations.
- Arbitrary user-defined replication plugins/scripts or dynamic loading.
- Multi-tenant isolation, per-user RBAC enforcement beyond the bounded
  replication peer grants (which are not per-user principals), or
  internet-facing unauthenticated replication endpoints.

## Invariants

1. **Immutable bytes are never modified.** Blob identity is SHA-256 content;
   a commit/revision record is write-once and addressed by origin-qualified
   identity plus canonical digest. Verification failure quarantines or
   rejects; it never rewrites received bytes into a "fixed" object.
2. **Nothing partial is visible.** Staging objects, incomplete transfers,
   failed evidence verification, uncommitted manifests, and unverified
   tombstones are invisible to readers and do not advance cursors.
3. **Checkpoint after data.** The destination persists verified objects,
   commit records, evidence, and import/ref records before committing the
   durable cursor. The source persists an export/pin record before issuing a
   manifest. This is the same checkpoint-never-outruns-data rule as
   [ADR 0008](../adr/0008-source-connectors.md).
4. **Single writer per origin repo.** The source is authoritative; a
   destination replica branch has exactly one configured source mapping. No
   last-writer-wins merge exists.
5. **Local contracts remain authoritative locally.** Replicated data does not
   bypass local promotion preconditions, branch protection, validation policy,
   idempotency, audit, secret redaction, or quotas. Local mutations triggered
   by materialization are ordinary local operations.
6. **Fail closed on trust and evidence.** Invalid signature, unrecognized
   pinned key, unknown protocol/schema version, digest mismatch, missing
   provenance closure, or unverifiable remote assessment cannot satisfy a
   local required validation check. Gaps are explicit, mirroring existing
   `complete: false` and `unavailable` evidence handling.
7. **No secrets cross the boundary.** Only explicitly permitted immutable
   dataset and evidence records replicate. Tokens, private keys, job secrets,
   host paths, environment values, and raw logs never enter replication
   manifests, state, events, errors, or backups.
8. **Replication never blocks local correctness.** Source read-only export
   does not hold the store lock across a network transfer; destination
   replication failures never fail local jobs, promotion, or publication.
9. **Deletes are explicit; GC is local.** Absence from a manifest never means
   delete. Blob GC on either side considers local and replicated references;
   source and destination GC are independent.

## Identity and immutable revision addressing

### Installation identity

Each installation has:

- `installationId`: stable random identifier generated at first replication
  use (for example UUIDv4 or 128-bit random hex), stored in the
  authoritative installation record. It is not derived from hostname, IP, or
  mutable deployment name.
- `keyId` and Ed25519 signing public key; the private key is secret material
  stored only on the installation (see
  [Trust, authentication, keys, principals, and tokens](#trust-authentication-keys-principals-and-tokens)).
- Public key fingerprint `sha256:<hex>` over the canonical public-key
  descriptor (algorithm + key bytes), shown to operators for out-of-band
  comparison.

Cloning a backup or state directory to a second live installation while
keeping the same `installationId`/key is an identity collision and is
forbidden. Restoring an installation's identity key from an operator secret
store is allowed only for disaster recovery after decommissioning the old
host; otherwise the replacement installation generates a new identity and
re-enrolls peers.

### Blobs and views

Existing Sandman storage already provides the primitives:

- Blob content is addressed by lowercase SHA-256 of the exact bytes
  (`repos/.objects/<aa>/<rest>`), with exact size recorded by commit ops
  (`internal/store/store.go` `fileOp`).
- A commit record (`CommitRec`) contains `id` (16 lowercase hex), `repo`,
  `branch`, `parentId`, `finished`, `empty`, ordered `ops` (write, append,
  overwrite, delete tombstone), `provenance` commit ids, and managed lifecycle
  metadata. Its canonical bytes can be digested with the existing
  `sha256-raw-v1` style used by the reverse provenance index
  ([ADR 0010](../adr/0010-reverse-provenance-index.md)).
- A resolved revision view maps each path to accumulated content (the view
  entries concatenate or reset ordered parts). The current system computes
  per-path hashes lazily. For replication, define a versioned canonical
  **view digest** (`replica-view-v1`) over sorted relative POSIX paths and
  each path's resolved `{sha256, size}` plus explicit absence/tombstone state.
  A view digest is computable from the commit's readable ancestors and blobs;
  if any ancestor/blob is missing, the digest is not defined and the revision
  is not exportable as complete.

Blob digests are global across installations (same bytes, same SHA-256) and
may be deduplicated in the local content-addressed store. Commit ids are
**not** globally unique: they are random 16-hex installation-local ids. Two
installations can independently allocate the same 16-hex id with different
content, and existing provenance/index/reference syntax interprets bare ids
in the local store.

### Canonical replicated revision identity

A replicated revision is always origin-qualified:

```text
ReplicaRevisionRef =
  originInstallationId
  + repo
  + commitId
  + recordDigest      // sha256 of canonical commit record bytes
  + viewDigest        // replica-view-v1 digest of resolved view
```

Rules:

- The tuple `(originInstallationId, repo, commitId)` is the stable logical
  revision key. `recordDigest` and `viewDigest` are immutable verification
  anchors. A later manifest for the same logical key with a different digest
  is an integrity/trust conflict (`replication_identity_conflict`), never an
  update.
- Provenance entries inside the replicated record (`parentId`,
  `provenance[]`) are interpreted in the **origin namespace** for that same
  repository and origin. They are not resolved against local commits.
  Cross-installation references in imported provenance include the origin id
  explicitly; a missing ancestor is a closure gap.
- Remote reference syntax for APIs/CLI is explicit and origin-qualified, for
  example `replica:<originInstallationId>/<repo>@<branch|commitId|tag>`.
  Existing local `<repo>@<ref>` grammar is unchanged and never silently
  resolves to a replica. A commit-id-shaped remote ref must resolve to an
  exact replicated commit and never fall back to a branch/tag, preserving the
  revision-resolution precedence in
  [`dataset-analysis-contracts.md`](../reference/dataset-analysis-contracts.md#revision-references).
- Replica refs/branches are stored as source-signed **ref observations**:
  `(origin, repo, refName, sequence, headCommit, priorHead?, observedAt,
  promotion/ref evidence refs)`. `sequence` is a durable monotonic source
  export sequence for that `(installation, repo)` (or installation-wide),
  allocated by the source's replication state under its lock before the
  manifest is signed. It is not derived from wall-clock time. Same sequence
  with different body is a conflict; lower sequence is stale and ignored.
- Tags are replicated as immutable tag records pointing to origin-qualified
  commit ids, with the same tag-scope validation as local tags (`repo@tag`
  and global tag semantics); invalid payloads are rejected, not coerced.
- Local materialization creates a new 16-hex local commit id and normal local
  commit record. Its provenance sidecar holds the origin-qualified identity
  and digest anchors. Existing local `provenance` arrays must not be stuffed
  with remote commit ids because local resolution would misinterpret them;
  the sidecar is the unambiguous cross-installation provenance anchor.

## Replication protocol

### Roles and configuration

An installation may be a source, a destination, or both for different
repositories/links. For each link:

- `source`: owns the authoritative repo(s) and exports signed manifests and
  immutable records over authenticated read-only endpoints.
- `destination`: pulls manifests, stages/verifies records, stores them under
  the read-only replica namespace, advances its durable cursor, and optionally
  mirrors replica refs and explicitly materializes local commits.
- `linkId`: destination-owned deterministic/stable identifier for the
  directional mapping. One destination replica `(origin, repo)` has exactly
  one link; conflicting mappings are rejected at configuration time.
- Repository mapping maps `sourceRepo` to a destination-local replica name
  (for example `orders` from origin A to replica `orders`). The origin is
  always part of replica identity, so two origins may replicate repositories
  with the same name without collision.

Enrollment and configuration are explicit operator actions on both sides:
source creates a scoped read-only grant for the destination; destination
stores the source descriptor, pinned key fingerprint, endpoint, token secret
reference, repo/ref/evidence mapping, policies, and limits. No link is
enabled by peer discovery or mDNS.

### Transport model

- Primary transport: destination-initiated HTTPS pull. Source endpoints never
  mutate repositories, refs, commits, promotions, or jobs; the only
  source-side bookkeeping is bounded, idempotent immutable export/pin
  allocation and pin renewal under source replication state. No source-side
  inbound access to the destination is needed.
- HTTPS is required. TLS certificate validation uses the system/custom CA or
  an operator-pinned certificate fingerprint. Plaintext is allowed only for
  an explicit loopback test endpoint with a visible warning, matching
  connector endpoint rules ([ADR 0008](../adr/0008-source-connectors.md)). URL
  userinfo, embedded credentials, non-HTTP(S) schemes, and redirects that
  change origin or would forward credentials are rejected. Link-local and
  cloud-metadata address ranges are refused unless explicitly opted in for a
  controlled test endpoint.
- Requests never carry tokens in URLs or query strings; bearer material is
  resolved from the local secret store at attempt time and sent only to the
  configured source origin.
- Optional offline/store-and-forward transport: the same signed manifest and
  immutable bundle format can be exported to a file or an object store using
  the existing `ObjectStoreDriver` port and secret-reference rules
  ([`cloud-connector-abstraction.md`](../connectors/cloud-connector-abstraction.md)).
  In that mode the object store is only a passive container for immutable
  encrypted/opaque bundles; it is not a coordination, ordering, or trust
  authority. The destination verifies the same pin/signature/digests before
  accepting anything. Bundle encryption keys, if used at rest, are
  operator-managed and never stored in the object store config/state.

### Endpoint sketch

The bounded selected path implements these source-side read endpoints under
`/api/v1/replication/v1/` with schema-versioned contracts in the operator
guide; peer routes authenticate with scoped read-only grants outside the
operator session middleware:

| Method/path | Purpose |
| --- | --- |
| `GET /api/v1/replication/v1/descriptor` | Signed installation descriptor: protocol versions, installation id/key id/public key, capabilities, limits, source time-free sequence bounds. |
| `POST /api/v1/replication/v1/exports` | Idempotently create/return a signed immutable export manifest for selected repo/refs/evidence/cursor bounded by limits (or return a no-change observation). Allocates durable export/pin state only; source repository/ref/promotion data is never changed. |
| `GET /api/v1/replication/v1/manifests/{exportId}` | Fetch an already-created immutable signed manifest. |
| `GET /api/v1/replication/v1/blobs/{sha256}` | Stream immutable blob bytes, supporting `Range`/offset and exact size/digest expectations for resumable transfer. |
| `GET /api/v1/replication/v1/evidence/{kind}/{id}` | Fetch an allowed immutable evidence object (contract version, evaluation, assessment, promotion audit evidence, producer manifest) by digest. |
| `POST /api/v1/replication/v1/pins/{pinId}/renew` | Boundedly extend the GC pin lease for an active export. Authenticated as destination peer. |

All source endpoints enforce authentication, repo/ref/evidence authorization,
strict parsing/bounds, rate limits, and redaction. Status/error bodies use
the shared JSON error envelope and never include tokens, secret values, host
paths, or raw peer payloads.

Destination management is local only: link/peer configuration, status,
cursor inspection, manual sync trigger, pin renewal status, divergence and
tombstone inspection, explicit replica ref reset, and explicit materialization
are local API/CLI operations under the normal operator/auth boundary and
mutation audit.

### Export and transfer sequence

1. **Negotiate.** Destination calls descriptor/hello, verifies TLS endpoint
   rules, verifies the pinned installation id/key fingerprint and signature,
   and negotiates the highest mutually supported protocol version and
   capabilities. Unknown required capability/version fails before transfer.
2. **Request manifest.** Destination sends its durable cursor (`lastSeq`,
   known origin-qualified commit ids/digests known to be complete) and
   configured repo/ref/evidence scope. Source validates authorization and
   limits.
3. **Source snapshot and pin.** Source selects only finished/immutable commit
   records and immutable blobs/evidence. Because commits and blobs are
   immutable, a coherent export snapshot is a set of ref observations plus
   their closure; no daemon-wide lock is held during transfer. Under its
   store/replication locks, source ensures the export record and bounded GC
   pins for every referenced blob/evidence object are durable, allocates the
   next sequence(s), builds the canonical manifest, signs it, persists it
   immutably, and returns it. Pins make the referenced objects GC-protected
   until expiry/renewal even if source refs move or source GC runs.
4. **Manifest verify.** Destination verifies canonical digest and signature
   against the pinned source key, protocol/version support, repo scope,
   bounds, sequence ordering, origin-qualified identity consistency, and path
   safety. Invalid or oversized manifests are rejected atomically.
5. **Plan bounded transfer.** Destination computes missing blobs/evidence by
   digest (existing local content-addressed blobs are reused without copying),
   validates closure and required evidence schema support, checks local
   quotas/disk pressure and per-link limits, and plans bounded resumable
   transfers. It persists a durable sync/journal intent (prepared) before
   fetching.
6. **Stream and verify objects.** For each missing blob/evidence object, the
   destination streams into staging under `.tmp-replication/` (or an ignored
   staging directory on the same filesystem), computing SHA-256 and exact byte
   count with bounded memory, optionally using ranged/resumable chunks and
   `Upload-Offset`-style status. On completion it verifies digest/size against
   the signed manifest, then atomically promotes into the content-addressed
   store (`repos/.objects` or equivalent) and records the object as verified.
   Mismatch, truncation, or over-limit discards the staged object and fails
   the attempt with no visibility.
7. **Verify revision structure and evidence.** After blob closure, verify each
   commit record canonical digest, parent/provenance closure within the
   origin namespace, resolved view digest (`replica-view-v1`), tag/ref
   observation structure, and evidence digests/subject bindings. Mark
   unavailable/unsupported evidence explicitly as gaps rather than dropping
   it silently. Any core-structure failure prevents commit.
8. **Commit replicas atomically.** Under the destination replication write
   lock and a durable operation journal, write immutable replication records
   (replica revisions, ref observations, evidence envelopes, tombstones,
   import record if requested) with atomic temp+rename, verify durable state,
   update local indexes as rebuildable projections, then commit the new
   cursor/manifest digest. The journal records deterministic operation id and
   expected cursor; startup reconciliation resumes or finalizes idempotently.
9. **Optional mirror ref observation.** If configured (default off), apply a
   replica ref observation through a local CAS on the replica namespace
   (`expected previous observed head`). A mismatch marks the replica
   `diverged`; it never overwrites. Replica ref moves do not create local
   promotions or trigger local pipeline deliveries unless an explicit future
   policy is approved; v1 default is no downstream triggers.
10. **Publish local observation.** After durable commit, emit local redacted
    events/audit (for example sync completed/failed/diverged) through the
    existing event/audit surfaces. Delivery is best-effort observation, never
    a correctness dependency.

### GC and pin interactions

- Source pins are durable records keyed by `(exportId, digest)` with bounded
  expiry and a renewal endpoint. Source GC treats active pins as references
  in addition to branch heads, open commits, tags, journals, pending
  deliveries, and commit records. Expired pins are collectible only when no
  live reference remains; a destination that loses its pin mid-transfer
  resumes/re-manifests and discards unverified partial staging. Already
  verified local blobs remain usable because local replica records reference
  them.
- Destination GC treats immutable replica revision/ref/evidence/import records
  and active tombstones as references. Staging and temp files are never
  referenced. Evidence/replica retention is bounded by explicit configured
  policy, not generic age sweeps that would silently break audit/provenance.
- Both sides validate referenced blobs for readability; an export manifest
  never names a missing or unreadable blob.

## Trust, authentication, keys, principals, and tokens

This section extends the single-installation threat model. The bounded
selected path implements per-installation Ed25519 identity, out-of-band
pinned peers, scoped read-only source grant hashes, signed manifests, and
TLS leaf verification (see [dataset-replication.md](../guides/dataset-replication.md));
the complete principal/RBAC and transport/trust contract below remains the
full-activation requirement.

### Principals and authorization

Add a replication peer principal to the ADR 0013/0015/0016 identity model for
full activation (the bounded selected path uses additive peer grants and
does not implement full per-user principals):

- Principals: `peer` (remote installation, identified by installation id +
  pinned key/fingerprint) for replication endpoints; `operator`/`service`
  for local enrollment, grant, sync, tombstone, reset, and materialization
  operations; `system` for the destination replication worker. Worker and
  existing auth behavior are unchanged.
- On the **source**, a peer grant is scoped to:
  - allowed workspaces/repositories/refs/tags and evidence classes;
  - read-only actions: descriptor, export/manifest, blob read, evidence read,
    pin renew;
  - optional expiry, max bytes per window, max concurrent transfers/sync, and
    token revision/revocation metadata.
- On the **destination**, a link mapping grants the remote origin exactly one
  destination replica namespace and optional mirror-ref/materialization
  policy. A peer cannot target arbitrary local repositories or branches.
- Cross-workspace access still follows ADR 0013: explicit grants on both
  sides are required; workspace-scoped peer credentials cannot read another
  workspace's repos or events. Replication does not imply cross-workspace
  promotion, secret access, or job execution.
- Source tokens/grants are managed by an authorized source principal;
  destination link/peer configuration is managed by an authorized destination
  principal. In the bounded selected path, local management surfaces use the
  daemon's authentication boundary and local observation events/audit carry
  value-free identifiers; full per-principal attribution requires the
  complete RBAC route/actor model and remains deferred.

### Keys and signatures

- Each installation generates an Ed25519 signing key at replication
  initialization. Private key files are 0600 in a 0700 directory, excluded
  from backups and restore extraction like `secrets/`, `excluded_secret`,
  and never logged or returned. The installation public record includes
  `installationId`, active `keyId`, public key, fingerprint, created/rotation
  metadata, and protocol/feature support.
- Manifests, export records, ref observations, tombstones, and key-rotation
  statements are signed. Signatures use a canonical JSON encoding (sorted
  keys, no whitespace variance, same canonicalization style as contract
  hashes/plan hashes) over the payload with the signature field omitted.
  The signed manifest binds: protocol version, installation id, key id,
  export id/sequence, repo/ref scope, all object/evidence digests and sizes,
  limits, and creation/expiry metadata. Signature authenticates payload and
  possessor of the source key; it does not claim freshness beyond sequence
  and expiry, and does not imply data safety.
- **Enrollment is out of band.** The destination operator receives source
  installation id, key id, public key, and fingerprint through an
  independent trusted channel (for example a signed operator handoff or
  manual fingerprint comparison) and stores a pinned peer record. Trust on
  first use is not allowed. Fingerprint mismatch or unknown key id fails
  closed.
- **Rotation.** A signed key-rotation statement from the previously pinned
  key authorizes a new key with an overlap window. Destination stores both
  keys during overlap, prefers the new key when valid, and requires an
  out-of-band re-enrollment if the old key is compromised or cannot sign.
  Rotation never permits an unknown key to sign an old sequence.
- **Revocation.** Operators can revoke a peer/key/link/token locally; future
  requests fail closed. Revocation cannot recall bytes already replicated or
  delete remote copies; that requires explicit local retention/tombstone
  handling and operator action.
- **Transport authentication.** TLS server authentication protects the
  channel; source-signed payloads authenticate source identity end to end.
  Destination-to-source requests authenticate with a source-issued scoped
  read-only bearer token resolved from a destination `secretRef`. Optional
  destination request signing (destination key proof over canonical method/
  path/body digest/timestamp/nonce) can be negotiated as an additive
  capability; a future mTLS peer-authentication variant may replace bearer
  tokens for high-assurance deployments. Tokens are hashed at rest on the
  source, never stored in plaintext in config/state, never in URLs/logs/
  events/backups, and support expiry and rotation. The design does not claim
  token replay protection beyond HTTPS and short expiry unless request
  signing/mTLS is enabled.

### Secrets and backup boundaries

- Destination tokens are secret references, not values. Source token grants
  store hashes only. Private signing keys live in secret material excluded
  from backup; public installation/peer records and link configs are not
  secret.
- Backups of a destination include immutable replica records, cursors, peer
  trust records, and link configuration, but exclude private keys and token
  values. After restore, operators restore the identity key only for disaster
  recovery of the same decommissioned installation, recreate token secret
  references, verify peer trust/revocation state, and run consistency checks.
- Backups of a source exclude its private signing key and grant token hashes
  only if they are treated as secret material; safest is to exclude/restore
  grant material from the operator secret boundary and re-enroll/rotate as
  needed. Backup manifests must not become a secret exfiltration path.
- Following
  [`security/public-private-boundary.md`](../contributing/public-private-boundary.md),
  no private key, token, private endpoint, or private dataset example is
  committed to this repository or documentation.

## Provenance, verification, and quality evidence

### What crosses the boundary

For a selected origin-qualified revision closure, the source exports:

- **Dataset content metadata:** commit records, ordered file ops (including
  file delete tombstones), resolved view manifests (path, SHA-256, size), and
  blob contents.
- **Lineage/provenance:** commit `provenance[]` and parent links within the
  origin namespace, mapped job/pipeline input bindings/commits as bounded
  metadata, and connector provenance fields where present (connector spec
  hash, run id, source identity hash, bounds, manifest digest, change
  counts). Never connector credentials or raw source payloads beyond dataset
  content.
- **Contracts and evaluations:** immutable contract version documents and
  canonical contract hashes, selector binding identity/version relevant to
  the revision (bindings themselves remain source-local control state unless
  needed for interpretation), and immutable contract evaluation records keyed
  by evaluation key. The evaluation `evaluationKey` currently hashes local
  commit ids; replicated evaluations preserve their original bytes/key under
  the origin namespace and are verified against origin-qualified revision
  identity. They are not mixed into the local evaluation key space.
- **Quality and producer evidence:** bounded producer summaries from job
  records/manifests needed for revision assessment and promotion evidence
  (job id/pipeline/version/spec digest, execution plan digest, manifest id/
  digest, input bindings/commits, datum counts, quality state/contract/
  report hash, image digest where present, artifact manifest digest/counts).
  Raw logs, environment variables, host paths, worker credentials, and
  secret values are excluded.
- **Assessments:** immutable revision assessment documents and their hashes,
  subject-bound to the origin revision/job identity and evidence digests.
- **Promotion evidence:** immutable promotion audit manifests/records (plan
  snapshots, source/destination refs, validation/quality checks, overrides,
  delivery summary, timestamps) for policy/audit visibility. They are
  evidence of what the origin did; they are not local branch mutations.
- **Explicit tombstones/deletes:** signed source retirement/delete records as
  described below.
- **Gaps:** explicit structured list of unavailable/missing/unsupported
  evidence and closure items, never silently omitted.

Evidence classes are allowlisted per link. Default excludes anything not
required to verify content/provenance/quality/promotion. Artifact blobs
beyond revision content are replicated only by explicit opt-in class and
bounds.

### Verification and trust status

Every replicated item carries one of these destination states, stored
immutably or derived deterministically:

- `verified`: canonical bytes/digests match, signature/source identity is
  pinned and valid, closure is complete, and the evidence schema is
  supported.
- `incomplete`: core content may exist but declared evidence/ancestors are
  missing or deliberately excluded; explicit gaps and `complete: false`.
- `unverified`: signature/digest/schema/subject binding failed or evidence is
  not supportable. A failed integrity check rejects the affected sync and
  never becomes visible; unsupported optional evidence is retained as opaque
  unverified bytes only if policy allows, with a gap that blocks required
  checks.
- `origin`: source installation identity and sequence/observation metadata;
  a replica revision's local `origin` is never rewritten as local.

Quality/promotion rules on the destination:

- Imported contracts/evaluations may be used as evidence for interpretation
  and audit, but local validation policy decides whether they satisfy local
  gates. Deterministic local re-evaluation can run against verified immutable
  content under the destination's own evaluator/version/bounds; results are
  new local derived evaluation records, not silently replacing origin
  evidence.
- Imported assessments remain origin-bound. A destination must not report a
  replicated revision as locally `production_eligible` merely because the
  source assessment does. Default policy treats materialized revisions as
  externally authored/unassessed locally, consistent with existing
  `external_unassessed` behavior in
  [`revision-assessment.md`](../guides/revision-assessment.md). An explicit link
  policy (`acceptSourceAssessments: false` by default) or future validation
  evidence kind would be required to trust remote assessment for local
  promotion, and must be audited and fail closed on any gap/hash/schema/
  subject mismatch.
- Quality failure, quarantine, retained/abandoned/discarded managed-commit
  lifecycle, partial output, and producer failure metadata replicate as
  immutable evidence. Destination local validation/quarantine policy still
  governs local materialization; replicated status never auto-publishes.
- Provenance gaps map to explicit evidence gaps. A missing input commit,
  missing producer manifest, unsupported schema, or source record unavailable
  yields `complete: false`/gaps and blocks required local validation rather
  than fabricating local evidence. Existing promotion/quality refusal codes
  remain the local authority.

### Materialization contract

Materialization is an explicit local mutation, never automatic from a sync:

1. Operator/service requests materialization of a verified origin-qualified
   revision into a target local repo/branch with a deterministic idempotency
   key and, by default, local validation policy.
2. Destination verifies the replica is `verified` and the target does not
   already have conflicting local content; it builds a new local commit
   through existing store primitives (`PublishView`/file ops or equivalent
   atomic output assembly), preserving local file semantics including append
   vs overwrite and tombstones.
3. The materialization creates a new local 16-hex commit id and a normal
   commit record; a replication provenance sidecar records origin
   identity/record/view digests, evidence refs, source assessment refs,
   verification outcome, and the local commit/branch. Existing commit
   `provenance` contains only local provenance ids (or empty for an external/
   manual import), and local reverse-provenance/lineage shows the sidecar as
   additive replication provenance.
4. Branch move/creation uses the existing local branch CAS and promotion/
   audit semantics; there is no cross-repository promotion path. If the
   target branch moved concurrently, the local CAS conflict is reported
   normally and retry is idempotent/reconcilable.
5. Promotion/validation policy applies locally (including environment policy,
   allowEmpty, contracts/quality, overrides, branch protection, and audit).
   Local downstream delivery is created/consumed through the existing
   `(repo, branch, commit)` delivery ledger if the local commit is published
   on a watched branch; retries/replays cannot duplicate it.

## Conflict resolution, promotions, and deletes

### Conflict classes and precedence

| Class | Detection | Resolution | Precedence/effect |
| --- | --- | --- | --- |
| Identity/digest conflict | Same `(origin, repo, commitId)` with different record/view digest, or manifest digest/signature invalid | Reject/quarantine sync; record security/integrity event | No overwrite; operator investigates; sync fails closed |
| Sequence/cursor conflict | Manifest sequence not strictly greater than cursor, or same sequence with different signed manifest digest | Reject stale/conflicting manifest | Highest signed valid sequence wins only; conflicting same sequence requires operator/reset |
| Replica ref divergence | Destination replica ref expected head differs from CAS expected previous observed head, or local mutation occurred on replica namespace | Stop mirroring that ref; mark `diverged`; no force/merge | Replica remains at last verified state; explicit reset/new mapping only |
| Two source mappings | Config/Link tries to map two origins to one destination replica `(origin,repo)` or one local branch target | Reject at configuration (`replication_mapping_conflict`) | Exclusive single-writer mapping |
| Source branch rewind/rollback | New valid signed observation from same origin has head not descendant of previous observed head | Record as a distinct observation; apply only if link policy `allowSourceRewind` is enabled and CAS matches previous observed head; otherwise stop `source_rewind_disallowed` | Origin rollback is legitimate source history; never inferred by ancestry alone; no local history rewrite |
| Evidence conflict | Imported evidence hash/subject/schema mismatch or stricter local policy fails | Mark evidence gap/unverified; block required local checks | Fail closed; never "last evidence wins" |
| Materialization target conflict | Local branch moved, protected branch, validation failure, existing conflicting import key | Existing local conflict/refusal semantics (409/precondition, idempotency check) | No local mutation; retry key/plan or resolve locally |
| Tombstone vs live reference | Source tombstone arrives while destination holds live replica refs/import/evidence refs | Mark tombstone state; retain by policy; block future mirror advance if required | No retroactive deletion of protected/local evidence without explicit policy |

Because there is one writer per origin repository, two installations never
concurrently author the same branch. "Conflict" is therefore a trust,
mapping, cursor, or local-side divergence conflict, not a data merge problem.
The design deliberately refuses automatic merge/force/rebase, mirroring the
existing stale-head and connector `target_head_changed` philosophy
([ADR 0004](../adr/0004-dataset-promotion.md),
[ADR 0008](../adr/0008-source-connectors.md)).

### Promotions across installations

- Source promotions are replicated as **immutable promotion evidence**.
  Destination stores the promotion record under the origin namespace with
  its plan/audit digests and linkage to the origin-qualified resulting and
  rollback revisions. It does not turn a source promotion into a local branch
  move or local promotion record.
- A destination replica ref mirrors the source branch's observed head only
  under the explicit link `followBranch` policy. The mirror ref move is a
  local replica-namespace CAS keyed by sequence/expected prior head, with a
  `replica_ref_updated` audit record; it is not a local promotion and applies
  no local source validation policy. Source promotion validation/override
  evidence is preserved for inspection.
- Local production branches are changed only through explicit local
  materialization and normal local promotion/branch operations. A destination
  that wants to accept a source promotion as a local release must materialize
  and satisfy local validation/policy, producing its own local audit trail.
- Rollback evidence replicates like promotion evidence. Mirror refs follow a
  source rollback only as an ordered ref observation and only under link
  policy; local rollback remains the existing destination promotion rollback
  contract.

### Deletes and tombstones

Three distinct delete notions must not be conflated:

1. **Dataset file deletion** is part of the immutable commit view (ordered
   delete tombstone ops and resolved absence in `replica-view-v1`). It
   replicates as revision content; a later revision without a file is not a
   reason to ignore earlier revisions or delete shared blobs referenced by
   earlier commits. It triggers no source-side blob deletion by itself.
2. **Repository/branch/revision retirement** at the origin is an explicit,
   signed replication tombstone record scoped to origin/repo and commit ids,
   ref names, or tags, with reason/requestedAt/evidence. Absence of a ref
   from a later manifest is **not** a tombstone and never infers deletion.
   Destination marks affected replica refs/revisions `tombstoned`/unavailable
   and stops mirroring them. Default retention retains immutable content and
   audit evidence because local imports, provenance, or legal retention may
   still reference it; a configured `onTombstone: retain|mark-unavailable|
   purge-after-grace` policy can schedule local purge only after grace and
   only if no local/replica references or legal holds protect it.
3. **Blob GC** is local to each installation. Source and destination run
   independent GC over their own store; replicated records pin blobs on the
   destination. Deleting a source blob after source GC never deletes a
   destination blob; deleting a destination blob requires destination GC to
   see no replica/local references and no hold. External/object-store bundle
   copies are outside Sandman authority and must be handled by the bundle
   store operator.

There is no anti-entropy/merkle deletion protocol in v1. Operators cannot
assume a peer erased data merely because a tombstone was published. Audit
records retain tombstone processing decisions.

## Offline and intermittent networks, retries, idempotency, and partial transfer

### Offline behavior

- Replication is pull-driven and schedule/trigger based; destination downtime
  simply leaves the cursor intact and resumes on the next successful sync.
  Source downtime leaves destination state/cursors intact; local work
  continues. Neither side blocks local jobs, promotions, publication, or
  startup on replication.
- The source never needs an inbound path to the destination. For air-gapped
  or one-way-transfer deployments, signed export bundles can be moved by the
  same manifest protocol through file/object-store transport; the destination
  imports them through the same verification/application path and cursor
  semantics.
- Retries use bounded exponential backoff with jitter and persisted
  `nextAttemptAt`, matching connector retry bounds (for example attempts
  1..10, positive bounded backoff, per-attempt timeout up to a documented
  bound). HTTP 429/503/5xx/timeouts/network errors are retryable; 401/403,
  signature/identity failure, unsupported protocol, invalid request, and
  deterministic digest mismatch are non-retryable until operator/config or
  source state changes. A `Retry-After` header is honored within a cap.
- A retry reuses the durable link attempt/journal and the same immutable
  manifest/export id where valid. No new source export is needed if the
  pinned manifest is still valid; if pins expired or manifest no longer
  resolvable, destination discards unverified staging for that export and
  re-manifests from its durable cursor. Verified blobs already promoted to
  the CAS are reused idempotently.

### Partial transfer and staging

- Blob/evidence transfers are streamed through isolated staging with bounded
  memory, incremental SHA-256 and exact byte count, and per-object size/
  total-bytes caps. Files are visible only after full verification and
  atomic rename/promote into the content-addressed store.
- Resumable transfer uses offset/range status per object/export:
  destination may resume from the last verified chunk offset within an
  in-progress session, or restart an object from zero when the source/pin
  identity changes. Chunks are bounded and staged by session id; sessions
  expire after bounded inactivity analogous to the existing resumable upload
  session contract (`streaming-transfer.md`). Chunk offset mismatch returns
  the server/expected offset; a truncated/failed chunk rolls back to the
  previous offset. Whole-object digest/size verification remains mandatory at
  completion; chunk-level checks never substitute for it.
- No multi-object staging directory is treated as a partial revision. If a
  sync fails halfway, verified objects may remain in the CAS (unreferenced
  until the revision records commit), and staging temp is cleaned on settle/
  startup. The destination commit point is atomic at the manifest/journal
  level: either all records/cursor advance or none become authoritative.
- Crash recovery reconciles the durable journal against verified objects,
  replica records, and cursor. A crash after object promotion but before
  record commit is safe: promoted objects are verified and idempotently
  reused; no cursor advance happened. A crash after record writes but before
  cursor commit is reconciled by operation id; replay is idempotent. A crash
  after cursor commit but before response/status update marks the sync
  completed on restart without re-fetching.

### Idempotency and operation identity

- Every mutation has a deterministic identity: export id/manifest digest on
  the source; apply operation id derived from
  `sha256("sandman-replication" || NUL || linkId || manifestDigest)` (or a
  client-supplied idempotency key for local materialization/reset) on the
  destination. Same key + same canonical request/material returns the stored
  result (`replayed: true`) without duplicate records or cursor movement;
  same key + different request returns `idempotency_conflict` without
  mutation.
- Source export creation is idempotent for a given request/cursor scope:
  repeated requests may return the existing pending/current export or
  create a new immutable sequence, but never mutate a previously issued
  manifest. Manifest/export IDs and sequence allocations are durable before
  response.
- Destination materialization and tombstone processing use the same
  deterministic idempotency pattern as promotion/connector publication:
  retries/duplicate responses cannot execute twice, duplicate branch moves,
  or duplicate local jobs. Downstream delivery, when enabled for local
  materialization, remains governed by the existing publication delivery
  ledger rather than a replication-specific trigger.
- Source pin renewal/expiry and destination object re-fetch are safe to
  repeat; only digest-verified immutable bytes are ever promoted.

### Failure classification sketch

Illustrative stable failure families (exact codes are an implementation/API
contract decision):

- Authentication/authorization: `replication_unauthenticated`,
  `replication_forbidden`, `replication_token_expired`,
  `replication_token_revoked`.
- Trust/identity: `replication_peer_unknown`,
  `replication_key_mismatch`, `replication_signature_invalid`,
  `replication_identity_conflict`.
- Protocol/format: `replication_protocol_unsupported`,
  `replication_schema_unsupported`, `replication_manifest_invalid`,
  `replication_path_invalid`.
- Transfer/integrity: `replication_source_unreachable`,
  `replication_source_timeout`, `replication_rate_limited`,
  `replication_digest_mismatch`, `replication_size_mismatch`,
  `replication_pin_expired`, `replication_partial`.
- Apply/conflict: `replication_cursor_conflict`, `replica_diverged`,
  `replication_source_rewind_disallowed`, `replication_mapping_conflict`,
  `replication_idempotency_conflict`, `replication_quota_exceeded`,
  `replication_backpressure`, `replication_disk_pressure`,
  `replication_evidence_incomplete`.

Errors name safe identities/digests/scopes and bounds only; never payloads,
secret values, tokens, raw peer response bodies, or host paths.

## Quotas, limits, backpressure, and retention

Replication must be bounded on both sides and must not starve local work.

### Source-side controls

- Per-peer and per-link limits: max manifest bytes/objects/commits/evidence
  items, max blob bytes/object, max bytes per export window, max concurrent
  exports/transfers, rate limit, timeout, pin count/TTL, and max evidence
  class sizes. Requests exceeding limits fail explicitly (`bounds_exceeded`/
  `replication_quota_exceeded`) without partial manifest issuance.
- Rate limiting returns 429 with bounded `Retry-After` or an explicit
  backpressure response; source never queues unbounded export work.
- Permitted evidence classes/repositories/refs are allowlisted; disallowed
  scopes fail 403 rather than returning empty/ambiguous data.
- Source pins are bounded in count/bytes/TTL; renewal is rate-limited and
  bounded. GC protects active pins, so an adversarial/hung destination cannot
  pin source storage forever; expired pins become collectible and future
  manifests reflect current readable state.

### Destination-side controls and backpressure

- Per-link config bounds: max bytes/objects/commits per sync, max object
  size, max transfer chunks/concurrency, per-attempt timeout, retry bounds,
  max stored replica bytes/count/age, max evidence size, and optional
  bandwidth/concurrency throttle. Configuration size is bounded and strictly
  validated (unknown fields rejected, safe names, bounded URLs/refs/globs).
- Before staging/fetching, destination checks replication storage quota,
  free disk/inodes, and existing disk-pressure state (`diskpressure` config
  thresholds/pause-admission semantics in [`disk-pressure.md`](../operations/disk-pressure.md)).
  Critical disk pressure pauses replication admission; warning can reduce
  concurrency/chunking. Replication staging reserves/bounds disk usage and
  fails cleanly on pressure rather than filling the daemon filesystem or
  evicting protected authoritative state. Local job/control-plane quotas and
  reservations are not changed by replication; a future additive quota scope
  may enforce fleet/workspace-level replication byte/concurrency limits
  consistent with [`quotas.md`](../operations/quotas.md), but no change to existing job
  quota accounting is implied.
- Scheduling is single-flight per link by default. Concurrent manual/startup
  sync triggers serialize/idempotently coalesce; no unbounded worker fan-out.
  Catch-up after long offline periods is bounded by configured batch limits
  and paced; it converges over multiple syncs rather than saturating network/
  disk in one attempt.
- Retention for replica records/blobs/staging/tombstones/imports/evidence is
  explicit and bounded by count/age/bytes with deterministic selection and
  protected floors (newest/active sync/import, unpurged legal holds), modeled
  on existing backup/connector retention safety rules. Generic age sweeps do
  not delete authoritative replica records/evidence referenced by local
  imports/provenance/audit; deleting replica material requires explicit
  retention eligibility and GC reference checks.
- Status/metrics expose per-link cursor, last success/failure (sanitized), in-
  flight bytes/objects, verified/staged counts, quota/disk pressure state,
  divergence/tombstone state, and pin age; no secrets, contents, or host
  paths. Alerts/owners follow the repository role names (for example
  `data-on-call` for data freshness/replica lag and `platform-on-call` for
  daemon/storage pressure) as in [`runbook-alerts.md`](../operations/runbook-alerts.md);
  exact alert codes belong to implementation.

## Compatibility and versioning

- **Protocol versioning:** request/response envelopes and manifests are
  schema-versioned with explicit protocol version (for example
  `protocol: "sandman-replication/1"`, `schemaVersion: 1`). Descriptor/
  capability negotiation advertises supported protocol ranges and required
  features (evidence classes, resumable transfer, compression/encryption
  transport options). Unknown newer protocol/schema/required feature is
  refused explicitly with a structured error; there is no silent fallback or
  best-effort partial interpretation. This mirrors worker capability/version
  negotiation in [`compatibility.md`](../reference/compatibility.md).
- **Strict parsing:** JSON requests/bodies reject unknown fields where
  existing strict contracts require it, trailing data, duplicate keys, and
  oversized inputs; additive fields within a schema version are tolerated by
  readers per repository conventions. Arrays are always arrays; optional
  fields use `omitempty`/nullable conventions from
  [`json-contracts.md`](../reference/json-contracts.md).
- **Existing schema compatibility:** replicated commit records, blobs, commit
  ops, tags, contracts (`dataset-contract.schema.json` /
  `dataset-drift.schema.json`), evaluations, assessments
  (`revision-assessment.schema.json`), and promotion manifests retain their
  source schema versions and canonical identities. The
  destination verifies support for every schema version needed to interpret/
  validate a core revision before committing it; unsupported optional
  evidence is preserved as opaque/unavailable with a gap, never guessed or
  downgraded. A future schema extension must be additive/versioned and
  mapped explicitly in the replication manifest.
- **State and migration:** the bounded selected path declares the
  `replication` state root in `internal/stateinventory` (authoritative
  included roots, secret-excluded keys, rebuildable staging/indexes as
  appropriate), registers a `replication` metadata family at version 1 with
  a `0→1` baseline, updates GC/backup/restore/reset/retention/storage
  accounting, and regenerates [`state-ownership.md`](../operations/state-ownership.md).
  Unknown newer replication state is refused (`ErrNewerVersion`), matching
  [`migrations.md`](../operations/migrations.md); downgrade requires restoring
  a pre-upgrade backup or keeping the newer binary.
- **Backup/restore:** include authoritative peer/installation public
  records, link config (secret refs only), cursors, replica records/evidence,
  tombstones, imports, and journals; exclude private keys, token values, and
  staging temp. Because references precede targets, apply the existing
  reference-before-target ordered capture/semantic verification from
  [`backup.md`](../operations/backup.md) so a backup cannot contain replication metadata
  referencing blobs absent from the store-locked `repos` capture. Restore
  preserves cursor and idempotency state; operators recreate secret
  references and verify peer/key trust before syncing. Backup/restore is not
  a replication transport or DR substitute.
- **CLI/API compatibility:** older daemons without replication routes answer
  404/unsupported explicitly; clients surface structured `UnsupportedFeature`
  rather than emulating. Additive fields/versions follow existing
  CLI/JSON/documented error-envelope conventions. No existing local API or
  schema is repurposed for remote references.

## Security and threat model

### Assets and new boundary

Assets: source dataset content and provenance, evidence/assessments/contracts,
destination local repos and promotion authority, signing keys, scoped tokens,
peer trust config, quota/disk capacity, audit/event logs, and availability of
both control planes. The new boundary is installation-to-installation over an
untrusted or semi-trusted network, with a remote peer as a potentially
malicious or compromised party. The existing trusted-LAN model is
insufficient for this boundary; implementation requires the threat-model
multi-cluster trigger and full identity/RBAC work
([`security/sandman-threat-model.md`](../concepts/sandman-threat-model.md)).

### Threats and controls

| Threat | Control | Residual / non-claim |
| --- | --- | --- |
| On-path read/modify of transfer | HTTPS + certificate validation/pinning; signed canonical manifests/bundles; digest-verified objects | Endpoint TLS/pinning config is operator responsibility; plaintext only explicit loopback test with warning |
| Fake source / MITM peer | Out-of-band pinned installation id + key fingerprint; fail-closed signature/key checks; rotation signed by old key; revocation | Operator enrollment mistakes remain; TOFU is forbidden |
| Stolen/leaked source token | Scoped read-only repo/ref/evidence grant, expiry/revocation, hashed at rest, secretRef, HTTPS only, bounded rate/limits | Token theft allows reading granted data until revoked; no write authorization exists |
| Compromised source sends malicious data | Treat content/evidence as untrusted; strict parse/bounds/path safety; verify digests/closure; no code execution from contracts/transforms; no auto-promotion/local execution; fail-closed quality/contracts; quarantine/reject | Authorized source can still send valid-but-malicious dataset content; destination policy/local validation must govern use; data-at-rest checksum is not malware scanning |
| Malicious path/tar/archive tricks | Replicate explicit path maps and blob streams only; reject absolute/traversal/NUL/backslash/duplicate/case-colliding paths; never extract remote archives with tar entry types/links/devices; staging temp files only | Future bundle/object-store transport must preserve same checks |
| Replay/duplicate manifest or request | Signed monotonic sequence/digest, durable cursor, idempotent operation ids, cached terminal result; short token expiry; optional request signing/nonce | Without request signing, transport replay of identical read requests is harmless (read-only) and protected by HTTPS; apply is local/idempotent |
| Compromised destination steals source data | Scoped exclusive grants per peer/workspace/repo/ref/evidence; no secrets/jobs/logs; revocation; audit | Data already transferred cannot be recalled; revocation stops future reads only |
| Split brain / divergent heads | Single authoritative origin per repo; destination replica namespace; CAS expected-head; `diverged` stop; no merge/force/auto-promotion; source rewind policy requirement | Operators must resolve divergence; no automatic global convergence |
| Secrets/paths leak through replication state/logs/events | Allowlisted replication payloads; secretRef only; redaction sentinels; exclude secrets/job mounts/private keys from state/backups; audit/events carry ids only | New code paths need sentinel/negative tests; inherited job env/worker-isolation limitations remain from threat model |
| Unbounded storage/DoS or source pin exhaustion | Bounds/quotas/rate limits/backpressure/disk-pressure pause, max pins/TTL, single-flight sync, streaming memory bounds, connection/read timeouts | A malicious authorized peer can consume its allowed quota until revoked; operator sizing/limits matter |
| Tampered/forged quality/contract/assessment evidence | SHA-256/record/evidence anchors, subject binding, origin qualification, fail-closed verification, local re-evaluation option, imported assessments not auto-trusted | Cryptographic verification proves origin integrity/hash, not correctness of evaluator logic or source policy; local review/evaluation remains necessary |
| SSRF / credential forwarding | Connector-style URL validation, reject userinfo/non-http(s), block metadata/link-local by default, same-origin redirect only/no credential forwarding, allowlist source endpoint | Local endpoints can still be targeted if misconfigured; admin authorization required to create links |
| Key/identity clone or backup leakage | Private keys excluded from backup; explicit recovery procedure; backup clone requires new identity; rotation/revocation; never commit keys per public/private boundary | Backup custody/operator process is external; compromise before revocation is not preventable |
| Audit attribution/misuse | Local observation events and value-free audit plus bounded opt-in `rbac` slice with partial route authorization; full per-principal auth + peer principal + mutation audit (actor, scope, outcome, redacted) | Full attribution depends on completing ADR 0013/0015/0016 route/actor authorization; bounded peer grants are not per-user principals and replication management routes are not in the complete RBAC inventory |

### Threat-model non-claims and required updates

- Replication does not imply multi-tenant isolation. A peer with access to a
  workspace repo sees that repo's content per grant; complete workspace
  route authorization must be implemented/enforced (the bounded opt-in `rbac`
  slice has partial route coverage) before any untrusted-party sharing.
- Existing docker-socket/worker privileges, unauthenticated text protocol,
  and shared worker token limitations are unchanged; replicated data is not a
  security boundary between jobs on a destination installation.
- The bounded selected path is recorded in the threat model, state inventory,
  and operator contract and has deterministic tests for redaction, key
  handling, SSRF/path traversal, replay/conflict, quota/DoS, and
  backup/restore secret exclusion. Full activation or any expansion must
  update those surfaces and keep the owner/security-reviewer sign-off;
  no production readiness or WAN/scale qualification is claimed.

## State, configuration, and manifest sketch

The bounded selected path's implemented state layout and wire contract are in
[dataset-replication.md](../guides/dataset-replication.md) and
[state-ownership.md](../operations/state-ownership.md). The examples below
remain illustrative design sketches for full activation (`schemaVersion: 1`,
protocol `sandman-replication/1`); any expansion must update schemas/tests
atomically. Persisted records follow existing canonical JSON, atomic
temp+rename, strict decoding, version refusal, and persistence-classification
rules
([`persistence-classification.md`](persistence-classification.md),
[`migrations.md`](../operations/migrations.md)).

### Proposed state layout

```text
<state>/replication/
  installation.json            # authoritative: installationId, public keys/fingerprints, protocol/caps
  keys/<keyId>.key             # SECRET material (0600/0700), excluded from backup
  peers/<peerId>.json          # pinned installation id/key/fingerprints/rotation/revocation metadata
  links/<linkId>.json          # link config (secretRef only), repo mapping, policy, limits
  cursors/<linkId>.json        # durable per-link/per-repo cursor/sequence/digest state
  exports/<exportId>/manifest.json      # immutable signed manifest (source side) / received manifest (destination)
  pins/<pinId>.json            # source-side bounded GC pin leases
  revisions/<origin>/<repo>/<commitId>.json  # immutable replica revision records/anchors
  refs/<origin>/<repo>/<ref>.json           # immutable ref observations / current replica ref state
  evidence/<origin>/<kind>/<id>.json        # immutable replicated evidence envelopes
  tombstones/<origin>/<id>.json             # immutable signed tombstone records + apply state
  imports/<importId>.json      # immutable materialization provenance/audit sidecars
  journal/<opId>.json          # durable operation intents/results for crash reconciliation
  staging/                     # ignored temp/staging (or .tmp-replication/), not backed up
  indexes/                     # rebuildable indexes/status projections (if any), not authority
```

State ownership (the bounded selected path declares this root in
`internal/stateinventory` and `state-ownership.md`; full activation must add
any remaining fields/tests together):

| Root/path | Kind | Authority | Backup | Restore | Retention/GC | Notes |
| --- | --- | --- | --- | --- | --- | --- |
| `replication/` (public config, links, cursors, revisions, refs, evidence, tombstones, imports, journal) | directory | authoritative | included, except secrets/staging/indexes | extract; reconcile journal/cursors idempotently; re-supply secret refs | immutable audit/replica evidence never age-pruned by generic sweeps; explicit retention policy for replica payload/tombstone purge | Declared in `internal/stateinventory`, storage accounting, reset wipe, GC reference roots, backup reference-before-target capture, and metadata/migration family v1 for the bounded selected path |
| `replication/keys/` | directory | authoritative secret | excluded (`excluded_secret`) | never extracted; restore identity out of band for DR only | explicit delete/rotation; GC protected | 0600/0700; never logged/returned; identity clone forbidden |
| `replication/staging/` (or `.tmp-replication/`) | directory | rebuildable scratch | excluded | rebuild/resume or discard | bounded by quotas/age; cleaned on settle/startup | Ignored temp prefix, same filesystem as CAS |
| `replication/indexes/` | directory | rebuildable projection | excluded | rebuild from authoritative records | invalidated/rebuildable | Status/query caches only, never proof of absence |
| `repos/.objects/` | existing directory | authoritative content CAS | included with store_locked capture | extract with repos | GC reference set extended to replication records/pins | Shared blob dedupe; GC must treat verified replica/import/ref/evidence records as references |

### Installation and peer record

```json
{
  "schemaVersion": 1,
  "installationId": "inst-7f3c2a...",
  "protocols": ["sandman-replication/1"],
  "capabilities": ["manifest-v1", "resumable-blob-v1", "evidence-v1"],
  "keys": [
    {"keyId": "k-2026-12", "alg": "ed25519", "publicKey": "base64...",
     "fingerprint": "sha256:...", "status": "active", "notAfter": null}
  ],
  "limits": {"maxManifestBytes": 8388608, "maxBlobBytes": 1099511627776}
}
```

Peer trust record on the destination (out-of-band enrolled):

```json
{
  "schemaVersion": 1,
  "peerId": "peer-inst-7f3c2a",
  "installationId": "inst-7f3c2a...",
  "endpoint": "https://origin.example.invalid",
  "pinnedKeys": [
    {"keyId": "k-2026-12", "fingerprint": "sha256:...", "publicKey": "base64...",
     "validFrom": "2026-12-21T00:00:00Z", "revoked": false}
  ],
  "tls": {"mode": "system-ca", "caRef": null, "pinnedCertSha256": null},
  "tokenSecretRef": "replication-token-origin-a",
  "revocation": {"revokedKeyIds": [], "revokedAt": null}
}
```

### Link configuration

```json
{
  "schemaVersion": 1,
  "id": "link-origin-a-orders",
  "direction": "pull",
  "peerInstallationId": "inst-7f3c2a...",
  "repos": [
    {
      "sourceRepo": "orders",
      "replica": "orders",
      "refs": ["master"],
      "evidence": ["contracts", "evaluations", "assessments", "quality", "promotions"],
      "followBranch": false
    }
  ],
  "schedule": {"mode": "interval", "interval": "5m", "jitter": "10s"},
  "policy": {
    "onIdentityConflict": "reject",
    "onDivergence": "stop",
    "onTombstone": "retain",
    "allowSourceRewind": false,
    "acceptSourceAssessments": false
  },
  "limits": {
    "maxBytesPerSync": 10737418240,
    "maxObjectsPerSync": 100000,
    "maxObjectBytes": 1073741824,
    "maxConcurrentTransfers": 2,
    "maxStoredReplicaBytes": 107374182400,
    "timeout": "30m"
  },
  "retry": {"maxAttempts": 6, "initialBackoff": "2s", "maxBackoff": "10m"},
  "enabled": false
}
```

### Signed export manifest sketch

```json
{
  "schemaVersion": 1,
  "protocol": "sandman-replication/1",
  "exportId": "exp-inst-7f3c2a-000042",
  "installationId": "inst-7f3c2a...",
  "sequence": 42,
  "createdAt": "2026-12-21T12:00:00Z",
  "pinExpiresAt": "2026-12-21T13:00:00Z",
  "repos": [
    {
      "repo": "orders",
      "refs": [
        {"name": "master", "head": "a1b2c3d4e5f60718",
         "observationId": "obs-...", "sequence": 42}
      ],
      "commits": [
        {
          "commit": "a1b2c3d4e5f60718",
          "recordDigest": "sha256:...",
          "viewDigest": "sha256:...",
          "parent": "0011223344556677",
          "provenance": ["0011223344556677"],
          "finished": true,
          "files": [{"path": "dataset/part-000.csv", "sha256": "...", "size": 12345}],
          "createdAt": "2026-12-21T11:00:00Z"
        }
      ],
      "evidence": [
        {"kind": "assessment", "id": "ra-...", "digest": "sha256:...", "schemaVersion": 1},
        {"kind": "contract", "id": "orders@2", "digest": "sha256:...", "schemaVersion": 1},
        {"kind": "promotion", "id": "promo-...", "digest": "sha256:...", "schemaVersion": 1}
      ],
      "blobs": [{"sha256": "...", "size": 12345}],
      "tombstones": []
    }
  ],
  "gaps": [],
  "limits": {"bytes": 12345, "objects": 1, "commits": 1, "evidence": 3},
  "signature": {"alg": "ed25519", "keyId": "k-2026-12", "sig": "base64..."}
}
```

`schemaVersion`, protocol, sequence/signature, digest anchors, allowed
evidence, bounds, ref observations, and pin expiry are all covered by the
canonical signature. Manifests are immutable once issued; a later sync
creates a new exportId/sequence rather than editing one.

### Cursor, journal, ref observation, tombstone, and import sketches

```json
{
  "schemaVersion": 1,
  "linkId": "link-origin-a-orders",
  "peerInstallationId": "inst-7f3c2a...",
  "repos": {
    "orders": {
      "lastSequence": 41,
      "lastManifestDigest": "sha256:...",
      "lastSuccessfulAt": "2026-12-21T11:55:00Z",
      "lastVerifiedBlobCount": 120,
      "lastError": null
    }
  }
}
```

```json
{
  "schemaVersion": 1,
  "opId": "repl-<32-hex>",
  "kind": "apply",
  "linkId": "link-origin-a-orders",
  "exportId": "exp-inst-7f3c2a-000042",
  "manifestDigest": "sha256:...",
  "expectedCursor": {"lastSequence": 41},
  "state": "verified",
  "verifiedBlobs": 1,
  "missingEvidence": [],
  "createdAt": "2026-12-21T12:00:05Z"
}
```

```json
{
  "schemaVersion": 1,
  "originInstallationId": "inst-7f3c2a...",
  "repo": "orders",
  "ref": "master",
  "sequence": 42,
  "head": "a1b2c3d4e5f60718",
  "priorHead": "0011223344556677",
  "observationId": "obs-...",
  "sourceRef": "master",
  "evidenceRefs": ["promo-..."],
  "signedBy": {"keyId": "k-2026-12", "sig": "base64..."}
}
```

```json
{
  "schemaVersion": 1,
  "tombstoneId": "tomb-...",
  "originInstallationId": "inst-7f3c2a...",
  "repo": "orders",
  "target": {"kind": "ref", "name": "master"},
  "reason": "repository-retired",
  "requestedAt": "2026-12-21T12:10:00Z",
  "sequence": 43,
  "signature": {"alg": "ed25519", "keyId": "k-2026-12", "sig": "base64..."}
}
```

```json
{
  "schemaVersion": 1,
  "importId": "imp-<32-hex>",
  "localCommit": "9fe8d7c6b5a49382",
  "localRepo": "orders-local",
  "localBranch": "master",
  "source": {
    "originInstallationId": "inst-7f3c2a...",
    "repo": "orders",
    "commit": "a1b2c3d4e5f60718",
    "recordDigest": "sha256:...",
    "viewDigest": "sha256:..."
  },
  "evidenceState": {"complete": true, "gaps": [], "acceptSourceAssessments": false},
  "validation": {"policy": "require", "outcome": "pending-local-evaluation"},
  "createdAt": "2026-12-21T12:15:00Z"
}
```

### API/CLI surface (bounded implementation)

Source: descriptor/export/manifest/blob/evidence/pin endpoints above.
Destination local: peer enrollment/pin/revocation; link create/inspect/list/
enable/disable/sync-now; cursor/status; replica refs/revisions inspection;
divergence/tombstone handling; explicit replica reset; explicit materialization
with idempotency key. The bounded selected paths are implemented under
`/api/v1/replication/` and `sandman replication ...` and documented with
exact routes/commands/JSON schemas in
[dataset-replication.md](../guides/dataset-replication.md);
operations remain subject to the partial RBAC route inventory and are audited
and redacted.

## Evidence citations

| Design decision | Repository evidence |
| --- | --- |
| Single-control-plane authority, deferral of replication, prerequisites and owners | [`expansion-priorities.md`](expansion-priorities.md#5-deferred-cross-installation-dataset-replication), [`expansion-priorities.md`](expansion-priorities.md#explicit-deferrals-and-non-claims) |
| Same-repo promotion CAS, cross-repo refusal, idempotency, audit manifest, rollback, delivery ledger | [`promotion.md`](../guides/promotion.md), [ADR 0004](../adr/0004-dataset-promotion.md) |
| Immutable commits, 16-hex commit ids, ordered ops/tombstones, provenance, resolved views, content-addressed blobs | `internal/store/store.go` (`CommitRec`, `fileOp`, `ViewEntry`), [`dataset-analysis-contracts.md`](../reference/dataset-analysis-contracts.md), [`adr/0010-reverse-provenance-index.md`](../adr/0010-reverse-provenance-index.md) |
| Workspace ownership and partial identity/RBAC boundary | [`workspace-model.md`](../concepts/workspace-model.md#identity-rbac-and-multi-tenancy-boundary), [feature-boundaries.md](feature-boundaries.md#identity-and-access), [ADR 0013](../adr/0013-workspace-environments.md) |
| Event bus local-only, no federation/global ordering, post-commit observation, at-least-once webhooks | [`events.md`](../reference/events.md), [ADR 0012](../adr/0012-event-bus.md#9-explicit-non-goals-and-test-matrix) |
| Broker not distributed | [`broker-adapter.md`](broker-adapter.md) |
| Single-installation backup, secret exclusion, snapshot/reference-before-target semantics, secret/privacy policy | [`backup.md`](../operations/backup.md), [`state-ownership.md`](../operations/state-ownership.md), [`qualification-evidence.md`](../contributing/qualification-evidence.md) (E19) |
| Immutable contracts/hashes, quality integration, derived evaluation records, bounds | [`dataset-contracts.md`](../guides/dataset-contracts.md), [ADR 0011](../adr/0011-dataset-contracts.md) |
| Immutable assessments, evidence anchors, fail-closed eligibility, state/migration rules | [`revision-assessment.md`](../guides/revision-assessment.md), [ADR 0009](../adr/0009-revision-assessment.md) |
| Connector immutable revision protocol, checkpoint-after-commit, retries/bounds/secret refs | [ADR 0008](../adr/0008-source-connectors.md), [`cloud-connector-abstraction.md`](../connectors/cloud-connector-abstraction.md) |
| Object-store driver port as transport only; no shared-storage coordination | [`cloud-object-storage-connectors.md`](../connectors/cloud-object-storage-connectors.md), [ADR 0014](../adr/0014-transfer-and-locality-decision.md) |
| Streaming bounded-memory transfer, digest verification, resumable sessions, crash reconciliation, unrun WAN/50 GiB claims | [`streaming-transfer.md`](../contributing/streaming-transfer.md) |
| Quotas/admission, disk pressure, alerts/owners | [`quotas.md`](../operations/quotas.md), [`disk-pressure.md`](../operations/disk-pressure.md), [`runbook-alerts.md`](../operations/runbook-alerts.md) |
| State ownership/GC/backup/migrations/compatibility rules | [`state-ownership.md`](../operations/state-ownership.md), [`migrations.md`](../operations/migrations.md), [`compatibility.md`](../reference/compatibility.md), [`persistence-classification.md`](persistence-classification.md) |
| Trusted-LAN threat model, multi-cluster trigger, no mTLS/per-principal identity currently, public/private boundary | [`security/sandman-threat-model.md`](../concepts/sandman-threat-model.md), [`security/public-private-boundary.md`](../contributing/public-private-boundary.md) |
| Deep consistency, backup, and index evidence and qualification limits | [`adr/0007-deep-consistency-check.md`](../adr/0007-deep-consistency-check.md), [`backup.md`](../operations/backup.md#property-fault-injection-and-restore-qualification-gate), [`adr/0010-reverse-provenance-index.md`](../adr/0010-reverse-provenance-index.md), [`qualification-matrix.md`](../contributing/qualification-matrix.md) |

## Risks and mitigations

- **Split-brain/divergent local use.** Single-writer origin, replica namespace,
  exclusive mapping, CAS expected head, no force/merge, and explicit local
  materialization reduce risk. Residual: operators can still materialize
  conflicting local content; local CAS/policy/audit applies.
- **Key/token compromise.** Pinned keys, out-of-band enrollment, rotation
  signed by old key, revocation, scoped read-only tokens, and secret
  exclusions limit blast radius. Residual: already-copied data cannot be
  recalled; token theft grants read of allowed repos until revoked; no
  forward-secrecy guarantee after compromise.
- **Provenance ambiguity/ID collision.** Origin-qualified identity and
  sidecar import provenance prevent bare 16-hex collisions. Residual: future
  query/CLI UX must stay explicit about replica vs local refs; existing
  analysis commands only understand local refs until extended.
- **Untrusted source evidence treated as local truth.** Fail-closed evidence
  states, origin-bound assessments, default `acceptSourceAssessments: false`,
  local validation/re-evaluation, and no auto-promotion prevent silent
  trust. Residual: an operator policy that opts into trusting a source is a
  deliberate risk decision and must be audited.
- **Unbounded storage/pin/backup growth.** Per-link quotas, disk pressure,
  bounded pins/TTL, explicit replica retention, and GC reference integration.
  Residual: full replica blobs can substantially grow local state and backup
  size; operators must size limits/retention and decide whether replica
  content is backup-included or excludes by policy.
- **GC race loses source blobs mid-transfer.** Source pins delay GC during
  export; destination re-manifests/restarts on pin expiry; verified bytes
  survive. Residual: repeated expiry/pin pressure can cause retries; operator
  tuning/implementation tests required.
- **Retention/tombstone/legal deletion mismatch.** Tombstones are cooperative;
  default retain protects local references; purge needs explicit policy/grace
  and operator action. Residual: no guarantee of remote erasure.
- **Operational complexity and unproven scale.** New peer/key/token/link/
  divergence/quota surfaces and WAN/offline transfer paths are untested; no
  multi-host/WAN benchmark exists yet. Mitigation: activation gate,
  design-first review, bounded qualification with fault/outage tests before
  any production claim.
- **Overclaiming backup as replication.** Explicitly separated in the expansion ranking, backup
  docs, and this ADR; backup/restore tests remain single-installation.
- **Documentation/implementation drift.** The bounded selected path landed
  with state ownership, migrations, threat-model updates, API/JSON contracts,
  and tests (see the operator guide); remaining examples are design sketches
  for full activation, and any expansion must update those surfaces together
  rather than silently changing existing contracts.

## Open questions and deferred decisions

1. **Destination usage model.** Should a read-only replica namespace be
   queryable by existing dataset read APIs directly, or only after explicit
   materialization into a local repo? This ADR chooses explicit
   materialization for local job/promotion use, but a read-only remote view
   API could be a separate additive feature.
2. **Trusting source assessments/contracts.** What exact policy/validation
   kind, if any, lets a destination accept source quality/assessment evidence
   for local promotion? Default is fail-closed plus local re-evaluation.
3. **Multi-hop replication.** Can B re-export A's revisions to C with a
   signed chain, or must C sync directly from A? v1 assumes direct origin
   authority and no delegation.
4. **Transport hardening.** Bearer tokens + signed manifests over verified
   TLS is the baseline. Should request signing be mandatory, should mTLS be
   supported, and what external KMS/HSM integration is required for signing
   keys?
5. **Object-store relay/offline bundles.** Exact bundle encryption,
   compression, chunk layout, resumability, and whether object-store transport
   is in initial scope or deferred until an air-gapped requirement is real.
6. **Tombstone/retention expectations.** Required grace periods, per-class
   purge policies, legal holds, and whether replica evidence/blobs are
   included in backups by default or excluded to bound backup size.
7. **Quota integration.** Whether replication gets its own durable quota
   config/scopes or reuses additive workspace/environment limits; interaction
   with fleet-level storage accounting and disk-pressure thresholds.
8. **Mirror ref downstream behavior.** Whether a replica ref move can ever
   trigger local downstream jobs (currently default off; local
   materialization/publication is the only trigger path).
9. **Deleted/quarantine propagation semantics.** How source quarantine,
   abandon, rollback, and repository retirement map to destination
   availability/ref mirroring beyond the tombstone/evidence defaults here.
10. **Key rotation and backup identity.** Exact dual-key overlap window,
    revocation propagation timing, and disaster-recovery procedure for
    restoring an installation identity without cloning it to a second live
    host.
11. **Observability/alert contract.** Concrete replication lag/failure alert
    codes, thresholds, owners, and metrics names under the existing alert/
    metrics conventions.
12. **Performance/qualification.** Real multi-host/WAN throughput, large-file
    and many-small-file replication, interrupted transfer, pin-expiry, and
    split-brain/outage drills are unrun and must be defined before
    implementation is qualified.

## Acceptance/test matrix sketch

The bounded selected path has deterministic in-process/fault tests documented
in the operator guide; full activation and any future extension must provide
bounded deterministic tests with explicit unrun full-scale claims for at
least:

- identity/address parsing, origin-qualified provenance resolution, canonical
  record/view/manifest digests, cross-installation id collision handling;
- enrollment/fingerprint mismatch/unknown key/rotation/revocation/signature
  tamper, token scope/expiry/revocation/redaction, HTTPS/SSRF/redirect/origin
  validation;
- manifest strictness/bounds/path safety, missing/unsupported evidence gaps,
  identity conflicts, sequence ordering/duplicate sequence/cursor conflict;
- streaming digest/size verification, chunk resume/offset mismatch/truncation/
  failure cleanup, over-limit/disk-pressure backpressure, partial visibility
  prevention, source pin lease/expiry/GC protection;
- crash windows around object promotion, replica record write, cursor commit,
  source pin/export persistence, and lost response/idempotent replay;
- ref observation CAS/divergence/no-force, source rollback policy, concurrent
  local branch move, two-source mapping conflict, explicit tombstone
  retain/purge/legal hold, GC independent deletion semantics;
- explicit materialization into local repo/branch with local validation/
  promotion policy, local audit/provenance sidecar, idempotency, and
  exactly-once local downstream delivery;
- backup/restore including replication public state/cursors, secret/key
  exclusion, reference-before-target blob consistency, migration newer-state
  refusal, and restored sync resumption;
- redaction sentinels for tokens/keys/secrets/host paths/logs/env across
  manifests/state/events/errors/backups; event-bus non-dependency and
  redacted observation.
- explicit verification that local jobs, promotion, publication, and event
  delivery are unaffected by source/destination replication failures or
  outages.

## Activation gate and next actions

The bounded selected one-way pull path is implemented and
non-production-qualified ([dataset-replication.md](../guides/dataset-replication.md),
[ADR 0024](../adr/0024-cross-installation-dataset-replication.md)); it  does
 not activate the full design or change the expansion ranking. Full cross-installation
 replication activation remains deferred until:
 
 1. the expansion activation trigger is met (a real multi-installation/multi-cluster
   deployment after complete identity/RBAC (bounded opt-in `rbac` exists with
   partial route coverage) and an authenticated transport/trust model exist),
   and
 2. the threat-model and expansion prerequisites are accepted by `release owner`,
   architecture owner, `data owner`, and security reviewer, including
   per-installation identity/authorization, complete scoped principal
   enforcement, owner/conflict/idempotency/precedence contracts, durable
   cursor/tombstone/GC semantics, transport encryption/peer authentication,
   outage/split-brain tests, state inventory/migrations/backups, and
   cross-installation provenance.

Remaining next actions are design/security review and qualification: resolve
the open questions, extend per-principal authorization and live WAN/outage
evidence, and keep the selected path explicitly non-production-qualified.
Operators continue using same-repository promotion/rollback and
single-installation backup/restore as the supported baseline path.
