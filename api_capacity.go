package main

import (
	"net/http"
	"time"
)

func (d *daemon) registerCapacityRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/capacity", d.instrument("capacity.get", hErr(d.capacityH)))
	mux.HandleFunc("GET /api/v1/capacity/report", d.instrument("capacity.report", hErr(d.capacityH)))
}

func (d *daemon) capacityH(w http.ResponseWriter, r *http.Request) error {
	rep, err := d.capacityReport(time.Now().UTC())
	if err != nil {
		return err
	}
	writeJSON(w, rep)
	return nil
}
