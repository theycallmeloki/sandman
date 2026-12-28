package main

// OIDC authorization-code + PKCE integration (ADR 0016 bounded slice).
//
// Discovery/JWKS are fetched over HTTPS (loopback HTTP is explicitly
// allowed for deterministic in-process test providers), cached with bounded
// TTLs, and fail closed for new logins on outage. ID tokens are validated
// with an asymmetric algorithm allowlist (RS256/ES256), exact issuer,
// audience/azp, nonce/state, exp/nbf/iat with bounded clock skew, and a
// single-use PKCE login transaction. Identity is (issuer, subject); email
// and group claims never merge accounts. IdP tokens are never persisted,
// audited, or logged.

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"strings"
	"time"

	"sandman/client"
)

const oidcLoginTxTTL = 5 * time.Minute

type oidcLoginTx struct {
	ProviderID  string
	State       string
	Nonce       string
	Verifier    string
	Challenge   string
	RedirectURI string
	ReturnTo    string
	CreatedAt   time.Time
}

type oidcDiscovery struct {
	Issuer                string
	AuthorizationEndpoint string
	TokenEndpoint         string
	JWKSURI               string
	EndSessionEndpoint    string
}

type oidcDiscoveryCache struct {
	Doc       oidcDiscovery
	ExpiresAt time.Time
}

type oidcJWKSCache struct {
	Keys          map[string]crypto.PublicKey
	ExpiresAt     time.Time
	LastUnknownAt time.Time
	JWKSURI       string
}

type oidcRateWindow struct {
	Start time.Time
	Count int
}

type oidcAuthError struct {
	reason string
}

func (e *oidcAuthError) Error() string { return "oidc authentication failed" }

func oidcReason(err error, fallback string) string {
	var ae *oidcAuthError
	if errors.As(err, &ae) && ae.reason != "" {
		return ae.reason
	}
	return fallback
}

func (d *daemon) oidcHTTP() *http.Client {
	d.oidcMu.Lock()
	defer d.oidcMu.Unlock()
	if d.oidcClient == nil {
		d.oidcClient = &http.Client{
			Timeout: 10 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		}
	}
	return d.oidcClient
}

func (d *daemon) invalidateOIDCCaches(providerID string) {
	d.oidcMu.Lock()
	delete(d.oidcDiscovery, providerID)
	delete(d.oidcJWKS, providerID)
	d.oidcMu.Unlock()
}

func (d *daemon) allowOIDCRate(r *http.Request, bucket string, limit int, window time.Duration) bool {
	key := bucket + ":" + requestSourceIP(r)
	now := time.Now().UTC()
	d.oidcMu.Lock()
	defer d.oidcMu.Unlock()
	if d.oidcRate == nil {
		d.oidcRate = map[string]*oidcRateWindow{}
	}
	if len(d.oidcRate) > 4096 {
		for k, win := range d.oidcRate {
			if now.Sub(win.Start) >= window {
				delete(d.oidcRate, k)
			}
		}
		if len(d.oidcRate) > 4096 {
			d.oidcRate = map[string]*oidcRateWindow{}
		}
	}
	win, ok := d.oidcRate[key]
	if !ok || now.Sub(win.Start) >= window {
		d.oidcRate[key] = &oidcRateWindow{Start: now, Count: 1}
		return limit >= 1
	}
	if win.Count >= limit {
		return false
	}
	win.Count++
	return true
}

func (d *daemon) allowInviteRedeem(r *http.Request) bool {
	return d.allowOIDCRate(r, "invite-redeem", 20, time.Minute)
}

func validatedLoopbackOrHTTPS(raw string) (string, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > 2048 {
		return "", false
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil || u.Fragment != "" {
		return "", false
	}
	if u.Scheme == "https" || (u.Scheme == "http" && urlHostIsLoopback(u.Host)) {
		return raw, true
	}
	return "", false
}

func (d *daemon) validatedLoopbackOrHTTPS(raw string) (string, bool) {
	return validatedLoopbackOrHTTPS(raw)
}

func (d *daemon) oidcJSONRequest(ctx context.Context, method, endpoint string, form url.Values) (map[string]any, error) {
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, body)
	if err != nil {
		return nil, err
	}
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	req.Header.Set("Accept", "application/json")
	resp, err := d.oidcHTTP().Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("status %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > 1<<20 {
		return nil, errors.New("response too large")
	}
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.UseNumber()
	var out map[string]any
	if err := dec.Decode(&out); err != nil {
		return nil, err
	}
	return out, nil
}

func (d *daemon) recordOIDCAudit(providerID, event, reason string) {
	d.recordSecurity(securityAuditRecord{
		Event:      event,
		ProviderID: providerID,
		Decision:   "deny",
		Reason:     reason,
	})
}

func (d *daemon) getDiscovery(prov *providerRecord) (*oidcDiscovery, error) {
	now := time.Now().UTC()
	d.oidcMu.Lock()
	if cache, ok := d.oidcDiscovery[prov.ID]; ok && cache.ExpiresAt.After(now) {
		doc := cache.Doc
		d.oidcMu.Unlock()
		return &doc, nil
	}
	d.oidcMu.Unlock()
	issuer := strings.TrimRight(prov.IssuerURL, "/")
	_, loopback, err := validateIssuerURL(prov.IssuerURL)
	if err != nil {
		d.recordOIDCAudit(prov.ID, "oidc.discovery.failed", "issuer_invalid")
		return nil, &oidcAuthError{reason: "discovery_failed"}
	}
	docURL := issuer + "/.well-known/openid-configuration"
	raw, err := d.oidcJSONRequest(context.Background(), http.MethodGet, docURL, nil)
	if err != nil {
		d.recordOIDCAudit(prov.ID, "oidc.discovery.failed", "fetch_failed")
		return nil, &oidcAuthError{reason: "discovery_failed"}
	}
	get := func(key string) string {
		v, _ := raw[key].(string)
		return strings.TrimSpace(v)
	}
	if get("issuer") != issuer {
		d.recordOIDCAudit(prov.ID, "oidc.discovery.failed", "issuer_mismatch")
		return nil, &oidcAuthError{reason: "discovery_failed"}
	}
	authz, ok1 := validateEndpointURL(get("authorization_endpoint"), loopback)
	token, ok2 := validateEndpointURL(get("token_endpoint"), loopback)
	jwks, ok3 := validateEndpointURL(get("jwks_uri"), loopback)
	if !ok1 || !ok2 || !ok3 {
		d.recordOIDCAudit(prov.ID, "oidc.discovery.failed", "endpoint_invalid")
		return nil, &oidcAuthError{reason: "discovery_failed"}
	}
	doc := oidcDiscovery{
		Issuer:                issuer,
		AuthorizationEndpoint: authz,
		TokenEndpoint:         token,
		JWKSURI:               jwks,
	}
	if end := get("end_session_endpoint"); end != "" {
		if ep, ok := validateEndpointURL(end, loopback); ok {
			doc.EndSessionEndpoint = ep
		}
	}
	ttl := time.Duration(prov.DiscoveryTTLSeconds) * time.Second
	if ttl < time.Second || ttl > time.Hour {
		ttl = 5 * time.Minute
	}
	d.oidcMu.Lock()
	if d.oidcDiscovery == nil {
		d.oidcDiscovery = map[string]*oidcDiscoveryCache{}
	}
	d.oidcDiscovery[prov.ID] = &oidcDiscoveryCache{Doc: doc, ExpiresAt: now.Add(ttl)}
	d.oidcMu.Unlock()
	return &doc, nil
}

func decodeJWK(raw map[string]any) (string, crypto.PublicKey, bool) {
	kty, _ := raw["kty"].(string)
	kid, _ := raw["kid"].(string)
	if use, _ := raw["use"].(string); use != "" && use != "sig" {
		return "", nil, false
	}
	if kid == "" || len(kid) > 256 {
		return "", nil, false
	}
	str := func(k string) string {
		v, _ := raw[k].(string)
		return v
	}
	dec := func(k string) ([]byte, bool) {
		b, err := base64.RawURLEncoding.DecodeString(str(k))
		if err != nil || len(b) == 0 {
			return nil, false
		}
		return b, true
	}
	switch kty {
	case "RSA":
		nb, ok := dec("n")
		if !ok {
			return "", nil, false
		}
		eb, ok := dec("e")
		if !ok {
			return "", nil, false
		}
		n := new(big.Int).SetBytes(nb)
		e := int(new(big.Int).SetBytes(eb).Int64())
		if n.BitLen() < 2048 || e < 3 || e%2 == 0 {
			return "", nil, false
		}
		return kid, &rsa.PublicKey{N: n, E: e}, true
	case "EC":
		if str("crv") != "P-256" {
			return "", nil, false
		}
		xb, ok := dec("x")
		if !ok {
			return "", nil, false
		}
		yb, ok := dec("y")
		if !ok {
			return "", nil, false
		}
		if len(xb) != 32 || len(yb) != 32 {
			return "", nil, false
		}
		uncompressed := make([]byte, 65)
		uncompressed[0] = 4
		copy(uncompressed[1:33], xb)
		copy(uncompressed[33:65], yb)
		pub, err := ecdsa.ParseUncompressedPublicKey(elliptic.P256(), uncompressed)
		if err != nil {
			return "", nil, false
		}
		return kid, pub, true
	}
	return "", nil, false
}

func (d *daemon) getJWKS(prov *providerRecord, forceRefresh bool) (map[string]crypto.PublicKey, error) {
	now := time.Now().UTC()
	d.oidcMu.Lock()
	cache := d.oidcJWKS[prov.ID]
	if cache != nil && cache.ExpiresAt.After(now) && !forceRefresh {
		out := make(map[string]crypto.PublicKey, len(cache.Keys))
		for k, v := range cache.Keys {
			out[k] = v
		}
		d.oidcMu.Unlock()
		return out, nil
	}
	if cache != nil && forceRefresh && !cache.LastUnknownAt.IsZero() && now.Sub(cache.LastUnknownAt) < 5*time.Second {
		out := make(map[string]crypto.PublicKey, len(cache.Keys))
		for k, v := range cache.Keys {
			out[k] = v
		}
		d.oidcMu.Unlock()
		return out, nil
	}
	if forceRefresh {
		// Rate-limit unknown-kid refreshes even when the refresh fails so a
		// hostile token stream cannot trigger unbounded upstream fetches.
		if cache == nil {
			if d.oidcJWKS == nil {
				d.oidcJWKS = map[string]*oidcJWKSCache{}
			}
			cache = &oidcJWKSCache{Keys: map[string]crypto.PublicKey{}, ExpiresAt: now}
			d.oidcJWKS[prov.ID] = cache
		}
		cache.LastUnknownAt = now
	}
	d.oidcMu.Unlock()
	discovery, err := d.getDiscovery(prov)
	if err != nil {
		return nil, err
	}
	raw, err := d.oidcJSONRequest(context.Background(), http.MethodGet, discovery.JWKSURI, nil)
	if err != nil {
		d.recordOIDCAudit(prov.ID, "oidc.jwks.failed", "fetch_failed")
		return nil, &oidcAuthError{reason: "jwks_failed"}
	}
	keysRaw, _ := raw["keys"].([]any)
	if len(keysRaw) == 0 || len(keysRaw) > 16 {
		d.recordOIDCAudit(prov.ID, "oidc.jwks.failed", "invalid_jwks")
		return nil, &oidcAuthError{reason: "jwks_failed"}
	}
	keys := map[string]crypto.PublicKey{}
	for _, item := range keysRaw {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if kid, key, ok := decodeJWK(m); ok {
			keys[kid] = key
		}
	}
	if len(keys) == 0 {
		d.recordOIDCAudit(prov.ID, "oidc.jwks.failed", "no_usable_keys")
		return nil, &oidcAuthError{reason: "jwks_failed"}
	}
	ttl := time.Duration(prov.JWKSCacheTTLSeconds) * time.Second
	if ttl < time.Second || ttl > time.Hour {
		ttl = 5 * time.Minute
	}
	updated := &oidcJWKSCache{Keys: keys, ExpiresAt: now.Add(ttl), JWKSURI: discovery.JWKSURI}
	if forceRefresh {
		updated.LastUnknownAt = now
	}
	d.oidcMu.Lock()
	if d.oidcJWKS == nil {
		d.oidcJWKS = map[string]*oidcJWKSCache{}
	}
	d.oidcJWKS[prov.ID] = updated
	d.oidcMu.Unlock()
	out := make(map[string]crypto.PublicKey, len(keys))
	for k, v := range keys {
		out[k] = v
	}
	return out, nil
}

func (d *daemon) providerClientSecret(prov *providerRecord) (string, error) {
	if prov.ClientSecretRef == "" {
		return "", nil
	}
	rec, err := d.loadSecret(prov.ClientSecretRef)
	if err != nil {
		return "", err
	}
	for _, key := range []string{"clientSecret", "client_secret", "value"} {
		if v := strings.TrimSpace(rec.Data[key]); v != "" {
			return v, nil
		}
	}
	if len(rec.Data) == 1 {
		for _, v := range rec.Data {
			if strings.TrimSpace(v) != "" {
				return v, nil
			}
		}
	}
	return "", errors.New("client secret reference has no usable value")
}

func newPKCEVerifier() string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic("sandman: random source failed")
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

func pkceChallenge(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func newOIDCRandom() string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic("sandman: random source failed")
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

func safeRelativeRedirect(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" || !strings.HasPrefix(raw, "/") || strings.HasPrefix(raw, "//") || strings.ContainsAny(raw, "\\\r\n") {
		return "/"
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "" || u.Host != "" || u.User != nil || !strings.HasPrefix(u.Path, "/") {
		return "/"
	}
	return u.RequestURI()
}

func (d *daemon) pickRedirectURI(prov *providerRecord, r *http.Request) string {
	scheme := "http"
	if d.requestIsSecure(r) {
		scheme = "https"
	}
	wantHost := r.Host
	for _, uri := range prov.RedirectURIs {
		if u, err := url.Parse(uri); err == nil && u.Scheme == scheme && strings.EqualFold(u.Host, wantHost) {
			return uri
		}
	}
	for _, uri := range prov.RedirectURIs {
		if u, err := url.Parse(uri); err == nil && strings.EqualFold(u.Host, wantHost) {
			return uri
		}
	}
	return prov.RedirectURIs[0]
}

func (d *daemon) storeLoginTx(tx *oidcLoginTx) {
	now := time.Now().UTC()
	d.oidcMu.Lock()
	defer d.oidcMu.Unlock()
	if d.oidcTx == nil {
		d.oidcTx = map[string]*oidcLoginTx{}
	}
	for state, existing := range d.oidcTx {
		if now.Sub(existing.CreatedAt) > oidcLoginTxTTL {
			delete(d.oidcTx, state)
		}
	}
	if len(d.oidcTx) >= 512 {
		// evict the oldest transaction (bounded memory)
		var oldest string
		var oldestAt time.Time
		for state, existing := range d.oidcTx {
			if oldest == "" || existing.CreatedAt.Before(oldestAt) {
				oldest = state
				oldestAt = existing.CreatedAt
			}
		}
		if oldest != "" {
			delete(d.oidcTx, oldest)
		}
	}
	d.oidcTx[tx.State] = tx
}

func (d *daemon) takeLoginTx(state string) (*oidcLoginTx, bool) {
	d.oidcMu.Lock()
	defer d.oidcMu.Unlock()
	if d.oidcTx == nil {
		return nil, false
	}
	tx, ok := d.oidcTx[state]
	if !ok {
		return nil, false
	}
	delete(d.oidcTx, state)
	if time.Now().UTC().Sub(tx.CreatedAt) > oidcLoginTxTTL {
		return nil, false
	}
	copyTx := *tx
	return &copyTx, true
}

func (d *daemon) oidcLoginFailed(w http.ResponseWriter, r *http.Request, providerID, reason string) error {
	d.recordSecurityForRequest(r, securityAuditRecord{
		Event:      "auth.login.failed",
		ProviderID: providerID,
		ActorKind:  "anonymous",
		AuthMethod: "oidc",
		Decision:   "deny",
		Reason:     reason,
		Status:     http.StatusUnauthorized,
		Action:     "oidc.login",
	})
	return workspaceStatusErr(http.StatusUnauthorized, "unauthorized", "unauthorized")
}

func (d *daemon) oidcLoginH(w http.ResponseWriter, r *http.Request) error {
	if !d.oidcModeAvailable(w, r) {
		return workspaceStatusErr(http.StatusNotFound, "not_found", "not found")
	}
	if !d.allowOIDCRate(r, "oidc-login", 120, time.Minute) {
		return workspaceStatusErr(http.StatusTooManyRequests, "rate_limited", "too many login attempts")
	}
	providerID := r.PathValue("provider")
	st, err := d.loadIdentityState()
	if err != nil {
		return err
	}
	prov, ok := st.providers[providerID]
	if !ok || !prov.Enabled || prov.ProvisioningMode == client.ProvisioningDisabled || !prov.AllowBrowser {
		d.recordSecurityForRequest(r, securityAuditRecord{
			Event:      "auth.login.failed",
			ProviderID: providerID,
			ActorKind:  "anonymous",
			AuthMethod: "oidc",
			Decision:   "deny",
			Reason:     "provider_unavailable",
			Status:     http.StatusNotFound,
			Action:     "oidc.login",
		})
		return workspaceStatusErr(http.StatusNotFound, "not_found", "not found")
	}
	discovery, err := d.getDiscovery(prov)
	if err != nil {
		d.recordSecurityForRequest(r, securityAuditRecord{
			Event:      "auth.login.failed",
			ProviderID: providerID,
			ActorKind:  "anonymous",
			AuthMethod: "oidc",
			Decision:   "deny",
			Reason:     oidcReason(err, "discovery_failed"),
			Status:     http.StatusServiceUnavailable,
			Action:     "oidc.login",
		})
		return workspaceStatusErr(http.StatusServiceUnavailable, "provider_unavailable", "identity provider unavailable")
	}
	tx := &oidcLoginTx{
		ProviderID:  prov.ID,
		State:       newOIDCRandom(),
		Nonce:       newOIDCRandom(),
		Verifier:    newPKCEVerifier(),
		RedirectURI: d.pickRedirectURI(prov, r),
		ReturnTo:    safeRelativeRedirect(r.URL.Query().Get("redirect")),
		CreatedAt:   time.Now().UTC(),
	}
	tx.Challenge = pkceChallenge(tx.Verifier)
	d.storeLoginTx(tx)
	q := url.Values{}
	q.Set("response_type", "code")
	q.Set("client_id", prov.ClientID)
	q.Set("redirect_uri", tx.RedirectURI)
	q.Set("scope", strings.Join(prov.Scopes, " "))
	q.Set("state", tx.State)
	q.Set("nonce", tx.Nonce)
	q.Set("code_challenge", tx.Challenge)
	q.Set("code_challenge_method", "S256")
	target := discovery.AuthorizationEndpoint
	if strings.Contains(target, "?") {
		target += "&" + q.Encode()
	} else {
		target += "?" + q.Encode()
	}
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, target, http.StatusFound)
	return nil
}

func (d *daemon) exchangeOIDCCode(prov *providerRecord, discovery *oidcDiscovery, tx *oidcLoginTx, code string) (string, error) {
	secret, err := d.providerClientSecret(prov)
	if err != nil {
		return "", &oidcAuthError{reason: "client_secret_unavailable"}
	}
	form := url.Values{}
	form.Set("grant_type", "authorization_code")
	form.Set("code", code)
	form.Set("redirect_uri", tx.RedirectURI)
	form.Set("client_id", prov.ClientID)
	form.Set("code_verifier", tx.Verifier)
	if secret != "" {
		form.Set("client_secret", secret)
	}
	raw, err := d.oidcJSONRequest(context.Background(), http.MethodPost, discovery.TokenEndpoint, form)
	if err != nil {
		return "", &oidcAuthError{reason: "token_exchange_failed"}
	}
	if tt, _ := raw["token_type"].(string); tt != "" && !strings.EqualFold(tt, "bearer") {
		return "", &oidcAuthError{reason: "token_exchange_failed"}
	}
	idToken, _ := raw["id_token"].(string)
	if strings.TrimSpace(idToken) == "" {
		return "", &oidcAuthError{reason: "token_exchange_failed"}
	}
	return idToken, nil
}

func numericClaim(v any) (int64, bool) {
	switch n := v.(type) {
	case json.Number:
		if i, err := n.Int64(); err == nil {
			return i, true
		}
		f, err := n.Float64()
		if err != nil {
			return 0, false
		}
		return int64(f), true
	case float64:
		return int64(n), true
	case int64:
		return n, true
	}
	return 0, false
}

func stringClaim(m map[string]any, key string) (string, bool) {
	v, ok := m[key]
	if !ok {
		return "", false
	}
	s, ok := v.(string)
	return s, ok
}

func audienceContains(v any, clientID string) (string, bool, bool) {
	switch a := v.(type) {
	case string:
		return a, a == clientID, true
	case []any:
		matched := false
		var first string
		for i, item := range a {
			s, ok := item.(string)
			if !ok {
				return "", false, false
			}
			if i == 0 {
				first = s
			}
			if s == clientID {
				matched = true
			}
		}
		return first, matched, true
	}
	return "", false, false
}

func extractGroups(m map[string]any, claim string) []string {
	if claim == "" || len(claim) > 128 {
		return nil
	}
	raw, ok := m[claim]
	if !ok {
		return nil
	}
	arr, ok := raw.([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(arr))
	for _, item := range arr {
		if len(out) >= maxGroupClaimVals {
			break
		}
		s, ok := item.(string)
		if !ok {
			return nil
		}
		s = strings.TrimSpace(s)
		if s == "" || len(s) > maxClaimValueLen {
			continue
		}
		out = append(out, s)
	}
	return out
}

// verifyOIDCIDToken validates signature, algorithms, issuer, audience,
// nonce, time claims, and returns bounded display/group claims. It never
// returns raw token material or arbitrary claim blobs.
func (d *daemon) verifyOIDCIDToken(prov *providerRecord, rawToken string, tx *oidcLoginTx) (*oidcClaims, error) {
	parts := strings.Split(rawToken, ".")
	if len(parts) != 3 {
		return nil, &oidcAuthError{reason: "id_token_invalid"}
	}
	headerRaw, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return nil, &oidcAuthError{reason: "id_token_invalid"}
	}
	payloadRaw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return nil, &oidcAuthError{reason: "id_token_invalid"}
	}
	signature, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return nil, &oidcAuthError{reason: "id_token_invalid"}
	}
	headerDec := json.NewDecoder(strings.NewReader(string(headerRaw)))
	headerDec.UseNumber()
	var header map[string]any
	if err := headerDec.Decode(&header); err != nil {
		return nil, &oidcAuthError{reason: "id_token_invalid"}
	}
	alg, _ := header["alg"].(string)
	kid, _ := header["kid"].(string)
	for _, forbidden := range []string{"jwk", "jku", "x5u", "x5c"} {
		if _, present := header[forbidden]; present {
			return nil, &oidcAuthError{reason: "id_token_invalid"}
		}
	}
	allowed := false
	for _, a := range prov.Algorithms {
		if a == alg {
			allowed = true
			break
		}
	}
	if !allowed || (alg != "RS256" && alg != "ES256") || kid == "" {
		return nil, &oidcAuthError{reason: "id_token_invalid"}
	}
	keys, err := d.getJWKS(prov, false)
	if err != nil {
		return nil, err
	}
	key, ok := keys[kid]
	if !ok {
		keys, err = d.getJWKS(prov, true)
		if err != nil {
			return nil, err
		}
		key, ok = keys[kid]
	}
	if !ok || key == nil {
		return nil, &oidcAuthError{reason: "id_token_invalid"}
	}
	signingInput := parts[0] + "." + parts[1]
	switch alg {
	case "RS256":
		pub, ok := key.(*rsa.PublicKey)
		if !ok {
			return nil, &oidcAuthError{reason: "id_token_invalid"}
		}
		sum := sha256.Sum256([]byte(signingInput))
		if err := rsa.VerifyPKCS1v15(pub, crypto.SHA256, sum[:], signature); err != nil {
			return nil, &oidcAuthError{reason: "id_token_invalid"}
		}
	case "ES256":
		pub, ok := key.(*ecdsa.PublicKey)
		if !ok || len(signature) != 64 {
			return nil, &oidcAuthError{reason: "id_token_invalid"}
		}
		sum := sha256.Sum256([]byte(signingInput))
		rInt := new(big.Int).SetBytes(signature[:32])
		sInt := new(big.Int).SetBytes(signature[32:])
		if !ecdsa.Verify(pub, sum[:], rInt, sInt) {
			return nil, &oidcAuthError{reason: "id_token_invalid"}
		}
	}
	payloadDec := json.NewDecoder(strings.NewReader(string(payloadRaw)))
	payloadDec.UseNumber()
	var claims map[string]any
	if err := payloadDec.Decode(&claims); err != nil {
		return nil, &oidcAuthError{reason: "id_token_invalid"}
	}
	iss, _ := stringClaim(claims, "iss")
	if iss != prov.IssuerURL {
		return nil, &oidcAuthError{reason: "id_token_invalid"}
	}
	sub, _ := stringClaim(claims, "sub")
	if sub == "" || len(sub) > maxClaimValueLen {
		return nil, &oidcAuthError{reason: "id_token_invalid"}
	}
	audClaim := claims["aud"]
	_, audOK, audValid := audienceContains(audClaim, prov.ClientID)
	if !audValid || !audOK {
		return nil, &oidcAuthError{reason: "id_token_invalid"}
	}
	audCount := 1
	if arr, ok := audClaim.([]any); ok {
		audCount = len(arr)
	}
	if azp, present := claims["azp"]; present {
		azpStr, ok := azp.(string)
		if !ok || azpStr != prov.ClientID {
			return nil, &oidcAuthError{reason: "id_token_invalid"}
		}
	} else if audCount > 1 {
		return nil, &oidcAuthError{reason: "id_token_invalid"}
	}
	nonce, _ := stringClaim(claims, "nonce")
	if nonce == "" || nonce != tx.Nonce {
		return nil, &oidcAuthError{reason: "id_token_invalid"}
	}
	skew := time.Duration(prov.ClockSkewSeconds) * time.Second
	if skew < 0 || skew > 5*time.Minute {
		skew = 2 * time.Minute
	}
	now := time.Now().UTC()
	exp, ok := numericClaim(claims["exp"])
	if !ok {
		return nil, &oidcAuthError{reason: "id_token_invalid"}
	}
	if now.After(time.Unix(exp, 0).Add(skew)) {
		return nil, &oidcAuthError{reason: "id_token_invalid"}
	}
	if nbfRaw, present := claims["nbf"]; present {
		nbf, ok := numericClaim(nbfRaw)
		if !ok || now.Add(skew).Before(time.Unix(nbf, 0)) {
			return nil, &oidcAuthError{reason: "id_token_invalid"}
		}
	}
	iatRaw, present := claims["iat"]
	if !present {
		return nil, &oidcAuthError{reason: "id_token_invalid"}
	}
	iat, ok := numericClaim(iatRaw)
	if !ok || iat > now.Add(skew).Unix() {
		return nil, &oidcAuthError{reason: "id_token_invalid"}
	}
	email, _ := stringClaim(claims, "email")
	emailVerified, _ := claims["email_verified"].(bool)
	name, _ := stringClaim(claims, "name")
	picture, _ := stringClaim(claims, "picture")
	out := &oidcClaims{
		Issuer:        iss,
		Subject:       sub,
		Email:         truncateBounded(email, maxClaimValueLen),
		EmailVerified: emailVerified,
		Name:          truncateBounded(name, maxClaimValueLen),
		Picture:       truncateBounded(picture, maxClaimValueLen),
		Groups:        extractGroups(claims, prov.GroupClaim),
	}
	return out, nil
}

type oidcClaims struct {
	Issuer        string
	Subject       string
	Email         string
	EmailVerified bool
	Name          string
	Picture       string
	Groups        []string
}

type oidcResolution struct {
	Principal     *principalRecord
	LinkID        string
	InviteID      string
	Created       bool
	Linked        bool
	JIT           bool
	GroupsChanged bool
}

func (d *daemon) oidcCallbackH(w http.ResponseWriter, r *http.Request) error {
	if !d.oidcModeAvailable(w, r) {
		return workspaceStatusErr(http.StatusNotFound, "not_found", "not found")
	}
	if !d.allowOIDCRate(r, "oidc-callback", 120, time.Minute) {
		return workspaceStatusErr(http.StatusTooManyRequests, "rate_limited", "too many login attempts")
	}
	q := r.URL.Query()
	state := strings.TrimSpace(q.Get("state"))
	if state == "" {
		return d.oidcLoginFailed(w, r, "", "invalid_state")
	}
	tx, ok := d.takeLoginTx(state)
	if !ok {
		return d.oidcLoginFailed(w, r, "", "invalid_state")
	}
	providerID := tx.ProviderID
	if q.Get("error") != "" {
		return d.oidcLoginFailed(w, r, providerID, "provider_error")
	}
	code := strings.TrimSpace(q.Get("code"))
	if code == "" {
		return d.oidcLoginFailed(w, r, providerID, "missing_code")
	}
	st, err := d.loadIdentityState()
	if err != nil {
		return err
	}
	prov, ok := st.providers[providerID]
	if !ok || !prov.Enabled || prov.ProvisioningMode == client.ProvisioningDisabled || !prov.AllowBrowser {
		return d.oidcLoginFailed(w, r, providerID, "provider_unavailable")
	}
	discovery, err := d.getDiscovery(prov)
	if err != nil {
		return d.oidcLoginFailed(w, r, providerID, oidcReason(err, "discovery_failed"))
	}
	idToken, err := d.exchangeOIDCCode(prov, discovery, tx, code)
	if err != nil {
		return d.oidcLoginFailed(w, r, providerID, oidcReason(err, "token_exchange_failed"))
	}
	claims, err := d.verifyOIDCIDToken(prov, idToken, tx)
	if err != nil {
		return d.oidcLoginFailed(w, r, providerID, oidcReason(err, "id_token_invalid"))
	}
	res, err := d.resolveOIDCIdentity(prov, claims)
	if err != nil {
		return d.oidcLoginFailed(w, r, providerID, oidcReason(err, "provisioning_denied"))
	}
	if res == nil || res.Principal == nil || res.Principal.Status != client.PrincipalStatusActive {
		return d.oidcLoginFailed(w, r, providerID, "principal_disabled")
	}
	if !d.requestIsSecure(r) && !requestIsLoopback(r) {
		d.recordSecurityForRequest(r, securityAuditRecord{
			Event:       "auth.login.failed",
			PrincipalID: res.Principal.ID,
			ProviderID:  providerID,
			ActorKind:   client.PrincipalKindOperator,
			AuthMethod:  "oidc",
			Decision:    "deny",
			Reason:      "session_cookie_requires_tls",
			Status:      http.StatusBadRequest,
			Action:      "oidc.login",
		})
		return workspaceStatusErr(http.StatusBadRequest, "session_cookie_requires_tls", "cookie sessions require HTTPS (or loopback for local development)")
	}
	sess, err := d.createSessionFor(res.Principal, "oidc", prov.ID, claims.Issuer, claims.Subject, res.LinkID, true)
	if err != nil {
		return d.oidcLoginFailed(w, r, providerID, "session_failed")
	}
	expires, _ := parseOptionalTime(sess.ExpiresAt)
	if err := d.setSessionCookie(w, r, sess.Token, expires); err != nil {
		d.revokeSession(sess.ID)
		return d.oidcLoginFailed(w, r, providerID, "session_cookie_requires_tls")
	}
	if res.Created {
		reason := "oidc_jit"
		if res.InviteID != "" {
			reason = "invite_redeem"
		}
		d.recordSecurityForRequest(r, securityAuditRecord{
			Event:       "principal.created",
			PrincipalID: res.Principal.ID,
			ProviderID:  providerID,
			Action:      "principal.create",
			Decision:    "allow",
			Reason:      reason,
			Status:      http.StatusFound,
		})
	}
	if res.InviteID != "" {
		d.recordSecurityForRequest(r, securityAuditRecord{
			Event:       "invite.redeemed",
			PrincipalID: res.Principal.ID,
			ProviderID:  providerID,
			Action:      "invite.redeem",
			Decision:    "allow",
			Status:      http.StatusFound,
		})
	}
	if res.Linked {
		d.recordSecurityForRequest(r, securityAuditRecord{
			Event:       "identity.linked",
			PrincipalID: res.Principal.ID,
			ProviderID:  providerID,
			Action:      "identity.link",
			Decision:    "allow",
			Status:      http.StatusFound,
		})
	}
	if res.JIT {
		d.recordSecurityForRequest(r, securityAuditRecord{
			Event:       "oidc.jit.created",
			PrincipalID: res.Principal.ID,
			ProviderID:  providerID,
			Action:      "oidc.jit",
			Decision:    "allow",
			Status:      http.StatusFound,
		})
	}
	if res.GroupsChanged {
		d.recordSecurityForRequest(r, securityAuditRecord{
			Event:       "access.group.reconciled",
			PrincipalID: res.Principal.ID,
			ProviderID:  providerID,
			Action:      "access.group.reconcile",
			Decision:    "allow",
			Status:      http.StatusFound,
		})
	}
	d.recordSecurityForRequest(r, securityAuditRecord{
		Event:       "auth.login.succeeded",
		PrincipalID: res.Principal.ID,
		ProviderID:  providerID,
		ActorKind:   client.PrincipalKindOperator,
		AuthMethod:  "oidc",
		Decision:    "allow",
		Status:      http.StatusFound,
		Action:      "oidc.login",
	})
	d.recordSecurityForRequest(r, securityAuditRecord{
		Event:       "session.created",
		PrincipalID: res.Principal.ID,
		ProviderID:  providerID,
		Decision:    "allow",
		Status:      http.StatusFound,
		Action:      "session.create",
	})
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, tx.ReturnTo, http.StatusFound)
	return nil
}

// resolveOIDCIdentity maps a validated (issuer, subject) to an active
// principal using explicit links, one-time OIDC invites, or the provider's
// opt-in JIT policy. Group-managed bindings are reconciled on login.
func (d *daemon) resolveOIDCIdentity(prov *providerRecord, claims *oidcClaims) (*oidcResolution, error) {
	now := time.Now().UTC()
	nowStr := now.Format(time.RFC3339Nano)
	d.identityMu.Lock()
	defer d.identityMu.Unlock()
	st, err := d.loadIdentityStateLocked()
	if err != nil {
		return nil, err
	}
	var existingLink *linkRecord
	for _, link := range st.links {
		if link.Issuer != claims.Issuer || link.Subject != claims.Subject {
			continue
		}
		if existingLink == nil || link.ID < existingLink.ID {
			existingLink = link
		}
	}
	res := &oidcResolution{}
	var p *principalRecord
	var inviteUsed string
	if existingLink != nil {
		if existingLink.ProviderID != prov.ID || existingLink.UnlinkedAt != "" || existingLink.TombstonedAt != "" {
			return nil, &oidcAuthError{reason: "provisioning_denied"}
		}
		p = st.principals[existingLink.PrincipalID]
		if p == nil || p.Status != client.PrincipalStatusActive || p.LifecycleState == client.LifecycleStateDeleted {
			return nil, &oidcAuthError{reason: "principal_disabled"}
		}
		res.LinkID = existingLink.ID
	} else {
		var pendingInvite *inviteRecord
		for _, inv := range st.invites {
			if inv.TargetKind != client.InviteTargetOIDC || inv.ProviderID != prov.ID ||
				inv.Issuer != claims.Issuer || inv.Subject != claims.Subject {
				continue
			}
			if inv.RevokedAt != "" || inv.RedeemedAt != "" || expired(inv.ExpiresAt, now) {
				continue
			}
			if pendingInvite == nil || inv.CreatedAt < pendingInvite.CreatedAt {
				pendingInvite = inv
			}
		}
		allow := false
		jit := false
		switch prov.ProvisioningMode {
		case client.ProvisioningInviteOnly:
			allow = pendingInvite != nil
		case client.ProvisioningJITDomain:
			if claims.EmailVerified && claims.Email != "" {
				email := strings.ToLower(strings.TrimSpace(claims.Email))
				if at := strings.LastIndex(email, "@"); at > 0 && at < len(email)-1 {
					domain := email[at+1:]
					for _, allowed := range prov.AllowedEmailDomains {
						if domain == allowed {
							allow = true
							break
						}
					}
				}
			}
			jit = allow
		case client.ProvisioningJITGroup:
			matched := false
			for _, m := range prov.GroupMappings {
				for _, g := range claims.Groups {
					if g == m.Group {
						matched = true
						break
					}
				}
				if matched {
					break
				}
			}
			allow = pendingInvite != nil || matched
			jit = pendingInvite == nil && matched
		}
		if !allow {
			return nil, &oidcAuthError{reason: "provisioning_denied"}
		}
		name := oidcPrincipalName(st, claims.Issuer, claims.Subject)
		rec := &principalRecord{SchemaVersion: identitySchemaVersion}
		rec.ID = identityID(principalIDPrefix)
		rec.Kind = client.PrincipalKindOperator
		rec.Name = name
		rec.DisplayName = claims.Name
		rec.Status = client.PrincipalStatusActive
		rec.LifecycleState = client.LifecycleStateActive
		rec.CreatedAt = nowStr
		rec.UpdatedAt = nowStr
		rec.CreatedBy = "provider:" + prov.ID
		if pendingInvite != nil {
			rec.InvitedAt = pendingInvite.CreatedAt
			rec.InviteID = pendingInvite.ID
		}
		if err := d.savePrincipalLocked(rec); err != nil {
			return nil, err
		}
		st.principals[rec.ID] = rec
		p = rec
		link := &linkRecord{SchemaVersion: identitySchemaVersion, IdentityLink: client.IdentityLink{
			ID:          identityID(linkIDPrefix),
			PrincipalID: rec.ID,
			ProviderID:  prov.ID,
			Issuer:      claims.Issuer,
			Subject:     claims.Subject,
			CreatedAt:   nowStr,
		}}
		if err := d.saveLinkLocked(link); err != nil {
			return nil, err
		}
		st.links[link.ID] = link
		res.Created = true
		res.Linked = true
		res.JIT = jit
		res.LinkID = link.ID
		if pendingInvite != nil {
			pendingInvite.RedeemedAt = nowStr
			pendingInvite.RedeemedBy = rec.ID
			if err := d.saveInviteLocked(pendingInvite); err != nil {
				return nil, err
			}
			inviteUsed = pendingInvite.ID
		}
	}
	if p.DisplayName == "" && claims.Name != "" {
		p.DisplayName = claims.Name
		p.UpdatedAt = nowStr
		if err := d.savePrincipalLocked(p); err != nil {
			return nil, err
		}
	}
	if len(prov.GroupMappings) > 0 {
		access, err := d.loadAccessState()
		if err != nil {
			return nil, err
		}
		if reconcileGroupBindings(access, prov, p.ID, claims.Groups) {
			access.Version++
			if err := d.saveAccessStateLocked(access); err != nil {
				return nil, err
			}
			res.GroupsChanged = true
		}
	}
	res.Principal = p
	res.InviteID = inviteUsed
	return res, nil
}

func oidcPrincipalName(st *identityState, issuer, subject string) string {
	sum := sha256.Sum256([]byte(issuer + "\x00" + subject))
	base := "oidc-" + hex.EncodeToString(sum[:6])
	name := base
	for i := 2; ; i++ {
		if findPrincipalByName(st, name) == nil {
			return name
		}
		name = fmt.Sprintf("%s-%d", base, i)
	}
}

// reconcileGroupBindings replaces the provider's group-managed bindings for
// principalID with the ones matching groups. Manual bindings are untouched
// and unchanged managed bindings keep their existing IDs (idempotent login).
func reconcileGroupBindings(access *client.AccessState, prov *providerRecord, principalID string, groups []string) bool {
	prefix := managedBindingPrefix(prov.ID)
	groupSet := map[string]bool{}
	for _, g := range groups {
		groupSet[strings.TrimSpace(g)] = true
	}
	existingWS := map[string]client.AccessBinding{}
	manualWS := make([]client.AccessBinding, 0, len(access.Bindings))
	for _, b := range access.Bindings {
		if b.PrincipalID == principalID && strings.HasPrefix(b.ManagedBy, prefix) {
			key := b.Role + "\x00" + b.Scope.Workspace + "\x00" + b.Scope.Environment + "\x00" + b.Scope.Project + "\x00" + b.ManagedBy
			if _, exists := existingWS[key]; !exists {
				existingWS[key] = b
			}
			continue
		}
		manualWS = append(manualWS, b)
	}
	existingInst := map[string]client.InstanceBinding{}
	manualInst := make([]client.InstanceBinding, 0, len(access.InstanceBindings))
	for _, b := range access.InstanceBindings {
		if b.PrincipalID == principalID && strings.HasPrefix(b.ManagedBy, prefix) {
			key := b.Role + "\x00" + b.ManagedBy
			if _, exists := existingInst[key]; !exists {
				existingInst[key] = b
			}
			continue
		}
		manualInst = append(manualInst, b)
	}
	nowStr := nowRFC3339()
	seenWS := map[string]bool{}
	seenInst := map[string]bool{}
	added := 0
	matchedExisting := 0
	for _, m := range prov.GroupMappings {
		group := strings.TrimSpace(m.Group)
		if !groupSet[group] {
			continue
		}
		source := prefix + group
		if m.Instance || m.Role == client.RoleInstanceAdmin || m.Role == client.RoleInstanceAuditor {
			key := m.Role + "\x00" + source
			if seenInst[key] {
				continue
			}
			seenInst[key] = true
			if existing, ok := existingInst[key]; ok {
				matchedExisting++
				manualInst = append(manualInst, existing)
				continue
			}
			added++
			manualInst = append(manualInst, client.InstanceBinding{
				ID:          identityID(bindingIDPrefix),
				PrincipalID: principalID,
				Role:        m.Role,
				CreatedAt:   nowStr,
				CreatedBy:   "provider:" + prov.ID,
				ManagedBy:   source,
			})
			continue
		}
		scope := normalizeAccessScope(m.Scope)
		key := m.Role + "\x00" + scope.Workspace + "\x00" + scope.Environment + "\x00" + scope.Project + "\x00" + source
		if seenWS[key] {
			continue
		}
		seenWS[key] = true
		if existing, ok := existingWS[key]; ok {
			matchedExisting++
			manualWS = append(manualWS, existing)
			continue
		}
		added++
		manualWS = append(manualWS, client.AccessBinding{
			ID:          identityID(bindingIDPrefix),
			PrincipalID: principalID,
			Role:        m.Role,
			Scope:       scope,
			CreatedAt:   nowStr,
			CreatedBy:   "provider:" + prov.ID,
			ManagedBy:   source,
		})
	}
	removed := (len(existingWS) + len(existingInst)) - matchedExisting
	changed := added > 0 || removed > 0
	sortBindings(manualWS)
	sortInstanceBindings(manualInst)
	access.Bindings = manualWS
	access.InstanceBindings = manualInst
	return changed
}
