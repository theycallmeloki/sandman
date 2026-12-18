package main

// HTTP routes for durable backfill execution (sandman-q9y.3.16).
// Registration lives in registerBackfillRoutes so api.go's route table can
// call it from the daemon's mux; tests exercise the same function directly
// until that call is wired.

import (
	"fmt"
	"net/http"

	"sandman/client"
	"sandman/internal/backfill"
)

// registerBackfillRoutes registers the backfill execution endpoints on mux.
func (d *daemon) registerBackfillRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/v1/backfills", d.instrument("backfills.create", hErr(d.startBackfillH)))
	mux.HandleFunc("POST /api/v1/backfills/plan", d.instrument("backfills.plan", hErr(d.planBackfillH)))
	mux.HandleFunc("GET /api/v1/backfills", d.instrument("backfills.list", hErr(d.listBackfillsH)))
	mux.HandleFunc("GET /api/v1/backfills/{id}", d.instrument("backfills.inspect", hErr(d.inspectBackfillH)))
	mux.HandleFunc("POST /api/v1/backfills/{id}/cancel", d.instrument("backfills.cancel", hErr(d.cancelBackfillH)))
	// Read-only planning evidence: durable historical job bindings for the
	// original input-resolution policy and frozen pipeline execution
	// snapshots for plan previews. Both are GET-only and never mutate state.
	mux.HandleFunc("GET /api/v1/backfills/job-bindings", d.instrument("backfills.job_bindings", hErr(d.backfillJobBindingsH)))
	mux.HandleFunc("GET /api/v1/backfills/pipeline-snapshots/{name}", d.instrument("backfills.pipeline_snapshot", hErr(d.backfillPipelineSnapshotH)))
}

// planBackfillH is the read-only dry-run planner endpoint used by the SDK.
// It accepts the same selection fields as startBackfillH and never creates
// jobs, records, commits, or branches.
func (d *daemon) planBackfillH(w http.ResponseWriter, r *http.Request) error {
	var req client.BackfillRequest
	if err := decodeBody(r, &req); err != nil {
		return fmt.Errorf("invalid request body: %w", err)
	}
	plan, err := backfill.BuildPlan(daemonBackfillClient{d: d}, backfillRequestFromClient(req))
	if err != nil {
		return err
	}
	writeJSON(w, plan)
	return nil
}

func (d *daemon) startBackfillH(w http.ResponseWriter, r *http.Request) error {
	var req client.BackfillRequest
	if err := decodeBody(r, &req); err != nil {
		return fmt.Errorf("invalid request body: %w", err)
	}
	rec, err := d.startBackfill(req)
	if err != nil {
		return err
	}
	writeJSON(w, rec)
	return nil
}

func (d *daemon) listBackfillsH(w http.ResponseWriter, r *http.Request) error {
	recs, err := d.listBackfills()
	if err != nil {
		return err
	}
	writeJSON(w, recs)
	return nil
}

func (d *daemon) inspectBackfillH(w http.ResponseWriter, r *http.Request) error {
	rec, err := d.inspectBackfill(r.PathValue("id"))
	if err != nil {
		return err
	}
	writeJSON(w, rec)
	return nil
}

func (d *daemon) cancelBackfillH(w http.ResponseWriter, r *http.Request) error {
	rec, err := d.cancelBackfill(r.PathValue("id"))
	if err != nil {
		return err
	}
	writeJSON(w, rec)
	return nil
}

func (d *daemon) backfillJobBindingsH(w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()
	jobs, err := d.backfillHistoricalJobs(q.Get("pipeline"), q.Get("commit"))
	if err != nil {
		return err
	}
	writeJSON(w, jobs)
	return nil
}

func (d *daemon) backfillPipelineSnapshotH(w http.ResponseWriter, r *http.Request) error {
	snap, err := d.freezeBackfillPipeline(r.PathValue("name"), r.URL.Query().Get("destinationBranch"))
	if err != nil {
		return err
	}
	writeJSON(w, snap)
	return nil
}
