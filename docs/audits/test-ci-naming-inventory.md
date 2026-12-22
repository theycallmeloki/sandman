# Test, CI, and release-gate naming inventory (audit rounds, milestones, and process artifacts)

Status: H1 analysis report only (inventory and mapping; no code, test, Makefile,
workflow, script, index, policy, or other document is changed). Worktree:
`/tmp/sandman-fifth-h1`, detached at `6fd31f6`. Scan date: 2026-12-22.

Context: this report extends
[repository-terminology-inventory.md](repository-terminology-inventory.md) (B1)
and uses
[docs-tree-reachability-audit.md](docs-tree-reachability-audit.md) (C1) for
document reachability. It is a hand-off map for the H2-H5 cleanup batches:
every audit/milestone-derived test filename and test function, Make target and
selector, CI/nightly/release job and step name, release-gate label,
docs-policy anchor/path reference, qualification/state registry reference, and
benchmark budget name is recorded with its replacement and coupling
constraints. Proposed names are recommendations; none are applied here.

Product-facing audit semantics (mutation/security audit trail, promotion audit
manifest, federation bounded audit, backup-schedule audit, and document
intelligence audit chain) are **not** rename candidates. They are excluded
explicitly in section 11.

## 1. Scope, method, and raw footprint

- Repository scanned: tracked files at HEAD `6fd31f6`; worktree clean before
  this report.
- Counts below use `git grep -nI` on tracked files with
  `':!docs/audits/*'` (the reports under `docs/audits/` quote every identifier
  and would otherwise inflate counts). JSONL was included only for the
  specific benchmark-artifact checks in section 9.
- `count` means matched lines unless the row says functions/files. File counts
  are distinct tracked files.
- Test-function counts were verified with `git grep -nI -E '^func Test...'`.

| Pattern (case-sensitive unless noted) | Files | Lines | Notes |
| --- | ---: | ---: | --- |
| `^func TestThirdAudit` | 4 | 24 | 24 functions; 4 files |
| `^func TestFourthAudit` | 16 | 41 | 41 functions; 16 files |
| `^func TestFifthAudit` | 1 | 1 | 1 function; 1 file |
| `\bTestThirdAudit` | 14 | 162 | function names plus docs/registry/commands |
| `\bTestFourthAudit` | 26 | 233 | function names plus docs/registry/commands |
| `\bTestFifthAudit` | 4 | 8 | source comments + docs |
| `third_audit_` | 6 | 22 | test-file names plus references |
| `test-third-audit` | 12 | 36 | Make target, CI, docs, registry |
| `test-fourth-audit` | 7 | 18 | Make target, CI, docs |
| `qualify-m10` | 15 | 62 | Make, CI, scripts, docs, registry |
| `qualify-m11` | 11 | 29 | Make, CI, scripts, docs |
| `benchmark-m11` | 11 | 30 | Make, CI, scripts, docs, budgets |
| `m10-qualification` | 8 | 13 | nightly/release job IDs + docs + registry |
| `m11-qualification` | 10 | 21 | nightly/release job IDs + Make/docs |
| `BenchmarkFourthAuditOps` | 11 | 70 | benchmark source, YAML rules, JSONL, docs |
| `fourth-audit-ops-` | 5 | 11 | two JSONL artifacts + docs/YAML comments |
| `m13-` | 29 | 154 | 9 m13 docs + external docs/Go comments |
| `\bM(10\|11\|12\|13\|14)\b` | 49 | 277 | uppercase milestone labels |
| `\bm(10\|11\|12\|13\|14)\b` | 52 | 330 | lowercase gate/config/design identifiers |
| `third-audit-\|fourth-audit-` in `*.md` outside audits | 27 | 190 | includes doc-to-doc links and prose |

Test-filename footprint from `git ls-files '*_test.go' | grep -Ei
'(audit|m[0-9]|milestone|_p[12]_|_c[0-9]_|_b[0-9]|batchb|q9y)'`: 18 files.
One (`audit_test.go`) is product behavior and stays; the other 17 are cleanup
candidates (5 audit/milestone-named, 12 adjacent process-named).

## 2. Cluster map and recommended batch order

Batch labels follow B1's sequence (B2-B7); suggested execution order for
H2-H5 is B2/B3 (docs link map + policy anchors) → B4 (m13 and M-label prose)
→ B5 (test identifiers and filenames) → B6 (Make/CI/gates/benchmarks) → B7
(residual process names). Each cluster below repeats its batch order.

| Cluster | Primary evidence (`file:line`) | Count | Behavior-based replacement | Compatibility / alias constraint | Batch |
| --- | --- | ---: | --- | --- | --- |
| Audit-derived test files | `third_audit_cross_feature_test.go`, `third_audit_fixtures_test.go`, `internal/cache/third_audit_revision_test.go`, `internal/watch/third_audit_writers_test.go`, `fourth_audit_ops_bench_test.go` | 5 files (4,522 lines) | `historical_execution_cross_feature_test.go`, `historical_execution_regression_test.go`, `revision_cache_isolation_test.go`, `concurrent_writers_test.go`, `operations_bench_test.go` | Make selectors (`Makefile:64,72`), CI step 137, registry paths, qualification matrix | B5; benchmark file/function rename lands with B6 |
| Audit-derived test functions | 4 + 16 + 1 files | 66 functions (24 + 41 + 1) | Behavior names in section 4 | Make/CI selectors must change atomically; docs and registry cite exact names | B5, selectors B6 |
| Adjacent process test files | 12 files (`_c3`, `_b4_b6_b7`, `batchb`, `m6`, `q9y`, 7×`_p1`/`_p2`) | 12 files (6,197 lines) | Section 3.2 table | Registry paths, doc text, `go.yml:131` `TestP2*` selector | B5/B7 |
| Make targets/selectors | `Makefile:33,58-105,272-374` | 6 renamed targets/vars + 4 comment-only clusters | `test-historical-execution`, `test-promotion-quality-recovery`, `qualify-promotion-quality`, `qualify-consistency`, `benchmark-qualification`, `QUALIFICATION_BENCH_TIMEOUT` | Callers in CI, release-check, release.yml `needs`, release-qualify, docs, registry/matrix | B6 (after B5 names) |
| CI/nightly/release jobs, steps, gate labels | `.github/workflows/{go,nightly,release}.yml`; `scripts/release-check.sh` | 2 job IDs, 5 step names, 5 gate labels per workflow, comments | Section 6 table | `needs: [hygiene, m10-qualification, m11-qualification]`; docs quote exact job/gate strings | B6 |
| Docs-policy anchors/paths | `scripts/check-lifecycle-docs-policy.sh:45-50,72-79,126-140` | 4 required docs, 4 literal anchors, 16 policy-doc links to audit/m13 docs | Behavior anchors (`historical-execution-regressions.md`, etc.) | Literal `third-audit-regressions.md` at script:79 + `correctness-invariants.md:989`; link guard scans four docs | B2/B3 (atomic with doc renames) |
| Qualification registry / matrix | `docs/qualification-registry.json`, `docs/qualification-matrix.json`, `docs/qualification-matrix.md` | 36 registry lines; 80 matrix JSON lines; 1 matrix MD line | Updated paths, test names, commands, gate notes, gap text | Registry validator checks paths/names; matrix is digest-derived; regenerate with `scripts/qualification-matrix.sh --write` | B4/B5/B6 as referenced items rename |
| State ownership registry | `docs/state-ownership.md`, `internal/stateinventory/`, `state_ownership_*_test.go` | 0 audit-round/M names; product `audit` root stays | Keep; preserve policy anchors | Policy requires literal `TestStateOwnershipDocInSync` and `internal/stateinventory`; generated doc must stay byte-synced | B3 (only if adjacent text changes) |
| Benchmark budgets/workloads/artifacts | `scripts/benchmark-budgets/{smoke,full,m11}.yaml`, `fourth_audit_ops_bench_test.go`, `testdata/benchmarks/fourth-audit-ops-*.jsonl` | `BenchmarkFourthAuditOps` 70 lines in 11 files; 2 artifacts × 6 records | `BenchmarkOperationsMatrix` (or `BenchmarkQualificationOperations`); `scripts/benchmark-budgets/qualification.yaml`; `operations-{smoke,full}-*.jsonl` | Must update YAML `benchmark:` keys, regex selectors, budget_test expectations, JSONL `benchmark` fields, doc anchors atomically | B6 |
| `m13-*` design docs and M13 labels | 9 files under `docs/m13-*.md` | 9 files (8,986 lines), 154 occurrences in 29 files | Behavior paths in section 10 | 53 links outside m13 docs, 7 Go comments, 72 anchored links, policy doc links at `correctness-invariants.md:559,1365` | B4 |
| Milestone prose/comment labels | M10-M14 (and M5-M9 where tied to selectors) | `\bM(10-14)\b` 277 lines; `\bm(10-14)\b` 330 lines | Behavior wording; see sections 5-10 | Headings/anchors and quoted commands in docs must change with docs | B4/B6 |

## 3. Audit/milestone-derived test filenames

### 3.1 Five audit/milestone-named test files

| File (`file:line` markers) | Lines / functions | Markers | Behavior-based replacement | Compatibility / alias constraints | Batch |
| --- | ---: | --- | --- | --- | --- |
| `third_audit_cross_feature_test.go:3-16,37,131,858` | 1,246 / 12 test funcs | `Third-audit`, `M5`, `B1-B8`, `M7`, `M6`, beads `sandman-9j9.1.39/.1.40` (line 4); references `docs/third-audit-regressions.md` (line 9) | `historical_execution_cross_feature_test.go` | Makefile:64 selector and packages; CI step `.github/workflows/go.yml:137-138`; registry paths lines 198, 232, 266, 355, 580; matrix paths; docs `third-audit-*`, `fourth-audit-*`, `qualification-registry.json` | B5 (file/function); selector B6 |
| `third_audit_fixtures_test.go:3-10,33-37,125-128` | 967 / 10 test funcs | `third-audit`, `B1-B10`, link to `docs/third-audit-fixtures.md` (line 6), `third_audit_cross_feature_test.go` (line 8) | `historical_execution_regression_test.go` | Makefile:64 selector/packages; registry lines 203, 204, 235; matrix paths; docs `third-audit-fixtures.md:17-37` | B5; selector B6 |
| `internal/cache/third_audit_revision_test.go:9-13` | 66 / 1 func | `TestThirdAuditRevisionChangeNeverServesStaleBytes`, `M5` comment (line 10) | `revision_cache_isolation_test.go` | Package `./internal/cache` is explicitly listed in `Makefile:64`; `TestThirdAuditRevisionChangeNeverServesStaleBytes` referenced by `Makefile` selector, docs `release-qualification.md:21`, registry/matrix only via selector? (registry has no path entry; docs `third-audit-verification.md` command) | B5; selector B6 |
| `internal/watch/third_audit_writers_test.go:43-48` | 141 / 1 func | `TestThirdAuditWatchSimultaneousWritersConverge`, combination 10 comment | `concurrent_writers_test.go` | Package `./internal/watch` listed in `Makefile:64`; registry line 616 (`internal/watch/third_audit_writers_test.go`, exact command); docs `third-audit-verification.md` | B5; selector/registry B6 |
| `fourth_audit_ops_bench_test.go:3,15,90,307,455,608,864,1045,1191-1200` | 1,201 / 1 benchmark + 6 subtests | `Fourth-audit`, `M14`, `SANDMAN_BENCH_FOURTH_*`, `BenchmarkFourthAuditOps` at :1191,1194 | `operations_bench_test.go` (with `BenchmarkOperationsMatrix` or `BenchmarkQualificationOperations`) | Must change with budgets/artifacts/selectors; `Makefile:317`, `scripts/benchmarks.sh:110,112`, `scripts/benchmarkbudgets/budget_test.go:458-567`, YAML rules, JSONL fields, docs anchors (section 9) | B6 (atomic with benchmark rename) |

### 3.2 Twelve adjacent process-named test files

| File (`file:line` markers) | Lines / funcs | Markers | Behavior-based replacement | Compatibility / alias constraints | Batch |
| --- | ---: | --- | --- | --- | --- |
| `backfill_b4_b6_b7_test.go:78,322,538` | 943 / 10 | B4/B6/B7 section markers | `backfill_historical_execution_test.go` | Registry lines 230, 231, 236 cite exact path; matrix paths; no Make selector by file | B5 (with test-name/doc updates) |
| `backup_consistency_c3_test.go:26,53,166` | 192 / 3 | C3 comments, `TestFourthAuditC3*` funcs | `backup_consistency_test.go` | Registry lines 362-364 cite exact path; docs `fourth-audit-fixtures.md:73`, `fourth-audit-verification.md:133`; must land with C3 test rename | B5 |
| `batchb_test.go:3` | 145 / 3 | `// Batch B regression tests` | `trigger_regressions_test.go` | No registry/Make path references found; comments only | B7 |
| `m6_sideeffects_cache_test.go` (filename only; content funcs `TestSideEffectPolicy*`, etc.) | 659 / 9 | `M6` in filename only; no `M6` in file body | `side_effect_policy_cache_test.go` | No registry path; no selector by filename; no `M6` content | B5/B7 |
| `trigger_ledger_q9y_test.go:15-36,49` | 669 / 2+ | `errQ9yCrash`, `q9yRestart`, `q9yFailAt`, `q9ySources`; line 49 "audit regression" | `trigger_ledger_durability_test.go`; helpers `errTriggerLedgerCrash`, `restartTriggerLedger`, `failTriggerAt`, `triggerSources` | Docs `correctness-invariants.md:842,939`, `recovery-indexes.md:149` cite exact filename; helper calls inside file; no registry path entry found | B7 (filename/helpers), B4/B5 docs |
| `crash_harness_p1_test.go:3,296,311-312` | 496 / many | P1 comment, `sandman-wcb.1.5`, `containsP1` | `crash_recovery_harness_test.go`; helper `containsCrash`/behavior name | Registry lines 446-447 cite exact path; docs `correctness-invariants.md:663`; referenced by `recovery_journal_p2_test.go:5` comment | B7 |
| `index_scaling_p2_test.go:3-8,30,65,69,127,136,141,242,299` | 374 / 4 test funcs | P2 comments, `sandman-wcb.9.1/.9.2`, `p2*` helpers, `TestP2*` funcs | `index_scaling_test.go`; rename `TestP2*` to `TestIndexScaling*`; helpers `indexScalingCommit`, etc. | `.github/workflows/go.yml:131` selector contains `TestP2[A-Za-z0-9_]*`; registry/matrix do not cite this file; Go test shard must update | B7 (selector same change) |
| `publication_durability_p1_test.go:3-10,37,108` | 303 / many | P1 comment, `sandman-wcb.6.2/.6.3`, `newP1Daemon` etc. | `publication_durability_test.go`; shared helper names behavior-based | Registry lines 88-89 cite exact path; docs `correctness-invariants.md`? no path mention found; shared helpers referenced by p2 files | B7 |
| `recovery_journal_p2_test.go:3-5,28,56,61,180,234,362` | 491 / 4 test funcs | P2 comment, `sandman-wcb.8.1/.8.2/.1.6`, `TestP2*` funcs, `p2*` helpers | `recovery_journal_test.go`; `TestRecoveryJournal*`; helpers `recoveryJournalWait`, etc. | Registry line 448 (`TestP2PublicationJournalCrashBeforeIntent`, path); `go.yml:131` `TestP2*` selector; matrix path lines 1661-1667; comments in `crash_harness_p1_test.go`/`publication_durability_p1_test.go` | B7 |
| `scheduler_provenance_p1_test.go:3-11,30-69` | 473 / many | P1 comment, `sandman-wcb.2.4/.6.1/.4.4`, `newP1Daemon`/`waitP1Job` helpers | `scheduler_provenance_test.go`; helper names behavior-based | Shared `newP1Daemon` helpers used across p1/p2 files; no registry path entry found | B7 |
| `transaction_parity_p1_test.go:3` | 835 / many | P1 comment | `transaction_parity_test.go` | Docs `correctness-invariants.md:662` cites exact filename; no registry path entry found | B7 |
| `trigger_durability_p1_test.go:13-77` | 423 / many | `p1Trig*` helper names | `trigger_durability_test.go`; helpers `triggerDaemon`, `triggerCommit`, `triggerWrite`, etc. | Docs `correctness-invariants.md:835` and `recovery-indexes.md:150` cite exact filename; helpers used by `trigger_ledger_q9y_test.go:41-42,54,59,84` | B7 |

### 3.3 Filenames that stay

- `audit_test.go` — product mutation-audit semantics (section 11).
- `producer_disposition_promotion_test.go` — behavior-named; only its
  `TestFifthAudit...` function and comments change (section 4.3).
- `backup_properties_test.go`, `revision_assessment_test.go`,
  `revision_assessment_matrix_test.go`, `assessment_surfaces_test.go`,
  `promotion_eligibility_evidence_test.go`, `outcome_dimensions_test.go`,
  `partial_output_quality_test.go`, `deadline_quality_regression_test.go`,
  `managed_commit_diagnostics_test.go`, `upload_completion_test.go`,
  `zero_datum_quality_test.go` — behavior-named files; only function renames
  apply.
- `phase_timeout_test.go` — product job-phase behavior; exclude.

## 4. Audit/milestone-derived test functions

Replacement scheme:

- Third-audit cluster: drop `TestThirdAudit`/`TestThirdAuditFixture` and the
  B-label; keep the behavior sentence. The B1 examples
  `TestRevisionChangeNeverServesStaleBytes` and
  `TestWatchSimultaneousWritersConverge` are used verbatim. Because these
  names do **not** share one prefix, `Makefile:64` must move from
  `-run '^TestThirdAudit'` to an explicit bounded regex (or the H4 owner may
  adopt a common `TestHistoricalExecution` prefix; then update every table and
  selector consistently).
- Fourth-audit cluster: use the behavior prefixes from B1
  (`TestPromotionProducerEligibility`, `TestPromotionQualityEvidence`,
  `TestBackupSemanticConsistency`, `TestZeroDatumQuality`, `TestJobOutcome`,
  `TestPartialFailureQualityEvaluation`, `TestUploadCompletion`,
  `TestDeadlineCancellationPrecedence`, `TestManagedOutputCommitLifecycle`,
  `TestRevisionAssessment`). No single prefix spans all C1-C8 families, so
  `Makefile:72` becomes an explicit bounded prefix alternation; see the
  duplicate-run constraint in section 5.
- Fifth-audit cluster: drop only `FifthAudit`.

### 4.1 `TestThirdAudit*` — 24 functions in 4 files

| File:line | Current name | Replacement name |
| --- | --- | --- |
| `internal/cache/third_audit_revision_test.go:13` | `TestThirdAuditRevisionChangeNeverServesStaleBytes` | `TestRevisionChangeNeverServesStaleBytes` |
| `internal/watch/third_audit_writers_test.go:48` | `TestThirdAuditWatchSimultaneousWritersConverge` | `TestWatchSimultaneousWritersConverge` |
| `third_audit_cross_feature_test.go:41` | `TestThirdAuditB1CrossFeatureReplayPipelineUpdate` | `TestReplayPipelineUpdateCrossFeature` |
| `third_audit_cross_feature_test.go:137` | `TestThirdAuditB8CrossFeatureReplayDedupPreservesHistoricalOutputs` | `TestReplayDedupPreservesHistoricalOutputsCrossFeature` |
| `third_audit_cross_feature_test.go:241` | `TestThirdAuditB2CrossFeatureBackfillEgressIsolation` | `TestBackfillEgressIsolationCrossFeature` |
| `third_audit_cross_feature_test.go:318` | `TestThirdAuditB4CrossFeatureBackfillCrossJoinInputResolution` | `TestBackfillCrossJoinInputResolutionCrossFeature` |
| `third_audit_cross_feature_test.go:436` | `TestThirdAuditB5CrossFeatureBackfillBackupRestoreProgress` | `TestBackfillBackupRestoreProgressCrossFeature` |
| `third_audit_cross_feature_test.go:528` | `TestThirdAuditB6CrossFeatureBackfillCancelRestartIdempotent` | `TestBackfillCancelRestartIdempotentCrossFeature` |
| `third_audit_cross_feature_test.go:599` | `TestThirdAuditB7CrossFeatureBackfillFrozenVersion` | `TestBackfillFrozenVersionCrossFeature` |
| `third_audit_cross_feature_test.go:686` | `TestThirdAuditCrossFeatureRetentionReplay` | `TestRetentionReplayCrossFeature` |
| `third_audit_cross_feature_test.go:776` | `TestThirdAuditB3CrossFeatureProjectApplyLostResponse` | `TestProjectApplyLostResponseCrossFeature` |
| `third_audit_cross_feature_test.go:862` | `TestThirdAuditCrossFeaturePromotionDelivery` | `TestPromotionDeliveryCrossFeature` |
| `third_audit_cross_feature_test.go:1009` | `TestThirdAuditCrossFeatureGCManifestsEvidenceRetention` | `TestGCManifestsEvidenceRetentionCrossFeature` |
| `third_audit_cross_feature_test.go:1158` | `TestThirdAuditCrossFeatureCacheRevisionIdentity` | `TestCacheRevisionIdentityCrossFeature` |
| `third_audit_fixtures_test.go:37` | `TestThirdAuditFixtureB1ReplayVersionCacheIsolatesLiveDedupAndVersions` | `TestReplayVersionCacheIsolatesLiveDedupAndVersions` |
| `third_audit_fixtures_test.go:128` | `TestThirdAuditFixtureB2BackfillEgressNeverTouchesLiveDestination` | `TestBackfillEgressNeverTouchesLiveDestination` |
| `third_audit_fixtures_test.go:185` | `TestThirdAuditFixtureB3ProjectApplyLostResponseRecoversFinishedOutcome` | `TestProjectApplyLostResponseRecoversFinishedOutcome` |
| `third_audit_fixtures_test.go:275` | `TestThirdAuditFixtureB4MultiInputBackfillRejectsMissingSideAndProcessesExpectedDatums` | `TestMultiInputBackfillRejectsMissingSideAndProcessesExpectedDatums` |
| `third_audit_fixtures_test.go:360` | `TestThirdAuditFixtureB5BackupPreservesBackfillExecutionProgress` | `TestBackupPreservesBackfillExecutionProgress` |
| `third_audit_fixtures_test.go:442` | `TestThirdAuditFixtureB6CancellingBackfillConvergesAcrossRestarts` | `TestCancellingBackfillConvergesAcrossRestarts` |
| `third_audit_fixtures_test.go:508` | `TestThirdAuditFixtureB7BackfillUsesFrozenVersionAfterUpdateAndRestart` | `TestBackfillUsesFrozenVersionAfterUpdateAndRestart` |
| `third_audit_fixtures_test.go:598` | `TestThirdAuditFixtureB8FailedOnlyReplayCarriesOnlyOriginalImmutableOutputs` | `TestFailedOnlyReplayCarriesOnlyOriginalImmutableOutputs` |
| `third_audit_fixtures_test.go:738` | `TestThirdAuditFixtureB9BackfillMetadataStaysBoundedInChunkedLayout` | `TestBackfillMetadataStaysBoundedInChunkedLayout` |
| `third_audit_fixtures_test.go:852` | `TestThirdAuditFixtureB10StateOwnershipRegistryGovernsBackupExclusionsAndReset` | `TestStateOwnershipRegistryGovernsBackupExclusionsAndReset` |

References to these names: 14 files / 162 lines combined for `TestThirdAudit`
outside `docs/audits/`; heavy references are
`docs/qualification-matrix.json` (derived; regenerate),
`docs/correctness-invariants.md` (e.g. `TestThirdAuditCrossFeaturePromotionDelivery`
in ADR 0004:1219,1278 and docs), `docs/third-audit-*`, and
`docs/qualification-registry.json` lines 198, 203, 204, 232, 235, 266, 355,
580, 616. Make/CI selectors: `Makefile:64`, `.github/workflows/go.yml:137-138`,
`docs/release-qualification.md:21,127-129`, `docs/test-environment.md:42,132-134`.

### 4.2 `TestFourthAudit*` — 41 functions in 16 files

| File:line | Current name | Replacement name |
| --- | --- | --- |
| `backup_consistency_c3_test.go:31` | `TestFourthAuditC3BackupDanglingJobOutputFixture` | `TestBackupSemanticConsistencyDanglingJobOutputFixture` |
| `backup_consistency_c3_test.go:58` | `TestFourthAuditC3BackupConcurrentJobFinishIsConsistent` | `TestBackupSemanticConsistencyConcurrentJobFinishIsConsistent` |
| `backup_consistency_c3_test.go:169` | `TestFourthAuditC3BackupScheduleVerifiesSemanticInconsistency` | `TestBackupSemanticConsistencyScheduleVerifiesSemanticInconsistency` |
| `backup_properties_test.go:986` | `TestFourthAuditC3BackupCaptureReferenceSkewFaultsAreRefused` | `TestBackupSemanticConsistencyCaptureReferenceSkewFaultsAreRefused` |
| `commit_lifecycle_abandoned_test.go:20` | `TestFourthAuditC8RejectedQualityJobAbandonsManagedOutputCommit` | `TestManagedOutputCommitLifecycleRejectedQualityJobAbandonsManagedOutputCommit` |
| `commit_lifecycle_abandoned_test.go:92` | `TestFourthAuditC8StartupRecoveryAbandonsTerminalRejectedOpenCommit` | `TestManagedOutputCommitLifecycleStartupRecoveryAbandonsTerminalRejectedOpenCommit` |
| `commit_lifecycle_abandoned_test.go:150` | `TestFourthAuditC8ManagedCommitRetainedPartialRecoveryUploadsStagedOutput` | `TestManagedOutputCommitLifecycleManagedCommitRetainedPartialRecoveryUploadsStagedOutput` |
| `commit_lifecycle_abandoned_test.go:204` | `TestFourthAuditC8ManagedCommitDiscardCleanupIsNonDestructive` | `TestManagedOutputCommitLifecycleManagedCommitDiscardCleanupIsNonDestructive` |
| `deadline_quality_regression_test.go:21` | `TestFourthAuditC7DeadlineDuringSlowFailingQualityCheckSettlesTimeout` | `TestDeadlineCancellationPrecedenceDeadlineDuringSlowFailingQualityCheckSettlesTimeout` |
| `deadline_quality_regression_test.go:114` | `TestFourthAuditC7CancelDuringSlowQualityCheckPropagatesSettlement` | `TestDeadlineCancellationPrecedenceCancelDuringSlowQualityCheckPropagatesSettlement` |
| `internal/assessment/assessment_test.go:45` | `TestFourthAuditRevisionAssessmentSealDecodeAndTamperDetection` | `TestRevisionAssessmentSealDecodeAndTamperDetection` |
| `internal/assessment/assessment_test.go:126` | `TestFourthAuditRevisionAssessmentClassificationPrecedenceAndReasonSorting` | `TestRevisionAssessmentClassificationPrecedenceAndReasonSorting` |
| `internal/assessment/classification_matrix_test.go:28` | `TestFourthAuditRevisionAssessmentClassificationMatrix` | `TestRevisionAssessmentClassificationMatrix` |
| `internal/jobs/settlement_deadline_test.go:14` | `TestFourthAuditC7SettlementDeadlinePrecedenceOverEgressFailure` | `TestDeadlineCancellationPrecedenceSettlementDeadlinePrecedenceOverEgressFailure` |
| `internal/jobs/settlement_deadline_test.go:52` | `TestFourthAuditC7SettlementDeadlineBeforePublicationPublishesEmptyKilledRevision` | `TestDeadlineCancellationPrecedenceSettlementDeadlineBeforePublicationPublishesEmptyKilledRevision` |
| `internal/quality/command_test.go:120` | `TestFourthAuditC7CustomCheckTimeoutBoundedByJobDeadline` | `TestDeadlineCancellationPrecedenceCustomCheckTimeoutBoundedByJobDeadline` |
| `internal/quality/command_test.go:155` | `TestFourthAuditC7CustomCheckCancellationPropagates` | `TestDeadlineCancellationPrecedenceCustomCheckCancellationPropagates` |
| `managed_commit_diagnostics_test.go:13` | `TestFourthAuditC8ManagedCommitDiagnosticsAcrossHealthGCAndPromotion` | `TestManagedOutputCommitLifecycleManagedCommitDiagnosticsAcrossHealthGCAndPromotion` |
| `outcome_dimensions_test.go:16` | `TestFourthAuditC5JobOutcomeIndependentDimensions` | `TestJobOutcomeIndependentDimensions` |
| `outcome_dimensions_test.go:104` | `TestFourthAuditC5LegacyJobOutcomeDerivedOnRead` | `TestJobOutcomeLegacyDerivedOnRead` |
| `outcome_dimensions_test.go:145` | `TestFourthAuditC5JobOutcomeManifestAndWireContract` | `TestJobOutcomeManifestAndWireContract` |
| `partial_output_quality_test.go:34` | `TestFourthAuditC5PartialFailureQualityEvaluationBeforePublication` | `TestPartialFailureQualityEvaluationBeforePublication` |
| `promotion_eligibility_evidence_test.go:86` | `TestFourthAuditC1PromotionFailedProducerFixtureBlockedByDefault` | `TestPromotionProducerEligibilityFailedProducerFixtureBlockedByDefault` |
| `promotion_eligibility_evidence_test.go:164` | `TestFourthAuditC1PromotionProducerEligibilityStateMatrix` | `TestPromotionProducerEligibilityStateMatrix` |
| `promotion_eligibility_evidence_test.go:319` | `TestFourthAuditC1PromotionAuditedOverride` | `TestPromotionProducerEligibilityAuditedOverride` |
| `promotion_eligibility_evidence_test.go:497` | `TestFourthAuditC2PromotionQualityContractPersistedAndPlanEvidence` | `TestPromotionQualityEvidenceContractPersistedAndPlanEvidence` |
| `promotion_eligibility_evidence_test.go:603` | `TestFourthAuditC2PromotionEvidenceFailureTaxonomyAndApply` | `TestPromotionQualityEvidenceFailureTaxonomyAndApply` |
| `promotion_eligibility_evidence_test.go:755` | `TestFourthAuditC2PromotionRetainedQualityEvidenceSurvivesRetentionAndGC` | `TestPromotionQualityEvidenceRetainedSurvivesRetentionAndGC` |
| `promotion_eligibility_evidence_test.go:817` | `TestFourthAuditC2PromotionRetainedQualityEvidenceBlocksWhenJobRecordMissing` | `TestPromotionQualityEvidenceRetainedBlocksWhenJobRecordMissing` |
| `revision_assessment_matrix_test.go:103` | `TestFourthAuditRevisionAssessmentClassificationMatrixCrossFeature` | `TestRevisionAssessmentClassificationMatrixCrossFeature` |
| `revision_assessment_test.go:70` | `TestFourthAuditRevisionAssessmentSuccessPersistedAndImmutable` | `TestRevisionAssessmentSuccessPersistedAndImmutable` |
| `revision_assessment_test.go:189` | `TestFourthAuditRevisionAssessmentPartialFailure` | `TestRevisionAssessmentPartialFailure` |
| `revision_assessment_test.go:228` | `TestFourthAuditRevisionAssessmentExecutionFailure` | `TestRevisionAssessmentExecutionFailure` |
| `revision_assessment_test.go:258` | `TestFourthAuditRevisionAssessmentQualityRejected` | `TestRevisionAssessmentQualityRejected` |
| `revision_assessment_test.go:293` | `TestFourthAuditRevisionAssessmentMissingEvidence` | `TestRevisionAssessmentMissingEvidence` |
| `revision_assessment_test.go:403` | `TestFourthAuditRevisionAssessmentQualitySuccessProductionReady` | `TestRevisionAssessmentQualitySuccessProductionReady` |
| `revision_assessment_test.go:439` | `TestFourthAuditRevisionAssessmentZeroDatumNoOutput` | `TestRevisionAssessmentZeroDatumNoOutput` |
| `upload_completion_test.go:119` | `TestFourthAuditC6ResumableUploadCompletionPersistenceFailureFixture` | `TestUploadCompletionPersistenceFailureFixture` |
| `upload_completion_test.go:223` | `TestFourthAuditC6UploadCompletionReconciliationOutcomes` | `TestUploadCompletionReconciliationOutcomes` |
| `upload_completion_test.go:381` | `TestFourthAuditC6UploadCompletionCrashWindowsAndCommitFinish` | `TestUploadCompletionCrashWindowsAndCommitFinish` |
| `zero_datum_quality_test.go:46` | `TestFourthAuditC4ZeroDatumQualityFixtures` | `TestZeroDatumQualityFixtures` |

Coupling/constraint notes:

- `TestFourthAudit*` has 26 files / 233 lines of references outside
  `docs/audits/`; the largest reference sets are
  `docs/qualification-matrix.json` (derived; regenerate),
  `docs/correctness-invariants.md` (lines 491-494, 1129-1135, 1159-1162,
  1180, 1202-1204, 1227-1229, 1252-1257, 1287-1291, 1728-1743),
  `docs/fourth-audit-acceptance.md` (30 lines), `docs/fourth-audit-fixtures.md`,
  `docs/fourth-audit-verification.md`, `docs/deadlines.md:226-233`,
  `docs/qualification-registry.json` (20 lines: 130, 131, 158-160, 165-166,
  169-171, 361-364, 437, 454-455, 664-666). Update these names in the same
  change as the function renames.
- Duplicate-run constraint: `test-revision-assessment-surfaces`
  (`Makefile:80`) uses `TestRevisionAssessment.*` over root, `internal/promotion`,
  `internal/cli`, and `client`. Renaming root `revision_assessment_test.go`
  tests to `TestRevisionAssessment*` makes them match **both** the replacement
  for `test-fourth-audit` and `test-revision-assessment-surfaces` when
  `qualify-m10` aggregates them. Resolve before or with B6: either (a) move
  `./internal/assessment` into `test-revision-assessment-surfaces` and exclude
  `TestRevisionAssessment*` from the promotion-quality target, keeping one
  owner per test, or (b) keep root revision tests out of the
  `test-revision-assessment-surfaces` selector by keeping a distinct behavior
  prefix. Do not leave the same root tests selected twice in `qualify-m10`.
- `TestFourthAuditC7*` names appear in `docs/deadlines.md:226-233`; update
  prose alongside the rename. `TestFourthAuditC1/C2/C3/C4/C5/C6/C8` names
  appear in `docs/correctness-invariants.md` sections 11.2-11.7 and in
  `docs/fourth-audit-acceptance.md`, `fourth-audit-fixtures.md`,
  `fourth-audit-verification.md`.
- `.github/workflows/go.yml:134-146` and `Makefile:66-72` describe
  `TestFourthAudit` as the finding prefix; update comments and docs.

### 4.3 `TestFifthAudit*` — 1 function

| File:line | Current name | Replacement name | References / constraints | Batch |
| --- | --- | --- | --- | --- |
| `producer_disposition_promotion_test.go:33` (comments :15-25) | `TestFifthAuditProducerDeletionCannotBypassPromotionValidation` | `TestProducerDeletionCannotBypassPromotionValidation` | `docs/correctness-invariants.md:1678`, `docs/promotion.md:397`, `docs/producer-disposition-design.md:1192,1213,1219,1223`; comments "fifth-audit/A1" at test :15-25 and design :1212; `A10` heading/anchor comment at :25. No Make prefix selector; no registry entry. Batch B5; doc lines B4/B5. | B5 + B4 |

### 4.4 Milestone markers in test comments/helpers (non-function-name)

| File:line | Marker | Behavior replacement | Batch |
| --- | --- | --- | --- |
| `compatibility_matrix_test.go:4` | `M9 .5.3 / .5.4` | "compatibility matrix cases" | B4 |
| `fourth_audit_ops_bench_test.go:3,15` | `Fourth-audit`, `M14`, `SANDMAN_BENCH_FOURTH_*` evidence wording | "operations benchmark workloads"; optional `SANDMAN_BENCH_OPERATIONS_*` knobs if renamed (compatibility note in section 9) | B6 |
| `internal/cache/third_audit_revision_test.go:10` | `M5 cross-feature matrix` | "worker-cache revision-change isolation" | B5 |
| `large_scale_bench_test.go:3` | `sandman-9j9.2.31 / M6 audit 7.4` | behavior provenance wording | B4/B7 |
| `third_audit_cross_feature_test.go:3,8,13,16,858` | `Third-audit M5`, `M7`, `B9/B10 belong to M6`, `B1-B8` | "historical-execution regression matrix", "promotion command boundary", behavior labels | B5 |
| `third_audit_fixtures_test.go:3-10` | `third-audit`, `B1-B10` | "historical-execution fixtures" | B5 |
| `upload_completion_test.go:5,8,11` | `M10-C6-1/C6-4`, `M10-C6-2/C6-3`, `M10-C6-5` | "upload completion persistence/reconciliation/crash-window fixture" | B4/B5 |
| `workflow_boundary_fault_test.go:4` | `sandman-tkoj, M14 fourth-audit fault-injection qualification` | behavior wording | B4/B7 |
| `workflow_invariant_test.go:3` | `sandman-jtla, M14 qualification` | behavior wording | B4/B7 |
| `internal/watch/third_audit_writers_test.go:43` | "combination 10" | behavior wording | B5 |

## 5. Make targets, selectors, and variables

| File:line | Current | Behavior-based replacement | Constraints / callers | Batch |
| --- | --- | --- | --- | --- |
| `Makefile:33` | `.PHONY` includes `test-third-audit test-fourth-audit ... benchmark-budgets benchmark-smoke benchmark-m11 ... qualify-m10 qualify-m11 release-qualify` | Update names to new targets; keep `check-lifecycle-docs-policy`, `check-qualification-*`, `benchmark-smoke` | `.PHONY` list must match all renamed targets; no duplicate old name unless alias is intentionally kept | B6 |
| `Makefile:58-64` | `test-third-audit`; comments `third-audit`, `B1-B8`, `M5`; selector `-run '^TestThirdAudit'`; packages `. ./internal/watch ./internal/cache` | `test-historical-execution`; selector must match behavior names, e.g. `-run '^(TestReplayPipelineUpdateCrossFeature\|...\|TestRevisionChangeNeverServesStaleBytes\|TestWatchSimultaneousWritersConverge)$'` (or common `TestHistoricalExecution` prefix if chosen) | Callers: `.github/workflows/go.yml:138`, `scripts/release-check.sh:155`, `Makefile:374`, docs `release-qualification.md:21,127`, `correctness-invariants.md:998-999`, `test-environment.md:42,133`. `docs/release-qualification.md:127-129` promises unanchored prefix auto-discovery; either keep a shared behavior prefix or update that contract. Optional deprecated alias target only if external scripts depend on old name (none found in-tree) | B6; selector/name coupled to B5 |
| `Makefile:66-72` | `test-fourth-audit`; comments `fourth-audit`, `C1-C8`, `M10`; selector `-run '^TestFourthAudit'`; packages `. ./internal/quality ./internal/jobs ./internal/assessment` | `test-promotion-quality-recovery`; explicit bounded prefix alternation over `TestPromotionProducerEligibility`, `TestPromotionQualityEvidence`, `TestBackupSemanticConsistency`, `TestZeroDatumQuality`, `TestJobOutcome`, `TestPartialFailureQualityEvaluation`, `TestUploadCompletion`, `TestDeadlineCancellationPrecedence`, `TestManagedOutputCommitLifecycle`, `TestRevisionAssessment` (minus any tests owned by `test-revision-assessment-surfaces` per section 4.2) | Callers: `go.yml:145-146`, `nightly.yml:91-93`, `release.yml:64-66`, `release-check.sh:156`, `Makefile:340,374`, docs `release-qualification.md:22,129-134`, `correctness-invariants.md:1004-1023`, `fourth-audit-fixtures.md:19-38`, registry notes line 132 etc. Duplicate-run constraint with `test-revision-assessment-surfaces` | B6; selector/name coupled to B5 |
| `Makefile:74-80` | `test-revision-assessment-surfaces`; comment `M10`; explicit selector `^(TestRevisionAssessment.*\|TestPromotionEligibilityConsumesPersistedAssessment\|...\|TestPromotionAssessmentEligibilityMatrix)$`; packages `. ./internal/promotion ./internal/cli ./client` | Keep target name; replace `M10` wording with "promotion-quality qualification"; optionally add `./internal/assessment` and adjust selector to own all `TestRevisionAssessment*` tests (see section 4.2) | Docs `release-qualification.md:23`, `correctness-invariants.md:1017-1019`, `fourth-audit-fixtures.md:41-45`; registry/matrix cite commands; selector includes 8 named tests + wildcard `TestRevisionAssessment.*` | B4 comments; B6 selector alignment |
| `Makefile:82-92` | `test-deep-check`; comments `M11`, `fourth-audit-verification.md C10`; selectors bounded | Keep target; comments become "deep semantic consistency qualification fixtures" and behavior doc reference | Wired into CI `correctness`, `qualify-m11`, nightly/release `m11-qualification` (renamed), release-check label line 157, docs `deep-check.md:233-254`, `release-qualification.md:25`, `correctness-invariants.md:963-977` | B4/B6 |
| `Makefile:94-105` | `test-backup-properties`; comments `M11`, `fourth-audit-verification.md` | Keep target; behavior comments | Wired into same gates; release-check label line 158, docs `backup.md:423-452`, `release-qualification.md:26` | B4/B6 |
| `Makefile:228-249` | `check-qualification-registry`, `check-qualification-matrix` | Keep names; no audit/milestone identifier | Validate registry paths/names and derived matrix; run after registry edits | B4/B5 |
| `Makefile:272-280` | `benchmark-budgets`; comment `M11`; `--config ... scripts/benchmark-budgets/m11.yaml` | `qualification.yaml` in all three config arguments | Must match all callers: `release-check.sh:144,176`, `budget_test.go:467-472,551-570`, `benchmarks.sh`/`benchmark-history.sh:144`, docs | B6 |
| `Makefile:300-321` | Comments `benchmark-m11`, `M11`, `fourth-audit`; `M11_BENCH_TIMEOUT ?= 5m`; temp path `sandman-m11-bench`; echo labels `M11 ...`; `--bench ...FourthAuditOps...`; budget path `m11.yaml` | `benchmark-qualification`; `QUALIFICATION_BENCH_TIMEOUT ?= 5m` (optional compatibility alias `M11_BENCH_TIMEOUT ?= $(QUALIFICATION_BENCH_TIMEOUT)` if external callers set it); temp path `sandman-qualification-bench`; echo "qualification benchmark profile"; regex with new `BenchmarkOperationsMatrix`/`BenchmarkQualificationOperations`; `qualification.yaml` | Callers: `go.yml:228`, `nightly.yml:140`, `release.yml:91` via `qualify-m11`, `release-check.sh:167`, `Makefile:352,374`, docs `benchmarks.md`, `benchmark-baselines.md`, `release-qualification.md:39`, `deep-check.md`, `correctness-invariants.md:968-976`, `workflow-invariants.md:45-48`. Changing benchmark name requires YAML/regex/test updates in same change | B6 |
| `Makefile:328-334` | `check-lifecycle-docs-policy` | Keep target; run policy script | Calls `scripts/check-lifecycle-docs-policy.sh`; used by `go.yml:73`, `release-qualify:374`, `release-check.sh:146-148` | B3 (if anchors renamed) |
| `Makefile:336-341` | `qualify-m10`; comments `M10`, `fourth-audit`, `C1-C8`; deps `test-fourth-audit test-revision-assessment-surfaces`; echo `qualify-m10: fourth-audit...` | `qualify-promotion-quality`; deps `test-promotion-quality-recovery test-revision-assessment-surfaces`; echo behavior wording | Docs `release-qualification.md:23,114-121`, `correctness-invariants.md:1014-1026,1760`, `fourth-audit-*`, registry notes, CI job/step refs | B6 |
| `Makefile:343-353` | `qualify-m11`; comments `M11`; deps `test-deep-check test-backup-properties test-compatibility test-compatibility-binary benchmark-m11`; echo `qualify-m11: ...` | `qualify-consistency`; deps with `benchmark-qualification`; echo behavior wording | Docs `release-qualification.md:24,117-120`, `correctness-invariants.md:971-983`, `deep-check.md`, `backup.md`, `workflow-invariants.md`; release workflow job | B6 |
| `Makefile:355-374` | `release-qualify` comments `third-audit`, `M10`, `M11`, `fourth-audit`; deps `test-third-audit qualify-m10 qualify-m11` | Update comments; deps `test-historical-execution qualify-promotion-quality qualify-consistency` | Docs `release-qualification.md:99-134,195-203`, `CONTRIBUTING.md:108-112`; `go.yml` wiring | B6 |

Comment-only milestone references in Makefile: lines 70, 74, 82, 94, 132,
272, 274, 300, 304, 336, 343, 346, 347, 357, 359, 361, 365, 367, 368.

## 6. CI/nightly/release job names, step names, and release-gate labels

### 6.1 `.github/workflows/go.yml`

| File:line | Current name / text | Replacement | Constraints | Batch |
| --- | --- | --- | --- | --- |
| `go.yml:73` | Step `Lifecycle and state documentation policy` | Keep; runs `scripts/check-lifecycle-docs-policy.sh` | Depends on policy anchors/paths | B3 |
| `go.yml:134-138` | Comment `Permanent third-audit... M5... docs/third-audit-regressions.md`; step `Third-audit reproductions and cross-feature suite`; `run: make test-third-audit` | `Historical-execution reproductions and cross-feature suite`; `run: make test-historical-execution` | Match Make target; docs `correctness-invariants.md:998-999`, `release-qualification.md:21,127` | B6 |
| `go.yml:140-146` | Comment `M10 qualification gate... fourth-audit C1-C8...`; step `M10 correctness, revision-assessment, and promotion qualification`; `run: make qualify-m10` | Behavior wording `Promotion-quality qualification (C1-C8/revision-assessment and promotion surfaces)`; `run: make qualify-promotion-quality` | Match Make target; docs release table label; qualification registry note line 132 mentions workflow jobs | B6 |
| `go.yml:148-153` | Comment `M11 deep-check...`; step `Deep-check consistency fixtures`; `run: make test-deep-check` | Comment remove `M11`; step name unchanged | Release-check label `M11 deep-check consistency fixtures` also changes (6.4); docs `deep-check.md:249-254` | B4 comments/B6 label |
| `go.yml:156-161` | Comment `M11 concurrent backup...`; step `Backup property and fault-injection fixtures`; `run: make test-backup-properties` | Comment remove `M11`; step unchanged | Release-check label `M11 backup property...` changes | B4/B6 |
| `go.yml:220-228` | Comment `M11 bounded benchmark profile`, `scripts/benchmark-budgets/m11.yaml`; step `M11 bounded benchmark profile`; `run: make benchmark-m11` | Comment behavior wording and `qualification.yaml`; step `Bounded qualification benchmark profile`; `run: make benchmark-qualification` | Match Make target, benchmark budgets, docs `benchmarks.md:777-788,921-938,1036-1037,1149-1150` | B6 |
| `go.yml:234-235` | Step `Benchmark budget configs (smoke, full, and M11)` | `Benchmark budget configs (smoke, full, and qualification)` | Config path rename; docs `release-qualification.md:37` | B6 |
| `go.yml:244-248` | Steps `Qualification registry declarations`, `Qualification matrix freshness` | Keep names; generated matrix/registry content updated | `make check-qualification-registry` / `make check-qualification-matrix` | B4/B5 |

### 6.2 `.github/workflows/nightly.yml`

| File:line | Current name / text | Replacement | Constraints | Batch |
| --- | --- | --- | --- | --- |
| `nightly.yml:8-10,74-76,96-104` | Header/comments `M10`, `fourth-audit`, `M11` | Behavior wording | Docs `release-qualification.md:211-219`, `correctness-invariants.md:974-983` quote job names | B4/B6 |
| `nightly.yml:73` | Job ID `m10-qualification` | `promotion-qualification` | Referenced by docs `m10-qualification` and release-qualification summary; no `needs:` here; release.yml needs list separate | B6 |
| `nightly.yml:91-93` | Step `M10 correctness, revision-assessment, and promotion qualification`; `run: make qualify-m10` | Behavior step name; `run: make qualify-promotion-quality` | Match global naming | B6 |
| `nightly.yml:95` | Job ID `m11-qualification` | `consistency-qualification` | Referenced in docs `deep-check.md`, `backup.md`, `workflow-invariants.md`, `release-qualification.md`, `correctness-invariants.md`, `benchmark-history.md` | B6 |
| `nightly.yml:138-140` | Step `M11 bounded benchmark profile`; `run: make benchmark-m11` | Behavior step name; `run: make benchmark-qualification` | Match global | B6 |
| `nightly.yml:20,175,202` | Bead `sandman-wcb.9.3` and `BenchmarkResolveView100kHistory` guarded step | Bead/wording cleanup; benchmark name is behavior-named, keep | B7 (bead removal), not part of audit/M labels beyond comment | B7 |

### 6.3 `.github/workflows/release.yml`

| File:line | Current name / text | Replacement | Constraints | Batch |
| --- | --- | --- | --- | --- |
| `release.yml:27-45` | Hygiene job steps `Qualification registry declarations`, `Qualification matrix freshness` | Keep names | Runs registry/matrix checks | B4/B5 |
| `release.yml:46-50` | Job ID `m10-qualification`; comment `M10`, `fourth-audit C1-C8`, `docs/fourth-audit-fixtures.md` | Job ID `promotion-qualification`; behavior comment and renamed doc path | `needs:` line 102 must match; docs `release-qualification.md:219-225`; CONTRIBUTING:108 | B6 |
| `release.yml:64-66` | Step `M10 correctness, revision-assessment, and promotion qualification`; `run: make qualify-m10` | Behavior step name; `run: make qualify-promotion-quality` | Match global | B6 |
| `release.yml:68-73` | Job ID `m11-qualification`; comments `M11` | Job ID `consistency-qualification`; behavior comments | `needs:` line 102; docs | B6 |
| `release.yml:89-91` | Step `M11 deep-check, property, compatibility, and benchmark gates`; `run: make qualify-m11` | Behavior step name; `run: make qualify-consistency` | Match global | B6 |
| `release.yml:102` | `needs: [hygiene, m10-qualification, m11-qualification]` | `needs: [hygiene, promotion-qualification, consistency-qualification]` | Exact job ID dependency; release must block on renamed jobs | B6 |

Other workflows (`compatibility-releases.yml`, `operator-qualification.yml`,
`reference-document-intelligence.yml`, `sdk.yml`, `security.yml`) contain no
audit/milestone job or step names. `operator-qualification.yml` uses generic
product qualification names and stays; `reference-document-intelligence.yml:2`
contains a bead ID (B7, not this cluster).

### 6.4 `scripts/release-check.sh` gate labels and variables

| File:line | Current | Replacement | Constraints | Batch |
| --- | --- | --- | --- | --- |
| `scripts/release-check.sh:14-39` | Header comments `third-audit`, `M10`, `fourth-audit`, `M11`, `smoke/full/M11` | Behavior wording; `qualification` config | Docs quote gate labels; update comments with labels | B4/B6 |
| `release-check.sh:144` | `m11_budget="./scripts/benchmark-budgets/m11.yaml"` | `qualification_budget="./scripts/benchmark-budgets/qualification.yaml"` | Also line 176 `--config "$m11_budget"` -> `qualification_budget`; Makefile/release docs | B6 |
| `release-check.sh:147` | `printf 'release-check: gate: lifecycle/state docs policy'` | Keep | `docs` references static policy | B3 |
| `release-check.sh:155` | `run_make_gate "third-audit cross-feature suite" test-third-audit` | `run_make_gate "historical-execution cross-feature suite" test-historical-execution` | Failure label docs; match target | B6 |
| `release-check.sh:156` | `run_make_gate "M10 correctness, revision-assessment, and promotion surface suite" qualify-m10` | `run_make_gate "promotion-quality qualification suite" qualify-promotion-quality` | Label appears in `docs/release-qualification.md:145-165` narrative; update | B6 |
| `release-check.sh:157` | `run_make_gate "M11 deep-check consistency fixtures" test-deep-check` | `run_make_gate "deep-check consistency fixtures" test-deep-check` | `docs/deep-check.md:249-251` quotes exact `release-check: gate: M11 deep-check consistency fixtures`; update | B6 |
| `release-check.sh:158` | `run_make_gate "M11 backup property and fault-injection fixtures" test-backup-properties` | `run_make_gate "backup property and fault-injection fixtures" test-backup-properties` | `docs/backup.md:449-451` quotes label; update | B6 |
| `release-check.sh:167` | `run_make_gate "M11 bounded benchmark profile" benchmark-m11` | `run_make_gate "bounded qualification benchmark profile" benchmark-qualification` | Docs `benchmarks.md`, `release-qualification.md:39` | B6 |
| `release-check.sh:180` | `run_make_gate "benchmark smoke profile" benchmark-smoke` | Keep | No milestone name | — |

Release-qualification documentation gate names to synchronize (same B6 pass):
`docs/release-qualification.md:21-26` table rows and `:37,39`; `:68-81`
evidence wording; `:99-134` gate lists and `test-*` prefix contract; `:145-165`
release-check narrative; `:190-225` CI/nightly/release summaries; `:250-260`
policy anchor bullet; `:337-342` gate-change prefix guidance. Also
`docs/deep-check.md:233-254`, `docs/backup.md:423-452`,
`docs/workflow-invariants.md:24,43-48`, `CONTRIBUTING.md:108-112`,
`docs/test-environment.md:42,132-134`, `docs/correctness-invariants.md:963-1026`,
`docs/results`/`fourth-audit-*`, and `docs/qualification-levels.md` /
`docs/qualification-evidence.md` links.

## 7. Docs-policy anchors and path references

Policy script: `scripts/check-lifecycle-docs-policy.sh` (invoked by
`Makefile:332-334`, `go.yml:73`, `release-qualify`, `release-check.sh:146-148`).
It checks only four documents and fixed literals:

| Anchor / check | Script location | Documentation location | Rename/alias impact | Batch |
| --- | --- | --- | --- | --- |
| Required docs exist/non-empty: `docs/lifecycle-models.md`, `docs/state-ownership.md`, `docs/recovery-indexes.md`, `docs/correctness-invariants.md` | `scripts/check-lifecycle-docs-policy.sh:45-60` | Each document | Do not move/rename these paths without updating script and all links | B3 |
| `make test-lifecycle` | `:72` | `docs/lifecycle-models.md:394` (also :433-444) | Target stays, no change needed | — |
| `internal/lifecycle` | `:73` | `docs/lifecycle-models.md:4,16,206,...` | Keep import path/package mention | — |
| `TestStateOwnershipDocInSync` | `:75` | `docs/state-ownership.md:6-7`; generated by `internal/stateinventory/docs.go:56-57` | Must preserve literal in generated doc; if doc regenerated, keep anchor | B3 |
| `internal/stateinventory` | `:76` | `docs/state-ownership.md:3,179`; `docs.go:49-54,188` | Keep; registry path is product state inventory | — |
| `lifecycle-models.md` | `:78` | `docs/correctness-invariants.md:1047` | Link guard also requires target exists | B3 |
| `third-audit-regressions.md` | `:79` | `docs/correctness-invariants.md:989` | **Hard literal anchor**: renaming `docs/third-audit-regressions.md` requires editing both script:79 and correctness-invariants:989 in the same change; otherwise `--static-only` fails | B3, atomic |
| Relative Markdown links in the four required docs | script `:119` uses `check_doc_links`; fenced blocks skipped | `correctness-invariants.md` links at :559, 989, 991, 993, 995, 997, 1006, 1009, 1011, 1013, 1088, 1091, 1093, 1095, 1365, 1763; `recovery-indexes.md:302` references M11 budget profile | Any archive/move/rename of `third-audit-*`, `fourth-audit-*`, `m13-boundaries.md`, or `fourth-audit-verification.md` must update these links in the same change or `--static-only` fails (link resolution, not anchor validation) | B2/B3/B4 |
| Heading anchor `#11-fourth-audit-guarantees-c1-c12` | not script-checked | `docs/correctness-invariants.md:1078`; linked from `docs/fourth-audit-acceptance.md:18`, `fourth-audit-archive.md:13`, `fourth-audit-fixtures.md:14`, `fourth-audit-verification.md:13,55`, `runbook-operations.md:652` | Renaming heading requires updating all six inbound links; anchors are not checked by policy script | B3/B4 |
| Heading anchor `#10-enforcement-and-ci` | not script-checked | `docs/correctness-invariants.md` section 10; linked `fourth-audit-verification.md:55` | Keep heading or update link | B3 |
| `#explicit-limitations-and-deferred-items` | not script-checked | `docs/fourth-audit-verification.md:358`; linked `correctness-invariants.md:1763` (policy doc!), `fourth-audit-archive.md:120`, `m13-boundaries.md:775`, `m13-expansion-ranking.md:468` | If archived/renamed, update all four targets; policy doc link must resolve | B2/B3/B4 |
| `#command-results`, `#benchmark-evidence-and-limitations`, `#compatibility-evidence-and-limitations`, `#boundaries`, `#owners-and-approvals`, `#finding-resolution-evidence-c1-c12`, `#finding-resolution-evidence-b1-b10`, `#explicit-deferrals-and-blockers` | not script-checked | `third-audit-*` and `fourth-audit-*` headings; inbound links listed in section 7.2 below | Preserve anchors when moving/renaming docs; update inbound links | B2/B3 |
| `#m10-revision-assessment-promotion-and-operator-surfaces` | not script-checked | `docs/fourth-audit-fixtures.md:95`; linked `docs/release-qualification.md:23` | Rename heading along with `docs/fourth-audit-fixtures.md` replacement; update link | B3 |
| `#cross-feature-matrix-12-interactions` | not script-checked | `docs/third-audit-regressions.md:31`; linked `third-audit-verification.md:133` | Preserve if file retained; update link if archived | B2/B3 |
| m13 boundary anchors (`#identity-and-access`, `#capacity-management`, `#approvals-and-risk-gates`, `#shared-object-storage-and-worker-transfer`, `#cross-installation-replication`, `#federated-execution`, `#current-trust-boundaries`, etc.) | not script-checked | 72 anchored links into `docs/m13-*.md`; `correctness-invariants.md:559,1365` are in policy-scanned doc | Rename m13 files without changing section headings; update all link targets/anchors; policy doc links must resolve | B4 |
| State operator-doc link guard (Markdown link target `state-ownership.md`) | not policy script; `state_ownership_docs_test.go:18-49` | `docs/upgrade-recovery.md`, `docs/migrations.md`, `docs/backup.md`, `docs/runbook-operations.md`, `docs/storage-retention.md` | Do not rename `state-ownership.md`; if editing operator docs, keep link text; `TestStateOwnershipDocInSync` keeps generated doc synced | B3 |
| Lifecycle/state sync guards | policy script `:126-140` | `TestStateOwnershipDocInSync`, `TestStateOwnershipRegistryGuard`, lifecycle model tests | Only run without `--static-only`; must remain green if docs touched | B3 |

Audit-doc inbound link summary (27 Markdown files, 190 lines outside
`docs/audits/`): heaviest are `fourth-audit-archive.md` (31),
`third-audit-archive.md` (21), `fourth-audit-acceptance.md` (17),
`fourth-audit-verification.md` (16), `correctness-invariants.md` (14),
`third-audit-verification.md` (13), `third-audit-acceptance.md` (11),
`runbook-operations.md` (8), `release-qualification.md` (7),
`m13-federated-execution-design.md` (7), `m13-expansion-ranking.md` (7),
`third-audit-fixtures.md` (1), `third-audit-regressions.md` (referenced by
`correctness-invariants`, `third-audit-verification`, ADR 0004, Canary? no),
plus `scripts/check-lifecycle-docs-policy.sh`. `docs/fourth-audit-fixtures.md`
is cited by `qualification-registry.json` lines 132, 172, 278, 369, 456, 667.

## 8. Qualification and state registry references

### 8.1 Qualification registry and generated matrix

| Artifact | Lines / references | Audit/milestone content | Replacement / action | Constraints |
| --- | ---: | --- | --- | --- |
| `docs/qualification-registry.json` | 942 lines; 36 lines match audit/process names | Test entries: `TestThirdAudit` 9 lines (198, 203, 204, 232, 235, 266, 355, 580, 616); `TestFourthAudit` 20 lines (130, 131, 158, 159, 160, 165, 166, 169, 170, 171, 361-364, 437, 454, 455, 664-666); `TestFifthAudit` 0. Paths: `third_audit_cross_feature_test.go` (5), `third_audit_fixtures_test.go` (3), `internal/watch/third_audit_writers_test.go` (1), `docs/fourth-audit-fixtures.md` (6 gate entries), `backup_consistency_c3_test.go` (3), `backfill_b4_b6_b7_test.go` (3), `crash_harness_p1_test.go` (2), `publication_durability_p1_test.go` (2), `recovery_journal_p2_test.go` (1); commands `make test-third-audit` (3), `make test-fourth-audit` (0), `make qualify-m10` (6); note line 132 `m10-qualification`, `M10`, `fourth-audit`, line 210 gap `L6: third-audit fixture gate...`; line 448 `TestP2PublicationJournalCrashBeforeIntent` | Replace paths/names/commands with section 3-6 proposals; replace gate notes/job names; replace gap wording with behavior wording; preserve product `audit` test entries (`audit_test.go` line 722, etc.) and qualification feature summaries (e.g., "audit manifests" line 248) | `scripts/check-qualification-registry.sh:149-163` errors on missing cited paths or missing `name` substrings in test/benchmark/script files; matrix digest depends on full registry canonical JSON |
| `docs/qualification-matrix.json` | 3,901 lines; 80 lines match audit/process names | Derived copy of registry: `TestThirdAudit` 15, `TestFourthAudit` 40, `make test-third-audit` 3, `make qualify-m10` 6, `fourth-audit-fixtures.md` 6, `third_audit_` 9; paths lines 111-117 (`publication_durability_p1_test.go`), 712-738 (`backfill_b4_b6_b7_test.go`), 1282-1294 (`backup_consistency_c3_test.go`), 1655-1667 (`crash_harness_p1_test.go`, `recovery_journal_p2_test.go`) | Do not hand-edit; regenerate with `scripts/qualification-matrix.sh --write` after registry edit | `scripts/qualification-matrix.sh:101-105,150-151,535-570`; `--check` fails stale JSON/MD; matrix digest changes |
| `docs/qualification-matrix.md` | 366 lines; line 124 | `L6: third-audit fixture gate is wired into release-qualify/CI...` | Generated from registry gaps; edit registry line 210 then regenerate | Same generator; `make check-qualification-matrix` |
| `docs/qualification-levels.md` | line 24 | Link to `third-audit-verification.md` | Update to behavior/historical filename | Docs link check not policy-scanned, but links must resolve in reachability audit |
| `docs/qualification-evidence.md` | line 8 | Link to `fourth-audit-verification.md` | Update target | Same |
| `scripts/release-check.sh`, `Makefile`, CI | see section 6 | Registry/matrix freshness gates | Keep targets; update any gate label wording | `make check-qualification-registry`, `make check-qualification-matrix` |

Process-name paths in registry/matrix (B7 coupling): `publication_durability_p1_test.go`
(2 registry / 2 matrix lines), `crash_harness_p1_test.go` (2/2),
`recovery_journal_p2_test.go` (1/1), `backfill_b4_b6_b7_test.go` (3/3),
`backup_consistency_c3_test.go` (3/3), `TestP2PublicationJournalCrashBeforeIntent`
(line 448), `internal/watch/third_audit_writers_test.go` (1/1). Any B7 file
rename must update these paths and regenerate the matrix; otherwise
`check-qualification-registry` fails before matrix generation.

### 8.2 State ownership registry

- `docs/state-ownership.md` (183 lines, generated by
  `internal/stateinventory/docs.go`) and `internal/stateinventory/registry.go`
  contain no audit-round, M10-M14, or m13 identifiers. The `audit` root/table
  rows (`docs/state-ownership.md:36,79`; `internal/stateinventory/registry.go:648-669`)
  are product mutation/security audit semantics and must stay.
- Policy literals `TestStateOwnershipDocInSync` and `internal/stateinventory`
  are emitted by `internal/stateinventory/docs.go:56-57,49-54`; keep them if
  regenerating the doc (`UPDATE_STATE_OWNERSHIP_DOC=1 go test ./internal/stateinventory -run '^TestStateOwnershipDocInSync$'`).
- `state_ownership_docs_test.go:18-49` requires Markdown links targeting
  `state-ownership.md` in five operator docs; do not break when editing links.
- No state registry audit-round refs were found. The only
  `M10/M11` hits in registry-adjacent code are product/qualification notes in
  `docs/qualification-registry.json` and test comments handled above.
- `docs/recovery-indexes.md:88,91,107` M2 retention and `:302` M11 budget
  profiles: rewrite M-label prose while preserving links/anchors.
- `docs/lifecycle-models.md:1` title `(M6)` and `:4` bead `sandman-9j9.2.28`:
  remove milestone/bead wording; keep `make test-lifecycle` and
  `internal/lifecycle` literals for policy script.

## 9. Benchmark budget names, workloads, and artifacts

| Cluster / file:line | Current name / occurrence | Replacement | Constraints / couplings | Batch |
| --- | --- | --- | --- | --- |
| `scripts/benchmark-budgets/m11.yaml:1,3,13,15,30` | Filename `m11.yaml`; title `Sandman M11 bounded benchmark budgets`; description `...for M11 transfer...`; note cites `make benchmark-m11` and regex containing `FourthAuditOps` | `scripts/benchmark-budgets/qualification.yaml`; title `Sandman bounded qualification benchmark budgets`; description behavior wording; note cites `make benchmark-qualification` and new benchmark regex | Hardcoded in `Makefile:280,318`, `release-check.sh:144,176`, `budget_test.go:467-472,551-570`, `benchmark-history.sh:144`, docs; config schema accepts arbitrary `--config` path, so no schema change | B6 |
| `scripts/benchmark-budgets/m11.yaml:189,212,237,257,280,310` | Six `benchmark: BenchmarkFourthAuditOps/{provenance_indexes,deep_check,connectors,events,dataset_explorer,usage_queries}` rules; lines 12-16, 18-30 comments mention M11/fourth-audit/audit C9 | `BenchmarkOperationsMatrix/...` (or `BenchmarkQualificationOperations/...`) matching chosen benchmark name; behavior comments | Must match all three budget configs and `budget_test.go` required lists | B6 |
| `scripts/benchmark-budgets/smoke.yaml:10,589,612,637,657,680,710` | Comment references artifact `fourth-audit-ops-smoke-b5ebb5a.jsonl`; six `BenchmarkFourthAuditOps/*` rules | Update artifact path and benchmark rule names | `budget_test.go` smoke required list lines 497-502; rules missing fail validation | B6 |
| `scripts/benchmark-budgets/full.yaml:9,607,630,655,675,698,728` | Comment references artifact `fourth-audit-ops-full-b5ebb5a.jsonl`; six `BenchmarkFourthAuditOps/*` rules | Update artifact path and benchmark rule names | `budget_test.go` full required list lines 539-544; full config comments/baselines | B6 |
| `fourth_audit_ops_bench_test.go:15,92-95,309-312,457-460,610-613,866-869,1117-1120,1191-1200` | `SANDMAN_BENCH_FOURTH_*` fixture knobs (`FOURTH_PROVENANCE_REVISIONS/SAMPLES`, `FOURTH_DEEP_JOBS/SAMPLES`, `FOURTH_CONNECTORS`, `FOURTH_EVENTS`, `FOURTH_EXPLORER_FILES`, `FOURTH_USAGE_JOBS` etc.); `BenchmarkFourthAuditOps` at 1194 and six `b.Run` names at 1195-1200 | Optional `SANDMAN_BENCH_OPERATIONS_*` / `OPERATIONS_*` knobs (or retain `FOURTH_*` env names as compatibility aliases in benchmark config parsing); `BenchmarkOperationsMatrix` / `BenchmarkQualificationOperations`; preserve subtest names (`provenance_indexes`, `deep_check`, `connectors`, `events`, `dataset_explorer`, `usage_queries`) unless budgets and JSONL change | Env knobs are test-only, not documented product contract; if renamed, update `docs/benchmarks.md:1088-1165` knob table and any scripts that set them (none found in repo other than benchmark source/docs). Subtest names are budget keys and JSONL `benchmark` suffixes | B6 |
| `Makefile:317` | `--bench '^Benchmark(...\|IndexQuery\|FourthAuditOps)$'` | Replace `FourthAuditOps` with new benchmark name | Must match `scripts/benchmarks.sh` regexes and budget configs | B6 |
| `scripts/benchmarks.sh:17,110,112` | Header comment `fourth-audit provenance/...`; smoke/full regexes include `FourthAuditOps` | Behavior comment; replace `FourthAuditOps` with new benchmark name in both regexes | Users pass `--bench '^BenchmarkFourthAuditOps$'` in docs `benchmarks.md:1120-1133`; update docs alongside | B6 |
| `scripts/benchmarkbudgets/budget_test.go:458,467-472,497-502,539-544,551-570,584` | `TestRealBudgetConfigsValidateAndCoverAuditedScenarios`; `m11.yaml` load and variable `m11`; required lists with six `BenchmarkFourthAuditOps/*` names | Rename test `TestRealBudgetConfigsValidateAndCoverQualificationScenarios` (or `...CoverConfiguredScenarios`); `qualification.yaml`; lists use new benchmark names | `m11` is local variable only; config `profile` remains `smoke` for qualification config; `requiredBenchmarks` map keys derive from YAML `benchmark:` keys | B6 |
| `testdata/benchmarks/fourth-audit-ops-smoke-b5ebb5a.jsonl` and `...-full-...jsonl` | Filenames; 6 records each; each JSON record `"benchmark":"BenchmarkFourthAuditOps/..."` | `testdata/benchmarks/operations-smoke-b5ebb5a.jsonl` / `operations-full-b5ebb5a.jsonl` (or `qualification-operations-*`), and update `"benchmark"` field to new benchmark name if benchmark renamed; otherwise retain old JSONL names and document historical benchmark name | Docs `benchmark-baselines.md:885-908`, `benchmarks.md:1122-1163`, `fourth-audit-verification.md:206-215` use them with `SANDMAN_BENCH_QUALIFY_METRICS`; budget checker matches record `benchmark` to config rules, so old field names cannot evaluate against renamed configs. Do not alter metrics/provenance timestamps; update only field/filename if renaming, or keep alias mapping in checker | B6 |
| `docs/benchmarks.md:756,769,777-788,877-938,1020-1037,1088-1165` | M11 config/commands; heading `## Fourth-audit operation benchmarks (M14)`; section `### Fourth-audit budget profiles...`; `### Fourth-audit recorded measured results...`; artifact names/commands | Behavior wording: "Qualification benchmark profile", "Operations benchmark workloads", "Operations benchmark budget profiles", "Operations recorded measured results"; new config/artifact/benchmark names | Heading anchor `#fourth-audit-operation-benchmarks-m14` is linked by `benchmark-baselines.md:908`, `fourth-audit-verification.md:210`, `m13-capacity-scheduling-design.md:96`, `m13-expansion-ranking.md:42`; update all if heading changes | B6 |
| `docs/benchmark-baselines.md:1,527-541,861-908` | Title `M6 audit 7.4`; M11 profile; heading `Fourth-audit operation baselines (2026-12-21, sandman-hb7y)`; anchor `#fourth-audit-operation-baselines-2026-12-21-sandman-hb7y`; artifact names; link to benchmarks anchor | Behavior title; heading `Operations baselines (2026-12-21)`; anchor `#operations-baselines-2026-12-21`; new artifact/config names; update link `fourth-audit-verification.md:211` | `docs/fourth-audit-verification.md:204-215` quotes both anchors and artifact paths | B6 |
| `docs/release-qualification.md:37,39` | Table row `M11 bounded benchmark profile`; config path `scripts/benchmark-budgets/m11.yaml`; benchmark list includes `BenchmarkFourthAuditOps`; regex quoted | Behavior row/name; `qualification.yaml`; new benchmark name | Matches Make/CI/release-check labels | B6 |
| `docs/fourth-audit-verification.md:204-215` | Fourth-audit operation workloads, benchmark name, anchors, artifact paths, M11 profile note | Update all names/anchors/links | Doc may be archived in B2; update inbound links if retained | B2/B6 |
| `scripts/check-benchmark-budgets` / `scripts/benchmarkbudgets` | Budget rules keyed by exact benchmark/subtest names | No code change if only YAML/benchmark names updated consistently; optional alias handling only if old JSONL/config compatibility is required | Verify with `scripts/qualification-matrix`? No: run `go test ./scripts/benchmarkbudgets` and `make benchmark-budgets` after B6 (main agent verification) | B6 |

## 10. m13 design documents and milestone prose labels

### 10.1 Nine `m13-*` design documents

Total 8,986 lines. `m13-` occurs 154 lines in 29 files outside
`docs/audits/`; 53 of those lines are outside the nine m13 docs themselves;
7 Go comment lines; 72 anchored links into m13 docs.

| Current path | Lines | Inbound `m13-*.md` link lines (all outside audits) | Proposed behavior path | Notes / constraints | Batch |
| --- | ---: | ---: | --- | --- | --- |
| `docs/m13-approvals-risk-gates-design.md` | 816 | 7 | `docs/deployment-approvals-and-risk-gates.md` | Title/adr label `(M13 design)`; linked from `m13-boundaries`, `docs/cli-discoverability`, `client/approvals.go:4`, `internal/cli/approval.go:5`, `api_promote_approvals.go:4`, `docs/release-qualification.md`? see grep | B4 |
| `docs/m13-boundaries.md` | 848 | 55 | `docs/feature-boundaries.md` (or long descriptive alternative from B1) | 18 external files include README:200,212; `correctness-invariants.md:559,1365` (policy doc); 72 anchored links to subheadings; preserve headings/anchors | B4 |
| `docs/m13-capacity-scheduling-design.md` | 1,038 | 3 | `docs/capacity-management-and-scheduling.md` | Title `(M13 design)`; links to `third-audit-acceptance.md:17`, benchmark anchor `:96` | B4 |
| `docs/m13-dataset-replication-design.md` | 1,528 | 10 | `docs/dataset-replication-and-trust.md` | Linked from `api_replication.go:4`, `client/replication.go:5`, `dataset-replication.md:6`, etc. | B4 |
| `docs/m13-expansion-ranking.md` | 482 | 34 | `docs/expansion-priorities.md` | References `fourth-audit-archive.md:13`, `fourth-audit-acceptance.md:44,267`, `fourth-audit-verification.md:118,468`, `third-audit-acceptance.md:185`, benchmark anchor `:42` | B4 |
| `docs/m13-federated-execution-design.md` | 1,090 | 9 | `docs/federated-execution-and-remote-trust.md` | `internal/federation/capabilities.go:21`, `doc.go:2` | B4 |
| `docs/m13-identity-access-design.md` | 1,127 | 15 | `docs/adr/0015-project-scoped-identity-and-access.md` (already titled ADR 0015) | Linked from `workspace-model.md`, `security/authentication.md`, `security/sandman-threat-model.md`, `docs/release-qualification`?; 5 links outside m13 | B4 |
| `docs/m13-multiuser-sessions-oidc-design.md` | 1,224 | 21 | `docs/adr/0016-multiuser-sessions-oidc.md` (already titled ADR 0016) | Linked from auth/threat/workspace docs; anchor `#bounded-implementation-status-sandman-5uu` should be renamed to behavior anchor when bead removed | B4 |
| `docs/m13-shared-object-storage-design.md` | 833 | 6 | `docs/shared-object-storage-and-transfer.md` | Linked from `docs/shared-object-storage.md`, `m13-boundaries`, `operations`, etc. | B4 |

Additional `m13` references: `README.md:200,212`; `docs/architecture-runjob.md:9`;
`docs/capacity-planning.md:8`; `docs/cli-discoverability.md:50`;
`docs/correctness-invariants.md:559,1365`; `docs/dataset-replication.md:6,12,97`;
`docs/federated-execution-prototype.md:4`; `docs/operations.md:132`;
`docs/security/authentication.md:25,139,197-200`;
`docs/security/sandman-threat-model.md:21,32,221`; `docs/shared-object-storage.md:7`;
`docs/workspace-model.md:6-7,43-44,118,266,298-299,317,354-355`;
`docs/readme-migration-map.md` (13 lines, planning artifact); 7 Go comments at
`api_promote_approvals.go:4`, `api_replication.go:4`, `client/approvals.go:4`,
`client/replication.go:5`, `internal/cli/approval.go:5`,
`internal/federation/capabilities.go:21`, `internal/federation/doc.go:2`.
`docs/audits/*` (29+ lines) are reports, not active docs; do not edit for
cleanup unless a batch explicitly updates reports.

### 10.2 M10-M14 (and M5-M9) prose/comment labels

| ID | Files / lines (outside audits, comparable to B1) | Behavior replacement / action | Batch |
| --- | --- | --- | --- |
| M5 | 11 / 37 | "historical execution correctness" / feature names; includes `Makefile:58-64`, `go.yml:134-136`, `third_audit_cross_feature_test.go`, `correctness-invariants.md`, `internal/cache/third_audit_revision_test.go` | B4/B5 |
| M6 | 25 / 60 | "execution identity, lifecycle models, and large-scale qualification"; `docs/lifecycle-models.md:1`, `docs/benchmarks.md:5-6,296,540,710,744,913,1556,1704,1723`, `docs/benchmark-baselines.md:1,14,25,415-416,535,582,596,603,692`, `m6_sideeffects_cache_test.go` filename, `third_audit_cross_feature_test.go:16`, `large_scale_bench_test.go:3`, history provenance files | B4/B7 |
| M7 | 5 / 8 | "developer adoption and promotion command"; `third_audit_cross_feature_test.go:13,858`, `correctness-invariants.md`, ADR 0005 | B4/B5 |
| M8 | 5 / 11 | "long-running installations and storage-engine work"; ADR 0005, benchmark docs/baselines, `docs/test-environment.md`, `third-audit-archive.md` | B4 |
| M9 | 9 / 17 | "qualification, compatibility, and rollout tooling"; `go.yml:206` comment (`M9 TestCompatibilityMatrix*`), `compatibility_matrix_test.go:4`, benchmark history, fourth-audit archive, rollout/rollback drill, test environment, third-audit acceptance/archive/verification | B4/B7 |
| M10 | 18 / 90 | "promotion, quality, backup, and recovery qualification"; Makefile lines 33, 74, 336-341; CI go.yml:140-145; nightly 8,74-75,91; release 47-48,64; CONTRIBUTING:108; ADR 0009; correctness-invariants; fourth-audit docs; qualification registry/matrix; readme migration map; release qualification/check; `upload_completion_test.go:5,8,11` | B4/B6 |
| M11 | 26 / 117 | "deep consistency, backup-property, compatibility, and bounded benchmark qualification"; Makefile lines 33, 82, 94, 132, 272-304, 343-353; go.yml:148,156,220-234; nightly:9,95-101,138; release:17-24,68-73,89; CONTRIBUTING:109; ADRs 0007/0010; backup/deep-check/benchmark docs; correctness-invariants; fourth-audit docs; m13 docs; recovery-indexes:302; release qualification/check; budget YAML | B4/B6 |
| M12 | 12 / 20 | design areas: "source connectors, dataset contracts, event bus, and workspaces"; ADRs 0008/0011/0012/0013, cloud connector abstraction, fourth-audit docs, m13 docs | B4 |
| M13 | 17 / 59 | per-document behavior names (section 10.1); README, capacity-planning, federated prototype, fourth-audit docs, 9 `docs/m13-*.md`, readme migration map, threat model, workspace model | B4 |
| M14 | 17 / 32 | "operations benchmark/evidence and workflow invariants"; benchmarks, correctness-invariants, fourth-audit docs, m13 docs, release qualification, workflow invariants, `fourth_audit_ops_bench_test.go:3`, `workflow_boundary_fault_test.go:4`, `workflow_invariant_test.go:3` | B4/B6 |

Go comments carrying milestone labels: `fourth_audit_ops_bench_test.go:3`,
`internal/cache/third_audit_revision_test.go:10`,
`large_scale_bench_test.go:3`, `compatibility_matrix_test.go:4`,
`upload_completion_test.go:5,8,11`, `workflow_boundary_fault_test.go:4`,
`workflow_invariant_test.go:3`, `third_audit_cross_feature_test.go:3,13,16,858`.
Product docs (not rename targets) include `docs/m13-boundaries.md` (title and
M13 prose), `docs/m13-expansion-ranking.md`, `docs/m13-*/` all nine files.
Task wording in docs such as `docs/m13-approvals-risk-gates-design.md:11,95,106`,
`docs/m13-boundaries.md:6,57,182,...`, `docs/m13-capacity-scheduling-design.md:12-13,714,717`,
etc. should be rewritten to behavior/scope names, not only regex-replaced.

## 11. False-positive exclusions

Do not rename or classify these as audit-round/milestone artifacts:

- Product mutation/security/promotion/federation/backup audit semantics:
  `audit.go`, `audit_test.go`, `TestAuditRecordsMutations` (:58),
  `TestAuditRecordsRejectedAuth` (:150), `TestAuditAppendsAcrossRestart` (:181),
  `TestPromoteApplyCASAdvancesOnceAndAudits` (`api_promote_apply_test.go:140`),
  `TestPromoteApplyMissingEvidenceAndAuditLog` (:952),
  `TestPromotionApprovalApproveConsumeAudit` (`api_promote_approvals_test.go:145`),
  `TestBackupScheduleRedactionAuditAndStateInventory` (`backup_schedule_test.go:578`),
  `TestEventSubscriptionLifecycleAckReplayAndAudit`
  (`event_subscriptions_integration_test.go:642`),
  `TestIdentityAuditAttributionAndRedaction` (`identity_access_test.go:578`),
  `TestSecurityFailClosedIdentityTrustAndBoundedAudit`
  (`internal/federation/security_test.go:136`),
  `TestOIDCInviteOnlyProvisioningAndAuditRedaction`
  (`multiuser_oidc_test.go:525`),
  `TestTransactionConcurrentStagingAuditShape`
  (`transaction_concurrency_test.go:116`), `internal/federation/audit.go`,
  `docs/m13-identity-access-design.md:765,786`, `docs/backup.md:6,278`,
  `docs/document-ingestion-reference.md:455`, `document_intelligence_reference_test.go:932`,
  `docs/qualification-registry.json:722` (`audit_test.go`).
- `first-audit` has 0 hits. `second-audit` (`docs/correctness-invariants.md:589,591`,
  `docs/architecture-runjob.md:132`) is prose about older guarantees; map to
  behavior heading in B4, not a test/milestone filename.
- `M1`/`M2` fixture strings in `input_binding_test.go:478,520` are test commit
  content, not milestones.
- `B1`/`B2`/`C1`/`C2`/`B4`/`C3` tokens in conformance/matrix/fixture data:
  `conformance/cross_test.go`, `conformance/rapid_pairing_conformance_test.go`,
  `adr_input_binding_test.go:65-68`, `backfill_b4_b6_b7_test.go:96-97` fixture
  values, `docs/adr/0006-worker-placement-scoring.md:657-662`,
  `docs/adr/0009-revision-assessment.md:45,496`; `B2` is also Backblaze B2 in
  `docs/cloud-connector-abstraction.md`, `docs/cloud-object-storage-connectors.md`.
- `P1`/`P2` as priority tiers or image formats in
  `docs/security/sandman-threat-model.md:172-196`,
  `docs/cloud-connector-abstraction.md:371-448`,
  `docs/local-workflows.md:64-91`, `docs/quickstart.md:328-331`; exclude those
  from process-name cleanup. Actual `*_p1_test.go`/`*_p2_test.go` filenames and
  `TestP2*` functions are process names and remain rename candidates (section
  3.2 / B7).
- `phase_timeout_test.go` is product job-phase timeout behavior.
- `batch` in connector/watch docs refers to data batching, not `Batch B`.
- `scripts/benchmark-baselines.md` and `testdata/benchmarks/history/` M6/M14
  capture provenance: preserve measured values/timestamps; rewrite process
  labels or move raw captures with neutral provenance (B2/B7), do not alter
  metrics.
- `docs/qualification-matrix.json` is generated; never edit directly.
- `operator-qualification.yml` / generic `qualification` names are product
  qualification workflow names, not M10/M11 audit labels; retain.
- Binary grep hit `web/web-app-manifest-512x512.png` on `\bM(10...)\b` is a
  binary false positive; use `git grep -I` for all terminology scans.
- `sandman-*` product names/paths (`sandman-m11.jsonl`, `sandman-worker`,
  `sandman-qualification`, etc.) are not bead IDs or milestone identifiers
  (B1 section 3.8); only curated bead IDs and explicit M/audit labels are in
  scope.
- `audit` in test/benchmark names `TestRealBudgetConfigsValidateAndCoverAuditedScenarios`
  is evidence wording, not product audit trail; optionally rename to
  `...QualificationScenarios` in B6, but not an audit-round artifact.

## 12. Reproducible grep patterns

Run from the worktree root. `-- ':!docs/audits/*'` excludes these inventory
reports; add `-I` to skip binary assets. Use `-n` for line anchors.

```sh
# Test functions and filenames
git grep -nI -E '^func Test(Third|Fourth|Fifth)Audit' -- '*_test.go'
git ls-files '*_test.go' | grep -Ei '(audit|m[0-9]|milestone|_p[12]_|_c[0-9]_|_b[0-9]|batchb|q9y)'
git grep -nI -E '\bTest(Third|Fourth|Fifth)Audit' -- ':!docs/audits/*'

# Make/CI/release gate names
git grep -nI -E 'test-third-audit|test-fourth-audit|qualify-m10|qualify-m11|benchmark-m11|M11_BENCH_TIMEOUT|m10-qualification|m11-qualification' -- ':!docs/audits/*'
git grep -nI -E 'BenchmarkFourthAuditOps|fourth-audit-ops-|benchmark-budgets/m11\.yaml' -- ':!docs/audits/*'
git grep -nI -E 'M(10|11|12|13|14)' -- ':!docs/audits/*'

# m13 documents/comments
git grep -nI -E 'm13-[a-z-]+\.md' -- ':!docs/audits/*'
git grep -nI -E 'm13-' -- '*.go'

# Docs-policy anchors and audit-doc links
grep -nE 'required_docs|require_anchor|third-audit-regressions|TestStateOwnership|internal/stateinventory|make test-lifecycle|internal/lifecycle' scripts/check-lifecycle-docs-policy.sh
git grep -nI -E '\]\([^)]*(third-audit|fourth-audit|m13-)[^)]*\)' -- '*.md' ':!docs/audits/*'

# Qualification/state registry
grep -nE 'TestThirdAudit|TestFourthAudit|TestFifthAudit|third_audit_|fourth-audit-fixtures|third-audit|make test-third-audit|make qualify-m10' docs/qualification-registry.json
grep -cE 'TestThirdAudit|TestFourthAudit|TestFifthAudit|third_audit_|fourth-audit-fixtures|third-audit|make test-third-audit|make qualify-m10' docs/qualification-matrix.json
git grep -nI -E 'third-audit|fourth-audit|M10|M11|M12|M13|M14' -- docs/state-ownership.md internal/stateinventory docs/lifecycle-models.md docs/recovery-indexes.md

# Policy static check
env -u SANDMAN_AUTH_USER -u SANDMAN_AUTH_PASSWORD -u SANDMAN_ADDR \
  GOTOOLCHAIN=go1.26.5 scripts/check-lifecycle-docs-policy.sh --static-only
```

Raw counts from these scans at `6fd31f6` (excluding `docs/audits/`):
`TestThirdAudit` 14 files/162 lines (24 funcs/4 files),
`TestFourthAudit` 26 files/233 lines (41 funcs/16 files),
`TestFifthAudit` 4 files/8 lines (1 func/1 file),
`test-third-audit` 12/36, `test-fourth-audit` 7/18,
`qualify-m10` 15/62, `qualify-m11` 11/29, `benchmark-m11` 11/30,
`m10-qualification` 8/13, `m11-qualification` 10/21,
`BenchmarkFourthAuditOps` 11/70, `fourth-audit-ops-` 5/11,
`m13-` 29/154. A single-file scan of `docs/qualification-registry.json`
returns 36 matching lines; `docs/qualification-matrix.json` returns 80.

## 13. Batch order and compatibility/alias summary

1. **B2/B3 (H2 docs/link map + policy anchors):** archive/remove historical
   audit evidence and planning artifacts only after updating inbound links;
   keep the four policy docs reachable. If renaming
   `docs/third-audit-regressions.md`, edit
   `scripts/check-lifecycle-docs-policy.sh:79` and
   `docs/correctness-invariants.md:989` in the same change. Update
   `correctness-invariants.md` links at lines 559, 989-1013, 1088-1095, 1365,
   1763 and preserve/redirect heading anchors (`#11-fourth-audit-guarantees-c1-c12`,
   `#explicit-limitations-and-deferred-items`, `#10-enforcement-and-ci`,
   `#command-results`, etc.) whenever headings or docs move. Update
   `docs/qualification-levels.md:24`, `qualification-evidence.md:8`,
   `runbook-operations.md:637-659`, `revision-assessment.md:26-29`,
   `release-qualification.md:68-81`, ADRs 0004/0014, and `quals` links.
2. **B4 (H3 labels/docs):** replace M10-M14/M5-M9 prose and comments with
   behavior wording; rename the nine `docs/m13-*.md` files and update 154
   occurrences (53 outside m13 docs, 72 anchored links, 7 Go comments),
   including policy-scanned `correctness-invariants.md:559,1365`; update
   Makefile/CI comments and qualification registry gate notes/gaps; regenerate
   `docs/qualification-matrix.{json,md}` after registry edits.
3. **B5 (H4 test identifiers):** rename 66 test functions and the five
   audit-derived test files. If selecting behavior names without a common
   prefix, update `Makefile:64,72` and CI/docs selectors in the same PR as the
   function renames (Go test compiles old references only through selectors;
   registry/test docs still cite exact names). Update registry entries and
   regenerate matrix. Handle the `TestRevisionAssessment*` duplicate-run
   constraint and `TestFourthAudit*` doc references (`correctness-invariants.md`,
   `deadlines.md`, `fourth-audit-*`, `qualification-registry.json`) atomically.
4. **B6 (H5 Make/CI/gates/benchmarks):** rename Make targets/vars
   (`test-third-audit` -> `test-historical-execution`,
   `test-fourth-audit` -> `test-promotion-quality-recovery`,
   `qualify-m10` -> `qualify-promotion-quality`,
   `qualify-m11` -> `qualify-consistency`,
   `benchmark-m11` -> `benchmark-qualification`,
   `M11_BENCH_TIMEOUT` -> `QUALIFICATION_BENCH_TIMEOUT` or alias), CI/nightly/
   release job IDs (`m10-qualification` -> `promotion-qualification`,
   `m11-qualification` -> `consistency-qualification`), step names, release
   check labels, budget config filename (`m11.yaml` -> `qualification.yaml`),
   benchmark name/artifacts (`BenchmarkFourthAuditOps` ->
   `BenchmarkOperationsMatrix` or `BenchmarkQualificationOperations`), YAML
   rules, `scripts/benchmarks.sh`/`Makefile` regexes, `budget_test.go`, and all
   docs. Keep `release.yml` `needs:` and `release-qualify` deps in lockstep.
   Optional compatibility aliases (deprecated targets, `M11_BENCH_TIMEOUT`
   fallback, neutral JSONL provenance) should only be added deliberately; no
   in-tree external callers require old names once B5/B6 callers are updated.
5. **B7 (residual process names):** rename `*_p1_test.go`/`*_p2_test.go`,
   `batchb_test.go`, `trigger_ledger_q9y_test.go` and helper identifiers,
   `backfill_b4_b6_b7_test.go`, `m6_sideeffects_cache_test.go`; update
   registry paths (`publication_durability_p1_test.go`, `crash_harness_p1_test.go`,
   `recovery_journal_p2_test.go`), `go.yml:131` `TestP2*` selector, and docs
   references (`correctness-invariants.md:662-663,835,842,939`,
   `recovery-indexes.md:149-150`), then regenerate qualification matrix.
6. **Final sweep:** rerun section 12 greps and
   `scripts/check-lifecycle-docs-policy.sh --static-only`; after registry/matrix
   edits run `scripts/qualification-matrix.sh --check`; after benchmark edits
   run `go test ./scripts/benchmarkbudgets` and `make benchmark-budgets`;
   after selector changes run the renamed make targets and CI-equivalent
   commands (main agent verifies full suite).

## 14. Validation of this report

- Markdown structure: headings, fenced code blocks, and table row column counts
  were checked locally; no broken relative Markdown links were introduced
  (the report links only to sibling reports in `docs/audits/`).
- Repository docs policy: `scripts/check-lifecycle-docs-policy.sh --static-only`
  was run in this worktree with `umask 022`, `GOTOOLCHAIN=go1.26.5`, and
  `SANDMAN_AUTH_*`/`SANDMAN_ADDR` unset. Output:
  `lifecycle-docs-policy: static checks only (--static-only; Go sync guards skipped)`
  and `lifecycle-docs-policy: OK`.
- Worktree scope: only this report is added under `docs/audits/`; no code,
  Makefile, workflow, script, index, or existing doc was modified.
- No `__pycache__` directories were generated.
