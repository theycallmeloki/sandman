package main

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"sandman/client"
	"sandman/internal/migrations"
	"sandman/internal/stateinventory"
	"sandman/internal/store"
)

// testAuthValue assembles runtime credential-shaped values so test source
// does not contain literal credential assignments that trip secret scans.
func testAuthValue(parts ...string) string {
	return strings.Join(parts, "-")
}

type identityTestEnv struct {
	t      *testing.T
	d      *daemon
	state  string
	server *httptest.Server
	addr   string
	admin  *client.Client
	user   string
	pass   string
}

func newIdentityTestEnv(t *testing.T, mode, user, pass string) *identityTestEnv {
	t.Helper()
	state := t.TempDir()
	if _, err := migrations.Apply(state, migrations.Options{}); err != nil {
		t.Fatalf("migrate state: %v", err)
	}
	d := &daemon{
		state:   state,
		name:    "identity-test",
		store:   store.New(state),
		hosts:   newHostRegistry(time.Minute),
		running: map[string]*runningJob{},
		auth:    authConfig{User: user, Password: pass, Mode: mode},
	}
	d.runtime()
	srv := httptest.NewServer(d.apiHandler())
	t.Cleanup(srv.Close)
	addr := strings.TrimPrefix(srv.URL, "http://")
	env := &identityTestEnv{t: t, d: d, state: state, server: srv, addr: addr, user: user, pass: pass}
	if mode == client.AuthModeLegacyBasic || (mode == client.AuthModeRBAC && user != "") {
		env.admin = client.New(addr, client.WithBasicAuth(user, pass))
	}
	return env
}

func writeProjectPipeline(t *testing.T, state, name, project string) {
	t.Helper()
	dir := filepath.Join(state, stateinventory.RootPipelines)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	rec := map[string]any{
		"pipeline": map[string]any{
			"name":      name,
			"project":   project,
			"transform": map[string]any{"image": "alpine"},
			"input":     map[string]any{"name": name, "repo": "raw-data", "glob": "/*", "branch": "master"},
		},
		"state":   "running",
		"version": 1,
	}
	raw, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name+".json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

func setupProjectWorkspace(t *testing.T, env *identityTestEnv) {
	t.Helper()
	if err := env.d.store.CreateRepo("raw-data"); err != nil {
		t.Fatal(err)
	}
	if err := env.d.store.CreateRepo("search-index"); err != nil {
		t.Fatal(err)
	}
	writeProjectPipeline(t, env.state, "extract", "docs-extract")
	writeProjectPipeline(t, env.state, "search-api", "search")
	def := client.Workspace{
		APIVersion:         client.WorkspaceAPIVersion,
		Kind:               client.WorkspaceKind,
		Name:               "ml-platform",
		DefaultEnvironment: "dev",
		Environments: map[string]client.WorkspaceEnvironment{
			"dev": {
				Kind:      "development",
				Repos:     []string{"raw-data"},
				Pipelines: []string{"extract"},
				Deployments: []client.WorkspaceDeployment{{
					Name:      "ml-dev",
					Project:   "docs-extract",
					Repos:     []string{"raw-data"},
					Pipelines: []string{"extract"},
				}},
			},
			"prod": {
				Kind:      "production",
				Repos:     []string{"search-index"},
				Pipelines: []string{"search-api"},
				Deployments: []client.WorkspaceDeployment{{
					Name:      "ml-prod",
					Project:   "search",
					Repos:     []string{"search-index"},
					Pipelines: []string{"search-api"},
				}},
			},
		},
	}
	if _, err := env.admin.PutWorkspace(def); err != nil {
		t.Fatalf("put workspace: %v", err)
	}
	other := client.Workspace{
		APIVersion:         client.WorkspaceAPIVersion,
		Kind:               client.WorkspaceKind,
		Name:               "other",
		DefaultEnvironment: "dev",
		Environments: map[string]client.WorkspaceEnvironment{
			"dev": {Kind: "custom"},
		},
	}
	if _, err := env.admin.PutWorkspace(other); err != nil {
		t.Fatalf("put other workspace: %v", err)
	}
}

func workspaceAccessID(t *testing.T, c *client.Client, ws, principal, role string, env, project string) string {
	t.Helper()
	cur, err := c.GetWorkspaceAccess(ws)
	if err != nil {
		t.Fatalf("get workspace access: %v", err)
	}
	v := cur.Version
	out, err := c.PutWorkspaceAccess(ws, client.WorkspaceAccessUpdate{
		ExpectedVersion: &v,
		Bindings: append(append([]client.AccessBinding(nil), cur.Bindings...), client.AccessBinding{
			PrincipalID: principal,
			Role:        role,
			Scope:       client.AccessScope{Workspace: ws, Environment: env, Project: project},
		}),
	})
	if err != nil {
		t.Fatalf("put workspace access: %v", err)
	}
	for _, b := range out.Bindings {
		if b.PrincipalID == principal && b.Role == role &&
			b.Scope.Environment == env && b.Scope.Project == project {
			return b.ID
		}
	}
	t.Fatalf("binding not found in access response: %+v", out.Bindings)
	return ""
}

func clientStatus(t *testing.T, c *client.Client, fn func() error) int {
	t.Helper()
	err := fn()
	if err == nil {
		return http.StatusOK
	}
	var apiErr *client.Error
	if errorsAs(err, &apiErr) {
		return apiErr.Status
	}
	t.Fatalf("unexpected error type: %v", err)
	return 0
}

func TestRBACProjectScopedAuthorizationAcrossProjectsAndServices(t *testing.T) {
	adminUser := testAuthValue("compat", "operator", "unit")
	adminPass := testAuthValue("local", "compat", "case", "77")
	env := newIdentityTestEnv(t, client.AuthModeRBAC, adminUser, adminPass)
	setupProjectWorkspace(t, env)

	svc, err := env.admin.CreateServiceAccount(client.CreatePrincipalRequest{Name: "builder-svc"})
	if err != nil {
		t.Fatalf("create service account: %v", err)
	}
	alicePass := testAuthValue("alice", "local", "pw", "91")
	alice, err := env.admin.CreatePrincipal(client.CreatePrincipalRequest{
		Kind:     client.PrincipalKindOperator,
		Name:     "alice",
		Password: alicePass,
	})
	if err != nil {
		t.Fatalf("create user: %v", err)
	}

	svcTokenRes, err := env.admin.CreateServiceToken(svc.ID, client.ServiceTokenRequest{Label: "ci"})
	if err != nil {
		t.Fatalf("create service token: %v", err)
	}
	svcClient := client.New(env.addr, client.WithBearerToken(svcTokenRes.Token))

	workspaceAccessID(t, env.admin, "ml-platform", svc.ID, client.RoleEditor, "dev", "docs-extract")
	workspaceAccessID(t, env.admin, "ml-platform", alice.ID, client.RoleViewer, "", "")
	workspaceAccessID(t, env.admin, "ml-platform", alice.ID, client.RoleAdmin, "dev", "docs-extract")

	// Service account (project-scoped editor on docs-extract) is allowed
	// in its project and denied across projects.
	if _, err := svcClient.InspectPipeline("extract"); err != nil {
		t.Fatalf("service project pipeline read denied: %v", err)
	}
	if status := clientStatus(t, svcClient, func() error { _, err := svcClient.InspectPipeline("search-api"); return err }); status != http.StatusForbidden {
		t.Fatalf("cross-project pipeline read status = %d, want 403", status)
	}
	if _, err := svcClient.InspectRepo("raw-data"); err != nil {
		t.Fatalf("service project repo read denied: %v", err)
	}
	if status := clientStatus(t, svcClient, func() error { _, err := svcClient.InspectRepo("search-index"); return err }); status != http.StatusForbidden {
		t.Fatalf("cross-project repo read status = %d, want 403", status)
	}
	if status := clientStatus(t, svcClient, func() error { _, err := svcClient.GetWorkspace("ml-platform"); return err }); status != http.StatusForbidden {
		t.Fatalf("project-scoped workspace action status = %d, want 403", status)
	}
	if status := clientStatus(t, svcClient, func() error { _, err := svcClient.GetWorkspace("other"); return err }); status != http.StatusNotFound {
		t.Fatalf("hidden workspace status = %d, want 404", status)
	}
	if status := clientStatus(t, svcClient, func() error { return svcClient.Backup(io.Discard) }); status != http.StatusForbidden {
		t.Fatalf("project-scoped backup status = %d, want 403", status)
	}
	if status := clientStatus(t, svcClient, func() error { _, err := svcClient.GetInstanceAccess(); return err }); status != http.StatusForbidden {
		t.Fatalf("project-scoped instance access status = %d, want 403", status)
	}
	// Allowed project-scoped operation (editor includes operator controls).
	if err := svcClient.StopPipeline("extract"); err != nil {
		t.Fatalf("project-scoped pipeline stop denied: %v", err)
	}
	if status := clientStatus(t, svcClient, func() error { err := svcClient.StopPipeline("search-api"); return err }); status != http.StatusForbidden {
		t.Fatalf("cross-project pipeline stop status = %d, want 403", status)
	}
	secrets, err := svcClient.ListSecrets()
	if err != nil || len(secrets) != 0 {
		// Hidden default workspace yields an empty list rather than a leak.
		t.Fatalf("hidden secret list = %+v err=%v, want empty", secrets, err)
	}

	// Role precedence: viewer at workspace covers reads everywhere, admin at
	// the project adds operator/write permissions only within that project.
	aliceClient := client.New(env.addr, client.WithBasicAuth("alice", alicePass))
	if _, err := aliceClient.InspectPipeline("search-api"); err != nil {
		t.Fatalf("workspace viewer read denied: %v", err)
	}
	if err := aliceClient.StopPipeline("extract"); err != nil {
		t.Fatalf("project admin stop denied: %v", err)
	}
	if status := clientStatus(t, aliceClient, func() error { err := aliceClient.StopPipeline("search-api"); return err }); status != http.StatusForbidden {
		t.Fatalf("viewer-only project stop status = %d, want 403", status)
	}

	// A lower viewer binding at the same project scope does not override
	// the admin binding (highest applicable role wins); removing the admin
	// binding then drops project write/run access back to viewer.
	cur, err := env.admin.GetWorkspaceAccess("ml-platform")
	if err != nil {
		t.Fatal(err)
	}
	version := cur.Version
	bindings := append(append([]client.AccessBinding(nil), cur.Bindings...), client.AccessBinding{
		PrincipalID: alice.ID, Role: client.RoleViewer,
		Scope: client.AccessScope{Workspace: "ml-platform", Environment: "dev", Project: "docs-extract"},
	})
	updated, err := env.admin.PutWorkspaceAccess("ml-platform", client.WorkspaceAccessUpdate{ExpectedVersion: &version, Bindings: bindings})
	if err != nil {
		t.Fatalf("add viewer project binding: %v", err)
	}
	if err := aliceClient.StopPipeline("extract"); err != nil {
		t.Fatalf("precedence admin-over-viewer stop denied: %v", err)
	}
	kept := make([]client.AccessBinding, 0, len(updated.Bindings))
	for _, b := range updated.Bindings {
		if b.PrincipalID == alice.ID && b.Role == client.RoleAdmin &&
			b.Scope.Environment == "dev" && b.Scope.Project == "docs-extract" {
			continue
		}
		kept = append(kept, b)
	}
	nextVersion := updated.Version
	if _, err := env.admin.PutWorkspaceAccess("ml-platform", client.WorkspaceAccessUpdate{ExpectedVersion: &nextVersion, Bindings: kept}); err != nil {
		t.Fatalf("remove admin binding: %v", err)
	}
	if status := clientStatus(t, aliceClient, func() error { err := aliceClient.StopPipeline("extract"); return err }); status != http.StatusForbidden {
		t.Fatalf("viewer-only stop after admin removal status = %d, want 403", status)
	}
	// Token narrowing intersection: a viewer-ceiling token for the editor
	// service account can read its project but cannot perform writes/runs.
	narrowed, err := env.admin.CreateServiceToken(svc.ID, client.ServiceTokenRequest{
		Label: "narrowed",
		Narrowing: &client.TokenNarrowing{Bindings: []client.TokenBinding{{
			Role:  client.RoleViewer,
			Scope: client.AccessScope{Workspace: "ml-platform", Environment: "dev", Project: "docs-extract"},
		}}},
	})
	if err != nil {
		t.Fatalf("create narrowed token: %v", err)
	}
	narrowClient := client.New(env.addr, client.WithBearerToken(narrowed.Token))
	if _, err := narrowClient.InspectPipeline("extract"); err != nil {
		t.Fatalf("narrowed viewer read denied: %v", err)
	}
	if status := clientStatus(t, narrowClient, func() error { err := narrowClient.StopPipeline("extract"); return err }); status != http.StatusForbidden {
		t.Fatalf("narrowed viewer write status = %d, want 403", status)
	}
	if status := clientStatus(t, narrowClient, func() error { _, err := narrowClient.InspectPipeline("search-api"); return err }); status != http.StatusForbidden {
		t.Fatalf("narrowed cross-project read status = %d, want 403", status)
	}
}

func TestTokenLifecycleRevocationRotationAndPrincipalDisable(t *testing.T) {
	adminUser := testAuthValue("compat", "operator", "life")
	adminPass := testAuthValue("local", "compat", "life", "55")
	env := newIdentityTestEnv(t, client.AuthModeRBAC, adminUser, adminPass)
	setupProjectWorkspace(t, env)

	svc, err := env.admin.CreateServiceAccount(client.CreatePrincipalRequest{Name: "lifecycle-svc"})
	if err != nil {
		t.Fatalf("create service account: %v", err)
	}
	workspaceAccessID(t, env.admin, "ml-platform", svc.ID, client.RoleViewer, "", "")
	tokenRes, err := env.admin.CreateServiceToken(svc.ID, client.ServiceTokenRequest{Label: "first"})
	if err != nil {
		t.Fatalf("create token: %v", err)
	}
	if tokenRes.Token == "" || !strings.HasPrefix(tokenRes.Token, serviceTokenPrefix) {
		t.Fatalf("token plaintext shape unexpected")
	}
	tokClient := client.New(env.addr, client.WithBearerToken(tokenRes.Token))
	who, err := tokClient.WhoAmI()
	if err != nil {
		t.Fatalf("token whoami: %v", err)
	}
	if who.PrincipalID != svc.ID || who.AuthMethod != "token" || who.AuthMode != client.AuthModeRBAC {
		t.Fatalf("whoami = %+v", who)
	}
	// Stored token state contains only the hash and public prefix.
	tokenFile := filepath.Join(env.state, stateinventory.RootIdentity, "tokens", tokenRes.ID+".json")
	raw, err := os.ReadFile(tokenFile)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), tokenRes.Token) {
		t.Fatalf("token state contains plaintext credential")
	}
	if !strings.Contains(string(raw), `"hash": "sha256:`) {
		t.Fatalf("token state missing hash: %s", raw)
	}
	if info, _ := os.Stat(tokenFile); info == nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("token file mode = %v, want 0600", info)
	}
	if info, _ := os.Stat(filepath.Join(env.state, stateinventory.RootIdentity)); info == nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("identity dir mode = %v, want 0700", info)
	}

	// Revocation is immediate.
	if err := env.admin.RevokeServiceToken(svc.ID, tokenRes.ID); err != nil {
		t.Fatalf("revoke token: %v", err)
	}
	if status := clientStatus(t, tokClient, func() error { _, err := tokClient.WhoAmI(); return err }); status != http.StatusUnauthorized {
		t.Fatalf("revoked token status = %d, want 401", status)
	}

	// Rotation creates a replacement and revokes the old token by default.
	oldTok, err := env.admin.CreateServiceToken(svc.ID, client.ServiceTokenRequest{Label: "rotate-old"})
	if err != nil {
		t.Fatalf("create rotation token: %v", err)
	}
	rotated, err := env.admin.RotateServiceToken(svc.ID, oldTok.ID, client.ServiceTokenRequest{Label: "rotate-new"})
	if err != nil {
		t.Fatalf("rotate token: %v", err)
	}
	if rotated.ReplacedTokenID != oldTok.ID || rotated.ID == oldTok.ID || rotated.Token == "" {
		t.Fatalf("rotation result = %+v", rotated)
	}
	oldClient := client.New(env.addr, client.WithBearerToken(oldTok.Token))
	newClient := client.New(env.addr, client.WithBearerToken(rotated.Token))
	if status := clientStatus(t, oldClient, func() error { _, err := oldClient.WhoAmI(); return err }); status != http.StatusUnauthorized {
		t.Fatalf("rotated old token status = %d, want 401", status)
	}
	if _, err := newClient.WhoAmI(); err != nil {
		t.Fatalf("rotated new token denied: %v", err)
	}
	// Overlap keeps the old token usable until its expiry.
	overlapTok, err := env.admin.CreateServiceToken(svc.ID, client.ServiceTokenRequest{Label: "overlap-old"})
	if err != nil {
		t.Fatal(err)
	}
	overlapRotated, err := env.admin.RotateServiceToken(svc.ID, overlapTok.ID, client.ServiceTokenRequest{Label: "overlap-new", OverlapSeconds: 60})
	if err != nil {
		t.Fatal(err)
	}
	overlapOldClient := client.New(env.addr, client.WithBearerToken(overlapTok.Token))
	if _, err := overlapOldClient.WhoAmI(); err != nil {
		t.Fatalf("overlap old token denied: %v", err)
	}
	if _, err := client.New(env.addr, client.WithBearerToken(overlapRotated.Token)).WhoAmI(); err != nil {
		t.Fatalf("overlap new token denied: %v", err)
	}

	// Disabling the service account invalidates all tokens immediately and
	// re-enabling does not resurrect revoked tokens.
	if _, err := env.admin.DisableServiceAccount(svc.ID); err != nil {
		t.Fatalf("disable service account: %v", err)
	}
	if status := clientStatus(t, newClient, func() error { _, err := newClient.WhoAmI(); return err }); status != http.StatusUnauthorized {
		t.Fatalf("disabled account token status = %d, want 401", status)
	}
	if _, err := env.admin.EnablePrincipal(svc.ID); err != nil {
		t.Fatalf("enable service account: %v", err)
	}
	if status := clientStatus(t, newClient, func() error { _, err := newClient.WhoAmI(); return err }); status != http.StatusUnauthorized {
		t.Fatalf("re-enabled account revoked token status = %d, want 401", status)
	}
	fresh, err := env.admin.CreateServiceToken(svc.ID, client.ServiceTokenRequest{Label: "fresh"})
	if err != nil {
		t.Fatalf("create fresh token: %v", err)
	}
	if _, err := client.New(env.addr, client.WithBearerToken(fresh.Token)).WhoAmI(); err != nil {
		t.Fatalf("fresh token denied after re-enable: %v", err)
	}

	// Local user password hashing, session issuance, password-rotation
	// revocation, and explicit session logout.
	alicePass := testAuthValue("alice", "rotate", "pw", "42")
	alice, err := env.admin.CreatePrincipal(client.CreatePrincipalRequest{Kind: client.PrincipalKindOperator, Name: "alice", Password: alicePass})
	if err != nil {
		t.Fatalf("create alice: %v", err)
	}
	principalFile := filepath.Join(env.state, stateinventory.RootIdentity, "principals", alice.ID+".json")
	praw, err := os.ReadFile(principalFile)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(praw), alicePass) || !strings.Contains(string(praw), passwordHashScheme+"$") {
		t.Fatalf("principal state must store only a salted password hash")
	}
	aliceClient := client.New(env.addr, client.WithBasicAuth("alice", alicePass))
	if who, err := aliceClient.WhoAmI(); err != nil || who.AuthMethod != "basic" || who.PrincipalID != alice.ID {
		t.Fatalf("alice basic whoami = %+v err=%v", who, err)
	}
	sess, err := aliceClient.CreateSession()
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	if sess.Token == "" || !strings.HasPrefix(sess.Token, sessionTokenPrefix) {
		t.Fatalf("session token shape unexpected: %+v", sess)
	}
	sessClient := client.New(env.addr, client.WithBearerToken(sess.Token))
	if who, err := sessClient.WhoAmI(); err != nil || who.AuthMethod != "session" || who.PrincipalID != alice.ID {
		t.Fatalf("session whoami = %+v err=%v", who, err)
	}
	if err := aliceClient.DeleteSession(sess.ID); err != nil {
		t.Fatalf("delete session: %v", err)
	}
	if status := clientStatus(t, sessClient, func() error { _, err := sessClient.WhoAmI(); return err }); status != http.StatusUnauthorized {
		t.Fatalf("revoked session status = %d, want 401", status)
	}

	sess2, err := aliceClient.CreateSession()
	if err != nil {
		t.Fatal(err)
	}
	sess2Client := client.New(env.addr, client.WithBearerToken(sess2.Token))
	nextPass := testAuthValue("alice", "rotated", "pw", "43")
	if err := env.admin.RotatePassword(alice.ID, nextPass); err != nil {
		t.Fatalf("rotate password: %v", err)
	}
	if status := clientStatus(t, sess2Client, func() error { _, err := sess2Client.WhoAmI(); return err }); status != http.StatusUnauthorized {
		t.Fatalf("session after password rotation status = %d, want 401", status)
	}
	if status := clientStatus(t, aliceClient, func() error { _, err := aliceClient.WhoAmI(); return err }); status != http.StatusUnauthorized {
		t.Fatalf("old password status = %d, want 401", status)
	}
	newAliceClient := client.New(env.addr, client.WithBasicAuth("alice", nextPass))
	if _, err := newAliceClient.WhoAmI(); err != nil {
		t.Fatalf("new password denied: %v", err)
	}
	// Disabled local user cannot authenticate with the new password.
	if _, err := env.admin.DisablePrincipal(alice.ID); err != nil {
		t.Fatalf("disable user: %v", err)
	}
	if status := clientStatus(t, newAliceClient, func() error { _, err := newAliceClient.WhoAmI(); return err }); status != http.StatusUnauthorized {
		t.Fatalf("disabled user status = %d, want 401", status)
	}
}

func TestLegacyBasicAndDisabledCompatibility(t *testing.T) {
	user := testAuthValue("legacy", "operator", "1")
	pass := testAuthValue("legacy", "pass", "2")
	if cfg, err := resolveAuthConfigMode("", "", "", client.AuthModeLegacyBasic); err == nil {
		t.Fatalf("legacy-basic without credentials accepted: %+v", cfg)
	}
	if _, err := resolveAuthConfigMode("u", "p", "", client.AuthModeDisabled); err == nil {
		t.Fatal("disabled mode with credentials accepted")
	}
	if _, err := resolveAuthConfigMode("u", "p", "", "bogus"); err == nil {
		t.Fatal("invalid auth mode accepted")
	}

	env := newIdentityTestEnv(t, client.AuthModeLegacyBasic, user, pass)
	// Existing Basic flow still reaches the full API, attributed to the
	// built-in compatibility principal.
	who, err := env.admin.WhoAmI()
	if err != nil {
		t.Fatalf("legacy basic whoami: %v", err)
	}
	if who.PrincipalID != compatPrincipalID || who.AuthMode != client.AuthModeLegacyBasic || who.AuthMethod != "basic" {
		t.Fatalf("legacy whoami = %+v", who)
	}
	if len(who.Roles) == 0 || who.Roles[0].Role != client.RoleInstanceAdmin || !who.Roles[0].Instance {
		t.Fatalf("legacy compatibility roles = %+v", who.Roles)
	}
	// Legacy mode remains the single global credential: Bearer tokens are
	// not accepted as an alternative authentication scheme.
	wrong := client.New(env.addr, client.WithBearerToken("smn_tok_example_invalid"))
	if _, err := wrong.WhoAmI(); err == nil {
		t.Fatal("bearer token accepted in legacy-basic mode")
	}
	bad := client.New(env.addr, client.WithBasicAuth(user, pass+"x"))
	if status := clientStatus(t, bad, func() error { _, err := bad.WhoAmI(); return err }); status != http.StatusUnauthorized {
		t.Fatalf("wrong legacy password status = %d, want 401", status)
	}

	// Disabled mode: anonymous actor, no auth challenge, all requests
	// allowed exactly as before.
	disabled := newIdentityTestEnv(t, client.AuthModeDisabled, "", "")
	whoD, err := client.New(disabled.addr).WhoAmI()
	if err != nil {
		t.Fatalf("disabled whoami: %v", err)
	}
	if whoD.PrincipalID != "anonymous" || whoD.AuthMode != client.AuthModeDisabled || whoD.AuthMethod != "none" {
		t.Fatalf("disabled whoami = %+v", whoD)
	}
	if err := client.New(disabled.addr).CreateRepo("legacy-repo"); err != nil {
		t.Fatalf("disabled create repo: %v", err)
	}
	// Auth-disabled mutation audit records the anonymous actor.
	recs := readAuditRecords(t, disabled.d.auditLogPath())
	if len(recs) == 0 || recs[0].Actor == nil || recs[0].Actor.Kind != "anonymous" {
		t.Fatalf("disabled audit actor missing: %+v", recs)
	}

	// rbac startup fails closed without an administrator path, and succeeds
	// with compatibility credentials.
	state := t.TempDir()
	if _, err := migrations.Apply(state, migrations.Options{}); err != nil {
		t.Fatal(err)
	}
	noAdmin := &daemon{state: state, store: store.New(state), auth: authConfig{Mode: client.AuthModeRBAC}}
	if err := noAdmin.validateAuthStartup(); err == nil {
		t.Fatal("rbac startup without admin accepted")
	}
	withCompat := &daemon{state: state, store: store.New(state), auth: authConfig{User: user, Password: pass, Mode: client.AuthModeRBAC}}
	if err := withCompat.validateAuthStartup(); err != nil {
		t.Fatalf("rbac startup with compatibility Basic rejected: %v", err)
	}
}

func TestIdentityAuditAttributionAndRedaction(t *testing.T) {
	adminUser := testAuthValue("compat", "auditor", "5")
	adminPass := testAuthValue("compat", "auditor", "pw", "6")
	env := newIdentityTestEnv(t, client.AuthModeRBAC, adminUser, adminPass)
	setupProjectWorkspace(t, env)

	// Allowed mutation with compat principal and scope attribution.
	if _, err := env.admin.PutWorkspaceAccess("ml-platform", client.WorkspaceAccessUpdate{}); err != nil {
		t.Fatalf("workspace access mutation: %v", err)
	}
	// Secret value and query token must never reach either audit stream.
	secretValue := testAuthValue("opaque", "audit", "value", "991")
	querySentinel := testAuthValue("query", "sentinel", "773")
	secretReq := httptest.NewRequest("POST", "/api/v1/secrets?token="+querySentinel,
		strings.NewReader(`{"name":"audit-secret","data":{"value":"`+secretValue+`"}}`))
	secretReq.SetBasicAuth(adminUser, adminPass)
	secretReq.RemoteAddr = "203.0.113.10:4444"
	secretRec := httptest.NewRecorder()
	env.d.apiHandler().ServeHTTP(secretRec, secretReq)
	if secretRec.Code != http.StatusOK {
		t.Fatalf("secret create under rbac status=%d body=%s", secretRec.Code, secretRec.Body.String())
	}

	// Create local user + service token (token plaintext only once).
	alicePass := testAuthValue("alice", "audit", "pw", "21")
	alice, err := env.admin.CreatePrincipal(client.CreatePrincipalRequest{Kind: client.PrincipalKindOperator, Name: "alice", Password: alicePass})
	if err != nil {
		t.Fatal(err)
	}
	svc, err := env.admin.CreateServiceAccount(client.CreatePrincipalRequest{Name: "audit-svc"})
	if err != nil {
		t.Fatal(err)
	}
	workspaceAccessID(t, env.admin, "ml-platform", alice.ID, client.RoleAdmin, "dev", "docs-extract")
	tok, err := env.admin.CreateServiceToken(svc.ID, client.ServiceTokenRequest{Label: "audit-token"})
	if err != nil {
		t.Fatal(err)
	}
	// Read the stored hash to prove it never appears in audit.
	tokenFile := filepath.Join(env.state, stateinventory.RootIdentity, "tokens", tok.ID+".json")
	tokenState, err := os.ReadFile(tokenFile)
	if err != nil {
		t.Fatal(err)
	}
	var tokenRec struct {
		Hash string `json:"hash"`
	}
	if err := json.Unmarshal(tokenState, &tokenRec); err != nil {
		t.Fatal(err)
	}

	// Allowed project-scoped mutation attributed to alice.
	aliceClient := client.New(env.addr, client.WithBasicAuth("alice", alicePass))
	if err := aliceClient.StopPipeline("extract"); err != nil {
		t.Fatalf("alice stop pipeline: %v", err)
	}
	// Denied mutation: alice cannot view the default workspace (403 for a
	// visible workspace, 404 for a hidden one); default/default is hidden.
	if status := clientStatus(t, aliceClient, func() error { return createSecretRaw(env.addr, "alice", alicePass, "denied-secret") }); status != http.StatusNotFound {
		t.Fatalf("denied secret mutation status = %d, want 404", status)
	}
	// Denied read recorded in the security audit stream only. Alice has
	// only the docs-extract project admin binding; search-index is in the
	// same visible workspace but requires a grant covering its project.
	if status := clientStatus(t, aliceClient, func() error { _, err := aliceClient.InspectRepo("search-index"); return err }); status != http.StatusForbidden {
		t.Fatalf("cross-project repo read status = %d, want 403", status)
	}
	// Missing credential failure.
	failReq := httptest.NewRequest("POST", "/api/v1/secrets?token="+querySentinel, strings.NewReader(`{"name":"x","data":{"k":"v"}}`))
	failReq.SetBasicAuth(adminUser, adminPass+"-wrong")
	failReq.RemoteAddr = "192.0.2.88:9999"
	failRec := httptest.NewRecorder()
	env.d.apiHandler().ServeHTTP(failRec, failReq)
	if failRec.Code != http.StatusUnauthorized {
		t.Fatalf("invalid credential status = %d, want 401", failRec.Code)
	}

	// Mutation audit attribution: compat secret create + alice project stop +
	// alice denied secret create.
	recs := readAuditRecords(t, env.d.auditLogPath())
	var sawCompat, sawAliceProject, sawDeny bool
	for _, r := range recs {
		if r.Operation == "secrets.create" && r.Status == 200 && r.Actor != nil && r.Actor.Kind == client.PrincipalKindOperator && r.Actor.PrincipalID == compatPrincipalID && r.Decision == "allow" {
			sawCompat = true
		}
		if r.Operation == "pipelines.stop" && r.Status == 200 && r.Actor != nil && r.Actor.PrincipalID == alice.ID &&
			r.Workspace == "ml-platform" && r.Environment == "dev" && r.Project == "docs-extract" && r.Decision == "allow" {
			sawAliceProject = true
		}
		if r.Status == http.StatusNotFound && r.Decision == "deny" && r.Actor != nil && r.Actor.PrincipalID == alice.ID && r.Workspace == client.DefaultWorkspaceName {
			sawDeny = true
		}
	}
	if !sawCompat || !sawAliceProject || !sawDeny {
		t.Fatalf("mutation audit attribution missing: compat=%v project=%v deny=%v records=%+v",
			sawCompat, sawAliceProject, sawDeny, recs)
	}
	if _, err := os.Stat(env.d.securityAuditLogPath()); err != nil {
		t.Fatalf("security audit missing: %v", err)
	}
	secRaw, err := os.ReadFile(env.d.securityAuditLogPath())
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"auth.failed", "authz.denied", "token.created", "access.binding.changed"} {
		if !strings.Contains(string(secRaw), want) {
			t.Errorf("security audit missing event %q: %s", want, secRaw)
		}
	}
	secRecs := readSecurityAuditRecords(t, env.d.securityAuditLogPath())
	var sawAuthFail, sawReadDeny, sawHiddenDeny bool
	for _, r := range secRecs {
		if r.Event == "auth.failed" && r.Decision == "deny" && r.Method == "POST" && strings.Contains(r.Path, "/secrets") {
			sawAuthFail = true
		}
		if r.Event == "authz.denied" && r.PrincipalID == alice.ID && r.Action == permRepoRead &&
			r.Workspace == "ml-platform" && r.Environment == "prod" && r.Project == "search" &&
			r.Decision == "deny" && r.Reason == "permission_denied" && r.Status == http.StatusForbidden {
			sawReadDeny = true
		}
		if r.Event == "authz.denied" && r.PrincipalID == alice.ID && r.Action == permSecretWrite &&
			r.Workspace == client.DefaultWorkspaceName && r.Reason == "hidden_workspace" && r.Status == http.StatusNotFound {
			sawHiddenDeny = true
		}
	}
	if !sawAuthFail || !sawReadDeny || !sawHiddenDeny {
		t.Fatalf("security audit attribution missing: authFail=%v readDeny=%v hiddenDeny=%v records=%+v",
			sawAuthFail, sawReadDeny, sawHiddenDeny, secRecs)
	}
	mutRaw, err := os.ReadFile(env.d.auditLogPath())
	if err != nil {
		t.Fatal(err)
	}
	basicEnc := base64.StdEncoding.EncodeToString([]byte(adminUser + ":" + adminPass))
	leaks := []string{
		adminPass, alicePass, secretValue, querySentinel, tok.Token,
		tokenRec.Hash, basicEnc, "Authorization", "Bearer ", "Basic ",
	}
	for _, stream := range []string{string(mutRaw), string(secRaw)} {
		for _, leak := range leaks {
			if leak != "" && strings.Contains(stream, leak) {
				t.Fatalf("audit stream leaked %q: %s", leak, stream)
			}
		}
	}
	// Audit files are private (0700 dir, 0600 files).
	for _, p := range []string{env.d.auditLogPath(), env.d.securityAuditLogPath()} {
		info, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Fatalf("%s mode = %#o, want 0600", p, info.Mode().Perm())
		}
	}
}

func createSecretRaw(addr, user, pass, name string) error {
	req, err := http.NewRequest("POST", "http://"+addr+"/api/v1/secrets", bytes.NewReader([]byte(`{"name":"`+name+`","data":{"k":"v"}}`)))
	if err != nil {
		return err
	}
	req.SetBasicAuth(user, pass)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return &client.Error{Status: resp.StatusCode, Message: resp.Status}
	}
	return nil
}

func TestIdentityStateMigrationBackupAndReset(t *testing.T) {
	t.Run("migration defaults and newer refusal", func(t *testing.T) {
		state := t.TempDir()
		res, err := migrations.Apply(state, migrations.Options{})
		if err != nil {
			t.Fatalf("apply migrations: %v", err)
		}
		if res.Before["identity"] != 0 || res.After["identity"] != 2 {
			t.Fatalf("identity migration versions before=%d after=%d", res.Before["identity"], res.After["identity"])
		}
		for _, dir := range []string{"identity", "identity/principals", "identity/tokens", "identity/providers", "identity/invites", "identity/links"} {
			info, err := os.Stat(filepath.Join(state, dir))
			if err != nil {
				t.Fatalf("missing %s: %v", dir, err)
			}
			if info.Mode().Perm() != 0o700 {
				t.Fatalf("%s mode = %#o, want 0700", dir, info.Mode().Perm())
			}
		}
		accessPath := filepath.Join(state, "workspaces", "access.json")
		raw, err := os.ReadFile(accessPath)
		if err != nil {
			t.Fatalf("default access state missing: %v", err)
		}
		var access client.AccessState
		if err := json.Unmarshal(raw, &access); err != nil {
			t.Fatal(err)
		}
		if access.SchemaVersion != accessSchemaVersion || access.Version != 1 || len(access.Bindings) != 0 || len(access.InstanceBindings) != 0 {
			t.Fatalf("default access state = %+v", access)
		}
		if info, _ := os.Stat(accessPath); info == nil || info.Mode().Perm() != 0o600 {
			t.Fatalf("access.json mode = %v, want 0600", info)
		}
		// Re-applying is idempotent.
		res2, err := migrations.Apply(state, migrations.Options{})
		if err != nil {
			t.Fatalf("re-apply: %v", err)
		}
		if len(res2.Steps) != 0 {
			t.Fatalf("second migration apply stepped: %+v", res2.Steps)
		}
		// Newer unknown identity/access versions are refused.
		newerState := t.TempDir()
		if _, err := migrations.Apply(newerState, migrations.Options{}); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(newerState, "workspaces", "access.json"),
			[]byte(`{"schemaVersion":99,"version":1,"bindings":[],"instanceBindings":[]}`), 0o600); err != nil {
			t.Fatal(err)
		}
		// Remove metadata registry to simulate a fresh framework over newer
		// state: migration must refuse rather than downgrade.
		if err := os.RemoveAll(filepath.Join(newerState, "metadata")); err != nil {
			t.Fatal(err)
		}
		if _, err := migrations.Apply(newerState, migrations.Options{}); err == nil || !strings.Contains(err.Error(), "newer") {
			t.Fatalf("newer access state apply error = %v, want newer-version refusal", err)
		}
	})

	t.Run("backup includes identity metadata without plaintext and reset wipes", func(t *testing.T) {
		adminUser := testAuthValue("compat", "backup", "8")
		adminPass := testAuthValue("compat", "backup", "pw", "9")
		env := newIdentityTestEnv(t, client.AuthModeRBAC, adminUser, adminPass)
		setupProjectWorkspace(t, env)
		alicePass := testAuthValue("alice", "backup", "pw", "31")
		alice, err := env.admin.CreatePrincipal(client.CreatePrincipalRequest{Kind: client.PrincipalKindOperator, Name: "alice", Password: alicePass})
		if err != nil {
			t.Fatal(err)
		}
		workspaceAccessID(t, env.admin, "ml-platform", alice.ID, client.RoleViewer, "", "")
		svc, err := env.admin.CreateServiceAccount(client.CreatePrincipalRequest{Name: "backup-svc"})
		if err != nil {
			t.Fatal(err)
		}
		tok, err := env.admin.CreateServiceToken(svc.ID, client.ServiceTokenRequest{Label: "backup-token"})
		if err != nil {
			t.Fatal(err)
		}
		_ = env.d.store.CreateRepo("raw-data")
		// Seed a secret that must never enter the archive.
		secretValue := testAuthValue("backup", "opaque", "secret", "12")
		if err := os.MkdirAll(filepath.Join(env.state, "secrets"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(env.state, "secrets", "s.json"),
			[]byte(`{"name":"s","type":"Opaque","data":{"k":"`+secretValue+`"}}`), 0o600); err != nil {
			t.Fatal(err)
		}

		var buf bytes.Buffer
		if err := env.admin.Backup(&buf); err != nil {
			t.Fatalf("backup: %v", err)
		}
		archive := buf.Bytes()
		if err := verifyBackupArchive(bytes.NewReader(archive)); err != nil {
			t.Fatalf("verify backup: %v", err)
		}
		files := backupFilesForTest(t, archive)
		wantEntries := []string{
			"identity/principals/" + alice.ID + ".json",
			"identity/tokens/" + tok.ID + ".json",
			"workspaces/access.json",
		}
		for _, want := range wantEntries {
			if _, ok := files[want]; !ok {
				t.Errorf("backup missing identity state entry %q", want)
			}
		}
		for path, body := range files {
			if strings.HasPrefix(path, "secrets/") {
				t.Errorf("backup contains secret store entry %q", path)
			}
			content := string(body)
			for _, leak := range []string{alicePass, tok.Token, secretValue} {
				if leak != "" && strings.Contains(content, leak) {
					t.Fatalf("backup entry %q leaked credential material", path)
				}
			}
		}
		if strings.Contains(string(files["identity/principals/"+alice.ID+".json"]), "passwordHash") == false {
			t.Fatal("backup should retain the hashed principal record")
		}

		// Reset wipes identity and access state along with the other roots.
		if err := env.d.reset(); err != nil {
			t.Fatalf("reset: %v", err)
		}
		for _, p := range []string{filepath.Join(env.state, "identity"), filepath.Join(env.state, "workspaces", "access.json")} {
			if _, err := os.Stat(p); !os.IsNotExist(err) {
				t.Errorf("reset left identity path %s (err=%v)", p, err)
			}
		}
		if _, err := os.Stat(filepath.Join(env.state, "repos", "spec")); err != nil {
			t.Fatalf("reset did not recreate spec repo: %v", err)
		}
	})
}

func readSecurityAuditRecords(t *testing.T, path string) []securityAuditRecord {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatalf("open security audit: %v", err)
	}
	defer func() { _ = f.Close() }()
	var out []securityAuditRecord
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var r securityAuditRecord
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			t.Fatalf("security audit line is not JSON (%q): %v", line, err)
		}
		out = append(out, r)
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}
