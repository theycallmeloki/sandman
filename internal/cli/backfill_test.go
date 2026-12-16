package cli

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"

	"sandman/client"
	"sandman/internal/backfill"
)

type backfillTestServer struct {
	mu        sync.Mutex
	commits   map[string]client.Commit
	heads     map[string]string // branch -> commit id
	pipelines []client.PipelineInfo
	failed    map[string]int
	mutations int
	queries   []url.Values
}

func newBackfillTestServer(t *testing.T) (*backfillTestServer, *httptest.Server) {
	t.Helper()
	commits := map[string]client.Commit{
		"c1": {ID: "c1", Repo: "src", Branch: "master", Finished: true, Description: "one"},
		"c2": {ID: "c2", Repo: "src", Branch: "master", Finished: true, ParentID: "c1", Description: "two"},
		"c3": {ID: "c3", Repo: "src", Branch: "master", Finished: true, ParentID: "c2", Description: "three"},
		"c4": {ID: "c4", Repo: "src", Branch: "master", Finished: true, ParentID: "c3", Description: "four"},
	}
	st := &backfillTestServer{
		commits: commits,
		heads:   map[string]string{"master": "c4"},
		pipelines: []client.PipelineInfo{
			{Name: "proc", State: "running", OutputBranch: "master", Input: &client.Input{Repo: "src", Branch: "master", Glob: "/*"}},
			{Name: "consumer", State: "running", OutputBranch: "master", Input: &client.Input{Repo: "proc", Branch: "master", Glob: "/*"}},
		},
		failed: map[string]int{"c2": 2},
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		st.mu.Lock()
		defer st.mu.Unlock()
		if r.Method != http.MethodGet {
			st.mutations++
			http.Error(w, "mutation attempted", http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/api/v1/pipelines":
			_ = json.NewEncoder(w).Encode(st.pipelines)
		case r.URL.Path == "/api/v1/jobs/query":
			q := r.URL.Query()
			st.queries = append(st.queries, q)
			total := 0
			states := q["state"]
			inputs := q["inputCommit"]
			if len(states) == 1 && states[0] == "failure" && len(inputs) == 1 {
				total = st.failed[inputs[0]]
			}
			limit := total
			if l, err := strconv.Atoi(q.Get("limit")); err == nil && l > 0 {
				limit = l
			}
			page := client.JobPage{Total: total, Limit: limit}
			for i := 0; i < total && i < limit; i++ {
				page.Jobs = append(page.Jobs, client.Job{ID: "j" + strconv.Itoa(i), State: "failure"})
			}
			page.HasMore = total > len(page.Jobs)
			_ = json.NewEncoder(w).Encode(page)
		case strings.HasPrefix(r.URL.Path, "/api/v1/repos/") && strings.HasSuffix(r.URL.Path, "/head"):
			parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/api/v1/repos/"), "/")
			if len(parts) != 4 || parts[1] != "branches" || parts[0] != "src" {
				http.NotFound(w, r)
				return
			}
			id, ok := st.heads[parts[2]]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				_ = json.NewEncoder(w).Encode(map[string]string{"error": "branch not found"})
				return
			}
			_ = json.NewEncoder(w).Encode(st.commits[id])
		case strings.HasPrefix(r.URL.Path, "/api/v1/commits/"):
			id := strings.TrimPrefix(r.URL.Path, "/api/v1/commits/")
			cm, ok := st.commits[id]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				_ = json.NewEncoder(w).Encode(map[string]string{"error": "commit not found"})
				return
			}
			_ = json.NewEncoder(w).Encode(cm)
		default:
			http.NotFound(w, r)
		}
	}))
	return st, srv
}

func runBackfillCommand(t *testing.T, args ...string) (string, error) {
	t.Helper()
	var out, errBuf bytes.Buffer
	cmd := newBackfillCmd()
	cmd.SetOut(&out)
	cmd.SetErr(&errBuf)
	cmd.SetArgs(args)
	err := cmd.Execute()
	if errBuf.Len() > 0 {
		out.WriteString(errBuf.String())
	}
	return out.String(), err
}

func withBackfillServer(t *testing.T, st *backfillTestServer, srv *httptest.Server) {
	t.Helper()
	oldAddr, oldUser, oldPass := addr, authUser, authPass
	SetAddr(strings.TrimPrefix(srv.URL, "http://"))
	SetAuth("", "")
	t.Cleanup(func() {
		srv.Close()
		SetAddr(oldAddr)
		SetAuth(oldUser, oldPass)
	})
	_ = st
}

func TestBackfillPlanCLIDryRunJSONAndHuman(t *testing.T) {
	st, srv := newBackfillTestServer(t)
	withBackfillServer(t, st, srv)

	args := []string{
		"plan", "src",
		"--branch", "master",
		"--from", "c2",
		"--to", "c3",
		"--max-concurrency", "2",
		"--downstream", "all",
		"--destination-branch", "backfill",
		"--json",
	}
	out, err := runBackfillCommand(t, args...)
	if err != nil {
		t.Fatalf("backfill plan --json: %v\n%s", err, out)
	}
	var plan backfill.Plan
	if err := json.Unmarshal([]byte(out), &plan); err != nil {
		t.Fatalf("output is not JSON: %v\n%s", err, out)
	}
	if !plan.DryRun || plan.SchemaVersion != backfill.SchemaVersion {
		t.Fatalf("header = dryRun=%v schema=%d", plan.DryRun, plan.SchemaVersion)
	}
	if plan.Repo != "src" || plan.DestinationBranch != "backfill" || plan.MaxConcurrency != 2 || plan.DownstreamPolicy != "all" {
		t.Fatalf("plan request fields = %+v", plan)
	}
	if len(plan.Revisions) != 2 || len(plan.PlannedJobs) != 2 {
		t.Fatalf("revisions=%d plannedJobs=%d, want 2/2", len(plan.Revisions), len(plan.PlannedJobs))
	}
	if len(plan.AffectedPipelines) != 2 || plan.EstimatedJobCount != 4 {
		t.Fatalf("affected=%+v estimated=%d, want 2 pipelines / 4 jobs", plan.AffectedPipelines, plan.EstimatedJobCount)
	}
	if plan.AffectedPipelines[1].Name != "consumer" || plan.AffectedPipelines[1].Role != backfill.RoleDownstream || plan.AffectedPipelines[1].Hop != 1 {
		t.Fatalf("downstream impact = %+v", plan.AffectedPipelines[1])
	}

	// Stable JSON: repeated runs produce byte-identical output.
	again, err := runBackfillCommand(t, args...)
	if err != nil {
		t.Fatalf("second backfill plan --json: %v", err)
	}
	if again != out {
		t.Fatalf("JSON output is not stable:\n%s\n---\n%s", out, again)
	}

	human, err := runBackfillCommand(t, "plan", "src", "--from", "c2", "--to", "c3", "--downstream", "all")
	if err != nil {
		t.Fatalf("backfill plan human: %v", err)
	}
	for _, want := range []string{
		"backfill plan: src (dry-run)",
		"proc (direct, hop=0, estimated jobs=2, branches=master)",
		"consumer (downstream, hop=1, estimated jobs=2)",
		"estimated job count: 4",
		"dry-run: no jobs created and no branches changed",
	} {
		if !strings.Contains(human, want) {
			t.Fatalf("human output missing %q:\n%s", want, human)
		}
	}

	if st.mutations != 0 {
		t.Fatalf("dry-run attempted %d mutation request(s)", st.mutations)
	}
}

func TestBackfillPlanCLIFailedOnlyBoundedQueries(t *testing.T) {
	st, srv := newBackfillTestServer(t)
	withBackfillServer(t, st, srv)

	out, err := runBackfillCommand(t, "plan", "src", "--failed-only", "--json")
	if err != nil {
		t.Fatalf("backfill plan --failed-only: %v\n%s", err, out)
	}
	var plan backfill.Plan
	if err := json.Unmarshal([]byte(out), &plan); err != nil {
		t.Fatalf("output is not JSON: %v\n%s", err, out)
	}
	if !plan.FailedOnly || len(plan.Revisions) != 1 || plan.Revisions[0].Commit != "c2" || plan.Revisions[0].FailedJobCount != 2 {
		t.Fatalf("revisions = %+v, want only c2 with 2 failed jobs", plan.Revisions)
	}
	if plan.ExcludedRevisionCount != 3 || plan.EstimatedJobCount != 1 {
		t.Fatalf("excluded=%d estimated=%d, want 3/1", plan.ExcludedRevisionCount, plan.EstimatedJobCount)
	}
	if len(st.queries) != 4 {
		t.Fatalf("job queries = %d, want 4 (one per revision)", len(st.queries))
	}
	for _, q := range st.queries {
		if q.Get("limit") != "1" || q.Get("format") != "page" {
			t.Fatalf("unbounded query: %v", q)
		}
		if len(q["state"]) != 1 || q["state"][0] != "failure" {
			t.Fatalf("query states = %v, want failure", q["state"])
		}
		if len(q["inputCommit"]) != 1 {
			t.Fatalf("query input commits = %v, want one revision", q["inputCommit"])
		}
	}
	if st.mutations != 0 {
		t.Fatalf("dry-run attempted %d mutation request(s)", st.mutations)
	}
}

func TestBackfillPlanCLIErrors(t *testing.T) {
	st, srv := newBackfillTestServer(t)
	withBackfillServer(t, st, srv)

	cases := []struct {
		name string
		args []string
		want []string
	}{
		{"missing repo", []string{"plan"}, []string{"repository is required"}},
		{"conflicting repo", []string{"plan", "src", "--repo", "other"}, []string{"conflicts with positional repository"}},
		{"reversed range", []string{"plan", "src", "--from", "c3", "--to", "c1"}, []string{"invalid range", "not an ancestor"}},
		{"missing revision", []string{"plan", "src", "--from", "ffffffffffffffff"}, []string{"from revision", "not found"}},
		{"invalid policy", []string{"plan", "src", "--downstream", "sideways"}, []string{"invalid downstream policy"}},
		{"non-positive concurrency", []string{"plan", "src", "--max-concurrency", "0"}, []string{"max concurrency must be >= 1"}},
		{"missing branch", []string{"plan", "src", "--branch", "nope"}, []string{"history of src@nope", "branch not found"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out, err := runBackfillCommand(t, tc.args...)
			if err == nil {
				t.Fatalf("expected error, got output:\n%s", out)
			}
			msg := strings.ToLower(err.Error() + "\n" + out)
			for _, w := range tc.want {
				if !strings.Contains(msg, strings.ToLower(w)) {
					t.Fatalf("error = %q, want substring %q", msg, w)
				}
			}
		})
	}
	if st.mutations != 0 {
		t.Fatalf("failed dry-runs attempted %d mutation request(s)", st.mutations)
	}
}

func TestBackfillCommandRegistersPlan(t *testing.T) {
	cmd := newBackfillCmd()
	for _, name := range []string{"plan", "execute", "status", "cancel"} {
		found, _, err := cmd.Find([]string{name})
		if err != nil || found == nil || found.Name() != name {
			t.Fatalf("backfill %s subcommand not registered: cmd=%v err=%v", name, found, err)
		}
	}
}

func TestBackfillCLIExecuteStatusCancel(t *testing.T) {
	var mu sync.Mutex
	var gotReq client.BackfillRequest
	statusCalls := 0
	record := client.BackfillRecord{
		SchemaVersion:  client.BackfillSchemaVersion,
		ID:             "bf-cli-1",
		State:          client.BackfillStateRunning,
		Repo:           "src",
		Branches:       []string{"master"},
		MaxConcurrency: 2, DownstreamPolicy: "none", DestinationBranch: "backfill", FailurePolicy: "stop",
		CreatedAt: "2026-01-01T00:00:00Z", StartedAt: "2026-01-01T00:00:00Z",
		Items: []client.BackfillItem{{
			Pipeline: "proc", Revision: "c2", Branch: "master", DestinationBranch: "backfill",
			State: client.BackfillItemPending, Provenance: []string{"c2"},
		}},
		Progress: client.BackfillProgress{Total: 1, Pending: 1, RunningJobs: []string{}},
		Warnings: []string{},
	}
	success := func() client.BackfillRecord {
		r := record
		r.State = client.BackfillStateSucceeded
		r.Items = []client.BackfillItem{{
			Pipeline: "proc", Revision: "c2", Branch: "master", DestinationBranch: "backfill",
			State: client.BackfillItemSuccess, JobID: "job-1", OutputCommit: "out-1",
			Provenance: []string{"c2", "out-1"},
		}}
		r.Progress = client.BackfillProgress{Total: 1, Success: 1, RunningJobs: []string{}}
		return r
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/backfills":
			if err := json.NewDecoder(r.Body).Decode(&gotReq); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			_ = json.NewEncoder(w).Encode(record)
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/backfills/bf-cli-1":
			statusCalls++
			_ = json.NewEncoder(w).Encode(success())
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/backfills/bf-cli-1/cancel":
			cancelled := record
			cancelled.CancelRequested = true
			cancelled.State = client.BackfillStateCancelling
			_ = json.NewEncoder(w).Encode(cancelled)
		default:
			http.NotFound(w, r)
		}
	}))
	oldAddr, oldUser, oldPass := addr, authUser, authPass
	SetAddr(strings.TrimPrefix(srv.URL, "http://"))
	SetAuth("", "")
	t.Cleanup(func() {
		srv.Close()
		SetAddr(oldAddr)
		SetAuth(oldUser, oldPass)
	})

	out, err := runBackfillCommand(t, "execute", "src", "--from", "c2", "--to", "c2",
		"--max-concurrency", "2", "--downstream", "none", "--destination-branch", "backfill",
		"--failure-policy", "stop", "--json")
	if err != nil {
		t.Fatalf("backfill execute --json: %v\n%s", err, out)
	}
	var final client.BackfillRecord
	if err := json.Unmarshal([]byte(out), &final); err != nil {
		t.Fatalf("execute --json output is not JSON: %v\n%s", err, out)
	}
	if final.ID != "bf-cli-1" || final.State != client.BackfillStateSucceeded || final.Progress.Success != 1 {
		t.Fatalf("final record = %+v", final)
	}
	if gotReq.Repo != "src" || gotReq.From != "c2" || gotReq.To != "c2" || gotReq.MaxConcurrency != 2 || gotReq.FailurePolicy != "stop" || gotReq.DestinationBranch != "backfill" {
		t.Fatalf("execute request = %+v", gotReq)
	}
	if statusCalls == 0 {
		t.Fatal("execute did not poll progress/status")
	}

	out, err = runBackfillCommand(t, "status", "bf-cli-1", "--json")
	if err != nil {
		t.Fatalf("backfill status --json: %v\n%s", err, out)
	}
	if err := json.Unmarshal([]byte(out), &final); err != nil || final.ID != "bf-cli-1" {
		t.Fatalf("status output = %q, %v", out, err)
	}

	out, err = runBackfillCommand(t, "cancel", "bf-cli-1", "--json")
	if err != nil {
		t.Fatalf("backfill cancel --json: %v\n%s", err, out)
	}
	var cancelled client.BackfillRecord
	if err := json.Unmarshal([]byte(out), &cancelled); err != nil {
		t.Fatalf("cancel output not JSON: %v\n%s", err, out)
	}
	if !cancelled.CancelRequested || cancelled.State != client.BackfillStateCancelling {
		t.Fatalf("cancel record = %+v", cancelled)
	}
}
