package cli

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"

	"sandman/client"
)

type identityFake struct {
	mu         sync.Mutex
	lastAuth   string
	accessVer  int
	bindings   []client.AccessBinding
	instance   []client.InstanceBinding
	principals map[string]client.Principal
	tokens     map[string]client.ServiceToken
	lastReq    ANYJSON
}

type ANYJSON map[string]any

func newIdentityFake() *identityFake {
	return &identityFake{
		accessVer:  3,
		principals: map[string]client.Principal{},
		tokens:     map[string]client.ServiceToken{},
	}
}

func (f *identityFake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lastAuth = r.Header.Get("Authorization")
	if f.lastAuth == "" {
		w.WriteHeader(http.StatusUnauthorized)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "unauthorized", "code": "unauthorized"})
		return
	}
	p := r.URL.Path
	var body map[string]any
	if r.Body != nil && (r.Method == "POST" || r.Method == "PUT") {
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.lastReq = body
	}
	switch {
	case r.Method == "GET" && p == "/api/v1/auth/sessions":
		_ = json.NewEncoder(w).Encode(client.SessionList{SchemaVersion: 1, Sessions: []client.SessionInfo{{ID: "ses_cli", PrincipalID: "prn_cli", AuthMethod: "session", CreatedAt: "2026-01-01T00:00:00Z", ExpiresAt: "2030-01-01T00:00:00Z", Current: true}}})
	case r.Method == "DELETE" && p == "/api/v1/auth/sessions":
		_ = json.NewEncoder(w).Encode(map[string]string{"ok": "true"})
	case r.Method == "POST" && strings.HasPrefix(p, "/api/v1/auth/sessions/") && strings.HasSuffix(p, "/rotate"):
		id := strings.TrimSuffix(strings.TrimPrefix(p, "/api/v1/auth/sessions/"), "/rotate")
		_ = json.NewEncoder(w).Encode(client.RotateSessionResult{SchemaVersion: 1, Token: "fixture-rotated-session-token", SessionInfo: client.SessionInfo{ID: id, PrincipalID: "prn_cli", AuthMethod: "session", Version: 2}})
	case r.Method == "GET" && p == "/api/v1/auth/whoami":
		_ = json.NewEncoder(w).Encode(client.WhoAmI{
			SchemaVersion: 1, AuthMode: client.AuthModeRBAC, PrincipalID: "prn_cli", Kind: "service",
			Name: "cli-svc", AuthMethod: "token",
			Roles: []client.RoleSummary{{Role: client.RoleViewer, Scope: client.AccessScope{Workspace: "ml"}}},
		})
	case r.Method == "POST" && p == "/api/v1/auth/sessions":
		_ = json.NewEncoder(w).Encode(client.LocalSession{SchemaVersion: 1, ID: "ses_cli", Token: "fixture-session-token", PrincipalID: "prn_cli", ExpiresAt: "2030-01-01T00:00:00Z"})
	case r.Method == "DELETE" && strings.HasPrefix(p, "/api/v1/auth/sessions/"):
		_ = json.NewEncoder(w).Encode(map[string]string{"ok": "true"})
	case r.Method == "GET" && p == "/api/v1/instance/access":
		_ = json.NewEncoder(w).Encode(client.InstanceAccess{SchemaVersion: 1, Version: f.accessVer, Bindings: f.instance})
	case r.Method == "POST" && p == "/api/v1/instance/access":
		b := client.InstanceBinding{ID: "bnd_inst", PrincipalID: body["principalId"].(string), Role: body["role"].(string), CreatedAt: "2026-01-01T00:00:00Z"}
		f.instance = append(f.instance, b)
		_ = json.NewEncoder(w).Encode(b)
	case r.Method == "DELETE" && strings.HasPrefix(p, "/api/v1/instance/access/"):
		_ = json.NewEncoder(w).Encode(map[string]string{"ok": "true"})
	case r.Method == "GET" && strings.HasSuffix(p, "/access"):
		ws := strings.TrimSuffix(strings.TrimPrefix(p, "/api/v1/workspaces/"), "/access")
		out := client.WorkspaceAccess{SchemaVersion: 1, Version: f.accessVer, Workspace: ws, Bindings: f.bindings}
		_ = json.NewEncoder(w).Encode(out)
	case r.Method == "PUT" && strings.HasSuffix(p, "/access"):
		ws := strings.TrimSuffix(strings.TrimPrefix(p, "/api/v1/workspaces/"), "/access")
		raw, _ := json.Marshal(body["bindings"])
		var bindings []client.AccessBinding
		_ = json.Unmarshal(raw, &bindings)
		for i := range bindings {
			bindings[i].ID = "bnd_ws_" + bindings[i].Role
			bindings[i].CreatedAt = "2026-01-01T00:00:00Z"
		}
		f.bindings = bindings
		f.accessVer++
		if ev, ok := body["expectedVersion"].(float64); !ok || int(ev) != f.accessVer-1 {
			w.WriteHeader(http.StatusConflict)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "version conflict", "code": "access_version_conflict"})
			return
		}
		_ = json.NewEncoder(w).Encode(client.WorkspaceAccess{SchemaVersion: 1, Version: f.accessVer, Workspace: ws, Bindings: bindings})
	case r.Method == "POST" && p == "/api/v1/service-accounts":
		pr := client.Principal{ID: "prn_svc_cli", Kind: client.PrincipalKindService, Name: body["name"].(string), Status: client.PrincipalStatusActive}
		f.principals[pr.ID] = pr
		_ = json.NewEncoder(w).Encode(pr)
	case r.Method == "GET" && p == "/api/v1/service-accounts":
		list := client.PrincipalList{SchemaVersion: 1}
		for _, pr := range f.principals {
			list.Principals = append(list.Principals, pr)
		}
		_ = json.NewEncoder(w).Encode(list)
	case r.Method == "POST" && strings.HasSuffix(p, "/tokens"):
		acct := strings.TrimSuffix(strings.TrimPrefix(p, "/api/v1/service-accounts/"), "/tokens")
		tok := client.ServiceTokenCreateResult{SchemaVersion: 1, Token: "fixture-token-plaintext", ServiceToken: client.ServiceToken{ID: "tok_cli", Prefix: "smn_tok_cli", PrincipalID: acct, Label: "ci"}}
		_ = json.NewEncoder(w).Encode(tok)
	case r.Method == "GET" && strings.HasSuffix(p, "/tokens"):
		_ = json.NewEncoder(w).Encode(client.ServiceTokenList{SchemaVersion: 1, Tokens: []client.ServiceToken{{ID: "tok_cli", Prefix: "smn_tok_cli", PrincipalID: "prn_svc_cli", Label: "ci"}}})
	case r.Method == "DELETE" && strings.Contains(p, "/tokens/") && !strings.HasSuffix(p, "/rotate"):
		_ = json.NewEncoder(w).Encode(map[string]string{"ok": "true"})
	case r.Method == "POST" && strings.HasSuffix(p, "/rotate"):
		tok := client.ServiceTokenCreateResult{SchemaVersion: 1, Token: "fixture-rotated-token", ServiceToken: client.ServiceToken{ID: "tok_new", Prefix: "smn_tok_new", PrincipalID: "prn_svc_cli"}, ReplacedTokenID: "tok_cli"}
		_ = json.NewEncoder(w).Encode(tok)
	case r.Method == "POST" && p == "/api/v1/principals":
		pr := client.Principal{ID: "prn_user_cli", Kind: client.PrincipalKindOperator, Name: body["name"].(string), Status: client.PrincipalStatusActive}
		f.principals[pr.ID] = pr
		_ = json.NewEncoder(w).Encode(pr)
	case r.Method == "GET" && p == "/api/v1/principals":
		_ = json.NewEncoder(w).Encode(client.PrincipalList{SchemaVersion: 1, Principals: []client.Principal{{ID: "prn_user_cli", Kind: "operator", Name: "alice", Status: "active"}}})
	case r.Method == "POST" && strings.HasSuffix(p, "/password"):
		_ = json.NewEncoder(w).Encode(map[string]string{"ok": "true"})
	case r.Method == "POST" && (strings.HasSuffix(p, "/suspend") || strings.HasSuffix(p, "/restore") || strings.HasSuffix(p, "/delete")):
		state := client.LifecycleStateSuspended
		if strings.HasSuffix(p, "/restore") {
			state = client.LifecycleStateActive
		} else if strings.HasSuffix(p, "/delete") {
			state = client.LifecycleStateDeleted
		}
		parts := strings.Split(strings.TrimPrefix(p, "/api/v1/principals/"), "/")
		_ = json.NewEncoder(w).Encode(client.Principal{ID: parts[0], Kind: client.PrincipalKindOperator, Name: "alice", Status: client.PrincipalStatusActive, LifecycleState: state})
	case r.Method == "GET" && strings.HasPrefix(p, "/api/v1/principals/") && strings.HasSuffix(p, "/identities"):
		id := strings.TrimSuffix(strings.TrimPrefix(p, "/api/v1/principals/"), "/identities")
		_ = json.NewEncoder(w).Encode(client.IdentityLinkList{SchemaVersion: 1, Links: []client.IdentityLink{{ID: "lnk_cli", PrincipalID: id, ProviderID: "idp", Issuer: "https://idp.test", Subject: "sub-1"}}})
	case r.Method == "DELETE" && strings.HasPrefix(p, "/api/v1/principals/") && strings.Contains(p, "/identities/"):
		_ = json.NewEncoder(w).Encode(map[string]string{"ok": "true"})
	case r.Method == "POST" && p == "/api/v1/invites":
		_ = json.NewEncoder(w).Encode(client.InviteCreateResult{SchemaVersion: 1, Secret: "fixture-invite-secret", Invite: client.Invite{ID: "inv_cli", TargetKind: client.InviteTargetLocal, TargetUsername: "carol", ExpiresAt: "2030-01-01T00:00:00Z"}})
	case r.Method == "GET" && p == "/api/v1/invites":
		_ = json.NewEncoder(w).Encode(client.InviteList{SchemaVersion: 1, Invites: []client.Invite{{ID: "inv_cli", TargetKind: client.InviteTargetLocal, TargetUsername: "carol", ExpiresAt: "2030-01-01T00:00:00Z"}}})
	case r.Method == "DELETE" && strings.HasPrefix(p, "/api/v1/invites/"):
		_ = json.NewEncoder(w).Encode(map[string]string{"ok": "true"})
	case r.Method == "POST" && strings.HasPrefix(p, "/api/v1/invites/") && strings.HasSuffix(p, "/redeem"):
		_ = json.NewEncoder(w).Encode(client.InviteRedeemResult{SchemaVersion: 1, Principal: client.Principal{ID: "prn_carol", Kind: client.PrincipalKindOperator, Name: "carol", Status: client.PrincipalStatusActive, LifecycleState: client.LifecycleStateActive}})
	case r.Method == "POST" && p == "/api/v1/auth/providers":
		var pv client.OIDCProvider
		raw, _ := json.Marshal(body)
		_ = json.Unmarshal(raw, &pv)
		if pv.ID == "" {
			pv.ID = "idp_cli"
		}
		_ = json.NewEncoder(w).Encode(pv)
	case r.Method == "GET" && p == "/api/v1/auth/providers":
		_ = json.NewEncoder(w).Encode(client.OIDCProviderList{SchemaVersion: 1, Providers: []client.OIDCProvider{{ID: "idp_cli", Name: "CLI IdP", Enabled: true, ProvisioningMode: client.ProvisioningInviteOnly, IssuerURL: "https://idp.test", ClientID: "client"}}})
	case r.Method == "GET" && strings.HasPrefix(p, "/api/v1/auth/providers/"):
		id := strings.TrimPrefix(p, "/api/v1/auth/providers/")
		_ = json.NewEncoder(w).Encode(client.OIDCProvider{ID: id, Name: "CLI IdP", Enabled: true, ProvisioningMode: client.ProvisioningInviteOnly, IssuerURL: "https://idp.test", ClientID: "client"})
	case r.Method == "PUT" && strings.HasPrefix(p, "/api/v1/auth/providers/"):
		var pv client.OIDCProvider
		raw, _ := json.Marshal(body)
		_ = json.Unmarshal(raw, &pv)
		if pv.ID == "" {
			pv.ID = strings.TrimPrefix(p, "/api/v1/auth/providers/")
		}
		_ = json.NewEncoder(w).Encode(pv)
	case r.Method == "DELETE" && strings.HasPrefix(p, "/api/v1/auth/providers/"):
		_ = json.NewEncoder(w).Encode(map[string]string{"ok": "true"})
	default:
		w.WriteHeader(http.StatusNotFound)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "no such route " + r.Method + " " + p})
	}
}

func runIdentityCLI(t *testing.T, f *identityFake, args ...string) (string, string, int) {
	t.Helper()
	ts := httptest.NewServer(f)
	defer ts.Close()
	full := append([]string{"-addr", strings.TrimPrefix(ts.URL, "http://")}, args...)
	cmd := exec.Command(binPath, full...)
	var outB, errB bytes.Buffer
	cmd.Stdout = &outB
	cmd.Stderr = &errB
	err := cmd.Run()
	code := 0
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		} else {
			t.Fatalf("running %s: %v", binPath, err)
		}
	}
	return outB.String(), errB.String(), code
}

func TestIdentityCLICommandsAndTokenAuth(t *testing.T) {
	f := newIdentityFake()
	// Bearer token auth via the persistent after-verb flag.
	out, errOut, code := runIdentityCLI(t, f, "access", "whoami", "--auth-token", "fixture-service-token", "--json")
	if code != 0 {
		t.Fatalf("access whoami exit=%d stderr=%s", code, errOut)
	}
	var who client.WhoAmI
	if err := json.Unmarshal([]byte(out), &who); err != nil {
		t.Fatalf("whoami json: %v (%s)", err, out)
	}
	if who.PrincipalID != "prn_cli" || who.AuthMode != client.AuthModeRBAC {
		t.Fatalf("whoami = %+v", who)
	}
	if f.lastAuth != "Bearer fixture-service-token" {
		t.Fatalf("authorization header = %q", f.lastAuth)
	}

	// Service account + token create/revoke/rotate.
	out, errOut, code = runIdentityCLI(t, f, "service-account", "create", "cli-svc", "--auth-token", "fixture-service-token", "--json")
	if code != 0 || !strings.Contains(out, "prn_svc_cli") {
		t.Fatalf("service-account create exit=%d out=%s err=%s", code, out, errOut)
	}
	out, errOut, code = runIdentityCLI(t, f, "token", "create", "prn_svc_cli", "--label", "ci", "--auth-token", "fixture-service-token", "--json")
	if code != 0 {
		t.Fatalf("token create exit=%d err=%s", code, errOut)
	}
	var created client.ServiceTokenCreateResult
	if err := json.Unmarshal([]byte(out), &created); err != nil || created.Token != "fixture-token-plaintext" {
		t.Fatalf("token create output = %s err=%v", out, err)
	}
	out, errOut, code = runIdentityCLI(t, f, "token", "revoke", "prn_svc_cli", "tok_cli", "--auth-token", "fixture-service-token", "--json")
	if code != 0 || !strings.Contains(out, "tok_cli") {
		t.Fatalf("token revoke exit=%d out=%s err=%s", code, out, errOut)
	}
	out, errOut, code = runIdentityCLI(t, f, "token", "rotate", "prn_svc_cli", "tok_cli", "--overlap-seconds", "30", "--auth-token", "fixture-service-token", "--json")
	if code != 0 || !strings.Contains(out, "fixture-rotated-token") {
		t.Fatalf("token rotate exit=%d out=%s err=%s", code, out, errOut)
	}

	// Server-side access state must receive the exact expected version and
	// project scope; CLI uses GET+PUT.
	out, errOut, code = runIdentityCLI(t, f, "access", "grant", "--principal", "prn_svc_cli", "--role", "viewer", "--workspace", "ml", "--environment", "dev", "--project", "docs-extract", "--auth-token", "fixture-service-token", "--json")
	if code != 0 {
		t.Fatalf("access grant exit=%d out=%s err=%s", code, out, errOut)
	}
	if len(f.bindings) != 1 || f.bindings[0].Scope.Project != "docs-extract" || f.bindings[0].Role != "viewer" {
		t.Fatalf("granted bindings = %+v", f.bindings)
	}
	out, errOut, code = runIdentityCLI(t, f, "access", "list", "--workspace", "ml", "--auth-token", "fixture-service-token", "--json")
	if code != 0 || !strings.Contains(out, "docs-extract") {
		t.Fatalf("access list exit=%d out=%s err=%s", code, out, errOut)
	}
	out, errOut, code = runIdentityCLI(t, f, "access", "revoke", "--id", "bnd_ws_viewer", "--workspace", "ml", "--auth-token", "fixture-service-token", "--json")
	if code != 0 {
		t.Fatalf("access revoke exit=%d out=%s err=%s", code, out, errOut)
	}
	if len(f.bindings) != 0 {
		t.Fatalf("bindings after revoke = %+v", f.bindings)
	}

	// Instance bindings and session commands.
	out, errOut, code = runIdentityCLI(t, f, "access", "grant", "--principal", "prn_svc_cli", "--role", "instance-auditor", "--auth-token", "fixture-service-token", "--json")
	if code != 0 || !strings.Contains(out, "instance-auditor") {
		t.Fatalf("instance grant exit=%d out=%s err=%s", code, out, errOut)
	}
	out, errOut, code = runIdentityCLI(t, f, "session", "create", "--auth-token", "fixture-service-token", "--json")
	if code != 0 || !strings.Contains(out, "fixture-session-token") {
		t.Fatalf("session create exit=%d out=%s err=%s", code, out, errOut)
	}
	out, errOut, code = runIdentityCLI(t, f, "session", "revoke", "ses_cli", "--auth-token", "fixture-service-token", "--json")
	if code != 0 || !strings.Contains(out, "ses_cli") {
		t.Fatalf("session revoke exit=%d out=%s err=%s", code, out, errOut)
	}
}

func TestIdentityCLIMultiuserSurfacesAndRedaction(t *testing.T) {
	f := newIdentityFake()
	run := func(args ...string) (string, string, int) {
		t.Helper()
		full := append(args, "--auth-token", "fixture-service-token")
		return runIdentityCLI(t, f, full...)
	}
	out, errOut, code := run("session", "list", "--json")
	if code != 0 || !strings.Contains(out, "ses_cli") {
		t.Fatalf("session list exit=%d out=%s err=%s", code, out, errOut)
	}
	out, errOut, code = run("session", "rotate", "ses_cli", "--json")
	if code != 0 || !strings.Contains(out, "fixture-rotated-session-token") {
		t.Fatalf("session rotate exit=%d out=%s err=%s", code, out, errOut)
	}
	out, errOut, code = run("session", "logout", "--json")
	if code != 0 || !strings.Contains(out, `"ok"`) {
		t.Fatalf("session logout exit=%d out=%s err=%s", code, out, errOut)
	}
	for _, verb := range []string{"suspend", "restore", "delete"} {
		out, errOut, code = run("user", verb, "prn_user_cli", "--json")
		if code != 0 || !strings.Contains(out, "prn_user_cli") {
			t.Fatalf("user %s exit=%d out=%s err=%s", verb, code, out, errOut)
		}
	}
	out, errOut, code = run("user", "identities", "prn_user_cli", "--json")
	if code != 0 || !strings.Contains(out, "lnk_cli") {
		t.Fatalf("user identities exit=%d out=%s err=%s", code, out, errOut)
	}
	out, errOut, code = run("user", "unlink", "prn_user_cli", "lnk_cli", "--json")
	if code != 0 || !strings.Contains(out, "lnk_cli") {
		t.Fatalf("user unlink exit=%d out=%s err=%s", code, out, errOut)
	}
	out, errOut, code = run("invite", "create", "--target-kind", "local", "--username", "carol", "--json")
	if code != 0 || !strings.Contains(out, "fixture-invite-secret") {
		t.Fatalf("invite create exit=%d out=%s err=%s", code, out, errOut)
	}
	out, errOut, code = run("invite", "list", "--json")
	if code != 0 || !strings.Contains(out, "inv_cli") || strings.Contains(out, "fixture-invite-secret") {
		t.Fatalf("invite list exit=%d out=%s err=%s", code, out, errOut)
	}
	out, errOut, code = run("invite", "revoke", "inv_cli", "--json")
	if code != 0 {
		t.Fatalf("invite revoke exit=%d out=%s err=%s", code, out, errOut)
	}
	secretVal := "cli-" + "invite-" + "fixture-" + "secret"
	pwVal := "cli-" + "redeem-" + "fixture-" + "pw"
	t.Setenv("SANDMAN_CLI_INVITE_SECRET", secretVal)
	t.Setenv("SANDMAN_CLI_REDEEM_PW", pwVal)
	out, errOut, code = run("invite", "redeem", "inv_cli", "--secret-env", "SANDMAN_CLI_INVITE_SECRET", "--password-env", "SANDMAN_CLI_REDEEM_PW", "--json")
	if code != 0 || !strings.Contains(out, "prn_carol") || strings.Contains(out+errOut, secretVal) || strings.Contains(out+errOut, pwVal) {
		t.Fatalf("invite redeem exit=%d out=%s err=%s", code, out, errOut)
	}
	cfgPath := t.TempDir() + "/provider.json"
	if err := os.WriteFile(cfgPath, []byte(`{"id":"idp_cli","name":"CLI IdP","enabled":true,"provisioningMode":"invite-only","issuerUrl":"https://idp.test","clientId":"client","redirectUris":["https://sandman.test/auth/callback"],"scopes":["openid"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	out, errOut, code = run("provider", "create", "--file", cfgPath, "--json")
	if code != 0 || !strings.Contains(out, "idp_cli") {
		t.Fatalf("provider create exit=%d out=%s err=%s", code, out, errOut)
	}
	out, errOut, code = run("provider", "list", "--json")
	if code != 0 || !strings.Contains(out, "idp_cli") {
		t.Fatalf("provider list exit=%d out=%s err=%s", code, out, errOut)
	}
	out, errOut, code = run("provider", "show", "idp_cli", "--json")
	if code != 0 || !strings.Contains(out, "idp_cli") {
		t.Fatalf("provider show exit=%d out=%s err=%s", code, out, errOut)
	}
	out, errOut, code = run("provider", "disable", "idp_cli", "--json")
	if code != 0 || !strings.Contains(out, `"enabled": false`) {
		t.Fatalf("provider disable exit=%d out=%s err=%s", code, out, errOut)
	}
	out, errOut, code = run("provider", "delete", "idp_cli", "--json")
	if code != 0 {
		t.Fatalf("provider delete exit=%d out=%s err=%s", code, out, errOut)
	}

	// CLI redaction covers cookies, CSRF headers, opaque credentials, and
	// configured Bearer tokens.
	tokenVal := "ssn_" + "ses_cli_" + "fixture" + "secret" + "value"
	csrfVal := "csrf-" + "fixture-" + "secret-" + "value"
	cookieVal := "cookie-" + "fixture-" + "secret-" + "value"
	text := "Cookie: sandman_session=" + cookieVal + "\nX-Sandman-CSRF: " + csrfVal + "\nAuthorization: Bearer " + tokenVal
	redacted := redactText(text)
	for _, leak := range []string{cookieVal, csrfVal, tokenVal} {
		if strings.Contains(redacted, leak) {
			t.Fatalf("redaction leaked %q in %q", leak, redacted)
		}
	}
}

func TestIdentityCLIUserPasswordSourceRedaction(t *testing.T) {
	f := newIdentityFake()
	pw := "cli-" + "user-" + "fixture-" + "value"
	t.Setenv("SANDMAN_CLI_TEST_PW", pw)
	out, errOut, code := runIdentityCLI(t, f, "user", "create", "alice", "--password-env", "SANDMAN_CLI_TEST_PW", "--auth-user", "compat", "--auth-password", "compat-pw", "--json")
	if code != 0 {
		t.Fatalf("user create exit=%d out=%s err=%s", code, out, errOut)
	}
	if strings.Contains(out, pw) || strings.Contains(errOut, pw) {
		t.Fatalf("user create leaked password material")
	}
	if got, _ := f.lastReq["password"].(string); got != pw {
		t.Fatalf("server did not receive password from env: %q", got)
	}
	if f.lastAuth == "" {
		t.Fatalf("basic auth header missing")
	}
	// Literal credential flags are rejected as unknown flags rather than
	// accepted or echoed.
	out, errOut, code = runIdentityCLI(t, f, "user", "create", "bob", "--password", pw, "--auth-user", "compat", "--auth-password", "compat-pw")
	if code == 0 {
		t.Fatalf("literal --password flag accepted: %s", out)
	}
	if strings.Contains(out+errOut, pw) {
		t.Fatalf("literal password leaked in error output: %s", out+errOut)
	}
}
