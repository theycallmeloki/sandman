package cli

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"sandman/client"
)

func explainTestServer(t *testing.T) *httptest.Server {
	t.Helper()
	pipeline := client.ExplainPipeline{
		Name: "demo", State: "crashed", Reason: "no execution host", Version: 2,
		VersionRef: "pipeline:demo@2", SpecCommit: "spec-1", Ready: true,
		LastSuccessAt: "2026-12-15T10:00:00Z",
		Inputs: []client.ExplainPipelineInput{{
			Key: "in", Name: "in", Repo: "in", Branch: "master", Path: []int{},
			Ready: true, Status: "ready", HeadCommit: "c1", LatestCommit: "c1", LatestFinished: true,
		}},
		Placement: client.ExplainPlacement{Label: "gpu", GPUPerDatum: 1, GPURequest: 2, Parallelism: 2},
		Workers: []client.ExplainWorkerEval{{
			Name: "w1", State: "healthy", Labels: []string{"gpu"}, AdvertisedGPUs: 1,
			FreeGPUs: 1, Eligible: false, Available: false, Reason: "requires 2 GPUs; worker advertises 1",
		}},
		EligibleWorkers: []string{}, AvailableWorkers: []string{},
		QueuedJobs: []client.ExplainQueuedJob{{
			ID: "j1", Pipeline: "demo", State: "queued", Started: "2026-12-15T10:00:00Z",
			QueueAgeSeconds: 12.5, InputCommits: []string{"c1"},
			Blockers: []string{"unavailable worker: no execution host with 2 free GPUs"},
		}},
		RunningJobs:           []client.ExplainQueuedJob{},
		OldestQueueAgeSeconds: 12.5,
		WaitingReasons:        []string{"unavailable worker: no execution host with 2 free GPUs"},
	}
	job := client.ExplainJob{
		ID: "j1", Pipeline: "demo", PipelineVersion: 2, PipelineVersionRef: "pipeline:demo@2",
		State: "queued", Outcome: "blocked", Reason: "blocked", Image: "alpine",
		ImageDigest: nil, Worker: "", WorkerKnown: false, GPUs: []int{},
		Assessment: &client.AssessmentSummary{
			Available: true, Origin: client.AssessmentOriginPersisted, Persisted: true,
			ID: "ra-job-j1", AssessmentHash: "hash-j1", RulesVersion: 1,
			Classification: "production_ready", ProductionEligible: true,
			Reasons:  []client.AssessmentReason{},
			Warnings: []client.AssessmentWarning{{Code: "quality_policy_absent", Message: "no quality policy was declared"}},
		},
		Started: "2026-12-15T10:00:00Z", QueueAgeSeconds: 12.5, RunDurationSeconds: 0,
		InputBindingVersion: 1,
		InputBindings: []client.ExplainInputBinding{{
			Path: []int{}, Key: "in", Name: "in", Repo: "in", Branch: "master",
			Commit: "c1", CommitReady: true,
		}},
		InputCommits: []string{"c1"}, Terminal: false,
		Blockers: []string{"missing finished revision for input in (in@master)"},
		Dependencies: []client.ExplainDependency{{
			Key: "in", Repo: "in", Branch: "master", Commit: "c1", State: "ready",
		}},
		Attempts: client.ExplainAttempts{
			DatumCount: 1, Succeeded: 1, FailedDatums: []client.ExplainFailedDatum{},
		},
		DatumResults: []client.ManifestDatumResult{{
			DatumID: "d1", Outcome: "success", InputHash: "in-hash",
			OutputCommit: "out1",
			OutputFiles:  []client.ManifestDatumFile{{Path: "out.txt", Hash: "blob-a", Size: 3}},
		}},
		Logs: client.ExplainLogTail{
			Lines: []string{"hello", "world"}, LineCount: 2, ByteCount: 10, FileBytes: 10,
			MaxLines: 20, MaxBytes: 4096,
		},
		Links: client.ExplainJobLinks{
			Pipeline: "demo", PipelineVersion: "pipeline:demo@2",
			InputCommits: []string{"c1"}, OutputCommit: "out1",
		},
	}
	commit := client.ExplainCommit{
		ID: "c1", Repo: "in", Branch: "master", Branches: []string{},
		Parent: "p0", ParentExists: true, Open: false, Finished: true, AgeSeconds: 5,
		Assessment: &client.AssessmentSummary{
			Available: true, Origin: client.AssessmentOriginPersisted, Persisted: true,
			ID: "ra-commit-c1", AssessmentHash: "hash-c1", RulesVersion: 1,
			Classification: "production_ready", ProductionEligible: true,
			Reasons: []client.AssessmentReason{}, Warnings: []client.AssessmentWarning{},
		},
		Changes: client.ExplainCommitChanges{
			Total: 1, Added: 1, Files: []client.ExplainFileChange{{Path: "a.txt", Change: "added", Size: 3}},
		},
		Publication: client.ExplainPublication{
			Status: "stuck", Pending: true, Stuck: true,
			SubscriberFailures: []string{"delivery on branch master subscriber p failed: boom"},
		},
		Deliveries: []client.ExplainDelivery{{
			Key: "k", Branch: "master", State: "pending", Notify: true,
			Pending: true, Stuck: true,
			Subscribers: []client.ExplainSubscriber{{
				Pipeline: "p", State: "failed", Attempts: 2, LastError: "boom",
			}},
		}},
		DownstreamJobs: []client.ExplainDownstreamJob{{
			ID: "j1", Pipeline: "demo", State: "queued",
		}},
		DownstreamJobCount: 1, ProducerJob: "jp",
		Provenance: []string{"src1"}, ProvenanceCount: 1,
		Orphaned: true, Stale: true, StaleReasons: []string{"delivery pending too long"},
		Warnings: []string{"finished commit is orphaned: no branch head reaches it"},
	}
	worker := client.ExplainWorker{
		Name: "w1", Found: true, State: "healthy", Address: "10.0.0.1:9000",
		Heartbeat: "2026-12-15T10:00:00Z", HeartbeatAgeSeconds: 1, Version: "0.3.11",
		DockerVersion: "24.0", Labels: []string{"gpu"},
		Capacity: client.ExplainWorkerCapacity{
			GPUs: 1, FreeGPUs: 1, GPUMemoryMiB: 40960,
			GPUDevices: []client.ExplainGPUDevice{{Index: 0, Name: "A100", MemoryMiB: 40960}},
		},
		RunningJobs: []client.ExplainWorkerJob{{
			ID: "jrun", Pipeline: "demo", State: "running", QueueAgeSeconds: 1, GPUs: []int{0},
		}},
		QueuedJobs: []client.ExplainWorkerQueuedJob{{
			ID: "j1", Pipeline: "demo", QueueAgeSeconds: 2, Placement: "gpu", GPURequest: 2,
			Schedulable: false,
			Reasons:     []string{"requires 2 GPUs; worker advertises 1"},
		}},
		RecentFailures: []client.ExplainWorkerFailure{{
			JobID: "jfail", Pipeline: "demo", Reason: "exit 1",
		}},
		WaitingReasons: []string{},
	}
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/explain/pipeline/demo":
			_ = json.NewEncoder(w).Encode(pipeline)
		case "/api/v1/explain/job/j1":
			_ = json.NewEncoder(w).Encode(job)
		case "/api/v1/explain/commit/c1":
			_ = json.NewEncoder(w).Encode(commit)
		case "/api/v1/explain/worker/w1":
			_ = json.NewEncoder(w).Encode(worker)
		default:
			http.NotFound(w, r)
		}
	}))
}

func runExplainCommand(t *testing.T, args ...string) string {
	t.Helper()
	var out bytes.Buffer
	cmd := newExplainCmd()
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs(args)
	if err := cmd.Execute(); err != nil {
		t.Fatalf("execute explain %v: %v", args, err)
	}
	return out.String()
}

func TestExplainCLIJSONAndHuman(t *testing.T) {
	srv := explainTestServer(t)
	defer srv.Close()
	SetAddr(strings.TrimPrefix(srv.URL, "http://"))
	SetAuth("", "")

	cases := []struct {
		name    string
		args    []string
		wantKey string
		human   []string
	}{
		{
			"pipeline",
			[]string{"pipeline", "demo"},
			"waitingReasons",
			[]string{"pipeline demo", "state: crashed", "gpuRequest=2", "unavailable worker", "oldest queue age"},
		},
		{
			"job",
			[]string{"job", "j1"},
			"inputBindings",
			[]string{"job j1", "outcome=blocked", "assessment: origin=persisted persisted=true available=true rulesVersion=1 id=ra-job-j1 hash=hash-j1 classification=production_ready productionEligible=true", "warning quality_policy_absent", "input bindings", "missing finished revision", "datum results: 1", "out.txt hash=blob-a size=3", "links:"},
		},
		{
			"commit",
			[]string{"commit", "c1"},
			"publication",
			[]string{"commit c1", "assessment: origin=persisted persisted=true available=true rulesVersion=1 id=ra-commit-c1 hash=hash-c1 classification=production_ready productionEligible=true", "orphaned: true", "publication: status=stuck", "subscriber failure", "downstream jobs: 1"},
		},
		{
			"worker",
			[]string{"worker", "w1"},
			"capacity",
			[]string{"worker w1", "state: healthy", "capacity: gpus=1", "requires 2 GPUs", "recent failures: 1"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out := runExplainCommand(t, append(tc.args, "--json")...)
			var m map[string]any
			if err := json.Unmarshal([]byte(out), &m); err != nil {
				t.Fatalf("explain %s --json not JSON: %v\n%s", tc.name, err, out)
			}
			if _, ok := m[tc.wantKey]; !ok {
				t.Fatalf("explain %s JSON missing %q: %v", tc.name, tc.wantKey, m)
			}
			human := runExplainCommand(t, tc.args...)
			for _, want := range tc.human {
				if !strings.Contains(human, want) {
					t.Fatalf("explain %s human output missing %q:\n%s", tc.name, want, human)
				}
			}
		})
	}
}

func TestExplainJobJSONDatumResults(t *testing.T) {
	srv := explainTestServer(t)
	defer srv.Close()
	SetAddr(strings.TrimPrefix(srv.URL, "http://"))
	SetAuth("", "")

	out := runExplainCommand(t, "job", "j1", "--json")
	var doc struct {
		DatumResults []client.ManifestDatumResult `json:"datumResults"`
	}
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("explain job --json: %v\n%s", err, out)
	}
	if len(doc.DatumResults) != 1 {
		t.Fatalf("datumResults = %+v, want 1", doc.DatumResults)
	}
	dr := doc.DatumResults[0]
	if dr.DatumID != "d1" || dr.OutputCommit != "out1" || len(dr.OutputFiles) != 1 ||
		dr.OutputFiles[0].Path != "out.txt" || dr.OutputFiles[0].Hash != "blob-a" || dr.OutputFiles[0].Size != 3 {
		t.Fatalf("datum result refs = %+v", dr)
	}
}
