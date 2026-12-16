package main

// HTTP routes for job reproduce (inspection/export) and replay
// (sandman-q9y.3.2/.3.3/.3.4). Registration lives in
// registerReplayRoutes so api.go's route table can call it from the
// daemon's mux; tests exercise the same function directly until that call
// is wired.

import (
	"fmt"
	"net/http"

	"sandman/client"
)

// registerReplayRoutes registers the reproduce and replay endpoints on mux.
func (d *daemon) registerReplayRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/jobs/{id}/reproduce", d.instrument("jobs.reproduce", hErr(d.jobReproduceH)))
	mux.HandleFunc("POST /api/v1/jobs/{id}/replay", d.instrument("jobs.replay", hErr(d.jobReplayH)))
}

// reproduceExport builds the versioned, self-contained export document
// from a job's immutable manifest. It only reads: no execution, no
// mutation of the manifest. Secrets/environment values are absent by
// construction because the source manifest records names only.
func (d *daemon) reproduceExport(rec *jobRec) (client.ReproduceManifest, error) {
	m, err := d.manifestForJob(rec)
	if err != nil {
		return client.ReproduceManifest{}, err
	}
	cp := *m
	cp.Inputs = append([]client.ManifestInput(nil), m.Inputs...)
	cp.Attempts = append([]client.ManifestAttempt(nil), m.Attempts...)
	missing := client.MissingReproduceFields(&cp)
	if missing == nil {
		missing = []string{}
	}
	return client.ReproduceManifest{
		SchemaVersion: client.ReproduceSchemaVersion,
		ExportedAt:    now(),
		Manifest:      cp,
		MissingFields: missing,
	}, nil
}

// jobReproduceH serves GET /api/v1/jobs/{id}/reproduce: the versioned
// export document for a job id or output commit. Read-only inspection.
func (d *daemon) jobReproduceH(w http.ResponseWriter, r *http.Request) error {
	rec, err := d.resolveJobRec(r.PathValue("id"))
	if err != nil {
		return err
	}
	export, err := d.reproduceExport(rec)
	if err != nil {
		return err
	}
	writeJSON(w, export)
	return nil
}

// jobReplayH serves POST /api/v1/jobs/{id}/replay with body
// {"failedOnly": bool}. It creates a new job linked to the original
// (deduplicating identical in-flight/successful replays) and returns the
// ReplayResult summary.
func (d *daemon) jobReplayH(w http.ResponseWriter, r *http.Request) error {
	var body struct {
		FailedOnly bool `json:"failedOnly"`
	}
	if err := decodeBody(r, &body); err != nil {
		return fmt.Errorf("invalid request body")
	}
	res, err := d.replayJob(r.PathValue("id"), body.FailedOnly)
	if err != nil {
		return err
	}
	writeJSON(w, res)
	return nil
}
