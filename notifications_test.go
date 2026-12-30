package main

import (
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
	"sandman/internal/events/notify"
)

func writeNotificationTestSecret(t *testing.T, state, name, value string) {
	t.Helper()
	dir := filepath.Join(state, "secrets")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	rec := map[string]any{
		"name": name, "type": "Opaque", "created": "2026-12-18T00:00:00Z",
		"data": map[string]string{"token": value},
	}
	raw, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name+".json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

func notificationHTTP(t *testing.T, h http.Handler, method, path, body string) (*httptest.ResponseRecorder, []byte) {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec, rec.Body.Bytes()
}

func TestNotificationConfigValidationFilteringAndDeduplication(t *testing.T) {
	state := t.TempDir()
	const sentinel = "sk-SENTINEL-configration-0001"
	writeNotificationTestSecret(t, state, "hook-secret", sentinel)
	d := newQuotaTestDaemon(state)
	mux := http.NewServeMux()
	d.registerNotificationRoutes(mux)
	h := d.auditHTTP(mux)

	cfg := client.NotificationConfig{
		SchemaVersion: client.NotificationSchemaVersion, Enabled: true,
		MaxAttempts: 3, RetryBaseDelay: "1ms", RetryMaxDelay: "4ms",
		Integrations: []client.NotificationIntegration{
			{ID: "hook-fail", Type: "webhook", Enabled: true, Events: []string{"job.failure"}, URL: "https://hooks.example.invalid/jobs", SecretRef: "hook-secret"},
			{ID: "chat-all", Type: "chat", Enabled: true, Events: []string{"job.*"}, URL: "https://chat.example.invalid/webhook", ChatFormat: "slack"},
			{ID: "mail-fail", Type: "email", Enabled: true, Events: []string{"backup.failure"}, Email: &client.NotificationEmail{Host: "smtp.example.test", From: "sandman@example.test", To: []string{"ops@example.test"}, Username: "sandman"}, SecretRef: "hook-secret"},
			{ID: "disabled", Type: "webhook", Enabled: false, Events: []string{"*"}, URL: "https://disabled.example.invalid/hook"},
		},
	}
	rawCfg, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	rec, body := notificationHTTP(t, h, http.MethodPut, "/api/v1/notifications", string(rawCfg))
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT notifications = %d %s", rec.Code, body)
	}
	var st client.NotificationStatus
	if err := json.Unmarshal(body, &st); err != nil {
		t.Fatal(err)
	}
	if !st.Enabled || st.Config.MaxAttempts != 3 || len(st.Config.Integrations) != 4 ||
		st.Config.Integrations[2].Email.Port != 587 {
		t.Fatalf("saved notification status = %+v", st)
	}

	invalid := []string{
		`{"enabled":true,"maxAttempts":21,"integrations":[]}`,
		`{"enabled":true,"retryBaseDelay":"bad","integrations":[]}`,
		`{"enabled":true,"retryBaseDelay":"5s","retryMaxDelay":"1s","integrations":[]}`,
		`{"schemaVersion":2,"enabled":true,"integrations":[]}`,
		`{"enabled":true,"unknown":1,"integrations":[]}`,
		`{"enabled":true,"integrations":[{"id":"a","type":"webhook","url":"ftp://x"}]}`,
		`{"enabled":true,"integrations":[{"id":"a","type":"webhook","url":"https://user:pass@example.test/x"}]}`,
		`{"enabled":true,"integrations":[{"id":"a","type":"webhook"}]}`,
		`{"enabled":true,"integrations":[{"id":"bad id","type":"webhook","url":"https://example.test"}]}`,
		`{"enabled":true,"integrations":[{"id":"a","type":"chat","url":"https://example.test","chatFormat":"teams"}]}`,
		`{"enabled":true,"integrations":[{"id":"a","type":"email","url":"https://example.test"}]}`,
		`{"enabled":true,"integrations":[{"id":"a","type":"email","email":{"host":"h","from":"not-an-email","to":["ops@example.test"]}}]}`,
		`{"enabled":true,"integrations":[{"id":"a","type":"email","email":{"host":"h","from":"a@example.test","to":[]}}]}`,
		`{"enabled":true,"integrations":[{"id":"a","type":"webhook","url":"https://example.test","secretRef":"bad ref"}]}`,
		`{"enabled":true,"integrations":[{"id":"a","type":"webhook","url":"https://example.test","template":"{{"}]}`,
		`{"enabled":true,"integrations":[{"id":"a","type":"webhook","url":"https://example.test"},{"id":"a","type":"chat","url":"https://example.test"}]}`,
		`{"enabled":true,"integrations":[{"id":"a","type":"webhook","url":"https://example.test","events":[""]}]}`,
		`{"enabled":true,"integrations":[]} trailing`,
	}
	for _, raw := range invalid {
		rec, body := notificationHTTP(t, h, http.MethodPut, "/api/v1/notifications", raw)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("invalid notification config %s = %d %s", raw, rec.Code, body)
		}
	}

	// Event filtering + dedup: job.failure matches hook-fail and chat-all.
	ev := client.NotificationEvent{
		ID: "job:j1:failure", Type: "job.failure", Pipeline: "p1", JobID: "j1", State: "failure",
		Reason: "boom " + sentinel, Fields: map[string]string{"token": sentinel, "safe": "keep"},
	}
	added, err := d.emitNotificationEvent(ev)
	if err != nil || added != 2 {
		t.Fatalf("enqueue job.failure = %d, %v", added, err)
	}
	added, err = d.emitNotificationEvent(ev)
	if err != nil || added != 0 {
		t.Fatalf("duplicate event enqueue = %d, %v", added, err)
	}
	// job.success matches only chat-all (job.*).
	if added, err := d.emitNotificationEvent(client.NotificationEvent{ID: "job:j2:success", Type: "job.success", Pipeline: "p1", JobID: "j2", State: "success"}); err != nil || added != 1 {
		t.Fatalf("enqueue job.success = %d, %v", added, err)
	}
	// backup.failure matches only mail-fail.
	if added, err := d.emitNotificationEvent(client.NotificationEvent{ID: "backup:b1:failed", Type: "backup.failure", State: "failed", Reason: "disk full"}); err != nil || added != 1 {
		t.Fatalf("enqueue backup.failure = %d, %v", added, err)
	}
	st2, err := d.notificationStatus()
	if err != nil {
		t.Fatal(err)
	}
	if st2.Pending != 4 || len(st2.Deliveries) != 4 {
		t.Fatalf("pending deliveries = %+v", st2)
	}
	for _, del := range st2.Deliveries {
		if del.IntegrationID == "disabled" {
			t.Fatalf("disabled integration received delivery: %+v", del)
		}
	}
	// No persisted config/state/status may contain the sentinel secret.
	statusRaw, _ := json.Marshal(st2)
	if strings.Contains(string(statusRaw), sentinel) {
		t.Fatalf("status leaked secret: %s", statusRaw)
	}
	for _, p := range []string{
		filepath.Join(state, "notifications", "config.json"),
		filepath.Join(state, "notifications", "state.json"),
	} {
		raw, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(raw), sentinel) {
			t.Fatalf("%s leaked secret: %s", p, raw)
		}
		if p == filepath.Join(state, "notifications", "state.json") &&
			(!strings.Contains(string(raw), "[REDACTED]") || strings.Contains(string(raw), `"safe":"keep"`)) {
			t.Fatalf("state event fields were not sanitized: %s", raw)
		}
	}

	// Test endpoint enqueues, and a repeated explicit eventId dedups.
	testBody := `{"eventId":"manual-1","eventType":"job.failure","pipeline":"p1","jobId":"manual-job","reason":"manual"}`
	rec, body = notificationHTTP(t, h, http.MethodPost, "/api/v1/notifications/test", testBody)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST test = %d %s", rec.Code, body)
	}
	rec, body = notificationHTTP(t, h, http.MethodPost, "/api/v1/notifications/test", testBody)
	if rec.Code != http.StatusOK || !strings.Contains(string(body), `"pending":6`) {
		t.Fatalf("POST duplicate test = %d %s", rec.Code, body)
	}

	// Config and pending deliveries survive restart.
	restarted := newQuotaTestDaemon(state)
	st3, err := restarted.notificationStatus()
	if err != nil {
		t.Fatal(err)
	}
	if !st3.Enabled || st3.Config.MaxAttempts != 3 || st3.Pending != 6 {
		t.Fatalf("restarted notification status = %+v", st3)
	}
}

func installNotificationManager(t *testing.T, d *daemon, opts notify.Options) {
	t.Helper()
	opts.Resolve = d.deliverySecret
	m, err := notify.Open(filepath.Join(d.state, "notifications"), opts)
	if err != nil {
		t.Fatal(err)
	}
	d.runtime().notifyMgr = m
}

func TestNotificationRetriesRestartRedactionAndBoundedDead(t *testing.T) {
	state := t.TempDir()
	const sentinel = "sk-SENTINEL-delivery-987654"
	writeNotificationTestSecret(t, state, "hook-secret", sentinel)
	var mu sync.Mutex
	var flakyCalls, deadCalls int32
	var capturedBodies, capturedAuth []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		capturedBodies = append(capturedBodies, string(body))
		capturedAuth = append(capturedAuth, r.Header.Get("Authorization"))
		mu.Unlock()
		switch r.URL.Path {
		case "/flaky":
			n := atomic.AddInt32(&flakyCalls, 1)
			if n == 1 {
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = fmt.Fprintf(w, "temporary failure token=%s", sentinel)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		case "/dead":
			atomic.AddInt32(&deadCalls, 1)
			http.Error(w, "always failing "+sentinel, http.StatusServiceUnavailable)
		default:
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer server.Close()

	d := newQuotaTestDaemon(state)
	cfg := client.NotificationConfig{
		SchemaVersion: client.NotificationSchemaVersion, Enabled: true,
		MaxAttempts: 3, RetryBaseDelay: "1s", RetryMaxDelay: "2s",
		Integrations: []client.NotificationIntegration{
			{ID: "flaky", Type: "webhook", Enabled: true, Events: []string{"job.failed"}, URL: server.URL + "/flaky", SecretRef: "hook-secret"},
			{ID: "dead", Type: "webhook", Enabled: true, Events: []string{"job.warning"}, URL: server.URL + "/dead"},
		},
	}
	t0 := time.Date(2026, 12, 19, 0, 0, 0, 0, time.UTC)
	opts := notify.Options{Now: func() time.Time { return t0 }}
	installNotificationManager(t, d, opts)
	if _, err := d.setNotificationConfig(cfg); err != nil {
		t.Fatal(err)
	}
	if added, err := d.emitNotificationEvent(client.NotificationEvent{
		ID: "job:retry-1:failure", Type: "job.failed", Pipeline: "p", JobID: "retry-1", State: "failure",
		Reason: "failed with " + sentinel,
		Fields: map[string]string{"token": sentinel, "safe": "visible", "password": sentinel},
	}); err != nil || added != 1 {
		t.Fatalf("enqueue retry event = %d, %v", added, err)
	}
	if n := d.dispatchNotificationDue(t0); n != 1 {
		t.Fatalf("first dispatch attempted %d, want 1", n)
	}
	mu.Lock()
	firstBody := capturedBodies[0]
	firstAuth := capturedAuth[0]
	mu.Unlock()
	if firstAuth != "Bearer "+sentinel {
		t.Fatalf("auth header = %q", firstAuth)
	}
	if strings.Contains(firstBody, sentinel) || !strings.Contains(firstBody, `"safe":"visible"`) ||
		!strings.Contains(firstBody, `[REDACTED]`) {
		t.Fatalf("delivered body redaction = %s", firstBody)
	}
	st, err := d.notificationStatus()
	if err != nil {
		t.Fatal(err)
	}
	if st.Pending != 1 || st.Deliveries[0].Attempts != 1 || st.Deliveries[0].Status != "pending" ||
		st.Deliveries[0].NextAttemptAt != t0.Add(time.Second).Format(time.RFC3339Nano) ||
		strings.Contains(st.Deliveries[0].LastError, sentinel) || st.Deliveries[0].LastStatusCode != 500 {
		t.Fatalf("after first failed attempt = %+v", st.Deliveries)
	}
	// Backoff: not due before nextAttemptAt.
	if n := d.dispatchNotificationDue(t0.Add(500 * time.Millisecond)); n != 0 {
		t.Fatalf("early dispatch attempted %d, want 0", n)
	}

	// Restart mid-retry: persisted attempt count/backoff and pending state
	// survive; duplicate event enqueue after restart is ignored.
	restarted := newQuotaTestDaemon(state)
	installNotificationManager(t, restarted, opts)
	addedAgain, err := restarted.emitNotificationEvent(client.NotificationEvent{
		ID: "job:retry-1:failure", Type: "job.failed", JobID: "retry-1", State: "failure", Reason: "dup",
	})
	if err != nil || addedAgain != 0 {
		t.Fatalf("post-restart duplicate enqueue = %d, %v", addedAgain, err)
	}
	if n := restarted.dispatchNotificationDue(t0.Add(time.Second)); n != 1 {
		t.Fatalf("post-restart due dispatch attempted %d, want 1", n)
	}
	st2, err := restarted.notificationStatus()
	if err != nil {
		t.Fatal(err)
	}
	if st2.Delivered != 1 || st2.Pending != 0 || st2.Deliveries[0].Attempts != 2 || st2.Deliveries[0].Status != "delivered" {
		t.Fatalf("post-restart delivered status = %+v", st2.Deliveries)
	}
	mu.Lock()
	if len(capturedBodies) != 2 || strings.Contains(capturedBodies[1], sentinel) {
		t.Fatalf("attempt bodies = %v", capturedBodies)
	}
	mu.Unlock()

	// Bounded retries: always-failing endpoint stops at maxAttempts (3) and
	// becomes dead; later dispatches attempt nothing, and errors stay redacted.
	if added, err := restarted.emitNotificationEvent(client.NotificationEvent{
		ID: "job:dead-1:warning", Type: "job.warning", JobID: "dead-1", State: "warning", Reason: "warn",
	}); err != nil || added != 1 {
		t.Fatalf("enqueue dead event = %d, %v", added, err)
	}
	for i, at := range []time.Time{t0, t0.Add(time.Second), t0.Add(3 * time.Second)} {
		if n := restarted.dispatchNotificationDue(at); n != 1 {
			t.Fatalf("dead dispatch %d attempted %d, want 1", i, n)
		}
	}
	if n := restarted.dispatchNotificationDue(t0.Add(20 * time.Second)); n != 0 {
		t.Fatalf("dead dispatch retried after exhausted attempts: %d", n)
	}
	if got := atomic.LoadInt32(&deadCalls); got != 3 {
		t.Fatalf("dead endpoint calls = %d, want 3", got)
	}
	st3, err := restarted.notificationStatus()
	if err != nil {
		t.Fatal(err)
	}
	foundDead := false
	for _, del := range st3.Deliveries {
		if del.EventID == "job:dead-1:warning" {
			foundDead = true
			if del.Status != "dead" || del.Attempts != 3 || del.MaxAttempts != 3 || del.NextAttemptAt != "" ||
				strings.Contains(del.LastError, sentinel) || !strings.Contains(del.LastError, "[REDACTED]") {
				t.Fatalf("dead delivery = %+v", del)
			}
		}
	}
	if !foundDead {
		t.Fatalf("dead delivery missing: %+v", st3.Deliveries)
	}
	for _, p := range []string{
		filepath.Join(state, "notifications", "config.json"),
		filepath.Join(state, "notifications", "state.json"),
	} {
		raw, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(raw), sentinel) {
			t.Fatalf("%s recorded sentinel secret: %s", p, raw)
		}
	}
}

func TestNotificationEmailTemplateAndFailureRedaction(t *testing.T) {
	state := t.TempDir()
	const sentinel = "smtp-SENTINEL-password-4242"
	writeNotificationTestSecret(t, state, "mail-secret", sentinel)
	d := newQuotaTestDaemon(state)
	cfg := client.NotificationConfig{
		SchemaVersion: client.NotificationSchemaVersion, Enabled: true,
		MaxAttempts: 2, RetryBaseDelay: "1s", RetryMaxDelay: "1s",
		Integrations: []client.NotificationIntegration{{
			ID: "mail", Type: "email", Enabled: true, Events: []string{"backup.failure"},
			SecretRef: "mail-secret",
			Template:  "event={{.Type}} pipeline={{.Pipeline}} reason={{.Reason}}",
			Email:     &client.NotificationEmail{Host: "smtp.example.test", From: "sandman@example.test", To: []string{"ops@example.test"}, Username: "sandman"},
		}},
	}
	t0 := time.Date(2026, 12, 19, 1, 0, 0, 0, time.UTC)
	var gotHost, gotUser, gotPass, gotFrom, gotMsg string
	var gotTo []string
	emailErr := error(nil)
	send := func(host string, port int, username, password, from string, to []string, msg []byte) error {
		gotHost, gotUser, gotPass, gotFrom, gotMsg = host, username, password, from, string(msg)
		gotTo = append([]string(nil), to...)
		return emailErr
	}
	installNotificationManager(t, d, notify.Options{Now: func() time.Time { return t0 }, SendEmail: send})
	if _, err := d.setNotificationConfig(cfg); err != nil {
		t.Fatal(err)
	}
	// First delivery succeeds; template output and headers are observable.
	if added, err := d.emitNotificationEvent(client.NotificationEvent{
		ID: "backup:mail-1:failed", Type: "backup.failure", Pipeline: "backup", State: "failed",
		Reason: "token=" + sentinel + " disk full",
		Fields: map[string]string{"secret": sentinel},
	}); err != nil || added != 1 {
		t.Fatalf("enqueue email event = %d, %v", added, err)
	}
	if n := d.dispatchNotificationDue(t0); n != 1 {
		t.Fatalf("email dispatch attempted %d", n)
	}
	if gotHost != "smtp.example.test" || gotUser != "sandman" || gotPass != sentinel ||
		gotFrom != "sandman@example.test" || len(gotTo) != 1 || gotTo[0] != "ops@example.test" {
		t.Fatalf("email transport args = host=%q user=%q pass=%q from=%q to=%v", gotHost, gotUser, gotPass, gotFrom, gotTo)
	}
	if !strings.Contains(gotMsg, "event=backup.failure") || strings.Contains(gotMsg, sentinel) ||
		!strings.Contains(gotMsg, "[REDACTED]") || !strings.Contains(gotMsg, "Subject: Sandman backup.failure") {
		t.Fatalf("email message = %q", gotMsg)
	}
	st, err := d.notificationStatus()
	if err != nil || st.Delivered != 1 {
		t.Fatalf("email delivered status = %+v %v", st, err)
	}

	// A secret-bearing transport error is redacted in durable state/status.
	emailErr = errors.New("smtp auth failed for " + sentinel)
	if added, err := d.emitNotificationEvent(client.NotificationEvent{
		ID: "backup:mail-2:failed", Type: "backup.failure", State: "failed", Reason: "disk full",
	}); err != nil || added != 1 {
		t.Fatalf("enqueue second email event = %d, %v", added, err)
	}
	if n := d.dispatchNotificationDue(t0); n != 1 {
		t.Fatalf("second email dispatch attempted %d", n)
	}
	st2, err := d.notificationStatus()
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, del := range st2.Deliveries {
		if del.EventID == "backup:mail-2:failed" {
			found = true
			if del.Status != "pending" || del.Attempts != 1 || strings.Contains(del.LastError, sentinel) ||
				!strings.Contains(del.LastError, "[REDACTED]") {
				t.Fatalf("failed email delivery = %+v", del)
			}
		}
	}
	if !found {
		t.Fatalf("second email delivery missing: %+v", st2.Deliveries)
	}
	raw, err := os.ReadFile(filepath.Join(state, "notifications", "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), sentinel) {
		t.Fatalf("notification state recorded SMTP secret: %s", raw)
	}
}
