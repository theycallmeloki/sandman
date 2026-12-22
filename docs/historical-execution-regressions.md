# Historical execution regression and cross-feature evidence

This document is the consolidated index for historical execution correctness
regressions (beads `sandman-9j9.1.39` and `sandman-9j9.1.40`). It maps
every required cross-feature interaction and fixed finding `B1`–`B8` to an
executable, deterministic test, states the invariant each test protects,
and records the explicit boundaries that remain future work.

Permanent reproduction fixtures use `TestThirdAudit…` names so a failure
identifies the finding/interaction and its invariant directly in
`go test` output. The older specialized fixtures remain alongside them as
deeper coverage (listed below) and continue to run in the normal
`go test . ./internal/...` paths.

## Commands and CI

```sh
make test-third-audit
# equivalent direct invocation:
CGO_ENABLED=0 go test -count=1 -timeout 5m -run '^TestThirdAudit' . ./internal/watch ./internal/cache
```

The same `make test-third-audit` target runs as the
**Historical-execution reproductions and cross-feature suite** step in the
`correctness` job of `.github/workflows/go.yml` on every push and pull
request. It has no retry or `continue-on-error`; a regression fails the
step and names the failing invariant test. The suite is in-process
(local process runner and package seams), bounded to a 5-minute timeout,
and currently runs in under a second locally.

## Cross-feature matrix (12 interactions)

| # | Interaction | Required invariant | Executable test(s) |
| --- | --- | --- | --- |
| 1 | replay × pipeline update | Historical replay stays reproducible at its recorded pipeline version; a v1 job replays as v1 after later v2/v3 versions overwrite the live record and dedup table, without moving the live branch or dedup state. | `TestThirdAuditB1CrossFeatureReplayPipelineUpdate` (`third_audit_cross_feature_test.go`); deeper: `TestReplayFullVersionedRegressionV1V2V3` |
| 2 | replay × dedup | Current pipeline outputs cannot replace historical ones; failed-only replay carries only the original job's immutable success blob, executes the original failure under the original transform, and leaves live dedup unchanged. | `TestThirdAuditB8CrossFeatureReplayDedupPreservesHistoricalOutputs`; deeper: `TestReplayFailedOnlyCarriesOriginalImmutableOutputs`, `TestReplayFailedOnlyCrossVersionPreservesOriginalSuccessesAfterReload`, `TestReplayCacheNamespaceIsolatedAcrossRestart` |
| 3 | backfill × egress | Live external egress data is unchanged by a historical backfill (never read, cleared, or written); the backfill publishes only to its isolated destination branch. | `TestThirdAuditB2CrossFeatureBackfillEgressIsolation`; deeper: `TestHistoricalExecutionIsolatesEgressDownstreamStatsHealthAndDedup`, `TestHistoricalFailureDoesNotMutateLivePipelineState` |
| 4 | backfill × cross/join | Every required input side resolves (expected Cartesian/join datums execute) or the request is explicitly rejected; an unresolved side never becomes a zero-datum success. | `TestThirdAuditB4CrossFeatureBackfillCrossJoinInputResolution`; deeper: `TestBackfillMultiInputOriginalCrossProcessesExpectedDatums`, `TestBackfillMultiInputExplicitJoinAndZeroDatumRejection`, `TestBackfillMultiInputOriginalUnionAndNestedInputs` |
| 5 | backfill × backup | Backup/restore retains execution progress for active, completed, and cancelled backfills (state, cancel flag, items, progress, and output evidence). | `TestThirdAuditB5CrossFeatureBackfillBackupRestoreProgress`; deeper: `TestBackupRestoreBackfillRecords`, `TestBackupRestoreBackfillResumeNoDuplicateWork`, `TestBackupManifestIncludesRecoveryState` |
| 6 | backfill × cancellation × restart | Cancellation always terminates (running work settles, pending work skips, no active items remain), and repeated restart/reconcile cycles stay terminal without duplicating jobs. | `TestThirdAuditB6CrossFeatureBackfillCancelRestartIdempotent`; deeper: `TestBackfillCancellingDispatchingWithoutDurableJobConvergesAcrossRestarts`, `TestBackfillCancelWaitsForRunningJobAndSkipsMissingDurableJob`, `TestBackfillNonterminalItemStatesProgressInvariant` |
| 7 | project apply × lost response | After the server finishes a deployment whose response is lost, the deployment remains coherent and a same-key retry discovers the finished outcome without a second repository or pipeline version. | `TestThirdAuditB3CrossFeatureProjectApplyLostResponse`; deeper: `TestProjectApplyDeploymentIdempotencyHTTP`, `internal/project` `TestApplyDeploymentEOF*`, `TestApplyDeploymentDefiniteRejectionRollsBack` |
| 8 | retention × replay | Retention prunes disposable job scratch while the job record, manifest, and commit-referenced output evidence required for replay remain accessible; replay stays reproducible (or reports unreplayable evidence, never fabricates). | `TestThirdAuditCrossFeatureRetentionReplay`; explicit-unavailability half: `TestThirdAuditCrossFeatureGCManifestsEvidenceRetention`, `TestJobArtifactsLifecycleAndRetention` |
| 9 | worker cache × revision change | Cached/reused input always matches the requested digest and execution identity; a changed revision is a miss/full shipment, corruption is a miss (never another revision's bytes), and a pipeline-version change breaks the historical cache hit. | `TestThirdAuditCrossFeatureCacheRevisionIdentity`, `internal/cache` `TestThirdAuditRevisionChangeNeverServesStaleBytes`; deeper: `TestExecutionIdentityCacheEquivalenceKeyContract`, `TestWorkerCacheCorruptionMissesAndFallsBack`, `TestWorkerRejectsDigestMismatchOnFullShipment` |
| 10 | watch × simultaneous writers | A stale-head conflict abandons only the open commit and never loses either writer's local changes; retrying from the new head merges both revisions and further reconciliation/restart converges without duplicate commits. | `internal/watch` `TestThirdAuditWatchSimultaneousWritersConverge`; deeper: `TestConflictAbandonsOpenCommitAndRetriesFromNewHead` |
| 11 | branch promotion × downstream delivery | Retargeting/promoting a finished revision onto a watched branch processes exactly the intended revision once (one delivery record, one job per subscriber), and repeated retarget/promotion is idempotent. | `TestThirdAuditCrossFeaturePromotionDelivery`; deeper: `TestBranchRetargetFinishedTriggersAndIsIdempotent`, `TestStatsProducerUsesSuppressedDelivery`, `TestPublicationBranchRetargetInteraction` |
| 12 | GC × manifests | Referenced execution evidence and manifests survive GC/retention (manifest ID, datum output hashes, output commit blobs, captured artifacts), unreferenced objects are collected, and removed evidence is reported explicitly unavailable rather than served stale. | `TestThirdAuditCrossFeatureGCManifestsEvidenceRetention`; deeper: `TestGCPlanDryRunReachabilityAndNoSideEffects`, `TestJobManifestDatumResultsImmutableAndRestart`, `TestJobArtifactsLifecycleAndRetention` |

## Permanent finding reproductions (B1–B8)

| Finding | Fixed behavior / invariant | Consolidated fixture | Existing deeper fixtures |
| --- | --- | --- | --- |
| B1 | Replay/backfill use the recorded pipeline version and immutable outputs; replay dedup/cache is namespaced away from live dedup and includes version, spec commit, transform hash, image digest, and execution config in the equivalence key. | `TestThirdAuditB1CrossFeatureReplayPipelineUpdate` | `TestReplayFullVersionedRegressionV1V2V3`, `TestReplayCacheNamespaceIsolatedAcrossRestart`, `TestExecutionIdentityCacheEquivalenceKeyContract` |
| B2 | Historical execution side-effect policy isolates live egress, stats, downstream propagation, pipeline state/health, and dedup; policy is persisted/validated on records, jobs, and manifests. | `TestThirdAuditB2CrossFeatureBackfillEgressIsolation` | `TestHistoricalExecutionIsolatesEgressDownstreamStatsHealthAndDedup`, `TestHistoricalFailureDoesNotMutateLivePipelineState`, `TestBackfillStartPersistsHistoricalPolicyAndWarning`, `TestBackfillDispatchRejectsPolicyMismatchStructured`, `TestSideEffectPolicyConstructorsValidateAndRoundTrip` |
| B3 | Project apply is an idempotent server-owned deployment transaction: lost responses are discoverable by transaction id and idempotency key, definite rejection rolls back created repositories, and duplicate keys return the same outcome. | `TestThirdAuditB3CrossFeatureProjectApplyLostResponse` | `TestProjectApplyDeploymentIdempotencyHTTP`, `internal/project` `TestApplyDeploymentEOF*`, `TestApplyDeploymentDefiniteRejectionRollsBack`, `TestApplyDeploymentRejectsKeyReuseForDifferentRequest` |
| B4 | Multi-input historical backfills resolve complete original or explicit input bindings, reject unresolved pairing at plan/acceptance, and process the expected cross/join/union datums (never a silent zero-datum success). | `TestThirdAuditB4CrossFeatureBackfillCrossJoinInputResolution` | `TestBackfillMultiInput*`, `internal/backfill` `TestPlanOriginal*`, `TestPlanExplicitInputBindingsValidation`, `TestPlanNestedInputBindingsMatchExecutionLeaves` |
| B5 | Backfills (active, completed, cancelled) and their progress are included in the backup inventory/archive, verified, and restored without losing or duplicating work. | `TestThirdAuditB5CrossFeatureBackfillBackupRestoreProgress` | `TestBackupRestoreBackfillRecords`, `TestBackupRestoreBackfillResumeNoDuplicateWork`, `TestBackupManifestIncludesRecoveryState` |
| B6 | Cancellation always converges (dispatching/running items settle, queued items skip, terminal cancelled state) and repeated restart/reconcile is idempotent, including missing durable jobs. | `TestThirdAuditB6CrossFeatureBackfillCancelRestartIdempotent` | `TestBackfillCancellingDispatchingWithoutDurableJobConvergesAcrossRestarts`, `TestBackfillCancelWaitsForRunningJobAndSkipsMissingDurableJob`, `TestBackfillNonterminalItemStatesProgressInvariant` |
| B7 | Pipeline version, spec commit, image digest, bindings, policies, and resources are frozen at backfill acceptance and used by dispatch after a pipeline update and daemon restart; legacy records migrate explicitly. | `TestThirdAuditB7CrossFeatureBackfillFrozenVersion` | `TestBackfillFreezesCompleteExecutionPlanAtAcceptance`, `TestBackfillMidPipelineUpdateRunsFrozenPlan`, `TestBackfillRestartAfterPipelineUpdateUsesFrozenPlan`, `TestBackfillSchemaMigrationLegacyRecords` |
| B8 | Failed-only replay carries the original job's immutable per-datum outputs (never mutable live dedup), validates execution identity before carrying, and exposes per-datum provenance in job records and manifests. | `TestThirdAuditB8CrossFeatureReplayDedupPreservesHistoricalOutputs` | `TestReplayFailedOnlyCarriesOriginalImmutableOutputs`, `TestReplayFailedOnlyCrossVersionPreservesOriginalSuccessesAfterReload`, `TestReplayFailedOnlyRejectsWrongVersionCarriedOutput`, `TestJobManifestDatumResultsImmutableAndRestart`, `TestDatumAPIExposesImmutableJobOutputRefs` |

## Explicit boundaries

- **Branch promotion command (M7):** no user-facing `promote` command exists
  in M5. Combination 11 exercises the existing primitives that a future
  command will call: `createBranch` retargeting to a finished revision (with
  its durable delivery/trigger path) and the durable delivery promotion
  primitive (`commitDelivery.Promoted()` via `notifyCommit`, moving a
  suppressed record to pending/delivering and delivering exactly once).
  `internal/publication` unit coverage of `Record.Promoted()` remains
  `TestRecordPromoteBeginComplete`.
- **B9 and B10:** backfill scaling (B9) and persistent-state ownership (B10)
  are M6 work and are intentionally not duplicated in this suite.
- **Transform-owned external writes:** the historical side-effect policy
  isolates Sandman-managed side effects (output branches, egress, stats,
  dedup, downstream propagation, pipeline state/health). User transform
  commands are not sandboxed; see
  [`docs/reproduce-replay.md`](reproduce-replay.md#transform-external-writes-warning).
- **Legacy evidence:** failed-only replay of legacy job records without
  durable per-datum output/identity evidence reports carried datums as
  unreplayable instead of reading current dedup state or guessing.
- **Explicit unavailability:** retention/GC preserves referenced execution
  evidence; if captured evidence is missing out of band, retrieval APIs
  return explicit not-found/unavailable errors rather than stale bytes
  (pinned by `TestThirdAuditCrossFeatureGCManifestsEvidenceRetention` and
  `TestJobArtifactsLifecycleAndRetention`).
