package main

import (
	"bytes"
	"encoding/json"
	"fmt"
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
	"sandman/internal/execution"
	"sandman/internal/store"
)

func newQuotaTestDaemon(state string) *daemon {
	return &daemon{
		state:   state,
		name:    "quota-test",
		store:   store.New(state),
		hosts:   newHostRegistry(time.Minute),
		running: map[string]*runningJob{},
	}
}

func quotaTestPipeline(name, project string) pipelineRec {
	return pipelineRec{Pipeline: client.Pipeline{
		Name:    name,
		Project: project,
		Transform: &client.Transform{ResourceRequests: &client.ResourceRequests{
			CPU: 1, Memory: "100M", Disk: "10M",
		}},
	}}
}

func quotaTestRec(pipeline, id string) (*jobRec, *runningJob) {
	rec := &jobRec{ID: id, Pipeline: pipeline, State: stateQueued}
	rj := &runningJob{pipeline: pipeline, cancelCh: make(chan struct{}), done: make(chan struct{})}
	return rec, rj
}

func writeQuotaTestJobRecord(t *testing.T, state, id, jobState string) {
	t.Helper()
	dir := filepath.Join(state, "jobs", id)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(map[string]any{"id": id, "state": jobState})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "job.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

func quotaHTTP(t *testing.T, h http.Handler, method, path, body string) (*httptest.ResponseRecorder, []byte) {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec, rec.Body.Bytes()
}

func TestQuotaConfigValidationAPIAndPersistence(t *testing.T) {
	state := t.TempDir()
	d := newQuotaTestDaemon(state)
	mux := http.NewServeMux()
	d.registerQuotaRoutes(mux)
	h := d.auditHTTP(mux)

	rec, body := quotaHTTP(t, h, http.MethodGet, "/api/v1/quotas/status", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("initial status = %d %s", rec.Code, body)
	}
	var st client.QuotaStatus
	if err := json.Unmarshal(body, &st); err != nil {
		t.Fatal(err)
	}
	if st.Enabled || st.DefaultAdmission != quotaAdmissionRefuse || len(st.ActiveJobs) != 0 || len(st.Diagnostics) != 0 {
		t.Fatalf("initial quota status = %+v", st)
	}

	valid := `{"enabled":true,"defaultAdmission":"refuse","fleet":{"concurrency":2},"projects":{"proj":{"cpuMillis":1000}},"pipelines":{"pipe-a":{"concurrency":1,"admission":"queue"}},"overrides":[{"scope":"pipeline","name":"pipe-a","priority":5,"limits":{"concurrency":2,"admission":"queue"},"reason":"burst"}]}`
	rec, body = quotaHTTP(t, h, http.MethodPut, "/api/v1/quotas", valid)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT valid = %d %s", rec.Code, body)
	}
	if err := json.Unmarshal(body, &st); err != nil {
		t.Fatal(err)
	}
	if !st.Enabled || st.Config.Fleet.Concurrency != 2 || st.Config.Pipelines["pipe-a"].Concurrency != 1 ||
		len(st.Config.Overrides) != 1 || st.Config.Overrides[0].Priority != 5 {
		t.Fatalf("saved quota status = %+v", st)
	}

	invalid := []string{
		`{"enabled":true,"fleet":{"cpuMillis":-1}}`,
		`{"enabled":true,"defaultAdmission":"sometimes"}`,
		`{"enabled":true,"pipelines":{"pipe-a":{"admission":"queue"}},"fleet":{"admission":"invalid"}}`,
		`{"enabled":true,"projects":{" ":{}}}`,
		`{"enabled":true,"projects":{"bad/name":{}}}`,
		`{"enabled":true,"overrides":[{"scope":"cluster","name":"x","limits":{}}]}`,
		`{"enabled":true,"overrides":[{"scope":"pipeline","limits":{}}]}`,
		`{"enabled":true,"overrides":[{"scope":"fleet","name":"x","limits":{}}]}`,
		`{"enabled":true,"overrides":[{"scope":"fleet","priority":-1,"limits":{}}]}`,
		`{"schemaVersion":2,"enabled":true}`,
		`{"enabled":true,"unknownField":1}`,
		`{"enabled":true} trailing`,
	}
	for _, raw := range invalid {
		rec, body := quotaHTTP(t, h, http.MethodPut, "/api/v1/quotas", raw)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("invalid config %s = %d %s", raw, rec.Code, body)
		}
	}

	// Config survives a daemon restart and is seen by both GET paths.
	restarted := newQuotaTestDaemon(state)
	mux2 := http.NewServeMux()
	restarted.registerQuotaRoutes(mux2)
	h2 := restarted.auditHTTP(mux2)
	rec, body = quotaHTTP(t, h2, http.MethodGet, "/api/v1/quotas", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("restart GET = %d %s", rec.Code, body)
	}
	var restartedSt client.QuotaStatus
	if err := json.Unmarshal(body, &restartedSt); err != nil {
		t.Fatal(err)
	}
	if !restartedSt.Enabled || restartedSt.Config.Fleet.Concurrency != 2 || len(restartedSt.Config.Overrides) != 1 {
		t.Fatalf("restarted quota status = %+v", restartedSt)
	}
}

func TestQuotaAdmissionRefusalQueueOverridesAndRestartAccounting(t *testing.T) {
	state := t.TempDir()
	d := newQuotaTestDaemon(state)
	pl := quotaTestPipeline("pipe-a", "proj-a")
	cfg := client.QuotaConfig{
		Enabled:          true,
		DefaultAdmission: quotaAdmissionRefuse,
		Pipelines: map[string]client.QuotaLimits{
			"pipe-a": {Concurrency: 1, Admission: quotaAdmissionQueue},
		},
		Overrides: []client.QuotaOverride{
			{Scope: "pipeline", Name: "pipe-a", Priority: 1, Limits: client.QuotaLimits{Concurrency: 1, Admission: quotaAdmissionRefuse}},
			{Scope: "pipeline", Name: "pipe-a", Priority: 7, Limits: client.QuotaLimits{Concurrency: 2, Admission: quotaAdmissionQueue}, Reason: "priority override"},
		},
	}
	if _, err := d.setQuotaConfig(cfg); err != nil {
		t.Fatalf("set config: %v", err)
	}
	m, err := d.quotaManager()
	if err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	eff, ok := m.effectiveLimitsLocked("pipeline", "pipe-a")
	m.mu.Unlock()
	if !ok || eff.Concurrency != 2 || eff.Admission != quotaAdmissionQueue {
		t.Fatalf("effective limits = %+v ok=%v", eff, ok)
	}

	rec1, rj1 := quotaTestRec("pipe-a", "job-1")
	rec2, rj2 := quotaTestRec("pipe-a", "job-2")
	rec3, rj3 := quotaTestRec("pipe-a", "job-3")
	for _, id := range []string{"job-1", "job-2", "job-3"} {
		writeQuotaTestJobRecord(t, state, id, stateRunning)
	}
	rel1, dec1, err := d.acquireQuota(pl, rec1, rj1)
	if err != nil || dec1.Status != "admitted" || !dec1.Enforced {
		t.Fatalf("acquire job-1 = %+v %v", dec1, err)
	}
	rel2, dec2, err := d.acquireQuota(pl, rec2, rj2)
	if err != nil || dec2.Status != "admitted" {
		t.Fatalf("acquire job-2 = %+v %v", dec2, err)
	}
	job3Done := make(chan error, 1)
	go func() {
		rel, dec, err := d.acquireQuota(pl, rec3, rj3)
		if err == nil && dec.Status == "admitted" {
			rel()
		}
		job3Done <- err
	}()
	deadline := time.Now().Add(2 * time.Second)
	for {
		st, err := d.quotaStatus()
		if err != nil {
			t.Fatal(err)
		}
		if len(st.ActiveJobs) == 2 && len(st.WaitingJobs) == 1 && st.WaitingJobs[0].JobID == "job-3" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("job-3 never queued: %+v", st)
		}
		time.Sleep(5 * time.Millisecond)
	}
	rel1()
	select {
	case err := <-job3Done:
		if err != nil {
			t.Fatalf("job-3 acquire after release: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("job-3 was not admitted after capacity release")
	}
	rel2()
	st, err := d.quotaStatus()
	if err != nil {
		t.Fatal(err)
	}
	if len(st.ActiveJobs) != 0 || len(st.WaitingJobs) != 0 || st.FleetUsage.Concurrency != 0 {
		t.Fatalf("accounting leak after release: %+v", st)
	}

	// Refusal with structured diagnostics: fleet concurrency 1, refuse.
	cfg2 := client.QuotaConfig{
		Enabled:          true,
		DefaultAdmission: quotaAdmissionRefuse,
		Fleet:            client.QuotaLimits{Concurrency: 1},
	}
	if _, err := d.setQuotaConfig(cfg2); err != nil {
		t.Fatal(err)
	}
	recR1, rjR1 := quotaTestRec("pipe-a", "refuse-1")
	recR2, rjR2 := quotaTestRec("pipe-a", "refuse-2")
	writeQuotaTestJobRecord(t, state, "refuse-1", stateRunning)
	writeQuotaTestJobRecord(t, state, "refuse-2", stateRunning)
	relR1, decR1, err := d.acquireQuota(pl, recR1, rjR1)
	if err != nil || decR1.Status != "admitted" {
		t.Fatalf("acquire refuse-1 = %+v %v", decR1, err)
	}
	_, decRefused, err := d.acquireQuota(pl, recR2, rjR2)
	if err == nil || !strings.Contains(err.Error(), "quota_exceeded") {
		t.Fatalf("acquire refuse-2 err = %v", err)
	}
	if decRefused == nil || decRefused.Status != "refused" || len(decRefused.Diagnostics) != 1 ||
		decRefused.Diagnostics[0].Scope != "fleet" || decRefused.Diagnostics[0].Dimension != "concurrency" ||
		decRefused.Diagnostics[0].Limit != 1 || decRefused.Diagnostics[0].Requested != 1 {
		t.Fatalf("refusal decision = %+v", decRefused)
	}

	// Persisted active reservation survives restart while the job record is
	// running, then is reconciled away once that job is terminal.
	restarted := newQuotaTestDaemon(state)
	st2, err := restarted.quotaStatus()
	if err != nil {
		t.Fatal(err)
	}
	if len(st2.ActiveJobs) != 1 || st2.ActiveJobs[0].JobID != "refuse-1" || st2.FleetUsage.Concurrency != 1 {
		t.Fatalf("restarted active accounting = %+v", st2)
	}
	writeQuotaTestJobRecord(t, state, "refuse-1", stateSuccess)
	restarted2 := newQuotaTestDaemon(state)
	st3, err := restarted2.quotaStatus()
	if err != nil {
		t.Fatal(err)
	}
	if len(st3.ActiveJobs) != 0 || st3.FleetUsage.Concurrency != 0 {
		t.Fatalf("terminal job reservation was not reconciled: %+v", st3)
	}
	relR1()
}

func TestQuotaConcurrentAdmissionsWithoutLeaks(t *testing.T) {
	state := t.TempDir()
	d := newQuotaTestDaemon(state)
	pl := quotaTestPipeline("pipe-concurrent", "proj-concurrent")
	cfg := client.QuotaConfig{
		Enabled:          true,
		DefaultAdmission: quotaAdmissionQueue,
		Fleet:            client.QuotaLimits{Concurrency: 3},
	}
	if _, err := d.setQuotaConfig(cfg); err != nil {
		t.Fatal(err)
	}
	const total = 12
	var active, maxActive atomic.Int32
	var wg sync.WaitGroup
	errs := make(chan error, total)
	for i := range total {
		writeQuotaTestJobRecord(t, state, fmt.Sprintf("concurrent-%d", i), stateRunning)
	}
	for i := range total {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			id := fmt.Sprintf("concurrent-%d", i)
			rec, rj := quotaTestRec("pipe-concurrent", id)
			rel, dec, err := d.acquireQuota(pl, rec, rj)
			if err != nil {
				errs <- err
				return
			}
			if dec.Status != "admitted" {
				errs <- &quotaExceededError{Decision: dec}
				return
			}
			cur := active.Add(1)
			for {
				prev := maxActive.Load()
				if cur <= prev || maxActive.CompareAndSwap(prev, cur) {
					break
				}
			}
			time.Sleep(5 * time.Millisecond)
			active.Add(-1)
			rel()
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent admission error: %v", err)
	}
	if maxActive.Load() > 3 {
		t.Fatalf("max concurrent admissions = %d, limit 3", maxActive.Load())
	}
	st, err := d.quotaStatus()
	if err != nil {
		t.Fatal(err)
	}
	if len(st.ActiveJobs) != 0 || len(st.WaitingJobs) != 0 || st.FleetUsage.Concurrency != 0 || st.FleetUsage.CPUMillis != 0 {
		t.Fatalf("concurrent accounting leak: %+v", st)
	}
	raw, err := os.ReadFile(filepath.Join(state, "quotas", "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	var persisted quotaStateFile
	if err := json.Unmarshal(raw, &persisted); err != nil || len(persisted.Active) != 0 {
		t.Fatalf("persisted state leak: %+v err=%v raw=%s", persisted, err, raw)
	}
}

func TestQuotaOrchestratorRefusalSettlesStructuredJobFailure(t *testing.T) {
	d := newPreflightDaemon(t)
	commitTestFiles(t, d.store, "in", "master", map[string]string{"a.txt": "x"})
	err := d.createPipeline(client.Pipeline{
		Name:    "quota-pipe",
		Project: "quota-proj",
		Transform: &client.Transform{
			Cmd:              []string{"true"},
			ResourceRequests: &client.ResourceRequests{CPU: 1, Memory: "10M"},
		},
		Input: &client.Input{Repo: "in", Glob: "/*"},
	})
	if err != nil {
		t.Fatalf("create pipeline: %v", err)
	}
	if _, err := d.setQuotaConfig(client.QuotaConfig{
		Enabled:          true,
		DefaultAdmission: quotaAdmissionRefuse,
		Fleet:            client.QuotaLimits{CPUMillis: 500},
	}); err != nil {
		t.Fatal(err)
	}
	pl, err := d.loadPipeline("quota-pipe")
	if err != nil {
		t.Fatal(err)
	}
	heads := d.pairHeads(pl.Pipeline.Input)
	rec, err := newJobRecForMode(*pl, heads, "quota-refused-job", execution.ModeNormal, jobPlanOptions{})
	if err != nil {
		t.Fatal(err)
	}
	d.spawnJob(pl, heads, "", rec.ID, rec)
	deadline := time.Now().Add(2 * time.Second)
	var saved jobRec
	for {
		loaded, lerr := d.loadJobRec(rec.ID)
		if lerr == nil && terminalJobState(loaded.State) {
			saved = *loaded
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("quota-refused job %s did not settle as terminal (loaded=%+v err=%v)", rec.ID, loaded, lerr)
		}
		time.Sleep(5 * time.Millisecond)
	}
	if saved.State != stateFailure {
		t.Fatalf("quota-refused job state = %s, want failure", saved.State)
	}
	if !strings.Contains(saved.Reason, "quota_exceeded") {
		t.Fatalf("job failure reason = %q", saved.Reason)
	}
	if saved.Quota == nil || saved.Quota.Status != "refused" || len(saved.Quota.Diagnostics) == 0 ||
		saved.Quota.Diagnostics[0].Scope != "fleet" || saved.Quota.Diagnostics[0].Dimension != "cpuMillis" {
		t.Fatalf("job quota decision = %+v", saved.Quota)
	}
	st, err := d.quotaStatus()
	if err != nil {
		t.Fatal(err)
	}
	if len(st.ActiveJobs) != 0 {
		t.Fatalf("refused job leaked reservation: %+v", st.ActiveJobs)
	}
	// Diagnostics end to end through the JSON API.
	mux := http.NewServeMux()
	d.registerQuotaRoutes(mux)
	h := d.auditHTTP(mux)
	httpRec, httpBody := quotaHTTP(t, h, http.MethodGet, "/api/v1/quotas/status", "")
	if httpRec.Code != http.StatusOK || !bytes.Contains(httpBody, []byte(`"schemaVersion":1`)) {
		t.Fatalf("quota JSON diagnostics = %d %s", httpRec.Code, httpBody)
	}
	if !bytes.Contains(httpBody, []byte(`"defaultAdmission":"refuse"`)) {
		t.Fatalf("quota JSON missing default admission: %s", httpBody)
	}
}
