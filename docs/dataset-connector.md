# Parquet and Arrow dataset connector

The `parquet` and `arrow` connector source types read a local Parquet or
Apache Arrow IPC dataset into immutable Sandman revisions with schema and row
metadata. They implement the ADR 0008 source connector extension points over
the shared control plane: declarations, version archives, leases, run
journals, branch compare-and-swap, checkpoints, status, CLI, and HTTP API are
unchanged, and produced commits are ordinary immutable revisions.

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

Dataset source files are discovered deterministically in relative-path order.
A single-file path reads exactly that file. A directory path recursively reads
regular files passing `include`/`exclude`; recognized dataset extensions
(`.parquet`, `.arrow`, `.ipc`) are validated by container magic, and other
files are ignored. `format: auto` detects each file's container format from
the `PAR1`/`ARROW1` magic; a pinned format rejects a mismatched file with
`source_inconsistent`. All files in one dataset must have the same logical
schema.

## Schema introspection

`connectors.InspectDatasetSchema` and `connectors.DatasetSchemaFromArrow`
return a deterministic, format-neutral schema with recursive nested fields:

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

Scalar physical/logical types cover booleans, signed/unsigned integers,
floats, strings, binaries, dates, times, timestamps, durations, intervals,
and decimals (with unit/precision/scale/timezone metadata). Nested types
preserve struct children, list elements (`item`), map key/value pairs, and
union branches. Field metadata and Parquet/Arrow encoding metadata are
excluded from the schema fingerprint; the fingerprint is the lowercase
SHA-256 of the canonical schema JSON, so equivalent Parquet and Arrow files
fingerprint identically.

## Bounded-memory reading and materialization

`connectors.StreamDatasetFile` streams Arrow record batches from one file.
Parquet files use the file's row groups and `source.batchRows` for batch size;
Arrow IPC files stream one footer record batch at a time. Each batch is
released before the next is read, and callers can supply an Arrow memory
allocator for observation. `connectors.MaterializeDatasetFile` writes one
canonical NDJSON line per row with recursively sorted JSON object keys and a
trailing LF, without buffering the file in memory.

The adapter materializes each source file to a deterministic path:

- source `a.parquet` -> `<pathPrefix>/rows/a.parquet.ndjson`
- source `nested/b.arrow` -> `<pathPrefix>/rows/nested/b.arrow.ndjson`

Row values map deterministically to JSON: nulls to `null`, booleans to JSON
booleans, decimals to canonical JSON numbers (or strings when they cannot be
represented exactly as JSON numbers), binary values to base64 strings,
temporal values to ISO-8601/RFC 3339 strings, lists to arrays, structs to
objects, and string-keyed maps to objects. Nested nullability is preserved.

Service limits bound work without buffering the dataset:

- `limits.maxPages` caps processed record batches.
- `limits.maxObjects` caps total materialized rows.
- `limits.maxBytes` caps total materialized snapshot bytes.

Exceeding a limit fails the run with `bounds_exceeded` before any commit or
checkpoint advance. Malformed/truncated containers fail with
`source_inconsistent`; unreadable/missing source paths fail with
`source_unreachable`; a source file modified while hashing or materializing
fails with `source_changed`.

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
row count, and file count). The manifest contains no secret values and no
timestamps, so unchanged datasets produce an identical digest.

Incremental behavior matches the other source adapters:

- An unchanged rerun is a no-op: no commit is created and the branch head is
  unchanged.
- A new source file adds its output and updates the manifest (`Added`).
- A changed source file re-materializes only that output (`Modified`);
  unchanged files reuse their prior manifest metadata without decoding.
- A removed source file deletes its output from the new revision (`Deleted`);
  prior revisions remain immutable.
- A changed logical schema fails with `schema_changed` and never advances the
  checkpoint or branch; update or reset the connector to continue.
- Concurrent external movement of the target branch fails with
  `target_head_changed` without force-moving history.

Crash recovery uses the shared pending-sync journal: a finished commit whose
checkpoint was not yet recorded is reconciled idempotently on startup, and a
failed or cancelled sync leaves the prior checkpoint and branch state intact.

## CLI and API

Because the adapter is compiled into the connector control plane, existing
connector verbs and HTTP routes work without changes:

```sh
sandman connector validate events-parquet.yaml
sandman connector create events-parquet.yaml
sandman connector run events-parquet --wait --json
sandman connector status events-parquet --json
sandman connector runs events-parquet --limit 10 --json
```

See [ADR 0008](adr/0008-source-connectors.md) for the shared connector
protocol and [state-ownership.md](state-ownership.md) for the `connectors`
state root.
