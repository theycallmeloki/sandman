package main

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"sandman/client"
)

func histReadDirSnapshot(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read dir %s: %v", dir, err)
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatalf("read %s: %v", e.Name(), err)
		}
		out[e.Name()] = string(b)
	}
	return out
}

func histJobCounts(d *daemon) map[string]int {
	out := map[string]int{}
	for _, j := range d.mustListJobs() {
		out[j.Pipeline]++
	}
	return out
}

// TestHistoricalExecutionIsolatesEgressDownstreamStatsHealthAndDedup is the
// end-to-end historical backfill egress regression using the real job
// settlement/publication path:
// a live pipeline has an output branch, stats branch, egress directory,
// dedup table, and downstream watchers configured. Historical replay and
// backfill runs must leave every live-managed side effect byte-identical
// while publishing inspectable isolated results on their own branches.
func TestHistoricalExecutionIsolatesEgressDownstreamStatsHealthAndDedup(t *testing.T) {
	d, st, _ := rpNewDaemon(t)
	if err := st.CreateRepo("src"); err != nil {
		t.Fatal(err)
	}
	c1 := ibCommit(t, st, "src", "master", map[string]string{"a.txt": "one"})
	c2 := ibCommit(t, st, "src", "master", map[string]string{"a.txt": "two"})

	egressDir := t.TempDir()
	p := client.Pipeline{
		Name: "histpipe",
		Transform: &client.Transform{
			Image: "alpine:3.21",
			Cmd:   []string{"sh", "-c", `cat "${src}/a.txt" > "${OUT}/out.txt"`},
		},
		Input:       &client.Input{Name: "src", Repo: "src", Branch: "master", Glob: "/*"},
		EnableStats: true,
		Egress:      &client.Egress{URL: "file://" + egressDir},
	}
	rpSavePipeline(t, d, p, 1)
	orig := rpTriggerAndWait(t, d, p.Name, c2)
	if orig.State != stateSuccess {
		t.Fatalf("original live job = %s (%s)", orig.State, orig.Reason)
	}
	if got, err := st.GetFile(orig.OutputCommit, "out.txt"); err != nil || string(got) != "two" {
		t.Fatalf("live output = %q, %v", got, err)
	}
	if got, err := os.ReadFile(filepath.Join(egressDir, "out.txt")); err != nil || string(got) != "two" {
		t.Fatalf("live egress output = %q, %v", got, err)
	}
	liveStatsHead := st.HeadCommit(p.Name, "stats")
	if liveStatsHead == "" {
		t.Fatal("live stats branch was not written")
	}
	// Add an unrelated sentinel to the live destination to prove historical
	// runs neither clear nor replace it.
	if err := os.WriteFile(filepath.Join(egressDir, "sentinel.txt"), []byte("keep-me"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Downstream watchers on the exact historical output branches. If
	// historical publication propagated downstream, these pipelines would
	// get jobs.
	replayBranch := replayBranchFor(orig.ID)
	for _, tc := range []struct{ name, branch string }{
		{"hist-replay-watch", replayBranch},
		{"hist-backfill-watch", "backfill"},
	} {
		ibSavePipeline(t, d, client.Pipeline{
			Name: tc.name,
			Transform: &client.Transform{
				Image: "alpine:3.21",
				Cmd:   []string{"sh", "-c", `cp "${histpipe}/out.txt" "${OUT}/down.txt"`},
			},
			Input: &client.Input{Name: "histpipe", Repo: p.Name, Branch: tc.branch, Glob: "/*"},
		})
	}

	// Drain the live job's asynchronous publication/delivery work before
	// snapshotting health; otherwise a normal pending→terminal transition
	// can look like a historical mutation.
	waitTerminalDeliveries(t, d)
	waitForJobCleanup(t, d, "live job cleanup did not finish before isolation snapshot", func() bool {
		return d.countRunningJobs() == 0
	})
	liveMasterHead := st.HeadCommit(p.Name, "master")
	liveDedupPath := d.dedupPath(p.Name)
	liveDedupBefore, err := os.ReadFile(liveDedupPath)
	if err != nil {
		t.Fatalf("read live dedup: %v", err)
	}
	egressBefore := histReadDirSnapshot(t, egressDir)
	pipelineBefore, err := d.loadPipeline(p.Name)
	if err != nil {
		t.Fatal(err)
	}
	healthBefore, err := d.healthReport(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	countsBefore := histJobCounts(d)

	// ---- replay (historical) ----
	res, err := d.replayJob(orig.ID, false)
	if err != nil {
		t.Fatalf("replay: %v", err)
	}
	if res.JobID == "" || res.SideEffects == nil || !res.SideEffects.Historical || res.SideEffects.EgressEnabled {
		t.Fatalf("replay result policy = %+v", res)
	}
	replayed := rpWaitTerminal(t, d, res.JobID)
	if replayed.State != stateSuccess {
		t.Fatalf("replay job = %s (%s)", replayed.State, replayed.Reason)
	}
	// Terminal job success is recorded before the publication helper settles
	// its suppressed delivery record; drain that asynchronous transition
	// before snapshotting health/delivery state.
	waitTerminalDeliveries(t, d)
	if got, err := st.GetFile(replayed.OutputCommit, "out.txt"); err != nil || string(got) != "two" {
		t.Fatalf("replay isolated output = %q, %v", got, err)
	}
	if _, err := st.LoadCommitByID(replayed.OutputCommit); err != nil {
		t.Fatalf("replay output commit not inspectable: %v", err)
	}
	if replayed.Manifest == nil || replayed.Manifest.SideEffects == nil || !replayed.Manifest.SideEffects.Historical {
		t.Fatalf("replay manifest missing historical policy: %+v", replayed.Manifest)
	}
	assertIsolated := func(label string) {
		t.Helper()
		if got := st.HeadCommit(p.Name, "master"); got != liveMasterHead {
			t.Fatalf("%s moved live output branch head: %s -> %s", label, liveMasterHead, got)
		}
		if got := st.HeadCommit(p.Name, "stats"); got != liveStatsHead {
			t.Fatalf("%s moved live stats branch head: %s -> %s", label, liveStatsHead, got)
		}
		liveDedupAfter, err := os.ReadFile(liveDedupPath)
		if err != nil {
			t.Fatalf("%s read live dedup: %v", label, err)
		}
		if string(liveDedupAfter) != string(liveDedupBefore) {
			t.Fatalf("%s modified live pipeline dedup table", label)
		}
		egressAfter := histReadDirSnapshot(t, egressDir)
		if !reflect.DeepEqual(egressAfter, egressBefore) {
			t.Fatalf("%s changed live egress destination:\nbefore=%v\nafter=%v", label, egressBefore, egressAfter)
		}
		pipelineAfter, err := d.loadPipeline(p.Name)
		if err != nil {
			t.Fatal(err)
		}
		if pipelineAfter.State != pipelineBefore.State || pipelineAfter.Reason != pipelineBefore.Reason {
			t.Fatalf("%s mutated pipeline state: %q/%q -> %q/%q", label,
				pipelineBefore.State, pipelineBefore.Reason, pipelineAfter.State, pipelineAfter.Reason)
		}
		healthAfter, err := d.healthReport(time.Now())
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(healthAfter.Pipelines, healthBefore.Pipelines) {
			t.Fatalf("%s changed health pipelines: %+v -> %+v", label, healthBefore.Pipelines, healthAfter.Pipelines)
		}
		if !reflect.DeepEqual(healthAfter.Queue, healthBefore.Queue) {
			t.Fatalf("%s changed health queue: %+v -> %+v", label, healthBefore.Queue, healthAfter.Queue)
		}
		if healthAfter.PendingDeliveries != healthBefore.PendingDeliveries {
			t.Fatalf("%s changed pending deliveries: %d -> %d", label, healthBefore.PendingDeliveries, healthAfter.PendingDeliveries)
		}
		countsAfter := histJobCounts(d)
		for _, watcher := range []string{"hist-replay-watch", "hist-backfill-watch"} {
			if countsAfter[watcher] != countsBefore[watcher] {
				t.Fatalf("%s triggered downstream pipeline %s: jobs %d -> %d", label, watcher, countsBefore[watcher], countsAfter[watcher])
			}
		}
		for _, other := range []string{"hist-replay-watch", "hist-backfill-watch"} {
			if countsAfter[other] != 0 {
				t.Fatalf("%s downstream watcher %s has %d job(s)", label, other, countsAfter[other])
			}
		}
	}
	assertIsolated("replay")

	// ---- backfill (historical) ----
	c := bfServer(t, d)
	bfRec, err := c.CreateBackfill(client.BackfillRequest{
		Repo: "src", Branches: []string{"master"}, From: c1.ID, To: c1.ID,
		MaxConcurrency: 1, DestinationBranch: "backfill", FailurePolicy: "continue",
	})
	if err != nil {
		t.Fatalf("create backfill: %v", err)
	}
	if bfRec.SideEffects == nil || !bfRec.SideEffects.Historical || bfRec.SideEffects.OutputBranch != "backfill" {
		t.Fatalf("backfill record policy = %+v", bfRec.SideEffects)
	}
	final := waitBackfill(t, c, bfRec.ID, nil)
	if final.State != client.BackfillStateSucceeded || len(final.Items) != 1 {
		t.Fatalf("backfill final = %+v", final)
	}
	waitTerminalDeliveries(t, d)
	if final.SideEffects == nil || !final.SideEffects.Historical {
		t.Fatalf("final backfill policy = %+v", final.SideEffects)
	}
	item := final.Items[0]
	if item.State != client.BackfillItemSuccess || item.OutputCommit == "" || item.JobID == "" {
		t.Fatalf("backfill item = %+v", item)
	}
	backfillJob, err := d.loadJobRec(item.JobID)
	if err != nil {
		t.Fatal(err)
	}
	if backfillJob.SideEffects == nil || !backfillJob.SideEffects.Historical ||
		backfillJob.BackfillID != final.ID || backfillJob.ExecutionIdentity == nil {
		t.Fatalf("backfill job policy/identity = %+v identity=%+v", backfillJob.SideEffects, backfillJob.ExecutionIdentity)
	}
	if backfillJob.Manifest == nil || backfillJob.Manifest.SideEffects == nil || !backfillJob.Manifest.SideEffects.Historical {
		t.Fatalf("backfill manifest missing policy: %+v", backfillJob.Manifest)
	}
	destHead := st.HeadCommit(p.Name, "backfill")
	if destHead == "" || destHead != item.OutputCommit {
		t.Fatalf("backfill destination head = %q, want %q", destHead, item.OutputCommit)
	}
	if got, err := st.GetFile(destHead, "out.txt"); err != nil || string(got) != "one" {
		t.Fatalf("backfill isolated output = %q, %v; want c1 content one", got, err)
	}
	assertIsolated("backfill")

	// Wait briefly to catch any asynchronous downstream spawn that could
	// follow a notification (none is expected).
	time.Sleep(100 * time.Millisecond)
	waitTerminalDeliveries(t, d)
	assertIsolated("post-backfill")
}

// TestHistoricalFailureDoesNotMutateLivePipelineState pins that a
// historical job failure path (missing output repository) records the job
// failure without marking the live pipeline failed or altering its health.
func TestHistoricalFailureDoesNotMutateLivePipelineState(t *testing.T) {
	d, _, pl, id, rj, orch := newOrchestrationFixture(t, false)
	pl.Pipeline.OutputBranch = "replay-hist"
	policy := client.HistoricalSideEffectPolicy("replay-hist")
	rec := &jobRec{
		ID: id, Pipeline: pl.Pipeline.Name, State: stateQueued, Started: now(),
		Version: 1, Transform: pl.Pipeline.Transform, Input: pl.Pipeline.Input,
		ReplayOf: "orig-hist", ReplayMode: client.ReplayModeFull, ReplayBranch: "replay-hist",
		SideEffects: &policy,
	}
	orch.inputs = stubInputPreparer{inputs: singleDatumInputs()}
	orch.outputs = &stubOutputs{
		daemonJobOutputHandler: daemonJobOutputHandler{d: d},
		startErr:               errNotFound,
	}
	orch.Run(pl, nil, id, "", rec, rj)
	failed, err := d.loadJobRec(id)
	if err != nil {
		t.Fatal(err)
	}
	if failed.State != stateFailure {
		t.Fatalf("historical job state = %q (%s), want failure", failed.State, failed.Reason)
	}
	if !strings.Contains(failed.Reason, "side-effect policy") && !strings.Contains(failed.Reason, "output") {
		// Any failure reason is fine as long as the live pipeline is not
		// mutated; output repository missing is the expected path.
		t.Logf("historical failure reason: %s", failed.Reason)
	}
	live, err := d.loadPipeline(pl.Pipeline.Name)
	if err != nil {
		t.Fatal(err)
	}
	if live.State != stateRunning || live.Reason != "" {
		t.Fatalf("historical failure mutated live pipeline: %q/%q", live.State, live.Reason)
	}
	health, err := d.healthReport(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if health.Pipelines.Failed != 0 || health.Pipelines.Crashed != 0 || len(health.Pipelines.Failing) != 0 {
		t.Fatalf("historical failure surfaced in health: %+v", health.Pipelines)
	}
}
