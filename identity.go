package main

// Project-scoped identity, service accounts, role bindings, and local
// authentication/authorization (ADR 0015 bounded slice).
//
// State layout:
//
//	identity/principals/<id>.json  local users and service accounts (salted
//	                               password hashes, never plaintext)
//	identity/tokens/<id>.json      service token metadata (SHA-256 hash only)
//	workspaces/access.json         versioned role bindings (instance and
//	                               workspace/environment/project scopes)
//
// Ephemeral local session credentials live in memory only and disappear on
// restart. Legacy HTTP Basic Auth maps to the built-in compatibility
// principal basic-operator (instance-admin + owner on every workspace) and
// stores no state. When auth mode is disabled every request is allowed with
// an anonymous actor; when it is legacy-basic the configured credential
// remains the single global operator, preserving historical behavior.

import (
	"bytes"
	"context"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"sandman/client"
	"sandman/internal/stateinventory"
	"sandman/internal/store"
	"sandman/internal/workspace"
)

const (
	identitySchemaVersion = 1
	accessSchemaVersion   = 1

	compatPrincipalID   = "basic-operator"
	compatPrincipalName = "basic-operator"

	principalIDPrefix = "prn_"
	tokenIDPrefix     = "tok_"
	bindingIDPrefix   = "bnd_"
	sessionIDPrefix   = "ses_"

	serviceTokenPrefix = "smn_"
	sessionTokenPrefix = "ssn_"

	passwordHashScheme     = "pbkdf2-sha256"
	passwordHashIterations = 60000
	passwordHashKeyLen     = 32
	minPasswordLength      = 8

	defaultSessionTTL = 12 * time.Hour
	maxTokenBytes     = 512
	maxAccessBindings = 4096
)

var errIdentityNewerState = errors.New("identity state written by a newer sandman release")

// Permission names are server-side authorization actions. Roles are fixed
// built-in allow grants; there are no explicit deny rules.
const (
	permWorkspaceRead  = "workspace.read"
	permWorkspaceWrite = "workspace.write"
	permWorkspaceDel   = "workspace.delete"
	permOwnershipWrite = "ownership.write"
	permAccessRead     = "access.read"
	permAccessWrite    = "access.write"
	permRepoRead       = "repo.read"
	permRepoWrite      = "repo.write"
	permPipelineRead   = "pipeline.read"
	permPipelineWrite  = "pipeline.write"
	permPipelineRun    = "pipeline.run"
	permJobRead        = "job.read"
	permJobControl     = "job.control"
	permSecretRead     = "secret.read"
	permSecretWrite    = "secret.write"
	permSvcAcctRead    = "serviceaccount.read"
	permSvcAcctWrite   = "serviceaccount.write"
	permIdentityAdmin  = "identity.admin"
	permBackupRead     = "backup.read"
	permAuditRead      = "audit.read"
	permSystemAdmin    = "system.admin"
	permInstanceRead   = "instance.read"
)

var allPermissions = []string{
	permWorkspaceRead, permWorkspaceWrite, permWorkspaceDel, permOwnershipWrite,
	permAccessRead, permAccessWrite,
	permRepoRead, permRepoWrite,
	permPipelineRead, permPipelineWrite, permPipelineRun,
	permJobRead, permJobControl,
	permSecretRead, permSecretWrite,
	permSvcAcctRead, permSvcAcctWrite,
	permIdentityAdmin, permBackupRead, permAuditRead, permSystemAdmin, permInstanceRead,
}

// rolePermissions is the bounded built-in permission matrix. Higher
// workspace roles are cumulative supersets; instance-admin holds every
// permission while instance-auditor is read-only.
var rolePermissions = map[string]map[string]bool{
	client.RoleViewer: setOf(
		permWorkspaceRead, permRepoRead, permPipelineRead, permJobRead,
	),
	client.RoleOperator: setOf(
		permWorkspaceRead, permRepoRead, permPipelineRead, permJobRead,
		permPipelineRun, permJobControl,
	),
	client.RoleEditor: setOf(
		permWorkspaceRead, permRepoRead, permPipelineRead, permJobRead,
		permPipelineRun, permJobControl,
		permRepoWrite, permPipelineWrite,
	),
	client.RoleAdmin: setOf(
		permWorkspaceRead, permRepoRead, permPipelineRead, permJobRead,
		permPipelineRun, permJobControl,
		permRepoWrite, permPipelineWrite,
		permSecretRead, permSecretWrite,
	),
	client.RoleOwner: setOf(
		permWorkspaceRead, permWorkspaceWrite, permWorkspaceDel, permOwnershipWrite,
		permAccessRead, permAccessWrite,
		permRepoRead, permRepoWrite,
		permPipelineRead, permPipelineWrite, permPipelineRun,
		permJobRead, permJobControl,
		permSecretRead, permSecretWrite,
		permSvcAcctRead, permSvcAcctWrite,
	),
	client.RoleInstanceAdmin: setOf(allPermissions...),
	client.RoleInstanceAuditor: setOf(
		permInstanceRead, permAuditRead,
		permWorkspaceRead, permRepoRead, permPipelineRead, permJobRead,
	),
}

// workspaceRoleRank orders workspace roles for precedence diagnostics and
// deterministic summaries. Effective permissions are the union of applicable
// bindings; cumulative roles mean the highest applicable role grants the
// same set.
var workspaceRoleRank = map[string]int{
	client.RoleViewer:   1,
	client.RoleOperator: 2,
	client.RoleEditor:   3,
	client.RoleAdmin:    4,
	client.RoleOwner:    5,
}

func setOf(values ...string) map[string]bool {
	m := make(map[string]bool, len(values))
	for _, v := range values {
		m[v] = true
	}
	return m
}

func isWorkspaceRole(role string) bool {
	_, ok := workspaceRoleRank[role]
	return ok
}

func isInstanceRole(role string) bool {
	return role == client.RoleInstanceAdmin || role == client.RoleInstanceAuditor
}

// ---- persisted record shapes ----

type principalRecord struct {
	SchemaVersion int `json:"schemaVersion"`
	client.Principal
	PasswordHash string `json:"passwordHash,omitempty"`
}

type tokenRecord struct {
	SchemaVersion int `json:"schemaVersion"`
	client.ServiceToken
	Hash string `json:"hash"`
}

type identityState struct {
	principals map[string]*principalRecord
	tokens     map[string]*tokenRecord
}

// ---- password and token hashing ----

func hashPassword(password string) (string, error) {
	if len(password) < minPasswordLength {
		return "", fmt.Errorf("password must be at least %d characters", minPasswordLength)
	}
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return "", fmt.Errorf("password salt: %w", err)
	}
	key, err := pbkdf2.Key(sha256.New, password, salt, passwordHashIterations, passwordHashKeyLen)
	if err != nil {
		return "", fmt.Errorf("password hash: %w", err)
	}
	return fmt.Sprintf("%s$%d$%s$%s", passwordHashScheme, passwordHashIterations,
		base64.RawStdEncoding.EncodeToString(salt),
		base64.RawStdEncoding.EncodeToString(key)), nil
}

func verifyPassword(encoded, password string) bool {
	parts := strings.Split(encoded, "$")
	if len(parts) != 4 || parts[0] != passwordHashScheme {
		return false
	}
	var iter int
	if _, err := fmt.Sscanf(parts[1], "%d", &iter); err != nil || iter < 1 || iter > 10_000_000 {
		return false
	}
	salt, err := base64.RawStdEncoding.DecodeString(parts[2])
	if err != nil || len(salt) == 0 {
		return false
	}
	want, err := base64.RawStdEncoding.DecodeString(parts[3])
	if err != nil || len(want) == 0 {
		return false
	}
	got, err := pbkdf2.Key(sha256.New, password, salt, iter, len(want))
	if err != nil {
		return false
	}
	return subtle.ConstantTimeCompare(got, want) == 1
}

func hashOpaqueToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return "sha256:" + hex.EncodeToString(sum[:])
}

// opaqueTokenFormat builds a high-entropy token whose public lookup id is
// embedded between a scheme prefix and a random secret. Only the SHA-256
// hash and public prefix are persisted; the plaintext is returned once.
func opaqueTokenFormat(scheme, idPrefix, id string) (plaintext, prefix string) {
	id = identityID(idPrefix)
	secretBytes := make([]byte, 32)
	if _, err := rand.Read(secretBytes); err != nil {
		// crypto/rand never fails on supported platforms; keep a hard
		// failure rather than minting a predictable credential.
		panic(fmt.Sprintf("sandman: random source failed: %v", err))
	}
	prefix = scheme + id
	// Hex keeps the secret alphabet disjoint from the "_" delimiter, so
	// parsing the public lookup id is unambiguous on every token.
	return prefix + "_" + hex.EncodeToString(secretBytes), prefix
}

func parseOpaqueToken(token, scheme string) (id, secret string, ok bool) {
	if len(token) > maxTokenBytes || !strings.HasPrefix(token, scheme) {
		return "", "", false
	}
	rest := strings.TrimPrefix(token, scheme)
	i := strings.LastIndex(rest, "_")
	if i <= 0 || i == len(rest)-1 {
		return "", "", false
	}
	id, secret = rest[:i], rest[i+1:]
	if id == "" || secret == "" || strings.ContainsAny(secret, "_ \t\r\n") {
		return "", "", false
	}
	return id, secret, true
}

func identityID(prefix string) string {
	b := make([]byte, 12)
	_, _ = rand.Read(b)
	return prefix + hex.EncodeToString(b)
}

func nowRFC3339() string { return time.Now().UTC().Format(time.RFC3339Nano) }

func parseOptionalTime(value string) (time.Time, error) {
	if strings.TrimSpace(value) == "" {
		return time.Time{}, nil
	}
	t, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		return time.Time{}, err
	}
	return t.UTC(), nil
}

func expired(at string, now time.Time) bool {
	if strings.TrimSpace(at) == "" {
		return false
	}
	t, err := parseOptionalTime(at)
	if err != nil {
		return true
	}
	return !t.After(now)
}

// ---- identity state IO ----

func (d *daemon) identityDir() string {
	return filepath.Join(d.state, stateinventory.RootIdentity)
}

func (d *daemon) identityPrincipalsDir() string {
	return filepath.Join(d.identityDir(), "principals")
}

func (d *daemon) identityTokensDir() string {
	return filepath.Join(d.identityDir(), "tokens")
}

func (d *daemon) accessStatePath() string {
	return filepath.Join(d.state, stateinventory.RootWorkspaces, workspace.AccessFileName)
}

func (d *daemon) ensureIdentityDirs() error {
	for _, dir := range []string{d.identityDir(), d.identityPrincipalsDir(), d.identityTokensDir()} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
		if err := os.Chmod(dir, 0o700); err != nil {
			return err
		}
	}
	return nil
}

func decodeStrictFile(path string, out any) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(out); err != nil {
		return err
	}
	var trailing any
	if err := dec.Decode(&trailing); err == nil {
		return errors.New("unexpected trailing data")
	}
	return nil
}

func (d *daemon) loadIdentityStateLocked() (*identityState, error) {
	st := &identityState{principals: map[string]*principalRecord{}, tokens: map[string]*tokenRecord{}}
	loadDir := func(dir string, visit func(name string, raw []byte) error) error {
		entries, err := os.ReadDir(dir)
		if err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return err
		}
		for _, entry := range entries {
			if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") || strings.HasPrefix(entry.Name(), ".") {
				continue
			}
			raw, err := os.ReadFile(filepath.Join(dir, entry.Name()))
			if err != nil {
				return err
			}
			if err := visit(entry.Name(), raw); err != nil {
				return fmt.Errorf("identity/%s: %w", entry.Name(), err)
			}
		}
		return nil
	}
	if err := loadDir(d.identityPrincipalsDir(), func(name string, raw []byte) error {
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.DisallowUnknownFields()
		var rec principalRecord
		if err := dec.Decode(&rec); err != nil {
			return err
		}
		if rec.SchemaVersion > identitySchemaVersion {
			return fmt.Errorf("%w: schemaVersion %d", errIdentityNewerState, rec.SchemaVersion)
		}
		if rec.SchemaVersion == 0 {
			rec.SchemaVersion = identitySchemaVersion
		}
		if rec.ID == "" || rec.ID+".json" != name {
			return fmt.Errorf("principal id %q does not match file name %q", rec.ID, name)
		}
		st.principals[rec.ID] = &rec
		return nil
	}); err != nil {
		return nil, err
	}
	if err := loadDir(d.identityTokensDir(), func(name string, raw []byte) error {
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.DisallowUnknownFields()
		var rec tokenRecord
		if err := dec.Decode(&rec); err != nil {
			return err
		}
		if rec.SchemaVersion > identitySchemaVersion {
			return fmt.Errorf("%w: schemaVersion %d", errIdentityNewerState, rec.SchemaVersion)
		}
		if rec.SchemaVersion == 0 {
			rec.SchemaVersion = identitySchemaVersion
		}
		if rec.ID == "" || rec.ID+".json" != name {
			return fmt.Errorf("token id %q does not match file name %q", rec.ID, name)
		}
		st.tokens[rec.ID] = &rec
		return nil
	}); err != nil {
		return nil, err
	}
	return st, nil
}

func (d *daemon) loadIdentityState() (*identityState, error) {
	d.identityMu.Lock()
	defer d.identityMu.Unlock()
	return d.loadIdentityStateLocked()
}

func (d *daemon) savePrincipalLocked(rec *principalRecord) error {
	rec.SchemaVersion = identitySchemaVersion
	return writeStateJSONAtomic(filepath.Join(d.identityPrincipalsDir(), rec.ID+".json"), rec)
}

func (d *daemon) saveTokenLocked(rec *tokenRecord) error {
	rec.SchemaVersion = identitySchemaVersion
	return writeStateJSONAtomic(filepath.Join(d.identityTokensDir(), rec.ID+".json"), rec)
}

func (d *daemon) loadAccessState() (*client.AccessState, error) {
	st := &client.AccessState{SchemaVersion: accessSchemaVersion, Version: 1,
		Bindings: []client.AccessBinding{}, InstanceBindings: []client.InstanceBinding{}}
	path := d.accessStatePath()
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return st, nil
		}
		return nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var out client.AccessState
	if err := dec.Decode(&out); err != nil {
		return nil, fmt.Errorf("workspaces/access.json: %w", err)
	}
	var trailing any
	if err := dec.Decode(&trailing); err == nil {
		return nil, errors.New("workspaces/access.json: unexpected trailing data")
	}
	if out.SchemaVersion > accessSchemaVersion {
		return nil, fmt.Errorf("%w: workspaces/access.json schemaVersion %d", errWorkspaceNewerState, out.SchemaVersion)
	}
	if out.SchemaVersion == 0 {
		out.SchemaVersion = accessSchemaVersion
	}
	if out.Version == 0 {
		out.Version = 1
	}
	if out.Bindings == nil {
		out.Bindings = []client.AccessBinding{}
	}
	if out.InstanceBindings == nil {
		out.InstanceBindings = []client.InstanceBinding{}
	}
	return &out, nil
}

func (d *daemon) saveAccessStateLocked(st *client.AccessState) error {
	st.SchemaVersion = accessSchemaVersion
	if st.Bindings == nil {
		st.Bindings = []client.AccessBinding{}
	}
	if st.InstanceBindings == nil {
		st.InstanceBindings = []client.InstanceBinding{}
	}
	if err := os.MkdirAll(filepath.Dir(d.accessStatePath()), 0o700); err != nil {
		return err
	}
	return writeStateJSONAtomic(d.accessStatePath(), st)
}

// ---- authentication context and actor ----

type requestActor struct {
	PrincipalID  string
	Kind         string
	Name         string
	AuthMethod   string
	TokenID      string
	SessionID    string
	LegacyCompat bool
	Narrowing    *client.TokenNarrowing
}

type actorContextKey struct{}

type requestAuditInfo struct {
	Actor       *requestActor
	Workspace   string
	Environment string
	Project     string
	Decision    string
	Reason      string
	Action      string
}

type auditInfoContextKey struct{}

func actorFromContext(ctx context.Context) *requestActor {
	a, _ := ctx.Value(actorContextKey{}).(*requestActor)
	return a
}

func auditInfoFromContext(ctx context.Context) *requestAuditInfo {
	info, _ := ctx.Value(auditInfoContextKey{}).(*requestAuditInfo)
	return info
}

func anonymousActor() *requestActor {
	return &requestActor{PrincipalID: "anonymous", Kind: "anonymous", Name: "anonymous", AuthMethod: "none"}
}

func compatActor() *requestActor {
	return &requestActor{
		PrincipalID:  compatPrincipalID,
		Kind:         client.PrincipalKindOperator,
		Name:         compatPrincipalName,
		AuthMethod:   "basic",
		LegacyCompat: true,
	}
}

// ---- auth mode configuration ----

func validAuthMode(mode string) bool {
	switch mode {
	case "", client.AuthModeDisabled, client.AuthModeLegacyBasic, client.AuthModeRBAC:
		return true
	}
	return false
}

func (a authConfig) effectiveMode() string {
	if a.Mode != "" {
		return a.Mode
	}
	if a.enabled() {
		return client.AuthModeLegacyBasic
	}
	return client.AuthModeDisabled
}

func resolveAuthConfigMode(user, pass, passFile, mode string) (authConfig, error) {
	if !validAuthMode(mode) {
		return authConfig{}, fmt.Errorf("invalid auth mode %q (allowed: disabled, legacy-basic, rbac)", mode)
	}
	cfg, err := resolveAuthConfig(user, pass, passFile)
	if err != nil {
		return authConfig{}, err
	}
	cfg.Mode = mode
	switch mode {
	case client.AuthModeLegacyBasic:
		if !cfg.enabled() {
			return authConfig{}, errors.New("Auth mode legacy-basic requires both -auth-user and a password")
		}
	case client.AuthModeDisabled:
		if cfg.enabled() {
			return authConfig{}, errors.New("auth mode disabled conflicts with configured HTTP Basic Auth credentials")
		}
	}
	return cfg, nil
}

func authFromEnvMode(user, pass, passFile, mode string) (authConfig, error) {
	if user == "" {
		user = os.Getenv("SANDMAN_AUTH_USER")
	}
	if pass == "" {
		pass = os.Getenv("SANDMAN_AUTH_PASSWORD")
	}
	if passFile == "" {
		passFile = os.Getenv("SANDMAN_AUTH_PASSWORD_FILE")
	}
	if mode == "" {
		mode = os.Getenv("SANDMAN_AUTH_MODE")
	}
	return resolveAuthConfigMode(user, pass, passFile, mode)
}

// validateAuthStartup enforces the fail-closed startup rules for explicit
// auth modes: rbac requires a viable administrator path before serving.
func (d *daemon) validateAuthStartup() error {
	mode := d.auth.effectiveMode()
	switch mode {
	case client.AuthModeLegacyBasic:
		if !d.auth.enabled() {
			return errors.New("auth mode legacy-basic requires HTTP Basic Auth credentials")
		}
	case client.AuthModeDisabled:
		if d.auth.enabled() {
			return errors.New("auth mode disabled conflicts with configured HTTP Basic Auth credentials")
		}
	case client.AuthModeRBAC:
		if d.auth.enabled() {
			// The compatibility Basic principal is an active instance-admin.
			return nil
		}
		if d.state == "" {
			return errors.New("auth mode rbac requires identity state")
		}
		principals, err := d.loadIdentityState()
		if err != nil {
			return fmt.Errorf("auth mode rbac: load identity state: %w", err)
		}
		access, err := d.loadAccessState()
		if err != nil {
			return fmt.Errorf("auth mode rbac: load access state: %w", err)
		}
		now := time.Now().UTC()
		for _, b := range access.InstanceBindings {
			if b.Role != client.RoleInstanceAdmin || expired(b.ExpiresAt, now) {
				continue
			}
			p, ok := principals.principals[b.PrincipalID]
			if ok && p.Status == client.PrincipalStatusActive {
				return nil
			}
		}
		return errors.New("auth mode rbac requires at least one active instance-admin principal binding or legacy Basic compatibility credentials")
	}
	return nil
}

// ---- password/user and token lookup ----

func findPrincipalByName(st *identityState, name string) *principalRecord {
	if st == nil || name == "" {
		return nil
	}
	for _, p := range st.principals {
		if p.Name == name {
			return p
		}
	}
	return nil
}

func findPrincipalByNameKind(st *identityState, name, kind string) *principalRecord {
	if st == nil || name == "" {
		return nil
	}
	for _, p := range st.principals {
		if p.Name == name && p.Kind == kind {
			return p
		}
	}
	return nil
}

// ---- local sessions (ephemeral, in-memory) ----

type localSessionEntry struct {
	ID                string
	PrincipalID       string
	Hash              string
	CreatedAt         time.Time
	ExpiresAt         time.Time
	PasswordUpdatedAt string
}

func (d *daemon) createSession(actor *requestActor) (client.LocalSession, error) {
	principals, err := d.loadIdentityState()
	if err != nil {
		return client.LocalSession{}, err
	}
	p, ok := principals.principals[actor.PrincipalID]
	if !ok {
		if actor.LegacyCompat {
			return client.LocalSession{}, workspaceStatusErr(400, "invalid_principal", "the legacy Basic compatibility principal has no local session store")
		}
		return client.LocalSession{}, workspaceStatusErr(404, "principal_not_found", "principal %q not found", actor.PrincipalID)
	}
	if p.Status != client.PrincipalStatusActive {
		return client.LocalSession{}, workspaceStatusErr(403, "principal_disabled", "principal %q is disabled", p.ID)
	}
	plaintext, prefix := opaqueTokenFormat(sessionTokenPrefix, sessionIDPrefix, "")
	id := strings.TrimPrefix(prefix, sessionTokenPrefix)
	now := time.Now().UTC()
	entry := &localSessionEntry{
		ID:                id,
		PrincipalID:       p.ID,
		Hash:              hashOpaqueToken(plaintext),
		CreatedAt:         now,
		ExpiresAt:         now.Add(defaultSessionTTL),
		PasswordUpdatedAt: p.PasswordUpdatedAt,
	}
	d.sessionsMu.Lock()
	if d.sessions == nil {
		d.sessions = map[string]*localSessionEntry{}
	}
	// prune expired entries on each issue to keep the in-memory map bounded
	for sid, existing := range d.sessions {
		if !existing.ExpiresAt.After(now) {
			delete(d.sessions, sid)
		}
	}
	d.sessions[id] = entry
	d.sessionsMu.Unlock()
	return client.LocalSession{
		SchemaVersion: identitySchemaVersion,
		ID:            id,
		Token:         plaintext,
		PrincipalID:   p.ID,
		ExpiresAt:     entry.ExpiresAt.Format(time.RFC3339Nano),
	}, nil
}

func (d *daemon) authenticateSession(token string) (*requestActor, bool) {
	sessionID, _, ok := parseOpaqueToken(token, sessionTokenPrefix)
	if !ok {
		return nil, false
	}
	d.sessionsMu.Lock()
	entry, found := d.sessions[sessionID]
	if found && !entry.ExpiresAt.After(time.Now().UTC()) {
		delete(d.sessions, sessionID)
		entry, found = nil, false
	}
	if found {
		entryCopy := *entry
		entry = &entryCopy
	}
	d.sessionsMu.Unlock()
	if !found {
		return nil, false
	}
	if subtle.ConstantTimeCompare([]byte(hashOpaqueToken(token)), []byte(entry.Hash)) != 1 {
		return nil, false
	}
	principals, err := d.loadIdentityState()
	if err != nil {
		return nil, false
	}
	p, ok := principals.principals[entry.PrincipalID]
	if !ok || p.Status != client.PrincipalStatusActive {
		d.revokeSessionsForPrincipal(entry.PrincipalID)
		return nil, false
	}
	if p.PasswordUpdatedAt != entry.PasswordUpdatedAt {
		d.revokeSession(entry.ID)
		return nil, false
	}
	return &requestActor{
		PrincipalID: p.ID,
		Kind:        p.Kind,
		Name:        p.Name,
		AuthMethod:  "session",
		SessionID:   entry.ID,
	}, true
}

func (d *daemon) revokeSession(id string) {
	d.sessionsMu.Lock()
	delete(d.sessions, id)
	d.sessionsMu.Unlock()
}

func (d *daemon) revokeSessionsForPrincipal(principalID string) {
	d.sessionsMu.Lock()
	for sid, entry := range d.sessions {
		if entry.PrincipalID == principalID {
			delete(d.sessions, sid)
		}
	}
	d.sessionsMu.Unlock()
}

// authenticateServiceToken validates an opaque service token against hashed
// token state and checks revocation, expiry, and principal status.
func (d *daemon) authenticateServiceToken(token string) (*requestActor, bool) {
	tokenID, _, ok := parseOpaqueToken(token, serviceTokenPrefix)
	if !ok {
		return nil, false
	}
	d.identityMu.Lock()
	st, err := d.loadIdentityStateLocked()
	if err != nil {
		d.identityMu.Unlock()
		return nil, false
	}
	rec, ok := st.tokens[tokenID]
	if !ok {
		d.identityMu.Unlock()
		return nil, false
	}
	recCopy := *rec
	hashMatch := subtle.ConstantTimeCompare([]byte(hashOpaqueToken(token)), []byte(rec.Hash)) == 1
	var lastUsedUpdated bool
	if hashMatch && rec.RevokedAt == "" && !expired(rec.ExpiresAt, time.Now().UTC()) {
		if rec.LastUsedAt == "" || func() bool {
			lastUsed, err := parseOptionalTime(rec.LastUsedAt)
			return err != nil || time.Since(lastUsed) >= time.Minute
		}() {
			updated := recCopy
			updated.LastUsedAt = nowRFC3339()
			if err := d.saveTokenLocked(&updated); err == nil {
				recCopy = updated
				lastUsedUpdated = true
			}
		}
	}
	d.identityMu.Unlock()
	_ = lastUsedUpdated
	if !hashMatch || rec.RevokedAt != "" || expired(rec.ExpiresAt, time.Now().UTC()) {
		return nil, false
	}
	principals, err := d.loadIdentityState()
	if err != nil {
		return nil, false
	}
	p, ok := principals.principals[recCopy.PrincipalID]
	if !ok || p.Status != client.PrincipalStatusActive {
		return nil, false
	}
	return &requestActor{
		PrincipalID: p.ID,
		Kind:        p.Kind,
		Name:        p.Name,
		AuthMethod:  "token",
		TokenID:     recCopy.ID,
		Narrowing:   recCopy.Narrowing,
	}, true
}

func (d *daemon) authenticateBasicCredential(user, pass string) (*requestActor, bool) {
	// Legacy compatibility credential always maps to the built-in principal
	// in legacy-basic and rbac compatibility windows.
	if d.auth.enabled() {
		userOK := sameCredential(user, d.auth.User)
		passOK := sameCredential(pass, d.auth.Password)
		if userOK && passOK {
			return compatActor(), true
		}
	}
	principals, err := d.loadIdentityState()
	if err != nil {
		return nil, false
	}
	p := findPrincipalByNameKind(principals, user, client.PrincipalKindOperator)
	if p == nil || p.Status != client.PrincipalStatusActive || p.PasswordHash == "" {
		// perform a dummy verification to keep unknown-user timing bounded
		_ = verifyPassword("pbkdf2-sha256$60000$AAAAAAAAAAAAAAAAAAAAAA$AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA", pass)
		return nil, false
	}
	if !verifyPassword(p.PasswordHash, pass) {
		return nil, false
	}
	return &requestActor{
		PrincipalID: p.ID,
		Kind:        p.Kind,
		Name:        p.Name,
		AuthMethod:  "basic",
	}, true
}

func isWorkerEndpoint(r *http.Request) bool {
	if r == nil || r.URL == nil {
		return false
	}
	p := r.URL.Path
	if r.Method == http.MethodPost && (p == "/api/v1/hosts" || p == "/api/v1/hosts/cache") {
		return true
	}
	return false
}

func (d *daemon) rejectUnauthorized(w http.ResponseWriter, r *http.Request, info *requestAuditInfo, reason string) {
	mode := d.auth.effectiveMode()
	if mode == client.AuthModeLegacyBasic {
		w.Header().Set("WWW-Authenticate", `Basic realm="sandman"`)
	} else {
		w.Header().Set("WWW-Authenticate", `Basic realm="sandman", Bearer`)
	}
	if info != nil {
		info.Decision = "deny"
		info.Reason = reason
	}
	d.recordSecurity(securityAuditRecord{
		Event:      "auth.failed",
		Decision:   "deny",
		Reason:     reason,
		Method:     r.Method,
		Path:       requestPathNoQuery(r),
		SourceIP:   requestSourceIP(r),
		ActorKind:  "anonymous",
		AuthMethod: authMethodForRequest(r),
	})
	writeErr(w, http.StatusUnauthorized, "unauthorized")
}

func authMethodForRequest(r *http.Request) string {
	if r == nil {
		return "none"
	}
	h := r.Header.Get("Authorization")
	switch {
	case strings.HasPrefix(h, "Basic "):
		return "basic"
	case strings.HasPrefix(h, "Bearer "):
		return "bearer"
	case r.Header.Get(workerTokenHeader) != "":
		return "worker-token"
	}
	return "none"
}

// authMiddleware authenticates HTTP requests according to the effective auth
// mode and attaches the principal plus an audit-info holder to the request
// context. It never logs or records credential material.
func (d *daemon) authMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		info := auditInfoFromContext(r.Context())
		if info == nil {
			info = &requestAuditInfo{}
			r = r.WithContext(context.WithValue(r.Context(), auditInfoContextKey{}, info))
		}
		mode := d.auth.effectiveMode()
		switch mode {
		case client.AuthModeDisabled:
			actor := anonymousActor()
			info.Actor = actor
			r = r.WithContext(context.WithValue(r.Context(), actorContextKey{}, actor))
			next.ServeHTTP(w, r)
			return
		case client.AuthModeLegacyBasic:
			user, pass, ok := r.BasicAuth()
			userOK := sameCredential(user, d.auth.User)
			passOK := sameCredential(pass, d.auth.Password)
			if !ok || !userOK || !passOK {
				d.rejectUnauthorized(w, r, info, "invalid_credentials")
				return
			}
			actor := compatActor()
			info.Actor = actor
			r = r.WithContext(context.WithValue(r.Context(), actorContextKey{}, actor))
			next.ServeHTTP(w, r)
			return
		case client.AuthModeRBAC:
			// Worker-facing routes keep their shared worker token boundary
			// and are never authorized by operator/service credentials.
			if isWorkerEndpoint(r) && r.Header.Get(workerTokenHeader) != "" {
				actor := &requestActor{PrincipalID: "worker", Kind: "worker", AuthMethod: "worker-token"}
				info.Actor = actor
				r = r.WithContext(context.WithValue(r.Context(), actorContextKey{}, actor))
				next.ServeHTTP(w, r)
				return
			}
			authHeader := strings.TrimSpace(r.Header.Get("Authorization"))
			if authHeader == "" {
				d.rejectUnauthorized(w, r, info, "missing_credentials")
				return
			}
			if r.Header.Get(workerTokenHeader) != "" && !isWorkerEndpoint(r) {
				d.rejectUnauthorized(w, r, info, "conflicting_credentials")
				return
			}
			var actor *requestActor
			var ok bool
			switch {
			case strings.HasPrefix(authHeader, "Basic "):
				user, pass, basicOK := r.BasicAuth()
				if !basicOK {
					d.rejectUnauthorized(w, r, info, "invalid_credentials")
					return
				}
				actor, ok = d.authenticateBasicCredential(user, pass)
			case strings.HasPrefix(authHeader, "Bearer "):
				token := strings.TrimSpace(strings.TrimPrefix(authHeader, "Bearer "))
				if token == "" {
					d.rejectUnauthorized(w, r, info, "invalid_credentials")
					return
				}
				if strings.HasPrefix(token, serviceTokenPrefix) {
					actor, ok = d.authenticateServiceToken(token)
				} else if strings.HasPrefix(token, sessionTokenPrefix) {
					actor, ok = d.authenticateSession(token)
				}
			default:
				d.rejectUnauthorized(w, r, info, "invalid_credentials")
				return
			}
			if !ok || actor == nil {
				d.rejectUnauthorized(w, r, info, "invalid_credentials")
				return
			}
			info.Actor = actor
			r = r.WithContext(context.WithValue(r.Context(), actorContextKey{}, actor))
			next.ServeHTTP(w, r)
			return
		}
		// Unknown mode fails closed.
		d.rejectUnauthorized(w, r, info, "invalid_credentials")
	})
}

// ---- authorization model ----

func bindingsGrant(bindings []client.AccessBinding, role string, scope client.AccessScope) bool {
	for _, b := range bindings {
		if b.Role != role {
			continue
		}
		if scopeCovers(b.Scope, scope) {
			return true
		}
	}
	return false
}

// scopeCovers reports whether a grant scope covers a target scope. Workspace
// bindings cover environments/projects in the workspace; environment
// bindings cover that environment and its projects; project bindings cover
// only that project. Narrower bindings never authorize workspace-level
// actions (empty environment and project on the target).
func scopeCovers(grant, target client.AccessScope) bool {
	if grant.Workspace == "" || target.Workspace == "" || grant.Workspace != target.Workspace {
		return false
	}
	if target.Environment == "" && target.Project == "" {
		return grant.Environment == "" && grant.Project == ""
	}
	if grant.Environment != "" && target.Environment != grant.Environment {
		return false
	}
	if grant.Project != "" {
		if target.Project == "" || target.Project != grant.Project {
			return false
		}
	}
	return true
}

func instanceRoleAllows(role, perm string) bool {
	perms, ok := rolePermissions[role]
	return ok && perms[perm]
}

func workspaceRoleAllows(role, perm string) bool {
	// Scope-level restriction: only workspace roles participated here.
	if !isWorkspaceRole(role) {
		return false
	}
	perms, ok := rolePermissions[role]
	return ok && perms[perm]
}

// narrowingsAllow applies a service token ceiling: the narrowing bindings
// must independently grant the permission at the target scope.
func narrowingsAllow(narrowing *client.TokenNarrowing, perm string, target client.AccessScope) bool {
	if narrowing == nil {
		return true
	}
	for _, nb := range narrowing.Bindings {
		if nb.Role == client.RoleInstanceAdmin {
			if instanceRoleAllows(nb.Role, perm) {
				return true
			}
			continue
		}
		if nb.Role == client.RoleInstanceAuditor {
			if nb.Scope.Workspace == "" && instanceRoleAllows(nb.Role, perm) {
				return true
			}
			if bindingsGrant([]client.AccessBinding{{PrincipalID: "narrow", Role: nb.Role, Scope: nb.Scope}}, nb.Role, target) {
				return true
			}
			continue
		}
		if isWorkspaceRole(nb.Role) && workspaceRoleAllows(nb.Role, perm) && scopeCovers(nb.Scope, target) {
			return true
		}
	}
	return false
}

func (a *requestActor) allows(access *client.AccessState, perm string, target client.AccessScope, now time.Time) bool {
	if a == nil {
		return false
	}
	if a.LegacyCompat {
		return true
	}
	if !narrowingsAllow(a.Narrowing, perm, target) {
		return false
	}
	// Instance bindings (target scope with empty workspace is instance-level;
	// instance-admin also covers all workspace scopes).
	for _, b := range access.InstanceBindings {
		if b.PrincipalID != a.PrincipalID || expired(b.ExpiresAt, now) {
			continue
		}
		if b.Role == client.RoleInstanceAdmin && instanceRoleAllows(b.Role, perm) {
			return true
		}
		if b.Role == client.RoleInstanceAuditor && instanceRoleAllows(b.Role, perm) {
			if target.Workspace == "" {
				return true
			}
			// instance-auditor's workspace visibility comes from its
			// read-only permission set.
			return true
		}
	}
	if target.Workspace == "" {
		return false
	}
	for _, b := range access.Bindings {
		if b.PrincipalID != a.PrincipalID || expired(b.ExpiresAt, now) {
			continue
		}
		if !isWorkspaceRole(b.Role) || !workspaceRoleAllows(b.Role, perm) {
			continue
		}
		if scopeCovers(b.Scope, target) {
			return true
		}
	}
	return false
}

func (d *daemon) actorCan(actor *requestActor, perm string, target client.AccessScope) bool {
	mode := d.auth.effectiveMode()
	if mode == client.AuthModeDisabled || mode == client.AuthModeLegacyBasic {
		return true
	}
	if actor == nil {
		return false
	}
	access, err := d.loadAccessState()
	if err != nil {
		return false
	}
	return actor.allows(access, perm, target, time.Now().UTC())
}

// actorCanViewWorkspace reports whether the principal has any non-expired
// binding in the workspace or an instance role. Used for 404-vs-403 and list
// filtering.
func (a *requestActor) canViewWorkspace(access *client.AccessState, ws string, now time.Time) bool {
	if a == nil {
		return false
	}
	if a.LegacyCompat {
		return true
	}
	for _, b := range access.InstanceBindings {
		if b.PrincipalID == a.PrincipalID && !expired(b.ExpiresAt, now) {
			return true
		}
	}
	for _, b := range access.Bindings {
		if b.PrincipalID != a.PrincipalID || expired(b.ExpiresAt, now) {
			continue
		}
		if b.Scope.Workspace == ws {
			return true
		}
	}
	return false
}

// requirePermission enforces the request's permission at target scope in
// rbac mode. Legacy-basic and disabled modes preserve historical behavior
// while still attributing the request scope for audit. Denials return 403
// for a visible workspace and 404 for a hidden one, and are recorded in the
// value-free security audit stream.
func (d *daemon) requirePermission(r *http.Request, perm string, target client.AccessScope) error {
	info := auditInfoFromContext(r.Context())
	if info != nil {
		info.Workspace = target.Workspace
		info.Environment = target.Environment
		info.Project = target.Project
		info.Action = perm
	}
	mode := d.auth.effectiveMode()
	if mode == client.AuthModeDisabled || mode == client.AuthModeLegacyBasic {
		if info != nil {
			info.Decision = "allow"
		}
		return nil
	}
	actor := actorFromContext(r.Context())
	if actor == nil {
		if info != nil {
			info.Decision = "deny"
			info.Reason = "missing_principal"
		}
		return workspaceStatusErr(http.StatusUnauthorized, "unauthorized", "unauthorized")
	}
	access, err := d.loadAccessState()
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	if actor.allows(access, perm, target, now) {
		if info != nil {
			info.Decision = "allow"
			info.Reason = ""
		}
		return nil
	}
	hidden := target.Workspace != "" && !actor.canViewWorkspace(access, target.Workspace, now)
	status := http.StatusForbidden
	code := "forbidden"
	reason := "permission_denied"
	if hidden {
		status = http.StatusNotFound
		code = "not_found"
		reason = "hidden_workspace"
	}
	if info != nil {
		info.Decision = "deny"
		info.Reason = reason
	}
	d.recordSecurity(securityAuditRecord{
		Event:       "authz.denied",
		PrincipalID: actor.PrincipalID,
		ActorKind:   actor.Kind,
		AuthMethod:  actor.AuthMethod,
		TokenID:     actor.TokenID,
		Action:      perm,
		Workspace:   target.Workspace,
		Environment: target.Environment,
		Project:     target.Project,
		Decision:    "deny",
		Reason:      reason,
		Status:      status,
		Method:      r.Method,
		Path:        requestPathNoQuery(r),
		SourceIP:    requestSourceIP(r),
	})
	if hidden {
		return workspaceStatusErr(status, code, "not found")
	}
	return workspaceStatusErr(status, code, "forbidden")
}

// ---- project-scope resolution ----

// resolveRepoProject derives a repository's project from workspace
// deployment bindings. Missing or ambiguous project association yields an
// empty project, so project-scoped grants never apply and fail closed to an
// encompassing environment/workspace grant.
func (d *daemon) resolveRepoProject(owner client.WorkspaceOwner, repo string) string {
	st, err := d.workspaceSnapshot()
	if err != nil {
		return ""
	}
	rec, ok := st.record(owner.Workspace)
	if !ok {
		return ""
	}
	env, ok := rec.Definition.Environments[owner.Environment]
	if !ok {
		return ""
	}
	projects := map[string]bool{}
	for _, dep := range env.Deployments {
		if dep.Project == "" {
			continue
		}
		for _, r := range dep.Repos {
			if r == repo {
				projects[dep.Project] = true
			}
		}
	}
	if len(projects) != 1 {
		return ""
	}
	for project := range projects {
		return project
	}
	return ""
}

// resolvePipelineProject derives a pipeline's project from an explicit
// workspace deployment binding that names the pipeline (or defaults its
// pipelines to the project) and agrees with Pipeline.Project.
func (d *daemon) resolvePipelineProject(owner client.WorkspaceOwner, pipelineName string) string {
	rec, err := d.loadPipeline(pipelineName)
	if err != nil || rec == nil || rec.Pipeline.Project == "" {
		return ""
	}
	project := rec.Pipeline.Project
	st, err := d.workspaceSnapshot()
	if err != nil {
		return ""
	}
	wsRec, ok := st.record(owner.Workspace)
	if !ok {
		return ""
	}
	env, ok := wsRec.Definition.Environments[owner.Environment]
	if !ok {
		return ""
	}
	projects := map[string]bool{}
	for _, dep := range env.Deployments {
		if dep.Project == "" {
			continue
		}
		explicit := false
		for _, p := range dep.Pipelines {
			if p == pipelineName {
				explicit = true
				break
			}
		}
		if explicit || (len(dep.Pipelines) == 0 && dep.Project == project) {
			projects[dep.Project] = true
		}
	}
	if len(projects) != 1 || !projects[project] {
		return ""
	}
	return project
}

func (d *daemon) repoScope(name string) client.AccessScope {
	owner, owned, _ := d.resolveRepoOwner(name)
	if !owned {
		owner = defaultWorkspaceOwner()
	}
	return client.AccessScope{
		Workspace:   owner.Workspace,
		Environment: owner.Environment,
		Project:     d.resolveRepoProject(owner, name),
	}
}

func (d *daemon) pipelineScope(name string) client.AccessScope {
	owner, owned, _ := d.resolvePipelineOwner(name)
	if !owned {
		owner = defaultWorkspaceOwner()
	}
	return client.AccessScope{
		Workspace:   owner.Workspace,
		Environment: owner.Environment,
		Project:     d.resolvePipelineProject(owner, name),
	}
}

func (d *daemon) workspaceScope(name string) client.AccessScope {
	return client.AccessScope{Workspace: name}
}

func (d *daemon) defaultSecretScope() client.AccessScope {
	return client.AccessScope{Workspace: client.DefaultWorkspaceName, Environment: client.DefaultEnvironmentName}
}

// ---- authorization decisions for handlers ----

// allowedForRequest is a silent predicate for list filtering: it never
// records denials and returns true in disabled/legacy-basic modes.
func (d *daemon) allowedForRequest(r *http.Request, perm string, scope client.AccessScope) bool {
	mode := d.auth.effectiveMode()
	if mode == client.AuthModeDisabled || mode == client.AuthModeLegacyBasic {
		return true
	}
	return d.actorCan(actorFromContext(r.Context()), perm, scope)
}

func (d *daemon) canViewWorkspaceForRequest(r *http.Request, ws string) bool {
	mode := d.auth.effectiveMode()
	if mode == client.AuthModeDisabled || mode == client.AuthModeLegacyBasic {
		return true
	}
	actor := actorFromContext(r.Context())
	if actor == nil {
		return false
	}
	access, err := d.loadAccessState()
	if err != nil {
		return false
	}
	return actor.canViewWorkspace(access, ws, time.Now().UTC())
}

// authorizeJob resolves a job's pipeline ownership and enforces a permission.
func (d *daemon) authorizeJob(r *http.Request, perm, jobID string) error {
	mode := d.auth.effectiveMode()
	if mode == client.AuthModeDisabled || mode == client.AuthModeLegacyBasic {
		return nil
	}
	j, err := d.inspectJob(jobID)
	if err != nil {
		return nil // let the handler return its normal not-found
	}
	if j.Pipeline == "" {
		return d.requirePermission(r, perm, client.AccessScope{})
	}
	return d.requirePermission(r, perm, d.pipelineScope(j.Pipeline))
}

// ---- audit security stream ----

const (
	securityAuditFileName = "security.jsonl"
)

type securityAuditRecord struct {
	Timestamp   string `json:"timestamp"`
	Event       string `json:"event"`
	PrincipalID string `json:"principal_id,omitempty"`
	ActorKind   string `json:"actor_kind,omitempty"`
	AuthMethod  string `json:"auth_method,omitempty"`
	TokenID     string `json:"token_id,omitempty"`
	Action      string `json:"action,omitempty"`
	Workspace   string `json:"workspace,omitempty"`
	Environment string `json:"environment,omitempty"`
	Project     string `json:"project,omitempty"`
	Decision    string `json:"decision,omitempty"`
	Reason      string `json:"reason,omitempty"`
	Status      int    `json:"status,omitempty"`
	Method      string `json:"method"`
	Path        string `json:"path"`
	SourceIP    string `json:"source_ip,omitempty"`
}

func (d *daemon) securityAuditLogPath() string {
	return filepath.Join(d.state, auditDirName, securityAuditFileName)
}

func requestPathNoQuery(r *http.Request) string {
	if r == nil || r.URL == nil {
		return ""
	}
	return r.URL.Path
}

// recordSecurity appends one value-free security audit record. The record
// carries only fixed metadata (no bodies, headers, query strings, tokens,
// password hashes, or secret values). Append failures are logged and never
// change the request outcome.
func (d *daemon) recordSecurity(rec securityAuditRecord) {
	if d.state == "" {
		return
	}
	if rec.Timestamp == "" {
		rec.Timestamp = nowRFC3339()
	}
	line, err := json.Marshal(rec)
	if err != nil {
		log.Printf("audit: marshal security record: %v", err)
		return
	}
	line = append(line, '\n')
	dir := filepath.Join(d.state, auditDirName)
	d.audit.mu.Lock()
	defer d.audit.mu.Unlock()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		log.Printf("audit: create dir: %v", err)
		return
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		log.Printf("audit: chmod dir: %v", err)
	}
	f, err := os.OpenFile(d.securityAuditLogPath(), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		log.Printf("audit: open security log: %v", err)
		return
	}
	defer func() { _ = f.Close() }()
	if err := f.Chmod(0o600); err != nil {
		log.Printf("audit: chmod security log: %v", err)
	}
	if _, err := f.Write(line); err != nil {
		log.Printf("audit: append security record: %v", err)
	}
}

// recordSecurityForRequest fills request metadata from r and actor from
// context where absent.
func (d *daemon) recordSecurityForRequest(r *http.Request, rec securityAuditRecord) {
	if r != nil {
		if rec.Method == "" {
			rec.Method = r.Method
		}
		if rec.Path == "" {
			rec.Path = requestPathNoQuery(r)
		}
		if rec.SourceIP == "" {
			rec.SourceIP = requestSourceIP(r)
		}
		if actor := actorFromContext(r.Context()); actor != nil {
			if rec.PrincipalID == "" && !actor.LegacyCompat {
				rec.PrincipalID = actor.PrincipalID
			}
			if rec.ActorKind == "" {
				rec.ActorKind = actor.Kind
			}
			if rec.AuthMethod == "" {
				rec.AuthMethod = actor.AuthMethod
			}
			if rec.TokenID == "" {
				rec.TokenID = actor.TokenID
			}
		}
	}
	d.recordSecurity(rec)
}

// ---- access state validation helpers ----

func normalizeAccessScope(scope client.AccessScope) client.AccessScope {
	return client.AccessScope{
		Workspace:   strings.TrimSpace(scope.Workspace),
		Environment: strings.TrimSpace(scope.Environment),
		Project:     strings.TrimSpace(scope.Project),
	}
}

func validateWorkspaceBinding(b client.AccessBinding, workspaceName string) error {
	if !store.ValidName(b.PrincipalID) && !strings.HasPrefix(b.PrincipalID, "prn_") {
		if b.PrincipalID == "" {
			return errors.New("binding requires a principalId")
		}
	}
	if !isWorkspaceRole(b.Role) {
		return fmt.Errorf("invalid workspace role %q", b.Role)
	}
	scope := normalizeAccessScope(b.Scope)
	if scope.Workspace == "" {
		return errors.New("workspace-scoped bindings require a workspace name")
	}
	if workspaceName != "" && scope.Workspace != workspaceName {
		return fmt.Errorf("binding scope workspace %q does not match target workspace %q", scope.Workspace, workspaceName)
	}
	if !store.ValidName(scope.Workspace) {
		return fmt.Errorf("invalid workspace name %q", scope.Workspace)
	}
	if scope.Environment != "" && !store.ValidName(scope.Environment) {
		return fmt.Errorf("invalid environment name %q", scope.Environment)
	}
	if scope.Project != "" && !store.ValidName(scope.Project) {
		return fmt.Errorf("invalid project name %q", scope.Project)
	}
	if b.Role == client.RoleOwner && (scope.Environment != "" || scope.Project != "") {
		return errors.New("owner bindings are workspace-scoped only")
	}
	if b.ExpiresAt != "" {
		if _, err := parseOptionalTime(b.ExpiresAt); err != nil {
			return fmt.Errorf("invalid expiresAt %q: %v", b.ExpiresAt, err)
		}
	}
	return nil
}

func validateInstanceBinding(b client.InstanceBinding) error {
	if strings.TrimSpace(b.PrincipalID) == "" {
		return errors.New("instance binding requires a principalId")
	}
	if !isInstanceRole(b.Role) {
		return fmt.Errorf("invalid instance role %q", b.Role)
	}
	if b.ExpiresAt != "" {
		if _, err := parseOptionalTime(b.ExpiresAt); err != nil {
			return fmt.Errorf("invalid expiresAt %q: %v", b.ExpiresAt, err)
		}
	}
	return nil
}

func validateTokenNarrowing(n *client.TokenNarrowing) error {
	if n == nil {
		return nil
	}
	if len(n.Bindings) > maxAccessBindings {
		return fmt.Errorf("token narrowing has too many bindings (max %d)", maxAccessBindings)
	}
	for _, b := range n.Bindings {
		if b.Role == client.RoleInstanceAdmin || b.Role == client.RoleInstanceAuditor {
			if b.Scope.Workspace != "" || b.Scope.Environment != "" || b.Scope.Project != "" {
				return fmt.Errorf("instance role narrowing %q must have an empty scope", b.Role)
			}
			continue
		}
		if !isWorkspaceRole(b.Role) {
			return fmt.Errorf("invalid narrowing role %q", b.Role)
		}
		scope := normalizeAccessScope(b.Scope)
		if scope.Workspace == "" || !store.ValidName(scope.Workspace) {
			return fmt.Errorf("narrowing binding requires a valid workspace")
		}
		if scope.Environment != "" && !store.ValidName(scope.Environment) {
			return fmt.Errorf("invalid narrowing environment %q", scope.Environment)
		}
		if scope.Project != "" && !store.ValidName(scope.Project) {
			return fmt.Errorf("invalid narrowing project %q", scope.Project)
		}
	}
	return nil
}

// activeInstanceAdmins counts non-expired instance-admin bindings backed by
// active principals. The legacy compatibility principal counts when Basic
// Auth is configured.
func (d *daemon) activeInstanceAdmins(access *client.AccessState, principals *identityState) int {
	now := time.Now().UTC()
	seen := map[string]bool{}
	for _, b := range access.InstanceBindings {
		if b.Role != client.RoleInstanceAdmin || expired(b.ExpiresAt, now) {
			continue
		}
		p, ok := principals.principals[b.PrincipalID]
		if ok && p.Status == client.PrincipalStatusActive {
			seen[b.PrincipalID] = true
		}
	}
	count := len(seen)
	if d.auth.enabled() {
		count++
	}
	return count
}

func sortBindings(bindings []client.AccessBinding) {
	sort.SliceStable(bindings, func(i, j int) bool {
		if bindings[i].Scope.Workspace != bindings[j].Scope.Workspace {
			return bindings[i].Scope.Workspace < bindings[j].Scope.Workspace
		}
		if bindings[i].Scope.Environment != bindings[j].Scope.Environment {
			return bindings[i].Scope.Environment < bindings[j].Scope.Environment
		}
		if bindings[i].Scope.Project != bindings[j].Scope.Project {
			return bindings[i].Scope.Project < bindings[j].Scope.Project
		}
		if bindings[i].PrincipalID != bindings[j].PrincipalID {
			return bindings[i].PrincipalID < bindings[j].PrincipalID
		}
		if bindings[i].Role != bindings[j].Role {
			return bindings[i].Role < bindings[j].Role
		}
		return bindings[i].ID < bindings[j].ID
	})
}

func sortInstanceBindings(bindings []client.InstanceBinding) {
	sort.SliceStable(bindings, func(i, j int) bool {
		if bindings[i].PrincipalID != bindings[j].PrincipalID {
			return bindings[i].PrincipalID < bindings[j].PrincipalID
		}
		if bindings[i].Role != bindings[j].Role {
			return bindings[i].Role < bindings[j].Role
		}
		return bindings[i].ID < bindings[j].ID
	})
}

// effectiveRoleSummaries reports the principal's non-expired instance and
// workspace role bindings (legacy compatibility reports its implicit
// instance-admin role).
func (d *daemon) effectiveRoleSummaries(actor *requestActor) []client.RoleSummary {
	out := []client.RoleSummary{}
	if actor == nil {
		return out
	}
	if actor.LegacyCompat {
		return append(out, client.RoleSummary{Role: client.RoleInstanceAdmin, Instance: true, Scope: client.AccessScope{Workspace: "*"}})
	}
	access, err := d.loadAccessState()
	if err != nil {
		return out
	}
	now := time.Now().UTC()
	for _, b := range access.InstanceBindings {
		if b.PrincipalID == actor.PrincipalID && !expired(b.ExpiresAt, now) {
			out = append(out, client.RoleSummary{Role: b.Role, Instance: true, ExpiresAt: b.ExpiresAt})
		}
	}
	for _, b := range access.Bindings {
		if b.PrincipalID == actor.PrincipalID && !expired(b.ExpiresAt, now) {
			out = append(out, client.RoleSummary{Role: b.Role, Scope: b.Scope, ExpiresAt: b.ExpiresAt})
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Instance != out[j].Instance {
			return out[i].Instance
		}
		if out[i].Role != out[j].Role {
			return workspaceRoleRank[out[i].Role] > workspaceRoleRank[out[j].Role] || (out[i].Role != "" && workspaceRoleRank[out[j].Role] == 0)
		}
		if out[i].Scope.Workspace != out[j].Scope.Workspace {
			return out[i].Scope.Workspace < out[j].Scope.Workspace
		}
		if out[i].Scope.Environment != out[j].Scope.Environment {
			return out[i].Scope.Environment < out[j].Scope.Environment
		}
		return out[i].Scope.Project < out[j].Scope.Project
	})
	return out
}

// redactedAuditFieldsForRequest extracts only fixed audit metadata; it is
// used by mutation audit records and tests to prove credentials never enter
// audit output.
func auditAttributionFromRequest(r *http.Request) (actor *requestActor, info *requestAuditInfo) {
	if r == nil {
		return nil, nil
	}
	info = auditInfoFromContext(r.Context())
	actor = actorFromContext(r.Context())
	if actor == nil && info != nil {
		actor = info.Actor
	}
	return actor, info
}
