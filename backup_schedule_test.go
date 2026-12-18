package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"sandman/client"
	"sandman/internal/backup"
	"sandman/internal/stateinventory"
	"sandman/internal/store"
)

func newBackupScheduleTestDaemon(t *testing.T) (*daemon, string, http.Handler) {
	t.Helper()
	state := t.TempDir()
	d := &daemon{
		state:   state,
		name:    "backup-schedule-test",
		store:   store.New(state),
		running: map[string]*runningJob{},
	}
	t.Cleanup(d.stopBackupScheduler)
	mux := http.NewServeMux()
	d.registerBackupScheduleRoutes(mux)
	return d, state, d.auditHTTP(mux)
}

func scheduleCfg(enabled bool, interval, retentionAge string, count int, maxBytes int64, verify bool) client.BackupScheduleConfig {
	return client.BackupScheduleConfig{
		Enabled:        enabled,
		Interval:       interval,
		RetentionCount: count,
		RetentionAge:   retentionAge,
		MaxTotalBytes:  maxBytes,
		Verify:         verify,
	}
}

func scheduleRequest(t *testing.T, h http.Handler, method, path string, body any) (*httptest.ResponseRecorder, []byte) {
	t.Helper()
	var rdr *bytes.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		rdr = bytes.NewReader(b)
	} else {
		rdr = bytes.NewReader(nil)
	}
	req := httptest.NewRequest(method, path, rdr)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec, rec.Body.Bytes()
}

func putSchedule(t *testing.T, h http.Handler, cfg client.BackupScheduleConfig) (int, client.BackupScheduleStatus, string) {
	t.Helper()
	rec, body := scheduleRequest(t, h, http.MethodPut, "/api/v1/backup/schedule", cfg)
	var st client.BackupScheduleStatus
	if rec.Code == http.StatusOK {
		if err := json.Unmarshal(body, &st); err != nil {
			t.Fatalf("decode PUT schedule: %v (%s)", err, body)
		}
	}
	return rec.Code, st, string(body)
}

func getScheduleStatus(t *testing.T, h http.Handler) (client.BackupScheduleStatus, string) {
	t.Helper()
	rec, body := scheduleRequest(t, h, http.MethodGet, "/api/v1/backup/schedule/status", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET schedule status: status %d body %s", rec.Code, body)
	}
	var st client.BackupScheduleStatus
	if err := json.Unmarshal(body, &st); err != nil {
		t.Fatalf("decode status: %v (%s)", err, body)
	}
	return st, string(body)
}

func runScheduleNow(t *testing.T, h http.Handler) (int, client.BackupScheduleRunResult, string) {
	t.Helper()
	rec, body := scheduleRequest(t, h, http.MethodPost, "/api/v1/backup/schedule/run", nil)
	var res client.BackupScheduleRunResult
	if rec.Code == http.StatusOK {
		if err := json.Unmarshal(body, &res); err != nil {
			t.Fatalf("decode run result: %v (%s)", err, body)
		}
	}
	return rec.Code, res, string(body)
}

func TestBackupScheduleConfigValidationAPI(t *testing.T) {
	_, state, h := newBackupScheduleTestDaemon(t)
	rec, body := scheduleRequest(t, h, http.MethodGet, "/api/v1/backup/schedule", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("initial GET: %d %s", rec.Code, body)
	}
	var st client.BackupScheduleStatus
	if err := json.Unmarshal(body, &st); err != nil {
		t.Fatal(err)
	}
	if st.Config != backup.DefaultScheduleConfig() {
		t.Fatalf("initial config = %+v, want default %+v", st.Config, backup.DefaultScheduleConfig())
	}
	if st.Alert.Code != backupScheduleAlertCode || st.Alert.Status != client.AlertStatusHealthy {
		t.Fatalf("initial alert = %+v", st.Alert)
	}
	if st.Runs == nil || st.Artifacts == nil {
		t.Fatalf("status arrays must be non-nil: runs=%v artifacts=%v", st.Runs, st.Artifacts)
	}

	// Valid update persists strict config with private file permissions.
	want := scheduleCfg(false, "15m", "48h", 3, 4096, true)
	code, updated, raw := putSchedule(t, h, want)
	if code != http.StatusOK {
		t.Fatalf("valid PUT: %d %s", code, raw)
	}
	if updated.Config != want {
		t.Fatalf("updated config = %+v, want %+v", updated.Config, want)
	}
	cfgPath := filepath.Join(state, stateinventory.RootBackups, backupScheduleConfigFileName)
	if fi, err := os.Stat(cfgPath); err != nil {
		t.Fatalf("config file: %v", err)
	} else if got := fi.Mode().Perm(); got != 0o600 {
		t.Fatalf("config mode = %#o, want 0600", got)
	}
	if di, err := os.Stat(filepath.Dir(cfgPath)); err != nil {
		t.Fatal(err)
	} else if got := di.Mode().Perm(); got != 0o700 {
		t.Fatalf("backups dir mode = %#o, want 0700", got)
	}

	// Invalid configurations are rejected 400 and leave the saved config intact.
	invalid := []struct {
		name string
		body any
	}{
		{"empty interval", scheduleCfg(false, "", "48h", 3, 0, true)},
		{"zero interval", scheduleCfg(false, "0s", "48h", 3, 0, true)},
		{"zero retention count", scheduleCfg(false, "1h", "48h", 0, 0, true)},
		{"too many retained", scheduleCfg(false, "1h", "48h", 1001, 0, true)},
		{"zero retention age", scheduleCfg(false, "1h", "0s", 3, 0, true)},
		{"negative max bytes", scheduleCfg(false, "1h", "48h", 3, -1, true)},
		{"oversized max bytes", scheduleCfg(false, "1h", "48h", 3, backup.MaxScheduleTotalBytes+1, true)},
	}
	for _, tc := range invalid {
		t.Run(tc.name, func(t *testing.T) {
			rec, body := scheduleRequest(t, h, http.MethodPut, "/api/v1/backup/schedule", tc.body)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400 (body %s)", rec.Code, body)
			}
			if !strings.Contains(string(body), "error") {
				t.Fatalf("error body = %s", body)
			}
		})
	}
	// Unknown fields and malformed JSON are strict-decode failures.
	rec, body = scheduleRequest(t, h, http.MethodPut, "/api/v1/backup/schedule", map[string]any{
		"enabled": false, "interval": "1h", "retentionCount": 3, "retentionAge": "48h",
		"maxTotalBytes": 0, "verify": true, "intervalMs": 1000,
	})
	if rec.Code != http.StatusBadRequest || strings.Contains(string(body), "intervalMs") {
		t.Fatalf("unknown field: status %d body %s", rec.Code, body)
	}
	rec, _ = scheduleRequest(t, h, http.MethodPut, "/api/v1/backup/schedule", "{not-json")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("malformed body status = %d, want 400", rec.Code)
	}

	got, _ := getScheduleStatus(t, h)
	if got.Config != want {
		t.Fatalf("config after rejected updates = %+v, want %+v", got.Config, want)
	}
}

func TestBackupScheduleRunRetentionVerifyAndStatus(t *testing.T) {
	d, state, h := newBackupScheduleTestDaemon(t)
	if err := d.store.CreateRepo("scheduled-repo"); err != nil {
		t.Fatal(err)
	}
	cfg := scheduleCfg(false, "1h", "720h", 2, 0, true)
	if code, _, raw := putSchedule(t, h, cfg); code != http.StatusOK {
		t.Fatalf("configure: %d %s", code, raw)
	}
	backupsDir := filepath.Join(state, stateinventory.RootBackups)

	// Seed three older scheduler artifacts and non-artifact files.
	now := time.Now().UTC()
	for i, age := range []time.Duration{3 * time.Hour, 2 * time.Hour, time.Hour} {
		name := "sandman-backup-old-" + string(rune('a'+i)) + ".tar.gz"
		p := filepath.Join(backupsDir, name)
		if err := os.WriteFile(p, []byte("old-"+name), 0o600); err != nil {
			t.Fatal(err)
		}
		mt := now.Add(-age)
		if err := os.Chtimes(p, mt, mt); err != nil {
			t.Fatal(err)
		}
	}
	notePath := filepath.Join(backupsDir, "notes.txt")
	if err := os.WriteFile(notePath, []byte("operator note"), 0o600); err != nil {
		t.Fatal(err)
	}

	code, res, raw := runScheduleNow(t, h)
	if code != http.StatusOK {
		t.Fatalf("run-now: %d %s", code, raw)
	}
	if res.Status != backupRunStatusSuccess || res.Verification != backupVerifyPassed {
		t.Fatalf("run result = %+v", res)
	}
	if !backup.IsScheduleArtifactName(res.Artifact) {
		t.Fatalf("artifact name %q is not scheduler-owned", res.Artifact)
	}
	if res.ArtifactBytes <= 0 || res.Pruned != 2 {
		t.Fatalf("artifactBytes=%d pruned=%d, want >0 and 2", res.ArtifactBytes, res.Pruned)
	}
	artifactPath := filepath.Join(backupsDir, res.Artifact)
	f, err := os.Open(artifactPath)
	if err != nil {
		t.Fatalf("open artifact: %v", err)
	}
	if _, err := backup.Verify(f); err != nil {
		t.Fatalf("scheduled archive failed verification: %v", err)
	}
	_ = f.Close()
	if fi, err := os.Stat(artifactPath); err != nil {
		t.Fatal(err)
	} else if got := fi.Mode().Perm(); got != 0o600 {
		t.Fatalf("artifact mode = %#o, want 0600", got)
	}

	// Count retention kept the new artifact plus the newest old artifact,
	// and left config/state/operator files alone.
	entries, err := os.ReadDir(backupsDir)
	if err != nil {
		t.Fatal(err)
	}
	var artifacts []string
	for _, e := range entries {
		if backup.IsScheduleArtifactName(e.Name()) {
			artifacts = append(artifacts, e.Name())
		}
	}
	if len(artifacts) != 2 {
		t.Fatalf("retained artifacts = %v, want 2", artifacts)
	}
	if _, err := os.Stat(notePath); err != nil {
		t.Fatalf("retention removed non-artifact file: %v", err)
	}
	if _, err := os.Stat(filepath.Join(backupsDir, backupScheduleConfigFileName)); err != nil {
		t.Fatalf("retention removed config: %v", err)
	}
	if _, err := os.Stat(filepath.Join(backupsDir, backupScheduleStateFileName)); err != nil {
		t.Fatalf("retention removed state: %v", err)
	}

	st, _ := getScheduleStatus(t, h)
	if st.LastRunStatus != backupRunStatusSuccess || st.LastVerification != backupVerifyPassed {
		t.Fatalf("status = %+v", st)
	}
	if st.LastArtifact != res.Artifact || st.LastArtifactBytes != res.ArtifactBytes || st.ConsecutiveFailures != 0 {
		t.Fatalf("status last artifact/failures = %+v", st)
	}
	if st.Alert.Status != client.AlertStatusHealthy || st.Alert.Severity != client.AlertSeverityInfo {
		t.Fatalf("alert = %+v", st.Alert)
	}
	if len(st.Runs) != 1 || len(st.Artifacts) != 2 || st.Artifacts[0].Name != res.Artifact {
		t.Fatalf("runs=%+v artifacts=%+v", st.Runs, st.Artifacts)
	}
	if lastBackup, _, _ := d.healthTrackerSnapshot(); lastBackup == "" {
		t.Fatal("successful scheduled run did not record the health backup timestamp")
	}
}

func TestBackupScheduleVerificationFailureReporting(t *testing.T) {
	d, state, h := newBackupScheduleTestDaemon(t)
	cfg := scheduleCfg(false, "1h", "720h", 5, 0, true)
	if code, _, raw := putSchedule(t, h, cfg); code != http.StatusOK {
		t.Fatalf("configure: %d %s", code, raw)
	}
	d.setBackupScheduleHooks(backupScheduleHooks{
		beforeVerify: func(path string) {
			// Corrupt the pending archive so the real verifier fails.
			_ = os.Truncate(path, 8)
		},
	})
	code, res, raw := runScheduleNow(t, h)
	if code != http.StatusOK {
		t.Fatalf("run-now failure should return structured 200 result: %d %s", code, raw)
	}
	if res.Status != backupRunStatusFailed || res.FailureCode != backupFailVerification || res.Verification != backupVerifyFailed {
		t.Fatalf("failure result = %+v", res)
	}
	if res.Error == "" || res.Artifact != "" || res.ArtifactBytes != 0 || res.ConsecutiveFailures != 1 {
		t.Fatalf("failure result fields = %+v", res)
	}
	if strings.Contains(raw, state) {
		t.Fatalf("failure response leaked state path: %s", raw)
	}

	// Failed verification publishes nothing and must not advance the health
	// last-successful-backup timestamp.
	st, _ := getScheduleStatus(t, h)
	if len(st.Artifacts) != 0 {
		t.Fatalf("verification failure retained artifacts: %+v", st.Artifacts)
	}
	if st.LastRunStatus != backupRunStatusFailed || st.LastFailureCode != backupFailVerification || st.ConsecutiveFailures != 1 {
		t.Fatalf("status after failure = %+v", st)
	}
	if st.Alert.Status != client.AlertStatusWarning || st.Alert.Severity != client.AlertSeverityWarning {
		t.Fatalf("alert after one failure = %+v", st.Alert)
	}
	if !strings.Contains(st.Alert.Reason, backupFailVerification) {
		t.Fatalf("alert reason = %q", st.Alert.Reason)
	}
	if lastBackup, _, _ := d.healthTrackerSnapshot(); lastBackup != "" {
		t.Fatalf("verification failure recorded health success %q", lastBackup)
	}

	// Second consecutive failure escalates to critical.
	_, res2, _ := runScheduleNow(t, h)
	if res2.ConsecutiveFailures != 2 {
		t.Fatalf("second failure consecutive = %d, want 2", res2.ConsecutiveFailures)
	}
	st, _ = getScheduleStatus(t, h)
	if st.Alert.Status != client.AlertStatusCritical || st.Alert.Severity != client.AlertSeverityCritical {
		t.Fatalf("alert after two failures = %+v", st.Alert)
	}

	// Recovery clears the alert and publishes a verified artifact.
	d.setBackupScheduleHooks(backupScheduleHooks{})
	code, res3, raw := runScheduleNow(t, h)
	if code != http.StatusOK || res3.Status != backupRunStatusSuccess || res3.Verification != backupVerifyPassed {
		t.Fatalf("recovery run: %d %+v %s", code, res3, raw)
	}
	st, _ = getScheduleStatus(t, h)
	if st.ConsecutiveFailures != 0 || st.Alert.Status != client.AlertStatusHealthy || len(st.Artifacts) != 1 {
		t.Fatalf("status after recovery = %+v", st)
	}
	if st.LastFailureCode != backupFailVerification || st.LastFailureAt == "" {
		t.Fatalf("last failure history not retained: %+v", st)
	}

	// Verification disabled is explicit and reported as such.
	cfg.Verify = false
	if code, _, raw := putSchedule(t, h, cfg); code != http.StatusOK {
		t.Fatalf("disable verify: %d %s", code, raw)
	}
	_, res4, _ := runScheduleNow(t, h)
	if res4.Status != backupRunStatusSuccess || res4.Verification != backupVerifyDisabled {
		t.Fatalf("verify-disabled result = %+v", res4)
	}
}

func TestBackupScheduleConcurrentRunPrevention(t *testing.T) {
	d, _, h := newBackupScheduleTestDaemon(t)
	started := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	d.setBackupScheduleHooks(backupScheduleHooks{
		runStarted: func() {
			once.Do(func() { close(started) })
			<-release
		},
	})

	firstDone := make(chan struct {
		code int
		raw  []byte
	}, 1)
	go func() {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/backup/schedule/run", nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		firstDone <- struct {
			code int
			raw  []byte
		}{rec.Code, rec.Body.Bytes()}
	}()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("first backup run did not start")
	}

	code, _, raw := runScheduleNow(t, h)
	if code != http.StatusConflict {
		t.Fatalf("concurrent run-now status = %d, want 409 (body %s)", code, raw)
	}
	if !strings.Contains(raw, "already in progress") {
		t.Fatalf("conflict body = %s", raw)
	}
	st, _ := getScheduleStatus(t, h)
	if !st.Running {
		t.Fatal("status running=false while first run is held")
	}
	close(release)

	var first struct {
		code int
		raw  []byte
	}
	select {
	case first = <-firstDone:
	case <-time.After(5 * time.Second):
		t.Fatal("first backup run did not finish")
	}
	var firstRes client.BackupScheduleRunResult
	if first.code != http.StatusOK {
		t.Fatalf("first run status = %d body %s", first.code, first.raw)
	}
	if err := json.Unmarshal(first.raw, &firstRes); err != nil {
		t.Fatalf("decode first run: %v (%s)", err, first.raw)
	}
	if firstRes.Status != backupRunStatusSuccess {
		t.Fatalf("first run result = %+v", firstRes)
	}
	artifacts, err := d.listBackupScheduleArtifacts()
	if err != nil {
		t.Fatal(err)
	}
	if len(artifacts) != 1 {
		t.Fatalf("artifacts after concurrent calls = %+v, want exactly 1", artifacts)
	}
	st, _ = getScheduleStatus(t, h)
	if st.Running {
		t.Fatal("status still running after completion")
	}
}

func TestBackupScheduleIdempotentRestartAndResume(t *testing.T) {
	state := t.TempDir()
	newDaemon := func() (*daemon, http.Handler) {
		d := &daemon{state: state, name: "restart-test", store: store.New(state), running: map[string]*runningJob{}}
		mux := http.NewServeMux()
		d.registerBackupScheduleRoutes(mux)
		t.Cleanup(d.stopBackupScheduler)
		return d, d.auditHTTP(mux)
	}
	d1, h1 := newDaemon()
	cfg := scheduleCfg(true, "1h", "720h", 5, 0, true)
	if code, _, raw := putSchedule(t, h1, cfg); code != http.StatusOK {
		t.Fatalf("configure: %d %s", code, raw)
	}
	d1.stopBackupScheduler()
	st, _ := getScheduleStatus(t, h1)
	if st.NextRunAt == "" || len(st.Runs) != 0 {
		t.Fatalf("fresh configured schedule = %+v", st)
	}

	// Simulate the daemon being down past a due run: persist a due NextRunAt.
	statePath := filepath.Join(state, stateinventory.RootBackups, backupScheduleStateFileName)
	rewriteNextRun := func(past time.Time) {
		t.Helper()
		b, err := os.ReadFile(statePath)
		if err != nil {
			t.Fatal(err)
		}
		var dec map[string]any
		if err := json.Unmarshal(b, &dec); err != nil {
			t.Fatal(err)
		}
		dec["nextRunAt"] = past.UTC().Format(time.RFC3339Nano)
		nb, err := json.MarshalIndent(dec, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(statePath, nb, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	rewriteNextRun(time.Now().UTC().Add(-time.Hour))

	runStarts := make(chan struct{}, 8)
	d1.setBackupScheduleHooks(backupScheduleHooks{runStarted: func() {
		select {
		case runStarts <- struct{}{}:
		default:
		}
	}})
	// Starting twice must not spawn a second scheduler loop or duplicate runs.
	d1.startBackupScheduler()
	d1.startBackupScheduler()
	select {
	case <-runStarts:
	case <-time.After(3 * time.Second):
		t.Fatal("overdue scheduled run did not start after startup")
	}
	waitScheduleSuccess := func(h http.Handler, wantRuns int) client.BackupScheduleStatus {
		t.Helper()
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			st, _ := getScheduleStatus(t, h)
			if st.LastRunStatus == backupRunStatusSuccess && len(st.Runs) == wantRuns {
				return st
			}
			time.Sleep(5 * time.Millisecond)
		}
		st, _ := getScheduleStatus(t, h)
		t.Fatalf("scheduled run did not complete: %+v", st)
		return client.BackupScheduleStatus{}
	}
	st = waitScheduleSuccess(h1, 1)
	if st.LastRunTrigger != backupRunTriggerScheduled || st.NextRunAt == "" {
		t.Fatalf("scheduled status = %+v", st)
	}
	if next, ok := parseBackupScheduleTime(st.NextRunAt); !ok || !next.After(time.Now().UTC()) {
		t.Fatalf("nextRunAt = %q, want future", st.NextRunAt)
	}
	// No duplicate tick from the second idempotent start call.
	select {
	case <-runStarts:
		t.Fatal("duplicate scheduled run started")
	case <-time.After(60 * time.Millisecond):
	}
	d1.stopBackupScheduler()

	// Restart over the same state: the future NextRunAt is honored and no
	// duplicate run starts on startup.
	d2, h2 := newDaemon()
	restartStarts := make(chan struct{}, 4)
	d2.setBackupScheduleHooks(backupScheduleHooks{runStarted: func() {
		select {
		case restartStarts <- struct{}{}:
		default:
		}
	}})
	d2.startBackupScheduler()
	d2.startBackupScheduler()
	select {
	case <-restartStarts:
		t.Fatal("restart duplicated a scheduled run before NextRunAt")
	case <-time.After(80 * time.Millisecond):
	}
	st2, _ := getScheduleStatus(t, h2)
	if len(st2.Runs) != 1 {
		t.Fatalf("runs after idempotent restart = %d, want 1", len(st2.Runs))
	}
	d2.stopBackupScheduler()

	// Resuming from an overdue durable state runs exactly once.
	rewriteNextRun(time.Now().UTC().Add(-time.Minute))
	d3, h3 := newDaemon()
	resumeStarts := make(chan struct{}, 4)
	d3.setBackupScheduleHooks(backupScheduleHooks{runStarted: func() {
		select {
		case resumeStarts <- struct{}{}:
		default:
		}
	}})
	d3.startBackupScheduler()
	select {
	case <-resumeStarts:
	case <-time.After(3 * time.Second):
		t.Fatal("overdue run did not resume after restart")
	}
	st3 := waitScheduleSuccess(h3, 2)
	if len(st3.Artifacts) != 2 {
		t.Fatalf("artifacts after resume = %+v, want 2", st3.Artifacts)
	}
	d3.stopBackupScheduler()
}

func TestBackupScheduleRedactionAuditAndStateInventory(t *testing.T) {
	d, state, h := newBackupScheduleTestDaemon(t)
	const secretValue = "backup-schedule-top-secret-value"
	if err := os.MkdirAll(filepath.Join(state, stateinventory.RootSecrets), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(state, stateinventory.RootSecrets, "s.json"), []byte(`{"data":{"token":"`+secretValue+`"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := scheduleCfg(false, "1h", "720h", 5, 0, true)
	if code, _, raw := putSchedule(t, h, cfg); code != http.StatusOK {
		t.Fatalf("configure: %d %s", code, raw)
	}
	code, res, raw := runScheduleNow(t, h)
	if code != http.StatusOK || res.Status != backupRunStatusSuccess {
		t.Fatalf("run-now: %d %+v %s", code, res, raw)
	}

	st, statusRaw := getScheduleStatus(t, h)
	if strings.Contains(statusRaw, secretValue) {
		t.Fatal("schedule status leaked secret value")
	}
	if strings.Contains(statusRaw, state) {
		t.Fatalf("schedule status leaked state directory path: %s", statusRaw)
	}
	if st.LastArtifact == "" || strings.ContainsAny(st.LastArtifact, `/\`) {
		t.Fatalf("last artifact should be a basename: %q", st.LastArtifact)
	}

	// The scheduled archive itself inherits the backup confidentiality
	// contract (secrets excluded).
	f, err := os.Open(filepath.Join(state, stateinventory.RootBackups, res.Artifact))
	if err != nil {
		t.Fatal(err)
	}
	archiveBytes, err := os.ReadFile(filepath.Join(state, stateinventory.RootBackups, res.Artifact))
	_ = f.Close()
	if err != nil {
		t.Fatal(err)
	}
	files := backupFilesForTest(t, archiveBytes)
	for path, data := range files {
		if strings.Contains(path, "secrets") || strings.Contains(string(data), secretValue) {
			t.Fatalf("scheduled archive entry %q leaked secret material", path)
		}
	}
	listedConfig := false
	for path := range files {
		if path == stateinventory.RootBackups+"/"+backupScheduleConfigFileName {
			listedConfig = true
		}
		if strings.HasPrefix(path, stateinventory.RootBackups+"/") && strings.HasSuffix(path, ".tar.gz") {
			t.Fatalf("backup archive recursively included scheduled archive %q", path)
		}
	}
	if !listedConfig {
		t.Fatal("backup archive did not include backups/config.json")
	}

	// Audit trail records the schedule mutations with no secrets/body/path.
	auditBytes, err := os.ReadFile(d.auditLogPath())
	if err != nil {
		t.Fatalf("read audit log: %v", err)
	}
	auditRaw := string(auditBytes)
	for _, want := range []string{"backup.schedule.set", "backup.schedule.run"} {
		if !strings.Contains(auditRaw, want) {
			t.Errorf("audit log missing operation %q: %s", want, auditRaw)
		}
	}
	for _, leak := range []string{secretValue, state, "maxTotalBytes", "retentionCount"} {
		if strings.Contains(auditRaw, leak) {
			t.Errorf("audit log leaked %q: %s", leak, auditRaw)
		}
	}

	// Every top-level state directory written by the scheduler is declared
	// by the central ownership registry.
	entries, err := os.ReadDir(state)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if stateinventory.IsIgnoredTopLevel(e.Name()) {
			continue
		}
		if _, ok := stateinventory.Lookup(e.Name()); !ok {
			t.Fatalf("scheduler created undeclared state root %q", e.Name())
		}
	}
	if _, ok := stateinventory.Lookup(stateinventory.RootBackups); !ok {
		t.Fatal("backups state root is not declared")
	}
}

func TestBackupScheduleCorruptStateAndConfigRecovery(t *testing.T) {
	_, state, h := newBackupScheduleTestDaemon(t)
	backupsDir := filepath.Join(state, stateinventory.RootBackups)
	if err := os.MkdirAll(backupsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	// Corrupt observation state is logged and safely treated as empty.
	if err := os.WriteFile(filepath.Join(backupsDir, backupScheduleStateFileName), []byte("{corrupt"), 0o600); err != nil {
		t.Fatal(err)
	}
	st, _ := getScheduleStatus(t, h)
	if len(st.Runs) != 0 || st.LastRunStatus != "" {
		t.Fatalf("corrupt state not reset: %+v", st)
	}
	// Corrupt config fails closed with a generic error and no path leak, and
	// a valid PUT repairs it.
	if err := os.WriteFile(filepath.Join(backupsDir, backupScheduleConfigFileName), []byte("{corrupt"), 0o600); err != nil {
		t.Fatal(err)
	}
	rec, body := scheduleRequest(t, h, http.MethodGet, "/api/v1/backup/schedule/status", nil)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("corrupt config status = %d, want 500 (body %s)", rec.Code, body)
	}
	if strings.Contains(string(body), state) {
		t.Fatalf("corrupt config error leaked state path: %s", body)
	}
	cfg := scheduleCfg(false, "2h", "48h", 2, 0, true)
	if code, got, raw := putSchedule(t, h, cfg); code != http.StatusOK || got.Config != cfg {
		t.Fatalf("repair PUT: %d %+v %s", code, got, raw)
	}
}
