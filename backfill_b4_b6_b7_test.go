package main

import (
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"sandman/client"
	"sandman/internal/backfill"
	"sandman/internal/execution"
)

// ---- helpers ----

func bfCreatePipe(t *testing.T, d *daemon, p client.Pipeline) {
	t.Helper()
	if p.Transform == nil {
		p.Transform = &client.Transform{Image: "alpine"}
	}
	if err := d.createPipeline(p); err != nil {
		t.Fatalf("create pipeline %s: %v", p.Name, err)
	}
}

func bfSeedHistoricalJob(t *testing.T, d *daemon, pipeline string, commits map[string]client.Commit) *jobRec {
	t.Helper()
	pl, err := d.loadPipeline(pipeline)
	if err != nil {
		t.Fatalf("load pipeline %s: %v", pipeline, err)
	}
	leaves := execution.InputLeaves(pl.Pipeline.Input)
	heads := make([]client.Commit, len(leaves))
	for i, l := range leaves {
		key := l.Input.Repo + "@" + client.InputBranch(l.Input)
		cm, ok := commits[key]
		if !ok {
			t.Fatalf("missing historical commit for leaf %s (%s)", l.Key, key)
		}
		heads[i] = client.Commit{ID: cm.ID, Repo: l.Input.Repo, Branch: client.InputBranch(l.Input)}
	}
	id := newJobID(d.name)
	jr := newJobRec(*pl, heads, id)
	jr.Manual = true
	if err := d.saveJob(jr); err != nil {
		t.Fatalf("save historical job: %v", err)
	}
	d.spawnJob(pl, heads, "", id, jr)
	done := ibWaitTerminal(t, d, id)
	if done.State != stateSuccess {
		t.Fatalf("historical job %s = %s (%s), want success", done.ID, done.State, done.Reason)
	}
	return done
}

func bfItemBindings(t *testing.T, bs []client.BackfillInputBinding) map[string]client.BackfillInputBinding {
	t.Helper()
	out := map[string]client.BackfillInputBinding{}
	for _, b := range bs {
		out[b.Key] = b
	}
	return out
}

func bfWaitRecords(d *daemon) []*client.BackfillRecord {
	recs, err := d.listBackfills()
	if err != nil {
		return nil
	}
	out := make([]*client.BackfillRecord, 0, len(recs))
	for i := range recs {
		out = append(out, &recs[i])
	}
	return out
}

// ---- B4: multi-input historical input pairing ----

func TestBackfillMultiInputOriginalCrossProcessesExpectedDatums(t *testing.T) {
	d, st, _ := ibNewDaemon(t)
	for _, repo := range []string{"src", "side"} {
		if err := st.CreateRepo(repo); err != nil {
			t.Fatal(err)
		}
	}
	bfCreatePipe(t, d, client.Pipeline{
		Name:      "cross-pipe",
		Transform: &client.Transform{Image: "alpine"},
		Input: &client.Input{Cross: []client.Input{
			{Name: "src", Repo: "src", Branch: "master", Glob: "/*"},
			{Name: "side", Repo: "side", Branch: "master", Glob: "/*"},
		}},
		OutputBranch: "master",
	})
	c1 := ibCommit(t, st, "src", "master", map[string]string{"a1.txt": "A1", "a2.txt": "A2"})
	s1 := ibCommit(t, st, "side", "master", map[string]string{"b1.txt": "B1", "b2.txt": "B2"})
	hist := bfSeedHistoricalJob(t, d, "cross-pipe", map[string]client.Commit{"src@master": c1, "side@master": s1})
	if len(hist.InputBindings) != 2 {
		t.Fatalf("historical bindings = %+v", hist.InputBindings)
	}

	rec, err := d.startBackfill(client.BackfillRequest{
		Repo: "src", Branches: []string{"master"}, From: c1.ID, To: c1.ID,
		MaxConcurrency: 1, DestinationBranch: "backfill", FailurePolicy: "continue",
	})
	if err != nil {
		t.Fatalf("startBackfill: %v", err)
	}
	if rec.SchemaVersion != client.BackfillSchemaVersion || rec.InputPolicy != client.BackfillInputPolicyOriginal {
		t.Fatalf("accepted record header = schema %d policy %q", rec.SchemaVersion, rec.InputPolicy)
	}
	if len(rec.Items) != 1 || len(rec.Items[0].InputBindings) != 2 || rec.Items[0].FrozenPipeline == nil {
		t.Fatalf("accepted item not frozen with complete bindings: %+v", rec.Items)
	}
	byKey := bfItemBindings(t, rec.Items[0].InputBindings)
	if byKey["src"].Commit != c1.ID || byKey["side"].Commit != s1.ID {
		t.Fatalf("frozen bindings = %+v, want src=%s side=%s", byKey, c1.ID, s1.ID)
	}

	c := bfServer(t, d)
	final := waitBackfill(t, c, rec.ID, nil)
	if final.State != client.BackfillStateSucceeded || final.Progress.Success != 1 {
		t.Fatalf("final = %+v", final)
	}
	it := final.Items[0]
	jr, err := d.loadJobRec(it.JobID)
	if err != nil {
		t.Fatal(err)
	}
	if jr.State != stateSuccess || jr.Processed != 4 {
		t.Fatalf("cross backfill job = %s processed=%d failed=%d, want success/4", jr.State, jr.Processed, jr.Failed)
	}
	if !bfContains(jr.InputCommits, c1.ID) || !bfContains(jr.InputCommits, s1.ID) {
		t.Fatalf("job input commits = %v, want both historical sides", jr.InputCommits)
	}
	if len(jr.InputBindings) != 2 || jr.InputBindings[0].Commit != c1.ID || jr.InputBindings[1].Commit != s1.ID {
		t.Fatalf("job bindings = %+v", jr.InputBindings)
	}
	if it.OutputCommit == "" {
		t.Fatal("cross backfill produced no output commit")
	}
}

func TestBackfillMultiInputExplicitJoinAndZeroDatumRejection(t *testing.T) {
	d, st, _ := ibNewDaemon(t)
	for _, repo := range []string{"src", "side"} {
		if err := st.CreateRepo(repo); err != nil {
			t.Fatal(err)
		}
	}
	bfCreatePipe(t, d, client.Pipeline{
		Name:      "join-pipe",
		Transform: &client.Transform{Image: "alpine"},
		Input: &client.Input{Join: []client.Input{
			{Name: "a", Repo: "src", Branch: "master", Glob: "/(*)", JoinOn: "$1"},
			{Name: "b", Repo: "side", Branch: "master", Glob: "/(*)", JoinOn: "$1"},
		}},
		OutputBranch: "master",
	})
	c1 := ibCommit(t, st, "src", "master", map[string]string{"k1": "1", "k2": "2", "k3": "3"})
	s1 := ibCommit(t, st, "side", "master", map[string]string{"k2": "2", "k3": "3", "k4": "4"})

	// Explicit policy requires the caller to supply the non-selected side;
	// a missing side is rejected at acceptance before any job or record.
	if _, err := d.startBackfill(client.BackfillRequest{
		Repo: "src", Branches: []string{"master"}, From: c1.ID, To: c1.ID,
		MaxConcurrency: 1, DestinationBranch: "backfill", FailurePolicy: "continue",
		InputPolicy: client.BackfillInputPolicyExplicit,
	}); err == nil || !strings.Contains(err.Error(), "complete historical input pairing") && !strings.Contains(err.Error(), "explicit input policy") {
		t.Fatalf("missing explicit side error = %v", err)
	}
	if got := len(bfWaitRecords(d)); got != 0 {
		t.Fatalf("rejected backfill persisted %d record(s)", got)
	}
	if jobs := d.mustListJobs(); len(jobs) != 0 {
		t.Fatalf("rejected backfill created jobs: %+v", jobs)
	}

	// Original policy with no historical job rejects explicitly too.
	if _, err := d.startBackfill(client.BackfillRequest{
		Repo: "src", Branches: []string{"master"}, From: c1.ID, To: c1.ID,
		MaxConcurrency: 1, DestinationBranch: "backfill", FailurePolicy: "continue",
	}); err == nil || !strings.Contains(err.Error(), "no historical job") {
		t.Fatalf("original no-history error = %v", err)
	}

	rec, err := d.startBackfill(client.BackfillRequest{
		Repo: "src", Branches: []string{"master"}, From: c1.ID, To: c1.ID,
		MaxConcurrency: 1, DestinationBranch: "backfill", FailurePolicy: "continue",
		InputPolicy:   client.BackfillInputPolicyExplicit,
		InputBindings: []client.BackfillInputBinding{{Repo: "side", Branch: "master", Commit: s1.ID}},
	})
	if err != nil {
		t.Fatalf("explicit join startBackfill: %v", err)
	}
	if rec.InputPolicy != client.BackfillInputPolicyExplicit {
		t.Fatalf("record input policy = %q", rec.InputPolicy)
	}
	byKey := bfItemBindings(t, rec.Items[0].InputBindings)
	if byKey["a"].Commit != c1.ID || byKey["a"].Source != "selected" || byKey["b"].Commit != s1.ID || byKey["b"].Source != "explicit" {
		t.Fatalf("explicit join bindings = %+v", byKey)
	}
	c := bfServer(t, d)
	final := waitBackfill(t, c, rec.ID, nil)
	if final.State != client.BackfillStateSucceeded || final.Progress.Success != 1 {
		t.Fatalf("explicit join final = %+v", final)
	}
	jr, err := d.loadJobRec(final.Items[0].JobID)
	if err != nil {
		t.Fatal(err)
	}
	if jr.State != stateSuccess || jr.Processed != 2 {
		t.Fatalf("join job = %s processed=%d, want success/2 matching keys", jr.State, jr.Processed)
	}
}

func TestBackfillMultiInputOriginalUnionAndNestedInputs(t *testing.T) {
	t.Run("union same repository branches", func(t *testing.T) {
		d, st, _ := ibNewDaemon(t)
		if err := st.CreateRepo("src"); err != nil {
			t.Fatal(err)
		}
		bfCreatePipe(t, d, client.Pipeline{
			Name:      "union-pipe",
			Transform: &client.Transform{Image: "alpine"},
			Input: &client.Input{Name: "u", Union: []client.Input{
				{Name: "m", Repo: "src", Branch: "master", Glob: "/*"},
				{Name: "o", Repo: "src", Branch: "other", Glob: "/*"},
			}},
			OutputBranch: "master",
		})
		c1 := ibCommit(t, st, "src", "master", map[string]string{"m.txt": "M"})
		if err := st.SetHead("src", "other", c1.ID); err != nil {
			t.Fatal(err)
		}
		o1 := ibCommit(t, st, "src", "other", map[string]string{"o.txt": "O"})
		hist := bfSeedHistoricalJob(t, d, "union-pipe", map[string]client.Commit{"src@master": c1, "src@other": o1})
		if len(hist.InputBindings) != 2 {
			t.Fatalf("historical union bindings = %+v", hist.InputBindings)
		}
		rec, err := d.startBackfill(client.BackfillRequest{
			Repo: "src", Branches: []string{"master"}, From: c1.ID, To: c1.ID,
			MaxConcurrency: 1, DestinationBranch: "backfill", FailurePolicy: "continue",
		})
		if err != nil {
			t.Fatalf("union startBackfill: %v", err)
		}
		byKey := bfItemBindings(t, rec.Items[0].InputBindings)
		if byKey["m@master"].Commit != c1.ID || byKey["o@other"].Commit != o1.ID {
			t.Fatalf("union frozen bindings = %+v", byKey)
		}
		c := bfServer(t, d)
		final := waitBackfill(t, c, rec.ID, nil)
		if final.State != client.BackfillStateSucceeded {
			t.Fatalf("union final = %+v", final)
		}
		jr, err := d.loadJobRec(final.Items[0].JobID)
		if err != nil {
			t.Fatal(err)
		}
		if jr.State != stateSuccess || jr.Processed != 2 {
			t.Fatalf("union job = %s processed=%d, want success/2 paths", jr.State, jr.Processed)
		}
	})

	t.Run("nested cross union with explicit side", func(t *testing.T) {
		d, st, _ := ibNewDaemon(t)
		for _, repo := range []string{"src", "side"} {
			if err := st.CreateRepo(repo); err != nil {
				t.Fatal(err)
			}
		}
		input := &client.Input{Cross: []client.Input{
			{Name: "u", Union: []client.Input{
				{Name: "m", Repo: "src", Branch: "master", Glob: "/*"},
				{Name: "o", Repo: "src", Branch: "other", Glob: "/*"},
			}},
			{Name: "s", Repo: "side", Branch: "master", Glob: "/*"},
		}}
		bfCreatePipe(t, d, client.Pipeline{
			Name: "nested-union-pipe", Transform: &client.Transform{Image: "alpine"},
			Input: input, OutputBranch: "master",
		})
		c1 := ibCommit(t, st, "src", "master", map[string]string{"m.txt": "M"})
		if err := st.SetHead("src", "other", c1.ID); err != nil {
			t.Fatal(err)
		}
		o1 := ibCommit(t, st, "src", "other", map[string]string{"o.txt": "O"})
		s1 := ibCommit(t, st, "side", "master", map[string]string{"s.txt": "S"})
		bfSeedHistoricalJob(t, d, "nested-union-pipe", map[string]client.Commit{"src@master": c1, "src@other": o1, "side@master": s1})
		rec, err := d.startBackfill(client.BackfillRequest{
			Repo: "src", Branches: []string{"master"}, From: c1.ID, To: c1.ID,
			MaxConcurrency: 1, DestinationBranch: "backfill", FailurePolicy: "continue",
			InputPolicy: client.BackfillInputPolicyExplicit,
			InputBindings: []client.BackfillInputBinding{
				{Repo: "src", Branch: "other", Commit: o1.ID},
				{Repo: "side", Branch: "master", Commit: s1.ID},
			},
		})
		if err != nil {
			t.Fatalf("nested startBackfill: %v", err)
		}
		if len(rec.Items[0].InputBindings) != 3 {
			t.Fatalf("nested bindings = %+v, want 3 leaves", rec.Items[0].InputBindings)
		}
		c := bfServer(t, d)
		final := waitBackfill(t, c, rec.ID, nil)
		if final.State != client.BackfillStateSucceeded {
			t.Fatalf("nested final = %+v", final)
		}
		jr, err := d.loadJobRec(final.Items[0].JobID)
		if err != nil {
			t.Fatal(err)
		}
		if jr.State != stateSuccess || jr.Processed != 2 {
			t.Fatalf("nested job = %s processed=%d, want success/2", jr.State, jr.Processed)
		}
	})
}

// ---- B6: cancellation/restart reconciliation progress ----

func TestBackfillCancellingDispatchingWithoutDurableJobConvergesAcrossRestarts(t *testing.T) {
	d, st, _ := ibNewDaemon(t)
	if err := st.CreateRepo("src"); err != nil {
		t.Fatal(err)
	}
	c1 := ibCommit(t, st, "src", "master", map[string]string{"f.txt": "1"})
	rec := client.BackfillRecord{
		SchemaVersion: client.BackfillSchemaVersion, ID: "bf-crash-cancel",
		State: client.BackfillStateRunning, Repo: "src", Branches: []string{"master"},
		MaxConcurrency: 1, DestinationBranch: "backfill", FailurePolicy: "continue", InputPolicy: "original",
		CreatedAt: now(), StartedAt: now(),
		Items: []client.BackfillItem{
			{
				Pipeline: "proc", Revision: c1.ID, Branch: "master", DestinationBranch: "backfill",
				State: client.BackfillItemDispatching, JobID: "bf-ghost-job", Provenance: []string{c1.ID},
			},
			{
				Pipeline: "proc", Revision: c1.ID, Branch: "master", DestinationBranch: "backfill",
				State: client.BackfillItemPending, Provenance: []string{c1.ID},
			},
		},
		Warnings: []string{},
	}
	if err := d.saveBackfill(&rec); err != nil {
		t.Fatal(err)
	}
	cancelled, err := d.cancelBackfill(rec.ID)
	if err != nil {
		t.Fatalf("cancelBackfill: %v", err)
	}
	if cancelled.State != client.BackfillStateCancelled || cancelled.Progress.Running != 0 ||
		cancelled.Progress.Pending != 0 || cancelled.Progress.Skipped != 2 {
		t.Fatalf("cancel did not converge: %+v", cancelled)
	}
	if _, err := d.loadJobRec("bf-ghost-job"); !os.IsNotExist(err) {
		t.Fatalf("ghost job record unexpectedly exists: %v", err)
	}
	// Three restart/reconcile cycles remain terminal and never dispatch or
	// create a durable job for the cancelled dispatching item.
	for i := 0; i < 3; i++ {
		d2 := &daemon{state: d.state, name: d.name, store: st, runner: &processRunner{}, running: map[string]*runningJob{}}
		d2.resumeBackfills()
		got, err := d2.inspectBackfill(rec.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got.State != client.BackfillStateCancelled || got.Progress.Running != 0 || got.Progress.Skipped != 2 {
			t.Fatalf("restart %d record = %+v", i, got)
		}
		if _, err := d2.loadJobRec("bf-ghost-job"); !os.IsNotExist(err) {
			t.Fatalf("restart %d created ghost job: %v", i, err)
		}
		if jobs := d2.mustListJobs(); len(jobs) != 0 {
			t.Fatalf("restart %d created duplicate jobs: %+v", i, jobs)
		}
	}
}

func TestBackfillCancelWaitsForRunningJobAndSkipsMissingDurableJob(t *testing.T) {
	d1, st, _ := ibNewDaemon(t)
	if err := st.CreateRepo("src"); err != nil {
		t.Fatal(err)
	}
	bfCreatePipe(t, d1, client.Pipeline{
		Name: "proc", Transform: &client.Transform{Image: "alpine", Cmd: []string{"sh", "-c", "true"}},
		Input: &client.Input{Name: "src", Repo: "src", Branch: "master", Glob: "/*"}, OutputBranch: "master",
	})
	c1 := ibCommit(t, st, "src", "master", map[string]string{"f.txt": "1"})
	runner := &bfGateRunner{}
	d1.runner = runner
	pl, err := d1.loadPipeline("proc")
	if err != nil {
		t.Fatal(err)
	}
	heads := []client.Commit{{ID: c1.ID, Repo: "src", Branch: "master"}}
	liveID := "bf-live-job"
	jr := newJobRec(*pl, heads, liveID)
	jr.Manual = true
	if err := d1.saveJob(jr); err != nil {
		t.Fatal(err)
	}
	d1.spawnJob(pl, heads, "", liveID, jr)
	waitBF(t, func() bool { _, _, total := runner.snapshot(); return total == 1 }, "live job started")

	rec := client.BackfillRecord{
		SchemaVersion: client.BackfillSchemaVersion, ID: "bf-cancel-wait",
		State: client.BackfillStateCancelling, CancelRequested: true,
		Repo: "src", Branches: []string{"master"}, MaxConcurrency: 1,
		DestinationBranch: "backfill", FailurePolicy: "continue", InputPolicy: "original",
		CreatedAt: now(), StartedAt: now(),
		Items: []client.BackfillItem{
			{
				Pipeline: "proc", Revision: c1.ID, Branch: "master", DestinationBranch: "backfill",
				State: client.BackfillItemDispatching, JobID: "bf-missing-job", Provenance: []string{c1.ID},
			},
			{
				Pipeline: "proc", Revision: c1.ID, Branch: "master", DestinationBranch: "backfill",
				State: client.BackfillItemDispatching, JobID: liveID, Provenance: []string{c1.ID},
			},
		},
		Warnings: []string{},
	}
	if err := d1.saveBackfill(&rec); err != nil {
		t.Fatal(err)
	}
	d2 := &daemon{state: d1.state, name: d1.name, store: st, runner: &processRunner{}, running: map[string]*runningJob{}}
	d2.resumeBackfills()
	c2 := bfServer(t, d2)
	mid := waitBackfill(t, c2, rec.ID, func(r client.BackfillRecord) bool {
		return r.Items[0].State == client.BackfillItemSkipped && r.Items[1].State == client.BackfillItemRunning
	})
	if mid.State != client.BackfillStateCancelling || mid.Progress.Running != 1 || len(mid.Progress.RunningJobs) != 1 || mid.Progress.RunningJobs[0] != liveID {
		t.Fatalf("mid-cancel record = %+v", mid)
	}
	// Reconcile is idempotent while the durable job is still running.
	for i := 0; i < 2; i++ {
		if err := d2.reconcileBackfillItems(rec.ID); err != nil {
			t.Fatalf("reconcile %d: %v", i, err)
		}
	}
	still := waitBackfill(t, c2, rec.ID, func(r client.BackfillRecord) bool { return r.State == client.BackfillStateCancelling })
	if still.Items[0].State != client.BackfillItemSkipped || still.Items[1].State != client.BackfillItemRunning {
		t.Fatalf("reconcile rewrote states: %+v", still.Items)
	}
	runner.releaseAll()
	final := waitBackfill(t, c2, rec.ID, nil)
	if final.State != client.BackfillStateCancelled || final.Progress.Running != 0 ||
		final.Progress.Success != 1 || final.Progress.Skipped != 1 {
		t.Fatalf("final record = %+v", final)
	}
	if _, err := d2.loadJobRec("bf-missing-job"); !os.IsNotExist(err) {
		t.Fatalf("missing-item job was unexpectedly created: %v", err)
	}
	if jobs := bfJobsForPipeline(d2, "proc"); len(jobs) != 1 {
		t.Fatalf("jobs = %+v, want only the live job", jobs)
	}
	for i := 0; i < 3; i++ {
		d3 := &daemon{state: d1.state, name: d1.name, store: st, runner: &processRunner{}, running: map[string]*runningJob{}}
		d3.resumeBackfills()
		got, err := d3.inspectBackfill(rec.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got.State != client.BackfillStateCancelled || got.Progress.Running != 0 {
			t.Fatalf("restart %d = %+v", i, got)
		}
		if jobs := bfJobsForPipeline(d3, "proc"); len(jobs) != 1 {
			t.Fatalf("restart %d duplicated jobs: %+v", i, jobs)
		}
	}
}

func TestBackfillNonterminalItemStatesProgressInvariant(t *testing.T) {
	t.Run("running item with missing job fails and terminates", func(t *testing.T) {
		d, st, _ := ibNewDaemon(t)
		if err := st.CreateRepo("src"); err != nil {
			t.Fatal(err)
		}
		c1 := ibCommit(t, st, "src", "master", map[string]string{"f.txt": "1"})
		rec := client.BackfillRecord{
			SchemaVersion: client.BackfillSchemaVersion, ID: "bf-running-missing",
			State: client.BackfillStateRunning, Repo: "src", Branches: []string{"master"},
			MaxConcurrency: 1, DestinationBranch: "backfill", FailurePolicy: "continue", InputPolicy: "original",
			CreatedAt: now(), StartedAt: now(),
			Items: []client.BackfillItem{{
				Pipeline: "proc", Revision: c1.ID, Branch: "master", DestinationBranch: "backfill",
				State: client.BackfillItemRunning, JobID: "bf-no-such-job", Provenance: []string{c1.ID},
			}},
			Warnings: []string{},
		}
		if err := d.saveBackfill(&rec); err != nil {
			t.Fatal(err)
		}
		d2 := &daemon{state: d.state, name: d.name, store: st, runner: &processRunner{}, running: map[string]*runningJob{}}
		d2.resumeBackfills()
		c := bfServer(t, d2)
		final := waitBackfill(t, c, rec.ID, nil)
		if final.State != client.BackfillStateFailed || final.Progress.Running != 0 || final.Items[0].State != client.BackfillItemFailure {
			t.Fatalf("running-missing final = %+v", final)
		}
	})
	t.Run("record states with no items converge", func(t *testing.T) {
		d, st, _ := ibNewDaemon(t)
		cases := []struct {
			id     string
			state  string
			cancel bool
			want   string
		}{
			{"bf-state-pending", client.BackfillStatePending, false, client.BackfillStateSucceeded},
			{"bf-state-running", client.BackfillStateRunning, false, client.BackfillStateSucceeded},
			{"bf-state-cancelling", client.BackfillStateCancelling, true, client.BackfillStateCancelled},
		}
		for _, tc := range cases {
			rec := client.BackfillRecord{
				SchemaVersion: client.BackfillSchemaVersion, ID: tc.id, State: tc.state,
				CancelRequested: tc.cancel, Repo: "src", Branches: []string{"master"},
				MaxConcurrency: 1, DestinationBranch: "backfill", FailurePolicy: "continue", InputPolicy: "original",
				CreatedAt: now(), StartedAt: now(), Items: []client.BackfillItem{}, Warnings: []string{},
			}
			if err := d.saveBackfill(&rec); err != nil {
				t.Fatal(err)
			}
			d2 := &daemon{state: d.state, name: d.name, store: st, runner: &processRunner{}, running: map[string]*runningJob{}}
			d2.resumeBackfills()
			c := bfServer(t, d2)
			final := waitBackfill(t, c, rec.ID, nil)
			if final.State != tc.want {
				t.Fatalf("%s state = %s, want %s", tc.state, final.State, tc.want)
			}
		}
	})
}

// ---- B7: frozen execution identity, mid-update and restart ----

type bfBlockingProcessRunner struct {
	*processRunner
	mu      sync.Mutex
	blocked bool
	started chan struct{}
	release chan struct{}
}

func newBFBlockingProcessRunner() *bfBlockingProcessRunner {
	return &bfBlockingProcessRunner{processRunner: &processRunner{}, started: make(chan struct{}), release: make(chan struct{})}
}

func (r *bfBlockingProcessRunner) Run(spec JobSpec) RunResult {
	r.mu.Lock()
	block := !r.blocked
	if block {
		r.blocked = true
		close(r.started)
	}
	r.mu.Unlock()
	if block {
		<-r.release
	}
	return r.processRunner.Run(spec)
}

func (r *bfBlockingProcessRunner) Kill(name string) error { return r.processRunner.Kill(name) }

type bfDigestProcessRunner struct {
	*processRunner
	digest string
}

func (r *bfDigestProcessRunner) ImageDigest(string) (string, error) { return r.digest, nil }

func TestBackfillFreezesCompleteExecutionPlanAtAcceptance(t *testing.T) {
	d, st, _ := ibNewDaemon(t)
	if err := st.CreateRepo("src"); err != nil {
		t.Fatal(err)
	}
	digest := "sha256:" + strings.Repeat("b", 64)
	d.runner = &bfDigestProcessRunner{processRunner: &processRunner{}, digest: digest}
	p := client.Pipeline{
		Name: "proc",
		Transform: &client.Transform{
			Image:            "alpine:3.21",
			Cmd:              []string{"sh", "-c", `printf v1 > "${OUT}/out.txt"`},
			ResourceRequests: &client.ResourceRequests{CPU: 2, Memory: "64M"},
			ResourceLimits:   &client.ResourceLimits{CPU: 3},
		},
		Input:        &client.Input{Name: "src", Repo: "src", Branch: "master", Glob: "/*"},
		OutputBranch: "master",
	}
	bfCreatePipe(t, d, p)
	c1 := ibCommit(t, st, "src", "master", map[string]string{"f.txt": "1"})
	rec, err := d.startBackfill(client.BackfillRequest{
		Repo: "src", Branches: []string{"master"}, From: c1.ID, To: c1.ID,
		MaxConcurrency: 1, DestinationBranch: "backfill", FailurePolicy: "continue",
	})
	if err != nil {
		t.Fatalf("startBackfill: %v", err)
	}
	if rec.SchemaVersion != client.BackfillSchemaVersion || rec.InputPolicy != client.BackfillInputPolicyOriginal {
		t.Fatalf("record header = schema %d policy %q", rec.SchemaVersion, rec.InputPolicy)
	}
	if len(rec.FrozenPipelines) != 1 || len(rec.Items) != 1 {
		t.Fatalf("record frozen=%d items=%d", len(rec.FrozenPipelines), len(rec.Items))
	}
	snap := rec.FrozenPipelines[0]
	pl, err := d.loadPipeline("proc")
	if err != nil {
		t.Fatal(err)
	}
	if snap.Name != "proc" || snap.Version != 1 || snap.SpecCommit == "" || snap.SpecCommit != pl.SpecCommit {
		t.Fatalf("frozen snapshot identity = %+v, pipeline specCommit=%q", snap, pl.SpecCommit)
	}
	if snap.ImageDigest == nil || *snap.ImageDigest != digest {
		t.Fatalf("frozen image digest = %v, want %s", snap.ImageDigest, digest)
	}
	if snap.ResourceRequests == nil || snap.ResourceRequests.CPU != 2 || snap.ResourceLimits == nil || snap.ResourceLimits.CPU != 3 {
		t.Fatalf("frozen resources = req %+v lim %+v", snap.ResourceRequests, snap.ResourceLimits)
	}
	if snap.Pipeline.Transform == nil || len(snap.Pipeline.Transform.Cmd) != 3 || snap.Pipeline.Transform.Image != "alpine:3.21" {
		t.Fatalf("frozen transform = %+v", snap.Pipeline.Transform)
	}
	if snap.OutputBranch != "master" || !snap.SideEffects.Historical || snap.SideEffects.OutputBranch != "backfill" {
		t.Fatalf("frozen output/policy = %q %+v", snap.OutputBranch, snap.SideEffects)
	}
	it := rec.Items[0]
	if it.InputPolicy != client.BackfillInputPolicyOriginal || it.PipelineVersion != 1 || it.SpecCommit != snap.SpecCommit ||
		it.ImageDigest == nil || *it.ImageDigest != digest || it.FrozenPipeline == nil {
		t.Fatalf("frozen item fields = %+v", it)
	}
	if len(it.InputBindings) != 1 || it.InputBindings[0].Commit != c1.ID || it.InputBindings[0].Source != "selected" {
		t.Fatalf("frozen item bindings = %+v", it.InputBindings)
	}
	c := bfServer(t, d)
	final := waitBackfill(t, c, rec.ID, nil)
	if final.State != client.BackfillStateSucceeded {
		t.Fatalf("final = %+v", final)
	}
	jr, err := d.loadJobRec(final.Items[0].JobID)
	if err != nil {
		t.Fatal(err)
	}
	if jr.Version != 1 || jr.SpecCommit != snap.SpecCommit || jr.ImageDigest == nil || *jr.ImageDigest != digest {
		t.Fatalf("dispatched job identity = version %d spec %q digest %v", jr.Version, jr.SpecCommit, jr.ImageDigest)
	}
}

func TestBackfillMidPipelineUpdateRunsFrozenPlan(t *testing.T) {
	d, st, _ := ibNewDaemon(t)
	if err := st.CreateRepo("src"); err != nil {
		t.Fatal(err)
	}
	blocker := newBFBlockingProcessRunner()
	d.runner = blocker
	p := client.Pipeline{
		Name: "proc",
		Transform: &client.Transform{
			Image: "alpine:3.21",
			Cmd:   []string{"sh", "-c", `printf v1 > "${OUT}/out.txt"`},
		},
		Input:        &client.Input{Name: "src", Repo: "src", Branch: "master", Glob: "/*"},
		OutputBranch: "master",
	}
	bfCreatePipe(t, d, p)
	c1 := ibCommit(t, st, "src", "master", map[string]string{"f.txt": "1"})
	c2 := ibCommit(t, st, "src", "master", map[string]string{"f.txt": "2"})
	v1, err := d.loadPipeline("proc")
	if err != nil {
		t.Fatal(err)
	}
	rec, err := d.startBackfill(client.BackfillRequest{
		Repo: "src", Branches: []string{"master"}, From: c1.ID, To: c2.ID,
		MaxConcurrency: 1, DestinationBranch: "backfill", FailurePolicy: "continue",
	})
	if err != nil {
		t.Fatalf("startBackfill: %v", err)
	}
	select {
	case <-blocker.started:
	case <-time.After(5 * time.Second):
		t.Fatal("first backfill item did not start")
	}

	// Update the pipeline to a new version/transform while the accepted
	// backfill is between items.
	dUpd := &daemon{state: d.state, name: "upd", store: st, runner: &processRunner{}, running: map[string]*runningJob{}}
	existing, err := dUpd.loadPipeline("proc")
	if err != nil {
		t.Fatal(err)
	}
	v2Spec := p
	v2Spec.Update = true
	v2Spec.Transform = &client.Transform{
		Image: "alpine:3.22",
		Cmd:   []string{"sh", "-c", `printf v2 > "${OUT}/out.txt"`},
	}
	updated, err := dUpd.applyUpdate(existing, v2Spec, dUpd.directPipelineScope())
	if err != nil {
		t.Fatalf("applyUpdate: %v", err)
	}
	if updated.Version != 2 || updated.SpecCommit == v1.SpecCommit {
		t.Fatalf("pipeline update = v%d spec %q, want v2 new spec", updated.Version, updated.SpecCommit)
	}
	close(blocker.release)
	c := bfServer(t, d)
	final := waitBackfill(t, c, rec.ID, nil)
	if final.State != client.BackfillStateSucceeded || final.Progress.Success != 2 {
		t.Fatalf("final = %+v", final)
	}
	for i, it := range final.Items {
		jr, err := d.loadJobRec(it.JobID)
		if err != nil {
			t.Fatal(err)
		}
		if jr.Version != 1 || jr.SpecCommit != v1.SpecCommit {
			t.Fatalf("item %d job version/spec = v%d %q, want frozen v1 %q", i, jr.Version, jr.SpecCommit, v1.SpecCommit)
		}
		if jr.Transform == nil || len(jr.Transform.Cmd) != 3 || !strings.Contains(jr.Transform.Cmd[2], "v1") {
			t.Fatalf("item %d job transform = %+v, want frozen v1", i, jr.Transform)
		}
		if jr.Image != "alpine:3.21" {
			t.Fatalf("item %d job image = %q, want frozen alpine:3.21", i, jr.Image)
		}
	}
	destHead := st.HeadCommit("proc", "backfill")
	if destHead == "" {
		t.Fatal("no destination output")
	}
	if got, err := st.GetFile(destHead, "out.txt"); err != nil || string(got) != "v1" {
		t.Fatalf("destination output = %q (%v), want v1 from frozen transform", got, err)
	}
}

func TestBackfillRestartAfterPipelineUpdateUsesFrozenPlan(t *testing.T) {
	d, st, _ := ibNewDaemon(t)
	if err := st.CreateRepo("src"); err != nil {
		t.Fatal(err)
	}
	p := client.Pipeline{
		Name: "proc",
		Transform: &client.Transform{
			Image: "alpine:3.21",
			Cmd:   []string{"sh", "-c", `printf v1 > "${OUT}/out.txt"`},
		},
		Input:        &client.Input{Name: "src", Repo: "src", Branch: "master", Glob: "/*"},
		OutputBranch: "master",
	}
	bfCreatePipe(t, d, p)
	c1 := ibCommit(t, st, "src", "master", map[string]string{"f.txt": "1"})
	c2 := ibCommit(t, st, "src", "master", map[string]string{"f.txt": "2"})
	req := client.BackfillRequest{
		Repo: "src", Branches: []string{"master"}, From: c1.ID, To: c2.ID,
		MaxConcurrency: 1, DestinationBranch: "backfill", FailurePolicy: "continue",
	}
	plan, err := backfill.BuildPlan(daemonBackfillClient{d: d}, backfillRequestFromClient(req))
	if err != nil {
		t.Fatalf("BuildPlan: %v", err)
	}
	if err := validateBackfillPlanFrozen(plan); err != nil {
		t.Fatalf("validate frozen plan: %v", err)
	}
	rec := buildBackfillRecordFromPlan(plan, "bf-frozen-restart", now())
	if err := d.saveBackfill(rec); err != nil {
		t.Fatal(err)
	}
	v1, err := d.loadPipeline("proc")
	if err != nil {
		t.Fatal(err)
	}
	// Update the pipeline before the coordinator ever dispatches.
	dUpd := &daemon{state: d.state, name: "upd", store: st, runner: &processRunner{}, running: map[string]*runningJob{}}
	existing, err := dUpd.loadPipeline("proc")
	if err != nil {
		t.Fatal(err)
	}
	v2Spec := p
	v2Spec.Update = true
	v2Spec.Transform = &client.Transform{
		Image: "alpine:3.22",
		Cmd:   []string{"sh", "-c", `printf v2 > "${OUT}/out.txt"`},
	}
	if _, err := dUpd.applyUpdate(existing, v2Spec, dUpd.directPipelineScope()); err != nil {
		t.Fatalf("applyUpdate: %v", err)
	}

	d2 := &daemon{state: d.state, name: "restarted", store: st, runner: &processRunner{}, running: map[string]*runningJob{}}
	d2.resumeBackfills()
	c := bfServer(t, d2)
	final := waitBackfill(t, c, rec.ID, nil)
	if final.State != client.BackfillStateSucceeded || final.Progress.Success != 2 {
		t.Fatalf("restarted final = %+v", final)
	}
	for i, it := range final.Items {
		jr, err := d2.loadJobRec(it.JobID)
		if err != nil {
			t.Fatal(err)
		}
		if jr.Version != 1 || jr.SpecCommit != v1.SpecCommit || jr.Transform == nil || !strings.Contains(strings.Join(jr.Transform.Cmd, " "), "v1") {
			t.Fatalf("restarted item %d job = v%d spec %q transform %+v, want frozen v1", i, jr.Version, jr.SpecCommit, jr.Transform)
		}
	}
	if got, err := st.GetFile(st.HeadCommit("proc", "backfill"), "out.txt"); err != nil || string(got) != "v1" {
		t.Fatalf("restarted destination output = %q (%v), want v1", got, err)
	}
}

func TestBackfillSchemaMigrationLegacyRecords(t *testing.T) {
	t.Run("schema1 pending item migrates and executes", func(t *testing.T) {
		d, st, _ := ibNewDaemon(t)
		if err := st.CreateRepo("src"); err != nil {
			t.Fatal(err)
		}
		bfCreatePipe(t, d, client.Pipeline{
			Name: "proc", Transform: &client.Transform{Image: "alpine"},
			Input: &client.Input{Name: "src", Repo: "src", Branch: "master", Glob: "/*"}, OutputBranch: "master",
		})
		c1 := ibCommit(t, st, "src", "master", map[string]string{"f.txt": "1"})
		old := client.BackfillRecord{
			SchemaVersion: 1, ID: "bf-legacy-v1", State: client.BackfillStateRunning,
			Repo: "src", Branches: []string{"master"}, MaxConcurrency: 1,
			DestinationBranch: "backfill", FailurePolicy: "continue",
			CreatedAt: now(), StartedAt: now(),
			Items: []client.BackfillItem{{
				Pipeline: "proc", Revision: c1.ID, Branch: "master", DestinationBranch: "backfill",
				State: client.BackfillItemPending, Provenance: []string{c1.ID},
			}},
			Warnings: []string{},
		}
		if err := d.saveBackfill(&old); err != nil {
			t.Fatal(err)
		}
		loaded, err := d.loadBackfill(old.ID)
		if err != nil {
			t.Fatalf("load legacy record: %v", err)
		}
		if loaded.SchemaVersion != client.BackfillSchemaVersion {
			t.Fatalf("migrated schemaVersion = %d, want %d", loaded.SchemaVersion, client.BackfillSchemaVersion)
		}
		if loaded.InputPolicy != client.BackfillInputPolicyOriginal {
			t.Fatalf("migrated inputPolicy = %q", loaded.InputPolicy)
		}
		found := false
		for _, w := range loaded.Warnings {
			if strings.Contains(w, "legacy backfill record migrated") {
				found = true
			}
		}
		if !found {
			t.Fatalf("migration warning missing: %v", loaded.Warnings)
		}
		d2 := &daemon{state: d.state, name: d.name, store: st, runner: &processRunner{}, running: map[string]*runningJob{}}
		d2.resumeBackfills()
		c := bfServer(t, d2)
		final := waitBackfill(t, c, old.ID, nil)
		if final.State != client.BackfillStateSucceeded || final.Progress.Success != 1 {
			t.Fatalf("migrated legacy final = %+v", final)
		}
		if final.Items[0].FrozenPipeline == nil || final.Items[0].PipelineVersion != 1 {
			t.Fatalf("migrated item not frozen: %+v", final.Items[0])
		}
	})

	t.Run("schema1 multi-input unreconstructable fails explicitly", func(t *testing.T) {
		d, st, _ := ibNewDaemon(t)
		for _, repo := range []string{"src", "side"} {
			if err := st.CreateRepo(repo); err != nil {
				t.Fatal(err)
			}
		}
		bfCreatePipe(t, d, client.Pipeline{
			Name: "cross-pipe", Transform: &client.Transform{Image: "alpine"},
			Input: &client.Input{Cross: []client.Input{
				{Name: "src", Repo: "src", Branch: "master", Glob: "/*"},
				{Name: "side", Repo: "side", Branch: "master", Glob: "/*"},
			}},
			OutputBranch: "master",
		})
		c1 := ibCommit(t, st, "src", "master", map[string]string{"f.txt": "1"})
		ibCommit(t, st, "side", "master", map[string]string{"g.txt": "2"})
		old := client.BackfillRecord{
			SchemaVersion: 1, ID: "bf-legacy-cross", State: client.BackfillStateRunning,
			Repo: "src", Branches: []string{"master"}, MaxConcurrency: 1,
			DestinationBranch: "backfill", FailurePolicy: "continue",
			CreatedAt: now(), StartedAt: now(),
			Items: []client.BackfillItem{{
				Pipeline: "cross-pipe", Revision: c1.ID, Branch: "master", DestinationBranch: "backfill",
				State: client.BackfillItemPending, Provenance: []string{c1.ID},
			}},
			Warnings: []string{},
		}
		if err := d.saveBackfill(&old); err != nil {
			t.Fatal(err)
		}
		d2 := &daemon{state: d.state, name: d.name, store: st, runner: &processRunner{}, running: map[string]*runningJob{}}
		d2.resumeBackfills()
		c := bfServer(t, d2)
		final := waitBackfill(t, c, old.ID, nil)
		if final.State != client.BackfillStateFailed || final.Progress.Failure != 1 {
			t.Fatalf("legacy cross final = %+v", final)
		}
		reason := final.Items[0].Reason
		if !strings.Contains(reason, "legacy backfill record has no frozen execution plan") ||
			!strings.Contains(reason, "complete historical input pairing could not be reconstructed") {
			t.Fatalf("legacy cross failure reason = %q", reason)
		}
		if jobs := d2.mustListJobs(); len(jobs) != 0 {
			t.Fatalf("unreconstructable legacy item created jobs: %+v", jobs)
		}
	})

	t.Run("schema1 terminal record loads safely", func(t *testing.T) {
		d, st, _ := ibNewDaemon(t)
		old := client.BackfillRecord{
			SchemaVersion: 1, ID: "bf-legacy-done", State: client.BackfillStateSucceeded,
			Repo: "src", Branches: []string{"master"}, MaxConcurrency: 1,
			DestinationBranch: "backfill", FailurePolicy: "continue",
			CreatedAt: now(), StartedAt: now(), FinishedAt: now(),
			Items: []client.BackfillItem{{
				Pipeline: "proc", Revision: "c1", Branch: "master", DestinationBranch: "backfill",
				State: client.BackfillItemSuccess, JobID: "j1", OutputCommit: "out1", Provenance: []string{"c1", "out1"},
			}},
			Warnings: []string{},
		}
		if err := d.saveBackfill(&old); err != nil {
			t.Fatal(err)
		}
		loaded, err := d.loadBackfill(old.ID)
		if err != nil {
			t.Fatalf("load terminal legacy: %v", err)
		}
		if loaded.SchemaVersion != client.BackfillSchemaVersion || loaded.State != client.BackfillStateSucceeded {
			t.Fatalf("loaded terminal legacy = %+v", loaded)
		}
		d2 := &daemon{state: d.state, name: d.name, store: st, runner: &processRunner{}, running: map[string]*runningJob{}}
		d2.resumeBackfills()
		time.Sleep(20 * time.Millisecond)
		if jobs := d2.mustListJobs(); len(jobs) != 0 {
			t.Fatalf("terminal legacy record created work: %+v", jobs)
		}
	})
}
