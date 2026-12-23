package main

// Job crash recovery: startup stale-job repair, managed-output commit
// reconciliation, background respawn, and the lock-free panic wedge-breaker.

import (
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	"sandman/client"
)

// jobRecoveryService is the narrow job-recovery boundary: startup stale-job
// repair and managed-output reconciliation, background respawn, and the
// panic wedge-breaker. The production adapter preserves the existing startup
// ordering, idempotence, and evidence retention.
type jobRecoveryService interface {
	MarkStale()
	ReconcileManagedOutputs()
	RespawnBackgroundJobs()
	SettlePanicked(id string)
}

// daemonJobRecovery is the production adapter over the daemon's existing
// job recovery helpers.
type daemonJobRecovery struct{ d *daemon }

func (r daemonJobRecovery) MarkStale() { r.d.markStaleJobsFailed() }

func (r daemonJobRecovery) ReconcileManagedOutputs() {
	r.d.reconcileManagedOutputCommits()
}

func (r daemonJobRecovery) RespawnBackgroundJobs() { r.d.respawnBackgroundJobs() }

func (r daemonJobRecovery) SettlePanicked(id string) { r.d.settlePanicJob(id) }

// jobRecovery returns the daemon's production recovery service.
func (d *daemon) jobRecovery() jobRecoveryService {
	return daemonJobRecovery{d: d}
}

// markStaleJobsFailed repairs the state after a daemon restart: only
// committed state survives a control-plane restart, so a job that was
// running when the daemon died can never finish here (its container was
// orphaned and will be pruned) — it is recorded failed with the reason
// 'daemon restarted mid-job' rather than left dangling. Committed data
// and repos stay intact, and a standby pipeline whose in-flight work was
// lost that way has no pending work left and returns to standby, to be
// re-triggered by fresh input.
func (d *daemon) markStaleJobsFailed() {
	// rebuild the in-memory job indexes from the durable records first:
	// the active set is the trigger path's only view of in-flight work,
	// the output index is the only producer lookup, and the terminal
	// transitions below remove each stale job from both
	d.rebuildActiveJobIndex()
	d.rebuildOutputJobIndex()
	for _, j := range d.mustListJobs() {
		if j.State == stateRunning || j.State == stateQueued {
			// Preserve the evidence the job already produced: a job that
			// was executing keeps its real start and observed image
			// digest, so the failed record still distinguishes queue wait
			// from execution and names what ran. A queued job keeps an
			// empty ExecutionStarted (explicit unknown).
			// The publication delivery that created the job is preserved: a
			// delivery retried after the restart reads it back and does not
			// spawn a duplicate for a wave already recorded.
			var rec jobRec
			loaded := false
			if b, err := os.ReadFile(filepath.Join(d.jobDir(j.ID), "job.json")); err == nil {
				if json.Unmarshal(b, &rec) == nil {
					loaded = true
				}
			}
			if !loaded {
				rec = jobRec{ID: j.ID, Pipeline: j.Pipeline, InputCommits: j.InputCommits,
					OutputCommit: j.OutputCommit, Started: j.Started,
					ExecutionStarted: j.ExecutionStarted,
					Image:            j.Image, ImageDigest: j.ImageDigest}
			}
			// Preserve the durable execution request — including the
			// explicit input bindings/version and input snapshot — so a
			// restarted daemon can still reconstruct exactly what the
			// stale job was bound to, never a fresh branch head.
			if len(rec.InputCommits) == 0 && len(j.InputCommits) > 0 {
				rec.InputCommits = j.InputCommits
			}
			rec.ID = j.ID
			rec.Pipeline = j.Pipeline
			if err := d.jobRecorder(&rec).Fail(reasonDaemonRestarted, "restart failure"); err != nil {
				// persistJob logged the failure and recorded it on the
				// pipeline when possible; continue recovering other jobs.
				log.Printf("job %s: restart failure persistence: %v", rec.ID, err)
			}
			if !jobIsHistoricalRec(&rec) {
				if p, err := d.loadPipeline(j.Pipeline); err == nil && p.Pipeline.Standby && p.State == stateRunning {
					p.State = stateStandby
					if err := d.persistPipeline(p, "standby after restart"); err != nil {
						// logged by persistPipeline; remaining recovery continues.
						log.Printf("pipeline %s: standby after restart persistence: %v", p.Pipeline.Name, err)
					}
				}
			}
		}
	}
	// Terminal non-publication jobs interrupted between durable terminal
	// record and managed-commit disposal are recovered after restart.
	d.reconcileManagedOutputCommits()
}

// reconcileManagedOutputCommits performs the idempotent startup recovery
// for terminal jobs whose managed output commit was left open. Only jobs
// whose durable outcome says the revision must not publish (suppressed,
// quarantined, or retained) are touched: suppressed/quarantined commits are
// abandoned; retained partial output is uploaded from any surviving staged
// directory and marked retained. Published/normal paths and user commits are
// never modified.
func (d *daemon) reconcileManagedOutputCommits() {
	if d == nil || d.store == nil || d.state == "" {
		return
	}
	for _, j := range d.mustListJobs() {
		if !terminalJobState(j.State) || j.OutputCommit == "" {
			continue
		}
		rec, err := d.loadJobRec(j.ID)
		if err != nil {
			continue
		}
		cm, err := d.store.LoadCommitByID(rec.OutputCommit)
		if err != nil {
			cm = nil
		}
		openCommit := cm != nil && !cm.Finished && !client.IsTerminalManagedLifecycle(cm.Lifecycle)
		// Crash recovery converges missing dispositions only for jobs that
		// carry disposition anchors (new settlement contract) or whose managed
		// output commit is still open. Historical unanchored jobs with closed
		// outputs are left to the bounded backfill path so daemon startup
		// does not synchronously rewrite the whole job history.
		if rec.DispositionID != "" || rec.DispositionHash != "" || openCommit {
			if err := d.ensureProducerDisposition(rec); err != nil {
				log.Printf("job %s: recover producer disposition: %v", rec.ID, err)
			}
		}
		pub := ""
		if rec.Outcome != nil {
			pub = rec.Outcome.Publication
		}
		if pub == "" && rec.Quality != nil && !rec.Quality.Passed {
			pub = client.PublicationOutcomeSuppressed
		}
		switch pub {
		case client.PublicationOutcomeSuppressed, client.PublicationOutcomeQuarantined, client.PublicationOutcomeRetained:
		default:
			continue
		}
		if cm == nil || cm.Finished || client.IsTerminalManagedLifecycle(cm.Lifecycle) {
			continue
		}
		if pub == client.PublicationOutcomeRetained {
			outDir := filepath.Join(d.jobDir(rec.ID), "out")
			if info, statErr := os.Stat(outDir); statErr == nil && info.IsDir() {
				if err := d.store.AddFilesFromDir(cm.ID, outDir); err != nil {
					log.Printf("job %s: recover retained output upload: %v", rec.ID, err)
				}
			}
			if _, err := d.store.RetainManagedCommit(cm.ID, fmt.Sprintf("recovered retained partial output for job %s (%s)", rec.ID, pub)); err != nil && !client.IsTerminalManagedLifecycle(cm.Lifecycle) {
				log.Printf("job %s: recover retained output commit %s: %v", rec.ID, cm.ID, err)
			}
			continue
		}
		if _, err := d.store.AbandonManagedCommit(cm.ID, fmt.Sprintf("recovered %s output commit for terminal job %s", pub, rec.ID)); err != nil && !client.IsTerminalManagedLifecycle(cm.Lifecycle) {
			log.Printf("job %s: recover abandon output commit %s: %v", rec.ID, cm.ID, err)
		}
	}
}

// respawnBackgroundJobs resurrects spout and service pipelines after a
// daemon restart. Their jobs died with the old process (markStaleJobsFailed
// records them failed) and nothing else would bring them back: the pipeline
// record still says "running" — a restart never sets Stopped — so
// startPipeline is a no-op. Spouts resume from their preserved marker
// state; services re-materialize the current input head. Stopped or
// standby pipelines stay down (they are not running work to resurrect).
func (d *daemon) respawnBackgroundJobs() {
	entries, err := os.ReadDir(filepath.Join(d.state, "pipelines"))
	if err != nil {
		return
	}
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		rec, err := d.loadPipeline(strings.TrimSuffix(e.Name(), ".json"))
		if err != nil || rec.Stopped || rec.State != stateRunning {
			continue
		}
		switch {
		case rec.Pipeline.Spout != nil:
			d.spawnSpoutJob(rec, false)
		case rec.Pipeline.Service != nil:
			d.spawnServiceJob(rec)
		}
	}
}

// settlePanicJob marks a job whose runJob goroutine panicked as failed:
// the guard would otherwise abandon it with a forever-"running" record,
// which wedges every later flush (timeout) and garbage collection
// (refusal) — the stuck-job class. The record update is the wedge-
// breaker and touches no locks; the empty-commit finish is best-effort
// (the panic may have struck while the pipeline's repo lock was held, in
// which case the finish is skipped and the next job's own start-output
// failure path reports the open commit).
func (d *daemon) settlePanicJob(id string) {
	dir := d.jobDir(id)
	b, err := os.ReadFile(filepath.Join(dir, "job.json"))
	if err != nil {
		return // the panic struck before the record existed
	}
	var rec jobRec
	if json.Unmarshal(b, &rec) != nil || (rec.State != stateRunning && rec.State != stateQueued) {
		return // already terminal: nothing to settle
	}
	if err := d.jobRecorder(&rec).Fail("internal error: job goroutine panicked", "panic failure"); err != nil {
		// persistJob logged the failure and recorded it on the pipeline when
		// possible; still attempt to close the output commit below.
		log.Printf("job %s: panic failure persistence: %v", rec.ID, err)
	}
	if rec.OutputCommit == "" {
		return
	}
	// close the output commit empty so the DAG stays continuous; the
	// publication primitive journals the (suppressed) delivery and stamps
	// the job's provenance. Bounded so a panic under the repo lock cannot
	// wedge this settle too.
	go func() {
		done := make(chan struct{}, 1)
		go func() {
			if _, err := d.store.LoadCommitByID(rec.OutputCommit); err != nil {
				// the panic struck before the output commit was opened:
				// nothing to close, and no revision to journal.
				done <- struct{}{}
				return
			}
			branch := defaultBranch
			if pl, err := d.loadPipeline(rec.Pipeline); err == nil {
				branch = outputBranch(*pl)
			}
			_, _ = d.publishCommit(&commitPublication{
				Repo:       rec.Pipeline,
				Branch:     branch,
				Open:       client.Commit{ID: rec.OutputCommit, Repo: rec.Pipeline, Branch: branch},
				Provenance: d.jobCompletion().ProvenanceFor(rec.InputCommits),
				Empty:      true,
				Linear:     true,
				LockRepo:   true,
				Notify:     false,
			})
			done <- struct{}{}
		}()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
		}
	}()
}
