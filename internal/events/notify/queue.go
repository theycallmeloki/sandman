package notify

import (
	"fmt"
	"log"
	"maps"
	"sort"
	"strings"
	"time"

	"sandman/client"
	"sandman/internal/events/delivery"
)

func matches(patterns []string, eventType string) bool {
	if len(patterns) == 0 {
		return true
	}
	for _, raw := range patterns {
		p := strings.TrimSpace(raw)
		switch {
		case p == "":
			continue
		case p == "*":
			return true
		case strings.HasSuffix(p, ".*"):
			if strings.HasPrefix(eventType, strings.TrimSuffix(p, "*")) {
				return true
			}
		case p == eventType:
			return true
		}
	}
	return false
}

func (m *Manager) Enqueue(ev client.NotificationEvent) (int, error) {
	if ev.Type == "" {
		return 0, fmt.Errorf("notification event type is required")
	}
	// Resolve outside the lock, then commit only against the configuration
	// whose secrets were used to redact the event.
	for {
		m.mu.Lock()
		cfg, version := m.cfg, m.configVersion
		m.mu.Unlock()
		if !cfg.Enabled || len(cfg.Integrations) == 0 {
			return 0, nil
		}
		secrets := secretValues(m.resolve, cfg)
		ev = sanitize(ev, secrets)
		m.mu.Lock()
		if m.configVersion == version {
			break
		}
		m.mu.Unlock()
	}
	defer m.mu.Unlock()
	cfg := m.cfg
	now := m.clock().UTC()
	if ev.Timestamp == "" {
		ev.Timestamp = now.Format(time.RFC3339Nano)
	}
	if ev.ID == "" {
		ev.ID = fmt.Sprintf("%s:%d", ev.Type, now.UnixNano())
	}
	var previous map[string]*deliveryRecord
	added := 0
	nowS := now.Format(time.RFC3339Nano)
	for _, integ := range cfg.Integrations {
		if !integ.Enabled || !matches(integ.Events, ev.Type) {
			continue
		}
		id := ev.ID + "|" + integ.ID
		if _, exists := m.deliveries[id]; exists {
			continue
		}
		if added == 0 {
			// Stage both inserts and retention pruning so a failed save remains retryable.
			previous = m.deliveries
			m.deliveries = maps.Clone(previous)
		}
		m.deliveries[id] = &deliveryRecord{
			NotificationDelivery: client.NotificationDelivery{
				ID: id, EventID: ev.ID, EventType: ev.Type,
				IntegrationID: integ.ID, IntegrationType: integ.Type,
				Status: "pending", Attempts: 0, MaxAttempts: cfg.MaxAttempts,
				NextAttemptAt: nowS, CreatedAt: nowS, UpdatedAt: nowS,
			},
			Event: ev,
		}
		added++
	}
	if added > 0 {
		m.pruneDeliveriesLocked()
		if err := m.persistStateLocked(); err != nil {
			m.deliveries = previous
			return 0, err
		}
	}
	return added, nil
}

func (m *Manager) pruneDeliveriesLocked() {
	if len(m.deliveries) <= maxRetained {
		return
	}
	type item struct {
		id, created string
	}
	items := make([]item, 0, len(m.deliveries))
	for id, rec := range m.deliveries {
		if rec.Status == "delivered" || rec.Status == "dead" {
			items = append(items, item{id: id, created: rec.CreatedAt})
		}
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].created != items[j].created {
			return items[i].created < items[j].created
		}
		return items[i].id < items[j].id
	})
	excess := len(m.deliveries) - maxRetained
	for _, it := range items {
		if excess <= 0 {
			break
		}
		delete(m.deliveries, it.id)
		excess--
	}
}

func (m *Manager) ProcessDue(now time.Time) int {
	m.mu.Lock()
	ids := make([]string, 0)
	for id, rec := range m.deliveries {
		if rec.Status != "pending" || m.processing[id] {
			continue
		}
		due := true
		if rec.NextAttemptAt != "" {
			if t, err := time.Parse(time.RFC3339Nano, rec.NextAttemptAt); err == nil && t.After(now) {
				due = false
			}
		}
		if !due {
			continue
		}
		m.processing[id] = true
		ids = append(ids, id)
	}
	m.mu.Unlock()
	sort.Strings(ids)
	attempted := 0
	for _, id := range ids {
		m.attemptDelivery(id, now)
		attempted++
	}
	return attempted
}

func (m *Manager) attemptDelivery(id string, now time.Time) {
	m.mu.Lock()
	rec := m.deliveries[id]
	if rec == nil || rec.Status != "pending" {
		delete(m.processing, id)
		m.mu.Unlock()
		return
	}
	cfg := m.cfg
	var integ *client.NotificationIntegration
	for i := range cfg.Integrations {
		if cfg.Integrations[i].ID == rec.IntegrationID {
			cp := cfg.Integrations[i]
			integ = &cp
			break
		}
	}
	ev := rec.Event
	m.mu.Unlock()

	var statusCode int
	var attemptErr error
	secrets := secretValues(m.resolve, cfg)
	if integ == nil || !integ.Enabled {
		attemptErr = fmt.Errorf("integration %q is removed or disabled", rec.IntegrationID)
	} else {
		password := ""
		if integ.SecretRef != "" {
			pw, serr := m.resolve(integ.SecretRef)
			if serr != nil {
				attemptErr = serr
			} else {
				password = pw
				secrets = append(secrets, pw)
				sort.Slice(secrets, func(i, j int) bool { return len(secrets[i]) > len(secrets[j]) })
				// Never persist a secret-bearing event: re-sanitize with the
				// resolved value before any delivery attempt.
				ev = sanitize(ev, secrets)
				statusCode, attemptErr = m.deliverOne(*integ, ev, password, secrets)
			}
		} else {
			statusCode, attemptErr = m.deliverOne(*integ, ev, "", secrets)
		}
		if attemptErr != nil {
			attemptErr = fmt.Errorf("%s", redactText(attemptErr.Error(), secrets))
		}
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.processing, id)
	rec = m.deliveries[id]
	if rec == nil {
		return
	}
	rec.Event = ev
	rec.Attempts++
	rec.LastAttemptAt = now.UTC().Format(time.RFC3339Nano)
	rec.UpdatedAt = rec.LastAttemptAt
	rec.LastStatusCode = statusCode
	if attemptErr == nil {
		rec.Status = "delivered"
		rec.DeliveredAt = rec.LastAttemptAt
		rec.NextAttemptAt = ""
		rec.LastError = ""
	} else {
		rec.LastError = redactText(attemptErr.Error(), secrets)
		if rec.Attempts >= rec.MaxAttempts {
			rec.Status = "dead"
			rec.NextAttemptAt = ""
		} else {
			rec.Status = "pending"
			rec.NextAttemptAt = now.UTC().Add(delivery.Backoff(cfg.RetryBaseDelay, cfg.RetryMaxDelay, rec.Attempts)).Format(time.RFC3339Nano)
		}
	}
	if err := m.persistStateLocked(); err != nil {
		// The delivery outcome is retained in memory; a later state write
		// will persist it. Log only the persistence error (no payload).
		log.Printf("notifications: persist delivery state: %v", err)
	}
}
