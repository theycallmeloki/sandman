# Closure criteria for partially implemented correctness areas

Status: Stable — active contributor closure policy for managed producer
deletion/promotion protection and the moving release compatibility matrix.

This document records the explicit closure criteria, current tree status,
required verification, failure conditions, and remaining dependencies for two
correctness areas that earlier reviews recorded as partially addressed. It uses
behavior names rather than historical finding labels. Archived records reused
some historical labels for different subjects; the
[historical finding identifier provenance](../audits/archive/README.md#historical-finding-identifier-provenance)
explains those frozen labels and why they are not stable cross-reference keys.

This is a criteria and status record, not evidence that a test or gate was run.
Do not record `passed` here without a linked observed command result from the
candidate revision; observed runs belong in
[qualification evidence](qualification-evidence.md) or a dated engineering
archive record.

This is the only active closure-criteria record. Do not create a new closure,
sign-off, or completed-work inventory document for another area; put lasting
rules in the owning active contract or ADR, route work state to the issue
tracker, and keep dated evidence in the engineering archive under the
[documentation history policy](documentation-history-policy.md).

## Closure rule

An area closes only when all of the following hold on the candidate revision:

1. The owning active contract states the invariant, failure behavior, recovery,
   and limits in behavior-named documentation.
2. The implementation exists and the permanent behavior-named tests cover the
   positive path, fail-closed paths, and the history-mutation/tampering cases
   listed below.
3. The required commands and release gates select those tests (or a recorded
   maintainer decision accepts a named broader gate), and the recorded result
   on the candidate revision passes with no mismatch, skip, or narrowed
   selector.
4. Every remaining dependency in this document is closed or explicitly
   deferred with an owner, reason, and removal condition.
5. No active document still claims the old partial state or contradicts the
   new contract.

## 1. Managed producer deletion and promotion protection

Current status: **implemented in the tree; closure pending verification and
gate-selection reconciliation.** The durable producer-disposition record,
promotion consumption, deletion/retention/GC/backup protection, backfill, and
diagnostics exist with permanent in-process tests and active contracts. This
documentation pass did not run those Go tests and does not claim they passed.

### Authoritative contracts

- [Correctness invariants: producer disposition authority and retention](../architecture/correctness-invariants.md#producer-disposition-authority-and-retention)
  — normative invariant, scope, failure behavior, recovery, and test map.
- [ADR 0021: Durable producer authority and evidence retention](../adr/0021-durable-producer-authority-and-evidence-retention.md)
  — decision record for commit-keyed immutable authority and lifecycle protection.
- [Promotion: durable producer disposition authority](../guides/promotion.md#durable-producer-disposition-authority-managed-outputs)
  — plan/apply eligibility, blocking reasons, override, and inspection behavior.
- [Revision assessment](../guides/revision-assessment.md),
  [state ownership](../operations/state-ownership.md),
  [disposition backfill](../operations/migrations.md#disposition-backfill),
  [backup](../operations/backup.md), [deep check](../operations/deep-check.md),
  and [storage retention](../operations/storage-retention.md) — lifecycle,
  migration, backup/restore, diagnostic, and GC behavior.
- The design record [`producer-disposition-design.md`](../architecture/producer-disposition-design.md)
  remains a design input labeled Design; the active behavior authority is the
  correctness invariants, ADR 0021, and the owning operator/guide documents.

### Closure criteria

- **Durable authority:** every job-managed output commit has a sealed
  schema-version-1 producer disposition under
  `<state>/dispositions/<outputCommit>/<producer>.json`, written once before
  the terminal job record and managed output lifecycle become visible. Readers
  verify schema, deterministic ID, `recordHash`, subject/path binding, and job
  anchors before trusting it; differing bytes for the same key are a conflict
  and are never overwritten.
- **Deletion invariance:** deleting a job, pipeline, or commit; retention/GC;
  daemon restart; backup/restore; and migration/backfill never improve
  promotion eligibility, erase a blocking reason, fabricate a disposition for
  a manual/external revision, or change output commit records, branch heads,
  file contents, or existing disposition bytes.
- **Promotion fail-closed:** under the default `require` policy, failed,
  partial, abandoned, quality-rejected, killed, skipped, and `unknown`
  managed producers, and missing, unreadable, unsupported-schema, conflicting,
  or lifecycle-mismatched dispositions, produce a required `kind: "producer"`
  check with `failed`/`unavailable` validation. Apply re-plans server-side and
  refuses with HTTP 422 without moving the destination head or creating a
  delivery; a stale or crafted plan cannot bypass the invariant. Every
  producer of a multi-producer output must be eligible.
- **Only audited exceptions:** `advisory` or an explicit audited
  `override: {actor, reason}` may make a plan applyable only through the
  existing documented path, preserving failed/unavailable evidence and
  override attribution in the plan and durable promotion record; destination
  policy `allowOverride: false` refuses it.
- **Lifecycle protection:** deletion guards materialize and verify affected
  dispositions before removing state (writing explicit `unknown` when
  evidence cannot be derived); retention never prunes or rewrites the
  dispositions root; blob GC treats dispositions as a reachability source and
  refuses collection when reachability is incomplete; backups include and
  verify dispositions, restore preserves sealed bytes, and restore never
  fabricates a missing disposition; reset wipes dispositions and aborts on
  corrupt JSON; the metadata family is registered at version 1 and newer
  family/record versions are refused fail-closed.
- **Scope boundaries:** zero-output jobs have no disposition; direct
  manual/external revisions remain outside managed-disposition requirements
  and are never fabricated into managed failures; no mutation API/CLI exists
  and diagnostics never repair state.
- **Documentation and tests:** the behavior contract, test map, and operator
  guidance above remain accurate, and every listed test exists and is selected
  by a required gate or a recorded accepted broader gate.

### Required verification

Permanent in-process tests (no Docker, Kubernetes, or network):

- Record and lifecycle:
  `TestSealDecodeAndDeterministicIdentity`,
  `TestDecodeRefusesUnsupportedAndMalformedDocuments`,
  `TestProducerDispositionSuccessPublishesCompleteRecord`,
  `TestProducerDispositionPartialRetainRecordsPartial`,
  `TestProducerDispositionPartialPublishKeepsBlockingReasons`,
  `TestProducerDispositionCompleteFailureRecord`,
  `TestProducerDispositionQualityRejectionRecordsFailed`,
  `TestProducerDispositionAbandonedQuarantinedRecord`,
  `TestProducerDispositionCancelAndKillRecordNegative`,
  `TestProducerDispositionZeroDatumNoRecordWhenNoOutput`,
  `TestProducerDispositionWriteOnceConflictRefused`,
  `TestProducerDispositionSurvivesJobDirRemoval`,
  `TestProducerDispositionRestartRecoveryIdempotent`,
  `TestProducerDispositionStartupRecoverySkipsLegacyClosedOutputs`,
  `TestProducerDispositionRejectNewerSchemaAndMigrationFamily`,
  `TestProducerDispositionUnknownFailsClosed`.
- Backfill:
  `TestProducerDispositionBackfillComplete`,
  `TestProducerDispositionBackfillPartial`,
  `TestProducerDispositionBackfillFailed`,
  `TestProducerDispositionBackfillAbandoned`,
  `TestProducerDispositionBackfillMissingProducerWritesUnknown`,
  `TestProducerDispositionBackfillMissingProducerNegativeEvidence`,
  `TestProducerDispositionBackfillManualCommitNotFabricated`,
  `TestProducerDispositionBackfillIdempotentAcrossRestart`,
  `TestProducerDispositionBackfillPartialBatchAndResume`,
  `TestProducerDispositionBackfillDoesNotRewriteValidRecord`,
  `TestProducerDispositionBackfillPreservesSettlementRecord`,
  `TestProducerDispositionBackfillStartupBoundedAndResponsive`,
  `TestProducerDispositionBackfillHTTPRouteBounded`.
- Promotion:
  `TestPromotionManagedDispositionEligibilityMatrix`,
  `TestPromotionManagedDispositionPlanApplyParity`,
  `TestPromotionManagedDispositionDeletionDoesNotImproveEligibility`,
  `TestPromotionManagedDispositionOverrideAndPolicy`,
  `TestPromotionManagedDispositionAnchorMismatchAndMultipleProducers`,
  `TestPromotionManualRevisionRemainsPromotable`,
  `TestProducerDeletionCannotBypassPromotionValidation`,
  `TestProducerDispositionPromotionInvariantMatrix`,
  `TestProducerDispositionPromotionInvariantAcrossLifecycle`,
  `TestProducerDispositionPromotionInvariantLegacyBackfill`,
  plus the existing `TestPromotionProducerEligibility*` suite.
- Lifecycle protection and diagnostics:
  `TestDispositionLifecycleDeleteJobGuardPreservesAndMaterializesAuthority`,
  `TestDispositionLifecycleRetentionAndGCPreserveDispositionAuthority`,
  `TestDispositionLifecycleUnreadableDispositionDefersBlobGCAndReports`,
  `TestDispositionLifecycleBackupVerifyRestoreAndMissingDispositionFailClosed`,
  `TestDispositionLifecycleResetWipesDispositionsAndCorruptAborts`,
  `TestDispositionLifecyclePathAndSymlinkDenied`,
  `TestSemanticVerifierValidatesDispositions`,
  `TestDispositionReferencesProtectCommitsAndReportReachability`,
  `TestRetentionPruningPreservesDispositionAndRejectsNonScratchDirs`,
  `TestUnreadableDispositionDefersBlobGCAndReports`,
  `TestCheckReportsMissingProducerDisposition`,
  `TestDeepCheckDetectsDispositionLifecycleMismatch`,
  `TestDeepCheckDetectsDispositionViolationsWithoutMutation`,
  `TestDeepCheckManualRevisionNoDispositionIsClean`,
  `TestDiagnosticsDistinguishManualFromManagedMissing`,
  `TestDiagnosticsBoundedAndRedacted`,
  `TestDiagnosticsSuggestBackfillOrRestoreNotDeletion`,
  `TestProducerDispositionInspectionIsReadOnly`,
  `TestProducerDispositionInspectionDeletedJobSurvival`.

Required commands and gates (run on the candidate revision with `-count=1`):

```sh
# Root disposition record, backfill, promotion-invariant, lifecycle, and
# diagnostics/inspection fixtures (bounded selector; extend by behavior name
# when new fixtures are added).
CGO_ENABLED=0 go test -count=1 -timeout 5m \
  -run '^(TestProducerDisposition|TestDispositionLifecycle|TestPromotionManagedDisposition|TestProducerDeletionCannotBypassPromotionValidation|TestPromotionManualRevisionRemainsPromotable|TestDispositionReferencesProtectCommitsAndReportReachability|TestUnreadableDispositionDefersBlobGCAndReports|TestRetentionPruningPreservesDispositionAndRejectsNonScratchDirs|TestDiagnostics|TestHealthDisposition|TestStorageReportsDispositionRoot|TestDeepCheckAndHealthAgree|TestProducerDispositionInspection)' .

# Package-local seal, semantic verifier, deep-check, retention, CLI, and SDK fixtures.
CGO_ENABLED=0 go test -count=1 -timeout 5m \
  ./internal/disposition ./internal/backup ./internal/consistency ./internal/retention ./internal/cli ./client

# Required qualification and policy gates.
make qualify-promotion-quality
make test-deep-check
make test-backup-properties
make check-lifecycle-docs-policy
make release-qualify
```

Also verify the full root/package unit suite used by CI and nightly
(`go test -timeout 15m . ./client/ ./internal/...`), and record one observed
result per required gate with the revision and date in
[qualification evidence](qualification-evidence.md) or a dated archive record.

### Failure and regression conditions

- Deleting or pruning history makes a previously blocked managed revision
  applyable, drops a blocking reason, or lets promotion move a branch head.
- A stale or crafted plan or apply request bypasses current disposition,
  lifecycle, subject, hash, schema, or multi-producer checks.
- Dispositions are rewritten, weakened, deleted, or fabricated by settlement,
  backfill, deletion guards, retention, GC, reset, restore, or diagnostics;
  output commit records, branch heads, or disposition bytes change under a
  deletion/GC/restore mutation.
- A missing, corrupt, newer-schema, conflicting, or lifecycle-mismatched
  disposition passes or is classified as manual/external; GC collects blobs
  with incomplete disposition reachability; reset wipes around corrupt JSON.
- Any listed test is missing, renamed without updating selectors/docs, skipped,
  or its bounded gate fails or selects zero tests.

### Remaining dependencies and non-claims

- **Recorded candidate verification:** run the targeted commands and required
  gates above on the closure revision and link their observed results; earlier
  archived results do not close the current tree.
- **Bounded gate selection:** the disposition-specific root and package tests
  run in the CI `build` job root unit tests and nightly package suite, and
  `TestSemanticVerifierValidatesDispositions` is selected by
  `make test-backup-properties`, but `make qualify-promotion-quality`,
  `make test-deep-check`, `make release-qualify`, and
  `scripts/release-check.sh` do not currently select the disposition-specific
  test names. Closure requires adding a bounded behavior-name selector to the
  appropriate promotion-quality/consistency gate or recording a maintainer
  decision that the root unit-test gate is the accepted coverage.
- **Design-record status:** resolve whether the design record should link to
  the implemented contracts without implying the behavior is unimplemented;
  the active authority remains the correctness invariants and ADR 0021.
- **Limits are part of closure:** dispositions are minimal bounded authority
  (no file contents/logs/secrets), no mutation or auto-repair route exists,
  `complete` is necessary but not sufficient without surviving job/quality/
  manifest/assessment evidence, and manual/external/zero-output cases stay
  outside managed-disposition requirements.

### Historical provenance

Clearly labeled historical evidence, not current authority: the archived
[verification and evidence index](../audits/archive/fourth/verification-evidence.md),
[scope and deferrals](../audits/archive/fourth/scope-and-deferrals.md),
[operator acceptance checklist](../audits/archive/fourth/acceptance.md), and
[producer-disposition planning record](../audits/archive/planning/producer-disposition-implementation-plan-2026-12-21.md).
They preserve the earlier finding labels, milestone references, and
point-in-time observations; use the active contracts above for current
behavior.

## 2. Moving release compatibility matrix

Current status: **policy defined; implementation partial — not closed.** The
contract-fixture matrix, offline released-binary harness self-test, and a
recorded fixed-pair observation exist. The moving support window, required
scenarios, schema-version-2 result contract, and release qualification wiring
are normative policy requirements that the current harness does not implement.
Per the support policy, moving scenarios must not be claimed qualified on the
strength of the fixed-pair observation.

### Authoritative contracts

- [Compatibility support policy](compatibility-support-policy.md) — moving
  support window (`N`, `N-1`, `N-2`), six required scenarios, seven case
  groups, evidence lanes, pass/fail/unsupported semantics, qualification gates,
  result schema version 2, and verified-combinations reporting.
- [Released-binary compatibility matrix](compatibility-binary-matrix.md) and
  [cross-release compatibility matrix](../reference/compatibility.md) —
  current fixed-baseline harness, contract-fixture matrix, commands, and
  explicit limitations.
- [Compatibility and mixed-version interoperation](../architecture/compatibility.md)
  and [correctness invariants](../architecture/correctness-invariants.md#14-compatibility-and-mixed-version-interoperation)
  — normative additive wire/record, negotiation, refusal, backup/rollback, and
  rolling-upgrade guarantees.
- [ADR 0019: Persisted schema compatibility and mixed-version interoperability](../adr/0019-schema-compatibility-and-mixed-version-interoperation.md),
  [migrations](../operations/migrations.md),
  [upgrade recovery](../operations/upgrade-recovery.md),
  [rolling upgrades](../operations/rolling-upgrades.md),
  [worker draining](../operations/worker-draining.md), and
  [capabilities](../reference/capabilities.md) — refusal, rollback, drain,
  and negotiation procedures.
- [Release qualification gates](release-qualification.md) — required gate
  inventory, blocking semantics, and CI/release wiring.
- [Compatibility workflow, harness, and release-job inventory](../audits/compatibility-workflow-inventory.md)
  is a point-in-time analysis of the current gap, not a normative contract.

### Closure criteria

- **Window resolution:** moving mode derives `N`, `N-1`, and `N-2` from
  published release order, requires published assets, checksums, pinned
  fixtures, and harness isolation support, records the resolved tags and
  support window, and fails closed with a named limitation when a required
  release is missing or unsupported. Explicit overrides remain labeled
  manual/historical; the fixed `v0.3.30`/`v0.3.31` pair remains selectable
  only as the pinned regression baseline (`fixed-baseline-v0.3.30-v0.3.31`),
  never retargeted and never reported as current-release qualification.
- **Required scenarios:** all six behavior-named scenarios exist —
  `previous-release-to-current`, `oldest-supported-to-current`,
  `current-daemon-previous-worker`, `previous-daemon-current-worker`,
  `historical-backup-to-current`, and `fixed-historical-regression-pair` — each
  producing its own scenario entry and covering the seven required case groups
  (`previous-cli-current-daemon`, `current-cli-previous-daemon`,
  `previous-worker-current-daemon`, `current-worker-previous-daemon`,
  `mixed-fleet-rolling-upgrade`, `previous-state-backup-current-daemon`,
  `current-state-backup-previous-binary`).
- **Pair-independent expectations:** pair-dependent assumptions (override
  flags, legacy promotion response fields, capabilities endpoint presence,
  version-skew warning text, worker capability advertisement, migration-family
  versions, newer-registry refusal version, isolation flags) are expressed as
  capability/version predicates or declared `unsupported`/`fail` expectations,
  not hardcoded fixed-pair literals.
- **Result and observation schema:** result documents move atomically to
  `sandman-binary-compatibility-results` version 2 with `caseGroup`, `scenario`,
  `supportWindow`, `selection`, and `baseline`; the observation document moves
  to version 2 with `outcomes[].caseGroup`; version 1 documents are rejected as
  moving-qualification evidence; the temporary tracker-identifier `bead` field
  and its policy exception are removed in the same atomic change.
- **Qualification gating and reporting:** required moving scenarios run in
  nightly and release qualification on `linux-amd64` with Docker active-job
  cases executed; any mismatch, missing required scenario, failed asset
  verification, unavailable Docker precondition, or non-zero exit blocks
  release publishing with no retries or `continue-on-error`. Release reporting
  publishes per-scenario result artifacts/retained work directories and the
  `sandman-verified-combinations` report (missing required scenarios listed as
  `missing` with overall `fail`), and release notes render the verified
  combinations in user-facing terms. The pull-request `correctness` job stays
  deterministic, network-free, and bounded, including the offline self-test's
  10-minute PR, 15-minute nightly, and 25-minute release-aggregate margins.
- **Lane integrity:** contract-fixture, offline self-test, released-binary,
  and manual/opt-in claims stay separate; `unsupported` is recorded only for
  declared pair/feature limitations and never substituted for a required
  execution path; no fabricated `pass` and no silent fallback.

### Required verification

Current deterministic commands that must remain green while the moving
implementation lands:

```sh
make test-compatibility           # contract-fixture matrix
make test-compatibility-binary    # offline released-binary harness self-test
make qualify-consistency
make release-qualify
scripts/release-check.sh <version>
scripts/check-lifecycle-docs-policy.sh --static-only
scripts/qualification-matrix.sh --check   # when registry/matrix paths or claims change
```

Required moving-layer verification once implemented (the exact commands/flags
and scenario entry points must be recorded in
[compatibility-binary-matrix.md](compatibility-binary-matrix.md) and
[release-qualification.md](release-qualification.md)):

- Offline self-test coverage of moving selection, window resolution, all six
  scenarios, all seven case groups, schema version 2, schema version 1
  rejection, missing-asset/missing-fixture/unsupported-isolation fail-closed
  paths, tamper/checksum rejection, and the fixed-baseline path, with no
  network or Docker.
- Released-binary moving runs on `linux-amd64` with Docker active-job cases
  executed (`activeJobsAvailable: true`), recording the resolved scenario,
  tags, support window, platform, image, selection mode, steps, and retained
  logs/work directory for success and failure.
- Published verified-combinations output for the release with every required
  scenario present and `status: pass`; a missing/failed scenario blocks
  publishing. The real released-binary lane must not become a PR or branch
  protection requirement; the required PR job name stays `correctness`.
- A fixed historical regression baseline run that still matches its pinned
  expectations and is never silently re-baselined.

### Failure and regression conditions

- Only the fixed pair can be run; moving scenarios, dynamic window resolution,
  schema version 2, or verified-combinations publication remains absent while
  docs claim moving qualification.
- A version-1 result or any tracker-identifier field is accepted as moving
  evidence, or a moving run resolves to a mutable branch, floating `latest`,
  unversioned build, or tag outside `{N, N-1, N-2}`.
- A required scenario is omitted, marked `unsupported` without a declared
  pair/feature limitation, fabricated as `pass`, retried, or allowed to
  continue on error; Docker/asset precondition failure degrades to
  `unsupported` instead of failing closed.
- Hardcoded pair literals cause a supported older peer to be misclassified,
  migration/refusal expectations diverge from the actual resolved family
  version, or the fixed baseline is retargeted/re-baselined without recorded
  maintainer approval.
- The offline self-test becomes network-dependent or breaches its bounded
  runtime limits; PR `correctness` is renamed or made to depend on network,
  Docker, or GitHub release downloads; version-2 migration is incomplete
  across emitter, self-test, observation fixture, docs, registry, and
  policy exception.
- Any current command/gate above fails, selects zero tests, or the
  compatibility docs/links/terminology policy check fails.

### Remaining dependencies

1. Implement moving-mode release discovery/window resolution, fixture
   provenance handling, and parameterized scenario expectations in the harness.
2. Implement all six scenarios and seven case-group names with schema version
   2 result/observation documents; atomically remove the temporary `bead`
   field and policy exception.
3. Extend the offline self-test for moving paths while preserving fixed
   baseline coverage and bounded runtime.
4. Wire required moving scenarios into nightly and release qualification with
   fail-closed blocking, and publish the verified-combinations report and
   user-facing release-notes section without changing the PR `correctness`
   gate.
5. Update the qualification registry/matrix, release qualification docs,
   compatibility docs, and navigation together; regenerate the generated
   matrix if registry paths/claims change.
6. Record an observed moving released-binary result for an actual current
   release window; the only checked-in observation is the fixed
   `v0.3.30`/`v0.3.31` pair
   ([`binary-matrix-observed-v0.3.30-v0.3.31.json`](../../testdata/compatibility/binary-matrix-observed-v0.3.30-v0.3.31.json)),
   which is historical regression evidence, not moving qualification.

### Historical provenance

Clearly labeled historical evidence, not current authority: the archived
[verification and evidence index](../audits/archive/fourth/verification-evidence.md)
and [scope and deferrals](../audits/archive/fourth/scope-and-deferrals.md)
record earlier compatibility evidence, and
[qualification evidence](qualification-evidence.md) entries E9, E11, E12, E16,
and E17 preserve the dated contract-matrix, fixed-pair observation, offline
self-test, rollout/rollback, and migration qualification observations.

## Related documents

- [Docs home](../README.md)
- [Correctness invariants](../architecture/correctness-invariants.md)
- [Release qualification gates](release-qualification.md)
- [Compatibility support policy](compatibility-support-policy.md)
- [Released-binary compatibility matrix](compatibility-binary-matrix.md)
- [Link and anchor checking](link-checking.md)
- [Documentation history and archive policy](documentation-history-policy.md)
- [Engineering archive index](../audits/archive/README.md)
