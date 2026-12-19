package main

// Rollback downstream impact annotation.
//
// Promotion rollback restores the destination branch but deliberately does
// not recompute or rewrite downstream dataset branches. This helper annotates
// the existing downstream impact entries for a rollback plan so operators can
// see which downstream datasets currently carry materializations derived from
// the revision being removed and will therefore be inconsistent with the
// restored head until explicitly recomputed or restored.

import (
	"fmt"

	"sandman/client"
	"sandman/internal/store"
)

func (d *daemon) annotateRollbackDownstreamImpact(destRepo, destBranch, removedHead, restoredHead string, entries []client.PromotionDownstreamEntry, summary *client.PromotionDownstreamSummary) {
	if removedHead == "" || removedHead == restoredHead {
		return
	}
	for i := range entries {
		e := &entries[i]
		pl, err := d.loadPipeline(e.Pipeline)
		if err != nil || pl == nil {
			continue
		}
		outBranch := pl.Pipeline.OutputBranch
		if outBranch == "" {
			outBranch = store.DefaultBranch
		}
		head, err := d.store.BranchHead(e.Pipeline, outBranch)
		if err != nil || head == "" {
			continue
		}
		e.CurrentOutputRevision = head
		if !d.commitProvenanceContains(head, removedHead, map[string]bool{}) {
			continue
		}
		e.Inconsistent = true
		e.InconsistentReason = fmt.Sprintf(
			"rollback restores %s@%s to %s, but downstream dataset %s@%s remains at %s derived from removed revision %s; recompute or restore it explicitly",
			destRepo, destBranch, restoredHead, e.Pipeline, outBranch, head, removedHead)
		summary.Inconsistent++
	}
}

// commitProvenanceContains walks a commit's transitive provenance to report
// whether it derives from target. The visited set bounds pathological cycles
// and shared ancestry.
func (d *daemon) commitProvenanceContains(commitID, target string, visited map[string]bool) bool {
	if commitID == "" || target == "" || visited[commitID] {
		return false
	}
	if commitID == target {
		return true
	}
	visited[commitID] = true
	rec, err := d.store.LoadCommitByID(commitID)
	if err != nil || rec == nil {
		return false
	}
	for _, p := range rec.Provenance {
		if p == target || d.commitProvenanceContains(p, target, visited) {
			return true
		}
	}
	return false
}
