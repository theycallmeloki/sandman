# Previous-findings regression coverage

Status: Stable — retained-coverage map for previously addressed correctness findings.

This page confirms that the ten correctness findings recorded as addressed by
the previous review retain behavioral regression coverage in the current tree.
It maps each finding's current behavior name to its permanent contract, retained
behavior-named tests/files, bounded gate coverage, historical test rename, and
any known gap. It is a coverage index, not a second contract:

- [`correctness-invariants.md`](../architecture/correctness-invariants.md) is
  authoritative for each promise, scope, failure behavior, recovery rule, and
  limitation.
- [`regression-coverage-map.md`](regression-coverage-map.md) remains the
  canonical invariant-to-test, Make-target, CI, and qualification-gate index.
- [`promotion-quality-recovery-fixtures.md`](promotion-quality-recovery-fixtures.md)
  remains the detailed fixture map for promotion, quality, recovery, revision
  assessment, and qualification surfaces.

Historical finding identifiers are frozen evidence, not active contract keys;
the [archive provenance note](../audits/archive/README.md#historical-finding-identifier-provenance)
records how earlier records reused identifiers. The previous review's frozen
scope, dispositions, and point-in-time verification evidence are retained in
[`scope and deferrals`](../audits/archive/fourth/scope-and-deferrals.md) and
[`verification evidence`](../audits/archive/fourth/verification-evidence.md).
The two findings recorded as partial rather than addressed are tracked
separately in [`closure-criteria.md`](closure-criteria.md).

Unless a row notes otherwise, the cited tests also run in the full root,
client, and internal unit suites (CI `build` and nightly `stress`). Bounded
Make targets select tests through `scripts/run-selected-tests`, which fails
closed on a zero-match selector.

## Retained coverage

| Previous finding behavior | Permanent invariant | Retained regression tests and files | Bounded gate coverage | Historical test naming / gaps |
| --- | --- | --- | --- | --- |
| Durable quality evidence bound to execution/revision identity | [12. Promotion and quality evidence](../architecture/correctness-invariants.md#12-promotion-and-quality-evidence); [11. Deadlines, cancellation, and quality-gated outcomes](../architecture/correctness-invariants.md#11-deadlines-cancellation-and-quality-gated-outcomes) | `TestPromotionQualityEvidenceContractPersistedAndPlanEvidence`, `TestPromotionQualityEvidenceFailureTaxonomyAndApply`, `TestPromotionQualityEvidenceRetainedSurvivesRetentionAndGC`, `TestPromotionQualityEvidenceRetainedBlocksWhenJobRecordMissing` (`promotion_eligibility_evidence_test.go`); companion `TestProtectedQualityEvidenceSurvivesOutsideScratch` (`internal/quality/contract_test.go`) | `make test-promotion-quality-recovery` (in `make qualify-promotion-quality`); CI `correctness`; nightly and release `promotion-qualification`; `make release-qualify`; `scripts/release-check.sh` | Finding-prefixed names renamed to behavior names; see the [historical naming inventory](../audits/test-ci-naming-inventory.md). The four promotion fixtures are bounded-selected; the protected-evidence companion runs in the full unit suite only. |
| Backup semantic consistency and reference-skew refusal | [10. Backup, restore, and semantic verification](../architecture/correctness-invariants.md#10-backup-restore-and-semantic-verification) | `TestBackupSemanticConsistencyDanglingJobOutputFixture`, `TestBackupSemanticConsistencyConcurrentJobFinishIsConsistent`, `TestBackupSemanticConsistencyScheduleVerifiesSemanticInconsistency` (`backup_consistency_test.go`); `TestBackupSemanticConsistencyCaptureReferenceSkewFaultsAreRefused` (`backup_properties_test.go`); companion `TestSemanticVerifierValidatesDispositions` (`internal/backup/dispositions_test.go`) | `make test-promotion-quality-recovery`; related `make test-backup-properties` (semantic verifier and backup properties, in `make qualify-consistency`); CI `correctness`; nightly and release `consistency-qualification`/`promotion-qualification` | Finding-prefixed test names and the finding-suffixed backup consistency file were renamed to behavior names; see the [historical naming inventory](../audits/test-ci-naming-inventory.md). |
| Zero-datum quality classification and evaluation | [11. Deadlines, cancellation, and quality-gated outcomes](../architecture/correctness-invariants.md#11-deadlines-cancellation-and-quality-gated-outcomes) | `TestZeroDatumQualityFixtures` (`zero_datum_quality_test.go`) | `make test-promotion-quality-recovery`; CI `correctness`; nightly and release `promotion-qualification`; `make release-qualify`; `scripts/release-check.sh` | Finding-prefixed name renamed to a behavior name; see the [historical naming inventory](../audits/test-ci-naming-inventory.md). |
| Independent job outcome dimensions and partial-publication policy | [11. Deadlines, cancellation, and quality-gated outcomes](../architecture/correctness-invariants.md#11-deadlines-cancellation-and-quality-gated-outcomes) | `TestJobOutcomeIndependentDimensions`, `TestJobOutcomeLegacyDerivedOnRead`, `TestJobOutcomeManifestAndWireContract` (`outcome_dimensions_test.go`); `TestPartialFailureQualityEvaluationBeforePublication` (`partial_output_quality_test.go`) | `make test-promotion-quality-recovery`; CI `correctness`; nightly and release `promotion-qualification`; `make release-qualify`; `scripts/release-check.sh` | Finding-prefixed names renamed to behavior names; see the [historical naming inventory](../audits/test-ci-naming-inventory.md). |
| Resumable upload completion durability and reconciliation | [7. Crash consistency, transactions, migrations, and resumable uploads](../architecture/correctness-invariants.md#7-crash-consistency-transactions-migrations-and-resumable-uploads) | `TestUploadCompletionPersistenceFailureFixture`, `TestUploadCompletionReconciliationOutcomes`, `TestUploadCompletionCrashWindowsAndCommitFinish` (`upload_completion_test.go`) | `make test-promotion-quality-recovery`; CI `correctness`; nightly and release `promotion-qualification`; `make release-qualify`; `scripts/release-check.sh` | Finding-prefixed names renamed to behavior names; see the [historical naming inventory](../audits/test-ci-naming-inventory.md). Crash windows use documented in-process persistence/commit failpoints, not arbitrary process kills (see the fixture map's boundaries). |
| Deadline and cancellation precedence over settlement/egress | [11. Deadlines, cancellation, and quality-gated outcomes](../architecture/correctness-invariants.md#11-deadlines-cancellation-and-quality-gated-outcomes) | `TestDeadlineCancellationPrecedenceDeadlineDuringSlowFailingQualityCheckSettlesTimeout`, `TestDeadlineCancellationPrecedenceCancelDuringSlowQualityCheckPropagatesSettlement` (`deadline_quality_regression_test.go`); `TestDeadlineCancellationPrecedenceSettlementDeadlinePrecedenceOverEgressFailure`, `TestDeadlineCancellationPrecedenceSettlementDeadlineBeforePublicationPublishesEmptyKilledRevision` (`internal/jobs/settlement_deadline_test.go`); `TestDeadlineCancellationPrecedenceCustomCheckTimeoutBoundedByJobDeadline`, `TestDeadlineCancellationPrecedenceCustomCheckCancellationPropagates` (`internal/quality/command_test.go`) | `make test-promotion-quality-recovery`; CI `correctness`; nightly and release `promotion-qualification`; `make release-qualify`; `scripts/release-check.sh` | Finding-prefixed names renamed to behavior names; see the [historical naming inventory](../audits/test-ci-naming-inventory.md). Uses a bounded 200 ms deadline with jitter-tolerant bounds (see the fixture map's boundaries). |
| Managed output commit terminal disposition and recovery | [11. Deadlines, cancellation, and quality-gated outcomes](../architecture/correctness-invariants.md#11-deadlines-cancellation-and-quality-gated-outcomes); [Producer disposition authority and retention](../architecture/correctness-invariants.md#producer-disposition-authority-and-retention) | `TestManagedOutputCommitLifecycleRejectedQualityJobAbandonsManagedOutputCommit`, `TestManagedOutputCommitLifecycleStartupRecoveryAbandonsTerminalRejectedOpenCommit`, `TestManagedOutputCommitLifecycleManagedCommitRetainedPartialRecoveryUploadsStagedOutput`, `TestManagedOutputCommitLifecycleManagedCommitDiscardCleanupIsNonDestructive` (`commit_lifecycle_abandoned_test.go`); `TestManagedOutputCommitLifecycleManagedCommitDiagnosticsAcrossHealthGCAndPromotion` (`managed_commit_diagnostics_test.go`) | `make test-promotion-quality-recovery`; CI `correctness`; nightly and release `promotion-qualification`; `make release-qualify`; `scripts/release-check.sh` | Finding-prefixed names renamed to behavior names; see the [historical naming inventory](../audits/test-ci-naming-inventory.md). |
| Immutable revision assessment persistence/classification and promotion consumption | [Revision assessment and production eligibility](../architecture/correctness-invariants.md#revision-assessment-and-production-eligibility); [12. Promotion and quality evidence](../architecture/correctness-invariants.md#12-promotion-and-quality-evidence) | Persistence/classification: `TestRevisionAssessmentSuccessPersistedAndImmutable`, `TestRevisionAssessmentPartialFailure`, `TestRevisionAssessmentExecutionFailure`, `TestRevisionAssessmentQualityRejected`, `TestRevisionAssessmentMissingEvidence`, `TestRevisionAssessmentQualitySuccessProductionReady`, `TestRevisionAssessmentZeroDatumNoOutput` (`revision_assessment_test.go`), `TestRevisionAssessmentClassificationMatrixCrossFeature` (`revision_assessment_matrix_test.go`), `TestRevisionAssessmentSealDecodeAndTamperDetection`, `TestRevisionAssessmentClassificationPrecedenceAndReasonSorting` (`internal/assessment/assessment_test.go`), `TestRevisionAssessmentClassificationMatrix` (`internal/assessment/classification_matrix_test.go`). Promotion policy: `TestPromotionEligibilityConsumesPersistedAssessment`, `TestPromotionAssessmentFailClosed`, `TestPromotionPlanProducerAssessmentFieldsJSONShape`, `TestPromotionDestinationPolicyMatrix`, `TestPromotionPersistedAssessmentQualityAnchorTamper` (`promotion_policy_matrix_test.go`), `TestPromotionAssessmentEligibilityMatrix`, `TestDestinationPromotionPolicyMatrix` (`internal/promotion/policy_test.go`). Surfaces: `TestRevisionAssessmentInspectExplainPersisted`, `TestRevisionAssessmentInspectExplainLegacyAbsenceAndUnavailable`, `TestRevisionAssessmentExplainCommitExternalAndAggregate` (`assessment_surfaces_test.go`), `TestJobInspectRevisionAssessmentCLI`, `TestRevisionAssessmentCLIRedaction` (`internal/cli/assessment_test.go`), `TestRevisionAssessmentSummaryJSONShape` (`client/assessment_test.go`) | `make test-revision-assessment-surfaces` (in `make qualify-promotion-quality`); CI `correctness`; nightly and release `promotion-qualification`; `make release-qualify`; `scripts/release-check.sh` | Revision-assessment fixtures were renamed from finding/audit-prefixed names; later promotion/surface fixtures were added with behavior names (see the [historical naming inventory](../audits/test-ci-naming-inventory.md)). Gaps: `TestJobInspectRevisionAssessmentCLI` does not match the bounded selector and runs in the full unit suite/nightly stress only; deep-check validation of assessments remains pending. |
| Read-only deep semantic consistency check | [13. Deep semantic consistency check](../architecture/correctness-invariants.md#13-deep-semantic-consistency-check) | `TestPerCheckViolations`, `TestDefaultDoesNotHashAndVerifyBlobsDoes`, `TestAllowancesAndInFlight`, `TestScopesAndErrors`, `TestExplicitJobDeletionAndBackupAllowances`, `TestBoundsAndDeterminism` (`internal/consistency/checks_test.go`); `TestDeepCheckAPIContractAndReadOnly` (`deep_check_api_test.go`); `TestCheckDeepCLIContract` (`internal/cli/check_deep_test.go`); `TestRunDrillDeepValid`, `TestRunDrillDeepViolationAndSkipRecordCheck` (`internal/backup/drill_deep_test.go`); disposition companions `TestDeepCheckValidDispositionGraphPasses`, `TestDeepCheckDetectsDispositionViolationsWithoutMutation`, `TestDeepCheckDetectsDispositionLifecycleMismatch`, `TestDeepCheckManualRevisionNoDispositionIsClean` (`internal/consistency/dispositions_test.go`), `TestDeepCheckAndHealthAgreeOnDispositionStates` (`disposition_diagnostics_test.go`), and registry guard `TestStateOwnershipRegistryGuard` (`state_ownership_guard_test.go`) | `make test-deep-check` (10 selected tests); CI `correctness`; nightly and release `consistency-qualification`; `make qualify-consistency`; `make check-lifecycle-docs-policy` for `TestStateOwnershipRegistryGuard` | No rename required; base deep-check fixtures were behavior-named when added. Gaps: the disposition deep-check companions are not selected by `make test-deep-check` and run in the full unit suite only. |
| Durable checksummed reverse-provenance index projection, rebuild, and query | [12. Promotion and quality evidence](../architecture/correctness-invariants.md#12-promotion-and-quality-evidence) (Reverse provenance index); [ADR 0010](../adr/0010-reverse-provenance-index.md) | `TestProvenanceIndexWritesOnTerminalPublicationAndQualityChanges`, `TestProvenanceIndexRestartRebuildAndLegacyBackfill`, `TestProvenanceIndexCorruptionRecovery`, `TestProvenanceLookupRepairsStaleEvidenceAndTracksDeletion`, `TestProvenanceIndexWriteFailureDoesNotFailAuthoritativeWrites`, `TestProvenanceHTTPStatusLookupRebuild` (`provenance_index_test.go`); `TestPromotionPlanProvenanceUsesIndexWithoutHistoricalJobScan`, `TestPromotionProvenanceIndexedMatchesReconstruction`, `TestPromotionProvenanceVerifiesFreshnessAndRepairsCorruptIndex`, `TestPromotionProvenanceIndexUnavailableReturnsExplicitError` (`promotion_provenance_index_test.go`); `TestDatasetLineageTraceUseIndexesWithoutHistoricalJobScan`, `TestDatasetImpactUsesPrerequisiteIndexesAndMatchesReconstruction` (`query_index_optimization_test.go`) | No dedicated bounded correctness target or CI selector today; full root unit suite (CI `build`, nightly `stress`). Bounded benchmark coverage through `make benchmark-qualification` (`BenchmarkOperationsMatrix/provenance_indexes`). | Not renamed: the index and its behavior-named tests were added when the previously design-only contract was implemented. Gap: the correctness fixtures have no bounded Make/CI selector and are absent from the bounded release-qualification set. |

## Coverage gaps and residuals

- **Revision-assessment deep-check validation is pending.** Assessment
  persistence, classification, promotion consumption, and operator/SDK surfaces
  are covered; deep check does not validate assessment hash/identity/
  classification consistency yet. The limitation is recorded in
  [`correctness-invariants.md`](../architecture/correctness-invariants.md#revision-assessment-and-production-eligibility)
  and [`revision-assessment.md`](../guides/revision-assessment.md).
- **Assessment CLI selector gap.** `TestJobInspectRevisionAssessmentCLI`
  (`internal/cli/assessment_test.go`) is retained and runs in the full unit
  suite, but `make test-revision-assessment-surfaces` does not match its
  `TestJobInspect...` name. See the selector gaps in
  [`regression-coverage-map.md`](regression-coverage-map.md#selector-and-coverage-gaps-report-only-tests-unchanged).
- **Deep-check disposition companion selection.** The disposition deep-check
  tests in `internal/consistency/dispositions_test.go` are retained in the
  full unit suite but are not selected by `make test-deep-check`.
- **Reverse-provenance index bounded selection.** The twelve provenance-index
  tests run in the full unit suite and nightly stress, and the bounded
  qualification benchmark exercises the index operations workload, but no
  bounded correctness Make/CI target currently selects the fixtures.
- **Documented fixture boundaries remain in force.** Backup semantic
  verification proves authoritative reference consistency rather than backup
  media corruption; resumable-upload crash windows use in-process failpoints;
  and deadline-precedence fixtures use a bounded wall-clock deadline with
  jitter tolerance. These are scope boundaries recorded in the detailed fixture
  maps, not missing behavioral coverage.

## Maintenance checks

- All test names and files cited above were checked against Go test
  declarations in the tree.
- The historical old-to-new test-name and file-name mapping is retained in the
  [historical naming inventory](../audits/test-ci-naming-inventory.md) and in
  frozen archived records; active docs use behavior names only.
- When a cited test or gate changes, update this map together with
  `correctness-invariants.md`, `regression-coverage-map.md`, the relevant
  detailed fixture map, and `Makefile`/CI selectors.
- Run `make check-lifecycle-docs-policy` for relative links, heading anchors,
  terminology, and the state-ownership/lifecycle policy guards.
