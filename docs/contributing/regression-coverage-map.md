# Regression coverage map

Status: Stable — canonical invariant-to-test and qualification-gate index.

This document maps every permanent behavioral contract in
[`docs/architecture/correctness-invariants.md`](../architecture/correctness-invariants.md)
to the test groups, test files, Make targets, CI steps, and qualification gates
that verify it. It is an index, not a second contract:

- `correctness-invariants.md` remains authoritative for each promise, scope,
  failure behavior, recovery rule, and limitation.
- [`release-qualification.md`](release-qualification.md) remains authoritative
  for gate commands, failure labels, bounded timeouts, and CI/release wiring.
- The detailed fixture maps remain authoritative for fixture evidence and
  boundaries: [`historical-execution-regressions.md`](historical-execution-regressions.md),
  [`historical-execution-fixtures.md`](historical-execution-fixtures.md),
  [`promotion-quality-recovery-fixtures.md`](promotion-quality-recovery-fixtures.md),
  and [`workflow-invariants.md`](workflow-invariants.md).
- The ten previously addressed correctness findings remain covered by the
  behavior contracts and tests below; their historical identifiers and
  old-to-new test renames are frozen archive evidence, not active keys.
- Operational owners remain [`deep-check.md`](../operations/deep-check.md),
  [`backup.md`](../operations/backup.md),
  [`lifecycle-models.md`](../architecture/lifecycle-models.md),
  [`state-ownership.md`](../operations/state-ownership.md),
  [`recovery-indexes.md`](../operations/recovery-indexes.md), and
  [`persistence-classification.md`](../architecture/persistence-classification.md).

The frozen engineering archive under `docs/audits/archive/` is historical,
non-authoritative reference material; it does not define current coverage.
The detailed fixture maps retain their existing reference labels under the
terminology allowlist; this map refers to contracts and tests by their active
behavior names.

All test files and actual test names cited below exist in the tree at this
revision, and every required Make target and CI selector alternative matches
at least one test or benchmark name. The intentionally optional nightly
100k-history benchmark probe is documented in
[`test-environment.md`](test-environment.md#zero-selection-test-guard).
Bounded Make targets select tests through `scripts/run-selected-tests`, which
fails closed when a selector matches zero tests or benchmarks. Every bounded
target uses `-count=1` and has no retry or `continue-on-error`. Unless a row
notes otherwise, every non-conformance test also runs in the full root, client,
and internal unit suite (CI `build` job and nightly `stress` job), and every
conformance test also runs in the nightly full conformance job. The bounded
gates below are the required PR/nightly/release gates that make a row
release-blocking.

## Gate wiring

| Gate | Scope | Wiring |
| --- | --- | --- |
| `make check-lifecycle-docs-policy` | Required lifecycle/state docs, relative links and heading anchors, terminology guard, state-ownership doc sync and registry guards, lifecycle model alignment guards. | CI `build`; `make release-qualify`; `scripts/release-check.sh`. |
| CI `correctness` — store step | `TestConcurrentCommitsDoNotSilentlyLoseChanges`, publish-view and checkpoint fixtures in `./internal/store/`. | Required PR job `correctness` in `.github/workflows/go.yml`. |
| CI `correctness` — root trigger/publication/conflict step | Selected root and `./internal/cli/` trigger, pairing, active-index, publication, and conflict fixtures. | Required PR job `correctness`. |
| CI `correctness` — durability/scheduler/transactions step | Selected trigger-durability, linear pipeline finishes, general writer conflict, provenance, propagation, publication crash/finish, transaction, index-scaling, and recovery-journal fixtures. | Required PR job `correctness`. |
| CI `correctness` — selected conformance step | `TestRapidPairingConformance`, `TestFailurePropagationReachesAllDownstreamStages`, `TestTransactionAtomicApply`, `TestTransactionInvalidatedByExternalUpdate`, `TestTxAbortLeavesNoSpecCommits`, `TestTxInspectList`. | Required PR job `correctness`. |
| `make test-deep-check` | Bounded deep-check engine, API, CLI, and restore-drill fixtures (10 selected tests). | CI `correctness`; nightly `consistency-qualification`; `make qualify-consistency`; `make release-qualify`; `scripts/release-check.sh`; release workflow `consistency-qualification`. |
| `make test-backup-properties` | Concurrent backup/write/restore properties, archive/capture hygiene, persistence fault injection, restored-daemon validation, semantic verifier and capture-plan fixtures (23 selected tests). | Same wiring as `make test-deep-check`, through `make qualify-consistency` where applicable. |
| `make test-lifecycle` | Deterministic seeded lifecycle campaigns and curated scenarios in `./internal/lifecycle` (default CI bounds: seeds 1–32, 64 steps, 30s per-campaign ceiling, 5m timeout). | CI `correctness`; `make release-qualify`; `scripts/release-check.sh`. |
| `make test-workflow-invariants` | Long-chain workflow, intermediate boundary fault matrix, retained-revision/provenance/restore companion (3 selected tests). | CI `correctness`; nightly `consistency-qualification`; release workflow `consistency-qualification`; `make release-qualify`; `scripts/release-check.sh`. |
| `make test-historical-execution` | 24 selected behavior-name tests in `. ./internal/watch ./internal/cache`: historical-execution cross-feature matrix, compact reproduction fixtures, and package-local watch/cache invariants. | CI `correctness`; `make release-qualify`; `scripts/release-check.sh`. |
| `make test-investigation-correctness` | 31 selected behavior-name tests in `. ./internal/cli`: pinned subject/base snapshots and navigation/reproducible route/CLI parity, historical incremental attribution and predecessor provenance (future/concurrent/replay isolation, recorded evidence, truncation gaps), destination deletion availability/lifecycle and destination-plan-once resolution, and focus validation/rejection. | CI `correctness`; release workflow `investigation-qualification`; `make release-qualify`; `scripts/release-check.sh`; release-critical guarantees in `scripts/test-inventory/guarantees.json`. |
| `make test-install-release-discovery` | 8 selected behavior-name tests in `. ./internal/cli`: real binary install/checksum failure paths against local release fixtures and separate core/SDK tag discovery for Makefile, updater, and workflows. | Same wiring as `make test-investigation-correctness`. |
| `make qualify-promotion-quality` | Aggregate of `make test-promotion-quality-recovery` (94 selected tests in `. ./internal/quality ./internal/jobs ./internal/promotion`) and `make test-revision-assessment-surfaces` (24 selected tests in `. ./internal/assessment ./internal/promotion ./internal/cli ./client`). | CI `correctness`; nightly `promotion-qualification`; release workflow `promotion-qualification`; `make release-qualify`; `scripts/release-check.sh`. |
| `make test-compatibility`, `make test-compatibility-lib`, and `make test-compatibility-binary` | `TestCompatibilityMatrix*` mixed-version wire/record/backup fixtures (7 selected tests), the extracted `scripts/lib/compat/*` hermetic library seam/component self-tests (`scripts/compat-matrix-lib-test.sh`, `scripts/compat-matrix-lib-components-test.sh`), and the offline released-binary harness self-test. | CI `correctness`; nightly `consistency-qualification`; `make qualify-consistency`; `make release-qualify`; `scripts/release-check.sh`; release workflow `consistency-qualification`. |
| `make benchmark-qualification`, `make benchmark-budgets`, `make benchmark-smoke`, `make test-benchmark-history` | Bounded qualification benchmark profile and transfer-fault scenarios, budget config validation, bounded smoke profile, and benchmark-history tool tests. | CI `correctness` runs qualification, budgets, smoke, and history; nightly `consistency-qualification` runs qualification and history; `make qualify-consistency`, `make release-qualify`, and `scripts/release-check.sh` validate budgets/qualification/history; release workflow `consistency-qualification` runs `make qualify-consistency` plus benchmark history. |
| Other bounded gates | `make test-json-contracts`, `make test-contracts`, `make test-architecture`, `make test-local-first-smoke`, `make test-reference-document-intelligence`, `make check-qualification-registry`, `make check-qualification-matrix`, `make check-test-inventory`, `make test-test-inventory`, `make test-test-selection-guard`. | CI `correctness` runs the listed gates including inventory, release-critical guarantee coverage, and zero-selection-guard self-tests; `make release-qualify` and `scripts/release-check.sh` run the bounded release set (contracts, JSON, architecture, local smoke, reference workflow, registry/matrix, inventory/guarantee coverage; see `release-qualification.md` for exact lists); release workflow `hygiene` runs registry/matrix checks. |
| Security boundary jobs | `scripts/secret-scan.sh` and `scripts/release-hygiene.sh`. | `.github/workflows/security.yml` on push and pull request; release workflow `hygiene`. |
| Full suites | CI `build` root unit tests (`go test -timeout 15m . ./client/ ./internal/...`); nightly `stress` (`go test -count=1 -timeout 30m . ./client/ ./internal/...`) and race job; CI `test` three conformance shards; nightly full conformance; platform-specific arm64/macOS subsets. | `.github/workflows/go.yml`; `.github/workflows/nightly.yml`. |

`TestTransferQualification*` is included in the `qualify-consistency` gate
description and in `make benchmark-qualification`; `qualify-consistency`
depends on the qualification target, so the scenarios execute once per
qualification pass. The opt-in network/Docker released-binary matrix
(`make test-compatibility-releases`) is not a PR gate.

## Invariant coverage

| Contract | Verifying tests and files | Bounded gates | Full-suite coverage |
| --- | --- | --- | --- |
| [1. Branch expected-head conflict and retarget](../architecture/correctness-invariants.md#1-branch-expected-head-conflict-and-retarget-contract) | `branch_integrity_test.go` (branch retarget/open-commit contracts); `conflict_surface_test.go` (HTTP 409, client typed error, MCP conflict); `internal/cli/conflict_test.go`; `internal/store/concurrency_regression_test.go`; `scheduler_provenance_test.go` (linear pipeline finishes, general writer conflict); `internal/watch/concurrent_writers_test.go` and `internal/watch/watch_test.go` (watch conflict convergence); `historical_execution_cross_feature_test.go` (`TestPromotionDeliveryCrossFeature`). | CI `correctness` store step; root trigger/publication/conflict step; durability/scheduler/transactions step; `make test-historical-execution` (`TestPromotionDeliveryCrossFeature`, `TestWatchSimultaneousWritersConverge`). | Full unit suite for `branch_integrity_test.go`, `internal/watch` tests, and the remaining conflict/retarget cases; nightly stress and race. |
| [2. Exact input-set semantics and immutable input bindings](../architecture/correctness-invariants.md#2-exact-input-set-semantics-and-immutable-input-bindings) | `input_binding_test.go`; `adr_input_binding_test.go`; `internal/execution/request_test.go`; `scheduler_pairing_regression_test.go`; `duplicate_index_regression_test.go`; `trigger_error_regression_test.go` (`TestTriggerFireOnce*`); `job_request_regression_test.go`; `trigger_regressions_test.go`; `replay_test.go`; `manifest_artifacts_test.go`; `job_pairing_parity_test.go`; `internal/execution/input_match_test.go`; conformance `cross_test.go`, `file_semantics_test.go`, `join_test.go`, `union_test.go`, `rapid_pairing_conformance_test.go`, and datum/file-semantics tests. | CI `correctness` root trigger/pairing step (rapid pairing, trigger-once, active index, two-side wave, reload); CI `correctness` conformance step (`TestRapidPairingConformance`); conformance shard selections for cross/union/join/group/file semantics. | Full unit suite for binding freeze, replay identity, manifests, and union validation; nightly conformance for all conformance cases. |
| [3. Historical execution isolation, replay, and backfill](../architecture/correctness-invariants.md#3-historical-execution-isolation-replay-and-backfill) | Detail maps: `historical-execution-regressions.md`, `historical-execution-fixtures.md`. Tests: `historical_execution_cross_feature_test.go`, `historical_execution_regression_test.go`, `replay_historical_test.go`, `replay_test.go`, `execution_plan_routing_test.go`, `internal/execution/plan_test.go`, `plan_policy_test.go`, `plan_contract_test.go`, `internal/cli/execution_plan_test.go`, `manifest_artifacts_test.go`, `adr_input_binding_test.go`, `backfill_historical_execution_test.go`, `historical_isolation_test.go`, `side_effect_policy_cache_test.go`, `quality_quarantine_test.go`, `internal/cache/revision_cache_isolation_test.go`, `internal/lifecycle/lifecycle_test.go` (`TestHistoricalNoLiveMutationProperty`). | `make test-historical-execution` (24 selected tests in `. ./internal/watch ./internal/cache`, including the 12 cross-feature interactions and compact reproduction fixtures; selected tests also serve Sections 1, 9, and 12 and the cross-feature interactions in the fixture maps). | Full unit suite for execution-plan, replay, backfill-package, and isolation tests not in the bounded selector; nightly stress. |
| [4. Failure propagation and graph-wide settlement](../architecture/correctness-invariants.md#4-failure-propagation-and-graph-wide-settlement) | Conformance `dag_failure_regression_test.go`, `dag_test.go`, `datum_test.go`, `container_test.go`; `scheduler_provenance_test.go` (`TestPropagationUsesPersistedRequest`); `persistence_errors_test.go`; `workflow_invariant_test.go`; `workflow_boundary_fault_test.go`. | `make test-workflow-invariants` (long-chain and boundary-fault stages); CI `correctness` durability step (`TestPropagationUsesPersistedRequest`); CI `correctness` conformance step (`TestFailurePropagationReachesAllDownstreamStages`). | Conformance shards for `TestFailedJobFailsDownstream`, `TestFailedJobPreservesSuccessfulOutputs`, `TestPipelineFailureMentionsDatum`, `TestUnprovisionableEnvironmentCrashes`; full unit for persistence error; nightly conformance/stress. |
| [5. Publication, delivery, and suppression](../architecture/correctness-invariants.md#5-publication-delivery-and-suppression) | `publication_job_persistence_test.go`; `publication_durability_test.go`; `publication_lock_test.go`; `crash_recovery_harness_test.go`; `terminal_publication_test.go`; `restore_boundary_test.go`; `internal/publication/publication_test.go`; `backup_properties_test.go` (restored-daemon reconcile/serve/replay path). | CI `correctness` root trigger/publication/conflict step and durability/scheduler/transactions step (terminal publication, finish idempotency, producer journals, suppressed delivery, interrupted delivery, publication crash); `make test-workflow-invariants` (delivery/restore chain); `make test-lifecycle` (publication/delivery/recovery model properties). | Full unit suite for publication locks, job-directory persistence, restore-boundary crash convergence, terminal publication, and the remaining publication fixtures; nightly stress; `make test-backup-properties` covers the restored-daemon publication path. |
| [6. Trigger accounting and replay protection](../architecture/correctness-invariants.md#6-trigger-accounting-and-replay-protection) | `trigger_durability_test.go`; `trigger_ledger_durability_test.go`; `trigger_publication_test.go`; `persistence_fault_suite_test.go`; conformance cron/size/trigger fixtures for external trigger behavior. | CI `correctness` root trigger step (`TestSizeTriggerPublishesSnapshotByReference`, trigger-once/replay-guard tests); CI `correctness` durability step (all eight `TestTriggerDurability*` tests); `make test-backup-properties` (`TestPersistenceFaultTriggerLedgerWriteAndRename`); `make test-lifecycle` (trigger/replay-protection model properties). | Full unit suite (CI `build`, nightly stress) for all eight `TestTriggerDurability*` tests and the trigger-ledger durability suite; conformance shards and nightly conformance for cron/size trigger behavior. |
| [7. Crash consistency, transactions, migrations, and resumable uploads](../architecture/correctness-invariants.md#7-crash-consistency-transactions-migrations-and-resumable-uploads) | `transaction_concurrency_test.go`; `transaction_parity_test.go`; `crash_recovery_harness_test.go`; `restore_boundary_test.go`; conformance `transactions_test.go`; `internal/migrations/migrations_test.go`, `internal/migrations/objectstore_test.go`; `metadata_migrations_test.go`; `upload_completion_test.go`; `persistence_guard_test.go`; `persistence_fault_suite_test.go`. | CI `correctness` durability step (transaction parity/crash recovery, recovery journal); CI `correctness` conformance step (transaction atomicity/invalidation/abort/inspect); `make qualify-promotion-quality` via `test-promotion-quality-recovery` (`TestUploadCompletion*`); `make test-backup-properties` (`TestPersistenceFault*`); `make test-lifecycle` (transaction/journal/crash models). | Conformance shards for transaction conformance tests; full unit suite for migrations, persistence guard, metadata migration fixtures, and restore-boundary tests; nightly stress and conformance. |
| [8. Intentionally not promised](../architecture/correctness-invariants.md#8-intentionally-not-promised) | No verifying tests: this section records exclusions and non-contract boundaries. | None. | N/A; limits are authoritative in the linked section and its owning feature/operator docs. |
| [9. Recovery expectations, bounded indexes, and state ownership](../architecture/correctness-invariants.md#9-recovery-expectations-bounded-indexes-and-state-ownership) | `state_ownership_guard_test.go`; `state_ownership_registry_test.go`; `state_ownership_docs_test.go`; `internal/stateinventory/registry_test.go` (`TestStateOwnershipDocInSync`); `historical_execution_regression_test.go` (`TestStateOwnershipRegistryGovernsBackupExclusionsAndReset`); `internal/publication/index_test.go`; `recovery_index_test.go`; `delivery_retention_test.go`; `trigger_ledger_durability_test.go`; `job_index_query_test.go`; `job_recovery_parity_test.go`; `job_admin_parity_test.go`; `health_test.go`; `storage_retention_test.go`; `metrics_recovery_test.go`. | `make check-lifecycle-docs-policy` (`TestStateOwnershipDocInSync`, `TestStateOwnershipRegistryGuard`); `make test-historical-execution` (`TestStateOwnershipRegistryGovernsBackupExclusionsAndReset`); CI `correctness` durability step (`TestIndexScaling*`, `TestRecoveryJournal*` related bounded index/journal regressions); `make test-lifecycle` (recovery/compaction model properties). | Full unit suite for index rebuild/compaction, retention, job-index query, health, metrics, and state-registry fixtures; nightly stress. |
| [10. Backup, restore, and semantic verification](../architecture/correctness-invariants.md#10-backup-restore-and-semantic-verification) | `backup_test.go`; `backup_properties_test.go`; `backup_consistency_test.go`; `backup_restore_drill_test.go`; `restore_boundary_test.go`; `job_recovery_parity_test.go`; `internal/store/backup_test.go`; `internal/cli/backup_test.go`; `internal/backup/dispositions_test.go`; `internal/backup/drill_deep_test.go`; `conformance/backup_test.go`; `manifest_artifacts_test.go`; `metadata_migrations_test.go`; `persistence_fault_suite_test.go`. | `make test-backup-properties` (property/fault fixtures, `TestSemanticVerifier*`, capture-plan ordering); `make test-deep-check` (deep restore-drill fixtures); `make qualify-promotion-quality` via `test-promotion-quality-recovery` (`TestBackupSemanticConsistency*`); `make test-workflow-invariants` (backup/restore stages). | Full unit suite for backup roundtrip, secrets exclusion, backfill records, restore-boundary crash convergence, CLI backup verification, and metadata compatibility; conformance shard for `TestBackupRestoreRoundTrip`; nightly conformance/stress. |
| [11. Deadlines, cancellation, and quality-gated outcomes](../architecture/correctness-invariants.md#11-deadlines-cancellation-and-quality-gated-outcomes) | `deadline_quality_regression_test.go`; `internal/quality/command_test.go`; `internal/jobs/settlement_deadline_test.go`; `deadlines_test.go`; `phase_timeout_test.go`; `timeout_config_test.go`; `zero_datum_quality_test.go`; `outcome_dimensions_test.go`; `partial_output_quality_test.go`; `internal/project/quality_contract_test.go`; `internal/quality/contract_test.go`; `quality_quarantine_test.go`; `commit_lifecycle_abandoned_test.go`; `managed_commit_diagnostics_test.go`; `job_paths_parity_test.go`; `internal/jobs/timeout_test.go`; `internal/retention/disposition_preservation_test.go`; `internal/backup/dispositions_test.go`. | `make qualify-promotion-quality` via `test-promotion-quality-recovery` (deadline-precedence, zero-datum, outcome-dimension, partial-failure, and managed-output-commit lifecycle fixture groups); `make test-backup-properties` (`TestSemanticVerifierValidatesDispositions`); `make test-lifecycle` (deadline/cancellation/retention models). | Full unit suite for remaining deadline/phase/timeout, quality-gate/quarantine, quality-contract, managed-commit diagnostic, and retention/disposition fixtures; nightly stress; conformance timeout/datum shards and nightly conformance. |
| [12. Promotion and quality evidence](../architecture/correctness-invariants.md#12-promotion-and-quality-evidence) | `api_promote_test.go`, `api_promote_apply_test.go`, `api_promote_rollback_test.go`, `api_promote_rollback_downstream_test.go`, `api_promote_approvals_test.go`; `internal/promotion/promotion_test.go`, `apply_test.go`, `policy_test.go`; `internal/approvals/approvals_test.go`; `workspace_integration_test.go`; `dataset_page_flow_test.go`; `promotion_eligibility_evidence_test.go`; `promotion_policy_matrix_test.go`; `promotion_provenance_index_test.go`; `provenance_index_test.go`; `query_index_optimization_test.go`; `producer_disposition_promotion_test.go`, `producer_disposition_promotion_gate_test.go`, `producer_disposition_promotion_invariant_matrix_test.go`; `historical_execution_cross_feature_test.go`, `historical_execution_regression_test.go`; `internal/transactions/manager_test.go`; `persistence_errors_test.go`. | `make qualify-promotion-quality` (`test-promotion-quality-recovery`: producer-eligibility and quality-evidence fixture groups; `test-revision-assessment-surfaces`: persisted-assessment consumption, destination-policy, and promotion surface fixtures); `make test-historical-execution` (`TestPromotionDeliveryCrossFeature`, `TestProjectApplyLostResponseCrossFeature`, `TestProjectApplyLostResponseRecoversFinishedOutcome`); `make test-workflow-invariants` (promote/rollback chain). | Full unit suite for promotion apply/rollback, approvals/risk gates, workspace policies, provenance-index fixtures, and disposition-linked promotion matrices; nightly promotion job, release workflow `promotion-qualification`, and nightly stress; see selector gaps below for disposition promotion fixtures. |
| [Producer disposition authority and retention](../architecture/correctness-invariants.md#producer-disposition-authority-and-retention) | `producer_disposition_test.go`; `producer_disposition_backfill_test.go`; `producer_disposition_lifecycle_test.go`; `producer_disposition_promotion_test.go`, `producer_disposition_promotion_gate_test.go`, `producer_disposition_promotion_invariant_matrix_test.go`; `internal/disposition/disposition_test.go`; `internal/retention/disposition_preservation_test.go`; `internal/backup/dispositions_test.go`; `internal/consistency/dispositions_test.go`; `disposition_diagnostics_test.go`; `disposition_inspection_test.go`; `internal/cli/disposition_diagnostics_test.go`, `internal/cli/disposition_inspection_test.go`; `client/disposition_test.go`; `state_ownership_guard_test.go`. | Bounded overlap today: `make test-backup-properties` (`TestSemanticVerifierValidatesDispositions`), `make test-historical-execution` (`TestStateOwnershipRegistryGovernsBackupExclusionsAndReset`), and `make check-lifecycle-docs-policy` (`TestStateOwnershipRegistryGuard`). Disposition-specific suites remain a pending gate-selection reconciliation. | Full unit suite (CI `build` root/client/internal tests and nightly stress) runs the disposition record, backfill, promotion, lifecycle-protection, deep-check, diagnostics, inspection, and CLI/SDK fixtures; see selector gaps below. |
| [Revision assessment and production eligibility](../architecture/correctness-invariants.md#revision-assessment-and-production-eligibility) | `revision_assessment_test.go`; `revision_assessment_matrix_test.go`; `assessment_surfaces_test.go`; `promotion_policy_matrix_test.go`; `internal/assessment/assessment_test.go`, `classification_matrix_test.go`; `internal/promotion/policy_test.go`; `internal/cli/assessment_test.go`; `client/assessment_test.go`. | `make qualify-promotion-quality` via `make test-revision-assessment-surfaces` (24 selected tests, including `TestJobInspectRevisionAssessmentCLI`) plus existing promotion-quality gate. | Full unit suite includes all assessment package tests; nightly promotion job, release workflow `promotion-qualification`, and nightly stress. |
| [13. Deep semantic consistency check](../architecture/correctness-invariants.md#13-deep-semantic-consistency-check) | `internal/consistency/checks_test.go`; `deep_check_api_test.go`; `internal/cli/check_deep_test.go`; `internal/backup/drill_deep_test.go`; `internal/consistency/dispositions_test.go`; `disposition_diagnostics_test.go`; `state_ownership_guard_test.go`. | `make test-deep-check` (6 checks fixtures, API contract, CLI contract, 2 deep-drill tests); `make check-lifecycle-docs-policy` (`TestStateOwnershipRegistryGuard`); `make test-backup-properties` (semantic verifier/disposition verification). | Full unit suite carries the disposition deep-check fixtures (`TestDeepCheckDetectsDispositionViolationsWithoutMutation`, `TestDeepCheckDetectsDispositionLifecycleMismatch`, `TestDeepCheckValidDispositionGraphPasses`, `TestDeepCheckManualRevisionNoDispositionIsClean`) and `TestDeepCheckAndHealthAgreeOnDispositionStates`; see selector gaps below. |
| [14. Compatibility and mixed-version interoperation](../architecture/correctness-invariants.md#14-compatibility-and-mixed-version-interoperation) | `compatibility_matrix_test.go`; `metadata_migrations_test.go`; `internal/migrations/migrations_test.go`, `objectstore_test.go`; `multiuser_session_test.go` (`TestIdentityV2MigrationRefusalAndStrictState`); `identity_access_test.go`; `outcome_dimensions_test.go`; `execution_plan_routing_test.go`; `historical_policy_test.go`; `input_binding_test.go`; `internal/execution/request_test.go`; `manifest_artifacts_test.go`; `worker_drain_lifecycle_test.go`; `capabilities_test.go`; `worker_token_test.go`. | `make test-compatibility` (`TestCompatibilityMatrix*`, 7 tests); `make test-compatibility-binary` (offline released-binary harness self-test); `make test-promotion-quality-recovery` (`TestJobOutcomeLegacyDerivedOnRead`); compatibility matrix also runs in nightly `consistency-qualification`, `make qualify-consistency`, `make release-qualify`, `scripts/release-check.sh`, and release workflow `consistency-qualification`. | Full unit suite for migration fixtures, legacy wire/record fixtures, worker token/drain fixtures, legacy auth/plan/binding/manifest cases; nightly stress; opt-in `make test-compatibility-releases` for the network/Docker released-binary matrix; `docs/contributing/compatibility-support-policy.md` owns the moving-window policy. |
| [15. Security, trust boundaries, and secret isolation](../architecture/correctness-invariants.md#15-security-trust-boundaries-and-secret-isolation) | `auth_test.go`; `client/auth_test.go`; `conformance/auth_test.go`; `identity_access_test.go`; `multiuser_session_test.go`; `multiuser_oidc_test.go`; `worker_token_test.go`; `internal/cli/identity_test.go`, `internal/cli/doctor_test.go`, `internal/cli/json_contracts_test.go`; `internal/connectors/http_auth_pagination_test.go`, `http_contract_test.go`; `internal/federation/security_test.go`; `alerts_test.go`; `backup_test.go` (`TestBackupExcludesSecrets`); `internal/quality/command_test.go`; `manifest_artifacts_test.go`; `internal/execution/plan_contract_test.go`; plus `scripts/secret-scan.sh` and `scripts/release-hygiene.sh`. | No dedicated bounded Go Make target; bounded coverage overlaps through `make test-compatibility` (`TestCompatibilityMatrixWorkerTokenIsAdditiveHeader` and mixed host-registration/token fixtures) and `.github/workflows/security.yml` plus release `hygiene` enforce secret scanning/public-private boundary. | Full unit suite (CI `build` root/client/internal tests and nightly stress) runs auth, identity, OIDC, CSRF, token, redaction, backup-secret, quality-secret, alert, and manifest tests; nightly full conformance runs `TestBasicAuthGate` and `TestAuthPartialConfigRejected`; see conformance shard note below. |
| [16. Enforcement and CI](../architecture/correctness-invariants.md#16-enforcement-and-ci) | CI/release workflows and Make targets; `scripts/check-lifecycle-docs-policy.sh`; `scripts/check-terminology.sh`; `scripts/run-selected-tests` and its self-tests; `internal/stateinventory/registry_test.go` (`TestStateOwnershipDocInSync`); `state_ownership_guard_test.go`; `internal/lifecycle/lifecycle_test.go` (4 alignment tests); `internal/lifecycle/runner_test.go`; `scenarios_test.go`; `persistence_guard_test.go` (`TestPersistenceAuthoritativeWriteGuard`). | `make check-lifecycle-docs-policy`; `make test-lifecycle`; `make check-qualification-registry`; `make check-qualification-matrix`; `make check-test-inventory`; `make test-test-inventory`; `make test-test-selection-guard`; all bounded gates above. | CI `build` (docs policy, formatting/vet/lint, full root unit suite); CI `correctness` (bounded gate set, registry/matrix/inventory/selection guard); nightly jobs; `make release-qualify`; `scripts/release-check.sh`; release workflow jobs; security workflow. `TestPersistenceAuthoritativeWriteGuard` runs in the full root unit suite (CI `build`, nightly stress) and is not selected by the bounded `correctness` step. |

## Overlap, duplicate selection, and selector gaps

The rows above intentionally reuse some behavior tests across contract
sections. Those are shared assertions, not duplicate test definitions; keep all
callers and do not delete a test merely because it is cited more than once.

### Cross-contract test reuse

- Sections 2 and 3: `TestJobManifestLifecycleAndImmutability`,
  `TestReplayFullUsesRecordedVersionDigestAndLinkedBranch`,
  `TestReplayRefusesCurrentHeadFallbackWhenVersionMissing`,
  `TestReplayRetryAndRestartLineage`.
- Sections 2 and 14: `TestLegacyBindingsCompatibility`,
  `TestLegacyRequestCompatibilityAndUnsatisfiedBindings`.
- Sections 3, 14, and 15: `TestExecutionPlanLoadValidationAndLegacyCompatibility`,
  `TestJobManifestIncompleteAndIdentity`, `TestPlanSecretRedaction`.
- Sections 11 and 14: `TestJobOutcomeLegacyDerivedOnRead`.
- Sections 14 and 15: `TestLegacyBasicAndDisabledCompatibility`,
  `TestRegisterHostRequiresWorkerToken`,
  `TestRegisterHostWorkerTokenCoexistsWithBasicAuth`,
  `TestRegisterHostWorkerTokenDefaultOff`, `TestWorkerExecRequiresWorkerToken`,
  `TestWorkerExecWorkerTokenDefaultOff`, `TestExecOnHostSendsWorkerToken`,
  `TestExecOnWorkerSendsTokenFromEnv`.
- Sections 1 and 12: `TestPromotionDeliveryCrossFeature`.
- Sections 7 and 14: migration compatibility and recovery fixtures
  (`TestBackfillMigrationCrashMidFamilyIsResumable`,
  `TestCorruptJournalIsClearedAndCannotSkipMigration`,
  `TestInterruptedMigrationRecoveryForEveryFamily`,
  `TestMigrationRefusesNewerRecordSchema`,
  `TestNewerAndUnsupportedStateRefused`,
  `TestPreviousReleaseStateFixturesLoadAndMigrate`,
  `TestSyntheticLegacyRecordsMigratePreservingFields`,
  `TestTriggerMigrationCrashBetweenLedgerAndSidecar`).
- Sections 10 and 14: `TestCurrentBackupPreservesMetadataRegistryAndLegacyVerifier`.
- Sections 10 and 15: `TestBackupExcludesSecrets`.
- Sections 5, 7, and 10: backup/restore crash-boundary and publication
  intent fixtures (`TestBackupRestoreDurablePublicationIntentConverges`,
  `TestBackupRestorePublicationCrashBoundariesConverge`,
  `TestBackupRestoreTransactionCrashBoundariesConverge`,
  `TestPersistenceFaultBackupInterruptedAndShortWrites`,
  `TestPersistenceFaultBackupMetadataReadFailure`).
- Sections 6, 7, and 9: `TestTriggerLedgerCompactionRetainsUnresolved`,
  `TestPersistenceFaultTriggerLedgerWriteAndRename`.
- Sections 7 and 16: `TestPersistenceAuthoritativeWriteGuard`.
- Sections 9 and 16: `TestStateOwnershipDocInSync`; sections 9, 13, and 16
  (and producer disposition): `TestStateOwnershipRegistryGuard`.
- Section 13 and producer disposition:
  `TestDeepCheckAndHealthAgreeOnDispositionStates`,
  `TestDeepCheckDetectsDispositionLifecycleMismatch`,
  `TestDeepCheckDetectsDispositionViolationsWithoutMutation`,
  `TestDeepCheckManualRevisionNoDispositionIsClean`,
  `TestDeepCheckValidDispositionGraphPasses`.
- Sections 10, 11, and producer disposition:
  `TestSemanticVerifierValidatesDispositions`; sections 10 and 13:
  `TestRunDrillDeepValid`, `TestRunDrillDeepViolationAndSkipRecordCheck`.
- Sections 11 and producer disposition:
  `TestRetentionPruningPreservesDispositionAndRejectsNonScratchDirs`.
- Sections 12 and producer disposition: `TestProducerDeletionCannotBypassPromotionValidation`,
  `TestPromotionManagedDispositionEligibilityMatrix`,
  `TestPromotionManagedDispositionPlanApplyParity`,
  `TestPromotionManagedDispositionDeletionDoesNotImproveEligibility`,
  `TestPromotionManagedDispositionOverrideAndPolicy`,
  `TestPromotionManagedDispositionAnchorMismatchAndMultipleProducers`,
  `TestPromotionManualRevisionRemainsPromotable`,
  `TestProducerDispositionPromotionInvariantMatrix`,
  `TestProducerDispositionPromotionInvariantAcrossLifecycle`,
  `TestProducerDispositionPromotionInvariantLegacyBackfill`.
- Sections 12 and revision assessment: `TestPromotionEligibilityConsumesPersistedAssessment`,
  `TestPromotionAssessmentFailClosed`,
  `TestPromotionPlanProducerAssessmentFieldsJSONShape`,
  `TestPromotionDestinationPolicyMatrix`,
  `TestPromotionPersistedAssessmentQualityAnchorTamper`,
  `TestPromotionAssessmentEligibilityMatrix`,
  `TestDestinationPromotionPolicyMatrix`.

### Duplicate gate selection

- The bounded Make selectors named in the invariant rows are disjoint at
  present: `make test-historical-execution` (24), `make
  test-promotion-quality-recovery` (94), `make test-revision-assessment-surfaces`
  (24), `make test-deep-check` (10), `make test-backup-properties` (23), `make
  test-workflow-invariants` (3), and `make test-compatibility` (7) share no
  test names.
- The CI `correctness` conformance step selects four transaction tests that
  also appear in the `shard-3` conformance pattern: `TestTransactionAtomicApply`,
  `TestTransactionInvalidatedByExternalUpdate`, `TestTxAbortLeavesNoSpecCommits`,
  and `TestTxInspectList`. Both selections run the same assertions in PR CI;
  keep the tests, and treat this as a CI selection deduplication item for a
  later workflow change.
- `TestTransferQualification*` appears in both the `qualify-consistency` gate
  description and its `benchmark-qualification` dependency; the dependency
  executes it once.

### Remaining selector and coverage gaps

- **Producer disposition bounded selection:** the disposition record, backfill,
  promotion, lifecycle, deep-check, diagnostics, and CLI/SDK suites run in the
  full root/client/internal unit suite (CI `build`, nightly stress). Only
  `TestSemanticVerifierValidatesDispositions`, `TestStateOwnershipRegistryGovernsBackupExclusionsAndReset`,
  and `TestStateOwnershipRegistryGuard` are selected by bounded targets today;
  the disposition-specific fixture selection remains a pending gate-selection
  reconciliation.
  Deep-check disposition fixtures in `internal/consistency/dispositions_test.go`
  are not selected by `make test-deep-check`.
- **Reverse-provenance index bounded selection:** the twelve behavior-named
  provenance-index fixtures in `provenance_index_test.go`,
  `promotion_provenance_index_test.go`, and `query_index_optimization_test.go`
  run in the full root unit suite and nightly stress; no bounded correctness
  Make/CI selector currently selects them. `make benchmark-qualification`
  covers the index operations workload (`BenchmarkOperationsMatrix/provenance_indexes`),
  not the correctness fixtures. Report for a selector follow-up; no tests are
  changed here.
- **Conformance shard selection:** 18 conformance tests are not matched by the
  three CI `test` shard regex patterns and therefore run in the nightly full
  conformance job (and in selected correctness/macOS subsets where named):
  `TestBasicAuthGate`, `TestAuthPartialConfigRejected`,
  `TestCronTickerSurvivesRestart`,
  `TestFailurePropagationReachesAllDownstreamStages`,
  `TestGitDeltaAppliesEditAndTriggers`, `TestGitDeltaAuthoredHeadResetsMarker`,
  `TestGitDeltaMarkerlessHeadRecordsItself`, `TestGitDeltaOntoEmptyRepo`,
  `TestGitDeltaPrivateFailsNoCommit`, `TestGitDeltaSpellingDriftStillBinds`,
  `TestGitDeltaStaleBaseFailsThenRecovers`,
  `TestGitDeltaUnboundURLReportsNotApplied`, `TestJobProgressSnapshot`,
  `TestPlacedJobLogsAreRetrievable`, `TestRapidPairingConformance`,
  `TestTimeoutFactorDefaultsToOne`, `TestTimeoutFactorReachesServerDeadlines`,
  and `TestWebUIDashboard`. This is a PR CI selection gap for those cases, not
  a missing test; nightly conformance covers them.
- **Intentional optional zero-match:** the nightly `benchmark-100k` job probes
  `BenchmarkResolveView100kHistory` with `go test -list` and emits a notice
  while absent; this optional benchmark is not a required gate (see
  [`test-environment.md`](test-environment.md#zero-selection-test-guard)).
- **Security tests in PR CI:** the PR conformance shards omit `TestBasicAuthGate`
  and `TestAuthPartialConfigRejected` (see above). Other security/identity
  tests run in the full root/client/internal unit suite in CI `build`, not in
  a bounded `correctness` selector; secret scanning and release hygiene are
  enforced separately by `.github/workflows/security.yml` and release
  `hygiene`.
- **Branch-retarget/watch selection:** `branch_integrity_test.go` and
  `internal/watch/watch_test.go` conflict convergence run in the full unit
  suite; CI `correctness` selects the store concurrency, scheduler, conflict
  surface, and watch convergence cases named in the table, and
  `make test-historical-execution` selects `TestPromotionDeliveryCrossFeature`
  and `TestWatchSimultaneousWritersConverge`.

## Related documentation boundaries

- [`historical-execution-regressions.md`](historical-execution-regressions.md)
  points to this canonical map at the top and uses the current
  `sandman promote` surface (`docs/guides/promotion.md`).
- [`historical-execution-fixtures.md`](historical-execution-fixtures.md),
  [`promotion-quality-recovery-fixtures.md`](promotion-quality-recovery-fixtures.md),
  [`workflow-invariants.md`](workflow-invariants.md), and
  [`release-qualification.md`](release-qualification.md) link to this map as
  the canonical invariant-to-test/gate index while keeping their detailed
  fixture, harness, and gate-command maps.
- `promotion-quality-recovery-fixtures.md` includes `TestJobInspectRevisionAssessmentCLI`
  in the bounded revision-assessment surface selector.
- The frozen `docs/audits/archive/` records are historical records, not
  current coverage authority.

## Maintenance checks

- Test names and files in this map are kept aligned with the Go test
  declarations in the tree; selector and documentation changes adjust bounded
  selectors and references only and do not change Go test assertions.
- Run `make check-lifecycle-docs-policy` (or
  `scripts/check-lifecycle-docs-policy.sh --static-only` when Go is
  unavailable) for relative links, heading anchors, terminology, and the
  lifecycle/state policy guards.
- When adding or renaming a behavior test or bounded selector, update
  `correctness-invariants.md`'s verifying-test list, this map, the relevant
  detail fixture map, and `Makefile`/CI together; run
  `scripts/check-test-inventory --check` when selector membership changes.
  Selector groups in `scripts/test-inventory/selectors.json` are the primary
  executable membership, guarantees hold only the small required release-critical
  subset, and `scripts/test-inventory/baseline.json` is regenerated from the
  selectors with `scripts/check-test-inventory --update` rather than edited.
