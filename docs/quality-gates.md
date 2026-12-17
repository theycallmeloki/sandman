# Pipeline quality expectations (`sandman.yaml`)

A pipeline may declare a `quality` block describing the minimum quality its
output must meet before it is considered successful. The block is optional:
a pipeline without `quality` behaves exactly as before, so existing project
files remain valid. Validate a file locally with the existing offline command:

```sh
sandman validate sandman.yaml
sandman validate sandman.yaml --json
```

Quality expectations are declarative schema and validation only. Executing
checks, recording evidence, and applying quarantine or failure policy at
runtime are separate pipeline concerns; this page defines what a project may
declare and how invalid declarations are reported. A JSON Schema mirror of
the block lives at [`quality-gates.schema.json`](quality-gates.schema.json);
the strict Go parser/validator in `sandman/internal/project` is the source of
truth.

## Example

```yaml
apiVersion: sandman/v1
kind: Project
name: ml-demo

repos:
  - name: raw-data
  - name: quarantine

images:
  - name: trainer
    image: python:3.12-slim

inputs:
  - name: training_files
    repo: raw-data
    glob: "/*.csv"

pipelines:
  - name: train
    image: trainer
    input: training_files
    quality:
      minFiles: 1
      minDatums: 10
      maxFailureRatio: 0.05
      requiredPaths:
        - "model.bin"
        - "metrics/*.json"
      checks:
        - name: non-empty-output
          builtin: nonempty
        - name: metrics-schema
          builtin: schema
          schemaPath: "schema/metrics.json"
          pattern: "metrics/*.json"
        - name: expected-files
          builtin: expectedExtensions
          extensions: [".json", ".parquet"]
        - name: no-large-shrink
          builtin: maxSizeReduction
          maxReductionRatio: 0.5
        - name: previous-output
          builtin: previousOutput
          minRetainedRatio: 0.8
        - name: custom-validate
          command: ["python", "validate_output.py", "--strict"]
          timeout: 2m
          expectedExitCode: 0
          artifact: "quality/report.json"
      quarantine:
        enabled: true
        onFailure: quarantine
        repository: quarantine
        branch: quarantine/out
        pathPrefix: ".quarantine"
```

## Shorthand expectations

All shorthand fields are optional. A `quality` block must declare at least
one expectation, check, or quarantine policy (empty lists do not count); an
empty `quality: {}` is rejected.

| Field | Type | Default | Limits and validation |
| --- | --- | --- | --- |
| `minFiles` | integer | `0` (disabled) | `0..1000000`. Below-zero or above-limit values fail with `invalid_quality` at `pipelines[i].quality.minFiles`. |
| `minDatums` | integer | `0` (disabled) | `0..1000000`; same diagnostics at `.minDatums`. |
| `maxFailureRatio` | number | `0` (no failures) | Finite number in `0..1` inclusive (`0.05` allows at most 5% failed datums; `1` allows any ratio). NaN, infinity, and out-of-range values fail at `.maxFailureRatio`. |
| `requiredPaths` | list of strings | empty | At most 256 entries. Each entry is a relative output path or glob pattern; see [Path and glob validation](#path-and-glob-validation). Duplicate entries fail with `duplicate_name` at `.requiredPaths[j]`. |
| `checks` | list of check definitions | empty | At most 64 checks; see [Checks](#checks). |
| `quarantine` | mapping | omitted (equivalent to defaults when present) | See [Quarantine policy](#quarantine-policy). |

`minFiles`/`minDatums` only constrain counts when non-zero. `maxFailureRatio`
uses the ratio of failed datums to total datums; `0` means any failed datum
fails the gate.

## Checks

Each entry in `checks` has a unique `name` and is exactly one of two kinds:

- a **built-in** check: `builtin: <kind>` plus the parameters that kind
  accepts;
- a **custom command** check: `command: [<argv...>]` plus optional execution
  fields.

Setting both `builtin` and `command`, or neither, fails with `invalid_quality`
at the check path. Unknown fields at any nesting level fail with
`unknown_field`, duplicate YAML keys fail with `duplicate_field`, and values
of the wrong YAML type fail with `invalid_type` (no scalar coercion).

### Check names

- Required, 1-64 characters, matching `[A-Za-z][A-Za-z0-9_-]*`.
- Names must be unique within a pipeline's `quality.checks`; duplicates fail
  with `duplicate_name` naming the first declaration.
- A check name may not equal a built-in check name (`nonempty`, `minFiles`,
  `minDatums`, `maxFailureRatio`, `requiredPaths`, `expectedExtensions`,
  `schema`, `maxSizeReduction`, `previousOutput`); such a name fails with
  `invalid_quality`.
- Each built-in kind may be configured once per pipeline: declaring the same
  built-in kind twice, or combining a shorthand field (`minFiles`,
  `minDatums`, `maxFailureRatio`, `requiredPaths`) with a check using the
  same built-in kind, fails with `invalid_quality` at the conflicting
  `builtin` field.

### Built-in checks

| `builtin` | Parameters | Defaults | Notes |
| --- | --- | --- | --- |
| `nonempty` | none | — | Output must contain at least one file. Extra fields are rejected. |
| `minFiles` | `minFiles` (integer) | `1` | Parameter range `1..1000000`. Conflicts with the shorthand `minFiles` field. |
| `minDatums` | `minDatums` (integer) | `1` | Parameter range `1..1000000`. Conflicts with the shorthand `minDatums` field. |
| `maxFailureRatio` | `maxFailureRatio` (number) | `0` | Finite in `0..1`. Conflicts with the shorthand `maxFailureRatio` field. |
| `requiredPaths` | `paths` (list of strings, required, non-empty) | — | Same path/glob and duplicate rules as shorthand `requiredPaths`; conflicts with the shorthand field. |
| `expectedExtensions` | `extensions` (list of strings, required, non-empty) | — | At most 64 dot-prefixed extensions such as `.json` or `.parquet` (2-32 characters: dot, letter/digit, then letters, digits, `.`, `_`, `+`, `-`). Duplicates are case-insensitive and fail with `duplicate_name`. |
| `schema` | `schemaPath` (string, required), optional `pattern` (glob) | `pattern` defaults to `*` | `schemaPath` is a relative literal path; `pattern` selects output files by relative glob. Missing `schemaPath` fails with `missing_required`. |
| `maxSizeReduction` | `maxReductionRatio` (number) | `0.5` | Finite in `0..1`; maximum allowed fractional size reduction versus the previous successful output. |
| `previousOutput` | `minRetainedRatio` (number) | `0.8` | Finite in `0..1`; minimum retained fraction compared with the previous successful output. |

Fields that do not belong to the selected built-in kind are rejected at their
field path with `invalid_quality` (for example `paths` on `nonempty`, or
`timeout` on a built-in check).

### Custom command checks

| Field | Type | Default | Limits and validation |
| --- | --- | --- | --- |
| `command` | list of strings, required | — | 1-128 arguments, at most 16384 total bytes. The executable (`command[0]`) must not be blank; arguments may not contain NUL, CR, or LF. |
| `timeout` | duration string | `60s` | Positive Go duration (for example `30s`, `5m`), at most `24h`. |
| `expectedExitCode` | integer | `0` | `0..255`. |
| `artifact` | string | omitted | Optional relative literal path for structured result evidence (no URL scheme, no glob, no traversal). |

Built-in parameter fields (`minFiles`, `minDatums`, `maxFailureRatio`, `paths`,
`extensions`, `pattern`, `schemaPath`, `maxReductionRatio`,
`minRetainedRatio`) on a command check are rejected with `invalid_quality`.

## Path and glob validation

`requiredPaths`, a built-in `paths` list, and `schema.pattern` entries are
relative output paths. Every path is validated as follows:

- non-empty, at most 512 characters, no control characters or newlines;
- forward slashes only (no backslashes);
- no URL scheme (for example `s3://bucket/data` or `file:///tmp/x` fails
  with a message naming the scheme);
- relative, not absolute (no leading `/`);
- no empty, `.`, or `..` path components, so a path cannot escape the output
  root;
- glob entries use Go `path.Match` syntax per path component (`*`, `?`,
  `[...]`); malformed patterns such as `metrics/[` fail with
  `invalid_quality`.

Literal-path fields (`schemaPath`, `artifact`, `quarantine.pathPrefix`) follow
the same rules but reject glob metacharacters (`*`, `?`, `[`, `]`).

## Quarantine policy

| Field | Type | Default | Limits and validation |
| --- | --- | --- | --- |
| `enabled` | boolean | `true` | Whether quarantine handling is enabled when a gate fails. |
| `onFailure` | string | `quarantine` | One of `quarantine` or `fail`; other values fail with `invalid_quality` at `.quarantine.onFailure`. `fail` rejects the output without preserving it in quarantine. |
| `repository` | string | unset | Optional repository name that must be a safe name, must be declared under `repos` (otherwise `missing_reference`), and must not be the pipeline's own output repository (otherwise `invalid_quality`). When unset, runtime quarantine handling chooses its destination. |
| `branch` | string | unnamed/default branch | Optional branch name, at most 255 characters, no whitespace/control characters or characters/sequences invalid in branch names (`..`, `//`, `@{`, `~^:?*[\`), and no leading `-` or `/`. |
| `pathPrefix` | string | `.quarantine` | Relative literal path prefix for quarantined outputs; no URL scheme, no glob, no `.`/`..` components. |

An empty `quarantine: {}` block is valid and selects the defaults above.

## Diagnostics

Quality validation uses the same deterministic, bounded report as all
project validation. Diagnostics carry a code, field path, and line. In
addition to the existing codes, quality rules emit:

| Code | Meaning |
| --- | --- |
| `invalid_quality` | Invalid quality value, unsupported built-in kind or policy, conflicting/duplicate built-in kind, wrong parameter for a built-in/custom kind, invalid path/glob/extension/branch, or empty `quality` block. |
| `duplicate_name` | Duplicate check name, duplicate `requiredPaths`/`paths` entry, or duplicate extension. |
| `missing_required` | Missing check name, missing required built-in parameter (`paths`, `extensions`, `schemaPath`), or missing `quality.check.command`. |
| `missing_reference` | Quarantine `repository` is not declared under `repos`. |

Examples of field paths in diagnostics:

- `pipelines[0].quality.maxFailureRatio`
- `pipelines[0].quality.requiredPaths[1]`
- `pipelines[0].quality.checks[2].name`
- `pipelines[0].quality.checks[2].builtin`
- `pipelines[0].quality.checks[2].timeout`
- `pipelines[0].quality.quarantine.repository`

## Limits and defaults summary

These constants are exported by `sandman/internal/project`:

| Constant | Value |
| --- | --- |
| `MaxQualityFileCount` / `MaxQualityDatumCount` | `1000000` |
| `MaxQualityRequiredPaths` | `256` |
| `MaxQualityPathLength` | `512` |
| `MaxQualityChecks` | `64` |
| `MaxQualityCheckNameLength` | `64` |
| `MaxQualityCommandArgs` | `128` |
| `MaxQualityCommandBytes` | `16384` |
| `MaxQualityCheckTimeout` | `24h` |
| `MaxQualityExtensions` / `MaxQualityExtensionLength` | `64` / `32` |
| `MaxQuarantineBranchLength` | `255` |
| `QualityDefaultCheckTimeout` | `60s` |
| `QualityDefaultExpectedExitCode` | `0` |
| `QualityDefaultMaxReductionRatio` | `0.5` |
| `QualityDefaultMinRetainedRatio` | `0.8` |
| `QualityDefaultSchemaPattern` | `*` |
| `QualityDefaultQuarantineEnabled` | `true` |
| `QualityDefaultQuarantinePathPrefix` | `.quarantine` |
