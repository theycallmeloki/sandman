package main

// OIDC provider configuration API and strict non-secret validation
// (ADR 0016 bounded slice). Provider records live under
// identity/providers/<id>.json; client secrets are referenced by name in
// the existing write-only secret store and never copied into identity
// state, backups, API responses, or audit.

import (
	"errors"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"sandman/client"
	"sandman/internal/store"
)

func validProviderID(id string) bool {
	if id == "" || len(id) > 64 {
		return false
	}
	for _, r := range id {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '-', r == '_', r == '.':
		default:
			return false
		}
	}
	return id[0] != '.' && id[0] != '-' && id[0] != '_'
}

func urlHostIsLoopback(host string) bool {
	h := host
	if hh, _, err := net.SplitHostPort(host); err == nil {
		h = hh
	}
	h = strings.Trim(h, "[]")
	if strings.EqualFold(h, "localhost") {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

func validateEndpointURL(raw string, issuerLoopback bool) (string, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > 2048 || strings.ContainsAny(raw, " \t\r\n*") {
		return "", false
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil || u.Fragment != "" {
		return "", false
	}
	switch u.Scheme {
	case "https":
	case "http":
		if !issuerLoopback || !urlHostIsLoopback(u.Host) {
			return "", false
		}
	default:
		return "", false
	}
	return strings.TrimRight(raw, "/"), true
}

func validateIssuerURL(raw string) (string, bool, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", false, errors.New("issuerUrl is required")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", false, errors.New("issuerUrl must be an absolute HTTPS URL without query or fragment")
	}
	loopback := urlHostIsLoopback(u.Host)
	if u.Scheme == "https" {
		return strings.TrimRight(raw, "/"), false, nil
	}
	if u.Scheme == "http" && loopback {
		return strings.TrimRight(raw, "/"), true, nil
	}
	return "", false, errors.New("issuerUrl must use HTTPS (HTTP is only allowed for loopback test providers)")
}

func validOIDCScope(scope string) bool {
	if scope == "" || len(scope) > 64 {
		return false
	}
	for _, r := range scope {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9',
			r == '.', r == '_', r == '-', r == ':', r == '/':
		default:
			return false
		}
	}
	return true
}

func normalizeProvider(p client.OIDCProvider) (client.OIDCProvider, error) {
	p.ID = strings.TrimSpace(p.ID)
	p.Name = strings.TrimSpace(p.Name)
	p.IssuerURL = strings.TrimSpace(p.IssuerURL)
	p.ClientID = strings.TrimSpace(p.ClientID)
	p.ClientSecretRef = strings.TrimSpace(p.ClientSecretRef)
	p.ProvisioningMode = strings.TrimSpace(p.ProvisioningMode)
	if p.ProvisioningMode == "" {
		p.ProvisioningMode = client.ProvisioningInviteOnly
	}
	if p.ID == "" {
		p.ID = identityID(providerIDPrefix)
	}
	if !validProviderID(p.ID) {
		return p, errors.New("invalid provider id")
	}
	if p.Name == "" {
		p.Name = p.ID
	}
	if len(p.Name) > 128 {
		return p, errors.New("provider name is too long")
	}
	switch p.ProvisioningMode {
	case client.ProvisioningInviteOnly, client.ProvisioningJITDomain, client.ProvisioningJITGroup, client.ProvisioningDisabled:
	default:
		return p, errors.New("provisioningMode must be invite-only, jit-domain, jit-group, or disabled")
	}
	issuer, loopback, err := validateIssuerURL(p.IssuerURL)
	if err != nil {
		return p, err
	}
	p.IssuerURL = issuer
	if p.ClientID == "" || len(p.ClientID) > 256 || strings.ContainsAny(p.ClientID, " \t\r\n") {
		return p, errors.New("clientId is required")
	}
	if p.ClientSecretRef != "" && !store.ValidName(p.ClientSecretRef) {
		return p, errors.New("clientSecretRef must be a valid secret-store name")
	}
	if len(p.RedirectURIs) == 0 || len(p.RedirectURIs) > 16 {
		return p, errors.New("redirectUris must contain between 1 and 16 exact callback URLs")
	}
	seenRedirect := map[string]bool{}
	redirectURIs := make([]string, 0, len(p.RedirectURIs))
	for _, raw := range p.RedirectURIs {
		raw = strings.TrimSpace(raw)
		if raw == "" || len(raw) > 2048 || strings.Contains(raw, "*") {
			return p, errors.New("redirectUris entries must be exact URLs (no wildcards)")
		}
		u, err := url.Parse(raw)
		if err != nil || u.Host == "" || u.User != nil || u.Fragment != "" || u.RawQuery != "" {
			return p, errors.New("redirectUris entries must be absolute callback URLs")
		}
		if u.Scheme != "https" && !(u.Scheme == "http" && urlHostIsLoopback(u.Host)) {
			return p, errors.New("redirectUris must use HTTPS (HTTP is only allowed on loopback)")
		}
		if u.Path != "/auth/callback" {
			return p, errors.New("redirectUris path must be /auth/callback")
		}
		if seenRedirect[raw] {
			continue
		}
		seenRedirect[raw] = true
		redirectURIs = append(redirectURIs, raw)
	}
	p.RedirectURIs = redirectURIs
	if len(p.Scopes) == 0 {
		p.Scopes = []string{"openid"}
	}
	if len(p.Scopes) > 20 {
		return p, errors.New("too many scopes")
	}
	hasOpenID := false
	scopes := make([]string, 0, len(p.Scopes))
	seenScope := map[string]bool{}
	for _, sc := range p.Scopes {
		sc = strings.TrimSpace(sc)
		if !validOIDCScope(sc) {
			return p, errors.New("invalid scope entry")
		}
		if sc == "openid" {
			hasOpenID = true
		}
		if !seenScope[sc] {
			seenScope[sc] = true
			scopes = append(scopes, sc)
		}
	}
	if !hasOpenID {
		return p, errors.New("scopes must include openid")
	}
	p.Scopes = scopes
	if len(p.Algorithms) == 0 {
		p.Algorithms = []string{"RS256", "ES256"}
	}
	if len(p.Algorithms) > 4 {
		return p, errors.New("too many algorithms")
	}
	algs := make([]string, 0, len(p.Algorithms))
	seenAlg := map[string]bool{}
	for _, alg := range p.Algorithms {
		alg = strings.TrimSpace(alg)
		if alg != "RS256" && alg != "ES256" {
			return p, errors.New("algorithms must be an asymmetric allowlist subset of RS256, ES256")
		}
		if !seenAlg[alg] {
			seenAlg[alg] = true
			algs = append(algs, alg)
		}
	}
	p.Algorithms = algs
	if p.ClockSkewSeconds == 0 {
		p.ClockSkewSeconds = 120
	}
	if p.ClockSkewSeconds < 0 || p.ClockSkewSeconds > 300 {
		return p, errors.New("clockSkewSeconds must be between 0 and 300")
	}
	if p.DiscoveryTTLSeconds == 0 {
		p.DiscoveryTTLSeconds = 300
	}
	if p.DiscoveryTTLSeconds < 1 || p.DiscoveryTTLSeconds > 3600 {
		return p, errors.New("discoveryTtlSeconds must be between 1 and 3600")
	}
	if p.JWKSCacheTTLSeconds == 0 {
		p.JWKSCacheTTLSeconds = 300
	}
	if p.JWKSCacheTTLSeconds < 1 || p.JWKSCacheTTLSeconds > 3600 {
		return p, errors.New("jwksCacheTtlSeconds must be between 1 and 3600")
	}
	p.GroupClaim = strings.TrimSpace(p.GroupClaim)
	if p.GroupClaim != "" && (len(p.GroupClaim) > 128 || strings.ContainsAny(p.GroupClaim, " \t\r\n")) {
		return p, errors.New("invalid groupClaim name")
	}
	if len(p.GroupMappings) > 64 {
		return p, errors.New("too many groupMappings")
	}
	if len(p.GroupMappings) > 0 && p.GroupClaim == "" {
		p.GroupClaim = "groups"
	}
	seenMapping := map[string]bool{}
	mappings := make([]client.GroupMapping, 0, len(p.GroupMappings))
	for _, m := range p.GroupMappings {
		m.Group = strings.TrimSpace(m.Group)
		m.Role = strings.TrimSpace(m.Role)
		m.Scope = normalizeAccessScope(m.Scope)
		if m.Group == "" || len(m.Group) > 128 {
			return p, errors.New("groupMappings require a bounded non-empty group")
		}
		if err := validateGroupMapping(m); err != nil {
			return p, err
		}
		key := m.Group + "\x00" + m.Role + "\x00" + m.Scope.Workspace + "\x00" + m.Scope.Environment + "\x00" + m.Scope.Project + "\x00" + boolKey(m.Instance)
		if seenMapping[key] {
			continue
		}
		seenMapping[key] = true
		mappings = append(mappings, m)
	}
	p.GroupMappings = mappings
	domains := make([]string, 0, len(p.AllowedEmailDomains))
	seenDomain := map[string]bool{}
	for _, d := range p.AllowedEmailDomains {
		d = strings.ToLower(strings.TrimSpace(strings.TrimPrefix(d, "@")))
		if d == "" || len(d) > 253 || strings.ContainsAny(d, " \t\r\n@/") || strings.Contains(d, "..") || strings.HasPrefix(d, ".") || strings.HasSuffix(d, ".") {
			return p, errors.New("allowedEmailDomains contains an invalid domain")
		}
		if !seenDomain[d] {
			seenDomain[d] = true
			domains = append(domains, d)
		}
	}
	p.AllowedEmailDomains = domains
	if p.EndSessionEndpoint != "" {
		ep, ok := validateEndpointURL(p.EndSessionEndpoint, loopback)
		if !ok {
			return p, errors.New("endSessionEndpoint must be an HTTPS URL (loopback HTTP allowed for tests)")
		}
		p.EndSessionEndpoint = ep
	}
	p.PostLogoutRedirectURI = strings.TrimSpace(p.PostLogoutRedirectURI)
	if p.PostLogoutRedirectURI != "" {
		if !seenRedirect[p.PostLogoutRedirectURI] {
			return p, errors.New("postLogoutRedirectUri must be one of redirectUris")
		}
	}
	if p.Enabled {
		if p.ProvisioningMode == client.ProvisioningDisabled {
			return p, errors.New("enabled provider cannot use provisioningMode disabled")
		}
		if p.ProvisioningMode == client.ProvisioningJITDomain && len(p.AllowedEmailDomains) == 0 {
			return p, errors.New("jit-domain provisioning requires allowedEmailDomains")
		}
		if p.ProvisioningMode == client.ProvisioningJITGroup && len(p.GroupMappings) == 0 {
			return p, errors.New("jit-group provisioning requires groupMappings")
		}
	}
	return p, nil
}

func boolKey(b bool) string {
	if b {
		return "1"
	}
	return "0"
}

func validateGroupMapping(m client.GroupMapping) error {
	if m.Instance || m.Role == client.RoleInstanceAdmin || m.Role == client.RoleInstanceAuditor {
		if !m.Instance || !isInstanceRole(m.Role) {
			return errors.New("instance group mappings require instance=true and an instance role")
		}
		if m.Scope.Workspace != "" || m.Scope.Environment != "" || m.Scope.Project != "" {
			return errors.New("instance group mappings must have an empty scope")
		}
		return nil
	}
	if !isWorkspaceRole(m.Role) {
		return errors.New("group mapping role is not a built-in role")
	}
	b := client.AccessBinding{PrincipalID: "mapping", Role: m.Role, Scope: m.Scope}
	if err := validateWorkspaceBinding(b, ""); err != nil {
		return err
	}
	return nil
}

func (d *daemon) oidcModeAvailable(w http.ResponseWriter, r *http.Request) bool {
	if d.auth.effectiveMode() != client.AuthModeRBAC {
		return false
	}
	return true
}

func providerView(rec *providerRecord) client.OIDCProvider {
	return rec.OIDCProvider
}

func (d *daemon) listProvidersH(w http.ResponseWriter, r *http.Request) error {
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
	out := client.OIDCProviderList{SchemaVersion: client.IdentitySchemaVersion, Providers: []client.OIDCProvider{}}
	for _, rec := range st.providers {
		out.Providers = append(out.Providers, providerView(rec))
	}
	sort.SliceStable(out.Providers, func(i, j int) bool { return out.Providers[i].ID < out.Providers[j].ID })
	writeJSON(w, out)
	return nil
}

func (d *daemon) inspectProviderH(w http.ResponseWriter, r *http.Request) error {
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
	rec, ok := st.providers[r.PathValue("id")]
	if !ok {
		return workspaceStatusErr(http.StatusNotFound, "provider_not_found", "provider %q not found", r.PathValue("id"))
	}
	writeJSON(w, providerView(rec))
	return nil
}

func (d *daemon) createProviderH(w http.ResponseWriter, r *http.Request) error {
	if !d.oidcModeAvailable(w, r) {
		return workspaceStatusErr(http.StatusNotFound, "not_found", "not found")
	}
	if err := d.requireIdentityAdmin(r); err != nil {
		return err
	}
	var in client.OIDCProvider
	if err := decodeStrictBody(r, &in, 128<<10); err != nil {
		return workspaceStatusErr(http.StatusBadRequest, "invalid_request", "invalid request body: %v", err)
	}
	in.ID = strings.TrimSpace(in.ID)
	if in.ID != "" && !validProviderID(in.ID) {
		return workspaceStatusErr(http.StatusBadRequest, "invalid_provider", "invalid provider id")
	}
	p, err := normalizeProvider(in)
	if err != nil {
		return workspaceStatusErr(http.StatusBadRequest, "invalid_provider", "%v", err)
	}
	now := nowRFC3339()
	p.CreatedAt = now
	p.UpdatedAt = now
	if actor := actorFromContext(r.Context()); actor != nil {
		p.CreatedBy = actor.PrincipalID
		p.UpdatedBy = actor.PrincipalID
	}
	d.identityMu.Lock()
	st, err := d.loadIdentityStateLocked()
	if err == nil {
		if _, exists := st.providers[p.ID]; exists {
			err = workspaceStatusErr(http.StatusConflict, "provider_exists", "provider %q already exists", p.ID)
		}
	}
	if err == nil {
		err = d.ensureIdentityDirs()
	}
	if err == nil {
		rec := &providerRecord{SchemaVersion: identitySchemaVersion, OIDCProvider: p}
		err = d.saveProviderLocked(rec)
	}
	d.identityMu.Unlock()
	if err != nil {
		return err
	}
	d.recordSecurityForRequest(r, securityAuditRecord{
		Event:      "oidc.provider.changed",
		ProviderID: p.ID,
		Action:     "provider.create",
		Decision:   "allow",
		Status:     http.StatusCreated,
	})
	writeJSON(w, p)
	return nil
}

func (d *daemon) updateProviderH(w http.ResponseWriter, r *http.Request) error {
	if !d.oidcModeAvailable(w, r) {
		return workspaceStatusErr(http.StatusNotFound, "not_found", "not found")
	}
	if err := d.requireIdentityAdmin(r); err != nil {
		return err
	}
	id := r.PathValue("id")
	var in client.OIDCProvider
	if err := decodeStrictBody(r, &in, 128<<10); err != nil {
		return workspaceStatusErr(http.StatusBadRequest, "invalid_request", "invalid request body: %v", err)
	}
	if strings.TrimSpace(in.ID) != "" && strings.TrimSpace(in.ID) != id {
		return workspaceStatusErr(http.StatusBadRequest, "invalid_provider", "provider id does not match the route")
	}
	in.ID = id
	p, err := normalizeProvider(in)
	if err != nil {
		return workspaceStatusErr(http.StatusBadRequest, "invalid_provider", "%v", err)
	}
	d.identityMu.Lock()
	st, err := d.loadIdentityStateLocked()
	if err != nil {
		d.identityMu.Unlock()
		return err
	}
	old, ok := st.providers[id]
	if !ok {
		d.identityMu.Unlock()
		return workspaceStatusErr(http.StatusNotFound, "provider_not_found", "provider %q not found", id)
	}
	revokeSessions := !p.Enabled || old.IssuerURL != p.IssuerURL || old.ClientID != p.ClientID || strings.Join(old.RedirectURIs, "\x00") != strings.Join(p.RedirectURIs, "\x00")
	now := nowRFC3339()
	p.CreatedAt = old.CreatedAt
	p.CreatedBy = old.CreatedBy
	p.UpdatedAt = now
	if actor := actorFromContext(r.Context()); actor != nil {
		p.UpdatedBy = actor.PrincipalID
	}
	rec := &providerRecord{SchemaVersion: identitySchemaVersion, OIDCProvider: p}
	if err := d.saveProviderLocked(rec); err != nil {
		d.identityMu.Unlock()
		return err
	}
	managedRemoved := 0
	if !p.Enabled {
		access, err := d.loadAccessState()
		if err != nil {
			d.identityMu.Unlock()
			return err
		}
		changed, removed := removeManagedBindings(access, id)
		if changed {
			access.Version++
			if err := d.saveAccessStateLocked(access); err != nil {
				d.identityMu.Unlock()
				return err
			}
			managedRemoved = removed
		}
	}
	d.identityMu.Unlock()
	d.invalidateOIDCCaches(id)
	if revokeSessions {
		d.revokeSessionsForProvider(id)
	}
	d.recordSecurityForRequest(r, securityAuditRecord{
		Event:      "oidc.provider.changed",
		ProviderID: id,
		Action:     "provider.update",
		Decision:   "allow",
		Status:     http.StatusOK,
	})
	if managedRemoved > 0 {
		d.recordSecurityForRequest(r, securityAuditRecord{
			Event:      "access.binding.changed",
			ProviderID: id,
			Action:     "provider.disable.managed_bindings_removed",
			Decision:   "allow",
			Status:     http.StatusOK,
		})
	}
	writeJSON(w, p)
	return nil
}

func (d *daemon) deleteProviderH(w http.ResponseWriter, r *http.Request) error {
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
	if _, ok := st.providers[id]; !ok {
		d.identityMu.Unlock()
		return workspaceStatusErr(http.StatusNotFound, "provider_not_found", "provider %q not found", id)
	}
	now := nowRFC3339()
	for _, link := range st.links {
		if link.ProviderID != id {
			continue
		}
		if link.UnlinkedAt == "" {
			link.UnlinkedAt = now
		}
		if link.TombstonedAt == "" {
			link.TombstonedAt = now
		}
		if err := d.saveLinkLocked(link); err != nil {
			d.identityMu.Unlock()
			return err
		}
	}
	if err := os.Remove(filepath.Join(d.identityProvidersDir(), id+".json")); err != nil && !os.IsNotExist(err) {
		d.identityMu.Unlock()
		return err
	}
	access, err := d.loadAccessState()
	if err != nil {
		d.identityMu.Unlock()
		return err
	}
	changed, removed := removeManagedBindings(access, id)
	if changed {
		access.Version++
		if err := d.saveAccessStateLocked(access); err != nil {
			d.identityMu.Unlock()
			return err
		}
	}
	d.identityMu.Unlock()
	d.invalidateOIDCCaches(id)
	d.revokeSessionsForProvider(id)
	d.recordSecurityForRequest(r, securityAuditRecord{
		Event:      "oidc.provider.changed",
		ProviderID: id,
		Action:     "provider.delete",
		Decision:   "allow",
		Status:     http.StatusOK,
	})
	if removed > 0 {
		d.recordSecurityForRequest(r, securityAuditRecord{
			Event:      "access.binding.changed",
			ProviderID: id,
			Action:     "provider.delete.managed_bindings_removed",
			Decision:   "allow",
			Status:     http.StatusOK,
		})
	}
	writeJSON(w, map[string]string{"ok": "true"})
	return nil
}

func managedBindingPrefix(providerID string) string {
	return "provider:" + providerID + ":group:"
}

// removeManagedBindings removes all group-managed bindings for providerID
// from access in place and reports whether anything changed plus the count.
func removeManagedBindings(access *client.AccessState, providerID string) (bool, int) {
	prefix := managedBindingPrefix(providerID)
	removed := 0
	keptWS := make([]client.AccessBinding, 0, len(access.Bindings))
	for _, b := range access.Bindings {
		if strings.HasPrefix(b.ManagedBy, prefix) {
			removed++
			continue
		}
		keptWS = append(keptWS, b)
	}
	keptInst := make([]client.InstanceBinding, 0, len(access.InstanceBindings))
	for _, b := range access.InstanceBindings {
		if strings.HasPrefix(b.ManagedBy, prefix) {
			removed++
			continue
		}
		keptInst = append(keptInst, b)
	}
	if removed > 0 {
		access.Bindings = keptWS
		access.InstanceBindings = keptInst
	}
	return removed > 0, removed
}
