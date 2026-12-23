package main

// Run-job orchestration.
//
// runJob owns the ordered coordination of one job — queue admission,
// input preparation, placement, execution environment provisioning, worker
// dispatch, output handling, and terminal settlement — and nothing else.
// Each distinct responsibility is an explicit collaborator interface below;
// the production implementations are the thin daemon adapters at the bottom
// of this file. The collaborators share the single job record and execution
// context the orchestrator hands them, so there is no second copy of job
// state and no daemon global leaking into an extracted package.

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"sandman/client"
	"sandman/internal/execution"
	"sandman/internal/jobs"
	"sandman/internal/project"
	"sandman/internal/quality"
	"sandman/internal/store"
)

// preparedJobInputs is the immutable input a job executes against: its
// normalized sides, frozen heads, resolved views, log datum set, and the
// enumerated datum set with content hashes.
type preparedJobInputs struct {
	Sides     []client.Input
	TopHeads  []client.Commit
	Views     map[string]map[string]store.ViewEntry
	Bindings  []inputBinding
	LogDatums []datumRef
	Datums    []datum
}

// jobInputPreparer materializes the job's frozen execution request into
// views/heads and enumerates the datum set (including union, join, group,
// cross, and chunking semantics) with its content hashes.
type jobInputPreparer interface {
	Prepare(pl pipelineRec, rec *jobRec) (*preparedJobInputs, error)
}

// dedupPlan is the job's execution plan over the pipeline's dedup table:
// the table itself (shared with the live execution context so the merge and
// settlement see one map), the datums still to run, and the carried-forward
// skipped set.
type dedupPlan struct {
	Table   map[string]datumState
	Todo    []datum
	Skipped map[string]bool
	// Policy is the job's effective side-effect policy, Identity its
	// recorded execution identity, DedupNamespace the isolated cache
	// namespace for historical jobs ("" for live), and Err any dispatch-time
	// policy/carried-output verification failure that must settle the job
	// before execution.
	Policy         *client.SideEffectPolicy
	Identity       client.ExecutionIdentity
	DedupNamespace string
	Err            error
	// Decisions records the cache/reuse decision observed for each datum
	// when this plan ran. Finalization stamps each decision onto the job's
	// immutable DatumResults so historical explanation reads observed
	// execution-time evidence instead of reconstructing it.
	Decisions map[string]datumCacheDecision
}

// datumDecision builds a recorded decision, carrying the prior durable
// result still visible in the cache table at planning time.
func datumDecision(reason, source string, prior *datumState) datumCacheDecision {
	dec := datumCacheDecision{Reason: reason, Source: source}
	if prior != nil {
		dec.PreviousOutcome = prior.Outcome
		dec.PreviousOutputCommit = firstNonEmpty(prior.OutputCommit, prior.CarriedFromOutputCommit)
	}
	return dec
}

// jobDedupPlanner applies dedup and replay selection to a prepared datum
// set, records the per-datum skipped state on the job, seeds placeholder
// input records, and returns the shared dedup table plus the todo set.
type jobDedupPlanner interface {
	Plan(pl pipelineRec, rec *jobRec, inputs *preparedJobInputs) *dedupPlan
}

// jobPlacement is the placement outcome for one job: the host and GPU
// devices assigned to its lifetime (Release frees them), or Cancelled when
// a cancel arrived while the job was waiting for capacity.
type jobPlacement struct {
	Host      *execHost
	Gpus      []int
	Cancelled bool
	Release   func()
}

// jobPlacer resolves the job's execution participant: the control-plane
// daemon by default, or a registered host satisfying its placement label
// and GPU request. It blocks while no host satisfies the request, surfacing
// the outage on the pipeline and stopping when the job is cancelled.
type jobPlacer interface {
	Place(pl pipelineRec, rj *runningJob, rec *jobRec) jobPlacement
}

// jobEnvironmentProvisioner builds the per-job execution context and its
// environment: job env vars, pipeline env/volume customization, and secret
// bindings (files and env). A non-empty failure reason is a provisioning
// failure the job settles with an empty published output.
type jobEnvironmentProvisioner interface {
	Build(pl pipelineRec, id, outDir, outCommit string, inputs *preparedJobInputs, plan *dedupPlan, rj *runningJob, place jobPlacement) (*jobExec, string)
}

// jobWorkerDispatcher executes the job's todo datums through the bounded
// worker pool and records the immutable image digest observed by execution.
type jobWorkerDispatcher interface {
	Dispatch(jx *jobExec, todo []datum) bool
	ApplyImageDigest(rec *jobRec, jx *jobExec)
}

// jobDeadline arms the whole-job timeout, returning the stop function for
// the timer (nil when no timeout is configured or it cannot be parsed).
type jobDeadline interface {
	Arm(pl pipelineRec, rj *runningJob) func()
}

// jobQuotaAdmission evaluates resource quotas before a job runs. It returns
// a release function once admitted (nil when unenforced), the structured
// decision to persist on the job, or an error (quota refusal or cancelled
// queue wait).
type jobQuotaAdmission interface {
	Acquire(pl pipelineRec, rec *jobRec, rj *runningJob) (func(), *client.JobQuotaDecision, error)
}

// jobDiskPressureGate checks disk-pressure admission before quotas. A
// critical-pressure refusal fails the job with structured evidence.
type jobDiskPressureGate interface {
	Check(pl pipelineRec, rec *jobRec) error
}

// jobOutputHandler owns the job's output revision assembly: opening the
// output commit, merging datum contributions into the staging directory,
// checking output-repository presence, and recognizing a missing output
// repository error.
type jobOutputHandler interface {
	StartOutputCommit(pl pipelineRec, rec *jobRec) (client.Commit, error)
	IsRepoMissing(err error) bool
	Merge(jx *jobExec, datums []datum, skipped map[string]bool) error
	HasStagedOutput(outDir string) bool
	OutputRepoPresent(pl pipelineRec) error
	RetainOutputCommit(open client.Commit, outDir, reason string) error
	AbandonOutputCommit(open client.Commit, reason string) error
	QuarantinePartialOutput(ctx context.Context, pl pipelineRec, rec *jobRec, outDir string) (client.Commit, *client.QualityQuarantineEvidence, error)
}

// jobSettlement is the job's terminal-state collaborator. The production
// implementation wraps internal/jobs.Settlement; the orchestrator reaches
// every terminal transition through this interface so settlement ordering,
// idempotence, and publication policy remain owned in one place.
type jobSettlement interface {
	Fail(reason, stage string) error
	Kill(stage string) error
	Killed(reason, stage string) error
	SetExecutionContext(ctx context.Context, deadline func() (bool, string))
	ConfigureOutput(dedup map[string]datumState, datums []datum)
	PropagatedFailure(reason string, killed bool)
	ZeroDatumSuccess() error
	FailAndPublishEmpty(open client.Commit, reason, stage, saveDedupStage string)
	MergeFailure(open client.Commit, reason string)
	ExecutionFailure(open client.Commit, killed bool, reason string, mergePartial func() bool)
	SuccessOutput(open client.Commit, killed bool)
	NotifyStats()
}

// jobSettlementFactory creates one job's settlement over its record, output
// directory, and the daemon's settlement hooks.
type jobSettlementFactory interface {
	New(pl pipelineRec, rec *jobRec, outDir string) jobSettlement
}

// jobSlotGate is the per-pipeline serialization gate handed to a running
// job. Enter blocks until the job owns the slot (false if cancelled while
// queued); Release passes the slot to the next waiter.
type jobSlotGate interface {
	Enter(rj *runningJob) bool
	Release()
}

// jobLifecycle is the daemon's durable-record and live-registry seam for
// runJob: job scratch paths, record persistence, gate acquisition, live
// execution context attachment, running-handle/standby cleanup, and the
// output-repository pipeline failure marker.
type jobLifecycle interface {
	JobDir(id string) string
	Gate(pipeline string) jobSlotGate
	Persist(rec *jobRec, stage string) error
	Unregister(id string, rj *runningJob)
	StandbySettle(pipeline string)
	SetJobExec(id string, jx *jobExec)
	MarkPipelineFailed(pipeline, reason string)
	RecordQuality(pipeline string, quality *client.JobQuality)
}

// jobOrchestrator is the complete collaborator set of one runJob call. It
// holds no job state of its own; every collaborator reads and writes the
// job record, prepared inputs, execution context, and dedup table the
// orchestration flow hands it.
type jobOrchestrator struct {
	daemon      *daemon
	lifecycle   jobLifecycle
	settlements jobSettlementFactory
	placement   jobPlacer
	inputs      jobInputPreparer
	dedup       jobDedupPlanner
	environment jobEnvironmentProvisioner
	outputs     jobOutputHandler
	dispatch    jobWorkerDispatcher
	// datumPlanning and datumExecution are the coordinated datum-phase
	// service seams. The legacy per-phase fields above remain injectable
	// test seams and take precedence when set.
	datumPlanning  datumPlanningService
	datumExecution datumExecutionService
	deadline       jobDeadline
	quality        jobQualityEvaluator
	quota          jobQuotaAdmission
	diskPressure   jobDiskPressureGate
	planner        jobExecutionPlanner
}

func (d *daemon) newJobOrchestrator() *jobOrchestrator {
	return &jobOrchestrator{
		daemon:         d,
		lifecycle:      daemonJobLifecycle{d: d},
		settlements:    daemonJobSettlementFactory{d: d},
		placement:      daemonJobPlacer{d: d},
		outputs:        daemonJobOutputHandler{d: d},
		datumPlanning:  daemonDatumPlanningService{d: d},
		datumExecution: daemonDatumExecutionService{d: d},
		deadline:       daemonJobDeadline{d: d},
		quality:        daemonJobQualityEvaluator{d: d},
		quota:          daemonJobQuota{d: d},
		diskPressure:   daemonJobDiskPressure{d: d},
		planner:        d.jobPlanner(),
	}
}

// executionPlanner returns the planner seam, defaulting to the production
// adapter when an orchestrator is assembled directly in a test.
func (o *jobOrchestrator) executionPlanner() jobExecutionPlanner {
	if o.planner != nil {
		return o.planner
	}
	return defaultJobExecutionPlanner()
}

// Run executes one job's orchestration flow in its required order:
//
//	queue admission → durable record transitions → placement →
//	input preparation → output-commit open → dedup/replay plan →
//	environment provisioning → worker dispatch → output merge →
//	output-repository check → terminal settlement → stats notification.
//
// The defers registered at the top always release the live running handle,
// the standby activation, the pipeline gate, placement devices, and the
// whole-job timer, including every early failure path.
func (o *jobOrchestrator) Run(pl pipelineRec, heads []client.Commit, id, propagated string, pre *jobRec, rj *runningJob) {
	dir := o.lifecycle.JobDir(id)
	outDir := filepath.Join(dir, "out")

	planner := o.executionPlanner()
	rec := pre
	var planErr error
	if rec == nil {
		rec, planErr = planner.NewRecord(pl, heads, id, execution.ModeNormal, jobPlanOptions{})
	} else if err := planner.ValidateLoaded(rec); err != nil {
		planErr = err
	}
	if rec == nil {
		// The plan build failed before a record existed; keep a minimal
		// record so the failure settles durably through normal settlement.
		rec = &jobRec{ID: id, Pipeline: pl.Pipeline.Name, State: stateQueued,
			Started: now(), Version: pl.Version, SpecCommit: pl.SpecCommit,
			Transform: pl.Pipeline.Transform, Input: pl.Pipeline.Input}
	}
	if planErr == nil && rec.ExecutionPlan != nil {
		if err := planner.VerifyPipeline(rec, pl); err != nil {
			planErr = err
		} else {
			// Dispatch uses the plan's frozen output branch.
			pl.Pipeline.OutputBranch = rec.ExecutionPlan.OutputBranch
		}
	}
	policy, policyErr := resolveJobSideEffectPolicy(rec, pl)
	historical := jobIsHistoricalRec(rec) || policy.Historical

	// the defers must register before any failure path: spawnJob already
	// put the job in the running map, and an early return without them
	// leaks the running handle (a later cancel waits 30s and errors) and
	// the standby activation count (the pipeline never returns to standby).
	// Historical executions never mutate live pipeline standby state.
	defer o.lifecycle.Unregister(id, rj)
	if !historical {
		// a standby pipeline returns to standby once its work settles; the
		// defer covers every terminal path (success, failure, killed)
		defer o.lifecycle.StandbySettle(pl.Pipeline.Name)
	}
	// Every terminal path must leave an immutable assessment linked on the
	// job record, including early settlement failures and interrupted
	// propagated-failure paths.
	defer func() {
		if o.daemon == nil || !terminalJobState(rec.State) || rec.AssessmentID != "" {
			return
		}
		rec.assessmentDeferred = false
		if err := o.daemon.saveJob(rec); err != nil {
			log.Printf("job %s: revision assessment finalization: %v", rec.ID, err)
		}
	}()
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		log.Printf("job %s (%s): create output directory: %v", id, pl.Pipeline.Name, err)
		return
	}

	settlement := o.settlements.New(pl, rec, outDir)

	// Phase timeouts and timing. Explicit phase timeout fields arm per-phase
	// watchdogs; unset phases stay governed by the whole-job jobTimeout/
	// totalTimeout deadline so existing job_timeout evidence semantics are
	// unchanged. Phase boundary timestamps are durable on the job record and
	// projected into JobPhases by the job/explain APIs.
	var explicitTimeouts client.Transform
	if pl.Pipeline.Transform != nil {
		explicitTimeouts = *pl.Pipeline.Transform
	}
	noopStop := func() {}
	stopWaiting, stopPlacement, stopPreparation, stopEvaluation, stopPublication := noopStop, noopStop, noopStop, noopStop, noopStop
	armPhase := func(phase, configured string, base time.Time) func() {
		if rj == nil || configured == "" {
			return noopStop
		}
		dur, err := time.ParseDuration(configured)
		if err != nil || dur <= 0 {
			return noopStop
		}
		deadlineAt := base.Add(dur)
		var mu sync.Mutex
		active := true
		var timer *time.Timer
		stop := func() {
			mu.Lock()
			active = false
			if timer != nil {
				timer.Stop()
			}
			mu.Unlock()
		}
		timer = time.AfterFunc(time.Until(deadlineAt), func() {
			mu.Lock()
			if !active {
				mu.Unlock()
				return
			}
			active = false
			mu.Unlock()
			rj.markPhaseTimedOut(phase, configured, deadlineAt.UTC().Format(time.RFC3339Nano))
			if o.daemon != nil && o.daemon.runner != nil {
				for _, n := range rj.containerNames() {
					_ = o.daemon.runner.Kill(n)
				}
			}
		})
		return stop
	}
	beginPublication := func() {
		if rec.PublicationStarted != "" {
			return
		}
		stopPreparation()
		stopEvaluation()
		if rec.PreparationStarted != "" && rec.PreparationFinished == "" {
			rec.PreparationFinished = now()
		}
		if rec.EvaluationStarted != "" && rec.EvaluationFinished == "" {
			rec.EvaluationFinished = now()
		}
		rec.PublicationStarted = now()
		stopPublication = armPhase("publication", explicitTimeouts.PublicationTimeout, time.Now())
	}
	beginEvaluation := func() {
		stopPreparation()
		if rec.PreparationStarted != "" && rec.PreparationFinished == "" {
			rec.PreparationFinished = now()
		}
		if rec.EvaluationStarted == "" {
			rec.EvaluationStarted = now()
			stopEvaluation = armPhase("evaluation", explicitTimeouts.EvaluationTimeout, time.Now())
		}
	}
	endEvaluation := func() {
		stopEvaluation()
		if rec.EvaluationStarted != "" && rec.EvaluationFinished == "" {
			rec.EvaluationFinished = now()
		}
	}
	defer func() {
		stopWaiting()
		stopPlacement()
		stopPreparation()
		stopEvaluation()
		stopPublication()
	}()
	settleFail := func(reason, stage string) error {
		beginPublication()
		return settlement.Fail(reason, stage)
	}
	fail := func(reason string) bool {
		// internal/jobs records the terminal failure durably; persistJob
		// logged the failure and recorded it on the pipeline when possible,
		// so a false result reports that the terminal record is not durable.
		return settleFail(reason, "terminal failure") == nil
	}

	// deadlineExpired reports whole-job deadline expiration and stamps the
	// deterministic timeout evidence on the job record once. A context
	// deadline observed before the coordinator timer callback also marks
	// the handle timed out so evidence and state agree.
	deadlineExpired := func() (bool, string) {
		if rj == nil {
			return false, ""
		}
		if !rj.timedOut.Load() && errors.Is(rj.context().Err(), context.DeadlineExceeded) {
			rj.markTimedOut("coordinator")
		}
		if !rj.timedOut.Load() {
			return false, ""
		}
		if !rec.TimedOut {
			if o.daemon != nil {
				o.daemon.runtime().deadlineExpiredTotal.Add(1)
			}
			rec.TimedOut = true
			rec.Timeout = rj.timeoutEvidence()
		} else if rec.Timeout == nil {
			rec.Timeout = rj.timeoutEvidence()
		}
		why := ""
		if rec.Timeout != nil {
			why = rec.Timeout.Reason
		}
		if why == "" {
			why = "job_timeout: execution deadline exceeded"
		}
		return true, why
	}
	settlement.SetExecutionContext(rj.context(), deadlineExpired)

	cancelled := func() bool {
		return rj != nil && rj.cancelled.Load() && !rj.timedOut.Load()
	}

	abandonOutput := func(open client.Commit, reason string) {
		if open.ID == "" {
			return
		}
		if err := o.outputs.AbandonOutputCommit(open, reason); err != nil {
			log.Printf("job %s (%s): abandon managed output commit %s: %v", id, pl.Pipeline.Name, open.ID, err)
		}
	}

	recordQuality := func() {
		if rec.Quality == nil || historical || rec.Manual || !policy.AllowsPipelineStateMutations() {
			return
		}
		o.lifecycle.RecordQuality(pl.Pipeline.Name, cloneJobQuality(rec.Quality))
	}

	setQualityRejectionOutcome := func() {
		pub := client.PublicationOutcomeSuppressed
		if rec.Quality != nil && rec.Quality.Quarantined {
			pub = client.PublicationOutcomeQuarantined
		}
		setJobPublicationOutcome(rec, pub, "", "quality gate failed")
		if pub == client.PublicationOutcomeQuarantined && rec.Quality != nil && rec.Quality.Quarantine != nil {
			cp := *rec.Quality.Quarantine
			rec.Outcome.Quarantine = &cp
		}
	}

	// settleTimeoutWithOutput applies deterministic timeout precedence over
	// quality/egress/settlement outcomes once an output commit is open:
	// terminal state is killed, timeout evidence is durable, and the killed
	// output publishes the all-or-nothing empty revision.
	settleTimeoutWithOutput := func(open client.Commit) bool {
		expired, why := deadlineExpired()
		if !expired {
			return false
		}
		beginPublication()
		setJobPublicationOutcome(rec, client.PublicationOutcomePublished, "", why)
		settlement.ExecutionFailure(open, true, "", nil)
		return true
	}
	settleTimeoutNoOutput := func() bool {
		expired, why := deadlineExpired()
		if !expired {
			return false
		}
		beginPublication()
		setJobPublicationOutcome(rec, client.PublicationOutcomeSuppressed, "", why)
		_ = settlement.Killed(why, "timeout")
		return true
	}
	settleCancelledWithOutput := func(open client.Commit) bool {
		if !cancelled() {
			return false
		}
		beginPublication()
		setJobPublicationOutcome(rec, client.PublicationOutcomePublished, "", "job cancelled")
		settlement.ExecutionFailure(open, true, "", nil)
		return true
	}
	settleCancelledNoOutput := func() bool {
		if !cancelled() {
			return false
		}
		beginPublication()
		setJobPublicationOutcome(rec, client.PublicationOutcomeSuppressed, "", "job cancelled")
		_ = settlement.Kill("cancelled")
		return true
	}
	if planErr != nil {
		// A plan that cannot be reconciled with the dispatched pipeline
		// snapshot fails explicitly before any side effect; never fall back
		// to the current pipeline definition.
		_ = settlement.Fail(planErr.Error(), "execution plan mismatch")
		return
	}
	if policyErr != nil {
		// Structured policy mismatch surfaces before any output or resource
		// side effect; settlement persistence for historical records never
		// mutates the live pipeline.
		_ = settlement.Fail(policyErr.Error(), "side-effect policy mismatch")
		return
	}
	if rec.SideEffects == nil {
		p := policy
		rec.SideEffects = &p
	}
	waitBase := time.Now()
	if t, err := time.Parse(time.RFC3339Nano, rec.Started); err == nil {
		waitBase = t
	}
	stopWaiting = armPhase("waiting", explicitTimeouts.QueueTimeout, waitBase)
	if err := o.lifecycle.Persist(rec, "queued"); err != nil {
		// Without a durable request record the job cannot run or be
		// recovered; persistJob already made the failure observable.
		return
	}

	// Disk-pressure admission pause: evaluated after the queued record is
	// durable and before quota admission; critical pressure fails the job
	// with a structured decision and never starts execution.
	if propagated == "" && o.diskPressure != nil {
		if err := o.diskPressure.Check(pl, rec); err != nil {
			_ = settlement.Fail(err.Error(), "disk pressure admission")
			return
		}
	}

	// Resource quota admission: fleet/project/pipeline limits are evaluated
	// after the queued record is durable and before the per-pipeline gate,
	// so a queued/refused decision is observable and a refusal settles with
	// a structured reason. A cancel while waiting in queue mode settles the
	// job killed without running. Propagated-failure stages never execute
	// and are not admitted against quotas.
	if propagated == "" {
		qrelease, qdecision, qerr := o.quota.Acquire(pl, rec, rj)
		if qdecision != nil {
			rec.Quota = qdecision
		}
		if qerr != nil {
			if errors.Is(qerr, errQuotaWaitCancelled) {
				if settleTimeoutNoOutput() {
					return
				}
				if _, err := os.Stat(filepath.Join(dir, "job.json")); err == nil {
					if err := settlement.Kill("cancelled while queued"); err != nil {
						return
					}
				}
				return
			}
			_ = settlement.Fail(qerr.Error(), "quota admission")
			return
		}
		if qrelease != nil {
			defer qrelease()
		}
	}

	// Per-pipeline serialization: one job at a time, in spawn order — the
	// record is already saved, so a queued job is visible and cancellable.
	// A cancel that arrived while queued settles the job killed without
	// doing any work and passes the slot on.
	gate := o.lifecycle.Gate(pl.Pipeline.Name)
	if !gate.Enter(rj) {
		stopWaiting()
		if settleTimeoutNoOutput() {
			return
		}
		if _, err := os.Stat(filepath.Join(dir, "job.json")); err == nil {
			// the record may have been deleted while the job was queued
			// (deleteJob removes the whole job directory); never resurrect
			if err := settlement.Kill("cancelled while queued"); err != nil {
				return
			}
		}
		return
	}
	defer gate.Release()

	// the slot is ours: the queued record becomes running
	rec.State = stateRunning
	if err := o.lifecycle.Persist(rec, "running"); err != nil {
		fail("persist running state: " + err.Error())
		return
	}

	if propagated != "" {
		// an upstream stage failed, so this stage fails too — recorded,
		// never executed. The empty output commit keeps the DAG's commits
		// continuous, so the failure reaches every downstream stage and the
		// flush can walk the chain. Its output is still a revision (notified
		// unless cancelled/manual); internal/jobs owns the state recording
		// and empty-output publication ordering.
		settlement.PropagatedFailure(propagated, rj.cancelled.Load())
		return
	}

	// Execution evidence: the gate has handed this job its slot and the job
	// will now do work, so this — not Started, which is queue entry — is
	// the real execution start. Stamped after the propagated-failure
	// short-circuit because that job never executed: its record keeps
	// ExecutionStarted empty (explicit unknown) rather than fabricating a
	// zero-length execution.
	stopWaiting()
	rec.ExecutionStarted = now()
	rec.PlacementStarted = rec.ExecutionStarted
	if err := o.lifecycle.Persist(rec, "execution start"); err != nil {
		fail("persist execution start: " + err.Error())
		return
	}
	placementBase := time.Now()
	if t, err := time.Parse(time.RFC3339Nano, rec.PlacementStarted); err == nil {
		placementBase = t
	}
	stopPlacement = armPhase("placement", explicitTimeouts.PlacementTimeout, placementBase)

	place := o.placement.Place(pl, rj, rec)
	stopPlacement()
	rec.PlacementFinished = now()
	if place.Release != nil {
		// the job's devices are its own for its lifetime: release them on
		// every exit from Run (success, failure, kill, propagated)
		defer place.Release()
	}
	if place.Cancelled {
		if settleTimeoutNoOutput() {
			return
		}
		if err := settlement.Kill("cancelled while unplaced"); err != nil {
			return
		}
		return
	}
	rec.PreparationStarted = now()
	stopPreparation = armPhase("preparation", explicitTimeouts.PreparationTimeout, time.Now())

	datumPlanner := o.datumPlanningServiceFor()
	datumExecutor := o.datumExecutionServiceFor()
	inputs, err := datumPlanner.Prepare(pl, rec)
	if err != nil {
		fail(err.Error())
		return
	}
	for _, dt := range inputs.Datums {
		rec.DatumIDs = append(rec.DatumIDs, dt.ID)
	}
	if err := o.lifecycle.Persist(rec, "datum ids"); err != nil {
		fail("persist datum ids: " + err.Error())
		return
	}
	// the datum set for log filters is the materialized top sides' full
	// input files; cross jobs filter by their sides' files.
	rec.Datums = inputs.LogDatums
	if err := o.lifecycle.Persist(rec, "datum set"); err != nil {
		fail("persist datum set: " + err.Error())
		return
	}

	// The shared whole-job deadline starts before output preparation so the
	// same cancellation/deadline context reaches transform dispatch, output
	// merge, quality evaluation, quarantine, egress, and settlement.
	if stopDeadline := o.deadline.Arm(pl, rj); stopDeadline != nil {
		defer stopDeadline()
	}
	settlement.SetExecutionContext(rj.context(), deadlineExpired)

	// A job whose inputs enumerate no datums never opens an output commit
	// (an empty wave must not propagate through the DAG), but a declared
	// quality contract still governs whether the empty result is acceptable:
	// minDatums/minFiles/requiredPaths/checks are evaluated against the empty
	// staged output and persisted as durable evidence before success
	// settlement. Only a pipeline with no declared quality contract keeps the
	// historical zero-datum success path unchanged. The zero-datum outcome
	// (legitimate empty, unresolved pairing, configured-empty allowance, or
	// violation) is classified and persisted with the job.
	if len(inputs.Datums) == 0 {
		if settleTimeoutNoOutput() || settleCancelledNoOutput() {
			return
		}
		beginEvaluation()
		var gate qualityGateResult
		if o.quality != nil {
			gate = evaluateJobQualityGate(rj.context(), o.quality, pl, rec, outDir)
		}
		endEvaluation()
		// Deterministic timeout/cancellation precedence: an interrupted
		// zero-datum quality evaluation settles killed with timeout
		// evidence, never as a quality rejection.
		if settleTimeoutNoOutput() || settleCancelledNoOutput() {
			return
		}
		beginPublication()
		outcome := quality.ClassifyZeroDatum(zeroDatumInput(pl, rec, inputs, gate.Report, gate.Declared, gate.Err))
		if err := quality.SaveZeroDatumOutcome(dir, outcome); err != nil {
			log.Printf("job %s (%s): persist zero-datum outcome: %v", id, pl.Pipeline.Name, err)
		}
		if gate.Failed {
			reason := quality.AnnotateZeroDatumQualityReason(gate.Reason, outcome)
			if rec.Quality != nil {
				rec.Quality.Reason = reason
			}
			setQualityRejectionOutcome()
			if err := settlement.Fail(reason, "quality failure"); err == nil {
				recordQuality()
			}
			return
		}
		if gate.Declared && rec.Quality != nil {
			rec.Quality.Reason = outcome.Description()
		}
		setJobPublicationOutcome(rec, client.PublicationOutcomeSuppressed, "", "zero-datum job opened no output revision")
		beginPublication()
		if err := settlement.ZeroDatumSuccess(); err != nil {
			return
		}
		if gate.Declared && rec.State == stateSuccess {
			recordQuality()
		}
		return
	}

	outCommit, err := o.outputs.StartOutputCommit(pl, rec)
	if err != nil {
		fail("start output commit: " + err.Error())
		if o.outputs.IsRepoMissing(err) && policy.AllowsPipelineStateMutations() {
			// the output repository vanished: the pipeline fails with
			// a recorded reason and stops scheduling (historical executions
			// isolate live pipeline state/health).
			o.lifecycle.MarkPipelineFailed(pl.Pipeline.Name, "output repository missing")
		}
		return
	}
	rec.OutputCommit = outCommit.ID
	if err := o.lifecycle.Persist(rec, "output commit"); err != nil {
		fail("persist output commit: " + err.Error())
		return
	}

	// Dedup and replay selection over the prepared datum set. The plan
	// holds the single shared dedup table the rest of the job reads and
	// updates.
	plan := datumPlanner.Plan(pl, rec, inputs)
	if plan.Err != nil {
		// Dispatch-time policy or carried-output verification failure:
		// close the already-open output commit without executing anything.
		beginPublication()
		settlement.FailAndPublishEmpty(outCommit, plan.Err.Error(), "side-effect policy mismatch", "")
		return
	}
	if plan.Policy != nil {
		policy = *plan.Policy
	}
	if rec.ExecutionIdentity == nil && plan.Identity.Key() != "" {
		ident := plan.Identity
		rec.ExecutionIdentity = &ident
	}

	// Terminal settlement hooks: statistics and egress run after the output
	// revision is durable but before downstream notification (inside
	// internal/jobs); the dedup table is rebuilt best-effort.
	settlement.ConfigureOutput(plan.Table, inputs.Datums)

	jx, envFailure := datumExecutor.BuildEnvironment(pl, id, outDir, outCommit.ID, inputs, plan, rj, place)
	if envFailure != "" {
		// validated at creation; reaching here is a provisioning failure;
		// the empty output is still a terminal revision (provenance and
		// downstream notification), not a silently dropped commit
		beginPublication()
		settlement.FailAndPublishEmpty(outCommit, envFailure, "terminal failure", "")
		return
	}
	// the live execution context is visible to the datum API (a restart
	// aborts a datum's processing and re-runs it from scratch) while the
	// job runs; it leaves the registry with the running handle when the
	// job settles
	o.lifecycle.SetJobExec(id, jx)

	// Whole-job deadline: the timer was armed before output preparation, so
	// at the boundary the job is cancelled, its active containers killed,
	// and it settles as killed with deterministic timeout evidence, never as
	// a plain failure. The timer is stopped when the job settles.
	failedAny := datumExecutor.Dispatch(jx, plan.Todo)
	// The datums have run (or were skipped), so the image is local and its
	// immutable digest is observable. A remote worker reported the digest
	// it executed directly; a local container run is resolved once here.
	// Every terminal path below saves the record, carrying the evidence.
	datumExecutor.ApplyImageDigest(rec, jx)

	// Finalize the execution identity with the observed image digest and
	// record each datum's immutable result evidence on the job (used by
	// failed-only replay carry-forward and identity validation).
	identity := plan.Identity
	if identity.Key() == "" {
		identity = computeJobExecutionIdentity(pl, rec)
	}
	if rec.ImageDigest != nil && strings.TrimSpace(*rec.ImageDigest) != "" {
		identity.ImageDigest = strings.TrimSpace(*rec.ImageDigest)
	}
	if identity.Key() != "" {
		ident := identity
		rec.ExecutionIdentity = &ident
	}
	if rec.DatumResults == nil {
		rec.DatumResults = map[string]datumState{}
	}
	for _, dt := range inputs.Datums {
		if _, ok := rec.DatumStates[dt.ID]; !ok {
			rec.DatumStates[dt.ID] = plan.Table[dt.ID].Outcome
		}
		st := plan.Table[dt.ID]
		if !plan.Skipped[dt.ID] {
			st.setExecutionIdentity(identity)
			plan.Table[dt.ID] = st
		}
		if dec, ok := plan.Decisions[dt.ID]; ok {
			decCopy := dec
			if len(dec.MismatchFields) > 0 {
				decCopy.MismatchFields = append([]string{}, dec.MismatchFields...)
			}
			st.CacheDecision = &decCopy
		}
		rec.DatumResults[dt.ID] = st
		switch rec.DatumStates[dt.ID] {
		case stateSuccess:
			rec.Processed++
		case stateRecovered:
			rec.Recovered++
		case stateFailed:
			rec.Failed++
		case stateSkipped:
			rec.Skipped++
		}
	}

	// Deterministic deadline settlement: when the whole-job timer expired,
	// timeout evidence and state=killed take precedence over a late datum
	// success/failure. The killed output is all-or-nothing empty and the
	// defers release the placement lease, quota reservation, gate, and live
	// running handle.
	if settleTimeoutWithOutput(outCommit) {
		return
	}

	if failedAny {
		// Partial-output handling: the declared quality contract is evaluated
		// against the merged partial output and the real failed-datum ratio
		// before any terminal disposition. A failed gate quarantines the
		// partial output only per the effective quarantine policy and
		// suppresses production publication. When the gate passes on a
		// pipeline with a quality block, the configured partialOutput policy
		// decides: "retain" (the conservative default) keeps the revision as
		// a managed unpublished commit without moving the production branch;
		// "quarantine" copies it to the quarantine destination and suppresses
		// production; "publish" explicitly opts into historical normal-branch
		// partial publication. A pipeline with no quality block preserves the
		// historical partial-output publication behavior.
		//
		// A killed job's output stays all-or-nothing empty: stopping a
		// pipeline is not a processing event.
		if settleTimeoutWithOutput(outCommit) {
			return
		}
		if settleCancelledWithOutput(outCommit) {
			return
		}
		reason := failedDatumReason(plan.Table, inputs.Datums)
		merged := false
		if err := o.outputs.Merge(jx, inputs.Datums, plan.Skipped); err != nil {
			reason += "; partial output merge: " + err.Error()
		} else {
			merged = o.outputs.HasStagedOutput(outDir)
		}
		if settleTimeoutWithOutput(outCommit) {
			return
		}
		if settleCancelledWithOutput(outCommit) {
			return
		}
		beginEvaluation()
		var gate qualityGateResult
		if o.quality != nil {
			gate = evaluateJobQualityGate(rj.context(), o.quality, pl, rec, outDir)
		}
		endEvaluation()
		// Deadline/cancellation takes precedence over a quality failure
		// observed while the deadline expired or the job was cancelled.
		if settleTimeoutWithOutput(outCommit) {
			return
		}
		if settleCancelledWithOutput(outCommit) {
			return
		}
		beginPublication()
		if gate.Failed {
			combined := gate.Reason + "; execution: " + reason
			if len(combined) > maxQualityReasonLength {
				combined = combined[:maxQualityReasonLength]
			}
			setQualityRejectionOutcome()
			if err := settlement.Fail(combined, "quality failure"); err == nil {
				recordQuality()
			}
			abandonOutput(outCommit, "quality gate rejected partial output: "+combined)
			return
		}
		if gate.Declared {
			q, qerr := decodePipelineQuality(pl.Pipeline.Quality)
			partialPolicy := project.QualityDefaultPartialOutput
			if qerr == nil && q != nil {
				partialPolicy = project.ResolvePartialOutputPolicy(q)
			}
			switch partialPolicy {
			case project.QualityPartialOutputPublish:
				setJobPublicationOutcome(rec, client.PublicationOutcomePublished, partialPolicy, "partial output published by explicit policy")
				settlement.ExecutionFailure(outCommit, false, reason, func() bool { return merged })
				recordQuality()
			case project.QualityPartialOutputQuarantine:
				_, qev, qerr := o.outputs.QuarantinePartialOutput(rj.context(), pl, rec, outDir)
				if qerr != nil {
					combined := reason + "; partial output quarantine failed: " + qerr.Error()
					if len(combined) > maxQualityReasonLength {
						combined = combined[:maxQualityReasonLength]
					}
					setJobPublicationOutcome(rec, client.PublicationOutcomeSuppressed, partialPolicy, "partial output quarantine failed")
					if err := settlement.Fail(combined, "partial output quarantine failure"); err != nil {
						log.Printf("job %s (%s): persist partial quarantine failure: %v", id, pl.Pipeline.Name, err)
					} else {
						recordQuality()
					}
					abandonOutput(outCommit, "partial output quarantine failed: "+qerr.Error())
					return
				}
				setJobPublicationOutcome(rec, client.PublicationOutcomeQuarantined, partialPolicy, "partial output quarantined by policy")
				if rec.Outcome != nil {
					rec.Outcome.Quarantine = qev
				}
				outReason := reason + "; partial output quarantined by policy"
				if qev != nil && qev.Commit != "" {
					outReason += " (quarantine commit " + qev.Commit + ")"
				}
				if err := settlement.Fail(outReason, "partial output quarantined"); err != nil {
					log.Printf("job %s (%s): persist partial quarantine outcome: %v", id, pl.Pipeline.Name, err)
				} else {
					recordQuality()
				}
				abandonOutput(outCommit, "partial output quarantined by policy: "+reason)
			default:
				partialPolicy = project.QualityPartialOutputRetain
				setJobPublicationOutcome(rec, client.PublicationOutcomeRetained, partialPolicy, "partial output retained by policy")
				if err := settlement.Fail(reason+"; partial output retained by policy (not published)", "partial output retained"); err != nil {
					log.Printf("job %s (%s): persist retained partial outcome: %v", id, pl.Pipeline.Name, err)
				} else {
					recordQuality()
				}
				if err := o.outputs.RetainOutputCommit(outCommit, outDir, "partial output retained by policy: "+reason); err != nil {
					log.Printf("job %s (%s): retain partial output commit %s: %v", id, pl.Pipeline.Name, outCommit.ID, err)
				}
			}
			return
		}
		settlement.ExecutionFailure(outCommit, false, reason, func() bool { return merged })
		if gate.Declared {
			recordQuality()
		}
		return
	}

	// Merge every datum's contribution into the output directory — a
	// processed datum's fresh files, a skipped datum's carried files.
	if err := o.outputs.Merge(jx, inputs.Datums, plan.Skipped); err != nil {
		if settleTimeoutWithOutput(outCommit) || settleCancelledWithOutput(outCommit) {
			return
		}
		beginPublication()
		settlement.MergeFailure(outCommit, "merge output: "+err.Error())
		return
	}
	if settleTimeoutWithOutput(outCommit) || settleCancelledWithOutput(outCommit) {
		return
	}

	// Upload OUT into the output commit in one batch, then finish it (which
	// may trigger downstream pipelines). The output repository may have
	// been force-deleted while the job ran: that fails the job and the
	// pipeline rather than silently resurrecting the repo.
	if err := o.outputs.OutputRepoPresent(pl); err != nil {
		beginPublication()
		settlement.FailAndPublishEmpty(outCommit, "output repository missing: "+err.Error(), "terminal failure", "")
		if policy.AllowsPipelineStateMutations() {
			o.lifecycle.MarkPipelineFailed(pl.Pipeline.Name, "output repository deleted while running")
		}
		return
	}
	// Evaluate declared output-quality checks against the merged staged
	// output and persist the structured report as durable job evidence
	// (<jobDir>/quality.json) before terminal publication. Quarantine/fail
	// policy is applied here: a failing gate records a distinguishable
	// terminal quality failure (with any quarantine commit already durable)
	// and NEVER publishes/replaces the production output revision or
	// notifies downstream. A nil/empty quality declaration is a no-op.
	beginEvaluation()
	var qgate qualityGateResult
	if o.quality != nil {
		qgate = evaluateJobQualityGate(rj.context(), o.quality, pl, rec, outDir)
	}
	endEvaluation()
	if o.quality != nil {
		// Deterministic timeout/cancellation precedence over a quality
		// failure or quarantine observed at the deadline boundary.
		if settleTimeoutWithOutput(outCommit) {
			return
		}
		if settleCancelledWithOutput(outCommit) {
			return
		}
		if qgate.Failed {
			beginPublication()
			setQualityRejectionOutcome()
			if err := settlement.Fail(qgate.Reason, "quality failure"); err == nil {
				recordQuality()
			}
			abandonOutput(outCommit, "quality gate rejected output: "+qgate.Reason)
			return
		}
	}
	qualityDeclared := qgate.Declared
	// The success path's post-publication work (statistics, egress, the
	// terminal success record, dedup) runs inside internal/jobs after the
	// commit is published but before downstream is notified, so a
	// post-publication failure still publishes its provenance and reaches
	// every downstream stage as a failure.
	if settleTimeoutWithOutput(outCommit) {
		return
	}
	if settleCancelledWithOutput(outCommit) {
		return
	}
	beginPublication()
	settlement.SuccessOutput(outCommit, rj.cancelled.Load())
	if qualityDeclared && rec.State == stateSuccess {
		recordQuality()
	}

	// The output commit is a real revision of the output repo: its
	// downstream trigger already ran inside the publication helper (unless
	// this was a manual run, whose output is not a processing wave). The
	// statistics commit is the second wave.
	settlement.NotifyStats()
}

// qualityGateResult is the orchestrator-facing result of evaluating a job's
// declared quality contract. Declared reports whether the pipeline version
// declared a quality block (a decoded report exists); Failed reports whether
// the gate blocks successful/partial publication (a failed check or an
// evaluation/report error, failing closed); Reason is the distinguishable
// terminal failure reason when Failed. rec.Quality carries the compact
// evidence summary and rec's durable quality.json path carries the report.
type qualityGateResult struct {
	Report   quality.Report
	Declared bool
	Failed   bool
	Reason   string
	Err      error
}

// evaluateJobQualityGate evaluates the declared quality contract against the
// staged output and persists the report, recording the compact summary on rec.
// A nil evaluator or an undeclared quality block is a no-op. Evaluation never
// publishes production output; callers settle failure/success explicitly.
func evaluateJobQualityGate(ctx context.Context, ev jobQualityEvaluator, pl pipelineRec, rec *jobRec, outDir string) qualityGateResult {
	var res qualityGateResult
	if ev == nil {
		return res
	}
	var report quality.Report
	var qerr error
	if cev, ok := ev.(contextJobQualityEvaluator); ok {
		if ctx == nil {
			ctx = context.Background()
		}
		report, qerr = cev.EvaluateJobQualityContext(ctx, pl, rec, outDir)
	} else {
		report, qerr = ev.EvaluateJobQuality(pl, rec, outDir)
	}
	res.Report = report
	res.Declared = report.SchemaVersion != 0
	if qerr != nil {
		// A decode or report-persistence error means a quality contract was
		// present/evaluated but failed closed; keep the declared bit for
		// zero-datum classification even when no schema-versioned report was
		// produced.
		res.Declared = true
		reason := "quality evaluation: " + qerr.Error()
		if report.SchemaVersion != 0 && !report.Passed {
			reason = qualityFailureReason(report, "quality report persistence failed: "+qerr.Error())
		}
		if rec != nil {
			if rec.Quality == nil {
				rec.Quality = qualityJobSummary(report)
			}
			rec.Quality.State = client.QualityStateUnavailable
			rec.Quality.Passed = false
			rec.Quality.ReportAvailable = false
			rec.Quality.ReportError = qerr.Error()
			rec.Quality.Reason = reason
		}
		res.Failed = true
		res.Reason = reason
		res.Err = qerr
		return res
	}
	if res.Declared && rec != nil {
		if rec.Quality == nil {
			rec.Quality = qualityJobSummary(report)
		}
		rec.Quality.ReportAvailable = true
		if !report.Passed {
			res.Failed = true
			res.Reason = qualityFailureReason(report, "")
		}
	}
	return res
}

// ---- production collaborators ----

// daemonJobLifecycle adapts the daemon's job-record writes, per-pipeline
// gate, live execution registry, and pipeline failure markers.
type daemonJobLifecycle struct{ d *daemon }

func (l daemonJobLifecycle) JobDir(id string) string { return l.d.jobDir(id) }
func (l daemonJobLifecycle) Gate(pipeline string) jobSlotGate {
	return daemonJobSlotGate{g: l.d.jobGate(pipeline)}
}
func (l daemonJobLifecycle) Persist(rec *jobRec, stage string) error {
	if jobIsHistoricalRec(rec) {
		// Historical records never mutate live pipeline state/health on a
		// persistence failure; the job record write itself is still durable
		// and error-propagating.
		if err := l.d.saveJob(rec); err != nil {
			return fmt.Errorf("job %s (%s): persist %s: %w", rec.ID, rec.Pipeline, stage, err)
		}
		return nil
	}
	return l.d.persistJob(rec, stage)
}
func (l daemonJobLifecycle) Unregister(id string, rj *runningJob) {
	l.d.unregisterRunning(id, rj)
}
func (l daemonJobLifecycle) StandbySettle(pipeline string) { l.d.standbySettle(pipeline) }
func (l daemonJobLifecycle) SetJobExec(id string, jx *jobExec) {
	l.d.setJobExec(id, jx)
}
func (l daemonJobLifecycle) MarkPipelineFailed(pipeline, reason string) {
	l.d.markPipelineFailed(pipeline, reason)
}
func (l daemonJobLifecycle) RecordQuality(pipeline string, q *client.JobQuality) {
	l.d.recordPipelineQuality(pipeline, q)
}

type daemonJobSlotGate struct{ g *jobGate }

func (g daemonJobSlotGate) Enter(rj *runningJob) bool { return g.g.enter(rj) }
func (g daemonJobSlotGate) Release()                  { g.g.release() }

// daemonJobInputPreparer materializes the frozen execution request through
// internal/execution and enumerates the datum engine's work units.
type daemonJobInputPreparer struct{ d *daemon }

func (p daemonJobInputPreparer) Prepare(pl pipelineRec, rec *jobRec) (*preparedJobInputs, error) {
	// Resolve the job's frozen input bindings and enumerate their datums;
	// the job's datum set depends on the input kind: a cross takes the
	// cartesian product, a join pairs files by their join key, a group
	// collects files by their group key. A side whose binding is explicitly
	// empty contributes no datums, so the product is empty.
	//
	// The bindings are the sole authority for what this job consumes:
	// queued-time head expansion is gone, and no current branch head is ever
	// read here. A missing/unresolvable binding fails the job explicitly; a
	// missing binding entry is an unsatisfied execution request. Nested
	// cross/join/group/union leaves are all bound at job creation, with
	// their view keys preserved.
	req := jobExecutionRequest(rec)
	in := pl.Pipeline.Input
	if rec.ExecutionPlan != nil {
		if req.Input == nil {
			return nil, fmt.Errorf("execution plan has no input declaration for %s mode", rec.ExecutionPlan.Mode)
		}
		in = req.Input
	}
	mat, err := execution.Materialize(in, req, p.d.store, p.d.store)
	if err != nil {
		return nil, err
	}
	out := &preparedJobInputs{
		Sides:     mat.Sides,
		TopHeads:  mat.TopHeads,
		Views:     mat.Views,
		Bindings:  mat.Bindings,
		LogDatums: mat.LogDatums,
	}
	sides := mat.Sides
	views := mat.Views
	topHeads := mat.TopHeads
	sideLists := make([][]datumSide, len(sides))
	for i, s := range sides {
		if len(s.Union) > 0 {
			// a union member of a cross contributes its own merged datums
			// even though it has no single head commit
			var us []datumSide
			for _, dt := range p.d.unionDatums(views, &s) {
				us = append(us, dt.Sides[0])
			}
			sideLists[i] = us
			continue
		}
		head := topHeads[i]
		if head.ID == "" {
			continue
		}
		view := views[s.Name]
		sd := enumerateDatums(view, s.Glob)
		chunkSpec := pl.Pipeline.ChunkSpec
		if rec.ExecutionPlan != nil {
			chunkSpec = rec.ExecutionPlan.Resources.ChunkSpec
		}
		sd = chunkSideDatums(sd, chunkSpec, view)
		for j := range sd {
			sd[j].Name = s.Name
		}
		sideLists[i] = sd
	}
	var datums []datum
	switch {
	case len(in.Union) > 0:
		datums = p.d.unionDatums(views, in)
	case len(in.Join) > 0:
		datums = joinDatums(views, sides)
	case len(in.Group) > 0:
		datums = groupDatums(views, sides)
	default:
		datums = crossDatums(sideLists)
	}
	for i := range datums {
		if len(datums[i].Sides) == 1 && datums[i].Sides[0].Merge != nil {
			continue // a union datum already carries its merged content hash
		}
		datums[i].Hash = datumHash(p.d.store, views, datums[i])
	}
	out.Datums = datums
	return out, nil
}

// daemonJobDedupPlanner applies the pipeline dedup table and the job's
// replay selection to the prepared datums.
type daemonJobDedupPlanner struct{ d *daemon }

func (p daemonJobDedupPlanner) Plan(pl pipelineRec, rec *jobRec, inputs *preparedJobInputs) *dedupPlan {
	rec.DatumStates = map[string]string{}
	skipped := map[string]bool{}
	decisions := map[string]datumCacheDecision{}
	policy, perr := resolveJobSideEffectPolicy(rec, pl)
	if perr != nil {
		return &dedupPlan{Table: map[string]datumState{}, Skipped: skipped, Decisions: decisions, Err: perr}
	}
	identity := computeJobExecutionIdentity(pl, rec)
	if rec.ExecutionIdentity == nil && identity.Key() != "" {
		ident := identity
		rec.ExecutionIdentity = &ident
	}
	namespace := ""
	var dedup map[string]datumState
	if policy.Historical {
		namespace = dedupNamespaceForJob(rec)
		if namespace == "" {
			namespace = sanitizeCacheNamespace("job-" + rec.ID)
		}
		// Historical executions never read the live pipeline dedup table.
		dedup = p.d.loadDedupNamespace(pl.Pipeline.Name, namespace)
	} else {
		dedup = p.d.loadDedup(pl.Pipeline.Name)
	}
	reprocess := pl.Pipeline.Reprocess
	cacheNone := (rec.ExecutionPlan != nil && rec.ExecutionPlan.CachePolicy.Mode == execution.CachePolicyNone) ||
		(rec.ExecutionPlan == nil && (pl.Pipeline.Service != nil || pl.Pipeline.Spout != nil))

	// Failed-only replay: only the explicitly selected failed datums from
	// the original execution are executed. Every other datum is carried
	// from the original job's immutable per-datum results (validated
	// against the recorded identity), never from the live dedup table.
	// Full replay executes every selected datum (no live dedup skip).
	var replayOnly map[string]bool
	if rec.ReplayMode == client.ReplayModeFailedOnly && rec.ReplayOf != "" {
		replayOnly = make(map[string]bool, len(rec.ReplayOnlyDatums))
		for _, id := range rec.ReplayOnlyDatums {
			replayOnly[id] = true
		}
	}
	var orig *jobRec
	if policy.Historical && replayOnly != nil {
		loaded, err := p.d.loadJobRec(rec.ReplayOf)
		if err != nil {
			return &dedupPlan{Table: dedup, Skipped: skipped, Err: fmt.Errorf("load original job %s for carried replay outputs: %w", rec.ReplayOf, err)}
		}
		orig = loaded
	}
	var todo []datum
	for _, dt := range inputs.Datums {
		if replayOnly != nil && !replayOnly[dt.ID] {
			if orig == nil {
				return &dedupPlan{Table: dedup, Skipped: skipped, Decisions: decisions, Err: fmt.Errorf("datum %s: original job %s is unavailable for carried replay outputs", dt.ID, rec.ReplayOf)}
			}
			st, _, err := carriedReplayDatumResult(orig, identity, dt.ID)
			if err != nil {
				return &dedupPlan{Table: dedup, Skipped: skipped, Decisions: decisions, Err: err}
			}
			st.Outcome = stateSkipped
			dec := datumDecision(client.IncrementalReasonCarriedReplayResult, "carried_replay", &st)
			dec.PriorJobID = rec.ReplayOf
			decisions[dt.ID] = dec
			dedup[dt.ID] = st
			rec.DatumStates[dt.ID] = stateSkipped
			skipped[dt.ID] = true
			continue
		}
		if policy.Historical {
			forceExecute := rec.ReplayOf != "" // full replay and selected failed-only datums always execute
			if !forceExecute && historicalDedupSkip(dedup, reprocess, dt, identity) &&
				p.d.historicalCacheEntryAvailable(dedup[dt.ID]) {
				prior := dedup[dt.ID]
				decisions[dt.ID] = datumDecision(client.IncrementalReasonHistoricalDedupHit, "historical_dedup", &prior)
				rec.DatumStates[dt.ID] = stateSkipped
				skipped[dt.ID] = true
				continue
			}
			prior, hadPrior := dedup[dt.ID]
			switch {
			case replayOnly != nil && replayOnly[dt.ID]:
				decisions[dt.ID] = datumDecision(client.IncrementalReasonFailedOnlySelected, "replay", &prior)
			case rec.ReplayOf != "":
				decisions[dt.ID] = datumDecision(client.IncrementalReasonReplayForceExecute, "replay", &prior)
			case hadPrior:
				var dec datumCacheDecision
				switch {
				case prior.Hash != "" && dt.Hash != "" && prior.Hash != dt.Hash:
					dec = datumDecision(client.IncrementalReasonCacheMissInputChanged, "cache", &prior)
				case prior.Outcome != "" && prior.Outcome != stateSuccess:
					dec = datumDecision(client.IncrementalReasonCacheMissPrevFailure, "cache", &prior)
				default:
					got := prior.executionIdentity()
					if !got.Complete() || !identity.Complete() {
						dec = datumDecision(client.IncrementalReasonCacheMissIdentityUnavail, "historical_dedup", &prior)
					} else if fields := identityMismatchReasons(got, identity); len(fields) > 0 {
						dec = datumDecision(client.IncrementalReasonCacheMissIdentityMismatch, "historical_dedup", &prior)
						dec.MismatchFields = fields
					} else if !p.d.historicalCacheEntryAvailable(prior) {
						dec = datumDecision(client.IncrementalReasonCacheEntryUnavailable, "historical_dedup", &prior)
					} else {
						dec = datumDecision(client.IncrementalReasonUnknown, "none", &prior)
					}
				}
				decisions[dt.ID] = dec
			default:
				decisions[dt.ID] = datumDecision(client.IncrementalReasonNewDatum, "cache", nil)
			}
			// A datum that runs this job cannot inherit a stale historical
			// cache result (wrong files/outcome could leak into merge).
			fresh := datumState{Hash: dt.Hash}
			fresh.setExecutionIdentity(identity)
			dedup[dt.ID] = fresh
			todo = append(todo, dt)
			continue
		}
		if dedupSkip(dedup, reprocess, dt) {
			prior := dedup[dt.ID]
			decisions[dt.ID] = datumDecision(client.IncrementalReasonLiveDedupHit, "live_dedup", &prior)
			rec.DatumStates[dt.ID] = stateSkipped
			skipped[dt.ID] = true
			continue
		}
		prior, hadPrior := dedup[dt.ID]
		switch {
		case !policy.Historical && !cacheNone && reprocess && (rec.Version == 0 || rec.Version == pl.Version):
			decisions[dt.ID] = datumDecision(client.IncrementalReasonReprocessRequested, "pipeline", &prior)
		case !hadPrior:
			decisions[dt.ID] = datumDecision(client.IncrementalReasonNewDatum, "cache", nil)
		case prior.Hash != "" && dt.Hash != "" && prior.Hash != dt.Hash:
			decisions[dt.ID] = datumDecision(client.IncrementalReasonCacheMissInputChanged, "cache", &prior)
		case prior.Outcome != "" && prior.Outcome != stateSuccess:
			decisions[dt.ID] = datumDecision(client.IncrementalReasonCacheMissPrevFailure, "cache", &prior)
		case cacheNone:
			decisions[dt.ID] = datumDecision(client.IncrementalReasonCachePolicyNone, "policy", &prior)
		default:
			decisions[dt.ID] = datumDecision(client.IncrementalReasonUnknown, "none", &prior)
		}
		if _, ok := dedup[dt.ID]; !ok {
			var inputFiles []fileRef
			for _, sd := range dt.Sides {
				for _, f := range sd.Files {
					e := inputs.Views[sd.Name][f]
					if h, err := e.Hash(p.d.store); err == nil {
						inputFiles = append(inputFiles, fileRef{Path: f, Hash: h, Size: e.Size()})
					}
				}
			}
			dedup[dt.ID] = datumState{Hash: dt.Hash, InputFiles: inputFiles}
		}
		todo = append(todo, dt)
	}
	return &dedupPlan{
		Table: dedup, Todo: todo, Skipped: skipped, Decisions: decisions,
		Policy: &policy, Identity: identity, DedupNamespace: namespace,
	}
}

// daemonJobPlacer implements placement, GPU reservation, the crashed/running
// pipeline state, and cancellation while waiting for capacity.
type daemonJobPlacer struct{ d *daemon }

func (p daemonJobPlacer) Place(pl pipelineRec, rj *runningJob, rec *jobRec) jobPlacement {
	p.d.ensureWorkerDrainsLoaded()
	// Record the execution participant for the reproducibility manifest:
	// the control-plane daemon by default, overridden by the placed host
	// once placement resolves. Names/labels only, never addresses/paths.
	rec.Worker = p.d.name
	rec.WorkerKind = "daemon"

	gpuPerDatum := 0
	if tr := pl.Pipeline.Transform; tr != nil && tr.ResourceRequests != nil {
		gpuPerDatum = tr.ResourceRequests.GPU
	}
	wantGPU := 0
	if gpuPerDatum > 0 {
		// the whole job runs on one host; its datum pool is bounded by the
		// parallelism spec, so the reservation is the pool's ceiling — a
		// pipeline with parallelism 2 and 1 GPU per datum holds 2 devices
		// for the job's lifetime
		workers := 1
		if pl.Pipeline.Parallelism != nil && pl.Pipeline.Parallelism.Constant > 0 {
			workers = pl.Pipeline.Parallelism.Constant
		}
		wantGPU = workers * gpuPerDatum
	}
	request := placementRequestForJob(pl, rec, wantGPU)
	if pl.Pipeline.Placement == "" && wantGPU <= 0 {
		// Unconstrained jobs keep local execution; record the local_default
		// decision so explain can show the same snapshot the dispatcher used.
		if rec != nil {
			policy, _ := p.d.placementPolicyContext(time.Now())
			dec := p.d.hosts.placementLocalDecisionWith(request, policy)
			p.recordPlacementDecision(rec, dec, true)
		}
		return jobPlacement{}
	}
	// Placement: a pipeline may require its work to run on a host bearing a
	// placement label, and/or may request GPUs. Until a host that can satisfy
	// the request has registered, the job waits — its record was saved at
	// trigger time, so the pending work is durable — and the pipeline
	// surfaces the outage as the crashed state instead of hanging silently.
	// When a host that can registers, the wait re-places automatically and
	// the pipeline recovers: the same job, the same input revision, exactly
	// one output commit. A GPU request is satisfied by concrete device
	// indices reserved from the picked host (never "all GPUs") and released
	// when the job settles; a cancel while unplaced settles the job killed
	// like any other in-flight cancel.
	// Data-aware placement scoring (placement-policy-v1): when the fleet has
	// a cache-enabled worker, resolve the job's input digests and byte sizes
	// so cached bytes and transfer time enter scoring. Hard constraints and
	// explicit overrides are evaluated before scores; input resolution
	// failure simply leaves score inputs empty (preparation reports the real
	// error later).
	inputsComputed := false
	for {
		if !inputsComputed && p.d.hosts.anyCachedHost() {
			request.InputFiles = p.d.placementInputFiles(pl, rec)
			inputsComputed = true
		}
		now := time.Now()
		policy, history := p.d.placementPolicyContext(now)
		if policy.Version == PlacementPolicyVersionV3 && policy.LocalityEnabled {
			request.ObjectStore = p.d.placementObjectStoreHint(now)
		}
		h, gpus, lease, dec, ok := p.d.hosts.pickAndReserveScoredWith(request, policy, history)
		if ok {
			hostName := h.Name
			rec.Worker = hostName
			rec.WorkerKind = "worker"
			rec.WorkerLabels = append([]string(nil), h.Labels...)
			p.recordPlacementDecision(rec, dec, true)
			if jobCanMutatePipelineState(rec) {
				p.d.markPipelineRunning(pl.Pipeline.Name)
			}
			return jobPlacement{
				Host: &h,
				Gpus: gpus,
				Release: func() {
					p.d.hosts.releasePlacementLease(lease)
				},
			}
		}
		var reason string
		switch {
		case wantGPU > 0 && pl.Pipeline.Placement != "":
			reason = fmt.Sprintf("no execution host bearing placement label %q with %d free GPUs", pl.Pipeline.Placement, wantGPU)
		case wantGPU > 0:
			reason = fmt.Sprintf("no execution host with %d free GPUs", wantGPU)
		default:
			reason = fmt.Sprintf("no execution host bearing placement label %q", pl.Pipeline.Placement)
		}
		if jobCanMutatePipelineState(rec) {
			p.d.markPipelineCrashed(pl.Pipeline.Name, reason)
		}
		// Persist the unplaceable decision when it first appears or its
		// deterministic reason/candidate shape changes; never rewrite the
		// record on every polling iteration.
		if rec != nil && p.recordPlacementDecisionChanged(rec, dec) {
			p.recordPlacementDecision(rec, dec, true)
		}
		select {
		case <-rj.cancelCh:
			return jobPlacement{Cancelled: true}
		case <-time.After(500 * time.Millisecond):
		}
	}
}

// recordPlacementDecision stores the snapshot used for this dispatch on the
// job record. Persisting is optional for callers that already persist the
// record immediately afterwards; the in-memory assignment is always kept.
func (p daemonJobPlacer) recordPlacementDecision(rec *jobRec, dec PlacementDecision, persist bool) {
	if rec == nil {
		return
	}
	cp := dec
	rec.PlacementDecision = &cp
	if persist && p.d != nil {
		if err := p.d.saveJob(rec); err != nil {
			log.Printf("job %s: persist placement decision: %v", rec.ID, err)
		}
	}
}

// recordPlacementDecisionChanged reports whether the freshly evaluated
// decision differs from the one already stored in a way explain should see:
// mode, deterministic waiting reason, or candidate/rejection shape.
func (p daemonJobPlacer) recordPlacementDecisionChanged(rec *jobRec, dec PlacementDecision) bool {
	if rec == nil {
		return false
	}
	prev := rec.PlacementDecision
	if prev == nil {
		return true
	}
	return prev.Mode != dec.Mode ||
		prev.WaitingReason != dec.WaitingReason ||
		(prev.Chosen == nil) != (dec.Chosen == nil) ||
		len(prev.Candidates) != len(dec.Candidates) ||
		len(prev.RejectedCandidates) != len(dec.RejectedCandidates) ||
		len(prev.Overrides) != len(dec.Overrides)
}

// daemonJobEnvironmentProvisioner builds the jobExec context and its
// environment, volumes, and secret bindings.
type daemonJobEnvironmentProvisioner struct{ d *daemon }

func (p daemonJobEnvironmentProvisioner) Build(pl pipelineRec, id, outDir, outCommit string, inputs *preparedJobInputs, plan *dedupPlan, rj *runningJob, place jobPlacement) (*jobExec, string) {
	jx := &jobExec{
		d: p.d, pl: pl, id: id, outDir: outDir, views: inputs.Views,
		viewDirs: map[string]string{}, dedup: plan.Table, rj: rj, host: place.Host, gpus: place.Gpus,
		transformHash: transformHash(pl.Pipeline.Transform),
		identity:      plan.Identity,
	}
	if plan.Policy != nil {
		pol := *plan.Policy
		jx.sideEffects = &pol
	}
	jx.dedupNamespace = plan.DedupNamespace
	if jx.identity.TransformHash != "" {
		// For replay the canonical transform identity is the original
		// recorded transform hash (the pinned image string differs), so
		// carried and fresh results remain merge-equivalent.
		jx.transformHash = jx.identity.TransformHash
	}
	jx.env = p.d.jobEnv(pl, id, outCommit, inputs.Sides, inputs.TopHeads)
	// apply the pipeline's execution-environment customization: the
	// document's env vars join the job environment and its volumes become
	// mounts at /sandman/volumes/<name> — an emptyDir volume is a fresh
	// per-job directory
	if custom, err := parseCustomization(pl.Pipeline.Transform); err != nil {
		return nil, "customization: " + err.Error()
	} else if custom != nil {
		for k, v := range custom.Env {
			if !reservedEnv[k] {
				jx.extraEnv = append(jx.extraEnv, k+"="+v)
			}
		}
		for name, vol := range custom.Volumes {
			host := vol.HostPath
			if vol.EmptyDir {
				host = filepath.Join(p.d.jobDir(id), "volumes", name)
				os.MkdirAll(host, 0o755)
			}
			jx.extraMounts = append(jx.extraMounts, "-v", host+":/sandman/volumes/"+name)
		}
	}
	// secret bindings: each reference's key is written as a file at
	// MountPath/<key> and/or injected as the env var, so secret values reach
	// the execution environment before the job starts. References sharing a
	// MountPath merge into one bind mount: the {name, mountPath} pattern
	// declares several keys at one path, and docker rejects duplicate mount
	// points for the same container path (exit 125). A key mounted twice on
	// one path (from two secrets, or twice from one) is an ambiguity —
	// rejected rather than silently overwritten.
	mountDirs := map[string]string{}            // mountPath -> host dir
	mountKeys := map[string]map[string]string{} // host dir -> key -> secret name
	for _, m := range pl.Pipeline.Transform.Secrets {
		if !store.ValidName(m.Name) {
			return nil, "invalid secret name: " + m.Name
		}
		srec, err := p.d.loadSecret(m.Name)
		if err != nil {
			return nil, "secret: " + err.Error()
		}
		if m.EnvVar != "" {
			v, ok := srec.Data[m.Key]
			if !ok {
				return nil, fmt.Sprintf("secret %q has no key %q", m.Name, m.Key)
			}
			jx.extraEnv = append(jx.extraEnv, m.EnvVar+"="+v)
		}
		if m.MountPath != "" {
			dir, ok := mountDirs[m.MountPath]
			if !ok {
				dir = filepath.Join(p.d.jobDir(id), "secrets", strconv.Itoa(len(mountDirs)))
				// 0700 dir / 0600 files (internal/store/secretfs.go): the bind carries
				// plaintext secret values from the store.
				if err := store.EnsureSecretDir(dir); err != nil {
					return nil, "secret mount: " + err.Error()
				}
				mountDirs[m.MountPath] = dir
				mountKeys[dir] = map[string]string{}
				jx.extraMounts = append(jx.extraMounts, "-v", dir+":"+m.MountPath)
			}
			var mountFailure string
			mount := func(key, val string) bool {
				if owner, dup := mountKeys[dir][key]; dup {
					mountFailure = fmt.Sprintf("secret mount: key %q at %q already mounted from secret %q", key, m.MountPath, owner)
					return false
				}
				mountKeys[dir][key] = m.Name
				if err := store.WriteSecretFile(dir, key, val); err != nil {
					mountFailure = "secret mount: " + err.Error()
					return false
				}
				return true
			}
			if m.Key != "" {
				v, ok := srec.Data[m.Key]
				if !ok {
					return nil, fmt.Sprintf("secret %q has no key %q", m.Name, m.Key)
				}
				if !mount(m.Key, v) {
					return nil, mountFailure
				}
			} else {
				for k, v := range srec.Data {
					if !mount(k, v) {
						return nil, mountFailure
					}
				}
			}
		}
	}
	return jx, ""
}

// daemonJobWorkerDispatcher wraps the datum worker pool and image-digest
// resolution.
type daemonJobWorkerDispatcher struct{ d *daemon }

func (w daemonJobWorkerDispatcher) Dispatch(jx *jobExec, todo []datum) bool {
	return w.d.runDatums(jx, todo)
}
func (w daemonJobWorkerDispatcher) ApplyImageDigest(rec *jobRec, jx *jobExec) {
	w.d.applyImageDigest(rec, jx)
}

// daemonJobDeadline implements the whole-job timeout boundary. Expiration
// records structured timeout evidence, closes cancelCh (cancelling remote
// worker HTTP calls and local waits), and kills registered containers via
// the configured runner.
type daemonJobDeadline struct{ d *daemon }

func (j daemonJobDeadline) Arm(pl pipelineRec, rj *runningJob) func() {
	tr := pl.Pipeline.Transform
	configured := tr.EffectiveTotalTimeout()
	if tr == nil || configured == "" {
		return nil
	}
	dur, err := time.ParseDuration(configured)
	if err != nil || dur <= 0 {
		return nil
	}
	deadlineAt := time.Now().UTC().Add(dur).Format(time.RFC3339Nano)
	rj.setDeadline(configured, deadlineAt)
	jobTimer := time.AfterFunc(dur, func() {
		select {
		case <-rj.done:
			return
		default:
		}
		rj.markTimedOut("coordinator")
		for _, n := range rj.containerNames() {
			if j.d != nil && j.d.runner != nil {
				_ = j.d.runner.Kill(n)
			} else {
				_ = exec.Command("docker", "kill", n).Run()
			}
		}
	})
	return func() { jobTimer.Stop() }
}

// daemonJobOutputHandler wraps the store's output commit assembly and the
// datum-output merge.
type daemonJobOutputHandler struct{ d *daemon }

func (h daemonJobOutputHandler) StartOutputCommit(pl pipelineRec, rec *jobRec) (client.Commit, error) {
	if h.d == nil || h.d.store == nil {
		return client.Commit{}, errors.New("output store unavailable")
	}
	jobID := ""
	if rec != nil {
		jobID = rec.ID
	}
	// The job's container output is captured into the log store as it is
	// produced. A capture failure degrades to no logs, never to a broken
	// job: execution is the control plane's job, logs are the meta plane's.
	return h.d.store.StartManagedCommit(pl.Pipeline.Name, outputBranch(pl), "", jobID, pl.Pipeline.Name)
}
func (h daemonJobOutputHandler) IsRepoMissing(err error) bool {
	return errors.Is(err, errNotFound) || errors.Is(err, store.ErrNotFound)
}
func (h daemonJobOutputHandler) Merge(jx *jobExec, datums []datum, skipped map[string]bool) error {
	return h.d.mergeOutputs(jx, datums, skipped)
}
func (h daemonJobOutputHandler) HasStagedOutput(outDir string) bool {
	entries, err := os.ReadDir(outDir)
	return err == nil && len(entries) > 0
}
func (h daemonJobOutputHandler) RetainOutputCommit(open client.Commit, outDir, reason string) error {
	if open.ID == "" || h.d == nil || h.d.store == nil {
		return nil
	}
	if strings.TrimSpace(outDir) != "" {
		if info, err := os.Stat(outDir); err == nil && info.IsDir() {
			if err := h.d.store.AddFilesFromDir(open.ID, outDir); err != nil {
				return err
			}
		}
	}
	_, err := h.d.store.RetainManagedCommit(open.ID, reason)
	return err
}

func (h daemonJobOutputHandler) AbandonOutputCommit(open client.Commit, reason string) error {
	if open.ID == "" || h.d == nil || h.d.store == nil {
		return nil
	}
	_, err := h.d.store.AbandonManagedCommit(open.ID, reason)
	return err
}

func (h daemonJobOutputHandler) QuarantinePartialOutput(ctx context.Context, pl pipelineRec, rec *jobRec, outDir string) (client.Commit, *client.QualityQuarantineEvidence, error) {
	if h.d == nil {
		return client.Commit{}, nil, errors.New("daemon unavailable")
	}
	return h.d.quarantinePartialOutput(ctx, pl, rec, outDir)
}

func (h daemonJobOutputHandler) OutputRepoPresent(pl pipelineRec) error {
	_, err := os.Stat(h.d.store.RepoDir(pl.Pipeline.Name))
	return err
}

// daemonJobSettlementFactory builds the internal/jobs settlement for one
// job and adapts its recorder operations to the orchestrator interface.
type daemonJobSettlementFactory struct{ d *daemon }

func (f daemonJobSettlementFactory) New(pl pipelineRec, rec *jobRec, outDir string) jobSettlement {
	settlement := f.d.jobSettlement(rec, pl, outDir)
	recordQualityAllowed := false
	if policy, err := resolveJobSideEffectPolicy(rec, pl); err == nil {
		p := policy
		settlement.Policy = &p
		historical := jobIsHistoricalRec(rec) || policy.Historical
		recordQualityAllowed = !historical && !rec.Manual && policy.AllowsPipelineStateMutations()
	} else {
		p := effectiveSideEffectPolicyForJob(rec)
		settlement.Policy = &p
	}
	// Pipeline lastQuality is a summary of the job's durable terminal
	// outcome. Persist it before the terminal job record becomes visible so
	// readers polling a terminal job never observe a missing/stale summary.
	origPersist := settlement.Recorder.Persist
	if origPersist != nil {
		settlement.Recorder.Persist = func(stage string) error {
			terminal := rec.State == stateSuccess || rec.State == stateFailure || rec.State == stateKilled
			if terminal && recordQualityAllowed && rec.Quality != nil {
				f.d.recordPipelineQuality(pl.Pipeline.Name, cloneJobQuality(rec.Quality))
			}
			return origPersist(stage)
		}
	}
	settlement.BeforePublish = func(commitID string, empty bool, publishErr error) error {
		return f.d.persistProducerDispositionForPublication(rec, pl, commitID, empty, publishErr)
	}
	return &daemonJobSettlement{
		Settlement: settlement,
		d:          f.d,
		rec:        rec,
		pl:         pl,
	}
}

type daemonJobSettlement struct {
	*jobs.Settlement
	d   *daemon
	rec *jobRec
	pl  pipelineRec
}

func (s *daemonJobSettlement) Fail(reason, stage string) error {
	return s.Recorder.Fail(reason, stage)
}
func (s *daemonJobSettlement) Kill(stage string) error {
	return s.Recorder.Kill(stage)
}
func (s *daemonJobSettlement) Killed(reason, stage string) error {
	return s.Recorder.Settle(jobs.StateKilled, reason, stage)
}
func (s *daemonJobSettlement) SetExecutionContext(ctx context.Context, deadline func() (bool, string)) {
	st := s.Settlement
	st.Context = ctx
	st.Deadline = deadline
}
func (s *daemonJobSettlement) ConfigureOutput(dedup map[string]datumState, datums []datum) {
	st := s.Settlement
	policy := effectiveSideEffectPolicyForJob(s.rec)
	if st.Policy != nil {
		// The resolved, validated policy is authoritative; the record-level
		// fallback only covers direct/legacy construction without a policy.
		policy = *st.Policy
	} else {
		p := policy
		st.Policy = &p
	}
	st.EnableStats = s.pl.Pipeline.EnableStats
	st.HasEgress = s.pl.Pipeline.Egress != nil
	st.Hooks.WriteStats = func() string {
		if !policy.AllowsStats() {
			return ""
		}
		return s.d.writeStatsCommit(s.pl, dedup, datums, s.d.jobCompletion().ProvenanceFor(s.rec.InputCommits))
	}
	st.Hooks.Egress = func(fin client.Commit) error { return s.d.runEgress(s.pl, fin, policy) }
	st.Hooks.EgressContext = func(ctx context.Context, fin client.Commit) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := s.d.runEgress(s.pl, fin, policy); err != nil {
			return err
		}
		return ctx.Err()
	}
	st.Hooks.SaveDedup = func(stage string) {
		s.d.saveDedupForJob(s.rec, s.pl.Pipeline.Name, dedup, stage)
	}
	st.Hooks.InspectCommit = s.d.store.InspectCommit
	st.Hooks.NotifyCommit = s.d.notifyCommit
	st.Hooks.Logf = log.Printf
}

// jobEnv builds the job-scoped execution environment: each input side's
// commit, the output directory, and job identity — OUT, JOB_ID,
// OUTPUT_COMMIT, and <NAME>_COMMIT for each input's revision. Custom
// variables declared in the transform's execution configuration join this
// environment unmodified (reserved names are never shadowed), and each
// value round-trips exactly, never truncated or defaulted. The input
// directory variables are per datum (each datum's own staging mount) and
// are appended by the datum executor.
func (d *daemon) jobEnv(pl pipelineRec, id, outCommit string, sides []client.Input, heads []client.Commit) []string {
	env := []string{
		"OUT=/sandman/out",
		"JOB_ID=" + id,
		"OUTPUT_COMMIT=" + outCommit,
	}
	for i, s := range sides {
		if i < len(heads) && heads[i].ID != "" {
			env = append(env, s.Name+"_COMMIT="+heads[i].ID)
		}
	}
	for k, v := range pl.Pipeline.Transform.Env {
		if !reservedEnv[k] {
			env = append(env, k+"="+v)
		}
	}
	return env
}

// failedDatumReason summarizes a job's failed datums for the job reason:
// when a datum's execution exits nonzero, the job terminates in failure
// and its recorded reason identifies the datum that failed, attributing
// the failure to its input unit for diagnosis.
func failedDatumReason(dedup map[string]datumState, datums []datum) string {
	var parts []string
	for _, dt := range datums {
		st := dedup[dt.ID]
		if st.Outcome != stateFailed {
			continue
		}
		r := "datum " + dt.ID + " failed"
		if st.Reason != "" {
			r += ": " + st.Reason
		}
		parts = append(parts, r)
	}
	reason := strings.Join(parts, "; ")
	if len(reason) > 4000 {
		reason = reason[len(reason)-4000:]
	}
	return reason
}
