package client

// Durable event bus wire contracts (ADR 0012, docs/event-bus.schema.json,
// schemaVersion 1): bounded event pages with opaque cursors, SSE stream
// metadata, event subscriptions, delivery records, and log diagnostics.
// Shared by GET /api/v1/events*, subscription CRUD/ack/replay/delivery routes,
// the Go client, CLI, and tests.

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// EventSchemaVersion is the event bus document schema version.
const EventSchemaVersion = 1

// Event is one durable structured event envelope.
type Event struct {
	SchemaVersion int            `json:"schemaVersion"`
	ID            string         `json:"id"`
	Seq           int64          `json:"seq"`
	Type          string         `json:"type"`
	TypeVersion   int            `json:"typeVersion"`
	OccurredAt    string         `json:"occurredAt"`
	RecordedAt    string         `json:"recordedAt"`
	Workspace     string         `json:"workspace,omitempty"`
	Environment   string         `json:"environment,omitempty"`
	Subject       EventSubject   `json:"subject"`
	Actor         *EventActor    `json:"actor,omitempty"`
	CorrelationID string         `json:"correlationId,omitempty"`
	CausationID   string         `json:"causationId,omitempty"`
	Data          map[string]any `json:"data"`
	Links         []EventLink    `json:"links,omitempty"`
}

// EventSubject identifies the durable object an event applies to.
type EventSubject struct {
	Kind     string `json:"kind"`
	ID       string `json:"id"`
	Repo     string `json:"repo,omitempty"`
	Branch   string `json:"branch,omitempty"`
	Commit   string `json:"commit,omitempty"`
	Pipeline string `json:"pipeline,omitempty"`
	JobID    string `json:"jobId,omitempty"`
	Path     string `json:"path,omitempty"`
}

// EventActor identifies who or what caused a transition without credentials.
type EventActor struct {
	Kind      string `json:"kind"`
	ID        string `json:"id,omitempty"`
	Principal string `json:"principal,omitempty"`
}

// EventLink references a control-plane API resource.
type EventLink struct {
	Rel  string `json:"rel"`
	Href string `json:"href"`
}

// EventFilter selects events by type/subject/repo/pipeline. Types support
// exact names, prefix wildcards (job.*), and "*"; empty matches all.
type EventFilter struct {
	Types     []string `json:"types,omitempty"`
	Subjects  []string `json:"subjects,omitempty"`
	Repos     []string `json:"repos,omitempty"`
	Pipelines []string `json:"pipelines,omitempty"`
}

// EventDeliveryConfig is a subscription's delivery settings.
type EventDeliveryConfig struct {
	Mode           string `json:"mode"`
	URL            string `json:"url,omitempty"`
	SecretRef      string `json:"secretRef,omitempty"`
	Timeout        string `json:"timeout,omitempty"`
	Ordering       string `json:"ordering,omitempty"`
	MaxParallelism int    `json:"maxParallelism,omitempty"`
	BatchSize      int    `json:"batchSize,omitempty"`
}

// EventRetryPolicy bounds delivery retries and backoff.
type EventRetryPolicy struct {
	MaxAttempts    int      `json:"maxAttempts,omitempty"`
	InitialBackoff string   `json:"initialBackoff,omitempty"`
	MaxBackoff     string   `json:"maxBackoff,omitempty"`
	RetryOnStatus  []string `json:"retryOnStatus,omitempty"`
}

// EventDeliveryCounts summarizes a subscription's delivery states.
type EventDeliveryCounts struct {
	Pending    int `json:"pending"`
	Delivering int `json:"delivering"`
	Delivered  int `json:"delivered"`
	Dead       int `json:"dead"`
	Skipped    int `json:"skipped,omitempty"`
}

// EventSubscription is the subscription resource shape returned by the API.
// Create requests may additionally carry From, Cursor, and IdempotencyKey;
// those request-only fields are omitted from responses.
type EventSubscription struct {
	SchemaVersion         int                  `json:"schemaVersion"`
	ID                    string               `json:"id,omitempty"`
	Name                  string               `json:"name,omitempty"`
	Description           string               `json:"description,omitempty"`
	Enabled               bool                 `json:"enabled"`
	Workspace             string               `json:"workspace,omitempty"`
	Environment           string               `json:"environment,omitempty"`
	Filter                EventFilter          `json:"filter"`
	Delivery              EventDeliveryConfig  `json:"delivery"`
	Retry                 EventRetryPolicy     `json:"retry"`
	RetentionProtect      *bool                `json:"retentionProtect,omitempty"`
	AcknowledgedCursor    string               `json:"acknowledgedCursor,omitempty"`
	State                 string               `json:"state,omitempty"`
	Reason                string               `json:"reason,omitempty"`
	OldestAvailableSeq    int64                `json:"oldestAvailableSeq,omitempty"`
	OldestAvailableCursor string               `json:"oldestAvailableCursor,omitempty"`
	CreatedAt             string               `json:"createdAt,omitempty"`
	UpdatedAt             string               `json:"updatedAt,omitempty"`
	DeliveryCounts        *EventDeliveryCounts `json:"deliveryCounts,omitempty"`

	// Request-only fields (never persisted as part of the resource body).
	From           string `json:"from,omitempty"`
	Cursor         string `json:"cursor,omitempty"`
	IdempotencyKey string `json:"idempotencyKey,omitempty"`
}

// EventSubscriptionList is the GET /api/v1/events/subscriptions document.
type EventSubscriptionList struct {
	SchemaVersion int                 `json:"schemaVersion"`
	Subscriptions []EventSubscription `json:"subscriptions"`
}

// EventAckRequest is the POST /api/v1/events/subscriptions/{id}/ack body.
type EventAckRequest struct {
	Cursor string `json:"cursor"`
}

// EventReplayRequest is the audited replay-reset request body. Exactly one
// target of Cursor, Seq, or From must be supplied.
type EventReplayRequest struct {
	Cursor                string `json:"cursor,omitempty"`
	Seq                   *int64 `json:"seq,omitempty"`
	From                  string `json:"from,omitempty"`
	ExpectedCursor        string `json:"expectedCursor,omitempty"`
	ExpectedCurrentCursor string `json:"expectedCurrentCursor,omitempty"`
	Reason                string `json:"reason,omitempty"`
	Actor                 string `json:"actor,omitempty"`
}

// EventDelivery is one durable per-event delivery record.
type EventDelivery struct {
	SchemaVersion  int    `json:"schemaVersion"`
	SubscriptionID string `json:"subscriptionId"`
	EventID        string `json:"eventId"`
	Seq            int64  `json:"seq"`
	Attempt        int    `json:"attempt"`
	State          string `json:"state"`
	IdempotencyKey string `json:"idempotencyKey,omitempty"`
	NextAttemptAt  string `json:"nextAttemptAt,omitempty"`
	LeaseOwner     string `json:"leaseOwner,omitempty"`
	LeaseExpiresAt string `json:"leaseExpiresAt,omitempty"`
	LastStatus     int    `json:"lastStatus,omitempty"`
	LastError      string `json:"lastError,omitempty"`
	CreatedAt      string `json:"createdAt"`
	UpdatedAt      string `json:"updatedAt"`
	DeliveredAt    string `json:"deliveredAt,omitempty"`
}

// EventDeliveryList is the bounded delivery history document.
type EventDeliveryList struct {
	SchemaVersion  int                 `json:"schemaVersion"`
	SubscriptionID string              `json:"subscriptionId"`
	Deliveries     []EventDelivery     `json:"deliveries"`
	Counts         EventDeliveryCounts `json:"counts"`
	Truncated      bool                `json:"truncated,omitempty"`
}

// EventRetention describes the retained log range for a page/log read.
type EventRetention struct {
	OldestSeq             int64  `json:"oldestSeq"`
	HeadSeq               int64  `json:"headSeq"`
	OldestRecordedAt      string `json:"oldestRecordedAt"`
	OldestAvailableCursor string `json:"oldestAvailableCursor,omitempty"`
}

// EventPage is the GET /api/v1/events response document.
type EventPage struct {
	SchemaVersion   int            `json:"schemaVersion"`
	LogID           string         `json:"logId"`
	Epoch           int64          `json:"epoch"`
	HeadSeq         int64          `json:"headSeq"`
	Events          []Event        `json:"events"`
	NextCursor      string         `json:"nextCursor"`
	HasMore         bool           `json:"hasMore"`
	Retention       EventRetention `json:"retention"`
	TruncatedReplay bool           `json:"truncatedReplay,omitempty"`
}

// EventLogInfo is the GET /api/v1/events/log diagnostics document.
type EventLogInfo struct {
	SchemaVersion        int                  `json:"schemaVersion"`
	LogID                string               `json:"logId"`
	Epoch                int64                `json:"epoch"`
	HeadSeq              int64                `json:"headSeq"`
	OldestSeq            int64                `json:"oldestSeq"`
	OldestRecordedAt     string               `json:"oldestRecordedAt"`
	SegmentCount         int                  `json:"segmentCount"`
	LogBytes             int64                `json:"logBytes"`
	RetentionPolicy      EventRetentionPolicy `json:"retentionPolicy"`
	DeliveryCounts       EventDeliveryCounts  `json:"deliveryCounts"`
	SubscriptionCount    int                  `json:"subscriptionCount"`
	ExpiredSubscriptions int                  `json:"expiredSubscriptions"`
}

// EventRetentionPolicy is the declared event-log retention policy.
type EventRetentionPolicy struct {
	MaxAge            string `json:"maxAge"`
	MaxBytes          int64  `json:"maxBytes"`
	MaxEvents         int64  `json:"maxEvents"`
	ProtectUnacked    bool   `json:"protectUnacked"`
	MaxProtectedAge   string `json:"maxProtectedAge"`
	DeliveryRetention string `json:"deliveryRetention"`
}

// EventTypeDescriptor describes one registered v1 event type.
type EventTypeDescriptor struct {
	Type          string         `json:"type"`
	TypeVersion   int            `json:"typeVersion"`
	SubjectKinds  []string       `json:"subjectKinds,omitempty"`
	Fields        []string       `json:"fields,omitempty"`
	PayloadSchema map[string]any `json:"payloadSchema,omitempty"`
}

// EventTypeRegistry is the GET /api/v1/events/types document.
type EventTypeRegistry struct {
	SchemaVersion int                   `json:"schemaVersion"`
	Types         []EventTypeDescriptor `json:"types"`
}

// EventListOptions are the query parameters of GET /api/v1/events.
type EventListOptions struct {
	Cursor      string
	From        string
	LastEventID string
	Types       []string
	Subjects    []string
	Repos       []string
	Pipelines   []string
	Workspace   string
	Environment string
	Limit       int
}

func (o EventListOptions) query() url.Values {
	q := url.Values{}
	add := func(k, v string) {
		if v != "" {
			q.Set(k, v)
		}
	}
	add("cursor", o.Cursor)
	add("from", o.From)
	add("workspace", o.Workspace)
	add("environment", o.Environment)
	if o.Limit > 0 {
		q.Set("limit", strconv.Itoa(o.Limit))
	}
	if len(o.Types) > 0 {
		q.Set("types", strings.Join(o.Types, ","))
	}
	if len(o.Subjects) > 0 {
		q.Set("subjects", strings.Join(o.Subjects, ","))
	}
	if len(o.Repos) > 0 {
		q.Set("repos", strings.Join(o.Repos, ","))
	}
	if len(o.Pipelines) > 0 {
		q.Set("pipelines", strings.Join(o.Pipelines, ","))
	}
	return q
}

// ListEvents reads one bounded page from GET /api/v1/events.
func (c *Client) ListEvents(opts EventListOptions) (EventPage, error) {
	var out EventPage
	path := "/api/v1/events"
	if enc := opts.query().Encode(); enc != "" {
		path += "?" + enc
	}
	err := c.do("GET", path, nil, &out)
	return out, err
}

// EventTypes fetches the deterministic event type registry.
func (c *Client) EventTypes() (EventTypeRegistry, error) {
	var out EventTypeRegistry
	err := c.do("GET", "/api/v1/events/types", nil, &out)
	return out, err
}

// EventLog returns read-only event log identity/retention diagnostics.
func (c *Client) EventLog() (EventLogInfo, error) {
	var out EventLogInfo
	err := c.do("GET", "/api/v1/events/log", nil, &out)
	return out, err
}

func (c *Client) eventDo(method, path string, in, out any, idempotencyKey string) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = strings.NewReader(string(b))
	}
	req, err := http.NewRequest(method, c.base+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if idempotencyKey != "" {
		req.Header.Set("Idempotency-Key", idempotencyKey)
	}
	c.setAuth(req)
	resp, err := c.hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return decodeError(resp.StatusCode, b)
	}
	if out != nil {
		return json.NewDecoder(resp.Body).Decode(out)
	}
	_, err = io.Copy(io.Discard, resp.Body)
	return err
}

// CreateEventSubscription creates a subscription (optionally idempotent).
func (c *Client) CreateEventSubscription(sub EventSubscription, idempotencyKey string) (EventSubscription, error) {
	if idempotencyKey == "" {
		idempotencyKey = sub.IdempotencyKey
	}
	if sub.SchemaVersion == 0 {
		sub.SchemaVersion = EventSchemaVersion
	}
	var out EventSubscription
	err := c.eventDo("POST", "/api/v1/events/subscriptions", sub, &out, idempotencyKey)
	return out, err
}

// ListEventSubscriptions lists all subscriptions.
func (c *Client) ListEventSubscriptions() (EventSubscriptionList, error) {
	var out EventSubscriptionList
	err := c.do("GET", "/api/v1/events/subscriptions", nil, &out)
	return out, err
}

// GetEventSubscription inspects one subscription.
func (c *Client) GetEventSubscription(id string) (EventSubscription, error) {
	var out EventSubscription
	err := c.do("GET", "/api/v1/events/subscriptions/"+url.PathEscape(id), nil, &out)
	return out, err
}

// UpdateEventSubscription updates one subscription.
func (c *Client) UpdateEventSubscription(id string, sub EventSubscription) (EventSubscription, error) {
	var out EventSubscription
	err := c.eventDo("PUT", "/api/v1/events/subscriptions/"+url.PathEscape(id), sub, &out, "")
	return out, err
}

// DeleteEventSubscription deletes one subscription.
func (c *Client) DeleteEventSubscription(id string) (map[string]any, error) {
	var out map[string]any
	err := c.eventDo("DELETE", "/api/v1/events/subscriptions/"+url.PathEscape(id), nil, &out, "")
	return out, err
}

// AckEventSubscription advances a pull subscription's cursor monotonically.
func (c *Client) AckEventSubscription(id, cursor string) (EventSubscription, error) {
	var out EventSubscription
	err := c.eventDo("POST", "/api/v1/events/subscriptions/"+url.PathEscape(id)+"/ack", EventAckRequest{Cursor: cursor}, &out, "")
	return out, err
}

// ReplayEventSubscription resets a subscription cursor with audit metadata.
func (c *Client) ReplayEventSubscription(id string, req EventReplayRequest) (EventSubscription, error) {
	var out EventSubscription
	err := c.eventDo("POST", "/api/v1/events/subscriptions/"+url.PathEscape(id)+"/replay", req, &out, "")
	return out, err
}

// ListEventDeliveries returns bounded delivery history for a subscription.
func (c *Client) ListEventDeliveries(id string, limit int) (EventDeliveryList, error) {
	q := url.Values{}
	if limit > 0 {
		q.Set("limit", strconv.Itoa(limit))
	}
	path := "/api/v1/events/subscriptions/" + url.PathEscape(id) + "/deliveries"
	if enc := q.Encode(); enc != "" {
		path += "?" + enc
	}
	var out EventDeliveryList
	err := c.do("GET", path, nil, &out)
	return out, err
}

// RetryEventDelivery resets a dead delivery for manual retry.
func (c *Client) RetryEventDelivery(subscriptionID, eventID string, maxAttempts int) (EventDelivery, error) {
	body := map[string]any{}
	if maxAttempts > 0 {
		body["maxAttempts"] = maxAttempts
	} else {
		body = nil
	}
	path := "/api/v1/events/subscriptions/" + url.PathEscape(subscriptionID) + "/deliveries/" + url.PathEscape(eventID) + "/retry"
	var out EventDelivery
	err := c.eventDo("POST", path, body, &out, "")
	return out, err
}

// EventStream yields Server-Sent Events from GET /api/v1/events/stream.
// It reconnects using Last-Event-ID when Reconnect is true until the context
// is cancelled or the stream ends cleanly without reconnect. The caller must
// close the returned stream.
type EventStream struct {
	opts      EventListOptions
	cursor    string
	lastID    string
	reconnect bool
	resp      *http.Response
	reader    *bufio.Reader
	client    *Client
	closed    bool
}

// StreamEvents opens the SSE event stream. Cursor or Last-Event-ID resumes
// from the durable log; reconnect uses the last received event id.
func (c *Client) StreamEvents(ctx context.Context, opts EventListOptions) (*EventStream, error) {
	s := &EventStream{client: c, opts: opts, cursor: opts.Cursor, lastID: opts.LastEventID}
	if err := s.open(ctx); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *EventStream) open(ctx context.Context) error {
	opts := s.opts
	opts.Cursor = s.cursor
	if s.lastID != "" {
		// Last-Event-ID is the authoritative resume point after events were
		// received; a stale initial cursor/from query would take precedence
		// on the server and replay already delivered events.
		opts.Cursor = ""
		opts.From = ""
	}
	q := opts.query()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.client.base+"/api/v1/events/stream", nil)
	if err != nil {
		return err
	}
	if enc := q.Encode(); enc != "" {
		req.URL.RawQuery = enc
	}
	req.Header.Set("Accept", "text/event-stream")
	if s.lastID != "" {
		req.Header.Set("Last-Event-ID", s.lastID)
	}
	s.client.setAuth(req)
	hc := s.client.hc
	streamClient := &http.Client{Transport: hc.Transport, Timeout: 0}
	resp, err := streamClient.Do(req)
	if err != nil {
		return err
	}
	if resp.StatusCode >= 400 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		resp.Body.Close()
		return decodeError(resp.StatusCode, b)
	}
	if dt := resp.Header.Get("Content-Type"); !strings.HasPrefix(dt, "text/event-stream") {
		resp.Body.Close()
		return fmt.Errorf("events stream: unexpected content-type %q", dt)
	}
	s.resp = resp
	s.reader = bufio.NewReader(resp.Body)
	return nil
}

// Close closes the underlying stream connection.
func (s *EventStream) Close() error {
	if s.closed {
		return nil
	}
	s.closed = true
	if s.resp != nil {
		return s.resp.Body.Close()
	}
	return nil
}

// Next reads the next event envelope from the SSE stream.
func (s *EventStream) Next(ctx context.Context) (Event, error) {
	for {
		if s.reader == nil {
			if err := s.open(ctx); err != nil {
				return Event{}, err
			}
		}
		ev, id, err := s.readEvent()
		if err == io.EOF {
			s.Close()
			if s.reconnect {
				s.closed = false
				s.resp = nil
				s.reader = nil
				continue
			}
			return Event{}, io.EOF
		}
		if err != nil {
			s.Close()
			if s.reconnect && ctx.Err() == nil && !strings.Contains(err.Error(), "invalid event JSON") {
				s.closed = false
				s.resp = nil
				s.reader = nil
				continue
			}
			return Event{}, err
		}
		if ev.ID == "" {
			continue
		}
		if id != "" {
			s.lastID = id
		}
		return ev, nil
	}
}

type sseFrame struct {
	id    string
	event string
	data  []string
}

func (s *EventStream) readEvent() (Event, string, error) {
	var frame sseFrame
	for {
		line, err := s.reader.ReadString('\n')
		if err != nil {
			if err == io.EOF && line == "" {
				return Event{}, "", io.EOF
			}
			if err != io.EOF {
				return Event{}, "", err
			}
		}
		line = strings.TrimRight(line, "\r\n")
		if line == "" {
			if frame.data != nil {
				var ev Event
				payload := strings.Join(frame.data, "\n")
				if err := json.Unmarshal([]byte(payload), &ev); err != nil {
					return Event{}, "", fmt.Errorf("events stream: invalid event JSON: %w", err)
				}
				return ev, frame.id, nil
			}
			if err == io.EOF {
				return Event{}, "", io.EOF
			}
			continue
		}
		if strings.HasPrefix(line, ":") {
			if err == io.EOF {
				return Event{}, "", io.EOF
			}
			continue
		}
		field, value, found := strings.Cut(line, ":")
		if !found {
			field, value = line, ""
		}
		value = strings.TrimPrefix(value, " ")
		switch field {
		case "id":
			frame.id = value
		case "event":
			frame.event = value
		case "data":
			frame.data = append(frame.data, value)
		}
		if err == io.EOF {
			if frame.data != nil {
				var ev Event
				if jerr := json.Unmarshal([]byte(strings.Join(frame.data, "\n")), &ev); jerr != nil {
					return Event{}, "", fmt.Errorf("events stream: invalid event JSON: %w", jerr)
				}
				return ev, frame.id, nil
			}
			return Event{}, "", io.EOF
		}
	}
}

// EnableReconnect enables automatic Last-Event-ID reconnection on EOF/errors.
func (s *EventStream) EnableReconnect() { s.reconnect = true }
