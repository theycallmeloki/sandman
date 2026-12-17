package lifecycle

import (
	"fmt"
	"sort"
	"strings"
)

// EventKind classifies one step of a generated or curated operation trace.
// Operations are the abstract transitions declared by the models; crash,
// restart, duplicate and delay are the injected failure modes. A crash leaves
// durable state unchanged (the model's transitions are atomic durable steps),
// a restart applies the machine's recovery relation, a duplicate re-issues a
// previously executed operation, and a delay schedules an operation to be
// attempted after Delay later event slots.
type EventKind string

const (
	EventOperation EventKind = "operation"
	EventCrash     EventKind = "crash"
	EventRestart   EventKind = "restart"
	EventDuplicate EventKind = "duplicate"
	EventDelay     EventKind = "delay"
)

// ActorOutcome records the concrete recovery outcome selected for one actor
// by a restart event. Generated traces store outcomes explicitly so replay is
// deterministic and shrinking does not depend on a random stream.
type ActorOutcome struct {
	Actor string
	State State
}

// TraceEvent is one step in a trace. Actor names the target of an operation,
// duplicate or delay event; crash and restart events apply to the whole world
// (a daemon process crash/restart). Outcomes is only used by restart events.
// Boundary records the production boundary associated with the transition or
// crash point (informational, for failure reports).
type TraceEvent struct {
	Kind      EventKind
	Actor     string
	Operation string
	To        State
	Delay     int
	Outcomes  []ActorOutcome
	Boundary  string
}

// Trace is a concrete sequence of events with the seed that produced it.
type Trace struct {
	Seed   uint64
	Events []TraceEvent
}

// ActorSpec associates a durable record name with a lifecycle machine.
type ActorSpec struct {
	Name    string
	Machine Machine
}

// World is a set of durable records simulated together. RecoveryOrder is the
// startup reconciliation order used by restart events; when empty the Actors
// order is used. Composite scenarios set it to mirror the daemon's documented
// startup ordering.
type World struct {
	Actors        []ActorSpec
	RecoveryOrder []string
}

// SingleMachineWorld wraps one machine as a world with a single actor named
// after the machine ID.
func SingleMachineWorld(m Machine) World {
	return World{Actors: []ActorSpec{{Name: m.ID, Machine: m}}}
}

// FaultProfile holds relative weights for generated event kinds. Zero
// weights disable a kind. Operation should normally have a positive weight so
// generated sequences make forward progress; all weights zero falls back to
// operation only.
type FaultProfile struct {
	Operation int
	Crash     int
	Restart   int
	Duplicate int
	Delay     int
}

// DefaultFaultProfile is a balanced profile with all failure modes enabled.
func DefaultFaultProfile() FaultProfile {
	return FaultProfile{Operation: 55, Crash: 8, Restart: 15, Duplicate: 10, Delay: 12}
}

// RetryFaultProfile biases generation toward restart/reconcile and duplicate
// retries, for crash-recovery and idempotence scenarios.
func RetryFaultProfile() FaultProfile {
	return FaultProfile{Operation: 35, Crash: 15, Restart: 25, Duplicate: 15, Delay: 10}
}

// NoFaultProfile disables injected failure events.
func NoFaultProfile() FaultProfile {
	return FaultProfile{Operation: 1}
}

// SimulateOptions controls trace-level property assertions.
type SimulateOptions struct {
	// RequireCancelConvergence asserts that once a cancellation transition
	// leaves a non-terminal state, the trace ends in a terminal state. This
	// is a trace property; the static existence of a cancellation path is
	// always checked whenever a machine in the trace declares the
	// cancellation-converges property.
	RequireCancelConvergence bool
	// Check optionally adds scenario-specific invariants over the completed
	// trace and final actor states. It must not call SimulateTrace.
	Check func(Simulation) []Violation
}

// Violation is one property violation observed while simulating a trace.
type Violation struct {
	PropertyID string
	Actor      string
	Step       int // -1 for model/world pre-checks, len(events) for end-of-trace checks
	Operation  string
	Message    string
}

func (v Violation) String() string {
	where := v.Actor
	if where == "" {
		where = "world"
	}
	op := v.Operation
	if op == "" {
		op = "-"
	}
	return fmt.Sprintf("step %d actor %s op %s [%s]: %s", v.Step, where, op, v.PropertyID, v.Message)
}

// StepResult records the effect of one simulated event or delayed attempt.
// A restart event emits one StepResult per actor in recovery order.
type StepResult struct {
	Step     int
	Event    TraceEvent
	Actor    string
	From     State
	To       State
	Applied  bool
	Deferred bool
	Delayed  bool
	Skipped  string
	Rule     string
}

// ActorSnapshot is the final observable state of one actor after a trace.
type ActorSnapshot struct {
	Name           string
	MachineID      string
	Start          State
	Final          State
	Identity       map[string]string
	CancelInFlight bool
}

// Simulation is the result of simulating a trace over a world.
type Simulation struct {
	Seed       uint64
	Steps      []StepResult
	Actors     map[string]ActorSnapshot
	Violations []Violation
}

// State returns the final state of actor, or "" when the actor is unknown.
func (s Simulation) State(actor string) State {
	return s.Actors[actor].Final
}

// HasViolation reports whether any violation matches propertyID.
func (s Simulation) HasViolation(propertyID string) bool {
	for _, v := range s.Violations {
		if v.PropertyID == propertyID {
			return true
		}
	}
	return false
}

// ViolationsFor returns every violation matching propertyID.
func (s Simulation) ViolationsFor(propertyID string) []Violation {
	var out []Violation
	for _, v := range s.Violations {
		if v.PropertyID == propertyID {
			out = append(out, v)
		}
	}
	return out
}

type actorRuntime struct {
	spec           ActorSpec
	initial        State
	state          State
	identity       map[string]string
	cancelInFlight bool
}

type delayedOp struct {
	due       int
	seq       int
	actor     string
	operation string
	to        State
	boundary  string
}

type simulationRun struct {
	seed          uint64
	actors        []*actorRuntime
	byName        map[string]*actorRuntime
	recoveryOrder []string
	steps         []StepResult
	violations    []Violation
	lastOp        map[string]string
	nextDelaySeq  int
}

func (r *simulationRun) addViolation(v Violation) {
	r.violations = append(r.violations, v)
}

func (r *simulationRun) record(step StepResult) {
	r.steps = append(r.steps, step)
}

func identityValue(actor, field string) string {
	return actor + "/" + field + "/initial"
}

func machineHasProperty(m Machine, propertyID string) bool {
	for _, id := range m.Properties {
		if id == propertyID {
			return true
		}
	}
	return false
}

func acknowledgedStates(m Machine) []State {
	if len(m.AcknowledgedStates) > 0 {
		return m.AcknowledgedStates
	}
	return m.TerminalStates
}

// recoveryOrder returns a complete, deterministic actor order. Unknown names
// in the explicit order are reported as structural violations; actors omitted
// from the explicit order are appended in world order.
func recoveryOrder(world World) ([]string, []Violation) {
	var violations []Violation
	known := map[string]bool{}
	var order []string
	for _, actor := range world.Actors {
		known[actor.Name] = true
	}
	seen := map[string]bool{}
	for _, name := range world.RecoveryOrder {
		if !known[name] {
			violations = append(violations, Violation{
				PropertyID: PropertyIDModelConsistent,
				Step:       -1,
				Message:    fmt.Sprintf("recovery order references unknown actor %q", name),
			})
			continue
		}
		if seen[name] {
			violations = append(violations, Violation{
				PropertyID: PropertyIDModelConsistent,
				Actor:      name,
				Step:       -1,
				Message:    fmt.Sprintf("recovery order lists actor %q more than once", name),
			})
			continue
		}
		seen[name] = true
		order = append(order, name)
	}
	for _, actor := range world.Actors {
		if !seen[actor.Name] {
			order = append(order, actor.Name)
		}
	}
	return order, violations
}

func prepareSimulation(world World, seed uint64) *simulationRun {
	run := &simulationRun{
		seed:   seed,
		byName: map[string]*actorRuntime{},
		lastOp: map[string]string{},
	}
	if len(world.Actors) == 0 {
		run.addViolation(Violation{
			PropertyID: PropertyIDModelConsistent,
			Step:       -1,
			Message:    "world has no actors",
		})
	}
	order, orderViolations := recoveryOrder(world)
	run.violations = append(run.violations, orderViolations...)
	run.recoveryOrder = order
	seen := map[string]bool{}
	for _, spec := range world.Actors {
		if spec.Name == "" {
			run.addViolation(Violation{
				PropertyID: PropertyIDModelConsistent,
				Step:       -1,
				Message:    "actor has empty name",
			})
		}
		if seen[spec.Name] {
			run.addViolation(Violation{
				PropertyID: PropertyIDModelConsistent,
				Actor:      spec.Name,
				Step:       -1,
				Message:    fmt.Sprintf("duplicate actor name %q", spec.Name),
			})
			continue
		}
		seen[spec.Name] = true
		m := spec.Machine
		for _, problem := range ValidateMachine(m) {
			run.addViolation(Violation{
				PropertyID: PropertyIDModelConsistent,
				Actor:      spec.Name,
				Step:       -1,
				Message:    problem,
			})
		}
		if machineHasProperty(m, PropertyIDHistoricalNoLiveChange) && m.Identity == nil {
			run.addViolation(Violation{
				PropertyID: PropertyIDHistoricalNoLiveChange,
				Actor:      spec.Name,
				Step:       -1,
				Message:    "historical execution machine has no frozen identity spec",
			})
		}
		initial := ""
		if len(m.InitialStates) > 0 {
			initial = m.InitialStates[0]
		} else {
			run.addViolation(Violation{
				PropertyID: PropertyIDModelConsistent,
				Actor:      spec.Name,
				Step:       -1,
				Message:    "machine has no initial state",
			})
		}
		identity := map[string]string{}
		if m.Identity != nil {
			for _, field := range m.Identity.Fields {
				identity[field] = identityValue(spec.Name, field)
			}
		}
		actor := &actorRuntime{
			spec:     spec,
			initial:  initial,
			state:    initial,
			identity: identity,
		}
		run.actors = append(run.actors, actor)
		run.byName[spec.Name] = actor
	}
	return run
}

func findTransition(m Machine, from State, operation string, toHint State) (Transition, bool) {
	for _, tr := range m.Operations {
		if operation != "" && tr.Operation != operation {
			continue
		}
		if !hasState(tr.From, from) {
			continue
		}
		if toHint != "" && tr.To != toHint {
			continue
		}
		return tr, true
	}
	return Transition{}, false
}

// cancelDistance returns the shortest number of cancellation/progress
// transitions from state to a terminal state using the same path rule as
// CheckCancellationConvergence: the first transition must be KindCancel and
// subsequent transitions may be KindCancel or KindProgress. It returns 0 for
// a terminal state and -1 when no path exists.
func cancelDistance(m Machine, start State) int {
	terminals := stateSet(m.TerminalStates)
	if terminals[start] {
		return 0
	}
	type key struct {
		state   State
		started bool
	}
	type node struct {
		key   key
		depth int
	}
	startKey := key{state: start}
	queue := []node{{key: startKey}}
	seen := map[key]bool{startKey: true}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for _, tr := range m.Operations {
			if !hasState(tr.From, cur.key.state) {
				continue
			}
			if !cur.key.started && tr.Kind != KindCancel {
				continue
			}
			if cur.key.started && tr.Kind != KindCancel && tr.Kind != KindProgress {
				continue
			}
			if terminals[tr.To] {
				return cur.depth + 1
			}
			nextKey := key{state: tr.To, started: true}
			if seen[nextKey] {
				continue
			}
			seen[nextKey] = true
			queue = append(queue, node{key: nextKey, depth: cur.depth + 1})
		}
	}
	return -1
}

func (r *simulationRun) checkCancellationPath(step int, actor *actorRuntime, state State, operation string) {
	m := actor.spec.Machine
	if !machineHasProperty(m, PropertyIDCancellationConverges) {
		return
	}
	if hasState(m.TerminalStates, state) {
		return
	}
	if cancelDistance(m, state) < 0 {
		r.addViolation(Violation{
			PropertyID: PropertyIDCancellationConverges,
			Actor:      actor.spec.Name,
			Step:       step,
			Operation:  operation,
			Message:    fmt.Sprintf("non-terminal state %q has no cancellation path to a terminal state", state),
		})
	}
}

func (r *simulationRun) applyTransition(step int, actor *actorRuntime, tr Transition, event TraceEvent, delayed bool) {
	m := actor.spec.Machine
	from := actor.state
	to := tr.To
	op := tr.Operation
	if event.Operation != "" {
		op = event.Operation
	}
	if !hasState(m.States, to) {
		r.addViolation(Violation{
			PropertyID: PropertyIDModelConsistent,
			Actor:      actor.spec.Name,
			Step:       step,
			Operation:  op,
			Message:    fmt.Sprintf("transition %q targets undeclared state %q", tr.Operation, to),
		})
	}
	terminals := stateSet(m.TerminalStates)
	ack := stateSet(acknowledgedStates(m))
	if terminals[from] {
		r.addViolation(Violation{
			PropertyID: PropertyIDTerminalImmutable,
			Actor:      actor.spec.Name,
			Step:       step,
			Operation:  op,
			Message:    fmt.Sprintf("terminal state %q has outgoing operation %q -> %q", from, tr.Operation, to),
		})
	}
	if ack[from] && terminals[from] {
		r.addViolation(Violation{
			PropertyID: PropertyIDNoAckLoss,
			Actor:      actor.spec.Name,
			Step:       step,
			Operation:  op,
			Message:    fmt.Sprintf("acknowledged state %q disappeared via operation %q -> %q", from, tr.Operation, to),
		})
	}
	switch tr.IdentityEffect {
	case IdentityPreserve:
	case IdentityCreate:
		if !hasState(m.InitialStates, from) {
			r.addViolation(Violation{
				PropertyID: PropertyIDImmutableExecutionID,
				Actor:      actor.spec.Name,
				Step:       step,
				Operation:  op,
				Message:    fmt.Sprintf("identity-creating transition %q leaves non-initial state %q", tr.Operation, from),
			})
		} else if m.Identity != nil {
			for _, field := range m.Identity.Fields {
				want := identityValue(actor.spec.Name, field)
				if got, ok := actor.identity[field]; ok && got != want {
					r.addViolation(Violation{
						PropertyID: PropertyIDImmutableExecutionID,
						Actor:      actor.spec.Name,
						Step:       step,
						Operation:  op,
						Message:    fmt.Sprintf("identity field %q changed from %q to %q", field, got, want),
					})
				}
				actor.identity[field] = want
			}
		}
	default:
		r.addViolation(Violation{
			PropertyID: PropertyIDModelConsistent,
			Actor:      actor.spec.Name,
			Step:       step,
			Operation:  op,
			Message:    fmt.Sprintf("transition %q has unknown identity effect %q", tr.Operation, tr.IdentityEffect),
		})
	}
	if m.ID == MachineHistoricalExecution || machineHasProperty(m, PropertyIDHistoricalNoLiveChange) {
		forbidden := map[Effect]bool{}
		for _, eff := range HistoricalForbiddenEffects() {
			forbidden[eff] = true
		}
		for _, eff := range tr.Effects {
			if forbidden[eff] {
				r.addViolation(Violation{
					PropertyID: PropertyIDHistoricalNoLiveChange,
					Actor:      actor.spec.Name,
					Step:       step,
					Operation:  op,
					Message:    fmt.Sprintf("historical transition %q declares forbidden live effect %q", tr.Operation, eff),
				})
			}
		}
	}
	actor.state = to
	if tr.Kind == KindCancel && !terminals[to] {
		actor.cancelInFlight = true
	}
	if terminals[to] {
		actor.cancelInFlight = false
	}
	r.checkCancellationPath(step, actor, to, op)
	r.record(StepResult{
		Step:    step,
		Event:   event,
		Actor:   actor.spec.Name,
		From:    from,
		To:      to,
		Applied: true,
		Delayed: delayed,
	})
	if op != "" {
		r.lastOp[actor.spec.Name] = op
	}
}

func recoveryRuleName(m Machine, from, to State) string {
	for _, rule := range m.Recovery {
		if hasState(rule.From, from) && hasState(rule.To, to) {
			return rule.Name
		}
	}
	return ""
}

func (r *simulationRun) applyRecovery(step int, actor *actorRuntime, event TraceEvent) {
	m := actor.spec.Machine
	from := actor.state
	outcomes := RecoveryOutcomes(m, from)
	closure := make([]State, 0, len(outcomes))
	for _, mid := range outcomes {
		for _, out := range RecoveryOutcomes(m, mid) {
			if !hasState(closure, out) {
				closure = append(closure, out)
			}
		}
	}
	if !sameStateSet(outcomes, closure) {
		r.addViolation(Violation{
			PropertyID: PropertyIDReconciliationIdempotent,
			Actor:      actor.spec.Name,
			Step:       step,
			Operation:  "reconcile",
			Message:    fmt.Sprintf("recovery not idempotent from %q: once=%v twice=%v", from, sortedStates(outcomes), sortedStates(closure)),
		})
	}
	terminals := stateSet(m.TerminalStates)
	ack := stateSet(acknowledgedStates(m))
	if terminals[from] && !sameStateSet(outcomes, []State{from}) {
		r.addViolation(Violation{
			PropertyID: PropertyIDTerminalImmutable,
			Actor:      actor.spec.Name,
			Step:       step,
			Operation:  "reconcile",
			Message:    fmt.Sprintf("recovery changes terminal state %q to %v", from, sortedStates(outcomes)),
		})
	}
	if ack[from] && !sameStateSet(outcomes, []State{from}) {
		r.addViolation(Violation{
			PropertyID: PropertyIDNoAckLoss,
			Actor:      actor.spec.Name,
			Step:       step,
			Operation:  "reconcile",
			Message:    fmt.Sprintf("recovery changes acknowledged state %q to %v", from, sortedStates(outcomes)),
		})
	}
	target := ""
	for _, o := range event.Outcomes {
		if o.Actor == actor.spec.Name {
			target = o.State
			break
		}
	}
	if target == "" || !hasState(outcomes, target) {
		sorted := sortedStates(outcomes)
		if len(sorted) > 0 {
			target = sorted[0]
		} else {
			target = from
		}
	}
	if !hasState(m.States, target) {
		r.addViolation(Violation{
			PropertyID: PropertyIDModelConsistent,
			Actor:      actor.spec.Name,
			Step:       step,
			Operation:  "reconcile",
			Message:    fmt.Sprintf("recovery targets undeclared state %q", target),
		})
	}
	if target != from && terminals[from] {
		r.addViolation(Violation{
			PropertyID: PropertyIDTerminalImmutable,
			Actor:      actor.spec.Name,
			Step:       step,
			Operation:  "reconcile",
			Message:    fmt.Sprintf("terminal state %q reactivated by recovery to %q", from, target),
		})
	}
	if target != from && ack[from] {
		r.addViolation(Violation{
			PropertyID: PropertyIDNoAckLoss,
			Actor:      actor.spec.Name,
			Step:       step,
			Operation:  "reconcile",
			Message:    fmt.Sprintf("acknowledged state %q dropped by recovery to %q", from, target),
		})
	}
	actor.state = target
	if terminals[target] {
		actor.cancelInFlight = false
	}
	r.checkCancellationPath(step, actor, target, "reconcile")
	r.record(StepResult{
		Step:    step,
		Event:   event,
		Actor:   actor.spec.Name,
		From:    from,
		To:      target,
		Applied: true,
		Rule:    recoveryRuleName(m, from, target),
	})
}

func resolveActor(run *simulationRun, event TraceEvent, step int) (*actorRuntime, bool) {
	name := event.Actor
	if name == "" && len(run.actors) == 1 {
		name = run.actors[0].spec.Name
	}
	if name == "" {
		run.addViolation(Violation{
			PropertyID: PropertyIDModelConsistent,
			Step:       step,
			Operation:  event.Operation,
			Message:    fmt.Sprintf("%s event has no actor", event.Kind),
		})
		return nil, false
	}
	actor, ok := run.byName[name]
	if !ok {
		run.addViolation(Violation{
			PropertyID: PropertyIDModelConsistent,
			Actor:      name,
			Step:       step,
			Operation:  event.Operation,
			Message:    fmt.Sprintf("%s event references unknown actor %q", event.Kind, name),
		})
		return nil, false
	}
	return actor, true
}

func (r *simulationRun) recordSkipped(step int, event TraceEvent, actor *actorRuntime, reason string, delayed bool) {
	from := ""
	if actor != nil {
		from = actor.state
	}
	r.record(StepResult{
		Step:    step,
		Event:   event,
		Actor:   event.Actor,
		From:    from,
		To:      from,
		Delayed: delayed,
		Skipped: reason,
	})
}

func (r *simulationRun) applyDelayed(step int, pending delayedOp, event TraceEvent) {
	actor, ok := r.byName[pending.actor]
	if !ok {
		r.recordSkipped(step, event, nil, "delayed operation references unknown actor", true)
		return
	}
	tr, ok := findTransition(actor.spec.Machine, actor.state, pending.operation, pending.to)
	if !ok {
		r.recordSkipped(step, event, actor, "delayed operation no longer applicable", true)
		return
	}
	event.Kind = EventOperation
	event.Actor = actor.spec.Name
	event.Operation = tr.Operation
	event.To = tr.To
	if event.Boundary == "" {
		event.Boundary = tr.Boundary
	}
	r.applyTransition(step, actor, tr, event, true)
}

func (r *simulationRun) processDueDelayed(step int, pending []delayedOp) []delayedOp {
	var due, keep []delayedOp
	for _, p := range pending {
		if p.due <= step {
			due = append(due, p)
		} else {
			keep = append(keep, p)
		}
	}
	sort.SliceStable(due, func(i, j int) bool {
		if due[i].due != due[j].due {
			return due[i].due < due[j].due
		}
		return due[i].seq < due[j].seq
	})
	for _, p := range due {
		event := TraceEvent{
			Kind:      EventOperation,
			Actor:     p.actor,
			Operation: p.operation,
			To:        p.to,
			Boundary:  p.boundary,
		}
		r.applyDelayed(step, p, event)
	}
	return keep
}

func (r *simulationRun) snapshot() map[string]ActorSnapshot {
	out := make(map[string]ActorSnapshot, len(r.actors))
	for _, actor := range r.actors {
		identity := make(map[string]string, len(actor.identity))
		for k, v := range actor.identity {
			identity[k] = v
		}
		out[actor.spec.Name] = ActorSnapshot{
			Name:           actor.spec.Name,
			MachineID:      actor.spec.Machine.ID,
			Start:          actor.initial,
			Final:          actor.state,
			Identity:       identity,
			CancelInFlight: actor.cancelInFlight,
		}
	}
	return out
}

// SimulateTrace executes a concrete trace over world and checks the lifecycle
// properties at every step. Events that are not applicable in the current
// state are recorded as skipped no-ops: generated traces only contain valid
// operations, while shrinking may remove earlier events and leave a later
// operation inapplicable.
func SimulateTrace(world World, trace Trace, opts SimulateOptions) Simulation {
	run := prepareSimulation(world, trace.Seed)
	pending := make([]delayedOp, 0, 4)
	for i, event := range trace.Events {
		pending = run.processDueDelayed(i, pending)
		switch event.Kind {
		case EventOperation:
			actor, ok := resolveActor(run, event, i)
			if !ok {
				continue
			}
			tr, ok := findTransition(actor.spec.Machine, actor.state, event.Operation, event.To)
			if !ok {
				run.recordSkipped(i, event, actor, "operation not applicable", false)
				continue
			}
			run.applyTransition(i, actor, tr, event, false)
		case EventCrash:
			pending = nil
			run.record(StepResult{Step: i, Event: event})
		case EventRestart:
			for _, name := range run.recoveryOrder {
				actor := run.byName[name]
				if actor == nil {
					continue
				}
				run.applyRecovery(i, actor, event)
			}
		case EventDuplicate:
			actor, ok := resolveActor(run, event, i)
			if !ok {
				continue
			}
			op := event.Operation
			if op == "" {
				op = run.lastOp[actor.spec.Name]
			}
			if op == "" {
				run.recordSkipped(i, event, actor, "no previous operation to duplicate", false)
				continue
			}
			tr, ok := findTransition(actor.spec.Machine, actor.state, op, event.To)
			if !ok {
				event.Operation = op
				run.recordSkipped(i, event, actor, "duplicate operation not applicable", false)
				continue
			}
			event.Operation = tr.Operation
			event.To = tr.To
			if event.Boundary == "" {
				event.Boundary = tr.Boundary
			}
			run.applyTransition(i, actor, tr, event, false)
		case EventDelay:
			actor, ok := resolveActor(run, event, i)
			if !ok {
				continue
			}
			delay := event.Delay
			if delay < 1 {
				delay = 1
			}
			run.nextDelaySeq++
			pending = append(pending, delayedOp{
				due:       i + delay,
				seq:       run.nextDelaySeq,
				actor:     actor.spec.Name,
				operation: event.Operation,
				to:        event.To,
				boundary:  event.Boundary,
			})
			run.record(StepResult{
				Step:     i,
				Event:    event,
				Actor:    actor.spec.Name,
				From:     actor.state,
				To:       actor.state,
				Deferred: true,
				Skipped:  "delayed",
			})
		default:
			run.addViolation(Violation{
				PropertyID: PropertyIDModelConsistent,
				Step:       i,
				Operation:  event.Operation,
				Message:    fmt.Sprintf("unknown event kind %q", event.Kind),
			})
		}
	}
	run.processDueDelayed(len(trace.Events), pending)
	if opts.RequireCancelConvergence {
		for _, actor := range run.actors {
			if !actor.cancelInFlight {
				continue
			}
			terminals := stateSet(actor.spec.Machine.TerminalStates)
			if terminals[actor.state] {
				continue
			}
			run.addViolation(Violation{
				PropertyID: PropertyIDCancellationConverges,
				Actor:      actor.spec.Name,
				Step:       len(trace.Events),
				Operation:  "cancellation",
				Message:    fmt.Sprintf("cancellation did not reach a terminal state (stuck at %q)", actor.state),
			})
		}
	}
	sim := Simulation{
		Seed:       trace.Seed,
		Steps:      run.steps,
		Actors:     run.snapshot(),
		Violations: run.violations,
	}
	if opts.Check != nil {
		sim.Violations = append(sim.Violations, opts.Check(sim)...)
	}
	return sim
}

// ShrinkFailingTrace greedily removes events while fails continues to hold.
// The returned trace is 1-minimal: removing any single remaining event no
// longer reproduces the failure. Fails is evaluated with opts exactly as the
// caller would evaluate the original trace.
func ShrinkFailingTrace(world World, trace Trace, opts SimulateOptions, fails func(Simulation) bool) (Trace, Simulation, bool) {
	cur := Trace{Seed: trace.Seed, Events: append([]TraceEvent(nil), trace.Events...)}
	curSim := SimulateTrace(world, cur, opts)
	if !fails(curSim) {
		return cur, curSim, false
	}
	for {
		changed := false
		for i := 0; i < len(cur.Events); i++ {
			candidate := Trace{Seed: cur.Seed, Events: make([]TraceEvent, 0, len(cur.Events)-1)}
			candidate.Events = append(candidate.Events, cur.Events[:i]...)
			candidate.Events = append(candidate.Events, cur.Events[i+1:]...)
			sim := SimulateTrace(world, candidate, opts)
			if fails(sim) {
				cur = candidate
				curSim = sim
				changed = true
				break
			}
		}
		if !changed {
			break
		}
	}
	return cur, curSim, true
}

// FormatTrace renders a trace and its violations for failure reports.
func FormatTrace(trace Trace, sim Simulation) string {
	var b strings.Builder
	fmt.Fprintf(&b, "seed=%d events=%d\n", trace.Seed, len(trace.Events))
	for i, ev := range trace.Events {
		fmt.Fprintf(&b, "  %d: %s", i, ev.Kind)
		if ev.Actor != "" {
			fmt.Fprintf(&b, " actor=%s", ev.Actor)
		}
		if ev.Operation != "" {
			fmt.Fprintf(&b, " op=%s", ev.Operation)
		}
		if ev.To != "" {
			fmt.Fprintf(&b, " ->%s", ev.To)
		}
		if ev.Delay > 0 {
			fmt.Fprintf(&b, " delay=%d", ev.Delay)
		}
		if len(ev.Outcomes) > 0 {
			fmt.Fprintf(&b, " outcomes=%v", ev.Outcomes)
		}
		b.WriteByte('\n')
	}
	for _, actor := range sortedActorSnapshots(sim.Actors) {
		fmt.Fprintf(&b, "  actor %s: %s -> %s\n", actor.Name, actor.Start, actor.Final)
	}
	for _, v := range sim.Violations {
		fmt.Fprintf(&b, "  violation: %s\n", v.String())
	}
	return b.String()
}

func sortedActorSnapshots(snaps map[string]ActorSnapshot) []ActorSnapshot {
	out := make([]ActorSnapshot, 0, len(snaps))
	for _, snap := range snaps {
		out = append(out, snap)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}
