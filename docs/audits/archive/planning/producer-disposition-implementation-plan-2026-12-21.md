# Producer-disposition implementation and test plan (archived planning record)

> [!NOTE]
> Archived engineering record (frozen history). This is historical planning and
> test-matrix scaffolding split out of [`producer-disposition-design.md`](../../../architecture/producer-disposition-design.md).
> It is not current product or operator documentation and is not part of the
> durable design contract. See the [archive index](../README.md) for provenance;
> the durable design remains in that active design record.

Original status: planning/test-matrix sections of the producer-disposition design
record, dated 2026-12-21. Work-package labels, bead IDs, commit references, and
planned test names are preserved below as historical evidence.

## 12. Test matrix mapping (A1, A3–A9)

Permanent tests should be deterministic (no wall-clock assertions), isolated,
and full-suite-safe. They must assert both the disposition record and the
promotion plan/apply output; output revision IDs and file contents must remain
unchanged in deletion/GC/restore scenarios.

| Work package | Required test focus | Planned permanent test names / assertions |
| --- | --- | --- |
| **A1** (`sandman-4c0g.1.1`) | Audit sequence: no-quality pipeline with one success + one failure, partial retained output; promotion blocked under `require` before deletion; delete producing job through normal `deleteJob`; output revision/contents unchanged; promotion still blocked with producer failed/partial/missing/unavailable evidence; apply remains 422 and destination head unchanged. Reference commit test: `TestFifthAuditProducerDeletionCannotBypassPromotionValidation` from `4d989b1:producer_disposition_promotion_test.go` (do not modify production/tests in A2). | `TestFifthAuditProducerDeletionCannotBypassPromotionValidation` (A1): before: `producer_failed`+`partial_output`+`quality/absent_policy`, `validation_failed`, 422; delete job; after: `applyable:false`, blocking `validation_failed`/`validation_unavailable`, evidence includes `producer` + `failed`/`partial_output`/`missing`/`unavailable`, 422, head unchanged, commit/contents byte-identical. |
| **A3** (`sandman-4c0g.1.3`) | Atomic/idempotent persistence on every terminal path; disposition durable no later than output revision visibility; crash/restart; independent of job directory; correct completeness and reason. | `TestProducerDispositionSuccessPublishesCompleteRecord`; `TestProducerDispositionPartialRetainRecordsPartial`; `TestProducerDispositionPartialPublishKeepsBlockingReasons`; `TestProducerDispositionCompleteFailureRecord`; `TestProducerDispositionQualityRejectionRecordsFailed`; `TestProducerDispositionAbandonedQuarantinedRecord`; `TestProducerDispositionCancelAndKillRecordNegative`; `TestProducerDispositionZeroDatumNoRecordWhenNoOutput`; `TestProducerDispositionWriteOnceConflictRefused`; `TestProducerDispositionSurvivesJobDirRemoval`; `TestProducerDispositionRestartCrashWindows` (crash before/after terminal record and before commit disposal; record stable across restart). |
| **A4** (`sandman-4c0g.1.4`) | Backfill/migration from existing managed output commits; preserve uncertainty as `unknown`; idempotent repeated startup; refuse newer versions; cover complete/partial/failed/abandoned/missing-producer/manual. | `TestProducerDispositionBackfillComplete`; `...BackfillPartial`; `...BackfillFailed`; `...BackfillAbandoned`; `...BackfillMissingProducerWritesUnknown`; `...BackfillManualCommitNotFabricated`; `TestProducerDispositionBackfillIdempotentAcrossRestart`; `TestProducerDispositionUnknownFailsClosed`; `TestProducerDispositionRejectNewerSchemaAndMigrationFamily`. |
| **A5** (`sandman-4c0g.1.5`) | Promotion plan/apply consume disposition; distinguish manual vs managed missing producer; reject missing/failed/partial/abandoned/unknown with clear reasons; apply enforces same invariant against stale/crafted requests. | `TestPromotionRejectsAllNegativeDispositions` (table: failed/partial/abandoned/unknown, require → 422; advisory/override explicit audited); `TestPromotionMissingDispositionManagedBlocks`; `TestPromotionManualRevisionNotTreatedAsManagedMissing`; `TestPromotionManualPipelineRunEvaluatedAsManaged`; `TestPromotionDispositionLifecycleMismatchBlocks`; `TestPromotionDispositionPlanApplyParityAfterDeletion`; `TestPromotionStaleCraftedRequestCannotBypassDisposition`; verify blocking codes/check IDs and preserved C1 codes. |
| **A6** (`sandman-4c0g.1.6`) | Job deletion, retention, GC, backup/restore, reset cannot delete/downgrade/rewrite dispositions; stateinventory registration; diagnostics able to detect violations. | `TestDeleteJobPreservesProducerDisposition`; `TestJobScratchRetentionPreservesDisposition`; `TestLogRetentionAndCompactionPreserveDisposition`; `TestBlobGCPreservesDispositionAndReferences`; `TestBlobGCDeferredOnUnreadableDisposition`; `TestStateOwnershipDispositionsRegistered` (existing registry guard + lookup); `TestBackupIncludesAndRestoresDispositions`; `TestRestoreMissingDispositionStaysFailClosed`; `TestResetWipesDispositionsAndCorruptAbortsReset`; `TestDispositionWriteDeniedOutsideOwnerPath` (path validation/traversal). |
| **A7** (`sandman-4c0g.1.7`) | End-to-end promotion-invariant matrix across deletion + retention/GC + daemon restart + backup/restore + migration/backfill for failed/partial/abandoned managed revisions: eligibility never improves; output data unchanged; expected reasons present. | `TestProducerDispositionPromotionInvariantMatrix` (table over failed/partial/abandoned × delete/GC/retention/restart/backup+restore/backfill): plan before vs after: `applyable` never changes false→true, blocking reasons equal/superset, `validation.outcome` not `passed`/`skipped`, destination head unchanged, commit record + contents byte-identical; apply returns 422 with expected code. |
| **A8** (`sandman-4c0g.1.8`) | Permanent correctness/architecture/state-ownership/migration docs link the invariant, failure behavior, restart/recovery, retention/GC/backup/restore, migration/unknown, limitations, exact tests; docs policy passes. | This design doc is the A2 input; A8 updates [correctness-invariants.md](../../../architecture/correctness-invariants.md), [state-ownership.md](../../../operations/state-ownership.md), [promotion.md](../../../guides/promotion.md), [revision-assessment.md](../../../guides/revision-assessment.md), and migration docs with final permanent wording and test links; run `scripts/check-lifecycle-docs-policy.sh` (includes `TestStateOwnershipDocInSync`, `TestStateOwnershipRegistryGuard`, lifecycle model guards) and relative-link checks. |
| **A9** (`sandman-4c0g.1.9`) | `check`/`doctor`/health/status diagnostics for missing/unknown/unsupported/conflicting required dispositions; bounded/redacted; distinguish manual revisions from managed output needing backfill/review; actionable remediation. | `TestCheckReportsMissingProducerDisposition`; `TestDoctorReportsUnknownDisposition`; `TestDiagnosticsDistinguishManualFromManagedMissing`; `TestDiagnosticsBoundedAndRedacted` (no file contents/secrets/log bodies; bounded counts/sample reasons); `TestDiagnosticsSuggestBackfillOrRestoreNotDeletion`; `TestDeepCheckDetectsDispositionLifecycleMismatch`; `TestStorageReportsDispositionRoot`. |

Follow-up rows (for completeness; not required by A2 prompt): **A10**
(`sandman-4c0g.1.10`) maps previous C1 failed-producer/deletion assertions
into this matrix and keeps original assertions represented (see
[A10 C1 and deletion coverage map](#a10-c1-and-deletion-coverage-map));
**A11** (`sandman-4c0g.1.11`) covers read-only inspection/assessment API/CLI
exposure of `manual|managed`, `complete|partial|failed|abandoned|unknown`,
reason and blocking codes, with no mutation endpoint.

### A10 C1 and deletion coverage map

The fourth-audit C1 fixtures (`promotion_eligibility_evidence_test.go`) and
the fifth-audit/A1 producer-deletion regression
(`TestFifthAuditProducerDeletionCannotBypassPromotionValidation`) remain in
the tree; no test was renamed or weakened. The A10 additions retain their
behavioral assertions in the durable-disposition tests as follows:

| Prior C1/A1 assertion cluster | Durable-disposition coverage (all passing) |
| --- | --- |
| Failed/partial producer blocked under `require`; structured `producer:<jobId>` check (`kind`, `required`, `failed`, `producer_failed`, `partial_output`, `quality evidence absent`), blocking `CheckIDs`/`ProducerJobID`/reasons, producer `state`/`partialOutput`/`datums`/`qualityState`/`blockingReasons` and stable JSON field names; apply 422 with blocking reasons, destination head unchanged, no delivery created | `TestPromotionManagedDispositionEligibilityMatrix` (`failed-blocked`, `partial-blocked`); `TestFifthAuditProducerDeletionCannotBypassPromotionValidation` (pre- and post-deletion plan/apply/JSON assertions); durable settlement records in `TestProducerDispositionPartialRetainRecordsPartial` and `TestProducerDispositionCompleteFailureRecord` |
| Producer eligibility state matrix: success; killed; quality-rejected; running/queued; missing evidence; blocked apply 422/head unchanged | `TestPromotionManagedDispositionEligibilityMatrix` (`complete-success-allowed`, `abandoned-killed-blocked`, `quality-rejected-blocked`, `missing-disposition-job-present`, `legacy-managed-missing-disposition-no-job`, `corrupt-disposition`, `schema-unsupported`, `tampered-hash-mismatch`, `lifecycle-mismatch`, `conflicting-duplicate`, `complete-but-inconsistent-unverified`); terminal settlement/lifecycle records in `TestProducerDispositionSuccessPublishesCompleteRecord`, `TestProducerDispositionQualityRejectionRecordsFailed`, `TestProducerDispositionAbandonedQuarantinedRecord`, `TestProducerDispositionCancelAndKillRecordNegative`. Non-terminal `running`/`queued` reasons remain directly covered by `TestFourthAuditC1PromotionProducerEligibilityStateMatrix`; durable dispositions are written only for terminal jobs, and a managed output without one fails closed as missing/unavailable. |
| Audited override: invalid actor/reason refused before audit reservation; default blocked; override applyable/audited with actor/reason/overridden checks/warnings; apply without override refused; idempotency conflict; advisory and environment `allowOverride=false` behavior | `TestPromotionManagedDispositionOverrideAndPolicy` (`require-blocks-override-allows-and-audits`, `advisory-overrides-but-retains-blocking-evidence`, `environment-require-forbids-override`) |
| Partial/abandoned/unknown states and plan/apply parity after evidence corruption/deletion | `TestProducerDispositionPromotionInvariantMatrix` (`partial`, `abandoned`, `unknown` × all mutations); `TestPromotionManagedDispositionPlanApplyParity`; `TestPromotionManagedDispositionAnchorMismatchAndMultipleProducers`; `TestProducerDispositionPromotionInvariantLegacyBackfill`; `TestProducerDispositionBackfillPartial`, `TestProducerDispositionBackfillAbandoned`, `TestProducerDispositionBackfillMissingProducerWritesUnknown`, `TestProducerDispositionUnknownFailsClosed` |
| Failed producer deletion/bypass: normal `deleteJob`; output commit record/contents/branch unchanged; durable disposition byte-identical; promotion still refused for same/sufficient reasons; apply 422/head unchanged; deleted job record absent | `TestFifthAuditProducerDeletionCannotBypassPromotionValidation` (real pipeline + `deleteJob`); `TestPromotionManagedDispositionDeletionDoesNotImproveEligibility` (partial failed and complete deleted job); `TestProducerDispositionPromotionInvariantMatrix` (`*/delete_job`, `*/delete_pipeline`, `*/delete_commit`); `TestA6DispositionDeleteJobGuardPreservesAndMaterializesAuthority`; `TestProducerDispositionSurvivesJobDirRemoval`; `TestProducerDispositionDeleteJobGuardAndStateRoot` |
| Manual/unmanaged control: direct manual revision stays promotable and is not fabricated as managed failed producer | `TestPromotionManualRevisionRemainsPromotable`; `TestProducerDispositionPromotionInvariantMatrix` (`manual/*` mutations); `TestProducerDispositionBackfillManualCommitNotFabricated`; `TestProducerDispositionInspectionMissingManualAndUnavailable` |

Residual review questions for the epic owner (non-blocking for A2, but
implementers should confirm before coding A5/A6):

- Should a deleted job whose disposition is `complete` and whose surviving
  quality/manifest evidence is still valid ever be promotion-eligible? This
  design defaults to failing closed on missing job/manifest evidence and
  requiring an audited explicit override, matching the invariant that
  deleting history must not improve eligibility. If product wants eligible
  targets to survive job deletion, the manifest/quality/job digest evidence
  must be folded into the disposition or separately retained first.
- Should restore encountering a differing archive disposition for the same
  key abort restore or keep existing + report conflict? This design
  recommends keeping the valid existing record and reporting an integrity
  conflict (fail-closed), never picking the archive automatically; if restore
  is meant to be offline disaster recovery into an empty state, that case is
  moot and should be tested explicitly.
- Should `timeout` be a distinct reason code from `producer_killed`? This
  design allows both (`producer_killed` retained as the C1 code, with
  `timedOut`/reason text and optional `timeout` detail) so existing consumers
  do not regress.
