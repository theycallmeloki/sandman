package main

// Graceful daemon shutdown: stop accepting new work, optionally drain
// in-flight jobs or cancel them under the configured policy, persist their
// terminal records, release placement leases/locks through normal job
// settlement, and expose shutdown state via GET /api/v1/shutdown/status.
// A crash skips this path; stale running jobs are reconciled at next start.

import (
	"net/http"
	"time"

	"sandman/client"
)

const (
	shutdownPolicyCancel  = "cancel"
	shutdownPolicyDrain   = "drain"
	shutdownStateRunning  = "running"
	shutdownStateDraining = "draining"
	shutdownStateStopped  = "stopped"
)

func validShutdownPolicy(p string) bool {
	return p == shutdownPolicyCancel || p == shutdownPolicyDrain
}

func (d *daemon) isShuttingDown() bool {
	return d.runtime().shuttingDown.Load()
}

func (d *daemon) shutdownStatus() client.ShutdownStatus {
	rt := d.runtime()
	rt.shutdownMu.Lock()
	if rt.shutdownState == "" {
		rt.shutdownState = shutdownStateRunning
		rt.shutdownPolicy = shutdownPolicyCancel
		rt.shutdownTimeout = "15s"
	}
	st := client.ShutdownStatus{
		SchemaVersion: client.ShutdownSchemaVersion,
		State:         rt.shutdownState,
		Policy:        rt.shutdownPolicy,
		Timeout:       rt.shutdownTimeout,
		AcceptingWork: rt.shutdownState == shutdownStateRunning && !rt.shuttingDown.Load(),
		StartedAt:     rt.shutdownStartedAt,
		FinishedAt:    rt.shutdownFinishedAt,
	}
	rt.shutdownMu.Unlock()
	st.InFlightJobs = d.jobCancellation().CountRunning()
	return st
}

func (d *daemon) beginShutdown(policy string, timeout time.Duration) {
	if !validShutdownPolicy(policy) {
		policy = shutdownPolicyCancel
	}
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	rt := d.runtime()
	rt.shuttingDown.Store(true)
	rt.shutdownMu.Lock()
	rt.shutdownState = shutdownStateDraining
	rt.shutdownPolicy = policy
	rt.shutdownTimeout = timeout.String()
	rt.shutdownStartedAt = now()
	rt.shutdownFinishedAt = ""
	rt.shutdownMu.Unlock()
}

func (d *daemon) finishShutdown() {
	rt := d.runtime()
	rt.shutdownMu.Lock()
	rt.shutdownState = shutdownStateStopped
	rt.shutdownFinishedAt = now()
	rt.shutdownMu.Unlock()
}

// shutdownJobs enforces the shutdown policy within timeout: drain waits for
// in-flight jobs to finish naturally until the deadline, then cancels any
// remainder; cancel immediately cancels all in-flight jobs and waits for
// their terminal records and resource releases.
func (d *daemon) shutdownJobs(policy string, timeout time.Duration) {
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	deadline := time.Now().Add(timeout)
	cancellation := d.jobCancellation()
	if policy == shutdownPolicyDrain {
		for cancellation.CountRunning() > 0 && time.Now().Before(deadline) {
			time.Sleep(25 * time.Millisecond)
		}
	}
	if cancellation.CountRunning() > 0 {
		ids := cancellation.RunningIDs()
		var rjs []*runningJob
		for _, id := range ids {
			if rj, err := cancellation.CancelNoWait(id); err == nil && rj != nil {
				rjs = append(rjs, rj)
			}
		}
		wait := time.Until(deadline)
		if wait <= 0 {
			wait = time.Second
		}
		cancellation.WaitSettled(rjs, wait)
	}
	for cancellation.CountRunning() > 0 && time.Now().Before(deadline) {
		time.Sleep(25 * time.Millisecond)
	}
}

func (d *daemon) snapshotRunningJobIDs() []string {
	d.jobsMu.Lock()
	defer d.jobsMu.Unlock()
	ids := make([]string, 0, len(d.running))
	for id := range d.running {
		ids = append(ids, id)
	}
	return ids
}

// shutdownGate rejects mutating requests while shutdown is in progress;
// read-only endpoints (health, version, status) remain available.
func (d *daemon) shutdownGate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if d.isShuttingDown() && r.Method != http.MethodGet && r.Method != http.MethodHead {
			writeErr(w, http.StatusServiceUnavailable, "daemon is shutting down: new work is not accepted")
			return
		}
		next.ServeHTTP(w, r)
	})
}
