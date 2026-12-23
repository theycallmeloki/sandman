# Historical execution reproduction fixtures

This document maps each historical execution correctness invariant to
its fixed behavior, its permanent reproduction fixture in
`historical_execution_regression_test.go`, and the deterministic fixture or
evidence used. The tests are in-process, fast, and deterministic; each
behavior-named fixture carries its invariant directly in
`go test` output.

The cross-feature matrix and specialized deeper coverage remain
in [`historical-execution-regressions.md`](historical-execution-regressions.md) and the
existing regression files listed there. `historical_execution_regression_test.go`
provides one compact permanent entry point per behavior, including bounded
backfill metadata scaling and persistent-state ownership alongside the
earlier fixtures. The canonical invariant-to-test and qualification-gate index
is [`regression-coverage-map.md`](regression-coverage-map.md); this page
remains the detailed compact-fixture map.

## Commands

```sh
# CI regression target (root package plus package-local watch/cache tests):
make test-historical-execution

# Selected behavior fixtures can also be run directly, for example:
go test -count=1 -run '^(TestReplayVersionCacheIsolatesLiveDedupAndVersions|TestBackfillEgressNeverTouchesLiveDestination)$' .
```

`make test-historical-execution` runs the explicit bounded behavior-name
selector in `Makefile` over `. ./internal/watch ./internal/cache`, so the
fixture tests run in the CI correctness target and release qualification.
Package-specific tests such as `internal/stateinventory` registry/doc checks
and `internal/backfill` storage tests remain deeper coverage and are
unchanged.

## Fixture mapping

| Invariant | Fixed behavior / invariant | Fixture test | Deterministic fixture and evidence |
| --- | --- | --- | --- |
| Replay cache isolation | Replay cache is namespaced away from live dedup, persists across restart, and its version-aware execution identity refuses cross-version cache hits. | `TestReplayVersionCacheIsolatesLiveDedupAndVersions` | Saves distinct live and replay `datumState` tables for the same pipeline; asserts distinct paths, live file bytes unchanged, post-restart reads preserved, same-identity cache hit works, reprocess bypasses, and a v2 identity key differs from v1 and misses the v1 cache entry. Deeper: `TestReplayPipelineUpdateCrossFeature`, `TestReplayFullVersionedRegressionV1V2V3`, `TestReplayCacheNamespaceIsolatedAcrossRestart`. |
| Historical backfill egress isolation | Historical backfill never reads, clears, or writes the live external egress destination; its accepted policy disables egress and isolates the output branch. | `TestBackfillEgressNeverTouchesLiveDestination` | Configures a file-egress pipeline with a live egress sentinel, accepts a one-item historical backfill, asserts the persisted policy is valid historical with `EgressEnabled=false`, the isolated destination commit holds the expected output, the live output branch head is unchanged, and the egress directory snapshot is byte-identical. Deeper: `TestBackfillEgressIsolationCrossFeature`, `TestHistoricalExecutionIsolatesEgressDownstreamStatsHealthAndDedup`. |
| Project apply lost-response recovery | Project apply is an idempotent server-owned deployment: a lost finish response leaves one coherent deployment discoverable by transaction id and idempotency key, and same-key retry creates no second repository or pipeline version. | `TestProjectApplyLostResponseRecoversFinishedOutcome` | Real daemon HTTP server with a one-shot hijacked finish response after server-side commit; asserts the client classifies the lost response as ambiguous, outcome lookup by transaction id and key returns `finished`, input/output repos and pipeline v1 exist, and a same-key retry returns the same idempotent finished outcome with pipeline version still 1. Deeper: `TestProjectApplyLostResponseCrossFeature`, `TestProjectApplyDeploymentIdempotencyHTTP`. |
| Multi-input historical backfill input resolution | Multi-input historical backfills never turn an unresolved input side into a zero-datum success; missing pairing is rejected explicitly, and complete original cross inputs process the expected datum set. | `TestMultiInputBackfillRejectsMissingSideAndProcessesExpectedDatums` | Join pipeline with explicit policy and no non-selected side binding: asserts explicit rejection and zero persisted backfill records or jobs. Cross pipeline over two repos and two files per side with a seeded historical job: asserts both frozen bindings and `Processed == 4` (2 x 2 Cartesian product). Deeper: `TestBackfillCrossJoinInputResolutionCrossFeature`, `TestBackfillMultiInputOriginalCrossProcessesExpectedDatums`, `TestBackfillMultiInputExplicitJoinAndZeroDatumRejection`. |
| Backfill backup and restore | Backup/restore includes the chunked backfill record and preserves its state, items, progress, job identity, and output evidence. | `TestBackupPreservesBackfillExecutionProgress` | Saves a running backfill with success, running, and pending items (including output commit and job ids), takes a real backup archive, verifies it, asserts both the compact manifest file and chunked generation files are present, extracts it, and asserts the restored record is `reflect.DeepEqual` to the source with progress counts 1 success / 1 running / 1 pending. Deeper: `TestBackfillBackupRestoreProgressCrossFeature`, `TestBackupRestoreBackfillRecords`, `TestBackupRestoreBackfillResumeNoDuplicateWork`. |
| Backfill cancellation convergence | Cancellation always converges (dispatching item with no durable job skips, pending items skip, terminal cancelled, no active items), and repeated restart/reconcile remains terminal without creating jobs. | `TestCancellingBackfillConvergesAcrossRestarts` | Saves a backfill with one dispatching item whose durable job is absent and one pending item; cancels and asserts terminal cancelled with 2 skipped, 0 running/pending, no ghost job, and no jobs. Runs three fresh-daemon `resumeBackfills` cycles and asserts each remains terminal with 2 skipped and zero jobs. Deeper: `TestBackfillCancelRestartIdempotentCrossFeature`, `TestBackfillCancellingDispatchingWithoutDurableJobConvergesAcrossRestarts`. |
| Frozen execution plan for accepted backfills | Accepted backfills execute their frozen pipeline version, spec commit, image digest, transform, and bindings even after a live pipeline update and daemon restart. | `TestBackfillUsesFrozenVersionAfterUpdateAndRestart` | Freezes a v1 backfill plan and saves the record, updates the live pipeline to v2 with a different image and transform, restarts with a fresh daemon, resumes the backfill, and asserts the dispatched job carries v1 version, original spec commit, `alpine:3.21`, the v1 transform, and publishes `v1` to the isolated destination branch. Deeper: `TestBackfillFrozenVersionCrossFeature`, `TestBackfillFreezesCompleteExecutionPlanAtAcceptance`, `TestBackfillRestartAfterPipelineUpdateUsesFrozenPlan`. |
| Failed-only replay immutable output carrying | Failed-only replay carries only the original job's immutable per-datum outputs with complete execution identity validation, never mutable live dedup state; missing legacy evidence is reported explicitly. | `TestFailedOnlyReplayCarriesOnlyOriginalImmutableOutputs` | Builds an original job `DatumResults` entry with a complete v1 identity and immutable blob while live dedup holds different newer bytes for the same datum; asserts carry returns the original blob and source provenance (verified evidence, cleared output commit), rejects a wrong-version identity with an execution identity mismatch, and rejects a legacy job without `DatumResults` instead of reading live state. Deeper: `TestReplayDedupPreservesHistoricalOutputsCrossFeature`, `TestReplayFailedOnlyCarriesOriginalImmutableOutputs`, `TestReplayFailedOnlyRejectsWrongVersionCarriedOutput`. |
| Bounded backfill metadata layout | Backfill metadata stays bounded and chunked: the manifest and plan are item-count independent, immutable plan chunks are never rewritten by a progress update, and a single-item update rewrites only the compact manifest plus one bounded progress chunk. | `TestBackfillMetadataStaysBoundedInChunkedLayout` | Builds bounded synthetic layouts of 256 and 1024 items in the chunked schema-v2 store; asserts chunk size is `DefaultPlanChunkSize` (256) with 1 and 4 plan chunks, manifests are compact (<= 8 KiB) with <= 1 KiB growth, total layout is bounded (~1 KiB/item plus fixed overhead), and applying one item outcome changes exactly the manifest and one `progress/000003.json` file (all `/plan/` files untouched, changed bytes far below the full layout, updated item round-trips). Complements `BenchmarkBackfillScaling` without running a benchmark. |
| Persistent-state ownership | Persistent-state ownership is centrally declared and enforced: all required roots validate, undeclared roots are detected, backup inventory/exclusions follow the registry (no secrets or excluded rebuildable roots), and reset wipes declared roots while recreating repos. | `TestStateOwnershipRegistryGovernsBackupExclusionsAndReset` | Validates `internal/stateinventory`, checks every required daemon root is declared, seeds every registered root plus a per-job secret bind copy, asserts declared roots pass and a synthetic undeclared directory is flagged, runs a real backup and verifies the manifest state/excluded lists match `BackupRoots`/`BackupExclusions` with `backfills` and job records included while `secrets`, `replay-dedup`, `indexes`, `registry`, `peers`, and per-job secrets are absent (no secret material), then runs `reset()` and asserts every `ResetWipe` root is gone and `repos` is recreated. Deeper: `TestStateOwnershipRegistryGuard`, `TestStateOwnershipBackupUsesRegistry`, `TestStateOwnershipResetHonorsRegistry`, `internal/stateinventory` registry and doc-sync tests. |

## Boundaries

- Fixtures reproduce the fixed behavior through production seams in-process;
  they do not start containers, Kubernetes, or external services.
- Replay cache, failed-only replay, backfill metadata, and state-ownership fixtures use lower-level production seams (cache
  namespace/identity helpers, carried-result validation, chunked backfill
  store/manifest operations, and the state registry plus real backup/reset)
  to stay fast and deterministic; the end-to-end equivalents remain in the
  specialized tests linked above.
- User transform commands can still perform arbitrary external writes that
  Sandman cannot sandbox; the historical backfill egress fixture covers Sandman-managed egress policy and
  destination isolation only.
- No measured latency or memory threshold is asserted by the fixture suite;
  the bounded backfill metadata layout fixture asserts structural bounds and benchmark budgets remain in
  [`benchmark-baselines.md`](benchmark-baselines.md) / `scripts/benchmark-budgets`.
