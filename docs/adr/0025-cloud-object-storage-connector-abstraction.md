# ADR 0025: Cloud object-storage connector driver abstraction

- Status: Accepted
- Date: 2026-12-22
- Scope: Provider driver boundary for cloud object-storage source connectors,
  authentication and object-identity differences, and reuse of the shared
  connector sync semantics.
- Related: [`0008-source-connectors.md`](0008-source-connectors.md) (connector
  framework, immutable revisions, checkpoints, and extension points),
  [cloud connector abstraction](../connectors/cloud-connector-abstraction.md),
  [cloud object storage connectors](../connectors/cloud-object-storage-connectors.md),
  [S3 connector](../connectors/s3-connector.md),
  [dataset connector](../connectors/dataset-connector.md),
  [state ownership](../operations/state-ownership.md),
  [security threat model](../concepts/sandman-threat-model.md),
  [migrations](../operations/migrations.md).

## Context

The source connector framework defines a daemon-owned, versioned connector
declaration that synchronizes external data into immutable Sandman commits
through a shared core: leases, run journal, bounded planning and staging,
complete-scan before delete, streamed SHA-256 and size verification,
content-addressed staging, checkpoint/commit ordering, branch compare-and-swap,
publication delivery, status/CLI/API, and redaction.

S3-compatible adapters cover S3 and MinIO, but cloud object stores differ in
identity and authentication models (OAuth2 service accounts, workload
identity, SAS, HMAC), immutable object versioning and delete-marker semantics,
listing/pagination/checksum/error shapes, and account/container addressing.
Forcing every provider through an S3 compatibility shim excludes native
authentication and leaks provider quirks into the generic adapter. Duplicating
the sync engine per provider would duplicate the correctness rules the
connector core already fixes.

## Decision

### 1. Separate provider driver from shared object-store semantics

Keep the public connector declaration, adapter contract, and shared connector
core unchanged. Cloud object stores are reached through two layers:

- **Provider driver** — compiled-in code for one provider type that owns
  strict provider configuration schema and endpoint/region validation,
  credential resolution (from secret references or workload identity),
  authenticated HTTP transport, listing pagination, object GET, provider
  error classification and retry hints, provider-specific identity and
  versioning semantics, delete-marker handling, checksums, limits, and
  checkpoint encoding/decoding.
- **Shared object-store adapter** — implements the connector adapter contract
  using a driver for transport and identity and the shared sync engine for
  everything else: path normalization and collision checks, include/exclude
  selection, complete-scan delete inference, hard bounds, manifests,
  idempotency, streamed SHA-256 plus exact-size verification,
  content-addressed staging, and provider-tagged checkpoints with a
  non-secret `sourceIdentityHash`.

Drivers are compiled into the binary. There are no dynamic plugins or
user-supplied provider code.

### 2. Providers stay explicit and preserve existing adapters

- Native cloud object-store bindings (for example GCS and Azure Blob) register
  as provider types on the shared object-store adapter rather than aliasing
  themselves to S3.
- S3-compatible behavior for AWS S3 and MinIO remains unchanged; the provider
  abstraction is additive and does not re-interpret existing connector
  declarations or checkpoints.
- Each driver declares its capabilities explicitly: whether object identity is
  a version/generation or content/ETag observation, how delete markers and
  soft delete are observed, supported checksum/listing behavior, and provider
  limits. The shared adapter uses capabilities instead of provider-name
  branches.
- Provider-specific authentication does not require exporting long-lived HMAC
  keys where the provider supports workload identity or federated credentials;
  resolved credentials are attempt-scoped and never persisted or returned.
  The bounded GCS/Azure drivers implement service-account JSON, SAS, and
  Entra client-secret authentication; ambient workload identity is not
  implemented and remains an explicit provider extension
  ([cloud object storage connectors](../connectors/cloud-object-storage-connectors.md)).

### 3. The shared core keeps all correctness guarantees

The following remain shared-core invariants for every provider, not
provider-specific reimplementations:

- checkpoint never outruns staged/committed data; the commit is published
  through the normal connector path and branch compare-and-swap;
- planning is bounded and complete-scan-before-delete; partial listings do not
  infer deletions;
- content is verified by streamed SHA-256 and exact size into immutable
  staging before commit;
- a failed, interrupted, or mismatched run leaves no partial commit and
  resumes or retries with an explicit journal;
- path normalization, duplicate/collision refusal, include/exclude selection,
  and hard limits are provider-independent;
- status, errors, diagnostics, and logs remain redacted of secret values and
  provider credentials.

### 4. State and compatibility

- Connector declarations, run journals, checkpoints, and connector metadata
  remain schema-versioned under the connector state ownership root; a
  provider-tagged checkpoint is decoded by the matching driver.
- A connector binding cannot silently switch provider type or source identity
  under an existing checkpoint; a mismatched provider/source identity is an
  explicit error requiring a new connector version/configuration.
- Provider schema validation is strict: unknown fields, invalid endpoint or
  region forms, and unsupported capabilities fail at validation rather than
  falling back to S3-compatible assumptions.
- Migration and refusal rules for connector metadata follow the shared
  metadata registry and compatibility contract.

## Consequences

- Adding a cloud provider adds a provider driver and capabilities, not a
  second sync engine or a fork of checkpoint/commit semantics.
- Provider-native identity, workload identity, versioning, and delete-marker
  behavior can be represented honestly without forcing S3 shims.
- S3/MinIO declarations and behavior remain compatible; new provider types
  are explicit in the declaration and require their own strict schema.
- The shared adapter and connector core remain the single place to audit
  correctness, bounds, redaction, and recovery; a provider driver bug in
  transport/credentials still requires provider-specific tests.
- Dynamic provider loading from arbitrary user code remains unsupported, so
  provider additions require a binary change and release.

## Alternatives considered

- **Implement a separate sync engine per cloud provider.** Rejected because it
  duplicates checkpoint, staging, verification, delete inference, recovery,
  and branch CAS invariants and invites divergence.
- **Force all providers through the S3-compatible adapter.** Rejected because
  it excludes native identity/authentication and misrepresents provider
  versioning and delete semantics.
- **Load provider drivers dynamically or as plugins.** Rejected because
  arbitrary provider code in the daemon expands the trust boundary and makes
  capability/validation behavior unpredictable.
- **Let provider names branch the shared adapter internals.** Rejected because
  provider capabilities should describe versioning, checksums, and limits
  explicitly rather than accumulating provider special cases.
- **Allow a provider type switch under an existing checkpoint.** Rejected
  because object identities are not comparable across providers; explicit
  configuration/version change is required.

## Related contracts

- [ADR 0008](0008-source-connectors.md): connector framework, adapter
  contract, checkpoints, immutable revisions, and shared correctness rules.
- [Cloud connector abstraction](../connectors/cloud-connector-abstraction.md): driver
  port, provider priorities, schema, and extension points.
- [Cloud object storage connectors](../connectors/cloud-object-storage-connectors.md):
  operator configuration, compatibility, failures, and limits.
- [S3 connector](../connectors/s3-connector.md) and [dataset connector](../connectors/dataset-connector.md):
  existing adapter behavior.
- [State ownership](../operations/state-ownership.md) and [migrations](../operations/migrations.md):
  connector state roots and schema lifecycle.
