package cli

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"

	"sandman/client"
	"sandman/internal/project"
)

type statusHTTPServer struct {
	mu          sync.Mutex
	repos       map[string]bool
	pipelines   map[string]client.PipelineInfo
	secrets     map[string]bool
	health      client.HealthReport
	jobs        []client.Job
	explains    map[string]client.ExplainPipeline
	jobExplains map[string]client.ExplainJob
	txs         []client.Transaction
	requests    int
	nonGET      int
}

func newStatusHTTPServer() *statusHTTPServer {
	return &statusHTTPServer{
		repos:       map[string]bool{},
		pipelines:   map[string]client.PipelineInfo{},
		secrets:     map[string]bool{},
		explains:    map[string]client.ExplainPipeline{},
		jobExplains: map[string]client.ExplainJob{},
	}
}

func (s *statusHTTPServer) writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func (s *statusHTTPServer) err(w http.ResponseWriter, status int, msg string) {
	w.WriteHeader(status)
	s.writeJSON(w, map[string]string{"error": msg})
}

func (s *statusHTTPServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.requests++
	if r.Method != http.MethodGet {
		s.nonGET++
		s.err(w, http.StatusMethodNotAllowed, "read-only status fake")
		return
	}
	switch {
	case r.URL.Path == "/api/v1/repos":
		names := make([]string, 0, len(s.repos))
		for n := range s.repos {
			names = append(names, n)
		}
		sort.Strings(names)
		out := make([]client.Repo, 0, len(names))
		for _, n := range names {
			out = append(out, client.Repo{Name: n})
		}
		s.writeJSON(w, out)
	case r.URL.Path == "/api/v1/pipelines":
		names := make([]string, 0, len(s.pipelines))
		for n := range s.pipelines {
			names = append(names, n)
		}
		sort.Strings(names)
		out := make([]client.PipelineInfo, 0, len(names))
		for _, n := range names {
			pi := s.pipelines[n]
			pi.Name = n
			out = append(out, pi)
		}
		s.writeJSON(w, out)
	case r.URL.Path == "/api/v1/secrets":
		names := make([]string, 0, len(s.secrets))
		for n := range s.secrets {
			names = append(names, n)
		}
		sort.Strings(names)
		out := make([]client.SecretInfo, 0, len(names))
		for _, n := range names {
			out = append(out, client.SecretInfo{Name: n, Type: "Opaque"})
		}
		s.writeJSON(w, out)
	case r.URL.Path == "/api/v1/health":
		s.writeJSON(w, s.health)
	case r.URL.Path == "/api/v1/jobs/query":
		q := r.URL.Query()
		pipeline := q.Get("pipeline")
		states := map[string]bool{}
		for _, st := range q["state"] {
			states[st] = true
		}
		limit := 1000
		if raw := q.Get("limit"); raw != "" {
			if n, err := strconv.Atoi(raw); err == nil {
				limit = n
			}
		}
		var matching []client.Job
		for _, j := range s.jobs {
			if pipeline != "" && j.Pipeline != pipeline {
				continue
			}
			if len(states) > 0 && !states[j.State] {
				continue
			}
			matching = append(matching, j)
		}
		sort.Slice(matching, func(i, j int) bool {
			if matching[i].Started != matching[j].Started {
				return matching[i].Started > matching[j].Started
			}
			return matching[i].ID < matching[j].ID
		})
		total := len(matching)
		if limit > 0 && len(matching) > limit {
			matching = matching[:limit]
		}
		if matching == nil {
			matching = []client.Job{}
		}
		s.writeJSON(w, client.JobPage{Jobs: matching, Total: total, Limit: limit, HasMore: total > len(matching)})
	case strings.HasPrefix(r.URL.Path, "/api/v1/explain/pipeline/"):
		name := strings.TrimPrefix(r.URL.Path, "/api/v1/explain/pipeline/")
		ex, ok := s.explains[name]
		if !ok {
			pi, exists := s.pipelines[name]
			if !exists {
				s.err(w, http.StatusNotFound, fmt.Sprintf("pipeline %q not found", name))
				return
			}
			state := pi.State
			if state == "" {
				state = "running"
			}
			ex = client.ExplainPipeline{Name: name, State: state, Reason: pi.Reason, Stopped: pi.Stopped, Ready: true, Version: pi.Version}
		}
		s.writeJSON(w, ex)
	case strings.HasPrefix(r.URL.Path, "/api/v1/explain/job/"):
		id := strings.TrimPrefix(r.URL.Path, "/api/v1/explain/job/")
		ex, ok := s.jobExplains[id]
		if !ok {
			for _, j := range s.jobs {
				if j.ID == id {
					ex = client.ExplainJob{ID: j.ID, Pipeline: j.Pipeline, State: j.State, Reason: j.Reason, Started: j.Started, Finished: j.Finished}
					ok = true
					break
				}
			}
		}
		if !ok {
			s.err(w, http.StatusNotFound, fmt.Sprintf("job %q not found", id))
			return
		}
		s.writeJSON(w, ex)
	case r.URL.Path == "/api/v1/transactions":
		txs := s.txs
		if txs == nil {
			txs = []client.Transaction{}
		}
		s.writeJSON(w, txs)
	default:
		s.err(w, http.StatusNotFound, "not found")
	}
}

func startStatusServer(t *testing.T, srv *statusHTTPServer) {
	t.Helper()
	ts := httptest.NewServer(srv)
	t.Cleanup(ts.Close)
	oldAddr := addr
	SetAddr(strings.TrimPrefix(ts.URL, "http://"))
	t.Cleanup(func() { SetAddr(oldAddr) })
}

func seedStatusDeployed(t *testing.T, srv *statusHTTPServer, path string) {
	t.Helper()
	p, rep := project.ParseFile(path)
	if !rep.Valid {
		t.Fatalf("project did not validate: %+v", rep.Diagnostics)
	}
	specs, err := p.ClientPipelines()
	if err != nil {
		t.Fatalf("ClientPipelines: %v", err)
	}
	srv.repos["raw-data"] = true
	srv.secrets["registry-token"] = true
	for _, spec := range specs {
		spec = normalizeCLISpec(spec)
		spec.Update = false
		info := cliInfoFromSpec(spec, 1)
		info.State = "running"
		srv.pipelines[spec.Name] = info
		srv.repos[spec.Name] = true
	}
}

func decodeStatusJSON(t *testing.T, out string) project.StatusReport {
	t.Helper()
	var rep project.StatusReport
	if err := json.Unmarshal([]byte(out), &rep); err != nil {
		t.Fatalf("status --json output: %v\n%s", err, out)
	}
	return rep
}

func TestProjectStatusCLIEndToEnd(t *testing.T) {
	srv := newStatusHTTPServer()
	startStatusServer(t, srv)
	srv.health = client.HealthReport{SchemaVersion: client.HealthSchemaVersion, Status: client.HealthStatusHealthy}
	path := writeCLIProject(t, cliProjectYAML("python train.py"))

	// Fresh/not-deployed project: human and JSON derive from the same
	// report; no server state is touched.
	out, errOut, err := runCLIProjectCmd(t, newProjectStatusCmd(), path)
	if err != nil {
		t.Fatalf("status fresh: %v (stderr=%s)", err, errOut)
	}
	for _, want := range []string{
		"status: not-deployed",
		"project: ml-demo (" + path + ")",
		"raw-data: missing",
		"deployed: no; local change: create (v1)",
		"drift: changed",
		"new repos: raw-data",
		"missing secrets: registry-token",
		"jobs: queued=0 running=0 failed=0",
		"recent failures: (none)",
		"open: none",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("fresh status output missing %q:\n%s", want, out)
		}
	}
	outJSON, _, err := runCLIProjectCmd(t, newProjectStatusCmd(), path, "--json")
	if err != nil {
		t.Fatalf("status fresh --json: %v", err)
	}
	fresh := decodeStatusJSON(t, outJSON)
	if fresh.Status != project.StatusNotDeployed || fresh.Project != "ml-demo" ||
		len(fresh.Pipelines) != 1 || fresh.Pipelines[0].Change != project.ActionCreate {
		t.Fatalf("fresh JSON = %+v", fresh)
	}

	// Deployed in-sync project.
	seedStatusDeployed(t, srv, path)
	out, errOut, err = runCLIProjectCmd(t, newProjectStatusCmd(), path)
	if err != nil {
		t.Fatalf("status in-sync: %v (stderr=%s)", err, errOut)
	}
	for _, want := range []string{
		"status: in-sync",
		"raw-data: deployed",
		"deployed: v1; local change: noop (v1)",
		"health: state=running ready=true stopped=false queued=0 running=0 failed=0",
		"drift: none",
		"jobs: queued=0 running=0 failed=0",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("in-sync status output missing %q:\n%s", want, out)
		}
	}
	outJSON, _, err = runCLIProjectCmd(t, newProjectStatusCmd(), path, "--json")
	if err != nil {
		t.Fatalf("status in-sync --json: %v", err)
	}
	inSync := decodeStatusJSON(t, outJSON)
	if inSync.Status != project.StatusInSync || inSync.Drift.Changed ||
		len(inSync.Pipelines) != 1 || inSync.Pipelines[0].CurrentVersion != 1 ||
		inSync.Pipelines[0].Change != project.ActionNoop ||
		inSync.Pipelines[0].Health.State != "running" || !inSync.Pipelines[0].Health.Ready {
		t.Fatalf("in-sync JSON = %+v", inSync)
	}

	// Drifted: local definition changed the transform command.
	localPath := writeCLIProject(t, cliProjectYAML("python train2.py"))
	out, _, err = runCLIProjectCmd(t, newProjectStatusCmd(), localPath)
	if err != nil {
		t.Fatalf("status drifted: %v", err)
	}
	for _, want := range []string{
		"status: drifted",
		"deployed: v1; local change: update -> v2 [transform]",
		"drift: changed",
		"changed pipelines: train",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("drifted status output missing %q:\n%s", want, out)
		}
	}
	outJSON, _, err = runCLIProjectCmd(t, newProjectStatusCmd(), localPath, "--json")
	if err != nil {
		t.Fatalf("status drifted --json: %v", err)
	}
	drifted := decodeStatusJSON(t, outJSON)
	if drifted.Status != project.StatusDrifted || !drifted.Drift.Changed ||
		len(drifted.Pipelines) != 1 || drifted.Pipelines[0].Change != project.ActionUpdate ||
		drifted.Pipelines[0].NextVersion != 2 {
		t.Fatalf("drifted JSON = %+v", drifted)
	}

	// Failed pipeline and jobs with explain hints, plus an open
	// project-scoped transaction.
	pi := srv.pipelines["train"]
	pi.State = "failure"
	pi.Reason = "boom"
	srv.pipelines["train"] = pi
	srv.explains["train"] = client.ExplainPipeline{
		Name: "train", State: "failure", Reason: "boom", Ready: false, Version: 1,
		WaitingReasons: []string{"boom"},
		QueuedJobs: []client.ExplainQueuedJob{{
			ID: "q1", Pipeline: "train", State: "queued",
			Started: "2026-01-01T00:00:03Z", QueueAgeSeconds: 12,
			Blockers: []string{"no eligible worker"},
		}},
	}
	srv.jobs = []client.Job{
		{ID: "j-fail", Pipeline: "train", State: "failure", Reason: "exit 1",
			Started: "2026-01-01T00:00:01Z", Finished: "2026-01-01T00:00:02Z"},
		{ID: "q1", Pipeline: "train", State: "queued", Started: "2026-01-01T00:00:03Z"},
	}
	srv.jobExplains["j-fail"] = client.ExplainJob{
		ID: "j-fail", Pipeline: "train", State: "failure", Outcome: "failed",
		Reason: "exit 1", Started: "2026-01-01T00:00:01Z", Finished: "2026-01-01T00:00:02Z",
		Blockers: []string{"upstream input missing"},
		Attempts: client.ExplainAttempts{FailedDatums: []client.ExplainFailedDatum{{
			ID: "d1", Outcome: "failed", Tries: 3, Reason: "bad input",
		}}},
	}
	srv.txs = []client.Transaction{{
		ID: "tx-open",
		Ops: []client.TxOpView{
			{Kind: "update", Pipeline: "train"},
			{Kind: "create", Pipeline: "elsewhere"},
		},
	}}
	out, _, err = runCLIProjectCmd(t, newProjectStatusCmd(), path)
	if err != nil {
		t.Fatalf("status failed: %v", err)
	}
	for _, want := range []string{
		"status: failed",
		"health: state=failure",
		"hint: sandman explain pipeline train",
		"jobs: queued=1 running=0 failed=1",
		"no eligible worker",
		"hint=sandman explain job q1",
		"recent failures:",
		"reason=exit 1",
		"hint=sandman explain job j-fail",
		"failed datum d1: tries=3 reason=bad input",
		"tx-open state=open ops=update train",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("failed status output missing %q:\n%s", want, out)
		}
	}
	outJSON, _, err = runCLIProjectCmd(t, newProjectStatusCmd(), path, "--json")
	if err != nil {
		t.Fatalf("status failed --json: %v", err)
	}
	failed := decodeStatusJSON(t, outJSON)
	if failed.Status != project.StatusFailed ||
		failed.Pipelines[0].Health.Hint != "sandman explain pipeline train" ||
		failed.Jobs.Queued != 1 || failed.Jobs.Failed != 1 ||
		len(failed.Jobs.QueuedJobs) != 1 ||
		len(failed.Jobs.QueuedJobs[0].Blockers) != 1 ||
		len(failed.Jobs.RecentFailures) != 1 ||
		failed.Jobs.RecentFailures[0].Hint != "sandman explain job j-fail" ||
		len(failed.Jobs.RecentFailures[0].FailedDatums) != 1 ||
		len(failed.Transactions.Open) != 1 ||
		len(failed.Transactions.Open[0].Ops) != 1 {
		t.Fatalf("failed JSON = %+v", failed)
	}
	if srv.nonGET != 0 {
		t.Fatalf("status issued %d non-GET requests", srv.nonGET)
	}
}

func TestProjectStatusCLIMissingErrors(t *testing.T) {
	// Missing positional argument.
	_, _, err := runCLIProjectCmd(t, newProjectStatusCmd())
	if err == nil {
		t.Fatal("status without project argument must fail")
	}

	// Missing local file: loadProjectForPlan reports the io diagnostic and
	// returns ErrInvalid before contacting any daemon.
	missing := filepath.Join(t.TempDir(), "nope.yaml")
	_, errOut, err := runCLIProjectCmd(t, newProjectStatusCmd(), missing)
	if err == nil || !strings.Contains(err.Error(), project.ErrInvalid.Error()) {
		t.Fatalf("missing file error = %v", err)
	}
	if !strings.Contains(errOut, "cannot read project file") || !strings.Contains(errOut, missing) {
		t.Fatalf("missing file stderr = %q", errOut)
	}

	// Missing project name in the local definition.
	badPath := filepath.Join(t.TempDir(), "sandman.yaml")
	if err := os.WriteFile(badPath, []byte("apiVersion: sandman/v1\nkind: Project\npipelines:\n  - name: p\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, errOut, err = runCLIProjectCmd(t, newProjectStatusCmd(), badPath)
	if err == nil || !strings.Contains(err.Error(), project.ErrInvalid.Error()) {
		t.Fatalf("missing project name error = %v", err)
	}
	if !strings.Contains(errOut, "project name is required") {
		t.Fatalf("missing project name stderr = %q", errOut)
	}
}

// TestProjectStatusOperationalDistinctions is the bounded CLI acceptance check
// for operational status: definition-in-sync configuration is distinct from
// data success, and failing-run, unavailable-input, and no-worker evidence are
// rendered and encoded without being reported as ready or eligible.
func TestProjectStatusOperationalDistinctions(t *testing.T) {
	srv := newStatusHTTPServer()
	startStatusServer(t, srv)
	srv.health = client.HealthReport{SchemaVersion: client.HealthSchemaVersion, Status: client.HealthStatusHealthy}
	path := writeCLIProject(t, cliProjectYAML("python train.py"))
	seedStatusDeployed(t, srv, path)

	// 1. Definition in sync, no data run yet: configuration success must not
	// be reported as data success.
	outJSON, _, err := runCLIProjectCmd(t, newProjectStatusCmd(), path, "--json")
	if err != nil {
		t.Fatalf("status in-sync no-data --json: %v", err)
	}
	rep := decodeStatusJSON(t, outJSON)
	if rep.Status != project.StatusInSync ||
		!rep.Operational.Configuration.DefinitionInSync ||
		rep.Operational.Configuration.State != project.StatusInSync ||
		rep.Operational.Data.State != project.OperationalDataNoData {
		t.Fatalf("in-sync no-data operational = %+v / %+v", rep.Operational.Configuration, rep.Operational.Data)
	}
	if len(rep.Operational.Pipelines) != 1 {
		t.Fatalf("operational pipelines = %+v", rep.Operational.Pipelines)
	}
	op := rep.Operational.Pipelines[0]
	if op.DefinitionSync.State != project.StatusInSync || !op.DefinitionSync.Deployed ||
		!op.WorkersKnown || !op.Inputs.Known || !op.Inputs.Ready ||
		!op.LastRunKnown || op.LastRun != nil || !op.Output.Known || op.Output.Available ||
		op.Promotion.Known {
		t.Fatalf("in-sync no-data pipeline operational = %+v", op)
	}
	out, _, err := runCLIProjectCmd(t, newProjectStatusCmd(), path)
	if err != nil {
		t.Fatalf("status in-sync no-data human: %v", err)
	}
	for _, want := range []string{
		"operational: configuration=in-sync definitionSync=true data=no-data outputs=0 failing=0",
		"definition: sync=in-sync deployed=true change=noop",
		"workers: eligible=(none) available=(none)",
		"inputs: ready=true (0/0)",
		"last run: none",
		"output: unavailable",
		"promotion: unknown",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("in-sync no-data human output missing %q:\n%s", want, out)
		}
	}

	// 2. Failing run with unavailable input and no eligible/available worker.
	quality := &client.JobQuality{State: client.QualityStateQuarantined, Policy: client.QualityPolicyQuarantine, Quarantined: true}
	pi := srv.pipelines["train"]
	pi.State = "failure"
	pi.Reason = "quality gate failed"
	pi.LastQuality = quality
	srv.pipelines["train"] = pi
	srv.explains["train"] = client.ExplainPipeline{
		Name: "train", State: "failure", Reason: "quality gate failed", Ready: false, Version: 1,
		Inputs: []client.ExplainPipelineInput{{
			Name: "raw_files", Key: "raw_files", Repo: "raw-data", Branch: "master",
			Status: "unfinished", Ready: false,
		}},
		EligibleWorkers:  []string{},
		AvailableWorkers: []string{},
		WaitingReasons:   []string{"unavailable worker: no execution host bearing placement label \"cpu\""},
	}
	srv.jobs = []client.Job{
		{ID: "j-success", Pipeline: "train", State: "success",
			Started: "2026-01-01T00:00:01Z", Finished: "2026-01-01T00:00:02Z", OutputCommit: "commit-1"},
		{ID: "j-fail", Pipeline: "train", State: "failure", Reason: "quality gate failed",
			Started: "2026-01-01T00:00:03Z", Finished: "2026-01-01T00:00:04Z",
			Outcome: &client.JobOutcome{Execution: "failed"}},
	}
	srv.jobExplains["j-success"] = client.ExplainJob{
		ID: "j-success", Pipeline: "train", State: "success",
		Assessment: &client.AssessmentSummary{
			Available: true, ID: "assessment-1", AssessmentHash: "hash-1",
			Classification: "production_ready", ProductionEligible: true,
		},
	}
	srv.jobExplains["j-fail"] = client.ExplainJob{
		ID: "j-fail", Pipeline: "train", State: "failure", Outcome: "failed",
		Reason: "quality gate failed", Started: "2026-01-01T00:00:03Z", Finished: "2026-01-01T00:00:04Z",
	}
	outJSON, _, err = runCLIProjectCmd(t, newProjectStatusCmd(), path, "--json")
	if err != nil {
		t.Fatalf("status failing --json: %v", err)
	}
	rep = decodeStatusJSON(t, outJSON)
	op = rep.Operational.Pipelines[0]
	if rep.Status != project.StatusFailed ||
		rep.Operational.Configuration.State != project.StatusInSync ||
		rep.Operational.Data.State != project.OperationalDataFailing ||
		rep.Operational.Data.PipelinesWithOutput != 1 ||
		rep.Operational.Data.PipelinesFailing != 1 {
		t.Fatalf("failing operational = status %q config %+v data %+v", rep.Status, rep.Operational.Configuration, rep.Operational.Data)
	}
	if !op.WorkersKnown || op.EligibleWorkers == nil || len(op.EligibleWorkers) != 0 ||
		op.AvailableWorkers == nil || len(op.AvailableWorkers) != 0 {
		t.Fatalf("no-worker operational = %+v", op)
	}
	if !op.Inputs.Known || op.Inputs.Ready || op.Inputs.Total != 1 || op.Inputs.ReadyCount != 0 ||
		len(op.Inputs.Items) != 1 || op.Inputs.Items[0].Status != "unfinished" {
		t.Fatalf("unavailable-input operational = %+v", op.Inputs)
	}
	if !op.LastRunKnown || op.LastRun == nil || op.LastRun.JobID != "j-fail" || op.LastRun.State != "failure" {
		t.Fatalf("failing last run = %+v", op.LastRun)
	}
	if !op.Output.Known || !op.Output.Available || op.Output.Commit != "commit-1" {
		t.Fatalf("failing output = %+v", op.Output)
	}
	if op.Quality == nil || op.Quality.State != client.QualityStateQuarantined {
		t.Fatalf("failing quality = %+v", op.Quality)
	}
	if !op.Promotion.Known || !op.Promotion.Eligible || op.Promotion.Classification != "production_ready" ||
		op.Promotion.AssessmentID != "assessment-1" {
		t.Fatalf("failing promotion = %+v", op.Promotion)
	}
	out, _, err = runCLIProjectCmd(t, newProjectStatusCmd(), path)
	if err != nil {
		t.Fatalf("status failing human: %v", err)
	}
	for _, want := range []string{
		"operational: configuration=in-sync definitionSync=true data=failing outputs=1 failing=1",
		"workers: eligible=(none) available=(none)",
		"inputs: ready=false (0/1)",
		"last run: j-fail state=failure outcome=failed reason=quality gate failed finished=2026-01-01T00:00:04Z",
		"output: available commit=commit-1 lastSuccess=2026-01-01T00:00:02Z",
		"promotion: eligible=true classification=production_ready",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("failing human output missing %q:\n%s", want, out)
		}
	}
	if srv.nonGET != 0 {
		t.Fatalf("status issued %d non-GET requests", srv.nonGET)
	}
}
