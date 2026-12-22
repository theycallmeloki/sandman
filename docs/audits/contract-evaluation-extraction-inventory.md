# Contract evaluation extraction inventory (G7.1)

Status: G7.1 analysis report only (inventory, dependency map, and proposed
incremental split; no Go code, tests, schemas, or other documents are changed).
Worktree: `/tmp/sandman-fifth-g1`, detached at `dc4f2fb`. Scan date:
2026-12-22.

This report maps `internal/contracts/evaluate.go` so the G7.2-G7.6 batches can
decompose the deterministic dataset-contract evaluator without changing its
report contract, evaluation key, finding codes, or behaviour. Normative
behaviour is defined by [ADR 0011](../adr/0011-dataset-contracts.md), the
[dataset contracts guide](../guides/dataset-contracts.md), and
[dataset-drift.schema.json](../dataset-drift.schema.json); the Go
implementation and checked-in fixtures are the executable authority.

## 1. Scope and footprint

- Target file: `internal/contracts/evaluate.go`, 4,164 lines.
- Top-level declarations: 93 functions/methods, 11 types, 1 constant block,
  1 package-level `var` block (three compiled regexes).
- Package: `sandman/internal/contracts`; the file imports only the standard
  library and `sandman/client`. Its own public surface is narrow:
  `EvaluatorVersion`, `FileSource`, `BaselineRevision`, `Input`, `KeyInput`,
  `EvaluationKey`, and `Evaluate`. All other declarations in the file are
  unexported package-local helpers.
- Sibling files in the same package:
  `parse.go` (1,749 lines: strict contract parser, canonical hash, path glob,
  validation report) and `store.go` (776 lines: contract state, bindings,
  immutable evaluation records).
- Tests in the package: `contracts_test.go` (1,896 lines, 15 test functions
  covering parse, store, evaluation, compatibility, drift, expectations) and
  `contract_fixtures_test.go` (337 lines, corpus and determinism tests driven
  by `testdata/contracts/expected-outcomes.json`).
- No `_test.go` file exists separately per evaluator component, and there is
  no evaluator-specific benchmark or benchmark-budget entry. The guide records
  contract qualification at L3 with no scale/recorded benchmark baseline.

Section markers already present in the file (the boundaries a mechanical
first split can follow):

| Lines | Existing section | Primary responsibility |
| --- | --- | --- |
| 1-181 | Preamble / public model | Package docs, imports, defaults, Input/Key types, evaluator sink, record model |
| 182-661 | `Evaluate` orchestrator | File selection, format parse dispatch, check aggregation, outcome, report assembly |
| 663-961 | Format parsing helpers | Bounded reads, compression/encoding, CSV/JSON/JSONL parsing, image sniffing |
| 962-1740 | `// ---- schema validation ----` | Record validation, keys/FKs, type coercion, constraints, shared value semantics |
| 1741-1947 | `// ---- observed schema and profiling ----` | Observed types, bounded profile construction |
| 1948-2633 | `// ---- compatibility ----` | Contract-to-contract compatibility rules and structural diffs |
| 2634-3690 | `// ---- expectations ----` | Aggregate/field/distribution/embedding/model/freshness expectations |
| 3691-4118 | `// ---- drift ----` | Revision drift, baseline parsing, categorical/numeric PSI |
| 4119-4164 | `// ---- shared helpers ----` | Required families and check-result helpers |

The `// ---- schema validation ----` marker spans 779 lines, but includes
shared value/coercion helpers (`scalarString`, `numericValue`, `valueKey`,
`valuesEqual`) used by profiling, expectations, compatibility, and drift.
Those helpers must be assigned to a shared foundation component, not left
inside schema validation.

## 2. Complete declaration inventory

### 2.1 Public model, evaluator sink, records, and orchestrator (lines 1-661)

| Line | Declaration | Role |
| ---: | --- | --- |
| 32 | `const` (`EvaluatorVersion`, defaults/caps) | Evaluation identity and bounded-work constants |
| 47 | `type FileSource` | Lazy immutable file read interface |
| 54 | `type BaselineRevision` | Resolved revision baseline for drift expectations |
| 61 | `type Input` | Full evaluation request and bounds |
| 92 | `type KeyInput` | Canonical evaluation-key inputs |
| 101 | `EvaluationKey` | SHA-256 identity over version/hash/commit/glob/baseline/options |
| 114 | `type evaluator` | Mutable accumulator for findings, gaps, metrics, truncation |
| 125 | `(*evaluator).addGap` | De-duplicated bounded gap insertion |
| 134 | `(*evaluator).addFinding` | De-duplicated bounded finding insertion |
| 150 | `(*evaluator).addMetric` | Bounded metric append |
| 156 | `(*evaluator).hasGap` | Gap lookup for check status/outcome aggregation |
| 165 | `type rawRecord` | Parsed row: file/index, raw and coerced maps, field order |
| 174 | `type parsedFile` | Per-file parsed records and field order |
| 182 | `Evaluate` | Orchestrates all checks and constructs the report |

`Evaluate` itself contains five embedded responsibilities that should be
separated in G7.6 while preserving exact sequencing:

1. nil-contract `unavailable` report (lines 183-199);
2. defaults/clock/evaluator setup and deterministic sorted file selection
   (lines 200-229);
3. format/parse loop with extension, compression, encoding, format dispatch,
   byte/file/record budgets, and format check status (lines 230-450);
4. schema check status and profile construction (lines 451-487);
5. compatibility, expectations, and drift dispatch, status resolution,
   required-family aggregation, check summaries, outcome, sorting, baseline
   reference, evaluation key, and final `ContractReport` (lines 489-661).

### 2.2 Format and parsing helpers (lines 663-961)

| Line | Declaration | Role |
| ---: | --- | --- |
| 663 | `readSource` | Nil-safe read and post-read limit check |
| 677 | `containsString` | Linear membership helper |
| 686 | `formatExtensions` | Contract/default extension list |
| 717 | `type compressionError` | Typed unsupported/mismatch/parse error |
| 723 | `(*compressionError).Error` | Error string |
| 725 | `applyCompression` | Magic validation; gzip decode; unsupported codecs |
| 767 | `decodeText` | UTF-8 validation/UTF-16/ISO-8859-1 decoding |
| 798 | `sniffImageType` | PNG/JPEG/GIF/WebP magic sniffing |
| 812 | `parseDelimited` | CSV/TSV parser with header/dialect handling |
| 890 | `decodeJSONValue` | `UseNumber` JSON decoder with trailing-data check |
| 904 | `parseJSONRecords` | JSON/JSONL record extraction and field ordering |

### 2.3 Schema validation, coercion, and shared value semantics (lines 962-1740)

| Line | Declaration | Role |
| ---: | --- | --- |
| 964 | `(*evaluator).validateSchemaRecords` | Field presence/null/type/constraint/extra/key validation |
| 1095 | `recordCompositeKey` | Normalized composite key with null skipping |
| 1119 | `(*evaluator).validateForeignKeyRecords` | Self-referential referential integrity |
| 1152 | `var` (`uuidRE`, `emailRE`, `decimalRE`) | Compiled immutable matchers |
| 1158 | `validateValue` | Coerce then check constraints |
| 1171 | `coerceValue` | Recursive normalized-type coercion (scalars, decimal, timestamp, struct, list, map) |
| 1381 | `parseInteger` | Signed/unsigned integer range parsing |
| 1428 | `parseFloatValue` | Numeric parsing with NaN/Inf rejection |
| 1452 | `scalarString` | Canonical scalar-to-string rendering |
| 1474 | `parseClock` | Time-of-day parsing |
| 1483 | `parseTimestampValue` | RFC3339/epoch/string timestamp parsing |
| 1516 | `epochToTime` | Seconds/millis/micros/nanos epoch conversion |
| 1531 | `decimalFits` | Decimal precision/scale fitting via `big.Rat` |
| 1560 | `checkConstraints` | Enum/min/max/length/pattern/format/items checks |
| 1663 | `valuesEqual` | Numeric/time/scalar equality for enums/constraints |
| 1680 | `numericValue` | Numeric interpretation of many Go/JSON scalar types |
| 1721 | `valueKey` | Deterministic typed key for distinct/grouping/dedup |

Note: `scalarString`, `numericValue`, `valueKey`, and `valuesEqual` are shared
across schema validation, profiling, expectations, compatibility, and drift;
they belong in a shared value-model component.

### 2.4 Observed schema and profile (lines 1741-1947)

| Line | Declaration | Role |
| ---: | --- | --- |
| 1743 | `inferRawType` | Observed raw type inference |
| 1788 | `mergeObservedType` | Type merge/widening and `mixed` fallback |
| 1807 | `observedSchema` | Per-field observed type map and field order |
| 1823 | `buildProfile` | Bounded per-field aggregate profile (nulls, distinct cap, numeric stats) |
| 1936 | `schemaFieldIndex` | Declared field-order lookup |

### 2.5 Compatibility (lines 1948-2633)

| Line | Declaration | Role |
| ---: | --- | --- |
| 1950 | `type compatRules` | Directional compatibility rule switches |
| 1965 | `reservedCompatRules` | `backward`/`forward`/`full` rule defaults |
| 2006 | `applyCompatOverrides` | Explicit contract rule overrides |
| 2030 | `(*evaluator).evaluateCompatibility` | Format/schema/key/order compatibility diff |
| 2249 | `stringSetsEqual` | Order-insensitive field-list comparison |
| 2265 | `uniqueKeyLabel` | Stable unique-key display label |
| 2272 | `uniqueKeySignature` | Unique-key structural signature |
| 2276 | `foreignKeyLabel` | Stable foreign-key display label |
| 2283 | `foreignKeySignature` | Foreign-key structural signature |
| 2287 | `formatOptionsDiffer` | Format option diff |
| 2304 | `formatSummary` | Bounded format summary string |
| 2308 | `fieldTypesEqual` | Recursive normalized type equality |
| 2356 | `typeString` | Stable type rendering (`decimal`, `timestamp`) |
| 2381 | `intWidth` | Integer integer-digit width for widen checks |
| 2403 | `isTypeWiden` | Directional type lattice and decimal coverage |
| 2474 | `compareConstraints` | Constraint relax/tighten classification |
| 2579 | `floatPtrEqual` | Nil-aware float pointer equality |
| 2585 | `intPtrEqual` | Nil-aware int pointer equality |
| 2591 | `boolPtrEqual` | Nil-aware bool pointer equality |
| 2597 | `ptrBool` | Nil-safe bool dereference |
| 2599 | `enumSetsEqual` | Enum set equality via `valuesEqual` |
| 2606 | `isSubset` | Value subset check via `valuesEqual` |
| 2622 | `stringSlicesEqual` | Ordered string-slice equality |

### 2.6 Expectations and statistical evaluation (lines 2634-3690)

| Line | Declaration | Role |
| ---: | --- | --- |
| 2636 | `expectationsDeclared` | Whether any non-drift expectation is declared |
| 2646 | `recordFieldNull` | Coerced/raw null/presence lookup |
| 2657 | `recordFieldValue` | Coerced/raw value lookup |
| 2668 | `observedFieldNames` | Sorted observed field names |
| 2683 | `canonicalRecordKey` | Deterministic hash of all present fields |
| 2701 | `duplicateRowCount` | Count of duplicate full rows |
| 2715 | `fieldNonNullCount` | Non-null field count |
| 2725 | `(*evaluator).evaluateExpectations` | All non-drift expectations and baseline lazy loader |
| 3074 | `categoryDisplay` | Key prefix stripping for category labels |
| 3083 | `sortedCategoryLabels` | Bounded sorted category display |
| 3095 | `type distributionFieldStats` | Bounded current/baseline distribution statistics |
| 3108 | `buildDistributionFieldStats` | Build counts/values/null/distinct stats |
| 3141 | `(distributionFieldStats).nullRatio` | Null ratio |
| 3148 | `(distributionFieldStats).distinctRatio` | Distinct ratio |
| 3155 | `(distributionFieldStats).mean` | Numeric mean presence/value |
| 3162 | `(distributionFieldStats).distribution` | Category distribution ratios |
| 3173 | `distributionExpectationFields` | Explicit plus bounded sorted auto fields |
| 3221 | `(*evaluator).evaluateDistributionExpectation` | Null/distinct/mean/PSI/category deltas |
| 3418 | `embeddingVectorLength` | Vector shape/length parsing from arrays/strings |
| 3456 | `(*evaluator).evaluateEmbeddingExpectation` | Embedding dimensionality expectations |
| 3532 | `type modelEvaluationMetrics` | Accuracy/precision/recall/F1 container |
| 3540 | `modelLabel` | Normalized expected/predicted label |
| 3549 | `computeModelEvaluationMetrics` | Macro model metrics over label pairs |
| 3622 | `(*evaluator).evaluateFreshness` | Freshness/future-skew via commit or evaluation time |

`evaluateExpectations` also owns an inner lazy baseline parser (`loadBaseline`),
baseline-truncation handling, aggregate range checks, max-null ratio, duplicate
ratio, `maxRowReduction`, sorted field expectations, distribution dispatch,
embedding, model evaluation, and freshness. Its `parsed []parsedFile` argument
is accepted but not used in the current body; this is a known cleanup
candidate after extraction, not during G7.1.

### 2.7 Drift detection and PSI (lines 3691-4118)

| Line | Declaration | Role |
| ---: | --- | --- |
| 3693 | `driftRequired` | Whether quality requires the drift family |
| 3705 | `(*evaluator).evaluateDrift` | Revision schema drift and distribution drift |
| 3918 | `parseNeutralFiles` | Sorted-path baseline parsing with default caps |
| 3970 | `categoricalDistribution` | Category ratio distribution |
| 3997 | `numericValues` | Numeric field extraction |
| 4017 | `computePSI` | Categorical/sorted-key PSI with epsilon and fallback |
| 4053 | `computeNumericPSI` | Fixed 10-bin numeric PSI |

Drift uses `parseNeutralFiles` rather than the main `Evaluate` parse loop, so
it has separate default caps (`defaultMaxFiles`, `defaultMaxRecords`) and
ignores the request's custom `MaxFiles`/`MaxRecords`/`MaxBytes`; extraction
must preserve this unless a separate behaviour change is approved and fixtures
are updated.

### 2.8 Shared/result helpers (lines 4119-4164)

| Line | Declaration | Role |
| ---: | --- | --- |
| 4121 | `requiredFamilies` | Required check families (default four; drift opt-in) |
| 4135 | `checkResult` | `ContractCheckResult` constructor |
| 4139 | `checkSummary` | Bounded summary string |
| 4143 | `countKind` | Count findings by kind |
| 4153 | `checkForKind` | Map finding kind to check result |

Note: `checkSummary` currently takes two counts but formats only kind, status,
and finding count; preserve this output exactly during code motion.

## 3. Public callers, imports, and package coupling

### 3.1 Outgoing dependencies

`internal/contracts/evaluate.go` imports:

- standard library: `bytes`, `compress/gzip`, `crypto/sha256`, `encoding/csv`,
  `encoding/hex`, `encoding/json`, `fmt`, `io`, `math`, `math/big`, `path`,
  `regexp`, `sort`, `strconv`, `strings`, `time`, `unicode/utf16`,
  `unicode/utf8`;
- module package `sandman/client` for `DatasetContract`, `ContractFormat`,
  `ContractSchema`, `ContractFieldType`, `ContractConstraints`,
  `ContractExpectations`, `ContractQuality`, `ContractReport`, and report
  sub-types.

Package-local dependencies from `parse.go`: `MatchPathGlob`,
`isDelimitedFormat`, and parser helpers used at the boundary. `Evaluate`
does not call the store or file-system APIs directly; callers inject
`FileSource.Read` closures and resolved contract/baseline documents.

### 3.2 Importers and callers

| Caller | Use of `internal/contracts` evaluator surface |
| --- | --- |
| `api_contracts.go` | `revisionContractFiles` builds `[]contracts.FileSource` (380-406); baseline resolution builds `*contracts.BaselineRevision` (593-608); on-demand evaluation calls `contracts.Evaluate` (612); caller marshals report, hashes it, and stores `ContractEvaluationRecord` |
| `contract_quality.go` | Pipeline quality output files build `[]contracts.FileSource` (31-62); baseline revision builds `*contracts.BaselineRevision` (85-116); quality hook calls `contracts.Evaluate` (219), marshals/hashes report, stores evaluation |
| `api_contracts_test.go` | Imports `internal/contracts`; exercises API evaluation and quality-hook evidence |
| `internal/contracts/*_test.go` | Direct `Evaluate` calls and package-internal helper assertions; fixture corpus/determinism |
| `dataset_contract_fixtures_test.go` (root) | Drives fixtures through in-process daemon HTTP evaluation/binding/quality boundary |
| `internal/cli/contracts.go`, `api_dataset_pages.go`, `runtime_state.go` | Use parser/store/ref types; CLI evaluation goes through daemon HTTP, not direct `Evaluate` |

Only two production call sites call `Evaluate` (`api_contracts.go:612` and
`contract_quality.go:219`). Any file split inside `package contracts` is
invisible to them; changing exported names or the JSON shape is not.

### 3.3 Report consumers and persistence coupling

Both production callers do:

1. `json.Marshal(report)` and SHA-256 the bytes into `ReportHash`;
2. use `report.EvaluationKey` as both `EvaluationID` and `EvaluationKey`;
3. persist the full `ContractReport` in `contracts/evaluations/<key>.json`
   through `Store.SaveEvaluation`.

The report is also embedded in quality evidence and read by CLI/HTTP renderers
and the dataset page. Therefore code motion must preserve byte-for-byte JSON
output for equal inputs, not merely Go struct equality.

## 4. Serialization and wire contracts

Normative JSON shape is `client.ContractReport` in
`client/dataset_contracts.go` and
[dataset-drift.schema.json](../dataset-drift.schema.json):

- `schemaVersion: 1`; required report fields include `contract`, `revision`,
  `pathGlob`, `baseline`, `evaluatedAt`, `outcome`, `checks`, `findings`,
  `metrics`, `gaps`, `complete`, `truncated`; optional `evaluationKey` and
  `profile`.
- `additionalProperties: false` on report and nested objects; arrays are
  capped (`checks` 1-16, `findings`/`metrics` 4096, `gaps` 256, profile fields
  2048).
- Empty report slices must serialize as `[]`, never `null`; the fixture
  determinism test checks `"checks":null`, `"findings":null`, `"metrics":null`,
  `"gaps":null` are absent.
- Findings are sorted stable by severity rank (`breaking`, `warning`, `info`),
  then `kind`, `code`, `subject`, `message`.
- Metrics are sorted stable by `name`, `field`, `kind`.
- Gaps are de-duplicated by `(code, subject)` and returned in insertion order;
  they are not sorted separately, so all insertion paths must remain
  deterministic.
- Public finding codes emitted by `evaluate.go` are:
  `format_missing_extensions`, `format_unreadable`, `format_dialect_mismatch`,
  `format_parse_error`; `schema_missing_field`, `schema_unexpected_field`,
  `schema_type_mismatch`, `schema_null_violation`,
  `schema_constraint_violation`, `schema_key_violation`,
  `schema_reference_violation`; `compatibility_baseline_missing`,
  `compatibility_format_changed`, `compatibility_breaking`;
  `expectation_failed`, `expectation_unavailable`,
  `expectation_freshness_failed`; `drift_baseline_unavailable`,
  `drift_schema_added_field`, `drift_schema_removed_field`,
  `drift_schema_type_changed`, `drift_null_ratio_changed`,
  `drift_distinct_ratio_changed`, `drift_mean_shift`,
  `drift_distribution_shift`.
- Gap codes emitted here: `no_matching_files`, `format_unreadable`,
  `schema_unreadable`, `baseline_unavailable`, `evaluation_truncated`;
  nil-contract returns `evaluator_unavailable`. `profile_unavailable` and
  `contract_unbound` are documented elsewhere and are not produced by this
  file or its nil-contract path.
- Metric names emitted here: `nullRatio`, `duplicateRatio`, `rowReduction`,
  `embeddingDimensionality`, `modelEvaluation.*` (`accuracy`, `precision`,
  `recall`, `f1`), `distinctRatio`, `mean`, `psi`, `addedCategories`,
  `removedCategories`, `categoryShareDelta`.
- `EvaluationKey` = SHA-256 over NUL-joined
  `(EvaluatorVersion, contractHash, revisionCommit, pathGlob, baselineIdentity,
  options)`. `EvaluatorVersion` is `sandman.dataset-contract-evaluator.v1`.
  `options` is `evaluationTime=<RFC3339Nano>` when caller supplied time.
  Extraction must not alter key inputs or ordering; changing semantics that
  alter reports should bump the evaluator version only as an explicit,
  separately authorized contract change.
- `EvaluatedAt` uses the supplied `EvaluationTime` when non-zero, otherwise
  `time.Now().UTC()`, formatted with `time.RFC3339Nano`. Determinism tests fix
  `EvaluationTime` and compare repeated marshalled reports byte-for-byte.
- `expected`/`actual` and `evidence` fields carry only bounded scalars,
  slices, or aggregate values; they must remain JSON-marshalable and bounded.
  Extraction must not start storing raw records or file bytes in evidence.

## 5. Performance, determinism, and extraction constraints

Current bounded-work constraints embedded in the evaluator:

| Bound / determinism rule | Location / value |
| --- | --- |
| Default file, byte, record caps | 200 files, 8 MiB, 100,000 records (`evaluate.go:35-38`, applied in `Evaluate`) |
| Custom request caps | `Input.MaxFiles/MaxBytes/MaxRecords`; zero means default |
| Byte budget | Checked before read; `readSource` rejects oversized result; gzip decode capped at `defaultMaxBytes+1` (`evaluate.go:745`) |
| Record budget | Pre-parse slice plus post-parse trim and `evaluation_truncated` gap |
| Findings/metrics cap | 4096 (`maxFindings`); gaps cap 256 (`maxGaps`) |
| Distinct tracking cap | 10,000 (`maxDistinctTrack`) with `DistinctTruncated`/`categoriesTrunc` unavailable evidence |
| Distribution sample | Default 10,000 from sorted-path prefix (`evaluateDistributionExpectation`) |
| Numeric PSI bins | 10 fixed bins; epsilon `1e-6`; sorted categorical keys |
| File ordering | Selected files sorted by `Path` before reading |
| Determinism anchors | Fixture corpus asserts outcome/status/code/subject/gap/complete/truncated; determinism test repeats 16 times and byte-compares JSON |

Performance hot spots relevant to extraction boundaries:

- `buildProfile` is fields × records with per-field distinct map and value
  conversion; `duplicateRowCount` hashes a canonical string per record via
  `canonicalRecordKey`; `validateForeignKeyRecords` builds a target set per FK
  and scans records twice; `computeModelEvaluationMetrics` loops labels ×
  pairs (quadratic in distinct labels); `computePSI` sorts union keys.
- Extraction should keep same-package method calls and avoid introducing
  interfaces, copies of `[]rawRecord`, extra map allocations, or a second
  parse loop. `rawRecord` contains maps and slices; copying a slice header is
  fine, deep-copying it is not.
- Determinism hazards to preserve: map iteration is used in compatibility key
  loops and field auto-discovery; current outputs are either sorted later
  (findings/metrics) or sorted before construction. Any new map iteration that
  reaches emission, entity truncation at `maxFindings`, or gap ordering can
  break determinism or fixture hashes.
- `gzip` decompression currently uses `defaultMaxBytes`, not the caller's
  `MaxBytes`; this is a bounded-work discrepancy to preserve during G7.2-G7.6
  and consider only as a separate behavior fix with tests.
- No contract-evaluator benchmark budget exists (guide limitations explicitly
  say no scale/recorded benchmark baseline). Batches may add micro-benchmarks
  only if requested; they are not a prerequisite for code motion.
- Dead or unused artifacts discovered (do not remove in G7.1): `Evaluate`'s
  `bytesBudgetExceeded` assignment, `decimalFits` `fracDigits` computation,
  `buildProfile`'s raw-numeric `if ... { _ = n }` block, and
  `evaluateExpectations`'s unused `parsed` parameter. `checkSummary` ignores
  its two count arguments. Cleanup should be behavior-neutral and kept in a
  separate final step with fixture coverage.

## 6. Proposed incremental extraction plan (G7.2-G7.6)

### 6.1 Package decision

Primary recommendation: keep a single Go package,
`sandman/internal/contracts`, and split `evaluate.go` into cohesive files
first. The evaluator's `*evaluator` sink, unexported `rawRecord`/`parsedFile`,
closures (`loadBaseline`, compatibility `emit`), and shared coercion/value
semantics are tightly coupled; creating subpackages now would require
exporting internal models or adding callback/interface layers solely to move
code. That raises API, serialization, and performance risk without a reusable
external consumer. File-level split gives the same component boundaries,
keeps the public API and tests untouched, and keeps same-package tests working.

If a future consumer needs pure statistical helpers after G7.6, the only
plausible deferred package is a dependency-light `internal/contracts/evalstats`
(for PSI/binomial/distribution arithmetic parameterized over scalar slices and
maps); do not create it in G7.2-G7.6 unless a real second consumer appears.
Regardless of file split, no new package-level mutable state should be added;
the existing compiled regex `var` block is immutable and should remain so.

### 6.2 Target file layout and component ownership

| Target file | Owns | Source lines | Public surface |
| --- | --- | --- | --- |
| `evaluate.go` | `Evaluate` orchestration and status/result wiring (shrinks to orchestration) | 182-661 | `Evaluate` remains exported |
| `eval_model.go` | Constants, input/source types, evaluator sink, `rawRecord`, `parsedFile`, evaluation key | 32-181 | Existing exported types/functions unchanged; unexported types stay package-local |
| `eval_format.go` | Bounded reads, format/compression/encoding, CSV/JSON/JSONL parsing, image sniffing | 663-961 | Unexported |
| `eval_schema.go` | Schema record validation, composite/foreign keys, constraints | 964-1740 (minus shared value helpers) | Unexported |
| `eval_values.go` | Shared scalar/numeric/value-key/equality/timestamp/decimal helpers | 1381-1740 helpers used across components | Unexported |
| `eval_profile.go` | Observed schema and profile construction | 1743-1947 | Unexported |
| `eval_compat.go` | Compatibility rules, type/constraint comparisons, labels/signatures | 1950-2633 | Unexported |
| `eval_expectations.go` | Aggregate/field expectations, baseline loader, embedding/model/freshness | 2636-3690 | Unexported |
| `eval_distribution.go` | Distribution stats/fields/PSI helpers and PSI math | 3074-3417, 3693-4118 portion | Unexported; split from drift only if dependencies stay one-way |
| `eval_drift.go` | `driftRequired`, `evaluateDrift`, `parseNeutralFiles`, categorical/numeric helpers | 3693-4118 | Unexported |
| `eval_report.go` | Required families, check constructors/summaries, outcome/check sorting, baseline/key assembly | 4119-4164 plus `Evaluate` result blocks | Unexported |
| `eval_helpers.go` (optional) | Small pure helpers (`containsString`, pointer equality, string slice equality) | Cross-cutting | Unexported |

Practical split order should avoid moving `computePSI`/`computeNumericPSI`
twice: leave PSI math in the drift file during G7.4, then move distribution
statistics as needed in G7.5, or create `eval_stats.go` once in G7.4 that
contains distribution stats plus PSI math and have G7.5's drift file call it
within the same package. Either is same-package and zero-risk at compile time;
the batch table below assigns `eval_stats.go` in G7.4 to avoid a second move.

### 6.3 Batch table (recommended order)

| Batch | Components extracted | Source ranges | New/changed files | Risk | Required targeted tests |
| --- | --- | --- | --- | --- | --- |
| G7.2 | Foundation + format/parsing + schema coercion/validation | 1-181, 663-1740 | `eval_model.go`, `eval_format.go`, `eval_schema.go`, `eval_values.go`; trim `evaluate.go` | Medium-high (largest compile surface; shared helpers; coercion/error text) | `go test -count=1 ./internal/contracts` (all package tests, including fixtures + determinism); `make test-contracts`; focused CSV/unique/FK/null tests; root API contract tests |
| G7.3 | Observed schema/profile + compatibility | 1741-2633 | `eval_profile.go`, `eval_compat.go` | Medium (profile sort/distinct cap; compatibility map loops/severity) | `go test -count=1 ./internal/contracts`; `TestEvaluateCSVConformanceAndExpectations`, compatibility tests (`303`, `683`), drift schema test (`1070`), fixture corpus/determinism; root API `TestContractAPICRUD...` |
| G7.4 | Expectations and statistical evaluation | 2634-3690 (distribution stats moved to `eval_stats.go`) | `eval_expectations.go`, `eval_stats.go` | Medium-high (closures, baseline truncation, sampling, PSI/model metrics, freshness) | `go test -count=1 ./internal/contracts`; null/duplicate, row-reduction, distribution/category, embedding, model-evaluation tests; fixture corpus/determinism; quality-hook API tests |
| G7.5 | Drift detection + baseline parsing + remaining PSI helpers | 3691-4118 | `eval_drift.go`; move PSI helpers if not already in `eval_stats.go` | Medium (baseline default caps, map/sort determinism, warning severity) | `go test -count=1 ./internal/contracts`; `TestEvaluateDriftAndBindingResolutionData`, `TestEvaluateDriftSchemaRemovalAndTypeChange`, fixture drift/missing-baseline cases, determinism; root `TestDatasetContractFixtureAPIEndToEnd` |
| G7.6 | Orchestration, result construction, shared helpers, behavior-neutral cleanup | 182-661, 4119-4164, untracked dead artifacts | `eval_report.go`, slim `evaluate.go`, optional `eval_helpers.go`; remove verified dead params/locals only if tests prove neutral | Medium (report ordering/caps/key/report hash; API/CLI/stored evidence) | `go test -count=1 ./internal/contracts`; `make test-contracts`; root API contract + fixture end-to-end tests; CLI contract tests; `make test-json-contracts` if available |

### 6.4 Per-batch details and exit criteria

#### G7.2 — Foundation, format parsing, schema validation

- **Scope:** Move constants, public types, `EvaluationKey`, `evaluator` sink,
  record types, format helpers, schema validation, coercion, constraints, and
  shared value helpers from `evaluate.go` into same-package files. Keep
  `Evaluate` in `evaluate.go` for now, calling the moved package-level helpers
  and methods.
- **Boundary rule:** `eval_model.go` has no dependency on parsing or checks;
  `eval_format.go` depends on model/record types; `eval_schema.go` depends on
  model/value helpers. Keep `valueKey`/`numericValue`/`scalarString` in
  `eval_values.go` so expectations/drift/profile can depend on them without
  dragging schema validation logic into their files.
- **Risk controls:** Preserve exact coercion error strings (finding messages
  and `expected`/`actual` values are report-visible), regex compilation once
  at package init, CSV/JSON record `Index`/`Order` semantics, and the existing
  gzip/read limits. Do not alter `MaxFiles/MaxBytes/MaxRecords` behavior.
- **Exit:** Package compiles; fixture corpus and determinism pass byte-for-byte;
  all `internal/contracts` tests pass; no exported API diff; no new package
  globals.

#### G7.3 — Profile and compatibility

- **Scope:** Move `inferRawType` through `schemaFieldIndex` and the entire
  compatibility section into `eval_profile.go` and `eval_compat.go`.
- **Risk controls:** `buildProfile` field ordering must remain declared-schema
  order first, then observed order, then lexical; `maxDistinctTrack` truncation
  must stay exact. Compatibility findings must keep severity/onViolation rules,
  labels/signatures, and sorted output. Because `evaluateCompatibility` iterates
  maps for unique/FK diffs, verify that cap/truncation does not become
  nondeterministic; findings are sorted after all checks, and fixture
  determinism catches map-order changes in emitted values.
- **Exit:** Compatibility tests and fixture compatibility cases pass; profile
  JSON bytes unchanged; determinism test passes 16 repetitions.

#### G7.4 — Expectations and statistical evaluation

- **Scope:** Move `expectationsDeclared` through `evaluateFreshness` into
  `eval_expectations.go`, and split `distributionFieldStats`,
  `buildDistributionFieldStats`, category labels, `distributionExpectationFields`,
  `evaluateDistributionExpectation`, and PSI math into `eval_stats.go` if that
  avoids cross-file churn. Keep `evaluateExpectations` baseline lazy-loader
  closure semantics (attempt once, cache result, baseline truncation sets
  evaluator truncation and gap).
- **Risk controls:** Preserve sampled prefix semantics (`sampleSize` default
  10,000), bounded distinct/category truncation to `expectation_unavailable`,
  metric `Status` strings, model metric macro averaging, freshness reference
  time (`CommitTime` vs `EvaluationTime`), and all `expected`/`actual`/evidence
  shapes. Do not turn map-backed category keys into unsorted emission.
- **Exit:** All expectation tests pass (null/duplicate, row reduction,
  distribution/category, embedding, model evaluation), fixture determinism
  passes, quality-hook tests pass.

#### G7.5 — Drift detection

- **Scope:** Move `driftRequired`, `evaluateDrift`, `parseNeutralFiles`,
  `categoricalDistribution`, `numericValues`, and any remaining PSI helpers
  into `eval_drift.go`.
- **Risk controls:** Drift uses `defaultMaxFiles`/`defaultMaxRecords` and its
  own sorted-path baseline parse; keep that independent of request caps unless
  explicitly changed later. Preserve schema drift policy defaults
  (`MaxSeverity` default `warning`, added/removed/type policies), distribution
  threshold defaults (0.2/0.2/0.5/0.25), and break/warning status differences
  between expectation distribution and drift distribution.
- **Exit:** Drift unit tests and fixture drift/missing-baseline cases pass;
  fixture API end-to-end passes with idempotent records and unchanged branch
  heads.

#### G7.6 — Orchestration, result construction, cleanup

- **Scope:** Reduce `Evaluate` to sequential orchestration by extracting
  result construction (nil-contract report, check status resolution, outcome
  aggregation, finding/metric sorting, baseline reference, evaluation key,
  final report) into `eval_report.go`; move shared check helpers. Only after
  the split is stable, remove dead locals/params (`bytesBudgetExceeded`,
  `fracDigits`, unused raw-numeric block, unused `parsed` argument) in
  behavior-neutral commits with fixture coverage; do not change `checkSummary`
  output.
- **Risk controls:** The aggregation order determines `outcome` and check
  statuses; sorting and cap timing determine JSON and report hash. Keep
  `EvaluatedAt` and `EvaluationKey` inputs exact, keep empty slices non-nil,
  keep `Complete` tied to gaps/truncation, and never change `EvaluatorVersion`
  as part of extraction.
- **Exit:** Full `make test-contracts`; root API contract/quality/fixture tests;
  CLI contract tests; any JSON contract selector including contract fixtures.
  No documentation change is required for internal file moves unless the
  repository's doc conventions later request it; this audit report is the
  hand-off map.

### 6.5 Dependency direction after split

Recommended one-way dependencies within `package contracts`:

```
eval_model.go
   ^        ^          ^          ^          ^
eval_format.go  eval_values.go  eval_report.go
   ^             ^
eval_schema.go  eval_profile.go -> eval_compat.go
                     ^
        eval_expectations.go / eval_stats.go
                     ^
                eval_drift.go
                     ^
                evaluate.go (orchestration)
```

(Arrows indicate "depends on"; actual Go compilation allows same-package
references, but keeping this direction makes future subpackage extraction
possible. `eval_report.go` uses only model/check helpers and no check-specific
logic.)

## 7. Risks and residuals

1. **Byte-level report determinism is the primary regression risk.** Callers
   hash `json.Marshal(report)` for `ReportHash`; fixture determinism compares
   bytes across 16 runs. Any map-order, slice-order, empty-vs-nil, timestamp,
   or evidence-shape change can alter stored evaluation identity.
2. **Finding/metric caps interact with insertion order.** `addFinding` and
   `addMetric` drop entries after 4096 in insertion order; extraction must not
   reorder map-driven emission before caps are hit. Current fixture corpus is
   small and may not exercise cap saturation; keep existing ordering logic.
3. **Baseline parsing has separate caps.** `parseNeutralFiles` uses defaults,
   not request bounds, and `gzip` uses `defaultMaxBytes` rather than
   `Input.MaxBytes`. Preserve for extraction; log as a separate bounded-work
   decision.
4. **Error strings and evidence values are wire-visible.** Coercion/constraint
   messages appear in findings; moving helpers must not rewrite formatting or
   float/scalar conversion. `checkSummary` output is intentionally unchanged
   despite unused counts.
5. **No evaluator-specific benchmark baseline.** Performance constraints are
   structural (caps, deterministic sampling, single parse). G7.2-G7.6 should
   avoid allocation/copy regressions, but measured scale qualification remains
   a separate qualification gap noted by the guide.
6. **Shared value semantics span components.** `numericValue`, `valueKey`,
   `scalarString`, and `valuesEqual` are used by schema, profile,
   compatibility, expectations, and drift. Keeping them in `eval_values.go`
   prevents accidental divergence; moving them into any check-specific file
   would create cross-component edits later.
7. **Unused `parsed` argument and dead branches** are low-risk cleanup only;
   removing them before the mechanical split would mix behavior-neutral cleanup
   with code motion. Defer to G7.6 and rely on fixture tests.
8. **Package extraction remains deferred.** A future `evalstats` subpackage is
   reasonable only for pure functions with a proven second consumer; creating
   subpackages now would expose internal record types or add interface churn,
   with no benefit to the public contract evaluator surface.

## 8. Verification for this report

G7.1 changes only this report file; no Go code, tests, schemas, scripts, or
other documentation were edited. In the worktree at the time of hand-off:

- `scripts/check-markdown-links.sh` — passed: scanned 173 Markdown files,
  checked 4,229 internal links and 553 heading anchors.
- `scripts/check-lifecycle-docs-policy.sh --static-only` — passed: Markdown
  link/anchor guard, terminology guard, and all static lifecycle/state policy
  checks OK (Go sync guards intentionally skipped by `--static-only`).
- `__pycache__` directories generated by the Markdown checker were removed;
  `git status --short` shows only this new report file.
