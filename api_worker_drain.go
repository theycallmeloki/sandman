package main

// Worker drain HTTP API.
//
// Parent wiring (api.go, apiHandler): call once alongside the host routes:
//
//	d.registerWorkerDrainRoutes(mux)
//
// Routes:
//
//	GET  /api/v1/hosts/drain           full drain/in-flight/lease/queue status
//	POST /api/v1/hosts/{name}/drain    drain a host (optional policy body)
//	POST /api/v1/hosts/{name}/undrain  return a host to service
//
// Errors keep the existing {"error": "..."} shape and add stable code/host
// fields. Server-side persistence details are logged, never echoed.

import (
	"encoding/json"
	"net/http"
	"time"

	"sandman/client"
)

const workerDrainMaxBody = 1 << 20

func (d *daemon) registerWorkerDrainRoutes(mux *http.ServeMux) {
	d.ensureWorkerDrainsLoaded()
	mux.HandleFunc("GET /api/v1/hosts/drain", d.instrument("hosts.drain.status", d.workerDrainStatusH))
	mux.HandleFunc("POST /api/v1/hosts/{name}/drain", d.instrument("hosts.drain", d.workerDrainH))
	mux.HandleFunc("POST /api/v1/hosts/{name}/undrain", d.instrument("hosts.undrain", d.workerUndrainH))
}

type workerDrainErrorBody struct {
	Error string `json:"error"`
	Code  string `json:"code,omitempty"`
	Host  string `json:"host,omitempty"`
}

func writeWorkerDrainAPIError(w http.ResponseWriter, err *workerDrainAPIError) {
	if err == nil {
		err = newWorkerDrainAPIError(http.StatusInternalServerError, client.WorkerDrainCodeStatusUnavailable, "", "worker drain request failed")
	}
	status := err.status
	if status == 0 {
		status = http.StatusBadRequest
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(workerDrainErrorBody{
		Error: err.message,
		Code:  err.code,
		Host:  err.host,
	})
}

func (d *daemon) workerDrainStatusH(w http.ResponseWriter, r *http.Request) {
	d.ensureWorkerDrainsLoaded()
	now := time.Now().UTC()
	if d.hosts != nil {
		now = d.hosts.clock().UTC()
	}
	writeJSON(w, d.buildWorkerDrainStatus(now))
}

func (d *daemon) workerDrainH(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, workerDrainMaxBody)
	var req client.WorkerDrainRequest
	if err := decodeBody(r, &req); err != nil {
		writeWorkerDrainAPIError(w, newWorkerDrainAPIError(http.StatusBadRequest,
			client.WorkerDrainCodeInvalidRequest, r.PathValue("name"), "invalid drain request body"))
		return
	}
	res, apiErr := d.drainWorkerHost(r.PathValue("name"), req)
	if apiErr != nil {
		writeWorkerDrainAPIError(w, apiErr)
		return
	}
	writeJSON(w, res)
}

func (d *daemon) workerUndrainH(w http.ResponseWriter, r *http.Request) {
	if r.Body != nil {
		defer r.Body.Close()
	}
	res, apiErr := d.undrainWorkerHost(r.PathValue("name"))
	if apiErr != nil {
		writeWorkerDrainAPIError(w, apiErr)
		return
	}
	writeJSON(w, res)
}
