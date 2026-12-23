# Correctness invariants

Status: Stable — authoritative behavioral contracts for the daemon, typed
client, CLI, state storage, lifecycle models, and conformance suite.

This document states the behavioral guarantees the daemon, typed client, CLI,
and conformance suite depend on. It is the consolidated current authority for
what is promised, where each promise is enforced, how failures behave, how
recovery works, and what remains explicitly outside the contract. It is not an
implementation description: internals may change as long as these observable
contracts hold. Related normative contracts are linked from each section.

Each guarantee below states its promise, scope, failure behavior, recovery,
verifying tests, and limitations. The cross-cutting exclusions are collected
in [Intentionally not promised](#8-intentionally-not-promised). The fast
correctness gate lives in `.github/workflows/go.yml`; the nightly stress and
qualification run lives in `.github/workflows/nightly.yml`. The lifecycle and
state policy checks run through
[`docs/architecture/lifecycle-models.md`](lifecycle-models.md),
[`docs/operations/state-ownership.md`](../operations/state-ownership.md),
[`docs/operations/recovery-indexes.md`](../operations/recovery-indexes.md), and
this document, plus the historical-execution fixture map in
[`docs/contributing/historical-execution-regressions.md`](../contributing/historical-execution-regressions.md).

## 1. Branch expected-head conflict and retarget contract

### Guarantee

- Every commit belongs to exactly one `repo@branch` and records, at start, the
  branch head it was opened on (the empty id when the branch had no head).
  Finishing is a compare-and-swap (CAS) against that recorded parent.
- Finish succeeds only if the branch head still equals the commit's recorded
  parent. Finalization stamps provenance, saves the finished record, and
  advances the ref.
- If the head moved, finish is refused. The commit stays open, nothing is
  finished, the ref is unchanged, and no downstream delivery is owed. The
  refusal is `store.ErrStaleHead` / `*store.StaleHeadError` in-process, an
  HTTP `409` with code `stale_head` and `repo`, `branch`, `expected`, and
  `actual` fields on the wire, and `*client.ConflictError` in the client. The
  CLI prints the expected and actual heads and the one recovery step: retarget
  the open commit to the current head and finish again.
- No silent lost update: two finishes on one branch can never both report
  success while the resulting head view omits one of them. The second either
  refuses or produces an explicit merge that contains both.
- Pipeline output commits are the managed exception. A job opens its output
  commit at execution start; when it finishes, `finishLinear` re-parents the
  open commit onto the current head under the per-output-repo lock and retries
  a stale-head refusal a bounded number of times. Concurrent jobs of the same
  pipeline therefore all finish successfully and the branch stays one linear
  chain. A writer outside the pipeline that advances the head between the
  re-parent and the finish can still provoke a stale-head refusal within that
  bound; it is never silently merged.
- Retargeting a branch (`CreateBranch` / `RetargetBranch`) accepts only an
  existing **finished** commit in the same repository. An unfinished target is
  refused as `store.ErrCommitNotFinished` / `*store.UnfinishedCommitError`
  (HTTP `409`), leaves the branch head and commit record unchanged, and
  creates no delivery or job. A branch retarget is journaled durably and
  serialized by the branch-mutation lock; the store write lock serializes the
  head move against commit finalization, so no observer sees an unfinished
  commit as a visible branch head. Restart recovery completes a journaled
  retarget idempotently and drops a journal whose target is no longer valid.
- Retargeting a watched branch onto an existing finished commit (`CreateBranch`)
  processes that commit exactly once for that watched branch. The watched
  branch identity rides with the trigger and is never replaced by the commit
  record's origin branch
  ([ADR 0001](../adr/0001-input-binding-late-binding-replay.md)). A retarget
  to the same head is idempotent; a commit finished on a non-watched branch
  creates no job and flushes immediately.

### Scope

Applies to every user/API finish, pipeline output finish, branch
creation/retarget, and watched-branch trigger. The CAS and branch-mutation
locks are in-process daemon locks over one state directory; repository
publication acquires them in the publication lock order described in
[Publication, delivery, and suppression](#5-publication-delivery-and-suppression).

### Failure behavior

- A stale-head refusal leaves the open commit untouched and returns the typed
  conflict with expected/actual heads; it performs no automatic merge, rebase,
  or blind retry for ordinary writers.
- An unfinished, missing, or wrong-repository retarget target fails before any
  head move, commit change, delivery, or job creation.
- A pipeline output writer racing an external writer can still fail with a
  stale-head refusal after the bounded linearization attempts; the refusal is
  never converted into a silent merge.
- An invalid retarget journal (its target commit no longer exists or is
  unfinished) is dropped during recovery without inventing a head.

### Recovery

- A stale finish is recovered by retargeting the open commit to the current
  head and finishing again, or by the caller resolving the conflict through
  the supported commit workflow.
- Journaled branch retargets replay idempotently after restart; a valid
  journal completes the move, while an invalid journal is discarded.
- Watch publication adopts or abandons a pending commit intent on
  reconciliation; a stale-head conflict abandons the open commit and retries
  from the new head without losing either writer's local changes
  (`TestWatchSimultaneousWritersConverge`).

### Verifying tests

`TestConcurrentCommitsDoNotSilentlyLoseChanges`,
`TestPipelineOutputConcurrentFinishesStayLinear`,
`TestGeneralWriterStillConflicts`, `TestConflictFinishAPIUses409`,
`TestConflictClientTypedError`, `TestMCPCommitFinishConflict`,
`TestConflictCommitFinishActionable`; branch-target and retarget contracts by
`TestBranchRetargetRejectsUnfinishedCommit`,
`TestOpenCommitMutationLeavesVisibleHeadUnchanged`,
`TestBranchRetargetRaceWithFinalizationLinearizable`,
`TestBranchRetargetJournalRecoveryIdempotent`,
`TestBranchRetargetRecoveryRefusesInvalidTarget`,
`TestBranchRetargetFinishedTriggersAndIsIdempotent`
(`branch_integrity_test.go`); watch conflict convergence by
`internal/watch` `TestWatchSimultaneousWritersConverge` and
`TestConflictAbandonsOpenCommitAndRetriesFromNewHead`; promotion delivery
interaction by `TestPromotionDeliveryCrossFeature`.

### Limitations

No automatic merge, rebase, or unbounded retry for ordinary writers (the
pipeline linearization is bounded and is not a general merge service); no
cross-repository or cross-branch atomic finish; a conflict is reported, not
resolved, and no retry is attempted on the caller's behalf; locks are
daemon-local, not cross-daemon or filesystem locks.

## 2. Exact input-set semantics and immutable input bindings

### Guarantee

At durable job-request creation — before the job is queued for dispatch — the
daemon resolves every repo-scoped input leaf (including nested
cross/join/group/union leaves) to its watched repo/branch and exactly one
immutable commit ID, or explicitly empty when that side has no finished head.
The versioned per-leaf bindings (`InputBindings`, `inputBindingsVersion` 1)
are the authority; the deduplicated `InputCommits` list is compatibility and
provenance summary.

The job's input set is the view of those exact bound commits. Later branch
movement never changes a job's inputs, and dispatch, restart, retry, or replay
never re-reads a branch head. A side with no head yet is recorded empty and
contributes no datums; that empty binding is final for the job and is not an
implicit late-binding pending state. A missing, duplicate, mismatched,
unsupported, or unloadable binding fails the execution request explicitly
instead of falling back. A commit's origin branch is not used to reconstruct
the watched side, so a branch retarget (staging to production) still binds the
exact commit under the watched branch. Input binding, late-binding, retarget,
and legacy compatibility rules are fixed by
[ADR 0001](../adr/0001-input-binding-late-binding-replay.md).

The resolved view accumulates along a commit's ancestry: the newest write to
a path wins, a tombstoned path is absent, and an explicit empty commit
exposes nothing even when it is the head. Datum enumeration then follows the
input form exactly:

| Input form | Datum set |
| --- | --- |
| Single input (`repo`, optional `branch`, `glob`) | One datum per glob match. A directory match is one datum for that whole subtree. The glob `/` selects the entire commit as one datum. |
| Cross (`input.cross`) | The cartesian product: one datum per combination of one glob match from every side. Each side is addressable by its own name. A side with no head contributes no datums; a firing still produces one job for the wave. |
| Union | One datum per distinct path, merging same-named files by concatenation in branch order. Removal is tracked per occurrence, so removing a file from every branch is a removal, never hidden by hash matching. Nested branches may be plain repos, crosses, or unions; a cross's immediate branches must expose distinct namespaces. A union inside a cross resolves its own branches independently while the cross's other legs resolve their branch heads at job-creation time. |
| Join | One datum per key present in all members, keyed by the captured glob group (`JoinOn`); a datum contains one file per member. With an outer member, each unmatched key forms a datum carrying only that member's file, with absent members' directories unexposed. |
| Group | One datum per `GroupBy` capture value containing every file sharing that value across all members: a union, never a cross product. A group whose members carry join-ons joins first, then groups the pairs. |
| Lazy input | The lazy flag is part of the input spec and is recorded on every job's input snapshot. The input set is unchanged; a lazy job may complete successfully even when some input files were never read. |

Datum identity and skipping are part of the processing contract, not a smaller
input set. A datum whose final content is unchanged from a previous successful
run is skipped and its prior output carried forward; a file deleted and
re-added with byte-identical content is therefore skipped, not reprocessed.
`reprocess: true` disables skipping and re-executes every datum. Skipping
never mutates the shared record of the last successful outcome, and a job with
all datums skipped still produces its one output commit.

The commit-producing input forms follow the same rule: the job's input set is
the resolved head(s) frozen at request creation, whatever produced them. A
cron tick commits one tick-named file (overwrite mode tombstones the previous
tick); a size trigger commits the exact accumulated source revision to its
deterministic accumulation branch once per completed threshold unit; a git
push commits the pushed revision's tree to the mirror, and a git delta applies
the edit onto the existing tree (a declared base that does not match the
mapped head produces no commit and fails the bound pipelines, with a later
matching delta recovering).

Scheduling sees an input event per finished watched head. A pipeline's jobs
run one at a time in spawn order; rapid revisions each get a job (the newest
work converges on the head), and a stopped pipeline replays the backlog on
start. Trigger decisions use the active-job index's exact set of in-flight
and terminal jobs, never a scan of historical jobs.

### Scope

All repo-scoped pipeline inputs (single, cross, union, join, group, lazy,
nested), commit-producing sources (cron, size trigger, git ingestion), queued
job requests, dispatch, retry, restart, replay, and manifests. Legacy
version-0 records remain readable through the documented original
repo/branch path and fail on unmatched sides; new records always write
version 1.

### Failure behavior

- Missing, duplicate, mismatched, unsupported, or unloadable bindings fail the
  execution request explicitly; there is no fallback to current heads or
  current definitions.
- A legacy record that cannot reconstruct a retargeted watched identity
  reports the mismatch explicitly rather than guessing from the origin branch.
- A bound commit that is later deleted or corrupted fails explicitly rather
  than substituting another revision.
- A git delta whose declared base does not match the mapped head produces no
  commit and fails bound pipelines; the next matching delta recovers.

### Recovery

- Persisted bindings survive daemon reload, queue wait, restart, recovery, and
  redispatch; a queued job never reads a later head, and an initially empty
  side stays empty.
- Replay uses the recorded bindings and recorded pipeline version/digest
  instead of re-resolving live or current state; manifests are immutable once
  assigned and preserve replay lineage additively.
- A later matching git delta recovers from a mismatched declared base.

### Verifying tests

`TestRapidCommitsPairWithTheTriggeringRevision`,
`TestRapidTwoSideTriggersSpawnOneJobPerWave`,
`TestTriggerDecisionUsesActiveIndexNotHistory`, `TestTriggerFireOnce*`,
`TestJobRequestSurvivesReloadAndRedispatch`,
`TestCrossInputProcessesEveryCombination`, `TestJobSamePathDatumConcat`,
`TestUnion*`, `TestJoin*`, `TestGroup*`, `TestRapidPairingConformance`, and
the datum-file-semantics conformance tests.

Binding freeze, retarget identity, restart, and legacy compatibility:
`TestInputBindingRetargetPreservesWatchedBranchAndCommit`,
`TestQueuedJobDoesNotReadLaterHead`,
`TestInitiallyEmptySideStaysEmptyAndPairingStillRuns`,
`TestCrossDuplicatePairingSuppressedWithBindings`,
`TestQueuedJobWithMissingBoundCommitFailsExplicitly`,
`TestNestedUnionBindsAllLeavesAndFreezesHeads`,
`TestLegacyRequestCompatibilityAndUnsatisfiedBindings`,
`TestRestartAndReplayPreserveBindings` (`input_binding_test.go`).

Materialization and request validation:
`TestBindInputsFreezesWatchedIdentityNotBranchHead`,
`TestResolveBindingsCopiesAndStaysImmutable`,
`TestHeadsLoadsOnlyBoundCommitsAndKeepsEmptySide`,
`TestMissingAndInvalidInputsFailExplicitly`,
`TestLegacyBindingsCompatibility`,
`TestMaterializeResolvesFrozenViewsWithoutHeadExpansion`,
`TestMaterializeEmptyBindingDoesNotResolveView`,
`TestMaterializeWrapsBindingErrorsAsExecutionRequest`
(`internal/execution/request_test.go`); ADR contract check
`TestADRInputBindingFreezesRequestAndRetargetIdentity`
(`adr_input_binding_test.go`).

Replay identity and manifest preservation:
`TestReplayFullUsesRecordedVersionDigestAndLinkedBranch`,
`TestReplayRefusesCurrentHeadFallbackWhenVersionMissing`,
`TestReplayFailedOnlySkipsSuccessesReportsCountsAndLinksAttempts`,
`TestReplayRetryAndRestartLineage` (`replay_test.go`), and
`TestJobManifestLifecycleAndImmutability` (`manifest_artifacts_test.go`).

### Limitations

Datum or file enumeration order, execution order, and same-path output
concatenation order are not promised. A job's input set never includes
commits that appear after request creation, and a job does not re-resolve a
newer head at dispatch, on retry, or on recovery. There is no implicit late
binding to fill an empty or missing binding; genuine late binding would
require a new binding schema version with its own durable state and tests.
Unchanged-input dedup means a nondeterministic transform is not re-run for
unchanged input unless `reprocess` is set.

## 3. Historical execution isolation, replay, and backfill

### Guarantee

Every execution creation mode (normal trigger, manual run, transaction head,
replay, failed-only replay, backfill, service, spout) fixes an immutable
validated schema-version-1 execution plan before dispatch: mode, pipeline
version/spec commit, image identity/digest, complete input bindings, cache
policy, output branch, side-effect policy, resources, and redacted transform
intent, plus deterministic `executionPlanHash`. Loading a job validates a
present plan and rejects invalid or hash-mismatched plans; dispatch uses the
plan's frozen request/bindings, output branch, cache policy, and side-effect
policy. A plan that disagrees with the dispatched pipeline or lineage is a
structured mismatch error, never a fallback to live pipeline state. The
reproducibility manifest is assigned once on the first terminal save and is
immutable thereafter; replay creates a new job and never mutates the original
job or manifest, and plan-versus-manifest comparison is exposed with
`ExecutionPlanMismatchError`.

`replay`, `failed-only`, and `backfill` are historical modes. Every
Sandman-managed live side effect is disabled by default: live egress,
statistics updates, downstream propagation, shared dedup mutation, and live
pipeline state/health mutation. Historical modes use an isolated cache
namespace (`replay-dedup`) and an isolated output branch: replay publishes to
the linked `replay-<original-job-id>` branch, manual replay outputs do not
propagate, and backfill publishes only to its required isolated destination
branch distinct from the normal output branch. The side-effect policy is
persisted on requests, jobs, and manifests; dispatch and settlement validate
it, and a mismatch is an explicit error rather than a silent fallback. A
historical execution never reads, clears, or writes live egress, stats,
shared dedup state, or live pipeline state.

Inputs and execution identity are frozen, not rediscovered:

- Bindings are fixed once at request creation (see
  [Exact input-set semantics](#2-exact-input-set-semantics-and-immutable-input-bindings)).
  A backfill freezes the complete execution plan at acceptance — pipeline
  version, spec commit, image digest, bindings, side-effect policy, and
  resources — so a pipeline update or daemon restart after acceptance does not
  change a queued or running backfill's plan.
- Replay uses the original job's recorded bindings, recorded pipeline version
  (the archived immutable version is authoritative), recorded transform
  snapshot, and pinned image digest. A missing archived version, missing or
  invalid digest, or unreconstructable binding fails explicitly; there is no
  fallback to current definitions, current heads, or the latest tag digest.
- Failed-only replay carries the original job's immutable per-datum output
  references after validating execution identity and reports per-datum
  provenance on the new job and manifest. Legacy records without durable
  per-datum evidence report carried datums as unreplayable instead of reading
  current dedup state or guessing.
- Backfill input policy is limited to `original` and `explicit`; reserved
  policy names that are not implemented are rejected rather than
  approximated. `original` reconstructs every non-selected leaf from the
  original historical job's complete immutable bindings (or fails with a
  structured pairing error); `explicit` requires complete validated bindings
  for every non-selected leaf. Unresolved multi-input pairing is rejected at
  plan/acceptance rather than succeeding with zero datums.
- Backfill destination branch is isolated per job/pipeline output repository;
  planning and acceptance reject a destination equal to an affected
  pipeline's normal output branch or selected source branch where they
  collide, and detection is read-only. Backfill records are chunked and
  bounded: compact mutable manifest, immutable plan chunks, bounded progress
  chunks, single-item updates rewrite only the manifest and one progress
  chunk, terminal progress is written before the manifest commit, and crash
  recovery repeats idempotently.
- A timeout or cancellation makes Sandman's own settlement and publication
  deterministic but cannot retroactively stop an external side effect already
  started by a transform.

### Scope

Replay (full and failed-only), backfill planning/execution, immutable
execution plans and manifests, reproduce export, historical cache and
destination isolation, and historical job observation. Normal live pipeline
runs use the same plan/manifest format with live side effects enabled.

### Failure behavior

- Missing archived version, missing/invalid image digest, unreconstructable
  binding, policy mismatch, invalid plan/hash, unresolved backfill pairing,
  or destination conflict fails explicitly before any side effect.
- A historical quality failure has identical failed-gate isolation: no
  production/replay/backfill output branch publication, no downstream trigger,
  and no live pipeline `lastQuality`/state/health mutation; quarantine is
  isolated per job so live quarantine state is never overwritten.
- Backfill cancellation never kills running jobs: it records
  `CancelRequested`, stops dispatch, skips pending items, skips a dispatching
  item with no durable job record, and converges to terminal `cancelled` once
  active items settle. Failure policy `stop` skips remaining pending items and
  finalizes `failed`.
- A restart-dispatching item with no durable job record re-dispatches with the
  same durable job ID; execution identity cannot be duplicated.

### Recovery

- Daemon restart resumes a backfill from its durable record and frozen plan,
  reusing item/job identity and never re-reading a live pipeline definition or
  later branch head; completed items are not dispatched again.
- Backup/restore preserves active, completed, and cancelled backfill records,
  progress, item job IDs, and output evidence; a restored backfill resumes
  without duplicate work.
- Retention protects job records, manifests, per-datum output hash evidence,
  output-commit blobs, and captured artifacts needed for replay; missing
  evidence is reported explicitly unavailable rather than served stale or
  fabricated.

### Verifying tests

The cross-feature matrix (12 interactions), permanent reproduction fixture
map, and explicit boundaries are in
[`historical-execution-regressions.md`](../contributing/historical-execution-regressions.md)
and [`historical-execution-fixtures.md`](../contributing/historical-execution-fixtures.md),
selected by `make test-historical-execution`.

Plan and manifest contracts:
`TestExecutionPlanCreatedForNormalManualAndTransaction`,
`TestPlanBuildersFreezeCallerStateAndCloneIsDeep`,
`TestPlanRejectsEveryUnsafeHistoricalSideEffectAndCacheOverride`,
`TestExecutionPlanLoadValidationAndLegacyCompatibility`,
`TestPlanSecretRedaction`, `TestPlanRoundTripIdentityAndDeterminism`,
`TestJobManifestLifecycleAndImmutability`,
`TestJobManifestDatumResultsImmutableAndRestart`,
`TestJobManifestIncompleteAndIdentity`,
`TestADRReplayPinsRecordedIdentityAndPreservesOriginalManifest`,
`TestReplayEvidenceSummarySurfacesPlanComparison`,
`TestReplayRefusesPlanManifestMismatch`.

Replay contracts:
`TestReplayPipelineUpdateCrossFeature`,
`TestReplayDedupPreservesHistoricalOutputsCrossFeature`,
`TestReplayFailedOnlyCarriesOriginalImmutableOutputs`,
`TestReplayFailedOnlyCrossVersionPreservesOriginalSuccessesAfterReload`,
`TestReplayFailedOnlyRejectsWrongVersionCarriedOutput`,
`TestReplayCacheNamespaceIsolatedAcrossRestart`,
`TestReplayFullUsesRecordedVersionDigestAndLinkedBranch`,
`TestReplayMissingImageAndDigestErrors`,
`TestReplayRefusesCurrentHeadFallbackWhenVersionMissing`,
`TestReplayQualityFailureIsolatesLiveState`,
`TestReplayRetryAndRestartLineage`, and
`TestFailedOnlyReplayCarriesOnlyOriginalImmutableOutputs`.

Backfill and isolation contracts:
`TestBackfillCrossJoinInputResolutionCrossFeature`,
`TestBackfillEgressIsolationCrossFeature`,
`TestBackfillEgressNeverTouchesLiveDestination`,
`TestBackfillBackupRestoreProgressCrossFeature`,
`TestBackfillCancelRestartIdempotentCrossFeature`,
`TestBackfillFrozenVersionCrossFeature`,
`TestBackfillUsesFrozenVersionAfterUpdateAndRestart`,
`TestBackfillMetadataStaysBoundedInChunkedLayout`,
`TestBackfillMultiInputOriginalCrossProcessesExpectedDatums`,
`TestBackfillMultiInputExplicitJoinAndZeroDatumRejection`,
`TestBackfillMultiInputOriginalUnionAndNestedInputs`,
`TestHistoricalExecutionIsolatesEgressDownstreamStatsHealthAndDedup`,
`TestHistoricalFailureDoesNotMutateLivePipelineState`,
`TestHistoricalNoLiveMutationProperty`,
`TestHistoricalPolicyLineageAndNamespaceCannotRedirectToLive`,
`TestHistoricalQualityFailureIsolation`,
`TestCacheRevisionIdentityCrossFeature`,
`internal/cache` `TestRevisionChangeNeverServesStaleBytes`, and
`TestGCManifestsEvidenceRetentionCrossFeature`.

### Limitations

Sandman isolates only the side effects it manages (output branches, egress
records, statistics, dedup, downstream propagation, pipeline state/health,
publication delivery). User transform commands are not sandboxed for external
writes; operators must review transform safety and idempotence before relying
on replay or backfill for side-effecting transforms. Historical execution
requires operators to retain immutable pipeline versions and reachable bound
revisions if replay is intended. A backfill's downstream policies are
planning-impact previews; execution runs the direct planned jobs and manual
backfill output does not trigger downstream pipelines. Next generation
side-effect isolation cannot undo external state already changed by a
transform.

## 4. Failure propagation and graph-wide settlement

### Guarantee

A job's terminal state is durable before its output revision is finished.
Failure semantics are deliberately graph-wide:

- An upload failure is all-or-nothing: the output commit is finished empty and
  the job fails. A datum-level failure is not: the successful datums' outputs
  are still uploaded to the failed job's output commit, while the failed datum
  contributes nothing and the job remains failed. The job's reason names the
  failing datum or provisioning error.
- With a failed upstream stage, every downstream stage's job is recorded
  failed without executing, with the propagated reason. That stage still
  finishes its own empty revision, which triggers the next stage; the failure
  therefore reaches every stage of the DAG, one job per stage per wave, and no
  stage is silently skipped.
- Flushing the failing commit returns every stage's terminal job state
  instead of erroring, so a caller can walk the chain to its end.
- Failure propagation resolves the producing job from the job's persisted
  execution request, never by re-resolving a newer branch head. A failure of
  an older revision cannot attach to a request that consumes a newer one.
- A provisioning failure (for example an unavailable image) converges on the
  pipeline's `crashed` state with a recorded reason instead of hanging, and
  recovers by updating the pipeline. A running pipeline whose output repo is
  deleted fails the job with a reason; the scheduler survives, and recovery
  requires recreating the repo and updating the pipeline. A context preflight
  refusal records a job failure with the reason, writes no output commit, and
  leaves the pipeline running for a later input or corrected pack.
- Configured recovery is honored before a job is considered failed: datum
  retries (`datumTries`) and the error command (`errCmd`/`errStdin`) can
  recover a datum; only an unrecovered failure fails the job.

### Scope

Pipeline DAG failure propagation, datum and upload failure settlement,
propagation through downstream stages, provisioning/context-preflight
failures, and output commitment. Applies to normal and historical job
settlement paths, except where historical quality isolation suppresses live
side effects.

### Failure behavior

- Upload failure: output is finished empty, job fails; no partial upload is
  published.
- Datum failure after configured retries/error-command recovery: successful
  datums remain in the failed output commit, failed datum contributes nothing,
  job fails with datum/provisioning reason.
- Provisioning failure: pipeline converges to `crashed` with reason; scheduler
  remains alive.
- Deleted output repo: affected job fails with reason; scheduler survives.
- Context preflight refusal: job failure recorded, no output commit written,
  pipeline remains running.
- A failed job never substitutes the prior successful output.

### Recovery

- A provisioning-crashed pipeline recovers by updating the pipeline; it does
  not self-heal automatically.
- A job whose output repository was deleted recovers by recreating the
  repository and updating the pipeline.
- A context-preflight refusal is resolved by a later input or corrected
  context pack; the pipeline remains available for future inputs.
- Flushing a failed commit lets callers observe every downstream terminal
  state without surfacing a flush error.

### Verifying tests

`TestFailurePropagationReachesAllDownstreamStages`,
`TestFailedJobFailsDownstream`, `TestPropagationUsesPersistedRequest`,
`TestPipelineFailureMentionsDatum`,
`TestFailedJobPreservesSuccessfulOutputs`,
`TestUnprovisionableEnvironmentCrashes`, `TestJobStartPersistenceFailureRecordsPipelineFailure`,
and the context-requirement conformance tests; workflow chain failure
propagation is also exercised by
`TestWorkflowInvariantLongChain` and `TestWorkflowInvariantBoundaryFaults`.

### Limitations

No automatic DAG-level retry, dead-letter queue, or resume of a failed job;
downstream stages are never skipped to mask an upstream failure; a failed
output is not the previous successful output; a provisioning-crashed pipeline
does not self-heal without an update; propagation does not re-resolve or
re-target a newer input.

## 5. Publication, delivery, and suppression

### Guarantee

Every producer of a revision uses one publication primitive: the HTTP and MCP
commit-finish paths, pipeline output, spout cycles, size-trigger snapshots, git
ingestion, cron revisions, and statistics commits. The durable order is fixed:

1. Fill the open commit (producer writes, tombstones, uploads). A write or
   prepare failure abandons the revision: the commit stays open and no
   delivery intent exists.
2. Persist a delivery intent keyed by `(repo, branch, commit id)` in the
   `pending` state.
3. Finish the commit: provenance is stamped and the commit record is saved,
   then the branch ref advances. Linear output publications may re-parent
   under the output-repo lock as described in
   [Branch expected-head conflict](#1-branch-expected-head-conflict-and-retarget-contract).
4. Consume the delivery: for each due subscriber, persist its downstream job
   before marking that subscriber `delivered` in the delivery's per-subscriber
   ledger. A subscriber whose job persistence fails is recorded `failed` with
   attempts, last error, and next-attempt metadata while the other subscribers
   proceed; the delivery stays unresolved/delivering until every subscriber is
   `delivered` or explicitly `skipped`, then becomes `delivered`.

A delivery record keyed by `(repo, branch, commit id)` carries a durable
per-subscriber ledger (`pending`, `delivered`, `failed`, `skipped`) with
attempts, job id, last error, reason, updated timestamp, and next-attempt
metadata. Durable job records carrying the delivery key are authoritative
evidence when a crash lands between saving a job and updating the ledger;
recovery merges those records into the ledger without spawning a duplicate. A
delivery becomes `delivered` only after every recorded subscriber is resolved.
The publication operation journal stays open until the delivery is terminal;
reconciliation retries only unresolved/failed subscribers and skips
delivered/skipped ones, so repeated reconciliation or restart produces one job
per subscriber. A repeated finish or re-publication of an already delivered
revision is refused or reported as already delivered; it cannot replay the
downstream wave.

This yields the crash contract:

- Crash before the head advances: the revision is not observable on its
  branch. Any pending intent is discarded by startup reconciliation (or by
  the failing publisher) because the head never moved.
- Crash after the head advances but before notification: the finished
  revision and its pending intent are durable. Startup reconciliation
  delivers it exactly once.
- Crash during consumption: the record is `delivering`. A retry reads the
  durable job records that carry the delivery key and skips the pipelines
  already notified, so a redelivery cannot fire a pipeline twice.
- A completed `delivered` record is retained (or later compacted to an
  acknowledgement tombstone under the bounded retention rules). A repeated
  finish or re-publication of that revision is refused or treated as already
  delivered; it cannot replay the downstream wave.

A suppressed delivery is a real, finished revision whose downstream wave is
not automatic (for example a manual or killed output, or statistics written
before the job's final state is known). It gets the same durable record but
is not fired by reconciliation; an explicit notify promotes and consumes it,
preserving the producer's trigger timing.

Publication locking is scoped: an already-open commit takes its per-commit
lock first, then the per-output-repo lock only when `LockRepo` is set, then
the per-`(repo, branch)` publication lock for every publication, with the
store write mutex acquired inside store calls. The repo and branch locks
cover the write, prepare, intent, and finalization steps and are released
before post-publication hooks and delivery consumption; post-publication work
never runs with them held, so synchronous trigger re-entry cannot deadlock.
Independent repos, branches, and commits publish concurrently; publications of
one branch serialize; concurrent publications of one open commit have one
winner. No external database is involved.

Delivery records (including each subscriber ledger entry), job records, input
bindings, manifests, and replay lineage are authoritative identity. Recovery
indexes/checkpoints and compacted terminal delivery history are rebuildable
derived state or minimal acknowledgement tombstones: they must not alter
those records, lose pending work, or become the source for retarget/replay
identity. See
[`recovery-indexes.md`](../operations/recovery-indexes.md) and
[ADR 0017](../adr/0017-durable-publication-delivery-and-recovery.md).

### Scope

All revision producers, commit finalization, downstream subscriber fan-out,
delivery acknowledgement/compaction, publication locks, and publication
operation recovery.

### Failure behavior

- A write/prepare failure leaves the commit open, creates no delivery intent,
  and abandons the revision.
- A failed subscriber job persistence records the subscriber `failed` with
  error/retry metadata, keeps the delivery pending/delivering, and allows
  other subscribers to complete; repeated reconciliation does not duplicate
  jobs.
- A repeated finish/publication of an already delivered revision is refused or
  reported already delivered and cannot replay the wave.
- Independent repos/branches/commits proceed concurrently; one branch
  serializes; one open commit has one winner, and losers observe the
  finished/delivered state.
- A publication operation journal stays open until the delivery is terminal;
  an already-terminal delivery lets reconciliation clear a stale journal.

### Recovery

Startup reconciliation processes only the unresolved delivery set: creates or
resumes each subscriber exactly once, skips pipelines already recorded as
spawned, discards an intent whose commit never reached its branch, does not
fire suppressed deliveries, and leaves pending/failed work retryable.
Recovery indexes rebuild from authoritative records when missing/corrupt, and
terminal tombstones preserve idempotent rediscovery. See
[Recovery expectations, bounded indexes, and state ownership](#9-recovery-expectations-bounded-indexes-and-state-ownership).

### Verifying tests

Durable acknowledgement and per-subscriber delivery:
`TestPublicationUnavailableJobDirLeavesDeliveryUnresolved`,
`TestPublicationRestoreReconcileCreatesEachJobExactlyOnce`,
`TestSubscriberLedgerPartialFailureRetryAndRestart`
(`publication_job_persistence_test.go`), `TestSubscriberLedgerOutcomes`,
`TestStoreLoadsLegacyRecordAndPersistsSubscribers`
(`internal/publication/publication_test.go`), and
`TestInterruptedDeliverySkipsAlreadySpawnedPipelines`.

Crash/publication ordering:
`TestPublicationCrashAfterHeadDeliversOnce`,
`TestPublicationCrashBeforeHeadLeavesNothing`,
`TestPublicationCrashHarnessStopsAtEveryBoundary`,
`TestFinishPublishedCommitIsIdempotent`,
`TestCommitRevisionProducerJournalsDelivery`, `TestTerminalPublication`,
`TestStatsProducerUsesSuppressedDelivery`, and
`TestPublicationRestoreReconcileCreatesEachJobExactlyOnce`.

Scoped locking:
`TestPublicationIndependentReposDoNotBlock`,
`TestPublicationDifferentBranchesConcurrent`,
`TestPublicationSameCommitRacesSafely`,
`TestFinishPublishedCommitConcurrentRacesSafely`,
`TestPublicationSameBranchSerialized`,
`TestPublicationBranchRetargetInteraction`,
`TestPublicationAfterPublishReentersSameBranch`
(`publication_lock_test.go`).

Backup/restore crash convergence:
`TestBackupRestorePublicationCrashBoundariesConverge`,
`TestBackupRestoreDurablePublicationIntentConverges`, and
`TestPublicationRestoreReconcileCreatesEachJobExactlyOnce`.

### Limitations

Exactly-once semantics cover delivery of a downstream wave, not external side
effects inside a transform or job. There is no global total order across
independent repos or pipelines (the order is: durable head, then downstream
wave; unrelated deliveries are independent), no atomic publication across
multiple repos, and no notification before its head is durable. Locks are
in-process daemon locks, not cross-daemon or cross-repo filesystem locks.
Failed-subscriber retries are driven by reconciliation, restart, or a later
consumption, not a separate durable retry timer; `nextAttemptAt` is recorded
retry metadata. Stopped/removed pipelines and duplicate pairings converge to
an explicit `skipped` outcome rather than a job. There is no cross-repo or
cross-daemon atomic delivery transaction.

## 6. Trigger accounting and replay protection

### Guarantee

Each size trigger has one atomic version-2 ledger file under
`<state>/triggers/` holding accumulated bytes, pending threshold-unit debits,
and processed source delivery identities. The delta and its replay
acknowledgement commit in one atomic transition, and the pending delivery
journal is written before the ledger debit.

Processed identities are keyed by publication delivery identity (`repo`,
`branch`, `commit`), so the older bounded replay window is gone: redelivering
an old source revision after many revisions adds no bytes and fires no extra
commit, and the same commit retargeted to another watched branch is a distinct
delivery. Legacy bare ledger, versionless ledger, and `.seen.json`
replay-window files migrate once and are removed; the ledger write precedes
sidecar removal so retry deduplicates.

Every threshold unit is journaled as a pending trigger delivery before debit.
The trigger commit carries a deterministic delivery description, so recovery
recognizes an already-published unit without double-debiting or
double-publishing. A failed firing restores its unit to the accumulator and
retains the pending record; a write failure reports an error and does not
debit. A single oversized source revision fires once per completed threshold
unit, and each snapshot publishes the accumulated source view by reference
(tombstoning deleted paths).

Ledger compaction prunes orphan debit markers and, above a 1024-entry recent
floor, only processed identities whose source publication delivery is
acknowledged `delivered` and not referenced by a pending trigger delivery.
Unresolved or redeliverable identities are never dropped.

### Scope

Size-trigger accounting and threshold-unit publication, source delivery
replay protection, legacy trigger-ledger migration, and ledger compaction per
trigger/pipeline input. Cron tickers use persisted restart state; trigger
decisions use the active-job index as described in
[Exact input-set semantics](#2-exact-input-set-semantics-and-immutable-input-bindings).

### Failure behavior

- Ledger write failure reports an error and does not debit.
- Failed firing restores the unit to the accumulator and retains the pending
  record for retry.
- Legacy `.seen.json`/versionless ledgers are migrated once; a crash between
  ledger rewrite and sidecar removal retries without duplicate replay entries.
- A permanently unloadable source fails explicitly and is not silently
  skipped.

### Recovery

Recovery reconciles pending size-trigger deliveries: a firing whose threshold
unit was already debited is never debited twice; an unresolved firing either
resumes its snapshot delivery or returns the unit to the ledger; a failed
write does not debit. A published deterministic trigger commit is recognized
on recovery and completed without double publication. Duplicate recovery is
idempotent.

### Verifying tests

`TestTriggerDurabilityMultipleUnitsAndSnapshotSemantics`,
`TestTriggerDurabilityCrashAfterDebitBeforePublish`,
`TestTriggerDurabilityCrashBeforeDebitPersisted`,
`TestTriggerDurabilityCrashAfterPublishBeforeMark`,
`TestTriggerDurabilityPublishedWithPrunedDebitMark`,
`TestTriggerDurabilityFailedDeliveryRetainsPending`,
`TestTriggerDurabilityWriteFailureDoesNotDebit`,
`TestTriggerDurabilityClearRemovesPending` (`trigger_durability_test.go`);
`TestTriggerLedgerReplayAfterManyRevisions`,
`TestTriggerLedgerRecoveryBacklogOver64`, `TestTriggerLedgerFaultAtEveryStep`,
`TestTriggerLedgerFaultAfterEnsureDebit`,
`TestTriggerLedgerFaultAfterRestore`, `TestTriggerRestartBeforeAndAfterRetry`,
`TestTriggerLedgerWriteFailuresVisible`, `TestTriggerLegacyLedgerMigration`,
`TestTriggerLedgerCompactionRetainsUnresolved`,
`TestTriggerCleanupNamingAllArtifacts`
(`trigger_ledger_durability_test.go`);
`TestSizeTriggerPublishesSnapshotByReference`
(`trigger_publication_test.go`); and
`TestPersistenceFaultTriggerLedgerWriteAndRename`
(`persistence_fault_suite_test.go`).

### Limitations

Trigger accounting is per trigger/pipeline input and daemon-local; there is no
shared throttling across pipelines. Compaction retains a recent floor of 1024
processed identities, so ledger size is bounded by that floor plus
unresolved/pending work rather than strictly constant. Corruption or manual
deletion of authoritative trigger state is not auto-repaired beyond legacy
migration. External effects of a trigger consumer remain outside
exactly-once delivery.

## 7. Crash consistency, transactions, migrations, and resumable uploads

### Guarantee

The filesystem state directory is the source of truth; there is no external
database. Authoritative records are written through temporary files and
renamed into place (with same-directory sync) so readers never see a partially
written record, and branch refs are replaced atomically. Persistence calls are
classified as authoritative, rebuildable, or best-effort telemetry; the
authoritative-write guard (`TestPersistenceAuthoritativeWriteGuard`) fails
when new authoritative persistence calls are not error-checked or wrapped by
a named best-effort helper.

**Metadata transactions.** Transactions stage pipeline creates and updates
and apply them atomically. Staging uses the same validation and planning path
as direct creation and update, so a definition a transaction accepts is one
direct creation accepts (and vice versa), and the reverse holds for rejection.
The one deferred check is input-repository existence, because a pipeline
staged later in the same transaction may create that repository; finish
resolves it against the transaction's final shape. Transaction staging runs
validation, planning, operation loading, sequence allocation, and the atomic
temp+sync+rename write under that transaction's lifecycle lock. Concurrent
staging requests allocate unique, monotonic operation sequence numbers and
every accepted operation is durable.

Finish and abort take the same per-transaction lifecycle lock as staging. An
accepted staging racing a finish is either applied by the successful finish
or refused because the transaction no longer exists; a rejected staging is
never applied. Abort removes the transaction directory only after any
in-flight accepted staging completes. Finish validates and conflict-checks
every operation up front: a staged update records the pipeline's version at
staging, so if the pipeline was modified outside the transaction before
finish, the version differs and finish fails with "outside of transaction"
and applies nothing; duplicate names, unknown operations, missing pipelines,
and dependency cycles are refused before any side effect. Apply is journaled:
a durable journal entry exists before each operation's side effects and is
updated as they land. A failed or crashed apply is never observable as a
completed transaction: rollback restores the pre-apply state before
background work restarts, in reverse apply order, removing exactly the side
repos, pipelines, spec commits, and cron tickers the attempt introduced,
restoring prior pipeline records and dedup state, and leaving existing
versions and spec commits untouched. Rollback is idempotent from the same
journal, which is removed only after the whole rollback completes. A retried
finish first rolls back any journal it finds, then applies staged operations
afresh from the pre-apply state; aborting an open transaction rolls back any
journal and removes the transaction directory. Event triggers are held during
apply; after finish, head jobs are scheduled topologically so each applied
pipeline produces exactly one new job and one new output commit, with
in-transaction upstreams settling first.

**Metadata schema migrations.** Two files live under `<state>/metadata/`
(declared authoritative, backup-included, restore-extracted): `versions.json`
is the authoritative schema-version registry, and `migration.json` is an
in-flight crash-recovery hint that is never authoritative and is absent when
no migration is running. Every persisted top-level metadata family has an
explicit descriptor; features register additional families before applying.
The runner inspects/plans/applies pending steps in deterministic sorted
family order and `From → To` order within a family. Each family step:
writes `migration.json` (`in_progress`, family, from, to, step, startedAt);
runs the migration, rewriting each record atomically; commits the stepped
family version to `versions.json` (the recovery commit point); then removes
the journal hint. Crash during a migration replays the idempotent step;
crash after rewrite before registry commit replays and detects already
migrated records; crash after registry commit before journal removal clears
the stale hint without rerunning; a corrupt journal is cleared and cannot
skip a step. A migration failure aborts startup with the error; the daemon
does not serve partially migrated state. Refusals write nothing:
unsupported registry format/version (`ErrCorruptRegistry`/`ErrNewerVersion`),
an unknown persisted family with a positive version or a family version above
the registered current version (`ErrNewerVersion`), an older stored version
with no contiguous registered path (`ErrUnsupportedMigration`), and malformed
JSON or negative versions (`ErrCorruptRegistry`). Built-in steps are
reversible in the documented compatibility sense; full registry and family
table are in [`migrations.md`](../operations/migrations.md). Disposition
backfill is an explicit bounded operator action rather than startup work (see
[Producer disposition authority and retention](#producer-disposition-authority-and-retention)).

**Resumable uploads.** Each resumable upload session has a durable completion
operation id (`completionOpId`, `upl-<32 hex>`). Completion persists a
prepared intent before moving staged bytes into the CAS or appending the
commit record, and the commit operation records the same id as
`operationId`. That commit operation is the authority for whether completion
applied, while session metadata is the acknowledgement copied from it.
Reconciliation classifies a completion as `never-applied`, `prepared`,
`applied`, or `unacknowledged` and retries/status reconcile idempotently
across restart, lost responses, crash after CAS move/before commit save, and
commit save/before session acknowledgement. Repeated complete never appends a
second commit op or bytes. Verification mismatches fail `400` without
committing and remove staged files; after a persistence `500`, callers
inspect the same session and retry `POST .../complete` instead of creating a
new session.

### Scope

All authoritative record/ref/blob writes, metadata transactions and deployment
outcomes, schema registry/migrations, and resumable upload sessions. Atomic
rename protects against torn writes, not storage-media corruption.

### Failure behavior

- A failed authoritative write propagates or is recorded as a durable
  failure/retry; rebuildable/best-effort writes use named wrappers and log
  context.
- Transaction staging/finish/abort: concurrent staging is linearly ordered;
  finish conflict-checks all operations before applying; a failed/crashed
  apply rolls back in reverse order; rollback failure keeps the journal for
  retry.
- Migration refusal or failure aborts startup without serving partially
  migrated state; a corrupt journal cannot skip pending work; a newer unknown
  family/record schema is refused without rewrite.
- Upload verification mismatch fails `400` without committing and cleans
  staged files; a persistence `500` leaves the same session resumable rather
  than requiring a new session.

### Recovery

- A transaction crash or failure is recovered by replaying the journal and
  rolling back before background work restarts; retrying finish applies
  afresh from the durable pre-apply state; abort cleans the transaction
  directory.
- A migration crash is recovered by restarting the same binary: pending steps
  replay idempotently, already-committed steps clear their stale hint, and a
  corrupt registry requires restoring a verified backup or fixing the
  underlying condition without hand-editing state. A newer-schema refusal
  requires a matching/newer binary or restoring a pre-upgrade backup.
- Upload completion reconciliation resumes prepared/unacknowledged sessions
  idempotently and never appends a second commit op or duplicate bytes.
- `sandman backup verify` and restore-drill never mutate live state and can
  validate recovery before restart (see
  [Backup, restore, and semantic verification](#10-backup-restore-and-semantic-verification)).

### Verifying tests

Transactions:
`TestTransactionConcurrentStagingUniqueOps`,
`TestTransactionConcurrentStagingAuditShape`,
`TestTransactionFinishRacingStagingLinearizable`,
`TestTransactionAbortRacingStagingLinearizable`
(`transaction_concurrency_test.go`); parity/rollback:
`TestTransactionValidationParity`, `TestTransactionAcceptedSpecsParity`,
`TestTransactionUpdateParity`,
`TestTransactionRollbackLeavesNoSideEffects`,
`TestTransactionRollbackKeepsExistingSpecCommit`,
`TestTransactionRetryRecoversCrashedApply`,
`TestTransactionStagedPortConflict`, `TestTransactionAtomicApply`,
`TestTransactionInvalidatedByExternalUpdate`,
`TestTxAbortLeavesNoSpecCommits`, `TestTxInspectList`,
`TestTransactionCrashApplyRecoversExactlyOnce`,
`TestBackupRestoreTransactionCrashBoundariesConverge`.

Migrations:
`internal/migrations` tests (`TestNewerAndUnsupportedStateRefused`,
`TestInterruptedMigrationRecoveryForEveryFamily`,
`TestBackfillMigrationCrashMidFamilyIsResumable`,
`TestTriggerMigrationCrashBetweenLedgerAndSidecar`,
`TestCorruptJournalIsClearedAndCannotSkipMigration`,
`TestMigrationRefusesNewerRecordSchema`), `metadata_migrations_test.go`
(`TestPreviousReleaseStateFixturesLoadAndMigrate`,
`TestSyntheticLegacyRecordsMigratePreservingFields`), and
`TestApplyUpgradesLegacyRecordsThenNoOps`.

Resumable uploads:
`TestUploadCompletionPersistenceFailureFixture`,
`TestUploadCompletionReconciliationOutcomes`,
`TestUploadCompletionCrashWindowsAndCommitFinish`
(`upload_completion_test.go`).

Persistence and faults:
`TestPersistenceAuthoritativeWriteGuard`, `persistence_errors_test.go`,
`TestPersistenceFaultUnavailableJobsDirRecoversAfterRestart`,
`TestPersistenceFaultTransactionStagingWriteAndRename`,
`TestPersistenceFaultTriggerLedgerWriteAndRename`,
`TestPersistenceFaultMetadataReadFailure`,
`TestPersistenceFaultBackupInterruptedAndShortWrites`,
`TestPersistenceFaultBackupMetadataReadFailure`, and
`TestPersistenceFaultPartialWriteScratchIgnored`.

### Limitations

Transactions are metadata transactions, not a distributed transaction manager
or general MVCC store; they do not roll back arbitrary external effects of a
transform, there is no cross-daemon coordination, and concurrent readers may
observe intermediate applied operations while an apply is in progress.
Migration rollback follows the compatibility boundaries in
[Compatibility and mixed-version interoperation](#14-compatibility-and-mixed-version-interoperation):
never edit the registry, journal, or records to force migration; restore a
pre-upgrade backup instead. Upload-session recovery covers daemon crash and
persistence windows, not arbitrary network chunk corruption (offset/digest
validation still applies), and temp session metadata/parts are not backup
state. There is no repair for corrupted on-disk state; atomic rename does not
protect against storage-media corruption.

## 8. Intentionally not promised

Deployment identity, approval, storage, replication, federation, and capacity
boundaries are consolidated in
[feature-boundaries.md](feature-boundaries.md). The opt-in implementations
there (`rbac`/sessions/OIDC with partial route authorization, risk
gates/durable approvals, filesystem object mirror, selected pull replication,
in-memory federation prototype, and capacity history/forecast with
placement v2/v3) remain partial; no full qualification, multi-host, or
full-tenancy claim is made and they do not lift the exclusions below.

The following are explicitly outside the contract, so tests must not pin them
and callers must not rely on them:

- Automatic merge, rebase, or unbounded retry of a branch conflict.
- Exactly-once external effects of transform execution; only delivery of a
  downstream wave is exactly once. Transform external writes are not
  sandboxed, intercepted, or rolled back.
- Global ordering or atomicity across independent repositories, branches,
  pipelines, or daemons.
- A total or stable order for datums, glob matches, provenance entries, or
  same-path output concatenation.
- Re-processing unchanged input under a nondeterministic transform without
  `reprocess`.
- Implicit late binding of queued jobs to branch heads that appear after
  request creation, or fallback reconstruction from current heads when a
  recorded input binding is missing or unloadable.
- Automatic recovery of pipelines that crashed, jobs that were in flight, or
  state corrupted or deleted by an operator; no automatic DAG retry,
  dead-letter queue, or failed-job resume.
- MVCC isolation or distributed transactions beyond staged pipeline metadata.
- Durability against storage-media corruption; atomic rename protects against
  torn writes, not a failing disk rewriting committed bytes.
- Hot/live backup restore, transactional archive apply, or inclusion of
  secrets, container/worker state, and excluded rebuildable roots in backups.
- Live federation endpoints/state, full cross-installation active-active
  replication, cloud object-store authority, or multi-tenant isolation; see
  [feature-boundaries.md](feature-boundaries.md) for the complete boundary
  record.

## 9. Recovery expectations, bounded indexes, and state ownership

### Guarantee

A fresh daemon over an existing state directory performs recovery in this
order:

1. Mark jobs that were running or queued when the previous process died as
   failed with reason `daemon restarted mid-job`, retaining their observed
   execution evidence, frozen input bindings, and replay lineage. They are
   never reported successful. Recovery never re-resolves their inputs or
   recomputes an existing manifest
   ([ADR 0001](../adr/0001-input-binding-late-binding-replay.md)). A job
   record is durable authoritative state; terminal settlement is recorded
   before output publication.
2. Roll back any half-applied transaction journal before background work
   restarts.
3. Respawn spout and service pipelines from their preserved marker/input
   state.
4. Restart persisted cron tickers.
5. Reconcile pending size-trigger deliveries (see
   [Trigger accounting](#6-trigger-accounting-and-replay-protection)).
6. Reconcile commit deliveries: every finished revision still on its branch
   is delivered exactly once; records for revisions that never reached the
   branch or are no longer on it are discarded; suppressed records are not
   fired.
7. Start terminal-job retention and delivery-history compaction; scratch
   space and derived indexes are not authoritative.

An open commit left by a crash is not a finished revision: it is not on a
branch, owes no delivery, and must not be treated as published. A finished
record that was saved but never reached its branch (a crash between the
commit-record save and the ref advance) is likewise unreachable from branch
history; reconciliation drops its delivery because the commit is not on the
branch.

**State ownership.** Every top-level state entry under the daemon state
directory is declared in the generated
[`state-ownership.md`](../operations/state-ownership.md) from
`internal/stateinventory`, including authority, backup inclusion, restore
behavior, retention, reset, GC protection, consistency checks, diagnostics,
and schema/upgrade contract. Backups build inventory/exclusions from it,
reset honors wipe/preserve declarations, retention and GC resolve roots and
categories from it, and storage accounting imports the root names.
`TestStateOwnershipRegistryGuard` fails when an undeclared state root appears
and `TestStateOwnershipDocInSync` fails when the generated doc is stale.

**Bounded recovery indexes and terminal compaction.**

- Recovery coordinator (`internal/recovery`) and retention policy/engine
  (`internal/retention`) own rebuild, sweep, and compaction flows while
  treating indexes and checkpoints as derived acceleration state.
- Authoritative delivery state remains one record per key. The derived
  unresolved index (`<state>/deliveries/.index/unresolved.json`, version 1)
  lists only active pending/delivering/legacy-empty keys, so reconciliation
  and health are bounded by outstanding work, not total history. Active saves
  add the index key before the record; terminal saves write the record before
  removing the key; index write failures invalidate the derived index.
  Missing, corrupt, wrong-version, or inconsistent indexes rebuild from
  authoritative live records and self-heal phantom entries without losing
  pending work.
- Terminal compaction writes a minimal acknowledgement tombstone under
  `.compacted/<key>.json` (same key/repo/branch/commit identity and terminal
  `delivered`/`suppressed` state, minus the subscriber retry ledger) before
  removing the live record. Only terminal records strictly before a nonzero
  caller cutoff are selected; pending/delivering records and records with
  pending/failed subscriber ledger entries are never compacted. `Load` and
  `Remove` understand compacted records, keeping repeated notifications and
  trigger replays idempotent. Automatic delivery retention runs at startup and
  hourly with `SANDMAN_DELIVERY_RETENTION` (default `168h`, `0` disables);
  `sandman retention plan` and gated `retention apply --yes` use this cutoff
  and report compaction bytes.
- The orphan recovery checkpoint
  (`<state>/recovery/orphan-checkpoint.json`) is derived branch-ref state.
  Unchanged refs and append-only advances scan no commit history;
  deleted/retargeted branches and newly appearing repositories scan only
  affected repositories; indexed incomplete-publication candidates are always
  checked; a missing, corrupt, or wrong-version checkpoint triggers a full
  baseline scan and rebuild. The checkpoint is written only after a completed
  scan, and `recovery/orphans.json` remains the durable observation report.
- Trigger ledger compaction, the rebuildable job index
  ([`log-retention.md`](../operations/log-retention.md)), and delivery
  compaction bound recovery, health, metrics, listing, and retention cost
  without replacing authoritative records. See
  [`recovery-indexes.md`](../operations/recovery-indexes.md).

### Scope

Startup recovery, stale-job settlement, transaction/retarget/publication
operation reconciliation, delivery and trigger recovery, orphan detection,
state ownership declaration, retention planning/apply, garbage collection
protection, and rebuildable indexes/checkpoints/tombstones.

### Failure behavior

- In-flight queued/running jobs are recorded failed on restart; they are never
  reported successful or silently re-executed.
- An open or unfinished commit is not treated as a published revision; an
  unreachable finished record's delivery is discarded.
- Missing/corrupt/wrong-version derived indexes and checkpoints rebuild from
  authoritative records; a failed index write invalidates the derived index
  rather than trusting stale state.
- An unreadable authoritative record or disposition fails closed; GC defers
  blob collection and reports unknown reclaimability rather than deleting
  evidence.
- Retention plan is read-only; apply requires explicit confirmation and
  protects active jobs, open commits, pending/retryable deliveries, and
  authoritative evidence.

### Recovery

Index/checkpoint rebuild is deterministic from authoritative records.
Delivery reconciliation runs over the unresolved index only; a missing or
corrupt index incurs one rebuild scan, then steady-state work is bounded by
unresolved deliveries. Orphan recovery rebuilds a baseline after a
missing/corrupt checkpoint and then performs incremental per-repo scans.
Compaction is crash-safe (tombstone before live record removal; a crash leaves
both and retry is idempotent).

### Verifying tests

`TestStateOwnershipRegistryGuard`, `TestStateOwnershipDocInSync`,
`TestStateOwnershipRegistryGovernsBackupExclusionsAndReset`,
`TestStateOwnershipResetHonorsRegistry`, `TestStateOwnershipBackupUsesRegistry`,
`TestStateOwnershipOperatorDocLinks`;
`TestUnresolvedIndexTracksActiveAndRebuilds`,
`TestUnresolvedDropsPhantomIndexEntryAfterCrash`,
`TestCompactTerminalRetentionBoundaryAndCrashSafe`
(`internal/publication/index_test.go`);
`TestPublicationIndexRebuildNoPendingLoss`,
`TestPublicationCompactionPreservesUnresolvedAndIdempotency`,
`TestPublicationJournalClearedForTerminalDelivery`,
`TestOrphanCheckpointRebuildAndIndexedCandidates`
(`recovery_index_test.go`); `TestDeliveryCompactionRetentionAndSafety`
(`delivery_retention_test.go`);
`TestTriggerLedgerCompactionRetainsUnresolved`
(`trigger_ledger_durability_test.go`);
`TestJobIndexRebuildOnMissingAndCorrupt`,
`TestJobIndexWriteFailureKeepsAuthoritativeRecord`,
`TestMetricsCountsUseIndexWithoutScanningJobs` (`job_index_query_test.go`);
`TestHealthQueryDoesNotScanJobHistory` (`health_test.go`);
`TestRetentionPlanDryRunAndGatedApply` (`storage_retention_test.go`); and
`TestRecoveryMetricsHealthyAndPopulated` (`metrics_recovery_test.go`).

### Limitations

Indexes, checkpoints, and compacted tombstones are derived or minimal
acknowledgement state and are never authoritative for delivery recovery,
retarget/replay identity, input bindings, or manifests. Compaction permanently
drops the per-subscriber retry ledger for terminal records older than the
cutoff; unresolved or retryable work is never selected. A missing/corrupt
index or checkpoint incurs a full rebuild scan until the next completed write.
No index repairs corrupted authoritative records, and there is no cross-daemon
coordination. Once `SANDMAN_DELIVERY_RETENTION` is `0`, automatic compaction
is disabled; an explicit retention cutoff still requires a positive configured
policy. Retention never prunes authoritative job records, pipeline records,
assessment/disposition evidence, and promotion audit manifests by scratch/log
age.

## 10. Backup, restore, and semantic verification

### Guarantee

A backup is a tar.gz stream ending in a versioned manifest (`format:
sandman-backup`, version 1) that records the captured state roots, excluded
roots, and every included regular file's archive path, byte size, and SHA-256.
The store's `repos` and `tags` trees are captured while the store write lock is
held, so a captured ref and its commit and blobs are present in the same
archive. Daemon-owned roots are explicit (`jobs`, `pipelines`, `dedup`, `logs`,
`spout`, `triggers`, `transactions`, `deliveries`, `journal`, `audit`,
`recovery`, `health`, `artifacts`, `backfills`, `metadata`, and the other roots
declared in [state-ownership.md](../operations/state-ownership.md)). Temporary
`.tmp` files are omitted, and each regular file is hashed from the exact bytes
written into the archive.

Secret material is excluded by design: the `secrets` root and each job's
`jobs/<id>/secrets` subtree are not archived; all other job files remain.
Delivery `deliveries/.index` and `deliveries/.compacted` state is captured
recursively. Backup responses and archives must not stream secret values to an
unauthenticated or off-host caller.

Backups are captured with a reference-before-target ordered barrier
(`snapshot.model = ordered-capture-v1`): metadata roots first using atomic
per-file reads and the registry's exclusion rules; the store-locked
repos/tags tree last, once, under the store write lock. Because every writer
persists an immutable commit record before writing metadata that names its
commit id, any metadata record captured has its commits, parent chain, refs,
and referenced CAS blobs captured in the same archive; commits landing after
the metadata barrier appear only as benign extra/open revisions. The store
write lock is held only for the repos/tags copy, not across metadata roots or
the whole archive.

`sandman backup verify <archive>` (and `internal/backup.Verify`) reads the
archive only and never modifies live state. It fails nonzero on a missing or
duplicate manifest, unsupported format/version, an incomplete manifest state
inventory, missing, duplicate, corrupt, or unexpected entries, and truncated
tar or gzip streams. `backup verify`, `backup restore-drill`, and scheduled
backup verification also run the semantic reference verifier after
manifest/inventory/SHA-256 checks and refuse dangling job, repository,
pipeline, delivery, transaction, backfill, promotion, quarantine, or producer
disposition references with structured issues naming archive-relative paths
and references, never file contents. Legitimate retention/deletion/compaction
allowances are explicitly flagged rather than hidden.

`backup restore-drill` verifies and safely extracts into a fresh empty target
(rejecting absolute paths, traversal, links/devices, unsupported tar types),
refuses a non-empty target, validates critical JSON records, and with
`--deep` runs the read-only logical consistency check against the extracted
state. `--skip-record-check` skips only the critical JSON precheck and never
deep checks or archive verification. Scheduled backups verify the landed temp
archive before atomic rename and never publish an unverified archive.

Restoring a verified archive is manual: stop the daemon, extract into the
state directory, start the daemon, then check health and doctor. A restored
state converges to the same recovered state as restarting from the original
directory across publication crash boundaries (including an intent saved
before the head moved) and transaction apply crash boundaries. Restoring a
current backup preserves the migration registry, so an older framework binary
refuses to serve it before reading state. Producer disposition records restore
byte-for-byte; an archive restoring a managed output commit without its
disposition does not fabricate one and remains fail-closed until bounded
backfill or a verified restore supplies evidence.

### Scope

Operator-created, API, CLI, and scheduled backups; manifest/checksum/state
inventory verification; semantic reference verification; restore-drill
validation; manual restore of control-plane state; backup retention of
scheduled archives.

### Failure behavior

- Any capture or streaming error aborts the archive (scheduled path publishes
  no partial archive; verify fails truncated/invalid archives); a failed
  scheduled verification does not rename an unverified archive.
- Verify fails explicitly on corrupt/truncated/duplicate/missing/unexpected
  entries or unsupported archive format/version.
- Semantic verification refuses reference skew/dangling references; it never
  repairs or deletes state.
- Restore-drill refuses unsafe entries, non-empty targets, invalid critical
  records, or deep-check findings; explicit target output is cleaned of
  partial extraction on failure.
- Restoring an old or newer incompatible archive fails explicitly according to
  the compatibility rules; there is no silent downgrade or rewrite.

### Recovery

Verify with `sandman backup verify` and `sandman backup restore-drill`; on
failure, resolve the underlying state condition and take a fresh verified
backup rather than deleting state or weakening the manifest. For rollback,
restore a verified pre-upgrade backup into a stopped state directory and start
the matching/previous binary; recreate secrets and static peers out of band.
Scheduled archives are retained under the bounded retention rules (newest
scheduled artifact always preserved; config/state never pruned).

### Verifying tests

`TestBackupTarRoundTrip` (`internal/store/backup_test.go`),
`TestBackupExcludesSecrets`,
`TestBackupManifestIncludesRecoveryState`,
`TestBackupVerifyDetectsCorruptAndMissingEntries`,
`TestBackupRestoreRecoversInterruptedPublication`,
`TestBackupRestoreBackfillRecords`,
`TestBackupRestoreBackfillResumeNoDuplicateWork` (`backup_test.go`),
`TestBackupVerifyCommand` (`internal/cli/backup_test.go`),
`TestBackupRestorePublicationCrashBoundariesConverge`,
`TestBackupRestoreDurablePublicationIntentConverges`,
`TestBackupRestoreTransactionCrashBoundariesConverge`
(`restore_boundary_test.go`), `TestBackupRestoreRoundTrip`
(`conformance/backup_test.go`), `TestJobArtifactsBackupInventory`
(`manifest_artifacts_test.go`),
`TestBackupSemanticConsistencyDanglingJobOutputFixture`,
`TestBackupSemanticConsistencyConcurrentJobFinishIsConsistent`,
`TestBackupSemanticConsistencyCaptureReferenceSkewFaultsAreRefused`,
`TestBackupSemanticConsistencyScheduleVerifiesSemanticInconsistency`,
`TestSemanticVerifierValidatesDispositions`,
`TestBackupConcurrentWritesRestoreProperty`,
`TestBackupCaptureBarrierConcurrentWritesStayConsistent`,
`TestBackupCaptureAllRootsDetectMissingOrCorruptEntries`,
`TestBackupBackfillCaptureLockAndStagingHygiene`,
`TestBackupArchiveWalkToleratesVanishedEntries`,
`TestBackupConcurrentBackfillRewriteStaysConsistent`,
`TestBackupReverseReferenceOrderPreventsJobDeliverySkew`,
`TestBackupRestoreDaemonStartupReconcileServeReplay`,
`TestScheduledBackupArtifactPassesRestoreDrillAndVerify`,
`TestRunDrillDeepValid`, `TestRunDrillDeepViolationAndSkipRecordCheck`,
`TestCurrentBackupPreservesMetadataRegistryAndLegacyVerifier`,
`TestPersistenceFaultBackupInterruptedAndShortWrites`, and
`TestPersistenceFaultBackupMetadataReadFailure`.

### Limitations

Restore is an offline operator procedure, not a live hot restore or
transactional archive apply. The archive is a point-in-time snapshot of
atomic files: the store ref/commit/tag set is captured atomically under its
write lock, while independent daemon-owned directories are not a single
cross-directory snapshot. `.tmp` scratch and secrets are omitted, and external
container/worker state is not included. Verification checks archive integrity
and manifest consistency; semantic verification proves authoritative reference
consistency, not media corruption beyond checksums and not absence of every
cross-root concurrent mutation. Old archives whose manifest predates the
current state inventory fail current verification explicitly; use the matching
release verifier when available or manual extraction followed by current
startup migration as documented in
[`compatibility.md`](../reference/compatibility.md).

## 11. Deadlines, cancellation, and quality-gated outcomes

### Guarantee

**Deadlines and cancellation.** Pipelines may declare a whole-job execution
deadline through `transform.jobTimeout` or phase/total controls
(`queueTimeout`, `placementTimeout`, `preparationTimeout`,
`evaluationTimeout`, `publicationTimeout`, `totalTimeout`), validated on
pipeline creation/project validation and carried through execution
plans/manifests. All durations are positive Go durations; explicit phase
values and `jobTimeout` must not exceed `totalTimeout` when set. Runtime
per-phase timers arm only for explicitly configured phase fields;
`totalTimeout` (when set, else `jobTimeout`) arms the whole-job deadline and
structured `job_timeout:` evidence. Explicit phase controls arm per-phase
watchdogs over the shared job cancellation context and kill registered local
containers on expiry. One shared execution context per job carries the armed
deadline and cancellation to transform dispatch, output preparation, quality
evaluation (including custom check commands), quarantine writes, egress, and
settlement. Custom quality-check timeouts are bounded by the remaining job
deadline and record configured/effective timeout and deadline attribution.

An expired deadline or cancellation settles deterministically as
`state: "killed"` with all-or-nothing empty output, no downstream wave, no
partial output, and no quarantine write. Late quality, egress, or settlement
results never override that precedence. Structured timeout evidence
(`timedOut: true`, `timeout.{schemaVersion, configured, deadlineAt, expiredAt,
reason, cancelledBy, phase?}`, and measured `phases.*Seconds`/`timedOutPhase`)
is persisted on the job and immutable manifest before output publication and
survives restart. All exit paths release placement leases/devices, quota
reservations, the pipeline gate, and running handles. Coordinator and worker
both enforce deadlines; a worker returns a distinct `jobDeadlineExpired` flag
when it observed the deadline.

**Zero-datum and partial-failure quality.** A job whose resolved inputs
enumerate no datums never opens an output commit. Every zero-datum job records
its classification in `<state>/jobs/<jobID>/zero_datum.json`:
`legitimate_empty`, `unresolved_pairing`, `configured_empty`, or `violating`.
A declared quality block is evaluated against the empty dataset before success
settlement; a rejecting or failing-closed evaluation settles `failure` with
the distinguishable quality reason and never publishes an output commit or
moves the production branch. Pipelines without a quality block keep the
historical zero-datum `success` with no output commit.

When some datums fail, successful datums' partial output is merged and the
declared quality contract is evaluated against the real failed-datum ratio
and partial output before terminal publication. Quality-gated partial
failures default to `partialOutput: retain`: staged output is uploaded into a
managed `retained` finished commit without moving any branch head. Explicit
`publish` advances the production branch only after the gate passes; explicit
`quarantine` copies to quarantine and abandons the original managed commit.
A failed or fail-closed gate suppresses production regardless of
partial-output policy, and fail-closed evaluation/report-persistence errors
abandon the managed commit. Cancelled and deadline-expired jobs keep
all-or-nothing empty output. The quality evidence classification vocabulary is
`absent_policy`, `passed`, `failed`, `unavailable`, `wrong_revision`, and
`mismatched_hash`; missing, wrong-revision, or tampered evidence is never
silently treated as passed.

**Outcome dimensions and protected quality evidence.** Every terminal job
record and inspected job exposes an additive `schemaVersion: 1` `outcome` with
independent `execution` (`success`, `partial_failure`, `failure`, `cancelled`),
`dataQuality` (`passed`, `rejected`, `unavailable`, `skipped`), and
`publication` (`published`, `quarantined`, `retained`, `suppressed`)
dimensions that never overwrite each other. Legacy records without `outcome`
are derived on read without mutation; new terminal writes persist the
document. A declared quality contract is bound to the producing
execution/revision identity and persisted in the job record, the embedded
quality report, and an independent protected mirror under
`jobs/.quality-evidence/` outside job scratch/view subtrees and not a blob.
Protected evidence survives retention, GC, scratch removal, and deletion of
the job record.

**Managed output commit disposition.** Every job that opens an output revision
records it as a managed commit (`managedJobId`, `managedPipeline`). A terminal
non-publication path transitions that revision to an explicit terminal
lifecycle instead of leaving an open commit:

- `abandoned` — a rejected/suppressed/quarantined revision is marked
  `finished: true` with no branch head advance; writes, finish, and rebase are
  refused; record and blobs remain as non-destructive evidence.
- `retained` — policy-preserved partial output uploads staged bytes into the
  managed commit before `finished: true`; the branch head does not move.
- `discarded` — non-destructive cleanup acknowledgement changing lifecycle
  only; record, operations, and blobs remain intact.

Startup recovery (`markStaleJobsFailed`) reconciles the crash window between a
durable terminal rejection and commit disposal: terminal jobs with
`outcome.publication` `suppressed`, `quarantined`, or `retained` and a
still-open managed commit are abandoned (or uploaded and retained)
idempotently before serving new work; a duplicate recovery pass is a no-op.
Published and user commits are never touched. Managed abandoned, retained, and
discarded commits are excluded from orphan-failure classification and
protected under retention/GC, health, and destination-scoped promotion
diagnostics. Diagnostics expose the lifecycle on commit inspection
(`lifecycle`, `lifecycleReason`, `managedJobId`) and the publication
dimension/lifecycle on job inspection (`outcome.publication`,
`outcome.outputCommitLifecycle`); `Store.ManagedCommitSummary` /
`ManagedCommitSummaryForRepo` expose bounded read-only open/abandoned/
retained/discarded and reason counts.

### Scope

All pipeline jobs with deadlines, cancellation, or quality declarations;
zero-datum and partial-failure jobs; custom quality checks and quarantine;
outcome documents on job records/manifests/wire; protected quality evidence;
and every job-managed output commit's terminal lifecycle.

### Failure behavior

- Timeout/cancellation precedence: settles `killed` with all-or-nothing empty
  output, no downstream wave, no partial output, no quarantine write; late
  success/failure/egress/quality cannot override.
- Quality gate failure: production output is suppressed, managed commit
  abandoned, job settles `failure` with quality reason; quarantine copy only
  per policy and never notifies downstream or touches production branch.
- Quarantine write failure: job fails closed with quarantine failure reason;
  a partial quarantine commit is never treated as published.
- Quality report persistence failure or undecodable quality block: fail-closed
  with no production publication and no downstream trigger.
- Zero-datum quality rejection fails with distinguishable reason and no output
  commit/branch move; unresolved pairing is never classified as legitimate
  empty data.
- Managed terminal non-publication never leaves an open commit on a production
  branch; startup recovery is idempotent and never guesses for jobs with no
  durable terminal disposition.

### Recovery

- Timeout evidence and manifest persist before publication and survive
  restart; stale-job recovery preserves already-recorded timeout fields.
- Startup recovery converges an open managed commit from durable
  `outcome.publication` (abandon or upload+retain) exactly once; duplicate
  passes are no-ops.
- Protected quality evidence and abandoned/retained/discarded commit records
  and blobs remain durable evidence across retention/GC and backup/restore.
- Quality report sidecar absence/corruption is never treated as passed;
  inspection preserves the durable quality summary with availability/error
  information, and the quality evidence endpoint reports explicit
  not-found/error.

### Verifying tests

Deadlines:
`TestDeadlineCancellationPrecedenceDeadlineDuringSlowFailingQualityCheckSettlesTimeout`,
`TestDeadlineCancellationPrecedenceCancelDuringSlowQualityCheckPropagatesSettlement`,
`TestDeadlineCancellationPrecedenceCustomCheckTimeoutBoundedByJobDeadline`,
`TestDeadlineCancellationPrecedenceCustomCheckCancellationPropagates`,
`TestDeadlineCancellationPrecedenceSettlementDeadlinePrecedenceOverEgressFailure`,
`TestDeadlineCancellationPrecedenceSettlementDeadlineBeforePublicationPublishesEmptyKilledRevision`,
`TestJobDeadlineTimeoutSettlesKilledWithStructuredEvidenceAndReleasesResources`,
`TestJobDeadlineReleasedPlacementLeaseAfterRemoteWorkerTimeout`,
`TestWorkerExpiredJobDeadlineRequestReportsStructuredTimeoutFlag`,
`TestJobPhaseDurationsReportedInJobAndExplain`,
`TestPreparationTimeoutEnforcedWithPhaseEvidence`,
`TestWaitingPhaseTimeoutEnforcedWhileQueued`,
`TestEvaluationTimeoutEnforced`, `TestPlacementTimeoutEnforced`,
`TestPublicationTimeoutEnforced`,
`TestTotalDeadlineTakesPrecedenceOverLongerPhaseTimeout`,
`TestTotalTimeoutArmsWholeJobDeadline`.

Quality/outcomes/managed commits:
`TestZeroDatumQualityFixtures`, `TestJobOutcomeIndependentDimensions`,
`TestJobOutcomeLegacyDerivedOnRead`,
`TestJobOutcomeManifestAndWireContract`,
`TestPartialFailureQualityEvaluationBeforePublication`,
`TestQualityContractDeclarationValidation`,
`TestQualityContractPolicyAndReportHashes`,
`TestQualityGateCustomCheckFailurePreservesPreviousProduction`,
`TestQualityGateFailAndDisabledPoliciesDoNotQuarantine`,
`TestQualityGateFailureQuarantinesOutputAndBlocksProduction`,
`TestQualityQuarantineWriteFailureFailsClosed`,
`TestQualityReportPersistenceFailureFailsClosed`,
`TestProtectedQualityEvidenceSurvivesOutsideScratch`,
`TestManagedOutputCommitLifecycleRejectedQualityJobAbandonsManagedOutputCommit`,
`TestManagedOutputCommitLifecycleStartupRecoveryAbandonsTerminalRejectedOpenCommit`,
`TestManagedOutputCommitLifecycleManagedCommitRetainedPartialRecoveryUploadsStagedOutput`,
`TestManagedOutputCommitLifecycleManagedCommitDiscardCleanupIsNonDestructive`,
`TestManagedOutputCommitLifecycleManagedCommitDiagnosticsAcrossHealthGCAndPromotion`,
`TestRetentionPruningPreservesDispositionAndRejectsNonScratchDirs`,
`TestSemanticVerifierValidatesDispositions`.

### Limitations

A timeout or cancellation does not retroactively stop external side effects of
a transform; late quality/egress/settlement results never override the killed
precedence. A discarded managed commit deletes no payload; abandoned/retained
commits are not visible production heads. Outcome dimensions are not a license
to publish failed or rejected partial output; a failed quality gate never
reaches production, and quality evaluation is not skipped for zero-datum or
partial jobs. Startup recovery does not guess for jobs with no durable
terminal disposition. Standard output/commit evidence constraints apply:
quality evidence survives retention/GC only within its declared protection
scope; evaluators must not fabricate absent evidence.

## 12. Promotion and quality evidence

<a id="11-promotion-quality-backup-and-recovery-guarantees-c1-c12"></a>

### Guarantee

**Promotion workflow.** Dataset promotion moves a destination branch pointer
to an existing finished revision in the same repository; it never creates a
commit or rewrites history (see [ADR 0004](../adr/0004-dataset-promotion.md)).
References are `repo@branch`, `repo@<16-hex-commit>`, bare commit, or tag;
cross-repository promotion is refused (`promotion_cross_repo_unsupported`),
destination repository/branch must exist with a finished head, and path
suffixes/internal `spec` are rejected. Plan is deterministic and read-only:
identical live state and request options produce byte-identical JSON and the
same `planHash`, and planning never moves a branch, creates a delivery/job,
writes an audit record, or mutates quarantine state.

Apply re-plans server-side from live state and never trusts a client plan. It
enforces strict request/key/ref/plan pin validation (`expectedDestinationHead`
required, optional `expectedSourceCommit`/`expectedPlanHash`), destination
existence/finished head, source existence/finished/same repository/complete
readable evidence, non-empty source unless `allowEmpty`, and execution
eligibility/validation outcomes under the selected policy. `require` refuses
ineligible producers and `failed`/`unavailable` validation (`validation_failed`
/ `validation_unavailable`, HTTP 422); explicit `advisory` applies and records
`validation.overridden: true` plus the failed/unavailable evidence in the
audit manifest; an explicit audited `override: {actor, reason}` permits
recovery from validation/eligibility blocking and is recorded in the audit
manifest. A no-op returns terminal `noop` without writing the ref, creating a
delivery, or spawning jobs. The linearization point is the store write-lock
CAS `RetargetBranchExpected`; a concurrent commit finish, retarget, or
competing promotion makes one writer win and the loser gets
`destination_head_changed` (409) with expected/current heads and no ref move.
The destination branch-mutation lifecycle lock serializes promotions with
existing branch retargets.

Promotion record identity is deterministic from the idempotency key
(`promo-<32 hex>`), and `requestHash` covers normalized action, canonical
source/destination, promotion id, expected heads/plan hash, validation policy,
override, and `allowEmpty`. Same key + same hash replays the stored terminal
outcome without branch move or delivery; same key + different hash returns
`idempotency_conflict` (409) and leaves the stored record untouched. An
interrupted `open` record whose destination head is still expected head is
finalized `aborted` and never auto-applied; if the head already equals the
result revision, recovery ensures the durable delivery and finalizes
`completed`; any other head finalizes `conflict` without rewriting or
compensating the ref. Every apply attempt that reaches plan preconditions
persists a terminal immutable audit manifest and transitional open/applied
records under `<state>/promotions/` (declared authoritative, backed up,
restored, wiped by reset, never age-pruned, GC-protected) with embedded plan
snapshots so audit evidence survives later state changes or source/destination
deletion.

Apply reuses the durable publication journal for the destination key
`(repo, destination branch, result revision)` to deliver the downstream wave
exactly once (create/promote/resume/already-delivered), with the destination
branch as watched identity. No-op and rollback apply never create, promote, or
consume a delivery. Retries, replays, duplicate keys, and reconciliation
cannot spawn a second job because the subscriber ledger and durable job
records are authoritative.

Rollback (`action: rollback`) uses the same plan/apply CAS and audit rules
with an optional `downstreamPolicy` in `none`, `recompute`, or `restore`
(default `none`): `none` moves no downstream branch and notifies nothing;
`recompute` restores the destination first and schedules a durable normal
recompute job per eligible direct inconsistent pipeline without rewriting
downstream heads or creating a destination delivery; `restore` restores each
downstream output branch by compare-and-swap from its recorded/verified
evidence after the destination CAS, never recomputes/notifies, and refuses
before mutation with `rollback_restore_unavailable` when required evidence or
targets are missing. Workspace environment promotion policy is enforced
server-side on plan and apply/rollback: environment `validationPolicy` is a
floor, `allowEmpty` can be granted, `allowOverride: false` refuses override
(`promotion_override_not_allowed`, 403), protected branches reject direct
retarget/delete unless allowed, and `requireContracts` is surfaced.

**Producer execution eligibility and quality evidence.** Promotion planning
enforces execution eligibility for every producer job contributing to the
source revision, routed through the immutable revision assessment described
below. A producer is eligible only when its job state is `success`, its
manifest/evidence is readable, and its recorded quality evidence is valid.
Under default `require`, failed, killed, skipped, running, queued,
partial/quality-rejected producers and missing/wrong/tampered evidence block
with structured `kind: "producer"` checks and blocking reasons (for example
`producer_failed`, `partial_output`, `producer_killed`, `producer_skipped`,
`producer_running`, `producer_queued`, `quality_rejected`,
`manifest_missing`, `quality_evidence_unavailable`,
`quality_evidence_wrong_revision`, `quality_evidence_mismatched_hash`);
`advisory` records `validation.overridden: true` with the evidence. Producer
membership is resolved through the durable reverse provenance index, not by
scanning historical job directories; indexed entries are verified against
bounded authoritative evidence anchors and stale/missing targets are
re-projected in memory without mutating derived state; corrupt/missing/
wrong-version indexes rebuild deterministically or fail explicitly.

Producer eligibility is one pure component decision (`internal/promotion`
`EvaluateProducerEligibility`) over structured assessment, quality, manifest,
execution, and durable-disposition evidence. Blocking reasons carry explicit
source attribution (`assessment`, `disposition`, `producer`, `quality`,
`manifest`); duplicate codes keep the most authoritative source in that order
and project as sorted codes. The producer check status is the most severe outcome
`failed > unavailable > passed`, independent of contributor order. A managed
producer with missing disposition evidence fails closed in the component as
`producer_disposition_missing`; scan/integrity issues take precedence over the
recorded verdict; missing, unknown, mismatched, or deleted-record evidence is
never `passed` or `skipped`. Promotion's legacy derivation is intentionally the
narrow promotion view: unpersisted legacy producers can be `production_ready`
in promotion while inspect/explain reports `unverified`
(`pipeline_version_unavailable`); persisted assessments are authoritative and
this legacy divergence is explicit and tested.

A declared quality contract is bound to producing execution/revision identity
(`policyHash`, `reportHash`, pipeline/version/spec, output commit, plan hash,
execution identity) and persisted in the job record, embedded structured
report, and independent protected mirror under `jobs/.quality-evidence/`.
Promotion distinguishes `absent_policy`, `passed`, `failed`, `unavailable`,
`wrong_revision`, and `mismatched_hash`; missing, wrong-revision, or tampered
evidence blocks under `require` and is never treated as skipped/passed.
Protected evidence survives retention, GC, scratch removal, and job-record
deletion. Manifest/datum/commit evidence for producers is protected by
retention and GC and reported explicitly unavailable when lost.

**Reverse provenance index.** The durable checksummed projection at
`<state>/indexes/provenance.jsonl` (`sandman.provenance.index v1`,
`projectionVersion` 1, `classifierRulesVersion` 1) is derived, never
authoritative evidence: it is deterministically rebuilt/backfilled from
authoritative records, valid entries are verified against bounded evidence
digests, corruption or missing/wrong-version state triggers rebuild, and
minimal query surfaces (`GET /api/v1/repos/{repo}/commits/{commit}/provenance`,
`GET /api/v1/provenance/status`, `POST /api/v1/provenance/rebuild`) expose
read-only lookup/status/rebuild. Lineage/impact/trace and promotion consume
the index without falling back to historical job-directory scans, while
existing lineage contracts remain compatible (see
[ADR 0010](../adr/0010-reverse-provenance-index.md),
[`trace.md`](../guides/trace.md),
[`dataset-analysis.md`](../guides/dataset-analysis.md)).

### Scope

Same-repository promotion plan/apply/rollback and audit manifests, idempotency
and lost-response reconciliation, downstream delivery preview/delivery, source
producer eligibility, declared quality contracts/protected evidence,
destination environment policy, and the derived reverse-provenance index.

### Failure behavior

- Invalid request/key/ref/policy/downstream policy/override returns structured
  4xx before branch mutation/audit reservation; unfixable pre-plan resolution
  errors create no audit record; precondition/validation/conflict refusals
  persist a terminal rejected/conflict record replayed by key.
- Concurrent destination changes, stale plan pins, source changes, or
  competing promotions fail with typed 409 codes and no ref move.
- Under `require`, any failed/unavailable producer check or validation check
  blocks with HTTP 422 `validation_failed`/`validation_unavailable`; apply
  re-plans server-side so a stale/crafted plan or pin cannot bypass current
  disposition/lifecycle checks.
- A missing report for a producer with a required contract or persisted
  quality summary yields a required `quality_report` check status
  `unavailable` and a blocking `validation_unavailable`, never skipped.
- `override` is an audited exceptional recovery path, not a bypass of
  plan/head/CAS pins or non-overridable blockers such as `source_empty`;
  invalid override is `invalid_override` (400) before audit/branch mutation;
  destination policy with `allowOverride: false` refuses override (403).
- Missing/unreadable provenance index or missing source evidence fails
  explicitly; planning never guesses or substitutes current state.
- Rollback `restore` refuses missing/mismatched/corrupt restore evidence
  before any branch mutation with structured gaps.

### Recovery

- Interrupted `open`/`applied` promotion records reconcile from live
  destination head and delivery journal on startup and lazily on same-key
  retry/by-key discovery; a head equal to result finalizes completed with the
  durable delivery, expected head aborts, any other head finalizes conflict.
- Same-key retries return stored outcomes; lost responses are discoverable by
  key or transaction id without repeating the branch move or delivery.
- Promotion audit manifests and delivery records survive backup/restore and
  startup reconciliation; restored records preserve same-key behavior.
- Corrupt/missing provenance indexes rebuild deterministically; authoritative
  records are not repaired by the index.
- Promotion does not auto-replan or auto-rollback; recovery of a rejected or
  conflict record is via the documented operator procedure or a new request.

### Verifying tests

Promotion workflow:
`TestPromotePlanProvenanceEvidenceAndValidation`,
`TestPromotionIDDeterministic`, `TestPromotionPlanHashCanonical`,
`TestPromoteApplyCASAdvancesOnceAndAudits`,
`TestPromoteApplyMissingEvidenceAndAuditLog`,
`TestPromoteRollbackRestoresPriorRevisionOnce`,
`TestPromoteRollbackNoDownstreamReplay`,
`TestPromoteRollbackDownstreamRestoreRevertsDerivedDatasets`,
`TestPromoteRollbackDownstreamRestoreRefusesMissingEvidence`,
`TestPromoteRollbackRestoreRefusesCorruptOrMissingConsistencyEvidence`,
`TestRollbackReportsRestoreFailure`, `TestRollbackTxJournalPropagatesRestoreFailure`,
`TestWorkspaceEnvironmentPromotionPolicies`,
`TestCrossOriginPromotionApplyGuardWithoutAuth`,
`TestPromotionApprovalApproveConsumeAudit`,
`TestPromotionApprovalConsumptionSurvivesCrashAndRetry`,
`TestPromotionApprovalExpiryIdempotencyAndList`,
`TestPromotionApprovalRejectCancelRevokeAndRedaction`,
`TestPromotionApprovalRollbackAndInvalidation`,
`TestApprovalExpiryCancelRevokeAndOverrideDistinctness`,
`TestApprovalStateMachineApproveRejectConsume`,
`TestPromotionRiskGatesFailClosedOverrideAndWorkspaceValidation`,
`TestPromotionDeliveryCrossFeature`, `TestProjectApplyLostResponseRecoversFinishedOutcome`.

Producer eligibility/quality evidence:
`TestPromotionProducerEligibilityFailedProducerFixtureBlockedByDefault`,
`TestPromotionProducerEligibilityStateMatrix`,
`TestPromotionProducerEligibilityAuditedOverride`,
`TestPromotionQualityEvidenceContractPersistedAndPlanEvidence`,
`TestPromotionQualityEvidenceFailureTaxonomyAndApply`,
`TestPromotionQualityEvidenceRetainedSurvivesRetentionAndGC`,
`TestPromotionQualityEvidenceRetainedBlocksWhenJobRecordMissing`,
`TestPromotionEligibilityConsumesPersistedAssessment`,
`TestPromotionAssessmentFailClosed`,
`TestPromotionPlanProducerAssessmentFieldsJSONShape`,
`TestPromotionDestinationPolicyMatrix`,
`TestPromotionPersistedAssessmentQualityAnchorTamper`,
`TestPromotionAssessmentEligibilityMatrix`,
`TestDestinationPromotionPolicyMatrix`,
`TestPromotionManagedDispositionEligibilityMatrix`,
`TestPromotionManagedDispositionPlanApplyParity`,
`TestPromotionManagedDispositionDeletionDoesNotImproveEligibility`,
`TestPromotionManagedDispositionOverrideAndPolicy`,
`TestPromotionManagedDispositionAnchorMismatchAndMultipleProducers`,
`TestPromotionManualRevisionRemainsPromotable`,
`TestProducerDeletionCannotBypassPromotionValidation`,
`TestProducerDispositionPromotionInvariantMatrix`,
`TestProducerDispositionPromotionInvariantAcrossLifecycle`,
`TestProducerDispositionPromotionInvariantLegacyBackfill`,
`TestPromotionAssessmentModelDispositionPrecedenceAndDeletion`,
`TestEvaluateProducerEligibilityDispositionIntegration`, and
`TestEvaluateDispositionGateMatrix`.

Reverse provenance index:
`TestProvenanceIndexCorruptionRecovery`,
`TestProvenanceIndexRestartRebuildAndLegacyBackfill`,
`TestProvenanceIndexWriteFailureDoesNotFailAuthoritativeWrites`,
`TestProvenanceIndexWritesOnTerminalPublicationAndQualityChanges`,
`TestProvenanceHTTPStatusLookupRebuild`,
`TestProvenanceLookupRepairsStaleEvidenceAndTracksDeletion`,
`TestPromotionProvenanceIndexUnavailableReturnsExplicitError`,
`TestPromotionProvenanceIndexedMatchesReconstruction`,
`TestPromotionProvenanceVerifiesFreshnessAndRepairsCorruptIndex`,
`TestPromotionPlanProvenanceUsesIndexWithoutHistoricalJobScan`,
`TestDatasetLineageTraceUseIndexesWithoutHistoricalJobScan`,
`TestDatasetImpactUsesPrerequisiteIndexesAndMatchesReconstruction`.

### Limitations

An override is an audited exceptional recovery path, not a general bypass of
plan/head/CAS pins; missing or tampered evidence is never silently treated as
passed; promotion does not auto-replan or auto-rollback. Promotion is
same-repository branch CAS only; cross-repository promotion and cross-daemon
coordination are unsupported. Reverse-provenance index entries are derived
accelerations, not authority; consumer integration is additive and existing
lineage/trace endpoints retain their existing contracts. Producer
dispositions and assessments govern managed outputs; direct manual/external
commits remain subject to existing explicit validation/`allowEmpty` policy
(see [Producer disposition authority and retention](#producer-disposition-authority-and-retention)
and [Revision assessment and production eligibility](#revision-assessment-and-production-eligibility)).

## Producer disposition authority and retention

### Guarantee

Every revision produced by a job-managed output commit has a durable,
immutable producer disposition under `<state>/dispositions/<outputCommit>/`.
This is the commit-keyed authority that survives loss of the producing job
record, provenance index, scratch tree, logs, artifact manifest, or protected
quality evidence, and that promotion planning and apply consume before any
branch mutation.

> **Producer-disposition invariant.** A job-managed output revision's durable
> producer disposition records the producer's terminal disposition and is
> written before the terminal job record/output becomes visible. It survives
> job deletion, retention, GC, restart, backup/restore, and later evidence
> loss; it is never weakened, rewritten to a more permissive value, or deleted
> before its output revision/commit record is gone. Promotion eligibility can
> never improve because execution history was removed.

Corollaries:

1. **Deletion invariance.** Removing a job record, scratch tree, log, artifact
   manifest, or quality evidence never changes a managed producer from
   blocked/unknown to eligible and never erases its blocking reason.
2. **Fail closed on missing evidence.** A managed output commit with a
   missing, unreadable, unsupported, conflicting, schema-mismatched, or
   `unknown` disposition is ineligible; its required producer validation check
   is `failed` or `unavailable`, never `passed` or `skipped`. A managed
   revision is never reclassified as manual/external because its producer
   record was deleted.
3. **Write-once authority.** Once recorded for terminal settlement, the
   disposition is immutable. Later events are represented by the existing
   authoritative commit lifecycle and job records, not by rewriting the
   disposition to look more permissive.
4. **No content leakage.** Records contain identifiers, bounded reasons,
   digests, datum counts, and timestamps only — never file contents, logs,
   secrets, environment values, or credentials.

### Scope

**Managed output commits** — revisions with managed markers
(`managedJobId`/`managedPipeline`, or a managed commit lifecycle), produced
by pipeline/job execution, including an explicit manual pipeline run
(`producer.manualRun: true`). These require a durable disposition for promotion
eligibility. Multiple producers of one revision are all enumerated: an output
revision is ineligible unless every producer is eligible.

**Zero-output jobs** — a job that never opens an output commit (zero-datum
success, cancellation/timeout before output, suppressed failure with no
revision) has no disposition record; its job record and revision assessment
remain the evidence, and promotion still requires explicit `allowEmpty`
policy where applicable. A terminal path that opened an output commit (even an
empty or propagated one) does have a disposition.

**Direct manual/external commits** — revisions with no managed commit markers
and no producer evidence have no required disposition and remain
manual/external (`external_unassessed`, `ownership: "manual"`,
`required: false`); existing explicit validation/`allowEmpty`/override policy
governs them. They are never fabricated into managed job failures by backfill
or deletion guards. Manual pipeline runs are managed for eligibility
(`manualRun` is diagnostic, not an exemption), and their downstream
propagation remains governed by the existing manual-run rule.

**Durable authority and record contract.**

- **Layout and identity:** `<state>/dispositions/<outputCommit>/<producer>.json`
  (`job-<jobId>.json` for job/manual-run producers, `manual.json` for an
  explicit manual producer record). The record is output-commit keyed so the
  planner can find it from the commit record alone, independent of job and
  provenance indexes. IDs/filenames are path-safe segments; traversal and
  symlink components are refused, and no write can escape the registered
  `dispositions` root.
- **Sealed schema:** schema version 1 only, canonical JSON, deterministic
  `pd-` ID and `recordHash`, bounded completeness
  (`complete`/`partial`/`failed`/`abandoned`/`unknown`), ownership
  (`managed`/`manual`), execution/datum/publication/quality/input-binding and
  digest evidence. No wall-clock value participates in canonical content.
  Readers strictly verify schema, ID, subject/path binding, hash, and job
  anchors before trusting any field.
- **Write-once persistence:** settlement persists temp + `fsync` + atomic
  no-clobber link before the terminal job record and managed output lifecycle
  become visible; the job record carries additive
  `dispositionId`/`dispositionHash` anchors. An identical rewrite is an
  idempotent success; differing bytes for the same key are an integrity
  conflict and are never overwritten. No HTTP/CLI route mutates disposition
  records; inspection is read-only.
- **State ownership:** the root is declared authoritative, backup-included,
  restore-extracted, retention-none, reset-wipe, GC-protected, and
  schema-versioned in
  [`state-ownership.md`](../operations/state-ownership.md) and
  `internal/stateinventory`. `sandman storage` reports its aggregate
  commit/record counts and bytes without paths, contents, or secrets.

### Failure behavior

Promotion planning resolves managed producers from the source commit's
managed markers, `<state>/dispositions/<sourceCommit>/*.json`, the reverse
provenance index, surviving job records, and retained protected quality
evidence; a job directory is not required to know a managed producer exists.
Apply re-plans server-side from live state and never trusts a client plan.

- A `complete` disposition is necessary, not sufficient: promotion also
  re-verifies surviving job/manifest/quality/assessment evidence, hashes,
  subject identity, commit lifecycle, and destination policy. Missing or
  inconsistent surviving evidence still blocks.
- Under the default `require` policy, a failed, partial, abandoned,
  quality-rejected, killed, skipped, or unknown managed producer is ineligible.
  Plan emits a required `kind: "producer"` check (`producer:<jobId>` or a
  synthetic `producer:<commit>`), structured `producerJobs[]` fields, blocking
  reasons (preserved codes such as `producer_failed`, `partial_output`,
  `quality_rejected`, `not_published`, `producer_killed`, plus additive
  `producer_disposition_missing`, `producer_disposition_unreadable`,
  `producer_disposition_schema_unsupported`, `producer_disposition_conflict`,
  `producer_disposition_mismatch`, `producer_disposition_unknown`,
  `producer_record_deleted`, and `producer_state_missing`), and
  `validation.outcome` of `failed` or `unavailable`. Apply refuses with HTTP
  422 `validation_failed` / `validation_unavailable`, does not move the
  destination head, creates no delivery, and persists the rejected audit
  record. A stale/crafted plan or request pin cannot bypass the current
  disposition.
- Disposition-versus-commit lifecycle mismatch (for example a `published`
  record whose managed commit is abandoned/open, or a non-publishing record
  whose commit advanced a branch) blocks as `producer_disposition_mismatch`;
  it is never repaired to eligible and never moves refs.
- Explicit `advisory` or an audited `override` (`{actor, reason}`) may make a
  plan applyable only as the existing documented exceptional path: the
  original failed/unavailable outcome, producer check, and blocking evidence
  remain in the plan and durable promotion manifest, with
  `validation.overridden: true` and actor/reason recorded; a destination
  policy with `allowOverride: false` refuses the override. Deleting history
  never makes a revision eligible or erases its blocking reasons.
- Manual/external revisions remain outside managed-producer eligibility and
  never gain a fabricated managed producer entry.
- A deletion guard that cannot derive a record writes an explicit fail-closed
  `unknown` disposition (`source: deletion_guard`) rather than leaving a
  managed commit producer-less. GC refuses blob collection rather than risk
  deleting producer evidence when disposition reachability is incomplete.
- Diagnostics (`sandman check`, `sandman doctor`, health,
  `GET /api/v1/provenance/status`, `sandman explain commit`,
  `sandman promote inspect`, `job inspect`, `commit inspect`, and
  `sandman storage`) expose bounded, redacted, read-only summaries distinguishing
  `manual` revisions from managed missing/unknown/unverified evidence and
  reporting `producerDispositions` counts, capped samples, and remediation
  codes; deep check reports the disposition violation/warning codes without
  contents, logs, secrets, or host paths. Remediation is bounded backfill,
  restore of authoritative sealed records from a verified backup, or a
  compatible binary for a newer schema — never deleting job records, commits,
  or dispositions to silence a finding. Diagnostics never repair state.

### Recovery

- **Settlement ordering** makes crash windows fail closed: a crash before the
  disposition write leaves no terminal job record, and recovery settles both;
  a crash after the disposition write but before terminal job/commit
  finalization leaves the disposition authoritative while existing startup
  reconciliation converges the open managed commit from durable
  `outcome.publication` (idempotently, never guessing). Duplicate recovery is
  a no-op. Promotion cross-checks the converged commit lifecycle and blocks on
  any mismatch.
- **Backfill is explicitly off the startup path.** Startup does not scan and
  rewrite the whole repository history. Historical managed output commits
  lacking dispositions are backfilled in bounded, resumable passes with
  `sandman dispositions backfill` (`--dry-run`, `--limit N` capped at 1000,
  default 100, `--all`) or the bounded backfill API; a durable cursor inside
  the dispositions root resumes interrupted passes. Repeating a completed pass
  is a no-op.
- Backfill derives a record with the same classifier as settlement from
  surviving terminal job, commit lifecycle, assessment, manifest, and quality
  evidence. Existing valid records are verified and never rewritten; a
  differing derived record, corrupt record, or unsupported newer
  schema/format is reported and left fail-closed. When the job record is
  missing, only provable negative evidence (failed assessment or protected
  quality report) is used; insufficient evidence writes an explicit `unknown`
  disposition with `producer_record_deleted`/`evidence_unknown`, never
  `complete`. Manual/unmanaged commits are skipped and never fabricated. See
  [`migrations.md`](../operations/migrations.md#disposition-backfill).
- `deleteJob`, `deleteCommit`, and pipeline deletion materialize and verify
  affected producer dispositions before removing state; they never delete,
  rewrite, or truncate an existing disposition. Output commit records, branch
  heads, file contents, and disposition bytes remain unchanged, and
  provenance re-projection keeps the producer visible after job deletion.
- Retention never prunes, compacts, or rewrites `dispositions`; job
  scratch/log retention and delivery compaction do not walk the root, and job
  records are not pruned by scratch retention. Blob GC protects the
  `dispositions` root and treats `producerDispositions` as a reachability
  source: each disposition's output commit and frozen input binding/input
  commits protect their tree blobs even after the job record is gone. If any
  disposition file or directory entry is unreadable/corrupt, reachability is
  incomplete: `gc --dry-run` reports `reclaimableKnown: false`, omits blob
  candidates with a note, and apply/GC refuses blob collection rather than
  risk deleting producer evidence. See
  [`storage-retention.md`](../operations/storage-retention.md).
- Backups include the `dispositions` root as authoritative metadata; the
  semantic verifier strictly validates every present disposition schema/seal,
  subject/path/filename binding, and output/input commit references. A
  disposition whose producing job record was deleted is an explicit valid
  allowance (`deleted_job_disposition`); a missing disposition output/input
  commit is an integrity issue. Restore-drill extraction preserves the sealed
  disposition bytes exactly; an archive restoring a managed output commit
  without its disposition does not fabricate one and remains fail-closed
  (`missing_producer_disposition` violation in deep check, promotion blocked)
  until backfill or a verified restore supplies evidence. Restoring a
  pre-disposition archive therefore never makes a managed revision promotable.
- Full reset (`POST /api/v1/reset?yes=1` / `sandman reset --yes`) wipes the
  `dispositions` root together with the rest of the state directory; reset
  aborts on corrupt/unreadable disposition JSON rather than wiping around
  corruption (removing the corrupt record restores reset). Empty/absent
  dispositions are normal.
- `dispositions` is a registered metadata family at version 1 with a
  reversible `0→1` baseline that creates no fabricated records. A newer family
  version is refused by the migration runner (`ErrNewerVersion`); readers
  treat unknown newer record `schemaVersion`/format as unsupported and fail
  closed. There is no in-place downgrade or rewrite; recover with a matching
  binary or a verified pre-upgrade backup. See
  [`migrations.md`](../operations/migrations.md).
- Unreadable/corrupt, unsupported-schema, conflicting duplicate producer,
  path/subject/hash/anchor mismatch, `unknown` completeness, and
  disposition/lifecycle mismatch are distinct fail-closed states. They never
  classify as `complete` or eligible and never become manual/external.
  Explicit `unknown` records preserve uncertainty rather than guessing.
- Assessment and disposition agreement is verified when both survive: a
  subject, execution-state, or outcome disagreement blocks
  (`producer_disposition_mismatch`). When the job/assessment is gone, the
  commit-keyed disposition plus surviving evidence still drives eligibility;
  absent evidence remains blocked. The pure promotion disposition gate
  (`EvaluateDispositionGate`) is invoked by the combined producer eligibility
  component, which owns status precedence: failed outcomes outrank unavailable
  evidence (`missing`, `unreadable`, `schema_unsupported`, `conflict`,
  `mismatch`, `unknown`, `record_deleted`). Deleting the producing job never
  turns a managed revision into manual/external or a passing validation:
  output commit bytes, branch heads, and disposition bytes are unchanged.

### Verifying tests

Record and lifecycle:
`TestSealDecodeAndDeterministicIdentity`,
`TestDecodeRefusesUnsupportedAndMalformedDocuments`,
`TestProducerDispositionSuccessPublishesCompleteRecord`,
`TestProducerDispositionPartialRetainRecordsPartial`,
`TestProducerDispositionPartialPublishKeepsBlockingReasons`,
`TestProducerDispositionCompleteFailureRecord`,
`TestProducerDispositionQualityRejectionRecordsFailed`,
`TestProducerDispositionAbandonedQuarantinedRecord`,
`TestProducerDispositionCancelAndKillRecordNegative`,
`TestProducerDispositionZeroDatumNoRecordWhenNoOutput`,
`TestProducerDispositionWriteOnceConflictRefused`,
`TestProducerDispositionSurvivesJobDirRemoval`,
`TestProducerDispositionRestartRecoveryIdempotent`,
`TestProducerDispositionStartupRecoverySkipsLegacyClosedOutputs`,
`TestProducerDispositionRejectNewerSchemaAndMigrationFamily`,
`TestProducerDispositionUnknownFailsClosed`,
`TestProducerDispositionSummaryJSONShape`,
`TestProducerDispositionSummaryBackwardCompatibleOmissionAndDecode`.

Backfill:
`TestProducerDispositionBackfillComplete`,
`TestProducerDispositionBackfillPartial`,
`TestProducerDispositionBackfillFailed`,
`TestProducerDispositionBackfillAbandoned`,
`TestProducerDispositionBackfillMissingProducerWritesUnknown`,
`TestProducerDispositionBackfillMissingProducerNegativeEvidence`,
`TestProducerDispositionBackfillManualCommitNotFabricated`,
`TestProducerDispositionBackfillIdempotentAcrossRestart`,
`TestProducerDispositionBackfillPartialBatchAndResume`,
`TestProducerDispositionBackfillDoesNotRewriteValidRecord`,
`TestProducerDispositionBackfillPreservesSettlementRecord`,
`TestProducerDispositionBackfillStartupBoundedAndResponsive`,
`TestProducerDispositionBackfillHTTPRouteBounded`.

Promotion:
`TestPromotionManagedDispositionEligibilityMatrix`,
`TestPromotionManagedDispositionPlanApplyParity`,
`TestPromotionManagedDispositionDeletionDoesNotImproveEligibility`,
`TestPromotionManagedDispositionOverrideAndPolicy`,
`TestPromotionManagedDispositionAnchorMismatchAndMultipleProducers`,
`TestPromotionManualRevisionRemainsPromotable`,
`TestProducerDeletionCannotBypassPromotionValidation`,
`TestProducerDispositionPromotionInvariantMatrix`,
`TestProducerDispositionPromotionInvariantAcrossLifecycle`,
`TestProducerDispositionPromotionInvariantLegacyBackfill`,
`TestPromotionAssessmentModelDispositionPrecedenceAndDeletion`,
`TestEvaluateProducerEligibilityDispositionIntegration`, and
`TestEvaluateDispositionGateMatrix`.

Lifecycle protection:
`TestDispositionLifecycleDeleteJobGuardPreservesAndMaterializesAuthority`,
`TestDispositionLifecycleRetentionAndGCPreserveDispositionAuthority`,
`TestDispositionLifecycleUnreadableDispositionDefersBlobGCAndReports`,
`TestDispositionLifecycleBackupVerifyRestoreAndMissingDispositionFailClosed`,
`TestDispositionLifecycleResetWipesDispositionsAndCorruptAborts`,
`TestDispositionLifecyclePathAndSymlinkDenied`,
`TestSemanticVerifierValidatesDispositions`,
`TestProducerDispositionDeleteJobGuardAndStateRoot`,
`TestDispositionReferencesProtectCommitsAndReportReachability`,
`TestRetentionPruningPreservesDispositionAndRejectsNonScratchDirs`,
`TestUnreadableDispositionDefersBlobGCAndReports`.

Diagnostics/inspection:
`TestProducerDispositionInspectionDeletedJobSurvival`,
`TestProducerDispositionInspectionIsReadOnly`,
`TestProducerDispositionInspectionMissingManualAndUnavailable`,
`TestProducerDispositionInspectionSurfaces`,
`TestProducerDispositionInspectionCLI`,
`TestProducerDispositionInspectionCLIRedaction`,
`TestDiagnosticsDistinguishManualFromManagedMissing`,
`TestHealthDispositionDiagnosticsStatesAndRemediation`,
`TestHealthDispositionUnverifiedStatesAndConflicts`,
`TestDiagnosticsBoundedAndRedacted`,
`TestDiagnosticsSuggestBackfillOrRestoreNotDeletion`,
`TestDiagnosticsHealthyFixtureNoNoise`,
`TestDoctorAndCheckHealthyFixtureNoDispositionNoise`,
`TestDoctorReportsUnknownDisposition`,
`TestCheckReportsMissingProducerDisposition`,
`TestStatusCommandReportsDispositionDiagnostics`,
`TestDeepCheckAndHealthAgreeOnDispositionStates`,
`TestDeepCheckDetectsDispositionViolationsWithoutMutation`,
`TestDeepCheckDetectsDispositionLifecycleMismatch`,
`TestDeepCheckValidDispositionGraphPasses`,
`TestDeepCheckManualRevisionNoDispositionIsClean`,
`TestStorageReportsDispositionRoot`, and
`TestStateOwnershipRegistryGuard`.

### Limitations

- A disposition is minimal, bounded authority, not a content/log/artifact
  archive: it does not store file contents, logs, secrets, environment values,
  credentials, or re-executable quality results. Those remain separate state
  roots with their own retention/backup rules.
- Completeness is not promotion eligibility. The record never overrides a
  stricter surviving check and never grants promotion by itself; promotion
  recomputes eligibility, and destination policy/override rules are unchanged.
- There is no mutation API/CLI for dispositions, no auto-repair, no automatic
  conflict resolution, and no silent rewrite of corrupt, unknown,
  legacy-differing, or newer-schema records. Promotion refusal never moves the
  destination head or creates a delivery.
- Backfill is operator-triggered and bounded, not synchronous startup work;
  until it runs (or a verified backup is restored), pre-disposition managed
  output commits stay fail-closed in diagnostics and promotion. Manually
  authored revisions are outside managed-producer dispositions and are never
  backfilled as managed failures.
- Deleted job manifests/quality evidence are not magically retained. A deleted
  job whose disposition is `complete` still fails closed by default when
  required surviving evidence is missing; any exceptional recovery requires
  the audited override path, never deletion-induced eligibility.
- Diagnostics are bounded best-effort observations (samples capped,
  `truncated: true` when elided), not a repair engine; deep check is
  read-only. Zero-output jobs have no disposition by design, and
  promotion/backfill still require existing `allowEmpty`/validation policy.
- Assessment and disposition are complementary: the assessment is the detailed
  per-job decision keyed by job ID; when the job/assessment is gone, the
  commit-keyed disposition plus surviving evidence governs, and absent
  evidence remains blocked. The combined eligibility component consumes both
  as structured inputs and never re-runs the settlement disposition classifier
  or rewrites a disposition. See
  [producer-disposition-design.md](producer-disposition-design.md),
  [`promotion.md`](../guides/promotion.md),
  [`migrations.md`](../operations/migrations.md),
  [`state-ownership.md`](../operations/state-ownership.md),
  [`storage-retention.md`](../operations/storage-retention.md),
  [`backup.md`](../operations/backup.md),
  [`deep-check.md`](../operations/deep-check.md), and
  [`runbook-operations.md`](../operations/runbook-operations.md).

## Revision assessment and production eligibility

### Guarantee

The immutable revision-assessment model
([ADR 0009](../adr/0009-revision-assessment.md),
[revision-assessment.md](../guides/revision-assessment.md),
[revision-assessment.schema.json](../revision-assessment.schema.json))
defines one durable decision per terminal producing job: frozen subject and
evidence anchors, policy snapshot, publication outcome, closed
`classification`, explicit `productionEligible`, and sorted
blocking/warning `reasons[]`. Classification precedence is `unverified` →
`quality_rejected` → `execution_failed` → `no_output` → `not_published` →
`production_ready`; `productionEligible` is true only for
`production_ready` with no blocking reason. External/manual commits remain
`external`/ineligible until explicit validation/`allowEmpty` policy allows
promotion. Historical replay/backfill assessments are isolated from live
pipeline/dedup state.

A persisted assessment under `<state>/assessments/<jobId>.json` is written
before the terminal job record, anchored by `assessmentId`/`assessmentHash`,
strictly decoded and subject-bound when consumed; unreadable, invalid,
tampered, or subject-mismatched assessments fail closed as
`assessment_unavailable`/`assessment_subject_mismatch`, never as eligible.
Terminal records without a persisted assessment receive a read-only
legacy-derived assessment using the same classifier rules. Promotion
eligibility consumes persisted assessments, re-verifies recorded quality
report-hash anchors, and exposes additive producer evidence
(`assessmentOrigin`, `assessmentId`, `assessmentHash`, `classification`,
`productionEligible`) in plan/apply, job inspection, explain job/commit,
promotion plan, and SDK summaries. Job inspection, explain job/commit, and
promotion plan producer evidence expose a bounded `assessment` summary
(`client.AssessmentSummary`) to operators and the SDK; the CLI renders the
same values in `sandman job inspect`, `sandman explain job|commit`, and
`sandman promote plan`, including explicit absence, legacy-derived,
unreadable/mismatched, external, and multi-producer cases.

### Scope

Terminal job assessments for normal, manual, historical replay/backfill, and
zero-output paths; promotion producer eligibility; destination-environment
policy and override authorization; operator/SDK inspection/explain/promotion
summaries; legacy records without a persisted assessment.

### Failure behavior

- Missing, unreadable, tampered, subject-mismatched, or unsupported
  assessment evidence fails closed (`unverified` or explicit assessment
  unavailable/mismatch error); it never silently becomes eligible.
- Missing, wrong-revision, or mismatched-hash quality evidence classifies
  `unverified`; verified quality failure classifies `quality_rejected` even
  when execution succeeded; partial output with a quality block is
  `not_published` unless explicit `publish` passed complete evidence.
- Destination policy refusal or invalid explicit override is rejected before
  audit reservation/branch mutation; an override does not replace the
  recorded assessment classification `productionEligible`, and existing
  `eligible`/blocking fields remain the final promotion projection.
- Summaries report absence/unreadable/mismatched states explicitly rather than
  substituting a derived decision for a referenced missing/corrupt record.

### Recovery

Persisted assessments are immutable and survive restart, backup/restore,
retention, GC, and job deletion according to their declared authoritative
protection; legacy records derive read-only assessments without mutating the
stored record. Missing referenced assessment evidence is reported explicitly
and fails closed until restored from a verified backup or re-established by
supported execution. Deep-check validation of assessments remains pending as a
diagnostic enhancement; historical deletion of authoritative evidence follows
the documented deep-check allowances and is never permission to mutate an
assessment.

### Verifying tests

`TestRevisionAssessmentSuccessPersistedAndImmutable`,
`TestRevisionAssessmentPartialFailure`,
`TestRevisionAssessmentExecutionFailure`,
`TestRevisionAssessmentQualityRejected`,
`TestRevisionAssessmentMissingEvidence`,
`TestRevisionAssessmentQualitySuccessProductionReady`,
`TestRevisionAssessmentZeroDatumNoOutput`
(`revision_assessment_test.go`), and
`TestRevisionAssessmentSealDecodeAndTamperDetection`,
`TestRevisionAssessmentClassificationPrecedenceAndReasonSorting`
(`internal/assessment/assessment_test.go`),
`TestRevisionAssessmentClassificationMatrix`
(`internal/assessment/classification_matrix_test.go`),
`TestRevisionAssessmentClassificationMatrixCrossFeature`
(`revision_assessment_matrix_test.go`); promotion consumption and destination
policy by `TestPromotionEligibilityConsumesPersistedAssessment`,
`TestPromotionAssessmentFailClosed`,
`TestPromotionPlanProducerAssessmentFieldsJSONShape`,
`TestPromotionDestinationPolicyMatrix`,
`TestPromotionPersistedAssessmentQualityAnchorTamper`
(`promotion_policy_matrix_test.go`), and
`TestPromotionAssessmentEligibilityMatrix`,
`TestDestinationPromotionPolicyMatrix` (`internal/promotion/policy_test.go`);
operator/SDK exposure by
`TestRevisionAssessmentInspectExplainPersisted`,
`TestRevisionAssessmentInspectExplainLegacyAbsenceAndUnavailable`,
`TestRevisionAssessmentExplainCommitExternalAndAggregate`
(`assessment_surfaces_test.go`),
`TestRevisionAssessmentSummaryJSONShape` (`client/assessment_test.go`), and
`TestJobInspectRevisionAssessmentCLI`,
`TestRevisionAssessmentCLIRedaction`
(`internal/cli/assessment_test.go`). All are selected by
`make qualify-promotion-quality`.

### Limitations

An assessment is an immutable per-job decision, not a substitute for the
commit-keyed producer disposition when the job record is deleted; the
disposition plus surviving evidence governs after job loss. Deep-check
validation of assessments remains pending. Policy evaluation does not grant
promotion by itself: destination policy, explicit override authorization, and
other plan/head/CAS checks still apply. Legacy-derived assessments are
read-only and do not rewrite legacy records. Promotion's legacy derivation is
the narrow verified-promotion view, not the full inspect/explain derivation,
so unpersisted legacy records can differ across those surfaces as documented;
structured reasons and status precedence are shared by the pure promotion
component but are not persisted into revision-assessment records.

## 13. Deep semantic consistency check

### Guarantee

`sandman check --deep` (API `POST /api/v1/check/deep`, Go client `CheckDeep`,
CLI `sandman check --deep [--repo <repo>|--job <job-id>] [--verify-blobs]
[--json]`, and `sandman backup restore-drill <archive> --deep`) is a strictly
read-only logical graph verifier over durable state
([ADR 0007](../adr/0007-deep-consistency-check.md)). It reports stable finding
codes/severities (`violation`, `warning`, `allowed`), sorted deterministic
findings and checks, explicit legitimate retention/deletion allowances,
remediation codes, and scan bounds; hitting any bound or finding cap marks the
report `truncated: true`, `complete: false`, and `status: "failed"` rather
than clean. CLI exit codes are `0` passed, `1` failed (violations, incomplete
scan, or runtime/API failure), and `2` usage errors; `--repo`/`--job` are
mutually exclusive and unknown targets return `not_found`.

Checks cover record parse/schema; repository refs/commits/parents/provenance/
blobs/tags; pipeline records/version archives/spec commits; job records/
bindings/output commits/manifests/datum evidence/replay/delivery links;
quality reports/quarantine; artifact manifests/blobs; deliveries and
subscriber ledgers; promotions/rollback evidence; backup config/artifacts;
and producer dispositions (`missing_producer_disposition` violation for a
finished managed output revision without a durable record,
`producer_disposition_unreadable`/`_schema_unsupported`/`_conflict`/
`_mismatch` violations, and `producer_disposition_unknown` warning; manual
revisions need no disposition). Metadata-only by default; blob content digests
are checked only with bounded opt-in `--verify-blobs`. Restore-drill deep
checks run against the immutable extracted target, never live state;
`--skip-record-check` skips only the critical JSON precheck and never deep
checks. Deep check never mutates state, reads or compares secret values,
re-executes quality checks/transforms, probes images, recomputes promotions,
or requires a historical promotion head to equal the current head; triggers,
notifications, quotas, backfills, transactions, and worker caches are outside
the core v1 node/edge set. Live scans are best-effort relative to concurrent
mutations; restore-drill deep checks are deterministic against the archive.

### Scope

Full graph, repository-scoped, job-scoped, and restore-drill deep scans;
metadata findings/allowances/remediation; opt-in bounded blob verification.
Legitimate allowances cover terminal scratch/log retention, compacted
delivery tombstones, unreferenced blob GC, aged scheduled backup archives,
backup-excluded roots, explicit job/commit/pipeline/repo/branch deletion,
reset empty state, and in-flight publication states; each allowance names its
reason and never excuses live references or missing authority.

### Failure behavior

Any violation, unreadable/inconsistent authoritative record, unsupported
newer record schema, truncated/incomplete scan, or runtime/API failure yields
`status: "failed"` (exit 1); a truncated scan is never clean. CLI/API errors
use stable codes (`not_found`, `invalid_request`, `consistency_failed`) and
never include file contents, logs, secrets, or host-private paths.

### Recovery

Deep check is diagnostic only; it does not repair state. Operators follow the
finding's remediation code (restore authoritative record/blob from a verified
backup, repair from supported workflows, bounded `sandman dispositions
backfill`, compatible binary, or no action for an explicit allowance), never
delete records or run GC/retention to silence a finding, then rerun the same
scope and require `status: "passed"`, `complete: true`, `truncated: false`.
See [`deep-check.md`](../operations/deep-check.md).

### Verifying tests

`TestPerCheckViolations`, `TestDefaultDoesNotHashAndVerifyBlobsDoes`,
`TestAllowancesAndInFlight`, `TestScopesAndErrors`,
`TestExplicitJobDeletionAndBackupAllowances`, `TestBoundsAndDeterminism`,
`TestDeepCheckAPIContractAndReadOnly`, `TestCheckDeepCLIContract`,
`TestRunDrillDeepValid`, `TestRunDrillDeepViolationAndSkipRecordCheck`,
`TestDeepCheckDetectsDispositionViolationsWithoutMutation`,
`TestDeepCheckDetectsDispositionLifecycleMismatch`,
`TestDeepCheckValidDispositionGraphPasses`,
`TestDeepCheckManualRevisionNoDispositionIsClean`,
`TestDeepCheckAndHealthAgreeOnDispositionStates`, and
`TestStateOwnershipRegistryGuard`.

### Limitations

Diagnostic only; no repair, GC, replay, or state mutation. Deep check does not
validate revision assessments yet. Metadata-only by default (blob content
digests only with bounded `--verify-blobs`), no secret inspection, no
quality/transform/image/promotion recomputation, and no historical-head
equality requirement. Free-form legacy/synthetic opaque labels are not treated
as durable commit/job references. Newer record schema versions are violations.
Concurrent live scans are best-effort; a `--deep` restore drill is fully
deterministic.

## 14. Compatibility and mixed-version interoperation

### Guarantee

**Additive wire and record evolution.** New evidence and optional fields are
additive within a supported schema version, default to empty or `omitempty` on
the wire, and are ignored by older decoders where the contract allows unknown
fields. Per-record `schemaVersion` values and metadata-family registry versions
are independent compatibility contracts. A newer record schema, newer family
version, unknown positive family, or unsupported registry format is refused
with an explicit error and no rewrite (no best-effort decode). An older stored
version loads only through a registered contiguous migration path. Legacy read
paths are explicit and bounded (for example version-0 input bindings matched by
original repo/branch, legacy records without frozen backfill plans); they fail
when required identity or evidence is unavailable and never re-resolve current
branch heads. Unknown fields are preserved where documented during migration;
secret values are never rewritten. See
[ADR 0019](../adr/0019-schema-compatibility-and-mixed-version-interoperation.md),
[compatibility.md](../reference/compatibility.md), and
[migrations.md](../operations/migrations.md).

**Mixed daemon, CLI, and worker negotiation.** The daemon advertises version,
protocol range, and capabilities; workers advertise version, protocol, and
capabilities at registration. Legacy registrations omitting
protocol/capabilities are accepted as protocol 0 with `legacyProtocol: true`
and a compatibility warning. Same-major minor/patch skew and unparseable
versions negotiate with a warning; unsupported protocol versions and
major-version skew are refused with HTTP 426 before registry mutation. New
clients calling endpoints absent from an older daemon receive a clear HTTP
404/typed client error; features introduced after the older release have no
silent fallback. The worker shared token remains an additive header and token
enforcement is off when no token is configured; a worker without the header
meeting a token-enforcing daemon fails clearly before registration or
execution. Mixed old and new workers against one daemon are supported for the
additive wire contract; cache and other optional capabilities are used only
when advertised by the worker. `GET /api/v1/capabilities` and
`sandman capabilities` expose the same negotiation document.

**Compatibility evidence categories.** Each compatibility combination is
classified as `pass` (contract-compatible behavior verified against released
fixtures and the current tree), `fail` (explicit refusal pinned by tests such
as 401/404/426, backup verification rejection, or newer-version refusal), or
`unsupported` (cannot be executed in the harness or outside the claim, with
its precondition documented rather than reported as passing). The fixture set
pins previous-release state load/startup migration, synthetic pre-schema
records, newer-record refusal, text handshake and HTTP endpoint/bodies,
old/new worker payloads, worker token behavior, backup
verification/extraction, and rollback/downgrade outcomes.

**Persisted state and backup compatibility.** Previous-release state fixtures
(v0.3.9, v0.3.18, v0.3.21) load after startup migration: version-0 input
bindings use the documented legacy path, manifests/artifact records load,
trigger ledger version 1/versionless with `.seen.json` migrates to version 2
with sidecar removal, backfill schema 1 migrates to schema 2 with
`inputPolicy: "original"` and a legacy reconstruction warning appended once
while preserving fields. Records whose schemaVersion is newer than supported
are refused (`ErrNewerVersion`) without rewrite. Current backups preserve the
backup manifest format (`sandman-backup` v1) and include a superset of older
state roots, so older verifiers accepting every listed entry can verify a
current archive; older archives predating the current state inventory or with
no manifest fail current `backup verify` explicitly (their state files remain
extractable into a stopped state directory and load through current startup
migration). Restoring a current backup preserves `metadata/versions.json`, so
an older framework binary refuses to serve it before reading state. In-place
downgrade across framework releases fails explicitly (`ErrNewerVersion`);
in-place downgrade to pre-framework releases is contract-limited/unsupported
because those binaries do not guard newer state. Backup-before-upgrade is
mandatory; safe rollback restores a verified pre-upgrade backup and starts
the previous binary.

**Rolling upgrade and drain.** A rolling upgrade drains workers through the
supported drain/undrain procedure, verifies protocol/capability compatibility
before placing work, and keeps a mixed fleet serving only compatible job
payloads. Drain state, in-flight leases, and job placement are owned by the
control plane; an upgrade does not reinterpret or rewrite in-flight job
records. Workers are rolled one at a time and verified compatible; daemon
state migrations never run in place against a live mixed binary fleet. See
[`rolling-upgrades.md`](../operations/rolling-upgrades.md),
[`worker-draining.md`](../operations/worker-draining.md),
[`upgrade-recovery.md`](../operations/upgrade-recovery.md), and
[`capabilities.md`](../reference/capabilities.md).

### Scope

Daemon/CLI/worker wire and capability compatibility, persisted record schema
versions and migration-family registry, backup archive compatibility,
rollback/downgrade boundaries, rolling upgrades, and worker drain/undrain.
Compatibility claims without retained previous-release binaries are stated at
contract-fixture strength; the opt-in released-binary matrix runs actual
assets separately.

### Failure behavior

- Unsupported protocol/major-version skew returns HTTP 426 before registry
  mutation; legacy registrations warn; absent old endpoints return 404/typed
  errors with no silent fallback.
- Newer/unknown state, corrupt registry, unsupported migration path, or
  newer per-record schema is refused before serving, without rewrite.
- Old backup verification fails explicitly for missing manifest or incomplete
  state inventory; corrupt/truncated/duplicate entries are rejected.
- Restoring a current backup into an older framework binary is refused;
  in-place downgrade does not edit registry/version records.
- A worker whose token/credentials/capabilities are incompatible fails clearly
  before registration or execution.

### Recovery

- On upgrade failure or interruption, restart the same binary and let the
  runner replay idempotent migrations; do not delete or edit
  `metadata/versions.json` or `metadata/migration.json`. Fix the underlying
  disk/permission/record condition and restart, or restore a verified
  pre-upgrade backup with the matching previous binary.
- On compatibility refusal (`ErrNewerVersion`), install a matching/newer
  binary or restore a pre-upgrade backup.
- On lost deployment/worker responses, use the documented idempotency
  key/outcome discovery or drain/undrain recovery; never compensate by
  hand-editing state.
- Restore old backups by extracting into a stopped state directory and
  starting current code (which bootstraps/migrates) only when the archive was
  extracted safely; verify with the matching release binary where its verifier
  exists.

### Verifying tests

`TestCompatibilityMatrixExpectedOutcomes`,
`TestCompatibilityMatrixOldCLITextHandshakeWithCurrentDaemon`,
`TestCompatibilityMatrixOldCLIHTTPEndpointsAndBodiesAcceptedByCurrentDaemon`,
`TestCompatibilityMatrixNewCLIAgainstOldDaemonCapabilities`,
`TestCompatibilityMatrixMixedWorkerDaemonWireContracts`,
`TestCompatibilityMatrixMixedHostRegistrationAndWorkerToken`,
`TestCompatibilityMatrixWorkerTokenIsAdditiveHeader`,
`TestCurrentBackupPreservesMetadataRegistryAndLegacyVerifier`,
`TestPreviousReleaseStateFixturesLoadAndMigrate`,
`TestPreviousReleaseBackupFixturesHaveExplicitLimitations`,
`TestSyntheticLegacyRecordsMigratePreservingFields`,
`TestMigrationFixtureProvenanceAndDirectories`,
`TestMigrationRefusesNewerRecordSchema`,
`TestNewerAndUnsupportedStateRefused`,
`TestInterruptedMigrationRecoveryForEveryFamily`,
`TestBackfillMigrationCrashMidFamilyIsResumable`,
`TestTriggerMigrationCrashBetweenLedgerAndSidecar`,
`TestCorruptJournalIsClearedAndCannotSkipMigration`,
`TestIdentityV2MigrationRefusalAndStrictState`,
`TestObjectStoreConfigMigrationPreservesFieldsAndNoOps`,
`TestObjectStoreConfigMigrationRefusesNewerSchema`,
`TestLegacyBasicAndDisabledCompatibility`,
`TestJobOutcomeLegacyDerivedOnRead`,
`TestExecutionPlanLoadValidationAndLegacyCompatibility`,
`TestSideEffectPolicyLegacyDefaults`,
`TestLegacyBindingsCompatibility`,
`TestLegacyRequestCompatibilityAndUnsatisfiedBindings`,
`TestJobManifestLegacyRecordWithoutDatumResultsCompatible`,
`TestWorkerDrainQueuesJobAndUndrainRestoresPlacement`,
`TestHostRegistrationLegacyAndCurrentCapabilities`,
`TestRegisterHostRequiresWorkerToken`,
`TestRegisterHostWorkerTokenCoexistsWithBasicAuth`,
`TestRegisterHostWorkerTokenDefaultOff`,
`TestRegisterHostSendsWorkerToken`,
`TestWorkerExecRequiresWorkerToken`,
`TestWorkerExecWorkerTokenDefaultOff`,
`TestExecOnHostSendsWorkerToken`, and
`TestExecOnWorkerSendsTokenFromEnv`.

### Limitations

No previous-release binaries are retained for the default compatibility
harness; old-CLI/old-daemon/old-worker rows are contract-tested from
reconstructed wire/record fixtures, not by executing tagged release binaries
(the opt-in released-binary matrix exercises pinned assets separately).
v0.3.9 backups have no manifest, and v0.3.18/v0.3.21 manifests declare a state
inventory that predates `backfills`/`metadata`; current verification rejects
those archives explicitly. Restoring with an old binary and in-place downgrade
to pre-framework releases are not executed by the harness; the documented safe
rollback is restoring a verified pre-upgrade backup. `fail` outcomes are
intentional explicit refusals/errors, not silent fallback. Compatibility does
not promise that removed `.seen.json` state can be recovered by v0.3.9 after
trigger-ledger migration; restore a pre-upgrade backup.

## 15. Security, trust boundaries, and secret isolation

### Guarantee

**Trust boundary.** Sandman is built for one team on a private network with
one control plane per LAN. The daemon owns the Docker socket and places
privileged containers on workers; reaching the daemon API, the line-oriented
job protocol, or a worker execution endpoint is close to having privileged
host execution. There is no daemon-native TLS, no per-worker identity or
mTLS, and no physical tenant boundary. Ports for control plane, worker
execution, and the text protocol must be kept off the internet and untrusted
networks; host/CNI firewall rules and ingress configuration are operator
concerns outside the repository. The threat model's seven deferral conditions
are the gate for treating the LAN as the security boundary; if any fails or a
trigger fires, complete the full identity/route-authorization/transport/
tenancy work before continuing with production data. See
[`sandman-threat-model.md`](../concepts/sandman-threat-model.md),
[`authentication.md`](../operations/authentication.md),
[feature-boundaries.md](feature-boundaries.md), and
[ADR 0023](../adr/0023-private-network-trust-and-secret-isolation.md).

**Authentication and authorization.** `disabled` is the trusted-LAN default
with no authorization. `legacy-basic` gates the HTTP surface (JSON API, MCP
transport, Sandman Console) with one global Basic credential mapped to
the built-in compatibility administrator principal (`basic-operator`,
instance-admin plus owner on all workspaces); Basic configuration is
all-or-nothing and compared in constant time. `rbac` enables deny-by-default
authorization where routes are wired, over durable local operator principals
with salted PBKDF2 password hashes, service accounts, hashed `smn_...`
service tokens and ephemeral `ssn_...` bearer sessions, scoped role bindings
in `workspaces/access.json`, built-in workspace/instance roles, in-memory
local and OIDC browser sessions with bounded expiry/rotation/revocation,
per-session CSRF and strict same-origin checks for cookie sessions,
OIDC provider configuration/invitations/lifecycle, and value-free security
audit. Missing/invalid credentials return 401; a visible scope without the
required permission returns 403; resources outside the caller's visible
workspace return 404; conflicting credential schemes are rejected rather than
retried in fallback order. Partial route authorization is an explicit gap and
must not be represented as complete RBAC or tenant isolation.

The non-HTTP text protocol on the same port is outside all HTTP auth modes.
`SANDMAN_WORKER_TOKEN` is one optional shared secret gating host
registration/worker cache/object download and a worker's direct `POST /exec`;
it is compared in constant time, never logged/audited/echoed, default-off, and
additive (a bare token or `Authorization: Bearer` is accepted). Operator
bearer/session tokens are not accepted on worker join/registration routes;
the shared token is not per-worker identity or TLS and is not a federation
trust basis. Worker `/service` has no token check. HTTP auth is not a
substitute for transport security: without externally terminated TLS, an
on-path observer can read credentials and payloads, and secret env bindings
travel in `execRequest.Env` in cleartext while secret file mounts stay
control-plane-local.

**Secrets and redaction.** Secrets live in a separate global secret store,
never inside project definitions or commit data. Secret files/directories use
restrictive modes (`0600`/`0700`), the daemon does not inherit secret-bearing
environment into transforms, and transform environments use an explicit
allowlist with declared secret bindings. Passwords, bearer tokens, invite
values, session secrets, and OIDC client secrets are never persisted in
plaintext: local principals store salted hashes, tokens store hashes and
return plaintext once on creation/rotation, OIDC provider secrets are
secret-store references, and local sessions live only in memory. Disabling a
principal or revoking/rotating/expiring a credential takes effect immediately.
Backups exclude `secrets/` and job secret directories; secret values are
excluded from logs, job manifests, execution plans, promotion records,
mutation/security audit, diagnostics, and API inspection surfaces; secret
names may appear as redacted references but values do not. Public/private
boundary policy applies to active docs and archive alike: never commit
credentials, private keys, private endpoints, personal data, or business data.
See [`public-private-boundary.md`](../contributing/public-private-boundary.md).

**Managed effects versus transform execution.** Sandman isolates only the
effects it owns: managed output branches, delivery state, egress records,
statistics, cache/dedup, pipeline state and health, and the audit trail.
Container isolation and process limits apply to transforms, but a transform
runs with the privileges granted to its container and is not a security
boundary against the host, Docker socket, worker runtime, or external
services it can reach. Sandman cannot sandbox, intercept, or observe
user-transform writes to external systems; operators must review transform
safety and idempotence before relying on replay, backfill, or deadline
behavior for side-effecting transforms.

**Optional implementations.** The partial `rbac`/sessions/OIDC implementation,
durable risk gates/approvals, filesystem object mirror (derived, local CAS
remains sole authority), selected pull replication (signed manifests, pinned
keys, scoped grants, TLS leaf verification/SSRF refusal, not
production-qualified), in-memory federation prototype (fake peers only, no
network listener), and opt-in capacity history/forecast (advisory only) are
additive, default-off or opt-in features with explicit gaps; none activates
live federation, live cloud
object authority, active-active replication, multi-host qualification, or
physical tenancy. See [feature-boundaries.md](feature-boundaries.md) for the
complete implemented-versus-deferred map.

### Scope

Daemon/worker/client network trust boundary, HTTP/MCP/dashboard
authentication modes and bounded route authorization, worker token, secret
store and redaction surfaces, backup secret exclusion, audit value-free
records, workspace/environment ownership scoping, and the managed-effect
boundary for transforms.

### Failure behavior

- Unauthenticated HTTP requests in an auth-enabled daemon receive clear
  401/403/404 responses; credential comparisons are constant time; credentials
  never appear in logs or error messages.
- Conflicting credential schemes, invalid tokens/CSRF/origin, expired or
  revoked sessions, suspended/deleted principals, and invalid OIDC validation
  fail closed without fallback; legacy worker missing a required token fails
  before registration/execution.
- Backup responses/archives and inspection/audit/diagnostic surfaces fail
  closed on secret leakage by excluding/redacting values; missing secret
  references fail explicitly at resolution rather than silently substituting
  values.
- Audit append failures are logged and never fail the audited request;
  diagnostics never emit host paths, file contents, logs, or secrets.
- Container/worker privilege limits are not a security boundary against a
  malicious transform or host compromise; network controls outside this
  repository remain mandatory.

### Recovery

Rotate/revoke credentials or tokens immediately for containment; local
sessions disappear on daemon restart; restore secrets out of band after a
backup restore (they are excluded from archives); reattach static peers if
needed. Identity/approval/access records restore hashed metadata without
plaintext credentials. If a secret leaks into a file or history, treat it as
compromised, rotate/revoke first, then follow the public/private boundary
response checklist (do not repeat the value; remove from the working tree in a
reviewed change; history rewrite only with owner approval and after
coordination; record the incident privately). Host firewall/ingress/CNI rules
must be restored or verified outside the daemon.

### Verifying tests

`TestSecurityFailClosedIdentityTrustAndBoundedAudit`,
`TestHTTPContractAuthSecretLifecycleAndWarnings`,
`TestHTTPContractAuthTypesRedactionRetriesAndFailures`,
`TestBasicAuthGate`, `TestBasicAuthMiddleware`, `TestBasicAuthPropagation`,
`TestAuthPartialConfigRejected`, `TestAuthFromEnvFallback`,
`TestLegacyBasicAndDisabledCompatibility`,
`TestIdentityAuditAttributionAndRedaction`,
`TestIdentityCLICommandsAndTokenAuth`,
`TestIdentityCLIMultiuserSurfacesAndRedaction`,
`TestIdentityCLIUserPasswordSourceRedaction`,
`TestTokenLifecycleRevocationRotationAndPrincipalDisable`,
`TestUserLifecycleSuspendRestoreDeleteAndGuards`,
`TestInvitesLocalLifecycleRedemptionAndRateLimit`,
`TestOIDCFailClosedValidationMatrixAndJWKSRotation`,
`TestOIDCInviteOnlyProvisioningAndAuditRedaction`,
`TestOIDCJITDomainAndGroupReconciliation`,
`TestOIDCProviderConfigValidationAdminScopeAndState`,
`TestCookieCSRFOriginAttributesAndCookieSessionRotation`,
`TestAPIHandlerAuthCoverage`, `TestAPIHandlerAuthDisabled`,
`TestRegisterHostRequiresWorkerToken`,
`TestRegisterHostWorkerTokenCoexistsWithBasicAuth`,
`TestRegisterHostWorkerTokenDefaultOff`,
`TestWorkerExecRequiresWorkerToken`,
`TestWorkerExecWorkerTokenDefaultOff`,
`TestExecOnHostSendsWorkerToken`,
`TestExecOnWorkerSendsTokenFromEnv`,
`TestBackupExcludesSecrets`, `TestCustomCheckDoesNotReceiveParentSecretsEnvironment`,
`TestCustomCheckSecretRedaction`, `TestPlanSecretRedaction`,
`TestJSONErrorsNeverLeakSentinelSecrets`,
`TestDoctorUnavailableAndSecretRedaction`,
`TestMetricsOperationalAlertsGaugesAndNoSecretLeak`,
`TestJobManifestIncompleteAndIdentity`, `TestAlertCatalogRunbookAndHealthyEmpty`,
and `TestAlertWarningAndCriticalFixtures`; public/private enforcement by
`scripts/secret-scan.sh` and `scripts/release-hygiene.sh` in CI and release
hygiene.

### Limitations

No zero-trust, mTLS, per-worker identity, daemon-native TLS, complete route
authorization, or physical multi-tenant isolation is claimed. The bounded
`rbac`/session/OIDC slice has partial route coverage and no live external-IdP
interoperability tests; `disabled` and `legacy-basic` remain
single-principal/trusted-LAN modes. The text protocol and worker `/service`
are outside HTTP auth; worker `/exec` has only the optional shared token; no
TLS means on-path observers can read credentials/payloads; secret env values
are plaintext in worker requests. Docker socket/host root and privileged
worker pods are root-equivalent and not a security boundary; workspaces and
environments are ownership/configuration scopes, not tenants. Audit is
best-effort, value-free, and tamperable by host root, not an immutable
ledger. The bounded replication, object-store, federation, and capacity
slices carry their own explicit non-claims; no external security audit or
adversarial qualification is recorded.

## 16. Enforcement and CI

### Guarantee

The fast gate in `.github/workflows/go.yml` runs formatting/vet/lint, builds,
root/client/internal unit tests, the lifecycle/state documentation policy
(`make check-lifecycle-docs-policy`), and the `correctness` job on every push
and pull request with no retries or `continue-on-error`. The lifecycle/state
policy gate checks required documents (`lifecycle-models.md`,
`state-ownership.md`, `recovery-indexes.md`, `correctness-invariants.md`),
relative Markdown links, required policy anchors (`make test-lifecycle`,
`internal/lifecycle`, `TestStateOwnershipDocInSync`, `internal/stateinventory`,
`lifecycle-models.md`, `historical-execution-regressions.md`), the
terminology guard, and targeted state-ownership/lifecycle sync guards.

The `correctness` job runs bounded, deterministic, in-process gates with
`-count=1` (defeating the test cache) and no retries:

- store concurrency/snapshot/corruption fixtures;
- trigger, rapid pairing, publication, conflict, durability, scheduler, and
  transaction fixtures;
- `make test-historical-execution` (historical-execution reproductions,
  cross-feature matrix, and package-local watch/cache invariants);
- `make qualify-promotion-quality` (permanent promotion, quality, recovery,
  and revision-assessment fixtures plus promotion/destination-policy and
  operator/SDK surface fixtures via `make test-promotion-quality-recovery`
  and `make test-revision-assessment-surfaces`);
- `make test-deep-check` (consistency engine, API, CLI, restore-drill `--deep`);
- `make test-backup-properties` (concurrent backup/write/restore properties,
  archive/capture hygiene, persistence-fault injection, restored-daemon
  validation, and semantic verifier properties);
- `make test-lifecycle` (deterministic seeds 1..32, 64-step traces, 30s
  per-campaign ceiling, 5m timeout, golden-profile digest reproducibility);
- `make test-workflow-invariants`
  (`TestWorkflowInvariantLongChain`, `TestWorkflowInvariantBoundaryFaults`,
  `TestWorkflowInvariantRetainedRevisionsAndProvenance`);
- `make test-local-first-smoke`, `make test-json-contracts`,
  `make test-contracts`, `make test-architecture`;
- `make test-compatibility` (mixed-version wire/state/backup contract matrix)
  and `make test-compatibility-binary` (offline released-binary harness
  self-test);
- `make benchmark-qualification` (bounded transfer/indexed/operations smoke
  benchmarks and deterministic `TestTransferQualification*` fault scenarios)
  and benchmark budget config validation;
- selected conformance cases (`TestRapidPairingConformance`,
  `TestFailurePropagationReachesAllDownstreamStages`,
  `TestTransactionAtomicApply`, `TestTransactionInvalidatedByExternalUpdate`,
  `TestTxAbortLeavesNoSpecCommits`, `TestTxInspectList`).

The `browser-smoke` job runs `make test-browser-smoke` on every push and pull
request: the bounded offline dashboard browser smoke drives headless Chrome
over a temporary profile and DevTools pipe against an isolated loopback
process-backend daemon, keeps CDP Fetch interception and host-resolver rules
blocking all non-dashboard requests, and asserts the Flow/Jobs/dataset
Browse/Preview/Compare, failed-job recovery, promotion confirmation, and
keyboard/accessibility views. The job sets `SANDMAN_BROWSER_SMOKE_REQUIRE=1`
so a missing Chrome fails rather than skips; the 45s internal deadline and
`timeout(1)` wall witness are bounded alongside the 5-minute step timeout.
See [`test-environment.md`](../contributing/test-environment.md#browser-offline-dashboard-smoke).

`make qualify-consistency` groups deep-check, backup properties, compatibility
matrix, released-binary self-test, and bounded qualification benchmarks; it
runs in the CI `correctness` job, nightly `consistency-qualification` job,
`make release-qualify`, `scripts/release-check.sh` with per-gate failure
labels, and the release workflow's `consistency-qualification` job (a
dependency of release publishing). `make test-workflow-invariants` and
`make qualify-promotion-quality` are separately wired into the same CI,
nightly, release-qualify, release-check, and release-publishing gates as
described in
[`release-qualification.md`](../contributing/release-qualification.md) and
[`workflow-invariants.md`](../contributing/workflow-invariants.md).

The lifecycle state-machine models, model-level properties, and deterministic
seeded operation-sequence/failure-injection runner for publications,
deliveries, triggers, backfills, jobs, cancellation, recovery, transactions,
and watch are documented in [lifecycle-models.md](lifecycle-models.md) and
checked by `go test ./internal/lifecycle`; the `correctness` job runs the
bounded deterministic CI profile via `make test-lifecycle`. Failures report
the failing seed/iteration and a 1-minimal shrunk trace, and fixed
golden-profile digests guard reproducibility. The model still truthfully lists
one vocabulary gap: `jobs.StateSkipped` is accepted as a terminal state but
has no production writer; generated sequences do not invent it.

The nightly workflow in `.github/workflows/nightly.yml` is scheduled daily
(03:17 UTC) and can be dispatched manually. It runs, with bounded job/step
timeouts and no retries or `continue-on-error`:

```sh
go test -count=1 -timeout 30m . ./client/ ./internal/...
go test -race -count=1 -timeout 30m . ./internal/store/ ./internal/cli/
go test -count=1 -timeout 150m ./conformance/
```

The nightly `consistency-qualification` job runs the same bounded deep-check,
backup-properties, workflow-invariant, compatibility, benchmark-qualification,
benchmark-history, and related gates; its `benchmark-100k` job runs
`BenchmarkResolveView100kHistory` in `./internal/store/` (the benchmark exists
in the tree) when listed by `go test -list`, with a bounded benchtime and
timeout. The race job runs the race detector over the root daemon, client SDK,
store, CLI, and extracted packages.

Persistence write classification and the authoritative-write AST guard are
documented in
[`persistence-classification.md`](persistence-classification.md); the guard
(`TestPersistenceAuthoritativeWriteGuard`) runs in root unit tests and fails
when new authoritative persistence calls are not error-checked or wrapped by a
named best-effort helper. Persistence error propagation is pinned by
`persistence_errors_test.go` and the filesystem fault-injection suite
(`persistence_fault_suite_test.go`).

### Scope

CI and release qualification workflows, `Makefile` targets and
`scripts/run-selected-tests` zero-selection guard, documentation policy and
terminology guards, lifecycle models, persistence guard, and the fixture maps
linked from these guarantees.

### Failure behavior

Any failing selected test, make target, browser smoke assertion, lifecycle
policy guard, terminology violation, zero-selection selector, stale
qualification registry/matrix, or workflow invariant fails its step with
non-zero exit and names the failing behavior/test/invariant; no retry or
`continue-on-error` masks regressions. The browser smoke skips only locally
when Chrome/Chromium is genuinely absent and no fail policy is set; CI's
`browser-smoke` job requires the browser and never skips.
Secrets and credentials are redacted from gate output; validation scripts
never expose file contents or host-private paths.

### Recovery

Reproduce a local failure with the exact documented `go test` selector or
`make` target using `-count=1`; for lifecycle failures use the reported seed,
steps, and minimal trace; for historical/promotion/quality failures use the
named fixture test and linked fixture map. Update gate selectors/docs together
when a behavior or target name changes, preserving the policy anchors required
by `scripts/check-lifecycle-docs-policy.sh`.

### Verifying tests

The CI workflows themselves, `Makefile` targets, `scripts/run-selected-tests`
self-tests, `scripts/check-lifecycle-docs-policy.sh --static-only`,
`scripts/check-terminology.sh`, `TestStateOwnershipDocInSync`,
`TestStateOwnershipRegistryGuard`, lifecycle model alignment tests
(`TestModelDefinitionsAreConsistentAndCovered`,
`TestDefinitionsAreDeterministicAndStateless`,
`TestBoundariesReferenceExistingCode`,
`TestMachineStatesAlignWithRealConstants`), generated campaign tests
(`TestGeneratedCampaignsPreserveProperties`,
`TestRepresentativeScenariosGenerated`),
`TestPersistenceAuthoritativeWriteGuard`, and all fixture groups above.

### Limitations

Bounded deterministic gates are not a substitute for the full Docker
conformance suite, multi-host/WAN qualification, or the opt-in released-binary
matrix; those run in separate CI/nightly/opt-in jobs. Lifecycle models mirror
normative guarantees (this document remains authoritative) and track known
modeling/vocabulary gaps rather than hiding them. The benchmark history stops
at the documented captured baselines; benchmark captures are single-host
observations where stated, not clean-runner release trends.
