package main

import (
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"sandman/client"
)

func TestLifecycleAlertRules(t *testing.T) {
	now := time.Now().UTC()
	cases := []struct {
		name       string
		code       string
		wantStatus string
		mutate     func(*client.HealthReport)
	}{
		{
			name: "disk pressure paused critical", code: "disk_pressure_admissions_paused",
			wantStatus: client.AlertStatusCritical,
			mutate: func(r *client.HealthReport) {
				r.DiskPressureState = client.DiskPressureStateCritical
				r.AdmissionsPaused = true
			},
		},
		{
			name: "disk pressure warning", code: "disk_pressure_admissions_paused",
			wantStatus: client.AlertStatusWarning,
			mutate: func(r *client.HealthReport) {
				r.DiskPressureState = client.DiskPressureStateWarning
			},
		},
		{
			name: "disk pressure unknown", code: "disk_pressure_admissions_paused",
			wantStatus: client.AlertStatusUnknown,
			mutate: func(r *client.HealthReport) {
				r.DiskPressureState = client.DiskPressureStateUnknown
			},
		},
		{
			name: "quota waiting warning", code: "quota_waiting",
			wantStatus: client.AlertStatusWarning,
			mutate: func(r *client.HealthReport) {
				r.QuotaEnabled = true
				r.QuotaWaitingJobs = 2
				r.QuotaActiveJobs = 1
			},
		},
		{
			name: "notification dead critical", code: "notification_delivery_failing",
			wantStatus: client.AlertStatusCritical,
			mutate: func(r *client.HealthReport) {
				r.NotificationsEnabled = true
				r.NotificationDead = 1
				r.NotificationPending = 2
			},
		},
		{
			name: "notification pending warning", code: "notification_delivery_failing",
			wantStatus: client.AlertStatusWarning,
			mutate: func(r *client.HealthReport) {
				r.NotificationsEnabled = true
				r.NotificationPending = 1
			},
		},
		{
			name: "backup schedule warning", code: "backup_schedule_failing",
			wantStatus: client.AlertStatusWarning,
			mutate: func(r *client.HealthReport) {
				r.BackupScheduleEnabled = true
				r.BackupScheduleFailures = 1
			},
		},
		{
			name: "backup schedule critical", code: "backup_schedule_failing",
			wantStatus: client.AlertStatusCritical,
			mutate: func(r *client.HealthReport) {
				r.BackupScheduleEnabled = true
				r.BackupScheduleFailures = 3
			},
		},
		{
			name: "shutdown draining warning", code: "daemon_shutdown",
			wantStatus: client.AlertStatusWarning,
			mutate: func(r *client.HealthReport) {
				r.ShutdownState = shutdownStateDraining
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rep := alertFixtureBase(now)
			tc.mutate(&rep)
			classifyHealth(&rep, now)
			a := findAlert(t, rep, tc.code)
			if a.Status != tc.wantStatus || a.Reason == "" {
				t.Fatalf("alert %s = %+v, want status %s", tc.code, a, tc.wantStatus)
			}
		})
	}
}

func TestLifecycleMetricsGaugesAndLabels(t *testing.T) {
	state := t.TempDir()
	d := newDiskPressureTestDaemon(t, state)
	setSyntheticDiskPressureStorage(t, d, 1000, 50, true)
	if _, err := d.setDiskPressureConfig(client.DiskPressureConfig{
		SchemaVersion: 1, Enabled: true, WarningPercent: 85, CriticalPercent: 92, ResumePercent: 80,
		ReclaimMode: "none", ReclaimInterval: "1m",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.setQuotaConfig(client.QuotaConfig{
		SchemaVersion: 1, Enabled: true, DefaultAdmission: "refuse",
		Fleet: client.QuotaLimits{Concurrency: 2},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.setNotificationConfig(client.NotificationConfig{
		SchemaVersion: 1, Enabled: true, MaxAttempts: 3, RetryBaseDelay: "1s", RetryMaxDelay: "5s",
		Integrations: []client.NotificationIntegration{},
	}); err != nil {
		t.Fatal(err)
	}
	d.runtime().deadlineExpiredTotal.Add(2)
	rec := httptest.NewRecorder()
	if err := d.metricsH(rec, httptest.NewRequest("GET", "/api/v1/metrics", nil)); err != nil {
		t.Fatalf("metricsH: %v", err)
	}
	out := rec.Body.String()
	for _, want := range []string{
		`sandman_disk_pressure_paused 1`,
		`sandman_disk_pressure_state{state="critical"} 1`,
		`sandman_disk_pressure_reclaim_total 0`,
		`sandman_quota_enabled 1`,
		`sandman_notifications_enabled 1`,
		`sandman_job_deadline_expired_total 2`,
		"sandman_alert_status{alert=\"disk_pressure_admissions_paused\", owner=\"storage-on-call\", runbook=\"docs/operations/runbook-alerts.md#disk-pressure-admissions-paused\"} 2",
		`sandman_shutdown_state{state="running"} 1`,
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("lifecycle metrics missing %q\n%s", want, out)
		}
	}
}
