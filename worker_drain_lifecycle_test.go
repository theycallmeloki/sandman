package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"sandman/client"
	"sandman/internal/placement"
	"sandman/internal/store"
	"sandman/internal/worker/drain"
)

type workerDrainTestRunner struct{}

func (workerDrainTestRunner) Run(JobSpec) RunResult { return RunResult{} }
func (workerDrainTestRunner) Kill(string) error     { return nil }

func newWorkerDrainTestDaemon(t *testing.T) *daemon {
	t.Helper()
	dir := t.TempDir()
	d := &daemon{
		state:   dir,
		name:    "drain-test",
		store:   store.New(dir),
		hosts:   newHostRegistry(time.Minute),
		runner:  workerDrainTestRunner{},
		running: map[string]*runningJob{},
	}
	d.runtime()
	d.ensureWorkerDrainsLoaded()
	return d
}

func findDrainHostStatus(t *testing.T, st client.WorkerDrainStatus, name string) client.WorkerDrainHostStatus {
	t.Helper()
	for _, h := range st.Hosts {
		if h.Name == name {
			return h
		}
	}
	t.Fatalf("host %q not in drain status: %+v", name, st.Hosts)
	return client.WorkerDrainHostStatus{}
}

func waitWorkerDrainCondition(t *testing.T, timeout time.Duration, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		if cond() {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func addDrainRunningJob(d *daemon, id, pipeline, host string, lease *placementLease) *runningJob {
	rj := &runningJob{pipeline: pipeline, cancelCh: make(chan struct{}), done: make(chan struct{})}
	rj.started.Store(true)
	rj.registerContainer("c-" + id)
	d.jobsMu.Lock()
	d.running[id] = rj
	d.jobsMu.Unlock()
	return rj
}

func finishDrainRunningJob(d *daemon, id string, rj *runningJob, lease *placementLease) {
	if lease != nil {
		d.hosts.releasePlacementLease(lease)
	}
	d.jobsMu.Lock()
	delete(d.running, id)
	d.jobsMu.Unlock()
	if rj != nil {
		select {
		case <-rj.done:
		default:
			close(rj.done)
		}
	}
}

func TestWorkerDrainExcludesPlacementBeforeCacheAndConstraints(t *testing.T) {
	at := placementTestClock()
	d := newWorkerDrainTestDaemon(t)
	d.hosts.now = func() time.Time { return at }
	d.hosts.register("worker-a", "10.0.0.1:9000", []string{"batch"}, []GpuInfo{{Index: 0, Name: "test-gpu"}})
	d.hosts.register("worker-b", "10.0.0.2:9000", []string{"batch"}, []GpuInfo{{Index: 0, Name: "test-gpu"}})
	digest := placementTestDigest("drain-cache")
	if _, ok := d.hosts.reportCache(hostCacheReport{Name: "worker-a", Enabled: true, Digests: []string{digest}}); !ok {
		t.Fatal("report cache on worker-a failed")
	}

	// Existing in-flight placement holds a GPU lease on worker-a.
	inflightReq := placement.Request{
		JobID:          "job-inflight",
		Pipeline:       "pipe",
		RequiredLabels: []string{"batch"},
		GPURequest:     1,
		InputFiles:     []placement.InputFile{{Digest: digest, SizeBytes: 1 << 20}},
	}
	h, gpus, lease, _, ok := d.hosts.pickAndReserveScored(inflightReq)
	if !ok || h.Name != "worker-a" || len(gpus) != 1 || gpus[0] != 0 || lease == nil {
		t.Fatalf("in-flight placement = host=%q gpus=%v lease=%v ok=%v, want worker-a GPU 0", h.Name, gpus, lease, ok)
	}

	// Drain worker-a: placement stops immediately, in-flight lease stays.
	res, apiErr := d.drainWorkerHost("worker-a", client.WorkerDrainRequest{Reason: "maintenance"})
	if apiErr != nil {
		t.Fatalf("drain worker-a: %v", apiErr)
	}
	if !res.Host.Drained || res.Host.State != client.WorkerDrainStateDraining ||
		res.Host.InFlight != 1 || res.Host.LeaseCount != 1 || res.Host.Reason != "maintenance" {
		t.Fatalf("drain result = %+v", res)
	}
	if len(res.Host.Leases) != 1 || res.Host.Leases[0].JobID != "job-inflight" ||
		res.Host.Leases[0].Pipeline != "pipe" || len(res.Host.Leases[0].GPUs) != 1 ||
		res.Host.Leases[0].GPUs[0] != 0 {
		t.Fatalf("drain lease details = %+v", res.Host.Leases)
	}
	if !d.hosts.busy["worker-a"][0] {
		t.Fatal("drain released the in-flight GPU reservation")
	}

	// New placement with cache/score preference must skip drained worker-a
	// before scoring and select worker-b (cache locality cannot override drain).
	nextReq := placement.Request{
		JobID:          "job-next",
		Pipeline:       "pipe",
		RequiredLabels: []string{"batch"},
		InputFiles:     []placement.InputFile{{Digest: digest, SizeBytes: 1 << 20}},
	}
	h2, _, lease2, dec2, ok2 := d.hosts.pickAndReserveScored(nextReq)
	if !ok2 || h2.Name != "worker-b" || lease2 == nil {
		t.Fatalf("post-drain placement = host=%q lease=%v ok=%v dec=%+v, want worker-b", h2.Name, lease2, ok2, dec2)
	}
	var rejectedA bool
	for _, r := range dec2.RejectedCandidates {
		if r.Name == "worker-a" && r.FailedConstraint == "admin_drained" && r.OverrideSource == "admin" {
			rejectedA = true
		}
	}
	if !rejectedA {
		t.Fatalf("drained host missing admin_drained rejection: %+v", dec2.RejectedCandidates)
	}
	// Legacy affinity-hinted selection applies the same administrative exclusion.
	if h3, _, ok3 := d.hosts.pickAndReserveFor("batch", 0, []string{digest}); !ok3 || h3.Name != "worker-b" {
		t.Fatalf("affinity placement after drain = host=%q ok=%v, want worker-b", h3.Name, ok3)
	}

	// Explicit pin to the drained host is rejected, never silently re-routed.
	pinReq := placement.Request{
		JobID:      "job-pin",
		Pipeline:   "pipe",
		HostPin:    "worker-a",
		InputFiles: []placement.InputFile{{Digest: digest, SizeBytes: 1 << 20}},
	}
	_, _, leasePin, decPin, okPin := d.hosts.pickAndReserveScored(pinReq)
	if okPin || leasePin != nil || decPin.Mode != "unplaceable" ||
		!strings.Contains(decPin.WaitingReason, "admin_drained") {
		t.Fatalf("pinned drain placement = ok=%v lease=%v dec=%+v", okPin, leasePin, decPin)
	}

	// Existing constraints remain unaffected on eligible hosts: avoidHosts
	// plus the drained host leaves no candidate.
	avoidReq := nextReq
	avoidReq.JobID = "job-avoid"
	avoidReq.AvoidHosts = []string{"worker-b"}
	if _, _, leaseAvoid, decAvoid, okAvoid := d.hosts.pickAndReserveScored(avoidReq); okAvoid || leaseAvoid != nil || decAvoid.Mode != "unplaceable" {
		t.Fatalf("avoid+drain placement = ok=%v lease=%v dec=%+v, want unplaceable", okAvoid, leaseAvoid, decAvoid)
	}

	// In-flight completion releases the lease/resources; drain remains active.
	finishDrainRunningJob(d, "", nil, lease)
	finishDrainRunningJob(d, "", nil, lease2)
	st := d.buildWorkerDrainStatus(at)
	hostA := findDrainHostStatus(t, st, "worker-a")
	if hostA.InFlight != 0 || hostA.LeaseCount != 0 || len(hostA.Leases) != 0 || hostA.State != client.WorkerDrainStateDrained {
		t.Fatalf("post-settlement worker-a status = %+v", hostA)
	}
	if d.hosts.busy["worker-a"][0] {
		t.Fatal("GPU reservation survived lease release")
	}

	// Undrain restores placement service.
	resU, apiErr := d.undrainWorkerHost("worker-a")
	if apiErr != nil {
		t.Fatalf("undrain worker-a: %v", apiErr)
	}
	if resU.Host.Drained || resU.Host.State != client.WorkerDrainStateActive || !resU.Host.Schedulable {
		t.Fatalf("undrain result = %+v", resU)
	}
	h4, _, lease4, _, ok4 := d.hosts.pickAndReserveScored(nextReq)
	if !ok4 || h4.Name != "worker-a" || lease4 == nil {
		t.Fatalf("post-undrain placement = host=%q ok=%v, want worker-a", h4.Name, ok4)
	}
	d.hosts.releasePlacementLease(lease4)
}

func TestWorkerDrainPersistsAcrossRestart(t *testing.T) {
	at := placementTestClock()
	d1 := newWorkerDrainTestDaemon(t)
	d1.hosts.now = func() time.Time { return at }
	d1.hosts.register("worker-a", "10.0.0.1:9000", []string{"batch"}, nil)
	res, apiErr := d1.drainWorkerHost("worker-a", client.WorkerDrainRequest{
		Timeout:      "5m",
		CancelPolicy: client.WorkerDrainPolicyWait,
		Reason:       "upgrade",
	})
	if apiErr != nil {
		t.Fatalf("drain: %v", apiErr)
	}
	if res.Host.Deadline == "" || res.Host.Timeout != "5m0s" || res.Host.CancelPolicy != client.WorkerDrainPolicyWait {
		t.Fatalf("drain timeout fields = %+v", res.Host)
	}
	path := d1.workerDrainStatePath()
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("drain state file missing at %s: %v", path, err)
	}
	var persisted drain.File
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &persisted); err != nil {
		t.Fatalf("decode drain state: %v", err)
	}
	if persisted.SchemaVersion != drain.SchemaVersion || len(persisted.Drains) != 1 ||
		persisted.Drains[0].Host != "worker-a" || persisted.Drains[0].Reason != "upgrade" {
		t.Fatalf("persisted drain state = %+v", persisted)
	}

	// Restart: a fresh daemon/host registry observes the durable mark even
	// after the worker re-registers.
	d2 := &daemon{
		state:   d1.state,
		name:    "drain-test-restart",
		store:   store.New(d1.state),
		hosts:   newHostRegistry(time.Minute),
		runner:  workerDrainTestRunner{},
		running: map[string]*runningJob{},
	}
	d2.runtime()
	d2.hosts.now = func() time.Time { return at }
	d2.ensureWorkerDrainsLoaded()
	d2.hosts.register("worker-a", "10.0.0.1:9000", []string{"batch"}, nil)
	if h, _, ok := d2.hosts.pickAndReserveFor("batch", 0, nil); ok {
		t.Fatalf("restarted daemon placed on still-drained host %q", h.Name)
	}
	st := d2.buildWorkerDrainStatus(at)
	hostA := findDrainHostStatus(t, st, "worker-a")
	if !hostA.Drained || hostA.Reason != "upgrade" || hostA.Timeout != "5m0s" ||
		hostA.CancelPolicy != client.WorkerDrainPolicyWait || hostA.Deadline == "" {
		t.Fatalf("restarted drain status = %+v", hostA)
	}

	// Undrain clears both memory and durable state.
	if _, apiErr := d2.undrainWorkerHost("worker-a"); apiErr != nil {
		t.Fatalf("undrain after restart: %v", apiErr)
	}
	d3 := &daemon{
		state:   d1.state,
		name:    "drain-test-restart-2",
		store:   store.New(d1.state),
		hosts:   newHostRegistry(time.Minute),
		runner:  workerDrainTestRunner{},
		running: map[string]*runningJob{},
	}
	d3.runtime()
	d3.hosts.now = func() time.Time { return at }
	d3.hosts.register("worker-a", "10.0.0.1:9000", []string{"batch"}, nil)
	if h, _, ok := d3.hosts.pickAndReserveFor("batch", 0, nil); !ok || h.Name != "worker-a" {
		t.Fatalf("post-undrain restart placement = host=%q ok=%v, want worker-a", h.Name, ok)
	}
}

func TestWorkerDrainQueuesJobAndUndrainRestoresPlacement(t *testing.T) {
	at := placementTestClock()
	d := newWorkerDrainTestDaemon(t)
	d.hosts.now = func() time.Time { return at }
	d.hosts.register("worker-a", "10.0.0.1:9000", []string{"batch"}, nil)
	pl := pipelineRec{
		Pipeline: client.Pipeline{
			Name:      "pipe",
			Placement: "batch",
			Transform: &client.Transform{Image: "alpine"},
		},
		State:   stateRunning,
		Version: 1,
	}
	if err := d.savePipeline(&pl); err != nil {
		t.Fatalf("save pipeline: %v", err)
	}
	if _, apiErr := d.drainWorkerHost("worker-a", client.WorkerDrainRequest{}); apiErr != nil {
		t.Fatalf("drain: %v", apiErr)
	}
	rj := &runningJob{pipeline: "pipe", cancelCh: make(chan struct{}), done: make(chan struct{})}
	rec := &jobRec{ID: "job-wait", Pipeline: "pipe", State: stateRunning, Started: at.Format(time.RFC3339Nano), Version: 1}
	d.jobsMu.Lock()
	d.running["job-wait"] = rj
	d.jobsMu.Unlock()
	placed := make(chan jobPlacement, 1)
	go func() {
		placed <- daemonJobPlacer{d: d}.Place(pl, rj, rec)
	}()

	waitWorkerDrainCondition(t, 2*time.Second, "queued job waiting on drained host", func() bool {
		st := d.buildWorkerDrainStatus(at)
		if st.Queue.Unplaced != 1 || st.Queue.WaitingOnDrained != 1 || len(st.Queue.Jobs) != 1 {
			return false
		}
		if st.Queue.Jobs[0].ID != "job-wait" || st.Queue.Jobs[0].State != "unplaced" ||
			len(st.Queue.Jobs[0].WaitingOn) != 1 || st.Queue.Jobs[0].WaitingOn[0] != "worker-a" {
			return false
		}
		h := findDrainHostStatus(t, st, "worker-a")
		return h.WaitingJobs == 1 && h.Schedulable == false
	})
	select {
	case p := <-placed:
		t.Fatalf("job placed on drained host: %+v", p)
	default:
	}

	// Undrain: the waiting job re-places automatically on the restored host.
	if _, apiErr := d.undrainWorkerHost("worker-a"); apiErr != nil {
		t.Fatalf("undrain: %v", apiErr)
	}
	select {
	case p := <-placed:
		if p.Host == nil || p.Host.Name != "worker-a" || p.Cancelled {
			t.Fatalf("job placement after undrain = %+v", p)
		}
		if p.Release != nil {
			p.Release()
		}
	case <-time.After(3 * time.Second):
		t.Fatal("queued job did not re-place after undrain")
	}
	st := d.buildWorkerDrainStatus(at)
	if st.Queue.Unplaced != 0 || st.Queue.WaitingOnDrained != 0 {
		t.Fatalf("queue after undrain = %+v", st.Queue)
	}
}

func TestWorkerDrainImmediateCancelPolicy(t *testing.T) {
	at := placementTestClock()
	d := newWorkerDrainTestDaemon(t)
	d.hosts.now = func() time.Time { return at }
	d.hosts.register("worker-a", "10.0.0.1:9000", []string{"batch"}, []GpuInfo{{Index: 0, Name: "test-gpu"}})
	req := placement.Request{JobID: "job-run", Pipeline: "pipe", RequiredLabels: []string{"batch"}, GPURequest: 1}
	_, _, lease, _, ok := d.hosts.pickAndReserveScored(req)
	if !ok || lease == nil {
		t.Fatal("initial placement failed")
	}
	rj := addDrainRunningJob(d, "job-run", "pipe", "worker-a", lease)

	res, apiErr := d.drainWorkerHost("worker-a", client.WorkerDrainRequest{
		CancelPolicy: client.WorkerDrainPolicyCancel,
		Reason:       "urgent",
	})
	if apiErr != nil {
		t.Fatalf("drain immediate cancel: %v", apiErr)
	}
	if res.Host.CancelPolicy != client.WorkerDrainPolicyCancel || res.Host.Deadline != "" {
		t.Fatalf("immediate cancel policy fields = %+v", res.Host)
	}
	if res.Host.CancelledAt == "" || len(res.Host.CancelledJobs) != 1 || res.Host.CancelledJobs[0] != "job-run" {
		t.Fatalf("immediate cancellation record = %+v", res.Host)
	}
	if !rj.cancelled.Load() {
		t.Fatal("in-flight job was not cancelled by immediate cancel policy")
	}
	// The job's lease remains until its settle path releases it, then the
	// drained host has no in-flight work but stays excluded.
	finishDrainRunningJob(d, "job-run", rj, lease)
	st := d.buildWorkerDrainStatus(at)
	hostA := findDrainHostStatus(t, st, "worker-a")
	if hostA.InFlight != 0 || hostA.Drained != true || hostA.State != client.WorkerDrainStateDrained {
		t.Fatalf("post-cancel host status = %+v", hostA)
	}
	if _, _, _, _, ok := d.hosts.pickAndReserveScored(placement.Request{JobID: "job-next", RequiredLabels: []string{"batch"}}); ok {
		t.Fatal("drained host received new placement after cancellation")
	}
}

func TestWorkerDrainTimeoutCancelPolicy(t *testing.T) {
	d := newWorkerDrainTestDaemon(t) // real clock for the timer
	d.hosts.register("worker-a", "10.0.0.1:9000", []string{"batch"}, []GpuInfo{{Index: 0, Name: "test-gpu"}})
	req := placement.Request{JobID: "job-timeout", Pipeline: "pipe", RequiredLabels: []string{"batch"}, GPURequest: 1}
	_, _, lease, _, ok := d.hosts.pickAndReserveScored(req)
	if !ok || lease == nil {
		t.Fatal("initial placement failed")
	}
	rj := addDrainRunningJob(d, "job-timeout", "pipe", "worker-a", lease)

	res, apiErr := d.drainWorkerHost("worker-a", client.WorkerDrainRequest{
		Timeout:      "150ms",
		CancelPolicy: client.WorkerDrainPolicyCancel,
	})
	if apiErr != nil {
		t.Fatalf("drain timeout: %v", apiErr)
	}
	if res.Host.CancelPolicy != client.WorkerDrainPolicyCancel || res.Host.Timeout != "150ms" ||
		res.Host.Deadline == "" || res.Host.TimedOut {
		t.Fatalf("timeout drain result = %+v", res.Host)
	}
	if rj.cancelled.Load() {
		t.Fatal("in-flight job cancelled before the timeout deadline")
	}
	waitWorkerDrainCondition(t, 3*time.Second, "timeout cancellation", func() bool {
		return rj.cancelled.Load()
	})
	st := d.buildWorkerDrainStatus(time.Now().UTC())
	hostA := findDrainHostStatus(t, st, "worker-a")
	if hostA.CancelledAt == "" || len(hostA.CancelledJobs) != 1 || hostA.CancelledJobs[0] != "job-timeout" ||
		!hostA.TimedOut {
		t.Fatalf("timeout cancellation status = %+v", hostA)
	}
	finishDrainRunningJob(d, "job-timeout", rj, lease)
	st = d.buildWorkerDrainStatus(time.Now().UTC())
	hostA = findDrainHostStatus(t, st, "worker-a")
	if hostA.InFlight != 0 || !hostA.Drained {
		t.Fatalf("post-timeout settlement status = %+v", hostA)
	}
}

func TestWorkerDrainWaitPolicyTimeoutIsAdvisory(t *testing.T) {
	at := placementTestClock()
	d := newWorkerDrainTestDaemon(t)
	d.hosts.now = func() time.Time { return at }
	d.hosts.register("worker-a", "10.0.0.1:9000", []string{"batch"}, []GpuInfo{{Index: 0, Name: "test-gpu"}})
	_, _, lease, _, ok := d.hosts.pickAndReserveScored(placement.Request{
		JobID: "job-wait-policy", Pipeline: "pipe", RequiredLabels: []string{"batch"}, GPURequest: 1,
	})
	if !ok || lease == nil {
		t.Fatal("initial placement failed")
	}
	rj := addDrainRunningJob(d, "job-wait-policy", "pipe", "worker-a", lease)
	res, apiErr := d.drainWorkerHost("worker-a", client.WorkerDrainRequest{
		Timeout:      "10s",
		CancelPolicy: client.WorkerDrainPolicyWait,
	})
	if apiErr != nil {
		t.Fatalf("drain wait policy: %v", apiErr)
	}
	if res.Host.CancelPolicy != client.WorkerDrainPolicyWait || res.Host.Timeout != "10s" {
		t.Fatalf("wait policy fields = %+v", res.Host)
	}
	later := at.Add(11 * time.Second)
	st := d.buildWorkerDrainStatus(later)
	hostA := findDrainHostStatus(t, st, "worker-a")
	if !hostA.TimedOut || hostA.State != client.WorkerDrainStateDraining || hostA.InFlight != 1 {
		t.Fatalf("wait policy overdue status = %+v", hostA)
	}
	if rj.cancelled.Load() {
		t.Fatal("wait policy cancelled an in-flight job at timeout")
	}
	finishDrainRunningJob(d, "job-wait-policy", rj, lease)
}

func TestWorkerDrainValidationAndPersistenceFailure(t *testing.T) {
	at := placementTestClock()
	d := newWorkerDrainTestDaemon(t)
	d.hosts.now = func() time.Time { return at }
	d.hosts.register("worker-a", "10.0.0.1:9000", []string{"batch"}, nil)

	cases := []struct {
		name string
		req  client.WorkerDrainRequest
		code string
	}{
		{"bad timeout", client.WorkerDrainRequest{Timeout: "soon"}, client.WorkerDrainCodeInvalidTimeout},
		{"negative timeout", client.WorkerDrainRequest{Timeout: "-1s"}, client.WorkerDrainCodeInvalidTimeout},
		{"bad policy", client.WorkerDrainRequest{CancelPolicy: "explode"}, client.WorkerDrainCodeInvalidCancelPolicy},
		{"cancel conflicts wait", client.WorkerDrainRequest{Cancel: true, CancelPolicy: client.WorkerDrainPolicyWait}, client.WorkerDrainCodeInvalidCancelPolicy},
		{"bad reason", client.WorkerDrainRequest{Reason: "line\nbreak"}, client.WorkerDrainCodeInvalidReason},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, apiErr := d.drainWorkerHost("worker-a", tc.req)
			if apiErr == nil || apiErr.status != 400 || apiErr.code != tc.code {
				t.Fatalf("drain validation error = %+v, want status 400 code %s", apiErr, tc.code)
			}
			if strings.Contains(apiErr.message, "\n") || strings.Contains(apiErr.message, "line") {
				t.Fatalf("validation error echoed untrusted reason: %q", apiErr.message)
			}
		})
	}
	if _, _, ok := d.hosts.pickAndReserveFor("batch", 0, nil); !ok {
		t.Fatal("invalid drain request unexpectedly drained host")
	}

	// Obstruct the state-dir health path so persistence fails; the drain
	// must not take effect in memory and must return a redacted 500 error.
	healthPath := filepath.Join(d.state, "health")
	if err := os.RemoveAll(healthPath); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(healthPath, []byte("not a directory"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, apiErr := d.drainWorkerHost("worker-a", client.WorkerDrainRequest{Reason: "blocked"})
	if apiErr == nil || apiErr.status != 500 || apiErr.code != client.WorkerDrainCodePersistenceFailed {
		t.Fatalf("persistence failure error = %+v", apiErr)
	}
	if strings.Contains(apiErr.message, d.state) {
		t.Fatalf("persistence error leaked state path: %q", apiErr.message)
	}
	if h, _, ok := d.hosts.pickAndReserveFor("batch", 0, nil); !ok || h.Name != "worker-a" {
		t.Fatalf("host drained despite persistence failure: host=%q ok=%v", h.Name, ok)
	}
}
