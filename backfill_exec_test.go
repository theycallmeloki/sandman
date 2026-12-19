package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"sandman/client"
)

// bfGateRunner blocks every datum run until released, recording start order
// and peak concurrency. It lets tests observe bounded dispatch and
// cancellation without real processes.
type bfGateRunner struct {
	mu      sync.Mutex
	active  int
	max     int
	total   int
	names   []string
	chans   map[string]chan struct{}
	release map[string]bool
}

func (r *bfGateRunner) Run(spec JobSpec) RunResult {
	ch := make(chan struct{})
	r.mu.Lock()
	if r.chans == nil {
		r.chans = map[string]chan struct{}{}
		r.release = map[string]bool{}
	}
	r.active++
	if r.active > r.max {
		r.max = r.active
	}
	r.total++
	r.names = append(r.names, spec.Name)
	r.chans[spec.Name] = ch
	r.mu.Unlock()
	<-ch
	r.mu.Lock()
	r.active--
	delete(r.chans, spec.Name)
	r.mu.Unlock()
	return RunResult{}
}

func (r *bfGateRunner) Kill(name string) error {
	r.releaseName(name)
	return nil
}

func (r *bfGateRunner) releaseName(name string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.release == nil {
		r.release = map[string]bool{}
	}
	if r.release[name] {
		return
	}
	if ch, ok := r.chans[name]; ok {
		r.release[name] = true
		close(ch)
	}
}

// releaseJob releases the datum run for jobID, matching the container name
// which is built from the job id.
func (r *bfGateRunner) releaseJob(jobID string) bool {
	r.mu.Lock()
	var target string
	for _, n := range r.names {
		if !r.release[n] && strings.Contains(n, jobID) {
			target = n
			break
		}
	}
	r.mu.Unlock()
	if target == "" {
		return false
	}
	r.releaseName(target)
	return true
}

func (r *bfGateRunner) releaseAll() {
	r.mu.Lock()
	var names []string
	for _, n := range r.names {
		if !r.release[n] {
			names = append(names, n)
		}
	}
	r.mu.Unlock()
	for _, n := range names {
		r.releaseName(n)
	}
}

func (r *bfGateRunner) snapshot() (active, max, total int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.active, r.max, r.total
}

func bfServer(t *testing.T, d *daemon) *client.Client {
	t.Helper()
	mux := http.NewServeMux()
	d.registerBackfillRoutes(mux)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return client.New(strings.TrimPrefix(srv.URL, "http://"))
}

func waitBackfill(t *testing.T, c *client.Client, id string, pred func(client.BackfillRecord) bool) client.BackfillRecord {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	var last client.BackfillRecord
	for time.Now().Before(deadline) {
		rec, err := c.GetBackfill(id)
		if err != nil {
			t.Fatalf("GetBackfill %s: %v", id, err)
		}
		last = rec
		if pred == nil {
			if rec.State == client.BackfillStateSucceeded || rec.State == client.BackfillStateFailed || rec.State == client.BackfillStateCancelled {
				return rec
			}
		} else if pred(rec) {
			return rec
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("backfill %s did not reach expected state: %+v", id, last)
	return last
}

func bfJobsForPipeline(d *daemon, pipeline string) []client.Job {
	var out []client.Job
	for _, j := range d.mustListJobs() {
		if j.Pipeline == pipeline {
			out = append(out, j)
		}
	}
	return out
}

func TestBackfillExecuteRevisionsDestinationProvenanceAndIsolation(t *testing.T) {
	d, st, _ := ibNewDaemon(t)
	if err := st.CreateRepo("src"); err != nil {
		t.Fatal(err)
	}
	c1 := ibCommit(t, st, "src", "master", map[string]string{"f.txt": "one"})
	c2 := ibCommit(t, st, "src", "master", map[string]string{"f.txt": "two"})
	c3 := ibCommit(t, st, "src", "master", map[string]string{"f.txt": "three"})
	// A pipeline that is not selected because the range starts after c1.
	ibSavePipeline(t, d, client.Pipeline{
		Name:         "proc",
		Transform:    &client.Transform{Image: "alpine"},
		Input:        &client.Input{Name: "src", Repo: "src", Branch: "master", Glob: "/*"},
		OutputBranch: "master",
	})

	c := bfServer(t, d)
	// One pipeline's items are serialized by the pipeline gate, but with
	// concurrency > 1 the gate entry order between concurrently spawned
	// items is scheduling-dependent; use concurrency 1 so this test's
	// destination-head content assertion is deterministic.
	rec, err := c.CreateBackfill(client.BackfillRequest{
		Repo:              "src",
		Branches:          []string{"master"},
		From:              c2.ID,
		To:                c3.ID,
		MaxConcurrency:    1,
		DestinationBranch: "backfill",
		FailurePolicy:     "continue",
	})
	if err != nil {
		t.Fatalf("CreateBackfill: %v", err)
	}
	if rec.ID == "" || rec.State != client.BackfillStateRunning || rec.Progress.Total != 2 {
		t.Fatalf("accepted record = %+v", rec)
	}
	final := waitBackfill(t, c, rec.ID, nil)
	if final.State != client.BackfillStateSucceeded {
		t.Fatalf("final state = %s, record %+v", final.State, final)
	}
	if final.Progress.Total != 2 || final.Progress.Success != 2 || final.Progress.Failure != 0 || final.Progress.Running != 0 || final.Progress.Pending != 0 {
		t.Fatalf("progress = %+v", final.Progress)
	}
	if len(final.Items) != 2 {
		t.Fatalf("items = %+v", final.Items)
	}
	for i, wantRev := range []string{c2.ID, c3.ID} {
		it := final.Items[i]
		if it.Pipeline != "proc" || it.Revision != wantRev || it.Branch != "master" || it.DestinationBranch != "backfill" || it.State != client.BackfillItemSuccess {
			t.Fatalf("item[%d] = %+v", i, it)
		}
		if it.JobID == "" || it.OutputCommit == "" {
			t.Fatalf("item[%d] missing job/output: %+v", i, it)
		}
		if !bfContains(it.Provenance, wantRev) {
			t.Fatalf("item[%d] provenance = %v, want revision %s", i, it.Provenance, wantRev)
		}
		jr, err := d.loadJobRec(it.JobID)
		if err != nil {
			t.Fatalf("load job %s: %v", it.JobID, err)
		}
		if !jr.Manual {
			t.Fatalf("backfill job %s must be manual (not a processing wave)", jr.ID)
		}
		if jr.InputBindingVersion != inputBindingsVersion {
			t.Fatalf("job %s binding version = %d", jr.ID, jr.InputBindingVersion)
		}
		if len(jr.InputCommits) != 1 || jr.InputCommits[0] != wantRev {
			t.Fatalf("job %s input commits = %v, want [%s]", jr.ID, jr.InputCommits, wantRev)
		}
		if len(jr.InputBindings) != 1 || jr.InputBindings[0].Commit != wantRev || jr.InputBindings[0].Branch != "master" || jr.InputBindings[0].Repo != "src" {
			t.Fatalf("job %s bindings = %+v, want immutable src/master@%s", jr.ID, jr.InputBindings, wantRev)
		}
		out, err := st.LoadCommitByID(it.OutputCommit)
		if err != nil {
			t.Fatalf("output commit %s: %v", it.OutputCommit, err)
		}
		if out.Repo != "proc" || out.Branch != "backfill" {
			t.Fatalf("output commit %s on %s@%s, want proc@backfill", out.ID, out.Repo, out.Branch)
		}
		if !bfContains(out.Provenance, wantRev) {
			t.Fatalf("output commit provenance = %v, want %s", out.Provenance, wantRev)
		}
		if !bfContains(it.Provenance, it.OutputCommit) {
			t.Fatalf("item provenance = %v, want output commit %s", it.Provenance, it.OutputCommit)
		}
	}

	// Output lands on the destination branch; the pipeline's normal output
	// branch and the source branch history are untouched.
	destHead := st.HeadCommit("proc", "backfill")
	if destHead == "" {
		t.Fatal("destination branch proc@backfill has no head")
	}
	data, err := st.GetFile(destHead, "f.txt")
	if err != nil || string(data) != "three" {
		t.Fatalf("destination head content = %q, %v; want three", data, err)
	}
	if st.HeadCommit("proc", "master") != "" {
		t.Fatal("backfill created/moved the normal pipeline output branch master")
	}
	if srcHead := st.HeadCommit("src", "master"); srcHead != c3.ID {
		t.Fatalf("source branch head moved to %s, want %s", srcHead, c3.ID)
	}
	if st.HeadCommit("src", "backfill") != "" {
		t.Fatal("backfill created a destination branch on the source repository")
	}
	if len(bfJobsForPipeline(d, "proc")) != 2 {
		t.Fatalf("jobs = %+v, want exactly 2", bfJobsForPipeline(d, "proc"))
	}
	// c1 was outside the selected range.
	for _, j := range bfJobsForPipeline(d, "proc") {
		if bfContains(j.InputCommits, c1.ID) {
			t.Fatalf("job %s unexpectedly consumed out-of-range revision %s", j.ID, c1.ID)
		}
	}
}

func TestBackfillConcurrencyBoundAndProgress(t *testing.T) {
	d, st, _ := ibNewDaemon(t)
	runner := &bfGateRunner{}
	d.runner = runner
	if err := st.CreateRepo("src"); err != nil {
		t.Fatal(err)
	}
	ibCommit(t, st, "src", "master", map[string]string{"f.txt": "one"})
	ibCommit(t, st, "src", "master", map[string]string{"f.txt": "two"})
	ibCommit(t, st, "src", "master", map[string]string{"f.txt": "three"})
	for _, name := range []string{"slow-a", "slow-b"} {
		ibSavePipeline(t, d, client.Pipeline{
			Name:         name,
			Transform:    &client.Transform{Image: "alpine", Cmd: []string{"sh", "-c", "true"}},
			Input:        &client.Input{Name: "src", Repo: "src", Branch: "master", Glob: "/*"},
			OutputBranch: "master",
		})
	}
	c := bfServer(t, d)
	rec, err := c.CreateBackfill(client.BackfillRequest{
		Repo: "src", Branches: []string{"master"}, MaxConcurrency: 2, DestinationBranch: "backfill", FailurePolicy: "continue",
	})
	if err != nil {
		t.Fatal(err)
	}
	waitBF(t, func() bool { _, _, total := runner.snapshot(); return total == 2 }, "two jobs started")
	// Wait for two jobs to be running and four pending.
	rec = waitBackfill(t, c, rec.ID, func(r client.BackfillRecord) bool {
		return r.Progress.Running == 2 && r.Progress.Pending == 4
	})
	if len(rec.Progress.RunningJobs) != 2 {
		t.Fatalf("runningJobs = %v, want 2", rec.Progress.RunningJobs)
	}
	_, maxSeen, total := runner.snapshot()
	if total != 2 || maxSeen != 2 {
		t.Fatalf("runner active=%d max=%d total=%d, want 2/2/2", func() int { a, _, _ := runner.snapshot(); return a }(), maxSeen, total)
	}
	// Give a would-be over-dispatch a chance to appear.
	time.Sleep(80 * time.Millisecond)
	_, maxSeen, total = runner.snapshot()
	if total != 2 || maxSeen > 2 {
		t.Fatalf("concurrency bound violated before release: max=%d total=%d", maxSeen, total)
	}
	// Releasing the job whose pipeline owns the next pending item lets
	// exactly the next item dispatch. Per-pipeline gates serialize jobs of
	// the same pipeline, so releasing an arbitrary job can leave the next
	// pending item queued behind its own pipeline's running job.
	nextPending := -1
	for i := range rec.Items {
		if rec.Items[i].State == client.BackfillItemPending {
			nextPending = i
			break
		}
	}
	if nextPending < 0 {
		t.Fatalf("no pending item after initial dispatch: %+v", rec.Items)
	}
	nextPipeline := rec.Items[nextPending].Pipeline
	var releaseID string
	for _, jid := range rec.Progress.RunningJobs {
		jr, err := d.loadJobRec(jid)
		if err == nil && jr.Pipeline == nextPipeline {
			releaseID = jid
			break
		}
	}
	if releaseID == "" {
		t.Fatalf("no running job for next pending pipeline %q: running=%v", nextPipeline, rec.Progress.RunningJobs)
	}
	if !runner.releaseJob(releaseID) {
		t.Fatalf("no gated runner found for job %s (names=%v)", releaseID, runner.names)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		active, max, total := runner.snapshot()
		if total == 3 {
			if max > 2 || active > 2 {
				t.Fatalf("concurrency exceeded after refill: active=%d max=%d", active, max)
			}
			break
		}
		if time.Now().After(deadline) {
			cur, getErr := c.GetBackfill(rec.ID)
			t.Fatalf("third item was not dispatched: total=%d active=%d getErr=%v record=%+v", total, active, getErr, cur)
		}
		time.Sleep(10 * time.Millisecond)
	}
	stopRelease := make(chan struct{})
	go func() {
		ticker := time.NewTicker(10 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-stopRelease:
				return
			case <-ticker.C:
				runner.releaseAll()
			}
		}
	}()
	final := waitBackfill(t, c, rec.ID, nil)
	close(stopRelease)
	if final.State != client.BackfillStateSucceeded || final.Progress.Success != 6 || final.Progress.Total != 6 {
		t.Fatalf("final = %+v", final)
	}
	_, maxSeen, total = runner.snapshot()
	if maxSeen != 2 || total != 6 {
		t.Fatalf("final runner max=%d total=%d, want 2/6", maxSeen, total)
	}
}

func TestBackfillCancellationStopsDispatchAndReportsRunning(t *testing.T) {
	d, st, _ := ibNewDaemon(t)
	runner := &bfGateRunner{}
	d.runner = runner
	if err := st.CreateRepo("src"); err != nil {
		t.Fatal(err)
	}
	ibCommit(t, st, "src", "master", map[string]string{"f.txt": "one"})
	ibCommit(t, st, "src", "master", map[string]string{"f.txt": "two"})
	ibCommit(t, st, "src", "master", map[string]string{"f.txt": "three"})
	ibSavePipeline(t, d, client.Pipeline{
		Name:         "slow",
		Transform:    &client.Transform{Image: "alpine", Cmd: []string{"sh", "-c", "true"}},
		Input:        &client.Input{Name: "src", Repo: "src", Branch: "master", Glob: "/*"},
		OutputBranch: "master",
	})
	c := bfServer(t, d)
	rec, err := c.CreateBackfill(client.BackfillRequest{
		Repo: "src", Branches: []string{"master"}, MaxConcurrency: 1, DestinationBranch: "backfill", FailurePolicy: "continue",
	})
	if err != nil {
		t.Fatal(err)
	}
	waitBF(t, func() bool { _, _, total := runner.snapshot(); return total == 1 }, "job started")
	rec = waitBackfill(t, c, rec.ID, func(r client.BackfillRecord) bool {
		return r.Progress.Running == 1 && r.Progress.Pending == 2 && len(r.Progress.RunningJobs) == 1
	})
	runningJob := rec.Progress.RunningJobs[0]
	cancelled, err := c.CancelBackfill(rec.ID)
	if err != nil {
		t.Fatalf("CancelBackfill: %v", err)
	}
	if !cancelled.CancelRequested || cancelled.State != client.BackfillStateCancelling {
		t.Fatalf("cancel response = %+v", cancelled)
	}
	if cancelled.Progress.Running != 1 || len(cancelled.Progress.RunningJobs) != 1 || cancelled.Progress.RunningJobs[0] != runningJob {
		t.Fatalf("cancel progress must report the running job: %+v", cancelled.Progress)
	}
	if cancelled.Progress.Skipped != 2 || cancelled.Progress.Pending != 0 {
		t.Fatalf("pending items should become skipped on cancel: %+v", cancelled.Progress)
	}
	// Cancellation does not kill the running job and does not dispatch new.
	time.Sleep(80 * time.Millisecond)
	if _, _, total := runner.snapshot(); total != 1 {
		t.Fatalf("dispatch continued after cancel: total=%d", total)
	}
	rec = waitBackfill(t, c, rec.ID, func(r client.BackfillRecord) bool { return r.State == client.BackfillStateCancelling })
	if rec.Progress.Running != 1 {
		t.Fatalf("running job reported while still running: %+v", rec.Progress)
	}
	runner.releaseAll()
	final := waitBackfill(t, c, rec.ID, nil)
	if final.State != client.BackfillStateCancelled {
		t.Fatalf("final state = %s, want cancelled", final.State)
	}
	if final.Progress.Success != 1 || final.Progress.Skipped != 2 || final.Progress.Running != 0 || final.Progress.Total != 3 {
		t.Fatalf("final progress = %+v", final.Progress)
	}
	if len(bfJobsForPipeline(d, "slow")) != 1 {
		t.Fatalf("cancelled backfill created %d jobs, want 1", len(bfJobsForPipeline(d, "slow")))
	}
}

func TestBackfillFailurePolicies(t *testing.T) {
	setup := func(t *testing.T, policy string, maxConc int) (*daemon, *client.Client, client.BackfillRecord) {
		t.Helper()
		d, st, _ := ibNewDaemon(t)
		if err := st.CreateRepo("src"); err != nil {
			t.Fatal(err)
		}
		ibCommit(t, st, "src", "master", map[string]string{"f.txt": "one"})
		ibCommit(t, st, "src", "master", map[string]string{"f.txt": "two"})
		ibSavePipeline(t, d, client.Pipeline{
			Name:         "a-bad",
			Transform:    &client.Transform{Image: "alpine", Cmd: []string{"sh", "-c", "exit 1"}},
			Input:        &client.Input{Name: "src", Repo: "src", Branch: "master", Glob: "/*"},
			OutputBranch: "master",
		})
		ibSavePipeline(t, d, client.Pipeline{
			Name:         "z-good",
			Transform:    &client.Transform{Image: "alpine"},
			Input:        &client.Input{Name: "src", Repo: "src", Branch: "master", Glob: "/*"},
			OutputBranch: "master",
		})
		c := bfServer(t, d)
		rec, err := c.CreateBackfill(client.BackfillRequest{
			Repo: "src", Branches: []string{"master"}, MaxConcurrency: maxConc, DestinationBranch: "backfill", FailurePolicy: policy,
		})
		if err != nil {
			t.Fatal(err)
		}
		return d, c, rec
	}

	t.Run("continue", func(t *testing.T) {
		d, c, rec := setup(t, "continue", 2)
		final := waitBackfill(t, c, rec.ID, nil)
		if final.State != client.BackfillStateFailed {
			t.Fatalf("state = %s, want failed", final.State)
		}
		if final.Progress.Total != 4 || final.Progress.Failure != 2 || final.Progress.Success != 2 || final.Progress.Skipped != 0 {
			t.Fatalf("progress = %+v", final.Progress)
		}
		if len(bfJobsForPipeline(d, "a-bad")) != 2 || len(bfJobsForPipeline(d, "z-good")) != 2 {
			t.Fatalf("jobs bad=%d good=%d, want 2/2", len(bfJobsForPipeline(d, "a-bad")), len(bfJobsForPipeline(d, "z-good")))
		}
		if got := len(bfJobsForPipeline(d, "z-good")); got != 2 {
			t.Fatalf("failed revisions blocked unrelated good work: good jobs=%d", got)
		}
	})

	t.Run("stop", func(t *testing.T) {
		d, c, rec := setup(t, "stop", 1)
		final := waitBackfill(t, c, rec.ID, nil)
		if final.State != client.BackfillStateFailed {
			t.Fatalf("state = %s, want failed", final.State)
		}
		if final.Progress.Total != 4 || final.Progress.Failure != 1 || final.Progress.Skipped != 3 || final.Progress.Success != 0 {
			t.Fatalf("progress = %+v", final.Progress)
		}
		if len(bfJobsForPipeline(d, "a-bad")) != 1 || len(bfJobsForPipeline(d, "z-good")) != 0 {
			t.Fatalf("stop policy dispatched past failure: bad=%d good=%d", len(bfJobsForPipeline(d, "a-bad")), len(bfJobsForPipeline(d, "z-good")))
		}
	})
}

func TestBackfillRestartResumesWithoutDuplicateWork(t *testing.T) {
	d1, st, _ := ibNewDaemon(t)
	if err := st.CreateRepo("src"); err != nil {
		t.Fatal(err)
	}
	c1 := ibCommit(t, st, "src", "master", map[string]string{"f.txt": "one"})
	c2 := ibCommit(t, st, "src", "master", map[string]string{"f.txt": "two"})
	ibSavePipeline(t, d1, client.Pipeline{
		Name:         "proc",
		Transform:    &client.Transform{Image: "alpine"},
		Input:        &client.Input{Name: "src", Repo: "src", Branch: "master", Glob: "/*"},
		OutputBranch: "master",
	})
	c := bfServer(t, d1)
	first, err := c.CreateBackfill(client.BackfillRequest{
		Repo: "src", Branches: []string{"master"}, From: c1.ID, To: c1.ID, MaxConcurrency: 1, DestinationBranch: "backfill", FailurePolicy: "continue",
	})
	if err != nil {
		t.Fatal(err)
	}
	first = waitBackfill(t, c, first.ID, nil)
	if first.State != client.BackfillStateSucceeded || len(first.Items) != 1 {
		t.Fatalf("first backfill = %+v", first)
	}
	firstJob := first.Items[0].JobID
	firstOutput := first.Items[0].OutputCommit

	// Simulate a crash after item 0 completed and before item 1 was ever
	// dispatched: the durable record still has item 1 pending and the
	// record says running.
	resumed := first
	resumed.State = client.BackfillStateRunning
	resumed.FinishedAt = ""
	resumed.Items = append(append([]client.BackfillItem(nil), first.Items...), client.BackfillItem{
		Pipeline: "proc", Revision: c2.ID, Branch: "master", DestinationBranch: "backfill",
		State: client.BackfillItemPending, Provenance: []string{c2.ID},
	})
	if err := d1.saveBackfill(&resumed); err != nil {
		t.Fatalf("seed crash record: %v", err)
	}

	d2 := &daemon{state: d1.state, name: d1.name, store: st, runner: &processRunner{}, running: map[string]*runningJob{}}
	d2.resumeBackfills()
	c2Client := bfServer(t, d2)
	final := waitBackfill(t, c2Client, resumed.ID, nil)
	if final.State != client.BackfillStateSucceeded || final.Progress.Success != 2 {
		t.Fatalf("resumed final = %+v", final)
	}
	if final.Items[0].JobID != firstJob || final.Items[0].OutputCommit != firstOutput {
		t.Fatalf("resume duplicated/rewrote completed item 0: %+v", final.Items[0])
	}
	if final.Items[1].State != client.BackfillItemSuccess || final.Items[1].JobID == "" || final.Items[1].JobID == firstJob {
		t.Fatalf("resumed item 1 = %+v", final.Items[1])
	}
	if got := len(bfJobsForPipeline(d2, "proc")); got != 2 {
		t.Fatalf("jobs after resume = %d, want 2 (no duplicate)", got)
	}
	// A second resume of a terminal record creates nothing.
	d2.resumeBackfills()
	time.Sleep(50 * time.Millisecond)
	if got := len(bfJobsForPipeline(d2, "proc")); got != 2 {
		t.Fatalf("re-resume created duplicate work: jobs=%d", got)
	}

	// A dispatching item whose job record was not yet written reuses its
	// durable job id on resume (no duplicate job identity).
	reuseID := "bf-reuse-job-1"
	rec2 := client.BackfillRecord{
		SchemaVersion:  client.BackfillSchemaVersion,
		ID:             "bf-reuse-1",
		State:          client.BackfillStateRunning,
		Repo:           "src",
		Branches:       []string{"master"},
		MaxConcurrency: 1, DestinationBranch: "backfill", FailurePolicy: "continue",
		CreatedAt: now(), StartedAt: now(),
		Items: []client.BackfillItem{{
			Pipeline: "proc", Revision: c2.ID, Branch: "master", DestinationBranch: "backfill",
			State: client.BackfillItemDispatching, JobID: reuseID, Provenance: []string{c2.ID},
		}},
		Warnings: []string{},
	}
	if err := d2.saveBackfill(&rec2); err != nil {
		t.Fatalf("seed dispatching record: %v", err)
	}
	d2.resumeBackfills()
	reused := waitBackfill(t, c2Client, rec2.ID, nil)
	if reused.State != client.BackfillStateSucceeded || reused.Items[0].JobID != reuseID {
		t.Fatalf("reused record = %+v", reused)
	}
	if _, err := d2.loadJobRec(reuseID); err != nil {
		t.Fatalf("reused job id %s was not created: %v", reuseID, err)
	}
	if got := len(bfJobsForPipeline(d2, "proc")); got != 3 {
		t.Fatalf("jobs after dispatching resume = %d, want 3", got)
	}
}

func TestBackfillPersistenceErrorsAndDestinationConflict(t *testing.T) {
	d, st, _ := ibNewDaemon(t)
	if err := st.CreateRepo("src"); err != nil {
		t.Fatal(err)
	}
	ibCommit(t, st, "src", "master", map[string]string{"f.txt": "one"})
	ibSavePipeline(t, d, client.Pipeline{
		Name:         "proc",
		Transform:    &client.Transform{Image: "alpine"},
		Input:        &client.Input{Name: "src", Repo: "src", Branch: "master", Glob: "/*"},
		OutputBranch: "master",
	})
	// Destination equal to the normal pipeline output branch is refused.
	if _, err := d.startBackfill(client.BackfillRequest{
		Repo: "src", Branches: []string{"master"}, MaxConcurrency: 1, DestinationBranch: "master", FailurePolicy: "continue",
	}); err == nil || !strings.Contains(err.Error(), "conflicts with pipeline") {
		t.Fatalf("destination conflict error = %v", err)
	}
	if _, err := d.inspectBackfill("missing"); err == nil {
		t.Fatal("inspect missing backfill succeeded")
	}
	if _, err := d.cancelBackfill("missing"); err == nil {
		t.Fatal("cancel missing backfill succeeded")
	}
	// Obstruct the durable backfill store: acceptance must propagate the
	// persistence error instead of reporting an accepted request.
	bfDir := filepath.Join(d.state, "backfills")
	if err := os.WriteFile(bfDir, []byte("not a directory"), 0o644); err != nil {
		t.Fatalf("obstruct backfill dir: %v", err)
	}
	if _, err := d.startBackfill(client.BackfillRequest{
		Repo: "src", Branches: []string{"master"}, MaxConcurrency: 1, DestinationBranch: "backfill", FailurePolicy: "continue",
	}); err == nil {
		t.Fatal("startBackfill succeeded over obstructed backfill store")
	}
}

func TestBackfillRecordJSONContract(t *testing.T) {
	d, st, _ := ibNewDaemon(t)
	if err := st.CreateRepo("src"); err != nil {
		t.Fatal(err)
	}
	ibCommit(t, st, "src", "master", map[string]string{"f.txt": "one"})
	ibSavePipeline(t, d, client.Pipeline{
		Name:         "proc",
		Transform:    &client.Transform{Image: "alpine"},
		Input:        &client.Input{Name: "src", Repo: "src", Branch: "master", Glob: "/*"},
		OutputBranch: "master",
	})
	rec, err := d.startBackfill(client.BackfillRequest{
		Repo: "src", Branches: []string{"master"}, MaxConcurrency: 1, DestinationBranch: "backfill", FailurePolicy: "continue",
	})
	if err != nil {
		t.Fatal(err)
	}
	// Wait through the root API helper.
	c := bfServer(t, d)
	final := waitBackfill(t, c, rec.ID, nil)
	b, err := json.Marshal(final)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"schemaVersion", "id", "state", "repo", "branches", "from", "to", "failedOnly", "maxConcurrency", "downstreamPolicy", "destinationBranch", "failurePolicy", "createdAt", "cancelRequested", "items", "progress", "warnings"} {
		if _, ok := doc[field]; !ok {
			t.Errorf("record JSON missing %q: %s", field, b)
		}
	}
	if string(doc["items"]) == "null" || string(doc["warnings"]) == "null" || string(doc["branches"]) == "null" {
		t.Fatalf("empty collections must be [] not null: %s", b)
	}
	var progress map[string]json.RawMessage
	if err := json.Unmarshal(doc["progress"], &progress); err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"total", "pending", "running", "success", "failure", "killed", "skipped", "runningJobs"} {
		if _, ok := progress[field]; !ok {
			t.Errorf("progress JSON missing %q: %s", field, doc["progress"])
		}
	}
	if string(progress["runningJobs"]) == "null" {
		t.Fatalf("runningJobs must be [] not null: %s", doc["progress"])
	}
}

func waitBF(t *testing.T, pred func() bool, what string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if pred() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func bfContains(xs []string, want string) bool {
	for _, x := range xs {
		if x == want {
			return true
		}
	}
	return false
}
