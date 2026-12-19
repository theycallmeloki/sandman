package main

// Lifecycle operational metrics: disk pressure, quotas, notification
// delivery, worker drains, backup schedule, job deadlines, and graceful
// shutdown. Derived from the same managers/status documents as the APIs;
// labels are bounded static values and carries no secret/path text.

import (
	"fmt"
	"io"
	"time"
)

func (d *daemon) emitLifecycleMetrics(w io.Writer) {
	now := time.Now().UTC()
	if dp, err := d.diskPressureStatusNow(); err == nil {
		paused := 0
		if dp.PausedAdmissions {
			paused = 1
		}
		state := dp.State
		if state == "" {
			state = "normal"
		}
		fmt.Fprintf(w, "# HELP sandman_disk_pressure_paused Whether critical disk pressure has paused new admissions (1=paused).\n# TYPE sandman_disk_pressure_paused gauge\nsandman_disk_pressure_paused %d\n", paused)
		fmt.Fprintf(w, "# HELP sandman_disk_pressure_state Current disk-pressure state as a labeled gauge with value 1.\n# TYPE sandman_disk_pressure_state gauge\nsandman_disk_pressure_state{state=%q} 1\n", state)
		fmt.Fprintf(w, "# HELP sandman_disk_pressure_reclaim_total Safe reclaim attempts triggered by disk pressure/manual requests.\n# TYPE sandman_disk_pressure_reclaim_total counter\nsandman_disk_pressure_reclaim_total %d\n", dp.ReclaimCount)
		fmt.Fprintf(w, "# HELP sandman_disk_pressure_reclaim_failures_total Safe reclaim attempts that failed.\n# TYPE sandman_disk_pressure_reclaim_failures_total counter\nsandman_disk_pressure_reclaim_failures_total %d\n", dp.ReclaimFailures)
	}
	if qst, err := d.quotaStatus(); err == nil {
		enabled := 0
		if qst.Enabled {
			enabled = 1
		}
		fmt.Fprintf(w, "# HELP sandman_quota_enabled Whether resource quota enforcement is enabled (1=enabled).\n# TYPE sandman_quota_enabled gauge\nsandman_quota_enabled %d\n", enabled)
		fmt.Fprintf(w, "# HELP sandman_quota_active_jobs Active quota reservations.\n# TYPE sandman_quota_active_jobs gauge\nsandman_quota_active_jobs %d\n", len(qst.ActiveJobs))
		fmt.Fprintf(w, "# HELP sandman_quota_waiting_jobs Jobs waiting in queue mode for quota capacity.\n# TYPE sandman_quota_waiting_jobs gauge\nsandman_quota_waiting_jobs %d\n", len(qst.WaitingJobs))
	}
	if nst, err := d.notificationStatus(); err == nil {
		enabled := 0
		if nst.Enabled {
			enabled = 1
		}
		fmt.Fprintf(w, "# HELP sandman_notifications_enabled Whether notification integrations are enabled (1=enabled).\n# TYPE sandman_notifications_enabled gauge\nsandman_notifications_enabled %d\n", enabled)
		fmt.Fprintf(w, "# HELP sandman_notifications_pending Pending durable notification deliveries.\n# TYPE sandman_notifications_pending gauge\nsandman_notifications_pending %d\n", nst.Pending)
		fmt.Fprintf(w, "# HELP sandman_notifications_delivered Delivered durable notification deliveries retained in state.\n# TYPE sandman_notifications_delivered gauge\nsandman_notifications_delivered %d\n", nst.Delivered)
		fmt.Fprintf(w, "# HELP sandman_notifications_dead Dead notification deliveries after bounded retries.\n# TYPE sandman_notifications_dead gauge\nsandman_notifications_dead %d\n", nst.Dead)
	}
	{
		dst := d.buildWorkerDrainStatus(now)
		fmt.Fprintf(w, "# HELP sandman_worker_drained_hosts Execution hosts drained from new placement.\n# TYPE sandman_worker_drained_hosts gauge\nsandman_worker_drained_hosts %d\n", dst.DrainedHosts+dst.DrainingHosts)
		fmt.Fprintf(w, "# HELP sandman_worker_drain_inflight_jobs In-flight jobs on drained hosts.\n# TYPE sandman_worker_drain_inflight_jobs gauge\nsandman_worker_drain_inflight_jobs %d\n", dst.InFlightJobs)
		fmt.Fprintf(w, "# HELP sandman_worker_drain_leases Active placement leases held by drained hosts.\n# TYPE sandman_worker_drain_leases gauge\nsandman_worker_drain_leases %d\n", dst.LeaseCount)
	}
	if bst, err := d.backupScheduleStatus(now); err == nil {
		enabled := 0
		if bst.Config.Enabled {
			enabled = 1
		}
		fmt.Fprintf(w, "# HELP sandman_backup_schedule_enabled Whether automated backup scheduling is enabled (1=enabled).\n# TYPE sandman_backup_schedule_enabled gauge\nsandman_backup_schedule_enabled %d\n", enabled)
		fmt.Fprintf(w, "# HELP sandman_backup_schedule_consecutive_failures Consecutive scheduled backup failures.\n# TYPE sandman_backup_schedule_consecutive_failures gauge\nsandman_backup_schedule_consecutive_failures %d\n", bst.ConsecutiveFailures)
		fmt.Fprintf(w, "# HELP sandman_backup_schedule_artifacts Retained scheduled backup artifacts.\n# TYPE sandman_backup_schedule_artifacts gauge\nsandman_backup_schedule_artifacts %d\n", len(bst.Artifacts))
	}
	shutdown := d.shutdownStatus()
	state := shutdown.State
	if state == "" {
		state = "running"
	}
	accepting := 0
	if shutdown.AcceptingWork {
		accepting = 1
	}
	fmt.Fprintf(w, "# HELP sandman_shutdown_state Daemon shutdown state as a labeled gauge with value 1.\n# TYPE sandman_shutdown_state gauge\nsandman_shutdown_state{state=%q} 1\n", state)
	fmt.Fprintf(w, "# HELP sandman_shutdown_inflight_jobs In-flight jobs observed during shutdown status collection.\n# TYPE sandman_shutdown_inflight_jobs gauge\nsandman_shutdown_inflight_jobs %d\n", shutdown.InFlightJobs)
	fmt.Fprintf(w, "# HELP sandman_shutdown_accepting_work Whether the daemon accepts new mutating work (1=yes).\n# TYPE sandman_shutdown_accepting_work gauge\nsandman_shutdown_accepting_work %d\n", accepting)
	fmt.Fprintf(w, "# HELP sandman_job_deadline_expired_total Whole-job deadline expiration settlements.\n# TYPE sandman_job_deadline_expired_total counter\nsandman_job_deadline_expired_total %d\n", d.runtime().deadlineExpiredTotal.Load())
}
