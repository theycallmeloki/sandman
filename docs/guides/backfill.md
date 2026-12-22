# Backfill planning and execution

Status: Stable — current read-only backfill planning, durable execution, cancellation, and chunked metadata contract.

`sandman backfill plan` plans a historical revision backfill and previews
downstream impact. It is **read-only**: the command issues GET requests
only and never creates jobs, commits, or branches, and never retargets a
branch.

`sandman backfill execute` accepts a backfill request as a durable
control-plane record and executes its planned jobs with bounded
concurrency, progress reporting, graceful cancellation, a failure policy,
destination-branch publication, and immutable provenance. It is not an
in-memory loop: the compact manifest, immutable plan chunks, mutable progress
chunks, and every item's durable job id are persisted under
`<state>/backfills/` and execution reconciles against durable job records, so
restart resumes safely without duplicating work. See
[Execution contract](#execution-contract) below.

## Usage

```sh
sandman backfill plan <repo> --branch master --from <commit> --to <commit>
sandman backfill plan <repo> --branch master --failed-only \
  --max-concurrency 2 --downstream direct --destination-branch backfill --json
sandman backfill plan --repo <repo> --branch feature --branch release --from <commit>
```

`<repo>` may be positional or passed with `--repo` (both at once must
agree).

| Flag | Default | Meaning |
| --- | --- | --- |
| `--repo <repo>` | positional | Repository whose historical revisions are selected. |
| `--branch <name>` | `master` | Branch to evaluate. Repeatable; names are deduplicated and sorted. |
| `--from <commit>` | oldest revision on each branch | Inclusive range start; must be a commit id. |
| `--to <commit>` | branch head | Inclusive range end; must be a commit id. |
| `--failed-only` | `false` | Keep only revisions with at least one failed job consuming them. |
| `--max-concurrency <n>` | `1` | Execution concurrency bound; must be `>= 1`. Recorded by planning and enforced by execution. |
| `--downstream <policy>` | `none` | Downstream propagation policy: `none`, `direct`, or `all`. |
| `--destination-branch <branch>` | `backfill` | Destination branch in each affected pipeline's output repository; must be a separate branch from the pipeline's normal output branch and from selected source branches on the source repo. Planning never creates or moves it. |
| `--failure-policy <policy>` | `continue` | How execution handles a failed/killed revision: `continue` keeps dispatching unrelated work; `stop` stops new dispatch after the first failed/killed item. |
| `--input-policy <policy>` | `original` | Historical input-resolution policy: `original` reconstructs every input leaf from the selected revision plus the original historical job's complete immutable bindings; `explicit` requires the caller to supply every non-selected input revision with `--input`. `current` and `as-of` are reserved enum values and are rejected as not yet implemented. |
| `--input <repo>[@<branch>]=<commit>` | none | Explicit non-selected input revision for `--input-policy explicit`. Repeatable; `<branch>` defaults to `master`. Also accepted as `--input-binding`. Validation checks existence, repository membership, and finished status at plan/acceptance time. |
| `--json` | `false` | Emit the stable JSON plan (`schemaVersion: 2`). |

## Selection semantics

### Branches and ranges

Each selected branch has a linear commit history (oldest to newest). The
inclusive `--from`/`--to` range is resolved independently on every selected
branch.

- If `--from` is omitted the range starts at the oldest revision on the
  branch; if `--to` is omitted it ends at the branch head.
- An explicit endpoint must exist on **every** selected branch. If a commit
  exists only on some selected branches, the range is ambiguous and the
  command fails naming the branch and revision instead of silently
  skipping work.
- `--from` and `--to` take commit ids. A branch name supplied as a revision
  is rejected as not found, with guidance to use `--branch`.
- If the start revision is not an ancestor of (or equal to) the end
  revision on a branch, the plan fails with an invalid-range error.
- A commit reachable from multiple selected branches is planned once per
  branch (branch selection is explicit and branch-sensitive).
- Revisions in range that are not finished are reported in
  `skippedRevisions` with a reason instead of being planned.
- Missing branches, repositories, or revisions fail clearly; no partial
  plan is emitted.

### Failed-only selection

With `--failed-only`, each candidate revision is checked with one bounded
job query (`GET /api/v1/jobs/query`, `state=failure`, `inputCommit=<id>`,
`limit=1`). A revision is kept when at least one failed job consumed it;
`failedJobCount` carries the reported total, and revisions excluded by the
filter are counted in `excludedRevisionCount`. Successful/unattempted
revisions remain eligible without `--failed-only`, and no job query is
issued in that mode.

### Direct pipeline impact and complete input pairing

Current pipeline specs are read from `GET /api/v1/pipelines`. A pipeline is
**directly affected** when any **recursive input leaf** (including nested
cross, union, join, and group members) consumes the selected repository on
one of the selected branches (input branch defaults to `master`). The planner
and dispatch use the same recursive leaf enumeration (`internal/execution`
`InputLeaves`), so nested sides cannot be discovered by planning but missed by
dispatch.

Direct planned work is one job per `(revision, directly affected pipeline
whose watched branch matches the revision's branch)`. These are listed in
`plannedJobs`, each with a **complete frozen input binding set** covering
every recursive leaf. A leaf whose commit is empty/unresolved is never
accepted: if complete historical pairing cannot be established, planning and
acceptance fail with a structured reason naming the pipeline, revision, and
unresolved input sides before any record or job is created. Multi-input
backfills therefore cannot silently run with an empty side and process zero
datums.

#### Historical input-resolution policies

| Policy | Meaning |
| --- | --- |
| `original` (default) | The selected `(repo, branch, revision)` fills every leaf that watches that repo/branch. Every other leaf is reconstructed from the complete immutable bindings of the original historical job for that pipeline and revision (ordinary jobs preferred; legacy job records are reconstructed from their frozen input commits). If no historical job exists or any side was empty/does not match the selected revision, planning rejects with a structured pairing error explaining why; use explicit policy to supply the missing sides. |
| `explicit` | The caller supplies a revision for every non-selected input leaf as `inputBindings` entries (`repo`, `branch`, `commit`). Every supplied commit must exist, belong to the named repository, and be finished; conflicting duplicates, commits on the selected side that differ from the selected revision, and missing sides are rejected before acceptance. |
| `current` | Reserved enum value; rejected as not implemented yet. |
| `as-of` | Reserved enum value; rejected as not implemented yet. |

Bindings are frozen per leaf with their nested `path`, view `key`, watched
`repo`/`branch`, immutable `commit`, and `source` (`selected`, `historical`,
or `explicit`).

### Downstream propagation policies

Downstream edges are derived from the static pipeline/repository graph built
by `internal/dag`: a pipeline's output repository is named after the
pipeline, and a downstream pipeline consumes that repository. No jobs are
created or simulated and no commit ancestry is walked for propagation.

| Policy | Affected pipelines |
| --- | --- |
| `none` | Directly affected pipelines only. |
| `direct` | Directly affected pipelines plus pipelines immediately consuming their output repositories (hop 1). |
| `all` | Directly affected pipelines plus every pipeline transitively downstream along the graph (minimum hop recorded). |

Downstream job counts are **estimates**: a downstream pipeline is estimated
at one job per planned job of each affected upstream producer at a strictly
lower hop. This approximates one downstream job per upstream output commit,
counts cycles once, and does not model datum-level skipping, dedup, joins,
or fan-out; actual execution may run fewer (or differently shaped) jobs.
A warning is emitted whenever downstream pipelines are included.

`estimatedJobCount` is the sum of `estimatedJobs` over all affected
pipelines (direct planned jobs plus downstream estimates). In human output
the direct planned jobs are listed individually; downstream pipelines show
their hop and estimated job count.

## JSON contract

`--json` emits the stable schema-versioned document (errors use the shared
JSON error envelope on stderr; see [json-contracts.md](../reference/json-contracts.md))
`backfill.Plan` (`schemaVersion: 2`). Empty collections are always `[]`,
not `null`; branches, revisions, pipelines, planned jobs, and skipped
revisions are deterministically ordered.

| Field | Type | Description |
| --- | --- | --- |
| `schemaVersion` | int | Always `2`. |
| `inputPolicy` | string | Present for explicit requests and multi-input plans: `original` or `explicit` (omitted for legacy single-input default plans for additive compatibility). |
| `dryRun` | bool | Always `true`. |
| `repo` | string | Selected repository. |
| `branches` | string[] | Selected branches, sorted. |
| `from` | string | Requested start commit id, or `""` (oldest). |
| `to` | string | Requested end commit id, or `""` (head). |
| `failedOnly` | bool | Whether failed-only selection was requested. |
| `maxConcurrency` | int | Requested execution concurrency (`>= 1`). |
| `downstreamPolicy` | string | `none`, `direct`, or `all`. |
| `destinationBranch` | string | Recorded destination branch (default `backfill`). |
| `failurePolicy` | string | `continue` (default) or `stop`. |
| `revisions` | object[] | Planned revisions: `commit`, `branch`, `parent`, `description`, `createdAt`, optional `failedJobCount`. |
| `skippedRevisions` | object[] | In-range revisions not planned: `commit`, `branch`, `reason`. |
| `excludedRevisionCount` | int | Revisions excluded by `--failed-only`. |
| `affectedPipelines` | object[] | `name`, `role` (`direct`/`downstream`), `hop`, `branches`, `estimatedJobs`. |
| `plannedJobs` | object[] | Direct jobs: `pipeline`, `revision`, `branch`, `inputPolicy`, complete `inputBindings` (per recursive leaf), `pipelineVersion`, `specCommit`, `imageDigest` (null = explicitly unknown), and `frozenPipeline` (full immutable pipeline snapshot including transform, input, output branch, resources, and side-effect policy). |
| `estimatedJobCount` | int | Total estimated jobs (direct + downstream). |
| `warnings` | string[] | Estimation and planning notes. |

Example:

```json
{
  "schemaVersion": 2,
  "dryRun": true,
  "repo": "src",
  "branches": ["master"],
  "from": "c2",
  "to": "c3",
  "failedOnly": false,
  "maxConcurrency": 2,
  "downstreamPolicy": "direct",
  "destinationBranch": "backfill",
  "failurePolicy": "continue",
  "revisions": [],
  "skippedRevisions": [],
  "excludedRevisionCount": 0,
  "affectedPipelines": [],
  "plannedJobs": [],
  "estimatedJobCount": 0,
  "warnings": []
}
```

## Execution contract

### Command surface and API

```sh
sandman backfill execute <repo> --branch master --from <commit> --to <commit>
sandman backfill execute <repo> --max-concurrency 2 --failure-policy stop \
  --destination-branch backfill --json
sandman backfill status <backfill-id> [--json]
sandman backfill cancel <backfill-id> [--json]
```

`execute` accepts the same selection/execution flags as `plan`
(`--repo`, repeatable `--branch`, `--from`, `--to`, `--failed-only`,
`--max-concurrency`, `--downstream`, `--destination-branch`,
`--failure-policy`), plus `--input-policy` and repeatable `--input`
(`repo[@branch]=commit`), `--json`, `--wait` (default `true`), and
`--timeout` (default `30m`). With `--wait=false`, it returns the accepted
running record immediately. In human mode it reports progress changes and
then the final summary; with `--json` it emits one stable
`BackfillRecord` JSON document (the final record when waiting, or the
accepted record with `--wait=false`). `execute` exits non-zero when the
final state is `failed`; `cancelled` is a successful command outcome.
`status` prints the current durable snapshot (human or `--json`), and
`cancel` requests graceful cancellation and returns the updated snapshot.

HTTP endpoints (registered by `registerBackfillRoutes`):

| Method and path | Meaning |
| --- | --- |
| `POST /api/v1/backfills` | Accept a backfill request, plan against live state, persist the durable record, and start bounded execution. |
| `GET /api/v1/backfills` | List durable backfill records (sorted by id). |
| `GET /api/v1/backfills/{id}` | Inspect current progress, running job ids, and items. |
| `POST /api/v1/backfills/{id}/cancel` | Request graceful cancellation. |

The request body is `BackfillRequest` (`repo`, `branches`, `from`, `to`,
`failedOnly`, `maxConcurrency`, `downstreamPolicy`, `destinationBranch`,
`failurePolicy`, `inputPolicy`, `inputBindings`). The daemon rebuilds the
plan from live state at acceptance; a client-supplied plan is never trusted.
Validation failures (for example a destination branch equal to a pipeline's
normal output branch, unresolved historical input pairing, or missing
explicit side revisions) are rejected before any record or job is created,
and a persistence failure propagates as an error instead of reporting an
accepted backfill.

Read-only planning evidence used by clients is available via
`GET /api/v1/backfills/job-bindings?pipeline=<name>&commit=<id>` (durable
historical job bindings used by `original`) and
`GET /api/v1/backfills/pipeline-snapshots/{name}` (frozen pipeline snapshot
used for plan previews). Both are GET-only and never mutate state.

### Durable representation, jobs, and concurrency

Acceptance persists one `BackfillRecord` and starts one coordinator over
it. Planned direct jobs (one per `(pipeline, selected revision, branch)`)
become items in deterministic plan order, each carrying a **frozen execution
plan**: pipeline version, specification commit, image reference/digest, the
full pipeline specification (transform, inputs, resources, parallelism,
placement, output branch), the effective historical side-effect policy, and
the complete per-leaf input bindings/policy. For each item the coordinator:

1. persists the item's durable job id and `dispatching` state before the
   job exists;
2. builds the job execution request from the **frozen item plan** (never by
   reloading the mutable current pipeline definition), pinning every input
   leaf to its frozen immutable commit and preserving the frozen transform,
   version, spec commit, image digest, resources, output branch, and
   side-effect policy;
3. creates one ordinary durable job record as a manual job (not a
   downstream processing wave) and spawns it through the normal job
   execution/settlement/publication path. The record persists the
   schema-version-1 execution plan (`executionPlan`, `executionPlanHash`)
   built from the frozen snapshot and complete bindings in mode `backfill`,
   with its isolated destination branch, isolated historical cache
   namespace, pinned digest when known, and disabled live side effects; the
   terminal manifest records the same plan hash and plan-versus-evidence
   comparison. Legacy frozen items whose snapshot predates spec-commit
   identity remain executable through the frozen compatibility fields.

A pipeline update mid-backfill therefore affects only future pipelines: every
already-accepted backfill item continues to run the version, transform,
image, resources, bindings, and side-effect policy frozen at acceptance,
including across coordinator restarts.

At most `maxConcurrency` items are in flight (`dispatching` or `running`)
at once. Per-pipeline serialization and all normal job semantics (datum
enumeration, dedup, placement, settlement, publication ordering) are
preserved. Downstream policies remain planning-impact previews:
execution runs the direct planned jobs, and manual backfill output does
not trigger downstream pipelines.

### Chunked storage layout and bounded operations

The public `BackfillRecord` JSON shape is unchanged (`schemaVersion: 2`), but
the durable representation is split so a coordinator operation does not load
or rewrite every item:

```text
<state>/backfills/
  <id>.json                         compact mutable manifest/header
  <id>/gen-NNNNNN/plan/meta.json    immutable plan metadata + frozen snapshots
  <id>/gen-NNNNNN/plan/chunk-000000.json ... immutable plan chunks (256 items each)
  <id>/gen-NNNNNN/progress/000000.json ... mutable progress chunks (same 256-item shard)
```

- `<id>.json` carries record identity, state, the pending cursor, progress
  counters, the in-flight item list, and bulk pending-skip evidence. It stays
  a few kilobytes regardless of item count. Writers replace it atomically
  through a temporary file and rename.
- Plan metadata stores each frozen pipeline snapshot once instead of copying
  it into every item. Immutable plan chunks contain the item's pipeline,
  revision, branch, destination branch, frozen bindings/version/spec/digest,
  and initial provenance; they are written once per generation and never
  rewritten by progress updates.
- Progress chunks hold terminal/override evidence for items in one plan chunk.
  A single-item transition rewrites at most one bounded progress chunk plus
  the compact manifest. Terminal progress entries are written before the
  manifest commit; reconciliation/recovery repeats idempotently if a crash
  lands between them. Bulk cancellation and failure-policy `stop` skip every
  pending item with one manifest change rather than materializing one entry
  per item.
- The manifest records active (`dispatching`/`running`) items directly, so
  reconcile, cancellation, dispatch concurrency checks, failure detection, and
  next-pending lookup are O(active) or O(1), never a full N-item scan.
- A full `BackfillRecord` is materialized only for the public inspect/list/API
  response by reading the manifest, plan chunks, and progress chunks. That
  API response is inherently O(N) because it returns every item; internal
  coordinator updates are bounded.
- Full-record rewrites (acceptance and legacy migration) build a fresh
  generation directory and atomically rename the manifest as the single commit
  point. A crash before the rename leaves the previous generation (or legacy
  file) authoritative; unreferenced staging/generation directories are ignored
  by readers and cleaned on the next save/startup.
- A legacy item's reconstructed frozen execution plan is stored in a small
  immutable plan patch file rather than rewriting its plan chunk or record.

### Destination branch and isolation

Each backfill job publishes to `destinationBranch` in its pipeline's own
output repository (`<pipeline>` repo), by overriding only that job's
output branch. The job's normal output branch and the selected source
repository branches are never moved or rewritten, and the selected
revision's immutable input binding is derived from the plan snapshot's
commit id. A pre-existing destination branch is continued linearly through
the normal publication primitive; the backfill never silently retargets an
unrelated branch. Planning and acceptance reject a destination branch
equal to an affected
pipeline's normal output branch, and a destination branch that is a
selected source branch when a pipeline's output repository is the source
repository.

### Progress, cancellation, and failure policy

`BackfillProgress` is maintained incrementally in the compact manifest and
projected from those counters/active entries on reads (and recomputed from
items when a full record is materialized):

| Field | Meaning |
| --- | --- |
| `total` | Planned item count. |
| `pending` | Not yet dispatched. |
| `running` | In flight (`dispatching` or `running`); includes `runningJobs` in item order. |
| `success` / `failure` / `killed` | Terminal item outcomes mirrored from the durable job. |
| `skipped` | Items not dispatched (cancelled or stopped by failure policy). |
| `runningJobs` | Durable job ids of in-flight items, always `[]` when none. |

Cancellation is graceful: `POST /api/v1/backfills/{id}/cancel` sets
`cancelRequested`, stops dispatching new items, marks remaining pending
items `skipped` (`cancelled before dispatch`), and **does not kill**
already-running jobs. Those jobs remain reported in
`progress.runningJobs`; the record stays `cancelling` until they settle,
then becomes `cancelled`. `BackfillRecord` states are `pending`,
`running`, `cancelling`, `succeeded`, `failed`, and `cancelled`.

Cancellation reconciliation handles the crash window between persisting an
item's job id (`dispatching`) and creating its durable job record: a
`dispatching` item with an existing durable job is promoted to `running` and
cancellation waits for that job to settle; a `dispatching` item with **no**
durable job record has nothing to wait for and becomes `skipped`
(`cancelled before durable job record was created`), so cancellation
converges to a terminal `cancelled` state. Reconciliation is idempotent
across repeated restarts and never creates a duplicate job for a cancelled
item.

Failure policy is recorded in the plan and record. Under `continue`, a
failed or killed item is recorded with its reason and unrelated items keep
dispatching. Under `stop`, the first `failure`/`killed` item stops new
dispatch, remaining pending items become `skipped`
(`not dispatched: failure policy stop`), already-running items settle, and
the final state is `failed`. A record is `succeeded` only when every item
finished successfully; any failed/killed item yields `failed`.

### Provenance and JSON record

Every item records its immutable `revision` (the selected input commit),
source `branch`, `destinationBranch`, durable `jobId`, `outputCommit`,
`reason`, timestamps, and `provenance`. Provenance starts with the selected
input revision, then the output commit and its recorded provenance chain
(when available). The job record independently carries the immutable
per-leaf input bindings (`inputBindingVersion: 1`, watched repo/branch and
commit id), and the published output commit carries the normal
`provenanceFor(inputCommits)` derivation including the selected revision.

`BackfillRecord` (`schemaVersion: 2`) is the stable JSON progress and final
summary document. Empty collections are always `[]`, never `null`:

| Field | Type | Description |
| --- | --- | --- |
| `schemaVersion` | int | `2` for new records; schema-version-1 records are migrated on read. |
| `id` | string | Durable backfill id. |
| `state` | string | `pending`, `running`, `cancelling`, `succeeded`, `failed`, or `cancelled`. |
| `repo` | string | Selected source repository. |
| `branches` | string[] | Selected branches, sorted. |
| `from`, `to` | string | Requested inclusive range endpoints (`""` means default). |
| `failedOnly` | bool | Whether failed-only selection was applied. |
| `maxConcurrency` | int | Enforced in-flight item bound (`>= 1`). |
| `downstreamPolicy` | string | `none`, `direct`, or `all`. |
| `destinationBranch` | string | Branch backfill outputs publish to. |
| `failurePolicy` | string | `continue` or `stop`. |
| `inputPolicy` | string | `original` or `explicit` (persisted on new records; legacy records default to `original`). |
| `frozenPipelines` | object[] | Immutable per-pipeline execution snapshots captured at acceptance: `name`, `version`, `specCommit`, `imageDigest` (null = explicitly unknown), full `pipeline` spec (transform/input/resources), `outputBranch`, and `sideEffects`. Each dispatched backfill item's intent maps onto the shared immutable execution plan (mode `backfill`, isolated destination branch, isolated historical cache, all live side effects disabled); see [`adr/0002-immutable-execution-plan.md`](../adr/0002-immutable-execution-plan.md). |
| `createdAt`, `startedAt`, `finishedAt` | string | RFC3339Nano timestamps; `finishedAt` set when terminal. |
| `cancelRequested` | bool | True once graceful cancellation was requested. |
| `items` | object[] | `pipeline`, `revision`, `branch`, `destinationBranch`, `state`, `jobId`, `outputCommit`, `provenance`, `reason`, `started`, `finished`, plus frozen plan fields `inputPolicy`, `inputBindings`, `pipelineVersion`, `specCommit`, `imageDigest`, and `frozenPipeline` on new records. |
| `progress` | object | `total`, `pending`, `running`, `success`, `failure`, `killed`, `skipped`, `runningJobs`. |
| `warnings` | string[] | Planning warnings carried into the record. |
| `sideEffects` | object | Persisted historical `SideEffectPolicy` (egress, downstream, live dedup, stats, and pipeline health isolated; see [reproduce-replay.md](reproduce-replay.md)). |

Item states are `pending`, `dispatching`, `running`, `success`, `failure`,
`killed`, and `skipped`.

### Restart and idempotency

Daemon startup reconciliation (`resumeBackfills`) starts a coordinator for
every nonterminal durable record. Already-completed items are preserved;
items that reached a durable terminal job are reconciled from that job
record (success, failure, killed, reason, output commit, provenance) and
are not re-executed. Items marked `dispatching` whose job record was never
written reuse the same durable job id on resume, so no duplicate job is
created, unless cancellation has been requested (then the item becomes
skipped/cancelled as described above). Items whose job was in flight when
the daemon died were already settled failed by normal daemon restart
recovery (`markStaleJobsFailed`) and are recorded per the failure policy;
pending items continue within the original concurrency bound. Calling resume
on a terminal record creates no work. Every persisted nonterminal record
state (`pending`, `running`, `cancelling`) and item state (`pending`,
`dispatching`, `running`) has a progress transition to a terminal outcome
under restart or cancellation, and reconciliation is idempotent. Resume reads
the compact manifest only (legacy files are migrated once), and dispatch
commits the durable job record and its `running` manifest transition under
the backfill state lock so cancellation cannot skip a dispatching item while
a job is being created.

#### Schema migration and explicit limitations

Schema-version-1 records (and records whose items lack frozen plan fields)
load safely and migrate to schema version 2 in memory with a warning.
Terminal items are preserved. A pending/restart-interrupted legacy item is
reconstructed at dispatch under the `original` policy from the current
pipeline snapshot plus durable historical job bindings, and the reconstructed
frozen plan is persisted in a plan patch before its job is created. When
complete historical input pairing cannot be reconstructed (for example a
multi-input legacy record with no historical job or a side that was
historically empty), the item fails explicitly with a reason naming the
legacy-record limitation and the unresolved sides; it is never silently
dispatched with empty input sides. Re-accept the backfill with
`inputPolicy: explicit` and complete `inputBindings` to execute it.

Storage migration from the legacy single-record file (`backfills/<id>.json`
containing every item) to the chunked layout is atomic and idempotent:

- Read paths still accept a legacy single-record file and return the same
  record, without mutating it. Daemon startup reconciliation (`resumeBackfills`)
  and every mutating backfill operation migrate a legacy file first.
- Migration decodes the legacy record, applies the schema-version-2 upgrade,
  writes a complete fresh generation (plan meta/chunks/progress chunks), then
  atomically renames the compact manifest over `backfills/<id>.json`. The
  legacy file remains authoritative until that rename. A crash before the
  rename leaves the legacy file untouched (plus ignorable staging/generation
  leftovers); retrying the migration cleanly replaces the partial generation.
  A second migration on an already-chunked record is a no-op that rewrites
  nothing.
- Explicit legacy limits: legacy single-record files are decoded in full, so
  they are refused when larger than 1 GiB (`LegacyMaxRecordBytes`) or when
  they contain more than 1,000,000 items (`LegacyMaxItems`), with an error
  naming the limit. Migration also needs transient disk space for a second
  copy of the record (new chunks plus the legacy file) until the manifest
  rename commits. Corrupt legacy JSON fails without replacing or partially
  migrating the original file; records with a newer schema version are
  rejected by the migration framework as before.
- Records are stored under the `backfills/` state root; backup/restore captures
  the manifest and generation files together and restores chunked state with
  progress intact.

### Execution limits

- Execution covers the direct planned jobs; downstream propagation remains
  a planning impact estimate, as above.
- Cancellation is graceful, not a kill: running jobs run to completion and
  are reported rather than forcibly stopped. Use the existing job cancel API
  to stop an individual running job if needed.
- Destination publication is per affected pipeline output repository; the
  destination branch is a separate branch and its prior head (if any) is
  the linear parent. No merge, cherry-pick, or source-branch retarget is
  performed.
- Failed items may still publish their normal failed-revision semantics
  (including a partial/empty output commit) on the destination branch
  through the shared publication path; they never touch the normal output
  branch.
- Job dedup tables are shared with normal pipeline execution; a backfill
  job that skips unchanged datums still records success with its terminal
  output revision.
- `--from`/`--to` selection, ambiguous-range failures, and failed-only
  eligibility follow the planner semantics above; an accepted request is a
  snapshot and later input branch changes are not applied to its frozen
  bindings. Pipeline updates after acceptance likewise do not change the
  frozen pipeline version/spec/image/resources/transform of accepted items.
- Storage scaling: coordinator metadata operations (manifest load, progress
  checks, reconcile of active items, single-item update) are bounded by the
  compact manifest and 256-item chunk size, not total item count. Full lifecycle
  cost is linear in item count; the public inspect/list API still materializes
  all items as its response shape requires. Legacy single-record reads remain
  full-record O(N) until migrated. See the backfill scaling section in
  [benchmarks.md](../contributing/benchmarks.md) for measured budgets.

## Dry-run guarantee and limits

- Planning calls only existing read endpoints: branch head/commit
  inspection (commit history), pipeline listing, and (with
  `--failed-only`) bounded job queries. It never calls job-create,
  pipeline-run, branch retarget, or commit-finish APIs.
- `maxConcurrency`, `destinationBranch`, and `failurePolicy` are validated
  and recorded; the planner does not enforce concurrency, create the
  destination branch, or create jobs. Those are enforced by `execute`
  (see the execution contract above).
- Downstream edges are branch-insensitive in the static graph: propagation
  is previewed structurally, not by replanning downstream inputs for the
  destination branch. Branch-specific scheduling is left to execution.
- Failed-only eligibility only asks whether a failed job exists for the
  revision and records the bounded total; it does not inspect datum-level
  failures or retry/replay limits.
- No datum counts, runtime, or resource estimates are produced. Estimated
  job counts are planning estimates, not reservations.
- The plan is a snapshot of read state; concurrent changes after planning
  are not detected.
