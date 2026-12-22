package cli

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"sandman/client"
	"sandman/internal/backup"
)

func TestBackupScheduleCLI(t *testing.T) {
	oldAddr := addr
	defer func() { addr = oldAddr }()

	var (
		mu          sync.Mutex
		cfg         = backup.DefaultScheduleConfig()
		runResult   = client.BackupScheduleRunResult{SchemaVersion: 1, Status: "success", Verification: "passed", Artifact: "sandman-backup-a.tar.gz", ArtifactBytes: 123}
		runStatus   = http.StatusOK
		putCount    int
		lastPutBody client.BackupScheduleConfig
	)
	statusResponse := func() client.BackupScheduleStatus {
		return client.BackupScheduleStatus{
			SchemaVersion: client.BackupScheduleSchemaVersion,
			GeneratedAt:   "2026-01-01T00:00:00Z",
			Config:        cfg,
			NextRunAt:     "2026-01-02T00:00:00Z",
			Alert: client.BackupScheduleAlert{
				Code: "backup_schedule", Status: client.AlertStatusHealthy, Severity: client.AlertSeverityInfo,
				Reason: "last backup run succeeded", Owner: "data-on-call", Runbook: "docs/operations/backup.md#alerts",
			},
			Runs:      []client.BackupScheduleRun{},
			Artifacts: []client.BackupScheduleArtifact{{Name: "sandman-backup-a.tar.gz", Bytes: 123, ModifiedAt: "2026-01-01T00:00:00Z"}},
		}
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/backup/schedule/status":
			_ = json.NewEncoder(w).Encode(statusResponse())
		case r.Method == http.MethodPut && r.URL.Path == "/api/v1/backup/schedule":
			var body client.BackupScheduleConfig
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				_ = json.NewEncoder(w).Encode(map[string]string{"error": "invalid request body"})
				return
			}
			putCount++
			lastPutBody = body
			cfg = body
			_ = json.NewEncoder(w).Encode(statusResponse())
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/backup/schedule/run":
			if runStatus != http.StatusOK {
				w.WriteHeader(runStatus)
				_ = json.NewEncoder(w).Encode(map[string]string{"error": "backup already in progress"})
				return
			}
			_ = json.NewEncoder(w).Encode(runResult)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	addr = strings.TrimPrefix(srv.URL, "http://")

	out, err := runCLICommand(t, newBackupScheduleStatusCmd(), "--json")
	if err != nil || !strings.Contains(out, `"schemaVersion"`) || !strings.Contains(out, `"enabled"`) || !strings.Contains(out, `"alert"`) {
		t.Fatalf("status --json: %v out=%s", err, out)
	}
	out, err = runCLICommand(t, newBackupScheduleStatusCmd())
	if err != nil || !strings.Contains(out, "backup schedule") || !strings.Contains(out, "alert: healthy") || !strings.Contains(out, "sandman-backup-a.tar.gz") {
		t.Fatalf("status human: %v out=%s", err, out)
	}

	// Set overlays changed flags on the current config and sends the full config.
	out, err = runCLICommand(t, newBackupScheduleSetCmd(),
		"--enabled", "--interval", "30m", "--retention-count", "4", "--retention-age", "168h", "--max-total-bytes", "1024", "--verify=false")
	if err != nil {
		t.Fatalf("set: %v out=%s", err, out)
	}
	mu.Lock()
	gotCfg := lastPutBody
	mu.Unlock()
	want := client.BackupScheduleConfig{
		Enabled: true, Interval: "30m", RetentionCount: 4, RetentionAge: "168h", MaxTotalBytes: 1024, Verify: false,
	}
	if gotCfg != want {
		t.Fatalf("PUT config = %+v, want %+v", gotCfg, want)
	}
	if !strings.Contains(out, "enabled=true") || !strings.Contains(out, "interval=30m") {
		t.Fatalf("set human output = %s", out)
	}
	// Partial update preserves unspecified fields (enabled stays true).
	if _, err := runCLICommand(t, newBackupScheduleSetCmd(), "--disabled"); err != nil {
		t.Fatalf("disable: %v", err)
	}
	mu.Lock()
	if lastPutBody.Enabled || lastPutBody.Interval != "30m" || lastPutBody.RetentionCount != 4 {
		t.Fatalf("partial set overwrote unspecified fields: %+v", lastPutBody)
	}
	mu.Unlock()

	// Invalid config is rejected locally before any PUT.
	mu.Lock()
	before := putCount
	mu.Unlock()
	if _, err := runCLICommand(t, newBackupScheduleSetCmd(), "--interval", "0s"); err == nil {
		t.Fatal("invalid interval accepted")
	}
	if _, err := runCLICommand(t, newBackupScheduleSetCmd(), "--enabled", "--disabled"); err == nil {
		t.Fatal("mutually exclusive enabled/disabled accepted")
	}
	mu.Lock()
	if putCount != before {
		t.Fatalf("invalid set still sent PUT (%d -> %d)", before, putCount)
	}
	mu.Unlock()

	// run-now success (JSON and human).
	out, err = runCLICommand(t, newBackupScheduleRunNowCmd(), "--json")
	if err != nil || !strings.Contains(out, `"status": "success"`) || !strings.Contains(out, `"artifact": "sandman-backup-a.tar.gz"`) {
		t.Fatalf("run-now --json: %v out=%s", err, out)
	}
	out, err = runCLICommand(t, newBackupScheduleRunNowCmd())
	if err != nil || !strings.Contains(out, "status=success") || !strings.Contains(out, "artifact: sandman-backup-a.tar.gz") {
		t.Fatalf("run-now human: %v out=%s", err, out)
	}

	// run-now failure result is rendered and exits nonzero.
	mu.Lock()
	runResult = client.BackupScheduleRunResult{
		SchemaVersion: 1, Trigger: "manual", Status: "failed", Verification: "failed",
		FailureCode: "verification_failed", Error: "backup verify: corrupt entry", ConsecutiveFailures: 1,
	}
	mu.Unlock()
	out, err = runCLICommand(t, newBackupScheduleRunNowCmd())
	if err == nil || !strings.Contains(err.Error(), "verification_failed") && !strings.Contains(err.Error(), "backup verify") {
		t.Fatalf("failed run-now error = %v out=%s", err, out)
	}
	if !strings.Contains(out, "status=failed") || !strings.Contains(out, "code=verification_failed") {
		t.Fatalf("failed run-now output = %s", out)
	}

	// Concurrent-run 409 maps to a clear CLI error.
	mu.Lock()
	runResult = client.BackupScheduleRunResult{SchemaVersion: 1, Status: "success"}
	runStatus = http.StatusConflict
	mu.Unlock()
	if _, err := runCLICommand(t, newBackupScheduleRunNowCmd()); err == nil || !strings.Contains(err.Error(), "already in progress") {
		t.Fatalf("busy run-now error = %v", err)
	}
}
