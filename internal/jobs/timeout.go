package jobs

import (
	"fmt"

	"sandman/client"
)

// NewTimeoutEvidence constructs the initial whole-job deadline evidence armed
// when a job starts: the configured duration string and the coordinator's
// absolute deadline. Expiration is recorded separately when the deadline
// fires.
func NewTimeoutEvidence(configured, deadlineAt string) *client.JobTimeout {
	return &client.JobTimeout{
		SchemaVersion: client.JobTimeoutSchemaVersion,
		Configured:    configured,
		DeadlineAt:    deadlineAt,
	}
}

// RecordJobTimeout applies whole-job deadline expiration evidence to t and
// returns the evidence. It is idempotent: the first expiration timestamp,
// cancellation source, and reason are preserved, and earlier phase-timeout
// evidence already on t is never overwritten. A nil t starts fresh with the
// current schema version; a non-nil t is updated in place.
func RecordJobTimeout(t *client.JobTimeout, cancelledBy, at string) *client.JobTimeout {
	if cancelledBy == "" {
		cancelledBy = "coordinator"
	}
	if t == nil {
		t = &client.JobTimeout{SchemaVersion: client.JobTimeoutSchemaVersion}
	}
	if t.ExpiredAt == "" {
		t.ExpiredAt = at
	}
	if t.CancelledBy == "" {
		t.CancelledBy = cancelledBy
	}
	if t.Reason == "" {
		if t.Configured != "" {
			t.Reason = fmt.Sprintf("job_timeout: execution deadline exceeded after %s (expired %s)", t.Configured, t.ExpiredAt)
		} else {
			t.Reason = fmt.Sprintf("job_timeout: execution deadline exceeded at %s", t.ExpiredAt)
		}
	}
	return t
}

// RecordPhaseTimeout applies phase deadline expiration evidence to t and
// returns the evidence. An empty phase is a whole-job timeout. It is
// idempotent and never overwrites evidence from an earlier expiration: if a
// whole-job (or earlier phase) deadline already expired, t is returned
// unchanged.
func RecordPhaseTimeout(t *client.JobTimeout, phase, configured, deadlineAt, at string) *client.JobTimeout {
	if phase == "" {
		return RecordJobTimeout(t, "coordinator", at)
	}
	if t == nil {
		t = &client.JobTimeout{SchemaVersion: client.JobTimeoutSchemaVersion}
	}
	if t.ExpiredAt == "" {
		t.Phase = phase
		if t.Configured == "" {
			t.Configured = configured
		}
		if deadlineAt != "" {
			t.DeadlineAt = deadlineAt
		}
		t.ExpiredAt = at
		if t.CancelledBy == "" {
			t.CancelledBy = "coordinator"
		}
		cfg := configured
		if cfg == "" {
			cfg = t.Configured
		}
		if cfg != "" {
			t.Reason = fmt.Sprintf("phase_timeout:%s: phase exceeded %s (expired %s)", phase, cfg, t.ExpiredAt)
		} else {
			t.Reason = fmt.Sprintf("phase_timeout:%s: phase exceeded at %s", phase, t.ExpiredAt)
		}
	}
	return t
}
