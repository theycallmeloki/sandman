# runJob orchestration boundary

This document describes how one job is coordinated after dispatch and where
each responsibility lives. The goal is a small, ordered orchestration flow in
`execute.go` / `runjob_orchestration.go` with named collaborators, one owner
per piece of state, and no daemon globals leaking into extracted packages.
Deployment, identity, storage, replication, federation, and capacity trust
boundaries outside this orchestration boundary are consolidated in
[feature-boundaries.md](feature-boundaries.md).

## Flow

`daemon.runJob` constructs a `jobOrchestrator` (`newJobOrchestrator`) and
calls its `Run` method. `Run` is the single ordered coordination path:

1. **Queue admission and durable record** — create the job output directory,
   persist the queued record, acquire the per-pipeline slot, and stamp the
   real execution start. A propagated upstream failure settles here without
   executing input or output work. The execution's immutable intent (mode,
   version/spec commit, image identity, complete inputs/bindings, cache and
   side-effect policy, output branch, resources, and redacted transform) is
   the schema-version-1 execution plan (`internal/execution/plan*.go`, see
   [adr/0002-immutable-execution-plan.md](../adr/0002-immutable-execution-plan.md));
   the plan and `executionPlanHash` are persisted on the job record before
   dispatch, dispatch consumes the plan's request/bindings, output branch,
   cache policy, and side-effect policy, and the manifest remains the
   terminal observed-evidence record carrying the same plan hash plus a
   deterministic plan-versus-manifest comparison.
2. **Placement** — resolve the execution participant (the local daemon by
   default or a registered host satisfying placement labels and GPU
   requests), surface an unplaceable outage on the pipeline as `crashed`, and
   hold reserved devices for the job lifetime.
3. **Input preparation** — materialize the job's frozen per-leaf input
   bindings into immutable views/heads (`internal/execution`) and enumerate
   the datum set with content hashes. Binding identity is fixed at durable
   job-request creation and is never re-resolved from branch heads at
   dispatch, restart, retry, or replay; see
   [adr/0001-input-binding-late-binding-replay.md](../adr/0001-input-binding-late-binding-replay.md)
   and section 2 of
   [correctness-invariants.md](correctness-invariants.md).
4. **Zero-datum settlement** — a job whose inputs contribute no datums
   settles successful with no output commit.
5. **Output commit open** — open the output revision and durably link it on
   the job record before any datum runs.
6. **Dedup/replay plan** — apply the pipeline dedup table and the job's
   replay selection, producing the shared table, todo datums, and skipped
   set.
7. **Environment provisioning** — build the `jobExec` context and its
   environment, pipeline env/volume customization, and secret bindings. A
   provisioning failure settles the already-open output commit empty.
8. **Worker dispatch** — run the todo datums on the bounded worker pool and
   record the immutable image digest observed by execution.
9. **Output merge and repository check** — merge datum contributions into the
   staging output, verify the output repository still exists, and settle
   success or failure through `internal/jobs`.
10. **Statistics notification** — notify the second (statistics) wave after
    a successful non-manual job.

Defers registered at the start of `Run` always release the live running
handle and standby activation. Later defers release the pipeline gate,
placement devices, and the whole-job timer on every exit path.

## Collaborators

All collaborators are interfaces declared in `runjob_orchestration.go`.
Production implementations are thin adapters over existing daemon/store/
package functions; the orchestrator holds no second copy of job state.

| Responsibility | Interface | Production adapter | Owns |
| --- | --- | --- | --- |
| Lifecycle and durable records | `jobLifecycle` (+ `jobSlotGate`) | `daemonJobLifecycle`, `daemonJobSlotGate` | job scratch path, `persistJob` stages, per-pipeline gate, live registry attachment, standby/unregister cleanup, pipeline failure markers |
| Input preparation | `jobInputPreparer` | `daemonJobInputPreparer` | frozen binding materialization via `internal/execution`, enumeration, chunking, and hashing via `internal/datum` |
| Dedup and replay planning | `jobDedupPlanner` | `daemonJobDedupPlanner` | cache selection and replay verification via `internal/datum`, using the daemon’s chosen cache table |
| Placement | `jobPlacer` | `daemonJobPlacer` | worker identity fields, host/GPU reservation and release, crashed/running pipeline state, cancellation while unplaced |
| Environment provisioning | `jobEnvironmentProvisioner` | `daemonJobEnvironmentProvisioner` | `jobExec` construction, job env, customization env/volumes, secret files/env and mount conflict checks |
| Worker dispatch | `jobWorkerDispatcher` | `daemonJobWorkerDispatcher` | `runDatums` worker pool and image-digest evidence |
| Whole-job deadline | `jobDeadline` | `daemonJobDeadline` | job-timeout timer that cancels the job and kills active containers |
| Output handling | `jobOutputHandler` | `daemonJobOutputHandler` | output commit start, datum output merge, staged-output detection, output-repository presence and missing-repo classification |
| Settlement | `jobSettlementFactory` / `jobSettlement` | `daemonJobSettlementFactory` / `daemonJobSettlement` | terminal state transitions, publication ordering/idempotence through `internal/jobs`, settlement hooks (stats, egress, dedup, provenance, notification) |

### State ownership

- The persisted `jobRec` is the single job record; collaborators mutate it
  only through the fields they own (orchestration writes state/timestamps,
  placement writes worker identity, dedup planner writes datum states, worker
  digest resolution writes `ImageDigest`).
- The prepared input views and datum set belong to `internal/datum.Inputs`.
  Join and group members follow input declaration order, with paths sorted
  within each member. Union paths are sorted while contributions to the same
  path concatenate in branch order. This keeps datum IDs and output merge
  order stable across repeated planning runs.
- The dedup table is created once by the planner and shared by reference with
  the execution context, merge, and settlement hooks; there is no copied
  table.
- Settlement policy and publication ordering remain owned by
  `internal/jobs`; `daemonJobSettlement` adapts the daemon's hooks and
  recorder calls to the orchestrator interface.

## Failure and idempotence contracts

- A collaborator that can fail returns the failure to `Run`; orchestration
  records the terminal failure through the settlement collaborator and stops
  before subsequent work. A failed or duplicate settlement never proceeds to
  publication.
- Input/preparation or persistence failures before an output commit exists
  settle the job failed with no output commit.
- Placement cancellation settles the job killed with the cancellation reason;
  reserved placement devices are released on every exit path.
- Environment, output-start, output-repository, and merge failures publish
  the already-open output commit empty (or record the missing output
  repository on the pipeline) through `internal/jobs`.
- A failed datum preserves partial output only when the job was not killed;
  the terminal state is persisted before publication, and a killed or manual
  output is published without notifying downstream.
- Settlement remains idempotent: duplicate success/failure/kill settlement
  does not overwrite durable terminal state or publish again.

## Package boundaries

- `internal/execution` owns immutable execution-request validation and
  materialization plus the pure incremental execution/cache explanation rules
  (decision-first recorded/inferred selection, predecessor history eligibility
  and ordering, cache namespace scope, reason selection, gaps and counts); it
  receives narrow store interfaces and holds no daemon state. The root
  `api_incremental.go` adapter supplies durable record/blob access, the
  bounded history scan callback and navigation links.
- `internal/jobs` owns terminal settlement policy, recorder idempotence,
  output publication ordering, and post-publication stats/egress/dedup hooks.
- `internal/publication` owns the shipment/delivery record and claim
  primitives for durable publication.
- The remaining run-job collaborators live in package `main`
  (`runjob_orchestration.go`) as interfaces over daemon-owned capabilities,
  so the orchestration tests can inject one failing collaborator while the
  other adapters remain production-wired. No daemon globals are referenced by
  the extracted packages.
- The job lifecycle spans `internal/jobs/record/` (schema, storage, and projections),
  `job_store.go`/`job_read.go`/`job_output_index.go` (persistence, deletion, and read
  models), `job_runtime.go`/`internal/scheduler/gate.go`/`job_cancel.go`/
  `job_completion.go` (live control, cancellation, publication
  linearization), `job_trigger.go`/`job_pairing.go`/`job_active_index.go`
  (trigger dispatch, input pairing, active-provenance rules), and
  `job_recovery.go` (restart repair, managed-output reconciliation, background
  respawn, panic settlement). Non-job administration lives in
  `pipeline_state.go`, `state_admin.go`, and `commit_admin.go`.

## Adjacent extracted boundaries

`runJob` remains the coordination boundary for one dispatched job; the
correctness guarantees around it are owned by adjacent packages and are
normative in [correctness-invariants.md](correctness-invariants.md):

- **Input binding and execution requests**: frozen per-leaf bindings and
  immutable request validation/materialization live in `internal/execution`
  (A5/A7, ADR 0001).
- **Terminal settlement and publication**: terminal state ordering, recorder
  idempotence, and output publication hooks live in `internal/jobs`; the
  durable delivery record and per-subscriber ledger, unresolved index, and
  terminal-record compaction live in `internal/publication` (A1/A1.1, A9,
  A10; see [recovery-indexes.md](../operations/recovery-indexes.md)).
- **Transaction staging and rollback**: staged pipeline creates/updates,
  per-transaction serialization, atomic operation sequencing, and journaled
  rollback live in the transaction manager extracted as
  `internal/transactions` (A2/A2.1). The coordinator that schedules
  post-transaction head jobs is part of the orchestration/settlement flow.
- **Recovery coordination**: startup reconciliation of publication delivery
  intents, unresolved indexes, orphan checkpoints, trigger pending deliveries,
  and transaction journals lives in the recovery coordinator being extracted
  as `internal/recovery` (A3/A10; see
  [recovery-indexes.md](../operations/recovery-indexes.md)).
- **Retention and storage accounting**: terminal scratch/log/delivery/blob
  retention planning and bounded sweeps are owned by the retention package
  being extracted as `internal/retention` and the storage accounting API;
  see [storage-retention.md](../operations/storage-retention.md) and
  [log-retention.md](../operations/log-retention.md).

These boundaries share authoritative records (job records, delivery records,
commit records, journals) rather than duplicating state; recovery indexes and
checkpoints are derived acceleration state and never replace those records.

## Tests

`runjob_orchestration_test.go` exercises each collaborator failure seam in
isolation while asserting durable job/pipeline outcomes:

- input-preparation failure;
- placement cancellation and device release on later failure;
- environment provisioning failure publishing an empty terminal revision;
- output-commit start failure (including missing output repository marking);
- output merge failure and output-repository deletion while running;
- worker dispatch failure with failed datum reason and image digest
  propagation;
- settlement persistence failures (terminal failure and zero-datum success);
- lifecycle persistence failure at a mid-flow stage;
- dedup-plan-driven dispatch todo set and skipped/processed counts.

`internal/execution/request_test.go` covers frozen binding validation and
materialization, `internal/execution/incremental_test.go` covers incremental
decision selection, history eligibility/ordering/namespace, reason selection,
counts and early-decision paths, and `internal/jobs/jobs_test.go` covers
terminal settlement ordering, idempotence, and upload/egress failure policy.
Incremental scan avoidance and the latency/records-read benchmark live in
`api_incremental_test.go` and `api_incremental_bench_test.go`. Extracted
boundary adapters are pinned by `job_paths_parity_test.go`,
`job_pairing_parity_test.go`, `job_recovery_parity_test.go`,
`job_admin_parity_test.go`, `internal/jobs/timeout_test.go`,
`internal/execution/input_match_test.go`, and
`internal/scheduler/gate_test.go`. Existing execution,
binding, replay, publication, persistence-guard, and crash/restart tests
remain the integration coverage for the flow. Delivery and recovery contracts
are pinned by the tests cited under A1, A3, A9, and A10 in
[correctness-invariants.md](correctness-invariants.md).
