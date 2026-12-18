package cli

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"sandman/client"
)

func TestHostDrainCLIStatusJSONAndHuman(t *testing.T) {
	secret := "s3cr3t-cli-value"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path != "/api/v1/hosts/drain" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(client.WorkerDrainStatus{
			SchemaVersion:   client.WorkerDrainSchemaVersion,
			GeneratedAt:     "2026-12-18T00:00:00Z",
			RegisteredHosts: 2,
			DrainedHosts:    1,
			DrainingHosts:   1,
			InFlightJobs:    1,
			LeaseCount:      1,
			Hosts: []client.WorkerDrainHostStatus{
				{
					Name: "worker-a", Registered: true, Live: true, Drained: true,
					State: client.WorkerDrainStateDraining, DrainedAt: "2026-12-17T23:55:00Z",
					Reason: "maintenance password=" + secret, Timeout: "5m0s",
					Deadline: "2026-12-18T00:00:00Z", CancelPolicy: client.WorkerDrainPolicyWait,
					Labels: []string{"batch"}, GPUCount: 1, InFlight: 1, LeaseCount: 1,
					Leases: []client.WorkerDrainLease{{
						JobID: "job-1", Pipeline: "pipe", GPUs: []int{0}, CPUMillis: 1000,
						MemoryBytes: 2048, AcquiredAt: "2026-12-17T23:59:00Z",
					}},
					WaitingJobs: 1, Schedulable: false,
				},
				{
					Name: "worker-b", Registered: true, Live: true,
					State: client.WorkerDrainStateActive, Labels: []string{"batch"},
					Leases: []client.WorkerDrainLease{}, Schedulable: true,
				},
			},
			Queue: client.WorkerDrainQueueStatus{
				Unplaced: 1, WaitingOnDrained: 1,
				Jobs: []client.WorkerDrainQueuedJob{{
					ID: "job-2", Pipeline: "pipe", State: "unplaced", QueueAgeSeconds: 12.5,
					PlacementLabel: "batch", WaitingOn: []string{"worker-a"},
					Reason: "no execution host bearing placement label \"batch\"",
				}},
			},
		})
	}))
	defer srv.Close()
	oldAddr := addr
	SetAddr(strings.TrimPrefix(srv.URL, "http://"))
	SetAuth("user", secret)
	defer func() {
		SetAddr(oldAddr)
		SetAuth("", "")
	}()

	out, errOut, err := runJSONContractCommand(t, newHostCmd(), "status", "--json")
	if err != nil {
		t.Fatalf("host status --json: %v stderr=%s", err, errOut)
	}
	if errOut != "" {
		t.Fatalf("unexpected stderr: %s", errOut)
	}
	if strings.Contains(out, secret) {
		t.Fatalf("status JSON leaked secret:\n%s", out)
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("status JSON invalid: %v\n%s", err, out)
	}
	for _, key := range []string{
		"schemaVersion", "generatedAt", "registeredHosts", "drainedHosts", "drainingHosts",
		"inFlightJobs", "leaseCount", "queue", "hosts",
	} {
		if _, ok := doc[key]; !ok {
			t.Fatalf("status JSON missing %q: %s", key, out)
		}
	}
	var st client.WorkerDrainStatus
	if err := json.Unmarshal([]byte(out), &st); err != nil {
		t.Fatal(err)
	}
	if st.SchemaVersion != client.WorkerDrainSchemaVersion || st.DrainedHosts != 1 ||
		len(st.Hosts) != 2 || st.Hosts[0].Leases[0].JobID != "job-1" ||
		st.Queue.Jobs[0].WaitingOn[0] != "worker-a" {
		t.Fatalf("decoded status = %+v", st)
	}

	human, errOut, err := runJSONContractCommand(t, newHostCmd(), "status")
	if err != nil {
		t.Fatalf("host status: %v stderr=%s", err, errOut)
	}
	if strings.Contains(human, secret) {
		t.Fatalf("status human output leaked secret:\n%s", human)
	}
	for _, want := range []string{
		"hosts: 2 registered, 1 drained (1 draining), 1 in-flight jobs, 1 leases",
		"NAME", "IN-FLIGHT", "LEASES", "WAITING", "worker-a", "draining",
		"host worker-a drain:", "policy=wait", "timeout=5m0s", "reason=maintenance password=[REDACTED]",
		"lease details:", "job=job-1", "pipeline=pipe", "queue: 0 queued, 1 unplaced, 1 waiting on drained",
		"waiting jobs:", "job=job-2", "waitingOn=worker-a",
	} {
		if !strings.Contains(human, want) {
			t.Fatalf("status human output missing %q:\n%s", want, human)
		}
	}
}

func TestHostDrainCLIActionsValidationAndStructuredErrors(t *testing.T) {
	var drainBody client.WorkerDrainRequest
	var undrainPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == "POST" && r.URL.Path == "/api/v1/hosts/worker-a/drain":
			if err := json.NewDecoder(r.Body).Decode(&drainBody); err != nil {
				t.Errorf("decode drain body: %v", err)
			}
			_ = json.NewEncoder(w).Encode(client.WorkerDrainResult{
				SchemaVersion: client.WorkerDrainSchemaVersion,
				Action:        client.WorkerDrainActionDrain,
				Host: client.WorkerDrainHostStatus{
					Name: "worker-a", Registered: true, Drained: true,
					State: client.WorkerDrainStateDraining, CancelPolicy: client.WorkerDrainPolicyCancel,
					Timeout: "30s", InFlight: 1, LeaseCount: 1,
					Leases: []client.WorkerDrainLease{{JobID: "job-1", Pipeline: "pipe"}},
				},
			})
		case r.Method == "POST" && r.URL.Path == "/api/v1/hosts/worker-a/undrain":
			undrainPath = r.URL.Path
			_ = json.NewEncoder(w).Encode(client.WorkerDrainResult{
				SchemaVersion: client.WorkerDrainSchemaVersion,
				Action:        client.WorkerDrainActionUndrain,
				Host: client.WorkerDrainHostStatus{
					Name: "worker-a", Registered: true, Live: true,
					State: client.WorkerDrainStateActive, Schedulable: true,
					Leases: []client.WorkerDrainLease{},
				},
			})
		case r.Method == "POST" && r.URL.Path == "/api/v1/hosts/missing/drain":
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]string{
				"error": `host "missing" is not registered`,
				"code":  client.WorkerDrainCodeHostNotFound,
				"host":  "missing",
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	oldAddr := addr
	SetAddr(strings.TrimPrefix(srv.URL, "http://"))
	SetAuth("", "")
	defer SetAddr(oldAddr)

	out, errOut, err := runJSONContractCommand(t, newHostCmd(),
		"drain", "worker-a", "--timeout", "30s", "--cancel-policy", "cancel",
		"--reason", "maintenance", "--json")
	if err != nil {
		t.Fatalf("host drain --json: %v stderr=%s", err, errOut)
	}
	if strings.Contains(errOut, "error") {
		t.Fatalf("unexpected error stderr: %s", errOut)
	}
	var doc struct {
		SchemaVersion int                          `json:"schemaVersion"`
		Action        string                       `json:"action"`
		Host          client.WorkerDrainHostStatus `json:"host"`
	}
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("drain JSON invalid: %v\n%s", err, out)
	}
	if doc.SchemaVersion != client.WorkerDrainSchemaVersion || doc.Action != client.WorkerDrainActionDrain ||
		!doc.Host.Drained || doc.Host.State != client.WorkerDrainStateDraining {
		t.Fatalf("drain JSON = %+v", doc)
	}
	if drainBody.Timeout != "30s" || drainBody.CancelPolicy != client.WorkerDrainPolicyCancel ||
		drainBody.Reason != "maintenance" || drainBody.Cancel {
		t.Fatalf("drain request body = %+v", drainBody)
	}

	human, _, err := runJSONContractCommand(t, newHostCmd(), "undrain", "worker-a")
	if err != nil {
		t.Fatalf("host undrain: %v", err)
	}
	if undrainPath != "/api/v1/hosts/worker-a/undrain" {
		t.Fatalf("undrain path = %q", undrainPath)
	}
	for _, want := range []string{"undrain host worker-a", "state=active", "drained=false"} {
		if !strings.Contains(human, want) {
			t.Fatalf("undrain human output missing %q:\n%s", want, human)
		}
	}

	// Local validation errors use the usage envelope, exit 2, no server call.
	out, errOut, err = runJSONContractCommand(t, newHostCmd(), "drain", "worker-a", "--timeout", "nope", "--json")
	if err == nil {
		t.Fatal("invalid --timeout succeeded")
	}
	if out != "" {
		t.Fatalf("validation error stdout = %q", out)
	}
	env := assertEnvelope(t, "bad timeout", errOut, ErrorCodeUsage, 2, 0)
	if !strings.Contains(env.Error.Message, "--timeout") {
		t.Fatalf("validation message = %q", env.Error.Message)
	}
	out, errOut, err = runJSONContractCommand(t, newHostCmd(), "drain", "worker-a", "--cancel", "--cancel-policy", "wait", "--json")
	if err == nil {
		t.Fatal("conflicting --cancel/--cancel-policy succeeded")
	}
	if out != "" {
		t.Fatalf("validation error stdout = %q", out)
	}
	env = assertEnvelope(t, "cancel conflict", errOut, ErrorCodeUsage, 2, 0)
	if !strings.Contains(env.Error.Message, "--cancel") {
		t.Fatalf("conflict message = %q", env.Error.Message)
	}

	// Server structured error maps into the shared envelope.
	out, errOut, err = runJSONContractCommand(t, newHostCmd(), "drain", "missing", "--json")
	if err == nil {
		t.Fatal("missing host drain succeeded")
	}
	if out != "" {
		t.Fatalf("error stdout = %q", out)
	}
	env = assertEnvelope(t, "server error", errOut, ErrorCodeNotFound, 1, 404)
	if !strings.Contains(env.Error.Message, "host drain") || !strings.Contains(env.Error.Message, "not registered") {
		t.Fatalf("server error message = %q", env.Error.Message)
	}

	// Unreachable daemon classifies as daemon_unreachable with the hint.
	oldAddr = addr
	SetAddr("127.0.0.1:1")
	out, errOut, err = runJSONContractCommand(t, newHostCmd(), "status", "--json")
	SetAddr(oldAddr)
	if err == nil {
		t.Fatal("unreachable status succeeded")
	}
	if out != "" {
		t.Fatalf("unreachable stdout = %q", out)
	}
	env = assertEnvelope(t, "unreachable", errOut, ErrorCodeUnreachable, 1, 0)
	if !strings.Contains(env.Error.Message, "daemon not reachable") {
		t.Fatalf("unreachable message = %q", env.Error.Message)
	}
	var pe *productError
	if !errors.As(err, &pe) {
		t.Fatalf("error type = %T, want *productError", err)
	}
}
