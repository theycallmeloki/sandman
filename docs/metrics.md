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
`docs/runbook-alerts.md`.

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
