package client

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestWorkerDrainClientStatusActionAndErrors(t *testing.T) {
	var sawDrainBody WorkerDrainRequest
	var sawMethods []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sawMethods = append(sawMethods, r.Method+" "+r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v1/hosts/drain":
			_ = json.NewEncoder(w).Encode(WorkerDrainStatus{
				SchemaVersion:   WorkerDrainSchemaVersion,
				GeneratedAt:     "2026-12-18T00:00:00Z",
				RegisteredHosts: 1,
				DrainedHosts:    1,
				DrainingHosts:   1,
				InFlightJobs:    1,
				LeaseCount:      1,
				Hosts: []WorkerDrainHostStatus{{
					Name: "worker-a", Registered: true, Live: true, Drained: true,
					State: WorkerDrainStateDraining, CancelPolicy: WorkerDrainPolicyCancel,
					Timeout: "30s", Labels: []string{"batch"}, InFlight: 1, LeaseCount: 1,
					Leases: []WorkerDrainLease{{JobID: "job-1", Pipeline: "pipe", GPUs: []int{0}}},
				}},
				Queue: WorkerDrainQueueStatus{
					Unplaced: 1, WaitingOnDrained: 1,
					Jobs: []WorkerDrainQueuedJob{{ID: "job-2", Pipeline: "pipe", State: "unplaced", WaitingOn: []string{"worker-a"}}},
				},
			})
		case "POST /api/v1/hosts/worker-a/drain":
			if err := json.NewDecoder(r.Body).Decode(&sawDrainBody); err != nil {
				t.Fatalf("decode request: %v", err)
			}
			_ = json.NewEncoder(w).Encode(WorkerDrainResult{
				SchemaVersion: WorkerDrainSchemaVersion,
				Action:        WorkerDrainActionDrain,
				Host: WorkerDrainHostStatus{
					Name: "worker-a", Registered: true, Drained: true,
					State: WorkerDrainStateDraining, CancelPolicy: WorkerDrainPolicyCancel,
					Timeout: "30s", InFlight: 1, LeaseCount: 1, WaitingJobs: 1,
					Leases: []WorkerDrainLease{{JobID: "job-1", Pipeline: "pipe"}},
				},
			})
		case "POST /api/v1/hosts/worker-a/undrain":
			_ = json.NewEncoder(w).Encode(WorkerDrainResult{
				SchemaVersion: WorkerDrainSchemaVersion,
				Action:        WorkerDrainActionUndrain,
				Host:          WorkerDrainHostStatus{Name: "worker-a", Registered: true, Live: true, State: WorkerDrainStateActive, Schedulable: true, Leases: []WorkerDrainLease{}},
			})
		case "POST /api/v1/hosts/missing/undrain":
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]string{
				"error": `host "missing" is not registered and has no drain state`,
				"code":  WorkerDrainCodeHostNotFound,
				"host":  "missing",
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	c := New(strings.TrimPrefix(srv.URL, "http://"))

	st, err := c.WorkerDrainStatus()
	if err != nil {
		t.Fatalf("WorkerDrainStatus: %v", err)
	}
	if st.SchemaVersion != 1 || st.DrainedHosts != 1 || st.DrainingHosts != 1 ||
		len(st.Hosts) != 1 || st.Hosts[0].Name != "worker-a" ||
		len(st.Hosts[0].Leases) != 1 || st.Hosts[0].Leases[0].JobID != "job-1" ||
		st.Queue.WaitingOnDrained != 1 {
		t.Fatalf("status = %+v", st)
	}

	res, err := c.DrainWorker("worker-a", WorkerDrainRequest{
		Timeout:      "30s",
		CancelPolicy: WorkerDrainPolicyCancel,
		Reason:       "maintenance",
	})
	if err != nil {
		t.Fatalf("DrainWorker: %v", err)
	}
	if sawDrainBody.Timeout != "30s" || sawDrainBody.CancelPolicy != WorkerDrainPolicyCancel ||
		sawDrainBody.Reason != "maintenance" {
		t.Fatalf("drain request body = %+v", sawDrainBody)
	}
	if res.Action != WorkerDrainActionDrain || res.Host.State != WorkerDrainStateDraining ||
		res.Host.InFlight != 1 || res.Host.WaitingJobs != 1 {
		t.Fatalf("drain result = %+v", res)
	}

	undrained, err := c.UndrainWorker("worker-a")
	if err != nil {
		t.Fatalf("UndrainWorker: %v", err)
	}
	if undrained.Action != WorkerDrainActionUndrain || undrained.Host.Drained ||
		undrained.Host.State != WorkerDrainStateActive || !undrained.Host.Schedulable {
		t.Fatalf("undrain result = %+v", undrained)
	}

	_, err = c.UndrainWorker("missing")
	var we *WorkerDrainError
	if !errors.As(err, &we) || we.Status != http.StatusNotFound ||
		we.Code != WorkerDrainCodeHostNotFound || we.Host != "missing" ||
		!strings.Contains(we.Message, "no drain state") {
		t.Fatalf("structured error = %#v", err)
	}
	_ = sawMethods
}

func TestWorkerDrainClientEmptyBodyAndNonJSONErrorFallback(t *testing.T) {
	var rawBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b := make([]byte, 64)
		n, _ := r.Body.Read(b)
		rawBody = string(b[:n])
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/undrain") {
			_ = json.NewEncoder(w).Encode(WorkerDrainResult{
				SchemaVersion: 1, Action: WorkerDrainActionUndrain,
				Host: WorkerDrainHostStatus{Name: "n", State: WorkerDrainStateActive, Leases: []WorkerDrainLease{}},
			})
			return
		}
		_ = json.NewEncoder(w).Encode(WorkerDrainResult{
			SchemaVersion: 1, Action: WorkerDrainActionDrain,
			Host: WorkerDrainHostStatus{Name: "n", Drained: true, State: WorkerDrainStateDrained, Leases: []WorkerDrainLease{}},
		})
	}))
	defer srv.Close()
	c := New(strings.TrimPrefix(srv.URL, "http://"))
	if _, err := c.DrainWorker("n", WorkerDrainRequest{}); err != nil {
		t.Fatalf("empty DrainWorker: %v", err)
	}
	if strings.TrimSpace(rawBody) != "{}" {
		t.Fatalf("empty drain body = %q, want {}", rawBody)
	}
	if _, err := c.UndrainWorker("n"); err != nil {
		t.Fatalf("UndrainWorker: %v", err)
	}

	// A non-JSON 404 still surfaces the standard *Error fallback.
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "not found", http.StatusNotFound)
	}))
	defer bad.Close()
	cb := New(strings.TrimPrefix(bad.URL, "http://"))
	if _, err := cb.WorkerDrainStatus(); err == nil {
		t.Fatal("expected error from non-JSON 404")
	} else {
		var ce *Error
		if !errors.As(err, &ce) || ce.Status != http.StatusNotFound {
			t.Fatalf("fallback error = %#v", err)
		}
	}
}
