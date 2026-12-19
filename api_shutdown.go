package main

import "net/http"

func (d *daemon) registerShutdownRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/shutdown/status", d.instrument("shutdown.status", hErr(d.shutdownStatusH)))
}

func (d *daemon) shutdownStatusH(w http.ResponseWriter, r *http.Request) error {
	writeJSON(w, d.shutdownStatus())
	return nil
}
