package main

// Focused parity tests for the extracted live runtime, timeout-evidence,
// and gate boundaries: the daemon adapters preserve the original timeout
// precedence/idempotence and queued-cancel slot-passing semantics.

import (
	"context"
	"strings"
	"testing"
	"time"

	"sandman/client"
)

func TestRunningJobTimeoutEvidenceParity(t *testing.T) {
	deadline := time.Now().Add(time.Minute).UTC().Format(time.RFC3339Nano)
	rj := &runningJob{cancelCh: make(chan struct{})}
	baseCtx, baseCancel := context.WithCancel(context.Background())
	rj.baseCtx, rj.baseCancel, rj.ctx = baseCtx, baseCancel, baseCtx
	defer baseCancel()
	rj.setDeadline("200ms", deadline)

	ev := rj.timeoutEvidence()
	if ev == nil || ev.SchemaVersion != client.JobTimeoutSchemaVersion ||
		ev.Configured != "200ms" || ev.DeadlineAt != deadline || ev.ExpiredAt != "" {
		t.Fatalf("armed timeout evidence = %+v", ev)
	}

	phase := rj.markPhaseTimedOut("preparation", "50ms", "phase-deadline")
	if phase.Phase != "preparation" || phase.ExpiredAt == "" || phase.CancelledBy != "coordinator" ||
		!strings.HasPrefix(phase.Reason, "phase_timeout:preparation:") {
		t.Fatalf("phase timeout evidence = %+v", phase)
	}
	if !rj.timedOut.Load() || !rj.cancelled.Load() {
		t.Fatalf("phase timeout did not mark timedOut/cancelled: timedOut=%t cancelled=%t", rj.timedOut.Load(), rj.cancelled.Load())
	}
	select {
	case <-rj.cancelCh:
	default:
		t.Fatal("phase timeout did not signal cancelCh")
	}
	if rj.context().Err() == nil {
		t.Fatal("phase timeout did not cancel the shared context")
	}

	// A later whole-job expiration preserves the earlier phase evidence and
	// is idempotent; mutating the returned copy cannot alter the handle.
	late := rj.markTimedOut("worker")
	if late.Phase != phase.Phase || late.ExpiredAt != phase.ExpiredAt ||
		late.CancelledBy != phase.CancelledBy || late.Reason != phase.Reason {
		t.Fatalf("late whole-job timeout overwrote phase evidence: %+v", late)
	}
	late.Reason = "mutated"
	if again := rj.timeoutEvidence(); again.Reason == "mutated" {
		t.Fatal("timeoutEvidence exposed the live evidence pointer")
	}

	// A whole-job expiration that wins first keeps job_timeout evidence
	// after a late phase expiration.
	rj2 := &runningJob{cancelCh: make(chan struct{})}
	rj2.setDeadline("40ms", deadline)
	whole := rj2.markTimedOut("")
	if whole.Phase != "" || !strings.HasPrefix(whole.Reason, "job_timeout:") ||
		whole.CancelledBy != "coordinator" || whole.ExpiredAt == "" {
		t.Fatalf("whole-job timeout evidence = %+v", whole)
	}
	latePhase := rj2.markPhaseTimedOut("preparation", "50ms", "phase-deadline")
	if latePhase.Phase != "" || latePhase.Reason != whole.Reason || latePhase.ExpiredAt != whole.ExpiredAt {
		t.Fatalf("late phase timeout overwrote whole-job evidence: %+v", latePhase)
	}
}

func TestJobGateWrapperQueuedCancelPassesSlotParity(t *testing.T) {
	d := &daemon{state: t.TempDir()}
	g := d.jobGate("parity-pipeline")

	holder := &runningJob{cancelCh: make(chan struct{})}
	if !g.enter(holder) || !holder.started.Load() {
		t.Fatal("holder did not take the free gate slot")
	}

	// A cancel closed while queued must decline without dropping the slot
	// or marking the job started.
	queued := &runningJob{cancelCh: make(chan struct{})}
	close(queued.cancelCh)
	if g.enter(queued) {
		t.Fatal("cancelled queued job was handed the slot")
	}
	if queued.started.Load() {
		t.Fatal("cancelled queued job was marked started")
	}

	// The slot stays with the holder and passes to the next real waiter.
	next := &runningJob{cancelCh: make(chan struct{})}
	done := make(chan bool, 1)
	go func() { done <- g.enter(next) }()
	g.release()
	select {
	case ok := <-done:
		if !ok {
			t.Fatal("next waiter was refused the passed slot")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("next waiter never received the slot")
	}
	if !next.started.Load() || next.cancelled.Load() {
		t.Fatalf("next waiter state started=%t cancelled=%t", next.started.Load(), next.cancelled.Load())
	}
	g.release()
}

func TestJobGateWrapperCancelAfterHandOffDeclinesSlot(t *testing.T) {
	d := &daemon{state: t.TempDir()}
	g := d.jobGate("handoff-pipeline")

	// A job whose cancel lands after the slot hand-off declines the slot so
	// the queue never wedges behind an unstarted job.
	rj := &runningJob{cancelCh: make(chan struct{})}
	rj.cancelled.Store(true)
	if g.enter(rj) {
		t.Fatal("pre-cancelled job accepted the free slot")
	}
	if !rj.started.Load() {
		t.Fatal("hand-off path did not mark started before declining")
	}
	// The declined slot was released: a fresh job takes it immediately.
	fresh := &runningJob{cancelCh: make(chan struct{})}
	if !g.enter(fresh) {
		t.Fatal("slot was dropped after a handed-off job declined it")
	}
	g.release()
}
