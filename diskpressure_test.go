package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"sandman/client"
	"sandman/internal/store"
)

func newDiskPressureTestDaemon(t *testing.T, state string) *daemon {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(state, "logs"), 0o755); err != nil {
		t.Fatal(err)
	}
	return &daemon{
		state: state, name: "disk-pressure-test", store: store.New(state),
		hosts: newHostRegistry(time.Minute), runner: &blockingRunner{},
		running: map[string]*runningJob{},
	}
}

func setSyntheticDiskPressureStorage(t *testing.T, d *daemon, total, free int64, known bool) {
	t.Helper()
	sh := client.StorageHealth{Known: known, TotalBytes: total, FreeBytes: free}
	if known && total > 0 {
		sh.UsedPercent = float64(total-free) / float64(total) * 100
	}
	d.runtime().storageHealthFn = func() client.StorageHealth { return sh }
}

func TestDiskPressureConfigAPIValidationAndPersistence(t *testing.T) {
	state := t.TempDir()
	d := newDiskPressureTestDaemon(t, state)
	setSyntheticDiskPressureStorage(t, d, 1000, 500, true)
	mux := http.NewServeMux()
	d.registerDiskPressureRoutes(mux)
	h := d.auditHTTP(mux)

	rec, body := diskPressureHTTP(t, h, http.MethodGet, "/api/v1/disk-pressure/status", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("initial disk pressure status = %d %s", rec.Code, body)
	}
	var st client.DiskPressureStatus
	if err := json.Unmarshal(body, &st); err != nil {
		t.Fatal(err)
	}
	if st.Enabled || st.State != client.DiskPressureStateNormal || st.PausedAdmissions ||
		st.Config.WarningPercent != 85 || st.Config.CriticalPercent != 92 || st.Config.ResumePercent != 80 {
		t.Fatalf("initial disk pressure status = %+v", st)
	}

	valid := `{"enabled":true,"warningPercent":90,"criticalPercent":95,"resumePercent":85,"minFreeBytes":100,"reclaimMode":"none","reclaimInterval":"10m"}`
	rec, body = diskPressureHTTP(t, h, http.MethodPut, "/api/v1/disk-pressure", valid)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT disk pressure = %d %s", rec.Code, body)
	}
	if err := json.Unmarshal(body, &st); err != nil {
		t.Fatal(err)
	}
	if !st.Enabled || st.Storage.UsedPercent != 50 || st.Config.MinFreeBytes != 100 ||
		st.Config.ReclaimMode != "none" || st.Config.ReclaimInterval != "10m" || st.State != client.DiskPressureStateNormal {
		t.Fatalf("saved disk pressure status = %+v", st)
	}
	// MinFreeBytes triggers critical pressure even below percent warning.
	setSyntheticDiskPressureStorage(t, d, 100000, 50, true)
	rec, body = diskPressureHTTP(t, h, http.MethodGet, "/api/v1/disk-pressure", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET disk pressure = %d %s", rec.Code, body)
	}
	if err := json.Unmarshal(body, &st); err != nil {
		t.Fatal(err)
	}
	if st.State != client.DiskPressureStateCritical || !st.PausedAdmissions || len(st.Alerts) == 0 || st.Alerts[0].Status != "critical" {
		t.Fatalf("min-free critical status = %+v", st)
	}

	invalid := []string{
		`{"enabled":true,"warningPercent":80,"criticalPercent":90,"resumePercent":80}`,
		`{"enabled":true,"warningPercent":90,"criticalPercent":101,"resumePercent":80}`,
		`{"enabled":true,"warningPercent":90,"criticalPercent":95,"resumePercent":80,"minFreeBytes":-1}`,
		`{"enabled":true,"warningPercent":90,"criticalPercent":95,"resumePercent":80,"reclaimMode":"sometimes"}`,
		`{"enabled":true,"warningPercent":90,"criticalPercent":95,"resumePercent":80,"reclaimInterval":"soon"}`,
		`{"schemaVersion":2,"enabled":true}`,
		`{"enabled":true,"unknown":1}`,
		`{"enabled":true} trailing`,
	}
	for _, raw := range invalid {
		rec, body := diskPressureHTTP(t, h, http.MethodPut, "/api/v1/disk-pressure", raw)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("invalid disk pressure config %s = %d %s", raw, rec.Code, body)
		}
	}

	// Config and state survive restart.
	restarted := newDiskPressureTestDaemon(t, state)
	setSyntheticDiskPressureStorage(t, restarted, 100000, 50, true)
	restartedSt, err := restarted.diskPressureStatusNow()
	if err != nil {
		t.Fatal(err)
	}
	if !restartedSt.Enabled || restartedSt.Config.CriticalPercent != 95 || restartedSt.State != client.DiskPressureStateCritical {
		t.Fatalf("restarted disk pressure status = %+v", restartedSt)
	}
}

func diskPressureHTTP(t *testing.T, h http.Handler, method, path, body string) (*httptest.ResponseRecorder, []byte) {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec, rec.Body.Bytes()
}

func TestDiskPressureHysteresisPauseSafeReclaimFaultAndRecovery(t *testing.T) {
	state := t.TempDir()
	d := newDiskPressureTestDaemon(t, state)
	// Protected authoritative state: a commit and a terminal job record.
	commitTestFiles(t, d.store, "protect", "master", map[string]string{"data.txt": "protected"})
	if _, err := d.store.StartCommit("open-protect", "master", ""); err != nil {
		t.Fatal(err)
	}
	rec := &jobRec{ID: "protected-job", Pipeline: "protect", State: stateSuccess, Started: "2026-12-18T00:00:00Z", Finished: "2026-12-18T00:00:01Z"}
	if err := d.saveJob(rec); err != nil {
		t.Fatal(err)
	}
	scratchDir := filepath.Join(state, "jobs", "protected-job", "in")
	if err := os.MkdirAll(scratchDir, 0o755); err != nil {
		t.Fatal(err)
	}
	scratchFile := filepath.Join(scratchDir, "old-scratch")
	if err := os.WriteFile(scratchFile, []byte("scratch"), 0o644); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-48 * time.Hour)
	if err := os.Chtimes(scratchFile, old, old); err != nil {
		t.Fatal(err)
	}
	d.jobRetention = time.Hour
	d.jobViewRetention = time.Hour

	if _, err := d.setDiskPressureConfig(client.DiskPressureConfig{
		SchemaVersion: 1, Enabled: true,
		WarningPercent: 85, CriticalPercent: 92, ResumePercent: 80,
		ReclaimMode: "auto", ReclaimInterval: "1m",
	}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()

	// Warning threshold without reclaim allowed yet.
	setSyntheticDiskPressureStorage(t, d, 1000, 140, true) // 86%
	st, err := d.evaluateDiskPressure(now, false, false)
	if err != nil {
		t.Fatal(err)
	}
	if st.State != client.DiskPressureStateWarning || st.PausedAdmissions || st.Alerts[0].Status != "warning" {
		t.Fatalf("warning status = %+v", st)
	}
	// Hysteresis: 82% stays warning (above resume 80), 79% recovers to normal.
	setSyntheticDiskPressureStorage(t, d, 1000, 180, true)
	st, err = d.evaluateDiskPressure(now.Add(time.Second), false, false)
	if err != nil || st.State != client.DiskPressureStateWarning {
		t.Fatalf("hysteresis status = %+v err=%v", st, err)
	}
	setSyntheticDiskPressureStorage(t, d, 1000, 210, true)
	st, err = d.evaluateDiskPressure(now.Add(2*time.Second), false, false)
	if err != nil || st.State != client.DiskPressureStateNormal || st.PausedAdmissions {
		t.Fatalf("recovery status = %+v err=%v", st, err)
	}

	// Warning with reclaim allowed triggers safe retention/GC cleanup; the
	// old scratch disappears while protected job/commit state survives.
	setSyntheticDiskPressureStorage(t, d, 1000, 140, true)
	st, err = d.evaluateDiskPressure(now.Add(3*time.Second), true, false)
	if err != nil {
		t.Fatal(err)
	}
	if st.LastReclaim == nil || st.ReclaimCount != 1 || st.LastReclaim.Trigger != client.DiskPressureStateWarning {
		t.Fatalf("warning reclaim status = %+v", st)
	}
	if _, err := os.Stat(scratchFile); !os.IsNotExist(err) {
		t.Fatalf("old scratch was not safely reclaimed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(state, "jobs", "protected-job", "job.json")); err != nil {
		t.Fatalf("protected job record was lost: %v", err)
	}
	if _, err := os.Stat(filepath.Join(state, "repos", "protect")); err != nil {
		t.Fatalf("protected repository was lost: %v", err)
	}

	// Critical pressure pauses new admissions with structured evidence.
	setSyntheticDiskPressureStorage(t, d, 1000, 70, true) // 93%
	st, err = d.evaluateDiskPressure(now.Add(4*time.Second), false, false)
	if err != nil || st.State != client.DiskPressureStateCritical || !st.PausedAdmissions || st.Alerts[0].Status != "critical" {
		t.Fatalf("critical status = %+v err=%v", st, err)
	}
	createDeadlineTestPipeline(t, d, "disk-pause", "", "")
	job := waitTerminalJob(t, d, "disk-pause")
	if job.State != stateFailure || !strings.Contains(job.Reason, "disk_pressure_paused") ||
		job.DiskPressure == nil || !job.DiskPressure.Paused || job.DiskPressure.State != client.DiskPressureStateCritical ||
		job.DiskPressure.UsedPercent < 92 {
		t.Fatalf("paused job = %+v", job)
	}
	waitForJobCleanup(t, d, "paused job left running handle", func() bool {
		return d.countRunningJobs() == 0
	})
	health, err := d.healthReport(now)
	if err != nil {
		t.Fatal(err)
	}
	if health.DiskPressureState != client.DiskPressureStateCritical || !health.AdmissionsPaused {
		t.Fatalf("health disk pressure fields = state=%q paused=%t", health.DiskPressureState, health.AdmissionsPaused)
	}

	// Reclaim failure is recorded and leaves protected/still-present state
	// untouched; the daemon stays paused.
	d.runtime().diskPressureReclaimFn = func(time.Time) (client.RetentionApplyResult, error) {
		return client.RetentionApplyResult{}, errors.New("injected reclaim failure")
	}
	st, err = d.evaluateDiskPressure(now.Add(2*time.Minute), true, false)
	if err != nil {
		t.Fatal(err)
	}
	if st.ReclaimFailures != 1 || st.LastReclaim == nil || !strings.Contains(st.LastReclaim.Error, "injected reclaim failure") ||
		st.State != client.DiskPressureStateCritical || !st.PausedAdmissions {
		t.Fatalf("reclaim failure status = %+v", st)
	}
	if _, err := os.Stat(filepath.Join(state, "jobs", "protected-job", "job.json")); err != nil {
		t.Fatalf("protected job lost during reclaim failure: %v", err)
	}

	// Clear the fault and recover; admissions resume.
	d.runtime().diskPressureReclaimFn = nil
	setSyntheticDiskPressureStorage(t, d, 1000, 250, true) // 75%
	st, err = d.evaluateDiskPressure(now.Add(3*time.Minute), true, false)
	if err != nil || st.State != client.DiskPressureStateNormal || st.PausedAdmissions || st.Alerts[0].Status != "healthy" {
		t.Fatalf("post-fault recovery status = %+v err=%v", st, err)
	}
	probe := &jobRec{ID: "recovery-probe", Pipeline: "disk-pause"}
	if err := (daemonJobDiskPressure{d: d}).Check(pipelineRec{Pipeline: client.Pipeline{Name: "disk-pause"}}, probe); err != nil {
		t.Fatalf("admission remained paused after recovery: %v", err)
	}
	if probe.DiskPressure != nil {
		t.Fatalf("recovered admission recorded pause decision: %+v", probe.DiskPressure)
	}

	// Manual reclaim endpoint always runs safe retention and records trigger.
	reclaimMux := http.NewServeMux()
	d.registerDiskPressureRoutes(reclaimMux)
	httpRec, httpBody := diskPressureHTTP(t, d.auditHTTP(reclaimMux), http.MethodPost, "/api/v1/disk-pressure/reclaim", "")
	if httpRec.Code != http.StatusOK || !strings.Contains(string(httpBody), `"trigger":"manual"`) {
		t.Fatalf("manual reclaim = %d %s", httpRec.Code, httpBody)
	}
}
