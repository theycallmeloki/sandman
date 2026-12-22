package main

// User lifecycle (invite, suspend/restore, tombstone delete), OIDC identity
// link records, and one-time invitation redemption (ADR 0016 bounded slice).
//
// Invite secrets and identity-link subjects are durable identity metadata;
// only invite-secret hashes are stored and plaintext is returned once with
// no-store. Deleted principals remain as tombstones for audit attribution;
// role bindings are removed and OIDC links are tombstoned so JIT login can
// never silently resurrect a deleted identity.

import (
	"crypto/subtle"
	"net/http"
	"sort"
	"strings"
	"time"

	"sandman/client"
)

type providerRecord struct {
	SchemaVersion int `json:"schemaVersion"`
	client.OIDCProvider
}

type inviteRecord struct {
	SchemaVersion int `json:"schemaVersion"`
	client.Invite
	Hash string `json:"hash"`
}

type linkRecord struct {
	SchemaVersion int `json:"schemaVersion"`
	client.IdentityLink
}

func (d *daemon) applyPrincipalStatus(w http.ResponseWriter, r *http.Request, active bool, event, reason string) error {
	st, err := d.loadIdentityState()
	if err != nil {
		return err
	}
	rec, err := d.principalByIDLocked(st, r.PathValue("id"))
	if err != nil {
		return err
	}
	if err := d.requireServiceAccountPerm(r, rec, permSvcAcctWrite); err != nil {
		if rec.Kind == client.PrincipalKindOperator || rec.OwnerWorkspace == "" {
			if err := d.requireIdentityAdmin(r); err != nil {
				return err
			}
		} else {
			return err
		}
	}
	actor := actorFromContext(r.Context())
	if !active && actor != nil && actor.PrincipalID == rec.ID {
		return workspaceStatusErr(http.StatusForbidden, "self_suspension_forbidden", "suspend/disable of the acting principal is not allowed")
	}
	if rec.LifecycleState == client.LifecycleStateDeleted && !active {
		return workspaceStatusErr(http.StatusConflict, "principal_deleted", "principal %q is deleted", rec.ID)
	}
	d.identityMu.Lock()
	defer d.identityMu.Unlock()
	st, err = d.loadIdentityStateLocked()
	if err != nil {
		return err
	}
	rec, err = d.principalByIDLocked(st, r.PathValue("id"))
	if err != nil {
		return err
	}
	now := nowRFC3339()
	if !active {
		if err := d.checkLastAdminAfterDisableLocked(st, rec.ID); err != nil {
			return err
		}
		rec.Status = client.PrincipalStatusDisabled
		rec.LifecycleState = client.LifecycleStateSuspended
		rec.DisabledReason = truncateBounded(reason, 200)
		rec.SuspendedAt = now
		if actor != nil {
			rec.SuspendedBy = actor.PrincipalID
		}
		rec.UpdatedAt = now
		if err := d.savePrincipalLocked(rec); err != nil {
			return err
		}
		for _, tok := range st.tokens {
			if tok.PrincipalID != rec.ID || tok.RevokedAt != "" {
				continue
			}
			tok.RevokedAt = now
			if err := d.saveTokenLocked(tok); err != nil {
				return err
			}
		}
		// Revoke pending invites targeting this principal's local name or
		// linked OIDC identities.
		subjects := map[string]bool{}
		for _, link := range st.links {
			if link.PrincipalID == rec.ID && link.UnlinkedAt == "" {
				subjects[link.ProviderID+"\x00"+link.Issuer+"\x00"+link.Subject] = true
			}
		}
		for _, inv := range st.invites {
			if inv.RevokedAt != "" || inv.RedeemedAt != "" {
				continue
			}
			target := inv.TargetKind == client.InviteTargetLocal && inv.TargetUsername == rec.Name
			if inv.TargetKind == client.InviteTargetOIDC && subjects[inv.ProviderID+"\x00"+inv.Issuer+"\x00"+inv.Subject] {
				target = true
			}
			if target {
				inv.RevokedAt = now
				if err := d.saveInviteLocked(inv); err != nil {
					return err
				}
			}
		}
	} else {
		rec.Status = client.PrincipalStatusActive
		rec.LifecycleState = client.LifecycleStateActive
		rec.DisabledReason = ""
		rec.SuspendedAt = ""
		rec.SuspendedBy = ""
		rec.UpdatedAt = now
		if rec.DeletedAt != "" {
			// Explicit admin restore of a tombstoned principal also clears
			// link tombstones; automatic JIT still cannot resurrect it.
			rec.DeletedAt = ""
			rec.DeletedBy = ""
			for _, link := range st.links {
				if link.PrincipalID == rec.ID && (link.TombstonedAt != "" || link.UnlinkedAt != "") {
					link.TombstonedAt = ""
					link.UnlinkedAt = ""
					if err := d.saveLinkLocked(link); err != nil {
						return err
					}
				}
			}
		}
		if err := d.savePrincipalLocked(rec); err != nil {
			return err
		}
	}
	if !active {
		d.revokeSessionsForPrincipal(rec.ID)
	}
	if event == "" {
		if active {
			event = "principal.enabled"
		} else {
			event = "principal.disabled"
		}
	}
	d.recordSecurityForRequest(r, securityAuditRecord{
		Event:       event,
		PrincipalID: rec.ID,
		Action:      event,
		Decision:    "allow",
		Status:      http.StatusOK,
	})
	writeJSON(w, principalView(rec))
	return nil
}

func truncateBounded(s string, max int) string {
	s = strings.TrimSpace(s)
	if len(s) <= max {
		return s
	}
	return s[:max]
}

func (d *daemon) suspendPrincipalH(w http.ResponseWriter, r *http.Request) error {
	var req client.PrincipalLifecycleRequest
	if err := decodeStrictBody(r, &req, 16<<10); err != nil {
		return workspaceStatusErr(http.StatusBadRequest, "invalid_request", "invalid request body: %v", err)
	}
	return d.applyPrincipalStatus(w, r, false, "principal.suspended", req.Reason)
}

func (d *daemon) restorePrincipalH(w http.ResponseWriter, r *http.Request) error {
	return d.applyPrincipalStatus(w, r, true, "principal.restored", "")
}

func (d *daemon) deletePrincipalH(w http.ResponseWriter, r *http.Request) error {
	st, err := d.loadIdentityState()
	if err != nil {
		return err
	}
	rec, err := d.principalByIDLocked(st, r.PathValue("id"))
	if err != nil {
		return err
	}
	if err := d.requireServiceAccountPerm(r, rec, permSvcAcctWrite); err != nil {
		if rec.Kind == client.PrincipalKindOperator || rec.OwnerWorkspace == "" {
			if err := d.requireIdentityAdmin(r); err != nil {
				return err
			}
		} else {
			return err
		}
	}
	actor := actorFromContext(r.Context())
	if rec.LifecycleState == client.LifecycleStateDeleted {
		writeJSON(w, principalView(rec))
		return nil
	}
	d.identityMu.Lock()
	defer d.identityMu.Unlock()
	st, err = d.loadIdentityStateLocked()
	if err != nil {
		return err
	}
	rec, err = d.principalByIDLocked(st, r.PathValue("id"))
	if err != nil {
		return err
	}
	if rec.LifecycleState == client.LifecycleStateDeleted {
		writeJSON(w, principalView(rec))
		return nil
	}
	if err := d.checkLastAdminAfterDisableLocked(st, rec.ID); err != nil {
		return err
	}
	access, err := d.loadAccessState()
	if err != nil {
		return err
	}
	if err := d.checkLastWorkspaceOwnerLocked(access, st, rec.ID); err != nil {
		return err
	}
	now := nowRFC3339()
	rec.Status = client.PrincipalStatusDisabled
	rec.LifecycleState = client.LifecycleStateDeleted
	rec.DeletedAt = now
	if actor != nil {
		rec.DeletedBy = actor.PrincipalID
	}
	rec.UpdatedAt = now
	if err := d.savePrincipalLocked(rec); err != nil {
		return err
	}
	for _, tok := range st.tokens {
		if tok.PrincipalID != rec.ID || tok.RevokedAt != "" {
			continue
		}
		tok.RevokedAt = now
		if err := d.saveTokenLocked(tok); err != nil {
			return err
		}
	}
	for _, link := range st.links {
		if link.PrincipalID != rec.ID {
			continue
		}
		if link.TombstonedAt == "" {
			link.TombstonedAt = now
		}
		if link.UnlinkedAt == "" {
			link.UnlinkedAt = now
		}
		if err := d.saveLinkLocked(link); err != nil {
			return err
		}
	}
	for _, inv := range st.invites {
		if inv.RevokedAt != "" || inv.RedeemedAt != "" {
			continue
		}
		if inv.TargetKind == client.InviteTargetLocal && inv.TargetUsername == rec.Name {
			inv.RevokedAt = now
			if err := d.saveInviteLocked(inv); err != nil {
				return err
			}
		}
	}
	removedBindings := 0
	keptWS := make([]client.AccessBinding, 0, len(access.Bindings))
	for _, b := range access.Bindings {
		if b.PrincipalID == rec.ID {
			removedBindings++
			continue
		}
		keptWS = append(keptWS, b)
	}
	keptInst := make([]client.InstanceBinding, 0, len(access.InstanceBindings))
	for _, b := range access.InstanceBindings {
		if b.PrincipalID == rec.ID {
			removedBindings++
			continue
		}
		keptInst = append(keptInst, b)
	}
	if removedBindings > 0 {
		access.Bindings = keptWS
		access.InstanceBindings = keptInst
		access.Version++
		if err := d.saveAccessStateLocked(access); err != nil {
			return err
		}
	}
	d.revokeSessionsForPrincipal(rec.ID)
	if actor != nil && actor.SessionID != "" && actor.PrincipalID == rec.ID {
		d.clearSessionCookies(w, r)
	}
	d.recordSecurityForRequest(r, securityAuditRecord{
		Event:       "principal.deleted",
		PrincipalID: rec.ID,
		Action:      "principal.delete",
		Decision:    "allow",
		Status:      http.StatusOK,
	})
	if removedBindings > 0 {
		d.recordSecurityForRequest(r, securityAuditRecord{
			Event:       "access.binding.changed",
			PrincipalID: rec.ID,
			Action:      "principal.delete.bindings_removed",
			Decision:    "allow",
			Status:      http.StatusOK,
		})
	}
	writeJSON(w, principalView(rec))
	return nil
}

func (d *daemon) checkLastWorkspaceOwnerLocked(access *client.AccessState, st *identityState, deletingID string) error {
	now := time.Now().UTC()
	targetWorkspaces := map[string]bool{}
	for _, b := range access.Bindings {
		if b.PrincipalID == deletingID && b.Role == client.RoleOwner && !expired(b.ExpiresAt, now) && b.Scope.Workspace != "" && b.Scope.Workspace != client.DefaultWorkspaceName {
			targetWorkspaces[b.Scope.Workspace] = true
		}
	}
	for ws := range targetWorkspaces {
		remaining := false
		for _, b := range access.Bindings {
			if b.Role != client.RoleOwner || b.Scope.Workspace != ws || expired(b.ExpiresAt, now) || b.PrincipalID == deletingID {
				continue
			}
			p, ok := st.principals[b.PrincipalID]
			if ok && p.Status == client.PrincipalStatusActive && p.LifecycleState != client.LifecycleStateDeleted {
				remaining = true
				break
			}
		}
		if !remaining {
			return workspaceStatusErr(http.StatusConflict, "last_owner_protected",
				"workspace %q must keep at least one active owner", ws)
		}
	}
	return nil
}

// ---- OIDC identity links ----

func (d *daemon) listPrincipalIdentitiesH(w http.ResponseWriter, r *http.Request) error {
	if !d.oidcModeAvailable(w, r) {
		return workspaceStatusErr(http.StatusNotFound, "not_found", "not found")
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
		if err := d.requireServiceAccountPerm(r, rec, permSvcAcctRead); err != nil {
			if rec.Kind == client.PrincipalKindOperator || rec.OwnerWorkspace == "" {
				if err := d.requireIdentityAdmin(r); err != nil {
					return err
				}
			} else {
				return err
			}
		}
	}
	out := client.IdentityLinkList{SchemaVersion: client.IdentitySchemaVersion, Links: []client.IdentityLink{}}
	for _, link := range st.links {
		if link.PrincipalID == rec.ID {
			out.Links = append(out.Links, link.IdentityLink)
		}
	}
	sort.SliceStable(out.Links, func(i, j int) bool { return out.Links[i].ID < out.Links[j].ID })
	writeJSON(w, out)
	return nil
}

func (d *daemon) unlinkPrincipalIdentityH(w http.ResponseWriter, r *http.Request) error {
	if !d.oidcModeAvailable(w, r) {
		return workspaceStatusErr(http.StatusNotFound, "not_found", "not found")
	}
	principalID := r.PathValue("id")
	linkID := r.PathValue("linkId")
	if err := d.requireIdentityAdmin(r); err != nil {
		return err
	}
	d.identityMu.Lock()
	defer d.identityMu.Unlock()
	st, err := d.loadIdentityStateLocked()
	if err != nil {
		return err
	}
	if _, err := d.principalByIDLocked(st, principalID); err != nil {
		return err
	}
	link, ok := st.links[linkID]
	if !ok || link.PrincipalID != principalID {
		return workspaceStatusErr(http.StatusNotFound, "identity_link_not_found", "identity link %q not found", linkID)
	}
	now := nowRFC3339()
	if link.UnlinkedAt == "" {
		link.UnlinkedAt = now
	}
	if link.TombstonedAt == "" {
		link.TombstonedAt = now
	}
	if err := d.saveLinkLocked(link); err != nil {
		return err
	}
	d.revokeSessionsForLink(principalID, link.ID, link.ProviderID)
	d.recordSecurityForRequest(r, securityAuditRecord{
		Event:       "identity.unlinked",
		PrincipalID: principalID,
		ProviderID:  link.ProviderID,
		Action:      "identity.unlink",
		Decision:    "allow",
		Status:      http.StatusOK,
	})
	writeJSON(w, map[string]string{"ok": "true"})
	return nil
}

func (d *daemon) revokeSessionsForLink(principalID, linkID, providerID string) {
	d.sessionsMu.Lock()
	for sid, entry := range d.sessions {
		if entry.PrincipalID != principalID {
			continue
		}
		if (linkID != "" && entry.LinkID == linkID) || (providerID != "" && entry.ProviderID == providerID) {
			delete(d.sessions, sid)
		}
	}
	d.sessionsMu.Unlock()
}

func (d *daemon) revokeSessionsForProvider(providerID string) {
	if providerID == "" {
		return
	}
	d.sessionsMu.Lock()
	for sid, entry := range d.sessions {
		if entry.ProviderID == providerID {
			delete(d.sessions, sid)
		}
	}
	d.sessionsMu.Unlock()
}

// ---- invitations ----

func (d *daemon) createInviteH(w http.ResponseWriter, r *http.Request) error {
	if !d.oidcModeAvailable(w, r) {
		return workspaceStatusErr(http.StatusNotFound, "not_found", "not found")
	}
	if err := d.requireIdentityAdmin(r); err != nil {
		return err
	}
	var req client.InviteCreateRequest
	if err := decodeStrictBody(r, &req, 32<<10); err != nil {
		return workspaceStatusErr(http.StatusBadRequest, "invalid_request", "invalid request body: %v", err)
	}
	kind := strings.TrimSpace(req.TargetKind)
	if kind == "" {
		kind = client.InviteTargetLocal
	}
	now := time.Now().UTC()
	expiresAt := now.Add(defaultInviteTTL)
	if strings.TrimSpace(req.ExpiresAt) != "" {
		t, err := parseOptionalTime(req.ExpiresAt)
		if err != nil {
			return workspaceStatusErr(http.StatusBadRequest, "invalid_request", "invalid expiresAt: %v", err)
		}
		if !t.After(now) || t.After(now.Add(maxInviteTTL)) {
			return workspaceStatusErr(http.StatusBadRequest, "invalid_request", "invite expiresAt must be in the future and within 7 days")
		}
		expiresAt = t
	}
	inv := client.Invite{
		ID:         identityID(inviteIDPrefix),
		TargetKind: kind,
		CreatedAt:  now.Format(time.RFC3339Nano),
		ExpiresAt:  expiresAt.Format(time.RFC3339Nano),
	}
	if actor := actorFromContext(r.Context()); actor != nil {
		inv.CreatedBy = actor.PrincipalID
	}
	inv.ID = strings.TrimPrefix(inv.ID, inviteTokenPrefix)
	secret := inviteTokenPrefix + inv.ID + "_" + randomSecretHex()
	switch kind {
	case client.InviteTargetLocal:
		inv.TargetUsername = strings.TrimSpace(req.TargetUsername)
		if !validPrincipalName(inv.TargetUsername) {
			return workspaceStatusErr(http.StatusBadRequest, "invalid_invite", "local invites require a valid targetUsername")
		}
	case client.InviteTargetOIDC:
		providers, err := d.loadIdentityState()
		if err != nil {
			return err
		}
		inv.ProviderID = strings.TrimSpace(req.ProviderID)
		prov, ok := providers.providers[inv.ProviderID]
		if !ok {
			return workspaceStatusErr(http.StatusBadRequest, "invalid_invite", "provider %q not found", inv.ProviderID)
		}
		inv.Subject = strings.TrimSpace(req.Subject)
		if inv.Subject == "" || len(inv.Subject) > maxClaimValueLen {
			return workspaceStatusErr(http.StatusBadRequest, "invalid_invite", "OIDC invites require a bounded non-empty subject")
		}
		inv.Issuer = strings.TrimSpace(req.Issuer)
		if inv.Issuer == "" {
			inv.Issuer = prov.IssuerURL
		}
		if inv.Issuer != prov.IssuerURL {
			return workspaceStatusErr(http.StatusBadRequest, "invalid_invite", "issuer must match the provider issuer")
		}
	default:
		return workspaceStatusErr(http.StatusBadRequest, "invalid_invite", "targetKind must be local or oidc")
	}
	rec := &inviteRecord{SchemaVersion: identitySchemaVersion, Invite: inv, Hash: hashOpaqueToken(secret)}
	d.identityMu.Lock()
	st, err := d.loadIdentityStateLocked()
	if err == nil {
		if kind == client.InviteTargetLocal {
			if existing := findPrincipalByName(st, inv.TargetUsername); existing != nil {
				err = workspaceStatusErr(http.StatusConflict, "principal_exists", "principal name %q already exists", inv.TargetUsername)
			}
		}
	}
	if err == nil {
		err = d.ensureIdentityDirs()
	}
	if err == nil {
		err = d.saveInviteLocked(rec)
	}
	d.identityMu.Unlock()
	if err != nil {
		return err
	}
	d.recordSecurityForRequest(r, securityAuditRecord{
		Event:      "invite.created",
		ProviderID: inv.ProviderID,
		Action:     "invite.create",
		Decision:   "allow",
		Status:     http.StatusCreated,
	})
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, client.InviteCreateResult{
		SchemaVersion: client.IdentitySchemaVersion,
		Secret:        secret,
		Invite:        inv,
	})
	return nil
}

func randomSecretHex() string {
	token := newSessionCSRFToken()
	return token
}

func (d *daemon) listInvitesH(w http.ResponseWriter, r *http.Request) error {
	if !d.oidcModeAvailable(w, r) {
		return workspaceStatusErr(http.StatusNotFound, "not_found", "not found")
	}
	if err := d.requireIdentityAdmin(r); err != nil {
		return err
	}
	st, err := d.loadIdentityState()
	if err != nil {
		return err
	}
	out := client.InviteList{SchemaVersion: client.IdentitySchemaVersion, Invites: []client.Invite{}}
	for _, inv := range st.invites {
		out.Invites = append(out.Invites, inv.Invite)
	}
	sort.SliceStable(out.Invites, func(i, j int) bool {
		if out.Invites[i].CreatedAt != out.Invites[j].CreatedAt {
			return out.Invites[i].CreatedAt < out.Invites[j].CreatedAt
		}
		return out.Invites[i].ID < out.Invites[j].ID
	})
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, out)
	return nil
}

func (d *daemon) revokeInviteH(w http.ResponseWriter, r *http.Request) error {
	if !d.oidcModeAvailable(w, r) {
		return workspaceStatusErr(http.StatusNotFound, "not_found", "not found")
	}
	if err := d.requireIdentityAdmin(r); err != nil {
		return err
	}
	id := r.PathValue("id")
	d.identityMu.Lock()
	st, err := d.loadIdentityStateLocked()
	if err != nil {
		d.identityMu.Unlock()
		return err
	}
	inv, ok := st.invites[id]
	if !ok {
		d.identityMu.Unlock()
		return workspaceStatusErr(http.StatusNotFound, "invite_not_found", "invite %q not found", id)
	}
	if inv.RevokedAt == "" {
		inv.RevokedAt = nowRFC3339()
		err = d.saveInviteLocked(inv)
	}
	d.identityMu.Unlock()
	if err != nil {
		return err
	}
	d.recordSecurityForRequest(r, securityAuditRecord{
		Event:      "invite.revoked",
		ProviderID: inv.ProviderID,
		Action:     "invite.revoke",
		Decision:   "allow",
		Status:     http.StatusOK,
	})
	writeJSON(w, map[string]string{"ok": "true"})
	return nil
}

func (d *daemon) redeemInviteH(w http.ResponseWriter, r *http.Request) error {
	if d.auth.effectiveMode() != client.AuthModeRBAC {
		return workspaceStatusErr(http.StatusNotFound, "not_found", "not found")
	}
	if !d.allowInviteRedeem(r) {
		return workspaceStatusErr(http.StatusTooManyRequests, "rate_limited", "too many invite redemption attempts")
	}
	var req client.InviteRedeemRequest
	if err := decodeStrictBody(r, &req, 16<<10); err != nil {
		return workspaceStatusErr(http.StatusBadRequest, "invalid_request", "invalid request body: %v", err)
	}
	id := r.PathValue("id")
	now := time.Now().UTC()
	d.identityMu.Lock()
	st, err := d.loadIdentityStateLocked()
	if err != nil {
		d.identityMu.Unlock()
		return err
	}
	inv, ok := st.invites[id]
	valid := ok && inv.RevokedAt == "" && inv.RedeemedAt == "" && !expired(inv.ExpiresAt, now) &&
		subtle.ConstantTimeCompare([]byte(hashOpaqueToken(req.Secret)), []byte(inv.Hash)) == 1
	if !valid {
		d.identityMu.Unlock()
		d.recordSecurityForRequest(r, securityAuditRecord{
			Event:    "invite.redeemed",
			Action:   "invite.redeem",
			Decision: "deny",
			Reason:   "invite_invalid",
			Status:   http.StatusNotFound,
		})
		return workspaceStatusErr(http.StatusNotFound, "invite_not_found", "invite not found")
	}
	if inv.TargetKind != client.InviteTargetLocal {
		d.identityMu.Unlock()
		return workspaceStatusErr(http.StatusBadRequest, "invite_requires_oidc_login", "this invite is redeemed through OIDC login")
	}
	if findPrincipalByName(st, inv.TargetUsername) != nil {
		d.identityMu.Unlock()
		return workspaceStatusErr(http.StatusConflict, "principal_exists", "principal name %q already exists", inv.TargetUsername)
	}
	hash, err := hashPassword(req.Password)
	if err != nil {
		d.identityMu.Unlock()
		return workspaceStatusErr(http.StatusBadRequest, "invalid_principal", "%v", err)
	}
	stamp := now.Format(time.RFC3339Nano)
	rec := &principalRecord{SchemaVersion: identitySchemaVersion}
	rec.ID = identityID(principalIDPrefix)
	rec.Kind = client.PrincipalKindOperator
	rec.Name = inv.TargetUsername
	rec.Status = client.PrincipalStatusActive
	rec.LifecycleState = client.LifecycleStateActive
	rec.InvitedAt = inv.CreatedAt
	rec.InviteID = inv.ID
	rec.CreatedAt = stamp
	rec.UpdatedAt = stamp
	rec.CreatedBy = inv.CreatedBy
	rec.PasswordHash = hash
	rec.PasswordUpdatedAt = stamp
	if err := d.savePrincipalLocked(rec); err != nil {
		d.identityMu.Unlock()
		return err
	}
	inv.RedeemedAt = stamp
	inv.RedeemedBy = rec.ID
	if err := d.saveInviteLocked(inv); err != nil {
		d.identityMu.Unlock()
		return err
	}
	d.identityMu.Unlock()
	d.recordSecurityForRequest(r, securityAuditRecord{
		Event:       "invite.redeemed",
		PrincipalID: rec.ID,
		Action:      "invite.redeem",
		Decision:    "allow",
		Status:      http.StatusCreated,
	})
	d.recordSecurityForRequest(r, securityAuditRecord{
		Event:       "principal.created",
		PrincipalID: rec.ID,
		Action:      "principal.create",
		Decision:    "allow",
		Reason:      "invite_redeem",
		Status:      http.StatusCreated,
	})
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, client.InviteRedeemResult{
		SchemaVersion: client.IdentitySchemaVersion,
		Principal:     principalView(rec),
	})
	return nil
}
