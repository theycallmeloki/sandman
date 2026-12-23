package main

// Startup recovery and operation-journal wiring.
//
// Reconciliation logic — operation-journal replay, publication/delivery
// recovery, branch-retarget replay, orphan detection, and the incremental
// orphan checkpoint — lives in internal/recovery with explicit dependencies
// on the commit store, delivery journal (including its derived unresolved
// index), and operation journal. This file wires the daemon's runtime state
// and daemon-owned hooks into those entry points. The transaction
// coordinator resume below is daemon-specific scheduling and calls back into
// the recovery package for its journal reads/writes.

import (
	"log"

	"sandman/client"
	"sandman/internal/recovery"
)

// Operation journal spellings preserved for package-main callers.
const (
	opKindPublication    = recovery.KindPublication
	opKindTransaction    = recovery.KindTransaction
	opKindBranchRetarget = recovery.KindBranchRetarget

	opStateOpen    = recovery.StateOpen
	opStateApplied = recovery.StateApplied

	opStepOpened      = recovery.StepOpened
	opStepPublished   = recovery.StepPublished
	opStepRetargeted  = recovery.StepRetargeted
	opStepApplied     = recovery.StepApplied
	opStepCoordinated = recovery.StepCoordinated
)

type operationRecord = recovery.OperationRecord
type orphanEntry = recovery.OrphanEntry
type orphanReport = recovery.OrphanReport

func (d *daemon) journal() *recovery.Journal {
	return recovery.NewJournal(d.state)
}

func (d *daemon) recoveryCoordinator() *recovery.Coordinator {
	rt := d.runtime()
	var st recovery.Store
	if d.store != nil {
		st = d.store
	}
	return recovery.New(recovery.Deps{
		StateDir:    d.state,
		Store:       st,
		Publication: rt.deliveryStore,
		Hooks: recovery.Hooks{
			ConsumeDelivery:    d.consumeCommitDelivery,
			TriggerCommit:      d.triggerForCommit,
			LockBranchRetarget: func() func() { rt.branchRetargetMu.Lock(); return rt.branchRetargetMu.Unlock },
			LockOrphanReport:   func() func() { rt.orphanReportMu.Lock(); return rt.orphanReportMu.Unlock },
			TransactionStaged:  func(id string) bool { return d.txExists(id) == nil },
			ResumeTransaction:  d.resumeTransactionOperation,
		},
	})
}

func (d *daemon) operationJournalDir() string {
	return recovery.JournalDir(d.state)
}

func (d *daemon) operationJournalPath(kind, id string) string {
	return recovery.JournalPath(d.state, kind, id)
}

func (d *daemon) saveOperationJournal(rec *operationRecord) error {
	return d.journal().Save(rec)
}

func (d *daemon) loadOperationJournal(kind, id string) (*operationRecord, error) {
	return d.journal().Load(kind, id)
}

func (d *daemon) removeOperationJournal(kind, id string) {
	d.journal().Remove(kind, id)
}

func (d *daemon) allOperationJournals() []operationRecord {
	return d.journal().All()
}

// markOperationStep records progress for inspection. A failed write is
// logged, never propagated: progress is not authoritative.
func (d *daemon) markOperationStep(kind, id, step string) {
	d.journal().MarkStep(kind, id, step)
}

// ---- publication operations ----

func (d *daemon) beginPublicationOperation(cm client.Commit, repo, branch string, notify bool) error {
	return d.recoveryCoordinator().BeginPublication(cm, repo, branch, notify)
}

func (d *daemon) completePublicationOperation(commitID string) {
	d.recoveryCoordinator().CompletePublication(commitID)
}

// ---- branch retarget operations ----

func branchRetargetOpID(repo, branch string) string {
	return recovery.BranchRetargetOpID(repo, branch)
}

func (d *daemon) beginBranchRetargetOperation(repo, branch, head, prevHead string) error {
	return d.recoveryCoordinator().BeginBranchRetarget(repo, branch, head, prevHead)
}

// finishBranchRetargetOperation removes the retarget journal once the head
// move and a durable delivery intent (or already-delivered record) both
// exist. If the trigger could not persist the delivery, the journal stays
// for startup recovery to retry.
func (d *daemon) finishBranchRetargetOperation(repo, branch, head string) {
	d.recoveryCoordinator().FinishBranchRetarget(repo, branch, head)
}

// ---- transaction operations ----

func (d *daemon) markTransactionOperationCoordinated(id string) {
	d.recoveryCoordinator().MarkTransactionCoordinated(id)
}

func (d *daemon) completeTransactionOperation(id string) {
	d.recoveryCoordinator().CompleteTransaction(id)
}

// ---- startup reconciliation ----

// reconcileOperationJournal finishes operations whose terminal step was
// interrupted. Rollback of a half-applied transaction is reconcileTransactions'
// job; this function only sees records whose transaction directory is gone.
func (d *daemon) reconcileOperationJournal() {
	d.recoveryCoordinator().ReconcileOperations()
}

// runStartupRecovery runs the daemon's ordered startup reconciliation through
// the recovery coordinator, with daemon-owned phases supplied as hooks.
func (d *daemon) runStartupRecovery() {
	d.reconcilePromotionRecords()
	d.reconcileApprovalRecords()
	d.recoveryCoordinator().RunStartup(recovery.StartupHooks{
		ReconcileTransactions: d.reconcileTransactions,
		RebuildIndexes: func() {
			d.rebuildPipelineSubscriberIndex()
			if err := d.rebuildPipelineInputIndex(); err != nil {
				log.Printf("sandman: pipeline input index rebuild: %v", err)
			}
			d.loadProvenanceIndexAtStartup()
		},
		RestoreBackground: func() {
			d.jobRecovery().RespawnBackgroundJobs()
			d.resumeBackfills()
			d.restartCronTickers()
		},
		ReconcileTriggerDeliveries: d.reconcileTriggerDeliveries,
	})
}

// ---- transaction coordinator resume ----

// resumeTransactionOperation restarts the coordinator for an applied
// transaction whose transaction directory is gone. It is a no-op when the
// record is absent, not yet applied, or the staged transaction is still
// present. The coordinator scheduling is idempotent: a head job already
// recorded for the applied pipeline version is reused, never duplicated.
func (d *daemon) resumeTransactionOperation(id string) bool {
	rec, err := d.loadOperationJournal(opKindTransaction, id)
	if err != nil || rec == nil {
		return false
	}
	if rec.State != opStateApplied {
		return false
	}
	if d.txExists(id) == nil {
		return false // still staged; apply/rollback owns it
	}
	if len(rec.Pipelines) == 0 {
		d.removeOperationJournal(opKindTransaction, id)
		return false
	}
	final := make(map[string]client.Pipeline, len(rec.Pipelines))
	for _, name := range rec.Pipelines {
		prec, err := d.loadPipeline(name)
		if err != nil {
			log.Printf("transaction %s: recovery: applied pipeline %q is missing; dropping resume record", id, name)
			d.removeOperationJournal(opKindTransaction, id)
			return false
		}
		final[name] = prec.Pipeline
	}
	// The applied pipeline records, not the journal's payload, define the
	// graph: a stale or manually edited hint must never mis-order jobs.
	deps := transactionDeps(final)
	order, err := topoOrder(final, deps)
	if err != nil {
		log.Printf("transaction %s: recovery: dependency cycle in applied pipelines; dropping resume record", id)
		d.removeOperationJournal(opKindTransaction, id)
		return false
	}

	rt := d.runtime()
	rt.txResumeMu.Lock()
	if rt.txResuming[id] {
		rt.txResumeMu.Unlock()
		return true
	}
	rt.txResuming[id] = true
	rt.txResumeMu.Unlock()

	// Holds are installed before the goroutine so an arriving commit cannot
	// schedule the pipeline behind the coordinator's back. The coordinator
	// releases each hold exactly as the normal path does.
	rt.txHoldMu.Lock()
	for name := range final {
		rt.txHold[name] = true
		rt.txPending[name] = false
	}
	rt.txHoldMu.Unlock()
	d.ensureTransactionTickers(rec.Pipelines)

	// Capture the seam before starting the goroutine so a test clearing it
	// after the caller returns cannot race the read.
	fault := d.runtime().transactionFault
	go guard(func() {
		defer func() {
			rt.txResumeMu.Lock()
			delete(rt.txResuming, id)
			rt.txResumeMu.Unlock()
		}()
		d.txResumeCoordinate(final, deps, order)
		if fault != nil {
			if err := fault(txFaultAfterCoordinate); err != nil {
				return // crash before completion: the next startup retries
			}
		}
		d.markTransactionOperationCoordinated(id)
		d.completeTransactionOperation(id)
	})
	return true
}

// transactionDeps rebuilds the scheduling graph from persisted specs.
func transactionDeps(final map[string]client.Pipeline) map[string][]string {
	deps := map[string][]string{}
	for name, spec := range final {
		for _, s := range inputSides(spec.Input) {
			if s.Repo == "" || s.Repo == name {
				continue
			}
			if _, ok := final[s.Repo]; ok {
				deps[name] = append(deps[name], s.Repo)
			}
		}
	}
	return deps
}

// ensureTransactionTickers re-arms the applied transaction's cron schedules.
// A process death discards the in-memory tickers; startCronTicker is
// idempotent per derived repo, so this never restarts a live clock.
func (d *daemon) ensureTransactionTickers(names []string) {
	for _, name := range names {
		rec, err := d.loadPipeline(name)
		if err != nil {
			continue
		}
		for _, s := range inputSides(rec.Pipeline.Input) {
			if s.Cron != "" {
				d.startCronTicker(rec.Pipeline.Name, s.Name, s.Cron, s.Overwrite)
			}
		}
	}
}

// txResumeCoordinate is txCoordinate's idempotent twin: a pipeline whose
// applied version already has a head job for the current input pairing
// reuses that job instead of spawning a duplicate, then waits for it before
// scheduling consumers. This is what makes a crash before the coordinator's
// completion record safe to retry.
func (d *daemon) txResumeCoordinate(final map[string]client.Pipeline, deps map[string][]string, order []string) {
	scheduled := map[string]string{}
	for _, name := range order {
		for _, dep := range deps[name] {
			d.waitJobSettled(scheduled[dep])
		}
		rec, err := d.loadPipeline(name)
		if err != nil {
			d.txUnhold(name)
			continue
		}
		if id, ok := d.findCoordinatedHeadJob(rec); ok {
			scheduled[name] = id
			d.txUnhold(name)
			continue
		}
		last := ""
		for {
			rt := d.runtime()
			rt.txHoldMu.Lock()
			rt.txHold[name] = true
			rt.txPending[name] = false
			rt.txHoldMu.Unlock()
			last = d.scheduleHeadJob(rec)
			rt.txHoldMu.Lock()
			again := rt.txPending[name]
			rt.txHold[name] = false
			rt.txHoldMu.Unlock()
			if !again {
				break
			}
		}
		scheduled[name] = last
		if last == "" {
			d.standbyIdle(rec)
		}
	}
	for name := range final {
		d.txUnhold(name)
	}
}

// findCoordinatedHeadJob reports a job already created for this pipeline
// version and the current input pairing. Version is load-bearing: an older
// version's terminal job for the same head must not suppress the new
// version's single head job.
func (d *daemon) findCoordinatedHeadJob(rec *pipelineRec) (string, bool) {
	heads := d.pairHeads(rec.Pipeline.Input)
	ids := make([]string, 0, len(heads))
	for _, h := range heads {
		if h.ID != "" {
			ids = append(ids, h.ID)
		}
	}
	if len(ids) == 0 {
		return "", false
	}
	want := makeActiveJobKey(rec.Pipeline.Name, ids)
	for _, j := range d.mustListJobs() {
		if j.Pipeline != rec.Pipeline.Name || j.Version != rec.Version {
			continue
		}
		if makeActiveJobKey(j.Pipeline, j.InputCommits) == want {
			return j.ID, true
		}
	}
	return "", false
}
