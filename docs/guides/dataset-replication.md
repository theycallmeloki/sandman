# Cross-installation dataset replication (bounded selected path)

Status: Preview — implemented bounded selected one-way pull path for
cross-installation dataset replication; non-production-qualified, with the full
trust/transport/WAN scope remaining in the linked design.

This document describes the implemented, bounded selected path for
cross-installation dataset replication. The architecture contract and full
non-goals live in
[`dataset-replication-and-trust.md`](../architecture/dataset-replication-and-trust.md);
this file is the operator and wire contract for what is implemented now.

Related: [`state-ownership.md`](../operations/state-ownership.md),
[`revision-assessment.md`](revision-assessment.md),
[`promotion.md`](promotion.md), [`backup.md`](../operations/backup.md),
[`events.md`](../reference/events.md), [`feature-boundaries.md`](../architecture/feature-boundaries.md),
[`security/public-private-boundary.md`](../contributing/public-private-boundary.md).

## What is implemented

- **One-way, destination-initiated pull** of immutable origin-qualified
  dataset revisions. The destination calls the source; the source never
  exposes an inbound replication listener to the destination and never mutates
  repositories, refs, commits, jobs, or promotions on the destination.
- **Per-installation identity and Ed25519 signing key** under
  `<state>/replication/`. The public installation descriptor is signed with
  the active key; private key files are `0600` in a `0700` `keys/` directory
  and are excluded from backups and operator responses.
- **Out-of-band pinned peer trust.** A destination peer record pins a source
  `installationId`, key id, public key, and SHA-256 fingerprint. Enrollment
  rejects fingerprint mismatch and differing re-enrollment; there is no
  trust-on-first-use. Revocation fails future syncs closed.
- **Scoped read-only source grants.** A source grant references a local secret
  name; only the SHA-256 hash of the token value is stored, scoped to
  repositories, refs, optional evidence classes, optional peer installation,
  and optional expiry. Grant metadata never returns the token or its hash.
- **Signed immutable export manifests.** Every export allocates a durable
  monotonic per-repository source sequence, creates a bounded GC pin with
  expiry, snapshots immutable finished commits/blobs/ref observations/
  allowlisted evidence/signed tombstones, and signs canonical JSON with the
  source key.
- **Incremental transfer and resume.** The destination sends its durable
  known-commit map; the source omits commits it already signed for that
  destination's origin namespace. Missing blobs/evidence are streamed into
  bounded staging, verified with incremental SHA-256 and exact size, and
  atomically promoted into the content-addressed store. Partial transfers
  resume from the staged byte offset; mismatches discard staging and fail
  closed. Verified local CAS blobs are reused without copying.
- **Origin-qualified revision verification.** Replicated revisions are stored
  as `(originInstallationId, repo, commitId)` with canonical record digest and
  `replica-view-v1` resolved view digest. The destination verifies record
  digests, parent/provenance closure within the origin namespace, resolved
  view digests, blob existence/digests, and tombstone signatures before
  advancing its durable cursor.
- **Provenance preservation sidecars and explicit local materialization.**
  Materialization is an explicit operator action that verifies a replica
  revision is `verified` and complete, creates a new local 16-hex commit
  through the normal local store (with local provenance empty), and writes an
  immutable `imports/<importId>.json` sidecar carrying the origin-qualified
  identity/digests, evidence state, and local validation outcome
  (`pending-local-evaluation`, `productionEligible: false`). Local validation
  policy and downstream delivery remain local; materialization never claims
  source assessment is local production eligibility.
- **Conflict, divergence, rewind, and tombstone reporting.** Identity digest
  conflicts, sequence/cursor conflicts, ref divergence, source rewinds,
  mapping conflicts, idempotency conflicts, evidence gaps, and tombstones are
  explicit stable codes and durable state. Tombstones default to `retain`;
  `mark-unavailable` and `purge-after-grace` are recorded as policy states but
  the selected path never purges immutable content automatically.
- **Bounded quotas/limits and recovery.** Per-link manifest/object/byte/commit/
  evidence/replica-storage bounds and source-side bounds fail explicitly.
  Durable operation journals reconcile interrupted apply/materialization
  operations idempotently on daemon startup and before syncs. Local-source and
  destination GC reference sets include replicated revisions and active pins.
- **Local observation events.** `replication.sync.completed`,
  `replication.sync.failed`, `replication.diverged`, and
  `replication.materialized` are emitted after durable writes through the
  existing redacted event bus; events are observation only and never a
  transport or correctness dependency.
- **CLI and HTTP management surfaces** under `sandman replication ...` and
  `/api/v1/replication/...`, plus source peer read endpoints under
  `/api/v1/replication/v1/...`.

## Explicit non-goals and deferred scope

The design's non-goals remain in force. This selected path does **not**:

- implement active-active or multi-writer replication, bidirectional sync,
  automatic merge/CRDT/rebasing, global ordering, or cross-installation
  promotion;
- auto-trust source assessments/contracts or automatically trigger local
  downstream work from a replicated ref observation;
- replicate secrets, private keys, tokens, jobs, logs, workers, fleet
  registries, quotas, notifications, event logs/cursors, backup archives, or
  scheduled backup state;
- provide multi-hop trust delegation, key rotation overlap chains, request
  signing/mTLS peer authentication, an object-store offline bundle transport,
  or automatic source retention/erasure guarantees;
- change the existing single-control-plane identity/RBAC model. Source peer
  grants are additive replication state, not per-user principals; see
  [feature-boundaries.md](../architecture/feature-boundaries.md). No production-readiness or WAN-scale
  qualification is claimed.

TLS `pinned-cert` leaf verification and `system-ca`, loopback plaintext test
endpoints, secret-reference token resolution, redirect refusal, and SSRF
address checks are implemented for the HTTP pull transport; live external
network tests are intentionally not part of the deterministic suite.

## State ownership

All replication state lives under `<state>/replication/` and is declared in
[`state-ownership.md`](../operations/state-ownership.md):

```text
replication/
  installation.json          public installation id + signing public keys
  keys/<keyId>.key           SECRET private signing seed (0600/0700, excluded from backup)
  peers/<peerId>.json        out-of-band pinned source peer records
  grants/<grantId>.json      scoped source grants with token SHA-256 hash only (excluded from backup)
  links/<linkId>.json        destination pull link config/policy/limits
  cursors/<linkId>.json      durable per-link/per-repo cursors and last errors
  source.json                source sequence allocator and last exported ref heads
  exports/<exportId>/manifest.json  immutable signed manifests (source and destination copies)
  pins/<pinId>.json          source bounded GC pin leases
  revisions/<origin>/<repo>/<commitId>.json  immutable origin-qualified revisions
  refs/<origin>/<repo>/<ref>.json            replica ref observations/status
  evidence/<origin>/<kind>/<id>.{json,payload} immutable evidence envelope + bytes
  tombstones/<origin>/<tombstoneId>.json     signed tombstones + apply state
  imports/<importId>.json    materialization provenance sidecars
  journal/<opId>.json        durable apply/materialization reconciliation intents
  staging/<opId>/            bounded transfer staging (excluded, cleaned on settle/startup)
```

Backups include replication public state, links, cursors, manifests,
revisions, refs, evidence, tombstones, imports, and journals, and exclude
`keys/`, `grants/`, and `staging/`. Replication metadata is captured before
the store-locked `repos` capture, preserving reference-before-target blob
consistency. Private keys and token hashes must be re-established out of band
after restore. `replication` is registered as metadata family v1; newer
unknown schema versions are refused.

## Trust model and enrollment

1. On the source, generate/read the installation descriptor
   (`GET /api/v1/replication/installation`) and show its `installationId`,
   key id, public key, and fingerprint to the destination operator over an
   independent trusted channel.
2. On the destination, create a peer JSON record and enroll it with
   `sandman replication peer enroll -f peer.json` (or
   `POST /api/v1/replication/peers`). The endpoint must be HTTPS, or an
   explicit `http://127.0.0.1` / loopback test endpoint. Userinfo, non-HTTP(S),
   non-origin paths, metadata/link-local addresses, and redirects are refused.
3. On the source, store a local secret containing a `token` value (or a single
   value) and create a scoped grant with `tokenSecretRef` plus allowed
   `repos`, optional `refs`, optional evidence classes, optional
   `peerInstallationId`, and optional expiry. The secret value is never stored
   in the grant record or returned.
4. On the destination, store the same token value in a local secret named by
   the peer's `tokenSecretRef`. Tokens are resolved at attempt time and sent
   only in `Authorization: Bearer` to the pinned source origin.

Signatures verify canonical JSON with the signature field omitted. Manifests
bind protocol/schema, installation id, key id, export id/sequence,
repo/ref/commit/evidence/tombstone/blob anchors, limits, and expiry. Signature
verification proves origin integrity, not data safety or evaluator
correctness. Revoked peers fail sync before transfer; revoked/expired tokens
fail authorization.

## Link configuration and sync

A link maps one peer origin repository to exactly one destination replica
name and is exclusive: two links cannot map the same origin repository or
replica. Example JSON:

```json
{
  "schemaVersion": 1,
  "id": "link-origin-a-orders",
  "direction": "pull",
  "peerId": "peer-inst-...",
  "peerInstallationId": "inst-...",
  "repos": [
    {
      "sourceRepo": "orders",
      "replica": "orders",
      "refs": ["master"],
      "evidence": ["assessments"],
      "followBranch": true
    }
  ],
  "policy": {
    "onIdentityConflict": "reject",
    "onDivergence": "stop",
    "onTombstone": "retain",
    "allowSourceRewind": false,
    "acceptSourceAssessments": false
  },
  "limits": {
    "maxManifestBytes": 8388608,
    "maxBytesPerSync": 1073741824,
    "maxObjectsPerSync": 10000,
    "maxObjectBytes": 1073741824,
    "maxStoredReplicaBytes": 107374182400,
    "maxCommitsPerSync": 10000,
    "maxEvidencePerSync": 1000,
    "timeout": "30m"
  },
  "retry": {"maxAttempts": 6, "initialBackoff": "2s", "maxBackoff": "10m"},
  "enabled": true
}
```

`followBranch: false` records source ref observations without marking the
replica ref mirrored. `acceptSourceAssessments` defaults to `false` and never
turns into automatic local production eligibility.

Sync steps: advertise/verify signed descriptor -> request signed export
manifest with durable known commits -> verify signature, scope, bounds,
sequence/cursor ordering, strict schema, path safety -> plan missing objects,
reuse verified CAS blobs/evidence -> persist durable apply journal intent ->
stream/stage/verify missing blobs and evidence -> verify commit-record
digests, provenance closure, view digests, signatures/tombstone scope -> write
immutable revision/evidence/tombstone records -> apply ref observations with
no-force/rewind/divergence checks -> advance cursor -> mark journal completed.
Partial or failed transfers, unverified staging, uncommitted manifests, and
unverified tombstones are never visible as replica revisions/refs.

## Materialization

`replication link materialize <linkId> --source-repo orders --commit <id>
--target-repo orders-local --target-branch master --key <key>` (or the HTTP
endpoint) requires a `verified` complete revision, checks an optional expected
local target head, opens a new local commit on the target branch, publishes
the verified resolved view by reference, finishes with local governance, and
writes the `imports/<importId>.json` sidecar. Same idempotency key + same
request replays the stored sidecar; same key + different request is
`replication_idempotency_conflict`. Local branch CAS conflicts surface through
the existing stale-head/local conflict contract. The local commit's provenance
array is not stuffed with origin commit ids; the sidecar is the unambiguous
cross-installation anchor. Local promotion validation, quality gates, branch
protection, audit, and downstream delivery still apply locally.

## Conflicts, divergence, and tombstones

| Condition | Stable code / effect |
| --- | --- |
| Same `(origin, repo, commitId)` with different record/view digest | `replication_identity_conflict`; no overwrite |
| Manifest sequence equal to cursor with different signed digest | `replication_cursor_conflict` |
| Manifest sequence lower than cursor | ignored as stale (`status: "stale"`) |
| Manifest commit record/view digest mismatch | `replication_digest_mismatch` / `replication_manifest_invalid` |
| Missing provenance/ancestor commit | revision stored `incomplete` with explicit gap (`missing_provenance`/`missing_ancestor`); materialization refused |
| Blob/evidence size or digest mismatch | `replication_size_mismatch` / `replication_digest_mismatch`; staging discarded |
| Replica ref expected head/divergence mismatch | `replica_diverged`; ref marked `diverged`, no force/merge |
| New source head not descendant of observed head | `replication_source_rewind_disallowed` unless `allowSourceRewind` and CAS prior head matches |
| Two links map one origin repo/replica | `replication_mapping_conflict` at config time |
| Tombstone target already exists with different signed content | `replication_tombstone_conflict` |
| Quota/limit exceeded | `replication_quota_exceeded` / `bounds_exceeded` |
| Peer revoked / unknown key / bad signature | `replication_peer_revoked` / `replication_key_mismatch` / `replication_signature_invalid` |
| Pin expired mid-transfer | `replication_pin_expired`; staging discarded, journal expired, next sync re-manifests |

Explicit ref reset is available with CAS (`POST
/api/v1/replication/links/{id}/refs/reset`, `sandman replication link
reset-ref`) and refuses a mismatched expected head by marking the ref
diverged. Tombstones are signed source records scoped to repo and a ref/tag/
commit; they are never inferred from ref absence. `retain` is the default and
never deletes bytes. `mark-unavailable`/`purge-after-grace` are recorded policy
states only; explicit operator retention/legal-hold action is required before
any purge.

## Limits, backpressure, and recovery

- Source side: `MaxManifestBytes`, `MaxBlobBytes`, max commits, max objects,
  total bytes, max evidence, pin count/TTL, and grant repo/ref/evidence scope.
  Exceeding a source bound fails before any manifest/pin is issued (allocated
  sequence is not reused).
- Destination side: `maxManifestBytes`, `maxBytesPerSync`, `maxObjectsPerSync`,
  `maxObjectBytes`, `maxCommitsPerSync`, `maxEvidencePerSync`,
  `maxStoredReplicaBytes`, timeout, and bounded staging. Critical disk
  pressure pauses replication admission when wired to the daemon.
- Syncs are single-flight per link. No unbounded worker fan-out or partial
  multi-object revision visibility exists.
- Journals are written before mutation/fetch; startup `Reconcile` and each
  sync reconcile interrupted applies/materializations idempotently. Crash
  after blob promotion reuses the promoted CAS blob; crash after revision
  write reuses immutable records; crash after cursor commit completes the
  journal without refetch; crash before materialization sidecar finalizes the
  sidecar from the finished local commit and journal plan.
- Source pins exclude expired leases from GC references; destination replica
  revision records protect their blobs from destination GC. Staging is
  ignored scratch and cleaned on settle/startup. Local jobs, promotion,
  publication, and event delivery never depend on replication success.

## HTTP API and CLI

Source peer read-only endpoints (Bearer source grant token + optional
`X-Sandman-Installation-Id`; exempt from operator Basic Auth so peer tokens
work when daemon Basic Auth is enabled):

- `GET /api/v1/replication/v1/descriptor`
- `POST /api/v1/replication/v1/exports`
- `GET /api/v1/replication/v1/manifests/{exportId}`
- `GET /api/v1/replication/v1/blobs/{sha256}` (supports `Range`)
- `GET /api/v1/replication/v1/evidence/{kind}/{id}`
- `POST /api/v1/replication/v1/pins/{pinId}/renew`

Local management endpoints (normal operator auth boundary):

- `GET /api/v1/replication/installation`, `GET /api/v1/replication/status`
- `POST|GET /api/v1/replication/peers`,
  `GET /api/v1/replication/peers/{id}`,
  `POST /api/v1/replication/peers/{id}/revoke`
- `POST|GET /api/v1/replication/grants`,
  `DELETE /api/v1/replication/grants/{id}`
- `POST|GET /api/v1/replication/links`,
  `GET /api/v1/replication/links/{id}`,
  `POST /api/v1/replication/links/{id}/enable|disable|sync|refs/reset|materialize`,
  `GET /api/v1/replication/links/{id}/status`
- `GET /api/v1/replication/revisions/{origin}/{repo}`,
  `GET /api/v1/replication/revisions/{origin}/{repo}/{commitId}`,
  `GET /api/v1/replication/imports/{importId}`
- `POST|GET /api/v1/replication/tombstones`

CLI:

```sh
sandman replication status [--json]
sandman replication peer enroll -f peer.json
sandman replication peer list|inspect <id>|revoke <id>
sandman replication grant create -f grant.json
sandman replication grant list|delete <id>
sandman replication link create -f link.json
sandman replication link list|inspect <id>|enable <id>|disable <id>
sandman replication link sync <id>
sandman replication link status <id>
sandman replication link reset-ref <id> --source-repo orders --ref master --expected-head <id> --head <id>
sandman replication link materialize <id> --source-repo orders --commit <id> \
  --target-repo local --target-branch master --key <idempotency-key>
sandman replication revision get replica:<origin>/<repo>@<commitId>
sandman replication revision list <origin> <repo>
sandman replication import get <importId>
sandman replication tombstone create --repo orders --target-kind ref --target-name master --reason retired
sandman replication tombstone list
```

All list/get commands support `--json` with the stable schemaVersion 1 wire
documents. CLI/SDK remote refs must use the explicit
`replica:<origin>/<repo>@<commitId>` grammar; bare `<repo>@<rev>` never
silently resolves to a replica.

## Verification and tests

Deterministic in-process tests (no live network) cover:

- incremental replication and idempotent manifest replay;
- identity/sequence/digest/signature conflicts and pinned trust/revocation;
- provenance gap handling, provenance integrity, and sidecar preservation;
- partial transfer resume offsets, crash windows around object promotion,
  revision write, cursor commit, and materialization sidecar finalization;
- quota/limit bounds, mapping conflicts, tombstone reporting, divergence,
  source rewind, source pin expiry/re-manifest, and grant scope;
- HTTP API end-to-end source/destination flow, Range blob reads, strict
  request decoding, auth boundary, redacted events, and CLI JSON/human verbs.

Operators should still qualify their own deployment for multi-host/WAN
throughput, key custody/rotation process, TLS pinning, retention/legal hold,
backup/restore drill, and outage/split-brain drills before production use.
