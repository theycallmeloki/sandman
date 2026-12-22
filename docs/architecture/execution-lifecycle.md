# Execution lifecycle

Status: Stable — architecture contract for managed job creation, frozen
execution intent, dispatch, settlement, cancellation, and historical modes.

This document describes the architecture of a managed execution from durable
request creation through terminal settlement and publication, and states the
guarantees, boundaries, failure/recovery behavior, enforcing tests,
compatibility expectations, and limitations for that lifecycle. The normative
behavioral authority remains [correctness-invariants.md](correctness-invariants.md);
the reusable state-machine models and generated trace properties are in
[lifecycle-models.md](lifecycle-models.md), and one job's orchestration
boundary is in [architecture-runjob.md](architecture-runjob.md). This page
synthesizes those contracts rather than redefining them.

Related decisions: [ADR 0001](../adr/0001-input-binding-late-binding-replay.md)
(input binding, retarget identity, replay, manifests),
[ADR 0002](../adr/0002-immutable-execution-plan.md) (immutable plan and mode
defaults), [ADR 0017](../adr/0017-durable-publication-delivery-and-recovery.md)
(publication order, delivery ledgers, recovery),
[ADR 0020](../adr/0020-historical-execution-isolation-and-side-effect-boundaries.md)
(historical mode isolation), and
[ADR 0022](../adr/0022-quality-gated-outcomes-and-managed-output-disposition.md)
(deadlines, quality-gated outcomes, managed output disposition).

## Guarantees

### Frozen intent before dispatch

Every execution-creation path — normal trigger, manual run, transaction head,
replay, failed-only replay, backfill, service, and spout — builds and persists
a validated schema-version-1 execution plan before dispatch. The plan fixes
mode, pipeline version and specification commit, image identity/digest,
complete per-leaf input bindings, cache policy, output branch, side-effect
policy, resources, and redacted transform intent, plus a deterministic
`executionPlanHash`. Loading a job validates a present plan and refuses an
invalid or hash-mismatched plan; dispatch consumes the plan's request,
bindings, output branch, cache policy, and side-effect policy. Plan-versus-
execution contradiction is a structured mismatch error, never a fallback to
current pipeline state.

Repo-scoped input leaves are bound once at durable job-request creation to
their watched repository/branch and exactly one immutable commit id (or an
explicitly empty side). Dispatch, queue wait, restart, retry, and replay load
those recorded bindings and never re-resolve branch heads; see
[exact input-set semantics](correctness-invariants.md#2-exact-input-set-semantics-and-immutable-input-bindings)
and ADR 0001. A branch retarget preserves the commit record's origin branch,
while every job, trigger, and manifest uses the watched binding identity.

### State progression and settlement

A managed job progresses from queued to running to a terminal state in the
accepted vocabulary (`success`, `failure`, `killed`, `skipped`). Terminal
settlement is recorded durably before output publication, duplicate terminal
settlement is refused rather than overwriting evidence, and restart recovery
settles jobs that were queued or running when the daemon died as `failure`
with reason `daemon restarted mid-job`. The lifecycle model lists `skipped`
as an accepted terminal state even though current production has no writer for
it; generated sequences do not invent that transition.

Terminal job evidence separates independent outcome dimensions —
`execution`, `dataQuality`, and `publication` — so a job that ran, a quality
result, and whether output reached a branch remain distinguishable. A job that
opens an output revision marks it as managed, and every terminal path that
does not publish moves that revision to an explicit terminal lifecycle
(`abandoned`, `retained`, or `discarded`) instead of leaving an open managed
commit for recovery to guess about. See
[deadlines, cancellation, and quality-gated outcomes](correctness-invariants.md#11-deadlines-cancellation-and-quality-gated-outcomes).

### Failure propagation and graph settlement

Failure is graph-wide and explicit. An upload failure is all-or-nothing; a
datum failure preserves successful datums' output in the failed job's output
commit while leaving failed datums out; configured datum retries and the
error command are honored first. A failed upstream stage causes every
downstream stage to record a failed job with the propagated reason without
executing it, while each stage still finishes its empty revision so the
failure reaches every DAG stage. Propagation resolves the producer from the
persisted request, never from a newer branch head. See
[failure propagation and graph-wide settlement](correctness-invariants.md#4-failure-propagation-and-graph-wide-settlement).

### Branch conflict, publication, and delivery

Publishing a revision is one ordered primitive shared by pipeline output,
direct commit finish, spout, size-trigger, git, cron, and statistics
producers: fill the open commit, persist a pending delivery intent keyed by
`(repo, branch, commit id)`, finish the commit with an expected-head
compare-and-swap and branch ref advance, then consume the per-subscriber
delivery ledger. The ledger records `pending`, `delivered`, `failed`, and
`skipped` per subscriber with attempts and metadata, and a subscriber's
downstream job record is persisted before that subscriber is marked
delivered. An already delivered revision cannot replay its wave. See
[publication, delivery, and suppression](correctness-invariants.md#5-publication-delivery-and-suppression).

Ordinary branch finishes refuse a stale head explicitly with expected and
actual heads and leave the open commit untouched. Managed pipeline outputs
may re-parent under the output-repository lock and retry a bounded number of
times to keep one linear branch, but a racing external writer can still
produce a stale-head refusal and is never silently merged. See
[branch expected-head conflict and retarget](correctness-invariants.md#1-branch-expected-head-conflict-and-retarget-contract).

### Deadlines, cancellation, and quality gates

One shared execution context per job carries the armed whole-job deadline and
cancellation into transform dispatch, output preparation, quality evaluation,
quarantine writes, egress, and settlement. Deadline expiry or cancellation
settles deterministically as `killed` with all-or-nothing empty output, no
downstream wave, no partial output, and no quarantine write; late quality,
egress, or settlement results never override that precedence. Every exit path
releases placement leases/devices, quota reservations, the pipeline gate, and
running handles. Structured timeout evidence is persisted before publication
and survives restart.

Zero-datum and partial-failure jobs are quality-evaluated before publication.
An unresolved input pairing is not legitimate empty data, a failed quality
gate never reaches production, and fail-closed evaluation or report-persistence
errors suppress production and abandon the managed output commit.

### Historical modes and backfill

Replay, failed-only replay, and backfill are historical executions. Their
plans disable every Sandman-managed live side effect (egress, statistics,
downstream propagation, shared dedup mutation, live pipeline state/health),
use an isolated cache namespace and isolated output branch, and are validated
at dispatch and settlement. Replay reproduces recorded bindings, archived
pipeline version, transform snapshot, and pinned image digest into a new job;
it never mutates the original job or manifest. Backfill freezes the complete
plan at acceptance, persists each item's durable job id before creating the
job record, executes only direct planned jobs with bounded concurrency, and
cancels gracefully without killing running jobs. See
[historical execution isolation, replay, and backfill](correctness-invariants.md#3-historical-execution-isolation-replay-and-backfill)
and [reproduce and replay](../guides/reproduce-replay.md).

Historical isolation covers only Sandman-managed effects. Transform commands
are not sandboxed for external writes, and an expired deadline cannot
retroactively stop an external side effect a transform already started.

### Trigger and watch admission

Trigger accounting is durable and replay-protected: a size trigger uses one
atomic version-2 per-trigger ledger with pending threshold-unit journals
written before the debit; a failed firing restores its unit and keeps the
pending record, and recovery recognizes an already-published deterministic
trigger commit without double debit or double publication. Trigger decisions
use the active-job index's exact in-flight/terminal set rather than scanning
history. Watch publication keeps a pending commit intent across ambiguous
finish outcomes; a stale-head conflict aborts the intent and retries from the
new head without losing local changes. See
[trigger accounting and replay protection](correctness-invariants.md#6-trigger-accounting-and-replay-protection).

## Boundaries and scope

In scope: managed pipeline lifecycle and creation modes; frozen execution
plans and input bindings; queued/running/terminal jobs; output commitment and
managed output disposition; publication, downstream fan-out, and delivery
consumption; failure propagation and graph settlement; deadlines,
cancellation, and quality-gated outcomes; replay, failed-only replay, and
backfill; trigger/watch admission that creates jobs or revisions.

Adjacent responsibilities stay with their authorities:

- Durable state, journal replay, recovery indexes, backups, and migrations:
  [durability.md](durability.md), [state ownership](../operations/state-ownership.md),
  and [recovery indexes](../operations/recovery-indexes.md).
- Plan, manifest, per-datum, quality, assessment, and provenance evidence:
  [provenance.md](provenance.md) and [ADR 0010](../adr/0010-reverse-provenance-index.md).
- Wire, record, backup, and mixed-version compatibility:
  [compatibility.md](compatibility.md).
- Security, auth, and secret isolation: [authentication and trust boundary](../operations/authentication.md)
  and [ADR 0023](../adr/0023-private-network-trust-and-secret-isolation.md).
- Direct peer/ad-hoc execution (`sandman run`) is a streaming container
  session, not a managed pipeline job; it has no queued pipeline lifecycle,
  retry, or manifest contract.

Publication and branch locks are in-process daemon locks over one state
directory. They serialize writers inside one control plane, not across daemons
or repositories.

## Failure and recovery semantics

| Failure or interruption | Behavior | Recovery |
| --- | --- | --- |
| Stale head at finish | Explicit refusal with expected/actual heads; open commit and ref unchanged; no delivery. Managed pipeline output retries bounded re-parenting; ordinary writer never auto-merges. | Retarget the open commit to the current head and finish again. |
| Missing, duplicate, mismatched, unsupported, or unloadable input binding | Execution request fails explicitly; no fallback to current heads or definitions. An initially empty side stays empty. | Correct the request/definition or create a new request; recorded bindings remain immutable for existing jobs. |
| Datum failure / upload failure | Datum failure keeps successful datum output in the failed output commit and records the datum reason; upload failure publishes an empty finished commit and fails the job. Retries/error command run before failure. | Start a new run/retry workflow; there is no automatic job resume or DAG retry. |
| Provisioning, missing output repository, or context-preflight failure | Job fails with reason; provisioning failure converges the pipeline to `crashed`; deleted output repo fails the affected job without crashing the scheduler; context refusal writes no output commit and leaves the pipeline running. | Update the pipeline, recreate the repository, or supply a later input/corrected context pack. |
| Deadline expiry or cancellation | Settles `killed` with empty output, no downstream wave, no quarantine, durable timeout evidence, and all resources released; late results cannot override. | Inspect timeout/evidence and start a new run if desired. |
| Quality-gate or report failure | Production publication suppressed, managed commit abandoned or quarantined per policy, job fails with quality reason; quarantine persistence failure fails closed. | Fix data/quality configuration and rerun; prior production head remains. |
| Backfill cancel or restart | Cancel records `CancelRequested`, stops dispatch, skips pending items, and waits for active jobs; it does not kill running jobs. Restart preserves durable item/job ids and reconciles terminal jobs. | Resume from the durable record; re-dispatch only dispatching items without a durable job record. |
| Watch ambiguous finish or conflict | Pending commit intent may be retained; conflict abandons the intent and retries from the new head. Corrupt journal is an explicit error. | Adoption/cleanup on recovery or rebuild through the documented journal repair path. |
| Daemon crash mid-job | Startup marks queued/running jobs failed with restart reason, retaining observed evidence, bindings, and lineage; it never marks them successful or re-executes them. | Use retry/replay/backfill workflows explicitly. |

Startup reconciliation order and idempotent recovery of deliveries, triggers,
transactions, and managed commits are specified in
[recovery expectations](correctness-invariants.md#9-recovery-expectations-bounded-indexes-and-state-ownership)
and [durability.md](durability.md). Replay creation deduplicates an identical
queued/running/successful replay but creates a new linked attempt after a
failed or killed replay; missing archived versions, digests, bindings, or
carried outputs fail explicitly.

## Implementation layout

The root daemon job lifecycle is split by responsibility: durable record and
outcome projection (`job_record.go`, `job_outcome.go`), persistence and reads
(`job_store.go`, `job_read.go`, `job_index.go`, `job_query.go`,
`job_output_index.go`), live runtime/gate/cancellation/retention/completion
(`job_runtime.go`, `job_gate.go`, `job_cancel.go`, `job_retention.go`,
`job_completion.go`), trigger/pairing/active provenance (`job_trigger.go`,
`job_pairing.go`, `job_active_index.go`), and restart/recovery
(`job_recovery.go`). Non-job administration lives beside it in
`pipeline_state.go`, `state_admin.go`, and `commit_admin.go`.

Pure lifecycle rules live in `internal/jobs` (terminal vocabulary, outcome,
timeout evidence, recorder/settlement), `internal/execution` (`input_match.go`
subscription and pairing), and `internal/scheduler` (`gate.go` FIFO gate and
active/output/subscriber indexes); durable publication and startup recovery
remain in `internal/publication` and `internal/recovery`.

## Enforcing tests

Behavioral contracts are pinned across bounded package, workflow, and
fixture-map suites:

- Plans, manifests, and bindings: `TestExecutionPlanCreatedForNormalManualAndTransaction`,
  `TestPlanBuildersFreezeCallerStateAndCloneIsDeep`,
  `TestPlanRejectsEveryUnsafeHistoricalSideEffectAndCacheOverride`,
  `TestExecutionPlanLoadValidationAndLegacyCompatibility`,
  `TestPlanSecretRedaction`, `TestPlanRoundTripIdentityAndDeterminism`,
  `TestJobManifestLifecycleAndImmutability`,
  `TestADRInputBindingFreezesRequestAndRetargetIdentity`,
  `TestInputBindingRetargetPreservesWatchedBranchAndCommit`,
  `TestQueuedJobDoesNotReadLaterHead`,
  `TestInitiallyEmptySideStaysEmptyAndPairingStillRuns`,
  `TestRestartAndReplayPreserveBindings`.
- Failure propagation and publication ordering: `TestFailurePropagationReachesAllDownstreamStages`,
  `TestFailedJobFailsDownstream`, `TestPropagationUsesPersistedRequest`,
  `TestFailedJobPreservesSuccessfulOutputs`,
  `TestUnprovisionableEnvironmentCrashes`,
  `TestPublicationCrashAfterHeadDeliversOnce`,
  `TestPublicationCrashBeforeHeadLeavesNothing`,
  `TestPublicationRestoreReconcileCreatesEachJobExactlyOnce`,
  `TestInterruptedDeliverySkipsAlreadySpawnedPipelines`,
  `TestPublicationSameBranchSerialized`, `TestPublicationSameCommitRacesSafely`.
- Deadlines, cancellation, quality, and managed commits:
  `TestDeadlineCancellationPrecedenceSettlementDeadlineBeforePublicationPublishesEmptyKilledRevision`,
  `TestJobDeadlineTimeoutSettlesKilledWithStructuredEvidenceAndReleasesResources`,
  `TestTotalDeadlineTakesPrecedenceOverLongerPhaseTimeout`,
  `TestZeroDatumQualityFixtures`, `TestJobOutcomeIndependentDimensions`,
  `TestPartialFailureQualityEvaluationBeforePublication`,
  `TestQualityGateFailureQuarantinesOutputAndBlocksProduction`,
  `TestQualityQuarantineWriteFailureFailsClosed`,
  `TestManagedOutputCommitLifecycleRejectedQualityJobAbandonsManagedOutputCommit`,
  `TestManagedOutputCommitLifecycleStartupRecoveryAbandonsTerminalRejectedOpenCommit`,
  `TestManagedOutputCommitLifecycleManagedCommitRetainedPartialRecoveryUploadsStagedOutput`.
- Replay, failed-only replay, backfill, and historical isolation:
  `TestReplayFullUsesRecordedVersionDigestAndLinkedBranch`,
  `TestReplayRefusesCurrentHeadFallbackWhenVersionMissing`,
  `TestReplayFailedOnlyCarriesOriginalImmutableOutputs`,
  `TestReplayFailedOnlyRejectsWrongVersionCarriedOutput`,
  `TestReplayQualityFailureIsolatesLiveState`,
  `TestReplayRetryAndRestartLineage`,
  `TestBackfillUsesFrozenVersionAfterUpdateAndRestart`,
  `TestBackfillCancelRestartIdempotentCrossFeature`,
  `TestBackfillMultiInputExplicitJoinAndZeroDatumRejection`,
  `TestHistoricalExecutionIsolatesEgressDownstreamStatsHealthAndDedup`,
  `TestHistoricalPolicyLineageAndNamespaceCannotRedirectToLive`.
- Trigger and watch durability: `TestTriggerDurabilityCrashAfterDebitBeforePublish`,
  `TestTriggerDurabilityFailedDeliveryRetainsPending`,
  `TestTriggerLedgerCompactionRetainsUnresolved`,
  `TestWatchSimultaneousWritersConverge`,
  `TestConflictAbandonsOpenCommitAndRetriesFromNewHead`.
- Extracted lifecycle boundaries and recovery seams: `job_paths_parity_test.go`
  (runtime timeout evidence and gate wrapper), `job_pairing_parity_test.go`
  (input pairing adapters, cross-pairing consistency, provenance expansion),
  `job_recovery_parity_test.go` (managed-output reconciliation, restart stale
  repair/indexes, backup-restore job lifecycle), `job_admin_parity_test.go`
  (pipeline state transitions, metadata corruption/reset, job-store plan and
  metadata-failure isolation), `internal/jobs/timeout_test.go`,
  `internal/execution/input_match_test.go`, and
  `internal/scheduler/gate_test.go`.
- Orchestration collaborators: `runjob_orchestration_test.go` covers
  input-preparation, placement cancellation, provisioning, output-start,
  merge, repository-deletion, dispatch, and settlement failure seams.
- Lifecycle model properties: `TestModelDefinitionsAreConsistentAndCovered`,
  `TestGeneratedCampaignsPreserveProperties`, `TestRepresentativeScenariosGenerated`,
  `TestScenarioBackfillCrashCancelRestart`,
  `TestScenarioPublicationDeliveryRetry`, `TestScenarioJobCancelRecovery`,
  `TestScenarioWatchJournal`, `TestScenarioHistoricalIsolation`,
  `TestBoundariesReferenceExistingCode`,
  `TestMachineStatesAlignWithRealConstants`.
- Cross-feature fixture maps and CI selectors:
  [historical-execution-regressions.md](../contributing/historical-execution-regressions.md),
  [historical-execution-fixtures.md](../contributing/historical-execution-fixtures.md),
  [workflow-invariants.md](../contributing/workflow-invariants.md),
  `make test-historical-execution`, `make test-lifecycle`,
  `make test-workflow-invariants`, and the `correctness` CI job selected in
  [correctness invariants enforcement](correctness-invariants.md#16-enforcement-and-ci).

## Compatibility expectations

- Execution plans are schema version 1 only; parsing is strict and rejects
  unknown fields, trailing JSON, missing required fields, and newer schema
  versions. New fields or modes require a schema-version change. Legacy
  job records without a plan remain readable and executable through their
  persisted request compatibility path; new records always write a plan and
  hash.
- Input-binding version 1 is the only written schema for new records. Legacy
  version-0 records use the documented bounded match-by-origin path and fail
  when watched identity cannot be reconstructed; future binding versions are
  rejected. An explicit empty side stays empty in every version.
- Manifests are immutable schema version 1 once assigned on the first terminal
  save; new evidence requires a schema-version change and replay/retry lineage
  is additive on the new job's manifest. Side-effect policies and outcome
  dimensions are additive persisted fields; legacy records derive defaults on
  read without mutation.
- Wire and JSON responses follow additive schema rules and shared error
  envelopes; refusal statuses and typed errors are part of the contract. See
  [compatibility.md](compatibility.md),
  [cross-release compatibility matrix](../reference/compatibility.md), and
  [JSON output contracts](../reference/json-contracts.md).

## Limitations

- No automatic DAG-level retry, dead-letter queue, failed-job resume, or
  automatic recovery of a crashed pipeline or deleted output repository; those
  require an explicit update, repair, or new run.
- No automatic merge, rebase, or unbounded retry for ordinary branch writers;
  the pipeline output linearization is bounded and is not a general merge
  service. Locks are daemon-local; there is no cross-daemon, cross-repository,
  or cross-branch atomic completion.
- Historical modes isolate only Sandman-managed side effects; transform
  external writes are not sandboxed, intercepted, observed, or rolled back.
  Timeout/cancellation cannot unsend an external effect already started.
  Replay requires retained immutable pipeline versions, pinned digests,
  reachable bound commits, and recorded evidence; missing evidence fails
  explicitly.
- Backfill downstream policies are planning-impact previews; execution runs
  direct planned jobs only and manual backfill output does not trigger
  downstream pipelines. Backfill cancellation is graceful, not a kill.
- Zero-datum jobs write no output commit; quality gates are not skipped for
  zero-datum or partial jobs; an unresolved pairing is rejected rather than
  treated as empty data.
- There is no stable order for datums, glob matches, provenance entries, or
  same-path output concatenation; unchanged-input dedup means a
  nondeterministic transform is not re-run without `reprocess`.
- Lifecycle models mirror these guarantees but abstract crash boundaries and
  conditional guards; `skipped` has no production job writer, and the model's
  recovery relation over-approximates retryable outcomes. The gaps listed in
  [lifecycle-models.md](lifecycle-models.md) remain truthful limitations, not
  hidden promises.
- Scope is one control plane on a trusted private network; physical tenant
  isolation, live federation, and cross-installation active-active execution
  are outside this lifecycle contract. See
  [feature-boundaries.md](feature-boundaries.md).
