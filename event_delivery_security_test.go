package main

import (
	"bufio"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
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
)

func TestEventRetryBackoffParsingAndStatusClassification(t *testing.T) {
	sub := &eventSubscriptionRecord{Retry: client.EventRetryPolicy{InitialBackoff: "1s", MaxBackoff: "5s"}}
	cases := map[int]time.Duration{1: time.Second, 2: 2 * time.Second, 3: 4 * time.Second, 4: 5 * time.Second, 8: 5 * time.Second}
	for attempt, want := range cases {
		if got := eventRetryBackoff(sub, attempt); got != want {
			t.Fatalf("backoff attempt %d = %v, want %v", attempt, got, want)
		}
	}
	if got := eventRetryBackoff(&eventSubscriptionRecord{}, 2); got != 2*time.Second {
		t.Fatalf("default backoff = %v", got)
	}
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	if got := parseRetryAfter("3", now); got != 3*time.Second {
		t.Fatalf("retry-after seconds = %v", got)
	}
	if got := parseRetryAfter(now.Add(4*time.Second).Format(http.TimeFormat), now); got != 4*time.Second {
		t.Fatalf("retry-after date = %v", got)
	}
	for _, raw := range []string{"", "0", "-4", "nonsense", now.Add(-time.Second).Format(http.TimeFormat)} {
		if got := parseRetryAfter(raw, now); got != 0 {
			t.Fatalf("retry-after %q = %v, want 0", raw, got)
		}
	}
	for _, status := range []int{0, 408, 429, 500, 503, 599} {
		if !eventStatusRetryable(status, nil, nil) {
			t.Fatalf("status %d should be retryable", status)
		}
	}
	for _, status := range []int{301, 400, 401, 403, 404, 409, 422} {
		if eventStatusRetryable(status, nil, nil) {
			t.Fatalf("status %d should not be retryable", status)
		}
	}
}

func TestEventWebhookFailureMatrixRetryAfterAndRedaction(t *testing.T) {
	state := t.TempDir()
	const sentinel = "event-retry-sentinel-value-9001"
	writeNotificationTestSecret(t, state, "retry-secret", sentinel)
	t0 := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC) // fixed clock used for dispatch calculations
	var netCalls, redactCalls, timeoutCalls, s408Calls, rcapCalls, badCalls atomic.Int32
	hook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		switch r.URL.Path {
		case "/net":
			netCalls.Add(1)
			w.WriteHeader(http.StatusNoContent)
		case "/redact":
			if redactCalls.Add(1) == 1 {
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = fmt.Fprintf(w, "fail %s client_secret=client-secret-77 privateKey: pk-body-88 Authorization: Bearer bearer-raw-token https://user:pass@internal.example/hook", sentinel)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		case "/timeout":
			if timeoutCalls.Add(1) == 1 {
				time.Sleep(120 * time.Millisecond)
			}
			w.WriteHeader(http.StatusNoContent)
		case "/status408":
			if s408Calls.Add(1) == 1 {
				w.Header().Set("Retry-After", t0.Add(4*time.Second).Format(http.TimeFormat))
				w.WriteHeader(http.StatusRequestTimeout)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		case "/retrycap":
			if rcapCalls.Add(1) == 1 {
				w.Header().Set("Retry-After", "3600")
				w.WriteHeader(http.StatusTooManyRequests)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		case "/bad":
			badCalls.Add(1)
			_ = body
			w.WriteHeader(http.StatusForbidden)
		default:
			http.NotFound(w, r)
		}
	}))
	defer hook.Close()

	d := newEventTestDaemon(state)
	deadListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	unreachableURL := "http://" + deadListener.Addr().String() + "/hook"
	_ = deadListener.Close()
	newSub := func(name, path, typ string, maxAttempts int, maxBack string, timeout string) client.EventSubscription {
		t.Helper()
		return cliCreateSubscription(t, d, client.EventSubscription{
			SchemaVersion: 1,
			Name:          name,
			Enabled:       true,
			Filter:        client.EventFilter{Types: []string{typ}},
			Delivery: client.EventDeliveryConfig{
				Mode: "webhook", URL: hook.URL + path, SecretRef: "retry-secret",
				Timeout: timeout, Ordering: "ordered", BatchSize: 1,
			},
			Retry: client.EventRetryPolicy{MaxAttempts: maxAttempts, InitialBackoff: "1s", MaxBackoff: maxBack},
		})
	}
	netSub := newSub("net", "/net", "backup.success", 3, "4s", "5s")
	// Point the network-error subscription at a closed listener so the first
	// attempt fails before any HTTP response.
	netSub.Delivery.URL = unreachableURL
	preserveAll := map[string]bool{
		"name": true, "description": true, "enabled": true, "workspace": true, "environment": true,
		"filter": true, "delivery": true, "retry": true, "retentionProtect": true,
	}
	netSub, err = d.updateEventSubscription(netSub.ID, netSub, preserveAll)
	if err != nil {
		t.Fatal(err)
	}
	_ = newSub("redact", "/redact", "backup.failure", 3, "4s", "5s")
	_ = newSub("timeout", "/timeout", "notification.test", 3, "4s", "30ms")
	_ = newSub("status408", "/status408", "job.failure", 3, "10s", "5s")
	_ = newSub("retrycap", "/retrycap", "job.skipped", 3, "10s", "5s")
	badSub := newSub("bad", "/bad", "job.success", 3, "4s", "5s")

	emitBackupEvent(t, d, "retry-backup")
	emitBackupFailure(t, d, "retry-fail")
	emitNotificationTestEvent(t, d, "retry-timeout")
	emitJobFailure(t, d, "retry-408", "boom")
	emitJobSkipped(t, d, "retry-cap")
	emitTestEvent(t, d, "job.success", events.Subject{Kind: "job", ID: "retry-403", Pipeline: "pipe", JobID: "retry-403"},
		map[string]any{"jobId": "retry-403", "pipeline": "pipe", "state": "success", "datums": map[string]any{"total": 1}},
		"job:retry-403:success")

	if n := d.dispatchEventDeliveriesDue(t0); n != 6 {
		t.Fatalf("initial dispatch = %d, want 6", n)
	}
	assertPending := func(sub client.EventSubscription, eventID string, wantStatus int, wantNext time.Time) {
		t.Helper()
		_, dels, err := cliListDeliveries(t, d, sub.ID, 0)
		if err != nil {
			t.Fatal(err)
		}
		var got *client.EventDelivery
		for i := range dels {
			if dels[i].EventID == eventID {
				got = &dels[i]
			}
		}
		if got == nil {
			t.Fatalf("no delivery for %s", eventID)
		}
		if got.State != "pending" || got.Attempt != 1 || got.LastStatus != wantStatus || got.LastError == "" {
			t.Fatalf("%s delivery = %+v", sub.Name, got)
		}
		if wantNext.IsZero() {
			if got.NextAttemptAt == "" {
				t.Fatalf("%s missing nextAttemptAt", sub.Name)
			}
		} else if got.NextAttemptAt != wantNext.Format(time.RFC3339Nano) {
			t.Fatalf("%s nextAttemptAt = %q, want %q", sub.Name, got.NextAttemptAt, wantNext.Format(time.RFC3339Nano))
		}
		if strings.Contains(got.LastError, sentinel) || strings.Contains(got.LastError, "client-secret-77") ||
			strings.Contains(got.LastError, "pk-body-88") || strings.Contains(got.LastError, "bearer-raw-token") ||
			strings.Contains(got.LastError, "user:pass") || strings.Contains(got.LastError, hook.URL) ||
			strings.Contains(got.LastError, unreachableURL) {
			t.Fatalf("%s lastError leaked secret material: %q", sub.Name, got.LastError)
		}
	}
	subs, err := d.listEventSubscriptions()
	if err != nil {
		t.Fatal(err)
	}
	byName := map[string]client.EventSubscription{}
	for _, s := range subs.Subscriptions {
		byName[s.Name] = s
	}
	_, dels, _ := cliListDeliveries(t, d, byName["net"].ID, 0)
	assertPending(byName["net"], dels[0].EventID, 0, t0.Add(time.Second))
	redactID := ""
	{
		_, rd, _ := cliListDeliveries(t, d, byName["redact"].ID, 0)
		redactID = rd[0].EventID
		assertPending(byName["redact"], redactID, 500, t0.Add(time.Second))
	}
	{
		_, td, _ := cliListDeliveries(t, d, byName["timeout"].ID, 0)
		assertPending(byName["timeout"], td[0].EventID, 0, t0.Add(time.Second))
	}
	{
		_, sd, _ := cliListDeliveries(t, d, byName["status408"].ID, 0)
		assertPending(byName["status408"], sd[0].EventID, 408, t0.Add(4*time.Second))
	}
	{
		_, cd, _ := cliListDeliveries(t, d, byName["retrycap"].ID, 0)
		assertPending(byName["retrycap"], cd[0].EventID, 429, t0.Add(10*time.Second))
	}
	{
		_, bd, _ := cliListDeliveries(t, d, badSub.ID, 0)
		if len(bd) != 1 || bd[0].State != "dead" || bd[0].Attempt != 1 || bd[0].LastStatus != 403 {
			t.Fatalf("bad delivery = %+v", bd)
		}
	}
	// Restore the net subscription URL so its retry reaches the receiver.
	netSub.Delivery.URL = hook.URL + "/net"
	if _, err := d.updateEventSubscription(netSub.ID, netSub, preserveAll); err != nil {
		t.Fatal(err)
	}
	// Retryable failures are retried when due; Retry-After dates and caps and
	// non-retryable 4xx behavior hold.
	if n := d.dispatchEventDeliveriesDue(t0.Add(time.Second)); n != 3 {
		t.Fatalf("dispatch at +1s = %d, want 3", n)
	}
	if n := d.dispatchEventDeliveriesDue(t0.Add(3999 * time.Millisecond)); n != 0 {
		t.Fatalf("dispatch before Retry-After = %d, want 0", n)
	}
	if n := d.dispatchEventDeliveriesDue(t0.Add(4 * time.Second)); n != 1 {
		t.Fatalf("dispatch at Retry-After = %d, want 1", n)
	}
	if n := d.dispatchEventDeliveriesDue(t0.Add(9 * time.Second)); n != 0 {
		t.Fatalf("dispatch before capped Retry-After = %d, want 0", n)
	}
	if n := d.dispatchEventDeliveriesDue(t0.Add(10 * time.Second)); n != 1 {
		t.Fatalf("dispatch at capped Retry-After = %d, want 1", n)
	}
	if badCalls.Load() != 1 {
		t.Fatalf("non-retryable endpoint calls = %d, want 1", badCalls.Load())
	}
	for name, sub := range byName {
		_, ds, err := cliListDeliveries(t, d, sub.ID, 0)
		if err != nil {
			t.Fatal(err)
		}
		if len(ds) != 1 {
			t.Fatalf("%s deliveries = %+v", name, ds)
		}
		want := "delivered"
		if name == "bad" {
			want = "dead"
		}
		if ds[0].State != want {
			t.Fatalf("%s final state = %s, want %s", name, ds[0].State, want)
		}
		if name != "bad" && ds[0].Attempt != 2 {
			t.Fatalf("%s final attempts = %d, want 2", name, ds[0].Attempt)
		}
	}
	// Persisted state and API delivery history never contain the sentinel.
	entries, _ := os.ReadDir(filepath.Join(state, stateinventory.RootEvents, "deliveries"))
	if len(entries) == 0 {
		t.Fatal("no delivery files persisted")
	}
	for _, e := range entries {
		raw, err := os.ReadFile(filepath.Join(state, stateinventory.RootEvents, "deliveries", e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(raw), sentinel) {
			t.Fatalf("%s leaked sentinel: %s", e.Name(), raw)
		}
	}
	segRaw, _ := os.ReadFile(filepath.Join(state, stateinventory.RootEvents, "segments", "0000000000000001.jsonl"))
	if strings.Contains(string(segRaw), sentinel) {
		t.Fatal("event log leaked webhook secret sentinel")
	}
	httpSrv := httptest.NewServer(d.apiHandler())
	defer httpSrv.Close()
	cli := client.New(strings.TrimPrefix(httpSrv.URL, "http://"))
	list, err := cli.ListEventDeliveries(byName["redact"].ID, 10)
	if err != nil {
		t.Fatal(err)
	}
	rawDeliveries, _ := json.Marshal(list)
	if strings.Contains(string(rawDeliveries), sentinel) || strings.Contains(string(rawDeliveries), "bearer-raw-token") {
		t.Fatalf("delivery API leaked secret: %s", rawDeliveries)
	}
}

func TestEventWebhookAuthSignatureBatchDedupAndMissingSecret(t *testing.T) {
	state := t.TempDir()
	const sentinel = "event-signature-sentinel-value-5150"
	writeNotificationTestSecret(t, state, "sig-secret", sentinel)
	t0 := time.Date(2026, 12, 21, 13, 0, 0, 0, time.UTC)
	type captured struct {
		path      string
		auth      string
		signature string
		idem      string
		eventHdr  string
		subHdr    string
		userAgent string
		body      []byte
	}
	var mu sync.Mutex
	var requests []captured
	hook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		requests = append(requests, captured{
			path: r.URL.Path, auth: r.Header.Get("Authorization"), signature: r.Header.Get("X-Sandman-Signature"),
			idem: r.Header.Get("Idempotency-Key"), eventHdr: r.Header.Get("X-Sandman-Event-Id"),
			subHdr: r.Header.Get("X-Sandman-Subscription-Id"), userAgent: r.Header.Get("User-Agent"), body: body,
		})
		mu.Unlock()
		switch r.URL.Path {
		case "/missing":
			w.WriteHeader(http.StatusNoContent)
		case "/fail":
			w.WriteHeader(http.StatusInternalServerError)
		default:
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	defer hook.Close()
	d := newEventTestDaemon(state)
	verifySig := func(c captured, secret string) {
		t.Helper()
		mac := hmac.New(sha256.New, []byte(secret))
		mac.Write(c.body)
		want := "sha256=" + hex.EncodeToString(mac.Sum(nil))
		if c.signature != want {
			t.Fatalf("signature = %q, want %q (body=%s)", c.signature, want, c.body)
		}
	}
	single := cliCreateSubscription(t, d, client.EventSubscription{
		SchemaVersion: 1, Name: "single", Enabled: true,
		Filter:   client.EventFilter{Types: []string{"backup.success"}},
		Delivery: client.EventDeliveryConfig{Mode: "webhook", URL: hook.URL + "/single", SecretRef: "sig-secret", Timeout: "5s", BatchSize: 1},
		Retry:    client.EventRetryPolicy{MaxAttempts: 3, InitialBackoff: "1s", MaxBackoff: "4s"},
	})
	batch := cliCreateSubscription(t, d, client.EventSubscription{
		SchemaVersion: 1, Name: "batch", Enabled: true,
		Filter:   client.EventFilter{Types: []string{"backup.failure"}},
		Delivery: client.EventDeliveryConfig{Mode: "webhook", URL: hook.URL + "/batch", SecretRef: "sig-secret", Timeout: "5s", BatchSize: 2},
		Retry:    client.EventRetryPolicy{MaxAttempts: 3, InitialBackoff: "1s", MaxBackoff: "4s"},
	})
	noSecret := cliCreateSubscription(t, d, client.EventSubscription{
		SchemaVersion: 1, Name: "no-secret", Enabled: true,
		Filter:   client.EventFilter{Types: []string{"notification.test"}},
		Delivery: client.EventDeliveryConfig{Mode: "webhook", URL: hook.URL + "/no-secret", Timeout: "5s", BatchSize: 1},
	})
	_ = noSecret
	missing := cliCreateSubscription(t, d, client.EventSubscription{
		SchemaVersion: 1, Name: "missing-secret", Enabled: true,
		Filter:   client.EventFilter{Types: []string{"job.skipped"}},
		Delivery: client.EventDeliveryConfig{Mode: "webhook", URL: hook.URL + "/missing", SecretRef: "not-yet-created", Timeout: "5s", BatchSize: 1},
		Retry:    client.EventRetryPolicy{MaxAttempts: 3, InitialBackoff: "1s", MaxBackoff: "4s"},
	})

	b1 := emitBackupEvent(t, d, "sig-b1")
	emitNotificationTestEvent(t, d, "sig-n1")
	skipped := emitJobSkipped(t, d, "sig-missing")
	if n := d.dispatchEventDeliveriesDue(t0); n != 3 {
		t.Fatalf("first dispatch = %d, want 3", n)
	}
	mu.Lock()
	got := append([]captured(nil), requests...)
	mu.Unlock()
	var singleReq, noSecretReq *captured
	for i := range got {
		switch got[i].path {
		case "/single":
			singleReq = &got[i]
		case "/no-secret":
			noSecretReq = &got[i]
		}
	}
	if singleReq == nil || noSecretReq == nil {
		t.Fatalf("requests = %+v", got)
	}
	if singleReq.auth != "Bearer "+sentinel || singleReq.userAgent != "sandman-events/1" ||
		singleReq.subHdr != single.ID || singleReq.eventHdr != b1.ID || singleReq.idem != single.ID+":"+b1.ID {
		t.Fatalf("single request headers = %+v", singleReq)
	}
	verifySig(*singleReq, sentinel)
	if noSecretReq.auth != "" || noSecretReq.signature != "" || noSecretReq.eventHdr == "" {
		t.Fatalf("no-secret headers = %+v", noSecretReq)
	}
	var payload eventWebhookBatch
	if err := json.Unmarshal(singleReq.body, &payload); err != nil {
		t.Fatal(err)
	}
	if payload.SchemaVersion != 1 || payload.SubscriptionID != single.ID || payload.IdempotencyKey != singleReq.idem ||
		len(payload.Events) != 1 || payload.Events[0].ID != b1.ID {
		t.Fatalf("single payload = %+v", payload)
	}
	// Missing secret resolution is retried (no request sent yet), and the
	// resolved value is picked up at attempt time once the secret exists.
	_, md, _ := cliListDeliveries(t, d, missing.ID, 0)
	if len(md) != 1 || md[0].State != "pending" || md[0].Attempt != 1 || md[0].LastStatus != 0 ||
		!strings.Contains(md[0].LastError, "not-yet-created") {
		t.Fatalf("missing-secret delivery = %+v", md)
	}
	writeNotificationTestSecret(t, state, "not-yet-created", "late-secret-value")
	if n := d.dispatchEventDeliveriesDue(t0.Add(time.Second)); n != 1 {
		t.Fatalf("late-secret dispatch = %d, want 1", n)
	}
	mu.Lock()
	got = append([]captured(nil), requests...)
	mu.Unlock()
	var missReq *captured
	for i := range got {
		if got[i].path == "/missing" {
			missReq = &got[i]
		}
	}
	if missReq == nil || missReq.auth != "Bearer late-secret-value" {
		t.Fatalf("late-secret request = %+v", missReq)
	}
	verifySig(*missReq, "late-secret-value")

	// Multi-event batch: deterministic range key, no single event header,
	// per-event delivery history keys preserved.
	f1 := emitBackupFailure(t, d, "sig-batch-1")
	f2 := emitBackupFailure(t, d, "sig-batch-2")
	if n := d.dispatchEventDeliveriesDue(t0.Add(time.Second)); n != 2 {
		t.Fatalf("batch dispatch = %d, want 2 delivery records", n)
	}
	mu.Lock()
	got = append([]captured(nil), requests...)
	mu.Unlock()
	var batchReq *captured
	for i := range got {
		if got[i].path == "/batch" {
			batchReq = &got[i]
		}
	}
	if batchReq == nil {
		t.Fatal("missing batch request")
	}
	var batchPayload eventWebhookBatch
	if err := json.Unmarshal(batchReq.body, &batchPayload); err != nil {
		t.Fatal(err)
	}
	if len(batchPayload.Events) != 2 || batchPayload.Events[0].ID != f1.ID || batchPayload.Events[1].ID != f2.ID {
		t.Fatalf("batch payload = %+v", batchPayload)
	}
	wantBatchKey := fmt.Sprintf("%s:%d-%d", batch.ID, f1.Seq, f2.Seq)
	if batchReq.idem != wantBatchKey || batchPayload.IdempotencyKey != wantBatchKey || batchReq.eventHdr != "" {
		t.Fatalf("batch headers/key = idem:%q hdr:%q payload:%q want %q", batchReq.idem, batchReq.eventHdr, batchPayload.IdempotencyKey, wantBatchKey)
	}
	verifySig(*batchReq, sentinel)
	_, bd, _ := cliListDeliveries(t, d, batch.ID, 0)
	if len(bd) != 2 {
		t.Fatalf("batch deliveries = %+v", bd)
	}
	keyByEvent := map[string]string{}
	for _, del := range bd {
		keyByEvent[del.EventID] = del.IdempotencyKey
	}
	if keyByEvent[f1.ID] != batch.ID+":"+f1.ID || keyByEvent[f2.ID] != batch.ID+":"+f2.ID {
		t.Fatalf("per-event idempotency keys = %v", keyByEvent)
	}
	// Re-emitting the same deterministic event and dispatching again does
	// not create a second delivery or HTTP request.
	emitBackupEvent(t, d, "sig-b1")
	before := len(requests)
	if n := d.dispatchEventDeliveriesDue(t0.Add(2 * time.Second)); n != 0 || len(requests) != before {
		t.Fatalf("duplicate event dispatch = %d requests %d->%d", n, before, len(requests))
	}
	// A failed batch retry keeps the same deterministic key and signature.
	failSub := cliCreateSubscription(t, d, client.EventSubscription{
		SchemaVersion: 1, Name: "fail-batch", Enabled: true,
		Filter:   client.EventFilter{Types: []string{"job.failure"}},
		Delivery: client.EventDeliveryConfig{Mode: "webhook", URL: hook.URL + "/fail", SecretRef: "sig-secret", Timeout: "5s", BatchSize: 2},
		Retry:    client.EventRetryPolicy{MaxAttempts: 3, InitialBackoff: "1s", MaxBackoff: "4s"},
	})
	emitJobFailure(t, d, "sig-fail-1", "one")
	emitJobFailure(t, d, "sig-fail-2", "two")
	if n := d.dispatchEventDeliveriesDue(t0.Add(3 * time.Second)); n != 2 {
		t.Fatalf("fail batch first dispatch = %d, want 2 delivery records", n)
	}
	if n := d.dispatchEventDeliveriesDue(t0.Add(4 * time.Second)); n != 2 {
		t.Fatalf("fail batch retry dispatch = %d, want 2 delivery records", n)
	}
	mu.Lock()
	got = append([]captured(nil), requests...)
	mu.Unlock()
	var fails []captured
	for _, c := range got {
		if c.path == "/fail" {
			fails = append(fails, c)
		}
	}
	if len(fails) != 2 || fails[0].idem != fails[1].idem || string(fails[0].body) != string(fails[1].body) {
		t.Fatalf("fail batch retries = %+v", fails)
	}
	verifySig(fails[1], sentinel)
	_ = failSub
	_ = skipped
}

func TestEventWebhookConcurrentDispatchClaimsOnce(t *testing.T) {
	state := t.TempDir()
	t0 := time.Date(2026, 12, 21, 14, 0, 0, 0, time.UTC)
	arrived := make(chan struct{}, 1)
	release := make(chan struct{})
	var calls atomic.Int32
	hook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			arrived <- struct{}{}
			<-release
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer hook.Close()
	d := newEventTestDaemon(state)
	cliCreateSubscription(t, d, client.EventSubscription{
		SchemaVersion: 1, Name: "concurrent", Enabled: true,
		Filter:   client.EventFilter{Types: []string{"backup.success"}},
		Delivery: client.EventDeliveryConfig{Mode: "webhook", URL: hook.URL + "/hook", Timeout: "5s", BatchSize: 1},
		Retry:    client.EventRetryPolicy{MaxAttempts: 3, InitialBackoff: "1s", MaxBackoff: "4s"},
	})
	emitBackupEvent(t, d, "concurrent-1")
	firstDone := make(chan int, 1)
	go func() { firstDone <- d.dispatchEventDeliveriesDue(t0) }()
	select {
	case <-arrived:
	case <-time.After(3 * time.Second):
		t.Fatal("webhook request did not arrive")
	}
	if n := d.dispatchEventDeliveriesDue(t0); n != 0 {
		t.Fatalf("concurrent dispatch attempted %d, want 0", n)
	}
	close(release)
	<-firstDone
	if got := calls.Load(); got != 1 {
		t.Fatalf("concurrent webhook calls = %d, want 1", got)
	}
	// The failed/subsequent dispatch after delivery is a no-op.
	if n := d.dispatchEventDeliveriesDue(t0.Add(time.Second)); n != 0 || calls.Load() != 1 {
		t.Fatalf("post-delivery dispatch = %d calls=%d", n, calls.Load())
	}
}

func TestEventWebhookUnorderedDoesNotBlockLaterEvents(t *testing.T) {
	state := t.TempDir()
	t0 := time.Date(2026, 12, 21, 15, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	var bodies []string
	var calls atomic.Int32
	hook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		bodies = append(bodies, string(body))
		mu.Unlock()
		if calls.Add(1) == 1 {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer hook.Close()
	d := newEventTestDaemon(state)
	sub := cliCreateSubscription(t, d, client.EventSubscription{
		SchemaVersion: 1, Name: "unordered", Enabled: true,
		Filter: client.EventFilter{Types: []string{"notification.test"}},
		Delivery: client.EventDeliveryConfig{
			Mode: "webhook", URL: hook.URL + "/hook", Timeout: "5s",
			Ordering: "unordered", MaxParallelism: 2, BatchSize: 1,
		},
		Retry: client.EventRetryPolicy{MaxAttempts: 3, InitialBackoff: "1s", MaxBackoff: "4s"},
	})
	e1 := emitNotificationTestEvent(t, d, "unordered-1")
	e2 := emitNotificationTestEvent(t, d, "unordered-2")
	if n := d.dispatchEventDeliveriesDue(t0); n != 1 {
		t.Fatalf("first unordered dispatch = %d, want 1", n)
	}
	// While e1 is in backoff, e2 is delivered instead of being blocked.
	if n := d.dispatchEventDeliveriesDue(t0.Add(500 * time.Millisecond)); n != 1 {
		t.Fatalf("unordered second dispatch = %d, want 1", n)
	}
	mu.Lock()
	got := append([]string(nil), bodies...)
	mu.Unlock()
	if len(got) != 2 || !strings.Contains(got[0], e1.ID) || !strings.Contains(got[1], e2.ID) {
		t.Fatalf("unordered request order = %d bodies", len(got))
	}
	if n := d.dispatchEventDeliveriesDue(t0.Add(time.Second)); n != 1 {
		t.Fatalf("unordered retry dispatch = %d, want 1", n)
	}
	_, dels, err := cliListDeliveries(t, d, sub.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	byEvent := map[string]client.EventDelivery{}
	for _, del := range dels {
		byEvent[del.EventID] = del
	}
	if len(byEvent) != 2 || byEvent[e1.ID].State != "delivered" || byEvent[e1.ID].Attempt != 2 ||
		byEvent[e2.ID].State != "delivered" || byEvent[e2.ID].Attempt != 1 {
		t.Fatalf("unordered deliveries = %+v", dels)
	}
}

func TestEventSubscriptionLifecycleCursorReplayDeleteAndAuthEdges(t *testing.T) {
	state := t.TempDir()
	d := newEventTestDaemon(state)
	d.auth = authConfig{User: "ops", Password: "pw-event-security"}
	var failCalls atomic.Int32
	var mu sync.Mutex
	var failBodies []string
	hook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		failBodies = append(failBodies, string(body))
		mu.Unlock()
		if r.URL.Path == "/fail" {
			failCalls.Add(1)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer hook.Close()
	httpSrv := httptest.NewServer(d.apiHandler())
	defer httpSrv.Close()
	cli := client.New(strings.TrimPrefix(httpSrv.URL, "http://"), client.WithBasicAuth("ops", "pw-event-security"))

	// Every event mutation/read endpoint requires auth (401 + challenge).
	for _, tc := range []struct{ method, path, body string }{
		{http.MethodPost, "/api/v1/events/subscriptions", `{"schemaVersion":1,"enabled":true,"delivery":{"mode":"pull"}}`},
		{http.MethodPut, "/api/v1/events/subscriptions/sub-x", `{"schemaVersion":1,"enabled":true,"delivery":{"mode":"pull"}}`},
		{http.MethodDelete, "/api/v1/events/subscriptions/sub-x", ""},
		{http.MethodPost, "/api/v1/events/subscriptions/sub-x/ack", `{"cursor":"sme1_x"}`},
		{http.MethodPost, "/api/v1/events/subscriptions/sub-x/replay", `{"from":"head"}`},
		{http.MethodGet, "/api/v1/events/subscriptions/sub-x/deliveries", ""},
		{http.MethodPost, "/api/v1/events/subscriptions/sub-x/deliveries/evt-x/retry", `{}`},
		{http.MethodGet, "/api/v1/events/log", ""},
		{http.MethodGet, "/api/v1/events/types", ""},
	} {
		resp, raw := basicAuthRequest(t, tc.method, httpSrv.URL+tc.path, tc.body, "", "")
		if resp.StatusCode != http.StatusUnauthorized || resp.Header.Get("WWW-Authenticate") == "" {
			t.Fatalf("%s %s unauth = %d %s", tc.method, tc.path, resp.StatusCode, raw)
		}
	}

	// Malformed/partially numeric initial cursors are rejected consistently.
	badSub := client.EventSubscription{
		SchemaVersion: 1, Name: "bad-from", Enabled: true,
		Filter: client.EventFilter{}, Delivery: client.EventDeliveryConfig{Mode: "pull"}, From: "seq:2junk",
	}
	if _, err := cli.CreateEventSubscription(badSub, ""); err == nil {
		t.Fatal("create accepted non-numeric from seq")
	} else {
		var apiErr *client.Error
		if !errors.As(err, &apiErr) || apiErr.Status != 400 || apiErr.Code != "invalid_cursor" {
			t.Fatalf("bad from error = %#v", err)
		}
	}
	for _, body := range []string{
		`{"schemaVersion":1,"enabled":true,"filter":{},"delivery":{"mode":"webhook","url":"https://x.test/h","timeout":"6m"}}`,
		`{"schemaVersion":1,"enabled":true,"filter":{},"delivery":{"mode":"webhook","url":"https://x.test/h","batchSize":1001}}`,
		`{"schemaVersion":1,"enabled":true,"filter":{},"delivery":{"mode":"webhook","url":"https://x.test/h","ordering":"unordered","maxParallelism":65}}`,
		`{"schemaVersion":1,"enabled":true,"filter":{},"delivery":{"mode":"notification","url":"https://x.test/h"}}`,
	} {
		resp, raw := basicAuthRequest(t, http.MethodPost, httpSrv.URL+"/api/v1/events/subscriptions", body, "ops", "pw-event-security")
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("invalid limits %s = %d %s", body, resp.StatusCode, raw)
		}
	}

	// Seed events and create a pull subscription from beginning; changing the
	// filter rebinds the cursor's filter hash without moving its position.
	emitJobFailure(t, d, "life-1", "one")
	emitBackupEvent(t, d, "life-b1")
	base := client.EventSubscription{
		SchemaVersion: 1, Name: "lifecycle", Enabled: true,
		Filter:   client.EventFilter{Types: []string{"job.*"}},
		Delivery: client.EventDeliveryConfig{Mode: "pull"},
		Retry:    client.EventRetryPolicy{MaxAttempts: 3, InitialBackoff: "1s", MaxBackoff: "4s"},
		From:     "beginning",
	}
	sub, err := cli.CreateEventSubscription(base, "")
	if err != nil {
		t.Fatal(err)
	}
	oldPage, err := cli.ListEvents(client.EventListOptions{From: "beginning", Types: []string{"job.*"}})
	if err != nil {
		t.Fatal(err)
	}
	acked, err := cli.AckEventSubscription(sub.ID, oldPage.NextCursor)
	if err != nil {
		t.Fatal(err)
	}
	oldCursor := acked.AcknowledgedCursor
	updatedReq := base
	updatedReq.From = ""
	updatedReq.Filter = client.EventFilter{Types: []string{"backup.success"}}
	updated, err := cli.UpdateEventSubscription(sub.ID, updatedReq)
	if err != nil {
		t.Fatal(err)
	}
	if updated.AcknowledgedCursor == oldCursor {
		t.Fatal("filter update did not rebind cursor filter hash")
	}
	if _, err := cli.ListEvents(client.EventListOptions{Cursor: oldCursor, Types: []string{"backup.success"}}); err == nil {
		t.Fatal("old filter-bound cursor accepted with new filter")
	} else {
		var apiErr *client.Error
		if !errors.As(err, &apiErr) || apiErr.Status != 400 || apiErr.Code != "invalid_cursor" {
			t.Fatalf("old cursor error = %#v", err)
		}
	}
	page, err := cli.ListEvents(client.EventListOptions{Cursor: updated.AcknowledgedCursor, Types: []string{"backup.success"}})
	if err != nil {
		t.Fatalf("rebound cursor read: %v", err)
	}
	if len(page.Events) != 1 || page.Events[0].Type != "backup.success" {
		t.Fatalf("rebound cursor page = %+v", page)
	}
	if _, err := cli.AckEventSubscription(sub.ID, updated.AcknowledgedCursor); err != nil {
		t.Fatalf("ack rebound cursor: %v", err)
	}

	// Replay on a webhook subscription whose filter changed does not turn
	// non-matching historical deliveries into permanent pending records.
	t0 := time.Date(2026, 12, 21, 16, 0, 0, 0, time.UTC)
	emittedJob := emitTestEvent(t, d, "job.killed",
		events.Subject{Kind: "job", ID: "replay-job", Pipeline: "pipe", JobID: "replay-job"},
		map[string]any{
			"jobId": "replay-job", "pipeline": "pipe", "state": "killed", "reason": "boom",
			"datums": map[string]any{"total": 1},
		},
		"job:replay-job:killed")
	webSub := cliCreateSubscription(t, d, client.EventSubscription{
		SchemaVersion: 1, Name: "replay-filter", Enabled: true,
		Filter:   client.EventFilter{Types: []string{"job.killed"}},
		Delivery: client.EventDeliveryConfig{Mode: "webhook", URL: hook.URL + "/ok", Timeout: "5s", BatchSize: 1},
		Retry:    client.EventRetryPolicy{MaxAttempts: 3, InitialBackoff: "1s", MaxBackoff: "4s"},
		From:     "beginning",
	})
	if n := d.dispatchEventDeliveriesDue(t0); n != 1 {
		t.Fatalf("replay-filter first dispatch = %d", n)
	}
	webUpdate := client.EventSubscription{
		SchemaVersion: 1, Name: "replay-filter", Enabled: true,
		Filter:   client.EventFilter{Types: []string{"backup.failure"}},
		Delivery: client.EventDeliveryConfig{Mode: "webhook", URL: hook.URL + "/ok", Timeout: "5s", BatchSize: 1},
		Retry:    client.EventRetryPolicy{MaxAttempts: 3, InitialBackoff: "1s", MaxBackoff: "4s"},
	}
	updatedWeb, err := cli.UpdateEventSubscription(webSub.ID, webUpdate)
	if err != nil {
		t.Fatalf("update webhook filter: %v", err)
	}
	// ExpectedCurrentCursor alias is accepted; backward replay is audited.
	if _, err := d.replayEventSubscription(webSub.ID, client.EventReplayRequest{
		From: "beginning", ExpectedCurrentCursor: updatedWeb.AcknowledgedCursor, Actor: "ops", Reason: "audit",
	}); err != nil {
		t.Fatalf("replay with expectedCurrentCursor: %v", err)
	}
	_, rd, err := cliListDeliveries(t, d, webSub.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(rd) != 1 || rd[0].EventID != emittedJob.ID || rd[0].State != "delivered" || rd[0].Attempt != 1 {
		t.Fatalf("non-matching replay delivery changed = %+v", rd)
	}
	emitBackupFailure(t, d, "replay-backup")
	if n := d.dispatchEventDeliveriesDue(t0.Add(time.Second)); n != 1 {
		t.Fatalf("post-replay dispatch = %d", n)
	}
	_, rd, _ = cliListDeliveries(t, d, webSub.ID, 0)
	if len(rd) != 2 {
		t.Fatalf("post-replay deliveries = %+v", rd)
	}
	pending := 0
	for _, del := range rd {
		if del.State == "pending" || del.State == "delivering" {
			pending++
		}
	}
	if pending != 0 {
		t.Fatalf("replay left pending records = %+v", rd)
	}

	// Delete marks pending deliveries skipped, keeps history readable, and
	// recreating the same name does not inherit the old delivery dedup state.
	emitNotificationTestEvent(t, d, "delete-me-event")
	delSub := cliCreateSubscription(t, d, client.EventSubscription{
		SchemaVersion: 1, Name: "delete-me", Enabled: true,
		Filter:   client.EventFilter{Types: []string{"notification.test"}},
		Delivery: client.EventDeliveryConfig{Mode: "webhook", URL: hook.URL + "/fail", Timeout: "5s", BatchSize: 1},
		Retry:    client.EventRetryPolicy{MaxAttempts: 3, InitialBackoff: "1s", MaxBackoff: "4s"},
		From:     "head",
	})
	emitNotificationTestEvent(t, d, "delete-me-event-2")
	if n := d.dispatchEventDeliveriesDue(t0.Add(2 * time.Second)); n != 1 {
		t.Fatalf("delete pending dispatch = %d", n)
	}
	if _, err := cli.DeleteEventSubscription(delSub.ID); err != nil {
		t.Fatal(err)
	}
	history, err := cli.ListEventDeliveries(delSub.ID, 10)
	if err != nil {
		t.Fatalf("deleted subscription delivery history: %v", err)
	}
	if len(history.Deliveries) != 1 || history.Deliveries[0].State != "skipped" ||
		history.Deliveries[0].LastError != "subscription deleted" {
		t.Fatalf("deleted delivery history = %+v", history)
	}
	if _, err := cli.GetEventSubscription(delSub.ID); err == nil {
		t.Fatal("deleted subscription still readable")
	}
	recreated, err := cli.CreateEventSubscription(client.EventSubscription{
		SchemaVersion: 1, Name: "delete-me", Enabled: true,
		Filter:   client.EventFilter{Types: []string{"notification.test"}},
		Delivery: client.EventDeliveryConfig{Mode: "webhook", URL: hook.URL + "/ok", Timeout: "5s", BatchSize: 1},
		Retry:    client.EventRetryPolicy{MaxAttempts: 3, InitialBackoff: "1s", MaxBackoff: "4s"},
	}, "")
	if err != nil {
		t.Fatal(err)
	}
	if recreated.ID == delSub.ID {
		t.Fatalf("recreated subscription reused deleted id %s", delSub.ID)
	}
	if _, err := cli.GetEventSubscription(delSub.ID); err == nil {
		t.Fatal("deleted subscription became readable after id recreation")
	}
	// The recreated subscription starts clean and delivers new events.
	emitNotificationTestEvent(t, d, "delete-me-new")
	if n := d.dispatchEventDeliveriesDue(t0.Add(3 * time.Second)); n != 1 {
		t.Fatalf("recreated dispatch = %d, want 1", n)
	}
	newHist, err := cli.ListEventDeliveries(recreated.ID, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(newHist.Deliveries) != 1 || newHist.Deliveries[0].State != "delivered" {
		t.Fatalf("recreated deliveries = %+v", newHist)
	}
	// The old subscription's files remain retained for audit/backup.
	if _, err := os.Stat(filepath.Join(state, stateinventory.RootEvents, "deliveries", delSub.ID+"__"+history.Deliveries[0].EventID+".json")); err != nil {
		t.Fatalf("old delivery file missing after delete: %v", err)
	}
}

func TestEventsSSEReconnectFormEdgeCases(t *testing.T) {
	state := t.TempDir()
	d := newEventTestDaemon(state)
	evs := []events.Envelope{
		emitJobFailure(t, d, "sse-edge-1", "one"),
		emitJobFailure(t, d, "sse-edge-2", "two"),
		emitJobFailure(t, d, "sse-edge-3", "three"),
	}
	srv := httptest.NewServer(d.apiHandler())
	defer srv.Close()
	// Numeric Last-Event-ID resumes exclusively after that sequence.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/api/v1/events/stream", nil)
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("Last-Event-ID", "2")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("numeric Last-Event-ID status = %d %s", resp.StatusCode, body)
	}
	sr := &eventSSEReader{body: resp.Body, reader: bufio.NewReader(resp.Body)}
	got := sr.next(t, 3*time.Second)
	if got.ID != evs[2].ID || got.Env.Seq != 3 {
		t.Fatalf("numeric Last-Event-ID event = %+v", got)
	}
	cancel()
	resp.Body.Close()
	// Query cursor takes precedence over Last-Event-ID when both are sent.
	page, err := client.New(strings.TrimPrefix(srv.URL, "http://")).ListEvents(client.EventListOptions{From: "beginning", Limit: 2})
	if err != nil {
		t.Fatal(err)
	}
	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel2()
	req2, _ := http.NewRequestWithContext(ctx2, http.MethodGet, srv.URL+"/api/v1/events/stream?cursor="+page.NextCursor, nil)
	req2.Header.Set("Last-Event-ID", evs[0].ID)
	resp2, err := http.DefaultClient.Do(req2)
	if err != nil {
		t.Fatal(err)
	}
	defer resp2.Body.Close()
	if resp2.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp2.Body)
		t.Fatalf("cursor precedence status = %d %s", resp2.StatusCode, body)
	}
	sr2 := &eventSSEReader{body: resp2.Body, reader: bufio.NewReader(resp2.Body)}
	prec := sr2.next(t, 3*time.Second)
	if prec.ID != evs[2].ID {
		t.Fatalf("cursor did not take precedence over Last-Event-ID: %+v", prec)
	}
	cancel2()
	resp2.Body.Close()
	// Unknown event ids / malformed Last-Event-ID are rejected before the
	// stream switches protocols.
	for _, bad := range []string{"evt-does-not-exist", "not-a-cursor-or-seq"} {
		req3, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/v1/events/stream", nil)
		req3.Header.Set("Last-Event-ID", bad)
		resp3, err := http.DefaultClient.Do(req3)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp3.Body)
		resp3.Body.Close()
		if resp3.StatusCode != http.StatusBadRequest || !strings.Contains(string(body), "invalid_cursor") {
			t.Fatalf("bad Last-Event-ID %q = %d %s", bad, resp3.StatusCode, body)
		}
	}
}
