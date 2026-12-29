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
	"time"

	"sandman/client"
	"sandman/internal/execution"
	"sandman/internal/jobs"
	"sandman/internal/placement"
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
// result and its producing job identity still visible in the cache table
// at planning time. The identity stays absent for legacy cache entries that
// did not record one.
func datumDecision(reason, source string, prior *datumState) datumCacheDecision {
	dec := datumCacheDecision{Reason: reason, Source: source}
	if prior != nil {
		dec.PreviousOutcome = prior.Outcome
		dec.PreviousOutputCommit = firstNonEmpty(prior.OutputCommit, prior.CarriedFromOutputCommit)
		dec.PriorJobID = prior.producerJobID()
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
	r := o.newJobRun(pl, heads, id, propagated, pre, rj)
	r.resolveExecutionPlan()

	// the defers must register before any failure path: spawnJob already
	// put the job in the running map, and an early return without them
	// leaks the running handle (a later cancel waits 30s and errors) and
	// the standby activation count (the pipeline never returns to standby).
	// Historical executions never mutate live pipeline standby state.
	defer o.lifecycle.Unregister(id, rj)
	if !r.historical {
		// a standby pipeline returns to standby once its work settles; the
		// defer covers every terminal path (success, failure, killed)
		defer o.lifecycle.StandbySettle(pl.Pipeline.Name)
	}
	defer r.finalizeAssessment()
	defer r.stopPhaseTimers()

	if !r.prepareExecution() {
		return
	}
	if !r.acquireResources() {
		return
	}
	if r.qrelease != nil {
		defer r.qrelease()
	}
	if r.gate != nil {
		defer r.gate.Release()
	}
	if !r.placeJob() {
		return
	}
	if r.place.Release != nil {
		// the job's devices are its own for its lifetime: release them on
		// every exit from Run (success, failure, kill, propagated)
		defer r.place.Release()
	}
	if !r.prepareInputs() {
		return
	}
	r.armExecutionDeadline()
	defer r.stopDeadline()

	if len(r.inputs.Datums) == 0 {
		r.settleZeroDatum()
		return
	}
	if !r.openOutput() {
		return
	}
	if !r.planAndProvision() {
		return
	}
	r.executeDatums()

	// Deterministic deadline settlement: when the whole-job timer expired,
	// timeout evidence and state=killed take precedence over a late datum
	// success/failure. The killed output is all-or-nothing empty and the
	// defers release the placement lease, quota reservation, gate, and live
	// running handle.
	if r.settleTimeoutWithOutput(r.outCommit) {
		return
	}
	if r.failedAny {
		r.settleFailedOutcome()
		return
	}
	r.settleSuccessfulOutput()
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
			fresh := datumState{Hash: dt.Hash, ProducerJobID: rec.ID}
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
			dedup[dt.ID] = datumState{Hash: dt.Hash, InputFiles: inputFiles, ProducerJobID: rec.ID}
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
		if policy.Version == placement.PolicyVersionV3 && policy.LocalityEnabled {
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
func (p daemonJobPlacer) recordPlacementDecision(rec *jobRec, dec placement.Decision, persist bool) {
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
func (p daemonJobPlacer) recordPlacementDecisionChanged(rec *jobRec, dec placement.Decision) bool {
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
