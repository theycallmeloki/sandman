# Job lifecycle extraction inventory (`jobs.go`)

Status: G9.1 analysis report only (inventory and extraction map; no code,
tests, or other documents are changed by this report). Worktree:
`/tmp/sandman-fifth-g3`, detached at `dc4f2fb`. Scan date: 2026-12-23.
Analysis scope: `jobs.go` (2,873 lines) and its direct collaborators at this
commit. Line numbers refer to this worktree and will shift as extraction
batches land.

Related current documents:
[lifecycle-models.md](../architecture/lifecycle-models.md) (job execution and
historical-execution state machines),
[correctness-invariants.md](../architecture/correctness-invariants.md)
(persistence, disposition, assessment, and recovery contracts),
[persistence-classification.md](../architecture/persistence-classification.md)
(authoritative versus derived writes),
[architecture-runjob.md](../architecture/architecture-runjob.md) (execution
orchestration boundary), and
[state-ownership.md](../operations/state-ownership.md) /
[recovery-indexes.md](../operations/recovery-indexes.md) (state roots and
rebuildable projections).

## 1. Scope, method, and raw footprint

`jobs.go` is package `main` and contains **98 functions, 7 types, 1 constant,
and 1 variable** across 2,873 lines. Its header comment still describes the
earlier three-file split (`pipeline.go` spec/CRUD, `jobs.go` lifecycle,
`execute.go` execution backend); those files have since grown adjacent
responsibilities, and `jobs.go` now also contains pipeline state mutation
helpers, metadata/reset administration, and commit-graph deletion.

Method: declaration ranges were derived with line-oriented scans of
`jobs.go`; callers were mapped with repository-wide symbol searches, split
between non-test Go files and tests; durable paths and schemas were checked
against `internal/stateinventory/registry.go`, `internal/jobs`,
`internal/execution`, `internal/scheduler`, `job_index.go`,
`quality_hook.go`, `revision_assessment.go`, `producer_disposition.go`,
`artifacts.go`, `events.go`, `provenance_index.go`, and `logs.go`.

Already extracted or adjacent owners that jobs code calls or duplicates:

- `internal/jobs` owns terminal state vocabulary, the `Recorder` transitions,
  settlement ordering, and terminal output publication
  (`record.go`, `settlement.go`, `output.go`).
- `internal/execution` owns immutable execution-plan/request materialization,
  bindings validation, and input-leaf resolution (`plan*.go`, `request.go`).
- `internal/scheduler` owns exact-input keys, active/output/subscriber
  indexes (`scheduler.go`, `subscribers.go`).
- `execute.go` and `runjob_orchestration.go` own the ordered `runJob`
  collaborator flow; `jobs.go` still owns the live handle, gate, cancellation,
  and persistence it calls.
- `publication.go` owns the shared commit/publication primitive and durable
  delivery ledger; `jobs.go` supplies trigger dispatch body, repo locks,
  linear finish, and some delivery-facing helpers.
- `pipeline.go` owns pipeline persistence and spawn; `jobs.go` still owns
  `loadPipeline`, `persistPipeline`, and pipeline state mutators used by
  pipeline/git/worker paths.
- `logs.go` owns `loadJobRec` (the `job.json` reader) even though
  `decodeJobRec` and the record schema are in `jobs.go`.
- `execution_plan.go` owns `newJobRecForMode` (the production job creator);
  `jobs.go`'s `newJobRec` is only a compact wrapper used by tests and the
  lifecycle model boundary.

## 2. Responsibility map and declaration inventory

Line ranges below are ranges in `jobs.go` at `dc4f2fb`. "Callers" lists
non-test production callers unless marked otherwise; test references are in
section 7.

### 2.1 Record schema, input bindings, and request projection (36-257)

Declarations: `datumRef` alias (`store.DatumRef`); `jobRec` struct;
`inputBindingsVersion`; `inputBinding` alias (`execution.Binding`);
`inputLeaves`; `bindingLabel`; `bindInputs`; `jobExecutionRequest`.

`jobRec` is the persisted job record. Its JSON fields group into identity and
lineage (`id`, `pipeline`, `version`, `specCommit`, `transform`, `input`,
`inputCommits`, `inputBindings`, `inputBindingVersion`, `replay*`,
`backfill*`, `manual`, `delivery`), execution/status timestamps and control
(`state`, `reason`, `started`, `executionStarted`, `finished`, phase
timestamps, `timedOut`, `timeout`, `quota`, `diskPressure`, `image`,
`imageDigest`, `worker*`), and terminal evidence (`outputCommit`,
`statsCommit`, `datums`, `datumIds`, `datumStates`, counters, `datumResults`,
`executionPlan*`, `executionIdentity`, `sideEffects`, `placementDecision`,
`quality*`, `outcome`, `manifest`, `attempts`, `artifactDeclarations`,
`usage`, `assessment*`, `disposition*`). Two builder-only fields
(`assessmentDeferred`, `manifestFromDurableOnly`) are never serialized.
`imageDigest` intentionally has no `omitempty` so unknown is explicit JSON
`null`; most other optional fields are omitted for legacy compatibility.
There is no top-level `schemaVersion` field on `job.json`; readers tolerate
absent fields (`InputBindingVersion == 0` legacy request path, absent plan,
absent outcome). `jobExecutionRequest` uses the persisted execution plan when
present and otherwise falls back to legacy `Input`/`InputCommits`/bindings.

Callers: input aliases/helpers are consumed by `api_dataset.go`,
`api_promote_plan.go`, `explain.go`, `manifest.go`, `execution_plan.go`,
`zero_datum.go`, and `replay.go`; `jobExecutionRequest` by
`placement_score.go` and `runjob_orchestration.go`; `jobRec` is referenced
across roughly 256 production lines in more than 30 files.

### 2.2 Outcome derivation, wire projection, and clone helpers (262-493)

Declarations: `cloneJobOutcome`; `executionOutcome`; `dataQualityOutcome`;
`publicationOutcomeDefault`; `finalizeJobOutcome`;
`setJobPublicationOutcome`; `(*jobRec).job`; `cloneJobTimeout`;
`cloneDiskPressureDecision`; `cloneJobQuotaDecision`.

These functions derive the three independent terminal outcome dimensions
(execution, data-quality, publication/lifecycle), preserve explicit
publication evidence recorded by the orchestrator, map legacy terminal records
to an outcome on read without mutating the persisted record, and produce the
wire `client.Job` projection with defensive copies. `setJobPublicationOutcome`
is the orchestrator's pre-settlement publication decision; `finalizeJobOutcome`
is idempotent and refreshes dimensions before persistence.

Callers: `finalizeJobOutcome` is called by `saveJob`, `producer_disposition.go`,
`provenance_index.go`, `revision_assessment.go`, and outcome tests;
`setJobPublicationOutcome` by `runjob_orchestration.go`;
`executionOutcome`/`dataQualityOutcome`/`publicationOutcomeDefault` by
`producer_disposition.go`, `provenance_index.go`, and
`revision_assessment.go`; `cloneJobOutcome` by `manifest.go` and
`producer_disposition.go`; `job()` is the common read projection used by
listing/inspection/explain/pipeline code; timeout/disk/quota clones are
currently job-local helpers consumed by `job()` and tests.

### 2.3 Authoritative persistence and pipeline persistence wrapper (494-673)

Declarations: `saveJob`; `persistJob`; `persistPipeline`;
`recordPersistenceFailure`.

`saveJob` is the single durable job-record writer and the highest-risk
boundary in the file. Ordered responsibilities:

1. Validate a present execution plan and its identity hash before deriving
   manifest/record bytes; reject a hash without a plan or a mismatch.
2. Stamp the job's output commit onto `DatumResults` entries that lack one.
3. For terminal states: call `finalizeJobOutcome`; assign the immutable
   manifest once (`buildJobManifest`); compute/accumulate usage once; capture
   declared artifacts (before assessment so its digest anchors them); ensure
   the immutable revision assessment; ensure the immutable producer
   disposition before terminal visibility.
4. Serialize and atomically write `<state>/jobs/<id>/job.json.tmp` then rename
   to `job.json`.
5. Mirror activity into output/active indexes and the job index; refresh
   reverse provenance when terminal or output link moved; emit one durable job
   lifecycle event; signal `stateChanged`; retry artifact capture best effort.
6. On write failure, record metadata write failure except for isolated
   historical executions.

`persistJob` wraps `saveJob` for callers that cannot propagate errors: it
records a durable pipeline failure via `recordPersistenceFailure` (outside
`pipelineRecMu`), emits the terminal notification only on success.
`persistPipeline` wraps pipeline record saving and logs/records metadata
failure. `recordPersistenceFailure` marks the owning non-stopped pipeline
failed under `pipelineRecMu`; it must not be called while holding that lock.

Callers: `saveJob` by `api_manifest.go`, `api_promote_rollback.go`,
`artifacts.go`, `backfill_exec.go`, `execute.go`, `pipeline.go`,
`publication.go`, `replay.go`, `runjob_orchestration.go`; `persistJob` by
`execute.go`, `pipeline.go`, `runjob_orchestration.go`, `service.go`,
`spout.go` (and referenced in `internal/jobs/settlement.go` comments);
`persistPipeline` by `pipeline.go`; `recordPersistenceFailure` only by
`persistJob`.

### 2.4 Read, listing, inspection, and progress (674-842)

Declarations: `listJobs`; `requirePipeline`; `listJobsFiltered`; `inspectJob`;
`jobProgress`.

`listJobsFiltered` delegates to the durable job-index query path
(`queryJobs`), validates pipeline existence through `requirePipeline`, and
supports pipeline, output-commit, inclusive state, history depth, and input
commit filters. `inspectJob` resolves by job id or output commit, attaches
live `workers.json` telemetry, live `jobProgress` derived from datum states
and dedup, durable quality sidecar evidence, assessment summary, and
terminal disposition summary. `jobProgress` counts terminal datums from
record states/dedup, running datums from worker telemetry, and remaining
queued.

Callers: `listJobs` by `api_usage.go`, `manifest.go`, `replay.go` and tests;
`requirePipeline` by `job_query.go`, `logs.go`, `mcp.go`;
`listJobsFiltered` by `dag.go`, `mcp.go` and query/index tests;
`inspectJob` by `api.go`, `api_quality.go`, `identity.go`, `logs.go`,
`mcp.go`, `pipeline.go`, `wait.go`; `jobProgress` by `explain.go`.

### 2.5 Startup recovery, respawn, and output/job lookup (843-1079)

Declarations: `markStaleJobsFailed`; `reconcileManagedOutputCommits`;
`respawnBackgroundJobs`; `mustListJobs`; `jobByOutput`; `outputJobs`;
`observeOutputJob`; `rebuildOutputJobIndex`; `propagatedFailure`.

`markStaleJobsFailed` rebuilds active and output indexes from durable records,
marks every queued/running job failed with the restart reason through the
recorder while preserving request/evidence fields, returns standby pipelines
from running to standby, then runs managed-output commit reconciliation.
`reconcileManagedOutputCommits` is idempotent startup recovery for terminal
jobs whose managed output commit was left open: suppressed/quarantined commits
are abandoned, retained partial output is uploaded/marked retained, missing
dispositions are converged when anchored or when the commit is open, and
published/user commits are untouched. `respawnBackgroundJobs` starts running
spout/service pipelines after restart; stopped and standby pipelines stay
down. `mustListJobs` is the tolerant listing wrapper. `jobByOutput` resolves a
producing job from the output index only (never a history scan), deterministically
choosing the smallest job id for duplicates. `propagatedFailure` resolves the
first failed producer in the frozen request commit order.

Callers: `markStaleJobsFailed` by `daemon.go` (`markStaleJobsFailed` is also a
lifecycle model boundary; tests call it directly); `reconcileManagedOutputCommits`
by `markStaleJobsFailed`; `respawnBackgroundJobs` by `recovery.go`;
`mustListJobs` by `pipeline.go`, `recovery.go`, `wait.go` and many tests;
`jobByOutput` by `explain.go`; `outputJobs` by `api_dataset.go`,
`manifest.go`, `pipeline.go`, `provenance_index.go`, `runtime_state.go`;
`observeOutputJob`/`rebuildOutputJobIndex` only by `jobs.go` itself and tests;
`propagatedFailure` by `api_promote_rollback.go` and tests.

### 2.6 Job creation, decode, and execution-request helpers (1080-1165)

Declarations: `newJobID`; `jobImageRef`; `jobExecutionImage`; `decodeJobRec`;
`newJobRec`; `requestBindings`; `requestHeads`.

`newJobID` delegates to `newID(node, "")` preserving the historical
`<node>-<hex>` form. `jobImageRef` returns the declared transform image
verbatim (empty means backend default and is not invented on the record);
`jobExecutionImage` resolves the execution image default to `alpine`.
`decodeJobRec` unmarshals and validates a persisted execution plan.
`newJobRec` wraps `newJobRecForMode` for normal mode; the real mode-aware
creator lives in `execution_plan.go`. `requestBindings` and `requestHeads`
delegate frozen request resolution to `internal/execution`.

Callers: `newJobID` by `api_promote_rollback.go`, `backfill_exec.go`,
`pipeline.go`, `replay.go`, `service.go`, `spout.go`; `jobImageRef` by
`execution_plan.go`; `jobExecutionImage` by `backfill_frozen.go`, `execute.go`,
`spout.go`; `decodeJobRec` by `api_promote_plan.go`, `explain.go`, `logs.go`;
`newJobRec` only by tests and the lifecycle model boundary;
`requestBindings` by `api_dataset.go`, `explain.go`, `manifest.go`,
`replay.go`; `requestHeads` by `api_promote_rollback.go`, `replay.go`.

### 2.7 Commit revision, trigger dispatch, and pairing (1166-1522)

Declarations: `commitRevision`; `triggerForCommit`; `notifyCommitBody`;
`finishedHead`; `pairHeads`; `pairHeadsForCommit`; `pipelineConsumes`;
`inputConsumesRepo`.

`commitRevision` wraps `publishCommit` for write-and-finish-then-notify commit
callers. `triggerForCommit` hands the commit to the durable delivery ledger
(`notifyCommit`), making duplicate delivery idempotent. `notifyCommitBody`
runs one durable delivery: accumulates size triggers, reconciles durable job
records into the subscriber ledger, resolves candidate subscribers from the
subscriber index plus unresolved ledger entries, skips services/stopped/
unavailable/non-consuming pipelines with durable skip reasons, freezes heads
with `pairHeadsForCommit`, performs the duplicate-pairing and cross-consistency
checks atomically under `triggerMu`, creates and saves the queued job, marks
the subscriber delivered immediately after durable job creation, resolves the
frozen request heads, computes propagated failure, and spawns the job.
`finishedHead` returns a finished branch head or zero commit. `pairHeads` and
`pairHeadsForCommit` walk nested input leaves and anchor the triggering commit
on its leaf. `pipelineConsumes`/`inputConsumesRepo` test input subscriptions
recursively.

Callers: `commitRevision` by `cron.go`, `git.go`, `spout.go` and tests;
`triggerForCommit` by `api.go`, `git.go`, `recovery.go`, `trigger.go` and
tests; `notifyCommitBody` only by `publication.go` (`consumeCommitDelivery`,
under the delivery claim, not under publication branch/repo locks);
`pairHeads` by `pipeline.go`, `recovery.go` and tests; `pairHeadsForCommit`
by `api_promote_rollback.go` and tests; `pipelineConsumes` by
`api_promote_rollback.go`, `wait.go`; `inputConsumesRepo` by `git.go`,
`pipeline.go`; `finishedHead` job-local only.

### 2.8 Active-job index, cross pairing, and provenance walk (1523-1621)

Declarations: `activeJobKey` alias; `makeActiveJobKey`; `activeJobs`;
`observeActiveJob`; `rebuildActiveJobIndex`; `hasRunningJobWithInputs`;
`crossPairingConsistent`; `provenanceOf`.

These are thin daemon wrappers around `internal/scheduler.ActiveIndex` plus
cross-pairing consistency and recursive provenance expansion. An active job
claims only queued/running keys; terminal saves release the key. Cross pairing
requires every source branch reached through provenance to appear at one
revision across the paired heads. `provenanceOf` expands a commit through
producing job inputs; `crossPairingConsistent` uses it to defer incoherent
pairings.

Callers: `activeJobs` by `pipeline.go` and index tests; `makeActiveJobKey` by
`recovery.go`; `observeActiveJob`/`rebuildActiveJobIndex` by `jobs.go` and
tests; `hasRunningJobWithInputs` by `api_promote_rollback.go` and tests;
`crossPairingConsistent` by `api_promote_rollback.go`; `provenanceOf`
job-local only.

### 2.9 Live execution handle, deadlines, containers, and registry (1622-1873)

Declarations: `runningJob` type; methods `setDeadline`, `context`,
`cancelContext`, `deadlineAtTime`, `markTimedOut`, `markPhaseTimedOut`,
`signalCancelled`, `timeoutEvidence`, `registerContainer`,
`unregisterContainer`, `containerNames`; daemon methods `registerRunning`,
`unregisterRunning`, `setJobExec`.

`runningJob` is the live handle on one in-flight job: owning pipeline,
cancellation flag/channel, started/done flags, optional live `jobExec`,
registered container names, whole-job/phase deadline evidence, and shared
execution context. Methods coordinate deadline arming/expiry, phase-timeout
evidence, cancellation signaling, container tracking, and timeout evidence
copying. `registerRunning` creates the handle and base cancellable context
and inserts it into `d.running` under `jobsMu`; `unregisterRunning` deletes it
and closes `done`; `setJobExec` attaches the live execution context under
`jobsMu` if the handle still exists.

Callers: all methods are used by `runjob_orchestration.go`; container
registration by `datum_engine.go`, `service.go`, `spout.go`;
`markTimedOut` by `datum_engine.go` and `runjob_orchestration.go`;
`deadlineAtTime` by `datum_engine.go`; `registerRunning` by `pipeline.go`,
`service.go`, `spout.go`; `unregisterRunning` and `setJobExec` by
`runjob_orchestration.go`, `service.go`, `spout.go`. Direct field access to
`cancelCh`, `cancelled`, `timedOut`, `started`, and `done` occurs across the
orchestrator, worker datum engine, service, spout, shutdown, and drain paths.
This coupling is the main reason the live handle should not move into an
internal package in the first three extraction batches.

### 2.10 Pipeline state mutation helpers (1894-1989)

Declarations: `markPipelineFailed`; `markPipelineCrashed`; `markPipelineRunning`;
`recordPipelineQuality`; `clearPipelineFailure`.

These are pipeline-record transitions serialized by `pipelineRecMu`. They
mutate state/reason or last-quality on non-stopped pipeline records through
`persistPipeline`; they do not belong to job lifecycle and are misfiled in
`jobs.go`. `clearPipelineFailure` is prefix-scoped recovery (for example a
transient git-clone failure) and returns whether the clear was durable.

Callers: `markPipelineFailed` by `git.go` and `runjob_orchestration.go`;
`markPipelineCrashed` by `datum_engine.go`, `runjob_orchestration.go`,
`service.go`; `markPipelineRunning` by `runjob_orchestration.go`, `service.go`;
`recordPipelineQuality` by `runjob_orchestration.go`; `clearPipelineFailure`
by `git.go`.

### 2.11 Per-pipeline gate, repo lock, linear finish, provenance (1990-2184)

Declarations: `jobGate`/`jobGateNode` types; `jobGate` accessor;
`(*jobGate).enter`; `remove`; `release`; `repoLock`; `finishLinear`;
`provenanceFor`.

`jobGate` is a FIFO per-pipeline slot queue: one job runs at a time, the slot
passes to the oldest waiter, queued cancellation unlinks without dropping a
simultaneously handed slot, and a cancel racing hand-off declines the slot.
`repoLock` returns a per-repo mutex from runtime state. `finishLinear` closes an
output commit onto the branch's current head, re-parenting if needed and
retrying bounded stale-head conflicts. `provenanceFor` expands a job's input
commits transitively through commit provenance for output finalization.

Callers: `jobGate` by `runjob_orchestration.go` (adapter), `service.go`,
`spout.go` and gate tests; `repoLock` by `datum_api.go` and `publication.go`;
`finishLinear` only by `publication.go`; `provenanceFor` by `execute.go`,
`runjob_orchestration.go`, and `settlePanicJob`.

### 2.12 Cancellation and deletion (1874-1893, 2185-2347)

Declarations: `cancelPipelineJobs`; `cancelAllRunningJobs`;
`countRunningJobs`; `cancelJob`; `cancelJobNoWait`; `waitJobsSettled`;
`cancelSettleBudget`; `deleteJob`.

`cancelJobNoWait` is the cancellation authority: it marks a live handle
cancelled, signals its channel/context, returns early for a queued job (which
settles killed at the gate), and otherwise starts a bounded (~30s, 250ms
interval) kill loop over registered containers. `cancelJob` waits on `done`
with a 30s timeout. Batched callers use `cancelJobNoWait` plus
`waitJobsSettled` with one shared `cancelSettleBudget` (30s, test-overridable).
`cancelPipelineJobs` cancels all jobs of one pipeline; `cancelAllRunningJobs`
does the same fleet-wide (currently only test callers, verify before
removing); `countRunningJobs` reports registry size for shutdown/drain.
`deleteJob` inspects, waits for cancellation, guards/persists the producer
disposition before deletion, removes logs/job directory/artifacts/index
entries, removes active/output index entries, and updates provenance; queued
jobs must not be resurrected by a settling goroutine after directory removal.

Callers: `cancelPipelineJobs` by `pipeline.go` and `transaction_host.go`;
`cancelJob` by `api.go`, `mcp.go`; `cancelJobNoWait` by `shutdown.go`,
`worker_drain.go` (also `jobs.go` batches and lifecycle model reference);
`countRunningJobs` by `daemon.go` and `shutdown.go`; `waitJobsSettled` only by
`shutdown.go` and `jobs.go`; `deleteJob` by `api.go`; `cancelAllRunningJobs`
only by tests (`cancel_test.go`, `document_intelligence_reference_test.go`,
`mcp_test.go`).

### 2.13 Metadata, reset, pipeline load, env, and commit enumeration (2348-2603)

Declarations: `checkMetadata`; `reset`; `loadPipeline`; `jobEnv`;
`failedDatumReason`; `resolveCommitRef`; `allCommitRecs`; `repoCommitRecs`.

`checkMetadata` validates JSON for pipeline records, job records, and
producer-disposition files, tolerating missing but not corrupt records.
`reset` aborts on corrupt metadata, stops cron tickers, cancels running jobs,
wipes all state roots except `ResetPreserve` entries from `internal/stateinventory`,
recreates repos, clears in-memory/index projections, and recreates the internal
`spec` repo. `loadPipeline` reads a pipeline record and attaches separately
stored pipeline usage. `jobEnv` builds the job environment including reserved
names and transform env without shadowing. `failedDatumReason` summarizes
failed datums (bounded to 4,000 trailing characters). `resolveCommitRef`
resolves commit IDs or `repo@branch`/`repo@commit`. `allCommitRecs` enumerates
every repository commit record including internal `spec`; `repoCommitRecs`
reads one repo's commit directory.

Callers: `checkMetadata` by `api.go` (and `reset`); `reset` by `api.go`;
`loadPipeline` widely across API/backfill/explain/pipeline/trigger/worker paths;
`jobEnv` by `runjob_orchestration.go`; `failedDatumReason` by
`runjob_orchestration.go`; `resolveCommitRef` by `internal/cli` (same-named CLI
helper is separate) and `deleteCommit`; `allCommitRecs` by `api.go`, `mcp.go`,
`producer_disposition.go`; `repoCommitRecs` by `transaction.go` and
`allCommitRecs`.

### 2.14 Commit graph deletion (2604-2820)

Declaration: `deleteCommit`.

`deleteCommit` removes a commit and every transitively derived commit/job:
builds the deletion closure from job inputs (one job listing rather than
per-hop scans), cancels affected in-flight jobs concurrently and waits under
the shared budget, guards producer dispositions before removing any job
record, removes affected job dirs/artifacts/logs/index entries/active and
output index links, captures branch-head and parent repairs before records
are removed, removes commit records and disposition directories, relinks
surviving parents/heads (including internal `spec` refs), updates provenance
keys, and returns joined authoritative repair errors. It does not trigger
pipelines for surviving revisions.

Callers: `api.go`, `mcp.go`, `transaction_host.go` and deletion tests.

### 2.15 Panic wedge-breaker (2821-2873)

Declaration: `settlePanicJob`.

Reads a persisted job record, marks running/queued panic victims failed via
the recorder, and best-effort closes any opened output commit empty through
the publication primitive (suppressed, non-notifying) in a bounded 2-second
goroutine. It is intentionally lock-free so a panic while a repo lock is held
cannot wedge settlement.

Callers: `pipeline.go` panic guard and `settle_test.go`; it is also a
lifecycle model boundary.

## 3. State-transition writers and ownership

- **Creation (`queued`)** is written by `newJobRecForMode` in
  `execution_plan.go`, then saved by trigger dispatch (`notifyCommitBody`),
  manual run (`pipeline.go`), replay (`replay.go`), backfill
  (`backfill_exec.go`), rollback restore (`api_promote_rollback.go`), or
  service/spout paths. `saveJob` is the only durable writer.
- **Queued to running** is transitioned in `runjob_orchestration.go` (and
  `service.go`/`spout.go`) after winning the per-pipeline gate; `jobs.go`
  supplies the gate and live registry but does not write the running record
  itself.
- **Terminal transitions** (`success`, `failure`, `killed`) are written by
  `internal/jobs.Recorder` / `Settlement` through `jobRecorder` or
  `saveJobRecorder` in `execute.go`. `jobs.go` writes `failure` on restart
  (`markStaleJobsFailed`) and panic (`settlePanicJob`). `skipped` is in the
  terminal vocabulary but has no production job-record writer (documented in
  `lifecycle-models.go`).
- **Cancellation** marks the live handle and kills containers in `jobs.go`;
  the actual killed record is settled by the orchestration/settlement path at
  the gate or terminal settlement. A queued job settles killed after the gate
  releases/cancels it.
- **Outcome dimensions** are finalized on terminal save and derived read-only
  for legacy records; assessment and disposition anchors are assigned once at
  terminal settlement before the record becomes visible.
- **Historical executions** isolate health/pipeline side effects: `saveJob`
  and `persistJob` checks `jobIsHistoricalRec`; historical failure writes do
  not mutate live pipeline records or pipeline usage.

## 4. On-disk formats and metadata families

All paths are under `<state>` (`daemon.state`). Jobs code writes or reads
these families directly or through collaborators invoked in `saveJob` /
`deleteJob` / `deleteCommit` / `reset`.

| Family | Path / format | Role in `jobs.go` and lifecycle | Authority / recovery |
| --- | --- | --- | --- |
| Job record | `jobs/<id>/job.json`, JSON `jobRec`, atomic tmp+rename | Created/updated by `saveJob`; read by `inspectJob`, recovery, panic settle; removed by `deleteJob`/`deleteCommit` | Authoritative; versioned field compatibility (no top-level schema version; `inputBindingVersion`, execution-plan hash, outcome schema). Restored from backup; never age-pruned by scratch retention. |
| Job scratch/telemetry | `jobs/<id>/{workers.json,out,in,view,datum,tmp,serve,volumes,secrets}` | `workers.json` read by `inspectJob`; `out` read by retained-output recovery; `deleteJob` removes whole dir; secrets excluded from backup | `workers.json` best-effort live telemetry; scratch is rebuildable; `job.json` authoritative; `secrets` excluded and not backed up. |
| Job summary index | `indexes/jobs.jsonl` (`sandman.job.index` v1, checksummed put/delete lines) | Updated by `saveJob` (`observeJobIndex`), `deleteJob`, `deleteCommit`, `reset`; queried by `listJobsFiltered` and `mustListJobs` | Rebuildable projection from job records; write failure invalidates index and never fails authoritative save. |
| Quality sidecar | `jobs/<id>/quality.json` via `quality.ReportPath` | Written by quality hook; read by `inspectJob`/`api_quality`/provenance; anchored by `QualityContract` on record | Authoritative evidence sidecar with explicit unavailable/corrupt handling; never fabricated as passed. |
| Revision assessment | `assessments/<jobId>.json` immutable, schema v1 with hash | Ensured by `saveJob` before terminal visibility; anchored by `assessmentId`/`assessmentHash`; summary read by `inspectJob` | Authoritative write-once audit evidence; survives backup/restore/reset policy; never rewritten. |
| Producer disposition | `dispositions/<outputCommit>/job-<jobId>.json` (and other producer kinds) immutable, sealed hash | Ensured before terminal record visibility and guarded before `deleteJob`/`deleteCommit`; startup `reconcileManagedOutputCommits` converges missing/open cases | Authoritative write-once; outlives job records; `reset` wipes; backup includes. |
| Artifacts | `artifacts/<jobId>/manifest.json` and `blobs/<aa>/<digest>` | Captured by `saveJob` (`ensureJobArtifacts`); removed by `deleteJob`/`deleteCommit` | Independent durable artifact storage; cleanup failures are logged, not fail job save; scratch retention independent. |
| Logs | `logs/<id>.jsonl` (active + rotated chain) | Removed by `deleteJob`/`deleteCommit`; `logs.go` reads job record to resolve logs | Best-effort/retention-managed; live/non-terminal logs protected; deleted with job record. |
| Lifecycle events | `events/` durable event log | `saveJob` emits idempotent job lifecycle events after durable record write; event keys `job:<id>:<state>` | Observation only; append failure logged, never rolls back job write; emitted for queued/running/terminal states. |
| Reverse provenance | `indexes/provenance.jsonl` (`sandman.provenance.index` v1) | `saveJob` refreshes on terminal/output link move; `deleteJob`/`deleteCommit` refresh deleted keys; reset clears | Derived projection; rebuildable from job/commit evidence; write failures do not fail authoritative records. |
| Pipeline usage | `pipelines/usage/<name>.json` | `saveJob` accumulates terminal live job usage once | Derived usage attribution; separate file avoids pipeline head-record races; historical jobs isolated. |
| Commit deliveries | `deliveries/<repo>/<branch>/<commit>.json` (via `publication.go` / `internal/publication`) | `notifyCommitBody` updates subscriber ledger through `saveDelivery`; job records carry `delivery` key for crash-safe dedup | Authoritative delivery journal; errors are returned/joined so failed subscribers remain retryable. |
| Pipeline records | `pipelines/<name>.json` | Mutated by `modifyPipeline` helpers in `jobs.go`; loaded by `loadPipeline` | Authoritative; `pipelineRecMu` serializes load-modify-save; `reset` wipes. |
| Commit graph | `<repo>/commits/*.json` and `<repo>/refs/*` (store) | `finishLinear`, `commitRevision`, `deleteCommit` mutate via store; `allCommitRecs`/`repoCommitRecs` enumerate | Authoritative commit/ref records; repair errors collected by `deleteCommit`; not-found idempotent. |

Backup/restore and migration registration for these roots lives in
`internal/stateinventory` and `internal/migrations`; jobs code must preserve
the capture/restore/exclude rules (notably `jobs/*/secrets` exclusion and
jobs-filtered backup capture).

## 5. Lock and concurrency invariants

1. **Atomic durable record:** `job.json` writes go through a per-job temp file
   and rename so concurrent readers never see a torn record. `saveJob` has no
   global write mutex; mutation safety relies on ownership (one execution
   goroutine per live record plus idempotent terminal Recorder guards) and on
   index/lifecycle observers being concurrency-safe. Preserve the write order:
   plan validation -> terminal sidecars (manifest/usage/artifacts/assessment/
   disposition) -> job.json -> in-memory indexes -> provenance -> event ->
   `stateChanged` signal -> post-write artifact retry.
2. **Registry (`jobsMu`):** `d.running` is guarded by `jobsMu`. A handle is
   registered before the job goroutine starts (`pipeline.go`, `service.go`,
   `spout.go`), so a cancel racing spawn always finds it. `unregisterRunning`
   deletes the map entry and closes `done`; `setJobExec` only attaches to a
   still-present handle. `runningJob` internal state is separately guarded:
   `cancelled`/`timedOut`/`started` atomics, `cancelCh` closed once through
   `cancelOnce`, `done` closed by unregister, context under `ctxMu`, deadline
   evidence under `deadlineMu`, containers under `containersMu`. Do not read
   or mutate these fields without the corresponding accessor/lock.
3. **Pipeline gate:** one gate per pipeline is created under `jobGatesMu`;
   `jobGate.mu` protects the FIFO head/tail/held state. Exactly one job of a
   pipeline runs at a time, in spawn order. `enter` must preserve the queued
   cancel race: if cancellation races the slot hand-off, the slot is passed on
   rather than dropped. `started` is set after hand-off; a cancel observed
   after hand-off makes the job decline the slot. Cancelling a queued job must
   not block or consume the running slot.
4. **Cancellation registry:** `cancelJobNoWait` treats the live handle as the
   authority even if the durable record is transiently unreadable. Batched
   cancels (`cancelPipelineJobs`, `cancelAllRunningJobs`, `deleteCommit`,
   shutdown/drain) use shared settle budgets, never sequential 30s waits. The
   kill loop retries because containers may not exist yet at cancellation
   instant; it must stop on `done`.
5. **Trigger atomicity (`triggerMu`):** `notifyCommitBody` holds `triggerMu`
   around the duplicate-pairing check (`hasRunningJobWithInputs`), cross
   consistency check, job creation (`newJobRecForMode`), and `saveJob`; it
   releases before request resolution, propagated failure resolution, and
   `spawnJob`. This lock is shared with `api_promote_rollback.go`, which
   follows the same pattern. Never hold `triggerMu` across publication,
   index, or delivery lock calls.
6. **Delivery consumption/publication ordering:** `consumeCommitDelivery`
   holds the per-delivery claim while calling `notifyCommitBody`; job creation
   is durable before marking the subscriber delivered, so a crash/retry skips
   already-notified pipelines from durable job records. `notifyCommitBody`
   appends ledger persistence errors to its returned error so unresolved
   subscribers stay retryable. Publication locks remain ordered per-commit ->
   per-repo (`repoLock`) -> per-branch -> store write mutex; repo/branch locks
   are released before notification, and job dispatch must not block under
   them.
7. **Pipeline record lock (`pipelineRecMu`):** serializes load-modify-save for
   pipeline records. Lock order is `standbyMu` before `pipelineRecMu`; no path
   takes the reverse. `recordPersistenceFailure` must not be called while
   holding `pipelineRecMu`; `persistJob` invokes it after `saveJob` returns.
   `pipeline.go` standby activation/settle and the `markPipeline*` helpers all
   follow this order.
8. **Index/projection safety:** active/output/subscriber indexes in
   `internal/scheduler` own their mutexes; `jobIndex` owns an RWMutex with
   secondary buckets and rebuild invalidation; provenance state is protected
   by its own rebuild mu/atomic hook state. `saveJob` observes active/output
   and job index before signaling `stateChanged`; a deleted job must remove
   active and output keys explicitly (queued deletion never writes a terminal
   record). Startup rebuilds active/output indexes before accepting triggers.
9. **Commit linearization:** `repoLock` serializes a repo's output write
   phase; `finishLinear` re-parents and retries on `store.ErrStaleHead` for a
   bounded 8 attempts; the pipeline's own jobs serialize on the same lock, so
   only external writers can trigger the retry. `deleteCommit` captures
   head/parent repairs before removing commit records and applies repairs
   under authoritative store operations; failures are joined and returned.
10. **Terminal immutability and settlement ordering:** terminal state is
    persisted before output publication; duplicate settlement is refused
    (`ErrAlreadyTerminal`); manifest/assessment/disposition are write-once;
    `finalizeJobOutcome` must not overwrite explicit publication evidence;
    `setJobPublicationOutcome` is the only orchestrator publication decision;
    `Persist` failure stops settlement and publication. `settlePanicJob`
    intentionally avoids locks and bounds its best-effort output close.
11. **Deletion ordering:** `deleteJob` cancels/waits before removing state and
    guards the producer disposition before any destructive removal. A settling
    goroutine must not recreate a removed queued job record. `deleteCommit`
    cancels affected jobs, waits, guards dispositions, then removes jobs/commits
    and repairs refs; `reset` refuses corrupt metadata, stops cron, cancels
    jobs, preserves `ResetPreserve` roots, and clears all projections.
12. **Startup ordering:** `daemon.go` calls `markStaleJobsFailed` before
    `runStartupRecovery`; `markStaleJobsFailed` rebuilds active/output indexes
    first, fails stale jobs, runs managed-output reconciliation, and
    `runStartupRecovery`'s `RestoreBackground` hook calls `respawnBackgroundJobs`.

## 6. Test map and coverage gaps

The repository has 210 root-level `*_test.go` files plus package tests; the
following are the direct lifecycle tests (function names are at `dc4f2fb`).
No full `./conformance` run is part of this analysis.

| Area | Representative tests |
| --- | --- |
| Record schema, input binding, request freeze | `adr_input_binding_test.go`, `input_binding_test.go`, `job_request_regression_test.go`, `execution_plan_routing_test.go`, `execution_plan_test.go`, `internal/execution/*_test.go` |
| Outcome/wire/manifest/artifacts | `outcome_dimensions_test.go`, `manifest_artifacts_test.go`, `api_contracts_test.go`, `assessment_surfaces_test.go`, `revision_assessment_matrix_test.go` |
| Persistence and failure injection | `persistence_errors_test.go`, `persistence_fault_suite_test.go`, `persistence_guard_test.go`, `publication_job_persistence_test.go`, `publication_durability_test.go`, `backup_properties_test.go` |
| Listing, inspection, query/index | `job_index_query_test.go`, `query_index_optimization_test.go`, `index_scaling_test.go`, `perf_optimization_test.go`, `duplicate_index_regression_test.go`, `provenance_index_test.go` |
| Trigger, pairing, delivery | `duplicate_index_regression_test.go`, `scheduler_pairing_regression_test.go`, `scheduler_provenance_test.go`, `publication_durability_test.go`, `input_binding_test.go`, `conformance/git_delta_test.go`, `conformance/rapid_pairing_conformance_test.go` |
| Runtime gate, deadlines, cancellation | `cancel_test.go`, `deadlines_test.go`, `phase_timeout_test.go`, `deadline_quality_regression_test.go`, `observability_test.go`, `spawn_test.go`, `worker_drain_lifecycle_test.go`, `shutdown_test.go`, `runtime_state_isolation_test.go`, `runjob_orchestration_test.go` |
| Startup recovery, stale jobs, panic | `commit_lifecycle_abandoned_test.go`, `crash_recovery_harness_test.go`, `recovery_journal_test.go`, `restore_boundary_test.go`, `settle_test.go`, `spawn_test.go`, `producer_disposition_lifecycle_test.go`, `producer_disposition_promotion_invariant_matrix_test.go` |
| Deletion, reset, metadata | `cancel_test.go` (`TestDeleteCommitClosureLinear`), `disposition_inspection_test.go`, `producer_disposition_test.go`, `provenance_index_test.go`, `internal/cli/watch_test.go` |
| Lifecycle model and policy guards | `internal/lifecycle/*_test.go` (`TestBoundariesReferenceExistingCode`, model tests), `state_ownership_guard_test.go`, `state_ownership_docs_test.go`, `internal/stateinventory/registry_test.go`, `scripts/check-lifecycle-docs-policy.sh` |

Direct-call gaps visible in the current tree (covered indirectly, not by
same-named tests): `jobProgress`, `requestBindings`, `notifyCommitBody`,
`pipelineConsumes`, `inputConsumesRepo`, `crossPairingConsistent`,
`provenanceOf`, `markPipelineFailed`/`Crashed`/`Running`,
`clearPipelineFailure`, `checkMetadata`, `jobEnv`, `failedDatumReason`,
`waitJobsSettled`, `executionOutcome`, `dataQualityOutcome`,
`publicationOutcomeDefault`, and the timeout/disk/quota clone helpers. The
lifecycle guard `TestBoundariesReferenceExistingCode` does assert that
lifecycle model boundary file/symbol entries exist; extraction commits must
update those entries when moving `newJobRec`, `cancelJobNoWait`,
`markStaleJobsFailed`, or `settlePanicJob`.

## 7. Existing package/file boundaries and constraints

- `internal/jobs` is already the settlement package boundary. Extending it for
  pure outcome compilation and timeout/gate helpers is consistent with its
  no-daemon-globals design; do not move daemon record persistence or
  `runningJob` there without first extracting their dependencies.
- `jobRec` cannot move to an internal package in these three batches without
  broad churn: it embeds main-package `datumState` and aliases
  `PlacementDecision` (main alias to `client.PlacementDecision`), and ~30
  production files reference it. Keep the durable record type in package
  `main` for G9.2-G9.4; extract behavior behind small adapters where useful.
- `runningJob` direct field access from `runjob_orchestration.go`,
  `datum_engine.go`, `service.go`, `spout.go`, `worker.go`, `shutdown.go`,
  and `worker_drain.go` makes a package move high-risk. Split runtime code into
  package-main files first and extract pure gate/timeout evidence semantics.
- `triggerMu` is shared with `api_promote_rollback.go`; trigger dispatch is
  coupled to `publication.go`'s delivery claim/ledger. Keep this seam in
  package main in the first three batches.
- `loadJobRec` lives in `logs.go`; moving it with record storage is a small
  cross-file boundary improvement but must keep all log readers working.
- Lifecycle model boundary metadata in `internal/lifecycle/models.go` names
  `jobs.go` for `newJobRec`, `cancelJobNoWait`, `markStaleJobsFailed`, and
  `settlePanicJob`. The state-ownership registry names `jobs.go (records)` as
  the jobs root owner. Both are generated/guarded references that extraction
  commits must keep in sync with the moved symbols.

## 8. Proposed incremental extraction batches (G9.2-G9.4)

Order is deliberate: record/outcome/persistence primitives first, runtime
control second, trigger/recovery/administration last. Each batch should be a
pure move or wrapper-preserving extraction (no behavior change), keeping
package-main function signatures and tests green until the final file is
retired. Within each batch, move one responsibility group per commit and run
the focused tests named below before the next group.

### G9.2 — Record, outcome, persistence, and read model

**Target boundary:** all durable job-record schema/projection/write/read
responsibilities, plus the output lookup helper it needs.

**Moves:**

1. Extend `internal/jobs` with `outcome.go` (pure terminal outcome compilation
   and publication default/decision helpers over a small `OutcomeInput` view,
   plus outcome clone) and have `job_outcome.go` adapt `jobRec` to it.
   Preserve legacy read-only derivation in `(*jobRec).job`.
2. Create package-main `job_record.go`: `datumRef`, `jobRec`, binding aliases
   and helpers, `jobExecutionRequest`, `newJobID`, `jobImageRef`,
   `jobExecutionImage`, `decodeJobRec`, `newJobRec`, `requestBindings`,
   `requestHeads` (lines 36-257, 1080-1165).
3. Create `job_outcome.go`: `cloneJobOutcome`, outcome derivation,
   `finalizeJobOutcome`, `setJobPublicationOutcome`, `(*jobRec).job`, clone
   helpers (lines 262-493). Keep wrappers/signatures stable.
4. Create `job_store.go`: `jobDir`, `saveJob`, `persistJob`,
   `recordPersistenceFailure` (lines 258-261, 494-641, 655-673). Move
   `persistPipeline` to `pipeline.go` (or leave in a pipeline helper file) and
   relocate `loadJobRec` from `logs.go` to `job_store.go`. Keep saveJob's
   ordered side-effect sequence and historical isolation unchanged.
5. Create `job_read.go`: `listJobs`, `requirePipeline`, `listJobsFiltered`,
   `inspectJob`, `jobProgress` (lines 674-842) plus `mustListJobs`,
   `jobByOutput`, `outputJobs`, `observeOutputJob`, `rebuildOutputJobIndex`,
   `propagatedFailure` (lines 999-1079) in `job_output_index.go` or
   `job_read.go`.
6. Update references in the same commits: `internal/lifecycle/models.go`
   `job-identity` boundary file from `jobs.go` to `job_record.go`; jobs
   root owner in `internal/stateinventory/registry.go` and regenerated
   `docs/operations/state-ownership.md` if the owner string changes; update
   `persistence-classification.md` file references only if required by the
   docs policy anchors.

**Dependencies/risks:** none beyond existing `internal/jobs` interfaces; the
main risk is `saveJob` side-effect ordering and JSON/legacy compatibility.
Preserve atomic tmp+rename, `imageDigest` null semantics, legacy missing
binding/plan/outcome handling, assessment/disposition write-once ordering,
index/provenance/event/signal ordering, historical metadata isolation, and
`persistJob` vs `saveJob` error semantics. Do not change the meaning of
`persistPipeline` or `recordPersistenceFailure` lock placement.

**Tests to run:** `go test -count=1 . -run` for outcome/manifest/persistence/
job-request/input-binding/query tests (`TestJobOutcome*`,
`TestJobManifest*`, `TestPublication*`, `TestPersist*`, `TestJobRequest*`,
`TestADRInputBinding*`, `TestJobIndex*`, `TestProvenance*`), plus
`go test -count=1 ./internal/jobs ./internal/execution`; static
`scripts/check-lifecycle-docs-policy.sh --static-only` after doc/guard edits.

### G9.3 — Live runtime, gate, cancellation, and deletion

**Target boundary:** in-flight job control and the publication/repository
helpers used to finish or delete job output.

**Moves:**

1. Add pure `internal/jobs/timeout.go` for whole-job/phase timeout evidence
   formatting and merging, preserving `markTimedOut`/`markPhaseTimedOut`
   idempotence and precedence; keep `runningJob` mutexes/context in main.
2. Move the FIFO queue semantics of `jobGate` into a pure package — preferred
   `internal/scheduler/gate.go` (or `internal/jobs/gate.go`), with a small
   `Enter` API that preserves the queued-cancel/hand-off race and slot passing;
   keep the daemon accessor and `runningJob` state checks in package main.
3. Create `job_runtime.go`: `runningJob`, deadline/context/container methods,
   `registerRunning`, `unregisterRunning`, `setJobExec` (lines 1622-1873),
   plus `jobGate` wrapper if not fully in scheduler.
4. Create `job_cancel.go`: `cancelPipelineJobs`, `cancelAllRunningJobs`,
   `countRunningJobs`, `cancelJob`, `cancelJobNoWait`, `waitJobsSettled`,
   `cancelSettleBudget`, `deleteJob` (lines 1874-1893, 2185-2347).
5. Move publication/repository linearization helpers (`repoLock`,
   `finishLinear`, `provenanceFor`, lines 2108-2184) to
   `commit_linear.go` or `publication.go`; move pipeline state mutators
   (`markPipelineFailed`, `markPipelineCrashed`, `markPipelineRunning`,
   `recordPipelineQuality`, `clearPipelineFailure`, lines 1894-1989) to
   `pipeline.go` / `pipeline_state.go`.

**Dependencies/risks:** depends on G9.2's `jobDir`/`persistJob`/record layout.
Highest-risk invariants are cancellation/gate races, `started`/`cancelled`
flag ordering, shared settle budgets, kill-loop lifetime, queued-job
non-resurrection on delete, producer-disposition guard before deletion,
pipeline lock order (`standbyMu` -> `pipelineRecMu`), publication lock order,
and bounded `finishLinear` stale-head retry. Keep `runningJob` in package
main for this batch; no internal package should depend on `jobExec` or
main-package runtime state.

**Tests to run:** `cancel_test.go`, `deadlines_test.go`,
`phase_timeout_test.go`, `deadline_quality_regression_test.go`,
`observability_test.go`, `spawn_test.go`, `shutdown_test.go`,
`worker_drain_lifecycle_test.go`, `runtime_state_isolation_test.go`,
`publication_lock_test.go`, `branch_integrity_test.go`,
`internal/scheduler` gate/index tests, `runjob_orchestration_test.go`; plus
lifecycle boundary guard after moving `cancelJobNoWait`.

### G9.4 — Trigger/pairing, recovery, and misfiled administration

**Target boundary:** remaining job trigger/dispatch/recovery code plus the
non-job responsibilities currently living in `jobs.go`; retire `jobs.go`
once empty.

**Moves:**

1. Extract pure input subscription/pairing helpers
   (`pipelineConsumes`, `inputConsumesRepo`, and the head-pairing walks in
   `pairHeads`/`pairHeadsForCommit`) into `internal/execution` (for example
   `input_match.go`/`pairing.go`) behind a head resolver; keep daemon pairing
   methods as thin adapters.
2. Create `job_trigger.go`: `commitRevision`, `triggerForCommit`,
   `notifyCommitBody` (lines 1166-1426) and `job_pairing.go`:
   `finishedHead`, `pairHeads`, `pairHeadsForCommit` wrappers,
   `pipelineConsumes`, `inputConsumesRepo` wrappers (lines 1427-1522).
3. Create `job_active_index.go` (or keep with `job_output_index.go`):
   active-job index wrappers, `crossPairingConsistent`, `provenanceOf`,
   `makeActiveJobKey` (lines 1523-1621).
4. Create `job_recovery.go`: `markStaleJobsFailed`,
   `reconcileManagedOutputCommits`, `respawnBackgroundJobs`, and
   `settlePanicJob` (lines 843-998, 2821-2873). Move lifecycle boundary
   metadata for `markStaleJobsFailed` and `settlePanicJob` to this file name;
   update `recovery.go`/`daemon.go` comments only if needed.
5. Move remaining misfiled helpers to their owning files:
   `persistPipeline`/`loadPipeline` and pipeline state mutators to
   `pipeline.go`; `jobEnv` and `failedDatumReason` to
   `runjob_orchestration.go` (or `runner.go` for env); `checkMetadata` and
   `reset` to `state_admin.go`; `resolveCommitRef`, `allCommitRecs`,
   `repoCommitRecs`, `deleteCommit` to `commit_admin.go` (potential later
   extraction to a store-maintenance package, not required for G9.4).
6. Delete `jobs.go` after all declarations are moved; update
   `docs/architecture/persistence-classification.md`,
   `docs/architecture/lifecycle-models.md`, `architecture-runjob.md` file
   references if they name `jobs.go`, and any generated/guarded owner
   references. Update `internal/lifecycle/models.go` boundary file names in
   the same commits as the symbol moves.

**Dependencies/risks:** depends on G9.2 record/persistence and G9.3 runtime
and cancellation APIs. Risks: trigger duplicate suppression and durable
delivery subscriber semantics; legacy input-binding matching; cross-pairing
deferral and provenance cycles (`provenanceOf` seen set); no history scans on
trigger/output lookup; recovery order (indexes -> stale fail -> managed output
reconcile; respawn only running spout/service); panic settlement bounded and
lock-free; `deleteCommit` closure/head/parent repair and disposition guards;
`reset` preserve-root and metadata-corruption behavior; updating lifecycle
boundaries/stateinventory owner so policy guards stay green.

**Tests to run:** trigger/pairing/delivery tests
(`duplicate_index_regression_test.go`, `scheduler_pairing_regression_test.go`,
`scheduler_provenance_test.go`, `publication_durability_test.go`,
`publication_job_persistence_test.go`, `input_binding_test.go`,
`adr_input_binding_test.go`, `conformance` focused pairing/git-delta tests if
run explicitly), recovery tests (`commit_lifecycle_abandoned_test.go`,
`crash_recovery_harness_test.go`, `recovery_journal_test.go`,
`restore_boundary_test.go`, `settle_test.go`, `spawn_test.go`,
`producer_disposition*_test.go`), deletion/admin tests (`cancel_test.go`,
`disposition_inspection_test.go`, `provenance_index_test.go`,
`job_index_query_test.go`), and `go test -count=1 ./internal/lifecycle
./internal/stateinventory ./internal/execution ./internal/scheduler`; finish
with `scripts/check-lifecycle-docs-policy.sh --static-only` (and the full
policy script when Go guards are in scope).

## 9. Risks, residuals, and follow-ups beyond G9.2-G9.4

- Moving `jobRec` and `runningJob` into internal packages is a later boundary:
  their main types (`datumState`, `PlacementDecision` alias, `jobExec`,
  `pipelineRec`) and direct field access must be extracted or wrapped first.
- `cancelAllRunningJobs` currently has no non-test production caller; do not
  remove it as part of a mechanical extraction without confirming it is not an
  intended daemon/test seam. It is covered by tests.
- `checkMetadata`/`reset` and `deleteCommit` are operationally important but
  not job-record lifecycle; after G9.4 they should be reviewed as candidates
  for state/store maintenance packages rather than being left as another
  monolith.
- The lifecycle policy gate checks required docs and anchors, but
  `TestBoundariesReferenceExistingCode` is the guard that will fail if a
  moved boundary symbol is not updated; run it with the lifecycle policy or
  `go test ./internal/lifecycle` on every batch.
- Keep generated `docs/operations/state-ownership.md` synchronized from
  `internal/stateinventory` if the jobs root owner string changes; do not
  hand-edit it.
- Preserve current test names and behavior while moving code; no new behavior
  should ride along in these extraction batches. Adding package-level tests
  for moved pure helpers (`internal/jobs` outcome/timeout/gate,
  `internal/execution` input matching/pairing) is appropriate where an
  extraction introduces a new package boundary.

## 10. Verification for this report

This report changes only
`docs/audits/jobs-lifecycle-extraction-inventory.md`. Markdown relative links
and the static lifecycle documentation policy were checked with
`scripts/check-lifecycle-docs-policy.sh --static-only`; no code or tests were
modified, and no `__pycache__` artifacts were left in the worktree.
