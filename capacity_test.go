package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"sandman/client"
	"sandman/internal/capacity"
	"sandman/internal/stateinventory"
)

func capacityHTTP(t *testing.T, h http.Handler, method, path, body string) (*httptest.ResponseRecorder, []byte) {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec, rec.Body.Bytes()
}

func capacityTestHost(t *testing.T, d *daemon, name string, labels []string, cpu, mem, disk int64, maxInFlight int, gpus []GpuInfo, reservedCPU, reservedMem, reservedDisk int64, inFlight int) {
	t.Helper()
	d.hosts.register(name, "127.0.0.1:1", labels, gpus)
	r := d.hosts
	r.mu.Lock()
	defer r.mu.Unlock()
	h := r.hosts[name]
	now := r.clock().UTC().Format(time.RFC3339Nano)
	h.CPUCapacityMillis = cpu
	h.MemoryCapacityBytes = mem
	h.DiskCapacityBytes = disk
	h.MaxInFlight = maxInFlight
	h.MetricsReportedAt = now
	h.Health = "healthy"
	h.HealthReportedAt = now
	if reservedCPU > 0 || reservedMem > 0 || reservedDisk > 0 || inFlight > 0 {
		r.leaseSeq++
		r.leases[r.leaseSeq] = &placementLease{
			id: r.leaseSeq, host: name, jobID: "lease-job", acquiredAt: now,
			cpuMillis: reservedCPU, memoryBytes: reservedMem, diskBytes: reservedDisk,
		}
		if inFlight > 1 {
			for i := 1; i < inFlight; i++ {
				r.leaseSeq++
				r.leases[r.leaseSeq] = &placementLease{id: r.leaseSeq, host: name, jobID: "lease-job", acquiredAt: now}
			}
		}
	}
}

func capacityTestConfig() client.CapacityConfig {
	return client.CapacityConfig{
		SchemaVersion: 1,
		History: client.CapacityHistoryConfig{
			Enabled: true, SampleInterval: "10s", MaxAge: "1h",
			MaxBytes: 1 << 20, SegmentBytes: 64 << 10, MaxScopes: 4, MaxHosts: 2,
		},
		Forecast: client.CapacityForecastConfig{Window: "5m", Horizon: "5m", MinSamples: 3},
		Scheduling: client.CapacitySchedulingConfig{
			PolicyVersion: client.CapacitySchedulingV1, PredictionMode: client.CapacityPredictionAdvisory,
		},
	}
}

func TestCapacityConfigValidationDefaultsAndPersistence(t *testing.T) {
	state := t.TempDir()
	d := newDiskPressureTestDaemon(t, state)
	setSyntheticDiskPressureStorage(t, d, 1000, 500, true)
	mux := http.NewServeMux()
	d.registerCapacityRoutes(mux)
	h := d.auditHTTP(mux)

	rec, body := capacityHTTP(t, h, http.MethodGet, "/api/v1/capacity/config", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET config = %d %s", rec.Code, body)
	}
	var cfg client.CapacityConfig
	if err := json.Unmarshal(body, &cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.SchemaVersion != 1 || cfg.History.Enabled || cfg.History.SampleInterval != "1m" ||
		cfg.History.MaxAge != "168h" || cfg.History.MaxBytes != 64<<20 ||
		cfg.History.SegmentBytes != 1<<20 || cfg.History.MaxScopes != 256 || cfg.History.MaxHosts != 256 ||
		cfg.Forecast.Window != "1h" || cfg.Forecast.Horizon != "1h" || cfg.Forecast.MinSamples != 3 ||
		cfg.Scheduling.PolicyVersion != client.CapacitySchedulingV1 || cfg.Scheduling.PredictionMode != client.CapacityPredictionAdvisory {
		t.Fatalf("default config = %+v", cfg)
	}

	invalid := []string{
		`{"schemaVersion":2,"history":{"enabled":true}}`,
		`{"history":{"enabled":true},"unknown":1}`,
		`{"history":{"enabled":true}} trailing`,
		`{"history":{"enabled":true,"sampleInterval":"5s"}}`,
		`{"history":{"enabled":true,"sampleInterval":"2h"}}`,
		`{"history":{"enabled":true,"maxAge":"30m"}}`,
		`{"history":{"enabled":true,"maxBytes":1024}}`,
		`{"history":{"enabled":true,"segmentBytes":1024}}`,
		`{"history":{"enabled":true,"maxScopes":-1},"forecast":{"minSamples":3}}`,
		`{"history":{"enabled":true,"maxScopes":1001}}`,
		`{"history":{"enabled":true,"maxHosts":1001}}`,
		`{"forecast":{"window":"1m"}}`,
		`{"forecast":{"horizon":"2d"}}`,
		`{"forecast":{"minSamples":2}}`,
		`{"scheduling":{"policyVersion":"placement-policy-v9"}}`,
		`{"scheduling":{"policyVersion":"placement-policy-v1","predictionMode":"strict"}}`,
		`{"history":{"enabled":false},"scheduling":{"policyVersion":"placement-policy-v2","predictionMode":"advisory"}}`,
		`{"history":{"enabled":true},"scheduling":{"policyVersion":"placement-policy-v2","predictionMode":"lenient"}}`,
	}
	for _, raw := range invalid {
		rec, body := capacityHTTP(t, h, http.MethodPut, "/api/v1/capacity/config", raw)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("invalid config %s = %d %s", raw, rec.Code, body)
		}
		var env struct {
			Error string `json:"error"`
			Code  string `json:"code"`
		}
		_ = json.Unmarshal(body, &env)
		if env.Code != "capacity_config_invalid" {
			t.Fatalf("invalid config code = %q body=%s", env.Code, body)
		}
	}
	if _, err := os.Stat(filepath.Join(state, stateinventory.RootCapacity, capacity.ConfigFileName)); !os.IsNotExist(err) {
		t.Fatalf("rejected config wrote config.json (err=%v)", err)
	}

	validCfg := capacityTestConfig()
	validCfg.Scheduling = client.CapacitySchedulingConfig{PolicyVersion: client.CapacitySchedulingV2, PredictionMode: client.CapacityPredictionStrict}
	raw, _ := json.Marshal(validCfg)
	rec, body = capacityHTTP(t, h, http.MethodPut, "/api/v1/capacity/config", string(raw))
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT valid config = %d %s", rec.Code, body)
	}
	if err := json.Unmarshal(body, &cfg); err != nil {
		t.Fatal(err)
	}
	if !cfg.History.Enabled || cfg.History.SampleInterval != "10s" || cfg.Scheduling.PolicyVersion != client.CapacitySchedulingV2 ||
		cfg.Scheduling.PredictionMode != client.CapacityPredictionStrict {
		t.Fatalf("saved config = %+v", cfg)
	}
	cfgPath := filepath.Join(state, stateinventory.RootCapacity, capacity.ConfigFileName)
	if info, err := os.Stat(cfgPath); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("capacity config file = %v err=%v want 0600", info, err)
	}
	// Config survives restart and is read by a fresh daemon instance.
	restarted := newDiskPressureTestDaemon(t, state)
	setSyntheticDiskPressureStorage(t, restarted, 1000, 500, true)
	got, err := restarted.capacityConfig()
	if err != nil {
		t.Fatal(err)
	}
	if !got.History.Enabled || got.History.SampleInterval != "10s" ||
		got.Scheduling.PolicyVersion != client.CapacitySchedulingV2 || got.Scheduling.PredictionMode != client.CapacityPredictionStrict {
		t.Fatalf("restarted config = %+v", got)
	}
	// Config persistence failure is a structured 500 and leaves no partial config.
	brokenState := t.TempDir()
	blocker := filepath.Join(brokenState, stateinventory.RootCapacity)
	if err := os.WriteFile(blocker, []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}
	bd := newDiskPressureTestDaemon(t, brokenState)
	bmux := http.NewServeMux()
	bd.registerCapacityRoutes(bmux)
	bh := bd.auditHTTP(bmux)
	rec, body = capacityHTTP(t, bh, http.MethodPut, "/api/v1/capacity/config", string(raw))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("persist failure = %d %s", rec.Code, body)
	}
	if !strings.Contains(string(body), "capacity_config_persistence_failed") {
		t.Fatalf("persist failure body = %s", body)
	}
	// Capacity config/sample mutations appear in the value-free audit trail.
	auditBytes, err := os.ReadFile(filepath.Join(state, "audit", "mutations.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(auditBytes), "capacity.config.put") || strings.Contains(string(auditBytes), "sampleInterval") {
		t.Fatalf("audit trail = %s", auditBytes)
	}
}

func TestCapacityHistorySamplingBoundsQueryAndRecovery(t *testing.T) {
	state := t.TempDir()
	d := newDiskPressureTestDaemon(t, state)
	setSyntheticDiskPressureStorage(t, d, 1000, 500, true)
	if _, err := d.setQuotaConfig(client.QuotaConfig{
		SchemaVersion: 1, Enabled: true, DefaultAdmission: "refuse",
		Fleet:        client.QuotaLimits{Concurrency: 4},
		Projects:     map[string]client.QuotaLimits{"alpha": {Concurrency: 2}},
		Pipelines:    map[string]client.QuotaLimits{"web": {Concurrency: 1}},
		Workspaces:   map[string]client.QuotaLimits{"ws": {Concurrency: 3}},
		Environments: map[string]client.QuotaLimits{"ws/prod": {Concurrency: 2}},
	}); err != nil {
		t.Fatal(err)
	}
	capacityTestHost(t, d, "host-b", []string{"batch"}, 4000, 4<<30, 40<<30, 4, []GpuInfo{{Index: 0, Busy: true}}, 1000, 1<<30, 4<<30, 1)
	capacityTestHost(t, d, "host-a", []string{"batch"}, 8000, 8<<30, 80<<30, 8, []GpuInfo{{Index: 0}}, 2000, 2<<30, 8<<30, 1)
	if _, err := d.setCapacityConfig(capacityTestConfig()); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	d.registerCapacityRoutes(mux)
	h := d.auditHTTP(mux)

	// Manual sample captures bounded host/scope rows and measured labels.
	rec, body := capacityHTTP(t, h, http.MethodPost, "/api/v1/capacity/history/sample", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("sample = %d %s", rec.Code, body)
	}
	var res client.CapacitySampleResult
	if err := json.Unmarshal(body, &res); err != nil {
		t.Fatal(err)
	}
	if res.CollectedAt == "" || res.Trigger != "manual" || res.Measurement != client.CapacityMeasurementMeasured ||
		res.Segment != 1 || res.SizeBytes <= 0 || !res.Truncated {
		t.Fatalf("sample result = %+v", res)
	}
	if !containsString(res.Missing, "capacity.history.truncated") {
		t.Fatalf("sample missing = %v", res.Missing)
	}
	resp, err := d.queryCapacityHistory(client.CapacityHistoryQuery{}, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if len(resp.Points) != 1 {
		t.Fatalf("history points = %d", len(resp.Points))
	}
	sample := resp.Points[0]
	if sample.Measurement != client.CapacityMeasurementMeasured || sample.SchemaVersion != 1 ||
		!sample.Truncated || len(sample.Hosts) != 2 || len(sample.Scopes) != 4 {
		t.Fatalf("sample = %+v", sample)
	}
	if len(sample.Hosts) != 2 || sample.Hosts[0].Name != "host-a" || sample.Hosts[1].Name != "host-b" ||
		!sample.Hosts[0].Live || sample.Hosts[0].CPUCapacityMillis != 8000 {
		t.Fatalf("sample hosts = %+v", sample.Hosts)
	}
	if sample.Scopes[0].Scope != "fleet" || len(sample.Scopes) != 4 {
		t.Fatalf("sample scopes = %+v", sample.Scopes)
	}
	// maxHosts/maxScopes truncation is deterministic and explicit.
	if _, err := d.setCapacityConfig(func() client.CapacityConfig {
		cfg := capacityTestConfig()
		cfg.History.MaxHosts = 1
		cfg.History.MaxScopes = 2
		return cfg
	}()); err != nil {
		t.Fatal(err)
	}
	rec, body = capacityHTTP(t, h, http.MethodPost, "/api/v1/capacity/history/sample", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("second sample = %d %s", rec.Code, body)
	}
	resp, err = d.queryCapacityHistory(client.CapacityHistoryQuery{}, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	second := resp.Points[len(resp.Points)-1]
	if len(second.Hosts) != 1 || len(second.Scopes) != 2 || !second.Truncated {
		t.Fatalf("bounded sample = hosts %d scopes %d truncated %t", len(second.Hosts), len(second.Scopes), second.Truncated)
	}

	// Scope filtering and validation.
	rec, body = capacityHTTP(t, h, http.MethodGet, "/api/v1/capacity/history?scope=pipeline/web", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("filtered history = %d %s", rec.Code, body)
	}
	var hist client.CapacityHistoryResponse
	if err := json.Unmarshal(body, &hist); err != nil {
		t.Fatal(err)
	}
	if hist.Scope != "pipeline/web" || len(hist.Points) != 1 || len(hist.Points[0].Scopes) != 1 || hist.Points[0].Scopes[0].Name != "web" {
		t.Fatalf("filtered history = %+v", hist)
	}
	for _, bad := range []string{
		"/api/v1/capacity/history?since=not-a-time",
		"/api/v1/capacity/history?since=-1h",
		"/api/v1/capacity/history?since=2026-01-02T00:00:00Z&until=2026-01-01T00:00:00Z",
		"/api/v1/capacity/history?scope=bogus/x",
		"/api/v1/capacity/history?limit=0",
		"/api/v1/capacity/history?limit=nope",
	} {
		rec, body = capacityHTTP(t, h, http.MethodGet, bad, "")
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("bad history query %s = %d %s", bad, rec.Code, body)
		}
		if !strings.Contains(string(body), "capacity_history_invalid_filter") {
			t.Fatalf("bad history query code = %s", body)
		}
	}
	rec, body = capacityHTTP(t, h, http.MethodGet, "/api/v1/capacity/history?limit=1", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("limited history = %d %s", rec.Code, body)
	}
	_ = json.Unmarshal(body, &hist)
	if len(hist.Points) != 1 || !hist.Truncated || !containsString(hist.Missing, "capacity.history.truncated") {
		t.Fatalf("limited history = %+v", hist)
	}

	// Concurrent manual samples are serialized with a structured 409.
	entered := make(chan struct{})
	release := make(chan struct{})
	d.runtime().capacitySampleHook = func() {
		close(entered)
		<-release
	}
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		_, _ = d.sampleCapacityHistory(time.Now().UTC(), "manual")
	}()
	<-entered
	rec, body = capacityHTTP(t, h, http.MethodPost, "/api/v1/capacity/history/sample", "")
	if rec.Code != http.StatusConflict || !strings.Contains(string(body), "capacity_history_sample_in_progress") {
		t.Fatalf("concurrent sample = %d %s", rec.Code, body)
	}
	close(release)
	wg.Wait()
	d.runtime().capacitySampleHook = nil

	// Disabled sampling returns capacity_history_disabled.
	disabledCfg := capacityTestConfig()
	disabledCfg.History.Enabled = false
	if _, err := d.setCapacityConfig(disabledCfg); err != nil {
		t.Fatal(err)
	}
	rec, body = capacityHTTP(t, h, http.MethodPost, "/api/v1/capacity/history/sample", "")
	if rec.Code != http.StatusBadRequest || !strings.Contains(string(body), "capacity_history_disabled") {
		t.Fatalf("disabled sample = %d %s", rec.Code, body)
	}
	if _, err := d.setCapacityConfig(capacityTestConfig()); err != nil {
		t.Fatal(err)
	}

	// Torn tail is ignored with an explicit diagnostic, then truncated before
	// the next append so recovery never concatenates onto a partial line.
	segDir := filepath.Join(state, stateinventory.RootCapacity, capacity.HistoryDirName, capacity.SegmentsDirName)
	segs, err := filepath.Glob(filepath.Join(segDir, "*.jsonl"))
	if err != nil || len(segs) == 0 {
		t.Fatalf("segments = %v err=%v", segs, err)
	}
	lastPath := segs[len(segs)-1]
	f, err := os.OpenFile(lastPath, os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString(`{"schemaVersion":1,"collectedAt":"torn`)
	_ = f.Close()
	rec, body = capacityHTTP(t, h, http.MethodGet, "/api/v1/capacity/history", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("torn history = %d %s", rec.Code, body)
	}
	_ = json.Unmarshal(body, &hist)
	if !containsString(hist.Missing, "capacity.history.torn") || len(hist.Points) < 3 {
		t.Fatalf("torn history response = %+v", hist)
	}
	rec, body = capacityHTTP(t, h, http.MethodPost, "/api/v1/capacity/history/sample", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("sample after torn tail = %d %s", rec.Code, body)
	}
	loaded, err := capacity.LoadHistory(segDir, 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Torn {
		t.Fatal("torn tail still present after append recovery")
	}
	// Corrupt complete line is excluded and reported, never repaired into a value.
	f, err = os.OpenFile(lastPath, os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString("{not-json}\n")
	_ = f.Close()
	loaded, err = capacity.LoadHistory(segDir, 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Corrupt != 1 || !containsString(loaded.Missing, "capacity.history.corrupt") {
		t.Fatalf("corrupt load = %+v", loaded)
	}
	// Newer schema record is refused explicitly by the history query, while
	// the capacity report remains usable with explicit missing history.
	badSeg := filepath.Join(segDir, "00000000000000000999.jsonl")
	if err := os.WriteFile(badSeg, []byte(`{"schemaVersion":2,"collectedAt":"2026-12-21T00:00:00Z"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	rec, body = capacityHTTP(t, h, http.MethodGet, "/api/v1/capacity/history", "")
	if rec.Code != http.StatusInternalServerError || !strings.Contains(string(body), "capacity_history_incompatible") {
		t.Fatalf("newer schema history = %d %s", rec.Code, body)
	}
	rec, body = capacityHTTP(t, h, http.MethodGet, "/api/v1/capacity", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("capacity report with incompatible history = %d %s", rec.Code, body)
	}
	var rep client.CapacityReport
	if err := json.Unmarshal(body, &rep); err != nil {
		t.Fatal(err)
	}
	if !containsString(rep.Missing, "capacity.history.storage") || !containsString(rep.Missing, "trend.history") {
		t.Fatalf("incompatible history report missing = %v", rep.Missing)
	}
	_ = os.Remove(badSeg)

	// Backups include the declared capacity root; reset wipes it.
	out := httptest.NewRecorder()
	if err := d.backupH(out, httptest.NewRequest(http.MethodGet, "/api/v1/backup", nil)); err != nil {
		t.Fatal(err)
	}
	files := backupFilesForTest(t, out.Body.Bytes())
	if _, ok := files["capacity/config.json"]; !ok {
		t.Fatalf("backup missing capacity/config.json (%d files)", len(files))
	}
	if err := d.reset(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(state, stateinventory.RootCapacity)); !os.IsNotExist(err) {
		t.Fatalf("reset left capacity root behind: %v", err)
	}
}

func TestCapacityAPIReportProjectionMetricsAndHealth(t *testing.T) {
	state := t.TempDir()
	d := newDiskPressureTestDaemon(t, state)
	used := 50.0
	d.runtime().storageHealthFn = func() client.StorageHealth {
		return client.StorageHealth{Known: true, TotalBytes: 1000, FreeBytes: int64(1000 - used*10), UsedPercent: used}
	}
	cfg := capacityTestConfig()
	cfg.History.SampleInterval = "1m"
	cfg.Forecast = client.CapacityForecastConfig{Window: "5m", Horizon: "5m", MinSamples: 3}
	if _, err := d.setCapacityConfig(cfg); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	for i := range 3 {
		used = 50 + float64(i)*10
		if _, err := d.sampleCapacityHistory(now.Add(-time.Duration(2-i)*time.Minute), "manual"); err != nil {
			t.Fatalf("sample %d: %v", i, err)
		}
	}
	used = 80
	mux := http.NewServeMux()
	d.registerCapacityRoutes(mux)
	h := d.auditHTTP(mux)
	rec, body := capacityHTTP(t, h, http.MethodGet, "/api/v1/capacity", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("capacity report = %d %s", rec.Code, body)
	}
	var rep client.CapacityReport
	if err := json.Unmarshal(body, &rep); err != nil {
		t.Fatal(err)
	}
	if !rep.History.Known || rep.History.Status != "known" || rep.History.Samples != 3 {
		t.Fatalf("report history = %+v", rep.History)
	}
	if containsString(rep.Missing, "trend.history") {
		t.Fatalf("known history report still missing trend.history: %v", rep.Missing)
	}
	var storage client.CapacityForecast
	for _, f := range rep.Forecasts {
		if f.Resource == "storage" && f.Metric == "usedPercent" {
			storage = f
			break
		}
	}
	if storage.CurrentSource != client.CapacityMeasurementMeasured || storage.Trend != "rising" ||
		storage.Projection == nil || storage.Projection.Estimate != client.CapacityEstimateEstimated ||
		storage.Projection.SamplesMeasured != 3 || storage.Projection.Direction != "rising" ||
		storage.Projection.ProjectedValue == nil || *storage.Projection.ProjectedValue != 100 ||
		storage.ProjectedStatus != "critical" {
		t.Fatalf("report storage forecast = %+v proj=%+v", storage, storage.Projection)
	}
	if rep.Diagnosis.SchemaVersion != 1 || rep.Diagnosis.Status != "ok" {
		t.Fatalf("report diagnosis = %+v", rep.Diagnosis)
	}

	var metricsBuf strings.Builder
	d.emitCapacityMetrics(&metricsBuf, now)
	for _, want := range []string{
		"sandman_capacity_history_enabled 1",
		"sandman_capacity_history_known 1",
		"sandman_capacity_history_samples_total 3",
		"sandman_capacity_history_bytes ",
		"sandman_capacity_forecast_unknown ",
		"sandman_capacity_diagnosis_findings ",
	} {
		if !strings.Contains(metricsBuf.String(), want) {
			t.Fatalf("metrics missing %q:\n%s", want, metricsBuf.String())
		}
	}
	health, err := d.healthReport(now)
	if err != nil {
		t.Fatal(err)
	}
	if health.CapacityHistoryStatus != "known" || !health.CapacityHistoryEnabled ||
		health.CapacityHistorySamplesTotal != 3 || health.CapacityHistoryLastSampleAt == nil {
		t.Fatalf("health capacity diagnostics = %+v", health)
	}
}

func TestCapacitySampleFailureIsRecordedAndReportStaysUsable(t *testing.T) {
	state := t.TempDir()
	d := newDiskPressureTestDaemon(t, state)
	setSyntheticDiskPressureStorage(t, d, 1000, 500, true)
	if _, err := d.setCapacityConfig(capacityTestConfig()); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	d.registerCapacityRoutes(mux)
	h := d.auditHTTP(mux)
	// Block the segments directory with a file to force an append failure.
	if err := os.MkdirAll(filepath.Join(state, stateinventory.RootCapacity, capacity.HistoryDirName), 0o700); err != nil {
		t.Fatal(err)
	}
	blocker := filepath.Join(state, stateinventory.RootCapacity, capacity.HistoryDirName, capacity.SegmentsDirName)
	if err := os.WriteFile(blocker, []byte("not a dir"), 0o600); err != nil {
		t.Fatal(err)
	}
	rec, body := capacityHTTP(t, h, http.MethodPost, "/api/v1/capacity/history/sample", "")
	if rec.Code != http.StatusInternalServerError || !strings.Contains(string(body), "capacity_history_persistence_failed") {
		t.Fatalf("failing sample = %d %s", rec.Code, body)
	}
	diag := d.capacityHealthDiagnostics(time.Now().UTC())
	if diag.Enabled != true || diag.Status != "insufficient" || diag.DroppedTotal != 1 ||
		diag.ConsecutiveFailures != 1 || diag.LastErrorCode != "capacity_history_write_failed" {
		t.Fatalf("failure diagnostics = %+v", diag)
	}
	// The current capacity report remains usable and names the missing history
	// store rather than failing or treating stale data as current.
	rec, body = capacityHTTP(t, h, http.MethodGet, "/api/v1/capacity", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("report after sample failure = %d %s", rec.Code, body)
	}
	var rep client.CapacityReport
	if err := json.Unmarshal(body, &rep); err != nil {
		t.Fatal(err)
	}
	if !containsString(rep.Missing, "capacity.history.storage") || !containsString(rep.Missing, "trend.history") ||
		rep.History.Known || rep.History.TotalSamples != 0 {
		t.Fatalf("report after failure missing=%v history=%+v", rep.Missing, rep.History)
	}
	if len(rep.Forecasts) == 0 {
		t.Fatal("report after failure dropped current forecasts")
	}
}

func TestCapacityAPIReportJSONContract(t *testing.T) {
	state := t.TempDir()
	d := newDiskPressureTestDaemon(t, state)
	setSyntheticDiskPressureStorage(t, d, 1000, 600, true)
	if _, err := d.setQuotaConfig(client.QuotaConfig{
		SchemaVersion: 1, Enabled: true, DefaultAdmission: "refuse",
		Fleet: client.QuotaLimits{Concurrency: 2, MemoryBytes: 4 << 30},
	}); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	d.registerCapacityRoutes(mux)
	h := d.auditHTTP(mux)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/capacity", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("capacity API = %d %s", rec.Code, rec.Body.String())
	}
	var rep client.CapacityReport
	if err := json.Unmarshal(rec.Body.Bytes(), &rep); err != nil {
		t.Fatal(err)
	}
	if rep.SchemaVersion != client.CapacitySchemaVersion || rep.GeneratedAt == "" || !rep.Disk.Known ||
		rep.Disk.UsedPercent != 40 || !rep.Quota.Enabled || rep.Quota.FleetLimits.Concurrency != 2 ||
		!rep.Workers.Known || !rep.GPU.Known || rep.Missing == nil || rep.Warnings == nil || rep.Forecasts == nil {
		t.Fatalf("capacity report = %+v", rep)
	}
	missing := map[string]bool{}
	for _, m := range rep.Missing {
		missing[m] = true
	}
	if !missing["trend.history"] || !missing["cache.stats"] || missing["storage.capacity"] || missing["quota.enforcement"] {
		t.Fatalf("capacity missing = %v", rep.Missing)
	}
	if rep.Status != "ok" {
		t.Fatalf("capacity status = %q, want ok", rep.Status)
	}
	// Both report endpoints return the same contract shape.
	rec2 := httptest.NewRecorder()
	h.ServeHTTP(rec2, httptest.NewRequest(http.MethodGet, "/api/v1/capacity/report", nil))
	if rec2.Code != http.StatusOK {
		t.Fatalf("capacity report alias = %d", rec2.Code)
	}
	var rep2 client.CapacityReport
	if err := json.Unmarshal(rec2.Body.Bytes(), &rep2); err != nil || rep2.SchemaVersion != client.CapacitySchemaVersion {
		t.Fatalf("capacity report alias decode = %+v err=%v", rep2, err)
	}
}
