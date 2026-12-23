package jobs

import (
	"reflect"
	"sandman/client"
	"testing"
)

func TestPhasesLegacyInputIsNil(t *testing.T) {
	if got := Phases(PhaseInput{}); got != nil {
		t.Fatalf("Phases(empty) = %+v, want nil", got)
	}
	// A terminal job with no phase boundaries has no usable phase evidence.
	if got := Phases(PhaseInput{Terminal: true, Started: "2026-01-01T00:00:00Z", Finished: "2026-01-01T00:00:10Z"}); got != nil {
		t.Fatalf("Phases(legacy) = %+v, want nil", got)
	}
}

func TestPhasesDerivesTerminalAndInProgressDurations(t *testing.T) {
	in := PhaseInput{
		Started:            "2026-01-01T00:00:00Z",
		ExecutionStarted:   "2026-01-01T00:00:02Z",
		Finished:           "2026-01-01T00:00:20Z",
		PlacementStarted:   "2026-01-01T00:00:02Z",
		PlacementFinished:  "2026-01-01T00:00:04Z",
		PreparationStarted: "2026-01-01T00:00:04Z",
		EvaluationStarted:  "2026-01-01T00:00:06Z",
		EvaluationFinished: "2026-01-01T00:00:08Z",
		PublicationStarted: "2026-01-01T00:00:08Z",
		Terminal:           true,
		TimeoutPhase:       "evaluation",
	}
	got := Phases(in)
	want := &client.JobPhases{
		WaitingSeconds:     2,
		PlacementSeconds:   2,
		PreparationSeconds: 16, // bounded by Finished because terminal
		EvaluationSeconds:  2,
		PublicationSeconds: 12,
		TotalSeconds:       20,
		TimedOutPhase:      "evaluation",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Phases = %+v, want %+v", got, want)
	}
}

func TestPhasesNonTerminalUsesExplicitEndsAndIgnoresBackwards(t *testing.T) {
	in := PhaseInput{
		Started:             "2026-01-01T00:00:00Z",
		PlacementStarted:    "2026-01-01T00:00:05Z",
		PlacementFinished:   "2026-01-01T00:00:03Z", // backwards clamps to zero
		PreparationStarted:  "2026-01-01T00:00:01Z",
		PreparationFinished: "2026-01-01T00:00:02.5Z",
		EvaluationStarted:   "2026-01-01T00:00:10Z",
	}
	got := Phases(in)
	if got == nil {
		t.Fatal("Phases returned nil for in-progress phase timestamps")
	}
	if got.PlacementSeconds != 0 || got.PreparationSeconds != 1.5 || got.EvaluationSeconds != 0 {
		t.Fatalf("Phases = %+v", got)
	}
	if got.WaitingSeconds != 0 || got.PublicationSeconds != 0 || got.TotalSeconds != 0 {
		t.Fatalf("unexpected zero-end durations: %+v", got)
	}
	if got.TimedOutPhase != "" {
		t.Fatalf("TimedOutPhase = %q, want empty", got.TimedOutPhase)
	}
}
