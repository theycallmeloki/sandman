package main

// Job cancellation: live-handle cancellation authority, batched cancellation
// with a shared settle budget, and the cancellation kill loop.

import (
	"fmt"
	"time"
)

// jobCancellationService is the narrow cancellation boundary: live-handle
// authority lookup, queued/running cancel semantics, batched pipeline/all
// cancellation under one settle budget, and running-job visibility. The
// production adapter preserves the existing daemon kill loop and shared
// settle semantics; callers depend on this seam instead of the daemon
// methods directly.
type jobCancellationService interface {
	Cancel(id string) error
	CancelNoWait(id string) (*runningJob, error)
	CancelPipeline(pipeline string)
	CancelAll()
	RunningIDs() []string
	CountRunning() int
	WaitSettled(rjs []*runningJob, budget time.Duration)
}

// daemonJobCancellation is the production adapter over the daemon's
// existing cancellation helpers.
type daemonJobCancellation struct{ d *daemon }

func (c daemonJobCancellation) Cancel(id string) error { return c.d.cancelJob(id) }

func (c daemonJobCancellation) CancelNoWait(id string) (*runningJob, error) {
	return c.d.cancelJobNoWait(id)
}

func (c daemonJobCancellation) CancelPipeline(pipeline string) {
	c.d.cancelPipelineJobs(pipeline)
}

func (c daemonJobCancellation) CancelAll() { c.d.cancelAllRunningJobs() }

func (c daemonJobCancellation) RunningIDs() []string {
	return c.d.snapshotRunningJobIDs()
}

func (c daemonJobCancellation) CountRunning() int { return c.d.countRunningJobs() }

func (c daemonJobCancellation) WaitSettled(rjs []*runningJob, budget time.Duration) {
	waitJobsSettled(rjs, budget)
}

// jobCancellation returns the daemon's production cancellation service.
func (d *daemon) jobCancellation() jobCancellationService {
	return daemonJobCancellation{d: d}
}

// cancelPipelineJobs cancels every in-flight job of the pipeline and
// waits for them to settle under one shared deadline (used by update and
// delete). Per-job sequential waits wedged the API handler when several
// jobs were in flight.
func (d *daemon) cancelPipelineJobs(pipeline string) {
	d.jobsMu.Lock()
	var ids []string
	for id, rj := range d.running {
		if rj.pipeline == pipeline {
			ids = append(ids, id)
		}
	}
	d.jobsMu.Unlock()
	var rjs []*runningJob
	for _, id := range ids {
		if rj, err := d.cancelJobNoWait(id); err == nil && rj != nil {
			rjs = append(rjs, rj)
		}
	}
	waitJobsSettled(rjs, cancelSettleBudget)
}

// cancelAllRunningJobs cancels every in-flight job; the kill loops run
// asynchronously (cancelJob spawns its own retry goroutine), so a
// shutdown path calls this and then waits on countRunningJobs draining.
func (d *daemon) cancelAllRunningJobs() {
	d.jobsMu.Lock()
	ids := make([]string, 0, len(d.running))
	for id := range d.running {
		ids = append(ids, id)
	}
	d.jobsMu.Unlock()
	var rjs []*runningJob
	for _, id := range ids {
		if rj, err := d.cancelJobNoWait(id); err == nil && rj != nil {
			rjs = append(rjs, rj)
		}
	}
	waitJobsSettled(rjs, cancelSettleBudget)
}

// countRunningJobs reports the number of in-flight jobs (shutdown drain).
func (d *daemon) countRunningJobs() int {
	d.jobsMu.Lock()
	defer d.jobsMu.Unlock()
	return len(d.running)
}

// cancelJob kills a running job and waits for it to settle as KILLED. A
// terminal job cancels to a no-op. The kill retries: a job can be cancelled
// the instant it appears, before its container exists (docker run still
// starting), and a single kill would be silently lost. The stop is scoped
// to that job: the job for a later input commit is still created and runs
// to completion, and a queued job settles as killed when it reaches the
// front of the pipeline gate, never blocking the next job.
func (d *daemon) cancelJob(id string) error {
	rj, err := d.cancelJobNoWait(id)
	if err != nil {
		return err
	}
	if rj == nil {
		return nil // already terminal, or queued (settles as killed at the gate)
	}
	select {
	case <-rj.done:
		return nil
	case <-time.After(30 * time.Second):
		return fmt.Errorf("job %q did not settle after cancel", id)
	}
}

// cancelJobNoWait marks the job cancelled and starts its kill loop, then
// returns the running handle (nil when the job is already terminal or
// queued). A running job's in-flight work is terminated — every container
// it registered is killed — and the job settles as killed within a bounded
// window; cancelling a terminal or queued job is a no-op. Callers that
// cancel several jobs together use this and wait once with a shared
// deadline (deleteCommit, cancelPipelineJobs): the per-job sequential 30s
// waits in cancelJob wedged the API handler past the client timeout
// whenever a handful of jobs were in flight.
func (d *daemon) cancelJobNoWait(id string) (*runningJob, error) {
	// the live running handle is the authority — a cancel must not abort
	// on a transiently unreadable job record (a concurrent save can race
	// the read; the job then escapes the cancel and runs the old version
	// indefinitely)
	d.jobsMu.Lock()
	rj, ok := d.running[id]
	d.jobsMu.Unlock()
	if !ok {
		if _, err := d.inspectJob(id); err != nil {
			return nil, err
		}
		return nil, nil // already terminal
	}
	rj.cancelled.Store(true)
	rj.signalCancelled()
	if !rj.started.Load() {
		// the job is queued behind the pipeline's gate: it has no work to
		// kill, and it will settle as killed when it reaches the slot's
		// front. Returning now lets a later job start as soon as
		// the running one settles — a queued cancel never blocks on it.
		return nil, nil
	}
	go func() {
		for range 120 { // ~30s of retries, or until the job settles
			select {
			case <-rj.done:
				return
			default:
			}
			// kill every container the job has registered (per-datum
			// execution runs several concurrently); a single kill can be
			// lost the instant the job appears, before its containers exist
			names := rj.containerNames()
			if len(names) == 0 {
				time.Sleep(250 * time.Millisecond)
				continue
			}
			all := true
			for _, n := range names {
				if d.runner.Kill(n) != nil {
					all = false
				}
			}
			if all {
				return
			}
			time.Sleep(250 * time.Millisecond)
		}
	}()
	return rj, nil
}

// waitJobsSettled waits for the handles to close their done channels,
// bounded by one shared deadline: the cancels run concurrently, so a
// batch of in-flight jobs settles in the slowest job's time, never the
// sum of per-job waits.
func waitJobsSettled(rjs []*runningJob, budget time.Duration) {
	deadline := time.Now().Add(budget)
	for _, rj := range rjs {
		select {
		case <-rj.done:
		case <-time.After(time.Until(deadline)):
			return
		}
	}
}

// cancelSettleBudget is the shared settle deadline for batched cancels
// (deleteCommit, cancelPipelineJobs, shutdown): a wedged job can hold the
// API handler for the budget, never for the sum of per-job waits.
// Overridable for tests (a test seam, not daemon runtime state).
var cancelSettleBudget = 30 * time.Second
