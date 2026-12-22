# Durability, crash consistency, and recovery

Status: Stable — architecture contract for authoritative state writes,
journals, migrations, backups, resumable uploads, recovery indexes, and
crash recovery.

This document describes the durability architecture of the control plane:
what is authoritative, how writes become durable, how crash windows are
closed by recovery, and which recovery work is derived acceleration. The
normative behavioral contracts remain
[correctness-invariants.md](correctness-invariants.md), especially
[publication and delivery](correctness-invariants.md#5-publication-delivery-and-suppression),
[crash consistency and transactions](correctness-invariants.md#7-crash-consistency-transactions-migrations-and-resumable-uploads),
[recovery expectations and state ownership](correctness-invariants.md#9-recovery-expectations-bounded-indexes-and-state-ownership),
[backup and restore](correctness-invariants.md#10-backup-restore-and-semantic-verification),
and [producer disposition authority and retention](correctness-invariants.md#producer-disposition-authority-and-retention).

Related decisions and operator contracts:
[ADR 0017](../adr/0017-durable-publication-delivery-and-recovery.md)
(publication ledgers, recovery indexes, compaction),
[ADR 0018](../adr/0018-crash-consistent-metadata-and-recovery.md)
(atomic metadata, migrations, backups, resumable uploads),
[ADR 0001](../adr/0001-input-binding-late-binding-replay.md) (durable
bindings and manifests), [ADR 0021](../adr/0021-durable-producer-authority-and-evidence-retention.md)
(producer disposition durability and retention),
[ADR 0022](../adr/0022-quality-gated-outcomes-and-managed-output-disposition.md)
(managed output commit disposition), the generated
[state ownership registry](../operations/state-ownership.md),
[recovery indexes](../operations/recovery-indexes.md),
[migrations](../operations/migrations.md),
[backup](../operations/backup.md),
[upgrade and interrupted-migration recovery](../operations/upgrade-recovery.md),
and [storage retention](../operations/storage-retention.md).

## Guarantees

### One durable state directory and explicit authority

The filesystem state directory (`<state>/`) is the source of truth; there is
no external database, message broker, or separate coordinator. Every
top-level state entry is declared in the generated
[state ownership registry](../operations/state-ownership.md) with its owner,
authority class, backup/restore behavior, retention, reset, GC protection,
consistency checks, diagnostics, and schema/upgrade contract. The registry
drives backup inventory, restore extraction, reset, retention/GC, and storage
accounting; `TestStateOwnershipRegistryGuard` fails when an undeclared root
appears and `TestStateOwnershipDocInSync` fails when the document is stale.

Authoritative records are rewritten atomically: a same-directory temporary
file is written, synced, renamed over the destination, and the directory is
synced, so readers never observe a partially written record. Branch refs are
replaced atomically. Persistence calls are classified as authoritative,
rebuildable, or best-effort telemetry; an authoritative write must propagate
or durably record its error, and the AST guard
`TestPersistenceAuthoritativeWriteGuard` rejects new unchecked authoritative
writes. The historical call inventory is in
[persistence-classification.md](persistence-classification.md); the guard and
error-propagation tests, not the inventory, remain the current enforcement.

### Durable publication and delivery ledgers

Every revision producer follows one durable order:
fill/prepare the open commit (a failure leaves it open and creates no
delivery intent), persist a pending delivery intent keyed by `(repo, branch,
commit id)`, finish the commit (stamp provenance, save the commit record,
advance the branch ref under expected-head compare-and-swap), then consume
the delivery. A delivery record carries a durable per-subscriber ledger
(`pending`, `delivered`, `failed`, `skipped`) with attempts, job id, last
error, reason, and retry metadata. The downstream job record is persisted
before its subscriber is marked delivered; a delivery becomes delivered only
after every subscriber is delivered or explicitly skipped. Failed subscriber
persistence records `failed` and leaves the delivery unresolved while other
subscribers proceed. A repeated finish or publication of an already delivered
revision is refused or reported already delivered and cannot replay the wave.
A suppressed delivery has the same durable record but is not fired by
reconciliation until an explicit promotion/notify step. See
[publication, delivery, and suppression](correctness-invariants.md#5-publication-delivery-and-suppression).

Publication locks are ordered and scoped: per-commit lock first (when an open
commit is used), per-output-repository lock only when requested, per-branch
publication lock for every publication, and the store write mutex inside
store calls. Independent repositories, branches, and commits proceed
concurrently; publications of one branch serialize; concurrent publications
of one open commit have one winner. The locks are released before
post-publication hooks and delivery consumption, so synchronous re-entry into
the same branch cannot deadlock.

### Durable trigger accounting

Each size trigger owns one atomic version-2 ledger under `<state>/triggers/`
holding accumulated bytes, pending threshold-unit debits, and processed
source delivery identities keyed by `(repo, branch, commit id)`. The delta and
its replay acknowledgement commit in one atomic transition; a pending
threshold-unit journal is written before the ledger debit and removed only
after the deterministic trigger commit is published. A failed firing
restores its unit to the accumulator and retains the pending record; a write
failure reports an error and does not debit. Recovery recognizes an
already-published deterministic trigger commit without double-debiting or
double-publishing. The same commit retargeted to another watched branch is a
distinct delivery identity. Legacy bare/versionless ledgers and `.seen.json`
sidecars migrate once to version 2 and are removed. See
[trigger accounting and replay protection](correctness-invariants.md#6-trigger-accounting-and-replay-protection).

### Journaled metadata transactions

Metadata transactions stage pipeline creates and updates with the same
validation and planning path as direct operations. Staging, finish, and
abort share one per-transaction lifecycle lock; sequence allocation and the
atomic temp+sync+rename operation write happen under it. Finish validates and
conflict-checks every operation up front (including the pipeline version
recorded at staging, so an outside update invalidates the transaction) before
any side effect, then applies under a durable journal updated as each
operation lands. A failed or crashed apply rolls back in reverse order,
removing exactly the side repositories, pipelines, spec commits, and cron
tickers the attempt introduced and restoring prior records; rollback is
idempotent from the same journal, which is removed only after rollback
completes. A retried finish first rolls back any journal it finds and then
applies from the pre-apply state. At most one new job or commit per applied
pipeline is scheduled after finish, in topological order. A server-owned
deployment outcome is durable by transaction id or idempotency key; reuse of
a key for a different request is refused. See
[crash consistency and transactions](correctness-invariants.md#7-crash-consistency-transactions-migrations-and-resumable-uploads).

### Ordered, resumable schema migrations

Two files live under `<state>/metadata/`: `versions.json` is the
authoritative schema-version registry and `migration.json` is a non-
authoritative in-flight crash-recovery hint absent when no migration runs.
Every persisted metadata family has an explicit descriptor and current
version in [migrations.md](../operations/migrations.md#registered-families).
A family step writes the in-progress hint, rewrites affected records
atomically and idempotently, commits the new family version to the registry
(the recovery commit point), then removes the hint. Crash before the registry
commit replays the step; crash after the registry commit leaves a stale hint
that startup clears without rerunning; a corrupt hint is cleared and can
never skip a planned step. A migration error aborts startup with the journal
and last committed version preserved; the daemon does not serve partially
migrated state.

Refusals write nothing: unsupported registry format/version or malformed
JSON (`ErrCorruptRegistry`/`ErrNewerVersion`), unknown persisted family with
a positive version or a family version above this binary's supported version
(`ErrNewerVersion`), an older stored version with no contiguous registered
migration path (`ErrUnsupportedMigration`), and newer per-record schema
versions. Migrations preserve documented unknown raw fields and never rewrite
secret values. Historical evidence backfills (such as producer dispositions)
are explicit bounded cursor-driven operator passes, not synchronous startup
scans.

### Backups capture a consistent inventory and verify before publishing

A backup is a `tar.gz` archive ending in a versioned manifest (`sandman-backup`
version 1) that records captured state roots, excluded roots, and every
included regular file's archive path, byte size, and SHA-256. Inventory and
exclusions come from the state-ownership registry. Secrets (`secrets/` and
each `jobs/<id>/secrets` subtree), temporary `.tmp` files, and excluded
operator-managed or rebuildable roots are not archived; delivery indexes and
compacted tombstones are captured recursively with their root. Capture uses a
reference-before-target ordered barrier: metadata roots first using atomic
per-file reads, then the store-locked repositories/tags tree once under the
store write lock. A record captured after that barrier therefore references
commits, parent chains, refs, and blobs present in the same archive, while
commits landing afterwards appear only as benign extra/open revisions. The
store lock is held only for the repository/tag capture.

Verification (`sandman backup verify` and scheduled verification) is
read-only and checks format/version, complete state inventory, missing,
duplicate, unexpected, truncated, or corrupt entries, entry SHA-256 values,
and then semantic references. Semantic verification refuses dangling job,
repository, pipeline, delivery, transaction, backfill, promotion, assessment,
quality, quarantine, or disposition references with archive-relative paths
and references, never file contents; legitimate retention/deletion/compaction
allowances are explicit. A scheduled backup verifies the landed temporary
archive before atomic rename and publishes no artifact on failure.
`sandman backup restore-drill` verifies and safely extracts into a fresh
empty target, refusing traversal, absolute paths, links/devices, unsupported
tar types, a non-empty target, and invalid critical JSON; `--deep` runs the
read-only consistency check against extracted state.

Restore is an offline operator procedure: stop the daemon, verify the
archive, extract into the stopped state directory, start the current binary
so startup migrations and recovery run, then validate with health/doctor.
Restored state converges to the same recovered state as restarting from the
original directory across publication and transaction crash boundaries. See
[backup, restore, and semantic verification](correctness-invariants.md#10-backup-restore-and-semantic-verification)
and [backup.md](../operations/backup.md).

### Resumable upload completion

Each resumable upload session has a durable completion operation id
(`completionOpId`). Completion persists a prepared intent before moving
staged bytes into the content-addressed store or appending a commit record,
and the commit operation records the same id. The commit operation is the
authority for whether completion applied; session metadata is the
acknowledgement copied from it. Reconciliation classifies completion as
`never-applied`, `prepared`, `applied`, or `unacknowledged` and retries or
reports idempotently across restart, lost responses, crash after content move
before commit save, and crash after commit save before session
acknowledgement. Repeated complete never appends a second commit operation or
duplicate bytes. A verification mismatch fails `400`, commits nothing, and
removes staged files; after a persistence `500`, callers inspect and retry
the same session rather than creating a new one.

### Recovery order, derived acceleration, and terminal compaction

Startup recovery runs in a fixed order before serving new work: (1) mark
jobs that were queued or running when the prior process died as failed with
reason `daemon restarted mid-job`, retaining observed evidence, frozen
bindings, and replay lineage and never re-resolving inputs or recomputing a
manifest; (2) roll back any half-applied transaction journal; (3) respawn
spout and service pipelines from preserved marker/input state; (4) restart
persisted cron tickers; (5) reconcile pending size-trigger deliveries;
(6) reconcile commit deliveries over the unresolved set only, discarding
intents whose commit never reached its branch or is no longer on it and not
firing suppressed records; (7) start retention, delivery-history compaction,
and derived index maintenance. An open commit left by a crash is not a
finished revision and owes no delivery. Managed output commits with a durable
terminal non-publication outcome are converged idempotently (abandoned or
uploaded and retained); published and user commits are never touched.

Derived acceleration state never becomes authority:

- The unresolved-delivery index (`deliveries/.index/unresolved.json`,
  version 1) lists only active keys; active saves add the key before the
  record, terminal saves write the record before removing the key, and remove
  removes the record before the key. An index write failure invalidates the
  derived index. Missing, corrupt, wrong-version, or inconsistent files
  rebuild from authoritative live records and self-heal phantom keys.
- Terminal-delivery compaction writes a minimal acknowledgement tombstone
  under `.compacted/<key>.json` with the same key and terminal identity
  (minus subscriber retry ledger) before removing the live record. Only
  terminal records strictly before a nonzero cutoff and without pending or
  failed subscribers are selected; pending/delivering/retryable records are
  never compacted. Load and remove understand tombstones, so repeated
  notifications and trigger replays stay idempotent. Automatic delivery
  retention runs at startup and hourly under `SANDMAN_DELIVERY_RETENTION`
  (default `168h`, `0` disables).
- The orphan recovery checkpoint (`recovery/orphan-checkpoint.json`) is a
  derived snapshot of branch refs, written only after a completed scan.
  Missing/corrupt/wrong-version checkpoints trigger a full baseline scan;
  valid checkpoints permit incremental per-repository scans while always
  checking indexed incomplete-publication candidates. `recovery/orphans.json`
  remains the durable observation report.
- The rebuildable job index (`indexes/jobs.jsonl`) and reverse provenance
  index (`indexes/provenance.jsonl`) bound listing, metrics, lineage,
  provenance, and retention; write failures invalidate the index and never
  fail authoritative writes; missing/corrupt/wrong-version files rebuild.
- Trigger-ledger compaction prunes orphan debit markers and, above a
  1024-entry recent floor, processed identities whose source delivery is
  acknowledged `delivered` and not referenced by a pending trigger delivery.
  Unresolved or redeliverable identities are never dropped.

See [recovery-indexes.md](../operations/recovery-indexes.md) and
[ADR 0017](../adr/0017-durable-publication-delivery-and-recovery.md).

### Evidence retention and protected authority

Retention and garbage collection operate through the state-ownership
registry. Authoritative job records, manifests, per-datum evidence, protected
quality evidence mirrors, producer dispositions, assessments, promotion audit
manifests, pipeline version archives, and referenced blobs/artifacts are
protected from age pruning; only terminal-job scratch and logs are
age-pruned. GC collects only unreferenced object blobs after honoring refs,
open commits, tags, journals, pending deliveries, and commit records; an
unreadable disposition or authoritative record fails closed and defers blob
collection rather than deleting evidence. `sandman retention plan` is
read-only; apply requires explicit confirmation and protects active jobs, open
commits, pending/retryable deliveries, and authoritative evidence. Producer
disposition records are write-once at settlement/deletion-guard time and
survive job deletion, restart, retention, GC, backup, and restore; a restored
managed output commit without its disposition does not fabricate one. See
[producer disposition authority and retention](correctness-invariants.md#producer-disposition-authority-and-retention),
[storage retention](../operations/storage-retention.md), and
[state ownership](../operations/state-ownership.md).

## Boundaries and scope

In scope: authoritative state layout and atomic record/ref writes; persistence
classification and error propagation; publication delivery and trigger
ledgers; metadata transactions and deployment outcomes; schema registry and
migrations; backup capture, verification, restore-drill, and offline restore;
resumable upload completion reconciliation; startup recovery order; derived
recovery indexes, checkpoints, compaction tombstones, and rebuild; retention
and GC protection boundaries; managed-commit and producer-disposition
durability.

Adjacent authorities:

- Execution state transitions, cancellation, failure propagation, and
  historical isolation: [execution-lifecycle.md](execution-lifecycle.md).
- Provenance records, manifests, per-datum results, dispositions, and trace
  evidence: [provenance.md](provenance.md).
- Persisted/wire/backup compatibility and upgrade/rollback refusal:
  [compatibility.md](compatibility.md) and
  [migrations.md](../operations/migrations.md#rollback-and-downgrade-constraints).
- Secret isolation and trust boundaries:
  [authentication and trust boundary](../operations/authentication.md) and
  [ADR 0023](../adr/0023-private-network-trust-and-secret-isolation.md).
- Operator upgrade and incident procedures:
  [upgrade-recovery.md](../operations/upgrade-recovery.md) and
  [operations runbook](../operations/runbook-operations.md).

Persistence locks are in-process daemon locks over one state directory. There
is no distributed consensus, external transaction manager, or cross-daemon
coordination. Backups capture control-plane state only; containers, workers,
external object stores, and external transform effects are outside the
archive.

## Failure and recovery semantics

| Failure or crash window | Behavior | Recovery |
| --- | --- | --- |
| Authoritative write fails or is short/torn | Atomic temp+sync+rename prevents partial records; error propagates or is recorded as durable failure/retry; a failed write never publishes unrecorded state. | Retry through the operation/request contract; fix disk/permission conditions. Atomic rename does not protect against storage-media corruption. |
| Crash during publication before head advance | Commit is open/not observable; pending intent, if any, is discarded because the branch head never moved; no delivery. | Reconciliation drops the intent; retry publication from the open commit. |
| Crash after head advance before notification | Finished commit and pending intent are durable. | Startup reconciliation delivers each subscriber exactly once. |
| Crash during subscriber consumption | Delivery is `delivering`; durable job records carrying the delivery key are merged and already-spawned subscribers are skipped. | Reconciliation retries only unresolved/failed subscribers; no duplicate job. |
| Subscriber job persistence fails | Subscriber recorded `failed` with attempts/error while other subscribers proceed; delivery stays unresolved. | Reconciliation/restart/later consumption retries unresolved work; `nextAttemptAt` is metadata, not a separate durable timer. |
| Repeated finish/publication of delivered revision | Refused or reported already delivered; no wave replay. | Caller inspects delivered state; suppressed records require explicit notify/promotion. |
| Trigger ledger write failure, failed firing, or crash around debit/publish | Write failure does not debit; failed firing restores unit and retains pending; recovery recognizes already-published deterministic trigger commit. | Retry/recovery is idempotent; legacy sidecar removal ordering prevents duplicate replay entries. |
| Transaction crash or failed apply | Durable journal exists before side effects; rollback runs in reverse order and is idempotent from the same journal; a finished outcome wins over stale staging artifacts. | Restart the same binary; finish retry rolls back the journal then reapplies; abort rolls back and removes the transaction. Rollback failure keeps the journal for retry. |
| Migration crash, corrupt hint, or refusal | Crash before registry commit replays the idempotent step; stale hint after commit is cleared; corrupt hint cannot skip work; refusal writes nothing and aborts startup before serving. | Restart the same binary and let the runner reconcile; never delete/edit `versions.json`, `migration.json`, records, or run reset to bypass. Refusal requires matching/newer binary or verified pre-upgrade backup. |
| Backup capture/streaming/verification failure | Capture error aborts archive; scheduled path verifies temp archive before atomic rename and publishes no unverified artifact; verify rejects corrupt/missing/duplicate/truncated/inconsistent archives. | Fix underlying state/disk condition and take a fresh verified backup; preserve failed diagnostics rather than weakening the manifest. |
| Old/incompatible backup or restore | Current verification rejects old manifests lacking the current inventory explicitly; restore-drill rejects unsafe entries/non-empty targets/invalid critical records; restore preserves migration registry so older framework binaries refuse newer state. | Extract old state into a stopped directory and start current code through migrations where documented, or restore a verified pre-upgrade backup with the matching previous binary. |
| Resumable upload crash or lost response | Prepared intent and commit operation id make completion recoverable; repeated complete is idempotent; mismatch fails without commit and cleans staging. | Retry complete on the same session after a persistence error; reconcile prepared/unacknowledged sessions. |
| Derived index/checkpoint missing, corrupt, or stale | Rebuild deterministically from authoritative records; write failures invalidate the derived file; compaction writes tombstone before record removal and never selects unresolved work; orphan checkpoint writes only after completed scan. | Automatic rebuild on next read/startup or via retention/index maintenance; corrupt authoritative records still require explicit recovery. |
| Retention/GC attempted on protected or unreadable state | Protected roots/excluded scratch are respected; unreadable disposition/record fails closed and defers blob collection; retention plan is dry-run. | Repair/restore evidence; run explicit gated `retention apply --yes` or GC dry-run as needed. |
| Managed output commit left open across terminal rejection | Startup recovery converges from durable terminal outcome (`abandoned` or upload-and-retain) idempotently; published/user commits untouched. | Duplicate recovery passes are no-ops; fix underlying evidence/quality and rerun. |

Recovery is idempotent across repeated restarts and repeated reconciliation;
see [recovery expectations](correctness-invariants.md#9-recovery-expectations-bounded-indexes-and-state-ownership)
and [recovery-indexes.md](../operations/recovery-indexes.md).

## Enforcing tests

- Publication durability and subscriber ledgers:
  `TestPublicationCrashAfterHeadDeliversOnce`,
  `TestPublicationCrashBeforeHeadLeavesNothing`,
  `TestPublicationCrashHarnessStopsAtEveryBoundary`,
  `TestPublicationUnavailableJobDirLeavesDeliveryUnresolved`,
  `TestPublicationRestoreReconcileCreatesEachJobExactlyOnce`,
  `TestSubscriberLedgerPartialFailureRetryAndRestart`,
  `TestSubscriberLedgerOutcomes`,
  `TestInterruptedDeliverySkipsAlreadySpawnedPipelines`,
  `TestFinishPublishedCommitIsIdempotent`,
  `TestPublicationIndependentReposDoNotBlock`,
  `TestPublicationDifferentBranchesConcurrent`,
  `TestPublicationSameCommitRacesSafely`,
  `TestPublicationSameBranchSerialized`,
  `TestPublicationAfterPublishReentersSameBranch`.
- Triggers: `TestTriggerDurabilityMultipleUnitsAndSnapshotSemantics`,
  `TestTriggerDurabilityCrashAfterDebitBeforePublish`,
  `TestTriggerDurabilityCrashBeforeDebitPersisted`,
  `TestTriggerDurabilityCrashAfterPublishBeforeMark`,
  `TestTriggerDurabilityFailedDeliveryRetainsPending`,
  `TestTriggerDurabilityWriteFailureDoesNotDebit`,
  `TestTriggerLedgerFaultAtEveryStep`,
  `TestTriggerLedgerWriteFailuresVisible`,
  `TestTriggerLegacyLedgerMigration`,
  `TestTriggerLedgerCompactionRetainsUnresolved`,
  `TestTriggerCleanupNamingAllArtifacts`.
- Transactions: `TestTransactionConcurrentStagingUniqueOps`,
  `TestTransactionFinishRacingStagingLinearizable`,
  `TestTransactionAbortRacingStagingLinearizable`,
  `TestTransactionValidationParity`, `TestTransactionRollbackLeavesNoSideEffects`,
  `TestTransactionRollbackKeepsExistingSpecCommit`,
  `TestTransactionRetryRecoversCrashedApply`,
  `TestTransactionCrashApplyRecoversExactlyOnce`, `TestTransactionAtomicApply`,
  `TestTransactionInvalidatedByExternalUpdate`, `TestTxAbortLeavesNoSpecCommits`.
- Migrations: `TestInspectPlanAndDryRunDoNotWrite`,
  `TestApplyUpgradesLegacyRecordsThenNoOps`,
  `TestNewerAndUnsupportedStateRefused`,
  `TestInterruptedMigrationRecoveryForEveryFamily`,
  `TestBackfillMigrationCrashMidFamilyIsResumable`,
  `TestTriggerMigrationCrashBetweenLedgerAndSidecar`,
  `TestStaleJournalAfterRegistryCommitIsClearedWithoutRerun`,
  `TestCorruptJournalIsClearedAndCannotSkipMigration`,
  `TestMigrationRefusesNewerRecordSchema`,
  `TestNoTempFilesLeftAfterApplyAndFault`,
  `TestRegistrySchemaVersionsStable`,
  `TestPreviousReleaseStateFixturesLoadAndMigrate`,
  `TestSyntheticLegacyRecordsMigratePreservingFields`,
  `TestCurrentBackupPreservesMetadataRegistryAndLegacyVerifier`.
- Resumable uploads: `TestUploadCompletionPersistenceFailureFixture`,
  `TestUploadCompletionReconciliationOutcomes`,
  `TestUploadCompletionCrashWindowsAndCommitFinish`.
- Backups and restore: `TestBackupTarRoundTrip`,
  `TestBackupExcludesSecrets`, `TestBackupManifestIncludesRecoveryState`,
  `TestBackupVerifyDetectsCorruptAndMissingEntries`,
  `TestBackupRestoreRecoversInterruptedPublication`,
  `TestBackupRestoreBackfillRecords`,
  `TestBackupRestoreBackfillResumeNoDuplicateWork`,
  `TestBackupRestorePublicationCrashBoundariesConverge`,
  `TestBackupRestoreDurablePublicationIntentConverges`,
  `TestBackupRestoreTransactionCrashBoundariesConverge`,
  `TestBackupRestoreRoundTrip`,
  `TestBackupSemanticConsistencyDanglingJobOutputFixture`,
  `TestBackupSemanticConsistencyConcurrentJobFinishIsConsistent`,
  `TestBackupSemanticConsistencyCaptureReferenceSkewFaultsAreRefused`,
  `TestBackupSemanticConsistencyScheduleVerifiesSemanticInconsistency`,
  `TestSemanticVerifierValidatesDispositions`,
  `TestBackupConcurrentWritesRestoreProperty`,
  `TestBackupCaptureBarrierConcurrentWritesStayConsistent`,
  `TestBackupCaptureAllRootsDetectMissingOrCorruptEntries`,
  `TestBackupReverseReferenceOrderPreventsJobDeliverySkew`,
  `TestBackupRestoreDaemonStartupReconcileServeReplay`,
  `TestScheduledBackupArtifactPassesRestoreDrillAndVerify`,
  `TestRunDrillDeepValid`, `TestRunDrillDeepViolationAndSkipRecordCheck`,
  `TestCurrentBackupPreservesMetadataRegistryAndLegacyVerifier`.
- Recovery indexes, compaction, and state ownership:
  `TestUnresolvedIndexTracksActiveAndRebuilds`,
  `TestUnresolvedDropsPhantomIndexEntryAfterCrash`,
  `TestCompactTerminalRetentionBoundaryAndCrashSafe`,
  `TestPublicationIndexRebuildNoPendingLoss`,
  `TestPublicationCompactionPreservesUnresolvedAndIdempotency`,
  `TestPublicationJournalClearedForTerminalDelivery`,
  `TestOrphanCheckpointRebuildAndIndexedCandidates`,
  `TestDeliveryCompactionRetentionAndSafety`,
  `TestJobIndexRebuildOnMissingAndCorrupt`,
  `TestJobIndexWriteFailureKeepsAuthoritativeRecord`,
  `TestMetricsCountsUseIndexWithoutScanningJobs`,
  `TestHealthQueryDoesNotScanJobHistory`,
  `TestRetentionPlanDryRunAndGatedApply`,
  `TestStorageAccountingCategories`, `TestStorageAndRetentionAPI`,
  `TestStorageAttributionReconcilesAndAttributesOwners`,
  `TestGCPlanDryRunReachabilityAndNoSideEffects`,
  `TestRecoveryMetricsHealthyAndPopulated`,
  `TestStateOwnershipRegistryGuard`, `TestStateOwnershipDocInSync`,
  `TestStateOwnershipRegistryGovernsBackupExclusionsAndReset`,
  `TestStateOwnershipResetHonorsRegistry`,
  `TestStateOwnershipBackupUsesRegistry`,
  `TestStateOwnershipOperatorDocLinks`.
- Persistence guard and injected faults:
  `TestPersistenceAuthoritativeWriteGuard`,
  `TestPersistenceFaultUnavailableJobsDirRecoversAfterRestart`,
  `TestPersistenceFaultTransactionStagingWriteAndRename`,
  `TestPersistenceFaultTriggerLedgerWriteAndRename`,
  `TestPersistenceFaultMetadataReadFailure`,
  `TestPersistenceFaultBackupInterruptedAndShortWrites`,
  `TestPersistenceFaultBackupMetadataReadFailure`,
  `TestPersistenceFaultPartialWriteScratchIgnored`.
- Managed commits and dispositions:
  `TestManagedOutputCommitLifecycleStartupRecoveryAbandonsTerminalRejectedOpenCommit`,
  `TestManagedOutputCommitLifecycleManagedCommitRetainedPartialRecoveryUploadsStagedOutput`,
  `TestManagedOutputCommitLifecycleManagedCommitDiscardCleanupIsNonDestructive`,
  `TestRetentionPruningPreservesDispositionAndRejectsNonScratchDirs`,
  `TestProducerDispositionBackfillIdempotentAcrossRestart`,
  `TestProducerDispositionBackfillStartupBoundedAndResponsive`,
  `TestProducerDispositionRejectNewerSchemaAndMigrationFamily`,
  `TestProducerDispositionUnknownFailsClosed`.
- CI gates: `make test-backup-properties`, `make test-historical-execution`,
  `make test-lifecycle`, `make test-deep-check`, `make test-workflow-invariants`,
  `make qualify-consistency`, `make check-lifecycle-docs-policy`, and the
  `correctness` CI job in
  [correctness invariants enforcement](correctness-invariants.md#16-enforcement-and-ci).

## Compatibility expectations

- `metadata/versions.json` (format `sandman-metadata`, formatVersion 1) and
  per-record `schemaVersion` values are independent compatibility contracts.
  A newer registry format/version, unknown positive family, family version
  above this binary's supported version, missing contiguous migration path,
  or newer per-record schema is refused explicitly without rewriting state.
  Older stored versions load only through registered contiguous migration
  paths and preserve documented unknown fields; secret values are never
  rewritten.
- Current backups preserve the `sandman-backup` version-1 manifest format,
  include the current authoritative inventory and migration registry, and
  remain verifiable by legacy verifiers that accept every listed entry when
  the inventory is a superset. Older archives without a manifest or with an
  inventory predating newer roots fail current verification explicitly; their
  state files remain extractable into a stopped directory and load through
  current startup migration when safely handled. Restoring a current backup
  preserves `versions.json`, so older framework-aware binaries refuse it
  before serving (`ErrNewerVersion`).
- Safe rollback across a migration boundary restores a verified pre-upgrade
  backup into a stopped state directory and starts the previous binary; it is
  not an in-place downgrade. Pre-framework binaries do not understand the
  registry and are contract-limited downgrade targets (trigger ledger
  migration and removed `.seen.json` sidecars can lose old replay state).
  Backup-before-upgrade is mandatory. See
  [rollback and downgrade constraints](../operations/migrations.md#rollback-and-downgrade-constraints)
  and [compatibility.md](compatibility.md).
- Derived indexes, checkpoints, and compacted tombstones are rebuildable and
  add no authoritative migration requirement; missing/corrupt/wrong-version
  files are rebuilt deterministically. Input bindings, manifests, job
  outcomes, producer dispositions, trigger ledgers, and backfill records use
  documented legacy read paths and fail closed when required identity or
  evidence is absent. Persisted state paths, schema identifiers, and wire
  field names are compatibility surfaces; changing them requires a separate
  versioned change.

## Limitations

- Atomic temp+sync+rename prevents torn writes, not storage-media corruption
  or a failing disk rewriting committed bytes. There is no automatic repair
  of corrupt authoritative state; restore from a verified backup, a matching
  binary, or explicit remediation.
- Transactions are metadata transactions: they do not provide MVCC isolation,
  distributed transactions, or rollback of arbitrary external transform
  effects. Concurrent readers may observe intermediate applied operations
  while an apply is in progress, and there is no cross-daemon coordination.
- Restore is offline and point-in-time, not hot restore or transactional
  archive apply. Independent daemon-owned directories are not a single
  cross-directory snapshot; the store ref/commit/tag set is captured
  atomically under its write lock while metadata roots are captured with
  atomic per-file reads. Container/worker state, external object-store
  contents, secrets, and in-flight external transform effects are not
  recovered.
- Backups exclude secrets and operator-managed configuration (`peers`,
  scheduled archives); after restore, recreate secrets and static peers out of
  band. Backup verification checks archive integrity, inventory, checksums,
  and semantic references, not media corruption beyond checksums or absence
  of every concurrent cross-root mutation.
- Derived indexes, checkpoints, and compacted tombstones are never authority
  for delivery recovery, retarget/replay identity, input bindings, or
  manifests. Compaction permanently drops the per-subscriber retry ledger for
  old terminal records; unresolved/retryable work is never compacted. A
  missing/corrupt index or checkpoint incurs a full rebuild scan; setting
  `SANDMAN_DELIVERY_RETENTION=0` disables automatic delivery compaction.
- Migration refusal is not corruption; do not delete `metadata/`, edit
  `versions.json`/`migration.json`, delete records, or run reset to bypass a
  refusal. Pre-framework downgrade is contract-limited; restore a pre-upgrade
  backup. Historical disposition/evidence backfills are explicit bounded
  resumable passes, not synchronous startup work; legacy backfill records
  over size/item limits are refused explicitly.
- Resumable upload recovery covers daemon crash and persistence windows, not
  arbitrary network chunk corruption beyond offset/digest validation. Upload
  session metadata and parts are not backup state.
- Retention never prunes authoritative job records, pipeline records,
  assessment/disposition evidence, protection mirrors, or promotion audit
  manifests by scratch/log age; quality/evidence protection applies within
  its declared scope. Unreadable authoritative state or dispositions fail
  closed and defer GC rather than guessing reclaimability.
