package jobs

// Phase timing projection. Phase boundaries are durable timestamps on a job
// record; this package derives deterministic elapsed durations without reading
// a wall clock. Legacy records with no phase timestamps project to nil.

import (
	"math"
	"time"

	"sandman/client"
)

// PhaseInput is the neutral timestamp view used to derive a job's phase
// durations. Terminal is computed from the durable job state by the caller's
// adapter (or directly via IsTerminal). TimeoutPhase is the phase named by a
// structured whole-job timeout, when present.
type PhaseInput struct {
	Started             string
	ExecutionStarted    string
	Finished            string
	PlacementStarted    string
	PlacementFinished   string
	PreparationStarted  string
	PreparationFinished string
	EvaluationStarted   string
	EvaluationFinished  string
	PublicationStarted  string
	Terminal            bool
	TimeoutPhase        string
}

// HasPhaseTimestamps reports whether the input carries any durable phase
// boundary or timeout evidence worth projecting.
func (in PhaseInput) HasPhaseTimestamps() bool {
	return in.PlacementStarted != "" || in.PreparationStarted != "" ||
		in.EvaluationStarted != "" || in.PublicationStarted != "" ||
		in.TimeoutPhase != ""
}

// Phases derives phase durations from durable phase boundary timestamps. It
// never reads the wall clock, so repeated reads over an unchanged input
// return identical durations. Legacy inputs with no phase timestamps return
// nil.
func Phases(in PhaseInput) *client.JobPhases {
	if !in.HasPhaseTimestamps() {
		return nil
	}
	parse := func(s string) (time.Time, bool) {
		if s == "" {
			return time.Time{}, false
		}
		t, err := time.Parse(time.RFC3339Nano, s)
		if err != nil {
			return time.Time{}, false
		}
		return t, true
	}
	seconds := func(from, to string) float64 {
		a, okA := parse(from)
		b, okB := parse(to)
		if !okA || !okB || b.Before(a) {
			return 0
		}
		return math.Round(b.Sub(a).Seconds()*1e6) / 1e6
	}
	// Phase in progress at a terminal settlement is bounded by Finished.
	end := func(explicit string) string {
		if explicit != "" {
			return explicit
		}
		if in.Terminal {
			return in.Finished
		}
		return ""
	}
	waitingEnd := in.ExecutionStarted
	if waitingEnd == "" {
		waitingEnd = end("")
	}
	out := &client.JobPhases{
		WaitingSeconds:     seconds(in.Started, waitingEnd),
		PlacementSeconds:   seconds(in.PlacementStarted, end(in.PlacementFinished)),
		PreparationSeconds: seconds(in.PreparationStarted, end(in.PreparationFinished)),
		EvaluationSeconds:  seconds(in.EvaluationStarted, end(in.EvaluationFinished)),
		PublicationSeconds: seconds(in.PublicationStarted, end("")),
		TotalSeconds:       seconds(in.Started, in.Finished),
	}
	if in.TimeoutPhase != "" {
		out.TimedOutPhase = in.TimeoutPhase
	}
	return out
}
