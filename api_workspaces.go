package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"time"

	"sandman/client"
)

func (d *daemon) registerWorkspaceRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/workspaces", d.instrument("workspaces.list", hErr(d.listWorkspacesH)))
	mux.HandleFunc("GET /api/v1/ownership/{kind}/{name}", d.instrument("workspaces.owner", hErr(d.workspaceOwnerH)))
	mux.HandleFunc("GET /api/v1/workspaces/{name}", d.instrument("workspaces.inspect", hErr(d.inspectWorkspaceH)))
	mux.HandleFunc("PUT /api/v1/workspaces/{name}", d.instrument("workspaces.put", hErr(d.putWorkspaceH)))
	mux.HandleFunc("DELETE /api/v1/workspaces/{name}", d.instrument("workspaces.delete", hErr(d.deleteWorkspaceH)))
	mux.HandleFunc("POST /api/v1/workspaces/{name}/adopt", d.instrument("workspaces.adopt", hErr(d.adoptWorkspaceH)))
	mux.HandleFunc("GET /api/v1/workspaces/{name}/environments/{environment}", d.instrument("workspaces.environment", hErr(d.inspectWorkspaceEnvironmentH)))
	mux.HandleFunc("GET /api/v1/workspaces/{name}/environments/{environment}/health", d.instrument("workspaces.environment.health", hErr(d.workspaceEnvironmentHealthH)))
}

func (d *daemon) listWorkspacesH(w http.ResponseWriter, r *http.Request) error {
	list, err := d.listWorkspaces()
	if err != nil {
		return err
	}
	if d.auth.effectiveMode() == client.AuthModeRBAC {
		visible := list.Workspaces[:0]
		for _, ws := range list.Workspaces {
			if d.allowedForRequest(r, permWorkspaceRead, client.AccessScope{Workspace: ws.Name}) &&
				d.canViewWorkspaceForRequest(r, ws.Name) {
				visible = append(visible, ws)
			}
		}
		list.Workspaces = visible
	}
	writeJSON(w, list)
	return nil
}

func (d *daemon) inspectWorkspaceH(w http.ResponseWriter, r *http.Request) error {
	detail, err := d.getWorkspace(r.PathValue("name"))
	if err != nil {
		return err
	}
	if err := d.requirePermission(r, permWorkspaceRead, client.AccessScope{Workspace: detail.Name}); err != nil {
		return err
	}
	writeJSON(w, detail)
	return nil
}

func (d *daemon) putWorkspaceH(w http.ResponseWriter, r *http.Request) error {
	name := r.PathValue("name")
	if err := d.requirePermission(r, permWorkspaceWrite, client.AccessScope{Workspace: name}); err != nil {
		return err
	}
	body, err := readBody(r.Body, 4<<20)
	if err != nil {
		return workspaceStatusErr(http.StatusBadRequest, "invalid_workspace", "read workspace definition: %v", err)
	}
	if len(bytes.TrimSpace(body)) == 0 {
		return workspaceStatusErr(http.StatusBadRequest, "invalid_workspace", "workspace definition body is empty")
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	var def client.Workspace
	if err := dec.Decode(&def); err != nil {
		return workspaceStatusErr(http.StatusBadRequest, "invalid_workspace", "invalid workspace definition: %v", err)
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return workspaceStatusErr(http.StatusBadRequest, "invalid_workspace", "invalid workspace definition: unexpected trailing data")
	}
	if def.Name == "" {
		def.Name = name
	}
	if def.Name != name {
		return workspaceStatusErr(http.StatusBadRequest, "invalid_workspace",
			"workspace definition name %q does not match path name %q", def.Name, name)
	}
	detail, err := d.putWorkspace(def)
	if err != nil {
		return err
	}
	writeJSON(w, detail)
	return nil
}

func (d *daemon) deleteWorkspaceH(w http.ResponseWriter, r *http.Request) error {
	if err := d.requirePermission(r, permWorkspaceDel, client.AccessScope{Workspace: r.PathValue("name")}); err != nil {
		return err
	}
	if err := d.deleteWorkspace(r.PathValue("name"), r.URL.Query().Get("detach") == "1"); err != nil {
		return err
	}
	writeJSON(w, map[string]string{"deleted": r.PathValue("name")})
	return nil
}

func (d *daemon) adoptWorkspaceH(w http.ResponseWriter, r *http.Request) error {
	body, err := readBody(r.Body, 1<<20)
	if err != nil {
		return workspaceStatusErr(http.StatusBadRequest, "invalid_adopt_request", "read adopt request: %v", err)
	}
	if len(bytes.TrimSpace(body)) == 0 {
		return workspaceStatusErr(http.StatusBadRequest, "invalid_adopt_request", "adopt request body is empty")
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	var req client.WorkspaceAdoptRequest
	if err := dec.Decode(&req); err != nil {
		return workspaceStatusErr(http.StatusBadRequest, "invalid_adopt_request", "invalid adopt request: %v", err)
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return workspaceStatusErr(http.StatusBadRequest, "invalid_adopt_request", "invalid adopt request: unexpected trailing data")
	}
	targetName := r.PathValue("name")
	if err := d.requirePermission(r, permOwnershipWrite, client.AccessScope{Workspace: targetName}); err != nil {
		return err
	}
	if req.ExpectedOwner != nil {
		if err := d.requirePermission(r, permOwnershipWrite, client.AccessScope{
			Workspace:   req.ExpectedOwner.Workspace,
			Environment: req.ExpectedOwner.Environment,
		}); err != nil {
			return err
		}
	}
	res, err := d.adoptWorkspaceResources(targetName, req)
	if err != nil {
		return err
	}
	writeJSON(w, res)
	return nil
}

func (d *daemon) inspectWorkspaceEnvironmentH(w http.ResponseWriter, r *http.Request) error {
	if r.PathValue("environment") == "" {
		return workspaceStatusErr(http.StatusBadRequest, "environment_not_found", "environment name is required")
	}
	if err := d.requirePermission(r, permWorkspaceRead, client.AccessScope{Workspace: r.PathValue("name")}); err != nil {
		return err
	}
	detail, err := d.getWorkspaceEnvironment(r.PathValue("name"), r.PathValue("environment"))
	if err != nil {
		return err
	}
	writeJSON(w, detail)
	return nil
}

func (d *daemon) workspaceEnvironmentHealthH(w http.ResponseWriter, r *http.Request) error {
	if err := d.requirePermission(r, permWorkspaceRead, client.AccessScope{Workspace: r.PathValue("name")}); err != nil {
		return err
	}
	rep, err := d.workspaceEnvironmentHealth(r.PathValue("name"), r.PathValue("environment"), time.Now().UTC())
	if err != nil {
		return err
	}
	writeJSON(w, rep)
	return nil
}

func (d *daemon) workspaceOwnerH(w http.ResponseWriter, r *http.Request) error {
	rec, err := d.getWorkspaceResourceOwner(r.PathValue("kind"), r.PathValue("name"))
	if err != nil {
		return err
	}
	if err := d.requirePermission(r, permWorkspaceRead, client.AccessScope{
		Workspace:   rec.Owner.Workspace,
		Environment: rec.Owner.Environment,
	}); err != nil {
		return err
	}
	writeJSON(w, rec)
	return nil
}

func writeErrCode(w http.ResponseWriter, code int, errCode, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": msg, "code": errCode})
}

// writeErrCodeWithRecovery writes an error envelope carrying a stable
// machine-readable code plus an actionable recovery link.
func writeErrCodeWithRecovery(w http.ResponseWriter, code int, errCode, msg, recoveryLink string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": msg, "code": errCode, "recoveryLink": recoveryLink})
}
