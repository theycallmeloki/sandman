package backfill

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"sandman/client"
	"sandman/internal/execution"
)

type planFake struct {
	*fakeClient
	commits   map[string]client.Commit
	jobs      map[string][]client.BackfillHistoricalJob // pipeline+"\x00"+commit
	snapshots map[string]client.BackfillPipelineSnapshot
}

func newPlanFake() *planFake {
	return &planFake{
		fakeClient: &fakeClient{
			histories: map[string]map[string][]client.Commit{},
			failed:    map[string]int{},
		},
		commits:   map[string]client.Commit{},
		jobs:      map[string][]client.BackfillHistoricalJob{},
		snapshots: map[string]client.BackfillPipelineSnapshot{},
	}
}

func (f *planFake) setHistory(repo, branch string, commits ...client.Commit) {
	if f.histories[repo] == nil {
		f.histories[repo] = map[string][]client.Commit{}
	}
	f.histories[repo][branch] = commits
	for _, cm := range commits {
		f.commits[cm.ID] = cm
	}
}

func (f *planFake) InspectCommit(id string) (client.Commit, error) {
	cm, ok := f.commits[id]
	if !ok {
		return client.Commit{}, fmt.Errorf("commit %q not found", id)
	}
	return cm, nil
}

func (f *planFake) BackfillJobBindings(pipeline, commit string) ([]client.BackfillHistoricalJob, error) {
	return append([]client.BackfillHistoricalJob(nil), f.jobs[pipeline+"\x00"+commit]...), nil
}

func (f *planFake) BackfillPipelineSnapshot(name, destination string) (client.BackfillPipelineSnapshot, error) {
	s, ok := f.snapshots[name]
	if !ok {
		return client.BackfillPipelineSnapshot{}, fmt.Errorf("snapshot %q not found", name)
	}
	if s.SideEffects.Version == 0 {
		s.SideEffects = client.HistoricalSideEffectPolicy(destination)
	}
	return s, nil
}

func snapForPipeline(name string, input *client.Input, outputBranch string) client.BackfillPipelineSnapshot {
	if outputBranch == "" {
		outputBranch = "master"
	}
	return client.BackfillPipelineSnapshot{
		Name:             name,
		Version:          3,
		SpecCommit:       "spec-" + name + "-v3",
		ImageDigest:      new("sha256:" + strings.Repeat("a", 64)),
		Pipeline:         client.Pipeline{Name: name, Transform: &client.Transform{Image: "alpine:3.21", ResourceRequests: &client.ResourceRequests{CPU: 1}}, Input: input, OutputBranch: outputBranch},
		OutputBranch:     outputBranch,
		ResourceRequests: &client.ResourceRequests{CPU: 1},
	}
}

func bindingsByKey(bs []client.BackfillInputBinding) map[string]client.BackfillInputBinding {
	out := map[string]client.BackfillInputBinding{}
	for _, b := range bs {
		out[b.Key] = b
	}
	return out
}

func TestPlanOriginalMultiInputReconstructsCompleteBindingsAndFrozenPlan(t *testing.T) {
	f := newPlanFake()
	c1 := commit("c1", "", true)
	c2 := commit("c2", "c1", true)
	s1 := client.Commit{ID: "s1", Repo: "side", Branch: "master", Finished: true}
	s2 := client.Commit{ID: "s2", Repo: "side", Branch: "master", Finished: true}
	f.setHistory("src", "master", c1, c2)
	f.setHistory("side", "master", s1, s2)
	input := &client.Input{Cross: []client.Input{
		{Name: "src", Repo: "src", Branch: "master", Glob: "/*"},
		{Name: "side", Repo: "side", Branch: "master", Glob: "/*"},
	}}
	f.pipelines = []client.PipelineInfo{{Name: "cross", State: "running", Version: 3, Transform: &client.Transform{Image: "alpine:3.21"}, Input: input, OutputBranch: "master"}}
	snap := snapForPipeline("cross", input, "master")
	f.snapshots["cross"] = snap
	f.jobs["cross\x00c2"] = []client.BackfillHistoricalJob{{
		ID: "hist-job-c2", Pipeline: "cross", State: "success",
		InputBindings: []client.BackfillInputBinding{
			{Path: []int{0}, Key: "src", Repo: "src", Branch: "master", Commit: "c2"},
			{Path: []int{1}, Key: "side", Repo: "side", Branch: "master", Commit: "s2"},
		},
	}}

	plan, err := BuildPlan(f, Request{Repo: "src", Branches: []string{"master"}, From: "c2", To: "c2", MaxConcurrency: 1})
	if err != nil {
		t.Fatalf("BuildPlan: %v", err)
	}
	if len(plan.PlannedJobs) != 1 {
		t.Fatalf("planned jobs = %+v", plan.PlannedJobs)
	}
	pj := plan.PlannedJobs[0]
	if pj.InputPolicy != InputPolicyOriginal || pj.PipelineVersion != 3 || pj.SpecCommit != "spec-cross-v3" {
		t.Fatalf("frozen plan fields = %+v", pj)
	}
	if pj.ImageDigest == nil || *pj.ImageDigest != *snap.ImageDigest {
		t.Fatalf("frozen image digest = %v, want %v", pj.ImageDigest, snap.ImageDigest)
	}
	if pj.FrozenPipeline == nil || pj.FrozenPipeline.Pipeline.Input == nil || pj.FrozenPipeline.SideEffects.Version == 0 {
		t.Fatalf("frozen pipeline missing: %+v", pj.FrozenPipeline)
	}
	if pj.FrozenPipeline.ResourceRequests == nil || pj.FrozenPipeline.ResourceRequests.CPU != 1 {
		t.Fatalf("frozen resources = %+v", pj.FrozenPipeline.ResourceRequests)
	}
	byKey := bindingsByKey(pj.InputBindings)
	if len(byKey) != 2 {
		t.Fatalf("bindings = %+v, want 2", pj.InputBindings)
	}
	if b := byKey["src"]; b.Commit != "c2" || b.Source != "selected" || b.Repo != "src" || b.Branch != "master" {
		t.Fatalf("selected binding = %+v", b)
	}
	if b := byKey["side"]; b.Commit != "s2" || b.Source != "historical" || b.Repo != "side" {
		t.Fatalf("historical binding = %+v", b)
	}
	if !plan.showInputPolicy {
		t.Fatal("multi-input plan must surface top-level inputPolicy")
	}
	raw, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"inputPolicy":"original"`) {
		t.Fatalf("plan JSON missing inputPolicy: %s", raw)
	}
}

func TestPlanOriginalRejectsUnresolvedPairsExplainingWhy(t *testing.T) {
	makeFake := func(history []client.BackfillHistoricalJob) *planFake {
		f := newPlanFake()
		f.setHistory("src", "master", commit("c1", "", true))
		s1 := client.Commit{ID: "s1", Repo: "side", Branch: "master", Finished: true}
		f.setHistory("side", "master", s1)
		input := &client.Input{Cross: []client.Input{
			{Name: "src", Repo: "src", Branch: "master", Glob: "/*"},
			{Name: "side", Repo: "side", Branch: "master", Glob: "/*"},
		}}
		f.pipelines = []client.PipelineInfo{{Name: "cross", Version: 1, Transform: &client.Transform{Image: "alpine"}, Input: input, OutputBranch: "master"}}
		f.snapshots["cross"] = snapForPipeline("cross", input, "master")
		f.jobs["cross\x00c1"] = history
		return f
	}

	t.Run("no historical job", func(t *testing.T) {
		_, err := BuildPlan(makeFake(nil), Request{Repo: "src", Branches: []string{"master"}, MaxConcurrency: 1})
		var pe *InputPairingError
		if !errors.As(err, &pe) {
			t.Fatalf("error = %v, want InputPairingError", err)
		}
		if pe.Policy != InputPolicyOriginal || !strings.Contains(err.Error(), "no historical job") || !strings.Contains(err.Error(), "side") {
			t.Fatalf("pairing error = %+v / %v", pe, err)
		}
	})
	t.Run("historical job left side empty", func(t *testing.T) {
		f := makeFake([]client.BackfillHistoricalJob{{
			ID: "hist-empty", Pipeline: "cross",
			InputBindings: []client.BackfillInputBinding{
				{Path: []int{0}, Key: "src", Repo: "src", Branch: "master", Commit: "c1"},
				{Path: []int{1}, Key: "side", Repo: "side", Branch: "master", Commit: ""},
			},
		}})
		_, err := BuildPlan(f, Request{Repo: "src", Branches: []string{"master"}, MaxConcurrency: 1})
		var pe *InputPairingError
		if !errors.As(err, &pe) {
			t.Fatalf("error = %v, want InputPairingError", err)
		}
		if !strings.Contains(err.Error(), "hist-empty") || !strings.Contains(err.Error(), "cannot be established") {
			t.Fatalf("error = %v", err)
		}
	})
	t.Run("historical job consumed different side revision", func(t *testing.T) {
		f := makeFake([]client.BackfillHistoricalJob{{
			ID: "hist-good", Pipeline: "cross",
			InputBindings: []client.BackfillInputBinding{
				{Path: []int{0}, Key: "src", Repo: "src", Branch: "master", Commit: "c1"},
				{Path: []int{1}, Key: "side", Repo: "side", Branch: "master", Commit: "s1"},
			},
		}})
		plan, err := BuildPlan(f, Request{Repo: "src", Branches: []string{"master"}, MaxConcurrency: 1})
		if err != nil {
			t.Fatal(err)
		}
		if plan.PlannedJobs[0].InputBindings[1].Commit != "s1" {
			t.Fatalf("bindings = %+v", plan.PlannedJobs[0].InputBindings)
		}
	})
}

func TestPlanExplicitInputBindingsValidation(t *testing.T) {
	f := newPlanFake()
	c1 := client.Commit{ID: "c1", Repo: "src", Branch: "master", Finished: true}
	c2 := client.Commit{ID: "c2", Repo: "src", Branch: "master", Finished: true}
	s1 := client.Commit{ID: "s1", Repo: "side", Branch: "master", Finished: true}
	sUnfinished := client.Commit{ID: "su", Repo: "side", Branch: "master", Finished: false}
	sWrongRepo := client.Commit{ID: "sw", Repo: "other", Branch: "master", Finished: true}
	f.setHistory("src", "master", c1)
	f.setHistory("side", "master", s1)
	f.commits[c2.ID] = c2
	f.commits["su"] = sUnfinished
	f.commits["sw"] = sWrongRepo
	input := &client.Input{Cross: []client.Input{
		{Name: "src", Repo: "src", Branch: "master", Glob: "/*"},
		{Name: "side", Repo: "side", Branch: "master", Glob: "/*"},
	}}
	f.pipelines = []client.PipelineInfo{{Name: "cross", Version: 2, Transform: &client.Transform{Image: "alpine"}, Input: input, OutputBranch: "master"}}
	f.snapshots["cross"] = snapForPipeline("cross", input, "master")

	plan, err := BuildPlan(f, Request{
		Repo: "src", Branches: []string{"master"}, MaxConcurrency: 1,
		InputPolicy:   InputPolicyExplicit,
		InputBindings: []client.BackfillInputBinding{{Repo: "side", Branch: "master", Commit: "s1"}},
	})
	if err != nil {
		t.Fatalf("explicit plan: %v", err)
	}
	pj := plan.PlannedJobs[0]
	if pj.InputPolicy != InputPolicyExplicit || len(pj.InputBindings) != 2 {
		t.Fatalf("planned job = %+v", pj)
	}
	byKey := bindingsByKey(pj.InputBindings)
	if byKey["src"].Commit != "c1" || byKey["src"].Source != "selected" {
		t.Fatalf("selected binding = %+v", byKey["src"])
	}
	if byKey["side"].Commit != "s1" || byKey["side"].Source != "explicit" {
		t.Fatalf("explicit binding = %+v", byKey["side"])
	}

	cases := []struct {
		name string
		req  Request
		want []string
	}{
		{"missing side", Request{Repo: "src", Branches: []string{"master"}, MaxConcurrency: 1, InputPolicy: InputPolicyExplicit}, []string{"explicit input policy", "side"}},
		{"missing commit", Request{Repo: "src", Branches: []string{"master"}, MaxConcurrency: 1, InputPolicy: InputPolicyExplicit, InputBindings: []client.BackfillInputBinding{{Repo: "side", Branch: "master"}}}, []string{"requires commit"}},
		{"unknown commit", Request{Repo: "src", Branches: []string{"master"}, MaxConcurrency: 1, InputPolicy: InputPolicyExplicit, InputBindings: []client.BackfillInputBinding{{Repo: "side", Branch: "master", Commit: "nope"}}}, []string{"nope", "not found"}},
		{"unfinished commit", Request{Repo: "src", Branches: []string{"master"}, MaxConcurrency: 1, InputPolicy: InputPolicyExplicit, InputBindings: []client.BackfillInputBinding{{Repo: "side", Branch: "master", Commit: "su"}}}, []string{"not finished"}},
		{"wrong repository", Request{Repo: "src", Branches: []string{"master"}, MaxConcurrency: 1, InputPolicy: InputPolicyExplicit, InputBindings: []client.BackfillInputBinding{{Repo: "side", Branch: "master", Commit: "sw"}}}, []string{"belongs to repository"}},
		{"conflicting duplicate", Request{Repo: "src", Branches: []string{"master"}, MaxConcurrency: 1, InputPolicy: InputPolicyExplicit, InputBindings: []client.BackfillInputBinding{{Repo: "side", Branch: "master", Commit: "s1"}, {Repo: "side", Branch: "master", Commit: "s2"}}}, []string{"conflicting explicit"}},
		{"conflicts with selected", Request{Repo: "src", Branches: []string{"master"}, MaxConcurrency: 1, InputPolicy: InputPolicyExplicit, InputBindings: []client.BackfillInputBinding{{Repo: "src", Branch: "master", Commit: "c2"}, {Repo: "side", Branch: "master", Commit: "s1"}}}, []string{"conflicts with selected revision"}},
		{"unsupported current", Request{Repo: "src", Branches: []string{"master"}, MaxConcurrency: 1, InputPolicy: InputPolicyCurrent}, []string{"reserved but not implemented", "current"}},
		{"unsupported as-of", Request{Repo: "src", Branches: []string{"master"}, MaxConcurrency: 1, InputPolicy: InputPolicyAsOf}, []string{"reserved but not implemented", "as-of"}},
		{"unknown policy", Request{Repo: "src", Branches: []string{"master"}, MaxConcurrency: 1, InputPolicy: "newest"}, []string{"invalid input policy"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := BuildPlan(f, tc.req)
			if err == nil {
				t.Fatalf("expected error containing %v", tc.want)
			}
			for _, w := range tc.want {
				if !strings.Contains(strings.ToLower(err.Error()), strings.ToLower(w)) {
					t.Fatalf("error = %q, want %q", err, w)
				}
			}
		})
	}
}

func TestPlanNestedInputBindingsMatchExecutionLeaves(t *testing.T) {
	cases := []struct {
		name     string
		input    *client.Input
		selected string
		explicit []client.BackfillInputBinding
		wantKeys []string
	}{
		{
			name: "cross",
			input: &client.Input{Cross: []client.Input{
				{Name: "a", Repo: "src", Branch: "master", Glob: "/*"},
				{Name: "b", Repo: "side", Branch: "master", Glob: "/*"},
			}},
			explicit: []client.BackfillInputBinding{{Repo: "side", Branch: "master", Commit: "s1"}},
			wantKeys: []string{"a", "b"},
		},
		{
			name: "join",
			input: &client.Input{Join: []client.Input{
				{Name: "a", Repo: "src", Branch: "master", Glob: "/*", JoinOn: "$1"},
				{Name: "b", Repo: "side", Branch: "master", Glob: "/*", JoinOn: "$1"},
			}},
			explicit: []client.BackfillInputBinding{{Repo: "side", Branch: "master", Commit: "s1"}},
			wantKeys: []string{"a", "b"},
		},
		{
			name: "union",
			input: &client.Input{Name: "u", Union: []client.Input{
				{Name: "m", Repo: "src", Branch: "master", Glob: "/*"},
				{Name: "o", Repo: "src", Branch: "other", Glob: "/*"},
			}},
			selected: "master",
			explicit: []client.BackfillInputBinding{{Repo: "src", Branch: "other", Commit: "o1"}},
			wantKeys: []string{"m@master", "o@other"},
		},
		{
			name: "nested cross union join",
			input: &client.Input{Cross: []client.Input{
				{Name: "u", Union: []client.Input{
					{Name: "m", Repo: "src", Branch: "master", Glob: "/*"},
					{Name: "o", Repo: "src", Branch: "other", Glob: "/*"},
				}},
				{Name: "side", Repo: "side", Branch: "master", Glob: "/*"},
			}},
			selected: "master",
			explicit: []client.BackfillInputBinding{
				{Repo: "src", Branch: "other", Commit: "o1"},
				{Repo: "side", Branch: "master", Commit: "s1"},
			},
			wantKeys: []string{"m@master", "o@other", "side"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newPlanFake()
			branch := tc.selected
			if branch == "" {
				branch = "master"
			}
			c1 := client.Commit{ID: "c1", Repo: "src", Branch: branch, Finished: true}
			f.setHistory("src", branch, c1)
			if tc.selected != "" {
				o1 := client.Commit{ID: "o1", Repo: "src", Branch: "other", Finished: true}
				f.commits[o1.ID] = o1
			}
			s1 := client.Commit{ID: "s1", Repo: "side", Branch: "master", Finished: true}
			f.commits[s1.ID] = s1
			f.pipelines = []client.PipelineInfo{{Name: "p", Version: 5, Transform: &client.Transform{Image: "alpine"}, Input: tc.input, OutputBranch: "master"}}
			f.snapshots["p"] = snapForPipeline("p", tc.input, "master")
			plan, err := BuildPlan(f, Request{
				Repo: "src", Branches: []string{branch}, MaxConcurrency: 1,
				InputPolicy: InputPolicyExplicit, InputBindings: tc.explicit,
			})
			if err != nil {
				t.Fatalf("BuildPlan: %v", err)
			}
			if len(plan.PlannedJobs) != 1 {
				t.Fatalf("planned jobs = %+v", plan.PlannedJobs)
			}
			bindings := plan.PlannedJobs[0].InputBindings
			leaves := execution.InputLeaves(tc.input)
			if len(bindings) != len(leaves) || len(leaves) != len(tc.wantKeys) {
				t.Fatalf("bindings=%d leaves=%d, want %d: %+v", len(bindings), len(leaves), len(tc.wantKeys), bindings)
			}
			var gotKeys, leafKeys []string
			for i, b := range bindings {
				gotKeys = append(gotKeys, b.Key)
				leafKeys = append(leafKeys, leaves[i].Key)
				if !reflect.DeepEqual(b.Path, leaves[i].Path) {
					t.Fatalf("binding[%d] path = %v, want %v", i, b.Path, leaves[i].Path)
				}
				if b.Commit == "" {
					t.Fatalf("binding[%d] unresolved: %+v", i, b)
				}
			}
			if !reflect.DeepEqual(gotKeys, leafKeys) || !reflect.DeepEqual(gotKeys, tc.wantKeys) {
				t.Fatalf("binding keys = %v (leaves %v), want %v", gotKeys, leafKeys, tc.wantKeys)
			}
		})
	}
}
