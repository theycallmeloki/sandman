package cli

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"sandman/client"
)

func TestQuotasCLIStatusSetAndErrors(t *testing.T) {
	oldAddr := addr
	defer func() { addr = oldAddr }()
	var (
		mu       sync.Mutex
		cfg      = client.QuotaConfig{SchemaVersion: 1, Enabled: true, DefaultAdmission: "refuse", Fleet: client.QuotaLimits{Concurrency: 2}}
		putCalls int
	)
	status := func() client.QuotaStatus {
		return client.QuotaStatus{
			SchemaVersion: client.QuotaSchemaVersion, GeneratedAt: "2026-12-19T00:00:00Z",
			Enabled: cfg.Enabled, DefaultAdmission: cfg.DefaultAdmission, Config: cfg,
			FleetUsage: client.QuotaUsage{Concurrency: 1}, PipelineUsage: map[string]client.QuotaUsage{"pipe-a": {CPUMillis: 1000, Concurrency: 1}},
			ActiveJobs:  []client.QuotaActiveJob{{JobID: "job-1", Pipeline: "pipe-a", CPUMillis: 1000, StartedAt: "2026-12-19T00:00:00Z"}},
			WaitingJobs: []client.QuotaWaitingJob{}, Diagnostics: []client.QuotaDiagnostic{},
		}
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/quotas/status":
			_ = json.NewEncoder(w).Encode(status())
		case r.Method == http.MethodPut && r.URL.Path == "/api/v1/quotas":
			var body client.QuotaConfig
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				_ = json.NewEncoder(w).Encode(map[string]string{"error": "invalid"})
				return
			}
			putCalls++
			cfg = body
			_ = json.NewEncoder(w).Encode(status())
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	SetAddr(strings.TrimPrefix(srv.URL, "http://"))
	defer SetAddr(oldAddr)

	out, errOut, err := runJSONContractCommand(t, newQuotasCmd(), "status", "--json")
	if err != nil || errOut != "" {
		t.Fatalf("quotas status --json error=%v stderr=%s", err, errOut)
	}
	var st client.QuotaStatus
	if err := json.Unmarshal([]byte(out), &st); err != nil || st.SchemaVersion != client.QuotaSchemaVersion || len(st.ActiveJobs) != 1 {
		t.Fatalf("quotas status JSON = %s err=%v", out, err)
	}
	human, err := runCLICommand(t, newQuotasCmd(), "status")
	if err != nil || !strings.Contains(human, "fleet usage") || !strings.Contains(human, "pipeline pipe-a") {
		t.Fatalf("quotas status human = %q err=%v", human, err)
	}

	cfgPath := filepath.Join(t.TempDir(), "quotas.json")
	if err := os.WriteFile(cfgPath, []byte(`{"schemaVersion":1,"enabled":true,"defaultAdmission":"queue","fleet":{"concurrency":4}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	out, errOut, err = runJSONContractCommand(t, newQuotasCmd(), "set", "--file", cfgPath, "--json")
	if err != nil || errOut != "" {
		t.Fatalf("quotas set error=%v stderr=%s", err, errOut)
	}
	if putCalls != 1 || !strings.Contains(out, `"concurrency": 4`) {
		t.Fatalf("quotas set calls=%d out=%s", putCalls, out)
	}
	stdinCmd := newQuotasCmd()
	stdinCmd.SetIn(strings.NewReader(`{"schemaVersion":1,"enabled":false}`))
	if _, err := runCLICommand(t, stdinCmd, "set", "--file", "-"); err != nil {
		t.Fatalf("quotas set stdin: %v", err)
	}
}

func TestNotificationsCLIStatusSetTestAndErrors(t *testing.T) {
	oldAddr := addr
	defer func() { addr = oldAddr }()
	var (
		mu       sync.Mutex
		cfg      = client.NotificationConfig{SchemaVersion: 1, Enabled: true, MaxAttempts: 5, RetryBaseDelay: "1s", RetryMaxDelay: "5m", Integrations: []client.NotificationIntegration{{ID: "hook", Type: "webhook", Enabled: true, URL: "https://example.invalid/hook"}}}
		putCalls int
		testCall map[string]string
	)
	status := func() client.NotificationStatus {
		return client.NotificationStatus{
			SchemaVersion: client.NotificationSchemaVersion, GeneratedAt: "2026-12-19T00:00:00Z",
			Enabled: cfg.Enabled, Config: cfg, Pending: 1,
			Deliveries: []client.NotificationDelivery{{ID: "evt|hook", EventID: "evt", EventType: "job.failure", IntegrationID: "hook", IntegrationType: "webhook", Status: "pending", Attempts: 1, MaxAttempts: 5, NextAttemptAt: "2026-12-19T00:01:00Z", LastError: "http status 500: [REDACTED]"}},
		}
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/notifications/status":
			_ = json.NewEncoder(w).Encode(status())
		case r.Method == http.MethodPut && r.URL.Path == "/api/v1/notifications":
			var body client.NotificationConfig
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				_ = json.NewEncoder(w).Encode(map[string]string{"error": "invalid"})
				return
			}
			putCalls++
			cfg = body
			_ = json.NewEncoder(w).Encode(status())
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/notifications/test":
			testCall = map[string]string{}
			_ = json.NewDecoder(r.Body).Decode(&testCall)
			_ = json.NewEncoder(w).Encode(status())
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	SetAddr(strings.TrimPrefix(srv.URL, "http://"))
	defer SetAddr(oldAddr)

	out, errOut, err := runJSONContractCommand(t, newNotificationsCmd(), "status", "--json")
	if err != nil || errOut != "" {
		t.Fatalf("notifications status --json error=%v stderr=%s", err, errOut)
	}
	var st client.NotificationStatus
	if err := json.Unmarshal([]byte(out), &st); err != nil || st.SchemaVersion != client.NotificationSchemaVersion || st.Pending != 1 {
		t.Fatalf("notifications status JSON = %s err=%v", out, err)
	}
	human, err := runCLICommand(t, newNotificationsCmd(), "status")
	if err != nil || !strings.Contains(human, "integration hook") || !strings.Contains(human, "delivery evt|hook") {
		t.Fatalf("notifications status human = %q err=%v", human, err)
	}
	cfgPath := filepath.Join(t.TempDir(), "notifications.json")
	if err := os.WriteFile(cfgPath, []byte(`{"schemaVersion":1,"enabled":true,"maxAttempts":3,"retryBaseDelay":"1s","retryMaxDelay":"2s","integrations":[{"id":"chat","type":"chat","enabled":true,"url":"https://example.invalid/chat","chatFormat":"slack","events":["job.failure"]}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, errOut, err := runJSONContractCommand(t, newNotificationsCmd(), "set", "--file", cfgPath, "--json"); err != nil || errOut != "" {
		t.Fatalf("notifications set error=%v stderr=%s", err, errOut)
	}
	if putCalls != 1 || !strings.Contains(status().Config.Integrations[0].ID, "chat") {
		t.Fatalf("notifications set calls=%d config=%+v", putCalls, cfg)
	}
	if _, errOut, err := runJSONContractCommand(t, newNotificationsCmd(), "test", "--event", "job.failure", "--reason", "manual check", "--json"); err != nil || errOut != "" {
		t.Fatalf("notifications test error=%v stderr=%s", err, errOut)
	}
	if testCall["eventType"] != "job.failure" || testCall["reason"] != "manual check" {
		t.Fatalf("notifications test request = %+v", testCall)
	}
}
