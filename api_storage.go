package main

import (
	"fmt"
	"net/http"
	"time"
)

// registerStorageRetentionRoutes mounts the read-only storage accounting
// endpoint, the read-only GC reclaim-plan (dry-run) endpoint, and the
// retention plan/dry-run plus gated apply endpoints.
func (d *daemon) registerStorageRetentionRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/storage", d.instrument("storage.get", hErr(d.storageH)))
	mux.HandleFunc("GET /api/v1/gc/plan", d.instrument("gc.plan", hErr(d.gcPlanH)))
	mux.HandleFunc("GET /api/v1/retention/plan", d.instrument("retention.plan", hErr(d.retentionPlanH)))
	mux.HandleFunc("POST /api/v1/retention/apply", d.instrument("retention.apply", hErr(d.retentionApplyH)))
}

func (d *daemon) storageH(w http.ResponseWriter, r *http.Request) error {
	rep, err := d.storageReport(time.Now().UTC())
	if err != nil {
		return err
	}
	writeJSON(w, rep)
	return nil
}

func (d *daemon) gcPlanH(w http.ResponseWriter, r *http.Request) error {
	plan, err := d.gcPlan(time.Now().UTC())
	if err != nil {
		return err
	}
	writeJSON(w, plan)
	return nil
}

func (d *daemon) retentionPlanH(w http.ResponseWriter, r *http.Request) error {
	plan, err := d.retentionPlan(time.Now().UTC())
	if err != nil {
		return err
	}
	writeJSON(w, plan)
	return nil
}

func (d *daemon) retentionApplyH(w http.ResponseWriter, r *http.Request) error {
	var body struct {
		Confirm bool `json:"confirm"`
	}
	if err := decodeBody(r, &body); err != nil {
		return fmt.Errorf("invalid request body")
	}
	if !body.Confirm {
		return fmt.Errorf("retention apply requires {\"confirm\":true}")
	}
	res, err := d.applyRetention(true, time.Now().UTC())
	if err != nil {
		return err
	}
	writeJSON(w, res)
	return nil
}
