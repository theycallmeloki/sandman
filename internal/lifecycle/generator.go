package lifecycle

import (
	"fmt"
	"sort"
	"strings"
	"time"
)

// DefaultMaxSteps is the default per-trace event bound for generation.
const DefaultMaxSteps = 32

// Stop reasons reported by GenerateTrace.
const (
	StopMaxSteps           = "max-steps"
	StopDuration           = "duration"
	StopViolation          = "violation"
	StopNoApplicableAction = "no-applicable-action"
)

// GenerateConfig bounds and shapes one generated trace.
type GenerateConfig struct {
	Seed                 uint64
	MaxSteps             int
	MaxDuration          time.Duration
	Faults               FaultProfile
	ConvergeCancellation bool
	Check                func(Simulation) []Violation
}

// GenerationResult is a generated trace and its final simulation.
type GenerationResult struct {
	Trace      Trace
	Simulation Simulation
	StopReason string
}

// CampaignConfig runs a bounded set of seeds against one world.
type CampaignConfig struct {
	Seeds                []uint64
	MaxSteps             int
	MaxDuration          time.Duration
	Faults               FaultProfile
	ConvergeCancellation bool
	Check                func(Simulation) []Violation
}

// CampaignReport summarizes a campaign run. On the first violation the
// failing trace and simulation are retained for shrinking and reporting.
type CampaignReport struct {
	TracesRun              int
	Steps                  int
	Faults                 map[EventKind]int
	Violations             []Violation
	FirstFailingTrace      *Trace
	FirstFailingSimulation *Simulation
	// FirstFailingSeed is the seed of the first failing trace.
	FirstFailingSeed uint64
	// FirstFailingIteration is the one-based position of the failing seed in
	// CampaignConfig.Seeds (or the default single-seed list).
	FirstFailingIteration int
	Truncated             bool
	Duration              time.Duration
}

// HasViolations reports whether the campaign observed any property violation.
func (r CampaignReport) HasViolations() bool {
	return len(r.Violations) > 0
}

// prng is a small SplitMix64 generator. It is implemented locally so seed
// reproducibility does not depend on the Go standard library's rand algorithms.
type prng struct {
	state uint64
}

func newPRNG(seed uint64) *prng {
	if seed == 0 {
		seed = 0x9e3779b97f4a7c15
	}
	return &prng{state: seed}
}

func (p *prng) next() uint64 {
	p.state += 0x9e3779b97f4a7c15
	z := p.state
	z = (z ^ (z >> 30)) * 0xbf58476d1ce4e5b9
	z = (z ^ (z >> 27)) * 0x94d049bb133111eb
	return z ^ (z >> 31)
}

func (p *prng) intn(n int) int {
	if n <= 1 {
		return 0
	}
	return int(p.next() % uint64(n))
}

type transitionCandidate struct {
	actorName string
	machine   Machine
	tr        Transition
}

func allCandidates(world World, sim Simulation) []transitionCandidate {
	var out []transitionCandidate
	for _, spec := range world.Actors {
		snap, ok := sim.Actors[spec.Name]
		if !ok {
			continue
		}
		for _, tr := range spec.Machine.Operations {
			if hasState(tr.From, snap.Final) {
				out = append(out, transitionCandidate{
					actorName: spec.Name,
					machine:   spec.Machine,
					tr:        tr,
				})
			}
		}
	}
	return out
}

func filterCandidates(cands []transitionCandidate, cfg GenerateConfig, step, maxSteps, delay int) []transitionCandidate {
	if !cfg.ConvergeCancellation {
		return cands
	}
	remaining := maxSteps - (step + 1)
	if delay > 0 {
		remaining = maxSteps - (step + delay)
	}
	out := make([]transitionCandidate, 0, len(cands))
	for _, cand := range cands {
		if cand.tr.Kind == KindCancel && !hasState(cand.machine.TerminalStates, cand.tr.To) {
			d := cancelDistance(cand.machine, cand.tr.To)
			if d >= 0 && d > remaining {
				continue
			}
		}
		out = append(out, cand)
	}
	return out
}

func drainCandidates(all []transitionCandidate, sim Simulation) []transitionCandidate {
	inFlight := map[string]bool{}
	for name, snap := range sim.Actors {
		if snap.CancelInFlight {
			inFlight[name] = true
		}
	}
	var best []transitionCandidate
	bestDistance := -1
	for _, cand := range all {
		if !inFlight[cand.actorName] {
			continue
		}
		if cand.tr.Kind != KindCancel && cand.tr.Kind != KindProgress {
			continue
		}
		d := cancelDistance(cand.machine, cand.tr.To)
		if d < 0 {
			d = 1 << 30
		}
		if bestDistance == -1 || d < bestDistance {
			best = []transitionCandidate{cand}
			bestDistance = d
		} else if d == bestDistance {
			best = append(best, cand)
		}
	}
	return best
}

func lastBoundary(sim Simulation) string {
	for i := len(sim.Steps) - 1; i >= 0; i-- {
		if sim.Steps[i].Event.Boundary != "" {
			return sim.Steps[i].Event.Boundary
		}
	}
	return ""
}

func chooseEvent(world World, sim Simulation, trace Trace, rng *prng, faults FaultProfile, cfg GenerateConfig, step, maxSteps int) (TraceEvent, bool) {
	all := allCandidates(world, sim)
	draining := false
	if cfg.ConvergeCancellation {
		for _, snap := range sim.Actors {
			if snap.CancelInFlight {
				draining = true
				break
			}
		}
	}
	if draining {
		drain := drainCandidates(all, sim)
		if len(drain) == 0 {
			return TraceEvent{}, false
		}
		cand := drain[rng.intn(len(drain))]
		return TraceEvent{
			Kind:      EventOperation,
			Actor:     cand.actorName,
			Operation: cand.tr.Operation,
			To:        cand.tr.To,
			Boundary:  cand.tr.Boundary,
		}, true
	}

	opCandidates := filterCandidates(all, cfg, step, maxSteps, 0)
	lastOps := map[string]string{}
	for _, st := range sim.Steps {
		if st.Applied && st.Event.Operation != "" && st.Actor != "" {
			lastOps[st.Actor] = st.Event.Operation
		}
	}
	dupAvailable := len(lastOps) > 0 || len(opCandidates) > 0

	type weightedKind struct {
		kind   EventKind
		weight int
	}
	candidates := []weightedKind{
		{EventOperation, faults.Operation},
		{EventCrash, faults.Crash},
		{EventRestart, faults.Restart},
		{EventDuplicate, faults.Duplicate},
		{EventDelay, faults.Delay},
	}
	available := make([]weightedKind, 0, len(candidates))
	total := 0
	for _, wk := range candidates {
		if wk.weight <= 0 {
			continue
		}
		switch wk.kind {
		case EventOperation, EventDelay:
			if len(opCandidates) == 0 {
				continue
			}
		case EventDuplicate:
			if !dupAvailable {
				continue
			}
		case EventCrash, EventRestart:
		default:
			continue
		}
		available = append(available, wk)
		total += wk.weight
	}
	if total == 0 {
		if len(opCandidates) == 0 {
			return TraceEvent{}, false
		}
		available = []weightedKind{{EventOperation, 1}}
		total = 1
	}
	n := rng.intn(total)
	kind := available[0].kind
	for _, wk := range available {
		if n < wk.weight {
			kind = wk.kind
			break
		}
		n -= wk.weight
	}

	switch kind {
	case EventOperation:
		cand := opCandidates[rng.intn(len(opCandidates))]
		return TraceEvent{
			Kind:      EventOperation,
			Actor:     cand.actorName,
			Operation: cand.tr.Operation,
			To:        cand.tr.To,
			Boundary:  cand.tr.Boundary,
		}, true
	case EventCrash:
		return TraceEvent{Kind: EventCrash, Boundary: lastBoundary(sim)}, true
	case EventRestart:
		order, _ := recoveryOrder(world)
		byName := map[string]ActorSpec{}
		for _, spec := range world.Actors {
			byName[spec.Name] = spec
		}
		outcomes := make([]ActorOutcome, 0, len(order))
		for _, name := range order {
			spec, ok := byName[name]
			if !ok {
				continue
			}
			current := sim.Actors[name].Final
			choices := RecoveryOutcomes(spec.Machine, current)
			if len(choices) == 0 {
				choices = []State{current}
			}
			outcomes = append(outcomes, ActorOutcome{
				Actor: name,
				State: choices[rng.intn(len(choices))],
			})
		}
		return TraceEvent{Kind: EventRestart, Outcomes: outcomes}, true
	case EventDuplicate:
		if len(lastOps) == 0 {
			cand := opCandidates[rng.intn(len(opCandidates))]
			return TraceEvent{
				Kind:      EventDuplicate,
				Actor:     cand.actorName,
				Operation: cand.tr.Operation,
			}, true
		}
		names := make([]string, 0, len(lastOps))
		for name := range lastOps {
			names = append(names, name)
		}
		sort.Strings(names)
		name := names[rng.intn(len(names))]
		return TraceEvent{
			Kind:      EventDuplicate,
			Actor:     name,
			Operation: lastOps[name],
		}, true
	case EventDelay:
		delay := 1 + rng.intn(3)
		delayCandidates := filterCandidates(all, cfg, step, maxSteps, delay)
		if len(delayCandidates) == 0 {
			delayCandidates = opCandidates
			delay = 1
		}
		if len(delayCandidates) == 0 {
			return TraceEvent{}, false
		}
		cand := delayCandidates[rng.intn(len(delayCandidates))]
		return TraceEvent{
			Kind:      EventDelay,
			Actor:     cand.actorName,
			Operation: cand.tr.Operation,
			To:        cand.tr.To,
			Delay:     delay,
			Boundary:  cand.tr.Boundary,
		}, true
	default:
		return TraceEvent{}, false
	}
}

// GenerateTrace deterministically generates a valid operation/fault sequence
// for world from cfg.Seed. It regenerates from an empty trace with the same
// seed reproducibly. Generation stops at MaxSteps, MaxDuration (when set), on
// the first violation, or when no valid action remains.
func GenerateTrace(world World, cfg GenerateConfig) GenerationResult {
	maxSteps := cfg.MaxSteps
	if maxSteps <= 0 {
		maxSteps = DefaultMaxSteps
	}
	start := time.Now()
	var deadline time.Time
	if cfg.MaxDuration > 0 {
		deadline = start.Add(cfg.MaxDuration)
	}
	rng := newPRNG(cfg.Seed)
	trace := Trace{Seed: cfg.Seed}
	stop := StopMaxSteps
	for len(trace.Events) < maxSteps {
		if !deadline.IsZero() && !time.Now().Before(deadline) {
			stop = StopDuration
			break
		}
		sim := SimulateTrace(world, trace, SimulateOptions{Check: cfg.Check})
		if len(sim.Violations) > 0 {
			stop = StopViolation
			break
		}
		ev, ok := chooseEvent(world, sim, trace, rng, cfg.Faults, cfg, len(trace.Events), maxSteps)
		if !ok {
			stop = StopNoApplicableAction
			break
		}
		trace.Events = append(trace.Events, ev)
	}
	finalSim := SimulateTrace(world, trace, SimulateOptions{RequireCancelConvergence: cfg.ConvergeCancellation, Check: cfg.Check})
	if stop != StopDuration && stop != StopViolation && len(finalSim.Violations) > 0 {
		stop = StopViolation
	}
	return GenerationResult{
		Trace:      trace,
		Simulation: finalSim,
		StopReason: stop,
	}
}

// RunCampaign generates and simulates traces for each seed, stopping at the
// first violation or when the runtime budget is exhausted.
func RunCampaign(world World, cfg CampaignConfig) CampaignReport {
	report := CampaignReport{Faults: map[EventKind]int{}}
	start := time.Now()
	var deadline time.Time
	if cfg.MaxDuration > 0 {
		deadline = start.Add(cfg.MaxDuration)
	}
	seeds := cfg.Seeds
	if len(seeds) == 0 {
		seeds = []uint64{1}
	}
	maxSteps := cfg.MaxSteps
	if maxSteps <= 0 {
		maxSteps = DefaultMaxSteps
	}
	for i, seed := range seeds {
		if !deadline.IsZero() && !time.Now().Before(deadline) {
			report.Truncated = true
			break
		}
		genCfg := GenerateConfig{
			Seed:                 seed,
			MaxSteps:             maxSteps,
			Faults:               cfg.Faults,
			ConvergeCancellation: cfg.ConvergeCancellation,
			Check:                cfg.Check,
		}
		if !deadline.IsZero() {
			remaining := time.Until(deadline)
			if remaining <= 0 {
				report.Truncated = true
				break
			}
			genCfg.MaxDuration = remaining
		}
		res := GenerateTrace(world, genCfg)
		report.TracesRun++
		report.Steps += len(res.Trace.Events)
		for _, ev := range res.Trace.Events {
			switch ev.Kind {
			case EventCrash, EventRestart, EventDuplicate, EventDelay:
				report.Faults[ev.Kind]++
			}
		}
		if len(res.Simulation.Violations) > 0 {
			report.Violations = append(report.Violations, res.Simulation.Violations...)
			report.FirstFailingSeed = seed
			report.FirstFailingIteration = i + 1
			tr := res.Trace
			sim := res.Simulation
			report.FirstFailingTrace = &tr
			report.FirstFailingSimulation = &sim
			break
		}
		if res.StopReason == StopDuration {
			report.Truncated = true
			break
		}
	}
	report.Duration = time.Since(start)
	return report
}

// FormatCampaignFailure renders a failing campaign report for test logs and
// CI output. It identifies the failing seed and iteration, reproduces the
// shrunk 1-minimal trace, and prints the environment needed to rerun that
// trace. It returns an empty string when the report has no violations.
func FormatCampaignFailure(world World, cfg CampaignConfig, report CampaignReport) string {
	if !report.HasViolations() {
		return ""
	}
	var b strings.Builder
	seed := report.FirstFailingSeed
	iteration := report.FirstFailingIteration
	if report.FirstFailingTrace != nil {
		seed = report.FirstFailingTrace.Seed
	}
	fmt.Fprintf(&b, "campaign failure: seed=%d iteration=%d traces=%d steps=%d faults=%v\n",
		seed, iteration, report.TracesRun, report.Steps, report.Faults)
	maxSteps := cfg.MaxSteps
	if maxSteps <= 0 {
		maxSteps = DefaultMaxSteps
	}
	fmt.Fprintf(&b, "reproduce: SANDMAN_LIFECYCLE_SEEDS=%d SANDMAN_LIFECYCLE_MAX_STEPS=%d rerun the same test\n", seed, maxSteps)
	if report.FirstFailingTrace == nil || report.FirstFailingSimulation == nil {
		for _, v := range report.Violations {
			fmt.Fprintf(&b, "  violation: %s\n", v.String())
		}
		return b.String()
	}
	b.WriteString("original trace:\n")
	b.WriteString(FormatTrace(*report.FirstFailingTrace, *report.FirstFailingSimulation))
	opts := SimulateOptions{RequireCancelConvergence: cfg.ConvergeCancellation, Check: cfg.Check}
	writeMinimizedTrace(&b, world, *report.FirstFailingTrace, opts)
	return b.String()
}

// FormatGenerationFailure renders a failing generated trace with its seed,
// original events, and 1-minimal shrink. It returns an empty string when res
// has no violations.
func FormatGenerationFailure(world World, cfg GenerateConfig, res GenerationResult) string {
	if len(res.Simulation.Violations) == 0 {
		return ""
	}
	var b strings.Builder
	maxSteps := cfg.MaxSteps
	if maxSteps <= 0 {
		maxSteps = DefaultMaxSteps
	}
	fmt.Fprintf(&b, "generation failure: seed=%d events=%d stop=%s\n", cfg.Seed, len(res.Trace.Events), res.StopReason)
	fmt.Fprintf(&b, "reproduce: SANDMAN_LIFECYCLE_SEEDS=%d SANDMAN_LIFECYCLE_MAX_STEPS=%d rerun the same test\n", cfg.Seed, maxSteps)
	b.WriteString("original trace:\n")
	b.WriteString(FormatTrace(res.Trace, res.Simulation))
	opts := SimulateOptions{RequireCancelConvergence: cfg.ConvergeCancellation, Check: cfg.Check}
	writeMinimizedTrace(&b, world, res.Trace, opts)
	return b.String()
}

func writeMinimizedTrace(b *strings.Builder, world World, trace Trace, opts SimulateOptions) {
	shrunk, shrunkSim, found := ShrinkFailingTrace(world, trace, opts, func(sim Simulation) bool {
		return len(sim.Violations) > 0
	})
	if !found {
		b.WriteString("minimized trace: unavailable (failure did not reproduce on replay)\n")
		return
	}
	fmt.Fprintf(b, "minimized trace: events=%d (from %d)\n", len(shrunk.Events), len(trace.Events))
	b.WriteString(FormatTrace(shrunk, shrunkSim))
}
