package jobs

import (
	"testing"

	"sandman/client"
)

func TestOutcomeExecutionDerivation(t *testing.T) {
	cases := []struct {
		name string
		in   OutcomeInput
		want string
	}{
		{"nil-like zero value fails", OutcomeInput{}, client.ExecutionOutcomeFailure},
		{"success", OutcomeInput{State: StateSuccess}, client.ExecutionOutcomeSuccess},
		{"killed cancelled", OutcomeInput{State: StateKilled}, client.ExecutionOutcomeCancelled},
		{"skipped cancelled", OutcomeInput{State: StateSkipped}, client.ExecutionOutcomeCancelled},
		{"failure without success counts", OutcomeInput{State: StateFailure, Failed: 2}, client.ExecutionOutcomeFailure},
		{"partial from counters", OutcomeInput{State: StateFailure, Processed: 1, Failed: 1}, client.ExecutionOutcomePartialFailure},
		{"partial from datum states", OutcomeInput{State: StateFailure, DatumStates: map[string]string{"a": StateSuccess, "b": "failed"}, Failed: 1}, client.ExecutionOutcomePartialFailure},
		{"recovered datum counts as success", OutcomeInput{State: StateFailure, DatumStates: map[string]string{"a": "recovered"}, Failed: 1}, client.ExecutionOutcomePartialFailure},
		{"skipped datum counts as success", OutcomeInput{State: StateFailure, DatumStates: map[string]string{"a": StateSkipped}, Failed: 1}, client.ExecutionOutcomePartialFailure},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ExecutionOutcome(tc.in); got != tc.want {
				t.Fatalf("ExecutionOutcome(%+v) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestOutcomeDataQualityDerivation(t *testing.T) {
	cases := []struct {
		name string
		in   OutcomeInput
		want string
	}{
		{"no quality skipped", OutcomeInput{State: StateSuccess}, client.DataQualityOutcomeSkipped},
		{"passed", OutcomeInput{State: StateSuccess, Quality: &client.JobQuality{State: client.QualityStatePassed, Passed: true}}, client.DataQualityOutcomePassed},
		{"unavailable", OutcomeInput{State: StateSuccess, Quality: &client.JobQuality{State: client.QualityStateUnavailable}}, client.DataQualityOutcomeUnavailable},
		{"failed rejected", OutcomeInput{State: StateFailure, Quality: &client.JobQuality{State: client.QualityStateFailed}}, client.DataQualityOutcomeRejected},
		{"killed failed is unavailable", OutcomeInput{State: StateKilled, Quality: &client.JobQuality{State: client.QualityStateFailed}}, client.DataQualityOutcomeUnavailable},
		{"timed out failed is unavailable", OutcomeInput{State: StateFailure, TimedOut: true, Quality: &client.JobQuality{State: client.QualityStateFailed}}, client.DataQualityOutcomeUnavailable},
		{"explicit unavailable preserved", OutcomeInput{State: StateFailure, Quality: &client.JobQuality{State: client.QualityStateQuarantined}, Outcome: &client.JobOutcome{DataQuality: client.DataQualityOutcomeUnavailable}}, client.DataQualityOutcomeUnavailable},
		{"legacy passed bool", OutcomeInput{State: StateSuccess, Quality: &client.JobQuality{Passed: true}}, client.DataQualityOutcomePassed},
		{"legacy not passed rejected", OutcomeInput{State: StateFailure, Quality: &client.JobQuality{}}, client.DataQualityOutcomeRejected},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := DataQualityOutcome(tc.in); got != tc.want {
				t.Fatalf("DataQualityOutcome(%+v) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestOutcomeFinalizePreservesExplicitPublication(t *testing.T) {
	in := OutcomeInput{
		State:        StateFailure,
		OutputCommit: "out-1",
		Processed:    1,
		Failed:       1,
		Quality:      &client.JobQuality{State: client.QualityStatePassed, Passed: true},
	}
	explicit := &client.JobOutcome{
		Publication:         client.PublicationOutcomeRetained,
		PartialOutputPolicy: client.PartialOutputPolicyRetain,
		PublicationReason:   "partial output retained by policy",
	}
	got := FinalizeOutcome(in, explicit)
	if got != explicit {
		t.Fatal("FinalizeOutcome did not reuse the existing outcome")
	}
	if got.SchemaVersion != client.JobOutcomeSchemaVersion ||
		got.Execution != client.ExecutionOutcomePartialFailure ||
		got.DataQuality != client.DataQualityOutcomePassed ||
		got.Publication != client.PublicationOutcomeRetained ||
		got.PartialOutputPolicy != client.PartialOutputPolicyRetain ||
		got.PublicationReason != "partial output retained by policy" ||
		got.OutputCommitLifecycle != client.CommitLifecycleRetained {
		t.Fatalf("finalized outcome = %+v", got)
	}

	legacy := FinalizeOutcome(OutcomeInput{State: StateSuccess, OutputCommit: "out-2"}, nil)
	if legacy == nil || legacy.Publication != client.PublicationOutcomePublished ||
		legacy.OutputCommitLifecycle != client.CommitLifecycleFinished {
		t.Fatalf("legacy outcome = %+v", legacy)
	}

	// A default suppressed outcome that later gains a published output is
	// re-derived unless an explicit publication reason pins it.
	rederived := FinalizeOutcome(OutcomeInput{State: StateFailure, OutputCommit: "out-3"}, &client.JobOutcome{Publication: client.PublicationOutcomeSuppressed})
	if rederived.Publication != client.PublicationOutcomePublished {
		t.Fatalf("rederived publication = %q", rederived.Publication)
	}
	pinned := FinalizeOutcome(OutcomeInput{State: StateFailure, OutputCommit: "out-4"}, &client.JobOutcome{Publication: client.PublicationOutcomeSuppressed, PublicationReason: "quality gate failed"})
	if pinned.Publication != client.PublicationOutcomeSuppressed {
		t.Fatalf("pinned publication = %q", pinned.Publication)
	}

	nonTerminal := &client.JobOutcome{}
	if got := FinalizeOutcome(OutcomeInput{State: "running"}, nonTerminal); got != nonTerminal || got.SchemaVersion != 0 {
		t.Fatalf("non-terminal input was mutated: %+v", got)
	}
}

func TestOutcomeSetPublicationLifecycle(t *testing.T) {
	noOut := SetPublicationOutcome(OutcomeInput{State: StateKilled}, nil, client.PublicationOutcomeSuppressed, "", "job cancelled")
	if noOut.Publication != client.PublicationOutcomeSuppressed || noOut.OutputCommitLifecycle != "" {
		t.Fatalf("no-output suppressed outcome = %+v", noOut)
	}
	withOut := SetPublicationOutcome(OutcomeInput{State: StateFailure, OutputCommit: "out-1"}, noOut, client.PublicationOutcomeQuarantined, client.PartialOutputPolicyQuarantine, "quality")
	if withOut != noOut {
		t.Fatal("SetPublicationOutcome did not reuse the existing outcome")
	}
	if withOut.Publication != client.PublicationOutcomeQuarantined ||
		withOut.OutputCommitLifecycle != client.CommitLifecycleAbandoned ||
		withOut.PartialOutputPolicy != client.PartialOutputPolicyQuarantine ||
		withOut.PublicationReason != "quality" {
		t.Fatalf("quarantined outcome = %+v", withOut)
	}
	published := SetPublicationOutcome(OutcomeInput{State: StateSuccess, OutputCommit: "out-2"}, nil, client.PublicationOutcomePublished, "", "")
	if published.OutputCommitLifecycle != client.CommitLifecycleFinished {
		t.Fatalf("published lifecycle = %q", published.OutputCommitLifecycle)
	}
}

func TestOutcomeDefaultQuarantineAndCloneIsolation(t *testing.T) {
	q := &client.JobQuality{Quarantined: true, Passed: false}
	if got := PublicationOutcomeDefault(OutcomeInput{State: StateFailure, OutputCommit: "out", Quality: q}); got != client.PublicationOutcomeQuarantined {
		t.Fatalf("quarantined default = %q", got)
	}
	if got := PublicationOutcomeDefault(OutcomeInput{State: StateSuccess, OutputCommit: "out", Outcome: &client.JobOutcome{OutputCommitLifecycle: client.CommitLifecycleRetained}}); got != client.PublicationOutcomeRetained {
		t.Fatalf("retained default = %q", got)
	}
	if got := PublicationOutcomeDefault(OutcomeInput{State: StateSuccess}); got != client.PublicationOutcomeSuppressed {
		t.Fatalf("no-output default = %q", got)
	}

	orig := &client.JobOutcome{
		Publication: client.PublicationOutcomeQuarantined,
		Quarantine:  &client.QualityQuarantineEvidence{Commit: "c1"},
	}
	cp := CloneOutcome(orig)
	cp.Quarantine.Commit = "c2"
	if orig.Quarantine.Commit != "c1" {
		t.Fatal("CloneOutcome shared quarantine evidence")
	}
	if CloneOutcome(nil) != nil {
		t.Fatal("CloneOutcome(nil) must be nil")
	}
}
