package main

import (
	"math"
	"time"

	"sandman/client"
)

// jobPhasesFromRec derives phase durations from durable phase boundary
// timestamps. It never reads the wall clock, so repeated job/explain reads
// over an unchanged record return identical durations. Legacy records with
// no phase timestamps return nil.
func jobPhasesFromRec(rec *jobRec) *client.JobPhases {
	if rec == nil || (rec.PlacementStarted == "" && rec.PreparationStarted == "" &&
		rec.EvaluationStarted == "" && rec.PublicationStarted == "" && rec.Timeout == nil) {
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
	finished := rec.Finished
	terminal := isTerminalJobState(rec.State)
	// Phase in progress at a terminal settlement is bounded by Finished.
	end := func(explicit string) string {
		if explicit != "" {
			return explicit
		}
		if terminal {
			return finished
		}
		return ""
	}
	waitingEnd := rec.ExecutionStarted
	if waitingEnd == "" {
		waitingEnd = end("")
	}
	out := &client.JobPhases{
		WaitingSeconds:     seconds(rec.Started, waitingEnd),
		PlacementSeconds:   seconds(rec.PlacementStarted, end(rec.PlacementFinished)),
		PreparationSeconds: seconds(rec.PreparationStarted, end(rec.PreparationFinished)),
		EvaluationSeconds:  seconds(rec.EvaluationStarted, end(rec.EvaluationFinished)),
		PublicationSeconds: seconds(rec.PublicationStarted, end("")),
		TotalSeconds:       seconds(rec.Started, finished),
	}
	if rec.Timeout != nil {
		out.TimedOutPhase = rec.Timeout.Phase
	}
	return out
}
