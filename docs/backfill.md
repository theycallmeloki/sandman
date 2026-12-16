# Backfill planning (dry-run)

`sandman backfill plan` plans a historical revision backfill and previews
downstream impact. It is **read-only**: the command issues GET requests
only and never creates jobs, commits, or branches, and never retargets a
branch.

Execution (creating jobs, enforcing concurrency, progress, cancellation,
publishing to the destination branch) is a separate follow-up. This
command records the requested execution parameters in the plan so that
follow-up can consume them; it does not execute or simulate jobs.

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
| `--max-concurrency <n>` | `1` | Requested execution concurrency; must be `>= 1`. Recorded only by planning. |
| `--downstream <policy>` | `none` | Downstream propagation policy: `none`, `direct`, or `all`. |
| `--destination-branch <branch>` | `backfill` | Branch a future execution would publish to. Recorded/validated only; never created or moved. |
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

`--json` emits the stable schema-versioned document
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
  "revisions": [],
  "skippedRevisions": [],
  "excludedRevisionCount": 0,
  "affectedPipelines": [],
  "plannedJobs": [],
  "estimatedJobCount": 0,
  "warnings": []
}
```

## Dry-run guarantee and limits

- Planning calls only existing read endpoints: branch head/commit
  inspection (commit history), pipeline listing, and (with
  `--failed-only`) bounded job queries. It never calls job-create,
  pipeline-run, branch retarget, or commit-finish APIs.
- `maxConcurrency` and `destinationBranch` are validated and recorded; the
  planner does not enforce concurrency, create the destination branch, or
  guarantee publication semantics. Those belong to the execution follow-up.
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
