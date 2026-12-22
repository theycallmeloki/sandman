package jobs

import (
	"strings"
	"testing"

	"sandman/client"
)

func TestNewTimeoutEvidenceFields(t *testing.T) {
	ev := NewTimeoutEvidence("60ms", "deadline-1")
	if ev == nil || ev.SchemaVersion != client.JobTimeoutSchemaVersion ||
		ev.Configured != "60ms" || ev.DeadlineAt != "deadline-1" ||
		ev.ExpiredAt != "" || ev.Reason != "" || ev.CancelledBy != "" || ev.Phase != "" {
		t.Fatalf("NewTimeoutEvidence = %+v", ev)
	}
}

func TestRecordJobTimeoutEvidenceAndIdempotence(t *testing.T) {
	ev := NewTimeoutEvidence("60ms", "deadline-1")
	got := RecordJobTimeout(ev, "", "expired-1")
	if got != ev {
		t.Fatal("RecordJobTimeout did not update the existing evidence")
	}
	if !strings.HasPrefix(got.Reason, "job_timeout:") ||
		!strings.Contains(got.Reason, "60ms") || !strings.Contains(got.Reason, "expired-1") ||
		got.ExpiredAt != "expired-1" || got.CancelledBy != "coordinator" ||
		got.Phase != "" || got.Configured != "60ms" || got.DeadlineAt != "deadline-1" {
		t.Fatalf("job timeout evidence = %+v", got)
	}
	// A duplicate expiration keeps the first timestamp, source, and reason.
	again := RecordJobTimeout(ev, "worker", "expired-2")
	if again.ExpiredAt != "expired-1" || again.CancelledBy != "coordinator" ||
		again.Reason != got.Reason {
		t.Fatalf("duplicate job timeout changed evidence: %+v", again)
	}

	// Without a configured duration the reason names only the expiration.
	bare := RecordJobTimeout(nil, "worker", "expired-3")
	if bare.SchemaVersion != client.JobTimeoutSchemaVersion ||
		bare.CancelledBy != "worker" || bare.ExpiredAt != "expired-3" ||
		bare.Reason != "job_timeout: execution deadline exceeded at expired-3" {
		t.Fatalf("unconfigured job timeout = %+v", bare)
	}
}

func TestRecordPhaseTimeoutEvidenceAndPrecedence(t *testing.T) {
	ev := NewTimeoutEvidence("200ms", "phase-deadline")
	got := RecordPhaseTimeout(ev, "preparation", "50ms", "phase-deadline-2", "expired-1")
	if got != ev {
		t.Fatal("RecordPhaseTimeout did not update the existing evidence")
	}
	if got.Phase != "preparation" || got.Configured != "200ms" ||
		got.DeadlineAt != "phase-deadline-2" || got.ExpiredAt != "expired-1" ||
		got.CancelledBy != "coordinator" ||
		got.Reason != "phase_timeout:preparation: phase exceeded 50ms (expired expired-1)" {
		t.Fatalf("phase timeout evidence = %+v", got)
	}

	// An already-expired whole-job timeout takes precedence; a late phase
	// expiration leaves every field untouched.
	whole := RecordJobTimeout(NewTimeoutEvidence("40ms", "deadline"), "coordinator", "expired-whole")
	before := *whole
	late := RecordPhaseTimeout(whole, "preparation", "200ms", "phase-deadline", "expired-phase")
	if *late != before {
		t.Fatalf("phase timeout overwrote whole-job evidence: got %+v want %+v", *late, before)
	}

	// Empty phase delegates to whole-job timeout; unconfigured phase reason
	// omits the duration.
	empty := RecordPhaseTimeout(nil, "", "", "", "expired-empty")
	if !strings.HasPrefix(empty.Reason, "job_timeout:") || empty.Phase != "" ||
		empty.CancelledBy != "coordinator" || empty.ExpiredAt != "expired-empty" {
		t.Fatalf("empty-phase timeout = %+v", empty)
	}
	bare := RecordPhaseTimeout(nil, "evaluation", "", "", "expired-bare")
	if bare.Phase != "evaluation" || bare.Reason != "phase_timeout:evaluation: phase exceeded at expired-bare" {
		t.Fatalf("unconfigured phase timeout = %+v", bare)
	}

	// Phase expiration after the job timeout is set but not yet recorded by
	// whole-job rules preserves the phase fields it recorded first.
	phaseThenJob := RecordJobTimeout(bare, "worker", "expired-late")
	if phaseThenJob.Phase != "evaluation" || phaseThenJob.ExpiredAt != "expired-bare" ||
		phaseThenJob.Reason != bare.Reason {
		t.Fatalf("job timeout overwrote earlier phase evidence: %+v", phaseThenJob)
	}
}

func TestRecordPhaseTimeoutMergesExistingConfiguredEvidence(t *testing.T) {
	// A phase timeout armed on top of an existing unexpired whole-job
	// evidence keeps the existing configured duration when the phase call
	// supplies none, and a later expiration never rewrites that evidence.
	ev := NewTimeoutEvidence("200ms", "whole-deadline")
	got := RecordPhaseTimeout(ev, "preparation", "", "", "expired-phase")
	if got.Phase != "preparation" || got.Configured != "200ms" ||
		got.DeadlineAt != "whole-deadline" || got.ExpiredAt != "expired-phase" ||
		got.CancelledBy != "coordinator" ||
		got.Reason != "phase_timeout:preparation: phase exceeded 200ms (expired expired-phase)" {
		t.Fatalf("merged phase timeout evidence = %+v", got)
	}
	again := RecordPhaseTimeout(ev, "evaluation", "10ms", "other-deadline", "expired-late")
	if *again != *got {
		t.Fatalf("second phase timeout changed evidence: got %+v want %+v", *again, *got)
	}
}
