package main

// Orchestration-boundary tests for runJob: each named collaborator
// (input preparation, placement, environment provisioning, worker
// dispatch, output handling, settlement, and lifecycle persistence) is
// failed in isolation through its interface seam, and the durable job /
// pipeline outcome is asserted. Production collaborators remain wired for
// everything else, so these pin behavior preservation rather than mock
// wiring.

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"sandman/client"
	datumplan "sandman/internal/datum"
	"sandman/internal/store"
)

func newOrchestrationFixture(t *testing.T, createOutputRepo bool) (*daemon, *store.Store, pipelineRec, string, *runningJob, *jobOrchestrator) {
	t.Helper()
	dir := t.TempDir()
	st := store.New(filepath.Join(dir, "store"))
	d := &daemon{
		state:   dir,
		name:    "orch",
		store:   st,
		runner:  &processRunner{},
		running: map[string]*runningJob{},
	}
	pl := pipelineRec{
		Pipeline: client.Pipeline{
			Name:      "orch-pipe",
			Transform: &client.Transform{Image: "alpine", Cmd: []string{"true"}},
			Input:     &client.Input{Name: "in", Repo: "orch-in", Branch: defaultBranch, Glob: "/*"},
		},
		State:   stateRunning,
		Version: 1,
	}
	if err := d.savePipeline(&pl); err != nil {
		t.Fatalf("save pipeline: %v", err)
	}
	if createOutputRepo {
		if err := st.CreateRepo(pl.Pipeline.Name); err != nil {
			t.Fatalf("create output repo: %v", err)
		}
	}
	id := "orch-job"
	rj := d.registerRunning(id, pl.Pipeline.Name)
	t.Cleanup(func() { waitTerminalDeliveries(t, d) })
	return d, st, pl, id, rj, d.newJobOrchestrator()
}

func singleDatumInputs() *preparedJobInputs {
	return &preparedJobInputs{
		Sides:  []client.Input{{Name: "in"}},
		Views:  map[string]map[string]store.ViewEntry{},
		Datums: []datum{{ID: "d1", Hash: "h1"}},
	}
}

type stubInputPreparer struct {
	inputs *preparedJobInputs
	err    error
}

func (s stubInputPreparer) Prepare(pipelineRec, *jobRec) (*preparedJobInputs, error) {
	if s.err != nil {
		return nil, s.err
	}
	if s.inputs == nil {
		return &preparedJobInputs{Views: map[string]map[string]store.ViewEntry{}}, nil
	}
	return s.inputs, nil
}

type stubPlacer struct{ placement jobPlacement }

func (s stubPlacer) Place(pipelineRec, *runningJob, *jobRec) jobPlacement {
	return s.placement
}

type stubEnvironment struct {
	failure string
	jx      *jobExec
}

func (s stubEnvironment) Build(pl pipelineRec, id, outDir, outCommit string, inputs *preparedJobInputs, plan *dedupPlan, rj *runningJob, place jobPlacement) (*jobExec, string) {
	if s.failure != "" {
		return nil, s.failure
	}
	if s.jx != nil {
		return s.jx, ""
	}
	return &jobExec{pl: pl, id: id, outDir: outDir, views: inputs.Views, dedup: plan.Table, rj: rj}, ""
}

type stubDispatcher struct {
	failed      bool
	digest      string
	dispatched  [][]string
	onDispatch  func(jx *jobExec)
	applyCalled bool
}

func (s *stubDispatcher) Dispatch(jx *jobExec, todo []datum) bool {
	ids := make([]string, len(todo))
	for i, dt := range todo {
		ids[i] = dt.ID
	}
	s.dispatched = append(s.dispatched, ids)
	if s.onDispatch != nil {
		s.onDispatch(jx)
	}
	return s.failed
}

func (s *stubDispatcher) ApplyImageDigest(rec *jobRec, jx *jobExec) {
	s.applyCalled = true
	if s.digest != "" {
		d := s.digest
		rec.ImageDigest = &d
	}
}

type stubOutputs struct {
	daemonJobOutputHandler
	startErr     error
	mergeErr     error
	repoErr      error
	starts       int
	merges       int
	abandonCalls int
	retainCalls  int
}

func (s *stubOutputs) AbandonOutputCommit(open client.Commit, reason string) error {
	s.abandonCalls++
	return s.daemonJobOutputHandler.AbandonOutputCommit(open, reason)
}

func (s *stubOutputs) RetainOutputCommit(open client.Commit, outDir, reason string) error {
	s.retainCalls++
	return s.daemonJobOutputHandler.RetainOutputCommit(open, outDir, reason)
}

func (s *stubOutputs) StartOutputCommit(pl pipelineRec, rec *jobRec) (client.Commit, error) {
	s.starts++
	if s.startErr != nil {
		return client.Commit{}, s.startErr
	}
	return s.daemonJobOutputHandler.StartOutputCommit(pl, rec)
}

func (s *stubOutputs) Merge(jx *jobExec, datums []datum, skipped map[string]bool) error {
	s.merges++
	if s.mergeErr != nil {
		return s.mergeErr
	}
	return s.daemonJobOutputHandler.Merge(jx, datums, skipped)
}

func (s *stubOutputs) OutputRepoPresent(pl pipelineRec) error {
	if s.repoErr != nil {
		return s.repoErr
	}
	return s.daemonJobOutputHandler.OutputRepoPresent(pl)
}

type failingLifecycle struct {
	daemonJobLifecycle
	failStage string
	err       error
	failed    bool
}

func (l *failingLifecycle) Persist(rec *jobRec, stage string) error {
	if stage == l.failStage {
		l.failed = true
		return l.err
	}
	return l.daemonJobLifecycle.Persist(rec, stage)
}

type recordingSettlement struct {
	failErr, killErr, zeroErr error
	fails, kills              []string
	zeroCalls                 int
	configured                int
	outputFailures            []string
	executionCalls            int
	executionKilled           []bool
	executionReasons          []string
	successOutputs            int
	statsNotifications        int
}

func (s *recordingSettlement) Fail(reason, stage string) error {
	s.fails = append(s.fails, reason)
	return s.failErr
}
func (s *recordingSettlement) Kill(stage string) error {
	s.kills = append(s.kills, stage)
	return s.killErr
}
func (s *recordingSettlement) Killed(reason, stage string) error {
	s.kills = append(s.kills, reason)
	return s.killErr
}
func (s *recordingSettlement) SetExecutionContext(context.Context, func() (bool, string)) {}
func (s *recordingSettlement) ConfigureOutput(map[string]datumState, []datum) {
	s.configured++
}
func (s *recordingSettlement) PropagatedFailure(reason string, killed bool) {}
func (s *recordingSettlement) ZeroDatumSuccess() error {
	s.zeroCalls++
	return s.zeroErr
}
func (s *recordingSettlement) FailAndPublishEmpty(open client.Commit, reason, stage, saveDedupStage string) {
	s.outputFailures = append(s.outputFailures, reason)
}
func (s *recordingSettlement) MergeFailure(open client.Commit, reason string) {
	s.outputFailures = append(s.outputFailures, reason)
}
func (s *recordingSettlement) ExecutionFailure(open client.Commit, killed bool, reason string, mergePartial func() bool) {
	s.executionCalls++
	s.executionKilled = append(s.executionKilled, killed)
	s.executionReasons = append(s.executionReasons, reason)
	if mergePartial != nil {
		mergePartial()
	}
}
func (s *recordingSettlement) SuccessOutput(open client.Commit, killed bool) {
	s.successOutputs++
}
func (s *recordingSettlement) NotifyStats() { s.statsNotifications++ }

type stubSettlementFactory struct{ settlement jobSettlement }

func (f stubSettlementFactory) New(pipelineRec, *jobRec, string) jobSettlement {
	return f.settlement
}

func assertJobFailure(t *testing.T, d *daemon, id, want string) *jobRec {
	t.Helper()
	rec, err := d.loadJobRec(id)
	if err != nil {
		t.Fatalf("load job %s: %v", id, err)
	}
	if rec.State != stateFailure {
		t.Fatalf("job state = %q, want failure (reason %q)", rec.State, rec.Reason)
	}
	if !strings.Contains(rec.Reason, want) {
		t.Fatalf("job failure reason = %q, want substring %q", rec.Reason, want)
	}
	d.jobsMu.Lock()
	_, running := d.running[id]
	d.jobsMu.Unlock()
	if running {
		t.Fatalf("job %s remained registered after orchestration finished", id)
	}
	return rec
}

func TestRunJobOrchestrationInputPreparationFailure(t *testing.T) {
	d, _, pl, id, rj, orch := newOrchestrationFixture(t, false)
	orch.inputs = stubInputPreparer{err: errors.New("execution request: missing input binding")}

	orch.Run(pl, nil, id, "", nil, rj)

	rec := assertJobFailure(t, d, id, "execution request: missing input binding")
	if rec.OutputCommit != "" {
		t.Fatalf("input-preparation failure opened output commit %q", rec.OutputCommit)
	}
}

func TestRunJobOrchestrationPlacementCancelAndRelease(t *testing.T) {
	t.Run("cancelled while unplaced", func(t *testing.T) {
		d, _, pl, id, rj, orch := newOrchestrationFixture(t, false)
		orch.placement = stubPlacer{placement: jobPlacement{Cancelled: true}}

		orch.Run(pl, nil, id, "", nil, rj)

		rec, err := d.loadJobRec(id)
		if err != nil {
			t.Fatalf("load job: %v", err)
		}
		if rec.State != stateKilled || rec.Reason != reasonJobCancelled {
			t.Fatalf("unplaced cancel settled %q/%q, want killed/%q", rec.State, rec.Reason, reasonJobCancelled)
		}
		d.jobsMu.Lock()
		_, running := d.running[id]
		d.jobsMu.Unlock()
		if running {
			t.Fatal("unplaced cancelled job remained registered")
		}
	})

	t.Run("devices released on later failure", func(t *testing.T) {
		d, _, pl, id, rj, orch := newOrchestrationFixture(t, false)
		released := false
		orch.placement = stubPlacer{placement: jobPlacement{Release: func() { released = true }}}
		orch.inputs = stubInputPreparer{err: errors.New("input materialization failed")}

		orch.Run(pl, nil, id, "", nil, rj)

		assertJobFailure(t, d, id, "input materialization failed")
		if !released {
			t.Fatal("placement devices were not released on the failure path")
		}
	})
}

func TestRunJobOrchestrationEnvironmentFailure(t *testing.T) {
	d, st, pl, id, rj, orch := newOrchestrationFixture(t, true)
	orch.inputs = stubInputPreparer{inputs: singleDatumInputs()}
	orch.environment = stubEnvironment{failure: "secret: missing secret"}

	orch.Run(pl, nil, id, "", nil, rj)

	rec := assertJobFailure(t, d, id, "secret: missing secret")
	if rec.OutputCommit == "" {
		t.Fatal("environment failure did not record the opened output commit")
	}
	cm, err := st.LoadCommitByID(rec.OutputCommit)
	if err != nil {
		t.Fatalf("load output commit: %v", err)
	}
	if !cm.Finished {
		t.Fatalf("environment failure left output commit %s open", rec.OutputCommit)
	}
}

func TestRunJobOrchestrationOutputStartFailure(t *testing.T) {
	d, _, pl, id, rj, orch := newOrchestrationFixture(t, false)
	orch.inputs = stubInputPreparer{inputs: singleDatumInputs()}
	orch.outputs = &stubOutputs{
		daemonJobOutputHandler: daemonJobOutputHandler{d: d},
		startErr:               errNotFound,
	}

	orch.Run(pl, nil, id, "", nil, rj)

	rec := assertJobFailure(t, d, id, "start output commit")
	if rec.OutputCommit != "" {
		t.Fatalf("start-commit failure recorded output commit %q", rec.OutputCommit)
	}
	pipeline, err := d.loadPipeline(pl.Pipeline.Name)
	if err != nil {
		t.Fatalf("load pipeline: %v", err)
	}
	if pipeline.State != stateFailure || !strings.Contains(pipeline.Reason, "output repository missing") {
		t.Fatalf("pipeline after missing output repository = %q/%q", pipeline.State, pipeline.Reason)
	}
}

func TestRunJobOrchestrationOutputMergeFailure(t *testing.T) {
	d, _, pl, id, rj, orch := newOrchestrationFixture(t, true)
	orch.inputs = stubInputPreparer{inputs: singleDatumInputs()}
	orch.dispatch = &stubDispatcher{}
	orch.outputs = &stubOutputs{
		daemonJobOutputHandler: daemonJobOutputHandler{d: d},
		mergeErr:               errors.New("output type conflict"),
	}

	orch.Run(pl, nil, id, "", nil, rj)

	rec := assertJobFailure(t, d, id, "merge output: output type conflict")
	if rec.OutputCommit == "" {
		t.Fatal("merge failure lost the opened output commit")
	}
}

func TestRunJobOrchestrationOutputRepositoryDeleted(t *testing.T) {
	d, _, pl, id, rj, orch := newOrchestrationFixture(t, true)
	orch.inputs = stubInputPreparer{inputs: singleDatumInputs()}
	orch.dispatch = &stubDispatcher{}
	orch.outputs = &stubOutputs{
		daemonJobOutputHandler: daemonJobOutputHandler{d: d},
		repoErr:                errors.New("repository gone"),
	}

	orch.Run(pl, nil, id, "", nil, rj)

	assertJobFailure(t, d, id, "output repository missing: repository gone")
	pipeline, err := d.loadPipeline(pl.Pipeline.Name)
	if err != nil {
		t.Fatalf("load pipeline: %v", err)
	}
	if pipeline.State != stateFailure || !strings.Contains(pipeline.Reason, "output repository deleted while running") {
		t.Fatalf("pipeline after deleted output repository = %q/%q", pipeline.State, pipeline.Reason)
	}
}

func TestRunJobOrchestrationWorkerDispatchFailure(t *testing.T) {
	d, _, pl, id, rj, orch := newOrchestrationFixture(t, true)
	const digest = "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	orch.inputs = stubInputPreparer{inputs: singleDatumInputs()}
	orch.dispatch = &stubDispatcher{
		failed: true,
		digest: digest,
		onDispatch: func(jx *jobExec) {
			jx.dedup["d1"] = datumState{Outcome: stateFailed, Reason: "exit 7"}
		},
	}

	orch.Run(pl, nil, id, "", nil, rj)

	rec := assertJobFailure(t, d, id, "datum d1 failed: exit 7")
	if rec.Failed != 1 {
		t.Fatalf("failed datum count = %d, want 1", rec.Failed)
	}
	if rec.ImageDigest == nil || *rec.ImageDigest != digest {
		t.Fatalf("worker-observed digest = %v, want %q", rec.ImageDigest, digest)
	}
	if _, err := d.loadJobRec(id); err != nil {
		t.Fatal(err)
	}
}

func TestRunJobOrchestrationSettlementFailure(t *testing.T) {
	t.Run("terminal failure persistence error", func(t *testing.T) {
		d, _, pl, id, rj, orch := newOrchestrationFixture(t, false)
		settlement := &recordingSettlement{failErr: errors.New("persist terminal failed")}
		outputs := &stubOutputs{daemonJobOutputHandler: daemonJobOutputHandler{d: d}}
		orch.inputs = stubInputPreparer{err: errors.New("input failed")}
		orch.settlements = stubSettlementFactory{settlement: settlement}
		orch.outputs = outputs

		orch.Run(pl, nil, id, "", nil, rj)

		if len(settlement.fails) != 1 || settlement.fails[0] != "input failed" {
			t.Fatalf("settlement Fail calls = %v, want [input failed]", settlement.fails)
		}
		if outputs.starts != 0 {
			t.Fatalf("output handler started %d commits after terminal persistence failure", outputs.starts)
		}
		d.jobsMu.Lock()
		_, running := d.running[id]
		d.jobsMu.Unlock()
		if running {
			t.Fatal("job remained registered after settlement persistence failure")
		}
	})

	t.Run("zero-datum terminal success error stops before output", func(t *testing.T) {
		d, _, pl, id, rj, orch := newOrchestrationFixture(t, true)
		settlement := &recordingSettlement{zeroErr: errors.New("persist terminal success")}
		outputs := &stubOutputs{daemonJobOutputHandler: daemonJobOutputHandler{d: d}}
		orch.inputs = stubInputPreparer{inputs: &preparedJobInputs{Views: map[string]map[string]store.ViewEntry{}}}
		orch.settlements = stubSettlementFactory{settlement: settlement}
		orch.outputs = outputs

		orch.Run(pl, nil, id, "", nil, rj)

		if settlement.zeroCalls != 1 {
			t.Fatalf("ZeroDatumSuccess calls = %d, want 1", settlement.zeroCalls)
		}
		if outputs.starts != 0 {
			t.Fatalf("output handler started %d commits after zero-datum settlement failure", outputs.starts)
		}
	})
}

func TestRunJobOrchestrationLifecyclePersistFailure(t *testing.T) {
	d, _, pl, id, rj, orch := newOrchestrationFixture(t, false)
	lifecycle := &failingLifecycle{
		daemonJobLifecycle: daemonJobLifecycle{d: d},
		failStage:          "datum ids",
		err:                errors.New("disk full"),
	}
	orch.lifecycle = lifecycle
	orch.inputs = stubInputPreparer{inputs: singleDatumInputs()}
	outputs := &stubOutputs{daemonJobOutputHandler: daemonJobOutputHandler{d: d}}
	orch.outputs = outputs

	orch.Run(pl, nil, id, "", nil, rj)

	if !lifecycle.failed {
		t.Fatal("lifecycle Persist failure seam was not reached at datum ids")
	}
	rec := assertJobFailure(t, d, id, "persist datum ids: disk full")
	if rec.OutputCommit != "" {
		t.Fatalf("lifecycle persistence failure recorded output commit %q", rec.OutputCommit)
	}
	if outputs.starts != 0 {
		t.Fatalf("output handler started %d commits after datum-id persistence failure", outputs.starts)
	}
}

func TestRunJobOrchestrationDedupPlanDrivesDispatchAndCounts(t *testing.T) {
	d, _, pl, id, rj, orch := newOrchestrationFixture(t, true)
	// A planner-returned plan with one skipped datum and one todo datum is
	// the sole input to dispatch: the orchestration must not re-derive it.
	planInputs := &preparedJobInputs{
		Sides: []client.Input{{Name: "in"}},
		Views: map[string]map[string]store.ViewEntry{},
		Datums: []datum{
			{ID: "skipped", Hash: "h0"},
			{ID: "todo", Hash: "h1"},
		},
	}
	orch.inputs = stubInputPreparer{inputs: planInputs}
	orch.dispatch = &stubDispatcher{}
	orch.outputs = &stubOutputs{daemonJobOutputHandler: daemonJobOutputHandler{d: d}}
	// The planner records the skipped datum on the job; the counting pass
	// must observe that classification and the plan's shared table.
	orch.dedup = stubDedupPlanner{
		plan: &dedupPlan{
			Table: map[string]datumState{
				"skipped": {Outcome: stateSuccess, Hash: "h0", TransformHash: datumplan.TransformHash(pl.Pipeline.Transform)},
				"todo":    {Outcome: stateSuccess, Hash: "h1"},
			},
			Todo:    []datum{{ID: "todo", Hash: "h1"}},
			Skipped: map[string]bool{"skipped": true},
		},
		onPlan: func(rec *jobRec) { rec.DatumStates = map[string]string{"skipped": stateSkipped} },
	}
	dispatcher := orch.dispatch.(*stubDispatcher)

	orch.Run(pl, nil, id, "", nil, rj)

	if len(dispatcher.dispatched) != 1 || len(dispatcher.dispatched[0]) != 1 || dispatcher.dispatched[0][0] != "todo" {
		t.Fatalf("dispatched todo = %v, want only [todo]", dispatcher.dispatched)
	}
	rec, err := d.loadJobRec(id)
	if err != nil {
		t.Fatalf("load job: %v", err)
	}
	if rec.State != stateSuccess {
		t.Fatalf("job state = %q (%q), want success", rec.State, rec.Reason)
	}
	if rec.Skipped != 1 || rec.Processed != 1 {
		t.Fatalf("job counts skipped=%d processed=%d, want 1/1", rec.Skipped, rec.Processed)
	}
}

type stubDedupPlanner struct {
	plan   *dedupPlan
	onPlan func(rec *jobRec)
}

func (p stubDedupPlanner) Plan(_ pipelineRec, rec *jobRec, _ *preparedJobInputs) *dedupPlan {
	if p.onPlan != nil {
		p.onPlan(rec)
	}
	return p.plan
}
