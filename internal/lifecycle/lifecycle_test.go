package lifecycle

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"sandman/client"
	"sandman/internal/jobs"
	"sandman/internal/publication"
	"sandman/internal/recovery"
	"sandman/internal/transactions"
)

func repoFile(t *testing.T, rel string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", filepath.FromSlash(rel)))
	if err != nil {
		t.Fatalf("read repository file %s: %v", rel, err)
	}
	return string(b)
}

func TestModelDefinitionsAreConsistentAndCovered(t *testing.T) {
	problems := CheckModel(Machines(), Properties())
	if len(problems) > 0 {
		t.Fatalf("lifecycle model violations:\n%s", strings.Join(problems, "\n"))
	}
}

func TestDefinitionsAreDeterministicAndStateless(t *testing.T) {
	first := Machines()
	second := Machines()
	if !reflect.DeepEqual(first, second) {
		t.Fatal("Machines() is not deterministic across calls")
	}
	if len(first) == 0 || len(first[0].States) == 0 {
		t.Fatal("expected non-empty machine definitions")
	}
	original := first[0].States[0]
	first[0].States[0] = "mutated-by-caller"
	again := Machines()
	if again[0].States[0] != original {
		t.Fatalf("Machines() shares mutable state: got %q want %q", again[0].States[0], original)
	}
	p1 := Properties()
	p2 := Properties()
	if !reflect.DeepEqual(p1, p2) {
		t.Fatal("Properties() is not deterministic across calls")
	}
	if len(p1) == 0 {
		t.Fatal("expected non-empty property definitions")
	}
	p1[0].Machines[0] = "mutated"
	if Properties()[0].Machines[0] == "mutated" {
		t.Fatal("Properties() shares mutable state")
	}
}

func TestBoundariesReferenceExistingCode(t *testing.T) {
	for _, m := range Machines() {
		if len(m.Boundaries) == 0 {
			t.Errorf("%s: no code boundaries recorded", m.ID)
		}
		for _, b := range m.Boundaries {
			body := repoFile(t, b.File)
			if !strings.Contains(body, b.Symbol) {
				t.Errorf("%s: boundary %q symbol %q not found in %s", m.ID, b.Name, b.Symbol, b.File)
			}
		}
	}
}

func TestMachineStatesAlignWithRealConstants(t *testing.T) {
	statesOf := func(id string) []State {
		t.Helper()
		m, ok := MachineByID(id)
		if !ok {
			t.Fatalf("machine %q not found", id)
		}
		return m.States
	}
	requireStates := func(id string, want ...State) {
		t.Helper()
		have := stateSet(statesOf(id))
		for _, s := range want {
			if !have[s] {
				t.Errorf("%s: missing real constant state %q (states=%v)", id, s, sortedStates(statesOf(id)))
			}
		}
	}

	requireStates(MachinePublicationDelivery,
		publicationDeliveryLegacy,
		publication.StatePending,
		publication.StateDelivering,
		publication.StateDelivered,
		publication.StateSuppressed,
		publicationDeliveryDropped,
	)
	requireStates(MachinePublicationSubscriber,
		publication.SubscriberStatePending,
		publication.SubscriberStateFailed,
		publication.SubscriberStateDelivered,
		publication.SubscriberStateSkipped,
	)
	requireStates(MachineOperationJournal,
		recovery.StateOpen,
		recovery.StateApplied,
		operationJournalRemoved,
	)
	// Operation kinds and steps are inspection vocabulary referenced by the
	// machine; assert the constants remain the expected non-empty strings.
	for name, got := range map[string]string{
		"KindPublication":    recovery.KindPublication,
		"KindTransaction":    recovery.KindTransaction,
		"KindBranchRetarget": recovery.KindBranchRetarget,
		"StepOpened":         recovery.StepOpened,
		"StepPublished":      recovery.StepPublished,
		"StepRetargeted":     recovery.StepRetargeted,
		"StepApplied":        recovery.StepApplied,
		"StepCoordinated":    recovery.StepCoordinated,
	} {
		if got == "" {
			t.Errorf("recovery.%s is empty", name)
		}
	}
	if recovery.StepRetargeted != branchRetargeted {
		t.Errorf("branch retarget state %q does not match recovery.StepRetargeted %q", branchRetargeted, recovery.StepRetargeted)
	}
	requireStates(MachineBranchRetarget, recovery.StateOpen, recovery.StepRetargeted, branchRetargetRemoved)

	requireStates(MachineTransactionOutcome,
		transactions.OutcomeStatusOpen,
		transactions.OutcomeStatusFinished,
		transactions.OutcomeStatusRejected,
		transactions.OutcomeStatusAborted,
	)
	if transactions.OutcomeStatusOpen != client.DeploymentStatusOpen ||
		transactions.OutcomeStatusFinished != client.DeploymentStatusFinished ||
		transactions.OutcomeStatusRejected != client.DeploymentStatusRejected ||
		transactions.OutcomeStatusAborted != client.DeploymentStatusAborted {
		t.Fatalf("transaction outcome constants diverged from client deployment constants")
	}

	jobMachine, ok := MachineByID(MachineJobExecution)
	if !ok {
		t.Fatal("job machine missing")
	}
	requireStates(MachineJobExecution,
		jobQueued, jobRunning,
		jobs.StateSuccess, jobs.StateFailure, jobs.StateKilled, jobs.StateSkipped,
	)
	for _, s := range jobMachine.States {
		if got, want := jobs.IsTerminal(s), hasState(jobMachine.TerminalStates, s); got != want {
			t.Errorf("jobs.IsTerminal(%q)=%v, model terminal=%v", s, got, want)
		}
	}
	util := repoFile(t, "util.go")
	for _, decl := range []*regexp.Regexp{
		regexp.MustCompile(`stateQueued\s*=\s*"queued"`),
		regexp.MustCompile(`stateRunning\s*=\s*"running"`),
		regexp.MustCompile(`stateSuccess\s*=\s*"success"`),
		regexp.MustCompile(`stateFailure\s*=\s*"failure"`),
		regexp.MustCompile(`stateKilled\s*=\s*"killed"`),
		regexp.MustCompile(`stateSkipped\s*=\s*"skipped"`),
	} {
		if !decl.MatchString(util) {
			t.Errorf("util.go no longer declares job state matching %s", decl)
		}
	}

	requireStates(MachineBackfillRecord,
		client.BackfillStatePending,
		client.BackfillStateRunning,
		client.BackfillStateCancelling,
		client.BackfillStateSucceeded,
		client.BackfillStateFailed,
		client.BackfillStateCancelled,
	)
	requireStates(MachineBackfillItem,
		client.BackfillItemPending,
		client.BackfillItemDispatching,
		client.BackfillItemRunning,
		client.BackfillItemSuccess,
		client.BackfillItemFailure,
		client.BackfillItemKilled,
		client.BackfillItemSkipped,
	)
	backfillExec := repoFile(t, "backfill_exec.go")
	for _, symbol := range []string{
		"client.BackfillStateSucceeded, client.BackfillStateFailed, client.BackfillStateCancelled",
		"client.BackfillStatePending, client.BackfillStateRunning, client.BackfillStateCancelling",
		"func backfillTerminal(state string) bool",
	} {
		if !strings.Contains(backfillExec, symbol) {
			t.Errorf("backfill_exec.go no longer contains %q", symbol)
		}
	}
	historical, ok := MachineByID(MachineHistoricalExecution)
	if !ok {
		t.Fatal("historical machine missing")
	}
	for _, s := range historical.States {
		if got, want := jobs.IsTerminal(s), hasState(historical.TerminalStates, s); got != want {
			t.Errorf("historical state %q: jobs.IsTerminal=%v model terminal=%v", s, got, want)
		}
	}

	requireStates(MachineTriggerDelivery, triggerPending, triggerDebited, triggerPublished, triggerAcknowledged)
	triggerSrc := repoFile(t, "trigger.go")
	for _, symbol := range []string{
		`triggerPendingMarker = ".pending."`,
		`return "sandman-trigger-delivery:" + id`,
		"type triggerLedgerState struct",
		"Accum ",
		"Debits ",
		"Processed ",
		"func (d *daemon) saveTriggerDelivery(rec triggerDelivery) error",
		"func (d *daemon) restoreTriggerDelivery(rec triggerDelivery) error",
		"func (d *daemon) completeTriggerDelivery(rec triggerDelivery) error",
		"func (d *daemon) reconcileTriggerDeliveries()",
	} {
		if !strings.Contains(triggerSrc, symbol) {
			t.Errorf("trigger.go no longer contains %q", symbol)
		}
	}

	requireStates(MachineWatchJournal, watchClean, watchPending)
	watchSrc := repoFile(t, "internal/watch/watch.go")
	for _, symbol := range []string{
		`Pending    *Pending         ` + "`json:\"pending,omitempty\"`",
		"func (e *Engine) resolvePending() error",
		"func (e *Engine) abortPending() error",
		`ErrConflict = errors.New("watch: branch head moved during publish")`,
	} {
		if !strings.Contains(watchSrc, symbol) {
			t.Errorf("internal/watch/watch.go no longer contains %q", symbol)
		}
	}

	requireStates(MachineOrphanCheckpoint, orphanCheckpointMissing, orphanCheckpointValid, orphanCheckpointCorrupt)
	orphanSrc := repoFile(t, "internal/recovery/orphan.go")
	for _, symbol := range []string{
		"orphanCheckpointVersion = 1",
		"func (c *Coordinator) loadOrphanCheckpoint() (orphanCheckpoint, bool)",
		"func (c *Coordinator) saveOrphanCheckpoint(",
		"func (c *Coordinator) reconcileOrphanCommitsIncremental()",
		"func (c *Coordinator) scanAllOrphans()",
	} {
		if !strings.Contains(orphanSrc, symbol) {
			t.Errorf("internal/recovery/orphan.go no longer contains %q", symbol)
		}
	}

	txFaults := []string{
		transactions.FaultAfterJournal,
		transactions.FaultAfterApply,
		transactions.FaultAfterMark,
		transactions.FaultAfterArtifacts,
		transactions.FaultAfterCoordinate,
	}
	for _, f := range txFaults {
		if f == "" {
			t.Error("empty transaction fault boundary constant")
		}
	}
	journalMachine, ok := MachineByID(MachineTransactionJournal)
	if !ok {
		t.Fatal("transaction journal machine missing")
	}
	boundary := ""
	for _, b := range journalMachine.Boundaries {
		if b.Name == "tj-faults" {
			boundary = b.Symbol
		}
	}
	if boundary == "" {
		t.Error("transaction journal machine lacks tj-faults boundary")
	}
	for _, f := range txFaults {
		if f != transactions.FaultAfterJournal && f != transactions.FaultAfterApply && f != transactions.FaultAfterMark && f != transactions.FaultAfterArtifacts && f != transactions.FaultAfterCoordinate {
			t.Errorf("unexpected transaction fault %q", f)
		}
	}
}

func TestTerminalImmutabilityProperty(t *testing.T) {
	if _, ok := PropertyByID(PropertyIDTerminalImmutable); !ok {
		t.Fatal("terminal immutability property missing")
	}
	for _, m := range Machines() {
		if problems := CheckTerminalImmutable(m); len(problems) > 0 {
			t.Errorf("%s:\n%s", m.ID, strings.Join(problems, "\n"))
		}
	}
}

func TestReconciliationIdempotencyProperty(t *testing.T) {
	if _, ok := PropertyByID(PropertyIDReconciliationIdempotent); !ok {
		t.Fatal("reconciliation idempotency property missing")
	}
	for _, m := range Machines() {
		if len(m.Recovery) == 0 {
			t.Errorf("%s: no restart recovery rules declared", m.ID)
		}
		if problems := CheckRecoveryIdempotent(m); len(problems) > 0 {
			t.Errorf("%s:\n%s", m.ID, strings.Join(problems, "\n"))
		}
	}
}

func TestCancellationConvergenceProperty(t *testing.T) {
	prop, ok := PropertyByID(PropertyIDCancellationConverges)
	if !ok {
		t.Fatal("cancellation convergence property missing")
	}
	if len(prop.Machines) == 0 {
		t.Fatal("cancellation property constrains no machines")
	}
	for _, id := range prop.Machines {
		m, ok := MachineByID(id)
		if !ok {
			t.Fatalf("cancellation property references unknown machine %q", id)
		}
		if problems := CheckCancellationConvergence(m); len(problems) > 0 {
			t.Errorf("%s:\n%s", m.ID, strings.Join(problems, "\n"))
		}
		nonTerminalWithoutCancel := false
		terminals := stateSet(m.TerminalStates)
		for _, s := range m.States {
			if terminals[s] {
				continue
			}
			hasCancel := false
			for _, tr := range m.Operations {
				if tr.Kind == KindCancel && hasState(tr.From, s) {
					hasCancel = true
					break
				}
			}
			if !hasCancel {
				nonTerminalWithoutCancel = true
				t.Errorf("%s: non-terminal state %q has no direct cancel transition", m.ID, s)
			}
		}
		if nonTerminalWithoutCancel {
			continue
		}
	}
}

func TestImmutableIdentityProperty(t *testing.T) {
	prop, ok := PropertyByID(PropertyIDImmutableExecutionID)
	if !ok {
		t.Fatal("immutable identity property missing")
	}
	for _, id := range prop.Machines {
		m, ok := MachineByID(id)
		if !ok {
			t.Fatalf("identity property references unknown machine %q", id)
		}
		if m.Identity == nil {
			t.Errorf("%s: identity property applies but IdentitySpec is nil", m.ID)
			continue
		}
		if len(m.Identity.Fields) == 0 {
			t.Errorf("%s: identity spec lists no fields", m.ID)
		}
		if problems := CheckIdentityImmutable(m); len(problems) > 0 {
			t.Errorf("%s:\n%s", m.ID, strings.Join(problems, "\n"))
		}
	}
	// Identity creation may only happen from initial states, and terminal
	// states must never carry an identity-creating transition.
	for _, m := range Machines() {
		for _, tr := range m.Operations {
			if tr.IdentityEffect != IdentityCreate {
				continue
			}
			for _, from := range tr.From {
				if !hasState(m.InitialStates, from) {
					t.Errorf("%s: identity create %q from non-initial %q", m.ID, tr.Operation, from)
				}
			}
		}
	}
}

func TestHistoricalNoLiveMutationProperty(t *testing.T) {
	prop, ok := PropertyByID(PropertyIDHistoricalNoLiveChange)
	if !ok {
		t.Fatal("historical no-live-mutation property missing")
	}
	for _, id := range prop.Machines {
		m, ok := MachineByID(id)
		if !ok {
			t.Fatalf("historical property references unknown machine %q", id)
		}
		if problems := CheckHistoricalNoLiveMutation(m); len(problems) > 0 {
			t.Errorf("%s:\n%s", m.ID, strings.Join(problems, "\n"))
		}
	}

	policy := client.HistoricalSideEffectPolicy("backfill")
	if err := policy.Validate(); err != nil {
		t.Fatalf("HistoricalSideEffectPolicy failed Validate: %v", err)
	}
	for _, req := range HistoricalPolicyRequirements() {
		var got string
		switch req.Field {
		case "historical":
			got = fmt.Sprint(policy.Historical)
		case "outputBranchIsolated":
			got = fmt.Sprint(policy.OutputBranchIsolated)
		case "egressEnabled":
			got = fmt.Sprint(policy.EgressEnabled)
		case "statsEnabled":
			got = fmt.Sprint(policy.StatsEnabled)
		case "dedupMode":
			got = policy.DedupMode
		case "downstreamEnabled":
			got = fmt.Sprint(policy.DownstreamEnabled)
		case "pipelineStateMutationsEnabled":
			got = fmt.Sprint(policy.PipelineStateMutationsEnabled)
		default:
			t.Fatalf("unknown historical policy requirement field %q", req.Field)
		}
		if got != req.Want {
			t.Errorf("historical policy %s=%s, requirement wants %s (%s)", req.Field, got, req.Want, req.Description)
		}
	}
	if policy.OutputBranch == "" {
		t.Error("historical policy has empty isolated output branch")
	}
	live := client.LiveSideEffectPolicy()
	if !live.EgressEnabled || !live.StatsEnabled || !live.DownstreamEnabled || !live.PipelineStateMutationsEnabled || live.DedupMode != client.DedupModeLive {
		t.Errorf("live side-effect policy no longer enables live surfaces: %+v", live)
	}
	// Historical execution must never re-resolve a live head or reuse live
	// dedup: verify the production policy helper/comment symbols exist.
	src := repoFile(t, "historical_policy.go")
	for _, symbol := range []string{
		"func jobIsHistoricalRec(rec *jobRec) bool",
		"func resolveJobSideEffectPolicy(",
		"func validateHistoricalPolicyForOutput(",
		"func (d *daemon) saveDedupForJob(",
	} {
		if !strings.Contains(src, symbol) {
			t.Errorf("historical_policy.go no longer contains %q", symbol)
		}
	}
	// Replay creates a new linked job from the original immutable manifest.
	replaySrc := repoFile(t, "replay.go")
	for _, symbol := range []string{
		"ReplayOf",
		"func (d *daemon) replayJob(ref string, failedOnly bool) (client.ReplayResult, error)",
		"func (d *daemon) replayPipelineVersion(",
	} {
		if !strings.Contains(replaySrc, symbol) {
			t.Errorf("replay.go no longer contains %q", symbol)
		}
	}
}

func TestNoAcknowledgedOperationDisappearsProperty(t *testing.T) {
	if _, ok := PropertyByID(PropertyIDNoAckLoss); !ok {
		t.Fatal("no-ack-loss property missing")
	}
	for _, m := range Machines() {
		if problems := CheckAcknowledgedPreserved(m); len(problems) > 0 {
			t.Errorf("%s:\n%s", m.ID, strings.Join(problems, "\n"))
		}
		ack := m.AcknowledgedStates
		if len(ack) == 0 {
			ack = m.TerminalStates
		}
		if len(ack) == 0 {
			t.Errorf("%s: no acknowledged or terminal states to preserve", m.ID)
		}
		for _, s := range ack {
			got := RecoveryOutcomes(m, s)
			if len(got) != 1 || got[0] != s {
				t.Errorf("%s: acknowledged state %q recovery outcomes %v", m.ID, s, got)
			}
		}
	}
}

func TestPropertiesCoverAllMachinesAndKinds(t *testing.T) {
	props := Properties()
	if len(props) != 7 {
		t.Fatalf("expected 7 properties, got %d", len(props))
	}
	kinds := map[PropertyKind]int{}
	for _, p := range props {
		if p.ID == "" || p.Name == "" || p.Description == "" {
			t.Errorf("property %q is incomplete", p.ID)
		}
		kinds[p.Kind]++
		if len(p.Machines) == 0 {
			t.Errorf("property %q covers no machines", p.ID)
		}
	}
	for _, kind := range []PropertyKind{
		PropertyModelConsistent,
		PropertyNoAckLoss,
		PropertyTerminalImmutable,
		PropertyReconciliationIdempotent,
		PropertyCancellationConverges,
		PropertyImmutableExecutionID,
		PropertyHistoricalNoLiveMutation,
	} {
		if kinds[kind] == 0 {
			t.Errorf("property kind %q has no definition", kind)
		}
	}
	machines := Machines()
	for _, m := range machines {
		if len(m.Properties) == 0 {
			t.Errorf("%s: covers no properties", m.ID)
		}
		if len(m.Boundaries) == 0 {
			t.Errorf("%s: records no code boundaries", m.ID)
		}
		if len(m.Notes) == 0 {
			t.Errorf("%s: records no notes/gaps", m.ID)
		}
	}
	if len(machines) != 13 {
		t.Fatalf("expected 13 machines, got %d", len(machines))
	}
}
