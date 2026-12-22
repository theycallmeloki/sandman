package main

// Per-pipeline FIFO job gate: the daemon owns the gate map, the pure queue
// semantics live in internal/scheduler, and the runningJob started/cancelled
// checks stay with the live handle.

import "sandman/internal/scheduler"

// jobGate serializes a pipeline's jobs in spawn order: strictly one job at
// a time, the slot handed to the oldest waiter. With parallelism
// 1 the jobs of successive commits therefore come up in commit order and
// only one runs at a time; cancelling the running job lets the next queued
// job start, and cancelling one job never touches the others. Serializing
// every job of a pipeline also keeps its output commits strictly ordered,
// so a later commit's content is never stranded under an earlier commit's
// output.
type jobGate struct {
	gate scheduler.Gate
}

func (d *daemon) jobGate(pipeline string) *jobGate {
	rt := d.runtime()
	rt.jobGatesMu.Lock()
	defer rt.jobGatesMu.Unlock()
	g, ok := rt.jobGates[pipeline]
	if !ok {
		g = &jobGate{}
		rt.jobGates[pipeline] = g
	}
	return g
}

// enter queues the job and blocks until it is handed the slot. It returns
// false when a cancel arrived while the job was queued (or raced the slot
// hand-off): the job never ran, and the slot was released or passed on.
func (g *jobGate) enter(rj *runningJob) bool {
	if !g.gate.Enter(rj.cancelCh) {
		return false
	}
	rj.started.Store(true)
	if rj.cancelled.Load() {
		// a cancel raced the hand-off: decline the slot
		g.gate.Release()
		return false
	}
	return true
}

// release hands the slot to the next queued job, or frees it when the
// queue is empty.
func (g *jobGate) release() {
	g.gate.Release()
}
