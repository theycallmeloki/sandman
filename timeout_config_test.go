package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"sandman/client"
	"sandman/internal/store"
)

func TestPipelineSpecTimeoutValidation(t *testing.T) {
	valid := client.Pipeline{
		Name: "timeout-valid",
		Transform: &client.Transform{
			Image: "alpine:3.21", Cmd: []string{"true"},
			QueueTimeout: "1m", PlacementTimeout: "2m", PreparationTimeout: "3m",
			EvaluationTimeout: "4m", PublicationTimeout: "5m", TotalTimeout: "10m",
		},
		Input: &client.Input{Repo: "in", Glob: "/*"},
	}
	if err := validatePipelineSpec(valid); err != nil {
		t.Fatalf("valid pipeline timeouts rejected: %v", err)
	}
	cases := []struct {
		name string
		edit func(*client.Transform)
		want string
	}{
		{"bad queue", func(tr *client.Transform) { tr.QueueTimeout = "later" }, "queueTimeout"},
		{"zero total", func(tr *client.Transform) { tr.TotalTimeout = "0s" }, "totalTimeout"},
		{"evaluation exceeds total", func(tr *client.Transform) { tr.EvaluationTimeout = "11m" }, "evaluationTimeout"},
		{"job exceeds total", func(tr *client.Transform) { tr.JobTimeout = "11m" }, "jobTimeout"},
	}
	for _, tc := range cases {
		p := valid
		tr := *valid.Transform
		tc.edit(&tr)
		p.Transform = &tr
		err := validatePipelineSpec(p)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%s: err=%v want mention %q", tc.name, err, tc.want)
		}
	}
}

func TestTotalTimeoutArmsWholeJobDeadline(t *testing.T) {
	state := t.TempDir()
	if err := os.MkdirAll(filepath.Join(state, "logs"), 0o755); err != nil {
		t.Fatal(err)
	}
	d := &daemon{
		state: state, name: "total-timeout-test", store: store.New(state),
		hosts: newHostRegistry(0), runner: &blockingRunner{},
		running: map[string]*runningJob{},
	}
	commitTestFiles(t, d.store, "in", "master", map[string]string{"a.txt": "x"})
	if err := d.createPipeline(client.Pipeline{
		Name: "total-timeout",
		Transform: &client.Transform{
			Cmd: []string{"true"}, TotalTimeout: "60ms",
		},
		Input: &client.Input{Repo: "in", Glob: "/*"},
	}); err != nil {
		t.Fatalf("create total-timeout pipeline: %v", err)
	}
	job := waitTerminalJob(t, d, "total-timeout")
	if job.State != stateKilled || !job.TimedOut || job.Timeout == nil ||
		job.Timeout.Configured != "60ms" || !strings.HasPrefix(job.Timeout.Reason, "job_timeout:") {
		t.Fatalf("total-timeout job = state=%s timedOut=%t timeout=%+v reason=%q", job.State, job.TimedOut, job.Timeout, job.Reason)
	}
	// Terminal job.json is persisted before the orchestrator unwinds and
	// finishes background settlement; wait for cleanup before TempDir
	// removal (observed as a macOS CI unlinkat race).
	waitForJobCleanup(t, d, "total timeout job cleanup", func() bool {
		return d.countRunningJobs() == 0
	})
	waitTerminalDeliveries(t, d)
}

func TestPipelineAPITimeoutValidationError(t *testing.T) {
	d := newExplainTestDaemon(t)
	h := d.apiHandler()
	body := `{"name":"bad-timeout","transform":{"image":"alpine:3.21","cmd":["true"],"totalTimeout":"5m","queueTimeout":"6m"},"input":{"repo":"in","glob":"/*"}}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/pipelines", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("invalid timeout pipeline status=%d body=%s", rr.Code, rr.Body.String())
	}
}
