package main

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"sandman/client"
	"sandman/internal/backfill"
)

func TestSideEffectPolicyConstructorsValidateAndRoundTrip(t *testing.T) {
	live := client.LiveSideEffectPolicy()
	if err := live.Validate(); err != nil {
		t.Fatalf("live policy invalid: %v", err)
	}
	if live.Historical || !live.EgressEnabled || !live.StatsEnabled || live.DedupMode != client.DedupModeLive ||
		!live.DownstreamEnabled || !live.PipelineStateMutationsEnabled || live.OutputBranchIsolated {
		t.Fatalf("live defaults = %+v", live)
	}
	hist := client.HistoricalSideEffectPolicy("replay-j1")
	if err := hist.Validate(); err != nil {
		t.Fatalf("historical policy invalid: %v", err)
	}
	if !hist.Historical || !hist.OutputBranchIsolated || hist.OutputBranch != "replay-j1" ||
		hist.EgressEnabled || hist.StatsEnabled || hist.DedupMode != client.DedupModeIsolated ||
		hist.DownstreamEnabled || hist.PipelineStateMutationsEnabled {
		t.Fatalf("historical defaults = %+v", hist)
	}
	b, err := json.Marshal(hist)
	if err != nil {
		t.Fatal(err)
	}
	var got client.SideEffectPolicy
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	if !got.Equal(hist) {
		t.Fatalf("policy round trip = %+v, want %+v", got, hist)
	}

	invalidCases := []struct {
		name   string
		mutate func(*client.SideEffectPolicy)
		field  string
	}{
		{"historical egress enabled", func(p *client.SideEffectPolicy) { p.EgressEnabled = true }, "egressEnabled"},
		{"historical stats enabled", func(p *client.SideEffectPolicy) { p.StatsEnabled = true }, "statsEnabled"},
		{"historical live dedup", func(p *client.SideEffectPolicy) { p.DedupMode = client.DedupModeLive }, "dedupMode"},
		{"historical downstream", func(p *client.SideEffectPolicy) { p.DownstreamEnabled = true }, "downstreamEnabled"},
		{"historical pipeline mutations", func(p *client.SideEffectPolicy) { p.PipelineStateMutationsEnabled = true }, "pipelineStateMutationsEnabled"},
		{"historical output branch missing", func(p *client.SideEffectPolicy) { p.OutputBranch = "" }, "outputBranch"},
		{"version mismatch", func(p *client.SideEffectPolicy) { p.Version = 99 }, "version"},
	}
	for _, tc := range invalidCases {
		p := client.HistoricalSideEffectPolicy("replay-x")
		tc.mutate(&p)
		err := p.Validate()
		if err == nil {
			t.Errorf("%s: Validate succeeded", tc.name)
			continue
		}
		var mismatch *client.SideEffectPolicyMismatchError
		if !errors.As(err, &mismatch) {
			t.Errorf("%s: error is not structured mismatch: %T %v", tc.name, err, err)
			continue
		}
		if mismatch.Field != tc.field {
			t.Errorf("%s: mismatch field = %q, want %q", tc.name, mismatch.Field, tc.field)
		}
	}
	liveBad := client.LiveSideEffectPolicy()
	liveBad.OutputBranchIsolated = true
	if err := liveBad.Validate(); err == nil {
		t.Fatal("live policy with isolated output branch validated")
	}
}

func TestSideEffectPolicyLegacyDefaults(t *testing.T) {
	// Legacy backfill record without policy defaults to historical policy
	// for its destination branch.
	bf := client.BackfillRecord{
		SchemaVersion: client.BackfillSchemaVersion,
		ID:            "bf-legacy", State: client.BackfillStateRunning,
		DestinationBranch: "backfill",
	}
	normalizeBackfillRecord(&bf)
	if bf.SideEffects == nil {
		t.Fatal("legacy backfill record did not get a default policy")
	}
	wantHist := client.HistoricalSideEffectPolicy("backfill")
	if !bf.SideEffects.Equal(wantHist) {
		t.Fatalf("legacy backfill policy = %+v, want %+v", bf.SideEffects, wantHist)
	}
	if bf.Warnings == nil || bf.Items == nil {
		t.Fatalf("legacy normalization did not preserve empty collections: %+v", bf)
	}

	// Legacy replay job with no persisted policy derives historical policy
	// from its replay branch.
	legacyReplay := &jobRec{ID: "replay-legacy", Pipeline: "p", State: stateQueued, ReplayOf: "orig-1", ReplayMode: client.ReplayModeFull, ReplayBranch: "replay-orig-1"}
	got, err := resolveJobSideEffectPolicy(legacyReplay, pipelineRec{Pipeline: client.Pipeline{Name: "p", OutputBranch: "replay-orig-1"}})
	if err != nil {
		t.Fatalf("legacy replay policy resolution: %v", err)
	}
	if !got.Equal(client.HistoricalSideEffectPolicy("replay-orig-1")) {
		t.Fatalf("legacy replay policy = %+v", got)
	}
	if p := effectiveSideEffectPolicyForJob(legacyReplay); !p.Historical {
		t.Fatalf("legacy replay effective policy = %+v", p)
	}

	// Legacy backfill job (lineage fields, no policy) defaults historical.
	legacyBackfillJob := &jobRec{ID: "bf-job", Pipeline: "p", BackfillID: "bf-1", BackfillDestinationBranch: "backfill"}
	if p := effectiveSideEffectPolicyForJob(legacyBackfillJob); !p.Historical {
		t.Fatalf("legacy backfill job effective policy = %+v", p)
	}
	// Ordinary live job defaults live.
	liveJob := &jobRec{ID: "live", Pipeline: "p", Manual: true}
	if p := effectiveSideEffectPolicyForJob(liveJob); !p.Equal(client.LiveSideEffectPolicy()) {
		t.Fatalf("ordinary job effective policy = %+v", p)
	}

	// A historical replay job carrying a live policy is a structured
	// mismatch at dispatch.
	tampered := &jobRec{ID: "r", Pipeline: "p", ReplayOf: "orig", ReplayBranch: "replay-orig"}
	livePolicy := client.LiveSideEffectPolicy()
	tampered.SideEffects = &livePolicy
	_, err = resolveJobSideEffectPolicy(tampered, pipelineRec{Pipeline: client.Pipeline{Name: "p", OutputBranch: "replay-orig"}})
	var mismatch *client.SideEffectPolicyMismatchError
	if !errors.As(err, &mismatch) {
		t.Fatalf("tampered replay policy error = %v, want structured mismatch", err)
	}
}

func TestBackfillDispatchRejectsPolicyMismatchStructured(t *testing.T) {
	d, st, _ := ibNewDaemon(t)
	if err := st.CreateRepo("src"); err != nil {
		t.Fatal(err)
	}
	cm := ibCommit(t, st, "src", "master", map[string]string{"f.txt": "one"})
	ibSavePipeline(t, d, client.Pipeline{
		Name:      "proc",
		Transform: &client.Transform{Image: "alpine"},
		Input:     &client.Input{Name: "src", Repo: "src", Branch: "master", Glob: "/*"},
	})
	// Persist a historical backfill record with a tampered live policy.
	tampered := client.LiveSideEffectPolicy()
	rec := client.BackfillRecord{
		SchemaVersion:     client.BackfillSchemaVersion,
		ID:                "bf-policy-bad",
		State:             client.BackfillStateRunning,
		Repo:              "src",
		Branches:          []string{"master"},
		MaxConcurrency:    1,
		DestinationBranch: "backfill",
		FailurePolicy:     backfill.FailureContinue,
		CreatedAt:         now(),
		StartedAt:         now(),
		SideEffects:       &tampered,
		Items: []client.BackfillItem{{
			Pipeline: "proc", Revision: cm.ID, Branch: "master", DestinationBranch: "backfill",
			State: client.BackfillItemPending, Provenance: []string{cm.ID},
		}},
	}
	if err := d.saveBackfill(&rec); err != nil {
		t.Fatalf("save tampered backfill: %v", err)
	}
	err := d.dispatchBackfillItem(rec.ID, 0)
	var mismatch *client.SideEffectPolicyMismatchError
	if !errors.As(err, &mismatch) {
		t.Fatalf("dispatch with tampered policy error = %T %v, want structured mismatch", err, err)
	}
	if mismatch.Field != "historical" {
		t.Fatalf("mismatch field = %q, want historical", mismatch.Field)
	}
	got, ierr := d.inspectBackfill(rec.ID)
	if ierr != nil {
		t.Fatal(ierr)
	}
	if got.Items[0].State != client.BackfillItemFailure || !strings.Contains(got.Items[0].Reason, "side-effect policy mismatch") {
		t.Fatalf("refused item state/reason = %+v", got.Items[0])
	}
	if jobs := d.mustListJobs(); len(jobs) != 0 {
		t.Fatalf("policy-mismatched dispatch created jobs: %+v", jobs)
	}
}

func TestBackfillStartPersistsHistoricalPolicyAndWarning(t *testing.T) {
	d, st, _ := ibNewDaemon(t)
	if err := st.CreateRepo("src"); err != nil {
		t.Fatal(err)
	}
	// No pipeline consumes src, so the accepted record has no planned jobs
	// and no coordinator goroutine outlives the test.
	cm := ibCommit(t, st, "src", "master", map[string]string{"f.txt": "one"})
	rec, err := d.startBackfill(client.BackfillRequest{
		Repo: "src", Branches: []string{"master"}, From: cm.ID, To: cm.ID,
		MaxConcurrency: 1, DestinationBranch: "backfill", FailurePolicy: backfill.FailureContinue,
	})
	if err != nil {
		t.Fatal(err)
	}
	if rec.SideEffects == nil || !rec.SideEffects.Historical || rec.SideEffects.OutputBranch != "backfill" {
		t.Fatalf("accepted backfill sideEffects = %+v", rec.SideEffects)
	}
	foundWarning := false
	for _, w := range rec.Warnings {
		if strings.Contains(w, "cannot sandbox") && strings.Contains(w, "user transform commands") {
			foundWarning = true
		}
	}
	if !foundWarning {
		t.Fatalf("backfill warnings missing transform external-write warning: %v", rec.Warnings)
	}
	// Round-trip through disk keeps the policy.
	loaded, err := d.loadBackfill(rec.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.SideEffects == nil || !loaded.SideEffects.Equal(*rec.SideEffects) {
		t.Fatalf("loaded policy = %+v, want %+v", loaded.SideEffects, rec.SideEffects)
	}
}
