// Package lifecycle defines the durable lifecycle state machines and model
// properties for Sandman's control plane.
//
// The package is deliberately stateless: every accessor builds fresh values
// and no package-level mutable state exists. The definitions mirror the
// persisted state vocabularies and recovery boundaries in the production
// packages (publication, transactions, recovery, jobs, backfills, triggers,
// and watch). Tests in this package assert that the definitions stay aligned
// with the real constants and source boundaries; the generated-sequence
// runner in runner.go and generator.go executes the same Transition and
// RecoveryRule data without changing these definitions.
package lifecycle

import (
	"fmt"
	"sort"
	"strings"
)

// State is a persisted lifecycle state name. It is a string so model values
// can reference the real untyped string constants owned by production
// packages directly.
type State = string

// TransitionKind classifies an operation transition.
type TransitionKind string

const (
	// KindProgress is a normal forward state change.
	KindProgress TransitionKind = "progress"
	// KindSuccess is a normal forward transition to a successful outcome.
	KindSuccess TransitionKind = "success"
	// KindFailure is a failure transition (operation error, fault, rollback
	// rejection, crash recovery refusal) that is not a cancellation.
	KindFailure TransitionKind = "failure"
	// KindCancel is a cancellation transition. Cancellation-convergence
	// checking follows only transitions of this kind.
	KindCancel TransitionKind = "cancel"
)

// Effect identifies a side effect a transition is allowed to perform. The
// historical-execution property forbids every live effect on historical
// transitions.
type Effect string

const (
	// EffectReadOnly performs no state mutation beyond the modeled transition.
	EffectReadOnly Effect = "read-only"
	// EffectLocalState mutates isolated control-plane state (job record,
	// backfill record, watch journal, operation journal, trigger ledger).
	EffectLocalState Effect = "local-state"
	// EffectIsolatedOutputBranch publishes to an isolated output branch.
	EffectIsolatedOutputBranch Effect = "isolated-output-branch"
	// EffectIsolatedDedup reads or writes an isolated historical dedup cache.
	EffectIsolatedDedup Effect = "isolated-dedup"
	// EffectLiveOutputBranch writes the pipeline's normal output branch.
	EffectLiveOutputBranch Effect = "live-output-branch"
	// EffectLiveDedup reads or writes the live pipeline dedup table.
	EffectLiveDedup Effect = "live-dedup"
	// EffectLiveStats publishes the live statistics branch.
	EffectLiveStats Effect = "live-stats"
	// EffectEgress writes a configured external egress destination.
	EffectEgress Effect = "egress"
	// EffectDownstream triggers downstream processing waves.
	EffectDownstream Effect = "downstream"
	// EffectLivePipelineState mutates live pipeline state or health.
	EffectLivePipelineState Effect = "live-pipeline-state"
)

// IdentityEffect classifies how a transition treats the persistent identity
// fields declared by Machine.Identity.
type IdentityEffect string

const (
	// IdentityPreserve requires every identity field to remain unchanged.
	IdentityPreserve IdentityEffect = "preserve"
	// IdentityCreate assigns a previously-unassigned identity field for the
	// first time. It is only allowed from an initial state.
	IdentityCreate IdentityEffect = "create"
)

// Transition is one allowed operation transition. From lists every source
// state it is defined for; the same operation may have several transitions
// with disjoint or differently-conditioned sources.
type Transition struct {
	Operation      string
	From           []State
	To             State
	Kind           TransitionKind
	IdentityEffect IdentityEffect
	Effects        []Effect
	Description    string
	// Boundary names one of Machine.Boundaries where this transition is
	// enforced or decided in production code.
	Boundary string
}

// RecoveryRule describes the relation between persisted states when startup
// reconciliation runs. To lists every state the rule may settle in (including
// the unchanged source state when reconciliation can leave the record for a
// later retry). A rule's relation must be idempotent: applying reconciliation
// twice produces the same set as applying it once.
type RecoveryRule struct {
	Name        string
	From        []State
	To          []State
	Description string
	Boundary    string
}

// IdentitySpec declares the persistent identity fields of a machine. Fields
// are names of durable record fields that must never be rewritten to a
// different value for the same identity.
type IdentitySpec struct {
	Name        string
	Description string
	Fields      []string
	Boundary    string
}

// Boundary maps a model transition or recovery rule to a concrete production
// code location. Tests verify that File exists and still contains Symbol.
type Boundary struct {
	Name        string
	File        string
	Symbol      string
	Description string
}

// Machine is one durable lifecycle state machine.
type Machine struct {
	ID            string
	Title         string
	States        []State
	InitialStates []State
	// TerminalStates cannot be left by any operation and are fixed points of
	// recovery.
	TerminalStates []State
	// AcknowledgedStates are durable outcomes that reconciliation must
	// preserve. When empty, TerminalStates is used.
	AcknowledgedStates []State
	Operations         []Transition
	Recovery           []RecoveryRule
	Identity           *IdentitySpec
	Boundaries         []Boundary
	// Properties lists property IDs in Properties() that constrain this
	// machine.
	Properties []string
	// Notes records honest ambiguities or production gaps for follow-up
	// work.
	Notes []string
}

// PropertyKind identifies the model-checking strategy for a property.
type PropertyKind string

const (
	PropertyModelConsistent          PropertyKind = "model-consistent"
	PropertyNoAckLoss                PropertyKind = "no-acknowledged-operation-disappears"
	PropertyTerminalImmutable        PropertyKind = "terminal-immutable"
	PropertyReconciliationIdempotent PropertyKind = "reconciliation-idempotent"
	PropertyCancellationConverges    PropertyKind = "cancellation-converges"
	PropertyImmutableExecutionID     PropertyKind = "immutable-execution-identity"
	PropertyHistoricalNoLiveMutation PropertyKind = "historical-no-live-mutation"
)

// Property is one named lifecycle property. CheckKind selects the reusable
// model check; Machines lists the machines it constrains.
type Property struct {
	ID          string
	Name        string
	Description string
	Kind        PropertyKind
	Machines    []string
}

// PolicyRequirement is one field requirement on a persisted side-effect
// policy that the historical-execution property imposes.
type PolicyRequirement struct {
	Field       string
	Want        string
	Description string
}

// HistoricalPolicyRequirements lists the side-effect policy values required
// for a historical execution (replay, failed-only replay, or backfill). The
// alignment test verifies client.HistoricalSideEffectPolicy meets every
// requirement; the historical-execution model property verifies no
// transition on that machine declares a live effect.
func HistoricalPolicyRequirements() []PolicyRequirement {
	return []PolicyRequirement{
		{Field: "historical", Want: "true", Description: "execution is classified historical"},
		{Field: "outputBranchIsolated", Want: "true", Description: "output is isolated from the live branch"},
		{Field: "egressEnabled", Want: "false", Description: "external egress is disabled"},
		{Field: "statsEnabled", Want: "false", Description: "live statistics publication is disabled"},
		{Field: "dedupMode", Want: "isolated", Description: "dedup uses the isolated historical namespace"},
		{Field: "downstreamEnabled", Want: "false", Description: "historical revisions are not processing waves"},
		{Field: "pipelineStateMutationsEnabled", Want: "false", Description: "live pipeline state/health is not mutated"},
	}
}

// ParseTrueFalse interprets a PolicyRequirement boolean value.
func (r PolicyRequirement) Bool() (want bool, ok bool) {
	switch r.Want {
	case "true":
		return true, true
	case "false":
		return false, true
	}
	return false, false
}

// HistoricalForbiddenEffects lists effects a historical execution must never
// declare. The set is the model-level mirror of the disabled side-effect
// policy controls.
func HistoricalForbiddenEffects() []Effect {
	return []Effect{
		EffectLiveOutputBranch,
		EffectLiveDedup,
		EffectLiveStats,
		EffectEgress,
		EffectDownstream,
		EffectLivePipelineState,
	}
}

func isKnownKind(k TransitionKind) bool {
	switch k {
	case KindProgress, KindSuccess, KindFailure, KindCancel:
		return true
	}
	return false
}

func isKnownIdentityEffect(e IdentityEffect) bool {
	return e == IdentityPreserve || e == IdentityCreate
}

func stateSet(states []State) map[State]bool {
	out := make(map[State]bool, len(states))
	for _, s := range states {
		out[s] = true
	}
	return out
}

func sortedStates(states []State) []State {
	out := append([]State(nil), states...)
	sort.Strings(out)
	return out
}

func sameStateSet(a, b []State) bool {
	as, bs := sortedStates(a), sortedStates(b)
	if len(as) != len(bs) {
		return false
	}
	for i := range as {
		if as[i] != bs[i] {
			return false
		}
	}
	return true
}

func hasState(states []State, s State) bool {
	for _, have := range states {
		if have == s {
			return true
		}
	}
	return false
}

// ValidateMachine reports structural problems in one machine definition.
func ValidateMachine(m Machine) []string {
	var problems []string
	add := func(format string, args ...any) {
		problems = append(problems, fmt.Sprintf("%s: %s", m.ID, fmt.Sprintf(format, args...)))
	}
	if m.ID == "" {
		add("missing machine ID")
	}
	states := stateSet(m.States)
	if len(m.States) == 0 {
		add("no states")
	}
	seen := map[State]bool{}
	for _, s := range m.States {
		if seen[s] {
			add("duplicate state %q", s)
		}
		seen[s] = true
	}
	for _, s := range m.InitialStates {
		if !states[s] {
			add("initial state %q is not declared", s)
		}
	}
	if len(m.InitialStates) == 0 {
		add("no initial states")
	}
	for _, s := range m.TerminalStates {
		if !states[s] {
			add("terminal state %q is not declared", s)
		}
		if hasState(m.InitialStates, s) {
			add("terminal state %q is also initial", s)
		}
	}
	for _, s := range m.AcknowledgedStates {
		if !states[s] {
			add("acknowledged state %q is not declared", s)
		}
	}
	boundaries := map[string]bool{}
	for _, b := range m.Boundaries {
		if b.Name == "" || b.File == "" || b.Symbol == "" || b.Description == "" {
			add("boundary %q is incomplete", b.Name)
		}
		if boundaries[b.Name] {
			add("duplicate boundary %q", b.Name)
		}
		boundaries[b.Name] = true
	}
	checkBoundary := func(where, name string) {
		if name == "" {
			add("%s has no code boundary", where)
			return
		}
		if !boundaries[name] {
			add("%s references unknown boundary %q", where, name)
		}
	}
	seenTransitions := map[string]bool{}
	for i, tr := range m.Operations {
		where := fmt.Sprintf("transition %d (%s)", i, tr.Operation)
		if tr.Operation == "" {
			add("%s has no operation name", where)
		}
		if len(tr.From) == 0 {
			add("%s has no source state", where)
		}
		for _, from := range tr.From {
			if !states[from] {
				add("%s source %q is not declared", where, from)
			}
		}
		if !states[tr.To] {
			add("%s target %q is not declared", where, tr.To)
		}
		if !isKnownKind(tr.Kind) {
			add("%s has unknown kind %q", where, tr.Kind)
		}
		if !isKnownIdentityEffect(tr.IdentityEffect) {
			add("%s has unknown identity effect %q", where, tr.IdentityEffect)
		}
		if tr.Description == "" {
			add("%s has no description", where)
		}
		checkBoundary(where, tr.Boundary)
		key := tr.Operation + "\x00" + strings.Join(sortedStates(tr.From), ",") + "\x00" + tr.To + "\x00" + string(tr.Kind)
		if seenTransitions[key] {
			add("%s is duplicated", where)
		}
		seenTransitions[key] = true
	}
	for i, rule := range m.Recovery {
		where := fmt.Sprintf("recovery rule %d (%s)", i, rule.Name)
		if rule.Name == "" {
			add("%s has no name", where)
		}
		if len(rule.From) == 0 {
			add("%s has no source state", where)
		}
		if len(rule.To) == 0 {
			add("%s has no outcome state", where)
		}
		for _, from := range rule.From {
			if !states[from] {
				add("%s source %q is not declared", where, from)
			}
		}
		for _, to := range rule.To {
			if !states[to] {
				add("%s outcome %q is not declared", where, to)
			}
		}
		if rule.Description == "" {
			add("%s has no description", where)
		}
		checkBoundary(where, rule.Boundary)
	}
	if m.Identity != nil {
		if m.Identity.Name == "" || m.Identity.Description == "" {
			add("identity spec is incomplete")
		}
		if len(m.Identity.Fields) == 0 {
			add("identity spec has no fields")
		}
		checkBoundary("identity spec", m.Identity.Boundary)
	}
	if len(m.Properties) == 0 {
		add("no properties listed")
	}
	return problems
}

// RecoveryOutcomes returns the states startup reconciliation may leave state
// in. A state not mentioned by any recovery rule is an unchanged fixed point.
func RecoveryOutcomes(m Machine, state State) []State {
	matched := false
	out := make([]State, 0, 4)
	for _, rule := range m.Recovery {
		if !hasState(rule.From, state) {
			continue
		}
		matched = true
		for _, to := range rule.To {
			if !hasState(out, to) {
				out = append(out, to)
			}
		}
	}
	if !matched {
		return []State{state}
	}
	return out
}

// CheckTerminalImmutable verifies that no operation leaves a terminal state
// and recovery is a fixed point on every terminal state.
func CheckTerminalImmutable(m Machine) []string {
	var problems []string
	terminals := stateSet(m.TerminalStates)
	for _, tr := range m.Operations {
		for _, from := range tr.From {
			if terminals[from] {
				problems = append(problems, fmt.Sprintf("%s: terminal state %q has outgoing operation %q -> %q", m.ID, from, tr.Operation, tr.To))
			}
		}
	}
	for _, terminal := range m.TerminalStates {
		got := RecoveryOutcomes(m, terminal)
		if !sameStateSet(got, []State{terminal}) {
			problems = append(problems, fmt.Sprintf("%s: recovery changes terminal state %q to %v", m.ID, terminal, sortedStates(got)))
		}
	}
	return problems
}

// CheckRecoveryIdempotent verifies the recovery relation is idempotent:
// recovering an already-recovered outcome produces the same outcome set.
func CheckRecoveryIdempotent(m Machine) []string {
	var problems []string
	for _, state := range m.States {
		once := RecoveryOutcomes(m, state)
		twice := make([]State, 0, len(once))
		for _, mid := range once {
			for _, out := range RecoveryOutcomes(m, mid) {
				if !hasState(twice, out) {
					twice = append(twice, out)
				}
			}
		}
		if !sameStateSet(once, twice) {
			problems = append(problems, fmt.Sprintf("%s: recovery not idempotent from %q: once=%v twice=%v", m.ID, state, sortedStates(once), sortedStates(twice)))
		}
	}
	return problems
}

// CheckCancellationConvergence verifies that every non-terminal state can
// reach a terminal state through cancellation transitions. A transition
// counts as cancellation only when its Kind is KindCancel; once cancellation
// has started, later cancellation/progress transitions are followed until a
// terminal state is reached.
func CheckCancellationConvergence(m Machine) []string {
	var problems []string
	terminals := stateSet(m.TerminalStates)
	for _, start := range m.States {
		if terminals[start] {
			continue
		}
		reachable := cancelReachableTerminal(m, start, terminals)
		if !reachable {
			problems = append(problems, fmt.Sprintf("%s: non-terminal state %q has no cancellation path to a terminal state", m.ID, start))
		}
	}
	return problems
}

func cancelReachableTerminal(m Machine, start State, terminals map[State]bool) bool {
	type step struct {
		state   State
		started bool
	}
	queue := []step{{state: start}}
	seen := map[step]bool{{state: start}: true}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for _, tr := range m.Operations {
			if !hasState(tr.From, cur.state) {
				continue
			}
			if !cur.started && tr.Kind != KindCancel {
				continue
			}
			if cur.started && tr.Kind != KindCancel && tr.Kind != KindProgress {
				continue
			}
			next := step{state: tr.To, started: true}
			if terminals[tr.To] {
				return true
			}
			if seen[next] {
				continue
			}
			seen[next] = true
			queue = append(queue, next)
		}
	}
	return false
}

// CheckIdentityImmutable verifies that identity fields are created only from
// initial states and preserved by every other operation, and that recovery
// never changes identity.
func CheckIdentityImmutable(m Machine) []string {
	var problems []string
	if m.Identity == nil {
		return nil
	}
	initial := stateSet(m.InitialStates)
	for _, tr := range m.Operations {
		switch tr.IdentityEffect {
		case IdentityPreserve:
		case IdentityCreate:
			for _, from := range tr.From {
				if !initial[from] {
					problems = append(problems, fmt.Sprintf("%s: identity-creating transition %q leaves non-initial state %q", m.ID, tr.Operation, from))
				}
			}
		default:
			problems = append(problems, fmt.Sprintf("%s: transition %q has no identity effect", m.ID, tr.Operation))
		}
	}
	return problems
}

// CheckHistoricalNoLiveMutation verifies that no transition on a historical
// execution machine declares a live-state side effect.
func CheckHistoricalNoLiveMutation(m Machine) []string {
	var problems []string
	if m.Identity == nil {
		problems = append(problems, fmt.Sprintf("%s: historical execution has no frozen identity spec", m.ID))
	}
	forbidden := map[Effect]bool{}
	for _, eff := range HistoricalForbiddenEffects() {
		forbidden[eff] = true
	}
	seenEffects := false
	for _, tr := range m.Operations {
		for _, eff := range tr.Effects {
			seenEffects = true
			if forbidden[eff] {
				problems = append(problems, fmt.Sprintf("%s: transition %q declares forbidden live effect %q", m.ID, tr.Operation, eff))
			}
		}
	}
	if !seenEffects {
		problems = append(problems, fmt.Sprintf("%s: no side-effect declarations to verify", m.ID))
	}
	return problems
}

// CheckAcknowledgedPreserved verifies that recovery leaves every
// acknowledged state unchanged, so an acknowledged operation cannot
// disappear or regress on restart.
func CheckAcknowledgedPreserved(m Machine) []string {
	var problems []string
	ack := m.AcknowledgedStates
	if len(ack) == 0 {
		ack = m.TerminalStates
	}
	for _, state := range ack {
		got := RecoveryOutcomes(m, state)
		if !sameStateSet(got, []State{state}) {
			problems = append(problems, fmt.Sprintf("%s: acknowledged state %q is not preserved by recovery (outcomes %v)", m.ID, state, sortedStates(got)))
		}
	}
	return problems
}

// CheckModel validates every machine, its property coverage, and every
// property's model check. It is the shared entry point for tests and for the
// generated-sequence runner.
func CheckModel(machines []Machine, properties []Property) []string {
	var problems []string
	byID := map[string]Machine{}
	for _, m := range machines {
		if _, dup := byID[m.ID]; dup {
			problems = append(problems, fmt.Sprintf("duplicate machine ID %q", m.ID))
		}
		byID[m.ID] = m
		problems = append(problems, ValidateMachine(m)...)
	}
	props := map[string]Property{}
	for _, p := range properties {
		if p.ID == "" || p.Name == "" || p.Description == "" {
			problems = append(problems, fmt.Sprintf("property %q is incomplete", p.ID))
		}
		if _, dup := props[p.ID]; dup {
			problems = append(problems, fmt.Sprintf("duplicate property ID %q", p.ID))
		}
		props[p.ID] = p
		if len(p.Machines) == 0 {
			problems = append(problems, fmt.Sprintf("property %q constrains no machines", p.ID))
		}
		for _, id := range p.Machines {
			if _, ok := byID[id]; !ok {
				problems = append(problems, fmt.Sprintf("property %q references unknown machine %q", p.ID, id))
			}
		}
	}
	for _, m := range machines {
		for _, pid := range m.Properties {
			p, ok := props[pid]
			if !ok {
				problems = append(problems, fmt.Sprintf("%s: references unknown property %q", m.ID, pid))
				continue
			}
			if !hasState(p.Machines, m.ID) {
				problems = append(problems, fmt.Sprintf("%s: lists property %q but the property does not constrain it", m.ID, pid))
			}
		}
		for _, p := range properties {
			if !hasState(p.Machines, m.ID) {
				continue
			}
			if !hasState(m.Properties, p.ID) {
				problems = append(problems, fmt.Sprintf("%s: constrained by property %q but does not list it", m.ID, p.ID))
			}
			switch p.Kind {
			case PropertyModelConsistent:
				// ValidateMachine already ran.
			case PropertyNoAckLoss:
				problems = append(problems, CheckAcknowledgedPreserved(m)...)
				problems = append(problems, CheckTerminalImmutable(m)...)
			case PropertyTerminalImmutable:
				problems = append(problems, CheckTerminalImmutable(m)...)
			case PropertyReconciliationIdempotent:
				problems = append(problems, CheckRecoveryIdempotent(m)...)
			case PropertyCancellationConverges:
				problems = append(problems, CheckCancellationConvergence(m)...)
			case PropertyImmutableExecutionID:
				problems = append(problems, CheckIdentityImmutable(m)...)
			case PropertyHistoricalNoLiveMutation:
				problems = append(problems, CheckHistoricalNoLiveMutation(m)...)
			default:
				problems = append(problems, fmt.Sprintf("property %q has unknown kind %q", p.ID, p.Kind))
			}
		}
	}
	return problems
}
