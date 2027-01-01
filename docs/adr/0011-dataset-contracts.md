# ADR 0011: Versioned dataset contracts, compatibility, expectations, and drift detection

- Status: Accepted (implemented: `internal/contracts`, `api_contracts.go`, `internal/cli/contracts.go`)
- Date: 2026-12-19
- Scope: Versioned dataset contracts, compatibility, expectations, and drift
  detection.
- Related: [`0004-dataset-promotion.md`](0004-dataset-promotion.md),
  [`0008-source-connectors.md`](0008-source-connectors.md),
  [`../quality-gates.md`](../reference/quality-gates.md),
  [`../quality-gates.schema.json`](../quality-gates.schema.json),
  [`../dataset-analysis.md`](../guides/dataset-analysis.md),
  [`../dataset-analysis-contracts.md`](../reference/dataset-analysis-contracts.md),
  [`../promotion.md`](../guides/promotion.md),
  [`../reference-document-intelligence.md`](../guides/reference-document-intelligence.md),
  [`../state-ownership.md`](../operations/state-ownership.md),
  [`../json-contracts.md`](../reference/json-contracts.md),
  [`dataset-contract.schema.json`](../dataset-contract.schema.json),
  [`dataset-drift.schema.json`](../dataset-drift.schema.json),
  [`0012-event-bus.md`](0012-event-bus.md),
  [`0013-workspace-environments.md`](0013-workspace-environments.md),
  [`0026-portable-contract-expression-semantics.md`](0026-portable-contract-expression-semantics.md)

## Context

Sandman already has the pieces a dataset contract must integrate with, but no
dataset-level notion of "what this dataset is supposed to look like":

- Datasets are immutable revisions (finished commits) with resolved file views
  and content-addressed blobs. `sandman diff`, `lineage`, `impact`, and `trace`
  already derive deterministic, read-only evidence from those revisions.
- Pipeline `quality` gates (`project.Quality`) declare per-pipeline checks,
  expectations, custom commands, quarantine, and partial-output policy. A job
  that evaluates quality produces a durable report (`quality.json`,
  `schemaVersion: 1`) and a quality contract bound to the producer execution
  identity; promotion validation consumes that evidence and already refuses
  missing/tampered/mismatched evidence under `require`.
- Dataset promotion moves a destination branch pointer to a finished revision
  (`PromotionPlan`/`PromotionRecord`), with validation checks and immutable
  audit evidence. It does not itself know anything about dataset formats,
  column schemas, or distribution drift.
- Source connectors (ADR 0008) publish ordinary commits and can produce
  datasets without a pipeline quality block at all. Manual commits, backfills,
  and reference-project stages (for example `extract`, `chunk`,
  `search-index`) also need a dataset-level contract independent of whichever
  pipeline or importer wrote the files.

Quality blocks are producer-local and executable; they are not a portable,
versioned description of a dataset that can be attached to any revision,
compared between revisions, and used to detect drift. In particular:

- two pipelines writing different branches of the same dataset need the same
  contract;
- connector and manual revisions have no `sandbox` transform quality gate;
- `quality-gates` checks cannot express a column type system, schema
  compatibility between versions, or a baseline-diff drift report;
- downstream consumers and the dataset page need stable, machine-readable
  contract/drift evidence attached to a revision.

This ADR defines the contract document, its versioning and binding model, the
type/format/compatibility/expectation semantics, drift detection, and how the
result integrates with existing quality gates, promotion, connectors, events,
and the dataset page. It is design-only; the JSON Schemas are normative
mirrors and the strict Go parser remains the source of truth once implemented.

## Decision

### 1. Contracts are immutable, versioned, control-plane resources

A dataset contract is a strict JSON document
(`apiVersion: sandman.contracts/v1`, `kind: DatasetContract`) validated by
[`dataset-contract.schema.json`](../dataset-contract.schema.json).

- **Strict parsing.** Unknown fields at any level, duplicate JSON keys, wrong
  scalar types, unknown format/type names, invalid durations/sizes, and
  out-of-range values are validation errors. No template expressions, scripts,
  or custom commands are embedded in a contract; contracts are declarative data.
  Custom command checks remain a pipeline `quality.checks` concern.
- **Versioning.** The control plane assigns a monotonically increasing
  `version` (1, 2, ...) per contract `name` and a `contractHash` = SHA-256 of
  the canonical JSON of the validated document (deterministic sorted keys, no
  whitespace variance). Applying a document whose canonical hash equals the
  current version for that name is idempotent and returns the existing version;
  applying changed content creates the next immutable version. Existing
  versions are never edited or deleted while referenced by a binding, job
  quality report, evaluation record, or promotion audit manifest.
- **References.** A contract reference is `name@version` (for example
  `orders@3`) or `name@<64-hex contractHash>`; bare `name` in a read API
  resolves to the current version, while a write that binds or pins a contract
  must record the exact resolved `(name, version, hash)`. Resolution is
  deterministic and frozen at binding/pipeline-version creation.
- **Bindings.** A binding declares that a contract governs a dataset selector:

  ```json
  {
    "contract": "orders@3",
    "selector": {
      "repo": "orders",
      "branch": "master",
      "pathGlob": "/*.parquet"
    },
    "enforcement": "enforce",
    "baselineRef": "orders@v1"
  }
  ```

  `selector.repo` is required; `selector.branch` is optional (omitted means
  the repository's default branch, `master`); `selector.pathGlob` uses the
  existing relative glob syntax and is required (use `/` or `/*` for the whole
  view). Branch and glob matching are exact, not prefix-implied: a binding for
  `/*.parquet` does not silently match `nested/*.parquet`. Bindings are
  exclusive per `(repo, branch, pathGlob)` in v1; creating a conflicting
  binding fails with `contract_binding_conflict` (409), and replacing a
  binding is an explicit new binding version recorded in audit. A binding may
  pin `baselineRef` (a prior revision `repo@ref`, or `"previous"`) used when
  the contract's drift policy selects a pinned baseline.
- **Storage.** Contract definitions, versions, bindings, and evaluation
  records live under a new control-plane state root `contracts/`
  (`contracts/index.json`, `contracts/<name>/versions/<n>.json`,
  `contracts/bindings/<selectorHash>.json`, `contracts/evaluations/...`).
  Contract definitions/versions/bindings are authoritative, backup-included,
  reset-wiped, GC-protected, and never age-pruned. Evaluation records are
  derived evidence: immutable once written, keyed by
  `evaluationKey` = SHA-256 of `(contractHash, revision commit, pathGlob,
  baseline identity, evaluatorVersion, options)`; they are rebuildable and may
  be cache-pruned under their configured retention, but promotion/quality
  never treat a missing record as passing evidence. When implemented, the root
  must be declared through `internal/stateinventory` and update
  [`../state-ownership.md`](../operations/state-ownership.md) via its generator; this ADR
  does not edit generated docs.
- **Pipeline declarations.** A pipeline `quality` block may add an optional
  `contract` field (`"orders@3"` or `"orders@<64-hex>"`), resolved to the exact
  contract version/hash when the pipeline version is created. The resolved
  reference is part of the pipeline version's spec hash/identity, so changing
  it creates a new pipeline version. A pipeline's own `quality` checks remain
  valid and authoritative alongside contract checks. Binding resolution order
  for a revision is: (1) the pipeline-declared contract pinned in the job's
  quality contract, (2) an explicit binding matching the revision's repo,
  effective branch, and path, (3) no contract (`contract_unbound` gap). More
  than one matching binding is prevented at write time; an explicit
  pathGlob must match. V1 does not allow overlapping globs with different
  contracts; semantic validation rejects them at binding time.

### 2. Format model

`format` describes the container/encoding contract:

| Field | Semantics |
| --- | --- |
| `type` | Closed v1 set: `csv`, `tsv`, `json`, `jsonl`, `parquet`, `arrow`, `text`, `image`, `binary`. `csv`, `tsv`, `json`, `jsonl`, `parquet`, and `arrow` are **structured** and require `schema`; `text`, `image`, and `binary` may omit `schema` (or declare schema for optional structured validation). |
| `extensions` | Optional allowed extensions (defaults per format, e.g. `.csv`, `.parquet`, `.jsonl`). Every matched file must match an allowed extension unless `extensions` is omitted and the default applies. |
| `encoding`, `compression` | Text encoding (`utf-8` default) and compression (`none` default; `gzip`, `zstd`, `snappy`, `lz4`). Compression is checked by magic/decoder behavior, not by filename alone. |
| `delimiter`, `header`, `quote`, `escape` | CSV/TSV dialect; schema/format validation rejects fields on incompatible formats. |
| `mimeTypes` | Accepted MIME types for image/binary/text when content sniffing is available. |

The format check operates on the resolved view's matching files in sorted path
order: it validates extension/dialect/magic, decodes/parses records within the
evaluation's resource bounds, and reports parse/format errors as findings.
Unreadable or truncated files produce explicit gaps/truncation findings, never
a silent pass. File content is never modified or rewritten by evaluation.

### 3. Schema and normalized type system

`schema.fields[]` is an ordered list of field declarations. Order is
significant for CSV/TSV and preserved in diffs; for columnar formats it is the
declared order. Each field has `name`, `type`, `required` (default `true`),
`nullable` (default `false`), optional `description`, and optional
`constraints`.

The normalized type grammar (`$defs.fieldType`) is:

- Scalars: `boolean`, signed/unsigned integers `int8`..`int64`, `uint8`..
  `uint64`, `float32`, `float64`, `string`, `binary`, `date`, `time`, `json`,
  `uuid`.
- `decimal`: `{type: "decimal", precision: 1..38, scale: 0..38}`.
- `timestamp`: `{type: "timestamp", unit: seconds|millis|micros|nanos,
  timezone?: "UTC"}`. Named timestamps default to `micros` when `unit` is
  omitted; local timezone names are rejected.
- Recursive compound types: `struct` (nested `fields`), `list` (`element`
  type), `map` (`value` type). Map keys are strings.

Field constraints (`enum`, `minimum`/`maximum`, `minLength`/`maxLength`,
`pattern`, `format`, `unique`, `minItems`/`maxItems`) are checked against parsed
values, not textual representations. Absent optional fields are distinct from
null values: a field with `required: false, nullable: false` may be absent but
must not be null; `required: true, nullable: true` must be present and may be
null. `primaryKey` and `partitionBy` names must exist in `fields`. Duplicate
field names at any nesting level are validation errors. `allowExtraFields`
defaults to `false`, so an undeclared column produces a schema drift finding;
setting it `true` permits extra fields while still type-checking declared ones.
`schema.uniqueKeys[]` declares named or anonymous composite unique constraints
over declared fields; duplicate non-null tuples are reported as
`schema_key_violation`. `schema.foreignKeys[]` declares self-referential
referential integrity (`fields[]` paired positionally with `references[]`);
referenced fields must form the primary key, a `uniqueKeys` entry, or fields
with `constraints.unique=true`, and local/referenced field types must be
compatible. Every non-null local tuple must match a referenced tuple across the
evaluated records, otherwise `schema_reference_violation` is reported. Null or
absent components do not participate in unique/foreign-key matching.

Format/type compatibility is checked by the format parser: for example a CSV
column may parse as `int64`/`decimal`/`date` according to its declared type;
Parquet/Arrow physical types are mapped to the normalized system and checked
without lossy coercion (a string value is not silently coerced into an int).
Any coercion policy beyond exact parsing is rejected in v1.

### 4. Compatibility model

Compatibility answers: "given a baseline contract version, is this contract
version an evolution that existing producers/consumers can tolerate?"

`compatibility.mode` is one of:

| Mode | Guarantee |
| --- | --- |
| `backward` | Data valid under the previous contract is valid under the new contract (new readers accept previous data). Default allowed changes: adding optional fields, relaxing constraints, required→nullable, widening scalar types along the documented lattice. |
| `forward` | Data valid under the new contract is valid under the previous contract (old readers accept new data). Default allowed changes: removing optional fields, tightening constraints, nullable→required, narrowing scalar types along the documented lattice. |
| `full` | Both backward and forward guarantees. |
| `none` | Skip version-to-version compatibility; only current-contract conformance is checked. |

Baseline defaults to the immediately previous version of the same contract name
(`"previous"`); an explicit `baseline: "name@version"` pins another version.
The compatibility check computes a deterministic schema diff (added/removed
fields, type changes, nullability/required changes, constraint changes,
format option changes, order changes) and classifies each change using
`compatibility.rules`:

| Change | `backward` default | `forward` default |
| --- | --- | --- |
| Add optional field (`allowAddOptionalField`) | allowed | breaking |
| Add required field (`allowAddRequiredField`) | breaking | breaking |
| Remove optional field (`allowRemoveField`) | breaking | allowed |
| Remove required field (`allowRemoveField`) | breaking | breaking |
| Type widen (`allowTypeWiden`): `int8→int16→int32→int64`, `uint8→uint16→uint32→uint64`, `float32→float64`, integer→decimal only when precision covers the integer width; never implicit string/coercion changes | allowed | breaking |
| Type narrow (`allowTypeNarrow`, reverse lattice edges) or incompatible kind change | breaking | allowed (narrow only; kind change always breaking) |
| Required→nullable (`allowRequiredToNullable`) | allowed | breaking |
| Nullable→required (`allowNullableToRequired`) | breaking | allowed |
| Constraint relax (`allowConstraintRelax`: wider range/longer max/enum superset) | allowed | breaking |
| Constraint tighten (`allowConstraintTighten`: narrower range/smaller max/enum subset) | breaking | allowed |
| Reorder fields (`allowReorderFields`) | allowed for named/columnar formats; breaking for positional CSV/TSV | same as backward |
| Format option change (`allowFormatOptionChange`: delimiter/encoding/compression/header/quote/escape) | breaking | breaking |
| Add/remove field with `allowExtraFields: true` on baseline | compatible when old schema tolerates extras | compatible when old schema tolerates extras |
| Primary key / unique key / foreign key added | breaking (`allowConstraintTighten=false`) | allowed (`allowConstraintTighten=true`) |
| Primary key / unique key / foreign key removed | allowed (`allowConstraintRelax=true`) | breaking (`allowConstraintRelax=false`) |
| Primary key / unique key / foreign key changed between two non-empty forms | breaking | breaking |

`full` applies both directional tests to every change: only a change allowed
by both directions is compatible (in practice non-semantic reorder/description
changes); `none` reports no compatibility findings. Explicit
`compatibility.rules` booleans override the mode defaults per rule; setting
`allowRemoveField` applies to both optional and required removals, while
leaving it unset follows the mode defaults (forward allows removing only
optional fields; removing a required field is breaking in every mode). Enum,
pattern, and format constraint changes distinguish relaxation (dropping a
constraint or widening an enum) from tightening (adding a constraint or
shrinking an enum), and incompatible constraint changes are classified as
both. Breaking changes are always recorded as compatibility findings;
`onViolation: "fail"` (default) sets the check to failed, and `"warn"`
downgrades them to warning severity, which quality integration may still
escalate when compatibility is a required check. `allowExtraFields` is part of
schema conformance, so adding a field to a new contract is judged against the
baseline's `allowExtraFields` in addition to the rule table.

Compatibility is evaluated against contract versions, independently of drift
against observed data. A contract version can be compatible with its baseline
while an actual revision violates the current contract, and vice versa.

### 5. Expectations

`expectations` declares deterministic, bounded data expectations that do not
require user-supplied code:

- `fileCount`, `recordCount`, `bytes`, `fileSizeBytes`: inclusive integer
  ranges `{min?, max?}`; zero is a valid bound; `min > max` is a validation
  error.
- `maxNullRatio`: global maximum fraction of null values in `[0,1]`.
- `maxRowReduction`: maximum relative row count reduction against the
  evaluation baseline revision in `[0,1]`:
  `(baselineRows - currentRows) / baselineRows`. A missing, empty, or
  truncated baseline is explicit `expectation_unavailable` evidence, never a
  silent pass.
- `maxDuplicateRatio`: maximum fraction of duplicate rows in `[0,1]`. Rows
  are compared by a deterministic canonical tuple of all present field values
  (coerced values where schema validation succeeded).
- `fieldExpectations`: per-field `maxNullRatio`, `maxDuplicateRatio`,
  `unique`, numeric `minimum`/`maximum`, `allowedValues`, and
  `maxDistinctValues`. Field duplicate ratio is repeated non-null values over
  non-null values.
- `distribution`: bounded deterministic distribution and category change
  expectations against the baseline revision: `sampleSize` (default `10000`),
  optional `numericFields`/`categoricalFields`, `maxNullRatioDelta`,
  `maxDistinctRatioDelta`, `maxMeanShiftRatio`, `maxPSI`,
  `maxAddedCategories`, `maxRemovedCategories`, and
  `maxCategoryShareDelta`. Samples use the sorted-path prefix up to
  `sampleSize`; truncated distinct/category tracking is reported as
  `expectation_unavailable`.
- `embedding`: `{field, dimensionality?, minDimensionality?,
  maxDimensionality?}` for one declared vector field. Values are JSON arrays
  or numeric/JSON-array strings; malformed non-null values fail and all-null
  or missing vectors are `expectation_unavailable`.
- `modelEvaluation`: `{expectedField, predictedField, minAccuracy?,
  minPrecision?, minRecall?, minF1?, maxRegression?}`. Computes deterministic
  accuracy and macro precision/recall/F1 over non-empty expected/predicted
  label pairs. `maxRegression` bounds metric drops against the baseline
  revision and requires readable baseline evidence.
- `freshness`: `{field, maxAge, relativeTo, maxFutureSkew?}`. `relativeTo`
  defaults to `commitTime` (deterministic across replay); `evaluationTime`
  uses the recorded request time and is explicitly reflected in the report
  hash/evaluation key. `maxAge: "0"` disables the bound.
- `drift`: enables revision-vs-revision and contract-vs-revision drift checks
  (see §6).

Expectations are evaluated from parsed records with bounded work: the
evaluator enforces a maximum number of files, bytes read, and records inspected
(configurable, bounded by daemon limits) and reports `truncated: true` with a
gap when a bound is reached. Truncated evaluation never claims `pass` for a
required expectation it could not finish; the check is `unavailable` (or
`failed` if a violation was already observed deterministically). Counts and
aggregates are computed over the full view when within limits; no
non-deterministic sampling is used. Deterministic profile sampling for
distribution drift uses the documented sorted-path prefix/sample strategy in
§6 and records the sample identity and counts in evidence.

### 6. Drift detection

Drift detection compares an actual revision against a contract and a baseline,
producing the deterministic [`dataset-drift.schema.json`](../dataset-drift.schema.json)
report (`schemaVersion: 1`).

#### 6.1 Inputs and baseline resolution

- **Contract conformance**: format, schema, expectations against the resolved
  revision view filtered by `pathGlob`.
- **Revision drift**: actual observed schema/format/statistics vs a baseline
  revision. Baseline selection: an explicit `selector`/`drift.baselineRef`
  (`repo@ref`) wins; else `drift.baseline: "pinned"` uses `baselineRef`; else
  `"previous-revision"` selects the nearest earlier finished revision on the
  same effective branch (walking the commit parent chain) whose files can be
  read and whose evaluation is available; else `"none"` disables revision
  drift. A missing required baseline is an explicit `baseline_unavailable`
  warning/gap, never a fabricated baseline; evaluation still runs current
  contract conformance. For a promoting candidate whose destination has a
  current head, the baseline may be the destination head when explicitly
  supplied by the evaluation request; the evaluation record stores the exact
  baseline commit.
- **Contract version drift**: compatibility diff between the current contract
  and the baseline contract (previous version or explicit `baseline`), as
  defined in §4.

#### 6.2 Checks and findings

The report has one check per family (`format`, `schema`, `compatibility`,
`expectations`, `drift`), each with `passed|failed|warning|skipped|unavailable`.
Findings carry stable codes, kind, severity (`info|warning|breaking`), subject
(path/field/metric), message, optional expected/actual values, and bounded
evidence. Codes are stable and documented by the implementation; examples:

- `format_missing_extensions`, `format_dialect_mismatch`,
  `format_parse_error`, `format_unreadable`;
- `schema_missing_field`, `schema_unexpected_field`, `schema_type_mismatch`,
  `schema_null_violation`, `schema_constraint_violation`,
  `schema_key_violation`, `schema_reference_violation`;
- `compatibility_breaking`, `compatibility_baseline_missing`,
  `compatibility_format_changed`;
- `expectation_failed`, `expectation_freshness_failed`,
  `expectation_unavailable`; expectation failures carry the metric, threshold,
  observed value, baseline commit, and bounded sample size in evidence;
- `drift_schema_added_field`, `drift_schema_removed_field`,
  `drift_schema_type_changed`, `drift_row_count_changed`,
  `drift_null_ratio_changed`, `drift_distinct_ratio_changed`,
  `drift_mean_shift`, `drift_distribution_shift`, `drift_baseline_unavailable`.

Distribution drift uses bounded, deterministic profile metrics computed from
parsed values (bounded by `drift.distribution.sampleSize` and evaluator
limits): record/null counts and ratios, distinct counts (with
`distinctTruncated` when the distinct cap is hit), numeric min/max/mean,
exact fixed-bin histograms for requested `numericFields`, and top-value
frequency tables/PSI for `categoricalFields`. Thresholds
(`maxNullRatioDelta`, `maxDistinctRatioDelta`, `maxMeanShiftRatio`,
`maxPSI`) that are omitted use documented defaults in the implementation;
zero disables that individual metric. Metrics are emitted in sorted order;
findings are sorted by severity rank (`breaking` > `warning` > `info`), then
`kind`, `code`, `subject`, `message`. Profile summaries include only schema
metadata and aggregate statistics, never raw values or file contents.

#### 6.3 Outcome aggregation

- `unavailable` if required evidence could not be read/evaluated (missing
  blob, unreadable format, truncated required check, required baseline
  unavailable).
- `fail` if any required check has a breaking/failing finding under the
  effective enforcement policy.
- `warn` if only advisory/warning findings remain.
- `pass` otherwise.

Gaps (`no_matching_files`, `format_unreadable`, `schema_unreadable`,
`baseline_unavailable`, `profile_unavailable`, `evaluation_truncated`,
`contract_unbound`, `evaluator_unavailable`) are de-duplicated by
`(code, subject)` and always set `complete: false`. `truncated: true` marks a
bounded evaluation and prevents a false pass.

### 7. Quality integration

The dataset contract is integrated into the existing quality pipeline rather
than creating a parallel gate:

1. **Evaluation timing.**
   - For a pipeline output declaring `quality.contract`, the contract
     evaluation runs as part of the job's quality evaluation on the staged
     output before publication, using the same isolated output snapshot and
     previous-successful-output baseline mechanism. The resolved contract
     `(name, version, hash)` and check results are recorded in the quality
     report under additive **`datasetContract`** evidence, alongside the
     existing `contract` quality-contract binding (which stays the
     execution-identity/policy-hash contract). The report's `passed` and
     `quarantined` flags, partial-output policy, and quarantine path are
     unchanged; a required contract failure fails the gate and follows the
     pipeline's existing quarantine/partial-output policy. If
     `quality.contract` is advisory or contract enforcement is `advisory`,
     failures are recorded as warnings and do not fail the gate by themselves.
   - For source connector commits, manual uploads, backfills, and revisions
     produced without a `quality.contract`, `GET/POST
     /api/v1/contracts/evaluate` (or `sandman contract check <repo@ref>`)
     evaluates active bindings deterministically and returns/records the
     drift report. Connector sync does not block checkpoint advancement on a
     contract evaluation in v1: the commit is published atomically as in ADR
     0008, then evaluation records its outcome; promotion/dataset page expose
     it. Optionally a connector declaration may request `evaluateOnSync: true`
     (additive connector policy, implementation follow-up) which runs the
     same deterministic evaluation after publication and emits a
     `dataset.drift.detected`/`contract.evaluated` event; it never rewrites
     the immutable commit or advances/rewinds checkpoints based on findings.
   - On-demand evaluations are idempotent by `evaluationKey`; repeating a
     request returns the stored report with the same identity and does not
     mutate the revision or its blobs.
2. **Report and evidence fields.** Additive fields on `quality.Report`
   (`schemaVersion` remains 1):
   - `datasetContract`: `{name, version, hash, bindingSource
     (pipeline|binding), enforcement, outcome, reportPath?/evaluationId?}`;
   - each contract check appears in `checks[]` with its existing result shape
     and additive `kind: "contract"`/`contractCheck: "format|schema|compatibility|expectations|drift"`,
     `status`, `details`, and bounded evidence (report hash, baseline commit,
     finding counts). Existing quality `Contract` (policy/report hash) is
     extended with `datasetContract` identity so tampering/wrong-revision
     verification covers it exactly like quality policy evidence; the quality
     report hash includes the embedded contract evidence.
   - Drift report is stored by content hash/identity under
     `contracts/evaluations/` and referenced by `evaluationId` from the
     quality report; the full report is retrievable by the dataset quality
     API and CLI. Missing/unreadable evaluation evidence is explicit.
3. **Promotion validation.** Existing promotion validation consumes producer
   jobs' quality state/contracts. When a contract is bound to the source
   dataset or declared by a producer pipeline:
   - the plan adds contract checks (`kind: "contract"`/`"drift"`) with
     `id: "contract:<name>@<version>"`, required according to the binding /
     contract `quality.requireForPromotion`, and evidence referencing the
     contract hash, evaluation id/hash, outcome, and baseline;
   - `require` policy blocks failed/unavailable/wrong-revision/mismatched-hash
     contract evidence with existing validation failure codes and structured
     blocking details; `advisory` records warnings; the audited promotion
     override flow is unchanged;
   - environment policy `policies.promotion.requireContracts` (ADR 0013) can
     make a bound contract evaluation mandatory even for manual/connector
     revisions; absence is `contract_evidence_unavailable`, never skipped.
   Existing promotion record schema stays `schemaVersion: 1` with additive
   contract/drift evidence nested in validation checks; audit manifest embeds
   the evidence snapshot as it already does for quality.
4. **Quarantine and partial output.** Contract failures do not invent a second
   quarantine mechanism. They flow through existing quality gate failure:
   quarantine policy/`quarantine` destination and partial-output policy of
   the pipeline apply. On-demand evaluation of a non-pipeline revision never
   moves refs or writes quarantine commits; it only records the report.
5. **Custom checks boundary.** Existing pipeline `quality.checks` custom
   commands remain available for domain-specific validation that cannot be
   expressed declaratively. Contracts never execute commands; this keeps
   on-demand evaluation of arbitrary revisions safe and deterministic.

### 8. Read/write surfaces (design)

Representative control-plane endpoints and CLI verbs (schema version 1
documents follow `json-contracts.md`; strict JSON request bodies; secret
redaction; read-only GETs never mutate):

| Surface | Purpose |
| --- | --- |
| `PUT /api/v1/contracts/{name}` / `sandman contract apply -f contract.json` | Validate, assign next version (or idempotent existing version by hash), return contract record `{name, version, hash, document, createdAt}`. |
| `GET /api/v1/contracts` / `GET /api/v1/contracts/{name}` / `GET /api/v1/contracts/{name}/versions/{version}` | List/inspect immutable versions and current version. |
| `PUT /api/v1/contracts/bindings/{id}` / `DELETE ...` / `GET /api/v1/contracts/bindings` | Create/list/delete selector bindings; conflicts are 409 `contract_binding_conflict`. |
| `POST /api/v1/contracts/evaluate` / `GET /api/v1/contracts/evaluations/{id}` | Evaluate a contract/bindings against `repo@ref` (revision resolved by the shared deterministic precedence), optionally explicit baseline; returns/stores drift report. |
| `sandman contract validate -f contract.json` | Offline strict validation, deterministic diagnostics like project validation. |
| `sandman contract check <repo@ref> [--contract name@version] [--path glob] [--baseline ref] [--json]` | On-demand evaluation; human and JSON output render the same drift report. |
| `sandman contract drift <repo@ref> ...` | Alias for drift-focused output from the evaluation report. |

Requests are bounded (contract document size, number of files, bytes/records
read, findings/metrics caps); evaluations run only against readable immutable
revisions and never mutate repositories, refs, jobs, quarantine, or
checkpoints. Errors use the shared envelope (`{"error": ...}`) with typed
codes such as `invalid_contract`, `contract_not_found`,
`contract_binding_conflict`, `contract_unbound`, `revision_not_found`,
`evaluation_unavailable`, `evaluation_truncated`. Events for contract
apply/evaluation/drift follow ADR 0012 (`contract.applied`,
`contract.evaluated`, `dataset.drift.detected`); dataset page endpoints in
[`../dataset-page-api.md`](../reference/dataset-page-api.md) consume the stored report.
Workspace/environment scoping and RBAC follow ADR 0013.

### 9. Security, bounds, and compatibility

- Contract documents are untrusted input: strict parse, size limits, bounded
  field counts/constraints, safe relative glob/path validation, no path
  traversal, no command execution, no network access during evaluation.
- Evaluations read only resolved content-addressed blobs; they never expose
  host paths, raw file contents, or secrets. Contract/drift reports redact
  secret-looking values and carry aggregate evidence only. Contract errors
  never include file bytes.
- Existing behaviors are unchanged when no contract is bound or declared:
  project files, pipelines, quality reports, promotion plans, and connectors
  remain valid with identical output. Additive fields are schema-version 1
  compatible; removing/renaming fields requires a new schema version.
- State-root addition (`contracts/`) and migrations must be wired through
  `internal/stateinventory` and the metadata migration framework before
  release; generated state-ownership documentation is updated by its tooling,
  not hand-edited.

### 10. Implementation test matrix (acceptance sketch)

- Strict schema/parser validation (unknown fields, duplicate names, format
  applicability, type grammar, ranges/durations, path/glob safety) with
  deterministic diagnostics and bounded output.
- Contract apply idempotency/immutability/version assignment/reference
  resolution; binding conflicts, resolution precedence, and audit.
- Format/schema conformance across csv/tsv/json/jsonl/parquet/arrow/text/
   image/binary fixtures, including absent-vs-null, nested types, decimal/
@@
  timestamp, and unreadable/truncated gaps.
- Compatibility matrix for every change class under backward/forward/full/none
  and explicit rule overrides; baseline missing/version-pinned cases.
- Deterministic drift fixtures with fixed baseline revisions: schema,
  null/cardinality/mean/histogram/PSI thresholds, finding ordering, profile
  truncation, no baseline, and identical output across repeated evaluations.
- Quality integration: pipeline contract pass/fail/quarantine/partial-output/
  advisory, report hash tamper/wrong-revision detection, additive quality
  report fields; connector/manual on-demand evaluation without mutation.
- Promotion integration: require blocks failed/unavailable/mismatched contract
  evidence; advisory/override audit; no-op/rollback unaffected.
- Dataset page/API contract consumption and secret-redaction sentinel tests.

Implementation layout: the strict parser and store remain in
`sandman/internal/contracts` (`parse.go`, `store.go`), while the evaluator is
split by responsibility across `eval_model.go`, `eval_format.go`,
`eval_values.go`, `eval_schema.go`, `eval_expectations.go`, `eval_stats.go`,
`eval_drift.go`, and `eval_report.go` around `evaluate.go` orchestration.
Component parity and report JSON golden tests live in
`evaluate_parity_test.go` and `eval_*_parity_test.go`; opt-in synthetic
microbenchmarks live in `evaluate_bench_test.go`. See the
[dataset contracts guide](../guides/dataset-contracts.md#implementation-layout)
for per-file responsibilities and the
[benchmark guide](../contributing/benchmarks.md#contract-evaluation-microbenchmarks)
for commands and caveats. Public evaluator names, finding/gap/metric codes,
evaluation keys, and the schema-version-1 JSON report shape are unchanged by
the split.
