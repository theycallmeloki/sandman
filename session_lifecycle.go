package main

// Session lifecycle, cookie issuance, CSRF/origin enforcement, rotation,
// listing, and logout/revocation (ADR 0016 bounded slice).
//
// Sessions are opaque server-side records held only in memory. Bearer
// session tokens (ssn_...) are returned once from POST /api/v1/auth/sessions;
// browser cookie sessions are issued by the OIDC callback. Cookie sessions
// require a per-session CSRF token and same-origin checks on every unsafe
// method; Bearer clients are not cookie-authenticated and remain exempt.

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"sandman/client"
)

func sessionInfoFromEntry(entry *localSessionEntry, currentID string) client.SessionInfo {
	return client.SessionInfo{
		ID:            entry.ID,
		PrincipalID:   entry.PrincipalID,
		AuthMethod:    entry.AuthMethod,
		ProviderID:    entry.ProviderID,
		Cookie:        entry.Cookie,
		CreatedAt:     entry.CreatedAt.UTC().Format(time.RFC3339Nano),
		LastSeenAt:    entry.LastSeenAt.UTC().Format(time.RFC3339Nano),
		ExpiresAt:     entry.ExpiresAt.UTC().Format(time.RFC3339Nano),
		IdleExpiresAt: entry.IdleExpiresAt.UTC().Format(time.RFC3339Nano),
		RotatedFrom:   entry.RotatedFrom,
		Version:       entry.Version,
		Current:       currentID != "" && entry.ID == currentID,
	}
}

func (d *daemon) sessionInfoList(actor *requestActor, filterPrincipal string, admin bool) []client.SessionInfo {
	now := time.Now().UTC()
	d.sessionsMu.Lock()
	d.pruneExpiredSessionsLocked(now)
	entries := make([]localSessionEntry, 0, len(d.sessions))
	for _, entry := range d.sessions {
		if !entry.ExpiresAt.After(now) || !entry.IdleExpiresAt.After(now) {
			continue
		}
		if filterPrincipal != "" && entry.PrincipalID != filterPrincipal {
			continue
		}
		if filterPrincipal == "" && !admin {
			if actor == nil || entry.PrincipalID != actor.PrincipalID {
				continue
			}
		}
		entries = append(entries, *entry)
	}
	d.sessionsMu.Unlock()
	out := make([]client.SessionInfo, 0, len(entries))
	currentID := ""
	if actor != nil {
		currentID = actor.SessionID
	}
	for i := range entries {
		out = append(out, sessionInfoFromEntry(&entries[i], currentID))
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].CreatedAt != out[j].CreatedAt {
			return out[i].CreatedAt < out[j].CreatedAt
		}
		return out[i].ID < out[j].ID
	})
	return out
}

func newSessionSecretToken(sessionID string) string {
	secret := make([]byte, 32)
	if _, err := rand.Read(secret); err != nil {
		panic("sandman: random source failed")
	}
	return sessionTokenPrefix + sessionID + "_" + hex.EncodeToString(secret)
}

// ---- cookie and CSRF helpers ----

func requestIsLoopback(r *http.Request) bool {
	host := r.Host
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.Trim(host, "[]")
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func (d *daemon) requestIsSecure(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	if d.trustedTLSProxy && strings.EqualFold(strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")), "https") {
		return true
	}
	return false
}

func (d *daemon) cookieNameForRequest(r *http.Request) string {
	if d.requestIsSecure(r) {
		return cookieNameSecure
	}
	return cookieNamePlain
}

func (d *daemon) setSessionCookie(w http.ResponseWriter, r *http.Request, plaintext string, expires time.Time) error {
	secure := d.requestIsSecure(r)
	if !secure && !requestIsLoopback(r) {
		return workspaceStatusErr(http.StatusBadRequest, "session_cookie_requires_tls",
			"cookie sessions require HTTPS (or loopback for local development)")
	}
	name := cookieNamePlain
	if secure {
		name = cookieNameSecure
	}
	maxAge := int(time.Until(expires).Seconds())
	if maxAge < 1 {
		maxAge = 1
	}
	c := &http.Cookie{
		Name:     name,
		Value:    plaintext,
		Path:     "/",
		HttpOnly: true,
		Secure:   secure,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   maxAge,
		Expires:  expires.UTC(),
	}
	http.SetCookie(w, c)
	w.Header().Add("Cache-Control", "no-store")
	return nil
}

func (d *daemon) clearSessionCookies(w http.ResponseWriter, r *http.Request) {
	secure := d.requestIsSecure(r)
	for _, name := range []string{cookieNamePlain, cookieNameSecure} {
		c := &http.Cookie{
			Name:     name,
			Value:    "",
			Path:     "/",
			HttpOnly: true,
			Secure:   secure || name == cookieNameSecure,
			SameSite: http.SameSiteLaxMode,
			MaxAge:   -1,
			Expires:  time.Unix(1, 0).UTC(),
		}
		http.SetCookie(w, c)
	}
}

// cookieSessionValue returns the single cookie session value, rejecting
// requests that present both cookie names.
func cookieSessionValue(r *http.Request) (value string, found bool, conflict bool) {
	var values []string
	for _, name := range []string{cookieNameSecure, cookieNamePlain} {
		if c, err := r.Cookie(name); err == nil && c.Value != "" {
			values = append(values, c.Value)
		}
	}
	if len(values) == 0 {
		return "", false, false
	}
	if len(values) > 1 {
		return "", true, true
	}
	return values[0], true, false
}

// cookieOriginReason validates same-origin for cookie-authenticated unsafe
// methods using Origin/Host or Sec-Fetch-Site: same-origin. Missing or
// cross-site indicators fail closed; Origin: null is rejected.
func cookieOriginReason(r *http.Request) string {
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin != "" {
		if strings.EqualFold(origin, "null") {
			return "origin_null"
		}
		u, err := url.Parse(origin)
		if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil {
			return "origin_invalid"
		}
		if !strings.EqualFold(u.Host, r.Host) {
			return "origin_mismatch"
		}
		return ""
	}
	site := strings.TrimSpace(r.Header.Get("Sec-Fetch-Site"))
	if site != "" {
		if strings.EqualFold(site, "same-origin") {
			return ""
		}
		return "cross_site"
	}
	return "missing_origin"
}

func (d *daemon) rejectCookieRequest(w http.ResponseWriter, r *http.Request, info *requestAuditInfo, actor *requestActor, event, reason, action string) {
	if info != nil {
		info.Decision = "deny"
		info.Reason = reason
		info.Action = action
	}
	rec := securityAuditRecord{
		Event:      event,
		Decision:   "deny",
		Reason:     reason,
		Action:     action,
		Status:     http.StatusForbidden,
		Method:     r.Method,
		Path:       requestPathNoQuery(r),
		SourceIP:   requestSourceIP(r),
		ActorKind:  "operator",
		AuthMethod: "cookie",
	}
	if actor != nil {
		rec.PrincipalID = actor.PrincipalID
		rec.ActorKind = actor.Kind
		rec.AuthMethod = actor.AuthMethod
		rec.ProviderID = actor.ProviderID
	}
	d.recordSecurity(rec)
	w.Header().Add("Cache-Control", "no-store")
	writeErrCode(w, http.StatusForbidden, "forbidden", "forbidden")
}

func sessionCSRFHashMatches(entry *localSessionEntry, provided string) bool {
	if entry == nil || entry.CSRFHash == "" || provided == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(hashOpaqueToken(provided)), []byte(entry.CSRFHash)) == 1
}

// ---- session lifecycle handlers ----

func (d *daemon) listSessionsH(w http.ResponseWriter, r *http.Request) error {
	actor := actorFromContext(r.Context())
	if actor == nil || actor.Kind != client.PrincipalKindOperator {
		return workspaceStatusErr(http.StatusUnauthorized, "unauthorized", "unauthorized")
	}
	admin := d.allowedForRequest(r, permIdentityAdmin, client.AccessScope{})
	filter := strings.TrimSpace(r.URL.Query().Get("principalId"))
	if filter != "" && filter != actor.PrincipalID && !admin {
		return workspaceStatusErr(http.StatusForbidden, "forbidden", "forbidden")
	}
	if filter == "" && !admin {
		filter = actor.PrincipalID
	}
	out := client.SessionList{
		SchemaVersion: client.IdentitySchemaVersion,
		Sessions:      d.sessionInfoList(actor, filter, admin),
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, out)
	return nil
}

func (d *daemon) rotateSessionH(w http.ResponseWriter, r *http.Request) error {
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		return workspaceStatusErr(http.StatusBadRequest, "invalid_request", "session id is required")
	}
	actor := actorFromContext(r.Context())
	if actor == nil {
		return workspaceStatusErr(http.StatusUnauthorized, "unauthorized", "unauthorized")
	}
	admin := d.allowedForRequest(r, permIdentityAdmin, client.AccessScope{})
	now := time.Now().UTC()
	d.sessionsMu.Lock()
	entry, found := d.sessions[id]
	if found && (!entry.ExpiresAt.After(now) || !entry.IdleExpiresAt.After(now)) {
		delete(d.sessions, id)
		entry, found = nil, false
	}
	if !found {
		d.sessionsMu.Unlock()
		return workspaceStatusErr(http.StatusNotFound, "session_not_found", "session %q not found", id)
	}
	if entry.PrincipalID != actor.PrincipalID && !admin {
		d.sessionsMu.Unlock()
		return workspaceStatusErr(http.StatusForbidden, "forbidden", "forbidden")
	}
	principalID := entry.PrincipalID
	cookie := entry.Cookie
	d.sessionsMu.Unlock()
	p, err := d.principalByID(principalID)
	if err != nil {
		return err
	}
	if p.Status != client.PrincipalStatusActive {
		d.revokeSessionsForPrincipal(principalID)
		return workspaceStatusErr(http.StatusNotFound, "session_not_found", "session %q not found", id)
	}
	newToken := newSessionSecretToken(id)
	var newCSRF string
	d.sessionsMu.Lock()
	entry, found = d.sessions[id]
	if !found {
		d.sessionsMu.Unlock()
		return workspaceStatusErr(http.StatusNotFound, "session_not_found", "session %q not found", id)
	}
	entry.Hash = hashOpaqueToken(newToken)
	entry.Version++
	entry.RotatedFrom = entry.ID
	if entry.Cookie {
		newCSRF = newSessionCSRFToken()
		entry.CSRFToken = newCSRF
		entry.CSRFHash = hashOpaqueToken(newCSRF)
	}
	entryCopy := *entry
	d.sessionsMu.Unlock()
	if cookie && actor.SessionID == id {
		if err := d.setSessionCookie(w, r, newToken, entryCopy.ExpiresAt); err != nil {
			return err
		}
	}
	if cookie && actor.SessionID != id {
		// Admin rotation of another principal's cookie invalidates the old
		// browser credential; the new secret is not delivered to the admin
		// and the owner must authenticate again.
		d.revokeSession(id)
	}
	out := client.RotateSessionResult{
		SchemaVersion: client.IdentitySchemaVersion,
		SessionInfo:   sessionInfoFromEntry(&entryCopy, actor.SessionID),
	}
	if !cookie {
		out.Token = newToken
	}
	d.recordSecurityForRequest(r, securityAuditRecord{
		Event:       "session.rotated",
		PrincipalID: principalID,
		Action:      "session.rotate",
		Decision:    "allow",
		Status:      http.StatusOK,
	})
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, out)
	return nil
}

func (d *daemon) logoutAllH(w http.ResponseWriter, r *http.Request) error {
	actor := actorFromContext(r.Context())
	if actor == nil {
		return workspaceStatusErr(http.StatusUnauthorized, "unauthorized", "unauthorized")
	}
	if actor.LegacyCompat {
		return workspaceStatusErr(http.StatusBadRequest, "session_unavailable", "the legacy Basic compatibility principal does not use local sessions")
	}
	d.revokeSessionsForPrincipal(actor.PrincipalID)
	d.clearSessionCookies(w, r)
	d.recordSecurityForRequest(r, securityAuditRecord{
		Event:       "session.revoked",
		PrincipalID: actor.PrincipalID,
		Action:      "session.revoke_all",
		Decision:    "allow",
		Reason:      "logout_all",
		Status:      http.StatusOK,
	})
	d.recordSecurityForRequest(r, securityAuditRecord{
		Event:       "auth.logout",
		PrincipalID: actor.PrincipalID,
		Action:      "logout_all",
		Decision:    "allow",
		Status:      http.StatusOK,
	})
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, map[string]string{"ok": "true"})
	return nil
}

func (d *daemon) logoutH(w http.ResponseWriter, r *http.Request) error {
	actor := actorFromContext(r.Context())
	if actor == nil {
		return workspaceStatusErr(http.StatusUnauthorized, "unauthorized", "unauthorized")
	}
	if actor.SessionID != "" {
		d.revokeSession(actor.SessionID)
	}
	d.clearSessionCookies(w, r)
	d.recordSecurityForRequest(r, securityAuditRecord{
		Event:       "auth.logout",
		PrincipalID: actor.PrincipalID,
		Action:      "logout",
		Decision:    "allow",
		Status:      http.StatusOK,
	})
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, map[string]string{"ok": "true"})
	return nil
}

// browserLogoutH revokes the local session authoritatively and, when the
// provider configures an allowed RP-initiated end-session endpoint, redirects
// the browser there after local teardown.
func (d *daemon) browserLogoutH(w http.ResponseWriter, r *http.Request) error {
	actor := actorFromContext(r.Context())
	if actor != nil && actor.SessionID != "" {
		d.revokeSession(actor.SessionID)
	}
	d.clearSessionCookies(w, r)
	d.recordSecurityForRequest(r, securityAuditRecord{
		Event:       "auth.logout",
		PrincipalID: actorPrincipalID(actor),
		Action:      "logout",
		Decision:    "allow",
		Status:      http.StatusOK,
	})
	w.Header().Set("Cache-Control", "no-store")
	if actor != nil && actor.ProviderID != "" {
		principals, err := d.loadIdentityState()
		if err == nil {
			if prov, ok := principals.providers[actor.ProviderID]; ok && prov.Enabled && prov.EndSessionEndpoint != "" && prov.PostLogoutRedirectURI != "" {
				if endpoint, ok := d.validatedLoopbackOrHTTPS(prov.EndSessionEndpoint); ok {
					q := url.Values{}
					q.Set("client_id", prov.ClientID)
					q.Set("post_logout_redirect_uri", prov.PostLogoutRedirectURI)
					target := endpoint
					if strings.Contains(target, "?") {
						target += "&" + q.Encode()
					} else {
						target += "?" + q.Encode()
					}
					http.Redirect(w, r, target, http.StatusFound)
					return nil
				}
			}
		}
	}
	writeJSON(w, map[string]string{"ok": "true"})
	return nil
}

func actorPrincipalID(actor *requestActor) string {
	if actor == nil {
		return ""
	}
	return actor.PrincipalID
}

func (d *daemon) csrfH(w http.ResponseWriter, r *http.Request) error {
	actor := actorFromContext(r.Context())
	if actor == nil {
		return workspaceStatusErr(http.StatusUnauthorized, "unauthorized", "unauthorized")
	}
	if actor.AuthMethod != "cookie" || actor.SessionID == "" {
		return workspaceStatusErr(http.StatusBadRequest, "session_cookie_required", "CSRF tokens are only issued for cookie sessions")
	}
	d.sessionsMu.Lock()
	entry, ok := d.sessions[actor.SessionID]
	var token string
	var sessionID string
	if ok && entry.Cookie && entry.CSRFToken != "" {
		token = entry.CSRFToken
		sessionID = entry.ID
	}
	d.sessionsMu.Unlock()
	if token == "" {
		return workspaceStatusErr(http.StatusUnauthorized, "unauthorized", "unauthorized")
	}
	d.recordSecurityForRequest(r, securityAuditRecord{
		Event:       "auth.csrf.issued",
		PrincipalID: actor.PrincipalID,
		Action:      "csrf.issue",
		Decision:    "allow",
		Status:      http.StatusOK,
	})
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, client.CSRFResponse{
		SchemaVersion: client.IdentitySchemaVersion,
		CSRFHeader:    csrfHeaderName,
		CSRFToken:     token,
		SessionID:     sessionID,
	})
	return nil
}

func (d *daemon) revokePrincipalSessionsH(w http.ResponseWriter, r *http.Request) error {
	st, err := d.loadIdentityState()
	if err != nil {
		return err
	}
	rec, err := d.principalByIDLocked(st, r.PathValue("id"))
	if err != nil {
		return err
	}
	if rec.Kind == client.PrincipalKindService {
		if err := d.requireServiceAccountPerm(r, rec, permSvcAcctWrite); err != nil {
			return err
		}
	} else if err := d.requireIdentityAdmin(r); err != nil {
		return err
	}
	d.revokeSessionsForPrincipal(rec.ID)
	d.recordSecurityForRequest(r, securityAuditRecord{
		Event:       "session.revoked",
		PrincipalID: rec.ID,
		Action:      "session.revoke",
		Decision:    "allow",
		Reason:      "admin_revoke",
		Status:      http.StatusOK,
	})
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, map[string]string{"ok": "true"})
	return nil
}

func (d *daemon) principalByID(id string) (*principalRecord, error) {
	st, err := d.loadIdentityState()
	if err != nil {
		return nil, err
	}
	rec, ok := st.principals[id]
	if !ok {
		return nil, workspaceStatusErr(http.StatusNotFound, "principal_not_found", "principal %q not found", id)
	}
	return rec, nil
}
