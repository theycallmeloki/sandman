# S3-compatible source connector (AWS S3 and MinIO)

Status: Stable — current S3/MinIO source connector operator contract;
source-only sync with secret-reference credentials and durable checkpoints;
qualification evidence is tracked separately in the registry.

Part of the [source connector documentation](README.md).

The `s3` source connector mirrors objects from an S3-compatible bucket
(AWS S3, MinIO, or a compatible provider exposing the S3 XML/HMAC subset) into
immutable Sandman revisions. It is a compiled-in adapter: no AWS SDK, external
service, or user plugin is loaded, and the client speaks SigV4-signed HTTP
directly with bounded framing, pagination, retries, and streaming
verification. Declaration schema and lifecycle rules are defined in
[ADR 0008](../adr/0008-source-connectors.md); JSON response contracts are in
[json-contracts.md](../reference/json-contracts.md).

Checked-in fixtures under
[`internal/connectors/testdata/s3`](../../internal/connectors/testdata/s3) are
exercised by `TestS3Contract*` and are the canonical examples:

- [`minio-incremental.yaml`](../../internal/connectors/testdata/s3/minio-incremental.yaml)
  — MinIO path-style endpoint, `versioning: required`, include/exclude
  patterns, all three secret references (including session token), interval
  schedule, and explicit limits.
- [`aws-retain.yaml`](../../internal/connectors/testdata/s3/aws-retain.yaml) —
  AWS S3 with the endpoint omitted, virtual-hosted addressing, `onDelete:
  retain`, custom manifest path, and cron schedule.
- [`minio-loopback.yaml`](../../internal/connectors/testdata/s3/minio-loopback.yaml)
  — explicit loopback plaintext HTTP opt-in (`allowInsecureHttp: true`),
  `versioning: disabled`, manual schedule.
- [`defaults.yaml`](../../internal/connectors/testdata/s3/defaults.yaml) —
  minimal declaration exercising documented schema defaults.
- [`invalid/`](../../internal/connectors/testdata/s3/invalid) — rejected
  declarations used by contract tests (inline access key, missing
  credentials, remote plaintext HTTP, non-loopback plaintext opt-in,
  endpoint userinfo, cloud-metadata endpoint, unsafe prefix, invalid
  versioning/delete policies, cross-source field, bad schedule, over-limit
  bounds, manifest/path-prefix collision).

## Minimal declaration

```yaml
apiVersion: sandman.connectors/v1
kind: Connector
name: documents-minio
source:
  type: s3
  endpoint: https://minio.internal:9000
  region: us-east-1
  bucket: raw-documents
  prefix: inbox/
  include: ["*.pdf", "*.png", "*.jpg"]
  exclude: ["*.tmp", ".DS_Store"]
  pathStyle: true
  versioning: required
  onDelete: delete
  maxObjectBytes: 64MiB
  credentials:
    accessKeyId:
      secretRef: minio-access-key
    secretAccessKey:
      secretRef: minio-secret-key
    sessionToken:
      secretRef: minio-session-token
target:
  repository: documents-raw
  branch: master
  pathPrefix: docs
schedule:
  mode: interval
  interval: 5m
  jitter: 10s
policy:
  timeout: 10m
  retry:
    maxAttempts: 3
    initialBackoff: 1s
    maxBackoff: 1m
  pauseAfterConsecutiveFailures: 5
limits:
  maxPages: 10000
  maxObjects: 100000
  maxBytes: 10GiB
```

For AWS S3, omit `endpoint` (the client derives
`https://s3.<region>.amazonaws.com`) and use virtual-hosted addressing
(`pathStyle` omitted/false). Set `pathStyle: true` for MinIO and any endpoint
whose host is an IP address or `localhost`. Create the referenced secrets out
of band, validate with `sandman connector validate <file> --json`, then create
with `sandman connector create <file>` and run with `sandman connector run
<name>`. `connector status`, `connector runs`, and `connector inspect` expose
only redacted state and secret outcomes.

## Configuration

`source` fields are strict; unknown or cross-source fields are rejected with
`unknown_field`.

| Field | Required | Default | Contract |
|---|---|---|---|
| `endpoint` | no | AWS S3 `https://s3.<region>.amazonaws.com` | `https://` URL, or `http://` only for loopback/`localhost` with `allowInsecureHttp: true`. URL userinfo/query/fragment are rejected (`secret_value` for userinfo), link-local/unspecified/cloud-metadata hosts are refused, and redirects to a different origin are refused. |
| `region` | no | `us-east-1` | Letters, digits, and `-`; used for SigV4 scoping and the default AWS endpoint. |
| `bucket` | yes | — | Non-empty, at most 512 characters, no `/` or `\`, not `.` or `..`. |
| `prefix` | yes | — | Required safe relative POSIX prefix (no leading `/`, no empty components, no `.`/`..`, no backslash or NUL, no URL scheme); a trailing `/` is allowed. Only keys under this prefix are listed. |
| `include` | no | — | At most 64 single-component path globs (at most 512 characters each, no `/`, `\`, or `..`), matched against each relative path component. If present, at least one component must match. |
| `exclude` | no | — | Same pattern rules as `include`; any matching component skips the object. Exclude wins over include. |
| `pathStyle` | no | `false` | `true` addresses `/bucket/...` on the endpoint host; `false` uses virtual-hosted `bucket.endpoint`. IP/localhost endpoints require `pathStyle: true`. |
| `versioning` | no | `auto` | `auto` detects bucket versioning (`GET ?versioning`): Enabled lists versions and pins immutable `VersionId`s; Disabled/Suspended uses `ListObjectsV2` with ETag+size as change detectors only. `required` fails closed (`invalid_connector`) unless versioning is Enabled. `disabled` skips detection and always uses `ListObjectsV2`. |
| `onDelete` | no | `delete` | `delete` removes target files whose source paths disappeared after a complete scan; `retain` leaves old target files in place while the manifest records source absence so the deletion is not reprocessed. |
| `maxObjectBytes` | no | `256MiB` | Positive per-object size cap up to the hard cap (`100GiB`). Checked against listing size, response `Content-Length`, and streamed bytes (`bounds_exceeded`). |
| `allowInsecureHttp` | no | `false` | Permits plaintext `http://` only for loopback/`localhost` endpoints; status records a warning. Remote endpoints always require HTTPS. |
| `credentials` | yes | — | Object of secret references: `accessKeyId` and `secretAccessKey` are required; `sessionToken` is optional for temporary credentials. Inline credential values are rejected with `secret_value`. |

### Policy, schedule, and limits

- `policy.timeout` defaults to `30m` (positive, at most `24h`) and bounds the
  run context, including listing, staging, retries, and publication. A
  manual run request may supply a shorter bounded `timeout`.
- `policy.retry.maxAttempts` is `1..10` (default `1`) with positive
  `initialBackoff` (default `1s`, max `24h`) and `maxBackoff` (default `1m`);
  `initialBackoff <= maxBackoff`. Retries use bounded exponential backoff
  capped at `maxBackoff`, cover retryable S3/client failures within one run,
  and are bounded by the run timeout. Retryable object verification failures
  are also retried per object up to the same attempt count.
- `limits.maxPages`, `limits.maxObjects` (selected live objects), and
  `limits.maxBytes` (sum of selected live object sizes, plus staged changed
  bytes) bound one sync. Declaration defaults are `10000` pages, `100000`
  objects, and `10GiB`; values must be positive and at most the hard daemon
  caps (`1,000,000` pages/objects, `100GiB`). Exceeding a limit fails the run
  with `bounds_exceeded` before any over-limit batch is committed and
  discards resumable listing scratch.
- `schedule` supports `manual` (default), `interval` (`1m..30d`), and `cron`
  in UTC (`@every <duration>` at least `1m`, or five UTC cron fields) with
  optional `jitter` bounded by `min(interval, 60s)`. Connector runs are
  serialized per connector; concurrent manual/scheduled admission returns
  `connector_busy`. Missed intervals coalesce into one run for the latest due
  slot, and the deterministic slot key `connector:<name>:slot:<slotUnix>`
  makes duplicate scheduling ticks idempotent. Pausing stops new admissions
  while allowing an active run to finish.

## Secret references and redaction

Only secret names appear in declarations, definitions, status, run records,
checkpoint metadata, manifests, logs, and errors:

- `source.credentials.accessKeyId` resolves from a secret key named
  `accessKeyId` (also `access_key_id`, `aws_access_key_id`, `accessKey`,
  `key`, or `value`).
- `source.credentials.secretAccessKey` resolves from a secret key named
  `secretAccessKey` (also `secret_access_key`, `aws_secret_access_key`,
  `secretKey`, `secret`, or `value`).
- `source.credentials.sessionToken` resolves from a secret key named
  `sessionToken` (also `session_token`, `aws_session_token`, `token`, or
  `value`).
- A single unlisted key is used only when it is the sole usable value;
  ambiguous multiple keys fail as `credentials_unavailable`.

Create values out of band, for example:

```sh
sandman secret create minio-access-key - <<'EOF'
{"accessKeyId": "<your-access-key-id>"}
EOF
sandman secret create minio-secret-key - <<'EOF'
{"secretAccessKey": "<your-secret-access-key>"}
EOF
```

Rotating a value under the same secret name takes effect on the next attempt
and is allowed while an active run finishes (the in-flight run uses the
values resolved for that attempt). Changing a referenced secret *name*
changes both `specHash` and `sourceIdentityHash`; because a checkpoint exists,
the update requires `sandman connector reset-checkpoint <name> --confirm`.

`connector status` reports each referenced secret by name, field, and
outcome (`resolved`, `secret_missing`, or `credentials_unavailable`) and marks
the connector `blocked` when a secret cannot resolve. Runs fail closed with
`secret_missing` or `credentials_unavailable` before any source request or
commit, and client construction fails closed when the access key id or secret
access key is missing. Resolved values are redacted from errors, status, run
records, manifests,
checkpoints, and logs; URL userinfo and common credential-assignment shapes
are redacted as well. Secrets remain excluded from backup/restore and must be
recreated or verified before syncs run after a restore.

## Prefix selection, path mapping, and materialization

Each sync performs a complete, bounded listing scan of `bucket` under
`prefix` using `ListObjectsV2` or `ListObjectVersions` with opaque
continuation/key+version markers.

- Directory markers (keys ending in `/`), the prefix object itself, and keys
  outside `prefix` are ignored. The relative path is the key with `prefix`
  removed. Paths must be normalized safe relative POSIX paths; absolute paths,
  NUL, backslashes, `.`/`..` components, duplicate normalized paths, key
  collisions after normalization, and case-insensitive target collisions are
  rejected with `invalid_connector`.
- `include`/`exclude` are matched per relative path component; exclusions win.
- For versioned listings, only `IsLatest` entries contribute live objects;
  latest delete markers remove the key from the live set, while older versions
  are ignored. A version listing entry without `VersionId` fails with
  `source_inconsistent`.
- Each selected object is mapped to `target.pathPrefix/<relative-path>` (POSIX
  normalization; no leading slash). The manifest at `target.manifestPath`
  (default `.sandman/connector-manifest.json`) must be inside the target tree
  and must not collide with `target.pathPrefix`; a source path or deletion
  mapping onto the manifest path is rejected.
- Changed objects are downloaded with streaming GETs, computing SHA-256 over
  the exact bytes read. Planned `VersionId`, `ETag`, `Content-Length`, size,
  and `maxObjectBytes` are verified before and during streaming; a mismatch is
  `source_changed` (bounded retry) and never commits unverified bytes. ETag is
  a change detector, never a content digest.
- `S3Manifest` (`schemaVersion: 1`, provider `s3`) records bucket, prefix,
  effective versioning state, listing mode, and items sorted by path with
  `path`, original `key`, optional `versionId`, `etag`, `size`, and staged
  `sha256`. It contains no timestamps or secrets, so unchanged trees have a
  stable canonical digest. Unchanged objects reuse the committed content
  digest by content address.

## Extraction modes: baseline, incremental, and full snapshots

The S3 connector has no separate mode selector: every sync enumerates the
entire configured prefix and diffs against the committed manifest. This gives
both baseline/full-snapshot and incremental behavior with complete-scan
delete safety:

- **First run / fresh baseline (including after checkpoint reset)** lists the
  whole prefix and publishes one immutable revision containing every selected
  object plus the manifest. Counts report listed/added/files/bytes.
- **Incremental sync** lists the whole prefix, reuses unchanged objects by
  ETag/size (versioned buckets also require matching `VersionId`), stages
  only added/modified objects, and computes deletions only from the complete
  live set. One sync publishes at most one commit; unlike the PostgreSQL
  cursor adapter it does not split a snapshot across commits because delete
  detection requires a complete listing.
- **Deletions** are inferred only after a complete successful listing scan:
  `onDelete: delete` issues deterministic deletions in the commit;
  `onDelete: retain` keeps old target files and records absence in the
  manifest so later syncs do not reprocess the deletion. A bounded, partial,
  or failed listing scan stages and commits nothing, so deletes are never
  inferred from an incomplete scan.
- **No-op syncs** where the manifest digest, deletes, and staged files are
  unchanged publish no commit (not even an empty commit) and settle
  `succeeded` with `changes: 0`/counts showing listed+unchanged.
- **Snapshot consistency:** with bucket versioning enabled, each item carries
  an immutable `VersionId` and GET pins that version; a changed version or
  size/ETag during staging is retried boundedly and otherwise fails the run
  without advancing the checkpoint. Without versioning, ETag+size are
  optimistic change detectors only: if objects mutate while staging, the run
  fails `source_changed` after bounded retries and keeps the prior checkpoint;
  use a versioned bucket when strict object-level snapshot stability is
  required.
- **Resumable listing scan:** pagination progress is persisted as rebuildable
  scratch under `connectors/<name>/staging/scan-progress.json`
  (`schemaVersion: 1`, provider `s3`, connector/source identity, bucket,
  prefix, effective versioning/listing mode, opaque listing cursor, selected
  items, page/entry/byte counts). A failed scan resumes from the last
  completed page on retry; an expired provider token (`400` with
  `InvalidArgument`/`InvalidToken`) restarts the pure listing scan from the
  beginning once. Scratch never advances or overwrites the committed
  checkpoint, and is cleared after a complete scan or when it is corrupt,
  mismatched, or over bounds.

## Checkpoints, manifests, reset, and recovery

The shared control plane stores the durable connector checkpoint; the
provider-specific S3 payload in `sourceCheckpoint` is a flat string map:

| Key | Meaning |
|---|---|
| `provider` | Always `s3`; a checkpoint from another provider is refused. |
| `schemaVersion` | Codec version `1`; newer or unsupported versions fail closed. |
| `bucket`, `prefix` | Source identity the checkpoint belongs to. |
| `versioning` | Effective state: `enabled`, `suspended`, or `disabled`. |
| `listingMode` | `versions` (enabled versioning) or `objects` (disabled/suspended); must match `versioning`. |
| `scanComplete` | Always `true` for a committed checkpoint; incomplete scans are refused. |
| `committedManifestDigest` | SHA-256 of the committed canonical manifest. |
| `itemCount`, `totalBytes` | Committed live object count and total bytes. |

Secret values never appear in checkpoints, manifests, run records, or
`connector status` cursor metadata (status exposes only value types).

- **Compatibility and reset:** changing bucket, prefix, effective
  versioning/listing mode, provider, checkpoint schema version, or the
  `sourceIdentityHash` (for example source identity/target or secret
  reference names) returns `checkpoint_incompatible`, marks the connector
  `needs_reset`, and requires an explicit `sandman connector
  reset-checkpoint <name> --confirm` before running again. A missing,
  corrupt, digest-mismatched, wrong-provider, or wrong-bucket/prefix/mode
  committed manifest is also `checkpoint_incompatible`.
- **Reset behavior:** reset refuses while a run is active, records the
  previous checkpoint digest/manifest/head in reset history, clears only the
  checkpoint, cached manifests, and staging scratch, and leaves produced
  commits and branches untouched. The next run starts as a fresh baseline on
  top of the current branch head; no force or rebase occurs.
- **Commit/checkpoint ordering:** a completed scan stages and verifies
  changed objects, saves the immutable manifest under
  `connectors/<name>/manifests/<digest>.json`, starts a commit against the
  expected target branch head, stages deletions/new files/manifest, writes a
  durable pending hand-off journal (`staging/pending-<runId>.json`), and
  finishes the commit with connector provenance. The shared control plane
  then persists the checkpoint and marks the run `succeeded`. A checkpoint is
  never advanced ahead of committed data; persistence failure after commit is
  reconciled from the journal without a second commit.
- **Restart/crash recovery:** startup (and admission/status checks) settles a
  stale active run with no live lease as `failed`/`interrupted` (retryable,
  checkpoint unchanged), adopts a pending finished commit exactly once
  (writing the checkpoint and marking the run succeeded, or completing a
  branch move that was still at the expected head), and discards a pending
  result whose commit did not finish or whose branch head moved. A fresh
  daemon over the same state directory resumes from the committed checkpoint
  and manifest; a run retried after a completed no-op or restart remains a
  no-op with no duplicate publication.
- **Target conflict:** if another writer moves the target branch since the
  checkpoint or while opening the commit, the run fails with
  `target_head_changed`, publishes nothing further, and leaves the prior
  checkpoint unchanged. Orphan commits remain immutable history; reconcile the
  external change and reset only as an explicit fresh-baseline decision.

## Failure modes

Runs settle with a structured error code, `retryable` flag, redacted message,
unchanged checkpoint on failure, and an incremented failure counter. Repeated
failures can auto-pause the connector per
`policy.pauseAfterConsecutiveFailures` (0 disables; resume explicitly).

| Code | Retryable | Typical cause and operator action |
|---|---|---|
| `invalid_connector`, `unsupported_source_type`, `secret_value`, `unknown_field`, `invalid_value`, `invalid_type`, `duplicate_field`, `syntax` | no | Declaration failed strict validation (including inline secrets, unsafe endpoint/prefix, bad schedule/limits, manifest collision). Fix the fixture/declaration; diagnostics name the field and line without echoing rejected secret values. |
| `secret_missing`, `credentials_unavailable` | no until fixed | Referenced secret absent/empty, or access key/secret missing. Create/verify the secrets; status reports names/outcomes and blocks the connector. |
| `auth_failed` | no | `401`/`403`, `InvalidAccessKeyId`, `SignatureDoesNotMatch`, expired/malformed token, request clock skew. Verify credentials, region, bucket policy, and system clock. |
| `rate_limited` | yes | `429`, `SlowDown`, `Throttling`, `RequestLimitExceeded`; retries with bounded backoff within the run timeout. Reduce concurrency or raise bounded retry/timeout policy. |
| `source_timeout`, `source_unreachable` | yes | Transport failure, `408`, dropped connection, `5xx`/service outage, timeout, or refused cross-origin redirect. Check network/TLS/endpoint/region and retry; note a refused redirect is reported as non-retryable `source_unreachable`. |
| `source_changed` | yes (bounded retry) | Object disappeared (`NoSuchKey`/`NoSuchVersion`), or planned `VersionId`/ETag/size differed from listing/streamed bytes. Retry; if persistent, source objects are changing concurrently or listing/GET are inconsistent. |
| `source_inconsistent` | yes | `409`, invalid listing XML, truncated listing without a next marker, non-advancing pagination cursor, or version listing without `VersionId`. Retry; inspect provider behavior if persistent. |
| `bounds_exceeded` | no | Exceeded `maxPages`, `maxObjects`, `maxBytes`, or `maxObjectBytes`. Narrow the prefix/include/exclude patterns or raise limits within hard caps; failed scans commit nothing and discard scratch. |
| `checkpoint_incompatible` | no | Corrupt/unknown/newer checkpoint or manifest, provider/mode/bucket/prefix/versioning mismatch, or source-identity change. Inspect status; run `sandman connector reset-checkpoint <name> --confirm` only for an intentional fresh baseline. |
| `target_head_changed` | no | Another writer moved the target branch since the checkpoint or during publication. Reconcile the external change (no force overwrite); reset only with an explicit fresh-baseline decision. |
| `cancelled` | no | Run cancellation or daemon shutdown. Retry/run later; resume from the unchanged checkpoint (or listing scratch for an incomplete scan). |
| `persistence_failed`, `commit_failed` | yes / recover via journal | Store/manifest/checkpoint write failure or unexpected adapter failure. Resolve disk/state issues and retry; the pending journal prevents duplicate publication. |
| `interrupted` | yes | Stale active run settled after daemon restart. Checkpoint is unchanged; run again. |
| `connector_busy`, `connector_paused`, `idempotency_conflict` | no | Concurrent run, paused/auto-paused connector, or reused idempotency key with a different request. Wait/resume/use a new key. |

## Verification and limitations

Deterministic tests use in-process fake S3-compatible HTTP servers (no real
external S3/MinIO, Docker, or network access) and must not be pointed at real
credentials:

- Fixture/config/endpoint/prefix/secret/schedule/limit contracts, scanner
  filtering/versioned selection/manifest determinism/checkpoint compatibility,
  and fixture failure diagnostics:
  `CGO_ENABLED=0 go test -count=1 -run '^TestS3Contract' ./internal/connectors`.
- Client protocol (SigV4 known vector, pagination, versioning detection,
  retries/error classification, streaming verification, secret references and
  redaction, endpoint URL encoding):
  `CGO_ENABLED=0 go test -count=1 -run '^TestS3' ./internal/connectors`.
- Checkpoint codec and resumable scanner recovery/bounds:
  `TestS3Checkpoint*` / `TestS3Scanner*` in
  `internal/connectors/s3_checkpoint_test.go`.
- Adapter create/update/delete, versioned changes, retain deletes, target
  conflict, scheduled admission, pending-journal recovery, stale runs, and
  corrupt-manifest reset:
  `TestS3Adapter*` / `TestServiceScheduledAdmission*` in
  `internal/connectors/s3_adapter_test.go`.
- Real daemon HTTP API ingestion, incremental updates, restart, and
  failure-mode/reset recovery:
  `TestConnectorS3API*` in `connectors_s3_integration_test.go`.

Limitations: the in-process fakes exercise the S3 XML/HMAC/signature subset
the connector uses, not a specific AWS S3/MinIO release or cloud-provider
profile. Server-side encryption/KMS, object-lock/legal-hold, multipart uploads,
inventory, cross-region replication, and provider-specific listing/error
quirks are outside v1; versioned buckets pin `VersionId` for immutable reads,
but bucket-side permissions, versioning configuration, lifecycle/retention
policy, and network/TLS termination remain the operator's responsibility.
Static secret-reference credentials are the only v1 auth mechanism (no AWS
workload identity or ambient instance-metadata credentials). Native GCS and
Azure Blob bindings, shared object-store compatibility notes, and S3
interoperability/migration caveats are documented in
[cloud-object-storage-connectors.md](cloud-object-storage-connectors.md). This
connector is qualified at the deterministic/integration boundary and has no
recorded clean-environment operator baseline or release signoff (L5/L6).
