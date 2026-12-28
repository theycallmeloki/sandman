package main

// HTTP API for project-scoped identity, service accounts, token lifecycle,
// role bindings, local sessions, and whoami (ADR 0015 bounded slice).
//
// Responses never include password hashes, token hashes, or plaintext
// credentials (plaintext service/session tokens are returned exactly once
// with Cache-Control: no-store). Lifecycle mutations and denials are
// recorded in the value-free security audit stream; mutation audit records
// gain actor/scope/decision attribution through the shared middleware.

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"

	"sandman/client"
)

func (d *daemon) registerIdentityRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/auth/whoami", d.instrument("auth.whoami", hErr(d.whoamiH)))
	mux.HandleFunc("POST /api/v1/auth/sessions", d.instrument("auth.session.create", hErr(d.createSessionH)))
	mux.HandleFunc("GET /api/v1/auth/sessions", d.instrument("auth.session.list", hErr(d.listSessionsH)))
	mux.HandleFunc("DELETE /api/v1/auth/sessions", d.instrument("auth.session.logout_all", hErr(d.logoutAllH)))
	mux.HandleFunc("DELETE /api/v1/auth/sessions/{id}", d.instrument("auth.session.delete", hErr(d.deleteSessionH)))
	mux.HandleFunc("POST /api/v1/auth/sessions/{id}/rotate", d.instrument("auth.session.rotate", hErr(d.rotateSessionH)))
	mux.HandleFunc("GET /api/v1/auth/csrf", hErr(d.csrfH))
	mux.HandleFunc("POST /api/v1/auth/logout", d.instrument("auth.logout", hErr(d.logoutH)))
	mux.HandleFunc("GET /api/v1/auth/providers", d.instrument("auth.providers.list", hErr(d.listProvidersH)))
	mux.HandleFunc("POST /api/v1/auth/providers", d.instrument("auth.providers.create", hErr(d.createProviderH)))
	mux.HandleFunc("GET /api/v1/auth/providers/{id}", d.instrument("auth.providers.inspect", hErr(d.inspectProviderH)))
	mux.HandleFunc("PUT /api/v1/auth/providers/{id}", d.instrument("auth.providers.update", hErr(d.updateProviderH)))
	mux.HandleFunc("DELETE /api/v1/auth/providers/{id}", d.instrument("auth.providers.delete", hErr(d.deleteProviderH)))
	mux.HandleFunc("GET /auth/login/{provider}", hErr(d.oidcLoginH))
	mux.HandleFunc("GET /auth/callback", hErr(d.oidcCallbackH))
	mux.HandleFunc("POST /auth/logout", hErr(d.browserLogoutH))
	mux.HandleFunc("GET /api/v1/invites", d.instrument("invites.list", hErr(d.listInvitesH)))
	mux.HandleFunc("POST /api/v1/invites", d.instrument("invites.create", hErr(d.createInviteH)))
	mux.HandleFunc("DELETE /api/v1/invites/{id}", d.instrument("invites.revoke", hErr(d.revokeInviteH)))
	mux.HandleFunc("POST /api/v1/invites/{id}/redeem", d.instrument("invites.redeem", hErr(d.redeemInviteH)))
	mux.HandleFunc("GET /api/v1/principals", d.instrument("principals.list", hErr(d.listPrincipalsH)))
	mux.HandleFunc("POST /api/v1/principals", d.instrument("principals.create", hErr(d.createPrincipalH)))
	mux.HandleFunc("GET /api/v1/principals/{id}", d.instrument("principals.inspect", hErr(d.inspectPrincipalH)))
	mux.HandleFunc("POST /api/v1/principals/{id}/disable", d.instrument("principals.disable", hErr(d.disablePrincipalH)))
	mux.HandleFunc("POST /api/v1/principals/{id}/enable", d.instrument("principals.enable", hErr(d.enablePrincipalH)))
	mux.HandleFunc("POST /api/v1/principals/{id}/suspend", d.instrument("principals.suspend", hErr(d.suspendPrincipalH)))
	mux.HandleFunc("POST /api/v1/principals/{id}/restore", d.instrument("principals.restore", hErr(d.restorePrincipalH)))
	mux.HandleFunc("POST /api/v1/principals/{id}/delete", d.instrument("principals.delete", hErr(d.deletePrincipalH)))
	mux.HandleFunc("DELETE /api/v1/principals/{id}/sessions", d.instrument("principals.sessions.revoke", hErr(d.revokePrincipalSessionsH)))
	mux.HandleFunc("GET /api/v1/principals/{id}/identities", d.instrument("principals.identities.list", hErr(d.listPrincipalIdentitiesH)))
	mux.HandleFunc("DELETE /api/v1/principals/{id}/identities/{linkId}", d.instrument("principals.identities.unlink", hErr(d.unlinkPrincipalIdentityH)))
	mux.HandleFunc("POST /api/v1/principals/{id}/password", d.instrument("principals.password", hErr(d.rotatePasswordH)))
	mux.HandleFunc("GET /api/v1/service-accounts", d.instrument("serviceaccounts.list", hErr(d.listServiceAccountsH)))
	mux.HandleFunc("POST /api/v1/service-accounts", d.instrument("serviceaccounts.create", hErr(d.createServiceAccountH)))
	mux.HandleFunc("GET /api/v1/service-accounts/{id}", d.instrument("serviceaccounts.inspect", hErr(d.inspectServiceAccountH)))
	mux.HandleFunc("DELETE /api/v1/service-accounts/{id}", d.instrument("serviceaccounts.delete", hErr(d.deleteServiceAccountH)))
	mux.HandleFunc("POST /api/v1/service-accounts/{id}/tokens", d.instrument("tokens.create", hErr(d.createServiceTokenH)))
	mux.HandleFunc("GET /api/v1/service-accounts/{id}/tokens", d.instrument("tokens.list", hErr(d.listServiceTokensH)))
	mux.HandleFunc("DELETE /api/v1/service-accounts/{id}/tokens/{tokenId}", d.instrument("tokens.revoke", hErr(d.revokeServiceTokenH)))
	mux.HandleFunc("POST /api/v1/service-accounts/{id}/tokens/{tokenId}/rotate", d.instrument("tokens.rotate", hErr(d.rotateServiceTokenH)))
	mux.HandleFunc("GET /api/v1/workspaces/{name}/access", d.instrument("workspaces.access.get", hErr(d.getWorkspaceAccessH)))
	mux.HandleFunc("PUT /api/v1/workspaces/{name}/access", d.instrument("workspaces.access.put", hErr(d.putWorkspaceAccessH)))
	mux.HandleFunc("GET /api/v1/instance/access", d.instrument("instance.access.get", hErr(d.getInstanceAccessH)))
	mux.HandleFunc("POST /api/v1/instance/access", d.instrument("instance.access.grant", hErr(d.addInstanceBindingH)))
	mux.HandleFunc("DELETE /api/v1/instance/access/{id}", d.instrument("instance.access.revoke", hErr(d.deleteInstanceBindingH)))
}

func decodeStrictBody(r *http.Request, out any, max int64) error {
	body, err := readBody(r.Body, max)
	if err != nil {
		return err
	}
	if len(bytes.TrimSpace(body)) == 0 {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(out); err != nil {
		return err
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return io.ErrUnexpectedEOF
	}
	return nil
}

func (d *daemon) whoamiH(w http.ResponseWriter, r *http.Request) error {
	mode := d.auth.effectiveMode()
	actor := actorFromContext(r.Context())
	if actor == nil {
		actor = anonymousActor()
	}
	out := client.WhoAmI{
		SchemaVersion: client.IdentitySchemaVersion,
		AuthMode:      mode,
		PrincipalID:   actor.PrincipalID,
		Kind:          actor.Kind,
		Name:          actor.Name,
		AuthMethod:    actor.AuthMethod,
		TokenID:       actor.TokenID,
		SessionID:     actor.SessionID,
		ProviderID:    actor.ProviderID,
		Roles:         d.effectiveRoleSummaries(actor),
	}
	writeJSON(w, out)
	return nil
}

func (d *daemon) createSessionH(w http.ResponseWriter, r *http.Request) error {
	actor := actorFromContext(r.Context())
	if actor == nil || actor.Kind != client.PrincipalKindOperator {
		return workspaceStatusErr(http.StatusBadRequest, "session_unavailable", "local sessions require an authenticated operator principal")
	}
	if actor.LegacyCompat {
		return workspaceStatusErr(http.StatusBadRequest, "session_unavailable", "the legacy Basic compatibility principal does not use local sessions")
	}
	sess, err := d.createSession(actor)
	if err != nil {
		return err
	}
	d.recordSecurityForRequest(r, securityAuditRecord{
		Event:       "session.created",
		PrincipalID: sess.PrincipalID,
		Decision:    "allow",
		Status:      http.StatusCreated,
	})
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, sess)
	return nil
}

func (d *daemon) deleteSessionH(w http.ResponseWriter, r *http.Request) error {
	id := r.PathValue("id")
	if id == "" {
		return workspaceStatusErr(http.StatusBadRequest, "invalid_request", "session id is required")
	}
	actor := actorFromContext(r.Context())
	if actor == nil {
		return workspaceStatusErr(http.StatusUnauthorized, "unauthorized", "unauthorized")
	}
	d.sessionsMu.Lock()
	entry, existed := d.sessions[id]
	owned := existed && entry.PrincipalID == actor.PrincipalID
	if existed && !owned && actor.SessionID != id && d.auth.effectiveMode() == client.AuthModeRBAC {
		d.sessionsMu.Unlock()
		if !d.allowedForRequest(r, permIdentityAdmin, client.AccessScope{}) {
			return workspaceStatusErr(http.StatusForbidden, "forbidden", "forbidden")
		}
		d.sessionsMu.Lock()
	}
	targetPrincipalID := ""
	if existed {
		targetPrincipalID = entry.PrincipalID
	}
	delete(d.sessions, id)
	d.sessionsMu.Unlock()
	if !existed && !actor.LegacyCompat {
		return workspaceStatusErr(http.StatusNotFound, "session_not_found", "session %q not found", id)
	}
	if actor.SessionID == id {
		d.clearSessionCookies(w, r)
	}
	if targetPrincipalID == "" {
		targetPrincipalID = actor.PrincipalID
	}
	d.recordSecurityForRequest(r, securityAuditRecord{
		Event:       "session.revoked",
		PrincipalID: targetPrincipalID,
		Decision:    "allow",
		Action:      "session.revoke",
		Status:      http.StatusOK,
	})
	writeJSON(w, map[string]string{"ok": "true"})
	return nil
}

// ---- principal and service account handlers ----

func (d *daemon) requireIdentityAdmin(r *http.Request) error {
	return d.requirePermission(r, permIdentityAdmin, client.AccessScope{})
}

func (d *daemon) requireServiceAccountPerm(r *http.Request, p *principalRecord, perm string) error {
	if p != nil && p.Kind == client.PrincipalKindService && p.OwnerWorkspace != "" {
		if d.allowedForRequest(r, perm, client.AccessScope{Workspace: p.OwnerWorkspace}) {
			info := auditInfoFromContext(r.Context())
			if info != nil {
				info.Workspace = p.OwnerWorkspace
				info.Action = perm
				info.Decision = "allow"
			}
			return nil
		}
		if !d.allowedForRequest(r, permIdentityAdmin, client.AccessScope{}) {
			return d.requirePermission(r, perm, client.AccessScope{Workspace: p.OwnerWorkspace})
		}
	}
	return d.requirePermission(r, permIdentityAdmin, client.AccessScope{})
}

func principalView(rec *principalRecord) client.Principal {
	p := rec.Principal
	return p
}

func (d *daemon) principalByIDLocked(st *identityState, id string) (*principalRecord, error) {
	rec, ok := st.principals[id]
	if !ok {
		return nil, workspaceStatusErr(http.StatusNotFound, "principal_not_found", "principal %q not found", id)
	}
	return rec, nil
}

func (d *daemon) listPrincipalsH(w http.ResponseWriter, r *http.Request) error {
	// Instance admins see all principals; workspace owners see service
	// accounts they can manage in their workspace. No credential material
	// is ever returned.
	st, err := d.loadIdentityState()
	if err != nil {
		return err
	}
	out := client.PrincipalList{SchemaVersion: client.IdentitySchemaVersion, Principals: []client.Principal{}}
	all := d.allowedForRequest(r, permIdentityAdmin, client.AccessScope{})
	for _, rec := range st.principals {
		visible := all
		if !visible && rec.Kind == client.PrincipalKindService && rec.OwnerWorkspace != "" {
			visible = d.allowedForRequest(r, permSvcAcctRead, client.AccessScope{Workspace: rec.OwnerWorkspace})
		}
		if visible {
			out.Principals = append(out.Principals, principalView(rec))
		}
	}
	sort.SliceStable(out.Principals, func(i, j int) bool {
		if out.Principals[i].Name != out.Principals[j].Name {
			return out.Principals[i].Name < out.Principals[j].Name
		}
		return out.Principals[i].ID < out.Principals[j].ID
	})
	writeJSON(w, out)
	return nil
}

func (d *daemon) createPrincipalLocked(req client.CreatePrincipalRequest, actor *requestActor) (client.Principal, error) {
	kind := strings.TrimSpace(req.Kind)
	if kind == "" {
		kind = client.PrincipalKindOperator
	}
	if kind != client.PrincipalKindOperator && kind != client.PrincipalKindService {
		return client.Principal{}, workspaceStatusErr(http.StatusBadRequest, "invalid_principal", "kind must be operator or service")
	}
	name := strings.TrimSpace(req.Name)
	if !validPrincipalName(name) {
		return client.Principal{}, workspaceStatusErr(http.StatusBadRequest, "invalid_principal", "invalid principal name %q", req.Name)
	}
	if kind == client.PrincipalKindOperator && req.Password == "" {
		return client.Principal{}, workspaceStatusErr(http.StatusBadRequest, "invalid_principal", "operator principals require a password")
	}
	if kind == client.PrincipalKindService && req.Password != "" {
		return client.Principal{}, workspaceStatusErr(http.StatusBadRequest, "invalid_principal", "service accounts must not set a password")
	}
	ownerWorkspace := strings.TrimSpace(req.OwnerWorkspace)
	if kind != client.PrincipalKindService && ownerWorkspace != "" {
		return client.Principal{}, workspaceStatusErr(http.StatusBadRequest, "invalid_principal", "operator principals cannot be workspace-owned service accounts")
	}
	if ownerWorkspace != "" && !validAccessWorkspaceName(ownerWorkspace) {
		return client.Principal{}, workspaceStatusErr(http.StatusBadRequest, "invalid_principal", "invalid ownerWorkspace %q", ownerWorkspace)
	}
	if err := d.ensureIdentityDirs(); err != nil {
		return client.Principal{}, err
	}
	st, err := d.loadIdentityStateLocked()
	if err != nil {
		return client.Principal{}, err
	}
	if existing := findPrincipalByName(st, name); existing != nil {
		return client.Principal{}, workspaceStatusErr(http.StatusConflict, "principal_exists", "principal name %q already exists", name)
	}
	rec := &principalRecord{
		SchemaVersion: identitySchemaVersion,
	}
	rec.ID = identityID(principalIDPrefix)
	rec.Kind = kind
	rec.Name = name
	rec.DisplayName = strings.TrimSpace(req.DisplayName)
	rec.Description = strings.TrimSpace(req.Description)
	rec.Status = client.PrincipalStatusActive
	rec.LifecycleState = client.LifecycleStateActive
	rec.OwnerWorkspace = ownerWorkspace
	now := nowRFC3339()
	rec.CreatedAt = now
	rec.UpdatedAt = now
	if actor != nil {
		rec.CreatedBy = actor.PrincipalID
	}
	if kind == client.PrincipalKindOperator {
		hash, err := hashPassword(req.Password)
		if err != nil {
			return client.Principal{}, workspaceStatusErr(http.StatusBadRequest, "invalid_principal", "%v", err)
		}
		rec.PasswordHash = hash
		rec.PasswordUpdatedAt = now
	}
	if err := d.savePrincipalLocked(rec); err != nil {
		return client.Principal{}, err
	}
	return principalView(rec), nil
}

func validPrincipalName(name string) bool {
	if name == "" || len(name) > 128 {
		return false
	}
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9',
			r == '.', r == '_', r == '-', r == '@':
		default:
			return false
		}
	}
	return true
}

func validAccessWorkspaceName(name string) bool {
	if name == "" || len(name) > 64 {
		return false
	}
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9',
			r == '.', r == '_', r == '-':
		default:
			return false
		}
	}
	return name[0] != '.'
}

func (d *daemon) createPrincipalH(w http.ResponseWriter, r *http.Request) error {
	var req client.CreatePrincipalRequest
	if err := decodeStrictBody(r, &req, 64<<10); err != nil {
		return workspaceStatusErr(http.StatusBadRequest, "invalid_request", "invalid request body: %v", err)
	}
	if strings.TrimSpace(req.Kind) == "" {
		req.Kind = client.PrincipalKindOperator
	}
	if req.Kind == client.PrincipalKindOperator {
		if err := d.requireIdentityAdmin(r); err != nil {
			return err
		}
	} else if req.OwnerWorkspace != "" {
		if err := d.requirePermission(r, permSvcAcctWrite, client.AccessScope{Workspace: req.OwnerWorkspace}); err != nil {
			if !d.allowedForRequest(r, permIdentityAdmin, client.AccessScope{}) {
				return err
			}
			if err := d.requireIdentityAdmin(r); err != nil {
				return err
			}
		}
	} else {
		if err := d.requireIdentityAdmin(r); err != nil {
			return err
		}
	}
	actor := actorFromContext(r.Context())
	d.identityMu.Lock()
	p, err := d.createPrincipalLocked(req, actor)
	d.identityMu.Unlock()
	if err != nil {
		return err
	}
	d.recordSecurityForRequest(r, securityAuditRecord{
		Event:       "principal.created",
		PrincipalID: p.ID,
		Action:      "principal.create",
		Decision:    "allow",
		Status:      http.StatusCreated,
	})
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, p)
	return nil
}

func (d *daemon) inspectPrincipalH(w http.ResponseWriter, r *http.Request) error {
	st, err := d.loadIdentityState()
	if err != nil {
		return err
	}
	rec, err := d.principalByIDLocked(st, r.PathValue("id"))
	if err != nil {
		return err
	}
	if err := d.requireServiceAccountPerm(r, rec, permSvcAcctRead); err != nil {
		if rec.Kind == client.PrincipalKindOperator || rec.OwnerWorkspace == "" {
			return d.requireIdentityAdmin(r)
		}
		return err
	}
	writeJSON(w, principalView(rec))
	return nil
}

func (d *daemon) setPrincipalStatusH(w http.ResponseWriter, r *http.Request, active bool) error {
	event := "principal.disabled"
	if active {
		event = "principal.enabled"
	}
	return d.applyPrincipalStatus(w, r, active, event, "")
}

func (d *daemon) checkLastAdminAfterDisableLocked(st *identityState, disablingID string) error {
	access, err := d.loadAccessState()
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	remaining := 0
	seen := map[string]bool{}
	for _, b := range access.InstanceBindings {
		if b.Role != client.RoleInstanceAdmin || expired(b.ExpiresAt, now) {
			continue
		}
		if b.PrincipalID == disablingID {
			continue
		}
		p, ok := st.principals[b.PrincipalID]
		if ok && p.Status == client.PrincipalStatusActive && !seen[b.PrincipalID] {
			seen[b.PrincipalID] = true
			remaining++
		}
	}
	if d.auth.enabled() {
		remaining++
	}
	if remaining < 1 {
		return workspaceStatusErr(http.StatusConflict, "last_admin_protected", "cannot disable the last active instance-admin principal")
	}
	return nil
}

func (d *daemon) disablePrincipalH(w http.ResponseWriter, r *http.Request) error {
	return d.setPrincipalStatusH(w, r, false)
}

func (d *daemon) enablePrincipalH(w http.ResponseWriter, r *http.Request) error {
	return d.setPrincipalStatusH(w, r, true)
}

func (d *daemon) rotatePasswordH(w http.ResponseWriter, r *http.Request) error {
	var req client.RotatePasswordRequest
	if err := decodeStrictBody(r, &req, 64<<10); err != nil {
		return workspaceStatusErr(http.StatusBadRequest, "invalid_request", "invalid request body: %v", err)
	}
	st, err := d.loadIdentityState()
	if err != nil {
		return err
	}
	rec, err := d.principalByIDLocked(st, r.PathValue("id"))
	if err != nil {
		return err
	}
	actor := actorFromContext(r.Context())
	isSelf := actor != nil && actor.PrincipalID == rec.ID
	if !isSelf {
		if err := d.requireIdentityAdmin(r); err != nil {
			return err
		}
	}
	if rec.Kind != client.PrincipalKindOperator {
		return workspaceStatusErr(http.StatusBadRequest, "invalid_principal", "only operator principals have passwords")
	}
	hash, err := hashPassword(req.Password)
	if err != nil {
		return workspaceStatusErr(http.StatusBadRequest, "invalid_principal", "%v", err)
	}
	d.identityMu.Lock()
	st, err = d.loadIdentityStateLocked()
	if err != nil {
		d.identityMu.Unlock()
		return err
	}
	rec, err = d.principalByIDLocked(st, r.PathValue("id"))
	if err != nil {
		d.identityMu.Unlock()
		return err
	}
	now := nowRFC3339()
	rec.PasswordHash = hash
	rec.PasswordUpdatedAt = now
	rec.UpdatedAt = now
	if err := d.savePrincipalLocked(rec); err != nil {
		d.identityMu.Unlock()
		return err
	}
	d.identityMu.Unlock()
	d.revokeSessionsForPrincipal(rec.ID)
	d.recordSecurityForRequest(r, securityAuditRecord{
		Event:       "password.rotated",
		PrincipalID: rec.ID,
		Action:      "password.rotate",
		Decision:    "allow",
		Status:      http.StatusOK,
	})
	writeJSON(w, map[string]string{"ok": "true", "principalId": rec.ID})
	return nil
}

// ---- service accounts ----

func (d *daemon) listServiceAccountsH(w http.ResponseWriter, r *http.Request) error {
	st, err := d.loadIdentityState()
	if err != nil {
		return err
	}
	all := d.allowedForRequest(r, permSvcAcctRead, client.AccessScope{})
	admin := d.allowedForRequest(r, permIdentityAdmin, client.AccessScope{})
	out := client.PrincipalList{SchemaVersion: client.IdentitySchemaVersion, Principals: []client.Principal{}}
	for _, rec := range st.principals {
		if rec.Kind != client.PrincipalKindService {
			continue
		}
		visible := admin || all
		if !visible && rec.OwnerWorkspace != "" {
			visible = d.allowedForRequest(r, permSvcAcctRead, client.AccessScope{Workspace: rec.OwnerWorkspace})
		}
		if visible {
			out.Principals = append(out.Principals, principalView(rec))
		}
	}
	sort.SliceStable(out.Principals, func(i, j int) bool { return out.Principals[i].Name < out.Principals[j].Name })
	writeJSON(w, out)
	return nil
}

func (d *daemon) createServiceAccountH(w http.ResponseWriter, r *http.Request) error {
	var req client.CreatePrincipalRequest
	if err := decodeStrictBody(r, &req, 64<<10); err != nil {
		return workspaceStatusErr(http.StatusBadRequest, "invalid_request", "invalid request body: %v", err)
	}
	req.Kind = client.PrincipalKindService
	if req.Password != "" {
		return workspaceStatusErr(http.StatusBadRequest, "invalid_principal", "service accounts must not set a password")
	}
	if req.OwnerWorkspace != "" {
		if d.auth.effectiveMode() == client.AuthModeRBAC &&
			!d.allowedForRequest(r, permSvcAcctWrite, client.AccessScope{Workspace: req.OwnerWorkspace}) &&
			!d.allowedForRequest(r, permIdentityAdmin, client.AccessScope{}) {
			return d.requirePermission(r, permSvcAcctWrite, client.AccessScope{Workspace: req.OwnerWorkspace})
		}
	} else {
		if err := d.requireIdentityAdmin(r); err != nil {
			return err
		}
	}
	actor := actorFromContext(r.Context())
	d.identityMu.Lock()
	p, err := d.createPrincipalLocked(req, actor)
	d.identityMu.Unlock()
	if err != nil {
		return err
	}
	d.recordSecurityForRequest(r, securityAuditRecord{
		Event:       "serviceaccount.created",
		PrincipalID: p.ID,
		Action:      "serviceaccount.create",
		Decision:    "allow",
		Status:      http.StatusCreated,
	})
	writeJSON(w, p)
	return nil
}

func (d *daemon) serviceAccountByID(st *identityState, id string) (*principalRecord, error) {
	rec, err := d.principalByIDLocked(st, id)
	if err != nil {
		return nil, err
	}
	if rec.Kind != client.PrincipalKindService {
		return nil, workspaceStatusErr(http.StatusNotFound, "service_account_not_found", "service account %q not found", id)
	}
	return rec, nil
}

func (d *daemon) inspectServiceAccountH(w http.ResponseWriter, r *http.Request) error {
	st, err := d.loadIdentityState()
	if err != nil {
		return err
	}
	rec, err := d.serviceAccountByID(st, r.PathValue("id"))
	if err != nil {
		return err
	}
	if err := d.requireServiceAccountPerm(r, rec, permSvcAcctRead); err != nil {
		return err
	}
	writeJSON(w, principalView(rec))
	return nil
}

func (d *daemon) deleteServiceAccountH(w http.ResponseWriter, r *http.Request) error {
	st, err := d.loadIdentityState()
	if err != nil {
		return err
	}
	rec, err := d.serviceAccountByID(st, r.PathValue("id"))
	if err != nil {
		return err
	}
	if err := d.requireServiceAccountPerm(r, rec, permSvcAcctWrite); err != nil {
		return err
	}
	// DELETE disables the service principal and revokes every token; the
	// record stays for historical audit attribution.
	return d.setPrincipalStatusH(w, r, false)
}

// ---- service token lifecycle ----

func (d *daemon) serviceAccountForTokenRoute(r *http.Request) (*identityState, *principalRecord, error) {
	st, err := d.loadIdentityState()
	if err != nil {
		return nil, nil, err
	}
	rec, err := d.serviceAccountByID(st, r.PathValue("id"))
	if err != nil {
		return nil, nil, err
	}
	if err := d.requireServiceAccountPerm(r, rec, permSvcAcctWrite); err != nil {
		return nil, nil, err
	}
	return st, rec, nil
}

func (d *daemon) createServiceTokenH(w http.ResponseWriter, r *http.Request) error {
	var req client.ServiceTokenRequest
	if err := decodeStrictBody(r, &req, 64<<10); err != nil {
		return workspaceStatusErr(http.StatusBadRequest, "invalid_request", "invalid request body: %v", err)
	}
	if err := validateTokenNarrowing(req.Narrowing); err != nil {
		return workspaceStatusErr(http.StatusBadRequest, "invalid_binding", "%v", err)
	}
	if req.ExpiresAt != "" {
		t, err := parseOptionalTime(req.ExpiresAt)
		if err != nil {
			return workspaceStatusErr(http.StatusBadRequest, "invalid_request", "invalid expiresAt: %v", err)
		}
		if !t.After(time.Now().UTC()) {
			return workspaceStatusErr(http.StatusBadRequest, "invalid_request", "expiresAt must be in the future")
		}
	}
	_, rec, err := d.serviceAccountForTokenRoute(r)
	if err != nil {
		return err
	}
	plaintext, prefix := opaqueTokenFormat(serviceTokenPrefix, tokenIDPrefix)
	id := strings.TrimPrefix(prefix, serviceTokenPrefix)
	actor := actorFromContext(r.Context())
	now := nowRFC3339()
	tok := &tokenRecord{
		SchemaVersion: identitySchemaVersion,
		ServiceToken: client.ServiceToken{
			ID:          id,
			Prefix:      prefix,
			PrincipalID: rec.ID,
			Label:       strings.TrimSpace(req.Label),
			Description: strings.TrimSpace(req.Description),
			CreatedAt:   now,
			ExpiresAt:   req.ExpiresAt,
			Narrowing:   req.Narrowing,
		},
		Hash: hashOpaqueToken(plaintext),
	}
	if actor != nil {
		tok.CreatedBy = actor.PrincipalID
	}
	d.identityMu.Lock()
	_, err = d.loadIdentityStateLocked()
	if err == nil {
		err = d.ensureIdentityDirs()
	}
	if err == nil {
		err = d.saveTokenLocked(tok)
	}
	d.identityMu.Unlock()
	if err != nil {
		return err
	}
	d.recordSecurityForRequest(r, securityAuditRecord{
		Event:       "token.created",
		PrincipalID: rec.ID,
		TokenID:     tok.ID,
		Action:      "token.create",
		Decision:    "allow",
		Status:      http.StatusCreated,
	})
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, client.ServiceTokenCreateResult{
		SchemaVersion: client.IdentitySchemaVersion,
		Token:         plaintext,
		ServiceToken:  tok.ServiceToken,
	})
	return nil
}

func (d *daemon) listServiceTokensH(w http.ResponseWriter, r *http.Request) error {
	st, rec, err := d.serviceAccountForTokenRoute(r)
	if err != nil {
		return err
	}
	out := client.ServiceTokenList{SchemaVersion: client.IdentitySchemaVersion, Tokens: []client.ServiceToken{}}
	for _, tok := range st.tokens {
		if tok.PrincipalID == rec.ID {
			out.Tokens = append(out.Tokens, tok.ServiceToken)
		}
	}
	sort.SliceStable(out.Tokens, func(i, j int) bool {
		if out.Tokens[i].CreatedAt != out.Tokens[j].CreatedAt {
			return out.Tokens[i].CreatedAt < out.Tokens[j].CreatedAt
		}
		return out.Tokens[i].ID < out.Tokens[j].ID
	})
	writeJSON(w, out)
	return nil
}

func (d *daemon) findTokenLocked(st *identityState, accountID, tokenID string) (*tokenRecord, error) {
	tok, ok := st.tokens[tokenID]
	if !ok || tok.PrincipalID != accountID {
		return nil, workspaceStatusErr(http.StatusNotFound, "token_not_found", "token %q not found", tokenID)
	}
	return tok, nil
}

func (d *daemon) revokeServiceTokenH(w http.ResponseWriter, r *http.Request) error {
	_, rec, err := d.serviceAccountForTokenRoute(r)
	if err != nil {
		return err
	}
	d.identityMu.Lock()
	st, err := d.loadIdentityStateLocked()
	if err != nil {
		d.identityMu.Unlock()
		return err
	}
	tok, err := d.findTokenLocked(st, rec.ID, r.PathValue("tokenId"))
	if err != nil {
		d.identityMu.Unlock()
		return err
	}
	if tok.RevokedAt == "" {
		tok.RevokedAt = nowRFC3339()
		if err := d.saveTokenLocked(tok); err != nil {
			d.identityMu.Unlock()
			return err
		}
	}
	d.identityMu.Unlock()
	d.recordSecurityForRequest(r, securityAuditRecord{
		Event:       "token.revoked",
		PrincipalID: rec.ID,
		TokenID:     tok.ID,
		Action:      "token.revoke",
		Decision:    "allow",
		Status:      http.StatusOK,
	})
	writeJSON(w, map[string]string{"ok": "true", "tokenId": tok.ID})
	return nil
}

func (d *daemon) rotateServiceTokenH(w http.ResponseWriter, r *http.Request) error {
	var req client.ServiceTokenRequest
	if err := decodeStrictBody(r, &req, 64<<10); err != nil {
		return workspaceStatusErr(http.StatusBadRequest, "invalid_request", "invalid request body: %v", err)
	}
	if req.OverlapSeconds < 0 || req.OverlapSeconds > 30*24*3600 {
		return workspaceStatusErr(http.StatusBadRequest, "invalid_request", "overlapSeconds out of range")
	}
	if err := validateTokenNarrowing(req.Narrowing); err != nil {
		return workspaceStatusErr(http.StatusBadRequest, "invalid_binding", "%v", err)
	}
	_, rec, err := d.serviceAccountForTokenRoute(r)
	if err != nil {
		return err
	}
	d.identityMu.Lock()
	defer d.identityMu.Unlock()
	st, err := d.loadIdentityStateLocked()
	if err != nil {
		return err
	}
	old, err := d.findTokenLocked(st, rec.ID, r.PathValue("tokenId"))
	if err != nil {
		return err
	}
	if old.RevokedAt != "" {
		return workspaceStatusErr(http.StatusConflict, "token_revoked", "token %q is already revoked", old.ID)
	}
	if err := d.ensureIdentityDirs(); err != nil {
		return err
	}
	plaintext, prefix := opaqueTokenFormat(serviceTokenPrefix, tokenIDPrefix)
	newID := strings.TrimPrefix(prefix, serviceTokenPrefix)
	now := time.Now().UTC()
	nowStr := now.Format(time.RFC3339Nano)
	tok := &tokenRecord{
		SchemaVersion: identitySchemaVersion,
		ServiceToken: client.ServiceToken{
			ID:          newID,
			Prefix:      prefix,
			PrincipalID: rec.ID,
			Label:       strings.TrimSpace(req.Label),
			Description: strings.TrimSpace(req.Description),
			CreatedAt:   nowStr,
			ExpiresAt:   req.ExpiresAt,
			RotatedFrom: old.ID,
		},
		Hash: hashOpaqueToken(plaintext),
	}
	if tok.Label == "" {
		tok.Label = old.Label
	}
	if tok.Description == "" {
		tok.Description = old.Description
	}
	if tok.ExpiresAt == "" {
		tok.ExpiresAt = old.ExpiresAt
	} else {
		t, err := parseOptionalTime(tok.ExpiresAt)
		if err != nil {
			return workspaceStatusErr(http.StatusBadRequest, "invalid_request", "invalid expiresAt: %v", err)
		}
		if !t.After(now) {
			return workspaceStatusErr(http.StatusBadRequest, "invalid_request", "expiresAt must be in the future")
		}
	}
	if req.Narrowing != nil {
		tok.Narrowing = req.Narrowing
	} else {
		tok.Narrowing = old.Narrowing
	}
	if actor := actorFromContext(r.Context()); actor != nil {
		tok.CreatedBy = actor.PrincipalID
	}
	old.ReplacedBy = newID
	if req.OverlapSeconds > 0 {
		overlapUntil := now.Add(time.Duration(req.OverlapSeconds) * time.Second)
		oldExpiry, err := parseOptionalTime(old.ExpiresAt)
		if err == nil && !oldExpiry.IsZero() && oldExpiry.Before(overlapUntil) {
			overlapUntil = oldExpiry
		}
		old.ExpiresAt = overlapUntil.Format(time.RFC3339Nano)
	} else {
		if old.RevokedAt == "" {
			old.RevokedAt = nowStr
		}
	}
	if err := d.saveTokenLocked(tok); err != nil {
		return err
	}
	if err := d.saveTokenLocked(old); err != nil {
		return err
	}
	d.recordSecurityForRequest(r, securityAuditRecord{
		Event:       "token.rotated",
		PrincipalID: rec.ID,
		TokenID:     tok.ID,
		Action:      "token.rotate",
		Decision:    "allow",
		Status:      http.StatusCreated,
	})
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, client.ServiceTokenCreateResult{
		SchemaVersion:   client.IdentitySchemaVersion,
		Token:           plaintext,
		ServiceToken:    tok.ServiceToken,
		ReplacedTokenID: old.ID,
	})
	return nil
}

// ---- workspace and instance access bindings ----

func (d *daemon) workspaceExistsForAccess(name string) bool {
	if !validAccessWorkspaceName(name) {
		return false
	}
	if name == client.DefaultWorkspaceName {
		return true
	}
	st, err := loadWorkspaceState(d.workspaceStoreDir())
	if err != nil {
		return false
	}
	_, ok := st.record(name)
	return ok
}

func (d *daemon) getWorkspaceAccessH(w http.ResponseWriter, r *http.Request) error {
	name := r.PathValue("name")
	if !validAccessWorkspaceName(name) {
		return workspaceStatusErr(http.StatusBadRequest, "invalid_workspace_name", "invalid workspace name %q", name)
	}
	if err := d.requirePermission(r, permAccessRead, client.AccessScope{Workspace: name}); err != nil {
		return err
	}
	if !d.workspaceExistsForAccess(name) {
		return workspaceStatusErr(http.StatusNotFound, "workspace_not_found", "workspace %q not found", name)
	}
	access, err := d.loadAccessState()
	if err != nil {
		return err
	}
	out := client.WorkspaceAccess{SchemaVersion: accessSchemaVersion, Version: access.Version,
		Workspace: name, Bindings: []client.AccessBinding{}}
	for _, b := range access.Bindings {
		if b.Scope.Workspace == name {
			out.Bindings = append(out.Bindings, b)
		}
	}
	sortBindings(out.Bindings)
	writeJSON(w, out)
	return nil
}

func (d *daemon) putWorkspaceAccessH(w http.ResponseWriter, r *http.Request) error {
	name := r.PathValue("name")
	if !validAccessWorkspaceName(name) {
		return workspaceStatusErr(http.StatusBadRequest, "invalid_workspace_name", "invalid workspace name %q", name)
	}
	var req client.WorkspaceAccessUpdate
	if err := decodeStrictBody(r, &req, 4<<20); err != nil {
		return workspaceStatusErr(http.StatusBadRequest, "invalid_request", "invalid request body: %v", err)
	}
	if err := d.requirePermission(r, permAccessWrite, client.AccessScope{Workspace: name}); err != nil {
		return err
	}
	if !d.workspaceExistsForAccess(name) {
		return workspaceStatusErr(http.StatusNotFound, "workspace_not_found", "workspace %q not found", name)
	}
	if len(req.Bindings) > maxAccessBindings {
		return workspaceStatusErr(http.StatusBadRequest, "invalid_binding", "too many bindings (max %d)", maxAccessBindings)
	}
	principals, err := d.loadIdentityState()
	if err != nil {
		return err
	}
	actor := actorFromContext(r.Context())
	now := time.Now().UTC()
	nowStr := now.Format(time.RFC3339Nano)

	d.identityMu.Lock()
	defer d.identityMu.Unlock()
	access, err := d.loadAccessState()
	if err != nil {
		return err
	}
	if req.ExpectedVersion != nil && *req.ExpectedVersion != access.Version {
		return workspaceStatusErr(http.StatusConflict, "access_version_conflict",
			"access state version is %d, expected %d", access.Version, *req.ExpectedVersion)
	}
	existingByKey := map[string]client.AccessBinding{}
	hadOwner := false
	for _, b := range access.Bindings {
		if b.Scope.Workspace != name {
			continue
		}
		if b.Role == client.RoleOwner {
			hadOwner = true
		}
		key := bindingKey(b.PrincipalID, b.Role, b.Scope, b.ExpiresAt)
		existingByKey[key] = b
	}
	next := make([]client.AccessBinding, 0, len(req.Bindings))
	seen := map[string]bool{}
	hasOwner := false
	for _, in := range req.Bindings {
		scope := normalizeAccessScope(in.Scope)
		if scope.Environment == "" && scope.Workspace == "" {
			scope.Workspace = name
		}
		b := client.AccessBinding{
			ID:          strings.TrimSpace(in.ID),
			PrincipalID: strings.TrimSpace(in.PrincipalID),
			Role:        strings.TrimSpace(in.Role),
			Scope:       scope,
			ExpiresAt:   strings.TrimSpace(in.ExpiresAt),
		}
		if err := validateWorkspaceBinding(b, name); err != nil {
			return workspaceStatusErr(http.StatusBadRequest, "invalid_binding", "%v", err)
		}
		p, ok := principals.principals[b.PrincipalID]
		if !ok {
			return workspaceStatusErr(http.StatusBadRequest, "invalid_binding", "principal %q not found", b.PrincipalID)
		}
		if p.Status != client.PrincipalStatusActive {
			return workspaceStatusErr(http.StatusBadRequest, "invalid_binding", "principal %q is disabled", b.PrincipalID)
		}
		key := bindingKey(b.PrincipalID, b.Role, b.Scope, b.ExpiresAt)
		if seen[key] {
			continue
		}
		seen[key] = true
		if existing, ok := existingByKey[key]; ok && b.ID == "" {
			b.ID = existing.ID
		}
		if existing, ok := existingByKey[key]; ok && b.ExpiresAt == existing.ExpiresAt {
			b.CreatedAt = existing.CreatedAt
			b.CreatedBy = existing.CreatedBy
		}
		if b.ID == "" {
			b.ID = identityID(bindingIDPrefix)
		}
		if b.CreatedAt == "" {
			b.CreatedAt = nowStr
		}
		if b.CreatedBy == "" && actor != nil {
			b.CreatedBy = actor.PrincipalID
		}
		if b.Role == client.RoleOwner {
			hasOwner = true
		}
		next = append(next, b)
	}
	if name != client.DefaultWorkspaceName && hadOwner && !hasOwner {
		return workspaceStatusErr(http.StatusConflict, "last_owner_protected",
			"workspace %q must keep at least one owner binding", name)
	}
	filtered := make([]client.AccessBinding, 0, len(access.Bindings))
	for _, b := range access.Bindings {
		if b.Scope.Workspace != name {
			filtered = append(filtered, b)
		}
	}
	filtered = append(filtered, next...)
	sortBindings(filtered)
	access.Bindings = filtered
	access.Version++
	if err := d.saveAccessStateLocked(access); err != nil {
		return err
	}
	d.recordSecurityForRequest(r, securityAuditRecord{
		Event:     "access.binding.changed",
		Action:    "access.write",
		Workspace: name,
		Decision:  "allow",
		Reason:    "workspace_access_replaced",
		Status:    http.StatusOK,
	})
	out := client.WorkspaceAccess{SchemaVersion: accessSchemaVersion, Version: access.Version,
		Workspace: name, Bindings: append([]client.AccessBinding(nil), next...)}
	sortBindings(out.Bindings)
	writeJSON(w, out)
	return nil
}

func bindingKey(principalID, role string, scope client.AccessScope, expiresAt string) string {
	return principalID + "\x00" + role + "\x00" + scope.Workspace + "\x00" + scope.Environment + "\x00" + scope.Project + "\x00" + expiresAt
}

func (d *daemon) getInstanceAccessH(w http.ResponseWriter, r *http.Request) error {
	if err := d.requireIdentityAdmin(r); err != nil {
		return err
	}
	access, err := d.loadAccessState()
	if err != nil {
		return err
	}
	out := client.InstanceAccess{SchemaVersion: accessSchemaVersion, Version: access.Version,
		Bindings: append([]client.InstanceBinding(nil), access.InstanceBindings...)}
	sortInstanceBindings(out.Bindings)
	writeJSON(w, out)
	return nil
}

func (d *daemon) addInstanceBindingH(w http.ResponseWriter, r *http.Request) error {
	var req client.InstanceAccessGrant
	if err := decodeStrictBody(r, &req, 64<<10); err != nil {
		return workspaceStatusErr(http.StatusBadRequest, "invalid_request", "invalid request body: %v", err)
	}
	if err := d.requireIdentityAdmin(r); err != nil {
		return err
	}
	principals, err := d.loadIdentityState()
	if err != nil {
		return err
	}
	b := client.InstanceBinding{
		ID:          identityID(bindingIDPrefix),
		PrincipalID: strings.TrimSpace(req.PrincipalID),
		Role:        strings.TrimSpace(req.Role),
		ExpiresAt:   strings.TrimSpace(req.ExpiresAt),
	}
	if err := validateInstanceBinding(b); err != nil {
		return workspaceStatusErr(http.StatusBadRequest, "invalid_binding", "%v", err)
	}
	p, ok := principals.principals[b.PrincipalID]
	if !ok {
		return workspaceStatusErr(http.StatusBadRequest, "invalid_binding", "principal %q not found", b.PrincipalID)
	}
	if p.Status != client.PrincipalStatusActive {
		return workspaceStatusErr(http.StatusBadRequest, "invalid_binding", "principal %q is disabled", b.PrincipalID)
	}
	nowStr := nowRFC3339()
	b.CreatedAt = nowStr
	if actor := actorFromContext(r.Context()); actor != nil {
		b.CreatedBy = actor.PrincipalID
	}
	d.identityMu.Lock()
	access, err := d.loadAccessState()
	if err != nil {
		d.identityMu.Unlock()
		return err
	}
	access.InstanceBindings = append(access.InstanceBindings, b)
	access.Version++
	if err := d.saveAccessStateLocked(access); err != nil {
		d.identityMu.Unlock()
		return err
	}
	d.identityMu.Unlock()
	d.recordSecurityForRequest(r, securityAuditRecord{
		Event:       "access.binding.changed",
		PrincipalID: b.PrincipalID,
		Action:      "instance.access.grant",
		Decision:    "allow",
		Status:      http.StatusCreated,
	})
	writeJSON(w, b)
	return nil
}

func (d *daemon) deleteInstanceBindingH(w http.ResponseWriter, r *http.Request) error {
	if err := d.requireIdentityAdmin(r); err != nil {
		return err
	}
	id := r.PathValue("id")
	d.identityMu.Lock()
	defer d.identityMu.Unlock()
	access, err := d.loadAccessState()
	if err != nil {
		return err
	}
	idx := -1
	for i, b := range access.InstanceBindings {
		if b.ID == id {
			idx = i
			break
		}
	}
	if idx < 0 {
		return workspaceStatusErr(http.StatusNotFound, "binding_not_found", "instance binding %q not found", id)
	}
	removed := access.InstanceBindings[idx]
	next := make([]client.InstanceBinding, 0, len(access.InstanceBindings)-1)
	next = append(next, access.InstanceBindings[:idx]...)
	next = append(next, access.InstanceBindings[idx+1:]...)
	access.InstanceBindings = next
	principals, err := d.loadIdentityState()
	if err != nil {
		return err
	}
	if removed.Role == client.RoleInstanceAdmin {
		if d.activeInstanceAdmins(access, principals) < 1 {
			return workspaceStatusErr(http.StatusConflict, "last_admin_protected", "cannot remove the last active instance-admin binding")
		}
	}
	access.Version++
	if err := d.saveAccessStateLocked(access); err != nil {
		return err
	}
	d.recordSecurityForRequest(r, securityAuditRecord{
		Event:       "access.binding.changed",
		PrincipalID: removed.PrincipalID,
		Action:      "instance.access.revoke",
		Decision:    "allow",
		Status:      http.StatusOK,
	})
	writeJSON(w, map[string]string{"ok": "true"})
	return nil
}
