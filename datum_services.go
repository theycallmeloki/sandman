package main

// Datum planning and execution coordination seams.
//
// These narrow root-facing ports group the existing datum-engine
// collaborators behind one boundary each so runJob orchestration can be
// exercised with a single datum-planning or datum-execution fake while the
// production adapters delegate to the existing prepared-input, dedup,
// environment, worker-dispatch, and datum-attempt implementations. The
// shared dedup table, persisted record fields, and phase ordering remain
// owned by the existing daemon collaborators.

import "time"

// datumPlanningService is the coordination seam for one job's datum
// planning: materializing the frozen input bindings and enumerating the
// datum set, then applying dedup and replay selection against the single
// shared dedup table.
type datumPlanningService interface {
	Prepare(pl pipelineRec, rec *jobRec) (*preparedJobInputs, error)
	Plan(pl pipelineRec, rec *jobRec, inputs *preparedJobInputs) *dedupPlan
}

// datumExecutionService is the coordination seam for one job's datum
// execution: building the per-job execution context and environment,
// dispatching the todo datums through the bounded worker pool, and
// recording the observed image digest.
type datumExecutionService interface {
	BuildEnvironment(pl pipelineRec, id, outDir, outCommit string, inputs *preparedJobInputs, plan *dedupPlan, rj *runningJob, place jobPlacement) (*jobExec, string)
	Dispatch(jx *jobExec, todo []datum) bool
	ApplyImageDigest(rec *jobRec, jx *jobExec)
}

// datumAttemptRunner executes one attempt of a single datum, preserving
// the local/remote selection, per-attempt staging, timeout, and retry
// evidence owned by the datum engine.
type datumAttemptRunner interface {
	RunAttempt(jx *jobExec, dt datum, index, attempt int, started time.Time, worker int) (outcome, reason string, files []fileRef)
}

// daemonDatumPlanningService is the production datum planning adapter over
// the existing input-preparer and dedup-planner collaborators.
type daemonDatumPlanningService struct{ d *daemon }

func (s daemonDatumPlanningService) Prepare(pl pipelineRec, rec *jobRec) (*preparedJobInputs, error) {
	return daemonJobInputPreparer{d: s.d}.Prepare(pl, rec)
}

func (s daemonDatumPlanningService) Plan(pl pipelineRec, rec *jobRec, inputs *preparedJobInputs) *dedupPlan {
	return daemonJobDedupPlanner{d: s.d}.Plan(pl, rec, inputs)
}

// daemonDatumExecutionService is the production datum execution adapter
// over the existing environment provisioner and worker dispatcher.
type daemonDatumExecutionService struct{ d *daemon }

func (s daemonDatumExecutionService) BuildEnvironment(pl pipelineRec, id, outDir, outCommit string, inputs *preparedJobInputs, plan *dedupPlan, rj *runningJob, place jobPlacement) (*jobExec, string) {
	return daemonJobEnvironmentProvisioner{d: s.d}.Build(pl, id, outDir, outCommit, inputs, plan, rj, place)
}

func (s daemonDatumExecutionService) Dispatch(jx *jobExec, todo []datum) bool {
	return daemonJobWorkerDispatcher{d: s.d}.Dispatch(jx, todo)
}

func (s daemonDatumExecutionService) ApplyImageDigest(rec *jobRec, jx *jobExec) {
	daemonJobWorkerDispatcher{d: s.d}.ApplyImageDigest(rec, jx)
}

// daemonDatumAttemptRunner is the production adapter over the datum
// engine's one-attempt execution.
type daemonDatumAttemptRunner struct{ d *daemon }

func (r daemonDatumAttemptRunner) RunAttempt(jx *jobExec, dt datum, index, attempt int, started time.Time, worker int) (outcome, reason string, files []fileRef) {
	return r.d.runDatumAttempt(jx, dt, index, attempt, started, worker)
}

// datumPlanning returns the daemon's production datum planning service.
func (d *daemon) datumPlanning() datumPlanningService {
	return daemonDatumPlanningService{d: d}
}

// datumExecution returns the daemon's production datum execution service.
func (d *daemon) datumExecution() datumExecutionService {
	return daemonDatumExecutionService{d: d}
}

// datumAttempts returns the daemon's production datum attempt runner.
func (d *daemon) datumAttempts() datumAttemptRunner {
	return daemonDatumAttemptRunner{d: d}
}

// legacyDatumPlanningService composes the legacy per-phase collaborator
// fields (still injectable by orchestration tests) with production
// fallbacks for any phase left unset.
type legacyDatumPlanningService struct {
	inputs   jobInputPreparer
	dedup    jobDedupPlanner
	fallback datumPlanningService
}

func (s legacyDatumPlanningService) Prepare(pl pipelineRec, rec *jobRec) (*preparedJobInputs, error) {
	if s.inputs != nil {
		return s.inputs.Prepare(pl, rec)
	}
	return s.fallback.Prepare(pl, rec)
}

func (s legacyDatumPlanningService) Plan(pl pipelineRec, rec *jobRec, inputs *preparedJobInputs) *dedupPlan {
	if s.dedup != nil {
		return s.dedup.Plan(pl, rec, inputs)
	}
	return s.fallback.Plan(pl, rec, inputs)
}

// legacyDatumExecutionService composes the legacy environment/dispatch
// collaborator fields with production fallbacks for any phase left unset.
type legacyDatumExecutionService struct {
	environment jobEnvironmentProvisioner
	dispatch    jobWorkerDispatcher
	fallback    datumExecutionService
}

func (s legacyDatumExecutionService) BuildEnvironment(pl pipelineRec, id, outDir, outCommit string, inputs *preparedJobInputs, plan *dedupPlan, rj *runningJob, place jobPlacement) (*jobExec, string) {
	if s.environment != nil {
		return s.environment.Build(pl, id, outDir, outCommit, inputs, plan, rj, place)
	}
	return s.fallback.BuildEnvironment(pl, id, outDir, outCommit, inputs, plan, rj, place)
}

func (s legacyDatumExecutionService) Dispatch(jx *jobExec, todo []datum) bool {
	if s.dispatch != nil {
		return s.dispatch.Dispatch(jx, todo)
	}
	return s.fallback.Dispatch(jx, todo)
}

func (s legacyDatumExecutionService) ApplyImageDigest(rec *jobRec, jx *jobExec) {
	if s.dispatch != nil {
		s.dispatch.ApplyImageDigest(rec, jx)
		return
	}
	s.fallback.ApplyImageDigest(rec, jx)
}

// datumPlanningServiceFor returns the orchestrator's configured datum
// planning service, preserving the legacy per-phase test seams when any
// are set.
func (o *jobOrchestrator) datumPlanningServiceFor() datumPlanningService {
	if o.inputs != nil || o.dedup != nil {
		return legacyDatumPlanningService{
			inputs:   o.inputs,
			dedup:    o.dedup,
			fallback: daemonDatumPlanningService{d: o.daemon},
		}
	}
	if o.datumPlanning != nil {
		return o.datumPlanning
	}
	return daemonDatumPlanningService{d: o.daemon}
}

// datumExecutionServiceFor returns the orchestrator's configured datum
// execution service, preserving the legacy per-phase test seams when any
// are set.
func (o *jobOrchestrator) datumExecutionServiceFor() datumExecutionService {
	if o.environment != nil || o.dispatch != nil {
		return legacyDatumExecutionService{
			environment: o.environment,
			dispatch:    o.dispatch,
			fallback:    daemonDatumExecutionService{d: o.daemon},
		}
	}
	if o.datumExecution != nil {
		return o.datumExecution
	}
	return daemonDatumExecutionService{d: o.daemon}
}
