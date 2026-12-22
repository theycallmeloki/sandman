package cli

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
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
