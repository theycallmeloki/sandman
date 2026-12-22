# Historical execution operator acceptance checklist and runbook updates

> [!NOTE]
> Archived engineering record (frozen history). This point-in-time operator
> acceptance record was originally `docs/historical-execution-acceptance.md`;
> it is not current product or operator documentation. Current operator
> procedures live in [runbook-operations.md](../../../operations/runbook-operations.md),
> [operations.md](../../../operations/operations.md), and the other active runbooks. See
> the [archive index](../README.md).

This document is the operator acceptance checklist and runbook update index
for historical execution correctness. It covers replay safety, historical
isolation, deployment recovery, backup/restore, dataset promotion, quality
gates, worker draining and rolling upgrades, capacity and long-running
installation controls. Evidence mapping is in
[`historical-execution-verification.md`](verification-evidence.md); scope,
provenance, and explicit deferrals are in
[`historical-execution-scope-and-deferrals.md`](scope-and-deferrals.md).
Promotion, quality, backup, and recovery (`C1`-`C12`) workflows, runbook
index, and design-only deferrals are covered by the follow-on
[promotion-quality-recovery operator acceptance checklist](../fourth/acceptance.md).

## How to use this checklist

- Execute against the target release/state (or an isolated copy) with the
  release binary and record observed results. Do not mark an item PASS
  without attaching command output or a link to the recorded evidence.
- Automated regression evidence is linked per item; this checklist is the
  operator acceptance procedure, not a substitute for CI or a live run.
- Commands below were checked against the current CLI/API documentation and
  source. They are not claimed as executed against a live daemon during this
  documentation pass.
- Never paste secrets, credential values, or secret-bearing URLs into output
  records. Use the operator secret store and redacted JSON surfaces.
- Read-only checks come first. Do not delete or hand-edit recovery journals,
  transaction journals, delivery records/tombstones, trigger ledgers, commit
  records, `metadata/`, or open commits to clear an alert.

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
| Overall release gate | Release owner | Final sign-off after all checklist items are PASS or explicitly DEFERRED | Completed checklist, [verification index](verification-evidence.md), release-qualification result |
| Replay safety / historical isolation | Data or pipeline owner + `platform-on-call` | Review transform external-write safety and historical policy before execution | Replay/backfill JSON results, `sandman explain job <id> --json`, before/after live branch/egress checks |
| Deployment recovery | `platform-on-call` + project owner | Confirm idempotent retry/discovery; confirm no repository deletion on ambiguous outcome | `sandman apply --json` retry output, deployment/transaction outcome |
| Backup and restore | `data-on-call` + `storage-on-call` | Verify archive and restore drill; confirm off-host copy and secrets restore plan | `backup verify` output, `backup restore-drill --json`, schedule status |
| Promotion and quality gates | Data owner + pipeline owner | Approve validation policy (`require` or explicit `advisory`) and quarantine policy | Promotion plan/apply/inspect JSON, quality report/evidence, job/pipeline inspect |
| Draining and rolling upgrades | `fleet-on-call` + `platform-on-call` | Approve drain policy/timeout and rollout/rollback window | `host status/drain` JSON, rollout logs; test-environment drill and live-cluster drill on three active workers are PASS ([rollout-rollback-drill.md](../../../contributing/rollout-rollback-drill.md)); `talos-koo` node remains NotReady and excluded |
| Capacity, quotas, disk pressure, notifications, deadlines, shutdown | `storage-on-call` + `platform-on-call` | Approve thresholds, admission modes, notification integrations, shutdown policy | `capacity report`, `quotas status`, `disk-pressure status`, `notifications status`, `shutdown-status` JSON |
| Security deferral conditions | Security reviewer/owner | Confirm the seven deferral conditions still hold or record a gap before production data | Review against [sandman-threat-model.md](../../../concepts/sandman-threat-model.md) |

Approval record in the release ticket should state, for each role: role,
reviewer, date, decision (`approved` / `approved with limitations` /
`rejected`), and evidence link.

## 0. Baseline preflight

Run these read-only checks first and attach JSON output:

```sh
sandman check --json
sandman doctor --json
sandman capabilities --json
sandman storage --json
sandman capacity report --json
```

Expected results:

- `check` and `doctor` return a readable report; healthy empty state is
  explicit zeros, while unreadable/unreachable state is `unknown`/error, not
  a fake healthy zero.
- `capabilities` reports daemon version, supported protocol range, and
  capabilities; mixed-fleet workers show `version`, `protocol`,
  `legacyProtocol`, `compatibilityWarning`, and `compatible`.
- `storage` reports `reclaimableKnown`/`capacity.known` flags honestly;
  `capacity report` lists explicit `missing` entries (including
  `trend.history` when no samples exist) and does not fabricate zeros.
- Confirm a recent verified backup exists before any mutation/upgrade; a
  pre-upgrade backup and the previous binary are retained for rollback
  ([upgrade-recovery.md](../../../operations/upgrade-recovery.md)).

## 1. Replay safety

Runbook/design links: [reproduce-replay.md](../../../guides/reproduce-replay.md),
[ADR 0001](../../../adr/0001-input-binding-late-binding-replay.md),
[ADR 0002](../../../adr/0002-immutable-execution-plan.md),
[runbook-operations.md](../../../operations/runbook-operations.md).

```sh
sandman job reproduce <original-job-id> --export /tmp/orig-manifest.json
sandman job replay <original-job-id> --json
sandman job replay <original-job-id> --failed-only --json
sandman explain job <replay-job-id> --json
```

Expected results / acceptance evidence:

- Replay creates a new job linked via `replayOf`/`replayMode`, publishes to
  `replay-<original-job-id>` (or failure-only equivalent linked branch), and
  never moves the pipeline's normal output branch.
- The replay result shows the recorded `pipelineVersion`, `specCommit`,
  transform identity, pinned `imageDigest`, `execConfigHash`,
  `cachePolicy.mode: isolated-historical` (or equivalent historical policy),
  `sideEffects` with egress/stats/downstream/health disabled and dedup
  isolated, and `replayed`/`skipped`/`unreplayable` counts.
- Failed-only replay carries only original immutable per-datum outputs from
  `datumResults`, reports `carriedOutputs[].verified: true` with
  `originalJobId`/`originalOutputCommit`, and exits nonzero if any datum is
  `unreplayable`. Original manifest and job record remain unchanged.
- Live pipeline dedup/stats/health/downstream state is unchanged; explicit
  transform external-write safety review is recorded (Sandman does not
  sandbox transform commands).
- Sample replay command on a successful job may return
  `replayed: 0, skipped: N` with no new job; on a failed job with no failed
  datum, require explicit `unreplayable` output instead of a silent success.

Automated evidence: `TestThirdAuditFixtureB1ReplayVersionCacheIsolatesLiveDedupAndVersions`,
`TestThirdAuditFixtureB8FailedOnlyReplayCarriesOnlyOriginalImmutableOutputs`,
`TestThirdAuditB1CrossFeatureReplayPipelineUpdate`,
`TestThirdAuditB8CrossFeatureReplayDedupPreservesHistoricalOutputs`, deeper
replay/manifest tests in [historical-execution-regressions.md](../../../contributing/historical-execution-regressions.md)
and [historical-execution-fixtures.md](../../../contributing/historical-execution-fixtures.md).

Runbook update: before replaying any job whose transform writes outside its
output directories, verify the transform is safe/idempotent; never rely on
historical policy to sandbox user transforms. Inspect `sandman explain job`
for retained identity and provenance rather than deleting manifests/jobs.

## 2. Historical isolation (backfill)

Runbook/design links: [backfill.md](../../../guides/backfill.md),
[reproduce-replay.md](../../../guides/reproduce-replay.md),
[ADR 0002](../../../adr/0002-immutable-execution-plan.md),
[runbook-operations.md](../../../operations/runbook-operations.md).

```sh
sandman backfill plan <repo> --branch master --from <old> --to <new> --json
sandman backfill execute <repo> --branch master --from <old> --to <new> \
  --destination-branch backfill --max-concurrency 1 --json
sandman backfill status <backfill-id> --json
sandman explain commit <backfill-output-commit> --json
```

For explicit multi-input backfill add `--input-policy explicit` and repeat
`--input <repo>[@<branch>]=<commit>` for every non-selected leaf; for
original pairing use the default and confirm complete frozen bindings.

Expected results / acceptance evidence:

- `backfill plan` is read-only; multi-input plans with unresolved pairing
  fail before acceptance naming the missing side, never silently producing a
  zero-datum success. Directly affected pipelines and complete bindings are
  listed.
- Accepted backfill record carries `schemaVersion: 2`, frozen pipeline
  snapshots (`frozenPipelines`), input policy/bindings, historical
  `sideEffects`, and isolated `destinationBranch` distinct from source and
  normal output branches.
- `backfill execute` publishes only to the isolated destination branch;
  live branch head, live egress destination, stats branch, live dedup,
  downstream jobs, and pipeline health/state are unchanged. `backfill status`
  shows per-item durable job ids/progress and no active items after terminal
  completion/cancellation.
- Cancellation converges (running settles, pending/dispatching-without-job
  skips, terminal `cancelled`); repeated daemon restart/reconcile does not
  create duplicate jobs.
- Backup/restore of active/completed/cancelled backfill records preserves
  progress and resumes without duplicate work (see section 4).

Automated evidence: `TestThirdAuditFixtureB2BackfillEgressNeverTouchesLiveDestination`,
`TestThirdAuditFixtureB4MultiInputBackfillRejectsMissingSideAndProcessesExpectedDatums`,
`TestThirdAuditFixtureB5BackupPreservesBackfillExecutionProgress`,
`TestThirdAuditFixtureB6CancellingBackfillConvergesAcrossRestarts`,
`TestThirdAuditFixtureB7BackfillUsesFrozenVersionAfterUpdateAndRestart`,
plus consolidated M5 `TestThirdAuditB2/B4/B5/B6/B7...` fixtures in
[historical-execution-regressions.md](../../../contributing/historical-execution-regressions.md).

Runbook update: choose `--destination-branch` deliberately and verify it is
not a live branch; review transform external writes before starting a
historical backfill; use `backfill status`/`cancel` instead of deleting
`backfills/` state.

## 3. Deployment recovery (project apply lost response)

Runbook/design links: [project-definition.md](../../../guides/project-definition.md),
[runbook-operations.md](../../../operations/runbook-operations.md),
[json-contracts.md](../../../reference/json-contracts.md),
[correctness-invariants.md](../../../architecture/correctness-invariants.md) section 6.

```sh
sandman validate sandman.yaml --json
sandman plan sandman.yaml --json
sandman apply sandman.yaml --idempotency-key <key> --json
# After EOF/timeout/5xx (ambiguous completion), retry the exact same command/key:
sandman apply sandman.yaml --idempotency-key <key> --json
sandman status sandman.yaml --json
# Discovery API (use daemon address/auth from operator config):
curl -fsS "$SANDMAN_ADDR/api/v1/deployments/<key>" | jq .
curl -fsS "$SANDMAN_ADDR/api/v1/transactions/<tx-id>/outcome" | jq .
```

Expected results / acceptance evidence:

- Missing secrets and concurrent drift block before mutation; unchanged state
  reruns as no-op with no new transaction.
- A lost response after server-side finish is discovered by transaction id or
  idempotency key: retry returns the original outcome with `replayed: true`
  and the same transaction identity; no second repository/pipeline version
  is created and no server-created repository is deleted.
- A definite 4xx rejection rolls back repositories created by that
  transaction and reports the recorded refusal; reusing a key for a
  different request is refused (`idempotency_conflict`).
- `status <project>` shows expected `in-sync`/`drifted`/`failed`/
  `not-deployed` state and any interrupted transaction.

Automated evidence: `TestThirdAuditFixtureB3ProjectApplyLostResponseRecoversFinishedOutcome`,
`TestThirdAuditB3CrossFeatureProjectApplyLostResponse`,
`TestProjectApplyDeploymentIdempotencyHTTP`, `internal/project`
`TestApplyDeploymentEOF*`, `TestApplyDeploymentDefiniteRejectionRollsBack`,
`TestApplyDeploymentRejectsKeyReuseForDifferentRequest`.

Runbook update: for any EOF/timeout/5xx during apply, do not delete
repositories or the transaction; retry with the same `--idempotency-key` and
discover the durable outcome.

## 4. Backup and restore

Runbook/design links: [backup.md](../../../operations/backup.md),
[runbook-operations.md](../../../operations/runbook-operations.md),
[state-ownership.md](../../../operations/state-ownership.md),
[migrations.md](../../../operations/migrations.md),
[upgrade-recovery.md](../../../operations/upgrade-recovery.md),
[compatibility.md](../../../reference/compatibility.md).

```sh
sandman backup /var/backups/sandman-acceptance.tar.gz
sandman backup verify /var/backups/sandman-acceptance.tar.gz
sandman backup restore-drill /var/backups/sandman-acceptance.tar.gz --json
sandman backup-schedule status --json
sandman backup-schedule set --enabled --interval 24h \
  --retention-count 7 --retention-age 720h --verify=true --json
sandman backup-schedule run-now --json
```

Expected results / acceptance evidence:

- `backup` writes a tar.gz ending in a versioned `sandman-backup` v1 manifest;
  `backup verify` exits 0 and reports `format`, version, entry count, bytes,
  and creation time without modifying live state.
- The manifest/inventory includes all included declared roots from
  [state-ownership.md](../../../operations/state-ownership.md) (including `backfills`,
  `metadata`, `deliveries` recursively with `.index`/`.compacted`,
  `promotions`, `quotas`, `notifications`, `diskpressure`, `backups` configs,
  etc.) and excludes secrets and declared excluded/rebuildable roots
  (`secrets`, `indexes`, `replay-dedup`, `registry`, operator-managed
  `peers`; per-job secret mounts).
- `backup restore-drill --json` requires `status: success`,
  `stateInventoryOk: true`, `restoredFiles == fileCount`, and an empty
  `invalidRecords` list; it extracts only into an isolated target and never
  modifies live state.
- Scheduled run requires `status: success`, `verification: passed`, and a
  retained artifact; failure codes are explicit and no unverified archive is
  published.
- Manual restore procedure is offline: stop daemon/workers, extract verified
  archive into stopped state dir, start daemon, check `sandman check --json`
  and `sandman doctor`, recreate excluded secrets/peers from operator store.
- v0.3.9/v0.3.18/v0.3.21 archives have the explicit verify limitations in
  [compatibility.md](../../../reference/compatibility.md); do not treat them as current-format
  archives.

Automated evidence: `TestThirdAuditFixtureB5BackupPreservesBackfillExecutionProgress`,
`TestThirdAuditB5CrossFeatureBackfillBackupRestoreProgress`,
`TestBackupExcludesSecrets`, `TestBackupManifestIncludesRecoveryState`,
`TestBackupVerifyDetectsCorruptAndMissingEntries`,
`TestBackupRestoreBackfillRecords`,
`TestBackupRestoreBackfillResumeNoDuplicateWork`,
`TestBackupRestoreRecoversInterruptedPublication`,
`TestBackupRestorePublicationCrashBoundariesConverge`,
`TestBackupRestoreDurablePublicationIntentConverges`,
`TestBackupRestoreTransactionCrashBoundariesConverge`,
`TestBackupSchedule*`, `internal/backup` drill/schedule tests.

Runbook update: run `restore-drill` before relying on an archive; keep
verified copies off-host; backup-before-upgrade is mandatory and rollback
across a migration boundary requires the verified pre-upgrade archive
([upgrade-recovery.md](../../../operations/upgrade-recovery.md)).

## 5. Dataset promotion and rollback

Runbook/design links: [promotion.md](../../../guides/promotion.md),
[ADR 0004](../../../adr/0004-dataset-promotion.md),
[quality-gates.md](../../../reference/quality-gates.md), [state-ownership.md](../../../operations/state-ownership.md).

```sh
sandman promote plan <repo>@<source-ref> --to <repo>@<dest-branch> --json
sandman promote apply <repo>@<source-ref> --to <repo>@<dest-branch> \
  --expect-head <expected-head> --expect-plan <plan-hash> \
  --idempotency-key <key> --json
sandman promote inspect <promotion-id> --json
sandman promote list --destination <repo>@<dest-branch> --json
# Rollback preview, then approved apply:
sandman promote rollback <repo>@<dest-branch> --dry-run --json
sandman promote rollback <repo>@<dest-branch> --expect-head <current-head> \
  --idempotency-key <key2> --json
```

Expected results / acceptance evidence:

- `promote plan` is read-only and deterministic: same state/request gives the
  same `planHash`; no branch move, delivery, job, audit record, or quarantine
  mutation. Diff counts/totals are exact even when `files` is truncated;
  provenance gaps set `complete: false` / `unavailable`; destination open
  commits produce a warning.
- Same-repository promotion only; cross-repository source is refused
  `promotion_cross_repo_unsupported`. Empty source is refused unless
  `--allow-empty`. `expectedDestinationHead` must match live head; stale
  plans/sources/heads produce explicit structured refusals without moving the
  branch.
- Apply is an atomic CAS, persists an immutable audit manifest, reuses
  durable delivery with destination watched-branch identity, and spawns
  exactly one downstream wave/job per subscriber. Same-key retry discovers
  recorded outcome without re-applying; same key with different request is
  refused.
- Under `validation-policy require` (default), failed/unavailable required
  quality/provenance checks block with HTTP 422/exit 1; explicit `advisory`
  applies with `validation.overridden: true` and records the overridden
  evidence in the audit manifest.
- No-op promotion returns `noChanges`/terminal `noop` without moving ref,
  delivery, or jobs. Rollback restores the recorded prior revision with no
  downstream replay; a second rollback without a new promotion is refused.

Automated evidence: `TestPromotePlanDeterministicReadOnly`,
`TestPromoteApplyCASAdvancesOnceAndAudits`,
`TestPromoteApplyStaleHeadAndValidationGate`,
`TestPromoteApplyPinsNoOpAndIdempotency`,
`TestPromoteApplyLostResponseRecoveryAndSubscriptions`,
`TestPromoteApplyDownstreamDeliveryExactlyOnce`,
`TestPromoteRollbackRestoresPriorRevisionOnce`,
`TestPromoteRollbackLostResponseRecoveryAndNoop`,
`TestPromoteRollbackNoDownstreamReplay`, and
`TestThirdAuditCrossFeaturePromotionDelivery`.

Runbook update: review the deterministic plan and pins (`expected-head`,
`expected-plan`, validation policy) before apply; never compensate an
ambiguous promotion response by deleting/rewriting refs; retry the same
idempotency key or inspect by key/id.

## 6. Quality gates and quarantine

Runbook/design links: [quality-gates.md](../../../reference/quality-gates.md),
[promotion.md](../../../guides/promotion.md), [ADR 0004](../../../adr/0004-dataset-promotion.md),
[runbook-operations.md](../../../operations/runbook-operations.md).

```sh
sandman validate sandman.yaml --json
sandman pipeline run <pipeline> --wait
sandman status sandman.yaml --json
sandman explain pipeline <pipeline> --json
sandman explain job <job-id> --json
sandman doctor --json
```

Expected results / acceptance evidence:

- Validation accepts valid quality blocks and reports deterministic
  `invalid_quality`/`duplicate_name`/`missing_required`/`missing_reference`
  diagnostics with field path/line; a pipeline with no `quality` block
  behaves as before.
- Quality evaluation happens after datum merge and before terminal
  publication. On failed gate: job settles `failure` with quality reason,
  report persisted under job evidence (`quality.json`), production output
  branch head does not move, no downstream trigger occurs; default policy
  writes a quarantine commit (`quarantined: true`, `quarantine.commit`), while
  `onFailure: fail` or `enabled: false` reject without quarantine.
- Quarantine commit uses configured/default repository/branch/path prefix and
  `Notify=false`; failure to write quarantine or persist evidence fails
  closed (`quality_failed`/`quarantine_failed`) with production unchanged.
- Historical executions failing quality isolate equally: no production/replay
  or backfill destination publication, no downstream trigger, no live
  pipeline `lastQuality`/health/state mutation, quarantine branch isolated per
  job.
- `explain job --json`/status/doctor expose quality summary/failed checks or
  explicit missing/corrupt report handling; missing evidence is never passed.
- Promotion plan sees recorded quality checks; missing producer quality
  evidence is `unavailable` under `require`.

Automated evidence: `TestQualityGateFailureQuarantinesOutputAndBlocksProduction`,
`TestQualityGateCustomCheckFailurePreservesPreviousProduction`,
`TestQualityGateFailAndDisabledPoliciesDoNotQuarantine`,
`TestQualityQuarantineWriteFailureFailsClosed`,
`TestQualityReportPersistenceFailureFailsClosed`,
`TestQualityReportMissingCorruptAndHandler`,
`TestHistoricalQualityFailureIsolation`,
`TestReplayQualityFailureIsolatesLiveState`, and
`TestPromotePlanProvenanceEvidenceAndValidation`.

Runbook update: inspect job quality evidence and quarantine destination;
never treat missing/corrupt quality evidence as passed; resolve or
intentionally override with `advisory` policy and recorded evidence.

## 7. Draining, rolling upgrades, and graceful shutdown

Runbook/design links: [worker-draining.md](../../../operations/worker-draining.md),
[rolling-upgrades.md](../../../operations/rolling-upgrades.md), [shutdown.md](../../../operations/shutdown.md),
[capabilities.md](../../../reference/capabilities.md), [runbook-operations.md](../../../operations/runbook-operations.md).

```sh
sandman host status --json
sandman host drain <worker> --timeout 5m --cancel-policy wait --wait \
  --wait-timeout 5m --reason acceptance --json
sandman host undrain <worker> --json
sandman shutdown-status --json
scripts/rolling-upgrade-smoke.sh          # stub-command rollout proof, no cluster
node --test deploy/k8s/test/sync.test.js  # worker-hook unit test, no cluster
```

Expected results / acceptance evidence:

- Drained host is excluded from new placement before cache/score/affinity and
  explicit pins; in-flight leases finish normally; queued work waits and
  re-places after undrain. Drain state persists across daemon/worker restart
  and re-registration. Invalid drain options return structured errors and no
  partial state.
- `--cancel-policy wait --timeout` is advisory and reports `timedOut` without
  cancelling; default with timeout cancels at deadline; `--cancel` cancels
  immediately; cancelled jobs settle and release leases.
 - Rolling upgrade stub smoke prints `rolling-upgrade-smoke: OK` and verifies
   pin validation/rewrite and per-worker `drain -> delete one pod -> ready on
   new image -> undrain`; hook unit test covers pod generation/pinning.
 - Test-environment rollout/rollback drill (`scripts/rollout-rollback-drill.sh`,
   or `make rollout-rollback-drill`) exercises the real rollout script against
   stub kubectl/docker/sandman from a mixed v0.3.27/v0.3.28 fleet through
   v0.3.29 and back to v0.3.28, verifying serial drain/delete/undrain ordering,
   pin rewrites, final fleet verification, and the mixed-version compatibility
   probe; recorded in [rollout-rollback-drill.md](../../../contributing/rollout-rollback-drill.md).
 - Live-cluster rollout/rollback drill executed 2026-12-19 on the three active
   Ready workers (`talos-5oi-fsg`, `talos-e03-w4r`, `talos-of4-m85`): rollback
   to `worker-v0.3.28` produced a mixed legacy/current fleet (all compatible),
   then roll-forward to `worker-v0.3.29` restored 5/5 hosts at `0.3.29` with
   zero drains/leases/in-flight jobs; ArgoCD syncPolicy was paused and restored.
 - `bash deploy/k8s/test/smoke.sh` and any live work on the `talos-koo-1jr`
   node remain **DEFERRED** while that node is NotReady/SchedulingDisabled;
   do not uncordon/reboot/delete pods without operator decision.
- Graceful daemon shutdown rejects new mutations with 503, drains/cancels
  in-flight jobs per `-shutdown-policy`/`-shutdown-timeout`, releases
  leases/quota/gates, and exposes `shutdown-status` (`running`/`draining`/
  `stopped`, `acceptingWork`, `inFlightJobs`). Worker shutdown rejects new
  exec/service work with structured 503 `worker_draining`, waits up to
  `-shutdown-grace`, kills stragglers after grace, and deregisters host.
  Restart after crash reconciles stale running jobs with no orphan state.
- Mixed-version workers expose capability/version/compatibility status;
  unsupported protocol or major skew is refused (426) before registry
  mutation; supported skew warns.

Automated evidence: `TestWorkerDrainExcludesPlacementBeforeCacheAndConstraints`,
`TestWorkerDrainPersistsAcrossRestart`,
`TestWorkerDrainQueuesJobAndUndrainRestoresPlacement`,
`TestWorkerDrainTimeoutCancelPolicy`,
`TestWorkerDrainWaitPolicyTimeoutIsAdvisory`,
`TestGracefulDaemonShutdownCancelReleasesResourcesAndRejectsNewWork`,
`TestGracefulDaemonShutdownDrainWaitsForNaturalCompletion`,
`TestWorkerShutdownTrackerDrainingAndDeregister`,
`TestWorkerLossReleasesLeaseAndRestartHasNoOrphanRunningState`,
`TestHostRegistrationLegacyAndCurrentCapabilities`,
`TestHostRegistrationRefusesUnsupportedProtocolAndMajorVersion`,
`TestCapabilitiesEndpointAdvertisesProtocolAndFeatures`.

Runbook update: use `host drain --wait` before maintenance/upgrade; record
drain reasons, policy, and timestamps; do not proceed with a live rolling
rollout while a required worker node is NotReady; keep previous image/pins
for safe rollback and avoid in-place daemon downgrades across migration
boundaries ([rolling-upgrades.md](../../../operations/rolling-upgrades.md)).

## 8. Capacity, quotas, disk pressure, notifications, deadlines, and retention

Runbook/design links: [capacity-planning.md](../../../operations/capacity-planning.md),
[quotas.md](../../../operations/quotas.md), [disk-pressure.md](../../../operations/disk-pressure.md),
[notifications.md](../../../reference/notifications.md), [deadlines.md](../../../reference/deadlines.md),
[shutdown.md](../../../operations/shutdown.md), [storage-retention.md](../../../operations/storage-retention.md),
[recovery-indexes.md](../../../operations/recovery-indexes.md),
[runbook-alerts.md](../../../operations/runbook-alerts.md), [metrics.md](../../../operations/metrics.md).

```sh
sandman capacity report --json
sandman quotas status --json
sandman disk-pressure status --json
sandman notifications status --json
sandman notifications test --event job.failure --reason "acceptance check" --json
sandman storage --json
sandman retention plan --json
sandman gc --dry-run --json
sandman doctor --json
```

Expected results / acceptance evidence:

- `capacity report --json` is deterministic for identical snapshot/time,
  includes `status`, `usage`, `queue`, `disk`, `cache`, `gpu`, `workers`,
  `quota`, `forecasts`, `warnings`, and explicit `missing` entries; missing
  observations are not fabricated as zeros and required missing observations
  produce `unknown` unless warning/critical already applies.
- `quotas status --json` shows config, fleet/project/pipeline active usage,
  active/waiting jobs, and diagnostics. Refused jobs settle with structured
  `quota` decision and `quota_exceeded:` reason; queue-mode jobs wait and
  resume on capacity/config change; reservations persist across restart and
  are dropped for terminal/missing jobs; cancel releases waiting job.
- `disk-pressure status --json` shows state (`normal`/`warning`/`critical`/
  `unknown`), thresholds, storage, pause flag, reclaim result/failures.
  Critical pauses new admissions with structured `diskPressure` evidence;
  hysteresis resumes only at/below `resumePercent`; reclaim runs safe
  retention/GC only, preserves protected state, records failures, and never
  deletes protected records.
- `notifications status --json` lists config and pending/delivered/dead
  records with redacted errors/secret values; test event enqueues
  deduplicated delivery; retries persist backoff/attempts across restart;
  dead deliveries stop retrying and appear in health/metrics; secret values
  never appear in status/state.
- Deadlines: a pipeline with `transform.jobTimeout` settles expired job as
  `killed` with `timedOut: true`, structured `timeout` evidence
  (`configured`, `deadlineAt`, `expiredAt`, `reason`, `cancelledBy`),
  empty output, released leases/quota/gates, and manifest persistence across
  restart; inspect with `sandman job inspect <id> --json` /
  `sandman explain job <id> --json`.
- `retention plan` is read-only and lists categories/counts/bytes/protection;
  `retention apply --yes` is separately gated, protects active jobs,
  pending/retryable deliveries, open commits, referenced blobs, and job
  evidence (defers blob GC if job evidence unreadable); `gc --dry-run` never
  deletes/rewrites. `storage` attribution reconciles to report totals.
- Health/alerts/metrics expose lifecycle fields and runbook-linked alerts;
  `doctor --fail-on-critical` exits 2 on critical health. Alert status
  `unknown` is never rendered healthy.

Automated evidence: `TestBuildCapacityReportDeterministicAndExplicitMissing`,
`TestCapacityAPIReportJSONContract`,
`TestQuotaConfigValidationAPIAndPersistence`,
`TestQuotaAdmissionRefusalQueueOverridesAndRestartAccounting`,
`TestQuotaConcurrentAdmissionsWithoutLeaks`,
`TestQuotaOrchestratorRefusalSettlesStructuredJobFailure`,
`TestDiskPressureConfigAPIValidationAndPersistence`,
`TestDiskPressureHysteresisPauseSafeReclaimFaultAndRecovery`,
`TestNotificationConfigValidationFilteringAndDeduplication`,
`TestNotificationRetriesRestartRedactionAndBoundedDead`,
`TestNotificationEmailTemplateAndFailureRedaction`,
`TestJobDeadlineTimeoutSettlesKilledWithStructuredEvidenceAndReleasesResources`,
`TestJobDeadlineReleasedPlacementLeaseAfterRemoteWorkerTimeout`,
`TestWorkerExpiredJobDeadlineRequestReportsStructuredTimeoutFlag`,
`TestRetentionPlanDryRunAndGatedApply`,
`TestDeliveryCompactionRetentionAndSafety`,
`TestGracefulDaemonShutdownCancelReleasesResourcesAndRejectsNewWork`,
`TestGracefulDaemonShutdownDrainWaitsForNaturalCompletion`.

Runbook update: use linked runbooks for alert handling and remediation;
never delete state to silence pressure/backup/notification/quota alerts;
review `retention plan` and verify backup before gated apply/GC.

## 9. Migration, upgrade, and recovery acceptance

Runbook/design links: [upgrade-recovery.md](../../../operations/upgrade-recovery.md),
[migrations.md](../../../operations/migrations.md), [compatibility.md](../../../reference/compatibility.md),
[state-ownership.md](../../../operations/state-ownership.md).

```sh
# Pre-upgrade (offline): backup, verify, drill
sandman backup /var/backups/sandman-pre-upgrade.tar.gz
sandman backup verify /var/backups/sandman-pre-upgrade.tar.gz
sandman backup restore-drill /var/backups/sandman-pre-upgrade.tar.gz --json

# Post-upgrade validation
sandman check --json
sandman doctor --json
# Inspect on the host: <state>/metadata/versions.json and migration.json
```

Expected results / acceptance evidence:

- Pre-upgrade archive verifies and drills successfully; off-host copy and
  previous binary retained. Pre-upgrade/current release versions and metadata
  registry recorded.
- Startup migration is a strict no-op on current state (registry bytes
  unchanged) or applies ordered idempotent steps; an interrupted migration
  resumes/clears stale journal safely; refusal (`ErrNewerVersion`,
  `ErrCorruptRegistry`, `ErrUnsupportedMigration`) exits before serving and
  is not treated as corruption.
- `metadata/versions.json` matches current registry; no stale
  `metadata/migration.json` remains after normal startup.
- Restore rollback uses a verified pre-upgrade backup into stopped state dir
  and previous binary; recreate excluded secrets/peers; validate with check
  and doctor.

Automated evidence: `go test -count=1 ./internal/migrations`,
`TestPreviousReleaseStateFixturesLoadAndMigrate`,
`TestSyntheticLegacyRecordsMigratePreservingFields`,
`TestPreviousReleaseBackupFixturesHaveExplicitLimitations`,
`TestCurrentBackupPreservesMetadataRegistryAndLegacyVerifier`,
`TestCompatibilityMatrixExpectedOutcomes`.

## Explicit deferred items

These must be recorded as DEFERRED (not PASS) in the acceptance record:

| Item | Status / handling | Reference |
| --- | --- | --- |
| `talos-koo-1jr` node recovery and worker qualification (`sandman-9j9.5.12` remaining scope) | **DEFERRED**: live-cluster drill PASS on three active K8s workers; `talos-koo` node is NotReady/SchedulingDisabled and its pod `0/2 Pending/Terminating` was excluded | [historical-execution-scope-and-deferrals.md](scope-and-deferrals.md) explicit deferrals |
| Full 50 GiB / 8 GiB worker streaming qualification | **DEFERRED/unrun**: only scaled 1 GiB materialization evidence exists; must not be reported as a 50 GiB pass | [streaming-transfer.md](../../../contributing/streaming-transfer.md), [historical-execution-verification.md](verification-evidence.md) benchmark limitations |
| Full-scale benchmark re-baseline / 1M `RetentionSweep` / 1M ext4 post-optimization | **DEFERRED/unmeasured** as itemized; recorded near-full ext4 single-sample baselines and 100k/500k overrides only | [benchmark-baselines.md](../../../contributing/benchmark-baselines.md), [historical-execution-scope-and-deferrals.md](scope-and-deferrals.md) |
| `BenchmarkResolveView100kHistory` | Not in tree; nightly emits notice (`sandman-wcb.9.3`) | [benchmark-baselines.md](../../../contributing/benchmark-baselines.md), `.github/workflows/nightly.yml` |

The independent post-implementation recheck (`sandman-9j9.5.11`) was
completed on 2026-12-19; command results and remaining limitations are recorded
in [historical-execution-verification.md](verification-evidence.md).

## Runbook update index

The operator runbooks now cover the long-running installation lifecycle and
historical-execution contracts. Canonical procedures and alert mappings:

| Workflow | Canonical runbook / contract | Primary commands |
| --- | --- | --- |
| Health, doctor, recovery indexes, stale-head recovery, explain | [runbook-operations.md](../../../operations/runbook-operations.md) | `sandman check`, `sandman doctor`, `sandman explain ...` |
| Alert code symptoms/checks/remediation/escalation | [runbook-alerts.md](../../../operations/runbook-alerts.md) | `sandman doctor --json`, health/metrics endpoints |
| Backup, restore, scheduled backups, restore drill | [backup.md](../../../operations/backup.md), [runbook-operations.md](../../../operations/runbook-operations.md), [state-ownership.md](../../../operations/state-ownership.md) | `sandman backup`, `verify`, `restore-drill`, `backup-schedule ...` |
| Upgrade, migration recovery, rollback | [upgrade-recovery.md](../../../operations/upgrade-recovery.md), [migrations.md](../../../operations/migrations.md), [compatibility.md](../../../reference/compatibility.md) | pre-upgrade backup/verify/drill; post-upgrade check/doctor |
| Worker draining, rolling upgrades, shutdown | [worker-draining.md](../../../operations/worker-draining.md), [rolling-upgrades.md](../../../operations/rolling-upgrades.md), [shutdown.md](../../../operations/shutdown.md) | `sandman host drain/undrain/status`, `scripts/rollout-worker.sh`, `sandman shutdown-status` |
| Quotas, disk pressure, capacity, notifications, deadlines | [quotas.md](../../../operations/quotas.md), [disk-pressure.md](../../../operations/disk-pressure.md), [capacity-planning.md](../../../operations/capacity-planning.md), [notifications.md](../../../reference/notifications.md), [deadlines.md](../../../reference/deadlines.md) | `sandman quotas`, `disk-pressure`, `capacity report`, `notifications`, `job inspect` |
| State ownership, retention, GC, recovery indexes | [state-ownership.md](../../../operations/state-ownership.md), [storage-retention.md](../../../operations/storage-retention.md), [recovery-indexes.md](../../../operations/recovery-indexes.md) | `sandman storage`, `retention plan/apply --yes`, `gc --dry-run` |
| Promotion, quality gates | [promotion.md](../../../guides/promotion.md), [quality-gates.md](../../../reference/quality-gates.md), [ADR 0004](../../../adr/0004-dataset-promotion.md) | `sandman promote plan/apply/rollback/inspect`, `validate`, `status` |
| Reproduce/replay, historical backfill, project apply | [reproduce-replay.md](../../../guides/reproduce-replay.md), [backfill.md](../../../guides/backfill.md), [project-definition.md](../../../guides/project-definition.md), [ADR 0001](../../../adr/0001-input-binding-late-binding-replay.md), [ADR 0002](../../../adr/0002-immutable-execution-plan.md) | `sandman job replay/reproduce`, `sandman backfill ...`, `sandman apply --idempotency-key` |
| Release qualification and deterministic gates | [release-qualification.md](../../../contributing/release-qualification.md), [test-environment.md](../../../contributing/test-environment.md) | `make release-qualify`, `make benchmark-smoke`, `scripts/release-check.sh` |

## Final sign-off

| Gate | Result (`PASS` / `FAIL` / `DEFERRED` / `N/A`) | Evidence / notes | Owner role / date |
| --- | --- | --- | --- |
| Baseline preflight | | | |
| Replay safety | | | |
| Historical isolation | | | |
| Deployment recovery | | | |
| Backup and restore | | | |
| Promotion and rollback | | | |
| Quality gates | | | |
| Draining / rolling upgrades / shutdown | | | |
| Capacity / quotas / disk pressure / notifications / deadlines | | | |
| Migration / upgrade / recovery | | | |
| Security deferral conditions | | | |
| Deferred items acknowledged (unrun full/50 GiB benchmarks, `talos-koo` node recovery/worker qualification) | | | |
| Overall release acceptance | | | Release owner |
