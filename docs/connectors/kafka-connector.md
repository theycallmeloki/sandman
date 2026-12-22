# Kafka/Redpanda event ingestion connector

Status: Stable — current Kafka/Redpanda event source connector operator
contract; source-only with durable per-partition offsets and the documented
limits; qualification evidence is tracked separately in the registry.

Part of the [source connector documentation](README.md).

The `kafka` source connector consumes events from a Kafka or Redpanda topic
into immutable Sandman revisions. It is a compiled-in adapter over the shared
ADR 0008 control plane (declarations, immutable versions, leases, run
journals, checkpoints, branch compare-and-swap, status, CLI, and HTTP API) and
implements event ingestion with strict schema validation, consumer-group
membership, durable per-partition offsets, bounded batch commits, deterministic
record materialization, redacted failures, and checkpoint recovery. The built-in
client speaks the Kafka wire protocol directly; no external Kafka SDK or
service network access is required by tests. Declaration/checkpoint rules are
defined in [ADR 0008](../adr/0008-source-connectors.md).

Checked-in fixtures under
[`internal/connectors/testdata/kafka`](../../internal/connectors/testdata/kafka)
are exercised by `TestKafkaContract*` and are the canonical examples:

- [`events-sasl.yaml`](../../internal/connectors/testdata/kafka/events-sasl.yaml)
  — SCRAM-SHA-512 + TLS event ingestion with custom record mapping, batch
  limits, interval schedule, retry policy, and limits.
- [`broker-offsets.yaml`](../../internal/connectors/testdata/kafka/broker-offsets.yaml)
  — TLS-only Redpanda topic with broker committed offset fallback, `latest`
  initial offset, base64 record format, malformed-record skipping, custom
  manifest path, and omitted default broker port.
- [`defaults.yaml`](../../internal/connectors/testdata/kafka/defaults.yaml) —
  minimal loopback declaration exercising documented schema defaults.
- [`sasl-plaintext-loopback.yaml`](../../internal/connectors/testdata/kafka/sasl-plaintext-loopback.yaml)
  — loopback-only `SASL_PLAINTEXT`/`PLAIN` placeholder declaration with a
  secret-referenced password and `text` mapping for local development.
- [`sasl-ssl-system-roots.yaml`](../../internal/connectors/testdata/kafka/sasl-ssl-system-roots.yaml)
  — remote `SASL_SSL`/`SCRAM-SHA-256` declaration using system TLS roots and a
  secret-referenced password.
- [`bounded-batches.yaml`](../../internal/connectors/testdata/kafka/bounded-batches.yaml)
  — tight `maxRecordsPerBatch`/`maxBytesPerBatch` and run limits, skip
  handling, retry policy, and UTC cron schedule.
- [`checkpoint-v1.json`](../../internal/connectors/testdata/kafka/checkpoint-v1.json)
  — golden durable checkpoint wire format (provider tag, schema version,
  config fingerprint, next offsets, manifest digest, counts, skipped records).
- [`invalid/`](../../internal/connectors/testdata/kafka/invalid) — rejected
  declarations used by contract tests (inline SASL password/TLS
  certificate/private key, missing brokers/topic/group, URL-scheme/metadata/
  path/port/whitespace/embedded-credential/duplicate brokers, more than 32
  brokers, remote plaintext transport, invalid topic/group/offsets/protocol/
  timeouts, missing SASL block, SASL/TLS on plaintext, invalid SASL mechanism/
  username, mismatched or invalid TLS secret names/client certificate/key pairs,
  invalid TLS server name, invalid batch/mapping/limits/schedule/policy/retry,
  unsafe manifest path, manifest collision, unknown/cross-source fields).

## Minimal declaration

```yaml
apiVersion: sandman.connectors/v1
kind: Connector
name: minimal-kafka
source:
  type: kafka
  brokers: [localhost:9092]
  topic: events
  consumerGroup: sandman-events
target:
  repository: raw
  branch: main
```

Create referenced secrets out of band, validate with `sandman connector
validate <file> --json`, then create with `sandman connector create <file>`
and run with `sandman connector run <name>`. `connector status`, `connector
runs`, and `connector inspect` expose only redacted state and secret outcomes.

## Configuration

`source` fields are strict; unknown or cross-source fields are rejected with
`unknown_field`. Literal credential fields are rejected with `secret_value`.

| Field | Required | Default | Contract |
|---|---|---|---|
| `brokers` | yes | — | Bootstrap list of 1–32 `host[:port]` entries (missing port defaults to `9092`; bracket IPv6 literals such as `[::1]:9092` are accepted). URL schemes, paths, queries, fragments, embedded `user:pass@` credentials, whitespace/control characters, duplicate normalized brokers, and link-local/cloud-metadata hosts are refused. |
| `topic` | yes | — | Topic name, 1–249 characters of letters, digits, `.`, `_`, or `-`; `.` and `..` are rejected. |
| `consumerGroup` | yes | — | Consumer group name, 1–255 characters of letters, digits, `.`, `_`, or `-`; `.` and `..` are rejected. |
| `initialOffset` | no | `earliest` | `earliest` or `latest`. Used only when no checkpointed offset (and, for `offsetMode: broker`, no committed group offset) exists for a partition. |
| `offsetMode` | no | `checkpoint` | `checkpoint` or `broker`. See [Offsets and group semantics](#offsets-and-group-semantics). |
| `groupSessionTimeout` | no | `10s` | Consumer-group session timeout passed to the group coordinator, `1s..10m`. |
| `groupRebalanceTimeout` | no | `30s` | Consumer-group rebalance timeout, `1s..24h`. |
| `requestTimeout` | no | `10s` | Per-broker request/dial timeout, positive and at most `24h`. The run context and `policy.timeout` remain the outer bounds. |
| `pollTimeout` | no | `5s` | Maximum broker fetch wait (`max_wait_ms`), positive, at most `requestTimeout` and `24h`. A fetch also returns early when the batch record/byte limit fills. |
| `maxRecordsPerBatch` | no | `1000` | Maximum records per fetch and per committed batch, `1..1000000`. |
| `maxBytesPerBatch` | no | `4MiB` | Maximum materialized bytes per committed batch and single record, positive up to the hard cap (`100GiB`). |
| `onMalformed` | no | `fail` | `fail` aborts the run with `source_inconsistent` before committing the malformed record; `skip` omits the malformed record, advances its offset, and increments checkpoint `skippedRecords`. |
| `security` | no | `protocol: PLAINTEXT` | Secret-referenced transport security; see [Transport security and authentication](#transport-security-and-authentication). |
| `mapping` | no | `format: json` over the canonical envelope | Record decoding and field mapping; see [Mapping and materialization](#mapping-and-materialization). |

### Transport security and authentication

Credentials are always resolved from the daemon secret store and never stored
in declarations, checkpoints, manifests, status, run records, or errors.

| `security.protocol` | Transport | SASL | Allowed broker hosts |
|---|---|---|---|
| `PLAINTEXT` (default when `security` is omitted) | Plaintext | none | Loopback/`localhost` only |
| `SSL` | TLS 1.2+ | none | Any non-metadata host |
| `SASL_PLAINTEXT` | Plaintext | required | Loopback/`localhost` only |
| `SASL_SSL` | TLS 1.2+ | required | Any non-metadata host |

Plaintext transports are refused for non-loopback brokers with
`invalid_value`; `connector status` emits a warning for `PLAINTEXT` and
`SASL_PLAINTEXT`. Use `SSL` or `SASL_SSL` outside local development.

`security.sasl` is required for `SASL_PLAINTEXT`/`SASL_SSL` and rejected for
non-SASL protocols:

| `security.sasl` field | Required | Contract |
|---|---|---|
| `mechanism` | yes | `PLAIN`, `SCRAM-SHA-256`, or `SCRAM-SHA-512`. |
| `username` | yes | Non-secret SASL username, at most 512 characters without control characters. |
| `password` | yes | Secret reference object `{secretRef: <name>}`. Inline values are rejected with `secret_value`. |

`security.tls` is optional for `SSL`/`SASL_SSL` and rejected for plaintext
protocols:

| `security.tls` field | Required | Contract |
|---|---|---|
| `caCertSecretRef` | no | Secret name containing a PEM CA bundle. If omitted, system roots are used. |
| `clientCertSecretRef`, `clientKeySecretRef` | no | Secret names containing a PEM client certificate and private key for mutual TLS. They must be set together. |
| `serverName` | no | SNI/verification hostname override without a scheme or port. Defaults to each broker host. |

 #### Security placeholders in checked-in fixtures

Every checked-in declaration and documentation example uses **placeholder
secret references only** (`{"secretRef": "<secret-name>"}`) and never stores a
literal SASL password, TLS private key, or certificate. Fixtures name the
daemon secrets they expect (`kafka-sasl-password`, `kafka-ca`,
`kafka-client-cert`, `kafka-client-key`, and per-fixture alternatives); those
secrets must be created out of band before a real run. Inline credential
shapes are rejected by declaration validation with `secret_value`, and
diagnostics never echo the rejected value.

Secret key resolution:

- `kafka-sasl-password` prefers `password`, `passwd`, `saslPassword`,
  `sasl_password`, `secret`, or `value` (or a sole unlisted usable key).
- `kafka-tls-ca-cert` / `kafka-tls-client-cert` prefer `caCert`/`clientCert`,
  `ca_cert`/`client_cert`, `certificate`, `cert`, `pem`, `content`, or `value`.
- `kafka-tls-client-key` prefers `clientKey`/`client_key`, `privateKey`/`private_key`,
  `key`, `pem`, `content`, or `value`.

Ambiguous, empty, or unusable secrets fail closed with `credentials_unavailable`
(or `secret_missing`) before any broker connection. Invalid PEM material also
fails closed with `credentials_unavailable`.

Example secure declaration:

```yaml
source:
  type: kafka
  brokers: [kafka-1.internal.example:9093, kafka-2.internal.example:9093]
  topic: orders.events
  consumerGroup: sandman-orders
  security:
    protocol: SASL_SSL
    sasl:
      mechanism: SCRAM-SHA-512
      username: sandman-consumer
      password:
        secretRef: kafka-sasl-password
    tls:
      caCertSecretRef: kafka-ca
      clientCertSecretRef: kafka-client-cert
      clientKeySecretRef: kafka-client-key
      serverName: kafka.internal.example
```

Store and rotate values out of band, for example:

```sh
sandman secret create kafka-sasl-password - <<'SECRET'
{"password": "<sasl-password>"}
SECRET
sandman secret create kafka-ca - <<'SECRET'
{"caCert": "<pem-ca-bundle>"}
SECRET
sandman secret create kafka-client-cert - <<'SECRET'
{"clientCert": "<pem-client-certificate>"}
SECRET
sandman secret create kafka-client-key - <<'SECRET'
{"clientKey": "<pem-private-key>"}
SECRET
```

Recreating a secret under the same name rotates the value without changing
source identity; the next attempt resolves the new value. Changing a
`secretRef` name changes source identity and requires `sandman connector
reset-checkpoint <name> --confirm` before the declaration update.

### Mapping and materialization

Kafka record values are decoded according to `mapping.format`:

| `mapping.format` | Contract |
|---|---|
| `json` (default) | The value must be exactly one valid JSON document (no trailing data). Numbers are preserved deterministically. Malformed or empty values fail `source_inconsistent`. |
| `text` | The value must be valid UTF-8 text; invalid UTF-8 fails `source_inconsistent`. |
| `base64` | Any value bytes are accepted and represented as a base64 string. |

Every record is first represented as a canonical JSON envelope:

```json
{
  "topic": "orders.events",
  "partition": 0,
  "offset": 42,
  "timestamp": "2026-01-02T03:04:05Z",
  "key": "<base64 key or null>",
  "headers": [{"key": "trace", "valueBase64": "<base64>"}],
  "value": {"id": "order-1"}
}
```

`timestamp` is the record timestamp in UTC RFC3339Nano (`null` when the broker
timestamp is absent). `key` is base64 (`null` for a null key; `""` for an empty
key). Header values are base64 and header order is preserved. `value` is the
decoded JSON value for `format: json`, the text string for `format: text`, or
the base64 string for `format: base64`.

`mapping.fields` optionally selects output JSON fields using the bounded
dot/bracket JSON path subset shared with the HTTP connector (at most 64
fields, paths at most 512 bytes and 32 segments):

```yaml
mapping:
  format: json
  fields:
    event_id: value.id
    partition: partition
    offset: offset
    key: key
    first_header: headers[0].valueBase64
```

Every mapped path must exist; a missing mapped field fails `source_inconsistent`.
When `mapping.fields` is omitted, the canonical envelope is written as-is.
Output JSON is encoded deterministically with sorted object keys and no
trailing newline.

Each materialized record is written at
`target.pathPrefix/<topic>/<partition>/<offset>.json` (for example
`kafka/events/0/42.json`). One cumulative manifest at `target.manifestPath`
(default `.sandman/connector-manifest.json`) records provider `kafka`, source
configuration fingerprint, topic, sorted item paths/partition/offset/SHA-256/
size, and total bytes. The manifest contains no timestamps or secret values.

`onMalformed: fail` (default) stops the run before the malformed record is
committed; the prior durable checkpoint remains authoritative.
`onMalformed: skip` omits the malformed record from the manifest and target,
advances the partition offset past it, increments `skippedRecords` in the
checkpoint, and continues. Skipped records are reported through `counts.Listed`
only; `counts.Rows` remains the manifest item count.

Target paths are validated as safe relative POSIX paths and must not collide
with the manifest path. Record paths are derived from validated topic and
numeric coordinates, so duplicate partition/offset deliveries and records
mapping onto the manifest path are rejected before any commit.

### Offsets and group semantics

The connector joins the configured `consumerGroup` and consumes the currently
assigned partitions of `topic`. Rebalance handling is durable:

- The committed Sandman checkpoint (`provider: kafka`) stores, per partition,
  the **next offset to consume** (`offsets` map), the source configuration
  fingerprint, committed manifest digest, item/byte counts, and optional
  `skippedRecords`. Secret values never enter the checkpoint.
- On startup or after a rebalance, assigned partitions with a checkpointed
  offset resume from that offset. Offsets for partitions currently revoked
  away from this consumer are retained in the checkpoint so a later
  reassignment resumes without loss or replay.
- Assigned partitions with no checkpointed offset resolve their start offset:
  - `offsetMode: checkpoint` ignores broker group committed offsets and uses
    `initialOffset` (`earliest` or `latest`).
  - `offsetMode: broker` first uses the broker consumer-group committed offset
    for that partition when one exists and is non-negative, otherwise falls
    back to `initialOffset`.
- Once a Sandman checkpoint offset exists for a partition it is authoritative
  in both modes. Restart/rebalance never moves an offset backwards.
- After each Sandman batch commit is durable, the connector syncs committed
  offsets for the batch's partitions to the Kafka consumer group
  (best-effort through the configured retry policy). If the broker offset
  commit fails, the run fails with the classified broker error **after** the
  Sandman revision and checkpoint are durable; the next run resumes from the
  Sandman checkpoint and re-syncs broker offsets.
- Fetch offsets must be monotonic and at or after the requested offset.
  Compaction gaps (missing offset numbers) are allowed. Stale offsets,
  duplicate `(partition, offset)` deliveries, unassigned partitions, wrong
  topics, or non-advancing offsets fail `source_inconsistent` without
  advancing past the bad batch.

### Batching, commit, and checkpoint ordering

Consumption proceeds in bounded fetch/batch units:

1. The connector obtains assigned partitions and resolves start offsets for
   newly assigned partitions.
2. A fetch requests at most `maxRecordsPerBatch` records, at most
   `maxBytesPerBatch` bytes, and waits at most `pollTimeout` (clamped by
   `requestTimeout`).
3. Fetched records are ordered deterministically by `(partition, offset)` and
   materialized; records are grouped into batches of at most
   `maxRecordsPerBatch` records and `maxBytesPerBatch` materialized bytes. A
   single record larger than `maxBytesPerBatch` fails `bounds_exceeded`.
4. Each bounded batch is published as one immutable Sandman revision: record
   files and the cumulative manifest are staged against the expected branch
   head (the committed checkpoint head or current branch head for the first
   baseline), the manifest is persisted under
   `connectors/<name>/manifests/<digest>.json`, a pending hand-off journal is
   written under staging, the commit is finished with connector provenance,
   and the new checkpoint is persisted. The control plane then records the
   run result.
5. Broker offsets for the batch are committed to the consumer group.
6. The loop fetches again from the advanced offsets until a fetch returns no
   records (caught up/idle) or a bound fails. A sync may therefore publish
   multiple immutable revisions, one per bounded batch.
7. If no records are consumed, no commit is published. A first empty run
   persists an empty deterministic manifest and checkpoint so later runs have
   a baseline.

If the daemon crashes after a batch commit finishes but before the checkpoint
is written, startup recovery (`Service.Recover`) adopts the finished pending
commit exactly once, verifies the manifest digest and branch head, writes the
checkpoint, marks the run succeeded, and clears the pending journal. A pending
result whose commit did not finish or whose branch head moved is discarded and
the run settles failed without advancing the checkpoint. A failed fetch or
process exit between batches leaves the last committed batch checkpoint
authoritative; re-running resumes at that batch's next offsets.
`rebalance_in_progress` and transient broker errors are retried within the
configured retry policy; a rebalance never advances an uncommitted batch.

### Schedule, policy, and limits

- `schedule` supports `manual` (default), `interval` (`1m..30d`), and `cron`
  in UTC, with optional `jitter`. Active syncs are serialized per connector;
  a concurrent run is refused with `connector_busy`.
- `policy.timeout` defaults to `30m` (positive, at most `24h`) and bounds the
  entire run (group join, fetches, retries, materialization, commits, broker
  offset sync). A manual run request may supply a shorter bounded timeout.
- `policy.retry.maxAttempts` is `1..10` (default `1`) with positive
  `initialBackoff` (default `1s`, max `24h`) and `maxBackoff` (default `1m`);
  `initialBackoff <= maxBackoff`. Retryable transport, timeout, throttle, and
  rebalance errors retry with bounded exponential backoff; non-retryable
  configuration/auth/malformed errors do not burn attempts.
- `limits.maxPages` bounds fetch calls per run (default `10000`).
- `limits.maxObjects` bounds records fetched per run and retained manifest
  item count (default `100000`).
- `limits.maxBytes` bounds cumulative raw fetched record bytes and staged
  materialized bytes per run (default `10GiB`).
- Exceeding a limit fails `bounds_exceeded` without committing the in-flight
  batch. Because batches commit independently, batches already committed
  earlier in the run remain durable and their checkpoint advances; the next
  run resumes from that checkpoint after limits are raised. A single record
  over `maxBytesPerBatch` or a first-batch bounds failure publishes nothing.
- Kafka consumer groups may include other members of the same group; this
  connector only consumes partitions assigned to it and retains checkpoint
  state for partitions assigned elsewhere while they are not assigned here.

### Target conflict and idempotency

- If another writer moves the target branch since the committed checkpoint or
  while opening/finishing a connector commit, the batch fails
  `target_head_changed`, publishes nothing further, and leaves the prior
  checkpoint and branch head unchanged. There is no force overwrite.
- Replaying a manual run request with the same `idempotencyKey` and identical
  connector spec/identity/trigger returns the existing run record without
  contacting Kafka or publishing again; reusing the key with a different
  request returns `idempotency_conflict`.
- Re-observing the same `(partition, offset)` with identical materialized bytes
  is idempotent and does not rewrite target content; differing bytes for an
  already committed coordinate fail `checkpoint_incompatible`.
- A corrupt/missing committed manifest, wrong-provider/unknown checkpoint, or
  changed source configuration requires an explicit
  `sandman connector reset-checkpoint <name> --confirm`; status becomes
  `needs_reset`/`blocked` until reset. Reset starts a fresh baseline using
  `initialOffset`/broker-offset semantics; prior commits and branches remain
  immutable data.

## Failure modes and redaction

Runs settle with a structured error code, `retryable` flag, redacted message,
safe checkpoint state, and an incremented failure counter. Repeated failures
can auto-pause the connector per `policy.pauseAfterConsecutiveFailures` (0
disables; resume explicitly).

| Code | Retryable | Typical cause and operator action |
|---|---|---|
| `invalid_connector`, `unsupported_source_type`, `secret_value`, `unknown_field`, `invalid_value`, `invalid_type`, `duplicate_field`, `syntax` | no | Declaration failed strict validation (broker format/metadata host/plaintext remote, missing topic/group, inline credentials, bad SASL/TLS, invalid offset/mapping/batch/timeout/schedule/limits, manifest collision). Fix the declaration; diagnostics name field/line and never echo rejected secret values. |
| `secret_missing`, `credentials_unavailable` | no until fixed | Referenced secret absent, empty/ambiguous, control-character/empty password, invalid PEM, or unusable TLS/client key pair. Status reports names and outcomes and blocks before any broker connection. |
| `auth_failed` | no | SASL authentication, TLS client identity, or ACL/authorization rejection (`auth_failed` / broker error codes 29–34, 53, 54, 58, 65). Verify credentials, SASL mechanism, TLS server name/CA, and topic/group ACLs. Not retried. |
| `rate_limited`, `source_timeout`, `source_unreachable` | yes (bounded retry) | Broker throttling, fetch/dial/request timeout, DNS/connection failure, not-enough-replicas/leader-unavailable/network/coordinator transient errors. Check broker reachability, timeouts, `pollTimeout`, and retry policy. |
| `rebalance_in_progress` | yes (bounded retry) | Consumer group rebalance/generation changed (`22`, `25`, `27`). Rejoin with current assignment; committed checkpoints remain authoritative and offsets are never advanced past an uncommitted batch. |
| `source_inconsistent` | no for malformed records / local validation; yes for protocol inconsistency | Malformed JSON/text record, missing mapped field, invalid header name, stale/duplicate/non-advancing offset, wrong topic, unassigned partition, corrupt/truncated/checksum-failed record batch, unsupported batch compression, or invalid broker response. Retry transient broker responses; fix input/mapping or broker for persistent failures. `onMalformed: skip` can advance over poison records. |
| `bounds_exceeded` | no | Exceeded `maxPages`, `maxObjects`, `maxBytes`, or single-record/batch `maxBytesPerBatch`. Narrow the topic/consumer group or raise limits within hard caps; in-flight batch and failed single-record scan publish nothing, while earlier committed batches remain durable. |
| `checkpoint_incompatible` | no | Corrupt/newer/wrong-provider checkpoint or committed manifest, source configuration/fingerprint mismatch, manifest/offset disagreement, or a committed coordinate with different bytes. Inspect status; reset only for an intentional fresh baseline. |
| `target_head_changed` | no | Another writer moved the target branch. Reconcile externally; no force overwrite and no checkpoint advance. |
| `cancelled` | no | Run cancellation or daemon shutdown. Retry from the unchanged/committed checkpoint. |
| `persistence_failed`, `commit_failed` | yes / recover via journal | Store, manifest, or checkpoint write failure or unexpected commit failure. Resolve disk/state issues and retry; the pending journal prevents duplicate publication. |
| `interrupted` | yes | Stale active run settled after daemon restart. Checkpoint is unchanged; run again. |
| `connector_busy`, `connector_paused`, `idempotency_conflict` | no | Concurrent run, paused/auto-paused connector, or reused idempotency key with a different request. Wait/resume/use a new key. |

Security and redaction guarantees:

- Resolved SASL passwords and TLS PEM values are used only for broker
  authentication. They never appear in declarations, checkpoints, manifests,
  status, run records, error messages, or logs. Resolved values are also
  stripped from any error string before persistence (`Credentials.Redact`).
- Record payloads, keys, headers, and broker response frames are never written
  to status, run records, or error messages; failure messages include bounded
  classification context only.
- Broker entries reject URL schemes/embedded credentials, link-local/cloud
  metadata addresses, and remote plaintext transport. TLS verification is
  always enabled (TLS 1.2+); there is no insecure-skip-verify option.
- Record materialization validates UTF-8/JSON and header names, encrypts
  nothing itself (repository storage is the trust boundary), and keeps all
  writes inside the configured target prefix plus manifest path.

## Operator workflow

```sh
# 1. Store credentials out of band (SASL/TLS as configured).
sandman secret create kafka-sasl-password

# 2. Validate and create the declaration.
sandman connector validate connectors/kafka-events.yaml --json
sandman connector create connectors/kafka-events.yaml

# 3. Run manually and inspect redacted status/checkpoint metadata.
sandman connector run kafka-orders
sandman connector status kafka-orders --json
sandman connector runs kafka-orders --json

# 4. Inspect materialized events in the target revision.
sandman ls raw@<targetCommit>

# 5. If source configuration/checkpoint change requires a fresh baseline:
sandman connector reset-checkpoint kafka-orders --confirm
```

Tuning guidance: keep `maxRecordsPerBatch`/`maxBytesPerBatch` small enough to
bound revision size and reprocessing after a failure; publish multiple bounded
batches per run as the topic catches up. Use `limits.maxObjects`/`maxBytes`
above normal backlog size for one run. Choose `pollTimeout` below
`requestTimeout` and `policy.timeout`; keep `onMalformed: fail` unless the
topic intentionally carries poison records that should be skipped and audited
via `skippedRecords`. `schedule.interval` controls ingestion cadence; runs are
serialized per connector and never overlap.

### Secret rotation and warnings

- To rotate a SASL password or TLS certificate/key without changing source
  identity, recreate the secret under the same name with the new JSON value
  and run again. No checkpoint reset is needed; the next attempt resolves the
  new value while an in-flight attempt keeps the value it resolved.
- Changing a declared `secretRef` name changes source identity. With an
  existing checkpoint, `connector update` is refused with `needs_reset`; run
  `sandman connector reset-checkpoint <name> --confirm` before updating.
- `connector status` warnings flag `PLAINTEXT`/`SASL_PLAINTEXT` transport and
  any secret that is not resolvable. A `blocked` connector makes no broker
  connection; fix the secret or declaration before running.

### Troubleshooting quick reference

| Symptom | Likely cause | Action |
|---|---|---|
| `blocked` with `secret_missing` or `credentials_unavailable` | Secret absent, empty/ambiguous, invalid PEM, or control characters. | Store a usable value under a preferred key; check `connector status --json`. No broker connection is made. |
| `auth_failed` with no retries | Wrong SASL mechanism/username/password, untrusted broker certificate, wrong `tls.serverName`, missing mTLS certificate, or ACL denied. | Verify credentials, CA/server name/client cert, and Kafka ACLs; auth failures are not retried. |
| `rebalance_in_progress` exhausted | Another consumer joining/leaving group or slow rebalance. | Verify `groupSessionTimeout`/`groupRebalanceTimeout`, reduce `maxRecordsPerBatch`, inspect other group members, and retry. |
| `source_inconsistent` on records | Non-JSON value under `format: json`, invalid UTF-8 under `text`, missing `mapping.fields` path, invalid header name, or duplicate/stale offsets from a non-compliant broker. | Fix the mapping/format or producer, or use `onMalformed: skip` with audit of `skippedRecords`. |
| `source_inconsistent` offset out of range | Checkpoint offset is below topic retention/high-watermark due to retention or reset. | Verify topic retention/compaction, or intentionally `reset-checkpoint` to start from `initialOffset`/broker offsets. |
| `bounds_exceeded` | Backlog exceeds run `maxPages`/`maxObjects`/`maxBytes`, or a record/batch exceeds `maxBytesPerBatch`. | Raise limits within hard caps, raise `maxBytesPerBatch`, or narrow consumption; committed earlier batches are durable and re-run resumes. |
| `needs_reset` / `checkpoint_incompatible` | Manifest missing/corrupt, source config/secret ref changed, or committed coordinate bytes differ. | Roll back the change or intentionally reset the checkpoint for a fresh baseline. |
| `target_head_changed` | Another writer moved the target branch. | Reconcile the external commit; there is no force overwrite. |
 | Status warning plaintext transport | `PLAINTEXT`/`SASL_PLAINTEXT` on loopback brokers. | Use `SSL` or `SASL_SSL` outside local development. |
 
 ## Operations and limitations

Operational rules of thumb:

- **Provision secrets before enabling schedules.** `connector validate`
  checks declaration structure only; `connector status --json` reports
  missing/unusable secrets as `blocked`/`needs_reset` before any broker
  connection. Use separate secret names per environment and rotate by
  recreating the same secret name.
- **Prefer small bounded batches.** `maxRecordsPerBatch` and
  `maxBytesPerBatch` bound revision size, broker fetch size, and the amount of
  work replayed after a failure. A backlog may publish several immutable
  revisions in one run; each batch advances the checkpoint only after its
  revision is durable.
- **Size run limits above the expected backlog.** `limits.maxPages`,
  `limits.maxObjects`, and `limits.maxBytes` fail `bounds_exceeded` without
  committing the in-flight batch. Earlier committed batches stay durable and
  the next run resumes from their checkpoint after limits are raised.
- **Treat broker offset commits as best effort.** Sandman checkpoints are
  authoritative. If a broker offset commit fails after a durable batch, the
  run fails with the classified broker error; the next committed batch
  resumes from the Sandman checkpoint and re-syncs broker offsets.
- **Avoid overlapping consumers on the same group for determinism.** Other
  group members may hold partitions; Sandman consumes only assigned partitions
  and retains revoked partition offsets until reassignment.
- **Plan for retention and compaction.** The connector resumes from
  checkpointed offsets; if topic retention has deleted those offsets, the
  broker reports an out-of-range condition and the run fails rather than
  silently replaying or skipping. Use `onMalformed: skip` only for explicit
  poison-record handling and monitor `skippedRecords`.
- **Reset only intentionally.** A changed source configuration or `secretRef`
  name changes source identity; `connector update` requires
  `reset-checkpoint --confirm` first. Resetting starts a fresh baseline and
  never rewrites prior immutable revisions.

Known limitations:

- No Kafka schema-registry decoding, custom serializers, or header-based
  routing in v1; `mapping` operates only on the canonical record envelope.
- No transactions or `read_committed` isolation; records are consumed with
  `read_uncommitted`.
- Record batches must be uncompressed or gzip; snappy/lz4/zstd fail
  `source_inconsistent` with a codec diagnostic.
- The connector ingests into an append-only cumulative manifest and does not
  infer Kafka retention/compaction deletions; use topic policies and
  target-side processing for deletion semantics.
- The built-in wire client implements only the consumer subset described
  below and is not a general Kafka admin/producer client.

## Verification and limitations

Deterministic tests use the in-process fake Kafka consumer/broker
(`kafka_fake_test.go`), a deterministic wire record-batch parser/SCRAM helper
suite, and no real network, DNS, credentials, or sleeps:

- Checked-in fixture directories, valid config derivation, and invalid
  declaration coverage: `TestKafkaFixturesDirectoryCoverage`.
- Security placeholder fixtures (SASL/TLS secret references only, missing
  secret fail-closed status/warnings without broker contact):
  `TestKafkaFixturesSecurityPlaceholders`.
- Bounded batch/limit fixture behavior: per-batch durable commits, `maxObjects`
  failure and resume, and materialized `maxBytesPerBatch` splitting:
  `TestKafkaFixturesBoundedBatchesAndLimits`.
- Durable checkpoint golden fixture (`checkpoint-v1.json`), checkpoint
  encode/decode fail-closed cases, config-fingerprint validation, and
  deterministic manifest canonicalization/validation:
  `TestKafkaFixturesCheckpointAndManifestCodecs`.
- Fixture-driven broker-offset compaction-gap resume and stale broker offset
  protection, rebalance failure after a committed batch, and broker offset
  commit failure re-sync: `TestKafkaFixturesOffsetsRestartRebalanceAndErrors`.
- New invalid-fixture diagnostics (broker/topic/group/security/SASL/TLS/policy/
  limits/schedule/mapping/manifest boundaries) and secret-value non-echo:
  `TestKafkaFixturesInvalidDiagnostics`.
- Fixture/config/secret/identity/defaults and invalid-fixture diagnostics:
  `TestKafkaContractFixturesConfigurationSecretsAndDiagnostics`.
- Bounded batch consumption, per-batch commits/checkpoints, deterministic
  envelope materialization, broker offset commits, no-op idle runs, and
  restart resume from durable offsets:
  `TestKafkaContractOffsetsBatchingMaterializationAndRestart`.
- Mapping fields/json/text/base64, missing fields, malformed JSON/text,
  `onMalformed: skip`, skipped-only runs, and offset advancement:
  `TestKafkaContractMaterializationMappingAndMalformedRecords`.
- Checkpoint vs broker offset modes, `earliest`/`latest`, rebalance assignment
  changes retaining revoked partition offsets, `rebalance_in_progress` retry
  backoff, partial multi-batch failure resume, and pending-journal checkpoint
  recovery idempotency:
  `TestKafkaContractOffsetModesRebalanceAndCheckpointRecovery`.
- Batch/run bounds, stale/duplicate/wrong-topic/unassigned records, fail-closed
  secrets, auth redaction, secret rotation/reset, retry/backoff/timeout, and
  broker offset commit failure semantics:
  `TestKafkaContractLimitsMalformedFailuresAndSecrets`.
- `target_head_changed`, idempotent run replay/conflict, manifest-path
  collision, corrupt-manifest reset/fresh baseline, and empty baseline:
  `TestKafkaContractTargetConflictsIdempotencyAndReset`.
- Wire record-batch decode (uncompressed/gzip, CRC/truncation/compression
  failures), consumer protocol codecs, SCRAM/PBKDF2 helpers, broker error
  classification, and fail-closed client credential validation:
  `TestKafkaWire*`.

Run them with:

 ```sh
 CGO_ENABLED=0 go test -count=1 -run '^TestKafka' ./internal/connectors
 scripts/check-lifecycle-docs-policy.sh
 scripts/secret-scan.sh
 ```
 
Fixture repositories, brokers, and secret names are placeholders; tests inject
the in-process fake and never require a live Kafka/Redpanda broker or real
credentials. The secret scan checks the repository (including fixtures) for
credential-shaped values.

Limitations: the built-in wire client implements the consumer subset used by
this adapter (group join/sync/heartbeat/leave, metadata, list/fetch/commit
offsets, and SASL PLAIN/SCRAM-SHA-256/512 over TLS 1.2+). It decodes
uncompressed and gzip record batches; snappy/lz4/zstd record batches fail
`source_inconsistent` with a clear compression-codec message (configure
producers or a gateway to use uncompressed/gzip if needed). Transactions and
`read_committed` isolation are not used; committed records are consumed with
`read_uncommitted`. The connector ingests events into an append-only cumulative
manifest and does not infer Kafka retention/compaction deletions from the
source; use topic retention/compaction policies and target-side processing for
deletion semantics. No Kafka schema-registry decoding, custom serializers, or
header-based routing is performed in v1; `mapping` operates on the canonical
record envelope. Tests use the fake client rather than a live broker, as in the
other connector contracts.
