# Publication recovery indexes, checkpoints, and terminal compaction

Status: Stable — current contract for publication recovery indexes, checkpoints,
and terminal compaction; authoritative delivery records remain the source of
truth.

This document describes the bounded-cost recovery state added for
`sandman-q9y.1.13` (A10), together with the related durable trigger ledger
compaction (A6/A8). Authoritative delivery records (including per-subscriber
ledgers), operation journals, commit records, trigger ledgers, and branch refs
remain the source of truth. Everything added here is either an authoritative
per-record acknowledgement tombstone or rebuildable derived state. The
normative guarantees and limits are in
[correctness-invariants.md](../architecture/correctness-invariants.md); input binding,
retarget, and replay identity rules are in
[adr/0001-input-binding-late-binding-replay.md](../adr/0001-input-binding-late-binding-replay.md).

## State layout

### Delivery journal (`<state>/deliveries/`)

| Path | Authority | Contents |
|---|---|---|
| `<key>.json` | authoritative | One delivery record per `(repo, branch, commit)` while unresolved or live-terminal. |
| `.index/unresolved.json` | derived, rebuildable | Versioned sorted key set of delivery records whose state is pending, delivering, or legacy-empty. Bounded by outstanding work, not total history. |
| `.compacted/<key>.json` | authoritative acknowledgement | Minimal terminal record (`delivered` or `suppressed`) produced by compaction after a caller-supplied safe retention cutoff. Drops the subscriber retry ledger while preserving key, repo/branch/commit identity, timestamps, and terminal state. |

`Store.Save`, `Store.Remove`, `Store.Unresolved`, `Store.All`,
`Store.Load`, and `Store.CompactTerminal` live in
`internal/publication/`. `Store.All` still returns every live and compacted
record for inspection; routine reconciliation uses `Store.Unresolved`.
`TestKeyIdentity`, `TestRecordTransitionsAreIdempotent`,
`TestRecordPromoteBeginComplete`, `TestStoreRoundTripAndFileNaming`,
`TestSubscriberLedgerOutcomes`, `TestStoreLoadsLegacyRecordAndPersistsSubscribers`,
and `TestClaimSetSingleOwner` (`internal/publication/publication_test.go`) pin
the pure record and subscriber-ledger semantics.

### Orphan recovery checkpoint (`<state>/recovery/orphan-checkpoint.json`)

A derived snapshot of every repository's branch refs (including the internal
`spec` repository) at the last completed orphan scan. It records no commit
history. `recovery/orphans.json` remains the durable observation report.

### Operation journals (`<state>/journal/`)

Unchanged: one JSON record per open multi-step operation, removed when the
terminal step is acknowledged. Because completed journals are deleted, the
directory scan in `reconcileOperationJournal` is already proportional to
open/incomplete recovery work, not history. Open publication records also name
incomplete commits for orphan detection.

## Crash-safety ordering and rebuild rules

Delivery writes never rely on the index for authority:

- **Active save (pending/delivering):** add the key to the index atomically
  first, then write the authoritative record atomically. A crash between the
  two leaves a harmless phantom key that reconciliation drops; the reverse
  order could lose a pending delivery.
- **Terminal save (delivered/suppressed):** write the authoritative terminal
  record first, then remove the key from the index. A crash between the two
  leaves a stale key that reconciliation verifies and prunes.
- **Remove:** remove the authoritative record first, then the index key. A
  crash leaves at most a stale key.
- **Index write failure:** the derived index is invalidated (removed) rather
  than trusted stale. The next reader rebuilds it from authoritative records.
- **Missing, corrupt, wrong-version, or inconsistent index:** `Unresolved`
  relists all authoritative live records, rebuilds `unresolved.json` with only
  active keys, and self-heals phantom entries. Rebuild is a one-time legacy/
  corruption cost; subsequent reconciliation reads only indexed pending keys.

`TestUnresolvedIndexTracksActiveAndRebuilds`,
`TestUnresolvedDropsPhantomIndexEntryAfterCrash`, and
`TestCompactTerminalRetentionBoundaryAndCrashSafe`
(`internal/publication/index_test.go`), plus
`TestPublicationIndexRebuildNoPendingLoss`,
`TestPublicationCompactionPreservesUnresolvedAndIdempotency`, and
`TestPublicationJournalClearedForTerminalDelivery`
(`recovery_index_test.go`), cover missing/corrupt/wrong-version indexes,
phantom entries, pending recovery after crash, terminal journal
acknowledgement, and crash-safe compaction boundaries.

### Terminal reconciliation and journal cleanup

`reconcileCommitDeliveries` processes only `Store.Unresolved()`. When the
publication operation journal is reconciled and the delivery record is already
terminal (`delivered` or `suppressed`), `reconcilePublicationOperation` clears
the operation journal directly. This closes the crash window after the
terminal record is saved (and leaves the unresolved index) but before the
journal is removed.

## Terminal-history compaction and M2 retention interface

`publication.Store.CompactTerminal(cutoff time.Time) (CompactionReport, error)`
is the safe compaction primitive for M2 retention (`sandman-q9y.2.11`):

- Only `delivered` and `suppressed` records may be selected.
- Records are selected only when their terminal timestamp (`FinishedAt`, then
  `CreatedAt`, then file mtime fallback) is strictly before `cutoff`; a zero
  cutoff is rejected.
- Pending/delivering records are never selected regardless of age, and their
  unresolved index entries are untouched.
- Compaction writes the compact tombstone atomically before removing the live
  record. A crash between those steps leaves both; `Load` prefers the live
  record and a retry is idempotent.
- `Load`/`Remove` understand compacted records, so repeated notifications or
  trigger replays stay idempotent through the acknowledgement tombstone.
- The report returns scanned, compacted, retained, reclaimed/tombstone bytes
  for retention accounting and dry-run planning.

M2 retention wiring (`.2.11`) runs a terminal-delivery sweep at startup and
hourly using `SANDMAN_DELIVERY_RETENTION` (default `168h`; `0` disables).
`CompactTerminal` also retains records with pending or failed subscriber
ledger entries, so unresolved/retryable work is never compacted.
`TestDeliveryCompactionRetentionAndSafety` (`delivery_retention_test.go`)
pins old delivered/suppressed compaction, protection of pending/delivering/
failed-subscriber/recent records, idempotence, zero-cutoff rejection, and the
`0` disable switch. The `sandman retention plan` dry-run and separately gated
`sandman retention apply --yes` surfaces use this cutoff; see
[storage-retention.md](storage-retention.md). The existing backup roots
already capture `deliveries/` recursively, including `.index` and
`.compacted`, so no backup inventory change is required.

## Trigger ledger accounting and compaction (A6/A8)

Size-trigger accounting has one authoritative version-2 ledger per trigger at
`<state>/triggers/<pipeline>-<pos>.json`, holding `accum`, pending debit ids,
and processed source publication-delivery identities (`repo`, `branch`,
`commit`). The delta and replay acknowledgement commit in one atomic ledger
transition; pending threshold-unit journals (`<pipeline>-<pos>.pending.<id>.json`)
are written before the ledger debit and removed only after the deterministic
trigger commit is published. Legacy bare-count/versionless ledgers and the old
bounded `.seen.json` replay window are migrated once and removed; processed
source delivery identities are no longer limited to a fixed recent window.
The same commit retargeted to a different watched branch has a distinct
delivery identity and is counted once per delivery.

Compaction runs as part of ledger transitions and is deliberately conservative:

- debit ids with no pending journal record are pruned because the pending
  record is authoritative for unresolved units;
- processed source identities are pruned only above a 1024-entry recent floor,
  and only when their publication delivery record is acknowledged `delivered`
  and no pending trigger delivery still references that source/delivery;
- unresolved, failed, suppressed, or pending-referenced identities are never
  dropped, and all ledger updates are serialized by the trigger-ledger lock.

`TestTriggerLedgerReplayAfterManyRevisions`,
`TestTriggerLedgerRecoveryBacklogOver64`, `TestTriggerLedgerFaultAtEveryStep`,
`TestTriggerLedgerFaultAfterEnsureDebit`, `TestTriggerLedgerFaultAfterRestore`,
`TestTriggerRestartBeforeAndAfterRetry`, `TestTriggerLedgerWriteFailuresVisible`,
`TestTriggerLegacyLedgerMigration`, `TestTriggerLedgerCompactionRetainsUnresolved`,
and `TestTriggerCleanupNamingAllArtifacts` (`trigger_ledger_durability_test.go`) pin
the ledger contract; `trigger_durability_test.go` covers crash boundaries
and failed-delivery/write-failure behavior, and
`TestPersistenceFaultTriggerLedgerWriteAndRename`
(`persistence_fault_suite_test.go`) injects filesystem faults.

## Incremental orphan detection

`reconcileOrphanCommits` now runs `reconcileOrphanCommitsIncremental`:

1. **Indexed incomplete-publication candidates are always checked** via the
   unresolved-delivery index and open publication operation journals: a
   finished commit that is not reachable from its branch head is surfaced
   without scanning history.
2. **No checkpoint (fresh/legacy/corrupt/missing):** run the full baseline
   scan (`store.OrphanFinishedCommits`) and write the ref checkpoint.
3. **Checkpoint present:** diff refs per repository:
   - unchanged refs: no commit scan;
   - append-only branch advance (old head is an ancestor of the new head): no
     commit scan, because no previously reachable commit became unreachable;
   - deleted/retargeted branch or newly appearing repository: scan only that
     repository's commits for finished unreachable records;
   - new branch: no scan (its chain is reachable by definition).
4. Write the new ref checkpoint only after the scan completes. A crash mid-scan
   leaves the old checkpoint so the next startup rescans safely.

`TestOrphanCheckpointRebuildAndIndexedCandidates`
(`recovery_index_test.go`) covers corrupt and missing checkpoint fallback,
branch deletion, branch retarget, and an incomplete publication crash with
unchanged refs. `recovery/orphans.json` remains the durable observation
report; `recovery/orphan-checkpoint.json` is only derived acceleration state
and is written after a completed scan.

## Benchmark results

Commands use `GOTOOLCHAIN=go1.26.5` and `-benchtime=1x`. The existing
`recovery_bench_test.go` harness was left unchanged; the focused indexed
benchmarks are in `recovery_index_bench_test.go`.

### 1M completed deliveries + 10 pending at startup

```sh
# Existing unindexed baseline (full fixture: 1M completed + 10 pending files)
SANDMAN_BENCH_MODE=full go test . -run '^$' \
  -bench '^BenchmarkPublicationRecovery$' -benchtime=1x -count=1

# Indexed steady state (same 1M completed + 10 pending records; .index names 10 keys)
tmp=$(mktemp -d /path/on/repo/fs)   # avoids small /tmp inode limit for 1M files
SANDMAN_BENCH_MODE=full SANDMAN_BENCH_TMPDIR="$tmp" go test . -run '^$' \
  -bench '^BenchmarkPublicationRecoveryIndexed$' -benchtime=1x -count=1
```

Measured on this workstation (AMD Ryzen Threadripper PRO 5955WX, 16 cores):

| Benchmark | Fixture | op_ms | op_alloc_mb | cost_usd @ $0.50/h |
|---|---|---:|---:|---:|
| `BenchmarkPublicationRecovery` (existing baseline) | 1,000,000 completed + 10 pending (unindexed, `/tmp` tmpfs) | 14,159 | 1,763 | 0.001967 |
| `BenchmarkPublicationRecoveryIndexed` (new) | 1,000,000 completed + 10 pending, valid index with 10 keys (repo filesystem) | 216.9 | 0.4062 | 0.0000301 |

The indexed path is ~65x lower wall time and ~4,300x lower allocation cost in
this run despite running on the slower repository filesystem; reconciliation
visits 10 pending records instead of reading 1,000,010 JSON records. The
smoke-mode comparison on the same tmpfs (`5,000` completed + `10` pending) is
71.52 ms / 8.962 MB alloc for the baseline vs 5.596 ms / 0.3725 MB alloc for
the indexed path.

### Orphan detection over 100 repositories x 1,000 commits

```sh
SANDMAN_BENCH_MODE=full go test . -run '^$' \
  -bench '^BenchmarkRepositoryStartup(Indexed)?$' -benchtime=1x -count=1
```

| Benchmark | Fixture | op_ms | op_alloc_mb | cost_usd @ $0.50/h |
|---|---|---:|---:|---:|
| `BenchmarkRepositoryStartup` (existing baseline) | 100 repositories, 100,000 commits | 1,547 | 178.3 | 0.0002149 |
| `BenchmarkRepositoryStartupIndexed` (new, warm checkpoint, unchanged refs) | 100 repositories, 100,000 commits | 2.791 | 0.3667 | 0.0000004 |

Warm-checkpoint orphan reconciliation is ~554x faster and ~486x smaller in
allocation than the full history scan at 100k commits.

## Integration note

`health.go`'s `collectPendingDeliveryHealth` uses
`d.unresolvedCommitDeliveries()`, so health queries are bounded by pending
state; pending trigger deliveries are read from their authoritative pending
journals. `TestHealthQueryDoesNotScanJobHistory` (`health_test.go`) pins the
bound. Runtime state constructs the existing `publication.Store`; startup hook
order is unchanged and backup includes the delivery directory recursively.

The same bounded-cost integration applies to the other operator surfaces:

- `GET /api/v1/metrics` emits recovery/delivery gauges from the same health
  snapshot; see [metrics.md](metrics.md) and
  `TestRecoveryMetricsHealthyAndPopulated` (`metrics_recovery_test.go`).
- `sandman storage`, `retention plan`, `retention apply --yes`, and
  `sandman gc --dry-run` account for pending/terminal deliveries, scratch,
  logs, and reachable blobs without rebuilding derived indexes; see
  [storage-retention.md](storage-retention.md), `TestStorageAccountingCategories`,
  `TestRetentionPlanDryRunAndGatedApply`, `TestStorageAndRetentionAPI`
  (`storage_retention_test.go`), `TestStorageAttributionReconcilesAndAttributesOwners`
  (`storage_attribution_test.go`), and `TestGCPlanDryRunReachabilityAndNoSideEffects`
  (`gc_plan_test.go`).
- The rebuildable job index (`<state>/indexes/jobs.jsonl`) bounds job listing,
  metrics counts, and retention sweeps; see
  [log-retention.md](log-retention.md) and `TestJobIndexRebuildOnMissingAndCorrupt`,
  `TestJobIndexWriteFailureKeepsAuthoritativeRecord`, and
  `TestMetricsCountsUseIndexWithoutScanningJobs` (`job_index_query_test.go`).
- The durable reverse provenance index (`<state>/indexes/provenance.jsonl`,
  `sandman.provenance.index v1` with `projectionVersion` and
  `classifierRulesVersion`) projects every producing job, commit record,
  assessment, quality evidence, artifact manifest, and pipeline-version
  reference keyed by `(repo, commit)`. Authoritative writes update it
  best-effort after the durable job/quality/artifact/commit event; index
  failures invalidate the derived file and never fail authoritative writes.
  Missing, torn, checksum-corrupt, wrong-format/version, or externally
  modified files are rebuilt deterministically from authoritative records,
  and point lookups verify bounded evidence digests and re-project stale
  entries (including explicit gaps for missing/unreadable evidence). The
  query surface is `GET /api/v1/repos/{repo}/commits/{commit}/provenance`,
  `GET /api/v1/provenance/status`, and `POST /api/v1/provenance/rebuild`
  (full rebuild; derived maintenance only). Legacy/pre-index state needs no
  authoritative migration: the `indexes` metadata family stays at baseline
  and the projection backfills on first lookup or observer. See
  [ADR 0010](../adr/0010-reverse-provenance-index.md),
  `internal/provenance`, `provenance_index.go`, and
  `TestProvenanceIndexWritesOnTerminalPublicationAndQualityChanges`,
  `TestProvenanceIndexRestartRebuildAndLegacyBackfill`,
  `TestProvenanceIndexCorruptionRecovery`, and
  `TestProvenanceLookupRepairsStaleEvidenceAndTracksDeletion`. Promotion
  plan/rollback and dataset-quality producer lookup resolves membership from
  this index for the selected revision (verified/re-projected in memory for
  read-only reads) instead of scanning historical job directories; see
  `TestPromotionPlanProvenanceUsesIndexWithoutHistoricalJobScan`,
  `TestPromotionProvenanceIndexedMatchesReconstruction`,
  `TestPromotionProvenanceVerifiesFreshnessAndRepairsCorruptIndex`, and
  `TestPromotionProvenanceIndexUnavailableReturnsExplicitError`
  (`promotion_provenance_index_test.go`).
 - Dataset query surfaces use the same bounded indexes: trace and lineage
   resolve producers from the output-commit/job index (with an explicit
   sorted-directory fallback only when the durable index is missing or the
   job directory changed), impact resolves pipeline consumers from the
   in-memory pipeline-input dependency index and affected jobs from the job
   index's pipeline-active and input-commit posting lists, and job compare /
   manifest references resolve output commits from the output/job index. See
   `TestDatasetLineageTraceUseIndexesWithoutHistoricalJobScan`,
   `TestDatasetImpactUsesPrerequisiteIndexesAndMatchesReconstruction`,
   `TestJobCompareResolveUsesIndexesWithoutHistoricalJobScan`, and
   `TestJobIndexInputAndActiveBucketsMatchFilteredScan`
   (`query_index_optimization_test.go`).
- Bounded index/query workloads are measured by `BenchmarkIndexQuery`
  (100k jobs, 10k revisions, 100-stage DAG, 1,000 consumers, 1M compare
  entries) with explicit smoke/full sizes, zero-scan/zero-rebuild invariants,
  and smoke/full/qualification budget profiles; measured results and limits
  are in [benchmarks.md](../contributing/benchmarks.md#indexquery-benchmark-fixtures).
- Backups capture the derived indexes/checkpoints and compacted tombstones
  recursively with the authoritative roots; verification and restore never
  use an index as authority for identity, replay, or delivery recovery.
