package main

// HTTP surface for the durable event bus (ADR 0012 §5): bounded cursor page
// reads, SSE tail/reconnect, type registry, log diagnostics, subscription
// CRUD/ack/replay, and delivery inspection/manual retry. All routes inherit
// the daemon's HTTP Basic Auth and mutation audit wrappers.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"sandman/client"
	"sandman/internal/events"
)

// eventStreamHeartbeat is the SSE keepalive interval.
const eventStreamHeartbeat = 15 * time.Second

func (d *daemon) registerEventRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/events", d.instrument("events.list", hErr(d.eventsListH)))
	mux.HandleFunc("GET /api/v1/events/stream", d.instrument("events.stream", hErr(d.eventsStreamH)))
	mux.HandleFunc("GET /api/v1/events/types", d.instrument("events.types", hErr(d.eventsTypesH)))
	mux.HandleFunc("GET /api/v1/events/log", d.instrument("events.log", hErr(d.eventsLogH)))
	mux.HandleFunc("POST /api/v1/events/subscriptions", d.instrument("events.subscriptions.create", hErr(d.eventsSubscriptionCreateH)))
	mux.HandleFunc("GET /api/v1/events/subscriptions", d.instrument("events.subscriptions.list", hErr(d.eventsSubscriptionListH)))
	mux.HandleFunc("GET /api/v1/events/subscriptions/{id}", d.instrument("events.subscriptions.get", hErr(d.eventsSubscriptionGetH)))
	mux.HandleFunc("PUT /api/v1/events/subscriptions/{id}", d.instrument("events.subscriptions.update", hErr(d.eventsSubscriptionUpdateH)))
	mux.HandleFunc("DELETE /api/v1/events/subscriptions/{id}", d.instrument("events.subscriptions.delete", hErr(d.eventsSubscriptionDeleteH)))
	mux.HandleFunc("POST /api/v1/events/subscriptions/{id}/ack", d.instrument("events.subscriptions.ack", hErr(d.eventsSubscriptionAckH)))
	mux.HandleFunc("POST /api/v1/events/subscriptions/{id}/replay", d.instrument("events.subscriptions.replay", hErr(d.eventsSubscriptionReplayH)))
	mux.HandleFunc("GET /api/v1/events/subscriptions/{id}/deliveries", d.instrument("events.subscriptions.deliveries", hErr(d.eventsSubscriptionDeliveriesH)))
	mux.HandleFunc("POST /api/v1/events/subscriptions/{id}/deliveries/{eventId}/retry", d.instrument("events.subscriptions.delivery_retry", hErr(d.eventsDeliveryRetryH)))
}

func queryListParam(r *http.Request, name string) []string {
	raw := r.URL.Query()[name]
	if len(raw) == 0 {
		return nil
	}
	var out []string
	for _, entry := range raw {
		for _, part := range strings.Split(entry, ",") {
			part = strings.TrimSpace(part)
			if part != "" {
				out = append(out, part)
			}
		}
	}
	return out
}

func eventReadOptionsFromRequest(r *http.Request) (events.ReadOptions, error) {
	opts := events.ReadOptions{
		Cursor:      strings.TrimSpace(r.URL.Query().Get("cursor")),
		From:        strings.TrimSpace(r.URL.Query().Get("from")),
		Workspace:   strings.TrimSpace(r.URL.Query().Get("workspace")),
		Environment: strings.TrimSpace(r.URL.Query().Get("environment")),
		Filter: client.EventFilter{
			Types:     queryListParam(r, "types"),
			Subjects:  queryListParam(r, "subjects"),
			Repos:     queryListParam(r, "repos"),
			Pipelines: queryListParam(r, "pipelines"),
		},
	}
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > 1000 {
			return opts, fmt.Errorf("limit must be an integer 1..1000")
		}
		opts.Limit = n
	}
	if err := events.ValidateFilter(&opts.Filter); err != nil {
		return opts, err
	}
	return opts, nil
}

type eventErrorBody struct {
	Error                 string `json:"error"`
	Code                  string `json:"code"`
	OldestAvailableSeq    *int64 `json:"oldestAvailableSeq,omitempty"`
	OldestAvailableCursor string `json:"oldestAvailableCursor,omitempty"`
}

func writeEventError(w http.ResponseWriter, status int, code, msg string, oldestSeq *int64, oldestCursor string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(eventErrorBody{
		Error:                 msg,
		Code:                  code,
		OldestAvailableSeq:    oldestSeq,
		OldestAvailableCursor: oldestCursor,
	})
}

// writeEventErrorIfCursor maps cursor/retention errors to their stable
// HTTP status codes and additive retention metadata. Returns true when the
// error was written.
func writeEventErrorIfCursor(w http.ResponseWriter, err error) bool {
	if err == nil {
		return false
	}
	var expired *events.ExpiredCursorError
	if errors.As(err, &expired) {
		seq := expired.OldestSeq
		writeEventError(w, http.StatusGone, "cursor_expired", err.Error(), &seq, expired.OldestAvailableCursor)
		return true
	}
	if errors.Is(err, events.ErrCursorEpochMismatch) {
		writeEventError(w, http.StatusConflict, "cursor_epoch_mismatch", err.Error(), nil, "")
		return true
	}
	if errors.Is(err, events.ErrInvalidCursor) {
		writeEventError(w, http.StatusBadRequest, "invalid_cursor", err.Error(), nil, "")
		return true
	}
	return false
}

func (d *daemon) eventsListH(w http.ResponseWriter, r *http.Request) error {
	opts, err := eventReadOptionsFromRequest(r)
	if err != nil {
		if writeEventErrorIfCursor(w, err) {
			return nil
		}
		return err
	}
	l, err := d.eventLog()
	if err != nil {
		return err
	}
	if l == nil {
		return fmt.Errorf("event log unavailable")
	}
	page, err := events.ReadPage(l, opts)
	if err != nil {
		if writeEventErrorIfCursor(w, err) {
			return nil
		}
		return err
	}
	writeJSON(w, page)
	return nil
}

func (d *daemon) eventsTypesH(w http.ResponseWriter, r *http.Request) error {
	writeJSON(w, events.RegistryDocument())
	return nil
}

func (d *daemon) eventsLogH(w http.ResponseWriter, r *http.Request) error {
	info, err := d.eventLogInfo()
	if err != nil {
		return err
	}
	writeJSON(w, info)
	return nil
}

func parseLastEventID(raw string) (cursor, from string, err error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", "", nil
	}
	switch {
	case strings.HasPrefix(raw, "sme1_"):
		return raw, "", nil
	case strings.HasPrefix(raw, "evt-"):
		return "", "event:" + raw, nil
	default:
		if _, perr := strconv.ParseInt(raw, 10, 64); perr == nil {
			return "", "seq:" + raw, nil
		}
		return "", "", fmt.Errorf("%w: invalid Last-Event-ID", events.ErrInvalidCursor)
	}
}

func (d *daemon) eventsStreamH(w http.ResponseWriter, r *http.Request) error {
	l, err := d.eventLog()
	if err != nil {
		return err
	}
	if l == nil {
		return fmt.Errorf("event log unavailable")
	}
	opts, err := eventReadOptionsFromRequest(r)
	if err != nil {
		if writeEventErrorIfCursor(w, err) {
			return nil
		}
		return err
	}
	if opts.Cursor == "" && opts.From == "" {
		if last := r.Header.Get("Last-Event-ID"); last != "" {
			c, f, perr := parseLastEventID(last)
			if perr != nil {
				if writeEventErrorIfCursor(w, perr) {
					return nil
				}
				return perr
			}
			opts.Cursor = c
			opts.From = f
		}
	}
	opts.Limit = 1000
	first, err := events.ReadPage(l, opts)
	if err != nil {
		if writeEventErrorIfCursor(w, err) {
			return nil
		}
		return err
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		return fmt.Errorf("streaming unsupported")
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache, no-transform")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	if rc := http.NewResponseController(w); rc != nil {
		_ = rc.SetWriteDeadline(time.Time{})
		_ = rc.SetReadDeadline(time.Time{})
	}
	writeSSE := func(page events.Page) error {
		for _, ev := range page.Events {
			payload, merr := json.Marshal(ev)
			if merr != nil {
				return merr
			}
			if _, werr := fmt.Fprintf(w, "id: %s\nevent: %s\ndata: %s\n\n", ev.ID, ev.Type, payload); werr != nil {
				return werr
			}
		}
		if len(page.Events) > 0 {
			flusher.Flush()
		}
		return nil
	}
	if err := writeSSE(first); err != nil {
		return nil
	}
	cursor := first.NextCursor
	page := first
	for page.HasMore {
		next, rerr := events.ReadPage(l, events.ReadOptions{
			Cursor:      cursor,
			Filter:      opts.Filter,
			Workspace:   opts.Workspace,
			Environment: opts.Environment,
			Limit:       1000,
		})
		if rerr != nil {
			emitStreamError(w, flusher, rerr)
			return nil
		}
		if err := writeSSE(next); err != nil {
			return nil
		}
		page = next
		cursor = next.NextCursor
	}
	poll := time.NewTicker(100 * time.Millisecond)
	defer poll.Stop()
	heartbeat := time.NewTicker(eventStreamHeartbeat)
	defer heartbeat.Stop()
	for {
		select {
		case <-r.Context().Done():
			return nil
		case <-heartbeat.C:
			if _, werr := io.WriteString(w, ": keepalive\n\n"); werr != nil {
				return nil
			}
			flusher.Flush()
		case <-poll.C:
			next, rerr := events.ReadPage(l, events.ReadOptions{
				Cursor:      cursor,
				Filter:      opts.Filter,
				Workspace:   opts.Workspace,
				Environment: opts.Environment,
				Limit:       100,
			})
			if rerr != nil {
				emitStreamError(w, flusher, rerr)
				return nil
			}
			if len(next.Events) > 0 {
				if werr := writeSSE(next); werr != nil {
					return nil
				}
			}
			cursor = next.NextCursor
		}
	}
}

func emitStreamError(w io.Writer, flusher http.Flusher, err error) {
	code := "stream_error"
	status := 0
	var expired *events.ExpiredCursorError
	extra := map[string]any{"error": err.Error(), "code": code}
	if errors.As(err, &expired) {
		extra["code"] = "cursor_expired"
		extra["oldestAvailableSeq"] = expired.OldestSeq
		extra["oldestAvailableCursor"] = expired.OldestAvailableCursor
	} else if errors.Is(err, events.ErrCursorEpochMismatch) {
		extra["code"] = "cursor_epoch_mismatch"
	} else if errors.Is(err, events.ErrInvalidCursor) {
		extra["code"] = "invalid_cursor"
	}
	_ = status
	payload, _ := json.Marshal(extra)
	_, _ = fmt.Fprintf(w, "event: error\ndata: %s\n\n", payload)
	flusher.Flush()
}

func decodeEventSubscriptionStrict(raw []byte) (client.EventSubscription, map[string]bool, error) {
	var sub client.EventSubscription
	present := map[string]bool{}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return sub, present, fmt.Errorf("invalid subscription body: %w", err)
	}
	for k := range fields {
		present[k] = true
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&sub); err != nil {
		return sub, present, fmt.Errorf("invalid subscription body: %w", err)
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return sub, present, fmt.Errorf("invalid subscription body: unexpected trailing data")
	}
	return sub, present, nil
}

func (d *daemon) eventsSubscriptionCreateH(w http.ResponseWriter, r *http.Request) error {
	raw, err := readBody(r.Body, 1<<20)
	if err != nil {
		return fmt.Errorf("read subscription: %w", err)
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return fmt.Errorf("subscription body is empty")
	}
	sub, present, err := decodeEventSubscriptionStrict(raw)
	if err != nil {
		return err
	}
	key := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	if key == "" {
		key = strings.TrimSpace(sub.IdempotencyKey)
	}
	out, err := d.createEventSubscription(sub, present, key)
	if err != nil {
		if writeEventErrorIfCursor(w, err) {
			return nil
		}
		var statusErr *apiStatusError
		if errors.As(err, &statusErr) {
			return err
		}
		var expired *events.ExpiredCursorError
		if errors.As(err, &expired) {
			return nil
		}
		return err
	}
	writeJSON(w, out)
	return nil
}

func (d *daemon) eventsSubscriptionListH(w http.ResponseWriter, r *http.Request) error {
	out, err := d.listEventSubscriptions()
	if err != nil {
		return err
	}
	writeJSON(w, out)
	return nil
}

func (d *daemon) eventsSubscriptionGetH(w http.ResponseWriter, r *http.Request) error {
	out, err := d.getEventSubscription(r.PathValue("id"))
	if err != nil {
		return err
	}
	writeJSON(w, out)
	return nil
}

func (d *daemon) eventsSubscriptionUpdateH(w http.ResponseWriter, r *http.Request) error {
	raw, err := readBody(r.Body, 1<<20)
	if err != nil {
		return fmt.Errorf("read subscription: %w", err)
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return fmt.Errorf("subscription body is empty")
	}
	sub, present, err := decodeEventSubscriptionStrict(raw)
	if err != nil {
		return err
	}
	out, err := d.updateEventSubscription(r.PathValue("id"), sub, present)
	if err != nil {
		if writeEventErrorIfCursor(w, err) {
			return nil
		}
		return err
	}
	writeJSON(w, out)
	return nil
}

func (d *daemon) eventsSubscriptionDeleteH(w http.ResponseWriter, r *http.Request) error {
	out, err := d.deleteEventSubscription(r.PathValue("id"))
	if err != nil {
		return err
	}
	writeJSON(w, out)
	return nil
}

func (d *daemon) eventsSubscriptionAckH(w http.ResponseWriter, r *http.Request) error {
	raw, err := readBody(r.Body, 1<<20)
	if err != nil {
		return fmt.Errorf("read ack body: %w", err)
	}
	var body client.EventAckRequest
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil {
		return fmt.Errorf("invalid ack body: %w", err)
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return fmt.Errorf("invalid ack body: unexpected trailing data")
	}
	out, err := d.ackEventSubscription(r.PathValue("id"), body.Cursor)
	if err != nil {
		if writeEventErrorIfCursor(w, err) {
			return nil
		}
		return err
	}
	writeJSON(w, out)
	return nil
}

func (d *daemon) eventsSubscriptionReplayH(w http.ResponseWriter, r *http.Request) error {
	raw, err := readBody(r.Body, 1<<20)
	if err != nil {
		return fmt.Errorf("read replay body: %w", err)
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return fmt.Errorf("replay body is empty")
	}
	var body client.EventReplayRequest
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil {
		return fmt.Errorf("invalid replay body: %w", err)
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return fmt.Errorf("invalid replay body: unexpected trailing data")
	}
	out, err := d.replayEventSubscription(r.PathValue("id"), body)
	if err != nil {
		if writeEventErrorIfCursor(w, err) {
			return nil
		}
		return err
	}
	writeJSON(w, out)
	return nil
}

func (d *daemon) eventsSubscriptionDeliveriesH(w http.ResponseWriter, r *http.Request) error {
	limit := 0
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > 1000 {
			return fmt.Errorf("limit must be an integer 1..1000")
		}
		limit = n
	}
	out, err := d.listEventDeliveries(r.PathValue("id"), limit)
	if err != nil {
		return err
	}
	writeJSON(w, out)
	return nil
}

func (d *daemon) eventsDeliveryRetryH(w http.ResponseWriter, r *http.Request) error {
	raw, err := readBody(r.Body, 1<<20)
	if err != nil {
		return fmt.Errorf("read retry body: %w", err)
	}
	var body struct {
		MaxAttempts int `json:"maxAttempts,omitempty"`
	}
	if len(bytes.TrimSpace(raw)) > 0 {
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&body); err != nil {
			return fmt.Errorf("invalid retry body: %w", err)
		}
		var trailing any
		if err := dec.Decode(&trailing); err != io.EOF {
			return fmt.Errorf("invalid retry body: unexpected trailing data")
		}
	}
	out, err := d.retryEventDelivery(r.PathValue("id"), r.PathValue("eventId"), body.MaxAttempts)
	if err != nil {
		return err
	}
	writeJSON(w, out)
	return nil
}
