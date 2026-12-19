package main

import "net/http"

// registerCapabilityRoutes wires the daemon capability/version negotiation
// diagnostics endpoint.
func (d *daemon) registerCapabilityRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/capabilities", d.instrument("capabilities.get", hErr(d.capabilitiesH)))
}

func (d *daemon) capabilitiesH(w http.ResponseWriter, r *http.Request) error {
	writeJSON(w, currentCapabilitiesInfo())
	return nil
}
