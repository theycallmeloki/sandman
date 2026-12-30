package main

// Worker draining: durable administrative host state, scheduler exclusion,
// lease/in-flight/queue status, timeout and cancellation, and persistence.
//
// A drained host is removed from placement before cache, score, affinity, or
// any pipeline/job constraint is evaluated. Jobs already placed on the host
// keep their leases and finish normally; their resources release through the
// existing settle path. The drain policy may cancel those in-flight jobs
// immediately or after a timeout; queued and unplaced work is never placed on
// a drained host and resumes automatically when the host is undrained.
//
// Drain marks are keyed by worker name and stored atomically under
// <state>/health/worker-drains.json so a drained worker stays drained after a
// daemon restart even if it re-registers. They are separate from the
// ephemeral host registry: a worker that has not registered yet can be
// pre-drained, and a dropped/restarted worker keeps its drain mark until an
// explicit undrain.

import (
	"fmt"
	"log"
	"net/http"
	"path/filepath"
	"sort"
	"time"

	"sandman/client"
	"sandman/internal/stateinventory"
	"sandman/internal/worker/drain"
)

type workerDrainState = drain.State

// applyWorkerDrainStateToHost mirrors the registry's drain mark onto the
// registered execHost wire/placement fields.
func applyWorkerDrainStateToHost(h *execHost, st *workerDrainState) {
	if h == nil || st == nil {
		return
	}
	h.Drained = true
	h.DrainedAt = st.DrainedAt
	h.DrainReason = st.Reason
	h.DrainTimeout = st.Timeout
	h.DrainDeadline = st.Deadline
	h.DrainCancelPolicy = st.CancelPolicy
	h.DrainCancelledAt = st.CancelledAt
	h.DrainCancelledJobs = append([]string(nil), st.CancelledJobs...)
}

func clearWorkerDrainStateFromHost(h *execHost) {
	if h == nil {
		return
	}
	h.Drained = false
	h.DrainedAt = ""
	h.DrainReason = ""
	h.DrainTimeout = ""
	h.DrainDeadline = ""
	h.DrainCancelPolicy = ""
	h.DrainCancelledAt = ""
	h.DrainCancelledJobs = nil
}

// administrativelyExcludedLocked reports whether a host must never be
// selected for new placement: disabled or drained, either on the host record
// or via a persisted/dangling drain mark. Callers hold r.mu.
func (r *hostRegistry) administrativelyExcludedLocked(name string, h *execHost) bool {
	if h != nil && (h.Drained || h.Disabled) {
		return true
	}
	if r != nil && r.drains != nil {
		if _, ok := r.drains[name]; ok {
			return true
		}
	}
	return false
}

// drainStateLocked returns a copy of the active drain mark for name, or nil.
// Callers hold r.mu.
func (r *hostRegistry) drainStateLocked(name string) *workerDrainState {
	if r == nil || r.drains == nil {
		return nil
	}

	return r.drains[name].Clone()
}

func (d *daemon) workerDrainStatePath() string {
	if d == nil || d.state == "" {
		return ""
	}
	return filepath.Join(d.state, stateinventory.RootHealth, drain.FileName)
}

// ensureWorkerDrainsLoaded makes persisted drain marks available to this
// daemon instance exactly once. It is called by daemon construction, the
// drain API, status, and every placement path so directly constructed
// daemons and restarted daemons observe the same durable state.
func (d *daemon) ensureWorkerDrainsLoaded() {
	if d == nil || d.hosts == nil {
		return
	}
	d.hosts.ensureWorkerDrainStore(d.workerDrainStatePath())
}

// ensureWorkerDrainStore binds the registry to path (once) and loads any
// persisted drain marks. A missing file is normal; a corrupt file is logged
// and ignored rather than fabricating drained hosts.
func (r *hostRegistry) ensureWorkerDrainStore(path string) {
	if r == nil || path == "" {
		return
	}
	r.drainStoreOnce.Do(func() {
		r.drainPersistMu.Lock()
		defer r.drainPersistMu.Unlock()

		r.mu.Lock()
		r.drainStorePath = path
		if r.drains == nil {
			r.drains = map[string]*workerDrainState{}
		}
		r.mu.Unlock()

		loaded, err := drain.Load(path)
		if err != nil {
			log.Print(err)
			return
		}
		r.mu.Lock()
		for name, st := range loaded {
			r.drains[name] = st
			if h, ok := r.hosts[name]; ok && h != nil {
				applyWorkerDrainStateToHost(h, st)
			}
		}
		r.mu.Unlock()
	})
}

// Hold the host lock through publication so a failed write cannot change
// placement eligibility.
func (r *hostRegistry) mutateWorkerDrain(name string, change func(*workerDrainState) (*workerDrainState, bool)) (*workerDrainState, *workerDrainState, bool, error) {
	r.drainPersistMu.Lock()
	defer r.drainPersistMu.Unlock()

	r.mu.Lock()
	defer r.mu.Unlock()
	if r.drains == nil {
		r.drains = map[string]*workerDrainState{}
	}

	prev, next, changed, err := drain.Update(r.drainStorePath, r.drains, name, change)
	if changed {
		if next == nil {
			clearWorkerDrainStateFromHost(r.hosts[name])
		} else {
			applyWorkerDrainStateToHost(r.hosts[name], next)
		}
	}
	return prev, next, changed, err
}

func (r *hostRegistry) scheduleWorkerDrainTimer(name string, delay time.Duration, fn func()) {
	if delay < 0 {
		delay = 0
	}
	r.mu.Lock()
	if r.drainTimers == nil {
		r.drainTimers = map[string]*time.Timer{}
	}
	if t := r.drainTimers[name]; t != nil {
		t.Stop()
	}
	r.drainTimers[name] = time.AfterFunc(delay, fn)
	r.mu.Unlock()
}

func (r *hostRegistry) stopWorkerDrainTimer(name string) {
	r.mu.Lock()
	if t := r.drainTimers[name]; t != nil {
		t.Stop()
		delete(r.drainTimers, name)
	}
	r.mu.Unlock()
}

// ---- request resolution / actions ----

type workerDrainAPIError struct {
	status  int
	code    string
	message string
	host    string
}

func (e *workerDrainAPIError) Error() string { return e.message }

func newWorkerDrainAPIError(status int, code, host, format string, args ...any) *workerDrainAPIError {
	return &workerDrainAPIError{status: status, code: code, host: host, message: fmt.Sprintf(format, args...)}
}

func validateWorkerDrainHost(name string) *workerDrainAPIError {
	if err := drain.ValidateHost(name); err != nil {
		return newWorkerDrainAPIError(http.StatusBadRequest, err.Code, name, "%s", err.Message)
	}
	return nil
}

// drainWorkerHost applies a drain request to name. The returned result
// reflects post-mutation lease/queue state; it does not block waiting for
// in-flight jobs to finish.
func (d *daemon) drainWorkerHost(name string, req client.WorkerDrainRequest) (client.WorkerDrainResult, *workerDrainAPIError) {
	d.ensureWorkerDrainsLoaded()
	if err := validateWorkerDrainHost(name); err != nil {
		return client.WorkerDrainResult{}, err
	}
	if d.hosts == nil {
		return client.WorkerDrainResult{}, newWorkerDrainAPIError(http.StatusInternalServerError,
			client.WorkerDrainCodeStatusUnavailable, name, "host registry unavailable")
	}

	policy, invalid := drain.Parse(req)
	if invalid != nil {
		return client.WorkerDrainResult{}, newWorkerDrainAPIError(http.StatusBadRequest, invalid.Code, name, "%s", invalid.Message)
	}
	now := d.hosts.clock()
	_, state, changed, mutErr := d.hosts.mutateWorkerDrain(name, func(prev *workerDrainState) (*workerDrainState, bool) {
		return policy.Apply(prev, now)
	})
	if mutErr != nil {
		d.recordMetadataWriteFailure()
		log.Printf("worker drain %q: persist state: %v", name, mutErr)
		return client.WorkerDrainResult{}, newWorkerDrainAPIError(http.StatusInternalServerError,
			client.WorkerDrainCodePersistenceFailed, name, "persist worker drain state")
	}

	// An idempotent re-drain leaves any pending cancellation untouched.
	if changed && state != nil {
		switch {
		case state.CancelPolicy == client.WorkerDrainPolicyCancel && state.Deadline == "" && state.CancelledAt == "":
			d.hosts.stopWorkerDrainTimer(name)
			d.cancelDrainedHostJobs(name)
		case state.CancelPolicy == client.WorkerDrainPolicyCancel && state.Deadline != "" && state.CancelledAt == "":
			deadline, err := time.Parse(time.RFC3339Nano, state.Deadline)
			delay := time.Duration(0)
			if err == nil {
				delay = time.Until(deadline)
			}
			expected := state.Deadline
			d.hosts.scheduleWorkerDrainTimer(name, delay, func() {
				d.fireWorkerDrainDeadline(name, expected)
			})
		default:
			d.hosts.stopWorkerDrainTimer(name)
		}
	}
	res := client.WorkerDrainResult{
		SchemaVersion: client.WorkerDrainSchemaVersion,
		Action:        client.WorkerDrainActionDrain,
	}
	hostStatus, ok := d.workerDrainHostStatus(name, now)
	if !ok {
		return client.WorkerDrainResult{}, newWorkerDrainAPIError(http.StatusInternalServerError,
			client.WorkerDrainCodeStatusUnavailable, name, "worker drain status unavailable")
	}
	res.Host = hostStatus
	if changed && state != nil {
		d.emitWorkerDrainedEvent(state, hostStatus, now.UTC())
	}
	return res, nil
}

func (d *daemon) undrainWorkerHost(name string) (client.WorkerDrainResult, *workerDrainAPIError) {
	d.ensureWorkerDrainsLoaded()
	if err := validateWorkerDrainHost(name); err != nil {
		return client.WorkerDrainResult{}, err
	}
	if d.hosts == nil {
		return client.WorkerDrainResult{}, newWorkerDrainAPIError(http.StatusInternalServerError,
			client.WorkerDrainCodeStatusUnavailable, name, "host registry unavailable")
	}

	prevState, _, changed, err := d.hosts.mutateWorkerDrain(name, func(prev *workerDrainState) (*workerDrainState, bool) { return nil, prev != nil })
	if err != nil {
		d.recordMetadataWriteFailure()
		log.Printf("worker undrain %q: persist state: %v", name, err)
		return client.WorkerDrainResult{}, newWorkerDrainAPIError(http.StatusInternalServerError,
			client.WorkerDrainCodePersistenceFailed, name, "persist worker drain state")
	}
	// A timer callback checks the current state/deadline, but stop it
	// eagerly so an undrained host has no lingering deadline timer.
	if changed {
		d.hosts.stopWorkerDrainTimer(name)
	}
	if !changed && !d.hosts.isRegistered(name) {
		return client.WorkerDrainResult{}, newWorkerDrainAPIError(http.StatusNotFound,
			client.WorkerDrainCodeHostNotFound, name, "host %q is not registered and has no drain state", name)
	}
	res := client.WorkerDrainResult{
		SchemaVersion: client.WorkerDrainSchemaVersion,
		Action:        client.WorkerDrainActionUndrain,
	}
	if hostStatus, ok := d.workerDrainHostStatus(name, d.hosts.clock()); ok {
		res.Host = hostStatus
	} else {
		res.Host = emptyWorkerDrainHostStatus(name)
	}
	if changed {
		d.emitWorkerUndrainedEvent(name, prevState, res.Host, d.hosts.clock().UTC())
	}
	return res, nil
}

func emptyWorkerDrainHostStatus(name string) client.WorkerDrainHostStatus {
	return client.WorkerDrainHostStatus{
		Name:         name,
		State:        client.WorkerDrainStateActive,
		Labels:       []string{},
		Leases:       []client.WorkerDrainLease{},
		Schedulable:  false,
		CancelPolicy: "",
	}
}

func (r *hostRegistry) isRegistered(name string) bool {
	if r == nil {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	_, ok := r.hosts[name]
	return ok
}

func (r *hostRegistry) leaseJobIDsLocked(host string) []string {
	if r == nil || len(r.leases) == 0 {
		return nil
	}
	seen := map[string]struct{}{}
	ids := make([]string, 0)
	for _, lease := range r.leases {
		if lease == nil || lease.host != host || lease.jobID == "" {
			continue
		}
		if _, dup := seen[lease.jobID]; dup {
			continue
		}
		seen[lease.jobID] = struct{}{}
		ids = append(ids, lease.jobID)
	}
	sort.Strings(ids)
	return ids
}

// Return job IDs even if persisting the cancellation failed, so in-flight
// work can still be stopped.
func (r *hostRegistry) cancelDrain(name, expected string, now time.Time) ([]string, error) {
	var captured []string
	_, _, _, err := r.mutateWorkerDrain(name, func(prev *workerDrainState) (*workerDrainState, bool) {
		if !prev.CancellationDue(expected, now) {
			return prev, false
		}
		captured = r.leaseJobIDsLocked(name)
		prev.CancelledAt = now.UTC().Format(time.RFC3339Nano)
		prev.CancelledJobs = captured
		return prev, true
	})
	return captured, err
}

func (d *daemon) cancelDrainedHostJobs(name string) {
	if d == nil || d.hosts == nil {
		return
	}
	ids, err := d.hosts.cancelDrain(name, "", d.hosts.clock())
	if err != nil {
		d.recordMetadataWriteFailure()
		log.Printf("worker drain %q: persist cancellation: %v", name, err)
	}
	d.cancelWorkerDrainJobs(name, ids)
}

func (d *daemon) fireWorkerDrainDeadline(name, expectedDeadline string) {
	if d == nil || d.hosts == nil {
		return
	}
	now := d.hosts.clock()
	ids, err := d.hosts.cancelDrain(name, expectedDeadline, now)
	if err != nil {
		d.recordMetadataWriteFailure()
		log.Printf("worker drain %q: persist timeout cancellation: %v", name, err)
	}
	d.cancelWorkerDrainJobs(name, ids)
}

func (d *daemon) cancelWorkerDrainJobs(host string, ids []string) {
	for _, id := range ids {
		if _, err := d.jobCancellation().CancelNoWait(id); err != nil {
			// A job may have settled between lease snapshot and cancel; a
			// missing job is already terminal, never a drain failure.
			log.Printf("worker drain %q: cancel job %q: %v", host, id, err)
		}
	}
}

// ---- status ----

// workerDrainHostStatus returns one host's status from the current snapshot.
func (d *daemon) workerDrainHostStatus(name string, now time.Time) (client.WorkerDrainHostStatus, bool) {
	status := d.buildWorkerDrainStatus(now)
	for _, h := range status.Hosts {
		if h.Name == name {
			return h, true
		}
	}
	return client.WorkerDrainHostStatus{}, false
}

func (d *daemon) buildWorkerDrainStatus(now time.Time) client.WorkerDrainStatus {
	d.ensureWorkerDrainsLoaded()

	if d == nil || d.hosts == nil {
		return drain.Status(now, nil, nil)
	}
	r := d.hosts
	snaps := map[string]drain.Host{}
	byName := map[string][]client.WorkerDrainLease{}

	r.mu.Lock()
	if r.leases != nil {
		for _, lease := range r.leases {
			if lease == nil {
				continue
			}
			l := client.WorkerDrainLease{
				JobID:       lease.jobID,
				Pipeline:    lease.pipeline,
				GPUs:        append([]int(nil), lease.gpus...),
				CPUMillis:   lease.cpuMillis,
				MemoryBytes: lease.memoryBytes,
				DiskBytes:   lease.diskBytes,
				AcquiredAt:  lease.acquiredAt,
			}
			byName[lease.host] = append(byName[lease.host], l)
		}
	}
	for name, h := range r.hosts {
		if h == nil {
			continue
		}

		hs := drain.Host{
			Registered: true, Live: r.liveLocked(h), Disabled: h.Disabled,
			Labels: append([]string(nil), h.Labels...), GPUCount: len(h.Gpus),
		}
		if st := r.drainStateLocked(name); st != nil {
			hs.Drain = st
		} else if h.Drained {
			hs.Drain = &workerDrainState{
				Host:          name,
				DrainedAt:     h.DrainedAt,
				Reason:        h.DrainReason,
				Timeout:       h.DrainTimeout,
				Deadline:      h.DrainDeadline,
				CancelPolicy:  h.DrainCancelPolicy,
				CancelledAt:   h.DrainCancelledAt,
				CancelledJobs: append([]string(nil), h.DrainCancelledJobs...),
			}
		}
		snaps[name] = hs
	}
	for name, st := range r.drains {
		if _, ok := snaps[name]; ok || st == nil {
			continue
		}

		snaps[name] = drain.Host{Drain: st.Clone()}
	}
	r.mu.Unlock()

	out := drain.Status(now, snaps, byName)
	out.Queue = d.workerDrainQueue(now, out.Hosts)
	return out
}

// workerDrainQueue reads only jobs in the live active-job registry.
func (d *daemon) workerDrainQueue(now time.Time, hosts []client.WorkerDrainHostStatus) client.WorkerDrainQueueStatus {
	d.jobsMu.Lock()
	ids := make([]string, 0, len(d.running))
	for id := range d.running {
		ids = append(ids, id)
	}
	d.jobsMu.Unlock()
	sort.Strings(ids)

	var waiting []drain.WaitingJob
	for _, id := range ids {
		rec, err := d.loadJobRec(id)
		if err != nil || rec == nil || terminalJobState(rec.State) {
			continue
		}
		kind := ""
		switch {
		case rec.State == stateQueued:
			kind = "queued"
		case rec.State == stateRunning && rec.PlacementDecision != nil && rec.PlacementDecision.Mode == "unplaceable":
			kind = "unplaced"
		default:
			continue
		}
		label, gpuReq, pin := d.workerDrainJobConstraints(rec)

		job := drain.WaitingJob{
			ID: rec.ID, Pipeline: rec.Pipeline, State: kind, Started: rec.Started,
			Label: label, GPURequest: gpuReq, Pin: pin,
		}
		if rec.PlacementDecision != nil {
			job.Reason = rec.PlacementDecision.WaitingReason
		}
		waiting = append(waiting, job)
	}
	return drain.Queue(now, hosts, waiting)
}

func (d *daemon) workerDrainJobConstraints(rec *jobRec) (label string, gpuReq int, pin string) {
	if rec == nil {
		return "", 0, ""
	}

	label, gpuReq, pin = drain.Constraints(rec.PlacementDecision)
	if label != "" || gpuReq > 0 || pin != "" {
		return label, gpuReq, pin
	}
	if d != nil && d.state != "" {
		if pl, err := d.loadPipeline(rec.Pipeline); err == nil && pl != nil {
			p := pipelineExplainPlacement(*pl)
			label = p.Label
			gpuReq = p.GPURequest
		}
	}
	return label, gpuReq, pin
}
