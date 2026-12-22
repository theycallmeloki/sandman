# Cloud object-storage connectors (GCS and Azure Blob)

Status: Stable — current GCS and Azure Blob source connector operator contract;
source-only native drivers with secret-reference credentials and the documented
provider limits; qualification evidence is tracked separately in the registry.

Part of the [source connector documentation](README.md).

Sandman's native cloud object-storage source connectors mirror objects from
Google Cloud Storage (`source.type: gcs`) and Azure Blob Storage
(`source.type: azure_blob`) into immutable Sandman revisions. They are
compiled-in provider drivers behind the shared object-store adapter described
in [cloud-connector-abstraction.md](cloud-connector-abstraction.md); no
provider SDK, external binary, dynamic plugin, or live-cloud dependency is
loaded. The shared adapter owns listing/manifest/staging/delete/checkpoint
semantics, while each driver owns provider addressing, authentication,
transport, pagination, error classification, and capabilities.

Declaration envelope, lifecycle, scheduling, retry/timeout policy, run
history, pause/resume, checkpoint reset, CLI/API routes, and error envelope
are unchanged from [ADR 0008](../adr/0008-source-connectors.md) and the
[S3 connector guide](s3-connector.md). This document covers the provider
bindings, credentials and redaction, compatibility, limits, failure handling,
and migration/interoperability caveats.

Checked-in fixtures under
[`internal/connectors/testdata/gcs`](../../internal/connectors/testdata/gcs) and
[`internal/connectors/testdata/azure_blob`](../../internal/connectors/testdata/azure_blob)
are exercised by `TestObjectStoreContract*`, `TestGCSDriver*`, and
`TestAzureBlobDriver*`:

- [`gcs/service-account.yaml`](../../internal/connectors/testdata/gcs/service-account.yaml)
  — GCS service-account auth, `versioning: required`, include/exclude,
  interval schedule, bounded retry, and explicit limits.
- [`gcs/loopback-etag.yaml`](../../internal/connectors/testdata/gcs/loopback-etag.yaml)
  — loopback plaintext opt-in, `versioning: disabled` (ETag change
  detection), `onDelete: retain`, manual schedule.
- [`azure_blob/sas-read.yaml`](../../internal/connectors/testdata/azure_blob/sas-read.yaml)
  — Azure SAS auth, `versioning: auto` (ETag change detection), interval
  schedule, limits.
- [`azure_blob/shared-key-loopback.yaml`](../../internal/connectors/testdata/azure_blob/shared-key-loopback.yaml)
  — loopback plaintext opt-in, SharedKey auth, `onDelete: retain`.
- [`azure_blob/entra-service-principal.yaml`](../../internal/connectors/testdata/azure_blob/entra-service-principal.yaml)
  — Entra ID service-principal auth with non-secret tenant/client IDs and a
  secret-referenced client secret.
- `invalid/` fixtures — rejected declarations used by contract tests (inline
  credentials/SAS/client secret, unsupported auth modes, unsupported Azure
  versioning, metadata endpoints, cross-source fields).

## Minimal declarations

### Google Cloud Storage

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
  versioning: required
  onDelete: delete
  maxObjectBytes: 256MiB
  auth:
    mode: serviceAccount
    credentials:
      secretRef: gcs-reader-key
target:
  repository: documents-raw
  branch: master
  pathPrefix: docs
schedule:
  mode: interval
  interval: 5m
  jitter: 10s
policy:
  timeout: 30m
  retry:
    maxAttempts: 3
    initialBackoff: 1s
    maxBackoff: 1m
limits:
  maxPages: 10000
  maxObjects: 100000
  maxBytes: 10GiB
```

### Azure Blob Storage (SAS)

```yaml
apiVersion: sandman.connectors/v1
kind: Connector
name: azure-documents
source:
  type: azure_blob
  account: analyticsprod
  container: raw-documents
  prefix: inbox/
  include: ["*.pdf", "*.json"]
  exclude: ["*.tmp"]
  versioning: auto
  onDelete: delete
  maxObjectBytes: 256MiB
  auth:
    mode: sas
    sas:
      secretRef: azure-sas-read
target:
  repository: documents-raw
  branch: master
  pathPrefix: docs
schedule:
  mode: interval
  interval: 5m
policy:
  timeout: 30m
  retry:
    maxAttempts: 3
    initialBackoff: 1s
    maxBackoff: 1m
limits:
  maxPages: 10000
  maxObjects: 100000
  maxBytes: 10GiB
```

### Azure Blob Storage (Entra service principal)

```yaml
source:
  type: azure_blob
  account: analyticsprod
  container: contracts
  prefix: contracts/
  versioning: auto
  onDelete: retain
  auth:
    mode: entraServicePrincipal
    tenantId: 00000000-0000-0000-0000-000000000001
    clientId: 00000000-0000-0000-0000-000000000002
    clientSecret:
      secretRef: azure-client-secret
```

Declarations are validated with `sandman connector validate <file> --json`,
created with `sandman connector create <file>`, and run with `sandman connector
run <name>`. `connector status`, `connector runs`, and `connector inspect`
expose only redacted state and secret outcomes.

## Provider configuration

### Shared object-source fields

Both providers accept these fields (unknown or cross-source fields are
rejected with `unknown_field`):

| Field | Required | Default | Contract |
|---|---|---|---|
| `endpoint` | no | provider default | `https://` URL (or `http://` only for loopback with `allowInsecureHttp: true`). URL userinfo, query, fragment, link-local/cloud-metadata hosts are refused. Azure endpoints must not include a path. |
| `prefix` | yes | — | Safe relative POSIX prefix (no leading `/`, empty/`.`/`..` components, backslash, NUL, URL scheme); trailing `/` allowed. |
| `include` | no | — | At most 64 single-component path globs (max 512 chars each, no `/`, `\`, or `..`), matched against relative path components. If present, at least one component must match. |
| `exclude` | no | — | Same pattern rules; exclude wins over include. |
| `versioning` | no | `auto` | Provider-specific: GCS accepts `auto`, `required`, `disabled`; Azure accepts `auto`, `disabled` and rejects `required` (no immutable version identity in v1). |
| `onDelete` | no | `delete` | `delete` removes target files whose source paths disappeared after a complete scan; `retain` keeps target files while the manifest records source absence. |
| `maxObjectBytes` | no | `256MiB` | Positive per-object size cap up to the hard cap (`100GiB`). Enforced on listing size and streamed bytes (`bounds_exceeded`). |
| `allowInsecureHttp` | no | `false` | Permits plaintext `http://` only for loopback/`localhost` endpoints; status records a warning. Remote endpoints always require HTTPS. |

Native GCS and Azure declarations do not use a `region` field: GCS addresses
objects by `project`/`bucket`/`endpoint` and Azure by
`account`/`container`/`endpoint`. `region` remains an S3-compatible source
field; declaring it on `gcs` or `azure_blob` is rejected with `unknown_field`.

Common policy/schedule/limits rules and defaults match
[the S3 connector](s3-connector.md#policy-schedule-and-limits): `policy.timeout`
defaults to `30m` (max `24h`), retry `maxAttempts` is `1..10` with positive
bounded backoff, and `limits` defaults are `10000` pages / `100000` objects /
`10GiB` (hard caps `1,000,000` pages/objects and `100GiB`). Configuration size
is capped at `256KiB`.

### Google Cloud Storage fields

| Field | Required | Default | Contract |
|---|---|---|---|
| `project` | yes | — | Safe GCP project identifier (letters, digits, `.`, `_`, `:`, `-`, max 128). Non-secret; part of `sourceIdentityHash`. |
| `bucket` | yes | — | 3–222 lowercase letters/digits/`.`/`_`/`-`, starting and ending alphanumeric, no `..`. |
| `endpoint` | no | `https://storage.googleapis.com` | Custom HTTPS JSON API base (or loopback with `allowInsecureHttp`); a path prefix is permitted for controlled emulators. |
| `auth.mode` | yes | — | `serviceAccount` only in native v1. `hmac` and `workloadIdentity` are rejected with `invalid_value`; HMAC interoperability keys use `source.type: s3` against the S3-compatible endpoint instead. |
| `auth.credentials.secretRef` | yes | — | Daemon secret containing service-account JSON. Inline JSON/credential fields are rejected with `secret_value`. |

### Azure Blob Storage fields

| Field | Required | Default | Contract |
|---|---|---|---|
| `account` | yes | — | 3–24 lowercase letters/digits. |
| `container` | yes | — | 3–63 lowercase letters/digits/`-`, starting/ending alphanumeric, no consecutive `--`. |
| `endpoint` | no | `https://<account>.blob.core.windows.net` | HTTPS Blob endpoint with no path (or loopback with `allowInsecureHttp`). Sovereign-cloud and controlled emulator endpoints are accepted if they satisfy URL/SSRF checks. |
| `auth.mode` | yes | — | `sas`, `sharedKey`, or `entraServicePrincipal`. `workloadIdentity` is rejected with `invalid_value` in native v1. |
| `auth.sas.secretRef` | mode `sas` | — | Secret holding a read/list SAS token query string. |
| `auth.sharedKey.secretRef` | mode `sharedKey` | — | Secret holding the storage-account key (base64). Explicit legacy opt-in. |
| `auth.tenantId`, `auth.clientId` | mode `entraServicePrincipal` | — | Non-secret Entra tenant and application/client UUIDs; included in `sourceIdentityHash`. |
| `auth.clientSecret.secretRef` | mode `entraServicePrincipal` | — | Secret holding the Entra client secret. |

Auth fields are mode-exclusive: declaring fields for another mode (for
example `sas` with `sharedKey`, or HTTP `type/header/token/password` on a
cloud source) is rejected with `invalid_value`/`unknown_field`.

## Credentials, secret references, and redaction

Only secret names appear in declarations, definitions, status, run records,
checkpoint metadata, manifests, logs, and errors. Inline credential values
(including service-account JSON, SAS tokens, client secrets, shared keys, and
PEM material) are rejected at the schema layer with `secret_value`.

| Field | Secret kind | Accepted secret keys (first usable wins; a single unlisted key fallback is used only when unambiguous) |
|---|---|---|
| `source.auth.credentials` (GCS) | `gcs-service-account` | `serviceAccount`, `service_account`, `credentials`, `json`, `value` |
| `source.auth.sas` (Azure) | `azure-sas` | `sas`, `sasToken`, `sas_token`, `token`, `value`, `secret` |
| `source.auth.sharedKey` (Azure) | `azure-shared-key` | `accountKey`, `account_key`, `sharedKey`, `shared_key`, `key`, `value`, `secret` |
| `source.auth.clientSecret` (Azure) | `azure-client-secret` | `clientSecret`, `client_secret`, `password`, `secret`, `value` |

Examples (create values out of band; never commit them):

```sh
sandman secret create gcs-reader-key - <<'EOF'
{"serviceAccount": "<service-account-json>"}
EOF
sandman secret create azure-sas-read - <<'EOF'
{"sasToken": "<read-list-sas-query-string>"}
EOF
sandman secret create azure-client-secret - <<'EOF'
{"clientSecret": "<entra-client-secret>"}
EOF
```

### GCS service-account credentials

The GCS secret must contain a service-account JSON document with
`type: service_account` (or omitted), a non-empty `client_email`, and an RSA
`private_key` PEM (PKCS#8 or PKCS#1). If `token_uri` is present it must be one
of Google's token endpoints (`https://oauth2.googleapis.com/token` or
`https://accounts.google.com/o/oauth2/token`); custom `token_uri` values are
refused so a credential file cannot redirect token exchange. The driver
signs a short-lived RS256 JWT assertion (`iss` = client email, read-only
`https://www.googleapis.com/auth/devstorage.read_only` scope, `aud` = fixed
Google token endpoint) and exchanges it for an OAuth2 bearer token. The token
is cached in daemon memory only for the attempt/identity lifetime and
refreshed before expiry; it is never written to state, checkpoints, logs, or
backups. There is no silent fallback to ambient ADC/metadata credentials.

### Azure SAS credentials

A SAS token is a secret query string (leading `?` is accepted and trimmed).
Before any source request the driver validates its syntax, checks expiry `se`
against the daemon clock, and requires `sp` (when present) to include read
and list permissions (`r` and `l`); missing read/list permissions fail as
`credentials_unavailable` before planning. Malformed tokens, embedded URLs,
expired tokens, whitespace/control characters, and permissions failures are
rejected without echoing the token. The SAS query is appended only to the
configured storage endpoint; redirects to a different origin are refused and
never receive the SAS parameters.

### Azure SharedKey credentials

`sharedKey` is a base64 storage-account key. The driver validates and decodes
it before planning and signs each Blob REST request with the documented
SharedKey HMAC-SHA256 string-to-sign (`x-ms-date`, `x-ms-version:
2021-12-02`, canonicalized `x-ms-*` headers, canonicalized resource/query).
The key is held in memory only. SharedKey is an explicit legacy opt-in; prefer
SAS scoped read/list tokens or Entra service principals.

### Azure Entra service-principal credentials

`tenantId` and `clientId` are non-secret UUIDs in the declaration;
`auth.clientSecret.secretRef` names the secret containing the client secret.
The driver performs an OAuth2 client-credentials exchange with scope
`https://storage.azure.com/.default` and caches the bearer token in memory,
refreshing before expiry (and once on a 401). The token is never persisted or
logged. The native v1 driver uses the public-cloud Entra authority
(`login.microsoftonline.com`) and storage scope; sovereign clouds that require
a different authority/scope should use SAS or SharedKey with their explicit
sovereign Blob endpoint.

### Redaction and failure behavior

- Runs fail closed with `secret_missing` or `credentials_unavailable` before
  any source request when a referenced secret is absent, empty, or ambiguous.
  `connector status` reports secret names, fields, and outcomes only and marks
  the connector `blocked` before the first failed run.
- Resolved credential values are redacted from run records, status, errors,
  manifests, checkpoints, and logs. Redaction also removes URL userinfo,
  signed-URL/SAS query parameters (`sig`, `se`, `sp`, `sas`, `token`, etc.),
  `Authorization: Bearer|Basic ...` headers, and common credential-assignment
  shapes.
- Rotating a secret value under the same secret name takes effect on the next
  attempt without changing `specHash` or `sourceIdentityHash` (an active run
  keeps the values resolved for its attempt). Changing a referenced secret
  *name*, auth mode, account/project, container/bucket, endpoint/prefix, or
  versioning policy changes `specHash`/`sourceIdentityHash` and requires
  `sandman connector reset-checkpoint <name> --confirm`.
- Secrets remain excluded from backup/restore and must be recreated or
  verified after a restore.

## Listing, identity, manifest, and checkpoints

Each sync performs a complete, bounded listing scan of the configured prefix
before inferring deletions:

- **Listing and pagination.** GCS uses the JSON API `pageToken` /
  `nextPageToken` with `maxResults` clamped to at most 1000. Azure Blob uses
  the Blob REST container list (`restype=container&comp=list`) with `marker`
  / `NextMarker` and page size clamped to at most 5000. In-progress pagination
  is persisted as rebuildable scratch under
  `connectors/<name>/staging/scan-progress.json` tagged by provider and source
  identity; a failed scan resumes from the saved cursor, and an expired/invalid
  provider page token restarts the pure listing scan once from the beginning.
  Scratch never advances or overwrites the committed checkpoint.
- **Selection and paths.** Directory markers, the prefix object itself, and
  keys outside `prefix` are ignored. Relative paths are POSIX-normalized;
  absolute paths, NUL, backslashes, `.`/`..` components, duplicate/normalized
  collisions, and case-insensitive target collisions are rejected with
  `invalid_connector`. `include`/`exclude` are matched per path component;
  exclude wins. Selected objects map to `target.pathPrefix/<relative-path>`;
  the manifest path must be inside the target tree and must not collide with
  `target.pathPrefix` or any mapped source path.
- **Object identity and verification.** Each object is read with a streaming
  GET and hashed with SHA-256 over the exact bytes read before staging through
  the content-addressed store. Planned size, response `Content-Length` (when
  present), provider version/generation id, ETag, and any provider checksum
  change detector are verified; a mismatch is `source_changed` (bounded
  retries) and never commits unverified bytes. ETag/MD5/CRC fields are change
  detectors, never content digests.
  - GCS `versioning: auto|required` pins the immutable object `generation` in
    the manifest and GET (`alt=media&generation=...`); current/live objects
    always have a generation id even when bucket versioning is off. Noncurrent
    or archived generations are not listed. `versioning: disabled` omits
    generation pinning and uses ETag + MD5 + size as optimistic change
    detectors.
  - Azure Blob v1 has no immutable version identity (`Capabilities.
    VersionIdentity=false`); `versioning: auto|disabled` use ETag (with
    `If-Match` conditional GET when an ETag is present) + MD5 + size as change
    detectors. `versioning: required` is rejected at validation time. Only
    block blobs are listed; append/page blobs fail explicitly with
    `unsupported_blob_type`.
- **Manifest.** `ObjectManifest` (`schemaVersion: 1`) records `provider`,
  provider addressing (`project` and `bucket` for GCS; `account` and
  `container` for Azure), `prefix`, effective `versioningState`
  (`generation` or `etag`), `listingMode` (`objects`), and items sorted by
  path with `path`, original `key`, optional `versionId`, `etag`, optional
  `checksum`, `size`, and staged `sha256`. It contains no timestamps or
  secrets, so unchanged trees have a stable canonical digest.
- **Changes, deletes, and no-ops.** Every sync lists the whole prefix and
  diffs against the committed manifest. Unchanged objects reuse the committed
  content digest by content address. Deletions are inferred only after a
  complete successful listing: `onDelete: delete` emits deterministic
  deletions, `retain` keeps old targets and records source absence in the
  manifest. When the manifest digest, deletes, and staged files are unchanged,
  no commit (not even an empty commit) is published and the run settles
  `succeeded` with zero changes. A bounded, partial, or failed scan stages and
  commits nothing.
- **Snapshots and concurrency.** GCS generation pinning gives strict
  immutable identity for current objects; Azure ETag/`If-Match` and both
  providers' size/checksum checks detect concurrent mutation during staging,
  failing `source_changed` after bounded retries without advancing the
  checkpoint. Use GCS generation pinning (or S3 versioned buckets) when strict
  object-level snapshot stability is required.

### Checkpoint codec

The provider-specific payload in `sourceCheckpoint` is a flat string map:

| Key | Meaning |
|---|---|
| `provider` | `gcs` or `azure_blob`; a checkpoint from another provider is refused. |
| `schemaVersion` | Shared object-store codec version `1`; newer/unsupported versions fail closed. |
| `project`, `account`, `container`, `bucket`, `prefix` | Source addressing identity the checkpoint belongs to (provider-specific fields populated; others empty). |
| `versioningState` | Effective state: `generation` (GCS pinned) or `etag`. |
| `listingMode` | Always `objects` in v1. |
| `scanComplete` | Always `true` for a committed checkpoint; incomplete scans are refused. |
| `committedManifestDigest` | SHA-256 of the committed canonical manifest. |
| `itemCount`, `totalBytes` | Committed live object count and total bytes. |

Secret values never appear in checkpoints, manifests, run records, or
`connector status` cursor metadata (status exposes only value types). S3 and
shared object-store checkpoints are mutually incompatible: neither decoder
reinterprets the other provider's payload.

- **Compatibility and reset:** changing provider, project/account,
  container/bucket, prefix, effective versioning/listing state, or the
  `sourceIdentityHash` (auth mode, secret reference names, target layout)
  returns `checkpoint_incompatible` and requires an explicit
  `sandman connector reset-checkpoint <name> --confirm`. Corrupt,
  digest-mismatched, wrong-provider, or mismatched committed manifests also
  fail `checkpoint_incompatible`.
- **Reset/recovery/publication:** reset clears only checkpoint, cached
  manifests, and staging scratch, leaving produced commits/branches untouched;
  the next run starts a fresh baseline on top of the current branch head. A
  completed sync stages and verifies changed objects, saves the manifest,
  opens a commit against the expected branch head, writes the durable pending
  hand-off journal (`staging/pending-<runId>.json`), finishes the commit with
  connector provenance, and only then lets the control plane persist the
  checkpoint. Startup recovery adopts a pending finished commit exactly once,
  or settles a stale/partial run as `failed`/`interrupted` with the prior
  checkpoint unchanged. A concurrent writer moving the target branch yields
  `target_head_changed` with no further publication.

## Limits

- Declaration size is at most `256KiB`; unknown fields, duplicate keys, wrong
  types, unsupported auth modes, and cross-source fields are validation errors
  with safe field paths.
- Hard daemon limits: `maxPages`/`maxObjects` up to `1,000,000`, `maxBytes` up
  to `100GiB`; declaration defaults are `10000`/`100000`/`10GiB`.
  `maxObjectBytes` defaults to `256MiB` and is capped at `100GiB`. Exceeding
  listing or staged-byte bounds fails with `bounds_exceeded` before any
  over-limit batch is committed and discards resumable scratch.
- Provider page sizes are clamped (GCS `maxResults <= 1000`; Azure
  `maxresults <= 5000`). Provider control responses are bounded (32MiB
  listing; 64KiB error/token documents) and line/field lengths are bounded;
  object bodies are streamed with a fixed buffer and never buffered whole.
- Retry attempts are bounded (`1..10`) with bounded exponential backoff and a
  run timeout; token exchange uses the same retry policy. Listing scratch and
  manifest/checkpoint payloads are bounded by the declared limits.
- Provider-side retention/object-lock, legal holds, server-side encryption/KMS,
  multipart upload, inventory, replication, and write/delete calls are outside
  the connector: connectors are read-only mirrors of objects returned by
  standard listing.

## Failure modes

Runs settle with a structured error code, `retryable` flag, redacted message,
unchanged checkpoint on failure, and an incremented failure counter. Repeated
failures can auto-pause the connector per
`policy.pauseAfterConsecutiveFailures` (0 disables; resume explicitly).

| Code | Retryable | Typical cause and operator action |
|---|---|---|
| `invalid_connector`, `unsupported_source_type`, `secret_value`, `unknown_field`, `invalid_value`, `invalid_type`, `duplicate_field`, `syntax` | no | Declaration failed strict validation: unsupported mode/versioning, inline secret, bad endpoint/prefix/account/container, bad schedule/limits, manifest collision, or an older binary rejecting a new source type. Fix the declaration; diagnostics name the field/line without echoing rejected values. |
| `secret_missing`, `credentials_unavailable` | no until fixed | Referenced secret absent/empty/ambiguous; malformed service-account JSON or key; expired Azure SAS; SAS missing read/list permission; malformed SharedKey; missing Entra client secret. Create/verify/rotate secrets and permissions; status reports names/outcomes only. |
| `auth_failed` | no | Provider `401`/`403`, OAuth `invalid_grant`/`invalid_client`, wrong signature/region/account/bucket policy, clock skew, or insufficient role/permission. Verify credentials, scopes/roles, endpoint, and system clock. |
| `rate_limited` | yes | Provider `429`, GCS `rateLimitExceeded`/`userRateLimitExceeded`/`quotaExceeded`, Azure `ServerBusy`. Retries with bounded backoff; reduce concurrency or raise bounded retry/timeout. |
| `source_timeout`, `source_unreachable` | yes | Transport failure, `408`, dropped connection, `5xx`/outage, timeout, or refused cross-origin redirect (refused redirects are non-retryable `source_unreachable`). Check network/TLS/endpoint and retry. |
| `source_changed` | yes (bounded retry) | Object disappeared or its generation/VersionId/ETag/size/checksum changed during staging (`404` object/version, GCS `404`, Azure `412` `ConditionNotMet`, header mismatch). Retry; persistent failure means concurrent mutation or inconsistent listing/GET. |
| `source_inconsistent` | yes | Malformed/invalid listing JSON/XML, duplicate/non-advancing pagination cursor, negative size, missing generation in generation-pinned mode, corrupt response. Retry; inspect provider behavior if persistent. |
| `unsupported_blob_type` | no | Azure append/page blob encountered. Only block blobs are supported; exclude or migrate the blob type before syncing. |
| `bounds_exceeded` | no | Exceeded `maxPages`, `maxObjects`, `maxBytes`, or `maxObjectBytes`. Narrow prefix/include/exclude or raise limits within hard caps; failed scans commit nothing and discard scratch. |
| `checkpoint_incompatible` | no | Corrupt/unknown/newer/provider-mismatched checkpoint or manifest, addressing/prefix/versioning/auth-mode/secret-name/source-identity change. Inspect status; run `sandman connector reset-checkpoint <name> --confirm` only for an intentional fresh baseline. |
| `target_head_changed` | no | Another writer moved the target branch since the checkpoint or during publication. Reconcile the external change (no force overwrite); reset only with an explicit fresh-baseline decision. |
| `cancelled` | no | Run cancellation or daemon shutdown. Retry/run later; resume from the unchanged checkpoint (or listing scratch for an incomplete scan). |
| `persistence_failed`, `commit_failed` | yes / recover via journal | Store/manifest/checkpoint write failure or unexpected adapter failure. Resolve disk/state issues and retry; the pending journal prevents duplicate publication. |
| `interrupted` | yes | Stale active run settled after daemon restart. Checkpoint is unchanged; run again. |
| `connector_busy`, `connector_paused`, `idempotency_conflict` | no | Concurrent run, paused/auto-paused connector, or reused idempotency key with a different request. Wait/resume/use a new key. |

## Compatibility, migration, and interoperability

- **Additive schema.** `gcs` and `azure_blob` are additive variants of
  connector schema version 1 (`apiVersion: sandman.connectors/v1`); shared
  envelope fields, target/schedule/policy/limits, API/CLI JSON, and error
  envelopes are unchanged. Older daemons reject these source types with
  `unsupported_source_type` — there is no silent fallback or client-side
  emulation.
- **S3/MinIO unchanged.** The existing `s3` adapter remains its own
  implementation; existing S3/MinIO declarations, `specHash`,
  `sourceIdentityHash`, checkpoint bytes/version, manifests, run records, and
  API/CLI behavior are unchanged and require no migration. S3-compatible
  providers (Cloudflare R2, Backblaze B2, Wasabi, Oracle OCI S3 compatibility,
  etc.) continue to use `source.type: s3` with its endpoint/region/pathStyle
  validation; this change does not introduce new S3 provider profile presets.
- **GCS HMAC interop.** Users who already hold GCS HMAC interoperability keys
  should use `source.type: s3` pointed at the GCS S3-compatible endpoint
  (matching GCS's path-style/region conventions), not the native `gcs` driver.
  The native driver intentionally supports only `serviceAccount` credentials
  and the JSON API; it rejects `auth.mode: hmac` and `workloadIdentity`
  explicitly rather than falling back.
- **Azure interop.** Native `azure_blob` uses Blob REST account/container
  addressing and requires an endpoint without a path; path-based emulator
  URLs (for example `/<account>` in the path) and Azure workload identity are
  not supported in v1. Use an emulator/sovereign endpoint with SAS or
  SharedKey and configure `account`/`container` accordingly. Azure SAS tokens
  scoped to read/list are the default; SharedKey is an explicit legacy opt-in.
- **No cross-provider checkpoints.** Switching between `s3`, `gcs`, and
  `azure_blob` (or changing account/project/container/bucket/prefix, auth
  mode, secret *names*, versioning behavior, or target layout) changes
  `sourceIdentityHash` and/or provider identity and requires
  `reset-checkpoint` or a new connector. Secret value rotation under the same
  name does not. A checkpoint written by one provider is refused by another
  even if copied into the same state directory.
- **Older/newer daemons.** Older binaries cannot interpret new provider
  checkpoints or source types; keep the newer binary or restore a pre-upgrade
  backup (consistent with [migrations.md](../operations/migrations.md) and ADR 0008
  downgrade rules). Connector state root, backup/restore exclusions for
  secrets and staging, GC/retention protections, and downstream job
  consumption of connector output commits as ordinary commits are unchanged.
- **Provider-side semantics.** Connectors only list current live objects under
  the prefix and read their bytes. Bucket/container-level configuration
  (versioning enablement, lifecycle/retention, object lock, soft delete,
  uniform access, IAM/ACL, CORS, TLS termination, private endpoints, customer-
  managed keys) remains the operator's responsibility and is never mutated.
  GCS bucket versioning state is not required for current-object generation
  pinning; Azure blob versions/snapshots/soft-deleted blobs are not listed by
  v1. Provider endpoints/subscriptions/regions and DNS/TLS must be reachable
  from the daemon; no ambient metadata or instance-identity credentials are
  used.

## Verification and limitations

Deterministic tests use in-process fake GCS JSON API and Azure Blob REST
servers (no real cloud service, Docker, credentials, or external network):

- Fixture/schema/endpoint/auth/secret/hash/checkpoint/manifest/scanner
  contracts and shared-adapter service behavior:
  `CGO_ENABLED=0 go test -count=1 -run '^TestObjectStore' ./internal/connectors`.
- GCS driver configuration, service-account JWT exchange, generation-pinned
  listing/GET, retries/backoff, token errors, redirect refusal, and expired
  cursor restart:
  `CGO_ENABLED=0 go test -count=1 -run '^TestGCS' ./internal/connectors`.
- Azure Blob driver configuration, SAS expiry/permissions, SharedKey signing
  known vector, ETag conditional GET, blob-type rejection, Entra token
  refresh/errors, redirect refusal:
  `CGO_ENABLED=0 go test -count=1 -run '^TestAzureBlob' ./internal/connectors`.
- Full connector package regression (S3/Postgres/dataset/Hugging Face/HTTP/
  Kafka plus cloud bindings):
  `CGO_ENABLED=0 go test -count=1 ./internal/connectors/...`.

Limitations: the in-process fakes exercise the JSON/XML/HMAC/OAuth subsets the
connectors use, not a specific live cloud release. GCS Workload Identity
Federation/ambient ADC and Azure workload identity are not implemented in
native v1 (explicit validation errors; use supported credential modes).
Azure v1 has no immutable version identity and supports block blobs only.
S3-compatible provider profiles (R2/B2/Wasabi/OCI) remain `source.type: s3`
with existing validation rather than new presets. Real-cloud qualification is
optional/operator-managed and no clean-environment release baseline (L5/L6) is
claimed here.
