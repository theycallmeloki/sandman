# Durable events, subscriptions, and streaming

Status: Stable — current durable event bus, cursor, replay, SSE, and subscription delivery contract.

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
and must not parse it. A cursor carries a tamper-evident checksum bound to the
log identity; it detects modification but is not an authorization credential
(all endpoints still require daemon authentication). A cursor minted by a
filtered read is bound to the canonical filter (types, subjects, repos,
pipelines, workspace, environment) and rejected under a different filter; an
unbound cursor (default/unfiltered read, `from=...`, or subscription initial
cursor) may be used with any filter. Errors are explicit:

| Status | `code` | Meaning |
| --- | --- | --- |
| 400 | `invalid_cursor` | Malformed/tampered cursor, cross-log cursor, or a cursor bound to a different filter. |
| 409 | `cursor_epoch_mismatch` | Cursor came from a different log epoch (reset/restore). |
| 410 | `cursor_expired` | Requested position precedes retained history; additive fields `oldestAvailableSeq` and `oldestAvailableCursor` identify the floor. |
| 400 | `invalid_cursor` | `from=event:<id>` names an event that is not retained. |

`from=beginning` starts at the retained floor and reports
`truncatedReplay: true` when earlier events were pruned. Reads never mutate
domain state or advance server cursors.

## SSE tail

`GET /api/v1/events/stream` serves `text/event-stream` over the same durable
log. Each frame carries `id: <eventId>`, `event: <type>`, and `data: <event
envelope JSON>`. Reconnect with `Last-Event-ID` (an event id, opaque cursor,
or numeric sequence) or an explicit `cursor` query parameter; resume is
exclusive so reconnects neither skip nor duplicate durable events. Query
`cursor`/`from` take precedence when supplied; otherwise `Last-Event-ID` is
used. Malformed or unknown resume positions fail with `400 invalid_cursor`
before the stream switches protocols, and a cursor that becomes invalid or
expired while streaming emits an `event: error` frame (JSON `code`,
`oldestAvailableSeq`/`oldestAvailableCursor` when expired) and closes. Filter
and limit query parameters match `GET /api/v1/events`. Keepalive comments are
emitted every 15 seconds. SSE is a convenience tail, not a delivery
guarantee; durable replay is the recovery path. The Go client's
`StreamEvents` reconnect loop uses `Last-Event-ID` and drops a stale initial
`from`/`cursor` query on reconnect, so automatic reconnects do not replay
already-delivered events.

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
`notification` (configuration record only in v1; actual notifications are
still configured/delivered by the notifications subsystem, not by the event
delivery worker). Webhook URLs must be `http(s)` without embedded credentials;
bearer/signing material is resolved from `secretRef` at attempt time and is
never persisted or placed in event payloads. `ordering: "ordered"` (default)
blocks later events for a subscription behind a retrying event until it
succeeds or is dead-lettered; `unordered` skips a retrying event so later
matching events can be delivered while it waits for retry (the v1 dispatcher
still performs one HTTP attempt at a time; `maxParallelism` is validated
1..64 and reserved). Limits: `retry.maxAttempts` 1..20, `initialBackoff`/`maxBackoff`
positive with `maxBackoff >= initialBackoff`, `batchSize` 1..1000, `timeout`
1ms..5m, `maxParallelism` 1..64 (must be omitted or 1 with `ordering:
"ordered"`), `retryOnStatus` up to 64 unique 408/429/5xx values, URL ≤2048, `secretRef`
matching `[A-Za-z0-9][A-Za-z0-9._-]{0,127}`, name ≤256, description ≤1024,
workspace/environment ≤128, filter types ≤128, subjects ≤32, repos/pipelines
≤128.

Updating a subscription's filter or workspace/environment scope rebinds the
stored cursor to the new filter hash while preserving its sequence position;
historical events are not newly matched retroactively (use an explicit replay
reset for that). Deleting a subscription marks pending/delivering deliveries
`skipped`, removes the subscription resource (`GET` returns 404), retains
delivery history readable through `GET .../deliveries` and on disk, and
allocates a fresh id if a later subscription with the same name would collide
with retained delivery state. Deleting/recreating never inherits old delivery
dedup records.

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
| `POST /api/v1/events/subscriptions/{id}/replay` | Explicit audited reset to `cursor`, `seq`, or `from` with optional `expectedCursor`/`expectedCurrentCursor`; backward moves require `actor` and `reason`. Reactivates matching delivered/dead/skipped deliveries after the target; non-matching records are left unchanged. Recorded in the subscription state and mutation audit trail. |
| `GET /api/v1/events/subscriptions/{id}/deliveries` | Bounded, redacted delivery history and counts (also available for deleted subscriptions that retain delivery records; limit 1..1000, default 100). |
| `POST /api/v1/events/subscriptions/{id}/deliveries/{eventId}/retry` | Reset a dead delivery for bounded manual retry (`maxAttempts` optional 1..20; resets attempt to 0). |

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

Headers include `Content-Type: application/json`, `User-Agent:
sandman-events/1`, `Idempotency-Key`, `X-Sandman-Subscription-Id`, and (for a
single event) `X-Sandman-Event-Id`. When `secretRef` is configured its
resolved value is sent as `Authorization: Bearer <value>` and also signs the
exact raw request body with HMAC-SHA256 in
`X-Sandman-Signature: sha256=<lowercase hex>`. The signature authenticates
payload integrity and possession of the shared secret, not freshness; retries
and replays reuse the same body, idempotency key, and signature, so receivers
must still deduplicate. Without `secretRef` no `Authorization` or
`X-Sandman-Signature` header is sent.

For a single-event request, `Idempotency-Key`, the body `idempotencyKey`, and
the persisted delivery record's `idempotencyKey` are all
`<subscriptionId>:<eventId>`. For a multi-event batch, the header and body
use a deterministic range key `<subscriptionId>:<firstSeq>-<lastSeq>` for
that attempt (stable across retries of the same batch), while each delivery
record keeps its per-event `<subscriptionId>:<eventId>` key. Because batch
composition can change after partial dead-lettering/replay, receivers should
deduplicate primarily on the deterministic event `id` (and optionally the
per-event key for single-event requests).

Delivery is at-least-once: the attempt state is durably claimed (30s lease
with a fenced owner check) before sending and recorded after completion, so a
crash after receiver processing can redeliver the same batch with the same
idempotency key. In-process concurrency protection prevents a second
dispatch tick from claiming a record already being attempted; expired leases
are reclaimed after restart. Receivers must deduplicate on deterministic
event `id` and/or `Idempotency-Key`.

Retryable outcomes are network errors/timeouts, secret-resolution failures at
attempt time (status 0, retried so a later store update can fix it), HTTP 408,
429 (bounded `Retry-After`, seconds or HTTP-date, capped at `maxBackoff`), and
5xx. Other 4xx responses and 3xx redirect responses dead-letter immediately
(redirects are never followed); `retry.retryOnStatus` accepts only explicit
408/429/5xx entries because other statuses cannot be made retryable in v1.
Attempt `n` delays `min(initialBackoff * 2^(n-1), maxBackoff)` unless a valid
`Retry-After` overrides it; `nextAttemptAt` survives restart. Exhausting
`maxAttempts` marks the delivery `dead` and emits a deduplicated
`event.delivery.dead`. Manual retry only accepts `dead` deliveries, resets
attempts to 0, and optionally overrides `maxAttempts` for that record.
Explicit replay reset reactivates matching deliveries after the target
cursor at-least-once with the same deterministic keys.

Security boundaries: event payloads are redacted before persistence against
the configured secret-store values, the state path, sensitive map keys
(`secret`, `token`, `password`, `passphrase`, `authorization`, `credential`,
`apiKey`, `privateKey`, `signingKey`, cookies, etc.), `Bearer`/`Basic`
credentials, URL userinfo, and `token=`/`password=`-style assignments.
Subscription files contain only `secretRef` names. At attempt time the
resolved secret is redacted from network errors and receiver response bodies
before storage; response bodies are read up to 4096 bytes, stored details are
truncated to 300 bytes (final `lastError` capped at 1024), and headers are
never persisted. Event logs, subscription/delivery state, dead events, and
delivery API responses therefore never contain resolved secret values. URL
validation rejects non-http(s) schemes, embedded userinfo, and oversized URLs,
but plain `http://` is allowed (credentials/signatures then travel in
plaintext—use HTTPS), and any host reachable by the daemon may be targeted
(webhook SSRF is bounded only by admin authentication of subscription
mutation routes; do not expose those routes to untrusted operators). All event
HTTP/SSE routes inherit the daemon's authentication and mutation audit
wrappers. Cursor checksums are tamper-evident, not authorization.

## Sandman Python SDK

The Sandman Python SDK exposes `client.events`:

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
`deliveries/<subId>__<eventId>.json`. Backups include the root; reset wipes it
and starts a new `logId`/epoch so old cursors fail with
`cursor_epoch_mismatch`. Expired subscriptions are marked `state: "expired"`
with retention metadata rather than silently resetting to head. The retention
policy reported by `/api/v1/events/log` (`maxAge` 168h, `maxBytes` 1 GiB,
protect unacked for 24h, delivery retention 168h) is declared policy: v1 does
not run destructive automatic segment/delivery compaction, so externally
pruned history is handled explicitly (cursor 410, subscription expired) and
operators should size disk accordingly. See
[`state-ownership.md`](../operations/state-ownership.md#daemon-state-directory-state) and
[ADR 0012](../adr/0012-event-bus.md).
