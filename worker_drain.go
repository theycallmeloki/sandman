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
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"sandman/client"
	"sandman/internal/stateinventory"
)

const (
	workerDrainStateFileName  = "worker-drains.json"
	workerDrainStateSchema    = 1
	workerDrainMaxNameLen     = 256
	workerDrainMaxReasonRunes = 160
	workerDrainQueueListLimit = 100
)

// workerDrainState is one persisted drain mark. The presence of an entry means
// the host is administratively drained; undrain removes it.
type workerDrainState struct {
	Host          string   `json:"host"`
	DrainedAt     string   `json:"drainedAt"`
	Reason        string   `json:"reason,omitempty"`
	Timeout       string   `json:"timeout,omitempty"` // canonical Go duration; empty means no timeout
	Deadline      string   `json:"deadline,omitempty"`
	CancelPolicy  string   `json:"cancelPolicy"` // wait | cancel
	CancelledAt   string   `json:"cancelledAt,omitempty"`
	CancelledJobs []string `json:"cancelledJobs,omitempty"`
}

type workerDrainFile struct {
	SchemaVersion int                `json:"schemaVersion"`
	Drains        []workerDrainState `json:"drains"`
}

func cloneWorkerDrainState(st *workerDrainState) workerDrainState {
	if st == nil {
		return workerDrainState{}
	}
	out := *st
	if len(st.CancelledJobs) > 0 {
		out.CancelledJobs = append([]string(nil), st.CancelledJobs...)
	} else {
		out.CancelledJobs = nil
	}
	return out
}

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
	st, ok := r.drains[name]
	if !ok || st == nil {
		return nil
	}
	cp := cloneWorkerDrainState(st)
	return &cp
}

// ---- persistence ----

func (d *daemon) workerDrainStatePath() string {
	if d == nil || d.state == "" {
		return ""
	}
	return filepath.Join(d.state, stateinventory.RootHealth, workerDrainStateFileName)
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

		b, err := os.ReadFile(path)
		if err != nil {
			if !os.IsNotExist(err) {
				log.Printf("worker drain state: read %s: %v", path, err)
			}
			return
		}
		var file workerDrainFile
		if err := json.Unmarshal(b, &file); err != nil {
			log.Printf("worker drain state: decode %s: %v", path, err)
			return
		}
		if file.SchemaVersion != 0 && file.SchemaVersion != workerDrainStateSchema {
			log.Printf("worker drain state: unsupported schemaVersion %d in %s", file.SchemaVersion, path)
			return
		}
		loaded := make(map[string]*workerDrainState, len(file.Drains))
		for i := range file.Drains {
			st := file.Drains[i]
			if strings.TrimSpace(st.Host) == "" || len(st.Host) > workerDrainMaxNameLen {
				continue
			}
			st.Host = file.Drains[i].Host
			if st.CancelPolicy != client.WorkerDrainPolicyCancel && st.CancelPolicy != client.WorkerDrainPolicyWait {
				st.CancelPolicy = client.WorkerDrainPolicyWait
			}
			if st.Deadline != "" {
				if _, err := time.Parse(time.RFC3339Nano, st.Deadline); err != nil {
					st.Deadline = ""
				}
			}
			st.CancelledJobs = append([]string(nil), file.Drains[i].CancelledJobs...)
			sort.Strings(st.CancelledJobs)
			cp := st
			loaded[st.Host] = &cp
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

func (r *hostRegistry) writeWorkerDrainFileLocked(states []workerDrainState) error {
	path := r.drainStorePath
	if path == "" {
		return nil
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("worker drain state: create directory: %w", err)
	}
	b, err := json.MarshalIndent(workerDrainFile{
		SchemaVersion: workerDrainStateSchema,
		Drains:        states,
	}, "", "  ")
	if err != nil {
		return fmt.Errorf("worker drain state: encode: %w", err)
	}
	f, err := os.CreateTemp(dir, ".tmp-worker-drains-*")
	if err != nil {
		return fmt.Errorf("worker drain state: create temp: %w", err)
	}
	tmp := f.Name()
	if _, err := f.Write(b); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return fmt.Errorf("worker drain state: write: %w", err)
	}
	if err := f.Chmod(0o644); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return fmt.Errorf("worker drain state: chmod: %w", err)
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("worker drain state: close: %w", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("worker drain state: publish: %w", err)
	}
	return nil
}

// mutateWorkerDrain serializes drain-state updates, persists the complete map
// atomically, and only then commits the in-memory change (plus the mirrored
// execHost fields). A persistence failure leaves both the file and in-memory
// state unchanged, so a failed drain never silently becomes active or a
// failed undrain never silently loses the mark.
func (r *hostRegistry) mutateWorkerDrain(name string, fn func(prev *workerDrainState, existed bool) (next *workerDrainState, changed bool, err error)) (prevOut, nextOut *workerDrainState, changedOut bool, errOut error) {
	r.drainPersistMu.Lock()
	defer r.drainPersistMu.Unlock()

	r.mu.Lock()
	defer r.mu.Unlock()
	if r.drains == nil {
		r.drains = map[string]*workerDrainState{}
	}
	var prev *workerDrainState
	if st, ok := r.drains[name]; ok && st != nil {
		cp := cloneWorkerDrainState(st)
		prev = &cp
	}
	next, changed, err := fn(prev, prev != nil)
	if err != nil {
		return prev, nil, false, err
	}
	if !changed {
		return prev, prev, false, nil
	}

	snaps := make([]workerDrainState, 0, len(r.drains)+1)
	for n, st := range r.drains {
		if n == name || st == nil {
			continue
		}
		snaps = append(snaps, cloneWorkerDrainState(st))
	}
	var commit *workerDrainState
	if next != nil {
		cp := cloneWorkerDrainState(next)
		cp.Host = name
		commit = &cp
		snaps = append(snaps, *commit)
	}
	sort.Slice(snaps, func(i, j int) bool { return snaps[i].Host < snaps[j].Host })
	if err := r.writeWorkerDrainFileLocked(snaps); err != nil {
		return prev, nil, false, err
	}
	if commit == nil {
		delete(r.drains, name)
		if h, ok := r.hosts[name]; ok && h != nil {
			clearWorkerDrainStateFromHost(h)
		}
	} else {
		st := cloneWorkerDrainState(commit)
		r.drains[name] = &st
		if h, ok := r.hosts[name]; ok && h != nil {
			applyWorkerDrainStateToHost(h, &st)
		}
	}
	var nextCopy *workerDrainState
	if commit != nil {
		cp := cloneWorkerDrainState(commit)
		nextCopy = &cp
	}
	return prev, nextCopy, true, nil
}

// ---- timers ----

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
	if name == "" || len(name) > workerDrainMaxNameLen || !utf8.ValidString(name) || strings.TrimSpace(name) == "" {
		return newWorkerDrainAPIError(http.StatusBadRequest, client.WorkerDrainCodeInvalidHost, name,
			"host name must be 1..%d printable characters", workerDrainMaxNameLen)
	}
	for _, r := range name {
		if r < 0x20 || r == 0x7f {
			return newWorkerDrainAPIError(http.StatusBadRequest, client.WorkerDrainCodeInvalidHost, name,
				"host name must be 1..%d printable characters", workerDrainMaxNameLen)
		}
	}
	return nil
}

func validateWorkerDrainReason(reason string) (string, *workerDrainAPIError) {
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return "", nil
	}
	if !utf8.ValidString(reason) || utf8.RuneCountInString(reason) > workerDrainMaxReasonRunes {
		return "", newWorkerDrainAPIError(http.StatusBadRequest, client.WorkerDrainCodeInvalidReason, "",
			"reason must be at most %d printable characters", workerDrainMaxReasonRunes)
	}
	for _, r := range reason {
		if r < 0x20 || r == 0x7f {
			return "", newWorkerDrainAPIError(http.StatusBadRequest, client.WorkerDrainCodeInvalidReason, "",
				"reason must be at most %d printable characters", workerDrainMaxReasonRunes)
		}
	}
	return reason, nil
}

func normalizeWorkerDrainPolicy(s string) (string, *workerDrainAPIError) {
	s = strings.ToLower(strings.TrimSpace(s))
	switch s {
	case "":
		return "", nil
	case client.WorkerDrainPolicyWait, client.WorkerDrainPolicyCancel:
		return s, nil
	default:
		return "", newWorkerDrainAPIError(http.StatusBadRequest, client.WorkerDrainCodeInvalidCancelPolicy, "",
			"cancelPolicy must be %q or %q", client.WorkerDrainPolicyWait, client.WorkerDrainPolicyCancel)
	}
}

// drainWorkerHost applies a drain request to name. The returned result
// reflects post-mutation lease/queue state; it does not block waiting for
// in-flight jobs to finish.
func (d *daemon) drainWorkerHost(name string, req client.WorkerDrainRequest) (client.WorkerDrainResult, *workerDrainAPIError) {
	d.ensureWorkerDrainsLoaded()
	if err := validateWorkerDrainHost(name); err != nil {
		err.host = name
		return client.WorkerDrainResult{}, err
	}
	if d.hosts == nil {
		return client.WorkerDrainResult{}, newWorkerDrainAPIError(http.StatusInternalServerError,
			client.WorkerDrainCodeStatusUnavailable, name, "host registry unavailable")
	}
	reason, reasonErr := validateWorkerDrainReason(req.Reason)
	if reasonErr != nil {
		reasonErr.host = name
		return client.WorkerDrainResult{}, reasonErr
	}
	policyReq, policyErr := normalizeWorkerDrainPolicy(req.CancelPolicy)
	if policyErr != nil {
		policyErr.host = name
		return client.WorkerDrainResult{}, policyErr
	}
	if req.Cancel && policyReq == client.WorkerDrainPolicyWait {
		return client.WorkerDrainResult{}, newWorkerDrainAPIError(http.StatusBadRequest,
			client.WorkerDrainCodeInvalidCancelPolicy, name,
			"cancel=true conflicts with cancelPolicy=%q", client.WorkerDrainPolicyWait)
	}
	timeoutProvided := req.Timeout != ""
	var timeoutDur time.Duration
	if timeoutProvided {
		dur, err := time.ParseDuration(req.Timeout)
		if err != nil || dur < 0 {
			return client.WorkerDrainResult{}, newWorkerDrainAPIError(http.StatusBadRequest,
				client.WorkerDrainCodeInvalidTimeout, name,
				"timeout must be a non-negative duration such as 30s")
		}
		timeoutDur = dur
	}
	// A request with no options at all is an idempotent drain of an
	// already-drained host; it must not erase its policy.
	anyOption := timeoutProvided || policyReq != "" || req.Cancel || reason != ""

	now := d.hosts.clock()
	var (
		state   *workerDrainState
		changed bool
		mutErr  error
	)
	_, state, changed, mutErr = d.hosts.mutateWorkerDrain(name, func(prev *workerDrainState, existed bool) (*workerDrainState, bool, error) {
		if existed && !anyOption {
			cp := cloneWorkerDrainState(prev)
			return &cp, false, nil
		}
		timeout := time.Duration(0)
		timeoutText := ""
		if existed {
			if prev.Timeout != "" {
				if parsed, err := time.ParseDuration(prev.Timeout); err == nil && parsed > 0 {
					timeout = parsed
					timeoutText = parsed.String()
				}
			}
		}
		if timeoutProvided {
			timeout = timeoutDur
			if timeout > 0 {
				timeoutText = timeout.String()
			} else {
				timeoutText = ""
			}
		}
		policy := policyReq
		if policy == "" && existed {
			policy = prev.CancelPolicy
		}
		if req.Cancel {
			policy = client.WorkerDrainPolicyCancel
			if !timeoutProvided {
				timeout = 0
				timeoutText = ""
			}
		}
		if policy == "" {
			if timeout > 0 {
				policy = client.WorkerDrainPolicyCancel
			} else {
				policy = client.WorkerDrainPolicyWait
			}
		}
		reasonOut := reason
		if existed && reasonOut == "" {
			reasonOut = prev.Reason
		}
		drainedAt := now.UTC().Format(time.RFC3339Nano)
		if existed && prev.DrainedAt != "" {
			drainedAt = prev.DrainedAt
		}
		deadline := ""
		if timeout > 0 {
			deadline = now.Add(timeout).UTC().Format(time.RFC3339Nano)
		}
		next := &workerDrainState{
			Host:         name,
			DrainedAt:    drainedAt,
			Reason:       reasonOut,
			Timeout:      timeoutText,
			Deadline:     deadline,
			CancelPolicy: policy,
		}
		// Preserve cancellation history only when the cancellation policy
		// and deadline are unchanged; a new policy is a new drain action.
		if existed && prev.CancelPolicy == next.CancelPolicy && prev.Deadline == next.Deadline {
			next.CancelledAt = prev.CancelledAt
			next.CancelledJobs = append([]string(nil), prev.CancelledJobs...)
		}
		return next, true, nil
	})
	if mutErr != nil {
		d.recordMetadataWriteFailure()
		log.Printf("worker drain %q: persist state: %v", name, mutErr)
		return client.WorkerDrainResult{}, newWorkerDrainAPIError(http.StatusInternalServerError,
			client.WorkerDrainCodePersistenceFailed, name, "persist worker drain state")
	}

	// Apply the timer/cancellation policy only when the state changed or
	// the host is not yet cancelled. An idempotent re-drain leaves an
	// existing timer/cancellation untouched.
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
		err.host = name
		return client.WorkerDrainResult{}, err
	}
	if d.hosts == nil {
		return client.WorkerDrainResult{}, newWorkerDrainAPIError(http.StatusInternalServerError,
			client.WorkerDrainCodeStatusUnavailable, name, "host registry unavailable")
	}
	prevState, _, changed, err := d.hosts.mutateWorkerDrain(name, func(prev *workerDrainState, existed bool) (*workerDrainState, bool, error) {
		if !existed {
			return nil, false, nil
		}
		return nil, true, nil
	})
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

// cancelDrainImmediately records and returns the in-flight jobs cancelled by
// an immediate cancel-policy drain. The persistence error (if any) is logged
// and still returns the job ids so callers cancel the actual work.
func (r *hostRegistry) cancelDrainImmediately(name string, now time.Time) ([]string, error) {
	var captured []string
	_, _, _, err := r.mutateWorkerDrain(name, func(prev *workerDrainState, existed bool) (*workerDrainState, bool, error) {
		if !existed || prev == nil || prev.CancelPolicy != client.WorkerDrainPolicyCancel || prev.Deadline != "" || prev.CancelledAt != "" {
			return prev, false, nil
		}
		captured = r.leaseJobIDsLocked(name)
		next := cloneWorkerDrainState(prev)
		next.CancelledAt = now.UTC().Format(time.RFC3339Nano)
		next.CancelledJobs = append([]string(nil), captured...)
		return &next, true, nil
	})
	return captured, err
}

// completeDrainDeadline applies a timeout cancellation when the current drain
// still matches expectedDeadline and is due at now.
func (r *hostRegistry) completeDrainDeadline(name, expectedDeadline string, now time.Time) ([]string, bool, error) {
	var captured []string
	applied := false
	_, _, _, err := r.mutateWorkerDrain(name, func(prev *workerDrainState, existed bool) (*workerDrainState, bool, error) {
		if !existed || prev == nil || prev.CancelPolicy != client.WorkerDrainPolicyCancel ||
			prev.Deadline != expectedDeadline || prev.CancelledAt != "" {
			return prev, false, nil
		}
		deadline, err := time.Parse(time.RFC3339Nano, prev.Deadline)
		if err != nil || now.Before(deadline) {
			return prev, false, nil
		}
		captured = r.leaseJobIDsLocked(name)
		applied = true
		next := cloneWorkerDrainState(prev)
		next.CancelledAt = now.UTC().Format(time.RFC3339Nano)
		next.CancelledJobs = append([]string(nil), captured...)
		return &next, true, nil
	})
	return captured, applied, err
}

func (d *daemon) cancelDrainedHostJobs(name string) {
	if d == nil || d.hosts == nil {
		return
	}
	ids, err := d.hosts.cancelDrainImmediately(name, d.hosts.clock())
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
	ids, applied, err := d.hosts.completeDrainDeadline(name, expectedDeadline, now)
	if err != nil {
		d.recordMetadataWriteFailure()
		log.Printf("worker drain %q: persist timeout cancellation: %v", name, err)
	}
	if !applied && len(ids) == 0 && err == nil {
		return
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
	out := client.WorkerDrainStatus{
		SchemaVersion: client.WorkerDrainSchemaVersion,
		GeneratedAt:   now.UTC().Format(time.RFC3339Nano),
		Hosts:         []client.WorkerDrainHostStatus{},
		Queue: client.WorkerDrainQueueStatus{
			Jobs: []client.WorkerDrainQueuedJob{},
		},
	}
	if d == nil || d.hosts == nil {
		return out
	}
	r := d.hosts
	type hostSnap struct {
		host       execHost
		registered bool
		live       bool
		drain      *workerDrainState
	}
	snaps := map[string]*hostSnap{}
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
		hs := &hostSnap{
			host:       cloneHost(h),
			registered: true,
			live:       r.liveLocked(h),
		}
		if st := r.drainStateLocked(name); st != nil {
			hs.drain = st
		} else if h.Drained {
			hs.drain = &workerDrainState{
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
		cp := cloneWorkerDrainState(st)
		snaps[name] = &hostSnap{drain: &cp}
	}
	r.mu.Unlock()

	names := make([]string, 0, len(snaps))
	for name := range snaps {
		names = append(names, name)
	}
	sort.Strings(names)

	for _, name := range names {
		s := snaps[name]
		leases := byName[name]
		sort.Slice(leases, func(i, j int) bool {
			if leases[i].AcquiredAt != leases[j].AcquiredAt {
				return leases[i].AcquiredAt < leases[j].AcquiredAt
			}
			if leases[i].JobID != leases[j].JobID {
				return leases[i].JobID < leases[j].JobID
			}
			return leases[i].Pipeline < leases[j].Pipeline
		})
		hs := client.WorkerDrainHostStatus{
			Name:       name,
			Registered: s.registered,
			Live:       s.live,
			Disabled:   s.registered && s.host.Disabled,
			Drained:    s.drain != nil,
			State:      client.WorkerDrainStateActive,
			Labels:     []string{},
			LeaseCount: len(leases),
			InFlight:   len(leases),
			Leases:     leases,
		}
		if hs.Leases == nil {
			hs.Leases = []client.WorkerDrainLease{}
		}
		if s.registered {
			hs.Labels = append([]string{}, s.host.Labels...)
			if hs.Labels == nil {
				hs.Labels = []string{}
			}
			hs.GPUCount = len(s.host.Gpus)
		}
		if s.drain != nil {
			hs.DrainedAt = s.drain.DrainedAt
			hs.Reason = s.drain.Reason
			hs.Timeout = s.drain.Timeout
			hs.Deadline = s.drain.Deadline
			hs.CancelPolicy = s.drain.CancelPolicy
			hs.CancelledAt = s.drain.CancelledAt
			hs.CancelledJobs = append([]string(nil), s.drain.CancelledJobs...)
			if dl, err := time.Parse(time.RFC3339Nano, s.drain.Deadline); err == nil && !now.Before(dl) {
				hs.TimedOut = true
			}
			if len(leases) > 0 {
				hs.State = client.WorkerDrainStateDraining
			} else {
				hs.State = client.WorkerDrainStateDrained
			}
		}
		for _, lease := range leases {
			hs.ReservedCPUMillis += lease.CPUMillis
			hs.ReservedMemoryBytes += lease.MemoryBytes
			hs.ReservedDiskBytes += lease.DiskBytes
			hs.ReservedGPUs += len(lease.GPUs)
		}
		hs.Schedulable = hs.Registered && hs.Live && !hs.Drained && !hs.Disabled
		out.Hosts = append(out.Hosts, hs)
		if hs.Registered {
			out.RegisteredHosts++
		}
		if hs.Drained {
			out.DrainedHosts++
		}
		if hs.State == client.WorkerDrainStateDraining {
			out.DrainingHosts++
		}
		out.InFlightJobs += hs.InFlight
		out.LeaseCount += hs.LeaseCount
	}

	out.Queue = d.workerDrainQueue(now, out.Hosts)
	return out
}

// workerDrainQueue derives queued/unplaced work from the live active-job
// registry (the same bounded authority health uses; never a historical scan).
func (d *daemon) workerDrainQueue(now time.Time, hosts []client.WorkerDrainHostStatus) client.WorkerDrainQueueStatus {
	out := client.WorkerDrainQueueStatus{Jobs: []client.WorkerDrainQueuedJob{}}
	if d == nil {
		return out
	}
	d.jobsMu.Lock()
	ids := make([]string, 0, len(d.running))
	for id := range d.running {
		ids = append(ids, id)
	}
	d.jobsMu.Unlock()
	sort.Strings(ids)

	var waiting []client.WorkerDrainQueuedJob
	var oldest int64 = -1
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
		if kind == "queued" {
			out.Queued++
		} else {
			out.Unplaced++
		}
		if t, ok := parseHealthTime(rec.Started); ok {
			age := int64(now.Sub(t).Seconds())
			if age < 0 {
				age = 0
			}
			if oldest < 0 || age > oldest {
				oldest = age
			}
		}
		label, gpuReq, pin := d.workerDrainJobConstraints(rec)
		var waitingOn []string
		for i := range hosts {
			hs := &hosts[i]
			if !hs.Drained {
				continue
			}
			if pin != "" && pin != hs.Name {
				continue
			}
			if pin == "" && label != "" {
				found := false
				for _, l := range hs.Labels {
					if l == label {
						found = true
						break
					}
				}
				if !found {
					continue
				}
			}
			if gpuReq > 0 && hs.GPUCount < gpuReq {
				continue
			}
			if pin != "" || label != "" || gpuReq > 0 {
				waitingOn = append(waitingOn, hs.Name)
				hs.WaitingJobs++
			}
		}
		sort.Strings(waitingOn)
		reason := ""
		if rec.PlacementDecision != nil {
			reason = rec.PlacementDecision.WaitingReason
		}
		waiting = append(waiting, client.WorkerDrainQueuedJob{
			ID:              rec.ID,
			Pipeline:        rec.Pipeline,
			State:           kind,
			Started:         rec.Started,
			QueueAgeSeconds: float64(maxInt64(ageSecondsAt(now, rec.Started), 0)),
			PlacementLabel:  label,
			GPURequest:      gpuReq,
			WaitingOn:       waitingOn,
			Reason:          reason,
		})
		if len(waitingOn) > 0 {
			out.WaitingOnDrained++
		}
	}
	sort.Slice(waiting, func(i, j int) bool {
		if waiting[i].Started != waiting[j].Started {
			return waiting[i].Started < waiting[j].Started
		}
		return waiting[i].ID < waiting[j].ID
	})
	if len(waiting) > workerDrainQueueListLimit {
		out.Truncated = true
		waiting = waiting[:workerDrainQueueListLimit]
	}
	if oldest >= 0 {
		v := oldest
		out.OldestAgeSeconds = &v
	}
	if len(waiting) > 0 {
		out.Jobs = append(out.Jobs, waiting...)
	}
	return out
}

func ageSecondsAt(now time.Time, ts string) int64 {
	t, ok := parseHealthTime(ts)
	if !ok {
		return 0
	}
	age := int64(now.Sub(t).Seconds())
	if age < 0 {
		return 0
	}
	return age
}

func (d *daemon) workerDrainJobConstraints(rec *jobRec) (label string, gpuReq int, pin string) {
	if rec == nil {
		return "", 0, ""
	}
	if dec := rec.PlacementDecision; dec != nil {
		if len(dec.Constraints.RequiredLabels) > 0 {
			label = dec.Constraints.RequiredLabels[0]
		}
		gpuReq = dec.Constraints.GPURequest
		for _, o := range dec.Overrides {
			if o.Source == "job" && o.Type == "host" && o.Value != "" {
				pin = o.Value
			}
		}
		if label != "" || gpuReq > 0 || pin != "" {
			return label, gpuReq, pin
		}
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
