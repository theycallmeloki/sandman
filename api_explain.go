package main

import "net/http"

// registerExplainRoutes wires the read-only explain endpoints. The parent
// must call this once from apiHandler (after the existing API routes):
//
//	d.registerExplainRoutes(mux)
//
// The endpoints are additive and preserve all existing API behavior.
func (d *daemon) registerExplainRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/explain/pipeline/{name}", d.instrument("explain.pipeline", hErr(d.explainPipelineH)))
	mux.HandleFunc("GET /api/v1/explain/job/{id}", d.instrument("explain.job", hErr(d.explainJobH)))
	mux.HandleFunc("GET /api/v1/explain/commit/{id}", d.instrument("explain.commit", hErr(d.explainCommitH)))
	mux.HandleFunc("GET /api/v1/explain/worker/{name}", d.instrument("explain.worker", hErr(d.explainWorkerH)))
}

func (d *daemon) explainPipelineH(w http.ResponseWriter, r *http.Request) error {
	out, err := d.explainPipeline(r.PathValue("name"))
	if err != nil {
		return err
	}
	writeJSON(w, out)
	return nil
}

func (d *daemon) explainJobH(w http.ResponseWriter, r *http.Request) error {
	out, err := d.explainJob(r.PathValue("id"))
	if err != nil {
		return err
	}
	writeJSON(w, out)
	return nil
}

func (d *daemon) explainCommitH(w http.ResponseWriter, r *http.Request) error {
	out, err := d.explainCommit(r.PathValue("id"))
	if err != nil {
		return err
	}
	writeJSON(w, out)
	return nil
}

func (d *daemon) explainWorkerH(w http.ResponseWriter, r *http.Request) error {
	out, err := d.explainWorker(r.PathValue("name"))
	if err != nil {
		return err
	}
	writeJSON(w, out)
	return nil
}
