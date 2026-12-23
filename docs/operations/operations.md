# Operations

This page is the narrative operator view of Sandman's plain-file state,
backup/restore, health, retention, garbage collection, and recovery
diagnostics. The authoritative per-root ownership, backup, retention, GC,
and schema contract is [state-ownership.md](state-ownership.md). Runbooks
and alert actions are in [runbook-operations.md](runbook-operations.md) and
[runbook-alerts.md](runbook-alerts.md); scheduled backups are in
[backup.md](backup.md). The generated
[documentation catalogue](../reference/documentation-catalogue.md) indexes
all active operator and reference pages.

## State is plain files

Under the state dir (`/var/lib/sandman` on Linux,
`~/Library/Application Support/sandman` on macOS, or whatever
`-state`/`$SANDMAN_STATE` names), cat it:

```
repos/<repo>/refs/<branch>       one-line commit ids
repos/<repo>/commits/<id>.json   revision records
repos/<repo>/.objects/<sha>/…    file content, content-addressed (dedup)
repos/spec/…                     internal repo: one spec commit per pipeline definition
pipelines/<name>.json            pipeline records (current version)
pipelines/versions/<name>/<v>.json  immutable version history (ancestry)
jobs/<id>/job.json               job records (+ in/ and out/ scratch dirs)
logs/<jobid>.jsonl               captured container output, timestamped lines
transactions/<id>/000000.json    staged transaction operations, in order
```

Every top-level state entry's owner, authority, backup/restore, retention,
reset, GC protection, consistency checks, diagnostics, and schema/upgrade
contract is declared in [state-ownership.md](state-ownership.md).

Data-plane CLI verbs default to the local daemon (`-addr`, or
`$SANDMAN_ADDR`); a remote control plane is one flag away:
`sandman -addr 10.0.0.5:4242 pipeline list`.

## Backup and restore

- `GET /api/v1/backup`: control-plane state as a tar.gz with a versioned
  manifest, holding repos, tags, pipelines, jobs, dedup, logs, spout
  markers, transactions, triggers, deliveries, operation journal, recovery
  and health state, audit, artifacts, backfills, metadata schema state, and
  tombstones; the complete inventory, exclusions, and per-root ownership are
  declared in [state-ownership.md](state-ownership.md). Verify with
  `sandman backup verify` before restore. **Secret material is excluded**:
  the secret store (`secrets/`) and the per-job mounted secret copies
  (`jobs/<id>/secrets/`) are never archived, so a backup cannot leak
  plaintext values. The store part is captured under the store's write
  lock (the single-writer's buffer), so the archive is a consistent
  point-in-time state (a captured ref always has its commit in the same
  archive). After a restore, recreate the secrets (bindings in pipeline
  specs and job records name secrets only, never their values).
- `sandman backup [dest]`: same, from the CLI.
- Restore: stop the daemon, verify the archive, extract into the state dir,
  start.
- Scheduled backups, verification, bounded local retention, and status are
  covered in [backup.md](backup.md). Shared-mirror configuration and the
  resumable migration journal are also documented there.

## Reset and garbage collection

- `POST /api/v1/reset?yes=1` / `sandman reset --yes`: destroy every repo,
  pipeline, job, secret, tag, spout marker, and trigger ledger; the
  internal `spec` repo is recreated empty and the fleet keeps running.
  Refuses without `yes=1`, is idempotent, and refuses to run on corrupted
  metadata.
- **Garbage collection**: `POST /api/v1/gc` (`CollectGarbage`) reclaims
  durable blobs no longer referenced by any commit tree, tag, or spec
  record; it refuses while a job is running, and it never touches
  reachable data (automatic collection defaults off). Stopping a pipeline
  ends its in-flight work, so collection can proceed. Storage accounting,
  dry-run plans, and retention policy are in
  [storage-retention.md](storage-retention.md) and
  [disk-pressure.md](disk-pressure.md).

## Consistency and health

- `POST /api/v1/check` / `sandman check`: a consistency check (the fsck
  analog) over the control-plane state. Deep check behavior is in
  [deep-check.md](deep-check.md).
- **Operational health**: `GET /api/v1/health` (client `Health()`),
  `sandman check [--json]`, `sandman doctor [--json] [--fail-on-critical]`,
  and the dashboard's Attention view all read the same snapshot. The
  snapshot's stable JSON (`schemaVersion: 1`) reports `status`
  (`healthy|degraded|critical`), `daemon`, `hosts`, `pipelines`,
  `pendingDeliveries` (`pendingCommitDeliveries` + `pendingTriggerDeliveries`),
  `oldestUndeliveredRevision`, `interruptedTransactions` (+ IDs),
  `orphanedCommits`, `staleOpenCommits` (+ `oldestOpenCommit`),
  `unavailableWorkers`, `failedMetadataWrites`,
  `lastSuccessfulBackup` (+ age seconds), `reclaimableStorage`,
  `storage` capacity, and `issues`. Indicators come from existing
  delivery/transaction/repo metadata and small durable counters under
  `<state>/health/state.json`, never from a full job-history scan; an
  unreadable daemon or health endpoint is reported as unavailable/unknown,
  not as a zero healthy report. `staleOpenCommitAge` is 24h; a backup older
  than 7d or more than 64 MiB reclaimable raises a warning; filesystem usage
  at 85%/95% raises warning/critical storage pressure. `sandman doctor
  --fail-on-critical` exits `2` when `status` is `critical` (after printing
  the report/JSON), and the health surface contains names, counts,
  timestamps, and sizes only, never secret values or free-form failure
  text.

## Owners and approvals

Owner roles use the role names from [runbook-alerts.md](runbook-alerts.md) and
the release/security docs; personal names and approval dates are recorded in
the release change ticket, not in this repository.

| Area | Responsible owner role | Approval / review required | Evidence to attach |
| --- | --- | --- | --- |
| Overall release acceptance | Release owner | Final sign-off after every checklist item is PASS or explicitly DEFERRED | Completed checklist, release-qualification result |
| Replay safety and historical execution isolation | Data or pipeline owner + `platform-on-call` | Review transform external-write safety and historical side-effect policy before execution | Replay/backfill JSON results, `sandman explain job <id> --json`, before/after live branch and egress checks |
| Deployment recovery | `platform-on-call` + project owner | Confirm idempotent retry/discovery and that an ambiguous outcome never deletes a repository | `sandman apply --json` retry output, deployment/transaction outcome |
| Backup and restore | `data-on-call` + `storage-on-call` | Verify archive and restore drill; confirm off-host copy and secrets restore plan | `backup verify` output, `backup restore-drill --json`, schedule status |
| Promotion eligibility, audited override, and quality evidence | Data owner + pipeline owner | Approve validation policy and any exceptional `override` actor/reason; confirm protected evidence is not tampered | Promotion plan/apply/inspect JSON, audit manifest, `explain job --json` quality evidence |
| Backup consistency, semantic verification, and deep restore drill | `data-on-call` + `storage-on-call` | Verify archive/schedule configuration, off-host copy, and deep drill result | `backup verify`, `backup restore-drill --deep --json`, `backup-schedule status --json` |
| Quality outcomes, zero-datum, partial publication, and managed commits | Data owner + pipeline owner | Approve quality/quarantine/partial-output policy and retention handling of retained evidence | `validate`, `job inspect`/`explain job`, commit lifecycle, `doctor --json` |
| Resumable upload completion recovery | `platform-on-call` + storage owner | Confirm sessions are inspected/retried, not recreated, with no duplicate commit operations | Upload status/complete JSON, `commit inspect` op list, content readback |
| Deadline and cancellation precedence | `platform-on-call` + pipeline owner | Approve `jobTimeout`/custom-check timeouts and release of resources | `job inspect --json` timeout evidence, `explain job --json`, health/doctor |
| Deep semantic consistency check | `platform-on-call` + storage owner | Review findings/remediation codes and preserve authoritative state | `check --deep --json`, scoped repo/job outputs, `restore-drill --deep` |
| Draining and rolling upgrades | `fleet-on-call` + `platform-on-call` | Approve drain policy/timeout and rollout/rollback window | `host status/drain` JSON, rollout logs, [rollout-rollback-drill.md](../contributing/rollout-rollback-drill.md) |
| Capacity, quotas, disk pressure, notifications, deadlines, and shutdown | `storage-on-call` + `platform-on-call` | Approve thresholds, admission modes, notification integrations, and shutdown policy | `capacity report`, `quotas status`, `disk-pressure status`, `notifications status`, `shutdown-status` JSON |
| Security and secret-handling boundaries | Security reviewer/owner | Confirm the seven deferral conditions still hold or record a gap before production data; confirm deep check, backups, and upload/handoff surfaces never emit secrets | Review against [sandman-threat-model.md](../concepts/sandman-threat-model.md) |

Approval record in the release ticket should state, for each role: role,
reviewer, date, decision (`approved` / `approved with limitations` /
`rejected`), and evidence link.

## Operations runbooks and references

- [runbook-operations.md](runbook-operations.md) covers doctor/check, backup
  verify/restore, storage/retention dry-runs, stale-head recovery, and
  explain workflows.
- [runbook-alerts.md](runbook-alerts.md) maps every alert to an action.
- [reference-document-intelligence-runbook.md](reference-document-intelligence-runbook.md)
  is the end-to-end operator walkthrough for the checked-in
  document-intelligence reference application under
  `examples/document-intelligence/`.
- [metrics.md](metrics.md) documents Prometheus recovery/delivery gauges.
- [recovery-indexes.md](recovery-indexes.md) documents A10 indexes and
  compaction.
- [job-compare.md](../guides/job-compare.md) and [backfill.md](../guides/backfill.md) document
  comparison and historical backfill.
- [workflows.md](../guides/workflows.md) collects copy-pasteable end-to-end examples
  for manifests, replay, artifacts, projects, watch, and backfill.
- [json-contracts.md](../reference/json-contracts.md) defines shared JSON output
  conventions, schema versions, error envelopes, exit codes, and redaction
  rules.
- [dataset-exploration.md](../guides/dataset-exploration.md) documents dataset page
  usage, preview and profiling bounds, promotion/rollback actions, and
  accessibility behavior.
- [dataset-contracts.md](../guides/dataset-contracts.md) documents versioned dataset
  contracts, compatibility, expectations, drift reports, quality
  integration, and the checked-in contract/drift fixtures.
- [workspace-model.md](../concepts/workspace-model.md) documents workspace/environment
  declarations, ownership, project bindings, and the identity/RBAC/
  multi-tenancy boundary (including the opt-in `rbac` slice and its
  explicit gaps; see [feature-boundaries.md](../architecture/feature-boundaries.md)).

## Explain and recovery

`sandman explain pipeline|job|commit|worker <ref> [--json]` and
`GET /api/v1/explain/{pipeline,job,commit,worker}/...` expose bounded
readiness, placement, provenance, delivery, and conflict diagnostics
without scanning full job history or dumping unbounded logs. `sandman
commit diff|rebase|recover` (`GET /api/v1/commits/{id}/diff`,
`POST /api/v1/commits/{id}/rebase`, `POST /api/v1/commits/{id}/recover`)
report conflicting paths, preserve commit identity on clean rebase, and
fail safely with exact next commands on stale heads or unresolved
conflicts.

## Job scratch retention

A terminal job's `in`, `out`, `view`, `datum`, and `tmp` trees are scratch,
not data; the output commit is authoritative. The daemon keeps `in`/`out`
for `-job-retention` (default `168h`; `0` disables) and the inode-heavy
`view`/`datum`/`tmp` for `-job-view-retention` (default `6h`; `0` disables),
sweeping hourly and at startup. `job.json`, logs, output commits, tags,
provenance, and captured job artifacts (`<state>/artifacts/`) survive every
sweep. Run one on demand with `sandman job prune [--older-than 168h]
[--dry-run]` (`POST /api/v1/jobs/prune`).

This matters when the state filesystem fills its *inodes* while block space
remains, a common long-lived-fabric failure. A reboot does not help.
Resizing ext4 adds inodes only in proportion to the new block groups; the
inode-to-block ratio is fixed at `mkfs`, so a tiny-file workload can still
exhaust them. Pruning scratch, or moving the state to a filesystem with a
denser inode budget (XFS allocates inodes dynamically), is the reliable
fix. See also [disk-pressure.md](disk-pressure.md) and
[storage-retention.md](storage-retention.md).
