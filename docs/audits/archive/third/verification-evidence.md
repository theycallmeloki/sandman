# Historical execution verification and evidence index

> [!NOTE]
> Archived engineering record (frozen history). This point-in-time verification
> evidence was originally `docs/historical-execution-verification.md`; it is not
> current product or operator documentation and must not be used as the
> authority for current behavior. See the [archive index](../README.md).

This document is the verification and evidence index for historical
execution correctness. It maps findings `B1`-`B10`, the cross-feature
regression matrix, benchmark evidence, compatibility coverage,
design/ADR/runbook references, and explicit limitations to reproducible
commands and repository evidence. Scope limits and deferred work are recorded
in [`historical-execution-scope-and-deferrals.md`](scope-and-deferrals.md);
the operator acceptance procedure is in
[`historical-execution-acceptance.md`](acceptance.md).

## Provenance and evidence classes

- **Reviewed commit:** `807038a` (`chore(release): pin worker-v0.3.21`).
- **Comparison base:** `4063e29` (`chore(release): pin worker-v0.3.9`).
- **Evidence baseline tree:** `main` at `42b3fb4` (release pin `v0.3.29`,
  tag `ef8345d`). Implementation milestones are listed in
  [`historical-execution-scope-and-deferrals.md`](scope-and-deferrals.md).
- **Permanent fixture map:** [`historical-execution-fixtures.md`](../../../contributing/historical-execution-fixtures.md)
  is the consolidated `B1`-`B10` reproduction fixture index. The M5
  cross-feature and `B1`-`B8` fixture details remain normative in
  [`historical-execution-regressions.md`](../../../contributing/historical-execution-regressions.md).

Evidence labels used below:

| Label | Meaning |
| --- | --- |
| **test** | Deterministic executable test/fixture exists in the tree and is wired into a documented target or CI step. This documentation pass did not re-run the full suites; the listed command reproduces the check. |
| **measured** | Measurement artifacts and numbers recorded in repository docs/JSONL with the stated environment and caveats. Not re-run during this documentation pass. |
| **contract** | Normative design/invariant/runbook documentation; not a runtime measurement. |
| **deferred** | Not run or not qualified; recorded as an explicit limitation/deferral rather than a pass. |

## Verification commands at a glance

The bounded audit/correctness targets run in the `correctness` job of
[`.github/workflows/go.yml`](../../../../.github/workflows/go.yml):

```sh
# Historical-execution reproductions and cross-feature matrix
make test-third-audit
# Equivalent direct invocation:
CGO_ENABLED=0 go test -count=1 -timeout 5m -run '^TestThirdAudit' . ./internal/watch ./internal/cache

# Deterministic lifecycle models and seeded property campaigns
make test-lifecycle

# Compatibility outcome matrix and contract tests (docs/compatibility.md)
make test-compatibility
# equivalent direct invocation:
go test -count=1 -run '^TestCompatibilityMatrix' .

# B1-B10 consolidated permanent fixtures only
go test -count=1 -run '^TestThirdAuditFixture' .

# Bounded deterministic release qualification gates
make release-qualify

# Previous-release state/backup fixtures (root package)
go test -count=1 -run '^(TestMigrationFixtureProvenanceAndDirectories|TestPreviousReleaseStateFixturesLoadAndMigrate|TestSyntheticLegacyRecordsMigratePreservingFields|TestPreviousReleaseBackupFixturesHaveExplicitLimitations|TestCurrentBackupPreservesMetadataRegistryAndLegacyVerifier)$' .

# Migration framework and interrupted-upgrade tests
go test -count=1 ./internal/migrations

# B9 chunked backfill metadata and legacy migration tests
go test -count=1 -run '^(TestBackfillChunked.*|TestBackfillLegacyRecordMigrationAtomicIdempotentAndRecovery|TestBackfillSchemaMigrationLegacyRecords)$' .

# B10 state ownership registry, lifecycle wiring, and docs guards
go test -count=1 ./internal/stateinventory
go test -count=1 -run '^(TestStateOwnershipRegistryGuard|TestStateOwnershipBackupUsesRegistry|TestStateOwnershipResetHonorsRegistry|TestStateOwnershipOperatorDocLinks)$' .

# Benchmark budget validation and bounded smoke benchmark gate
make benchmark-budgets
make benchmark-smoke
# equivalent direct invocation:
scripts/benchmarks.sh --mode smoke --metrics /tmp/sandman-smoke.jsonl
scripts/check-benchmark-budgets \
  --config scripts/benchmark-budgets/smoke.yaml \
  --metrics /tmp/sandman-smoke.jsonl

# Full qualification metrics are opt-in (routine release-check runs bounded
# gates and validates budget configs only, not full benchmarks)
SANDMAN_BENCH_QUALIFY_METRICS=/path/to/full-metrics.jsonl \
  scripts/release-check.sh <version> --no-build

# Rolling-upgrade stub proof and k8s hook unit test (no cluster required)
scripts/rolling-upgrade-smoke.sh
scripts/rollout-rollback-drill.sh
node --test deploy/k8s/test/sync.test.js

# Live-cluster rollback/roll-forward drill (maintenance window; pause ArgoCD
# automated sync/selfHeal while git main still pins the newer image)
scripts/rollout-worker.sh 0.3.28 --yes --skip-push
scripts/rollout-worker.sh 0.3.29 --yes --skip-push
```

`make test-lifecycle`, the smoke benchmark step, `make test-third-audit`, and
`make release-qualify` are bounded/in-process or tmpfs-based; they are not a
substitute for the full benchmark suite or docker conformance suite. The
deterministic gate wiring is documented in
[`release-qualification.md`](../../../contributing/release-qualification.md). The test-environment
staged rollout/rollback drill was executed against stub infrastructure and is
recorded in [`rollout-rollback-drill.md`](../../../contributing/rollout-rollback-drill.md); the
live-cluster drill was executed on 2026-12-19 against the three active
Kubernetes workers (mixed v0.3.28/current v0.3.29 fleet, then roll-forward to
v0.3.29). `talos-koo-1jr` remains NotReady and excluded (see
[`historical-execution-scope-and-deferrals.md`](scope-and-deferrals.md)).

## Historical execution correctness evidence (`B1`-`B10`)

Full primary/deeper test mappings for `B1`-`B8` and the 12 cross-feature
interactions are in
[`historical-execution-regressions.md`](../../../contributing/historical-execution-regressions.md). The table below
is the complete `B1`-`B10` index; `B9` and `B10` are M6 platform-lifecycle
findings and are not duplicated in the M5 cross-feature suite.

| Finding | Defect and resolved behavior | Executable evidence (label) | Design / invariant / runbook |
| --- | --- | --- | --- |
| B1 | Replay used live pipeline-version cache/dedup and could carry mutable outputs. Resolution: replay executes the recorded pipeline version/transform/image identity under isolated `replay-dedup` namespaces, with version-aware equivalence keys (`pipelineVersion`, `specCommit`, transform hash, `imageDigest`, `execConfigHash`) and immutable original output carry rules. Permanent fixture `TestThirdAuditFixtureB1ReplayVersionCacheIsolatesLiveDedupAndVersions`; consolidated M5 fixture `TestThirdAuditB1CrossFeatureReplayPipelineUpdate`; deeper `TestReplayFullVersionedRegressionV1V2V3`, `TestReplayCacheNamespaceIsolatedAcrossRestart`, `TestExecutionIdentityCacheEquivalenceKeyContract` (**test**; `make test-third-audit`). | [reproduce-replay.md](../../../guides/reproduce-replay.md), [ADR 0001](../../../adr/0001-input-binding-late-binding-replay.md), [ADR 0002](../../../adr/0002-immutable-execution-plan.md), [correctness-invariants.md](../../../architecture/correctness-invariants.md) sections 2, 7, 10 |
| B2 | Historical backfill/replay mutated live egress, statistics, dedup, downstream, and pipeline health. Resolution: explicit persisted `SideEffectPolicy` with historical defaults disables/isolates every Sandman-managed live side effect; validation rejects mismatches at dispatch/settlement. Permanent fixture `TestThirdAuditFixtureB2BackfillEgressNeverTouchesLiveDestination`; consolidated M5 fixture `TestThirdAuditB2CrossFeatureBackfillEgressIsolation`; deeper `TestHistoricalExecutionIsolatesEgressDownstreamStatsHealthAndDedup`, `TestHistoricalFailureDoesNotMutateLivePipelineState`, `TestBackfillStartPersistsHistoricalPolicyAndWarning`, `TestBackfillDispatchRejectsPolicyMismatchStructured`, `TestSideEffectPolicyConstructorsValidateAndRoundTrip` (**test**; `make test-third-audit`). | [reproduce-replay.md](../../../guides/reproduce-replay.md), [backfill.md](../../../guides/backfill.md), [ADR 0002](../../../adr/0002-immutable-execution-plan.md), [correctness-invariants.md](../../../architecture/correctness-invariants.md) section 2 |
| B3 | Project apply could delete repositories after an ambiguous/lost response. Resolution: idempotent server-owned deployment transaction with persistent idempotency key, request fingerprint, durable terminal outcomes, definite-rejection rollback, and discovery by key/transaction id. Permanent fixture `TestThirdAuditFixtureB3ProjectApplyLostResponseRecoversFinishedOutcome`; consolidated M5 fixture `TestThirdAuditB3CrossFeatureProjectApplyLostResponse`; deeper `TestProjectApplyDeploymentIdempotencyHTTP`, `internal/project` `TestApplyDeploymentEOF*`, `TestApplyDeploymentDefiniteRejectionRollsBack`, `TestApplyDeploymentRejectsKeyReuseForDifferentRequest` (**test**; `make test-third-audit`, `go test ./internal/project`). | [project-definition.md](../../../guides/project-definition.md), [runbook-operations.md](../../../operations/runbook-operations.md), [json-contracts.md](../../../reference/json-contracts.md), [correctness-invariants.md](../../../architecture/correctness-invariants.md) section 6 |
| B4 | Multi-input historical backfills could silently process zero datums. Resolution: original/explicit complete leaf bindings resolved at plan/acceptance, unresolved pairing rejected, recursive leaves aligned with dispatch, expected cross/join/union datums executed. Permanent fixture `TestThirdAuditFixtureB4MultiInputBackfillRejectsMissingSideAndProcessesExpectedDatums`; consolidated M5 fixture `TestThirdAuditB4CrossFeatureBackfillCrossJoinInputResolution`; deeper `TestBackfillMultiInputOriginalCrossProcessesExpectedDatums`, `TestBackfillMultiInputExplicitJoinAndZeroDatumRejection`, `TestBackfillMultiInputOriginalUnionAndNestedInputs`, `internal/backfill` `TestPlanOriginal*`, `TestPlanExplicitInputBindingsValidation`, `TestPlanNestedInputBindingsMatchExecutionLeaves` (**test**; `make test-third-audit`). | [backfill.md](../../../guides/backfill.md), [ADR 0002](../../../adr/0002-immutable-execution-plan.md), [correctness-invariants.md](../../../architecture/correctness-invariants.md) section 2 |
| B5 | Backups omitted backfill state/progress. Resolution: `backfills` root included in archive/verify/restore with active, completed, and cancelled progress preserved without duplicate work. Permanent fixture `TestThirdAuditFixtureB5BackupPreservesBackfillExecutionProgress`; consolidated M5 fixture `TestThirdAuditB5CrossFeatureBackfillBackupRestoreProgress`; deeper `TestBackupRestoreBackfillRecords`, `TestBackupRestoreBackfillResumeNoDuplicateWork`, `TestBackupManifestIncludesRecoveryState` (**test**; `make test-third-audit`, backup tests). | [backup.md](../../../operations/backup.md), [state-ownership.md](../../../operations/state-ownership.md), [runbook-operations.md](../../../operations/runbook-operations.md), [correctness-invariants.md](../../../architecture/correctness-invariants.md) section 7/A3 |
| B6 | Cancelling backfills could remain stuck in `dispatching` without a durable job. Resolution: cancellation always converges (running settles, pending skips, terminal cancelled), repeated restart/reconcile is idempotent including missing durable jobs, and every non-terminal state has a progress invariant. Permanent fixture `TestThirdAuditFixtureB6CancellingBackfillConvergesAcrossRestarts`; consolidated M5 fixture `TestThirdAuditB6CrossFeatureBackfillCancelRestartIdempotent`; deeper `TestBackfillCancellingDispatchingWithoutDurableJobConvergesAcrossRestarts`, `TestBackfillCancelWaitsForRunningJobAndSkipsMissingDurableJob`, `TestBackfillNonterminalItemStatesProgressInvariant` (**test**; `make test-third-audit`). | [backfill.md](../../../guides/backfill.md), [lifecycle-models.md](../../../architecture/lifecycle-models.md), [correctness-invariants.md](../../../architecture/correctness-invariants.md) section 7 |
| B7 | Backfill dispatch could drift with later pipeline updates/restarts. Resolution: complete execution plan (pipeline version, spec commit, image digest, bindings, policy, resources) frozen at acceptance and validated at dispatch; legacy records migrate explicitly. Permanent fixture `TestThirdAuditFixtureB7BackfillUsesFrozenVersionAfterUpdateAndRestart`; consolidated M5 fixture `TestThirdAuditB7CrossFeatureBackfillFrozenVersion`; deeper `TestBackfillFreezesCompleteExecutionPlanAtAcceptance`, `TestBackfillMidPipelineUpdateRunsFrozenPlan`, `TestBackfillRestartAfterPipelineUpdateUsesFrozenPlan`, `TestBackfillSchemaMigrationLegacyRecords` (**test**; `make test-third-audit`). | [backfill.md](../../../guides/backfill.md), [ADR 0002](../../../adr/0002-immutable-execution-plan.md), [migrations.md](../../../operations/migrations.md) |
| B8 | Failed-only replay carried outputs from mutable live dedup. Resolution: terminal job records/manifests persist immutable per-datum `datumResults` with output refs and execution identity; failed-only replay carries only original immutable outputs, verifies identity, and reports unreplayable evidence explicitly. Permanent fixture `TestThirdAuditFixtureB8FailedOnlyReplayCarriesOnlyOriginalImmutableOutputs`; consolidated M5 fixture `TestThirdAuditB8CrossFeatureReplayDedupPreservesHistoricalOutputs`; deeper `TestReplayFailedOnlyCarriesOriginalImmutableOutputs`, `TestReplayFailedOnlyCrossVersionPreservesOriginalSuccessesAfterReload`, `TestReplayFailedOnlyRejectsWrongVersionCarriedOutput`, `TestJobManifestDatumResultsImmutableAndRestart`, `TestDatumAPIExposesImmutableJobOutputRefs` (**test**; `make test-third-audit`). | [reproduce-replay.md](../../../guides/reproduce-replay.md), [ADR 0001](../../../adr/0001-input-binding-late-binding-replay.md), [artifacts-cli.md](../../../guides/artifacts-cli.md) |
| B9 | Legacy single-record backfill metadata was O(N) per transition and quadratic over a full lifecycle. Resolution: compact manifest, immutable plan chunks, and bounded 256-item mutable progress chunks; legacy files migrate atomically/idempotently. Permanent fixture `TestThirdAuditFixtureB9BackfillMetadataStaysBoundedInChunkedLayout`; existing tests `TestBackfillLegacyRecordMigrationAtomicIdempotentAndRecovery`, `TestBackfillChunkedCrashRecoveryNoDuplicateDispatch`, `TestBackfillChunkedConcurrentProgressUpdates`, `TestBackfillChunkedCancellationConvergesAndRestores` (**test**; `make test-third-audit` plus targeted command above; fixture map in [historical-execution-fixtures.md](../../../contributing/historical-execution-fixtures.md)). Measured evidence: `BenchmarkBackfillScaling` in [benchmarks.md](../../../contributing/benchmarks.md#backfill-record-metadata-scaling-m6-b9) and [benchmark-baselines.md](../../../contributing/benchmark-baselines.md) (**measured**, with caveats below). | [backfill.md](../../../guides/backfill.md) execution contract, [state-ownership.md](../../../operations/state-ownership.md), [benchmarks.md](../../../contributing/benchmarks.md), [benchmark-baselines.md](../../../contributing/benchmark-baselines.md) |
| B10 | Persistent state locations had inconsistent/undocumented ownership, backup, retention, reset, and GC rules. Resolution: `internal/stateinventory` registry schema v1 drives backup/restore/reset/retention/GC/storage accounting; generated [state-ownership.md](../../../operations/state-ownership.md) is kept in sync; a CI guard rejects undeclared roots. Permanent fixture `TestThirdAuditFixtureB10StateOwnershipRegistryGovernsBackupExclusionsAndReset`; existing tests `TestRegistryValidatesAndStatelessDeterministic`, `TestRegistryCoversEveryStateLocation`, `TestSecretsExplicitlyExcluded`, `TestBackupInventoryAndExclusions`, `TestRetentionAndGCModesAreComplete`, `TestResetDeclarationsAndIgnoredPaths`, `TestStateOwnershipDocInSync` (`internal/stateinventory`), plus root `TestStateOwnershipRegistryGuard`, `TestStateOwnershipBackupUsesRegistry`, `TestStateOwnershipResetHonorsRegistry`, `TestStateOwnershipOperatorDocLinks` (**test**; `make test-third-audit` plus targeted commands above; fixture map in [historical-execution-fixtures.md](../../../contributing/historical-execution-fixtures.md)). | [state-ownership.md](../../../operations/state-ownership.md), [migrations.md](../../../operations/migrations.md), [backup.md](../../../operations/backup.md), [storage-retention.md](../../../operations/storage-retention.md), [recovery-indexes.md](../../../operations/recovery-indexes.md) |

### Cross-feature regression matrix (M5)

The 12 required historical-execution interactions and exact invariant
statements are maintained in
[`historical-execution-regressions.md`](../../../contributing/historical-execution-regressions.md#cross-feature-matrix-12-interactions).
Consolidated fixtures in `third_audit_cross_feature_test.go`:

| # | Interaction | Consolidated fixture |
| --- | --- | --- |
| 1 | replay x pipeline update | `TestThirdAuditB1CrossFeatureReplayPipelineUpdate` |
| 2 | replay x dedup | `TestThirdAuditB8CrossFeatureReplayDedupPreservesHistoricalOutputs` |
| 3 | backfill x egress | `TestThirdAuditB2CrossFeatureBackfillEgressIsolation` |
| 4 | backfill x cross/join | `TestThirdAuditB4CrossFeatureBackfillCrossJoinInputResolution` |
| 5 | backfill x backup | `TestThirdAuditB5CrossFeatureBackfillBackupRestoreProgress` |
| 6 | backfill x cancellation x restart | `TestThirdAuditB6CrossFeatureBackfillCancelRestartIdempotent` |
| 7 | project apply x lost response | `TestThirdAuditB3CrossFeatureProjectApplyLostResponse` |
| 8 | retention x replay | `TestThirdAuditCrossFeatureRetentionReplay` |
| 9 | worker cache x revision change | `TestThirdAuditCrossFeatureCacheRevisionIdentity`, `internal/cache` `TestThirdAuditRevisionChangeNeverServesStaleBytes` |
| 10 | watch x simultaneous writers | `internal/watch` `TestThirdAuditWatchSimultaneousWritersConverge` |
| 11 | branch promotion x downstream delivery | `TestThirdAuditCrossFeaturePromotionDelivery` |
| 12 | GC x manifests | `TestThirdAuditCrossFeatureGCManifestsEvidenceRetention` |

`B2`, `B4`-`B9` and cross-feature behavior are also modeled by the
deterministic lifecycle runner in `internal/lifecycle` (`make test-lifecycle`;
see [lifecycle-models.md](../../../architecture/lifecycle-models.md)). The permanent `B1`-`B10` fixture map is
[`historical-execution-fixtures.md`](../../../contributing/historical-execution-fixtures.md); its
`TestThirdAuditFixture*` tests are picked up by the existing
`make test-third-audit` `^TestThirdAudit` prefix in the CI `correctness`
job.

## Benchmark evidence and limitations

Canonical measurement records:

- [`benchmark-baselines.md`](../../../contributing/benchmark-baselines.md) - M6 large-scale measured
  baselines (2026-12-17) with raw JSONL under `testdata/benchmarks/`.
- [`benchmarks.md`](../../../contributing/benchmarks.md) - benchmark matrix, B9 backfill scaling,
  large-scale qualification scenarios, optimization passes, and budget
  policy.
- `scripts/benchmark-budgets/smoke.yaml` and
  `scripts/benchmark-budgets/full.yaml` - machine-readable budget configs
  checked by `scripts/check-benchmark-budgets`; CI runs the smoke suite and
  smoke budgets, while full metrics are evaluated only when
  `SANDMAN_BENCH_QUALIFY_METRICS` is supplied.
- `testdata/benchmarks/*.jsonl` - captured metric sessions listed with
  commands and provenance in
  [`benchmark-baselines.md`](../../../contributing/benchmark-baselines.md#raw-artifacts).
- `testdata/benchmarks/history/` and `scripts/benchmark-history.sh` - M9
  release-over-release benchmark baseline history, comparison, and report
  tooling (provenance-bearing entries copied from captured JSONL; no network
  or benchmark execution).

### Recorded measurements and status

| Evidence | Recorded result | Evidence label / caveat |
| --- | --- | --- |
| Smoke benchmark suite (`scripts/benchmarks.sh --mode smoke --metrics testdata/benchmarks/smoke-73b557c.jsonl`) | `PASS`, `ok sandman 7.660s`, 35 JSONL records on 2026-12-17 | **measured** on reference host; single combined process so `peak_rss_mb` is process-wide; CI runs the smoke suite and budget checker as a correctness step. |
| B9 backfill metadata scaling (legacy vs chunked, 100k items, tmpfs) | Post-change layout 47.89 MB / 394 files; 100k single-item `update_item_write` 3.17 ms / 0.615 MB vs legacy 2,908 ms / 1,196 MB; projected full lifecycle at 100k ~6.1 min vs legacy ~79.6 h | **measured** for per-operation medians (`-count=3`) and 3-update sample; full lifecycle at 100k is **extrapolated** from 3 updates. Fixture is one running backfill on tmpfs; ext4, job spawning, full-record API materialization, and backup/restore are excluded. `docs/benchmarks.md` records the pre/post detail. |
| Full-scale scenarios (100k job lookup, 1M delivery recovery, 100k backfill planning, 32/64/128 publishers, 10 GiB worker transfer, 100k directory ingestion, 100 dashboard clients, backup under load, cold startup) | Recorded in [benchmark-baselines.md](../../../contributing/benchmark-baselines.md) | **measured** single-sample runs on `miladyos-r42` with a near-full ext4 (~11-12 GiB free); near-full disk distorts file creation/writeback numbers. 1M delivery recovery emitted verified metrics but cleanup exceeded wrapper timeout, so no final PASS line was captured. |
| Optimization pass evidence (100k/500k tmpfs) | Recorded before/after tables in [benchmarks.md](../../../contributing/benchmarks.md) and [benchmark-baselines.md](../../../contributing/benchmark-baselines.md) | **measured** on tmpfs with one-shot samples; full 1M ext4 re-measurement was not run. |
| Streaming transfer target (50 GiB file / 8 GiB worker) | Scaled 1 GiB materialization benchmark: 2,498 ms, 409.86 MB/s, ~16.08 MB total allocations, 0.5625 MiB `VmHWM` delta | **measured** scaled fixture only; **not** a 50 GiB qualification. No enforced 8 GiB cgroup, no container transform, no real-disk 50 GiB fixture. See [streaming-transfer.md](../../../contributing/streaming-transfer.md). |
| `RetentionSweep` 1,000,000 terminal dirs | NOT MEASURED; 100k override on tmpfs measured (7,713.21 ms, 116.94 MB peak RSS, pruned 100,000) | **measured** override only; full 1M target is **deferred/unrun**. Do not cite the 100k override as a full result. |

Explicit benchmark limitations and deferrals:

- **No clean-runner full re-baseline yet.** Full-profile budgets in
  `scripts/benchmark-budgets/full.yaml` are initial generous ceilings derived
  from near-full ext4 single-sample runs; re-baseline on a clean idle
  qualification runner (multiple samples, sufficient free space/inodes)
  before tightening tolerances.
- **Unrun full cases.** `RetentionSweep` at 1,000,000 terminal directories
  remains unmeasured (full-config rule is optional and checks invariants
  only). `TriggerRecovery` full sizes remain optional/advisory per the budget
  config caveat. `BenchmarkResolveView100kHistory` is not in the tree; the
  nightly workflow emits a notice until it lands (`sandman-wcb.9.3`).
  Release-over-release history entries under `testdata/benchmarks/history/`
  record the captured M6 baseline; they do not create new full-run
  measurements, and any comparison against a new capture is still opt-in.
- **Unrun 50 GiB streaming qualification.** The full 50 GiB / 8 GiB cgroup
  streaming run has not been performed; only the scaled materialization
  benchmark above exists. Full qualification requires a 50 GiB fixture on a
  real local filesystem, enforced 8 GiB container limit, container cgroup
  peak readback, and an actual streaming transform container (see
  [streaming-transfer.md](../../../contributing/streaming-transfer.md)).
- **B9 projection.** The 100k full backfill lifecycle number is extrapolated
  from 3 measured updates; only per-operation medians and the 100k sample are
  measured. Disk writes are O(N x chunk) in tests/design, not a full 100k
  lifecycle measurement on ext4.
- **Measurement caveats.** Single `-benchtime=1x` samples are not
  distributions; `peak_rss_mb` is process-wide `VmHWM` (shared process in
  combined smoke/sub-benchmark runs); `disk_write_bytes` can lag or read 0 on
  tmpfs; worker transfer 10 GiB uses the legacy JSON/base64 in-process
  loopback path without container execution or worker-disk materialization;
  directory ingestion uses an in-memory remote; dashboard excludes browser
  rendering; backup under load uses direct store writers and a counted
  archive stream. Budget configs validate on every release check, but full
  benchmark execution is deliberately opt-in.
- **Not re-run in this documentation pass.** The numbers above are recorded
  repository evidence, not newly executed measurements.

## Compatibility matrix

The canonical matrix is [`compatibility.md`](../../../reference/compatibility.md); its automated
outcome fixture is `testdata/compatibility/expected-outcomes.json` with
`pass`, `fail`, and `unsupported` cases executed by
`TestCompatibilityMatrixExpectedOutcomes`. Migration procedures and rollback
constraints are in [`migrations.md`](../../../operations/migrations.md), and fixture construction
provenance is in `testdata/migrations/provenance.json`. Compatibility
evidence is **contract-tested** using recorded request/response/record shapes
and previous-release state/backup fixtures; no old-release binaries are
retained and no executable old-binary compatibility is claimed.

| Combination | Status | Evidence (label) | Command |
| --- | --- | --- | --- |
| Old CLI -> new daemon: text protocol and pre-existing HTTP endpoints/bodies | Supported (contract-tested) | `TestCompatibilityMatrixOldCLITextHandshakeWithCurrentDaemon`, `TestCompatibilityMatrixOldCLIHTTPEndpointsAndBodiesAcceptedByCurrentDaemon` (**test**) | `make test-compatibility` (`go test -count=1 -run '^TestCompatibilityMatrix' .`) |
| New CLI -> old daemon: version/job/manifest decoding; absent endpoints fail clearly with 404 | Supported for existing calls; explicit 404 for newer endpoints (contract-tested) | `TestCompatibilityMatrixNewCLIAgainstOldDaemonCapabilities`, `TestCompatibilityMatrixExpectedOutcomes` (**test**) | Same command |
| Old/new worker wire payloads, mixed host registration, worker token | Supported for documented additive fields; token-enforcing daemon rejects legacy worker without header with 401+WWW-Authenticate (contract-tested) | `TestCompatibilityMatrixMixedWorkerDaemonWireContracts`, `TestCompatibilityMatrixMixedHostRegistrationAndWorkerToken`, `TestCompatibilityMatrixWorkerTokenIsAdditiveHeader` (**test**) | Same command |
| Worker/daemon capability and version negotiation | Supported with explicit 426 refusal on unsupported protocol/major skew and warnings on supported skew | `TestHostRegistrationLegacyAndCurrentCapabilities`, `TestHostRegistrationRefusesUnsupportedProtocolAndMajorVersion`, `TestCapabilitiesEndpointAdvertisesProtocolAndFeatures` (**test**; see [capabilities.md](../../../reference/capabilities.md)) | `go test -count=1 -run '^(TestHostRegistration|TestCapabilitiesEndpoint)' .` |
| Persisted state fixtures v0.3.9, v0.3.18, v0.3.21 -> current loaders | Loads after startup migrations; v0.3.9 legacy bindings path, v0.3.21 backfill v1->v2; newer record schema refused explicitly | `TestMigrationFixtureProvenanceAndDirectories`, `TestPreviousReleaseStateFixturesLoadAndMigrate`, `TestSyntheticLegacyRecordsMigratePreservingFields`; `internal/migrations` `TestMigrationRefusesNewerRecordSchema` and crash/idempotency tests (**test**) | Root fixture command above; `go test -count=1 ./internal/migrations` |
| Old backups -> current `backup verify` | v0.3.9 unversioned backup rejected as missing manifest; v0.3.18/v0.3.21 v1 backups rejected explicitly for incomplete state inventory (missing `backfills`/`metadata`), while fixture manifests pass their own release verifier | `TestPreviousReleaseBackupFixturesHaveExplicitLimitations` (**test**) | Root fixture command above |
| v0.3.9/v0.3.18/v0.3.21 backup extraction -> current startup | Supported (contract-tested); restore is manual offline extraction with startup migrations | Same test plus `TestPreviousReleaseStateFixturesLoadAndMigrate` (**test**) | Root fixture command above |
| Current backup -> current verifier / v0.3.21 legacy verifier | Current backup preserves `metadata/versions.json` and full inventory; legacy v0.3.21 verifier logic accepts superset archive | `TestCurrentBackupPreservesMetadataRegistryAndLegacyVerifier` (**test**) | Root fixture command above |
| Current backup -> v0.3.9 / restored current backup -> older framework binary | Contract-limited/unavailable (v0.3.9 has no manifest verifier; older framework refuses newer metadata registry with `ErrNewerVersion`) | `TestCompatibilityMatrixExpectedOutcomes` (`unsupported`+`fail` cases), `TestNewerAndUnsupportedStateRefused`, `TestCurrentBackupPreservesMetadataRegistryAndLegacyVerifier` (**test**) and [compatibility.md](../../../reference/compatibility.md) | `make test-compatibility`; `go test -count=1 ./internal/migrations`; root fixture command |
| Rollback / downgrade | Restore a verified pre-upgrade backup; in-place downgrade across framework releases refused; pre-framework downgrade unsupported/contract-limited and may lose new semantics (notably v0.3.9 trigger replay state) | `TestCompatibilityMatrixExpectedOutcomes` (`fail`/`unsupported` rollback cases) + **contract**; see [migrations.md](../../../operations/migrations.md#rollback-and-downgrade-constraints) and [upgrade-recovery.md](../../../operations/upgrade-recovery.md) | [runbook procedure](../../../operations/upgrade-recovery.md) |

Compatibility limitations:

- The harness uses reconstructed tagged-release fixtures and contract tests,
  not running old binaries or live operator state (`testdata/migrations/provenance.json`).
- v0.3.9 backups cannot be verified by current `backup verify`; use manual
  extraction plus startup migration. v0.3.18/v0.3.21 archives fail current
  verify on the state inventory; use the matching release binary or accept
  the documented inventory limitation before extraction.
- Backups exclude secrets and operator-managed `peers`; restore them
  separately.
- In-place downgrade to pre-framework releases is not refused by those
  binaries; restore a pre-upgrade backup, especially before crossing the
  trigger ledger v2 migration or any future irreversible migration.

## Design, ADR, and runbook links

ADRs:

- [ADR 0001 - Input binding, retarget identity, replay, manifest preservation](../../../adr/0001-input-binding-late-binding-replay.md)
- [ADR 0002 - Immutable execution plan and mode defaults](../../../adr/0002-immutable-execution-plan.md)
- [ADR 0003 - Project workflow UX for init, dev, and deployment contexts](../../../adr/0003-project-workflow-ux.md)
- [ADR 0004 - Dataset promotion: plan, apply, rollback, and audit](../../../adr/0004-dataset-promotion.md)
- [ADR 0005 - Python SDK package, API surface, auth/config, typed errors](../../../adr/0005-python-sdk.md)
- [ADR 0006 - Deterministic data-aware worker placement scoring](../../../adr/0006-worker-placement-scoring.md)

Design and contract documents:

- Data/execution: [reproduce-replay.md](../../../guides/reproduce-replay.md),
  [backfill.md](../../../guides/backfill.md), [artifacts-cli.md](../../../guides/artifacts-cli.md),
  [project-definition.md](../../../guides/project-definition.md),
  [promotion.md](../../../guides/promotion.md), [quality-gates.md](../../../reference/quality-gates.md),
  [dataset-analysis.md](../../../guides/dataset-analysis.md),
  [dataset-analysis-contracts.md](../../../reference/dataset-analysis-contracts.md),
  [trace.md](../../../guides/trace.md), [streaming-transfer.md](../../../contributing/streaming-transfer.md),
  [worker-cache.md](../../../reference/worker-cache.md), [worker-placement.md](../../../operations/worker-placement.md),
  [capabilities.md](../../../reference/capabilities.md), [sdk.md](../../../guides/sdk.md),
  [local-workflows.md](../../../getting-started/local-workflows.md), [quickstart.md](../../../getting-started/quickstart.md),
  [workflows.md](../../../guides/workflows.md).
- State/recovery/compatibility: [state-ownership.md](../../../operations/state-ownership.md),
  [migrations.md](../../../operations/migrations.md), [compatibility.md](../../../reference/compatibility.md),
  [recovery-indexes.md](../../../operations/recovery-indexes.md),
  [storage-retention.md](../../../operations/storage-retention.md),
  [persistence-classification.md](../../../architecture/persistence-classification.md),
  [log-retention.md](../../../operations/log-retention.md), [lifecycle-models.md](../../../architecture/lifecycle-models.md),
  [correctness-invariants.md](../../../architecture/correctness-invariants.md),
  [security/sandman-threat-model.md](../../../concepts/sandman-threat-model.md),
  [security/public-private-boundary.md](../../../contributing/public-private-boundary.md).
- Operations/runbooks: [runbook-operations.md](../../../operations/runbook-operations.md),
  [runbook-alerts.md](../../../operations/runbook-alerts.md), [backup.md](../../../operations/backup.md),
  [upgrade-recovery.md](../../../operations/upgrade-recovery.md),
  [worker-draining.md](../../../operations/worker-draining.md),
  [rolling-upgrades.md](../../../operations/rolling-upgrades.md),
  [quotas.md](../../../operations/quotas.md), [disk-pressure.md](../../../operations/disk-pressure.md),
  [capacity-planning.md](../../../operations/capacity-planning.md),
  [notifications.md](../../../reference/notifications.md), [deadlines.md](../../../reference/deadlines.md),
  [shutdown.md](../../../operations/shutdown.md), [metrics.md](../../../operations/metrics.md),
  [json-contracts.md](../../../reference/json-contracts.md),
  [test-environment.md](../../../contributing/test-environment.md).
- Qualification/testing: [release-qualification.md](../../../contributing/release-qualification.md),
  [test-environment.md](../../../contributing/test-environment.md).
- Benchmarks: [benchmarks.md](../../../contributing/benchmarks.md),
  [benchmark-baselines.md](../../../contributing/benchmark-baselines.md).

## Post-implementation recheck (M9 `.5.11`)

Recheck performed 2026-12-19 on the M9 integration tree based on `42b3fb4`
(clean working tree before M9 changes; release `v0.3.29` deployed). All
commands below were run locally with `SANDMAN_ADDR`/`SANDMAN_AUTH_*` unset and
`GOTOOLCHAIN=go1.26.5`; no production or Kubernetes resources were changed.

| Check | Command | Observed result |
| --- | --- | --- |
| Integrated qualification gates | `make release-qualify` | PASS (lifecycle/state docs policy, historical-execution fixtures/cross-feature, lifecycle 32 seeds, JSON contracts, architecture boundary, compatibility matrix, benchmark-history self-test, budget config validation) |
| Bounded smoke benchmark | `make benchmark-smoke` | PASS (`checks=305 passed=305 warnings=0 failures=0`) |
| Test-environment rollout/rollback drill | `make rollout-rollback-drill` | PASS (`upgrade elapsed_ms=223`, `rollback elapsed_ms=216`, compatibility probe passed) |
| Live-cluster rollout/rollback drill | `scripts/rollout-worker.sh 0.3.28 --yes --skip-push` then `... 0.3.29 ...` with ArgoCD auto-sync paused and restored | PASS on three active K8s workers: rollback 189,990 ms, roll-forward 302,166 ms; mixed legacy v0.3.28 + current v0.3.29 fleet compatible; final 5 hosts v0.3.29; `talos-koo-1jr` NotReady excluded |
| Targeted race detector | `go test -race -count=1 -timeout 90s -run '^(TestThirdAuditFixture\|TestCompatibilityMatrix\|TestStateOwnershipOperatorDocLinks)' .` | PASS (`ok sandman`) |
| Static checks | `go vet ./...`; `golangci-lint run ./...` | PASS (`0 issues`) |
| Release qualification pin/version mode | `scripts/release-check.sh 0.3.29 --no-build` | PASS (pin, lifecycle docs static gates, deterministic gates, budget config validation) |
| Public secret scan | `scripts/secret-scan.sh --tree` | PASS (`no leaks found`) |
| M9 document relative links | link check over all new M9 docs | PASS (0 broken links) |

A follow-up CI-exposed flake was fixed after the initial recheck:
`TestBackfillExecuteRevisionsDestinationProvenanceAndIsolation` asserted a
specific destination-head content while running two single-pipeline items at
`MaxConcurrency: 2`; concurrent spawns can enter the per-pipeline gate in
scheduling order, so the test now uses `MaxConcurrency: 1` (stress run 30x
passed). The dedicated gated-runner test retains concurrent bound coverage.

The live-cluster rollout/rollback drill was subsequently executed on the three
active Kubernetes workers; `talos-koo-1jr` remains NotReady/SchedulingDisabled
and is excluded from live-cluster qualification pending operator-approved node
recovery. Limitations remaining: koo node recovery/worker qualification; daemon
in-place downgrade across migration boundaries remains unsupported (restore a
pre-upgrade backup); full benchmark re-baselines and the 50 GiB streaming
qualification remain unrun. The live drill reported stale-hook-pin timing and
legacy-registration findings and prompted the corresponding rollout-script
fixes; the stub drill remains documented in
[rollout-rollback-drill.md](../../../contributing/rollout-rollback-drill.md). See also
[historical-execution-scope-and-deferrals.md](scope-and-deferrals.md).

## Explicit limitations and caveats

1. **Evidence index, not a production certification.** This document maps
   repository tests, recorded measurements, and contracts. It does not claim
   a fresh full-suite run or a live acceptance run. The test-environment drill
   used deterministic stub infrastructure; the separate live-cluster rollout
   drill was executed on the three active K8s workers, while
   `talos-koo-1jr` remains NotReady and excluded (see
   [historical-execution-scope-and-deferrals.md](scope-and-deferrals.md) and
   [rollout-rollback-drill.md](../../../contributing/rollout-rollback-drill.md)).
2. **Transform external writes are not sandboxed.** Historical side-effect
   isolation covers output branches, egress, stats, dedup, downstream, and
   pipeline state/health managed by Sandman. User transform commands may
   still write external files, networks, or services; operators must review
   transform safety before replay/backfill
   ([reproduce-replay.md](../../../guides/reproduce-replay.md#transform-external-writes-warning)).
3. **Legacy evidence limitations.** Failed-only replay of legacy job records
   without durable `datumResults`/identity evidence reports carried datums as
   unreplayable rather than reading live dedup state or guessing. Legacy
   backup archives have the explicit verification limitations above.
4. **Historical input policies.** `original` and `explicit` are implemented;
   `current` and `as-of` remain reserved/rejected
   ([backfill.md](../../../guides/backfill.md)). Promotion schema v1 is same-repository only;
   cross-repository promotion is unsupported
   ([promotion.md](../../../guides/promotion.md)).
5. **Security deferral.** Full identity, RBAC, and tenancy remain deferred
   under the seven conditions in
   [security/sandman-threat-model.md](../../../concepts/sandman-threat-model.md); if
   any condition fails, stop relying on the LAN boundary and complete the
   deferred work before production data.
6. **Benchmark and streaming gaps.** Unrun full cases and the unrun 50 giB
   streaming qualification are itemized under "Benchmark evidence and
   limitations". No unrun case is reported as passed, and extrapolations are
   labeled.
7. **Delivery/external-effect boundary.** Exactly-once delivery covers the
   daemon's durable downstream job/trigger acknowledgement, not external
   side effects inside a job or transform; transactions are daemon-local
   metadata transactions, not cross-daemon or general MVCC. Backup restore
   is an offline operator procedure, not live hot restore.
8. **No old-binary execution claim.** Cross-release compatibility is
   contract-tested from reconstructed fixtures and release source shapes;
   executable old-binary combinations were not spawned.
