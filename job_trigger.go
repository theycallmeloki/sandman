package main

// Job trigger dispatch: durable commit-delivery consumption, subscriber
// candidate resolution, duplicate-pairing guards, job creation, and spawn.

import (
	"errors"
	"fmt"
	"sort"

	"sandman/client"
	"sandman/internal/execution"
)

// triggerForCommit launches one job per running pipeline subscribed to the
// commit's repo. Jobs run in their own goroutines; the trigger never
// blocks. It is called by the commit-finish callers (the HTTP handler,
// job output, cron, spout, git push). Every finished commit on a watched
// branch — including commits with no file changes — triggers exactly one
// job per consuming pipeline. Exactly one job is created per input pairing
// per wave: near-simultaneous commits on two sides can each pair with the
// other's fresh head, so the duplicate check and the job record's creation
// are atomic under triggerMu — a racing trigger sees the record and skips
// instead of double-spawning — and a pairing that would join a fresh
// commit with the other side's still-stale head is deferred
// (crossPairingConsistent) until the catch-up trigger forms the coherent
// pairing. Every new commit on any cross side pairs with the other sides'
// current heads at trigger time, so a lone side whose partner has no head
// yet still gets a job; a cross may combine an upstream pipeline's output
// repository with a plain repository, running against the current upstream
// output (never a stale or partial one). The bookkeeping stays correct
// under a large burst of rapid input revisions across many pipelines:
// every revision is accepted and consumed with a job, and the final head
// converges to completion.
func (d *daemon) triggerForCommit(cm client.Commit) {
	// The durable delivery is the authority: a revision already delivered
	// (or one whose publication stored a suppressed record) is not fired
	// again; a direct caller (branch retarget, legacy/test path) journals
	// the intent here before any job is spawned.
	d.notifyCommit(cm)
}

// notifyCommitBody spawns the jobs for one durable delivery, updating the
// per-subscriber ledger after each outcome. already names the pipelines a
// prior, interrupted consumption of the same delivery already notified;
// they are skipped so a retry cannot double-fire. All subscribers are
// processed even when one fails: a successful subscriber stays durably
// delivered while a failed one remains retryable. The body is called with
// no publication lock held.
func (d *daemon) notifyCommitBody(delivery *commitDelivery, cm client.Commit, already map[string]bool) error {
	// size triggers watching the commit's branch accumulate their bytes and
	// may fire; the trigger commits they create re-enter here
	d.accumulateTriggers(cm)
	var errs []error
	saveDelivery := func() {
		if err := d.saveCommitDelivery(*delivery); err != nil {
			errs = append(errs, fmt.Errorf("commit %s: persist subscriber ledger: %w", cm.ID, err))
		}
	}
	// Durable job records are authoritative evidence of a subscriber that
	// was already notified: recover ledger entries for a legacy delivering
	// record or a crash between saveJob and the ledger write.
	if len(already) > 0 {
		durable := d.deliveryJobRecords(delivery.Key)
		for name, ok := range already {
			if !ok {
				continue
			}
			jobID := durable[name]
			out, _ := delivery.Subscriber(name)
			if out.State == subscriberDelivered && out.JobID == jobID {
				continue
			}
			delivery.MarkSubscriberDelivered(name, jobID, now())
			saveDelivery()
		}
	}
	// Candidate subscribers are the current index members plus any
	// unresolved ledger entries (so a stopped/removed pipeline converges to
	// an explicit skip and a failed subscriber is retried).
	names := d.subscribersFor(cm.Repo, cm.Branch)
	seen := make(map[string]bool, len(names))
	for _, name := range names {
		seen[name] = true
	}
	for name, out := range delivery.Subscribers {
		if out.State == subscriberDelivered || out.State == subscriberSkipped {
			continue
		}
		if !seen[name] {
			names = append(names, name)
			seen[name] = true
		}
	}
	sort.Strings(names)
	pendingAdded := false
	for _, name := range names {
		if out, ok := delivery.Subscriber(name); ok &&
			(out.State == subscriberDelivered || out.State == subscriberSkipped) {
			continue
		}
		if delivery.EnsureSubscriber(name) {
			pendingAdded = true
		}
	}
	if pendingAdded {
		saveDelivery()
	}
	markSkipped := func(name, reason string) {
		delivery.MarkSubscriberSkipped(name, reason, now())
		saveDelivery()
	}
	// only the commit's subscribers are candidates: the repository/branch
	// index replaced a full pipeline listing, so dispatch cost tracks the
	// consumers of this revision, not the size of the pipeline fleet.
	for _, name := range names {
		if delivery.SubscriberResolved(name) {
			continue // already delivered/skipped by an earlier consumption
		}
		if already[name] {
			// The durable job merge above normally records this; keep the
			// guard so a supplied already map can never double-spawn.
			delivery.MarkSubscriberDelivered(name, "", now())
			saveDelivery()
			continue
		}
		// A pipeline whose transaction head job has not been scheduled yet
		// must not be triggered twice: the transaction coordinator is the
		// sole scheduler for it.
		if d.txNoteTrigger(name) {
			markSkipped(name, "transaction coordinator owns trigger")
			continue
		}
		rec, err := d.loadPipeline(name)
		if err != nil || rec.Pipeline.Input == nil {
			markSkipped(name, "pipeline unavailable")
			continue
		}
		if rec.State == stateFailure || rec.State == stateCrashed {
			markSkipped(name, "pipeline not running")
			continue
		}
		if rec.Stopped {
			markSkipped(name, "pipeline stopped")
			continue // stopped pipelines ignore new commits
		}
		if rec.Pipeline.Service != nil {
			// a service is never triggered per commit: its single
			// long-lived job refreshes its served input itself
			markSkipped(name, "service pipeline")
			continue
		}
		if !pipelineConsumes(rec.Pipeline.Input, cm.Repo, cm.Branch) {
			markSkipped(name, "pipeline does not consume commit")
			continue
		}
		// the pairing at trigger time: the commit that fired the trigger
		// on its side, each other side at its current head. Anchoring the
		// firing revision matters when the branch has already advanced
		// past it — a delayed trigger must process the revision whose
		// finish called it, not the newer head.
		heads := d.pairHeadsForCommit(rec.Pipeline.Input, cm)
		// exactly one job per input pairing: two sides' commits landing
		// near-simultaneously can each pair with the other's fresh head,
		// and the second trigger must not spawn a duplicate job for the
		// same input set (one job per wave, never extra). The
		// duplicate check and the job record's creation are atomic, so a
		// racing trigger sees the record instead of double-spawning.
		rt := d.runtime()
		rt.triggerMu.Lock()
		if d.hasRunningJobWithInputs(rec.Pipeline.Name, heads) {
			rt.triggerMu.Unlock()
			markSkipped(name, "input pairing already has a job")
			continue
		}
		// provenance consistency: two sides that derive from the same
		// source branch must pair at the same source revision. A trigger
		// that pairs a fresh commit with the other side's still-stale head
		// (the other side has not caught up yet) is deferred instead of
		// spawning a mismatched job — the catch-up trigger will form the
		// coherent pairing (one commit per source revision, never one per
		// dependency path).
		if !d.crossPairingConsistent(heads) {
			rt.triggerMu.Unlock()
			markSkipped(name, "input pairing inconsistent")
			continue
		}
		id := newJobID(d.name)
		jr, planErr := newJobRecForMode(*rec, heads, id, execution.ModeNormal, jobPlanOptions{})
		if planErr != nil {
			markSkipped(name, "execution plan: "+planErr.Error())
			rt.triggerMu.Unlock()
			continue
		}
		jr.Delivery = delivery.Key
		var saveErr error
		if f := d.runtime().publicationFault; f != nil {
			if ferr := f(publicationBeforeSubscriberJob+":"+name, cm); ferr != nil {
				saveErr = ferr
			}
		}
		if saveErr == nil {
			saveErr = d.saveJob(jr) // creates the job dir atomically
		}
		rt.triggerMu.Unlock()
		if saveErr != nil {
			prev, _ := delivery.Subscriber(name)
			delivery.MarkSubscriberFailed(name, saveErr.Error(), now(), subscriberRetryAt(prev.Attempts+1))
			saveDelivery()
			errs = append(errs, fmt.Errorf("commit %s: save job for pipeline %s: %w", cm.ID, name, saveErr))
			continue
		}
		// The job is durable: record the subscriber delivered immediately
		// so a later dispatch error cannot make a retry create another job.
		delivery.MarkSubscriberDelivered(name, id, now())
		saveDelivery()
		// the saved record is the request: dispatch materializes exactly
		// the input set persisted above, never a fresh branch-head read (a
		// head that advanced between the request's creation and dispatch
		// must not replace it)
		reqHeads, err := d.requestHeads(jr)
		if err != nil {
			if serr := d.saveJobRecorder(jr).Fail("execution request: "+err.Error(), "execution request failure"); serr != nil {
				errs = append(errs, fmt.Errorf("commit %s: save failed job %s for pipeline %s: %w", cm.ID, jr.ID, name, serr))
			}
			continue
		}
		// a commit produced by a failed job propagates the failure: the
		// consuming job is recorded failed without executing. The
		// producing job is resolved from this job's persisted execution
		// request, not from the commit that fired the trigger: a caller
		// that re-resolved a newer head must never attach that head's
		// failure (or miss the request commit's) to work it does not
		// consume.
		propagated := d.propagatedFailure(jr.InputCommits)
		d.spawnJob(rec, reqHeads, propagated, id, jr)
	}
	// a finished commit always wakes the blocking waits, even when no
	// job spawned (a service pipeline consumes the commit by refreshing
	// its served input; an empty flush re-checks its closure): services
	// and flushes advance on the signal
	d.stateChanged.signal()
	if len(errs) > 0 {
		return errors.Join(errs...)
	}
	if !delivery.SubscribersResolved() {
		return fmt.Errorf("commit %s: delivery has unresolved subscribers", cm.ID)
	}
	return nil
}
