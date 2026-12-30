package main

// Phase helpers for jobOrchestrator.Run. Each phase owns one stage of the
// execution flow and reads/writes the single per-invocation jobRun state;
// Run sequences them with explicit cleanup defers and early returns.

import (
	"context"
	"errors"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"sandman/client"
	"sandman/internal/execution"
	jobrecord "sandman/internal/jobs/record"
	"sandman/internal/project"
	"sandman/internal/quality"
)

// jobRun is the per-invocation state of one Run call. It carries the single
// job record, output directory, settlement collaborator, phase timers, and
// resolved collaborators between the ordered phase helpers below; it is not a
// generic workflow engine, just the shared state of one execution.
type jobRun struct {
	o             *jobOrchestrator
	pl            pipelineRec
	heads         []client.Commit
	id            string
	propagated    string
	pre           *jobRec
	rj            *runningJob
	dir           string
	outDir        string
	historical    bool
	policy        client.SideEffectPolicy
	rec           *jobRec
	planErr       error
	policyErr     error
	settlement    jobSettlement
	explicitTO    client.Transform
	stopWaiting   func()
	stopPlace     func()
	stopPrep      func()
	stopEval      func()
	stopPub       func()
	stopDeadline  func()
	place         jobPlacement
	gate          jobSlotGate
	qrelease      func()
	inputs        *preparedJobInputs
	plan          *dedupPlan
	datumPlanner  datumPlanningService
	datumExecutor datumExecutionService
	jx            *jobExec
	outCommit     client.Commit
	failedAny     bool
	// outputResolved records that the opened output commit reached exactly
	// one terminal disposition (published, retained, abandoned, or empty).
	outputResolved bool
}

func (o *jobOrchestrator) newJobRun(pl pipelineRec, heads []client.Commit, id, propagated string, pre *jobRec, rj *runningJob) *jobRun {
	noop := func() {}
	dir := o.lifecycle.JobDir(id)
	return &jobRun{
		o: o, pl: pl, heads: heads, id: id, propagated: propagated, pre: pre, rj: rj,
		dir: dir, outDir: filepath.Join(dir, "out"),
		stopWaiting: noop, stopPlace: noop, stopPrep: noop, stopEval: noop, stopPub: noop,
		stopDeadline: noop,
	}
}

// resolveExecutionPlan builds or validates the immutable execution record and
// resolves the effective side-effect policy before any lifecycle defer or
// side effect is registered. A failed plan still yields a minimal record so
// the failure settles durably through normal settlement.
func (r *jobRun) resolveExecutionPlan() {
	pl := r.pl
	planner := r.o.executionPlanner()
	rec := r.pre
	var planErr error
	if rec == nil {
		rec, planErr = planner.NewRecord(pl, r.heads, r.id, execution.ModeNormal, jobPlanOptions{})
	} else if err := planner.ValidateLoaded(rec); err != nil {
		planErr = err
	}
	if rec == nil {
		// The plan build failed before a record existed; keep a minimal
		// record so the failure settles durably through normal settlement.
		rec = &jobRec{ID: r.id, Pipeline: pl.Pipeline.Name, State: stateQueued,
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
	r.pl = pl
	r.rec = rec
	r.planErr = planErr
	r.policy = policy
	r.policyErr = policyErr
	r.historical = jobIsHistoricalRec(rec) || policy.Historical
}

// finalizeAssessment ensures every terminal path leaves an immutable
// assessment linked on the job record, including early settlement failures
// and interrupted propagated-failure paths.
func (r *jobRun) finalizeAssessment() {
	if r.o.daemon == nil || !terminalJobState(r.rec.State) || r.rec.AssessmentID != "" {
		return
	}
	r.rec.AssessmentDeferred = false
	if err := r.o.daemon.saveJob(r.rec); err != nil {
		log.Printf("job %s: revision assessment finalization: %v", r.rec.ID, err)
	}
}

func (r *jobRun) stopPhaseTimers() {
	r.stopWaiting()
	r.stopPlace()
	r.stopPrep()
	r.stopEval()
	r.stopPub()
}

// armPhase arms one explicit per-phase watchdog. Unset phases stay governed
// by the whole-job jobTimeout/totalTimeout deadline so existing
// job_timeout evidence semantics are unchanged. Phase boundary timestamps
// are durable on the job record and projected into JobPhases.
func (r *jobRun) armPhase(phase, configured string, base time.Time) func() {
	if r.rj == nil || configured == "" {
		return func() {}
	}
	dur, err := time.ParseDuration(configured)
	if err != nil || dur <= 0 {
		return func() {}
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
		r.rj.markPhaseTimedOut(phase, configured, deadlineAt.UTC().Format(time.RFC3339Nano))
		if r.o.daemon != nil && r.o.daemon.runner != nil {
			for _, n := range r.rj.containerNames() {
				_ = r.o.daemon.runner.Kill(n)
			}
		}
	})
	return stop
}

func (r *jobRun) beginPublication() {
	if r.rec.PublicationStarted != "" {
		return
	}
	r.stopPrep()
	r.stopEval()
	if r.rec.PreparationStarted != "" && r.rec.PreparationFinished == "" {
		r.rec.PreparationFinished = now()
	}
	if r.rec.EvaluationStarted != "" && r.rec.EvaluationFinished == "" {
		r.rec.EvaluationFinished = now()
	}
	r.rec.PublicationStarted = now()
	r.stopPub = r.armPhase("publication", r.explicitTO.PublicationTimeout, time.Now())
}

func (r *jobRun) beginEvaluation() {
	r.stopPrep()
	if r.rec.PreparationStarted != "" && r.rec.PreparationFinished == "" {
		r.rec.PreparationFinished = now()
	}
	if r.rec.EvaluationStarted == "" {
		r.rec.EvaluationStarted = now()
		r.stopEval = r.armPhase("evaluation", r.explicitTO.EvaluationTimeout, time.Now())
	}
}

func (r *jobRun) endEvaluation() {
	r.stopEval()
	if r.rec.EvaluationStarted != "" && r.rec.EvaluationFinished == "" {
		r.rec.EvaluationFinished = now()
	}
}

func (r *jobRun) settleFail(reason, stage string) error {
	r.beginPublication()
	return r.settlement.Fail(reason, stage)
}

func (r *jobRun) fail(reason string) bool {
	// internal/jobs records the terminal failure durably; persistJob logged
	// the failure and recorded it on the pipeline when possible, so a false
	// result reports that the terminal record is not durable.
	return r.settleFail(reason, "terminal failure") == nil
}

// deadlineExpired reports whole-job deadline expiration and stamps the
// deterministic timeout evidence on the job record once. A context deadline
// observed before the coordinator timer callback also marks the handle timed
// out so evidence and state agree.
func (r *jobRun) deadlineExpired() (bool, string) {
	if r.rj == nil {
		return false, ""
	}
	if !r.rj.timedOut.Load() && errors.Is(r.rj.context().Err(), context.DeadlineExceeded) {
		r.rj.markTimedOut("coordinator")
	}
	if !r.rj.timedOut.Load() {
		return false, ""
	}
	if !r.rec.TimedOut {
		if r.o.daemon != nil {
			r.o.daemon.runtime().deadlineExpiredTotal.Add(1)
		}
		r.rec.TimedOut = true
		r.rec.Timeout = r.rj.timeoutEvidence()
	} else if r.rec.Timeout == nil {
		r.rec.Timeout = r.rj.timeoutEvidence()
	}
	why := ""
	if r.rec.Timeout != nil {
		why = r.rec.Timeout.Reason
	}
	if why == "" {
		why = "job_timeout: execution deadline exceeded"
	}
	return true, why
}

func (r *jobRun) cancelled() bool {
	return r.rj != nil && r.rj.cancelled.Load() && !r.rj.timedOut.Load()
}

// resolveOutput gives the opened output commit its single terminal
// disposition. A duplicate attempt is logged and ignored so no execution
// path can settle or abandon the same commit twice.
func (r *jobRun) resolveOutput(settle func()) {
	if r.outputResolved {
		log.Printf("job %s (%s): output commit %s already resolved; ignoring duplicate disposition", r.id, r.pl.Pipeline.Name, r.outCommit.ID)
		return
	}
	r.outputResolved = true
	settle()
}

func (r *jobRun) abandonOutput(open client.Commit, reason string) {
	if open.ID == "" {
		return
	}
	if err := r.o.outputs.AbandonOutputCommit(open, reason); err != nil {
		log.Printf("job %s (%s): abandon managed output commit %s: %v", r.id, r.pl.Pipeline.Name, open.ID, err)
	}
}

func (r *jobRun) recordQuality() {
	if r.rec.Quality == nil || r.historical || r.rec.Manual || !r.policy.AllowsPipelineStateMutations() {
		return
	}
	r.o.lifecycle.RecordQuality(r.pl.Pipeline.Name, jobrecord.CloneQuality(r.rec.Quality))
}

func (r *jobRun) setQualityRejectionOutcome() {
	pub := client.PublicationOutcomeSuppressed
	if r.rec.Quality != nil && r.rec.Quality.Quarantined {
		pub = client.PublicationOutcomeQuarantined
	}
	jobrecord.SetPublicationOutcome(r.rec, pub, "", "quality gate failed")
	if pub == client.PublicationOutcomeQuarantined && r.rec.Quality != nil && r.rec.Quality.Quarantine != nil {
		cp := *r.rec.Quality.Quarantine
		r.rec.Outcome.Quarantine = &cp
	}
}

// settleTimeoutWithOutput applies deterministic timeout precedence over
// quality/egress/settlement outcomes once an output commit is open: terminal
// state is killed, timeout evidence is durable, and the killed output
// publishes the all-or-nothing empty revision.
func (r *jobRun) settleTimeoutWithOutput(open client.Commit) bool {
	expired, why := r.deadlineExpired()
	if !expired {
		return false
	}
	r.resolveOutput(func() {
		r.beginPublication()
		jobrecord.SetPublicationOutcome(r.rec, client.PublicationOutcomePublished, "", why)
		r.settlement.ExecutionFailure(open, true, "", nil)
	})
	return true
}

func (r *jobRun) settleTimeoutNoOutput() bool {
	expired, why := r.deadlineExpired()
	if !expired {
		return false
	}
	r.beginPublication()
	jobrecord.SetPublicationOutcome(r.rec, client.PublicationOutcomeSuppressed, "", why)
	_ = r.settlement.Killed(why, "timeout")
	return true
}

func (r *jobRun) settleCancelledWithOutput(open client.Commit) bool {
	if !r.cancelled() {
		return false
	}
	r.resolveOutput(func() {
		r.beginPublication()
		jobrecord.SetPublicationOutcome(r.rec, client.PublicationOutcomePublished, "", "job cancelled")
		r.settlement.ExecutionFailure(open, true, "", nil)
	})
	return true
}

func (r *jobRun) settleCancelledNoOutput() bool {
	if !r.cancelled() {
		return false
	}
	r.beginPublication()
	jobrecord.SetPublicationOutcome(r.rec, client.PublicationOutcomeSuppressed, "", "job cancelled")
	_ = r.settlement.Kill("cancelled")
	return true
}

// prepareExecution is the prepare phase: output directory, settlement,
// phase timers, plan/policy validation, and the durable queued record.
func (r *jobRun) prepareExecution() bool {
	if err := os.MkdirAll(r.outDir, 0o755); err != nil {
		log.Printf("job %s (%s): create output directory: %v", r.id, r.pl.Pipeline.Name, err)
		return false
	}
	r.settlement = r.o.settlements.New(r.pl, r.rec, r.outDir)

	var explicitTimeouts client.Transform
	if r.pl.Pipeline.Transform != nil {
		explicitTimeouts = *r.pl.Pipeline.Transform
	}
	r.explicitTO = explicitTimeouts
	r.settlement.SetExecutionContext(r.rj.context(), r.deadlineExpired)

	if r.planErr != nil {
		// A plan that cannot be reconciled with the dispatched pipeline
		// snapshot fails explicitly before any side effect; never fall back
		// to the current pipeline definition.
		_ = r.settlement.Fail(r.planErr.Error(), "execution plan mismatch")
		return false
	}
	if r.policyErr != nil {
		// Structured policy mismatch surfaces before any output or resource
		// side effect; settlement persistence for historical records never
		// mutates the live pipeline.
		_ = r.settlement.Fail(r.policyErr.Error(), "side-effect policy mismatch")
		return false
	}
	if r.rec.SideEffects == nil {
		p := r.policy
		r.rec.SideEffects = &p
	}
	waitBase := time.Now()
	if t, err := time.Parse(time.RFC3339Nano, r.rec.Started); err == nil {
		waitBase = t
	}
	r.stopWaiting = r.armPhase("waiting", explicitTimeouts.QueueTimeout, waitBase)
	if err := r.o.lifecycle.Persist(r.rec, "queued"); err != nil {
		// Without a durable request record the job cannot run or be
		// recovered; persistJob already made the failure observable.
		return false
	}
	return true
}

// acquireResources is the admission/resource phase: disk-pressure and quota
// admission, per-pipeline serialization gate, and the durable running state.
// It stops before execution start for a propagated upstream failure; the
// gate and quota release hooks are returned on r for Run's cleanup defers.
func (r *jobRun) acquireResources() bool {
	// Disk-pressure admission pause: evaluated after the queued record is
	// durable and before quota admission; critical pressure fails the job
	// with a structured decision and never starts execution.
	if r.propagated == "" && r.o.diskPressure != nil {
		if err := r.o.diskPressure.Check(r.pl, r.rec); err != nil {
			_ = r.settlement.Fail(err.Error(), "disk pressure admission")
			return false
		}
	}

	// Resource quota admission: fleet/project/pipeline limits are evaluated
	// after the queued record is durable and before the per-pipeline gate,
	// so a queued/refused decision is observable and a refusal settles with
	// a structured reason. A cancel while waiting in queue mode settles the
	// job killed without running. Propagated-failure stages never execute
	// and are not admitted against quotas.
	if r.propagated == "" {
		qrelease, qdecision, qerr := r.o.quota.Acquire(r.pl, r.rec, r.rj)
		if qdecision != nil {
			r.rec.Quota = qdecision
		}
		if qerr != nil {
			if errors.Is(qerr, errQuotaWaitCancelled) {
				if r.settleTimeoutNoOutput() {
					return false
				}
				if _, err := os.Stat(filepath.Join(r.dir, "job.json")); err == nil {
					if err := r.settlement.Kill("cancelled while queued"); err != nil {
						return false
					}
				}
				return false
			}
			_ = r.settlement.Fail(qerr.Error(), "quota admission")
			return false
		}
		r.qrelease = qrelease
	}

	// Per-pipeline serialization: one job at a time, in spawn order — the
	// record is already saved, so a queued job is visible and cancellable.
	// A cancel that arrived while queued settles the job killed without
	// doing any work and passes the slot on.
	gate := r.o.lifecycle.Gate(r.pl.Pipeline.Name)
	if !gate.Enter(r.rj) {
		r.stopWaiting()
		if r.settleTimeoutNoOutput() {
			return false
		}
		if _, err := os.Stat(filepath.Join(r.dir, "job.json")); err == nil {
			// the record may have been deleted while the job was queued
			// (deleteJob removes the whole job directory); never resurrect
			if err := r.settlement.Kill("cancelled while queued"); err != nil {
				return false
			}
		}
		return false
	}
	r.gate = gate

	// the slot is ours: the queued record becomes running
	r.rec.State = stateRunning
	if err := r.o.lifecycle.Persist(r.rec, "running"); err != nil {
		r.fail("persist running state: " + err.Error())
		return false
	}

	if r.propagated != "" {
		// an upstream stage failed, so this stage fails too — recorded,
		// never executed. The empty output commit keeps the DAG's commits
		// continuous, so the failure reaches every downstream stage and the
		// flush can walk the chain. Its output is still a revision (notified
		// unless cancelled/manual); internal/jobs owns the state recording
		// and empty-output publication ordering.
		r.settlement.PropagatedFailure(r.propagated, r.rj.cancelled.Load())
		return false
	}
	return true
}

// placeJob is the placement phase: execution-start evidence, placement
// wait/lease acquisition, cancellation while unplaced, and the preparation
// timer. The placement lease is stored on r for Run's cleanup defer.
func (r *jobRun) placeJob() bool {
	// Execution evidence: the gate has handed this job its slot and the job
	// will now do work, so this — not Started, which is queue entry — is
	// the real execution start. Stamped after the propagated-failure
	// short-circuit because that job never executed: its record keeps
	// ExecutionStarted empty (explicit unknown) rather than fabricating a
	// zero-length execution.
	r.stopWaiting()
	r.rec.ExecutionStarted = now()
	r.rec.PlacementStarted = r.rec.ExecutionStarted
	if err := r.o.lifecycle.Persist(r.rec, "execution start"); err != nil {
		r.fail("persist execution start: " + err.Error())
		return false
	}
	placementBase := time.Now()
	if t, err := time.Parse(time.RFC3339Nano, r.rec.PlacementStarted); err == nil {
		placementBase = t
	}
	r.stopPlace = r.armPhase("placement", r.explicitTO.PlacementTimeout, placementBase)

	place := r.o.placement.Place(r.pl, r.rj, r.rec)
	r.stopPlace()
	r.rec.PlacementFinished = now()
	r.place = place
	if place.Cancelled {
		if r.settleTimeoutNoOutput() {
			return false
		}
		if err := r.settlement.Kill("cancelled while unplaced"); err != nil {
			return false
		}
		return false
	}
	r.rec.PreparationStarted = now()
	r.stopPrep = r.armPhase("preparation", r.explicitTO.PreparationTimeout, time.Now())
	return true
}

// prepareInputs materializes the job's frozen execution request into the
// enumerated datum set and persists the datum ids/log filter set.
func (r *jobRun) prepareInputs() bool {
	r.datumPlanner = r.o.datumPlanningServiceFor()
	r.datumExecutor = r.o.datumExecutionServiceFor()
	inputs, err := r.datumPlanner.Prepare(r.pl, r.rec)
	if err != nil {
		r.fail(err.Error())
		return false
	}
	r.inputs = inputs
	for _, dt := range inputs.Datums {
		r.rec.DatumIDs = append(r.rec.DatumIDs, dt.ID)
	}
	if err := r.o.lifecycle.Persist(r.rec, "datum ids"); err != nil {
		r.fail("persist datum ids: " + err.Error())
		return false
	}
	// the datum set for log filters is the materialized top sides' full
	// input files; cross jobs filter by their sides' files.
	r.rec.Datums = inputs.LogDatums
	if err := r.o.lifecycle.Persist(r.rec, "datum set"); err != nil {
		r.fail("persist datum set: " + err.Error())
		return false
	}
	return true
}

// armExecutionDeadline starts the shared whole-job deadline before output
// preparation so the same cancellation/deadline context reaches transform
// dispatch, output merge, quality evaluation, quarantine, egress, and
// settlement.
func (r *jobRun) armExecutionDeadline() {
	if stop := r.o.deadline.Arm(r.pl, r.rj); stop != nil {
		r.stopDeadline = stop
	}
	r.settlement.SetExecutionContext(r.rj.context(), r.deadlineExpired)
}

// settleZeroDatum is the zero-datum quality/outcome path: a job whose inputs
// enumerate no datums never opens an output commit, but a declared quality
// contract still governs whether the empty result is acceptable.
func (r *jobRun) settleZeroDatum() {
	if r.settleTimeoutNoOutput() || r.settleCancelledNoOutput() {
		return
	}
	gate := r.evaluateOutputQuality()
	// Deterministic timeout/cancellation precedence: an interrupted
	// zero-datum quality evaluation settles killed with timeout evidence,
	// never as a quality rejection.
	if r.settleTimeoutNoOutput() || r.settleCancelledNoOutput() {
		return
	}
	r.beginPublication()
	outcome := quality.ClassifyZeroDatum(zeroDatumInput(r.pl, r.rec, r.inputs, gate.Report, gate.Declared, gate.Err))
	if err := quality.SaveZeroDatumOutcome(r.dir, outcome); err != nil {
		log.Printf("job %s (%s): persist zero-datum outcome: %v", r.id, r.pl.Pipeline.Name, err)
	}
	if gate.Failed {
		reason := quality.AnnotateZeroDatumQualityReason(gate.Reason, outcome)
		if r.rec.Quality != nil {
			r.rec.Quality.Reason = reason
		}
		r.setQualityRejectionOutcome()
		if err := r.settlement.Fail(reason, "quality failure"); err == nil {
			r.recordQuality()
		}
		return
	}
	if gate.Declared && r.rec.Quality != nil {
		r.rec.Quality.Reason = outcome.Description()
	}
	jobrecord.SetPublicationOutcome(r.rec, client.PublicationOutcomeSuppressed, "", "zero-datum job opened no output revision")
	r.beginPublication()
	if err := r.settlement.ZeroDatumSuccess(); err != nil {
		return
	}
	if gate.Declared && r.rec.State == stateSuccess {
		r.recordQuality()
	}
}

// openOutput is the output-commit acquisition phase. The commit is opened
// and persisted; ownership of its terminal disposition belongs to jobRun.
func (r *jobRun) openOutput() bool {
	outCommit, err := r.o.outputs.StartOutputCommit(r.pl, r.rec)
	if err != nil {
		r.fail("start output commit: " + err.Error())
		if r.o.outputs.IsRepoMissing(err) && r.policy.AllowsPipelineStateMutations() {
			// the output repository vanished: the pipeline fails with
			// a recorded reason and stops scheduling (historical executions
			// isolate live pipeline state/health).
			r.o.lifecycle.MarkPipelineFailed(r.pl.Pipeline.Name, "output repository missing")
		}
		return false
	}
	r.outCommit = outCommit
	r.rec.OutputCommit = outCommit.ID
	if err := r.o.lifecycle.Persist(r.rec, "output commit"); err != nil {
		r.fail("persist output commit: " + err.Error())
		return false
	}
	return true
}

// planAndProvision applies dedup/replay selection over the prepared datum set
// and provisions the per-job execution environment. The plan's dedup table is
// the single shared table the rest of the job reads and updates.
func (r *jobRun) planAndProvision() bool {
	plan := r.datumPlanner.Plan(r.pl, r.rec, r.inputs)
	r.plan = plan
	if plan.Err != nil {
		// Dispatch-time policy or carried-output verification failure:
		// close the already-open output commit without executing anything.
		r.resolveOutput(func() {
			r.beginPublication()
			r.settlement.FailAndPublishEmpty(r.outCommit, plan.Err.Error(), "side-effect policy mismatch", "")
		})
		return false
	}
	if plan.Policy != nil {
		r.policy = *plan.Policy
	}
	if r.rec.ExecutionIdentity == nil && plan.Identity.Key() != "" {
		ident := plan.Identity
		r.rec.ExecutionIdentity = &ident
	}

	// Terminal settlement hooks: statistics and egress run after the output
	// revision is durable but before downstream notification (inside
	// internal/jobs); the dedup table is rebuilt best-effort.
	r.settlement.ConfigureOutput(plan.Table, r.inputs.Datums)

	jx, envFailure := r.datumExecutor.BuildEnvironment(r.pl, r.id, r.outDir, r.outCommit.ID, r.inputs, plan, r.rj, r.place)
	if envFailure != "" {
		// validated at creation; reaching here is a provisioning failure;
		// the empty output is still a terminal revision (provenance and
		// downstream notification), not a silently dropped commit
		r.resolveOutput(func() {
			r.beginPublication()
			r.settlement.FailAndPublishEmpty(r.outCommit, envFailure, "terminal failure", "")
		})
		return false
	}
	r.jx = jx
	// the live execution context is visible to the datum API (a restart
	// aborts a datum's processing and re-runs it from scratch) while the
	// job runs; it leaves the registry with the running handle when the
	// job settles
	r.o.lifecycle.SetJobExec(r.id, jx)
	return true
}

// executeDatums is the execute-datums coordination phase: dispatch the todo
// datums through the bounded worker pool, observe the immutable image digest,
// and record each datum's immutable result evidence on the job.
func (r *jobRun) executeDatums() {
	// Whole-job deadline: the timer was armed before output preparation, so
	// at the boundary the job is cancelled, its active containers killed,
	// and it settles as killed with deterministic timeout evidence, never as
	// a plain failure. The timer is stopped when the job settles.
	r.failedAny = r.datumExecutor.Dispatch(r.jx, r.plan.Todo)
	// The datums have run (or were skipped), so the image is local and its
	// immutable digest is observable. A remote worker reported the digest
	// it executed directly; a local container run is resolved once here.
	// Every terminal path below saves the record, carrying the evidence.
	r.datumExecutor.ApplyImageDigest(r.rec, r.jx)
	r.recordDatumResults()
}

func (r *jobRun) recordDatumResults() {
	pl, rec, plan, inputs := r.pl, r.rec, r.plan, r.inputs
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
			st.SetExecutionIdentity(identity)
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
}

// evaluateOutputQuality is the quality evaluation phase: evaluate the
// declared quality contract against the staged output and return the gate
// result for the caller's settlement decision. It never publishes output.
func (r *jobRun) evaluateOutputQuality() qualityGateResult {
	r.beginEvaluation()
	var gate qualityGateResult
	if r.o.quality != nil {
		gate = evaluateJobQualityGate(r.rj.context(), r.o.quality, r.pl, r.rec, r.outDir)
	}
	r.endEvaluation()
	return gate
}

// settleFailedOutcome is the partial/failed outcome resolution phase for a
// job with failed datums. Partial-output handling evaluates the declared
// quality contract against the merged partial output and the real failed
// datum ratio before any terminal disposition; a killed job's output stays
// all-or-nothing empty.
func (r *jobRun) settleFailedOutcome() {
	pl, rec, plan, inputs := r.pl, r.rec, r.plan, r.inputs
	if r.settleTimeoutWithOutput(r.outCommit) {
		return
	}
	if r.settleCancelledWithOutput(r.outCommit) {
		return
	}
	reason := failedDatumReason(plan.Table, inputs.Datums)
	merged := false
	if err := r.o.outputs.Merge(r.jx, inputs.Datums, plan.Skipped); err != nil {
		reason += "; partial output merge: " + err.Error()
	} else {
		merged = r.o.outputs.HasStagedOutput(r.outDir)
	}
	if r.settleTimeoutWithOutput(r.outCommit) {
		return
	}
	if r.settleCancelledWithOutput(r.outCommit) {
		return
	}
	gate := r.evaluateOutputQuality()
	// Deadline/cancellation takes precedence over a quality failure
	// observed while the deadline expired or the job was cancelled.
	if r.settleTimeoutWithOutput(r.outCommit) {
		return
	}
	if r.settleCancelledWithOutput(r.outCommit) {
		return
	}
	r.beginPublication()
	if gate.Failed {
		combined := gate.Reason + "; execution: " + reason
		if len(combined) > maxQualityReasonLength {
			combined = combined[:maxQualityReasonLength]
		}
		r.resolveOutput(func() {
			r.setQualityRejectionOutcome()
			if err := r.settlement.Fail(combined, "quality failure"); err == nil {
				r.recordQuality()
			}
			r.abandonOutput(r.outCommit, "quality gate rejected partial output: "+combined)
		})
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
			r.resolveOutput(func() {
				jobrecord.SetPublicationOutcome(rec, client.PublicationOutcomePublished, partialPolicy, "partial output published by explicit policy")
				r.settlement.ExecutionFailure(r.outCommit, false, reason, func() bool { return merged })
				r.recordQuality()
			})
		case project.QualityPartialOutputQuarantine:
			r.resolveOutput(func() {
				_, qev, qerr := r.o.outputs.QuarantinePartialOutput(r.rj.context(), pl, rec, r.outDir)
				if qerr != nil {
					combined := reason + "; partial output quarantine failed: " + qerr.Error()
					if len(combined) > maxQualityReasonLength {
						combined = combined[:maxQualityReasonLength]
					}
					jobrecord.SetPublicationOutcome(rec, client.PublicationOutcomeSuppressed, partialPolicy, "partial output quarantine failed")
					if err := r.settlement.Fail(combined, "partial output quarantine failure"); err != nil {
						log.Printf("job %s (%s): persist partial quarantine failure: %v", r.id, pl.Pipeline.Name, err)
					} else {
						r.recordQuality()
					}
					r.abandonOutput(r.outCommit, "partial output quarantine failed: "+qerr.Error())
					return
				}
				jobrecord.SetPublicationOutcome(rec, client.PublicationOutcomeQuarantined, partialPolicy, "partial output quarantined by policy")
				if rec.Outcome != nil {
					rec.Outcome.Quarantine = qev
				}
				outReason := reason + "; partial output quarantined by policy"
				if qev != nil && qev.Commit != "" {
					outReason += " (quarantine commit " + qev.Commit + ")"
				}
				if err := r.settlement.Fail(outReason, "partial output quarantined"); err != nil {
					log.Printf("job %s (%s): persist partial quarantine outcome: %v", r.id, pl.Pipeline.Name, err)
				} else {
					r.recordQuality()
				}
				r.abandonOutput(r.outCommit, "partial output quarantined by policy: "+reason)
			})
		default:
			partialPolicy = project.QualityPartialOutputRetain
			r.resolveOutput(func() {
				jobrecord.SetPublicationOutcome(rec, client.PublicationOutcomeRetained, partialPolicy, "partial output retained by policy")
				if err := r.settlement.Fail(reason+"; partial output retained by policy (not published)", "partial output retained"); err != nil {
					log.Printf("job %s (%s): persist retained partial outcome: %v", r.id, pl.Pipeline.Name, err)
				} else {
					r.recordQuality()
				}
				if err := r.o.outputs.RetainOutputCommit(r.outCommit, r.outDir, "partial output retained by policy: "+reason); err != nil {
					log.Printf("job %s (%s): retain partial output commit %s: %v", r.id, pl.Pipeline.Name, r.outCommit.ID, err)
				}
			})
		}
		return
	}
	r.resolveOutput(func() {
		r.settlement.ExecutionFailure(r.outCommit, false, reason, func() bool { return merged })
		if gate.Declared {
			r.recordQuality()
		}
	})
}

// settleSuccessfulOutput is the output settle/finish phase for a job with no
// failed datums: merge datum contributions, verify the output repository,
// evaluate declared quality, publish the revision, and notify statistics.
// Every terminal path settles the opened output commit exactly once.
func (r *jobRun) settleSuccessfulOutput() {
	pl, rec, plan, inputs := r.pl, r.rec, r.plan, r.inputs
	// Merge every datum's contribution into the output directory — a
	// processed datum's fresh files, a skipped datum's carried files.
	if err := r.o.outputs.Merge(r.jx, inputs.Datums, plan.Skipped); err != nil {
		if r.settleTimeoutWithOutput(r.outCommit) || r.settleCancelledWithOutput(r.outCommit) {
			return
		}
		r.beginPublication()
		r.resolveOutput(func() {
			r.settlement.MergeFailure(r.outCommit, "merge output: "+err.Error())
		})
		return
	}
	if r.settleTimeoutWithOutput(r.outCommit) || r.settleCancelledWithOutput(r.outCommit) {
		return
	}

	// Upload OUT into the output commit in one batch, then finish it (which
	// may trigger downstream pipelines). The output repository may have
	// been force-deleted while the job ran: that fails the job and the
	// pipeline rather than silently resurrecting the repo.
	if err := r.o.outputs.OutputRepoPresent(pl); err != nil {
		r.beginPublication()
		r.resolveOutput(func() {
			r.settlement.FailAndPublishEmpty(r.outCommit, "output repository missing: "+err.Error(), "terminal failure", "")
		})
		if r.policy.AllowsPipelineStateMutations() {
			r.o.lifecycle.MarkPipelineFailed(pl.Pipeline.Name, "output repository deleted while running")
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
	qgate := r.evaluateOutputQuality()
	if r.o.quality != nil {
		// Deterministic timeout/cancellation precedence over a quality
		// failure or quarantine observed at the deadline boundary.
		if r.settleTimeoutWithOutput(r.outCommit) {
			return
		}
		if r.settleCancelledWithOutput(r.outCommit) {
			return
		}
		if qgate.Failed {
			r.beginPublication()
			r.resolveOutput(func() {
				r.setQualityRejectionOutcome()
				if err := r.settlement.Fail(qgate.Reason, "quality failure"); err == nil {
					r.recordQuality()
				}
				r.abandonOutput(r.outCommit, "quality gate rejected output: "+qgate.Reason)
			})
			return
		}
	}
	qualityDeclared := qgate.Declared
	// The success path's post-publication work (statistics, egress, the
	// terminal success record, dedup) runs inside internal/jobs after the
	// commit is published but before downstream is notified, so a
	// post-publication failure still publishes its provenance and reaches
	// every downstream stage as a failure.
	if r.settleTimeoutWithOutput(r.outCommit) {
		return
	}
	if r.settleCancelledWithOutput(r.outCommit) {
		return
	}
	r.beginPublication()
	r.resolveOutput(func() {
		r.settlement.SuccessOutput(r.outCommit, r.rj.cancelled.Load())
	})
	if qualityDeclared && rec.State == stateSuccess {
		r.recordQuality()
	}

	// The output commit is a real revision of the output repo: its
	// downstream trigger already ran inside the publication helper (unless
	// this was a manual run, whose output is not a processing wave). The
	// statistics commit is the second wave.
	r.settlement.NotifyStats()
}
