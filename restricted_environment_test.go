package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"sandman/client"
	"sandman/internal/consistency"
	"sandman/internal/quality"
)

// TestRestrictedEnvironmentHandlersWithoutTCPListeners exercises the core
// read-only API surface and deep consistency scanner without opening any TCP
// listener. Listener-dependent daemon/worker/conformance coverage remains in
// its dedicated suites and is documented in docs/contributing/test-environment.md.
func TestRestrictedEnvironmentHandlersWithoutTCPListeners(t *testing.T) {
	d := newExplainTestDaemon(t)
	c1 := datasetTestCommit(t, d, "data", "master", map[string]string{"a.txt": "one"}, nil, nil)
	c2 := datasetTestCommit(t, d, "data", "master", map[string]string{"a.txt": "two"}, nil, []string{c1.ID})
	datasetTestPipeline(t, d, "consumer", &client.Input{Name: "data", Repo: "data", Branch: "master", Glob: "*"}, "consumer", false)
	h := d.apiHandler()

	check := func(path string, want int, out any) {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, path, nil)
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, req)
		if rr.Code != want {
			t.Fatalf("GET %s status=%d want=%d body=%s", path, rr.Code, want, rr.Body.String())
		}
		if out != nil && want == http.StatusOK {
			if err := json.Unmarshal(rr.Body.Bytes(), out); err != nil {
				t.Fatalf("GET %s decode: %v body=%s", path, err, rr.Body.String())
			}
		}
	}

	var health client.HealthReport
	check("/api/v1/health", http.StatusOK, &health)
	if health.SchemaVersion != client.HealthSchemaVersion || health.Daemon.Version == "" {
		t.Fatalf("in-memory health report = %+v", health)
	}
	var overview client.DatasetOverview
	check("/api/v1/datasets/overview?repo=data&ref=master", http.StatusOK, &overview)
	if overview.SchemaVersion != client.DatasetPageSchemaVersion || overview.Revision.Commit != c2.ID ||
		!overview.ChangedFiles.HasBase || overview.Consumers.Direct != 1 {
		t.Fatalf("in-memory dataset overview = %+v", overview)
	}
	// Promotion plan over the in-memory handler, with a failing quality report
	// so the deterministic refusal path is exercised without spawning work.
	job := promotionTestJobRec("job-restricted", "train", c2.ID, "manifest-restricted", nil)
	promotionTestWriteJob(t, d, job)
	if err := quality.SaveReport(d.jobDir(job.ID), quality.Report{
		SchemaVersion: quality.SchemaVersion,
		JobID:         job.ID,
		Pipeline:      job.Pipeline,
		OutputCommit:  c2.ID,
		Passed:        false,
		Checks:        []quality.CheckResult{{Name: "requiredPaths", Type: quality.TypeBuiltin, Status: "failed", Passed: false, Reason: "missing"}},
	}); err != nil {
		t.Fatalf("save quality report: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/promotions/plan", strings.NewReader(`{"source":"data@master","destination":"data@master","validationPolicy":"require"}`))
	req.Header.Set("Content-Type", "application/json")
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("in-memory promotion plan status=%d body=%s", rr.Code, rr.Body.String())
	}
	var plan client.PromotionPlan
	if err := json.Unmarshal(rr.Body.Bytes(), &plan); err != nil {
		t.Fatalf("decode promotion plan: %v", err)
	}
	if plan.SchemaVersion != 1 || plan.PlanHash == "" || !plan.NoChanges {
		t.Fatalf("in-memory promotion plan = %+v", plan)
	}

	// Filesystem-only logical consistency scan; no network listener or daemon
	// process is involved.
	rep, err := consistency.Run(consistency.Options{StateDir: d.state})
	if err != nil {
		t.Fatalf("in-memory consistency scan: %v", err)
	}
	if rep.SchemaVersion != client.DeepCheckSchemaVersion || rep.Status == "" {
		t.Fatalf("in-memory consistency report = %+v", rep)
	}
}
