# Cloud object storage connector abstraction

Status: Design — design note for the shared cloud object-storage connector
abstraction; native GCS (`source.type: gcs`) and Azure Blob
(`source.type: azure_blob`) bindings on the shared object-store adapter are
implemented — see
[cloud-object-storage-connectors.md](cloud-object-storage-connectors.md) for
operator configuration, compatibility, limits, failures, and migration
notes.

- Date: 2026-12-19
- Bead: `sandman-e1z` (M12 cloud connectors extension design); implementation
  bead `sandman-hca`
- Parent: `sandman-v99` (M12 adoption and integration)
- Related:
  [`adr/0008-source-connectors.md`](../adr/0008-source-connectors.md) (connector
  framework, durable checkpoints, immutable revision protocol, extension
  points),
  [`adr/0007-deep-consistency-check.md`](../adr/0007-deep-consistency-check.md)
  (evidence graph and retained state),
  [`adr/0009-revision-assessment.md`](../adr/0009-revision-assessment.md)
  (job assessments; connector commits remain ordinary unassessed commits),
  [`security/sandman-threat-model.md`](../concepts/sandman-threat-model.md),
  [`json-contracts.md`](../reference/json-contracts.md),
  [`migrations.md`](../operations/migrations.md), and
  [`state-ownership.md`](../operations/state-ownership.md).

Part of the [source connector documentation](README.md).

## Context

ADR 0008 defines the source connector framework: a daemon-owned, versioned
connector declaration synchronizes an external source into immutable Sandman
commits through a shared control-plane core (leases, run journal, bounded
planning/staging, deterministic diff/delete handling, checkpoint/commit
ordering, branch CAS, publication delivery, status/CLI/API, redaction). Its
first adapters are S3-compatible object storage (AWS S3 and MinIO) and
PostgreSQL. Later adapters are required to implement ADR 0008's extension
points without changing the shared core, declaration schema semantics, or
commit/checkpoint protocol.

S3-compatible bindings cover MinIO and a substantial set of providers that
expose a useful S3 XML/HMAC subset, but they are not a sufficient abstraction
for all cloud object stores:

- native providers have distinct identity/auth models (Google OAuth2 service
  accounts and Workload Identity Federation, Azure Entra ID principals/workload
  identity/SAS, AWS workload identity) that should not require exporting
  long-lived HMAC keys;
- immutable object identity and versioning semantics differ (`VersionId`,
  GCS `generation`, Azure blob versions/snapshots or ETag-only change
  detection, provider-specific delete markers/soft delete);
- listing/checksum/error/pagination field names and retry behavior differ, as
  do account/project/container addressing and cloud endpoints;
- forcing every provider through an S3 compatibility shim either excludes
  native auth/capabilities or leaks provider quirks into the generic S3
  adapter.

At the same time, duplicating the sync engine per provider would duplicate
the hard correctness properties ADR 0008 already fixed: bounded planning,
complete-scan-before-delete, streamed SHA-256 verification, immutable
staging, checkpoint never outrunning data, crash recovery, deterministic
path normalization, hard limits, and durable publication. The abstraction
therefore separates **provider transport/identity/capabilities** from the
**shared object-store sync semantics**, while preserving the existing
connector core and S3/MinIO behavior.

This design note identifies the interface reuse, authentication differences,
provider priorities, and extension points for cloud object stores beyond
S3-compatible bindings.

## Decision

### 1. Two layers: provider driver and shared object-store adapter

Keep ADR 0008's public connector model and core unchanged. Later cloud object
stores register compiled-in provider drivers (no dynamic plugins or user code)
behind an internal object-store port; a shared object-store adapter implements
the ADR 0008 `Adapter` contract using a driver for transport and identity and
the existing sync engine for everything else.

```text
connector declaration (apiVersion: sandman.connectors/v1)
        │
        ▼
shared connector core (ADR 0008: versions, secrets, leases, run journal,
staging/diff/checkpoints, branch CAS, publication delivery, CLI/API)
        │  Adapter interface (Plan / Stage / Checkpoint / Capabilities)
        ▼
shared object-store adapter
  - path normalization/collision checks, include/exclude
  - complete-scan delete inference, bounds, manifests, idempotency
  - streamed SHA-256 + size verification, content-addressed staging
  - provider-tagged checkpoint codec and sourceIdentityHash
        │  ObjectStoreDriver
        ▼
provider driver (s3, gcs, azure_blob, ...)
  - strict provider config schema, endpoint/region validation
  - credential resolution (static secret refs or workload identity)
  - signed/authenticated HTTP transport, listing paging, object GET
  - provider error classification and retry hints
  - capabilities: versioning identity, delete markers, checksums, limits
```

The illustrative Go contracts (exact package/type names are fixed by the
implementation bead):

```go
type ObjectStoreDriver interface {
    Type() string                                  // "s3" | "gcs" | "azure_blob" | ...
    Capabilities() ObjectCapabilities
    Validate(raw Config) (ObjectSpec, error)       // strict provider schema
    SourceIdentity(spec ObjectSpec) (string, error) // non-secret identity hash
    ResolveCredentials(ctx context.Context, spec ObjectSpec,
        refs SecretResolver) (AttemptCredentials, error)
    Open(ctx context.Context, spec ObjectSpec,
        creds AttemptCredentials) (ObjectClient, error)
    CheckpointVersion() int
    DecodeCheckpoint(raw []byte) (ObjectCheckpoint, error)
}

type ObjectClient interface {
    List(ctx context.Context, req ListRequest) (ListPage, error)
    OpenObject(ctx context.Context, ref ObjectRef,
        expect ObjectExpectation) (io.ReadCloser, ObjectMeta, error)
    ClassifyError(err error) ErrorClass
    Close() error
}

type ObjectCapabilities struct {
    VersionIdentity   bool   // provider exposes immutable version/generation ids
    DeleteMarkers     bool
    VersionedListing  bool
    ResumableListing  bool
    Checksums         []string // advertised checksum/etag fields (change detectors)
    ConditionalGet    bool
    MaxObjectBytes    int64
    // ... provider-specific declarative capabilities only, never free-form hooks
}
```

**Reuse from ADR 0008/core (not reimplemented):**

- declaration envelope (`apiVersion: sandman.connectors/v1`, `kind:
  Connector`, `name`, `description`, `source`, `target`, `schedule`,
  `policy`, `limits`) and strict validation/version archive/specHash/
  sourceIdentityHash;
- secret references (`{secretRef: "..."}`), secret store resolution,
  redaction, rotation rules, and failure codes
  (`secret_missing`, `credentials_unavailable`, `auth_failed`);
- schedules, durable leases, run journal, idempotency keys, retry/timeout
  policy, run history bounds, pause/resume/reset, cancellation, and
  status/CLI/API (`sandman connector ...`, `/api/v1/connectors/...`);
- staging through content-addressed store primitives, deterministic
  manifests, diff/delete rules (`onDelete: delete|retain`),
  complete-scan-before-delete, bounds/hard caps, and idempotent no-change
  behavior;
- checkpoint ordering and crash recovery (checkpoint only after committed
  publication), branch CAS/conflict refusal (`target_head_changed`), delivery
  ledger exactly-once downstream notification, and ordinary connector commit
  provenance (`{connector, connectorVersion, specHash, runId,
  sourceIdentityHash, sourceBounds, beforeCheckpointDigest,
  afterCheckpointDigest, manifestDigest, changeCounts}`);
- state root `<state>/connectors/`, backup/restore exclusions for secrets and
  staging, GC/retention protections, and error envelope/JSON conventions.

**New reuse boundary added by this note:**

- `ObjectStoreDriver` owns provider protocol, auth, listing pagination fields,
  object GET, error mapping, and capabilities. It does not stage, diff, move
  branches, write checkpoints into authoritative state, or know about
  Sandman pipelines/jobs/promotions.
- The shared object-store adapter owns provider-independent object-source
  semantics and manifests. Its checkpoint codec wraps provider identity
  fields (provider type, provider checkpoint version, opaque cursor/listing
  state, manifest digest) so a checkpoint is never reinterpreted by a
  different provider/mode.
- Existing S3/MinIO can initially remain its current adapter and be migrated
  behind `ObjectStoreDriver` without changing declaration fields, specHash,
  sourceIdentityHash, checkpoint bytes/version for existing connectors, or
  behavior; a checkpoint encoding change requires an explicit migration step
  and compatibility tests (see §6).

### 2. Authentication differences and credential resolution

All providers use the existing control-plane secret store through
`{secretRef: "..."}`. No credential value, token, signed URL with a secret,
certificate key, or connection secrets may appear in declarations, logs, run
records, commit provenance, manifests, backups, status, metrics, or errors.
Each driver resolves credentials per attempt into short-lived
`AttemptCredentials`; provider SDKs/token caches remain memory-only for the
attempt. Auth mode and secret reference names are part of `specHash`;
rotating a secret value does not change `specHash`, while changing mode,
principal/account/project, or secret name does and may also change
`sourceIdentityHash` (requiring an explicit checkpoint reset per ADR 0008 §4).

| Provider | Preferred auth | Other supported modes | Notes / security behavior |
|---|---|---|---|
| AWS S3 / MinIO / S3-compatible (`source.type: s3`) | Static access key + secret (+ session token) secret refs with SigV4 (existing) | Future AWS workload identity (OIDC web-identity token + role ARN, EKS pod identity) resolved from an explicit token-file/config path; ambient instance metadata only explicit opt-in | Preserve existing S3 fields. Never forward credentials across redirects or to non-configured hosts; block link-local/cloud-metadata ranges unless explicitly opted in for a controlled credential source; default HTTPS, loopback-only plaintext opt-in per ADR 0008. Region/endpoint/path-style behavior is provider-profile validated. |
| Google Cloud Storage (`source.type: gcs`) | Service account JSON in a secret ref (`mode: serviceAccount`), read-only OAuth2 scope/token exchange | Workload Identity Federation (`mode: workloadIdentity`, external account config/token file, no long-lived key); ambient ADC/metadata only explicit opt-in; optional HMAC access key/secret refs (`mode: hmac`) for interoperability | Native JSON API with `project`/`bucket`; tokens refreshed in memory per attempt, never persisted. HMAC mode is for users already owning S3 interop keys, not the default/documentation path. Generation ids are immutable identity; uniform bucket-level access and retention/hold configuration checked/declared as capabilities, not mutated. |
| Azure Blob Storage (`source.type: azure_blob`) | Microsoft Entra ID service principal (tenant/client id + client secret or certificate secret refs) or workload identity federated token (`mode: workloadIdentity`) | SAS token secret ref (scoped read/list; required permissions and expiry validated); storage-account shared key secret ref only explicit legacy opt-in (`mode: sharedKey`) | Native Blob REST with `account` (+ optional sovereign cloud endpoint) and `container`; HTTPS required except explicit loopback test endpoint policy. SAS tokens are secret material: never put in URLs/logs/status, and expiration is checked before planning. Block/append/page types: v1 supports block blobs; append/page blobs are rejected or reported unsupported. |
| Cloudflare R2, Backblaze B2, Wasabi, Oracle OCI Object Storage, Ceph/other S3-compatible | Existing S3 SigV4 access key/secret secret refs (`source.type: s3`) | Provider-specific app-key notation maps onto the same secret refs; OCI native signing or native SDK only if promoted later | No new source type required for S3-compatible profiles. Provider profiles validate endpoint/region/required capability quirks (for example R2 endpoint/region conventions, B2 application key/versioned uploads, Wasabi region, OCI S3 compatibility) and map them to capability flags checked by the shared adapter. |

Cross-cutting credential rules:

- **Modes are explicit.** `auth.mode` (or existing S3 `credentials` fields)
  is required once multiple credential mechanisms exist; the resolver never
  silently falls back from one auth mode to another (for example OAuth to
  metadata, Entra ID to shared key, or HMAC to ambient profile). A silent
  fallback changes the security/identity boundary and makes failures hard to
  diagnose; failures surface as `credentials_unavailable`/`auth_failed` with
  the mode and secret names only.
- **Workload identity is not a secret in the declaration.** Token files,
  federated credential configurations, and role/tenant identifiers are
  non-secret configuration or secret-ref-bound data as appropriate; actual
  tokens are read by the daemon process at attempt time, never written or
  logged. Ambient metadata/IMDS endpoints are blocked by default under the
  threat model's SSRF rules unless the connector explicitly opts into a
  known-safe local credential source.
- **TLS and endpoint validation.** Each driver enforces scheme/host rules,
  system or secret-ref custom CA certificates, timeouts, and bounded
  retries/backoff. URL userinfo and credential query parameters are rejected.
  Redirects are allowed only when the target origin is the configured
  provider endpoint class and never carry Authorization/SAS/SigV4 headers
  across origins; cloud metadata/link-local ranges are refused by default
  (matching ADR 0008 security).
- **Error mapping is uniform.** Drivers map provider status/error codes into
  the ADR 0008 table: 401/403/expired token/SAS -> `auth_failed` (not
  retryable until credentials are fixed; transient token refresh failure ->
  `credentials_unavailable`), 429/throttling/5xx/timeouts ->
  `rate_limited`/`source_unreachable`/`source_timeout` (bounded retry),
  missing bucket/container/account configuration -> `invalid_connector`/
  `source_unreachable` as appropriate, object changed/checksum mismatch ->
  `source_changed`/`source_inconsistent` (no checkpoint advance). Provider
  messages are bounded/redacted and never include tokens, signed URLs, or
  response bodies.

### 3. Provider semantics normalized by the shared adapter

The job of the shared adapter is to make object stores behave uniformly while
preserving each provider's honest capability limits:

| Concern | Shared contract | Provider mapping |
|---|---|---|
| Addressing | Flat key namespace under `prefix`; mapped to target `pathPrefix/<relative-key>` after POSIX normalization and collision rejection (ADR 0008). | S3 `bucket`; GCS `project`/`bucket`; Azure `account`/`container`; flat prefix/relative key semantics (no assumption of real directories or ADFS namespace). |
| Item identity | Manifest records provider identity fields plus verified content `sha256` and `size`. When versioning/immutable identity is available and required/auto, pin that identity for GET (S3 `VersionId`, GCS `generation`, Azure blob version/snapshot identity where versioning is enabled). With versioning disabled, listing `etag` + size (and any provider checksum) are change detectors only; GET verifies bytes against planned identity and retries boundedly, failing without checkpoint advance if unstable. | Driver exposes identity fields and `Capabilities.VersionIdentity`. GCS generations are immutable; Azure versioning/soft-delete/listing state must be understood; S3 VersionId. ETag is never trusted as a content digest; provider checksum fields are pre-checks only because not all providers expose SHA-256. |
| Listing/pagination | Bounded, resumable `List` pages with opaque page tokens; at most `maxPages`/`maxObjects`/`maxBytes`; incomplete scan stages/commits nothing. | S3 ListObjectsV2/ListObjectVersions continuation tokens; GCS `pageToken`/`nextPageToken`; Azure continuation marker/list API. Drivers normalize pagination and max page sizes; credentials/tokens never appear in checkpoints. |
| Deletes | Only inferred after a **complete** successful listing of the prefix. `onDelete: delete` emits deterministic deletes; `retain` keeps old targets and records source absence. | Providers with versioning/delete markers/soft delete expose only current, live objects as listed state; deleted/noncurrent/soft-deleted versions are excluded according to capability semantics. Incomplete/failed listing never infers deletes. |
| Change/no-op | Reuse content-addressed blobs by digest; no new commit (not even empty) when unchanged. Manifest canonical JSON sorted paths/no timestamps so unchanged trees have stable digest. | Item identity changes without verified content change do not fabricate content deltas; manifest updates follow the shared identity rules. |
| Bounds/limits | Preserve ADR 0008 hard caps (max objects/bytes/pages/object size, config 256 KiB, retry/backoff bounds, per-run timeout); provider page-size limits are clamped. | Driver config exposes provider admissibility limits (for example max object size, listing page ceiling) validated at declaration time. |
| Snapshot consistency | Complete listing + per-object verified identity yields a consistent staged change set; no partial publication. S3/Azure/GCS provide strong listing/read consistency in modern APIs, but the bounded/resumable protocol remains necessary for size/rate limits and concurrent changes. | Driver reports whether a bounded listing snapshot token is supported; source-changed conditions retry boundedly or fail without advancing checkpoint. |

The manifest schema is extended provider-generically, not per provider: each
item records `{provider, identity fields (versionId/generation/etag/snapshot),
size, sha256}` plus provider-specific metadata as opaque/validated values.
Checkpoints remain provider-tagged and codec-versioned; `sourceIdentityHash`
covers provider type, account/project/endpoint, bucket/container, prefix,
include/exclude patterns, versioning/delete policy, auth mode/secret names,
and target layout so changing any of them requires an explicit reset.

### 4. Declaration/config extensions

The connector envelope, target, schedule, policy, limits, version archive,
API/CLI commands, and error envelope stay unchanged. Provider-specific config
lives under the existing `source` object and is validated strictly by the
registered driver; older binaries reject unknown `source.type` values with
`unsupported_source_type` (explicit refusal, not misinterpretation). Schema
version 1 can grow new `source.type` variants because adapter validation is
closed per type; a change to shared envelope semantics would require a
connector schema version change.

Illustrative declarations (field names/exact spelling are fixed by the
implementation bead; all credentials are secret references):

```yaml
apiVersion: sandman.connectors/v1
kind: Connector
name: gcs-documents
source:
  type: gcs
  project: analytics-prod
  bucket: raw-documents
  prefix: inbox/
  include: ["*.pdf", "*.json"]
  exclude: ["*.tmp"]
  versioning: auto                # auto | required | disabled (provider capability)
  onDelete: delete                # delete | retain
  maxObjectBytes: 268435456
  auth:
    mode: serviceAccount          # serviceAccount | workloadIdentity | hmac
    credentials:
      secretRef: gcs-reader-key   # service account JSON secret (never inline)
    # workloadIdentity: tokenFile/audience/principal config as non-secret refs
target:
  repository: documents-raw
  branch: master
  pathPrefix: docs
schedule:
  mode: interval
  interval: 5m
policy:
  timeout: 30m
  retry: {maxAttempts: 3, initialBackoff: 1s, maxBackoff: 1m}
limits:
  maxPages: 10000
  maxObjects: 100000
  maxBytes: 10GiB
```

```yaml
apiVersion: sandman.connectors/v1
kind: Connector
name: azure-documents
source:
  type: azure_blob
  account: analyticsprod
  # endpoint optional; defaults to https://<account>.blob.core.windows.net
  container: raw-documents
  prefix: inbox/
  versioning: auto
  onDelete: retain
  maxObjectBytes: 268435456
  auth:
    mode: entraServicePrincipal  # entraServicePrincipal | workloadIdentity | sas | sharedKey
    tenantId: 00000000-0000-0000-0000-000000000000
    clientId: 00000000-0000-0000-0000-000000000000
    clientSecret: {secretRef: azure-client-secret}
    # sas: {secretRef: azure-sas-read}
target:
  repository: documents-raw
  branch: master
  pathPrefix: docs
schedule:
  mode: interval
  interval: 5m
policy:
  timeout: 30m
  retry: {maxAttempts: 3, initialBackoff: 1s, maxBackoff: 1m}
limits:
  maxPages: 10000
  maxObjects: 100000
  maxBytes: 10GiB
```

Validation rules for provider configs:

- unknown fields/duplicate keys/wrong types/unsupported auth modes or
  versioning options are validation errors with safe field paths;
- credentials/certificates/SAS are always `{secretRef: "..."}` objects; inline
  values or credential-like keys are rejected at the schema layer;
- cloud endpoints are validated (suffix allowlist for sovereign clouds or
  explicit endpoint with HTTPS + host/SSRF checks); no userinfo/query
  credentials;
- `sourceIdentityHash` includes non-secret identity/auth-mode/secret-name
  fields and target layout; secret values excluded; rotation does not change
  `specHash`, changing auth mode/principal/account/project/bucket/container
  does and requires explicit checkpoint reset or blocker;
- checkpoints are provider-tagged (`sourceType`, adapter checkpoint version)
  and refused if the declaration's provider does not match; an unknown newer
  checkpoint version blocks with `checkpoint_incompatible` until reset/upgrade
  (ADR 0008 §4).

### 5. Provider priorities

Ordered by adoption value and reuse risk; every tier keeps the shared core
and protocol unchanged.

1. **P0 — Existing S3-compatible baseline (delivered/maintained first).**
   AWS S3 and MinIO declarations, checkpoint/commit protocol, SigV4,
   versioned/unversioned semantics, bounds, and crash fixtures remain the
   reference implementation. Refactor behind `ObjectStoreDriver` only with
   byte/behavior compatibility tests (specHash, sourceIdentityHash,
   checkpoint version, existing connector fixtures). Do not break existing
   S3 checkpoints.
2. **P1 — Google Cloud Storage (native JSON API), then Azure Blob Storage
   (native Blob REST).** These are the first non-S3 cloud object stores:
   - GCS first: clean project/bucket model, generation-based immutable
     identity, strong listing consistency, broad service-account/Workload
     Identity Federation usage, and straightforward pagination/JSON protocol
     make it the lowest-risk proof of the `ObjectStoreDriver` boundary.
   - Azure Blob second: container/account model, Entra ID/workload identity/
     SAS/shared-key variants, blob versions/snapshots and soft-delete/listing
     semantics, and block-blob-only materialization needed for strict
     validation.
3. **P2 — S3-compatible provider profiles without new source types.**
   Cloudflare R2, Backblaze B2, Wasabi, Oracle OCI Object Storage S3
   compatibility, and similar providers remain `source.type: s3`. Add
   provider profiles/capability presets, endpoint/region validation, and
   contract fixtures for known differences (versioning/object-lock
   availability, endpoint/region conventions, key formats, conditional-read
   behavior, delete/version listing quirks). Promote a provider to a native
   driver only if native auth or capabilities provide material value (for
   example OCI native request signing or provider-specific archive tiers).
4. **P3 — Later/out of scope.** Other native object stores (Alibaba OSS/COS,
   IBM COS, OpenStack Swift, on-prem Ceph native APIs) follow the same driver
   contract if adopted. Non-object stores (SMB/NFS filesystems, Google
   Drive/Dropbox consumer drives, data lakes/table formats, databases, Kafka,
   HTTP APIs, Hugging Face hubs) are separate adapters or out of scope for
   this abstraction. Writes, cross-cloud replication/failover, server-side
   transforms, and management of provider retention/object-lock policies are
   not connector features in v1.

Priority acceptance is driven by shared protocol compatibility: P0/P1
drivers must pass the shared object-store conformance suite and full connector
crash/idempotency fixtures; P2 profiles must document which capabilities are
supported and fail explicitly (`unsupported_*`/`invalid_connector`) when a
configured feature is unavailable.

### 6. Compatibility, testing, and operations

**Compatibility:**

- Existing S3/MinIO declarations, connector versions, checkpoints, run
  records, API/CLI JSON, and state layout remain valid. If refactoring S3
  behind the driver changes internal types, the public specHash/
  sourceIdentityHash/checkpoint encoding and `sandman connector validate`
  decisions stay unchanged; any unavoidable checkpoint version bump must ship
  an idempotent migration/read-compatible decoder and fixtures.
- New provider source types are additive to schema version 1's adapter
  registry. Older daemons reject them with `unsupported_source_type`; there is
  no silent fallback or client-side emulation. Connector state root and
  backup/restore treatment are unchanged (no new authoritative root); secrets
  remain excluded from backups and must be recreated/verified after restore.
- Checkpoints/manifests record provider type and adapter version; switching
  provider/account/project/bucket/container/auth mode changes
  `sourceIdentityHash` and requires explicit `reset-checkpoint` or a new
  connector. Downstream jobs consume connector output commits as ordinary
  commits; input bindings, replay, backfill, quality, promotion, and
  publication delivery remain unchanged.
- Older binaries cannot interpret a new provider's checkpoints; keep the
  newer binary or restore a pre-upgrade backup (consistent with
  [migrations.md](../operations/migrations.md) and ADR 0008 downgrade rules).

**Testing/CI (no real cloud dependency required by default):**

- Shared object-store conformance suite runs against in-process fake provider
  servers (or optional emulator binaries where available, not required in
  default CI): bounded/resumable listing pagination, page-token expiry/restart,
  version/generation pinning, checksum/ETag change detection, mid-read
  mutation/size mismatch, delete markers/soft delete, `onDelete` policies,
  no-op unchanged sync, path normalization/collision rejections, max size/page
  bounds, rate-limit/backoff/timeout/error mapping, redirect credential
  non-forwarding, metadata-endpoint refusal, and exact crash points
  (after staging, commit finish, branch publication, checkpoint write).
- Per-driver contract tests: strict config validation (unknown fields,
  inline secrets rejected), `sourceIdentityHash` stability and secret-rotation
  non-change, credential mode selection/no silent fallback, token expiry and
  in-memory refresh, sentinel-secret redaction across API/CLI/status/run
  records/commit provenance/manifests/logs/errors, checkpoint codec/version
  refusal, and explicit `unsupported_*` capability errors.
- Provider qualification: optional opt-in nightly/manual real-cloud tests
  gated by environment credentials for P1 drivers; release qualification
  records documented separately per existing release practice. Default CI
  remains deterministic and credential-free.
- Observability stays provider-neutral: existing connector metrics/status/
  logs/audit add provider type and redacted auth mode/principal ids, never
  tokens/secret values/SAS URLs/object bodies. `sandman doctor` surfaces
  missing/expired credentials, auth failures, unsupported capabilities,
  checkpoint incompatibility, and needs-reset exactly as for S3/Postgres.

### 7. Rejected alternatives

- **Force all providers through the S3-compatible API.** Rejected as the
  only strategy: native auth (GCS OAuth/WIF, Azure Entra ID/service
  principal/workload identity), generations/versions, soft-delete/listing
  semantics, and provider-specific capabilities would be lost or require
  brittle shims. Keep S3 interoperability as an option/profile, not the
  universal abstraction.
- **Add provider conditionals inside the existing S3 adapter.** Rejected:
  mixes transport/auth/capability quirks into the baseline adapter and makes
  new providers risky to add. A narrow driver boundary plus shared
  object-store semantics preserves reuse and isolates provider code.
- **Reimplement the sync engine per cloud provider.** Rejected: duplicates
  checkpoint/commit ordering, delete safety, bounds, crash recovery, and
  staging logic where correctness bugs are most costly.
- **Dynamic plugins or arbitrary provider code in the daemon.** Rejected by
  ADR 0008's security/isolation model; drivers are compiled-in and audited.
- **Normalize everything to lowest-common-denominator behavior and hide
  provider limits.** Rejected: versioning/immutability, checksums, listing
  semantics, and block/append blob types differ; explicit capabilities and
  validation failures are safer than silently weakening snapshot guarantees.
- **Silent auth-mode fallback (for example metadata/managed identity when a
  static secret is missing).** Rejected: changes identity/security behavior
  implicitly and hides credential failure; modes must be explicit.
- **Persist provider tokens/SAS in checkpoints or cache files.** Rejected:
  secrets stay out of state/backups/logs; tokens are resolved and refreshed
  in memory per attempt.
- **Add provider-specific fields to the shared connector envelope or commit
  protocol.** Rejected: keep provider config inside `source`, commit
  provenance/manifests generic, and checkpoints provider-tagged/versioned.

### 8. Consequences and follow-up ownership

- This note remains the design rationale; the bounded driver/adapter
  implementation landed as [ADR 0025](../adr/0025-cloud-object-storage-connector-abstraction.md)
  and the native GCS/Azure Blob drivers are documented in the
  [cloud object-storage connector operator guide](cloud-object-storage-connectors.md)
  with in-process fake-server contract tests. Provider workload/ambient
  identity (beyond service-account JSON/SAS/Entra client-secret auth), real
  cloud qualification, and any multi-provider behavior beyond the documented
  drivers are not implemented and remain out of scope.
- The shared core's contract remains the authority: new providers must pass
  ADR 0008's schema, secret, checkpoint/commit crash, bounds, redaction,
  branch-conflict, and publication-delivery tests before being documented as
  supported. Provider-specific auth additions expand the threat model's
  credential and network boundary, so endpoint validation, metadata blocking,
  redirect rules, and sentinel-secret tests are release gates alongside
  functionality.
