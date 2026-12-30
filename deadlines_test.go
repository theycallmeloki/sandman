package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"sandman/client"
	"sandman/internal/execution"
	"sandman/internal/store"
	"sandman/internal/worker"
)

func createDeadlineTestPipeline(t *testing.T, d *daemon, name, placement, timeout string) {
	t.Helper()
	commitTestFiles(t, d.store, "in", "master", map[string]string{"a.txt": "x"})
	err := d.createPipeline(client.Pipeline{
		Name:      name,
		Placement: placement,
		Transform: &client.Transform{
			Cmd:        []string{"true"},
			JobTimeout: timeout,
		},
		Input: &client.Input{Repo: "in", Glob: "/*"},
	})
	if err != nil {
		t.Fatalf("create pipeline %s: %v", name, err)
	}
}

func TestJobDeadlineTimeoutSettlesKilledWithStructuredEvidenceAndReleasesResources(t *testing.T) {
	state := t.TempDir()
	if err := os.MkdirAll(filepath.Join(state, "logs"), 0o755); err != nil {
		t.Fatal(err)
	}
	d := &daemon{
		state: state, name: "deadline-test", store: store.New(state),
		hosts: newHostRegistry(time.Minute), runner: &blockingRunner{},
		running: map[string]*runningJob{},
	}
	if _, err := d.setQuotaConfig(client.QuotaConfig{
		Enabled: true, DefaultAdmission: quotaAdmissionRefuse,
		Fleet: client.QuotaLimits{Concurrency: 1},
	}); err != nil {
		t.Fatal(err)
	}
	createDeadlineTestPipeline(t, d, "timeout-local", "", "60ms")
	job := waitTerminalJob(t, d, "timeout-local")
	if job.State != stateKilled {
		t.Fatalf("timed-out job state = %s, want killed (reason=%q)", job.State, job.Reason)
	}
	if !job.TimedOut || job.Timeout == nil || job.Timeout.SchemaVersion != client.JobTimeoutSchemaVersion ||
		job.Timeout.Configured != "60ms" || job.Timeout.DeadlineAt == "" || job.Timeout.ExpiredAt == "" ||
		job.Timeout.CancelledBy != "coordinator" || !strings.HasPrefix(job.Timeout.Reason, "job_timeout:") {
		t.Fatalf("job timeout evidence = timedOut=%t timeout=%+v", job.TimedOut, job.Timeout)
	}
	if !strings.HasPrefix(job.Reason, "job_timeout:") {
		t.Fatalf("job reason = %q, want structured timeout prefix", job.Reason)
	}
	rec, err := d.loadJobRec(job.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !rec.TimedOut || rec.Timeout == nil || rec.Manifest == nil || rec.Manifest.Timeout == nil ||
		rec.Manifest.Timeout.Configured != "60ms" || rec.Manifest.Timeout.ExpiredAt == "" ||
		rec.Manifest.State != stateKilled || !strings.HasPrefix(rec.Reason, "job_timeout:") {
		t.Fatalf("persisted timeout record/manifest = %+v manifest=%+v", rec, rec.Manifest)
	}
	// Quota reservation and running handle are released on the timeout path.
	waitForJobCleanup(t, d, "quota reservation leaked after timeout", func() bool {
		qst, qerr := d.quotaStatus()
		return qerr == nil && len(qst.ActiveJobs) == 0 && qst.FleetUsage.Concurrency == 0
	})
	waitForJobCleanup(t, d, "running handle leaked after timeout", func() bool {
		return d.countRunningJobs() == 0
	})

	// Restart preserves the terminal timeout evidence and manifest without
	// fabricating a new outcome.
	raw, err := os.ReadFile(filepath.Join(state, "jobs", job.ID, "job.json"))
	if err != nil {
		t.Fatal(err)
	}
	var onDisk jobRec
	if err := json.Unmarshal(raw, &onDisk); err != nil {
		t.Fatal(err)
	}
	if !onDisk.TimedOut || onDisk.Timeout == nil || onDisk.State != stateKilled {
		t.Fatalf("on-disk timeout record = %+v", onDisk)
	}
	restarted := &daemon{
		state: state, name: "deadline-test-restart", store: store.New(state),
		hosts: newHostRegistry(time.Minute), runner: &blockingRunner{},
		running: map[string]*runningJob{},
	}
	restartedRec, err := restarted.loadJobRec(job.ID)
	if err != nil {
		t.Fatal(err)
	}
	if restartedRec.State != stateKilled || !restartedRec.TimedOut || restartedRec.Timeout == nil ||
		restartedRec.Timeout.ExpiredAt != onDisk.Timeout.ExpiredAt ||
		restartedRec.Manifest == nil || restartedRec.Manifest.Timeout == nil ||
		restartedRec.Manifest.Timeout.ExpiredAt != onDisk.Timeout.ExpiredAt {
		t.Fatalf("restarted timeout record = %+v", restartedRec)
	}
}

func TestJobDeadlineReleasedPlacementLeaseAfterRemoteWorkerTimeout(t *testing.T) {
	state := t.TempDir()
	if err := os.MkdirAll(filepath.Join(state, "logs"), 0o755); err != nil {
		t.Fatal(err)
	}
	d := &daemon{
		state: state, name: "deadline-remote", store: store.New(state),
		hosts: newHostRegistry(time.Minute), running: map[string]*runningJob{},
	}
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	worker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/exec" {
			http.NotFound(w, r)
			return
		}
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
	addr := strings.TrimPrefix(worker.URL, "http://")
	d.hosts.registerWithCapabilities("worker-a", addr, []string{"batch"}, nil, false)
	createDeadlineTestPipeline(t, d, "timeout-remote", "batch", "120ms")
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("job never reached the fake worker")
	}
	job := waitTerminalJob(t, d, "timeout-remote")
	if job.State != stateKilled || !job.TimedOut || job.Timeout == nil || !strings.HasPrefix(job.Reason, "job_timeout:") {
		t.Fatalf("remote timeout job = %+v", job)
	}
	waitForJobCleanup(t, d, "placement lease leaked after timeout", func() bool {
		d.hosts.mu.Lock()
		defer d.hosts.mu.Unlock()
		return len(d.hosts.leases) == 0 && len(d.hosts.busy) == 0
	})
	rec, err := d.loadJobRec(job.ID)
	if err != nil {
		t.Fatal(err)
	}
	if rec.Manifest == nil || rec.Manifest.Timeout == nil || rec.Manifest.Worker.Identity != "worker-a" {
		t.Fatalf("remote timeout manifest = %+v", rec.Manifest)
	}
}

func TestWorkerExpiredJobDeadlineRequestReportsStructuredTimeoutFlag(t *testing.T) {
	res := worker.Executor{Name: "worker-test"}.Run(context.Background(), execution.ExecRequest{
		Cname:      "sandman-expired-deadline",
		DeadlineAt: time.Now().Add(-time.Second).UTC().Format(time.RFC3339Nano),
	}, nil)
	if !res.JobDeadlineExpired || !res.TimedOut || res.Error == "" {
		t.Fatalf("expired worker request result = %+v", res)
	}
	if !strings.Contains(res.Error, "job deadline exceeded") {
		t.Fatalf("expired worker request error = %q", res.Error)
	}
}
