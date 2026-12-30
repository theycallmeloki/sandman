package lifecycle

import (
	"sandman/client"
	"sandman/internal/jobs"
	"sandman/internal/publication"
	"sandman/internal/recovery"
	"sandman/internal/transactions"
)

// Machine identifiers.
const (
	MachinePublicationDelivery   = "publication.delivery"
	MachinePublicationSubscriber = "publication.subscriber"
	MachineOperationJournal      = "recovery.operation_journal"
	MachineBranchRetarget        = "branch.retarget"
	MachineTransactionOutcome    = "transaction.outcome"
	MachineTransactionJournal    = "transaction.finish_journal"
	MachineJobExecution          = "job.execution"
	MachineBackfillRecord        = "backfill.record"
	MachineBackfillItem          = "backfill.item"
	MachineHistoricalExecution   = "historical.execution"
	MachineTriggerDelivery       = "trigger.delivery"
	MachineWatchJournal          = "watch.journal"
	MachineOrphanCheckpoint      = "recovery.orphan_checkpoint"
)

// Property identifiers.
const (
	PropertyIDModelConsistent          = "lifecycle.model_consistent"
	PropertyIDNoAckLoss                = "lifecycle.no_acknowledged_operation_disappears"
	PropertyIDTerminalImmutable        = "lifecycle.terminal_operations_never_reactivate"
	PropertyIDReconciliationIdempotent = "lifecycle.reconciliation_is_idempotent"
	PropertyIDCancellationConverges    = "lifecycle.cancellation_converges"
	PropertyIDImmutableExecutionID     = "lifecycle.immutable_execution_identity"
	PropertyIDHistoricalNoLiveChange   = "lifecycle.historical_execution_cannot_mutate_live_state"
)

// Model-only state names that do not have a dedicated production constant.
const (
	// publicationDeliveryLegacy is the empty persisted State of a legacy
	// never-started delivery record; the publication index treats it as
	// unresolved.
	publicationDeliveryLegacy = ""
	// publicationDeliveryDropped means the delivery record was removed
	// because the revision is not finished or is not reachable from the
	// recorded branch head.
	publicationDeliveryDropped = "dropped"

	// operationJournalRemoved means the journal file was deleted after its
	// terminal step was verified (or its hint was invalid).
	operationJournalRemoved = "removed"
	// branchRetargeted is the StepRetargeted progress state recorded after
	// the branch head moved.
	branchRetargeted = recovery.StepRetargeted
	// branchRetargetRemoved means the retarget journal was removed.
	branchRetargetRemoved = "removed"

	// transactionStaged means a staged transaction exists with no finish
	// journal; transactionJournaled/applied/finished follow the finish flow.
	transactionStaged    = "staged"
	transactionJournaled = "journaled"
	transactionApplied   = "applied"
	transactionFinished  = "finished"

	// jobQueued/jobRunning are the main-package job state spellings (the
	// constants are unexported there; alignment_test asserts them).
	jobQueued  = "queued"
	jobRunning = "running"

	// backfill item/job state spells come from client.BackfillItem* and
	// client.BackfillState*; planned is the frozen historical plan before a
	// job record exists.
	historicalPlanned = "planned"

	// triggerDebited means the pending delivery has a ledger debit marker;
	// triggerPublished means the deterministic trigger commit exists on the
	// accumulation branch but its pending journal/debit may not be cleared.
	triggerPending      = publication.StatePending
	triggerDebited      = "debited"
	triggerPublished    = "published"
	triggerAcknowledged = "acknowledged"

	// watchPending means the journal carries a non-nil Pending commit
	// intent; watchClean means it does not.
	watchPending = "pending"
	watchClean   = "clean"

	// orphanCheckpointMissing/valid/corrupt are the load outcomes of the
	// derived checkpoint file.
	orphanCheckpointMissing = "missing"
	orphanCheckpointValid   = "valid"
	orphanCheckpointCorrupt = "corrupt"
)

// Machines returns fresh definitions of every lifecycle state machine.
func Machines() []Machine {
	return []Machine{
		publicationDeliveryMachine(),
		publicationSubscriberMachine(),
		operationJournalMachine(),
		branchRetargetMachine(),
		transactionOutcomeMachine(),
		transactionJournalMachine(),
		jobExecutionMachine(),
		backfillRecordMachine(),
		backfillItemMachine(),
		historicalExecutionMachine(),
		triggerDeliveryMachine(),
		watchJournalMachine(),
		orphanCheckpointMachine(),
	}
}

// MachineByID returns the machine definition for id.
func MachineByID(id string) (Machine, bool) {
	for _, m := range Machines() {
		if m.ID == id {
			return m, true
		}
	}
	return Machine{}, false
}

// Properties returns fresh definitions of every model property.
func Properties() []Property {
	all := []string{
		MachinePublicationDelivery,
		MachinePublicationSubscriber,
		MachineOperationJournal,
		MachineBranchRetarget,
		MachineTransactionOutcome,
		MachineTransactionJournal,
		MachineJobExecution,
		MachineBackfillRecord,
		MachineBackfillItem,
		MachineHistoricalExecution,
		MachineTriggerDelivery,
		MachineWatchJournal,
		MachineOrphanCheckpoint,
	}
	return []Property{
		{
			ID:          PropertyIDModelConsistent,
			Name:        "lifecycle model definitions are structurally consistent",
			Description: "Every state, initial state, terminal state, transition, recovery rule, boundary and property reference in the model definitions is valid and consistent with the registry.",
			Kind:        PropertyModelConsistent,
			Machines:    append([]string(nil), all...),
		},
		{
			ID:          PropertyIDNoAckLoss,
			Name:        "no acknowledged operation disappears",
			Description: "Once an operation reaches an acknowledged (terminal or converged) state, startup reconciliation preserves that state; a crash cannot drop or regress durable acknowledged work.",
			Kind:        PropertyNoAckLoss,
			Machines:    append([]string(nil), all...),
		},
		{
			ID:          PropertyIDTerminalImmutable,
			Name:        "terminal operations do not become active unexpectedly",
			Description: "No operation transitions out of a terminal state and reconciliation is a fixed point on every terminal state.",
			Kind:        PropertyTerminalImmutable,
			Machines:    append([]string(nil), all...),
		},
		{
			ID:          PropertyIDReconciliationIdempotent,
			Name:        "reconciliation is idempotent",
			Description: "Applying startup recovery twice produces the same set of possible states as applying it once; reconciliation never creates duplicate or regressive outcomes.",
			Kind:        PropertyReconciliationIdempotent,
			Machines:    append([]string(nil), all...),
		},
		{
			ID:          PropertyIDCancellationConverges,
			Name:        "cancellation reaches a terminal state",
			Description: "Every non-terminal state of a cancellable machine has a cancellation transition path to a terminal state; cancellation cannot wedge in a non-terminal state.",
			Kind:        PropertyCancellationConverges,
			Machines: []string{
				MachineJobExecution,
				MachineBackfillRecord,
				MachineBackfillItem,
				MachineTransactionOutcome,
			},
		},
		{
			ID:          PropertyIDImmutableExecutionID,
			Name:        "immutable execution cannot acquire a different identity",
			Description: "Persisted identity fields are assigned only at creation from an initial state and are preserved by every later operation and by recovery.",
			Kind:        PropertyImmutableExecutionID,
			Machines: []string{
				MachinePublicationDelivery,
				MachinePublicationSubscriber,
				MachineOperationJournal,
				MachineBranchRetarget,
				MachineTransactionOutcome,
				MachineTransactionJournal,
				MachineJobExecution,
				MachineBackfillRecord,
				MachineBackfillItem,
				MachineHistoricalExecution,
				MachineTriggerDelivery,
				MachineWatchJournal,
			},
		},
		{
			ID:          PropertyIDHistoricalNoLiveChange,
			Name:        "historical execution cannot silently mutate live state",
			Description: "Every historical execution transition is restricted to isolated/read-only side effects and the real historical side-effect policy disables or isolates every live surface.",
			Kind:        PropertyHistoricalNoLiveMutation,
			Machines: []string{
				MachineHistoricalExecution,
			},
		},
	}
}

// PropertyByID returns the property definition for id.
func PropertyByID(id string) (Property, bool) {
	for _, p := range Properties() {
		if p.ID == id {
			return p, true
		}
	}
	return Property{}, false
}

func publicationDeliveryMachine() Machine {
	return Machine{
		ID:    MachinePublicationDelivery,
		Title: "Commit publication delivery record",
		States: []State{
			publicationDeliveryLegacy,
			publication.StatePending,
			publication.StateDelivering,
			publication.StateDelivered,
			publication.StateSuppressed,
			publicationDeliveryDropped,
		},
		InitialStates:      []State{publication.StatePending},
		TerminalStates:     []State{publication.StateDelivered, publicationDeliveryDropped},
		AcknowledgedStates: []State{publication.StateDelivered},
		Identity: &IdentitySpec{
			Name:        "delivery identity",
			Description: "The delivery key (repo, branch, commit id) and its recorded commit/repo/branch fields identify one publication event and never change.",
			Fields:      []string{"key", "commitId", "repo", "branch"},
			Boundary:    "delivery-identity",
		},
		Operations: []Transition{
			{
				Operation: "begin", From: []State{publicationDeliveryLegacy, publication.StatePending}, To: publication.StateDelivering,
				Kind: KindProgress, IdentityEffect: IdentityPreserve, Effects: []Effect{EffectLocalState},
				Description: "A consumer claims the durable delivery, records delivering, sets Notify and stamps CreatedAt when missing.",
				Boundary:    "delivery-begin",
			},
			{
				Operation: "complete", From: []State{publication.StateDelivering}, To: publication.StateDelivered,
				Kind: KindSuccess, IdentityEffect: IdentityPreserve, Effects: []Effect{EffectLocalState},
				Description: "Every subscriber is delivered or skipped and the terminal delivered record is stored before journal cleanup.",
				Boundary:    "delivery-complete",
			},
			{
				Operation: "suppress", From: []State{publicationDeliveryLegacy, publication.StatePending}, To: publication.StateSuppressed,
				Kind: KindProgress, IdentityEffect: IdentityPreserve, Effects: []Effect{EffectLocalState},
				Description: "A finished revision with Notify=false is resolved as suppressed without firing a downstream wave; delivering cannot be downgraded.",
				Boundary:    "delivery-transition",
			},
			{
				Operation: "promote", From: []State{publication.StateSuppressed, publicationDeliveryLegacy}, To: publication.StatePending,
				Kind: KindSuccess, IdentityEffect: IdentityPreserve, Effects: []Effect{EffectLocalState},
				Description: "An explicit notify promotes a suppressed or legacy record back to pending with Notify set; a delivered record is unchanged.",
				Boundary:    "delivery-promote",
			},
			{
				Operation: "drop_unpublished", From: []State{publication.StatePending}, To: publicationDeliveryDropped,
				Kind: KindFailure, IdentityEffect: IdentityPreserve, Effects: []Effect{EffectLocalState},
				Description: "The head never advanced (finish failed before durable finish) so the publisher removes the intent; no revision exists to deliver.",
				Boundary:    "publication-publish",
			},
		},
		Recovery: []RecoveryRule{
			{
				Name: "delivery_reconcile",
				From: []State{publicationDeliveryLegacy, publication.StatePending, publication.StateDelivering},
				To: []State{
					publicationDeliveryLegacy,
					publication.StatePending,
					publication.StateDelivering,
					publication.StateDelivered,
					publication.StateSuppressed,
					publicationDeliveryDropped,
				},
				Description: "Startup reconciliation verifies the commit is finished and reachable from the recorded branch: valid notify deliveries are consumed to delivered (or left unresolved for retry), Notify=false resolves suppressed, and revisions whose head never moved drop the intent; terminal records are untouched.",
				Boundary:    "recovery-deliveries",
			},
		},
		Boundaries: []Boundary{
			{Name: "delivery-identity", File: "internal/publication/publication.go", Symbol: "func Key(repo, branch, commitID string) string", Description: "Delivery key identity (repo, branch, commit)."},
			{Name: "delivery-transition", File: "internal/publication/publication.go", Symbol: "func (r Record) Transition(state, at string) (Record, bool)", Description: "Idempotent record transition guard (delivered terminal, no downgrade from delivering)."},
			{Name: "delivery-promote", File: "internal/publication/publication.go", Symbol: "func (r Record) Promoted() Record", Description: "Explicit notification promotion of suppressed/legacy records."},
			{Name: "delivery-begin", File: "internal/publication/publication.go", Symbol: "func (r Record) Begin(at string) Record", Description: "Delivering transition and CreatedAt stamp."},
			{Name: "delivery-complete", File: "internal/publication/publication.go", Symbol: "func (r Record) Complete(at string) Record", Description: "Terminal delivered transition."},
			{Name: "publication-publish", File: "publication.go", Symbol: "func (d *daemon) publishCommit(p *commitPublication) (client.Commit, error)", Description: "Durable publication ordering: intent, finish, head advance, notification; drops intent when head never moved."},
			{Name: "publication-consume", File: "publication.go", Symbol: "func (d *daemon) consumeCommitDelivery(rec commitDelivery, cm client.Commit)", Description: "Delivery consumption and subscriber ledger updates under the claim."},
			{Name: "publication-suppress", File: "publication.go", Symbol: "func (d *daemon) resolveSuppressedDelivery(rec commitDelivery)", Description: "Suppressed delivery resolution for Notify=false revisions."},
			{Name: "store-save", File: "internal/publication/publication.go", Symbol: "func (s *Store) Save(rec Record) error", Description: "Authoritative record save with crash-safe derived-index ordering."},
			{Name: "recovery-deliveries", File: "internal/recovery/coordinator.go", Symbol: "func (c *Coordinator) ReconcileDeliveries()", Description: "Startup reconciliation over unresolved delivery records."},
			{Name: "recovery-publication-op", File: "internal/recovery/coordinator.go", Symbol: "func (c *Coordinator) reconcilePublicationOperation(rec OperationRecord)", Description: "Publication journal reconciliation verifies durable commit/branch before rebuilding intent."},
		},
		Properties: []string{
			PropertyIDModelConsistent,
			PropertyIDNoAckLoss,
			PropertyIDTerminalImmutable,
			PropertyIDReconciliationIdempotent,
			PropertyIDImmutableExecutionID,
		},
		Notes: []string{
			"Suppressed is deliberately not terminal: an explicit notify promotes it back to pending; reconciliation itself is a fixed point on suppressed.",
			"Compaction stores terminal delivered/suppressed records as acknowledgement tombstones under .compacted/; the tombstone is a representation of the same terminal states, not a new state.",
			"Legacy records with empty State load as unresolved; the index treats empty state as active and Promoted/Begin normalizes them.",
			"Per-subscriber retry state is modeled separately by publication.subscriber.",
		},
	}
}

func publicationSubscriberMachine() Machine {
	return Machine{
		ID:    MachinePublicationSubscriber,
		Title: "Publication delivery per-subscriber ledger entry",
		States: []State{
			publication.SubscriberStatePending,
			publication.SubscriberStateFailed,
			publication.SubscriberStateDelivered,
			publication.SubscriberStateSkipped,
		},
		InitialStates:      []State{publication.SubscriberStatePending},
		TerminalStates:     []State{publication.SubscriberStateDelivered, publication.SubscriberStateSkipped},
		AcknowledgedStates: []State{publication.SubscriberStateDelivered, publication.SubscriberStateSkipped},
		Identity: &IdentitySpec{
			Name:        "subscriber identity",
			Description: "The consuming pipeline name is the stable subscriber identity within a delivery record.",
			Fields:      []string{"pipelineName"},
			Boundary:    "subscriber-identity",
		},
		Operations: []Transition{
			{
				Operation: "fail", From: []State{publication.SubscriberStatePending, publication.SubscriberStateFailed}, To: publication.SubscriberStateFailed,
				Kind: KindFailure, IdentityEffect: IdentityPreserve, Effects: []Effect{EffectLocalState},
				Description: "Job persistence failed: attempts increment, last error and next retry metadata are recorded, other subscribers proceed.",
				Boundary:    "subscriber-failed",
			},
			{
				Operation: "deliver", From: []State{publication.SubscriberStatePending, publication.SubscriberStateFailed}, To: publication.SubscriberStateDelivered,
				Kind: KindSuccess, IdentityEffect: IdentityPreserve, Effects: []Effect{EffectLocalState},
				Description: "The downstream job record is durable and its id is recorded as delivered evidence; repeated delivery preserves attempts.",
				Boundary:    "subscriber-delivered",
			},
			{
				Operation: "skip", From: []State{publication.SubscriberStatePending, publication.SubscriberStateFailed}, To: publication.SubscriberStateSkipped,
				Kind: KindSuccess, IdentityEffect: IdentityPreserve, Effects: []Effect{EffectLocalState},
				Description: "This revision explicitly needs no job for the subscriber (stopped/service/transaction-owned, duplicate pairing).",
				Boundary:    "subscriber-skipped",
			},
		},
		Recovery: []RecoveryRule{
			{
				Name: "subscriber_retry",
				From: []State{publication.SubscriberStatePending, publication.SubscriberStateFailed},
				To: []State{
					publication.SubscriberStatePending,
					publication.SubscriberStateFailed,
					publication.SubscriberStateDelivered,
					publication.SubscriberStateSkipped,
				},
				Description: "Retry re-reads durable job records carrying the delivery key, skips already-notified pipelines, retries unresolved/failed subscribers, and leaves resolved subscribers untouched.",
				Boundary:    "recovery-subscriber",
			},
		},
		Boundaries: []Boundary{
			{Name: "subscriber-identity", File: "internal/publication/publication.go", Symbol: "func (r *Record) EnsureSubscriber(name string) bool", Description: "Registers a subscriber keyed by stable pipeline name."},
			{Name: "subscriber-failed", File: "internal/publication/publication.go", Symbol: "func (r *Record) MarkSubscriberFailed(name, errMsg, at, nextAt string)", Description: "Failed attempt with retry metadata."},
			{Name: "subscriber-delivered", File: "internal/publication/publication.go", Symbol: "func (r *Record) MarkSubscriberDelivered(name, jobID, at string)", Description: "Durable job evidence for delivered subscriber."},
			{Name: "subscriber-skipped", File: "internal/publication/publication.go", Symbol: "func (r *Record) MarkSubscriberSkipped(name, reason, at string)", Description: "Explicit terminal subscriber skip."},
			{Name: "subscriber-resolved", File: "internal/publication/publication.go", Symbol: "func (r Record) SubscribersResolved() bool", Description: "Terminal subscriber check; delivery completes only when every subscriber is delivered or skipped."},
			{Name: "recovery-subscriber", File: "publication.go", Symbol: "func (d *daemon) deliveryJobPipelines(key string) map[string]bool", Description: "Reads already-created durable job records for a retried delivery to avoid duplicate waves."},
		},
		Properties: []string{
			PropertyIDModelConsistent,
			PropertyIDNoAckLoss,
			PropertyIDTerminalImmutable,
			PropertyIDReconciliationIdempotent,
			PropertyIDImmutableExecutionID,
		},
		Notes: []string{
			"The MarkSubscriber* record helpers do not themselves reject an already-terminal subscriber; callers must check SubscriberResolved before recording a failed/retried outcome. A direct call ordering bug would be outside this model and is a follow-up candidate.",
			"Per-subscriber delivery is only marked terminal after the durable job record exists; crash between job save and ledger write is recovered from the job records carrying the delivery key.",
		},
	}
}

func operationJournalMachine() Machine {
	return Machine{
		ID:    MachineOperationJournal,
		Title: "Multi-step operation journal intent",
		States: []State{
			recovery.StateOpen,
			recovery.StateApplied,
			operationJournalRemoved,
		},
		InitialStates:      []State{recovery.StateOpen},
		TerminalStates:     []State{operationJournalRemoved},
		AcknowledgedStates: []State{operationJournalRemoved},
		Identity: &IdentitySpec{
			Name:        "operation identity",
			Description: "The journal record id, operation kind and operation payload fields identify the interrupted operation and are never rewritten.",
			Fields:      []string{"id", "kind", "commitId", "repo", "branch", "prevHead", "pipelines", "deps", "order"},
			Boundary:    "journal-save",
		},
		Operations: []Transition{
			{
				Operation: "mark_applied", From: []State{recovery.StateOpen}, To: recovery.StateApplied,
				Kind: KindProgress, IdentityEffect: IdentityPreserve, Effects: []Effect{EffectLocalState},
				Description: "Transaction finish marks the operation record applied after metadata apply; applied is the durable hand-off to the coordinator.",
				Boundary:    "journal-mark-applied",
			},
			{
				Operation: "complete", From: []State{recovery.StateOpen, recovery.StateApplied}, To: operationJournalRemoved,
				Kind: KindSuccess, IdentityEffect: IdentityPreserve, Effects: []Effect{EffectLocalState},
				Description: "The terminal step is verified from durable state and the journal hint is removed.",
				Boundary:    "journal-remove",
			},
			{
				Operation: "discard_invalid", From: []State{recovery.StateOpen, recovery.StateApplied}, To: operationJournalRemoved,
				Kind: KindFailure, IdentityEffect: IdentityPreserve, Effects: []Effect{EffectLocalState},
				Description: "An unknown kind, invalid/missing target, or non-applied record with no durable artifacts is dropped; journals never invent work.",
				Boundary:    "recovery-operations",
			},
		},
		Recovery: []RecoveryRule{
			{
				Name: "journal_open_reconcile", From: []State{recovery.StateOpen}, To: []State{recovery.StateOpen, operationJournalRemoved},
				Description: "An open publication/retarget journal is reconciled from durable commit/ref/delivery state; it remains open only while an unresolved delivery or retryable step still needs it.",
				Boundary:    "recovery-operations",
			},
			{
				Name: "journal_applied_reconcile", From: []State{recovery.StateApplied}, To: []State{recovery.StateApplied, operationJournalRemoved},
				Description: "An applied transaction record resumes its coordinator when the staged directory is gone; the record is removed only once the coordinator completes.",
				Boundary:    "recovery-operations",
			},
		},
		Boundaries: []Boundary{
			{Name: "journal-save", File: "internal/recovery/journal.go", Symbol: "func (j *Journal) Save(rec *OperationRecord) error", Description: "Durable operation journal write."},
			{Name: "journal-remove", File: "internal/recovery/journal.go", Symbol: "func (j *Journal) Remove(kind, id string)", Description: "Journal hint removal after terminal verification."},
			{Name: "journal-mark-applied", File: "internal/transactions/metadata.go", Symbol: "func (m *Manager) MarkOperationApplied(id string) error", Description: "Transaction operation applied hand-off."},
			{Name: "recovery-operations", File: "internal/recovery/coordinator.go", Symbol: "func (c *Coordinator) ReconcileOperations()", Description: "Startup operation-journal replay."},
			{Name: "recovery-transaction-op", File: "internal/recovery/coordinator.go", Symbol: "func (c *Coordinator) reconcilePublicationOperation(rec OperationRecord)", Description: "Publication operation reconciliation entry point; retarget/transaction kinds have sibling reconcilers."},
		},
		Properties: []string{
			PropertyIDModelConsistent,
			PropertyIDNoAckLoss,
			PropertyIDTerminalImmutable,
			PropertyIDReconciliationIdempotent,
			PropertyIDImmutableExecutionID,
		},
		Notes: []string{
			"StateApplied is used by transaction operation records; publication and branch-retarget records stay open until removed; Steps are inspection-only progress.",
			"Branch retarget has its own machine because it records the StepRetargeted progress marker and uses idempotent replay semantics.",
		},
	}
}

func branchRetargetMachine() Machine {
	return Machine{
		ID:    MachineBranchRetarget,
		Title: "Branch retarget journal",
		States: []State{
			recovery.StateOpen,
			branchRetargeted,
			branchRetargetRemoved,
		},
		InitialStates:      []State{recovery.StateOpen},
		TerminalStates:     []State{branchRetargetRemoved},
		AcknowledgedStates: []State{branchRetargetRemoved},
		Identity: &IdentitySpec{
			Name:        "retarget identity",
			Description: "Repo, branch, target commit and previous head identify the retarget intent; the watched branch identity is carried with the trigger, never replaced by the commit's origin branch.",
			Fields:      []string{"repo", "branch", "commitId", "prevHead"},
			Boundary:    "retarget-begin",
		},
		Operations: []Transition{
			{
				Operation: "retarget", From: []State{recovery.StateOpen}, To: branchRetargeted,
				Kind: KindSuccess, IdentityEffect: IdentityPreserve, Effects: []Effect{EffectLocalState},
				Description: "RetargetBranch moved the branch head under the mutation lock and the retargeted step is recorded; trigger identity uses the watched branch.",
				Boundary:    "retarget-store",
			},
			{
				Operation: "reject_invalid", From: []State{recovery.StateOpen, branchRetargeted}, To: branchRetargetRemoved,
				Kind: KindFailure, IdentityEffect: IdentityPreserve, Effects: []Effect{EffectLocalState},
				Description: "Missing, unfinished, wrong-repo or clobbered target is refused: the branch head stays untouched and the journal hint is dropped.",
				Boundary:    "retarget-reconcile",
			},
			{
				Operation: "finish", From: []State{recovery.StateOpen, branchRetargeted}, To: branchRetargetRemoved,
				Kind: KindSuccess, IdentityEffect: IdentityPreserve, Effects: []Effect{EffectLocalState},
				Description: "The head move and a durable delivery intent (or already-delivered record) both exist, so the journal is removed.",
				Boundary:    "retarget-finish",
			},
		},
		Recovery: []RecoveryRule{
			{
				Name: "retarget_open_reconcile", From: []State{recovery.StateOpen}, To: []State{recovery.StateOpen, branchRetargeted, branchRetargetRemoved},
				Description: "Startup replays a valid unfinished retarget idempotently (head already equals target), leaves it open only while delivery journaling is still owed, or drops an invalid/older target hint.",
				Boundary:    "retarget-reconcile",
			},
			{
				Name: "retargeted_reconcile", From: []State{branchRetargeted}, To: []State{branchRetargeted, branchRetargetRemoved},
				Description: "A retargeted branch whose trigger delivery intent is durable removes the journal; replaying it is idempotent.",
				Boundary:    "retarget-finish",
			},
		},
		Boundaries: []Boundary{
			{Name: "retarget-begin", File: "internal/recovery/coordinator.go", Symbol: "func (c *Coordinator) BeginBranchRetarget(repo, branch, head, prevHead string) error", Description: "Journaled retarget intent."},
			{Name: "retarget-store", File: "internal/store/store.go", Symbol: "func (s *Store) RetargetBranch(repo, branch, head string) (*CommitRec, error)", Description: "Store-validated head move (finished, same repo)."},
			{Name: "retarget-reconcile", File: "internal/recovery/coordinator.go", Symbol: "func (c *Coordinator) reconcileBranchRetargetOperation(rec OperationRecord)", Description: "Idempotent retarget replay and invalid-target refusal."},
			{Name: "retarget-finish", File: "internal/recovery/coordinator.go", Symbol: "func (c *Coordinator) FinishBranchRetarget(repo, branch, head string)", Description: "Removes the journal once head and delivery are durable."},
			{Name: "retarget-api", File: "api.go", Symbol: "func (d *daemon) createBranch(repo, branch, head string) error", Description: "Synchronous journal/move/trigger/finish path."},
		},
		Properties: []string{
			PropertyIDModelConsistent,
			PropertyIDNoAckLoss,
			PropertyIDTerminalImmutable,
			PropertyIDReconciliationIdempotent,
			PropertyIDImmutableExecutionID,
		},
		Notes: []string{
			"The journal record's State stays open throughout; retargeted is the StepRetargeted progress marker. Replaying a completed retarget relies on the head already equaling the target and the delivery record already existing.",
		},
	}
}

func transactionOutcomeMachine() Machine {
	return Machine{
		ID:    MachineTransactionOutcome,
		Title: "Deployment transaction durable outcome",
		States: []State{
			transactions.OutcomeStatusOpen,
			transactions.OutcomeStatusFinished,
			transactions.OutcomeStatusRejected,
			transactions.OutcomeStatusAborted,
		},
		InitialStates:      []State{transactions.OutcomeStatusOpen},
		TerminalStates:     []State{transactions.OutcomeStatusFinished, transactions.OutcomeStatusRejected, transactions.OutcomeStatusAborted},
		AcknowledgedStates: []State{transactions.OutcomeStatusFinished, transactions.OutcomeStatusRejected, transactions.OutcomeStatusAborted},
		Identity: &IdentitySpec{
			Name:        "transaction outcome identity",
			Description: "Transaction id, idempotency key, request hash and project identify the deployment outcome and cannot be rewritten.",
			Fields:      []string{"id", "transactionId", "idempotencyKey", "requestHash", "project"},
			Boundary:    "tx-outcome-save",
		},
		Operations: []Transition{
			{
				Operation: "finish", From: []State{transactions.OutcomeStatusOpen}, To: transactions.OutcomeStatusFinished,
				Kind: KindSuccess, IdentityEffect: IdentityPreserve, Effects: []Effect{EffectLocalState},
				Description: "All operations applied and the terminal finished outcome (with repositories and ops) is saved before staged artifacts are removed.",
				Boundary:    "tx-outcome-save",
			},
			{
				Operation: "reject", From: []State{transactions.OutcomeStatusOpen}, To: transactions.OutcomeStatusRejected,
				Kind: KindFailure, IdentityEffect: IdentityPreserve, Effects: []Effect{EffectLocalState},
				Description: "Validation or apply failure with an idempotency key records a rejected terminal outcome so retries return the same refusal.",
				Boundary:    "tx-outcome-save",
			},
			{
				Operation: "abort", From: []State{transactions.OutcomeStatusOpen}, To: transactions.OutcomeStatusAborted,
				Kind: KindCancel, IdentityEffect: IdentityPreserve, Effects: []Effect{EffectLocalState},
				Description: "Aborting an open keyed transaction rolls back any attempt journal and records aborted; a rejected outcome stays rejected.",
				Boundary:    "tx-delete",
			},
		},
		Recovery: []RecoveryRule{
			{
				Name: "outcome_open_reconcile", From: []State{transactions.OutcomeStatusOpen}, To: []State{transactions.OutcomeStatusOpen},
				Description: "Startup rolls back a half-applied attempt but leaves an open outcome open; a finished outcome wins over stale staged artifacts, and rejected/aborted outcomes are terminal fixed points.",
				Boundary:    "tx-reconcile",
			},
		},
		Boundaries: []Boundary{
			{Name: "tx-outcome-save", File: "internal/transactions/outcomes.go", Symbol: "func (m *Manager) SaveOutcome(rec *Outcome) error", Description: "Atomic durable deployment outcome write."},
			{Name: "tx-finish", File: "internal/transactions/manager.go", Symbol: "func (m *Manager) FinishOutcome(id string) (*Outcome, error)", Description: "Finish outcome discovery/idempotent response path."},
			{Name: "tx-delete", File: "internal/transactions/manager.go", Symbol: "func (m *Manager) Delete(id string) error", Description: "Abort path rolls back journal and records aborted outcome."},
			{Name: "tx-reconcile", File: "internal/transactions/manager.go", Symbol: "func (m *Manager) Reconcile()", Description: "Startup transaction journal rollback/recovery."},
		},
		Properties: []string{
			PropertyIDModelConsistent,
			PropertyIDNoAckLoss,
			PropertyIDTerminalImmutable,
			PropertyIDReconciliationIdempotent,
			PropertyIDCancellationConverges,
			PropertyIDImmutableExecutionID,
		},
		Notes: []string{
			"The response-only Idempotent flag is never persisted state.",
			"The transaction staging directory itself (open transaction existing) is separate from the durable outcome; a finished outcome with stale staged artifacts is resolved by removing the artifacts in Reconcile.",
		},
	}
}

func transactionJournalMachine() Machine {
	return Machine{
		ID:    MachineTransactionJournal,
		Title: "Transaction finish attempt journal",
		States: []State{
			transactionStaged,
			transactionJournaled,
			transactionApplied,
			transactionFinished,
		},
		InitialStates:      []State{transactionStaged},
		TerminalStates:     []State{transactionFinished},
		AcknowledgedStates: []State{transactionFinished},
		Identity: &IdentitySpec{
			Name:        "finish attempt identity",
			Description: "The transaction id and the staged operation/repository names identify the finish attempt; applied flags and version evidence evolve during the attempt but the target operations and repos do not.",
			Fields:      []string{"transactionId", "repos", "operations"},
			Boundary:    "tj-write",
		},
		Operations: []Transition{
			{
				Operation: "begin_finish", From: []State{transactionStaged}, To: transactionJournaled,
				Kind: KindProgress, IdentityEffect: IdentityPreserve, Effects: []Effect{EffectLocalState},
				Description: "Rollback backups are prepared and the finish journal is written before the first side effect; FaultAfterJournal can stop here with nothing applied.",
				Boundary:    "tj-write",
			},
			{
				Operation: "apply_op", From: []State{transactionJournaled}, To: transactionJournaled,
				Kind: KindProgress, IdentityEffect: IdentityPreserve, Effects: []Effect{EffectLocalState},
				Description: "One staged operation applies and its journal entry is updated; FaultAfterApply and FaultAfterMark stop between side effects and the durable mark.",
				Boundary:    "tj-write",
			},
			{
				Operation: "mark_applied", From: []State{transactionJournaled}, To: transactionApplied,
				Kind: KindProgress, IdentityEffect: IdentityPreserve, Effects: []Effect{EffectLocalState},
				Description: "All operations applied; MarkOperationApplied writes the durable applied hand-off record.",
				Boundary:    "tj-mark-applied",
			},
			{
				Operation: "persist_outcome", From: []State{transactionApplied}, To: transactionFinished,
				Kind: KindSuccess, IdentityEffect: IdentityPreserve, Effects: []Effect{EffectLocalState},
				Description: "The finished outcome is saved before staged artifacts are removed and the coordinator runs; FaultAfterArtifacts/FaultAfterCoordinate are recoverable from the outcome and applied operation record.",
				Boundary:    "tj-outcome",
			},
			{
				Operation: "rollback", From: []State{transactionJournaled, transactionApplied}, To: transactionStaged,
				Kind: KindFailure, IdentityEffect: IdentityPreserve, Effects: []Effect{EffectLocalState},
				Description: "RollbackJournal undoes the attempt in reverse apply order idempotently and removes the journal; a crash mid-rollback retries from the same journal.",
				Boundary:    "tj-rollback",
			},
		},
		Recovery: []RecoveryRule{
			{
				Name: "journal_attempt_reconcile", From: []State{transactionJournaled}, To: []State{transactionStaged, transactionJournaled},
				Description: "A durable finish journal without a finished outcome is rolled back to the pre-apply staged state; an interrupted rollback leaves the journal for a retry.",
				Boundary:    "tx-reconcile",
			},
			{
				Name: "applied_attempt_reconcile", From: []State{transactionApplied}, To: []State{transactionApplied, transactionStaged, transactionFinished},
				Description: "An applied attempt either rolled back (staged), is already finished (finished outcome authoritative), or remains for coordinator resume.",
				Boundary:    "tx-reconcile",
			},
		},
		Boundaries: []Boundary{
			{Name: "tj-write", File: "internal/transactions/metadata.go", Symbol: "func (m *Manager) WriteJournal(id string, j *Journal) error", Description: "Write-ahead finish journal persistence."},
			{Name: "tj-mark-applied", File: "internal/transactions/metadata.go", Symbol: "func (m *Manager) MarkOperationApplied(id string) error", Description: "Applied operation-record hand-off."},
			{Name: "tj-outcome", File: "internal/transactions/outcomes.go", Symbol: "func (m *Manager) SaveOutcome(rec *Outcome) error", Description: "Finished outcome persistence before artifact removal."},
			{Name: "tj-rollback", File: "internal/transactions/manager.go", Symbol: "func (m *Manager) RollbackJournal(id string, j *Journal) error", Description: "Idempotent reverse-order rollback."},
			{Name: "tj-faults", File: "internal/transactions/types.go", Symbol: "FaultAfterJournal", Description: "Finish crash boundaries: after-journal, after-apply, after-journal-mark, after-artifacts, after-coordinate."},
			{Name: "tx-reconcile", File: "internal/transactions/manager.go", Symbol: "func (m *Manager) Reconcile()", Description: "Startup rollback/drop of stale transaction artifacts."},
		},
		Properties: []string{
			PropertyIDModelConsistent,
			PropertyIDNoAckLoss,
			PropertyIDTerminalImmutable,
			PropertyIDReconciliationIdempotent,
			PropertyIDImmutableExecutionID,
		},
		Notes: []string{
			"The journaled, applied and finished attempt states are derived from the durable finish journal, operation record and outcome record together; they are not a single persisted enum.",
			"Finish validation rejection before any journal write does not enter this machine; it records a rejected transaction outcome.",
		},
	}
}

func jobExecutionMachine() Machine {
	return Machine{
		ID:    MachineJobExecution,
		Title: "Job execution record",
		States: []State{
			jobQueued,
			jobRunning,
			jobs.StateSuccess,
			jobs.StateFailure,
			jobs.StateKilled,
			jobs.StateSkipped,
		},
		InitialStates: []State{jobQueued},
		TerminalStates: []State{
			jobs.StateSuccess,
			jobs.StateFailure,
			jobs.StateKilled,
			jobs.StateSkipped,
		},
		AcknowledgedStates: []State{
			jobs.StateSuccess,
			jobs.StateFailure,
			jobs.StateKilled,
			jobs.StateSkipped,
		},
		Identity: &IdentitySpec{
			Name:        "job execution identity",
			Description: "Job id, pipeline, frozen input bindings/commits, pipeline version/spec commit, transform snapshot and replay/backfill lineage never change after the record is created.",
			Fields: []string{
				"id", "pipeline", "inputBindings", "inputBindingVersion", "inputCommits",
				"version", "specCommit", "transform", "replayOf", "replayMode",
				"replayBranch", "backfillId", "backfillDestinationBranch", "sideEffects",
			},
			Boundary: "job-identity",
		},
		Operations: []Transition{
			{
				Operation: "start", From: []State{jobQueued}, To: jobRunning,
				Kind: KindProgress, IdentityEffect: IdentityPreserve, Effects: []Effect{EffectLocalState},
				Description: "The per-pipeline gate hands the job its slot; the record becomes running and ExecutionStarted is stamped.",
				Boundary:    "job-start",
			},
			{
				Operation: "succeed", From: []State{jobRunning}, To: jobs.StateSuccess,
				Kind: KindSuccess, IdentityEffect: IdentityPreserve, Effects: []Effect{EffectLocalState},
				Description: "Output/stats/egress complete and Recorder.Succeed durably records terminal success; a duplicate settlement is refused with ErrAlreadyTerminal.",
				Boundary:    "job-success",
			},
			{
				Operation: "fail", From: []State{jobRunning}, To: jobs.StateFailure,
				Kind: KindFailure, IdentityEffect: IdentityPreserve, Effects: []Effect{EffectLocalState},
				Description: "Failure is recorded durably before output publication; provisioning, propagated upstream, datum, upload, egress and policy failures converge here, and PublishFailure keeps a killed job killed.",
				Boundary:    "job-fail",
			},
			{
				Operation: "kill", From: []State{jobQueued, jobRunning}, To: jobs.StateKilled,
				Kind: KindCancel, IdentityEffect: IdentityPreserve, Effects: []Effect{EffectLocalState},
				Description: "A queued cancel settles killed at the pipeline gate or before placement; a running cancel kills containers and settles killed through the normal terminal settlement path.",
				Boundary:    "job-kill",
			},
		},
		Recovery: []RecoveryRule{
			{
				Name: "job_restart", From: []State{jobQueued, jobRunning}, To: []State{jobs.StateFailure},
				Description: "Startup marks queued/running jobs failed with reason 'daemon restarted mid-job', preserving request evidence and never leaving a forever-running record.",
				Boundary:    "job-restart",
			},
		},
		Boundaries: []Boundary{
			{Name: "job-identity", File: "execution_plan.go", Symbol: "func newJobRec(pl pipelineRec, heads []client.Commit, id string) *jobRec", Description: "Initial queued record and frozen input bindings/identity."},
			{Name: "job-start", File: "runjob_orchestration.go", Symbol: "func (o *jobOrchestrator) Run(pl pipelineRec, heads []client.Commit, id, propagated string, pre *jobRec, rj *runningJob)", Description: "Queued→running transition under the pipeline gate."},
			{Name: "job-success", File: "internal/jobs/record.go", Symbol: "func (r *Recorder) Succeed(stage string) error", Description: "Terminal success recording; terminal record idempotent guard."},
			{Name: "job-fail", File: "internal/jobs/record.go", Symbol: "func (r *Recorder) Fail(reason, stage string) error", Description: "Terminal failure recording."},
			{Name: "job-kill", File: "internal/jobs/record.go", Symbol: "func (r *Recorder) Kill(stage string) error", Description: "Terminal killed settlement."},
			{Name: "job-publish-failure", File: "internal/jobs/record.go", Symbol: "func (r *Recorder) PublishFailure(err error, stage string) error", Description: "Publication failure preserves killed and fails other non-killed jobs idempotently."},
			{Name: "job-terminal", File: "internal/jobs/record.go", Symbol: "func IsTerminal(state string) bool", Description: "Terminal state vocabulary shared with manifests and backfill reconciliation."},
			{Name: "job-settlement", File: "internal/jobs/settlement.go", Symbol: "func (s *Settlement) ExecutionFailure(open client.Commit, killed bool, reason string, mergePartial func() bool)", Description: "Terminal failure/killed settlement ordered before output publication."},
			{Name: "job-cancel", File: "job_cancel.go", Symbol: "func (d *daemon) cancelJobNoWait(id string) (*runningJob, error)", Description: "Marks running job cancelled and starts kill loop; queued cancel settles at gate."},
			{Name: "job-restart", File: "job_recovery.go", Symbol: "func (d *daemon) markStaleJobsFailed()", Description: "Startup repair of queued/running jobs left by a daemon crash."},
			{Name: "job-panic", File: "job_recovery.go", Symbol: "func (d *daemon) settlePanicJob(id string)", Description: "Panic guard settles an abandoned running/queued job failed."},
		},
		Properties: []string{
			PropertyIDModelConsistent,
			PropertyIDNoAckLoss,
			PropertyIDTerminalImmutable,
			PropertyIDReconciliationIdempotent,
			PropertyIDCancellationConverges,
			PropertyIDImmutableExecutionID,
		},
		Notes: []string{
			"jobs.StateSkipped is part of the accepted terminal vocabulary (IsTerminal and manifest assignment) but no production job-record transition writing state 'skipped' was found; the state is modeled as terminal with no incoming transition. Generated sequences must not invent it until a writer exists or the state is removed.",
			"ExecutionIdentity.ImageDigest and ImageDigest are evidence fields: an unknown digest is filled once after execution and a pinned digest is never overwritten. OutputCommit/StatsCommit/ExecutionStarted are operational fields outside the declared identity set.",
			"A terminal job can have its reason appended by PublishFailure (killed stays killed, other terminal states become failure before being terminal); repeated identical failure is a no-op. This state-preserving update is not a transition in the model.",
		},
	}
}

func backfillRecordMachine() Machine {
	return Machine{
		ID:    MachineBackfillRecord,
		Title: "Durable backfill run record",
		States: []State{
			client.BackfillStatePending,
			client.BackfillStateRunning,
			client.BackfillStateCancelling,
			client.BackfillStateSucceeded,
			client.BackfillStateFailed,
			client.BackfillStateCancelled,
		},
		InitialStates: []State{client.BackfillStatePending},
		TerminalStates: []State{
			client.BackfillStateSucceeded,
			client.BackfillStateFailed,
			client.BackfillStateCancelled,
		},
		AcknowledgedStates: []State{
			client.BackfillStateSucceeded,
			client.BackfillStateFailed,
			client.BackfillStateCancelled,
		},
		Identity: &IdentitySpec{
			Name:        "backfill run identity",
			Description: "The backfill id, selected repo/branches, destination branch, input/failure policy, frozen pipelines and each item's frozen execution plan are immutable once accepted.",
			Fields: []string{
				"id", "repo", "branches", "destinationBranch", "inputPolicy",
				"failurePolicy", "maxConcurrency", "sideEffects", "frozenPipelines",
				"items[].pipeline", "items[].revision", "items[].branch", "items[].frozenPlan",
			},
			Boundary: "backfill-identity",
		},
		Operations: []Transition{
			{
				Operation: "start", From: []State{client.BackfillStatePending}, To: client.BackfillStateRunning,
				Kind: KindProgress, IdentityEffect: IdentityPreserve, Effects: []Effect{EffectLocalState},
				Description: "The durable coordinator resumes/starts the accepted record and dispatches pending items up to MaxConcurrency.",
				Boundary:    "backfill-run",
			},
			{
				Operation: "cancel_request", From: []State{client.BackfillStatePending, client.BackfillStateRunning, client.BackfillStateCancelling}, To: client.BackfillStateCancelling,
				Kind: KindCancel, IdentityEffect: IdentityPreserve, Effects: []Effect{EffectLocalState},
				Description: "Cancellation is recorded durably (CancelRequested plus state cancelling) and pending items are skipped; running jobs are not killed.",
				Boundary:    "backfill-cancel",
			},
			{
				Operation: "cancel_immediate", From: []State{client.BackfillStatePending, client.BackfillStateRunning}, To: client.BackfillStateCancelled,
				Kind: KindCancel, IdentityEffect: IdentityPreserve, Effects: []Effect{EffectLocalState},
				Description: "When no active items remain after cancellation (or a dispatching item has no durable job), cancellation converges immediately to terminal cancelled.",
				Boundary:    "backfill-cancel",
			},
			{
				Operation: "cancel_settle", From: []State{client.BackfillStateCancelling}, To: client.BackfillStateCancelled,
				Kind: KindCancel, IdentityEffect: IdentityPreserve, Effects: []Effect{EffectLocalState},
				Description: "All in-flight items settled, so the cancelling record becomes terminal cancelled with FinishedAt.",
				Boundary:    "backfill-run",
			},
			{
				Operation: "finalize_success", From: []State{client.BackfillStatePending, client.BackfillStateRunning}, To: client.BackfillStateSucceeded,
				Kind: KindSuccess, IdentityEffect: IdentityPreserve, Effects: []Effect{EffectLocalState},
				Description: "No active and no pending items remain and no item failed at the failure policy boundary; terminal succeeded is saved.",
				Boundary:    "backfill-finalize",
			},
			{
				Operation: "finalize_failure", From: []State{client.BackfillStatePending, client.BackfillStateRunning}, To: client.BackfillStateFailed,
				Kind: KindFailure, IdentityEffect: IdentityPreserve, Effects: []Effect{EffectLocalState},
				Description: "Failure-policy stop skips remaining pending items, or settled items include a failure/killed outcome; terminal failed is saved.",
				Boundary:    "backfill-finalize",
			},
		},
		Recovery: []RecoveryRule{
			{
				Name: "backfill_pending_resume", From: []State{client.BackfillStatePending}, To: []State{client.BackfillStatePending, client.BackfillStateRunning, client.BackfillStateSucceeded, client.BackfillStateFailed},
				Description: "Startup resumes a pending backfill coordinator without duplicate work; it may advance to running or settle directly when no work remains.",
				Boundary:    "backfill-resume",
			},
			{
				Name: "backfill_running_resume", From: []State{client.BackfillStateRunning}, To: []State{client.BackfillStateRunning, client.BackfillStateSucceeded, client.BackfillStateFailed},
				Description: "Startup resumes a running backfill from durable records/items, adopting already-created jobs and settling when reconciles complete.",
				Boundary:    "backfill-resume",
			},
			{
				Name: "backfill_cancelling_resume", From: []State{client.BackfillStateCancelling}, To: []State{client.BackfillStateCancelling, client.BackfillStateCancelled},
				Description: "Startup resumes cancellation; once active items settle (or missing dispatching jobs are skipped) it converges to cancelled.",
				Boundary:    "backfill-cancel",
			},
		},
		Boundaries: []Boundary{
			{Name: "backfill-identity", File: "backfill_frozen.go", Symbol: "func buildBackfillRecordFromPlan(plan *backfill.Plan, id, nowAt string) *client.BackfillRecord", Description: "Frozen plan and record identity construction at acceptance."},
			{Name: "backfill-run", File: "backfill_exec.go", Symbol: "func (d *daemon) runBackfill(id string)", Description: "Durable coordinator transitions, failure-policy stop, finalize."},
			{Name: "backfill-cancel", File: "backfill_exec.go", Symbol: "func (d *daemon) cancelBackfill(id string) (client.BackfillRecord, error)", Description: "Graceful cancellation request and immediate convergence."},
			{Name: "backfill-resume", File: "backfill_exec.go", Symbol: "func (d *daemon) resumeBackfills()", Description: "Startup coordinator restore for non-terminal backfills."},
			{Name: "backfill-finalize", File: "backfill_exec.go", Symbol: "func backfillHasFailure(rec *client.BackfillRecord) bool", Description: "Failure policy outcome decision used before terminal finalization."},
		},
		Properties: []string{
			PropertyIDModelConsistent,
			PropertyIDNoAckLoss,
			PropertyIDTerminalImmutable,
			PropertyIDReconciliationIdempotent,
			PropertyIDCancellationConverges,
			PropertyIDImmutableExecutionID,
		},
		Notes: []string{
			"CancelRequested is a separate persistent flag alongside State; the model treats state cancelling/cancelled as the authoritative transition outcome.",
			"Legacy schemaVersion 1 records migrate in memory and are written back as v2; a v1 item's frozen plan may be persisted once at dispatch under a guard (see backfill.item).",
			"Destination branch conflict and historical policy mismatch fail items before dispatch; they do not change the record identity.",
		},
	}
}

func backfillItemMachine() Machine {
	return Machine{
		ID:    MachineBackfillItem,
		Title: "Backfill planned item",
		States: []State{
			client.BackfillItemPending,
			client.BackfillItemDispatching,
			client.BackfillItemRunning,
			client.BackfillItemSuccess,
			client.BackfillItemFailure,
			client.BackfillItemKilled,
			client.BackfillItemSkipped,
		},
		InitialStates: []State{client.BackfillItemPending},
		TerminalStates: []State{
			client.BackfillItemSuccess,
			client.BackfillItemFailure,
			client.BackfillItemKilled,
			client.BackfillItemSkipped,
		},
		AcknowledgedStates: []State{
			client.BackfillItemSuccess,
			client.BackfillItemFailure,
			client.BackfillItemKilled,
			client.BackfillItemSkipped,
		},
		Identity: &IdentitySpec{
			Name:        "backfill item execution identity",
			Description: "The pipeline/revision/branch, frozen execution plan and the durable job id assigned before dispatch identify the item execution and are never replaced; resume reuses the same job id.",
			Fields: []string{
				"pipeline", "revision", "branch", "inputPolicy", "inputBindings",
				"pipelineVersion", "specCommit", "imageDigest", "frozenPipeline", "jobId",
			},
			Boundary: "item-identity",
		},
		Operations: []Transition{
			{
				Operation: "dispatch_assign", From: []State{client.BackfillItemPending}, To: client.BackfillItemDispatching,
				Kind: KindProgress, IdentityEffect: IdentityCreate, Effects: []Effect{EffectLocalState},
				Description: "A durable job id is chosen and persisted with state dispatching before the job record exists, so resume cannot duplicate work.",
				Boundary:    "item-dispatch",
			},
			{
				Operation: "dispatch_adopt", From: []State{client.BackfillItemDispatching}, To: client.BackfillItemRunning,
				Kind: KindProgress, IdentityEffect: IdentityPreserve, Effects: []Effect{EffectLocalState},
				Description: "A durable job record already exists queued/running (restart between job save and item update), so the item adopts running instead of creating a second job.",
				Boundary:    "item-dispatch",
			},
			{
				Operation: "job_succeeded", From: []State{client.BackfillItemDispatching, client.BackfillItemRunning}, To: client.BackfillItemSuccess,
				Kind: KindSuccess, IdentityEffect: IdentityPreserve, Effects: []Effect{EffectLocalState},
				Description: "The durable job settled success; output commit and provenance are recorded on the item.",
				Boundary:    "item-job-state",
			},
			{
				Operation: "job_failed", From: []State{client.BackfillItemDispatching, client.BackfillItemRunning}, To: client.BackfillItemFailure,
				Kind: KindFailure, IdentityEffect: IdentityPreserve, Effects: []Effect{EffectLocalState},
				Description: "The durable job settled failure, or dispatch validation/missing-job-id failed the item explicitly.",
				Boundary:    "item-job-state",
			},
			{
				Operation: "job_killed", From: []State{client.BackfillItemDispatching, client.BackfillItemRunning}, To: client.BackfillItemKilled,
				Kind: KindCancel, IdentityEffect: IdentityPreserve, Effects: []Effect{EffectLocalState},
				Description: "The durable job settled killed (cancelled or killed); the item records killed and finishes.",
				Boundary:    "item-job-state",
			},
			{
				Operation: "job_skipped", From: []State{client.BackfillItemDispatching, client.BackfillItemRunning}, To: client.BackfillItemSkipped,
				Kind: KindSuccess, IdentityEffect: IdentityPreserve, Effects: []Effect{EffectLocalState},
				Description: "The durable job settled skipped or cancellation skipped the item before a durable job existed.",
				Boundary:    "item-job-state",
			},
			{
				Operation: "cancel_pending", From: []State{client.BackfillItemPending}, To: client.BackfillItemSkipped,
				Kind: KindCancel, IdentityEffect: IdentityPreserve, Effects: []Effect{EffectLocalState},
				Description: "Cancellation skips an undispatched pending item with the cancellation reason.",
				Boundary:    "item-cancel",
			},
			{
				Operation: "cancel_dispatching_no_job", From: []State{client.BackfillItemDispatching}, To: client.BackfillItemSkipped,
				Kind: KindCancel, IdentityEffect: IdentityPreserve, Effects: []Effect{EffectLocalState},
				Description: "Cancellation during dispatching with no durable job record skips the item so cancellation converges instead of waiting forever.",
				Boundary:    "item-cancel",
			},
			{
				Operation: "cancel_track_job", From: []State{client.BackfillItemDispatching}, To: client.BackfillItemRunning,
				Kind: KindCancel, IdentityEffect: IdentityPreserve, Effects: []Effect{EffectLocalState},
				Description: "Cancellation with an existing durable job tracks it as running until the job settles killed/success/failure/skipped.",
				Boundary:    "item-reconcile",
			},
			{
				Operation: "failure_policy_skip", From: []State{client.BackfillItemPending}, To: client.BackfillItemSkipped,
				Kind: KindFailure, IdentityEffect: IdentityPreserve, Effects: []Effect{EffectLocalState},
				Description: "After an earlier failure under failure-policy stop, undispatched pending items are skipped with the stop reason.",
				Boundary:    "item-failure-policy",
			},
		},
		Recovery: []RecoveryRule{
			{
				Name: "item_pending_reconcile", From: []State{client.BackfillItemPending}, To: []State{client.BackfillItemPending, client.BackfillItemSkipped},
				Description: "A pending item is left pending for dispatch, or skipped when cancellation/failure-policy stop is already requested.",
				Boundary:    "item-reconcile",
			},
			{
				Name: "item_dispatching_reconcile", From: []State{client.BackfillItemDispatching}, To: []State{
					client.BackfillItemDispatching, client.BackfillItemRunning, client.BackfillItemSuccess,
					client.BackfillItemFailure, client.BackfillItemKilled, client.BackfillItemSkipped,
				},
				Description: "Reconcile adopts an existing job (running or terminal) or re-dispatches an orphan dispatching item with the same durable job id; cancellation with no job skips it.",
				Boundary:    "item-reconcile",
			},
			{
				Name: "item_running_reconcile", From: []State{client.BackfillItemRunning}, To: []State{
					client.BackfillItemRunning, client.BackfillItemSuccess, client.BackfillItemFailure,
					client.BackfillItemKilled, client.BackfillItemSkipped,
				},
				Description: "Reconcile reads the durable job: non-terminal leaves the item running, terminal maps to the matching item terminal state.",
				Boundary:    "item-reconcile",
			},
		},
		Boundaries: []Boundary{
			{Name: "item-identity", File: "backfill_frozen.go", Symbol: "func validateFrozenBackfillItem(rec *client.BackfillRecord, it client.BackfillItem) (client.BackfillPipelineSnapshot, []client.BackfillInputBinding, error)", Description: "Validates frozen execution plan and bindings before dispatch."},
			{Name: "item-dispatch", File: "backfill_exec.go", Symbol: "func (d *daemon) dispatchBackfillItem(id string, idx int) error", Description: "Assigns durable job id, reuses existing job on resume, builds job from frozen plan."},
			{Name: "item-reconcile", File: "backfill_exec.go", Symbol: "func (d *daemon) reconcileBackfillItems(id string) error", Description: "Adopts job state, maps terminal job state to item state, handles missing job under cancellation."},
			{Name: "item-job-state", File: "backfill_exec.go", Symbol: "func backfillItemStateForJob(state string) string", Description: "Maps durable terminal job state to terminal item state."},
			{Name: "item-cancel", File: "backfill_exec.go", Symbol: "func (d *daemon) cancelBackfill(id string) (client.BackfillRecord, error)", Description: "Cancellation skip rules for pending/dispatching items."},
			{Name: "item-failure-policy", File: "backfill_exec.go", Symbol: "func (d *daemon) runBackfill(id string)", Description: "Failure-policy stop skips remaining pending items."},
			{Name: "item-legacy-migration", File: "backfill_frozen.go", Symbol: "func (d *daemon) migrateLegacyBackfillItem(rec *client.BackfillRecord, it client.BackfillItem) (client.BackfillPipelineSnapshot, []client.BackfillInputBinding, error)", Description: "Legacy schema v1 frozen plan reconstruction."},
		},
		Properties: []string{
			PropertyIDModelConsistent,
			PropertyIDNoAckLoss,
			PropertyIDTerminalImmutable,
			PropertyIDReconciliationIdempotent,
			PropertyIDCancellationConverges,
			PropertyIDImmutableExecutionID,
		},
		Notes: []string{
			"Legacy schemaVersion 1 items lacking frozen fields write the reconstructed frozen plan once at dispatch under a guard; the identity-create transition covers the first durable assignment (job id and legacy frozen plan), and subsequent dispatches preserve it.",
			"A dispatching item with a missing durable job record is re-dispatched with the same JobID (not a new identity) unless cancellation skips it.",
			"Terminal item killed/success/failure mapping comes from the durable job state; there is no direct item-level kill path separate from job cancellation.",
		},
	}
}

func historicalExecutionMachine() Machine {
	return Machine{
		ID:    MachineHistoricalExecution,
		Title: "Historical execution (replay / failed-only replay / backfill)",
		States: []State{
			historicalPlanned,
			jobQueued,
			jobRunning,
			jobs.StateSuccess,
			jobs.StateFailure,
			jobs.StateKilled,
			jobs.StateSkipped,
		},
		InitialStates: []State{historicalPlanned},
		TerminalStates: []State{
			jobs.StateSuccess,
			jobs.StateFailure,
			jobs.StateKilled,
			jobs.StateSkipped,
		},
		AcknowledgedStates: []State{
			jobs.StateSuccess,
			jobs.StateFailure,
			jobs.StateKilled,
			jobs.StateSkipped,
		},
		Identity: &IdentitySpec{
			Name:        "historical execution identity",
			Description: "The frozen pipeline version, spec commit, per-leaf input bindings, pinned image digest, transform snapshot, side-effect policy and replay/backfill lineage are fixed for the execution and never re-resolved from live heads.",
			Fields: []string{
				"pipelineVersion", "specCommit", "inputBindings", "inputBindingVersion",
				"imageDigest", "transform", "sideEffects", "replayOf", "replayMode",
				"replayBranch", "backfillId", "backfillDestinationBranch",
			},
			Boundary: "hist-identity",
		},
		Operations: []Transition{
			{
				Operation: "queue_job", From: []State{historicalPlanned}, To: jobQueued,
				Kind: KindProgress, IdentityEffect: IdentityPreserve, Effects: []Effect{EffectLocalState},
				Description: "A new job record is built from the frozen plan/bindings; dispatch never reads current branch heads or mutable pipeline definitions.",
				Boundary:    "hist-identity",
			},
			{
				Operation: "start", From: []State{jobQueued}, To: jobRunning,
				Kind: KindProgress, IdentityEffect: IdentityPreserve, Effects: []Effect{EffectLocalState, EffectIsolatedOutputBranch, EffectIsolatedDedup},
				Description: "The job executes under the historical side-effect policy: isolated output branch, isolated dedup namespace, no egress/stats/downstream/live state mutation.",
				Boundary:    "hist-policy",
			},
			{
				Operation: "succeed", From: []State{jobRunning}, To: jobs.StateSuccess,
				Kind: KindSuccess, IdentityEffect: IdentityPreserve, Effects: []Effect{EffectLocalState, EffectIsolatedOutputBranch, EffectIsolatedDedup},
				Description: "Success settles only the historical job and publishes to the isolated branch; no live statistics, egress or downstream wave.",
				Boundary:    "hist-settle",
			},
			{
				Operation: "fail", From: []State{historicalPlanned, jobQueued, jobRunning}, To: jobs.StateFailure,
				Kind: KindFailure, IdentityEffect: IdentityPreserve, Effects: []Effect{EffectLocalState, EffectIsolatedOutputBranch},
				Description: "Policy mismatch, validation failure, upstream propagated failure or execution failure settles failed without mutating live pipeline state/health.",
				Boundary:    "hist-policy",
			},
			{
				Operation: "kill", From: []State{jobQueued, jobRunning}, To: jobs.StateKilled,
				Kind: KindCancel, IdentityEffect: IdentityPreserve, Effects: []Effect{EffectLocalState},
				Description: "Cancellation settles the historical job killed; any output revision stays isolated/suppressed.",
				Boundary:    "hist-settle",
			},
		},
		Recovery: []RecoveryRule{
			{
				Name: "historical_restart", From: []State{jobQueued, jobRunning}, To: []State{jobs.StateFailure},
				Description: "A daemon restart marks a queued/running historical job failed with the restart reason; original/manifest records and live pipeline state are unchanged.",
				Boundary:    "job-restart",
			},
		},
		Boundaries: []Boundary{
			{Name: "hist-identity", File: "replay.go", Symbol: "func (d *daemon) replayJob(ref string, failedOnly bool) (client.ReplayResult, error)", Description: "Creates a new linked replay job from the original immutable manifest, recorded version/bindings and pinned digest."},
			{Name: "hist-freeze", File: "backfill_frozen.go", Symbol: "func validateFrozenBackfillItem(rec *client.BackfillRecord, it client.BackfillItem) (client.BackfillPipelineSnapshot, []client.BackfillInputBinding, error)", Description: "Frozen backfill plan validation; dispatch uses the frozen bindings."},
			{Name: "hist-policy", File: "historical_policy.go", Symbol: "func resolveJobSideEffectPolicy(rec *jobRec, pl pipelineRec) (client.SideEffectPolicy, error)", Description: "Validates historical side-effect policy before dispatch and at settlement."},
			{Name: "hist-output-policy", File: "historical_policy.go", Symbol: "func validateHistoricalPolicyForOutput(policy client.SideEffectPolicy, isolatedBranch, normalBranch string) error", Description: "Ensures the historical output branch is isolated and distinct from the normal output branch."},
			{Name: "hist-settle", File: "internal/jobs/settlement.go", Symbol: "func (s *Settlement) CompleteSuccess(fin client.Commit, pubErr error)", Description: "Terminal settlement only runs enabled policy side effects; historical policy disables stats/egress/downstream."},
			{Name: "hist-dedup", File: "historical_policy.go", Symbol: "func (d *daemon) saveDedupForJob(rec *jobRec, pipeline string, m map[string]datumState, stage string)", Description: "Historical dedup writes the isolated replay-dedup namespace instead of live dedup."},
			{Name: "hist-replay-carry", File: "internal/datum/replay.go", Symbol: "func ReplayIdentity(orig *record.Job, pipeline client.Pipeline, versionSpec string, baseTransform *client.Transform, digest string) (client.ExecutionIdentity, error)", Description: "Pinned execution identity for replay and carried outputs."},
			{Name: "job-restart", File: "job_recovery.go", Symbol: "func (d *daemon) markStaleJobsFailed()", Description: "Restart failure settlement for non-terminal jobs, historical records do not mutate live pipeline state."},
		},
		Properties: []string{
			PropertyIDModelConsistent,
			PropertyIDNoAckLoss,
			PropertyIDTerminalImmutable,
			PropertyIDReconciliationIdempotent,
			PropertyIDImmutableExecutionID,
			PropertyIDHistoricalNoLiveChange,
		},
		Notes: []string{
			"Replay creates a NEW job with a new id linked to the original via ReplayOf/ReplayMode/ReplayBranch; the original job record and manifest are never mutated.",
			"Historical jobs still propagate terminal failure reasons to their own durable job record; they never alter live pipeline state/health because PipelineStateMutationsEnabled is false and the daemon's settlement path checks that policy.",
			"ExecutionIdentity.imageDigest may be nil at freeze and filled once with the observed immutable digest; a pinned digest is never overwritten (best-effort evidence completion, not an identity change).",
			"jobs.StateSkipped is accepted by IsTerminal but has no historical job-record writer path in production; it is modeled terminal with no incoming transition.",
			"User transform commands can still perform arbitrary external writes outside Sandman-managed side effects; the model property covers Sandman-managed surfaces only.",
		},
	}
}

func triggerDeliveryMachine() Machine {
	return Machine{
		ID:    MachineTriggerDelivery,
		Title: "Size-trigger pending delivery unit",
		States: []State{
			triggerPending,
			triggerDebited,
			triggerPublished,
			triggerAcknowledged,
		},
		InitialStates:      []State{triggerPending},
		TerminalStates:     []State{triggerAcknowledged},
		AcknowledgedStates: []State{triggerAcknowledged},
		Identity: &IdentitySpec{
			Name:        "trigger delivery identity",
			Description: "The pending delivery id and its pipeline/position, source revision/delivery, threshold and ordinal identify the threshold unit and are never rotated or renumbered.",
			Fields: []string{
				"id", "pipeline", "position", "inputKey", "repo", "branch",
				"source", "sourceBranch", "sourceDelivery", "threshold", "ordinal",
			},
			Boundary: "trigger-identity",
		},
		Operations: []Transition{
			{
				Operation: "debit", From: []State{triggerPending}, To: triggerDebited,
				Kind: KindProgress, IdentityEffect: IdentityPreserve, Effects: []Effect{EffectLocalState},
				Description: "The pending journal is written before the ledger debit; the threshold unit is subtracted and its debit marker added atomically.",
				Boundary:    "trigger-debit",
			},
			{
				Operation: "publish", From: []State{triggerDebited}, To: triggerPublished,
				Kind: KindProgress, IdentityEffect: IdentityPreserve, Effects: []Effect{EffectLocalState},
				Description: "The deterministic trigger snapshot commit (description sandman-trigger-delivery:<id>) is published to the accumulation branch.",
				Boundary:    "trigger-publish",
			},
			{
				Operation: "complete", From: []State{triggerPublished}, To: triggerAcknowledged,
				Kind: KindSuccess, IdentityEffect: IdentityPreserve, Effects: []Effect{EffectLocalState},
				Description: "The ledger debit marker is dropped before the pending journal is removed; a crash between them is recognized by the deterministic commit description.",
				Boundary:    "trigger-complete",
			},
			{
				Operation: "complete_recognized", From: []State{triggerPending, triggerDebited, triggerPublished}, To: triggerAcknowledged,
				Kind: KindSuccess, IdentityEffect: IdentityPreserve, Effects: []Effect{EffectLocalState},
				Description: "Walking the accumulation branch finds the deterministic published commit, so the delivery is acknowledged without publishing again or double-debiting.",
				Boundary:    "trigger-recognize",
			},
			{
				Operation: "fail_restore", From: []State{triggerDebited}, To: triggerPending,
				Kind: KindFailure, IdentityEffect: IdentityPreserve, Effects: []Effect{EffectLocalState},
				Description: "A failed firing restores the threshold unit to Accum and drops its debit marker while retaining the pending journal for retry.",
				Boundary:    "trigger-restore",
			},
		},
		Recovery: []RecoveryRule{
			{
				Name: "trigger_pending_reconcile", From: []State{triggerPending, triggerDebited}, To: []State{triggerPending, triggerDebited, triggerPublished, triggerAcknowledged},
				Description: "Startup retries pending units: recognizes an already-published deterministic commit as acknowledged, ensures debit exactly once, retries publication, or restores/keeps pending on failure.",
				Boundary:    "trigger-reconcile",
			},
			{
				Name: "trigger_published_reconcile", From: []State{triggerPublished}, To: []State{triggerPublished, triggerAcknowledged},
				Description: "A published deterministic trigger commit is acknowledged by completing the ledger and pending journal; an error leaves it published for the next retry.",
				Boundary:    "trigger-reconcile",
			},
		},
		Boundaries: []Boundary{
			{Name: "trigger-identity", File: "trigger.go", Symbol: "func triggerDeliveryDescription(id string) string", Description: "Deterministic recoverable trigger commit description derived from pending delivery id."},
			{Name: "trigger-save", File: "trigger.go", Symbol: "func (d *daemon) saveTriggerDelivery(rec triggerDelivery) error", Description: "Atomic pending journal write before debit."},
			{Name: "trigger-debit", File: "trigger.go", Symbol: "func (d *daemon) ensureTriggerDebit(rec triggerDelivery) (bool, error)", Description: "Exactly-once ledger debit for a pending unit."},
			{Name: "trigger-publish", File: "trigger.go", Symbol: "func (d *daemon) deliverTrigger(rec triggerDelivery) error", Description: "Publishes deterministic snapshot unless already published."},
			{Name: "trigger-recognize", File: "trigger.go", Symbol: "func (d *daemon) triggerDeliveryPublished(rec triggerDelivery) bool", Description: "Recognizes an already-published trigger commit by walking the accumulation branch."},
			{Name: "trigger-complete", File: "trigger.go", Symbol: "func (d *daemon) completeTriggerDelivery(rec triggerDelivery) error", Description: "Drops debit marker then removes pending journal."},
			{Name: "trigger-restore", File: "trigger.go", Symbol: "func (d *daemon) restoreTriggerDelivery(rec triggerDelivery) error", Description: "Idempotent unit restore on failed delivery."},
			{Name: "trigger-reconcile", File: "trigger.go", Symbol: "func (d *daemon) reconcileTriggerDeliveries()", Description: "Startup retry/recognition for all pending trigger deliveries."},
			{Name: "trigger-ledger", File: "trigger.go", Symbol: "func (d *daemon) compactTriggerLedger(st *triggerLedgerState, pipeline string, pos int)", Description: "Ledger compaction retains unresolved/pending-referenced identities."},
			{Name: "trigger-ledger-type", File: "trigger.go", Symbol: "type triggerLedgerState struct", Description: "Authoritative ledger fields: Accum, Debits, Processed."},
		},
		Properties: []string{
			PropertyIDModelConsistent,
			PropertyIDNoAckLoss,
			PropertyIDTerminalImmutable,
			PropertyIDReconciliationIdempotent,
			PropertyIDImmutableExecutionID,
		},
		Notes: []string{
			"Pending/debited/published are derived phases over the pending journal file, the ledger debit marker and the deterministic commit on the accumulation branch; only the journal record and ledger are persisted, with no phase enum.",
			"The ledger's numeric Accum and processed source-delivery identities (Processed) are a separate accounting layer not modeled as states: duplicate source delivery adds no bytes/fires no commit, and compaction prunes processed identities only above a 1024-entry floor and only when the source delivery is acknowledged delivered and not pending-referenced.",
			"Legacy versionless/bare ledgers and .seen.json replay windows migrate once; migration is outside this machine.",
			"Pending order is oldest-ordinal first; ordering is operational, not state.",
		},
	}
}

func watchJournalMachine() Machine {
	return Machine{
		ID:                 MachineWatchJournal,
		Title:              "Watch journal commit intent",
		States:             []State{watchClean, watchPending},
		InitialStates:      []State{watchClean},
		TerminalStates:     nil,
		AcknowledgedStates: []State{watchClean},
		Identity: &IdentitySpec{
			Name:        "watch target identity",
			Description: "The journal target (repo, branch, prefix) is the fixed destination identity; pending commit ids are per-publish intent and are adopted/aborted before a new attempt.",
			Fields:      []string{"target.repo", "target.branch", "target.prefix"},
			Boundary:    "watch-target",
		},
		Operations: []Transition{
			{
				Operation: "begin_publish", From: []State{watchClean}, To: watchPending,
				Kind: KindProgress, IdentityEffect: IdentityPreserve, Effects: []Effect{EffectLocalState},
				Description: "A commit is started and the pending intent (commit id, changes) is atomically persisted before filling; journal write failure aborts the open commit and stays clean.",
				Boundary:    "watch-publish",
			},
			{
				Operation: "publish_success", From: []State{watchPending}, To: watchClean,
				Kind: KindSuccess, IdentityEffect: IdentityPreserve, Effects: []Effect{EffectLocalState},
				Description: "Commit finish succeeds and entries/lastCommit are persisted with the pending intent cleared.",
				Boundary:    "watch-publish",
			},
			{
				Operation: "abort_on_error", From: []State{watchPending}, To: watchClean,
				Kind: KindFailure, IdentityEffect: IdentityPreserve, Effects: []Effect{EffectLocalState},
				Description: "Source read/put/delete failure, unknown change kind, or ErrConflict aborts the pending commit and clears the intent.",
				Boundary:    "watch-abort",
			},
			{
				Operation: "finish_unknown", From: []State{watchPending}, To: watchPending,
				Kind: KindFailure, IdentityEffect: IdentityPreserve, Effects: []Effect{EffectLocalState},
				Description: "FinishCommit returned an error other than conflict; the response may have been lost after commit, so the pending intent stays for adopt on next Sync/restart.",
				Boundary:    "watch-publish",
			},
			{
				Operation: "record_failed", From: []State{watchPending}, To: watchPending,
				Kind: KindFailure, IdentityEffect: IdentityPreserve, Effects: []Effect{EffectLocalState},
				Description: "The revision finished but persisting the next journal failed; the on-disk pending intent lets the next Sync adopt the finished commit.",
				Boundary:    "watch-publish",
			},
		},
		Recovery: []RecoveryRule{
			{
				Name: "watch_pending_resolve", From: []State{watchPending}, To: []State{watchPending, watchClean},
				Description: "resolvePending inspects the pending commit: finished adopts it into entries/lastCommit and clears the intent (no duplicate revision), unfinished deletes it and rescans, missing clears; an inspect/journal write error leaves pending for retry.",
				Boundary:    "watch-resolve",
			},
		},
		Boundaries: []Boundary{
			{Name: "watch-target", File: "internal/watch/watch.go", Symbol: "type Target struct", Description: "Fixed watch target identity stored in the journal."},
			{Name: "watch-publish", File: "internal/watch/watch.go", Symbol: "func (e *Engine) publish(changes []Change) (Result, error)", Description: "Start commit, persist pending, fill, finish, record; ambiguous finish keeps pending."},
			{Name: "watch-resolve", File: "internal/watch/watch.go", Symbol: "func (e *Engine) resolvePending() error", Description: "Restart/sync resolution: adopt finished, abandon unfinished, clear missing."},
			{Name: "watch-abort", File: "internal/watch/watch.go", Symbol: "func (e *Engine) abortPending() error", Description: "Deletes open pending commit and clears intent."},
			{Name: "watch-write", File: "internal/watch/watch.go", Symbol: "func (e *Engine) writeAndAssign(next *State) error", Description: "Atomic journal write and in-memory assignment; failure leaves prior on-disk intent."},
			{Name: "watch-conflict", File: "internal/watch/watch.go", Symbol: "ErrConflict = errors.New", Description: "Stale-head refusal clears the pending intent and retries from the new head."},
			{Name: "watch-corrupt", File: "internal/watch/watch.go", Symbol: "ErrJournalCorrupt = errors.New", Description: "Corrupt journal is an explicit error repaired only by RebuildState."},
		},
		Properties: []string{
			PropertyIDModelConsistent,
			PropertyIDNoAckLoss,
			PropertyIDTerminalImmutable,
			PropertyIDReconciliationIdempotent,
			PropertyIDImmutableExecutionID,
		},
		Notes: []string{
			"The journal has no terminal state: clean is the idle/converged state and can begin a new publication; recovery is a fixed point on clean.",
			"Corrupt journal/missing journal rebuild is represented by the watch engine's explicit error and RebuildState path, not a persisted state; the pending commit id is immutable while pending and cannot be replaced without resolve/abort.",
			"Target mismatch is a configuration error, not corruption, and is not modeled as a state.",
		},
	}
}

func orphanCheckpointMachine() Machine {
	return Machine{
		ID:    MachineOrphanCheckpoint,
		Title: "Derived orphan recovery checkpoint",
		States: []State{
			orphanCheckpointMissing,
			orphanCheckpointValid,
			orphanCheckpointCorrupt,
		},
		InitialStates:      []State{orphanCheckpointMissing},
		TerminalStates:     nil,
		AcknowledgedStates: []State{orphanCheckpointValid},
		Identity:           nil,
		Operations: []Transition{
			{
				Operation: "scan_baseline", From: []State{orphanCheckpointMissing}, To: orphanCheckpointValid,
				Kind: KindSuccess, IdentityEffect: IdentityPreserve, Effects: []Effect{EffectLocalState},
				Description: "No checkpoint exists: a full baseline orphan scan runs and the new ref checkpoint is written only after the scan completes.",
				Boundary:    "orphan-baseline",
			},
			{
				Operation: "recover_corrupt", From: []State{orphanCheckpointCorrupt}, To: orphanCheckpointValid,
				Kind: KindSuccess, IdentityEffect: IdentityPreserve, Effects: []Effect{EffectLocalState},
				Description: "A corrupt, unreadable or wrong-version checkpoint is discarded and rebuilt by the full baseline scan.",
				Boundary:    "orphan-load",
			},
			{
				Operation: "observe_corrupt", From: []State{orphanCheckpointValid}, To: orphanCheckpointCorrupt,
				Kind: KindFailure, IdentityEffect: IdentityPreserve, Effects: []Effect{EffectLocalState},
				Description: "External corruption or a wrong-version file is observed on load and triggers the baseline rebuild path.",
				Boundary:    "orphan-load",
			},
			{
				Operation: "incremental_scan", From: []State{orphanCheckpointValid}, To: orphanCheckpointValid,
				Kind: KindProgress, IdentityEffect: IdentityPreserve, Effects: []Effect{EffectLocalState},
				Description: "Diff refs, always check indexed incomplete-publication candidates, scan only affected repositories, then write the new checkpoint after the scan completes.",
				Boundary:    "orphan-incremental",
			},
		},
		Recovery: []RecoveryRule{
			{
				Name: "orphan_missing_rebuild", From: []State{orphanCheckpointMissing}, To: []State{orphanCheckpointMissing, orphanCheckpointValid},
				Description: "A missing checkpoint triggers the full baseline scan; a scan or checkpoint write failure leaves it missing for a later retry.",
				Boundary:    "orphan-incremental",
			},
			{
				Name: "orphan_corrupt_rebuild", From: []State{orphanCheckpointCorrupt}, To: []State{orphanCheckpointCorrupt, orphanCheckpointValid},
				Description: "A corrupt/wrong-version checkpoint is discarded and rebuilt by the full baseline scan; no old ref snapshot is trusted.",
				Boundary:    "orphan-load",
			},
		},
		Boundaries: []Boundary{
			{Name: "orphan-load", File: "internal/recovery/orphan.go", Symbol: "func (c *Coordinator) loadOrphanCheckpoint() (orphanCheckpoint, bool)", Description: "Checkpoint load validates version and refs; invalid returns false."},
			{Name: "orphan-save", File: "internal/recovery/orphan.go", Symbol: "func (c *Coordinator) saveOrphanCheckpoint(refs map[string]map[string]string) error", Description: "Atomic checkpoint write after a completed scan."},
			{Name: "orphan-incremental", File: "internal/recovery/orphan.go", Symbol: "func (c *Coordinator) reconcileOrphanCommitsIncremental()", Description: "Incremental ref diff scan and checkpoint update."},
			{Name: "orphan-baseline", File: "internal/recovery/orphan.go", Symbol: "func (c *Coordinator) scanAllOrphans()", Description: "Full baseline scan used when no valid checkpoint exists."},
			{Name: "orphan-candidates", File: "internal/recovery/orphan.go", Symbol: "func (c *Coordinator) checkIncompleteOrphanCandidates()", Description: "Indexed incomplete-publication candidates are always checked."},
		},
		Properties: []string{
			PropertyIDModelConsistent,
			PropertyIDNoAckLoss,
			PropertyIDTerminalImmutable,
			PropertyIDReconciliationIdempotent,
		},
		Notes: []string{
			"The checkpoint is derived acceleration state with no terminal state; valid is the converged state and repeated reconciliation is a fixed point.",
			"The durable orphan report (recovery/orphans.json) is the observation; checkpoint ref writes happen only after a completed scan so a crash leaves the previous checkpoint for the next safe rescan.",
			"Operation journal and unresolved delivery index are not separate machines here: journal is recovery.operation_journal and the delivery index's crash ordering is a representation of publication.delivery (phantom keys rebuild from authoritative records).",
		},
	}
}
