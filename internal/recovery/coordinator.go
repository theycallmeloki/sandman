// Package recovery owns startup reconciliation for durable publication,
// delivery, transaction, branch-retarget, and orphan state.
//
// It depends explicitly on a commit store, the durable publication/delivery
// store (including its derived unresolved index), and the operation journal.
// Behavior owned by the daemon — spawning consuming jobs, firing watchers,
// resuming a transaction coordinator, and serializing daemon-side retarget
// or report writes — is injected through Hooks. The package holds no
// package-level mutable state; a Coordinator is a thin value over the
// supplied dependencies.
package recovery

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log"

	"sandman/client"
	"sandman/internal/publication"
	"sandman/internal/store"
)

// Store is the commit-store surface recovery reads and reconciles against.
// *store.Store satisfies it.
type Store interface {
	LoadCommitByID(commitID string) (*store.CommitRec, error)
	LoadCommit(repo, id string) (*store.CommitRec, error)
	HeadCommit(repo, branch string) string
	ChainFromHead(repo, branch, stopAt string) []string
	ListRepoNames() ([]string, error)
	BranchRefs(repo string) ([]client.Branch, error)
	RepoDir(name string) string
	RetargetBranch(repo, branch, head string) (*store.CommitRec, error)
	OrphanFinishedCommits() []store.OrphanCommit
}

// Publication is the durable delivery-journal surface (whose Unresolved is a
// rebuildable index over pending/delivering records). *publication.Store
// satisfies it.
type Publication interface {
	Load(key string) (publication.Record, bool)
	Save(rec publication.Record) error
	Remove(key string) error
	Unresolved() []publication.Record
}

// Hooks are daemon-owned actions invoked by reconciliation.
type Hooks struct {
	// ConsumeDelivery drains a verified finished revision's downstream work
	// and advances its durable delivery record.
	ConsumeDelivery func(rec publication.Record, cm client.Commit)
	// TriggerCommit fires watchers/triggers for a retargeted branch head.
	TriggerCommit func(cm client.Commit)
	// LockBranchRetarget serializes the daemon-side retarget lifecycle; the
	// returned function releases the lock.
	LockBranchRetarget func() func()
	// LockOrphanReport serializes the read-modify-write of the orphan report.
	LockOrphanReport func() func()
	// TransactionStaged reports whether id's staged transaction directory
	// still exists (apply/rollback owns it).
	TransactionStaged func(id string) bool
	// ResumeTransaction resumes an applied transaction's coordinator.
	ResumeTransaction func(id string) bool
}

// Deps are the explicit dependencies of a Coordinator.
type Deps struct {
	StateDir    string
	Store       Store
	Publication Publication
	Journal     *Journal
	Hooks       Hooks
}

// Coordinator orchestrates recovery over explicit dependencies.
type Coordinator struct {
	stateDir    string
	store       Store
	publication Publication
	journal     *Journal
	hooks       Hooks
}

// New constructs a Coordinator. A nil Journal defaults to the state-dir
// journal.
func New(d Deps) *Coordinator {
	j := d.Journal
	if j == nil {
		j = NewJournal(d.StateDir)
	}
	return &Coordinator{
		stateDir:    d.StateDir,
		store:       d.Store,
		publication: d.Publication,
		journal:     j,
		hooks:       d.Hooks,
	}
}

// Journal returns the operation journal.
func (c *Coordinator) Journal() *Journal { return c.journal }

// SaveJournal persists an operation record and propagates the write error.
func (c *Coordinator) SaveJournal(rec *OperationRecord) error { return c.journal.Save(rec) }

// LoadJournal reads one operation record.
func (c *Coordinator) LoadJournal(kind, id string) (*OperationRecord, error) {
	return c.journal.Load(kind, id)
}

// RemoveJournal deletes one operation record.
func (c *Coordinator) RemoveJournal(kind, id string) { c.journal.Remove(kind, id) }

// AllJournals lists readable operation records.
func (c *Coordinator) AllJournals() []OperationRecord { return c.journal.All() }

// MarkStep records progress for inspection.
func (c *Coordinator) MarkStep(kind, id, step string) { c.journal.MarkStep(kind, id, step) }

// ---- publication operations ----

// BeginPublication journals the durable intent for a publication.
func (c *Coordinator) BeginPublication(cm client.Commit, repo, branch string, notify bool) error {
	return c.journal.Save(&OperationRecord{
		ID:        cm.ID,
		Kind:      KindPublication,
		State:     StateOpen,
		Steps:     []string{StepOpened},
		CreatedAt: store.Now(),
		CommitID:  cm.ID,
		Repo:      repo,
		Branch:    branch,
		Notify:    notify,
	})
}

// CompletePublication clears a publication journal once its terminal step
// is verified.
func (c *Coordinator) CompletePublication(commitID string) {
	c.journal.Remove(KindPublication, commitID)
}

// reconcilePublicationOperation resolves an open publication record that a
// crash left behind. It verifies the commit and branch ref first; the
// journal never decides that a revision exists.
func (c *Coordinator) reconcilePublicationOperation(rec OperationRecord) {
	if c.store == nil || rec.CommitID == "" {
		c.journal.Remove(rec.Kind, rec.ID)
		return
	}
	key := publication.Key(rec.Repo, rec.Branch, rec.CommitID)
	stored, err := c.store.LoadCommitByID(rec.CommitID)
	if err != nil || stored == nil || !stored.Finished {
		// The finish never became durable: no revision, no event.
		if c.publication != nil {
			_ = c.publication.Remove(key)
		}
		c.journal.Remove(rec.Kind, rec.ID)
		return
	}
	if rec.Repo == "" || rec.Branch == "" ||
		!c.commitOnBranch(publication.Record{Repo: rec.Repo, Branch: rec.Branch, CommitID: rec.CommitID}) {
		// Finished record saved, branch head not advanced. Surface it for an
		// operator; never delete the revision (it may be reachable later).
		c.SurfaceOrphan(rec.Repo, rec.Branch, stored, "publication finished without advancing its branch head")
		if c.publication != nil {
			_ = c.publication.Remove(key)
		}
		c.journal.Remove(rec.Kind, rec.ID)
		return
	}
	if c.publication == nil {
		c.journal.Remove(rec.Kind, rec.ID)
		return
	}
	if drec, ok := c.publication.Load(key); ok {
		// The delivery record is the authority. A terminal delivery already
		// acknowledged its downstream work (or suppression); clear the
		// journal here because reconciliation no longer scans terminal
		// delivery history. An unresolved record is resumed by
		// ReconcileDeliveries, which completes this journal.
		if drec.State == publication.StateDelivered || drec.State == publication.StateSuppressed {
			c.CompletePublication(rec.CommitID)
		}
		return
	}
	// Rebuild the delivery intent from the verified operation state. This is
	// safe precisely because the commit is finished and on its branch.
	drec := publication.Record{
		Key:       key,
		CommitID:  rec.CommitID,
		Repo:      rec.Repo,
		Branch:    rec.Branch,
		Notify:    rec.Notify,
		State:     publication.StatePending,
		CreatedAt: store.Now(),
	}
	if err := c.publication.Save(drec); err != nil {
		log.Printf("commit %s: recovery: rebuild delivery: %v", rec.CommitID, err)
		return
	}
	if !drec.Notify {
		if err := c.ResolveSuppressed(drec); err != nil {
			log.Print(err)
			return
		}
		c.CompletePublication(rec.CommitID)
		return
	}
	cm := stored.Commit()
	cm.Branch = rec.Branch
	if c.hooks.ConsumeDelivery != nil {
		c.hooks.ConsumeDelivery(drec, cm)
	}
	if cur, ok := c.publication.Load(key); ok &&
		(cur.State == publication.StateDelivered || cur.State == publication.StateSuppressed) {
		c.CompletePublication(rec.CommitID)
	}
}

// ResolveSuppressed finalizes a finished-but-not-notified revision: the
// record stays durable (observable provenance stays paired with a delivery
// record) but reconciliation will not fire it.
func (c *Coordinator) ResolveSuppressed(rec publication.Record) error {
	if c.publication == nil {
		return nil
	}
	if cur, ok := c.publication.Load(rec.Key); ok {
		rec = cur
	}
	next, changed := rec.Transition(publication.StateSuppressed, store.Now())
	if !changed {
		if next.Active() {
			// A producer explicitly promoted the revision while the
			// suppressed publication was finishing; never downgrade its
			// active delivery.
			return nil
		}
		c.CompletePublication(next.CommitID)
		return nil
	}
	if err := c.publication.Save(next); err != nil {
		return fmt.Errorf("commit %s: settle suppressed delivery: %w", next.CommitID, err)
	}
	c.CompletePublication(next.CommitID)
	return nil
}

// ---- branch retarget operations ----

// BranchRetargetOpID is the deterministic journal identity for a branch: one
// retarget per (repo, branch) is in flight at a time, and recovery replays
// the record idempotently.
func BranchRetargetOpID(repo, branch string) string {
	sum := sha256.Sum256([]byte(repo + "\x00" + branch))
	return hex.EncodeToString(sum[:8])
}

// BeginBranchRetarget journals the intent to move repo/branch to head.
func (c *Coordinator) BeginBranchRetarget(repo, branch, head, prevHead string) error {
	return c.journal.Save(&OperationRecord{
		ID:        BranchRetargetOpID(repo, branch),
		Kind:      KindBranchRetarget,
		State:     StateOpen,
		Steps:     []string{StepOpened},
		CreatedAt: store.Now(),
		CommitID:  head,
		Repo:      repo,
		Branch:    branch,
		Notify:    true,
		PrevHead:  prevHead,
	})
}

// FinishBranchRetarget removes the retarget journal once the head move and a
// durable delivery intent (or already-delivered record) both exist. If the
// trigger could not persist the delivery, the journal stays for startup
// recovery to retry.
func (c *Coordinator) FinishBranchRetarget(repo, branch, head string) {
	if c.publication != nil {
		if _, ok := c.publication.Load(publication.Key(repo, branch, head)); !ok {
			return
		}
	}
	c.journal.Remove(KindBranchRetarget, BranchRetargetOpID(repo, branch))
}

// reconcileBranchRetargetOperation resumes an interrupted branch retarget.
// The journal is only a hint: the target commit must still exist, belong to
// the recorded repo, and be finished before the store will accept the head
// move under its lock. An invalid or unfinished target is never made
// visible; the hint is dropped. Replaying a completed retarget is
// idempotent (the head already equals the target and the delivery is
// already delivered).
func (c *Coordinator) reconcileBranchRetargetOperation(rec OperationRecord) {
	if c.store == nil || rec.CommitID == "" || rec.Repo == "" || rec.Branch == "" {
		c.journal.Remove(rec.Kind, rec.ID)
		return
	}
	release := func() {}
	if c.hooks.LockBranchRetarget != nil {
		release = c.hooks.LockBranchRetarget()
	}
	defer release()

	stored, err := c.store.LoadCommitByID(rec.CommitID)
	if err != nil || stored == nil || !stored.Finished || stored.Repo != rec.Repo {
		c.journal.Remove(rec.Kind, rec.ID)
		return
	}
	curHead := c.store.HeadCommit(rec.Repo, rec.Branch)
	if rec.PrevHead != "" && curHead != rec.PrevHead && curHead != rec.CommitID {
		// A newer retarget already moved this branch; do not clobber it
		// with the older journal hint.
		c.journal.Remove(rec.Kind, rec.ID)
		return
	}
	if _, err := c.store.RetargetBranch(rec.Repo, rec.Branch, rec.CommitID); err != nil {
		// Re-validation refused it (unfinished, invalid branch, store
		// error): leave the branch head untouched and drop the hint.
		c.journal.Remove(rec.Kind, rec.ID)
		return
	}
	c.journal.MarkStep(rec.Kind, rec.ID, StepRetargeted)
	cm := stored.Commit()
	cm.Branch = rec.Branch
	if c.hooks.TriggerCommit != nil {
		c.hooks.TriggerCommit(cm)
	}
	c.FinishBranchRetarget(rec.Repo, rec.Branch, rec.CommitID)
}

// ---- transaction operations ----

// BeginTransaction journals the applied-shape intent for a transaction.
func (c *Coordinator) BeginTransaction(id string, final map[string]client.Pipeline, deps map[string][]string, order []string) error {
	return c.journal.Save(&OperationRecord{
		ID:        id,
		Kind:      KindTransaction,
		State:     StateOpen,
		Steps:     []string{StepOpened},
		CreatedAt: store.Now(),
		Pipelines: sortedPipelineNames(final),
		Deps:      deps,
		Order:     order,
	})
}

// MarkTransactionApplied is the durable hand-off between the apply loop and
// the coordinator: once it lands, a crash may remove the transaction
// directory and the coordinator is still recoverable.
func (c *Coordinator) MarkTransactionApplied(id string) error {
	rec, err := c.journal.Load(KindTransaction, id)
	if err != nil {
		return err
	}
	if rec == nil {
		return fmt.Errorf("transaction %q recovery record disappeared during apply", id)
	}
	rec.State = StateApplied
	AddStep(rec, StepApplied)
	return c.journal.Save(rec)
}

// MarkTransactionCoordinated records that the coordinator ran.
func (c *Coordinator) MarkTransactionCoordinated(id string) {
	rec, err := c.journal.Load(KindTransaction, id)
	if err != nil || rec == nil {
		return
	}
	AddStep(rec, StepCoordinated)
	if err := c.journal.Save(rec); err != nil {
		log.Printf("transaction %s: mark coordinated: %v", id, err)
	}
}

// CompleteTransaction removes the transaction's operation record.
func (c *Coordinator) CompleteTransaction(id string) {
	c.journal.Remove(KindTransaction, id)
}

// ---- startup reconciliation ----

// ReconcileOperations finishes operations whose terminal step was
// interrupted. Rollback of a half-applied transaction is the transaction
// reconciler's job; this function only sees records whose transaction
// directory is gone.
func (c *Coordinator) ReconcileOperations() {
	for _, rec := range c.journal.All() {
		switch rec.Kind {
		case KindTransaction:
			staged := c.hooks.TransactionStaged != nil && c.hooks.TransactionStaged(rec.ID)
			if staged {
				// The staged transaction still exists; finish/abort or the
				// transaction journal owns it.
				continue
			}
			if rec.State != StateApplied {
				// No artifacts and no applied metadata: nothing observable
				// was left behind.
				c.journal.Remove(rec.Kind, rec.ID)
				continue
			}
			if c.hooks.ResumeTransaction != nil {
				c.hooks.ResumeTransaction(rec.ID)
			}
		case KindPublication:
			c.reconcilePublicationOperation(rec)
		case KindBranchRetarget:
			c.reconcileBranchRetargetOperation(rec)
		default:
			c.journal.Remove(rec.Kind, rec.ID)
		}
	}
}

// ReconcileDeliveries is the startup hook for the publication journal.
// Every unresolved (pending/delivering) record is either delivered (a durable
// head advanced) or discarded (the publication never happened). Completed and
// suppressed records are terminal and are not replayed; the unresolved index
// keeps this loop proportional to outstanding work, and rebuilds from the
// authoritative records when missing or corrupt.
func (c *Coordinator) ReconcileDeliveries() {
	if c.store == nil || c.publication == nil {
		return
	}
	for _, rec := range c.publication.Unresolved() {
		if rec.State == publication.StateDelivered {
			c.CompletePublication(rec.CommitID)
			continue
		}
		stored, err := c.store.LoadCommitByID(rec.CommitID)
		if err != nil || stored == nil || !stored.Finished || !c.commitOnBranch(rec) {
			// Crash before publication, or a finished record whose branch
			// head never moved. The revision is never deleted: an
			// unreachable finished commit is surfaced for an operator, then
			// the intent it can no longer honor is dropped.
			if err == nil && stored != nil && stored.Finished && rec.Repo != "" && rec.Branch != "" {
				c.SurfaceOrphan(rec.Repo, rec.Branch, stored, "publication finished without advancing its branch head")
			}
			if err := c.publication.Remove(rec.Key); err != nil {
				log.Printf("commit %s: drop unpublished delivery: %v", rec.CommitID, err)
			}
			c.CompletePublication(rec.CommitID)
			continue
		}
		if !rec.Notify {
			if err := c.ResolveSuppressed(rec); err != nil {
				log.Print(err)
			}
			continue
		}
		cm := stored.Commit()
		cm.Branch = rec.Branch
		if c.hooks.ConsumeDelivery != nil {
			c.hooks.ConsumeDelivery(rec, cm)
		}
	}
}

// CommitOnBranch reports whether the delivery's revision is reachable from
// the branch head. It guards the one non-atomic half of the store's finish
// (record saved, head ref not yet advanced): such a commit is finished on
// disk but was never published to consumers, so firing it would be a
// spurious event.
func (c *Coordinator) CommitOnBranch(rec publication.Record) bool {
	return c.commitOnBranch(rec)
}

func (c *Coordinator) commitOnBranch(rec publication.Record) bool {
	if c.store == nil || rec.Repo == "" || rec.Branch == "" {
		return false
	}
	for _, id := range c.store.ChainFromHead(rec.Repo, rec.Branch, "") {
		if id == rec.CommitID {
			return true
		}
	}
	return false
}

// StartupHooks are the daemon-owned startup phases interleaved with
// recovery's own reconciliation passes.
type StartupHooks struct {
	ReconcileTransactions      func()
	RebuildIndexes             func()
	RestoreBackground          func()
	ReconcileTriggerDeliveries func()
}

// RunStartup executes the ordered startup reconciliation sequence:
// transactions roll back first, indexes rebuild, orphans surface, background
// work resumes, operation journals replay, trigger deliveries reconcile, and
// finally pending commit deliveries fire once. Each hook may be nil.
func (c *Coordinator) RunStartup(h StartupHooks) {
	if h.ReconcileTransactions != nil {
		h.ReconcileTransactions()
	}
	if h.RebuildIndexes != nil {
		h.RebuildIndexes()
	}
	c.ReconcileOrphans()
	if h.RestoreBackground != nil {
		h.RestoreBackground()
	}
	c.ReconcileOperations()
	if h.ReconcileTriggerDeliveries != nil {
		h.ReconcileTriggerDeliveries()
	}
	c.ReconcileDeliveries()
}
