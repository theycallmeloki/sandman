# Source connectors

Status: Stable — navigation index for Sandman source connectors; the linked guides and qualification registry remain authoritative.

Source connectors mirror external data into immutable Sandman revisions. Each
connector is a versioned declarative resource (`apiVersion:
sandman.connectors/v1`, `kind: Connector`) managed by the daemon through the
shared control plane: strict validation, immutable definition versions,
leases, bounded run journals, durable checkpoints, branch compare-and-swap,
status, redacted run history, and the `sandman connector` CLI/HTTP API. The
framework contract is [ADR 0008](../adr/0008-source-connectors.md).

Connectors are **source-only**: they list and read from a source, and publish
commits, files, and a deterministic manifest into a target repository branch.
They never write, delete, or mutate source data. Shared object-storage mirror
configuration is a storage backend, not a source connector; see
[shared object-store backend and CAS mirror](../operations/shared-object-storage.md)
and the distinction in the [docs home](../README.md).

## Connector matrix

| Source | `source.type` | Operator guide | Primary contract |
| --- | --- | --- | --- |
| AWS S3 and MinIO | `s3` | [S3-compatible source connector](s3-connector.md) | Complete prefix listing and manifest diff; versioned or ETag/size change detection; delete/retain policies. |
| Cloud object storage (GCS, Azure Blob) | `gcs`, `azure_blob` | [Cloud object-storage connectors](cloud-object-storage-connectors.md) | Native provider drivers behind the shared object-store adapter; provider-specific auth, version identity, and pagination. |
| Parquet and Arrow datasets | `parquet`, `arrow` | [Parquet and Arrow dataset connector](dataset-connector.md) | Local file or directory tree materialized as canonical NDJSON with schema fingerprint and manifest. |
| PostgreSQL | `postgres` | [PostgreSQL source connector](postgres-connector.md) | Read-only query extraction: incremental keyset cursor or full snapshot diff, sharded NDJSON. |
| Kafka and Redpanda | `kafka` | [Kafka/Redpanda connector](kafka-connector.md) | Consumer-group event ingestion with durable per-partition offsets and bounded batch commits. |
| Hugging Face Hub | `huggingface` | [Hugging Face connector](huggingface-connector.md) | Revision-pinned dataset or model mirror with verified streaming downloads and a bounded staging cache. |
| HTTP JSON APIs | `http` | [HTTP API polling connector](http-connector.md) | Polling with pagination, conditional requests, incremental high-water cursors, and JSON field mapping. |

The [cloud object-storage connector abstraction](cloud-connector-abstraction.md)
is the design note behind the shared GCS/Azure object-store adapter, not a
separate operator guide. The guides above are the current operator contracts.

## Maturity and qualification

Each of the seven operator guides above carries a canonical `Status: Stable`
line and the cloud abstraction note carries `Status: Design`, per
[documentation conventions](../documentation-conventions.md). The docs-home
navigation rows use legacy labels mapped in those conventions, and the
qualification registry remains authoritative for evidence levels.

Qualification evidence levels are tracked separately in the
[qualification registry](../qualification-registry.json) and rendered in the
generated [qualification matrix](../contributing/qualification-matrix.md)
([JSON](../qualification-matrix.json)):

| Connector feature | Registry entry | Observed level | Remaining gaps |
| --- | --- | --- | --- |
| S3/MinIO | `source-connectors-s3` | L4 (deep/boundary verified) | L5 clean-environment operator baseline; L6 release signoff. |
| PostgreSQL | `source-connectors-postgres` | L4 (deep/boundary verified) | L5 clean-environment operator baseline; L6 release signoff. |
| GCS/Azure Blob, Parquet/Arrow, Kafka/Redpanda, Hugging Face, HTTP | Not separately registered | Guide-documented deterministic/in-process tests | No recorded clean-environment operator baseline (L5) or release signoff (L6). |

No connector has a recorded L5 or L6 qualification. Each guide's
verification and limits section lists the deterministic, in-process fake, or
integration tests and the provider-specific capabilities that remain out of
scope. Qualification level definitions and the evidence ladder are in
[qualification levels](../contributing/qualification-levels.md); release
gates are summarized in [release qualification](../contributing/release-qualification.md).

## Shared trust, credentials, and limits

### Declarations and source identity

- Declarations are strict YAML/JSON (`apiVersion: sandman.connectors/v1`,
  `kind: Connector`); unknown fields, cross-source fields, inline
  credentials, unsafe paths/endpoints, and invalid schedules/limits are
  rejected locally and by the daemon. Validate with `sandman connector
  validate <file> --json` before `connector create` or `connector update`.
- A connector sync is read-only against the source. Deletions are inferred
  only after a complete, successful listing/scan where the adapter supports
  them; a partial or failed scan commits nothing. Target file deletion is
  controlled by `onDelete: delete|retain` on object sources and by snapshot
  diff on dataset/full-snapshot modes.
- Successful syncs publish ordinary immutable commits with a deterministic
  manifest (default `.sandman/connector-manifest.json`) that contains no
  timestamps or secret values. The control plane persists the checkpoint only
  after the commit finishes and reconciles an interrupted pending commit from
  its run journal. A checkpoint never runs ahead of committed data.
- Changing source identity or target layout (provider/type, project, account,
  bucket/container, prefix, repository/revision identity as applicable, target
  layout, auth mode, or a secret **reference name**) returns
  `checkpoint_incompatible` and requires an explicit `sandman connector
  reset-checkpoint <name> --confirm`. Reset records history, retains prior
  commits, and starts a fresh baseline; it never force-moves or rewrites
  history. Another writer moving the target branch fails with
  `target_head_changed` and no force overwrite.

### Secrets and credential handling

- Credentials are always **secret references** (`{secretRef: <name>}` or
  `secretRef` fields) resolved out of band from the daemon secret store.
  Inline credentials, tokens, passwords, SAS strings, private keys, and
  service-account JSON are rejected with `secret_value`. See
  [authentication and trust boundary](../operations/authentication.md) for
  secret storage modes and backup exclusions.
- `connector status` reports only referenced secret names, fields, and
  outcomes (`resolved`, `secret_missing`, or `credentials_unavailable`), marks
  a connector `blocked` when a secret cannot resolve, and never returns secret
  values. Runs fail closed before contacting the source when credentials are
  missing, empty, ambiguous, or malformed; resolved values are redacted from
  declarations, definitions, checkpoints, manifests, run records, status,
  logs, and errors.
- Rotating the value under the same secret name takes effect on the next
  attempt without changing source identity. Changing the referenced secret
  name changes source identity and requires a checkpoint reset while a
  checkpoint exists.
- Secrets are excluded from backup/restore and must be recreated or verified
  after restoring state (see [backup](../operations/backup.md)). Connector
  state lives under the daemon `connectors/` state root described in
  [state ownership](../operations/state-ownership.md).
- Supported authentication is static secret-reference material in v1.
  Ambient cloud workload identity, instance metadata credentials, interactive
  OAuth/SSO flows, and ADC are not used; see each guide's limitations.

### Transport, network trust, and redaction

- Remote endpoints require HTTPS/TLS. Plaintext `http://` (or equivalent
  plaintext protocols) is accepted only for loopback/`localhost` endpoints
  with the connector's explicit `allowInsecureHttp` opt-in (or the documented
  loopback-only PostgreSQL/Kafka settings), and status records a warning.
  URL userinfo, link-local/cloud-metadata hosts, and unsafe query parameters
  are refused.
- Redirects and pagination links must stay on the configured origin and
  approved scheme; cross-origin redirects are refused or, for Hugging Face
  resolve downloads, stripped of authorization before following. Credentials
  are never sent to a different origin.
- Sandman retains its documented trusted-LAN boundary: no daemon TLS, no
  per-worker mTLS, and partial route authorization. Connector operators are
  responsible for source-side permissions, bucket/container versioning and
  lifecycle policy, network/TLS termination, and keeping daemon/worker ports
  private. See the [threat model](../concepts/sandman-threat-model.md) and
  [feature boundaries](../architecture/feature-boundaries.md).

### Shared policy, schedule, and bounds

All connectors share the control-plane scheduler and safety model:

- `schedule` supports `manual` (default), `interval` (`1m..30d`), and `cron`
  in UTC with optional bounded `jitter`. Runs are serialized per connector;
  concurrent admission returns `connector_busy`, and missed slots coalesce
  without duplicate publication.
- `policy.timeout` defaults to `30m` (positive, at most `24h`); retry policy
  bounds `maxAttempts` to `1..10` with bounded exponential backoff. Repeated
  failures can auto-pause a connector.
- `limits.maxPages`, `limits.maxObjects`, and `limits.maxBytes` are bounded by
  hard daemon caps (`1,000,000` pages/objects and `100GiB`); object sources
  default to `10000`/`100000`/`10GiB` and add per-object `maxObjectBytes`
  (default `256MiB`, hard cap `100GiB`). Exceeding a bound fails with
  `bounds_exceeded` before over-limit publication and leaves the prior
  checkpoint unchanged. Provider-specific limits are listed per guide.
- Common failure envelopes (`invalid_connector`, `secret_missing`,
  `credentials_unavailable`, `auth_failed`, `rate_limited`,
  `source_timeout`, `source_unreachable`, `source_changed`,
  `source_inconsistent`, `schema_changed`, `bounds_exceeded`,
  `checkpoint_incompatible`, `target_head_changed`, `cancelled`,
  `persistence_failed`, `commit_failed`, `interrupted`, `connector_busy`,
  `connector_paused`, `idempotency_conflict`) are shared across adapters; see
  each guide for the provider-specific causes and operator actions.

## Connector summaries

### S3/MinIO (`source.type: s3`)

Guide: [S3-compatible source connector](s3-connector.md).

- **Scope and limits:** compiled-in SigV4 client for AWS S3 and MinIO or a
  compatible S3 XML/HMAC subset. Every sync lists the whole configured prefix
  and diffs the deterministic manifest; versioned buckets pin immutable
  `VersionId`s, while unversioned buckets use ETag+size only as change
  detectors. `onDelete: delete` removes target files only after a complete
  scan; `retain` records source absence without deleting target files.
  `maxObjectBytes` defaults to `256MiB`. Server-side encryption/KMS,
  object-lock/legal hold, multipart uploads, inventory, cross-region
  replication, and provider-specific quirks are outside v1.
- **Credentials and trust:** secret references for `accessKeyId`,
  `secretAccessKey`, and optional `sessionToken`; remote endpoints require
  HTTPS, `pathStyle` is required for MinIO/IP/localhost endpoints, and
  credentials are static secret references (no AWS workload identity or
  ambient instance metadata). Secret names/values are redacted and excluded
  from backups.
- **Maturity:** docs-home `Current`; `source-connectors-s3` is recorded at L4
  with L5/L6 gaps.

### Cloud object storage: GCS and Azure Blob (`source.type: gcs`, `azure_blob`)

Guide: [Cloud object-storage connectors](cloud-object-storage-connectors.md)
and design note [cloud connector abstraction](cloud-connector-abstraction.md).

- **Scope and limits:** native compiled-in drivers behind the shared
  object-store adapter. GCS uses `project`/`bucket`, the JSON API, and
  service-account auth; `versioning: auto|required` pins immutable object
  generations, `disabled` falls back to ETag+MD5+size change detection. Azure
  Blob uses `account`/`container`, Blob REST, and block blobs only; v1 has no
  immutable version identity (`versioning: required` is rejected; ETag +
  `If-Match` + MD5/size are detectors). Both share complete-prefix listing,
  manifest diff, delete/retain policy, bounded resumable listing scratch, and
  the shared limits. Provider-side lifecycle/retention/object-lock, KMS/SSE,
  multipart uploads, inventory, replication, and write/delete calls are
  outside the connector. GCS HMAC interoperability keys use `source.type: s3`;
  older daemons reject native `gcs`/`azure_blob` with
  `unsupported_source_type`. There are no cross-provider checkpoints.
- **Credentials and trust:** GCS supports `serviceAccount` credentials only
  (service-account JSON secret ref; no `hmac`, `workloadIdentity`, or ambient
  ADC). Azure supports `sas` (read/list SAS secret ref, expiry and permissions
  prevalidated), explicit legacy `sharedKey`, or `entraServicePrincipal`
  (non-secret tenant/client UUIDs plus client-secret secret ref). Inline
  credentials are rejected and secret values are redacted; cloud token
  exchanges use fixed token endpoints and no redirects to different origins.
- **Maturity:** docs-home `Current`; not separately registered in the
  qualification registry, deterministic in-process fake-server tests
  documented in the guide, no recorded L5/L6 baseline.

### Parquet and Arrow dataset ingestion (`source.type: parquet`, `arrow`)

Guide: [Parquet and Arrow dataset connector](dataset-connector.md).

- **Scope and limits:** reads one local file or directory tree on the daemon
  host; `format: auto|parquet|arrow` detects `PAR1`/`ARROW1` containers, and
  all files in a dataset must share one logical schema fingerprint. Arrow IPC
  **file** containers are supported (streaming IPC is not). Rows stream in
  bounded batches (`batchRows` default `1024`) to deterministic NDJSON under
  `target.pathPrefix/rows/`; schema changes fail with `schema_changed` until an
  explicit reset/baseline, and run-end encoded Arrow columns introspect but
  fail materialization. Limits count record batches, rows, and materialized
  NDJSON bytes (defaults/hard caps `1,000,000`/`1,000,000`/`100GiB`).
  Remote/URL datasets and non-local filesystems are unsupported.
- **Credentials and trust:** no credentials, secret references, network
  access, or external binaries. The operator must ensure the daemon host can
  read the declared local path and keep source files quiescent during a sync.
- **Maturity:** docs-home `Current`; deterministic fixture/unit coverage
  documented in the guide, not separately registered, no recorded L5/L6
  baseline.

### PostgreSQL (`source.type: postgres`)

Guide: [PostgreSQL source connector](postgres-connector.md).

- **Scope and limits:** compiled-in PostgreSQL protocol 3.0 client executing
  one read-only `SELECT`/`WITH` query (at most 16 KiB) with typed schema
  inspection and fingerprinting. `cursor` mode performs incremental keyset
  extraction with optional overlap and is at-least-once for monotonically
  increasing keys but does not detect deletes; `full` mode computes a
  snapshot diff including deletes. Rows are canonicalized and written as 16
  deterministic NDJSON shard files plus a manifest. Changing result schema,
  extraction mode, ordering, primary key, or query shape returns
  `schema_changed`/`checkpoint_incompatible` until reconciled/reset. Database
  role grants and row-level security remain operator responsibilities.
- **Credentials and trust:** password and optional CA bundle are secret
  references (inline values rejected); `sslMode` defaults to `require`,
  `disable` is loopback-only, and `verify-full` with a CA secret is
  recommended. The adapter opens a read-only session, refuses superuser roles,
  binds typed cursor values as parameters, and redacts DSNs/errors.
- **Maturity:** docs-home `Current`; `source-connectors-postgres` is recorded
  at L4 with L5/L6 gaps.

### Kafka/Redpanda (`source.type: kafka`)

Guide: [Kafka/Redpanda connector](kafka-connector.md).

- **Scope and limits:** built-in consumer wire client joins a configured
  consumer group and consumes assigned partitions of one topic. Durable
  checkpoints store next offsets per partition; `offsetMode: checkpoint`
  uses the Sandman checkpoint/`initialOffset`, while `broker` can bootstrap
  new partitions from broker committed offsets. Bounded fetch/batch units
  produce one immutable commit per batch and resume from the last committed
  batch on failure. Records use the canonical envelope and `json`, `text`, or
  `base64` mapping plus optional bounded field paths; `onMalformed: fail|skip`
  controls poison records. Uncompressed and gzip record batches only;
  snappy/lz4/zstd, transactions/`read_committed`, schema registry/custom
  serializers, header-based routing, and retention/compaction delete
  inference are outside v1. `maxRecordsPerBatch` defaults to `1000` and
  `maxBytesPerBatch` to `4MiB`.
- **Credentials and trust:** `PLAINTEXT`/`SASL_PLAINTEXT` are loopback-only;
  remote brokers require `SSL`/`SASL_SSL` with TLS 1.2+. SASL supports
  `PLAIN`, `SCRAM-SHA-256`, and `SCRAM-SHA-512`; TLS supports CA, mTLS
  client cert/key pairs, and `serverName`, all via secret references except
  the non-secret username. Credentials fail closed before broker contact and
  are redacted; no credentials are persisted in checkpoints or manifests.
- **Maturity:** docs-home `Current`; deterministic fake-broker/wire tests
  documented in the guide, not separately registered, no recorded L5/L6
  baseline.

### Hugging Face (`source.type: huggingface`)

Guide: [Hugging Face connector](huggingface-connector.md).

- **Scope and limits:** mirrors a dataset or model repository at a branch,
  tag, or 40-hex commit revision resolved to an immutable commit SHA before
  tree listing; every tree/resolve request is pinned to that SHA. An exact
  snapshot of the selected revision is published; unchanged immutable files
  reuse their content digest. Verified downloads use a transient
  content-addressed staging cache bounded by `limits.maxBytes`, re-hashed on
  every reuse and excluded from backups. `maxObjectBytes` defaults to
  `256MiB`; `git` raw refs, repository gating/access requests, dataset
  viewer/parquet APIs, gated/SSO flows, and Xet/sharded storage are outside
  v1.
- **Credentials and trust:** optional bearer token secret reference for
  private/gated repositories; public repositories need no token. The token is
  sent only as `Authorization: Bearer` on API/file requests, dropped on
  cross-origin resolve redirects, and never appears in manifests,
  checkpoints, status, or errors. Cross-origin API metadata redirects are
  refused.
- **Maturity:** docs-home `Current`; deterministic fake Hub tests documented
  in the guide, not separately registered, no recorded L5/L6 baseline.

### HTTP API (`source.type: http`)

Guide: [HTTP API polling connector](http-connector.md).

- **Scope and limits:** polls a JSON HTTP API with `GET` or `POST` (empty
  body), optional static headers, and bounded response framing
  (`maxResponseBytes` default `64MiB`). Pagination supports `none`, `page`,
  `cursor` (JSON `nextPath`), and `link` (same-origin JSON or `Link:
  rel="next"`); conditional `ETag`/`Last-Modified` requests and an optional
  incremental high-water `cursorPath` reduce polling work. JSON mapping
  selects records/IDs/deletion markers/fields; pagination progress is
  resumable scratch. OAuth flows, signed requests, GraphQL, XML/non-JSON
  payloads, POST JSON bodies, and custom pagination headers are outside v1.
- **Credentials and trust:** `bearer`, `basic` (non-secret username +
  password secret), `header` (API-key header), or no auth; secret values are
  resolved from the daemon secret store and header-injection characters are
  rejected. Remote URLs require HTTPS (loopback plaintext requires
  `allowInsecureHttp`), sensitive query parameter names and userinfo are
  refused, and cross-origin redirects never receive credentials.
- **Maturity:** docs-home `Current`; deterministic in-process HTTP tests
  documented in the guide, not separately registered, no recorded L5/L6
  baseline.

## Operator workflow and CLI

All connector types use the same CLI and API surface; see the
[CLI reference](../reference/cli-reference.md),
[JSON output and scripting contracts](../reference/json-contracts.md), and the
[CLI discoverability audit](../reference/cli-discoverability.md) (historical
audit; lists the connector command family and workflow links):

```sh
sandman secret create <secret-name>          # store credential values out of band
sandman connector validate connectors/<name>.yaml --json
sandman connector create connectors/<name>.yaml
sandman connector list --json
sandman connector inspect <name> --json
sandman connector run <name> --wait --json
sandman connector status <name> --json
sandman connector runs <name> --limit 10 --json
sandman connector pause <name>               # or: resume <name>
sandman connector reset-checkpoint <name> --confirm
sandman connector delete <name>
```

`connector validate` is local and needs no daemon; `create`/`update` archive
immutable versions; `run` executes a manual sync; `status` and `runs` expose
redacted state and secret outcomes; `pause`/`resume` gate admissions; and
`delete` removes the definition and its connector state while produced commits
remain. `reset-checkpoint --confirm` is required after source-identity or
target-layout changes and refuses while a run is active. All `--json` outputs
use the stable connector schemas in
[JSON contracts](../reference/json-contracts.md).

## Related reference and qualification documents

- All documentation: the generated [documentation catalogue](../reference/documentation-catalogue.md) indexes every active guide and contract.
- Framework and design: [ADR 0008: source connectors](../adr/0008-source-connectors.md),
  [ADR 0025: cloud object-storage connector abstraction](../adr/0025-cloud-object-storage-connector-abstraction.md),
  and the [cloud object-storage abstraction design note](cloud-connector-abstraction.md).
- Contracts and CLI: [JSON contracts](../reference/json-contracts.md),
  [CLI reference](../reference/cli-reference.md), and
  [CLI discoverability](../reference/cli-discoverability.md).
- Qualification and evidence: [qualification registry](../qualification-registry.json),
  [generated qualification matrix](../contributing/qualification-matrix.md)
  ([JSON](../qualification-matrix.json)),
  [qualification levels](../contributing/qualification-levels.md),
  [qualification evidence](../contributing/qualification-evidence.md), and
  [release qualification gates](../contributing/release-qualification.md).
- Operations and trust: [authentication and trust boundary](../operations/authentication.md),
  [state ownership](../operations/state-ownership.md),
  [backup](../operations/backup.md),
  [shared object-store backend and CAS mirror](../operations/shared-object-storage.md),
  [threat model](../concepts/sandman-threat-model.md), and
  [feature boundaries](../architecture/feature-boundaries.md).
