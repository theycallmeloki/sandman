# ADR 0002: Immutable execution plan and mode defaults

- Status: Accepted
- Date: 2026-12-17
- Beads: `sandman-9j9.2.1`, `sandman-9j9.2.2`, `sandman-9j9.2.3`,
  `sandman-9j9.2.6`, `sandman-9j9.2.7` (M6 execution identity)
- Related: [`0001-input-binding-late-binding-replay.md`](0001-input-binding-late-binding-replay.md)
  (input bindings, replay identity, manifest preservation)

## Context

Execution requests, side-effect policies, cache isolation, image digests,
resource configuration, and mode-specific defaults were spread across job
creation paths (`newJobRec` and each mode's caller). A job record captured
what was known at creation, but there was no single, validated, versioned,
immutable description of the work an execution was created to perform.
Without that document two executions can be compared only by reconstructing
intent from mutable or mode-specific fields, replay can drift from its
original intent, and secret material can leak into new projections by
accident.

ADR 0001 fixed the input-binding contract: bindings are created once at
durable request creation, empty sides stay explicitly empty, retarget
identity is the watched branch, replay is exact reproduction, and the
manifest is preserved unchanged. This ADR adds the missing first-class
document for **intended work** and fixes its relation to the manifest, which
remains the record of **observed execution**.

## Decision

### 1. Plan is intent; manifest is evidence

Sandman has two distinct immutable documents:

| Document | When fixed | Answers | Never contains |
| --- | --- | --- | --- |
| **Execution plan** (`internal/execution.Plan`, schema version 1) | Before dispatch, at execution-request creation | What execution was requested: mode, pipeline version/spec commit, image identity, complete inputs/bindings, cache policy, output branch, side-effect policy, resources, and redacted transform intent | Timestamps, worker identity, observed image digest resolution, output commit, datum outcomes, attempts, observations |
| **Reproducibility manifest** (`client.ReproducibilityManifest`, schema version 1) | Once, on first terminal save | What actually ran and what it produced: inputs, worker/runtime, transform evidence, image digest evidence, output commit, datum results, attempts, timestamps, replay lineage | Intended-but-not-executed policy that was not carried into the job; rewritten history |

The plan is not derived from the manifest, and the manifest is never
rewritten to match a plan. A plan is immutable for the life of its
execution request: dispatch, queue wait, restart, retry, and replay consume
the frozen plan; none of them mutates it or re-derives it from current
pipeline/branch state. Replay builds a **new** plan for the **new** job from
the original job's recorded identity, preserving the original job's plan and
manifest unchanged. The manifest remains the evidence document whose
schema/immutability rules ADR 0001 section 5 fixes.

`imageDigest` is explicit in both documents. On a live plan it is normally
`null` (unknown before execution); execution observes and records the
resolved digest on the job/manifest. Replay and failed-only plans require a
pinned, valid digest because replay intent is exact reproduction and never
falls back to the latest digest.

### 2. Schema version 1

Package `sandman/internal/execution` defines the plan type
(`plan.go`) and builders (`plan_build.go`). `PlanSchemaVersion = 1` is the
only schema version written or accepted for new plans. The JSON document
shape is locked by golden files under `internal/execution/testdata/`.

| Field | Type | Required | Meaning |
| --- | --- | --- | --- |
| `schemaVersion` | integer | yes | Always `1` for this contract; unsupported versions are rejected explicitly. |
| `mode` | string | yes | One of `normal`, `manual`, `transaction`, `replay`, `failed-only`, `backfill`, `service`, `spout`. |
| `pipeline` | string | yes | Pipeline name. |
| `pipelineVersion` | integer | yes | Positive pipeline version the execution is bound to. |
| `specCommit` | string | yes | Specification commit anchoring this version. |
| `image` | string | no | Declared or pinned image reference from the transform; empty means backend default. |
| `imageDigest` | string or `null` | always emitted | Immutable OCI digest (`<algorithm>:<32..128 hex>`); `null` is explicit unknown. Required for `replay` and `failed-only`. |
| `input` | object or omitted | mode-dependent | Complete input declaration (`client.Input`), including nested cross/join/group/union/cron/git/size-trigger declarations. Required for input-processing modes; must be absent for `spout`; optional for `service`. |
| `bindings` | array | always emitted | One `execution.Binding` per input leaf in declaration order: `path`, `key`, `name`, watched `repo`/`branch`, immutable `commit` (empty = explicitly empty side). Always `[]` (never `null`) when there are no bindings. |
| `replayOf` | string | replay modes only | Original terminal job id; forbidden for other modes. |
| `replayOnlyDatums` | array | `failed-only` only | Non-empty sorted, duplicate-free failed datum selection; forbidden for other modes including `replay`. |
| `backfillId` | string | `backfill` only | Durable backfill record id; forbidden for other modes. |
| `cachePolicy` | object | yes | `{mode, namespace?, reason?}`. `mode` is `live`, `isolated-historical`, or `none`; `namespace` is the isolated namespace for historical modes. |
| `outputBranch` | string | yes | Branch the execution writes to. Live modes use the pipeline output branch (default `master`); replay modes use the linked `replay-<original-job-id>` branch; backfill uses its isolated destination branch. |
| `sideEffects` | object | yes | Booleans `egress`, `downstream`, `liveDedup`, `stats`, `health` (see mode defaults). |
| `resources` | object | always emitted | `parallelism`, `chunkSpec`, `maxQueueSize`, `autoscaling`, `placement`, `requests`, `limits`; empty object when the pipeline declares none. |
| `transform` | object | yes | Redacted transform intent (see section 5): `hash`, `image`, `cmd`, `workdir`, `user`, `acceptReturnCode`, `datumTries`, `datumTimeout`, `jobTimeout`, `envNames`, `secretNames`, `secretEnvNames`. |

### 3. Modes and defaults

Builders apply these schema-version-1 defaults; validation rejects plans
whose mode/policy combination contradicts them.

| Mode | Input/bindings | Output branch | Cache policy | Egress | Downstream | Live dedup | Stats | Health | Lineage/image |
| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |
| `normal` | complete input + bindings | pipeline output / `master` | `live` | on | on | on | on | on | — |
| `manual` | complete input + bindings | pipeline output / `master` | `live` | on | **off** | on | on | on | — |
| `transaction` | complete input + bindings | pipeline output / `master` | `live` | on | on | on | on | on | — |
| `replay` | complete input + bindings | `replay-<replayOf>` | `isolated-historical`, namespace `replay-<replayOf>` | **off** | **off** | **off** | **off** | **off** | requires `replayOf` and pinned valid `imageDigest` |
| `failed-only` | complete input + bindings | `replay-<replayOf>` | `isolated-historical`, namespace `replay-<replayOf>` | **off** | **off** | **off** | **off** | **off** | requires `replayOf`, non-empty sorted `replayOnlyDatums`, pinned valid `imageDigest` |
| `backfill` | complete input + non-empty-commit bindings | required isolated destination (`BuildInput.OutputBranch`), distinct from normal output branch | `isolated-historical`, namespace `backfill-<backfillId>` | **off** | **off** | **off** | **off** | **off** | requires `backfillId`; digest optional (null = unknown) |
| `service` | input optional; complete explicitly-empty bindings when builder derives default | pipeline output / `master` | `none` | **off** | **off** | on | **off** | on | — |
| `spout` | must have no input; empty `bindings` | pipeline output / `master` | `none` | **off** | on | on | **off** | on | — |

Why these defaults:

- `manual` suppresses downstream propagation because manual outputs are not
  processing waves; everything else on the live path remains permitted.
- `service` and `spout` do not process datum batches, write statistics
  branches, or run egress, so those controls are off; they still write to
  their live pipeline context (`liveDedup` remains on for a valid live
  policy) and failures still affect live pipeline health (`health=on`).
  Spout commits do trigger downstream pipelines, so `downstream=on`.
- Historical modes (`replay`, `failed-only`, `backfill`) disable every
  Sandman-managed live side effect and use an isolated cache namespace,
  matching ADR 0001 section 4 and the historical side-effect policy contract
  in `docs/guides/reproduce-replay.md`. `SideEffects.HistoricalShape()` requires
  all five controls false.
- `ClientSideEffectPolicy()` converts a plan's mode-aware controls to the
  persisted `client.SideEffectPolicy` shape (historical plans isolate the
  output branch and dedup namespace), so existing dispatch/settlement policy
  checks consume the same data.

### 4. Validation, strict parsing, and ordering

`Plan.Validate()` is the single validation contract. `json.Marshal` on a
plan invokes `MarshalJSON`, which validates first; invalid plans cannot be
serialized. `ParsePlan` is strict: it rejects unknown fields, trailing JSON
data, missing required fields, and unsupported schema versions, and it never
defaults or repairs fields after parsing (builders apply defaults before
serialization).

Validation rules:

1. `schemaVersion` must equal `1`; `mode` must be one of the eight modes;
   `pipeline`, `specCommit`, `outputBranch` must be non-empty;
   `pipelineVersion` must be positive.
2. `imageDigest`, when non-null, must be a valid OCI content digest.
   `replay` and `failed-only` require a non-null digest.
3. `bindings` must be a non-null array. Input-processing modes require a
   complete input declaration and bindings satisfying the shared
   `ValidateBindings` contract: one entry per recursive leaf, no missing or
   duplicate paths, watched repo/branch identity preserved. Bindings must be
   in input declaration order. `backfill` additionally requires a non-empty
   commit on every binding. `spout` requires no input and no bindings;
   `service` accepts no input with no bindings or a complete input/binding
   set.
4. Lineage is mode-exact: `replay`/`failed-only` require `replayOf`, forbid
   `backfillId`, derive the output branch as `replay-<replayOf>`, and
   `failed-only` alone requires a non-empty sorted duplicate-free
   `replayOnlyDatums` selection. `backfill` requires `backfillId` and the
   isolated destination branch (the builder rejects a destination equal to
   the pipeline's normal output branch). Other modes forbid these fields.
5. Historical modes require every side effect disabled and
   `cachePolicy.mode = "isolated-historical"` with the exact expected
   namespace. Live modes require `liveDedup = true`, the exact per-mode
   side-effect defaults from section 3, `cachePolicy.mode = "live"` for
   `normal`/`manual`/`transaction`, `cachePolicy.mode = "none"` for
   `service`/`spout`, and no cache namespace.
6. Resources must not be negative, non-finite, or contradictory (both a
   parallelism constant and coefficient); memory/disk sizes must not contain
   whitespace. Transform hash is required; numeric transform settings are
   non-negative; redacted name arrays must be sorted and duplicate-free.
7. Errors name fields and safe identities only. They never echo document
   contents or secret material; validation does not include transform
   values because they are not part of the plan.

Ordering and determinism:

- No package-level mutable state; every helper is a pure function on its
  arguments.
- Input declarations preserve pipeline slice order; bindings preserve input
  leaf declaration order; redacted env/secret name arrays are sorted and
  de-duplicated; `replayOnlyDatums` is sorted by the builder (duplicates
  are rejected by validation).
- `IdentityHash()` is the lower-case hex SHA-256 of the canonical compact
  JSON document (including `schemaVersion`). The plan struct contains no
  maps, so `encoding/json` emits a deterministic field order; equal plans
  built through different paths have equal hashes and any field change
  changes the hash.
- `Clone()` deep-copies `imageDigest`, `input`, `bindings`, `resources`, and
  transform slices; builders deep-copy caller state so later mutation cannot
  alter a frozen plan.

### 5. Secret redaction

A plan never carries environment variable values, secret material,
secret-reference keys/mount paths, pod customization payloads, or stdin
data. `PlanTransform` mirrors the manifest's redaction contract: env map
keys are recorded as sorted `envNames`, secret bindings as sorted
`secretNames` and `secretEnvNames`, and the full transform (including its
values) contributes only to the SHA-256 `transform.hash` identity component.
The plan's human `Summary()` and JSON serialization both derive from the
same redacted plan fields, and neither contains secret values. Errors from
`ParsePlan`, `Validate`, and builders carry field/mode/identity context only.

### 6. Builders

`internal/execution/plan_build.go` exports one builder per mode plus the
dispatcher:

```go
BuildNormalPlan(in BuildInput) (Plan, error)
BuildManualPlan(in BuildInput) (Plan, error)
BuildTransactionPlan(in BuildInput) (Plan, error)
BuildReplayPlan(in BuildInput) (Plan, error)
BuildFailedOnlyPlan(in BuildInput) (Plan, error)
BuildBackfillPlan(in BuildInput) (Plan, error)
BuildServicePlan(in BuildInput) (Plan, error)
BuildSpoutPlan(in BuildInput) (Plan, error)
BuildPlan(mode PlanMode, in BuildInput) (Plan, error)
```

`BuildInput` takes the existing in-memory pipeline declaration and version
metadata already available at job creation (`client.Pipeline`,
`PipelineVersion`, `SpecCommit`, `ImageDigest`, `Bindings`, plus mode
lineage fields). Builders perform no I/O, change no flow, and return a
validated frozen plan. `Plan.ExecutionRequest()` projects the plan's
input/bindings onto the existing `execution.Request` shape (deep-copied), and
`Plan.ClientSideEffectPolicy()` projects the side-effect controls onto the
existing persisted policy shape; existing `internal/execution` APIs are
unchanged. Wiring execution creation through these builders is the follow-up
tranche (`sandman-9j9.2.4`/`.2.5`); until then existing flows keep their
current behavior and remain compatible.

### 7. Versioning and compatibility

- **Schema:** version 1 is the only written schema for new plans. A document
  with `schemaVersion > 1` is rejected explicitly (no best-effort decode).
  Any new field or semantics requires a new schema version; additive fields
  within version 1 are not permitted because readers reject unknown fields.
  Optional fields may be omitted only where the contract marks them optional,
  and builders always emit the canonical shape.
- **Modes:** new modes require a schema-version change because `mode` is a
  closed enum and validation rejects unknown values.
- **Input bindings:** plan bindings reuse binding schema version 1 and the
  ADR 0001 rules unchanged (bind once at request creation, explicit empty
  sides, watched identity, no late binding). A plan with a future binding
  version is not representable in plan schema 1.
- **Legacy job records:** existing records without a plan continue to load
  and execute through their existing fields/request compatibility path;
  this ADR adds the plan document and builders without rewriting historical
  records. New plans never silently reconstruct missing fields from legacy
  records.
- **Manifest:** manifest schema 1 is unaffected. Plan identity is recorded
  alongside evidence rather than replacing any manifest field.

## Rejected alternatives

- **Use the manifest as the execution plan.** Rejected: the manifest is
  terminal evidence, fixed after execution; a plan is required before
  dispatch, contains intended side-effect/resource policy, and must never be
  rewritten when evidence arrives.
- **Keep intent scattered across mode-specific job fields.** Rejected: each
  new creation path re-implements defaults, replay/backfill isolation, and
  cache policy; drift and secret leakage become path-specific.
- **Tolerate unknown plan fields or schema versions.** Rejected: silently
  ignoring newer intent fields executes a different plan than the one
  written. Readers must reject explicitly.
- **Include the raw transform or environment map in the plan.** Rejected:
  plans are persisted and may be displayed; env values and secret bindings
  belong in the execution environment, not in the intent document. Names
  plus a transform hash preserve identity without leaking material.
- **Hash a map/struct with nondeterministic ordering or derive identity from
  formatting.** Rejected: identity must be stable across builds and
  formatting; canonical JSON with sorted names/ordered bindings is hashed.
- **Let replay/backfill fall back to current definitions or latest digests.**
  Rejected by ADR 0001; plan validation makes the pinned digest, mode, and
  isolated branch explicit and mandatory.

## Consequences and enforcement

- `internal/execution/plan.go` owns types, validation, strict parsing,
  canonical serialization, identity hash, deep clone, request projection,
  and side-effect policy conversion.
- `internal/execution/plan_build.go` owns all eight mode builders and their
  defaults.
- Contract and golden tests pin the shapes and errors:
  - `TestPlanGoldenShapes` + `internal/execution/testdata/plan-*.json` lock
    the exact JSON shape/defaults for all eight modes;
  - `TestPlanModeDefaults` asserts per-mode cache/side-effect/output
    defaults;
  - `TestPlanSecretRedaction` and `TestPlanSummaryDerivesFromPlan` lock
    secret redaction and the shared-data human view;
  - `TestPlanRoundTripIdentityAndDeterminism`,
    `TestPlanBuildersFreezeCallerStateAndCloneIsDeep`,
    `TestPlanRejectsUnknownFieldsTrailingDataAndBadSchema`,
    `TestPlanValidationRules`, `TestPlanBuilderErrorsAndNoSecretLeak`, and
    `TestPlanFailedOnlySortsSelection` (`plan_test.go`,
    `plan_contract_test.go`) cover validation errors, unknown fields,
    round-trip determinism, ordering, immutability, and error redaction.
- Wiring (`sandman-9j9.2.4`/`.2.5`): every job-creation path (trigger, manual
  run, transaction head job, replay/failed-only, backfill, service, spout,
  and startup/head scheduling) constructs its plan via `BuildPlan`/mode
  builder and persists it as `executionPlan` with its deterministic
  `executionPlanHash`; job loading validates a present plan/hash; dispatch
  and settlement consume the plan's request/bindings, output branch, cache
  policy, and side-effect policy rather than re-deriving defaults; and
  manifests/explain/replay record the plan identity plus a deterministic
  plan-versus-manifest comparison with structured
  `client.ExecutionPlanMismatchError` failures for transform, image, input,
  policy, or lineage contradictions. Legacy planless records remain readable
  and executable through the compatibility path.

See also [`0001-input-binding-late-binding-replay.md`](0001-input-binding-late-binding-replay.md),
`docs/guides/reproduce-replay.md`, and `docs/guides/backfill.md`.
