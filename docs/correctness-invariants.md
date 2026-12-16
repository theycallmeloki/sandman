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
- Retargeting a watched branch onto an existing commit (`CreateBranch`)
  processes that commit exactly once for that watched branch. The watched
  branch identity rides with the trigger and is never replaced by the
  commit record's origin branch
  (`docs/adr/0001-input-binding-late-binding-replay.md`). A retarget to the
  same head is idempotent; a commit finished on a non-watched branch creates
  no job and flushes immediately.

Enforced by: `TestConcurrentCommitsDoNotSilentlyLoseChanges`,
`TestPipelineOutputConcurrentFinishesStayLinear`,
`TestGeneralWriterStillConflicts`, `TestConflictFinishAPIUses409`,
`TestConflictClientTypedError`, `TestMCPCommitFinishConflict`, and
`TestConflictCommitFinishActionable`.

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

Enforced by: `TestRapidCommitsPairWithTheTriggeringRevision`,
`TestRapidTwoSideTriggersSpawnOneJobPerWave`,
`TestTriggerDecisionUsesActiveIndexNotHistory`,
`TestTriggerFireOnce*`, `TestJobRequestSurvivesReloadAndRedispatch`,
`TestCrossInputProcessesEveryCombination`,
`TestJobSamePathDatumConcat`, `TestUnion*`, `TestJoin*`, `TestGroup*`,
`TestRapidPairingConformance`, and the datum-file-semantics conformance
tests.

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
4. Consume the delivery: spawn the consuming pipelines' jobs, then mark the
   delivery `delivered`.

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
- A completed `delivered` record is retained. A repeated finish or
  re-publication of that revision is refused or treated as already
  delivered; it cannot replay the downstream wave.

A suppressed delivery is a real, finished revision whose downstream wave is
not automatic (for example a manual or killed output, or statistics written
before the job's final state is known). It gets the same durable record but
is not fired by reconciliation; an explicit notify promotes and consumes
it, preserving the producer's trigger timing. Lock ordering is
`publicationOpenMu` first, then the per-output-repo lock, then the store
write mutex; the repo lock is released before post-publication work and
delivery consumption. No external database is involved.

Delivery records, job records, input bindings, manifests, and replay lineage
are authoritative identity. Recovery indexes/checkpoints and compacted
terminal delivery history added under A10 (`sandman-q9y.1.13`) are
rebuildable derived state: they must not alter those records, lose pending
work, or become the source for retarget/replay identity. See
`docs/adr/0001-input-binding-late-binding-replay.md`.

Enforced by: `TestPublicationCrashAfterHeadDeliversOnce`,
`TestPublicationCrashBeforeHeadLeavesNothing`,
`TestPublicationCrashHarnessStopsAtEveryBoundary`,
`TestFinishPublishedCommitIsIdempotent`,
`TestCommitRevisionProducerJournalsDelivery`,
`TestInterruptedDeliverySkipsAlreadySpawnedPipelines`,
`TestTerminalPublication`, and
`TestStatsProducerUsesSuppressedDelivery`.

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

Enforced by: `TestTransactionValidationParity`,
`TestTransactionAcceptedSpecsParity`, `TestTransactionUpdateParity`,
`TestTransactionRollbackLeavesNoSideEffects`,
`TestTransactionRollbackKeepsExistingSpecCommit`,
`TestTransactionRetryRecoversCrashedApply`,
`TestTransactionStagedPortConflict`,
`TestTransactionCrashApplyRecoversExactlyOnce`, and the transaction
conformance tests (`TestTransactionAtomicApply`,
`TestTransactionInvalidatedByExternalUpdate`,
`TestTxAbortLeavesNoSpecCommits`, `TestTxInspectList`).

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
7. Start terminal-job retention; scratch space is not authoritative.

An open commit left by a crash is not a finished revision: it is not on a
branch, owes no delivery, and must not be treated as published. A finished
record that was saved but never reached its branch (a crash between the
commit-record save and the ref advance) is likewise unreachable from branch
history; reconciliation drops its delivery because the commit is not on the
branch.

Enforced by: `TestPublicationCrashHarnessStopsAtEveryBoundary`,
`TestTransactionCrashApplyRecoversExactlyOnce`, `TestTriggerDurability*`
(including `TestTriggerDurabilityWriteFailureDoesNotDebit` and
`TestTriggerDurabilityFailedDeliveryRetainsPending`),
`TestPublicationCrash*`, `TestInterruptedDeliverySkipsAlreadySpawnedPipelines`,
and `TestMidFlightJobRecordedFailedOnRestart`.

Not promised: no automatic re-execution of jobs that were in flight at a
crash (they are recorded failed; a later input or explicit run is needed);
container work, logs, or scratch directories are not resumed or preserved
beyond the retention policy; external effects are not rolled back; there is
no repair for corrupted on-disk state or for an operator-deleted output
repository beyond the documented recreate-and-update path.

## 8. Intentionally not promised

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

## 9. Enforcement and CI

The fast gate in `.github/workflows/go.yml` runs the correctness regressions,
the sharded conformance suite, the race detector, and the platform jobs on
every push and pull request. It has no retries or `continue-on-error`.

Persistence write classification and the authoritative-write AST guard are
documented in `docs/persistence-classification.md`; the guard
(`TestPersistenceAuthoritativeWriteGuard`) runs in the root unit-test step
and fails on new unchecked authoritative persistence calls.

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
