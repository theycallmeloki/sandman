# Pipeline quality expectations (`sandman.yaml`)

Status: Stable — current pipeline quality expectations, evaluation, quarantine, and partial-output policy contract.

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
the block lives at [`quality-gates.schema.json`](../quality-gates.schema.json);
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
| `partialOutput` | mapping | omitted (resolves to `retain` when a quality block is present) | See [Partial-output publication policy](#partial-output-publication-policy). |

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

## Partial-output publication policy

When some datums fail but the declared quality contract passes, `partialOutput`
selects what happens to the partial revision. Pipelines with a quality block
are conservative by default so a partial failure never silently advances the
authoritative normal output branch.

| Field | Type | Default | Limits and validation |
| --- | --- | --- | --- |
| `onFailure` | string | `retain` | One of `publish`, `retain`, or `quarantine`; other values fail with `invalid_quality` at `.partialOutput.onFailure`. |
| `publish` | — | — | Explicitly opts into historical partial-output publication on the pipeline's normal output branch. |
| `retain` | — | default | Retains the partial revision as a managed, finished, unpublished commit (`lifecycle: retained`); the production branch head does not move. |
| `quarantine` | — | — | Copies the partial staged output to the resolved quarantine destination (`repository`/`branch`/`pathPrefix`) as a non-notifying quarantine commit; the original managed output commit is abandoned and the production branch does not move. |

`partialOutput` applies only after the quality gate has run and passed; a
failed quality gate always suppresses production publication regardless of
this setting. Pipelines with no `quality` block keep the historical
partial-output publication behavior. Precedence: quality failure > explicit
partial policy > execution failure; whole-job deadline/cancellation takes
deterministic precedence over both.

```yaml
quality:
  maxFailureRatio: 0.05
  partialOutput:
    onFailure: publish   # explicit opt-in; default is retain
```

## Result outcome dimensions and versioning

Every terminal job record and inspected job carries an additive `outcome`
document (`schemaVersion: 1`) with three independent dimensions:

| Dimension | Values | Meaning |
| --- | --- | --- |
| `execution` | `success`, `partial_failure`, `failure`, `cancelled` | What the datum execution achieved. `partial_failure` means failed datums plus at least one successful/recovered/skipped datum. Killed/skipped map to `cancelled`. |
| `dataQuality` | `passed`, `rejected`, `unavailable`, `skipped` | What the declared quality contract concluded. `skipped` means no quality block was declared; `unavailable` covers missing/failed evidence and a quality evaluation interrupted by job timeout/cancellation. |
| `publication` | `published`, `quarantined`, `retained`, `suppressed` | What happened to the managed output commit. |

Optional outcome evidence fields are `partialOutputPolicy`,
`publicationReason`, `outputCommitLifecycle` (`finished`, `abandoned`,
`retained`, `discarded`), and `quarantine` (destination commit/evidence).
The dimensions never overwrite each other: for example a passing partial
quality gate on a failed execution is
`execution=partial_failure, dataQuality=passed, publication=retained` by
default, and a rejected quality gate is
`execution=failure, dataQuality=rejected, publication=quarantined` (or
`suppressed` when quarantine is disabled/fails).

**Migration/versioning:** the field is additive (`omitempty`) on `job.json`,
the reproducibility manifest, and the job wire contract. Legacy records
without `outcome` decode unchanged; readers derive the same three dimensions
from the durable terminal state, quality summary, and output commit without
mutating the legacy record. New terminal writes always persist
`schemaVersion: 1`; unknown future versions remain readable as raw JSON.

## Runtime enforcement

After a job's datums finish, merge its staged output, and before terminal
publication, the daemon evaluates the pipeline version's quality block against
the staged output and writes the structured report to the job's durable
evidence sidecar (`<state>/jobs/<jobID>/quality.json`). A pipeline without a
`quality` block behaves exactly as before. Zero-datum jobs and jobs with
failed datums/partial output are evaluated before settlement/publication too
(see [Zero-datum quality outcomes](#zero-datum-quality-outcomes) and
[Partial failure and execution-vs-quality-vs-publication policy](#partial-failure-and-execution-vs-quality-vs-publication-policy)).

A failed gate never publishes or replaces the pipeline's production output:
the opened managed output commit is abandoned (terminal and unpublished, never
left open), the branch head does not move, and no downstream pipeline is
notified. The job settles in the existing terminal
`failure` state with a quality-specific reason and quality evidence. Bounded
failed check evidence, the effective policy, and the quarantine destination
are included in the quality report. The durable `quality.json` is observed
evidence; an assessment or disposition derived later from it is inferred
from that record; missing, corrupt, or unsupported evidence is
unavailable/`unknown` and fails closed rather than becoming `passed`.

Effective quarantine policy is resolved from the quality block:

| Policy | Behavior on a failed gate |
| --- | --- |
| `quarantine` (default; `enabled` defaults to `true`) | Copy the staged output into a dedicated quarantine commit before settling the job failed. |
| `fail` (`onFailure: fail`) | Reject the output without a quarantine copy. |
| disabled (`enabled: false`) | Disable quarantine handling: reject the output without a quarantine copy. The quality gate still fails the job. |

Resolved destination defaults:

- `repository`: when omitted, `quarantine` is used (created on demand). A
  pipeline named `quarantine` falls back to `<pipeline>-quarantine` so the
  pipeline's own production output repository is never targeted. An explicit
  quarantine repository must be declared under `repos` and must not be the
  pipeline's own output repository.
- `branch`: when omitted, the default branch (`master`) is used. Sandman
  branch refs are single path components, so git-style separators in a
  declared quarantine branch are normalized to `-` (for example
  `quarantine/out` becomes `quarantine-out`); the evidence records the actual
  committed branch.
- `pathPrefix`: when omitted, `.quarantine` is used. Quarantined files land at
  `<pathPrefix>/<relative output path>` in the destination commit.

Quarantine publications set `Notify=false`: they never trigger downstream
pipelines and never touch the pipeline's production output branch. The
quarantine commit id, repository, branch, and path prefix are recorded in the
report (`quarantine`), the job's `quality` summary, and pipeline
`lastQuality`.

### Failure, isolation, and unavailable-evidence behavior

| Condition | Behavior |
| --- | --- |
| Built-in or custom check fails with policy `quarantine` | Quarantine commit is written and finished first; job settles `failure`; report `passed=false`, `quarantined=true`, `quarantine.commit` set; production output and downstream untouched. |
| Built-in or custom check fails with policy `fail` or `enabled: false` | No quarantine write; job settles `failure`; report `passed=false`, `quarantined=false`, effective policy recorded; production output and downstream untouched. |
| Quarantine target write fails (invalid destination, store error, finish failure) | Job fails closed with `quality gate failed: quarantine write failed: ...`; job quality state is `quarantine_failed`; report `quarantined=false` and `quarantine.error` describes the failure; production output and downstream untouched. A partial quarantine commit is never treated as published. |
| Quality report persistence fails (or the persisted quality block cannot be decoded) | Job fails closed (`quality evaluation: ...` or `quality report persistence failed: ...`) with no production publication and no downstream trigger. |
| Quality report sidecar missing or corrupt at inspection/status time | Never treated as passed. Job inspection keeps the durable quality summary and sets `quality.reportAvailable=false` with `quality.reportError`; `qualityReport` is absent. The quality evidence endpoint returns not-found for a missing sidecar and an error for a corrupt one. |
| Historical execution (full replay, failed-only replay, backfill) fails quality | Identical failed-gate isolation: no production/replay/backfill output branch publication, no downstream trigger, and no live pipeline `lastQuality`/state/health mutation. The quarantine branch is isolated per job as `<branch>-<jobID>` so live quarantine state is never overwritten. |
| Historical execution's side-effect policy already disables egress/stats/dedup/downstream | Quality enforcement adds no live side effects; rejected historical output writes no live dedup/stats/egress state. |

### Zero-datum quality outcomes

A job whose resolved inputs enumerate no datums never opens an output commit
(an empty wave must not propagate through the DAG). A pipeline that declares
a `quality` block is still evaluated against that empty dataset before success
settlement: shorthand `minFiles`/`minDatums`, `requiredPaths`, built-in and
custom checks run against the empty staged output and the job's (zero) datum
outcome evidence, and the report is persisted to `quality.json`. A zero-datum
job whose quality gate fails settles `failure` with the distinguishable
quality failure reason, records the quality summary/evidence, and never
publishes an output commit or advances the production branch. A zero-datum
job whose declared quality block accepts the empty result settles `success`
with no output commit and records its passed quality summary.

Pipelines with no `quality` block keep the historical zero-datum behavior
unchanged: terminal `success`, no output commit, and no quality evidence.

Every zero-datum job records its classification in
`<state>/jobs/<jobID>/zero_datum.json` (schemaVersion 1) with the category,
reason, quality result (when declared), and unresolved input sides:

| Outcome category | Meaning | Job/quality behavior |
| --- | --- | --- |
| `legitimate_empty` | All input bindings resolved to commits and enumeration produced no datums (for example an empty glob match or an inner join with no shared keys); no quality block is declared. | Historical zero-datum `success` with no output commit; no quality summary/report. |
| `unresolved_pairing` | A multi-input job has an input side bound with no finished commit at job creation (an explicitly empty binding, never late-bound), so the zero-datum set may reflect an unresolved pairing side rather than empty data. | Without a quality block: historical zero-datum `success` with no output commit. The outcome sidecar names the unresolved side(s). |
| `configured_empty` | The pipeline declares a `quality` block and the declared configuration accepts the empty dataset (for example only `maxFailureRatio`, zero/omitted count minimums, or checks that pass on empty output). | Quality evaluated and persisted (`passed`); job settles `success` with no output commit; quality summary reason records the zero-datum outcome. |
| `violating` | The pipeline's declared quality contract rejects the empty dataset (`minFiles`/`minDatums`/`requiredPaths`/check failure) or evaluation fails closed. | Quality evaluated and persisted (`failed`/`quarantined`/`unavailable`), job settles `failure`, reason includes the quality gate failure and `zero-datum outcome: violating`; no output commit is opened/published and the production branch head does not move. If quarantine is enabled by policy, the empty staged output's quarantine behavior follows the normal failed-gate policy. |

### Partial failure and execution-vs-quality-vs-publication policy

When some datums fail (`failedAny`) and the job is not cancelled, the daemon
merges the successful datums' partial output into the staged output directory
first, then evaluates the declared quality contract against that partial
output and the job's real datum outcomes before any terminal publication. This
makes `maxFailureRatio` (and file/path/check expectations) evaluate the actual
failed-datum proportion even though execution marks the job failed:
`failed datums / total datums`, where total includes the job's datum set.
Cancelled/killed jobs keep all-or-nothing empty output; deadline expiry keeps
its deterministic `killed` precedence over quality, and
timeout settlement never evaluates or publishes partial output.

The combined dimensions behave as follows (the job state remains execution's
terminal state unless a quality gate rejects a would-be successful job; a
failed quality gate never publishes production output):

| Execution | Data quality | Publication | Job state | Branch heads / evidence |
| --- | --- | --- | --- | --- |
| All datums succeed | No quality block | Normal output published | `success` | Production head advances to output revision; no quality report. |
| All datums succeed | Quality passes | Normal output published | `success` | Production head advances; `quality.json` passed; pipeline `lastQuality` recorded. |
| All datums succeed | Quality fails (any policy) | Suppressed or quarantined: the opened managed output commit is abandoned (`lifecycle: abandoned`), no downstream trigger | `failure` (quality reason) | Production head unchanged; quarantine commit written only per quarantine policy; report/job quality evidence persisted; pipeline `lastQuality` recorded. |
| Datum failure(s), ratio within `maxFailureRatio` and other checks pass | Quality passes | Default `partialOutput: retain`: partial revision kept as a managed finished commit outside the branch. Explicit `publish`: partial output published. Explicit `quarantine`: copied to quarantine, production suppressed. | `failure` (datum failure reason) | Default/`quarantine`: production head unchanged; `quality.json` passed with observed failed ratio; downstream not triggered. `publish`: production head advances to the partial revision and downstream observes the failed job. Pipeline `lastQuality` recorded. |
| Datum failure(s), ratio exceeds `maxFailureRatio` or any check fails | Quality fails | Suppressed: partial output is not published; quarantine policy copies the partial staged output when enabled; managed output commit is abandoned | `failure` (quality + execution reason) | Production head unchanged; quarantine branch head moves to the quarantine commit per policy; `quality.json` failed with real failed ratio; downstream not triggered; pipeline `lastQuality` recorded. |
| Datum failure(s) | No quality block | Historical partial-output preservation: partial output published when staged output exists, else empty finish | `failure` | Production head advances to partial/empty revision; no quality report. |
| Datum failure(s), quality declared | Evaluation error / report persistence failure | Fail closed: partial output not published; managed output commit abandoned | `failure` (quality evaluation reason) | Production head unchanged; quality summary `unavailable`; report unavailable as recorded; `outcome.dataQuality=unavailable`. |
| Cancelled/killed datums, deadline timeout | Timeout/cancellation takes deterministic precedence over quality | Killed all-or-nothing empty output, no downstream wave; quarantine is not written for an interrupted evaluation | `killed` | Production head gets empty terminal revision per killed/timeout rules; no partial output; timeout evidence recorded. |
| Upstream propagated failure | Not evaluated | Empty output revision for DAG continuity | `failure` | Separate propagated-failure path; no quality evaluation. |

Partial-output publication **policy** (whether a quality-gated partial failure
may advance the normal branch) is layered on this evaluation: the gate always
runs first, a failed gate suppresses production publication regardless of
partial-output settings, and quality-gated partial failures default to
`retain` rather than silently advancing the normal branch.

### Managed output commit disposition

Every job that opens an output revision records it as a managed commit
(`managedJobId`, `managedPipeline`). A quality rejection or other terminal
non-publication path transitions that revision to an explicit terminal
lifecycle instead of leaving an open commit on the production branch:

- `abandoned` — the revision was rejected/suppressed/quarantined. It is marked
  `finished: true`, no branch head advances, writes/finish/rebase are refused,
  and the record plus blobs remain as non-destructive evidence.
- `retained` — partial output preserved by policy without advancing a branch.
  Staged output is uploaded into the managed commit before `finished: true`;
  the branch head does not move.
- `discarded` — non-destructive cleanup acknowledgement applied to an
  `abandoned` commit: the lifecycle changes to `discarded` while the record,
  operations, and blobs remain intact for evidence. No payload is deleted.
- Ordinary finished/open commits omit `lifecycle` and keep the legacy
  `finished`/`started` model. Abandoned/retained/discarded managed commits are
  excluded from orphan-failure classification and remain protected under
  retention safety rules.

Startup recovery (`markStaleJobsFailed`) reconciles the crash window between a
durable terminal rejection and commit disposal: terminal jobs whose durable
outcome says `suppressed`, `quarantined`, or `retained` with a still-open
managed commit are abandoned (or uploaded+retained) idempotently. Published
and user commits are never touched.

### Diagnostic surfaces

- **Job JSON** (`GET /api/v1/jobs/{id}`, job listings): terminal state remains
  `failure`; `reason` distinguishes plain rejection, quarantine
  (`output quarantined at <repo>@<branch>:<prefix> (commit <id>)`), and
  quarantine write failure. `quality` carries `state` (`passed`, `failed`,
  `quarantined`, `quarantine_failed`, `unavailable`), `passed`, `quarantined`,
  `policy`, `reason`, `failedChecks`, `quarantine` evidence, and sidecar
  availability. `outcome` separates `execution`, `dataQuality`, and
  `publication`; managed output commits expose `lifecycle`,
  `lifecycleReason`, and `managedJobId` on commit inspection. Job inspection
  also attaches the full `qualityReport` when the sidecar is readable; the
  same report is available at `GET /api/v1/jobs/{id}/quality`.
- **Pipeline JSON** (`GET /api/v1/pipelines`, pipeline inspection): live
  quality outcomes are reflected in `lastQuality` without changing the
  pipeline's scheduling state.
- **Project status** (`sandman status <project>`): pipeline health includes the
  last quality outcome; recent failures carry the job's `quality` summary in
  JSON and human output.
- **Doctor / health** (`GET /api/v1/health`, `sandman doctor`,
  `sandman check`): `pipelines.qualityFailed`, `pipelines.quarantined`, and
  sorted `pipelines.qualityFailing` counts/names are reported, and a
  `quality_failures` warning issue is raised (doctor status degrades).
- **Exit codes**: `sandman pipeline run --wait` already exits non-zero for any
  non-success terminal job, so a quality failure exits 1 with the quality
  reason and JSON job evidence; `sandman promote apply --policy require`
  refuses failed/unavailable quality outcomes (promotion validation).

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
| `QualityDefaultPartialOutput` | `retain` |
