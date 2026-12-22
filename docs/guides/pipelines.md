# Pipelines in depth

Status: Stable — current pipeline input, transform, output, and composition contract.

A pipeline is an input spec, a container transform, and output
configuration. It is versioned: every update is a new immutable version.
This page is the full pipeline contract. For the declarative project file
that manages pipelines, see [project-definition.md](project-definition.md);
for end-to-end examples, see [workflows.md](workflows.md).

## Anatomy of a pipeline

```json
{
  "name": "clean",
  "transform": {"image": "alpine", "cmd": ["sh", "-c", "cp $in/* $OUT/"]},
  "input": {"repo": "in", "glob": "/*"},
  "parallelism": {"constant": 1},
  "outputBranch": "master",
  "reprocess": false,
  "standby": false,
  "description": "copies the input, filtered"
}
```

The input is a repo plus a glob; the job sees each input as an environment
variable named after it whose value is the input directory (so `$repo/*`
addresses the data). Jobs also receive `OUT`, `JOB_ID`, `OUTPUT_COMMIT`,
and `<input>_COMMIT`; the full input view is mounted read-only at
`/sandman/view/<input>`.

The executable contract is mirrored in `client/` and enforced by
`conformance/`:

- Finishing a commit triggers one job per subscribed pipeline; the job's
  `OUT` directory becomes a new commit in the pipeline's output repo
  (named after the pipeline). Finishing is recursive, so pipelines chain.
- A pipeline created over existing history processes the branch head once.
- A stopped pipeline replays the commits finished while it was stopped when
  started (the backlog, consumed together as one job over the branch head).
- Updating a pipeline applies a new version, kills its in-flight jobs, and
  processes the input head under the new transform.
- A pipeline with no command and no stdin copies inputs to output; with
  stdin but no command it is accepted and immediately fails.
- A failed job preserves the outputs of its successful datums. An upload
  failure finishes the output commit empty; a killed or manually failed job
  finishes its own empty revision so downstream stages still trigger.
- A commit's view accumulates across its ancestors: the newest write to a
  path wins, and a tombstoned path (`DeleteFile`) is gone. The job for the
  head revision always sees the full accumulated content.
- Pipeline states: `running`, `standby`, `paused` (stopped), `failure`,
  `crashed`.

## Lifecycle

- `POST/GET/DELETE /api/v1/pipelines[/{name}]`: create, list, inspect,
  delete. The create body carries `update: true` to apply a new version
  (creating when absent); `reprocess: true` is a persisted spec field:
  every job re-executes all of its datums instead of skipping datums
  unchanged from a previous successful run. Every update processes the
  input head. `DELETE` honors `?force=1` (removes a mid-DAG pipeline
  despite downstream consumers) and `?keepRepo=1` (preserves the output
  repo for reuse). `GET` takes `?history=<n>` (`0` current version, `n`
  current plus n older, `-1` every version), `?name=` and
  `?allowIncomplete=1` (lists pipelines whose definition is lost, by name
  only); inspection takes `?ancestry=<k>` for historical versions.
- `POST /api/v1/pipelines/{name}/stop` / `/start`: pause or resume. A
  stopped pipeline ignores new commits and replays them on start; an update
  does not restart it.
- **Manual pipeline runs**: `POST …/pipelines/{name}/run` triggers a job
  on demand: with no provenance it re-processes the current branch heads;
  with explicit provenance it processes exactly those input revisions
  (validated: a commit outside the pipeline's input lineage or two commits
  of one branch are rejected; a pipeline with nothing to process cannot be
  run); with a job id it re-executes that job's input pairing. A run's
  output never propagates downstream; a manual run is not a processing
  wave. Deleting an already-deleted pipeline is a no-op.
- **Provisioning failures**: a pipeline whose execution environment cannot
  be provisioned (a nonexistent image, obviously invalid or
  plausible-but-absent) converges on the crashed state with a recorded
  reason instead of hanging; one whose output repo is deleted mid-run
  fails with a reason. Both recover by updating the pipeline.
- **Config extraction**: inspecting a pipeline echoes every user-settable
  field (transform, parallelism, chunk spec, queue size, autoscaling,
  standby, output branch, reprocess, stats, spout, description) with the
  input's name/branch defaults materialized, deep-equal to the creation
  request; request flags (update) are not echoed, and an unsupported
  execution framework (e.g. TFJob) is rejected at creation naming it.

## Datums and parallelism

A job processes its input as per-datum units of work: every path matched by
the input glob is a datum (a directory match is a datum of its whole
subtree), executed by a bounded worker pool sized by
`parallelism.constant` and capped at the datum count. Each datum runs the
transform against its own files (`$<input>` is the datum's input dir); its
output merges into the job's single output commit, files at the same path
from different datums concatenating in datum order (the order is not
contractual). Datums whose content is unchanged from a previous successful
run are skipped and their output carried forward, unless `reprocess` is
set. `transform.datumTries` retries a failing datum that many times, one
log entry per attempt; the transform's `acceptReturnCode` applies per
datum. A failing datum fails the job, with the reason naming the datum, and
the job's `processed`/`recovered`/`failed`/`skipped` fields count the
outcomes.

- **Per-datum statistics**: `enableStats: true` in the pipeline spec
  (one-way: an update cannot disable it) records each datum's outcome,
  input/output files, process time, and timing. `GET
  /api/v1/jobs/{id}/datums` lists them: live during execution (queued
  datums included as pending), state-ordered (failed, recovered, success,
  skipped), paginated with `?limit=&page=` and an out-of-range error;
  `GET …/datums/{datumID}` inspects one (an error when stats are off).
  The pipeline's output repo gains a `stats` branch (one commit per job
  holding one record file per datum) that downstream pipelines can consume.
- **Scheduling knobs**: `chunkSpec` (a target datum count or chunk size)
  groups a side's glob matches into datums without changing the output;
  `maxQueueSize` bounds each worker's pending datums; `autoscaling` sizes
  the worker pool to the datum count, capped at the configured parallelism
  (scale-to-zero via standby). A running job's `workers` status reports
  each worker's current datum, its start time, and its queue, and
  `POST /api/v1/jobs/{id}/datums/{datumID}/restart` aborts a datum and
  starts it over with fresh progress.

## Environment, retries, and resources

The transform's full contract: `env` (static environment), `stdin` /
`errCmd` / `errStdin` (a command run when the primary fails for a datum; if
it succeeds the datum is *recovered*, not failed), `user` and `workdir` for
the container, `acceptReturnCode`, `datumTries`, plus `datumTimeout` and
`jobTimeout` bounding a single datum's and the whole job's execution.
`podSpec` / `podPatch` customize the execution environment (see
[Customization](#customization)), and `secrets` binds stored secrets in (see
[Security](../operations/authentication.md) and
[Data plane](../reference/data-plane.md#secrets)).

Resource requests and limits declared on a pipeline (memory, CPU, disk)
are applied to the environment that executes its jobs: memory limits become
docker `--memory`, requests `--memory-reservation`, CPU `--cpus` (a CPU
request maps to the allocation; a disk request is recorded but not
enforceable on docker's default driver). No declared resources means none
injected.

## Standby

`standby: true` in the pipeline spec makes the pipeline idle in the standby
state with no work. It activates (state `running`) when input arrives and
returns to standby once the work settles. Stopping it pauses it; commits
written while paused never wake it. No fixed activation cap and no
warm-participant contract (tuning choices, not requirements). A standby
pipeline that cannot be provisioned degrades to crashed, not to a degraded
standby state.

## Job queueing

A pipeline's jobs run strictly one at a time, in spawn order: successive
input commits queue on the pipeline's gate and come up in commit order, so
with parallelism 1 exactly one job runs. Cancelling the running job lets
the next queued job start, and cancelling one job never cancels the
others; a cancel that arrives while a job is queued settles it killed
without doing any work. The system stays correct under a burst of rapid
revisions across many pipelines: every revision is consumed with a job,
the head converges, and the job index stays queryable.

## DAG behavior

- **Propagation**: chains produce exactly one commit and one job per stage
  per wave, repeatedly; a mid-DAG commit propagates forward only, never
  re-triggering stages that do not consume it. A failed stage fails every
  downstream stage: the failure propagates through the DAG as recorded,
  un-executed jobs, and flushing the failing commit reports every stage's
  terminal state instead of erroring.
- **Provenance pairing**: a cross whose sides derive from the same source
  branch pairs them at the same source revision: a trigger that would
  pair a fresh commit with the other side's still-stale head is deferred
  until the other side catches up, so diamond DAGs (A→B, A→C, D=cross(B,C))
  produce exactly one commit per source revision per repository, never one
  per dependency path. A downstream pipeline can consume an upstream
  pipeline's output as one arm of a cross.
- **Output branches + deferred processing**: a pipeline's `outputBranch`
  names where its output goes (default `master`); output commits parent
  against that branch's head. Pipelines trigger on watched branch heads:
  a commit on a non-watched branch produces no jobs (and flushes to zero
  immediately), retargeting the watched branch onto an existing commit
  (`CreateBranch`) processes it exactly once, and a downstream stage that
  watches a different branch of an upstream repo does not run until that
  branch is promoted onto the output commit.
- **Transactions**: `POST /api/v1/transactions` opens one; `POST
  /api/v1/pipelines?transaction=<id>` stages a create or update into it;
  `POST …/transactions/{id}/finish` applies every staged operation
  atomically, all or nothing, and `DELETE …/{id}` aborts. Pipelines
  staged together may consume each other's output (the input repo need
  not exist yet); after finish the chain runs end to end, and updating
  two pipelines in one transaction yields exactly one new job and one new
  commit per pipeline. Finishing fails with "outside of transaction" if a
  staged pipeline was modified outside the transaction meanwhile.
- **DAG laws**: one commit and one job per stage per wave; a racing pair
  of input commits on the two sides of a cross never double-spawns the
  pairing job; a job with no datums settles successful with nothing to
  produce; an empty wave never propagates; a failed stage fails every
  downstream stage and flushing the failing commit reports every stage's
  terminal state.

## Commit deletion

`DeleteCommit` (by id or `repo@branch`) removes a commit and everything
derived from it across the whole downstream DAG: every commit whose
provenance includes it, and the jobs that consumed them. Surviving commits
whose parent was removed become the first commit of their branch, and
branch heads that pointed at a removed commit move to the nearest surviving
ancestor or disappear, so the DAG stays functional. Deleting a branch head
supersedes the in-flight job processing it: the job is cancelled and
removed, the branch reverts to the previous commit, and later commits are
processed normally.

## Input types

- **Cross inputs**: `input.cross` is a list of file-scoped inputs whose
  datums combine as the cartesian product: a job's datum set is one glob
  match from every side. Each side is addressable by its own name
  (`$<name>` and `$<name>_COMMIT`); `input.branch` selects a side's branch
  (default master). Every input commit on any side creates a job pairing
  that commit with the other sides' current heads (a side with no head yet
  contributes no datums), and flushing a set of commits
  (`client.FlushSet`) returns only the pairing job. Datum enumeration is
  available standalone via `POST /api/v1/datums`.
- **Union inputs**: a union exposes its branches under one namespace and
  merges same-named files by concatenation in branch order, one datum per
  distinct path; the merge is tracked per occurrence, so removing a file
  from every branch is detected as a removal, never hidden by hash
  matching. Branches may be plain repos, crosses (each constituent repo
  its own directory, every file once per cross combination), or nested
  unions; a cross's immediate branches must expose distinct namespaces,
  and a cross of unions with the same alias is rejected at creation.
  A union inside a cross resolves its branches' heads independently (two
  branches of one repo stay distinct) and the cross's other legs resolve
  to their branch heads at job-creation time.
- **Join and group inputs**: a join pairs files across repositories by a
  captured glob group (`JoinOn` selects it, e.g. `$1` or `$1$3`): a datum
  exists for every key present in all members, containing one file per
  member; an outer member's unmatched keys each form a datum carrying only
  that member's file, with the absent members' directories unexposed. A
  group collects every file sharing a `GroupBy` capture value across all
  members into one datum (union, never a cross product), and a group whose
  members carry join-ons joins first then groups the whole pairs.
- **Lazy inputs**: the lazy flag is part of the input spec and is recorded
  on every job's input snapshot, through output-repo hops; lazy jobs
  complete even when some input files go unread. The glob `/` selects the
  whole commit as one datum. Output upload rejects special files (pipes,
  sockets, devices); a transform that emits one fails the job promptly
  instead of hanging the scan.
- **Cron inputs**: an input with a schedule (`@every <duration>`) ticks on
  its own clock: each tick commits a file named by the tick time (UTC
  RFC3339, a legal path) to the input's auto-created repository (named
  after the pipeline and the input), triggering the pipeline and its
  downstream. Overwrite mode tombstones the previous tick so the branch
  holds exactly one tick file; crosses of cron and regular inputs run when
  both are available. `TriggerCron` creates the tick immediately on every
  cron input of the pipeline, and scheduled ticks keep flowing around it.
  Rapid spec updates never restart the ticker, so the cadence survives with
  no bursts or stalls.
- **Size triggers**: an input with a `Trigger` accumulates the bytes newly
  committed to its watched branch (durably, via a ledger file, so an
  interruption neither loses nor double-counts), and every completed
  threshold unit commits the accumulated view to the input's dedicated
  accumulation branch, derived from the pipeline and the input's position
  and reused across updates so state is never orphaned; the pipeline runs
  on that branch. One oversized commit fires once per threshold unit,
  accumulation resets after firing, and triggers compose across a DAG.
- **Git inputs**: an input with a `git` field points at an external
  repository (URL + tracked branch, default `master`): the daemon mirrors
  it into its own repo, and `POST /api/v1/git/push` commits the pushed
  revision into that repository and triggers the pipeline. Pushes to any
  other branch are ignored entirely. Git inputs need no repo or glob and
  share a single namespace (two git inputs with the same derived name are
  rejected). A revision is normally delivered as its full working tree,
  but an edit can be delivered as a delta instead:
  `POST /api/v1/git/delta` with the changed files' full contents plus the
  deleted paths: the daemon applies the edit onto the repository's
  existing tree as one new commit (unchanged paths untouched, resolved
  through ancestry) and re-triggers exactly like a push. A delta
  optionally names the external revision it was made against (`base`);
  when set it must equal the revision recorded at the mapped head
  (`.git/HEAD`) or the delta produces no commit and fails the bound
  pipelines with a reason naming both revisions; a later delta with the
  matching base recovers. A delta onto a repository with no head yet
  bootstraps a partial revision when no base is set. The `patch` verb
  closes the edit loop from a real checkout: `sandman patch [dir]`
  computes the worktree's changed/new/deleted paths against a base
  (default HEAD: uncommitted edits, constant base for agent loops) and
  delivers them as the delta, without staging, committing, or pushing
  anything. The delta receiver keeps sandman's git inputs
  credential-free: edits arrive as patches against the mirror, never as
  credentials or clones.
- **Spouts**: a pipeline with no input whose transform runs in the
  background, committing each data-bearing cycle to its own output branch
  (accumulating or replacing per the overwrite option) and its marker
  directory to a separate markers branch. Every spout commit records its
  pipeline's specification commit as provenance, so updates start
  observable provenance epochs and a spec commit's subvenants are its spout
  output plus the downstream output; the marker directory is per-pipeline,
  so a plain update continues the marker while a reprocess update resets
  it. The job settles when the transform's loop ends; a stop, update, or
  delete kills it. Deleting the spout's head commit does not stop it,
  downstream pipelines consume its output normally, a spout with a
  declared input is rejected, and a marker name with glob metacharacters is
  rejected.
- **Context packs**: a pipeline may opt into a preflight gate with
  `requires`: `{"pack": "repo@branch", "path": "context", "subject":
  "example"}` reads the pack from that branch's head at dispatch,
  evaluates the subject, and refuses to run the job unless every
  applicable requirement is satisfied. A refusal is recorded on the job
  (`failure`, reason `context requirement not satisfied: ...`), writes no
  output commit, and leaves the pipeline running so the next input or a
  corrected pack is evaluated afresh. Pipelines without `requires` are
  unaffected. See [context-packs.md](context-packs.md#pipeline-preflight-requires).

## Service pipelines

A pipeline with a `service` block runs its transform as one long-lived
process instead of a batch: the process listens on an **internal port**
(the declared `internalPort`) and the daemon binds an **external port**
on the control-plane host (`externalPort`) and proxies it to the process
wherever it runs, locally or on a placed execution host through the
worker's service endpoints. Clients only ever need the control-plane
host's address. New input revisions are re-materialized into the served
directory without restarting the process. The proxy endpoint carries the
pipeline's annotations (the user's own plus a system `pipelineName`
annotation), and `GET /api/v1/services` / `/services/{name}` inspect the
running services. A service pipeline is a microservice whose data is a
versioned repo.

## Egress

`transform.egress` (or the pipeline's egress field) names an external
output destination the job's finished output is copied to **after** the
output commit succeeds: `file://<dir>` materializes the output files into
the directory, replacing its previous contents. Any other scheme is
refused at provisioning. A failed egress write settles the job as a failure
with an egress-related reason even though the output commit itself
succeeded; output success alone cannot make the job successful when the
destination could not be written.

## Customization

A transform may carry a `podSpec` (a JSON document in the sandman
vocabulary) and/or a `podPatch` (an RFC 6902 modification list applied to
the document in order); both are validated as JSON at creation, and
malformed customization fails pipeline creation. The vocabulary:

```json
{
  "env": {"NAME": "value"},
  "volumes": {
    "<name>": {"hostPath": "/host/path"},
    "<other>": {"emptyDir": true}
  },
  "workdir": "/sandman/out"
}
```

Volumes mount at `/sandman/volumes/<name>` inside the environment, so user
code reaches them at a stable path. Every execution participant, including
each datum's container on a placed worker, is provisioned from the
customized document.
