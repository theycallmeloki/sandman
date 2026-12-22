package cli

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"

	"sandman/client"
)

func healthyTestReport() client.HealthReport {
	return client.HealthReport{
		SchemaVersion:             client.HealthSchemaVersion,
		GeneratedAt:               "2026-12-15T00:00:00Z",
		Status:                    client.HealthStatusHealthy,
		Daemon:                    client.DaemonHealth{Name: "doc-daemon", Version: "v0.3.11"},
		InterruptedTransactionIDs: []string{},
		Pipelines:                 client.PipelinesHealth{Failing: []string{}},
		ReclaimableStorage:        client.ReclaimableStorage{Known: true},
		Storage:                   client.StorageHealth{Known: true, TotalBytes: 1 << 30, FreeBytes: 1 << 29, UsedPercent: 50},
		ProducerDispositions: client.ProducerDispositionDiagnostics{
			Known:        true,
			Samples:      []client.DispositionDiagnosticSample{},
			Remediations: []client.DispositionRemediation{},
		},
		Issues: []client.HealthIssue{},
	}
}

// runDoctorBinary runs the real built CLI against an in-process API server.
func runDoctorBinary(t *testing.T, h http.Handler, extraEnv []string, args ...string) (string, string, int) {
	t.Helper()
	ts := httptest.NewServer(h)
	defer ts.Close()
	full := append([]string{"-addr", strings.TrimPrefix(ts.URL, "http://")}, args...)
	cmd := exec.Command(binPath, full...)
	cmd.Env = append(os.Environ(), extraEnv...)
	var outB, errB bytes.Buffer
	cmd.Stdout = &outB
	cmd.Stderr = &errB
	err := cmd.Run()
	code := 0
	if err != nil {
		ee, ok := err.(*exec.ExitError)
		if !ok {
			t.Fatalf("running %v: %v", args, err)
		}
		code = ee.ExitCode()
	}
	return outB.String(), errB.String(), code
}

func healthHandler(t *testing.T, rep client.HealthReport) http.Handler {
	t.Helper()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "GET" && r.URL.Path == "/api/v1/health":
			w.Header().Set("Content-Type", "application/json")
			if err := json.NewEncoder(w).Encode(rep); err != nil {
				t.Errorf("encode health: %v", err)
			}
		case r.Method == "POST" && r.URL.Path == "/api/v1/check":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":"true"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"no such endpoint"}`))
		}
	})
}

func TestDoctorHealthyEmptyDaemon(t *testing.T) {
	h := healthHandler(t, healthyTestReport())
	out, errOut, code := runDoctorBinary(t, h, nil, "doctor")
	if code != 0 {
		t.Fatalf("doctor exit %d stderr=%q stdout=%q", code, errOut, out)
	}
	for _, want := range []string{"doc-daemon", "healthy", "hosts", "pipelines", "deliveries", "backup", "storage"} {
		if !strings.Contains(out, want) {
			t.Fatalf("doctor output = %q, missing %q", out, want)
		}
	}
	if !strings.Contains(out, "none recorded") {
		t.Fatalf("doctor output = %q, want explicit no-backup state", out)
	}

	out, errOut, code = runDoctorBinary(t, h, nil, "doctor", "--json")
	if code != 0 {
		t.Fatalf("doctor --json exit %d stderr=%q", code, errOut)
	}
	var rep client.HealthReport
	if err := json.Unmarshal([]byte(out), &rep); err != nil {
		t.Fatalf("doctor --json not a health report: %v (%q)", err, out)
	}
	if rep.SchemaVersion != client.HealthSchemaVersion || rep.Status != client.HealthStatusHealthy ||
		rep.PendingDeliveries != 0 || rep.UnavailableWorkers != 0 || !rep.ReclaimableStorage.Known {
		t.Fatalf("doctor --json report = %+v", rep)
	}
	if rep.LastSuccessfulBackup != nil {
		t.Fatalf("healthy empty doctor fabricated last backup: %v", rep.LastSuccessfulBackup)
	}
}

func TestCheckHealthOutputAndJSON(t *testing.T) {
	h := healthHandler(t, healthyTestReport())
	out, errOut, code := runDoctorBinary(t, h, nil, "check")
	if code != 0 {
		t.Fatalf("check exit %d stderr=%q", code, errOut)
	}
	for _, want := range []string{"ok", "status: healthy", "pending deliveries: 0", "interrupted transactions: 0", "last successful backup: none"} {
		if !strings.Contains(out, want) {
			t.Fatalf("check output = %q, missing %q", out, want)
		}
	}
	out, errOut, code = runDoctorBinary(t, h, nil, "check", "--json")
	if code != 0 {
		t.Fatalf("check --json exit %d stderr=%q", code, errOut)
	}
	var rep client.HealthReport
	if err := json.Unmarshal([]byte(out), &rep); err != nil {
		t.Fatalf("check --json not JSON: %v (%q)", err, out)
	}
	if rep.Status != client.HealthStatusHealthy || rep.SchemaVersion != client.HealthSchemaVersion {
		t.Fatalf("check --json = %+v", rep)
	}
}

func unhealthyTestReport() client.HealthReport {
	rep := healthyTestReport()
	rep.Status = client.HealthStatusCritical
	rep.PendingDeliveries = 3
	rep.PendingCommitDeliveries = 2
	rep.PendingTriggerDeliveries = 1
	rep.OldestUndeliveredRevision = &client.UndeliveredRevision{
		Kind: "commit", Repo: "src", Branch: "master", CommitID: "abc123", CreatedAt: "2026-12-14T00:00:00Z", AgeSeconds: 3600,
	}
	rep.InterruptedTransactions = 1
	rep.InterruptedTransactionIDs = []string{"tx-1"}
	rep.OrphanedCommits = 2
	rep.StaleOpenCommits = 4
	rep.OldestOpenCommit = &client.OpenCommit{Repo: "src", Branch: "master", CommitID: "def456", AgeSeconds: 100000}
	rep.UnavailableWorkers = 1
	rep.FailedMetadataWrites = 5
	rep.LastSuccessfulBackup = new("2026-12-10T00:00:00Z")
	rep.LastSuccessfulBackupAgeSeconds = new(int64(90000))
	rep.Pipelines = client.PipelinesHealth{Total: 3, Running: 1, Failed: 1, Failing: []string{"broken"}}
	rep.ReclaimableStorage = client.ReclaimableStorage{Known: true, Bytes: 123456, Objects: 7}
	rep.Issues = []client.HealthIssue{{Severity: "critical", Code: "pending_deliveries", Message: "3 pending"}}
	return rep
}

func TestDoctorUnhealthyIndicatorsAndExitMode(t *testing.T) {
	h := healthHandler(t, unhealthyTestReport())
	out, errOut, code := runDoctorBinary(t, h, nil, "doctor", "--json")
	if code != 0 {
		t.Fatalf("doctor --json without fail flag exit %d stderr=%q", code, errOut)
	}
	var rep client.HealthReport
	if err := json.Unmarshal([]byte(out), &rep); err != nil {
		t.Fatalf("doctor --json: %v (%q)", err, out)
	}
	if rep.Status != client.HealthStatusCritical || rep.PendingDeliveries != 3 || rep.PendingCommitDeliveries != 2 ||
		rep.PendingTriggerDeliveries != 1 || rep.InterruptedTransactions != 1 || rep.OrphanedCommits != 2 ||
		rep.StaleOpenCommits != 4 || rep.UnavailableWorkers != 1 || rep.FailedMetadataWrites != 5 ||
		rep.ReclaimableStorage.Bytes != 123456 || rep.OldestUndeliveredRevision == nil ||
		rep.OldestUndeliveredRevision.CommitID != "abc123" || rep.OldestOpenCommit == nil ||
		rep.LastSuccessfulBackup == nil || rep.LastSuccessfulBackupAgeSeconds == nil ||
		*rep.LastSuccessfulBackupAgeSeconds != 90000 {
		t.Fatalf("unhealthy doctor JSON = %+v", rep)
	}
	if len(rep.Pipelines.Failing) != 1 || rep.Pipelines.Failing[0] != "broken" {
		t.Fatalf("pipeline fields = %+v", rep.Pipelines)
	}

	out, errOut, code = runDoctorBinary(t, h, nil, "doctor")
	if code != 0 {
		t.Fatalf("doctor human exit %d stderr=%q", code, errOut)
	}
	for _, want := range []string{"critical", "3 pending", "1 interrupted", "2 orphaned", "4 stale", "1 unavailable", "5 failed", "src@master:abc123", "broken"} {
		if !strings.Contains(out, want) {
			t.Fatalf("doctor human output = %q, missing %q", out, want)
		}
	}

	out, errOut, code = runDoctorBinary(t, h, nil, "doctor", "--fail-on-critical")
	if code != doctorCriticalExitCode {
		t.Fatalf("doctor --fail-on-critical exit %d, want %d (stdout %q stderr %q)", code, doctorCriticalExitCode, out, errOut)
	}
	if !strings.Contains(errOut, "critical conditions present") {
		t.Fatalf("doctor fail stderr = %q", errOut)
	}

	// --json with --fail-on-critical still emits the report before exiting.
	out, _, code = runDoctorBinary(t, h, nil, "doctor", "--json", "--fail-on-critical")
	if code != doctorCriticalExitCode {
		t.Fatalf("doctor --json --fail-on-critical exit %d, want %d", code, doctorCriticalExitCode)
	}
	if err := json.Unmarshal([]byte(out), &rep); err != nil {
		t.Fatalf("doctor --json --fail-on-critical output not JSON: %v (%q)", err, out)
	}
}

func TestDoctorDegradedDoesNotFailCriticalGate(t *testing.T) {
	rep := healthyTestReport()
	rep.Status = client.HealthStatusDegraded
	rep.ReclaimableStorage = client.ReclaimableStorage{Known: true, Bytes: 100 << 20, Objects: 2}
	rep.Issues = []client.HealthIssue{{Severity: "warning", Code: "reclaimable_storage", Message: "reclaimable"}}
	out, errOut, code := runDoctorBinary(t, healthHandler(t, rep), nil, "doctor", "--fail-on-critical")
	if code != 0 {
		t.Fatalf("degraded doctor --fail-on-critical exit %d, want 0 (stdout %q stderr %q)", code, out, errOut)
	}
	if !strings.Contains(out, "degraded") {
		t.Fatalf("doctor output = %q, want degraded", out)
	}
}

func TestDoctorUnavailableAndSecretRedaction(t *testing.T) {
	const password = "doctor-auth-secret-value"
	rep := healthyTestReport()
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, p, ok := r.BasicAuth()
		if !ok || u != "doctor" || p != password {
			w.Header().Set("WWW-Authenticate", `Basic realm="sandman"`)
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"unauthorized"}`))
			return
		}
		if r.Method == "GET" && r.URL.Path == "/api/v1/health" {
			_ = json.NewEncoder(w).Encode(rep)
			return
		}
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":"no such endpoint"}`))
	})
	env := []string{"SANDMAN_AUTH_USER=doctor", "SANDMAN_AUTH_PASSWORD=" + password}
	out, errOut, code := runDoctorBinary(t, h, env, "doctor", "--json")
	if code != 0 {
		t.Fatalf("doctor with auth exit %d stderr=%q", code, errOut)
	}
	if strings.Contains(out, password) || strings.Contains(errOut, password) {
		t.Fatalf("doctor output leaked auth secret: stdout=%q stderr=%q", out, errOut)
	}

	// A closed port is an unavailable daemon: nonzero exit, no fabricated
	// healthy report.
	ts := httptest.NewServer(http.NotFoundHandler())
	dead := strings.TrimPrefix(ts.URL, "http://")
	ts.Close()
	cmd := exec.Command(binPath, "-addr", dead, "doctor")
	var outB, errB bytes.Buffer
	cmd.Stdout = &outB
	cmd.Stderr = &errB
	err := cmd.Run()
	if err == nil {
		t.Fatalf("doctor against unreachable daemon succeeded: %q", outB.String())
	}
	ee, ok := err.(*exec.ExitError)
	if !ok || ee.ExitCode() == 0 {
		t.Fatalf("doctor unreachable exit = %v, want nonzero", err)
	}
	if strings.Contains(outB.String(), "healthy") {
		t.Fatalf("unreachable doctor fabricated a healthy report: %q", outB.String())
	}
	if !strings.Contains(errB.String(), "daemon not reachable at") {
		t.Fatalf("unreachable doctor stderr = %q, want reachability hint", errB.String())
	}
}
