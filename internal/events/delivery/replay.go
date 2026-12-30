package delivery

import (
	"fmt"
	"strings"
	"time"

	"sandman/client"
	"sandman/internal/events"
)

func (rec *Subscription) position(meta events.Meta) int64 {
	if cur, err := events.DecodeCursor(rec.AcknowledgedCursor, meta); err == nil {
		return cur.Seq
	}
	return -1
}

func (s *Store) Acknowledge(rec *Subscription, meta events.Meta, claims events.CursorClaims, at time.Time) error {
	subFilterHash := events.FilterHash(rec.Filter, rec.Workspace, rec.Environment)
	if claims.FilterHash != "" && claims.FilterHash != subFilterHash {
		return fmt.Errorf("%w: cursor is bound to a different filter", events.ErrInvalidCursor)
	}

	if claims.Seq <= rec.position(meta) {
		return nil
	}
	next := *rec
	next.AcknowledgedCursor = events.EncodeCursor(meta, claims.Seq, subFilterHash)
	next.UpdatedAt = at.Format(time.RFC3339Nano)
	if next.State == "expired" {
		next.State = "active"
		next.Reason = ""
	}

	return s.SaveSubscription(&next)
}

// Replay saves individual delivery resets before committing the cursor.
// A failure may leave some resets on disk. Retrying skips pending records
// and preserves the original idempotency keys.
func (s *Store) Replay(rec *Subscription, meta events.Meta, all []events.Envelope, targetSeq int64, req client.EventReplayRequest, at time.Time) error {
	curSeq := rec.position(meta)
	currentCursor := rec.AcknowledgedCursor
	next := *rec
	if targetSeq < curSeq {
		if strings.TrimSpace(req.Reason) == "" || strings.TrimSpace(req.Actor) == "" {
			return fmt.Errorf("backward replay reset requires actor and reason")
		}
	}
	now := at.Format(time.RFC3339Nano)
	newCursor := events.EncodeCursor(meta, targetSeq, events.FilterHash(rec.Filter, rec.Workspace, rec.Environment))
	next.AcknowledgedCursor = newCursor
	next.State = "active"
	next.Reason = ""
	next.UpdatedAt = now
	next.LastReplay = &ReplayAudit{
		At: now, Actor: req.Actor, Reason: req.Reason,
		FromCursor: currentCursor, ToCursor: newCursor,
		FromSeq: curSeq, ToSeq: targetSeq,
	}
	byID := make(map[string]events.Envelope, len(all))
	for _, ev := range all {
		byID[ev.ID] = ev
	}
	for _, del := range s.records {
		if del.SubscriptionID != rec.ID || del.Seq <= targetSeq {
			continue
		}
		ev, ok := byID[del.EventID]
		if !ok || !events.EventFilterMatches(rec.Filter, rec.Workspace, rec.Environment, ev) {
			continue
		}
		if del.State == "delivered" || del.State == "dead" || del.State == "skipped" {
			if err := s.reset(del, 0, now); err != nil {
				return err
			}
		}
	}
	return s.SaveSubscription(&next)
}

// Retry requeues a dead letter after the caller has validated the requested
// attempt limit and checked the current delivery state under Mu.
func (s *Store) Retry(del *Record, limit int, now time.Time) error {
	return s.reset(del, limit, now.Format(time.RFC3339Nano))
}

func (s *Store) reset(del *Record, limit int, now string) error {
	reset := *del
	reset.State = "pending"
	reset.Attempt = 0
	reset.NextAttemptAt = now
	reset.LastError = ""
	reset.LastStatus = 0
	reset.LeaseOwner = ""
	reset.LeaseExpiresAt = ""
	reset.DeliveredAt = ""
	reset.UpdatedAt = now

	if limit > 0 {
		reset.MaxAttempts = limit
	}
	return s.SaveRecord(&reset)
}
