# Optional message-broker adapter contract

Status: Experimental — implementation spike for the optional message-broker
adapter contract; it is intentionally optional and is not wired into the
daemon as a scheduling authority or as a replacement for the event bus,
notification, or delivery ledgers.

The package
[`internal/broker`](../../internal/broker) defines the adapter boundary and ships
a durable file-backed spike.

## Boundary

```go
type Broker interface {
    Publish(ctx context.Context, messages []Message) ([]Receipt, error)
    Subscribe(ctx context.Context, cfg SubscriptionConfig) (Consumer, error)
    Close() error
}

type Consumer interface {
    Poll(ctx context.Context, limit int) ([]Delivery, error)
    Ack(ctx context.Context, d Delivery) error
    Nack(ctx context.Context, d Delivery, reason string) error
    Commit(ctx context.Context) (int64, error)
    Close() error
}
```

- **Message**: caller-supplied stable `id` (idempotency key),
  `partition >= 0`, optional `key` (<= 256 bytes), bounded string headers (no
  CR/LF, no credential headers), and non-empty bounded payload.
- **Receipt**: schema version, id, partition, assigned offset, and
  `deduplicated` when the same id with identical content was already accepted.
- **Delivery**: message plus 1-based attempt and lease expiry timestamp.
- **SubscriptionConfig**: consumer group, optional partition filter (empty =
  all), batch message/byte bounds, lease duration, and optional max attempts
  before dead-lettering.

Adapters must be safe for concurrent `Publish` calls and independent consumer
groups. A consumer group has one active consumer at a time; reopening resumes
from its durable committed cursor when the adapter supports durability.

## Semantics

### Durability and idempotent publish

- `Publish` returns only after the adapter has durably accepted the whole
  batch. The file spike appends one checksummed record per message and fsyncs
  once per batch; on write/sync failure it truncates back to the prior log end
  and returns an error without partial in-memory acceptance.
- `Message.ID` is the logical message idempotency key. Republishing the same
  id with identical content returns the original receipt with
  `deduplicated: true` (including within one batch). Republishing the same id
  with different partition/key/headers/payload fails with `ErrIDConflict`
  before any message in the batch is appended.
- The file spike's log is append-only JSONL at `<dir>/log.jsonl` with
  `{crc, offset, acceptedAt, message}` records (CRC-32 IEEE over compact JSON
  of `message`). Offsets are assigned sequentially at append. A torn trailing
  record without a terminating newline is truncated back to the last complete
  record on open; corruption of a complete record fails closed with
  `ErrCorruptLog`.

### Ordering

- Messages are delivered in append/offset order. Partition filtering preserves
  that order within selected partitions.
- A non-empty `Key` is provided for broker adapters that hash keys to
  partitions; adapters must not reorder messages within a partition.
- Global ordering across independent daemons or brokers is out of scope.

### At-least-once delivery

- `Poll` leases available messages (`offset > committed`, not acknowledged,
  not currently leased or lease expired) without acknowledging them.
- `Ack` marks a delivery processed and validates the active lease
  (`ErrLeaseLost` for stale/expired/unknown deliveries). It does **not** advance
  the committed cursor.
- `Commit` advances the durable cursor only over contiguous acknowledged
  offsets and returns the new committed offset. Consumers must perform their
  idempotent side effect and persist it before `Ack`, then `Commit`.
- `Nack` releases a lease for redelivery (next poll increments `Attempt`). When
  `MaxAttempts > 0` and the attempt count reaches the limit, the message is
  durably appended to `<dir>/dead-letters/<group>.jsonl` with the reason and
  treated as acknowledged so the cursor can pass it.
- Lease expiry or consumer restart before `Commit` causes redelivery —
  duplicate delivery is expected; consumers deduplicate by `Message.ID`.
- Acked-but-uncommitted offsets are intentionally redelivered after reopen.

### Limits and safety

- Defaults: max message payload 1 MiB, max batch messages 1000, max batch
  bytes 4 MiB, max headers 64, max lease 5m; `Options` can tighten or raise
  within supported maxima and rejects negative/excessive values.
- Header names/values are bounded and CR/LF-free; `Authorization`, `Cookie`,
  and `Proxy-Authorization` headers are rejected. Credentials belong in the
  control-plane secret store, never in broker messages, headers, or receipts.
- `Poll` honors context cancellation. Batch/poll size is bounded by the
  subscription and broker options, and byte limits stop a poll before adding a
  message that would exceed the configured budget (unless it is the first
  message).
- Dead-letter and cursor files are written with fsync + atomic rename for
  cursors; cursor files are validated for schema, group identity, and log-end
  bounds.

## File-backed spike

`OpenFile(dir, Options)` implements the contract for a single daemon/process.
It is useful for tests, local integrators, and as a reference adapter. It is
not a distributed broker: there is no multi-writer lock, replication,
cross-process consumer coordination, retention compaction, or network
transport. Attempt counts are in memory per consumer; dead-letter records and
committed cursors are durable on disk. Applications with their own broker
(e.g. Kafka/Redpanda) implement `Broker`/`Consumer` on top of their client and
follow the same ordering/at-least-once/redaction rules.

## Test coverage

`internal/broker/broker_test.go` covers durable publish/reopen ordering,
idempotent duplicate IDs and conflict rejection, validation/credential-header
bounds, lease exclusivity, Ack/Nack/Commit cursor progression, dead-lettering
at max attempts, lease-expiry redelivery, acked-but-uncommitted redelivery
after reopen, partition filtering, context cancellation, torn-tail recovery,
and fail-closed corruption handling.
