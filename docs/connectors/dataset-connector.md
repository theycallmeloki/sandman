# Parquet and Arrow dataset connector

Status: Stable — current local Parquet and Arrow dataset source connector
operator contract; source-only with durable checkpoints and the documented
limits; qualification evidence is tracked separately in the registry.

Part of the [source connector documentation](README.md).

The `parquet` and `arrow` connector source types read a local Parquet or
Apache Arrow IPC dataset into immutable Sandman revisions with schema and row
metadata. They implement the ADR 0008 source connector extension points over
the shared control plane: declarations, version archives, leases, run
journals, branch compare-and-swap, checkpoints, status, CLI, and HTTP API are
unchanged, and produced commits are ordinary immutable revisions.

Checked-in fixtures under
[`internal/connectors/testdata/dataset`](../../internal/connectors/testdata/dataset)
are exercised by `TestDatasetContractFixture*` in `internal/connectors` and are
the canonical examples:

- [`parquet-events.yaml`](../../internal/connectors/testdata/dataset/parquet-events.yaml)
  and
  [`arrow-events.yaml`](../../internal/connectors/testdata/dataset/arrow-events.yaml)
  — complete declarations with explicit and default source fields.
- [`nested.parquet`](../../internal/connectors/testdata/dataset/nested.parquet)
  and
  [`nested.arrow`](../../internal/connectors/testdata/dataset/nested.arrow)
  — minimal containers with the same nullable scalar and nested logical schema
  and identical canonical NDJSON output
  ([`nested.expected.ndjson`](../../internal/connectors/testdata/dataset/nested.expected.ndjson)).
- [`types.parquet`](../../internal/connectors/testdata/dataset/types.parquet)
  and
  [`types.arrow`](../../internal/connectors/testdata/dataset/types.arrow)
  — scalar type coverage including signed/unsigned integers, floats, booleans,
  strings, binaries, fixed-size binary, date, time, timestamp, and decimal
  ([`types.expected.ndjson`](../../internal/connectors/testdata/dataset/types.expected.ndjson)).
- [`expected-outcomes.json`](../../internal/connectors/testdata/dataset/expected-outcomes.json)
  — pinned file digests/sizes, schema fingerprints and canonical schemas, row
  and batch metadata, expected outputs, and malformed-input error codes.
- [`invalid/`](../../internal/connectors/testdata/dataset/invalid) — rejected
  declarations used by contract tests (missing or URL path, invalid format,
  explicit zero `batchRows`, cross-source field, invalid include glob,
  unsupported source type).
- [`malformed/`](../../internal/connectors/testdata/dataset/malformed) — permanent
  malformed/unsupported inputs: a non-dataset file, truncated Parquet and
  Arrow containers, and an Arrow IPC file with a run-end encoded column that
  introspects but cannot be materialized.

## Declaration

```yaml
apiVersion: sandman.connectors/v1
kind: Connector
name: events-parquet
source:
  type: parquet                 # parquet | arrow
  path: /var/lib/sandman/datasets/events  # one file or a directory tree
  format: parquet              # auto | parquet | arrow (defaults to source.type)
  batchRows: 1024              # Arrow/Parquet record batch bound
  include: ["*.parquet"]       # optional single-component path globs
  exclude: ["*.tmp"]
target:
  repository: datasets
  branch: master
  pathPrefix: events
schedule:
  mode: manual
limits:
  maxPages: 1000               # maximum processed record batches
  maxObjects: 100000           # maximum materialized rows
  maxBytes: 10GiB              # maximum materialized bytes of the snapshot
```

Declarations are strict YAML/JSON. `source.path` must be a local path (no URL
scheme or control characters); unknown fields, fields from another source
type, invalid globs, invalid formats, and out-of-range `batchRows` are
rejected locally and by the daemon API/CLI. Neither dataset source type
requires credentials or secret references.

| Field | Required | Default | Contract |
|---|---|---|---|
| `source.type` | yes | — | `parquet` or `arrow`; the connector provider recorded in checkpoints and manifests. |
| `source.path` | yes | — | One local file or a local directory tree on the daemon host. At most 4096 characters; no URL scheme, NUL, CR, or LF. |
| `source.format` | no | `source.type` | `auto`, `parquet`, or `arrow`. An omitted field defaults to `source.type`; an explicit `format: ""` is rejected. `auto` detects each file independently and permits mixed Parquet/Arrow files when their logical schemas match. |
| `source.batchRows` | no | `1024` | `1..1000000` (`HardMaxObjects`). Parquet read batch bound; Arrow IPC files preserve their footer record batch boundaries. An explicit `0` is rejected. |
| `source.include` / `source.exclude` | no | none | Up to 64 single-component globs each, 1–512 characters, no `/`, `\`, or `..`. A path is selected when any relative path component matches an include glob and no component matches an exclude glob. |
| `target.repository`, `target.branch`, `target.pathPrefix`, `target.manifestPath` | per ADR 0008 | `master` branch, empty prefix, `.sandman/connector-manifest.json` | Standard connector target with the same safe-relative-path and collision rules as other source types. |
| `schedule`, `policy`, `limits` | no | `manual`, connector defaults, hard caps | Shared connector scheduler/retry/timeout and bounding rules; see [Limits](#limits). |

### Supported formats and file discovery

| Format | Container magic | Recognized extensions | Read behavior |
|---|---|---|---|
| Parquet | `PAR1` header and footer | `.parquet` | Arrow Parquet reader over the file footer; each file's row groups are read with `source.batchRows` as the record-batch size bound. Standard Parquet logical/physical types supported by Arrow are mapped to the Arrow schema below. |
| Arrow IPC file | `ARROW1` header and footer | `.arrow`, `.ipc` | Random-access Arrow IPC **file** reader (streaming IPC format is not supported). Record batches are read in footer order and are not split or merged by `source.batchRows`. |

Dataset source files are discovered deterministically in relative-path order.
A single-file path reads exactly that file when it passes include/exclude
patterns; its container magic must match a pinned `source.format` (otherwise
the scan fails with `source_inconsistent`). A directory path recursively walks
regular files:

- A recognized extension (`.parquet` → `parquet`, `.arrow`/`.ipc` → `arrow`)
  must contain valid matching container magic. A recognized extension with
  invalid magic, or a magic/format mismatch under a pinned `source.format`,
  fails the scan with `source_inconsistent`.
- A file with any other extension is ignored when its content does not carry
  `PAR1`/`ARROW1` magic. If it does carry dataset magic, `format: auto`
  discovers it using that magic; a pinned format includes it only when the
  magic matches and otherwise skips it.
- File names must be safe relative paths (no traversal/control components).
  Symbolic links and non-regular files are skipped during directory walks.
- All discovered files in one dataset must have the same logical schema
  fingerprint. Mixed Parquet and Arrow files are allowed when equivalent.

`format: auto` detects each file's container format from the `PAR1`/`ARROW1`
magic; a pinned format rejects a mismatched file with `source_inconsistent`.
Format detection peeks the container magic only; truncated or corrupt
containers with valid magic are discovered and then fail during schema
inspection or materialization with `source_inconsistent`. No credentials,
secret references, network access, or external binaries are used.

## Schema introspection

`connectors.InspectDatasetSchema` and `connectors.DatasetSchemaFromArrow`
return a deterministic, format-neutral schema with recursive nested fields.
Schema inspection reads only the Parquet footer or Arrow IPC footer schema and
does not scan rows.

```json
{
  "fields": [
    {"name": "id", "type": "int64", "nullable": false},
    {"name": "name", "type": "string", "nullable": true},
    {
      "name": "tags",
      "type": "list",
      "nullable": true,
      "children": [{"name": "item", "type": "string", "nullable": true}]
    },
    {
      "name": "meta",
      "type": "struct",
      "nullable": true,
      "children": [
        {"name": "source", "type": "string", "nullable": false},
        {"name": "count", "type": "int32", "nullable": true}
      ]
    },
    {
      "name": "attrs",
      "type": "map",
      "nullable": true,
      "children": [
        {"name": "key", "type": "string", "nullable": false},
        {"name": "value", "type": "int64", "nullable": true}
      ]
    }
  ]
}
```

### Supported schema types

Field order is preserved, nullability is retained on every nested field, and
empty or duplicate field names are rejected with `source_inconsistent`.
Scalar types map to the following schema `type` names and materialized JSON
values:

| Arrow logical type | Schema `type` | Schema metadata | Materialized JSON |
|---|---|---|---|
| Null | `null` | — | `null` |
| Boolean | `bool` | — | JSON boolean |
| `int8`..`int64`, `uint8`..`uint64` | `int8`..`int64`, `uint8`..`uint64` | — | JSON integer |
| `float16`, `float32`, `float64` | `float16`, `float32`, `float64` | — | JSON number; non-finite values become strings `"NaN"`, `"Infinity"`, `"-Infinity"` |
| `string`, `large_string`, `string_view` | `string` | — | JSON string (UTF-8 preserved; quotes, backslashes, and control characters escaped) |
| `binary`, `large_binary`, `binary_view`, fixed-size binary | `binary` | `byteWidth` for fixed-size binary | Base64 JSON string |
| `date32`, `date64` | `date32`, `date64` | — | `YYYY-MM-DD` string |
| `time32`, `time64` | `time32`, `time64` | `timeUnit` (`s`, `ms`, `us`, `ns`) | `HH:MM:SS[.fraction]` string with trailing fraction zeros trimmed |
| `timestamp` | `timestamp` | `timeUnit`, optional `timezone` | UTC RFC 3339 / RFC 3339Nano string |
| `duration` | `duration` | `timeUnit` | JSON integer count of `timeUnit` units |
| month, day-time, month-day-nano intervals | `interval_months`, `interval_day_time`, `interval_month_day_nano` | — | Arrow string representation of the interval value |
| `decimal32`, `decimal64`, `decimal128`, `decimal256` | `decimal32`, `decimal64`, `decimal128`, `decimal256` | `precision`, `scale` | Canonical JSON number when exactly representable as a JSON number, otherwise a JSON string |

Nested, annotated, and unsupported types map as follows:

| Arrow type | Schema `type` / fields | Materialized JSON |
|---|---|---|
| `list`, `large_list`, `list_view`, `large_list_view` | `list` with one child named `item` | JSON array |
| fixed-size list | `fixed_size_list` with `fixedSize` and one child named `item` | JSON array |
| struct | `struct` with source child fields | JSON object with child keys sorted lexicographically |
| map | `map` with `key` and `value` children | JSON object when keys are strings, otherwise an array of `{"key": ..., "value": ...}` objects |
| sparse or dense union | `union` with `unionMode` and branch children | JSON object `{"<branch name>": <value>}` |
| dictionary-encoded value | value type with `dictionary: true` | Decoded value of the dictionary value type; nested dictionary value types are rejected |
| Arrow extension type | storage type with `extension` set to the extension name | Storage value |
| run-end encoded | `run_end_encoded` with `run_ends` and `values` children | Schema introspection succeeds; row materialization is unsupported and fails with `source_inconsistent` |

Field metadata and Parquet/Arrow encoding metadata are excluded from the
schema fingerprint; the fingerprint is the lowercase SHA-256 of the canonical
schema JSON (sorted object keys, no insignificant whitespace). Equivalent
Parquet and Arrow files therefore fingerprint identically. `DatasetSchema.Bytes`
and `DatasetSchema.Fingerprint` are deterministic, and the checked-in fixtures
pin both the canonical schema bytes and fingerprints.

## Bounded-memory reading and materialization

`connectors.StreamDatasetFile` streams Arrow record batches from one file.
Parquet files use the file's row groups and `source.batchRows` for batch size;
Arrow IPC files stream one footer record batch at a time (so `BatchRows` does
not split an Arrow batch). Each batch is released before the next is read, and
callers can supply an Arrow memory allocator for observation. `DatasetStreamOptions`
accepts `Format` (`auto`, `parquet`, `arrow`), `BatchRows` (default 1024), and
`Allocator` (default Go allocator). `StreamDatasetStats` reports the resolved
format, canonical schema, rows, batches, Parquet row groups, Arrow record
batches, and the total record batches consumed. The callback must not retain a
record batch after returning.

`connectors.MaterializeDatasetFile` writes one canonical NDJSON line per row
with recursively sorted JSON object keys and a trailing LF, without buffering
the file in memory. It applies the same row encoding as the adapter:

- nulls become `null`; booleans, integers, and floats keep their JSON types
  (non-finite floats become strings);
- strings are JSON-escaped; binary values are Base64 strings;
- dates are `YYYY-MM-DD`, times are `HH:MM:SS[.fraction]`, timestamps are UTC
  RFC 3339 strings, durations are integer unit counts, and intervals are
  strings;
- decimals are canonical JSON numbers when exact, otherwise strings;
- lists become arrays, structs become objects with lexicographically sorted
  keys, string-keyed maps become objects, non-string-keyed maps become arrays
  of `key`/`value` objects, unions become single-branch objects, and
  dictionary/extension values are decoded to their storage representation;
- nullability is preserved at every level; unsupported array types (such as
  run-end encoded values) fail materialization with `source_inconsistent`.

The adapter materializes each source file to a deterministic path:

- source `a.parquet` -> `<pathPrefix>/rows/a.parquet.ndjson`
- source `nested/b.arrow` -> `<pathPrefix>/rows/nested/b.arrow.ndjson`

Each materialized NDJSON output is immutable, row-ordered by source file and
record batch order, and recorded in the manifest with row/byte digests. An
unknown/unsupported Arrow type or malformed row encoding fails closed before
the commit is published; no partial output revision is exposed.

### Limits

Service limits bound work across the whole snapshot without buffering the
dataset:

| Field | Default and hard cap | Scope |
|---|---|---|
| `limits.maxPages` | `1,000,000` (`HardMaxPages`) | Total record batches decoded across all materialized files in one sync. A file cannot start once the batch budget is exhausted; exceeding the cap fails with `bounds_exceeded`. |
| `limits.maxObjects` | `1,000,000` (`HardMaxObjects`) | Total materialized rows in the snapshot, including unchanged files reused from the prior manifest. |
| `limits.maxBytes` | `100GiB` (`HardMaxBytes`) | Total materialized NDJSON output bytes in the snapshot (not source container bytes), including unchanged files reused from the prior manifest. |
| discovered files | `1,000,000` (`HardMaxObjects`) | Total files selected by one scan; more files fail with `bounds_exceeded`. |

An omitted or zero limit field uses the default/hard cap; negative values or
values above the hard cap are rejected with `invalid_connector`. A value equal
to the measured snapshot total is allowed; exceeding a limit fails the run
with `bounds_exceeded` before any commit, manifest publication, or checkpoint
advance. `sourceBytes` in the manifest records source container bytes, while
`totalBytes` and `outputSize` record materialized NDJSON bytes. Limits are
validated from the declaration and always apply to scheduled and manual runs.

Malformed/truncated containers and unsupported materialized types fail with
`source_inconsistent`; unreadable/missing source paths fail with
`source_unreachable`; a source file modified while hashing or materializing
fails with `source_changed`; a changed logical schema fails with
`schema_changed`. These failures leave the prior checkpoint and branch head
unchanged.

## Revision output and manifest

A successful sync publishes ordinary finished commits to
`target.repository@target.branch` under `target.pathPrefix` and records an
immutable manifest (default `.sandman/connector-manifest.json`):

```json
{
  "schemaVersion": 1,
  "provider": "parquet",
  "format": "parquet",
  "schemaFingerprint": "<sha256>",
  "schema": {"fields": ["..."]},
  "files": [
    {
      "path": "nested/b.parquet",
      "format": "parquet",
      "sourceSha256": "<sha256>",
      "sourceSize": 1234,
      "outputPath": "events/rows/nested/b.parquet.ndjson",
      "outputSha256": "<sha256>",
      "outputSize": 4567,
      "rowCount": 100,
      "rowGroups": 2
    }
  ],
  "rowCount": 100,
  "totalBytes": 4567,
  "sourceBytes": 1234
}
```

Manifest bytes are canonical JSON; their digest is stored in the connector
checkpoint together with a provider-tagged dataset checkpoint
(`schemaVersion: 1`, provider, format, schema fingerprint, manifest digest,
row count, and file count). Per-file `rowGroups` is populated for Parquet and
`recordBatches` for Arrow IPC (zero values are omitted). The manifest contains
no secret values and no timestamps, so unchanged datasets produce an identical
digest.

Incremental behavior matches the other source adapters:

- An unchanged rerun is a no-op: no commit is created and the branch head is
  unchanged.
- A new source file adds its output and updates the manifest (`Added`).
- A changed source file re-materializes only that output (`Modified`);
  unchanged files reuse their prior manifest metadata without decoding.
- A removed source file deletes its output from the new revision (`Deleted`);
  prior revisions remain immutable.
- A changed logical schema fails with `schema_changed` and never advances the
  checkpoint or branch; reset the checkpoint explicitly to adopt the new
  schema.
- Concurrent external movement of the target branch fails with
  `target_head_changed` without force-moving history.

Crash recovery uses the shared pending-sync journal: a finished commit whose
checkpoint was not yet recorded is reconciled idempotently on startup, and a
failed or cancelled sync leaves the prior checkpoint and branch state intact.
`checkpoint_incompatible` refuses a corrupt, newer, wrong-provider/-format, or
mismatched checkpoint/manifest; an intentional fresh baseline requires
`sandman connector reset-checkpoint <name> --confirm`.

## Failure modes

Runs settle with a structured error code, redacted message, and unchanged
checkpoint on failure. Typical dataset-connector failures and operator
actions:

| Code | Retryable | Typical cause and operator action |
|---|---|---|
| `invalid_connector`, `unsupported_source_type`, `invalid_value`, `invalid_type`, `unknown_field`, `duplicate_field`, `syntax` | no | Strict declaration validation failed (URL/missing path, invalid format, zero/out-of-range `batchRows`, invalid include/exclude glob, cross-source field, invalid/missing limits). Fix the declaration; diagnostics name the field. |
| `source_unreachable` | yes | `source.path` is missing, unreadable, or failed while stat/opening/hashing. Verify the local path, permissions, and daemon-host visibility. |
| `source_inconsistent` | no for container/schema/unsupported-type validation; mid-stream read errors may be retryable | File lacks `PAR1`/`ARROW1` magic, is truncated/corrupt, has a pinned-format mismatch, has an invalid/duplicate schema, contains an unsupported materialized type (for example run-end encoded values), or has unsafe/colliding output paths. Fix or replace the source file; check `format` and extension/magic consistency. |
| `source_changed` | yes | A source file changed size/mtime while being hashed or materialized. Retry when the writer is quiescent. |
| `schema_changed` | no | Files in the dataset disagree on the logical schema, or the schema changed since the committed checkpoint. Align the files' schema; for an intentional migration reset the checkpoint explicitly. |
| `bounds_exceeded` | no | Exceeded `maxPages`, `maxObjects`, `maxBytes`, or discovered-file cap. Narrow `source.path`/include/exclude or raise limits within hard caps; failed runs publish nothing. |
| `checkpoint_incompatible` | no | Corrupt/newer/wrong-provider/-format checkpoint or committed manifest, source-identity change, or manifest digest mismatch. Inspect status; use `sandman connector reset-checkpoint <name> --confirm` only for an intentional baseline. |
| `target_head_changed` | no | Another writer moved the target branch since the checkpoint or while opening the commit. Reconcile externally; no force overwrite. |
| `cancelled`, `source_timeout` | cancellation no; timeout yes | Run cancellation, daemon shutdown, or context deadline. Retry from the unchanged checkpoint. |
| `persistence_failed` | yes | Store/manifest/checkpoint write failure. Resolve disk/state issues and retry; the pending journal prevents duplicate publication. |

## CLI and API

Because the adapter is compiled into the connector control plane, existing
connector verbs and HTTP routes work without changes. The endpoints follow the
shared connector protocol in [ADR 0008](../adr/0008-source-connectors.md) and
[json-contracts.md](../reference/json-contracts.md); no connector-specific routes or
credentials are required.

### Operator workflow

1. Place the Parquet/Arrow files in a local directory readable by the daemon
   (or point `source.path` at one file). Keep every file on one logical schema.
   Use `format: auto` to accept mixed Parquet/Arrow files or a matching pinned
   `parquet`/`arrow` format for strictness; use `include`/`exclude` to select
   files and `batchRows` to bound Parquet read batches.
2. Copy a checked-in declaration such as
   [`parquet-events.yaml`](../../internal/connectors/testdata/dataset/parquet-events.yaml)
   and update `source.path`, `target`, and `limits` for the deployment.
3. Validate, create, and run the connector:

```sh
sandman connector validate internal/connectors/testdata/dataset/parquet-events.yaml --json
sandman connector create events-parquet.yaml
sandman connector run events-parquet --wait --json
sandman connector status events-parquet --json
sandman connector inspect events-parquet --json
sandman connector runs events-parquet --limit 10 --json
```

`connector create`/`update` validate strict declarations and refuse an update
that changes source identity or target while a checkpoint exists until
`sandman connector reset-checkpoint <name> --confirm` is run. `connector run`
fails closed with a structured error on malformed files, format mismatches,
limit overflow, schema changes, target conflicts, or concurrent runs
(`connector_busy`). A successful run publishes one finished commit under
`target.pathPrefix` plus the manifest; subsequent runs are incremental and
unchanged sources are a no-op. Schedule modes (`manual`, `interval`, `cron`),
retry/pause policy, status/runs journals, and HTTP routes are the shared
connector surfaces.

## Verification and limitations

Checked-in fixture contract tests are deterministic, bounded, in-process, and
write no fixtures at test time:

```sh
CGO_ENABLED=0 go test -count=1 -timeout 5m \
  -run '^TestDatasetContractFixture' ./internal/connectors
CGO_ENABLED=0 go test -count=1 ./internal/connectors/...
```

- `TestDatasetContractFixtureManifestAndMaterialization` verifies every
  checked-in Parquet/Arrow fixture against its pinned SHA-256/size, format
  detection, exact canonical schema bytes and fingerprint, row/row-group/batch
  stats, and exact canonical NDJSON output.
- `TestDatasetContractFixtureDeclarations` parses the canonical declarations
  and pins strict diagnostics for every fixture under `invalid/`.
- `TestDatasetContractFixtureMalformedAndUnsupportedInputs` pins detection,
  schema, and materialization error codes for the malformed/unsupported
  fixtures; format mismatches, invalid format options, missing/empty files,
  and directory scanning/extension/magic behavior; and ensures every fixture
  file is covered.
- `TestDatasetContractFixtureSchemaValidationAndErrors` pins nil/duplicate/
  empty schema rejection, dictionary schema behavior, nil callback/writer
  validation, context cancellation, and callback error propagation.
- `TestDatasetContractFixtureStreamingLimitsAndAdapter` pins Parquet batch
  bounds, Arrow footer batch boundaries, limit defaults/validation,
  checked-in mixed-format adapter materialization, exact boundary limits, and
  fail-closed behavior for limit, malformed, pinned-format, and missing-path
  failures without advancing commits or checkpoints.

The broader adapter tests in `dataset_adapter_test.go` cover incremental
add/modify/delete revision lifecycles, schema-change blocking, large-file
bounded Arrow memory, auto mixed formats, and restart recovery.

Limitations: only local Parquet files and Arrow IPC **file** containers
(`ARROW1` random-access footer) are supported; Arrow IPC streaming format,
remote/URL datasets, and non-local filesystems are not supported by the
adapter itself (mount them into the daemon host path instead). Run-end
encoded Arrow columns are represented in schema introspection but rejected
during row materialization. Nested dictionary value types are rejected.
Exactly one logical schema per dataset is supported; schema evolution
requires a new connector/checkpoint baseline. Dataset connectors are
qualified at the deterministic fixture/unit level with no clean-environment
operator baseline or release signoff.
