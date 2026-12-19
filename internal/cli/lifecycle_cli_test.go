package cli

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"sandman/client"
)

func TestLifecycleCLIStatusContracts(t *testing.T) {
	oldAddr := addr
	defer func() { addr = oldAddr }()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/disk-pressure":
			_ = json.NewEncoder(w).Encode(client.DiskPressureStatus{
				SchemaVersion: client.DiskPressureSchemaVersion, GeneratedAt: "2026-12-19T00:00:00Z",
				Enabled: true, State: client.DiskPressureStateWarning, PausedAdmissions: false,
				Reason: "state filesystem is 86.0% used", Config: client.DiskPressureConfig{
					SchemaVersion: 1, Enabled: true, WarningPercent: 85, CriticalPercent: 92, ResumePercent: 80,
					ReclaimMode: "auto", ReclaimInterval: "5m",
				},
				Storage: client.StorageHealth{Known: true, TotalBytes: 1000, FreeBytes: 140, UsedPercent: 86},
				Alerts:  []client.DiskPressureAlert{{Code: "disk_pressure", Status: "warning", Severity: "warning", Reason: "86%"}},
			})
		case "/api/v1/capacity":
			_ = json.NewEncoder(w).Encode(client.CapacityReport{
				SchemaVersion: client.CapacitySchemaVersion, GeneratedAt: "2026-12-19T00:00:00Z",
				Status: "ok", Missing: []string{"trend.history"}, Warnings: []string{}, Forecasts: []client.CapacityForecast{},
				Disk: client.CapacityDisk{Known: true, UsedPercent: 40}, Workers: client.CapacityWorkers{Known: true},
			})
		case "/api/v1/shutdown/status":
			_ = json.NewEncoder(w).Encode(client.ShutdownStatus{
				SchemaVersion: client.ShutdownSchemaVersion, State: "running", Policy: "cancel",
				Timeout: "15s", AcceptingWork: true, InFlightJobs: 0,
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	SetAddr(strings.TrimPrefix(srv.URL, "http://"))
	defer SetAddr(oldAddr)

	out, errOut, err := runJSONContractCommand(t, newDiskPressureCmd(), "status", "--json")
	if err != nil || errOut != "" || !strings.Contains(out, `"state": "warning"`) {
		t.Fatalf("disk-pressure status --json = %q stderr=%s err=%v", out, errOut, err)
	}
	human, err := runCLICommand(t, newDiskPressureCmd(), "status")
	if err != nil || !strings.Contains(human, "disk pressure") || !strings.Contains(human, "alert disk_pressure") {
		t.Fatalf("disk-pressure status human = %q err=%v", human, err)
	}

	out, errOut, err = runJSONContractCommand(t, newCapacityCmd(), "report", "--json")
	if err != nil || errOut != "" || !strings.Contains(out, `"schemaVersion": 1`) {
		t.Fatalf("capacity report --json = %q stderr=%s err=%v", out, errOut, err)
	}
	human, err = runCLICommand(t, newCapacityCmd(), "report")
	if err != nil || !strings.Contains(human, "capacity report") || !strings.Contains(human, "missing: trend.history") {
		t.Fatalf("capacity report human = %q err=%v", human, err)
	}

	out, errOut, err = runJSONContractCommand(t, newShutdownStatusCmd(), "--json")
	if err != nil || errOut != "" || !strings.Contains(out, `"state": "running"`) {
		t.Fatalf("shutdown-status --json = %q stderr=%s err=%v", out, errOut, err)
	}
	human, err = runCLICommand(t, newShutdownStatusCmd())
	if err != nil || !strings.Contains(human, "state=running") || !strings.Contains(human, "acceptingWork=true") {
		t.Fatalf("shutdown-status human = %q err=%v", human, err)
	}
}
