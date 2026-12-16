package main

// HTTP routes for durable backfill execution (sandman-q9y.3.16).
// Registration lives in registerBackfillRoutes so api.go's route table can
// call it from the daemon's mux; tests exercise the same function directly
// until that call is wired.

import (
	"fmt"
	"net/http"

	"sandman/client"
)

// registerBackfillRoutes registers the backfill execution endpoints on mux.
func (d *daemon) registerBackfillRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/v1/backfills", d.instrument("backfills.create", hErr(d.startBackfillH)))
	mux.HandleFunc("GET /api/v1/backfills", d.instrument("backfills.list", hErr(d.listBackfillsH)))
	mux.HandleFunc("GET /api/v1/backfills/{id}", d.instrument("backfills.inspect", hErr(d.inspectBackfillH)))
	mux.HandleFunc("POST /api/v1/backfills/{id}/cancel", d.instrument("backfills.cancel", hErr(d.cancelBackfillH)))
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
