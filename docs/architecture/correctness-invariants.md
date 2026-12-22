# Correctness invariants

This document states the behavioral contracts the daemon, the typed client,
and the conformance suite depend on. It describes what is promised, where
each promise is enforced, and what is deliberately left unspecified. It is
not a description of internals: implementation may change as long as these
observable contracts hold.

The fast correctness gate lives in `.github/workflows/go.yml`; the nightly
stress run lives in `.github/workflows/nightly.yml`. The test names cited
below are the executable form of these paragraphs.

## 1. Branch expected-head conflict contract

Every commit belongs to exactly one `repo@branch` and records, at start, the
branch head it was opened on (the empty id when the branch had no head).
Finishing is a compare-and-swap against that recorded parent:

- The finish succeeds only if the branch head still equals the commit's
  recorded parent. Finalization then stamps provenance, saves the finished
  record, and advances the ref.
- If the head moved, the finish is refused. The commit stays open, nothing
  is finished, the ref is unchanged, and no downstream delivery is owed.
  The refusal is `store.ErrStaleHead` / `*store.StaleHeadError` in-process,
  an HTTP `409` with code `stale_head` and `repo`, `branch`, `expected`,
  and `actual` fields on the wire, and `*client.ConflictError` in the
  client. The CLI prints the expected and actual heads and the one recovery
  step: retarget the open commit to the current head and finish again.
- The guarantee is no silent lost update: it is never possible for two
  finishes on one branch to both report success while the resulting head
  view omits one of them. The second either refuses or produces an explicit
  merge that contains both.
- Pipeline output commits are the managed exception. A job opens its output
  commit at execution start; when it finishes, `finishLinear` re-parents the
  open commit onto the current head under the per-output-repo lock and
  retries a stale-head refusal a bounded number of times. Concurrent jobs
  of the same pipeline therefore all finish successfully and the branch
  stays one linear chain. A writer outside the pipeline that advances the
  head between the re-parent and the finish can still provoke a stale-head
  refusal within that bound; it is never silently merged.
- Retargeting a branch (`CreateBranch` / `RetargetBranch`) accepts only an
  existing **finished** commit in the same repository (A4). An unfinished
  target is refused as `store.ErrCommitNotFinished` /
  `*store.UnfinishedCommitError` (HTTP `409`), leaves the branch head and
  commit record unchanged, and creates no delivery or job. A branch retarget
  is journaled durably and serialized by the branch-mutation lock; the store
  write lock serializes the head move against commit finalization, so no
  observer sees an unfinished commit as a visible branch head. Restart
  recovery completes a journaled retarget idempotently and drops a journal
  whose target is no longer valid.
- Retargeting a watched branch onto an existing finished commit
  (`CreateBranch`) processes that commit exactly once for that watched
  branch. The watched branch identity rides with the trigger and is never
  replaced by the commit record's origin branch
  (`docs/adr/0001-input-binding-late-binding-replay.md`). A retarget to the
  same head is idempotent; a commit finished on a non-watched branch creates
  no job and flushes immediately.

Enforced by: `TestConcurrentCommitsDoNotSilentlyLoseChanges`,
`TestPipelineOutputConcurrentFinishesStayLinear`,
`TestGeneralWriterStillConflicts`, `TestConflictFinishAPIUses409`,
`TestConflictClientTypedError`, `TestMCPCommitFinishConflict`, and
`TestConflictCommitFinishActionable`; branch-target and retarget contracts by
`TestBranchRetargetRejectsUnfinishedCommit`,
`TestOpenCommitMutationLeavesVisibleHeadUnchanged`,
`TestBranchRetargetRaceWithFinalizationLinearizable`,
`TestBranchRetargetJournalRecoveryIdempotent`,
`TestBranchRetargetRecoveryRefusesInvalidTarget`, and
`TestBranchRetargetFinishedTriggersAndIsIdempotent`
(`branch_integrity_test.go`).

Not promised: no automatic merge, rebase, or blind retry for ordinary
writers (the pipeline linearization above is bounded and is not a general
merge service); no cross-repo or cross-branch atomic finish; a conflict is
reported, not resolved, and no retry is attempted on the caller's behalf.

## 2. Exact input-set semantics

A pipeline's input spec names one or more sides. At durable job-request
creation — before the job is queued for dispatch — the daemon resolves every
repo-scoped input leaf (including nested cross/join/group/union leaves) to
its watched repo/branch and exactly one immutable commit ID, or explicitly
empty when that side has no finished head. The versioned per-leaf bindings
(`InputBindings`, `inputBindingsVersion` 1) are the authority; the
deduplicated `InputCommits` list is compatibility and provenance summary.
The job's input set is the view of those exact bound commits; later branch
movement never changes a job's inputs, and dispatch, restart, or retry never
re-reads a branch head. A side with no head yet is recorded empty and
contributes no datums; that empty binding is final for the job and is not
an implicit late-binding pending state. A missing, duplicate, mismatched,
or unloadable binding fails the execution request explicitly instead of
falling back. A commit's origin branch is not used to reconstruct the
watched side, so a branch retarget (staging to production) still binds the
exact commit under the watched branch. Input binding, late-binding, retarget,
and legacy compatibility rules are fixed by
`docs/adr/0001-input-binding-late-binding-replay.md` (A5/A7).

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

Datum identity and skipping are part of the processing contract, not a
smaller input set. A datum whose final content is unchanged from a previous
successful run is skipped and its prior output carried forward; a file
deleted and re-added with byte-identical content is therefore skipped, not
reprocessed. `reprocess: true` disables skipping and re-executes every
datum. Skipping never mutates the shared record of the last successful
outcome, and a job with all datums skipped still produces its one output
commit.

The commit-producing input forms follow the same rule: the job's input set
is the resolved head(s) frozen at request creation, whatever produced them.
A cron tick commits one tick-named file (overwrite mode tombstones the
previous tick); a size trigger commits the exact accumulated source revision
to its deterministic accumulation branch once per completed threshold unit; a
git push commits the pushed revision's tree to the mirror, and a git delta
applies the edit onto the existing tree (a declared base that does not
match the mapped head produces no commit and fails the bound pipelines,
with a later matching delta recovering).

Scheduling sees an input event per finished watched head. A pipeline's jobs
run one at a time in spawn order; rapid revisions each get a job (the newest
work converges on the head), and a stopped pipeline replays the backlog on
start. Trigger decisions use the active-job index's exact set of in-flight
and terminal jobs, never a scan of historical jobs.

Enforced by (A5/A7): `TestRapidCommitsPairWithTheTriggeringRevision`,
`TestRapidTwoSideTriggersSpawnOneJobPerWave`,
`TestTriggerDecisionUsesActiveIndexNotHistory`,
`TestTriggerFireOnce*`, `TestJobRequestSurvivesReloadAndRedispatch`,
`TestCrossInputProcessesEveryCombination`,
`TestJobSamePathDatumConcat`, `TestUnion*`, `TestJoin*`, `TestGroup*`,
`TestRapidPairingConformance`, and the datum-file-semantics conformance
tests. Binding freeze, retarget identity, restart, and legacy compatibility
are also enforced by `TestInputBindingRetargetPreservesWatchedBranchAndCommit`,
`TestQueuedJobDoesNotReadLaterHead`,
`TestInitiallyEmptySideStaysEmptyAndPairingStillRuns`,
`TestCrossDuplicatePairingSuppressedWithBindings`,
`TestQueuedJobWithMissingBoundCommitFailsExplicitly`,
`TestNestedUnionBindsAllLeavesAndFreezesHeads`,
`TestLegacyRequestCompatibilityAndUnsatisfiedBindings`, and
`TestRestartAndReplayPreserveBindings` (`input_binding_test.go`);
`TestBindInputsFreezesWatchedIdentityNotBranchHead`,
`TestResolveBindingsCopiesAndStaysImmutable`,
`TestHeadsLoadsOnlyBoundCommitsAndKeepsEmptySide`,
`TestMissingAndInvalidInputsFailExplicitly`,
`TestLegacyBindingsCompatibility`,
`TestMaterializeResolvesFrozenViewsWithoutHeadExpansion`,
`TestMaterializeEmptyBindingDoesNotResolveView`, and
`TestMaterializeWrapsBindingErrorsAsExecutionRequest`
(`internal/execution/request_test.go`); and
`TestADRInputBindingFreezesRequestAndRetargetIdentity`
(`adr_input_binding_test.go`). Replay identity and manifest preservation are
covered by `TestReplayFullUsesRecordedVersionDigestAndLinkedBranch`,
`TestReplayRefusesCurrentHeadFallbackWhenVersionMissing`,
`TestReplayFailedOnlySkipsSuccessesReportsCountsAndLinksAttempts`,
`TestReplayRetryAndRestartLineage` (`replay_test.go`), and
`TestJobManifestLifecycleAndImmutability`
(`manifest_artifacts_test.go`).

Not promised: datum or file enumeration order, the order in which datums
are executed, or the order in which same-path outputs from different datums
concatenate; the input set of a job never includes commits that appear
after request creation; a job does not re-resolve a newer head at dispatch,
on retry, or on recovery; no implicit late binding fills an empty or missing
binding; and unchanged-input dedup means a nondeterministic transform is not
re-run for unchanged input unless `reprocess` is set.

## 3. Failure propagation

A job's terminal state is durable before its output revision is finished.
Failure semantics are deliberately graph-wide:

- An upload failure is all-or-nothing: the output commit is finished empty
  and the job fails. A datum-level failure is not: the successful datums'
  outputs are still uploaded to the failed job's output commit, while the
  failed datum contributes nothing and the job remains failed. The job's
  reason names the failing datum or provisioning error.
- With a failed upstream stage, every downstream stage's job is recorded
  failed without executing, with the propagated reason. That stage still
  finishes its own empty revision, which triggers the next stage; the failure
  therefore reaches every stage of the DAG, one job per stage per wave, and
  no stage is silently skipped.
- Flushing the failing commit returns every stage's terminal job state
  instead of erroring, so a caller can walk the chain to its end.
- Failure propagation resolves the producing job from the job's persisted
  execution request, never by re-resolving a newer branch head. A failure of
  an older revision cannot attach to a request that consumes a newer one.
- A provisioning failure (for example an unavailable image) converges on the
  pipeline's `crashed` state with a recorded reason instead of hanging, and
  recovers by updating the pipeline. A running pipeline whose output repo is
  deleted fails the job with a reason; the scheduler survives, and recovery
  requires recreating the repo and updating the pipeline. A context
  preflight refusal records a job failure with the reason, writes no output
  commit, and leaves the pipeline running for a later input or corrected
  pack.
- Configured recovery is honored before a job is considered failed: datum
  retries (`datumTries`) and the error command (`errCmd`/`errStdin`) can
  recover a datum; only an unrecovered failure fails the job.

Enforced by: `TestFailurePropagationReachesAllDownstreamStages`,
`TestFailedJobFailsDownstream`, `TestPropagationUsesPersistedRequest`,
`TestPipelineFailureMentionsDatum`, `TestFailedJobPreservesSuccessfulOutputs`,
`TestUnprovisionableEnvironmentCrashes`, and the context-requirement
conformance tests.

Not promised: no automatic DAG-level retry, dead-letter queue, or resume of
a failed job; a failed output is not the previous successful output; a
provisioning-crashed pipeline does not self-heal without an update; and
downstream stages are never skipped to mask an upstream failure.

## 4. Publication and delivery order

Every producer of a revision uses one publication primitive: the HTTP and
MCP commit-finish paths, pipeline output, spout cycles, size-trigger
snapshots, git ingestion, cron revisions, and statistics commits. The
durable order is fixed:

1. Fill the open commit (producer writes, tombstones, uploads). A write or
   prepare failure abandons the revision: the commit stays open and no
   delivery intent exists.
2. Persist a delivery intent keyed by `(repo, branch, commit id)` in the
   `pending` state.
3. Finish the commit: provenance is stamped and the commit record is saved,
   then the branch ref advances. Linear output publications may re-parent
   under the output-repo lock as described above.
4. Consume the delivery: for each due subscriber, persist its downstream job
   before marking that subscriber `delivered` in the delivery's per-subscriber
   ledger (A1/A1.1). A subscriber whose job persistence fails is recorded
   `failed` with attempts, last error, and next-attempt metadata while the
   other subscribers proceed; the delivery stays unresolved/delivering until
   every subscriber is `delivered` or explicitly `skipped`, then becomes
   `delivered`.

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
  acknowledgement tombstone under A10). A repeated finish or
  re-publication of that revision is refused or treated as already
  delivered; it cannot replay the downstream wave.

A suppressed delivery is a real, finished revision whose downstream wave is
not automatic (for example a manual or killed output, or statistics written
before the job's final state is known). It gets the same durable record but
is not fired by reconciliation; an explicit notify promotes and consumes
it, preserving the producer's trigger timing.

Publication locking is scoped (A9): an already-open commit takes its
per-commit lock first, then the per-output-repo lock only when `LockRepo` is
set, then the per-`(repo, branch)` publication lock for every publication,
with the store write mutex acquired inside store calls. The repo and branch
locks cover the write, prepare, intent, and finalization steps and are
released before post-publication hooks and delivery consumption;
post-publication work never runs with them held, so synchronous trigger
re-entry cannot deadlock. Independent repos, branches, and commits publish
concurrently; publications of one branch serialize; concurrent publications
of one open commit have one winner. No external database is involved. The
full A9 lock contract is in section 9.

Delivery records (including each subscriber ledger entry), job records,
input bindings, manifests, and replay lineage are authoritative identity.
Recovery indexes/checkpoints and compacted terminal delivery history added
under A10 (`sandman-q9y.1.13`) are rebuildable derived state or minimal
acknowledgement tombstones: they must not alter those records, lose pending
work, or become the source for retarget/replay identity. See
`docs/adr/0001-input-binding-late-binding-replay.md` and
`docs/operations/recovery-indexes.md`.

Enforced by: A1/A1.1 by
`TestPublicationUnavailableJobDirLeavesDeliveryUnresolved`,
`TestPublicationRestoreReconcileCreatesEachJobExactlyOnce`,
`TestSubscriberLedgerPartialFailureRetryAndRestart`
(`publication_job_persistence_test.go`), `TestSubscriberLedgerOutcomes`
(`internal/publication/publication_test.go`), and
`TestInterruptedDeliverySkipsAlreadySpawnedPipelines`; crash/publication
ordering by `TestPublicationCrashAfterHeadDeliversOnce`,
`TestPublicationCrashBeforeHeadLeavesNothing`,
`TestPublicationCrashHarnessStopsAtEveryBoundary`,
`TestFinishPublishedCommitIsIdempotent`,
`TestCommitRevisionProducerJournalsDelivery`,
`TestTerminalPublication`, and
`TestStatsProducerUsesSuppressedDelivery`; A9 lock scoping by
`TestPublicationIndependentReposDoNotBlock`,
`TestPublicationDifferentBranchesConcurrent`,
`TestPublicationSameCommitRacesSafely`,
`TestFinishPublishedCommitConcurrentRacesSafely`,
`TestPublicationSameBranchSerialized`,
`TestPublicationBranchRetargetInteraction`, and
`TestPublicationAfterPublishReentersSameBranch`
(`publication_lock_test.go`); and A10 recovery indexes/compaction by
`TestUnresolvedIndexTracksActiveAndRebuilds`,
`TestUnresolvedDropsPhantomIndexEntryAfterCrash`, and
`TestCompactTerminalRetentionBoundaryAndCrashSafe`
(`internal/publication/index_test.go`), plus
`TestPublicationIndexRebuildNoPendingLoss`,
`TestPublicationCompactionPreservesUnresolvedAndIdempotency`,
`TestPublicationJournalClearedForTerminalDelivery`, and
`TestOrphanCheckpointRebuildAndIndexedCandidates`
(`recovery_index_test.go`).

Not promised: exactly-once semantics for external side effects inside a
transform or job (delivery of a wave is exactly once; the work's external
effects are not transactional); a global total order across independent
repos or pipelines (order is: durable head, then downstream wave; unrelated
deliveries are independent); atomic publication across multiple repos; or a
notification before its head is durable.

## 5. Provenance at finalization

Provenance is part of commit finalization, not a follow-up write:

- The derivation is supplied to the same store call that marks the commit
  finished. The finished record, including provenance, is saved before the
  branch ref advances and before the `onFinish` state broadcast runs. There
  is no window in which a finished head is readable without its
  derivation, and no separate post-finish provenance write that a crash can
  lose.
- A job's recorded input commits are expanded transitively into the output
  commit's provenance, so a downstream commit's derivation includes its
  upstream commits and the upstream specification commits. Spout output
  commits record their pipeline's spec commit, making spec-commit
  subvenance observable (the spout output plus downstream output).
- Provenance is the DAG edge used for forward propagation, subvenance
  queries, and commit deletion. Deleting a commit removes everything whose
  provenance includes it across the downstream DAG.

Enforced by: `TestProvenanceFinalizedWithCommit`,
`TestTerminalPublicationProvenanceFinalized`,
`TestProvenanceVisibleWhenCommitFinishes`,
`TestPublicationCrashHarnessStopsAtEveryBoundary`, and the provenance
conformance tests.

Not promised: provenance order, deduplication, or a stable slice identity
(treat it as a set of commit ids); provenance does not record branch names,
descriptions, or timestamps; there is no API to mutate or repair a finished
commit's provenance; manual pipeline runs process their stated revisions but
their output never propagates downstream.

## 6. Transaction parity and rollback

Transactions stage pipeline creates and updates and apply them atomically.

- Staging uses the same validation and planning path as direct creation and
  update, so a definition a transaction accepts is one direct creation
  accepts (and vice versa), and the reverse holds for rejection. The one
  deferred check is input-repository existence, because a pipeline staged
  later in the same transaction may create that repository; finish resolves
  it against the transaction's final shape.
- Finish validates and conflict-checks every operation up front. A staged
  update records the pipeline's version at staging; if the pipeline was
  modified outside the transaction before finish, the version differs and
  finish fails with "outside of transaction" and applies nothing. Duplicate
  names, unknown operations, missing pipelines, and dependency cycles are
  likewise refused before any side effect.
- Apply is journaled: a durable journal entry exists before each
  operation's side effects and is updated as they land. A failed or crashed
  apply is never observable as a completed transaction: rollback restores
  the pre-apply state before background work restarts. Event triggers are
  held during apply; after finish, head jobs are scheduled topologically so
  each applied pipeline produces exactly one new job and one new output
  commit, with in-transaction upstreams settling first.
- A failure or crash during apply rolls back in reverse apply order before
  anything else restarts. Rollback removes exactly the side repos,
  pipelines, spec commits, and cron tickers the attempt introduced,
  restores prior pipeline records and dedup state, and leaves existing
  versions and spec commits untouched. It is idempotent: an interrupted
  rollback is retried from the same journal, which is removed only after
  the whole rollback completes.
- A retried finish first rolls back any journal it finds, then applies the
  staged operations afresh from the pre-apply state. Aborting an open
  transaction rolls back any journal and removes the transaction directory.

Enforced by (A2/A2.1): `TestTransactionValidationParity`,
`TestTransactionAcceptedSpecsParity`, `TestTransactionUpdateParity`,
`TestTransactionRollbackLeavesNoSideEffects`,
`TestTransactionRollbackKeepsExistingSpecCommit`,
`TestTransactionRetryRecoversCrashedApply`,
`TestTransactionStagedPortConflict`,
`TestTransactionCrashApplyRecoversExactlyOnce`, and the transaction
conformance tests (`TestTransactionAtomicApply`,
`TestTransactionInvalidatedByExternalUpdate`,
`TestTxAbortLeavesNoSpecCommits`, `TestTxInspectList`). Concurrent staging
serialization and finish/abort linearizability are pinned by
`TestTransactionConcurrentStagingUniqueOps`,
`TestTransactionConcurrentStagingAuditShape`,
`TestTransactionFinishRacingStagingLinearizable`, and
`TestTransactionAbortRacingStagingLinearizable`
(`transaction_concurrency_test.go`).

Not promised: transactions are metadata transactions, not a distributed
transaction manager; they do not roll back arbitrary external effects of a
transform; there is no cross-daemon coordination; concurrent readers may
observe intermediate applied operations while an apply is in progress;
transactions do not provide general MVCC isolation outside the pipeline
metadata they stage.

## 7. Recovery expectations

The filesystem state directory is the source of truth; there is no external
database. Commit records and delivery/trigger/transaction journals are
written through temporary files and renamed into place so readers never see
a partially written record, and branch refs are replaced atomically.

A fresh daemon over an existing state directory performs recovery in this
order:

1. Mark jobs that were running or queued when the previous process died as
   failed with reason `daemon restarted mid-job`, retaining their observed
   execution evidence, frozen input bindings, and replay lineage. They are
   never reported successful. Recovery never re-resolves their inputs or
   recomputes an existing manifest
   (`docs/adr/0001-input-binding-late-binding-replay.md`).
2. Roll back any half-applied transaction journal, before background work
   restarts.
3. Respawn spout and service pipelines from their preserved marker/input
   state.
4. Restart persisted cron tickers.
5. Reconcile pending size-trigger deliveries: a firing whose threshold unit
   was already debited is never debited twice; an unresolved firing either
   resumes its snapshot delivery or returns the unit to the ledger, and a
   failed write does not debit.
6. Reconcile commit deliveries: every finished revision that is still on its
   branch is delivered exactly once; records for revisions that never
   reached the branch or are no longer on it are discarded. Suppressed
   records are not fired.
7. Start terminal-job retention and delivery-history compaction; scratch
   space and derived indexes are not authoritative.

An open commit left by a crash is not a finished revision: it is not on a
branch, owes no delivery, and must not be treated as published. A finished
record that was saved but never reached its branch (a crash between the
commit-record save and the ref advance) is likewise unreachable from branch
history; reconciliation drops its delivery because the commit is not on the
branch.

### Managed output commit disposition and retention

A job-managed output commit (`managedJobId`, `managedPipeline`) is never
left open when its job settles on a terminal non-publication path:

- Quality rejection (success or partial failure), malformed/unavailable
  quality evidence, and other terminal non-publication paths transition the
  managed open commit to `lifecycle: abandoned`. The record is
  `finished: true`, writes/finish/rebase are refused, no branch head
  advances, and the commit is not an orphan-failure candidate.
- A quality-gated partial failure whose quality contract passes defaults to
  `partialOutput: retain`: staged output is uploaded into the managed commit
  and the record transitions to `lifecycle: retained` (`finished: true`)
  without moving any branch head. Explicit `publish` opts into normal-branch
  publication; explicit `quarantine` copies to quarantine and abandons the
  original managed commit.
- `discarded` is the non-destructive cleanup acknowledgement for an
  `abandoned` managed commit. Cleanup never deletes commit records, ops, or
  blobs: the lifecycle field changes while evidence stays readable. Ordinary
  user/API commits are never managed and are never abandoned or discarded.
- Retention safety treats abandoned/retained/discarded commit records as
  durable evidence roots (their blobs are not reclaimed), and orphan
  classification skips them because they are intentional terminal
  dispositions, not failed publication attempts.
- Crash recovery is idempotent: `markStaleJobsFailed` reconciles terminal
  jobs whose durable `outcome.publication` is `suppressed`, `quarantined`,
  or `retained` and whose managed commit is still open, abandoning or
  uploading+retaining it before serving new work. A duplicate recovery pass
  is a no-op.
- Diagnostics expose the lifecycle on commit inspection (`lifecycle`,
  `lifecycleReason`, `managedJobId`) and the publication dimension/lifecycle
  on job inspection (`outcome.publication`, `outcome.outputCommitLifecycle`);
  `Store.ManagedCommitSummary` / `ManagedCommitSummaryForRepo` provide
  read-only open/abandoned/retained/discarded counts and reason counts for
  check, doctor, GC, and destination-scoped promotion diagnostics.

  Tests: `TestManagedOutputCommitLifecycleRejectedQualityJobAbandonsManagedOutputCommit`,
  `TestManagedOutputCommitLifecycleStartupRecoveryAbandonsTerminalRejectedOpenCommit`,
  `TestManagedOutputCommitLifecycleManagedCommitRetainedPartialRecoveryUploadsStagedOutput`, and
  `TestManagedOutputCommitLifecycleManagedCommitDiscardCleanupIsNonDestructive`.

Backup and restore completeness (A3/A3.1) is part of the recovery contract:

- A backup is a tar.gz stream ending in a versioned manifest (`format:
  sandman-backup`, version 1) that records the captured state roots, excluded
  roots, and every included regular file's archive path, byte size, and
  SHA-256. The store's `repos` and `tags` trees are captured while the store
  write lock is held, so a captured ref and its commit and blobs are present
  in the same archive. Daemon-owned roots are explicit (`jobs`, `pipelines`,
  `dedup`, `logs`, `spout`, `triggers`, `transactions`, `deliveries`,
  `journal`, `audit`, `recovery`, `health`, `artifacts`, `backfills`,
  `metadata`); the canonical ownership and lifecycle table is
  [state-ownership.md](../operations/state-ownership.md). Temporary `.tmp` files are
  omitted, and each regular file is hashed from the exact bytes written into
  the archive.
- Secret material is excluded by design: the `secrets` root and each job's
  `jobs/<id>/secrets` subtree are not archived; all other job files remain.
  Delivery `deliveries/.index` and `deliveries/.compacted` state is captured
  recursively.
- `sandman backup verify <archive>` (and `internal/backup.Verify`) reads the
  archive only and never modifies live state. It fails nonzero on a missing
  or duplicate manifest, unsupported format/version, an incomplete manifest
  state inventory, missing, duplicate, corrupt, or unexpected entries, and
  truncated tar or gzip streams.
- Restoring a verified archive is manual: stop the daemon, extract into the
  state directory, start the daemon, then check health and doctor. A restored
  state converges to the same recovered state as restarting from the original
  directory across publication crash boundaries (including an intent saved
  before the head moved) and transaction apply crash boundaries.

Enforced by: `TestPublicationCrashHarnessStopsAtEveryBoundary`,
`TestTransactionCrashApplyRecoversExactlyOnce`, `TestTriggerDurability*`
(including `TestTriggerDurabilityWriteFailureDoesNotDebit` and
`TestTriggerDurabilityFailedDeliveryRetainsPending`),
`TestPublicationCrash*`, `TestInterruptedDeliverySkipsAlreadySpawnedPipelines`,
`TestMidFlightJobRecordedFailedOnRestart`, `TestRecoveryJournalOrphanFinishedCommitSurfaced`,
`TestRecoveryJournalPublicationResume`, and
`TestRecoveryJournalCrashBeforeIntent`. Backup/restore recovery is
enforced by `TestBackupTarRoundTrip` (`internal/store/backup_test.go`),
`TestBackupExcludesSecrets`, `TestBackupManifestIncludesRecoveryState`,
 `TestBackupVerifyDetectsCorruptAndMissingEntries`, and
 `TestBackupRestoreRecoversInterruptedPublication` (`backup_test.go`),
 `TestBackupRestoreBackfillRecords`, and
 `TestBackupRestoreBackfillResumeNoDuplicateWork` (`backup_test.go`),
`TestBackupVerifyCommand` (`internal/cli/backup_test.go`),
`TestBackupRestorePublicationCrashBoundariesConverge`,
`TestBackupRestoreDurablePublicationIntentConverges`, and
`TestBackupRestoreTransactionCrashBoundariesConverge`
(`restore_boundary_test.go`), `TestBackupRestoreRoundTrip`
(`conformance/backup_test.go`), `TestJobArtifactsBackupInventory`
(`manifest_artifacts_test.go`), `TestPersistenceFaultBackupInterruptedAndShortWrites`,
and `TestPersistenceFaultBackupMetadataReadFailure`
(`persistence_fault_suite_test.go`).

Not promised: no automatic re-execution of jobs that were in flight at a
crash (they are recorded failed; a later input or explicit run is needed);
container work, logs, or scratch directories are not resumed or preserved
beyond the retention policy; external effects are not rolled back; there is
no repair for corrupted on-disk state or for an operator-deleted output
repository beyond the documented recreate-and-update path.

## 8. Intentionally not promised

Deployment identity, approval, storage, replication, federation, and capacity
boundaries are consolidated in [feature-boundaries.md](feature-boundaries.md). Bounded
implemented slices there (opt-in `rbac`/sessions/OIDC with partial route
authorization, risk gates/durable approvals, filesystem object mirror,
selected pull replication, in-memory federation prototype, and opt-in
capacity history/forecast with placement v2/v3) remain bounded slices; no
full qualification, multi-host, or full-tenancy claim is made and they do not
lift the exclusions below.

The following are explicitly outside the contract, so tests must not pin
them and callers must not rely on them:

- Automatic merge, rebase, or unbounded retry of a branch conflict.
- Exactly-once external effects of transform execution; only delivery of a
  wave is exactly once.
- Global ordering or atomicity across independent repositories, branches,
  or pipelines.
- A total or stable order for datums, glob matches, provenance entries, or
  same-path output concatenation.
- Re-processing unchanged input under a nondeterministic transform without
  `reprocess`.
- Implicit late binding of queued jobs to branch heads that appear after
  request creation, or fallback reconstruction from current heads when a
  recorded input binding is missing or unloadable.
- Automatic recovery of pipelines that crashed, jobs that were in flight,
  or state corrupted or deleted by an operator.
- MVCC isolation or distributed transactions beyond staged pipeline
  metadata.
- Durability against storage-media corruption; atomic rename protects
  against torn writes, not a failing disk rewriting committed bytes.

## 9. Second-audit guarantees (A1-A10)

This section maps each second-audit guarantee to its observable contract,
executable evidence, and explicit limits. These are normative alongside
sections 1 to 8; package extraction must preserve them.

### A1/A1.1 Durable acknowledgement and per-subscriber delivery ledger

Observable behavior:

- A delivery record keyed by `(repo, branch, commit id)` carries a durable
  per-subscriber ledger (`pending`, `delivered`, `failed`, `skipped`) with
  attempts, job id, last error, reason, updated timestamp, and next-attempt
  metadata. The daemon persists a subscriber's downstream job record before
  marking that subscriber `delivered`.
- A failed job persistence records the subscriber `failed` with the error
  and retry time and keeps the delivery pending/delivering; other subscribers
  may still complete. The publication operation journal stays open until the
  delivery is terminal. Reconciliation retries only unresolved/failed
  subscribers and skips delivered/skipped ones, so repeated reconciliation or
  restart produces one job per subscriber.
- Durable job records carrying the delivery key are authoritative evidence
  when a crash lands between saving a job and updating the ledger; recovery
  merges those records into the ledger without spawning a duplicate.
- A delivery becomes `delivered` only after every recorded subscriber is
  resolved. Repeated finish/publication of an already delivered revision is
  refused or reported as already delivered and cannot replay the wave.

Enforced by: `TestPublicationUnavailableJobDirLeavesDeliveryUnresolved`,
`TestPublicationRestoreReconcileCreatesEachJobExactlyOnce`,
`TestSubscriberLedgerPartialFailureRetryAndRestart`
(`publication_job_persistence_test.go`), `TestSubscriberLedgerOutcomes`,
`TestStoreLoadsLegacyRecordAndPersistsSubscribers`
(`internal/publication/publication_test.go`), and
`TestInterruptedDeliverySkipsAlreadySpawnedPipelines`.

Limits: delivery exactly-once covers the daemon's downstream job/trigger
acknowledgement, not external side effects inside a job. Failed-subscriber
retries are driven by reconciliation, restart, or a later consumption, not by
a separate durable retry timer; `nextAttemptAt` is recorded retry metadata.
Stopped/removed pipelines and duplicate pairings converge to an explicit
`skipped` outcome, not a job. There is no cross-repo or cross-daemon atomic
delivery transaction.

### A2/A2.1 Serialized transaction staging and atomic operation sequence

Observable behavior:

- Transaction staging runs validation, planning, operation loading, sequence
  allocation, and the atomic temp+sync+rename write under that transaction's
  lifecycle lock. Concurrent staging requests allocate unique, monotonic
  operation sequence numbers and every accepted operation is durable.
- Finish and abort take the same per-transaction lifecycle lock as staging.
  An accepted staging racing a finish is either applied by the successful
  finish or refused because the transaction no longer exists; a rejected
  staging is never applied. Abort removes the transaction directory only
  after any in-flight accepted staging completes.
- Finish validates and conflict-checks every operation up front, then applies
  under a durable journal. A failed or crashed apply rolls back in reverse
  order and is retried from the same journal; exactly one new job/commit per
  applied pipeline is scheduled after finish.
- The transaction manager (extracted as `internal/transactions`) preserves the
  same validation and planning path as direct create/update.

Enforced by: `TestTransactionConcurrentStagingUniqueOps`,
`TestTransactionConcurrentStagingAuditShape`,
`TestTransactionFinishRacingStagingLinearizable`, and
`TestTransactionAbortRacingStagingLinearizable`
(`transaction_concurrency_test.go`); plus
`TestTransactionValidationParity`, `TestTransactionAcceptedSpecsParity`,
`TestTransactionUpdateParity`, `TestTransactionRollbackLeavesNoSideEffects`,
`TestTransactionRollbackKeepsExistingSpecCommit`,
`TestTransactionRetryRecoversCrashedApply`, and
`TestTransactionStagedPortConflict` (`transaction_parity_test.go`),
`TestTransactionCrashApplyRecoversExactlyOnce` (`crash_recovery_harness_test.go`),
and `TestBackupRestoreTransactionCrashBoundariesConverge`
(`restore_boundary_test.go`).

Limits: transactions are daemon-local metadata transactions, not a distributed
transaction manager or general MVCC store. Concurrent readers can observe
intermediate applied operations during an apply. External effects of transforms
are not rolled back, and concurrent modification outside the transaction is
refused rather than merged.

### A3/A3.1 Backup archive, manifest, verification, and restore completeness

Observable behavior:

- Backups include the complete authoritative control-plane inventory
   (`repos`, `tags`, `jobs`, `pipelines`, `dedup`, `logs`, `spout`, `triggers`,
   `transactions`, `deliveries`, `journal`, `audit`, `recovery`, `health`,
   `artifacts`, `backfills`, `metadata`) and end with a versioned manifest
   listing every regular file's path, size, and SHA-256, plus captured state
   and excluded roots; see [state-ownership.md](../operations/state-ownership.md).
- The store refs/commits/blobs and tags are captured under the store write
  lock; daemon-owned directories are written atomically per file with `.tmp`
  scratch excluded. Secrets (`secrets/`, `jobs/<id>/secrets/`) are never
  archived.
- `backup verify` validates the manifest against the stream without touching
  state and rejects missing, duplicate, corrupt, unexpected, or truncated
  content, missing manifest, incomplete state inventory, and unsupported
  format/version.
- Restoring a verified archive into a stopped daemon's state directory and
  restarting recovers to the same state as restarting the original directory
  across publication and transaction crash boundaries, including durable
  publication intents that never advanced a head.

Enforced by: `TestBackupTarRoundTrip` (`internal/store/backup_test.go`),
`TestBackupExcludesSecrets`, `TestBackupManifestIncludesRecoveryState`,
 `TestBackupVerifyDetectsCorruptAndMissingEntries`,
 `TestBackupRestoreRecoversInterruptedPublication` (`backup_test.go`),
 `TestBackupRestoreBackfillRecords`, and
 `TestBackupRestoreBackfillResumeNoDuplicateWork` (`backup_test.go`),
`TestBackupVerifyCommand` (`internal/cli/backup_test.go`),
`TestBackupRestorePublicationCrashBoundariesConverge`,
`TestBackupRestoreDurablePublicationIntentConverges`,
`TestBackupRestoreTransactionCrashBoundariesConverge`
(`restore_boundary_test.go`), `TestBackupRestoreRoundTrip`
(`conformance/backup_test.go`), `TestJobArtifactsBackupInventory`
(`manifest_artifacts_test.go`),
`TestPersistenceFaultBackupInterruptedAndShortWrites`, and
`TestPersistenceFaultBackupMetadataReadFailure`
(`persistence_fault_suite_test.go`).

Limits: restore is an offline operator procedure, not a live hot restore or
transactional archive apply. The archive is a point-in-time snapshot of
atomic files: the store ref/commit/tag set is captured atomically under its
write lock, while independent daemon-owned directories are not a single
cross-directory snapshot. `.tmp` scratch and secrets are omitted, and external
container/worker state is not included. Verification checks archive integrity
and manifest consistency, not semantic correctness of the restored state.

### A4 Finished-only branch targets and retarget identity

Observable behavior:

- `CreateBranch` / `RetargetBranch` rejects an unfinished, missing, or
  wrong-repo target as a typed conflict (`store.ErrCommitNotFinished` /
  `*store.UnfinishedCommitError`, HTTP `409`) without moving the branch head,
  writing a delivery, or spawning a job. The store write lock serializes the
  head move against commit finalization, so an unfinished commit is never a
  visible branch head.
- Retargets are journaled and serialized by the branch-mutation lock. Crash
  recovery completes a valid journaled retarget idempotently and drops an
  invalid journal; retargeting to the same finished head is idempotent.
- Watched-branch retargeting processes the commit once and carries the watched
  branch identity, not the commit's origin branch. A commit not on a watched
  branch creates no job.

Enforced by: `TestBranchRetargetRejectsUnfinishedCommit`,
`TestOpenCommitMutationLeavesVisibleHeadUnchanged`,
`TestBranchRetargetRaceWithFinalizationLinearizable`,
`TestBranchRetargetJournalRecoveryIdempotent`,
`TestBranchRetargetRecoveryRefusesInvalidTarget`, and
`TestBranchRetargetFinishedTriggersAndIsIdempotent`
(`branch_integrity_test.go`).

Limits: finished commit records and their origin branch are immutable; only
branch refs move. The branch-mutation lock is daemon-local. Retarget recovery
does not invent a target if its journaled commit no longer exists or is
unfinished; it drops the invalid journal. No automatic merge or rebase is
implied.

### A5/A7 Immutable per-leaf input bindings, no late binding

Observable behavior:

- Input bindings version 1 are fixed once at durable job-request creation
  before queueing, for every repo-scoped leaf including nested cross, join,
  group, and union leaves. Each binding records path, key, name, watched
  repo/branch, and immutable commit id, or an explicit empty commit.
- `InputBindings` is authoritative; `InputCommits` is a deduplicated
  compatibility/provenance summary. Dispatch, queue wait, restart, retry, and
  replay load only bound commit ids and never re-resolve a branch head. An
  initially empty side stays empty for that job.
- Missing, duplicate, mismatched, unsupported, or unloadable bindings fail
  explicitly; there is no fallback to current heads. A retargeted commit binds
  under its watched branch identity. Legacy version-0 records use a documented
  read compatibility path by original repo/branch and fail on unmatched sides;
  new records always write version 1.
- Replay uses recorded bindings, recorded pipeline version, and pinned image
  digest; manifests are immutable once assigned and preserve replay lineage
  additively.

Enforced by: bindings in `input_binding_test.go`
(`TestInputBindingRetargetPreservesWatchedBranchAndCommit`,
`TestQueuedJobDoesNotReadLaterHead`,
`TestInitiallyEmptySideStaysEmptyAndPairingStillRuns`,
`TestCrossDuplicatePairingSuppressedWithBindings`,
`TestQueuedJobWithMissingBoundCommitFailsExplicitly`,
`TestNestedUnionBindsAllLeavesAndFreezesHeads`,
`TestLegacyRequestCompatibilityAndUnsatisfiedBindings`,
`TestRestartAndReplayPreserveBindings`); materialization in
`internal/execution/request_test.go` (including
`TestBindInputsFreezesWatchedIdentityNotBranchHead`,
`TestHeadsLoadsOnlyBoundCommitsAndKeepsEmptySide`,
`TestMissingAndInvalidInputsFailExplicitly`,
`TestMaterializeResolvesFrozenViewsWithoutHeadExpansion`, and
`TestMaterializeEmptyBindingDoesNotResolveView`); ADR contract checks in
`adr_input_binding_test.go`; replay in `replay_test.go`; and manifest
immutability in `TestJobManifestLifecycleAndImmutability`
(`manifest_artifacts_test.go`). See
`docs/adr/0001-input-binding-late-binding-replay.md`.

Limits: schema version 1 has no implicit or explicit late-binding state; an
empty binding is final and a missing binding is an error. Genuine late binding
would require a new binding schema version with its own durable state and
tests. Legacy records cannot reconstruct a retargeted watched identity and
report the mismatch explicitly. A bound commit that is later deleted or
corrupted fails explicitly rather than substituting another revision.

### A6/A8 Durable trigger accounting and replay protection

Observable behavior:

- Each size trigger has one atomic version-2 ledger file under
  `<state>/triggers/` holding accumulated bytes, pending threshold-unit
  debits, and processed source delivery identities. The delta and its replay
  acknowledgement commit in one atomic transition, and the pending delivery
  journal is written before the ledger debit.
- Processed identities are keyed by publication delivery identity
  (`repo`, `branch`, `commit`), so the older bounded replay window is gone:
  redelivering an old source revision after many revisions adds no bytes and
  fires no extra commit, and the same commit retargeted to another watched
  branch is a distinct delivery. Legacy bare ledger, versionless ledger, and
  `.seen.json` replay-window files migrate once and are removed.
- Every threshold unit is journaled as a pending trigger delivery before
  debit. The trigger commit carries a deterministic delivery description, so
  recovery recognizes an already-published unit without double-debiting or
  double-publishing. A failed firing restores its unit to the accumulator and
  retains the pending record; a write failure reports an error and does not
  debit. A single oversized source revision fires once per completed threshold
  unit, and each snapshot publishes the accumulated source view by reference
  (tombstoning deleted paths).
- Ledger compaction prunes orphan debit markers and, above a 1024-entry recent
  floor, only processed identities whose source publication delivery is
  acknowledged `delivered` and not referenced by a pending trigger delivery.
  Unresolved or redeliverable identities are never dropped.

Enforced by: `TestTriggerDurabilityMultipleUnitsAndSnapshotSemantics`,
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
`TestTriggerLedgerCompactionRetainsUnresolved`, and
`TestTriggerCleanupNamingAllArtifacts` (`trigger_ledger_durability_test.go`);
`TestSizeTriggerPublishesSnapshotByReference` (`trigger_publication_test.go`);
and `TestPersistenceFaultTriggerLedgerWriteAndRename`
(`persistence_fault_suite_test.go`).

Limits: trigger accounting is per trigger/pipeline input and daemon-local;
there is no shared throttling across pipelines. Compaction retains a recent
floor of 1024 processed identities, so ledger size is bounded by that floor
plus unresolved/pending work rather than strictly constant. Corruption or
manual deletion of authoritative trigger state is not auto-repaired beyond
legacy migration; a permanently unloadable source fails explicitly and is not
silently skipped. External effects of a trigger consumer remain outside
exactly-once delivery.

### A9 Scoped publication locking

Observable behavior:

- Publication takes locks in one order: the per-commit lock for an already-open
  commit, the per-output-repo lock only when `LockRepo` is set, the
  per-`(repo, branch)` lock for every publication, and the store write mutex
  inside store calls. The repo and branch locks cover fill, prepare, delivery
  intent, and finalization, and are released before post-publication hooks and
  delivery consumption.
- Publications on independent repositories or branches proceed concurrently
  while one open-commit publication is slow; publications of one branch
  serialize; concurrent publications of the same open commit produce one
  winner and the loser observes the finished/delivered state. A branch retarget
  racing a linear publication is resolved by bounded reparenting without
  deadlock, and synchronous re-entry from post-publication hooks does not
  deadlock.

Enforced by: `TestPublicationIndependentReposDoNotBlock`,
`TestPublicationDifferentBranchesConcurrent`,
`TestPublicationSameCommitRacesSafely`,
`TestFinishPublishedCommitConcurrentRacesSafely`,
`TestPublicationSameBranchSerialized`,
`TestPublicationBranchRetargetInteraction`, and
`TestPublicationAfterPublishReentersSameBranch`
(`publication_lock_test.go`).

Limits: locks are in-process daemon locks, not cross-daemon or cross-repo
filesystem locks. There is no atomic multi-commit publication across branches
or repositories. Pipeline output linearization still retries a stale-head
refusal only a bounded number of times, and a writer outside the pipeline can
still cause a refusal.

### A10 Bounded publication/recovery indexes and terminal compaction

Observable behavior:

- The recovery coordinator (extracted as `internal/recovery`) and the
  retention policy/engine (extracted as `internal/retention`) own these
  rebuild, sweep, and compaction flows while treating indexes and checkpoints
  as derived acceleration state.
- Authoritative delivery state remains one record per key. The derived
  unresolved index (`<state>/deliveries/.index/unresolved.json`, version 1)
  lists only active pending/delivering/legacy-empty keys, so reconciliation
  and health are bounded by outstanding work, not total history. Active saves
  add the index key before the record; terminal saves write the record before
  removing the key; index write failures invalidate the derived index. Missing,
  corrupt, wrong-version, or inconsistent indexes rebuild from authoritative
  live records and self-heal phantom entries without losing pending work.
- Terminal compaction writes a minimal acknowledgement tombstone under
  `.compacted/<key>.json` (same key/repo/branch/commit identity and terminal
  `delivered`/`suppressed` state, minus the subscriber retry ledger) before
  removing the live record. Only terminal records strictly before a nonzero
  caller cutoff are selected; pending/delivering records and records with
  pending/failed subscriber ledger entries are never compacted. `Load` and
  `Remove` understand compacted records, keeping repeated notifications and
  trigger replays idempotent. Automatic delivery retention runs at startup
  and hourly with `SANDMAN_DELIVERY_RETENTION` (default `168h`, `0` disables);
  `sandman retention plan` and gated `retention apply --yes` use this cutoff
  and report compaction bytes.
- The orphan recovery checkpoint (`<state>/recovery/orphan-checkpoint.json`)
  is derived branch-ref state. Unchanged refs and append-only advances scan no
  commit history; deleted/retargeted branches and newly appearing repositories
  scan only affected repositories; indexed incomplete-publication candidates
  are always checked; a missing, corrupt, or wrong-version checkpoint triggers
  a full baseline scan and rebuild. The checkpoint is written only after a
  completed scan, and `recovery/orphans.json` remains the durable observation
  report.
- Trigger ledger compaction (A6/A8), the rebuildable job index
  (`docs/operations/log-retention.md`), and delivery compaction (A10) bound recovery,
  health, metrics, listing, and retention cost without replacing authoritative
  records. See `docs/operations/recovery-indexes.md`.

Enforced by: `TestUnresolvedIndexTracksActiveAndRebuilds`,
`TestUnresolvedDropsPhantomIndexEntryAfterCrash`,
`TestCompactTerminalRetentionBoundaryAndCrashSafe`
(`internal/publication/index_test.go`);
`TestPublicationIndexRebuildNoPendingLoss`,
`TestPublicationCompactionPreservesUnresolvedAndIdempotency`,
`TestPublicationJournalClearedForTerminalDelivery`, and
`TestOrphanCheckpointRebuildAndIndexedCandidates`
(`recovery_index_test.go`); `TestDeliveryCompactionRetentionAndSafety`
(`delivery_retention_test.go`); `TestTriggerLedgerCompactionRetainsUnresolved`
(`trigger_ledger_durability_test.go`); `TestJobIndexRebuildOnMissingAndCorrupt`,
`TestJobIndexWriteFailureKeepsAuthoritativeRecord`, and
`TestMetricsCountsUseIndexWithoutScanningJobs` (`job_index_query_test.go`);
`TestHealthQueryDoesNotScanJobHistory` (`health_test.go`);
`TestRetentionPlanDryRunAndGatedApply` (`storage_retention_test.go`); and
`TestRecoveryMetricsHealthyAndPopulated` (`metrics_recovery_test.go`).

Limits: indexes, checkpoints, and compacted tombstones are derived or minimal
acknowledgement state and are never authoritative for delivery recovery,
retarget/replay identity, input bindings, or manifests. Compaction permanently
drops the per-subscriber retry ledger for terminal records older than the
cutoff; unresolved or retryable work is never selected. A missing/corrupt
index or checkpoint incurs a full rebuild scan until the next completed write.
No index repairs corrupted authoritative records, and there is no cross-daemon
coordination. Once `SANDMAN_DELIVERY_RETENTION` is `0`, automatic compaction is
disabled; an explicit retention cutoff still requires the configured policy to
be positive.

## 10. Enforcement and CI

The fast gate in `.github/workflows/go.yml` runs the correctness regressions,
the sharded conformance suite, the race detector, and the platform jobs on
every push and pull request. It has no retries or `continue-on-error`.

Deep-check and backup consistency fixtures are part of the bounded
qualification set: `make test-deep-check` runs the consistency engine, API,
CLI, and restore-drill `--deep` fixtures; `make test-backup-properties` runs
the concurrent backup/write/restore properties, boundary fault-injection
fixtures, restored-daemon validation, and semantic verifier properties;
`make benchmark-qualification` runs the bounded transfer/indexed/index-query
and operations smoke benchmarks
(`scripts/benchmark-budgets/qualification.yaml`), and the deterministic
`TestTransferQualification*` fault scenarios. `make qualify-consistency`
groups those with the compatibility matrix and released-binary compatibility
self-test. The same targets run in the CI `correctness` job, the nightly
`consistency-qualification` job, `make release-qualify` (via the
`make qualify-consistency` aggregate), `scripts/release-check.sh` (with
per-gate failure labels), and the release workflow's
`consistency-qualification` job (a dependency of release publishing). See
[`release-qualification.md`](../contributing/release-qualification.md).

The bounded long-chain workflow invariant harness (`make test-workflow-invariants`:
`TestWorkflowInvariantLongChain`, `TestWorkflowInvariantBoundaryFaults`, and
`TestWorkflowInvariantRetainedRevisionsAndProvenance`) runs in the same CI
`correctness` job, nightly `consistency-qualification` job,
`make release-qualify`, `scripts/release-check.sh`, and release workflow's
`consistency-qualification` job;
failures name the failing stage/invariant or retained-revision/provenance
assertion. See [`workflow-invariants.md`](../contributing/workflow-invariants.md).

The historical-execution cross-feature matrix (12 interactions) and
consolidated permanent `B1`–`B8` reproduction fixtures are
documented in [`docs/contributing/historical-execution-regressions.md`](../contributing/historical-execution-regressions.md).
The permanent `B1`–`B10` fixture map is in
[`docs/contributing/historical-execution-fixtures.md`](../contributing/historical-execution-fixtures.md), with complete
resolution/test/command/benchmark/compatibility evidence and explicit
limitations in the archived historical-execution
[verification evidence](../audits/archive/third/verification-evidence.md).
Scope, provenance, and deferrals are in the archived
[scope and deferrals record](../audits/archive/third/scope-and-deferrals.md), and
the point-in-time operator acceptance checklist is in the archived
[acceptance record](../audits/archive/third/acceptance.md); current operator
procedures and approval roles are in
[operations.md](../operations/operations.md#owners-and-approvals) and
[runbook-operations.md](../operations/runbook-operations.md).
The `correctness` job runs the historical-execution target via
`make test-historical-execution` (the explicit bounded behavior-name selector
in `Makefile` over `. ./internal/watch ./internal/cache`), with a failure
naming the behavior/invariant test; the promote-command boundary is recorded
in [promotion.md](../guides/promotion.md) and the verification index.

The promotion, quality, and recovery C1-C8 permanent reproduction fixtures and
immutable revision-assessment fixtures are mapped in
[`docs/contributing/promotion-quality-recovery-fixtures.md`](../contributing/promotion-quality-recovery-fixtures.md); the
C1-C12 evidence index, commands/results, benchmark and compatibility
coverage, and explicit deferred limitations are in the archived
[promotion-quality-recovery verification record](../audits/archive/fourth/verification-evidence.md);
the point-in-time operator acceptance checklist is in the archived
[acceptance record](../audits/archive/fourth/acceptance.md); scope, provenance,
and explicit deferrals are in the archived
[scope and deferrals record](../audits/archive/fourth/scope-and-deferrals.md);
current operator procedures and approval roles are in
[operations.md](../operations/operations.md#owners-and-approvals) and
[runbook-operations.md](../operations/runbook-operations.md).
The bounded promotion-quality qualification gate is
`make qualify-promotion-quality`: it runs the permanent promotion, quality,
and recovery fixtures (`make test-promotion-quality-recovery`: explicit
bounded behavior-name regex in `Makefile` over
`. ./internal/quality ./internal/jobs`) and the revision-assessment
persistence/classification, promotion/destination-policy, plus operator/SDK
surface fixtures (`make test-revision-assessment-surfaces`:
`go test -count=1 -timeout 5m -run '^(TestRevisionAssessment.*|TestPromotionEligibilityConsumesPersistedAssessment|TestPromotionAssessmentFailClosed|TestPromotionPlanProducerAssessmentFieldsJSONShape|TestPromotionDestinationPolicyMatrix|TestPromotionPersistedAssessmentQualityAnchorTamper|TestDestinationPromotionPolicyMatrix|TestPromotionAssessmentEligibilityMatrix)$' . ./internal/assessment ./internal/promotion ./internal/cli ./client`),
with failures naming the behavior, revision-assessment invariant, or
surface/policy contract test. `make qualify-promotion-quality` runs in CI
`correctness` (`.github/workflows/go.yml`), the nightly
`promotion-qualification` job, the release workflow's
`promotion-qualification` job (a dependency of release publishing),
`make release-qualify`, and `scripts/release-check.sh`. See
[`release-qualification.md`](../contributing/release-qualification.md). Section 11 states the
promotion, quality, and recovery runtime guarantees and deferred boundaries.

Persistence write classification and the authoritative-write AST guard are
documented in `docs/architecture/persistence-classification.md`; the guard
(`TestPersistenceAuthoritativeWriteGuard`) runs in the root unit-test step
and fails when new authoritative persistence calls are not error-checked or
wrapped by a named best-effort helper. Persistence error propagation is
pinned by `persistence_errors_test.go` and the filesystem fault-injection
suite (`persistence_fault_suite_test.go`, including
`TestPersistenceFaultUnavailableJobsDirRecoversAfterRestart`,
`TestPersistenceFaultTransactionStagingWriteAndRename`,
`TestPersistenceFaultTriggerLedgerWriteAndRename`,
`TestPersistenceFaultMetadataReadFailure`,
`TestPersistenceFaultBackupInterruptedAndShortWrites`,
`TestPersistenceFaultBackupMetadataReadFailure`, and
`TestPersistenceFaultPartialWriteScratchIgnored`).

The M6 lifecycle state-machine models, model-level properties, and the
deterministic seeded operation-sequence/failure-injection runner for
publications, deliveries, triggers, backfills, jobs, cancellation, recovery,
transactions, and watch are documented in
[`docs/architecture/lifecycle-models.md`](lifecycle-models.md) and checked by
`go test ./internal/lifecycle` (bounded default seeds; deeper opt-in seeds are
described there). The `correctness` job additionally runs the bounded
deterministic CI profile via `make test-lifecycle`; failures report the
failing seed/iteration and a 1-minimal shrunk trace, and fixed golden-profile
digests guard reproducibility.

The nightly workflow in `.github/workflows/nightly.yml` is scheduled daily
(03:17 UTC) and can be dispatched manually. It runs, with bounded job and
step timeouts and no retries or `continue-on-error`:

```sh
go test -count=1 -timeout 30m . ./client/ ./internal/...
go test -race -count=1 -timeout 30m . ./internal/store/ ./internal/cli/
go test -count=1 -timeout 150m ./conformance/
```

The 100k-history benchmark does not exist in the tree yet (owned by
sandman-wcb.9.3, "Snapshot checkpoints and benchmark"). The workflow's
benchmark job is ready for the exact expected name:

```text
BenchmarkResolveView100kHistory   (package ./internal/store/)
```

and runs `go test -run '^$' -bench '^BenchmarkResolveView100kHistory$'
-benchtime=1x ./internal/store/` once that name appears. Until then the
step emits a GitHub notice rather than running a fake test. If the
benchmark lands under a different name or package, update the workflow and
this section in the same change.

## 11. Promotion, quality, backup, and recovery guarantees (C1-C12)

Findings C1-C8 and the deep consistency check C10 are executable runtime
contracts; C9 durable assessment persistence/classification, promotion
eligibility/destination-policy consumption, and operator/SDK assessment
summaries are implemented with deep-check validation of assessments still
pending, and C11/C12 have the mixed implementation/design status noted below
rather than a complete runtime guarantee. Permanent C1-C8,
revision-assessment, and promotion/operator surface fixtures and deterministic
commands are mapped in
[`promotion-quality-recovery-fixtures.md`](../contributing/promotion-quality-recovery-fixtures.md) and selected by
`make qualify-promotion-quality`. The complete evidence index, verified command results,
benchmark/compatibility coverage, and explicit deferred limitations are in the
archived [promotion-quality-recovery verification
record](../audits/archive/fourth/verification-evidence.md). The point-in-time
operator acceptance checklist is in the archived
[acceptance record](../audits/archive/fourth/acceptance.md), and scope,
provenance, and explicit deferrals are in the archived
[scope and deferrals record](../audits/archive/fourth/scope-and-deferrals.md).
Current operator procedures and approval roles are in
[operations.md](../operations/operations.md#owners-and-approvals) and
[runbook-operations.md](../operations/runbook-operations.md).

### 11.1 Promotion producer eligibility and quality evidence (C1/C2)

- Promotion planning enforces execution eligibility for every producer job
  contributing to the source revision. A producer is eligible only when its
  job state is `success`, its manifest/evidence is readable, and its recorded
  quality evidence is valid. Under the default `require` policy, failed,
  killed, skipped, running, queued, partial/quality-rejected producers and
  missing/wrong/tampered evidence block with structured
  `kind: "producer"`, `id: "producer:<jobId>"` checks and blocking reasons;
  `advisory` records `validation.overridden: true` with the evidence.
- An explicit `override: {actor, reason}` (CLI
  `--override-actor`/`--override-reason`) may permit recovery from
  validation/eligibility blocking. Both fields are required, bounded, and
  control-character free; invalid input is refused as `invalid_override`
  (HTTP 400) before any audit reservation or branch mutation. The override is
  part of the request hash and recomputed plan hash, and is persisted in the
  promotion audit manifest before the branch CAS; omitting it keeps the
  default strict behavior. It never overrides non-overridable blockers such as
  `source_empty`.
- A declared quality contract is bound to the producing execution/revision
  identity and persisted in the job record, the embedded quality report, and
  an independent protected mirror under `jobs/.quality-evidence/` that is not
  a blob or in the job scratch/view subtrees. Promotion distinguishes
  `absent_policy`, `passed`, `failed`, `unavailable`, `wrong_revision`, and
  `mismatched_hash`; missing, wrong-revision, or tampered evidence blocks
  under `require`. Protected evidence survives retention, GC, scratch
  removal, and deletion of the job record.

Not promised: an override is an audited exceptional recovery path, not a
general bypass of plan/head/CAS pins; missing or tampered evidence is never
silently treated as passed; promotion does not auto-replan or auto-rollback.

Enforced by: `TestPromotionProducerEligibilityFailedProducerFixtureBlockedByDefault`,
`TestPromotionProducerEligibilityStateMatrix`,
`TestPromotionProducerEligibilityAuditedOverride`,
`TestPromotionQualityEvidenceContractPersistedAndPlanEvidence`,
`TestPromotionQualityEvidenceFailureTaxonomyAndApply`,
`TestPromotionQualityEvidenceRetainedSurvivesRetentionAndGC`, and
`TestPromotionQualityEvidenceRetainedBlocksWhenJobRecordMissing`
(`promotion_eligibility_evidence_test.go`). Detailed contracts are in
[promotion.md](../guides/promotion.md) and [quality-gates.md](../reference/quality-gates.md).

### 11.2 Backup consistency and semantic verification (C3)

Backups are captured with a reference-before-target ordered barrier
(`snapshot.model = ordered-capture-v1`): metadata roots first, then the
store-locked repos/tags tree once under the store write lock. A finished job
record in an archive therefore has its output commit, input commits, parent
chain, refs, and referenced CAS blobs in the same archive; commits landing
after the metadata barrier appear only as benign extra/open revisions.
`backup verify`, `backup restore-drill`, and scheduled backup verification all
run the semantic reference verifier after manifest/inventory/SHA-256 checks
and refuse dangling job, repository, pipeline, delivery, transaction,
backfill, promotion, or quarantine references with structured issues naming
archive-relative paths/references, never file contents. The scheduled path
verifies the landed temp archive before atomic rename and does not publish an
unverified archive.

Not promised: semantic verification proves authoritative reference
consistency, not media corruption (checksum/verify covers corruption) and not
absence of every cross-root concurrent mutation.

Enforced by: `TestBackupSemanticConsistencyDanglingJobOutputFixture`,
`TestBackupSemanticConsistencyConcurrentJobFinishIsConsistent`,
`TestBackupSemanticConsistencyCaptureReferenceSkewFaultsAreRefused`, and
`TestBackupSemanticConsistencyScheduleVerifiesSemanticInconsistency`. Contract:
[backup.md](../operations/backup.md).

### 11.3 Zero-datum quality outcomes (C4)

A job whose resolved inputs enumerate no datums never opens an output commit.
Every zero-datum job records its classification in
`<state>/jobs/<jobID>/zero_datum.json`: `legitimate_empty`,
`unresolved_pairing`, `configured_empty`, or `violating`. A declared quality
block is evaluated against the empty dataset before success settlement; a
rejecting or failing-closed evaluation settles `failure` with the
distinguishable quality reason and never publishes an output commit or moves
the production branch. Pipelines without a quality block keep the historical
zero-datum `success` with no output commit.

Not promised: an unresolved input pairing is not classed as legitimate empty
data; quality evaluation is not skipped for zero-datum or partial jobs.

Enforced by: `TestZeroDatumQualityFixtures`
(`zero_datum_quality_test.go`). Contract: [quality-gates.md](../reference/quality-gates.md).

### 11.4 Outcome dimensions and partial-failure publication (C5)

Every terminal job record and inspected job exposes an additive
`schemaVersion: 1` `outcome` with independent `execution`, `dataQuality`, and
`publication` dimensions that never overwrite each other. Legacy records
without `outcome` are derived on read without mutation; new terminal writes
persist the document. When some datums fail, successful datums' partial
output is merged and a declared quality contract is evaluated against the
real failed-datum ratio and partial output before terminal publication.
Quality-gated partial failures default to `partialOutput: retain`; explicit
`publish` advances the production branch only after the gate passes, and
`quarantine` copies to quarantine while suppressing production. A failed gate
suppresses production regardless of partial-output policy, and fail-closed
evaluation/report-persistence errors abandon the managed commit. Cancelled
and deadline-expired jobs keep all-or-nothing empty output.

Not promised: dimensions are not a license to publish failed or rejected
partial output; a failed quality gate never reaches production.

Enforced by: `TestJobOutcomeIndependentDimensions`,
`TestJobOutcomeLegacyDerivedOnRead`, `TestJobOutcomeManifestAndWireContract`,
and `TestPartialFailureQualityEvaluationBeforePublication`. Contract:
[quality-gates.md](../reference/quality-gates.md).

### 11.5 Resumable upload completion durability (C6)

Each resumable upload session has a durable completion operation id
(`completionOpId`, `upl-<32 hex>`). Completion persists a prepared intent
before moving staged bytes into the CAS or appending the commit record, and
the commit operation records the same id as `operationId`; that commit
operation is the authority for whether completion applied, while session
metadata is the acknowledgement copied from it. Reconciliation classifies a
completion as `never-applied`, `prepared`, `applied`, or `unacknowledged` and
retries/status reconcile idempotently across restart, lost responses, crash
after CAS move/before commit save, and commit save/before session
acknowledgement. Repeated complete never appends a second commit op or bytes.
Verification mismatches fail `400` without committing and remove staged
files; after a persistence `500` callers inspect the same session and retry
`POST .../complete` instead of creating a new session.

Not promised: upload-session recovery is for daemon crash/persistence
windows, not arbitrary network chunk corruption (offset/digest validation
still applies); temp session metadata/parts are not backup state.

Enforced by: `TestUploadCompletionPersistenceFailureFixture`,
`TestUploadCompletionReconciliationOutcomes`, and
`TestUploadCompletionCrashWindowsAndCommitFinish`
(`upload_completion_test.go`). Contract:
[streaming-transfer.md](../contributing/streaming-transfer.md).

### 11.6 Deadline and cancellation precedence (C7)

One shared execution context per job carries the armed whole-job deadline and
cancellation to transform dispatch, output preparation, quality evaluation
(including custom check commands), quarantine writes, egress, and settlement.
An expired deadline or cancellation settles deterministically as
`state: "killed"` with all-or-nothing empty output, no downstream wave, no
partial output, and no quarantine write, and persists structured timeout
evidence (`timedOut: true`, `timeout.{configured, deadlineAt, expiredAt,
reason, cancelledBy}`) on the job and immutable manifest before output
publication. Custom quality-check timeouts are bounded by the remaining job
deadline and record configured/effective timeout and deadline attribution.
All exit paths release placement leases/devices, quota reservations, the
pipeline gate, and running handles. Timeout evidence survives restart.

Not promised: a timeout does not retroactively stop external side effects of
a transform; late quality/egress/settlement results never override the killed
precedence.

Enforced by: `TestDeadlineCancellationPrecedenceDeadlineDuringSlowFailingQualityCheckSettlesTimeout`,
`TestDeadlineCancellationPrecedenceCancelDuringSlowQualityCheckPropagatesSettlement`,
`TestDeadlineCancellationPrecedenceCustomCheckTimeoutBoundedByJobDeadline`,
`TestDeadlineCancellationPrecedenceCustomCheckCancellationPropagates`,
`TestDeadlineCancellationPrecedenceSettlementDeadlinePrecedenceOverEgressFailure`, and
`TestDeadlineCancellationPrecedenceSettlementDeadlineBeforePublicationPublishesEmptyKilledRevision`.
Contract: [deadlines.md](../reference/deadlines.md).

### 11.7 Managed output commit disposition (C8)

Every job that opens an output revision records it as a managed commit
(`managedJobId`, `managedPipeline`). A terminal non-publication path
transitions that revision to an explicit terminal lifecycle instead of
leaving an open commit:

- `abandoned` — rejected/suppressed/quarantined revision is marked finished
  with no branch head advance; writes, finish, and rebase are refused; record
  and blobs remain as non-destructive evidence.
- `retained` — policy-preserved partial output uploads staged bytes into the
  managed commit before `finished: true`; the branch head does not move.
- `discarded` — non-destructive cleanup acknowledgement changing lifecycle
  only; record, operations, and blobs remain intact.

Startup recovery reconciles the crash window between a durable terminal
rejection and commit disposal: terminal jobs with suppressed, quarantined, or
retained outcome and a still-open managed commit are abandoned (or
uploaded+retained) idempotently; published and user commits are never
touched. Managed abandoned/retained/discarded commits are excluded from
orphan-failure classification and protected under retention/GC, health, and
promotion diagnostics.

Not promised: discard deletes no payload; abandoned/retained commits are not
visible production heads; startup recovery does not guess for jobs with no
durable terminal disposition.

Enforced by: `TestManagedOutputCommitLifecycleRejectedQualityJobAbandonsManagedOutputCommit`,
`TestManagedOutputCommitLifecycleStartupRecoveryAbandonsTerminalRejectedOpenCommit`,
`TestManagedOutputCommitLifecycleManagedCommitRetainedPartialRecoveryUploadsStagedOutput`,
`TestManagedOutputCommitLifecycleManagedCommitDiscardCleanupIsNonDestructive`, and
`TestManagedOutputCommitLifecycleManagedCommitDiagnosticsAcrossHealthGCAndPromotion`. Contract:
[quality-gates.md](../reference/quality-gates.md).

### 11.8 Deep semantic consistency check (C10)

Deep check is a strictly read-only semantic graph verifier over durable state:
API `POST /api/v1/check/deep`, Go client `CheckDeep`, CLI
`sandman check --deep [--repo <repo>|--job <job-id>] [--verify-blobs] [--json]`,
and `sandman backup restore-drill <archive> --deep`. It reports stable finding
codes/severities (`violation`, `warning`, `allowed`), sorted deterministic
findings and checks, explicit legitimate retention/deletion allowances,
remediation codes, and scan bounds; hitting any bound or finding cap marks the
report `truncated: true`, `complete: false`, and `status: "failed"` rather
than clean. CLI exit codes are `0` passed, `1` failed (violations, incomplete
scan, or runtime/API failure), and `2` usage errors; `--repo`/`--job` are
mutually exclusive and unknown targets return `not_found`. Metadata-only by
default; blob content digests are checked only with bounded opt-in
`--verify-blobs`. Restore-drill deep checks run against the immutable
extracted target, never live state; `--skip-record-check` skips only critical
JSON precheck and never deep checks. Deep check never mutates state, reads or
compares secret values, re-executes quality checks/transforms, probes images,
recomputes promotions, or requires a historical promotion head to equal the
current head; triggers, notifications, quotas, backfills, transactions, and
worker caches are outside the core v1 node/edge set. Live scans are
best-effort relative to concurrent mutations.

Not promised: a truncated or failed scan is never clean; deep check is
diagnostic only and does not repair state.

Enforced by: `TestPerCheckViolations`,
`TestDefaultDoesNotHashAndVerifyBlobsDoes`, `TestAllowancesAndInFlight`,
`TestScopesAndErrors`, `TestExplicitJobDeletionAndBackupAllowances`,
`TestBoundsAndDeterminism`, `TestDeepCheckAPIContractAndReadOnly`,
`TestCheckDeepCLIContract`, `TestRunDrillDeepValid`, and
`TestRunDrillDeepViolationAndSkipRecordCheck`. Contract:
[deep-check.md](../operations/deep-check.md), [ADR 0007](../adr/0007-deep-consistency-check.md).

### 11.9 Remaining contract status (C11, C12)

C9 is specified below in [Revision assessment and production eligibility](#revision-assessment-and-production-eligibility);
its durable assessment persistence/classification, promotion consumption, and
operator/SDK summaries are implemented, while deep-check validation of
assessments remains pending. C11/C12 have the following mixed
implementation/design status and must not be recorded as complete runtime
passes:

- **C11 reverse-provenance index** — durable checksummed projection at
  `<state>/indexes/provenance.jsonl`, deterministic rebuild/backfill,
  corruption/restart recovery, and minimal query surface (`GET
  /api/v1/repos/{repo}/commits/{commit}/provenance`, `GET
  /api/v1/provenance/status`, `POST /api/v1/provenance/rebuild`) in
  [ADR 0010](../adr/0010-reverse-provenance-index.md), `internal/provenance`, and
  `provenance_index.go`, pinned by `TestProvenanceIndex*` and
  `internal/provenance` codec/atomic-rebuild tests. Existing lineage/impact/
  trace endpoints keep their current contracts and source producer lookup
  from the existing index/load paths ([trace.md](../guides/trace.md),
  [dataset-analysis.md](../guides/dataset-analysis.md)); consumer integration of the
  provenance lookup remains additive.
- **C12 adoption/integration contracts** — source connector framework and
  cloud connector abstraction ([ADR 0008](../adr/0008-source-connectors.md),
  [cloud-connector-abstraction.md](../connectors/cloud-connector-abstraction.md)),
  dataset contracts/drift ([ADR 0011](../adr/0011-dataset-contracts.md),
  [dataset-contract.schema.json](../dataset-contract.schema.json),
  [dataset-drift.schema.json](../dataset-drift.schema.json)), event bus
  ([ADR 0012](../adr/0012-event-bus.md), [event-bus.schema.json](../event-bus.schema.json)),
  and workspace/environment model
  (  [ADR 0013](../adr/0013-workspace-environments.md)). The durable event bus
  runtime is implemented (emission, cursor reads/replay, SSE, durable
  subscriptions, webhook retry/dedup/dead-letter, Python/Go client
  iterators; [events.md](../reference/events.md)); source/cloud connectors and dataset
  contract evaluator/bindings remain design-only. The workspace/environment
  ownership model is implemented, and a bounded opt-in identity/session/OIDC
  and partial route-authorization slice is implemented with explicit gaps;
  full route authorization, physical tenancy, and qualification remain
  deferred ([feature-boundaries.md](feature-boundaries.md#identity-and-access)).

## Producer disposition authority and retention

Every revision produced by a job-managed output commit has a durable,
immutable producer disposition under `<state>/dispositions/<outputCommit>/`.
This is the commit-keyed authority that survives loss of the producing job
record, provenance index, scratch tree, logs, artifact manifest, or protected
quality evidence, and that promotion planning and apply consume before any
branch mutation.

The invariant is:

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

### Where the invariant applies

- **Managed output commits** — revisions with managed markers
  (`managedJobId`/`managedPipeline`, or a managed commit lifecycle), produced
  by pipeline/job execution, including an explicit manual pipeline run
  (`producer.manualRun: true`). These require a durable disposition for
  promotion eligibility. Multiple producers of one revision are all
  enumerated: an output revision is ineligible unless every producer is
  eligible.
- **Zero-output jobs** — a job that never opens an output commit (zero-datum
  success, cancellation/timeout before output, suppressed failure with no
  revision) has no disposition record; its job record and revision assessment
  remain the evidence, and promotion still requires explicit `allowEmpty`
  policy where applicable. A terminal path that opened an output commit
  (even an empty or propagated one) does have a disposition.
- **Direct manual/external commits** — revisions with no managed commit
  markers and no producer evidence have no required disposition and remain
  manual/external (`external_unassessed`, `ownership: "manual"`,
  `required: false`); existing explicit validation/`allowEmpty`/override
  policy governs them. They are never fabricated into managed job failures
  by backfill or deletion guards.

### Durable authority and record contract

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
  no-clobber link before the terminal job record and managed output
  lifecycle become visible; the job record carries additive
  `dispositionId`/`dispositionHash` anchors. An identical rewrite is an
  idempotent success; differing bytes for the same key are an integrity
  conflict and are never overwritten. No HTTP/CLI route mutates disposition
  records; inspection is read-only.
- **State ownership:** the root is declared authoritative, backup-included,
  restore-extracted, retention-none, reset-wipe, GC-protected, and
  schema-versioned in [state-ownership.md](../operations/state-ownership.md) and
  `internal/stateinventory`. `sandman storage` reports its aggregate
  commit/record counts and bytes without paths, contents, or secrets.

### Promotion plan and apply failure behavior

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
  quality-rejected, killed, skipped, or unknown managed producer is
  ineligible. Plan emits a required `kind: "producer"` check
  (`producer:<jobId>` or a synthetic `producer:<commit>`), structured
  `producerJobs[]` fields, blocking reasons (preserved codes such as
  `producer_failed`, `partial_output`, `quality_rejected`, `not_published`,
  `producer_killed`, plus additive `producer_disposition_missing`,
  `producer_disposition_unreadable`, `producer_disposition_schema_unsupported`,
  `producer_disposition_conflict`, `producer_disposition_mismatch`,
  `producer_disposition_unknown`, `producer_record_deleted`, and
  `producer_state_missing`), and `validation.outcome` of `failed` or
  `unavailable`. Apply refuses with HTTP 422 `validation_failed` /
  `validation_unavailable`, does not move the destination head, creates no
  delivery, and persists the rejected audit record. A stale/crafted plan or
  request pin cannot bypass the current disposition.
- Disposition-versus-commit lifecycle mismatch (for example a `published`
  record whose managed commit is abandoned/open, or a non-publishing record
  whose commit advanced a branch) blocks as
  `producer_disposition_mismatch`; it is never repaired to eligible and never
  moves refs.
- Explicit `advisory` or an audited `override` (`{actor, reason}`) may make a
  plan applyable only as the existing documented exceptional path: the
  original failed/unavailable outcome, producer check, and blocking evidence
  remain in the plan and durable promotion manifest, with
  `validation.overridden: true` and actor/reason recorded; a destination
  policy with `allowOverride: false` refuses the override. Deleting history
  never makes a revision eligible or erases its blocking reasons.
- Manual/external revisions remain outside managed-producer eligibility and
  never gain a fabricated managed producer entry; manual pipeline runs are
  managed for eligibility (`manualRun` is diagnostic, not an exemption), and
  their downstream propagation remains governed by the existing manual-run
  rule.

### Deletion, retention, and GC protection

- `deleteJob`, `deleteCommit`, and pipeline deletion materialize and verify
  the affected producer disposition before removing state; they never
  delete, rewrite, or truncate an existing disposition. Output commit
  records, branch heads, file contents, and disposition bytes remain
  unchanged, and provenance re-projection keeps the producer visible after
  job deletion. A deletion guard that cannot derive a record writes an
  explicit fail-closed `unknown` disposition (`source: deletion_guard`)
  rather than leaving a managed commit producer-less.
- Retention never prunes, compacts, or rewrites `dispositions` (no age or
  scratch/log sweep); job scratch/log retention and delivery compaction do
  not walk the root, and job records are not pruned by scratch retention.
  Abandoned/retained/discarded managed commit records and their blobs remain
  durable evidence.
- Blob GC protects the `dispositions` root and treats `producerDispositions`
  as a reachability source: each disposition's output commit and frozen input
  binding/input commits protect their tree blobs even after the job record is
  gone. If any disposition file or directory entry is unreadable/corrupt,
  reachability is incomplete: `gc --dry-run` reports `reclaimableKnown:
  false`, omits blob candidates with a note, and apply/GC refuses blob
  collection rather than risk deleting producer evidence. See
  [storage-retention.md](../operations/storage-retention.md).

### Restart, recovery, and bounded off-startup backfill

- Settlement ordering makes crash windows fail closed: a crash before the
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
  the dispositions root resumes interrupted passes. Repeating a completed
  pass is a no-op.
- Backfill derives a record with the same classifier as settlement from
  surviving terminal job, commit lifecycle, assessment, manifest, and quality
  evidence. Existing valid records are verified and never rewritten; a
  differing derived record, corrupt record, or unsupported newer
  schema/format is reported and left fail-closed. When the job record is
  missing, only provable negative evidence (failed assessment or protected
  quality report) is used; insufficient evidence writes an explicit
  `unknown` disposition with `producer_record_deleted`/`evidence_unknown`,
  never `complete`. Manual/unmanaged commits are skipped and never
  fabricated. See [migrations.md](../operations/migrations.md#disposition-backfill).

### Backup, restore, and reset

- Backups include the `dispositions` root as authoritative metadata; the
  semantic verifier strictly validates every present disposition schema/seal,
  subject/path/filename binding, and output/input commit references. A
  disposition whose producing job record was deleted is an explicit valid
  allowance (`deleted_job_disposition`); a missing disposition output/input
  commit is an integrity issue. Restore-drill extraction preserves the
  sealed disposition bytes exactly; an archive restoring a managed output
  commit without its disposition does not fabricate one and remains
  fail-closed (`missing_producer_disposition` violation in deep check,
  promotion blocked) until backfill or a verified restore supplies evidence.
  Restoring a pre-disposition archive therefore never makes a managed
  revision promotable.
- Full reset (`POST /api/v1/reset?yes=1` / `sandman reset --yes`) wipes the
  `dispositions` root together with the rest of the state directory; reset
  aborts on corrupt/unreadable disposition JSON rather than wiping around
  corruption (removing the corrupt record restores reset). Empty/absent
  dispositions are normal.

### Migration, unknown, and unverified evidence

- `dispositions` is a registered metadata family at version 1 with a
  reversible `0→1` baseline that creates no fabricated records. A newer
  family version is refused by the migration runner (`ErrNewerVersion`);
  readers treat unknown newer record `schemaVersion`/format as unsupported
  and fail closed. There is no in-place downgrade or rewrite; recover with a
  matching binary or a verified pre-upgrade backup. See
  [migrations.md](../operations/migrations.md).
- Unreadable/corrupt, unsupported-schema, conflicting duplicate producer,
  path/subject/hash/anchor mismatch, `unknown` completeness, and
  disposition/lifecycle mismatch are distinct fail-closed states. They never
  classify as `complete` or eligible and never become manual/external.
  Explicit `unknown` records preserve uncertainty rather than guessing.
- Assessment and disposition agreement is verified when both survive: a
  subject, execution-state, or outcome disagreement blocks
  (`producer_disposition_mismatch`). When the job/assessment is gone, the
  commit-keyed disposition plus surviving evidence still drives eligibility;
  absent evidence remains blocked.

### Diagnostics, remediation, and operator surfaces

`check`, `doctor`, health, `GET /api/v1/provenance/status`, `explain
commit`, `promote inspect`, `job inspect`, `commit inspect`, and `sandman
storage` expose bounded, redacted, read-only summaries distinguishing
`manual` revisions from managed missing/unknown/unverified evidence and
reporting `producerDispositions` counts, capped samples, and remediation
codes. `sandman check --deep` reports
`missing_producer_disposition` (violation), `producer_disposition_unreadable`,
`producer_disposition_schema_unsupported`, `producer_disposition_conflict`,
and `producer_disposition_mismatch` (violations), plus
`producer_disposition_unknown` (warning), without file contents, log bodies,
secrets, or host paths. Diagnostics are bounded and never repair state.

Remediation is backfill (`sandman dispositions backfill`, bounded/resumable),
restore of authoritative sealed records from a verified backup, or use of a
compatible binary for a newer schema — never deleting job records, commits,
or dispositions to silence a finding. Explicit `unknown` revisions stay
ineligible until reviewed; promotion uses the existing audited override path
where policy permits. See [deep-check.md](../operations/deep-check.md),
[runbook-operations.md](../operations/runbook-operations.md), and
[producer-disposition-design.md](producer-disposition-design.md).

### Limitations and explicit non-goals

- A disposition is minimal, bounded authority, not a content/log/artifact
  archive: it does not store file contents, logs, secrets, environment
  values, credentials, or re-executable quality results. Those remain
  separate state roots with their own retention/backup rules.
- Completeness is not promotion eligibility. The record never overrides a
  stricter surviving check and never grants promotion by itself; promotion
  recomputes eligibility, and destination policy/override rules are
  unchanged.
- There is no mutation API/CLI for dispositions, no auto-repair, no
  automatic conflict resolution, and no silent rewrite of corrupt, unknown,
  legacy-differing, or newer-schema records. Promotion refusal never moves
  the destination head or creates a delivery.
- Backfill is operator-triggered and bounded, not synchronous startup work;
  until it runs (or a verified backup is restored), pre-disposition managed
  output commits stay fail-closed in diagnostics and promotion. Manually
  authored revisions are outside managed-producer dispositions and are never
  backfilled as managed failures.
- Deleted job manifests/quality evidence are not magically retained. A
  deleted job whose disposition is `complete` still fails closed by default
  when required surviving evidence is missing; any exceptional recovery
  requires the audited override path, never deletion-induced eligibility.
- Diagnostics are bounded best-effort observations (samples capped,
  `truncated: true` when elided), not a repair engine; deep check is
  read-only. Zero-output jobs have no disposition by design, and
  promotion/backfill still require existing `allowEmpty`/validation policy.

Enforced by: `TestProducerDispositionSuccessPublishesCompleteRecord`,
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
`TestProducerDispositionBackfillStartupBoundedAndResponsive`,
`TestProducerDispositionBackfillHTTPRouteBounded`,
`TestSealDecodeAndDeterministicIdentity`,
`TestDecodeRefusesUnsupportedAndMalformedDocuments`,
`TestPromotionManagedDispositionEligibilityMatrix`,
`TestPromotionManagedDispositionPlanApplyParity`,
`TestPromotionManagedDispositionDeletionDoesNotImproveEligibility`,
`TestPromotionManagedDispositionOverrideAndPolicy`,
`TestPromotionManagedDispositionAnchorMismatchAndMultipleProducers`,
`TestPromotionManualRevisionRemainsPromotable`,
`TestProducerDeletionCannotBypassPromotionValidation`,
`TestProducerDispositionPromotionInvariantMatrix`,
`TestProducerDispositionPromotionInvariantLegacyBackfill`,
`TestDispositionLifecycleDeleteJobGuardPreservesAndMaterializesAuthority`,
`TestDispositionLifecycleRetentionAndGCPreserveDispositionAuthority`,
`TestDispositionLifecycleUnreadableDispositionDefersBlobGCAndReports`,
`TestDispositionLifecycleBackupVerifyRestoreAndMissingDispositionFailClosed`,
`TestDispositionLifecycleResetWipesDispositionsAndCorruptAborts`,
`TestDispositionLifecyclePathAndSymlinkDenied`,
`TestSemanticVerifierValidatesDispositions`,
`TestProducerDispositionDeleteJobGuardAndStateRoot`,
`TestProducerDispositionInspectionDeletedJobSurvival`,
`TestProducerDispositionInspectionIsReadOnly`,
`TestProducerDispositionInspectionMissingManualAndUnavailable`,
`TestProducerDispositionInspectionSurfaces`,
`TestDiagnosticsDistinguishManualFromManagedMissing`,
`TestHealthDispositionDiagnosticsStatesAndRemediation`,
`TestHealthDispositionUnverifiedStatesAndConflicts`,
`TestDiagnosticsBoundedAndRedacted`,
`TestDiagnosticsSuggestBackfillOrRestoreNotDeletion`,
`TestDiagnosticsHealthyFixtureNoNoise`,
`TestDeepCheckAndHealthAgreeOnDispositionStates`,
`TestStorageReportsDispositionRoot`, and
`TestStateOwnershipRegistryGuard`. Contract:
[producer-disposition-design.md](producer-disposition-design.md),
[promotion.md](../guides/promotion.md), [migrations.md](../operations/migrations.md),
[state-ownership.md](../operations/state-ownership.md), [storage-retention.md](../operations/storage-retention.md),
[backup.md](../operations/backup.md), [deep-check.md](../operations/deep-check.md), and
[runbook-operations.md](../operations/runbook-operations.md).

## Revision assessment and production eligibility
The immutable revision-assessment model ([ADR 0009](../adr/0009-revision-assessment.md),
[model guide](../guides/revision-assessment.md), [JSON Schema](../revision-assessment.schema.json))
defines one durable decision per terminal producing job: frozen subject and
evidence anchors, policy snapshot, publication outcome, closed
`classification`, explicit `productionEligible`, and sorted blocking/warning
`reasons[]`. Classification precedence is `unverified` → `quality_rejected` →
`execution_failed` → `no_output` → `not_published` → `production_ready`;
`productionEligible` is true only for `production_ready` with no blocking
reason. External/manual commits remain `external`/ineligible until explicit
validation/`allowEmpty` policy allows promotion. Historical replay/backfill
assessments are isolated from live pipeline/dedup state. Example JSON and the
promotion/quality/backfill relationship are in
[revision-assessment.md](../guides/revision-assessment.md). Job inspection, explain
job/commit, and promotion plan producer evidence expose a bounded
`assessment` summary (`client.AssessmentSummary`) to operators and the SDK;
the CLI renders the same values in `sandman job inspect`, `sandman explain
job|commit`, and `sandman promote plan`, including explicit absence,
legacy-derived, unreadable/mismatched, external, and multi-producer cases.

Enforced by: `TestRevisionAssessmentSuccessPersistedAndImmutable`,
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
(`revision_assessment_matrix_test.go`), all selected by
`make test-revision-assessment-surfaces`; promotion consumption and destination policy by
`TestPromotionEligibilityConsumesPersistedAssessment`,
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
`TestJobInspectRevisionAssessmentCLI`, `TestRevisionAssessmentCLIRedaction`
(`internal/cli/assessment_test.go`). All of these are selected by
`make qualify-promotion-quality` (`make test-promotion-quality-recovery` plus
`make test-revision-assessment-surfaces`). Deep-check validation remains
pending and is listed in the archived
[verification evidence](../audits/archive/fourth/verification-evidence.md#explicit-limitations-and-deferred-items).
