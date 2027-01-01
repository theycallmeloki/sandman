# Dataset contracts and drift

Status: Stable — current versioned dataset contract, compatibility, expectation, and drift contract.

Sandman dataset contracts are immutable, versioned, declarative documents that
describe a dataset's format, schema, compatibility policy, expectations, and
drift policy. They are control-plane resources (`sandman.contracts/v1`,
`kind: DatasetContract`) that can be attached to datasets independently of the
pipeline or connector that wrote the files.

This page is the operator and wire contract for:

- the strict contract document parser and canonical content hash;
- the `sandman contract` CLI verbs and `/api/v1/contracts` HTTP API;
- selector bindings and deterministic revision evaluation;
- the compatibility, expectation, and drift reports;
- quality-gate and promotion evidence integration; and
- the permanent checked-in contract/drift fixtures and qualification gates.

The normative design record is
[`ADR 0011`](../adr/0011-dataset-contracts.md). The JSON Schemas are mirrors of
the Go parser/evaluator:
[`dataset-contract.schema.json`](../dataset-contract.schema.json) and
[`dataset-drift.schema.json`](../dataset-drift.schema.json). Shared JSON
conventions (schema versions, error envelope, exit codes, redaction) are in
[`json-contracts.md`](../reference/json-contracts.md). Related operator documentation is in
[`quality-gates.md`](../reference/quality-gates.md),
[`dataset-page-api.md`](../reference/dataset-page-api.md),
[`state-ownership.md`](../operations/state-ownership.md), and
[`dataset-analysis-contracts.md`](../reference/dataset-analysis-contracts.md).

## Contents

- [Quickstart](#quickstart)
- [Contract document](#contract-document)
- [Strict validation and limits](#strict-validation-and-limits)
- [Versioning, bindings, and resolution](#versioning-bindings-and-resolution)
- [Compatibility](#compatibility)
- [Expectations](#expectations)
- [Drift evaluation](#drift-evaluation)
- [Quality-gate integration](#quality-gate-integration)
- [HTTP API](#http-api)
- [State, backup, retention, and security](#state-backup-retention-and-security)
- [Implementation layout](#implementation-layout)
- [Fixtures and qualification](#fixtures-and-qualification)
- [Limitations](#limitations)

## Quickstart

Local validation never contacts a daemon and reports strict diagnostics:

```sh
sandman contract validate -f testdata/contracts/orders-v1.json
sandman contract validate -f testdata/contracts/orders-v1.json --json
```

Apply assigns the next immutable version for that contract name. Re-applying
byte-equivalent content (same canonical hash) is idempotent and returns the
existing version instead of creating another one:

```sh
sandman contract apply -f testdata/contracts/orders-v1.json
# applied contract orders@1 hash=<64-hex>
sandman contract apply -f testdata/contracts/orders-v2-compatible.json
# applied contract orders@2 hash=<64-hex>

sandman contract list
sandman contract inspect orders
sandman contract inspect orders@1
sandman contract status orders
```

A selector binding says which dataset files a contract governs. Selectors are
exclusive per `(repo, branch, pathGlob)` and the default enforcement is
`enforce`:

```sh
sandman contract bind \
  --id orders-master \
  --contract orders@2 \
  --repo orders \
  --branch master \
  --path '/*.csv' \
  --baseline-ref orders@<commit>

sandman contract bindings
sandman contract unbind orders-master
```

Evaluate a revision against its active binding (or an explicit contract):

```sh
sandman contract check orders@master --json
sandman contract drift orders@master --baseline orders@<commit> --json
sandman contract check orders@master \
  --contract orders@2 --path '/*.csv' --baseline orders@<commit> --json
```

`check` and `drift` are the same evaluation command; `drift` is an alias that
emits the drift-focused report. `apply`/`create` and `validate` also accept the
document as a positional path or `-f -` for stdin. All daemon-facing verbs
honor the shared JSON error envelope and exit codes (`0` success, `1`
validation/operation failure, `2` usage error). Local `contract validate`
never opens a daemon connection.

## Contract document

Example (the checked-in v1 fixture):

```json
{
  "apiVersion": "sandman.contracts/v1",
  "kind": "DatasetContract",
  "name": "orders",
  "description": "Orders dataset contract fixture (v1).",
  "format": {"type": "csv"},
  "schema": {
    "fields": [
      {"name": "id", "type": "int64"},
      {"name": "name", "type": "string"},
      {"name": "score", "type": "float64", "required": false, "nullable": true}
    ],
    "primaryKey": ["id"]
  },
  "compatibility": {"mode": "backward"},
  "expectations": {
    "recordCount": {"min": 1, "max": 100},
    "maxNullRatio": 0.25,
    "fieldExpectations": {"id": {"unique": true}}
  }
}
```

Root fields are closed (`additionalProperties: false`):

| Field | Required | Semantics |
|---|---|---|
| `apiVersion` | yes | Must be `sandman.contracts/v1`. |
| `kind` | yes | Must be `DatasetContract`. |
| `name` | yes | Stable contract name (`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`, no `..`). Version and hash are assigned by the control plane, not uploaded. |
| `description` | no | Human description, at most 1024 characters. |
| `labels` | no | Up to 64 label key/value pairs; keys match `^[A-Za-z][A-Za-z0-9._/-]{0,63}$`, values at most 256 characters. |
| `format` | yes | Container/encoding declaration; table below. |
| `schema` | structured formats | Ordered field declarations plus key/constraint structure; table below. Required for `csv`, `tsv`, `json`, `jsonl`, `parquet`, and `arrow`; optional for `text`, `image`, and `binary`. |
| `compatibility` | yes | Version-to-version evolution policy (`mode`, optional `baseline`, `onViolation`, `rules`). |
| `expectations` | yes | Deterministic data expectations and drift policy. May be `{}`. |
| `quality` | no | Quality-gate integration policy (`enforcement`, `required`, `driftEnforcement`, `requireForPromotion`, `quarantineOnFailure`). |

### Format

`format.type` is one of `csv`, `tsv`, `json`, `jsonl`, `parquet`, `arrow`,
`text`, `image`, or `binary`.

| Field | Semantics |
|---|---|
| `extensions` | Optional allowed extensions (for example `.csv`). Dot-prefixed, up to 64 unique entries. When omitted, the default extension(s) for the format apply. |
| `encoding` | `utf-8` (default), `utf-16le`, `utf-16be`, or `iso-8859-1`. |
| `compression` | `none` (default), `gzip`, `zstd`, `snappy`, or `lz4`. Validation checks decoder/magic behavior, not only the filename. |
| `delimiter`, `header`, `quote`, `escape` | CSV/TSV dialect options; rejected on non-delimited formats. |
| `mimeTypes` | Up to 32 accepted MIME types for `text`, `image`, or `binary`; rejected on structured formats. |

### Schema and type grammar

`schema.fields[]` is ordered (order is significant for CSV/TSV and preserved
in diffs). Each field has `name` (1-256 characters, no control characters),
`type`, optional `required` (default `true`), optional `nullable` (default
`false`), optional `description`, optional `constraints`, and optional
semantic metadata (`ai_context`, `extended_metadata`).

### Field semantic metadata

`ai_context` and `extended_metadata` are optional, strictly validated,
display/agent context mirroring Apache Ossie semantic metadata. They are
additive: absent metadata is omitted from the document and preserves the
existing canonical hash and evaluation behavior.

- `ai_context` is either a shorthand string (max 1024 characters) or an object
  with optional `instructions` (string, max 1024 characters), `synonyms`
  (up to 32 unique 1-128 character strings, no control characters), and
  `examples` (up to 32 unique 1-128 character strings, no control characters).
  It is guidance for humans and agents, not instructions embedded in a model
  prompt or executable policy.
- `extended_metadata` is an object with optional `display_name` (1-128
  characters, no control characters), `group_labels` (up to 32 unique 1-64
  character strings, no control characters), `hidden` (boolean display
  preference), `default_aggregation` (`sum`, `avg`, `min`, `max`, `count`,
  `count_distinct`, `median`, `stddev`, `variance`, `none`),
  `default_time_granularity` (`day`, `week`, `month`, `quarter`, `year`,
  `auto`), and `desired_direction` (`higher_is_better`, `lower_is_better`,
  `neutral`). `desired_direction` is a hint for metric-like fields; all
  values are display/semantic hints only.

Unknown keys, wrong scalar kinds, duplicate items, out-of-range strings, and
invalid enum values are deterministic validation diagnostics at the exact
field path (for example `schema.fields[0].extended_metadata.default_aggregation`).

Semantic metadata is included in the canonical contract hash, so changing only
metadata creates a new immutable contract version (and does not break
compatibility). It never changes format/schema validation, compatibility
classification, expectation thresholds, drift evaluation, or report
outcomes; evaluation results for the same data and contract structure are
identical with or without metadata.

Surfaces: `sandman contract inspect` renders field metadata in human output
(JSON-quoted so control characters cannot break the console) and the stored
contract record document remains the source of truth in `--json`; when an
active contract binding matches a dataset table path, `GET
/api/v1/datasets/profile` includes the bound contract reference per table and
each matching column's `semantics` (`aiContext`, `extendedMetadata`).
Context-pack terms may independently carry optional `displayName`,
`instructions`, `examples`, and `groupLabels`, surfaced by `sandman context
list --json` and MCP `context_get`.

Metadata is untrusted user-supplied text. It is JSON-escaped in every API,
MCP, and CLI JSON response, is never parsed as policy/authorization or
executed, and never triggers network or model calls. Do not place secrets,
credentials, tokens, or private endpoints in contract or context-pack
metadata; treat it as public-to-the-control-plane display text.

Types:

- Scalars: `boolean`, `int8`..`int64`, `uint8`..`uint64`, `float32`,
  `float64`, `string`, `binary`, `date`, `time`, `json`, `uuid`.
- `decimal`: `{"type":"decimal","precision":1..38,"scale":0..38}` with
  `scale <= precision`.
- `timestamp`: `{"type":"timestamp","unit":"seconds|millis|micros|nanos","timezone":"UTC"}`
  (`micros` default; only UTC is accepted).
- Compound: `struct` (nested `fields`), `list` (`element`), `map` (`value`).

Constraints are checked against parsed values: `enum` (1-256 scalar values),
`minimum`/`maximum`, `minLength`/`maxLength`, `pattern` (valid regular
expression), `format`, `unique`, `minItems`/`maxItems`.

Schema-level structure:

- `primaryKey` and `partitionBy` name declared fields; `uniqueKeys[]` declare
  named or anonymous composite unique constraints; `foreignKeys[]` declare
  self-referential referential integrity pairing `fields[]` positionally with
  `references[]`. Referenced fields must form the primary key, a unique key,
  or `constraints.unique` fields and have compatible types.
- `allowExtraFields` defaults to `false`; undeclared columns produce
  `schema_unexpected_field`. Setting it `true` permits additional fields while
  still validating declared ones.
- Duplicate field names at any nesting level are validation errors.

## Strict validation and limits

Contract parsing is strict and deterministic:

- Unknown fields at any level are rejected (`unknown_field`).
- Duplicate JSON keys are rejected (`duplicate_key`).
- Wrong scalar types, missing required fields, unsupported formats/types/
  encodings/compressions, invalid durations or ranges are deterministic
  diagnostics (`invalid_type`, `missing_required`, `invalid_value`,
  `duplicate_name`, `syntax`).
- No templates, scripts, or custom commands are accepted; contracts are
  declarative data and evaluation never executes user code or network calls.
- Validation output is bounded to at most 100 diagnostics.

Bounds:

| Bound | Value |
|---|---|
| Contract document bytes | `2 MiB` (`MaxDocumentBytes`) |
| Diagnostics per validation report | `100` (`MaxDiagnostics`) |
| Contract name | `64` characters (`MaxContractName`) |
| Path glob | `512` characters (`MaxPathGlob`) |
| Schema fields | `2048` per schema/nesting level |
| Labels / MIME types / extensions / unique keys / foreign keys | `64` / `32` / `64` / `64` / `64` |
| `ai_context` text / `instructions` | `1024` characters (`MaxAIContextLength`) |
| `synonyms` / `examples` / `group_labels` items | `32` unique items |
| `synonyms` / `examples` / `display_name` item | `128` characters (`MaxSemanticItemLength`) |
| `group_labels` item | `64` characters (`MaxGroupLabelLength`) |

The validation report is `schemaVersion: 1`:

```json
{
  "schemaVersion": 1,
  "valid": false,
  "diagnostics": [
    {"code": "unknown_field", "path": "customCommand", "message": "unknown field \"customCommand\""}
  ]
}
```

A valid report also includes `name`, `apiVersion`, `kind`, and `hash` (the
SHA-256 of canonical JSON with sorted keys and no whitespace variance). The
hash is the immutable content identity of the document; key order and
whitespace do not change it.

## Versioning, bindings, and resolution

- Applying a document creates the next version for that `name` (`1`, `2`, ...)
  when its canonical hash differs from the current version. Re-applying the
  same canonical content returns the existing version and record
  (idempotent). Existing versions are immutable and are never edited or
  deleted.
- A contract reference is `name` (resolves to current version in read/check
  contexts), `name@<version>`, or `name@<64-hex contractHash>`. Bindings and
  explicit checks resolve to exact `(name, version, hash)` before use.
- A binding has `id`, `contract`, `selector{repo, branch?, pathGlob}`,
  optional `enforcement` (`enforce` default, or `advisory`), and optional
  `baselineRef` (`repo@ref`). The selector `repo` is required; omitted
  `branch` means the effective branch `master`; `pathGlob` is required and
  normalized (`/` becomes `/*`). Globs are relative and exact, not
  prefix-implied: `/*.parquet` does not match `nested/*.parquet`, while `/*`
  matches the whole view.
- Bindings are exclusive per `(repo, effective branch, pathGlob)`. A
  conflicting binding returns HTTP `409` with error code
  `contract_binding_conflict`. Deleting a binding does not delete any contract
  version or evaluation record.
- On-demand evaluation resolution is deterministic: an explicit `--contract`
  (or request `contract`) wins; otherwise the active binding for the
  revision's repo, effective branch, and optional path glob is used. With
  both absent, evaluation fails with `contract_unbound` (HTTP `400`).
- A pipeline `quality.contract` declaration is resolved to an immutable
  contract version for that pipeline version and is evaluated by the job
  quality hook (see [Quality-gate integration](#quality-gate-integration)).

## Compatibility

`compatibility` answers whether a contract version can evolve from a baseline
contract version. `mode` is one of:

| Mode | Direction |
|---|---|
| `backward` | New readers accept data valid under the previous contract. |
| `forward` | Old readers accept data valid under the new contract. |
| `full` | Both directions; only changes allowed by both are compatible. |
| `none` | Skip version-to-version compatibility; only current conformance is checked. |

`baseline` defaults to the immediately previous version of the same contract
name; an explicit `compatibility.baseline` (`name@version` or reference) pins
another baseline. `onViolation` is `fail` (default) or `warn` (breaking
findings are downgraded to warning severity). `rules` booleans override the
mode defaults per change class: `allowAddOptionalField`,
`allowAddRequiredField`, `allowRemoveField`, `allowTypeWiden`,
`allowTypeNarrow`, `allowRequiredToNullable`, `allowNullableToRequired`,
`allowConstraintRelax`, `allowConstraintTighten`, `allowReorderFields`, and
`allowFormatOptionChange`.

Default classification highlights:

- Backward allows adding optional fields, required→nullable relaxations,
  scalar widening (`int8→int16→int32→int64`, unsigned widening,
  `float32→float64`, integer→decimal when precision covers the width), and
  constraint relaxation. Forward allows removing optional fields,
  nullable→required, narrowing, and constraint tightening.
- Removing a required field, adding a required field, incompatible kind
  changes, format option changes (delimiter/encoding/compression/header/quote/
  escape), and field reordering for positional CSV/TSV are breaking in the
  default directional rules; named/columnar reordering is allowed by the
  backward/forward defaults.
- Primary key, unique key, or foreign key additions/removals/changes follow
  the constraint-tighten/relax rules; changing between two non-empty
  definitions is breaking.
- Adding or removing fields is also judged against the baseline schema's
  `allowExtraFields`.

Findings use `kind: "compatibility"` with codes `compatibility_breaking`,
`compatibility_format_changed`, and `compatibility_baseline_missing` (a
warning plus an explicit `baseline_unavailable` gap when an explicit baseline
cannot be resolved).

## Expectations

`expectations` declares bounded, deterministic checks over parsed records and
the resolved file view. Omitted expectations are not checked; `{}` is valid.

| Expectation | Semantics |
|---|---|
| `fileCount`, `recordCount`, `bytes`, `fileSizeBytes` | Inclusive integer ranges `{min?, max?}`; zero is a valid bound; `min > max` is a validation error. |
| `maxNullRatio` | Global maximum fraction of null values in `[0,1]`. |
| `maxRowReduction` | Maximum relative row-count reduction against the evaluation baseline: `(baselineRows - currentRows) / baselineRows`. Missing/empty/truncated baseline is explicit `expectation_unavailable`, never a silent pass. |
| `maxDuplicateRatio` | Maximum duplicate-row fraction over the canonical tuple of present field values. |
| `fieldExpectations` | Per-field `maxNullRatio`, `maxDuplicateRatio`, `unique`, `minimum`/`maximum`, `allowedValues`, and `maxDistinctValues`. |
| `distribution` | Bounded distribution/category change checks against a baseline revision: `sampleSize` (default `10000`, max `1000000`), `numericFields`, `categoricalFields`, `maxNullRatioDelta`, `maxDistinctRatioDelta`, `maxMeanShiftRatio`, `maxPSI`, `maxAddedCategories`, `maxRemovedCategories`, `maxCategoryShareDelta`. Samples use the sorted-path prefix. |
| `freshness` | `{field, maxAge, relativeTo?, maxFutureSkew?}`. `relativeTo` defaults to `commitTime` (deterministic across replay); `evaluationTime` uses the request time and is reflected in the evaluation key. `maxAge: "0"` disables the age bound. |
| `embedding` | `{field, dimensionality?, minDimensionality?, maxDimensionality?}` for one declared vector field; vectors may be JSON arrays or numeric/JSON-array strings. Malformed values fail; all-null/missing vectors are `expectation_unavailable`. |
| `modelEvaluation` | `{expectedField, predictedField, minAccuracy?, minPrecision?, minRecall?, minF1?, maxRegression?}` computes deterministic accuracy and macro precision/recall/F1 over non-empty label pairs; `maxRegression` requires baseline evidence. |
| `drift` | Enables revision-vs-revision and contract-vs-revision drift checks (see below). |

Finding codes are `expectation_failed` (breaking), `expectation_unavailable`
(warning plus an explicit gap where evidence is missing/truncated), and
`expectation_freshness_failed`. Expectation failures carry the metric,
threshold, observed value, baseline commit when applicable, and bounded sample
size in finding evidence.

## Drift evaluation

Evaluating a contract always produces one deterministic report
([`dataset-drift.schema.json`](../dataset-drift.schema.json), `schemaVersion: 1`)
with five check families in order: `format`, `schema`, `compatibility`,
`expectations`, and `drift`. Each check has `kind`, `status`
(`passed`, `failed`, `warning`, `skipped`, or `unavailable`), `required`,
`findings` count, and a bounded summary.

### Baseline resolution

Revision drift compares the requested revision against a baseline revision:

1. Explicit evaluation request `baseline` (`repo@ref`) wins.
2. Else a binding's `baselineRef`.
3. Else the contract `expectations.drift` policy: `baseline: "pinned"` uses
   `drift.baselineRef`; `"previous-revision"` (default when drift is enabled)
   selects the nearest earlier finished parent-chain revision on the same
   effective branch; `"none"` disables revision drift.

A missing, unreachable, or unreadable baseline records a
`drift_baseline_unavailable` warning and a `baseline_unavailable` gap. Current
contract conformance still runs; missing evidence is never reported as a pass
and makes `complete: false`. Required drift (`quality.required` includes
`drift`) makes a missing baseline make the drift check unavailable.

Contract-version drift is the compatibility diff against the baseline contract
version described in [Compatibility](#compatibility).

### Drift findings and metrics

Schema policy fields are `enabled`, `maxSeverity` (`info`, `warning`, or
`breaking`; default `warning`), `allowAddedFields`, `allowRemovedFields`, and
`allowTypeChanges`. Distribution policy fields are `enabled`, `sampleSize`,
`maxNullRatioDelta`, `maxDistinctRatioDelta`, `maxMeanShiftRatio`, `maxPSI`,
`numericFields`, and `categoricalFields`. Unset distribution thresholds use
the documented defaults (`nullRatio`/`distinctRatio` `0.2`, mean shift `0.5`,
PSI `0.25`); zero disables an individual metric.

Stable drift finding codes:

- `drift_schema_added_field`, `drift_schema_removed_field`,
  `drift_schema_type_changed`;
- `drift_null_ratio_changed`, `drift_distinct_ratio_changed`,
  `drift_mean_shift`, `drift_distribution_shift`;
- `drift_baseline_unavailable`.

The report includes sorted `metrics[]` with baseline/current values, deltas,
thresholds, and `ok`/`warning`/`breaking` status, plus a bounded aggregate
`profile` (files, records, bytes, per-field null/distinct/min/max/mean
metadata; never raw values or file contents).

### Outcome, gaps, and idempotency

- Report `outcome`: `unavailable` when required evidence is missing/truncated;
  `fail` when any required check has a breaking/failing finding; `warn` when
  only advisory/warning findings remain; `pass` otherwise.
- Non-required check families that fail or are unavailable are reported as
  warnings and do not fail the overall report.
- Gaps (`no_matching_files`, `format_unreadable`, `schema_unreadable`,
  `baseline_unavailable`, `profile_unavailable`, `evaluation_truncated`,
  `contract_unbound`, `evaluator_unavailable`) are deduplicated by
  `(code, subject)` and always make `complete: false`. `truncated: true`
  marks a bounded evaluation that hit a file/byte/record limit.
- Findings are sorted deterministically by severity rank (`breaking`,
  `warning`, `info`), then kind, code, subject, and message; metrics are
  sorted by name, field, and kind.
- Arrays in the report are always JSON arrays, never `null`.
- `evaluationKey` is the SHA-256 of the canonical evaluation identity
  (evaluator version, contract hash, revision commit, pathGlob, baseline
  identity, options). Repeating an evaluation with the same identity is
  idempotent and returns the stored record with the same `evaluationId` and
  `evaluatedAt`. Evaluation reads immutable blobs and never mutates
  repositories, refs, branches, jobs, quarantine, or checkpoints.

Evaluator bounds: up to `200` files, `8 MiB` of content, and `100000` records
by default; findings and metrics are capped (4096) and gaps are capped (256).
Truncation is explicit in `truncated` and the gap list.

## Quality-gate integration

A pipeline `quality` block may declare `contract: "<name>[@version|@hash]"`.
When the job's staged output is quality-evaluated, the daemon:

1. resolves the declared contract to its exact immutable version/hash;
2. evaluates it against the isolated staged output snapshot using the
   pipeline's previous successful output as the revision drift baseline (when
   available) and the previous contract version as the compatibility baseline;
3. persists the evaluation record under `contracts/evaluations/`; and
4. appends one `kind: "contract"` / `contractCheck: "format|schema|compatibility|expectations|drift"`
   check per contract family to the existing quality report, together with
   additive `datasetContract` evidence (`name`, `version`, `hash`,
   `enforcement`, `outcome`, finding count, evaluation id/hash, baseline).

The existing quality `passed`/`quarantined` flags, report hash, quality
contract binding, and partial-output/quarantine policy remain authoritative.
A required contract failure under `enforcement: "enforce"` (the default)
fails the quality gate and follows the existing quarantine/partial-output
handling. `enforcement: "advisory"`, a non-required check family, or
`driftEnforcement: "advisory"` downgrades failures to warnings and never
blocks the gate by itself. Pipeline `quality.checks` custom commands remain
available for domain-specific validation; contracts never execute commands.

The contract evidence is included in the quality report hash and the quality
contract's `datasetContract` identity, so promotion validation detects a
wrong-revision, missing, or tampered contract evaluation the same way it
detects other quality evidence.

## HTTP API

All responses are `schemaVersion: 1` JSON documents with camelCase fields. All
evaluation and read endpoints are side-effect free apart from storing a new
immutable evaluation record; `PUT`/`POST` bodies are strict JSON.

| Method and path | Purpose |
|---|---|
| `POST /api/v1/contracts/validate` | Validate a contract document strictly without persisting it; returns `ContractValidationReport` (`valid`, diagnostics, hash, name). |
| `PUT /api/v1/contracts/{name}` | Validate and apply a contract document; assigns the next immutable version or returns the existing version by canonical hash; returns `ContractRecord`. The path name must match `document.name`. |
| `GET /api/v1/contracts` | List current versions of all contracts (`ContractList`). |
| `GET /api/v1/contracts/{name}` | Inspect the current `ContractRecord`. |
| `GET /api/v1/contracts/{name}/versions/{version}` | Inspect one immutable version. |
| `GET /api/v1/contracts/status/{name}` | Current contract, immutable version summaries, selector bindings, pipeline `quality.contract` associations, and recent evaluation summaries (`ContractStatus`, bounded to 100 evaluations). |
| `GET /api/v1/contracts/bindings` | List selector bindings (`ContractBindingList`). |
| `PUT /api/v1/contracts/bindings/{id}` | Create/replace a binding; id in body must match path id when present; selector conflicts return `409 contract_binding_conflict`. |
| `DELETE /api/v1/contracts/bindings/{id}` | Delete a binding. |
| `POST /api/v1/contracts/evaluate` | Evaluate a contract or active binding against `{repo, ref, contract?, pathGlob?, baseline?, evaluationTime?}`; returns `ContractEvaluationRecord` (including the full `report`). |
| `GET /api/v1/contracts/evaluations/{id}` | Fetch a stored evaluation record by `evaluationId`/`evaluationKey`. |

Stable error codes: `invalid_contract` (400), `contract_not_found` (404),
`contract_binding_conflict` (409), `contract_binding_not_found` (404),
`contract_unbound` (400), `evaluation_not_found` (404), and revision errors
from the shared dataset revision resolver (`revision_not_found`, etc.).
Binding and evaluation request bodies are bounded to 1 MiB; contract
documents are bounded to 2 MiB. Errors use the shared
`{"error": "...", "code": "..."}` envelope and never include file bytes or
secret values.

The dataset quality endpoint (`GET /api/v1/datasets/quality`) exposes stored
contract bindings and evaluation summaries for a revision; the dataset page
API references the full report by evaluation id. See
[`dataset-page-api.md`](../reference/dataset-page-api.md).

## State, backup, retention, and security

Contract state lives under the control-plane `contracts/` state root, declared
in [`state-ownership.md`](../operations/state-ownership.md):

- `contracts/index.json` — current version/hash per contract name;
- `contracts/<name>/versions/<n>.json` — immutable version archives;
- `contracts/bindings/<id>.json` — exclusive selector bindings;
- `contracts/evaluations/<evaluationKey>.json` — immutable derived evaluation
  records keyed by the 64-hex evaluation key.

Definitions, versions, and bindings are authoritative, included in backups,
wiped by reset, never age-pruned, and protected from GC while referenced.
Evaluation records are derived evidence: immutable once written, rebuildable
by re-evaluation, and never treated as passing evidence when missing.

Evaluation reads only resolved immutable revision content within the
documented file/byte/record bounds. It performs no command execution, network
access, or path traversal; binding globs are relative safe patterns. Reports
contain aggregate schema/profile/finding evidence only and never raw file
contents, host paths, or secret values. Contract documents and validation
diagnostics are bounded as listed above. Field `ai_context` and
`extended_metadata` values are untrusted display/agent context: they are
escaped in JSON/CLI output, never treated as policy, authorization, or
executable instructions, and must not contain secrets or private endpoints.

## Implementation layout

The parser, store, evaluator, and report assembly live in one Go package,
`sandman/internal/contracts`; [`client/dataset_contracts.go`](../../client/dataset_contracts.go)
remains the wire model for contract records, bindings, and evaluation reports.
The evaluator is split by responsibility so changes stay local:

| File | Responsibility |
| --- | --- |
| `parse.go` | Strict contract document parser, canonical content hash, path-glob matching, and validation report. |
| `store.go` | Control-plane contract versions, selector bindings, and immutable evaluation records. |
| `eval_model.go` | Evaluator version/bounds constants, public `FileSource`/`BaselineRevision`/`Input`/`KeyInput` types, `EvaluationKey`, evaluator accumulator, and parsed-record types. |
| `eval_format.go` | Bounded reads, compression/encoding handling, CSV/TSV/JSON/JSONL parsing, and image sniffing. |
| `eval_values.go` | Shared scalar, numeric, timestamp, decimal, value-key, and equality helpers. |
| `eval_schema.go` | Record field/type validation, unique/foreign keys, and constraint checks. |
| `evaluate.go` | `Evaluate` orchestration plus observed-schema/profile construction and contract compatibility rules and diffs. |
| `eval_expectations.go` | Aggregate/field/distribution/embedding/model/freshness expectations and lazy baseline loading. |
| `eval_stats.go` | Distribution statistics, category labels, PSI, and model-evaluation metric helpers. |
| `eval_drift.go` | Revision schema/distribution drift evaluation and baseline parsing. |
| `eval_report.go` | Nil-contract report, status/outcome resolution, report sorting, baseline/evaluation-key assembly, and shared check helpers. |

The extracted layout leaves the public evaluator surface and schema-version-1
JSON report shape unchanged; the evaluation files export only
`EvaluatorVersion`, `FileSource`, `BaselineRevision`, `Input`, `KeyInput`,
`EvaluationKey`, and `Evaluate`. Component parity and report JSON golden tests
live in `evaluate_parity_test.go` and `eval_*_parity_test.go` with fixtures
under `internal/contracts/testdata/eval_parity/`. Opt-in deterministic
evaluator microbenchmarks live in `evaluate_bench_test.go`; see
[`benchmarks.md`](../contributing/benchmarks.md#contract-evaluation-microbenchmarks)
for the command, synthetic evidence, and non-budget caveat.

## Fixtures and qualification

Permanent contract/drift fixtures are checked in under
[`testdata/contracts/`](../../testdata/contracts) and driven by
[`testdata/contracts/expected-outcomes.json`](../../testdata/contracts/expected-outcomes.json):

| Fixture | Purpose |
|---|---|
| `orders-v1.json` | Valid baseline contract (CSV, schema, record/null expectations, unique key field). |
| `orders-v2-compatible.json` | Backward-compatible evolution adding an optional nullable field. |
| `orders-v2-breaking.json` | Backward-incompatible evolution adding a required field. |
| `orders-drift.json` | Drift contract with `allowExtraFields: true`, schema drift, and distribution thresholds. |
| `orders-invalid-unknown-field.json` | Invalid document (unknown root field) pinning strict diagnostics. |
| `orders-invalid-duplicate-key.json` | Invalid document (duplicate JSON key) pinning strict parser diagnostics. |
| `data/orders-baseline.csv` | Clean baseline revision data. |
| `data/orders-drift-baseline.csv` | Drift baseline data with one nullable score null. |
| `data/orders-compatible.csv` | Compatible evolved dataset data. |
| `data/orders-violations.csv` | Schema-violation dataset (type, null, extra field, duplicate key). |
| `data/orders-drifted.csv` | Rev 2 data with an added schema field and distribution/null shifts against the baseline. |

The fixture manifest is executable: every parse, conformance, compatibility,
drift, and missing-baseline case pins its expected outcome, check statuses,
finding/gap codes, and complete/truncated flags. It also pins the canonical
contract hashes and verifies the documentation/schema paths exist.

Run the bounded deterministic fixture suites:

```sh
make test-contracts
# equivalent direct commands:
CGO_ENABLED=0 go test -count=1 -timeout 5m \
  -run '^TestDatasetContractFixture' . ./internal/contracts
```

`TestDatasetContractFixtureCorpus` and
`TestDatasetContractFixtureDeterminism` exercise the parser/evaluator directly;
`TestDatasetContractFixtureAPIEndToEnd` drives the checked-in fixtures through
the real in-process daemon HTTP API, binding resolution, revision commits, and
drift baseline evaluation, asserting deterministic idempotent records and
unchanged branch heads. `make test-contracts` is wired into the CI
`correctness` job, `make release-qualify`, and `scripts/release-check.sh`.

Related existing coverage: strict parser/store/evaluator/expectation tests in
`internal/contracts/contracts_test.go`, component parity and report JSON golden
tests in `internal/contracts/evaluate_parity_test.go` and
`internal/contracts/eval_*_parity_test.go`, API CRUD/binding/status/evaluation
and quality-hook tests in `api_contracts_test.go`, and CLI local-validation/
apply/bind/check/drift tests in `internal/cli/contracts_test.go`. The
`dataset-contracts` feature and its evidence are recorded in
[`qualification-registry.json`](../qualification-registry.json) and
[`qualification-matrix.md`](../contributing/qualification-matrix.md).

## Limitations

- Contract binding matching for on-demand evaluation is by `(repo, branch,
  pathGlob)`; v1 does not support overlapping globs with different contracts
  (conflicts are rejected at binding time). Pipeline-declared
  `quality.contract` contracts are resolved directly during the job quality
  hook rather than falling back to selector bindings.
- Connector `evaluateOnSync` policy and workspace/environment RBAC scoping
  described as follow-ups in ADR 0011 are not implemented;
  connector sync publishes commits and contract evaluation is on-demand or
  quality-hook driven.
- Evaluation operates on readability-bounded immutable views; Parquet/Arrow
  schema introspection is reported as `schema_unreadable` rather than parsed,
  and truncation is explicit (`truncated: true` plus `evaluation_truncated`)
  rather than silently partial.
 - Contracts currently have no derived-field, row-filter, or custom-metric
   expression field. Any future expression surface must use the portable
   `OSSIE_SQL_2026` subset and fixed semantics in
   [ADR 0026](../adr/0026-portable-contract-expression-semantics.md); no
   expression validator or evaluator is implemented today.
 - Contract/drift qualification is L3 (documented, deterministic unit/fixture
   tests, and in-process API/CLI boundary tests). There is no fault-injection,
  scale, or recorded benchmark-budget baseline for contracts
  (`evaluate_bench_test.go` provides opt-in synthetic microbenchmarks only; see
  [`benchmarks.md`](../contributing/benchmarks.md#contract-evaluation-microbenchmarks)),
  no clean-environment operator baseline, and no feature-level L6 release
  signoff; see the registry gaps.
