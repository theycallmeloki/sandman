// Size-based commit triggers: bytes newly committed to a watched
// branch accumulate durably, and every completed threshold unit commits
// the accumulated data to the input's dedicated accumulation branch and
// runs the pipeline on it. The branch name is deterministic (pipeline +
// input position) and reused across updates, so accumulated state is
// never orphaned.
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"sandman/client"
	"sandman/internal/store"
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
// that are new or grew versus the parent's view.
func (d *daemon) commitDelta(cm client.Commit) int64 {
	view, err := d.store.ResolveViewByID(cm.ID)
	if err != nil {
		return 0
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
	return delta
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
				d.fireTrigger(rec.Pipeline.Name, pos, *in, cm)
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
func (d *daemon) fireTrigger(pipeline string, pos int, in client.Input, cm client.Commit) {
	key := triggerBranch(pipeline, pos)
	triggerLedgerMu.Lock()
	accum := d.loadTriggerAccum(pipeline, pos) + d.commitDelta(cm)
	fires := 0
	for accum >= in.Trigger.SizeBytes {
		fires++
		accum -= in.Trigger.SizeBytes
	}
	d.saveTriggerAccum(pipeline, pos, accum)
	triggerLedgerMu.Unlock()
	for i := 0; i < fires; i++ {
		d.fireOnce(pipeline, key, in, cm)
	}
}

// fireOnce creates one trigger commit: the watched branch's current view
// (all accumulated data, not just the newest delta) on the accumulation
// branch. The snapshot replaces the branch's previous view, so paths that
// vanished from the source must be tombstoned here too — overwriting only
// the surviving paths would leave a deleted file readable from the prior
// firing. Any write failure abandons the commit (no partial snapshot is
// published).
func (d *daemon) fireOnce(pipeline, branch string, in client.Input, cm client.Commit) {
	snapshot, err := d.store.ResolveViewByID(cm.ID)
	if err != nil {
		return
	}
	d.commitRevision(in.Repo, branch, func(commitID string) bool {
		rec, err := d.store.LoadCommitByID(commitID)
		if err != nil {
			return false
		}
		if rec.ParentID != "" {
			parent, err := d.store.ResolveViewByID(rec.ParentID)
			if err != nil {
				return false
			}
			for p := range parent {
				if _, ok := snapshot[p]; ok {
					continue
				}
				if err := d.store.DeleteFile(commitID, p); err != nil {
					return false
				}
			}
		}
		for p, f := range snapshot {
			b, err := f.Bytes(d.store)
			if err != nil {
				return false
			}
			if err := d.store.OverwriteFile(commitID, p, b); err != nil {
				return false
			}
		}
		return true
	}, nil)
}

// clearTriggerLedgers removes a pipeline's trigger accumulation state
// (used by deletion and reset). A ledger's name is
// <pipeline>-<pos>.json with an integer pos, so a name belongs to this
// pipeline only when the suffix after <pipeline>- parses as an integer
// — a plain prefix match would also remove another pipeline's ledgers
// ("foo" must not clear "foo-bar"'s).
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
		if _, err := strconv.Atoi(rest); err != nil {
			continue // a different pipeline's ledger (foo-bar-0 under foo-)
		}
		os.Remove(filepath.Join(d.state, "triggers", name))
	}
}
