package main

// Execution-plan routing and verification tests.

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"sandman/client"
	"sandman/internal/execution"
	jobrecord "sandman/internal/jobs/record"
)

func planTestPipeline(name, repo string) client.Pipeline {
	return client.Pipeline{
		Name: name,
		Transform: &client.Transform{
			Image: "alpine:3.21",
			Cmd:   []string{"sh", "-c", `cp "${` + repo + `}/a.txt" "${OUT}/a.txt"`},
		},
		Input: &client.Input{Name: repo, Repo: repo, Branch: "master", Glob: "/*"},
	}
}

func requireTerminalPlan(t *testing.T, d *daemon, id string, mode execution.PlanMode) *jobRec {
	t.Helper()
	rec := ibWaitTerminal(t, d, id)
	if rec.ExecutionPlan == nil {
		t.Fatalf("job %s has no execution plan", id)
	}
	if err := rec.ExecutionPlan.Validate(); err != nil {
		t.Fatalf("job %s plan invalid: %v", id, err)
	}
	if rec.ExecutionPlan.Mode != mode {
		t.Fatalf("job %s plan mode = %q, want %q", id, rec.ExecutionPlan.Mode, mode)
	}
	if rec.ExecutionPlanHash == "" || rec.ExecutionPlanHash != rec.ExecutionPlan.IdentityHash() {
		t.Fatalf("job %s plan hash = %q, plan identity = %q", id, rec.ExecutionPlanHash, rec.ExecutionPlan.IdentityHash())
	}
	if rec.SideEffects == nil || !rec.SideEffects.Equal(rec.ExecutionPlan.ClientSideEffectPolicy()) {
		t.Fatalf("job %s sideEffects = %+v, plan policy = %+v", id, rec.SideEffects, rec.ExecutionPlan.ClientSideEffectPolicy())
	}
	if rec.Manifest == nil {
		t.Fatalf("job %s has no manifest", id)
	}
	if rec.Manifest.ExecutionPlanHash != rec.ExecutionPlanHash {
		t.Fatalf("job %s manifest plan hash = %q, want %q", id, rec.Manifest.ExecutionPlanHash, rec.ExecutionPlanHash)
	}
	if rec.Manifest.PlanComparison == nil || !rec.Manifest.PlanComparison.Matches || len(rec.Manifest.PlanComparison.Mismatches) != 0 {
		t.Fatalf("job %s manifest plan comparison = %+v, want match", id, rec.Manifest.PlanComparison)
	}
	job, err := d.inspectJob(id)
	if err != nil {
		t.Fatalf("inspect job %s: %v", id, err)
	}
	if job.ExecutionPlanHash != rec.ExecutionPlanHash {
		t.Fatalf("inspected job plan hash = %q, want %q", job.ExecutionPlanHash, rec.ExecutionPlanHash)
	}
	explained, err := d.explainJob(id)
	if err != nil {
		t.Fatalf("explain job %s: %v", id, err)
	}
	if explained.ExecutionPlan == nil || explained.ExecutionPlan.Mode != string(mode) || explained.ExecutionPlan.Hash != rec.ExecutionPlanHash {
		t.Fatalf("explain plan = %+v", explained.ExecutionPlan)
	}
	if explained.PlanComparison == nil || !explained.PlanComparison.Matches {
		t.Fatalf("explain plan comparison = %+v", explained.PlanComparison)
	}
	return rec
}

func TestExecutionPlanCreatedForNormalManualAndTransaction(t *testing.T) {
	d, st, _ := ibNewDaemon(t)
	if err := st.CreateRepo("in"); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateRepo("txin"); err != nil {
		t.Fatal(err)
	}
	p := planTestPipeline("plan-normal", "in")
	if err := d.createPipeline(p); err != nil {
		t.Fatalf("create pipeline: %v", err)
	}
	txSpec := client.Pipeline{
		Name:      "plan-tx",
		Transform: &client.Transform{Image: "alpine:3.21", Cmd: []string{"sh", "-c", "true"}},
		Input:     &client.Input{Name: "txin", Repo: "txin", Branch: "master", Glob: "/*"},
	}
	if err := d.createPipeline(txSpec); err != nil {
		t.Fatalf("create tx pipeline: %v", err)
	}

	c1 := ibCommit(t, st, "in", "master", map[string]string{"a.txt": "normal"})
	normal := rpTriggerAndWait(t, d, p.Name, c1)
	normalRec := requireTerminalPlan(t, d, normal.ID, execution.ModeNormal)
	if normalRec.ExecutionPlan.OutputBranch != "master" || normalRec.ExecutionPlan.CachePolicy.Mode != execution.CachePolicyLive {
		t.Fatalf("normal plan branch/cache = %q/%q", normalRec.ExecutionPlan.OutputBranch, normalRec.ExecutionPlan.CachePolicy.Mode)
	}
	if want := (execution.SideEffects{Egress: true, Downstream: true, LiveDedup: true, Stats: true, Health: true}); normalRec.ExecutionPlan.SideEffects != want {
		t.Fatalf("normal plan sideEffects = %+v, want %+v", normalRec.ExecutionPlan.SideEffects, want)
	}

	manualJob, err := d.runPipeline(p.Name, []string{c1.ID}, "")
	if err != nil {
		t.Fatalf("manual run: %v", err)
	}
	manualRec := requireTerminalPlan(t, d, manualJob.ID, execution.ModeManual)
	if !manualRec.Manual {
		t.Fatal("manual job record lost Manual flag")
	}
	if manualRec.ExecutionPlan.SideEffects.Downstream {
		t.Fatalf("manual plan must suppress downstream: %+v", manualRec.ExecutionPlan.SideEffects)
	}
	if manualRec.SideEffects == nil || manualRec.SideEffects.DownstreamEnabled {
		t.Fatalf("manual side-effect policy = %+v", manualRec.SideEffects)
	}

	txCommit := ibCommit(t, st, "txin", "master", map[string]string{"a.txt": "tx"})
	_ = txCommit
	plTx, err := d.loadPipeline(txSpec.Name)
	if err != nil {
		t.Fatal(err)
	}
	txID := d.scheduleHeadJobMode(plTx, execution.ModeTransaction)
	if txID == "" {
		t.Fatal("transaction head job was not scheduled")
	}
	txRec := requireTerminalPlan(t, d, txID, execution.ModeTransaction)
	if txRec.ExecutionPlan.SideEffects.Downstream != true {
		t.Fatalf("transaction plan sideEffects = %+v", txRec.ExecutionPlan.SideEffects)
	}
}

func TestExecutionPlanCreatedForReplayFailedOnlyBackfillAndBackgroundModes(t *testing.T) {
	d, st, _ := rpNewDaemon(t)
	if err := st.CreateRepo("in"); err != nil {
		t.Fatal(err)
	}
	cm := ibCommit(t, st, "in", "master", map[string]string{"a.txt": "A", "b.txt": "B"})
	p := client.Pipeline{
		Name: "plan-replay",
		Transform: &client.Transform{
			Image: "alpine:3.21",
			Cmd:   []string{"sh", "-c", `if [ -f "${in}/b.txt" ]; then exit 1; fi; cp "${in}/a.txt" "${OUT}/a.txt"`},
		},
		Input: &client.Input{Name: "in", Repo: "in", Branch: "master", Glob: "/*"},
	}
	rpSavePipeline(t, d, p, 1)
	orig := rpTriggerAndWait(t, d, p.Name, cm)
	if orig.State != stateFailure {
		t.Fatalf("original job = %s (%s), want failure", orig.State, orig.Reason)
	}
	if orig.ExecutionPlan == nil || orig.ExecutionPlan.Mode != execution.ModeNormal {
		t.Fatalf("original plan = %+v", orig.ExecutionPlan)
	}
	if orig.Manifest == nil || orig.Manifest.PlanComparison == nil || !orig.Manifest.PlanComparison.Matches {
		t.Fatalf("original manifest comparison = %+v", orig.Manifest)
	}

	resFull, err := d.replayJob(orig.ID, false)
	if err != nil {
		t.Fatalf("full replay: %v", err)
	}
	if resFull.PlanComparison == nil || !resFull.PlanComparison.Matches {
		t.Fatalf("full replay original comparison = %+v", resFull.PlanComparison)
	}
	if resFull.ExecutionPlanHash == "" || resFull.ExecutionPlan == nil || resFull.ExecutionPlan.Mode != string(execution.ModeReplay) {
		t.Fatalf("full replay plan result = %+v", resFull.ExecutionPlan)
	}
	fullRec := ibWaitTerminal(t, d, resFull.JobID)
	requireTerminalPlan(t, d, resFull.JobID, execution.ModeReplay)
	if fullRec.ExecutionPlan.ReplayOf != orig.ID || fullRec.ExecutionPlan.OutputBranch != replayBranchFor(orig.ID) {
		t.Fatalf("full replay lineage/branch = %q/%q", fullRec.ExecutionPlan.ReplayOf, fullRec.ExecutionPlan.OutputBranch)
	}
	if fullRec.ExecutionPlan.ImageDigest == nil || *fullRec.ExecutionPlan.ImageDigest != reproDigest {
		t.Fatalf("full replay pinned digest = %v", fullRec.ExecutionPlan.ImageDigest)
	}
	if !fullRec.ExecutionPlan.SideEffects.HistoricalShape() ||
		fullRec.ExecutionPlan.CachePolicy.Mode != execution.CachePolicyIsolatedHistorical ||
		fullRec.ExecutionPlan.CachePolicy.Namespace != "replay-"+orig.ID {
		t.Fatalf("full replay policy/cache = %+v %+v", fullRec.ExecutionPlan.SideEffects, fullRec.ExecutionPlan.CachePolicy)
	}
	if fullRec.ExecutionPlanHash != resFull.ExecutionPlanHash {
		t.Fatalf("full replay result hash = %q, job hash = %q", resFull.ExecutionPlanHash, fullRec.ExecutionPlanHash)
	}

	resFailed, err := d.replayJob(orig.ID, true)
	if err != nil {
		t.Fatalf("failed-only replay: %v", err)
	}
	if resFailed.ExecutionPlan == nil || resFailed.ExecutionPlan.Mode != string(execution.ModeFailedOnly) {
		t.Fatalf("failed-only plan result = %+v", resFailed.ExecutionPlan)
	}
	failedRec := ibWaitTerminal(t, d, resFailed.JobID)
	requireTerminalPlan(t, d, resFailed.JobID, execution.ModeFailedOnly)
	if !sameStrings(failedRec.ExecutionPlan.ReplayOnlyDatums, []string{"b.txt"}) {
		t.Fatalf("failed-only plan selection = %v", failedRec.ExecutionPlan.ReplayOnlyDatums)
	}

	// Backfill through the real dispatch path with a complete pipeline
	// identity (createPipeline writes the spec commit).
	if err := st.CreateRepo("bfsrc"); err != nil {
		t.Fatal(err)
	}
	bfPipe := client.Pipeline{
		Name:      "plan-backfill",
		Transform: &client.Transform{Image: "alpine:3.21", Cmd: []string{"sh", "-c", "true"}},
		Input:     &client.Input{Name: "bfsrc", Repo: "bfsrc", Branch: "master", Glob: "/*"},
	}
	if err := d.createPipeline(bfPipe); err != nil {
		t.Fatalf("create backfill pipeline: %v", err)
	}
	bfCommit := ibCommit(t, st, "bfsrc", "master", map[string]string{"a.txt": "bf"})
	c := bfServer(t, d)
	bfRec, err := c.CreateBackfill(client.BackfillRequest{
		Repo: "bfsrc", Branches: []string{"master"}, From: bfCommit.ID, To: bfCommit.ID,
		MaxConcurrency: 1, DestinationBranch: "backfill", FailurePolicy: "continue",
	})
	if err != nil {
		t.Fatalf("create backfill: %v", err)
	}
	final := waitBackfill(t, c, bfRec.ID, nil)
	if final.State != client.BackfillStateSucceeded || len(final.Items) != 1 {
		t.Fatalf("backfill final = %+v", final)
	}
	bfJob := requireTerminalPlan(t, d, final.Items[0].JobID, execution.ModeBackfill)
	if bfJob.ExecutionPlan.BackfillID != bfRec.ID || bfJob.ExecutionPlan.OutputBranch != "backfill" {
		t.Fatalf("backfill plan id/branch = %q/%q", bfJob.ExecutionPlan.BackfillID, bfJob.ExecutionPlan.OutputBranch)
	}
	if bfJob.ExecutionPlan.CachePolicy.Mode != execution.CachePolicyIsolatedHistorical ||
		bfJob.ExecutionPlan.CachePolicy.Namespace != "backfill-"+bfRec.ID ||
		!bfJob.ExecutionPlan.SideEffects.HistoricalShape() {
		t.Fatalf("backfill plan policy/cache = %+v %+v", bfJob.ExecutionPlan.SideEffects, bfJob.ExecutionPlan.CachePolicy)
	}

	// Background modes build through the same registered builders. Service
	// bindings are explicitly empty per leaf; spout has no input/bindings.
	svcPl := pipelineRec{
		Pipeline: client.Pipeline{
			Name: "plan-svc", Service: &client.Service{},
			Transform: &client.Transform{Image: "alpine:3.21", Cmd: []string{"sh", "-c", "true"}},
			Input:     &client.Input{Name: "in", Repo: "in", Branch: "master", Glob: "/*"},
		},
		Version: 1, SpecCommit: "spec-svc",
	}
	svcRec, err := newJobRecForMode(svcPl, nil, "svc-job", execution.ModeService, jobPlanOptions{})
	if err != nil {
		t.Fatalf("service plan: %v", err)
	}
	if svcRec.ExecutionPlan == nil || svcRec.ExecutionPlan.Mode != execution.ModeService ||
		svcRec.ExecutionPlan.CachePolicy.Mode != execution.CachePolicyNone {
		t.Fatalf("service plan = %+v", svcRec.ExecutionPlan)
	}
	if len(svcRec.InputBindings) != 1 || svcRec.InputBindings[0].Commit != "" {
		t.Fatalf("service bindings = %+v, want one explicitly empty binding", svcRec.InputBindings)
	}
	wantSvc := execution.SideEffects{Egress: false, Downstream: false, LiveDedup: true, Stats: false, Health: true}
	if svcRec.ExecutionPlan.SideEffects != wantSvc {
		t.Fatalf("service sideEffects = %+v, want %+v", svcRec.ExecutionPlan.SideEffects, wantSvc)
	}
	spoutPl := pipelineRec{
		Pipeline: client.Pipeline{
			Name: "plan-spout", Spout: &client.Spout{},
			Transform: &client.Transform{Image: "alpine:3.21", Cmd: []string{"sh", "-c", "true"}},
		},
		Version: 1, SpecCommit: "spec-spout",
	}
	spoutRec, err := newJobRecForMode(spoutPl, nil, "spout-job", execution.ModeSpout, jobPlanOptions{})
	if err != nil {
		t.Fatalf("spout plan: %v", err)
	}
	if spoutRec.ExecutionPlan == nil || spoutRec.ExecutionPlan.Mode != execution.ModeSpout ||
		spoutRec.ExecutionPlan.CachePolicy.Mode != execution.CachePolicyNone ||
		len(spoutRec.ExecutionPlan.Bindings) != 0 {
		t.Fatalf("spout plan = %+v", spoutRec.ExecutionPlan)
	}
	wantSpout := execution.SideEffects{Egress: false, Downstream: true, LiveDedup: true, Stats: false, Health: true}
	if spoutRec.ExecutionPlan.SideEffects != wantSpout {
		t.Fatalf("spout sideEffects = %+v, want %+v", spoutRec.ExecutionPlan.SideEffects, wantSpout)
	}
}

func TestExecutionPlanLoadValidationAndLegacyCompatibility(t *testing.T) {
	d := maNewDaemon(t)
	pl := pipelineRec{
		Pipeline: planTestPipeline("plan-load", "in"),
		Version:  2, SpecCommit: "spec-load-2",
	}
	rec, err := newJobRecForMode(pl, []client.Commit{{ID: "c1", Repo: "in", Branch: "master"}}, "plan-load-job", execution.ModeNormal, jobPlanOptions{})
	if err != nil {
		t.Fatalf("new job rec: %v", err)
	}
	rec.State = stateSuccess
	rec.Finished = now()
	if err := d.saveJob(rec); err != nil {
		t.Fatalf("save job: %v", err)
	}
	loaded, err := d.loadJobRec(rec.ID)
	if err != nil || loaded.ExecutionPlan == nil || loaded.ExecutionPlanHash != rec.ExecutionPlanHash {
		t.Fatalf("load valid plan = %+v, %v", loaded, err)
	}
	path := filepath.Join(d.jobDir(rec.ID), "job.json")
	validBytes, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	writeMutated := func(mutate func(map[string]any)) {
		t.Helper()
		var obj map[string]any
		if err := json.Unmarshal(validBytes, &obj); err != nil {
			t.Fatal(err)
		}
		mutate(obj)
		b, err := json.Marshal(obj)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, b, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	writeMutated(func(obj map[string]any) { obj["executionPlanHash"] = strings.Repeat("0", 64) })
	if _, err := d.loadJobRec(rec.ID); err == nil || !strings.Contains(err.Error(), "executionPlanHash mismatch") {
		t.Fatalf("hash-mismatched plan load err = %v", err)
	}
	writeMutated(func(obj map[string]any) {
		planObj := obj["executionPlan"].(map[string]any)
		planObj["schemaVersion"] = 2
	})
	if _, err := d.loadJobRec(rec.ID); err == nil || !strings.Contains(err.Error(), "invalid executionPlan") {
		t.Fatalf("unsupported plan schema load err = %v", err)
	}
	writeMutated(func(obj map[string]any) {
		delete(obj, "executionPlan")
	})
	if _, err := d.loadJobRec(rec.ID); err == nil || !strings.Contains(err.Error(), "without executionPlan") {
		t.Fatalf("hash-without-plan load err = %v", err)
	}
	if err := os.WriteFile(path, validBytes, 0o644); err != nil {
		t.Fatal(err)
	}

	// Legacy record without plan remains readable; manifest and explain omit
	// plan identity/comparison rather than fabricating them.
	legacy := `{"id":"legacy-planless","pipeline":"plan-load","state":"success","finished":"2026-12-17T00:00:00Z","version":2,"specCommit":"spec-load-2"}`
	legacyDir := d.jobDir("legacy-planless")
	if err := os.MkdirAll(legacyDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(legacyDir, "job.json"), []byte(legacy), 0o644); err != nil {
		t.Fatal(err)
	}
	legacyRec, err := d.loadJobRec("legacy-planless")
	if err != nil || legacyRec.ExecutionPlan != nil || legacyRec.ExecutionPlanHash != "" {
		t.Fatalf("legacy load = %+v, %v", legacyRec, err)
	}
	m, err := d.manifestForJob(legacyRec)
	if err != nil {
		t.Fatal(err)
	}
	if m.ExecutionPlanHash != "" || m.PlanComparison != nil {
		t.Fatalf("legacy manifest fabricated plan evidence: %+v", m)
	}
	explained, err := d.explainJob("legacy-planless")
	if err != nil {
		t.Fatal(err)
	}
	if explained.ExecutionPlan != nil || explained.ExecutionPlanHash != "" || explained.PlanComparison != nil {
		t.Fatalf("legacy explain fabricated plan evidence: %+v", explained)
	}
}

func TestExecutionPlanComparisonDetectsEvidenceMismatches(t *testing.T) {
	d := maNewDaemon(t)
	pl := pipelineRec{
		Pipeline: client.Pipeline{
			Name: "plan-compare",
			Transform: &client.Transform{
				Image: "alpine:3.21",
				Cmd:   []string{"sh", "-c", "true"},
			},
			Input: &client.Input{Name: "in", Repo: "in", Branch: "master", Glob: "/*"},
		},
		Version: 3, SpecCommit: "spec-compare-3",
	}
	digest := "sha256:" + strings.Repeat("a", 64)
	rec := &jobRec{
		ID: "plan-compare-job", Pipeline: pl.Pipeline.Name, State: stateSuccess, Finished: now(),
		Started: now(), Version: pl.Version, SpecCommit: pl.SpecCommit,
		Transform: pl.Pipeline.Transform, Input: pl.Pipeline.Input,
		InputBindingVersion: inputBindingsVersion,
		InputBindings: []inputBinding{
			{Key: "in", Name: "in", Repo: "in", Branch: "master", Commit: "c1"},
		},
		InputCommits: []string{"c1"},
		Image:        "alpine:3.21",
	}
	plan, err := buildJobPlan(pl, execution.ModeNormal, rec.InputBindings, jobPlanOptions{})
	if err != nil {
		t.Fatalf("build normal plan: %v", err)
	}
	attachJobPlan(rec, plan)
	if err := d.saveJob(rec); err != nil {
		t.Fatalf("save compare job: %v", err)
	}
	loaded, err := d.loadJobRec(rec.ID)
	if err != nil {
		t.Fatal(err)
	}
	base := loaded.Manifest
	if base == nil || base.PlanComparison == nil || !base.PlanComparison.Matches {
		t.Fatalf("baseline manifest comparison = %+v", base)
	}
	if err := jobrecord.ValidatePlan(loaded); err != nil {
		t.Fatalf("loaded plan validation: %v", err)
	}

	tamperCases := []struct {
		name   string
		field  string
		mutate func(*client.ReproducibilityManifest)
	}{
		{"transform", "transform.hash", func(m *client.ReproducibilityManifest) { m.Transform.Hash = strings.Repeat("f", 64) }},
		{"image", "image", func(m *client.ReproducibilityManifest) { m.Image = "other:latest" }},
		{"imageDigest", "imageDigest", func(m *client.ReproducibilityManifest) {
			other := "sha256:" + strings.Repeat("b", 64)
			m.ImageDigest = &other
		}},
		{"input", "input", func(m *client.ReproducibilityManifest) { m.Inputs[0].Commit = "other-commit" }},
		{"policy", "policy.egressEnabled", func(m *client.ReproducibilityManifest) {
			m.SideEffects.EgressEnabled = !m.SideEffects.EgressEnabled
		}},
		{"replayLineage", "replayOf", func(m *client.ReproducibilityManifest) { m.ReplayOf = "unexpected" }},
	}
	// The imageDigest case needs a pinned plan digest; use a replay plan for
	// that case only.
	pinnedPl := pl
	pinnedPl.Pipeline.Transform = &client.Transform{Image: "alpine:3.21", Cmd: []string{"sh", "-c", "true"}}
	pinnedPlan, err := buildJobPlan(pinnedPl, execution.ModeReplay, rec.InputBindings, jobPlanOptions{
		Bindings:     rec.InputBindings,
		BindingsSet:  true,
		ImageDigest:  &digest,
		OutputBranch: replayBranchFor("orig"),
		ReplayOf:     "orig",
	})
	if err != nil {
		t.Fatalf("build pinned replay plan: %v", err)
	}
	for _, tc := range tamperCases {
		t.Run(tc.name, func(t *testing.T) {
			m := *base
			m.Inputs = append([]client.ManifestInput(nil), base.Inputs...)
			m.InputCommits = append([]string(nil), base.InputCommits...)
			sf := *base.SideEffects
			m.SideEffects = &sf
			planForTest := loaded.ExecutionPlan
			if tc.name == "imageDigest" {
				planForTest = &pinnedPlan
				m.ImageDigest = &digest
				m.ReplayOf = "orig"
				m.ReplayMode = client.ReplayModeFull
				m.ReplayBranch = replayBranchFor("orig")
				m.Image = "alpine:3.21"
				m.Transform.Image = "alpine:3.21"
				m.SideEffects = func() *client.SideEffectPolicy {
					p := planForTest.ClientSideEffectPolicy()
					m.ReplayBranch = planForTest.OutputBranch
					return &p
				}()
				m.ExecutionPlanHash = planForTest.IdentityHash()
			}
			tc.mutate(&m)
			comparison := compareExecutionPlanToManifest(planForTest, &m)
			if comparison.Matches {
				t.Fatalf("%s tamper was not detected: %+v", tc.name, comparison)
			}
			found := false
			for _, mm := range comparison.Mismatches {
				if mm.Field == tc.field {
					found = true
				}
			}
			if !found {
				t.Fatalf("%s tamper missing field %q: %+v", tc.name, tc.field, comparison.Mismatches)
			}
			_, verr := verifyJobPlanAgainstManifest(&jobRec{ExecutionPlan: planForTest, ExecutionPlanHash: planForTest.IdentityHash()}, &m)
			var mismatch *client.ExecutionPlanMismatchError
			if !errors.As(verr, &mismatch) {
				t.Fatalf("%s verify error = %T %v, want ExecutionPlanMismatchError", tc.name, verr, verr)
			}
			if mismatch.Field != tc.field || !strings.Contains(verr.Error(), "execution plan mismatch") {
				t.Fatalf("%s mismatch error = %+v", tc.name, mismatch)
			}
		})
	}

	// A live plan leaves imageDigest unknown before execution; a manifest
	// digest that disagrees with the job record's observed digest is still a
	// mismatch.
	liveDigestManifest := *base
	observed := "sha256:" + strings.Repeat("c", 64)
	liveDigestManifest.ImageDigest = &observed
	if comparison := compareJobPlanToManifest(loaded, &liveDigestManifest); comparison == nil || comparison.Matches {
		t.Fatalf("observed imageDigest mismatch not detected: %+v", comparison)
	}

	// Explain surfaces the comparison mismatch on a tampered manifest while
	// keeping the plan identity visible.
	loaded.Manifest.Transform.Hash = strings.Repeat("e", 64)
	if err := d.saveJob(loaded); err != nil {
		t.Fatalf("save tampered manifest: %v", err)
	}
	explained, err := d.explainJob(rec.ID)
	if err != nil {
		t.Fatalf("explain tampered job: %v", err)
	}
	if explained.ExecutionPlanHash != rec.ExecutionPlanHash || explained.PlanComparison == nil || explained.PlanComparison.Matches {
		t.Fatalf("explain tampered comparison = %+v hash=%q", explained.PlanComparison, explained.ExecutionPlanHash)
	}
	foundTransform := false
	for _, mm := range explained.PlanComparison.Mismatches {
		if mm.Field == "transform.hash" {
			foundTransform = true
		}
	}
	if !foundTransform {
		t.Fatalf("explain mismatches = %+v, want transform.hash", explained.PlanComparison.Mismatches)
	}
}

func TestReplayRefusesPlanManifestMismatch(t *testing.T) {
	d, st, _ := rpNewDaemon(t)
	if err := st.CreateRepo("in"); err != nil {
		t.Fatal(err)
	}
	cm := ibCommit(t, st, "in", "master", map[string]string{"a.txt": "ok"})
	p := planTestPipeline("plan-replay-refuse", "in")
	rpSavePipeline(t, d, p, 1)
	orig := rpTriggerAndWait(t, d, p.Name, cm)
	if orig.ExecutionPlan == nil || orig.Manifest == nil {
		t.Fatalf("original missing plan/manifest: plan=%+v manifest=%+v", orig.ExecutionPlan, orig.Manifest)
	}
	before := len(d.mustListJobs())
	// Tamper the stored manifest evidence after terminal save: replay must
	// refuse with the structured mismatch error and create no job.
	orig.Manifest.SideEffects.EgressEnabled = false
	if err := d.saveJob(orig); err != nil {
		t.Fatalf("save tampered original: %v", err)
	}
	res, err := d.replayJob(orig.ID, false)
	var mismatch *client.ExecutionPlanMismatchError
	if !errors.As(err, &mismatch) {
		t.Fatalf("replay tampered error = %T %v, want ExecutionPlanMismatchError", err, err)
	}
	if res.PlanComparison == nil || res.PlanComparison.Matches || len(res.PlanComparison.Mismatches) == 0 {
		t.Fatalf("replay mismatch comparison = %+v", res.PlanComparison)
	}
	if mismatch.Field == "" || !strings.Contains(err.Error(), "policy") {
		t.Fatalf("structured mismatch = %+v err=%v", mismatch, err)
	}
	if got := len(d.mustListJobs()); got != before {
		t.Fatalf("mismatched replay created a job: %d -> %d", before, got)
	}
}
