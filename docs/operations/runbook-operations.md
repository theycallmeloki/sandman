# Recovery and operations runbook

Status: Stable — current operator runbook for health, backup/restore,
storage, retention, recovery, capacity, and routine fleet maintenance.

This runbook covers everyday operator workflows for health, backup/restore,
storage, retention, and garbage-collection planning, stale-head conflicts,
recovery indexes, and explain diagnostics. It complements the alert-to-action
mapping in [runbook-alerts.md](runbook-alerts.md), the end-to-end
document-intelligence reference application walkthrough in
[reference-document-intelligence-runbook.md](reference-document-intelligence-runbook.md),
the Prometheus
recovery/delivery gauges in [metrics.md](metrics.md), the storage/retention
JSON contract in  [storage-retention.md](storage-retention.md) and
 [json-contracts.md](../reference/json-contracts.md), the bounded
 recovery indexes in [recovery-indexes.md](recovery-indexes.md), the
  per-root ownership, backup, restore, retention, reset, GC, consistency,
  diagnostics, and upgrade contract in
  [state-ownership.md](state-ownership.md), the metadata schema registry and
  migration procedure in [migrations.md](migrations.md), the workspace/
  environment ownership model and identity/RBAC/multi-tenancy boundary in
  [workspace-model.md](../concepts/workspace-model.md), the cross-release
  compatibility matrix in [compatibility.md](../reference/compatibility.md), and the
  reproduce/replay ADR in
  [adr/0001-input-binding-late-binding-replay.md](../adr/0001-input-binding-late-binding-replay.md).
 All contracts are stated normatively in
 [correctness-invariants.md](../architecture/correctness-invariants.md).

## Health: check and doctor

```sh
sandman check                 # human summary; exits nonzero on metadata/health failure
sandman check --json          # stable health JSON, same snapshot as dashboard/API/doctor
sandman doctor                # aggregate operational report
sandman doctor --json         # stable JSON for automation
sandman doctor --fail-on-critical   # exit 2 when health status is critical
```

Health JSON (`schemaVersion: 1`) includes daemon, hosts, pipelines, pending
commit/trigger deliveries and oldest undelivered revision, interrupted
transactions (IDs/oldest), orphaned/stale open commits, unavailable workers,
failed metadata writes, last successful backup and age, reclaimable storage,
 filesystem/inode capacity, queue state, alerts, and issues. Healthy empty
 state is explicit zeros; an unreachable/unreadable daemon or health endpoint
 is reported as unknown/unavailable, not as a healthy zero report. Names,
 counts, timestamps, and sizes are included; secrets and free-form failure text
 are not. The additive `producerDispositions` block reports bounded counts of
 managed output revisions with verified (`complete`/`partial`/`failed`/
 `abandoned`), `unknown`, `missing`, or unverified (`unreadable`/
 `unsupported`/`conflict`/`mismatch`/`lifecycleMismatch`/`dangling`)
 producer dispositions, plus bounded redacted samples and actionable
 `remediations[]`; `manual`/unmanaged revisions are counted separately in
 `manual` (no disposition is required and they are never violations). The
 same block is exposed by `GET /api/v1/provenance/status`, and human
 `sandman check`/`sandman doctor`/`sandman status` print the summary and
 remediation lines. `GET /api/v1/metrics` exports the same snapshot as Prometheus gauges
(`sandman_pending_deliveries`, `sandman_oldest_undelivered_age_seconds`,
`sandman_interrupted_transactions`, `sandman_orphaned_commits`,
`sandman_stale_open_commits`, `sandman_failed_metadata_writes`,
`sandman_backup_age_seconds`, reclaimable/storage gauges, and so on); see
[metrics.md](metrics.md). Health and metrics read durable counters and
indexes, not full job history.

Procedures:

- **Pending deliveries / oldest undelivered age:** inspect `sandman explain
  commit <id>` for delivery state and the per-subscriber ledger (delivered,
  failed with retry metadata, skipped, or pending), then check the daemon's
  reconciliation logs. Pending deliveries are counted from the unresolved
  set; failed-subscriber retries occur on reconciliation, restart, or a later
  consumption. Do not delete unresolved delivery records, compacted terminal
  tombstones, or recovery journals; authoritative records remain authoritative
  until acknowledged. See [recovery-indexes.md](recovery-indexes.md).
- **Interrupted transactions:** inspect `sandman transaction list` and
  `sandman transaction inspect <id>`. Preserve the transaction journal for
  recovery; do not delete it to "clear" a health warning.
- **Declarative project apply lost response / ambiguous outcome:** do not
  delete repositories or the transaction to "roll back" an EOF, timeout, or
  other ambiguous apply failure; the server may already have committed the
  transaction and its required input/output repositories. Retry the same
  `sandman apply <file> --idempotency-key <key>` (the CLI names the key in an
  ambiguous error; an omitted key is generated and reported in JSON as
  `idempotencyKey`). The retry discovers the durable deployment outcome via
  `GET /api/v1/deployments/{key}` (or `GET
  /api/v1/transactions/{id}/outcome`), reports success with the original
  transaction identity when finished, and returns the recorded refusal for a
  rejected/aborted deployment without re-applying. Only a definite 4xx
  rejection triggers server rollback of repositories created by that
  transaction; ambiguous outcomes never cause compensating repository
  deletion. Completed open transactions disappear from `sandman transaction
  list`, while their outcomes remain queryable; see
  [project-definition.md](../guides/project-definition.md) and
  [json-contracts.md](../reference/json-contracts.md).
- **Orphaned/stale commits:** inspect with `sandman commit inspect <id>` and
  `sandman explain commit <id>`. Use the supported finish/recovery workflow
  below rather than direct head edits.
- **Failed metadata writes / last backup age / storage pressure:** use
  `sandman doctor` plus [runbook-alerts.md](runbook-alerts.md); check
  filesystem blocks and inodes, prune only via a reviewed retention plan, and
  take/verify a fresh backup when backup age is stale.
- **Recovery indexes and trigger accounting:** delivery unresolved indexes
  (`deliveries/.index`) and orphan checkpoints (`recovery/orphan-checkpoint.json`)
  are derived and rebuild automatically; delivery compacted tombstones and
  trigger ledgers (`triggers/`) are authoritative for acknowledgement and
  replay protection. Leave them in place; inspect health/recovery logs rather
  than deleting state. See [recovery-indexes.md](recovery-indexes.md).
 - **Producer disposition diagnostics (managed output revisions):** inspect
   `sandman doctor`, `sandman check --json`, `sandman doctor --json`, or
   `GET /api/v1/provenance/status` for the `producerDispositions` block and
   warnings `missing_producer_disposition`, `producer_disposition_unreadable`,
   `producer_disposition_schema_unsupported`, `producer_disposition_unknown`,
   and `producer_disposition_mismatch` (conflict/lifecycle/dangling). These
   findings are warnings in health/doctor (they do not flip
   `--fail-on-critical`), while `sandman check --deep` reports missing/
   unreadable/unsupported/conflicting/mismatched/dangling evidence as
   violations and explicit `unknown` as a warning.
   - Missing required managed dispositions: run bounded/resumable
     `sandman dispositions backfill`, or restore authoritative dispositions
     from a verified backup. Never delete job records, commits, or
     disposition files to silence the warning; deleting history does not make
     a managed revision promotion-eligible.
   - Explicit `unknown` evidence: inspect with `sandman explain commit <id>`
     or `sandman promote inspect`; restore missing producer evidence and
     rerun `sandman dispositions backfill` (backfill never fabricates
     `complete` without evidence), or keep the revision ineligible.
   - Corrupt/unreadable, unsupported-schema, conflicting, or mismatched
     records: inspect with `sandman check --deep` and `sandman explain commit
     <id>`; restore the sealed record from a verified backup (or use a
     compatible binary for a newer schema). Readers stay fail-closed and
     never rewrite, downgrade, or choose a more permissive value.
   - Manual/unmanaged revisions report `manual` and require no disposition;
     do not treat them as missing managed evidence.
   - Samples are capped (`truncated: true` when elided) and contain only
     stable codes, safe state-relative paths, and redacted reasons — never
     disposition file bodies, logs, secrets, or host paths.
   - Contract, lifecycle/retention/backup/backfill guarantees, and explicit
     limitations: [correctness-invariants.md](../architecture/correctness-invariants.md#producer-disposition-authority-and-retention);
     record schema: [producer-disposition-design.md](../architecture/producer-disposition-design.md).
 - **Deep semantic consistency check:** run
   `sandman check --deep [--repo <repo>|--job <job-id>] [--verify-blobs] --json`
  (or `sandman backup restore-drill <archive> --deep --json`) for a strictly
  read-only graph verification of authoritative state and references. Exit
  codes are `0` passed, `1` failed/incomplete, `2` usage; a report with
  `truncated: true` or `complete: false` is never clean. Follow the finding's
  remediation code in [deep-check.md](deep-check.md), restore damaged
  authoritative records/blobs from a verified backup or supported recovery/
  replay workflow, then rerun the same scope and require
  `status: "passed"`, `complete: true`, `truncated: false`. Deep check never
  repairs state; do not delete records or run GC/retention to silence a
  finding. It is metadata-only by default, never reads secret values, and its
  v1 scope excludes triggers, notifications, quotas, backfills, transactions,
  and worker caches.

## Worker draining and maintenance

Drain an execution host before maintenance or an upgrade so the scheduler
stops placing new work on it while already-placed jobs finish and release
their leases normally. See [worker-draining.md](worker-draining.md) for the
complete API/CLI and scheduler precedence contract.

```sh
sandman host status [--json]
sandman host drain worker-a [--timeout 5m] [--cancel-policy wait|cancel] [--cancel] [--reason maintenance] [--json]
sandman host undrain worker-a [--json]
```

- `host status` shows every registered host plus any dangling drain mark:
  active/draining/drained state, in-flight jobs, active leases with reserved
  GPUs/CPU/memory/disk, and queued/unplaced work matched to drained hosts
  (`waitingOn`). It never includes worker addresses, host paths, or secrets.
- `host drain` stops new placement immediately: drained hosts are excluded
  before cache/score/affinity and before explicit pins; a pin to a drained host
  stays unplaceable (`admin_drained`), never re-routed. Existing in-flight
  leases are untouched; queued work waits and re-places automatically after
  `host undrain`.
- Default drain waits indefinitely for in-flight jobs. `--timeout` with the
  default cancel policy cancels any still-in-flight jobs at the deadline;
  `--cancel-policy wait --timeout` is advisory and reports `timedOut` without
  cancelling; `--cancel` (or `--cancel-policy cancel` without a timeout)
  cancels in-flight jobs immediately. Cancelled jobs settle and release their
  leases through the normal path.
- Drain marks persist under `health/worker-drains.json` and are keyed by worker
  name, so a drained host stays excluded across daemon and worker restarts and
  re-registrations until `host undrain` succeeds. A persistence failure leaves
  the previous state in memory and returns `worker_drain_persistence_failed`
  (500), never a partially applied drain.

## Backup verification and restore

```sh
sandman backup /var/backups/sandman-$(date +%Y%m%d-%H%M%S).tar.gz
sandman backup verify /var/backups/sandman-YYYYMMDD-HHMMSS.tar.gz
```

 Backups are tar.gz streams ending in a versioned `sandman-backup` v1 manifest
 that records captured state roots, excluded roots, and the path, size, and
 SHA-256 of every included regular file. The inventory is generated from the
 central state ownership registry in `internal/stateinventory`; see
 [state-ownership.md](state-ownership.md) for the authoritative per-root table.
 The archive includes the store roots (`repos`, `tags`), `jobs`, `pipelines`,
 `dedup`, `logs`, `spout`, `triggers`, `transactions`, `deliveries`, `journal`,
 `audit`, `recovery`, `health`, `artifacts`, `backfills`, and `metadata` (the
 store's repositories/tags are captured under the store write lock; `.tmp`
 scratch is omitted; delivery `.index`/`.compacted` state is included
 recursively). Rebuildable caches (`indexes`, `replay-dedup`) and the fleet
 snapshot (`registry`) are declared excluded and rebuilt on demand; fleet
 configuration (`peers`) is operator-managed and re-attached if needed.

`backup verify` reads the archive only. It validates the versioned manifest
against every included regular file's path, size, and SHA-256, and fails
nonzero with a diagnostic for a missing or duplicate manifest, unsupported
format/version, an incomplete manifest state inventory, missing, corrupt,
unexpected, or duplicate entries, and truncated tar or gzip streams. A
successful verify prints the archive path,
manifest format/version, entry count, total bytes, and creation time.
Verification never overlays live state.

Restore drill (safe, non-destructive automation):

1. Run `sandman backup restore-drill <archive> --json` and require `status:
   success`, `stateInventoryOk: true`, and an empty `invalidRecords` list.
   This verifies and restores into an isolated temporary directory and
   validates critical records without touching live state.
2. For a retained scheduled archive, use
   `sandman backup restore-drill <state>/backups/<artifact> --json` on the
   daemon host (or copy the archive off-host and run the drill there).
3. If the drill fails, do not restore; inspect the archive and failure
   diagnostics, then take/verify a fresh backup.

Restore procedure:

1. Run `sandman backup verify <archive>` and require exit `0`.
2. Stop the daemon (and workers that may be writing to the daemon state).
3. Extract the verified archive into the state directory, preserving the
   relative layout.
4. Start the daemon and check `sandman check --json` and `sandman doctor`.
   Recovery reconstructs the same state as restarting the original directory
   across publication and transaction crash boundaries.
5. Secrets are excluded from backups by design (`secrets/` and per-job secret
   mounts). Restore secret material from the operator-controlled secret store,
   then verify affected pipelines. Every root's restore behavior is declared
   in [state-ownership.md](state-ownership.md); rollback across a metadata
   migration boundary requires the verified pre-upgrade backup described in
   [upgrade-recovery.md](upgrade-recovery.md).

## Small-team worker-loss and daemon restart/restore exercise

The small-team lab shape is declared in
[`deploy/small-team/lab-fleet.env`](../../deploy/small-team/lab-fleet.env)
(and the three-worker add-capacity shape in
[`deploy/small-team/lab-fleet-add-capacity.env`](../../deploy/small-team/lab-fleet-add-capacity.env))
and described in
[recommended deployments](recommended-deployments.md#small-team-reference-deployment-lab-shape).
Run the offline reference deployment verification before relying on the
procedure on real hosts:

```sh
scripts/small-team-recovery-exercise.sh
# optional: reuse a built binary / skip only the focused Go probes
scripts/small-team-recovery-exercise.sh --bin ./sandman
scripts/small-team-recovery-exercise.sh --skip-go-probe
```

Prerequisites: bash, coreutils, awk, and free loopback TCP ports; Go to build
a temporary binary and run the focused probes unless `--bin`/`SANDMAN_BIN`
supplies a binary and `--skip-go-probe` is passed. No Docker job execution,
network, cluster, root, or live state directory is used, and no secret
material is read. Expected output ends with `small-team-recovery: OK`. The
exercise covers all four scenarios:

1. **Add capacity:** the baseline and add-capacity declarations are validated
   offline with `small-team-lab.sh --check` (2 to 3 workers), the third
   worker unit is rendered into a temporary tree, and the focused capacity
   probe `TestBuildCapacityReportDeterministicAndExplicitMissing` checks the
   report contract. In the live loopback phase, a real `sandman worker`
   (`lab-worker-a`) registers, a second real worker (`lab-worker-b` with the
   declared `gpu,cpu,batch` labels) starts, and `sandman capacity report
   --json` must report `workers.registered` and `workers.live` rising from 1
   to 2 while `sandman host status --json` lists both hosts.
2. **Worker loss:** the focused Go probe
   `TestWorkerLossReleasesLeaseAndRestartHasNoOrphanRunningState` drives a
   lost worker, failed attempt settlement, lease release, and a restarted
   daemon with no orphan running job or retained registry entry. In the live
   phase, the exercise sends `SIGTERM` to `lab-worker-a` and requires
   `host status --json` to drop it while keeping `lab-worker-b`, with
   capacity falling from 2 to 1; stopping the remaining worker drops
   capacity to 0.
3. **Daemon restart:** a tagged repository is written through the API,
   backed up, and the daemon is stopped and restarted on the same state
   directory; the tag and repository must still read back, and the
   in-memory host registry reports zero registered/live workers.
4. **Backup verify, restore, and readback:** `sandman backup verify` and
   `sandman backup restore-drill <archive> --deep --json --target <dir>`
   must report `status: success` and `stateInventoryOk: true`. The daemon
   then starts on the restored directory, serves the tag/repository, reports
   zero registered/live workers, and passes `sandman check --json`.

**Live-lab expectations and limits.** On real hosts, also perform these
checks (they need actual workers/hosts and are intentionally outside the
offline exercise):

- Add a worker by editing the manifest, running
  `scripts/small-team-lab.sh --check` and `--render`, installing the new
  worker unit, starting the worker service, and observing host status and
  the capacity report before touching traffic.
- Kill a worker abruptly (`SIGKILL`) and confirm the affected job attempt
  fails and the host ages out after the 30s heartbeat TTL; the queue then
  re-places on a live compatible worker (or remains explicitly unplaceable).
  Graceful `SIGTERM` deregisters immediately instead.
- Restart the daemon service (`systemctl restart sandman`) and verify stale
  running records are reconciled and `sandman host status --json` / `sandman
  doctor` report the expected fleet; there is no automatic job resume across
  a daemon crash.
- For a restore drill, stop the daemon, extract a verified archive into an
  empty state directory, restore secrets from the operator store (backups
  exclude them), start the daemon, and verify `sandman check --json`, the
  tagged data, and pipeline readiness before switching traffic back.
- Confirm the host firewall on the daemon allows 4242 only from the
  manifest's operator CIDRs and worker hosts, and each worker allows its
  exec port only from the daemon host; never widen these to a whole subnet
  or expose them off-LAN.

The offline exercise proves declaration validation, live add-capacity and
worker-loss visibility on a loopback process backend, orchestration, state
restart/restore, and the deterministic capacity/worker-loss contracts; it
does not measure live heartbeat-TTL timing, container execution on a worker,
real disk/network latency, or failover (none exists). See [backup.md](backup.md),
[worker-draining.md](worker-draining.md), [shutdown.md](shutdown.md), and
[host operations](../../deploy/ops/README.md).

## Storage accounting and retention

```sh
sandman storage
sandman storage --json
sandman retention plan
sandman retention plan --json
sandman retention apply --yes
sandman gc --dry-run [--json]
```

 `storage` reports repository logical/unique/dedup bytes, job scratch, logs,
 metadata, pending deliveries, reclaimable objects/bytes, and filesystem/inode
 capacity, plus read-only attribution (`byRepository` and `byPipeline`) that
 reconciles to the report totals. The additive `dispositions` block reports
 the registered `dispositions` root's aggregate commit/record counts and bytes
 (never file paths or contents); those bytes remain part of `metadataBytes`.
 `reclaimableKnown=false` or
 `capacity.known=false` means unknown, not zero. Retention, GC, and storage
 accounting consume the root ownership, backup inclusion, and eligibility
 declarations in [state-ownership.md](state-ownership.md); see
 [storage-retention.md](storage-retention.md) for the JSON contract.

`retention plan` is read-only. It lists `terminal_jobs_scratch`, `logs`,
`terminal_deliveries`, and `unreferenced_blobs` with retained/remove/protected
counts and bytes. Review the plan before applying; `retention apply` requires
explicit `--yes` on the CLI (and `{"confirm":true}` on the API). Apply protects
active jobs, pending/retryable deliveries, open commits, and referenced blobs:
active jobs block blob GC and are reported under `skipped`. Delivery retention
compacts only terminal records strictly older than `SANDMAN_DELIVERY_RETENTION`
(default `168h`; `0` disables) and never selects pending/delivering records or
records with failed/pending subscriber ledger entries; compacted records become
minimal acknowledgement tombstones under `deliveries/.compacted/`, while
`deliveries/.index/` is a rebuildable pending-work index. Log rotation and
retention are documented in [log-retention.md](log-retention.md).

`sandman gc --dry-run [--json]` emits a read-only reclaim plan with blob and
terminal scratch candidates plus protection reachability (`branchHeads`,
`openCommits`, `recoveryJournals`, `pendingDeliveries`, `commitRecords`,
`tags`). It never deletes files or rewrites indexes; real collection stays
separately gated with `sandman gc --yes`.

Never delete `<state>/journal`, `<state>/recovery`, `<state>/deliveries`
(including `.index` and `.compacted`), transaction journals, trigger ledgers,
or open commits to force space reclamation; use the plan and fix the
underlying condition. See [storage-retention.md](storage-retention.md) for the
full policy and [recovery-indexes.md](recovery-indexes.md) for bounded
recovery state and compaction rules.

## Stale-head conflict recovery

A stale-head 409 means the branch moved while a commit was open. The error
names the concrete working commands for that commit and branch.

```sh
sandman commit inspect <id>   # includes the read-only producer-disposition summary
sandman commit diff <id> --against <branch-or-commit>
sandman commit diff <id> --against <branch-or-commit> --json

# Clean rebase onto the current branch head (atomic; detects concurrent moves)
sandman commit rebase <id> --onto <branch-or-commit> --expect <head> --json
# If conflicts are reported, resolve them in a new commit/flow; unresolved
# paths remain explicit and the failed rebase leaves state unchanged.
sandman commit recover <id> --expect <head> --json   # finish a clean open commit
```

- `commit diff` shows the target, conflicting paths/changes, and resolution
  requirements.
- `commit rebase` preserves commit identity where clean and fails safely on
  conflicts or a concurrent head change; it does not silently overwrite branch
  state.
- `commit recover` is the supported finish path after resolving stale-head
  conflicts; dirty/unresolved states fail with actionable output naming what
  remains unresolved. Do not call internal Reparent or write refs by hand.

Branch retargeting (`POST /api/v1/repos/{repo}/branches/{branch}` with a
`head`) accepts only an existing finished commit; an unfinished target is a
`409` conflict and changes nothing.

## Reading explain output

```sh
sandman explain pipeline <name> [--json]
sandman explain job <id> [--json]
sandman explain commit <id> [--json]
sandman explain worker <name> [--json]
```

- **pipeline:** current state, last success, input watched branch/latest commit
  and readiness, version/spec commit, placement/GPU constraints, eligible vs
  available workers, queued jobs/oldest age, and explicit waiting reasons.
- **job:** immutable input bindings, pipeline version, image/digest, selected
  worker, queue age, blockers, attempts/retries, failure reason, terminal
  outcome, bounded log tail, the additive revision-assessment summary
  (origin, persisted id/hash, classification, `productionEligible`,
  structured reasons/warnings), and the read-only producer-disposition
  summary (`origin`, `ownership`, `completeness`, `state`, `reason`,
  `blockingReasons`, and digest-presence evidence; omitted for non-terminal
  or zero-output jobs). Distinguishes queued, running, failed, succeeded,
  and blocked jobs.
- **commit:** repo, branches, parent, bounded file-change summary,
  open/finished state, publication/delivery/subscriber status (including the
  per-subscriber ledger and retry metadata), downstream jobs, provenance,
  the additive revision-assessment summary (conservative aggregate over
  producer jobs, or `external`/`external_unassessed` for an unproduced
  commit), the read-only producer-disposition summary (`managed`/`manual`,
  `complete`/`partial`/`failed`/`abandoned`/`unknown`, primary reason,
  blocking codes, and subject/digest presence; durable evidence survives job
  deletion), and orphaned/stale warnings. Use it first when a commit is stuck.
  `sandman commit inspect <id>` prints the same disposition summary alongside
  commit metadata. Inspection never mutates disposition or commit records.
  Explain reads authoritative job/commit/delivery records, not replay
  indexes; see [reproduce-replay.md](../guides/reproduce-replay.md) for manifest and
  replay identity.
- **worker:** heartbeat/version, labels, capacity including GPU devices,
  running/queued jobs, recent failures, and unschedulable reasons. Use it to
  distinguish an unavailable worker from a placement mismatch.

All explain commands are bounded (capped scans, logs, and file lists) and
never dump unbounded history. JSON fields are stable for scripting.

 ## Dataset promotion rollback

Dataset branch promotion rollback (`sandman promote rollback`) has its own
operator runbook covering the `none`/`recompute`/`restore` downstream
tradeoffs, recorded consistency evidence, refusal behavior, audit
verification, and failure handling: [rollback-runbook.md](rollback-runbook.md).
It is separate from daemon/worker binary rollback below.

## Metadata upgrade, migration recovery, and rollback

Persisted metadata versions live in `<state>/metadata/versions.json` and are
advanced by the ordered, idempotent migration runner before startup recovery
runs. An interrupted migration resumes on restart from `metadata/migration.json`
and the last committed registry version; do not delete the hint or rewrite
records by hand. State written by a newer release is refused at startup rather
than served partially understood (migration-framework binaries exit nonzero
with an explicit newer-version/unsupported-path diagnostic). All built-in
migrations are idempotent; backfill (schema 1→2) and trigger ledger (legacy
→ v2 plus `.seen.json` merge) migrations rewrite records atomically.
Backup-before-upgrade is mandatory, and rollback requires restoring a verified
pre-upgrade backup when downgrading across migration boundaries (notably
v0.3.9 trigger replay state). The `metadata` root itself is declared in
[state-ownership.md](state-ownership.md). See [migrations.md](migrations.md)
for the registry, step semantics, upgrade procedure, and rollback
constraints, [upgrade-recovery.md](upgrade-recovery.md) for status
diagnostics, interruption recovery, validation commands, and restore
rollback boundaries, and [compatibility.md](../reference/compatibility.md) for the tested
old/new CLI, worker/daemon, state, and backup compatibility matrix.

## Long-running installation lifecycle

### Backup schedules and restore drills

```sh
sandman backup-schedule status --json
sandman backup-schedule set --enabled --interval 24h --retention-count 7 --retention-age 720h --json
sandman backup-schedule run-now --json   # status success, verification passed, artifact name
sandman backup restore-drill <state>/backups/<artifact> --json
# expect: status success, stateInventoryOk true, restoredFiles == fileCount, no invalidRecords
```

`restore-drill` verifies the manifest/checksums, safely extracts into an
isolated empty/temporary directory (never live state), validates critical JSON
records, and emits a structured error envelope on failure. See
[backup.md](backup.md).

### Workspaces, environments, and ownership

The workspace/environment declaration schema, ownership index, adoption and
deletion rules, project bindings, and environment-scoped promotion, quota,
retention, and health behavior are documented in
[workspace-model.md](../concepts/workspace-model.md). Everyday commands:

```sh
sandman workspace validate workspace.yaml --json   # offline strict validation
sandman workspace plan workspace.yaml             # read-only diff
sandman workspace apply workspace.yaml            # idempotent, versioned
sandman workspace list --json                      # versions and ownership counts
sandman workspace show ml-platform --json          # definition + owned resources
sandman workspace owner pipeline transform         # explicit or implicit owner
sandman workspace health ml-platform prod --json   # derived environment health
sandman workspace adopt ml-platform --environment prod \
  --repo raw --from-workspace default --from-environment default
sandman workspace delete ml-platform --detach      # release ownership; never deletes data
```

Operational rules:

- Ownership is exclusive across explicit environments. Resources without an
  explicit owner resolve to the implicit `default/default` scope; the implicit
  `default` workspace cannot be deleted. Resolve ownership with
  `sandman workspace owner` before moving or deleting resources.
- `adopt` and `delete --detach` change ownership metadata only: they never move
  repository data, commits, or branches. `delete` refuses non-empty workspaces
  unless `--detach` is passed, and deletion never removes data implicitly.
- Workspace definitions and `.sandman/workspace.yaml` bindings have no
  endpoint/auth fields and must not carry addresses or credentials; contexts
  remain authoritative for address/auth.
  Keep `workspaces/` in backups (declared in
  [state-ownership.md](state-ownership.md)) and do not hand-edit
  `workspaces/ownership.json`.
- Health output filters to owned resources and excludes other environments'
  resources/secrets/host paths, but that filtering is not an authorization
  boundary. Identity is available only as the bounded, opt-in `rbac` slice
  (local principals, service accounts, hashed tokens, scoped
  workspace/environment/project role bindings, in-memory local/OIDC sessions
  with CSRF/origin checks, OIDC providers/invites/lifecycle, and
  actor-attributed audit) with **partial route authorization**; complete
  route-inventory/REST-MCP-UI-SSE parity, daemon TLS, live external-IdP
  qualification, and physical multi-tenancy remain deferred. `disabled` and
  `legacy-basic` remain single-principal trusted-LAN modes. Do not operate
  workspaces as tenant isolation or expose them to untrusted callers; verify
  the [authentication boundary](authentication.md#authentication-modes-and-project-scoped-roles-optional),
  [feature boundaries](../architecture/feature-boundaries.md#identity-and-access),
  and [threat-model](../concepts/sandman-threat-model.md) deferral conditions.

### Quotas

```sh
sandman quotas status --json            # config, fleet/project/pipeline usage, active/waiting jobs, diagnostics
sandman quotas set --file quotas.json --json
```

Config is durable under `quotas/`; critical limits refuse jobs with structured
`quota` evidence (`reason` starts `quota_exceeded:`), queue-mode jobs wait and
resume when capacity releases. See [quotas.md](quotas.md).

### Disk pressure

```sh
sandman disk-pressure status --json     # state normal|warning|critical|unknown, storage, pausedAdmissions, lastReclaim
sandman disk-pressure set --file diskpressure.json --json
sandman disk-pressure reclaim --json    # trigger safe retention/GC reclaim and return status
```

Warning triggers safe reclaim (if `reclaimMode: auto`); critical pauses new
admissions with job `diskPressure` evidence; hysteresis resumes only at/below
`resumePercent`. Reclaim uses safe retention/GC and never deletes protected
state. See [disk-pressure.md](disk-pressure.md).

### Capacity report, history, and diagnosis

```sh
sandman capacity report --json          # current snapshot + projections + diagnosis
sandman capacity report                 # human summary (unknown/stale/truncated/policy labels)
sandman capacity config --json          # effective history/forecast/scheduling config
sandman capacity set --file capacity.json --json   # strict full config write
sandman capacity sample --json          # manual sample (requires history.enabled=true)
sandman capacity history --json         # bounded history query (--since/--until/--scope/--limit)
sandman capacity history --scope pipeline/web --since 1h --json
```

Deterministic snapshot report with `usage`, `queue`, `disk`, `cache`, `gpu`,
`workers`, `quota`, `forecasts`, `warnings`, and explicit `missing` entries
(including `trend.history` when no historical samples exist), plus additive
history status, forecast projections (`estimate: "estimated"` from
`measurement: "measured"` samples, or explicit `unknown`), and bounded
diagnosis findings with measured evidence, missing items, advisory actions,
and truncation. History is opt-in, bounded, disabled by default, and lives
under the declared `capacity/` state root; backups/restore/reset/GC follow
[state-ownership.md](state-ownership.md). Predictive
`placement-policy-v2` and the locality-aware `placement-policy-v3` transfer
cost model are explicit opt-ins via `capacity set`; v1 remains the default
and stored decisions stay explainable via
`sandman explain placement <job-id>`. v3 locality plans are labeled `modeled`
with a non-observation caveat; see
[capacity-planning.md](capacity-planning.md) and
[worker-placement.md](worker-placement.md).

### Notifications

```sh
sandman notifications status --json
sandman notifications set --file notifications.json --json
sandman notifications test --event job.failure --reason "manual test" --json
```

Deliveries are durable with bounded retry/backoff, event deduplication, and
secret redaction; dead deliveries stop retrying and appear in status/metrics.
See [notifications.md](../reference/notifications.md).

### Execution deadlines

Pipelines set `transform.jobTimeout`. Expired jobs settle deterministically as
`killed` with `timedOut: true`, structured `timeout` evidence on the job and
manifest, empty output, and released leases/quotas. Inspect with
`sandman job inspect <id> --json` or `sandman explain job <id>`; see
[deadlines.md](../reference/deadlines.md).

### Worker draining and rolling upgrades

```sh
sandman host status --json
sandman host drain <node> --timeout 5m --cancel-policy wait --wait --json
sandman host undrain <node> --json
scripts/rollout-worker.sh <version> --yes --skip-push   # or build/push
bash scripts/rolling-upgrade-smoke.sh                  # stub-command smoke proof
```

Rolling upgrades validate both release pins, apply the hook, wait for the hook
to serve the target pin, then drain, delete one pod, wait Ready/new image, and
undrain per worker before final version verification. See
[worker-draining.md](worker-draining.md), [rolling-upgrades.md](rolling-upgrades.md),
and the [stub drill report](../contributing/rollout-rollback-drill.md).

### Graceful shutdown

```sh
# Sandman daemon flags
sandman daemon -shutdown-policy drain -shutdown-timeout 30s
sandman shutdown-status --json   # state running|draining|stopped, acceptingWork, inFlightJobs
# Sandman worker flag
sandman worker -shutdown-grace 30s
```

Daemon shutdown rejects new mutations (`503`), drains or cancels in-flight jobs
per policy, releases leases/quota/gates, and exposes status; worker shutdown
rejects new exec/service work (`503` draining JSON), waits for in-flight work
or kills stragglers after grace, and deregisters the host. See
[shutdown.md](shutdown.md).

### Lifecycle observability

`GET /api/v1/health` exposes lifecycle fields (`diskPressureState`,
`admissionsPaused`, quota/notification counts, drained hosts, backup schedule,
shutdown state) and alerts (`disk_pressure_admissions_paused`, `quota_waiting`,
`notification_delivery_failing`, `backup_schedule_failing`, `daemon_shutdown`).
Metrics are listed in [metrics.md](metrics.md) and alert procedures in
[runbook-alerts.md](runbook-alerts.md). Dashboard Attention consumes the same
alerts.

## Safety rules

- Never delete recovery journals, transaction journals, delivery records
  (including compacted tombstones), trigger ledgers, or open commit records to
  silence an alert. Derived indexes/checkpoints rebuild, but their deletion
  only adds recovery cost; unresolved authoritative work must be reconciled.
- Do not edit branch refs or commit records by hand; use the supported
  stale-head rebase/recover workflow and finished-only retarget API.
- Do not run destructive GC or `retention apply` without reviewing
  `retention plan` and verifying a recent backup.
- Use `backup verify` before any restore; verification does not modify live
  state. A restore is an offline procedure into a stopped daemon's state
  directory, not a live overlay. Run `backup restore-drill --deep` before
  relying on an archive or upgrading across a migration boundary; semantic
  verification and deep check refuse dangling references rather than accepting
  a merely checksum-valid archive.
- Leave managed output commits and protected quality evidence in place:
  `abandoned`, `retained`, and `discarded` managed commits
  (`managedJobId`) are non-destructive evidence protected under
  retention/GC and excluded from orphan-failure alerts. Missing, wrong-revision,
  or tampered quality evidence (`jobs/.quality-evidence/` mirror, embedded
  report, job contract) must not be "fixed" by deleting job records or running
  GC; restore from backup or remediate through supported workflows. Promotion
  overrides (`--override-actor`/`--override-reason`) are exceptional, audited,
  request/plan-hash-pinned, and never a substitute for required evidence.
- Resumable upload sessions are keyed by a durable completion operation id in
  the commit operation; after a lost complete response or persistence `500`,
  inspect the same session (`completionState`/`completionOpId`) and retry
  `POST .../complete` rather than creating a new session or re-uploading
  chunks ([streaming-transfer.md](../contributing/streaming-transfer.md)). Deadline/cancel
  `killed` settlements with timeout evidence take deterministic precedence and
  must not be retried as quality/partial-output publications
  ([deadlines.md](../reference/deadlines.md)).
- Keep secrets out of command lines/logs; backups exclude the secret store and
  per-job secret mounts, and the health/explain/storage/retention surfaces
  redact secret values and host paths. Restore secrets separately after a
  restore. Every state root's owner, authority, recovery, and lifecycle
  behavior is declared in [state-ownership.md](state-ownership.md); do not add
  a durable state directory without a registry declaration (the CI guard test
  fails otherwise).

 ### Qualification and evidence references

Release and operator qualification evidence is layered:

- Deterministic release gates and qualification-level policy:
  [`release-qualification.md`](../contributing/release-qualification.md).
- L1-L6 feature levels, registry, and generated matrix:
  [`qualification-levels.md`](../contributing/qualification-levels.md),
  [`qualification-matrix.md`](../contributing/qualification-matrix.md).
- Operator workflow metrics and clean-environment qualification:
  [`operator-experience-metrics.md`](../contributing/operator-experience-metrics.md),
  [`clean-environment-qualification.md`](../contributing/clean-environment-qualification.md).
- Recorded daemon/CLI, sustained-workload, upgrade/rollback, and disaster-
  recovery evidence with timings/caveats:
  [`qualification-evidence.md`](../contributing/qualification-evidence.md).
- Released-binary compatibility evidence:
  [`compatibility-binary-matrix.md`](../contributing/compatibility-binary-matrix.md).
- Logical consistency verification: [`deep-check.md`](deep-check.md).
- Dataset promotion rollback procedures: [`rollback-runbook.md`](rollback-runbook.md).

Update the registry/matrix and feature docs when evidence changes; do not
promote levels from a passing local check alone.

### Historical-execution audit evidence (archived)

Current operator procedures live in this runbook and the active runbooks; approval
roles are in [operations.md](operations.md#owners-and-approvals). The
point-in-time acceptance checklist, verification evidence (fixtures,
benchmarks, compatibility matrix, and explicit limitations), scope/provenance,
and deferrals are preserved as frozen historical records in the archived
[acceptance record](../audits/archive/third/acceptance.md),
[verification record](../audits/archive/third/verification-evidence.md), and
[scope and deferrals record](../audits/archive/third/scope-and-deferrals.md).

### Promotion, quality, and recovery audit evidence (archived)

Runtime guarantees are stated in
[correctness-invariants.md](../architecture/correctness-invariants.md#12-promotion-and-quality-evidence);
permanent promotion, quality, and recovery fixtures are mapped in
[promotion-quality-recovery-fixtures.md](../contributing/promotion-quality-recovery-fixtures.md).
The point-in-time operator acceptance checklist, verification evidence,
scope/provenance, deferrals, and bounded gate recheck for promotion eligibility
and durable quality evidence, backup consistency, quality outcomes and managed
commit disposition, resumable upload completion recovery, deadline precedence,
deep consistency check, and the historical design-contract deferrals are
preserved as frozen historical records in the archived
[acceptance record](../audits/archive/fourth/acceptance.md),
[verification record](../audits/archive/fourth/verification-evidence.md),
[scope and deferrals record](../audits/archive/fourth/scope-and-deferrals.md), and
[gate recheck](../audits/archive/fourth/recheck-2026-12-21.md). Their historical
finding identifiers were reused with different meanings; see the
[archive provenance note](../audits/archive/README.md#historical-finding-identifier-provenance).
Do not use archived identifiers as current status, requirements, or runtime pass
claims; current guarantees and limitations are in the active docs above.
