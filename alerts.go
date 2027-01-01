package main

// Operational alert state: one catalog of named alerts
// shared by GET /api/v1/health, GET /api/v1/metrics, and the dashboard's
// Attention view. Every alert carries a stable code, actionable severity,
// a reason with counts/names only (never secrets or host-private paths),
// an owning role, and the docs/operations/runbook-alerts.md section that maps it to
// a procedure.
//
// Thresholds are deliberately modest: warning is "look now", critical is
// "operator action required". Unknown indicators never read as healthy —
// an unreadable filesystem or a backup that was never recorded reports
// status "unknown" instead of a fabricated zero.

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"sandman/client"
)

const (
	// queueWarningAge/criticalAge bound how long a queued job may wait for
	// its pipeline slot before raising a warning/critical queue_age alert.
	queueWarningAge  = 5 * time.Minute
	queueCriticalAge = 30 * time.Minute
	// backupCriticalAge escalates an aging backup beyond the warning
	// threshold (backupStaleAge in health.go).
	backupCriticalAge = 30 * 24 * time.Hour
)

type alertDef struct {
	Code    string
	Title   string
	Owner   string
	Runbook string
}

// alertCatalog is the single ordered source of truth for the named
// operational alerts. Every entry has a matching section in
// docs/operations/runbook-alerts.md (anchors are "<code with underscores as hyphens>").
var alertCatalog = []alertDef{
	{
		Code:    "daemon_down",
		Title:   "Daemon down / metrics scrape absent",
		Owner:   "platform-on-call",
		Runbook: "docs/operations/runbook-alerts.md#daemon-down",
	},
	{
		Code:    "worker_lease_stale",
		Title:   "Worker heartbeat / lease stale",
		Owner:   "fleet-on-call",
		Runbook: "docs/operations/runbook-alerts.md#worker-lease-stale",
	},
	{
		Code:    "queue_age",
		Title:   "Job queue age elevated",
		Owner:   "platform-on-call",
		Runbook: "docs/operations/runbook-alerts.md#queue-age",
	},
	{
		Code:    "failed_chain",
		Title:   "Pipeline chain failed or crashed",
		Owner:   "pipeline-on-call",
		Runbook: "docs/operations/runbook-alerts.md#failed-chain",
	},
	{
		Code:    "backup_age",
		Title:   "Backup age exceeds threshold",
		Owner:   "data-on-call",
		Runbook: "docs/operations/runbook-alerts.md#backup-age",
	},
	{
		Code:    "storage_pressure",
		Title:   "State filesystem disk pressure",
		Owner:   "storage-on-call",
		Runbook: "docs/operations/runbook-alerts.md#disk-pressure",
	},
	{
		Code:    "inode_pressure",
		Title:   "State filesystem inode pressure",
		Owner:   "storage-on-call",
		Runbook: "docs/operations/runbook-alerts.md#inode-pressure",
	},
	{
		Code:    "disk_pressure_admissions_paused",
		Title:   "Disk-pressure admission pause or warning",
		Owner:   "storage-on-call",
		Runbook: "docs/operations/runbook-alerts.md#disk-pressure-admissions-paused",
	},
	{
		Code:    "quota_waiting",
		Title:   "Jobs waiting on resource quotas",
		Owner:   "platform-on-call",
		Runbook: "docs/operations/runbook-alerts.md#quota-waiting",
	},
	{
		Code:    "notification_delivery_failing",
		Title:   "Notification delivery pending or dead",
		Owner:   "platform-on-call",
		Runbook: "docs/operations/runbook-alerts.md#notification-delivery-failing",
	},
	{
		Code:    "backup_schedule_failing",
		Title:   "Scheduled backups failing",
		Owner:   "data-on-call",
		Runbook: "docs/operations/runbook-alerts.md#backup-schedule-failing",
	},
	{
		Code:    "daemon_shutdown",
		Title:   "Daemon graceful shutdown in progress",
		Owner:   "platform-on-call",
		Runbook: "docs/operations/runbook-alerts.md#daemon-shutdown",
	},
}

func alertDefFor(code string) alertDef {
	for _, def := range alertCatalog {
		if def.Code == code {
			return def
		}
	}
	return alertDef{Code: code}
}

func alertSeverity(status string) string {
	switch status {
	case client.AlertStatusCritical:
		return client.AlertSeverityCritical
	case client.AlertStatusWarning:
		return client.AlertSeverityWarning
	default:
		return client.AlertSeverityInfo
	}
}

func makeAlert(code, status, reason string) client.HealthAlert {
	def := alertDefFor(code)
	return client.HealthAlert{
		Code:     def.Code,
		Title:    def.Title,
		Status:   status,
		Severity: alertSeverity(status),
		Reason:   reason,
		Owner:    def.Owner,
		Runbook:  def.Runbook,
	}
}

// alertStatusRank maps a status to its metrics/ordering rank.
func alertStatusRank(status string) int {
	switch status {
	case client.AlertStatusWarning:
		return 1
	case client.AlertStatusCritical:
		return 2
	case client.AlertStatusUnknown:
		return 3
	default:
		return 0
	}
}

// collectQueueHealth derives the live queue indicator from the daemon's
// active-job registry — the bounded in-memory set of running/queued jobs —
// rather than walking historical job records. Queued jobs always hold a
// registry handle from spawn until settlement, so this stays accurate
// without a job-history scan.
func (d *daemon) collectQueueHealth(now time.Time, rep *client.HealthReport, budget *healthScanWindow) {
	d.jobsMu.Lock()
	ids := make([]string, 0, len(d.running))
	for id := range d.running {
		ids = append(ids, id)
	}
	d.jobsMu.Unlock()
	sort.Strings(ids)
	q := client.QueueHealth{Known: true}
	var oldest int64 = -1
	for _, id := range ids {
		if budget.expired() {
			q.Known = false
			break
		}
		var stateName, started string
		if j, ok := d.jobIndex().Lookup(id); ok {
			stateName, started = j.State, j.Started
		} else if rec, err := d.loadJobRec(id); err == nil {
			stateName, started = rec.State, rec.Started
		} else {
			continue
		}
		if stateName != stateQueued {
			continue
		}
		q.Queued++
		if t, ok := parseHealthTime(started); ok {
			age := ageSeconds(now, t)
			if oldest < 0 || age > oldest {
				oldest = age
			}
		}
	}
	if oldest >= 0 {
		v := oldest
		q.OldestAgeSeconds = &v
	}
	rep.Queue = q
}

func workerLeaseStatus(rep *client.HealthReport) string {
	stale := rep.Hosts.Unavailable
	if rep.UnavailableWorkers > stale {
		stale = rep.UnavailableWorkers
	}
	switch {
	case stale == 0:
		return client.AlertStatusHealthy
	case rep.Hosts.Live == 0:
		return client.AlertStatusCritical
	default:
		return client.AlertStatusWarning
	}
}

func queueAlertStatus(q client.QueueHealth) string {
	if !q.Known {
		return client.AlertStatusUnknown
	}
	if q.Queued == 0 || q.OldestAgeSeconds == nil {
		return client.AlertStatusHealthy
	}
	age := time.Duration(*q.OldestAgeSeconds) * time.Second
	switch {
	case age >= queueCriticalAge:
		return client.AlertStatusCritical
	case age >= queueWarningAge:
		return client.AlertStatusWarning
	default:
		return client.AlertStatusHealthy
	}
}

func failedChainStatus(rep *client.HealthReport) string {
	failed := rep.Pipelines.Failed + rep.Pipelines.Crashed
	if n := len(rep.Pipelines.Failing); n > failed {
		failed = n
	}
	switch {
	case failed == 0:
		return client.AlertStatusHealthy
	case rep.Pipelines.Crashed > 0 || failed > 1:
		return client.AlertStatusCritical
	default:
		return client.AlertStatusWarning
	}
}

func backupAlertStatus(rep *client.HealthReport) string {
	if rep.LastSuccessfulBackup == nil && rep.LastSuccessfulBackupAgeSeconds == nil {
		return client.AlertStatusUnknown
	}
	if rep.LastSuccessfulBackupAgeSeconds == nil {
		return client.AlertStatusUnknown
	}
	age := time.Duration(*rep.LastSuccessfulBackupAgeSeconds) * time.Second
	switch {
	case age > backupCriticalAge:
		return client.AlertStatusCritical
	case age > backupStaleAge:
		return client.AlertStatusWarning
	default:
		return client.AlertStatusHealthy
	}
}

func usageStatus(known bool, usedPercent float64) string {
	if !known {
		return client.AlertStatusUnknown
	}
	switch {
	case usedPercent >= storageCriticalPercent:
		return client.AlertStatusCritical
	case usedPercent >= storageWarningPercent:
		return client.AlertStatusWarning
	default:
		return client.AlertStatusHealthy
	}
}

func storagePressureStatus(rep *client.HealthReport) string {
	return usageStatus(rep.Storage.Known, rep.Storage.UsedPercent)
}

func inodePressureStatus(rep *client.HealthReport) string {
	return usageStatus(rep.Storage.InodesKnown, rep.Storage.UsedInodePercent)
}

func daemonLivenessAlert(up bool) client.HealthAlert {
	if !up {
		return makeAlert("daemon_down", client.AlertStatusCritical,
			"daemon liveness probe failed: GET /api/v1/metrics is unreachable or sandman_daemon_up == 0")
	}
	return makeAlert("daemon_down", client.AlertStatusHealthy,
		"daemon is serving health and metrics; external liveness/scrape alert fires when GET /api/v1/metrics is unreachable or sandman_daemon_up == 0")
}

func formattedDuration(seconds int64) string {
	if seconds <= 0 {
		return "0s"
	}
	return (time.Duration(seconds) * time.Second).String()
}

func alertNameList(names []string) string {
	if len(names) == 0 {
		return "none"
	}
	const maxNames = 5
	if len(names) > maxNames {
		return strings.Join(names[:maxNames], ", ") + fmt.Sprintf(" (+%d more)", len(names)-maxNames)
	}
	return strings.Join(names, ", ")
}

// classifyAlerts fills rep.Alerts from the health indicators. daemonUp is
// true for the daemon's own report (it is serving the request); a test or
// external harness can pass false to evaluate the daemon-down fixture.
func classifyAlerts(rep *client.HealthReport, now time.Time, daemonUp bool) {
	alerts := make([]client.HealthAlert, 0, len(alertCatalog))
	for _, def := range alertCatalog {
		var status, reason string
		switch def.Code {
		case "daemon_down":
			alerts = append(alerts, daemonLivenessAlert(daemonUp))
			continue
		case "worker_lease_stale":
			stale := rep.Hosts.Unavailable
			if rep.UnavailableWorkers > stale {
				stale = rep.UnavailableWorkers
			}
			status = workerLeaseStatus(rep)
			switch status {
			case client.AlertStatusCritical:
				reason = fmt.Sprintf("%d of %d registered worker(s) missed their heartbeat lease; no live workers remain",
					stale, rep.Hosts.Registered)
			case client.AlertStatusWarning:
				reason = fmt.Sprintf("%d of %d registered worker(s) missed their heartbeat lease",
					stale, rep.Hosts.Registered)
			default:
				reason = fmt.Sprintf("%d registered worker(s), all heartbeating", rep.Hosts.Registered)
			}
		case "queue_age":
			status = queueAlertStatus(rep.Queue)
			switch status {
			case client.AlertStatusUnknown:
				reason = "queue state could not be observed"
			case client.AlertStatusHealthy:
				if rep.Queue.Queued == 0 {
					reason = "no queued jobs"
				} else {
					age := int64(0)
					if rep.Queue.OldestAgeSeconds != nil {
						age = *rep.Queue.OldestAgeSeconds
					}
					reason = fmt.Sprintf("%d queued job(s); oldest waiting %s", rep.Queue.Queued, formattedDuration(age))
				}
			default:
				age := int64(0)
				if rep.Queue.OldestAgeSeconds != nil {
					age = *rep.Queue.OldestAgeSeconds
				}
				reason = fmt.Sprintf("%d queued job(s); oldest waiting %s (warning %s, critical %s)",
					rep.Queue.Queued, formattedDuration(age), queueWarningAge, queueCriticalAge)
			}
		case "failed_chain":
			status = failedChainStatus(rep)
			if status == client.AlertStatusHealthy {
				reason = "no failed or crashed pipelines"
			} else {
				reason = fmt.Sprintf("%d failed/crashed pipeline(s): %s",
					rep.Pipelines.Failed+rep.Pipelines.Crashed, alertNameList(rep.Pipelines.Failing))
			}
		case "backup_age":
			status = backupAlertStatus(rep)
			switch status {
			case client.AlertStatusUnknown:
				reason = "no successful backup recorded yet; backup freshness is unknown"
			case client.AlertStatusHealthy:
				reason = fmt.Sprintf("last successful backup is %s old",
					formattedDuration(*rep.LastSuccessfulBackupAgeSeconds))
			default:
				reason = fmt.Sprintf("last successful backup is %s old (warning %s, critical %s)",
					formattedDuration(*rep.LastSuccessfulBackupAgeSeconds), backupStaleAge, backupCriticalAge)
			}
		case "storage_pressure":
			status = storagePressureStatus(rep)
			if status == client.AlertStatusUnknown {
				reason = "state filesystem capacity could not be read"
			} else {
				reason = fmt.Sprintf("state filesystem is %.1f%% used (warning %.0f%%, critical %.0f%%)",
					rep.Storage.UsedPercent, storageWarningPercent, storageCriticalPercent)
			}
		case "inode_pressure":
			status = inodePressureStatus(rep)
			if status == client.AlertStatusUnknown {
				reason = "state filesystem inode capacity could not be read"
			} else {
				reason = fmt.Sprintf("state filesystem inodes are %.1f%% used (warning %.0f%%, critical %.0f%%)",
					rep.Storage.UsedInodePercent, storageWarningPercent, storageCriticalPercent)
			}
		case "disk_pressure_admissions_paused":
			switch {
			case rep.AdmissionsPaused:
				status = client.AlertStatusCritical
				reason = fmt.Sprintf("disk-pressure state %s; new admissions paused", rep.DiskPressureState)
			case rep.DiskPressureState == client.DiskPressureStateCritical:
				status = client.AlertStatusWarning
				reason = "disk-pressure state critical"
			case rep.DiskPressureState == client.DiskPressureStateWarning:
				status = client.AlertStatusWarning
				reason = "disk-pressure state warning; safe reclaim active"
			case rep.DiskPressureState == client.DiskPressureStateUnknown:
				status = client.AlertStatusUnknown
				reason = "disk-pressure state unknown (capacity unreadable)"
			default:
				status = client.AlertStatusHealthy
				reason = "disk pressure below thresholds; admissions active"
			}
		case "quota_waiting":
			switch {
			case rep.QuotaWaitingJobs > 0:
				status = client.AlertStatusWarning
				reason = fmt.Sprintf("%d job(s) waiting on quota capacity (%d active)", rep.QuotaWaitingJobs, rep.QuotaActiveJobs)
			case !rep.QuotaEnabled:
				status = client.AlertStatusHealthy
				reason = "quota enforcement disabled; no quota waiters"
			default:
				status = client.AlertStatusHealthy
				reason = fmt.Sprintf("no quota waiters (%d active reservations)", rep.QuotaActiveJobs)
			}
		case "notification_delivery_failing":
			switch {
			case rep.NotificationDead > 0:
				status = client.AlertStatusCritical
				reason = fmt.Sprintf("%d dead notification deliver(ies); %d pending", rep.NotificationDead, rep.NotificationPending)
			case rep.NotificationPending > 0:
				status = client.AlertStatusWarning
				reason = fmt.Sprintf("%d pending notification deliver(ies)", rep.NotificationPending)
			default:
				status = client.AlertStatusHealthy
				reason = "no pending or dead notifications"
			}
		case "backup_schedule_failing":
			switch {
			case rep.BackupScheduleFailures >= 3:
				status = client.AlertStatusCritical
				reason = fmt.Sprintf("%d consecutive scheduled backup failures", rep.BackupScheduleFailures)
			case rep.BackupScheduleFailures > 0:
				status = client.AlertStatusWarning
				reason = fmt.Sprintf("%d consecutive scheduled backup failure(s)", rep.BackupScheduleFailures)
			case !rep.BackupScheduleEnabled:
				status = client.AlertStatusHealthy
				reason = "backup schedule disabled; no scheduled failures"
			default:
				status = client.AlertStatusHealthy
				reason = "scheduled backups healthy"
			}
		case "daemon_shutdown":
			if rep.ShutdownState == "draining" || rep.ShutdownState == "stopped" {
				status = client.AlertStatusWarning
				reason = "daemon graceful shutdown is " + rep.ShutdownState + " (new work rejected)"
			} else {
				status = client.AlertStatusHealthy
				reason = "daemon accepting work"
			}
		}
		alerts = append(alerts, makeAlert(def.Code, status, reason))
	}
	rep.Alerts = alerts
}
