package client

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestExplainClientMethodsAndJSONShape(t *testing.T) {
	var gotMethod, gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotPath = r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasPrefix(r.URL.Path, "/api/v1/explain/pipeline/"):
			_ = json.NewEncoder(w).Encode(ExplainPipeline{
				Name: "p", State: "running", Version: 2, VersionRef: "pipeline:p@2",
				Inputs: []ExplainPipelineInput{}, Workers: []ExplainWorkerEval{},
				EligibleWorkers: []string{}, AvailableWorkers: []string{},
				QueuedJobs: []ExplainQueuedJob{}, RunningJobs: []ExplainQueuedJob{},
				WaitingReasons: []string{},
			})
		case strings.HasPrefix(r.URL.Path, "/api/v1/explain/job/"):
			_ = json.NewEncoder(w).Encode(ExplainJob{
				ID: "j1", Pipeline: "p", Outcome: "blocked",
				InputBindings: []ExplainInputBinding{}, Dependencies: []ExplainDependency{},
				Blockers: []string{"missing finished revision"}, GPUs: []int{},
				Attempts: ExplainAttempts{FailedDatums: []ExplainFailedDatum{}},
				Logs:     ExplainLogTail{Lines: []string{"tail"}},
				Links:    ExplainJobLinks{InputCommits: []string{}},
			})
		case strings.HasPrefix(r.URL.Path, "/api/v1/explain/commit/"):
			_ = json.NewEncoder(w).Encode(ExplainCommit{
				ID: "c1", Repo: "r", Branches: []string{}, Changes: ExplainCommitChanges{Files: []ExplainFileChange{}},
				Deliveries: []ExplainDelivery{}, DownstreamJobs: []ExplainDownstreamJob{},
				Provenance: []string{}, StaleReasons: []string{}, Warnings: []string{},
				Publication: ExplainPublication{SubscriberFailures: []string{}},
			})
		case strings.HasPrefix(r.URL.Path, "/api/v1/explain/worker/"):
			_ = json.NewEncoder(w).Encode(ExplainWorker{
				Name: "w1", State: "healthy", Labels: []string{},
				Capacity:       ExplainWorkerCapacity{GPUDevices: []ExplainGPUDevice{}},
				RunningJobs:    []ExplainWorkerJob{},
				QueuedJobs:     []ExplainWorkerQueuedJob{},
				RecentFailures: []ExplainWorkerFailure{},
				WaitingReasons: []string{},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	c := New(strings.TrimPrefix(srv.URL, "http://"))

	p, err := c.ExplainPipeline("my pipe")
	if err != nil {
		t.Fatalf("ExplainPipeline: %v", err)
	}
	if gotMethod != "GET" || gotPath != "/api/v1/explain/pipeline/my pipe" {
		t.Fatalf("pipeline request = %s %s", gotMethod, gotPath)
	}
	if p.Name != "p" || p.VersionRef != "pipeline:p@2" {
		t.Fatalf("pipeline response wrong: %+v", p)
	}
	j, err := c.ExplainJob("j1")
	if err != nil {
		t.Fatalf("ExplainJob: %v", err)
	}
	if j.Outcome != "blocked" || len(j.Blockers) != 1 || len(j.Logs.Lines) != 1 {
		t.Fatalf("job response wrong: %+v", j)
	}
	cm, err := c.ExplainCommit("c1")
	if err != nil {
		t.Fatalf("ExplainCommit: %v", err)
	}
	if cm.ID != "c1" || cm.Repo != "r" {
		t.Fatalf("commit response wrong: %+v", cm)
	}
	wk, err := c.ExplainWorker("w1")
	if err != nil {
		t.Fatalf("ExplainWorker: %v", err)
	}
	if wk.State != "healthy" || wk.Name != "w1" {
		t.Fatalf("worker response wrong: %+v", wk)
	}

	// Error propagation stays the client's standard decodeError path.
	srv.Close()
	if _, err := c.ExplainJob("x"); err == nil {
		t.Fatal("expected transport error after server close")
	}
}

func TestExplainJSONNullDigestIsExplicit(t *testing.T) {
	b, err := json.Marshal(ExplainJob{ImageDigest: nil})
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	v, ok := m["imageDigest"]
	if !ok {
		t.Fatal("imageDigest key must be present even when unknown")
	}
	if v != nil {
		t.Fatalf("unknown imageDigest = %v, want JSON null", v)
	}
}
