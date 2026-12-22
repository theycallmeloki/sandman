// Package jobs owns terminal job settlement: the terminal state transition
// (success, failure, killed), the policy that chooses it, its durable
// recording through the caller's authoritative persist callback, terminal
// output completion through the shared publication hook, and the ordering
// between provenance, output publication, and downstream notification.
//
// The package holds no daemon state or globals. The daemon supplies its
// job-record view, its authoritative job-record write, its store, its
// publication primitive, and its notification hooks through the narrow
// interfaces and callback groups in this package.
package jobs

import (
	"errors"
	"strings"

	"sandman/internal/store"
)

// Terminal job states, matching the durable job vocabulary.
const (
	StateSuccess = "success"
	StateFailure = "failure"
	StateKilled  = "killed"
	StateSkipped = "skipped"
)

// ReasonCancelled is the terminal reason recorded for a cancelled job.
const ReasonCancelled = "job cancelled"

// ErrAlreadyTerminal reports that a settlement was refused because the job
// record is already terminal. Settlement is idempotent: a duplicate call
// (for example, after a crash/restart or a panic guard racing the job)
// must not overwrite the durable terminal state or publish again.
var ErrAlreadyTerminal = errors.New("job already terminal")

// IsTerminal reports whether a job state is terminal.
func IsTerminal(state string) bool {
	switch state {
	case StateSuccess, StateFailure, StateKilled, StateSkipped:
		return true
	}
	return false
}

// Record is the settlement projection of one job record. The daemon
// adapts its persisted job record to this interface at the settlement
// boundary; package tests can use an in-memory implementation.
type Record interface {
	JobID() string
	JobPipeline() string
	State() string
	SetState(state string)
	Reason() string
	SetReason(reason string)
	Finished() string
	SetFinished(finished string)
	OutputCommit() string
	SetOutputCommit(commitID string)
	StatsCommit() string
	SetStatsCommit(commitID string)
	Manual() bool
	InputCommits() []string
}

// Recorder applies terminal state transitions. Every transition mutates
// the record and then requires Persist to make it durable: a persistence
// error is returned to the caller and settlement must not proceed to
// publication or notification. A nil Now uses store.Now.
type Recorder struct {
	Rec     Record
	Now     func() string
	Persist func(stage string) error
}

func (r *Recorder) now() string {
	if r.Now != nil {
		return r.Now()
	}
	return store.Now()
}

func (r *Recorder) persist(stage string) error {
	if r.Persist == nil {
		return errors.New("jobs: no persist callback")
	}
	return r.Persist(stage)
}

// Settle records a generic terminal transition. A job that is already
// terminal is rejected with ErrAlreadyTerminal and left untouched.
func (r *Recorder) Settle(state, reason, stage string) error {
	if IsTerminal(r.Rec.State()) {
		return ErrAlreadyTerminal
	}
	r.Rec.SetState(state)
	r.Rec.SetReason(reason)
	if r.Rec.Finished() == "" {
		r.Rec.SetFinished(r.now())
	}
	return r.persist(stage)
}

// Fail records a terminal failure with its reason.
func (r *Recorder) Fail(reason, stage string) error {
	return r.Settle(StateFailure, reason, stage)
}

// Succeed records a terminal success. It preserves any existing reason
// (success is not an error and does not invent one).
func (r *Recorder) Succeed(stage string) error {
	if IsTerminal(r.Rec.State()) {
		return ErrAlreadyTerminal
	}
	r.Rec.SetState(StateSuccess)
	if r.Rec.Finished() == "" {
		r.Rec.SetFinished(r.now())
	}
	return r.persist(stage)
}

// Kill records a cancelled job as killed with the cancellation reason.
func (r *Recorder) Kill(stage string) error {
	return r.Settle(StateKilled, ReasonCancelled, stage)
}

// SetOutputCommit records the job's output commit and persists it. The
// propagated-failure path records its terminal failure before opening the
// empty output revision, then links that revision on the now-terminal
// record, so this update is allowed on a terminal failure record.
func (r *Recorder) SetOutputCommit(commitID, stage string) error {
	r.Rec.SetOutputCommit(commitID)
	return r.persist(stage)
}

// PublishFailure records a terminal publication failure on the job record:
// a killed job stays killed, every other job becomes failure, and the
// publication error is appended to the reason when not already present.
// The update is idempotent once the same failure reason is durable. The
// terminal state must be persisted before returning; the caller decides
// whether a persistence error is logged (the daemon's persist callback
// already records the pipeline failure).
func (r *Recorder) PublishFailure(err error, stage string) error {
	if err == nil {
		return nil
	}
	// Terminal success/skip must never be downgraded by a late or duplicate
	// publication failure; the settled result is immutable.
	if r.Rec.State() == StateSuccess || r.Rec.State() == StateSkipped {
		return ErrAlreadyTerminal
	}
	msg := err.Error()
	if r.Rec.State() != StateKilled {
		r.Rec.SetState(StateFailure)
	}
	if r.Rec.State() == StateFailure && r.Rec.Finished() != "" && strings.Contains(r.Rec.Reason(), msg) {
		return nil
	}
	if r.Rec.Reason() == "" {
		r.Rec.SetReason("publish: " + msg)
	} else if !strings.Contains(r.Rec.Reason(), msg) {
		r.Rec.SetReason(r.Rec.Reason() + "; publish: " + msg)
	}
	if r.Rec.Finished() == "" {
		r.Rec.SetFinished(r.now())
	}
	return r.persist(stage)
}
