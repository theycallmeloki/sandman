# Operational alert runbook

Every alert surfaced by `GET /api/v1/health` (`alerts[]`) and
`GET /api/v1/metrics` (`sandman_alert_status`) maps to a section below.
The same health snapshot feeds `sandman doctor --json`, `sandman check
--json`, and the dashboard's Attention view.

## Alert state model

- **healthy** (`sandman_alert_status` = 0): indicator observed and within
  threshold.
- **warning** (1): look now; service is still operating.
- **critical** (2): operator action required.
- **unknown** (3): the indicator could not be observed (for example a
  filesystem with no readable inode table, or no backup ever recorded).
  Unknown is never rendered as healthy and never fabricates a zero.

Each alert carries `code`, `title`, `status`, `severity`, `reason`,
`owner`, and `runbook` (a link/anchor into this file). Metric labels are
static metadata only (alert code, owner, runbook); reasons stay in the
health JSON and contain counts, names, and timestamps only — no secret
values, credentials, or host-private paths.

Legacy `issues[]` codes remain for compatibility: `pending_deliveries`,
`interrupted_transactions`, `orphaned_commits`, `stale_open_commits`,
`metadata_write_failures`, `unavailable_workers`, `stale_backup`,
`reclaimable_storage`, `storage_pressure`, plus `failed_chain`,
`queue_age`, and `inode_pressure`.

Thresholds are defined in `alerts.go` / `health.go`:
queue warning 5m / critical 30m; backup warning 7d / critical 30d;
disk and inode warning 85% / critical 95%.

---

## daemon-down

**Alert code:** `daemon_down` (owned by `platform-on-call`)

**Symptom.** The daemon cannot alert on its own death, so this is an
external liveness/scrape alert. Fire when `GET /api/v1/metrics` is
unreachable, when `sandman_daemon_up` is absent from a scrape, or when it
is 0. Inside a healthy daemon the health report shows `daemon_down` as
`healthy` with `sandman_daemon_up 1`; if the health snapshot cannot be
built, `/metrics` reports `sandman_health_report_ok 0` and all alert
statuses as `unknown` (3).

**Check.**
1. From the monitoring host: `curl -fsS https://<daemon>:<port>/api/v1/metrics | grep sandman_daemon_up`.
2. Check the daemon process/service (`systemctl status sandmand` or the
   container/pod state) and its logs for crashes or OOM kills.
3. Check the port/listener and firewall/auth configuration (Basic Auth
   credentials and `SANDMAN_WORKER_TOKEN` must match the scraper).
4. Check disk/inode pressure on the state filesystem (`df -h`, `df -i`)
   in case the daemon cannot write state.

**Remediation.**
- Start or restart the daemon service; confirm `/api/v1/health` returns
  `healthy`/`degraded` and `/api/v1/metrics` returns `sandman_daemon_up 1`.
- If restarts loop, read the crash log, free space/inodes if full, and
  verify state directory permissions.
- Do not delete state to make it start; use `sandman doctor` and the
  recovery runbook once reachable.

**Escalation.** `platform-on-call`; escalate to the service owner if the
daemon cannot be restarted within the on-call SLA or state corruption is
suspected.

---

## worker-lease-stale

**Alert code:** `worker_lease_stale` (owned by `fleet-on-call`)

**Symptom.** One or more registered execution workers missed their
heartbeat lease (warning when other live workers remain, critical when no
live workers remain). `sandman_workers_unavailable` is non-zero.
Workers re-register on heartbeat; a vanished worker is dropped from
scheduling after its TTL.

**Check.**
1. `GET /api/v1/health` / `sandman doctor`: compare `hosts.registered`,
   `hosts.live`, `hosts.unavailable`, and `unavailableWorkers`.
2. `GET /api/v1/hosts`: identify which registered worker names have a
   stale `seen` timestamp (do not put addresses in tickets or dashboards).
3. On the worker host: check the worker process/container, network path
   to the control-plane port, worker token/auth, and clock skew.
4. Check whether pending jobs requiring that worker's placement label or
   GPU capacity are queued/crashed.

**Remediation.**
- Restart the worker service and confirm a fresh heartbeat appears in
  `GET /api/v1/hosts`.
- Fix connectivity, credentials, or clock skew if the worker is running
  but not heartbeating.
- If the worker is intentionally retired, deregister it
  (`DELETE /api/v1/hosts/{name}`) so it stops raising the alert.
- Re-run/trigger affected pipelines after capacity returns.

**Escalation.** `fleet-on-call`; escalate to network/infra on-call if
multiple workers lose connectivity, or to the pipeline owner if placement
requirements keep work unschedulable.

---

## queue-age

**Alert code:** `queue_age` (owned by `platform-on-call`)

**Symptom.** A job has waited in the queue for its pipeline slot longer
than 5 minutes (warning) or 30 minutes (critical). The indicator is
derived from the daemon's live active-job registry, not a scan of job
history (`sandman_queued_jobs`, `sandman_queue_oldest_age_seconds`,
`sandman_queue_known`).

**Check.**
1. `GET /api/v1/health`: inspect `queue.queued`,
   `queue.oldestAgeSeconds`, and alert `reason` for the oldest wait.
2. Identify the queued job/pipeline via `GET /api/v1/jobs?state=queued`
   and `GET /api/v1/explain/pipeline/{name}` (blockers include a running
   predecessor, placement/GPU unavailability, or a stopped/failed
   pipeline).
3. Check whether the pipeline's running job is hung (long-running
   transform, missing container/log progress) or whether all workers with
   the required placement label are down.
4. Check `sandman_workers_live` and the `worker_lease_stale` alert.

**Remediation.**
- If a predecessor job is wedged, cancel it (`POST
  /api/v1/jobs/{id}/cancel`) so the queue advances; inspect its logs first.
- If work is unschedulable, restore a matching worker or update the
  pipeline placement requirement.
- If the pipeline is stopped/failed/crashed, repair or restart it; a
  failed chain must be cleared before queued work can run.
- If queue depth is routine load, confirm capacity/parallelism and tune
  the pipeline rather than suppressing the alert.

**Escalation.** `platform-on-call`; escalate to `pipeline-on-call` when
the blocking job belongs to an owned pipeline, or `fleet-on-call` when
placement capacity is the cause.

---

## failed-chain

**Alert code:** `failed_chain` (owned by `pipeline-on-call`)

**Symptom.** One or more pipelines are in `failure` or `crashed` state
(warning for a single failed pipeline, critical for multiple failures or
any crashed pipeline). Failure propagates downstream through empty output
commits, so one upstream failure can mark a whole chain failed. The
pipeline names are in `pipelines.failing` and the alert `reason`;
`sandman_failed_chains` reports the count.

**Check.**
1. `GET /api/v1/health` / `sandman doctor --json`: read
   `pipelines.failing`, `pipelines.failed`, `pipelines.crashed`, and the
   alert reason.
2. `GET /api/v1/explain/pipeline/{name}` for each failing pipeline:
   distinguish the root failure (job reason, transform error, egress
   failure, missing input/context pack) from propagated downstream
   failures.
3. `GET /api/v1/jobs?pipeline={name}` and inspect the failed job's logs
   and reason.
4. Check `failed_metadata_writes` and recovery issues in the same health
   report; a persistence failure may have marked the pipeline failed.

**Remediation.**
- Fix the root cause (transform code/image, input data, context-pack
  requirement, egress destination, or missing repository).
- For a crashed pipeline caused by missing placement/GPU capacity,
  restore a capable worker; pending work re-places automatically.
- Once fixed, trigger a fresh run of the root pipeline
  (`POST /api/v1/pipelines/{name}/run` or a new input commit) so
  downstream stages receive a new successful revision.
- For a structural failure (missing output repo), repair the repo or
  recreate the pipeline as directed by the error.

**Escalation.** `pipeline-on-call`; escalate to `platform-on-call` for
persistence/recovery failures, and to `fleet-on-call` for placement
outages.

---

## backup-age

**Alert code:** `backup_age` (owned by `data-on-call`)

**Symptom.** No successful backup has been recorded (`unknown`), or the
last successful backup is older than 7 days (warning) or 30 days
(critical). `GET /api/v1/backup` records the timestamp only after the
archive, manifest, and gzip trailer are written successfully.
`sandman_backup_known`, `sandman_backup_age_seconds`, and
`sandman_backup_last_success_timestamp_seconds` expose the state.

**Check.**
1. Confirm whether backups are scheduled by an external timer/cron/job
   hitting `GET /api/v1/backup` and storing the archive off-host. A
   never-recorded backup (`unknown`) usually means the schedule was never
   configured or has not run since the state directory was created.
2. Check the backup job's logs and destination capacity/quota.
3. Verify auth (`SANDMAN_AUTH_USER`/`SANDMAN_AUTH_PASSWORD`) and network
   reachability from the backup runner.
4. Verify the archive with the backup verifier/manifest before trusting
   it; backups exclude secret material, so secrets must be recovered from
   their separate operator-controlled store after a restore.

**Remediation.**
- Run a backup now: `GET /api/v1/backup` (stream to an off-host
  destination), then confirm `lastSuccessfulBackup` advances and the
  alert returns to healthy.
- Fix the schedule, credentials, or destination space if the archive
  failed.
- If the daemon has been down, restore liveness first; backup
  timestamps live under `<state>/health/state.json` and are included in
  backups.

**Escalation.** `data-on-call`; escalate to `platform-on-call` for daemon
or storage failures blocking backup, and to the security/incident owner
if the only recent backup is corrupt or secret recovery is needed.

---

## disk-pressure

**Alert code:** `storage_pressure` (owned by `storage-on-call`)

**Symptom.** The state filesystem holding durable control-plane data is
at least 85% used (warning) or 95% used (critical).
`sandman_storage_known` is 0 when capacity could not be read; the alert
is then `unknown`, not healthy. `sandman_storage_used_percent` reports the
figure.

**Check.**
1. `GET /api/v1/health`: read `storage.known`, `storage.usedPercent`,
   `storage.freeBytes`, `storage.totalBytes`, and the alert reason.
2. On the daemon host check the state filesystem with `df -h <state>`
   and identify large trees (`du -sh <state>/*`): jobs, logs, artifacts,
   repos/objects, and recovery/log directories.
3. Check whether garbage collection is blocked by running jobs or large
   reclaimable object sets (`reclaimableStorage`).
4. Verify the daemon can still write metadata; any
   `metadata_write_failures` issue is critical.

**Remediation.**
- Free space safely: run `POST /api/v1/gc` when no jobs are running to
  reclaim unreferenced blobs; confirm retention sweeps are configured and
  functioning (job logs/scratch can be pruned, durable records retained).
- Expand the state volume or move state to a larger filesystem if growth
  is legitimate, using the backup/restore procedure.
- Never delete job/pipeline/commit records directly to reclaim space;
  prefer retention/GC and expand capacity.
- If `storage.known` is false, investigate filesystem mount/access before
  assuming capacity is fine.

**Escalation.** `storage-on-call`; escalate to `platform-on-call` if
writes are failing or the daemon is unhealthy, and to infrastructure for
volume expansion.

---

## inode-pressure

**Alert code:** `inode_pressure` (owned by `storage-on-call`)

**Symptom.** The state filesystem inode usage is at least 85% (warning) or
95% (critical). Job/view directories can consume many inodes even when
byte usage looks small. `sandman_inodes_known` is 0 when the filesystem
does not expose inode accounting; the alert is then `unknown`, not
healthy. `sandman_inodes_used_percent` reports the figure.

**Check.**
1. `GET /api/v1/health`: read `storage.inodesKnown`,
   `storage.usedInodePercent`, `storage.freeInodes`,
   `storage.totalInodes`, and the alert reason.
2. On the daemon host check `df -i <state>` and find inode-heavy trees
   (many small job/view/datum/tmp directories).
3. Check retention settings (`jobViewRetention`, `jobRetention`) and
   whether terminal job view directories are being pruned.
4. Check for runaway job/retry loops creating many directories, and for
   `metadata_write_failures` (ENOSPC-inode failures).

**Remediation.**
- Reclaim inodes by pruning terminal job view/datum/tmp trees through the
  retention sweep (configure retention if zero/unbounded), and run
  `POST /api/v1/gc` where applicable; durable job records, logs, and
  commits are not removed by view-retention pruning.
- Expand the filesystem/inode table or move state to a filesystem with
  sufficient inodes.
- Stop any runaway pipeline/retry storm before pruning.
- If inode accounting is unavailable (`unknown`), inspect the mount and
  filesystem type; do not treat absence of the metric as zero usage.

**Escalation.** `storage-on-call`; escalate to `platform-on-call` for
write failures/daemon outage and to infrastructure for volume/inode-table
expansion.
