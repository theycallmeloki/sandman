# ADR 0024: Cross-installation dataset replication as pull-only immutable revisions

- Status: Accepted (bounded one-way pull path implemented; full
  activation remains gated on the trust, transport, and qualification limits
  in the operator contract)
- Date: 2026-12-22
- Scope: Cross-installation dataset replication identity, trust, transport,
  verification, conflict handling, materialization, and state ownership.
- Related: [`0004-dataset-promotion.md`](0004-dataset-promotion.md)
  (same-repository promotion authority), [`0008-source-connectors.md`](0008-source-connectors.md)
  (connector bounds, checkpoints, retries, and leases),
  [`0009-revision-assessment.md`](0009-revision-assessment.md) (local
  production eligibility), [`0010-reverse-provenance-index.md`](0010-reverse-provenance-index.md)
  (provenance projection), [`0012-event-bus.md`](0012-event-bus.md)
  (observation events), [dataset replication](../guides/dataset-replication.md),
  [promotion](../guides/promotion.md), [revision assessment](../guides/revision-assessment.md),
  [backup](../operations/backup.md), [state ownership](../operations/state-ownership.md),
  [events](../reference/events.md), [threat model](../concepts/sandman-threat-model.md).

## Context

Sandman has one authoritative control plane per repository. Promotion moves a
destination branch pointer to an existing finished commit by same-repository
compare-and-swap; there is no cross-repository promotion, global ordering, or
multi-writer merge. Dataset movement between installations needs immutable
revisions, verifiable identity, and a trust model that does not assume a
shared network, shared credentials, or mutual trust.

The chosen replication model extends the single-authority invariant rather
than replacing it: origins remain authoritative, destinations hold read-only
replicas, and anything that becomes a local revision is an explicit local
materialization subject to local policy.

## Decision

### 1. One authoritative origin, pull-only transport

- Each replicated repository has exactly one authoritative origin
  installation. Replicas are read-only mirrors of immutable commits, blobs,
  and selected evidence.
- Replication is one-way and destination-initiated. The destination sends
  outbound HTTPS requests to the source; the source never exposes an inbound
  replication listener to the destination and never needs credentials to
  mutate the destination.
- The destination never mutates source repositories, refs, commits, jobs, or
  promotions.
- There is no active-active or bidirectional replication, automatic merge,
  CRDT, rebasing, global ordering, or cross-installation promotion.

### 2. Origin-qualified immutable identity

- Each installation has a stable installation id and an Ed25519 signing key
  under `<state>/replication/`; private keys are `0600` in a `0700` directory,
  excluded from backups and never returned by responses.
- Replicated revisions are addressed by
  `(originInstallationId, repo, commitId)` together with the canonical record
  digest and resolved view digest (`replica-view-v1`), never by a bare local
  commit id.
- Revisions, blobs, resolved views, allowlisted evidence, and signed tombstones
  are immutable. Live control-plane state—secrets, private keys, tokens, jobs,
  logs, workers, fleet registry, quotas, notifications, backup archives, event
  logs/cursors, and scheduled backup state—is not replicated.

### 3. Trust is pinned out of band; grants are scoped read-only

- Peers are enrolled by pinning installation id, key id, public key, and
  SHA-256 fingerprint out of band. Enrollment rejects a fingerprint mismatch
  or differing re-enrollment; there is no trust-on-first-use. Revocation fails
  future syncs closed.
- Source access uses scoped read-only grants referencing a local secret and
  storing only the token's SHA-256 hash. Grants are scoped to repositories,
  refs, optional evidence classes, optional peer installation, and optional
  expiry; metadata never returns the token or its hash.
- The destination resolves its token from a local secret at attempt time and
  sends it only to the pinned source origin. Transport refuses non-HTTPS
  targets except explicit loopback test endpoints, rejects userinfo,
  non-origin paths, metadata/link-local addresses, and redirects, and supports
  pinned-certificate leaf verification or system CAs.
- Export manifests are canonical signed JSON binding protocol/schema,
  installation id, key id, export id, monotonic per-repository source
  sequence, repository/ref/commit/evidence/tombstone/blob anchors, limits, and
  expiry. Signature verification proves origin integrity, not data safety or
  evaluator correctness.

### 4. Bounded verified transfer and durable cursors

- Every export allocates a monotonic source sequence and a bounded GC pin with
  expiry, snapshots immutable finished commits/blobs/ref observations/
  allowlisted evidence/signed tombstones, and signs the manifest.
- The destination sends its durable known-commit map; the source omits
  commits already signed for that destination namespace. Missing blobs and
  evidence stream into bounded staging with incremental SHA-256 and exact-size
  verification, promote atomically into the content-addressed store, and resume
  from the staged byte offset. Mismatches discard staging and fail closed.
  Verified local CAS blobs are reused without copying.
- The destination verifies record digests, parent/provenance closure within
  the origin namespace, resolved view digests, blob existence/digests, and
  tombstone signatures before advancing its durable cursor. A failed or
  partial transfer is invisible to readers.
- Durable operation journals reconcile interrupted apply and materialization
  operations idempotently on startup and before syncs. Local and destination GC
  reference sets include replicated revisions and active pins.
- Limits on manifests, objects, bytes, commits, evidence, replica storage, and
  source-side work fail explicitly rather than silently truncating.

### 5. Tombstones and conflicts are explicit; no automatic purge or merge

- Identity digest conflicts, sequence/cursor conflicts, ref divergence, source
  rewinds, mapping conflicts, idempotency conflicts, evidence gaps, and
  tombstones are explicit stable codes and durable state.
- Two links cannot map the same origin repository or destination replica name.
- Tombstones default to `retain`; `mark-unavailable` and `purge-after-grace`
  are recorded policy states, but the selected path never purges immutable
  content automatically.
- Replication emissions to the event bus are observation only and never a
  transport or correctness dependency.

### 6. Materialization is an explicit local action

- Materialization verifies that a replica revision is `verified` and complete,
  then creates a new local commit through the normal local store with a new
  local commit id and empty local provenance, plus an immutable
  `imports/<importId>.json` sidecar carrying the origin-qualified identity and
  digests, evidence state, and local validation outcome.
- The sidecar marks the materialized revision `pending-local-evaluation` and
  `productionEligible: false`. Local validation policy, revision assessment,
  promotion, and downstream delivery apply locally; materialization never
  claims source assessment is local production eligibility and never triggers
  local downstream work automatically from a replicated ref observation.

### 7. Replication state is a declared lifecycle root

All replication state lives under `<state>/replication/`. Backups include
public state, links, cursors, manifests, revisions, refs, evidence, tombstones,
imports, and journals, and exclude private signing keys, grants, and transfer
staging. Replication metadata is a schema-versioned family; newer unknown
versions are refused. Restoring a backup requires re-establishing private keys
and token secrets out of band.

## Consequences

- Cross-installation movement preserves the single-writer authority and
  same-repository promotion contract; a destination can never silently
  overwrite or merge a local branch.
- Trust is explicit and revocable: an operator must exchange and pin
  installation identity out of band and provision scoped source grants.
- Partial, interrupted, or tampered transfers are invisible and resumable;
  correctness is enforced by verified staging and cursor commit order.
- A replicated revision is not automatically locally trusted or
  production-eligible; materialization is an explicit new local commit with
  local policy still required.
- Multi-writer replication, merge, automatic deletion, multi-hop trust
  delegation, request signing/mTLS peer auth, offline bundle transport, and
  production WAN qualification remain outside the selected path.

## Alternatives considered

- **Active-active or bidirectional replication with automatic merge.** Rejected
  because it breaks single-authority branch CAS and requires global ordering,
  conflict resolution, and cross-installation promotion that the product does
  not provide.
- **Trust-on-first-use peer enrollment.** Rejected because an on-path or
  misconfigured source could become trusted without operator verification.
- **Replicate bare local commit ids or mutable control-plane state.** Rejected
  because commit ids are installation-local and live state (jobs, logs,
  secrets, quotas, cursors) is not meaningful or safe to copy.
- **Auto-materialize or auto-promote replicated revisions.** Rejected because
  source evidence and evaluator policy are not local eligibility; local
  validation and promotion must decide.
- **Automatically purge content on source tombstone.** Rejected because
  immutable replica evidence and local promotion history may still depend on
  it; tombstones default to retain.

## Related contracts

- [Dataset replication](../guides/dataset-replication.md): implemented bounded path,
  wire/CLI/API contract, state layout, trust model, sync, and non-goals.
- [State ownership](../operations/state-ownership.md) and [backup](../operations/backup.md):
  replication state roots, backup inclusions/exclusions, and restore.
- [Promotion](../guides/promotion.md) and [ADR 0004](0004-dataset-promotion.md):
  same-repository promotion CAS and audit.
- [Revision assessment](../guides/revision-assessment.md) and
  [ADR 0009](0009-revision-assessment.md): local production eligibility.
- [Events](../reference/events.md) and [ADR 0012](0012-event-bus.md): observation-only
  replication events.
- [Threat model](../concepts/sandman-threat-model.md): peer trust and residual
  risks.
