# HTTP API polling connector

Status: Stable — current HTTP API polling source connector operator contract;
source-only with bounded framing, retries, and durable high-water cursors;
qualification evidence is tracked separately in the registry.

Part of the [source connector documentation](README.md).

The `http` source connector polls a JSON HTTP API into immutable Sandman
revisions. It is a compiled-in adapter over the shared ADR 0008 control plane
(declarations, immutable versions, leases, run journals, checkpoints, branch
compare-and-swap, status, CLI, and HTTP API) and speaks HTTP directly with
strict schema validation, bounded response framing, pagination, conditional
requests (`ETag`/`Last-Modified`), incremental high-water cursors, bounded
retries/timeouts, and durable checkpoint/recovery. No API SDK or real network
access is required by tests. Declaration/checkpoint rules are defined in
[ADR 0008](../adr/0008-source-connectors.md); JSON response contracts are in
[json-contracts.md](../reference/json-contracts.md).

Checked-in fixtures under
[`internal/connectors/testdata/http`](../../internal/connectors/testdata/http)
are exercised by `TestHTTPContract*` and are the canonical examples:

- [`polling-snapshot.yaml`](../../internal/connectors/testdata/http/polling-snapshot.yaml)
  — bearer-authenticated Orders API with cursor pagination, JSON mapping,
  incremental `updated_at` cursor, interval schedule, retry policy, and limits.
- [`incremental.yaml`](../../internal/connectors/testdata/http/incremental.yaml)
  — `POST` Events API with header key authentication, page-number pagination,
  mapping, incremental cursor, cron schedule, and custom manifest path.
- [`defaults.yaml`](../../internal/connectors/testdata/http/defaults.yaml) —
  minimal declaration exercising documented schema defaults.
- [`invalid/`](../../internal/connectors/testdata/http/invalid) — rejected
  declarations used by contract tests (inline token/authorization header,
  missing/remote/userinfo/metadata URL, unknown/cross-source fields, bad auth
  header, missing cursor `nextPath`, bad JSON path, manifest collision,
  invalid limits/method, reserved header).

## Minimal declaration

```yaml
apiVersion: sandman.connectors/v1
kind: Connector
name: http-orders
source:
  type: http
  url: https://api.example.com/v1/orders
  method: GET
  headers:
    Accept: application/json
    X-Tenant: acme
  auth:
    type: bearer
    token:
      secretRef: http-api-token
  pagination:
    mode: cursor
    cursorParam: page_token
    sizeParam: limit
    pageSize: 50
    nextPath: meta.nextToken
  mapping:
    itemsPath: data.items
    idPath: id
    deletedPath: deleted
    fields:
      order_id: id
      updated_at: updated_at
      amount: payload.amount
  incremental:
    cursorPath: updated_at
    cursorParam: updated_since
    initialCursor: "2026-01-01T00:00:00Z"
  requestTimeout: 10s
  maxResponseBytes: 16MiB
target:
  repository: orders-raw
  branch: main
  pathPrefix: http
schedule:
  mode: interval
  interval: 5m
  jitter: 10s
policy:
  timeout: 5m
  retry:
    maxAttempts: 3
    initialBackoff: 100ms
    maxBackoff: 5s
  pauseAfterConsecutiveFailures: 3
limits:
  maxPages: 100
  maxObjects: 5000
  maxBytes: 64MiB
```

Create the referenced secret out of band, validate with `sandman connector
validate <file> --json`, then create with `sandman connector create <file>`
and run with `sandman connector run <name>`. `connector status`, `connector
runs`, and `connector inspect` expose only redacted state and secret outcomes.

## Configuration

`source` fields are strict; unknown or cross-source fields are rejected with
`unknown_field`. Literal credential fields are rejected with `secret_value`.

| Field | Required | Default | Contract |
|---|---|---|---|
| `url` | yes | — | Absolute `https://` API URL (optional path/query), or `http://` only for loopback/`localhost` with `allowInsecureHttp: true`. URL userinfo, fragments, sensitive query parameter names (`token`, `api_key`, `password`, `secret`, `signature`, etc.), link-local/unspecified/cloud-metadata hosts, whitespace, and control characters are refused. |
| `method` | no | `GET` | `GET` or `POST`. `POST` sends pagination/incremental parameters in the query string with an empty body. |
| `headers` | no | — | At most 64 static non-secret request headers as a string map. Header names/values must be valid HTTP syntax without control characters. Secret and connector-managed headers (`Authorization`, `Proxy-Authorization`, `Cookie`, `X-Api-Key`, `If-None-Match`, `If-Modified-Since`, `Host`, etc.) are rejected: use `auth` for credentials. |
| `allowInsecureHttp` | no | `false` | Permits plaintext `http://` only for loopback/`localhost` URLs; status records a warning. Remote URLs always require HTTPS. |
| `requestTimeout` | no | `30s` | Per-attempt request timeout, positive and at most `24h`. The run context and `policy.timeout` remain the outer bounds. |
| `maxResponseBytes` | no | `64MiB` | Per-response body bound, positive and at most the hard cap (`100GiB`). Checked against `Content-Length` and streamed bytes; exceeding fails `bounds_exceeded`. |
| `auth` | no | none | Secret-referenced authentication object; see [Authentication](#authentication). |
| `pagination` | no | `mode: none` | Bounded page/cursor/link pagination; see [Pagination](#pagination). |
| `mapping` | no | root array, `idPath: id` | Record selection and JSON field mapping; see [Mapping and materialization](#mapping-and-materialization). |
| `incremental` | no | — | High-water cursor polling; see [Incremental polling](#incremental-polling). |

### Authentication

Authentication values are always resolved from the daemon secret store and
never stored in declarations, checkpoints, manifests, status, run records, or
errors. Header injection characters (`\r`, `\n`, NUL) are rejected.

| `auth.type` | Required fields | Behavior |
|---|---|---|
| omitted / `none` | — | No authentication header. Other auth fields must be absent. |
| `bearer` | `token.secretRef` | Sends `Authorization: Bearer <secret>` on every request. |
| `basic` | `username`, `password.secretRef` | Sends standard HTTP Basic authentication (`username` is non-secret; password comes from the secret store). |
| `header` | `header`, `token.secretRef` | Sends the secret value in the named API-key header (for example `X-Api-Key`). `Authorization`, `Proxy-Authorization`, `Cookie`, `Host`, and framing headers are reserved and rejected as `auth.header`. |

Secret keys resolved for `http-token` are `token`, `apiKey`, `api_key`,
`accessToken`, `access_token`, `bearerToken`, `bearer_token`, `key`, `value`,
`secret`, or a sole unlisted usable key. `http-password` prefers `password`,
`passwd`, `value`, `secret`, `token`, or a sole unlisted key. Ambiguous or
empty secrets fail closed with `credentials_unavailable` before any request.
Changing only the secret value under the same secret name requires no
checkpoint reset; changing the secret reference name changes source identity
and requires `sandman connector reset-checkpoint <name> --confirm`.

Store and rotate values out of band, for example:

```sh
sandman secret create http-api-token - <<'EOF'
{"token": "<api-token-value>"}
EOF
sandman secret create http-password - <<'EOF'
{"password": "<api-password-value>"}
EOF
```

The preferred key is used when present; a secret with multiple unrelated keys
fails closed as `credentials_unavailable` instead of guessing. Re-running
`sandman secret create <name> ...` with the same name rotates the value without
changing the declaration or source identity; the next attempt resolves the new
value, while an in-flight attempt keeps the value it already resolved. Changing
the `secretRef` name requires a checkpoint reset before the declaration update
as described above.

Authentication blocks for the supported types:

```yaml
# Bearer token.
auth:
  type: bearer
  token:
    secretRef: http-api-token

# Basic auth: username is non-secret; password comes from the secret store.
auth:
  type: basic
  username: api-user
  password:
    secretRef: http-password

# API-key header auth (Authorization, Cookie, Host, and framing headers are
# reserved and rejected as auth.header).
auth:
  type: header
  header: X-Api-Key
  token:
    secretRef: orders-api-key

# Explicitly unauthenticated API (equivalent to omitting auth).
auth:
  type: none
```

`connector status` reports each referenced secret by name, field, and outcome
(`resolved`, `secret_missing`, or `credentials_unavailable`) and emits warnings
for unresolvable secrets and for `allowInsecureHttp: true`. A blocked connector
makes no source requests; runs fail closed with `secret_missing` or
`credentials_unavailable` before contacting the API.

### Pagination

| Field | Default | Contract |
|---|---|---|
| `mode` | `none` | `none` (single request), `page` (integer page query parameter), `cursor` (opaque next-token query parameter), or `link` (same-origin next URL from JSON or `Link: rel="next"`). |
| `pageParam` | `page` | Query parameter for `mode: page`. |
| `cursorParam` | `cursor` | Query parameter for `mode: cursor`. |
| `sizeParam` | `limit` for `page` | Optional query parameter carrying `pageSize` for `page`/`cursor`/`link` modes. |
| `pageSize` | `100` | `1..1000000`; also the page-mode stop threshold (a returned page shorter than `pageSize` ends the scan; a full page requests the next page). |
| `startPage` | `1` | First page for `mode: page` (`1..1000000`). |
| `nextPath` | — | JSON path locating the next cursor/link in the response body. Required for `mode: cursor`; optional for `mode: link` (falls back to the `Link: rel="next"` response header). |

Query parameter names must match `[A-Za-z0-9_.\-\[\]]+`. Pagination links must
stay on the configured origin and approved scheme, must not carry userinfo or
fragments, and must advance (a repeated/non-advancing cursor or link fails
`source_inconsistent`). Every page request counts toward `limits.maxPages`.
Pagination progress is checkpointed; see [Resumable pagination](#resumable-pagination).

Pagination examples:

```yaml
# Page-number pagination: starts at startPage, sends pageParam and sizeParam,
# and stops when a returned page is shorter than pageSize (a full page requests
# the next page). sizeParam defaults to limit in page mode.
pagination:
  mode: page
  pageParam: page
  startPage: 1
  sizeParam: per_page
  pageSize: 100

# Cursor pagination: nextPath locates the opaque next token in the response
# body; an empty/missing token ends the scan.
pagination:
  mode: cursor
  cursorParam: page_token
  sizeParam: limit
  pageSize: 100
  nextPath: meta.next_token

# Link pagination: nextPath is optional. Without it, the connector follows the
# standard Link response header rel="next" (relative or same-origin absolute).
pagination:
  mode: link
  sizeParam: per_page
  pageSize: 100
```

An example link response header is `Link:
<https://api.example.com/v1/orders?page=2>; rel="next"`. Relative links
resolve against the current page URL; a link that changes origin/scheme,
includes userinfo or a fragment, or does not advance fails `source_inconsistent`.

### Mapping and materialization

JSON paths use a bounded subset: an optional `$` root, dot-separated keys
(`data.items`), and non-negative array indexes (`$.pages[0].records`). Keys use
letters, digits, `_`, and `-`. Paths are at most 512 bytes and 32 segments.

| Field | Default | Contract |
|---|---|---|
| `itemsPath` | root | JSON path of the records array. When omitted, the response root must be an array. |
| `idPath` | `id` | JSON path of each record's stable non-empty scalar ID (string, number, or boolean). IDs are unique within a scan; duplicate IDs fail `source_inconsistent`. |
| `deletedPath` | — | Optional JSON path of a boolean (or `"true"`/`"false"` string) deletion marker. Deleted records remove the prior committed record and target file. |
| `fields` | — | Optional map of output JSON field name -> source JSON path (at most 64 fields). If omitted, the full source record is written; if present, every mapped path must exist. Output objects are encoded deterministically with sorted keys. |

Each record is written as a JSON file at
`target.pathPrefix/<record>.json`, where `<record>` is the ID when it matches
`[A-Za-z0-9][A-Za-z0-9._-]{0,127}`, otherwise `_<first 32 hex of SHA-256(ID)>.json`.
An empty object/array record is still encoded as valid JSON. Records are
materialized into one immutable commit plus a deterministic manifest at
`target.manifestPath` (default `.sandman/connector-manifest.json`). The
manifest records provider, source configuration fingerprint, sorted item
paths/IDs/SHA-256/sizes, and total bytes; it contains no timestamps or secret
values.

Target paths are validated as safe relative POSIX paths and must not collide
with the manifest path (including case-insensitive targets). Duplicate record
IDs, duplicate target paths, or a record mapping onto the manifest path fail
the run before any commit. The manifest path itself must not be inside
`target.pathPrefix`.

### Incremental polling

When `incremental.cursorPath` is configured, the connector sends the last
committed high-water cursor to the API as a query parameter on every poll
(including every page of a scan):

| Field | Default | Contract |
|---|---|---|
| `cursorPath` | — | JSON path of the scalar per-record cursor (for example `updated_at`). Every returned record must contain a non-empty scalar value at this path (at most 512 characters, no control characters). |
| `cursorParam` | `since` | Query parameter carrying the last committed cursor. Must differ from pagination query parameters. |
| `initialCursor` | — | Optional first-poll cursor sent before any checkpoint exists. |

The high-water cursor is the maximum observed value across returned records:
RFC 3339 timestamps are compared as instants, numeric strings as numbers, and
everything else lexicographically. With incremental cursor polling, records
returned by the API are merged into the prior committed manifest: untouched
prior records are retained, changed records are replaced, `deletedPath` records
remove prior records, and unchanged returned records are no-ops. Without
`cursorPath`, each successful poll is a complete snapshot: prior records not
present in the response are deleted from the target. A deletion marker for an
unknown record is ignored.

### Schedule, policy, and limits

- `schedule` supports `manual` (default), `interval` (`1m..30d`), and `cron`
  in UTC, with optional `jitter` as for every connector. Use
  `schedule.mode: interval` (for example `5m`) for polling cadence; manual
  runs remain available. Running while a previous run is active is refused
  (`connector_busy`).
- `policy.timeout` defaults to `30m` (positive, at most `24h`) and bounds the
  entire run, including all pages, retries, mapping, and publication. A manual
  run request may supply a shorter bounded `timeout`.
- `policy.retry.maxAttempts` is `1..10` (default `1`), with positive
  `initialBackoff` (default `1s`) and `maxBackoff` (default `1m`), and
  `initialBackoff <= maxBackoff`. Transport errors, `408`, `429`, and `5xx`
  responses retry with bounded exponential backoff. `429`/`503` `Retry-After`
  (seconds or HTTP date) is honored up to `maxBackoff` and the run timeout;
  `Retry-After` never raises the configured bounds. Non-retryable `401`/`403`,
  `404`, and other configuration/payload failures do not burn attempts.
- `limits.maxPages` bounds HTTP page requests (default `10000`).
  `limits.maxObjects` bounds fetched records and the final manifest item
  count (default `100000`). `limits.maxBytes` bounds cumulative response bytes
  per run and staged changed record bytes (default `10GiB`). Exceeding a limit
  fails `bounds_exceeded` without publishing, leaves the checkpoint unchanged,
  and discards resumable pagination scratch. `maxResponseBytes` separately
  bounds each response. All limits are positive and bounded by the hard daemon
  caps (`1,000,000` pages/objects, `100GiB`).

Retry and rate-limit tuning example:

```yaml
policy:
  timeout: 5m
  retry:
    maxAttempts: 4
    initialBackoff: 200ms
    maxBackoff: 30s
```

Each page request has its own `maxAttempts` budget bounded by the overall
`policy.timeout`. Retry delays grow exponentially from `initialBackoff`,
capped at `maxBackoff`; `Retry-After` on `429`/`503` (delta seconds or an HTTP
date) overrides the computed delay when larger, but never raises `maxBackoff`
or the run timeout. Malformed or past `Retry-After` values fall back to the
computed backoff. `401`/`403`, `400`/`404`/`405`/`422`, and other
non-retryable failures fail immediately without consuming further attempts.

## Conditional requests and durable checkpoints

The committed source checkpoint (`checkpoint.json` `sourceCheckpoint`)
contains only non-secret state: `provider: http`, schema version, source
configuration fingerprint, response `ETag` and `Last-Modified` validators,
incremental high-water cursor, complete-scan flag, committed manifest digest,
item count, and total bytes. Secret values never enter the checkpoint.

- On the first request of a fresh `GET` scan with a prior checkpoint that has
  `ETag` and/or `Last-Modified`, the connector sends `If-None-Match` and
  `If-Modified-Since`. A `304 Not Modified` response is a
  no-op: no commit is published, the run succeeds with
  `counts.unchanged` equal to the prior item count, and the checkpoint keeps
  the committed manifest/head while refreshing validators.
- A `200` response with a different body but identical materialized manifest
  and no file changes is also a no-op (no empty commit); the checkpoint still
  advances validators and cursor.
- Incremental requests always send the committed cursor on every page. A
  conditional `304` after an incremental poll is treated as no new changes.
- Failure never advances the checkpoint. The prior committed manifest/head
  stays authoritative until a new commit is finished and the control plane
  persists the returned checkpoint.

### Resumable pagination

For `page`, `cursor`, and `link` pagination, in-progress pagination is
persisted as rebuildable scratch under
`connectors/<name>/staging/http-scan-progress.json`. After each completed page
it records accumulated mapped records, next page/cursor/link position, page and
byte counts, first-page validators, and observed cursor, keyed by connector
name, source identity hash, configuration fingerprint, and the prior committed
manifest digest. On the next run (after a retryable failure, crash, or daemon
restart) compatible scratch resumes at the next page instead of re-fetching
completed pages. Scratch from a different source identity/config/prior
checkpoint, corrupt scratch, or over-bounds scratch is discarded and rebuilt.
Scratch is cleared after a complete scan and never advances the committed
checkpoint. `bounds_exceeded` failures clear scratch; other failures keep it
for resume.

### Commit, checkpoint, and recovery ordering

After a complete scan, mapped records are compared with the committed manifest
and the deterministic manifest is saved under
`connectors/<name>/manifests/<digest>.json`. The adapter then starts a commit
against the expected branch head (the committed checkpoint head, or the
current branch head for the first baseline), stages deletions, changed record
files, and the manifest, writes a durable pending hand-off journal under
staging, and finishes the commit with connector provenance. The shared control
plane then persists the checkpoint and marks the run `succeeded`.

If the daemon crashes after the commit finishes but before the checkpoint is
written, startup recovery (`Service.Recover`) adopts the finished pending
commit exactly once, verifies the manifest digest and target head, writes the
checkpoint, marks the run succeeded, and clears the pending journal. A pending
result whose commit did not finish or whose branch head moved is discarded and
the run settles `failed` without advancing the checkpoint. Stale active runs
from a dead process settle `failed`/`interrupted`. Recovery is idempotent.

### Target conflict and idempotency

- If another writer moves the target branch since the committed checkpoint or
  while opening/finishing the connector commit, the run fails
  `target_head_changed`, publishes nothing further, and leaves the prior
  checkpoint and branch head unchanged. There is no force overwrite.
- Unchanged source state produces no new commit and no additional file churn.
- Replaying a manual run request with the same `idempotencyKey` and identical
  connector spec/identity/trigger returns the existing run record without
  contacting the API or publishing again; reusing the key with a different
  request returns `idempotency_conflict`.
- A corrupt/missing committed manifest, wrong-provider/unknown checkpoint, or
  changed source configuration requires an explicit
  `sandman connector reset-checkpoint <name> --confirm`; status becomes
  `needs_reset`/`blocked` until reset.

## Failure modes and redaction

Runs settle with a structured error code, `retryable` flag, redacted message,
unchanged checkpoint on failure, and an incremented failure counter. Repeated
failures can auto-pause the connector per
`policy.pauseAfterConsecutiveFailures` (0 disables; resume explicitly).

| Code | Retryable | Typical cause and operator action |
|---|---|---|
| `invalid_connector`, `unsupported_source_type`, `secret_value`, `unknown_field`, `invalid_value`, `invalid_type`, `duplicate_field`, `syntax` | no | Declaration failed strict validation (inline credentials, unsafe URL/headers/auth, bad JSON path/pagination/mapping, manifest collision, bad schedule/limits/method). Fix the declaration; diagnostics name field/line and never echo rejected secret values. |
| `secret_missing`, `credentials_unavailable` | no until fixed | Referenced secret absent, empty/ambiguous, or contains control characters. Create/verify the secret; status reports names and outcomes and blocks before any request. |
| `auth_failed` | no | `401`/`403` from the API. Verify the secret value, auth type/header, and API permissions; auth failures are not retried. |
| `rate_limited` | yes | `429`; retries with bounded backoff honoring `Retry-After` up to `maxBackoff` and the run timeout. |
| `source_timeout`, `source_unreachable` | yes (redirect refusal non-retryable) | Transport/DNS/TLS failure, per-request timeout, `408`, `5xx`, dropped body, or refused cross-origin redirect. Check connectivity/endpoint and retry. |
| `source_inconsistent` | yes (bounded retry) | Malformed/trailing JSON, root not an array, missing `itemsPath`/`idPath`/cursor/mapped field, duplicate record ID, or invalid/cross-origin/non-advancing pagination cursor/link. Retry; inspect API behavior if persistent. |
| `bounds_exceeded` | no | Exceeded `maxPages`, `maxObjects`, `maxBytes`, or `maxResponseBytes`. Narrow the API query/mapping or raise limits within hard caps; failed scans publish nothing and clear pagination scratch. |
| `checkpoint_incompatible` | no | Corrupt/newer/wrong-provider checkpoint or committed manifest, source configuration mismatch, or path-layout mismatch. Inspect status; use checkpoint reset only for an intentional fresh baseline. |
| `target_head_changed` | no | Another writer moved the target branch. Reconcile externally; no force overwrite. |
| `cancelled` | no | Run cancellation or daemon shutdown. Retry from the unchanged checkpoint. |
| `persistence_failed`, `commit_failed` | yes / recover via journal | Store/manifest/checkpoint write failure or unexpected adapter failure. Resolve disk/state issues and retry; the pending journal prevents duplicate publication. |
| `interrupted` | yes | Stale active run settled after daemon restart. Checkpoint is unchanged; run again. |
| `connector_busy`, `connector_paused`, `idempotency_conflict` | no | Concurrent run, paused/auto-paused connector, or reused idempotency key with a different request. Wait/resume/use a new key. |

Security and redaction guarantees:

- Resolved auth values are substituted only into request headers; they never
  appear in declarations, checkpoints, manifests, status, run records, error
  messages, or logs. Error messages include status codes and sanitized
  transport detail only — response bodies, request headers, and full URLs are
  never echoed. Resolved values are also stripped from any error string before
  persistence (`Credentials.Redact`).
- Redirects are followed only within the same origin and approved scheme
  (`https`, or loopback `http` with `allowInsecureHttp`); cross-origin redirects
  are refused and never receive credentials.
- Static `headers` are persisted in the declaration and must not contain
  credentials; secret-shaped header names are rejected. Credentials belong in
  `auth`, with values stored out of band in the secret store.
- Response bodies and record content are bounded by `maxResponseBytes` and
  `limits`, and never written to status/run error records.

## Operator workflow

```sh
# 1. Store credentials out of band.
sandman secret create http-api-token

# 2. Validate and create the declaration.
sandman connector validate connectors/http-orders.yaml --json
sandman connector create connectors/http-orders.yaml

# 3. Run manually and inspect redacted status/checkpoint metadata.
sandman connector run http-orders
sandman connector status http-orders --json
sandman connector runs http-orders --json

# 4. Inspect the materialized records in the target revision.
sandman ls orders-raw@<targetCommit>

# 5. If a source configuration/checkpoint change requires a fresh baseline:
sandman connector reset-checkpoint http-orders --confirm
```

Tuning guidance: narrow the API query or `mapping.fields` first, then raise
`limits` within the hard caps. Choose `limits.maxBytes` larger than a normal
poll's cumulative response bytes and changed record bytes. For very large APIs,
prefer cursor/link pagination with incremental `cursorPath` so each poll only
returns changed records. `schedule.interval` controls polling cadence; the
connector stays serialized per name and will not overlap runs.

### Secret rotation and warnings

- To rotate a credential without changing source identity, recreate the
  secret under the same name with the new JSON value and run again. No
  checkpoint reset is needed; the checkpoint metadata stays valid and the next
  attempt resolves the new value.
- Changing the declared `secretRef` name changes source identity. With an
  existing checkpoint, `connector update` is refused with `needs_reset`; run
  `sandman connector reset-checkpoint <name> --confirm` before updating to
  start a fresh baseline.
- `connector status` warnings flag `allowInsecureHttp: true` and any secret
  that is not resolvable. A `blocked` connector never contacts the API; fix
  the secret or declaration before running.

### Troubleshooting quick reference

| Symptom | Likely cause | Action |
|---|---|---|
| `blocked` with `secret_missing` or `credentials_unavailable` | Referenced secret absent, empty/whitespace, ambiguous keys, or control characters in the value. | Store a usable value under a preferred key (see [Authentication](#authentication)); check `connector status --json`. No API request is made. |
| `auth_failed` (`401`/`403`), no retries | Wrong token/password/header, expired credential, or missing API permission. | Rotate the secret under the same name or fix `auth`; auth failures are never retried. |
| `rate_limited` or repeated `5xx`/timeouts | API throttling or transient outage; `Retry-After` larger than `maxBackoff`, or backoff too small. | Inspect delays, raise `policy.retry.maxAttempts`/`maxBackoff` within `policy.timeout`, widen `schedule.interval`, and verify `requestTimeout`. |
| `bounds_exceeded` | A page/response or cumulative `maxPages`/`maxObjects`/`maxBytes` bound tripped. | Use incremental `cursorPath` with cursor/link pagination, narrow `mapping.fields` or the API query, or raise `limits` within hard caps. Failed scans publish nothing and clear pagination scratch. |
| `source_inconsistent` on pagination | Repeated or non-advancing cursor, cross-origin/malformed next link, or changed JSON shape. | Verify `nextPath`, `Link` headers, and that the API advances tokens; inspect malformed/trailing JSON behavior. |
| `needs_reset` / `checkpoint_incompatible` | Source configuration, target layout, secret ref name, or manifest changed/corrupted. | Roll back the change or intentionally run `sandman connector reset-checkpoint <name> --confirm` for a fresh baseline. |
| `target_head_changed` | Another writer moved the target branch. | Reconcile the external commit; there is no force overwrite. |
| Status warning `allowInsecureHttp` | Plaintext HTTP permitted for loopback only. | Use `https://` outside local development; check status warnings after declaration changes. |

## Verification and limitations

Deterministic tests use in-process `httptest` fake HTTP servers (no real
network, DNS, credentials, or sleeps):

- Fixture/config/secret/identity/defaults and invalid-fixture diagnostics:
  `TestHTTPContractFixturesConfigurationSecretsAndDiagnostics`.
- Polling, cursor pagination, bearer/header/static headers, mapping, ETag/
  Last-Modified conditional `304`, incremental merge/delete/cursor, durable
  checkpoints across restart, and no-op idempotency:
  `TestHTTPContractPollingConditionalIncrementalPaginationAndRestart`.
- Resumable pagination after a mid-scan failure, pending-journal commit
  recovery, and stale-run interruption:
  `TestHTTPContractPaginationResumeAndCheckpointRecovery`.
- Bearer/basic/header auth, missing-secret fail-closed, `401` redaction,
  retry backoff, `Retry-After` rate-limit handling, malformed JSON, timeouts,
  `404` classification, and cross-origin redirect refusal:
  `TestHTTPContractAuthTypesRedactionRetriesAndFailures`.
- `maxPages`/`maxObjects`/`maxBytes`/`maxResponseBytes` bounds, duplicate IDs,
  manifest-path collisions, `target_head_changed`, idempotent run replay/
  conflict, corrupt-manifest reset, and fresh baseline:
  `TestHTTPContractLimitsTargetConflictsIdempotencyAndReset`.
- Link pagination, JSON array-index paths, cross-origin next-link refusal, and
  cumulative `maxBytes`: `TestHTTPContractLinkPaginationJSONPathAndMaxBytes`.
- Auth/secret lifecycle, key aliases, fail-closed secret outcomes and status
  warnings, secret rotation/reset, and declaration control-character/URL
  diagnostics: `TestHTTPContractAuthSecretLifecycleAndWarnings`.
- Cursor/page/none modes, repeated cursor, page `startPage`/size stop threshold,
  `Link` header pagination, resumable and corrupt page scratch, and multi-page
  `maxObjects`: `TestHTTPContractPaginationModesBoundsAndScratch`.
- Backoff cap, `Retry-After` HTTP-date, `408`/non-retryable status handling,
  per-request timeout, POST incremental pagination, and RFC 3339 instant cursor
  comparison: `TestHTTPContractRetriesBackoffRetryAfterAndIncremental`.

Run them with:

```sh
CGO_ENABLED=0 go test -count=1 -run '^TestHTTPContract' ./internal/connectors
```

Limitations: the fake servers exercise the configured HTTP JSON subset only;
they do not validate vendor-specific authentication schemes (OAuth flows,
signed requests, GraphQL), non-JSON payloads, or XML. The connector does not
send POST JSON request bodies or custom pagination headers other than the
standard `Link` response header; APIs requiring those should be adapted behind
a gateway or a future provider-specific adapter. Pagination scratch persists
mapped yet-uncommitted records for resumability and is excluded from
backup/restore like other connector staging state.
