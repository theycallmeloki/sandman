package main

// Independent seam and parity tests for job execution planning and live
// registration: the production adapters preserve the existing plan builders,
// validation, dispatch verification, registry visibility, cancellation
// settlement, and guarded launch behavior.

import (
	"errors"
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
