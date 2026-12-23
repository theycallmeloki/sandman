# Data-engineering example specification

Status: Design — specification and expected results for a proposed
single-machine PostgreSQL-to-curated-dataset example. The Sandman commands,
project, connector, quality, dataset contract, promotion, and recovery
contracts referenced here are implemented current behavior; the example
directory, fixtures, scripts, contract document, driver, expected-outcomes
manifest, and automated target described below are proposed additions and are
marked **Proposed**.

## Purpose

This document specifies a small, bounded, deterministic data-engineering
example that takes a fixed PostgreSQL source table through incremental
connector ingestion, transformation, schema and quality checks, a versioned
dataset contract, and promotion to a production branch. It exercises:

- incremental cursor ingestion with durable checkpoints and deterministic
  sharded NDJSON output;
- a source schema change that blocks ingestion with `schema_changed`, its
  investigation, explicit checkpoint reset, and recovery as a fresh baseline;
- an incremental update that carries a bad record through transformation and
  is rejected by the pipeline quality gate, followed by quality/quarantine
  investigation and source-data recovery;
- a recovery run that produces the next curated dataset version, passes the
  dataset contract and quality gate, and is promoted with reviewed plan/apply
  pins and audit evidence; and
- an optional S3-compatible connector substitution that produces the same
  curated dataset digests.

The example is one loopback host with a disposable process-backend daemon, a
generated deterministic fake PostgreSQL protocol server, and the host Python
3 runtime. It requires no Docker, Kubernetes, network access, cloud account,
or real database. It does not replace the connector operator contracts in
[PostgreSQL source connector](../connectors/postgres-connector.md) and
[S3-compatible source connector](../connectors/s3-connector.md).

Grounding references:

- [Source connectors](../connectors/README.md), [PostgreSQL source connector](../connectors/postgres-connector.md),
  and [S3-compatible source connector](../connectors/s3-connector.md)
- [Declarative project definitions](../guides/project-definition.md) and
  [Pipelines in depth](../guides/pipelines.md)
- [Pipeline quality gates](../reference/quality-gates.md)
- [Failure recovery](../guides/failure-recovery.md)
- [Dataset contracts and drift](../guides/dataset-contracts.md)
- [Dataset promotion](../guides/promotion.md) and the
  [rollback runbook](../operations/rollback-runbook.md)
- [JSON output contracts](../reference/json-contracts.md) and
  [CLI reference](../reference/cli-reference.md)
- [Documentation conventions](../documentation-conventions.md)
- The sibling [local document-intelligence example specification](local-document-intelligence-specification.md)

## 1. Example assets

### 1.1 Proposed additions

All of the following are **Proposed** and do not exist until the example is
implemented:

| Proposed path | Purpose |
| --- | --- |
| `examples/data-engineering/README.md` | Short operator walkthrough and expected results for the example. |
| `examples/data-engineering/connectors/orders-postgres.yaml` | Reference PostgreSQL connector declaration; the driver rewrites the loopback port in a work copy. |
| `examples/data-engineering/connectors/orders-s3.yaml` | Optional S3-compatible substitution declaration; the driver rewrites the endpoint port in a work copy. |
| `examples/data-engineering/fixtures/orders-state-v1.json` | Initial source schema (int4 `amount_cents`) and four rows. |
| `examples/data-engineering/fixtures/orders-state-schema-change.json` | Widened source schema (int8 `amount_cents`) and the same four rows. |
| `examples/data-engineering/fixtures/orders-state-quality-failure.json` | Incremental update plus one non-positive-amount row. |
| `examples/data-engineering/fixtures/orders-state-recovered.json` | Repaired incremental state with five valid rows. |
| `examples/data-engineering/contracts/orders-curated-v1.json` | Path-scoped version 1 dataset contract for the curated dataset. |
| `examples/data-engineering/expected/outcomes.json` | Machine-readable expected digests, manifest digests, record counts, and failure assertions. |
| `examples/data-engineering/scripts/fake_postgres.py` | Deterministic minimal PostgreSQL protocol 3.0 server used only by this example. |
| `examples/data-engineering/scripts/fake_s3.py` | Optional deterministic unversioned S3-compatible HTTP server for the substitution profile. |
| `examples/data-engineering/scripts/curate.py` | Deterministic raw-shard-to-curated-shard transform. |
| `examples/data-engineering/scripts/check_orders.py` | Curated-dataset quality-check command. |
| `examples/data-engineering/run_example.py` | Local driver/verifier: starts the fake source and disposable daemon, runs the scenario, verifies expected results, and cleans up. |
| `scripts/data-engineering-example-test.sh` and Make target `test-data-engineering-example` | Bounded automated verification entry point that builds a temporary CLI binary and runs the driver. |

No existing fixture, connector, script, Go source, or CLI contract is modified.
`docs/README.md` navigation registration is integrated separately by the
parent changeset.

## 2. Runtime model and local environment

The example runs on one loopback host with no Docker, network, or external
database:

- Build the current CLI: `CGO_ENABLED=0 go build -trimpath -o /tmp/sandman-data-engineering .`
  (or use an installed `sandman` binary), and use host Python 3 (3.12 is the
  reference runtime).
- Start a disposable control plane on an ephemeral loopback port with a
  temporary state directory:

  ```sh
  sandman daemon \
    -state "$WORK/state" \
    -port "$PORT" \
    -bind 127.0.0.1 \
    -no-mdns \
    -name data-engineering \
    -runner process \
    -job-retention 0 \
    -job-view-retention 0
  ```

  Wait until `sandman -addr 127.0.0.1:$PORT version` answers with daemon
  information (not an unreachable message), and terminate the daemon in a
  cleanup trap.
- Set the deterministic environment for every command and transform:
  `PYTHONDONTWRITEBYTECODE=1`, `PYTHONHASHSEED=0`, `TZ=UTC`, `LC_ALL=C.UTF-8`,
  and `LANG=C.UTF-8`. Clear inherited `SANDMAN_ADDR`, `SANDMAN_AUTH_*`, and
  other host control-plane variables before starting children, and address the
  disposable daemon explicitly with `-addr 127.0.0.1:$PORT`.
- The default process backend runs unplaced jobs with host `python3`; the
  project's declared image `python:3.12-slim` is required by the schema and
  recorded as the declared image but is never pulled or run.
- The process backend translates container-style `/tmp` paths in command
  arguments to the job temporary directory. If the checkout lives under
  `/tmp`, the driver must expose the example assets through a stable non-`/tmp`
  symlink (for example under `$HOME` or `/dev/shm`) and use that absolute path
  in generated project commands and environment values.
- Create connector credentials out of band in the disposable daemon. The
  driver generates a random ephemeral password (or other inert test value) and
  never writes it into the repository or logs:

  ```sh
  printf '{"password":"%s"}\n' "$PG_PASSWORD" | \
    sandman -addr 127.0.0.1:$PORT secret create pg-password -
  ```

  The checked-in connector declaration carries only `password.secretRef:
  pg-password`. `connector status` reports the secret by name and outcome and
  never returns its value.

## 3. Deterministic source fixture and fake PostgreSQL server

### 3.1 Source schema and rows

The fixture is one `orders` result with five ordered columns. Columns,
ordinals, type names, wire OIDs, type sizes, and type modifiers are part of the
PostgreSQL result schema fingerprint and therefore part of the expected
manifest:

| Ordinal | Name | `type` | `typeOid` | `typeSize` | `typeModifier` |
| --- | --- | --- | --- | --- | --- |
| 1 | `id` | `int4` | `23` | `4` | `-1` |
| 2 | `updated_at` | `timestamptz` | `1184` | `8` | `-1` |
| 3 | `customer_id` | `text` | `25` | `-1` | `-1` |
| 4 | `status` | `text` | `25` | `-1` | `-1` |
| 5 | `amount_cents` | `int4` | `23` | `4` | `-1` |

The source states use text wire values (`updated_at` values canonicalize to
UTC RFC3339Nano, integers canonicalize to canonical JSON numbers):

| State | Rows (`id`, `updated_at`, `customer_id`, `status`, `amount_cents`) | Purpose |
| --- | --- | --- |
| v1 (`orders-state-v1.json`) | `1001, 2026-01-05T09:00:00Z, cust-01, paid, 1250`; `1002, 2026-01-05T09:05:00Z, cust-02, new, 4999`; `1003, 2026-01-05T09:10:00Z, cust-01, shipped, 3050`; `1004, 2026-01-05T09:15:00Z, cust-03, cancelled, 999` | Initial baseline; schema fingerprint `808c8f54d03747343a552a53aebc270ab63a69f5a5184623b06f5e6ad72bf0a1`. |
| schema change (`orders-state-schema-change.json`) | Same four rows; column 5 changes to `type: int8`, `typeOid: 20`, `typeSize: 8`. | Triggers connector `schema_changed`; schema fingerprint `efdfbe8a04c9493ca1f9d4d04258277f82e2fc3021093ac01ae914d3db77c6c8`. |
| quality failure (`orders-state-quality-failure.json`) | Rows above with `1002` updated to `2026-01-06T09:00:00Z, cust-02, paid, 4999`, and new row `1005, 2026-01-06T09:05:00Z, cust-04, new, 0`. Schema remains int8. | Incremental update; curated row 1005 fails the quality gate. |
| recovered (`orders-state-recovered.json`) | Same five rows, with `1005` updated to `2026-01-06T09:10:00Z, cust-04, new, 1299`. Schema remains int8. | Incremental repair; produces the v2 curated dataset. |

Each fixture JSON file has the shape
`{"schemaVersion": 1, "columns": [...], "rows": [[...], ...]}` where `columns`
uses the canonical `PostgresColumn` field names above and each row is an array
of wire text values in column order. The fake server reads the current fixture
file for every new connection, so the driver can atomically replace the
fixture between connector runs without restarting the daemon or source.

The connector writes cursor-mode rows by primary-key hash shard
(`sha256('[{"type":"number","value":"<id>"}]')` first four digest bytes
interpreted as a big-endian unsigned 32-bit integer modulo 16, equivalently
the fourth digest byte modulo 16). For the fixture IDs: `1001` and `1004` →
shard `12`; `1002` → shard `03`; `1003` → shard `02`; `1005` → shard `15`.
Only non-empty shards are materialized and listed in the manifest.

### 3.2 Proposed fake PostgreSQL server contract

**Proposed** `examples/data-engineering/scripts/fake_postgres.py` is a
stdlib-only, deterministic minimal PostgreSQL protocol 3.0 server modeled on
the in-repo integration fake (`rootFakePG` in
`connectors_postgres_integration_test.go`). It listens on
`127.0.0.1:<ephemeral-port>`, accepts one command-line fixture path, and:

- accepts startup packets, trust authentication, and reports `ReadyForQuery`;
- answers the read-only setup simple queries (`SET SESSION CHARACTERISTICS AS
  TRANSACTION READ ONLY`, `SET statement_timeout`, timezone `SET`, and the
  superuser check returning `f`), begins and rolls back read-only
  transactions, and refuses other simple user queries with a deterministic
  error;
- supports extended-query `Parse`/`Bind`/`Describe`/`Execute`/`Sync` for
  schema introspection and the connector's keyset page query, including
  `LIMIT` and typed `orderBy`/`primaryKey` cursor parameters over
  `(updated_at, id)`; and
- returns the current fixture columns and rows sorted by `(updated_at, id)`
  with a strict `> (updated_at, id)` cursor filter and no time-dependent
  values.

It is a protocol fixture, not a PostgreSQL release claim, and is never exposed
beyond loopback.

## 4. Connector declaration and incremental ingestion

### 4.1 Proposed PostgreSQL connector declaration

**Proposed** `examples/data-engineering/connectors/orders-postgres.yaml`
(checked-in host port is `5432`; the driver copies it to `$WORK/connectors/`
with the fake server's ephemeral port substituted):

```yaml
apiVersion: sandman.connectors/v1
kind: Connector
name: orders-postgres
description: Incremental cursor mirror of the example orders table.
source:
  type: postgres
  host: 127.0.0.1
  port: 5432
  database: analytics
  sslMode: disable
  username: reporter
  password:
    secretRef: pg-password
  extraction:
    mode: cursor
    query: "SELECT id, updated_at, customer_id, status, amount_cents FROM orders"
    orderBy: [updated_at, id]
    primaryKey: [id]
    overlap: 0s
    pageSize: 100
    maxRowsPerCommit: 100
    maxBytesPerCommit: 1MiB
    outputFormat: ndjson
target:
  repository: orders-raw
  branch: master
  pathPrefix: rows
schedule:
  mode: manual
policy:
  timeout: 30s
  retry:
    maxAttempts: 1
    initialBackoff: 100ms
    maxBackoff: 1s
limits:
  maxPages: 100
  maxObjects: 1000
  maxBytes: 4MiB
```

`sslMode: disable` is permitted only for loopback hosts; the example uses only
`127.0.0.1`. `connector validate` runs locally without a daemon and must report
`valid: true`, `sourceType: postgres`, and a stable `specHash` and
`sourceIdentityHash`.

The connector publishes deterministic canonical NDJSON rows with sorted keys
and explicit nulls under `rows/shards/shard-NN.ndjson` plus
`.sandman/connector-manifest.json` (`schemaVersion: 1`, `provider: postgres`,
`mode: cursor`, schema and fingerprint, primary key, shard metadata, row count,
and total bytes). Target branch updates are compare-and-swap commits; a
checkpoint never advances ahead of committed data.

### 4.2 Ingestion lifecycle and recovery contracts exercised

The driver creates the connector (`sandman connector create`), runs manual
synced runs with `sandman connector run orders-postgres --wait --json`, and
waits for downstream jobs with `sandman flush commit orders-raw@master
--timeout 5m`. Expected connector lifecycle behavior:

| Step | Source state | Expected connector result |
| --- | --- | --- |
| Initial baseline | v1, int4 | `state: succeeded`, `targetCommit` non-empty, `branchHeadBefore: ""`, `counts.rows: 4`, `counts.added: 4`, `counts.files: 3`; raw tree digest `74b2c678cf96809a25a5585aaafd85e3dd5af2ebaa3d59e5bf3b990af76c13ed`. |
| No-op rerun | v1 unchanged | `state: succeeded`, `targetCommit: ""` (no new commit), branch head and checkpoint unchanged. |
| Schema-change failure | schema change, int8 | CLI exits 1; run record `state: failed`, `error.code: schema_changed`, `error.retryable: false`, `targetCommit: ""`; `connector status` checkpoint `committedHead` remains the v1 raw commit; no downstream job is triggered and no branch moves. |
| Checkpoint reset | schema change, int8 | `sandman connector reset-checkpoint orders-postgres --confirm --json` returns status with empty checkpoint `committedHead` and `committedManifestDigest`; reset history records the prior values; produced commits remain. |
| Fresh baseline | schema change, int8 | `state: succeeded`, `branchHeadBefore` equal to the v1 raw commit, new `targetCommit`; `counts.rows: 4`, `counts.added: 4`, `counts.files: 3`; raw tree digest `0b08cd7e4ad657a43221c4c8b30b003e2ef96d25613cf35db163b9a1086de6f2`; schema fingerprint and manifest digest change, shard files are byte-identical to v1. |
| Incremental failure run | quality failure, int8 | `state: succeeded`, `targetCommit` non-empty, `branchHeadBefore` equal to the fresh baseline commit; `counts.rows: 2`, `counts.added: 1`, `counts.modified: 1`, `counts.files: 2`; raw tree digest `358d535da32355310370ba9d4fb854f05c7993c6dac274682d132abc132e3cd1`. |
| Incremental recovery run | recovered, int8 | `state: succeeded`, `targetCommit` non-empty; `counts.rows: 1`, `counts.added: 0`, `counts.modified: 1`, `counts.files: 1`; raw tree digest `966a2c798f7eb547d0b4cd70509c9d2e490faa81734f83835e735bceb1cd9d08`. |

Schema-change investigation uses read-only connector commands:

```sh
sandman connector status orders-postgres --json
sandman connector runs orders-postgres --limit 10 --json
sandman connector inspect orders-postgres --json
sandman get orders-raw@master -o "$WORK/raw-inspect"
```

The status and run history must show `schema_changed` with the prior
checkpoint and branch head intact. Recovery actions are explicit:

- **If the source change is intended and compatible** (here an `int4` to
  `int8` widening that leaves the curated mapping valid), run
  `sandman connector reset-checkpoint orders-postgres --confirm --json`, then
  rerun the connector. The next run is a fresh baseline on top of the current
  branch head; it never force-moves or rewrites history. Its manifest has the
  new schema fingerprint and identical shard bytes, so downstream curation
  re-verifies without changing the curated dataset.
- **If the source change is unintended**, restore the declared result schema
  and rerun without reset; the unchanged checkpoint fingerprint allows the
  cursor run to resume. Do not edit checkpoints or manifests by hand.

Cursor-mode limitations apply: updates must arrive with monotonically
increasing `orderBy` keys (or within the configured `overlap` window), and
cursor mode never infers deletions. The fixture uses strictly increasing
`updated_at` values and no deletes; a production table needing delete
detection uses PostgreSQL full-snapshot mode and its own reconciler.

## 5. Transform, quality checks, and dataset contract

### 5.1 Proposed transform project and script

**Proposed** `examples/data-engineering/scripts/curate.py` reads each matched
raw shard file (`$raw_shards/rows/shards/shard-NN.ndjson`), verifies each line
is a JSON object with exactly the keys `id`, `updated_at`, `customer_id`,
`status`, and `amount_cents` (otherwise printing
`ERROR reason=schema_mismatch datum=rows/shards/shard-NN.ndjson` to stderr and
exiting 2), maps each row to the canonical curated record, sorts records by
`orderId`, and writes compact sorted-key UTF-8/LF JSONL to
`$OUT/orders/shard-NN.jsonl`. Curated record shape:

```json
{"amountCents":1250,"currency":"USD","customerId":"cust-01","orderId":1001,"schemaVersion":1,"status":"paid","updatedAt":"2026-01-05T09:00:00Z"}
```

Values are copied from the raw row (`id` → `orderId`, `customer_id` →
`customerId`, `amount_cents` → `amountCents`, `updated_at` → `updatedAt`);
`schemaVersion` is `1` and `currency` is `USD`. The transform deliberately
writes business-invalid values (for example non-positive `amountCents`) so the
quality gate, not the datum transform, is the rejection boundary. Structural
schema mismatch is a datum failure (`schema_mismatch`), separate from quality.

**Proposed** project materialization: the driver materializes one project
file under `$WORK/projects/data-engineering.yaml` using unchanged absolute
paths to the checkout scripts:

```yaml
apiVersion: sandman/v1
kind: Project
name: data-engineering-curate
repos:
  - name: orders-raw
    description: Raw NDJSON shards published by the source connector.
  - name: quarantine
    description: Failed quality-gate outputs retained as evidence.
images:
  - name: data-tools
    image: python:3.12-slim
inputs:
  - name: raw_shards
    repo: orders-raw
    branch: master
    glob: "/rows/shards/shard-*.ndjson"
pipelines:
  - name: curate
    image: data-tools
    input: raw_shards
    cmd: ["python3", "<repo>/examples/data-engineering/scripts/curate.py"]
    env:
      PYTHONDONTWRITEBYTECODE: "1"
      PYTHONHASHSEED: "0"
      TZ: UTC
      LC_ALL: C.UTF-8
      LANG: C.UTF-8
    outputBranch: candidate
    datumTries: 1
    datumTimeout: 1m
    jobTimeout: 5m
    quality:
      minFiles: 1
      minDatums: 1
      maxFailureRatio: 0
      requiredPaths:
        - "orders/shard-*.jsonl"
      checks:
        - name: orders-quality
          command:
            - python3
            - "<repo>/examples/data-engineering/scripts/check_orders.py"
            - --root
            - .
          timeout: 1m
      quarantine:
        enabled: true
        onFailure: quarantine
        repository: quarantine
        branch: quarantine/out
        pathPrefix: .quarantine
```

The declared quarantine branch `quarantine/out` is normalized by the control
plane to the single store branch `quarantine-out`; quarantine evidence paths
are prefixed `.quarantine`. Validate offline with `sandman validate
"$WORK/projects/data-engineering.yaml" --json`, apply with `sandman apply
"$WORK/projects/data-engineering.yaml" --json`, and verify the pipeline is
running.

**Proposed** `examples/data-engineering/scripts/check_orders.py --root .`
scans `orders/shard-*.jsonl` in sorted path order, parses every JSONL line,
and checks: exact curated key set; `schemaVersion == 1`; unique positive
`orderId`; `customerId` matching `cust-[0-9]{2}`; `status` in `new`, `paid`,
`shipped`, `cancelled`; `currency == "USD"`; positive `amountCents`; and
`updatedAt` matching UTC RFC3339 seconds `YYYY-MM-DDTHH:MM:SSZ`. On any
violation it prints `check_orders: orderId=<id> <reason> (<detail>)` to
stderr and finishes with `check_orders: FAILED with <n> error(s)` and exit 1.
For the quality-failure state the exact failing line is
`check_orders: orderId=1005 amount_not_positive (0 <= 0)` with one error. A
passing run exits 0 and prints `check_orders: OK`.

### 5.2 Proposed dataset contract

**Proposed** `examples/data-engineering/contracts/orders-curated-v1.json`:

```json
{
  "apiVersion": "sandman.contracts/v1",
  "kind": "DatasetContract",
  "name": "orders-curated",
  "description": "Curated order rows for the data-engineering example.",
  "format": {"type": "jsonl"},
  "schema": {
    "fields": [
      {"name": "schemaVersion", "type": "int64", "constraints": {"enum": [1]}},
      {"name": "orderId", "type": "int64", "constraints": {"minimum": 1}},
      {"name": "customerId", "type": "string", "constraints": {"minLength": 1, "maxLength": 16}},
      {"name": "status", "type": "string", "constraints": {"enum": ["new", "paid", "shipped", "cancelled"]}},
      {"name": "currency", "type": "string", "constraints": {"enum": ["USD"]}},
      {"name": "amountCents", "type": "int64", "constraints": {"minimum": 1}},
      {"name": "updatedAt", "type": "string", "constraints": {"pattern": "^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z$"}}
    ],
    "primaryKey": ["orderId"]
  },
  "compatibility": {"mode": "backward"},
  "expectations": {
    "recordCount": {"min": 1, "max": 100},
    "maxNullRatio": 0,
    "fieldExpectations": {"orderId": {"unique": true}}
  }
}
```

The document validates offline with `sandman contract validate -f ...` and
has canonical content hash
`8c06739dea2ee4ca17868a8e339e9b7c1e7d6871d8ad33223e912b8a988f883d`.
`contract apply` assigns immutable version `1`. Bind the contract to the
canonical dataset path:

```sh
sandman contract bind \
  --contract orders-curated \
  --repo curate --branch master \
  --path 'orders/*.jsonl'
```

Before promoting `curate@candidate`, evaluate the bound contract explicitly on
the candidate revision:

```sh
sandman contract check curate@candidate \
  --contract orders-curated \
  --path 'orders/*.jsonl' --json
```

For v1 (`profile.records: 4`) and v2 (`profile.records: 5`) the report must
have `outcome: "pass"`, `complete: true`, `truncated: false`, `gaps: []`,
checks `format`/`schema`/`compatibility`/`expectations` all `passed`, and
`drift` `skipped`. The contract is evaluated explicitly with `--path` because
the contract selects the curated JSONL files only, not any other repository
content.

## 6. Scenario phases and recovery actions

### 6.1 Phase 1 — initial dataset (v1)

1. Create the `pg-password` secret, validate/create `orders-postgres`, and
   validate/apply the `curate` project.
2. Write `orders-state-v1.json` to the fake server fixture path and run
   `sandman connector run orders-postgres --wait --json`; wait with
   `sandman flush commit orders-raw@master --timeout 5m`.
3. Assert raw tree digest `74b2c678...`, a successful `curate` job with all
   three raw shard datums processed, passing quality report checks
   `minFiles`/`minDatums`/`maxFailureRatio`/`requiredPaths`/`orders-quality`,
   and curated tree digest `30bd66a4b9f2a123cc9b75fd99befdb9e856448cf167ec04c32b8f62db6d7095`.
4. Run the path-scoped contract check on `curate@candidate` (4 records).
5. Bootstrap the destination branch from the verified candidate because
   promotion requires an existing destination branch with a finished head:

   ```sh
   sandman branch create curate master "$CURATE_V1"
   ```

6. Run the connector again with the same source state and assert `state:
   succeeded`, `targetCommit: ""`, no new raw commit, and no new pipeline
   output.

### 6.2 Phase 2 — source schema change, investigation, and reset recovery

1. Atomically replace the fake server fixture with
   `orders-state-schema-change.json` (int8 `amount_cents`, same rows).
2. Run `sandman connector run orders-postgres --wait --json` and accept the
   expected CLI exit 1. The run record must be `state: failed`,
   `error.code: schema_changed`, `error.retryable: false`, `targetCommit: ""`;
   the checkpoint head must remain the v1 raw commit and no `curate` job or
   branch move may result.
3. Investigate with `connector status`, `connector runs`, and `connector
   inspect`; confirm the changed result schema is the intended backward-
   compatible widening and that the curated mapping remains valid. Do not
   mutate the connector checkpoint manually.
4. Recover with an explicit fresh baseline:

   ```sh
   sandman connector reset-checkpoint orders-postgres --confirm --json
   sandman connector run orders-postgres --wait --json
   sandman flush commit orders-raw@master --timeout 5m
   ```

   Assert the reset status has empty checkpoint head/manifest, the next run
   succeeds with `branchHeadBefore` equal to the prior raw head and raw tree
   digest `0b08cd7e...`, and the curated candidate tree digest remains
   `30bd66a4...`. A downstream `curate` job may skip unchanged datums and
   carry output forward; it must settle without a quality failure and leave
   `curate@master` at v1.

### 6.3 Phase 3 — incremental update and failed quality check

1. Replace the fixture with `orders-state-quality-failure.json`: row `1002`
   changes to `paid` at `2026-01-06T09:00:00Z`, and new row `1005` has
   `amount_cents: 0` at `2026-01-06T09:05:00Z`.
2. Run the connector; assert the incremental run succeeds with `counts.rows:
   2`, `counts.added: 1`, `counts.modified: 1`, `counts.files: 2`, and raw
   tree digest `358d535d...`; wait for the `curate` job to settle.
3. Expected failure and quarantine behavior:
   - The `curate` job settles `failure` with `quality.state:
     "quarantined"`, `quality.passed: false`, `quality.quarantined: true`, and
     `failedChecks` containing `orders-quality` (not `maxFailureRatio`: all
     datums executed successfully and the custom quality check rejected the
     staged output).
   - `quality.quarantine` records `enabled: true`, `policy: "quarantine"`,
     `attempted: true`, `repository: "quarantine"`, `branch:
     "quarantine-out"`, `pathPrefix: ".quarantine"`, a quarantine commit id,
     and no error.
   - The quarantine commit contains the full staged curated output under
     `.quarantine/orders/shard-*.jsonl` (four files including the bad shard);
     the payload tree digest after stripping `.quarantine/` is
     `619f1d46ceeff69cee57efdac728621af37958bb68777ee5dee8e4e718c59b66`.
     `curate@candidate` and `curate@master` remain at v1, no downstream job is
     triggered, and the promoted branch does not move.
4. Investigation is read-only and must not disable checks or edit
   quarantine:

   ```sh
   sandman job list curate --json
   sandman job inspect "$FAILED_JOB" --json
   sandman explain job "$FAILED_JOB" --json
   sandman logs "$FAILED_JOB"
   sandman datum list "$FAILED_JOB"
   sandman get quarantine@quarantine-out -o "$WORK/quarantine"
   sandman contract check quarantine@quarantine-out \
     --contract orders-curated --path '.quarantine/orders/*.jsonl' --json
   ```

   Assert `recovery.failure.category: "quality_rejected"`,
   `recovery.output.state: "abandoned"`, `recovery.promotion.status:
   "blocked"` with `quality_rejected` in the promotion reasons, logs
   containing `check_orders: orderId=1005 amount_not_positive (0 <= 0)` and
   `check_orders: FAILED with 1 error(s)`, and a failing contract report
   (`outcome: "fail"`, `complete: true`, schema check `failed`, finding
   `schema_constraint_violation` on `amountCents`). The failed job summary is
   advisory; `sandman promote plan` remains the authoritative promotion
   decision.
5. Recover by repairing the source, not the quality contract: replace the
   fixture with `orders-state-recovered.json` (row `1005` amount `1299` at
   `2026-01-06T09:10:00Z`), then run the connector again and wait:

   ```sh
   sandman connector run orders-postgres --wait --json
   sandman flush commit orders-raw@master --timeout 5m
   ```

   The cursor run picks only changed row `1005` (`counts.rows: 1`,
   `counts.modified: 1`, `counts.files: 1`, raw tree digest `966a2c79...`).
   The new `curate` candidate has five valid rows, passes `orders-quality`
   with `quality.state: "passed"`, `failedChecks: []`, and curated tree digest
   `64d7938ac605a41b0af240523ecc21dc9555bbdf1e07d985242333c553c90cf5`.

### 6.4 Phase 4 — contract check, promotion plan/apply, and audit

1. Run the path-scoped contract check on the recovered `curate@candidate` and
   require `outcome: "pass"` with `profile.records: 5`.
2. Preview and apply the promotion with reviewed pins:

   ```sh
   sandman promote plan curate@candidate --to curate@master \
     --validation-policy require --json
   # Read expectedDestinationHead (v1), resultRevision (v2 candidate),
   # and planHash from the plan.
   sandman promote apply curate@candidate --to curate@master \
     --expect-head "$V1_CURATE_COMMIT" \
     --expect-plan "$PLAN_HASH" \
     --validation-policy require \
     --idempotency-key data-engineering-orders-v2 --json
   ```

   Expected plan: `action: "promote"`, `dryRun: true`, `applyable: true`,
   `blocking: []`, `expectedDestinationHead` equal to the v1 curated commit,
   `resultRevision` equal to the v2 candidate commit, `validation.outcome:
   "passed"`, and a 64-hex lowercase `planHash`. Expected apply record:
   `action: "promote"`, `status: "completed"`, `idempotencyKey:
   "data-engineering-orders-v2"`, `error: null`, `result.applied: true`,
   `result.branchMoved: true`, `destination.priorHead` equal to v1,
   `destination.resultingHead` and `resultRevision` equal to the v2 commit,
   and a passed validation outcome with no required failed/unavailable checks.
3. Assert `curate@master` resolves to the v2 commit and its tree digest is
   `64d7938a...`. Inspect the audit record with `sandman promote inspect
   <promotion-id> --json` and list records with `sandman promote list
   --destination curate@master --json`; both must show the completed promotion.
4. Optional post-promotion rollback, outside the default driver path, follows
   the [dataset promotion rollback contract](../guides/promotion.md): preview
   `sandman promote rollback curate@master --dry-run --json`, review
   `expectedDestinationHead`/`resultRevision`/`planHash`, then apply with
   `--downstream none` and a unique idempotency key. Rollback never rewrites
   history and the v2 commit remains readable.

## 7. Deterministic expected results

Tree digest definition: SHA-256 over the concatenation of sorted lines
`<relative_path>\t<byte_size>\t<file_sha256>\n` for every regular file in the
tree; no timestamps, random IDs, or host paths appear in outputs. Commit IDs
vary between runs and are never asserted literally; assert branch content,
tree digests, job/quality/contract fields, and audit semantics. Stage outputs
are canonical UTF-8/LF JSON/JSONL.

### 7.1 Raw connector tree and manifest digests

| State | Schema fingerprint | Manifest SHA-256 | Raw tree SHA-256 | Present shards (SHA-256) |
| --- | --- | --- | --- | --- |
| v1 (int4) | `808c8f54...72bf0a1` | `1aac44caa7fab24d54faa62c0bf5ce38ca6872cc4fc9ce2e6b7b179e8d908bcf` | `74b2c678cf96809a25a5585aaafd85e3dd5af2ebaa3d59e5bf3b990af76c13ed` | `02` `3b5bc69a...289423`; `03` `c97973a2...071497`; `12` `c9c4ab1a...84350f` |
| schema change (int8) | `efdfbe8a...b77c6c8` | `4c65a451d8b618b81daed71603599876540329e90071374575a22ec10bc0342d` | `0b08cd7e4ad657a43221c4c8b30b003e2ef96d25613cf35db163b9a1086de6f2` | identical shard files |
| quality failure (int8) | `efdfbe8a...b77c6c8` | `164799a7fb7bced676541d10dcb96de15c68ee9c8383cdf9cfd6a94efd71bebd` | `358d535da32355310370ba9d4fb854f05c7993c6dac274682d132abc132e3cd1` | `02` `3b5bc69a...289423`; `03` `0eab5e09...8f2cc3`; `12` `c9c4ab1a...84350f`; `15` `6493bcb6...0c743f` |
| recovered (int8) | `efdfbe8a...b77c6c8` | `3dd5a273f7e8a9918feb9decffed79c5e51efb493974da17549f3ab543eab2e9` | `966a2c798f7eb547d0b4cd70509c9d2e490faa81734f83835e735bceb1cd9d08` | `15` `424d9900...e63ae3`; `02`/`03`/`12` unchanged |

### 7.2 Curated dataset and quarantine digests

| State | Files | Curated tree SHA-256 | Records |
| --- | --- | --- | --- |
| v1 | `orders/shard-02.jsonl` (`3c54e50c...29a608`), `orders/shard-03.jsonl` (`35dffa08...92be9e`), `orders/shard-12.jsonl` (`daa16096...13556d`) | `30bd66a4b9f2a123cc9b75fd99befdb9e856448cf167ec04c32b8f62db6d7095` | 4 |
| quality failure staged/quarantine payload | `orders/shard-02.jsonl` unchanged, `orders/shard-03.jsonl` (`624d4c6b...11f877`), `orders/shard-12.jsonl` unchanged, `orders/shard-15.jsonl` (`9ef09400...0b5b4c`) | `619f1d46ceeff69cee57efdac728621af37958bb68777ee5dee8e4e718c59b66` | 5 (rejected) |
| v2 recovered | `orders/shard-02.jsonl` unchanged, `orders/shard-03.jsonl` unchanged from failure state, `orders/shard-12.jsonl` unchanged, `orders/shard-15.jsonl` (`287c3542...162154`) | `64d7938ac605a41b0af240523ecc21dc9555bbdf1e07d985242333c553c90cf5` | 5 |

The quarantine commit lives on `quarantine@quarantine-out` under
`.quarantine`; stripping the `.quarantine/` prefix yields the staged payload
tree digest above.

### 7.3 Checks, contract, and audit expectations

| Check | Expected |
| --- | --- |
| Connector schema change | Run `state: failed`, `error.code: schema_changed`, `retryable: false`, empty `targetCommit`; checkpoint head unchanged; no downstream job/branch move. |
| Connector reset recovery | Reset returns empty checkpoint head/manifest and records reset history; next run succeeds as fresh baseline with new raw tree digest `0b08cd7e...` and 4 rows. |
| Incremental raw run | Quality-failure state run succeeds with 2 rows (1 added, 1 modified) and raw tree digest `358d535d...`; recovery state run succeeds with 1 modified row and raw tree digest `966a2c79...`. |
| Failed quality job | `state: failure`; `quality.state: "quarantined"`, `passed: false`, `quarantined: true`; `failedChecks` includes `orders-quality`; logs include `check_orders: orderId=1005 amount_not_positive (0 <= 0)` and `check_orders: FAILED with 1 error(s)`; quarantine commit on `quarantine@quarantine-out` with payload digest `619f1d46...`; `curate@candidate` and `curate@master` unchanged; `recovery.failure.category: "quality_rejected"`, `recovery.promotion.status: "blocked"` with `quality_rejected` reason. |
| Quarantine contract check | `contract check quarantine@quarantine-out --contract orders-curated --path '.quarantine/orders/*.jsonl' --json` reports `outcome: "fail"`, `complete: true`, schema check `failed`, `schema_constraint_violation` on `amountCents`. |
| Passing quality and contract | Recovered `curate` job `state: success`; quality report checks pass; contract check on `curate@candidate` reports `pass`, `complete: true`, `gaps: []`, format/schema/compatibility/expectations passed, drift skipped, `profile.records: 5`; contract hash `8c06739d...f883d`. |
| Promotion | Plan `applyable: true`, `blocking: []`, `expectedDestinationHead` v1, `resultRevision` v2, `validation.outcome: "passed"`; apply `status: "completed"`, `result.applied: true`, `result.branchMoved: true`, prior head v1, resulting head/resultRevision v2; audit inspect/list show the record; `curate@master` tree digest `64d7938a...`. |

### 7.4 Proposed expected-outcomes manifest

**Proposed** `examples/data-engineering/expected/outcomes.json` encodes the
values above in stable JSON, for example:

```json
{
  "schemaVersion": 1,
  "connector": "orders-postgres",
  "contract": {
    "name": "orders-curated",
    "version": 1,
    "hash": "8c06739dea2ee4ca17868a8e339e9b7c1e7d6871d8ad33223e912b8a988f883d",
    "records": {"v1": 4, "v2": 5}
  },
  "states": {
    "v1": {
      "rawTreeSha256": "74b2c678cf96809a25a5585aaafd85e3dd5af2ebaa3d59e5bf3b990af76c13ed",
      "rawManifestSha256": "1aac44caa7fab24d54faa62c0bf5ce38ca6872cc4fc9ce2e6b7b179e8d908bcf",
      "curatedTreeSha256": "30bd66a4b9f2a123cc9b75fd99befdb9e856448cf167ec04c32b8f62db6d7095"
    },
    "schemaChange": {
      "rawTreeSha256": "0b08cd7e4ad657a43221c4c8b30b003e2ef96d25613cf35db163b9a1086de6f2",
      "rawManifestSha256": "4c65a451d8b618b81daed71603599876540329e90071374575a22ec10bc0342d",
      "schemaFingerprint": "efdfbe8a04c9493ca1f9d4d04258277f82e2fc3021093ac01ae914d3db77c6c8"
    },
    "qualityFailure": {
      "rawTreeSha256": "358d535da32355310370ba9d4fb854f05c7993c6dac274682d132abc132e3cd1",
      "stagedTreeSha256": "619f1d46ceeff69cee57efdac728621af37958bb68777ee5dee8e4e718c59b66",
      "failedOrderId": 1005,
      "failureReason": "amount_not_positive",
      "failureLine": "check_orders: orderId=1005 amount_not_positive (0 <= 0)"
    },
    "recovered": {
      "rawTreeSha256": "966a2c798f7eb547d0b4cd70509c9d2e490faa81734f83835e735bceb1cd9d08",
      "curatedTreeSha256": "64d7938ac605a41b0af240523ecc21dc9555bbdf1e07d985242333c553c90cf5"
    }
  },
  "quarantine": {
    "repository": "quarantine",
    "branch": "quarantine-out",
    "pathPrefix": ".quarantine",
    "payloadTreeSha256": "619f1d46ceeff69cee57efdac728621af37958bb68777ee5dee8e4e718c59b66"
  }
}
```

## 8. Optional connector substitution (S3-compatible)

The same curated dataset and digests can be produced from an S3-compatible
landing bucket when the bucket contains the canonical raw shard objects under
a prefix and the connector targets the same `orders-raw@master` layout. This
substitution is optional and does not change the default PostgreSQL
verification.

**Proposed** `examples/data-engineering/connectors/orders-s3.yaml`:

```yaml
apiVersion: sandman.connectors/v1
kind: Connector
name: orders-s3
description: Incremental S3-compatible mirror of the example shard objects.
source:
  type: s3
  endpoint: http://127.0.0.1:9000
  region: us-east-1
  bucket: orders-raw
  prefix: inbox/
  include: ["*.ndjson"]
  pathStyle: true
  allowInsecureHttp: true
  versioning: disabled
  onDelete: delete
  maxObjectBytes: 1MiB
  credentials:
    accessKeyId:
      secretRef: s3-access-key
    secretAccessKey:
      secretRef: s3-secret-key
target:
  repository: orders-raw
  branch: master
  manifestPath: .sandman/connector-manifest.json
schedule:
  mode: manual
policy:
  timeout: 30s
  retry:
    maxAttempts: 1
    initialBackoff: 100ms
    maxBackoff: 1s
limits:
  maxPages: 100
  maxObjects: 100
  maxBytes: 4MiB
```

The driver creates secrets `s3-access-key` (`{"accessKeyId": ...}`) and
`s3-secret-key` (`{"secretAccessKey": ...}`) and starts a loopback fake S3
server (`scripts/fake_s3.py`) implementing the same minimal unversioned
subset as `rootFakeS3` in `connectors_s3_integration_test.go`: `ListObjectsV2`,
object `GET` with `ETag`/`Content-Length`, and no versioning. The path
prefix is empty, so keys `inbox/rows/shards/shard-NN.ndjson` map to
`rows/shards/shard-NN.ndjson`; the S3 manifest is written at
`.sandman/connector-manifest.json` with `provider: s3`, `versioning: disabled`,
`listingMode: objects`, and items carrying path, key, ETag (quoted first 8
bytes of SHA-256 hex), size, and SHA-256. With those objects and fake ETags,
expected optional raw tree digests are:

| State | Optional S3 raw tree SHA-256 |
| --- | --- |
| v1 | `f79204c09770283ca42896d6fb287cfc9dba9115ff649735be9fe6c39f0f98b0` |
| quality failure | `c0e52350393c26bb83c933e6b64454e57c82bfd13a182e01ddbb1841e6c45f5d` |
| recovered | `f3e18b034952cdb3a82dc8169a69139c62e062d7aa760de1e4dc236b53fd26bb` |

Curated tree digests, curated record content, quality reports, contract
reports, and promotion semantics are identical to the PostgreSQL profile.

Substitution caveats:

- S3 has no result-schema fingerprint or `schema_changed` connector error. A
  source object whose row schema changes is materialized by the S3 connector
  and fails the `curate` datum with `schema_mismatch` (exit 2); recovery is to
  republish the canonical-schema object and rerun (or, for intentional
  evolution, update the transform/contract in a reviewed change). The
  connector-level schema-change drill in §6.2 is PostgreSQL-specific.
- S3 manifest/provider metadata differs, so raw tree digests differ from the
  PostgreSQL profile; only curated digests are shared.
- `onDelete: delete` removes target files when objects disappear, but the
  curated pipeline is append/upsert oriented and has no delete tombstone
  contract in this example. The fixture therefore exercises adds and
  updates only.
- Secrets are scoped to the disposable daemon. `s3-access-key` and
  `s3-secret-key` are created out of band; no value appears in declarations,
  manifests, logs, or status. `allowInsecureHttp` is loopback-only and
  `pathStyle: true` is required for the loopback endpoint.

## 9. Automated verification

### 9.1 Offline checks

```sh
export PYTHONDONTWRITEBYTECODE=1
export PYTHONHASHSEED=0 TZ=UTC LC_ALL=C.UTF-8 LANG=C.UTF-8
sandman connector validate examples/data-engineering/connectors/orders-postgres.yaml --json
sandman connector validate examples/data-engineering/connectors/orders-s3.yaml --json
sandman contract validate -f examples/data-engineering/contracts/orders-curated-v1.json
```

Both connector declarations must validate with `valid: true`; the contract
must validate with `"valid": true` and the expected canonical hash
`8c06739dea2ee4ca17868a8e339e9b7c1e7d6871d8ad33223e912b8a988f883d`.

### 9.2 Proposed one-command daemon verification

**Proposed** implementation command (after the example assets exist):

```sh
CGO_ENABLED=0 go build -trimpath -o /tmp/sandman-data-engineering .
python3 examples/data-engineering/run_example.py \
  --sandman /tmp/sandman-data-engineering --json
```

The driver must:

1. Create a temporary work directory, generate the absolute-path `curate`
   project and the port-substituted connector declaration, start the fake
   PostgreSQL server and a disposable loopback process-backend daemon, wait
   for readiness, and install a cleanup trap that terminates both processes
   and removes temporary state unless `--keep-work` is requested.
2. Create the `pg-password` secret with an ephemeral value, validate/apply the
   project, create the connector, and confirm `connector status` reports the
   secret resolved and state idle/ready with no checkpoint.
3. Run Phase 1: publish v1 through the connector, verify raw tree/manifest
   digests, wait for the `curate` job, verify job/quality report checks and
   curated tree digest, run the contract check (4 records), and bootstrap
   `curate@master` to the v1 candidate. Verify a repeated no-op connector run
   publishes no commit.
4. Run Phase 2: switch to the schema-change fixture, run the connector,
   assert the failed `schema_changed` run and unchanged checkpoint/branch and
   no downstream job, reset the checkpoint, rerun as a fresh baseline, verify
   the new raw digest and unchanged curated digest, and verify no quality
   failure.
5. Run Phase 3: switch to the quality-failure fixture, run the connector,
   wait for the failed `curate` job, assert failed checks, logs, recovery
   summary, quarantine commit/branch/prefix/payload digest, unchanged
   candidate/master, and the failing quarantine contract check.
6. Recover with the recovered fixture, run the connector, wait for the
   passing `curate` job, verify quality report and contract check (5 records)
   and curated tree digest.
7. Run Phase 4: plan/apply the v2 promotion with reviewed head/plan pins and
   idempotency key, verify the completed audit record fields, inspect/list the
   record, and verify `curate@master` resolves to the v2 tree digest.
8. Emit one schema-versioned JSON summary and exit 0 only when every assertion
   passes; fail non-zero naming the failing phase/check and expected/actual
   digest or field. A deliberately corrupted expected digest or fixture row
   must make the command fail non-zero.
9. Optionally accept `--connector s3` and `--outcomes <path>`: the S3 profile
   uses the same scenario ordering with the S3 connector, fake S3 server,
   object fixtures, and shared curated digests/contract checks; `--outcomes`
   supports negative verification of the driver. When `--connector s3` is not
   implemented, the driver must still validate `orders-s3.yaml` offline and
   report the substitution as unverified rather than silently skipping it.

The proposed shell/Make wrapper should build a fresh temporary CLI binary and
invoke the driver, matching
`scripts/local-document-intelligence-example-test.sh` and the
`test-local-document-intelligence` Make target. It must not run the full
`./conformance` suite.

### 9.3 Documentation verification

When this specification or the example README is changed, run:

```sh
scripts/check-markdown-links.sh
scripts/check-terminology.sh
scripts/check-lifecycle-docs-policy.sh --static-only
scripts/check-lifecycle-docs-policy.sh
```

Ensure no generated `__pycache__` directories remain under `examples/` and
that the disposable daemon, fake servers, and temporary state are removed.

## 10. Runtime, scope, and honesty caveats

- **Required for the default example:** Linux or macOS, a built or installed
  `sandman` binary, Python 3.12, standard POSIX utilities for manual checks,
  and free loopback ports. No Docker, Kubernetes, network, cloud account,
  PostgreSQL server, S3 service, or GPU is required.
- **Fake protocol scope:** `fake_postgres.py` implements only the protocol
  slice the connector uses for trust auth, read-only setup, schema
  introspection, and cursor keyset pages over `(updated_at, id)`; it is not a
  PostgreSQL release, TLS, role-grant, or SQL execution test. The optional
  `fake_s3.py` implements only the unversioned SigV4-compatible HTTP subset
  the S3 connector uses and does not validate production AWS behavior or
  cloud credentials.
- **Process backend:** jobs are unplaced and run on the local process runner
  with host `python3`; the declared image is recorded but not pulled. When
  the checkout lives under `/tmp`, use a stable non-`/tmp` path as described
  in §2 because the process backend translates `/tmp` command arguments.
- **Cursor semantics:** the example relies on unique, non-null,
  monotonically increasing `(updated_at, id)` and does not test deletions or
  late rows outside an overlap window. Full-snapshot mode has different
  reconciliation and delete behavior; see the
  [PostgreSQL source connector](../connectors/postgres-connector.md).
- **Quality versus contract:** the custom `orders-quality` check is a
  deterministic fixture validator, not a production data-quality guarantee.
  The dataset contract is path-scoped and evaluated explicitly before final
  promotion; it is not a substitute for pipeline quality checks. Failed quality
  output is quarantined evidence, never a route to promote.
- **Versioning semantics:** promotion and rollback never rewrite history;
  commit IDs and timestamps vary by run, so assertions use content tree
  digests, branch heads relative to captured pre/post commits, and audit
  fields. Schema-change recovery via reset produces a fresh baseline on top
  of the current head; it does not rewrite or delete produced commits.
- **Cleanup and trust boundary:** run with `PYTHONDONTWRITEBYTECODE=1`;
  remove temporary state, fake source processes, quarantine data, and work
  directories after verification. Bind the daemon and fake sources to
  loopback only and keep the control-plane port private; the example uses no
  real secrets.

## 11. Acceptance criteria for the example implementation

The proposed example is complete when all of the following hold:

1. The proposed assets exist at the paths in §1.1; the contract validates with
   the expected canonical hash; the reference connector declarations validate
   offline; the generated project validates with implemented `sandman/v1`
   fields and unchanged scripts/fixtures.
2. The default automated command (§9.2) exits `0`, reproduces every digest,
   manifest digest, record count, quality field, quarantine field, and audit
   field in §7, and passes with no network, Docker, PostgreSQL, S3, GPU, or
   pre-existing daemon state.
3. The schema-change drill produces a failed `schema_changed` run with an
   unchanged checkpoint and no downstream effect; explicit checkpoint reset
   and rerun produce the fresh-baseline raw digest and leave the curated
   dataset unchanged.
4. The failed-quality drill produces the deterministic bad-record log, a
   quarantined failed `curate` job with the pinned quarantine payload digest,
   unchanged candidate/master branches, and the failing quarantine contract
   report; recovery from the repaired source produces the v2 curated dataset
   and passing quality/contract reports.
5. Promotion plan/apply completes with reviewed pins, passed validation,
   completed audit fields, and the v2 curated tree digest on `curate@master`;
   the failed quality revision is never promotable.
6. A deliberately corrupted expected digest or injected fixture/script
   regression makes the automated command fail non-zero naming the failing
   check; reruns are byte-identical for all deterministic trees.
7. Documentation links, terminology, and lifecycle-doc policy checks pass for
   this specification and the added example README; no `__pycache__` or
   temporary daemon/fake-service state remains in the repository. Navigation
   registration in `docs/README.md` is left to the parent changeset and must
   not be edited by this work.

## Related documents

- [Local document-intelligence example specification](local-document-intelligence-specification.md)
- [Local document-intelligence example](../../examples/local-document-intelligence/README.md)
- [PostgreSQL source connector](../connectors/postgres-connector.md)
- [S3-compatible source connector](../connectors/s3-connector.md)
- [Source connectors](../connectors/README.md)
- [Declarative project definitions](../guides/project-definition.md)
- [Pipelines in depth](../guides/pipelines.md)
- [Pipeline quality gates](../reference/quality-gates.md)
- [Failure recovery](../guides/failure-recovery.md)
- [Dataset contracts and drift](../guides/dataset-contracts.md)
- [Dataset promotion](../guides/promotion.md)
- [Dataset promotion rollback runbook](../operations/rollback-runbook.md)
- [JSON output contracts](../reference/json-contracts.md)
- [CLI reference](../reference/cli-reference.md)
