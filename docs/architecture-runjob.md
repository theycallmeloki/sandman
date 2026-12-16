# runJob orchestration boundary

This document describes how one job is coordinated after dispatch and where
each responsibility lives. The goal is a small, ordered orchestration flow in
`execute.go` / `runjob_orchestration.go` with named collaborators, one owner
per piece of state, and no daemon globals leaking into extracted packages.

## Flow

`daemon.runJob` constructs a `jobOrchestrator` (`newJobOrchestrator`) and
calls its `Run` method. `Run` is the single ordered coordination path:

1. **Queue admission and durable record** — create the job output directory,
   persist the queued record, acquire the per-pipeline slot, and stamp the
   real execution start. A propagated upstream failure settles here without
   executing input or output work.
2. **Placement** — resolve the execution participant (the local daemon by
   default or a registered host satisfying placement labels and GPU
   requests), surface an unplaceable outage on the pipeline as `crashed`, and
   hold reserved devices for the job lifetime.
3. **Input preparation** — materialize the job's frozen per-leaf input
   bindings into immutable views/heads (`internal/execution`) and enumerate
   the datum set with content hashes.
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
| Input preparation | `jobInputPreparer` | `daemonJobInputPreparer` | frozen binding materialization via `internal/execution`, datum enumeration/chunking/hashing |
| Dedup and replay planning | `jobDedupPlanner` | `daemonJobDedupPlanner` | the single shared dedup table, skipped set, todo set, per-datum skip states |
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
- The prepared input views and datum set belong to `preparedJobInputs`.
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
  materialization; it receives narrow store interfaces and holds no daemon
  state.
- `internal/jobs` owns terminal settlement policy, recorder idempotence,
  output publication ordering, and post-publication stats/egress/dedup hooks.
- `internal/publication` owns the shipment/delivery record and claim
  primitives for durable publication.
- The remaining run-job collaborators live in package `main`
  (`runjob_orchestration.go`) as interfaces over daemon-owned capabilities,
  so the orchestration tests can inject one failing collaborator while the
  other adapters remain production-wired. No daemon globals are referenced by
  the extracted packages.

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

Existing execution, binding, replay, publication, persistence-guard, and
crash/restart tests remain the integration coverage for the flow.
