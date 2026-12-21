package main

// Source connector HTTP API (ADR 0008): declaration create/list/inspect/
// update/delete, redacted status, manual run/cancel, bounded run history,
// pause/resume, and explicit checkpoint reset. Declarations are parsed with
// the strict connector schema (YAML or JSON accepted on create/update);
// secret references resolve only in the daemon control plane and never enter
// responses, status, run records, logs, or errors.

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"sandman/client"
	"sandman/internal/connectors"
)

func (d *daemon) connectorService() *connectors.Service {
	rt := d.runtime()
	rt.connectorInitMu.Lock()
	defer rt.connectorInitMu.Unlock()
	if rt.connectorSvc == nil {
		svc := connectors.NewService(d.state, func(name string) (map[string]string, error) {
			rec, err := d.loadSecret(name)
			if err != nil {
				return nil, err
			}
			return rec.Data, nil
		})
		svc.SetRepositoryStore(d.store)
		svc.SetCommitNotifier(func(repo, branch, commitID string) {
			cm, err := d.store.InspectCommit(commitID)
			if err != nil {
				return
			}
			if cm.Branch == "" {
				cm.Branch = branch
			}
			d.notifyCommit(cm)
		})
		svc.StartScheduler(time.Second)
		rt.connectorSvc = svc
	}
	return rt.connectorSvc
}

// startConnectorScheduler initializes the connector control plane (adapter,
// startup recovery, and schedule loop) at daemon boot.
func (d *daemon) startConnectorScheduler() {
	d.connectorService()
}

// stopConnectorScheduler stops the connector schedule loop during graceful
// shutdown.
func (d *daemon) stopConnectorScheduler() {
	rt := d.runtime()
	rt.connectorInitMu.Lock()
	svc := rt.connectorSvc
	rt.connectorInitMu.Unlock()
	if svc != nil {
		svc.StopScheduler()
	}
}

func (d *daemon) registerConnectorRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/v1/connectors", d.instrument("connectors.create", hErr(d.createConnectorH)))
	mux.HandleFunc("GET /api/v1/connectors", d.instrument("connectors.list", hErr(d.listConnectorsH)))
	mux.HandleFunc("GET /api/v1/connectors/{name}", d.instrument("connectors.inspect", hErr(d.inspectConnectorH)))
	mux.HandleFunc("PUT /api/v1/connectors/{name}", d.instrument("connectors.update", hErr(d.updateConnectorH)))
	mux.HandleFunc("DELETE /api/v1/connectors/{name}", d.instrument("connectors.delete", hErr(d.deleteConnectorH)))
	mux.HandleFunc("GET /api/v1/connectors/{name}/status", d.instrument("connectors.status", hErr(d.connectorStatusH)))
	mux.HandleFunc("POST /api/v1/connectors/{name}/run", d.instrument("connectors.run", hErr(d.runConnectorH)))
	mux.HandleFunc("GET /api/v1/connectors/{name}/runs", d.instrument("connectors.runs", hErr(d.connectorRunsH)))
	mux.HandleFunc("GET /api/v1/connectors/{name}/runs/{runId}", d.instrument("connectors.run.inspect", hErr(d.connectorRunH)))
	mux.HandleFunc("POST /api/v1/connectors/{name}/cancel", d.instrument("connectors.cancel", hErr(d.cancelConnectorH)))
	mux.HandleFunc("POST /api/v1/connectors/{name}/pause", d.instrument("connectors.pause", hErr(d.pauseConnectorH)))
	mux.HandleFunc("POST /api/v1/connectors/{name}/resume", d.instrument("connectors.resume", hErr(d.resumeConnectorH)))
	mux.HandleFunc("POST /api/v1/connectors/{name}/reset-checkpoint", d.instrument("connectors.reset_checkpoint", hErr(d.resetConnectorCheckpointH)))
}

func readConnectorDeclaration(r *http.Request) (*client.Connector, *client.ConnectorReport, error) {
	defer r.Body.Close()
	data, err := io.ReadAll(io.LimitReader(r.Body, connectors.MaxConfigBytes+1))
	if err != nil {
		return nil, nil, fmt.Errorf("invalid_connector: cannot read declaration: %v", err)
	}
	decl, rep := connectors.Parse("request", data)
	if !rep.Valid {
		return nil, rep, connectors.DiagnosticsError(rep)
	}
	return decl, rep, nil
}

func (d *daemon) createConnectorH(w http.ResponseWriter, r *http.Request) error {
	decl, _, err := readConnectorDeclaration(r)
	if err != nil {
		return err
	}
	info, err := d.connectorService().Create(*decl)
	if err != nil {
		return err
	}
	writeJSON(w, info)
	return nil
}

func (d *daemon) listConnectorsH(w http.ResponseWriter, r *http.Request) error {
	out, err := d.connectorService().List()
	if err != nil {
		return err
	}
	writeJSON(w, out)
	return nil
}

func (d *daemon) inspectConnectorH(w http.ResponseWriter, r *http.Request) error {
	info, err := d.connectorService().Inspect(r.PathValue("name"))
	if err != nil {
		return err
	}
	writeJSON(w, info)
	return nil
}

func connIdempotencyKey(r *http.Request) string {
	if k := strings.TrimSpace(r.URL.Query().Get("idempotencyKey")); k != "" {
		return k
	}
	return strings.TrimSpace(r.Header.Get("Idempotency-Key"))
}

func (d *daemon) updateConnectorH(w http.ResponseWriter, r *http.Request) error {
	name := r.PathValue("name")
	decl, _, err := readConnectorDeclaration(r)
	if err != nil {
		return err
	}
	if decl.Name == "" {
		decl.Name = name
	}
	info, err := d.connectorService().Update(name, *decl, connIdempotencyKey(r))
	if err != nil {
		return err
	}
	writeJSON(w, info)
	return nil
}

func (d *daemon) deleteConnectorH(w http.ResponseWriter, r *http.Request) error {
	if err := d.connectorService().Delete(r.PathValue("name")); err != nil {
		return err
	}
	writeJSON(w, map[string]string{"ok": "true"})
	return nil
}

func (d *daemon) connectorStatusH(w http.ResponseWriter, r *http.Request) error {
	st, err := d.connectorService().Status(r.PathValue("name"))
	if err != nil {
		return err
	}
	writeJSON(w, st)
	return nil
}

func (d *daemon) runConnectorH(w http.ResponseWriter, r *http.Request) error {
	name := r.PathValue("name")
	var req client.ConnectorRunRequest
	if err := decodeBody(r, &req); err != nil {
		return fmt.Errorf("invalid_connector: invalid request body: %v", err)
	}
	if req.IdempotencyKey == "" {
		req.IdempotencyKey = strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	}
	run, err := d.connectorService().Run(r.Context(), name, req)
	if err != nil {
		return err
	}
	writeJSON(w, run)
	return nil
}

func (d *daemon) connectorRunsH(w http.ResponseWriter, r *http.Request) error {
	limit := 0
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 0 {
			return fmt.Errorf("invalid_connector: limit must be a non-negative integer")
		}
		limit = n
	}
	out, err := d.connectorService().Runs(r.PathValue("name"), limit)
	if err != nil {
		return err
	}
	writeJSON(w, out)
	return nil
}

func (d *daemon) connectorRunH(w http.ResponseWriter, r *http.Request) error {
	run, err := d.connectorService().RunRecord(r.PathValue("name"), r.PathValue("runId"))
	if err != nil {
		return err
	}
	writeJSON(w, run)
	return nil
}

func (d *daemon) cancelConnectorH(w http.ResponseWriter, r *http.Request) error {
	run, err := d.connectorService().Cancel(r.PathValue("name"))
	if err != nil {
		return err
	}
	writeJSON(w, run)
	return nil
}

func (d *daemon) pauseConnectorH(w http.ResponseWriter, r *http.Request) error {
	info, err := d.connectorService().Pause(r.PathValue("name"))
	if err != nil {
		return err
	}
	writeJSON(w, info)
	return nil
}

func (d *daemon) resumeConnectorH(w http.ResponseWriter, r *http.Request) error {
	info, err := d.connectorService().Resume(r.PathValue("name"))
	if err != nil {
		return err
	}
	writeJSON(w, info)
	return nil
}

func (d *daemon) resetConnectorCheckpointH(w http.ResponseWriter, r *http.Request) error {
	var body struct {
		Confirm        bool   `json:"confirm"`
		IdempotencyKey string `json:"idempotencyKey"`
	}
	if err := decodeBody(r, &body); err != nil {
		return fmt.Errorf("invalid_connector: invalid request body: %v", err)
	}
	key := body.IdempotencyKey
	if key == "" {
		key = connIdempotencyKey(r)
	}
	st, err := d.connectorService().ResetCheckpoint(r.PathValue("name"), body.Confirm, key)
	if err != nil {
		return err
	}
	writeJSON(w, st)
	return nil
}

// statusCoder is implemented by connector errors so hErr can carry their
// typed HTTP status without re-parsing message text.
type statusCoder interface{ HTTPStatus() int }

func connectorStatusError(err error) (int, bool) {
	var sc statusCoder
	if errors.As(err, &sc) {
		return sc.HTTPStatus(), true
	}
	return 0, false
}
