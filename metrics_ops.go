package main

// Operational health metrics for GET /api/v1/metrics: Prometheus gauges
// derived from the same healthReport snapshot the /api/v1/health endpoint
// and Attention dashboard consume. Existing counter/histogram/fleet series
// stay untouched; these are additive.
//
// Alert lines carry only static metadata (alert code, owner, runbook) in
// labels, and the status as a numeric gauge (0 healthy, 1 warning,
// 2 critical, 3 unknown). Reasons and free-form values live in the health
// JSON, never in metric labels, so scrape data cannot leak secrets or
// host-private paths.

import (
	"fmt"
	"io"
	"time"

	"sandman/client"
)

func healthStatusValue(status string) int {
	switch status {
	case client.HealthStatusDegraded:
		return 1
	case client.HealthStatusCritical:
		return 2
	default:
		return 0
	}
}

func emitAlertStatusLine(w io.Writer, code, owner, runbook string, status string) {
	fmt.Fprintf(w,
		"sandman_alert_status{alert=%q, owner=%q, runbook=%q} %d\n",
		code, owner, runbook, alertStatusRank(status))
}

func emitUnknownAlerts(w io.Writer) {
	for _, def := range alertCatalog {
		emitAlertStatusLine(w, def.Code, def.Owner, def.Runbook, client.AlertStatusUnknown)
	}
}

// emitOperationalMetrics writes the operational gauges and alert state for
// one scrape. A health-collection error is reported explicitly as unknown
// (never as healthy), without echoing the error text into metrics.
func (d *daemon) emitOperationalMetrics(w io.Writer) {
	fmt.Fprintf(w, "# HELP sandman_daemon_up 1 while the daemon serves metrics; external liveness alerts when scrapes are absent or this is 0.\n# TYPE sandman_daemon_up gauge\nsandman_daemon_up 1\n")

	rep, err := d.healthReport(time.Now().UTC())
	if err != nil {
		fmt.Fprintf(w, "# HELP sandman_health_report_ok Whether the daemon could build its operational health snapshot.\n# TYPE sandman_health_report_ok gauge\nsandman_health_report_ok 0\n")
		fmt.Fprintf(w, "# HELP sandman_alert_status Alert state by code: 0 healthy, 1 warning, 2 critical, 3 unknown.\n# TYPE sandman_alert_status gauge\n")
		emitUnknownAlerts(w)
		return
	}

	fmt.Fprintf(w, "# HELP sandman_health_report_ok Whether the daemon could build its operational health snapshot.\n# TYPE sandman_health_report_ok gauge\nsandman_health_report_ok 1\n")
	fmt.Fprintf(w, "# HELP sandman_health_status Overall health status: 0 healthy, 1 degraded, 2 critical.\n# TYPE sandman_health_status gauge\nsandman_health_status %d\n", healthStatusValue(rep.Status))

	fmt.Fprintf(w, "# HELP sandman_alert_status Alert state by code: 0 healthy, 1 warning, 2 critical, 3 unknown.\n# TYPE sandman_alert_status gauge\n")
	for _, a := range rep.Alerts {
		emitAlertStatusLine(w, a.Code, a.Owner, a.Runbook, a.Status)
	}

	fmt.Fprintf(w, "# HELP sandman_workers_registered Registered execution workers.\n# TYPE sandman_workers_registered gauge\nsandman_workers_registered %d\n", rep.Hosts.Registered)
	fmt.Fprintf(w, "# HELP sandman_workers_live Workers with a fresh heartbeat lease.\n# TYPE sandman_workers_live gauge\nsandman_workers_live %d\n", rep.Hosts.Live)
	fmt.Fprintf(w, "# HELP sandman_workers_unavailable Workers whose heartbeat lease lapsed.\n# TYPE sandman_workers_unavailable gauge\nsandman_workers_unavailable %d\n", rep.UnavailableWorkers)

	queueKnown := 0
	if rep.Queue.Known {
		queueKnown = 1
	}
	queueOldest := int64(0)
	if rep.Queue.Known && rep.Queue.OldestAgeSeconds != nil {
		queueOldest = *rep.Queue.OldestAgeSeconds
	}
	fmt.Fprintf(w, "# HELP sandman_queue_known Whether the live queue could be observed.\n# TYPE sandman_queue_known gauge\nsandman_queue_known %d\n", queueKnown)
	fmt.Fprintf(w, "# HELP sandman_queued_jobs Jobs currently queued for a pipeline slot.\n# TYPE sandman_queued_jobs gauge\nsandman_queued_jobs %d\n", rep.Queue.Queued)
	fmt.Fprintf(w, "# HELP sandman_queue_oldest_age_seconds Age of the oldest queued job in seconds (0 when none/unknown).\n# TYPE sandman_queue_oldest_age_seconds gauge\nsandman_queue_oldest_age_seconds %d\n", queueOldest)

	failingChains := rep.Pipelines.Failed + rep.Pipelines.Crashed
	if n := len(rep.Pipelines.Failing); n > failingChains {
		failingChains = n
	}
	fmt.Fprintf(w, "# HELP sandman_failed_chains Failed or crashed pipelines.\n# TYPE sandman_failed_chains gauge\nsandman_failed_chains %d\n", failingChains)

	backupKnown := 0
	backupAge := int64(0)
	backupTimestamp := float64(0)
	if rep.LastSuccessfulBackup != nil && rep.LastSuccessfulBackupAgeSeconds != nil {
		backupKnown = 1
		backupAge = *rep.LastSuccessfulBackupAgeSeconds
		if t, ok := parseHealthTime(*rep.LastSuccessfulBackup); ok {
			backupTimestamp = float64(t.Unix())
		}
	}
	fmt.Fprintf(w, "# HELP sandman_backup_known Whether a successful backup timestamp is recorded.\n# TYPE sandman_backup_known gauge\nsandman_backup_known %d\n", backupKnown)
	fmt.Fprintf(w, "# HELP sandman_backup_age_seconds Age of the last successful backup in seconds (0 when unknown).\n# TYPE sandman_backup_age_seconds gauge\nsandman_backup_age_seconds %d\n", backupAge)
	fmt.Fprintf(w, "# HELP sandman_backup_last_success_timestamp_seconds Unix timestamp of the last successful backup (0 when unknown).\n# TYPE sandman_backup_last_success_timestamp_seconds gauge\nsandman_backup_last_success_timestamp_seconds %g\n", backupTimestamp)

	storageKnown := 0
	if rep.Storage.Known {
		storageKnown = 1
	}
	inodesKnown := 0
	if rep.Storage.InodesKnown {
		inodesKnown = 1
	}
	fmt.Fprintf(w, "# HELP sandman_storage_known Whether state filesystem capacity could be read.\n# TYPE sandman_storage_known gauge\nsandman_storage_known %d\n", storageKnown)
	fmt.Fprintf(w, "# HELP sandman_storage_used_percent State filesystem space used percent.\n# TYPE sandman_storage_used_percent gauge\nsandman_storage_used_percent %g\n", rep.Storage.UsedPercent)
	fmt.Fprintf(w, "# HELP sandman_inodes_known Whether state filesystem inode capacity could be read.\n# TYPE sandman_inodes_known gauge\nsandman_inodes_known %d\n", inodesKnown)
	fmt.Fprintf(w, "# HELP sandman_inodes_used_percent State filesystem inode used percent.\n# TYPE sandman_inodes_used_percent gauge\nsandman_inodes_used_percent %g\n", rep.Storage.UsedInodePercent)

	oldestUndelivered := int64(0)
	if rep.OldestUndeliveredRevision != nil {
		oldestUndelivered = rep.OldestUndeliveredRevision.AgeSeconds
	}
	reclaimableKnown := 0
	if rep.ReclaimableStorage.Known {
		reclaimableKnown = 1
	}
	fmt.Fprintf(w, "# HELP sandman_pending_deliveries Pending commit and trigger deliveries.\n# TYPE sandman_pending_deliveries gauge\nsandman_pending_deliveries %d\n", rep.PendingDeliveries)
	fmt.Fprintf(w, "# HELP sandman_pending_commit_deliveries Pending commit deliveries.\n# TYPE sandman_pending_commit_deliveries gauge\nsandman_pending_commit_deliveries %d\n", rep.PendingCommitDeliveries)
	fmt.Fprintf(w, "# HELP sandman_pending_trigger_deliveries Pending trigger deliveries.\n# TYPE sandman_pending_trigger_deliveries gauge\nsandman_pending_trigger_deliveries %d\n", rep.PendingTriggerDeliveries)
	fmt.Fprintf(w, "# HELP sandman_oldest_undelivered_age_seconds Age of the oldest undelivered commit or trigger revision in seconds (0 when none).\n# TYPE sandman_oldest_undelivered_age_seconds gauge\nsandman_oldest_undelivered_age_seconds %d\n", oldestUndelivered)
	fmt.Fprintf(w, "# HELP sandman_interrupted_transactions Transaction directories with unfinished recovery state.\n# TYPE sandman_interrupted_transactions gauge\nsandman_interrupted_transactions %d\n", rep.InterruptedTransactions)
	fmt.Fprintf(w, "# HELP sandman_orphaned_commits Commits reported orphaned by the latest recovery scan.\n# TYPE sandman_orphaned_commits gauge\nsandman_orphaned_commits %d\n", rep.OrphanedCommits)
	fmt.Fprintf(w, "# HELP sandman_stale_open_commits Open commits older than the stale threshold.\n# TYPE sandman_stale_open_commits gauge\nsandman_stale_open_commits %d\n", rep.StaleOpenCommits)
	fmt.Fprintf(w, "# HELP sandman_failed_metadata_writes Durable count of failed authoritative metadata writes.\n# TYPE sandman_failed_metadata_writes gauge\nsandman_failed_metadata_writes %d\n", rep.FailedMetadataWrites)
	failureTimestamp := float64(0)
	if rep.LastMetadataWriteFailureAt != nil {
		if t, ok := parseHealthTime(*rep.LastMetadataWriteFailureAt); ok {
			failureTimestamp = float64(t.Unix())
		}
	}
	fmt.Fprintf(w, "# HELP sandman_last_metadata_write_failure_timestamp_seconds Unix timestamp of the last failed metadata write (0 when none).\n# TYPE sandman_last_metadata_write_failure_timestamp_seconds gauge\nsandman_last_metadata_write_failure_timestamp_seconds %g\n", failureTimestamp)
	fmt.Fprintf(w, "# HELP sandman_reclaimable_known Whether the reclaimable object estimate could be computed.\n# TYPE sandman_reclaimable_known gauge\nsandman_reclaimable_known %d\n", reclaimableKnown)
	fmt.Fprintf(w, "# HELP sandman_reclaimable_bytes Estimated bytes reclaimable by garbage collection.\n# TYPE sandman_reclaimable_bytes gauge\nsandman_reclaimable_bytes %d\n", rep.ReclaimableStorage.Bytes)
	fmt.Fprintf(w, "# HELP sandman_reclaimable_objects Estimated objects reclaimable by garbage collection.\n# TYPE sandman_reclaimable_objects gauge\nsandman_reclaimable_objects %d\n", rep.ReclaimableStorage.Objects)
	d.emitLifecycleMetrics(w)
}
