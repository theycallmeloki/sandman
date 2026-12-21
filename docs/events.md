# Durable events, subscriptions, and streaming

Sandman's durable structured event bus (ADR 0012) exposes the append-only
event log through cursor-based reads, an SSE tail stream, and durable
webhook/pull subscriptions. Events are emitted after authoritative domain
writes and are an observation surface: a stalled or failing subscriber never
blocks jobs, promotion, or publication correctness.

## Reading events and cursors

`GET /api/v1/events` returns a bounded page ordered by ascending `seq`:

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
    "oldestRecordedAt": "2026-12-21T00:00:00Z",
    "oldestAvailableCursor": "sme1_..."
  }
}
```

Query parameters:

| Parameter | Meaning |
| --- | --- |
| `cursor` | Opaque exclusive cursor; returns events with `seq` greater than the cursor position. |
| `from` | `head` (default), `beginning`, `seq:<n>`, or `event:<id>` (all exclusive). |
| `types` | Comma-separated event types with `prefix.*`, `*.suffix`, and `*` wildcards. |
| `subjects` | Comma-separated subject kinds (`job`, `commit`, `promotion`, …). |
| `repos`, `pipelines` | Comma-separated subject repo/pipeline filters. |
| `workspace`, `environment` | Optional ownership scope filters. |
| `limit` | Page size, default 100, max 1000. |

Cursors are opaque strings (`sme1_...`) bound to the log identity, epoch,
exclusive sequence, and any filter hash. Clients persist `nextCursor` verbatim
and must not parse it. Errors are explicit:

| Status | `code` | Meaning |
| --- | --- | --- |
| 400 | `invalid_cursor` | Malformed/tampered cursor, cross-log cursor, or a cursor bound to a different filter. |
| 409 | `cursor_epoch_mismatch` | Cursor came from a different log epoch (reset/restore). |
| 410 | `cursor_expired` | Requested position precedes retained history; additive fields `oldestAvailableSeq` and `oldestAvailableCursor` identify the floor. |

`from=beginning` starts at the retained floor and reports
`truncatedReplay: true` when earlier events were pruned. Reads never mutate
domain state or advance server cursors.

## SSE tail

`GET /api/v1/events/stream` serves `text/event-stream` over the same durable
log. Each frame carries `id: <eventId>`, `event: <type>`, and `data: <event
envelope JSON>`. Reconnect with `Last-Event-ID` (an event id, opaque cursor,
or numeric sequence) or an explicit `cursor` query parameter; resume is
exclusive so reconnects neither skip nor duplicate durable events. Filter and
limit query parameters match `GET /api/v1/events`. Keepalive comments are
emitted every 15 seconds. SSE is a convenience tail, not a delivery
guarantee; durable replay is the recovery path.

## Subscription resources

Subscriptions are durable control-plane resources with strict JSON validation,
filtering, cursor acknowledgement, audited replay reset, and delivery state.

```json
{
  "schemaVersion": 1,
  "name": "docs-pipeline-watch",
  "enabled": true,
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

Delivery modes are `webhook` (push), `pull` (cursor acknowledgement), and
`notification` (existing notification adapter state). Webhook URLs must be
`http(s)` without embedded credentials; bearer tokens are resolved from
`secretRef` at attempt time and are never persisted or placed in event
payloads. `ordering: "ordered"` (default) blocks later events for a
subscription behind a retrying event until it succeeds or is dead-lettered;
`unordered` may opt into `maxParallelism` up to 64. Limits: `retry.maxAttempts`
1..20, `batchSize` 1..1000, `timeout` up to 5m.

Endpoints:

| Endpoint | Purpose |
| --- | --- |
| `GET /api/v1/events/types` | Deterministic registry of v1 event types, subject kinds, and required fields. |
| `GET /api/v1/events/log` | Log identity/epoch/head/oldest retained sequence, segment stats, retention policy, delivery counts, expired subscription count. |
| `POST /api/v1/events/subscriptions` | Create a subscription. Supports `Idempotency-Key` (or `idempotencyKey`) and `from: head\|beginning\|seq:<n>` / `cursor`; default is `head`. |
| `GET /api/v1/events/subscriptions` / `{id}` | List/inspect subscriptions, cursor, state, and delivery counters. |
| `PUT /api/v1/events/subscriptions/{id}` | Update configuration; server-owned id/cursor/state/timestamps are rejected. |
| `DELETE /api/v1/events/subscriptions/{id}` | Delete; pending deliveries become `skipped`, history is retained. |
| `POST /api/v1/events/subscriptions/{id}/ack` | Monotonic cursor advance `{cursor}` for pull consumers; stale cursors are a no-op. |
| `POST /api/v1/events/subscriptions/{id}/replay` | Explicit audited reset to `cursor`, `seq`, or `from` with optional `expectedCursor`; backward moves require `actor` and `reason`. Recorded in the subscription state and mutation audit trail. |
| `GET /api/v1/events/subscriptions/{id}/deliveries` | Bounded, redacted delivery history and counts. |
| `POST /api/v1/events/subscriptions/{id}/deliveries/{eventId}/retry` | Reset a dead delivery for bounded manual retry (`maxAttempts` optional 1..20). |

Subscription lifecycle transitions emit `event.subscription.created`,
`event.subscription.deleted`, and `event.subscription.expired`; dead-lettered
deliveries emit a deduplicated `event.delivery.dead`.

## Webhook delivery semantics

Webhook requests are `POST`ed with `Content-Type: application/json`:

```json
{
  "schemaVersion": 1,
  "subscriptionId": "sub-...",
  "idempotencyKey": "sub-...:evt-...",
  "events": [ { "schemaVersion": 1, "id": "evt-...", "seq": 7, "...": "..." } ]
}
```

Headers include `Idempotency-Key`, `X-Sandman-Subscription-Id`, and (for a
single event) `X-Sandman-Event-Id`, plus `Authorization: Bearer <resolved
secretRef>` when configured. Delivery is at-least-once: the attempt state is
durably claimed before sending and recorded after completion, so a crash
after receiver processing can redeliver the same batch with the same
idempotency key. Receivers must deduplicate on deterministic event `id` and/or
`Idempotency-Key`.

Retryable outcomes are network errors/timeouts, HTTP 408, 429 (bounded
`Retry-After`), and 5xx. Other 4xx responses dead-letter immediately unless
listed in `retry.retryOnStatus` (408/429/5xx only). Exponential backoff runs
from `initialBackoff` to `maxBackoff`; `nextAttemptAt` survives restart.
Redirects are not followed. Delivery errors and dead events are redacted; a
resolved secret value never appears in persisted state, event payloads, or
error text.

## Python SDK

The typed SDK exposes `client.events`:

```python
from sandman import EventFilter, Sandman

with Sandman("127.0.0.1:4242") as client:
    page = client.events.list(from_="beginning", types=["job.*"], limit=100)
    for event in page.events:
        print(event.seq, event.type, event.id)

    checkpoints = []
    for event in client.events.subscribe(
        from_="beginning",
        types=["job.*"],
        on_checkpoint=checkpoints.append,   # persist this cursor in your app
    ):
        handle(event)

    # Resume after an outage from the persisted cursor; follow=True tails.
    for event in client.events.subscribe(cursor=checkpoints[-1], follow=True):
        handle(event)

    # SSE iterator with Last-Event-ID reconnection for live tails.
    for event in client.events.stream(
        from_="beginning", types=["job.*"], reconnect=True
    ):
        handle(event)
```

Subscription methods mirror the HTTP resource: `create_subscription`,
`list_subscriptions`, `get_subscription`, `update_subscription`,
`delete_subscription`, `ack_subscription`, `replay_subscription`,
`deliveries`, and `retry_delivery`. Async clients expose the same namespace
through `AsyncSandman.events`.

## CLI

```sh
sandman events list --from beginning --types 'job.*' --limit 100 --json
sandman events tail --cursor "$CURSOR" --json
sandman events types --json
sandman events log --json
sandman events subscription create --file sub.json --idempotency-key watch-v1 --json
sandman events subscription list --json
sandman events subscription show sub-... --json
sandman events subscription ack sub-... --cursor "$CURSOR" --json
sandman events subscription replay-reset sub-... --cursor "$CURSOR" --expected-cursor "$CURRENT" --actor ops --reason backfill --json
sandman events subscription delete sub-... --json
sandman events deliveries sub-... --limit 50 --json
sandman events retry-delivery sub-... evt-... --max-attempts 3
```

`--json` documents are schema-versioned and use the same wire shapes as the
HTTP API.

## State and retention

Event state lives under `<state>/events/`: `meta.json`, append-only
`segments/`, rebuildable `dedupe/index.json`, `subscriptions/<id>.json`, and
`deliveries/<id>.json`. Backups include the root; reset wipes it and starts a
new `logId`/epoch so old cursors fail with `cursor_epoch_mismatch`. Expired
subscriptions are marked `state: "expired"` with retention metadata rather
than silently resetting to head. See
[`state-ownership.md`](state-ownership.md#daemon-owned-state) and
[ADR 0012](adr/0012-event-bus.md).
