# Historical execution reproduction fixtures (B1-B10)

This document maps every historical execution correctness finding **B1-B10** to its fixed
invariant, its permanent reproduction fixture in
`third_audit_fixtures_test.go`, and the deterministic fixture or evidence
used. The tests are in-process, fast, and deterministic; their names start
with `TestThirdAuditFixtureB1...` through `TestThirdAuditFixtureB10...` and
carry the finding and invariant directly in `go test` output.

The M5 cross-feature matrix and specialized deeper coverage for B1-B8 remain
in [`historical-execution-regressions.md`](historical-execution-regressions.md) and the
existing regression files listed there. The new fixture file provides one
compact permanent entry point per finding and closes the previously
documented B9/B10 fixture gap (bounded backfill metadata scaling and
persistent-state ownership).

## Commands

```sh
# CI regression target (root package plus package-local watch/cache tests):
make test-third-audit

# Only the consolidated B1-B10 fixture tests:
go test -count=1 -run '^TestThirdAuditFixture' .

# Equivalent broader root-package historical-execution run:
go test -count=1 -run '^TestThirdAudit' .
```

`make test-third-audit` runs
`CGO_ENABLED=0 go test -count=1 -timeout 5m -run '^TestThirdAudit' . ./internal/watch ./internal/cache`,
so the new fixture tests join the existing CI correctness target without
Makefile or workflow changes. Package-specific tests such as
`internal/stateinventory` registry/doc checks and `internal/backfill`
storage tests remain deeper coverage and are unchanged.

## Fixture mapping B1-B10

| Finding | Fixed behavior / invariant | Fixture test | Deterministic fixture and evidence |
| --- | --- | --- | --- |
| B1 | Replay cache is namespaced away from live dedup, persists across restart, and its version-aware execution identity refuses cross-version cache hits. | `TestThirdAuditFixtureB1ReplayVersionCacheIsolatesLiveDedupAndVersions` | Saves distinct live and replay `datumState` tables for the same pipeline; asserts distinct paths, live file bytes unchanged, post-restart reads preserved, same-identity cache hit works, reprocess bypasses, and a v2 identity key differs from v1 and misses the v1 cache entry. Deeper: `TestThirdAuditB1CrossFeatureReplayPipelineUpdate`, `TestReplayFullVersionedRegressionV1V2V3`, `TestReplayCacheNamespaceIsolatedAcrossRestart`. |
| B2 | Historical backfill never reads, clears, or writes the live external egress destination; its accepted policy disables egress and isolates the output branch. | `TestThirdAuditFixtureB2BackfillEgressNeverTouchesLiveDestination` | Configures a file-egress pipeline with a live egress sentinel, accepts a one-item historical backfill, asserts the persisted policy is valid historical with `EgressEnabled=false`, the isolated destination commit holds the expected output, the live output branch head is unchanged, and the egress directory snapshot is byte-identical. Deeper: `TestThirdAuditB2CrossFeatureBackfillEgressIsolation`, `TestHistoricalExecutionIsolatesEgressDownstreamStatsHealthAndDedup`. |
| B3 | Project apply is an idempotent server-owned deployment: a lost finish response leaves one coherent deployment discoverable by transaction id and idempotency key, and same-key retry creates no second repository or pipeline version. | `TestThirdAuditFixtureB3ProjectApplyLostResponseRecoversFinishedOutcome` | Real daemon HTTP server with a one-shot hijacked finish response after server-side commit; asserts the client classifies the lost response as ambiguous, outcome lookup by transaction id and key returns `finished`, input/output repos and pipeline v1 exist, and a same-key retry returns the same idempotent finished outcome with pipeline version still 1. Deeper: `TestThirdAuditB3CrossFeatureProjectApplyLostResponse`, `TestProjectApplyDeploymentIdempotencyHTTP`. |
| B4 | Multi-input historical backfills never turn an unresolved input side into a zero-datum success; missing pairing is rejected explicitly, and complete original cross inputs process the expected datum set. | `TestThirdAuditFixtureB4MultiInputBackfillRejectsMissingSideAndProcessesExpectedDatums` | Join pipeline with explicit policy and no non-selected side binding: asserts explicit rejection and zero persisted backfill records or jobs. Cross pipeline over two repos and two files per side with a seeded historical job: asserts both frozen bindings and `Processed == 4` (2 x 2 Cartesian product). Deeper: `TestThirdAuditB4CrossFeatureBackfillCrossJoinInputResolution`, `TestBackfillMultiInputOriginalCrossProcessesExpectedDatums`, `TestBackfillMultiInputExplicitJoinAndZeroDatumRejection`. |
| B5 | Backup/restore includes the chunked backfill record and preserves its state, items, progress, job identity, and output evidence. | `TestThirdAuditFixtureB5BackupPreservesBackfillExecutionProgress` | Saves a running backfill with success, running, and pending items (including output commit and job ids), takes a real backup archive, verifies it, asserts both the compact manifest file and chunked generation files are present, extracts it, and asserts the restored record is `reflect.DeepEqual` to the source with progress counts 1 success / 1 running / 1 pending. Deeper: `TestThirdAuditB5CrossFeatureBackfillBackupRestoreProgress`, `TestBackupRestoreBackfillRecords`, `TestBackupRestoreBackfillResumeNoDuplicateWork`. |
| B6 | Cancellation always converges (dispatching item with no durable job skips, pending items skip, terminal cancelled, no active items), and repeated restart/reconcile remains terminal without creating jobs. | `TestThirdAuditFixtureB6CancellingBackfillConvergesAcrossRestarts` | Saves a backfill with one dispatching item whose durable job is absent and one pending item; cancels and asserts terminal cancelled with 2 skipped, 0 running/pending, no ghost job, and no jobs. Runs three fresh-daemon `resumeBackfills` cycles and asserts each remains terminal with 2 skipped and zero jobs. Deeper: `TestThirdAuditB6CrossFeatureBackfillCancelRestartIdempotent`, `TestBackfillCancellingDispatchingWithoutDurableJobConvergesAcrossRestarts`. |
| B7 | Accepted backfills execute their frozen pipeline version, spec commit, image digest, transform, and bindings even after a live pipeline update and daemon restart. | `TestThirdAuditFixtureB7BackfillUsesFrozenVersionAfterUpdateAndRestart` | Freezes a v1 backfill plan and saves the record, updates the live pipeline to v2 with a different image and transform, restarts with a fresh daemon, resumes the backfill, and asserts the dispatched job carries v1 version, original spec commit, `alpine:3.21`, the v1 transform, and publishes `v1` to the isolated destination branch. Deeper: `TestThirdAuditB7CrossFeatureBackfillFrozenVersion`, `TestBackfillFreezesCompleteExecutionPlanAtAcceptance`, `TestBackfillRestartAfterPipelineUpdateUsesFrozenPlan`. |
| B8 | Failed-only replay carries only the original job's immutable per-datum outputs with complete execution identity validation, never mutable live dedup state; missing legacy evidence is reported explicitly. | `TestThirdAuditFixtureB8FailedOnlyReplayCarriesOnlyOriginalImmutableOutputs` | Builds an original job `DatumResults` entry with a complete v1 identity and immutable blob while live dedup holds different newer bytes for the same datum; asserts carry returns the original blob and source provenance (verified evidence, cleared output commit), rejects a wrong-version identity with an execution identity mismatch, and rejects a legacy job without `DatumResults` instead of reading live state. Deeper: `TestThirdAuditB8CrossFeatureReplayDedupPreservesHistoricalOutputs`, `TestReplayFailedOnlyCarriesOriginalImmutableOutputs`, `TestReplayFailedOnlyRejectsWrongVersionCarriedOutput`. |
| B9 | Backfill metadata stays bounded and chunked: the manifest and plan are item-count independent, immutable plan chunks are never rewritten by a progress update, and a single-item update rewrites only the compact manifest plus one bounded progress chunk. | `TestThirdAuditFixtureB9BackfillMetadataStaysBoundedInChunkedLayout` | Builds bounded synthetic layouts of 256 and 1024 items in the chunked schema-v2 store; asserts chunk size is `DefaultPlanChunkSize` (256) with 1 and 4 plan chunks, manifests are compact (<= 8 KiB) with <= 1 KiB growth, total layout is bounded (~1 KiB/item plus fixed overhead), and applying one item outcome changes exactly the manifest and one `progress/000003.json` file (all `/plan/` files untouched, changed bytes far below the full layout, updated item round-trips). Complements `BenchmarkBackfillScaling` without running a benchmark. |
| B10 | Persistent-state ownership is centrally declared and enforced: all required roots validate, undeclared roots are detected, backup inventory/exclusions follow the registry (no secrets or excluded rebuildable roots), and reset wipes declared roots while recreating repos. | `TestThirdAuditFixtureB10StateOwnershipRegistryGovernsBackupExclusionsAndReset` | Validates `internal/stateinventory`, checks every required daemon root is declared, seeds every registered root plus a per-job secret bind copy, asserts declared roots pass and a synthetic undeclared directory is flagged, runs a real backup and verifies the manifest state/excluded lists match `BackupRoots`/`BackupExclusions` with `backfills` and job records included while `secrets`, `replay-dedup`, `indexes`, `registry`, `peers`, and per-job secrets are absent (no secret material), then runs `reset()` and asserts every `ResetWipe` root is gone and `repos` is recreated. Deeper: `TestStateOwnershipRegistryGuard`, `TestStateOwnershipBackupUsesRegistry`, `TestStateOwnershipResetHonorsRegistry`, `internal/stateinventory` registry and doc-sync tests. |

## Boundaries

- Fixtures reproduce the fixed behavior through production seams in-process;
  they do not start containers, Kubernetes, or external services.
- B1, B8, B9, and B10 fixtures use lower-level production seams (cache
  namespace/identity helpers, carried-result validation, chunked backfill
  store/manifest operations, and the state registry plus real backup/reset)
  to stay fast and deterministic; the end-to-end equivalents remain in the
  specialized tests linked above.
- User transform commands can still perform arbitrary external writes that
  Sandman cannot sandbox; B2 covers Sandman-managed egress policy and
  destination isolation only.
- No measured latency or memory threshold is asserted by the fixture suite;
  B9 asserts structural bounds and benchmark budgets remain in
  [`benchmark-baselines.md`](benchmark-baselines.md) / `scripts/benchmark-budgets`.
