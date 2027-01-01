# Lifecycle state-machine models and properties

Status: Stable — authoritative lifecycle state-machine model definitions and
properties mapping the durable state constants and recovery boundaries.

This document describes the reusable lifecycle model definitions in
`internal/lifecycle` and maps them to the durable
state constants and recovery boundaries in the daemon. The models are
deterministic, stateless definitions (no package-level mutable state) and are
shared by the model tests and the generated-sequence runner.

Normative behavior remains [correctness-invariants.md](correctness-invariants.md),
[recovery-indexes.md](../operations/recovery-indexes.md), and durable state
ownership in [state-ownership.md](../operations/state-ownership.md). The model
mirrors those guarantees; it does not replace the production state machines.

## Harness shape

`internal/lifecycle` exposes:

- `Machine`: states, initial states, terminal states, acknowledged states,
  operations (`Transition` with source states, target, kind, identity effect,
  side-effect effects, description, code boundary), restart recovery relation
  (`RecoveryRule` with source/outcome sets), identity fields, code boundaries,
  property IDs, and honest notes/gaps.
- `Property`: ID, name, description, check kind, and the machines it
  constrains.
- Reusable checks: `ValidateMachine`, `RecoveryOutcomes`,
  `CheckTerminalImmutable`, `CheckRecoveryIdempotent`,
  `CheckCancellationConvergence`, `CheckIdentityImmutable`,
  `CheckHistoricalNoLiveMutation`, `CheckAcknowledgedPreserved`, and
  `CheckModel`.
- Fresh accessors: `Machines()`, `MachineByID`, `Properties()`,
  `PropertyByID`, `HistoricalPolicyRequirements`,
  `HistoricalForbiddenEffects`. No package-level mutable state exists; every
  call returns a new value.
- Generated-sequence runner: `World`, `Trace`, `TraceEvent`, `FaultProfile`,
  `GenerateTrace`, `SimulateTrace`, `RunCampaign`, `ShrinkFailingTrace`, and
  `FormatTrace` (see "Generated operation-sequence runner" below).

Recovery is modeled as a relation (`From` → set of `To` states), not a single
function, because startup reconciliation can leave an active record for a
later retry. A state not mentioned by any recovery rule is an unchanged fixed
point. `CheckRecoveryIdempotent` requires `R(R(s)) == R(s)` for every state.

## State machines

| Machine ID | Production vocabulary / source | Initial | Terminal | Acknowledged | Identity |
|---|---|---|---|---|---|
| `publication.delivery` | `internal/publication` `State*` (`pending`, `delivering`, `delivered`, `suppressed`), legacy `""`, model-only `dropped` | `pending` | `delivered`, `dropped` | `delivered` | delivery key + repo/branch/commit |
| `publication.subscriber` | `publication.SubscriberState*` (`pending`, `failed`, `delivered`, `skipped`) | `pending` | `delivered`, `skipped` | `delivered`, `skipped` | pipeline name |
| `recovery.operation_journal` | `recovery.StateOpen`, `recovery.StateApplied`; model-only `removed` | `open` | `removed` | `removed` | journal id, kind, payload |
| `branch.retarget` | `recovery.StateOpen` + `recovery.StepRetargeted`; model-only `removed` | `open` | `removed` | `removed` | repo, branch, target commit, prev head |
| `transaction.outcome` | `transactions.OutcomeStatus*` / `client.DeploymentStatus*` | `open` | `finished`, `rejected`, `aborted` | all three terminal | transaction id, idempotency key, request hash, project |
| `transaction.finish_journal` | derived attempt phases; `transactions.FaultAfter*` boundaries | `staged` | `finished` | `finished` | transaction id, repos, operations |
| `job.execution` | root `stateQueued`/`stateRunning` + `internal/jobs.State*` | `queued` | `success`, `failure`, `killed`, `skipped` | all four terminal | frozen job identity fields (bindings, version, lineage, policy) |
| `backfill.record` | `client.BackfillState*` | `pending` | `succeeded`, `failed`, `cancelled` | all three terminal | backfill/plan identity |
| `backfill.item` | `client.BackfillItem*` | `pending` | `success`, `failure`, `killed`, `skipped` | all four terminal | frozen execution plan + durable job id |
| `historical.execution` | `planned` + job states | `planned` | `success`, `failure`, `killed`, `skipped` | all four terminal | frozen version/spec/bindings/digest/policy/lineage |
| `trigger.delivery` | derived phases over pending journal, ledger debit, deterministic commit | `pending` | `acknowledged` | `acknowledged` | pending delivery id + source/delivery/threshold identity |
| `watch.journal` | journal `Pending != nil` vs clear | `clean` | none (idle `clean`) | `clean` | target repo/branch/prefix |
| `recovery.orphan_checkpoint` | checkpoint load outcomes (version 1) | `missing` | none (derived `valid`) | `valid` | none (derived state) |

### Publication delivery and subscriber ledger

- Record transitions map directly to `publication.Record.Transition`
  (`delivered` terminal, `delivering` cannot be downgraded to `pending` or
  `suppressed`), `Promoted`, `Begin`, `Complete`, and the durable Store
  save/remove ordering in `internal/publication`.
- `suppress` applies only from legacy/pending; `promote` moves suppressed or
  legacy back to pending; `dropped` is the outcome when reconciliation verifies
  the commit is not finished or not reachable from the recorded branch head.
- Startup reconciliation (`recovery.Coordinator.ReconcileDeliveries`,
  `reconcilePublicationOperation`) verifies the durable commit and branch
  before consuming, resolving suppressed, or rebuilding an intent. A
  commit whose head never moved drops its intent; the revision itself is never
  deleted (orphan observation remains).
- Subscriber entries are a separate machine because delivery completion
  depends on every subscriber being `delivered` or `skipped`
  (`SubscribersResolved`); failed entries retain attempts/retry metadata and
  other subscribers proceed.

### Operation journal and branch retarget

- `mark_applied` corresponds to transaction `MarkOperationApplied` /
  coordinator `MarkTransactionApplied`; publication and retarget records stay
  `open` until removed. `Steps` are inspection-only progress and never decide
  recovery.
- `ReconcileOperations` verifies durable state (commit finished and on branch,
  delivery record present/terminal, valid finished same-repo retarget target,
  staged transaction directory absent, applied transaction shape); a stale
  journal never invents work and is dropped.
- Branch retarget is modeled separately because the retargeted branch identity
  rides with the trigger and an invalid/unfinished/wrong-repo/clobbered target
  leaves the head untouched; replaying a completed retarget is idempotent
  because the head already equals the target and the delivery record exists.

### Transactions

- `transaction.outcome` covers the durable deployment outcome statuses.
  `finish` is saved before staged artifacts are removed; `finished` wins over
  stale staged artifacts during `Reconcile`; `rejected`/`aborted` are terminal
  and cannot reopen. The response-only `Idempotent` flag is not persistent
  state.
- `transaction.finish_journal` models the write-ahead attempt phases derived
  from `journal.json`, the operation record (`open` → `applied`), and the
  finished outcome together: `staged` → `journaled` → `applied` → `finished`,
  with idempotent reverse-order `RollbackJournal` back to `staged`. The
  production fault boundaries (`FaultAfterJournal`, `FaultAfterApply`,
  `FaultAfterMark`, `FaultAfterArtifacts`, `FaultAfterCoordinate`) are
  referenced by the `tj-faults` boundary and asserted in tests.

### Jobs, cancellation, and historical executions

- `job.execution`: `queued` → `running` → `success` / `failure` / `killed`;
  `skipped` is in the accepted terminal vocabulary (`jobs.IsTerminal`,
  manifest assignment, backfill mapping). Terminal settlement is recorded
  durably before output publication; duplicate settlement is refused with
  `ErrAlreadyTerminal`. `PublishFailure` preserves `killed`, refuses late
  failures on terminal `success`/`skipped` records with `ErrAlreadyTerminal`,
  and appends the failure reason for non-terminal failure states before the
  terminal update.
- `startup` recovery (`markStaleJobsFailed`) maps `queued` and `running` to
  `failure` with reason `daemon restarted mid-job`; panic settlement
  (`settlePanicJob`) maps an abandoned non-terminal job to failure. Cancellation
  maps queued/running to `killed`; a queued cancel settles killed at the
  pipeline gate and never blocks a later job.
- `historical.execution` covers backfill, failed-only replay, and replay.
  Identity (pipeline version, spec commit, per-leaf bindings, pinned image
  digest, transform, side-effect policy, replay/backfill lineage) is frozen
  and preserved by all transitions. Replay creates a new job linked to the
  original via `ReplayOf`/`ReplayMode`/`ReplayBranch`; the original job and
  manifest are never mutated. Historical policy validation happens at
  dispatch and settlement (`resolveJobSideEffectPolicy`,
  `validateHistoricalPolicyForOutput`); dedup writes use the isolated
  `replay-dedup` namespace. The model forbids every live effect
  (`live-output-branch`, `live-dedup`, `live-stats`, `egress`, `downstream`,
  `live-pipeline-state`).

#### Job lifecycle implementation layout

Job lifecycle responsibilities span these packages and daemon files.

- record schema, file storage, and outcome and usage projections in
  `internal/jobs/record/`, phase timing in `internal/jobs/phases.go`,
  and pipeline usage totals in `internal/report/pipeline.go`
- persistence, deletion, reads, and indexes: `job_store.go`, `job_read.go`,
  `internal/jobs/index/`, `job_output_index.go`;
- live runtime, gate, cancellation, and completion:
  `job_runtime.go`, `internal/scheduler/gate.go`, `job_cancel.go`,
  `job_completion.go`;
- trigger dispatch, pairing, active-provenance rules, and recovery:
  `job_trigger.go`, `job_pairing.go`, `job_active_index.go`,
  `job_recovery.go`; non-job administration lives in `pipeline_state.go`,
  `state_admin.go`, and `commit_admin.go`;
- pure rules and state: `internal/jobs` (terminal vocabulary, outcome,
  timeout evidence, recorder/settlement), `internal/jobs/explain` (datum
  evidence, result and attempt projections), `internal/execution` (`input_match.go`
  input subscription and pairing), `internal/scheduler` (`gate.go` FIFO gate
  and active/output/subscriber indexes), `internal/publication`, and
  `internal/recovery`.

The `internal/lifecycle` code boundaries name these files, and the parity,
restart, and recovery tests (`job_paths_parity_test.go`,
`job_pairing_parity_test.go`, `job_recovery_parity_test.go`,
`job_admin_parity_test.go`, plus `internal/jobs`, `internal/execution`, and
`internal/scheduler` package tests) pin the adapters against the pure rules
without duplicating authoritative state.

### Backfills

- `backfill.record`: `pending` → `running` → terminal
  `succeeded`/`failed`/`cancelled`, with `cancelling` as the graceful
  cancellation state. `cancelBackfill` never kills running jobs: it records
  `CancelRequested`, skips pending items, skips a dispatching item with no
  durable job record, and converges to `cancelled` once active items settle.
  Failure policy `stop` skips remaining pending items and finalizes `failed`.
- `backfill.item`: `pending` → `dispatching` (durable JobID persisted before
  the job record exists) → `running` (job record exists) → terminal
  `success`/`failure`/`killed`/`skipped`. Terminal job state maps to item state
  via `backfillItemStateForJob`; a restart-dispatching item with no job record
  re-dispatches with the same JobID, so execution identity cannot be
  duplicated. The frozen execution plan is validated by
  `validateFrozenBackfillItem` before any branch/egress/dedup/pipeline side
  effect.

### Trigger accounting

- Trigger delivery phases: `pending` (journal written before debit) →
  `debited` (ledger debit marker) → `published` (deterministic
  `sandman-trigger-delivery:<id>` commit on the accumulation branch) →
  `acknowledged` (debit dropped then pending journal removed). A failed
  firing restores the unit to `Accum` and drops the debit marker while
  retaining the pending record (`restoreTriggerDelivery` is idempotent).
- Recovery recognizes an already-published deterministic commit by walking the
  accumulation branch (`triggerDeliveryPublished`), so pending/debited can
  complete directly to acknowledged (`complete_recognized`) without
  double-debiting or double-publishing.
- The pending journal, ledger `Debits`/`Processed` sets and numeric `Accum`
  are authoritative; `compactTriggerLedger` drops orphan debit markers and
  prunes processed identities only above the 1024-entry recent floor, when
  the source delivery record is acknowledged delivered and no pending trigger
  references it.

### Watch

- `watch.journal` has no terminal state: `clean` is converged/idle and can
  begin a new publication; `pending` carries a non-nil durable commit intent.
  `publish` persists the pending intent before filling; ambiguous finish errors
  and journal write failures keep the pending intent so `resolvePending` can
  adopt a finished commit, delete an unfinished one, or clear a missing one
  without republishing. `ErrConflict` aborts the pending intent and retries
  from the new head. Corrupt journals are an explicit `ErrJournalCorrupt`
  error repaired only through `RebuildState`, not silently overwritten.
- The target (`repo`, `branch`, `prefix`) is the fixed journal identity; the
  pending commit id is per-publish intent and is fixed while pending.

### Recovery checkpoint

- `recovery.orphan_checkpoint` is derived acceleration state: missing,
  corrupt/wrong-version, and valid load outcomes. Missing/corrupt triggers a
  full baseline scan and rebuild (`scanAllOrphans`); valid runs incremental
  ref diff scanning plus always-checked indexed incomplete-publication
  candidates and writes the new checkpoint only after a completed scan. The
  durable `recovery/orphans.json` report remains the observation.

## Properties and model-level tests

| Property ID | Kind | Check |
|---|---|---|
| `lifecycle.model_consistent` | `model-consistent` | `ValidateMachine` + `CheckModel`: valid states/transitions/recovery/boundaries/property coverage. |
| `lifecycle.no_acknowledged_operation_disappears` | `no-acknowledged-operation-disappears` | `CheckAcknowledgedPreserved` + terminal immutability: acknowledged/terminal states are recovery fixed points and cannot be left by operations. |
| `lifecycle.terminal_operations_never_reactivate` | `terminal-immutable` | `CheckTerminalImmutable`: no outgoing transition from terminal states and recovery is a fixed point on every terminal state. |
| `lifecycle.reconciliation_is_idempotent` | `reconciliation-idempotent` | `CheckRecoveryIdempotent`: `R(R(s)) == R(s)` for every state of every machine. |
| `lifecycle.cancellation_converges` | `cancellation-converges` | `CheckCancellationConvergence` on job, backfill record, backfill item, and transaction outcome machines: every non-terminal state has a cancellation path to a terminal state. |
| `lifecycle.immutable_execution_identity` | `immutable-execution-identity` | `CheckIdentityImmutable`: identity fields are created only from initial states and preserved by every operation; terminal states never create identity. |
| `lifecycle.historical_execution_cannot_mutate_live_state` | `historical-no-live-mutation` | `CheckHistoricalNoLiveMutation` + alignment test against `client.HistoricalSideEffectPolicy`/`Validate`: historical transitions declare only isolated/read-only effects, and the real policy disables/isolates every live surface. |

Executable tests in `internal/lifecycle/lifecycle_test.go`:

- `TestModelDefinitionsAreConsistentAndCovered`
- `TestDefinitionsAreDeterministicAndStateless`
- `TestBoundariesReferenceExistingCode` (every recorded file/symbol still exists)
- `TestMachineStatesAlignWithRealConstants` (imports real constants and checks
  root `util.go` string declarations plus backfill/trigger/watch/orphan source
  markers)
- `TestTerminalImmutabilityProperty`
- `TestReconciliationIdempotencyProperty`
- `TestCancellationConvergenceProperty`
- `TestImmutableIdentityProperty`
- `TestHistoricalNoLiveMutationProperty`
- `TestNoAcknowledgedOperationDisappearsProperty`
- `TestPropertiesCoverAllMachinesAndKinds`

## Generated operation-sequence runner (.2.29)

`internal/lifecycle/runner.go` and `internal/lifecycle/generator.go` add a
deterministic seeded runner over the same `Machine` definitions. They do not
change model data or production state machines. The runner executes valid
operation sequences, injects failures, checks the properties below at every
step, and can minimize a failing trace.

### World, trace, and fault model

- `World` is one or more named actors (`ActorSpec{Name, Machine}`) plus a
  `RecoveryOrder` used by restart events (empty means `Actors` order).
  `SingleMachineWorld(m)` wraps one record. `operation`, `duplicate` and
  `delay` events target one `Actor`; `crash` and `restart` apply to the whole
  world.
- `Trace` is a concrete `[]TraceEvent` plus its seed. Event kinds:
  - **`operation`** applies one `Transition` whose `From` contains the
    current state. Generated traces only choose applicable transitions.
    Events that are not applicable (for example after shrinking removed an
    earlier event) are recorded as no-ops, not violations.
  - **`crash`** is an abrupt stop between durable steps. Model transitions are
    atomic, so durable state is unchanged and in-flight delayed operations are
    dropped. Crash events carry the boundary of the preceding transition for
    reporting; they do not model half-written files.
  - **`restart`** applies `RecoveryOutcomes(machine, state)` to each actor in
    `RecoveryOrder`. `TraceEvent.Outcomes` stores the concrete outcome chosen
    for each actor so replay and shrinking are deterministic and do not depend
    on a random stream. If a stored outcome is no longer in the relation after
    shrinking changed history, the simulator picks the first sorted outcome
    deterministically.
  - **`duplicate`** re-issues an earlier operation against the current state.
    If no transition with that operation is applicable (for example a
    terminal settlement replay), it is a recorded no-op. A duplicate that is
    still valid (for example `fail` from `failed`) applies normally.
  - **`delay`** schedules an operation to be attempted after `Delay` event
    slots: at the start of event `i+Delay`, or after the trace when
    `i+Delay <= len(events)`. If the transition is no longer applicable the
    attempt is a stale no-op; a crash before the due slot drops it.
- `GenerateTrace` chooses events with weights from `FaultProfile`
  (`DefaultFaultProfile`, `RetryFaultProfile`, `NoFaultProfile`) using a local
  SplitMix64 PRNG, so the same seed always generates the same trace.
  `RunCampaign` runs a bounded seed list, stops at the first violation, and
  retains the failing trace/simulation for shrinking. `ShrinkFailingTrace`
  greedily removes events while a failure predicate still holds and returns a
  1-minimal failing trace; `FormatTrace` renders the trace, final actor
  states, and violations.
- Bounds live in `GenerateConfig` / `CampaignConfig`: seed list, `MaxSteps`
  (default `DefaultMaxSteps = 32`), optional `MaxDuration`, and
  `ConvergeCancellation`. With `ConvergeCancellation`, the generator drains
  any cancellation-in-flight actor to a terminal state before resuming normal
  fault generation, avoids starting a cancellation without enough remaining
  steps, and `SimulateTrace` asserts that the trace does not end with
  cancellation still in flight.
- `SimulateOptions.Check` adds scenario-specific invariants over the trace and
  final actors. Base property checks always run.

Typical use:

```go
world := lifecycle.SingleMachineWorld(machine)
report := lifecycle.RunCampaign(world, lifecycle.CampaignConfig{
    Seeds:                []uint64{1, 7, 19, 42},
    MaxSteps:             32,
    MaxDuration:          5 * time.Second,
    Faults:               lifecycle.DefaultFaultProfile(),
    ConvergeCancellation: true,
})
if report.HasViolations() {
    shrunk, sim, _ := lifecycle.ShrinkFailingTrace(world, *report.FirstFailingTrace,
        lifecycle.SimulateOptions{RequireCancelConvergence: true},
        func(s lifecycle.Simulation) bool { return len(s.Violations) > 0 })
    log.Print(lifecycle.FormatTrace(shrunk, sim))
}
```

### Trace-level property coverage

| Property ID | Runtime assertion in `SimulateTrace` |
|---|---|
| `lifecycle.model_consistent` | `ValidateMachine` at world preparation; applied transitions target declared states; unknown event kinds, actors, identity effects, or malformed worlds are violations. |
| `lifecycle.no_acknowledged_operation_disappears` | Acked states (`AcknowledgedStates`, else `TerminalStates`) must have recovery outcomes exactly `{state}`; recovery and terminal operations leaving an acked terminal state are violations. Acknowledged non-terminal idle states (watch `clean`) may still begin a new operation; recovery must preserve them. |
| `lifecycle.terminal_operations_never_reactivate` | No transition may apply from a terminal state; recovery outcomes on terminal states must equal `{state}`; duplicate/delayed operations cannot reactivate a terminal record. |
| `lifecycle.reconciliation_is_idempotent` | On every restart, the runner computes `R(R(s))` from `RecoveryOutcomes` for every actor and requires set equality with `R(s)`. Chosen outcomes must be in the relation. Repeated restart events are generated and curated. |
| `lifecycle.cancellation_converges` | On machines declaring the property, every visited non-terminal state must have `cancelDistance >= 0` (same first-cancel then cancel/progress rule as `CheckCancellationConvergence`). With `RequireCancelConvergence`, ending with cancellation in flight at a non-terminal state is a violation; the generator drains to terminal. |
| `lifecycle.immutable_execution_identity` | `IdentityCreate` is allowed only from initial states; identity fields are seeded deterministically per actor/field and must not change; preserve transitions and recovery leave the identity snapshot unchanged; historical execution requires a frozen identity spec. |
| `lifecycle.historical_execution_cannot_mutate_live_state` | Every applied transition of a historical machine is checked against `HistoricalForbiddenEffects` (`live-output-branch`, `live-dedup`, `live-stats`, `egress`, `downstream`, `live-pipeline-state`). Existing alignment tests still check `client.HistoricalSideEffectPolicy`. |

Scenario-level auxiliary assertions in `internal/lifecycle/scenarios_test.go`
check trace fixtures the state tuples do not encode:

| Auxiliary property | Assertion |
|---|---|
| `scenario.backfill_job_identity` | The backfill item durable job id is assigned once and every dispatching/running/terminal-work item state has a persisted job id; reassignment is a violation. |
| `scenario.trigger_accounting` | Active ledger debit marker and deterministic published commit are derived from states/operations; double debit, double publish, and marker/state mismatch are violations. |
| `scenario.watch_commit_intent` | Pending commit id is kept across recovery, `finish_unknown`, `record_failed`, and duplicate retention; cleared on adopt/abort/publish; never replaced while pending; a new publish from clean gets a new id. |
| `scenario.job_skipped_writer` | Job records never enter `skipped`, because production has no writer; generated/curated traces cannot invent it. |
| `scenario` historical pair isolation | Original and replay historical actors keep distinct frozen identity maps; original terminal state is unaffected by replay. |

### Representative scenarios and tests

Generated campaigns (seeded valid operations plus weighted crash, restart,
duplicate, and delay faults) run over every single machine and these composed
worlds, all with their scenario checks:

| Scenario | World actors (recovery order) | Focus |
|---|---|---|
| `backfill_crash_cancel_restart` | `job`, `record`, `item` | `markStaleJobsFailed` before backfill resume; dispatch job-id persistence, cancel tracking, crash/restart reconcile, cancel convergence. Curated trace follows the audit example: create record → dispatch item/persist job id → crash → cancel/restart → reconcile → restart → inspect, plus a live job-cancel trace. |
| `publication_delivery_retry` | `delivery`, `subscriber` | delivery begin/complete retry, subscriber fail/deliver, crash/restart fixed points, duplicate terminal settlement, suppress/promote path. |
| `transaction_outcome_finish` | `outcome`, `journal` | finish journal crash points annotated `FaultAfterJournal`, `FaultAfterApply`, `FaultAfterMark`, `FaultAfterArtifacts`; rollback to staged; finish outcome authoritative; abort branch. Separate non-keyed rollback trace leaves outcome open. |
| `trigger_accounting` | `trigger` | debit/publish/complete, crash between writes, restore/retry, recognized published commit, double-debit/double-publish detection. |
| `job_cancel_recovery` | `job` | queued/running cancel to killed, startup/restart failure, terminal duplicate refusal, no invented skipped job. |
| `watch_journal` | `watch` | pending intent across crash/restart and ambiguous finish, adopt/clear on recovery, abort/conflict, commit id stability. |
| `historical_isolation` | `original`, `replay` | replay runs while original terminal record is unchanged; isolated effects only; distinct frozen identity; successful and failed replay. |

Executable runner tests in `internal/lifecycle/runner_test.go` and
`scenarios_test.go`:

- `TestGeneratedCampaignsPreserveProperties` (all 13 machines)
- `TestGeneratedFaultModesAreExercised`
- `TestGenerateTraceIsDeterministicAndValid`
- `TestGenerateTraceHonorsBounds`
- `TestGeneratedCancellationReachesTerminal`
- `TestDuplicateAndDelayFaultSemantics`
- `TestShrinkFailingTraceReproducesKnownBugs` (injected terminal
  reactivation, ack loss, non-idempotent recovery, identity rebinding,
  cancellation wedge, historical live effect; asserts 1-minimal shrink and
  shrink idempotence)
- `TestRunnerReproducesMutantBugFromGeneration` (generated campaign finds an
  injected terminal reactivation bug and shrinks the failing trace)
- `TestShrinkNonFailingTraceIsUnchanged`
- `TestFormatTraceIncludesViolations`
- `TestFormatCampaignFailureReportsSeedIterationAndMinimizedTrace`
- `TestCIGoldenSeedProfileIsReproducible` (fixed CI seeds pin generated
  traces by SHA-256 digest)
- `TestRepresentativeScenariosGenerated`
- `TestScenarioRestartHonorsRecoveryOrder`
- `TestScenarioBackfillCrashCancelRestart`
- `TestScenarioPublicationDeliveryRetry`
- `TestScenarioTransactionOutcomeFinish`
- `TestScenarioTransactionNonKeyedRollbackLeavesOutcomeOpen`
- `TestScenarioTriggerAccounting`
- `TestScenarioTriggerAccountingDetectsDoubleDebit`
- `TestScenarioJobCancelRecovery`
- `TestScenarioWatchJournal`
- `TestScenarioWatchDetectsCommitIDReplacement`
- `TestScenarioHistoricalIsolation`

### Seeds, runtime bounds, and CI integration

Default tests use seeds `1, 7, 19, 42, 73, 101, 2026, 24301` (the last is
`0x5eed`), `MaxSteps = 32`, and a 20-second wall-clock safety ceiling per
campaign. The default suite is fast (well under a second locally) and fully
deterministic; the wall-clock ceiling only bounds pathological runs.

Opt-in deeper runs are environment-driven:

| Variable | Meaning |
|---|---|
| `SANDMAN_LIFECYCLE_SEEDS` | Comma-separated uint64 seeds; replaces the default list. |
| `SANDMAN_LIFECYCLE_ITERATIONS` | Run seeds `1..N` when `SANDMAN_LIFECYCLE_SEEDS` is unset. |
| `SANDMAN_LIFECYCLE_MAX_STEPS` | Override per-trace `MaxSteps` (default 32). |
| `SANDMAN_LIFECYCLE_MAX_SECONDS` | Override campaign wall-clock ceiling in seconds (default 20). |

Example deeper run:

```sh
SANDMAN_LIFECYCLE_ITERATIONS=100 SANDMAN_LIFECYCLE_MAX_STEPS=80 \
  SANDMAN_LIFECYCLE_MAX_SECONDS=30 \
  go test -count=1 -timeout 120s ./internal/lifecycle
```

Normal `go test` keeps the fast default configuration above. In addition,
`make test-lifecycle` runs the dedicated bounded CI profile in
`./internal/lifecycle` (all machines, generated property/fault campaigns, and
all composed scenarios):

| Setting | Default | Override |
|---|---|---|
| Seeds | `1..32` (`SANDMAN_LIFECYCLE_ITERATIONS=32`) | `LIFECYCLE_SEEDS=...` or `SANDMAN_LIFECYCLE_SEEDS=...` |
| Max steps per trace | `64` | `LIFECYCLE_MAX_STEPS=...` or `SANDMAN_LIFECYCLE_MAX_STEPS=...` |
| Campaign wall-clock ceiling | `30s` | `LIFECYCLE_MAX_SECONDS=...` or `SANDMAN_LIFECYCLE_MAX_SECONDS=...` |
| `go test` timeout | `5m` | `LIFECYCLE_TIMEOUT=...` |

The `correctness` job in `.github/workflows/go.yml` runs this target as its
own step on every push and pull request; the build job and nightly workflow
also run the fast default suite through `go test ./internal/...`. The profile
stays bounded: 32 seeds × 64 steps with a 30s per-campaign wall-clock ceiling
and a 5m test timeout (roughly 3–4 seconds locally), and
`-count=1` prevents a cache hit from masking a regression. No retry or
`continue-on-error` is used.

On a violation, `FormatCampaignFailure` prints:

- `campaign failure: seed=<seed> iteration=<n> traces=<n> steps=<n> faults=<map>`
  (iteration is the one-based seed position in the campaign);
- a `reproduce: SANDMAN_LIFECYCLE_SEEDS=<seed> SANDMAN_LIFECYCLE_MAX_STEPS=<n>`
  line naming the test to rerun;
- the original `FormatTrace` (events, actor states, violations); and
- the 1-minimal trace from `ShrinkFailingTrace`, labeled
  `minimized trace: events=<n> (from <n>)`.

Reproduce a reported failure with the same test and seed, for example:

```sh
SANDMAN_LIFECYCLE_SEEDS=7 SANDMAN_LIFECYCLE_MAX_STEPS=64 \
  go test -count=1 -run 'TestGeneratedCampaignsPreserveProperties|TestRepresentativeScenariosGenerated' \
  ./internal/lifecycle
```

Use `go test -count=1 -run '<TestName>/<subtest>' ./internal/lifecycle` to
target the exact failing machine or scenario. The same environment variables
are honored by `make test-lifecycle`; deeper local runs can use
`SANDMAN_LIFECYCLE_ITERATIONS=100 make test-lifecycle` or
`LIFECYCLE_SEEDS=1,7,42,24301 make test-lifecycle`.

The CI seed policy is deterministic and live-editable in the `Makefile`
(`LIFECYCLE_ITERATIONS`, `LIFECYCLE_SEEDS`, `LIFECYCLE_MAX_STEPS`,
`LIFECYCLE_MAX_SECONDS`, `LIFECYCLE_TIMEOUT`). `ci_test.go` independently pins
a fixed golden profile (seeds `1, 7, 19, 32, 42, 101, 2026, 24301`, 64 steps)
to a SHA-256 digest of generated traces and `FormatTrace` output, so a Go
upgrade or accidental nondeterminism cannot silently drift CI results. When
changing seeds/runtime budget, keep the defaults bounded, run
`make test-lifecycle`, and only update `ciGoldenDigest` when a model or
generator change is intentional (the test prints the new digest on mismatch).
Local verification also runs `go test -race -count=1 ./internal/lifecycle`,
`go vet ./...`, and `golangci-lint run --timeout=5m`.

## Gaps and ambiguities after .2.29 / for .2.30

These are real production gaps or model approximations, not hidden promises:

1. **Job `skipped` has no writer.** `jobs.StateSkipped` is accepted by
   `jobs.IsTerminal` and manifests and mapped from job→backfill item, but no
   production job-record transition setting job state to `skipped` was found.
   The model lists it terminal with no incoming transition; the generator has
   no transition to it, and `scenario.job_skipped_writer` fails any trace that
   enters it. Production gap remains until a writer is added or vocabulary is
   narrowed.
2. **Conditional transitions remain nondeterministic.** Guards (active count,
   durable job existence, `Notify`, finished outcome present, request cancel
   flag, subscriber-resolved) are described in transition text, not executable
   predicates. Generated composite worlds treat cross-machine guards as
   allowed nondeterministic outcomes; curated traces respect the real sequence
   (for example subscriber deliver before delivery complete). Scenario checks
   cover trigger markers, watch commit id, and backfill job-id assignment, but
   not all guards. `.2.30` should decide whether guards become first-class
   model fields.
3. **Trigger ledger remains only partially modeled.** The runner adds
   `scenario.trigger_accounting` over derived per-unit phases, debit marker,
   and published-commit evidence, plus restore/recognize/double-debit tests.
   Numeric `Accum`, `Processed` replay guard, the 1024-entry compaction floor,
   legacy ledger migration, and the “same commit retargeted to another branch
   is a distinct delivery” rule are still outside the model and need separate
   production fixtures.
4. **Crash-in-window persistence ordering is still abstracted.** Crash/restart
   events are injected at atomic model boundaries; the transaction curated
   trace annotates `FaultAfterJournal`, `FaultAfterApply`, `FaultAfterMark`,
   and `FaultAfterArtifacts`, and watch/trigger/backfill traces place crashes
   between modeled steps. Intermediate half-written files, index add-before-save
   ordering, and filesystem errors remain the domain of the persistence fault
   suite, not this runner.
5. **Recovery relation still over-approximates retryable outcomes.** The runner
   checks relation closure `R(R(s)) == R(s)`, outcome membership, fixed points,
   and repeated restarts, but does not verify durable evidence for every
   generated outcome. Curated traces pin realistic outcomes (delivering stays
   delivering, journaled rolls back to staged, cancelled settles); exhaustive
   evidence fixtures remain `.2.30` work.
6. **Subscriber terminal guard is caller-side.** Unchanged production gap:
   `MarkSubscriberFailed` / `MarkSubscriberDelivered` /
   `MarkSubscriberSkipped` do not reject terminal entries; terminal
   immutability is an operation-language property, not a hard helper guard.
7. **Publication legacy `""` and compacted tombstones.** Generated delivery
   sequences include the legacy state and curated traces cover
   suppress/promote and retry; compaction to `.compacted/<key>.json` and the
   live/compacted coexistence crash window are still representation concerns
   outside the state tuple.
8. **Watch has no terminal state and per-attempt identity.** The model still
   has no terminal state; `scenario.watch_commit_intent` now asserts the
   pending commit id is preserved across recovery/ambiguous finish, never
   replaced while pending, and cleared on adopt/abort/publish, with a mutant
   replacement test. Corrupt journal `ErrJournalCorrupt`/`RebuildState` and
   target mismatch remain explicit error paths outside the model.
9. **Transaction outcome rejection on non-keyed requests.** The keyed outcome
   path is modeled; `TestScenarioTransactionNonKeyedRollbackLeavesOutcomeOpen`
   covers the non-keyed rollback semantics at trace level (outcome stays
   open/absent, journal returns to staged). The production keyed guard and
   absent-vs-open outcome representation are still not first-class model
   transitions.
10. **Transaction attempt phases are derived.** The model still represents
    `journaled`/`applied`/`finished` as derived phases; curated traces cover
    crash points, `finished` wins over stale artifacts, and rollback to staged.
    Durable journal fixture construction and reverse-order partial rollback
    retry remain production-test concerns.
11. **Historical execution: user external effects and identity evidence.**
    Two-actor `original`/`replay` isolation, distinct frozen identity maps,
    and successful/failed replay are now generated and curated. There is still
    no separate attempt/lineage machine for original-manifest immutability;
    carried-output identity mismatch rejection, pinned/unknown digest evidence,
    and arbitrary user-command external writes remain outside the model.
12. **Backfill legacy v1 migration mutates frozen plan once.** The runner
    checks job-id assignment persistence/reassignment via
    `scenario.backfill_job_identity` and exercises dispatch/adopt/cancel/restart
    sequences. Legacy v1 reconstruction guard, destination-branch conflict, and
    policy mismatch before dispatch still need production fixtures; generated
    item recovery can over-approximate terminal outcomes without modeling the
    job record link.
13. **Recovery index and startup order are cross-machine.** Composite worlds
    encode startup order in `RecoveryOrder`: job startup repair before backfill
    resume, transaction outcome/journal reconcile first, trigger deliveries
    before commit delivery/subscriber repair. Restart events still apply each
    actor's relation independently; causal cross-record updates (job failure
    driving item failure, delivery completion waiting for subscribers) are not
    encoded and remain curated/fixture concerns.
14. **Orphan checkpoint ref snapshot is derived and intentionally mutable.**
    Generated runs exercise missing/corrupt/valid load transitions and
    incremental scans; `recovery/orphans.json` durability and changed/append/
    retarget/repo-added scan conditions remain production fixtures.
15. **Cross-machine effects are not one product automaton.** Multi-actor
    worlds share crash/restart and duplicate/delay faults plus per-actor
    operations and scenario checks, but the state space is still a tuple of
    independent machine states. Cross-machine guards and causal outcomes are
    pinned only in curated traces, not enforced as one product automaton.
16. **Resolved production mismatch: `PublishFailure` terminal immutability.**
    Model review originally found that `Recorder.PublishFailure` could rewrite
    an already terminal `success` record. This was fixed in `757d010`:
    `PublishFailure` now returns `ErrAlreadyTerminal` for terminal
    `success`/`skipped` records and leaves state, reason, finished timestamp,
    and persisted stages unchanged; `PublishAndRecord` ignores the expected
    `ErrAlreadyTerminal`. `TestPublishFailurePolicy` covers the guard.
17. **Runner cannot catch missing production tests by itself.** The runner
    validates model definitions and trace invariants over abstract durable
    state; it does not read JSON files, repositories, or job/backfill records.
    Code-boundary alignment tests remain responsible for symbol/constant
    drift, and real repository/disk fixtures are still required for
    persistence ordering, compaction, trigger ledger compaction, and
    historical carried-output rejection.
