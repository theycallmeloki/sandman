package main

// Durable commit publication and downstream delivery.
//
// Every producer that finishes a revision (the HTTP/MCP commit API,
// pipeline output, spout cycles, size-trigger snapshots, git ingestion,
// statistics commits) funnels through publishCommit. The durability order
// is deliberate:
//
//  1. fill the open commit (writer-specific writes, tombstones, uploads);
//  2. persist a delivery intent for the commit, keyed by
//     (repo, branch, commit id), under <state>/deliveries;
//  3. finish the commit, stamping provenance and advancing the branch head;
//  4. consume the delivery: spawn the consuming pipelines' jobs, then mark
//     the delivery delivered.
//
// A crash before (3) leaves an open, unfinished commit and at worst a
// pending intent that startup reconciliation discards because the branch
// head never moved. A crash after (3) leaves a finished revision on its
// branch whose pending intent reconciliation delivers exactly once. A crash
// during (4) leaves the intent in the "delivering" state; on the next
// attempt the jobs already created for that delivery are read back from the
// durable job records and their pipelines are skipped, so a redelivery
// cannot fire a pipeline twice.
//
// A suppressed delivery (Notify=false) is a real commit whose downstream
// wave is not automatic (manual/killed output, statistics written before the
// job's final state is known). It gets the same durable record, but
// reconciliation resolves it without firing; an explicit notifyCommit later
// promotes and consumes it, preserving the producer's existing trigger
// timing.
//
// Lock ordering: a publication takes locks in this order:
//
//  1. the per-commit lock, only when finishing an already-open commit
//     (the finish API, the panic settle), keyed by commit id;
//  2. the existing per-repo output-commit lock, only when LockRepo is set;
//  3. the per-(repo, branch) publication lock, keyed by the effective
//     branch, for every publication;
//  4. the store's write mutex inside the store calls.
//
// LockRepo callers and the datum writer (which takes repoLock before
// calling publishCommit) establish repo -> branch; no path takes branch
// before repo or commits before repo in the other order. The repo and
// branch locks cover Write/Prepare/journal-intent/finalization and are
// released before the post-publication work and the delivery consume, so
// notification (including synchronous trigger re-entry) never runs with
// them held. The per-commit lock is released only after the loser can
// observe the winner's delivered/suppressed record. Independent commits,
// branches, and repositories therefore publish concurrently. The delivery
// claim and trigger's job lock are independent, short critical sections
// acquired only after the commit is durable. No external database is
// involved.

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"time"

	"sandman/client"
	"sandman/internal/publication"
)

// errPublicationAbandoned marks a producer's refusal to publish (a failed
// file write, a rejected snapshot): the open commit is left unfinished and
// no intent is journaled.
var errPublicationAbandoned = errors.New("publication abandoned")

// Delivery lifecycle states, spelled for this package's callers. The state
// machine itself lives in internal/publication.
const (
	deliveryPending    = publication.StatePending
	deliveryDelivering = publication.StateDelivering
	deliveryDelivered  = publication.StateDelivered
	deliverySuppressed = publication.StateSuppressed
)

// Per-subscriber delivery ledger states, spelled for this package.
const (
	subscriberPending   = publication.SubscriberStatePending
	subscriberDelivered = publication.SubscriberStateDelivered
	subscriberFailed    = publication.SubscriberStateFailed
	subscriberSkipped   = publication.SubscriberStateSkipped
)

// commitDelivery is the durable downstream event for one finished revision.
// The record's shape, file naming, and state machine live in
// internal/publication; this alias keeps the daemon's existing method set.
type commitDelivery = publication.Record

// publicationFault (runtimeState) is the crash-injection seam: tests
// replace it to stop publication at a durability boundary. Production
// leaves it nil. The delivery bead's crash harness can reuse the same
// boundaries.

const (
	publicationAfterIntent = "after-intent"
	// publicationAfterJournal stops after the operation journal is durable
	// but before the delivery intent/fill/finish. Nothing is observable to
	// recover, so startup only removes the hint record.
	publicationAfterJournal = "after-journal"
	publicationAfterHead    = "after-head"
	// publicationAfterDelivery stops after a delivery's downstream jobs
	// were spawned but before its durable record is marked delivered.
	publicationAfterDelivery = "after-delivery-jobs"
	// publicationBeforeSubscriberJob fails one subscriber's job persistence
	// (the step is suffixed ":<pipeline>") to exercise the per-subscriber
	// ledger deterministically.
	publicationBeforeSubscriberJob = "before-subscriber-job"
)

// commitPublication is one revision's publication. The zero Open starts a
// new commit; a non-zero Open finishes an already-open one (the commit API
// and MCP finish path). Write/Prepare are the producer's file work; they
// run before the intent is journaled, so a failure abandons the revision
// with no event.
type commitPublication struct {
	Repo        string
	Branch      string
	Description string
	Provenance  []string
	Open        client.Commit
	Empty       bool
	// Write fills a newly started commit. Returning an error abandons the
	// publication (the commit stays open).
	Write func(commitID string) error
	// Prepare runs after Write (and for an Open commit) before the intent
	// is journaled. Producers use it for tombstones and uploads; it may
	// mutate the publication (stats closes empty on a failed write).
	Prepare func(commitID string) error
	// Linear closes the commit onto the branch's current head (re-parent
	// then finish, retrying stale-head conflicts) — pipeline output commits
	// use this so concurrent jobs of one pipeline stay one line.
	Linear bool
	// LockRepo serializes the whole publication under the output repo's
	// commit lock. finishOutput's callers use it; the API does not.
	LockRepo bool
	// Notify says the finished revision is a processing wave. False stores
	// a suppressed delivery record (no automatic downstream job).
	Notify bool
	// AfterPublish runs after the revision is durable and its repo lock is
	// released, before the downstream notification. The finish error (or a
	// producer's deferred publish error) is passed through; a terminal job
	// uses it to settle statistics/egress before downstream observes it.
	AfterPublish func(cm client.Commit, err error)
}

// publicationKey is the delivery identity. Branch is part of it: retargeting
// an existing commit to another branch is itself a trigger (createBranch),
// and must be able to deliver the same revision once per watched branch.
func publicationKey(repo, branch, commitID string) string {
	return publication.Key(repo, branch, commitID)
}

// The delivery journal is owned by this daemon's runtime state
// (internal/publication.Store); these methods are the wiring.

func (d *daemon) deliveryPath(key string) string {
	return d.runtime().deliveryStore.Path(key)
}

func (d *daemon) saveCommitDelivery(rec commitDelivery) error {
	return d.runtime().deliveryStore.Save(rec)
}

func (d *daemon) loadCommitDelivery(key string) (commitDelivery, bool) {
	return d.runtime().deliveryStore.Load(key)
}

func (d *daemon) removeCommitDelivery(key string) error {
	return d.runtime().deliveryStore.Remove(key)
}

// allCommitDeliveries lists every outstanding or completed delivery record,
// for inspection and compatibility. Completed records are kept (and may be
// compacted into acknowledgement tombstones) so a repeated trigger for the
// same revision (a branch retarget replay, a retried call) is recognized as
// already delivered.
func (d *daemon) allCommitDeliveries() []commitDelivery {
	return d.runtime().deliveryStore.All()
}

// unresolvedCommitDeliveries lists only pending/delivering records through
// the durable unresolved index. Startup/routine reconciliation uses this so
// its cost scales with unresolved deliveries, not total historical records.
// The index is derived and rebuilt from authoritative records if missing or
// corrupt.
func (d *daemon) unresolvedCommitDeliveries() []commitDelivery {
	return d.runtime().deliveryStore.Unresolved()
}

// publicationDeliveries (runtimeState) keeps at most one goroutine
// consuming a given delivery. The claim is independent of the trigger's
// job lock: publication finishes commits (store mutex) and only then
// claims, so there is no lock ordering between the two.

// claimCommitDelivery records the caller as the delivery consumer,
// reporting false when another goroutine already holds the claim.
func (d *daemon) claimCommitDelivery(key string) bool {
	return d.runtime().publicationDeliveries.Claim(key)
}

// releaseCommitDelivery drops the caller's delivery claim.
func (d *daemon) releaseCommitDelivery(key string) {
	d.runtime().publicationDeliveries.Release(key)
}

// publicationBranchLockKey is the identity of a publication's branch lock.
// Branch is part of the key: retargeting or publishing another branch is
// independent, while publications sharing a branch serialize their
// Write/Prepare/finalize phase so the branch stays linear.
func publicationBranchLockKey(repo, branch string) string {
	return repo + "\x00" + branch
}

// effectivePublicationBranch resolves the branch a publication will land
// on, matching the store's default-branch handling for lock identity.
func effectivePublicationBranch(p *commitPublication) string {
	if p.Branch != "" {
		return p.Branch
	}
	if p.Open.Branch != "" {
		return p.Open.Branch
	}
	return defaultBranch
}

// publishCommit is the single publication primitive every producer uses.
// See the file comment for the durability order and lock ordering.
func (d *daemon) publishCommit(p *commitPublication) (client.Commit, error) {
	if d.store == nil {
		return client.Commit{}, errors.New("no store")
	}
	rt := d.runtime()
	// The per-commit lock serializes publications of an already-open commit
	// (a repeated finish, a panic settle while the job's own finish is
	// landing). New-commit publications have a unique commit id and only
	// need the branch lock. Held through notification so a racing duplicate
	// observes the winner's delivered/suppressed record instead of
	// overwriting it with a stale pending intent.
	if p.Open.ID != "" {
		unlockCommit := rt.publicationCommitLocks.lock(p.Open.ID)
		defer unlockCommit()
		// The commit may have been finished while this publisher waited.
		// Refuse before journaling anything: republishing an already
		// finished revision would replay its downstream wave.
		if cur, err := d.store.LoadCommitByID(p.Open.ID); err == nil && cur.Finished {
			return client.Commit{}, fmt.Errorf("commit %q already finished", p.Open.ID)
		}
	}
	// Keep the existing per-repo output lock interactions intact: LockRepo
	// serializes a pipeline's whole output publication repo-wide, and the
	// datum writer already holds repoLock before entering publishCommit.
	// Taking it before the branch lock keeps the ordering repo -> branch.
	unlockRepo := func() {}
	if p.LockRepo {
		m := d.repoLock(p.Repo)
		m.Lock()
		unlockRepo = m.Unlock
	}
	branch := effectivePublicationBranch(p)
	unlockBranch := rt.publicationBranchLocks.lock(publicationBranchLockKey(p.Repo, branch))
	locked := true
	release := func() {
		if locked {
			unlockBranch()
			unlockRepo()
			locked = false
		}
	}
	defer release()

	cm := p.Open
	if cm.ID == "" {
		started, err := d.store.StartCommit(p.Repo, p.Branch, p.Description)
		if err != nil {
			return client.Commit{}, err
		}
		cm = started
	}
	// The operation journal is durable before the commit is filled or
	// finalized. It is a hint only: recovery verifies the commit before
	// acting on it.
	if err := d.beginPublicationOperation(cm, p.Repo, p.Branch, p.Notify); err != nil {
		return client.Commit{}, fmt.Errorf("journal publication operation: %w", err)
	}
	if f := d.runtime().publicationFault; f != nil {
		if ferr := f(publicationAfterJournal, cm); ferr != nil {
			return client.Commit{}, ferr
		}
	}
	if p.Write != nil {
		if err := p.Write(cm.ID); err != nil {
			d.completePublicationOperation(cm.ID)
			return client.Commit{}, err
		}
	}
	if p.Prepare != nil {
		if err := p.Prepare(cm.ID); err != nil {
			d.completePublicationOperation(cm.ID)
			return client.Commit{}, err
		}
	}
	key := publicationKey(p.Repo, p.Branch, cm.ID)
	if prev, ok := d.loadCommitDelivery(key); ok && prev.State == deliveryDelivered {
		// The revision was already published and its downstream wave
		// delivered (a repeated finish API call, a racing panic settle).
		// Never overwrite the delivered record with a fresh pending intent:
		// that would let a later restart deliver the same revision twice.
		d.completePublicationOperation(cm.ID)
		return client.Commit{}, fmt.Errorf("commit %q already published", cm.ID)
	}
	rec := commitDelivery{
		Key:       key,
		CommitID:  cm.ID,
		Repo:      p.Repo,
		Branch:    p.Branch,
		Notify:    p.Notify,
		State:     deliveryPending,
		CreatedAt: now(),
	}
	// The intent is durable before the head can move: a crash after the
	// finish must find the event it owes.
	if err := d.saveCommitDelivery(rec); err != nil {
		d.completePublicationOperation(cm.ID)
		return client.Commit{}, fmt.Errorf("journal publication: %w", err)
	}
	if f := d.runtime().publicationFault; f != nil {
		if ferr := f(publicationAfterIntent, cm); ferr != nil {
			// crash before publication: discard the intent; the commit
			// stays open and unreachable, so there is neither revision nor
			// event to recover.
			_ = d.removeCommitDelivery(rec.Key)
			d.completePublicationOperation(cm.ID)
			return client.Commit{}, ferr
		}
	}
	fin, err := d.finishPublication(p, cm.ID)
	release()
	if err != nil {
		// A finish can fail after the record was marked finished (the head
		// advance failed). Keep the intent only when the revision became
		// finished; reconciliation verifies the branch head before firing.
		// Otherwise no publication happened: drop the intent.
		if stored, lerr := d.store.LoadCommitByID(cm.ID); lerr == nil && stored.Finished {
			if fin.ID == "" {
				fin = stored.Commit()
			}
			if p.AfterPublish != nil {
				p.AfterPublish(fin, err)
			}
			return fin, err
		}
		_ = d.removeCommitDelivery(rec.Key)
		d.completePublicationOperation(cm.ID)
		if p.AfterPublish != nil {
			// The producer's terminal work (a failed-upload reason, egress)
			// still runs: the revision is not published, and the caller
			// settles the job as failed.
			p.AfterPublish(cm, err)
		}
		return client.Commit{}, err
	}
	d.markOperationStep(opKindPublication, cm.ID, opStepPublished)
	if f := d.runtime().publicationFault; f != nil {
		if ferr := f(publicationAfterHead, fin); ferr != nil {
			// crash after the head advanced, before the downstream
			// notification: leave the pending record for reconciliation.
			return fin, ferr
		}
	}
	if p.AfterPublish != nil {
		p.AfterPublish(fin, nil)
	}
	if p.Notify {
		d.notifyCommit(fin)
	} else {
		d.resolveSuppressedDelivery(rec)
	}
	return fin, nil
}

// finishPublication closes the filled commit, optionally re-parenting it
// onto the current head for a linear output branch.
func (d *daemon) finishPublication(p *commitPublication, commitID string) (client.Commit, error) {
	if p.Linear {
		return d.finishLinear(p.Repo, p.Branch, commitID, p.Empty, p.Provenance)
	}
	return d.store.FinishCommitWithProvenance(commitID, p.Description, p.Empty, p.Provenance)
}

// finishPublishedCommit is the shared publication path for an already-open
// commit (the HTTP and MCP finish endpoints). It journals the delivery
// intent before advancing the head and notifies downstream once the
// revision is durable.
func (d *daemon) finishPublishedCommit(commitID, description string, empty bool) (client.Commit, error) {
	rec, err := d.store.LoadCommitByID(commitID)
	if err != nil {
		return client.Commit{}, err
	}
	if rec.Finished {
		return client.Commit{}, fmt.Errorf("commit %q already finished", commitID)
	}
	return d.publishCommit(&commitPublication{
		Repo:        rec.Repo,
		Branch:      rec.Branch,
		Description: description,
		Open:        rec.Commit(),
		Empty:       empty,
		Notify:      true,
	})
}

// resolveSuppressedDelivery finalizes a finished-but-not-notified revision:
// the record stays durable (observable provenance stays paired with a
// delivery record) but reconciliation will not fire it. An explicit
// notifyCommit may still promote it later.
func (d *daemon) resolveSuppressedDelivery(rec commitDelivery) {
	if cur, ok := d.loadCommitDelivery(rec.Key); ok {
		rec = cur
	}
	next, changed := rec.Transition(deliverySuppressed, now())
	if !changed {
		if next.Active() {
			// A producer explicitly promoted the revision while the
			// suppressed publication was finishing; never downgrade its
			// active delivery.
			return
		}
		d.completePublicationOperation(next.CommitID)
		return
	}
	if err := d.saveCommitDelivery(next); err != nil {
		log.Printf("commit %s: settle suppressed delivery: %v", next.CommitID, err)
		return
	}
	d.completePublicationOperation(next.CommitID)
}

// notifyCommit makes the finished revision's delivery explicit and consumes
// it. A suppressed record (manual/killed output, statistics written before
// the job's final state) is promoted here, preserving the caller's existing
// trigger timing; an already-delivered revision is a no-op, which is what
// makes repeated trigger/reconcile calls idempotent.
func (d *daemon) notifyCommit(cm client.Commit) {
	key := publicationKey(cm.Repo, cm.Branch, cm.ID)
	rec, ok := d.loadCommitDelivery(key)
	if !ok {
		rec = commitDelivery{
			Key:       key,
			CommitID:  cm.ID,
			Repo:      cm.Repo,
			Branch:    cm.Branch,
			Notify:    true,
			State:     deliveryPending,
			CreatedAt: now(),
		}
		if err := d.saveCommitDelivery(rec); err != nil {
			log.Printf("commit %s: journal delivery: %v", cm.ID, err)
			return
		}
	}
	if rec.State == deliveryDelivered {
		return
	}
	rec = rec.Promoted()
	rec.Repo = cm.Repo
	rec.Branch = cm.Branch
	d.consumeCommitDelivery(rec, cm)
}

// consumeCommitDelivery drains one durable delivery: it records that the
// delivery is in progress, spawns the consuming pipelines' jobs, and marks
// it delivered. On a retry after an interrupted consumption, the durable job
// records carrying this delivery key name the pipelines already notified, so
// they are skipped.
func (d *daemon) consumeCommitDelivery(rec commitDelivery, cm client.Commit) {
	if rec.State == deliveryDelivered {
		d.completePublicationOperation(rec.CommitID)
		return
	}
	if !d.claimCommitDelivery(rec.Key) {
		return
	}
	defer d.releaseCommitDelivery(rec.Key)

	// Re-read under the claim: a racing consumer may have completed it.
	if cur, ok := d.loadCommitDelivery(rec.Key); ok {
		rec = cur
	}
	if rec.State == deliveryDelivered {
		d.completePublicationOperation(rec.CommitID)
		return
	}
	var already map[string]bool
	if rec.State == deliveryDelivering || len(rec.Subscribers) > 0 {
		already = d.deliveryJobPipelines(rec.Key)
	}
	rec = rec.Begin(now())
	if err := d.saveCommitDelivery(rec); err != nil {
		log.Printf("commit %s: mark delivery in progress: %v", rec.CommitID, err)
		return
	}
	if cm.ID == "" {
		cm.ID = rec.CommitID
	}
	if rec.Branch != "" {
		cm.Branch = rec.Branch
	}
	if err := d.notifyCommitBody(&rec, cm, already); err != nil {
		// Leave the durable record in its retryable delivering state so a
		// later consumption (startup reconciliation) retries only the
		// unresolved/failed subscribers.
		log.Printf("commit %s: deliver downstream: %v", rec.CommitID, err)
		return
	}
	if !rec.SubscribersResolved() {
		log.Printf("commit %s: delivery has unresolved subscribers", rec.CommitID)
		return
	}
	if f := d.runtime().publicationFault; f != nil {
		if ferr := f(publicationAfterDelivery, cm); ferr != nil {
			// crash after the downstream jobs were created: the durable
			// delivery stays in the delivering state, so recovery reads
			// the job records and skips the pipelines they name instead
			// of firing them twice.
			return
		}
	}
	rec = rec.Complete(now())
	if err := d.saveCommitDelivery(rec); err != nil {
		log.Printf("commit %s: mark delivery delivered: %v", rec.CommitID, err)
		return
	}
	d.completePublicationOperation(rec.CommitID)
}

// deliveryJobPipelines reads the durable job records carrying a delivery
// key and returns the pipelines already notified. It runs only when a
// delivery is retried (crash mid-consumption), not on the normal path.
func (d *daemon) deliveryJobPipelines(key string) map[string]bool {
	out := map[string]bool{}
	for name := range d.deliveryJobRecords(key) {
		out[name] = true
	}
	return out
}

// deliveryJobRecords returns the durable job id for each pipeline already
// notified by a delivery key. The job records are the crash-safe evidence
// behind the per-subscriber ledger: a crash after saveJob and before the
// ledger write still prevents a duplicate job.
func (d *daemon) deliveryJobRecords(key string) map[string]string {
	out := map[string]string{}
	entries, err := os.ReadDir(filepath.Join(d.state, "jobs"))
	if err != nil {
		return out
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		b, err := os.ReadFile(filepath.Join(d.state, "jobs", e.Name(), "job.json"))
		if err != nil {
			continue
		}
		var rec jobRec
		if json.Unmarshal(b, &rec) != nil {
			continue
		}
		if rec.Delivery == key && rec.Pipeline != "" {
			if prev, ok := out[rec.Pipeline]; !ok || rec.ID < prev {
				out[rec.Pipeline] = rec.ID
			}
		}
	}
	return out
}

// subscriberRetryAt returns the durable next-attempt timestamp for a failed
// subscriber after attempts attempts: exponential backoff capped at a
// minute. Startup reconciliation still retries immediately on restart.
func subscriberRetryAt(attempts int) string {
	delay := time.Second
	for i := 1; i < attempts && delay < time.Minute; i++ {
		delay *= 2
	}
	return time.Now().UTC().Add(delay).Format(time.RFC3339Nano)
}

// reconcileCommitDeliveries is the startup hook for the publication journal.
// Every unresolved (pending/delivering) record is either delivered (a durable
// head advanced) or discarded (the publication never happened). Completed and
// suppressed records are terminal and are not replayed; terminal reconciliation
// (discarding unpublished intents, resolving suppressed records, clearing
// publication journals) happens where the record transitions. The unresolved
// index keeps this loop proportional to outstanding work.
func (d *daemon) reconcileCommitDeliveries() {
	if d.store == nil {
		return
	}
	for _, rec := range d.unresolvedCommitDeliveries() {
		if rec.State == deliveryDelivered {
			d.completePublicationOperation(rec.CommitID)
			continue
		}
		stored, err := d.store.LoadCommitByID(rec.CommitID)
		if err != nil || !stored.Finished || !d.commitOnBranch(rec) {
			// Crash before publication, or a finished record whose branch
			// head never moved. The revision is never deleted: an
			// unreachable finished commit is surfaced for an operator, then
			// the intent it can no longer honor is dropped.
			if err == nil && stored.Finished && rec.Repo != "" && rec.Branch != "" {
				d.surfaceOrphan(rec.Repo, rec.Branch, stored, "publication finished without advancing its branch head")
			}
			if err := d.removeCommitDelivery(rec.Key); err != nil {
				log.Printf("commit %s: drop unpublished delivery: %v", rec.CommitID, err)
			}
			d.completePublicationOperation(rec.CommitID)
			continue
		}
		if !rec.Notify {
			d.resolveSuppressedDelivery(rec)
			continue
		}
		cm := stored.Commit()
		cm.Branch = rec.Branch
		d.consumeCommitDelivery(rec, cm)
	}
}

// commitOnBranch reports whether the delivery's revision is reachable from
// the branch head. It guards the one non-atomic half of the store's finish
// (record saved, head ref not yet advanced): such a commit is finished on
// disk but was never published to consumers, so firing it would be a
// spurious event.
func (d *daemon) commitOnBranch(rec commitDelivery) bool {
	if rec.Repo == "" || rec.Branch == "" {
		return false
	}
	for _, id := range d.store.ChainFromHead(rec.Repo, rec.Branch, "") {
		if id == rec.CommitID {
			return true
		}
	}
	return false
}
