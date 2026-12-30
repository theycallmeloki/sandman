package main

// The daemon coordinates subscription requests, log snapshots and lifecycle
// events. Persistence and replay live in internal/events/delivery.

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"sandman/client"
	"sandman/internal/events"
	"sandman/internal/events/delivery"
	"sandman/internal/events/payload"
	"sandman/internal/stateinventory"
)

type eventSubscriptionManager struct {
	*delivery.Store
	now func() time.Time
}

func (d *daemon) eventSubscriptionManager() (*eventSubscriptionManager, error) {
	if d.state == "" {
		return nil, nil
	}
	rt := d.runtime()
	rt.eventSubInitMu.Lock()
	defer rt.eventSubInitMu.Unlock()
	if rt.eventSubMgr != nil {
		return rt.eventSubMgr, nil
	}

	store, err := delivery.Open(filepath.Join(d.state, stateinventory.RootEvents))
	if err != nil {
		return nil, err
	}
	m := &eventSubscriptionManager{Store: store}
	rt.eventSubMgr = m
	return m, nil
}

func (m *eventSubscriptionManager) clock() time.Time {
	if m.now != nil {
		return m.now().UTC()
	}
	return time.Now().UTC()
}

func (d *daemon) eventSubscriptionResponse(rec *delivery.Subscription, m *eventSubscriptionManager) client.EventSubscription {
	out := rec.Response()
	if out.State == "expired" && d != nil && d.state != "" {
		if l, err := d.eventLog(); err == nil && l != nil {
			if meta, all, merr := l.Snapshot(); merr == nil {
				ret := events.RetentionState(meta, all)
				if len(all) > 0 {
					out.OldestAvailableSeq = ret.OldestSeq
				}
				out.OldestAvailableCursor = events.EncodeCursor(meta, ret.OldestSeq-1, "")
			}
		}
	}

	counts := m.Counts(rec.ID)
	out.DeliveryCounts = &counts
	return out
}

// refreshSubscriptionExpiry marks subscriptions whose cursor fell behind the
// retained floor as expired with explicit metadata (never silently reset).
func (d *daemon) refreshSubscriptionExpiry(m *eventSubscriptionManager) {
	l, err := d.eventLog()
	if err != nil || l == nil {
		return
	}
	meta, all, err := l.Snapshot()
	if err != nil {
		return
	}
	if len(all) == 0 {
		return
	}
	m.Mu.Lock()
	expired := m.ExpireBefore(meta, all[0].Seq, m.clock())
	m.Mu.Unlock()
	for _, rec := range expired {
		d.emitEventBestEffort(payload.SubscriptionState(rec, "event.subscription.expired", "cursor expired"))
	}
}

// ---- subscription CRUD ----

func (d *daemon) createEventSubscription(sub client.EventSubscription, preserve map[string]bool, idempotencyKey string) (client.EventSubscription, error) {
	if strings.TrimSpace(idempotencyKey) == "" {
		idempotencyKey = strings.TrimSpace(sub.IdempotencyKey)
	}
	if !preserve["enabled"] {
		sub.Enabled = true
	}
	if err := delivery.Normalize(&sub, nil, nil); err != nil {
		return client.EventSubscription{}, err
	}
	m, err := d.eventSubscriptionManager()
	if err != nil || m == nil {
		if err != nil {
			return client.EventSubscription{}, err
		}
		return client.EventSubscription{}, fmt.Errorf("event subscriptions require a state directory")
	}
	fingerprint := delivery.Fingerprint(sub)
	m.Mu.Lock()
	defer m.Mu.Unlock()
	if idempotencyKey != "" {
		for _, existing := range m.Subscriptions() {
			if existing.IdempotencyKey == idempotencyKey {
				if existing.RequestFingerprint != fingerprint {
					return client.EventSubscription{}, &apiStatusError{status: 409, code: "idempotency_conflict", msg: "idempotency key was already used with a different subscription definition"}
				}
				return d.eventSubscriptionResponse(existing, m), nil
			}
		}
	}
	// Validate initial cursor before creating state.
	l, err := d.eventLog()
	if err != nil || l == nil {
		return client.EventSubscription{}, fmt.Errorf("event log unavailable")
	}
	meta, all, err := l.Snapshot()
	if err != nil {
		return client.EventSubscription{}, err
	}
	ackCursor, err := events.SubscriptionCursor(meta, all, sub.From, sub.Cursor)
	if err != nil {
		return client.EventSubscription{}, err
	}
	now := m.clock().Format(time.RFC3339Nano)
	id := m.UniqueID(delivery.NewID(sub.Name))
	rp := true
	if sub.RetentionProtect != nil {
		rp = *sub.RetentionProtect
	}
	rec := &delivery.Subscription{
		SchemaVersion:      events.SchemaVersion,
		ID:                 id,
		Name:               sub.Name,
		Description:        sub.Description,
		Enabled:            sub.Enabled,
		Workspace:          sub.Workspace,
		Environment:        sub.Environment,
		Filter:             sub.Filter,
		Delivery:           sub.Delivery,
		Retry:              sub.Retry,
		RetentionProtect:   rp,
		AcknowledgedCursor: ackCursor,
		State:              "active",
		IdempotencyKey:     idempotencyKey,
		RequestFingerprint: fingerprint,
		CreatedAt:          now,
		UpdatedAt:          now,
	}
	// Emit created before capturing a head cursor so a new tail subscription
	// does not immediately receive its own creation event.
	d.emitEventBestEffort(payload.SubscriptionState(rec, "event.subscription.created", ""))
	if (strings.TrimSpace(sub.From) == "" || strings.TrimSpace(sub.From) == "head") &&
		strings.TrimSpace(sub.Cursor) == "" {
		if meta, merr := l.Meta(); merr == nil {
			rec.AcknowledgedCursor = events.EncodeCursor(meta, meta.HeadSeq, "")
		}
	}
	if err := m.SaveSubscription(rec); err != nil {
		return client.EventSubscription{}, err
	}
	return d.eventSubscriptionResponse(rec, m), nil
}

func (d *daemon) listEventSubscriptions() (client.EventSubscriptionList, error) {
	m, err := d.eventSubscriptionManager()
	if err != nil || m == nil {
		return client.EventSubscriptionList{SchemaVersion: events.SchemaVersion}, err
	}
	d.refreshSubscriptionExpiry(m)
	m.Mu.Lock()
	defer m.Mu.Unlock()
	ids := make([]string, 0, m.SubscriptionCount())
	for id := range m.Subscriptions() {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	out := client.EventSubscriptionList{SchemaVersion: events.SchemaVersion, Subscriptions: []client.EventSubscription{}}
	for _, id := range ids {
		out.Subscriptions = append(out.Subscriptions, d.eventSubscriptionResponse(m.Subscription(id), m))
	}
	return out, nil
}

func (d *daemon) getEventSubscription(id string) (client.EventSubscription, error) {
	m, err := d.eventSubscriptionManager()
	if err != nil || m == nil {
		return client.EventSubscription{}, err
	}
	d.refreshSubscriptionExpiry(m)
	m.Mu.Lock()
	defer m.Mu.Unlock()
	rec := m.Subscription(id)
	if rec == nil {
		return client.EventSubscription{}, errNotFound
	}
	return d.eventSubscriptionResponse(rec, m), nil
}

func (d *daemon) updateEventSubscription(id string, sub client.EventSubscription, preserve map[string]bool) (client.EventSubscription, error) {
	m, err := d.eventSubscriptionManager()
	if err != nil || m == nil {
		return client.EventSubscription{}, err
	}
	var logMeta events.Meta
	if l, lerr := d.eventLog(); lerr == nil && l != nil {
		if meta, merr := l.Meta(); merr == nil {
			logMeta = meta
		}
	}
	m.Mu.Lock()
	defer m.Mu.Unlock()
	rec := m.Subscription(id)
	if rec == nil {
		return client.EventSubscription{}, errNotFound
	}
	if err := m.Update(rec, sub, preserve, logMeta, m.clock()); err != nil {
		return client.EventSubscription{}, err
	}
	return d.eventSubscriptionResponse(rec, m), nil
}

func (d *daemon) deleteEventSubscription(id string) (client.EventSubscription, error) {
	m, err := d.eventSubscriptionManager()
	if err != nil || m == nil {
		return client.EventSubscription{}, err
	}
	m.Mu.Lock()
	defer m.Mu.Unlock()
	rec := m.Subscription(id)
	if rec == nil {
		return client.EventSubscription{}, errNotFound
	}
	now := m.clock().Format(time.RFC3339Nano)
	for _, del := range m.Records() {
		if del.SubscriptionID != id {
			continue
		}
		if del.State == "pending" || del.State == "delivering" {
			del.State = "skipped"
			del.LastError = "subscription deleted"
			del.NextAttemptAt = ""
			del.UpdatedAt = now
			_ = m.SaveRecord(del)
		}
	}
	if err := m.RemoveSubscription(id); err != nil {
		return client.EventSubscription{}, err
	}

	rec.State = "deleted"
	rec.Reason = "deleted"
	out := d.eventSubscriptionResponse(rec, m)
	d.emitEventBestEffort(payload.SubscriptionState(rec, "event.subscription.deleted", "subscription deleted"))
	return out, nil
}

func (d *daemon) ackEventSubscription(id, cursor string) (client.EventSubscription, error) {
	cursor = strings.TrimSpace(cursor)
	if cursor == "" {
		return client.EventSubscription{}, fmt.Errorf("cursor is required")
	}
	l, err := d.eventLog()
	if err != nil || l == nil {
		return client.EventSubscription{}, fmt.Errorf("event log unavailable")
	}
	meta, all, err := l.Snapshot()
	if err != nil {
		return client.EventSubscription{}, err
	}

	claims, err := events.Acknowledgement(meta, all, cursor)
	if err != nil {
		return client.EventSubscription{}, err
	}
	m, err := d.eventSubscriptionManager()
	if err != nil || m == nil {
		return client.EventSubscription{}, err
	}
	m.Mu.Lock()
	defer m.Mu.Unlock()
	rec := m.Subscription(id)
	if rec == nil {
		return client.EventSubscription{}, errNotFound
	}

	if err := m.Acknowledge(rec, meta, claims, m.clock()); err != nil {
		return client.EventSubscription{}, err
	}
	return d.eventSubscriptionResponse(rec, m), nil
}

func (d *daemon) replayEventSubscription(id string, req client.EventReplayRequest) (client.EventSubscription, error) {
	l, err := d.eventLog()
	if err != nil || l == nil {
		return client.EventSubscription{}, fmt.Errorf("event log unavailable")
	}
	meta, all, err := l.Snapshot()
	if err != nil {
		return client.EventSubscription{}, err
	}

	targetSeq, err := events.ReplayPosition(meta, all, req)
	if err != nil {
		return client.EventSubscription{}, err
	}
	m, err := d.eventSubscriptionManager()
	if err != nil || m == nil {
		return client.EventSubscription{}, err
	}
	m.Mu.Lock()
	defer m.Mu.Unlock()
	rec := m.Subscription(id)
	if rec == nil {
		return client.EventSubscription{}, errNotFound
	}
	currentCursor := rec.AcknowledgedCursor
	expected := strings.TrimSpace(req.ExpectedCursor)
	if expected == "" {
		expected = strings.TrimSpace(req.ExpectedCurrentCursor)
	}
	if expected != "" && expected != currentCursor {
		return client.EventSubscription{}, &apiStatusError{status: 409, code: "stale_cursor", msg: "expectedCursor does not match the subscription's current cursor"}
	}

	if err := m.Replay(rec, meta, all, targetSeq, req, m.clock()); err != nil {
		return client.EventSubscription{}, err
	}
	return d.eventSubscriptionResponse(rec, m), nil
}

// listEventDeliveries returns bounded delivery history for one subscription.
func (d *daemon) listEventDeliveries(id string, limit int) (client.EventDeliveryList, error) {
	if limit <= 0 {
		limit = 100
	}
	if limit > 1000 {
		return client.EventDeliveryList{}, fmt.Errorf("limit must be 1..1000")
	}
	m, err := d.eventSubscriptionManager()
	if err != nil || m == nil {
		return client.EventDeliveryList{}, err
	}
	m.Mu.Lock()
	defer m.Mu.Unlock()

	out, ok := m.History(id, limit)
	if !ok {
		return client.EventDeliveryList{}, errNotFound
	}
	return out, nil
}

func (d *daemon) eventLogInfo() (client.EventLogInfo, error) {
	l, err := d.eventLog()
	if err != nil || l == nil {
		return client.EventLogInfo{}, fmt.Errorf("event log unavailable")
	}
	meta, all, err := l.Snapshot()
	if err != nil {
		return client.EventLogInfo{}, err
	}
	ret := events.RetentionState(meta, all)
	info := client.EventLogInfo{
		SchemaVersion:    events.SchemaVersion,
		LogID:            meta.LogID,
		Epoch:            meta.Epoch,
		HeadSeq:          meta.HeadSeq,
		OldestSeq:        ret.OldestSeq,
		OldestRecordedAt: ret.OldestRecordedAt,
		RetentionPolicy: client.EventRetentionPolicy{
			MaxAge:            "168h",
			MaxBytes:          1 << 30,
			MaxEvents:         0,
			ProtectUnacked:    true,
			MaxProtectedAge:   "24h",
			DeliveryRetention: "168h",
		},
	}
	if entries, rerr := os.ReadDir(filepath.Join(l.Dir(), "segments")); rerr == nil {
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(e.Name(), ".jsonl") {
				continue
			}
			info.SegmentCount++
			if st, serr := e.Info(); serr == nil {
				info.LogBytes += st.Size()
			}
		}
	}
	m, merr := d.eventSubscriptionManager()
	if merr == nil && m != nil {
		m.Mu.Lock()
		info.SubscriptionCount = m.SubscriptionCount()
		for _, sub := range m.Subscriptions() {
			if sub.State == "expired" {
				info.ExpiredSubscriptions++
			}
		}

		info.DeliveryCounts = m.Counts("")
		m.Mu.Unlock()
	}
	return info, nil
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

	meta, all, err := l.Snapshot()
	if err != nil {
		return 0
	}

	dispatcher := delivery.Dispatcher{
		Store:   m.Store,
		Webhook: delivery.Webhook{Resolve: d.deliverySecret, Secrets: d.eventSecretValues},
		Dead:    func(id string, del *delivery.Record) { d.emitEventBestEffort(payload.DeliveryDead(id, del)) },
		Expired: func(sub *delivery.Subscription, reason string) {
			d.emitEventBestEffort(payload.SubscriptionState(sub, "event.subscription.expired", reason))
		},
	}
	return dispatcher.Dispatch(meta, all, now)
}

func (d *daemon) retryEventDelivery(subID, eventID string, maxAttempts int) (client.EventDelivery, error) {
	if maxAttempts < 0 || maxAttempts > 20 {
		return client.EventDelivery{}, fmt.Errorf("maxAttempts must be 1..20")
	}
	m, err := d.eventSubscriptionManager()
	if err != nil || m == nil {
		return client.EventDelivery{}, err
	}
	key := delivery.Key(subID, eventID)
	m.Mu.Lock()
	defer m.Mu.Unlock()
	if m.Subscription(subID) == nil {
		return client.EventDelivery{}, errNotFound
	}
	del := m.Record(key)
	if del == nil {
		return client.EventDelivery{}, errNotFound
	}
	if del.State != "dead" {
		return client.EventDelivery{}, &apiStatusError{status: 409, code: "invalid_delivery_state", msg: fmt.Sprintf("delivery %s is %s; only dead deliveries can be retried", eventID, del.State)}
	}

	if err := m.Retry(del, maxAttempts, m.clock()); err != nil {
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
