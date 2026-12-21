package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"sandman/client"
	"sandman/internal/events"
	"sandman/internal/stateinventory"
	"sandman/internal/store"
)

func newEventTestDaemon(state string) *daemon {
	d := &daemon{
		state:   state,
		name:    "events-test",
		store:   store.New(state),
		hosts:   newHostRegistry(time.Minute),
		running: map[string]*runningJob{},
	}
	d.runtime()
	return d
}

func emitTestEvent(t *testing.T, d *daemon, typ string, subject events.Subject, data map[string]any, key string) events.Envelope {
	t.Helper()
	env, err := d.appendDurableEvent(events.Emission{
		Type:           typ,
		OccurredAt:     time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC),
		Subject:        subject,
		Data:           data,
		IdempotencyKey: key,
	})
	if err != nil {
		t.Fatalf("append %s: %v", typ, err)
	}
	return env
}

func emitJobFailure(t *testing.T, d *daemon, id, reason string) events.Envelope {
	return emitTestEvent(t, d, "job.failure",
		events.Subject{Kind: "job", ID: id, Pipeline: "pipe", JobID: id},
		map[string]any{
			"jobId": id, "pipeline": "pipe", "state": "failure", "reason": reason,
			"datums": map[string]any{"total": 1, "processed": 0, "failed": 1},
		},
		"job:"+id+":failure")
}

func emitBackupEvent(t *testing.T, d *daemon, id string) events.Envelope {
	return emitTestEvent(t, d, "backup.success",
		events.Subject{Kind: "backup", ID: id},
		map[string]any{"status": "success", "startedAt": "2026-12-21T00:00:00Z"},
		"backup:"+id+":success")
}

func emitNotificationTestEvent(t *testing.T, d *daemon, id string) events.Envelope {
	return emitTestEvent(t, d, "notification.test",
		events.Subject{Kind: "notification", ID: id},
		map[string]any{"eventType": "notification.test", "reason": "test"},
		"notification:"+id)
}

func emitBackupFailure(t *testing.T, d *daemon, id string) events.Envelope {
	return emitTestEvent(t, d, "backup.failure",
		events.Subject{Kind: "backup", ID: id},
		map[string]any{"status": "failed", "startedAt": "2026-12-21T00:00:00Z", "reason": "disk full"},
		"backup:"+id+":failure")
}

func emitJobSkipped(t *testing.T, d *daemon, id string) events.Envelope {
	return emitTestEvent(t, d, "job.skipped",
		events.Subject{Kind: "job", ID: id, Pipeline: "pipe", JobID: id},
		map[string]any{"jobId": id, "pipeline": "pipe", "state": "skipped", "datums": map[string]any{"total": 1}},
		"job:"+id+":skipped")
}

func basicAuthRequest(t *testing.T, method, url, body, user, pass string) (*http.Response, []byte) {
	t.Helper()
	var rdr io.Reader
	if body != "" {
		rdr = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, url, rdr)
	if err != nil {
		t.Fatal(err)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if user != "" {
		req.SetBasicAuth(user, pass)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	return resp, raw
}

func decodeJSONBody(t *testing.T, raw []byte, out any) {
	t.Helper()
	if err := json.Unmarshal(raw, out); err != nil {
		t.Fatalf("decode %s: %v", raw, err)
	}
}

func TestEventsAPIReadReplayCursorAuthAndRegistry(t *testing.T) {
	state := t.TempDir()
	d := newEventTestDaemon(state)
	d.auth = authConfig{User: "ops", Password: "pw-event-sentinel"}
	// Five events: seq1 backup, seq2 notification, seq3 job.failure, seq4 job failure, seq5 backup.
	evs := []events.Envelope{
		emitBackupEvent(t, d, "b1"),
		emitNotificationTestEvent(t, d, "n1"),
		emitJobFailure(t, d, "j1", "one"),
		emitJobFailure(t, d, "j2", "two"),
		emitBackupEvent(t, d, "b2"),
	}
	srv := httptest.NewServer(d.apiHandler())
	defer srv.Close()

	// Auth is enforced for every new endpoint.
	resp, _ := basicAuthRequest(t, http.MethodGet, srv.URL+"/api/v1/events", "", "", "")
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated events = %d, want 401", resp.StatusCode)
	}
	if resp.Header.Get("WWW-Authenticate") == "" {
		t.Fatal("401 missing WWW-Authenticate")
	}
	resp, _ = basicAuthRequest(t, http.MethodGet, srv.URL+"/api/v1/events", "", "ops", "wrong")
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("wrong password events = %d, want 401", resp.StatusCode)
	}

	cli := client.New(strings.TrimPrefix(srv.URL, "http://"), client.WithBasicAuth("ops", "pw-event-sentinel"))
	// Default tail returns no historical events but a head cursor.
	tail, err := cli.ListEvents(client.EventListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(tail.Events) != 0 || tail.HeadSeq != 5 || tail.NextCursor == "" || tail.HasMore {
		t.Fatalf("default tail page = %+v", tail)
	}
	// Beginning pagination: limit=2 yields pages of 2,2,1 in ascending order.
	p1, err := cli.ListEvents(client.EventListOptions{From: "beginning", Limit: 2})
	if err != nil {
		t.Fatal(err)
	}
	if len(p1.Events) != 2 || !p1.HasMore || p1.Events[0].Seq != 1 || p1.Events[1].Seq != 2 ||
		p1.SchemaVersion != events.SchemaVersion || p1.LogID == "" || p1.Epoch < 1 {
		t.Fatalf("page 1 = %+v", p1)
	}
	p2, err := cli.ListEvents(client.EventListOptions{Cursor: p1.NextCursor, Limit: 2})
	if err != nil {
		t.Fatal(err)
	}
	if len(p2.Events) != 2 || !p2.HasMore || p2.Events[0].Seq != 3 || p2.Events[1].Seq != 4 {
		t.Fatalf("page 2 = %+v", p2)
	}
	p3, err := cli.ListEvents(client.EventListOptions{Cursor: p2.NextCursor, Limit: 2})
	if err != nil {
		t.Fatal(err)
	}
	if len(p3.Events) != 1 || p3.HasMore || p3.Events[0].ID != evs[4].ID {
		t.Fatalf("page 3 = %+v", p3)
	}
	// Filtered read binds its cursor to the filter; changing filters fails explicitly.
	filterOpts := client.EventListOptions{From: "beginning", Types: []string{"job.*"}, Limit: 1}
	fp, err := cli.ListEvents(filterOpts)
	if err != nil {
		t.Fatal(err)
	}
	if len(fp.Events) != 1 || fp.Events[0].Type != "job.failure" || !fp.HasMore {
		t.Fatalf("filtered page = %+v", fp)
	}
	if _, err := cli.ListEvents(client.EventListOptions{Cursor: fp.NextCursor, Types: []string{"backup.success"}}); err == nil {
		t.Fatal("cursor accepted with a changed filter")
	} else {
		var apiErr *client.Error
		if !errors.As(err, &apiErr) || apiErr.Status != 400 || apiErr.Code != "invalid_cursor" {
			t.Fatalf("filter mismatch error = %#v", err)
		}
	}
	fp2, err := cli.ListEvents(client.EventListOptions{Cursor: fp.NextCursor, Types: []string{"job.*"}, Limit: 5})
	if err != nil {
		t.Fatal(err)
	}
	if len(fp2.Events) != 1 || fp2.Events[0].Seq != 4 {
		t.Fatalf("filtered continuation = %+v", fp2)
	}
	// from=seq and from=event are exclusive; an event id resumes after it.
	seqPage, err := cli.ListEvents(client.EventListOptions{From: "seq:3"})
	if err != nil {
		t.Fatal(err)
	}
	if len(seqPage.Events) != 2 || seqPage.Events[0].Seq != 4 {
		t.Fatalf("from seq:3 = %+v", seqPage)
	}
	evPage, err := cli.ListEvents(client.EventListOptions{From: "event:" + evs[1].ID})
	if err != nil {
		t.Fatal(err)
	}
	if len(evPage.Events) != 3 || evPage.Events[0].Seq != 3 {
		t.Fatalf("from event = %+v", evPage)
	}
	// New events after a head cursor are read by that cursor.
	headCursor := tail.NextCursor
	emitBackupEvent(t, d, "b3")
	afterHead, err := cli.ListEvents(client.EventListOptions{Cursor: headCursor})
	if err != nil {
		t.Fatal(err)
	}
	if len(afterHead.Events) != 1 || afterHead.Events[0].Seq != 6 {
		t.Fatalf("after head cursor = %+v", afterHead)
	}
	// Malformed cursor and invalid query params.
	if _, err := cli.ListEvents(client.EventListOptions{Cursor: "bogus"}); err == nil {
		t.Fatal("malformed cursor accepted")
	} else {
		var apiErr *client.Error
		if !errors.As(err, &apiErr) || apiErr.Status != 400 || apiErr.Code != "invalid_cursor" {
			t.Fatalf("malformed cursor error = %#v", err)
		}
	}
	resp, raw := basicAuthRequest(t, http.MethodGet, srv.URL+"/api/v1/events?limit=9999", "", "ops", "pw-event-sentinel")
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("bad limit = %d %s", resp.StatusCode, raw)
	}

	// Type registry and log diagnostics.
	types, err := cli.EventTypes()
	if err != nil {
		t.Fatal(err)
	}
	if types.SchemaVersion != 1 || len(types.Types) < 30 {
		t.Fatalf("event types = %+v", types)
	}
	foundJobFailure := false
	for _, td := range types.Types {
		if td.Type == "job.failure" && td.TypeVersion == 1 && len(td.Fields) > 0 {
			foundJobFailure = true
		}
	}
	if !foundJobFailure {
		t.Fatal("registry missing job.failure metadata")
	}
	logInfo, err := cli.EventLog()
	if err != nil {
		t.Fatal(err)
	}
	if logInfo.LogID != p1.LogID || logInfo.Epoch != 1 || logInfo.HeadSeq != 6 || logInfo.OldestSeq != 1 ||
		logInfo.SegmentCount < 1 || logInfo.RetentionPolicy.MaxAge != "168h" {
		t.Fatalf("event log info = %+v", logInfo)
	}

	// Cross-log cursor is rejected as invalid_cursor.
	otherState := t.TempDir()
	other := newEventTestDaemon(otherState)
	emitBackupEvent(t, other, "o1")
	otherSrv := httptest.NewServer(other.apiHandler())
	defer otherSrv.Close()
	otherCli := client.New(strings.TrimPrefix(otherSrv.URL, "http://"))
	if _, err := otherCli.ListEvents(client.EventListOptions{Cursor: p1.NextCursor}); err == nil {
		t.Fatal("cross-log cursor accepted")
	} else {
		var apiErr *client.Error
		if !errors.As(err, &apiErr) || apiErr.Status != 400 || apiErr.Code != "invalid_cursor" {
			t.Fatalf("cross-log cursor error = %#v", err)
		}
	}

	// Epoch bump invalidates cursors with explicit 409 cursor_epoch_mismatch.
	metaPath := filepath.Join(state, stateinventory.RootEvents, "meta.json")
	rawMeta, err := os.ReadFile(metaPath)
	if err != nil {
		t.Fatal(err)
	}
	var metaMap map[string]any
	if err := json.Unmarshal(rawMeta, &metaMap); err != nil {
		t.Fatal(err)
	}
	metaMap["epoch"] = 2
	newMeta, _ := json.MarshalIndent(metaMap, "", "  ")
	if err := os.WriteFile(metaPath, newMeta, 0o600); err != nil {
		t.Fatal(err)
	}
	epochDaemon := newEventTestDaemon(state)
	epochSrv := httptest.NewServer(epochDaemon.apiHandler())
	defer epochSrv.Close()
	epochCli := client.New(strings.TrimPrefix(epochSrv.URL, "http://"))
	if _, err := epochCli.ListEvents(client.EventListOptions{Cursor: headCursor}); err == nil {
		t.Fatal("wrong-epoch cursor accepted")
	} else {
		var apiErr *client.Error
		if !errors.As(err, &apiErr) || apiErr.Status != 409 || apiErr.Code != "cursor_epoch_mismatch" {
			t.Fatalf("epoch mismatch error = %#v", err)
		}
	}
}

func TestEventsCursorExpiredRetentionMetadata(t *testing.T) {
	state := t.TempDir()
	d := newEventTestDaemon(state)
	evs := []events.Envelope{
		emitBackupEvent(t, d, "r1"),
		emitBackupEvent(t, d, "r2"),
		emitBackupEvent(t, d, "r3"),
	}
	expiring, err := d.createEventSubscription(client.EventSubscription{
		SchemaVersion: 1,
		Name:          "expire-watch",
		Enabled:       true,
		Filter:        client.EventFilter{Types: []string{"backup.success"}},
		Delivery:      client.EventDeliveryConfig{Mode: "pull"},
		From:          "beginning",
	}, map[string]bool{"enabled": true}, "")
	if err != nil {
		t.Fatal(err)
	}
	seg := filepath.Join(state, stateinventory.RootEvents, "segments", "0000000000000001.jsonl")
	raw, err := os.ReadFile(seg)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) < 3 {
		t.Fatalf("segment lines = %d", len(lines))
	}
	// Keep only the seq-3 event (r3); retention floor becomes 3.
	if err := os.WriteFile(seg, []byte(lines[2]+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	d2 := newEventTestDaemon(state)
	srv := httptest.NewServer(d2.apiHandler())
	defer srv.Close()
	cli := client.New(strings.TrimPrefix(srv.URL, "http://"))
	// A retained cursor for the old floor is rejected with oldest metadata.
	oldCursor := events.EncodeCursor(events.Meta{SchemaVersion: 1, LogID: "log-wrong", Epoch: 1}, 0, "")
	_ = oldCursor
	// Fetch log metadata to construct a same-log cursor at seq 0.
	info, err := cli.EventLog()
	if err != nil {
		t.Fatal(err)
	}
	meta, err := events.Open(filepath.Join(state, stateinventory.RootEvents))
	if err != nil {
		t.Fatal(err)
	}
	realMeta, err := meta.Meta()
	if err != nil {
		t.Fatal(err)
	}
	if info.OldestSeq != 3 || realMeta.HeadSeq != 3 {
		t.Fatalf("oldest/head after prune = %+v %+v", info, realMeta)
	}
	expiredCursor := events.EncodeCursor(realMeta, 0, "")
	rawReq, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/v1/events?cursor="+expiredCursor, nil)
	resp, err := http.DefaultClient.Do(rawReq)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusGone {
		t.Fatalf("expired cursor status = %d %s", resp.StatusCode, body)
	}
	var errBody struct {
		Error                 string `json:"error"`
		Code                  string `json:"code"`
		OldestAvailableSeq    int64  `json:"oldestAvailableSeq"`
		OldestAvailableCursor string `json:"oldestAvailableCursor"`
	}
	decodeJSONBody(t, body, &errBody)
	if errBody.Code != "cursor_expired" || errBody.OldestAvailableSeq != 3 || errBody.OldestAvailableCursor == "" {
		t.Fatalf("expired body = %+v", errBody)
	}
	// Client surfaces the metadata.
	_, err = cli.ListEvents(client.EventListOptions{Cursor: expiredCursor})
	var apiErr *client.Error
	if !errors.As(err, &apiErr) || apiErr.Status != 410 || apiErr.Code != "cursor_expired" ||
		apiErr.OldestAvailableSeq != 3 || apiErr.OldestAvailableCursor == "" {
		t.Fatalf("client expired error = %#v", err)
	}
	// from=beginning starts at the retained floor with truncatedReplay.
	page, err := cli.ListEvents(client.EventListOptions{From: "beginning"})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Events) != 1 || page.Events[0].ID != evs[2].ID || !page.TruncatedReplay ||
		page.Retention.OldestSeq != 3 {
		t.Fatalf("truncated beginning page = %+v", page)
	}
	// Subscription behind the retained floor inspects as expired with the
	// same floor metadata and emits event.subscription.expired (never resets).
	expiredSub, err := cli.GetEventSubscription(expiring.ID)
	if err != nil {
		t.Fatal(err)
	}
	if expiredSub.State != "expired" || expiredSub.Reason != "cursor_expired" ||
		expiredSub.OldestAvailableSeq != 3 || expiredSub.OldestAvailableCursor == "" {
		t.Fatalf("expired subscription = %+v", expiredSub)
	}
	foundExpiredEvent := false
	for _, ev := range d2.eventLogEventsForTest(t) {
		if ev.Type == "event.subscription.expired" && ev.Subject.ID == expiring.ID {
			foundExpiredEvent = true
		}
	}
	if !foundExpiredEvent {
		t.Fatal("event.subscription.expired was not emitted")
	}
	// SSE stream also rejects an expired cursor before switching protocols.
	streamReq, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/v1/events/stream?cursor="+expiredCursor, nil)
	streamResp, err := http.DefaultClient.Do(streamReq)
	if err != nil {
		t.Fatal(err)
	}
	streamBody, _ := io.ReadAll(streamResp.Body)
	streamResp.Body.Close()
	if streamResp.StatusCode != http.StatusGone || !strings.Contains(string(streamBody), "cursor_expired") {
		t.Fatalf("expired stream = %d %s", streamResp.StatusCode, streamBody)
	}
}

type eventSSEEvent struct {
	ID   string
	Type string
	Env  events.Envelope
}

type eventSSEReader struct {
	body   io.ReadCloser
	reader *bufio.Reader
}

func openSSE(t *testing.T, ctx context.Context, url, user, pass, lastEventID string) (*eventSSEReader, *http.Response) {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Accept", "text/event-stream")
	if user != "" {
		req.SetBasicAuth(user, pass)
	}
	if lastEventID != "" {
		req.Header.Set("Last-Event-ID", lastEventID)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		t.Fatalf("SSE status = %d %s", resp.StatusCode, body)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		resp.Body.Close()
		t.Fatalf("SSE content-type = %q", ct)
	}
	return &eventSSEReader{body: resp.Body, reader: bufio.NewReader(resp.Body)}, resp
}

func (s *eventSSEReader) next(t *testing.T, deadline time.Duration) eventSSEEvent {
	t.Helper()
	type result struct {
		ev  eventSSEEvent
		err error
	}
	ch := make(chan result, 1)
	go func() {
		var frame struct {
			id, event string
			data      []string
		}
		for {
			line, err := s.reader.ReadString('\n')
			if err != nil {
				ch <- result{err: err}
				return
			}
			line = strings.TrimRight(line, "\r\n")
			if line == "" {
				if frame.data == nil {
					continue
				}
				var env events.Envelope
				if jerr := json.Unmarshal([]byte(strings.Join(frame.data, "\n")), &env); jerr != nil {
					ch <- result{err: jerr}
					return
				}
				ch <- result{ev: eventSSEEvent{ID: frame.id, Type: frame.event, Env: env}}
				return
			}
			if strings.HasPrefix(line, ":") {
				continue
			}
			field, value, _ := strings.Cut(line, ":")
			value = strings.TrimPrefix(value, " ")
			switch field {
			case "id":
				frame.id = value
			case "event":
				frame.event = value
			case "data":
				frame.data = append(frame.data, value)
			}
		}
	}()
	select {
	case r := <-ch:
		if r.err != nil {
			t.Fatalf("read SSE event: %v", r.err)
		}
		return r.ev
	case <-time.After(deadline):
		t.Fatalf("timed out waiting for SSE event")
		return eventSSEEvent{}
	}
}

func TestEventsSSEStreamBacklogLiveAndReconnect(t *testing.T) {
	state := t.TempDir()
	d := newEventTestDaemon(state)
	d.auth = authConfig{User: "ops", Password: "pw-sse-sentinel"}
	evs := []events.Envelope{
		emitJobFailure(t, d, "sse-1", "first"),
		emitJobFailure(t, d, "sse-2", "second"),
		emitBackupEvent(t, d, "skip-backup"),
	}
	srv := httptest.NewServer(d.apiHandler())
	defer srv.Close()

	// Authentication required for SSE.
	resp, _ := basicAuthRequest(t, http.MethodGet, srv.URL+"/api/v1/events/stream", "", "", "")
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated SSE = %d, want 401", resp.StatusCode)
	}

	ctx1, cancel1 := context.WithCancel(context.Background())
	sr, _ := openSSE(t, ctx1, srv.URL+"/api/v1/events/stream?from=beginning&types=job.failure", "ops", "pw-sse-sentinel", "")
	defer func() {
		cancel1()
		sr.body.Close()
	}()
	e1 := sr.next(t, 3*time.Second)
	e2 := sr.next(t, 3*time.Second)
	if e1.ID != evs[0].ID || e1.Type != "job.failure" || e1.Env.Seq != 1 {
		t.Fatalf("SSE event 1 = %+v", e1)
	}
	if e2.ID != evs[1].ID || e2.Env.Seq != 2 {
		t.Fatalf("SSE event 2 = %+v", e2)
	}
	// Live event appended while connected is streamed (filtered log.success skipped).
	ev3 := emitJobFailure(t, d, "sse-3", "live")
	e3 := sr.next(t, 3*time.Second)
	if e3.ID != ev3.ID || e3.Env.Seq != 4 {
		t.Fatalf("live SSE event = %+v (want %s seq 4)", e3, ev3.ID)
	}
	// Non-matching event must not appear; disconnect.
	emitBackupEvent(t, d, "skip-backup-2")
	cancel1()
	sr.body.Close()

	// Events appended while disconnected.
	ev5 := emitJobFailure(t, d, "sse-5", "after-disconnect")
	ev6 := emitJobFailure(t, d, "sse-6", "after-disconnect-2")

	// Reconnect using Last-Event-ID: resumes strictly after the last event,
	// with no duplicates and no gap.
	tail := emitJobFailure(t, d, "sse-tail", "ensure-live")
	ctx2, cancel2 := context.WithCancel(context.Background())
	sr2, _ := openSSE(t, ctx2, srv.URL+"/api/v1/events/stream?types=job.*", "ops", "pw-sse-sentinel", e3.ID)
	defer func() {
		cancel2()
		sr2.body.Close()
	}()
	r1 := sr2.next(t, 3*time.Second)
	r2 := sr2.next(t, 3*time.Second)
	r3 := sr2.next(t, 3*time.Second)
	if r1.ID != ev5.ID || r1.Env.Seq != 6 || r2.ID != ev6.ID || r2.Env.Seq != 7 || r3.ID != tail.ID || r3.Env.Seq != 8 {
		t.Fatalf("reconnected SSE events = %+v %+v %+v", r1, r2, r3)
	}
	cancel2()
	sr2.body.Close()

	// Explicit cursor reconnect also works (cursor exclusive -> after seq 2).
	page, err := client.New(strings.TrimPrefix(srv.URL, "http://"), client.WithBasicAuth("ops", "pw-sse-sentinel")).
		ListEvents(client.EventListOptions{From: "beginning", Types: []string{"job.*"}, Limit: 2})
	if err != nil {
		t.Fatal(err)
	}
	ctx3, cancel3 := context.WithCancel(context.Background())
	sr3, _ := openSSE(t, ctx3, srv.URL+"/api/v1/events/stream?cursor="+page.NextCursor+"&types=job.*", "ops", "pw-sse-sentinel", "")
	defer func() {
		cancel3()
		sr3.body.Close()
	}()
	c1 := sr3.next(t, 3*time.Second)
	if c1.ID != ev3.ID || c1.Env.Seq != 4 {
		t.Fatalf("cursor reconnect first event = %+v", c1)
	}
	cancel3()
	sr3.body.Close()

	// Go client StreamEvents yields the same envelopes and honors auth.
	cli := client.New(strings.TrimPrefix(srv.URL, "http://"), client.WithBasicAuth("ops", "pw-sse-sentinel"))
	streamCtx, streamCancel := context.WithCancel(context.Background())
	stream, err := cli.StreamEvents(streamCtx, client.EventListOptions{From: "beginning", Types: []string{"job.*"}, Limit: 3})
	if err != nil {
		t.Fatal(err)
	}
	got1, err := stream.Next(streamCtx)
	if err != nil || got1.ID != evs[0].ID {
		t.Fatalf("client stream event 1 = %+v err=%v", got1, err)
	}
	got2, err := stream.Next(streamCtx)
	if err != nil || got2.ID != evs[1].ID {
		t.Fatalf("client stream event 2 = %+v err=%v", got2, err)
	}
	streamCancel()
	stream.Close()
}

func TestEventSubscriptionLifecycleAckReplayAndAudit(t *testing.T) {
	state := t.TempDir()
	d := newEventTestDaemon(state)
	// Seed events and capture cursors.
	evs := []events.Envelope{
		emitJobFailure(t, d, "sub-1", "one"),
		emitJobFailure(t, d, "sub-2", "two"),
		emitJobFailure(t, d, "sub-3", "three"),
	}
	_ = evs
	srv := httptest.NewServer(d.apiHandler())
	defer srv.Close()
	cli := client.New(strings.TrimPrefix(srv.URL, "http://"))

	truth := true
	createReq := client.EventSubscription{
		SchemaVersion:    1,
		Name:             "jobs-watch",
		Description:      "watch failures",
		Enabled:          true,
		Filter:           client.EventFilter{Types: []string{"job.*"}, Subjects: []string{"job"}, Pipelines: []string{"pipe"}},
		Delivery:         client.EventDeliveryConfig{Mode: "pull"},
		Retry:            client.EventRetryPolicy{MaxAttempts: 3, InitialBackoff: "100ms", MaxBackoff: "1s"},
		RetentionProtect: &truth,
		From:             "beginning",
	}
	sub, err := cli.CreateEventSubscription(createReq, "create-key-1")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(sub.ID, "sub-") || sub.State != "active" || sub.AcknowledgedCursor == "" ||
		sub.Delivery.Mode != "pull" || sub.Delivery.BatchSize != 100 || sub.Retry.MaxAttempts != 3 ||
		sub.CreatedAt == "" || sub.UpdatedAt == "" {
		t.Fatalf("created subscription = %+v", sub)
	}
	// Idempotent create returns the same resource; conflicting reuse is 409.
	same, err := cli.CreateEventSubscription(createReq, "create-key-1")
	if err != nil || same.ID != sub.ID {
		t.Fatalf("idempotent recreate = %+v err=%v", same, err)
	}
	changed := createReq
	changed.Filter.Types = []string{"backup.success"}
	if _, err := cli.CreateEventSubscription(changed, "create-key-1"); err == nil {
		t.Fatal("idempotency key reuse with different body succeeded")
	} else {
		var apiErr *client.Error
		if !errors.As(err, &apiErr) || apiErr.Status != 409 || apiErr.Code != "idempotency_conflict" {
			t.Fatalf("idempotency conflict = %#v", err)
		}
	}
	// Validation rejects unknown fields, bad URLs/modes/retry bounds, and
	// credential-bearing or non-http URLs.
	invalidBodies := []string{
		`{"schemaVersion":1,"enabled":true,"filter":{},"delivery":{"mode":"pull"},"unknown":1}`,
		`{"schemaVersion":2,"enabled":true,"filter":{},"delivery":{"mode":"pull"}}`,
		`{"schemaVersion":1,"enabled":true,"filter":{},"delivery":{"mode":"webhook"}}`,
		`{"schemaVersion":1,"enabled":true,"filter":{},"delivery":{"mode":"webhook","url":"ftp://x.test/h"}}`,
		`{"schemaVersion":1,"enabled":true,"filter":{},"delivery":{"mode":"webhook","url":"https://user:pass@x.test/h"}}`,
		`{"schemaVersion":1,"enabled":true,"filter":{},"delivery":{"mode":"pull","url":"https://x.test/h"}}`,
		`{"schemaVersion":1,"enabled":true,"filter":{},"delivery":{"mode":"pull"},"retry":{"maxAttempts":21}}`,
		`{"schemaVersion":1,"enabled":true,"filter":{},"delivery":{"mode":"pull"},"retry":{"initialBackoff":"5s","maxBackoff":"1s"}}`,
		`{"schemaVersion":1,"enabled":true,"filter":{},"delivery":{"mode":"pull"},"retry":{"retryOnStatus":["400"]}}`,
		`{"schemaVersion":1,"enabled":true,"filter":{},"delivery":{"mode":"webhook","url":"https://x.test/h","ordering":"ordered","maxParallelism":2}}`,
		`{"schemaVersion":1,"enabled":true,"filter":{},"delivery":{"mode":"webhook","url":"https://x.test/h","secretRef":"bad ref"}}`,
		`{"schemaVersion":1,"enabled":true,"filter":{"types":["job.*"],"subjects":["nope"]},"delivery":{"mode":"pull"}}`,
		`{"schemaVersion":1,"enabled":true,"filter":{},"delivery":{"mode":"pull"}} trailing`,
	}
	for _, body := range invalidBodies {
		resp, raw := basicAuthRequest(t, http.MethodPost, srv.URL+"/api/v1/events/subscriptions", body, "", "")
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("invalid subscription %s = %d %s", body, resp.StatusCode, raw)
		}
	}

	// Created event is in the durable log; the subscription does not list itself twice.
	list, err := cli.ListEventSubscriptions()
	if err != nil {
		t.Fatal(err)
	}
	if list.SchemaVersion != 1 || len(list.Subscriptions) != 1 || list.Subscriptions[0].ID != sub.ID {
		t.Fatalf("subscription list = %+v", list)
	}
	got, err := cli.GetEventSubscription(sub.ID)
	if err != nil || got.ID != sub.ID {
		t.Fatalf("get subscription = %+v err=%v", got, err)
	}
	// Update replaces config while rejecting server-owned changes.
	update := createReq
	update.From = ""
	update.Name = "jobs-watch-v2"
	update.Enabled = false
	update.Filter.Types = []string{"job.failure"}
	updated, err := cli.UpdateEventSubscription(sub.ID, update)
	if err != nil {
		t.Fatal(err)
	}
	if updated.ID != sub.ID || updated.Name != "jobs-watch-v2" || updated.Enabled {
		t.Fatalf("updated subscription = %+v", updated)
	}
	badUpdate := update
	badUpdate.ID = "sub-other"
	if _, err := cli.UpdateEventSubscription(sub.ID, badUpdate); err == nil {
		t.Fatal("update changed server-owned id")
	}
	badAckUpdate := update
	badAckUpdate.AcknowledgedCursor = "sme1_tampered"
	if _, err := cli.UpdateEventSubscription(sub.ID, badAckUpdate); err == nil {
		t.Fatal("update changed server-owned cursor")
	}
	// Re-enable for cursor operations.
	update.Enabled = true
	if _, err := cli.UpdateEventSubscription(sub.ID, update); err != nil {
		t.Fatal(err)
	}

	// Pull cursor ack is monotonic: advance, ignore stale, reject malformed.
	page1, err := cli.ListEvents(client.EventListOptions{From: "beginning", Types: []string{"job.failure"}, Subjects: []string{"job"}, Pipelines: []string{"pipe"}, Limit: 1})
	if err != nil {
		t.Fatal(err)
	}
	if len(page1.Events) != 1 || page1.Events[0].Seq != 1 {
		t.Fatalf("page1 = %+v", page1)
	}
	acked, err := cli.AckEventSubscription(sub.ID, page1.NextCursor)
	if err != nil {
		t.Fatal(err)
	}
	if acked.AcknowledgedCursor != page1.NextCursor {
		t.Fatalf("acked cursor = %q, want %q", acked.AcknowledgedCursor, page1.NextCursor)
	}
	stale, err := cli.AckEventSubscription(sub.ID, sub.AcknowledgedCursor)
	if err != nil {
		t.Fatal(err)
	}
	if stale.AcknowledgedCursor != page1.NextCursor {
		t.Fatalf("stale ack moved cursor backward: %+v", stale)
	}
	if _, err := cli.AckEventSubscription(sub.ID, "garbage"); err == nil {
		t.Fatal("malformed ack cursor accepted")
	}
	// Ack to head.
	headPage, err := cli.ListEvents(client.EventListOptions{From: "head"})
	if err != nil {
		t.Fatal(err)
	}
	// From=head returns an empty page whose cursor is at the current head.
	// Advance by acking the cursor from a full read.
	fullPage, err := cli.ListEvents(client.EventListOptions{From: "beginning", Types: []string{"job.failure"}, Subjects: []string{"job"}, Pipelines: []string{"pipe"}})
	if err != nil {
		t.Fatal(err)
	}
	atHead, err := cli.AckEventSubscription(sub.ID, fullPage.NextCursor)
	if err != nil {
		t.Fatal(err)
	}
	_ = headPage

	// Replay reset: expected cursor mismatch 409, backward without
	// actor/reason 400, explicit backward with audit succeeds.
	if _, err := cli.ReplayEventSubscription(sub.ID, client.EventReplayRequest{
		Cursor: page1.NextCursor, ExpectedCursor: sub.AcknowledgedCursor, Actor: "ops", Reason: "backfill",
	}); err == nil {
		t.Fatal("replay with stale expectedCursor succeeded")
	} else {
		var apiErr *client.Error
		if !errors.As(err, &apiErr) || apiErr.Status != 409 || apiErr.Code != "stale_cursor" {
			t.Fatalf("stale expected cursor err = %#v", err)
		}
	}
	if _, err := cli.ReplayEventSubscription(sub.ID, client.EventReplayRequest{
		Cursor: page1.NextCursor, ExpectedCursor: atHead.AcknowledgedCursor,
	}); err == nil {
		t.Fatal("backward replay without actor/reason succeeded")
	}
	replayed, err := cli.ReplayEventSubscription(sub.ID, client.EventReplayRequest{
		Cursor: page1.NextCursor, ExpectedCursor: atHead.AcknowledgedCursor, Actor: "ops", Reason: "replay window",
	})
	if err != nil {
		t.Fatal(err)
	}
	if replayed.AcknowledgedCursor != page1.NextCursor {
		t.Fatalf("replayed cursor = %q, want %q", replayed.AcknowledgedCursor, page1.NextCursor)
	}
	// Subscription state records the audit replay decision; central audit
	// log contains the replay mutation route.
	subRaw, err := os.ReadFile(filepath.Join(state, stateinventory.RootEvents, "subscriptions", sub.ID+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var persisted map[string]any
	if err := json.Unmarshal(subRaw, &persisted); err != nil {
		t.Fatal(err)
	}
	replay, ok := persisted["lastReplay"].(map[string]any)
	if !ok || replay["actor"] != "ops" || replay["reason"] != "replay window" {
		t.Fatalf("persisted replay audit = %#v", persisted["lastReplay"])
	}
	auditRaw, err := os.ReadFile(filepath.Join(state, "audit", "mutations.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(auditRaw), "/api/v1/events/subscriptions/"+sub.ID+"/replay") {
		t.Fatalf("audit trail missing replay mutation: %s", auditRaw)
	}
	// The subscription created/deleted lifecycle events are durable.
	all := d.eventLogEventsForTest(t)
	seenCreated, seenDeleted := false, false
	for _, ev := range all {
		if ev.Type == "event.subscription.created" && ev.Subject.ID == sub.ID {
			seenCreated = true
		}
		if ev.Type == "event.subscription.deleted" && ev.Subject.ID == sub.ID {
			seenDeleted = true
		}
	}
	if !seenCreated {
		t.Fatal("event.subscription.created was not emitted")
	}
	deleted, err := cli.DeleteEventSubscription(sub.ID)
	if err != nil {
		t.Fatal(err)
	}
	if deleted["state"] != "deleted" {
		t.Fatalf("delete response = %#v", deleted)
	}
	if _, err := cli.GetEventSubscription(sub.ID); err == nil {
		t.Fatal("deleted subscription still readable")
	}
	all = d.eventLogEventsForTest(t)
	for _, ev := range all {
		if ev.Type == "event.subscription.deleted" && ev.Subject.ID == sub.ID {
			seenDeleted = true
		}
	}
	if !seenDeleted {
		t.Fatal("event.subscription.deleted was not emitted")
	}
}

func (d *daemon) eventLogEventsForTest(t *testing.T) []events.Envelope {
	t.Helper()
	l, err := events.Open(filepath.Join(d.state, stateinventory.RootEvents))
	if err != nil {
		t.Fatal(err)
	}
	return l.Events()
}

type webhookCapture struct {
	mu          sync.Mutex
	requests    []webhookRequest
	auth        []string
	body        []string
	idem        []string
	eventHeader []string
}

type webhookRequest struct {
	path  string
	auth  string
	body  string
	idem  string
	event string
}

func (w *webhookCapture) snapshot() []webhookRequest {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]webhookRequest(nil), w.requests...)
}

func TestWebhookDeliveryRetryDedupOrderedDeadAndRestart(t *testing.T) {
	state := t.TempDir()
	const sentinel = "sk-EVENT-WEBHOOK-SENTINEL-4242"
	writeNotificationTestSecret(t, state, "hook-secret", sentinel)
	var calls atomic.Int32
	var orderedCalls atomic.Int32
	var deadCalls atomic.Int32
	var badCalls atomic.Int32
	var retryAfterCalls atomic.Int32
	var deadSucceed atomic.Bool
	cap := &webhookCapture{}
	hook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		cap.mu.Lock()
		cap.requests = append(cap.requests, webhookRequest{
			path: r.URL.Path, auth: r.Header.Get("Authorization"), body: string(body),
			idem: r.Header.Get("Idempotency-Key"), event: r.Header.Get("X-Sandman-Event-Id"),
		})
		cap.mu.Unlock()
		switch r.URL.Path {
		case "/flaky":
			if calls.Add(1) == 1 {
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = fmt.Fprintf(w, "temporary failure token=%s", sentinel)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		case "/ordered":
			if orderedCalls.Add(1) == 1 {
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = io.WriteString(w, "first fails")
				return
			}
			w.WriteHeader(http.StatusNoContent)
		case "/dead":
			deadCalls.Add(1)
			if deadSucceed.Load() {
				w.WriteHeader(http.StatusNoContent)
				return
			}
			http.Error(w, "permanently down "+sentinel, http.StatusServiceUnavailable)
		case "/bad":
			badCalls.Add(1)
			http.Error(w, "bad request", http.StatusBadRequest)
		case "/retryafter":
			if retryAfterCalls.Add(1) == 1 {
				w.Header().Set("Retry-After", "3")
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = io.WriteString(w, "slow down "+sentinel)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer hook.Close()

	d := newEventTestDaemon(state)
	truth := true
	mkSub := func(name, path, secret string, types []string, maxAttempts int, initial, maxBack string, batch int) client.EventSubscription {
		t.Helper()
		sub := cliCreateSubscription(t, d, client.EventSubscription{
			SchemaVersion:    1,
			Name:             name,
			Enabled:          true,
			Filter:           client.EventFilter{Types: types},
			Delivery:         client.EventDeliveryConfig{Mode: "webhook", URL: hook.URL + path, SecretRef: secret, Timeout: "5s", Ordering: "ordered", BatchSize: batch},
			Retry:            client.EventRetryPolicy{MaxAttempts: maxAttempts, InitialBackoff: initial, MaxBackoff: maxBack},
			RetentionProtect: &truth,
		})
		return sub
	}
	flaky := mkSub("flaky", "/flaky", "hook-secret", []string{"job.failure"}, 3, "1s", "4s", 2)
	ordered := mkSub("ordered", "/ordered", "", []string{"notification.test"}, 3, "1s", "4s", 1)
	dead := mkSub("dead", "/dead", "", []string{"backup.failure"}, 2, "1s", "4s", 1)
	bad := mkSub("bad", "/bad", "", []string{"job.skipped"}, 5, "1s", "4s", 1)
	retryAfter := mkSub("retryafter", "/retryafter", "", []string{"backup.success"}, 2, "1s", "10s", 1)
	_ = ordered
	_ = bad
	_ = retryAfter

	t0 := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	// Flaky subscription: 2 failures + 1 non-matching success.
	f1 := emitJobFailure(t, d, "flaky-1", "failed with "+sentinel)
	f2 := emitJobFailure(t, d, "flaky-2", "second")
	emitTestEvent(t, d, "job.success", events.Subject{Kind: "job", ID: "ok-1", Pipeline: "pipe", JobID: "ok-1"},
		map[string]any{"jobId": "ok-1", "pipeline": "pipe", "state": "success", "datums": map[string]any{"total": 1}},
		"job:ok-1:success")
	if n := d.dispatchEventDeliveriesDue(t0); n != 2 {
		t.Fatalf("first dispatch attempted %d deliveries, want 2", n)
	}
	reqs := cap.snapshot()
	if len(reqs) != 1 || reqs[0].path != "/flaky" {
		t.Fatalf("first webhook requests = %+v", reqs)
	}
	if reqs[0].auth != "Bearer "+sentinel {
		t.Fatalf("webhook auth = %q", reqs[0].auth)
	}
	if strings.Contains(reqs[0].body, sentinel) || !strings.Contains(reqs[0].body, "[REDACTED]") {
		t.Fatalf("webhook body leaked/omitted redaction: %s", reqs[0].body)
	}
	if !strings.Contains(reqs[0].body, f1.ID) || !strings.Contains(reqs[0].body, f2.ID) ||
		strings.Contains(reqs[0].body, "job.success") {
		t.Fatalf("webhook batch body = %s", reqs[0].body)
	}
	if reqs[0].idem == "" {
		t.Fatal("webhook missing Idempotency-Key header")
	}
	_, deliveries, err := cliListDeliveries(t, d, flaky.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(deliveries) != 2 {
		t.Fatalf("flaky deliveries = %+v", deliveries)
	}
	for _, del := range deliveries {
		if del.State != "pending" || del.Attempt != 1 || del.LastStatus != 500 ||
			del.NextAttemptAt != t0.Add(time.Second).Format(time.RFC3339Nano) ||
			strings.Contains(del.LastError, sentinel) || !strings.Contains(del.LastError, "[REDACTED]") ||
			del.IdempotencyKey != flaky.ID+":"+del.EventID {
			t.Fatalf("pending flaky delivery = %+v", del)
		}
	}
	// Persisted subscription/deliveries never contain the resolved secret.
	subFile, err := os.ReadFile(filepath.Join(state, stateinventory.RootEvents, "subscriptions", flaky.ID+".json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(subFile), sentinel) || !strings.Contains(string(subFile), `"secretRef": "hook-secret"`) {
		t.Fatalf("subscription persistence leaked secret or lost ref: %s", subFile)
	}
	entries, _ := os.ReadDir(filepath.Join(state, stateinventory.RootEvents, "deliveries"))
	for _, e := range entries {
		raw, _ := os.ReadFile(filepath.Join(state, stateinventory.RootEvents, "deliveries", e.Name()))
		if strings.Contains(string(raw), sentinel) {
			t.Fatalf("delivery file %s leaked secret: %s", e.Name(), raw)
		}
	}

	// Restart mid-retry: persisted attempts/backoff survive; early dispatch
	// does nothing, due dispatch retries with the same idempotency key.
	restarted := newEventTestDaemon(state)
	if n := restarted.dispatchEventDeliveriesDue(t0.Add(500 * time.Millisecond)); n != 0 {
		t.Fatalf("early post-restart dispatch = %d, want 0", n)
	}
	if n := restarted.dispatchEventDeliveriesDue(t0.Add(time.Second)); n != 2 {
		t.Fatalf("due post-restart dispatch = %d, want 2", n)
	}
	reqs = cap.snapshot()
	if len(reqs) != 2 || reqs[1].idem != reqs[0].idem {
		paths := make([]string, 0, len(reqs))
		for _, r := range reqs {
			paths = append(paths, r.path+" idem="+r.idem)
		}
		t.Fatalf("retry requests len=%d %v", len(reqs), paths)
	}
	_, deliveries, err = cliListDeliveries(t, restarted, flaky.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(deliveries) != 2 {
		t.Fatalf("delivered records = %+v", deliveries)
	}
	for _, del := range deliveries {
		if del.State != "delivered" || del.Attempt != 2 || del.LastStatus != 204 || del.DeliveredAt == "" || del.LastError != "" {
			t.Fatalf("delivered record = %+v", del)
		}
	}
	// Re-emitting the same deterministic events does not create new
	// deliveries or HTTP calls, and later dispatches attempt nothing.
	emitJobFailure(t, d, "flaky-1", "failed again")
	if n := restarted.dispatchEventDeliveriesDue(t0.Add(2 * time.Second)); n != 0 {
		t.Fatalf("post-delivery dispatch attempted %d", n)
	}
	if got := len(cap.snapshot()); got != 2 {
		t.Fatalf("duplicate webhook calls = %d, want 2", got)
	}
	// Explicit replay reset re-delivers matching events at-least-once with
	// the same deterministic idempotency key (receivers deduplicate).
	restartedMgr, err := restarted.eventSubscriptionManager()
	if err != nil {
		t.Fatal(err)
	}
	restartedMgr.now = func() time.Time { return t0.Add(2 * time.Second) }
	currentSub, err := restarted.getEventSubscription(flaky.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := restarted.replayEventSubscription(flaky.ID, client.EventReplayRequest{
		Cursor: flaky.AcknowledgedCursor, ExpectedCursor: currentSub.AcknowledgedCursor,
		Actor: "ops", Reason: "replay test",
	}); err != nil {
		t.Fatal(err)
	}
	if n := restarted.dispatchEventDeliveriesDue(t0.Add(2 * time.Second)); n != 2 {
		t.Fatalf("replay redelivery dispatch = %d, want 2", n)
	}
	reqs = cap.snapshot()
	if len(reqs) != 3 || reqs[2].idem != reqs[0].idem {
		t.Fatalf("replay requests len=%d idems=%q %q %q", len(reqs), reqs[0].idem, reqs[1].idem, reqs[2].idem)
	}

	// Ordered subscription: batchSize 1 blocks the second event until the
	// first succeeds on retry.
	o1 := emitNotificationTestEvent(t, d, "ord-1")
	o2 := emitNotificationTestEvent(t, d, "ord-2")
	if n := restarted.dispatchEventDeliveriesDue(t0); n != 1 {
		t.Fatalf("ordered first dispatch = %d, want 1", n)
	}
	orderedReqs := filterRequests(cap.snapshot(), "/ordered")
	if len(orderedReqs) != 1 || !strings.Contains(orderedReqs[0].body, o1.ID) || strings.Contains(orderedReqs[0].body, o2.ID) {
		t.Fatalf("ordered first request = %+v", orderedReqs)
	}
	// Second event must not be attempted while the first is pending backoff.
	if n := restarted.dispatchEventDeliveriesDue(t0.Add(500 * time.Millisecond)); n != 0 {
		t.Fatalf("ordered early dispatch = %d, want 0", n)
	}
	if n := restarted.dispatchEventDeliveriesDue(t0.Add(time.Second)); n != 1 {
		t.Fatalf("ordered retry dispatch = %d, want 1", n)
	}
	if n := restarted.dispatchEventDeliveriesDue(t0.Add(time.Second)); n != 1 {
		t.Fatalf("ordered next-event dispatch = %d, want 1", n)
	}
	orderedReqs = filterRequests(cap.snapshot(), "/ordered")
	if len(orderedReqs) != 3 ||
		!strings.Contains(orderedReqs[0].body, o1.ID) ||
		!strings.Contains(orderedReqs[1].body, o1.ID) ||
		!strings.Contains(orderedReqs[2].body, o2.ID) {
		t.Fatalf("ordered request sequence = %+v", orderedReqs)
	}

	// Dead-letter: bounded attempts, dead record, deduplicated dead event.
	bev := emitBackupFailure(t, d, "dead-1")
	if n := restarted.dispatchEventDeliveriesDue(t0); n != 1 {
		t.Fatalf("dead first dispatch = %d", n)
	}
	if n := restarted.dispatchEventDeliveriesDue(t0.Add(time.Second)); n != 1 {
		t.Fatalf("dead second dispatch = %d", n)
	}
	if n := restarted.dispatchEventDeliveriesDue(t0.Add(2 * time.Second)); n != 0 {
		t.Fatalf("dead dispatch after exhaustion = %d", n)
	}
	if got := deadCalls.Load(); got != 2 {
		t.Fatalf("dead endpoint calls = %d, want 2", got)
	}
	_, deadDeliveries, err := cliListDeliveries(t, restarted, dead.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(deadDeliveries) != 1 || deadDeliveries[0].State != "dead" || deadDeliveries[0].Attempt != 2 ||
		deadDeliveries[0].LastStatus != 503 || strings.Contains(deadDeliveries[0].LastError, sentinel) {
		t.Fatalf("dead delivery = %+v", deadDeliveries)
	}
	deadEvents := 0
	var deadEv events.Envelope
	for _, ev := range d.eventLogEventsForTest(t) {
		if ev.Type == "event.delivery.dead" && ev.Data["eventId"] == bev.ID {
			deadEvents++
			deadEv = ev
		}
	}
	if deadEvents != 1 || deadEv.Data["subscriptionId"] != dead.ID || deadEv.Data["attempts"] != float64(2) ||
		deadEv.Data["lastStatus"] != float64(503) {
		t.Fatalf("dead events = %d last=%+v", deadEvents, deadEv)
	}
	if errStr, _ := deadEv.Data["lastError"].(string); strings.Contains(errStr, sentinel) || !strings.Contains(errStr, "[REDACTED]") {
		t.Fatalf("dead event lastError not redacted: %q", errStr)
	}
	// Manual dead-letter retry resets attempts and delivers on next dispatch.
	deadSucceed.Store(true)
	restartedMgr.now = func() time.Time { return t0.Add(2 * time.Second) }
	retried, err := cliRetryDelivery(t, restarted, dead.ID, bev.ID, 3)
	if err != nil {
		t.Fatal(err)
	}
	if retried.State != "pending" || retried.Attempt != 0 {
		t.Fatalf("retried delivery = %+v", retried)
	}
	if n := restarted.dispatchEventDeliveriesDue(t0.Add(2 * time.Second)); n != 1 {
		t.Fatalf("manual retry dispatch = %d", n)
	}
	_, deadDeliveries, err = cliListDeliveries(t, restarted, dead.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(deadDeliveries) != 1 || deadDeliveries[0].State != "delivered" || deadDeliveries[0].Attempt != 1 {
		t.Fatalf("manual retry result = %+v", deadDeliveries)
	}
	count := 0
	for _, ev := range d.eventLogEventsForTest(t) {
		if ev.Type == "event.delivery.dead" && ev.Data["eventId"] == bev.ID {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("dead event duplicated after manual retry: %d", count)
	}

	// Non-retryable 4xx dead-letters immediately on the first attempt.
	nbad := emitJobSkipped(t, d, "bad-1")
	if n := restarted.dispatchEventDeliveriesDue(t0); n < 1 {
		t.Fatalf("bad dispatch = %d", n)
	}
	_, badDeliveries, err := cliListDeliveries(t, restarted, bad.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(badDeliveries) != 1 || badDeliveries[0].State != "dead" || badDeliveries[0].Attempt != 1 ||
		badDeliveries[0].LastStatus != 400 || badDeliveries[0].EventID != nbad.ID {
		t.Fatalf("bad delivery = %+v", badDeliveries)
	}
	if badCalls.Load() != 1 {
		t.Fatalf("bad endpoint calls = %d, want 1", badCalls.Load())
	}

	// Retry-After is honored and bounded.
	emitBackupEvent(t, d, "ra-1")
	if n := restarted.dispatchEventDeliveriesDue(t0); n < 1 {
		t.Fatalf("retryafter dispatch = %d", n)
	}
	_, raDeliveries, err := cliListDeliveries(t, restarted, retryAfter.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(raDeliveries) != 1 || raDeliveries[0].State != "pending" || raDeliveries[0].LastStatus != 429 ||
		raDeliveries[0].NextAttemptAt != t0.Add(3*time.Second).Format(time.RFC3339Nano) {
		t.Fatalf("retry-after delivery = %+v", raDeliveries)
	}
	if n := restarted.dispatchEventDeliveriesDue(t0.Add(2 * time.Second)); n != 0 {
		t.Fatalf("retry-after early dispatch = %d", n)
	}
	if n := restarted.dispatchEventDeliveriesDue(t0.Add(3 * time.Second)); n < 1 {
		t.Fatalf("retry-after due dispatch = %d", n)
	}
	_, raDeliveries, err = cliListDeliveries(t, restarted, retryAfter.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(raDeliveries) != 1 || raDeliveries[0].State != "delivered" || raDeliveries[0].Attempt != 2 {
		t.Fatalf("retry-after delivered = %+v", raDeliveries)
	}

	// Event log and all state files remain free of the secret sentinel.
	segRaw, err := os.ReadFile(filepath.Join(state, stateinventory.RootEvents, "segments", "0000000000000001.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(segRaw), sentinel) {
		t.Fatal("event segments leaked webhook secret sentinel")
	}
	for _, path := range []string{
		filepath.Join(state, stateinventory.RootEvents, "subscriptions", flaky.ID+".json"),
		filepath.Join(state, stateinventory.RootEvents, "subscriptions", dead.ID+".json"),
	} {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(raw), sentinel) {
			t.Fatalf("%s leaked sentinel", path)
		}
	}
}

func filterRequests(reqs []webhookRequest, path string) []webhookRequest {
	var out []webhookRequest
	for _, r := range reqs {
		if r.path == path {
			out = append(out, r)
		}
	}
	return out
}

func cliCreateSubscription(t *testing.T, d *daemon, sub client.EventSubscription) client.EventSubscription {
	t.Helper()
	out, err := d.createEventSubscription(sub, map[string]bool{"enabled": true}, "")
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func cliListDeliveries(t *testing.T, d *daemon, subID string, limit int) (client.EventDeliveryList, []client.EventDelivery, error) {
	t.Helper()
	out, err := d.listEventDeliveries(subID, limit)
	return out, out.Deliveries, err
}

func cliRetryDelivery(t *testing.T, d *daemon, subID, eventID string, maxAttempts int) (client.EventDelivery, error) {
	t.Helper()
	return d.retryEventDelivery(subID, eventID, maxAttempts)
}
