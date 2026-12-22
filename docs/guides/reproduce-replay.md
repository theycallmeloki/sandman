# Reproduce and replay

Status: Stable — current reproducibility manifest, reproduce/export, replay, and job comparison contract.

Sandman records an immutable, redacted reproducibility manifest for every
terminal job (schema version 1, `client.ManifestSchemaVersion`). Reproduce
exports that record; replay re-runs a job from it. Reproduce is inspection
only — it never executes a job and never mutates the job record or manifest.
The normative model for input bindings, retarget identity, replay versus
current-pipeline rerun, and manifest preservation is
[`docs/adr/0001-input-binding-late-binding-replay.md`](../adr/0001-input-binding-late-binding-replay.md).

## Execution plan versus manifest

An execution **plan** is the immutable, validated schema-version-1 document
fixed before dispatch that describes intended work: mode (`normal`,
`manual`, `transaction`, `replay`, `failed-only`, `backfill`, `service`,
`spout`), pipeline version/spec commit, image identity, complete
inputs/bindings, cache policy, output branch, side-effect policy, resources,
and redacted transform intent. A **manifest** is the immutable evidence
document fixed on the first terminal save that records what actually ran and
produced. The plan never contains observed results, timestamps, worker
identity, or outcomes, and the manifest is never rewritten to match a plan.
Replay builds a new plan for the new job from the original job's recorded
identity while preserving the original plan/manifest unchanged. Plan
redaction matches the manifest rules (env/secret names only, no values), and
plan validation rejects unknown fields, unsupported schema versions, and
secret-leaking or mode-inconsistent intent. See
[`docs/adr/0002-immutable-execution-plan.md`](../adr/0002-immutable-execution-plan.md)
for the full schema, mode defaults, validation rules, and compatibility
contract; the package lives in `internal/execution/plan*.go`.

Every execution-creation mode (normal trigger, manual run, transaction head,
replay, failed-only replay, backfill, service, and spout) builds and persists
its schema-version-1 plan on the job record as `executionPlan` together with
the deterministic content identity `executionPlanHash`. Loading a job record
validates a present plan and rejects an invalid plan or a mismatched hash;
legacy job records without either field remain readable and execute through
their existing persisted request compatibility path. Dispatch uses the plan's
frozen execution request/bindings, output branch, cache policy, and
side-effect policy; a plan that disagrees with the dispatched pipeline or
job lineage is a structured mismatch error rather than a fallback to current
pipeline state.

### Plan identity and manifest comparison

The reproducibility manifest records `executionPlanHash` and a deterministic
`planComparison` when the job has a plan:

| Field | Description |
| --- | --- |
| `executionPlanHash` | Deterministic identity hash of the job's immutable execution plan (`plan.IdentityHash()`); omitted on legacy manifests without a plan. |
| `planComparison.planHash` | The plan hash compared. |
| `planComparison.mode` | Plan mode being compared. |
| `planComparison.matches` | `true` only when every compared field agrees. |
| `planComparison.mismatches[]` | Sorted `{field, plan, manifest}` entries for each disagreement (redacted/display-safe values only). |

The comparison covers pipeline/version/spec identity, transform intent and
redacted transform fields, image reference and digest, complete input
bindings and frozen commits, replay lineage, and side-effect policy
(including each policy control). A live plan's explicit `imageDigest: null`
means unknown before execution, so an observed manifest digest is accepted;
a pinned replay/failed-only (or frozen backfill) digest must match the
manifest exactly. Verification surfaces mismatches as
`client.ExecutionPlanMismatchError` (`field`, `plan`, `manifest`, and all
`mismatches`), and `explain job` exposes `executionPlan`,
`executionPlanHash`, and `planComparison`. `job replay` includes the new
job's `executionPlan`/`executionPlanHash`, the original job's
`planComparison`, and refuses to replay an original whose plan contradicts
its recorded manifest evidence. Legacy records without a plan omit these
fields and remain replayable from their recorded identity.

## Reproduce (export)

```sh
sandman job reproduce <job-id>                 # write JSON to stdout
sandman job reproduce <job-id> --export -      # write JSON to stdout
sandman job reproduce <job-id> --export manifest.json
```

`--export <path>` writes the document atomically: a temp file in the same
directory is written, synced, and renamed over the destination, so a failed
export never leaves a partial file. The manifest is self-contained and can
be inspected independently.

Reproduce has no separate `--json` flag because its stdout contract is
already the versioned JSON manifest document (`schemaVersion: 1`), so it is
the documented deliberate exception to the `--json` convention. Failures on
stderr always use the shared JSON error envelope. See
[json-contracts.md](../reference/json-contracts.md).

The endpoint is `GET /api/v1/jobs/{id}/reproduce` (an output commit id also
resolves to its producing job). The client method is `GetJobReproduce`.

### Export schema version 1

Top-level document (`client.ReproduceManifest`):

| Field | Description |
| --- | --- |
| `schemaVersion` | Export schema version; currently `1` (`client.ReproduceSchemaVersion`). |
| `exportedAt` | RFC 3339 UTC timestamp of the export operation. |
| `manifest` | The job's immutable reproducibility manifest (below). |
| `missingFields` | Sorted list of required schema-v1 fields the source job could not populate. Empty array when complete. |

`manifest` is `client.ReproducibilityManifest`:

- identity/state: `schemaVersion` (manifest schema 1), `id` (content digest),
  `jobId`, `pipeline`, `pipelineVersion`, `pipelineVersionRef`, `state`,
  `reason`, `inputBindingVersion`
- input bindings: `inputs[]` (`path`, `key`, `name`, `repo`, `branch`,
  `commit`) and `inputCommits[]`
- execution evidence: `image`, `imageDigest` (explicit `null` when unknown),
  `transform` (hash, image, cmd, workdir, user, resource-relevant fields,
  and **names only** for environment variables and secret bindings),
  `worker` (identity, kind, labels), `runtime` (daemon/go/os/arch)
- results/lineage: `outputCommit`, `datums` (counts), `datumResults[]`
  (immutable per-datum output evidence, below), `attempts[]`
  (number, job id, timestamps, state, reason, retried datums),
  `timestamps`, `createdAt`
- replay lineage (present only on replay jobs): `replayOf`, `replayMode`,
  `replayBranch`
- policy/identity evidence: `sideEffects` (the effective side-effect policy
  this execution ran under) and `executionIdentity` (pipeline version/spec
  commit, transform hash, image digest, execution config hash)
- execution plan evidence: `executionPlanHash` and `planComparison`
  (intended plan versus recorded manifest comparison; omitted for legacy
  planless records)

### Per-datum output evidence (`datumResults`)

Every terminal job record (`datumResults` on `job.json`) and its
manifest/reproduce export (`datumResults[]`, sorted by datum id) carries
the immutable mapping from each settled datum to its outputs:

| Field | Description |
| --- | --- |
| `datumId` | Datum identity within the job's input set. |
| `outcome` | `success`, `recovered`, `failed`, or `skipped` (carried). |
| `inputHash` | Content hash of the datum's inputs. |
| `inputFiles[]` | Input refs `{path, hash, size}` (`hash` is the stored blob digest). |
| `outputFiles[]` | Output refs `{path, hash, size}`; `hash` is the content-addressed store blob reference for that output path, `size` is its byte length. Empty array when the datum produced no files. |
| `outputCommit` | Output commit of the job that owns/published this result. |
| `carriedFromJob`, `carriedFromOutputCommit` | Present when a failed-only replay carried the result from the original job; identifies the original job and its immutable output commit. |
| `executionIdentity` | Recorded `pipelineVersion`, `specCommit`, `transformHash`, `imageDigest`, `execConfigHash` that produced the result. |
| `tries`, `started`, `finished`, `processTime`, `reason` | Retry/timing/failure evidence. |

Arrays are always arrays (never `null`); legacy job records and manifests
without `datumResults` remain readable and decode with no entries. The
mapping is owned by the job that recorded it: later pipeline versions may
overwrite the live dedup table, but they never change an older job's
`datumResults` or manifest. Restart/reload preserves the mapping from the
durable job record. The same shape is exposed by `explain job --json`
(`datumResults`) and `job compare --json` (each side's `datumResults`, plus
per-datum compared fields).

The manifest is assigned once on the first terminal save and is immutable
thereafter: re-saves, retries, restart recovery, reproduce exports, and
replays preserve it, and new lineage is recorded on the new job's manifest
instead. It records `inputBindingVersion` and each binding's watched
repository/branch plus immutable commit (empty for an explicitly empty
side, which is never late-bound); see the ADR.

### Redaction

Manifests and exports never contain environment variable values or secret
material. Transform environment variables are recorded by name only
(`envNames`) and secret bindings by secret name and env-var name only
(`secretNames`, `secretEnvNames`). Runtime metadata is names/versions only;
worker identity is a name/label, never an address or host path.

### Explicit missing fields

The exporter never invents values. Schema-v1 required fields that are absent
are listed in `missingFields`:

`jobId`, `pipeline`, `pipelineVersion`, `state`, `inputs`,
`inputs[i].repo`, `inputs[i].branch`, `inputs[i].commit`, `image`,
`imageDigest`, `worker.identity`, `transform.hash`, `attempts`,
`outputCommit`, `timestamps.finished`.

An explicitly empty input side (no finished head at job creation) is
reported as a missing commit binding rather than silently treated as
reproducible.

## Replay

```sh
sandman job replay <job-id>
sandman job replay <job-id> --failed-only
sandman job replay <job-id> --json
```

`--json` emits the stable `ReplayResult` document plus `schemaVersion: 1`.
A replay that creates a job with state `failure` or `killed`, or reports
unreplayable items, still prints the result on stdout, emits the shared JSON
error envelope (`operation_failed`) on stderr in JSON mode, and exits `1`.
See [json-contracts.md](../reference/json-contracts.md).

Endpoints: `POST /api/v1/jobs/{id}/replay` with `{"failedOnly": bool}`.
Client methods: `ReplayJob(id, failedOnly)`.

A replay always creates a **new job** linked to the original via `replayOf`
(the original job record and its manifest are never mutated). Execution
uses (see the ADR):

- the original job's recorded immutable per-leaf input bindings — watched
  repo/branch and commit, never the commit's origin branch and never current
  branch heads,
- the recorded pipeline version (the archived immutable version record; if
  it is not archived, the current record is accepted only when its version
  is still the exact recorded version — otherwise replay fails explicitly
  rather than falling back to the current pipeline head),
- the recorded immutable image digest, pinned as `repository@digest`. A job
  with a null/missing digest cannot be replayed; replay never falls back to
  the latest digest for an image tag.

### Output naming

A replay publishes to a linked branch of the pipeline's output repository:
`replay-<original-job-id>`. The normal output branch and its commits are
never moved or overwritten. Replay jobs are manual (`manual: true`), and
carry the historical side-effect policy below, so their outputs do not
propagate downstream. The replay branch is recorded in the new job and
manifest (`replayBranch`) and returned in the replay result.

### Replay cache correctness and identity equivalence

Full replay never consults live pipeline dedup state to decide whether to
skip a datum. A full replay executes every selected datum under the
recorded pipeline version/transform/config and pinned image; an intervening
pipeline version (v2/v3) whose live dedup entry has the same input content
hash can never cause a v1 replay to skip and publish v2 output.

 Historical cache entries live in an isolated namespace under
 `<state>/replay-dedup/<pipeline>/<namespace>.json`; live and historical
 dedup lookups/writes cannot influence each other, and the isolated namespace
 survives restart. The `replay-dedup` root is a rebuildable historical cache
 (excluded from backups and rebuilt lazily on replay; see
 [state-ownership.md](../operations/state-ownership.md)). Equivalence for any reusable/carried historical result is
version-aware and includes all of:

- pipeline version and specification commit (`pipelineVersion`,
  `specCommit`),
- transform identity (transform hash),
- immutable image digest (`imageDigest`),
- relevant execution configuration (`execConfigHash`: transform identity
  plus parallelism/chunking/queue/placement execution shape).

Changing any component is a cache miss and never reuses a prior datum
result. An incomplete identity (for example an unresolved image digest), a
torn/missing cache file, or a cache entry whose output blob is no longer in
the content store is also a miss: the datum is reprocessed rather than
serving stale or missing bytes. (Live pipeline dedup keeps its existing content-based skip
semantics; the strict identity equivalence governs historical/replay cache
and carried-result validity.)

### Lineage and attempts

The original manifest's attempts are preserved unchanged. The new job's
manifest `attempts` lists the original attempt(s), any earlier replay
attempts, and then the new replay attempt, each with its job id and terminal
state. Replaying a failed/killed replay creates a new attempt linked to the
same original job.

### Idempotency and deduplication

Replay creation is serialized and durable-state checked:

- if an identical replay (same original job, mode, and failed-datum set) is
  already `queued`, `running`, or `success`, the existing job is returned
  with `deduplicated: true` and no new work is launched;
- a `failure` or `killed` replay is not reused — an explicit retry creates a
  new linked attempt;
- the rule survives daemon restart because it scans durable job records.

### Failure preflight

Before creating a job, replay checks:

- a recorded, valid image digest exists;
- the pinned image is available locally when the runner can check (a missing
  image is a clear error; no registry pull is attempted by preflight);
- if the original execution ran on a remote worker, that recorded worker is
  still live; placement/GPU requirements have a satisfiable live worker.

These produce clear synchronous errors instead of a silently different image
or an indefinitely queued job.

### `--failed-only`

In failed-only mode, only datums recorded `failed` in the original execution
are relaunched (with the recorded bindings, transform, and pinned image).
Datums recorded `success`, `recovered`, or `skipped` are carried from the
original job's durable immutable per-datum outputs (`datumResults` on the job
record), never from the live pipeline dedup table. A newer pipeline version
that succeeds on the same inputs — overwriting the live dedup table — cannot
replace or mix into the original job's carried results. Each carried result
is validated against the recorded execution identity (pipeline version/spec,
transform hash, image digest, execution config); a missing result or a
wrong-version result is rejected before any replay job is created. The
replay job records the carried result with `carriedFromJob` and
`carriedFromOutputCommit` pointing at the original job and its immutable
output commit, while `outputCommit` names the replay's own published commit.
The result reports:

- `replayed`: failed datums selected for relaunch,
- `skipped`: successful/recovered/skipped datums left alone,
- `unreplayable`: datums whose recorded outcome is unavailable, plus
  job-level failures with no failed datum to reconstruct, plus failed datums
  whose recorded input bindings cannot be loaded, plus carried results
  missing/contradicting the recorded execution identity. Reasons are listed
  in `unreplayableReasons`.

### Provenance output

The `ReplayResult` (and `--json` with `schemaVersion: 1`) exposes the
recorded version and identity evidence; human output prints the same
evidence:

- `pipelineVersion`, `specCommit`: the recorded/selected pipeline version,
- `cachePolicy` / `cacheReason`: historical isolated cache policy and reason,
- `executed` / `carried`: executed vs carried datum counts (`replayed` /
  `skipped` retain their existing meanings),
- `identity`: `pipelineVersion`, `specCommit`, `transformHash`,
  `imageDigest`, `execConfigHash`,
- `carriedOutputs[]`: each carried datum's `datumId`, `originalJobId`,
  `originalOutputCommit`, `outcome`, files `{path, hash, size}`, `identity`,
  and `verified`,
- `sideEffects`: the effective persisted `SideEffectPolicy` (below).

Failure cases are reported explicitly:

- a failed job with no failed datums (for example a merge/egress failure)
  yields `unreplayable: 1` with the job-level reason instead of re-running
  successful datums;
- a successful original job yields `replayed: 0` and `skipped: N` with no new
  job;
- if the recorded input bindings/commits cannot be resolved, the selected
  failed datums are counted unreplayable and no job is launched.

### Exit status

`sandman job replay` waits for the replay job to reach a terminal state and
exits non-zero when the replay job ends `failure` or `killed`, or when the
replay has any unreplayable items. A successful replay (including a
deduplicated successful one) exits zero.

### Restart and retry

A replay job that was queued/running when the daemon died is settled
`failed` (`daemon restarted mid-job`) by the normal restart recovery, keeping
its replay lineage fields; retrying the replay creates a new linked attempt.
A successfully completed replay is deduplicated on repeat calls.

## Historical execution side-effect policy (B2 contract matrix)

Replay (full and failed-only) and backfill are **historical executions**.
Every historical job/record/manifest carries an explicit, versioned
`SideEffectPolicy` (`client.SideEffectPolicy`, version 1) persisted on the
job record (`sideEffects`), the replay result, the backfill record, and the
reproducibility manifest. The policy is validated at dispatch and again at
settlement; an invalid or mismatched policy is a structured
`SideEffectPolicyMismatchError` (`field`, `got`, `want`) and prevents the
execution from performing side effects.

| Side-effect control | Live job default | Historical job default (replay/backfill/failed-only) |
| --- | --- | --- |
| Output branch | pipeline's normal output branch | isolated branch only (`replay-<job-id>` or backfill `destinationBranch`); never the normal branch |
| External egress (`egressEnabled`) | enabled when pipeline declares egress | **disabled** — destination directory is never read, cleared, or written |
| Statistics branch (`statsEnabled`) | enabled when pipeline `enableStats` | **disabled** — no stats commit on the live stats branch |
| Dedup (`dedupMode`) | `live` — reads/updates live pipeline dedup table | `isolated` — isolated `replay-dedup` namespace; live dedup untouched |
| Downstream propagation (`downstreamEnabled`) | enabled per normal publication | **disabled** — outputs are never processing waves; no downstream jobs/queues |
| Pipeline state/health mutations (`pipelineStateMutationsEnabled`) | enabled (failure/crashed/running/standby transitions) | **disabled** — historical job failures never mark the live pipeline failed/crashed, never mutate standby state, and never surface as live pipeline failure health |
| User transform external writes | transform-owned | transform-owned — **not sandboxed** (see warning below) |

Validation also requires a historical policy's `outputBranch` to equal the
job's isolated output branch and to differ from the pipeline's normal output
branch. A policy that enables egress/stats/downstream/pipeline-state
mutations, uses live dedup, or lacks isolation is rejected as a structured
mismatch. Legacy records without a persisted policy default to the
historical policy for replay/backfill lineage and to the live policy for
ordinary jobs.

### Transform external writes warning

Sandman's side-effect policy controls only the side effects **Sandman
manages** (output branches, egress destinations, statistics branches,
dedup tables, downstream scheduling, and pipeline state/health). User
transform commands still execute as declared inside their execution
environment and may write to arbitrary external systems — files outside the
output directory, network services, external APIs, databases, or mounted
volumes. Sandman cannot sandbox, intercept, or observe those transform-owned
external writes; operators running replay or backfill against transforms
with external side effects must ensure those writes are safe or idempotent
before starting a historical execution.

### Limitations

- Failed-only replay of legacy job records without durable per-datum
  outputs/identity evidence reports carried datums as unreplayable rather
  than reading current pipeline dedup state or guessing an output version.
- Egress/statistics/downstream isolation covers Sandman-managed side
  effects only; transform-command external writes are not sandboxed.
- Historical results are inspectable through the replay result
  (`outputBranch`, `outputCommit`, `carriedOutputs`, `identity`,
  `sideEffects`), the backfill record/items (`outputCommit`,
  `destinationBranch`, `sideEffects`), and the isolated output branch
  commits; live branches and stats remain unchanged.

## Replay versus current-pipeline rerun

Replay is exact reproduction: recorded per-leaf bindings, archived exact
pipeline version (never a newer current version), pinned recorded image
digest, linked replay output branch, manual/non-propagating output, and
replay lineage on a new job. It never silently falls back to current branch
heads, the current pipeline definition, or the latest image digest.

A manual pipeline run (`POST /api/v1/pipelines/{name}/run`) is a
**current-pipeline rerun**, not replay: it executes the current pipeline
record, transform, version, and image resolution against current heads or
an explicitly requested input revision set (including an existing job's
frozen input commit set for a job-ID rerun), maps those revisions against
the current input declaration, and publishes with normal manual-run output
semantics. It does not use an archived historical transform/digest, does not
record replay lineage, and does not mutate the source job or manifest. If an
explicit revision cannot be mapped to the current input leaves (for example
a retargeted commit whose watched branch differs from its origin branch),
the rerun fails explicitly instead of substituting a newer head; use replay
for the exact recorded execution. See
[`docs/adr/0001-input-binding-late-binding-replay.md`](../adr/0001-input-binding-late-binding-replay.md).
