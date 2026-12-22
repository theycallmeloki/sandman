package main

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"sandman/client"
	"sandman/internal/store"
)

func findAlert(t *testing.T, rep client.HealthReport, code string) client.HealthAlert {
	t.Helper()
	for _, a := range rep.Alerts {
		if a.Code == code {
			return a
		}
	}
	t.Fatalf("alert %q missing from report alerts=%+v", code, rep.Alerts)
	return client.HealthAlert{}
}

func hasIssueCode(rep client.HealthReport, code string) bool {
	for _, i := range rep.Issues {
		if i.Code == code {
			return true
		}
	}
	return false
}

func alertFixtureBase(now time.Time) client.HealthReport {
	age := int64(3600)
	ts := now.Add(-time.Hour).Format(time.RFC3339Nano)
	return client.HealthReport{
		SchemaVersion: client.HealthSchemaVersion,
		GeneratedAt:   now.Format(time.RFC3339Nano),
		Daemon:        client.DaemonHealth{Name: "alert-test", Version: "test"},
		Pipelines:     client.PipelinesHealth{Failing: []string{}},
		Storage: client.StorageHealth{
			Known: true, TotalBytes: 100, FreeBytes: 50, UsedPercent: 50,
			InodesKnown: true, TotalInodes: 100, FreeInodes: 50, UsedInodePercent: 50,
		},
		Queue:                          client.QueueHealth{Known: true},
		LastSuccessfulBackup:           &ts,
		LastSuccessfulBackupAgeSeconds: &age,
		Issues:                         []client.HealthIssue{},
		Alerts:                         []client.HealthAlert{},
	}
}

func TestAlertCatalogRunbookAndHealthyEmpty(t *testing.T) {
	now := time.Now().UTC()
	doc, err := os.ReadFile("docs/operations/runbook-alerts.md")
	if err != nil {
		t.Fatalf("read runbook: %v", err)
	}
	runbook := string(doc)
	for _, def := range alertCatalog {
		if def.Code == "" || def.Title == "" || def.Owner == "" || def.Runbook == "" {
			t.Fatalf("incomplete alert catalog entry: %+v", def)
		}
		if !strings.HasPrefix(def.Runbook, "docs/operations/runbook-alerts.md#") {
			t.Fatalf("alert %s runbook = %q, want docs/operations/runbook-alerts.md#anchor", def.Code, def.Runbook)
		}
		anchor := strings.TrimPrefix(def.Runbook, "docs/operations/runbook-alerts.md#")
		if !strings.Contains(runbook, "## "+anchor) {
			t.Fatalf("runbook missing section for alert %s (## %s)", def.Code, anchor)
		}
	}

	// Healthy fixture: all named alerts healthy when backed up recently,
	// storage/inodes readable, no stale workers/queue/failing pipelines.
	d := newHealthTestDaemon(t)
	d.recordBackupSuccess(now.Format(time.RFC3339Nano))
	rep, err := d.healthReport(now)
	if err != nil {
		t.Fatalf("healthReport: %v", err)
	}
	if rep.Status != client.HealthStatusHealthy || len(rep.Issues) != 0 {
		t.Fatalf("healthy report status=%q issues=%+v", rep.Status, rep.Issues)
	}
	if len(rep.Alerts) != len(alertCatalog) {
		t.Fatalf("alerts = %d, want %d: %+v", len(rep.Alerts), len(alertCatalog), rep.Alerts)
	}
	for _, def := range alertCatalog {
		a := findAlert(t, rep, def.Code)
		if a.Status != client.AlertStatusHealthy {
			t.Fatalf("healthy fixture alert %s = %+v, want healthy", def.Code, a)
		}
		if a.Severity != client.AlertSeverityInfo || a.Reason == "" || a.Owner == "" || a.Runbook == "" {
			t.Fatalf("healthy alert metadata incomplete: %+v", a)
		}
	}
	if rep.Storage.InodesKnown && rep.Storage.TotalInodes <= 0 {
		t.Fatalf("storage inode totals = %+v", rep.Storage)
	}
	if !rep.Queue.Known || rep.Queue.Queued != 0 || rep.Queue.OldestAgeSeconds != nil {
		t.Fatalf("healthy queue = %+v", rep.Queue)
	}
	// Stable JSON carries the new structured fields.
	b, err := json.Marshal(rep)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{`"alerts"`, `"queue"`, `"inodesKnown"`, `"usedInodePercent"`, `"owner"`, `"runbook"`} {
		if !strings.Contains(string(b), key) {
			t.Fatalf("health JSON missing %s: %s", key, b)
		}
	}

	// Healthy empty vs unknown: a never-recorded backup is unknown, not
	// healthy and not a fabricated zero.
	d2 := newHealthTestDaemon(t)
	rep2, err := d2.healthReport(now)
	if err != nil {
		t.Fatalf("healthReport empty: %v", err)
	}
	backupAlert := findAlert(t, rep2, "backup_age")
	if backupAlert.Status != client.AlertStatusUnknown || backupAlert.Severity != client.AlertSeverityInfo {
		t.Fatalf("never-recorded backup alert = %+v, want unknown/info", backupAlert)
	}
	if rep2.Status != client.HealthStatusHealthy || len(rep2.Issues) != 0 {
		t.Fatalf("empty report status=%q issues=%+v, want healthy/no issues (unknown is distinct)", rep2.Status, rep2.Issues)
	}

	// Unknown storage/inode indicators likewise never read as healthy.
	repUnknown := alertFixtureBase(now)
	repUnknown.Storage = client.StorageHealth{Known: false, InodesKnown: false}
	classifyHealth(&repUnknown, now)
	if a := findAlert(t, repUnknown, "storage_pressure"); a.Status != client.AlertStatusUnknown {
		t.Fatalf("unknown storage alert = %+v", a)
	}
	if a := findAlert(t, repUnknown, "inode_pressure"); a.Status != client.AlertStatusUnknown {
		t.Fatalf("unknown inode alert = %+v", a)
	}
	if repUnknown.Status != client.HealthStatusHealthy || len(repUnknown.Issues) != 0 {
		t.Fatalf("unknown storage changed health status=%q issues=%+v", repUnknown.Status, repUnknown.Issues)
	}
}

func TestAlertWarningAndCriticalFixtures(t *testing.T) {
	now := time.Now().UTC()
	cases := []struct {
		name       string
		code       string
		wantStatus string
		wantIssue  string
		mutate     func(*client.HealthReport)
	}{
		{
			name: "worker warning (some live)", code: "worker_lease_stale", wantStatus: client.AlertStatusWarning, wantIssue: "unavailable_workers",
			mutate: func(r *client.HealthReport) {
				r.Hosts = client.HostsHealth{Registered: 2, Live: 1, Unavailable: 1}
				r.UnavailableWorkers = 1
			},
		},
		{
			name: "worker critical (no live)", code: "worker_lease_stale", wantStatus: client.AlertStatusCritical, wantIssue: "unavailable_workers",
			mutate: func(r *client.HealthReport) {
				r.Hosts = client.HostsHealth{Registered: 1, Live: 0, Unavailable: 1}
				r.UnavailableWorkers = 1
			},
		},
		{
			name: "queue warning", code: "queue_age", wantStatus: client.AlertStatusWarning, wantIssue: "queue_age",
			mutate: func(r *client.HealthReport) {
				r.Queue = client.QueueHealth{Known: true, Queued: 1, OldestAgeSeconds: new(int64(600))}
			},
		},
		{
			name: "queue critical", code: "queue_age", wantStatus: client.AlertStatusCritical, wantIssue: "queue_age",
			mutate: func(r *client.HealthReport) {
				r.Queue = client.QueueHealth{Known: true, Queued: 2, OldestAgeSeconds: new(int64(3600))}
			},
		},
		{
			name: "queue unknown", code: "queue_age", wantStatus: client.AlertStatusUnknown,
			mutate: func(r *client.HealthReport) {
				r.Queue = client.QueueHealth{Known: false}
			},
		},
		{
			name: "failed chain warning", code: "failed_chain", wantStatus: client.AlertStatusWarning, wantIssue: "failed_chain",
			mutate: func(r *client.HealthReport) {
				r.Pipelines = client.PipelinesHealth{Total: 1, Failed: 1, Failing: []string{"p1"}}
			},
		},
		{
			name: "failed chain critical crashed", code: "failed_chain", wantStatus: client.AlertStatusCritical, wantIssue: "failed_chain",
			mutate: func(r *client.HealthReport) {
				r.Pipelines = client.PipelinesHealth{Total: 1, Crashed: 1, Failing: []string{"p1"}}
			},
		},
		{
			name: "failed chain critical multiple", code: "failed_chain", wantStatus: client.AlertStatusCritical, wantIssue: "failed_chain",
			mutate: func(r *client.HealthReport) {
				r.Pipelines = client.PipelinesHealth{Total: 2, Failed: 2, Failing: []string{"p1", "p2"}}
			},
		},
		{
			name: "backup warning", code: "backup_age", wantStatus: client.AlertStatusWarning, wantIssue: "stale_backup",
			mutate: func(r *client.HealthReport) {
				r.LastSuccessfulBackupAgeSeconds = new(int64((10 * 24 * time.Hour) / time.Second))
			},
		},
		{
			name: "backup critical", code: "backup_age", wantStatus: client.AlertStatusCritical, wantIssue: "stale_backup",
			mutate: func(r *client.HealthReport) {
				r.LastSuccessfulBackupAgeSeconds = new(int64((40 * 24 * time.Hour) / time.Second))
			},
		},
		{
			name: "storage warning", code: "storage_pressure", wantStatus: client.AlertStatusWarning, wantIssue: "storage_pressure",
			mutate: func(r *client.HealthReport) {
				r.Storage.Known = true
				r.Storage.UsedPercent = 86
			},
		},
		{
			name: "storage critical", code: "storage_pressure", wantStatus: client.AlertStatusCritical, wantIssue: "storage_pressure",
			mutate: func(r *client.HealthReport) {
				r.Storage.Known = true
				r.Storage.UsedPercent = 96
			},
		},
		{
			name: "inode warning", code: "inode_pressure", wantStatus: client.AlertStatusWarning, wantIssue: "inode_pressure",
			mutate: func(r *client.HealthReport) {
				r.Storage.InodesKnown = true
				r.Storage.UsedInodePercent = 86
			},
		},
		{
			name: "inode critical", code: "inode_pressure", wantStatus: client.AlertStatusCritical, wantIssue: "inode_pressure",
			mutate: func(r *client.HealthReport) {
				r.Storage.InodesKnown = true
				r.Storage.UsedInodePercent = 96
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rep := alertFixtureBase(now)
			tc.mutate(&rep)
			classifyHealth(&rep, now)
			a := findAlert(t, rep, tc.code)
			if a.Status != tc.wantStatus {
				t.Fatalf("alert %s = %+v, want status %s", tc.code, a, tc.wantStatus)
			}
			if wantSev := alertSeverity(tc.wantStatus); a.Severity != wantSev {
				t.Fatalf("alert %s severity = %q, want %q", tc.code, a.Severity, wantSev)
			}
			if a.Reason == "" || a.Owner == "" || a.Runbook == "" {
				t.Fatalf("alert metadata incomplete: %+v", a)
			}
			switch tc.wantStatus {
			case client.AlertStatusWarning:
				if rep.Status != client.HealthStatusDegraded {
					t.Fatalf("status = %q, want degraded", rep.Status)
				}
			case client.AlertStatusCritical:
				if rep.Status != client.HealthStatusCritical {
					t.Fatalf("status = %q, want critical", rep.Status)
				}
			case client.AlertStatusUnknown:
				if rep.Status != client.HealthStatusHealthy {
					t.Fatalf("unknown-only status = %q, want healthy", rep.Status)
				}
			}
			if tc.wantIssue != "" && !hasIssueCode(rep, tc.wantIssue) {
				t.Fatalf("missing issue %q in %+v", tc.wantIssue, rep.Issues)
			}
		})
	}

	// daemon_down healthy when the daemon serves the report; the critical
	// fixture models the external liveness probe observing it down.
	t.Run("daemon down healthy", func(t *testing.T) {
		rep := alertFixtureBase(now)
		classifyAlerts(&rep, now, true)
		if a := findAlert(t, rep, "daemon_down"); a.Status != client.AlertStatusHealthy {
			t.Fatalf("daemon_down healthy fixture = %+v", a)
		}
	})
	t.Run("daemon down critical", func(t *testing.T) {
		rep := alertFixtureBase(now)
		classifyAlerts(&rep, now, false)
		a := findAlert(t, rep, "daemon_down")
		if a.Status != client.AlertStatusCritical || a.Severity != client.AlertSeverityCritical {
			t.Fatalf("daemon_down critical fixture = %+v", a)
		}
	})
}

func writeAlertTestJob(t *testing.T, d *daemon, rec jobRec) {
	t.Helper()
	dir := filepath.Join(d.state, "jobs", rec.ID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "job.json"), b, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestQueueHealthUsesActiveRegistryWithoutHistoryScan(t *testing.T) {
	d := newHealthTestDaemon(t)
	now := time.Now().UTC()
	old := now.Add(-2 * time.Hour)
	writeAlertTestJob(t, d, jobRec{
		ID: "queued-old", Pipeline: "p", State: stateQueued,
		Started: old.Format(time.RFC3339Nano),
	})
	d.jobsMu.Lock()
	d.running["queued-old"] = &runningJob{pipeline: "p", cancelCh: make(chan struct{}), done: make(chan struct{})}
	d.jobsMu.Unlock()

	// Plant historical records: queue health must not walk them.
	for i := range 100 {
		writeAlertTestJob(t, d, jobRec{
			ID: "history-" + string(rune('a'+i%26)), Pipeline: "p", State: stateSuccess,
			Started: old.Format(time.RFC3339Nano),
		})
	}

	rep, err := d.healthReport(now)
	if err != nil {
		t.Fatalf("healthReport: %v", err)
	}
	if !rep.Queue.Known || rep.Queue.Queued != 1 || rep.Queue.OldestAgeSeconds == nil {
		t.Fatalf("queue = %+v, want known/1 queued with age", rep.Queue)
	}
	if got := *rep.Queue.OldestAgeSeconds; got < 7190 || got > 7300 {
		t.Fatalf("oldest queue age = %d, want ~7200s", got)
	}
	a := findAlert(t, rep, "queue_age")
	if a.Status != client.AlertStatusCritical || !hasIssueCode(rep, "queue_age") {
		t.Fatalf("queue alert = %+v issues=%+v", a, rep.Issues)
	}
	if got := d.runtime().jobHistoryListings.Load(); got != 0 {
		t.Fatalf("health query scanned job history (%d listings)", got)
	}
}

func TestMetricsOperationalAlertsGaugesAndNoSecretLeak(t *testing.T) {
	fetch := func(t *testing.T, d *daemon) string {
		t.Helper()
		rec := httptest.NewRecorder()
		if err := d.metricsH(rec, httptest.NewRequest("GET", "/api/v1/metrics", nil)); err != nil {
			t.Fatalf("metricsH: %v", err)
		}
		return rec.Body.String()
	}

	now := time.Now().UTC()
	const secretValue = "metrics-alert-secret-value"
	d := newHealthTestDaemon(t)
	d.metrics.observe("repos.create", 0.001, false)
	d.recordBackupSuccess(now.Format(time.RFC3339Nano))
	if err := store.EnsureSecretDir(filepath.Join(d.state, "secrets")); err != nil {
		t.Fatal(err)
	}
	if err := store.WriteSecretFile(filepath.Join(d.state, "secrets"), "s1.json",
		`{"name":"s1","type":"Opaque","data":{"token":"`+secretValue+`"}}`); err != nil {
		t.Fatal(err)
	}

	healthy := fetch(t, d)
	for _, want := range []string{
		`sandman_file_read_total `,
		`sandman_api_requests_total{op="repos.create"} `,
		`sandman_jobs{state="queued"} `,
		`sandman_pipelines{state="failure"} `,
		`sandman_daemon_up 1`,
		`sandman_health_report_ok 1`,
		`sandman_health_status 0`,
		"sandman_alert_status{alert=\"daemon_down\", owner=\"platform-on-call\", runbook=\"docs/operations/runbook-alerts.md#daemon-down\"} 0",
		"sandman_alert_status{alert=\"worker_lease_stale\", owner=\"fleet-on-call\", runbook=\"docs/operations/runbook-alerts.md#worker-lease-stale\"} 0",
		"sandman_alert_status{alert=\"queue_age\", owner=\"platform-on-call\", runbook=\"docs/operations/runbook-alerts.md#queue-age\"} 0",
		"sandman_alert_status{alert=\"failed_chain\", owner=\"pipeline-on-call\", runbook=\"docs/operations/runbook-alerts.md#failed-chain\"} 0",
		"sandman_alert_status{alert=\"backup_age\", owner=\"data-on-call\", runbook=\"docs/operations/runbook-alerts.md#backup-age\"} 0",
		"sandman_alert_status{alert=\"storage_pressure\", owner=\"storage-on-call\", runbook=\"docs/operations/runbook-alerts.md#disk-pressure\"} 0",
		"sandman_alert_status{alert=\"inode_pressure\", owner=\"storage-on-call\", runbook=\"docs/operations/runbook-alerts.md#inode-pressure\"} 0",
		"sandman_alert_status{alert=\"disk_pressure_admissions_paused\", owner=\"storage-on-call\", runbook=\"docs/operations/runbook-alerts.md#disk-pressure-admissions-paused\"} 0",
		"sandman_alert_status{alert=\"quota_waiting\", owner=\"platform-on-call\", runbook=\"docs/operations/runbook-alerts.md#quota-waiting\"} 0",
		"sandman_alert_status{alert=\"notification_delivery_failing\", owner=\"platform-on-call\", runbook=\"docs/operations/runbook-alerts.md#notification-delivery-failing\"} 0",
		"sandman_alert_status{alert=\"backup_schedule_failing\", owner=\"data-on-call\", runbook=\"docs/operations/runbook-alerts.md#backup-schedule-failing\"} 0",
		"sandman_alert_status{alert=\"daemon_shutdown\", owner=\"platform-on-call\", runbook=\"docs/operations/runbook-alerts.md#daemon-shutdown\"} 0",
		`sandman_workers_registered `,
		`sandman_workers_live `,
		`sandman_workers_unavailable 0`,
		`sandman_queue_known 1`,
		`sandman_queued_jobs 0`,
		`sandman_queue_oldest_age_seconds 0`,
		`sandman_failed_chains 0`,
		`sandman_backup_known 1`,
		`sandman_backup_age_seconds `,
		`sandman_backup_last_success_timestamp_seconds `,
		`sandman_storage_known 1`,
		`sandman_storage_used_percent `,
		`sandman_inodes_known 1`,
		`sandman_inodes_used_percent `,
		`sandman_disk_pressure_paused 0`,
		`sandman_disk_pressure_state{state="normal"} 1`,
		`sandman_disk_pressure_reclaim_total 0`,
		`sandman_disk_pressure_reclaim_failures_total 0`,
		`sandman_quota_enabled 0`,
		`sandman_quota_active_jobs 0`,
		`sandman_quota_waiting_jobs 0`,
		`sandman_notifications_enabled 0`,
		`sandman_notifications_pending 0`,
		`sandman_notifications_delivered 0`,
		`sandman_notifications_dead 0`,
		`sandman_worker_drained_hosts 0`,
		`sandman_worker_drain_inflight_jobs 0`,
		`sandman_worker_drain_leases 0`,
		`sandman_backup_schedule_enabled 0`,
		`sandman_backup_schedule_consecutive_failures 0`,
		`sandman_backup_schedule_artifacts 0`,
		`sandman_shutdown_state{state="running"} 1`,
		`sandman_shutdown_inflight_jobs 0`,
		`sandman_shutdown_accepting_work 1`,
		`sandman_job_deadline_expired_total 0`,
	} {
		if !strings.Contains(healthy, want) {
			t.Fatalf("healthy metrics missing %q", want)
		}
	}
	if strings.Contains(healthy, secretValue) {
		t.Fatal("metrics leaked a secret value")
	}

	// Unhealthy fixture: stale worker, old queued job, failed pipeline, old
	// backup. Metrics must show the alert statuses and never leak secrets or
	// host addresses.
	old := now.Add(-2 * time.Hour)
	writeAlertTestJob(t, d, jobRec{
		ID: "queued-metrics", Pipeline: "p", State: stateQueued,
		Started: old.Format(time.RFC3339Nano),
	})
	d.jobsMu.Lock()
	d.running["queued-metrics"] = &runningJob{pipeline: "p", cancelCh: make(chan struct{}), done: make(chan struct{})}
	d.jobsMu.Unlock()
	d.recordBackupSuccess(now.Add(-40 * 24 * time.Hour).Format(time.RFC3339Nano))
	d.hosts.register("worker-stale", "10.20.30.40:9595", nil, nil)
	d.hosts.mu.Lock()
	d.hosts.hosts["worker-stale"].Seen = old.Format(time.RFC3339Nano)
	d.hosts.mu.Unlock()
	if err := d.savePipeline(&pipelineRec{
		Pipeline: client.Pipeline{Name: "failed-pipe"},
		State:    stateFailure,
		Reason:   secretValue,
		Version:  1,
	}); err != nil {
		t.Fatalf("seed failing pipeline: %v", err)
	}

	unhealthy := fetch(t, d)
	for _, want := range []string{
		`sandman_daemon_up 1`,
		`sandman_health_report_ok 1`,
		`sandman_health_status 2`,
		"sandman_alert_status{alert=\"worker_lease_stale\", owner=\"fleet-on-call\", runbook=\"docs/operations/runbook-alerts.md#worker-lease-stale\"} 2",
		"sandman_alert_status{alert=\"queue_age\", owner=\"platform-on-call\", runbook=\"docs/operations/runbook-alerts.md#queue-age\"} 2",
		"sandman_alert_status{alert=\"failed_chain\", owner=\"pipeline-on-call\", runbook=\"docs/operations/runbook-alerts.md#failed-chain\"} 1",
		"sandman_alert_status{alert=\"backup_age\", owner=\"data-on-call\", runbook=\"docs/operations/runbook-alerts.md#backup-age\"} 2",
		`sandman_workers_unavailable 1`,
		`sandman_queued_jobs 1`,
		`sandman_failed_chains 1`,
		`sandman_backup_known 1`,
	} {
		if !strings.Contains(unhealthy, want) {
			t.Fatalf("unhealthy metrics missing %q", want)
		}
	}
	if strings.Contains(unhealthy, secretValue) {
		t.Fatal("unhealthy metrics leaked a secret value")
	}
	if strings.Contains(unhealthy, "10.20.30.40") {
		t.Fatal("metrics leaked a host-private worker address")
	}
	rep, err := d.healthReport(now)
	if err != nil {
		t.Fatalf("healthReport unhealthy: %v", err)
	}
	reportJSON, err := json.Marshal(rep)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(reportJSON), secretValue) {
		t.Fatal("health report leaked a secret value")
	}
	if strings.Contains(string(reportJSON), "10.20.30.40") {
		t.Fatal("health report leaked a host-private worker address")
	}
	if a := findAlert(t, rep, "failed_chain"); a.Reason == "" || !strings.Contains(a.Reason, "failed-pipe") {
		t.Fatalf("failed_chain reason = %+v", a)
	}
}

func TestMetricsUnknownWhenHealthSnapshotFails(t *testing.T) {
	d := newHealthTestDaemon(t)
	// Make collectInterruptedTransactionHealth fail with ENOTDIR.
	if err := os.WriteFile(filepath.Join(d.state, "transactions"), []byte("not a directory"), 0o644); err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	if err := d.metricsH(rec, httptest.NewRequest("GET", "/api/v1/metrics", nil)); err != nil {
		t.Fatalf("metricsH should not fail when health collection fails: %v", err)
	}
	out := rec.Body.String()
	for _, want := range []string{
		`sandman_daemon_up 1`,
		`sandman_health_report_ok 0`,
		"sandman_alert_status{alert=\"daemon_down\", owner=\"platform-on-call\", runbook=\"docs/operations/runbook-alerts.md#daemon-down\"} 3",
		"sandman_alert_status{alert=\"queue_age\", owner=\"platform-on-call\", runbook=\"docs/operations/runbook-alerts.md#queue-age\"} 3",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("fallback metrics missing %q", want)
		}
	}
	if strings.Contains(out, "not a directory") {
		t.Fatal("fallback metrics echoed internal error text")
	}
}
