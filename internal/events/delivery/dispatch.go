package delivery

import (
	"fmt"
	"log"
	"os"
	"sort"
	"time"

	"sandman/client"
	"sandman/internal/events"
)

const leaseDuration = 30 * time.Second

// Dispatcher claims work under the store lock and performs network I/O and
// lifecycle callbacks after releasing it. Concurrent passes share the store.
type Dispatcher struct {
	Store   *Store
	Webhook Webhook
	Expired func(*Subscription, string)
	Dead    func(string, *Record)
}

func (sub *Subscription) activeWebhook() bool {
	return sub != nil && sub.Enabled && sub.Delivery.Mode == "webhook" && sub.State != "deleted" && sub.State != "expired"
}

// Dispatch returns the number of events attempted, including manual retries.
func (d Dispatcher) Dispatch(meta events.Meta, all []events.Envelope, now time.Time) int {
	now = now.UTC()
	s := d.Store
	s.Mu.Lock()
	var ids []string
	for id, sub := range s.subscriptions {
		if sub.activeWebhook() {
			ids = append(ids, id)
		}
	}
	s.Mu.Unlock()
	sort.Strings(ids)
	attempted := 0
	for _, id := range ids {
		batch, expired := s.claimNext(id, meta, all, now)
		if expired != nil && d.Expired != nil {
			d.Expired(expired, expired.Reason)
		}
		if batch != nil {
			attempted += d.send(batch, meta, now)
		}
	}
	// An unordered delivery or a manual retry can be behind the cursor.
	keys := s.retryKeys(meta, now)
	if len(keys) == 0 {
		return attempted
	}
	byID := make(map[string]events.Envelope, len(all))
	for _, ev := range all {
		byID[ev.ID] = ev
	}
	for _, key := range keys {
		if batch := s.claimRetry(key, meta, byID, now); batch != nil {
			attempted += d.send(batch, meta, now)
		}
	}
	return attempted
}

func (s *Store) claimNext(id string, meta events.Meta, all []events.Envelope, now time.Time) (*claimedBatch, *Subscription) {
	s.Mu.Lock()
	defer s.Mu.Unlock()
	sub := s.Subscription(id)
	if !sub.activeWebhook() {
		return nil, nil
	}
	if sub.AcknowledgedCursor == "" {
		next := *sub
		next.AcknowledgedCursor = events.EncodeCursor(meta, meta.HeadSeq, events.FilterHash(sub.Filter, sub.Workspace, sub.Environment))
		if err := s.SaveSubscription(&next); err != nil {
			log.Printf("events delivery: initialize cursor: %v", err)
		}
		return nil, nil
	}
	claims, err := events.DecodeCursor(sub.AcknowledgedCursor, meta)
	if err != nil {
		return nil, s.expire(sub, "cursor_invalid", now)
	}
	if len(all) > 0 && claims.Seq < all[0].Seq-1 {
		return nil, s.expire(sub, "cursor_expired", now)
	}
	limit := sub.Delivery.BatchSize
	if limit < 1 {
		limit = eventDefaultBatchSize
	}
	batch := newBatch(sub, now)
	// Only skip a contiguous prefix before the first claimed event.
	through := claims.Seq
	start := sort.Search(len(all), func(i int) bool { return all[i].Seq > claims.Seq })
	for _, ev := range all[start:] {
		if !events.EventFilterMatches(sub.Filter, sub.Workspace, sub.Environment, ev) {
			if len(batch.Events) == 0 {
				through = ev.Seq
			}
			continue
		}
		key := Key(id, ev.ID)
		rec := s.Record(key)
		if rec == nil {
			stamp := now.Format(time.RFC3339Nano)
			rec = &Record{EventDelivery: client.EventDelivery{
				SchemaVersion: events.SchemaVersion, SubscriptionID: id, EventID: ev.ID, Seq: ev.Seq,
				State: "pending", IdempotencyKey: id + ":" + ev.ID, NextAttemptAt: stamp, CreatedAt: stamp, UpdatedAt: stamp,
			}, MaxAttempts: sub.Retry.MaxAttempts}
			if err := s.SaveRecord(rec); err != nil {
				log.Printf("events delivery: persist pending record: %v", err)
				break
			}
		}
		if rec.State != "pending" && rec.State != "delivering" {
			if len(batch.Events) == 0 {
				through = ev.Seq
			}
			continue
		}
		if !s.due(key, rec, now) {
			if sub.Delivery.Ordering == "unordered" {
				continue
			}
			break
		}
		if !s.claim(batch, key, rec, ev, now) || len(batch.Events) >= limit {
			break
		}
	}
	if through > claims.Seq {
		s.advance(sub, meta, through, now)
	}
	if len(batch.Events) == 0 {
		return nil, nil
	}
	return batch, nil
}

func (s *Store) due(key string, rec *Record, now time.Time) bool {
	if s.processing[key] {
		return false
	}
	var raw string
	switch rec.State {
	case "delivering":
		raw = rec.LeaseExpiresAt
	case "pending":
		raw = rec.NextAttemptAt
	default:
		return false
	}
	at, err := time.Parse(time.RFC3339Nano, raw)
	return err != nil || !at.After(now)
}

func (s *Store) retryKeys(meta events.Meta, now time.Time) []string {
	s.Mu.Lock()
	defer s.Mu.Unlock()
	var keys []string
	for key, rec := range s.records {
		if !s.due(key, rec, now) {
			continue
		}
		sub := s.Subscription(rec.SubscriptionID)
		if sub.activeWebhook() && rec.Seq <= sub.position(meta) {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	return keys
}

func (s *Store) claimRetry(key string, meta events.Meta, byID map[string]events.Envelope, now time.Time) *claimedBatch {
	s.Mu.Lock()
	defer s.Mu.Unlock()
	rec := s.Record(key)
	if rec == nil || !s.due(key, rec, now) {
		return nil
	}
	sub := s.Subscription(rec.SubscriptionID)
	ev, ok := byID[rec.EventID]
	if !ok || !sub.activeWebhook() || rec.Seq > sub.position(meta) || !events.EventFilterMatches(sub.Filter, sub.Workspace, sub.Environment, ev) {
		return nil
	}
	batch := newBatch(sub, now)
	if !s.claim(batch, key, rec, ev, now) {
		return nil
	}
	return batch
}

type claimedBatch struct {
	Batch
	sub   Subscription
	token string
	keys  []string
}

func newBatch(sub *Subscription, now time.Time) *claimedBatch {
	return &claimedBatch{Batch: Batch{SchemaVersion: events.SchemaVersion, SubscriptionID: sub.ID}, sub: *sub, token: fmt.Sprintf("sandman-%d-%d", os.Getpid(), now.UnixNano())}
}

// An expired durable claim can be replaced directly. A live local request
// remains protected by processing even if it runs longer than the lease.
func (s *Store) claim(batch *claimedBatch, key string, rec *Record, ev events.Envelope, now time.Time) bool {
	next := *rec
	next.State = "delivering"
	next.Attempt++
	next.LeaseOwner = batch.token
	next.LeaseExpiresAt = now.Add(leaseDuration).Format(time.RFC3339Nano)
	next.UpdatedAt = now.Format(time.RFC3339Nano)
	if err := s.SaveRecord(&next); err != nil {
		log.Printf("events delivery: persist claim: %v", err)
		return false
	}
	s.processing[key] = true
	batch.keys = append(batch.keys, key)
	batch.Events = append(batch.Events, ev)
	if len(batch.keys) == 1 {
		batch.IdempotencyKey = rec.IdempotencyKey
	}
	return true
}
