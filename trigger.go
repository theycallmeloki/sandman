// Size-based commit triggers: bytes newly committed to a watched
// branch accumulate durably, and every completed threshold unit commits
// the accumulated data to the input's dedicated accumulation branch and
// runs the pipeline on it. The branch name is deterministic (pipeline +
// input position) and reused across updates, so accumulated state is
// never orphaned.
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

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

func (d *daemon) loadTriggerAccum(pipeline string, pos int) int64 {
	b, err := os.ReadFile(d.triggerLedgerPath(pipeline, pos))
	if err != nil {
		return 0
	}
	var accum int64
	_ = json.Unmarshal(b, &accum)
	return accum
}

func (d *daemon) saveTriggerAccum(pipeline string, pos int, accum int64) {
	os.MkdirAll(filepath.Join(d.state, "triggers"), 0o755)
	b, _ := json.Marshal(accum)
	tmp := d.triggerLedgerPath(pipeline, pos) + ".tmp"
	os.WriteFile(tmp, b, 0o644)
	os.Rename(tmp, d.triggerLedgerPath(pipeline, pos))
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
	pipes, err := d.listPipelinesFiltered(nil, "", false)
	if err != nil {
		return
	}
	for _, p := range pipes {
		rec, err := d.loadPipeline(p.Name)
		if err != nil || rec.Pipeline.Input == nil || rec.Stopped {
			continue
		}
		pos := 0
		// union members carry no size triggers (rejected at creation);
		// walkInputs keeps the position counter in lock step with
		// deriveTriggerBranches, whose numbering the trigger ledgers and
		// accumulation branches depend on
		walkInputs(rec.Pipeline.Input, func(in *client.Input) {
			if in.Trigger != nil && in.Trigger.SizeBytes > 0 && in.Repo == cm.Repo && in.Trigger.Branch == cm.Branch {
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

// triggerLedgerMu serializes each size-trigger's accumulate-fire-save
// cycle: commit finishes and job outputs arrive from concurrent
// goroutines, and an unserialized read-modify-write on the ledger file
// double-fires (or drops) threshold units. The fire commits themselves
// run outside the lock — fireOnce re-enters triggerForCommit (and thus
// accumulateTriggers) for its own commit, so holding the lock across it
// would deadlock; the ledger arithmetic is what must be atomic.
var triggerLedgerMu sync.Mutex

// fireTrigger accumulates the commit's newly committed bytes in the
// durable ledger and fires the trigger once per completed threshold
// unit: each firing commits the watched branch's full accumulated view
// to the accumulation branch (the pipeline runs on it) and deducts one
// threshold from the ledger, so accumulation resets after firing. A
// single oversized commit fires once per threshold unit, sub-threshold
// commits never run the pipeline, and the ledger survives control-plane
// restarts without losing or double-counting bytes.
//
// A failed firing is not a delivery: its debited threshold unit returns to
// the ledger and the error is returned, so a later commit retries the
// pending unit. The commit-id replay guard keeps a redelivery of the same
// source commit from adding its delta a second time — without it the
// restored unit plus the re-added delta would fire the trigger twice.
func (d *daemon) fireTrigger(pipeline string, pos int, in client.Input, cm client.Commit) error {
	key := triggerBranch(pipeline, pos)
	triggerLedgerMu.Lock()
	seen := d.loadTriggerSeen(pipeline, pos)
	accum := d.loadTriggerAccum(pipeline, pos)
	if !triggerSeenHas(seen, cm.ID) {
		delta, err := d.commitDelta(cm)
		if err != nil {
			triggerLedgerMu.Unlock()
			return err
		}
		accum += delta
		d.saveTriggerSeen(pipeline, pos, triggerSeenAdd(seen, cm.ID))
	}
	fires := 0
	for accum >= in.Trigger.SizeBytes {
		fires++
		accum -= in.Trigger.SizeBytes
	}
	d.saveTriggerAccum(pipeline, pos, accum)
	triggerLedgerMu.Unlock()

	var errs []error
	for range fires {
		if err := d.fireOnce(pipeline, key, in, cm); err != nil {
			// Nothing was delivered: put the debited unit back so the next
			// commit retries it. The source commit's delta is already in
			// the replay guard, so retrying this same commit does not add
			// it again.
			triggerLedgerMu.Lock()
			d.saveTriggerAccum(pipeline, pos, d.loadTriggerAccum(pipeline, pos)+in.Trigger.SizeBytes)
			triggerLedgerMu.Unlock()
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
	var publishErr error
	published := d.commitRevision(in.Repo, branch, func(commitID string) bool {
		publishErr = d.store.PublishView(commitID, snapshot)
		return publishErr == nil
	}, nil)
	if published {
		return nil
	}
	if publishErr != nil {
		return fmt.Errorf("%w: pipeline %q: commit %q onto %s@%s: %w",
			errTriggerCommit, pipeline, cm.ID, in.Repo, branch, publishErr)
	}
	// commitRevision reports only "no revision", not which stage failed, so
	// name the subject and keep the cause opaque rather than inventing one.
	return fmt.Errorf("%w: pipeline %q: commit %q onto %s@%s",
		errTriggerCommit, pipeline, cm.ID, in.Repo, branch)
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
// <pipeline>-<pos>.json (or its <pipeline>-<pos>.seen.json replay guard)
// with an integer pos, so a name belongs to this pipeline only when the
// suffix after <pipeline>- parses as an integer — a plain prefix match
// would also remove another pipeline's ledgers ("foo" must not clear
// "foo-bar"'s).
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
		rest = strings.TrimSuffix(rest, ".seen") // the replay guard sidecar
		if _, err := strconv.Atoi(rest); err != nil {
			continue // a different pipeline's ledger (foo-bar-0 under foo-)
		}
		os.Remove(filepath.Join(d.state, "triggers", name))
	}
}
