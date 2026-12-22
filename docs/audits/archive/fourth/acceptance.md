# Promotion, quality, and recovery operator acceptance checklist and runbook index

> [!NOTE]
> Archived engineering record (frozen history). This point-in-time operator
> acceptance record was originally `docs/promotion-quality-recovery-acceptance.md`;
> it is not current product or operator documentation. Current operator
> procedures live in [runbook-operations.md](../../../operations/runbook-operations.md),
> [operations.md](../../../operations/operations.md), and the other active runbooks. See
> the [archive index](../README.md).

This document is the operator acceptance checklist and runbook index for
promotion, quality, backup, and recovery correctness findings `C1`-`C12`. It
extends the
[historical-execution operator acceptance checklist](../third/acceptance.md)
with these workflows: promotion producer eligibility and durable quality
evidence (`C1`/`C2`), consistent backups and semantic verification (`C3`),
zero-datum quality (`C4`), outcome dimensions and partial-failure publication
(`C5`), resumable upload completion recovery (`C6`), deadline/cancellation
precedence (`C7`), managed output commit disposition (`C8`), and the deep
semantic consistency check (`C10`). Revision-assessment persistence,
classification, promotion eligibility/destination-policy consumption, and
operator/SDK assessment summaries (`C9`) are deterministic-tested via
`make qualify-m10`; `C9` deep-check validation and the remaining design-only
contracts (`C11`/`C12`) are recorded as deferred, never as a runtime pass.

Normative runtime contracts are in
[`correctness-invariants.md`](../../../architecture/correctness-invariants.md#11-promotion-quality-backup-and-recovery-guarantees-c1-c12).
Permanent `C1`-`C8`, revision-assessment, and qualification surface fixtures
are mapped in [`promotion-quality-recovery-fixtures.md`](../../../contributing/promotion-quality-recovery-fixtures.md); the complete
evidence index, verified commands/results, benchmark and compatibility
coverage, and explicit deferred limitations are in
[`promotion-quality-recovery-verification.md`](verification-evidence.md); the bounded
post-implementation gate recheck and its unrun limits are in
[`promotion-quality-recovery-gate-recheck.md`](recheck-2026-12-21.md). Scope,
provenance, and explicit deferrals are recorded in
[`promotion-quality-recovery-scope-and-deferrals.md`](scope-and-deferrals.md).

## How to use this checklist

- Execute against the target release/state (or an isolated copy) with the
  release binary and record observed results. Do not mark an item PASS
  without attaching command output or a link to recorded evidence.
- Automated evidence is linked per item; this checklist is the operator
  acceptance procedure, not a substitute for CI or a live run. Commands are
  checked against current CLI/API documentation and source and are not claimed
  as executed against a live daemon during this documentation pass.
- Never paste secrets, credential values, or secret-bearing URLs into output
  records. Use the operator secret store and redacted JSON surfaces. Deep
  check never reads or compares secret values.
- Read-only checks come first. Never delete authoritative records, managed
  commits, recovery/transaction/delivery/trigger journals, `metadata/`, open
  commits, or quality evidence to silence a finding; deep check and semantic
  verification are diagnostic only.
- A failed, truncated, or incomplete check is never recorded as PASS. A
  design-only contract is never recorded as a runtime PASS.

Record for the acceptance run:

| Field | Value |
| --- | --- |
| Release / version / commit | |
| Environment / daemon address (no credentials) | |
| State backup archive + verified checksum | |
| Operator / date | |
| Evidence location (logs, JSON outputs, ticket) | |

## Owners and approvals

Owners use the role names from [runbook-alerts.md](../../../operations/runbook-alerts.md) and the
release/security docs; personal names and approval dates are recorded in the
release change ticket, not in this repository.

| Area | Responsible owner role | Approval / review required | Evidence to attach |
| --- | --- | --- | --- |
| Overall promotion, quality, and recovery acceptance | Release owner | Final sign-off after all items are PASS or explicitly DEFERRED | Completed checklist, [verification index](verification-evidence.md), release-qualification result |
| Promotion eligibility, audited override, quality evidence (C1/C2) | Data owner + pipeline owner | Approve validation policy and any exceptional `override` actor/reason; confirm protected evidence is not tampered | Promotion plan/apply/inspect JSON, audit manifest, `explain job --json` quality evidence |
| Backup consistency, semantic verification, deep restore drill (C3/C10) | `data-on-call` + `storage-on-call` | Verify archive/schedule configuration, off-host copy, and deep drill result | `backup verify`, `backup restore-drill --deep --json`, `backup-schedule status --json` |
| Quality outcomes, zero-datum, partial publication, managed commits (C4/C5/C8) | Data owner + pipeline owner | Approve quality/quarantine/partial-output policy and retention handling of retained evidence | `validate`, `job inspect`/`explain job`, commit lifecycle, `doctor --json` |
| Resumable upload completion recovery (C6) | `platform-on-call` + storage owner | Confirm sessions are inspected/retried, not recreated; no duplicate commit ops | Upload status/complete JSON, `commit inspect` op list, content readback |
| Deadline and cancellation precedence (C7) | `platform-on-call` + pipeline owner | Approve `jobTimeout`/custom-check timeouts and release of resources | `job inspect --json` timeout evidence, `explain job --json`, health/doctor |
| Deep semantic consistency check (C10) | `platform-on-call` + storage owner | Review findings/remediation codes and preserve authoritative state | `check --deep --json`, scoped repo/job outputs, `restore-drill --deep` |
| Deferred contracts (C9 deep-check validation, C11/C12) | Release owner + architecture owner | Confirm C9 persistence/promotion/operator surfaces are verified by `make qualify-m10`, and confirm only deferred deep-check/C11/C12 items are recorded DEFERRED/design-only with no unwarranted runtime/operator PASS | [revision-assessment.md](../../../guides/revision-assessment.md), ADR 0008-0013, schema review |
| Security and secret-handling boundaries | Security reviewer/owner | Confirm deep check, backups, and upload/handoff surfaces never emit secrets | Review against [sandman-threat-model.md](../../../concepts/sandman-threat-model.md) |

Approval record in the release ticket should state, for each role: role,
reviewer, date, decision (`approved` / `approved with limitations` /
`rejected`), and evidence link.

## 0. Baseline preflight

Run these read-only checks first and attach JSON output:

```sh
sandman check --json
sandman doctor --json
sandman check --deep --json
sandman capabilities --json
sandman storage --json
sandman backup verify <latest-verified-archive.tar.gz>
sandman backup restore-drill <latest-verified-archive.tar.gz> --deep --json
```

Expected results:

- `check`/`doctor` return a readable report; unreadable/unreachable state is
  `unknown`/error, not fake healthy zeros. Quality-failing pipelines raise
  the `quality_failures` warning issue/`pipelines.qualityFailing` summary.
- `check --deep --json` returns a schemaVersion-1 report with explicit
  `complete`/`truncated`, deterministic findings/checks, and `status: passed`
  (or a failed report with remediation codes and nonzero exit). A truncated or
  incomplete scan is never treated as clean.
- A recent backup verifies and drills; `restore-drill --deep` validates
  authoritative references in an isolated extracted target without touching
  live state. Keep a verified pre-upgrade backup and the previous binary
  ([upgrade-recovery.md](../../../operations/upgrade-recovery.md)).

## 1. Promotion producer eligibility, audited override, and durable quality evidence (C1/C2)

Runbook/design links: [promotion.md](../../../guides/promotion.md),
[quality-gates.md](../../../reference/quality-gates.md),
[rollback-runbook.md](../../../operations/rollback-runbook.md),
[revision-assessment.md](../../../guides/revision-assessment.md),
[ADR 0009](../../../adr/0009-revision-assessment.md).

```sh
sandman promote plan <repo>@<source-ref> --to <repo>@<dest-branch> --json
sandman promote apply <repo>@<source-ref> --to <repo>@<dest-branch> \
  --expect-head <expected-head> --expect-plan <plan-hash> \
  --idempotency-key <key> --json
sandman promote inspect <promotion-id> --json
sandman explain job <producer-job-id> --json
```

For an exceptional recovery only, review and record the actor/reason, then
supply the same explicit override to plan and apply:

```sh
sandman promote plan <repo>@<source-ref> --to <repo>@<dest-branch> \
  --override-actor <actor-role> --override-reason "<ticket/reason>" --json
sandman promote apply <repo>@<source-ref> --to <repo>@<dest-branch> \
  --expect-head <expected-head> --expect-plan <plan-hash> \
  --override-actor <actor-role> --override-reason "<ticket/reason>" \
  --idempotency-key <key> --json
```

Expected results / acceptance evidence:

- Under default `validation-policy require`, a source produced by a failed,
  partial, killed, skipped, running, queued, or quality-rejected producer, or
  with missing/unreadable manifest or quality evidence, is refused as not
  applyable with structured `kind: "producer"` checks (`id:
  "producer:<jobId>"`), blocking reasons (`producer_failed`,
  `partial_output`, `producer_killed`, `producer_skipped`,
  `producer_running`, `producer_queued`, `quality_rejected`,
  `manifest_missing`, `quality_evidence_unavailable`,
  `quality_evidence_wrong_revision`, `quality_evidence_mismatched_hash`), and
  no branch mutation or audit record is created.
- A declared quality contract is bound to execution/revision identity and
  present in the job record, embedded report, and protected mirror under
  `jobs/.quality-evidence/`; plan/apply classify `absent_policy`, `passed`,
  `failed`, `unavailable`, `wrong_revision`, or `mismatched_hash`. Missing or
  tampered required evidence blocks under `require` and is never treated as
  passed.
- `advisory` applies with `validation.overridden: true` and records failed or
  unavailable evidence in the audit manifest. An explicit `override` with
  valid bounded `actor`/`reason` permits recovery from validation/eligibility
  blocking, is pinned in the request/recomputed plan hash, and is persisted in
  `<state>/promotions/<promotionId>.json` before the branch CAS; invalid or
  partial override input is refused `invalid_override` (400) before
  reservation/mutation. `source_empty` still requires `allowEmpty`, not the
  override.
- Protected quality evidence survives job-history retention, blob GC, and
  deletion of the job scratch/record; promotion planning still blocks when
  required evidence is unavailable.

Automated evidence: `TestFourthAuditC1PromotionFailedProducerFixtureBlockedByDefault`,
`TestFourthAuditC1PromotionProducerEligibilityStateMatrix`,
`TestFourthAuditC1PromotionAuditedOverride`,
`TestFourthAuditC2PromotionQualityContractPersistedAndPlanEvidence`,
`TestFourthAuditC2PromotionEvidenceFailureTaxonomyAndApply`,
`TestFourthAuditC2PromotionRetainedQualityEvidenceSurvivesRetentionAndGC`,
`TestFourthAuditC2PromotionRetainedQualityEvidenceBlocksWhenJobRecordMissing`.

Runbook update: never hand-edit promotion/promotion evidence to bypass a
blocker; inspect the structured producer/quality checks and remediate the
producing job or evidence. Use `--validation-policy advisory` only as an
explicitly recorded policy decision and the audited `--override-actor`/
`--override-reason` only for documented exceptional recovery. Never use GC or
job-record deletion to make missing quality evidence unblock a promotion.

## 2. Backup consistency, semantic verification, and deep restore drill (C3/C10)

Runbook/design links: [backup.md](../../../operations/backup.md),
[runbook-operations.md](../../../operations/runbook-operations.md),
[state-ownership.md](../../../operations/state-ownership.md),
[deep-check.md](../../../operations/deep-check.md),
[upgrade-recovery.md](../../../operations/upgrade-recovery.md),
[compatibility.md](../../../reference/compatibility.md).

```sh
sandman backup /var/backups/sandman-acceptance.tar.gz
sandman backup verify /var/backups/sandman-acceptance.tar.gz
sandman backup restore-drill /var/backups/sandman-acceptance.tar.gz --deep --json
sandman backup-schedule status --json
sandman backup-schedule run-now --json
```

Expected results / acceptance evidence:

- The archive manifest records the declared state inventory, exclusions,
  SHA-256 per regular file, and `snapshot.model: ordered-capture-v1`
  (metadata roots first, store-locked repos/tags last). Secrets and declared
  excluded/rebuildable roots are absent; authoritative metadata references and
  their commits/blobs are captured consistently.
- `backup verify` and `backup restore-drill` run manifest/state-inventory/
  SHA-256 checks and the semantic reference verifier. A dangling finished-job
  output/ref, missing commit/blob, inconsistent pipeline/delivery/backfill/
  promotion/quarantine reference is reported as a structured
  `SemanticIssue{code, path, reference, message}` and refused; no file
  contents or host paths are emitted.
- Scheduled backup requires verification of the landed temp archive before
  atomic publish; `backup-schedule status --json`/`run-now --json` report
  explicit success/verification or failure codes, never an unverified
  published archive.
- `restore-drill --deep --json` adds `deepRequested: true` and
  `deepCheck` (schemaVersion 1). Require `status: "success"`,
  `deepCheck.status: "passed"`, `deepCheck.complete: true`,
  `deepCheck.truncated: false`, empty invalid-record list, and
  `stateInventoryOk: true`. Deep violations/incomplete scans fail with
  `errorCode: "consistency_failed"`, exit nonzero, and emit the structured
  error envelope. An explicit `--target` is preserved only on success;
  default extraction is cleaned up unless `--keep`.
- Manual restore remains offline into a stopped daemon's state dir, followed
  by `sandman check --json`, `doctor --json`, and `check --deep --json`;
  excluded secrets/peers are recreated separately from the operator store.

Automated evidence: `TestFourthAuditC3BackupDanglingJobOutputFixture`,
`TestFourthAuditC3BackupConcurrentJobFinishIsConsistent`,
`TestFourthAuditC3BackupCaptureReferenceSkewFaultsAreRefused`,
`TestFourthAuditC3BackupScheduleVerifiesSemanticInconsistency`,
`TestRunDrillDeepValid`, `TestRunDrillDeepViolationAndSkipRecordCheck`.

Runbook update: keep verified backups off-host and run `restore-drill --deep`
before relying on an archive or upgrading across a migration boundary. If
semantic verification or deep drill fails, preserve the archive and live
state, follow the finding/remediation code, restore from a verified backup
offline if needed, and rerun the same check; never edit refs/manifests or
delete evidence to clear it.

## 3. Quality outcomes: zero-datum, dimensions, partial publication, and managed commits (C4/C5/C8)

Runbook/design links: [quality-gates.md](../../../reference/quality-gates.md),
[promotion.md](../../../guides/promotion.md),
[recovery-indexes.md](../../../operations/recovery-indexes.md),
[runbook-operations.md](../../../operations/runbook-operations.md).

```sh
sandman validate sandman.yaml --json
sandman pipeline run <pipeline> --wait
sandman job inspect <job-id> --json
sandman explain job <job-id> --json
sandman status sandman.yaml --json
sandman doctor --json
sandman commit inspect <output-or-managed-commit-id>
sandman retention plan --json
sandman gc --dry-run --json
```

Expected results / acceptance evidence:

- Zero-datum jobs open no output commit and record
  `<state>/jobs/<jobID>/zero_datum.json` with category
  `legitimate_empty`, `unresolved_pairing`, `configured_empty`, or
  `violating`. A declared quality block is evaluated before success: a
  rejecting/failing-closed contract fails the job with the quality reason and
  no output publication/branch move; an accepting contract settles success
  with passed evidence and no output commit.
- Terminal job JSON/manifest exposes `outcome.schemaVersion: 1` with
  independent `execution`, `dataQuality`, and `publication` dimensions plus
  optional `partialOutputPolicy`, `publicationReason`,
  `outputCommitLifecycle`, and `quarantine`; legacy records derive the same
  dimensions on read without mutation. `explain job`/`job inspect` show the
  quality summary, failed checks, quarantine evidence, and report availability;
  missing/corrupt report is never shown or treated as passed.
- Partial failures merge successful datum output and evaluate the declared
  quality contract against the real failed-datum ratio before publication.
  Default quality-gated partial policy is `retain` (partial output in a
  managed finished commit outside the branch); explicit `publish` advances
  the production branch only after the gate passes; `quarantine` copies to
  quarantine and suppresses production. A failed gate suppresses production
  regardless of policy; fail-closed evaluation/report-persistence errors
  abandon the managed commit.
- A terminal non-publication path leaves no open managed commit: inspection
  shows `lifecycle: abandoned` with `managedJobId` and no branch head advance;
  `retained` has staged partial output uploaded into a finished managed commit
  with no head move; `discarded` is a non-destructive acknowledgement with
  record/blobs intact. Startup recovery converges terminal
  suppressed/quarantined/retained jobs with still-open managed commits without
  touching published/user commits.
- Abandoned/retained/discarded managed commits are excluded from orphan
  failures and remain protected under `retention plan`/`gc --dry-run`; review
  plan output and never run destructive GC/retention to remove evidence.

Automated evidence: `TestFourthAuditC4ZeroDatumQualityFixtures`,
`TestFourthAuditC5JobOutcomeIndependentDimensions`, `TestFourthAuditC5LegacyJobOutcomeDerivedOnRead`,
`TestFourthAuditC5JobOutcomeManifestAndWireContract`,
`TestFourthAuditC5PartialFailureQualityEvaluationBeforePublication`,
`TestFourthAuditC8RejectedQualityJobAbandonsManagedOutputCommit`,
`TestFourthAuditC8StartupRecoveryAbandonsTerminalRejectedOpenCommit`,
`TestFourthAuditC8ManagedCommitRetainedPartialRecoveryUploadsStagedOutput`,
`TestFourthAuditC8ManagedCommitDiscardCleanupIsNonDestructive`,
`TestFourthAuditC8ManagedCommitDiagnosticsAcrossHealthGCAndPromotion`.

Runbook update: inspect `outcome`, `quality`, `zero_datum.json`, and commit
lifecycle instead of inferring success from job state alone. Do not expect a
rejected/quarantined/retained output on the production head; do not delete
protected quality evidence or abandoned/retained commits to clear health or
promotion checks. Restore missing report evidence from backup or reproduce/
replay through supported commands if justified.

## 4. Resumable upload completion recovery (C6)

Runbook/design links: [streaming-transfer.md](../../../contributing/streaming-transfer.md),
[state-ownership.md](../../../operations/state-ownership.md).

```sh
sandman put --resumable --chunk-size 1048576 --sha256 <sha256> \
  <file> <repo>@<branch>:<path>
# Session inspection/retry after a lost response or persistence 500 (same id):
curl -fsS "$SANDMAN_ADDR/api/v1/uploads/<session-id>"
curl -fsS -X POST "$SANDMAN_ADDR/api/v1/uploads/<session-id>/complete"
sandman commit inspect <commit-id>
sandman cat <repo>@<branch>:<path>
```

Expected results / acceptance evidence:

- A session reports `completionOpId`, `completionState`, `received`, `size`,
  `sha256`, and idempotent id/params behavior (`201` new, `200` same retry,
  `409` conflicting params); chunks honor `Upload-Offset` and failed/truncated
  chunks roll back to the prior offset.
- Completion persists a prepared intent before CAS/commit; the commit
  operation records the same `operationId`, and the session acknowledgement is
  reconciled from that commit authority. `never-applied`, `prepared`,
  `applied`, and `unacknowledged` states each reconcile on status/complete
  without creating a second commit op or changing committed bytes.
- After a persistence `500` or lost complete response, inspect the same
  session and retry `POST .../complete` with the same session id; do not
  create a new session or re-upload chunks unless the session reports a
  missing part and the commit operation is absent. Verification mismatch
  fails `400`, removes staged files, and does not commit.
- `sandman commit inspect` shows exactly one upload operation with the
  session's `operationId`; content readback matches the expected size and
  SHA-256. Temporary session metadata/parts under `.tmp-uploads/` are not
  backup state.

Automated evidence: `TestFourthAuditC6ResumableUploadCompletionPersistenceFailureFixture`,
`TestFourthAuditC6UploadCompletionReconciliationOutcomes`,
`TestFourthAuditC6UploadCompletionCrashWindowsAndCommitFinish`
(`upload_completion_test.go`).

Runbook update: never delete an upload session or append/rewrite a commit to
recover a 500; inspect `completionState`/`completionOpId`, retry the same
completion, and verify one operation/unchanged bytes through commit inspection
and readback.

## 5. Deadline and cancellation precedence (C7)

Runbook/design links: [deadlines.md](../../../reference/deadlines.md),
[runbook-operations.md](../../../operations/runbook-operations.md),
[quality-gates.md](../../../reference/quality-gates.md).

```sh
sandman validate sandman.yaml --json
sandman pipeline run <pipeline> --wait
sandman job inspect <job-id> --json
sandman explain job <job-id> --json
sandman doctor --json
```

Expected results / acceptance evidence:

- Configured `transform.jobTimeout` and custom quality-check `timeout` values
  validate; a custom check timeout is bounded by the remaining job deadline and
  its evidence records `limit.timeout`, `limit.effectiveTimeout`, and
  `limit.boundedByDeadline: true` when bounded.
- A job whose deadline expires or is cancelled during a slow quality check
  settles `state: "killed"` with `timedOut: true`, structured `timeout`
  evidence (`schemaVersion`, `configured`, `deadlineAt`, `expiredAt`,
  `reason`, `cancelledBy`) on the job and immutable manifest, and a
  `job_timeout:` reason, never a quality-gate failure. No partial output and
  no quarantine commit is written after expiry; interrupted evaluation
  evidence may still record the check timeout.
- Cancellation propagates through the shared context to transform, output
  preparation, quality/custom checks, quarantine, egress, and settlement.
  Placement leases/devices, quota reservations, pipeline gate, and running
  handles are released; timeout evidence survives daemon restart.
- Outcome dimensions after timeout are `execution: "cancelled"` and, when
  quality evaluation was interrupted, `dataQuality: "unavailable"`; a killed
  empty terminal revision is `published` (or `suppressed` when no commit
  existed) and triggers no downstream wave.

Automated evidence:
`TestFourthAuditC7DeadlineDuringSlowFailingQualityCheckSettlesTimeout`,
`TestFourthAuditC7CancelDuringSlowQualityCheckPropagatesSettlement`,
`TestFourthAuditC7CustomCheckTimeoutBoundedByJobDeadline`,
`TestFourthAuditC7CustomCheckCancellationPropagates`,
`TestFourthAuditC7SettlementDeadlinePrecedenceOverEgressFailure`,
`TestFourthAuditC7SettlementDeadlineBeforePublicationPublishesEmptyKilledRevision`.

Runbook update: treat `killed`/`timedOut` as deadline precedence, not a
quality failure or partial success; inspect job/manifest timeout evidence and
released resources, never strip timeout fields or force a late publication.
For long quality checks, set check timeouts within the job budget and review
the recorded effective timeout.

## 6. Deep semantic consistency check and remediation (C10)

Runbook/design links: [deep-check.md](../../../operations/deep-check.md),
[ADR 0007](../../../adr/0007-deep-consistency-check.md),
[runbook-operations.md](../../../operations/runbook-operations.md),
[backup.md](../../../operations/backup.md).

```sh
sandman check --deep --json
sandman check --deep --repo <repo> --json
sandman check --deep --job <job-id> --json
sandman check --deep --verify-blobs --json
sandman backup restore-drill <archive> --deep --json
```

Expected results / acceptance evidence:

- Deep check is strictly read-only: it never deletes, repairs, replays, GCs,
  retries, reconciles, rebuilds indexes/checkpoints, or runs retention. Report
  has `schemaVersion: 1`, `status`, `complete`, `truncated`, `findings`
  sorted deterministically by severity/code/subject/related/message, sorted
  checks, effective limits, and bounded remediation codes. Unknown targets
  return `not_found`; `--repo`/`--job` are mutually exclusive and usage errors
  exit `2`; passed exits `0`, failed/incomplete/runtime failure exits `1`.
- Legitimate retention/deletion/compaction allowances appear as `allowed` (or
  expected in-flight `warning`) findings, never violations. Metadata-only by
  default; `--verify-blobs` is explicit/bounded and checks referenced SHA-256
  content digests. Hitting any scan/finding/time bound sets
  `truncated: true`, `complete: false`, `status: "failed"` with a
  `scan_budget_exceeded`/`findings_truncated` violation; never record it as
  clean.
- `restore-drill --deep` runs the same engine against the isolated extracted
  archive target and fails with `consistency_failed` on violations/incomplete
  scans; `--skip-record-check` skips only critical JSON precheck and never
  deep checks. Secret values are never read, compared, or emitted.
- Remediation follows the finding code: preserve authoritative state, verify a
  backup, restore missing authoritative records/blobs offline from backup or
  documented recovery/reproduce/replay, let startup/live reconciliation run,
  inspect promotion evidence without auto-replan/rollback, and rerun the same
  command/scope to confirm `status: "passed"`, `complete: true`,
  `truncated: false`. Derived index/checkpoint rebuild and `none_allowed`
  findings require no manual edit.

Automated evidence: `TestPerCheckViolations`,
`TestDefaultDoesNotHashAndVerifyBlobsDoes`, `TestAllowancesAndInFlight`,
`TestScopesAndErrors`, `TestExplicitJobDeletionAndBackupAllowances`,
`TestBoundsAndDeterminism`, `TestDeepCheckAPIContractAndReadOnly`,
`TestCheckDeepCLIContract`, `TestRunDrillDeepValid`,
`TestRunDrillDeepViolationAndSkipRecordCheck`.

Runbook update: add deep check to post-restore and post-remediation
verification, use scoped `--repo`/`--job` for very large state, and treat
`complete: false` or `truncated: true` as a failed/blocked result. Never
delete records or run GC/retention to silence a finding; deep check is
diagnostic only. Its v1 scope excludes triggers, notifications, quotas,
backfills, transactions, and worker caches, and does not re-execute
transforms/quality checks, probe images, recompute promotions, or require a
historical promotion head to equal the current head.

## 7. Upgrade, compatibility, and additive quality/recovery record fields

Runbook/design links: [upgrade-recovery.md](../../../operations/upgrade-recovery.md),
[migrations.md](../../../operations/migrations.md), [compatibility.md](../../../reference/compatibility.md),
[compatibility-binary-matrix.md](../../../contributing/compatibility-binary-matrix.md),
[backup.md](../../../operations/backup.md).

```sh
sandman backup /var/backups/sandman-pre-upgrade.tar.gz
sandman backup verify /var/backups/sandman-pre-upgrade.tar.gz
sandman backup restore-drill /var/backups/sandman-pre-upgrade.tar.gz --deep --json
# Upgrade, then:
sandman check --json
sandman doctor --json
sandman check --deep --json
```

Expected results / acceptance evidence:

- Pre-upgrade backup verifies and deep-drills; previous binary and off-host
  copy are retained. Post-upgrade check/doctor/deep check pass or report
  explicit findings/limitations.
- Additive promotion, quality, and recovery fields remain schemaVersion-1 compatible: C2 quality
  contract/protected mirror, C5 outcome dimensions (legacy derived on read),
  C6 upload `operationId`/completion session fields, C8 managed-commit
  `lifecycle`/`managedJobId`, and deep-check/restore-drill deep fields.
  Legacy records remain readable and unknown fields are ignored per
  compatibility rules; unsupported newer record schema versions are refused or
  reported explicitly as violations, not silently accepted.
- Released-binary compatibility evidence is the observed v0.3.30/v0.3.31
  linux-amd64 pair plus the deterministic contract matrix; C9 assessment
  persistence/promotion/operator surfaces have no released-binary observation
  (persisted assessments are additive schemaVersion-1 state and legacy jobs
  derive on read), and C9 deep-check validation/C11-C12 contracts have no
  released-binary compatibility evidence. Do not claim a newer-pair or
  design-only runtime pass from this checklist.

Automated evidence: `go test -count=1 ./internal/migrations`,
`TestCompatibilityMatrix*`, `TestPreviousReleaseStateFixturesLoadAndMigrate`,
`TestSyntheticLegacyRecordsMigratePreservingFields`,
`TestCurrentBackupPreservesMetadataRegistryAndLegacyVerifier`.

Runbook update: follow the historical-execution upgrade/rollback procedure; use
`restore-drill --deep` before restoring, restore offline into a stopped state
dir, recreate excluded secrets/peers, and rerun check/doctor/deep check.
Rollback across a migration boundary requires the verified pre-upgrade archive
and previous binary.

## 8. Deferred and partially implemented contracts: C9, C11, C12

Runbook/design links: [revision-assessment.md](../../../guides/revision-assessment.md),
[revision-assessment.schema.json](../../../revision-assessment.schema.json),
[ADR 0009](../../../adr/0009-revision-assessment.md),
[ADR 0010](../../../adr/0010-reverse-provenance-index.md),
[ADR 0008](../../../adr/0008-source-connectors.md),
[cloud-connector-abstraction.md](../../../connectors/cloud-connector-abstraction.md),
[ADR 0011](../../../adr/0011-dataset-contracts.md),
[dataset-contract.schema.json](../../../dataset-contract.schema.json),
[dataset-drift.schema.json](../../../dataset-drift.schema.json),
[ADR 0012](../../../adr/0012-event-bus.md),
[event-bus.schema.json](../../../event-bus.schema.json),
[ADR 0013](../../../adr/0013-workspace-environments.md).

The following integrations/contracts must be recorded `DEFERRED` (or their
narrower partial status), never PASS:

- **C9 revision assessment:** immutable per-terminal-job assessment model,
  classification precedence, reason codes, schema, durable write-once
  persistence under `<state>/assessments/<jobId>.json`, assessment-driven
  promotion eligibility/destination policy, and operator/SDK summaries
  (`sandman job inspect`, `sandman explain job|commit`, `sandman promote
  plan`) are implemented and pinned by `make qualify-m10`; deep-check
  validation of assessments remains pending, and promotion C1/C2 refusal codes
  remain the final promotion projection.
- **C11 reverse-provenance index:** durable checksummed projection,
  rebuild/backfill, and query contract documented; no `provenance.jsonl`
  projection, index package, route, or runtime tests exist. Existing
  lineage/impact/trace use current index/load paths.
- **C12 adoption/integration contracts:** the durable event bus runtime is
  implemented and tested (emission, cursor reads/replay, SSE, durable
  subscriptions, webhook retry/dedup/dead-letter, Python/Go client
  iterators); source/cloud connectors, versioned dataset contracts/drift,
  and workspace/environment state/RBAC remain ADRs and schemas only.

Runbook update: do not advertise or operate these as implemented features;
review ADRs/schemas for design acceptance and keep runtime acceptance gaps
explicit until implementation issues land.

## Explicit deferred items

These must be recorded as DEFERRED (not PASS) in the acceptance record:

| Item | Status / handling | Reference |
| --- | --- | --- |
| C9 revision assessment persistence, promotion, and operator/SDK summaries | **IMPLEMENTED / DEEP-CHECK VALIDATION DEFERRED**: write-once assessment persistence, `TestFourthAuditRevisionAssessment...` fixtures, assessment-driven promotion eligibility, destination-policy resolution, audited override policy evidence, and inspect/explain/promote-plan CLI/SDK assessment summaries are implemented and selected by `make qualify-m10`; deep check does not yet validate assessment hash/identity/classification consistency | [promotion-quality-recovery-verification.md](verification-evidence.md), [revision-assessment.md](../../../guides/revision-assessment.md), [ADR 0009](../../../adr/0009-revision-assessment.md) |
| C11 reverse-provenance index runtime | **DEFERRED/design-only**: no projection/rebuild/query implementation in this tree | [promotion-quality-recovery-verification.md](verification-evidence.md), [ADR 0010](../../../adr/0010-reverse-provenance-index.md) |
| C12 adoption/integration runtime (connectors, dataset contracts, workspaces) | **EVENT BUS IMPLEMENTED / REST DEFERRED**: event emission, cursor replay, SSE, durable subscriptions, webhook retry/dedup/dead-letter, and Python/Go iterators are implemented and tested; connectors, dataset contracts, and workspace state/RBAC remain design-only | [promotion-quality-recovery-verification.md](verification-evidence.md), [events.md](../../../reference/events.md), ADR 0008/0011/0012/0013 |
| Deep check v1 limits | **LIMITED**: metadata-only by default; opt-in bounded `--verify-blobs`; no secrets inspection, transform/quality re-execution, image probing, or promotion recomputation; excludes triggers/notifications/quotas/backfills/transactions/worker caches; truncated/incomplete is failed | [deep-check.md](../../../operations/deep-check.md), [promotion-quality-recovery-verification.md](verification-evidence.md) |
| C6 crash windows and C7 timing fixtures | **LIMITED**: C6 injects documented persistence/commit failpoints in-process, not arbitrary process kills; C7 uses a 200 ms deadline with jitter-tolerant bounds | [promotion-quality-recovery-fixtures.md](../../../contributing/promotion-quality-recovery-fixtures.md) |
| Full-scale benchmark/streaming qualification, clean-environment L5, release-gate L6 | **PARTIAL / DEFERRED**: bounded three-cycle sustained (E15), stub rollout/rollback (E16), migration recovery (E17), three-sample clean-env baseline (E18, artifact checked in), real-binary backup/restore DR (E19), and single-sample `/tmp` tmpfs C9 index/query smoke/full fixture captures (100k jobs, 10k revisions, 100-stage DAG, 1,000 consumers, 1M compare entries) are recorded in [benchmarks.md](../../../contributing/benchmarks.md#indexquery-benchmark-fixtures); L5 is recorded for the five covered workflows, L6 remains unearned for all features (no release review/checklist signoff), the sustained multi-day workload is unrun, and no clean-runner full re-baseline exists (unrun 1M `RetentionSweep`, full 50 GiB/8 GiB streaming, full 100 GiB/1M-file transfer, post-optimization 1M ext4, missing `BenchmarkResolveView100kHistory`) | [promotion-quality-recovery-verification.md](verification-evidence.md), [benchmark-baselines.md](../../../contributing/benchmark-baselines.md), [benchmarks.md](../../../contributing/benchmarks.md#transfer-qualification-fixtures-100-gib-object--1m-small-files), [benchmarks.md](../../../contributing/benchmarks.md#indexquery-benchmark-fixtures), [qualification-evidence.md](../../../contributing/qualification-evidence.md), [qualification-levels.md](../../../contributing/qualification-levels.md), [sustained-workload.md](../../../contributing/sustained-workload.md) |
| Historical-execution `talos-koo-1jr` node recovery/worker qualification and full 50 GiB streaming | **DEFERRED**: unchanged from the historical-execution baseline; do not report as PASS | [historical-execution-acceptance.md](../third/acceptance.md), [historical-execution-scope-and-deferrals.md](../third/scope-and-deferrals.md) |

The independent post-implementation recheck (`sandman-jdrp`) was completed on
2026-12-21 on revision `377101e`; observed bounded gate results, security
checks, and remaining limitations are recorded in
[promotion-quality-recovery-gate-recheck.md](recheck-2026-12-21.md). The final operator
sign-off below remains to be completed.

## Runbook update index

Promotion, quality, and recovery workflows and their canonical procedures/contracts:

| Workflow | Canonical runbook / contract | Primary commands |
| --- | --- | --- |
| Promotion producer eligibility, audited override, durable quality evidence (C1/C2) | [promotion.md](../../../guides/promotion.md), [quality-gates.md](../../../reference/quality-gates.md), [rollback-runbook.md](../../../operations/rollback-runbook.md), [ADR 0009](../../../adr/0009-revision-assessment.md) | `sandman promote plan/apply/inspect`, `sandman explain job --json` |
| Backup consistency, semantic verification, deep restore drill (C3/C10) | [backup.md](../../../operations/backup.md), [runbook-operations.md](../../../operations/runbook-operations.md), [state-ownership.md](../../../operations/state-ownership.md), [deep-check.md](../../../operations/deep-check.md) | `sandman backup`, `verify`, `restore-drill --deep --json`, `backup-schedule status/run-now` |
| Quality gates, zero-datum, outcome dimensions, partial policy, managed commit disposition (C4/C5/C8) | [quality-gates.md](../../../reference/quality-gates.md), [promotion.md](../../../guides/promotion.md), [recovery-indexes.md](../../../operations/recovery-indexes.md), [quality-gates.schema.json](../../../quality-gates.schema.json) | `sandman validate`, `pipeline run`, `job inspect`, `explain job`, `commit inspect`, `retention plan`, `gc --dry-run` |
| Resumable upload completion durability/recovery (C6) | [streaming-transfer.md](../../../contributing/streaming-transfer.md), [state-ownership.md](../../../operations/state-ownership.md) | `sandman put --resumable/--sha256`, upload session `GET`/`POST .../complete`, `commit inspect`, `cat` |
| Deadline and cancellation precedence (C7) | [deadlines.md](../../../reference/deadlines.md), [runbook-operations.md](../../../operations/runbook-operations.md), [quality-gates.md](../../../reference/quality-gates.md) | `sandman pipeline run`, `job inspect --json`, `explain job --json`, `doctor --json` |
| Deep semantic consistency check and remediation (C10) | [deep-check.md](../../../operations/deep-check.md), [ADR 0007](../../../adr/0007-deep-consistency-check.md), [runbook-operations.md](../../../operations/runbook-operations.md), [backup.md](../../../operations/backup.md) | `sandman check --deep [--repo|--job] [--verify-blobs] --json`, `backup restore-drill --deep --json` |
| Health, doctor, recovery indexes, stale-head recovery, explain | [runbook-operations.md](../../../operations/runbook-operations.md), [runbook-alerts.md](../../../operations/runbook-alerts.md), [recovery-indexes.md](../../../operations/recovery-indexes.md) | `sandman check`, `doctor`, `explain ...`, health/metrics endpoints |
| Upgrade, migration, compatibility, rollback | [upgrade-recovery.md](../../../operations/upgrade-recovery.md), [migrations.md](../../../operations/migrations.md), [compatibility.md](../../../reference/compatibility.md), [compatibility-binary-matrix.md](../../../contributing/compatibility-binary-matrix.md) | pre-upgrade backup/verify/`restore-drill --deep`; post-upgrade `check`/`doctor`/`check --deep` |
| Revision assessment and deferred contracts (C9 deep-check validation, C11/C12) | [revision-assessment.md](../../../guides/revision-assessment.md), [ADR 0009](../../../adr/0009-revision-assessment.md), [ADR 0010](../../../adr/0010-reverse-provenance-index.md), [ADR 0008](../../../adr/0008-source-connectors.md), [cloud-connector-abstraction.md](../../../connectors/cloud-connector-abstraction.md), [ADR 0011](../../../adr/0011-dataset-contracts.md), [ADR 0012](../../../adr/0012-event-bus.md), [ADR 0013](../../../adr/0013-workspace-environments.md) | C9: `sandman job inspect`, `sandman explain job|commit`, `sandman promote plan`, `make qualify-m10`; deep-check validation and C11/C12 remaining work: design/schema review only |
| Qualification and release evidence | [release-qualification.md](../../../contributing/release-qualification.md), [promotion-quality-recovery-verification.md](verification-evidence.md), [promotion-quality-recovery-fixtures.md](../../../contributing/promotion-quality-recovery-fixtures.md), [qualification-levels.md](../../../contributing/qualification-levels.md) | `make release-qualify`, `scripts/check-lifecycle-docs-policy.sh --static-only`, `scripts/check-qualification-registry.sh`, `scripts/qualification-matrix.sh --check`, `scripts/release-check.sh` |
| Historical-execution acceptance baseline (replay, backfill, project apply, promotion rollback, draining, capacity, migration) | [historical-execution-acceptance.md](../third/acceptance.md) | `sandman job replay/reproduce`, `backfill`, `apply --idempotency-key`, `host drain`, `backup`, `upgrade` |

## Final sign-off

| Gate | Result (`PASS` / `FAIL` / `DEFERRED` / `N/A`) | Evidence / notes | Owner role / date |
| --- | --- | --- | --- |
| Baseline preflight (check/doctor/deep/backup) | | | |
| Promotion eligibility, audited override, durable quality evidence (C1/C2) | | | |
| Backup consistency, semantic verification, deep restore drill (C3) | | | |
| Quality zero-datum, outcome dimensions, partial publication, managed commits (C4/C5/C8) | | | |
| Resumable upload completion recovery (C6) | | | |
| Deadline/cancellation precedence (C7) | | | |
| Deep semantic consistency check and remediation (C10) | | | |
| Upgrade/compatibility/additive record fields | | | |
| Deferred contracts acknowledged (C9 deep-check validation, C11/C12) | | | |
| Deferred items acknowledged (deep-check limits, unrun benchmarks/streaming, L6 unearned and L5 manual/unrun limits, historical-execution `talos-koo`) | | | |
| Overall promotion, quality, and recovery release acceptance | | | Release owner |
