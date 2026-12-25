# Release qualification gates

This document defines the bounded, deterministic gates that must pass before
a sandman release is qualified, and how those gates are wired into the
`Makefile`, `.github/workflows/go.yml`, `.github/workflows/nightly.yml`,
`.github/workflows/sdk.yml`, `.github/workflows/release.yml`, and
`scripts/release-check.sh`.

The gates are deliberately fast and non-flaky. They never run the full
benchmark suite (including the 10 GiB transfer scenarios), the docker-backed
conformance suite, or cluster smoke checks. Those remain separate CI/nightly
or opt-in release-review jobs, documented in
[`correctness-invariants.md`](../architecture/correctness-invariants.md) and
[`benchmarks.md`](benchmarks.md). For the per-contract mapping from
`correctness-invariants.md` to verifying tests, files, Make targets, and
qualification gates, see
[`regression-coverage-map.md`](regression-coverage-map.md); this page remains
authoritative for gate commands, failure labels, and CI/release wiring.

## Gate inventory

| Gate | Make target | Underlying bounded command | Failure label / evidence |
|---|---|---|---|
| Lifecycle/state docs policy | `make check-lifecycle-docs-policy` | `scripts/check-lifecycle-docs-policy.sh` (static doc/link checks plus targeted Go sync guards) | `lifecycle-docs-policy: FAIL: ...` naming the missing doc/link/anchor or failing guard |
| Historical-execution cross-feature fixtures | `make test-historical-execution` | `scripts/run-test-group historical-execution` reads the `historical-execution` behavioral group in `scripts/test-inventory/selectors.json` across `. ./internal/watch ./internal/cache` (24 selected tests; declared identities are verified before execution through `scripts/run-selected-tests`) | failing behavior test name names the interaction/invariant |
| Investigation correctness (snapshots, attribution, destination lifecycle, focus, reproducible links) | `make test-investigation-correctness` | `scripts/run-test-group investigation-correctness` reads the `investigation-correctness` behavioral group in `scripts/test-inventory/selectors.json` across `. ./internal/cli` (31 selected tests for pinned subject/base snapshots, historical attribution and predecessor provenance, destination deletion availability and lifecycle, focus validation/rejection, destination-plan-once resolution, and reproducible route/CLI parity; declared identities are verified before execution through `scripts/run-selected-tests`) | failing snapshot/attribution/destination/focus/reproducible-link behavior test name |
| Binary installation and release discovery fixtures | `make test-install-release-discovery` | `scripts/run-test-group install-release-discovery` reads the `install-release-discovery` behavioral group in `scripts/test-inventory/selectors.json` across `. ./internal/cli` (9 selected tests: four core/SDK release-discovery tests in `.` and five real binary install/reuse/failure-safety tests in `./internal/cli`; offline local fixtures only) | failing install or release-discovery behavior test name |
| Promotion, quality, recovery, and producer-disposition fixtures | `make test-promotion-quality-recovery` | `scripts/run-test-group promotion-quality-recovery` reads the `promotion-quality-recovery` behavioral group in `scripts/test-inventory/selectors.json`: promotion/quality/recovery over `. ./internal/quality ./internal/jobs`; producer-disposition lifecycle/backfill/parity over `.`; and disposition/promotion component matrices over `./internal/promotion` (70 selected tests; each declared identity is verified before execution through `scripts/run-selected-tests`) | failing behavior test or assessment-invariant name names the contract |
| Promotion-quality qualification (revision-assessment plus promotion/operator surfaces) | `make qualify-promotion-quality` | aggregate target: `make test-promotion-quality-recovery` plus `make test-revision-assessment-surfaces` (`scripts/run-test-group revision-assessment-surfaces`, the `revision-assessment-surfaces` behavioral group in `scripts/test-inventory/selectors.json`; 24 selected tests covering assessment promotion/destination-policy and inspect/explain/promote-plan CLI/SDK surfaces; [promotion-quality-recovery-fixtures.md](promotion-quality-recovery-fixtures.md#revision-assessment-promotion-and-operator-surfaces)) | failing `TestPromotion...`, `TestRevisionAssessment...`, `TestBackupSemanticConsistency...`, `TestDeadlineCancellationPrecedence...`, or `TestPromotionDestinationPolicyMatrix`/`TestDestinationPromotionPolicyMatrix` name names the contract/surface |
| Consistency qualification (deep-check, backup properties, compatibility, released-binary self-test, qualification benchmark) | `make qualify-consistency` | aggregate target: `make test-deep-check test-backup-properties test-compatibility test-compatibility-binary benchmark-qualification` (`benchmark-qualification` depends on `benchmark-budgets`; `make test-workflow-invariants` runs separately in release qualification and publishing) | failing make target/test name and non-zero exit |
| Deep-check consistency fixtures | `make test-deep-check` | bounded tests in `./internal/consistency` (`TestPerCheckViolations`, `TestDefaultDoesNotHashAndVerifyBlobsDoes`, `TestAllowancesAndInFlight`, `TestScopesAndErrors`, `TestExplicitJobDeletionAndBackupAllowances`, `TestBoundsAndDeterminism`), `TestDeepCheckAPIContractAndReadOnly` in `.`, `TestCheckDeepCLIContract` in `./internal/cli`, and `TestRunDrillDeepValid`/`TestRunDrillDeepViolationAndSkipRecordCheck` in `./internal/backup`, each `-count=1 -timeout 5m` | failing `TestPerCheck...`/`TestDeepCheck...`/`TestCheckDeep...`/`TestRunDrillDeep...` name names the contract |
| Backup property and fault-injection fixtures | `make test-backup-properties` | bounded tests in `.` (`TestBackupConcurrentWritesRestoreProperty`, capture barrier/all-roots/backfill/archive/reverse-reference/restored-daemon properties, and `TestPersistenceFault*`) plus `TestSemanticVerifier*`/`TestCapturePlanOrdersDependentsBeforeTargets` in `./internal/backup`, each `-count=1 -timeout 5m` | failing property/fault test name names the concurrent backup, restore, or boundary invariant |
| Deterministic lifecycle models | `make test-lifecycle` | bounded seeded campaigns in `./internal/lifecycle` (`seeds=1..32`, max-steps `64`, 30s per-campaign ceiling, 5m timeout by default) | failing seed/iteration, trace, and 1-minimal shrunk trace |
| Long-chain workflow invariants, boundary faults, and retained-revision provenance | `make test-workflow-invariants` | `CGO_ENABLED=0 go test -count=1 -timeout 5m -run '^TestWorkflowInvariant(LongChain\|BoundaryFaults\|RetainedRevisionsAndProvenance)$' .` (one deterministic in-process chain: ingest -> train -> validate -> promote -> backfill -> replay -> backup -> restore -> rollback -> GC -> replay again; bounded fault injection at each intermediate boundary with recovery/idempotency checks; and retained-revision readability, complete reverse provenance/quality evidence, rejected-revision non-promotion, replay equivalence, and restore without duplicate operations; [workflow-invariants.md](workflow-invariants.md)) | `workflow invariant stage "<stage>": ...` naming the failing stage and invariant, or the failing retained-revision/provenance assertion |
| Local-first offline quickstart smoke | `make test-local-first-smoke` | `CGO_ENABLED=0 go test -count=1 -timeout 5m -run '^TestQuickstart' ./internal/cli` (local docker CLI shim and isolated `HOME`/state: `init`/`validate` plus bounded `dev --once`, and the Docker-unavailable preflight failure; no real Docker/network/host state; requires `python3`, explicit skip when absent) | failing `TestQuickstart...` assertion or named missing-`python3` skip diagnostic |
| JSON output contracts | `make test-json-contracts` | `CGO_ENABLED=0 go test -count=1 -timeout 5m -run 'JSONContract' . ./client ./internal/cli ./internal/project` | failing contract test name and package |
| Dataset contract and drift fixtures | `make test-contracts` | `CGO_ENABLED=0 go test -count=1 -timeout 5m -run '^TestDatasetContractFixture' . ./internal/contracts` (`testdata/contracts/expected-outcomes.json`, [dataset-contracts.md](../guides/dataset-contracts.md)) | failing `TestDatasetContractFixture...` name names the parse/conformance/compatibility/drift/API case |
| Architecture boundaries | `make test-architecture` | `CGO_ENABLED=0 go test -count=1 -timeout 5m -run '^TestArchitectureBoundary' .` | forbidden import / internal package independence / root helper re-accumulation / mutable package state offender |
| Mixed-version compatibility matrix | `make test-compatibility` | `scripts/run-test-group compatibility` (the `compatibility` behavioral group in `scripts/test-inventory/selectors.json`; old/new CLI/daemon/worker wire contracts, state/backup fixtures, expected outcomes in `testdata/compatibility/expected-outcomes.json`; declared identities verified before execution through `scripts/run-selected-tests`) | failing matrix or compatibility contract test name |
| Compatibility harness library self-test | `make test-compatibility-lib` | `scripts/compat-matrix-lib-test.sh` and `scripts/compat-matrix-lib-components-test.sh` hermetic seam/component tests for the extracted `scripts/lib/compat/*` libraries (common, results, artifacts, environment, scenarios) and `scripts/compat-matrix.sh` orchestration wiring (local `file://` assets, stub processes/servers/Docker; no network/Docker/Go; also run first by `scripts/compat-matrix-test.sh`) | failing library seam/component assertion (JSON/escaping, artifact fixture/checksum/cache/tamper failure matrix, result schema/truncation, stub daemon/worker/HTTP/polling/cleanup, Docker preflight, scenario inventory/wiring) |
| Released-binary compatibility harness self-test | `make test-compatibility-binary` | `scripts/compat-matrix-test.sh` offline deterministic self-test (runs the extracted-library seam/component tests, release-discovery/selection, and verified-combinations self-tests first; then fake release assets and stub binaries exercise download verification, lifecycle, active-job cases, and result JSON; no network/Docker) | failing harness/library/report/staging/workflow-config self-test assertion and explicit case/lifecycle result |
| Verified-combinations report self-test | `make test-compatibility-report` | `scripts/compat-verified-combinations-test.sh` offline deterministic self-test for `scripts/compat-verified-combinations.sh`, `scripts/compat-release-stage.sh`, summary/publication shape, and release/nightly workflow configuration using mock release metadata and `file://` assets (no GitHub network or Docker) | failing report generation/validation, failed/missing fail-closed or active-job mismatch, staging fail-closed, summary/publication shape, or workflow wiring assertion |
| Release note generation and compatibility publication | `make test-release-notes` | `scripts/release-notes-test.sh` offline fixture tests using a temporary git repository and local qualification/verified-combinations JSON fixtures (no network or release side effects): section ordering, classification, SHA/subject/trailer overrides, internal terminology omission/translation, product false-positive preservation, empty-entry omission, compare link retention, and verified-configurations/known-limitations rendering | failing `release-notes-test` classification, override, filtering, fail-closed, or section-rendering assertion |
| Reference document-intelligence workflow | `make test-reference-document-intelligence` | builds a fresh temporary CLI binary and runs `scripts/document-intelligence-reference-test.sh` (pinned fixtures/goldens, ingest/extract/normalize/chunk/embed/search-index/search-api, placement plan, and process-backend stage chain; requires `python3`) | `document-intelligence-reference-test: FAIL: ...` naming the failing stage/check |
| Reference examples | `make test-reference-examples` | builds one fresh temporary CLI binary and runs the local document-intelligence, data-engineering and distributed GPU example wrappers against isolated loopback process-backend daemons (requires `python3`; no Docker/GPU/network) | `test-reference-examples: FAIL: ...` naming the failing example or missing prerequisite |
| Benchmark history tool | `make test-benchmark-history` | `scripts/benchmark-history-test.sh` deterministic fixture tests for baseline recording, provenance, tolerance comparisons, and actionable failures (`docs/contributing/benchmark-history.md`) | failing history-tool self-test assertion |
| Benchmark budget config validation | `make benchmark-budgets` | `scripts/check-benchmark-budgets --validate-config --config scripts/benchmark-budgets/smoke.yaml --config scripts/benchmark-budgets/full.yaml --config scripts/benchmark-budgets/qualification.yaml` | config file and invalid definition / invariant / comparison |
| Release-critical guarantee coverage guard | `make check-test-inventory` | `scripts/check-test-inventory --check`: lists tests with `go test -list` (no execution), compares the selector manifest against `scripts/test-inventory/baseline.json`, and validates every guarantee in `scripts/test-inventory/guarantees.json` has all mandatory tests present in the live tree and selected by its owning selector | `test-inventory: FAIL: release-critical guarantee "<id>": mandatory test ... (removed or renamed)` or `... not selected by selector "<id>" (omitted from selector)`; exit 1 before gate tests execute |
| Smoke benchmark profile | `make benchmark-smoke` | validates configs, runs `scripts/benchmarks.sh --mode smoke` under a 10m wall-clock timeout with a temporary metrics file, then evaluates `scripts/benchmark-budgets/smoke.yaml` | invariant, hard bound, or budget checker result |
| Bounded qualification benchmark profile | `make benchmark-qualification` | validates configs, runs the bounded smoke qualification fixtures (`BenchmarkLargeObjectTransfer`, `BenchmarkSmallFileTransfer`, `BenchmarkPublicationRecoveryIndexed`, `BenchmarkRepositoryStartupIndexed`, `BenchmarkIndexQuery`, `BenchmarkOperationsMatrix`) under a 5m wall-clock timeout, evaluates `scripts/benchmark-budgets/qualification.yaml` (hard invariants/bounds fail; soft timing budgets warn), then runs `scripts/benchmarks.sh --transfer-faults` (bounded `TestTransferQualification*` fault scenarios) | failing benchmark name/metric, budget checker hard violation, or `TestTransferQualification...` name |

 Every bounded subset invocation in the gate table and in the CI correctness,
nightly, and release workflows runs through `scripts/run-selected-tests`
(both `-run` and `-bench` selectors, including the guarded Go commands in
`scripts/check-lifecycle-docs-policy.sh` and `scripts/benchmarks.sh`). The
wrapper lists the selection with `go test -list` first and fails closed with
`run-selected-tests: FAIL: ... selected zero tests` (or `zero benchmarks`)
before executing tests when a selector matches nothing, so a renamed or
mistyped required test group cannot pass as an empty run. The promotion,
consistency, compatibility, and historical Make gates route through
`scripts/run-test-group`, which resolves a named behavioral group from
`scripts/test-inventory/selectors.json`, verifies every declared test and
benchmark identity exists in the live tree (failing closed before execution
when an identity was removed, renamed, or left undeclared), then executes the
generated selection through `scripts/run-selected-tests`. The "Underlying
bounded command" column shows the command whose selection is guarded.

## Selector and guarantee ownership

Membership has one primary source and two derived or narrowed views:

- `scripts/test-inventory/selectors.json` is the primary executable membership
  definition. Each behavioral group declares the exact test and benchmark
  identities its Make gate and `scripts/run-test-group` run; `scripts/run-test-group`
  fails closed when a declared identity is removed, renamed, or left undeclared.
- `scripts/test-inventory/guarantees.json` lists only the small required
  release-critical subset of each owning selector's membership, together with
  the gate that runs it. `make check-test-inventory` fails closed when a
  mandatory identity is missing from the live tree or omitted from its owning
  selector.
- `scripts/test-inventory/baseline.json` is a generated snapshot derived from
  the selectors, not a hand-maintained list: regenerate it with
  `scripts/check-test-inventory --update` and verify it with `--check`.

Acceptance manifest entries name small user-facing scenario subsets, and
inventory/guarantee machinery self-tests exercise controlled fixtures for
missing coverage, empty selections, renamed tests, removed guarantees, and
incorrect membership instead of embedding a production test list.

## Release-critical guarantee matrix

Release-critical promotion, disposition, recovery, investigation, attribution,
installation, and release-discovery guarantees are mapped
to mandatory behavior tests in
[`scripts/test-inventory/guarantees.json`](../../scripts/test-inventory/guarantees.json).
Each guarantee names its owning selector in
[`scripts/test-inventory/selectors.json`](../../scripts/test-inventory/selectors.json)
and the Make gate that runs it. `make check-test-inventory` fails closed if a
mandatory test disappears from the live tree (removed or renamed), is omitted
from its owning selector, or if the guarantee manifest is missing, malformed,
empty, or references an unknown selector. `scripts/testinventory/guarantee_selection_test.go`
(`make test-test-inventory`) additionally proves the guarantee manifest, Make
recipe behavioral groups, `scripts/run-selected-tests` guarding, and committed
inventory baseline agree; `scripts/run-test-group` fails closed before
execution when any declared group identity is omitted or renamed, and
`scripts/run-selected-tests` then fails closed if a gate selector matches zero
tests before executing any test.

| Guarantee | Mandatory tests (package::test) | Owning selector / gate | Enforcement wiring |
|---|---|---|---|
| Failed output is never promotable via deletion | `.::TestProducerDeletionCannotBypassPromotionValidation`; `.::TestPromotionManagedDispositionDeletionDoesNotImproveEligibility`; `.::TestProducerDispositionPromotionInvariantMatrix`; `.::TestProducerDispositionPromotionInvariantAcrossLifecycle`; `.::TestProducerDispositionPromotionInvariantLegacyBackfill` | `promotion-quality` / `make test-promotion-quality-recovery` (inside `make qualify-promotion-quality`) | `check-test-inventory`; `make test-test-inventory`; `make test-test-selection-guard`; CI `correctness`; `make release-qualify`; `scripts/release-check.sh`; CI correctness/nightly/release `promotion-qualification` jobs run the gate |
| Missing producer evidence fails closed | `.::TestProducerDispositionUnknownFailsClosed`; `.::TestProducerDispositionBackfillMissingProducerWritesUnknown`; `.::TestProducerDispositionRejectNewerSchemaAndMigrationFamily`; `.::TestPromotionManagedDispositionAnchorMismatchAndMultipleProducers`; `./internal/promotion::TestEvaluateDispositionGateMatrix`; `./internal/promotion::TestEvaluateProducerEligibilityMatrix` | `promotion-quality` / `make test-promotion-quality-recovery` (inside `make qualify-promotion-quality`) | Same guard and gate wiring as above |
| Manual revisions remain promotable | `.::TestPromotionManualRevisionRemainsPromotable`; `.::TestPromotionManagedDispositionOverrideAndPolicy` | `promotion-quality` / `make test-promotion-quality-recovery` (inside `make qualify-promotion-quality`) | Same guard and gate wiring as above |
| Promotion plan and apply agree | `.::TestPromotionManagedDispositionPlanApplyParity`; `.::TestPromotionManagedDispositionEligibilityMatrix`; `./internal/promotion::TestEvaluateProducerEligibilityDispositionIntegration`; `.::TestPromotionQualityEvidenceParitySharedVerifier` | `promotion-quality` / `make test-promotion-quality-recovery` (inside `make qualify-promotion-quality`) | Same guard and gate wiring as above |
| Recovery preserves disposition authority | `.::TestDispositionLifecycleBackupVerifyRestoreAndMissingDispositionFailClosed`; `.::TestDispositionLifecycleDeleteJobGuardPreservesAndMaterializesAuthority`; `.::TestDispositionLifecycleRetentionAndGCPreserveDispositionAuthority`; `.::TestDispositionLifecycleResetWipesDispositionsAndCorruptAborts`; `.::TestProducerDispositionRestartRecoveryIdempotent`; `.::TestProducerDispositionStartupRecoverySkipsLegacyClosedOutputs`; `.::TestProducerDispositionSurvivesJobDirRemoval` | `promotion-quality` / `make test-promotion-quality-recovery` (inside `make qualify-promotion-quality`) | Same guard and gate wiring as above |
| Backup and restore preserve promotion eligibility | `.::TestDispositionLifecycleBackupVerifyRestoreAndMissingDispositionFailClosed`; `.::TestBackupSemanticConsistencyDanglingJobOutputFixture`; `.::TestPromotionManagedDispositionEligibilityMatrix` | `promotion-quality` / `make test-promotion-quality-recovery` (inside `make qualify-promotion-quality`) | Same guard and gate wiring as above |
| Investigation snapshot stays immutable | `.::TestDatasetJourneyBranchAdvanceKeepsResolvedSnapshot`; `.::TestDatasetJourneyFactsMatchPinnedCommitAfterAdvance`; `.::TestDatasetJourneyMultipleBranchAdvancesDuringRequest`; `.::TestDatasetJourneyMissingBaseAndDeletedBaseRef`; `.::TestDatasetJourneyDeletedSubjectBranchIsExplicitGap`; `.::TestDatasetJourneyDestinationMovementIsExplicitGap`; `.::TestDatasetJourneyRebasedSubjectKeepsSnapshotParent`; `.::TestDatasetJourneyPinsSubjectAndBaseAfterBothBranchesAdvance`; `.::TestJourneyResolvedContextInvariants` | `investigation-correctness` / `make test-investigation-correctness` | `check-test-inventory`; `make test-test-inventory`; CI `correctness`; `make release-qualify`; `scripts/release-check.sh`; release workflow `investigation-qualification` |
| Historical attribution stays immutable and uncertainty explicit | `.::TestIncrementalExplainFutureJobDoesNotMutateEarlierJob`; `.::TestIncrementalHistoricalExplanationImmutability`; `.::TestIncrementalConcurrentAndEqualTimestampNonAttribution`; `.::TestIncrementalReplayBackfillNamespaceIsolation`; `.::TestIncrementalRecordedEvidenceWinsAndProvenance`; `.::TestIncrementalPrunedAndTruncatedHistoryGaps`; `.::TestIncrementalExplainScanTruncationBoundary`; `.::TestIncrementalExplainHistoricalIdentityMismatchAndFailClosed`; `.::TestIncrementalPlannerPredecessorIdentityRoundTrip`; `./internal/cli::TestIncrementalCLIUnknownHistoryAndProvenance` | `investigation-correctness` / `make test-investigation-correctness` | Same guard and gate wiring as above |
| Destination deletion keeps historical availability | `.::TestDatasetJourneyDeletedDestinationPreservesHistoricalFindings`; `.::TestDatasetJourneyDestinationLifecycleMatrix`; `.::TestDatasetJourneyClientContractDeletedDestination`; `.::TestDatasetJourneyDeletedProducerFocusHistoricalRegression`; `.::TestDatasetJourneyResolvesDestinationPlanOncePerRequest` | `investigation-correctness` / `make test-investigation-correctness` | Same guard and gate wiring as above |
| Contradictory focus is rejected | `.::TestDatasetJourneyFocusValidationAndSharedLinks`; `.::TestDatasetJourneyDeletedProducerUnprovableFocusAndRecoveryLink`; `.::TestDatasetJourneyDeletedSourceRevisionWithFocusUnavailable` | `investigation-correctness` / `make test-investigation-correctness` | Same guard and gate wiring as above |
| Reproducible link and CLI stay in parity | `.::TestDatasetJourneyReproducibleLinkDeterministicAndLiveDestinationSeparate`; `.::TestDatasetJourneyReproducibleCommandCarriesSnapshotAndEffectiveAddress`; `.::TestDatasetJourneyNavigationLinksResolveOriginalCommitAfterBranchAdvance` | `investigation-correctness` / `make test-investigation-correctness` | Same guard and gate wiring as above |
| Real binary install, reuse, and failure safety | `./internal/cli::TestReadmeBinaryInstallWorkflowCleanEnv`; `./internal/cli::TestReadmeBinaryInstallWorkflowReusedDirectory`; `./internal/cli::TestInstallationGuideBinaryInstallCleanEnv`; `./internal/cli::TestBinaryInstallChecksumFailureLeavesDestinationUntouched`; `./internal/cli::TestBinaryInstallStaleDirectoryFailedDownloads` | `install-release-discovery` / `make test-install-release-discovery` | Same guard and gate wiring as above |
| Core and SDK release discovery remain separate | `.::TestMakefileVersionDiscoveryMixedTags`; `.::TestWorkflowTagFamilies`; `.::TestCoreReleaseTag`; `.::TestLatestReleaseIgnoresSDKRelease` | `install-release-discovery` / `make test-install-release-discovery` | Same guard and gate wiring as above |

Guarantee IDs, descriptions, owning selectors, gates, and mandatory test
identities live only in `scripts/test-inventory/guarantees.json`; this table
mirrors that manifest for readers. When a mandatory test is intentionally
moved or renamed, update the test, the owning behavioral group and selector in
`scripts/test-inventory/selectors.json`, run `scripts/check-test-inventory
--update` for the baseline, and update the guarantee manifest in the same
change; the guard refuses to update while a guarantee is uncovered.

 ### Qualification and evidence levels in release and operator docs

Release qualification and operator docs distinguish four evidence layers:

1. **Bounded deterministic gates** — the table above plus qualification
   registry/matrix checks run in `make release-qualify`,
   `scripts/release-check.sh`, CI correctness, and release hygiene. They fail
   on missing/stale declarations.
2. **Declared feature levels (L1-L6)** — the machine-readable registry
   [`qualification-registry.json`](../qualification-registry.json) with level
   definitions in [`qualification-levels.md`](qualification-levels.md) and the
   generated implemented-vs-qualified matrix in
   [`qualification-matrix.md`](qualification-matrix.md) / `.json`. Levels are
   cumulative evidence claims, not marketing; `L5` clean-environment operator
   qualification is recorded only for the workflows covered by the checked-in
   three-sample artifact
   (`testdata/qualification/clean-env-2026-12-21-cd3f1a2.json`), and `L6`
   release-gate signoff remains unearned for every feature until a
   feature-level release review/checklist result is recorded.
3. **Operator workflow evidence** — [`operator-experience-metrics.md`](operator-experience-metrics.md),
   the isolated baseline script, and [`clean-environment-qualification.md`](clean-environment-qualification.md)
   (`scripts/qualify-clean-env.sh`, scheduled `operator-qualification.yml`)
   publish measured timings/command counts and explicit manual/unrun limits.
4. **Release and compatibility evidence** — per-release release notes are
   generated in user-facing sections by `scripts/release-notes.sh`, including
   declared feature-level changes from
   `scripts/qualification-release-notes.sh` and the verified compatibility
   configurations from the `sandman-verified-combinations` report; the
   compatibility support window,
   required moving scenarios, and result/reporting contract are in
   [`compatibility-support-policy.md`](compatibility-support-policy.md);
   released-binary compatibility evidence lives in
   [`compatibility-binary-matrix.md`](compatibility-binary-matrix.md),
   deep verification in [`deep-check.md`](../operations/deep-check.md), archived
   historical-execution [acceptance evidence](../audits/archive/third/acceptance.md)
   and [verification evidence](../audits/archive/third/verification-evidence.md), real daemon/CLI
   and multi-machine/mixed-version evidence entries with commands/results/
   limitations in [`qualification-evidence.md`](qualification-evidence.md),
   promotion, quality, and recovery fixtures in active
   [`promotion-quality-recovery-fixtures.md`](promotion-quality-recovery-fixtures.md),
   the archived [verification record](../audits/archive/fourth/verification-evidence.md),
   [acceptance record](../audits/archive/fourth/acceptance.md), [scope and
   deferrals record](../audits/archive/fourth/scope-and-deferrals.md), and dated
   [gate recheck](../audits/archive/fourth/recheck-2026-12-21.md), with the bounded
   promotion-quality fixture/promotion/surface gate `make qualify-promotion-quality`. Current operator
   procedures and approval roles are in
   [`runbook-operations.md`](../operations/runbook-operations.md) and
   [`operations.md`](../operations/operations.md#owners-and-approvals).

Operator runbooks (`runbook-operations.md`, `rollback-runbook.md`,
`rolling-upgrades.md`, `backup.md`) link to these evidence references so an
on-call operator can see what was actually verified, at what level, and which
environments remain manual/unrun.

Release qualification also gates the declared feature qualification levels:
 `check-qualification-registry` validates registry declarations/evidence and
 `check-qualification-matrix` fails if generated JSON/Markdown matrix outputs
 are stale. Both run in `make release-qualify`, `scripts/release-check.sh`,
 CI `correctness`, and the release workflow's `hygiene` job. During release
 publishing,
 `scripts/release-notes.sh` generates the GitHub release body (see
 [Release note generation](#release-note-generation)); its
 `Compatibility/migrations` section contains the declared level changes from
 `scripts/qualification-release-notes.sh`, which compares the registry with
 the previous tag. Missing/invalid declarations or stale generated docs fail
 qualification instead of silently re-labeling features.

 `make release-qualify` runs the deterministic gate set:
lifecycle/state docs policy, historical-execution, investigation correctness
(snapshots, attribution, destination lifecycle, focus, reproducible links),
binary installation and release discovery
fixtures, promotion-quality
qualification (`make qualify-promotion-quality`), consistency qualification
(`make qualify-consistency`: deep-check fixtures, backup property/fault-
injection fixtures, compatibility matrix, released-binary compatibility
harness self-test, and the bounded qualification benchmark profile including
smoke/full/qualification benchmark budget config validation), lifecycle,
long-chain workflow invariants, local-first offline quickstart smoke, JSON
contracts, dataset contract/drift fixtures, architecture boundaries,
reference document-intelligence workflow, benchmark history tool tests,
qualification registry/matrix checks, and the selected-test inventory /
release-critical guarantee coverage guard. Promotion-quality and consistency
qualification enter through their aggregate targets so each component suite
runs once per qualification pass; the workflow invariant harness is a separate
explicit dependency because `make qualify-consistency` does not include it,
and `benchmark-budgets` is reached through `make benchmark-qualification`.
`make qualify-promotion-quality` is the shared bounded promotion-quality gate
(promotion, quality, and recovery fixtures plus revision-assessment and
promotion/destination-policy and operator/SDK assessment surface fixtures)
used by CI correctness, nightly, release publishing, release-qualify, and
release-check. `make qualify-consistency` is the shared bounded consistency
subset (deep-check, backup properties, compatibility matrix, released-binary
compatibility self-test, and qualification benchmark profile) used by release
publishing and `make release-qualify`; CI correctness, nightly, and
`scripts/release-check.sh` run the same underlying targets individually
(release-check with per-gate failure labels), plus the workflow invariant
step. It excludes `benchmark-smoke` because timing-based smoke budgets belong
in the dedicated CI/smoke gate, and excludes full benchmarks and conformance.

Behavior-named Make targets and `QUALIFICATION_BENCH_TIMEOUT` are the current
names; no pre-migration aliases remain. The nightly/release qualification jobs
are not required PR checks; the required PR status check remains
`correctness` in `.github/workflows/go.yml`.

`make test-historical-execution`, `make test-investigation-correctness`,
`make test-install-release-discovery`, and `make test-promotion-quality-recovery`
use named behavioral groups in `scripts/test-inventory/selectors.json` (not
broad prefixes), so adding a required fixture means adding its exact package
and behavior name to the owning group. `make test-revision-assessment-surfaces`
is likewise an explicit behavioral group over the assessment
promotion/destination-policy and inspect/explain/CLI/SDK tests;
`make qualify-promotion-quality` aggregates both existing targets without
duplicating their definitions.

## Release-check command

`make release-check VERSION=x.y.z` calls `scripts/release-check.sh x.y.z`.
Existing pin logic is preserved: the worker image pin in
`deploy/k8s/hook-configmap.yaml` and `deploy/k8s/test/sync.test.js` must match
`sandman:worker-v<version>`, and unless `--no-build` is passed a temporary
binary is built with the release version and checked with `-version`.

After the pin check, `scripts/release-check.sh` runs the qualification gates
with explicit labels:

```sh
make release-check VERSION=0.3.30
# underlying script:
scripts/release-check.sh 0.3.30

# Pin-only / no-toolchain mode: skips the temp binary build/version check.
# When Go is present the deterministic gates still run; with no Go toolchain
# only the static docs/link check and budget-config skip are reported.
scripts/release-check.sh 0.3.30 --no-build
```

Each failing gate is reported as `release-check: gate failed: <label>`, so the
failed qualification area is visible without re-reading the log.
Promotion-quality qualification enters through
`make qualify-promotion-quality`; investigation correctness runs as its own
labeled `make test-investigation-correctness` gate, matching
`make release-qualify` and the release workflow's
`investigation-qualification` job; the consistency component gates
(deep-check, backup properties, compatibility matrix, released-binary
compatibility harness self-test, and the bounded qualification benchmark
profile) plus workflow invariants and benchmark history tool tests run as
individually labeled `make` gates rather than repeating
`qualify-consistency`'s aggregate wrapper. The script never runs the
full/10 GiB benchmark suite or the docker conformance suite.
The bounded smoke profile is opt-in during release-check:

```sh
SANDMAN_RELEASE_QUALIFY_BENCHMARK_SMOKE=1 \
  scripts/release-check.sh 0.3.30
```

Captured full-profile qualification metrics remain opt-in and unchanged:

```sh
SANDMAN_BENCH_QUALIFY_METRICS=/tmp/full-1.jsonl,/tmp/full-2.jsonl \
  scripts/release-check.sh 0.3.30
# Optional: fail on soft warnings too.
SANDMAN_BENCH_QUALIFY_FAIL_SOFT=1 scripts/release-check.sh 0.3.30
```

`--no-build` preserves the existing pin-only contract: it skips only the
binary build and version check, not the release pin or (when available) the
bounded Go gates. Use it on a host without a Go toolchain for a pin/static
docs check only.

## CI wiring

`.github/workflows/go.yml` wires the same targets:

- `build`: formatting, `go vet`, golangci-lint, metacontroller hook test,
  `make check-lifecycle-docs-policy`, build, root unit tests.
- `correctness`: store/root/transactions correctness regressions,
  `make test-historical-execution`, `make test-investigation-correctness`,
  `make qualify-promotion-quality` (which
  runs `make test-promotion-quality-recovery` and
  `make test-revision-assessment-surfaces`), `make test-deep-check`,
  `make test-backup-properties`, `make test-lifecycle`,
  `make test-workflow-invariants`, `make test-json-contracts`,
  `make test-contracts`, `make test-architecture`,
  `make test-compatibility`, `make test-compatibility-binary`,
  `make benchmark-qualification`, `make benchmark-budgets`,
  `make test-benchmark-history`,
  `make check-qualification-registry`, `make check-qualification-matrix`,
  `make benchmark-smoke`, and the bounded process-backend conformance subset.
- `race`: the sharded race matrix described below.
- `test` shards, `arm64`, and `macos`: existing conformance/platform coverage.

All steps use `-count=1` in the bounded target commands, have a job or step
timeout, and use no retries or `continue-on-error`.

`.github/workflows/nightly.yml` runs the bounded promotion-quality gate in a
dedicated `promotion-qualification` job (`make qualify-promotion-quality`),
and the same bounded consistency target set plus the workflow invariant
harness and benchmark history tool self-test in a dedicated
`consistency-qualification` job (`make test-deep-check`,
`make test-backup-properties`, `make test-workflow-invariants`,
`make test-compatibility`, `make test-compatibility-binary`,
`make benchmark-qualification`, `make test-benchmark-history`), with
per-step timeouts, alongside the existing full stress/race/conformance/100k
jobs. It also runs moving compatibility qualification in three dedicated jobs:
`compatibility-prepare` resolves the published `{N, N-1, N-2}` window once,
`compatibility-qualification` runs a fail-fast-false matrix over the five
required moving scenarios plus the fixed historical regression baseline on
`linux-amd64` with Docker active-job cases executed (35-minute job; 10/20/5
minute preflight/run/validate steps; no retries or `continue-on-error`), and
`compatibility-report` generates, strictly validates, summarizes, and uploads
the `sandman-verified-combinations` report with per-scenario results and
retained work directories on success and failure. A nightly compatibility
failure is visible and the same required scenarios must pass for a release
window before publication.

`.github/workflows/release.yml` runs the qualification registry/matrix
checks in its `hygiene` job, `make qualify-promotion-quality` in a dedicated
`promotion-qualification` job, `make test-investigation-correctness` in a
dedicated `investigation-qualification` job, and `make qualify-consistency`
plus separate `make test-workflow-invariants` and
`make test-benchmark-history` steps in a dedicated
`consistency-qualification` job (10-minute step timeouts; the workflow
harness is not duplicated inside `qualify-consistency`). It adds
`compatibility-prepare` (builds the linux-amd64 tag asset, verifies it against
the pinned release fixture, stages the two preceding published assets via
`scripts/compat-release-stage.sh`), the same six-scenario
`compatibility-qualification` matrix on `linux-amd64` with Docker active-job
cases executed, and `compatibility-report` publishing the
`sandman-verified-combinations` report and per-scenario artifacts. The
`release` job depends on `compatibility-qualification` and
`compatibility-report` as well as hygiene, promotion-quality,
investigation-qualification, and consistency-qualification, copies the report
into the release assets as
`verified-combinations.json`, and therefore cannot publish on a missing or
failed scenario, failed asset/fixture verification, unavailable Docker
precondition, or non-zero exit. Moving qualification never runs in the
pull-request workflow.
The `correctness` job ID in `.github/workflows/go.yml` is unchanged and
remains the required PR status check; the renamed jobs are nightly/release
workflow jobs, not branch-protection check names.

 `.github/workflows/sdk.yml` keeps the Sandman Python SDK path bounded and
deterministic: superseded runs are canceled, unit tests/build/install smoke
steps have per-step timeouts plus `timeout` wrappers, `PYTHONHASHSEED=0` and
`TZ=UTC` are pinned, and offline unit CI keeps `SANDMAN_TEST_INTEGRATION=0`
so opt-in real-daemon integration tests do not run implicitly.

`.github/workflows/reference-document-intelligence.yml` runs the document-
intelligence reference workflow (`make test-reference-document-intelligence`)
on every push to `main`, pull request, and manual dispatch. It pins Go from
`go.mod` and Python 3.12, fixes locale/hash seed, has job/step timeouts, uses
no retries or `continue-on-error`, and uploads the workflow log as a failure
artifact. Regression in any pinned fixture/golden digest, deterministic stage
output, quality contract, placement plan, or search-serving check fails the
job. The workflow requires only a standard Linux runner (no Docker, network,
Kubernetes, or GPU); the root Go promotion/rollback/serving fixture remains
covered by the Go workflow's root test step.

## Release note generation

`.github/workflows/release.yml` calls `scripts/release-notes.sh` for the
`Publish release` step. The script emits deterministic Markdown suitable for a
GitHub release body with these stable sections, always present in this order:

| Section | Content |
|---|---|
| `New functionality` | Feature commits classified as new user-visible capability. |
| `Correctness fixes` | Bug, security, and correctness fixes. |
| `Operational changes` | Performance, CI, build, release, deployment, and operational workflow changes. |
| `Compatibility/migrations` | Breaking changes, compatibility/migration changes, and the declared feature-qualification changes from `scripts/qualification-release-notes.sh`. |
| `Known limitations` | Commits or trailers classified as known limitations, plus plain statements of any verified-combinations report failure, missing required scenario, or report error. |
| `Verified configurations` | The compatibility combinations verified for the release, rendered by `scripts/compat-verified-combinations.sh summary` from the verified-combinations report. |
| `Full change history` | The full compare link (`https://github.com/<owner>/<repo>/compare/<previous>...<current>`). |

`.github/workflows/release.yml` triggers only on core `vX.Y.Z` tags; SDK
`sdk-v*` tags are handled by `.github/workflows/sdk.yml` and are ignored by
core release-note and version discovery. When `--previous-ref` is omitted,
`scripts/release-notes.sh` selects the newest reachable core `vX.Y.Z` tag and
skips `sdk-v*` and other non-core tags.

Commits between the previous core release tag and the current tag (excluding merges)
are classified deterministically:

1. **Explicit override.** `--override TARGET=CATEGORY` matches one commit by
   SHA, SHA prefix, or subject; a `Release-Note-Category: <category>` commit
   trailer overrides one commit directly. Valid categories are
   `new-functionality`, `correctness-fixes`, `operational-changes`,
   `compatibility-migrations`, `known-limitations`, and `skip` (omit from the
   user-facing sections while keeping it in the full change history). Unknown
   categories, ambiguous overrides, or overrides that match no commit fail
   closed. `Release-Note-Summary: <text>` overrides the displayed summary.
2. **Compatibility and breaking changes.** Breaking-change markers (`!` in a
   conventional type/scope or a `BREAKING CHANGE:` footer), compatibility or
   migration scopes, and changes touching migration/compatibility paths
   classify as `compatibility-migrations`.
3. **Documentation and tests.** Commits whose changed paths are only
   documentation, testdata, or test files are omitted from the user-facing
   sections.
4. **Conventional types.** `feat` classifies as `new-functionality`; `fix`,
   `security`, and `revert` as `correctness-fixes`; `perf`, `ci`, `build`,
   `chore`, and `deps` as `operational-changes`; `docs`, `test`, `style`, and
   `refactor` are omitted.
5. **Fallback.** Operational paths classify as `operational-changes`; remaining
   subjects use deterministic `fix`/`add`/`remove` keyword rules and otherwise
   fall back to `operational-changes`.

Every user-facing string and embedded Markdown block passes through a
formatting hook in the script before rendering, so wording or terminology
rules stay separate from classification. The hooks deterministically remove
development-history terminology defined in
[`documentation-conventions.md`](../documentation-conventions.md) from commit
summaries, qualification blocks, verified-configurations summaries, and
report-derived limitations while preserving technical content, product audit
semantics, release/API versions, and false-positive product names. Known
legacy development command aliases are translated to their behavior-named
equivalents. A commit whose summary contains only internal development
narration is omitted from the user-facing sections; the rendered body always
keeps the full compare link so raw history remains available. Filtering covers
headings, bullets, table cells, and paragraphs without changing section order,
the report schema, or workflow wiring.
The script fails closed on an invalid current qualification registry, an
unreadable or malformed verified-combinations report, or an invalid override.

Example local generation:

```sh
scripts/release-notes.sh --self-check
make test-release-notes
scripts/release-notes.sh \
  --previous-ref v0.3.65 --current-ref HEAD \
  --repository owner/repo \
  --verified-combinations release-report/compat-verified-combinations.json
```

`make test-release-notes` runs `scripts/release-notes-test.sh` offline against
a temporary git fixture repository, covering deterministic classification and
sectioning, explicit/trailer overrides, internal terminology filtering and
translation (with product false positives preserved), empty-entry omission,
comparison-link retention, fail-closed input validation, and rendering of the
verified-combinations and qualification sections. `make release-qualify` and
`scripts/release-check.sh` include it, and the CI `correctness` job runs the
same target.

The script never changes the verified-combinations report schema, workflow
required checks, or the required `correctness` pull-request status check.

## Lifecycle/state documentation policy

`scripts/check-lifecycle-docs-policy.sh` is the deterministic policy gate for
the lifecycle and state-ownership documentation. It checks only a fixed set
of lifecycle/state documents, so unrelated work cannot break it:

1. Required documents exist and are non-empty:
   `docs/architecture/lifecycle-models.md`, `docs/operations/state-ownership.md`,
   `docs/operations/recovery-indexes.md`, `docs/architecture/correctness-invariants.md`.
2. Required policy anchors remain documented: `make test-lifecycle` and
   `internal/lifecycle` in `docs/architecture/lifecycle-models.md`; the
   `TestStateOwnershipDocInSync` regeneration/sync command and
   `internal/stateinventory` in `docs/operations/state-ownership.md`; and links to
   `lifecycle-models.md` and `historical-execution-regressions.md` from
   `docs/architecture/correctness-invariants.md`.
3. Relative Markdown links in those documents resolve to existing repository
   files, and the internal link/anchor checker
   `scripts/check-markdown-links.sh` validates relative links and GitHub heading
   anchors across `README.md`, `CONTRIBUTING.md`, `SECURITY.md`, `docs/`,
   `deploy/`, and `examples/` (see
   [link-checking.md](link-checking.md); frozen archive prose is checked for
   relative file targets only).
4. Unless `--static-only` is passed, bounded in-process Go guards run:
   - `go test -count=1 -timeout 5m ./internal/stateinventory -run '^TestStateOwnershipDocInSync$'`
     (generated `docs/operations/state-ownership.md` matches `internal/stateinventory`);
   - `go test -count=1 -timeout 5m . -run '^TestStateOwnershipRegistryGuard$'`
     (repository state roots are declared in the registry);
   - `go test -count=1 -timeout 5m ./internal/lifecycle -run '^(TestModelDefinitionsAreConsistentAndCovered|TestDefinitionsAreDeterministicAndStateless|TestBoundariesReferenceExistingCode|TestMachineStatesAlignWithRealConstants)$'`
     (lifecycle models/boundaries align with production code).

The policy is wired into the Go workflow `build` job and
`scripts/release-check.sh`. It does not scan the full test suite, Docker, or
benchmarks. `--static-only` exists for no-toolchain pin checks; CI runs the
full guard set.

To update the state-ownership document after changing
`internal/stateinventory`, regenerate it as documented there:

```sh
UPDATE_STATE_OWNERSHIP_DOC=1 go test ./internal/stateinventory -run '^TestStateOwnershipDocInSync$'
make check-lifecycle-docs-policy
```

## Race coverage and sharding

`make test-race` runs one bounded race shard:

```sh
make test-race RACE_PACKAGES="<space-separated package list>" RACE_TIMEOUT=10m
```

Before compiling, the target runs `go list` over `RACE_PACKAGES` so an
unknown package fails fast with `test-race: unknown package ...` instead of a
misleading compile error. `-race -count=1 -timeout <RACE_TIMEOUT>` is passed
to `go test`; the default `RACE_TIMEOUT` is `10m` and the default package is
`.`.

The Go workflow runs six parallel race shards (each with a 20-minute step
timeout, a 25-minute job timeout, `RACE_TIMEOUT=10m`, and `fail-fast: false`):

| Shard | Packages | Coverage intent |
|---|---|---|
| `extracted-core` | `./internal/backfill ./internal/cache ./internal/transactions ./internal/recovery` | extracted lifecycle/recovery/backfill/cache packages |
| `extracted-state` | `./internal/retention ./internal/project ./internal/watch ./internal/promotion` | retention, project apply, watch, promotion packages |
| `sdk` | `./client` | Go client SDK contracts/streaming/auth |
| `store-cli` | `./internal/store ./internal/cli` | store concurrency and CLI conflict/JSON surface |
| `root` | `.` | root daemon, scheduler, publication, jobs, API tests |
| `cli-smoke` | `./cli/...` | docker-gated CLI smoke (self-skips without Docker) |

The package list is verified against `go list ./...`; all listed packages
exist. The conformance suite remains excluded from race because
it exceeds a practical CI budget under `-race`; nightly and correctness jobs
keep their existing coverage.

Latency expectations:

- The deterministic gate set (`make release-qualify` and release-check) is
  expected to complete in well under a few minutes on a developer/CI host.
  The lifecycle target is documented as roughly 3-4 seconds locally in
  [`lifecycle-models.md`](../architecture/lifecycle-models.md); the smoke benchmark is
  documented as roughly 2-8 seconds in [`benchmarks.md`](benchmarks.md).
  Those figures are documented expectations, not new measurements for this
  change.
- Race shards are bounded by a 10-minute test timeout, a 20-minute step
  timeout, and a 25-minute job timeout. Splitting packages into six shards
  keeps the race workflow latency near the slowest single shard instead of
  the sum of all packages. Exact per-shard wall times are not measured here
  and should be recorded from CI runs before tightening any timeout.

## Changing a gate

- Follow the make target's explicit selector: the historical-execution,
  investigation-correctness, promotion-quality-recovery,
  revision-assessment-surfaces, deep-check, backup-properties, and
  compatibility targets use named behavioral groups in
  `scripts/test-inventory/selectors.json` via `scripts/run-test-group`; the
  workflow-invariants and JSON/architecture targets use explicit bounded
  regexes in `Makefile`. Add a new test's exact package and behavior name to
  the owning group (or regex) rather than scanning the full suite. When the
  test is mandatory for a release-critical guarantee, also add
  its package and behavior identity to `scripts/test-inventory/guarantees.json`
  and the guarantee matrix above; `make check-test-inventory` fails closed if
  a mandatory test is omitted, removed, or renamed. The baseline is generated
  from the selectors with `scripts/check-test-inventory --update`; do not edit
  it by hand. `make qualify-promotion-quality` and `make qualify-consistency`
  remain aggregates of existing targets and are reused by
  `make release-qualify`; do not copy their commands into a new target.
- Any new race shard must list only existing packages (verify with
  `go list`) and keep an explicit `RACE_TIMEOUT`, step timeout, and job
  timeout.
- New lifecycle/state documents must be added to the fixed `required_docs`
  list in `scripts/check-lifecycle-docs-policy.sh` and provide deterministic
  link/sync checks; do not add a tree-wide Markdown scan.
- Full benchmark and conformance suites stay out of `release-check.sh` and
  the `correctness` job. Budget config changes follow
  [`benchmarks.md`](benchmarks.md); lifecycle seed/golden changes follow
  [`lifecycle-models.md`](../architecture/lifecycle-models.md).
