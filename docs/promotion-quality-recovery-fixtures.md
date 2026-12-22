# Promotion, quality, and recovery reproduction fixtures (C1-C8, revision assessment, and qualification surfaces)

This document maps the promotion, quality, and recovery correctness findings
**C1-C8** and the qualification revision-assessment/promotion/operator
surface contracts to fixed invariant, permanent regression fixtures, and the
deterministic in-process tests that carry the finding in `go test` output.
The broader verification evidence index (C1-C12, benchmarks, compatibility,
and limitations) is in
[`promotion-quality-recovery-verification.md`](promotion-quality-recovery-verification.md);
the operator acceptance checklist and runbook index are in
[`promotion-quality-recovery-acceptance.md`](promotion-quality-recovery-acceptance.md); scope, provenance,
and explicit deferrals are in
[`promotion-quality-recovery-scope-and-deferrals.md`](promotion-quality-recovery-scope-and-deferrals.md); runtime guarantee
boundaries are in
[`correctness-invariants.md`](correctness-invariants.md#11-promotion-quality-backup-and-recovery-guarantees-c1-c12).

The C1-C8 fixtures and the immutable revision-assessment fixtures are
ordinary Go tests in the root and focused packages (`internal/quality`,
`internal/jobs`, `internal/assessment`). Every fixture name carries the
`TestFourthAudit` prefix with its finding (`C1`-`C8`) or
`RevisionAssessment`, so `make test-fourth-audit` selects the dedicated
suite and a failure names the finding and invariant test. The M10
promotion/destination-policy and operator/SDK assessment summary fixtures
(`TestRevisionAssessment*`, promotion/assessment tests) are selected by
`make test-revision-assessment-surfaces`, and `make qualify-m10` aggregates
both bounded suites. They do not require
Docker, Kubernetes, network access, or external services. `-count=1` defeats
the test cache, so a cached pass cannot hide a regression.

## Commands

```sh
# Shared M10 qualification gate (aggregate; runs both suites below)
make qualify-m10

# C1-C8 and revision-assessment permanent fixtures
make test-fourth-audit
# equivalent direct invocation (bounded, deterministic, in-process):
CGO_ENABLED=0 go test -count=1 -timeout 5m -run '^TestFourthAudit' \
  . ./internal/quality ./internal/jobs ./internal/assessment

# Revision-assessment promotion/destination-policy and operator/SDK surfaces
make test-revision-assessment-surfaces
CGO_ENABLED=0 go test -count=1 -timeout 5m \
  -run '^(TestRevisionAssessment.*|TestPromotionEligibilityConsumesPersistedAssessment|TestPromotionAssessmentFailClosed|TestPromotionPlanProducerAssessmentFieldsJSONShape|TestPromotionDestinationPolicyMatrix|TestPromotionPersistedAssessmentQualityAnchorTamper|TestDestinationPromotionPolicyMatrix|TestPromotionAssessmentEligibilityMatrix)$' \
  . ./internal/promotion ./internal/cli ./client

# Broader existing suites covering the same contracts
CGO_ENABLED=0 go test -count=1 -timeout 5m -run '^TestBackup' .
CGO_ENABLED=0 go test -count=1 -timeout 5m -run '^TestQuality|^TestZeroDatum' .
```

`make qualify-m10` is the shared bounded M10 gate. It runs as the **M10
correctness, revision-assessment, and promotion qualification** step in the
`correctness` job of `.github/workflows/go.yml` on every push and pull
request, in the nightly `m10-qualification` job, in the release workflow's
`m10-qualification` job (which the `release` job depends on), in
`make release-qualify` (as a direct dependency, so the C1-C8 and surface
fixtures run once), and in `scripts/release-check.sh`. It has no retry or
`continue-on-error`; a failure names the finding (`C1`-`C8`),
revision-assessment invariant, or surface/policy contract test. Both suites
are in-process (local process runner and package seams), bounded to a
5-minute timeout each, and currently run in seconds locally.

Saved output from the targeted fixture commands run for this index is in
[`promotion-quality-recovery-verification.md`](promotion-quality-recovery-verification.md#command-results).

## Fixture mapping C1-C8

| Finding | Fixed invariant | Permanent fixture test(s) | File | Deterministic fixture and evidence |
| --- | --- | --- | --- | --- |
| C1 | Promotion planning enforces producer execution eligibility for every contributing producer: failed/killed/skipped/partial/quality-rejected producers and missing or invalid producer evidence block under `require`; an explicit bounded audited override is required to recover, and override input is part of the request/plan hash and audit manifest. | `TestFourthAuditC1PromotionFailedProducerFixtureBlockedByDefault`, `TestFourthAuditC1PromotionProducerEligibilityStateMatrix`, `TestFourthAuditC1PromotionAuditedOverride` | `promotion_eligibility_evidence_test.go` | Builds promotion fixtures for failed/partial/killed/skipped/running/queued/quality-rejected producers and missing/wrong/tampered evidence, asserts default refusal with structured `producer:<jobId>` checks and blocking reasons, verifies the validation/producer matrix, and exercises the explicit `override{actor,reason}` path including idempotency conflict and persisted audit evidence. Design: [`promotion.md`](promotion.md#producer-execution-eligibility-c1). |
| C2 | A declared quality contract is bound to producing execution/revision identity and persisted in the job record, embedded report, and protected mirror; plan/apply distinguish `absent_policy`/`passed`/`failed`/`unavailable`/`wrong_revision`/`mismatched_hash`, block missing/tampered evidence under `require`, and survive retention/GC and deletion of the job scratch/record. | `TestFourthAuditC2PromotionQualityContractPersistedAndPlanEvidence`, `TestFourthAuditC2PromotionEvidenceFailureTaxonomyAndApply`, `TestFourthAuditC2PromotionRetainedQualityEvidenceSurvivesRetentionAndGC`, `TestFourthAuditC2PromotionRetainedQualityEvidenceBlocksWhenJobRecordMissing` | `promotion_eligibility_evidence_test.go` | Creates real quality-gated jobs and promotion plans, verifies contract/report/mirror persistence and hashes, mutates each evidence failure class, asserts HTTP 422 refusal and persisted rejected audit record on apply, runs retention/GC over the producer job, and verifies the protected mirror still blocks unverified evidence when the job record is absent. Design: [`promotion.md`](promotion.md#quality-evidence-contract-and-durability-c2). |
| C3 | Backup/restore snapshots are semantically consistent: a finished job cannot reference an output commit absent from the archive, concurrent job finish/publication cannot produce reference skew, and semantic verification/scheduled backups reject dangling refs instead of accepting a manifest-valid archive. | `TestFourthAuditC3BackupDanglingJobOutputFixture`, `TestFourthAuditC3BackupConcurrentJobFinishIsConsistent`, `TestFourthAuditC3BackupCaptureReferenceSkewFaultsAreRefused`, `TestFourthAuditC3BackupScheduleVerifiesSemanticInconsistency` | `backup_consistency_c3_test.go`, `backup_properties_test.go` | Seeds the exact C3 skew (finished job record naming a missing output commit), asserts semantic verification rejects it, exercises the store write lock/metadata barrier while a job finishes during capture, injects reference-skew faults for the property harness, and verifies scheduled backups verify semantic consistency before publishing. Design: [`backup.md`](backup.md#consistent-backup-snapshots). |
| C4 | Zero-datum jobs are classified explicitly instead of silently succeeding for every reason: `legitimate_empty`, `unresolved_pairing`, `configured_empty`, and `violating` are persisted in `zero_datum.json`; a declared quality contract is evaluated against the empty dataset before success settlement and a rejecting contract fails without opening/publishing an output commit. | `TestFourthAuditC4ZeroDatumQualityFixtures` | `zero_datum_quality_test.go` | Runs four fixtures against pipelines with/without quality blocks: empty glob with no quality block, quality rejection of empty output, quality configuration accepting empty output, and a multi-input empty side with quality rejection; asserts the persisted zero-datum category, job state/reason, quality evidence, and absence of production branch movement. Design: [`quality-gates.md`](quality-gates.md#zero-datum-quality-outcomes). |
| C5 | Execution, data quality, and publication are independent outcome dimensions in the result model/JSON contract and never overwrite each other; partial-failure output is merged and quality-evaluated against the real failed-datum ratio before publication, with default partial policy `retain`, explicit `publish`/`quarantine`, and fail-closed rejection. | `TestFourthAuditC5JobOutcomeIndependentDimensions`, `TestFourthAuditC5LegacyJobOutcomeDerivedOnRead`, `TestFourthAuditC5JobOutcomeManifestAndWireContract`, `TestFourthAuditC5PartialFailureQualityEvaluationBeforePublication` | `outcome_dimensions_test.go`, `partial_output_quality_test.go` | Table-drives terminal record combinations across success/partial/failure/cancelled plus quality passed/rejected/unavailable and publication published/quarantined/retained/suppressed; verifies legacy derivation, manifest/wire JSON; then runs two-datum partial-failure pipelines and asserts `maxFailureRatio` rejection quarantines/suppresses while an allowing ratio records passed quality and publishes only per explicit policy. Design: [`quality-gates.md`](quality-gates.md#result-outcome-dimensions-and-versioning). |
| C6 | Resumable upload completion is durable across the crash/persistence-failure windows: a commit operation carries a durable completion operation id; session metadata is acknowledged from the commit authority; `never-applied`, `prepared`, `applied`, and `unacknowledged` states reconcile idempotently across restart/retry with exactly one commit op and unchanged committed bytes. | `TestFourthAuditC6ResumableUploadCompletionPersistenceFailureFixture`, `TestFourthAuditC6UploadCompletionReconciliationOutcomes`, `TestFourthAuditC6UploadCompletionCrashWindowsAndCommitFinish` | `upload_completion_test.go` | Reproduces the original persistence failure after the commit op/CAS object applied while session metadata stayed stale and the staged part was gone; retries complete and asserts one op/unchanged bytes. Table-drives all four reconciliation states across restarts; injects failpoints around verify/prepare/CAS move/commit save/session acknowledgement/commit finish and asserts convergence without duplicate append or object. Design: [`streaming-transfer.md`](streaming-transfer.md#resumable-upload-sessions). |
| C7 | Whole-job deadline/cancellation takes deterministic precedence over quality evaluation and late egress/settlement outcomes: an expired deadline interrupts slow quality checks, settles `killed` with timeout evidence, releases resources, writes no quarantine, and never publishes partial output; custom quality check timeouts/cancellation propagate through the shared context. | `TestFourthAuditC7DeadlineDuringSlowFailingQualityCheckSettlesTimeout`, `TestFourthAuditC7CancelDuringSlowQualityCheckPropagatesSettlement`, `TestFourthAuditC7CustomCheckTimeoutBoundedByJobDeadline`, `TestFourthAuditC7CustomCheckCancellationPropagates`, `TestFourthAuditC7SettlementDeadlinePrecedenceOverEgressFailure`, `TestFourthAuditC7SettlementDeadlineBeforePublicationPublishesEmptyKilledRevision` | `deadline_quality_regression_test.go`, `internal/quality/command_test.go`, `internal/jobs/settlement_deadline_test.go` | A 200 ms job deadline expires during a slow failing custom quality check and asserts bounded elapsed time, `killed`/`timedOut`, timeout reason/evidence precedence, interrupted report, and no quarantine write; cancellation-during-quality settles promptly; package-level checks pin custom-check deadline bounding/cancellation and settlement precedence over egress failure or before publication. Design: [`deadlines.md`](deadlines.md#deterministic-settlement). |
| C8 | A quality-rejected/suppressed/quarantined job that opened a managed output commit transitions it to an explicit terminal `abandoned` lifecycle (never leaving an open commit as production head); partial `retain` uploads staged output into a retained finished commit; discard cleanup is non-destructive; startup recovery reconciles the terminal-rejection/open-commit crash window; abandoned commits are excluded from orphan failures and remain protected under GC/retention. | `TestFourthAuditC8RejectedQualityJobAbandonsManagedOutputCommit`, `TestFourthAuditC8StartupRecoveryAbandonsTerminalRejectedOpenCommit`, `TestFourthAuditC8ManagedCommitRetainedPartialRecoveryUploadsStagedOutput`, `TestFourthAuditC8ManagedCommitDiscardCleanupIsNonDestructive`, `TestFourthAuditC8ManagedCommitDiagnosticsAcrossHealthGCAndPromotion` | `commit_lifecycle_abandoned_test.go`, `managed_commit_diagnostics_test.go` | Runs a quality-rejecting pipeline and asserts the opened output commit is `finished=true`, `lifecycle=abandoned`, production head unchanged, and writes/finish refused; simulates a crash-window terminal job with still-open managed commit and restarts; verifies retained partial output is uploaded then finished, discarded cleanup retains record/ops/blobs, and health/GC/promotion diagnostics expose lifecycle counts and protected evidence. Design: [`quality-gates.md`](quality-gates.md#managed-output-commit-disposition). |

## Revision assessment fixtures

The immutable revision-assessment persistence and classification rules
([`revision-assessment.md`](revision-assessment.md),
[`ADR 0009`](adr/0009-revision-assessment.md)) run in the same dedicated
target under the `TestFourthAuditRevisionAssessment...` prefix:

| Invariant | Permanent fixture test(s) | File |
| --- | --- | --- |
| Terminal success writes an immutable assessment before the job record, anchors `assessmentId`/`assessmentHash`, and preserves it across job deletion. | `TestFourthAuditRevisionAssessmentSuccessPersistedAndImmutable` | `revision_assessment_test.go` |
| Partial failure, execution failure, quality rejection, missing/tampered evidence, verified quality success, and zero-datum/no-output outcomes classify deterministically with stable blocking/warning reasons. | `TestFourthAuditRevisionAssessmentPartialFailure`, `TestFourthAuditRevisionAssessmentExecutionFailure`, `TestFourthAuditRevisionAssessmentQualityRejected`, `TestFourthAuditRevisionAssessmentMissingEvidence`, `TestFourthAuditRevisionAssessmentQualitySuccessProductionReady`, `TestFourthAuditRevisionAssessmentZeroDatumNoOutput` | `revision_assessment_test.go` |
| Canonical sealing/digest tamper detection and classification precedence/reason ordering are enforced by the assessment package. | `TestFourthAuditRevisionAssessmentSealDecodeAndTamperDetection`, `TestFourthAuditRevisionAssessmentClassificationPrecedenceAndReasonSorting` | `internal/assessment/assessment_test.go` |
| Every classification and listed policy scenario pins `productionEligible`, exact blocking reasons, and warnings in the pure classifier and the promotion projection. | `TestFourthAuditRevisionAssessmentClassificationMatrix` | `internal/assessment/classification_matrix_test.go` |
| Success, failed partial, killed, rejected, missing quality, quarantined, manual dataset/run, and historical replay policies classify deterministically end to end and agree with persisted summaries and promotion eligibility. | `TestFourthAuditRevisionAssessmentClassificationMatrixCrossFeature` | `revision_assessment_matrix_test.go` |

## Revision-assessment promotion and operator surfaces

These fixtures are selected by `make test-revision-assessment-surfaces` (and
therefore `make qualify-m10`):

| Invariant | Permanent fixture test(s) | File |
| --- | --- | --- |
| Promotion eligibility consumes sealed persisted assessments, fails closed on unavailable/tampered/subject-mismatched records, derives legacy assessments for unassessed terminal jobs, re-verifies quality report-hash anchors, and exposes additive producer fields in the plan JSON. | `TestPromotionEligibilityConsumesPersistedAssessment`, `TestPromotionAssessmentFailClosed`, `TestPromotionPlanProducerAssessmentFieldsJSONShape`, `TestPromotionPersistedAssessmentQualityAnchorTamper` | `promotion_policy_matrix_test.go` |
| Pure destination environment policy resolves defaults/floors, `allowEmpty`, `requireContracts`, and override authorization; HTTP plan/apply enforce `promotion_override_not_allowed` and record policy source/override evidence. | `TestDestinationPromotionPolicyMatrix`, `TestPromotionAssessmentEligibilityMatrix` | `internal/promotion/policy_test.go`; `TestPromotionDestinationPolicyMatrix` in `promotion_policy_matrix_test.go` |
| Job inspect, explain job, and explain commit expose bounded persisted/legacy/absent/external/aggregate assessment summaries without silently substituting a derived decision for a referenced missing/corrupt/mismatched record. | `TestRevisionAssessmentInspectExplainPersisted`, `TestRevisionAssessmentInspectExplainLegacyAbsenceAndUnavailable`, `TestRevisionAssessmentExplainCommitExternalAndAggregate` | `assessment_surfaces_test.go` |
| CLI and Go SDK render the additive assessment summary JSON shape, human absence line, and redact credential-shaped sentinel values in assessment reasons/messages. | `TestJobInspectRevisionAssessmentCLI`, `TestRevisionAssessmentCLIRedaction`, `TestRevisionAssessmentSummaryJSONShape` | `internal/cli/assessment_test.go`, `client/assessment_test.go` |

## Boundaries

- These fixtures exercise production seams in-process with the process runner
  or direct store/daemon helpers; they do not start Docker, Kubernetes, or
  external services.
- C6's crash-window fixture injects the documented persistence/commit
  failpoints rather than killing a real process at arbitrary instruction
  points; the durable op authority and retry reconciliation path it pins are
  the same state transitions a real crash/short-write surfaces.
- C7 uses a 200 ms wall-clock deadline so the test stays fast; elapsed bounds
  allow scheduler jitter while still failing an unbounded wait.
- C1/C2 evidence fixtures create real daemon state and HTTP handlers; C3
  semantic verification covers authoritative reference consistency, not backup
  media corruption (covered by separate checksum/verify tests).
- Revision-assessment persistence/classification is covered above, and
  promotion eligibility consumption, destination-policy/override matrices,
  and operator/SDK assessment summaries are covered in the M10 surface
  section and `make qualify-m10`; C9's deep-check validation remains pending.
  Design-contract findings C11-C12 have no C1-C8 reproduction fixtures; their
  evidence status and explicit limitations are recorded in
  [`promotion-quality-recovery-verification.md`](promotion-quality-recovery-verification.md).
