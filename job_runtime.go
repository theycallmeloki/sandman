package main

// Live job execution handle: the in-flight registry entry, its deadline and
// cancellation context, and its registered containers.

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"sandman/client"
	"sandman/internal/jobs"
	"sandman/internal/scheduler"
)

// runningJob is the handle on an in-flight job's execution; pipeline is the
// owning pipeline (for update/delete cancellation), done signals
// the job goroutine has settled, cancelled distinguishes a deliberate kill
// from a plain failure. containers tracks the live datum
// container names so a cancel can kill every one of them. jx is the live
// execution context while the job runs (datum API restart),
// attached under d.jobsMu by setJobExec.
type runningJob struct {
	pipeline   string
	cancelled  atomic.Bool
	cancelCh   chan struct{}
	cancelOnce sync.Once
	started    atomic.Bool // the job passed the pipeline's gate
	done       chan struct{}

	jx *jobExec

	containersMu sync.Mutex
	containers   map[string]struct{}

	// Whole-job deadline state: set when the orchestrator arms JobTimeout;
	// expiration records structured timeout evidence and signals cancelCh so
	// both local containers and remote worker HTTP calls are cancelled.
	deadlineMu sync.Mutex
	deadlineAt string
	timeout    *client.JobTimeout
	timedOut   atomic.Bool

	// Shared execution context: cancelled when the job is cancelled or its
	// whole-job deadline fires, and carrying the deadline itself so quality,
	// quarantine, egress, and settlement inherit the same cancellation.
	ctxMu      sync.Mutex
	baseCtx    context.Context
	baseCancel context.CancelFunc
	ctx        context.Context
	ctxCancel  context.CancelFunc
}

func (rj *runningJob) setDeadline(configured, deadlineAt string) {
	rj.deadlineMu.Lock()
	rj.deadlineAt = deadlineAt
	rj.timeout = jobs.NewTimeoutEvidence(configured, deadlineAt)
	rj.deadlineMu.Unlock()
	rj.ctxMu.Lock()
	if rj.ctxCancel != nil {
		rj.ctxCancel()
		rj.ctxCancel = nil
	}
	base := rj.baseCtx
	if base == nil {
		base = context.Background()
	}
	if at, err := time.Parse(time.RFC3339Nano, deadlineAt); err == nil {
		ctx, cancel := context.WithDeadline(base, at)
		rj.ctx = ctx
		rj.ctxCancel = cancel
	}
	rj.ctxMu.Unlock()
}

// context returns the shared cancellation/deadline context for the job.
// Before the deadline is armed it is the cancellable base context.
func (rj *runningJob) context() context.Context {
	rj.ctxMu.Lock()
	defer rj.ctxMu.Unlock()
	if rj.ctx != nil {
		return rj.ctx
	}
	if rj.baseCtx != nil {
		return rj.baseCtx
	}
	return context.Background()
}

// cancelContext cancels the shared context when the job is cancelled or
// timed out.
func (rj *runningJob) cancelContext() {
	rj.ctxMu.Lock()
	if rj.ctxCancel != nil {
		rj.ctxCancel()
		rj.ctxCancel = nil
	}
	if rj.baseCancel != nil {
		rj.baseCancel()
		rj.baseCancel = nil
	}
	rj.ctxMu.Unlock()
}

func (rj *runningJob) deadlineAtTime() string {
	rj.deadlineMu.Lock()
	defer rj.deadlineMu.Unlock()
	return rj.deadlineAt
}

// markTimedOut records deterministic timeout evidence and cancels the job.
// It is idempotent and safe to call from the coordinator timer and from a
// worker-reported deadline expiration.
func (rj *runningJob) markTimedOut(cancelledBy string) *client.JobTimeout {
	rj.timedOut.Store(true)
	rj.deadlineMu.Lock()
	rj.timeout = jobs.RecordJobTimeout(rj.timeout, cancelledBy, now())
	cp := *rj.timeout
	rj.deadlineMu.Unlock()
	rj.cancelled.Store(true)
	rj.signalCancelled()
	return &cp
}

// markPhaseTimedOut records deterministic phase timeout evidence and cancels
// the job. If a whole-job deadline already expired first, that evidence is
// preserved. It is idempotent and safe to call from a coordinator timer.
func (rj *runningJob) markPhaseTimedOut(phase, configured, deadlineAt string) *client.JobTimeout {
	if phase == "" {
		return rj.markTimedOut("coordinator")
	}
	rj.deadlineMu.Lock()
	rj.timeout = jobs.RecordPhaseTimeout(rj.timeout, phase, configured, deadlineAt, now())
	cp := *rj.timeout
	rj.deadlineMu.Unlock()
	rj.timedOut.Store(true)
	rj.cancelled.Store(true)
	rj.signalCancelled()
	return &cp
}

// signalCancelled closes cancelCh once and cancels the shared context.
func (rj *runningJob) signalCancelled() {
	if rj.cancelCh != nil {
		rj.cancelOnce.Do(func() {
			close(rj.cancelCh)
			rj.cancelContext()
		})
	}
}

func (rj *runningJob) timeoutEvidence() *client.JobTimeout {
	rj.deadlineMu.Lock()
	defer rj.deadlineMu.Unlock()
	if rj.timeout == nil {
		return nil
	}
	cp := *rj.timeout
	return &cp
}

func (rj *runningJob) registerContainer(name string) {
	rj.containersMu.Lock()
	defer rj.containersMu.Unlock()
	if rj.containers == nil {
		rj.containers = map[string]struct{}{}
	}
	rj.containers[name] = struct{}{}
}

func (rj *runningJob) unregisterContainer(name string) {
	rj.containersMu.Lock()
	defer rj.containersMu.Unlock()
	delete(rj.containers, name)
}

func (rj *runningJob) containerNames() []string {
	rj.containersMu.Lock()
	defer rj.containersMu.Unlock()
	names := make([]string, 0, len(rj.containers))
	for n := range rj.containers {
		names = append(names, n)
	}
	return names
}

// jobExecutionRegistrar is the narrow root-facing seam for registering a
// job in the live running registry and launching its orchestration. The
// handle is registered before the launch goroutine starts so cancellation
// can always find it; unregister signals settlement.
type jobExecutionRegistrar interface {
	Register(id, pipeline string) *runningJob
	Unregister(id string, rj *runningJob)
	Launch(pl pipelineRec, heads []client.Commit, propagated, id string, pre *jobRec, rj *runningJob)
}

// daemonJobRegistrar is the production registrar adapter over the daemon's
// live running map and guarded runJob launch.
type daemonJobRegistrar struct{ d *daemon }

func (d *daemon) jobExecutionRegistrar() jobExecutionRegistrar {
	return daemonJobRegistrar{d: d}
}

func (r daemonJobRegistrar) Register(id, pipeline string) *runningJob {
	return r.d.registerRunning(id, pipeline)
}

func (r daemonJobRegistrar) Unregister(id string, rj *runningJob) {
	r.d.unregisterRunning(id, rj)
}

func (r daemonJobRegistrar) Launch(pl pipelineRec, heads []client.Commit, propagated, id string, pre *jobRec, rj *runningJob) {
	r.d.launchJob(pl, heads, propagated, id, pre, rj)
}

// launchJob starts runJob in a guarded goroutine: a panic must not abandon
// the job with a forever-"running" record, so it settles the job failed
// first (the wedge-breaker), then lets the guard log the stack.
func (d *daemon) launchJob(pl pipelineRec, heads []client.Commit, propagated, id string, pre *jobRec, rj *runningJob) {
	go guard(func() {
		defer func() {
			if r := recover(); r != nil {
				d.settlePanicJob(id)
				panic(r)
			}
		}()
		d.runJob(pl, heads, id, propagated, pre, rj)
	})
}

// registerRunning puts a job in the live registry (d.running, under
// d.jobsMu). The handle exists from spawn to settlement: a cancel
// arriving in that window finds it, and waitJobSettled/countRunningJobs
// see the job.
func (d *daemon) registerRunning(id, pipeline string) *runningJob {
	ctx, cancel := context.WithCancel(context.Background())
	rj := &runningJob{pipeline: pipeline, cancelCh: make(chan struct{}), done: make(chan struct{}),
		baseCtx: ctx, baseCancel: cancel, ctx: ctx}
	d.jobsMu.Lock()
	d.running[id] = rj
	d.jobsMu.Unlock()
	return rj
}

// unregisterRunning removes the job from the live registry and signals
// settlement (the JobTimeout kill-select and waitJobSettled select on
// rj.done).
func (d *daemon) unregisterRunning(id string, rj *runningJob) {
	d.jobsMu.Lock()
	delete(d.running, id)
	d.jobsMu.Unlock()
	close(rj.done)
}

// setJobExec attaches the execution context to the running handle (the
// datum API reads it via restartDatum). The job may have settled between
// registerRunning and the jx being built (an early failure path) — the
// handle is then gone and the jx is simply dropped.
func (d *daemon) setJobExec(id string, jx *jobExec) {
	d.jobsMu.Lock()
	if rj, ok := d.running[id]; ok {
		rj.jx = jx
	}
	d.jobsMu.Unlock()
}

type daemonJobSlotGate struct{ *scheduler.Gate }

func (d *daemon) jobGate(pipeline string) daemonJobSlotGate {
	return daemonJobSlotGate{d.runtime().jobGates.For(pipeline)}
}

// Enter queues the job and blocks until it is handed the slot. It returns
// false when a cancel arrived while the job was queued (or raced the slot
// hand-off): the job never ran, and the slot was released or passed on.
func (g daemonJobSlotGate) Enter(rj *runningJob) bool {
	if !g.Gate.Enter(rj.cancelCh) {
		return false
	}
	rj.started.Store(true)
	if rj.cancelled.Load() {
		// a cancel raced the hand-off: decline the slot
		g.Release()
		return false
	}
	return true
}
