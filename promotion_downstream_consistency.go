package main

// Per-promotion downstream consistency evidence.
//
// At promote plan/apply time, before the destination branch moves, each
// affected downstream pipeline's current output head is observed. When that
// output's transitive provenance derives from the destination's prior head and
// not from the promoted source revision, the revision is recorded as a
// consistent restore target for a future rollback. Rollback restore policy
// uses this durable evidence for new records and refuses missing, mismatched,
// or unreadable evidence instead of guessing; records written before this
// field existed retain the verified ancestry walk for compatibility.

import (
	"fmt"
	"strings"

	"sandman/client"
	"sandman/internal/store"
)

func (d *daemon) capturePromotionDownstreamConsistency(priorHead, sourceRevision, destRepo, destBranch string, entries []client.PromotionDownstreamEntry) []client.PromotionDownstreamConsistency {
	if len(entries) == 0 {
		return nil
	}
	out := make([]client.PromotionDownstreamConsistency, 0, len(entries))
	for _, entry := range entries {
		outBranch := store.DefaultBranch
		if pl, err := d.loadPipeline(entry.Pipeline); err == nil && pl != nil {
			if pl.Pipeline.OutputBranch != "" {
				outBranch = pl.Pipeline.OutputBranch
			}
		} else {
			out = append(out, client.PromotionDownstreamConsistency{
				Pipeline: entry.Pipeline, OutputBranch: outBranch, Consistent: false,
				Reason: "downstream pipeline is unavailable for consistency capture",
			})
			continue
		}
		ev := client.PromotionDownstreamConsistency{
			Pipeline: entry.Pipeline, OutputBranch: outBranch,
		}
		head, err := d.store.BranchHead(entry.Pipeline, outBranch)
		if err != nil || head == "" {
			ev.Reason = fmt.Sprintf("no downstream output revision exists at %s@%s during promotion", entry.Pipeline, outBranch)
			out = append(out, ev)
			continue
		}
		ev.Revision = head
		rec, err := d.store.LoadCommit(entry.Pipeline, head)
		if err != nil || rec == nil {
			ev.Reason = "downstream output revision is unreadable for consistency capture"
			out = append(out, ev)
			continue
		}
		if !rec.Finished {
			ev.Reason = "downstream output revision is not finished"
			out = append(out, ev)
			continue
		}
		if priorHead == "" || !d.promotionEvidence().Contains(head, priorHead) {
			ev.Reason = fmt.Sprintf("downstream output revision %s does not derive from destination prior head %s", head, priorHead)
			out = append(out, ev)
			continue
		}
		if sourceRevision != "" && sourceRevision != priorHead && d.promotionEvidence().Contains(head, sourceRevision) {
			ev.Reason = fmt.Sprintf("downstream output revision %s derives from promoted source revision %s", head, sourceRevision)
			out = append(out, ev)
			continue
		}
		ev.DestinationRevision = priorHead
		ev.Consistent = true
		ev.Reason = fmt.Sprintf("downstream output revision %s derives from destination prior head %s", head, priorHead)
		out = append(out, ev)
	}
	return out
}

func findPromotionDownstreamConsistency(evidence []client.PromotionDownstreamConsistency, pipeline string) (client.PromotionDownstreamConsistency, bool) {
	for _, ev := range evidence {
		if ev.Pipeline == pipeline {
			return ev, true
		}
	}
	return client.PromotionDownstreamConsistency{}, false
}

// verifyRecordedRestoreTarget validates a recorded consistent downstream
// revision as a rollback restore target. Target identity/shape problems are
// restore_target gaps; unreadable content-addressed evidence is reported with
// restore_* content gaps.
func (d *daemon) verifyRecordedRestoreTarget(pipeline, outBranch, target, removedHead, restoredHead string) (string, []client.PromotionGap) {
	rec, err := d.store.LoadCommit(pipeline, target)
	if err != nil || rec == nil {
		return "", []client.PromotionGap{{
			Item: "restore_target", ID: target, Pipeline: pipeline,
			Reason: fmt.Sprintf("recorded restore target %s is unavailable in repo %q", target, pipeline),
		}}
	}
	if !rec.Finished {
		return "", []client.PromotionGap{{
			Item: "restore_target", ID: target, Pipeline: pipeline,
			Reason: "recorded restore target is not a finished commit",
		}}
	}
	if rec.Repo != "" && rec.Repo != pipeline {
		return "", []client.PromotionGap{{
			Item: "restore_target", ID: target, Pipeline: pipeline,
			Reason: fmt.Sprintf("recorded restore target belongs to repo %q, not %q", rec.Repo, pipeline),
		}}
	}
	if !d.promotionEvidence().Contains(target, restoredHead) {
		return "", []client.PromotionGap{{
			Item: "restore_evidence", ID: target, Pipeline: pipeline,
			Reason: fmt.Sprintf("recorded restore target %s does not derive from restored revision %s", target, restoredHead),
		}}
	}
	if d.promotionEvidence().Contains(target, removedHead) {
		return "", []client.PromotionGap{{
			Item: "restore_evidence", ID: target, Pipeline: pipeline,
			Reason: fmt.Sprintf("recorded restore target %s derives from removed revision %s", target, removedHead),
		}}
	}
	gaps := d.promotionEvidence().RestoreGaps(rec)
	if len(gaps) > 0 {
		for i := range gaps {
			if gaps[i].Pipeline == "" {
				gaps[i].Pipeline = pipeline
			}
			if !strings.HasPrefix(gaps[i].Item, "restore_") {
				gaps[i].Item = "restore_" + gaps[i].Item
			}
		}
		return "", gaps
	}
	_ = outBranch
	return target, nil
}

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
		if !d.promotionEvidence().Contains(head, removedHead) {
			continue
		}
		e.Inconsistent = true
		e.InconsistentReason = fmt.Sprintf(
			"rollback restores %s@%s to %s, but downstream dataset %s@%s remains at %s derived from removed revision %s; recompute or restore it explicitly",
			destRepo, destBranch, restoredHead, e.Pipeline, outBranch, head, removedHead)
		summary.Inconsistent++
	}
}
