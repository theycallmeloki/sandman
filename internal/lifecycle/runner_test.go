package lifecycle

import (
	"fmt"
	"os"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"sandman/internal/jobs"
)

func lifecycleTestSeeds(t *testing.T) []uint64 {
	t.Helper()
	if raw := strings.TrimSpace(os.Getenv("SANDMAN_LIFECYCLE_SEEDS")); raw != "" {
		parts := strings.Split(raw, ",")
		seeds := make([]uint64, 0, len(parts))
		for _, part := range parts {
			part = strings.TrimSpace(part)
			if part == "" {
				continue
			}
			seed, err := strconv.ParseUint(part, 10, 64)
			if err != nil {
				t.Fatalf("SANDMAN_LIFECYCLE_SEEDS: parse %q: %v", part, err)
			}
			seeds = append(seeds, seed)
		}
		if len(seeds) == 0 {
			t.Fatal("SANDMAN_LIFECYCLE_SEEDS contains no seeds")
		}
		return seeds
	}
	if raw := strings.TrimSpace(os.Getenv("SANDMAN_LIFECYCLE_ITERATIONS")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 {
			t.Fatalf("SANDMAN_LIFECYCLE_ITERATIONS must be a positive integer, got %q", raw)
		}
		seeds := make([]uint64, n)
		for i := range n {
			seeds[i] = uint64(i + 1)
		}
		return seeds
	}
	return []uint64{1, 7, 19, 42, 73, 101, 2026, 0x5eed}
}

func lifecycleTestMaxSteps(t *testing.T) int {
	t.Helper()
	if raw := strings.TrimSpace(os.Getenv("SANDMAN_LIFECYCLE_MAX_STEPS")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 {
			t.Fatalf("SANDMAN_LIFECYCLE_MAX_STEPS must be a positive integer, got %q", raw)
		}
		return n
	}
	return DefaultMaxSteps
}

func lifecycleTestMaxDuration(t *testing.T) time.Duration {
	t.Helper()
	if raw := strings.TrimSpace(os.Getenv("SANDMAN_LIFECYCLE_MAX_SECONDS")); raw != "" {
		secs, err := strconv.Atoi(raw)
		if err != nil || secs < 1 {
			t.Fatalf("SANDMAN_LIFECYCLE_MAX_SECONDS must be a positive integer, got %q", raw)
		}
		return time.Duration(secs) * time.Second
	}
	return 20 * time.Second
}

func reportFailure(t *testing.T, label string, world World, cfg CampaignConfig, report CampaignReport) {
	t.Helper()
	if !report.HasViolations() {
		return
	}
	t.Fatalf("%s: %s", label, FormatCampaignFailure(world, cfg, report))
}

func TestGeneratedCampaignsPreserveProperties(t *testing.T) {
	seeds := lifecycleTestSeeds(t)
	maxSteps := lifecycleTestMaxSteps(t)
	maxDuration := lifecycleTestMaxDuration(t)
	for _, m := range Machines() {
		t.Run(m.ID, func(t *testing.T) {
			world := SingleMachineWorld(m)
			cfg := CampaignConfig{
				Seeds:                seeds,
				MaxSteps:             maxSteps,
				MaxDuration:          maxDuration,
				Faults:               DefaultFaultProfile(),
				ConvergeCancellation: machineHasProperty(m, PropertyIDCancellationConverges),
			}
			report := RunCampaign(world, cfg)
			reportFailure(t, m.ID, world, cfg, report)
			if report.Truncated {
				t.Fatalf("%s: campaign truncated before all seeds ran (%d/%d traces)", m.ID, report.TracesRun, len(seeds))
			}
			if report.TracesRun != len(seeds) {
				t.Fatalf("%s: ran %d traces, want %d", m.ID, report.TracesRun, len(seeds))
			}
			if report.Steps == 0 {
				t.Fatalf("%s: generated no events", m.ID)
			}
		})
	}
}

func TestGeneratedFaultModesAreExercised(t *testing.T) {
	seeds := lifecycleTestSeeds(t)
	maxSteps := lifecycleTestMaxSteps(t)
	totals := map[EventKind]int{}
	for _, m := range Machines() {
		cfg := CampaignConfig{
			Seeds:                seeds,
			MaxSteps:             maxSteps,
			MaxDuration:          lifecycleTestMaxDuration(t),
			Faults:               DefaultFaultProfile(),
			ConvergeCancellation: machineHasProperty(m, PropertyIDCancellationConverges),
		}
		world := SingleMachineWorld(m)
		report := RunCampaign(world, cfg)
		reportFailure(t, m.ID, world, cfg, report)
		for kind, count := range report.Faults {
			totals[kind] += count
		}
	}
	// Aggregate coverage is asserted for campaigns, not single-seed
	// reproduction runs where one seed cannot exercise every fault mode.
	if len(seeds) == 1 {
		return
	}
	for _, kind := range []EventKind{EventCrash, EventRestart, EventDuplicate, EventDelay} {
		if totals[kind] == 0 {
			t.Errorf("generated campaigns did not exercise fault %q (totals=%v)", kind, totals)
		}
	}
}

func TestGenerateTraceIsDeterministicAndValid(t *testing.T) {
	seeds := lifecycleTestSeeds(t)
	maxSteps := lifecycleTestMaxSteps(t)
	for _, m := range Machines() {
		t.Run(m.ID, func(t *testing.T) {
			for _, seed := range seeds {
				cfg := GenerateConfig{
					Seed:                 seed,
					MaxSteps:             maxSteps,
					Faults:               DefaultFaultProfile(),
					ConvergeCancellation: machineHasProperty(m, PropertyIDCancellationConverges),
				}
				world := SingleMachineWorld(m)
				first := GenerateTrace(world, cfg)
				second := GenerateTrace(world, cfg)
				if !reflect.DeepEqual(first.Trace, second.Trace) {
					t.Fatalf("seed %d: generated traces differ\nfirst:\n%s\nsecond:\n%s", seed, FormatTrace(first.Trace, first.Simulation), FormatTrace(second.Trace, second.Simulation))
				}
				if len(first.Trace.Events) > maxSteps {
					t.Fatalf("seed %d: %d events exceeds max steps %d", seed, len(first.Trace.Events), maxSteps)
				}
				opts := SimulateOptions{
					RequireCancelConvergence: cfg.ConvergeCancellation,
					Check:                    cfg.Check,
				}
				replay := SimulateTrace(SingleMachineWorld(m), first.Trace, opts)
				if !reflect.DeepEqual(replay.Violations, first.Simulation.Violations) {
					t.Fatalf("seed %d: replay violations differ:\n%s", seed, FormatTrace(first.Trace, replay))
				}
				if len(first.Simulation.Violations) > 0 {
					t.Fatalf("%s: %s", m.ID, FormatGenerationFailure(world, cfg, first))
				}
				for i, ev := range first.Trace.Events {
					if ev.Kind != EventOperation {
						continue
					}
					applied := false
					for _, st := range first.Simulation.Steps {
						if st.Step == i && st.Event.Kind == EventOperation && st.Event.Actor == ev.Actor &&
							st.Event.Operation == ev.Operation && st.Applied && !st.Delayed {
							applied = true
							break
						}
					}
					if !applied {
						t.Fatalf("seed %d step %d: generated operation %s on %s was not applied\n%s", seed, i, ev.Operation, ev.Actor, FormatTrace(first.Trace, first.Simulation))
					}
				}
			}
		})
	}
}

func TestGenerateTraceHonorsBounds(t *testing.T) {
	job, ok := MachineByID(MachineJobExecution)
	if !ok {
		t.Fatal("job machine missing")
	}
	world := SingleMachineWorld(job)
	limited := GenerateTrace(world, GenerateConfig{
		Seed:        5,
		MaxSteps:    6,
		Faults:      DefaultFaultProfile(),
		MaxDuration: time.Minute,
	})
	if len(limited.Trace.Events) > 6 {
		t.Fatalf("MaxSteps not honored: got %d events", len(limited.Trace.Events))
	}
	if limited.StopReason != StopMaxSteps {
		t.Fatalf("expected stop reason %q, got %q", StopMaxSteps, limited.StopReason)
	}
	deadline := GenerateTrace(world, GenerateConfig{
		Seed:        5,
		MaxSteps:    100000,
		MaxDuration: time.Nanosecond,
		Faults:      DefaultFaultProfile(),
	})
	if deadline.StopReason != StopDuration {
		t.Fatalf("expected stop reason %q, got %q after %d events", StopDuration, deadline.StopReason, len(deadline.Trace.Events))
	}
	if len(deadline.Trace.Events) > 100 {
		t.Fatalf("duration bound failed: generated %d events", len(deadline.Trace.Events))
	}
	report := RunCampaign(world, CampaignConfig{
		Seeds:       []uint64{1, 2, 3, 4, 5},
		MaxSteps:    100000,
		MaxDuration: time.Nanosecond,
		Faults:      DefaultFaultProfile(),
	})
	if !report.Truncated {
		t.Fatalf("campaign with 1ns budget reported not truncated: %+v", report)
	}
	if report.Duration > time.Second {
		t.Fatalf("campaign runtime bound exceeded: %v", report.Duration)
	}
}

func TestGeneratedCancellationReachesTerminal(t *testing.T) {
	seeds := lifecycleTestSeeds(t)
	maxSteps := lifecycleTestMaxSteps(t)
	prop, ok := PropertyByID(PropertyIDCancellationConverges)
	if !ok {
		t.Fatal("cancellation property missing")
	}
	for _, id := range prop.Machines {
		m, ok := MachineByID(id)
		if !ok {
			t.Fatalf("missing machine %q", id)
		}
		t.Run(id, func(t *testing.T) {
			sawCancel := false
			for _, seed := range seeds {
				world := SingleMachineWorld(m)
				cfg := GenerateConfig{
					Seed:                 seed,
					MaxSteps:             maxSteps,
					Faults:               DefaultFaultProfile(),
					ConvergeCancellation: true,
				}
				res := GenerateTrace(world, cfg)
				if len(res.Simulation.Violations) > 0 {
					t.Fatalf("%s: %s", m.ID, FormatGenerationFailure(world, cfg, res))
				}
				for _, st := range res.Simulation.Steps {
					if st.Applied && !st.Delayed && st.Event.Kind == EventOperation {
						for _, tr := range m.Operations {
							if tr.Operation == st.Event.Operation && tr.Kind == KindCancel && st.From != st.To {
								sawCancel = true
							}
						}
					}
				}
				for _, actor := range res.Simulation.Actors {
					terminals := stateSet(m.TerminalStates)
					if actor.CancelInFlight && !terminals[actor.Final] {
						t.Fatalf("seed %d: cancellation in flight at non-terminal state %q\n%s", seed, actor.Final, FormatTrace(res.Trace, res.Simulation))
					}
				}
			}
			// A single-seed reproduction run need not hit a cancellation
			// transition; the campaign profile still asserts coverage.
			if len(seeds) > 1 && !sawCancel {
				t.Fatalf("%s: generated traces never exercised a cancellation transition", id)
			}
		})
	}
}

func TestDuplicateAndDelayFaultSemantics(t *testing.T) {
	job, ok := MachineByID(MachineJobExecution)
	if !ok {
		t.Fatal("job machine missing")
	}
	world := SingleMachineWorld(job)
	duplicateTerminal := Trace{Seed: 9, Events: []TraceEvent{
		{Kind: EventOperation, Actor: job.ID, Operation: "start"},
		{Kind: EventOperation, Actor: job.ID, Operation: "fail"},
		{Kind: EventDuplicate, Actor: job.ID, Operation: "fail"},
	}}
	sim := SimulateTrace(world, duplicateTerminal, SimulateOptions{})
	if len(sim.Violations) > 0 {
		t.Fatalf("duplicate terminal settlement should be a no-op: %s", FormatTrace(duplicateTerminal, sim))
	}
	if got := sim.State(job.ID); got != jobs.StateFailure {
		t.Fatalf("duplicate terminal settlement changed state to %q", got)
	}
	foundNoop := false
	for _, st := range sim.Steps {
		if st.Step == 2 && !st.Applied && strings.Contains(st.Skipped, "not applicable") {
			foundNoop = true
		}
	}
	if !foundNoop {
		t.Fatalf("duplicate terminal event was not recorded as a no-op: %+v", sim.Steps)
	}

	sub, ok := MachineByID(MachinePublicationSubscriber)
	if !ok {
		t.Fatal("subscriber machine missing")
	}
	subWorld := SingleMachineWorld(sub)
	retry := Trace{Seed: 10, Events: []TraceEvent{
		{Kind: EventOperation, Actor: sub.ID, Operation: "fail"},
		{Kind: EventDuplicate, Actor: sub.ID, Operation: "fail"},
	}}
	retrySim := SimulateTrace(subWorld, retry, SimulateOptions{})
	if len(retrySim.Violations) > 0 {
		t.Fatalf("duplicate retry failed: %s", FormatTrace(retry, retrySim))
	}
	if len(retrySim.Steps) < 2 || !retrySim.Steps[1].Applied {
		t.Fatalf("duplicate valid retry was not applied: %+v", retrySim.Steps)
	}

	delayedDue := Trace{Seed: 11, Events: []TraceEvent{
		{Kind: EventDelay, Actor: job.ID, Operation: "start", Delay: 2},
		{Kind: EventCrash},
	}}
	dueSim := SimulateTrace(world, delayedDue, SimulateOptions{})
	if got := dueSim.State(job.ID); got != jobQueued {
		t.Fatalf("crash should drop an undelivered delayed operation: state=%q", got)
	}
	if len(dueSim.Violations) > 0 {
		t.Fatalf("unexpected violations: %s", FormatTrace(delayedDue, dueSim))
	}
	delayedBeforeCrash := Trace{Seed: 12, Events: []TraceEvent{
		{Kind: EventDelay, Actor: job.ID, Operation: "start", Delay: 1},
		{Kind: EventCrash},
	}}
	beforeSim := SimulateTrace(world, delayedBeforeCrash, SimulateOptions{})
	if got := beforeSim.State(job.ID); got != jobRunning {
		t.Fatalf("delayed operation due before crash should apply: state=%q", got)
	}
	if len(beforeSim.Violations) > 0 {
		t.Fatalf("unexpected violations: %s", FormatTrace(delayedBeforeCrash, beforeSim))
	}
}

func removeTraceEvent(trace Trace, index int) Trace {
	out := Trace{Seed: trace.Seed, Events: make([]TraceEvent, 0, len(trace.Events)-1)}
	out.Events = append(out.Events, trace.Events[:index]...)
	out.Events = append(out.Events, trace.Events[index+1:]...)
	return out
}

func assertOneMinimal(t *testing.T, world World, trace Trace, opts SimulateOptions, fails func(Simulation) bool) {
	t.Helper()
	if !fails(SimulateTrace(world, trace, opts)) {
		t.Fatal("shrunk trace no longer reproduces failure")
	}
	for i := range trace.Events {
		candidate := removeTraceEvent(trace, i)
		if fails(SimulateTrace(world, candidate, opts)) {
			t.Fatalf("shrunk trace is not 1-minimal: removing event %d still fails\n%s", i, FormatTrace(candidate, SimulateTrace(world, candidate, opts)))
		}
	}
}

func TestShrinkFailingTraceReproducesKnownBugs(t *testing.T) {
	type bugCase struct {
		name       string
		propertyID string
		build      func(t *testing.T) (World, []TraceEvent)
		maxMinimal int
		opts       SimulateOptions
	}
	cases := []bugCase{
		{
			name:       "terminal_reactivation",
			propertyID: PropertyIDTerminalImmutable,
			build: func(t *testing.T) (World, []TraceEvent) {
				job, ok := MachineByID(MachineJobExecution)
				if !ok {
					t.Fatal("job machine missing")
				}
				job.Operations = append(job.Operations, Transition{
					Operation: "reactivate", From: []State{jobs.StateSuccess}, To: jobQueued,
					Kind: KindProgress, IdentityEffect: IdentityPreserve, Effects: []Effect{EffectLocalState},
					Description: "injected terminal reactivation bug", Boundary: "job-fail",
				})
				world := SingleMachineWorld(job)
				return world, []TraceEvent{
					{Kind: EventCrash, Boundary: "job-start"},
					{Kind: EventOperation, Actor: job.ID, Operation: "start"},
					{Kind: EventOperation, Actor: job.ID, Operation: "succeed"},
					{Kind: EventCrash},
					{Kind: EventDuplicate, Actor: job.ID, Operation: "succeed"},
					{Kind: EventOperation, Actor: job.ID, Operation: "reactivate"},
					{Kind: EventRestart},
				}
			},
			maxMinimal: 3,
		},
		{
			name:       "acknowledged_operation_disappears",
			propertyID: PropertyIDNoAckLoss,
			build: func(t *testing.T) (World, []TraceEvent) {
				watch, ok := MachineByID(MachineWatchJournal)
				if !ok {
					t.Fatal("watch machine missing")
				}
				watch.Recovery = append(watch.Recovery, RecoveryRule{
					Name: "injected_ack_loss", From: []State{watchClean}, To: []State{watchClean, watchPending},
					Description: "injected reconciliation drop of acknowledged idle state", Boundary: "watch-resolve",
				})
				world := SingleMachineWorld(watch)
				return world, []TraceEvent{
					{Kind: EventCrash},
					{Kind: EventRestart},
					{Kind: EventOperation, Actor: watch.ID, Operation: "begin_publish"},
					{Kind: EventOperation, Actor: watch.ID, Operation: "abort_on_error"},
					{Kind: EventRestart},
				}
			},
			maxMinimal: 1,
		},
		{
			name:       "reconciliation_not_idempotent",
			propertyID: PropertyIDReconciliationIdempotent,
			build: func(t *testing.T) (World, []TraceEvent) {
				trigger, ok := MachineByID(MachineTriggerDelivery)
				if !ok {
					t.Fatal("trigger machine missing")
				}
				trigger.Recovery = []RecoveryRule{
					{Name: "injected_pending", From: []State{triggerPending}, To: []State{triggerPending, triggerDebited}, Description: "injected non-closed recovery step", Boundary: "trigger-reconcile"},
					{Name: "injected_debited", From: []State{triggerDebited}, To: []State{triggerDebited, triggerPublished}, Description: "injected non-closed recovery step", Boundary: "trigger-reconcile"},
				}
				world := SingleMachineWorld(trigger)
				return world, []TraceEvent{
					{Kind: EventCrash},
					{Kind: EventRestart},
					{Kind: EventOperation, Actor: trigger.ID, Operation: "debit"},
					{Kind: EventRestart},
				}
			},
			maxMinimal: 1,
		},
		{
			name:       "immutable_identity_rebinding",
			propertyID: PropertyIDImmutableExecutionID,
			build: func(t *testing.T) (World, []TraceEvent) {
				item, ok := MachineByID(MachineBackfillItem)
				if !ok {
					t.Fatal("backfill item machine missing")
				}
				for i := range item.Operations {
					if item.Operations[i].Operation == "job_succeeded" {
						item.Operations[i].IdentityEffect = IdentityCreate
					}
				}
				world := SingleMachineWorld(item)
				return world, []TraceEvent{
					{Kind: EventOperation, Actor: item.ID, Operation: "dispatch_assign"},
					{Kind: EventCrash},
					{Kind: EventOperation, Actor: item.ID, Operation: "job_succeeded"},
					{Kind: EventRestart},
				}
			},
			maxMinimal: 2,
		},
		{
			name:       "cancellation_wedges",
			propertyID: PropertyIDCancellationConverges,
			build: func(t *testing.T) (World, []TraceEvent) {
				record, ok := MachineByID(MachineBackfillRecord)
				if !ok {
					t.Fatal("backfill record machine missing")
				}
				kept := record.Operations[:0]
				for _, tr := range record.Operations {
					if tr.Operation != "cancel_settle" {
						kept = append(kept, tr)
					}
				}
				record.Operations = kept
				world := SingleMachineWorld(record)
				return world, []TraceEvent{
					{Kind: EventOperation, Actor: record.ID, Operation: "start"},
					{Kind: EventOperation, Actor: record.ID, Operation: "cancel_request"},
					{Kind: EventCrash},
					{Kind: EventRestart},
					{Kind: EventOperation, Actor: record.ID, Operation: "cancel_settle"},
				}
			},
			maxMinimal: 1,
			opts:       SimulateOptions{RequireCancelConvergence: true},
		},
		{
			name:       "historical_execution_mutates_live_state",
			propertyID: PropertyIDHistoricalNoLiveChange,
			build: func(t *testing.T) (World, []TraceEvent) {
				hist, ok := MachineByID(MachineHistoricalExecution)
				if !ok {
					t.Fatal("historical machine missing")
				}
				for i := range hist.Operations {
					if hist.Operations[i].Operation == "start" {
						hist.Operations[i].Effects = append(hist.Operations[i].Effects, EffectLiveStats)
					}
				}
				world := SingleMachineWorld(hist)
				return world, []TraceEvent{
					{Kind: EventOperation, Actor: hist.ID, Operation: "queue_job"},
					{Kind: EventCrash},
					{Kind: EventOperation, Actor: hist.ID, Operation: "start"},
					{Kind: EventRestart},
				}
			},
			maxMinimal: 2,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			world, events := tc.build(t)
			original := Trace{Seed: 77, Events: events}
			fails := func(sim Simulation) bool { return sim.HasViolation(tc.propertyID) }
			initialSim := SimulateTrace(world, original, tc.opts)
			if !fails(initialSim) {
				t.Fatalf("injected bug did not reproduce %s:\n%s", tc.propertyID, FormatTrace(original, initialSim))
			}
			shrunk, shrunkSim, found := ShrinkFailingTrace(world, original, tc.opts, fails)
			if !found {
				t.Fatal("shrinker reported failure not reproducible")
			}
			if len(shrunk.Events) > tc.maxMinimal {
				t.Fatalf("shrunk trace has %d events, want <= %d:\n%s", len(shrunk.Events), tc.maxMinimal, FormatTrace(shrunk, shrunkSim))
			}
			if len(shrunk.Events) >= len(original.Events) {
				t.Fatalf("shrinker did not minimize: original=%d shrunk=%d", len(original.Events), len(shrunk.Events))
			}
			assertOneMinimal(t, world, shrunk, tc.opts, fails)
			again, _, ok := ShrinkFailingTrace(world, shrunk, tc.opts, fails)
			if !ok || !reflect.DeepEqual(again.Events, shrunk.Events) {
				t.Fatalf("shrinker is not idempotent:\n%s", FormatTrace(again, SimulateTrace(world, again, tc.opts)))
			}
			if len(shrunkSim.Violations) == 0 {
				t.Fatal("shrunk simulation has no violation")
			}
		})
	}
}

func TestRunnerReproducesMutantBugFromGeneration(t *testing.T) {
	job, ok := MachineByID(MachineJobExecution)
	if !ok {
		t.Fatal("job machine missing")
	}
	job.Operations = append(job.Operations, Transition{
		Operation: "reactivate", From: []State{jobs.StateSuccess, jobs.StateFailure, jobs.StateKilled}, To: jobQueued,
		Kind: KindProgress, IdentityEffect: IdentityPreserve, Effects: []Effect{EffectLocalState},
		Description: "injected terminal reactivation bug", Boundary: "job-fail",
	})
	world := SingleMachineWorld(job)
	report := RunCampaign(world, CampaignConfig{
		Seeds:       []uint64{1},
		MaxSteps:    64,
		MaxDuration: 5 * time.Second,
		Faults:      DefaultFaultProfile(),
	})
	if !report.HasViolations() {
		t.Fatal("generated campaign did not reproduce injected terminal reactivation bug")
	}
	if report.FirstFailingTrace == nil || !report.FirstFailingSimulation.HasViolation(PropertyIDTerminalImmutable) {
		t.Fatalf("campaign failure did not report terminal immutability: %+v", report.Violations)
	}
	shrunk, sim, found := ShrinkFailingTrace(world, *report.FirstFailingTrace, SimulateOptions{}, func(s Simulation) bool {
		return s.HasViolation(PropertyIDTerminalImmutable)
	})
	if !found {
		t.Fatal("generated failing trace did not shrink reproducibly")
	}
	if len(shrunk.Events) > 3 {
		t.Fatalf("generated bug shrink has %d events, want <= 3:\n%s", len(shrunk.Events), FormatTrace(shrunk, sim))
	}
	assertOneMinimal(t, world, shrunk, SimulateOptions{}, func(s Simulation) bool {
		return s.HasViolation(PropertyIDTerminalImmutable)
	})
}

func TestShrinkNonFailingTraceIsUnchanged(t *testing.T) {
	job, ok := MachineByID(MachineJobExecution)
	if !ok {
		t.Fatal("job machine missing")
	}
	world := SingleMachineWorld(job)
	trace := Trace{Seed: 1, Events: []TraceEvent{
		{Kind: EventOperation, Actor: job.ID, Operation: "start"},
		{Kind: EventOperation, Actor: job.ID, Operation: "succeed"},
	}}
	shrunk, _, found := ShrinkFailingTrace(world, trace, SimulateOptions{}, func(sim Simulation) bool {
		return sim.HasViolation(PropertyIDTerminalImmutable)
	})
	if found {
		t.Fatal("shrinker reported a failure for a valid trace")
	}
	if !reflect.DeepEqual(shrunk.Events, trace.Events) {
		t.Fatal("shrinker modified a non-failing trace")
	}
}

func TestFormatTraceIncludesViolations(t *testing.T) {
	job, ok := MachineByID(MachineJobExecution)
	if !ok {
		t.Fatal("job machine missing")
	}
	job.Operations = append(job.Operations, Transition{
		Operation: "reactivate", From: []State{jobs.StateFailure}, To: jobQueued,
		Kind: KindProgress, IdentityEffect: IdentityPreserve, Effects: []Effect{EffectLocalState},
		Description: "injected terminal reactivation bug", Boundary: "job-fail",
	})
	world := SingleMachineWorld(job)
	trace := Trace{Seed: 3, Events: []TraceEvent{
		{Kind: EventOperation, Actor: job.ID, Operation: "start"},
		{Kind: EventOperation, Actor: job.ID, Operation: "fail"},
		{Kind: EventOperation, Actor: job.ID, Operation: "reactivate"},
	}}
	sim := SimulateTrace(world, trace, SimulateOptions{})
	if len(sim.Violations) == 0 {
		t.Fatal("expected invalid terminal transition to be reported")
	}
	text := FormatTrace(trace, sim)
	for _, want := range []string{"seed=3", "violation:", PropertyIDTerminalImmutable, fmt.Sprintf("actor %s", job.ID)} {
		if !strings.Contains(text, want) {
			t.Errorf("formatted trace missing %q:\n%s", want, text)
		}
	}
}

func TestFormatCampaignFailureReportsSeedIterationAndMinimizedTrace(t *testing.T) {
	job, ok := MachineByID(MachineJobExecution)
	if !ok {
		t.Fatal("job machine missing")
	}
	world := SingleMachineWorld(job)
	cfg := CampaignConfig{
		Seeds:       []uint64{1, 2, 7, 9},
		MaxSteps:    16,
		MaxDuration: 5 * time.Second,
		Faults:      DefaultFaultProfile(),
		Check: func(sim Simulation) []Violation {
			if sim.Seed != 7 || len(sim.Steps) < 3 {
				return nil
			}
			return []Violation{{
				PropertyID: "scenario.injected_failure",
				Actor:      job.ID,
				Step:       len(sim.Steps),
				Message:    "injected failure for report formatting",
			}}
		},
	}
	report := RunCampaign(world, cfg)
	if !report.HasViolations() {
		t.Fatal("campaign did not observe injected failure")
	}
	if report.FirstFailingSeed != 7 || report.FirstFailingIteration != 3 {
		t.Fatalf("failing seed/iteration = %d/%d, want 7/3", report.FirstFailingSeed, report.FirstFailingIteration)
	}
	if report.TracesRun != 3 {
		t.Fatalf("traces run = %d, want 3", report.TracesRun)
	}
	text := FormatCampaignFailure(world, cfg, report)
	for _, want := range []string{
		"campaign failure: seed=7 iteration=3",
		"SANDMAN_LIFECYCLE_SEEDS=7",
		"SANDMAN_LIFECYCLE_MAX_STEPS=16",
		"original trace:",
		"minimized trace:",
		"scenario.injected_failure",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("failure text missing %q:\n%s", want, text)
		}
	}
	if got := FormatCampaignFailure(world, cfg, CampaignReport{}); got != "" {
		t.Fatalf("clean report formatted a failure: %q", got)
	}
}
