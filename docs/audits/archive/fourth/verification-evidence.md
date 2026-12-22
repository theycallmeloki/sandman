# Promotion, quality, and recovery verification and evidence index

> [!NOTE]
> Archived engineering record (frozen history). This point-in-time verification
> evidence was originally `docs/promotion-quality-recovery-verification.md`; it
> is not current product or operator documentation and must not be used as the
> authority for current behavior. See the [archive index](../README.md).

This document is the verification and evidence index for promotion, quality,
backup, and recovery correctness. It maps findings `C1`-`C12` to reproducible
tests/commands, benchmark evidence, compatibility coverage, design/runbook
references, and explicit limitations. The permanent `C1`-`C8` reproduction
fixture map is in
[`promotion-quality-recovery-fixtures.md`](../../../contributing/promotion-quality-recovery-fixtures.md). The operator
acceptance checklist and runbook index for these workflows are in
[`promotion-quality-recovery-acceptance.md`](acceptance.md), scope,
provenance, and explicit deferrals are recorded in
[`promotion-quality-recovery-scope-and-deferrals.md`](scope-and-deferrals.md), the runtime
guarantee/design-only boundaries are stated in
[`correctness-invariants.md`](../../../architecture/correctness-invariants.md#11-promotion-quality-backup-and-recovery-guarantees-c1-c12),
and the bounded post-implementation gate recheck on `377101e` is recorded in
[`promotion-quality-recovery-gate-recheck.md`](recheck-2026-12-21.md).

## Provenance and evidence classes

- **Reviewed commit:** `c1bcd8b` (`chore(release): pin worker-v0.3.30 and remove standalone live drill report`).
- **Comparison base:** `807038a` (`chore(release): pin worker-v0.3.21`).
- **Reviewed diff:** `807038a..c1bcd8b` (40 commits, 580 files changed).
  Provenance, scope limits, and deferrals are in
  [`promotion-quality-recovery-scope-and-deferrals.md`](scope-and-deferrals.md).
- **Evidence baseline tree:** current tree at `b5ebb5a` (includes the M10
  revision-assessment promotion/operator surfaces and later evidence).
  Historical-execution evidence through v0.3.29 remains in
  [`historical-execution-verification.md`](../third/verification-evidence.md).
- **Audit date for this index:** 2026-12-21.
- **Implementation milestones:** `M10` correctness fixes (`C1`-`C8`) plus
  revision-assessment persistence/classification, promotion
  eligibility/destination-policy consumption, and operator/SDK assessment
  surfaces (`C9`, with deep-check validation pending); `M11` deep consistency
  check (`C10`) plus the reverse-provenance design contract (`C11`); `M12`
  adoption/integration design contracts (`C12`); `M13`
  qualification/operator/benchmark/compatibility evidence tooling; `M14` this
  evidence index and the `C1`-`C8` fixture map.

Evidence labels used below:

| Label | Meaning |
| --- | --- |
| **test** | Deterministic executable test/fixture exists in the tree. Where marked verified, the named command was run for this index and passed. |
| **design** | Normative design contract/schema exists; implementation is not present in this tree. Not a runtime pass. |
| **measured** | Measurement/observation artifact recorded in repository docs/JSONL with stated environment and caveats; not re-run during this documentation pass unless marked verified. |
| **deferred** | Not run or not qualified; recorded as an explicit limitation rather than a pass. |

## Milestone map (M10-M14)

| Milestone | Scope | Primary evidence |
| --- | --- | --- |
| M10 | Correctness fixes C1-C8 (promotion producer eligibility, quality evidence durability, backup consistency, zero-datum quality, outcome dimensions/partial quality, upload completion durability, deadline precedence, managed commit abandonment) plus revision-assessment persistence/classification, promotion eligibility/destination-policy consumption, and operator/SDK assessment surfaces C9 (deep-check validation of assessments pending); bounded gate `make qualify-m10` | [`promotion-quality-recovery-fixtures.md`](../../../contributing/promotion-quality-recovery-fixtures.md), [promotion.md](../../../guides/promotion.md), [backup.md](../../../operations/backup.md), [quality-gates.md](../../../reference/quality-gates.md), [streaming-transfer.md](../../../contributing/streaming-transfer.md), [deadlines.md](../../../reference/deadlines.md), [revision-assessment.md](../../../guides/revision-assessment.md), [ADR 0009](../../../adr/0009-revision-assessment.md), [release-qualification.md](../../../contributing/release-qualification.md) |
| M11 | Deep semantic consistency check C10 and reverse-provenance index design contract C11 | [deep-check.md](../../../operations/deep-check.md), [ADR 0007](../../../adr/0007-deep-consistency-check.md), `internal/consistency`, [ADR 0010](../../../adr/0010-reverse-provenance-index.md) |
| M12 | Adoption/integration design contracts C12: source connectors/cloud connectors, dataset contracts, event bus, workspace environments | [ADR 0008](../../../adr/0008-source-connectors.md), [cloud-connector-abstraction.md](../../../connectors/cloud-connector-abstraction.md), [ADR 0011](../../../adr/0011-dataset-contracts.md), [adr 0012](../../../adr/0012-event-bus.md), [ADR 0013](../../../adr/0013-workspace-environments.md), schema files under `docs/` |
| M13 | Qualification, operator-experience, benchmark-history, released-binary compatibility, and sustained-workload evidence tooling | [qualification-levels.md](../../../contributing/qualification-levels.md), [operator-experience-metrics.md](../../../contributing/operator-experience-metrics.md), [clean-environment-qualification.md](../../../contributing/clean-environment-qualification.md), [benchmark-history.md](../../../contributing/benchmark-history.md), [compatibility-binary-matrix.md](../../../contributing/compatibility-binary-matrix.md), [sustained-workload.md](../../../contributing/sustained-workload.md) |
| M14 | Promotion, quality, and recovery verification/evidence index, permanent C1-C8 fixture map, operator acceptance checklist/runbook index, correctness invariants, long-chain workflow invariant harness (`make test-workflow-invariants`), and L3/L4 real daemon/CLI plus multi-machine/mixed-version qualification evidence (this change) | This document, [`promotion-quality-recovery-fixtures.md`](../../../contributing/promotion-quality-recovery-fixtures.md), [`promotion-quality-recovery-acceptance.md`](acceptance.md), [`qualification-evidence.md`](../../../contributing/qualification-evidence.md), [`workflow-invariants.md`](../../../contributing/workflow-invariants.md), [correctness-invariants.md](../../../architecture/correctness-invariants.md#11-promotion-quality-backup-and-recovery-guarantees-c1-c12), [correctness-invariants.md](../../../architecture/correctness-invariants.md#10-enforcement-and-ci) |

## Verification commands at a glance

```sh
# M10 qualification gate (C1-C8/revision-assessment fixtures + promotion/operator surfaces)
make qualify-m10
CGO_ENABLED=0 go test -count=1 -timeout 5m -run '^TestFourthAudit' \
  . ./internal/quality ./internal/jobs ./internal/assessment
CGO_ENABLED=0 go test -count=1 -timeout 5m \
  -run '^(TestRevisionAssessment.*|TestPromotionEligibilityConsumesPersistedAssessment|TestPromotionAssessmentFailClosed|TestPromotionPlanProducerAssessmentFieldsJSONShape|TestPromotionDestinationPolicyMatrix|TestPromotionPersistedAssessmentQualityAnchorTamper|TestDestinationPromotionPolicyMatrix|TestPromotionAssessmentEligibilityMatrix)$' \
  . ./internal/promotion ./internal/cli ./client

# C10 deep consistency check fixtures (dedicated M11 qualification target)
make test-deep-check
CGO_ENABLED=0 go test -count=1 -timeout 5m ./internal/consistency \
  -run '^(TestPerCheckViolations|TestDefaultDoesNotHashAndVerifyBlobsDoes|TestAllowancesAndInFlight|TestScopesAndErrors|TestExplicitJobDeletionAndBackupAllowances|TestBoundsAndDeterminism)$'
CGO_ENABLED=0 go test -count=1 -timeout 5m -run '^TestDeepCheckAPIContractAndReadOnly$' .
CGO_ENABLED=0 go test -count=1 -timeout 5m -run '^TestCheckDeepCLIContract$' ./internal/cli
CGO_ENABLED=0 go test -count=1 -timeout 5m -run '^(TestRunDrillDeepValid|TestRunDrillDeepViolationAndSkipRecordCheck)$' ./internal/backup

# M11 concurrent backup/restore property and fault-injection fixtures
make test-backup-properties

# M11 bounded benchmark profile (transfer/indexed smoke + budget + transfer faults)
make benchmark-m11

# Long-chain workflow invariants, boundary faults, and retained-revision provenance
make test-workflow-invariants

# Shared M11 qualification gate set
make qualify-m11

# M13 deterministic qualification/tooling checks
scripts/check-qualification-registry.sh
scripts/qualification-matrix.sh --check
scripts/benchmark-history-test.sh
scripts/compat-matrix-test.sh
scripts/qualify-clean-env-test.sh
scripts/sustained-workload-test.sh

# Shared bounded gates (see release-qualification.md; `make` equivalent)
scripts/check-lifecycle-docs-policy.sh --static-only
```

The repository's bounded lifecycle/state documentation policy gate validates
required docs, relative links in the fixed policy documents, and policy
anchors; CI and `make release-qualify` additionally run the Go sync guards.
`make` targets are documented in [`release-qualification.md`](../../../contributing/release-qualification.md).
The M10 gate is wired into `make qualify-m10`, `make release-qualify` (which
depends on `make qualify-m10`), `scripts/release-check.sh`, CI `correctness`,
the nightly `m10-qualification` job, and the release workflow's
`m10-qualification` job (a dependency of release publishing). The M11
deep-check, backup-property, compatibility, and benchmark gates are wired into
`make qualify-m11`, `make release-qualify` (which depends on
`make qualify-m11`), `scripts/release-check.sh` (per-gate labels), CI
`correctness`, the nightly `m11-qualification` job, and the release workflow's
`m11-qualification` job; any failure exits non-zero with the failing
gate/test name. The bounded workflow invariant harness
(`make test-workflow-invariants`: `TestWorkflowInvariantLongChain`,
`TestWorkflowInvariantBoundaryFaults`, and
`TestWorkflowInvariantRetainedRevisionsAndProvenance`) and benchmark history
tool self-test (`make test-benchmark-history`) are wired into
`make release-qualify`, `scripts/release-check.sh`, CI `correctness`, the
nightly `m11-qualification` job, and the release workflow's
`m11-qualification` job (a dependency of release publishing); any failure
exits non-zero naming the failing stage/invariant or history assertion
([workflow-invariants.md](../../../contributing/workflow-invariants.md)).

## Promotion, quality, backup, and recovery evidence (C1-C12)

Permanent `C1`-`C8` fixture details, invariants, and boundaries are in
[`promotion-quality-recovery-fixtures.md`](../../../contributing/promotion-quality-recovery-fixtures.md).

| Finding | Behavior / status | Executable evidence | Design / runbook |
| --- | --- | --- | --- |
| C1 | **Resolved (M10).** Promotion planning enforces producer execution eligibility; failed/partial/killed/skipped/quality-rejected producers and missing/invalid evidence block under `require`; explicit bounded audited override is request/plan pinned and persisted; default remains strict. | **test (verified):** `TestFourthAuditC1PromotionFailedProducerFixtureBlockedByDefault`, `TestFourthAuditC1PromotionProducerEligibilityStateMatrix`, `TestFourthAuditC1PromotionAuditedOverride` (`promotion_eligibility_evidence_test.go`). | [promotion.md](../../../guides/promotion.md#producer-execution-eligibility-c1), [ADR 0009](../../../adr/0009-revision-assessment.md) |
| C2 | **Resolved (M10).** Quality contract bound to execution/revision identity, persisted in job record + embedded report + protected mirror; six quality evidence states classified; missing/wrong/tampered evidence blocks promotion under `require` and survives retention/GC and job-record deletion. | **test (verified):** `TestFourthAuditC2PromotionQualityContractPersistedAndPlanEvidence`, `TestFourthAuditC2PromotionEvidenceFailureTaxonomyAndApply`, `TestFourthAuditC2PromotionRetainedQualityEvidenceSurvivesRetentionAndGC`, `TestFourthAuditC2PromotionRetainedQualityEvidenceBlocksWhenJobRecordMissing` (`promotion_eligibility_evidence_test.go`); broader `TestQuality*` suite. | [promotion.md](../../../guides/promotion.md#quality-evidence-contract-and-durability-c2), [quality-gates.md](../../../reference/quality-gates.md) |
| C3 | **Resolved (M10).** Backup snapshots are semantically consistent: dangling job output/ref skew is detected by semantic verification and refused by scheduled backup; concurrent finish/capture skew is prevented by the store write lock/metadata barrier. | **test (verified):** `TestFourthAuditC3BackupDanglingJobOutputFixture`, `TestFourthAuditC3BackupConcurrentJobFinishIsConsistent` (`backup_consistency_c3_test.go`), `TestFourthAuditC3BackupCaptureReferenceSkewFaultsAreRefused` (`backup_properties_test.go`), `TestFourthAuditC3BackupScheduleVerifiesSemanticInconsistency`; broader `TestBackup*` suite. | [backup.md](../../../operations/backup.md#consistent-backup-snapshots), [backup.md](../../../operations/backup.md#semantic-verification) |
| C4 | **Resolved (M10).** Zero-datum jobs classify `legitimate_empty` / `unresolved_pairing` / `configured_empty` / `violating` in `zero_datum.json`; declared quality contracts are evaluated before success settlement and rejection fails without opening/publishing output. | **test (verified):** `TestFourthAuditC4ZeroDatumQualityFixtures` (`zero_datum_quality_test.go`). | [quality-gates.md](../../../reference/quality-gates.md#zero-datum-quality-outcomes) |
| C5 | **Resolved (M10).** Execution, data quality, and publication outcome dimensions are independent and additive; partial-failure output is merged and quality-evaluated against the real failure ratio before publication; default partial policy `retain`, explicit `publish`/`quarantine`, failed gate suppresses production. | **test (verified):** `TestFourthAuditC5JobOutcomeIndependentDimensions`, `TestFourthAuditC5LegacyJobOutcomeDerivedOnRead`, `TestFourthAuditC5JobOutcomeManifestAndWireContract` (`outcome_dimensions_test.go`), `TestFourthAuditC5PartialFailureQualityEvaluationBeforePublication` (`partial_output_quality_test.go`). | [quality-gates.md](../../../reference/quality-gates.md#result-outcome-dimensions-and-versioning), [quality-gates.md](../../../reference/quality-gates.md#partial-failure-and-execution-vs-quality-vs-publication-policy) |
| C6 | **Resolved (M10).** Resumable upload completion is driven by a durable commit operation id; session acknowledgement is reconciled from the commit authority across `never-applied`/`prepared`/`applied`/`unacknowledged` states and crash/persistence-failure windows without duplicate ops or appended bytes. | **test (verified):** `TestFourthAuditC6ResumableUploadCompletionPersistenceFailureFixture`, `TestFourthAuditC6UploadCompletionReconciliationOutcomes`, `TestFourthAuditC6UploadCompletionCrashWindowsAndCommitFinish` (`upload_completion_test.go`). | [streaming-transfer.md](../../../contributing/streaming-transfer.md#resumable-upload-sessions) |
| C7 | **Resolved (M10).** Whole-job deadline/cancellation takes deterministic precedence over slow/late quality, quarantine, egress, and settlement outcomes; timeout evidence is persisted, resources released, and partial output/quarantine not written after expiry; custom quality check timeout/cancel propagates. | **test (verified):** `TestFourthAuditC7DeadlineDuringSlowFailingQualityCheckSettlesTimeout`, `TestFourthAuditC7CancelDuringSlowQualityCheckPropagatesSettlement` (`deadline_quality_regression_test.go`); `TestFourthAuditC7CustomCheckTimeoutBoundedByJobDeadline`, `TestFourthAuditC7CustomCheckCancellationPropagates` (`internal/quality/command_test.go`); `TestFourthAuditC7SettlementDeadlinePrecedenceOverEgressFailure`, `TestFourthAuditC7SettlementDeadlineBeforePublicationPublishesEmptyKilledRevision` (`internal/jobs/settlement_deadline_test.go`). | [deadlines.md](../../../reference/deadlines.md#deterministic-settlement) |
| C8 | **Resolved (M10).** Terminal non-publication dispositions of managed output commits are explicit (`abandoned`/`retained`/`discarded`), never left open; startup recovery converges the crash window; diagnostics/GC/retention/promotion respect managed-commit lifecycle safety. | **test (verified):** `TestFourthAuditC8RejectedQualityJobAbandonsManagedOutputCommit`, `TestFourthAuditC8StartupRecoveryAbandonsTerminalRejectedOpenCommit`, `TestFourthAuditC8ManagedCommitRetainedPartialRecoveryUploadsStagedOutput`, `TestFourthAuditC8ManagedCommitDiscardCleanupIsNonDestructive` (`commit_lifecycle_abandoned_test.go`), `TestFourthAuditC8ManagedCommitDiagnosticsAcrossHealthGCAndPromotion` (`managed_commit_diagnostics_test.go`). | [quality-gates.md](../../../reference/quality-gates.md#managed-output-commit-disposition), [correctness-invariants.md](../../../architecture/correctness-invariants.md) |
| C9 | **Persistence, classification, promotion consumption, and operator/SDK surfaces implemented; deep-check validation pending.** Immutable per-terminal-job revision assessment is persisted write-once under `<state>/assessments/<jobId>.json` before the terminal job record that anchors `assessmentId`/`assessmentHash`; classification precedence, stable reasons, schema/rules versioning, tamper detection, and state-inventory/migration registration are implemented. Promotion plan/apply routes producer eligibility through persisted or legacy-derived assessments (fail-closed on unreadable/tampered/subject-mismatched records) and destination-policy resolution with audited override policy evidence. Job inspect, explain job/commit, promotion plan, CLI, and Go SDK expose the bounded additive assessment summary with redaction. Deep check does not yet validate assessments. | **test (verified):** `TestFourthAuditRevisionAssessmentSuccessPersistedAndImmutable`, `TestFourthAuditRevisionAssessmentPartialFailure`, `TestFourthAuditRevisionAssessmentExecutionFailure`, `TestFourthAuditRevisionAssessmentQualityRejected`, `TestFourthAuditRevisionAssessmentMissingEvidence`, `TestFourthAuditRevisionAssessmentQualitySuccessProductionReady`, `TestFourthAuditRevisionAssessmentZeroDatumNoOutput` (`revision_assessment_test.go`); `TestFourthAuditRevisionAssessmentSealDecodeAndTamperDetection`, `TestFourthAuditRevisionAssessmentClassificationPrecedenceAndReasonSorting` (`internal/assessment/assessment_test.go`); `TestFourthAuditRevisionAssessmentClassificationMatrix` (`internal/assessment/classification_matrix_test.go`); `TestFourthAuditRevisionAssessmentClassificationMatrixCrossFeature` (`revision_assessment_matrix_test.go`); promotion consumption `TestPromotionEligibilityConsumesPersistedAssessment`, `TestPromotionAssessmentFailClosed`, `TestPromotionPlanProducerAssessmentFieldsJSONShape`, `TestPromotionDestinationPolicyMatrix`, `TestPromotionPersistedAssessmentQualityAnchorTamper` (`promotion_policy_matrix_test.go`), `TestDestinationPromotionPolicyMatrix`, `TestPromotionAssessmentEligibilityMatrix` (`internal/promotion/policy_test.go`); operator/SDK surfaces `TestRevisionAssessmentInspectExplainPersisted`, `TestRevisionAssessmentInspectExplainLegacyAbsenceAndUnavailable`, `TestRevisionAssessmentExplainCommitExternalAndAggregate` (`assessment_surfaces_test.go`), `TestRevisionAssessmentSummaryJSONShape` (`client/assessment_test.go`), `TestJobInspectRevisionAssessmentCLI`, `TestRevisionAssessmentCLIRedaction` (`internal/cli/assessment_test.go`); all selected by `make qualify-m10`. | [revision-assessment.md](../../../guides/revision-assessment.md), [ADR 0009](../../../adr/0009-revision-assessment.md), [promotion.md](../../../guides/promotion.md#producer-execution-eligibility-c1), [promotion-quality-recovery-fixtures.md](../../../contributing/promotion-quality-recovery-fixtures.md#revision-assessment-promotion-and-operator-surfaces) |
| C10 | **Implemented (M11).** Strictly read-only deep semantic graph checker over durable state; stable finding codes/severities/allowances, deterministic report ordering/bounds, API `POST /api/v1/check/deep`, Go client `CheckDeep`, CLI `check --deep`, and `backup restore-drill --deep`; metadata-only by default with opt-in `--verify-blobs`. | **test (verified):** `TestPerCheckViolations`, `TestDefaultDoesNotHashAndVerifyBlobsDoes`, `TestAllowancesAndInFlight`, `TestScopesAndErrors`, `TestExplicitJobDeletionAndBackupAllowances`, `TestBoundsAndDeterminism` (`internal/consistency/checks_test.go`); `TestDeepCheckAPIContractAndReadOnly` (`deep_check_api_test.go`); `TestCheckDeepCLIContract` (`internal/cli/check_deep_test.go`); `TestRunDrillDeepValid`, `TestRunDrillDeepViolationAndSkipRecordCheck` (`internal/backup/drill_deep_test.go`). | [deep-check.md](../../../operations/deep-check.md), [ADR 0007](../../../adr/0007-deep-consistency-check.md) |
| C11 | **Design contract only (M11); implementation pending `sandman-77t`.** Durable checksummed reverse-provenance index projection, self-healing rebuild/backfill, and query contracts are specified; no index package, route, or runtime tests in this tree. Current lineage/impact/trace use existing output index/load paths. | **design:** [ADR 0010](../../../adr/0010-reverse-provenance-index.md). No executable provenance-index tests exist yet; see limitations. | [ADR 0010](../../../adr/0010-reverse-provenance-index.md), [trace.md](../../../guides/trace.md), [dataset-analysis.md](../../../guides/dataset-analysis.md) |
| C12 | **Event bus runtime implemented (`sandman-ebj`); connectors, dataset contracts, and workspaces remain design-only.** Durable event emission plus cursor reads/replay, SSE stream, durable subscriptions, webhook retry/dedup/dead-letter, Python/Go client iterators, and state-inventory registration are implemented. Source connector framework/cloud abstraction, versioned dataset contracts/drift, and workspace/environment RBAC remain ADRs/schemas only. | **test (verified):** `TestEventsAPIReadReplayCursorAuthAndRegistry`, `TestEventsCursorExpiredRetentionMetadata`, `TestEventsSSEStreamBacklogLiveAndReconnect`, `TestEventSubscriptionLifecycleAckReplayAndAudit`, `TestWebhookDeliveryRetryDedupOrderedDeadAndRestart` (`event_subscriptions_integration_test.go`), `TestCursor*`/`TestReadPage*` (`internal/events/cursor_test.go`), and Python SDK `tests/unit/test_events_sdk.py`. | [ADR 0012](../../../adr/0012-event-bus.md), [events.md](../../../reference/events.md), [event-bus.schema.json](../../../event-bus.schema.json); design-only: [ADR 0008](../../../adr/0008-source-connectors.md), [cloud-connector-abstraction.md](../../../connectors/cloud-connector-abstraction.md), [ADR 0011](../../../adr/0011-dataset-contracts.md), [ADR 0013](../../../adr/0013-workspace-environments.md) |

## Command results

Observed for this index on 2026-12-21 in the worktree (Go 1.26.5 via
`GOTOOLCHAIN=go1.26.5` for scripts, `CGO_ENABLED=0`; the earlier docs pass had
no `make`, and the M11 targets below were run with `make` in this worktree):

| Command | Result |
| --- | --- |
| M10 qualification gate (`make qualify-m10`) | **PASS**: both component suites passed (`16.7s` wall) |
| Promotion, quality, and recovery C1-C8 and revision-assessment suite (`make test-fourth-audit` / equivalent direct command above) | **PASS**: root `1.421s`, `internal/quality` `0.308s`, `internal/jobs` `0.003s`, `internal/assessment` `0.006s` |
| M10 revision-assessment promotion/operator surface fixtures (`make test-revision-assessment-surfaces` / equivalent direct command above) | **PASS**: root `0.127s`, `internal/promotion` `0.004s`, `internal/cli` `3.808s`, `client` `0.005s` |
| M11 deep-check fixtures (`make test-deep-check` / equivalent direct commands above) | **PASS** |
| `internal/consistency` C10 suite command | **PASS** |
| `TestDeepCheckAPIContractAndReadOnly` | **PASS** |
| `TestCheckDeepCLIContract` | **PASS** |
| `internal/backup` deep-drill commands | **PASS** |
| M11 backup property and fault-injection fixtures (`make test-backup-properties`) | **PASS** |
| M11 bounded benchmark profile (`make benchmark-m11`) | **PASS** |
| Long-chain workflow invariants, boundary faults, and retained-revision provenance (`make test-workflow-invariants`) | **PASS**: `ok sandman` (`2.215s`) |
| `scripts/check-qualification-registry.sh` | **PASS**: `23 features (L1=0, L2=1, L3=3, L4=14, L5=5, L6=0)` with the M10 fixture/gate evidence linked |
| `scripts/qualification-matrix.sh --check` | **PASS**: generated JSON/Markdown up to date (`23 features`, `implemented=23`, `operatorQualified=5`, `releaseQualified=0`) |
| `scripts/benchmark-history-test.sh` | **PASS**: deterministic fixture/self-test suite (`benchmark-history-test: PASS`, including Go budget-config integration when Go is available) |
| `scripts/compat-matrix-test.sh` | **PASS**: offline full matrix/cache/tamper self-test (`5m43.508s`) |
| `scripts/rolling-upgrade-smoke.sh`; `scripts/rollout-rollback-drill.sh` | **PASS**: smoke `rolling-upgrade-smoke: OK` (`713ms` wall); drill `rollout-rollback-drill: OK` (upgrade `246ms`, rollback `254ms`, compatibility probe `passed`, `9590ms` wall including probe) |
| `scripts/sustained-workload.sh` bounded 3-cycle campaign; `scripts/sustained-workload-test.sh` | **PASS**: fresh 2-cycle + resume-to-3 campaign `summary=passed`, 3/3 cycles succeeded, all six checks passed (`totalMs=805/816/845`); self-test `sustained-workload-test: OK` (`5.36s` wall) |
| `scripts/qualify-clean-env.sh --bin <sandman> --samples 3 --output testdata/qualification/clean-env-2026-12-21-cd3f1a2.json` | **PASS**: 3 isolated samples, 6/6 metrics verified, 15/15 operator commands; artifact checked in (`worktreeDirty=false`) |
| Bounded real-binary backup/restore disaster-recovery drill (E19) | **PASS**: `status=success`, state inventory OK, 34/34 files restored, deep check passed; offline extract `3ms`, daemon ready `189ms`, validation `703ms` |
| `internal/migrations` suite + metadata migration fixture subset; `TestCompatibilityMatrix` | **PASS**: `ok sandman/internal/migrations 0.747s`; metadata subset `ok sandman 0.150s`; compatibility matrix `ok sandman 0.434s` |
| `internal/backup` deep-drill tests; backup/restore startup tests | **PASS**: `ok sandman/internal/backup 0.046s`; `ok sandman 0.158s` |
| `scripts/qualify-clean-env-test.sh` | **PASS**: offline stub fixtures plus real isolated integration sample (`qualify-clean-env-test: OK`, `41.2s` wall) |
| `scripts/qualification-matrix-test.sh` | **PASS**: `qualification-matrix-test: OK` |
| `scripts/check-lifecycle-docs-policy.sh` | **PASS**: static link/anchor checks plus state-ownership/lifecycle Go guards (`lifecycle-docs-policy: OK`) |
| `CGO_ENABLED=0 go test -count=1 -timeout 10m . ./internal/... ./cli/... ./client/...` | **PASS**: all 33 packages `ok` (`89.6s` wall; root `38.8s`, `internal/cli` `19.1s`, `internal/promotion` `0.006s`, `internal/assessment` `0.005s`) |

Race, container-backed conformance, Docker, and live-cluster suites were not
re-run for this documentation pass; their established wiring and historical-execution
evidence remain in [release-qualification.md](../../../contributing/release-qualification.md) and
[test-environment.md](../../../contributing/test-environment.md). The independent
post-implementation recheck on `377101e` (2026-12-21), including observed
bounded gate results, security/hygiene checks, and current unrun limitations,
is recorded in [`promotion-quality-recovery-gate-recheck.md`](recheck-2026-12-21.md).

## Benchmark evidence and limitations

Canonical benchmark records remain:

- [`benchmark-baselines.md`](../../../contributing/benchmark-baselines.md): M6 large-scale measured
  single-sample baselines with raw JSONL under `testdata/benchmarks/`.
- [`benchmarks.md`](../../../contributing/benchmarks.md): benchmark matrix, B9 backfill scaling,
  large-scale scenarios, optimization passes, and budget policy.
- [`benchmark-history.md`](../../../contributing/benchmark-history.md): provenance-bearing
  release-over-release history/comparison/report tooling; checked-in entries
  are the v0.3.25 (`73b557c`) captures, with no v0.3.29/current release
  capture.
- `scripts/benchmark-budgets/{smoke,full,m11}.yaml` and
  `scripts/check-benchmark-budgets`; `scripts/benchmarks.sh`.
- Audit C9 index/query workloads: `BenchmarkIndexQuery` (100k jobs, 10k
  revisions, 100-stage DAG, 1,000 consumers, 1M compare entries) with raw
  smoke/full JSONL artifacts under
  `testdata/benchmarks/index-query-{smoke,full}-cd3f1a2.jsonl`, measured
  results/limits/caveats and budget-profile rules in
  [`benchmarks.md`](../../../contributing/benchmarks.md#indexquery-benchmark-fixtures).
- Operations benchmark workloads: `BenchmarkFourthAuditOps` (provenance
  indexes, deep check, connectors, events, dataset explorer, usage queries)
  with bounded smoke/full fixtures, measured single-sample results and
  smoke/full budget rules in
  [`benchmarks.md`](../../../contributing/benchmarks.md#operations-benchmarks) and
  [`benchmark-baselines.md`](../../../contributing/benchmark-baselines.md#operations-baselines-2026-12-21);
  raw artifacts under
  `testdata/benchmarks/fourth-audit-ops-{smoke,full}-b5ebb5a.jsonl`.
- M11 bounded smoke transfer/indexed fixtures, the bounded `BenchmarkIndexQuery`
  and `BenchmarkFourthAuditOps` workloads, and transfer fault scenarios run
  via `make benchmark-m11` and evaluate `m11.yaml`; full qualification metrics
  remain opt-in via `SANDMAN_BENCH_QUALIFY_METRICS`, while CI runs the bounded
  smoke/M11 benchmark gates and budget config validation only.

Promotion, quality, and recovery C9 index/query changes added bounded smoke and full-size
single-sample captures on `/tmp` tmpfs in this worktree, not a clean-runner
full re-baseline. Recorded evidence and limits therefore remain:

 - **Measured baselines are single-sample and environment-limited:** the M6
   full captures ran on near-full ext4 (~11-12 GiB free), which distorts
   storage-bound scenarios; the 1M `PublicationRecovery` run emitted verified
   metrics but had no final PASS line before wrapper-timeout cleanup. The C9
   index/query full captures (100k jobs, 10k revisions, 100-stage DAG, 1,000
   consumers, 1M compare entries) are single-sample `/tmp` tmpfs worktree
   measurements: full compare took ~11.1 s, ~859 MB process peak RSS, and
   ~1.88 GB cumulative allocation; they verify zero query-time rebuilds/scans
   and exact counts but are not clean-runner qualification. Do not cite these
   as clean-runner qualification.
- **Unrun full targets remain deferred:** 1M `RetentionSweep` (only 100k
  tmpfs override measured), full `TriggerRecovery` sizes (optional/advisory),
  full 1M ext4 post-optimization re-measurement, `BenchmarkResolveView100kHistory`
  (not in tree; nightly emits a notice until `sandman-wcb.9.3`), and the full
  50 GiB file / 8 GiB cgroup streaming qualification (only scaled 1 GiB
  materialization evidence exists; see [streaming-transfer.md](../../../contributing/streaming-transfer.md)).
- **No clean-runner full re-baseline:** full-profile budgets remain initial
  generous ceilings derived from the caveated captures; re-baseline before
  tightening tolerances.
- **History tool covers existing captures only:** `scripts/benchmark-history-test.sh`
  deterministically tests record/compare/report and tamper rejection; it does
  not produce new measurements. Checked-in history is v0.3.25 only.

## Compatibility evidence and limitations

- **Contract-fixture compatibility matrix:** `make test-compatibility`
  (`CGO_ENABLED=0 go test -count=1 -timeout 5m -run '^TestCompatibilityMatrix' .`)
  plus `testdata/compatibility/expected-outcomes.json` and
  reconstructed migration fixtures in `testdata/migrations/`. Covers old/new
  CLI/daemon/worker wire and state compatibility; see [compatibility.md](../../../reference/compatibility.md).
- **Released-binary harness:** offline deterministic self-test
  `make test-compatibility-binary` (`scripts/compat-matrix-test.sh`) is wired
  into CI correctness and `release-qualify`; the real network/Docker matrix
  (`scripts/compat-matrix.sh` / `make test-compatibility-releases`) is opt-in
  and scheduled in `.github/workflows/compatibility-releases.yml`.
- **Observed released-binary run:** `testdata/compatibility/binary-matrix-observed-v0.3.30-v0.3.31.json`
  records 43 cases: 33 pass, 8 expected-fail, 2 unsupported, 0 mismatches
  against actual v0.3.30/v0.3.31 assets on linux-amd64; timings are single-host
  observations, not thresholds. Active-job cases require local Docker and the
  configured alpine image; missing prerequisites record `unsupported` rather
  than a fabricated pass.
- **Additive promotion, quality, and recovery record fields:** C2 quality contract/mirror, C5
  outcome dimensions (additive/`omitempty` with legacy derivation on read), C6
  upload `operationId`/completion session fields, and C8 managed-commit
  `lifecycle`/`managedJobId` are additive schemaVersion-1 fields; legacy
  records remain readable and unknown fields are ignored per compatibility
  rules. C9 assessments persist under `<state>/assessments/<jobId>.json` with
  additive job-record `assessmentId`/`assessmentHash` anchors; legacy terminal
  jobs derive a read-only assessment on read. Deep-check report and
  restore-drill deep fields are additive (`schemaVersion: 1`).
- **Limitations:** no retained old-release binaries are executed in the
  deterministic contract matrix (it pins extracted wire/record contracts);
  the released-binary observed pair is v0.3.30/v0.3.31, not current
  v0.3.42; C9 assessment persistence/promotion/operator surfaces have no
  released-binary observation (persisted assessments are additive
  schemaVersion-1 state and legacy jobs derive on read), and C10-C12
  features have no released-binary compatibility evidence because they are
  newer, partially implemented, or design-only. Newer record schema versions
  are refused or reported explicitly rather than silently accepted.

## Qualification and operator evidence (M13)

- **Promotion, quality, and recovery operator acceptance:** [promotion-quality-recovery-acceptance.md](acceptance.md)
  covers these workflows (C1/C2 promotion eligibility and quality
  evidence, C3/C10 backup consistency and deep consistency check, C4/C5/C8
  quality outcomes and managed commits, C6 resumable upload completion, C7
  deadline precedence, C9 persistence/promotion/operator surfaces with
  deep-check validation deferred, and C11/C12 deferred/design-only contracts)
  and indexes the canonical runbooks. It is an operator procedure, not a
  live-run pass; C9 deep-check validation and C11/C12 remain explicitly
  deferred/design-only.
- **Feature qualification registry/matrix:** [qualification-levels.md](../../../contributing/qualification-levels.md),
  [qualification-registry.json](../../../qualification-registry.json),
  [qualification-matrix.md](../../../contributing/qualification-matrix.md). Checks:
  `scripts/check-qualification-registry.sh` (verified PASS: 23 features;
  L2=1, L3=3, L4=14, L5=5, L6=0) and `scripts/qualification-matrix.sh --check`
  (verified PASS: JSON/Markdown up to date). The registry records **L5=5**
  for the workflows covered by the checked-in clean-environment artifact
  (`dataset-promotion`, `local-project-workflows`, `backup-restore`,
  `recovery-transactions`, `observability-diagnostics`) and **L6=0** — no
  feature is claimed release-qualified without a recorded release
  review/checklist signoff.
- **Real daemon/CLI and multi-machine/mixed-version evidence:**
  [qualification-evidence.md](../../../contributing/qualification-evidence.md) records the
  2026-12-21 evidence collection with commands, results, and limitations:
  real CLI/daemon workflow E2E, loopback conformance subset, isolated clean-env
  operator sample, one-cycle sustained workload, Python SDK real-daemon
  integration, MCP fault/concurrency tests, mixed-version contract matrix,
  rollout/rollback drills, and the recorded v0.3.30/v0.3.31 released-binary
  observation. Docker, live-cluster, second-host, and network asset runs remain
  explicit limitations. A later bounded measurement on revision `e9b85f3`
  records a resumed two-cycle sustained campaign (E13) and transfer smoke plus
  fault scenarios (E14) in [qualification-evidence.md](../../../contributing/qualification-evidence.md);
  full transfer scales and multi-day campaigns remain unrun. A current-tree
  (`cd3f1a2`) bounded pass records E15-E19: a three-cycle sustained campaign,
  refreshed stub rollout/rollback drills, migration interruption/compatibility
  tests, a checked-in three-sample clean-environment baseline, and a real-binary
  backup/verify/deep-drill/offline-restore/restart DR drill; see
  [qualification-evidence.md](../../../contributing/qualification-evidence.md). This pass promotes
  `mcp-context-packs` to L4 using the malformed-frame/disconnect/concurrency/SSE
  boundary tests; `python-sdk` remains L2 because the real-daemon integration
  suite is still opt-in and not wired into the default CI gate.
- **Operator experience and clean environment:** [operator-experience-metrics.md](../../../contributing/operator-experience-metrics.md)
  and [clean-environment-qualification.md](../../../contributing/clean-environment-qualification.md)
  define the six-workflow/15-command baseline and `scripts/qualify-clean-env.sh`.
  These are opt-in measurement procedures, not per-PR timing gates. A
  three-sample isolated capture is checked in at
  [`testdata/qualification/clean-env-2026-12-21-cd3f1a2.json`](../../../../testdata/qualification/clean-env-2026-12-21-cd3f1a2.json)
  (E18: 15/15 commands, 6/6 metrics verified, `worktreeDirty=false`), so L5 is
  recorded for the covered workflows with explicit manual/stopwatch limitations;
  L6 remains unearned because no feature-level release review/checklist signoff
  is recorded.
- **Sustained workload:** [sustained-workload.md](../../../contributing/sustained-workload.md) and
  `scripts/sustained-workload.sh` provide a resumable multi-day campaign plus
  `scripts/sustained-workload-test.sh` smoke test. Bounded one-, two-, and
  three-cycle measurements and follow-up architecture choices are recorded in
  [sustained-workload.md](../../../contributing/sustained-workload.md#bounded-measured-smoke-results-2026-12-21)
  and [qualification-evidence.md](../../../contributing/qualification-evidence.md) (E13/E15); the
  multi-day campaign has **not** been executed.
- **Upgrade/rollback, migration recovery, and disaster recovery:**
  [rolling-upgrades.md](../../../operations/rolling-upgrades.md),
  [rollout-rollback-drill.md](../../../contributing/rollout-rollback-drill.md),
  [upgrade-recovery.md](../../../operations/upgrade-recovery.md), [backup.md](../../../operations/backup.md), and
  [qualification-evidence.md](../../../contributing/qualification-evidence.md) (E16-E19) record
  refreshed stub-fleet rolling upgrade/rollback timings (upgrade `246ms`,
  rollback `254ms`), migration interruption/refusal/compatibility tests, and a
  bounded real-binary backup/verify/deep-drill/offline-restore/restart DR drill
  with observed timings. Live-cluster scheduling, off-host archive copy,
  retained-old-binary execution, and multi-day soak remain unrun/manual.
- **Document-intelligence reference:** [reference-document-intelligence.md](../../../guides/reference-document-intelligence.md)
  and `scripts/document-intelligence-reference-test.sh` cover the reference
  project/CI qualification; this is reference-project evidence, not a new
  runtime connector/contract feature.

## Explicit limitations and deferred items

1. **C9 deep-check validation remains pending.** Durable immutable
   revision-assessment persistence, classification, state-inventory/migration
   wiring, deterministic fixtures, promotion eligibility/destination-policy
   consumption, and operator/SDK assessment summaries exist
   (`internal/assessment`, `revision_assessment.go`,
   `revision_assessment_test.go`, `internal/assessment/assessment_test.go`,
   `promotion_assessment.go`, `promotion_policy_matrix_test.go`,
   `internal/promotion/policy_test.go`, `assessment_surfaces_test.go`,
   `internal/cli/assessment_test.go`, `client/assessment_test.go`), all
   selected by `make qualify-m10`. Deep check does not yet validate
   assessments; do not claim that integration as verified.
2. **C11 reverse provenance index is design-only.** No durable
   `provenance.jsonl` projection, rebuild/backfill path, or query API exists
   in this tree (pending `sandman-77t`); lineage/impact/trace use existing
   index/load paths.
3. **C12 adoption/integration contracts are partially implemented.** The
   durable event bus runtime (emission, cursor reads/replay, SSE, durable
   subscriptions, webhook retry/dedup/dead-letter, Python/Go client
   iterators) is implemented and tested. Source connectors (including cloud
   connector abstraction), dataset contracts/drift, and the
   workspace/environment model remain ADRs and schemas only — no connector
   runtime, contract evaluator/bindings, or workspace state/RBAC
   implementation — and must not be claimed as implemented features.
4. **Deep check C10 limits:** metadata-only by default (`--verify-blobs` is
   opt-in and bounded); never reads/compares secret values; does not
   re-execute quality checks/transforms, probe images, recompute promotions,
   or require historical promotion head equality; triggers, notifications,
   quotas, backfills, transactions, and worker caches are outside the core v1
   node/edge set; live scans are best-effort relative to concurrent mutations
   (immutable extracted archives are deterministic); hitting deterministic
   scan bounds marks the report incomplete/failed rather than clean.
 5. **Benchmark limits:** no clean-runner full re-baseline; unrun 1M
   `RetentionSweep`, full `TriggerRecovery`, full 50 GiB / 8 GiB streaming
   qualification, full 100 GiB / 1M-file transfer qualification,
   post-optimization 1M ext4 re-measurement, and missing
   `BenchmarkResolveView100kHistory`; history captures stop at v0.3.25; M6
   baselines are single-sample on near-full ext4 with the publication-recovery
   cleanup caveat. Bounded transfer smoke/fault measurements (E14) are recorded
   in [benchmarks.md](../../../contributing/benchmarks.md#transfer-qualification-fixtures-100-gib-object--1m-small-files);
   C9 index/query smoke/full fixtures and measured results/limits are recorded
   in [benchmarks.md](../../../contributing/benchmarks.md#indexquery-benchmark-fixtures)
   (single-sample `/tmp` tmpfs captures, not clean-runner qualification).
6. **Compatibility limits:** deterministic matrix pins extracted contracts
   (no old binaries); released-binary observed evidence is v0.3.30/v0.3.31 on
   linux-amd64; real network/Docker matrix is opt-in; unsupported old-daemon
   endpoints/features fail explicitly (no silent fallback).
7. **Qualification limits:** L5 clean-environment qualification is recorded
   only for the five features whose workflows are covered by the checked-in
   three-sample artifact (E18), with explicit manual/stopwatch limitations
   (Docker quickstart, dashboard, live restore/off-host copy, live crash/restart,
   promotion rollback, multi-day soak); L6 release-gate qualification is
   unearned for every feature because no feature-level release
   review/checklist signoff is recorded. Bounded upgrade/rollback, migration,
   DR, and three-cycle sustained evidence (E15-E19) is recorded, but the
   multi-day sustained campaign and live-cluster drills remain unrun.
8. **C6 crash windows** are injected at documented persistence/commit
   failpoints in-process, not arbitrary process kills; C7 uses a 200 ms
   deadline with jitter-tolerant bounds.
