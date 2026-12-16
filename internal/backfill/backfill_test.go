package backfill

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"sandman/client"
)

type fakeClient struct {
	histories    map[string]map[string][]client.Commit
	pipelines    []client.PipelineInfo
	failed       map[string]int
	queryCalls   []client.JobQuery
	historyCalls []string
}

func (f *fakeClient) CommitHistory(repo, branch string) ([]client.Commit, error) {
	f.historyCalls = append(f.historyCalls, repo+"@"+branch)
	byBranch, ok := f.histories[repo]
	if !ok {
		return nil, fmt.Errorf("repository %q not found", repo)
	}
	h, ok := byBranch[branch]
	if !ok {
		return nil, fmt.Errorf("branch %q not found", branch)
	}
	return append([]client.Commit(nil), h...), nil
}

func (f *fakeClient) ListPipelines() ([]client.PipelineInfo, error) {
	return append([]client.PipelineInfo(nil), f.pipelines...), nil
}

func (f *fakeClient) QueryJobs(q client.JobQuery) (client.JobPage, error) {
	f.queryCalls = append(f.queryCalls, q)
	total := 0
	if len(q.States) == 1 && q.States[0] == "failure" && len(q.InputCommits) == 1 {
		total = f.failed[q.InputCommits[0]]
	}
	limit := q.Limit
	if limit <= 0 {
		limit = total
	}
	page := client.JobPage{Total: total, Limit: limit}
	for i := 0; i < total && i < limit; i++ {
		page.Jobs = append(page.Jobs, client.Job{ID: fmt.Sprintf("j%d", i), State: "failure"})
	}
	page.HasMore = total > len(page.Jobs)
	return page, nil
}

func commit(id, parent string, finished bool) client.Commit {
	return client.Commit{ID: id, Repo: "src", ParentID: parent, Finished: finished, Description: "rev " + id}
}

func pipeline(name, repo, branch string) client.PipelineInfo {
	return client.PipelineInfo{
		Name:         name,
		State:        "running",
		Input:        &client.Input{Repo: repo, Branch: branch, Glob: "/*"},
		OutputBranch: "master",
	}
}

func TestPlanLinearRangeAndStableJSON(t *testing.T) {
	f := &fakeClient{
		histories: map[string]map[string][]client.Commit{
			"src": {"master": {
				commit("c1", "", true),
				commit("c2", "c1", true),
				commit("c3", "c2", true),
				commit("c4", "c3", true),
			}},
		},
		pipelines: []client.PipelineInfo{pipeline("proc", "src", "master")},
	}
	plan, err := BuildPlan(f, Request{
		Repo:           "src",
		Branches:       []string{"master"},
		From:           "c2",
		To:             "c3",
		MaxConcurrency: 2,
		Downstream:     PolicyNone,
	})
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	if !plan.DryRun || plan.SchemaVersion != SchemaVersion {
		t.Fatalf("plan header = dryRun %v schema %d", plan.DryRun, plan.SchemaVersion)
	}
	if got, want := plan.Branches, []string{"master"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("branches = %v, want %v", got, want)
	}
	if plan.From != "c2" || plan.To != "c3" {
		t.Fatalf("range = %q..%q", plan.From, plan.To)
	}
	if plan.MaxConcurrency != 2 || plan.DownstreamPolicy != "none" || plan.DestinationBranch != DefaultDestinationBranch {
		t.Fatalf("policies = %+v", plan)
	}
	var ids []string
	for _, r := range plan.Revisions {
		ids = append(ids, r.Commit)
	}
	if !reflect.DeepEqual(ids, []string{"c2", "c3"}) {
		t.Fatalf("revisions = %v, want [c2 c3]", ids)
	}
	if len(plan.PlannedJobs) != 2 || plan.EstimatedJobCount != 2 {
		t.Fatalf("jobs = %v estimated=%d, want 2", plan.PlannedJobs, plan.EstimatedJobCount)
	}
	for i, j := range plan.PlannedJobs {
		if j.Pipeline != "proc" || j.Branch != "master" || j.Revision != ids[i] {
			t.Fatalf("job[%d] = %+v", i, j)
		}
	}
	wantAffected := []PipelineImpact{{Name: "proc", Role: RoleDirect, Hop: 0, Branches: []string{"master"}, EstimatedJobs: 2}}
	if !reflect.DeepEqual(plan.AffectedPipelines, wantAffected) {
		t.Fatalf("affected = %+v, want %+v", plan.AffectedPipelines, wantAffected)
	}
	if plan.SkippedRevisions == nil || plan.Warnings == nil || len(plan.SkippedRevisions) != 0 || len(plan.Warnings) != 0 {
		t.Fatalf("empty collections must be non-nil: skipped=%v warnings=%v", plan.SkippedRevisions, plan.Warnings)
	}

	got, err := json.MarshalIndent(plan, "", "  ")
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	want := `{
  "schemaVersion": 1,
  "dryRun": true,
  "repo": "src",
  "branches": [
    "master"
  ],
  "from": "c2",
  "to": "c3",
  "failedOnly": false,
  "maxConcurrency": 2,
  "downstreamPolicy": "none",
  "destinationBranch": "backfill",
  "failurePolicy": "continue",
  "revisions": [
    {
      "commit": "c2",
      "branch": "master",
      "parent": "c1",
      "description": "rev c2",
      "createdAt": ""
    },
    {
      "commit": "c3",
      "branch": "master",
      "parent": "c2",
      "description": "rev c3",
      "createdAt": ""
    }
  ],
  "skippedRevisions": [],
  "excludedRevisionCount": 0,
  "affectedPipelines": [
    {
      "name": "proc",
      "role": "direct",
      "hop": 0,
      "branches": [
        "master"
      ],
      "estimatedJobs": 2
    }
  ],
  "plannedJobs": [
    {
      "pipeline": "proc",
      "revision": "c2",
      "branch": "master"
    },
    {
      "pipeline": "proc",
      "revision": "c3",
      "branch": "master"
    }
  ],
  "estimatedJobCount": 2,
  "warnings": []
}`
	if string(got) != want {
		t.Fatalf("stable JSON mismatch:\ngot:\n%s\nwant:\n%s", got, want)
	}
	// Determinism: a second planning pass produces identical bytes.
	again, err := BuildPlan(f, Request{Repo: "src", Branches: []string{"master"}, From: "c2", To: "c3", MaxConcurrency: 2})
	if err != nil {
		t.Fatalf("second Plan: %v", err)
	}
	got2, _ := json.MarshalIndent(again, "", "  ")
	if string(got2) != string(got) {
		t.Fatalf("plan is not deterministic:\n%s\n%s", got, got2)
	}
}

func TestPlanMultipleBranches(t *testing.T) {
	f := &fakeClient{
		histories: map[string]map[string][]client.Commit{
			"src": {
				"a": {
					commit("root", "", true),
					commit("a1", "root", true),
					commit("a2", "a1", true),
				},
				"b": {
					commit("root", "", true),
					commit("b1", "root", true),
					commit("b2", "b1", true),
				},
			},
		},
		pipelines: []client.PipelineInfo{
			pipeline("pa", "src", "a"),
			pipeline("pb", "src", "b"),
		},
	}
	plan, err := BuildPlan(f, Request{
		Repo:           "src",
		Branches:       []string{"b", "a", "a"},
		From:           "root",
		MaxConcurrency: 1,
	})
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	if !reflect.DeepEqual(plan.Branches, []string{"a", "b"}) {
		t.Fatalf("branches = %v, want [a b]", plan.Branches)
	}
	var got []string
	for _, r := range plan.Revisions {
		got = append(got, r.Branch+"@"+r.Commit)
	}
	want := []string{"a@root", "a@a1", "a@a2", "b@root", "b@b1", "b@b2"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("revisions = %v, want %v", got, want)
	}
	if len(plan.PlannedJobs) != 6 || plan.EstimatedJobCount != 6 {
		t.Fatalf("planned jobs = %d estimated=%d, want 6", len(plan.PlannedJobs), plan.EstimatedJobCount)
	}
	wantAffected := []PipelineImpact{
		{Name: "pa", Role: RoleDirect, Hop: 0, Branches: []string{"a"}, EstimatedJobs: 3},
		{Name: "pb", Role: RoleDirect, Hop: 0, Branches: []string{"b"}, EstimatedJobs: 3},
	}
	if !reflect.DeepEqual(plan.AffectedPipelines, wantAffected) {
		t.Fatalf("affected = %+v, want %+v", plan.AffectedPipelines, wantAffected)
	}
}

func TestPlanFailedOnlyBoundedSelection(t *testing.T) {
	f := &fakeClient{
		histories: map[string]map[string][]client.Commit{
			"src": {"master": {
				commit("c1", "", true),
				commit("c2", "c1", true),
				commit("c3", "c2", true),
			}},
		},
		pipelines: []client.PipelineInfo{pipeline("proc", "src", "master")},
		failed:    map[string]int{"c2": 3},
	}
	plan, err := BuildPlan(f, Request{
		Repo:           "src",
		Branches:       []string{"master"},
		FailedOnly:     true,
		MaxConcurrency: 1,
	})
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	if len(plan.Revisions) != 1 || plan.Revisions[0].Commit != "c2" || plan.Revisions[0].FailedJobCount != 3 {
		t.Fatalf("revisions = %+v, want c2 with 3 failures", plan.Revisions)
	}
	if plan.ExcludedRevisionCount != 2 || plan.EstimatedJobCount != 1 {
		t.Fatalf("excluded=%d estimated=%d, want 2 and 1", plan.ExcludedRevisionCount, plan.EstimatedJobCount)
	}
	if len(f.queryCalls) != 3 {
		t.Fatalf("query calls = %d, want 3 (one bounded lookup per revision)", len(f.queryCalls))
	}
	for _, q := range f.queryCalls {
		if q.Limit != 1 {
			t.Fatalf("query Limit = %d, want bounded 1", q.Limit)
		}
		if !reflect.DeepEqual(q.States, []string{"failure"}) {
			t.Fatalf("query states = %v, want [failure]", q.States)
		}
		if len(q.InputCommits) != 1 {
			t.Fatalf("query input commits = %v, want one", q.InputCommits)
		}
	}
}

func TestPlanSkipsUnfinishedRevisions(t *testing.T) {
	f := &fakeClient{
		histories: map[string]map[string][]client.Commit{
			"src": {"master": {
				commit("c1", "", true),
				commit("c2", "c1", false),
				commit("c3", "c2", true),
			}},
		},
		pipelines: []client.PipelineInfo{pipeline("proc", "src", "master")},
	}
	plan, err := BuildPlan(f, Request{Repo: "src", Branches: []string{"master"}, MaxConcurrency: 1})
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	if len(plan.Revisions) != 2 || len(plan.PlannedJobs) != 2 {
		t.Fatalf("revisions=%d jobs=%d, want 2/2", len(plan.Revisions), len(plan.PlannedJobs))
	}
	if len(plan.SkippedRevisions) != 1 || plan.SkippedRevisions[0].Commit != "c2" ||
		!strings.Contains(plan.SkippedRevisions[0].Reason, "not finished") {
		t.Fatalf("skipped = %+v, want c2 unfinished", plan.SkippedRevisions)
	}
}

func TestPlanDownstreamPolicies(t *testing.T) {
	f := &fakeClient{
		histories: map[string]map[string][]client.Commit{
			"src": {"master": {commit("c1", "", true)}},
		},
		pipelines: []client.PipelineInfo{
			pipeline("up", "src", "master"),
			pipeline("mid", "up", "master"),
			pipeline("tail", "mid", "master"),
			pipeline("other", "elsewhere", "master"),
		},
	}
	cases := []struct {
		policy string
		names  []string
		hops   []int
		total  int
		warn   bool
	}{
		{PolicyNone, []string{"up"}, []int{0}, 1, false},
		{PolicyDirect, []string{"up", "mid"}, []int{0, 1}, 2, true},
		{PolicyAll, []string{"up", "mid", "tail"}, []int{0, 1, 2}, 3, true},
	}
	for _, tc := range cases {
		t.Run(tc.policy, func(t *testing.T) {
			plan, err := BuildPlan(f, Request{
				Repo:           "src",
				Branches:       []string{"master"},
				MaxConcurrency: 1,
				Downstream:     tc.policy,
			})
			if err != nil {
				t.Fatalf("Plan: %v", err)
			}
			var names []string
			var hops []int
			for _, a := range plan.AffectedPipelines {
				names = append(names, a.Name)
				hops = append(hops, a.Hop)
			}
			if !reflect.DeepEqual(names, tc.names) || !reflect.DeepEqual(hops, tc.hops) {
				t.Fatalf("affected = %v hops=%v, want %v hops=%v", names, hops, tc.names, tc.hops)
			}
			if plan.EstimatedJobCount != tc.total {
				t.Fatalf("estimated = %d, want %d", plan.EstimatedJobCount, tc.total)
			}
			if (len(plan.Warnings) > 0) != tc.warn {
				t.Fatalf("warnings = %v, want warning=%v", plan.Warnings, tc.warn)
			}
		})
	}
}

func TestPlanErrors(t *testing.T) {
	base := func() *fakeClient {
		return &fakeClient{
			histories: map[string]map[string][]client.Commit{
				"src": {
					"a":     {commit("c1", "", true), commit("c2", "c1", true), commit("c3", "c2", true)},
					"b":     {commit("d1", "", true), commit("d2", "d1", true)},
					"empty": {},
				},
			},
			pipelines: []client.PipelineInfo{pipeline("proc", "src", "a")},
		}
	}
	cases := []struct {
		name string
		req  Request
		want []string
	}{
		{"empty repo", Request{MaxConcurrency: 1}, []string{"repository is required"}},
		{"bad policy", Request{Repo: "src", Branches: []string{"a"}, MaxConcurrency: 1, Downstream: "sometimes"}, []string{"invalid downstream policy", "none, direct, or all"}},
		{"zero concurrency", Request{Repo: "src", Branches: []string{"a"}, MaxConcurrency: 0}, []string{"max concurrency must be >= 1"}},
		{"bad branch", Request{Repo: "src", Branches: []string{"a/b"}, MaxConcurrency: 1}, []string{"invalid branch name", "a/b"}},
		{"bad destination", Request{Repo: "src", Branches: []string{"a"}, MaxConcurrency: 1, DestinationBranch: "x/y"}, []string{"invalid destination branch"}},
		{"bad failure policy", Request{Repo: "src", Branches: []string{"a"}, MaxConcurrency: 1, FailurePolicy: "retry"}, []string{"invalid failure policy", "continue or stop"}},
		{"destination conflicts with normal output", Request{Repo: "src", Branches: []string{"a"}, MaxConcurrency: 1, DestinationBranch: "master"}, []string{"conflicts with pipeline", "normal output branch"}},
		{"missing branch", Request{Repo: "src", Branches: []string{"nope"}, MaxConcurrency: 1}, []string{"history of src@nope", "not found"}},
		{"empty branch", Request{Repo: "src", Branches: []string{"empty"}, MaxConcurrency: 1}, []string{"has no revisions"}},
		{"missing from", Request{Repo: "src", Branches: []string{"a"}, From: "ffffffffffffffff", MaxConcurrency: 1}, []string{"from revision", "not found", "src@a", "commit ids"}},
		{"missing to", Request{Repo: "src", Branches: []string{"a"}, To: "eeeeeeeeeeeeeeee", MaxConcurrency: 1}, []string{"to revision", "not found", "src@a"}},
		{"branch name as revision", Request{Repo: "src", Branches: []string{"a"}, From: "a", MaxConcurrency: 1}, []string{"from revision", "not found", "commit ids"}},
		{"endpoint missing on selected branch", Request{Repo: "src", Branches: []string{"a", "b"}, From: "c1", MaxConcurrency: 1}, []string{"from revision", "src@b"}},
		{"reversed range", Request{Repo: "src", Branches: []string{"a"}, From: "c3", To: "c1", MaxConcurrency: 1}, []string{"invalid range", "not an ancestor"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := BuildPlan(base(), tc.req)
			if err == nil {
				t.Fatalf("expected error containing %v", tc.want)
			}
			for _, w := range tc.want {
				if !strings.Contains(err.Error(), w) {
					t.Fatalf("error = %q, want substring %q", err, w)
				}
			}
		})
	}
	if _, err := BuildPlan(nil, Request{Repo: "src", MaxConcurrency: 1}); err == nil || !strings.Contains(err.Error(), "nil client") {
		t.Fatalf("nil client error = %v", err)
	}
}

func TestPlanFailurePolicyDefaultAndStop(t *testing.T) {
	f := &fakeClient{
		histories: map[string]map[string][]client.Commit{
			"src": {"master": {commit("c1", "", true)}},
		},
		pipelines: []client.PipelineInfo{pipeline("proc", "src", "master")},
	}
	plan, err := BuildPlan(f, Request{Repo: "src", Branches: []string{"master"}, MaxConcurrency: 1})
	if err != nil {
		t.Fatalf("Plan default failure policy: %v", err)
	}
	if plan.FailurePolicy != FailureContinue {
		t.Fatalf("default failure policy = %q, want %q", plan.FailurePolicy, FailureContinue)
	}
	plan, err = BuildPlan(f, Request{Repo: "src", Branches: []string{"master"}, MaxConcurrency: 1, FailurePolicy: "STOP"})
	if err != nil {
		t.Fatalf("Plan stop failure policy: %v", err)
	}
	if plan.FailurePolicy != FailureStop {
		t.Fatalf("stop failure policy = %q, want %q", plan.FailurePolicy, FailureStop)
	}
}

func TestPlanEmptyFailedOnlyAndBranchOutputRepos(t *testing.T) {
	f := &fakeClient{
		histories: map[string]map[string][]client.Commit{
			"src": {"master": {commit("c1", "", true)}},
		},
		pipelines: []client.PipelineInfo{
			{
				Name: "unionproc",
				Input: &client.Input{
					Repo:   "src",
					Branch: "master",
					Union: []client.Input{
						{Repo: "src", Branch: "other"},
					},
				},
			},
		},
	}
	// The union member on master makes unionproc a direct watcher; with
	// failed-only and no failed jobs, nothing is planned and no pipeline is
	// reported affected.
	plan, err := BuildPlan(f, Request{
		Repo:           "src",
		Branches:       []string{"master"},
		FailedOnly:     true,
		MaxConcurrency: 1,
	})
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	if len(plan.Revisions) != 0 || len(plan.PlannedJobs) != 0 || len(plan.AffectedPipelines) != 0 || plan.EstimatedJobCount != 0 {
		t.Fatalf("expected empty plan, got %+v", plan)
	}
	if plan.ExcludedRevisionCount != 1 {
		t.Fatalf("excluded = %d, want 1", plan.ExcludedRevisionCount)
	}
}
