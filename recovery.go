package main

// Multi-step operation journal and startup recovery (sandman-wcb.8.1,
// sandman-wcb.8.2).
//
// Publication and transaction finishing are multi-step operations: an
// intent, one or more durable side effects, then a terminal step (delivery,
// or the transaction's head-job coordinator). Each operation writes a small
// JSON record under <state>/journal/ before its first durable side effect
// and removes it only after the terminal state is verified.
//
// The record is a resume hint and an inspection aid, never a second source
// of truth. Recovery always decides from the durable state itself — commit
// records, branch refs, delivery records, and pipeline records — so a stale
// record cannot invent work and a rebuilt record cannot lose it. In
// particular, a publication record never makes a revision observable and a
// transaction record never re-applies pipeline metadata; they only let
// startup finish the step that was interrupted.
//
// The two residual crash windows the journal closes:
//
//   - a finished commit whose record was saved before the branch ref moved
//     (the store's non-atomic finish halves). It is detected by scanning
//     refs and surfaced in <state>/recovery/orphans.json; it is never
//     collected, because a branch retarget can legitimately leave an old
//     revision off every ref.
//   - a transaction whose artifacts were removed after a successful apply
//     but whose head-job coordinator/tickers had not run yet. The applied
//     record survives the transaction directory, so startup resumes the
//     coordinator idempotently.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"

	"sandman/client"
	"sandman/internal/store"
)

const (
	operationJournalDir = "journal"

	opKindPublication    = "publication"
	opKindTransaction    = "transaction"
	opKindBranchRetarget = "branch-retarget"

	opStateOpen    = "open"
	opStateApplied = "applied"

	opStepOpened      = "opened"
	opStepPublished   = "published"
	opStepRetargeted  = "retargeted"
	opStepApplied     = "applied"
	opStepCoordinated = "coordinated"
)

// The daemon-side branch retarget lifecycle is serialized by
// runtimeState.branchRetargetMu; the store's write mutex still serializes
// the head move itself against commit finalization and open-commit writes.

// operationRecord is one multi-step operation's durable intent. The payload
// fields are keyed by kind; State/Steps are progress observations used for
// inspection, not decisions.
type operationRecord struct {
	ID        string   `json:"id"`
	Kind      string   `json:"kind"`
	State     string   `json:"state"`
	Steps     []string `json:"steps,omitempty"`
	CreatedAt string   `json:"createdAt,omitempty"`
	UpdatedAt string   `json:"updatedAt,omitempty"`

	// Publication payload.
	CommitID string `json:"commitId,omitempty"`
	Repo     string `json:"repo,omitempty"`
	Branch   string `json:"branch,omitempty"`
	Notify   bool   `json:"notify,omitempty"`

	// Branch retarget payload. CommitID is the target commit; Repo/Branch
	// identify the retargeted branch and PrevHead is the branch's head when
	// the intent was journaled.
	PrevHead string `json:"prevHead,omitempty"`

	// Transaction payload.
	Pipelines []string            `json:"pipelines,omitempty"`
	Deps      map[string][]string `json:"deps,omitempty"`
	Order     []string            `json:"order,omitempty"`
}

func (d *daemon) operationJournalDir() string {
	return filepath.Join(d.state, operationJournalDir)
}

func (d *daemon) operationJournalPath(kind, id string) string {
	return filepath.Join(d.operationJournalDir(), kind+"-"+id+".json")
}

func addOperationStep(rec *operationRecord, step string) {
	if step == "" {
		return
	}
	for _, have := range rec.Steps {
		if have == step {
			return
		}
	}
	rec.Steps = append(rec.Steps, step)
}

func (d *daemon) saveOperationJournal(rec *operationRecord) error {
	if rec == nil || rec.ID == "" || rec.Kind == "" {
		return fmt.Errorf("operation journal: missing id or kind")
	}
	ts := now()
	if rec.CreatedAt == "" {
		rec.CreatedAt = ts
	}
	rec.UpdatedAt = ts
	b, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	dir := d.operationJournalDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	path := d.operationJournalPath(rec.Kind, rec.ID)
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func (d *daemon) loadOperationJournal(kind, id string) (*operationRecord, error) {
	b, err := os.ReadFile(d.operationJournalPath(kind, id))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var rec operationRecord
	if err := json.Unmarshal(b, &rec); err != nil {
		return nil, fmt.Errorf("operation journal %s/%s is corrupt: %w", kind, id, err)
	}
	if rec.ID == "" || rec.Kind == "" {
		return nil, fmt.Errorf("operation journal %s/%s is incomplete", kind, id)
	}
	return &rec, nil
}

func (d *daemon) removeOperationJournal(kind, id string) {
	if err := os.Remove(d.operationJournalPath(kind, id)); err != nil && !os.IsNotExist(err) {
		log.Printf("operation journal %s/%s: remove: %v", kind, id, err)
	}
}

// allOperationJournals lists readable records. A corrupt record is logged
// and skipped: recovery must not refuse to start because one hint file is
// unreadable, and the durable state remains authoritative.
func (d *daemon) allOperationJournals() []operationRecord {
	entries, err := os.ReadDir(d.operationJournalDir())
	if err != nil {
		return nil
	}
	out := make([]operationRecord, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() || filepath.Ext(e.Name()) != ".json" {
			continue
		}
		b, err := os.ReadFile(filepath.Join(d.operationJournalDir(), e.Name()))
		if err != nil {
			continue
		}
		var rec operationRecord
		if json.Unmarshal(b, &rec) != nil || rec.ID == "" || rec.Kind == "" {
			log.Printf("operation journal %s: unreadable, ignoring", e.Name())
			continue
		}
		out = append(out, rec)
	}
	return out
}

// markOperationStep records progress for inspection. A failed write is
// logged, never propagated: progress is not authoritative.
func (d *daemon) markOperationStep(kind, id, step string) {
	rec, err := d.loadOperationJournal(kind, id)
	if err != nil || rec == nil {
		if err != nil {
			log.Printf("operation journal %s/%s: %v", kind, id, err)
		}
		return
	}
	addOperationStep(rec, step)
	if err := d.saveOperationJournal(rec); err != nil {
		log.Printf("operation journal %s/%s: mark %s: %v", kind, id, step, err)
	}
}

// ---- publication operations ----

func (d *daemon) beginPublicationOperation(cm client.Commit, repo, branch string, notify bool) error {
	return d.saveOperationJournal(&operationRecord{
		ID:        cm.ID,
		Kind:      opKindPublication,
		State:     opStateOpen,
		Steps:     []string{opStepOpened},
		CreatedAt: now(),
		CommitID:  cm.ID,
		Repo:      repo,
		Branch:    branch,
		Notify:    notify,
	})
}

func (d *daemon) completePublicationOperation(commitID string) {
	d.removeOperationJournal(opKindPublication, commitID)
}

// reconcilePublicationOperation resolves an open publication record that a
// crash left behind. It verifies the commit and branch ref first; the
// journal never decides that a revision exists.
func (d *daemon) reconcilePublicationOperation(rec operationRecord) {
	if d.store == nil || rec.CommitID == "" {
		d.removeOperationJournal(rec.Kind, rec.ID)
		return
	}
	key := publicationKey(rec.Repo, rec.Branch, rec.CommitID)
	stored, err := d.store.LoadCommitByID(rec.CommitID)
	if err != nil || !stored.Finished {
		// The finish never became durable: no revision, no event.
		_ = d.removeCommitDelivery(key)
		d.removeOperationJournal(rec.Kind, rec.ID)
		return
	}
	if rec.Repo == "" || rec.Branch == "" ||
		!d.commitOnBranch(commitDelivery{Repo: rec.Repo, Branch: rec.Branch, CommitID: rec.CommitID}) {
		// Finished record saved, branch head not advanced. Surface it for an
		// operator; never delete the revision (it may be reachable later).
		d.surfaceOrphan(rec.Repo, rec.Branch, stored, "publication finished without advancing its branch head")
		_ = d.removeCommitDelivery(key)
		d.removeOperationJournal(rec.Kind, rec.ID)
		return
	}
	if drec, ok := d.loadCommitDelivery(key); ok {
		// The delivery record is the authority. A terminal delivery already
		// acknowledged its downstream work (or suppression); clear the
		// journal here because reconciliation no longer scans terminal
		// delivery history. An unresolved record is resumed by
		// reconcileCommitDeliveries, which completes this journal.
		if drec.State == deliveryDelivered || drec.State == deliverySuppressed {
			d.completePublicationOperation(rec.CommitID)
		}
		return
	}
	// Rebuild the delivery intent from the verified operation state. This is
	// safe precisely because the commit is finished and on its branch.
	drec := commitDelivery{
		Key:       key,
		CommitID:  rec.CommitID,
		Repo:      rec.Repo,
		Branch:    rec.Branch,
		Notify:    rec.Notify,
		State:     deliveryPending,
		CreatedAt: now(),
	}
	if err := d.saveCommitDelivery(drec); err != nil {
		log.Printf("commit %s: recovery: rebuild delivery: %v", rec.CommitID, err)
		return
	}
	if !drec.Notify {
		d.resolveSuppressedDelivery(drec)
		d.completePublicationOperation(rec.CommitID)
		return
	}
	cm := stored.Commit()
	cm.Branch = rec.Branch
	d.consumeCommitDelivery(drec, cm)
	if cur, ok := d.loadCommitDelivery(key); ok &&
		(cur.State == deliveryDelivered || cur.State == deliverySuppressed) {
		d.completePublicationOperation(rec.CommitID)
	}
}

// ---- branch retarget operations ----

// branchRetargetOpID is the deterministic journal identity for a branch:
// one retarget per (repo, branch) is in flight at a time, and recovery
// replays the record idempotently.
func branchRetargetOpID(repo, branch string) string {
	sum := sha256.Sum256([]byte(repo + "\x00" + branch))
	return hex.EncodeToString(sum[:8])
}

func (d *daemon) beginBranchRetargetOperation(repo, branch, head, prevHead string) error {
	return d.saveOperationJournal(&operationRecord{
		ID:        branchRetargetOpID(repo, branch),
		Kind:      opKindBranchRetarget,
		State:     opStateOpen,
		Steps:     []string{opStepOpened},
		CreatedAt: now(),
		CommitID:  head,
		Repo:      repo,
		Branch:    branch,
		Notify:    true,
		PrevHead:  prevHead,
	})
}

// finishBranchRetargetOperation removes the retarget journal once the head
// move and a durable delivery intent (or already-delivered record) both
// exist. If the trigger could not persist the delivery, the journal stays
// for startup recovery to retry.
func (d *daemon) finishBranchRetargetOperation(repo, branch, head string) {
	if _, ok := d.loadCommitDelivery(publicationKey(repo, branch, head)); !ok {
		return
	}
	d.removeOperationJournal(opKindBranchRetarget, branchRetargetOpID(repo, branch))
}

// reconcileBranchRetargetOperation resumes an interrupted branch retarget.
// The journal is only a hint: the target commit must still exist, belong to
// the recorded repo, and be finished before the store will accept the head
// move under its lock. An invalid or unfinished target is never made
// visible; the hint is dropped. Replaying a completed retarget is
// idempotent (the head already equals the target and the delivery is
// already delivered).
func (d *daemon) reconcileBranchRetargetOperation(rec operationRecord) {
	if d.store == nil || rec.CommitID == "" || rec.Repo == "" || rec.Branch == "" {
		d.removeOperationJournal(rec.Kind, rec.ID)
		return
	}
	rt := d.runtime()
	rt.branchRetargetMu.Lock()
	defer rt.branchRetargetMu.Unlock()

	stored, err := d.store.LoadCommitByID(rec.CommitID)
	if err != nil || !stored.Finished || stored.Repo != rec.Repo {
		d.removeOperationJournal(rec.Kind, rec.ID)
		return
	}
	curHead := d.store.HeadCommit(rec.Repo, rec.Branch)
	if rec.PrevHead != "" && curHead != rec.PrevHead && curHead != rec.CommitID {
		// A newer retarget already moved this branch; do not clobber it
		// with the older journal hint.
		d.removeOperationJournal(rec.Kind, rec.ID)
		return
	}
	if _, err := d.store.RetargetBranch(rec.Repo, rec.Branch, rec.CommitID); err != nil {
		// Re-validation refused it (unfinished, invalid branch, store
		// error): leave the branch head untouched and drop the hint.
		d.removeOperationJournal(rec.Kind, rec.ID)
		return
	}
	d.markOperationStep(rec.Kind, rec.ID, opStepRetargeted)
	cm := stored.Commit()
	cm.Branch = rec.Branch
	d.triggerForCommit(cm)
	d.finishBranchRetargetOperation(rec.Repo, rec.Branch, rec.CommitID)
}

// ---- transaction operations ----

func (d *daemon) beginTransactionOperation(id string, final map[string]client.Pipeline, deps map[string][]string, order []string) error {
	names := make([]string, 0, len(final))
	for name := range final {
		names = append(names, name)
	}
	sort.Strings(names)
	return d.saveOperationJournal(&operationRecord{
		ID:        id,
		Kind:      opKindTransaction,
		State:     opStateOpen,
		Steps:     []string{opStepOpened},
		CreatedAt: now(),
		Pipelines: names,
		Deps:      deps,
		Order:     order,
	})
}

// markTransactionOperationApplied is the durable hand-off between the apply
// loop and the coordinator: once it lands, a crash may remove the
// transaction directory and the coordinator is still recoverable.
func (d *daemon) markTransactionOperationApplied(id string) error {
	rec, err := d.loadOperationJournal(opKindTransaction, id)
	if err != nil {
		return err
	}
	if rec == nil {
		return fmt.Errorf("transaction %q recovery record disappeared during apply", id)
	}
	rec.State = opStateApplied
	addOperationStep(rec, opStepApplied)
	return d.saveOperationJournal(rec)
}

func (d *daemon) markTransactionOperationCoordinated(id string) {
	rec, err := d.loadOperationJournal(opKindTransaction, id)
	if err != nil || rec == nil {
		return
	}
	addOperationStep(rec, opStepCoordinated)
	if err := d.saveOperationJournal(rec); err != nil {
		log.Printf("transaction %s: mark coordinated: %v", id, err)
	}
}

func (d *daemon) completeTransactionOperation(id string) {
	d.removeOperationJournal(opKindTransaction, id)
}

// ---- startup reconciliation ----

// reconcileOperationJournal finishes operations whose terminal step was
// interrupted. Rollback of a half-applied transaction is reconcileTransactions'
// job; this function only sees records whose transaction directory is gone.
func (d *daemon) reconcileOperationJournal() {
	for _, rec := range d.allOperationJournals() {
		switch rec.Kind {
		case opKindTransaction:
			if d.txExists(rec.ID) == nil {
				// The staged transaction still exists; finish/abort or the
				// transaction journal owns it.
				continue
			}
			if rec.State != opStateApplied {
				// No artifacts and no applied metadata: nothing observable
				// was left behind.
				d.removeOperationJournal(rec.Kind, rec.ID)
				continue
			}
			d.resumeTransactionOperation(rec.ID)
		case opKindPublication:
			d.reconcilePublicationOperation(rec)
		case opKindBranchRetarget:
			d.reconcileBranchRetargetOperation(rec)
		default:
			d.removeOperationJournal(rec.Kind, rec.ID)
		}
	}
}

// ---- orphan finished commits ----

type orphanEntry struct {
	Repo       string `json:"repo"`
	CommitID   string `json:"commitId"`
	Branch     string `json:"branch,omitempty"`
	ParentID   string `json:"parentId,omitempty"`
	BranchHead string `json:"branchHead,omitempty"`
	Reason     string `json:"reason"`
	DetectedAt string `json:"detectedAt"`
}

type orphanReport struct {
	GeneratedAt string        `json:"generatedAt"`
	Orphans     []orphanEntry `json:"orphans,omitempty"`
}

func (d *daemon) recoveryDir() string {
	return filepath.Join(d.state, "recovery")
}

func (d *daemon) orphanReportPath() string {
	return filepath.Join(d.recoveryDir(), "orphans.json")
}

func (d *daemon) loadOrphanReport() (orphanReport, error) {
	var rep orphanReport
	b, err := os.ReadFile(d.orphanReportPath())
	if err != nil {
		return rep, err
	}
	err = json.Unmarshal(b, &rep)
	return rep, err
}

// surfaceOrphan records a finished-but-unreachable revision in the durable
// recovery report and the log. It never removes the commit, its objects, or
// any ref: the observation is the remedy.
func (d *daemon) surfaceOrphan(repo, branch string, rec *store.CommitRec, reason string) {
	if rec == nil || rec.ID == "" {
		return
	}
	rt := d.runtime()
	rt.orphanReportMu.Lock()
	defer rt.orphanReportMu.Unlock()

	var rep orphanReport
	if b, err := os.ReadFile(d.orphanReportPath()); err == nil {
		if json.Unmarshal(b, &rep) != nil {
			rep = orphanReport{}
		}
	}
	for _, o := range rep.Orphans {
		if o.Repo == repo && o.CommitID == rec.ID {
			return
		}
	}
	head := ""
	if d.store != nil && branch != "" {
		head = d.store.HeadCommit(repo, branch)
	}
	rep.GeneratedAt = now()
	rep.Orphans = append(rep.Orphans, orphanEntry{
		Repo:       repo,
		CommitID:   rec.ID,
		Branch:     branch,
		ParentID:   rec.ParentID,
		BranchHead: head,
		Reason:     reason,
		DetectedAt: now(),
	})
	b, err := json.MarshalIndent(rep, "", "  ")
	if err != nil {
		log.Printf("orphan %s/%s: encode report: %v", repo, rec.ID, err)
		return
	}
	if err := os.MkdirAll(d.recoveryDir(), 0o755); err != nil {
		log.Printf("orphan %s/%s: report dir: %v", repo, rec.ID, err)
		return
	}
	path := d.orphanReportPath()
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		log.Printf("orphan %s/%s: write report: %v", repo, rec.ID, err)
		return
	}
	if err := os.Rename(tmp, path); err != nil {
		log.Printf("orphan %s/%s: publish report: %v", repo, rec.ID, err)
		return
	}
	log.Printf("recovery: finished commit %s in repo %q is not reachable from any branch ref (%s); surfaced, not deleted", rec.ID, repo, reason)
}

// reconcileOrphanCommits surfaces finished commits that no branch ref reaches.
// It uses the durable orphan checkpoint and indexed incomplete-publication
// candidates so steady-state cost scales with ref changes and unresolved
// work rather than total commit history; a missing or corrupt checkpoint
// falls back to the full store scan and rebuilds the checkpoint. Startup-only:
// a live writer may legitimately be between the store's two finalization
// halves.
func (d *daemon) reconcileOrphanCommits() {
	if d.store == nil {
		return
	}
	d.reconcileOrphanCommitsIncremental()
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
