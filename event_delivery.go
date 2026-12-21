package main

// Webhook event delivery: claim/deliver matching events with durable leases,
// bounded retry/backoff, deterministic idempotency keys, dead-lettering, and
// manual retry (ADR 0012 §4). Delivery is at-least-once; receivers
// deduplicate on the deterministic event id / delivery idempotency key.

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"sandman/client"
	"sandman/internal/events"
)

const eventDeliveryLease = 30 * time.Second

type eventWebhookBatch struct {
	SchemaVersion  int               `json:"schemaVersion"`
	SubscriptionID string            `json:"subscriptionId"`
	IdempotencyKey string            `json:"idempotencyKey"`
	Events         []events.Envelope `json:"events"`
}

func eventRetryBackoff(sub *eventSubscriptionRecord, attempt int) time.Duration {
	initial, err := time.ParseDuration(sub.Retry.InitialBackoff)
	if err != nil || initial <= 0 {
		initial = time.Second
	}
	maxDelay, err := time.ParseDuration(sub.Retry.MaxBackoff)
	if err != nil || maxDelay < initial {
		maxDelay = 5 * time.Minute
	}
	d := initial
	for i := 1; i < attempt; i++ {
		if d >= maxDelay/2 {
			d = maxDelay
			break
		}
		d *= 2
	}
	if d > maxDelay {
		d = maxDelay
	}
	return d
}

func parseRetryAfter(raw string, now time.Time) time.Duration {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0
	}
	if secs, err := strconv.Atoi(raw); err == nil {
		if secs > 0 {
			return time.Duration(secs) * time.Second
		}
		return 0
	}
	if t, err := http.ParseTime(raw); err == nil {
		d := t.Sub(now)
		if d > 0 {
			return d
		}
	}
	return 0
}

func eventStatusRetryable(status int, rec *eventDeliveryRecord, retryOn []string) bool {
	if status == 408 || status == 429 || (status >= 500 && status <= 599) {
		return true
	}
	if status == 0 {
		// Network/timeout/secret-resolution error.
		return true
	}
	for _, s := range retryOn {
		if s == strconv.Itoa(status) {
			return true
		}
	}
	return false
}

func (d *daemon) eventWebhookSecrets(ref string, resolved string, rawURL string) []string {
	secrets := d.eventSecretValues()
	if resolved != "" {
		secrets = append(secrets, resolved)
	}
	if rawURL != "" {
		secrets = append(secrets, rawURL)
	}
	sort.Slice(secrets, func(i, j int) bool {
		if len(secrets[i]) != len(secrets[j]) {
			return len(secrets[i]) > len(secrets[j])
		}
		return secrets[i] < secrets[j]
	})
	return secrets
}

func (d *daemon) sendEventWebhook(sub *eventSubscriptionRecord, batch eventWebhookBatch, idempotencyKey string, singleEventID string, now time.Time) (int, string, time.Duration, error) {
	body, err := json.Marshal(batch)
	if err != nil {
		return 0, "", 0, err
	}
	secret := ""
	resolved := ""
	if sub.Delivery.SecretRef != "" {
		v, serr := notificationSecretValue(d, sub.Delivery.SecretRef)
		if serr != nil {
			return 0, "", 0, serr
		}
		resolved = v
		secret = v
	}
	req, err := http.NewRequest(http.MethodPost, sub.Delivery.URL, bytes.NewReader(body))
	if err != nil {
		return 0, "", 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "sandman-events/1")
	if secret != "" {
		req.Header.Set("Authorization", "Bearer "+secret)
		mac := hmac.New(sha256.New, []byte(secret))
		mac.Write(body)
		req.Header.Set("X-Sandman-Signature", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	}
	req.Header.Set("Idempotency-Key", idempotencyKey)
	req.Header.Set("X-Sandman-Subscription-Id", sub.ID)
	if singleEventID != "" {
		req.Header.Set("X-Sandman-Event-Id", singleEventID)
	}
	timeout, perr := time.ParseDuration(sub.Delivery.Timeout)
	if perr != nil || timeout <= 0 {
		timeout = 10 * time.Second
	}
	base := d.eventSubscriptionManagerNoErr()
	transport := http.RoundTripper(nil)
	if base != nil && base.httpClient != nil {
		transport = base.httpClient.Transport
	}
	hc := &http.Client{
		Timeout:   timeout,
		Transport: transport,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			// Webhook redirects are never followed (ADR 0012 §4).
			return http.ErrUseLastResponse
		},
	}
	resp, rerr := hc.Do(req)
	if rerr != nil {
		secrets := d.eventWebhookSecrets(sub.Delivery.SecretRef, resolved, sub.Delivery.URL)
		return 0, "", 0, fmt.Errorf("%s", events.RedactText(rerr.Error(), secrets))
	}
	defer resp.Body.Close()
	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	var retryAfter time.Duration
	if ra := resp.Header.Get("Retry-After"); ra != "" {
		retryAfter = parseRetryAfter(ra, now)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		secrets := d.eventWebhookSecrets(sub.Delivery.SecretRef, resolved, sub.Delivery.URL)
		detail := strings.TrimSpace(events.RedactText(string(respBody), secrets))
		if len(detail) > 300 {
			detail = detail[:300] + "..."
		}
		msg := fmt.Sprintf("http status %d", resp.StatusCode)
		if detail != "" {
			msg += ": " + detail
		}
		return resp.StatusCode, "", retryAfter, fmt.Errorf("%s", msg)
	}
	return resp.StatusCode, resolved, retryAfter, nil
}

func (d *daemon) eventSubscriptionManagerNoErr() *eventSubscriptionManager {
	m, _ := d.eventSubscriptionManager()
	return m
}

func (d *daemon) dispatchEventDeliveriesDue(now time.Time) int {
	m, err := d.eventSubscriptionManager()
	if err != nil || m == nil {
		return 0
	}
	l, err := d.eventLog()
	if err != nil || l == nil {
		return 0
	}
	now = now.UTC()
	meta, err := l.Meta()
	if err != nil {
		return 0
	}
	all := l.Events()
	ret := events.RetentionState(meta, all)
	oldest := ret.OldestSeq
	if len(all) == 0 {
		oldest = 1
	}
	byID := make(map[string]events.Envelope, len(all))
	for _, ev := range all {
		byID[ev.ID] = ev
	}

	// Snapshot subscription IDs to avoid holding the manager lock across I/O.
	m.mu.Lock()
	ids := make([]string, 0, len(m.subs))
	for id, rec := range m.subs {
		if rec.Delivery.Mode == "webhook" && rec.Enabled && rec.State != "deleted" && rec.State != "expired" {
			ids = append(ids, id)
		}
	}
	m.mu.Unlock()
	sort.Strings(ids)
	attempted := 0

	for _, id := range ids {
		attempted += d.dispatchForSubscription(m, id, meta, all, byID, oldest, now)
	}
	// Manual dead-letter retries may point behind the subscription cursor.
	attempted += d.dispatchRetriedDeliveries(m, meta, byID, now)
	return attempted
}

func (d *daemon) markSubscriptionExpired(m *eventSubscriptionManager, rec *eventSubscriptionRecord, reason string, now time.Time) {
	rec.State = "expired"
	rec.Reason = reason
	rec.UpdatedAt = now.Format(time.RFC3339Nano)
	_ = m.persistSubscriptionLocked(rec)
	d.emitSubscriptionStateEvent(rec, "event.subscription.expired", reason)
}

func (d *daemon) dispatchForSubscription(m *eventSubscriptionManager, id string, meta events.Meta, all []events.Envelope, byID map[string]events.Envelope, oldest int64, now time.Time) int {
	m.mu.Lock()
	rec := m.subs[id]
	if rec == nil || !rec.Enabled || rec.State == "expired" || rec.State == "deleted" || rec.Delivery.Mode != "webhook" {
		m.mu.Unlock()
		return 0
	}
	sub := *rec
	m.mu.Unlock()
	if sub.AcknowledgedCursor == "" {
		start := events.EncodeCursor(meta, meta.HeadSeq, events.FilterHash(sub.Filter, sub.Workspace, sub.Environment))
		m.mu.Lock()
		if cur := m.subs[id]; cur != nil && cur.AcknowledgedCursor == "" {
			cur.AcknowledgedCursor = start
			_ = m.persistSubscriptionLocked(cur)
		}
		m.mu.Unlock()
		return 0
	}
	claims, err := events.DecodeCursor(sub.AcknowledgedCursor, meta)
	if err != nil {
		m.mu.Lock()
		if cur := m.subs[id]; cur != nil {
			d.markSubscriptionExpired(m, cur, "cursor_invalid", now)
		}
		m.mu.Unlock()
		return 0
	}
	if len(all) > 0 && claims.Seq < oldest-1 {
		m.mu.Lock()
		if cur := m.subs[id]; cur != nil {
			d.markSubscriptionExpired(m, cur, "cursor_expired", now)
		}
		m.mu.Unlock()
		return 0
	}
	cursorSeq := claims.Seq
	newCursorSeq := cursorSeq
	var batchKeys []string
	var batchEvents []events.Envelope
	batchSize := sub.Delivery.BatchSize
	if batchSize < 1 {
		batchSize = 100
	}
	// Scan forward in sequence order.
	for _, ev := range all {
		if ev.Seq <= cursorSeq {
			continue
		}
		if !events.EventFilterMatches(sub.Filter, sub.Workspace, sub.Environment, ev) {
			if len(batchEvents) == 0 {
				newCursorSeq = ev.Seq
			}
			continue
		}
		key := eventDeliveryKey(id, ev.ID)
		m.mu.Lock()
		del := m.deliveries[key]
		if del == nil {
			nowS := now.Format(time.RFC3339Nano)
			del = &eventDeliveryRecord{
				EventDelivery: client.EventDelivery{
					SchemaVersion:  events.SchemaVersion,
					SubscriptionID: id,
					EventID:        ev.ID,
					Seq:            ev.Seq,
					Attempt:        0,
					State:          "pending",
					IdempotencyKey: id + ":" + ev.ID,
					NextAttemptAt:  nowS,
					CreatedAt:      nowS,
					UpdatedAt:      nowS,
				},
				MaxAttempts: sub.Retry.MaxAttempts,
			}
			m.deliveries[key] = del
			if perr := m.persistDeliveryLocked(del); perr != nil {
				delete(m.deliveries, key)
				m.mu.Unlock()
				log.Printf("events delivery: persist pending record: %v", perr)
				break
			}
		}
		state := del.State
		nextAt := del.NextAttemptAt
		leaseExpires := del.LeaseExpiresAt
		processed := m.processing[key]
		m.mu.Unlock()

		switch state {
		case "delivered", "dead", "skipped":
			if len(batchEvents) == 0 {
				newCursorSeq = ev.Seq
			}
			continue
		case "delivering":
			expired := true
			if leaseExpires != "" {
				if t, terr := time.Parse(time.RFC3339Nano, leaseExpires); terr == nil && t.After(now) {
					expired = false
				}
			}
			if !expired || processed {
				goto sendBatch
			}
			// Lease expired: reclaim to pending.
			m.mu.Lock()
			if cur := m.deliveries[key]; cur != nil && cur.State == "delivering" {
				cur.State = "pending"
				cur.LeaseOwner = ""
				cur.LeaseExpiresAt = ""
				cur.UpdatedAt = now.Format(time.RFC3339Nano)
				_ = m.persistDeliveryLocked(cur)
			}
			m.mu.Unlock()
			fallthrough
		case "pending":
			if processed {
				if sub.Delivery.Ordering == "unordered" {
					continue
				}
				goto sendBatch
			}
			if nextAt != "" {
				if t, terr := time.Parse(time.RFC3339Nano, nextAt); terr == nil && t.After(now) {
					if sub.Delivery.Ordering == "unordered" {
						// Unordered subscriptions do not block later events
						// behind a retrying event; the pending record is
						// retried once due, including via the retry pass if
						// the cursor advances past it.
						continue
					}
					goto sendBatch
				}
			}
			batchKeys = append(batchKeys, key)
			batchEvents = append(batchEvents, ev)
			if len(batchEvents) >= batchSize {
				goto sendBatch
			}
		default:
			if len(batchEvents) == 0 {
				newCursorSeq = ev.Seq
			}
		}
	}
sendBatch:
	if newCursorSeq > cursorSeq {
		m.mu.Lock()
		if cur := m.subs[id]; cur != nil {
			cur.AcknowledgedCursor = events.EncodeCursor(meta, newCursorSeq, events.FilterHash(cur.Filter, cur.Workspace, cur.Environment))
			cur.UpdatedAt = now.Format(time.RFC3339Nano)
			_ = m.persistSubscriptionLocked(cur)
		}
		m.mu.Unlock()
	}
	if len(batchKeys) == 0 {
		return 0
	}
	return d.attemptEventDeliveryBatch(m, id, batchKeys, byID, meta, now)
}

func (d *daemon) dispatchRetriedDeliveries(m *eventSubscriptionManager, meta events.Meta, byID map[string]events.Envelope, now time.Time) int {
	type pendingItem struct {
		key string
	}
	var items []pendingItem
	m.mu.Lock()
	for key, del := range m.deliveries {
		if del.State != "pending" || m.processing[key] {
			continue
		}
		rec := m.subs[del.SubscriptionID]
		if rec == nil || !rec.Enabled || rec.State == "expired" || rec.State == "deleted" || rec.Delivery.Mode != "webhook" {
			continue
		}
		// Only records behind the cursor need the retry pass; records ahead
		// are handled by the normal ordered scan.
		if rec.AcknowledgedCursor != "" {
			if claims, err := events.DecodeCursor(rec.AcknowledgedCursor, meta); err == nil && del.Seq > claims.Seq {
				continue
			}
		}
		if del.NextAttemptAt != "" {
			if t, terr := time.Parse(time.RFC3339Nano, del.NextAttemptAt); terr == nil && t.After(now) {
				continue
			}
		}
		items = append(items, pendingItem{key: key})
	}
	m.mu.Unlock()
	sort.Slice(items, func(i, j int) bool { return items[i].key < items[j].key })
	attempted := 0
	for _, it := range items {
		m.mu.Lock()
		del := m.deliveries[it.key]
		if del == nil || del.State != "pending" || m.processing[it.key] {
			m.mu.Unlock()
			continue
		}
		ev, ok := byID[del.EventID]
		sub := m.subs[del.SubscriptionID]
		if sub == nil || !ok {
			m.mu.Unlock()
			continue
		}
		if !events.EventFilterMatches(sub.Filter, sub.Workspace, sub.Environment, ev) {
			m.mu.Unlock()
			continue
		}
		subCopy := *sub
		m.mu.Unlock()
		attempted += d.attemptEventDeliveryBatch(m, subCopy.ID, []string{it.key}, byID, meta, now)
	}
	return attempted
}

func (d *daemon) attemptEventDeliveryBatch(m *eventSubscriptionManager, subID string, keys []string, byID map[string]events.Envelope, meta events.Meta, now time.Time) int {
	m.mu.Lock()
	sub := m.subs[subID]
	if sub == nil || !sub.Enabled || sub.Delivery.Mode != "webhook" || sub.State == "expired" || sub.State == "deleted" {
		m.mu.Unlock()
		return 0
	}
	subCopy := *sub
	claimToken := fmt.Sprintf("%s-%d", m.leaseOwner, now.UnixNano())
	records := make([]*eventDeliveryRecord, 0, len(keys))
	for _, key := range keys {
		del := m.deliveries[key]
		if del == nil || del.State != "pending" || m.processing[key] {
			continue
		}
		m.processing[key] = true
		del.State = "delivering"
		del.Attempt++
		del.LeaseOwner = claimToken
		del.LeaseExpiresAt = now.Add(eventDeliveryLease).Format(time.RFC3339Nano)
		del.UpdatedAt = now.Format(time.RFC3339Nano)
		if err := m.persistDeliveryLocked(del); err != nil {
			del.State = "pending"
			del.Attempt--
			del.LeaseOwner = ""
			del.LeaseExpiresAt = ""
			delete(m.processing, key)
			log.Printf("events delivery: persist claim: %v", err)
			continue
		}
		records = append(records, del)
	}
	m.mu.Unlock()
	if len(records) == 0 {
		return 0
	}

	batchEvents := make([]events.Envelope, 0, len(records))
	batchKeys := make([]string, 0, len(records))
	maxSeq := int64(0)
	for _, rec := range records {
		ev := byID[rec.EventID]
		batchEvents = append(batchEvents, ev)
		batchKeys = append(batchKeys, eventDeliveryKey(rec.SubscriptionID, rec.EventID))
		if rec.Seq > maxSeq {
			maxSeq = rec.Seq
		}
	}
	// Deterministic batch idempotency key for a single event keeps the
	// per-event key; multi-event batches hash the ordered event ids.
	deliveryKey := records[0].IdempotencyKey
	singleEventID := ""
	if len(records) == 1 {
		singleEventID = records[0].EventID
	} else {
		deliveryKey = records[0].SubscriptionID + ":" + strconv.FormatInt(records[0].Seq, 10) + "-" + strconv.FormatInt(maxSeq, 10)
	}
	batch := eventWebhookBatch{
		SchemaVersion:  events.SchemaVersion,
		SubscriptionID: subID,
		IdempotencyKey: deliveryKey,
		Events:         batchEvents,
	}
	status, _, retryAfter, sendErr := d.sendEventWebhook(&subCopy, batch, deliveryKey, singleEventID, now)

	m.mu.Lock()
	defer m.mu.Unlock()
	if sendErr != nil {
		secrets := d.eventWebhookSecrets(subCopy.Delivery.SecretRef, "", subCopy.Delivery.URL)
		lastErr := events.RedactText(sendErr.Error(), secrets)
		if len(lastErr) > 1024 {
			lastErr = lastErr[:1024]
		}
		retryable := eventStatusRetryable(status, nil, subCopy.Retry.RetryOnStatus)
		for i, key := range keys {
			del := m.deliveries[key]
			if del == nil {
				delete(m.processing, key)
				continue
			}
			// Fenced claim check: only the current lease owner may record
			// an outcome.
			if del.LeaseOwner != claimToken || del.State != "delivering" {
				delete(m.processing, key)
				continue
			}
			del.LastStatus = status
			del.LastError = lastErr
			del.UpdatedAt = now.Format(time.RFC3339Nano)
			del.LeaseOwner = ""
			del.LeaseExpiresAt = ""
			maxAttempts := del.MaxAttempts
			if maxAttempts <= 0 {
				maxAttempts = subCopy.Retry.MaxAttempts
			}
			if retryable && del.Attempt < maxAttempts {
				del.State = "pending"
				delay := eventRetryBackoff(&subCopy, del.Attempt)
				if retryAfter > 0 {
					maxBack, perr := time.ParseDuration(subCopy.Retry.MaxBackoff)
					if perr != nil || maxBack <= 0 {
						maxBack = 5 * time.Minute
					}
					if retryAfter > maxBack {
						retryAfter = maxBack
					}
					delay = retryAfter
				}
				del.NextAttemptAt = now.Add(delay).Format(time.RFC3339Nano)
			} else {
				del.State = "dead"
				del.NextAttemptAt = ""
				d.emitDeliveryDeadEvent(subCopy.ID, del)
				// Dead-lettering advances the ordered cursor past the event.
				advanceEventSubscriptionCursorLocked(m, subID, meta, maxSeq, now)
			}
			if err := m.persistDeliveryLocked(del); err != nil {
				log.Printf("events delivery: persist outcome: %v", err)
			}
			delete(m.processing, key)
			_ = i
		}
		return len(records)
	}

	for _, key := range batchKeys {
		del := m.deliveries[key]
		if del == nil {
			delete(m.processing, key)
			continue
		}
		if del.LeaseOwner != claimToken || del.State != "delivering" {
			delete(m.processing, key)
			continue
		}
		del.State = "delivered"
		del.LastStatus = status
		del.LastError = ""
		del.NextAttemptAt = ""
		del.LeaseOwner = ""
		del.LeaseExpiresAt = ""
		del.DeliveredAt = now.Format(time.RFC3339Nano)
		del.UpdatedAt = now.Format(time.RFC3339Nano)
		if err := m.persistDeliveryLocked(del); err != nil {
			log.Printf("events delivery: persist delivered: %v", err)
		}
		delete(m.processing, key)
	}
	advanceEventSubscriptionCursorLocked(m, subID, meta, maxSeq, now)
	return len(records)
}

// advanceEventSubscriptionCursorLocked advances the subscription cursor only
// when targetSeq is strictly ahead of the durable cursor (monotonic).
func advanceEventSubscriptionCursorLocked(m *eventSubscriptionManager, subID string, meta events.Meta, targetSeq int64, now time.Time) {
	if targetSeq <= 0 {
		return
	}
	cur := m.subs[subID]
	if cur == nil {
		return
	}
	if cur.AcknowledgedCursor != "" {
		if claims, err := events.DecodeCursor(cur.AcknowledgedCursor, meta); err == nil && claims.Seq >= targetSeq {
			return
		}
	}
	cur.AcknowledgedCursor = events.EncodeCursor(meta, targetSeq, events.FilterHash(cur.Filter, cur.Workspace, cur.Environment))
	cur.UpdatedAt = now.Format(time.RFC3339Nano)
	_ = m.persistSubscriptionLocked(cur)
}

func (d *daemon) emitDeliveryDeadEvent(subID string, del *eventDeliveryRecord) {
	if d == nil || d.state == "" || del == nil {
		return
	}
	data := map[string]any{
		"subscriptionId": subID,
		"eventId":        del.EventID,
		"seq":            del.Seq,
		"attempts":       del.Attempt,
	}
	if del.LastStatus != 0 {
		data["lastStatus"] = del.LastStatus
	}
	if del.LastError != "" {
		data["lastError"] = del.LastError
	}
	d.emitEventBestEffort(events.Emission{
		Type:           "event.delivery.dead",
		OccurredAt:     time.Now().UTC(),
		Subject:        events.Subject{Kind: "event", ID: subID},
		Data:           data,
		IdempotencyKey: "delivery:" + subID + ":" + del.EventID + ":dead",
	})
}

func (d *daemon) retryEventDelivery(subID, eventID string, maxAttempts int) (client.EventDelivery, error) {
	if maxAttempts == 0 {
		maxAttempts = 0
	} else if maxAttempts < 1 || maxAttempts > 20 {
		return client.EventDelivery{}, fmt.Errorf("maxAttempts must be 1..20")
	}
	m, err := d.eventSubscriptionManager()
	if err != nil || m == nil {
		return client.EventDelivery{}, err
	}
	key := eventDeliveryKey(subID, eventID)
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.subs[subID] == nil {
		return client.EventDelivery{}, errNotFound
	}
	del := m.deliveries[key]
	if del == nil {
		return client.EventDelivery{}, errNotFound
	}
	if del.State != "dead" {
		return client.EventDelivery{}, &apiStatusError{status: 409, code: "invalid_delivery_state", msg: fmt.Sprintf("delivery %s is %s; only dead deliveries can be retried", eventID, del.State)}
	}
	now := m.clock().Format(time.RFC3339Nano)
	del.State = "pending"
	del.Attempt = 0
	if maxAttempts > 0 {
		del.MaxAttempts = maxAttempts
	}
	del.NextAttemptAt = now
	del.LastError = ""
	del.LastStatus = 0
	del.LeaseOwner = ""
	del.LeaseExpiresAt = ""
	del.DeliveredAt = ""
	del.UpdatedAt = now
	if err := m.persistDeliveryLocked(del); err != nil {
		return client.EventDelivery{}, err
	}
	return del.EventDelivery, nil
}

func (d *daemon) startEventDispatcher() {
	if d.state == "" {
		return
	}
	rt := d.runtime()
	rt.eventSubInitMu.Lock()
	if rt.eventSubStarted {
		rt.eventSubInitMu.Unlock()
		return
	}
	rt.eventSubStarted = true
	rt.eventSubInitMu.Unlock()
	go guard(func() {
		ticker := time.NewTicker(500 * time.Millisecond)
		defer ticker.Stop()
		for now := range ticker.C {
			d.dispatchEventDeliveriesDue(now)
		}
	})
}

// eventStreamHeartbeat is the SSE keepalive interval.
const eventStreamHeartbeat = 15 * time.Second
