package main

import (
	"context"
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
	"sandman/internal/store"
)

// shutdownTestBudget bounds test waits for job persistence and settlement.
// The production default is 15s; CI runners run many packages in parallel
// with shared disk, so a short budget flakes when a durable write stalls.
const shutdownTestBudget = 10 * time.Second

func newShutdownTestDaemon(t *testing.T, state string) *daemon {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(state, "logs"), 0o755); err != nil {
		t.Fatal(err)
	}
	return &daemon{
		state: state, name: "shutdown-test", store: store.New(state),
		hosts: newHostRegistry(time.Minute), runner: &blockingRunner{},
		running: map[string]*runningJob{},
	}
}

func waitQuotaActive(t *testing.T, d *daemon, want int) {
	t.Helper()
	deadline := time.Now().Add(shutdownTestBudget)
	for time.Now().Before(deadline) {
		st, err := d.quotaStatus()
		if err == nil && len(st.ActiveJobs) >= want {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("quota active jobs never reached %d", want)
}

func waitForJobCleanup(t *testing.T, d *daemon, what string, check func() bool) {
	t.Helper()
	deadline := time.Now().Add(shutdownTestBudget)
	for {
		if check() {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestGracefulDaemonShutdownCancelReleasesResourcesAndRejectsNewWork(t *testing.T) {
	state := t.TempDir()
	d := newShutdownTestDaemon(t, state)
	if _, err := d.setQuotaConfig(client.QuotaConfig{
		Enabled: true, DefaultAdmission: quotaAdmissionRefuse,
		Fleet: client.QuotaLimits{Concurrency: 1},
	}); err != nil {
		t.Fatal(err)
	}
	createDeadlineTestPipeline(t, d, "shutdown-cancel", "", "")
	waitQuotaActive(t, d, 1)
	deadline := time.Now().Add(shutdownTestBudget)
	for time.Now().Before(deadline) && d.countRunningJobs() == 0 {
		time.Sleep(10 * time.Millisecond)
	}
	if d.countRunningJobs() == 0 {
		t.Fatal("job never became running before shutdown")
	}

	d.beginShutdown(shutdownPolicyCancel, shutdownTestBudget)
	st := d.shutdownStatus()
	if st.State != shutdownStateDraining || st.Policy != shutdownPolicyCancel || st.AcceptingWork || st.InFlightJobs == 0 {
		t.Fatalf("draining shutdown status = %+v", st)
	}

	// Mutating HTTP requests are rejected with 503 while reads remain allowed.
	mux := http.NewServeMux()
	d.registerShutdownRoutes(mux)
	gated := d.shutdownGate(mux)
	rec := httptest.NewRecorder()
	gated.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/repos", strings.NewReader(`{"name":"x"}`)))
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "shutting down") {
		t.Fatalf("mutation during shutdown = %d %s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	gated.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/shutdown/status", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("shutdown status during drain = %d %s", rec.Code, rec.Body.String())
	}
	var body client.ShutdownStatus
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || body.State != shutdownStateDraining || body.AcceptingWork {
		t.Fatalf("shutdown status body = %s err=%v", rec.Body.String(), err)
	}

	d.shutdownJobs(shutdownPolicyCancel, shutdownTestBudget)
	if d.countRunningJobs() != 0 {
		t.Fatalf("running jobs after shutdown cancel = %d", d.countRunningJobs())
	}
	qst, err := d.quotaStatus()
	if err != nil {
		t.Fatal(err)
	}
	if len(qst.ActiveJobs) != 0 || qst.FleetUsage.Concurrency != 0 {
		t.Fatalf("quota reservation leaked after shutdown: %+v", qst)
	}
	d.finishShutdown()
	if st := d.shutdownStatus(); st.State != shutdownStateStopped || st.AcceptingWork || st.FinishedAt == "" {
		t.Fatalf("stopped shutdown status = %+v", st)
	}
	// Durable state has the terminal killed job and restart sees no orphan.
	jobs, err := d.listJobs()
	if err != nil || len(jobs) != 1 || jobs[0].State != stateKilled {
		t.Fatalf("jobs after shutdown = %+v err=%v", jobs, err)
	}
	restarted := newShutdownTestDaemon(t, state)
	loaded, err := restarted.loadJobRec(jobs[0].ID)
	if err != nil || loaded.State != stateKilled {
		t.Fatalf("restarted job record = %+v err=%v", loaded, err)
	}
	if restarted.countRunningJobs() != 0 {
		t.Fatal("restarted daemon has orphan running jobs")
	}
}

type delayedShutdownRunner struct {
	delay time.Duration
}

func (r delayedShutdownRunner) Run(JobSpec) RunResult {
	time.Sleep(r.delay)
	return RunResult{Code: 0}
}
func (delayedShutdownRunner) Kill(string) error { return nil }

func TestGracefulDaemonShutdownDrainWaitsForNaturalCompletion(t *testing.T) {
	state := t.TempDir()
	d := newShutdownTestDaemon(t, state)
	d.runner = delayedShutdownRunner{delay: 80 * time.Millisecond}
	createDeadlineTestPipeline(t, d, "shutdown-drain", "", "5s")
	deadline := time.Now().Add(shutdownTestBudget)
	for time.Now().Before(deadline) && d.countRunningJobs() == 0 {
		time.Sleep(5 * time.Millisecond)
	}
	d.beginShutdown(shutdownPolicyDrain, shutdownTestBudget)
	start := time.Now()
	d.shutdownJobs(shutdownPolicyDrain, shutdownTestBudget)
	if elapsed := time.Since(start); elapsed < 50*time.Millisecond {
		t.Fatalf("drain shutdown returned before natural completion: %s", elapsed)
	}
	jobs, err := d.listJobs()
	if err != nil || len(jobs) != 1 || jobs[0].State != stateSuccess {
		t.Fatalf("drained job = %+v err=%v", jobs, err)
	}
	if d.countRunningJobs() != 0 {
		t.Fatalf("running jobs after drain = %d", d.countRunningJobs())
	}
}

func TestGracefulDaemonShutdownCancelReleasesRemotePlacementLease(t *testing.T) {
	state := t.TempDir()
	d := newShutdownTestDaemon(t, state)
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	worker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case started <- struct{}{}:
		default:
		}
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	defer worker.Close()
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	d.hosts.registerWithCapabilities("worker-lease", strings.TrimPrefix(worker.URL, "http://"), []string{"batch"}, nil, false)
	createDeadlineTestPipeline(t, d, "shutdown-lease", "batch", "")
	select {
	case <-started:
	case <-time.After(shutdownTestBudget):
		t.Fatal("job never reached fake worker")
	}
	d.beginShutdown(shutdownPolicyCancel, shutdownTestBudget)
	d.shutdownJobs(shutdownPolicyCancel, shutdownTestBudget)
	if d.countRunningJobs() != 0 {
		t.Fatalf("running jobs after shutdown = %d", d.countRunningJobs())
	}
	d.hosts.mu.Lock()
	leases, busy := len(d.hosts.leases), len(d.hosts.busy)
	d.hosts.mu.Unlock()
	if leases != 0 || busy != 0 {
		t.Fatalf("leases leaked after shutdown: leases=%d busy=%d", leases, busy)
	}
	jobs, err := d.listJobs()
	if err != nil || len(jobs) != 1 || jobs[0].State != stateKilled {
		t.Fatalf("shutdown lease job = %+v err=%v", jobs, err)
	}
}

func TestWorkerShutdownTrackerDrainingAndDeregister(t *testing.T) {
	tracker := newWorkerShutdownTracker()
	var mu sync.Mutex
	var killed []string
	tracker.killContainer = func(name string) {
		mu.Lock()
		killed = append(killed, name)
		mu.Unlock()
	}
	if !tracker.begin("sandman-job-1") {
		t.Fatal("tracker rejected work before draining")
	}
	tracker.beginDrain()
	if tracker.canAccept() || tracker.begin("sandman-job-2") {
		t.Fatal("tracker accepted work after draining")
	}
	rec := httptest.NewRecorder()
	tracker.writeDraining(rec)
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), `"code":"worker_draining"`) {
		t.Fatalf("draining rejection = %d %s", rec.Code, rec.Body.String())
	}
	handler := workerExecHandlerWithDownloaderAndTracker("worker-a", "", nil, nil, tracker)
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/exec", strings.NewReader(`{}`)))
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "worker draining") {
		t.Fatalf("tracked handler draining = %d %s", rec.Code, rec.Body.String())
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if tracker.wait(ctx) {
		t.Fatal("wait completed while work was in-flight")
	}
	if n := tracker.killActive(); n != 1 {
		t.Fatalf("killActive = %d, want 1", n)
	}
	mu.Lock()
	if len(killed) != 2 || killed[0] != "sandman-job-1" || killed[1] != "sandman-job-1-err" {
		t.Fatalf("killed containers = %v", killed)
	}
	mu.Unlock()
	tracker.done("sandman-job-1")
	if !tracker.wait(ctx) {
		t.Fatal("wait did not complete after in-flight finished")
	}

	var gotMethod, gotPath, gotToken string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod, gotPath, gotToken = r.Method, r.URL.Path, r.Header.Get("X-Sandman-Worker-Token")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":"true"}`))
	}))
	defer srv.Close()
	if err := deregisterHost(srv.URL, "worker-a", authConfig{}, "tok"); err != nil {
		t.Fatalf("deregisterHost: %v", err)
	}
	if gotMethod != http.MethodDelete || gotPath != "/api/v1/hosts/worker-a" || gotToken != "Bearer tok" {
		t.Fatalf("deregister request = %s %s token=%q", gotMethod, gotPath, gotToken)
	}
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "nope", http.StatusBadRequest)
	}))
	defer bad.Close()
	if err := deregisterHost(bad.URL, "worker-a", authConfig{}, ""); err == nil {
		t.Fatal("deregisterHost accepted HTTP 400")
	}
}

func TestWorkerLossReleasesLeaseAndRestartHasNoOrphanRunningState(t *testing.T) {
	state := t.TempDir()
	d := newShutdownTestDaemon(t, state)
	worker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "worker gone", http.StatusServiceUnavailable)
	}))
	defer worker.Close()
	d.hosts.registerWithCapabilities("worker-gone", strings.TrimPrefix(worker.URL, "http://"), []string{"batch"}, nil, false)
	createDeadlineTestPipeline(t, d, "worker-loss", "batch", "")
	job := waitTerminalJob(t, d, "worker-loss")
	if job.State != stateFailure {
		t.Fatalf("job after worker loss = %+v, want failure", job)
	}
	waitForJobCleanup(t, d, "running job handle was not released after worker loss", func() bool {
		return d.countRunningJobs() == 0
	})
	waitForJobCleanup(t, d, "lease was not released after worker loss", func() bool {
		d.hosts.mu.Lock()
		defer d.hosts.mu.Unlock()
		return len(d.hosts.leases) == 0 && len(d.hosts.busy) == 0
	})
	restarted := newShutdownTestDaemon(t, state)
	loaded, err := restarted.loadJobRec(job.ID)
	if err != nil || loaded.State != stateFailure || loaded.Finished == "" {
		t.Fatalf("restarted worker-loss job = %+v err=%v", loaded, err)
	}
	if restarted.countRunningJobs() != 0 {
		t.Fatal("restart left orphan running job")
	}
	restarted.hosts.mu.Lock()
	defer restarted.hosts.mu.Unlock()
	if len(restarted.hosts.hosts) != 0 || len(restarted.hosts.leases) != 0 {
		t.Fatalf("restarted registry retained worker/lease: hosts=%d leases=%d",
			len(restarted.hosts.hosts), len(restarted.hosts.leases))
	}
}
