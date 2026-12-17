# Lifecycle state-machine models and properties (M6)

This document describes the reusable lifecycle model definitions in
`internal/lifecycle` (bead `sandman-9j9.2.28`) and maps them to the durable
state constants and recovery boundaries in the daemon. The models are
deterministic, stateless definitions (no package-level mutable state) and are
shared by the model tests and the generated-sequence runner added by
`sandman-9j9.2.29`.

Normative behavior remains [correctness-invariants.md](correctness-invariants.md)
and [recovery-indexes.md](recovery-indexes.md). The model mirrors those
guarantees; it does not replace the production state machines.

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
  `ErrAlreadyTerminal`. `PublishFailure` preserves `killed` and appends the
  failure reason; the result state is unchanged or becomes failure before the
  terminal update, so it is not modeled as a state transition.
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

No generated operation-sequence runner exists yet; `.2.29` can enumerate
valid `Transition`/`RecoveryRule` edges and inject crashes at the declared
boundaries, using `CheckModel` and the `Check*` helpers as assertions.

## Gaps and ambiguities for .2.29 / .2.30

These are real production gaps or model approximations, not hidden promises:

1. **Job `skipped` has no writer.** `jobs.StateSkipped` is accepted by
   `jobs.IsTerminal` and manifests and mapped from job→backfill item, but no
   production job-record transition setting job state to `skipped` was found.
   The model lists it terminal with no incoming transition. The generated
   runner must not invent it unless a writer is added or the vocabulary is
   narrowed.
2. **Conditional transitions are modeled as nondeterministic edges.** Examples:
   backfill record `cancel_request` vs `cancel_immediate`, backfill item
   `cancel_dispatching_no_job` vs `cancel_track_job`, publication `suppress`
   vs explicit `promote`, transaction journal `rollback` vs recovery. Guards
   (active count, durable job existence, `Notify`, finished outcome present,
   request cancel flag) are described in transition descriptions but not yet
   executable predicates. `.2.29` must either track the auxiliary durable
   state or treat these as allowed nondeterministic outcomes; `.2.30` should
   decide whether guards become first-class model fields.
3. **Trigger ledger is only partially modeled.** `Accum` is numeric, and
   processed source-delivery identities (`Processed`) are a replay guard not a
   state enum. The model covers the per-unit journal/debit/publish/ack phases,
   not aggregate accounting, the 1024-entry compaction floor, legacy ledger
   migration, or the “same commit retargeted to another branch is a distinct
   delivery” rule. `compactTriggerLedger` retention must be tested separately.
4. **Crash-in-window persistence ordering is abstracted.** Transitions assume
   each persisted step is atomic. Tests inject crashes between steps at known
   boundaries (publication after-intent/after-head/after-delivery-jobs,
   transaction `FaultAfter*`, trigger pending/debit/publish/complete, watch
   pending/finish, delivery index active/terminal ordering), but the model does
   not encode intermediate half-written files. `.2.29` should drive fault
   injection at those named boundaries, not between arbitrary model edges.
5. **Recovery relation over-approximates retryable outcomes.** `From → To`
   includes both progress and retry-stays (for example delivery `pending` →
   `{pending, delivering, delivered, suppressed, dropped}`). That preserves
   idempotence `R(R(s)) == R(s)` but does not check that each concrete retry
   follows durable evidence; `.2.29` must pair recovery outcomes with real
   state fixtures (commit on branch, terminal job record, deterministic
   trigger description).
6. **Subscriber terminal guard is caller-side.** `MarkSubscriberFailed` /
   `MarkSubscriberDelivered` / `MarkSubscriberSkipped` do not themselves check
   terminal state; delivery consumption relies on `SubscriberResolved`.
   A direct out-of-order call is not prevented by the record methods. Terminal
   immutability property is therefore a property of the intended operation
   language, not a hard guard in every helper.
7. **Publication legacy `""` and compacted tombstones.** Legacy never-started
   records have persisted `State == ""` (treated active by the index); the
   model includes `""` as a legacy state. Compaction to `.compacted/<key>.json`
   is a representation of loaded terminal `delivered`/`suppressed` states, not
   a separate state; `.2.29` should still test compaction/load idempotency and
   the crash window where live and compacted records coexist.
8. **Watch has no terminal state and per-attempt identity.** A watch engine
   lifetime alternates `clean` and `pending`; corrupt journals are an explicit
   error requiring `--rebuild-state`, and target mismatch is a configuration
   error. The pending commit id is not part of the journal target identity;
   `.2.29` should assert commit id is never replaced while pending and that
   finished pending commits are adopted rather than republished.
9. **Transaction outcome rejection on non-keyed requests.** `reject` saves a
   rejected outcome only when an idempotency key is present; otherwise the
   outcome remains open or absent and the staged transaction is rolled back.
   The model collapses the keyed durable outcome path; `.2.29` must cover the
   non-keyed rollback path separately.
10. **Transaction attempt phases are derived.** `journaled`, `applied`, and
    `finished` are combinations of `journal.json`, operation record state, and
    outcome status, not one enum. Recovery from `applied` may roll back to
    `staged`, remain applied for coordinator resume, or observe an already
    finished outcome; `.2.29` should check the finished-outcome-wins cleanup
    and reverse-order rollback idempotence with real fixtures.
11. **Historical execution: user external effects and identity evidence.**
    The policy model covers Sandman-managed surfaces only; arbitrary writes by
    user commands are outside it. `ExecutionIdentity.ImageDigest`/`ImageDigest`
    may be an explicit unknown filled once from observed digest after
    execution; a pinned digest is never overwritten. `OutputCommit`,
    `StatsCommit`, `ExecutionStarted`, and datum result evidence are
    operational fields outside the declared immutable identity set. Replay
    original-record/manifest immutability is asserted at code-boundary level
    but not yet modeled as a separate attempt/lineage machine; `.2.29` should
    exercise replay/failed-only lineage and carried-output identity mismatch
    rejection.
12. **Backfill legacy v1 migration mutates frozen plan once.** Legacy items
    without frozen fields write the reconstructed frozen plan once at dispatch
    under a guard; the model treats the first assignment as
    `dispatch_assign` identity creation. A populated frozen plan must never be
    recomputed; destination-branch conflict and policy mismatch fail the item
    before dispatch. `.2.29` should inject a crash between job save and item
    update (same JobID adoption) and between item dispatching and job record
    creation (orphan re-dispatch).
13. **Recovery index and startup order are cross-machine.** The derived
    unresolved delivery index’s add-before-save / save-before-remove crash
    ordering is represented by delivery transitions plus the store
    boundaries, not its own machine. `Coordinator.RunStartup` ordering
    (transactions rollback → index rebuild → orphan surface → restore
    background → operation journals → trigger deliveries → commit deliveries)
    is documented here and must be respected by the `.2.29` runner when it
    composes machines.
14. **Orphan checkpoint ref snapshot is derived and intentionally mutable.**
    `valid` is the only converged state; refs change normally on incremental
    scans. Report durability (`recovery/orphans.json`) and incremental scan
    conditions (unchanged/append-only/retarget/repo-added) are code boundary
    and fixture concerns for `.2.29`, not state transitions here.
15. **Cross-machine effects are not composed in one product automaton.**
    A delivery drives subscriber jobs (`publication.delivery` ↔ `job.execution`
    ↔ `publication.subscriber`), a backfill item drives a historical job, and
    trigger publication creates a commit delivery. Each machine is verified
    separately; `.2.29` sequences across machines will need shared fixtures
    (repo/commit/branch/job/backfill records) rather than pure state tuples
    alone.
