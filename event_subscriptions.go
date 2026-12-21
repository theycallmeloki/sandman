package main

// Durable event subscriptions, cursors, replay resets, and delivery state
// (ADR 0012 §5). Subscriptions live under <state>/events/subscriptions/<id>.json
// and per-event delivery records under <state>/events/deliveries/<id>.json.
// Cursor encoding, filtering, and bounded page reads live in internal/events;
// webhook claiming/retry/dedup lives in event_delivery.go and the HTTP/SSE
// surface in api_events.go.

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"sandman/client"
	"sandman/internal/events"
	"sandman/internal/stateinventory"
	"sandman/internal/store"
)

const (
	eventSubscriptionDirName   = "subscriptions"
	eventDeliveryDirName       = "deliveries"
	eventDefaultMaxAttempts    = 8
	eventDefaultInitialBack    = "1s"
	eventDefaultMaxBackoff     = "5m"
	eventDefaultTimeout        = "10s"
	eventDefaultBatchSize      = 100
	eventMaxRetainedDeliveries = 5000
)

var (
	eventSecretRefRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
	eventStatusRE    = regexp.MustCompile(`^(5[0-9][0-9]|408|429)$`)
)

type eventReplayAudit struct {
	At         string `json:"at"`
	Actor      string `json:"actor,omitempty"`
	Reason     string `json:"reason,omitempty"`
	FromCursor string `json:"fromCursor,omitempty"`
	ToCursor   string `json:"toCursor,omitempty"`
	FromSeq    int64  `json:"fromSeq,omitempty"`
	ToSeq      int64  `json:"toSeq,omitempty"`
}

type eventSubscriptionRecord struct {
	SchemaVersion      int                        `json:"schemaVersion"`
	ID                 string                     `json:"id"`
	Name               string                     `json:"name,omitempty"`
	Description        string                     `json:"description,omitempty"`
	Enabled            bool                       `json:"enabled"`
	Workspace          string                     `json:"workspace,omitempty"`
	Environment        string                     `json:"environment,omitempty"`
	Filter             client.EventFilter         `json:"filter"`
	Delivery           client.EventDeliveryConfig `json:"delivery"`
	Retry              client.EventRetryPolicy    `json:"retry"`
	RetentionProtect   bool                       `json:"retentionProtect"`
	AcknowledgedCursor string                     `json:"acknowledgedCursor,omitempty"`
	State              string                     `json:"state,omitempty"`
	Reason             string                     `json:"reason,omitempty"`
	IdempotencyKey     string                     `json:"idempotencyKey,omitempty"`
	RequestFingerprint string                     `json:"requestFingerprint,omitempty"`
	CreatedAt          string                     `json:"createdAt"`
	UpdatedAt          string                     `json:"updatedAt"`
	LastReplay         *eventReplayAudit          `json:"lastReplay,omitempty"`
}

type eventDeliveryRecord struct {
	client.EventDelivery
	MaxAttempts int `json:"maxAttempts,omitempty"`
}

type eventSubscriptionManager struct {
	mu                       sync.Mutex
	dir                      string
	subs                     map[string]*eventSubscriptionRecord
	deliveries               map[string]*eventDeliveryRecord
	processing               map[string]bool
	httpClient               *http.Client
	now                      func() time.Time
	leaseOwner               string
	lastDeliveryPersistError error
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
	m := &eventSubscriptionManager{
		dir:        filepath.Join(d.state, stateinventory.RootEvents),
		subs:       map[string]*eventSubscriptionRecord{},
		deliveries: map[string]*eventDeliveryRecord{},
		processing: map[string]bool{},
		httpClient: &http.Client{Timeout: 10 * time.Second},
		leaseOwner: fmt.Sprintf("sandman-%d", os.Getpid()),
	}
	if err := os.MkdirAll(filepath.Join(m.dir, eventSubscriptionDirName), 0o700); err != nil {
		return nil, fmt.Errorf("events subscriptions: %w", err)
	}
	if err := os.MkdirAll(filepath.Join(m.dir, eventDeliveryDirName), 0o700); err != nil {
		return nil, fmt.Errorf("events deliveries: %w", err)
	}
	if entries, err := os.ReadDir(filepath.Join(m.dir, eventSubscriptionDirName)); err == nil {
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") || strings.HasPrefix(e.Name(), ".") {
				continue
			}
			raw, rerr := os.ReadFile(filepath.Join(m.dir, eventSubscriptionDirName, e.Name()))
			if rerr != nil {
				return nil, fmt.Errorf("events subscriptions: %w", rerr)
			}
			var rec eventSubscriptionRecord
			if jerr := json.Unmarshal(raw, &rec); jerr != nil {
				return nil, fmt.Errorf("events subscription %s: %w", e.Name(), jerr)
			}
			if rec.SchemaVersion > events.SchemaVersion {
				return nil, fmt.Errorf("events subscription %s: unsupported schemaVersion %d", e.Name(), rec.SchemaVersion)
			}
			if rec.ID == "" {
				rec.ID = strings.TrimSuffix(e.Name(), ".json")
			}
			if rec.State == "" {
				rec.State = "active"
			}
			m.subs[rec.ID] = &rec
		}
	} else if !os.IsNotExist(err) {
		return nil, fmt.Errorf("events subscriptions: %w", err)
	}
	if entries, err := os.ReadDir(filepath.Join(m.dir, eventDeliveryDirName)); err == nil {
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") || strings.HasPrefix(e.Name(), ".") {
				continue
			}
			raw, rerr := os.ReadFile(filepath.Join(m.dir, eventDeliveryDirName, e.Name()))
			if rerr != nil {
				return nil, fmt.Errorf("events deliveries: %w", rerr)
			}
			var rec eventDeliveryRecord
			if jerr := json.Unmarshal(raw, &rec); jerr != nil {
				return nil, fmt.Errorf("events delivery %s: %w", e.Name(), jerr)
			}
			if rec.SchemaVersion > events.SchemaVersion {
				return nil, fmt.Errorf("events delivery %s: unsupported schemaVersion %d", e.Name(), rec.SchemaVersion)
			}
			key := eventDeliveryKey(rec.SubscriptionID, rec.EventID)
			if key != "" {
				m.deliveries[key] = &rec
			}
		}
	} else if !os.IsNotExist(err) {
		return nil, fmt.Errorf("events deliveries: %w", err)
	}
	rt.eventSubMgr = m
	return m, nil
}

func (m *eventSubscriptionManager) clock() time.Time {
	if m.now != nil {
		return m.now().UTC()
	}
	return time.Now().UTC()
}

func eventDeliveryKey(subID, eventID string) string {
	if subID == "" || eventID == "" {
		return ""
	}
	return subID + "|" + eventID
}

func eventDeliveryFileName(subID, eventID string) string {
	return subID + "__" + eventID + ".json"
}

func (m *eventSubscriptionManager) persistSubscriptionLocked(rec *eventSubscriptionRecord) error {
	path := filepath.Join(m.dir, eventSubscriptionDirName, rec.ID+".json")
	return writeStateJSONAtomic(path, rec)
}

func (m *eventSubscriptionManager) persistDeliveryLocked(rec *eventDeliveryRecord) error {
	path := filepath.Join(m.dir, eventDeliveryDirName, eventDeliveryFileName(rec.SubscriptionID, rec.EventID))
	return writeStateJSONAtomic(path, rec)
}

func (m *eventSubscriptionManager) removeSubscriptionLocked(id string) error {
	err := os.Remove(filepath.Join(m.dir, eventSubscriptionDirName, id+".json"))
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

// ---- validation and normalization ----

func normalizeEventSubscription(sub *client.EventSubscription, retain *eventSubscriptionRecord, preserve map[string]bool) error {
	if sub.SchemaVersion == 0 {
		sub.SchemaVersion = events.SchemaVersion
	}
	if sub.SchemaVersion != events.SchemaVersion {
		return fmt.Errorf("unsupported schemaVersion %d (want %d)", sub.SchemaVersion, events.SchemaVersion)
	}
	if retain != nil {
		if !preserve["name"] {
			sub.Name = retain.Name
		}
		if !preserve["description"] {
			sub.Description = retain.Description
		}
		if !preserve["enabled"] {
			sub.Enabled = retain.Enabled
		}
		if !preserve["workspace"] {
			sub.Workspace = retain.Workspace
		}
		if !preserve["environment"] {
			sub.Environment = retain.Environment
		}
		if !preserve["filter"] {
			sub.Filter = retain.Filter
		}
		if !preserve["delivery"] {
			sub.Delivery = retain.Delivery
		}
		if !preserve["retry"] {
			sub.Retry = retain.Retry
		}
		if !preserve["retentionProtect"] {
			v := retain.RetentionProtect
			sub.RetentionProtect = &v
		}
	}
	if len(sub.Name) > 256 || strings.ContainsAny(sub.Name, "\r\n") {
		return fmt.Errorf("name exceeds 256 characters or contains a newline")
	}
	if len(sub.Description) > 1024 || strings.ContainsAny(sub.Description, "\r\n") {
		return fmt.Errorf("description exceeds 1024 characters or contains a newline")
	}
	if len(sub.Workspace) > 128 || strings.ContainsAny(sub.Workspace, "\r\n") {
		return fmt.Errorf("workspace exceeds 128 characters or contains a newline")
	}
	if len(sub.Environment) > 128 || strings.ContainsAny(sub.Environment, "\r\n") {
		return fmt.Errorf("environment exceeds 128 characters or contains a newline")
	}
	if err := events.ValidateFilter(&sub.Filter); err != nil {
		return errors.New(strings.TrimPrefix(err.Error(), "events: invalid event: "))
	}
	// Delivery.
	sub.Delivery.Mode = strings.ToLower(strings.TrimSpace(sub.Delivery.Mode))
	if sub.Delivery.Mode == "" {
		return fmt.Errorf("delivery.mode is required (webhook, pull, or notification)")
	}
	switch sub.Delivery.Mode {
	case "webhook", "pull", "notification":
	default:
		return fmt.Errorf("delivery.mode must be webhook, pull, or notification")
	}
	if strings.TrimSpace(sub.Delivery.Timeout) == "" {
		sub.Delivery.Timeout = eventDefaultTimeout
	}
	timeout, err := time.ParseDuration(sub.Delivery.Timeout)
	if err != nil || timeout < time.Millisecond || timeout > 5*time.Minute {
		return fmt.Errorf("delivery.timeout must be a positive duration up to 5m")
	}
	sub.Delivery.Ordering = strings.ToLower(strings.TrimSpace(sub.Delivery.Ordering))
	if sub.Delivery.Ordering == "" {
		sub.Delivery.Ordering = "ordered"
	}
	switch sub.Delivery.Ordering {
	case "ordered", "unordered":
	default:
		return fmt.Errorf("delivery.ordering must be ordered or unordered")
	}
	if sub.Delivery.Ordering == "ordered" && sub.Delivery.MaxParallelism > 1 {
		return fmt.Errorf("delivery.maxParallelism is only valid with ordering=unordered")
	}
	if sub.Delivery.MaxParallelism == 0 {
		sub.Delivery.MaxParallelism = 1
	}
	if sub.Delivery.MaxParallelism < 1 || sub.Delivery.MaxParallelism > 64 {
		return fmt.Errorf("delivery.maxParallelism must be 1..64")
	}
	if sub.Delivery.BatchSize == 0 {
		sub.Delivery.BatchSize = eventDefaultBatchSize
	}
	if sub.Delivery.BatchSize < 1 || sub.Delivery.BatchSize > 1000 {
		return fmt.Errorf("delivery.batchSize must be 1..1000")
	}
	sub.Delivery.URL = strings.TrimSpace(sub.Delivery.URL)
	sub.Delivery.SecretRef = strings.TrimSpace(sub.Delivery.SecretRef)
	if sub.Delivery.SecretRef != "" {
		if !eventSecretRefRE.MatchString(sub.Delivery.SecretRef) || !store.ValidName(sub.Delivery.SecretRef) ||
			strings.ContainsAny(sub.Delivery.SecretRef, " \t\r\n/\\") {
			return fmt.Errorf("delivery.secretRef %q is invalid", sub.Delivery.SecretRef)
		}
	}
	switch sub.Delivery.Mode {
	case "webhook":
		if sub.Delivery.URL == "" {
			return fmt.Errorf("delivery.url is required for webhook mode")
		}
		u, perr := url.Parse(sub.Delivery.URL)
		if perr != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
			return fmt.Errorf("delivery.url must be an http(s) URL")
		}
		if u.User != nil {
			return fmt.Errorf("delivery.url must not embed credentials; use secretRef")
		}
		if len(sub.Delivery.URL) > 2048 {
			return fmt.Errorf("delivery.url exceeds 2048 characters")
		}
	default:
		if sub.Delivery.URL != "" {
			return fmt.Errorf("delivery.url must be omitted for %s mode", sub.Delivery.Mode)
		}
		if sub.Delivery.Mode == "pull" && sub.Delivery.SecretRef != "" {
			return fmt.Errorf("delivery.secretRef is only valid for webhook mode")
		}
	}
	// Retry.
	if sub.Retry.MaxAttempts == 0 {
		sub.Retry.MaxAttempts = eventDefaultMaxAttempts
	}
	if sub.Retry.MaxAttempts < 1 || sub.Retry.MaxAttempts > 20 {
		return fmt.Errorf("retry.maxAttempts must be 1..20")
	}
	if strings.TrimSpace(sub.Retry.InitialBackoff) == "" {
		sub.Retry.InitialBackoff = eventDefaultInitialBack
	}
	if strings.TrimSpace(sub.Retry.MaxBackoff) == "" {
		sub.Retry.MaxBackoff = eventDefaultMaxBackoff
	}
	initial, err := time.ParseDuration(sub.Retry.InitialBackoff)
	if err != nil || initial <= 0 {
		return fmt.Errorf("retry.initialBackoff must be a positive duration")
	}
	maxBack, err := time.ParseDuration(sub.Retry.MaxBackoff)
	if err != nil || maxBack <= 0 {
		return fmt.Errorf("retry.maxBackoff must be a positive duration")
	}
	if maxBack < initial {
		return fmt.Errorf("retry.maxBackoff must be >= retry.initialBackoff")
	}
	if len(sub.Retry.RetryOnStatus) > 64 {
		return fmt.Errorf("retry.retryOnStatus exceeds 64 entries")
	}
	seenStatus := map[string]bool{}
	normalizedStatus := make([]string, 0, len(sub.Retry.RetryOnStatus))
	for _, raw := range sub.Retry.RetryOnStatus {
		s := strings.TrimSpace(raw)
		if !eventStatusRE.MatchString(s) {
			return fmt.Errorf("retry.retryOnStatus entry %q must be 408, 429, or 5xx", raw)
		}
		if seenStatus[s] {
			continue
		}
		seenStatus[s] = true
		normalizedStatus = append(normalizedStatus, s)
	}
	sub.Retry.RetryOnStatus = normalizedStatus
	if sub.RetentionProtect == nil {
		truth := true
		sub.RetentionProtect = &truth
	}
	return nil
}

func subscriptionFingerprint(sub client.EventSubscription) string {
	cp := sub
	cp.ID = ""
	cp.CreatedAt = ""
	cp.UpdatedAt = ""
	cp.AcknowledgedCursor = ""
	cp.State = ""
	cp.Reason = ""
	cp.DeliveryCounts = nil
	cp.From = ""
	cp.Cursor = ""
	cp.IdempotencyKey = ""
	b, _ := json.Marshal(cp)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:16])
}

func eventSubscriptionSlug(name string) string {
	var b strings.Builder
	lastDash := false
	for _, r := range strings.ToLower(name) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_' {
			b.WriteRune(r)
			lastDash = false
		} else {
			if !lastDash && b.Len() > 0 {
				b.WriteByte('-')
				lastDash = true
			}
		}
		if b.Len() >= 40 {
			break
		}
	}
	return strings.Trim(b.String(), "-")
}

func newEventSubscriptionID(name string) string {
	if strings.TrimSpace(name) != "" {
		slug := eventSubscriptionSlug(name)
		if slug == "" {
			slug = "subscription"
		}
		sum := sha256.Sum256([]byte(name))
		return "sub-" + slug + "-" + hex.EncodeToString(sum[:4])
	}
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return "sub-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	}
	return "sub-" + hex.EncodeToString(b)
}

func uniqueSubscriptionID(m *eventSubscriptionManager, base string) string {
	id := base
	for i := 2; ; i++ {
		if _, exists := m.subs[id]; !exists && !subscriptionHasDeliveries(m, id) {
			return id
		}
		// Keep total length within the schema's 64-char suffix bound.
		suffix := "-" + strconv.Itoa(i)
		trim := base
		if len(trim)+len(suffix) > 64 {
			trim = trim[:64-len(suffix)]
		}
		id = trim + suffix
	}
}

// subscriptionHasDeliveries reports whether retained delivery history belongs
// to id. Deleted subscriptions keep their history, so recreating a same-named
// subscription must not inherit the old delivery/dedup state under the same id.
func subscriptionHasDeliveries(m *eventSubscriptionManager, id string) bool {
	for _, del := range m.deliveries {
		if del.SubscriptionID == id {
			return true
		}
	}
	return false
}

func (d *daemon) eventSubscriptionResponse(rec *eventSubscriptionRecord, m *eventSubscriptionManager) client.EventSubscription {
	out := client.EventSubscription{
		SchemaVersion:      rec.SchemaVersion,
		ID:                 rec.ID,
		Name:               rec.Name,
		Description:        rec.Description,
		Enabled:            rec.Enabled,
		Workspace:          rec.Workspace,
		Environment:        rec.Environment,
		Filter:             rec.Filter,
		Delivery:           rec.Delivery,
		Retry:              rec.Retry,
		AcknowledgedCursor: rec.AcknowledgedCursor,
		State:              rec.State,
		Reason:             rec.Reason,
		CreatedAt:          rec.CreatedAt,
		UpdatedAt:          rec.UpdatedAt,
	}
	rp := rec.RetentionProtect
	out.RetentionProtect = &rp
	if out.State == "" {
		out.State = "active"
	}
	if out.State == "expired" && d != nil && d.state != "" {
		if l, err := d.eventLog(); err == nil && l != nil {
			if meta, merr := l.Meta(); merr == nil {
				all := l.Events()
				ret := events.RetentionState(meta, all)
				if len(all) > 0 {
					out.OldestAvailableSeq = ret.OldestSeq
				}
				out.OldestAvailableCursor = events.EncodeCursor(meta, ret.OldestSeq-1, "")
			}
		}
	}
	if m != nil {
		counts := client.EventDeliveryCounts{}
		for _, del := range m.deliveries {
			if del.SubscriptionID != rec.ID {
				continue
			}
			switch del.State {
			case "pending":
				counts.Pending++
			case "delivering":
				counts.Delivering++
			case "delivered":
				counts.Delivered++
			case "dead":
				counts.Dead++
			case "skipped":
				counts.Skipped++
			}
		}
		out.DeliveryCounts = &counts
	}
	return out
}

// refreshSubscriptionExpiry marks subscriptions whose cursor fell behind the
// retained floor as expired with explicit metadata (never silently reset).
func (d *daemon) refreshSubscriptionExpiry(m *eventSubscriptionManager) {
	l, err := d.eventLog()
	if err != nil || l == nil {
		return
	}
	meta, err := l.Meta()
	if err != nil {
		return
	}
	all := l.Events()
	ret := events.RetentionState(meta, all)
	oldest := ret.OldestSeq
	if len(all) == 1 && all[0].Seq == 1 {
		oldest = 1
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, rec := range m.subs {
		if rec.State == "expired" || rec.State == "deleted" {
			continue
		}
		if rec.AcknowledgedCursor == "" {
			continue
		}
		claims, derr := events.DecodeCursor(rec.AcknowledgedCursor, meta)
		if derr != nil {
			continue
		}
		if len(all) > 0 && claims.Seq < oldest-1 {
			rec.State = "expired"
			rec.Reason = "cursor_expired"
			rec.UpdatedAt = m.clock().Format(time.RFC3339Nano)
			_ = m.persistSubscriptionLocked(rec)
			d.emitSubscriptionStateEvent(rec, "event.subscription.expired", "cursor expired")
		}
	}
}

func (d *daemon) emitSubscriptionStateEvent(rec *eventSubscriptionRecord, typ, reason string) {
	if d == nil || d.state == "" || rec == nil {
		return
	}
	data := map[string]any{
		"subscriptionId": rec.ID,
	}
	if rec.Name != "" {
		data["name"] = rec.Name
	}
	if rec.Delivery.Mode != "" {
		data["mode"] = rec.Delivery.Mode
	}
	if rec.State != "" {
		data["state"] = rec.State
	}
	if reason != "" {
		data["reason"] = reason
	}
	key := "subscription:" + rec.ID + ":" + strings.TrimPrefix(typ, "event.subscription.")
	d.emitEventBestEffort(events.Emission{
		Type:           typ,
		OccurredAt:     time.Now().UTC(),
		Workspace:      rec.Workspace,
		Environment:    rec.Environment,
		Subject:        events.Subject{Kind: "event", ID: rec.ID},
		Data:           data,
		IdempotencyKey: key,
	})
}

// resolveEventFromCursor translates from/cursor at creation into an
// acknowledged cursor position.
func (d *daemon) resolveEventFromCursor(from, cursor string) (string, error) {
	l, err := d.eventLog()
	if err != nil || l == nil {
		return "", fmt.Errorf("event log unavailable")
	}
	meta, err := l.Meta()
	if err != nil {
		return "", err
	}
	all := l.Events()
	ret := events.RetentionState(meta, all)
	oldest := ret.OldestSeq
	if len(all) == 0 {
		oldest = 1
	}
	from = strings.TrimSpace(from)
	if cursor != "" {
		claims, derr := events.DecodeCursor(cursor, meta)
		if derr != nil {
			return "", derr
		}
		if len(all) > 0 && claims.Seq < oldest-1 {
			return "", &events.ExpiredCursorError{
				OldestSeq:             oldest,
				OldestAvailableCursor: events.EncodeCursor(meta, oldest-1, claims.FilterHash),
			}
		}
		return events.EncodeCursor(meta, claims.Seq, ""), nil
	}
	switch from {
	case "", "head":
		return events.EncodeCursor(meta, meta.HeadSeq, ""), nil
	case "beginning":
		seq := int64(0)
		if len(all) > 0 {
			seq = oldest - 1
		}
		return events.EncodeCursor(meta, seq, ""), nil
	}
	if strings.HasPrefix(from, "seq:") {
		n, serr := strconv.ParseInt(strings.TrimPrefix(from, "seq:"), 10, 64)
		if serr != nil || n < 0 {
			return "", fmt.Errorf("%w: invalid from %q", events.ErrInvalidCursor, from)
		}
		if len(all) > 0 && n < oldest-1 {
			return "", &events.ExpiredCursorError{
				OldestSeq:             oldest,
				OldestAvailableCursor: events.EncodeCursor(meta, oldest-1, ""),
			}
		}
		return events.EncodeCursor(meta, n, ""), nil
	}
	if strings.HasPrefix(from, eventsCursorPrefix()) {
		return d.resolveEventFromCursor("", from)
	}
	return "", fmt.Errorf("%w: invalid from %q", events.ErrInvalidCursor, from)
}

func eventsCursorPrefix() string { return "sme1_" }

// ---- subscription CRUD ----

func (d *daemon) createEventSubscription(sub client.EventSubscription, preserve map[string]bool, idempotencyKey string) (client.EventSubscription, error) {
	if strings.TrimSpace(idempotencyKey) == "" {
		idempotencyKey = strings.TrimSpace(sub.IdempotencyKey)
	}
	if !preserve["enabled"] {
		sub.Enabled = true
	}
	if err := normalizeEventSubscription(&sub, nil, nil); err != nil {
		return client.EventSubscription{}, err
	}
	m, err := d.eventSubscriptionManager()
	if err != nil || m == nil {
		if err != nil {
			return client.EventSubscription{}, err
		}
		return client.EventSubscription{}, fmt.Errorf("event subscriptions require a state directory")
	}
	fingerprint := subscriptionFingerprint(sub)
	m.mu.Lock()
	if idempotencyKey != "" {
		for _, existing := range m.subs {
			if existing.IdempotencyKey == idempotencyKey {
				if existing.RequestFingerprint != fingerprint {
					m.mu.Unlock()
					return client.EventSubscription{}, &apiStatusError{status: 409, code: "idempotency_conflict", msg: "idempotency key was already used with a different subscription definition"}
				}
				out := d.eventSubscriptionResponse(existing, m)
				m.mu.Unlock()
				return out, nil
			}
		}
	}
	// Validate initial cursor before creating state.
	ackCursor, err := d.resolveEventFromCursor(sub.From, sub.Cursor)
	if err != nil {
		m.mu.Unlock()
		return client.EventSubscription{}, err
	}
	now := m.clock().Format(time.RFC3339Nano)
	id := uniqueSubscriptionID(m, newEventSubscriptionID(sub.Name))
	rp := true
	if sub.RetentionProtect != nil {
		rp = *sub.RetentionProtect
	}
	rec := &eventSubscriptionRecord{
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
	d.emitSubscriptionStateEvent(rec, "event.subscription.created", "")
	if (strings.TrimSpace(sub.From) == "" || strings.TrimSpace(sub.From) == "head") &&
		strings.TrimSpace(sub.Cursor) == "" {
		l, lerr := d.eventLog()
		if lerr == nil && l != nil {
			if meta, merr := l.Meta(); merr == nil {
				rec.AcknowledgedCursor = events.EncodeCursor(meta, meta.HeadSeq, "")
			}
		}
	}
	m.subs[id] = rec
	if err := m.persistSubscriptionLocked(rec); err != nil {
		delete(m.subs, id)
		m.mu.Unlock()
		return client.EventSubscription{}, err
	}
	out := d.eventSubscriptionResponse(rec, m)
	m.mu.Unlock()
	return out, nil
}

func (d *daemon) listEventSubscriptions() (client.EventSubscriptionList, error) {
	m, err := d.eventSubscriptionManager()
	if err != nil || m == nil {
		return client.EventSubscriptionList{SchemaVersion: events.SchemaVersion}, err
	}
	d.refreshSubscriptionExpiry(m)
	m.mu.Lock()
	defer m.mu.Unlock()
	ids := make([]string, 0, len(m.subs))
	for id := range m.subs {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	out := client.EventSubscriptionList{SchemaVersion: events.SchemaVersion, Subscriptions: []client.EventSubscription{}}
	for _, id := range ids {
		out.Subscriptions = append(out.Subscriptions, d.eventSubscriptionResponse(m.subs[id], m))
	}
	return out, nil
}

func (d *daemon) getEventSubscription(id string) (client.EventSubscription, error) {
	m, err := d.eventSubscriptionManager()
	if err != nil || m == nil {
		return client.EventSubscription{}, err
	}
	d.refreshSubscriptionExpiry(m)
	m.mu.Lock()
	defer m.mu.Unlock()
	rec := m.subs[id]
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
	m.mu.Lock()
	defer m.mu.Unlock()
	rec := m.subs[id]
	if rec == nil {
		return client.EventSubscription{}, errNotFound
	}
	if preserve["id"] && sub.ID != "" && sub.ID != id {
		return client.EventSubscription{}, fmt.Errorf("id is server-owned and cannot be changed")
	}
	if preserve["acknowledgedCursor"] && sub.AcknowledgedCursor != "" && sub.AcknowledgedCursor != rec.AcknowledgedCursor {
		return client.EventSubscription{}, fmt.Errorf("acknowledgedCursor is server-owned; use the ack or replay endpoint")
	}
	if preserve["createdAt"] && sub.CreatedAt != "" && sub.CreatedAt != rec.CreatedAt {
		return client.EventSubscription{}, fmt.Errorf("createdAt is server-owned and cannot be changed")
	}
	if preserve["updatedAt"] && sub.UpdatedAt != "" && sub.UpdatedAt != rec.UpdatedAt {
		return client.EventSubscription{}, fmt.Errorf("updatedAt is server-owned and cannot be changed")
	}
	if preserve["state"] && sub.State != "" && sub.State != rec.State {
		return client.EventSubscription{}, fmt.Errorf("state is server-owned and cannot be changed")
	}
	if err := normalizeEventSubscription(&sub, rec, preserve); err != nil {
		return client.EventSubscription{}, err
	}
	oldFilterHash := events.FilterHash(rec.Filter, rec.Workspace, rec.Environment)
	newFilterHash := events.FilterHash(sub.Filter, sub.Workspace, sub.Environment)
	rp := rec.RetentionProtect
	if sub.RetentionProtect != nil {
		rp = *sub.RetentionProtect
	}
	rec.Name = sub.Name
	rec.Description = sub.Description
	rec.Enabled = sub.Enabled
	rec.Workspace = sub.Workspace
	rec.Environment = sub.Environment
	rec.Filter = sub.Filter
	rec.Delivery = sub.Delivery
	rec.Retry = sub.Retry
	rec.RetentionProtect = rp
	// Rebind the cursor to the updated filter/scope while preserving its
	// position; otherwise a cursor minted under the old filter would be
	// rejected by reads/acks using the new configuration.
	if oldFilterHash != newFilterHash && rec.AcknowledgedCursor != "" && logMeta.LogID != "" {
		if claims, derr := events.DecodeCursor(rec.AcknowledgedCursor, logMeta); derr == nil {
			rec.AcknowledgedCursor = events.EncodeCursor(logMeta, claims.Seq, newFilterHash)
		}
	}
	rec.UpdatedAt = m.clock().Format(time.RFC3339Nano)
	rec.State = "active"
	rec.Reason = ""
	rec.RequestFingerprint = subscriptionFingerprint(client.EventSubscription{
		SchemaVersion: events.SchemaVersion, Name: rec.Name, Description: rec.Description,
		Enabled: rec.Enabled, Workspace: rec.Workspace, Environment: rec.Environment,
		Filter: rec.Filter, Delivery: rec.Delivery, Retry: rec.Retry,
		RetentionProtect: &rp,
	})
	if err := m.persistSubscriptionLocked(rec); err != nil {
		return client.EventSubscription{}, err
	}
	return d.eventSubscriptionResponse(rec, m), nil
}

func (d *daemon) deleteEventSubscription(id string) (client.EventSubscription, error) {
	m, err := d.eventSubscriptionManager()
	if err != nil || m == nil {
		return client.EventSubscription{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	rec := m.subs[id]
	if rec == nil {
		return client.EventSubscription{}, errNotFound
	}
	now := m.clock().Format(time.RFC3339Nano)
	for _, del := range m.deliveries {
		if del.SubscriptionID != id {
			continue
		}
		if del.State == "pending" || del.State == "delivering" {
			del.State = "skipped"
			del.LastError = "subscription deleted"
			del.NextAttemptAt = ""
			del.UpdatedAt = now
			_ = m.persistDeliveryLocked(del)
		}
	}
	if err := m.removeSubscriptionLocked(id); err != nil {
		return client.EventSubscription{}, err
	}
	delete(m.subs, id)
	rec.State = "deleted"
	rec.Reason = "deleted"
	out := d.eventSubscriptionResponse(rec, m)
	d.emitSubscriptionStateEvent(rec, "event.subscription.deleted", "subscription deleted")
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
	meta, err := l.Meta()
	if err != nil {
		return client.EventSubscription{}, err
	}
	all := l.Events()
	claims, err := events.DecodeCursor(cursor, meta)
	if err != nil {
		return client.EventSubscription{}, err
	}
	ret := events.RetentionState(meta, all)
	oldest := ret.OldestSeq
	if len(all) > 0 && claims.Seq < oldest-1 {
		return client.EventSubscription{}, &events.ExpiredCursorError{
			OldestSeq:             oldest,
			OldestAvailableCursor: events.EncodeCursor(meta, oldest-1, claims.FilterHash),
		}
	}
	if claims.Seq > meta.HeadSeq {
		return client.EventSubscription{}, fmt.Errorf("%w: cursor seq %d is beyond head %d", events.ErrInvalidCursor, claims.Seq, meta.HeadSeq)
	}
	m, err := d.eventSubscriptionManager()
	if err != nil || m == nil {
		return client.EventSubscription{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	rec := m.subs[id]
	if rec == nil {
		return client.EventSubscription{}, errNotFound
	}
	subFilterHash := events.FilterHash(rec.Filter, rec.Workspace, rec.Environment)
	if claims.FilterHash != "" && claims.FilterHash != subFilterHash {
		return client.EventSubscription{}, fmt.Errorf("%w: cursor is bound to a different filter", events.ErrInvalidCursor)
	}
	currentSeq := int64(-1)
	if rec.AcknowledgedCursor != "" {
		if cur, derr := events.DecodeCursor(rec.AcknowledgedCursor, meta); derr == nil {
			currentSeq = cur.Seq
		}
	}
	if claims.Seq <= currentSeq {
		// Monotonic: stale or duplicate acks are a no-op.
		return d.eventSubscriptionResponse(rec, m), nil
	}
	rec.AcknowledgedCursor = events.EncodeCursor(meta, claims.Seq, subFilterHash)
	rec.UpdatedAt = m.clock().Format(time.RFC3339Nano)
	if rec.State == "expired" {
		rec.State = "active"
		rec.Reason = ""
	}
	if err := m.persistSubscriptionLocked(rec); err != nil {
		return client.EventSubscription{}, err
	}
	return d.eventSubscriptionResponse(rec, m), nil
}

func (d *daemon) replayEventSubscription(id string, req client.EventReplayRequest) (client.EventSubscription, error) {
	l, err := d.eventLog()
	if err != nil || l == nil {
		return client.EventSubscription{}, fmt.Errorf("event log unavailable")
	}
	meta, err := l.Meta()
	if err != nil {
		return client.EventSubscription{}, err
	}
	all := l.Events()
	ret := events.RetentionState(meta, all)
	oldest := ret.OldestSeq
	if len(all) == 0 {
		oldest = 1
	}
	targets := 0
	var targetSeq int64
	if strings.TrimSpace(req.Cursor) != "" {
		targets++
		claims, derr := events.DecodeCursor(req.Cursor, meta)
		if derr != nil {
			return client.EventSubscription{}, derr
		}
		if len(all) > 0 && claims.Seq < oldest-1 {
			return client.EventSubscription{}, &events.ExpiredCursorError{
				OldestSeq:             oldest,
				OldestAvailableCursor: events.EncodeCursor(meta, oldest-1, claims.FilterHash),
			}
		}
		targetSeq = claims.Seq
	}
	if req.Seq != nil {
		targets++
		seq := *req.Seq
		if seq < 0 {
			return client.EventSubscription{}, fmt.Errorf("%w: seq must be >= 0", events.ErrInvalidCursor)
		}
		if len(all) > 0 && seq < oldest-1 {
			return client.EventSubscription{}, &events.ExpiredCursorError{
				OldestSeq:             oldest,
				OldestAvailableCursor: events.EncodeCursor(meta, oldest-1, ""),
			}
		}
		targetSeq = seq
	}
	if strings.TrimSpace(req.From) != "" {
		targets++
		from := strings.TrimSpace(req.From)
		switch {
		case from == "beginning":
			targetSeq = 0
			if len(all) > 0 {
				targetSeq = oldest - 1
			}
		case from == "head":
			targetSeq = meta.HeadSeq
		case strings.HasPrefix(from, "seq:"):
			n, serr := strconv.ParseInt(strings.TrimPrefix(from, "seq:"), 10, 64)
			if serr != nil || n < 0 {
				return client.EventSubscription{}, fmt.Errorf("%w: invalid from %q", events.ErrInvalidCursor, from)
			}
			if len(all) > 0 && n < oldest-1 {
				return client.EventSubscription{}, &events.ExpiredCursorError{
					OldestSeq:             oldest,
					OldestAvailableCursor: events.EncodeCursor(meta, oldest-1, ""),
				}
			}
			targetSeq = n
		case strings.HasPrefix(from, "event:"):
			evID := strings.TrimPrefix(from, "event:")
			found := false
			for _, ev := range all {
				if ev.ID == evID {
					targetSeq = ev.Seq
					found = true
					break
				}
			}
			if !found {
				return client.EventSubscription{}, fmt.Errorf("%w: event %q is not retained", events.ErrInvalidCursor, evID)
			}
		default:
			return client.EventSubscription{}, fmt.Errorf("%w: invalid from %q", events.ErrInvalidCursor, from)
		}
	}
	if targets != 1 {
		return client.EventSubscription{}, fmt.Errorf("exactly one of cursor, seq, or from is required")
	}
	if targetSeq > meta.HeadSeq {
		return client.EventSubscription{}, fmt.Errorf("%w: seq %d is beyond head %d", events.ErrInvalidCursor, targetSeq, meta.HeadSeq)
	}
	m, err := d.eventSubscriptionManager()
	if err != nil || m == nil {
		return client.EventSubscription{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	rec := m.subs[id]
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
	curSeq := int64(-1)
	if currentCursor != "" {
		if cur, derr := events.DecodeCursor(currentCursor, meta); derr == nil {
			curSeq = cur.Seq
		}
	}
	if targetSeq < curSeq {
		if strings.TrimSpace(req.Reason) == "" || strings.TrimSpace(req.Actor) == "" {
			return client.EventSubscription{}, fmt.Errorf("backward replay reset requires actor and reason")
		}
	}
	now := m.clock().Format(time.RFC3339Nano)
	newCursor := events.EncodeCursor(meta, targetSeq, events.FilterHash(rec.Filter, rec.Workspace, rec.Environment))
	rec.AcknowledgedCursor = newCursor
	rec.State = "active"
	rec.Reason = ""
	rec.UpdatedAt = now
	rec.LastReplay = &eventReplayAudit{
		At: now, Actor: req.Actor, Reason: req.Reason,
		FromCursor: currentCursor, ToCursor: newCursor,
		FromSeq: curSeq, ToSeq: targetSeq,
	}
	// An explicit replay reset re-delivers matching events after the target
	// cursor at-least-once with the same deterministic idempotency keys so
	// receivers can deduplicate. Records for events that no longer match the
	// subscription filter are left untouched instead of becoming pending
	// deliveries the dispatcher would skip forever.
	byID := make(map[string]events.Envelope, len(all))
	for _, ev := range all {
		byID[ev.ID] = ev
	}
	for _, del := range m.deliveries {
		if del.SubscriptionID != id || del.Seq <= targetSeq {
			continue
		}
		ev, ok := byID[del.EventID]
		if !ok || !events.EventFilterMatches(rec.Filter, rec.Workspace, rec.Environment, ev) {
			continue
		}
		if del.State == "delivered" || del.State == "dead" || del.State == "skipped" {
			del.State = "pending"
			del.Attempt = 0
			del.NextAttemptAt = now
			del.LastError = ""
			del.LastStatus = 0
			del.LeaseOwner = ""
			del.LeaseExpiresAt = ""
			del.DeliveredAt = ""
			del.UpdatedAt = now
			_ = m.persistDeliveryLocked(del)
		}
	}
	if err := m.persistSubscriptionLocked(rec); err != nil {
		return client.EventSubscription{}, err
	}
	// The mutation audit trail wraps mutating HTTP routes centrally; record
	// the explicit replay decision in the subscription state as well.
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
	m.mu.Lock()
	defer m.mu.Unlock()
	exists := m.subs[id] != nil
	recs := make([]*eventDeliveryRecord, 0)
	counts := client.EventDeliveryCounts{}
	for _, del := range m.deliveries {
		if del.SubscriptionID != id {
			continue
		}
		recs = append(recs, del)
		switch del.State {
		case "pending":
			counts.Pending++
		case "delivering":
			counts.Delivering++
		case "delivered":
			counts.Delivered++
		case "dead":
			counts.Dead++
		case "skipped":
			counts.Skipped++
		}
	}
	if !exists && len(recs) == 0 {
		return client.EventDeliveryList{}, errNotFound
	}
	sort.Slice(recs, func(i, j int) bool {
		if recs[i].Seq != recs[j].Seq {
			return recs[i].Seq < recs[j].Seq
		}
		return recs[i].EventID < recs[j].EventID
	})
	truncated := false
	if len(recs) > limit {
		recs = recs[len(recs)-limit:]
		truncated = true
	}
	out := client.EventDeliveryList{
		SchemaVersion:  events.SchemaVersion,
		SubscriptionID: id,
		Deliveries:     make([]client.EventDelivery, 0, len(recs)),
		Counts:         counts,
		Truncated:      truncated,
	}
	for _, rec := range recs {
		out.Deliveries = append(out.Deliveries, rec.EventDelivery)
	}
	return out, nil
}

func (d *daemon) eventLogInfo() (client.EventLogInfo, error) {
	l, err := d.eventLog()
	if err != nil || l == nil {
		return client.EventLogInfo{}, fmt.Errorf("event log unavailable")
	}
	meta, err := l.Meta()
	if err != nil {
		return client.EventLogInfo{}, err
	}
	all := l.Events()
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
		m.mu.Lock()
		info.SubscriptionCount = len(m.subs)
		for _, sub := range m.subs {
			if sub.State == "expired" {
				info.ExpiredSubscriptions++
			}
		}
		for _, del := range m.deliveries {
			switch del.State {
			case "pending":
				info.DeliveryCounts.Pending++
			case "delivering":
				info.DeliveryCounts.Delivering++
			case "delivered":
				info.DeliveryCounts.Delivered++
			case "dead":
				info.DeliveryCounts.Dead++
			case "skipped":
				info.DeliveryCounts.Skipped++
			}
		}
		m.mu.Unlock()
	}
	return info, nil
}
