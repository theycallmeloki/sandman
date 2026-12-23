package main

// Daemon-side host adapter for internal/transactions. The transaction
// manager calls these narrow hooks for validation, pipeline persistence,
// cron ticker state, trigger holds, fault seams, and coordinator scheduling.
// All mutable state stays in daemon/runtimeState; this adapter holds only
// the daemon reference and the fault seam captured when the manager is
// created so an asynchronous coordinator cannot race a test clearing it.

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"sandman/client"
	"sandman/internal/transactions"
)

// txService builds a transaction manager bound to this daemon. The manager
// itself holds no mutable state, so one can be created per operation; the
// captured fault preserves the synchronous-seam read for the finish
// coordinator goroutine.
func (d *daemon) txService() *transactions.Manager {
	return transactions.New(&daemonTxHost{d: d, fault: d.runtime().transactionFault})
}

type daemonTxHost struct {
	d     *daemon
	fault func(step string) error
}

func (h *daemonTxHost) StateDir() string { return h.d.state }
func (h *daemonTxHost) Now() string      { return now() }
func (h *daemonTxHost) NewID() string    { return newTxID(h.d.name) }
func (h *daemonTxHost) NotFound(format string, args ...any) error {
	return notFound(format, args...)
}
func (h *daemonTxHost) Locks() transactions.Locks {
	return daemonTxLocks{rt: h.d.runtime()}
}

type daemonTxLocks struct {
	rt *runtimeState
}

func (l daemonTxLocks) LockFinish()      { l.rt.txFinishMu.Lock() }
func (l daemonTxLocks) UnlockFinish()    { l.rt.txFinishMu.Unlock() }
func (l daemonTxLocks) LockTx(id string) { l.rt.txLock(id).Lock() }
func (l daemonTxLocks) UnlockTx(id string) {
	l.rt.txLock(id).Unlock()
}

func (h *daemonTxHost) ValidateAndPlan(spec client.Pipeline, scope transactions.Scope) (client.Pipeline, error) {
	plan, err := h.d.validateAndPlanPipeline(spec, txScopeToPipeline(scope))
	if err != nil {
		return client.Pipeline{}, err
	}
	return plan.Spec, nil
}

func (h *daemonTxHost) LoadPipeline(name string) (transactions.PipelineState, error) {
	rec, err := h.d.loadPipeline(name)
	if err != nil {
		return transactions.PipelineState{}, err
	}
	return transactions.PipelineState{Spec: rec.Pipeline, Version: rec.Version, Existing: rec}, nil
}

func (h *daemonTxHost) ListPipelines() ([]client.PipelineInfo, error) {
	return h.d.listPipelinesFiltered(nil, "", false)
}

func (h *daemonTxHost) PipelinePath(name string) string { return h.d.pipelinePath(name) }
func (h *daemonTxHost) VersionPath(name string, version int) string {
	return h.d.versionPath(name, version)
}
func (h *daemonTxHost) VersionArchiveDir(name string) string {
	return filepath.Join(h.d.state, "pipelines", "versions", name)
}
func (h *daemonTxHost) DedupPath(name string) string { return h.d.dedupPath(name) }

func (h *daemonTxHost) RepoExists(name string) bool {
	_, err := os.Stat(h.d.store.RepoDir(name))
	return err == nil
}

// CreateRepo creates a deployment-requested repository inside the
// transaction's journaled apply; the transaction rolls it back if the apply
// fails.
func (h *daemonTxHost) CreateRepo(name string) error {
	return h.d.store.CreateRepo(name)
}

func (h *daemonTxHost) DeleteRepoIfEmpty(name string) error {
	return h.d.deleteRepoIfEmpty(name)
}

func (h *daemonTxHost) DeleteCommit(ref string) error { return h.d.deleteCommit(ref) }

func (h *daemonTxHost) IsNotFoundError(err error) bool { return errors.Is(err, errNotFound) }

func (h *daemonTxHost) ApplyCreate(spec client.Pipeline, scope transactions.Scope) (transactions.ApplyResult, error) {
	rec, err := h.d.applyCreate(pipelinePlan{Spec: spec}, txScopeToPipeline(scope))
	if err != nil {
		return transactions.ApplyResult{}, err
	}
	return transactions.ApplyResult{Version: rec.Version}, nil
}

func (h *daemonTxHost) ApplyUpdate(existing any, spec client.Pipeline, scope transactions.Scope) (transactions.ApplyResult, error) {
	rec, ok := existing.(*pipelineRec)
	if !ok || rec == nil {
		return transactions.ApplyResult{}, fmt.Errorf("transaction update: missing existing pipeline record")
	}
	nrec, err := h.d.applyUpdate(rec, spec, txScopeToPipeline(scope))
	if err != nil {
		return transactions.ApplyResult{}, err
	}
	return transactions.ApplyResult{Version: nrec.Version}, nil
}

func (h *daemonTxHost) CancelPipelineJobs(name string) { h.d.jobCancellation().CancelPipeline(name) }

func (h *daemonTxHost) CronTickerRunning(repo string) bool {
	h.d.cronMu.Lock()
	defer h.d.cronMu.Unlock()
	_, ok := h.d.cronTickers[repo]
	return ok
}

func (h *daemonTxHost) StopCronTicker(repo string) { h.d.stopCronTicker(repo) }

func (h *daemonTxHost) Fault(step string) error {
	if h.fault == nil {
		return h.d.txFault(step)
	}
	return h.fault(step)
}

func (h *daemonTxHost) Hold(names []string) {
	rt := h.d.runtime()
	rt.txHoldMu.Lock()
	for _, name := range names {
		rt.txHold[name] = true
	}
	rt.txHoldMu.Unlock()
}

func (h *daemonTxHost) ReleaseHolds(names []string) {
	rt := h.d.runtime()
	rt.txHoldMu.Lock()
	for _, name := range names {
		rt.txHold[name] = false
		rt.txPending[name] = false
	}
	rt.txHoldMu.Unlock()
}

func (h *daemonTxHost) RunAsync(fn func()) { go guard(fn) }

func (h *daemonTxHost) CoordinatePipelines(final map[string]client.Pipeline, deps map[string][]string, order []string) {
	h.d.txCoordinate(final, deps, order)
}

func (h *daemonTxHost) ResumeTransactionOperation(id string) bool {
	return h.d.resumeTransactionOperation(id)
}
