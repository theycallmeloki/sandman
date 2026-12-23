package main

// Independent seam and parity tests for job execution planning and live
// registration: the production adapters preserve the existing plan builders,
// validation, dispatch verification, registry visibility, cancellation
// settlement, and guarded launch behavior.

import (
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"sandman/client"
	"sandman/internal/execution"
)

func TestJobExecutionPlannerAdapterParity(t *testing.T) {
	pl := pipelineRec{
		Pipeline:   planTestPipeline("plan-parity", "in"),
		State:      stateRunning,
		Version:    3,
		SpecCommit: "spec-commit-parity",
	}
	pl.Pipeline.OutputBranch = "prod"
	heads := []client.Commit{{ID: "commit-1", Repo: "in", Branch: "master"}}
	planner := defaultJobExecutionPlanner()

	for _, mode := range []execution.PlanMode{execution.ModeNormal, execution.ModeManual, execution.ModeTransaction} {
		id := "plan-" + string(mode)
		got, err := planner.NewRecord(pl, heads, id, mode, jobPlanOptions{})
		if err != nil {
			t.Fatalf("%s NewRecord: %v", mode, err)
		}
		want, err := newJobRecForMode(pl, heads, id, mode, jobPlanOptions{})
		if err != nil {
			t.Fatalf("%s newJobRecForMode: %v", mode, err)
		}
		if got.ExecutionPlan == nil || want.ExecutionPlan == nil ||
			!reflect.DeepEqual(got.ExecutionPlan, want.ExecutionPlan) ||
			got.ExecutionPlanHash != want.ExecutionPlanHash ||
			got.ExecutionPlanHash != got.ExecutionPlan.IdentityHash() {
			t.Fatalf("%s plan parity failed:\n got=%+v hash=%q\nwant=%+v hash=%q", mode, got.ExecutionPlan, got.ExecutionPlanHash, want.ExecutionPlan, want.ExecutionPlanHash)
		}
		if !reflect.DeepEqual(got.InputBindings, want.InputBindings) ||
			got.InputBindingVersion != want.InputBindingVersion ||
			!reflect.DeepEqual(got.InputCommits, want.InputCommits) ||
			got.Version != want.Version || got.SpecCommit != want.SpecCommit ||
			(got.SideEffects == nil) != (want.SideEffects == nil) ||
			(got.SideEffects != nil && !got.SideEffects.Equal(*want.SideEffects)) {
			t.Fatalf("%s record parity failed: got=%+v want=%+v", mode, got, want)
		}

		if err := planner.ValidateLoaded(got); err != nil {
			t.Fatalf("%s ValidateLoaded valid plan: %v", mode, err)
		}
		if err := validateLoadedJobPlan(got); err != nil {
			t.Fatalf("%s validateLoadedJobPlan valid plan: %v", mode, err)
		}
		tampered := *got
		tampered.ExecutionPlanHash = "tampered-hash"
		if err := planner.ValidateLoaded(&tampered); err == nil || !strings.Contains(err.Error(), "executionPlanHash mismatch") {
			t.Fatalf("%s ValidateLoaded tampered hash = %v", mode, err)
		}

		if err := planner.VerifyPipeline(got, pl); err != nil {
			t.Fatalf("%s VerifyPipeline unchanged snapshot: %v", mode, err)
		}
		changed := pl
		changedTr := *pl.Pipeline.Transform
		changedTr.Cmd = []string{"echo", "changed"}
		changed.Pipeline.Transform = &changedTr
		if err := planner.VerifyPipeline(got, changed); err == nil {
			t.Fatalf("%s VerifyPipeline accepted changed transform", mode)
		}
		if err := verifyPlanMatchesPipeline(got, changed); err == nil {
			t.Fatalf("%s verifyPlanMatchesPipeline accepted changed transform", mode)
		}
	}

	legacy := pl
	legacy.SpecCommit = ""
	rec, err := planner.NewRecord(legacy, heads, "legacy-plan", execution.ModeNormal, jobPlanOptions{})
	if err != nil || rec == nil || rec.ExecutionPlan != nil {
		t.Fatalf("legacy NewRecord = %+v, %v; want record without plan", rec, err)
	}
	if err := planner.ValidateLoaded(rec); err != nil {
		t.Fatalf("legacy ValidateLoaded: %v", err)
	}
}

func TestPlanAndVerifyJobRecord(t *testing.T) {
	pl := pipelineRec{
		Pipeline:   planTestPipeline("plan-verify", "in"),
		State:      stateRunning,
		Version:    2,
		SpecCommit: "spec-verify",
	}
	heads := []client.Commit{{ID: "c1", Repo: "in", Branch: "master"}}
	rec, err := planAndVerifyJobRecord(nil, pl, heads, "verify-ok", execution.ModeNormal, jobPlanOptions{})
	if err != nil || rec == nil || rec.ExecutionPlan == nil {
		t.Fatalf("planAndVerifyJobRecord = %+v, %v", rec, err)
	}
	if rec.ExecutionPlan.OutputBranch != "master" || rec.ExecutionPlan.Pipeline != pl.Pipeline.Name {
		t.Fatalf("planAndVerifyJobRecord plan = %+v", rec.ExecutionPlan)
	}

	changed := pl
	changed.Version = 3
	stalePlanner := &stubJobExecutionPlanner{
		newRecord: func(pipelineRec, []client.Commit, string, execution.PlanMode, jobPlanOptions) (*jobRec, error) {
			return rootJobExecutionPlanner{}.NewRecord(pl, heads, "verify-bad", execution.ModeNormal, jobPlanOptions{})
		},
	}
	rec, err = planAndVerifyJobRecord(stalePlanner, changed, heads, "verify-bad", execution.ModeNormal, jobPlanOptions{})
	if err == nil {
		t.Fatal("planAndVerifyJobRecord accepted a mismatched pipeline snapshot")
	}
	if rec == nil || rec.ExecutionPlan == nil {
		t.Fatalf("verification failure lost the plan record: %+v", rec)
	}

	// Service and spout use the same builder/verify helper with their modes.
	svc, err := planAndVerifyJobRecord(defaultJobExecutionPlanner(), pl, nil, "svc", execution.ModeService, jobPlanOptions{})
	if err != nil || svc == nil || svc.ExecutionPlan == nil || svc.ExecutionPlan.Mode != execution.ModeService {
		t.Fatalf("service plan helper = %+v, %v", svc, err)
	}
	spoutPl := pl
	spoutPl.Pipeline.Input = nil
	spout, err := planAndVerifyJobRecord(defaultJobExecutionPlanner(), spoutPl, nil, "spout", execution.ModeSpout, jobPlanOptions{})
	if err != nil || spout == nil || spout.ExecutionPlan == nil || spout.ExecutionPlan.Mode != execution.ModeSpout {
		t.Fatalf("spout plan helper = %+v, %v", spout, err)
	}
}

type stubJobExecutionPlanner struct {
	newRecord   func(pipelineRec, []client.Commit, string, execution.PlanMode, jobPlanOptions) (*jobRec, error)
	validateErr error
	verifyErr   error
	newCalls    int
	validate    int
	verify      int
}

func (s *stubJobExecutionPlanner) NewRecord(pl pipelineRec, heads []client.Commit, id string, mode execution.PlanMode, opts jobPlanOptions) (*jobRec, error) {
	s.newCalls++
	if s.newRecord != nil {
		return s.newRecord(pl, heads, id, mode, opts)
	}
	return rootJobExecutionPlanner{}.NewRecord(pl, heads, id, mode, opts)
}

func (s *stubJobExecutionPlanner) ValidateLoaded(rec *jobRec) error {
	s.validate++
	return s.validateErr
}

func (s *stubJobExecutionPlanner) VerifyPipeline(rec *jobRec, pl pipelineRec) error {
	s.verify++
	if s.verifyErr != nil {
		return s.verifyErr
	}
	return rootJobExecutionPlanner{}.VerifyPipeline(rec, pl)
}

func TestRunJobOrchestrationPlannerSeam(t *testing.T) {
	t.Run("plan build failure settles before output", func(t *testing.T) {
		d, _, pl, id, rj, orch := newOrchestrationFixture(t, false)
		planner := &stubJobExecutionPlanner{
			newRecord: func(pipelineRec, []client.Commit, string, execution.PlanMode, jobPlanOptions) (*jobRec, error) {
				return nil, errors.New("plan builder rejected mode")
			},
		}
		orch.planner = planner

		orch.Run(pl, nil, id, "", nil, rj)

		rec := assertJobFailure(t, d, id, "plan builder rejected mode")
		if rec.OutputCommit != "" {
			t.Fatalf("plan failure opened output commit %q", rec.OutputCommit)
		}
		if planner.newCalls != 1 {
			t.Fatalf("planner NewRecord calls = %d, want 1", planner.newCalls)
		}
	})

	t.Run("loaded plan validation failure settles before output", func(t *testing.T) {
		d, _, pl, id, rj, orch := newOrchestrationFixture(t, false)
		planner := &stubJobExecutionPlanner{validateErr: errors.New("loaded executionPlan invalid")}
		orch.planner = planner
		pre := &jobRec{ID: id, Pipeline: pl.Pipeline.Name, State: stateQueued, Started: now()}

		orch.Run(pl, nil, id, "", pre, rj)

		rec := assertJobFailure(t, d, id, "loaded executionPlan invalid")
		if rec.OutputCommit != "" {
			t.Fatalf("loaded plan failure opened output commit %q", rec.OutputCommit)
		}
		if planner.validate != 1 || planner.newCalls != 0 {
			t.Fatalf("planner calls validate=%d new=%d, want 1/0", planner.validate, planner.newCalls)
		}
	})

	t.Run("dispatch pipeline mismatch settles before placement", func(t *testing.T) {
		d, _, pl, id, rj, orch := newOrchestrationFixture(t, false)
		pl.Version = 1
		pl.SpecCommit = "spec-dispatch"
		planner := &stubJobExecutionPlanner{verifyErr: errors.New("plan versus pipeline mismatch")}
		orch.planner = planner

		orch.Run(pl, nil, id, "", nil, rj)

		rec := assertJobFailure(t, d, id, "plan versus pipeline mismatch")
		if rec.OutputCommit != "" {
			t.Fatalf("plan mismatch opened output commit %q", rec.OutputCommit)
		}
		if planner.newCalls != 1 || planner.verify != 1 {
			t.Fatalf("planner calls new=%d verify=%d, want 1/1", planner.newCalls, planner.verify)
		}
		if rec.ExecutionPlan == nil {
			t.Fatal("plan mismatch record lost its frozen plan")
		}
	})
}

func TestJobExecutionRegistrarAdapterParity(t *testing.T) {
	d, _, pl, origID, origRJ, _ := newOrchestrationFixture(t, false)
	t.Cleanup(func() { d.unregisterRunning(origID, origRJ) })
	reg := d.jobExecutionRegistrar()

	const id = "registrar-job"
	rj := reg.Register(id, pl.Pipeline.Name)
	if rj == nil || rj.pipeline != pl.Pipeline.Name {
		t.Fatalf("Register returned %+v", rj)
	}
	d.jobsMu.Lock()
	live := d.running[id]
	d.jobsMu.Unlock()
	if live != rj {
		t.Fatal("Register did not publish the handle in the live registry before launch")
	}

	jx := &jobExec{id: id}
	d.setJobExec(id, jx)
	if rj.jx != jx {
		t.Fatal("registered handle did not receive the attached execution context")
	}

	reg.Unregister(id, rj)
	d.jobsMu.Lock()
	_, stillLive := d.running[id]
	d.jobsMu.Unlock()
	if stillLive {
		t.Fatal("Unregister left the removed handle in the live registry")
	}
	select {
	case <-rj.done:
	default:
		t.Fatal("Unregister did not signal handle settlement")
	}
}

func TestJobExecutionRegistrarLaunchRunsAndUnregisters(t *testing.T) {
	d, _, pl, origID, origRJ, _ := newOrchestrationFixture(t, false)
	d.unregisterRunning(origID, origRJ)
	reg := d.jobExecutionRegistrar()
	const id = "registrar-launch"
	rj := reg.Register(id, pl.Pipeline.Name)
	reg.Launch(pl, nil, "", id, nil, rj)

	select {
	case <-rj.done:
	case <-time.After(10 * time.Second):
		t.Fatal("launched job did not settle")
	}
	d.jobsMu.Lock()
	_, live := d.running[id]
	d.jobsMu.Unlock()
	if live {
		t.Fatal("launched job remained registered after settlement")
	}
	rec, err := d.loadJobRec(id)
	if err != nil {
		t.Fatalf("load launched job: %v", err)
	}
	if !terminalJobState(rec.State) {
		t.Fatalf("launched job state = %q, want terminal", rec.State)
	}
	waitTerminalDeliveries(t, d)
}

func TestActivateStandbyJobPreservesSynchronousActivation(t *testing.T) {
	d, _, pl, origID, origRJ, _ := newOrchestrationFixture(t, false)
	t.Cleanup(func() { d.unregisterRunning(origID, origRJ) })
	pl.Pipeline.Standby = true
	pl.State = stateStandby
	d.activateStandbyJob(&pl)
	if pl.State != stateRunning {
		t.Fatalf("standby state = %q, want running", pl.State)
	}
	rt := d.runtime()
	rt.standbyMu.Lock()
	active := rt.standbyActive[pl.Pipeline.Name]
	rt.standbyMu.Unlock()
	if active != 1 {
		t.Fatalf("standby active count = %d, want 1", active)
	}
}
func TestDatumPlanningServiceAdapterParity(t *testing.T) {
	d, _, pl, origID, origRJ, _ := newOrchestrationFixture(t, false)
	t.Cleanup(func() { d.unregisterRunning(origID, origRJ) })
	pl.Version = 1
	pl.SpecCommit = "spec-datum-planning"
	inputs := singleDatumInputs()

	recA := &jobRec{ID: "datum-plan-a", Pipeline: pl.Pipeline.Name, State: stateQueued,
		Version: pl.Version, SpecCommit: pl.SpecCommit,
		Transform: pl.Pipeline.Transform, Input: pl.Pipeline.Input}
	recB := *recA
	svc := d.datumPlanning()
	got := svc.Plan(pl, recA, inputs)
	want := daemonJobDedupPlanner{d: d}.Plan(pl, &recB, inputs)
	if got.Err != nil || want.Err != nil {
		t.Fatalf("Plan errors: got=%v want=%v", got.Err, want.Err)
	}
	if !reflect.DeepEqual(got.Table, want.Table) || !reflect.DeepEqual(got.Todo, want.Todo) ||
		!reflect.DeepEqual(got.Skipped, want.Skipped) || !reflect.DeepEqual(got.Policy, want.Policy) ||
		got.Identity != want.Identity || got.DedupNamespace != want.DedupNamespace ||
		!reflect.DeepEqual(recA.DatumStates, recB.DatumStates) {
		t.Fatalf("datum planning adapter mismatch: got=%+v want=%+v", got, want)
	}

	// Prepare parity on a frozen explicitly-empty bindings request.
	emptyIn := &client.Input{Name: "in", Repo: "empty-in", Branch: defaultBranch, Glob: "/*"}
	emptyPl := pipelineRec{Pipeline: client.Pipeline{Name: "empty-plan", Input: emptyIn,
		Transform: &client.Transform{Image: "alpine"}}, Version: 1, SpecCommit: "spec-empty"}
	rec := &jobRec{ID: "prepare-parity", Pipeline: emptyPl.Pipeline.Name, State: stateQueued,
		Version: emptyPl.Version, SpecCommit: emptyPl.SpecCommit,
		Transform: emptyPl.Pipeline.Transform, Input: emptyIn,
		InputBindingVersion: 1,
		InputBindings:       []inputBinding{{Key: "in", Name: "in", Repo: "empty-in", Branch: defaultBranch}}}
	prepared, err := svc.Prepare(emptyPl, rec)
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	wantPrepared, err := daemonJobInputPreparer{d: d}.Prepare(emptyPl, rec)
	if err != nil {
		t.Fatalf("direct Prepare: %v", err)
	}
	if !reflect.DeepEqual(prepared, wantPrepared) {
		t.Fatalf("datum preparation adapter mismatch: got=%+v want=%+v", prepared, wantPrepared)
	}
}

func TestDatumExecutionServiceAdapterParity(t *testing.T) {
	d, _, pl, id, rj, _ := newOrchestrationFixture(t, false)
	origRJ := d.running[id]
	t.Cleanup(func() { d.unregisterRunning(id, origRJ) })
	inputs := singleDatumInputs()
	plan := &dedupPlan{Table: map[string]datumState{"d1": {Hash: "h1"}},
		Todo: []datum{{ID: "d1", Hash: "h1"}}, Skipped: map[string]bool{}}
	rec := &jobRec{ID: id, Pipeline: pl.Pipeline.Name, State: stateRunning, Version: pl.Version}
	svc := d.datumExecution()

	jx, failure := svc.BuildEnvironment(pl, id, t.TempDir(), "out-commit", inputs, plan, rj, jobPlacement{})
	if failure != "" || jx == nil {
		t.Fatalf("BuildEnvironment = %+v, %q; want execution context", jx, failure)
	}
	if jx.id != id || !reflect.DeepEqual(jx.dedup["d1"], plan.Table["d1"]) {
		t.Fatalf("BuildEnvironment identity/dedup = %q/%+v", jx.id, jx.dedup)
	}
	if svc.Dispatch(jx, nil) {
		t.Fatal("Dispatch with no todo datums reported a failure")
	}
	svc.ApplyImageDigest(rec, jx)
	if rec.ImageDigest != nil {
		t.Fatalf("ApplyImageDigest fabricated digest %v", *rec.ImageDigest)
	}
}

type stubDatumPlanningService struct {
	inputs     *preparedJobInputs
	prepareErr error
	plan       *dedupPlan
}

func (s *stubDatumPlanningService) Prepare(pipelineRec, *jobRec) (*preparedJobInputs, error) {
	if s.prepareErr != nil {
		return nil, s.prepareErr
	}
	return s.inputs, nil
}

func (s *stubDatumPlanningService) Plan(_ pipelineRec, rec *jobRec, _ *preparedJobInputs) *dedupPlan {
	if rec != nil && rec.DatumStates == nil {
		rec.DatumStates = map[string]string{}
	}
	return s.plan
}

type stubDatumExecutionService struct {
	d          *daemon
	dispatcher *stubDispatcher
}

func (s *stubDatumExecutionService) BuildEnvironment(pl pipelineRec, id, outDir, outCommit string, inputs *preparedJobInputs, plan *dedupPlan, rj *runningJob, place jobPlacement) (*jobExec, string) {
	return daemonJobEnvironmentProvisioner{d: s.d}.Build(pl, id, outDir, outCommit, inputs, plan, rj, place)
}

func (s *stubDatumExecutionService) Dispatch(jx *jobExec, todo []datum) bool {
	return s.dispatcher.Dispatch(jx, todo)
}

func (s *stubDatumExecutionService) ApplyImageDigest(rec *jobRec, jx *jobExec) {
	s.dispatcher.ApplyImageDigest(rec, jx)
}

func TestRunJobOrchestrationDatumServiceSeams(t *testing.T) {
	t.Run("datum planning service failure settles before output", func(t *testing.T) {
		d, _, pl, id, rj, orch := newOrchestrationFixture(t, false)
		orch.datumPlanning = &stubDatumPlanningService{prepareErr: errors.New("datum planning service rejected request")}

		orch.Run(pl, nil, id, "", nil, rj)

		rec := assertJobFailure(t, d, id, "datum planning service rejected request")
		if rec.OutputCommit != "" {
			t.Fatalf("datum planning failure opened output commit %q", rec.OutputCommit)
		}
	})

	t.Run("datum execution service drives dispatch and failure settlement", func(t *testing.T) {
		d, _, pl, id, rj, orch := newOrchestrationFixture(t, true)
		plan := &dedupPlan{
			Table:   map[string]datumState{"d1": {Hash: "h1"}},
			Todo:    []datum{{ID: "d1", Hash: "h1"}},
			Skipped: map[string]bool{},
		}
		orch.datumPlanning = &stubDatumPlanningService{inputs: singleDatumInputs(), plan: plan}
		dispatcher := &stubDispatcher{
			failed: true,
			onDispatch: func(jx *jobExec) {
				jx.dedup["d1"] = datumState{Outcome: stateFailed, Reason: "service dispatch failure"}
			},
		}
		orch.datumExecution = &stubDatumExecutionService{d: d, dispatcher: dispatcher}
		orch.outputs = &stubOutputs{daemonJobOutputHandler: daemonJobOutputHandler{d: d}}

		orch.Run(pl, nil, id, "", nil, rj)

		rec := assertJobFailure(t, d, id, "datum d1 failed: service dispatch failure")
		if rec.Failed != 1 {
			t.Fatalf("failed datum count = %d, want 1", rec.Failed)
		}
		if len(dispatcher.dispatched) != 1 || len(dispatcher.dispatched[0]) != 1 || dispatcher.dispatched[0][0] != "d1" {
			t.Fatalf("datum execution service dispatched %v, want [[d1]]", dispatcher.dispatched)
		}
	})
}

func TestJobCancellationServiceAdapterParity(t *testing.T) {
	d := &daemon{state: t.TempDir(), running: map[string]*runningJob{}}
	svc := d.jobCancellation()
	rj := d.registerRunning("cancel-svc-job", "cancel-svc-pipe")
	if got := svc.CountRunning(); got != 1 {
		t.Fatalf("CountRunning = %d, want 1", got)
	}
	if ids := svc.RunningIDs(); len(ids) != 1 || ids[0] != "cancel-svc-job" {
		t.Fatalf("RunningIDs = %v, want [cancel-svc-job]", ids)
	}
	got, err := svc.CancelNoWait("cancel-svc-job")
	if err != nil || got != nil {
		t.Fatalf("queued CancelNoWait = %v, %v; want nil, nil", got, err)
	}
	if !rj.cancelled.Load() {
		t.Fatal("CancelNoWait did not mark the queued handle cancelled")
	}
	select {
	case <-rj.cancelCh:
	default:
		t.Fatal("CancelNoWait did not signal cancellation")
	}
	if err := svc.Cancel("cancel-svc-job"); err != nil {
		t.Fatalf("Cancel queued job: %v", err)
	}
	d.unregisterRunning("cancel-svc-job", rj)
	svc.WaitSettled([]*runningJob{rj}, time.Second)
	if got := svc.CountRunning(); got != 0 {
		t.Fatalf("CountRunning after unregister = %d, want 0", got)
	}
}

func TestJobCompletionServiceAdapterParity(t *testing.T) {
	d, _, pl, origID, origRJ, _ := newOrchestrationFixture(t, false)
	t.Cleanup(func() { d.unregisterRunning(origID, origRJ) })
	if err := d.store.CreateRepo(pl.Pipeline.Name); err != nil {
		t.Fatalf("create output repo: %v", err)
	}
	svc := d.jobCompletion()
	if svc.RepoLock(pl.Pipeline.Name) != d.repoLock(pl.Pipeline.Name) {
		t.Fatal("RepoLock adapter returned a different per-repo lock")
	}
	ok := svc.CommitRevision(pl.Pipeline.Name, defaultBranch, func(commitID string) bool {
		return d.store.PutFile(commitID, "file.txt", []byte("content")) == nil
	}, nil)
	if !ok {
		t.Fatal("CommitRevision adapter failed to commit and trigger")
	}
	head := d.store.HeadCommit(pl.Pipeline.Name, defaultBranch)
	if head == "" {
		t.Fatal("CommitRevision adapter did not advance the head")
	}
	prov := svc.ProvenanceFor([]string{head})
	if len(prov) != 1 || prov[0] != head {
		t.Fatalf("ProvenanceFor = %v, want [%s]", prov, head)
	}
}

func TestJobRetentionServiceAdapterParity(t *testing.T) {
	d, _, pl, origID, origRJ, _ := newOrchestrationFixture(t, false)
	t.Cleanup(func() { d.unregisterRunning(origID, origRJ) })
	rec := jobRec{ID: "retention-svc-job", Pipeline: pl.Pipeline.Name, State: stateSuccess,
		Started: now(), ExecutionStarted: now(), Finished: now()}
	if err := d.saveJob(&rec); err != nil {
		t.Fatalf("save job: %v", err)
	}
	if _, err := d.inspectJob(rec.ID); err != nil {
		t.Fatalf("inspect saved job: %v", err)
	}
	if err := d.jobRetentionService().Delete(rec.ID); err != nil {
		t.Fatalf("Delete through retention service: %v", err)
	}
	if _, err := os.Stat(d.jobDir(rec.ID)); !os.IsNotExist(err) {
		t.Fatalf("job scratch still exists after retention Delete: %v", err)
	}
	if _, err := d.loadJobRec(rec.ID); err == nil {
		t.Fatal("job record still loadable after retention Delete")
	}
}

func TestJobRecoveryServiceAdapterParity(t *testing.T) {
	d, _, pl, origID, origRJ, _ := newOrchestrationFixture(t, false)
	t.Cleanup(func() { d.unregisterRunning(origID, origRJ) })
	rec := jobRec{ID: "recovery-svc-stale", Pipeline: pl.Pipeline.Name, State: stateRunning,
		Started: now(), ExecutionStarted: now()}
	if err := d.saveJob(&rec); err != nil {
		t.Fatalf("save stale job: %v", err)
	}
	svc := d.jobRecovery()
	svc.ReconcileManagedOutputs()
	svc.SettlePanicked("missing-job")
	svc.MarkStale()

	got, err := d.loadJobRec(rec.ID)
	if err != nil {
		t.Fatalf("load stale job: %v", err)
	}
	if got.State != stateFailure || got.Reason != reasonDaemonRestarted {
		t.Fatalf("stale job after recovery = %q/%q, want failure/%q", got.State, got.Reason, reasonDaemonRestarted)
	}
	svc.RespawnBackgroundJobs()
}
