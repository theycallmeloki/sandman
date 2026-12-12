// Size-based commit triggers: bytes newly committed to a watched
// branch accumulate durably, and every completed threshold unit commits
// the accumulated data to the input's dedicated accumulation branch and
// runs the pipeline on it. The branch name is deterministic (pipeline +
// input position) and reused across updates, so accumulated state is
// never orphaned.
package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"sandman/client"
	"sandman/internal/store"
)

// Trigger delivery failures. A firing either snapshots a resolvable source
// revision onto the accumulation branch (a delivery) or leaves the debited
// threshold unit in the ledger for a later retry; the sentinels let callers
// tell an unreadable source from a revision that was not published.
var (
	// errTriggerSource marks a firing whose source revision could not be
	// resolved: nothing was accumulated or delivered for it, and the ledger
	// keeps its prior pending bytes.
	errTriggerSource = errors.New("trigger source revision unavailable")
	// errTriggerCommit marks a firing whose trigger revision was not
	// published (start, snapshot, or finish failed): nothing was delivered,
	// so the threshold unit returns to the ledger.
	errTriggerCommit = errors.New("trigger revision not published")
)

// triggerBranch is a trigger input's deterministic accumulation branch:
// the pipeline name plus the input's position, stable across pipeline
// updates.
func triggerBranch(pipeline string, pos int) string {
	return fmt.Sprintf("%s-%d", pipeline, pos)
}

// deriveTriggerBranches resolves a pipeline spec's trigger inputs: the
// input's branch becomes its accumulation branch, and the trigger keeps
// the watched branch (default master).
func (d *daemon) deriveTriggerBranches(p *client.Pipeline) {
	pos := 0
	walkInputs(p.Input, func(in *client.Input) {
		if in.Trigger != nil && in.Trigger.SizeBytes > 0 {
			if in.Trigger.Branch == "" {
				in.Trigger.Branch = inputBranch(*in)
			}
			in.Branch = triggerBranch(p.Name, pos)
		}
		pos++
	})
}

// triggerLedgerPath is a trigger's durable accumulation state: the bytes
// accumulated since the last firing (durable across commits so an
// interruption never loses or double-counts bytes).
func (d *daemon) triggerLedgerPath(pipeline string, pos int) string {
	return filepath.Join(d.state, "triggers", triggerBranch(pipeline, pos)+".json")
}

// triggerLedgerState is a trigger's durable ledger: the bytes accumulated
// since the last firing, plus the ids of pending deliveries whose
// threshold unit has already been debited from Accum. The Debits set is
// what makes recovery idempotent: a pending record listed in Debits was
// already paid for and must not be debited twice, while one missing from
// it still has its unit in Accum (the process died before the debit was
// persisted, or the delivery failed and its unit was returned).
type triggerLedgerState struct {
	Accum  int64    `json:"accum"`
	Debits []string `json:"debits,omitempty"`
}

func (d *daemon) loadTriggerLedger(pipeline string, pos int) triggerLedgerState {
	b, err := os.ReadFile(d.triggerLedgerPath(pipeline, pos))
	if err != nil {
		return triggerLedgerState{}
	}
	// Ledgers written before pending deliveries held the bare accumulated
	// byte count; keep reading them so an upgrade never loses state.
	var legacy int64
	if err := json.Unmarshal(b, &legacy); err == nil {
		return triggerLedgerState{Accum: legacy}
	}
	var st triggerLedgerState
	_ = json.Unmarshal(b, &st)
	return st
}

func (d *daemon) saveTriggerLedger(pipeline string, pos int, st triggerLedgerState) error {
	if err := os.MkdirAll(filepath.Join(d.state, "triggers"), 0o755); err != nil {
		return err
	}
	b, err := json.Marshal(st)
	if err != nil {
		return err
	}
	tmp := d.triggerLedgerPath(pipeline, pos) + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, d.triggerLedgerPath(pipeline, pos))
}

func (d *daemon) loadTriggerAccum(pipeline string, pos int) int64 {
	return d.loadTriggerLedger(pipeline, pos).Accum
}

func triggerLedgerHasDebit(st triggerLedgerState, id string) bool {
	for _, d := range st.Debits {
		if d == id {
			return true
		}
	}
	return false
}

// triggerLedgerDropDebit removes a delivery id from the debit set,
// reporting whether the set changed.
func triggerLedgerDropDebit(st *triggerLedgerState, id string) bool {
	for i, d := range st.Debits {
		if d == id {
			st.Debits = append(st.Debits[:i], st.Debits[i+1:]...)
			return true
		}
	}
	return false
}

// triggerDelivery is one threshold unit's durable intent to publish a
// trigger commit: persisted before the ledger is debited, so a crash
// between the debit and the publication can retry the firing, and marked
// delivered (removed) only after the trigger commit is finished. Its ID is
// written into the trigger commit's description, so recovery can tell
// whether the publication already happened without relying on the
// commit's random id surviving the crash.
type triggerDelivery struct {
	ID           string `json:"id"`
	Pipeline     string `json:"pipeline"`
	Position     int    `json:"position"`
	InputKey     string `json:"inputKey"`
	Repo         string `json:"repo"`
	Branch       string `json:"branch"`
	Source       string `json:"source"`
	SourceBranch string `json:"sourceBranch,omitempty"`
	Threshold    int64  `json:"threshold"`
	Ordinal      int    `json:"ordinal"`
}

const triggerPendingMarker = ".pending."

// triggerDeliveryDescription is the trigger commit's recoverable identity:
// derived from the pending record, so a restart can find the published
// revision by walking the accumulation branch rather than remembering a
// random commit id that died with the process.
func triggerDeliveryDescription(id string) string {
	return "sandman-trigger-delivery:" + id
}

func newTriggerDeliveryID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("%d-%d", time.Now().UnixNano(), os.Getpid())
	}
	return hex.EncodeToString(b[:])
}

func (d *daemon) triggerPendingPrefix(pipeline string, pos int) string {
	return triggerBranch(pipeline, pos) + triggerPendingMarker
}

func (d *daemon) triggerPendingPath(pipeline string, pos int, id string) string {
	return filepath.Join(d.state, "triggers", d.triggerPendingPrefix(pipeline, pos)+id+".json")
}

func (d *daemon) saveTriggerDelivery(rec triggerDelivery) error {
	if err := os.MkdirAll(filepath.Join(d.state, "triggers"), 0o755); err != nil {
		return err
	}
	b, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	p := d.triggerPendingPath(rec.Pipeline, rec.Position, rec.ID)
	if err := os.WriteFile(p+".tmp", b, 0o644); err != nil {
		return err
	}
	return os.Rename(p+".tmp", p)
}

func (d *daemon) removeTriggerDelivery(rec triggerDelivery) error {
	err := os.Remove(d.triggerPendingPath(rec.Pipeline, rec.Position, rec.ID))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

func (d *daemon) readTriggerDelivery(path string) (triggerDelivery, bool) {
	b, err := os.ReadFile(path)
	if err != nil {
		return triggerDelivery{}, false
	}
	var rec triggerDelivery
	if err := json.Unmarshal(b, &rec); err != nil || rec.ID == "" || rec.Threshold <= 0 || rec.Pipeline == "" {
		return triggerDelivery{}, false
	}
	return rec, true
}

// loadTriggerDeliveries lists a trigger's outstanding deliveries, oldest
// ordinal first, reconstructing their input key from the record.
func (d *daemon) loadTriggerDeliveries(pipeline string, pos int) []triggerDelivery {
	entries, err := os.ReadDir(filepath.Join(d.state, "triggers"))
	if err != nil {
		return nil
	}
	prefix := d.triggerPendingPrefix(pipeline, pos)
	var out []triggerDelivery
	for _, e := range entries {
		name := e.Name()
		if !strings.HasPrefix(name, prefix) || !strings.HasSuffix(name, ".json") {
			continue
		}
		if rec, ok := d.readTriggerDelivery(filepath.Join(d.state, "triggers", name)); ok {
			rec.InputKey = triggerBranch(rec.Pipeline, rec.Position)
			out = append(out, rec)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Ordinal != out[j].Ordinal {
			return out[i].Ordinal < out[j].Ordinal
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// allTriggerDeliveries lists every outstanding delivery under the state
// directory, for startup reconciliation.
func (d *daemon) allTriggerDeliveries() []triggerDelivery {
	entries, err := os.ReadDir(filepath.Join(d.state, "triggers"))
	if err != nil {
		return nil
	}
	var out []triggerDelivery
	for _, e := range entries {
		name := e.Name()
		if !strings.Contains(name, triggerPendingMarker) || !strings.HasSuffix(name, ".json") {
			continue
		}
		if rec, ok := d.readTriggerDelivery(filepath.Join(d.state, "triggers", name)); ok {
			rec.InputKey = triggerBranch(rec.Pipeline, rec.Position)
			out = append(out, rec)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// triggerDeliveryPublished reports whether the delivery's deterministic
// trigger commit exists on its accumulation branch. Walking the branch
// chain (rather than remembering the commit id in the pending record)
// survives a crash after the commit finished but before it was marked.
func (d *daemon) triggerDeliveryPublished(rec triggerDelivery) bool {
	if d.store == nil || rec.Repo == "" || rec.Branch == "" {
		return false
	}
	want := triggerDeliveryDescription(rec.ID)
	for _, id := range d.store.ChainFromHead(rec.Repo, rec.Branch, "") {
		info, err := d.store.InspectCommit(id)
		if err == nil && info.Finished && info.Description == want {
			return true
		}
	}
	return false
}

// publishTriggerSnapshot writes and finishes one revision on the
// accumulation branch, then triggers its consumers. The description is
// the delivery identity, which is how recovery recognizes a publication
// that happened before its pending record was cleaned up.
func (d *daemon) publishTriggerSnapshot(repo, branch, description string, snapshot map[string]store.ViewEntry) error {
	if d.store == nil {
		return errors.New("no store")
	}
	_, err := d.publishCommit(&commitPublication{
		Repo:        repo,
		Branch:      branch,
		Description: description,
		Notify:      true,
		Write: func(commitID string) error {
			return d.store.PublishView(commitID, snapshot)
		},
	})
	return err
}

// ensureTriggerDebit makes the pending delivery's threshold unit paid
// exactly once: a record already in the ledger's debit set is a no-op,
// while one whose process died before persisting the debit removes its
// unit now. It reports whether the unit is backed by the ledger.
func (d *daemon) ensureTriggerDebit(rec triggerDelivery) bool {
	rt := d.runtime()
	rt.triggerLedgerMu.Lock()
	defer rt.triggerLedgerMu.Unlock()
	st := d.loadTriggerLedger(rec.Pipeline, rec.Position)
	if triggerLedgerHasDebit(st, rec.ID) {
		return true
	}
	if st.Accum < rec.Threshold {
		return false
	}
	st.Accum -= rec.Threshold
	st.Debits = append(st.Debits, rec.ID)
	return d.saveTriggerLedger(rec.Pipeline, rec.Position, st) == nil
}

// restoreTriggerDelivery returns a failed delivery's unit to the ledger
// and drops its debit marker, keeping the pending record for a later
// retry. This is the durable form of the existing failed-firing rule: the
// undelivered threshold unit stays accumulated.
func (d *daemon) restoreTriggerDelivery(rec triggerDelivery) {
	rt := d.runtime()
	rt.triggerLedgerMu.Lock()
	defer rt.triggerLedgerMu.Unlock()
	st := d.loadTriggerLedger(rec.Pipeline, rec.Position)
	st.Accum += rec.Threshold
	triggerLedgerDropDebit(&st, rec.ID)
	_ = d.saveTriggerLedger(rec.Pipeline, rec.Position, st)
}

// completeTriggerDelivery marks a published delivery delivered: the
// pending record goes first (the authoritative mark), then its debit
// marker is pruned. Both steps are crash-safe because a leftover record
// is recognized as published on the next reconciliation.
func (d *daemon) completeTriggerDelivery(rec triggerDelivery) {
	_ = d.removeTriggerDelivery(rec)
	rt := d.runtime()
	rt.triggerLedgerMu.Lock()
	defer rt.triggerLedgerMu.Unlock()
	st := d.loadTriggerLedger(rec.Pipeline, rec.Position)
	if triggerLedgerDropDebit(&st, rec.ID) {
		_ = d.saveTriggerLedger(rec.Pipeline, rec.Position, st)
	}
}

// deliverTrigger publishes one pending delivery, unless its deterministic
// trigger commit is already on the branch. On success the record is
// marked delivered; on failure it stays pending (and the caller restores
// its unit to the ledger) so a restart can retry without double-firing.
func (d *daemon) deliverTrigger(rec triggerDelivery) error {
	if d.triggerDeliveryPublished(rec) {
		d.completeTriggerDelivery(rec)
		return nil
	}
	snapshot, err := d.store.ResolveViewByID(rec.Source)
	if err != nil {
		return fmt.Errorf("%w: pipeline %q: commit %q: %w", errTriggerSource, rec.Pipeline, rec.Source, err)
	}
	if err := d.publishTriggerSnapshot(rec.Repo, rec.Branch, triggerDeliveryDescription(rec.ID), snapshot); err != nil {
		return fmt.Errorf("%w: pipeline %q: commit %q onto %s@%s: %w",
			errTriggerCommit, rec.Pipeline, rec.Source, rec.Repo, rec.Branch, err)
	}
	d.completeTriggerDelivery(rec)
	return nil
}

// retryTriggerDeliveries drains outstanding deliveries for one trigger,
// returning how many remain (accounting for their units when new
// thresholds are computed) and the errors of the attempts that failed.
// The input, when supplied, refreshes the destination in the pending
// records so a pipeline update that fixes an unusable repo takes effect.
func (d *daemon) retryTriggerDeliveries(pipeline string, pos int, in *client.Input) (int, error) {
	recs := d.loadTriggerDeliveries(pipeline, pos)
	if len(recs) == 0 {
		return 0, nil
	}
	remaining := 0
	var errs []error
	for _, rec := range recs {
		if in != nil && in.Repo != "" && in.Repo != rec.Repo {
			rec.Repo = in.Repo
			_ = d.saveTriggerDelivery(rec)
		}
		// A record left behind after its commit finished is delivered
		// already, whatever its debit marker says; mark it and move on
		// before the debit check can misread the missing unit.
		if d.triggerDeliveryPublished(rec) {
			d.completeTriggerDelivery(rec)
			continue
		}
		if !d.ensureTriggerDebit(rec) {
			remaining++
			continue
		}
		if !d.claimTriggerDelivery(rec.ID) {
			remaining++
			continue
		}
		err := d.deliverTrigger(rec)
		d.releaseTriggerDelivery(rec.ID)
		if err != nil {
			d.settleTriggerDeliveryFailure(rec)
			remaining++
			errs = append(errs, err)
		}
	}
	return remaining, errors.Join(errs...)
}

// reconcileTriggerDeliveries is the startup hook: every pending delivery
// is either recognized as already published (marked delivered, no second
// firing) or retried. Failures leave the record and its unit in place for
// the next commit or restart.
func (d *daemon) reconcileTriggerDeliveries() {
	for _, rec := range d.allTriggerDeliveries() {
		var in *client.Input
		if rec.Pipeline != "" {
			if p, err := d.loadPipeline(rec.Pipeline); err == nil && p.Pipeline.Input != nil {
				pos := 0
				walkInputs(p.Pipeline.Input, func(cur *client.Input) {
					if pos == rec.Position {
						in = cur
					}
					pos++
				})
			}
		}
		if n, err := d.retryTriggerDeliveries(rec.Pipeline, rec.Position, in); err != nil {
			log.Printf("trigger %s input %d: pending delivery %s: %v", rec.Pipeline, rec.Position, rec.ID, err)
			_ = n
		}
	}
}

// commitDelta is a commit's newly committed bytes: the sizes of files
// that are new or grew versus the parent's view. An unresolvable source
// revision is an error, not zero bytes: treating it as an empty delta
// would silently lose the revision's accumulation.
func (d *daemon) commitDelta(cm client.Commit) (int64, error) {
	view, err := d.store.ResolveViewByID(cm.ID)
	if err != nil {
		return 0, fmt.Errorf("%w: commit %q: %w", errTriggerSource, cm.ID, err)
	}
	var parent map[string]store.ViewEntry
	if cm.ParentID != "" {
		parent, _ = d.store.ResolveViewByID(cm.ParentID)
	}
	var delta int64
	for p, f := range view {
		pf, ok := parent[p]
		if !ok {
			delta += int64(f.Size())
		} else {
			fh, _ := f.Hash(d.store)
			ph, _ := pf.Hash(d.store)
			if fh != ph && f.Size() > pf.Size() {
				delta += int64(f.Size() - pf.Size())
			}
		}
	}
	return delta, nil
}

// accumulateTriggers applies every size trigger watching the commit's
// branch: the commit's newly committed bytes accumulate in the durable
// ledger, and each completed threshold unit fires by committing the
// watched branch's accumulated view to the trigger's accumulation branch
// — whose finish triggers the pipeline normally.
func (d *daemon) accumulateTriggers(cm client.Commit) {
	// only pipelines that subscribe to the commit's repo/branch can hold a
	// size trigger watching it; the subscriber index keeps this walk off
	// the whole pipeline fleet. The watched branch is indexed as a second
	// subscription of the trigger node, so a commit on it resolves here
	// even though the input consumes its derived accumulation branch.
	subs := d.ensurePipelineSubscribers().lookup(makeSubscriberKey(cm.Repo, cm.Branch))
	names := make([]string, 0, len(subs))
	for name := range subs {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		rec, err := d.loadPipeline(name)
		if err != nil || rec.Pipeline.Input == nil || rec.Stopped {
			continue
		}
		wanted := make(map[int]struct{}, len(subs[name]))
		for _, pos := range subs[name] {
			wanted[pos] = struct{}{}
		}
		pos := 0
		// union members carry no size triggers (rejected at creation);
		// walkInputs keeps the position counter in lock step with
		// deriveTriggerBranches, whose numbering the trigger ledgers and
		// accumulation branches depend on
		walkInputs(rec.Pipeline.Input, func(in *client.Input) {
			if _, ok := wanted[pos]; ok && in.Trigger != nil && in.Trigger.SizeBytes > 0 &&
				in.Repo == cm.Repo && in.Trigger.Branch == cm.Branch {
				if err := d.fireTrigger(rec.Pipeline.Name, pos, *in, cm); err != nil {
					// No caller can retry a background trigger, so the
					// failure is logged with its subject: the ledger keeps
					// the undelivered threshold unit and the next commit
					// retries it (the commit-id replay guard prevents a
					// redelivery of this same commit from double-counting).
					log.Printf("trigger %s input %d: commit %s on %s@%s: %v",
						rec.Pipeline.Name, pos, cm.ID, cm.Repo, cm.Branch, err)
				}
			}
			pos++
		})
	}
}

// triggerLedgerMu (runtimeState) serializes each size-trigger's
// accumulate-fire-save cycle: commit finishes and job outputs arrive from
// concurrent goroutines, and an unserialized read-modify-write on the
// ledger file double-fires (or drops) threshold units. The fire commits
// themselves run outside the lock — fireOnce re-enters triggerForCommit
// (and thus accumulateTriggers) for its own commit, so holding the lock
// across it would deadlock; the ledger arithmetic is what must be atomic.
//
// triggerDeliveries keeps at most one goroutine delivering a given pending
// record. Two commit finishes can race into retryTriggerDeliveries for the
// same pending unit; without the claim both could pass the "already
// published?" check before either commits and then publish the same
// delivery twice. A failed claim is not an error: the owner is delivering
// it, so the unit is neither restored nor re-journaled.

// claimTriggerDelivery records the caller as the delivery owner, reporting
// false when another goroutine already holds the claim.
func (d *daemon) claimTriggerDelivery(id string) bool {
	return d.runtime().triggerDeliveries.claim(id)
}

// releaseTriggerDelivery drops the caller's delivery claim.
func (d *daemon) releaseTriggerDelivery(id string) {
	d.runtime().triggerDeliveries.release(id)
}

// attemptTriggerDelivery claims and publishes one delivery. A claim lost
// to a concurrent deliverer returns nil: the other goroutine owns the
// record and will mark it delivered.
func (d *daemon) attemptTriggerDelivery(rec triggerDelivery) error {
	if !d.claimTriggerDelivery(rec.ID) {
		return nil
	}
	defer d.releaseTriggerDelivery(rec.ID)
	return d.deliverTrigger(rec)
}

// settleTriggerDeliveryFailure handles a failed delivery: if the commit
// nevertheless became published (a racing attempt or a crash window),
// mark it delivered; otherwise return its unit to the ledger and keep the
// pending record for retry.
func (d *daemon) settleTriggerDeliveryFailure(rec triggerDelivery) {
	if d.triggerDeliveryPublished(rec) {
		d.completeTriggerDelivery(rec)
		return
	}
	d.restoreTriggerDelivery(rec)
}

// fireTrigger accumulates the commit's newly committed bytes in the
// durable ledger and fires the trigger once per completed threshold
// unit: each firing commits the watched branch's full accumulated view
// to the accumulation branch (the pipeline runs on it) and deducts one
// threshold from the ledger, so accumulation resets after firing. A
// single oversized commit fires once per threshold unit, sub-threshold
// commits never run the pipeline, and the ledger survives control-plane
// restarts without losing or double-counting bytes.
//
// Each completed unit is journaled as a pending delivery before the
// ledger is debited, and the pending record is removed only after its
// trigger commit is finished. A crash between the two therefore neither
// loses the firing nor repeats a published one: startup reconciliation
// finds published commits by their deterministic description and retries
// the rest.
//
// A failed firing is not a delivery: its debited threshold unit returns to
// the ledger and its pending record stays for a later retry. The commit-id
// replay guard keeps a redelivery of the same source commit from adding
// its delta a second time — without it the restored unit plus the re-added
// delta would fire the trigger twice.
func (d *daemon) fireTrigger(pipeline string, pos int, in client.Input, cm client.Commit) error {
	key := triggerBranch(pipeline, pos)
	// Drain earlier outstanding deliveries first: their units are either
	// already debited or restored to the ledger, and leaving them for a
	// new commit to re-journal would double-fire them.
	pendingUnits, retryErr := d.retryTriggerDeliveries(pipeline, pos, &in)

	rt := d.runtime()
	rt.triggerLedgerMu.Lock()
	seen := d.loadTriggerSeen(pipeline, pos)
	st := d.loadTriggerLedger(pipeline, pos)
	if !triggerSeenHas(seen, cm.ID) {
		delta, err := d.commitDelta(cm)
		if err != nil {
			rt.triggerLedgerMu.Unlock()
			return errors.Join(retryErr, err)
		}
		st.Accum += delta
		// Persist the accumulated delta before journaling its threshold
		// units: a crash after the pending write still finds the bytes.
		if err := d.saveTriggerLedger(pipeline, pos, st); err != nil {
			rt.triggerLedgerMu.Unlock()
			return errors.Join(retryErr, fmt.Errorf("trigger ledger: %w", err))
		}
		d.saveTriggerSeen(pipeline, pos, triggerSeenAdd(seen, cm.ID))
	}
	// Units whose delivery is already pending stay in the accumulator
	// until they are delivered or retried; only the remainder is new work.
	units := st.Accum / in.Trigger.SizeBytes
	fires := units - int64(pendingUnits)
	if fires < 0 {
		fires = 0
	}
	deliveries := make([]triggerDelivery, 0, fires)
	// Journal every pending delivery BEFORE debiting its unit.
	for i := int64(0); i < fires; i++ {
		rec := triggerDelivery{
			ID:           newTriggerDeliveryID(),
			Pipeline:     pipeline,
			Position:     pos,
			InputKey:     key,
			Repo:         in.Repo,
			Branch:       key,
			Source:       cm.ID,
			SourceBranch: in.Trigger.Branch,
			Threshold:    in.Trigger.SizeBytes,
			Ordinal:      int(i),
		}
		if err := d.saveTriggerDelivery(rec); err != nil {
			for _, done := range deliveries {
				_ = d.removeTriggerDelivery(done)
			}
			rt.triggerLedgerMu.Unlock()
			return errors.Join(retryErr, fmt.Errorf("persist trigger delivery: %w", err))
		}
		deliveries = append(deliveries, rec)
	}
	if len(deliveries) > 0 {
		st.Accum -= int64(len(deliveries)) * in.Trigger.SizeBytes
		for _, rec := range deliveries {
			st.Debits = append(st.Debits, rec.ID)
		}
		if err := d.saveTriggerLedger(pipeline, pos, st); err != nil {
			// The debit was not persisted, so the units remain in the
			// ledger; drop the records that were just written.
			for _, rec := range deliveries {
				_ = d.removeTriggerDelivery(rec)
			}
			rt.triggerLedgerMu.Unlock()
			return errors.Join(retryErr, fmt.Errorf("trigger ledger: %w", err))
		}
	}
	rt.triggerLedgerMu.Unlock()

	var errs []error
	if retryErr != nil {
		errs = append(errs, retryErr)
	}
	for _, rec := range deliveries {
		if err := d.attemptTriggerDelivery(rec); err != nil {
			// Nothing was delivered: put the debited unit back and keep the
			// pending record so the next commit or restart retries it.
			d.settleTriggerDeliveryFailure(rec)
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// fireOnce creates one trigger commit: the watched branch's current view
// (all accumulated data, not just the newest delta) on the accumulation
// branch. The snapshot replaces the branch's previous view — PublishView
// publishes the source's existing blob parts by reference and tombstones
// paths that vanished from the source, so a deleted file is never left
// readable from the prior firing and unchanged content is not rewritten.
// Any publish failure abandons the commit (no partial snapshot is
// published), and the error names which half failed: resolving the source
// view (errTriggerSource) or publishing the trigger revision
// (errTriggerCommit), including the store's own publish error.
func (d *daemon) fireOnce(pipeline, branch string, in client.Input, cm client.Commit) error {
	snapshot, err := d.store.ResolveViewByID(cm.ID)
	if err != nil {
		return fmt.Errorf("%w: pipeline %q: commit %q: %w", errTriggerSource, pipeline, cm.ID, err)
	}
	if err := d.publishTriggerSnapshot(in.Repo, branch, "", snapshot); err != nil {
		return fmt.Errorf("%w: pipeline %q: commit %q onto %s@%s: %w",
			errTriggerCommit, pipeline, cm.ID, in.Repo, branch, err)
	}
	return nil
}

// triggerSeenPath is a trigger's replay guard: which source commits the
// ledger has already counted. Redelivery of a commit (a retry after a
// failed publication, or a repeated finish notification) must not add its
// delta again, or the restored threshold unit would fire twice.
func (d *daemon) triggerSeenPath(pipeline string, pos int) string {
	return filepath.Join(d.state, "triggers", triggerBranch(pipeline, pos)+".seen.json")
}

// triggerSeenLimit bounds the replay guard. Redeliveries are near-term
// (the same commit replayed by a retry), so a bounded window keeps the
// guard useful without growing the state directory with every commit.
const triggerSeenLimit = 64

func (d *daemon) loadTriggerSeen(pipeline string, pos int) []string {
	b, err := os.ReadFile(d.triggerSeenPath(pipeline, pos))
	if err != nil {
		return nil
	}
	var seen []string
	_ = json.Unmarshal(b, &seen)
	return seen
}

func (d *daemon) saveTriggerSeen(pipeline string, pos int, seen []string) {
	os.MkdirAll(filepath.Join(d.state, "triggers"), 0o755)
	b, _ := json.Marshal(seen)
	tmp := d.triggerSeenPath(pipeline, pos) + ".tmp"
	os.WriteFile(tmp, b, 0o644)
	os.Rename(tmp, d.triggerSeenPath(pipeline, pos))
}

func triggerSeenHas(seen []string, commitID string) bool {
	for _, id := range seen {
		if id == commitID {
			return true
		}
	}
	return false
}

// triggerSeenAdd records a commit id, keeping only the most recent window.
func triggerSeenAdd(seen []string, commitID string) []string {
	if triggerSeenHas(seen, commitID) {
		return seen
	}
	seen = append(seen, commitID)
	if len(seen) > triggerSeenLimit {
		seen = seen[len(seen)-triggerSeenLimit:]
	}
	return seen
}

// clearTriggerLedgers removes a pipeline's trigger accumulation state
// (used by deletion and reset). A ledger's name is
// <pipeline>-<pos>.json (or its <pipeline>-<pos>.seen.json replay guard,
// or a <pipeline>-<pos>.pending.<delivery>.json journal entry) with an
// integer pos, so a name belongs to this pipeline only when the suffix
// after <pipeline>- parses as an integer — a plain prefix match would also
// remove another pipeline's ledgers ("foo" must not clear "foo-bar"'s).
func (d *daemon) clearTriggerLedgers(pipeline string) {
	prefix := pipeline + "-"
	entries, err := os.ReadDir(filepath.Join(d.state, "triggers"))
	if err != nil {
		return
	}
	for _, e := range entries {
		name := e.Name()
		if !strings.HasPrefix(name, prefix) {
			continue
		}
		rest := strings.TrimPrefix(name, prefix)
		rest = strings.TrimSuffix(rest, ".tmp") // a crash-leftover tmp+rename
		rest = strings.TrimSuffix(rest, ".json")
		if i := strings.Index(rest, triggerPendingMarker); i >= 0 {
			rest = rest[:i] // a pending-delivery journal entry
		} else {
			rest = strings.TrimSuffix(rest, ".seen") // the replay guard sidecar
		}
		if _, err := strconv.Atoi(rest); err != nil {
			continue // a different pipeline's ledger (foo-bar-0 under foo-)
		}
		os.Remove(filepath.Join(d.state, "triggers", name))
	}
}
