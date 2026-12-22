# Operational health metrics

`GET /api/v1/metrics` is the daemon's Prometheus text endpoint. Existing API,
file, job-list, fleet, and alert series remain compatible. This document lists
the recovery and delivery health gauges derived from the same
`HealthReport` used by `sandman check --json`, `sandman doctor --json`, and
the dashboard.

## Recovery and delivery gauges

| Metric | Meaning |
|---|---|
| `sandman_daemon_up` | `1` while the daemon serves metrics; external liveness should alert when scrapes disappear or this is `0`. |
| `sandman_health_report_ok` | `1` when the health snapshot was built; `0` when collection failed. Unknown is never reported as healthy zeroes. |
| `sandman_health_status` | `0` healthy, `1` degraded, `2` critical. |
| `sandman_pending_deliveries` | Total pending commit + trigger deliveries. |
| `sandman_pending_commit_deliveries` | Pending commit deliveries. |
| `sandman_pending_trigger_deliveries` | Pending trigger deliveries. |
| `sandman_oldest_undelivered_age_seconds` | Age in seconds of the oldest pending commit/trigger revision; `0` when none. |
| `sandman_interrupted_transactions` | Transaction directories with unfinished recovery state. |
| `sandman_orphaned_commits` | Orphaned commits from the latest recovery report. |
| `sandman_stale_open_commits` | Open commits older than the stale threshold (24h). |
| `sandman_failed_metadata_writes` | Durable count of failed authoritative metadata writes. |
| `sandman_last_metadata_write_failure_timestamp_seconds` | Unix timestamp of the last failed metadata write; `0` when none. |
| `sandman_reclaimable_known` | `1` when the reclaimable-object estimate was computed; `0` unknown. |
| `sandman_reclaimable_bytes` | Estimated bytes reclaimable by GC. |
| `sandman_reclaimable_objects` | Estimated objects reclaimable by GC. |
| `sandman_workers_unavailable` | Workers whose heartbeat lease lapsed. |
| `sandman_backup_last_success_timestamp_seconds` | Unix timestamp of the last successful backup; `0` when never recorded/unknown. |
| `sandman_backup_age_seconds` | Age of the last successful backup in seconds. |
| `sandman_backup_known` | `1` when a backup timestamp is recorded. |

Existing alert, queue, failed-chain, storage, and inode gauges are documented
by their `# HELP` lines in `metrics_ops.go` and the alert runbook at
`docs/operations/runbook-alerts.md`.

## Lifecycle gauges

| Metric | Meaning |
|---|---|
| `sandman_disk_pressure_paused` | `1` when critical disk pressure pauses admissions. |
| `sandman_disk_pressure_state{state="..."}` | Labeled state gauge (`normal`, `warning`, `critical`, `unknown`) with value `1`. |
| `sandman_disk_pressure_reclaim_total` | Safe reclaim attempts triggered by pressure/manual requests. |
| `sandman_disk_pressure_reclaim_failures_total` | Reclaim attempts that failed. |
| `sandman_quota_enabled` | `1` when quota enforcement is enabled. |
| `sandman_quota_active_jobs` | Active quota reservations. |
| `sandman_quota_waiting_jobs` | Jobs waiting in queue mode for quota capacity. |
| `sandman_notifications_enabled` | `1` when notification integrations are enabled. |
| `sandman_notifications_pending` / `_delivered` / `_dead` | Durable notification delivery counts. |
| `sandman_worker_drained_hosts` | Hosts drained or draining from placement. |
| `sandman_worker_drain_inflight_jobs` | In-flight jobs on drained hosts. |
| `sandman_worker_drain_leases` | Placement leases held by drained hosts. |
| `sandman_backup_schedule_enabled` | `1` when automated backups are enabled. |
| `sandman_backup_schedule_consecutive_failures` | Consecutive schedule failures. |
| `sandman_backup_schedule_artifacts` | Retained scheduled artifacts. |
| `sandman_shutdown_state{state="..."}` | Graceful shutdown state gauge (`running`, `draining`, `stopped`). |
| `sandman_shutdown_inflight_jobs` | In-flight jobs observed in shutdown status. |
| `sandman_shutdown_accepting_work` | `1` when mutating work is accepted. |
| `sandman_job_deadline_expired_total` | Whole-job deadline expiration settlements (counter). |
| `sandman_capacity_history_enabled` | `1` when capacity history collection is configured enabled. |
| `sandman_capacity_history_known` | `1` when at least one valid capacity sample exists within freshness. |
| `sandman_capacity_history_last_success_timestamp_seconds` | Unix timestamp of the last successful capacity sample; `0` when none. |
| `sandman_capacity_history_age_seconds` | Age of the last successful sample; `0` when none/unknown. |
| `sandman_capacity_history_samples_total` | Successfully appended samples (counter). |
| `sandman_capacity_history_dropped_total` | Failed/rejected/dropped sample attempts (counter). |
| `sandman_capacity_history_bytes` | Bytes occupied by bounded history segments. |
| `sandman_capacity_forecast_unknown` | Number of forecasts currently unknown in the latest deterministic report. |
| `sandman_capacity_diagnosis_findings` | Count of current bounded diagnosis findings. |

Lifecycle alert codes `disk_pressure_admissions_paused`, `quota_waiting`,
`notification_delivery_failing`, `backup_schedule_failing`, and
`daemon_shutdown` are part of the same `sandman_alert_status` series and have
runbook sections in `docs/operations/runbook-alerts.md`.

## Stability and redaction

- Metric names and label sets are stable; labels contain only static alert
  metadata (`alert`, `owner`, `runbook`) or fixed state/outcome keys.
- No job IDs, commit IDs, delivery keys, worker addresses, secret names, or
  free-form error text are used as labels or values.
- Healthy empty state emits explicit zero values and `*_known` gauges where
  applicable. When `sandman_health_report_ok 0`, alert states are `unknown`
  (`3`) and detailed health gauges are omitted rather than fabricated as zero.
- `sandman doctor --fail-on-critical` and the health JSON remain the source
  of truth for alert reasons and human remediation.
