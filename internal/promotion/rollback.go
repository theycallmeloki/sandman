package promotion

import (
	"fmt"
	"sort"
	"time"

	"sandman/client"
)

// Rollback selection refusal reasons (ADR 0004 §4.6/§5.1).
const (
	ReasonNoActivePromotion           = "no_active_promotion"
	ReasonAlreadyRolledBack           = "already_rolled_back"
	ReasonDestinationHeadMoved        = "destination_head_moved"
	ReasonRollbackRevisionUnavailable = "rollback_revision_unavailable"
	ReasonPromotionNotLatest          = "promotion_not_latest"
	ReasonDestinationMismatch         = "destination_mismatch"
	ReasonPromotionNotRollbackable    = "promotion_not_rollbackable"
)

// RollbackSelectError is a structured rollback-selection refusal. Code is
// promotion_not_found, rollback_unavailable, or rollback_stale; Reason is the
// stable machine-readable explanation.
type RollbackSelectError struct {
	Code    string
	Reason  string
	Message string
}

func (e *RollbackSelectError) Error() string {
	if e == nil {
		return "rollback selection failed"
	}
	return e.Message
}

func rollbackCompletedAt(raw string) time.Time {
	if raw == "" {
		return time.Time{}
	}
	t, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		return time.Time{}
	}
	return t
}

// completedOperations returns the destination's completed promote/rollback
// records ordered newest-first by completedAt, tie-broken by id.
func completedOperations(records []client.PromotionRecord, destinationRef string) []client.PromotionRecord {
	out := make([]client.PromotionRecord, 0, len(records))
	for _, rec := range records {
		if rec.Destination.Ref != destinationRef {
			continue
		}
		if rec.Status != StatusCompleted {
			continue
		}
		if rec.Action != ActionPromote && rec.Action != ActionRollback {
			continue
		}
		out = append(out, rec)
	}
	sort.SliceStable(out, func(i, j int) bool {
		ti, tj := rollbackCompletedAt(out[i].CompletedAt), rollbackCompletedAt(out[j].CompletedAt)
		if !ti.Equal(tj) {
			return ti.After(tj)
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// SelectRollbackPromotion selects the active completed promotion to roll back
// for a destination branch and validates its rollback target and head
// precondition. It is pure: the caller supplies the destination's live head
// and all persisted promotion records. The active promotion for a destination
// is the latest completed operation; rollback never chains recursively.
func SelectRollbackPromotion(records []client.PromotionRecord, destinationRef, promotionID, liveHead string) (client.PromotionRecord, *RollbackSelectError) {
	ops := completedOperations(records, destinationRef)

	if promotionID != "" {
		var selected *client.PromotionRecord
		for i := range records {
			if records[i].ID == promotionID {
				rec := records[i]
				selected = &rec
				break
			}
		}
		if selected == nil {
			return client.PromotionRecord{}, &RollbackSelectError{
				Code:    "promotion_not_found",
				Reason:  ReasonNoActivePromotion,
				Message: fmt.Sprintf("promotion %q not found", promotionID),
			}
		}
		rec := *selected
		if rec.Destination.Ref != destinationRef {
			return client.PromotionRecord{}, &RollbackSelectError{
				Code:    "rollback_stale",
				Reason:  ReasonDestinationMismatch,
				Message: fmt.Sprintf("promotion %s targets %s, not %s", rec.ID, rec.Destination.Ref, destinationRef),
			}
		}
		if rec.Action != ActionPromote || rec.Status != StatusCompleted {
			reason := ReasonPromotionNotRollbackable
			if rec.Action == ActionRollback {
				reason = ReasonAlreadyRolledBack
			}
			return client.PromotionRecord{}, &RollbackSelectError{
				Code:    "rollback_unavailable",
				Reason:  reason,
				Message: fmt.Sprintf("promotion %s is not a completed promotion (action=%s status=%s)", rec.ID, rec.Action, rec.Status),
			}
		}
		if len(ops) == 0 || ops[0].ID != rec.ID {
			latest := ""
			if len(ops) > 0 {
				latest = ops[0].ID
			}
			return client.PromotionRecord{}, &RollbackSelectError{
				Code:    "rollback_stale",
				Reason:  ReasonPromotionNotLatest,
				Message: fmt.Sprintf("promotion %s is not the latest completed operation for %s (latest %s)", rec.ID, destinationRef, latest),
			}
		}
		if rec.RollbackRevision == nil || *rec.RollbackRevision == "" {
			return client.PromotionRecord{}, &RollbackSelectError{
				Code:    "rollback_unavailable",
				Reason:  ReasonRollbackRevisionUnavailable,
				Message: fmt.Sprintf("promotion %s has no recorded rollback revision", rec.ID),
			}
		}
		if liveHead != rec.Destination.ResultingHead {
			return client.PromotionRecord{}, &RollbackSelectError{
				Code:    "rollback_stale",
				Reason:  ReasonDestinationHeadMoved,
				Message: fmt.Sprintf("destination branch head %s does not equal promotion %s resulting head %s", liveHead, rec.ID, rec.Destination.ResultingHead),
			}
		}
		return rec, nil
	}

	if len(ops) == 0 {
		return client.PromotionRecord{}, &RollbackSelectError{
			Code:    "rollback_unavailable",
			Reason:  ReasonNoActivePromotion,
			Message: fmt.Sprintf("no completed promotion for %s", destinationRef),
		}
	}
	latest := ops[0]
	if latest.Action == ActionRollback {
		return client.PromotionRecord{}, &RollbackSelectError{
			Code:    "rollback_unavailable",
			Reason:  ReasonAlreadyRolledBack,
			Message: fmt.Sprintf("destination %s was already rolled back by %s", destinationRef, latest.ID),
		}
	}
	if latest.RollbackRevision == nil || *latest.RollbackRevision == "" {
		return client.PromotionRecord{}, &RollbackSelectError{
			Code:    "rollback_unavailable",
			Reason:  ReasonRollbackRevisionUnavailable,
			Message: fmt.Sprintf("promotion %s has no recorded rollback revision", latest.ID),
		}
	}
	if liveHead != latest.Destination.ResultingHead {
		return client.PromotionRecord{}, &RollbackSelectError{
			Code:    "rollback_unavailable",
			Reason:  ReasonDestinationHeadMoved,
			Message: fmt.Sprintf("destination branch head %s does not equal promotion %s resulting head %s", liveHead, latest.ID, latest.Destination.ResultingHead),
		}
	}
	return latest, nil
}
