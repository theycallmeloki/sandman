# ADR 0008: Source connector framework with immutable revisions and durable checkpoints

- Status: Accepted (design contract; implementation tracked by `sandman-d7i`
  through `sandman-cfy` and `sandman-2s6` through `sandman-5qs`)
- Date: 2026-12-19
- Bead: `sandman-khh` (M12-SRC-1), parent `sandman-v99`
- Related: [`0001-input-binding-late-binding-replay.md`](0001-input-binding-late-binding-replay.md),
  [`0002-immutable-execution-plan.md`](0002-immutable-execution-plan.md),
  [`0004-dataset-promotion.md`](0004-dataset-promotion.md),
  [project definitions](../guides/project-definition.md),
  [backfill](../guides/backfill.md),
  [promotion](../guides/promotion.md),
  [correctness invariants](../architecture/correctness-invariants.md),
  [threat model](../concepts/sandman-threat-model.md)

## Context

Sandman already treats data as immutable, content-addressed commits in
repositories and executes pipelines over immutable input bindings. External
data enters today through explicit uploads, `sandman watch`, cron/git/spout
inputs, or project bootstrap data. There is no first-class way to declare an
external source (an S3-compatible bucket, a PostgreSQL query, or later an
HTTP API, Kafka topic, Parquet dataset, or model/dataset hub), schedule
repeated pulls, record exactly what was consumed, and resume safely after a
crash without duplicating or losing data.

Putting sync logic inside a pipeline transform is not sufficient:

- credentials would be mounted into arbitrary job containers instead of
  being resolved by the control plane;
- checkpoint and branch-publication ordering would be split across two
  failure domains, so a crash can advance a cursor without publishing a
  revision or publish a revision without advancing a cursor;
- incremental bounds and delete/update detection cannot be represented in an
  ordinary input binding;
- retries, leases across daemon restarts, and operator status would have no
  durable authority.

This ADR defines a daemon-owned connector resource that reads an external
source and publishes immutable Sandman revisions (ordinary finished commits)
to a target repository/branch. Downstream pipelines, input bindings, replay,
backfill, quality gates, promotion, and publication delivery remain
unchanged: they consume connector commits exactly like any other commit.

## Decision

### 1. Connector is control-plane state, output is ordinary commits

A connector is a named, versioned control-plane declaration owned by the
daemon. Syncing runs inside the daemon (built-in Go source adapters, not
user-provided containers or scripts). A sync materializes source content into
the content-addressed store and publishes one or more finished commits to a
target repository branch through the existing store and publication
primitives.

Invariants:

- **No new execution unit for transforms.** Connectors do not create jobs or
  manifests; pipeline jobs consuming connector commits are ordinary jobs with
  ordinary input bindings to the produced commit ID.
- **One target branch per connector.** A connector writes only under its
  configured `target.repository@target.branch` and `target.pathPrefix`.
  It never rewrites history and never force-moves a branch.
- **Checkpoint never outruns data.** A committed checkpoint (cursor,
  watermark, or manifest) is advanced only after the corresponding finished
  commit is durably published to the target branch. Journal reconciliation
  makes crash recovery idempotent.
- **No partial revisions.** A failed, cancelled, or incomplete sync never
  publishes a partial commit and never advances the checkpoint. Listing scans
  and staging are bounded and restartable; staging scratch and unreferenced
  blobs are rebuildable.
- **Secrets stay in the control plane.** Declarations contain secret names
  only. Values are resolved from the daemon secret store at attempt time and
  are never written to config, commit content, commit provenance, manifests,
  run records, logs, status, metrics, or error messages.

### 2. Declaration/config schema (schema version 1)

Declarations are strict YAML or JSON (`apiVersion: sandman.connectors/v1`,
`kind: Connector`, `name`, `description`, `source`, `target`, `schedule`,
`policy`, `limits`). Unknown fields, duplicate keys, wrong scalar types,
unknown `source.type`, and invalid durations/sizes are validation errors.
Names follow the existing safe-name rules (non-empty, no path separators, no
leading dot, unique, case-sensitive collision check across existing names).
The canonical declaration is versioned like a pipeline: create/update writes
an immutable connector version archive and records `version`, `specHash`
(SHA-256 of canonical JSON excluding secret values but including secret
names), and `sourceIdentityHash`.

Representative declaration:

```yaml
apiVersion: sandman.connectors/v1
kind: Connector
name: documents-objects
description: Mirror the document bucket into documents-raw.
source:
  type: s3
  endpoint: https://minio.internal:9000   # omitted for AWS S3
  region: us-east-1
  bucket: raw-documents
  prefix: inbox/
  include: ["*.pdf", "*.png", "*.jpg", "*.jpeg"]
  exclude: ["*.tmp", ".DS_Store"]
  pathStyle: true
  versioning: auto                      # auto | required | disabled
  onDelete: delete                      # delete | retain
  maxObjectBytes: 268435456             # 256 MiB per object
  credentials:
    accessKeyId:
      secretRef: minio-access-key
    secretAccessKey:
      secretRef: minio-secret-key
    sessionToken:                       # optional
      secretRef: minio-session-token
target:
  repository: documents-raw
  branch: master
  pathPrefix: docs
schedule:
  mode: interval                        # manual | interval | cron
  interval: 5m
policy:
  timeout: 30m
  retry:
    maxAttempts: 3
    initialBackoff: 1s
    maxBackoff: 1m
  pauseAfterConsecutiveFailures: 5      # 0 disables automatic pause
limits:
  maxPages: 10000
  maxObjects: 100000
  maxBytes: 10GiB
```

PostgreSQL declaration (alternative `source`):

```yaml
source:
  type: postgres
  host: db.internal
  port: 5432
  database: analytics
  sslMode: verify-full                 # disable | require | verify-ca | verify-full
  caCertSecretRef: pg-ca               # optional secret containing PEM CA
  username: reporter
  password:
    secretRef: pg-password
  extraction:
    mode: cursor                       # cursor | full
    query: "SELECT id, updated_at, title, body FROM documents"
    orderBy: [updated_at, id]          # total order; last column unique
    primaryKey: [id]                   # required for cursor updates/diff
    overlap: 0s                        # optional lookback for late updates
    pageSize: 1000
    maxRowsPerCommit: 10000
    maxBytesPerCommit: 64MiB
    outputFormat: ndjson
```

Common field rules:

| Area | Fields | v1 rules |
|---|---|---|
| `target` | `repository`, `branch`, `pathPrefix`, optional `manifestPath` | Repository and branch must be valid names; target repository must exist or be created before first sync; `pathPrefix` is a safe relative literal POSIX prefix (no URL scheme, no `.`/`..`, no leading slash; default `""`); `manifestPath` defaults to `.sandman/connector-manifest.json` and must be inside the target tree. Paths are normalized and cannot collide after path validation. |
| `schedule` | `mode`, `interval` or `cron`, `timezone`, optional `jitter` | `manual` has no trigger; `interval` requires positive `interval` (minimum `1m`, maximum `30d`); `cron` uses the existing cron grammar (`@every <duration>` or five-field UTC cron) with a minimum effective period of `1m`; `timezone` must be `UTC`; `jitter` is optional bounded `0..min(interval, 60s)` and affects only start time, never slot identity. |
| `policy` | `timeout`, `retry.maxAttempts`, backoff, `pauseAfterConsecutiveFailures` | `timeout` positive and at most `24h`; `maxAttempts` `1..10`; backoff positive, bounded, initial `<=` max; pause threshold `0..100`. |
| `limits` | `maxPages`, `maxObjects`, `maxBytes` | All positive and bounded by hard daemon caps (section 11). Exceeding a limit fails the run with `bounds_exceeded` without publishing or advancing the checkpoint. |
| `source.type` | `s3`, `postgres` in v1 | Unknown types fail validation with `unsupported_source_type`; fields belonging to another source type are rejected. |
| S3 | endpoint/region/bucket/prefix/include/exclude/pathStyle/versioning/onDelete/maxObjectBytes/allowInsecureHttp/credentials | `endpoint` optional and must be `https://`; optional `allowInsecureHttp: true` permits plaintext HTTP only for loopback endpoints in v1 (default false; status records a warning), and no URL userinfo/query is allowed; `bucket` and `prefix` non-empty/validated; include/exclude are bounded path globs (max 64 each, matched per path component against the path relative to `prefix`); `versioning` default `auto`; `onDelete` default `delete`; `maxObjectBytes` capped by hard cap. |
| PostgreSQL | host/port/database/sslMode/username/password/extraction | Host/port validated; database and username non-empty; `password` or `caCertSecretRef` are secret references; `sslMode: disable` is permitted only for loopback hosts in v1 (remote hosts require TLS); `query` is one read-only `SELECT`/`WITH` statement (no semicolons/multiple statements, at most 16 KiB); `orderBy` is a non-empty list of selected column names (at most 4) whose types are orderable and whose last column is unique/non-null; `primaryKey` non-empty selected columns; `overlap` optional duration bounded by `24h`; `outputFormat` must be `ndjson` in v1. |

`sourceIdentityHash` covers all non-secret fields that determine source
bounds, identity, or materialized layout: source type and all source fields
except secret values (secret reference names are included), and target
repository/branch/pathPrefix/manifestPath. Changing the source identity or
target requires an explicit checkpoint reset (section 4); changing only
`description`, `schedule`, `policy`, `limits`, or rotating secret values does
not.

### 3. Secrets and credentials

- Every credential or certificate field is an object
  `{ "secretRef": "<name>" }` naming an existing control-plane secret. Inline
  credential-like fields (`password`, `token`, `secretKey`, `value`,
  `connectionString` inline, etc.) are rejected at the schema layer with the
  project-definition `secret_value` diagnostic class.
- Secret values are read from the existing daemon secret store
  (`<state>/secrets/<name>.json`, 0700/0600, excluded from backups) in the
  daemon process at attempt start. They are never passed to pipeline
  containers, never embedded into the source specification archive, and
  never included in staging/commit records.
- Resolution is fail-closed: a missing or unreadable secret fails the run
  with `secret_missing`/`credentials_unavailable` before any source request
  or commit. Status exposes the secret name and last resolution outcome, not
  the value.
- Rotation is out of band (the control plane secret store is updated through
  the existing secret API/CLI; declaration files never hold values). The
  next attempt resolves the current value; an in-flight attempt uses the
  value resolved for that attempt. Changing the referenced secret *name* is a
  configuration update and changes `specHash`; rotating a value does not.
- Error messages, retry diagnostics, and redacted logs strip secret values,
  URL userinfo, and common credential assignment shapes. Tests use unique
  sentinel values and assert they never appear in API/CLI JSON, status, run
  records, commit messages, logs, or error envelopes.

### 4. Definition lifecycle, checkpoints, and reset rules

Connector records live under a new authoritative daemon state root
`<state>/connectors/` (declared through `internal/stateinventory`, included
in backups with secrets excluded, GC-protected, and never age-pruned for
definitions/checkpoints/active runs). Layout:

```text
connectors/
  <name>/
    definition.json                 current version, enabled/paused state
    versions/<version>.json         immutable declaration archives
    checkpoint.json                 authoritative current checkpoint reference
    manifests/<sha256>.json         immutable committed source manifests
    runs/<runId>.json               sync run records (active + bounded history)
    staging/<runId>/                rebuildable scratch (excluded from backup)
    lease.json                      active sync lease/heartbeat (transient)
```

Checkpoint document (`schemaVersion: 1`):

| Field | Meaning |
|---|---|
| `connector`, `definitionVersion`, `specHash`, `sourceIdentityHash` | Identity the checkpoint belongs to. |
| `sourceCheckpoint` | Opaque, versioned adapter checkpoint: S3 committed manifest digest and last complete scan watermark; PostgreSQL last committed `(cursor, tieBreaker)` tuple, schema fingerprint, and committed manifest digest. Values are canonical and typed, never interpolated into SQL. |
| `committedManifestDigest` | Digest of the immutable manifest describing exactly the source items represented by the target branch state (path, identity/version/etag, content digest, size; for tables: schema, columns, primary keys, shard digests). |
| `committedHead` | Target branch commit ID the checkpoint corresponds to, or `""` before first sync. |
| `lastRunId`, `updatedAt` | Last committed run and timestamp. |

Only one sync may be active per connector. A durable lease with owner and
heartbeat is acquired before work starts; startup treats an expired/own lease
on a `running` run as recoverable through the run journal. Scheduled and
manual runs for the same connector are serialized: concurrent requests return
`connector_busy` or attach to the active run according to the API contract.

`sourceIdentityHash` is enforced on every run. Updating a connector with a
changed source identity or target is rejected while a sync is active and
requires `sandman connector reset-checkpoint <name> --confirm` when idle.
Reset records the previous checkpoint digest in the connector audit/run
history, clears only checkpoint and committed-manifest references, leaves
prior commits/branches untouched, and starts the next sync from an explicit
full listing/full snapshot. A definition version update never silently
reinterprets an old cursor under a new query/bucket; an unknown checkpoint
schema version blocks the connector with `checkpoint_incompatible` until an
explicit reset or newer daemon.

Definition updates archive a new immutable version. An in-flight run is
frozen to the definition version, `specHash`, secret names, schedule policy,
and limits captured in its run journal at acceptance; updates affect future
runs only. Pausing stops new scheduled/manual admissions but lets the active
run finish or cancel cleanly; resuming restores scheduling from the next
slot. Deleting requires no active run and removes definition/checkpoint/run
history; produced commits and branches remain ordinary immutable Sandman
data.

### 5. Sync run journal and immutable revision protocol

Every attempt is a durable `ConnectorRun` (`schemaVersion: 1`) with a unique
`runId` (manual requests may supply an `idempotencyKey`; scheduled runs use
the deterministic slot key `connector:<name>:slot:<slotUnix>`). A run records
trigger, frozen definition version/spec hash, source identity, lease owner,
state, planned bounds, counts, target revision, error details, and
timestamps. No secret values and no source content are stored.

Stages and crash reconciliation:

1. **acquire/plan (`queued` → `planning`)** — acquire lease, write run
   record, resolve credentials, validate schema/checkpoint compatibility,
   establish the bounded source plan (S3: complete or resumable listing scan;
   PostgreSQL: snapshot/batch bounds). Planning scratch and listing scan
   cursors are resumable but never advance the committed checkpoint.
2. **stage (`staging`)** — stream source bytes into the content-addressed
   store/temp staging with size/digest verification, compute deterministic
   materialization and the full change set against the committed manifest.
   No branch is moved. A complete staged manifest (path → digest/size,
   delete set, post-run adapter checkpoint, target expected head) is written
   immutably and referenced from the run journal (`ready`). If staging fails,
   is cancelled, or crashes, staged blobs are unreferenced scratch; the retry
   re-plans/re-stages from the unchanged checkpoint.
3. **commit/publish (`committing`)** — the core creates a commit with
   provenance `{connector, connectorVersion, specHash, runId,
   sourceIdentityHash, sourceBounds, beforeCheckpointDigest,
   afterCheckpointDigest, manifestDigest, changeCounts}` (no secret values),
   finalizes it, and attaches it to `target.repository@target.branch` with a
   compare-and-swap against `expectedHead = previous committedHead` (or the
   existing initial head rules on first sync). Retries/duplicate publication
   are prevented by the durable run journal and existing publication delivery
   ledger keyed by `(repo, branch, commit)`.
4. **checkpoint (`checkpointed`)** — write the post-run checkpoint pointing at
   the published commit and manifest digest, then mark the run `succeeded`.

Recovery on daemon start (and before any new run for a connector) reconciles
the journal in order:

- `planning`/`staging` without a finished published commit: discard/rebuild
  staging scratch and retry from the same committed checkpoint; if the source
  is not snapshot-stable across the retry, re-plan and still publish from the
  unchanged checkpoint (no duplicate or skipped bounds because nothing was
  committed).
- `ready`/`committing` with a finished commit recorded in the journal that is
  reachable from the target branch: ensure publication delivery exists (the
  existing delivery ledger is idempotent), advance the checkpoint from the
  journal, and finish `succeeded`.
- A finished commit recorded in the journal but not yet on the branch while
  the branch head is still `expectedHead`: finish the branch move through the
  existing store/recovery journal primitives, then advance the checkpoint.
- Branch head moved outside the connector (`target_head_changed`): never
  force or rebase. Publish nothing further for that run, leave the checkpoint
  at the prior committed state, fail the run with `target_head_changed`, and
  require operator resolution. Orphan finished commits remain immutable
  history and are collectible only by normal unreferenced-blob GC after any
  configured grace; they are never attached later.
- Checkpoint written but run not marked succeeded: mark succeeded
  idempotently; the checkpoint is authoritative and matches the published
  commit/manifest. Checkpoint persistence failure after branch publication is
  retried from the journal; it never triggers a second commit.

Cancellation stops planning/staging before commit and settles `cancelled`
with the checkpoint unchanged. A cancellation received during commit
publication is recorded but publication completes or reconciles; it never
leaves an untracked branch move. A failed run increments
`consecutiveFailures` and pauses scheduling when the threshold is reached;
any successful run resets it.

### 6. Incremental bounds and idempotency by source

#### S3-compatible/MinIO

Operator contract: [s3-connector.md](../connectors/s3-connector.md). Checked-in
declaration fixtures and contract tests live under
`internal/connectors/testdata/s3` and `s3_contract_test.go`.

- A sync enumerates the configured bucket/prefix with bounded pagination
  (ListObjectsV2/ListObjectVersions continuation tokens; at most
  `limits.maxPages` pages, `maxObjects` keys, `maxBytes` bytes). Directory
  markers and non-matching include/exclude paths are ignored.
- **Snapshot identity:** with bucket versioning (`versioning: auto` detects,
  `required` fails if disabled), the staged item identity is the object's
  `VersionId` plus verified SHA-256 of the streamed bytes and size; the
  VersionId pins immutable object bytes for GET. With versioning disabled,
  ETag+size are change detectors only; GET results are verified against the
  planned ETag/size and a mismatch retries that object boundedly, failing the
  run without advancing the checkpoint if the object keeps changing. ETag is
  never trusted as a content digest.
- **Delta and deletes:** the committed manifest maps relative path →
  `{versionId?, etag, size, sha256}`. A changed/added object is downloaded
  and staged; unchanged digests are reused by content address. Deletes are
  detected only after a **complete** successful listing scan of the prefix:
  with `onDelete: delete`, missing paths become deterministic delete
  operations in the commit; with `onDelete: retain`, old files remain in the
  target and the manifest records source absence so the deletion is not
  reprocessed. A bounded/partial/failed scan stages nothing and commits
  nothing, so deletes can never be inferred from an incomplete listing.
  Pagination/listing scan progress may be persisted as resumable scratch
  across restarts, but the committed checkpoint does not move until a
  complete scan stages a consistent change set.
- **Bounds:** a sync stages at most `maxObjects` changed items and
  `maxBytes` new bytes into one commit; exceeding either fails
  `bounds_exceeded` with the checkpoint unchanged (operators narrow the
  prefix/patterns or raise limits within hard caps; v1 does not split one S3
  snapshot across commits because delete detection requires a complete
  listing).
- **Layout:** source paths are mapped to `target.pathPrefix/<relative-key>`
  after POSIX normalization; absolute paths, NUL, backslashes, `.`/`..`
  components, duplicate normalized paths, and case-colliding paths on
  case-insensitive targets are rejected. The commit manifest at
  `target.manifestPath` records source identity, item digests/sizes/versions,
  and change counts deterministically (sorted paths, canonical JSON, no
  timestamps) so unchanged trees have stable digests.
- **Idempotency:** retrying the same run/checkpoint with unchanged source
  produces no new commit (not even an empty commit) and marks the run
  succeeded with `changes: 0`; if changes were staged and commit not
  published, recovery publishes that same staged commit at most once.

#### PostgreSQL

Operator contract: [postgres-connector.md](../connectors/postgres-connector.md). Checked-in
declaration fixtures and contract tests live under
`internal/connectors/testdata/postgres` and `postgres_contract_test.go`.

- Connection uses the configured TLS mode (`verify-full` recommended;
  `disable` loopback-only in v1), bounded connect/statement timeouts, and a
  read-only transaction (`BEGIN TRANSACTION READ ONLY`).
  Superuser roles are refused unless explicitly allowed out of scope for v1:
  operators must use a least-privilege read-only role; the daemon still sets
  `statement_timeout`, row/byte limits, and executes only the configured
  single `SELECT`/`WITH` statement wrapped for keyset bounds/ordering.
- **Schema introspection:** before extraction the adapter inspects result
  column names/types and computes a schema fingerprint. The manifest stores
  the canonical schema. A fingerprint change blocks the run with
  `schema_changed` (no checkpoint move) until the connector/query or
  materialization mapping is explicitly updated and reconciled; it never
  silently reinterprets old cursor values under new types.
- **Cursor mode:** `query` must expose `orderBy` columns and `primaryKey`
  columns. Keyset bounds are parameterized (`WHERE (c1, c2, ...) > ($1, $2,
  ...) ORDER BY c1, c2, ... LIMIT $pageSize`); the last `orderBy` column must
  be unique and non-null so the order is total. Checkpoint stores the last
  committed tuple with typed canonical values (timestamps as UTC RFC3339Nano,
  numerics as canonical decimal strings, text/bytes as canonical strings).
  Each batch of at most `pageSize` rows (bounded by `maxRowsPerCommit` and
  `maxBytesPerCommit`) is materialized and committed before the cursor
  advances; a sync may publish multiple immutable commits (one per committed
  batch) and resumes from the last committed tuple after restart. The
  documented guarantee is at-least-once for append/update rows with
  monotonically increasing `(orderBy)` keys. Late rows inserted with an older
  key are not visible to a pure watermark; operators that have such writes
  configure `overlap` (a re-read window on the leading time/ordered column)
  and rely on primary-key-keyed materialization so repeated rows replace
  rather than duplicate. Cursor mode does not detect deletions.
- **Full mode:** pages through the entire ordered result inside one bounded
  read-only snapshot/attempt and compares with the committed manifest to
  produce adds/updates/deletes; it fails without checkpoint advance if it
  exceeds limits or the snapshot cannot be held across the bounded scan, so
  deletions/removals use this mode.
- **Materialization:** rows are canonical JSON objects (keys sorted, UTF-8,
  explicit nulls, canonical timestamps/numerics) as NDJSON with LF. The
  complete current table snapshot is partitioned deterministically into
  fixed shards by hash(primaryKey) (or sorted primary-key ranges for full
  scans), each shard sorted by primary key. A batch merges changed rows into
  affected shards, reuses unchanged shard content addresses, writes a
  deterministic `manifest.json` (schema, shard list, row counts, digests),
  deletes removed shards in full mode, and commits only changed blobs.
  Downstream readers consume the complete snapshot view; files are not
  append-only duplicates.
- **Idempotency:** row writes are keyed by `primaryKey`; reprocessing the
  same batch/overlap produces identical shards and no new commit. The cursor
  advances per committed batch, and the durable run journal prevents duplicate
  publication on restart.

### 7. Schedules, concurrency, and control surface

Schedules are durable: next slot time is stored on the connector record,
recomputed on restart, and uses deterministic slot identities so a restart or
duplicate tick cannot run one slot twice. Missed slots after downtime are
coalesced into at most one immediate sync for the latest due slot (checkpoint
semantics recover all data; historical slot runs are not replayed). An active
sync is never overlapped. Manual `run` accepts an optional idempotency key:
same key + same request returns the existing run/result; same key with a
different request returns `idempotency_conflict`; a new attempt after failure
uses a new key or `retryOf`.

CLI/API surface (JSON schema version 1, shared error envelope and exit-code
rules from [json-contracts.md](../reference/json-contracts.md)):

```sh
sandman connector validate <file> [--json]
sandman connector create <file> [--json]
sandman connector update <name> <file> [--json] [--idempotency-key <key>]
sandman connector list [--json]
sandman connector inspect <name> [--json]
sandman connector status <name> [--json]
sandman connector run <name> [--wait] [--timeout <d>] [--idempotency-key <key>] [--json]
sandman connector runs <name> [--limit <n>] [--json]
sandman connector pause|resume <name> [--json]
sandman connector reset-checkpoint <name> --confirm [--json]
sandman connector delete <name> [--json]
```

HTTP routes: `GET/POST /api/v1/connectors`,
`GET/PUT/DELETE /api/v1/connectors/{name}`,
`POST /api/v1/connectors/{name}/run`,
`GET /api/v1/connectors/{name}/runs`,
`GET /api/v1/connectors/{name}/runs/{runId}`,
`POST /api/v1/connectors/{name}/cancel`,
`POST /api/v1/connectors/{name}/pause|resume`,
`POST /api/v1/connectors/{name}/reset-checkpoint`.
Create/update/reset/run are idempotent under request keys as above; JSON
documents are deterministic, camelCase, versioned, and redacted.

`ConnectorStatus` includes: name, description, enabled/paused/resume state,
version/specHash, source type, target repo/branch/prefix (no secret values),
serialized schedule (mode/interval/cron/nextRunAt/lastSlot), active run ID
and phase, `state` (`idle`, `syncing`, `paused`, `blocked`, `error`,
`needs_reset`), last successful/failed run IDs and times, consecutive
failures, checkpoint summary (opaque cursor/watermark redacted to typed
metadata, committed manifest digest, committedHead, last change counts),
current committed revision/bytes/object or row counts, and a structured
blocked/error reason. `ConnectorRun` includes runId, trigger, frozen
definition version, state
(`queued`, `planning`, `staging`, `ready`, `committing`, `checkpointed`,
`succeeded`, `failed`, `cancelled`), attempts/retries, bounds (redacted),
counts (listed/unchanged/added/modified/deleted/rows/files/bytes), target
commit and branch head before/after, error `{code, message, retryable}`,
and timestamps. Run history retains active runs plus the newest 200 terminal
runs (old terminal evidence compacts; definitions/checkpoints/manifests
remain authoritative).

Observability:

- audit records for create/update/pause/resume/reset/delete/run mutations
  (no bodies or secret values);
- redacted JSONL connector logs per run (no object bodies, row content,
  credentials, or SQL result rows) bounded/rotated like daemon logs;
- metrics for sync attempts/results, duration, change counts, bytes, lag
  where known, consecutive failures, paused/blocked connectors, without
  high-cardinality bucket/query/path labels;
- `sandman doctor`/health surfaces blocked connectors, auth/secret failures,
  checkpoint incompatibility, repeated failures, and `needs_reset`; storage
  attribution reports connector staging/state under the new root.

Error codes:

| Code | Retryable | Meaning |
|---|---|---|
| `invalid_connector`, `unsupported_source_type` | no | Declaration validation failed. |
| `secret_missing`, `credentials_unavailable` | no (until secret fixed) | Referenced secret absent/unreadable or auth failed. |
| `auth_failed` | no | Source rejected credentials. |
| `source_unreachable`, `source_timeout`, `rate_limited` | yes | Transient transport/throttle failure within bounded retry. |
| `bounds_exceeded` | no | Listing/extraction exceeded configured/hard limits. |
| `source_changed`, `source_inconsistent` | yes (bounded retry) | Object bytes changed during staged read or snapshot unstable; no checkpoint advance. |
| `schema_changed`, `checkpoint_incompatible` | no | Schema/checkpoint mismatch; explicit update/reset required. |
| `target_head_changed` | no | Target branch moved unexpectedly; no force overwrite. |
| `commit_failed`, `persistence_failed` | yes/recover via journal | Journal decides resume vs retry; never duplicate commit. |
| `connector_busy`, `idempotency_conflict` | no | Concurrency/idempotency refusal. |

On failure the run settles with the error code, checkpoint unchanged,
`consecutiveFailures` incremented, and the connector remains eligible for
the next scheduled/manual run unless paused; retries within a run use
bounded exponential backoff with jitter and respect the run timeout.

### 8. First implementation plan

Shared core (`sandman-d7i` and follow-ups):

- `internal/connectors` (or equivalent isolated package): declaration
  parser/validator and immutable version archive, secret-reference
  resolution, schedule slot calculation, lease/run journal, staged manifest
  and diff engine, content-addressed staging via existing store primitives,
  commit provenance, branch CAS/publication through existing recovery
  journals, checkpoint/manifest persistence, reset/update rules, status/CLI
  API handlers and JSON contracts, metrics/audit/log redaction.
- Add the authoritative `connectors` root to `internal/stateinventory` and
  regenerate `docs/operations/state-ownership.md` through the documented sync command;
  do not hand-edit generated state docs. Add schema/migration registration
  and compatibility fixtures; unknown newer connector schemas/checkpoints
  are refused rather than rewritten.
- CLI/API routes, client package methods/types, JSON contract fixtures, and
  sentinel-secret redaction tests are part of `sandman-d7i`.

S3/MinIO (`sandman-ce1`, `sandman-1ev`, `sandman-cfy`):

1. Adapter with SigV4 signing, configurable endpoint/region/path-style,
   system/secret CA TLS, no cross-host credential forwarding on redirects,
   ListObjectsV2/ListObjectVersions pagination, streaming GET with size and
   digest verification, versioning detection, bounded retries/backoff, and
   fake-server/S3-compatible contract fixtures (no real AWS dependency).
2. Durable checkpoint/manifest codecs and staged diff engine; sync service
   with schedule admission, lease recovery, incremental add/change/delete
   commits, `onDelete` policies, empty-change no-op, bounds, target-conflict
   refusal, and exact crash points (after staging, after commit finish,
   after branch publication, after checkpoint write).
3. Integration tests against a fake/MinIO-compatible server create, update,
   delete, and restart mid-sync across multiple buckets/prefixes/versions;
   fixtures and operator docs cover bucket configuration, credentials,
   prefixes, schedules, checkpoints, reset, and limits.

PostgreSQL (`sandman-2s6`, `sandman-j1r`, `sandman-5qs`):

1. Adapter with connection string construction from config + secret refs,
   TLS modes, read-only transaction/session safety, statement/connect
   timeouts, SQLite-free fake pgwire or embedded PostgreSQL-compatible test
   server contract fixtures, schema introspection, read-only query
   validation, connection failure classification, and checkpoint codec tests.
2. Extraction/materialization: cursor keyset batching with typed checkpoint
   tuples, overlap/primary-key upsert semantics, full snapshot diff/delete,
   deterministic sharded NDJSON materialization, shard reuse, per-batch
   commits and cursor advancement, schema-change blocking, failure/restart
   idempotency integration tests for full and incremental modes.
3. Contract fixtures/docs cover configuration, secret references,
   schema/query mapping, checkpoints, bounds, and failure modes.

Later adapters (`sandman-otq`, `sandman-aiq`, `sandman-izo`,
`sandman-1fh`, `sandman-e1z`, `sandman-hca`) implement the extension points
below without changing the shared core, declaration schema semantics, or
commit/checkpoint protocol.

### 9. Extension points

The shared core owns definition/versioning, secret resolution, scheduling,
leases/run journal, staging/diff, branch CAS, publication/recovery, and
status. A source adapter is a compiled-in Go implementation registered by
source type name (no dynamically loaded plugins or user code in v1):

```go
// Package layout is illustrative; names are fixed by the implementation bead.
type Adapter interface {
    Type() string
    Validate(raw Config) (Spec, error)                 // strict schema
    SourceIdentity(spec Spec) (string, error)          // non-secret identity hash
    Plan(ctx context.Context, spec Spec, creds Credentials,
        prior Checkpoint, limits Limits) (Plan, error) // bounded, resumable
    Stage(ctx context.Context, spec Spec, creds Credentials,
        plan Plan, sink Stager) (StagedTree, error)    // stream to blobs/manifest
    CheckpointVersion() int
    DecodeCheckpoint(raw []byte) (Checkpoint, error)
    Capabilities() Capabilities
}
```

Capabilities declare deletion detection, version/immutable item identity,
resumable listing, snapshot consistency, incremental cursor/watermark
support, and schema introspection. Adapters receive narrow store/staging
interfaces, never the daemon, secret store values beyond the resolved
attempt credentials, or branch mutation functions; only the core commits and
advances checkpoints. New adapters supply source-specific config schema,
bounded planning/staging, deterministic materialization, checkpoint codec
with version, and contract/failure fixtures. Authentication differences
(AWS workload identity, GCS/Azure, Kafka SASL/TLS, HTTP bearer/ETag/Last-
Modified, Hugging Face revisions) belong to adapters; provider-specific
extension beyond S3-compatible bindings is tracked separately by
`sandman-e1z`/`sandman-hca`.

### 10. Compatibility, security, and limits

Compatibility:

- Connector config, API/CLI JSON, run records, and checkpoints are
  schema-versioned. Unknown versions are rejected explicitly; additive fields
  are ignored by readers within a version. Legacy/no connector records are
  absent, not migrated.
- Connector commits are ordinary commits with additive provenance fields.
  Existing input binding, replay (pinned commit/version/digest), backfill,
  quality, and promotion contracts are unchanged. Downstream publication uses
  the existing durable delivery ledger; a connector commit triggers
  downstream work at most once, and replays of jobs consuming it remain
  exact.
- The new authoritative `connectors` state root is added through the state
  inventory/migration framework, included in backups (excluding secrets and
  transient leases/staging), protected from GC/retention, and refuses unknown
  newer state. In-place downgrade to a binary that does not know the root is
  unsupported: restore a pre-upgrade backup or keep the newer binary.
  Older CLI/daemon versions without connector routes receive HTTP 404 and the
  client reports `UnsupportedFeatureError`/not-found rather than emulating a
  connector client-side.
- Secrets remain excluded from backup/restore; after restore, connector
  credentials must be recreated or verified before syncs run, and definition
  status surfaces missing secrets.

Security (extending the threat model's trusted-LAN, single-team boundary):

- Connector endpoints and credentials broaden the daemon's network and data
  access. Operators must review declarations; only control-plane operators
  who may create pipelines/promotions may manage connectors. Defaults reject
  plaintext HTTP/TLS-disabled connections except explicit loopback/opt-in,
  reject URL userinfo/credential query parameters, block redirects that
  would forward credentials to another origin, and refuse link-local/cloud
  metadata address ranges (`169.254.0.0/16`, `fe80::/10`, loopback except
  explicitly configured local MinIO) by default for S3/Postgres endpoints.
- PostgreSQL enforces read-only transactions, single-statement SELECT/WITH
  queries, parameterized bounds, statement timeouts, row/byte caps, and
  non-superuser roles. Database-side security remains the operator's
  responsibility: a granted query can read any row the role can see and that
  data becomes repository content readable by jobs/workers allowed by
  Sandman. Connector data is not a tenant boundary.
- S3 reads verify size/digest, cap object and total bytes, stream without
  whole-object buffering, reject invalid/normalization-colliding keys, and
  never write outside the configured target prefix.
- Secrets never cross into transforms, commit content, manifests, backups,
  logs, status, metrics, or error envelopes; sentinel tests pin redaction.
- Resource limits bound daemon memory/disk/CPU: per-run timeout, page,
  object/row, byte, query length, config size (256 KiB), path/prefix/pattern
  lengths (512 chars), max objects/rows per commit (hard caps 1,000,000
  objects/rows), max bytes per commit/run (hard cap 100 GiB), max retries 10,
  schedule minimum 1m. Staging temp is bounded and cleaned on settle/startup;
  quotas/disk-pressure pause admissions and fail staging cleanly without
  advancing checkpoints.

### 11. Rejected alternatives

- **Sync in a pipeline transform with credentials mounted.** Rejected because
  secrets reach job containers, checkpoint/commit ordering is not atomic,
  incremental bounds/deletes need daemon state, and concurrent/restart
  behavior cannot be guaranteed.
- **Track only a timestamp watermark.** Rejected for S3 because listing order
  is lexicographic and object modification/eventual consistency is not a
  total bound; for PostgreSQL it would silently miss late rows/deletes. The
  design uses committed source manifests and keyset bounds with explicit
  limits/overlap semantics.
- **Advance checkpoint before commit or trust ETags as content.** Rejected:
  crash or silent replacement would lose data or publish corrupt content.
- **Force/rebase the target branch on external movement.** Rejected because
  it destroys concurrent history; explicit `target_head_changed` failure and
  operator resolution preserve auditability.
- **Silently reinterpret checkpoint on definition update.** Rejected;
  source-identity changes require explicit reset or a new connector.
- **Run arbitrary user connector plugins in the daemon.** Rejected for v1
  security/isolation; adapters are compiled-in and audited.
- **Use pipeline jobs for sync and synthetic jobs for retries.** Rejected
  because connector sync is control-plane data movement with its own durable
  run/lease lifecycle, not a transform execution.

## Consequences and enforcement

- `sandman-d7i` implements the declaration schema, validation, secret
  references, control-plane state/API/CLI/status, and shared run/checkpoint
  scaffolding; `sandman-ce1`/`sandman-1ev` and `sandman-2s6`/`sandman-j1r`
  implement the two first adapters on the shared protocol;
  `sandman-cfy`/`sandman-5qs` add contract fixtures and operator docs.
- Tests pin: strict schema/secret rejection and sentinel redaction; version
  freeze on update; source-identity reset rules; checkpoint-commit crash
  points (stage/commit/publish/checkpoint) never duplicate/skip; S3
  versioned/unversioned add/change/delete and incomplete-scan safety;
  PostgreSQL cursor/full/overlap/schema-change and restart idempotency;
  target branch conflict no-force; schedule slot dedup, coalescing, pause,
  and cancel; downstream commit delivery exactly-once; unknown newer state
  refusal and backup/state-inventory sync.
