package lifecycle

import (
	"fmt"
	"sort"
	"strings"
	"testing"

	"sandman/client"
	"sandman/internal/jobs"
	"sandman/internal/publication"
	"sandman/internal/transactions"
)

const (
	scenarioBackfillJobIdentity = "scenario.backfill_job_identity"
	scenarioTriggerAccounting   = "scenario.trigger_accounting"
	scenarioWatchCommitIntent   = "scenario.watch_commit_intent"
	scenarioJobSkippedWriter    = "scenario.job_skipped_writer"
)

func mustMachine(t *testing.T, id string) Machine {
	t.Helper()
	m, ok := MachineByID(id)
	if !ok {
		t.Fatalf("machine %q not found", id)
	}
	return m
}

func assertSimulationClean(t *testing.T, label string, sim Simulation) {
	t.Helper()
	if len(sim.Violations) == 0 {
		return
	}
	var lines []string
	for _, v := range sim.Violations {
		lines = append(lines, v.String())
	}
	t.Fatalf("%s: violations:\n%s", label, strings.Join(lines, "\n"))
}

func backfillScenarioWorld(t *testing.T) World {
	t.Helper()
	return World{
		Actors: []ActorSpec{
			{Name: "job", Machine: mustMachine(t, MachineJobExecution)},
			{Name: "record", Machine: mustMachine(t, MachineBackfillRecord)},
			{Name: "item", Machine: mustMachine(t, MachineBackfillItem)},
		},
		// Startup repair marks stale jobs failed before the ordered startup
		// pass resumes backfills (record coordinator before item reconcile).
		RecoveryOrder: []string{"job", "record", "item"},
	}
}

func publicationScenarioWorld(t *testing.T) World {
	t.Helper()
	return World{
		Actors: []ActorSpec{
			{Name: "delivery", Machine: mustMachine(t, MachinePublicationDelivery)},
			{Name: "subscriber", Machine: mustMachine(t, MachinePublicationSubscriber)},
		},
		// Commit deliveries reconcile after trigger deliveries; delivery
		// record retry precedes per-subscriber ledger repair in the fixture.
		RecoveryOrder: []string{"delivery", "subscriber"},
	}
}

func transactionScenarioWorld(t *testing.T) World {
	t.Helper()
	return World{
		Actors: []ActorSpec{
			{Name: "outcome", Machine: mustMachine(t, MachineTransactionOutcome)},
			{Name: "journal", Machine: mustMachine(t, MachineTransactionJournal)},
		},
		// Transaction reconcile runs first at startup; a finished outcome is
		// authoritative while the finish journal is reconciled.
		RecoveryOrder: []string{"outcome", "journal"},
	}
}

func triggerScenarioWorld(t *testing.T) World {
	t.Helper()
	return World{
		Actors:        []ActorSpec{{Name: "trigger", Machine: mustMachine(t, MachineTriggerDelivery)}},
		RecoveryOrder: []string{"trigger"},
	}
}

func jobScenarioWorld(t *testing.T) World {
	t.Helper()
	return World{
		Actors:        []ActorSpec{{Name: "job", Machine: mustMachine(t, MachineJobExecution)}},
		RecoveryOrder: []string{"job"},
	}
}

func watchScenarioWorld(t *testing.T) World {
	t.Helper()
	return World{
		Actors:        []ActorSpec{{Name: "watch", Machine: mustMachine(t, MachineWatchJournal)}},
		RecoveryOrder: []string{"watch"},
	}
}

func historicalScenarioWorld(t *testing.T) World {
	t.Helper()
	return World{
		Actors: []ActorSpec{
			{Name: "original", Machine: mustMachine(t, MachineHistoricalExecution)},
			{Name: "replay", Machine: mustMachine(t, MachineHistoricalExecution)},
		},
		RecoveryOrder: []string{"original", "replay"},
	}
}

func checkBackfillItemJobIdentity(itemActor string) func(Simulation) []Violation {
	return func(sim Simulation) []Violation {
		var violations []Violation
		assigned := false
		jobID := ""
		for _, st := range sim.Steps {
			if st.Actor != itemActor || !st.Applied {
				continue
			}
			if st.Event.Operation == "dispatch_assign" {
				if assigned {
					violations = append(violations, Violation{
						PropertyID: scenarioBackfillJobIdentity,
						Actor:      itemActor,
						Step:       st.Step,
						Operation:  st.Event.Operation,
						Message:    fmt.Sprintf("backfill item durable job id %q was replaced by both %q and a new identity", jobID, st.To),
					})
				}
				assigned = true
				jobID = fmt.Sprintf("job-%d", st.Step+1)
			}
			switch st.To {
			case client.BackfillItemDispatching, client.BackfillItemRunning,
				client.BackfillItemSuccess, client.BackfillItemFailure, client.BackfillItemKilled:
				if !assigned {
					violations = append(violations, Violation{
						PropertyID: scenarioBackfillJobIdentity,
						Actor:      itemActor,
						Step:       st.Step,
						Operation:  st.Event.Operation,
						Message:    fmt.Sprintf("item entered %q without a persisted durable job id", st.To),
					})
				}
			}
		}
		return violations
	}
}

func checkTriggerAccounting(actor string) func(Simulation) []Violation {
	return func(sim Simulation) []Violation {
		var violations []Violation
		debitActive := false
		published := false
		for _, st := range sim.Steps {
			if st.Actor != actor || !st.Applied || st.Deferred {
				continue
			}
			if st.Event.Kind == EventRestart {
				debitActive = st.To == triggerDebited || st.To == triggerPublished
				if st.To == triggerPublished {
					published = true
				}
				if st.To == triggerPending || st.To == triggerAcknowledged {
					debitActive = false
				}
			} else {
				switch st.Event.Operation {
				case "debit":
					if debitActive {
						violations = append(violations, Violation{
							PropertyID: scenarioTriggerAccounting,
							Actor:      actor,
							Step:       st.Step,
							Operation:  st.Event.Operation,
							Message:    "double debit: pending unit already had an active ledger debit marker",
						})
					}
					debitActive = true
				case "fail_restore":
					debitActive = false
				case "publish":
					if published {
						violations = append(violations, Violation{
							PropertyID: scenarioTriggerAccounting,
							Actor:      actor,
							Step:       st.Step,
							Operation:  st.Event.Operation,
							Message:    "double publish: deterministic trigger commit was already published",
						})
					}
					published = true
				case "complete":
					debitActive = false
				case "complete_recognized":
					debitActive = false
					published = true
				}
			}
			switch st.To {
			case triggerPending:
				if debitActive {
					violations = append(violations, Violation{
						PropertyID: scenarioTriggerAccounting,
						Actor:      actor,
						Step:       st.Step,
						Operation:  st.Event.Operation,
						Message:    "pending trigger unit still has an active debit marker",
					})
				}
			case triggerDebited:
				if !debitActive {
					violations = append(violations, Violation{
						PropertyID: scenarioTriggerAccounting,
						Actor:      actor,
						Step:       st.Step,
						Operation:  st.Event.Operation,
						Message:    "debited trigger unit has no active debit marker",
					})
				}
			case triggerPublished:
				if !debitActive || !published {
					violations = append(violations, Violation{
						PropertyID: scenarioTriggerAccounting,
						Actor:      actor,
						Step:       st.Step,
						Operation:  st.Event.Operation,
						Message:    "published trigger unit lacks its debit marker or deterministic commit evidence",
					})
				}
			case triggerAcknowledged:
				if debitActive {
					violations = append(violations, Violation{
						PropertyID: scenarioTriggerAccounting,
						Actor:      actor,
						Step:       st.Step,
						Operation:  st.Event.Operation,
						Message:    "acknowledged trigger unit retained a debit marker",
					})
				}
			}
		}
		return violations
	}
}

func checkWatchCommitIntent(actor string) func(Simulation) []Violation {
	return func(sim Simulation) []Violation {
		var violations []Violation
		commitID := ""
		for _, st := range sim.Steps {
			if st.Actor != actor || !st.Applied || st.Deferred {
				continue
			}
			if st.Event.Kind == EventRestart {
				switch {
				case st.From == watchPending && st.To == watchPending:
					if commitID == "" {
						violations = append(violations, Violation{
							PropertyID: scenarioWatchCommitIntent,
							Actor:      actor,
							Step:       st.Step,
							Operation:  "reconcile",
							Message:    "pending watch journal lost its commit intent across recovery",
						})
					}
				case st.From == watchPending && st.To == watchClean:
					commitID = ""
				default:
					if st.To == watchPending && commitID == "" {
						violations = append(violations, Violation{
							PropertyID: scenarioWatchCommitIntent,
							Actor:      actor,
							Step:       st.Step,
							Operation:  "reconcile",
							Message:    "recovery entered pending state without a commit intent",
						})
					}
				}
			} else {
				switch st.Event.Operation {
				case "begin_publish":
					if commitID != "" {
						violations = append(violations, Violation{
							PropertyID: scenarioWatchCommitIntent,
							Actor:      actor,
							Step:       st.Step,
							Operation:  st.Event.Operation,
							Message:    fmt.Sprintf("begin_publish replaced pending commit id %q", commitID),
						})
					}
					commitID = fmt.Sprintf("commit-%d", st.Step+1)
				case "publish_success", "abort_on_error":
					commitID = ""
				case "finish_unknown", "record_failed":
					if commitID == "" {
						violations = append(violations, Violation{
							PropertyID: scenarioWatchCommitIntent,
							Actor:      actor,
							Step:       st.Step,
							Operation:  st.Event.Operation,
							Message:    "pending intent missing while retaining ambiguous finish",
						})
					}
				default:
					if st.To == watchClean {
						commitID = ""
					}
				}
			}
			if st.To == watchPending && commitID == "" {
				violations = append(violations, Violation{
					PropertyID: scenarioWatchCommitIntent,
					Actor:      actor,
					Step:       st.Step,
					Operation:  st.Event.Operation,
					Message:    "pending watch state has no commit intent",
				})
			}
			if st.To == watchClean && commitID != "" {
				violations = append(violations, Violation{
					PropertyID: scenarioWatchCommitIntent,
					Actor:      actor,
					Step:       st.Step,
					Operation:  st.Event.Operation,
					Message:    fmt.Sprintf("clean watch state retained pending commit id %q", commitID),
				})
			}
		}
		return violations
	}
}

func checkJobSkippedNotInvented(actor string) func(Simulation) []Violation {
	return func(sim Simulation) []Violation {
		var violations []Violation
		for _, st := range sim.Steps {
			if st.Actor != actor || !st.Applied {
				continue
			}
			if st.To == jobs.StateSkipped {
				violations = append(violations, Violation{
					PropertyID: scenarioJobSkippedWriter,
					Actor:      actor,
					Step:       st.Step,
					Operation:  st.Event.Operation,
					Message:    "job record entered skipped although production has no job-state skipped writer",
				})
			}
		}
		return violations
	}
}

func checkHistoricalPairIsolation(originalActor, replayActor string) func(Simulation) []Violation {
	return func(sim Simulation) []Violation {
		var violations []Violation
		orig, okOrig := sim.Actors[originalActor]
		replay, okReplay := sim.Actors[replayActor]
		if !okOrig || !okReplay {
			return append(violations, Violation{
				PropertyID: PropertyIDImmutableExecutionID,
				Step:       -1,
				Message:    "historical isolation world missing original or replay actor",
			})
		}
		if len(orig.Identity) == 0 || len(replay.Identity) == 0 {
			violations = append(violations, Violation{
				PropertyID: PropertyIDImmutableExecutionID,
				Actor:      replayActor,
				Step:       -1,
				Message:    "historical execution has no frozen identity fields",
			})
		}
		origKeys := make([]string, 0, len(orig.Identity))
		for k := range orig.Identity {
			origKeys = append(origKeys, k)
		}
		sort.Strings(origKeys)
		for _, k := range origKeys {
			if replay.Identity[k] == orig.Identity[k] {
				violations = append(violations, Violation{
					PropertyID: PropertyIDImmutableExecutionID,
					Actor:      replayActor,
					Step:       -1,
					Message:    fmt.Sprintf("replay reused original frozen identity field %q", k),
				})
			}
		}
		return violations
	}
}

func TestRepresentativeScenariosGenerated(t *testing.T) {
	seeds := lifecycleTestSeeds(t)
	maxSteps := lifecycleTestMaxSteps(t)
	maxDuration := lifecycleTestMaxDuration(t)
	type scenario struct {
		name     string
		world    World
		faults   FaultProfile
		converge bool
		check    func(Simulation) []Violation
	}
	scenarios := []scenario{
		{"backfill_crash_cancel_restart", backfillScenarioWorld(t), DefaultFaultProfile(), true, checkBackfillItemJobIdentity("item")},
		{"publication_delivery_retry", publicationScenarioWorld(t), RetryFaultProfile(), false, nil},
		{"transaction_outcome_finish", transactionScenarioWorld(t), RetryFaultProfile(), true, nil},
		{"trigger_accounting", triggerScenarioWorld(t), RetryFaultProfile(), false, checkTriggerAccounting("trigger")},
		{"job_cancel_recovery", jobScenarioWorld(t), DefaultFaultProfile(), true, checkJobSkippedNotInvented("job")},
		{"watch_journal", watchScenarioWorld(t), RetryFaultProfile(), false, checkWatchCommitIntent("watch")},
		{"historical_isolation", historicalScenarioWorld(t), DefaultFaultProfile(), false, checkHistoricalPairIsolation("original", "replay")},
	}
	for _, sc := range scenarios {
		t.Run(sc.name, func(t *testing.T) {
			cfg := CampaignConfig{
				Seeds:                seeds,
				MaxSteps:             maxSteps,
				MaxDuration:          maxDuration,
				Faults:               sc.faults,
				ConvergeCancellation: sc.converge,
				Check:                sc.check,
			}
			report := RunCampaign(sc.world, cfg)
			reportFailure(t, sc.name, sc.world, cfg, report)
			if report.Truncated {
				t.Fatalf("%s: campaign truncated before all seeds ran", sc.name)
			}
			if report.TracesRun != len(seeds) {
				t.Fatalf("%s: ran %d traces, want %d", sc.name, report.TracesRun, len(seeds))
			}
			if report.Steps == 0 {
				t.Fatalf("%s: generated no events", sc.name)
			}
		})
	}
}

func TestScenarioRestartHonorsRecoveryOrder(t *testing.T) {
	backfill := backfillScenarioWorld(t)
	backfillTrace := Trace{Seed: 17, Events: []TraceEvent{{
		Kind: EventRestart,
		Outcomes: []ActorOutcome{
			{Actor: "job", State: jobs.StateFailure},
			{Actor: "record", State: client.BackfillStateCancelling},
			{Actor: "item", State: client.BackfillItemRunning},
		},
	}}}
	backfillSim := SimulateTrace(backfill, backfillTrace, SimulateOptions{})
	assertSimulationClean(t, "backfill recovery order", backfillSim)
	wantBackfill := []string{"job", "record", "item"}
	gotBackfill := make([]string, 0, len(wantBackfill))
	for _, st := range backfillSim.Steps {
		if st.Event.Kind == EventRestart {
			gotBackfill = append(gotBackfill, st.Actor)
		}
	}
	if fmt.Sprint(gotBackfill) != fmt.Sprint(wantBackfill) {
		t.Fatalf("backfill restart order = %v, want %v", gotBackfill, wantBackfill)
	}

	tx := transactionScenarioWorld(t)
	txTrace := Trace{Seed: 18, Events: []TraceEvent{{
		Kind: EventRestart,
		Outcomes: []ActorOutcome{
			{Actor: "outcome", State: transactions.OutcomeStatusOpen},
			{Actor: "journal", State: transactionStaged},
		},
	}}}
	txSim := SimulateTrace(tx, txTrace, SimulateOptions{})
	assertSimulationClean(t, "transaction recovery order", txSim)
	wantTx := []string{"outcome", "journal"}
	gotTx := make([]string, 0, len(wantTx))
	for _, st := range txSim.Steps {
		if st.Event.Kind == EventRestart {
			gotTx = append(gotTx, st.Actor)
		}
	}
	if fmt.Sprint(gotTx) != fmt.Sprint(wantTx) {
		t.Fatalf("transaction restart order = %v, want %v", gotTx, wantTx)
	}

	bad := World{
		Actors:        backfill.Actors,
		RecoveryOrder: []string{"job", "missing"},
	}
	badSim := SimulateTrace(bad, Trace{Seed: 19}, SimulateOptions{})
	if !badSim.HasViolation(PropertyIDModelConsistent) {
		t.Fatalf("unknown recovery-order actor was not reported: %+v", badSim.Violations)
	}
}

func TestScenarioBackfillCrashCancelRestart(t *testing.T) {
	world := backfillScenarioWorld(t)
	trace := Trace{Seed: 1, Events: []TraceEvent{
		{Kind: EventOperation, Actor: "record", Operation: "start"},
		{Kind: EventOperation, Actor: "item", Operation: "dispatch_assign"},
		{Kind: EventOperation, Actor: "job", Operation: "start"},
		{Kind: EventOperation, Actor: "record", Operation: "cancel_request"},
		{Kind: EventOperation, Actor: "item", Operation: "cancel_track_job"},
		{Kind: EventCrash},
		{Kind: EventRestart, Outcomes: []ActorOutcome{
			{Actor: "job", State: jobs.StateFailure},
			{Actor: "record", State: client.BackfillStateCancelling},
			{Actor: "item", State: client.BackfillItemRunning},
		}},
		{Kind: EventOperation, Actor: "item", Operation: "job_failed"},
		{Kind: EventOperation, Actor: "record", Operation: "cancel_settle"},
		{Kind: EventCrash},
		{Kind: EventRestart, Outcomes: []ActorOutcome{
			{Actor: "job", State: jobs.StateFailure},
			{Actor: "record", State: client.BackfillStateCancelled},
			{Actor: "item", State: client.BackfillItemFailure},
		}},
		{Kind: EventDuplicate, Actor: "item", Operation: "job_failed"},
	}}
	opts := SimulateOptions{RequireCancelConvergence: true, Check: checkBackfillItemJobIdentity("item")}
	sim := SimulateTrace(world, trace, opts)
	assertSimulationClean(t, "backfill crash/cancel/restart", sim)
	if got := sim.State("record"); got != client.BackfillStateCancelled {
		t.Fatalf("record final state = %q, want cancelled", got)
	}
	if got := sim.State("item"); got != client.BackfillItemFailure {
		t.Fatalf("item final state = %q, want failure", got)
	}
	if got := sim.State("job"); got != jobs.StateFailure {
		t.Fatalf("job final state = %q, want failure", got)
	}

	// Cancellation of a live job settles all records terminal without a crash
	// forcing stale-job failure first.
	killTrace := Trace{Seed: 2, Events: []TraceEvent{
		{Kind: EventOperation, Actor: "record", Operation: "start"},
		{Kind: EventOperation, Actor: "item", Operation: "dispatch_assign"},
		{Kind: EventOperation, Actor: "job", Operation: "start"},
		{Kind: EventOperation, Actor: "record", Operation: "cancel_request"},
		{Kind: EventOperation, Actor: "item", Operation: "cancel_track_job"},
		{Kind: EventOperation, Actor: "job", Operation: "kill"},
		{Kind: EventOperation, Actor: "item", Operation: "job_killed"},
		{Kind: EventOperation, Actor: "record", Operation: "cancel_settle"},
		{Kind: EventCrash},
		{Kind: EventRestart, Outcomes: []ActorOutcome{
			{Actor: "job", State: jobs.StateKilled},
			{Actor: "record", State: client.BackfillStateCancelled},
			{Actor: "item", State: client.BackfillItemKilled},
		}},
		{Kind: EventDuplicate, Actor: "job", Operation: "kill"},
	}}
	killSim := SimulateTrace(world, killTrace, opts)
	assertSimulationClean(t, "backfill live cancel", killSim)
	if got := killSim.State("record"); got != client.BackfillStateCancelled {
		t.Fatalf("record final state = %q, want cancelled", got)
	}
	if got := killSim.State("item"); got != client.BackfillItemKilled {
		t.Fatalf("item final state = %q, want killed", got)
	}
	if got := killSim.State("job"); got != jobs.StateKilled {
		t.Fatalf("job final state = %q, want killed", got)
	}
}

func TestScenarioPublicationDeliveryRetry(t *testing.T) {
	world := publicationScenarioWorld(t)
	trace := Trace{Seed: 3, Events: []TraceEvent{
		{Kind: EventOperation, Actor: "delivery", Operation: "begin"},
		{Kind: EventOperation, Actor: "subscriber", Operation: "fail"},
		{Kind: EventCrash},
		{Kind: EventRestart, Outcomes: []ActorOutcome{
			{Actor: "delivery", State: publication.StateDelivering},
			{Actor: "subscriber", State: publication.SubscriberStateFailed},
		}},
		{Kind: EventOperation, Actor: "subscriber", Operation: "deliver"},
		{Kind: EventOperation, Actor: "delivery", Operation: "complete"},
		{Kind: EventCrash},
		{Kind: EventRestart, Outcomes: []ActorOutcome{
			{Actor: "delivery", State: publication.StateDelivered},
			{Actor: "subscriber", State: publication.SubscriberStateDelivered},
		}},
		{Kind: EventDuplicate, Actor: "delivery", Operation: "complete"},
		{Kind: EventDuplicate, Actor: "subscriber", Operation: "deliver"},
	}}
	sim := SimulateTrace(world, trace, SimulateOptions{})
	assertSimulationClean(t, "publication retry", sim)
	if got := sim.State("delivery"); got != publication.StateDelivered {
		t.Fatalf("delivery final state = %q, want delivered", got)
	}
	if got := sim.State("subscriber"); got != publication.SubscriberStateDelivered {
		t.Fatalf("subscriber final state = %q, want delivered", got)
	}

	promoteTrace := Trace{Seed: 4, Events: []TraceEvent{
		{Kind: EventOperation, Actor: "delivery", Operation: "suppress"},
		{Kind: EventCrash},
		{Kind: EventRestart, Outcomes: []ActorOutcome{
			{Actor: "delivery", State: publication.StateSuppressed},
			{Actor: "subscriber", State: publication.SubscriberStatePending},
		}},
		{Kind: EventOperation, Actor: "delivery", Operation: "promote"},
		{Kind: EventOperation, Actor: "delivery", Operation: "begin"},
		{Kind: EventOperation, Actor: "subscriber", Operation: "skip"},
		{Kind: EventOperation, Actor: "delivery", Operation: "complete"},
	}}
	promoteSim := SimulateTrace(world, promoteTrace, SimulateOptions{})
	assertSimulationClean(t, "publication suppress/promote", promoteSim)
	if got := promoteSim.State("delivery"); got != publication.StateDelivered {
		t.Fatalf("delivery final state = %q, want delivered", got)
	}
	if got := promoteSim.State("subscriber"); got != publication.SubscriberStateSkipped {
		t.Fatalf("subscriber final state = %q, want skipped", got)
	}
}

func TestScenarioTransactionOutcomeFinish(t *testing.T) {
	world := transactionScenarioWorld(t)
	trace := Trace{Seed: 5, Events: []TraceEvent{
		{Kind: EventOperation, Actor: "journal", Operation: "begin_finish"},
		{Kind: EventCrash, Boundary: transactions.FaultAfterJournal},
		{Kind: EventRestart, Outcomes: []ActorOutcome{
			{Actor: "outcome", State: transactions.OutcomeStatusOpen},
			{Actor: "journal", State: transactionStaged},
		}},
		{Kind: EventOperation, Actor: "journal", Operation: "begin_finish"},
		{Kind: EventOperation, Actor: "journal", Operation: "apply_op"},
		{Kind: EventCrash, Boundary: transactions.FaultAfterApply},
		{Kind: EventRestart, Outcomes: []ActorOutcome{
			{Actor: "outcome", State: transactions.OutcomeStatusOpen},
			{Actor: "journal", State: transactionStaged},
		}},
		{Kind: EventOperation, Actor: "journal", Operation: "begin_finish"},
		{Kind: EventOperation, Actor: "journal", Operation: "apply_op"},
		{Kind: EventOperation, Actor: "journal", Operation: "mark_applied"},
		{Kind: EventCrash, Boundary: transactions.FaultAfterMark},
		{Kind: EventRestart, Outcomes: []ActorOutcome{
			{Actor: "outcome", State: transactions.OutcomeStatusOpen},
			{Actor: "journal", State: transactionApplied},
		}},
		{Kind: EventOperation, Actor: "outcome", Operation: "finish"},
		{Kind: EventOperation, Actor: "journal", Operation: "persist_outcome"},
		{Kind: EventCrash, Boundary: transactions.FaultAfterArtifacts},
		{Kind: EventRestart, Outcomes: []ActorOutcome{
			{Actor: "outcome", State: transactions.OutcomeStatusFinished},
			{Actor: "journal", State: transactionFinished},
		}},
		{Kind: EventDuplicate, Actor: "journal", Operation: "persist_outcome"},
	}}
	sim := SimulateTrace(world, trace, SimulateOptions{})
	assertSimulationClean(t, "transaction finish", sim)
	if got := sim.State("outcome"); got != transactions.OutcomeStatusFinished {
		t.Fatalf("outcome final state = %q, want finished", got)
	}
	if got := sim.State("journal"); got != transactionFinished {
		t.Fatalf("journal final state = %q, want finished", got)
	}

	abortTrace := Trace{Seed: 6, Events: []TraceEvent{
		{Kind: EventOperation, Actor: "journal", Operation: "begin_finish"},
		{Kind: EventOperation, Actor: "journal", Operation: "apply_op"},
		{Kind: EventOperation, Actor: "outcome", Operation: "abort"},
		{Kind: EventOperation, Actor: "journal", Operation: "rollback"},
		{Kind: EventCrash},
		{Kind: EventRestart, Outcomes: []ActorOutcome{
			{Actor: "outcome", State: transactions.OutcomeStatusAborted},
			{Actor: "journal", State: transactionStaged},
		}},
		{Kind: EventDuplicate, Actor: "outcome", Operation: "abort"},
	}}
	abortSim := SimulateTrace(world, abortTrace, SimulateOptions{RequireCancelConvergence: true})
	assertSimulationClean(t, "transaction abort", abortSim)
	if got := abortSim.State("outcome"); got != transactions.OutcomeStatusAborted {
		t.Fatalf("outcome final state = %q, want aborted", got)
	}
	if got := abortSim.State("journal"); got != transactionStaged {
		t.Fatalf("journal final state = %q, want staged after rollback", got)
	}
}

func TestScenarioTransactionNonKeyedRollbackLeavesOutcomeOpen(t *testing.T) {
	world := transactionScenarioWorld(t)
	trace := Trace{Seed: 7, Events: []TraceEvent{
		{Kind: EventOperation, Actor: "journal", Operation: "begin_finish"},
		{Kind: EventOperation, Actor: "journal", Operation: "apply_op"},
		{Kind: EventOperation, Actor: "journal", Operation: "rollback"},
		{Kind: EventCrash},
		{Kind: EventRestart, Outcomes: []ActorOutcome{
			{Actor: "outcome", State: transactions.OutcomeStatusOpen},
			{Actor: "journal", State: transactionStaged},
		}},
	}}
	sim := SimulateTrace(world, trace, SimulateOptions{})
	assertSimulationClean(t, "non-keyed rollback", sim)
	if got := sim.State("outcome"); got != transactions.OutcomeStatusOpen {
		t.Fatalf("non-keyed rollback changed outcome to %q, want open/absent", got)
	}
	if got := sim.State("journal"); got != transactionStaged {
		t.Fatalf("journal final state = %q, want staged", got)
	}
}

func TestScenarioTriggerAccounting(t *testing.T) {
	world := triggerScenarioWorld(t)
	opts := SimulateOptions{Check: checkTriggerAccounting("trigger")}
	trace := Trace{Seed: 8, Events: []TraceEvent{
		{Kind: EventOperation, Actor: "trigger", Operation: "debit"},
		{Kind: EventCrash},
		{Kind: EventRestart, Outcomes: []ActorOutcome{{Actor: "trigger", State: triggerDebited}}},
		{Kind: EventOperation, Actor: "trigger", Operation: "publish"},
		{Kind: EventCrash},
		{Kind: EventRestart, Outcomes: []ActorOutcome{{Actor: "trigger", State: triggerPublished}}},
		{Kind: EventOperation, Actor: "trigger", Operation: "complete"},
		{Kind: EventCrash},
		{Kind: EventRestart, Outcomes: []ActorOutcome{{Actor: "trigger", State: triggerAcknowledged}}},
		{Kind: EventDuplicate, Actor: "trigger", Operation: "complete"},
	}}
	sim := SimulateTrace(world, trace, opts)
	assertSimulationClean(t, "trigger accounting", sim)
	if got := sim.State("trigger"); got != triggerAcknowledged {
		t.Fatalf("trigger final state = %q, want acknowledged", got)
	}

	restoreTrace := Trace{Seed: 9, Events: []TraceEvent{
		{Kind: EventOperation, Actor: "trigger", Operation: "debit"},
		{Kind: EventOperation, Actor: "trigger", Operation: "fail_restore"},
		{Kind: EventCrash},
		{Kind: EventRestart, Outcomes: []ActorOutcome{{Actor: "trigger", State: triggerPending}}},
		{Kind: EventOperation, Actor: "trigger", Operation: "debit"},
		{Kind: EventOperation, Actor: "trigger", Operation: "complete_recognized"},
		{Kind: EventCrash},
		{Kind: EventRestart, Outcomes: []ActorOutcome{{Actor: "trigger", State: triggerAcknowledged}}},
	}}
	restoreSim := SimulateTrace(world, restoreTrace, opts)
	assertSimulationClean(t, "trigger restore/recognize", restoreSim)
	if got := restoreSim.State("trigger"); got != triggerAcknowledged {
		t.Fatalf("trigger final state = %q, want acknowledged", got)
	}
}

func TestScenarioTriggerAccountingDetectsDoubleDebit(t *testing.T) {
	trigger := mustMachine(t, MachineTriggerDelivery)
	trigger.Operations = append(trigger.Operations, Transition{
		Operation: "debit", From: []State{triggerDebited}, To: triggerDebited,
		Kind: KindProgress, IdentityEffect: IdentityPreserve, Effects: []Effect{EffectLocalState},
		Description: "injected double debit bug", Boundary: "trigger-debit",
	})
	world := World{Actors: []ActorSpec{{Name: "trigger", Machine: trigger}}}
	opts := SimulateOptions{Check: checkTriggerAccounting("trigger")}
	trace := Trace{Seed: 10, Events: []TraceEvent{
		{Kind: EventOperation, Actor: "trigger", Operation: "debit"},
		{Kind: EventOperation, Actor: "trigger", Operation: "debit"},
	}}
	sim := SimulateTrace(world, trace, opts)
	if !sim.HasViolation(scenarioTriggerAccounting) {
		t.Fatalf("double debit not detected:\n%s", FormatTrace(trace, sim))
	}
	shrunk, shrunkSim, found := ShrinkFailingTrace(world, trace, opts, func(s Simulation) bool {
		return s.HasViolation(scenarioTriggerAccounting)
	})
	if !found || len(shrunk.Events) != 2 {
		t.Fatalf("double debit shrink result found=%v events=%d:\n%s", found, len(shrunk.Events), FormatTrace(shrunk, shrunkSim))
	}
}

func TestScenarioJobCancelRecovery(t *testing.T) {
	world := jobScenarioWorld(t)
	opts := SimulateOptions{RequireCancelConvergence: true, Check: checkJobSkippedNotInvented("job")}
	killTrace := Trace{Seed: 11, Events: []TraceEvent{
		{Kind: EventOperation, Actor: "job", Operation: "start"},
		{Kind: EventOperation, Actor: "job", Operation: "kill"},
		{Kind: EventCrash},
		{Kind: EventRestart, Outcomes: []ActorOutcome{{Actor: "job", State: jobs.StateKilled}}},
		{Kind: EventDuplicate, Actor: "job", Operation: "kill"},
		{Kind: EventDuplicate, Actor: "job", Operation: "succeed"},
	}}
	sim := SimulateTrace(world, killTrace, opts)
	assertSimulationClean(t, "job cancel", sim)
	if got := sim.State("job"); got != jobs.StateKilled {
		t.Fatalf("job final state = %q, want killed", got)
	}

	recoveryTrace := Trace{Seed: 12, Events: []TraceEvent{
		{Kind: EventOperation, Actor: "job", Operation: "start"},
		{Kind: EventCrash},
		{Kind: EventRestart, Outcomes: []ActorOutcome{{Actor: "job", State: jobs.StateFailure}}},
		{Kind: EventOperation, Actor: "job", Operation: "succeed"},
		{Kind: EventOperation, Actor: "job", Operation: "kill"},
	}}
	recoverySim := SimulateTrace(world, recoveryTrace, opts)
	assertSimulationClean(t, "job restart recovery", recoverySim)
	if got := recoverySim.State("job"); got != jobs.StateFailure {
		t.Fatalf("job final state = %q, want failure", got)
	}
}

func TestScenarioWatchJournal(t *testing.T) {
	world := watchScenarioWorld(t)
	opts := SimulateOptions{Check: checkWatchCommitIntent("watch")}
	trace := Trace{Seed: 13, Events: []TraceEvent{
		{Kind: EventOperation, Actor: "watch", Operation: "begin_publish"},
		{Kind: EventCrash},
		{Kind: EventRestart, Outcomes: []ActorOutcome{{Actor: "watch", State: watchPending}}},
		{Kind: EventOperation, Actor: "watch", Operation: "finish_unknown"},
		{Kind: EventDuplicate, Actor: "watch", Operation: "finish_unknown"},
		{Kind: EventOperation, Actor: "watch", Operation: "record_failed"},
		{Kind: EventCrash},
		{Kind: EventRestart, Outcomes: []ActorOutcome{{Actor: "watch", State: watchClean}}},
		{Kind: EventOperation, Actor: "watch", Operation: "begin_publish"},
		{Kind: EventOperation, Actor: "watch", Operation: "abort_on_error"},
		{Kind: EventCrash},
		{Kind: EventRestart, Outcomes: []ActorOutcome{{Actor: "watch", State: watchClean}}},
	}}
	sim := SimulateTrace(world, trace, opts)
	assertSimulationClean(t, "watch journal", sim)
	if got := sim.State("watch"); got != watchClean {
		t.Fatalf("watch final state = %q, want clean", got)
	}
}

func TestScenarioWatchDetectsCommitIDReplacement(t *testing.T) {
	watch := mustMachine(t, MachineWatchJournal)
	watch.Operations = append(watch.Operations, Transition{
		Operation: "begin_publish", From: []State{watchPending}, To: watchPending,
		Kind: KindProgress, IdentityEffect: IdentityPreserve, Effects: []Effect{EffectLocalState},
		Description: "injected pending commit id replacement", Boundary: "watch-publish",
	})
	world := World{Actors: []ActorSpec{{Name: "watch", Machine: watch}}}
	opts := SimulateOptions{Check: checkWatchCommitIntent("watch")}
	trace := Trace{Seed: 14, Events: []TraceEvent{
		{Kind: EventOperation, Actor: "watch", Operation: "begin_publish"},
		{Kind: EventOperation, Actor: "watch", Operation: "begin_publish"},
	}}
	sim := SimulateTrace(world, trace, opts)
	if !sim.HasViolation(scenarioWatchCommitIntent) {
		t.Fatalf("pending commit replacement not detected:\n%s", FormatTrace(trace, sim))
	}
}

func TestScenarioHistoricalIsolation(t *testing.T) {
	world := historicalScenarioWorld(t)
	opts := SimulateOptions{Check: checkHistoricalPairIsolation("original", "replay")}
	origTrace := Trace{Seed: 15, Events: []TraceEvent{
		{Kind: EventOperation, Actor: "original", Operation: "queue_job"},
		{Kind: EventOperation, Actor: "original", Operation: "start"},
		{Kind: EventOperation, Actor: "original", Operation: "succeed"},
		{Kind: EventOperation, Actor: "replay", Operation: "queue_job"},
		{Kind: EventOperation, Actor: "replay", Operation: "start"},
		{Kind: EventCrash},
		{Kind: EventRestart, Outcomes: []ActorOutcome{
			{Actor: "original", State: jobs.StateSuccess},
			{Actor: "replay", State: jobs.StateFailure},
		}},
		{Kind: EventDuplicate, Actor: "replay", Operation: "start"},
	}}
	sim := SimulateTrace(world, origTrace, opts)
	assertSimulationClean(t, "historical original/replay isolation", sim)
	if got := sim.State("original"); got != jobs.StateSuccess {
		t.Fatalf("original final state = %q, want success", got)
	}
	if got := sim.State("replay"); got != jobs.StateFailure {
		t.Fatalf("replay final state = %q, want failure", got)
	}

	successTrace := Trace{Seed: 16, Events: []TraceEvent{
		{Kind: EventOperation, Actor: "original", Operation: "queue_job"},
		{Kind: EventOperation, Actor: "original", Operation: "start"},
		{Kind: EventOperation, Actor: "original", Operation: "succeed"},
		{Kind: EventOperation, Actor: "replay", Operation: "queue_job"},
		{Kind: EventOperation, Actor: "replay", Operation: "start"},
		{Kind: EventOperation, Actor: "replay", Operation: "succeed"},
		{Kind: EventCrash},
		{Kind: EventRestart, Outcomes: []ActorOutcome{
			{Actor: "original", State: jobs.StateSuccess},
			{Actor: "replay", State: jobs.StateSuccess},
		}},
	}}
	successSim := SimulateTrace(world, successTrace, opts)
	assertSimulationClean(t, "historical replay success isolation", successSim)
	if got := successSim.State("original"); got != jobs.StateSuccess {
		t.Fatalf("original final state = %q, want success", got)
	}
	if got := successSim.State("replay"); got != jobs.StateSuccess {
		t.Fatalf("replay final state = %q, want success", got)
	}
}
