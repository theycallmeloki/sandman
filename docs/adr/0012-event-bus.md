# ADR 0012: Durable structured event bus with IDs, cursors, replay, retry, and delivery guarantees

- Status: Accepted (implemented: durable event emission at commit, job,
  quality, promotion, backfill, worker, and backup lifecycle boundaries;
  cursor reads/replay, SSE stream, durable subscriptions,
  webhook retry/dedup/dead-letter delivery, and Python/Go client iterators)
- Date: 2026-12-19
- Scope: Durable structured event bus with IDs, cursors, replay, retry, and
  delivery guarantees.
- Related: [`0004-dataset-promotion.md`](0004-dataset-promotion.md),
  [`0008-source-connectors.md`](0008-source-connectors.md),
  [`0011-dataset-contracts.md`](0011-dataset-contracts.md),
  [`0013-workspace-environments.md`](0013-workspace-environments.md),
  [`../notifications.md`](../reference/notifications.md),
  [`../promotion.md`](../guides/promotion.md),
  [`../dataset-analysis-contracts.md`](../reference/dataset-analysis-contracts.md),
  [`../state-ownership.md`](../operations/state-ownership.md),
  [`../events.md`](../reference/events.md),
  [`../security/sandman-threat-model.md`](../concepts/sandman-threat-model.md),
  [`event-bus.schema.json`](../event-bus.schema.json)

## Context

Sandman already emits operational signals, but each is a one-off adapter:

- The notifications subsystem (`notifications/`) persists config and an
  outbox for webhook/chat/email deliveries with deterministic event IDs,
  event-type filters, exponential retry, bounded dead records, and redaction.
  Event IDs are derived per source (`job:<jobId>:<state>`,
  `backup:<startedAt>:<status>`, `quota:<jobId>`, explicit test IDs), delivery
  state is capped at the newest 2000 records, and there is no cursor or
  replay for consumers.
- Publication delivery (`deliveries/`) is an authoritative ledger for pipeline
  triggering; per-subscriber delivery state and idempotency keys prevent
  duplicate jobs across crashes, retries, and promotions.
- `audit/mutations.jsonl` is a best-effort append-only mutation audit trail,
  not an event stream, and intentionally excludes bodies/headers/query
  strings.
- Watch/connector/backfill/job/promotion state changes are durable on disk,
  but external consumers (SDKs, CI systems, dashboards, incident tooling,
  another team's service) have no stable way to observe "what happened since
  cursor X", replay a window after an outage, or subscribe once and receive
  at-least-once deliveries with deduplication.
- The embedded dashboard and CLI poll; MCP uses an SSE transport for its own
  protocol; there is no user-facing event endpoint or durable subscription
  resource.

A general event bus is useful only if it does not become a second source of
truth for scheduling or a best-effort firehose that loses the events it
promises. This ADR defines one durable, append-only event log, deterministic
event identity, opaque cursors, bounded replay, at-least-once delivery with
retry/dedup/dead-letter handling, storage/retention, and explicit boundaries
with existing delivery and notification subsystems.

## Decision

### 1. One daemon-owned durable log; events describe durable transitions

The control plane owns a single append-only log per daemon state directory
(`logId` assigned at first creation; `epoch` increments on a destructive
state reset/restore where identity continuity must be broken). Every event is
a structured envelope validated by
[`event-bus.schema.json`](../event-bus.schema.json) (`schemaVersion: 1`).

Invariants:

- **Durability before acknowledgement.** An event is fsynced to a closed or
  active segment before the producer/API sees success and before any
  subscriber delivery is attempted. An event is never delivered from memory
  alone.
- **Deterministic identity for domain transitions.** Every v1 event has a
  deterministic ID derived from the transition identity, not from a clock or
  random value: `evt-` followed by the first 32 lowercase hex characters of
  `sha256("sandman-event" || NUL || type || NUL || typeVersion || NUL ||
  canonical(subject) || NUL || idempotencyKey)`. The producer supplies an
  `idempotencyKey` that is stable across retries/recovery for the same
  transition (for example `job:<jobId>:failure`, `promotion:<recordId>:
  completed`, `contract:<name>@<version>:<commit>:evaluated`). Re-emitting an
  existing ID returns the existing event (same `seq`/timestamps) without
  appending a duplicate. A 128-bit prefix is deliberate; the full
  `idempotencyKey` is retained in the dedupe index if collision resolution is
  ever needed, and a hash collision between different transition identities is
  refused rather than overwritten.
- **Ordered sequence.** `seq` is assigned at append under the bus lock as a
  1-based monotonically increasing integer, never reused within an epoch. It
  is the total order for replay and per-log cursors. `id` is stable across
  retries; `seq` is assigned exactly once.
- **Describe, do not drive.** The event bus is an integration/observation
  surface. Pipeline triggering, job dispatch, promotion CAS, quality
  quarantine, and connector checkpoint advancement remain governed by their
  existing authoritative journals (`deliveries/`, `transactions/`,
  `promotions/`, `spout/`, job/store state). A stalled, deleted, or
  misconfigured event subscriber must never block pipeline correctness, and
  the bus is never the only record of a domain transition.
- **Derived from durable state.** V1 event types are emitted after the
  authoritative state write completes and are reconcilable from durable state
  by a deterministic producer sweeper (for example scanning terminal jobs with
  no corresponding event dedupe key, or promotion records with no completion
  event). If the daemon crashes between the state write and event append, the
  sweeper re-emits with the same deterministic event ID on startup/periodic
  reconciliation. Events whose transition is not derivable from durable state
  are not in the v1 guarantee (see §9); ephemeral telemetry is excluded.
- **No secrets, ever.** Payloads carry IDs, counts, names, hashes, and links
  only. Secret values, authorization headers, cookies, request/response
  bodies, file contents, host paths, and raw log lines are forbidden. Event
  construction passes through the existing redaction/sanitization rules
  before framing/serialization; an oversized payload (> 256 KiB canonical
  JSON) is rejected as an internal error rather than truncated or silently
  dropped. Events reference rich artifacts by hash/path/link.

### 2. Event envelope and type registry

The envelope (`event-bus.schema.json`) carries:

| Field | Meaning |
| --- | --- |
| `schemaVersion` | Envelope schema version, `1`. |
| `id` | Deterministic event ID (`evt-<32 hex>`). |
| `seq` | Global per-epoch sequence (`>=1`). |
| `type`, `typeVersion` | Registered event type and payload generation (v1 starts at `1`). |
| `occurredAt`, `recordedAt` | UTC transition time and durable append time (RFC3339). |
| `workspace`, `environment` | Optional ownership scope under ADR 0013; omitted for legacy single-namespace state. |
| `subject` | Structured subject `{kind, id, repo?, branch?, commit?, pipeline?, jobId?, path?}`. |
| `actor` | Optional `{kind: system|operator|worker|connector|schedule, id?, principal?}`; never credentials. |
| `correlationId`, `causationId` | Optional operation correlation and causing-event references. |
| `data` | Type-specific bounded JSON object (<= 256 KiB canonical). |
| `links` | Optional `rel`/`href` links under `/api/v1/...`. |

Type compatibility rules:

- Types are dot-namespaced lowercase identifiers. The v1 registry below is the
  closed initial catalog; adding a new type is additive at `schemaVersion: 1`.
  Consumers **must** ignore unknown types and unknown payload fields.
- Payload field additions are additive and do **not** bump `typeVersion`;
  removing/renaming a field or changing semantics requires a new type (or
  `typeVersion` bump) and a documented migration window.
- The registry is readable at `GET /api/v1/events/types` as a deterministic
  schema document `{schemaVersion: 1, types: [{type, typeVersion, subjectKinds,
  fields, ...}]}`. The schema file's `eventTypeCatalog` mirrors the catalog
  name check.

Initial v1 event types (payload required fields shown; all are bounded and
redacted):

| Type | Subject | Required `data` fields | Triggering authoritative state |
| --- | --- | --- | --- |
| `commit.finished` | commit | `repo`, `branch?`, `commit`, `finished: true`, `empty` | Finished commit record |
| `branch.created` | branch | `repo`, `branch`, `head`, `created: bool` | Branch ref create |
| `branch.retargeted` | branch | `repo`, `branch`, `fromHead`, `toHead`, `reason?` | Branch CAS/retarget |
| `branch.deleted` | branch | `repo`, `branch`, `priorHead` | Branch ref delete |
| `tag.created` / `tag.updated` / `tag.deleted` | tag | `name`, optional `targetCommit`/`hash` | Tag store mutation |
| `job.queued` / `job.started` | job | `jobId`, `pipeline`, `inputCommits` | Job record transition |
| `job.success` / `job.failure` / `job.killed` / `job.skipped` | job | `jobId`, `pipeline`, `state`, `reason?`, `outputCommit?`, `datums` counts | Terminal job record |
| `pipeline.version.created` | pipeline | `pipeline`, `version`, `specHash`, `specCommit?` | Pipeline version archive |
| `pipeline.state.changed` | pipeline | `pipeline`, `state`, `stopped`, `reason?` | Pipeline record state |
| `quality.evaluated` | quality | `jobId`, `pipeline`, `outputCommit?`, `passed`, `quarantined`, `outcome`, `reportHash?`, `contract?` | Quality report/contract |
| `contract.applied` | contract | `name`, `version`, `hash` | Contract version apply |
| `contract.evaluated` | dataset | `contract: {name, version, hash}`, `revision`, `outcome`, `evaluationId` | Contract evaluation record |
| `dataset.drift.detected` | dataset | `contract`, `revision`, `baseline?`, `outcome`, `severity`, `findings` count, `evaluationId` | Drift evaluation opening report |
| `promotion.completed` | promotion | `promotionId`, `action`, `status`, `source?`, `destination`, `resultRevision?`, `branchMoved` | Promotion record terminal |
| `promotion.rolled_back` | promotion | `promotionId`, `destination`, `restoredRevision`, `priorHead` | Rollback record terminal |
| `connector.sync.completed` / `connector.sync.failed` | connector | `connector`, `status`, `commit?`, `reason?` | Connector sync record |
| `replication.sync.completed` / `replication.sync.failed` | replication | `linkId`, `sequence?`, `commits?`, `blobs?`, `bytes?`, `code?` | Replication link sync outcome |
| `replication.diverged` | replication | `linkId`, `code?` | Replica ref divergence/rewind stop |
| `replication.materialized` | replication | `importId`, `localRepo`, `localBranch`, `localCommit` | Local materialization sidecar |
| `backfill.created` / `backfill.started` / `backfill.completed` / `backfill.failed` / `backfill.cancelled` | backfill | `backfillId`, `status`, counts, `reason?` | Backfill record transition |
| `backup.success` / `backup.failure` | backup | `status`, `startedAt`, `artifact?`, `reason?` | Backup run record |
| `worker.registered` / `worker.drained` / `worker.undrained` / `worker.deregistered` | worker | `worker`, `status`, `labels?`, `cancelPolicy?`, `reason?`, counts | Host registry/drain transition |
| `quota.refused` | quota | `jobId?`, `pipeline?`, `scope`, `dimension`, `limit`, `usage`, `admission` | Quota admission refusal/queue decision |
| `disk_pressure.paused` / `disk_pressure.resumed` | node | `state`, `reason`, thresholds summary | Disk-pressure state transition |
| `notification.test` | notification | `eventType`, `reason?` | Explicit test enqueue |
| `event.subscription.created` / `deleted` / `expired` | event | `subscriptionId`, optional `reason` | Subscription state transition |
| `event.delivery.dead` | event | `subscriptionId`, `eventId`, `seq`, `attempts`, `lastStatus?`, `lastError?` | Delivery dead-letter transition |

Existing notifications event names (`job.success`, `job.failure`, `job.killed`,
`job.skipped`, `backup.success`, `backup.failure`, `quota.refused`,
`notification.test`) are preserved verbatim so existing filters and templates
continue to work. Payloads are additive supersets; the notifications adapter
projects fields onto its existing template variables (`ID`, `Type`,
`Timestamp`, `Pipeline`, `JobID`, `State`, `Reason`, `Fields`).

### 3. Durable cursors and replay policy

**Cursor encoding.** Cursors are opaque strings (`sme1_` + base64url of a
versioned claims object plus a checksum/MAC). Claims are
`{version: 1, logId, epoch, seq, filterHash?}`; `seq` is exclusive (a cursor
position N returns events with `seq > N`). Clients treat cursors as opaque and
persist them verbatim. A cursor is bound to the log identity and epoch:
cross-log, malformed, or wrong-epoch cursors fail explicitly
(`invalid_cursor` 400 / `cursor_epoch_mismatch` 409). Filtered reads: a cursor
with a `filterHash` requires the same filter parameters; changing filters
requires a fresh cursor (either from head/beginning or a previous cursor without
filter hash), because sequence positions are global and filtering after the
fact is safe but client-side assumptions about skipped sequences are not.

**Read API.** `GET /api/v1/events` accepts `cursor?`, `from?` (`beginning` |
`head` | `seq:<n>` | `event:<id>`), `types`, `subjects`, `repos`,
`pipelines`, `workspace`, `environment`, `limit` (default 100, max 1000),
and returns:

```json
{
  "schemaVersion": 1,
  "logId": "log-...",
  "epoch": 1,
  "headSeq": 42,
  "events": [],
  "nextCursor": "sme1_...",
  "hasMore": false,
  "retention": {
    "oldestSeq": 1,
    "headSeq": 42,
    "oldestRecordedAt": "2026-12-19T00:00:00Z",
    "oldestAvailableCursor": "sme1_..."
  }
}
```

When no cursor/from is provided the default is `from=head` (tail; a polling
client should first read `headSeq`/cursor or pass `from=beginning` explicitly
for initial sync). `nextCursor` is always returned and points just after the
last returned event (or current cursor when the page is empty). Pages are
ordered by ascending `seq`, bounded, and deterministic for a fixed log state.
Live streaming (`GET /api/v1/events/stream`, SSE) is a convenience over the
same log: events carry `id` and sequence, reconnect uses `Last-Event-ID` or
explicit `cursor`, and stream loss never changes durability—clients resume by
cursor and replay. SSE is not the delivery guarantee.

**Replay policy.**

- Replay is read-only and explicit: any retained `seq`/cursor can be replayed
  by `GET /api/v1/events?from=seq:<n>` or by resetting a subscription cursor
  via an explicit operation (§5). Reads never advance/rewind server state for
  stateless clients; each response returns a `nextCursor` the client persists.
- Replay is bounded by retention. If the requested cursor/seq precedes the
  oldest retained event, `GET /api/v1/events` and replay reset operations
  return HTTP 410 with `error.code: "cursor_expired"` and additive
  `oldestAvailableSeq`/`oldestAvailableCursor` fields in the error envelope;
  subscription inspection reports `state: "expired"` with the same metadata.
  It never silently skips retained events or starts over at head.
- Replay never mutates authoritative state, re-triggers pipelines, or
  re-applies promotions. It only reads the event log.
- Replay of events is idempotent for consumers; replaying a subset into a
  subscription delivery path creates at-least-once deliveries and duplicate
  suppression uses deterministic event ID/delivery idempotency keys (§5).
- Subscriptions have a separate durable `acknowledgedCursor`; stateless pull
  clients keep their own cursor/checkpoint. A subscription's replay reset is
  an audited explicit mutation with expected current cursor precondition so a
  stale admin cannot rewind a just-advanced consumer.
- `from=beginning` after retention starts at `oldestSeq` and reports a
  `truncatedReplay: true` notice if earlier events were pruned; it never
  fabricates pre-retention events.

### 4. Delivery semantics, retry, and deduplication

Two delivery modes share the same durable log:

1. **Pull (`delivery.mode: "pull"`)**: consumers call `GET /api/v1/events` with
   their cursor, or use the SDK's `Subscribe(...)` iterator which wraps the
   cursor and persists it in the application. Server-side subscriptions may
   still exist to track filters/retention protection; delivery success is
   client acknowledgement.
2. **Push (`delivery.mode: "webhook"`)**: the daemon claims events matching
   the subscription filter, posts JSON batches to `delivery.url` with
   `Content-Type: application/json`, optional `Authorization: Bearer
   <resolved secretRef>` (resolved at attempt time, never persisted), optional
   `X-Sandman-Signature: sha256=<HMAC-SHA256(secret, raw body)>` for payload
   integrity/authenticity, and idempotency headers/fields. A 2xx response
   acknowledges the batch; success advances the subscription's ack cursor only
   after the delivery state is durably recorded.
3. **Notifications adapter (`delivery.mode: "notification"`)**: the existing
   notifications subsystem consumes matching events through an internal
   subscription/adapter and retains its chat/email/template formatting and
   existing `notifications/` state semantics. See §7.

**Semantics.**

- **Producer → log:** effectively-once for a transition identity (duplicate
  emits return the existing event); crash recovery + reconciler covers the
  gap between state write and append. Consumers never observe a `seq` before
  the event is durable.
- **Log → subscriber:** **at-least-once**. Delivery attempts are durably
  recorded before sending and after completion; a crash after the receiver
  processes a request but before the ack is recorded causes redelivery.
  Receivers must be idempotent using the deterministic event `id` (and/or the
  delivery `idempotencyKey`) and should key side effects on it. Exactly-once
  external side effects are not claimed and cannot be provided without
  receiver cooperation.
- **Ordering:** per subscription, delivery is strictly ordered by `seq` in
  `ordering: "ordered"` mode (default): an event retry blocks later events
  for that subscription until it succeeds or is dead-lettered, preventing
  reordering. `ordering: "unordered"` with `maxParallelism` > 1 may deliver
  out of order but still guarantees each event at-least-once and no event is
  skipped; it is opt-in. The v1 dispatcher still performs HTTP attempts
  serially, so unordered mode removes head-of-line blocking rather than
  executing parallel requests; `maxParallelism` is validated and reserved.
  Different subscriptions are independent. Stateless pull consumers observe
  strict global `seq` order per page.
- **Filtering:** subscriptions store a filter hash and only claim matching
  events; skipped events are still recorded as skipped/not-applicable for
  cursor advancement (`state: "skipped"` or no delivery record plus advancing
  scan position), never blocking later matching events indefinitely.
- **Leases:** push delivery claims a subscription/batch with a lease
  (`leaseOwner`, `leaseExpiresAt`); lease renewal/long timeout is bounded
  (default 30s, max 5m). Expired leases are reclaimed by another worker (same
  daemon after restart or future multi-delivery worker); a fenced claim check
  prevents an old attempt from marking delivered after a new lease starts.
  Single-daemon v1 still persists lease fields for crash/restart idempotency
  and future horizontal delivery.
- **Retry:** exponential backoff from `retry.initialBackoff` (default 1s) to
  `retry.maxBackoff` (default 5m), max attempts default 8 (range 1..20).
  Retryable outcomes: network errors/timeouts, HTTP 408, 429 (respect bounded
  `Retry-After`), 5xx. Non-retryable 4xx (including 400/401/403/404/409/422)
  transition to `dead` immediately unless explicitly configured in
  `retryOnStatus` (v1 permits only 408/429/5xx in that list, and those are
  always retried anyway; other 4xx are terminal to avoid tight loops).
  Redirects are not followed for webhook
  delivery. `nextAttemptAt` is persisted and survives restart; a dead
  delivery retains structured, redacted diagnostics and can be manually
  retried/replayed by an operator with audit. Failure to deliver emits
  `event.delivery.dead` (deduplicated, so repeated checks do not spam).
- **Deduplication layers:**
  1. Event append dedupe by deterministic `id` (plus idempotency key index).
  2. Delivery dedupe: one active delivery per `(subscriptionId, eventId)` with
     idempotency key; claiming/acking checks state so a retried API request
     cannot create a second pending delivery for the same event/subscription.
  3. Subscription ack cursor advances monotonically; an event at or below
     `acknowledgedCursor` is never delivered again unless an explicit
     audited replay reset is requested.
  4. Notifications retains its existing deterministic event-ID dedupe when
     acting as an adapter, so legacy and bus-driven paths cannot double-send
     to the same integration.
- **Backpressure:** per-subscription pending bounds and per-event payload
  bounds prevent unbounded delivery state; if a subscription falls too far
  behind its retention floor it becomes `expired` with an explicit event and
  stored reason, rather than silently dropping events or consuming the disk.

### 5. Subscriptions, replay reset, and APIs

A subscription is a control-plane resource (strict JSON body, schema version 1):

```json
{
  "schemaVersion": 1,
  "name": "docs-pipeline-watch",
  "enabled": true,
  "workspace": "docs",
  "environment": "prod",
  "filter": {
    "types": ["promotion.completed", "dataset.drift.detected", "job.failure"],
    "subjects": ["promotion", "dataset", "job"],
    "repos": ["search-index"]
  },
  "delivery": {
    "mode": "webhook",
    "url": "https://hooks.example.invalid/sandman",
    "secretRef": "hook-token",
    "timeout": "10s",
    "ordering": "ordered",
    "batchSize": 100
  },
  "retry": {
    "maxAttempts": 8,
    "initialBackoff": "1s",
    "maxBackoff": "5m"
  },
  "retentionProtect": true
}
```

Validation follows existing notification rules: unknown fields rejected,
non-http(s) and embedded-credential URLs rejected, secret references only
(never values), bounded filter/attempts/delays, webhook requires URL and
pull requires none, `ordering=ordered` requires `maxParallelism` omitted or
1. IDs are server-assigned (`sub-...`) or derived from a safe name; creation
with `Idempotency-Key`/client key is idempotent.

Representative endpoints (all authenticated; workspace/RBAC scoping per ADR
0013; error envelope follows `json-contracts.md`):

| Endpoint | Purpose |
| --- | --- |
| `GET /api/v1/events` | Bounded replay/page read with opaque cursor, filters, retention metadata. |
| `GET /api/v1/events/stream` | Optional SSE tail; reconnect by cursor/`Last-Event-ID`. |
| `GET /api/v1/events/types` | Registry document (types, payload schema, subject kinds). |
| `GET /api/v1/events/log` | Log identity/epoch/head/oldest retained sequence/retention policy (read-only diagnostics). |
| `POST /api/v1/events/subscriptions` | Create subscription; optionally `from: "head"|"beginning"|cursor`. Default `head` for new push subscriptions unless explicit `beginning`; returning initial cursor. |
| `GET /api/v1/events/subscriptions` / `{id}` | List/inspect subscription state, cursor, delivery counters. |
| `PUT`/`DELETE /api/v1/events/subscriptions/{id}` | Update/delete (delete does not delete delivered history; pending deliveries follow explicit policy). |
| `POST /api/v1/events/subscriptions/{id}/ack` | Explicit pull/ordered ack with `{cursor}`; monotonic advance only, stale cursor is a no-op/conflict, never moves backward. |
| `POST /api/v1/events/subscriptions/{id}/replay` | Audited explicit reset to a retained cursor/seq with expected current cursor precondition, reason/actor; recorded in the subscription state and mutation audit trail (no extra v1 event type is required; disallow backward moves unless actor/reason are supplied). |
| `POST /api/v1/events/subscriptions/{id}/deliveries/{eventId}/retry` | Manual dead-letter retry; bounded attempts reset configurable. |
| `GET /api/v1/events/subscriptions/{id}/deliveries` | Bounded delivery history/diagnostics (redacted). |

CLI wrappers (design): `sandman events list|tail|types`, `sandman events
subscription create|list|show|ack|replay-reset|delete`, `sandman events
deliveries`; `--json` documents are schema-versioned and human output renders
the same values. SDK (Python/Go client): `ListEvents(cursor, filter, limit)`,
`Subscribe(...)` returning event iterator with checkpoint callbacks, and
subscription CRUD/ack/replay methods; all use the same HTTP contracts.

### 6. Storage and retention

New state root `events/` (to be declared through `internal/stateinventory`
when implemented; backups include authoritative state, reset wipes, GC
protects it):

```text
<state>/events/
  meta.json                 # logId, epoch, formatVersion, headSeq, retention policy
  segments/0000000000000001.jsonl
  segments/...              # immutable closed segments; active segment appended
  dedupe/<shard>.json       # derived id/idempotency-key -> seq index (rebuildable)
  subscriptions/<id>.json   # subscription config, ack cursor, lease/state
  deliveries/<id>.json      # per-event delivery records (retention-compacted)
  index/                    # derived segment/seq/time index (rebuildable)
```

- **Segment format:** each record is one canonical JSON envelope line framed by
  a length/checksum (or a segment header + per-line checksum); segment files
  are opened append-only with fsync on append/batch commit. Closed segments
  are immutable. On startup, a torn tail is detected by checksum/length;
  only an uncommitted torn record is truncated, and the producer/reconciler
  re-emits its deterministic event ID. A checksum mismatch in a closed
  segment is a hard integrity failure surfaced in `sandman doctor`/`check`
  (the log refuses further appends or flags unreadable range) rather than
  silently skipping records. Segment size/time limits (for example 64 MiB or
  1h) are bounded and configurable.
- **Derived indexes** (`dedupe/`, `index/`) are rebuildable from segments;
  missing/corrupt indexes trigger a bounded rebuild and never lose events.
- **Backups/restore:** `events/` is authoritative and included in backups
  with its metadata/segments/subscriptions/deliveries; restore preserves
  `logId`/`epoch`/sequences and reconciliation resumes deliveries with
  persisted `nextAttemptAt`/attempts. A reset (`sandman reset`) wipes the root
  and creates a new `logId`/epoch so old cursors fail explicitly.
- **Retention policy** (`retentionPolicy`, defaults configurable at daemon
  and per workspace/environment):
  - default `maxAge: 168h` (7d), `maxBytes: 1 GiB`, `maxEvents: 0`
    (disabled), `deliveryRetention: 168h`;
  - retention deletes only **closed** segments below the safe floor; never
    partial active segment; deletion advances `oldestSeq` and
    `oldestRecordedAt`;
  - `protectUnacked: true` (default) keeps the minimum acknowledged cursor
    floor of active subscriptions (those with `retentionProtect: true`)
    protected, but the floor is capped by `maxProtectedAge` (default 24h) so
    an abandoned subscriber cannot pin disk forever. When a subscription's
    cursor falls behind the retention floor (or its protected-age cap),
    the subscription transitions to `expired` with reason
    `cursor_expired`/`retention_exceeded` and emits
    `event.subscription.expired`; it does not silently reset to head;
  - dead/delivered delivery records older than `deliveryRetention` compact to
    bounded tombstones (id/subscription/event/seq/outcome) or are dropped when
    older than the delivery retention window, while pending/delivering/retryable
    records are never compacted; per-subscription terminal history is capped;
  - retention apply is safe/idempotent and reports counts/bytes; the retention
    planner exposes an `events_log` category and `events_deliveries` category
    (implementation updates the retention registry/ownership docs via their
    tooling);
  - workspace/environment retention settings (ADR 0013) may tighten or widen
    within daemon limits; effective policy is the most specific scope bounded
    by daemon maximums.
- **Eviction/backpressure:** if the event root hits storage pressure or
  retention caps, new event appends fail explicitly (`event_log_full` /
  pressure admission) rather than silently dropping; domain state writes must
  not be rolled back solely because an observability event could not append
  — they record a durable pending-emission gap that the reconciler retries,
  and health surfaces the backlog. Publication/trigger correctness never
  depends on the event log (see §7).

### 7. Integration boundaries

- **Publication delivery (`deliveries/`)**: remains the authoritative
  exactly-once-per-subscriber job-trigger ledger. Event bus can consume/emit
  `commit.finished`/`branch.retargeted`/`promotion.completed`, but job
  spawning and watcher triggers continue to use `deliveries/` with its
  existing idempotency. Replacing it with the event bus is explicitly out of
  scope for v1.
- **Notifications (`notifications/`)**: existing config/state and CLI/API
  remain compatible. In the target state, notifications consumes matching
  events through an internal `notification` subscription/adapter or dual-write
  bridge; its deterministic event-ID dedupe and per-integration delivery
  records prevent double delivery while legacy pending records drain. New
  webhook subscriptions belong to the event bus; chat/email templates remain
  in notifications. Migration is additive and can be feature-flagged;
  existing event types/filters remain valid.
- **Audit (`audit/mutations.jsonl`)**: remains a separate best-effort
  security mutation trail (never routed through the event bus; request bodies
  never enter events). Actor/principal metadata may inform event actors, but
  audit is not replayed as events.
- **Quality/contracts/promotion** (ADR 0011 and ADR 0004): emit after durable
  state/evidence writes using deterministic keys; events reference
  evaluation/promotion IDs and hashes, never embed large evidence documents
  or secrets.
- **Connectors/backfill/watch** (ADR 0008): emit sync/backfill lifecycle
  events; connector checkpoint ordering is unchanged and never depends on bus
  delivery.
- **Dashboard/CLI/SDK/MCP**: dashboard may poll event log/subscription status;
  CLI/SDK use the cursor APIs; MCP may expose read-only event tools later but
  is not a delivery guarantee. SSE stream is best-effort tailing over durable
  replay.
- **Workspace/RBAC** (ADR 0013): events carry optional workspace/environment;
  read/replay/subscription endpoints enforce workspace read/manage permissions,
  cross-workspace reads are denied, and subscription URLs/secretRefs are
  scoped to the workspace. Event subscriptions cannot subscribe to secrets.
- **Workers**: worker control/exec protocols are not event-bus clients in v1;
  worker lease/heartbeat traffic keeps its dedicated endpoints.

### 8. Retention, failure, and operator surfaces

`GET /api/v1/events/log` and health/doctor expose log id/epoch, head/oldest
sequence, segment counts/bytes, retention policy/protected floor, per-status
delivery counts (pending/delivering/delivered/dead) and expired subscriptions,
with bounded redacted error summaries. Alerts/metrics may add event backlog
and dead-delivery counts under ADR 0013 health scopes. Operators can inspect
deliveries and retry dead ones; replay reset is explicit and audited. An
unreadable closed segment is an integrity failure, not a silent gap.

### 9. Explicit non-goals and test matrix

Non-goals for v1: exactly-once external side effects; cross-daemon global
ordering/federation; using the bus as the pipeline trigger mechanism;
arbitrary user-defined event payload schemas or scripts; storing file content
or secrets in events; guaranteed delivery of ephemeral log/metrics telemetry.

Acceptance/test sketch:

- Envelope/type registry validation; deterministic ID/seq idempotency under
  concurrent/repeated emission and producer crash/restart reconciliation;
  torn-tail truncation vs closed-segment corruption; log epoch reset/cursor
  mismatch.
- Cursor exclusivity, filter binding, pagination bounds/ordering, replay from
  retained tail, explicit `cursor_expired` 410 with oldest metadata, default
  head vs explicit beginning behavior.
- Push delivery at-least-once across crash before/after receiver ack; lease
  reclaim/fencing; ordered vs unordered; retryable/non-retryable statuses,
  bounded Retry-After/backoff, dead-letter and manual retry; receiver dedupe by
  deterministic event ID.
- Redaction sentinel tests: secrets/headers/bodies/host paths never appear in
  events, delivery errors, status, or logs.
- Retention cap/age/floor/protected age, subscription expiration, delivery
  tombstone compaction, backup/restore preserving cursors, reset invalidating
  old cursors.
- Integration: notification dedupe during migration; promotion/quality/connector
  emissions reconcile from durable state; event bus backpressure never blocks
  publication delivery or job triggering; RBAC/workspace scoping.
