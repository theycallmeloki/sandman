package delivery

import (
	"fmt"
	"log"
	"time"

	"sandman/client"
	"sandman/internal/events"
)

func (d Dispatcher) send(batch *claimedBatch, meta events.Meta, now time.Time) int {
	first, last := batch.Events[0], batch.Events[len(batch.Events)-1]
	singleID := first.ID
	if len(batch.Events) > 1 {
		singleID = ""
		batch.IdempotencyKey = fmt.Sprintf("%s:%d-%d", batch.SubscriptionID, first.Seq, last.Seq)
	}
	status, after, err := d.Webhook.Send(&batch.sub, batch.Batch, singleID, now)
	var detail string
	if err != nil {
		detail = events.RedactText(err.Error(), d.Webhook.Redactions("", batch.sub.Delivery.URL))
		if len(detail) > 1024 {
			detail = detail[:1024]
		}
	}
	dead := d.Store.finish(batch, meta, now, status, after, err != nil, detail)
	if d.Dead != nil {
		for _, rec := range dead {
			d.Dead(batch.SubscriptionID, rec)
		}
	}
	return len(batch.keys)
}

func (s *Store) finish(batch *claimedBatch, meta events.Meta, now time.Time, status int, after time.Duration, failed bool, detail string) []*Record {
	s.Mu.Lock()
	defer s.Mu.Unlock()
	var dead []*Record
	var through int64
	blocked := false
	for _, key := range batch.keys {
		delete(s.processing, key)
		rec := s.Record(key)
		if rec == nil || rec.LeaseOwner != batch.token || rec.State != "delivering" {
			blocked = true
			continue
		}
		next := *rec
		next.LastStatus = status
		next.LastError = detail
		next.UpdatedAt = now.Format(time.RFC3339Nano)
		next.LeaseOwner = ""
		next.LeaseExpiresAt = ""
		next.NextAttemptAt = ""
		if failed {
			next.fail(batch.sub.Retry, after, now)
		} else {
			next.State = "delivered"
			next.DeliveredAt = next.UpdatedAt
		}
		if err := s.SaveRecord(&next); err != nil {
			// Leave the durable lease intact for recovery on a later pass.
			log.Printf("events delivery: persist outcome: %v", err)
			blocked = true
			continue
		}
		if next.State == "dead" {
			dead = append(dead, &next)
		}
		if next.State == "pending" {
			blocked = true
		}
		if !blocked {
			through = next.Seq
		}
	}
	// Never advance past an unsaved outcome or a concurrent replay reset.
	sub := s.Subscription(batch.SubscriptionID)
	if through > 0 && sub.activeWebhook() && sub.LastReplay == batch.sub.LastReplay && sub.RequestFingerprint == batch.sub.RequestFingerprint {
		s.advance(sub, meta, through, now)
	}
	return dead
}

func (rec *Record) fail(policy client.EventRetryPolicy, after time.Duration, now time.Time) {
	limit := rec.MaxAttempts
	if limit <= 0 {
		limit = policy.MaxAttempts
	}
	if !Retryable(rec.LastStatus, policy.RetryOnStatus) || rec.Attempt >= limit {
		rec.State = "dead"
		return
	}
	rec.State = "pending"
	delay := Backoff(policy.InitialBackoff, policy.MaxBackoff, rec.Attempt)
	if after > 0 {
		maxBack, err := time.ParseDuration(policy.MaxBackoff)
		if err != nil || maxBack <= 0 {
			maxBack = 5 * time.Minute
		}
		delay = min(after, maxBack)
	}
	rec.NextAttemptAt = now.Add(delay).Format(time.RFC3339Nano)
}

func (s *Store) advance(sub *Subscription, meta events.Meta, seq int64, now time.Time) {
	if seq <= sub.position(meta) {
		return
	}
	next := *sub
	next.AcknowledgedCursor = events.EncodeCursor(meta, seq, events.FilterHash(sub.Filter, sub.Workspace, sub.Environment))
	next.UpdatedAt = now.Format(time.RFC3339Nano)
	if err := s.SaveSubscription(&next); err != nil {
		log.Printf("events delivery: persist cursor: %v", err)
	}
}
