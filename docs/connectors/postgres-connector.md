# PostgreSQL source connector

Status: Stable — current PostgreSQL source connector operator contract;
read-only extraction with durable checkpoints and documented limits;
qualification evidence is tracked separately in the registry.

Part of the [source connector documentation](README.md).

The `postgres` source connector extracts rows from a read-only SQL query and
materializes them as deterministic NDJSON snapshots in a Sandman repository
(ADR 0008, section 6). It is a compiled-in adapter: no external database
driver or user plugin is loaded, and the client speaks PostgreSQL protocol
3.0 directly with bounded framing, timeouts, and read-only transactions.

This document is the operator contract for configuration, secret references,
schema/query mapping, checkpoints, incremental and full extraction,
restart/recovery, and failure modes. Declaration schema and lifecycle rules
are defined in [ADR 0008](../adr/0008-source-connectors.md); JSON response
contracts are in [json-contracts.md](../reference/json-contracts.md).

Checked-in fixtures under
[`internal/connectors/testdata/postgres`](../../internal/connectors/testdata/postgres)
are exercised by `TestPostgresContract*` and are the canonical examples:

- [`cursor.yaml`](../../internal/connectors/testdata/postgres/cursor.yaml) —
  incremental keyset extraction with overlap and TLS verification.
- [`full.yaml`](../../internal/connectors/testdata/postgres/full.yaml) —
  complete snapshot extraction with add/update/delete detection.
- [`with-query.yaml`](../../internal/connectors/testdata/postgres/with-query.yaml)
  — `WITH` query and custom manifest path.
- [`invalid/`](../../internal/connectors/testdata/postgres/invalid) — rejected
  declarations used by contract tests (inline secret, multi-statement query,
  remote `sslMode: disable`, unselected `orderBy`, unknown field).

## Minimal declaration

```yaml
apiVersion: sandman.connectors/v1
kind: Connector
name: documents-postgres
source:
  type: postgres
  host: db.internal
  database: analytics
  sslMode: verify-full
  caCertSecretRef: pg-ca
  username: reporter
  password:
    secretRef: pg-password
  extraction:
    mode: cursor
    query: "SELECT id, updated_at, title, body FROM documents"
    orderBy: [updated_at, id]
    primaryKey: [id]
    overlap: 5m
target:
  repository: documents-raw
  branch: master
  pathPrefix: rows
```

Validate locally with `sandman connector validate <file> --json`, then create
with `sandman connector create <file>` and run with `sandman connector run
<name>`. `connector status`, `connector runs`, and `connector inspect` expose
only redacted state and secret outcomes.

## Configuration

`source` fields are strict; unknown or cross-source fields are rejected.

| Field | Required | Default | Contract |
|---|---|---|---|
| `host` | yes | — | Hostname or IP literal. Link-local/cloud metadata addresses are refused. |
| `port` | no | `5432` | Integer `1..65535`. |
| `database` | yes | — | Non-empty database name, at most 512 characters. |
| `sslMode` | no | `require` | One of `disable`, `require`, `verify-ca`, `verify-full`. `disable` is permitted only for loopback hosts/`localhost`; remote endpoints must use TLS. `verify-full` with a CA secret is recommended. |
| `caCertSecretRef` | no | — | Secret name for a PEM CA bundle; required when the server certificate is not in system roots. |
| `username` | yes | — | PostgreSQL role name. Use a least-privilege read-only role. |
| `password` | yes | — | Secret reference object `{secretRef: <name>}`. Inline credential values are rejected with `secret_value`. |
| `extraction` | yes | — | See below. |

### `source.extraction`

| Field | Required | Default | Contract |
|---|---|---|---|
| `mode` | no | `cursor` | `cursor` (incremental keyset) or `full` (snapshot diff with deletions). |
| `query` | yes | — | A single read-only `SELECT` or `WITH` statement, at most 16 KiB. Semicolon-separated multiple statements, DML/DDL, row-locking clauses, and transaction/control statements are rejected. |
| `orderBy` | cursor: yes | — | 1–4 selected column identifiers. The tuple must be unique and non-null (make the last column unique, e.g. `[updated_at, id]`). |
| `primaryKey` | cursor: yes; full: no | — | Selected column identifiers; cursor requires 1–32, full permits 0–32. In full mode an empty key uses every selected column as the row identity. |
| `overlap` | no | `0s` | Re-read window for cursor mode, `0s..24h`. Applies to a leading timestamp/date order column and never moves the checkpoint watermark backwards. |
| `pageSize` | no | `1000` | Rows fetched per page, `1..1000000`. |
| `maxRowsPerCommit` | no | `10000` | Rows materialized per commit/batch, `1..1000000`. |
| `maxBytesPerCommit` | no | `64MiB` | NDJSON bytes per commit/batch, `1..100GiB`. |
| `outputFormat` | no | `ndjson` | Must be `ndjson` in v1. |

### Policy, schedule, and limits

- `policy.timeout` defaults to `30m` (positive, at most `24h`) and bounds the
  statement timeout; the connect timeout is capped by it. The client also
  applies the configured `connect_timeout` and issues
  `statement_timeout`/read-only setup per connection.
- `policy.retry.maxAttempts` is `1..10` (default `1`) with positive
  `initialBackoff` (default `1s`) and `maxBackoff` (default `1m`);
  `initialBackoff <= maxBackoff`. Retries cover transient/unreachable errors
  within one run and are bounded by the run timeout.
- `limits.maxPages`, `limits.maxObjects` (rows), and `limits.maxBytes` bound
  each run; omitted values use the hard daemon caps (`1,000,000` pages/rows,
  `100 GiB`). Exceeding a limit fails the run with `bounds_exceeded` before
  an over-limit batch is committed.
- `schedule` supports `manual` (default), `interval` (`1m..30d`), and `cron`
  in UTC with optional jitter. Connector runs are serialized per connector;
  concurrent manual/scheduled admission returns `connector_busy`.

## Secret references and redaction

Only secret names appear in declarations, definitions, status, run records,
checkpoint metadata, manifests, logs, and errors:

- `source.password` resolves from a secret key named `password` (also
  `passwd`, `value`, `secret`, or `token`; a single unlisted key is used only
  when unambiguous).
- `source.caCertSecretRef` resolves from a secret key named `caCert` (also
  `ca_cert`, `certificate`, `cert`, `pem`, `value`, or `content`).

Create secret values out of band, for example `sandman secret create
pg-password -` with a JSON object on stdin. Rotating the referenced secret
name changes the declaration's `specHash` and `sourceIdentityHash`; rotate
the value under the same name for credential rollover without changing
identity.

`connector status` reports each referenced secret by name, field, and
outcome (`resolved`, `secret_missing`, or `credentials_unavailable`) and marks
the connector `blocked` when a secret cannot resolve. Runs fail closed with
`secret_missing` or `credentials_unavailable` before any source connection,
and missing/malformed CA PEM fails the same way. Resolved values are redacted
from connection strings (`PostgresRedactedDSN`), server errors, and run
errors; server error detail is never surfaced. Secrets remain excluded from
backup/restore and must be recreated or verified before syncs run after a
restore.

## Query and schema mapping

Before extraction the adapter opens a read-only session
(`SET SESSION CHARACTERISTICS AS TRANSACTION READ ONLY`), refuses superuser
roles, sets a UTC session/transaction timezone, and inspects the result
columns/types of the configured query. The query result is wrapped with
parameterized keyset bounds and ordering; cursor values are bound as typed
parameters and never interpolated into SQL.

- `orderBy` and `primaryKey` names must be selected by the query text and
  must resolve against the inspected result schema (table qualifiers and
  case-insensitive matches are accepted; exact names win; ambiguous or
  missing columns fail with `schema_changed`).
- The canonical schema document records ordered column name, wire type OID,
  type size, and type modifier; its SHA-256 fingerprint binds checkpoints and
  manifests to that result shape. Any change in column names, order, types,
  or query result shape blocks the run with `schema_changed` until the
  connector definition is updated/reset and reconciled. Old cursor tuples are
  never reinterpreted under a new schema.
- Values are canonicalized before materialization and checkpointing:
  booleans as `true`/`false`, integer/numeric decimals as canonical JSON
  numbers, timestamps as UTC RFC3339Nano, dates as `YYYY-MM-DD`, bytea as
  lowercase hex strings, text as UTF-8 JSON strings, and SQL `NULL` as
  explicit JSON `null`. Timestamp/date/numeric output is deterministic across
  server timezone/session settings.
- Result rows are written as canonical JSON objects (keys sorted, explicit
  nulls) in NDJSON with LF. The snapshot is partitioned into 16 deterministic
  shards under `target.pathPrefix` (`shards/shard-NN.ndjson`), sorted by
  primary key. The manifest at `target.manifestPath` (default
  `.sandman/connector-manifest.json`) lists schema, schema fingerprint,
  primary key, mode, shard paths/digests/sizes/row counts, and total rows and
  bytes; it contains no timestamps or secrets, so unchanged snapshots have
  stable digests. Manifest and shard paths must not collide.

## Extraction modes

### Cursor mode (incremental)

- The first run queries the ordered result without a cursor. Subsequent runs
  start after the last committed `orderBy` tuple; `overlap` rewinds the
  leading timestamp/date column (`>= $1`) to re-read late rows inside the
  window.
- Each bounded batch (at most `pageSize`, `maxRowsPerCommit`, and
  `maxBytesPerCommit`) is materialized, committed as an immutable repository
  commit, and only then is the durable checkpoint cursor advanced. A single
  run may publish multiple commits, one per committed batch, and downstream
  delivery runs for each new commit.
- Rows are upserted by `primaryKey`; reprocessing a row through overlap or a
  retried batch replaces it in its shard instead of duplicating. The
  guarantee is at-least-once for rows with monotonically increasing
  `orderBy` keys; late rows inserted with an older key are missed unless
  covered by `overlap`. **Cursor mode does not detect deletions.**
- Unchanged source pages produce no new commit (not even an empty commit);
  an initially empty result publishes an empty baseline snapshot and later
  rows append from that baseline.
- The result order must strictly advance and `orderBy` values must be
  non-null/comparable; otherwise the run fails with `source_inconsistent`
  without advancing past the committed data.

### Full mode (snapshot diff)

- Runs the entire ordered query inside one `REPEATABLE READ READ ONLY`
  snapshot, bounded by `maxRowsPerCommit`, `maxBytesPerCommit`, and run
  limits, then compares rows against the committed manifest by primary key to
  compute added, modified, unchanged, and deleted rows.
- Publishes one commit containing the complete current snapshot (shards and
  manifest), removes shard files that are no longer referenced, and never
  advances the checkpoint if the scan exceeds limits or fails. Use full mode
  when deletions/removals must be detected; unchanged snapshots are no-ops.
- A full snapshot cannot resume across a reconnected transaction: a mid-scan
  failure fails the attempt with the prior checkpoint and manifest intact.

## Checkpoints, reset, and restart/recovery

The durable connector checkpoint stores a provider-tagged, schema-versioned
PostgreSQL payload in `sourceCheckpoint`:

| Key | Meaning |
|---|---|
| `provider` | Always `postgres`; a checkpoint from another provider is refused. |
| `schemaVersion` | Codec version `1`; newer or unsupported versions fail closed. |
| `mode` | `cursor` or `full`; must match the current declaration. |
| `schemaFingerprint` | SHA-256 of the inspected canonical result schema. |
| `cursorColumns` / `cursorValues` | Last committed typed `orderBy` tuple JSON (cursor mode only; absent before the first committed batch or in full mode). |
| `committedManifestDigest` | SHA-256 of the canonical committed manifest. |
| `rowCount` | Committed snapshot row count. |

- Checkpoint/cursor validation failures return `checkpoint_incompatible`,
  mark the connector `needs_reset`, and require an explicit
  `sandman connector reset-checkpoint <name> --confirm` before running
  again. Changing extraction mode, `orderBy`, `primaryKey`, or a cursor's
  column list without reset is incompatible; changing source identity or
  target through `connector update` requires reset first while a checkpoint
  exists.
- The commit order is materialize/stage → publish immutable commit with
  branch head CAS → persist manifest/checkpoint → settle run. The adapter
  reuses the durable run journal to avoid duplicate publication on restart;
  no commit is published for a batch whose checkpoint cannot advance, and
  the checkpoint never points past committed data.
- A fresh daemon/service over the same state directory resumes from the
  durable checkpoint and committed manifest without losing or duplicating
  rows: cursor mode binds the stored tuple on its first query and only reads
  later rows; full mode diffs against the committed manifest. A run retried
  after a completed no-op or restart remains a no-op with no new commit.
- `connector reset-checkpoint --confirm` refuses while a run is active, clears
  the checkpoint and cached manifest/staging references, records the previous
  digest/head in reset history, and starts the next run as a fresh baseline
  on top of the current branch head. Produced commits are retained and no
  force/rebase is performed.

## Failure modes

Runs settle with a structured error code, `retryable` flag, redacted message,
unchanged checkpoint on failure, and an incremented failure counter. Repeated
failures can auto-pause the connector per
`policy.pauseAfterConsecutiveFailures`; transient retries back off with jitter
inside the run timeout.

| Code | Retryable | Typical cause and operator action |
|---|---|---|
| `invalid_connector`, `unsupported_source_type`, `secret_value`, `unknown_field` | no | Declaration failed strict validation (or inline secret). Fix the fixture/declaration; diagnostics name the field and line. |
| `secret_missing`, `credentials_unavailable` | no until fixed | Referenced secret absent/empty, CA PEM invalid, or password missing. Create/verify the secret; status reports the outcome by name. |
| `auth_failed` | no | Authentication/permission failure (`28xxx`, `42501`, superuser refusal). Fix role credentials or grant read-only access. |
| `source_unreachable`, `source_timeout` | yes | Connect/query transport failure, dropped connection, server shutdown, statement timeout (`57014`). Check network/TLS/role and retry or raise bounded timeout. |
| `source_inconsistent` | yes (bounded retry) | Unstable snapshot/lock conflict (`40001`/`40P01`/`55P03`), malformed protocol/value, non-advancing keyset order, null `orderBy`, duplicate primary key, or row/schema inconsistency. Retry; fix query ordering/key guarantees if persistent. |
| `schema_changed` | no | Result column names/types/order changed or query no longer resolves configured columns (`42P01`/`42703`/`42804`). Update the connector definition and reconcile/reset before continuing. |
| `checkpoint_incompatible` | no | Corrupt/unknown/newer checkpoint or manifest, provider/mode/cursor/schema mismatch. Inspect status and reset the checkpoint explicitly if a fresh baseline is intended. |
| `bounds_exceeded` | no | Exceeded page/row/byte/run/declaration limits. Narrow the query or raise limits within hard caps; failed batches commit nothing. |
| `target_head_changed` | no | Another writer moved the target branch since the checkpoint or during publication. Reconcile the external change (no force overwrite); reset only with an explicit fresh-baseline decision. |
| `cancelled` | no | Run cancellation or daemon shutdown. Resume later from the last committed batch. |
| `persistence_failed`, `commit_failed` | yes/recover via journal | Store/manifest/checkpoint write failure or unexpected adapter failure. Retry after resolving disk/state issues; run journal prevents duplicate publication. |
| `connector_busy`, `connector_paused`, `idempotency_conflict` | no | Concurrent run, paused connector, or reused idempotency key with a different request. Wait/resume/use a new key. |

## Verification and limits

Deterministic tests use an in-process fake PostgreSQL protocol server (no
real external database, Docker, or network access):

- Fixture/config/secret/query/checkpoint contracts:
  `CGO_ENABLED=0 go test -count=1 -run '^TestPostgresContract' ./internal/connectors`.
- Client protocol, TLS/auth, read-only safety, typed values, retries, and
  failure classification: `go test -count=1 ./internal/connectors`.
- Adapter cursor/full/overlap/schema-change/restart idempotency and bounds:
  `TestPostgresAdapter*` in `internal/connectors/postgres_adapter_test.go`.
- Real daemon HTTP API extraction, incremental/full revisions, restart, and
  failure-mode/reset recovery: `TestConnectorPostgresAPI*` in
  `connectors_postgres_integration_test.go`.

Limitations: the fake server exercises protocol framing and configured rows,
not a specific PostgreSQL release or extension; database-side row-level
security, superuser/role grants, and network/TLS termination remain the
operator's responsibility. Cursor mode does not detect deletes; use full mode.
This connector is qualified at the deterministic/integration boundary and has
no recorded clean-environment operator baseline or release signoff (L5/L6).
