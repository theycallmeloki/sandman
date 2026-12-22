package main

// Parity tests for the extracted input pairing/subscription adapters and the
// active-index provenance/cross-pairing consistency rules.

import (
	"reflect"
	"testing"

	"sandman/client"
	"sandman/internal/execution"
)

func TestPairingAdapterParityWithPureInputRules(t *testing.T) {
	d, st, _ := ibNewDaemon(t)
	for _, repo := range []string{"a", "b", "ds"} {
		if err := st.CreateRepo(repo); err != nil {
			t.Fatalf("create repo %s: %v", repo, err)
		}
	}
	a1 := ibCommit(t, st, "a", "master", map[string]string{"a.txt": "A1"})
	a2 := ibCommit(t, st, "a", "master", map[string]string{"a.txt": "A2"})
	bBase := ibCommit(t, st, "b", "master", map[string]string{"b.txt": "B0"})
	if _, err := st.RetargetBranch("b", "prod", bBase.ID); err != nil {
		t.Fatalf("create b/prod: %v", err)
	}
	bProd := ibCommit(t, st, "b", "prod", map[string]string{"b.txt": "B1"})

	in := &client.Input{Cross: []client.Input{
		{Name: "a", Repo: "a", Branch: "master", Glob: "/*"},
		{Name: "b", Repo: "b", Branch: "prod", Glob: "/*"},
	}}

	wantHeads := []client.Commit{
		{ID: a2.ID, Repo: "a", Branch: "master"},
		{ID: bProd.ID, Repo: "b", Branch: "prod"},
	}
	if got := d.pairHeads(in); !reflect.DeepEqual(got, wantHeads) {
		t.Fatalf("pairHeads = %+v, want %+v", got, wantHeads)
	}
	if got := d.pairHeads(in); !reflect.DeepEqual(got, execution.PairHeads(in, d.finishedHeadID)) {
		t.Fatalf("pairHeads adapter diverged from pure helper: %+v", got)
	}

	// A delayed trigger for an older revision anchors the triggering leaf
	// even though the branch head has moved on.
	trigger := client.Commit{ID: a1.ID, Repo: "a", Branch: "master"}
	wantForCommit := []client.Commit{
		{ID: a1.ID, Repo: "a", Branch: "master"},
		{ID: bProd.ID, Repo: "b", Branch: "prod"},
	}
	if got := d.pairHeadsForCommit(in, trigger); !reflect.DeepEqual(got, wantForCommit) {
		t.Fatalf("pairHeadsForCommit = %+v, want %+v", got, wantForCommit)
	}
	if got := d.pairHeadsForCommit(in, trigger); !reflect.DeepEqual(got, execution.PairHeadsForCommit(in, trigger, d.finishedHeadID)) {
		t.Fatalf("pairHeadsForCommit adapter diverged from pure helper: %+v", got)
	}

	// Retarget identity: the commit record still names staging while the
	// watched production branch head holds the same commit. Pairing uses
	// the watched branch identity and never the commit record's origin.
	retargeted := ibCommit(t, st, "ds", "staging", map[string]string{"data.txt": "v1"})
	if err := st.SetHead("ds", "production", retargeted.ID); err != nil {
		t.Fatalf("retarget ds/production: %v", err)
	}
	newer := ibCommit(t, st, "ds", "production", map[string]string{"data.txt": "v2"})
	dsInput := &client.Input{Name: "ds", Repo: "ds", Branch: "production", Glob: "/*"}
	if got := d.pairHeads(dsInput); len(got) != 1 || got[0].ID != newer.ID ||
		got[0].Repo != "ds" || got[0].Branch != "production" {
		t.Fatalf("retargeted pairHeads = %+v, want ds/production@%s", got, newer.ID)
	}
	firing := client.Commit{ID: retargeted.ID, Repo: "ds", Branch: "production"}
	if got := d.pairHeadsForCommit(dsInput, firing); len(got) != 1 || got[0].ID != retargeted.ID ||
		got[0].Repo != "ds" || got[0].Branch != "production" {
		t.Fatalf("retargeted pairHeadsForCommit = %+v, want ds/production@%s", got, retargeted.ID)
	}
	originOnly := client.Commit{ID: retargeted.ID, Repo: "ds", Branch: "staging"}
	if got := d.pairHeadsForCommit(dsInput, originOnly); len(got) != 1 || got[0].ID != newer.ID {
		t.Fatalf("origin-branch commit anchored watched production leaf: %+v", got)
	}

	for _, tc := range []struct {
		repo, branch string
		want         bool
	}{
		{"a", "master", true},
		{"b", "prod", true},
		{"a", "production", false},
		{"b", "master", false},
		{"other", "master", false},
	} {
		if got := pipelineConsumes(in, tc.repo, tc.branch); got != tc.want {
			t.Errorf("pipelineConsumes(%s,%s) = %t, want %t", tc.repo, tc.branch, got, tc.want)
		}
		if got := execution.Consumes(in, tc.repo, tc.branch); got != tc.want {
			t.Errorf("execution.Consumes(%s,%s) = %t, want %t", tc.repo, tc.branch, got, tc.want)
		}
	}
	for _, tc := range []struct {
		repo string
		want bool
	}{
		{"a", true},
		{"b", true},
		{"other", false},
	} {
		if got := inputConsumesRepo(in, tc.repo); got != tc.want {
			t.Errorf("inputConsumesRepo(%s) = %t, want %t", tc.repo, got, tc.want)
		}
	}
	if pipelineConsumes(nil, "a", "master") || inputConsumesRepo(nil, "a") {
		t.Fatal("nil input reported a subscription")
	}
}

func TestCrossPairingConsistencyAndProvenanceExpansion(t *testing.T) {
	d, st, _ := ibNewDaemon(t)
	for _, repo := range []string{"src", "other", "out"} {
		if err := st.CreateRepo(repo); err != nil {
			t.Fatalf("create repo %s: %v", repo, err)
		}
	}
	s1 := ibCommit(t, st, "src", "master", map[string]string{"s.txt": "S1"})
	s2 := ibCommit(t, st, "src", "master", map[string]string{"s.txt": "S2"})
	t1 := ibCommit(t, st, "other", "master", map[string]string{"t.txt": "T1"})
	o1 := ibCommit(t, st, "out", "master", map[string]string{"o.txt": "O1"})
	o2 := ibCommit(t, st, "out", "master", map[string]string{"o.txt": "O2"})
	o3 := ibCommit(t, st, "out", "master", map[string]string{"o.txt": "O3"})
	ot := ibCommit(t, st, "out", "master", map[string]string{"o.txt": "OT"})
	od := ibCommit(t, st, "out", "master", map[string]string{"o.txt": "OD"})
	oa := ibCommit(t, st, "out", "master", map[string]string{"o.txt": "OA"})
	ob := ibCommit(t, st, "out", "master", map[string]string{"o.txt": "OB"})

	saveJob := func(id, output string, inputs ...string) {
		t.Helper()
		rec := &jobRec{
			ID: id, Pipeline: "out", State: stateRunning,
			OutputCommit: output, InputCommits: inputs,
		}
		if err := d.saveJob(rec); err != nil {
			t.Fatalf("save job %s: %v", id, err)
		}
	}
	saveJob("up-one", o1.ID, s1.ID)
	saveJob("up-two", o2.ID, s2.ID)
	saveJob("up-one-again", o3.ID, s1.ID)
	saveJob("up-other", ot.ID, t1.ID)
	saveJob("down-one", od.ID, o1.ID)
	saveJob("cycle-a", oa.ID, ob.ID)
	saveJob("cycle-b", ob.ID, oa.ID)

	if got := d.provenanceOf(od.ID, map[string]bool{}); !reflect.DeepEqual(got, []string{s1.ID}) {
		t.Fatalf("provenanceOf(downstream) = %v, want transitive leaf [%s]", got, s1.ID)
	}
	if got := d.provenanceOf(ot.ID, map[string]bool{}); !reflect.DeepEqual(got, []string{t1.ID}) {
		t.Fatalf("provenanceOf(other) = %v, want [%s]", got, t1.ID)
	}
	// A provenance cycle terminates through the seen set instead of
	// recursing forever; a cycle with no external leaf contributes none.
	if got := d.provenanceOf(oa.ID, map[string]bool{}); len(got) != 0 {
		t.Fatalf("provenanceOf(cycle) = %v, want no leaf", got)
	}

	for _, tc := range []struct {
		name  string
		heads []client.Commit
		want  bool
	}{
		{"single", []client.Commit{{ID: o1.ID}}, true},
		{"same source revision", []client.Commit{{ID: o1.ID}, {ID: o3.ID}}, true},
		{"same branch diverged", []client.Commit{{ID: o1.ID}, {ID: o2.ID}}, false},
		{"disjoint sources", []client.Commit{{ID: o1.ID}, {ID: ot.ID}}, true},
		{"empty side ignored", []client.Commit{{ID: o1.ID}, {}}, true},
		{"direct same commit", []client.Commit{{ID: s1.ID}, {ID: s1.ID}}, true},
		{"direct diverged commits", []client.Commit{{ID: s1.ID}, {ID: s2.ID}}, false},
	} {
		if got := d.crossPairingConsistent(tc.heads); got != tc.want {
			t.Errorf("%s: crossPairingConsistent = %t, want %t", tc.name, got, tc.want)
		}
	}
}
