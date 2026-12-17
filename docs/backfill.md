# Backfill planning and execution

`sandman backfill plan` plans a historical revision backfill and previews
downstream impact. It is **read-only**: the command issues GET requests
only and never creates jobs, commits, or branches, and never retargets a
branch.

`sandman backfill execute` accepts a backfill request as a durable
control-plane record and executes its planned jobs with bounded
concurrency, progress reporting, graceful cancellation, a failure policy,
destination-branch publication, and immutable provenance. It is not an
in-memory loop: the request, every item, and its durable job id are
persisted under `<state>/backfills/<id>.json` and execution reconciles
against durable job records, so restart resumes safely without duplicating
work. See [Execution contract](#execution-contract) below.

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
| `--json` | `false` | Emit the stable JSON plan (`schemaVersion: 1`). |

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

### Direct pipeline impact

Current pipeline specs are read from `GET /api/v1/pipelines`. A pipeline is
**directly affected** when any input side (including nested cross, union,
join, and group members) consumes the selected repository on one of the
selected branches (input branch defaults to `master`).

Direct planned work is one estimated job per `(revision, directly affected
pipeline whose watched branch matches the revision's branch)`. These are
listed in `plannedJobs`.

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
JSON error envelope on stderr; see [json-contracts.md](json-contracts.md))
`backfill.Plan` (`schemaVersion: 1`). Empty collections are always `[]`,
not `null`; branches, revisions, pipelines, planned jobs, and skipped
revisions are deterministically ordered.

| Field | Type | Description |
| --- | --- | --- |
| `schemaVersion` | int | Always `1`. |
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
| `plannedJobs` | object[] | Direct estimates: `pipeline`, `revision`, `branch`. |
| `estimatedJobCount` | int | Total estimated jobs (direct + downstream). |
| `warnings` | string[] | Estimation and planning notes. |

Example:

```json
{
  "schemaVersion": 1,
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
`--failure-policy`), plus `--json`, `--wait` (default `true`), and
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
`failurePolicy`). The daemon rebuilds the plan from live state at
acceptance; a client-supplied plan is never trusted. Validation failures
(for example a destination branch equal to a pipeline's normal output
branch) are rejected before any record or job is created, and a
persistence failure propagates as an error instead of reporting an
accepted backfill.

### Durable representation, jobs, and concurrency

Acceptance persists one `BackfillRecord` and starts one coordinator over
it. Planned direct jobs (one per `(pipeline, selected revision, branch)`)
become items in deterministic plan order. For each item the coordinator:

1. persists the item's durable job id and `dispatching` state before the
   job exists;
2. creates one ordinary durable job record pinned to the selected
   revision's immutable commit (A5/A7 input bindings, never re-reading a
   branch head) and records it as a manual job (not a downstream
   processing wave);
3. spawns it through the normal job execution/settlement/publication path.

At most `maxConcurrency` items are in flight (`dispatching` or `running`)
at once. Per-pipeline serialization and all normal job semantics (datum
enumeration, dedup, placement, settlement, publication ordering) are
preserved. Downstream policies remain planning-impact previews:
execution runs the direct planned jobs, and manual backfill output does
not trigger downstream pipelines.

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

`BackfillProgress` is recomputed from item states on every durable write:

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

`BackfillRecord` (`schemaVersion: 1`) is the stable JSON progress and final
summary document. Empty collections are always `[]`, never `null`:

| Field | Type | Description |
| --- | --- | --- |
| `schemaVersion` | int | Always `1`. |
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
| `createdAt`, `startedAt`, `finishedAt` | string | RFC3339Nano timestamps; `finishedAt` set when terminal. |
| `cancelRequested` | bool | True once graceful cancellation was requested. |
| `items` | object[] | `pipeline`, `revision`, `branch`, `destinationBranch`, `state`, `jobId`, `outputCommit`, `provenance`, `reason`, `started`, `finished`. |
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
created. Items whose job was in flight when the daemon died were already
settled failed by normal daemon restart recovery (`markStaleJobsFailed`)
and are recorded per the failure policy; pending items continue within the
original concurrency bound. Calling resume on a terminal record creates no
work.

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
  bindings.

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
