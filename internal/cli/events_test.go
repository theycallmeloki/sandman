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

func TestEventsCLIListTypesLogSubscriptionsAndDeliveries(t *testing.T) {
	oldAddr := addr
	defer func() { addr = oldAddr }()
	var mu sync.Mutex
	sub := client.EventSubscription{
		SchemaVersion:      1,
		ID:                 "sub-jobs-abcd1234",
		Name:               "jobs-watch",
		Enabled:            true,
		State:              "active",
		Filter:             client.EventFilter{Types: []string{"job.*"}},
		Delivery:           client.EventDeliveryConfig{Mode: "pull", Ordering: "ordered", BatchSize: 100},
		Retry:              client.EventRetryPolicy{MaxAttempts: 8, InitialBackoff: "1s", MaxBackoff: "5m"},
		AcknowledgedCursor: "sme1_cursor",
		CreatedAt:          "2026-12-21T00:00:00Z",
		UpdatedAt:          "2026-12-21T00:00:01Z",
	}
	var createBody client.EventSubscription
	var ackBody client.EventAckRequest
	var replayBody client.EventReplayRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/events":
			if r.URL.Query().Get("types") != "job.*" || r.URL.Query().Get("limit") != "2" {
				http.Error(w, "bad query", http.StatusBadRequest)
				return
			}
			_ = json.NewEncoder(w).Encode(client.EventPage{
				SchemaVersion: 1, LogID: "log-1", Epoch: 1, HeadSeq: 1,
				Events: []client.Event{{
					SchemaVersion: 1, ID: "evt-00000000000000000000000000000001", Seq: 1,
					Type: "job.failure", TypeVersion: 1, OccurredAt: "2026-12-21T00:00:00Z",
					RecordedAt: "2026-12-21T00:00:01Z",
					Subject:    client.EventSubject{Kind: "job", ID: "job-1"},
					Data:       map[string]any{"jobId": "job-1"},
				}},
				NextCursor: "sme1_next", HasMore: false,
				Retention: client.EventRetention{OldestSeq: 1, HeadSeq: 1, OldestRecordedAt: "2026-12-21T00:00:00Z"},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/events/types":
			_ = json.NewEncoder(w).Encode(client.EventTypeRegistry{
				SchemaVersion: 1,
				Types: []client.EventTypeDescriptor{{
					Type: "job.failure", TypeVersion: 1,
					SubjectKinds: []string{"job"}, Fields: []string{"jobId", "pipeline", "state", "reason", "datums"},
				}},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/events/log":
			_ = json.NewEncoder(w).Encode(client.EventLogInfo{
				SchemaVersion: 1, LogID: "log-1", Epoch: 1, HeadSeq: 1, OldestSeq: 1,
				OldestRecordedAt: "2026-12-21T00:00:00Z", SegmentCount: 1, LogBytes: 100,
				RetentionPolicy:   client.EventRetentionPolicy{MaxAge: "168h", MaxBytes: 1 << 30, ProtectUnacked: true, MaxProtectedAge: "24h", DeliveryRetention: "168h"},
				DeliveryCounts:    client.EventDeliveryCounts{Pending: 1},
				SubscriptionCount: 1,
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/events/subscriptions":
			if r.Header.Get("Idempotency-Key") != "key-1" {
				http.Error(w, "missing idempotency", http.StatusBadRequest)
				return
			}
			_ = json.NewDecoder(r.Body).Decode(&createBody)
			_ = json.NewEncoder(w).Encode(sub)
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/events/subscriptions":
			_ = json.NewEncoder(w).Encode(client.EventSubscriptionList{SchemaVersion: 1, Subscriptions: []client.EventSubscription{sub}})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/events/subscriptions/"+sub.ID:
			_ = json.NewEncoder(w).Encode(sub)
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/events/subscriptions/"+sub.ID+"/ack":
			_ = json.NewDecoder(r.Body).Decode(&ackBody)
			acked := sub
			acked.AcknowledgedCursor = ackBody.Cursor
			_ = json.NewEncoder(w).Encode(acked)
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/events/subscriptions/"+sub.ID+"/replay":
			_ = json.NewDecoder(r.Body).Decode(&replayBody)
			_ = json.NewEncoder(w).Encode(sub)
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/events/subscriptions/"+sub.ID+"/deliveries":
			if r.URL.Query().Get("limit") != "5" {
				http.Error(w, "bad limit", http.StatusBadRequest)
				return
			}
			_ = json.NewEncoder(w).Encode(client.EventDeliveryList{
				SchemaVersion: 1, SubscriptionID: sub.ID,
				Deliveries: []client.EventDelivery{{
					SchemaVersion: 1, SubscriptionID: sub.ID, EventID: "evt-1", Seq: 1,
					Attempt: 2, State: "dead", LastStatus: 503,
					CreatedAt: "2026-12-21T00:00:00Z", UpdatedAt: "2026-12-21T00:00:01Z",
				}},
				Counts: client.EventDeliveryCounts{Dead: 1},
			})
		case r.Method == http.MethodDelete && r.URL.Path == "/api/v1/events/subscriptions/"+sub.ID:
			deleted := sub
			deleted.State = "deleted"
			_ = json.NewEncoder(w).Encode(deleted)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	SetAddr(strings.TrimPrefix(srv.URL, "http://"))
	defer SetAddr(oldAddr)

	out, errOut, err := runJSONContractCommand(t, newEventsCmd(), "list", "--from", "beginning", "--types", "job.*", "--limit", "2", "--json")
	if err != nil || errOut != "" {
		t.Fatalf("events list --json error=%v stderr=%s", err, errOut)
	}
	var page client.EventPage
	if err := json.Unmarshal([]byte(out), &page); err != nil || len(page.Events) != 1 || page.Events[0].Seq != 1 || page.NextCursor != "sme1_next" {
		t.Fatalf("events list JSON = %s err=%v", out, err)
	}
	human, err := runCLICommand(t, newEventsCmd(), "list", "--types", "job.*", "--limit", "2")
	if err != nil || !strings.Contains(human, "job.failure") || !strings.Contains(human, "nextCursor=sme1_next") {
		t.Fatalf("events list human = %q err=%v", human, err)
	}
	out, errOut, err = runJSONContractCommand(t, newEventsCmd(), "types", "--json")
	if err != nil || errOut != "" || !strings.Contains(out, `"job.failure"`) {
		t.Fatalf("events types JSON = %s err=%v stderr=%s", out, err, errOut)
	}
	out, errOut, err = runJSONContractCommand(t, newEventsCmd(), "log", "--json")
	if err != nil || errOut != "" || !strings.Contains(out, `"logId": "log-1"`) {
		t.Fatalf("events log JSON = %s err=%v stderr=%s", out, err, errOut)
	}

	cfgPath := filepath.Join(t.TempDir(), "subscription.json")
	if err := os.WriteFile(cfgPath, []byte(`{"schemaVersion":1,"name":"jobs-watch","enabled":true,"filter":{"types":["job.*"]},"delivery":{"mode":"pull"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	out, errOut, err = runJSONContractCommand(t, newEventsCmd(), "subscription", "create", "--file", cfgPath, "--from", "beginning", "--idempotency-key", "key-1", "--json")
	if err != nil || errOut != "" || !strings.Contains(out, `"id": "sub-jobs-abcd1234"`) {
		t.Fatalf("events subscription create = %s err=%v stderr=%s", out, err, errOut)
	}
	if createBody.From != "beginning" || createBody.Name != "jobs-watch" {
		t.Fatalf("created body = %+v", createBody)
	}
	out, errOut, err = runJSONContractCommand(t, newEventsCmd(), "subscription", "list", "--json")
	if err != nil || errOut != "" || !strings.Contains(out, "sub-jobs-abcd1234") {
		t.Fatalf("events subscription list = %s err=%v stderr=%s", out, err, errOut)
	}
	if _, errOut, err := runJSONContractCommand(t, newEventsCmd(), "subscription", "show", sub.ID, "--json"); err != nil || errOut != "" {
		t.Fatalf("events subscription show err=%v stderr=%s", err, errOut)
	}
	ackOut, errOut, err := runJSONContractCommand(t, newEventsCmd(), "subscription", "ack", sub.ID, "--cursor", "sme1_c2", "--json")
	if err != nil || errOut != "" || ackBody.Cursor != "sme1_c2" || !strings.Contains(ackOut, `"acknowledgedCursor": "sme1_c2"`) {
		t.Fatalf("events subscription ack = %s body=%+v err=%v stderr=%s", ackOut, ackBody, err, errOut)
	}
	if _, errOut, err := runJSONContractCommand(t, newEventsCmd(), "subscription", "replay-reset", sub.ID,
		"--cursor", "sme1_c1", "--expected-cursor", "sme1_c2", "--actor", "ops", "--reason", "backfill", "--json"); err != nil || errOut != "" {
		t.Fatalf("events subscription replay-reset err=%v stderr=%s", err, errOut)
	}
	if replayBody.Cursor != "sme1_c1" || replayBody.ExpectedCursor != "sme1_c2" || replayBody.Actor != "ops" || replayBody.Reason != "backfill" {
		t.Fatalf("replay request = %+v", replayBody)
	}
	delOut, errOut, err := runJSONContractCommand(t, newEventsCmd(), "deliveries", sub.ID, "--limit", "5", "--json")
	if err != nil || errOut != "" || !strings.Contains(delOut, `"state": "dead"`) {
		t.Fatalf("events deliveries = %s err=%v stderr=%s", delOut, err, errOut)
	}
	if _, errOut, err := runJSONContractCommand(t, newEventsCmd(), "subscription", "delete", sub.ID, "--json"); err != nil || errOut != "" {
		t.Fatalf("events subscription delete err=%v stderr=%s", err, errOut)
	}
}
