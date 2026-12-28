package main

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"sandman/client"
	"sandman/internal/stateinventory"
)

type fakeIDPCode struct {
	Challenge   string
	Nonce       string
	RedirectURI string
	ClientID    string
}

// fakeIDP is a deterministic in-process OIDC provider used only by tests.
// It serves discovery, authorization, token, JWKS, and end-session
// endpoints over loopback and never reaches the network.
type fakeIDP struct {
	mu           sync.Mutex
	t            *testing.T
	srv          *httptest.Server
	keys         map[string]*ecdsa.PrivateKey
	kid          string
	clientID     string
	clientSecret string
	redirectURI  string
	claims       map[string]any
	codes        map[string]fakeIDPCode

	discoveryStatus int
	jwksStatus      int
	tokenStatus     int
	overrideNonce   string
	overrideIssuer  string
	overrideAud     string
	overrideAzp     string
	expOffset       int64
	nbfOffset       int64
	iatOffset       int64
	alg             string
	badSignature    bool
	omitKid         bool
	signKid         string
	signKey         *ecdsa.PrivateKey

	idToken       string
	accessToken   string
	refreshToken  string
	lastAuthorize url.Values
}

func newFakeIDP(t *testing.T, claims map[string]any) *fakeIDP {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeIDP{
		t:            t,
		keys:         map[string]*ecdsa.PrivateKey{"kid-1": key},
		kid:          "kid-1",
		clientID:     testAuthValue("sandman", "oidc", "client"),
		clientSecret: testAuthValue("oidc", "client", "fixture", "77"),
		claims:       claims,
		codes:        map[string]fakeIDPCode{},
		idToken:      testAuthValue("fixture", "id", "material", "1"),
		accessToken:  testAuthValue("fixture", "access", "material", "2"),
		refreshToken: testAuthValue("fixture", "refresh", "material", "3"),
	}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeIDP) update(fn func(*fakeIDP)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn(f)
}

func (f *fakeIDP) rotateKey() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		f.t.Fatal(err)
	}
	kid := fmt.Sprintf("kid-%d", len(f.keys)+1)
	f.keys[kid] = key
	f.kid = kid
	f.signKid = ""
	f.signKey = nil
	return kid
}

func (f *fakeIDP) serve(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/.well-known/openid-configuration":
		f.serveDiscovery(w)
	case "/authorize":
		f.serveAuthorize(w, r)
	case "/token":
		f.serveToken(w, r)
	case "/jwks":
		f.serveJWKS(w)
	case "/end-session":
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	default:
		http.NotFound(w, r)
	}
}

func (f *fakeIDP) serveDiscovery(w http.ResponseWriter) {
	f.mu.Lock()
	status := f.discoveryStatus
	issuer := f.srv.URL
	f.mu.Unlock()
	if status != 0 {
		w.WriteHeader(status)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"issuer":                 issuer,
		"authorization_endpoint": issuer + "/authorize",
		"token_endpoint":         issuer + "/token",
		"jwks_uri":               issuer + "/jwks",
		"end_session_endpoint":   issuer + "/end-session",
	})
}

func (f *fakeIDP) serveAuthorize(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	f.mu.Lock()
	f.lastAuthorize = q
	clientID, redirectURI := f.clientID, f.redirectURI
	state, nonce, challenge := q.Get("state"), q.Get("nonce"), q.Get("code_challenge")
	valid := q.Get("client_id") == clientID && q.Get("response_type") == "code" &&
		q.Get("redirect_uri") == redirectURI && state != "" && nonce != "" &&
		challenge != "" && q.Get("code_challenge_method") == "S256"
	var code string
	if valid {
		code = identityID("c_")
		f.codes[code] = fakeIDPCode{Challenge: challenge, Nonce: nonce, RedirectURI: redirectURI, ClientID: clientID}
	}
	f.mu.Unlock()
	if !valid {
		http.Error(w, "invalid authorization request", http.StatusBadRequest)
		return
	}
	u, _ := url.Parse(redirectURI)
	fq := u.Query()
	fq.Set("code", code)
	fq.Set("state", state)
	u.RawQuery = fq.Encode()
	http.Redirect(w, r, u.String(), http.StatusFound)
}

func (f *fakeIDP) signLocked(claims map[string]any, nonce string) string {
	now := time.Now().UTC().Unix()
	payload := make(map[string]any, len(claims)+8)
	for k, v := range claims {
		payload[k] = v
	}
	issuer := f.srv.URL
	if f.overrideIssuer != "" {
		issuer = f.overrideIssuer
	}
	payload["iss"] = issuer
	if f.overrideAud != "" {
		payload["aud"] = f.overrideAud
	} else {
		payload["aud"] = f.clientID
	}
	payload["exp"] = now + 300 + f.expOffset
	payload["iat"] = now + f.iatOffset
	if f.nbfOffset != 0 {
		payload["nbf"] = now + f.nbfOffset
	}
	payloadNonce := nonce
	if f.overrideNonce != "" {
		payloadNonce = f.overrideNonce
	}
	payload["nonce"] = payloadNonce
	if f.overrideAzp != "" {
		payload["azp"] = f.overrideAzp
	}
	alg := f.alg
	if alg == "" {
		alg = "ES256"
	}
	kid := f.kid
	if f.signKid != "" {
		kid = f.signKid
	}
	header := map[string]any{"alg": alg, "typ": "JWT"}
	if !f.omitKid && alg != "none" {
		header["kid"] = kid
	}
	hb, _ := json.Marshal(header)
	pb, _ := json.Marshal(payload)
	signingInput := base64.RawURLEncoding.EncodeToString(hb) + "." + base64.RawURLEncoding.EncodeToString(pb)
	var sig []byte
	switch alg {
	case "none":
	case "HS256":
		mac := hmac.New(sha256.New, []byte(testAuthValue("fake", "hmac", "key")))
		_, _ = mac.Write([]byte(signingInput))
		sig = mac.Sum(nil)
	default:
		key := f.signKey
		if key == nil {
			key = f.keys[f.kid]
		}
		sum := sha256.Sum256([]byte(signingInput))
		rInt, sInt, err := ecdsa.Sign(rand.Reader, key, sum[:])
		if err != nil {
			panic(err)
		}
		sig = make([]byte, 64)
		rInt.FillBytes(sig[:32])
		sInt.FillBytes(sig[32:])
		if f.badSignature {
			sig[len(sig)-1] ^= 0xff
		}
	}
	return signingInput + "." + base64.RawURLEncoding.EncodeToString(sig)
}

func (f *fakeIDP) serveToken(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	f.mu.Lock()
	status := f.tokenStatus
	clientID, clientSecret := f.clientID, f.clientSecret
	code := r.Form.Get("code")
	entry, ok := f.codes[code]
	if ok {
		delete(f.codes, code)
	}
	valid := ok && r.Form.Get("grant_type") == "authorization_code" &&
		r.Form.Get("client_id") == clientID && r.Form.Get("redirect_uri") == entry.RedirectURI &&
		pkceChallenge(r.Form.Get("code_verifier")) == entry.Challenge
	if clientSecret != "" {
		valid = valid && r.Form.Get("client_secret") == clientSecret
	}
	var idToken string
	if valid && status == 0 {
		idToken = f.signLocked(f.claims, entry.Nonce)
	}
	access, refresh := f.accessToken, f.refreshToken
	f.mu.Unlock()
	if status != 0 {
		w.WriteHeader(status)
		return
	}
	if !valid {
		w.WriteHeader(http.StatusUnauthorized)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "invalid_grant"})
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"token_type":    "Bearer",
		"id_token":      idToken,
		"access_token":  access,
		"refresh_token": refresh,
		"expires_in":    300,
	})
}

func (f *fakeIDP) serveJWKS(w http.ResponseWriter) {
	f.mu.Lock()
	status := f.jwksStatus
	kids := make([]string, 0, len(f.keys))
	for kid := range f.keys {
		kids = append(kids, kid)
	}
	sort.Strings(kids)
	keys := make([]map[string]any, 0, len(kids))
	for _, kid := range kids {
		pub := f.keys[kid].PublicKey
		raw, err := pub.Bytes()
		if err != nil {
			f.mu.Unlock()
			http.Error(w, "invalid signing key", http.StatusInternalServerError)
			return
		}
		x := raw[1:33]
		y := raw[33:65]
		keys = append(keys, map[string]any{
			"kty": "EC", "crv": "P-256", "use": "sig", "alg": "ES256", "kid": kid,
			"x": base64.RawURLEncoding.EncodeToString(x),
			"y": base64.RawURLEncoding.EncodeToString(y),
		})
	}
	f.mu.Unlock()
	if status != 0 {
		w.WriteHeader(status)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"keys": keys})
}

// ---- OIDC flow helpers ----

type oidcFlowResult struct {
	LoginStatus      int
	LoginLocation    string
	AuthorizeStatus  int
	CallbackStatus   int
	CallbackURL      string
	RedirectLocation string
	AuthURL          *url.URL
	State            string
	Nonce            string
	Challenge        string
	Cookie           *http.Cookie
	CallbackHeaders  http.Header
}

func noRedirectHTTP() *http.Client {
	return &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

func drainClose(resp *http.Response) {
	if resp == nil || resp.Body == nil {
		return
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
}

func performOIDCLogin(t *testing.T, env *identityTestEnv, providerID, query string) *oidcFlowResult {
	t.Helper()
	hc := noRedirectHTTP()
	res := &oidcFlowResult{}
	loginResp, err := hc.Get(env.server.URL + "/auth/login/" + providerID + query)
	if err != nil {
		t.Fatalf("login start: %v", err)
	}
	res.LoginStatus = loginResp.StatusCode
	res.LoginLocation = loginResp.Header.Get("Location")
	drainClose(loginResp)
	if res.LoginStatus != http.StatusFound {
		return res
	}
	authURL, err := url.Parse(res.LoginLocation)
	if err != nil {
		t.Fatalf("parse authorization URL: %v", err)
	}
	res.AuthURL = authURL
	res.State = authURL.Query().Get("state")
	res.Nonce = authURL.Query().Get("nonce")
	res.Challenge = authURL.Query().Get("code_challenge")
	authResp, err := hc.Get(authURL.String())
	if err != nil {
		t.Fatalf("authorize: %v", err)
	}
	res.AuthorizeStatus = authResp.StatusCode
	callback := authResp.Header.Get("Location")
	drainClose(authResp)
	if res.AuthorizeStatus != http.StatusFound {
		return res
	}
	res.CallbackURL = callback
	cbResp, err := hc.Get(callback)
	if err != nil {
		t.Fatalf("callback: %v", err)
	}
	res.CallbackStatus = cbResp.StatusCode
	res.RedirectLocation = cbResp.Header.Get("Location")
	res.CallbackHeaders = cbResp.Header.Clone()
	for _, c := range cbResp.Cookies() {
		if c.Name == cookieNamePlain || c.Name == cookieNameSecure {
			res.Cookie = c
		}
	}
	drainClose(cbResp)
	return res
}

func seedTestProvider(t *testing.T, env *identityTestEnv, fake *fakeIDP, cfg client.OIDCProvider) client.OIDCProvider {
	t.Helper()
	redirectURI := env.server.URL + "/auth/callback"
	fake.update(func(f *fakeIDP) { f.redirectURI = redirectURI })
	if fake.clientSecret != "" {
		if err := env.admin.CreateSecret("oidc-client-secret", map[string]string{"clientSecret": fake.clientSecret}); err != nil {
			t.Fatalf("seed client secret: %v", err)
		}
	}
	if cfg.ID == "" {
		cfg.ID = "test-idp"
	}
	if cfg.Name == "" {
		cfg.Name = "Test IdP"
	}
	if cfg.IssuerURL == "" {
		cfg.IssuerURL = fake.srv.URL
	}
	if cfg.ClientID == "" {
		cfg.ClientID = fake.clientID
	}
	if cfg.ClientSecretRef == "" && fake.clientSecret != "" {
		cfg.ClientSecretRef = "oidc-client-secret"
	}
	if len(cfg.RedirectURIs) == 0 {
		cfg.RedirectURIs = []string{redirectURI}
	}
	if len(cfg.Scopes) == 0 {
		cfg.Scopes = []string{"openid", "profile", "email"}
	}
	if len(cfg.Algorithms) == 0 {
		cfg.Algorithms = []string{"ES256"}
	}
	if cfg.EndSessionEndpoint == "" {
		cfg.EndSessionEndpoint = fake.srv.URL + "/end-session"
	}
	if cfg.PostLogoutRedirectURI == "" {
		cfg.PostLogoutRedirectURI = redirectURI
	}
	cfg.Enabled = true
	cfg.AllowBrowser = true
	out, err := env.admin.CreateOIDCProvider(cfg)
	if err != nil {
		t.Fatalf("create provider: %v", err)
	}
	return out
}

func defaultIDPClaims() map[string]any {
	return map[string]any{
		"sub":            "sub-private-alice",
		"email":          "alice@example.test",
		"email_verified": true,
		"name":           "Alice Private Name",
		"picture":        "https://example.test/alice.png",
		"groups":         []any{"eng"},
	}
}

func cookieRequest(t *testing.T, env *identityTestEnv, method, path string, cookie *http.Cookie, body string, headers map[string]string) (*http.Response, string) {
	t.Helper()
	var rdr io.Reader
	if body != "" {
		rdr = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, env.server.URL+path, rdr)
	if err != nil {
		t.Fatal(err)
	}
	if cookie != nil {
		req.AddCookie(cookie)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	if body != "" {
		if req.Header.Get("Content-Type") == "" {
			req.Header.Set("Content-Type", "application/json")
		}
	}
	resp, err := noRedirectHTTP().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	return resp, string(raw)
}

func fetchCSRF(t *testing.T, env *identityTestEnv, cookie *http.Cookie) client.CSRFResponse {
	t.Helper()
	resp, body := cookieRequest(t, env, http.MethodGet, "/api/v1/auth/csrf", cookie, "", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("csrf status=%d body=%s", resp.StatusCode, body)
	}
	if !strings.Contains(resp.Header.Get("Cache-Control"), "no-store") {
		t.Fatalf("csrf response missing no-store: %v", resp.Header)
	}
	var out client.CSRFResponse
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		t.Fatalf("csrf JSON: %v (%s)", err, body)
	}
	if out.CSRFToken == "" || out.CSRFHeader != csrfHeaderName || out.SessionID == "" {
		t.Fatalf("csrf response = %+v", out)
	}
	return out
}

func cookieWhoAmI(t *testing.T, env *identityTestEnv, cookie *http.Cookie) (client.WhoAmI, int) {
	t.Helper()
	resp, body := cookieRequest(t, env, http.MethodGet, "/api/v1/auth/whoami", cookie, "", nil)
	if resp.StatusCode != http.StatusOK {
		return client.WhoAmI{}, resp.StatusCode
	}
	var who client.WhoAmI
	if err := json.Unmarshal([]byte(body), &who); err != nil {
		t.Fatal(err)
	}
	return who, resp.StatusCode
}

func TestOIDCInviteOnlyProvisioningAndAuditRedaction(t *testing.T) {
	adminUser := testAuthValue("compat", "oidc", "5")
	adminPass := testAuthValue("compat", "oidc", "pw", "6")
	env := newIdentityTestEnv(t, client.AuthModeRBAC, adminUser, adminPass)
	fake := newFakeIDP(t, defaultIDPClaims())
	provider := seedTestProvider(t, env, fake, client.OIDCProvider{ID: "invite-idp", ProvisioningMode: client.ProvisioningInviteOnly})
	_ = provider

	// Default invite-only: an unrecognized verified subject fails closed and
	// creates no principal.
	flow := performOIDCLogin(t, env, "invite-idp", "?redirect=%2F")
	if flow.LoginStatus != http.StatusFound || flow.AuthorizeStatus != http.StatusFound || flow.CallbackStatus != http.StatusUnauthorized {
		t.Fatalf("invite-only unexpected login flow: %+v", flow)
	}
	if flow.Cookie != nil {
		t.Fatal("invite-only denied login issued a cookie")
	}
	st, err := env.d.loadIdentityState()
	if err != nil {
		t.Fatal(err)
	}
	if len(st.principals) != 0 {
		t.Fatalf("invite-only denial created principals: %d", len(st.principals))
	}
	secRaw, err := os.ReadFile(env.d.securityAuditLogPath())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(secRaw), `"auth.login.failed"`) || !strings.Contains(string(secRaw), `"provisioning_denied"`) {
		t.Fatalf("invite-only denial not audited: %s", secRaw)
	}

	// Matching OIDC invite: wrong subject is rejected, matching subject creates
	// the principal with no implicit roles and links (issuer, subject).
	decoy, err := env.admin.CreateInvite(client.InviteCreateRequest{TargetKind: client.InviteTargetOIDC, ProviderID: "invite-idp", Subject: "sub-someone-else"})
	if err != nil {
		t.Fatalf("create decoy oidc invite: %v", err)
	}
	inv, err := env.admin.CreateInvite(client.InviteCreateRequest{TargetKind: client.InviteTargetOIDC, ProviderID: "invite-idp", Subject: "sub-private-alice"})
	if err != nil {
		t.Fatalf("create oidc invite: %v", err)
	}
	// A verified subject that does not match any invite target is denied even
	// though valid invites exist for other subjects.
	fake.update(func(f *fakeIDP) { f.claims["sub"] = "sub-unmatched" })
	if flow := performOIDCLogin(t, env, "invite-idp", ""); flow.CallbackStatus != http.StatusUnauthorized || flow.Cookie != nil {
		t.Fatalf("mismatched OIDC invite subject was accepted: %+v", flow)
	}
	fake.update(func(f *fakeIDP) { f.claims["sub"] = "sub-private-alice" })
	flow = performOIDCLogin(t, env, "invite-idp", "?redirect=%2Fui%2F")
	if flow.CallbackStatus != http.StatusFound || flow.RedirectLocation != "/ui/" || flow.Cookie == nil {
		t.Fatalf("invite OIDC login failed: %+v", flow)
	}
	who, status := cookieWhoAmI(t, env, flow.Cookie)
	if status != http.StatusOK || who.AuthMethod != "cookie" || who.ProviderID != "invite-idp" || who.Kind != client.PrincipalKindOperator {
		t.Fatalf("cookie whoami = %+v status=%d", who, status)
	}
	if len(who.Roles) != 0 {
		t.Fatalf("invite-created principal received implicit roles: %+v", who.Roles)
	}
	principalID := who.PrincipalID
	links, err := env.admin.ListPrincipalIdentities(principalID)
	if err != nil || len(links.Links) != 1 || links.Links[0].Subject != "sub-private-alice" || links.Links[0].ProviderID != "invite-idp" {
		t.Fatalf("identity links = %+v err=%v", links, err)
	}
	invList, err := env.admin.ListInvites()
	if err != nil {
		t.Fatal(err)
	}
	redeemed := map[string]bool{}
	for _, item := range invList.Invites {
		if item.ID == inv.ID {
			if item.RedeemedAt == "" || item.RedeemedBy != principalID {
				t.Fatalf("matching invite not redeemed: %+v", item)
			}
			redeemed["matching"] = true
		}
		if item.ID == decoy.ID && item.RedeemedAt != "" {
			t.Fatalf("decoy invite was redeemed: %+v", item)
		}
	}
	if !redeemed["matching"] {
		t.Fatal("matching invite missing from list")
	}
	// A second login for the same linked subject reuses the principal (no
	// duplicate principal and no new link).
	flow2 := performOIDCLogin(t, env, "invite-idp", "")
	if flow2.CallbackStatus != http.StatusFound || flow2.Cookie == nil {
		t.Fatalf("second linked login failed: %+v", flow2)
	}
	who2, _ := cookieWhoAmI(t, env, flow2.Cookie)
	if who2.PrincipalID != principalID {
		t.Fatalf("second login principal = %q, want %q", who2.PrincipalID, principalID)
	}
	st, err = env.d.loadIdentityState()
	if err != nil {
		t.Fatal(err)
	}
	if len(st.principals) != 1 || len(st.links) != 1 {
		t.Fatalf("linked login duplicated state: principals=%d links=%d", len(st.principals), len(st.links))
	}

	// Invite files store only hashes; state and backup never contain IdP
	// tokens, codes, state/nonce, or client secrets.
	inviteFile := filepath.Join(env.state, stateinventory.RootIdentity, "invites", inv.ID+".json")
	rawInvite, err := os.ReadFile(inviteFile)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawInvite), inv.Secret) {
		t.Fatal("invite state contains plaintext invite secret")
	}
	callbackURL, _ := url.Parse(flow.CallbackURL)
	code := callbackURL.Query().Get("code")
	cookieValue := flow.Cookie.Value
	csrf := fetchCSRF(t, env, flow.Cookie)
	csrfValue := csrf.CSRFToken

	// CSRF-protected cookie mutation: create a bearer session (no implicit
	// token in the cookie response).
	resp, body := cookieRequest(t, env, http.MethodPost, "/api/v1/auth/sessions", flow.Cookie, "", map[string]string{
		"Origin":       env.server.URL,
		csrfHeaderName: csrf.CSRFToken,
		"Content-Type": "application/json",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("csrf-protected session create status=%d body=%s", resp.StatusCode, body)
	}
	var bearer client.LocalSession
	if err := json.Unmarshal([]byte(body), &bearer); err != nil || bearer.Token == "" {
		t.Fatalf("cookie-created bearer session = %s err=%v", body, err)
	}

	// Replay of the single-use state/code is rejected.
	replayResp, _ := cookieRequest(t, env, http.MethodGet, "/auth/callback?state="+url.QueryEscape(flow.State)+"&code="+url.QueryEscape(code), nil, "", nil)
	if replayResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("callbacks replay status=%d, want 401", replayResp.StatusCode)
	}

	// Logout the cookie session via the browser endpoint (CSRF + Origin).
	logoutResp, _ := cookieRequest(t, env, http.MethodPost, "/auth/logout", flow.Cookie, "", map[string]string{
		"Origin":       env.server.URL,
		csrfHeaderName: csrf.CSRFToken,
	})
	if logoutResp.StatusCode != http.StatusFound {
		t.Fatalf("browser logout status=%d, want 302 to end-session", logoutResp.StatusCode)
	}
	if loc := logoutResp.Header.Get("Location"); !strings.HasPrefix(loc, fake.srv.URL+"/end-session?") {
		t.Fatalf("browser logout location = %q", loc)
	}
	if _, err := client.New(env.addr, client.WithBearerToken(bearer.Token)).WhoAmI(); err != nil {
		t.Fatalf("bearer session unexpectedly invalid after cookie logout: %v", err)
	}
	// Logout is idempotent without a cookie.
	again, againBody := cookieRequest(t, env, http.MethodPost, "/auth/logout", nil, "", nil)
	if again.StatusCode != http.StatusOK || !strings.Contains(againBody, `"ok"`) {
		t.Fatalf("idempotent logout status=%d body=%s", again.StatusCode, againBody)
	}

	// Audit redaction: no credential, token, code, CSRF, cookie, email, or
	// display-name material in either stream.
	mutRaw, err := os.ReadFile(env.d.auditLogPath())
	if err != nil {
		t.Fatal(err)
	}
	secRaw, err = os.ReadFile(env.d.securityAuditLogPath())
	if err != nil {
		t.Fatal(err)
	}
	leaks := []string{
		fake.clientSecret, fake.idToken, fake.accessToken, fake.refreshToken,
		code, flow.State, flow.Nonce, cookieValue, csrfValue, bearer.Token, inv.Secret,
		"alice@example.test", "Alice Private Name", "sub-private-alice",
		"Cookie", "Set-Cookie", csrfHeaderName, "Bearer ", "Basic ",
	}
	for _, stream := range []string{string(mutRaw), string(secRaw)} {
		for _, leak := range leaks {
			if leak != "" && strings.Contains(stream, leak) {
				t.Fatalf("audit stream leaked %q: %s", leak, stream)
			}
		}
	}
	for _, event := range []string{"auth.login.succeeded", "auth.login.failed", "session.created", "auth.logout", "invite.created", "invite.redeemed", "principal.created", "identity.linked", "oidc.provider.changed"} {
		if !strings.Contains(string(secRaw), `"`+event+`"`) {
			t.Errorf("security audit missing %q", event)
		}
	}
	if strings.Contains(string(secRaw), flow.CallbackURL) {
		t.Fatal("security audit recorded callback query/URL")
	}

	// Identity state and backup never contain IdP tokens, codes, invite
	// secret, cookie secret, or CSRF material.
	stateLeaks := []string{fake.clientSecret, fake.idToken, fake.accessToken, fake.refreshToken, code, flow.State, flow.Nonce, cookieValue, csrfValue, bearer.Token, inv.Secret}
	_ = filepath.WalkDir(filepath.Join(env.state, stateinventory.RootIdentity), func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if strings.HasSuffix(path, ".json") || strings.HasSuffix(path, ".jsonl") {
			raw, readErr := os.ReadFile(path)
			if readErr != nil {
				return nil
			}
			for _, leak := range stateLeaks {
				if leak != "" && strings.Contains(string(raw), leak) {
					t.Errorf("state file %s leaked %q", path, leak)
				}
			}
		}
		return nil
	})
	var backup bytes.Buffer
	if err := env.admin.Backup(&backup); err != nil {
		t.Fatalf("backup: %v", err)
	}
	files := backupFilesForTest(t, backup.Bytes())
	for _, want := range []string{"identity/providers/invite-idp.json", "identity/invites/" + inv.ID + ".json", "identity/links/" + links.Links[0].ID + ".json", "identity/principals/" + principalID + ".json"} {
		if _, ok := files[want]; !ok {
			t.Errorf("backup missing %q", want)
		}
	}
	for path, body := range files {
		for _, leak := range stateLeaks {
			if leak != "" && strings.Contains(string(body), leak) {
				t.Fatalf("backup entry %q leaked %q", path, leak)
			}
		}
	}
}

func TestOIDCJITDomainAndGroupReconciliation(t *testing.T) {
	adminUser := testAuthValue("compat", "jit", "5")
	adminPass := testAuthValue("compat", "jit", "pw", "6")
	env := newIdentityTestEnv(t, client.AuthModeRBAC, adminUser, adminPass)
	claims := defaultIDPClaims()
	claims["sub"] = "sub-jit-domain"
	fake := newFakeIDP(t, claims)
	seedTestProvider(t, env, fake, client.OIDCProvider{
		ID:                  "domain-idp",
		ProvisioningMode:    client.ProvisioningJITDomain,
		AllowedEmailDomains: []string{"example.test"},
	})

	// Unverified email fails closed.
	fake.update(func(f *fakeIDP) { f.claims["email_verified"] = false })
	if flow := performOIDCLogin(t, env, "domain-idp", ""); flow.CallbackStatus != http.StatusUnauthorized || flow.Cookie != nil {
		t.Fatalf("unverified email login = %+v", flow)
	}
	// Wrong domain fails closed.
	fake.update(func(f *fakeIDP) {
		f.claims["email_verified"] = true
		f.claims["email"] = "alice@other.test"
	})
	if flow := performOIDCLogin(t, env, "domain-idp", ""); flow.CallbackStatus != http.StatusUnauthorized || flow.Cookie != nil {
		t.Fatalf("wrong-domain login = %+v", flow)
	}
	st, _ := env.d.loadIdentityState()
	if len(st.principals) != 0 {
		t.Fatalf("failed jit-domain logins created principals: %d", len(st.principals))
	}
	// Allowed verified domain creates a minimal active principal with no roles.
	fake.update(func(f *fakeIDP) { f.claims["email"] = "alice@example.test" })
	flow := performOIDCLogin(t, env, "domain-idp", "")
	if flow.CallbackStatus != http.StatusFound || flow.Cookie == nil {
		t.Fatalf("jit-domain login failed: %+v", flow)
	}
	who, status := cookieWhoAmI(t, env, flow.Cookie)
	if status != http.StatusOK || who.ProviderID != "domain-idp" || len(who.Roles) != 0 {
		t.Fatalf("jit-domain whoami = %+v status=%d", who, status)
	}
	sec, _ := os.ReadFile(env.d.securityAuditLogPath())
	if !strings.Contains(string(sec), `"oidc.jit.created"`) {
		t.Fatal("security audit missing oidc.jit.created")
	}

	// JIT group provisioning with explicit group mapping; managed bindings
	// reconcile on login and manual bindings are untouched.
	groupEnv := newIdentityTestEnv(t, client.AuthModeRBAC, adminUser, adminPass)
	groupClaims := defaultIDPClaims()
	groupClaims["sub"] = "sub-jit-group"
	groupFake := newFakeIDP(t, groupClaims)
	seedTestProvider(t, groupEnv, groupFake, client.OIDCProvider{
		ID:               "group-idp",
		ProvisioningMode: client.ProvisioningJITGroup,
		GroupClaim:       "groups",
		GroupMappings: []client.GroupMapping{{
			Group: "eng", Role: client.RoleViewer, Scope: client.AccessScope{Workspace: "default"},
		}},
	})
	// Non-matching group fails provisioning.
	groupFake.update(func(f *fakeIDP) { f.claims["groups"] = []any{"other"} })
	if flow := performOIDCLogin(t, groupEnv, "group-idp", ""); flow.CallbackStatus != http.StatusUnauthorized || flow.Cookie != nil {
		t.Fatalf("non-matching group login = %+v", flow)
	}
	// Malformed group claim grants nothing and fails jit-group.
	groupFake.update(func(f *fakeIDP) { f.claims["groups"] = "eng" })
	if flow := performOIDCLogin(t, groupEnv, "group-idp", ""); flow.CallbackStatus != http.StatusUnauthorized || flow.Cookie != nil {
		t.Fatalf("malformed group claim login = %+v", flow)
	}
	groupFake.update(func(f *fakeIDP) { f.claims["groups"] = []any{"eng"} })
	flow = performOIDCLogin(t, groupEnv, "group-idp", "")
	if flow.CallbackStatus != http.StatusFound || flow.Cookie == nil {
		t.Fatalf("group jit login failed: %+v", flow)
	}
	who, _ = cookieWhoAmI(t, groupEnv, flow.Cookie)
	if len(who.Roles) != 1 || who.Roles[0].Role != client.RoleViewer || who.Roles[0].Scope.Workspace != "default" {
		t.Fatalf("group jit roles = %+v", who.Roles)
	}
	access, err := groupEnv.admin.GetWorkspaceAccess("default")
	if err != nil {
		t.Fatal(err)
	}
	var managedCount int
	for _, b := range access.Bindings {
		if b.PrincipalID == who.PrincipalID && b.ManagedBy == "provider:group-idp:group:eng" {
			managedCount++
		}
	}
	if managedCount != 1 {
		t.Fatalf("managed group binding count = %d, bindings=%+v", managedCount, access.Bindings)
	}
	// Add a manual binding for the same principal.
	version := access.Version
	manual := append(append([]client.AccessBinding(nil), access.Bindings...), client.AccessBinding{
		PrincipalID: who.PrincipalID, Role: client.RoleViewer, Scope: client.AccessScope{Workspace: "default"},
	})
	if _, err := groupEnv.admin.PutWorkspaceAccess("default", client.WorkspaceAccessUpdate{ExpectedVersion: &version, Bindings: manual}); err != nil {
		t.Fatalf("add manual binding: %v", err)
	}
	// Re-login with same group keeps existing managed binding (idempotent) and
	// preserves the manual binding.
	flow = performOIDCLogin(t, groupEnv, "group-idp", "")
	if flow.CallbackStatus != http.StatusFound {
		t.Fatalf("group re-login failed: %+v", flow)
	}
	access, _ = groupEnv.admin.GetWorkspaceAccess("default")
	manualCount := 0
	managedCount = 0
	for _, b := range access.Bindings {
		if b.PrincipalID != who.PrincipalID {
			continue
		}
		if strings.HasPrefix(b.ManagedBy, "provider:group-idp:group:") {
			managedCount++
		} else {
			manualCount++
		}
	}
	if manualCount != 1 || managedCount != 1 {
		t.Fatalf("after idempotent login manual=%d managed=%d bindings=%+v", manualCount, managedCount, access.Bindings)
	}
	// Group removal reconciles away the managed binding but keeps manual.
	groupFake.update(func(f *fakeIDP) { f.claims["groups"] = []any{} })
	flow = performOIDCLogin(t, groupEnv, "group-idp", "")
	if flow.CallbackStatus != http.StatusFound {
		t.Fatalf("group removal login failed: %+v", flow)
	}
	access, _ = groupEnv.admin.GetWorkspaceAccess("default")
	manualCount, managedCount = 0, 0
	for _, b := range access.Bindings {
		if b.PrincipalID != who.PrincipalID {
			continue
		}
		if strings.HasPrefix(b.ManagedBy, "provider:group-idp:group:") {
			managedCount++
		} else {
			manualCount++
		}
	}
	if manualCount != 1 || managedCount != 0 {
		t.Fatalf("after group removal manual=%d managed=%d bindings=%+v", manualCount, managedCount, access.Bindings)
	}
	sec, _ = os.ReadFile(groupEnv.d.securityAuditLogPath())
	if !strings.Contains(string(sec), `"access.group.reconciled"`) {
		t.Fatal("security audit missing access.group.reconciled")
	}
	// Provider disable revokes sessions and removes managed bindings.
	groupFake.update(func(f *fakeIDP) { f.claims["groups"] = []any{"eng"} })
	flow = performOIDCLogin(t, groupEnv, "group-idp", "")
	if flow.CallbackStatus != http.StatusFound || flow.Cookie == nil {
		t.Fatalf("group restore login failed: %+v", flow)
	}
	prov, err := groupEnv.admin.GetOIDCProvider("group-idp")
	if err != nil {
		t.Fatal(err)
	}
	prov.Enabled = false
	if _, err := groupEnv.admin.UpdateOIDCProvider("group-idp", prov); err != nil {
		t.Fatalf("disable provider: %v", err)
	}
	if _, status := cookieWhoAmI(t, groupEnv, flow.Cookie); status != http.StatusUnauthorized {
		t.Fatalf("provider disable did not revoke cookie session: status=%d", status)
	}
	access, _ = groupEnv.admin.GetWorkspaceAccess("default")
	for _, b := range access.Bindings {
		if b.PrincipalID == who.PrincipalID && strings.HasPrefix(b.ManagedBy, "provider:group-idp:group:") {
			t.Fatalf("provider disable left managed binding: %+v", b)
		}
	}
}

func TestOIDCFailClosedValidationMatrixAndJWKSRotation(t *testing.T) {
	adminUser := testAuthValue("compat", "matrix", "5")
	adminPass := testAuthValue("compat", "matrix", "pw", "6")
	env := newIdentityTestEnv(t, client.AuthModeRBAC, adminUser, adminPass)
	claims := defaultIDPClaims()
	claims["sub"] = "sub-matrix"
	fake := newFakeIDP(t, claims)
	seedTestProvider(t, env, fake, client.OIDCProvider{
		ID:                  "matrix-idp",
		ProvisioningMode:    client.ProvisioningJITDomain,
		AllowedEmailDomains: []string{"example.test"},
	})
	expectDenied := func(t *testing.T, label string) {
		t.Helper()
		flow := performOIDCLogin(t, env, "matrix-idp", "")
		if flow.CallbackStatus != http.StatusUnauthorized || flow.Cookie != nil {
			t.Fatalf("%s: callback status=%d cookie=%v, want 401 no cookie", label, flow.CallbackStatus, flow.Cookie != nil)
		}
	}
	resetFake := func() {
		fake.update(func(f *fakeIDP) {
			f.overrideNonce = ""
			f.overrideIssuer = ""
			f.overrideAud = ""
			f.overrideAzp = ""
			f.expOffset = 0
			f.nbfOffset = 0
			f.iatOffset = 0
			f.alg = ""
			f.badSignature = false
			f.omitKid = false
			f.signKid = ""
			f.signKey = nil
			f.jwksStatus = 0
			f.discoveryStatus = 0
			f.tokenStatus = 0
		})
	}

	cases := []struct {
		name string
		set  func(*fakeIDP)
	}{
		{"nonce mismatch", func(f *fakeIDP) { f.overrideNonce = "wrong-nonce" }},
		{"issuer mismatch", func(f *fakeIDP) { f.overrideIssuer = "https://evil.example.test" }},
		{"audience mismatch", func(f *fakeIDP) { f.overrideAud = "other-client" }},
		{"azp mismatch", func(f *fakeIDP) { f.overrideAzp = "other-client" }},
		{"expired token", func(f *fakeIDP) { f.expOffset = -3600 }},
		{"future nbf", func(f *fakeIDP) { f.nbfOffset = 3600 }},
		{"future iat", func(f *fakeIDP) { f.iatOffset = 3600 }},
		{"alg none", func(f *fakeIDP) { f.alg = "none" }},
		{"alg HS256", func(f *fakeIDP) { f.alg = "HS256" }},
		{"bad signature", func(f *fakeIDP) { f.badSignature = true }},
		{"missing kid", func(f *fakeIDP) { f.omitKid = true }},
		{"unknown kid", func(f *fakeIDP) {
			rogue, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
			if err != nil {
				f.t.Fatal(err)
			}
			f.signKey = rogue
			f.signKid = "rogue-kid"
		}},
		{"token endpoint error", func(f *fakeIDP) { f.tokenStatus = http.StatusBadRequest }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resetFake()
			fake.update(tc.set)
			expectDenied(t, tc.name)
			resetFake()
		})
	}

	// Invalid state/missing code callback and PKCE tampering fail closed.
	resetFake()
	hc := noRedirectHTTP()
	loginResp, err := hc.Get(env.server.URL + "/auth/login/matrix-idp")
	if err != nil {
		t.Fatal(err)
	}
	loginLoc := loginResp.Header.Get("Location")
	drainClose(loginResp)
	authURL, _ := url.Parse(loginLoc)
	badStateResp, _ := hc.Get(env.server.URL + "/auth/callback?state=bogus-state&code=bogus-code")
	if badStateResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("bad state status=%d, want 401", badStateResp.StatusCode)
	}
	drainClose(badStateResp)
	authResp, err := hc.Get(authURL.String())
	if err != nil {
		t.Fatal(err)
	}
	callbackURL := authResp.Header.Get("Location")
	drainClose(authResp)
	// Tamper with the stored PKCE verifier so the provider rejects the
	// exchange.
	state := authURL.Query().Get("state")
	env.d.oidcMu.Lock()
	env.d.oidcTx[state].Verifier = newPKCEVerifier()
	env.d.oidcMu.Unlock()
	cbResp, _ := hc.Get(callbackURL)
	if cbResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("pkce tamper status=%d, want 401", cbResp.StatusCode)
	}
	drainClose(cbResp)

	// Discovery outage fails closed for new logins and is audited.
	resetFake()
	fake.update(func(f *fakeIDP) { f.discoveryStatus = http.StatusInternalServerError })
	env.d.invalidateOIDCCaches("matrix-idp")
	resp, _ := hc.Get(env.server.URL + "/auth/login/matrix-idp")
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("discovery outage login status=%d, want 503", resp.StatusCode)
	}
	drainClose(resp)
	sec, _ := os.ReadFile(env.d.securityAuditLogPath())
	if !strings.Contains(string(sec), `"oidc.discovery.failed"`) {
		t.Fatal("security audit missing oidc.discovery.failed")
	}
	resetFake()

	// Happy path creates the link and session; open redirects are neutralized.
	flow := performOIDCLogin(t, env, "matrix-idp", "?redirect=%2F%2Fevil.example")
	if flow.CallbackStatus != http.StatusFound || flow.Cookie == nil {
		t.Fatalf("happy login failed: %+v", flow)
	}
	if flow.RedirectLocation != "/" {
		t.Fatalf("open redirect not neutralized: %q", flow.RedirectLocation)
	}
	// Second open-redirect shape (absolute URL) also falls back to "/".
	if flow := performOIDCLogin(t, env, "matrix-idp", "?redirect="+url.QueryEscape("https://evil.example/x")); flow.CallbackStatus != http.StatusFound || flow.RedirectLocation != "/" {
		t.Fatalf("absolute open redirect not neutralized: %+v", flow)
	}

	// JWKS rotation: an unknown kid triggers a bounded refresh and succeeds.
	fake.rotateKey()
	flow = performOIDCLogin(t, env, "matrix-idp", "")
	if flow.CallbackStatus != http.StatusFound || flow.Cookie == nil {
		t.Fatalf("rotated JWKS login failed: %+v", flow)
	}
	// A JWKS outage during unknown-kid refresh fails closed and is audited.
	fake.rotateKey()
	fake.update(func(f *fakeIDP) { f.jwksStatus = http.StatusInternalServerError })
	env.d.oidcMu.Lock()
	if cache := env.d.oidcJWKS["matrix-idp"]; cache != nil {
		cache.LastUnknownAt = time.Now().Add(-time.Minute)
	}
	env.d.oidcMu.Unlock()
	flow = performOIDCLogin(t, env, "matrix-idp", "")
	if flow.CallbackStatus != http.StatusUnauthorized || flow.Cookie != nil {
		t.Fatalf("jwks outage login = %+v", flow)
	}
	sec, _ = os.ReadFile(env.d.securityAuditLogPath())
	if !strings.Contains(string(sec), `"oidc.jwks.failed"`) {
		t.Fatal("security audit missing oidc.jwks.failed")
	}
}

func TestCookieCSRFOriginAttributesAndCookieSessionRotation(t *testing.T) {
	adminUser := testAuthValue("compat", "csrf", "5")
	adminPass := testAuthValue("compat", "csrf", "pw", "6")
	env := newIdentityTestEnv(t, client.AuthModeRBAC, adminUser, adminPass)
	fake := newFakeIDP(t, defaultIDPClaims())
	seedTestProvider(t, env, fake, client.OIDCProvider{
		ID:                  "csrf-idp",
		ProvisioningMode:    client.ProvisioningJITDomain,
		AllowedEmailDomains: []string{"example.test"},
	})
	flow := performOIDCLogin(t, env, "csrf-idp", "")
	if flow.CallbackStatus != http.StatusFound || flow.Cookie == nil {
		t.Fatalf("login failed: %+v", flow)
	}
	ck := flow.Cookie
	if ck.Name != cookieNamePlain || !ck.HttpOnly || ck.SameSite != http.SameSiteLaxMode || ck.Path != "/" || ck.Secure {
		t.Fatalf("loopback cookie attributes = %+v", ck)
	}
	if got := flow.CallbackHeaders.Get("Cache-Control"); !strings.Contains(got, "no-store") {
		t.Fatalf("callback missing no-store: %q", got)
	}
	who, status := cookieWhoAmI(t, env, ck)
	if status != http.StatusOK || who.AuthMethod != "cookie" || who.SessionID == "" || who.ProviderID != "csrf-idp" {
		t.Fatalf("cookie whoami = %+v status=%d", who, status)
	}
	csrf := fetchCSRF(t, env, ck)

	// GET /api/v1/auth/csrf is cookie-session only.
	if resp, body := cookieRequest(t, env, http.MethodGet, "/api/v1/auth/csrf", nil, "", map[string]string{"Authorization": "Bearer " + serviceTokenPrefix + "invalid_invalid"}); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("csrf with invalid bearer status=%d body=%s", resp.StatusCode, body)
	}

	unsafeCases := []struct {
		name    string
		headers map[string]string
		status  int
		reason  string
	}{
		{"missing origin", map[string]string{csrfHeaderName: csrf.CSRFToken}, http.StatusForbidden, "missing_origin"},
		{"missing csrf", map[string]string{"Origin": env.server.URL}, http.StatusForbidden, "csrf_missing"},
		{"wrong csrf", map[string]string{"Origin": env.server.URL, csrfHeaderName: "wrong-csrf-token"}, http.StatusForbidden, "csrf_mismatch"},
		{"origin mismatch", map[string]string{"Origin": "http://evil.example", csrfHeaderName: csrf.CSRFToken}, http.StatusForbidden, "origin_mismatch"},
		{"origin null", map[string]string{"Origin": "null", csrfHeaderName: csrf.CSRFToken}, http.StatusForbidden, "origin_null"},
		{"cross-site fetch", map[string]string{"Sec-Fetch-Site": "cross-site", csrfHeaderName: csrf.CSRFToken}, http.StatusForbidden, "cross_site"},
		{"cookie plus invalid bearer", map[string]string{"Authorization": "Bearer " + serviceTokenPrefix + "invalid_invalid", "Origin": env.server.URL, csrfHeaderName: csrf.CSRFToken}, http.StatusUnauthorized, "conflicting_credentials"},
	}
	for _, tc := range unsafeCases {
		t.Run(tc.name, func(t *testing.T) {
			resp, body := cookieRequest(t, env, http.MethodPost, "/api/v1/auth/sessions", ck, "", tc.headers)
			if resp.StatusCode != tc.status {
				t.Fatalf("%s status=%d body=%s, want %d", tc.name, resp.StatusCode, body, tc.status)
			}
		})
	}
	sec, _ := os.ReadFile(env.d.securityAuditLogPath())
	for _, reason := range []string{"missing_origin", "csrf_missing", "csrf_mismatch", "origin_mismatch", "origin_null", "cross_site"} {
		if !strings.Contains(string(sec), `"`+reason+`"`) {
			t.Errorf("security audit missing csrf denial reason %q", reason)
		}
	}
	if strings.Contains(string(sec), csrf.CSRFToken) || strings.Contains(string(sec), ck.Value) {
		t.Fatal("security audit leaked CSRF or cookie token")
	}

	// Same-origin + correct CSRF succeeds; Sec-Fetch-Site same-origin also
	// satisfies origin validation.
	resp, body := cookieRequest(t, env, http.MethodPost, "/api/v1/auth/sessions", ck, "", map[string]string{
		"Origin": env.server.URL, csrfHeaderName: csrf.CSRFToken, "Content-Type": "application/json",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("valid csrf session create status=%d body=%s", resp.StatusCode, body)
	}
	var created client.LocalSession
	if err := json.Unmarshal([]byte(body), &created); err != nil || !strings.HasPrefix(created.Token, sessionTokenPrefix) {
		t.Fatalf("created bearer session = %s err=%v", body, err)
	}
	resp, body = cookieRequest(t, env, http.MethodPost, "/api/v1/auth/sessions", ck, "", map[string]string{
		"Sec-Fetch-Site": "same-origin", csrfHeaderName: csrf.CSRFToken, "Content-Type": "application/json",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("Sec-Fetch-Site same-origin status=%d body=%s", resp.StatusCode, body)
	}
	// Bearer clients are exempt from CSRF and same-origin.
	resp, body = cookieRequest(t, env, http.MethodPost, "/api/v1/auth/sessions", nil, "", map[string]string{
		"Authorization": "Bearer " + created.Token,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("bearer session create without CSRF status=%d body=%s", resp.StatusCode, body)
	}

	// GET does not mutate state and requires no CSRF token.
	resp, _ = cookieRequest(t, env, http.MethodGet, "/api/v1/auth/whoami", ck, "", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("cookie GET whoami status=%d", resp.StatusCode)
	}
	// GET never logs out a cookie session.
	beforeWho, _ := cookieWhoAmI(t, env, ck)
	getLogout, _ := cookieRequest(t, env, http.MethodGet, "/auth/logout", ck, "", nil)
	if getLogout.StatusCode == http.StatusOK {
		t.Fatal("GET /auth/logout accepted")
	}
	if afterWho, status := cookieWhoAmI(t, env, ck); status != http.StatusOK || afterWho.SessionID != beforeWho.SessionID {
		t.Fatalf("GET /auth/logout mutated session: status=%d", status)
	}

	// Cookie session rotation reissues the cookie and CSRF token atomically.
	resp, body = cookieRequest(t, env, http.MethodPost, "/api/v1/auth/sessions/"+who.SessionID+"/rotate", ck, "", map[string]string{
		"Origin": env.server.URL, csrfHeaderName: csrf.CSRFToken,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("cookie rotate status=%d body=%s", resp.StatusCode, body)
	}
	var rot client.RotateSessionResult
	if err := json.Unmarshal([]byte(body), &rot); err != nil {
		t.Fatal(err)
	}
	if rot.Token != "" || rot.ID != who.SessionID || rot.Version != 2 {
		t.Fatalf("cookie rotate result = %+v", rot)
	}
	var newCookie *http.Cookie
	for _, c := range resp.Cookies() {
		if c.Name == cookieNamePlain || c.Name == cookieNameSecure {
			newCookie = c
		}
	}
	if newCookie == nil || newCookie.Value == "" || newCookie.Value == ck.Value {
		t.Fatalf("rotation did not reissue cookie: %+v", newCookie)
	}
	if _, status := cookieWhoAmI(t, env, ck); status != http.StatusUnauthorized {
		t.Fatalf("old cookie after rotation status=%d, want 401", status)
	}
	if got, status := cookieWhoAmI(t, env, newCookie); status != http.StatusOK || got.SessionID != who.SessionID {
		t.Fatalf("new cookie after rotation status=%d", status)
	}
	// Old CSRF token no longer works after rotation; new one does.
	resp, _ = cookieRequest(t, env, http.MethodPost, "/api/v1/auth/sessions", newCookie, "", map[string]string{
		"Origin": env.server.URL, csrfHeaderName: csrf.CSRFToken,
	})
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("old CSRF after rotation status=%d, want 403", resp.StatusCode)
	}
	newCSRF := fetchCSRF(t, env, newCookie)

	// Browser logout revokes locally and clears the cookie; bearer logout also
	// revokes the current bearer session.
	resp, _ = cookieRequest(t, env, http.MethodPost, "/auth/logout", newCookie, "", map[string]string{
		"Origin": env.server.URL, csrfHeaderName: newCSRF.CSRFToken,
	})
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("browser logout status=%d", resp.StatusCode)
	}
	cleared := false
	for _, c := range resp.Cookies() {
		if c.Name == cookieNamePlain && c.MaxAge < 0 && c.Value == "" {
			cleared = true
		}
	}
	if !cleared {
		t.Fatalf("browser logout did not clear cookie: %v", resp.Header.Values("Set-Cookie"))
	}
	if _, status := cookieWhoAmI(t, env, newCookie); status != http.StatusUnauthorized {
		t.Fatalf("logged-out cookie status=%d, want 401", status)
	}
	// Read-only POST exemption sanity: promotion same-origin helper remains
	// independent; Bearer logout is CSRF-exempt.
	bearerClient := client.New(env.addr, client.WithBearerToken(created.Token))
	if err := bearerClient.Logout(); err != nil {
		t.Fatalf("bearer logout: %v", err)
	}
	if status := clientStatus(t, bearerClient, func() error { _, err := bearerClient.WhoAmI(); return err }); status != http.StatusUnauthorized {
		t.Fatalf("bearer after logout status=%d, want 401", status)
	}
}

func TestOIDCLinkUnlinkDeleteNoResurrectionAndProviderDelete(t *testing.T) {
	adminUser := testAuthValue("compat", "link", "5")
	adminPass := testAuthValue("compat", "link", "pw", "6")
	env := newIdentityTestEnv(t, client.AuthModeRBAC, adminUser, adminPass)
	claims := defaultIDPClaims()
	claims["sub"] = "sub-link-target"
	fake := newFakeIDP(t, claims)
	provCfg := client.OIDCProvider{
		ID:                  "link-idp",
		ProvisioningMode:    client.ProvisioningJITDomain,
		AllowedEmailDomains: []string{"example.test"},
	}
	seedTestProvider(t, env, fake, provCfg)
	flow := performOIDCLogin(t, env, "link-idp", "")
	if flow.CallbackStatus != http.StatusFound || flow.Cookie == nil {
		t.Fatalf("login failed: %+v", flow)
	}
	who, _ := cookieWhoAmI(t, env, flow.Cookie)
	links, err := env.admin.ListPrincipalIdentities(who.PrincipalID)
	if err != nil || len(links.Links) != 1 {
		t.Fatalf("links = %+v err=%v", links, err)
	}
	linkID := links.Links[0].ID

	// Unlink revokes sessions for the link and prevents silent relinking.
	if err := env.admin.UnlinkPrincipalIdentity(who.PrincipalID, linkID); err != nil {
		t.Fatalf("unlink: %v", err)
	}
	if _, status := cookieWhoAmI(t, env, flow.Cookie); status != http.StatusUnauthorized {
		t.Fatalf("unlink did not revoke session: %d", status)
	}
	if flow := performOIDCLogin(t, env, "link-idp", ""); flow.CallbackStatus != http.StatusUnauthorized || flow.Cookie != nil {
		t.Fatalf("unlinked subject silently relinked: %+v", flow)
	}

	// Delete the principal: tombstone link prevents JIT resurrection; restore
	// is explicit and clears the tombstone.
	// Recreate a fresh linked subject for deletion semantics.
	claims2 := defaultIDPClaims()
	claims2["sub"] = "sub-delete-target"
	fake.update(func(f *fakeIDP) { f.claims = claims2 })
	flow = performOIDCLogin(t, env, "link-idp", "")
	if flow.CallbackStatus != http.StatusFound || flow.Cookie == nil {
		t.Fatalf("delete-target login failed: %+v", flow)
	}
	who2, _ := cookieWhoAmI(t, env, flow.Cookie)
	if _, err := env.admin.DeletePrincipal(who2.PrincipalID); err != nil {
		t.Fatalf("delete OIDC principal: %v", err)
	}
	if _, status := cookieWhoAmI(t, env, flow.Cookie); status != http.StatusUnauthorized {
		t.Fatalf("deleted principal session status=%d, want 401", status)
	}
	// Deleted subject must not be silently resurrected by JIT login.
	if flow := performOIDCLogin(t, env, "link-idp", ""); flow.CallbackStatus != http.StatusUnauthorized || flow.Cookie != nil {
		t.Fatalf("deleted subject resurrected by JIT: %+v", flow)
	}
	st, _ := env.d.loadIdentityState()
	activeForSubject := 0
	for _, p := range st.principals {
		if p.Status == client.PrincipalStatusActive && p.LifecycleState != client.LifecycleStateDeleted {
			activeForSubject++
		}
	}
	if activeForSubject != 1 { // only the earlier unlinked principal remains active
		t.Fatalf("active principals after deleted-subject JIT = %d, want 1", activeForSubject)
	}
	// Explicit admin restore re-enables the tombstoned identity.
	if _, err := env.admin.RestorePrincipal(who2.PrincipalID); err != nil {
		t.Fatalf("restore deleted OIDC principal: %v", err)
	}
	flow = performOIDCLogin(t, env, "link-idp", "")
	if flow.CallbackStatus != http.StatusFound || flow.Cookie == nil {
		t.Fatalf("restored subject login failed: %+v", flow)
	}
	who3, _ := cookieWhoAmI(t, env, flow.Cookie)
	if who3.PrincipalID != who2.PrincipalID {
		t.Fatalf("restored subject bound to %q, want %q", who3.PrincipalID, who2.PrincipalID)
	}

	// Provider delete revokes sessions and tombstones links so a recreated
	// provider cannot silently re-adopt the same subject.
	if err := env.admin.DeleteOIDCProvider("link-idp"); err != nil {
		t.Fatalf("delete provider: %v", err)
	}
	if _, status := cookieWhoAmI(t, env, flow.Cookie); status != http.StatusUnauthorized {
		t.Fatalf("provider delete did not revoke session: %d", status)
	}
	seedTestProvider(t, env, fake, provCfg)
	if flow := performOIDCLogin(t, env, "link-idp", ""); flow.CallbackStatus != http.StatusUnauthorized || flow.Cookie != nil {
		t.Fatalf("deleted provider link resurrected subject: %+v", flow)
	}
	sec, _ := os.ReadFile(env.d.securityAuditLogPath())
	for _, event := range []string{"identity.unlinked", "principal.deleted", "principals.identities", "oidc.provider.changed"} {
		if event == "principals.identities" {
			continue
		}
		if !strings.Contains(string(sec), `"`+event+`"`) {
			t.Errorf("security audit missing %q", event)
		}
	}
}
