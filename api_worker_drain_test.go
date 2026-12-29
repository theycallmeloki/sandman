package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"sandman/client"
	"sandman/internal/placement"
	"sandman/internal/store"
)

func newWorkerDrainAPIDaemon(t *testing.T) *daemon {
	t.Helper()
	d := newWorkerDrainTestDaemon(t)
	d.hosts.now = func() time.Time { return placementTestClock() }
	return d
}

func workerDrainMux(d *daemon) *http.ServeMux {
	mux := http.NewServeMux()
	d.registerWorkerDrainRoutes(mux)
	return mux
}

func doWorkerDrainRequest(t *testing.T, mux *http.ServeMux, method, path, body string) (int, []byte) {
	t.Helper()
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, path, reader)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec.Code, rec.Body.Bytes()
}

func TestWorkerDrainAPIStatusAndActions(t *testing.T) {
	at := placementTestClock()
	d := newWorkerDrainAPIDaemon(t)
	d.hosts.register("worker-a", "10.20.30.40:9595", []string{"batch"}, []GpuInfo{{Index: 0, Name: "test-gpu"}})
	req := placement.Request{JobID: "job-api", Pipeline: "pipe-api", RequiredLabels: []string{"batch"}, GPURequest: 1}
	_, _, lease, _, ok := d.hosts.pickAndReserveScored(req)
	if !ok || lease == nil {
		t.Fatal("seed placement failed")
	}
	defer d.hosts.releasePlacementLease(lease)
	pl := pipelineRec{
		Pipeline: client.Pipeline{
			Name:      "pipe-api",
			Placement: "batch",
			Transform: &client.Transform{Image: "alpine"},
		},
		State:   stateRunning,
		Version: 1,
	}
	if err := d.savePipeline(&pl); err != nil {
		t.Fatal(err)
	}
	if err := d.saveJob(&jobRec{
		ID: "job-api-queued", Pipeline: "pipe-api", State: stateQueued,
		Started: at.Add(-5 * time.Second).Format(time.RFC3339Nano),
	}); err != nil {
		t.Fatal(err)
	}
	d.jobsMu.Lock()
	d.running["job-api-queued"] = &runningJob{pipeline: "pipe-api", cancelCh: make(chan struct{}), done: make(chan struct{})}
	d.jobsMu.Unlock()
	defer func() {
		d.jobsMu.Lock()
		delete(d.running, "job-api-queued")
		d.jobsMu.Unlock()
	}()

	mux := workerDrainMux(d)
	code, body := doWorkerDrainRequest(t, mux, "GET", "/api/v1/hosts/drain", "")
	if code != http.StatusOK {
		t.Fatalf("GET status = %d %s", code, body)
	}
	if bytes.Contains(body, []byte("10.20.30.40")) || bytes.Contains(body, []byte(d.state)) {
		t.Fatalf("status leaked address/state path: %s", body)
	}
	var st client.WorkerDrainStatus
	if err := json.Unmarshal(body, &st); err != nil {
		t.Fatalf("decode status: %v\n%s", err, body)
	}
	if st.SchemaVersion != client.WorkerDrainSchemaVersion || st.RegisteredHosts != 1 || st.DrainedHosts != 0 ||
		st.InFlightJobs != 1 || st.LeaseCount != 1 || st.Queue.Queued != 1 {
		t.Fatalf("initial status = %+v", st)
	}
	hostA := findDrainHostStatus(t, st, "worker-a")
	if hostA.State != client.WorkerDrainStateActive || !hostA.Schedulable || hostA.InFlight != 1 ||
		len(hostA.Leases) != 1 || hostA.Leases[0].JobID != "job-api" || len(hostA.Leases[0].GPUs) != 1 {
		t.Fatalf("initial host status = %+v", hostA)
	}

	// Drain with an advisory timeout: no new placement, in-flight stays.
	code, body = doWorkerDrainRequest(t, mux, "POST", "/api/v1/hosts/worker-a/drain",
		`{"timeout":"2m","cancelPolicy":"wait","reason":"maintenance"}`)
	if code != http.StatusOK {
		t.Fatalf("POST drain = %d %s", code, body)
	}
	var res client.WorkerDrainResult
	if err := json.Unmarshal(body, &res); err != nil {
		t.Fatalf("decode drain result: %v\n%s", err, body)
	}
	if res.SchemaVersion != client.WorkerDrainSchemaVersion || res.Action != client.WorkerDrainActionDrain ||
		!res.Host.Drained || res.Host.State != client.WorkerDrainStateDraining ||
		res.Host.Timeout != "2m0s" || res.Host.CancelPolicy != client.WorkerDrainPolicyWait ||
		res.Host.Deadline == "" || res.Host.Reason != "maintenance" || res.Host.InFlight != 1 {
		t.Fatalf("drain result = %+v", res)
	}
	if bytes.Contains(body, []byte("10.20.30.40")) {
		t.Fatalf("drain result leaked address: %s", body)
	}

	// Idempotent re-drain with no options preserves the existing policy.
	code, body = doWorkerDrainRequest(t, mux, "POST", "/api/v1/hosts/worker-a/drain", "")
	if code != http.StatusOK {
		t.Fatalf("idempotent drain = %d %s", code, body)
	}
	var again client.WorkerDrainResult
	if err := json.Unmarshal(body, &again); err != nil {
		t.Fatal(err)
	}
	if again.Host.Timeout != "2m0s" || again.Host.Deadline != res.Host.Deadline ||
		again.Host.Reason != "maintenance" || again.Host.DrainedAt != res.Host.DrainedAt {
		t.Fatalf("idempotent drain changed state: %+v vs %+v", again.Host, res.Host)
	}

	// Status surfaces the drained host, in-flight lease, and queued job.
	code, body = doWorkerDrainRequest(t, mux, "GET", "/api/v1/hosts/drain", "")
	if code != http.StatusOK {
		t.Fatalf("GET status after drain = %d %s", code, body)
	}
	if err := json.Unmarshal(body, &st); err != nil {
		t.Fatal(err)
	}
	if st.DrainedHosts != 1 || st.DrainingHosts != 1 || st.InFlightJobs != 1 || st.LeaseCount != 1 ||
		st.Queue.Queued != 1 || st.Queue.WaitingOnDrained != 1 || len(st.Queue.Jobs) != 1 ||
		st.Queue.Jobs[0].ID != "job-api-queued" ||
		len(st.Queue.Jobs[0].WaitingOn) != 1 || st.Queue.Jobs[0].WaitingOn[0] != "worker-a" {
		t.Fatalf("drained status = %+v", st)
	}
	hostA = findDrainHostStatus(t, st, "worker-a")
	if hostA.WaitingJobs != 1 || hostA.Schedulable || hostA.State != client.WorkerDrainStateDraining {
		t.Fatalf("drained host status = %+v", hostA)
	}

	// Restart persistence: a fresh daemon with the same state sees the mark
	// from its first status call and continues excluding the host.
	d2 := &daemon{
		state:   d.state,
		name:    "drain-api-restart",
		store:   store.New(d.state),
		hosts:   newHostRegistry(time.Minute),
		runner:  workerDrainTestRunner{},
		running: map[string]*runningJob{},
	}
	d2.runtime()
	d2.hosts.now = func() time.Time { return at }
	mux2 := workerDrainMux(d2)
	d2.hosts.register("worker-a", "10.20.30.40:9595", []string{"batch"}, []GpuInfo{{Index: 0, Name: "test-gpu"}})
	code, body = doWorkerDrainRequest(t, mux2, "GET", "/api/v1/hosts/drain", "")
	if code != http.StatusOK {
		t.Fatalf("restarted status = %d %s", code, body)
	}
	var restarted client.WorkerDrainStatus
	if err := json.Unmarshal(body, &restarted); err != nil {
		t.Fatal(err)
	}
	hostRestart := findDrainHostStatus(t, restarted, "worker-a")
	if !hostRestart.Drained || hostRestart.Reason != "maintenance" || hostRestart.Timeout != "2m0s" ||
		hostRestart.Schedulable {
		t.Fatalf("restarted host status = %+v", hostRestart)
	}
	if _, _, _, _, ok := d2.hosts.pickAndReserveScored(placement.Request{JobID: "job-restart", RequiredLabels: []string{"batch"}}); ok {
		t.Fatal("restarted daemon placed on persisted drained host")
	}

	code, body = doWorkerDrainRequest(t, mux2, "POST", "/api/v1/hosts/worker-a/undrain", "")
	if code != http.StatusOK {
		t.Fatalf("undrain = %d %s", code, body)
	}
	var undrained client.WorkerDrainResult
	if err := json.Unmarshal(body, &undrained); err != nil {
		t.Fatal(err)
	}
	if undrained.Action != client.WorkerDrainActionUndrain || undrained.Host.Drained ||
		undrained.Host.State != client.WorkerDrainStateActive || !undrained.Host.Schedulable {
		t.Fatalf("undrain result = %+v", undrained)
	}
	if h, _, ok := d2.hosts.pickAndReserveFor("batch", 0, nil); !ok || h.Name != "worker-a" {
		t.Fatalf("post-undrain placement = host=%q ok=%v", h.Name, ok)
	}
}

func TestWorkerDrainAPIStructuredErrorsAndPreDrain(t *testing.T) {
	d := newWorkerDrainAPIDaemon(t)
	mux := workerDrainMux(d)

	errCases := []struct {
		name   string
		method string
		path   string
		body   string
		status int
		code   string
		host   string
	}{
		{"malformed body", "POST", "/api/v1/hosts/worker-a/drain", "{", 400, client.WorkerDrainCodeInvalidRequest, "worker-a"},
		{"bad timeout", "POST", "/api/v1/hosts/worker-a/drain", `{"timeout":"soon"}`, 400, client.WorkerDrainCodeInvalidTimeout, "worker-a"},
		{"negative timeout", "POST", "/api/v1/hosts/worker-a/drain", `{"timeout":"-5s"}`, 400, client.WorkerDrainCodeInvalidTimeout, "worker-a"},
		{"bad policy", "POST", "/api/v1/hosts/worker-a/drain", `{"cancelPolicy":"hold"}`, 400, client.WorkerDrainCodeInvalidCancelPolicy, "worker-a"},
		{"cancel wait conflict", "POST", "/api/v1/hosts/worker-a/drain", `{"cancel":true,"cancelPolicy":"wait"}`, 400, client.WorkerDrainCodeInvalidCancelPolicy, "worker-a"},
		{"bad reason", "POST", "/api/v1/hosts/worker-a/drain", `{"reason":"line\nbreak"}`, 400, client.WorkerDrainCodeInvalidReason, "worker-a"},
		{"unknown undrain", "POST", "/api/v1/hosts/ghost/undrain", "", 404, client.WorkerDrainCodeHostNotFound, "ghost"},
	}
	for _, tc := range errCases {
		t.Run(tc.name, func(t *testing.T) {
			code, body := doWorkerDrainRequest(t, mux, tc.method, tc.path, tc.body)
			if code != tc.status {
				t.Fatalf("status = %d body %s, want %d", code, body, tc.status)
			}
			var eb struct {
				Error string `json:"error"`
				Code  string `json:"code"`
				Host  string `json:"host"`
			}
			if err := json.Unmarshal(body, &eb); err != nil {
				t.Fatalf("error body not JSON: %v\n%s", err, body)
			}
			if eb.Error == "" || eb.Code != tc.code || eb.Host != tc.host {
				t.Fatalf("error body = %+v, want code=%s host=%s", eb, tc.code, tc.host)
			}
			if bytes.Contains(body, []byte(d.state)) || strings.Contains(eb.Error, "line\nbreak") {
				t.Fatalf("error leaked internal/user detail: %s", body)
			}
		})
	}

	// An unregistered worker may be pre-drained so its next registration is
	// excluded; status shows the dangling drain mark until undrain.
	code, body := doWorkerDrainRequest(t, mux, "POST", "/api/v1/hosts/future-worker/drain", `{"reason":"pre-drain"}`)
	if code != http.StatusOK {
		t.Fatalf("pre-drain = %d %s", code, body)
	}
	var pre client.WorkerDrainResult
	if err := json.Unmarshal(body, &pre); err != nil {
		t.Fatal(err)
	}
	if pre.Host.Registered || !pre.Host.Drained || pre.Host.State != client.WorkerDrainStateDrained {
		t.Fatalf("pre-drain result = %+v", pre)
	}
	code, body = doWorkerDrainRequest(t, mux, "GET", "/api/v1/hosts/drain", "")
	if code != http.StatusOK {
		t.Fatalf("status pre-drain = %d %s", code, body)
	}
	var st client.WorkerDrainStatus
	if err := json.Unmarshal(body, &st); err != nil {
		t.Fatal(err)
	}
	host := findDrainHostStatus(t, st, "future-worker")
	if host.Registered || !host.Drained || host.Schedulable {
		t.Fatalf("dangling drain host status = %+v", host)
	}
	// Registering the pre-drained worker applies the durable exclusion.
	d.hosts.register("future-worker", "10.20.30.41:9595", []string{"batch"}, nil)
	if _, _, ok := d.hosts.pickAndReserveFor("batch", 0, nil); ok {
		t.Fatal("pre-drained worker became schedulable on registration")
	}
	code, body = doWorkerDrainRequest(t, mux, "POST", "/api/v1/hosts/future-worker/undrain", "")
	if code != http.StatusOK {
		t.Fatalf("undrain pre-drained = %d %s", code, body)
	}
	if h, _, ok := d.hosts.pickAndReserveFor("batch", 0, nil); !ok || h.Name != "future-worker" {
		t.Fatalf("pre-drained worker not restored: host=%q ok=%v", h.Name, ok)
	}
}
