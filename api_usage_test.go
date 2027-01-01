package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"sandman/client"
	"sandman/internal/report"
)

const (
	usageReportMaxJobs = report.MaxUsageJobs
	usageMissingReason = report.UsageMissingReason
)

func writeUsageTestJob(t *testing.T, d *daemon, rec jobRec) {
	t.Helper()
	dir := d.jobDir(rec.ID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "job.json"), b, 0o644); err != nil {
		t.Fatal(err)
	}
}

func usageTestDoc(cpu *float64, gpuReq int, gpuSeconds float64, gpuMeasured bool) *client.JobUsage {
	return &client.JobUsage{
		SchemaVersion: client.UsageSchemaVersion,
		Provenance: client.UsageProvenance{
			Measured: true,
			Sources:  []string{"job_timestamps", "datum_process_time"},
		},
		CPU: client.UsageCPU{
			Seconds:        cpu,
			ProcessSeconds: 2,
			Measured:       cpu != nil,
			Source:         "runner_process_cpu_time",
		},
		GPU: client.UsageGPU{
			GPURequestPerDatum: gpuReq,
			Devices:            gpuReq,
			Seconds:            gpuSeconds,
			Measured:           gpuMeasured,
			Source:             "allocated_gpu_wall_from_placement_request",
		},
		ExecutionSeconds:        10,
		WallSeconds:             11,
		ProcessSeconds:          2,
		InputTransferredBytes:   100,
		IncrementalStorageBytes: 50,
		Hardware: client.UsageHardware{
			Worker:       "worker-a",
			WorkerLabels: []string{},
		},
	}
}

func newUsageReportFixture(t *testing.T) *daemon {
	t.Helper()
	d, _, _ := ibNewDaemon(t)

	u1 := usageTestDoc(new(0.5), 0, 0, false)
	u1.Provenance.Sources = nil // normalized to [] in the report
	u1.Hardware.WorkerLabels = nil
	u1.CacheAvoidedTransferBytes = 10
	writeUsageTestJob(t, d, jobRec{
		ID: "j1", Pipeline: "p1", State: stateSuccess, Version: 1,
		Started:  "2026-12-19T09:59:00Z",
		Finished: "2026-12-19T10:00:00Z",
		Usage:    u1,
	})

	u2 := usageTestDoc(nil, 2, 20, true)
	u2.WallSeconds = 12
	u2.ProcessSeconds = 3
	u2.InputTransferredBytes = 200
	u2.IncrementalStorageBytes = 100
	u2.CPU.Source = "unavailable"
	u2.Provenance.Sources = []string{"placement_gpu_request", "job_timestamps"}
	writeUsageTestJob(t, d, jobRec{
		ID: "j2", Pipeline: "p1", State: stateSuccess, Version: 1,
		Started:  "2026-12-19T10:59:00Z",
		Finished: "2026-12-19T11:00:00Z",
		ReplayOf: "j1", ReplayMode: "full",
		Usage: u2,
	})

	// Legacy terminal job with no persisted usage document.
	writeUsageTestJob(t, d, jobRec{
		ID: "j3", Pipeline: "p1", State: stateSuccess, Version: 1,
		Started:  "2026-12-19T11:59:00Z",
		Finished: "2026-12-19T12:00:00Z",
	})

	u4 := usageTestDoc(new(1.0), 0, 0, false)
	u4.ExecutionSeconds = 20
	u4.WallSeconds = 21
	u4.ProcessSeconds = 4
	u4.InputTransferredBytes = 300
	u4.CacheAvoidedTransferBytes = 5
	u4.IncrementalStorageBytes = 150
	u4.Rate = &client.UsageRate{Currency: "USD", CPUSecond: 0.01, Source: "configured-test"}
	writeUsageTestJob(t, d, jobRec{
		ID: "j4", Pipeline: "p2", State: stateSuccess, Version: 1,
		Started:  "2026-12-19T07:59:00Z",
		Finished: "2026-12-19T08:00:00Z",
		Usage:    u4,
	})

	// Non-terminal jobs are not part of a usage report.
	writeUsageTestJob(t, d, jobRec{
		ID: "j5", Pipeline: "p1", State: stateRunning, Version: 1,
		Started: "2026-12-19T12:10:00Z",
	})

	// Persisted live cumulative usage: only live jobs, never historical ones.
	if err := d.savePipelineUsage("p1", &client.PipelineUsage{
		SchemaVersion: client.UsageSchemaVersion, Jobs: 1,
		ExecutionSeconds: 10, WallSeconds: 11, ProcessSeconds: 2,
		CPUSeconds: 0.5, CPUKnownJobs: 1,
		InputTransferredBytes: 100, CacheAvoidedTransferBytes: 10, IncrementalStorageBytes: 50,
	}); err != nil {
		t.Fatal(err)
	}
	if err := d.savePipelineUsage("p2", &client.PipelineUsage{
		SchemaVersion: client.UsageSchemaVersion, Jobs: 1,
		ExecutionSeconds: 20, WallSeconds: 21, ProcessSeconds: 4,
		CPUSeconds: 1.0, CPUKnownJobs: 1,
		InputTransferredBytes: 300, CacheAvoidedTransferBytes: 5, IncrementalStorageBytes: 150,
	}); err != nil {
		t.Fatal(err)
	}
	if err := d.savePipeline(&pipelineRec{
		Pipeline: client.Pipeline{Name: "p3"}, State: stateRunning, Version: 1,
	}); err != nil {
		t.Fatal(err)
	}
	if err := d.savePipelineUsage("p3", &client.PipelineUsage{
		SchemaVersion: client.UsageSchemaVersion, Jobs: 1, ExecutionSeconds: 5,
	}); err != nil {
		t.Fatal(err)
	}
	return d
}

func TestUsageReportAPISchemaTotalsFiltersAndDeterminism(t *testing.T) {
	d := newUsageReportFixture(t)
	now := time.Date(2026, 12, 19, 12, 30, 0, 0, time.UTC)

	rep, err := d.buildUsageReport(now, "", "")
	if err != nil {
		t.Fatalf("buildUsageReport: %v", err)
	}
	rep2, err := d.buildUsageReport(now, "", "")
	if err != nil {
		t.Fatalf("buildUsageReport second: %v", err)
	}
	b1, _ := json.Marshal(rep)
	b2, _ := json.Marshal(rep2)
	if string(b1) != string(b2) {
		t.Fatalf("usage report not deterministic:\n%s\n%s", b1, b2)
	}
	if rep.SchemaVersion != client.UsageReportSchemaVersion || rep.GeneratedAt != "2026-12-19T12:30:00Z" {
		t.Fatalf("report header = %+v", rep)
	}
	if rep.Filters.Since != "" || rep.Filters.SinceKind != "none" || rep.Filters.EffectiveSince != "" || rep.Filters.Pipeline != "" {
		t.Fatalf("filters = %+v", rep.Filters)
	}
	if rep.JobsCount != 4 || rep.JobsReturned != 4 || rep.MissingUsageCount != 1 || rep.Truncated {
		t.Fatalf("counts = jobs:%d returned:%d missing:%d truncated:%t",
			rep.JobsCount, rep.JobsReturned, rep.MissingUsageCount, rep.Truncated)
	}
	if rep.Totals.UsageJobs != 3 || rep.Totals.MeasuredJobs != 3 ||
		rep.Totals.CPUKnownJobs != 2 || rep.Totals.CPUUnknownJobs != 1 ||
		rep.Totals.CPUSeconds != 1.5 || rep.Totals.GPUAllocatedJobs != 1 ||
		rep.Totals.GPUSeconds != 20 || rep.Totals.GPURequestPerDatumMax != 2 ||
		rep.Totals.GPUDevicesMax != 2 || rep.Totals.RateConfiguredJobs != 1 ||
		rep.Totals.ExecutionSeconds != 40 || rep.Totals.WallSeconds != 44 ||
		rep.Totals.ProcessSeconds != 9 || rep.Totals.InputTransferredBytes != 600 ||
		rep.Totals.CacheAvoidedTransferBytes != 15 || rep.Totals.IncrementalStorageBytes != 300 {
		t.Fatalf("totals = %+v", rep.Totals)
	}
	if rep.Labels.CPU != "mixed" || rep.Labels.GPU != "allocated_wall" ||
		rep.Labels.Energy != "unknown" || rep.Labels.Rate != "configured" {
		t.Fatalf("labels = %+v", rep.Labels)
	}

	if len(rep.Pipelines) != 2 || rep.Pipelines[0].Pipeline != "p1" || rep.Pipelines[1].Pipeline != "p2" {
		t.Fatalf("pipelines = %+v", rep.Pipelines)
	}
	p1 := rep.Pipelines[0]
	if p1.JobsCount != 3 || p1.UsageJobs != 2 || p1.MissingUsageJobs != 1 ||
		p1.LiveJobs != 2 || p1.HistoricalJobs != 1 {
		t.Fatalf("p1 counts = %+v", p1)
	}
	if p1.Totals.CPUKnownJobs != 1 || p1.Totals.CPUUnknownJobs != 1 || p1.Totals.GPUSeconds != 20 ||
		p1.Totals.InputTransferredBytes != 300 || p1.Totals.CacheAvoidedTransferBytes != 10 ||
		p1.Totals.IncrementalStorageBytes != 150 {
		t.Fatalf("p1 totals = %+v", p1.Totals)
	}
	if p1.Labels.CPU != "mixed" || p1.Labels.GPU != "allocated_wall" || p1.Labels.Rate != "unconfigured" {
		t.Fatalf("p1 labels = %+v", p1.Labels)
	}
	if p1.LiveUsage == nil || p1.LiveUsage.Jobs != 1 || p1.LiveUsage.CPUSeconds != 0.5 ||
		p1.LiveUsage.InputTransferredBytes != 100 {
		t.Fatalf("p1 liveUsage = %+v", p1.LiveUsage)
	}
	if rep.Pipelines[1].Labels.Rate != "configured" {
		t.Fatalf("p2 labels = %+v", rep.Pipelines[1].Labels)
	}

	// Jobs are ordered by pipeline, started time, then id.
	wantIDs := []string{"j1", "j2", "j3", "j4"}
	if len(rep.Jobs) != len(wantIDs) {
		t.Fatalf("jobs = %+v", rep.Jobs)
	}
	for i, id := range wantIDs {
		if rep.Jobs[i].ID != id {
			t.Fatalf("jobs[%d] = %s, want %s", i, rep.Jobs[i].ID, id)
		}
	}
	j1, j2, j3, j4 := rep.Jobs[0], rep.Jobs[1], rep.Jobs[2], rep.Jobs[3]
	if !j1.UsageKnown || j1.Historical || j1.Labels.CPU != "measured" ||
		j1.Labels.GPU != "not_requested" || j1.Labels.Energy != "unknown" ||
		j1.Labels.Rate != "unconfigured" || j1.Usage == nil {
		t.Fatalf("j1 = %+v", j1)
	}
	if j2.Historical != true || j2.UsageKnown != true || j2.Labels.CPU != "unknown" ||
		j2.Labels.GPU != "allocated_wall" || j2.Usage == nil || j2.Usage.GPU.Seconds != 20 {
		t.Fatalf("j2 = %+v", j2)
	}
	if j3.UsageKnown || j3.MissingReason != usageMissingReason || j3.Usage != nil ||
		j3.Labels.CPU != "unknown" || j3.Labels.GPU != "unknown" {
		t.Fatalf("j3 legacy gap = %+v", j3)
	}
	if !j4.UsageKnown || j4.Labels.Rate != "configured" || j4.Usage == nil || j4.Usage.Rate == nil {
		t.Fatalf("j4 = %+v", j4)
	}
	if len(rep.MissingUsage) != 1 || rep.MissingUsage[0].JobID != "j3" ||
		rep.MissingUsage[0].Pipeline != "p1" || rep.MissingUsage[0].Reason != usageMissingReason ||
		rep.MissingUsage[0].Historical {
		t.Fatalf("missingUsage = %+v", rep.MissingUsage)
	}
	raw, _ := json.Marshal(rep)
	for _, bad := range []string{`"missingUsage":null`, `"pipelines":null`, `"jobs":null`, `"sources":null`, `"workerLabels":null`} {
		if strings.Contains(string(raw), bad) {
			t.Fatalf("report JSON contains %s: %s", bad, raw)
		}
	}

	// --since duration is relative to now and filters on terminal finish time.
	repSince, err := d.buildUsageReport(now, "2h", "")
	if err != nil {
		t.Fatal(err)
	}
	if repSince.Filters.Since != "2h" || repSince.Filters.SinceKind != "duration" ||
		repSince.Filters.EffectiveSince != "2026-12-19T10:30:00Z" {
		t.Fatalf("since filters = %+v", repSince.Filters)
	}
	if repSince.JobsCount != 2 || len(repSince.Jobs) != 2 || repSince.Jobs[0].ID != "j2" || repSince.Jobs[1].ID != "j3" {
		t.Fatalf("since jobs = %d %+v", repSince.JobsCount, repSince.Jobs)
	}
	if repSince.MissingUsageCount != 1 || repSince.Totals.UsageJobs != 1 {
		t.Fatalf("since counts = %+v", repSince)
	}

	// RFC3339 timestamp form (inclusive boundary at finish time).
	repTS, err := d.buildUsageReport(now, "2026-12-19T12:00:00+01:00", "")
	if err != nil {
		t.Fatal(err)
	}
	if repTS.Filters.SinceKind != "timestamp" || repTS.Filters.EffectiveSince != "2026-12-19T11:00:00Z" ||
		repTS.JobsCount != 2 {
		t.Fatalf("timestamp filters/count = %+v jobs=%d", repTS.Filters, repTS.JobsCount)
	}

	// Exact pipeline filter.
	repP1, err := d.buildUsageReport(now, "", "p1")
	if err != nil {
		t.Fatal(err)
	}
	if repP1.Filters.Pipeline != "p1" || repP1.JobsCount != 3 || len(repP1.Pipelines) != 1 ||
		repP1.Pipelines[0].Pipeline != "p1" {
		t.Fatalf("pipeline filter = %+v", repP1)
	}
	repMiss, err := d.buildUsageReport(now, "", "p")
	if err != nil {
		t.Fatal(err)
	}
	if repMiss.JobsCount != 0 || len(repMiss.Jobs) != 0 || len(repMiss.Pipelines) != 0 {
		t.Fatalf("missing pipeline filter = %+v", repMiss)
	}
	// A filtered pipeline with no jobs in the window still exposes its
	// persisted live usage when it exists.
	repP3, err := d.buildUsageReport(now, "", "p3")
	if err != nil {
		t.Fatal(err)
	}
	if repP3.JobsCount != 0 || len(repP3.Pipelines) != 1 || repP3.Pipelines[0].Pipeline != "p3" ||
		repP3.Pipelines[0].LiveUsage == nil || repP3.Pipelines[0].LiveUsage.Jobs != 1 {
		t.Fatalf("p3 pipeline row = %+v", repP3)
	}

	// Invalid --since values are validation errors.
	for _, bad := range []string{"nope", "1d", "-1h"} {
		if _, err := d.buildUsageReport(now, bad, ""); err == nil || !strings.Contains(err.Error(), "invalid since") {
			t.Fatalf("since %q err = %v", bad, err)
		}
	}
}

func TestUsageReportAPIEndpointAndValidation(t *testing.T) {
	d := newUsageReportFixture(t)
	mux := http.NewServeMux()
	d.registerUsageRoutes(mux)
	h := d.auditHTTP(mux)

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/usage?since=2026-12-19T10:30:00Z&pipeline=p1", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("usage API = %d %s", rec.Code, rec.Body.String())
	}
	var rep client.UsageReport
	if err := json.Unmarshal(rec.Body.Bytes(), &rep); err != nil {
		t.Fatal(err)
	}
	if rep.SchemaVersion != client.UsageReportSchemaVersion || rep.Filters.Since != "2026-12-19T10:30:00Z" ||
		rep.Filters.SinceKind != "timestamp" || rep.Filters.EffectiveSince != "2026-12-19T10:30:00Z" ||
		rep.Filters.Pipeline != "p1" || rep.JobsCount != 2 ||
		rep.MissingUsageCount != 1 || rep.MissingUsage == nil ||
		rep.Pipelines == nil || rep.Jobs == nil {
		t.Fatalf("endpoint report = %+v", rep)
	}
	if len(rep.Pipelines) != 1 || rep.Pipelines[0].Pipeline != "p1" ||
		rep.Pipelines[0].LiveUsage == nil || rep.Pipelines[0].LiveUsage.Jobs != 1 {
		t.Fatalf("endpoint pipeline = %+v", rep.Pipelines)
	}
	// The persisted live usage document was not mutated by report reads.
	live := d.loadPipelineUsage("p1")
	if live == nil || live.Jobs != 1 || !reflect.DeepEqual(live, rep.Pipelines[0].LiveUsage) {
		t.Fatalf("live usage mutated: %+v vs %+v", live, rep.Pipelines[0].LiveUsage)
	}

	for _, since := range []string{"not-a-duration", "-5m"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/usage?since="+since, nil))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("invalid since %q status = %d %s", since, rec.Code, rec.Body.String())
		}
		var body struct {
			Error string `json:"error"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || !strings.Contains(body.Error, "invalid since") {
			t.Fatalf("invalid since %q body = %q err=%v", since, rec.Body.String(), err)
		}
	}
}

func TestUsageReportBoundedRows(t *testing.T) {
	d := newUsageReportDaemon(t)
	now := time.Date(2026, 12, 19, 12, 30, 0, 0, time.UTC)
	total := usageReportMaxJobs + 2
	for i := range total {
		writeUsageTestJob(t, d, jobRec{
			ID:       fmt.Sprintf("bounded-%04d", i),
			Pipeline: "p", State: stateSuccess, Version: 1,
			Started:  "2026-12-19T10:00:00Z",
			Finished: "2026-12-19T10:01:00Z",
		})
	}
	rep, err := d.buildUsageReport(now, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if rep.JobsCount != total || rep.JobsReturned != usageReportMaxJobs || !rep.Truncated {
		t.Fatalf("bounded counts = jobs:%d returned:%d truncated:%t",
			rep.JobsCount, rep.JobsReturned, rep.Truncated)
	}
	if len(rep.Jobs) != usageReportMaxJobs || len(rep.MissingUsage) != usageReportMaxJobs ||
		rep.MissingUsageCount != total {
		t.Fatalf("bounded rows = jobs:%d missing:%d missingCount:%d",
			len(rep.Jobs), len(rep.MissingUsage), rep.MissingUsageCount)
	}
	if rep.Jobs[0].ID != "bounded-0000" || rep.Jobs[usageReportMaxJobs-1].ID != "bounded-0999" {
		t.Fatalf("bounded job ordering = first %q last %q",
			rep.Jobs[0].ID, rep.Jobs[usageReportMaxJobs-1].ID)
	}
}

func newUsageReportDaemon(t *testing.T) *daemon {
	t.Helper()
	d, _, _ := ibNewDaemon(t)
	return d
}

func TestUsageReportRedactsSensitiveMetadata(t *testing.T) {
	d := newUsageReportDaemon(t)
	d.auth = authConfig{User: "ops", Password: "s3cr3t-auth-pass"}
	d.workerToken = "worker-token-sentinel-42"
	now := time.Date(2026, 12, 19, 12, 30, 0, 0, time.UTC)

	cpu := 2.0
	u := usageTestDoc(&cpu, 0, 0, false)
	u.Provenance.Notes = []string{"note password=notesecret-100"}
	u.Hardware.Worker = "https://ops:urlpass-101@worker.example:9595"
	u.Hardware.WorkerKind = "kind-token=kindpw"
	u.Hardware.WorkerLabels = []string{
		"gpu",
		"token=labelsecret-300",
		"prefix-s3cr3t-auth-pass-suffix",
		"worker-token-sentinel-42",
	}
	u.Hardware.Image = "registry.example/team/img?password=imgsecret-400"
	u.Rate = &client.UsageRate{Currency: "USD", CPUSecond: 0.01, Source: "rate-token=ratesecret-500"}

	const jobID = "job-password=idsecret-600"
	const pipeName = "pipeline-token=pipesecret-700"
	writeUsageTestJob(t, d, jobRec{
		ID: jobID, Pipeline: pipeName, State: stateSuccess, Version: 1,
		Started:  "2026-12-19T10:00:00Z",
		Finished: "2026-12-19T10:01:00Z",
		Usage:    u,
	})
	if err := d.savePipelineUsage(pipeName, &client.PipelineUsage{
		SchemaVersion: client.UsageSchemaVersion, Jobs: 1,
		CPUSeconds: 2, CPUKnownJobs: 1, LastUsage: u,
	}); err != nil {
		t.Fatal(err)
	}

	rep, err := d.buildUsageReport(now, "", pipeName)
	if err != nil {
		t.Fatalf("buildUsageReport: %v", err)
	}
	// Filtering uses the stored pipeline name before redaction, and counts and
	// measured totals are unaffected by redacting free-text metadata.
	if rep.JobsCount != 1 || rep.JobsReturned != 1 || rep.Totals.UsageJobs != 1 ||
		rep.Totals.CPUSeconds != 2 || rep.Totals.CPUKnownJobs != 1 {
		t.Fatalf("counts/totals = %+v", rep)
	}
	if rep.Filters.Pipeline != "pipeline-token=[REDACTED]" {
		t.Fatalf("filtered pipeline echo = %q", rep.Filters.Pipeline)
	}
	job := rep.Jobs[0]
	if job.ID != "job-password=[REDACTED]" || job.Pipeline != "pipeline-token=[REDACTED]" {
		t.Fatalf("job identity = %+v", job)
	}
	hu := job.Usage.Hardware
	if hu.Worker != "https://[REDACTED]@worker.example:9595" ||
		hu.WorkerKind != "kind-token=[REDACTED]" ||
		hu.Image != "registry.example/team/img?password=[REDACTED]" ||
		len(hu.WorkerLabels) != 4 || hu.WorkerLabels[0] != "gpu" ||
		hu.WorkerLabels[1] != "token=[REDACTED]" ||
		hu.WorkerLabels[2] != "prefix-[REDACTED]-suffix" ||
		hu.WorkerLabels[3] != "[REDACTED]" {
		t.Fatalf("redacted hardware = %+v", hu)
	}
	if job.Usage.Rate == nil || job.Usage.Rate.Source != "rate-token=[REDACTED]" {
		t.Fatalf("redacted rate = %+v", job.Usage.Rate)
	}
	if len(job.Usage.Provenance.Notes) != 1 || job.Usage.Provenance.Notes[0] != "note password=[REDACTED]" {
		t.Fatalf("redacted notes = %+v", job.Usage.Provenance.Notes)
	}
	p := rep.Pipelines[0]
	if p.Pipeline != "pipeline-token=[REDACTED]" || p.LiveUsage == nil || p.LiveUsage.LastUsage == nil {
		t.Fatalf("redacted pipeline = %+v", p)
	}
	if p.LiveUsage.LastUsage.Hardware.Image != "registry.example/team/img?password=[REDACTED]" {
		t.Fatalf("redacted live usage = %+v", p.LiveUsage.LastUsage.Hardware)
	}

	raw, err := json.Marshal(rep)
	if err != nil {
		t.Fatal(err)
	}
	for _, sentinel := range []string{
		"notesecret-100", "urlpass-101", "kindpw", "labelsecret-300",
		"imgsecret-400", "ratesecret-500", "idsecret-600", "pipesecret-700",
		"s3cr3t-auth-pass", "worker-token-sentinel-42",
	} {
		if strings.Contains(string(raw), sentinel) {
			t.Fatalf("usage report leaked %q: %s", sentinel, raw)
		}
	}
	if !strings.Contains(string(raw), "[REDACTED]") {
		t.Fatalf("usage report did not mark redaction: %s", raw)
	}

	// Reporting does not rewrite the durable job or pipeline usage documents.
	storedJob, err := d.loadJobRec(jobID)
	if err != nil {
		t.Fatal(err)
	}
	if storedJob.Usage.Hardware.Worker != "https://ops:urlpass-101@worker.example:9595" ||
		storedJob.Usage.Hardware.WorkerLabels[1] != "token=labelsecret-300" {
		t.Fatalf("stored job usage was mutated: %+v", storedJob.Usage.Hardware)
	}
	if storedPipe := d.loadPipelineUsage(pipeName); storedPipe == nil || storedPipe.LastUsage == nil ||
		storedPipe.LastUsage.Hardware.Image != "registry.example/team/img?password=imgsecret-400" {
		t.Fatalf("stored pipeline usage was mutated: %+v", storedPipe)
	}

	// The HTTP endpoint returns the same redacted document.
	mux := http.NewServeMux()
	d.registerUsageRoutes(mux)
	rec := httptest.NewRecorder()
	d.auditHTTP(mux).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/usage", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("usage redaction endpoint = %d %s", rec.Code, rec.Body.String())
	}
	for _, sentinel := range []string{"urlpass-101", "labelsecret-300", "idsecret-600", "s3cr3t-auth-pass"} {
		if strings.Contains(rec.Body.String(), sentinel) {
			t.Fatalf("usage endpoint leaked %q: %s", sentinel, rec.Body.String())
		}
	}
	if !strings.Contains(rec.Body.String(), "[REDACTED]") {
		t.Fatalf("usage endpoint did not redact: %s", rec.Body.String())
	}
}

func TestUsageReportCombinedFiltersAndUnknownGPU(t *testing.T) {
	d := newUsageReportDaemon(t)
	now := time.Date(2026, 12, 19, 12, 30, 0, 0, time.UTC)

	// GPU was requested but not measured: the label is explicit unknown, never
	// an allocated-wall zero or a fabricated measured value.
	u := usageTestDoc(nil, 1, 0, false)
	u.CPU.Source = "unavailable"
	writeUsageTestJob(t, d, jobRec{
		ID: "old", Pipeline: "p1", State: stateSuccess, Version: 1,
		Started:  "2026-12-19T07:59:00Z",
		Finished: "2026-12-19T08:00:00Z",
		Usage:    usageTestDoc(new(9.0), 0, 0, false),
	})
	writeUsageTestJob(t, d, jobRec{
		ID: "new", Pipeline: "p1", State: stateSuccess, Version: 1,
		Started:  "2026-12-19T10:59:00Z",
		Finished: "2026-12-19T11:00:00Z",
		Usage:    u,
	})
	writeUsageTestJob(t, d, jobRec{
		ID: "other", Pipeline: "p2", State: stateSuccess, Version: 1,
		Started:  "2026-12-19T11:29:00Z",
		Finished: "2026-12-19T11:30:00Z",
		Usage:    usageTestDoc(new(4.0), 0, 0, false),
	})

	rep, err := d.buildUsageReport(now, "2h", "p1")
	if err != nil {
		t.Fatalf("buildUsageReport: %v", err)
	}
	if rep.Filters.SinceKind != "duration" || rep.Filters.EffectiveSince != "2026-12-19T10:30:00Z" ||
		rep.Filters.Pipeline != "p1" || rep.JobsCount != 1 || len(rep.Jobs) != 1 ||
		rep.Jobs[0].ID != "new" || len(rep.Pipelines) != 1 {
		t.Fatalf("combined filter report = %+v", rep)
	}
	if rep.Totals.UsageJobs != 1 || rep.Totals.CPUKnownJobs != 0 || rep.Totals.CPUUnknownJobs != 1 ||
		rep.Totals.GPUSeconds != 0 || rep.Totals.GPUAllocatedJobs != 0 ||
		rep.Totals.GPURequestPerDatumMax != 1 || rep.Totals.GPUDevicesMax != 1 {
		t.Fatalf("unknown gpu totals = %+v", rep.Totals)
	}
	if rep.Labels.CPU != "unknown" || rep.Labels.GPU != "unknown" ||
		rep.Jobs[0].Labels.GPU != "unknown" || rep.Pipelines[0].Labels.GPU != "unknown" {
		t.Fatalf("unknown labels = report:%+v job:%+v pipeline:%+v",
			rep.Labels, rep.Jobs[0].Labels, rep.Pipelines[0].Labels)
	}
}
