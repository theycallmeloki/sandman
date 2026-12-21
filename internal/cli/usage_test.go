package cli

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"sandman/client"
)

func usageCLIReport() client.UsageReport {
	u := &client.JobUsage{
		SchemaVersion:           client.UsageSchemaVersion,
		Provenance:              client.UsageProvenance{Measured: true, Sources: []string{"job_timestamps"}},
		CPU:                     client.UsageCPU{Seconds: new(0.25), ProcessSeconds: 1, Measured: true, Source: "runner_process_cpu_time"},
		GPU:                     client.UsageGPU{GPURequestPerDatum: 1, Devices: 1, Seconds: 4, Measured: true},
		ExecutionSeconds:        5,
		WallSeconds:             6,
		ProcessSeconds:          1,
		InputTransferredBytes:   128,
		IncrementalStorageBytes: 64,
		Hardware:                client.UsageHardware{WorkerLabels: []string{}},
	}
	labels := client.UsageReportLabels{CPU: "measured", GPU: "allocated_wall", Energy: "unknown", Rate: "unconfigured"}
	return client.UsageReport{
		SchemaVersion: client.UsageReportSchemaVersion,
		GeneratedAt:   "2026-12-19T12:30:00Z",
		Filters: client.UsageReportFilters{
			Since: "2h", SinceKind: "duration", EffectiveSince: "2026-12-19T10:30:00Z", Pipeline: "p1",
		},
		JobsCount:         2,
		JobsReturned:      2,
		MissingUsageCount: 1,
		MissingUsage: []client.UsageReportMissing{{
			JobID: "old", Pipeline: "p1", State: "success", Reason: "no_usage_document",
		}},
		Labels: labels,
		Totals: client.UsageReportTotals{
			UsageJobs: 1, MeasuredJobs: 1, ExecutionSeconds: 5, WallSeconds: 6,
			ProcessSeconds: 1, CPUSeconds: 0.25, CPUKnownJobs: 1,
			GPUSeconds: 4, GPUAllocatedJobs: 1, GPURequestPerDatumMax: 1, GPUDevicesMax: 1,
			InputTransferredBytes: 128, IncrementalStorageBytes: 64,
		},
		Pipelines: []client.UsageReportPipeline{{
			Pipeline: "p1", JobsCount: 2, UsageJobs: 1, MissingUsageJobs: 1, LiveJobs: 1,
			Labels: labels,
			Totals: client.UsageReportTotals{
				UsageJobs: 1, MeasuredJobs: 1, ExecutionSeconds: 5, WallSeconds: 6,
				ProcessSeconds: 1, CPUSeconds: 0.25, CPUKnownJobs: 1,
				GPUSeconds: 4, GPUAllocatedJobs: 1, GPURequestPerDatumMax: 1, GPUDevicesMax: 1,
				InputTransferredBytes: 128, IncrementalStorageBytes: 64,
			},
			LiveUsage: &client.PipelineUsage{
				SchemaVersion: client.UsageSchemaVersion, Jobs: 1, ExecutionSeconds: 5,
				CPUSeconds: 0.25, CPUKnownJobs: 1, GPUSeconds: 4,
			},
		}},
		Jobs: []client.UsageReportJob{
			{
				ID: "j1", Pipeline: "p1", State: "success", Started: "2026-12-19T11:00:00Z",
				Finished: "2026-12-19T11:00:05Z", UsageKnown: true, Labels: labels, Usage: u,
			},
			{
				ID: "old", Pipeline: "p1", State: "success", Started: "2026-12-19T11:30:00Z",
				Finished: "2026-12-19T11:30:01Z", UsageKnown: false, MissingReason: "no_usage_document",
				Labels: client.UsageReportLabels{CPU: "unknown", GPU: "unknown", Energy: "unknown", Rate: "unconfigured"},
			},
		},
	}
}

func TestUsageCLIJSONTextFiltersAndValidation(t *testing.T) {
	oldAddr, oldUser, oldPass := addr, authUser, authPass
	defer func() {
		SetAddr(oldAddr)
		SetAuth(oldUser, oldPass)
	}()

	var requests atomic.Int32
	var gotSince, gotPipeline string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.URL.Path != "/api/v1/usage" {
			http.NotFound(w, r)
			return
		}
		gotSince = r.URL.Query().Get("since")
		gotPipeline = r.URL.Query().Get("pipeline")
		w.Header().Set("Content-Type", "application/json")
		rep := usageCLIReport()
		rep.Filters.Since = gotSince
		rep.Filters.Pipeline = gotPipeline
		if gotSince == "" {
			rep.Filters.SinceKind = "none"
			rep.Filters.EffectiveSince = ""
		}
		_ = json.NewEncoder(w).Encode(rep)
	}))
	defer srv.Close()
	SetAddr(strings.TrimPrefix(srv.URL, "http://"))
	SetAuth("", "")

	out, errOut, err := runJSONContractCommand(t, newUsageCmd(), "--json", "--since", "24h", "--pipeline", "p1")
	if err != nil || errOut != "" {
		t.Fatalf("usage --json err=%v stderr=%s", err, errOut)
	}
	if gotSince != "24h" || gotPipeline != "p1" {
		t.Fatalf("query = since=%q pipeline=%q", gotSince, gotPipeline)
	}
	raw := decodeJSONObject(t, "usage", out)
	assertSchemaVersion(t, "usage", raw, client.UsageReportSchemaVersion)
	assertKeys(t, "usage", raw,
		"schemaVersion", "generatedAt", "filters", "jobsCount", "jobsReturned",
		"missingUsageCount", "missingUsage", "labels", "totals", "pipelines", "jobs", "truncated")
	var decoded client.UsageReport
	if err := json.Unmarshal([]byte(out), &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.Filters.Since != "24h" || decoded.Filters.Pipeline != "p1" ||
		decoded.JobsCount != 2 || decoded.MissingUsageCount != 1 ||
		len(decoded.Jobs) != 2 || len(decoded.MissingUsage) != 1 ||
		len(decoded.Pipelines) != 1 || decoded.Jobs[0].Usage == nil {
		t.Fatalf("decoded usage = %+v", decoded)
	}
	for _, rawField := range []string{"missingUsage", "pipelines", "jobs"} {
		if !strings.HasPrefix(strings.TrimSpace(string(raw[rawField])), "[") {
			t.Fatalf("usage %s is not an array: %s", rawField, raw[rawField])
		}
	}

	// Text rendering includes totals, per-pipeline/job rows, labels, units,
	// liveUsage scope, and explicit missing-usage gaps.
	text, err := runCLICommand(t, newUsageCmd(), "--since", "24h", "--pipeline", "p1")
	if err != nil {
		t.Fatalf("usage text: %v", err)
	}
	for _, want := range []string{
		"usage report (2026-12-19T12:30:00Z): jobs=2 returned=2 usageJobs=1 missingUsage=1",
		"filters: since=24h sinceKind=duration effectiveSince=",
		"labels: cpu=measured gpu=allocated_wall energy=unknown rate=unconfigured",
		"totals: usageJobs=1 measuredJobs=1 execution=5.000000s",
		"pipeline p1: jobs=2 usageJobs=1 missingUsage=1 liveJobs=1 historicalJobs=0",
		"totals: usageJobs=1 measuredJobs=1",
		"liveUsage (persisted live jobs only): jobs=1",
		"job j1 pipeline=p1 state=success historical=false manual=false usage=present labels[cpu=measured gpu=allocated_wall energy=unknown rate=unconfigured]",
		"execution=5.000000s wall=6.000000s process=1.000000s cpu=0.250000s gpuAllocated=4.000000s",
		"input=128B cacheAvoided=0B incrementalStorage=64B",
		"job old pipeline=p1 state=success historical=false manual=false usage=missing labels[cpu=unknown",
		"reason=no_usage_document",
		"missing usage: 1",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("usage text missing %q:\n%s", want, text)
		}
	}
	// Same report snapshot renders identically.
	text2, err := runCLICommand(t, newUsageCmd(), "--since", "24h", "--pipeline", "p1")
	if err != nil || text2 != text {
		t.Fatalf("usage text not deterministic: %v\n%s\n%s", err, text, text2)
	}

	// Invalid --since values are usage errors before any request.
	before := requests.Load()
	for _, bad := range []string{"nope", "1d", "-5m"} {
		out, errOut, err := runJSONContractCommand(t, newUsageCmd(), "--json", "--since", bad)
		if err == nil {
			t.Fatalf("--since %q succeeded", bad)
		}
		if out != "" {
			t.Fatalf("--since %q stdout = %q, want empty", bad, out)
		}
		assertEnvelope(t, fmt.Sprintf("usage --since %s", bad), errOut, ErrorCodeUsage, 2, 0)
		if ExitCode(err) != 2 {
			t.Fatalf("--since %q exit code = %d, want 2", bad, ExitCode(err))
		}
	}
	if requests.Load() != before {
		t.Fatalf("invalid --since made %d request(s)", requests.Load()-before)
	}

	// Human validation error is clear and exits 2.
	out, err = runCLICommand(t, newUsageCmd(), "--since", "nope")
	if err == nil || out != "" || !strings.Contains(err.Error(), "invalid since") || ExitCode(err) != 2 {
		t.Fatalf("human validation out=%q err=%v exit=%d", out, err, ExitCode(err))
	}
}

func TestUsageCLIRedactsEchoedCredentials(t *testing.T) {
	const sentinel = "cli-usage-sentinel-9f3a"
	const pattern = "plainsecret-777"
	oldAddr, oldUser, oldPass := addr, authUser, authPass
	defer func() {
		SetAddr(oldAddr)
		SetAuth(oldUser, oldPass)
	}()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/usage" {
			http.NotFound(w, r)
			return
		}
		rep := usageCLIReport()
		rep.Filters.Since = "token=" + pattern
		rep.Jobs[0].ID = "job-" + sentinel
		rep.Jobs[0].Pipeline = "pipeline-token=" + pattern + "-" + sentinel
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(rep)
	}))
	defer srv.Close()
	SetAddr(strings.TrimPrefix(srv.URL, "http://"))
	SetAuth("user", sentinel)

	out, errOut, err := runJSONContractCommand(t, newUsageCmd(), "--json")
	if err != nil || errOut != "" {
		t.Fatalf("usage --json err=%v stderr=%s", err, errOut)
	}
	if strings.Contains(out, sentinel) || !strings.Contains(out, "[REDACTED]") {
		t.Fatalf("usage JSON redaction = %s", out)
	}
	decodeJSONObject(t, "usage redaction", out)

	human, errOut, err := runJSONContractCommand(t, newUsageCmd())
	if err != nil || errOut != "" {
		t.Fatalf("usage human err=%v stderr=%s", err, errOut)
	}
	if strings.Contains(human, sentinel) || strings.Contains(human, pattern) {
		t.Fatalf("usage human leaked credential:\n%s", human)
	}
	if !strings.Contains(human, "[REDACTED]") {
		t.Fatalf("usage human did not redact:\n%s", human)
	}
}
