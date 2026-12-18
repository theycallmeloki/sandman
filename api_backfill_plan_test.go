package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"sandman/client"
)

func TestBackfillPlanEndpointIsReadOnly(t *testing.T) {
	d, st, _ := ibNewDaemon(t)
	if err := st.CreateRepo("src"); err != nil {
		t.Fatal(err)
	}
	ibCommit(t, st, "src", "master", map[string]string{"f.txt": "one"})
	ibSavePipeline(t, d, client.Pipeline{
		Name:         "proc",
		Transform:    &client.Transform{Image: "alpine"},
		Input:        &client.Input{Name: "src", Repo: "src", Branch: "master", Glob: "/*"},
		OutputBranch: "master",
	})
	mux := http.NewServeMux()
	d.registerBackfillRoutes(mux)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	body := bytes.NewBufferString(`{"repo":"src","maxConcurrency":1}`)
	resp, err := http.Post(srv.URL+"/api/v1/backfills/plan", "application/json", body)
	if err != nil {
		t.Fatalf("POST plan: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("plan status = %d, want 200", resp.StatusCode)
	}
	var plan struct {
		SchemaVersion int  `json:"schemaVersion"`
		DryRun        bool `json:"dryRun"`
		PlannedJobs   []struct {
			Pipeline string `json:"pipeline"`
			Revision string `json:"revision"`
		} `json:"plannedJobs"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&plan); err != nil {
		t.Fatalf("decode plan: %v", err)
	}
	if plan.SchemaVersion != 2 || !plan.DryRun {
		t.Fatalf("plan header = schema %d dryRun %t", plan.SchemaVersion, plan.DryRun)
	}
	if len(plan.PlannedJobs) != 1 || plan.PlannedJobs[0].Pipeline != "proc" || plan.PlannedJobs[0].Revision == "" {
		t.Fatalf("planned jobs = %+v", plan.PlannedJobs)
	}
	// Planning must not persist a backfill record or directory.
	if entries, err := os.ReadDir(filepath.Join(d.state, "backfills")); err == nil && len(entries) > 0 {
		t.Fatalf("plan created backfill state: %v", entries)
	}
}
