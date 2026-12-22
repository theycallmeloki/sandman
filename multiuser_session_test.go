package main

// Deterministic tests for the bounded multi-user operational slice:
// session lifecycle, permissions, revocation, invitations, user lifecycle
// guards, provider validation, and audit redaction. No network beyond
// loopback in-process httptest servers.

import (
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
)

func sessionEntryForTest(t *testing.T, env *identityTestEnv, id string) localSessionEntry {
	t.Helper()
	env.d.sessionsMu.Lock()
	defer env.d.sessionsMu.Unlock()
	entry, ok := env.d.sessions[id]
	if !ok {
		t.Fatalf("session %q not found", id)
	}
	return *entry
}

func TestSessionLifecyclePermissionsRotationExpiryAndRevocation(t *testing.T) {
	adminUser := testAuthValue("compat", "sess", "7")
	adminPass := testAuthValue("compat", "sess", "pw", "8")
	env := newIdentityTestEnv(t, client.AuthModeRBAC, adminUser, adminPass)
	setupProjectWorkspace(t, env)

	alicePass := testAuthValue("alice", "sess", "pw", "11")
	alice, err := env.admin.CreatePrincipal(client.CreatePrincipalRequest{Kind: client.PrincipalKindOperator, Name: "alice", Password: alicePass})
	if err != nil {
		t.Fatal(err)
	}
	bobPass := testAuthValue("bob", "sess", "pw", "12")
	bob, err := env.admin.CreatePrincipal(client.CreatePrincipalRequest{Kind: client.PrincipalKindOperator, Name: "bob", Password: bobPass})
	if err != nil {
		t.Fatal(err)
	}
	workspaceAccessID(t, env.admin, "ml-platform", alice.ID, client.RoleViewer, "", "")

	aliceBasic := client.New(env.addr, client.WithBasicAuth("alice", alicePass))
	bobBasic := client.New(env.addr, client.WithBasicAuth("bob", bobPass))

	s1, err := aliceBasic.CreateSession()
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	if !strings.HasPrefix(s1.Token, sessionTokenPrefix) || s1.CSRFToken != "" {
		t.Fatalf("bearer session shape unexpected: %+v", s1)
	}
	s1Client := client.New(env.addr, client.WithBearerToken(s1.Token))
	who, err := s1Client.WhoAmI()
	if err != nil || who.AuthMethod != "session" || who.PrincipalID != alice.ID || who.SessionID != s1.ID {
		t.Fatalf("session whoami = %+v err=%v", who, err)
	}

	// Self list exposes metadata only; no token/hash material.
	rawList, status := rawRequest(t, env, http.MethodGet, "/api/v1/auth/sessions", nil, map[string]string{"Authorization": "Bearer " + s1.Token})
	if status != http.StatusOK {
		t.Fatalf("session list status=%d body=%s", status, rawList)
	}
	if strings.Contains(rawList, s1.Token) || strings.Contains(rawList, "sha256") {
		t.Fatalf("session list leaked credential material: %s", rawList)
	}
	var list client.SessionList
	if err := json.Unmarshal([]byte(rawList), &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Sessions) != 1 || list.Sessions[0].ID != s1.ID || !list.Sessions[0].Current || list.Sessions[0].PrincipalID != alice.ID {
		t.Fatalf("self session list = %+v", list)
	}
	if list.Sessions[0].IdleExpiresAt == "" || list.Sessions[0].ExpiresAt == "" || list.Sessions[0].LastSeenAt == "" {
		t.Fatalf("session metadata missing lifecycle timestamps: %+v", list.Sessions[0])
	}

	// Non-admin caller cannot list another principal's sessions or manage
	// another principal's sessions; admin sees all.
	bobSess, err := bobBasic.CreateSession()
	if err != nil {
		t.Fatal(err)
	}
	bobClient := client.New(env.addr, client.WithBearerToken(bobSess.Token))
	if status := clientStatus(t, bobClient, func() error { _, err := bobClient.ListSessions(); return err }); status != http.StatusOK {
		t.Fatalf("bob self list status=%d", status)
	}
	if status := clientStatus(t, aliceBasic, func() error {
		return aliceBasic.DeleteSession(bobSess.ID)
	}); status != http.StatusForbidden {
		t.Fatalf("alice delete bob session status=%d, want 403", status)
	}
	if status := clientStatus(t, aliceBasic, func() error {
		_, err := aliceBasic.RotateSession(bobSess.ID)
		return err
	}); status != http.StatusForbidden {
		t.Fatalf("alice rotate bob session status=%d, want 403", status)
	}
	if status := clientStatus(t, aliceBasic, func() error { return aliceBasic.RevokePrincipalSessions(bob.ID) }); status != http.StatusForbidden {
		t.Fatalf("alice revoke bob sessions status=%d, want 403", status)
	}
	adminList, err := env.admin.ListSessions()
	if err != nil || len(adminList.Sessions) < 2 {
		t.Fatalf("admin session list=%+v err=%v", adminList, err)
	}
	if err := env.admin.RevokePrincipalSessions(bob.ID); err != nil {
		t.Fatalf("admin revoke bob sessions: %v", err)
	}
	if status := clientStatus(t, bobClient, func() error { _, err := bobClient.WhoAmI(); return err }); status != http.StatusUnauthorized {
		t.Fatalf("bob session after admin revoke status=%d, want 401", status)
	}

	// Rotation invalidates the old bearer secret immediately and returns the
	// replacement once.
	rotated, err := s1Client.RotateSession(s1.ID)
	if err != nil {
		t.Fatalf("rotate own session: %v", err)
	}
	if rotated.Token == "" || rotated.Token == s1.Token || rotated.ID != s1.ID || rotated.Version != 2 {
		t.Fatalf("rotation result = %+v", rotated)
	}
	if status := clientStatus(t, s1Client, func() error { _, err := s1Client.WhoAmI(); return err }); status != http.StatusUnauthorized {
		t.Fatalf("old session secret status=%d, want 401", status)
	}
	s1NewClient := client.New(env.addr, client.WithBearerToken(rotated.Token))
	if _, err := s1NewClient.WhoAmI(); err != nil {
		t.Fatalf("rotated session denied: %v", err)
	}

	// Idle and absolute expiry are enforced deterministically by aging the
	// in-memory record.
	s2, err := aliceBasic.CreateSession()
	if err != nil {
		t.Fatal(err)
	}
	env.d.sessionsMu.Lock()
	env.d.sessions[s2.ID].IdleExpiresAt = time.Now().UTC().Add(-time.Second)
	env.d.sessionsMu.Unlock()
	s2Client := client.New(env.addr, client.WithBearerToken(s2.Token))
	if status := clientStatus(t, s2Client, func() error { _, err := s2Client.WhoAmI(); return err }); status != http.StatusUnauthorized {
		t.Fatalf("idle-expired session status=%d, want 401", status)
	}
	s3, err := aliceBasic.CreateSession()
	if err != nil {
		t.Fatal(err)
	}
	env.d.sessionsMu.Lock()
	env.d.sessions[s3.ID].ExpiresAt = time.Now().UTC().Add(-time.Second)
	env.d.sessionsMu.Unlock()
	s3Client := client.New(env.addr, client.WithBearerToken(s3.Token))
	if status := clientStatus(t, s3Client, func() error { _, err := s3Client.WhoAmI(); return err }); status != http.StatusUnauthorized {
		t.Fatalf("absolute-expired session status=%d, want 401", status)
	}

	// Map bounds: per-principal cap evicts the oldest session.
	env.d.sessionPerPrincipal = 2
	for i := range 4 {
		if _, err := aliceBasic.CreateSession(); err != nil {
			t.Fatalf("create bounded session %d: %v", i, err)
		}
	}
	aliceList, err := aliceBasic.ListSessions()
	if err != nil {
		t.Fatal(err)
	}
	if len(aliceList.Sessions) > 2 {
		t.Fatalf("session cap exceeded: %d > 2", len(aliceList.Sessions))
	}

	// Logout revokes the current session; logout-all revokes every session.
	s4, err := aliceBasic.CreateSession()
	if err != nil {
		t.Fatal(err)
	}
	s4Client := client.New(env.addr, client.WithBearerToken(s4.Token))
	if err := s4Client.Logout(); err != nil {
		t.Fatalf("logout: %v", err)
	}
	if status := clientStatus(t, s4Client, func() error { _, err := s4Client.WhoAmI(); return err }); status != http.StatusUnauthorized {
		t.Fatalf("logged-out session status=%d, want 401", status)
	}
	s5, err := aliceBasic.CreateSession()
	if err != nil {
		t.Fatal(err)
	}
	s6, err := aliceBasic.CreateSession()
	if err != nil {
		t.Fatal(err)
	}
	if err := aliceBasic.LogoutAll(); err != nil {
		t.Fatalf("logout all: %v", err)
	}
	for _, token := range []string{s5.Token, s6.Token} {
		c := client.New(env.addr, client.WithBearerToken(token))
		if status := clientStatus(t, c, func() error { _, err := c.WhoAmI(); return err }); status != http.StatusUnauthorized {
			t.Fatalf("logout-all left session valid: %d", status)
		}
	}

	// Password rotation revokes sessions and removes old Basic credentials.
	s7, err := aliceBasic.CreateSession()
	if err != nil {
		t.Fatal(err)
	}
	nextPass := testAuthValue("alice", "sess", "rotated", "13")
	if err := env.admin.RotatePassword(alice.ID, nextPass); err != nil {
		t.Fatalf("rotate password: %v", err)
	}
	s7Client := client.New(env.addr, client.WithBearerToken(s7.Token))
	if status := clientStatus(t, s7Client, func() error { _, err := s7Client.WhoAmI(); return err }); status != http.StatusUnauthorized {
		t.Fatalf("session after password rotation status=%d, want 401", status)
	}
	if _, err := client.New(env.addr, client.WithBasicAuth("alice", nextPass)).WhoAmI(); err != nil {
		t.Fatalf("new password denied: %v", err)
	}

	// Session lifecycle and revocation events are in the security stream.
	sec, err := os.ReadFile(env.d.securityAuditLogPath())
	if err != nil {
		t.Fatal(err)
	}
	for _, event := range []string{"session.created", "session.rotated", "session.revoked", "auth.logout"} {
		if !strings.Contains(string(sec), `"`+event+`"`) {
			t.Errorf("security audit missing %q", event)
		}
	}
}

func TestIdentityV2MigrationRefusalAndStrictState(t *testing.T) {
	state := t.TempDir()
	res, err := migrations.Apply(state, migrations.Options{})
	if err != nil {
		t.Fatalf("apply migrations: %v", err)
	}
	if res.After["identity"] != 2 {
		t.Fatalf("identity migration version = %d, want 2", res.After["identity"])
	}
	for _, dir := range []string{"providers", "invites", "links"} {
		info, err := os.Stat(filepath.Join(state, "identity", dir))
		if err != nil || info.Mode().Perm() != 0o700 {
			t.Fatalf("identity/%s mode/info = %v err=%v", dir, info, err)
		}
	}
	// Newer provider record schemaVersion is refused by loaders and migration.
	providerPath := filepath.Join(state, "identity", "providers", "pvd_future.json")
	if err := os.WriteFile(providerPath, []byte(`{"schemaVersion":99,"id":"pvd_future","issuerUrl":"https://idp.example.test","clientId":"c"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	d := &daemon{state: state}
	if _, err := d.loadIdentityState(); err == nil || !strings.Contains(err.Error(), "newer") {
		t.Fatalf("newer provider record load error = %v, want newer-state refusal", err)
	}
	// Reapplying migrations over a newer identity-v2 record refuses to
	// downgrade (fresh migration metadata forces v1/v2 to run).
	if err := os.RemoveAll(filepath.Join(state, "metadata")); err != nil {
		t.Fatal(err)
	}
	if _, err := migrations.Apply(state, migrations.Options{}); err == nil || !strings.Contains(err.Error(), "newer") {
		t.Fatalf("migration with newer provider record error = %v, want newer refusal", err)
	}
}

func TestSessionCookieTLSRequirementAndAttributes(t *testing.T) {
	env := newIdentityTestEnv(t, client.AuthModeRBAC, "", "")
	// Non-loopback plain HTTP cookie issuance is refused.
	req := httptest.NewRequest(http.MethodGet, "http://example.com:8080/auth/callback", nil)
	rec := httptest.NewRecorder()
	if err := env.d.setSessionCookie(rec, req, "ssn_ses_placeholder_secret", time.Now().Add(time.Hour)); err == nil {
		t.Fatal("plain HTTP non-loopback cookie issuance accepted")
	} else {
		var apiErr *apiStatusError
		if !errorsAs(err, &apiErr) || apiErr.code != "session_cookie_requires_tls" {
			t.Fatalf("unexpected TLS error: %v", err)
		}
	}
	// Loopback plain HTTP is allowed for local development with HttpOnly,
	// SameSite=Lax, Path=/, and no Secure attribute.
	req = httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8080/auth/callback", nil)
	rec = httptest.NewRecorder()
	if err := env.d.setSessionCookie(rec, req, "ssn_ses_placeholder_secret", time.Now().Add(time.Hour)); err != nil {
		t.Fatalf("loopback cookie: %v", err)
	}
	ck := rec.Result().Cookies()
	if len(ck) != 1 || ck[0].Name != cookieNamePlain || !ck[0].HttpOnly || ck[0].Secure || ck[0].SameSite != http.SameSiteLaxMode || ck[0].Path != "/" || ck[0].Domain != "" {
		t.Fatalf("loopback cookie attributes = %+v", ck)
	}
	// HTTPS uses the __Host- prefix with Secure.
	req = httptest.NewRequest(http.MethodGet, "https://example.com/auth/callback", nil)
	rec = httptest.NewRecorder()
	if err := env.d.setSessionCookie(rec, req, "ssn_ses_placeholder_secret", time.Now().Add(time.Hour)); err != nil {
		t.Fatalf("https cookie: %v", err)
	}
	ck = rec.Result().Cookies()
	if len(ck) != 1 || ck[0].Name != cookieNameSecure || !ck[0].Secure || !ck[0].HttpOnly || ck[0].Path != "/" || ck[0].Domain != "" {
		t.Fatalf("secure cookie attributes = %+v", ck)
	}
}

func TestInvitesLocalLifecycleRedemptionAndRateLimit(t *testing.T) {
	adminUser := testAuthValue("compat", "inv", "5")
	adminPass := testAuthValue("compat", "inv", "pw", "6")
	env := newIdentityTestEnv(t, client.AuthModeRBAC, adminUser, adminPass)

	alicePass := testAuthValue("alice", "inv", "pw", "7")
	alice, err := env.admin.CreatePrincipal(client.CreatePrincipalRequest{Kind: client.PrincipalKindOperator, Name: "alice", Password: alicePass})
	if err != nil {
		t.Fatal(err)
	}
	aliceBasic := client.New(env.addr, client.WithBasicAuth("alice", alicePass))
	if status := clientStatus(t, aliceBasic, func() error { _, err := aliceBasic.ListInvites(); return err }); status != http.StatusForbidden {
		t.Fatalf("non-admin invite list status=%d, want 403", status)
	}

	res, err := env.admin.CreateInvite(client.InviteCreateRequest{TargetKind: client.InviteTargetLocal, TargetUsername: "carol"})
	if err != nil {
		t.Fatalf("create invite: %v", err)
	}
	if !strings.HasPrefix(res.Secret, inviteTokenPrefix) || res.ID == "" || res.TargetUsername != "carol" {
		t.Fatalf("invite create result = %+v", res)
	}
	inviteFile := filepath.Join(env.state, stateinventory.RootIdentity, "invites", res.ID+".json")
	rawInvite, err := os.ReadFile(inviteFile)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawInvite), res.Secret) || !strings.Contains(string(rawInvite), "sha256:") {
		t.Fatalf("invite state must store only a hash: %s", rawInvite)
	}
	if info, _ := os.Stat(inviteFile); info == nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("invite file mode = %v, want 0600", info)
	}
	list, err := env.admin.ListInvites()
	if err != nil || len(list.Invites) != 1 || list.Invites[0].ID != res.ID {
		t.Fatalf("invite list = %+v err=%v", list, err)
	}
	listRaw, _ := json.Marshal(list)
	if strings.Contains(string(listRaw), res.Secret) || strings.Contains(string(listRaw), "hash") {
		t.Fatalf("invite list leaked secret/hash: %s", listRaw)
	}

	// Wrong secret, expired, revoked, and replayed invites are uniform 404.
	if status := clientStatus(t, client.New(env.addr), func() error {
		_, err := client.New(env.addr).RedeemInvite(res.ID, client.InviteRedeemRequest{Secret: "wrong-invite-secret", Password: testAuthValue("carol", "pw", "111")})
		return err
	}); status != http.StatusNotFound {
		t.Fatalf("wrong invite secret status=%d, want 404", status)
	}
	carolPass := testAuthValue("carol", "inv", "pw", "8")
	redeem, err := client.New(env.addr).RedeemInvite(res.ID, client.InviteRedeemRequest{Secret: res.Secret, Password: carolPass})
	if err != nil {
		t.Fatalf("redeem invite: %v", err)
	}
	if redeem.Principal.Name != "carol" || redeem.Principal.Status != client.PrincipalStatusActive || redeem.Principal.LifecycleState != client.LifecycleStateActive {
		t.Fatalf("redeemed principal = %+v", redeem.Principal)
	}
	if _, err := client.New(env.addr, client.WithBasicAuth("carol", carolPass)).WhoAmI(); err != nil {
		t.Fatalf("redeemed local login denied: %v", err)
	}
	if status := clientStatus(t, client.New(env.addr), func() error {
		_, err := client.New(env.addr).RedeemInvite(res.ID, client.InviteRedeemRequest{Secret: res.Secret, Password: carolPass})
		return err
	}); status != http.StatusNotFound {
		t.Fatalf("replayed invite status=%d, want 404", status)
	}

	// Revoked invite.
	rev, err := env.admin.CreateInvite(client.InviteCreateRequest{TargetKind: client.InviteTargetLocal, TargetUsername: "dana"})
	if err != nil {
		t.Fatal(err)
	}
	if err := env.admin.RevokeInvite(rev.ID); err != nil {
		t.Fatal(err)
	}
	if status := clientStatus(t, client.New(env.addr), func() error {
		_, err := client.New(env.addr).RedeemInvite(rev.ID, client.InviteRedeemRequest{Secret: rev.Secret, Password: testAuthValue("dana", "pw", "222")})
		return err
	}); status != http.StatusNotFound {
		t.Fatalf("revoked invite status=%d, want 404", status)
	}

	// Expired invite (mutate stored expiry deterministically).
	exp, err := env.admin.CreateInvite(client.InviteCreateRequest{TargetKind: client.InviteTargetLocal, TargetUsername: "erin"})
	if err != nil {
		t.Fatal(err)
	}
	env.d.identityMu.Lock()
	st, err := env.d.loadIdentityStateLocked()
	if err != nil {
		env.d.identityMu.Unlock()
		t.Fatal(err)
	}
	inv := st.invites[exp.ID]
	inv.ExpiresAt = time.Now().UTC().Add(-time.Minute).Format(time.RFC3339Nano)
	if err := env.d.saveInviteLocked(inv); err != nil {
		env.d.identityMu.Unlock()
		t.Fatal(err)
	}
	env.d.identityMu.Unlock()
	if status := clientStatus(t, client.New(env.addr), func() error {
		_, err := client.New(env.addr).RedeemInvite(exp.ID, client.InviteRedeemRequest{Secret: exp.Secret, Password: testAuthValue("erin", "pw", "333")})
		return err
	}); status != http.StatusNotFound {
		t.Fatalf("expired invite status=%d, want 404", status)
	}

	// Validation: invalid target/username/expiry.
	if status := clientStatus(t, env.admin, func() error {
		_, err := env.admin.CreateInvite(client.InviteCreateRequest{TargetKind: client.InviteTargetLocal, TargetUsername: "bad name!"})
		return err
	}); status != http.StatusBadRequest {
		t.Fatalf("invalid invite username status=%d, want 400", status)
	}
	if status := clientStatus(t, env.admin, func() error {
		_, err := env.admin.CreateInvite(client.InviteCreateRequest{TargetKind: client.InviteTargetLocal, TargetUsername: "frank", ExpiresAt: time.Now().UTC().Add(30 * 24 * time.Hour).Format(time.RFC3339)})
		return err
	}); status != http.StatusBadRequest {
		t.Fatalf("over-long invite expiry status=%d, want 400", status)
	}

	// Redemption is rate limited per source address.
	rl, err := env.admin.CreateInvite(client.InviteCreateRequest{TargetKind: client.InviteTargetLocal, TargetUsername: "gina"})
	if err != nil {
		t.Fatal(err)
	}
	limited := false
	for range 25 {
		_, err := client.New(env.addr).RedeemInvite(rl.ID, client.InviteRedeemRequest{Secret: "wrong-secret-value", Password: testAuthValue("gina", "pw", "444")})
		var apiErr *client.Error
		if errorsAs(err, &apiErr) && apiErr.Status == http.StatusTooManyRequests {
			limited = true
			break
		}
	}
	if !limited {
		t.Fatal("invite redemption was not rate limited")
	}

	// Audit events exist and never contain secrets or password material.
	sec, err := os.ReadFile(env.d.securityAuditLogPath())
	if err != nil {
		t.Fatal(err)
	}
	secText := string(sec)
	for _, event := range []string{"invite.created", "invite.redeemed", "invite.revoked"} {
		if !strings.Contains(secText, `"`+event+`"`) {
			t.Errorf("security audit missing %q", event)
		}
	}
	for _, leak := range []string{res.Secret, rev.Secret, exp.Secret, carolPass, "wrong-invite-secret"} {
		if leak != "" && strings.Contains(secText, leak) {
			t.Fatalf("security audit leaked invite/password material %q", leak)
		}
	}
	_ = alice
}

func TestUserLifecycleSuspendRestoreDeleteAndGuards(t *testing.T) {
	adminUser := testAuthValue("compat", "life", "5")
	adminPass := testAuthValue("compat", "life", "pw", "6")
	env := newIdentityTestEnv(t, client.AuthModeRBAC, adminUser, adminPass)
	setupProjectWorkspace(t, env)

	alicePass := testAuthValue("alice", "life", "pw", "7")
	alice, err := env.admin.CreatePrincipal(client.CreatePrincipalRequest{Kind: client.PrincipalKindOperator, Name: "alice", Password: alicePass})
	if err != nil {
		t.Fatal(err)
	}
	workspaceAccessID(t, env.admin, "ml-platform", alice.ID, client.RoleOwner, "", "")
	aliceBasic := client.New(env.addr, client.WithBasicAuth("alice", alicePass))
	sess, err := aliceBasic.CreateSession()
	if err != nil {
		t.Fatal(err)
	}
	sessClient := client.New(env.addr, client.WithBearerToken(sess.Token))

	// Suspend revokes sessions, blocks password login, retains bindings.
	suspended, err := env.admin.SuspendPrincipal(alice.ID, client.PrincipalLifecycleRequest{Reason: "investigation"})
	if err != nil {
		t.Fatalf("suspend: %v", err)
	}
	if suspended.LifecycleState != client.LifecycleStateSuspended || suspended.Status != client.PrincipalStatusDisabled || suspended.SuspendedAt == "" || suspended.SuspendedBy != compatPrincipalID {
		t.Fatalf("suspended principal = %+v", suspended)
	}
	if status := clientStatus(t, sessClient, func() error { _, err := sessClient.WhoAmI(); return err }); status != http.StatusUnauthorized {
		t.Fatalf("suspended session status=%d, want 401", status)
	}
	if status := clientStatus(t, aliceBasic, func() error { _, err := aliceBasic.WhoAmI(); return err }); status != http.StatusUnauthorized {
		t.Fatalf("suspended password login status=%d, want 401", status)
	}
	wsAccess, err := env.admin.GetWorkspaceAccess("ml-platform")
	if err != nil {
		t.Fatal(err)
	}
	foundBinding := false
	for _, b := range wsAccess.Bindings {
		if b.PrincipalID == alice.ID {
			foundBinding = true
		}
	}
	if !foundBinding {
		t.Fatal("suspend removed workspace bindings (must remain inert)")
	}

	// Restore does not resurrect revoked sessions.
	restored, err := env.admin.RestorePrincipal(alice.ID)
	if err != nil {
		t.Fatalf("restore: %v", err)
	}
	if restored.LifecycleState != client.LifecycleStateActive || restored.Status != client.PrincipalStatusActive || restored.SuspendedAt != "" {
		t.Fatalf("restored principal = %+v", restored)
	}
	if status := clientStatus(t, sessClient, func() error { _, err := sessClient.WhoAmI(); return err }); status != http.StatusUnauthorized {
		t.Fatalf("restored old session status=%d, want 401", status)
	}
	if _, err := aliceBasic.WhoAmI(); err != nil {
		t.Fatalf("restored password login denied: %v", err)
	}

	// Self-suspension is rejected.
	if _, err := env.admin.AddInstanceBinding(client.InstanceAccessGrant{PrincipalID: alice.ID, Role: client.RoleInstanceAdmin}); err != nil {
		t.Fatal(err)
	}
	adminAliceSess, err := aliceBasic.CreateSession()
	if err != nil {
		t.Fatal(err)
	}
	adminAlice := client.New(env.addr, client.WithBearerToken(adminAliceSess.Token))
	if status := clientStatus(t, adminAlice, func() error {
		_, err := adminAlice.SuspendPrincipal(alice.ID, client.PrincipalLifecycleRequest{})
		return err
	}); status != http.StatusForbidden {
		t.Fatalf("self-suspend status=%d, want 403", status)
	}

	// Last workspace owner protection (non-default workspace).
	if status := clientStatus(t, env.admin, func() error {
		_, err := env.admin.DeletePrincipal(alice.ID)
		return err
	}); status != http.StatusConflict {
		t.Fatalf("delete last workspace owner status=%d, want 409", status)
	}
	bobPass := testAuthValue("bob", "life", "pw", "8")
	bob, err := env.admin.CreatePrincipal(client.CreatePrincipalRequest{Kind: client.PrincipalKindOperator, Name: "bob", Password: bobPass})
	if err != nil {
		t.Fatal(err)
	}
	workspaceAccessID(t, env.admin, "ml-platform", bob.ID, client.RoleOwner, "", "")

	// Delete removes bindings, revokes credentials, and tombstones.
	deleted, err := env.admin.DeletePrincipal(alice.ID)
	if err != nil {
		t.Fatalf("delete principal: %v", err)
	}
	if deleted.LifecycleState != client.LifecycleStateDeleted || deleted.Status != client.PrincipalStatusDisabled || deleted.DeletedAt == "" || deleted.DeletedBy != compatPrincipalID {
		t.Fatalf("deleted principal = %+v", deleted)
	}
	if status := clientStatus(t, adminAlice, func() error { _, err := adminAlice.WhoAmI(); return err }); status != http.StatusUnauthorized {
		t.Fatalf("deleted principal session status=%d, want 401", status)
	}
	if status := clientStatus(t, aliceBasic, func() error { _, err := aliceBasic.WhoAmI(); return err }); status != http.StatusUnauthorized {
		t.Fatalf("deleted principal login status=%d, want 401", status)
	}
	wsAccess, err = env.admin.GetWorkspaceAccess("ml-platform")
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range wsAccess.Bindings {
		if b.PrincipalID == alice.ID {
			t.Fatalf("deleted principal binding remained: %+v", b)
		}
	}
	instAccess, err := env.admin.GetInstanceAccess()
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range instAccess.Bindings {
		if b.PrincipalID == alice.ID {
			t.Fatalf("deleted principal instance binding remained: %+v", b)
		}
	}
	// Tombstone record remains inspectable for audit attribution.
	inspected, err := env.admin.GetPrincipal(alice.ID)
	if err != nil || inspected.LifecycleState != client.LifecycleStateDeleted {
		t.Fatalf("tombstone inspect = %+v err=%v", inspected, err)
	}

	// Explicit admin restore of a tombstoned principal re-enables login.
	restored, err = env.admin.RestorePrincipal(alice.ID)
	if err != nil {
		t.Fatalf("restore deleted: %v", err)
	}
	if restored.LifecycleState != client.LifecycleStateActive || restored.Status != client.PrincipalStatusActive || restored.DeletedAt != "" {
		t.Fatalf("restored deleted principal = %+v", restored)
	}
	if _, err := client.New(env.addr, client.WithBasicAuth("alice", alicePass)).WhoAmI(); err != nil {
		t.Fatalf("restored deleted login denied: %v", err)
	}

	// Last active instance-admin protection with no compatibility path.
	adminPass2 := testAuthValue("admin2", "life", "pw", "9")
	admin2, err := env.admin.CreatePrincipal(client.CreatePrincipalRequest{Kind: client.PrincipalKindOperator, Name: "admin2", Password: adminPass2})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.admin.AddInstanceBinding(client.InstanceAccessGrant{PrincipalID: admin2.ID, Role: client.RoleInstanceAdmin}); err != nil {
		t.Fatal(err)
	}
	admin2Basic := client.New(env.addr, client.WithBasicAuth("admin2", adminPass2))
	admin2Sess, err := admin2Basic.CreateSession()
	if err != nil {
		t.Fatal(err)
	}
	admin2Client := client.New(env.addr, client.WithBearerToken(admin2Sess.Token))
	// Remove compatibility credential path to exercise the guard.
	env.d.auth = authConfig{Mode: client.AuthModeRBAC}
	if status := clientStatus(t, admin2Client, func() error {
		_, err := admin2Client.DeletePrincipal(admin2.ID)
		return err
	}); status != http.StatusConflict {
		t.Fatalf("delete last admin status=%d, want 409", status)
	}
	// Self-delete succeeds when another active admin remains, and tears down
	// the caller's session.
	if _, err := admin2Client.AddInstanceBinding(client.InstanceAccessGrant{PrincipalID: alice.ID, Role: client.RoleInstanceAdmin}); err != nil {
		t.Fatalf("grant second admin: %v", err)
	}
	if _, err := admin2Client.DeletePrincipal(admin2.ID); err != nil {
		t.Fatalf("self delete with remaining admin: %v", err)
	}
	if status := clientStatus(t, admin2Client, func() error { _, err := admin2Client.WhoAmI(); return err }); status != http.StatusUnauthorized {
		t.Fatalf("self-deleted session status=%d, want 401", status)
	}
	sec, err := os.ReadFile(env.d.securityAuditLogPath())
	if err != nil {
		t.Fatal(err)
	}
	for _, event := range []string{"principal.suspended", "principal.restored", "principal.deleted"} {
		if !strings.Contains(string(sec), `"`+event+`"`) {
			t.Errorf("security audit missing %q", event)
		}
	}
}

func TestOIDCProviderConfigValidationAdminScopeAndState(t *testing.T) {
	adminUser := testAuthValue("compat", "prov", "5")
	adminPass := testAuthValue("compat", "prov", "pw", "6")
	env := newIdentityTestEnv(t, client.AuthModeRBAC, adminUser, adminPass)
	setupProjectWorkspace(t, env)

	alicePass := testAuthValue("alice", "prov", "pw", "7")
	if _, err := env.admin.CreatePrincipal(client.CreatePrincipalRequest{Kind: client.PrincipalKindOperator, Name: "alice", Password: alicePass}); err != nil {
		t.Fatal(err)
	}
	aliceBasic := client.New(env.addr, client.WithBasicAuth("alice", alicePass))
	if status := clientStatus(t, aliceBasic, func() error { _, err := aliceBasic.ListOIDCProviders(); return err }); status != http.StatusForbidden {
		t.Fatalf("non-admin provider list status=%d, want 403", status)
	}
	if status := clientStatus(t, aliceBasic, func() error {
		_, err := aliceBasic.CreateOIDCProvider(client.OIDCProvider{})
		return err
	}); status != http.StatusForbidden {
		t.Fatalf("non-admin provider create status=%d, want 403", status)
	}

	secretValue := testAuthValue("oidc", "client", "fixture", "77")
	if err := env.admin.CreateSecret("oidc-secret", map[string]string{"clientSecret": secretValue}); err != nil {
		t.Fatalf("seed secret: %v", err)
	}
	valid := client.OIDCProvider{
		ID:               "idp-one",
		Name:             "Test IdP",
		Enabled:          true,
		ProvisioningMode: client.ProvisioningInviteOnly,
		IssuerURL:        "https://idp.example.test",
		ClientID:         "sandman-client",
		ClientSecretRef:  "oidc-secret",
		RedirectURIs:     []string{"https://sandman.example.test/auth/callback"},
		Scopes:           []string{"openid", "profile", "email"},
		Algorithms:       []string{"ES256"},
		AllowBrowser:     true,
	}

	invalidCases := []struct {
		name   string
		mutate func(*client.OIDCProvider)
	}{
		{"plain-http non-loopback issuer", func(p *client.OIDCProvider) { p.IssuerURL = "http://idp.example.test" }},
		{"wildcard redirect", func(p *client.OIDCProvider) { p.RedirectURIs = []string{"https://sandman.example.test/auth/callback*"} }},
		{"non-loopback http redirect", func(p *client.OIDCProvider) { p.RedirectURIs = []string{"http://sandman.example.test/auth/callback"} }},
		{"missing openid scope", func(p *client.OIDCProvider) { p.Scopes = []string{"profile"} }},
		{"symmetric algorithm", func(p *client.OIDCProvider) { p.Algorithms = []string{"HS256"} }},
		{"alg none", func(p *client.OIDCProvider) { p.Algorithms = []string{"none"} }},
		{"jit-domain without allowlist", func(p *client.OIDCProvider) { p.ProvisioningMode = client.ProvisioningJITDomain }},
		{"jit-group without mapping", func(p *client.OIDCProvider) { p.ProvisioningMode = client.ProvisioningJITGroup }},
		{"post logout not in redirect uris", func(p *client.OIDCProvider) { p.PostLogoutRedirectURI = "https://other.example.test/out" }},
		{"instance mapping without flag", func(p *client.OIDCProvider) {
			p.GroupMappings = []client.GroupMapping{{Group: "ops", Role: client.RoleInstanceAdmin, Scope: client.AccessScope{Workspace: "ml-platform"}}}
		}},
		{"workspace mapping missing workspace", func(p *client.OIDCProvider) {
			p.GroupMappings = []client.GroupMapping{{Group: "devs", Role: client.RoleViewer}}
		}},
		{"invalid provisioning mode", func(p *client.OIDCProvider) { p.ProvisioningMode = "open" }},
		{"negative clock skew", func(p *client.OIDCProvider) { p.ClockSkewSeconds = -1 }},
	}
	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			p := valid
			tc.mutate(&p)
			if status := clientStatus(t, env.admin, func() error {
				_, err := env.admin.CreateOIDCProvider(p)
				return err
			}); status != http.StatusBadRequest {
				t.Fatalf("invalid provider status=%d, want 400", status)
			}
		})
	}
	// Strict decode rejects a plaintext clientSecret field.
	rawReq, _ := http.NewRequest(http.MethodPost, "http://"+env.addr+"/api/v1/auth/providers", bytes.NewReader([]byte(`{"id":"x","issuerUrl":"https://idp.example.test","clientId":"c","clientSecret":"leaked-value"}`)))
	rawReq.SetBasicAuth(adminUser, adminPass)
	resp, err := http.DefaultClient.Do(rawReq)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("provider body with clientSecret status=%d, want 400", resp.StatusCode)
	}

	created, err := env.admin.CreateOIDCProvider(valid)
	if err != nil {
		t.Fatalf("create valid provider: %v", err)
	}
	if created.ID != "idp-one" || !created.Enabled || created.ClientSecretRef != "oidc-secret" || created.ClientSecretRef == secretValue {
		t.Fatalf("created provider = %+v", created)
	}
	providerFile := filepath.Join(env.state, stateinventory.RootIdentity, "providers", "idp-one.json")
	rawProvider, err := os.ReadFile(providerFile)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawProvider), secretValue) {
		t.Fatal("provider state contains the client secret value")
	}
	if info, _ := os.Stat(providerFile); info == nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("provider file mode = %v, want 0600", info)
	}
	list, err := env.admin.ListOIDCProviders()
	if err != nil || len(list.Providers) != 1 || list.Providers[0].ID != "idp-one" {
		t.Fatalf("provider list = %+v err=%v", list, err)
	}
	listRaw, _ := json.Marshal(list)
	if strings.Contains(string(listRaw), secretValue) {
		t.Fatal("provider list leaked client secret")
	}
	if status := clientStatus(t, env.admin, func() error {
		_, err := env.admin.CreateOIDCProvider(valid)
		return err
	}); status != http.StatusConflict {
		t.Fatalf("duplicate provider status=%d, want 409", status)
	}
	// Backup includes the non-secret provider record and excludes secrets.
	var buf bytes.Buffer
	if err := env.admin.Backup(&buf); err != nil {
		t.Fatalf("backup: %v", err)
	}
	files := backupFilesForTest(t, buf.Bytes())
	if _, ok := files["identity/providers/idp-one.json"]; !ok {
		t.Fatal("backup missing provider config")
	}
	for path, body := range files {
		if strings.HasPrefix(path, "secrets/") {
			t.Fatalf("backup contains secret store entry %q", path)
		}
		if strings.Contains(string(body), secretValue) {
			t.Fatalf("backup entry %q leaked client secret", path)
		}
	}

	// Update/delete are audited and remove the record; delete revokes nothing
	// it does not own.
	disabled := valid
	disabled.Enabled = false
	if _, err := env.admin.UpdateOIDCProvider("idp-one", disabled); err != nil {
		t.Fatalf("update provider: %v", err)
	}
	if err := env.admin.DeleteOIDCProvider("idp-one"); err != nil {
		t.Fatalf("delete provider: %v", err)
	}
	if _, err := os.Stat(providerFile); !os.IsNotExist(err) {
		t.Fatalf("provider file remained after delete: %v", err)
	}
	if status := clientStatus(t, env.admin, func() error { _, err := env.admin.GetOIDCProvider("idp-one"); return err }); status != http.StatusNotFound {
		t.Fatalf("deleted provider inspect status=%d, want 404", status)
	}
	sec, err := os.ReadFile(env.d.securityAuditLogPath())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(sec), `"oidc.provider.changed"`) {
		t.Fatal("security audit missing oidc.provider.changed")
	}
	if strings.Contains(string(sec), secretValue) || strings.Contains(string(sec), "leaked-value") {
		t.Fatal("security audit leaked client secret material")
	}

	// OIDC/invite/provider surfaces are unavailable outside rbac mode.
	legacyUser := testAuthValue("legacy", "prov", "1")
	legacyPass := testAuthValue("legacy", "prov", "pw", "2")
	legacy := newIdentityTestEnv(t, client.AuthModeLegacyBasic, legacyUser, legacyPass)
	if status := clientStatus(t, legacy.admin, func() error { _, err := legacy.admin.ListOIDCProviders(); return err }); status != http.StatusNotFound {
		t.Fatalf("legacy provider list status=%d, want 404", status)
	}
	if status := clientStatus(t, legacy.admin, func() error { _, err := legacy.admin.ListInvites(); return err }); status != http.StatusNotFound {
		t.Fatalf("legacy invite list status=%d, want 404", status)
	}
}

func rawRequest(t *testing.T, env *identityTestEnv, method, path string, body []byte, headers map[string]string) (string, int) {
	t.Helper()
	var rdr io.Reader
	if body != nil {
		rdr = bytes.NewReader(body)
	}
	req, err := http.NewRequest(method, "http://"+env.addr+path, rdr)
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw), resp.StatusCode
}

func basicHeader(user, pass string) string {
	return "Basic " + base64.StdEncoding.EncodeToString([]byte(user+":"+pass))
}
