package main

// Meta plane, transaction adapters: staging, serialization, validation,
// finish/abort lifecycle, rollback, and transaction journal transitions live
// in internal/transactions. This file is the thin daemon-facing adapter that
// binds the package to daemon-owned state (runtime locks, pipeline store,
// cron tickers, job scheduling) and exposes the HTTP transaction surface.
//
// Transaction staging is serialized per transaction id; finish/abort take
// the control-plane lock before the per-transaction lock. The package
// drives those locks through daemonTxHost; the daemon runtime remains the
// single owner of all mutable runtime state.

import (
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"time"

	"sandman/client"
	"sandman/internal/execution"
	"sandman/internal/store"
	"sandman/internal/transactions"
)

// ---- storage adapters ----

func (d *daemon) txDir(id string) string {
	return transactions.Dir(d.state, id)
}

func (d *daemon) txExists(id string) error {
	return d.txService().Exists(id)
}

func newTxID(node string) string { return newID(node, "tx") }

// txJournalName is the finish attempt's durable journal. It lives in the
// transaction directory beside the staged operations; txOpNumber keeps it
// (and the rollback backups) from decoding as an operation.
const txJournalName = transactions.JournalName

// txOpNumber reports whether a transaction-directory entry is a staged
// operation file and its numeric position.
func txOpNumber(name string) (int, bool) { return transactions.OpNumber(name) }

// txOp is one staged operation (see internal/transactions.Op).
type txOp = transactions.Op

// txJournal is the durable finish journal (see internal/transactions.Journal).
type txJournal = transactions.Journal

// txJournalOp is one finish journal entry.
type txJournalOp = transactions.JournalOp

func (d *daemon) loadTxOps(id string) ([]txOp, error) {
	return d.txService().LoadOps(id)
}

func (d *daemon) txJournalPath(id string) string {
	return transactions.JournalPath(d.state, id)
}

func (d *daemon) loadTxJournal(id string) (*txJournal, error) {
	return d.txService().LoadJournal(id)
}

func (d *daemon) saveTxJournal(id string, j *txJournal) error {
	return d.txService().WriteJournal(id, j)
}

// ---- staging / lifecycle adapters ----

func (d *daemon) stageTxOp(id string, p client.Pipeline) error {
	return d.txService().Stage(id, p)
}

func (d *daemon) writeTxOpAtomic(id string, seq int, b []byte) error {
	return d.txService().WriteOpAtomic(id, seq, b)
}

func (d *daemon) startTransaction() (string, error) {
	return d.txService().Start()
}

// startDeployment opens an idempotent deployment transaction. The request
// carries the persistent idempotency key, request fingerprint, project name,
// and the declared repositories the server creates inside the transaction.
func (d *daemon) startDeployment(req client.DeploymentRequest) (*client.DeploymentOutcome, bool, error) {
	return d.txService().StartWithRequest(req)
}

func (d *daemon) deleteTransaction(id string) error {
	return d.txService().Delete(id)
}

func (d *daemon) finishDeployment(id string) (*client.DeploymentOutcome, error) {
	return d.txService().FinishOutcome(id)
}

func (d *daemon) loadTransactionOutcome(id string) (*client.DeploymentOutcome, error) {
	return d.txService().LoadOutcome(id)
}

func (d *daemon) findDeploymentOutcome(key string) (*client.DeploymentOutcome, error) {
	return d.txService().FindOutcomeByKey(key)
}

func (d *daemon) reconcileTransactions() {
	d.txService().Reconcile()
}

// ---- finish journal / validation adapters ----

const (
	txFaultAfterJournal    = transactions.FaultAfterJournal
	txFaultAfterApply      = transactions.FaultAfterApply
	txFaultAfterMark       = transactions.FaultAfterMark
	txFaultAfterArtifacts  = transactions.FaultAfterArtifacts
	txFaultAfterCoordinate = transactions.FaultAfterCoordinate
)

// txFault returns the injected crash for a step, when configured.
func (d *daemon) txFault(step string) error {
	if f := d.runtime().transactionFault; f != nil {
		return f(step)
	}
	return nil
}

// txKnownNames is the set of pipeline names the staged operations will
// produce or update.
func txKnownNames(ops []txOp) map[string]client.Pipeline {
	return transactions.KnownNames(ops)
}

func txScopeToPipeline(s transactions.Scope) pipelineScope {
	return pipelineScope{
		repoExists:        s.RepoExists,
		portTaken:         s.PortTaken,
		specCommitStarted: s.SpecCommitStarted,
	}
}

func (d *daemon) txApplyScope(final map[string]client.Pipeline, hook func(string) error) pipelineScope {
	return txScopeToPipeline(d.txService().ApplyScope(final, hook))
}

func (d *daemon) prepareTxJournalOp(id string, idx int, op *txOp) (*txJournalOp, *pipelineRec, error) {
	entry, existing, err := d.txService().PrepareJournalOp(id, idx, op)
	if err != nil {
		return nil, nil, err
	}
	rec, _ := existing.(*pipelineRec)
	return entry, rec, nil
}

func (d *daemon) finishTransaction(id string) error {
	return d.txService().Finish(id)
}

func (d *daemon) rollbackTxJournal(id string, j *txJournal) error {
	return d.txService().RollbackJournal(id, j)
}

// stopCronTicker stops exactly one cron schedule, identified by its derived
// repository.
func (d *daemon) stopCronTicker(repo string) {
	d.cronMu.Lock()
	if t, ok := d.cronTickers[repo]; ok {
		t.cancel()
		delete(d.cronTickers, repo)
	}
	d.cronMu.Unlock()
}

// deleteRepoIfEmpty removes a repository a transaction created, but only
// while it holds no commits: a commit arriving meanwhile is another
// writer's data, never the transaction's to discard.
func (d *daemon) deleteRepoIfEmpty(name string) error {
	if name == "" || name == "spec" {
		return nil
	}
	if _, err := os.Stat(d.store.RepoDir(name)); err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	if len(d.repoCommitRecs(name)) > 0 {
		return nil
	}
	return d.store.DeleteRepo(name, true)
}

// ---- head-job coordination ----

// A held pipeline ignores event-driven triggers: the transaction's
// coordinator is the sole scheduler for it until its head job is settled.
// txPending records a commit that arrived while held, so the coordinator
// re-schedules rather than missing it.

// txNoteTrigger reports whether the pipeline's event-driven trigger must be
// suppressed (held); the arrival is then recorded for the coordinator.
func (d *daemon) txNoteTrigger(name string) bool {
	rt := d.runtime()
	rt.txHoldMu.Lock()
	defer rt.txHoldMu.Unlock()
	if rt.txHold[name] {
		rt.txPending[name] = true
		return true
	}
	return false
}

// topoOrder returns the staged pipeline names in dependency order.
func topoOrder(final map[string]client.Pipeline, deps map[string][]string) ([]string, error) {
	return transactions.TopoOrder(final, deps)
}

// txCoordinate schedules each staged pipeline's head job in dependency
// order: a pipeline waits until every in-transaction pipeline it consumes
// has settled — the exact job the coordinator scheduled for it is terminal
// (a goroutine-registration race would otherwise let the downstream
// schedule against a stale head) — then claims the head job, re-scheduling
// if a commit arrived while it was being scheduled, so exactly one job
// processes the coherent post-transaction head.
func (d *daemon) txCoordinate(final map[string]client.Pipeline, deps map[string][]string, order []string) {
	scheduled := map[string]string{} // pipeline -> id of its coordinator-scheduled head job
	for _, name := range order {
		for _, dep := range deps[name] {
			d.waitJobSettled(scheduled[dep])
		}
		rec, err := d.loadPipeline(name)
		if err != nil {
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
			last = d.scheduleHeadJobMode(rec, execution.ModeTransaction)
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
			d.standbyIdle(rec) // a standby pipeline with nothing to process parks in standby
		}
	}
}

func (d *daemon) txUnhold(name string) {
	rt := d.runtime()
	rt.txHoldMu.Lock()
	rt.txHold[name] = false
	rt.txPending[name] = false
	rt.txHoldMu.Unlock()
}

// waitJobSettled blocks until the named job's record is terminal. An
// empty id (nothing was scheduled) settles immediately. The wait is
// bounded: a job wedged in a broken gate or hung remote attempt must not
// hold the transaction's trigger suppression forever. A record that has
// been absent for a grace window is treated as settled — the schedule
// path returns the job id before the runJob goroutine writes the record
// (async), so a missing record is first a not-yet-written race, and only
// after the window a deletion (a deleted job cannot run the head).
func (d *daemon) waitJobSettled(id string) {
	if id == "" {
		return
	}
	deadline := time.Now().Add(5 * time.Minute)
	var missingSince time.Time
	for time.Now().Before(deadline) {
		rec, err := d.loadJobRec(id)
		if err != nil {
			if missingSince.IsZero() {
				missingSince = time.Now()
			} else if time.Since(missingSince) > 5*time.Second {
				return // record deleted: it cannot run the head
			}
		} else {
			missingSince = time.Time{}
			if rec.State != stateRunning && rec.State != stateQueued {
				return
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	log.Printf("transaction: job %s did not settle within 5m; proceeding without it", id)
}

// ---- HTTP surface ----

func (d *daemon) startTransactionH(w http.ResponseWriter, r *http.Request) error {
	// The historical start request has no body; an optional JSON body adds
	// persistent deployment identity (idempotencyKey/requestHash/project and
	// server-owned repos) without changing the response's existing "id".
	var req client.DeploymentRequest
	if err := decodeBody(r, &req); err != nil {
		return fmt.Errorf("invalid request body: %w", err)
	}
	for _, repo := range req.Repos {
		if !store.ValidName(repo) {
			return fmt.Errorf("invalid repo name %q", repo)
		}
	}
	if err := d.validateDeploymentWorkspaceScope(req); err != nil {
		return err
	}
	out, _, err := d.startDeployment(req)
	if err != nil {
		return err
	}
	if out.ID == "" {
		out.ID = out.TransactionID
	}
	if out.TransactionID == "" {
		out.TransactionID = out.ID
	}
	writeJSON(w, out)
	return nil
}

func (d *daemon) finishTransactionH(w http.ResponseWriter, r *http.Request) error {
	id := r.PathValue("id")
	out, err := d.finishDeployment(id)
	if err != nil {
		// A recorded rejection/abort is returned as the original error; a
		// duplicate finish of a completed deployment returns its durable
		// outcome above instead.
		return err
	}
	if out == nil {
		out = &client.DeploymentOutcome{ID: id, TransactionID: id, Status: client.DeploymentStatusFinished}
	}
	if out.ID == "" {
		out.ID = id
	}
	if out.TransactionID == "" {
		out.TransactionID = id
	}
	if out.Status == "" {
		out.Status = client.DeploymentStatusFinished
	}
	if out.Status == client.DeploymentStatusFinished {
		if err := d.assignDeploymentOwnership(out); err != nil {
			return err
		}
	}
	writeJSON(w, out)
	return nil
}

// transactionOutcomeH returns the durable outcome of a transaction,
// including a completed deployment after its open transaction directory was
// removed.
func (d *daemon) transactionOutcomeH(w http.ResponseWriter, r *http.Request) error {
	id := r.PathValue("id")
	out, err := d.loadTransactionOutcome(id)
	if err != nil {
		return err
	}
	if out == nil {
		return notFound("transaction %q has no recorded outcome", id)
	}
	writeJSON(w, out)
	return nil
}

// deploymentOutcomeH returns the durable deployment outcome recorded for an
// idempotency key; it is the retry/discovery lookup after a lost response.
func (d *daemon) deploymentOutcomeH(w http.ResponseWriter, r *http.Request) error {
	key := r.PathValue("key")
	out, err := d.findDeploymentOutcome(key)
	if err != nil {
		return err
	}
	if out == nil {
		return notFound("deployment %q not found", key)
	}
	writeJSON(w, out)
	return nil
}

func (d *daemon) deleteTransactionH(w http.ResponseWriter, r *http.Request) error {
	id := r.PathValue("id")
	if err := d.deleteTransaction(id); err != nil {
		return err
	}
	writeJSON(w, map[string]string{"id": id, "status": "deleted"})
	return nil
}

// listTransactionsH lists every open transaction with its staged
// operation count (a finished transaction is removed, so what remains is
// open by construction).
func (d *daemon) listTransactionsH(w http.ResponseWriter, r *http.Request) error {
	entries, err := os.ReadDir(filepath.Join(d.state, "transactions"))
	if err != nil {
		if os.IsNotExist(err) {
			writeJSON(w, []client.Transaction{})
			return nil
		}
		return err
	}
	var out []client.Transaction
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		ops, err := d.loadTxOps(e.Name())
		if err != nil {
			continue
		}
		out = append(out, client.Transaction{ID: e.Name(), Ops: txOpViews(ops)})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	writeJSON(w, out)
	return nil
}

// inspectTransactionH returns one transaction with its staged operations.
func (d *daemon) inspectTransactionH(w http.ResponseWriter, r *http.Request) error {
	id := r.PathValue("id")
	if err := d.txExists(id); err != nil {
		return err
	}
	ops, err := d.loadTxOps(id)
	if err != nil {
		return err
	}
	writeJSON(w, client.Transaction{ID: id, Ops: txOpViews(ops)})
	return nil
}

// txOpViews summarizes staged operations for the transaction surface.
func txOpViews(ops []txOp) []client.TxOpView {
	out := make([]client.TxOpView, 0, len(ops))
	for _, op := range ops {
		out = append(out, client.TxOpView{Kind: op.Kind, Pipeline: op.Spec.Name})
	}
	return out
}
