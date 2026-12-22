package main

import (
	"fmt"
	"net/http"

	"sandman/client"
)

// registerDispositionRoutes registers the bounded producer-disposition
// backfill entrypoint. It mutates only immutable disposition records that
// do not yet exist and never exposes arbitrary record write/delete controls.
func (d *daemon) registerDispositionRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/v1/dispositions/backfill", d.instrument("dispositions.backfill", hErr(d.backfillDispositionsH)))
}

func (d *daemon) backfillDispositionsH(w http.ResponseWriter, r *http.Request) error {
	if err := d.requirePermission(r, permSystemAdmin, client.AccessScope{}); err != nil {
		return err
	}
	var req client.DispositionBackfillRequest
	if err := decodeBody(r, &req); err != nil {
		return fmt.Errorf("invalid request body: %w", err)
	}
	if req.SchemaVersion != 0 && req.SchemaVersion != client.DispositionBackfillSchemaVersion {
		return fmt.Errorf("dispositions backfill: unsupported schemaVersion %d", req.SchemaVersion)
	}
	if req.Limit < 0 {
		return fmt.Errorf("dispositions backfill: limit must not be negative")
	}
	res, err := d.backfillProducerDispositions(r.Context(), dispositionBackfillOptions{
		Limit:       req.Limit,
		DryRun:      req.DryRun,
		ResetCursor: req.ResetCursor,
	})
	if err != nil {
		return err
	}
	writeJSON(w, res)
	return nil
}
