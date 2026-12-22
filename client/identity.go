package client

// Project-scoped identity, service accounts, role bindings, and local auth
// wire contracts (ADR 0015). Credentials are hashed at rest and never
// returned except once on token creation/rotation; list/inspect responses
// carry metadata only.

import "net/url"

const (
	IdentitySchemaVersion = 1

	PrincipalKindOperator = "operator"
	PrincipalKindService  = "service"

	PrincipalStatusActive   = "active"
	PrincipalStatusDisabled = "disabled"

	LifecycleStateProvisioned = "provisioned"
	LifecycleStateInvited     = "invited"
	LifecycleStateActive      = "active"
	LifecycleStateSuspended   = "suspended"
	LifecycleStateDeleted     = "deleted"

	RoleViewer          = "viewer"
	RoleOperator        = "operator"
	RoleEditor          = "editor"
	RoleAdmin           = "admin"
	RoleOwner           = "owner"
	RoleInstanceAdmin   = "instance-admin"
	RoleInstanceAuditor = "instance-auditor"

	AuthModeDisabled    = "disabled"
	AuthModeLegacyBasic = "legacy-basic"
	AuthModeRBAC        = "rbac"
)

// Principal is a durable operator (local user) or service account record.
// Password hashes and token hashes are internal state and never appear here.
type Principal struct {
	ID                string `json:"id"`
	Kind              string `json:"kind"`
	Name              string `json:"name"`
	DisplayName       string `json:"displayName,omitempty"`
	Description       string `json:"description,omitempty"`
	Status            string `json:"status"`
	OwnerWorkspace    string `json:"ownerWorkspace,omitempty"`
	CreatedAt         string `json:"createdAt,omitempty"`
	CreatedBy         string `json:"createdBy,omitempty"`
	UpdatedAt         string `json:"updatedAt,omitempty"`
	PasswordUpdatedAt string `json:"passwordUpdatedAt,omitempty"`
	LifecycleState    string `json:"lifecycleState,omitempty"`
	DisabledReason    string `json:"disabledReason,omitempty"`
	InvitedAt         string `json:"invitedAt,omitempty"`
	InviteID          string `json:"inviteId,omitempty"`
	SuspendedAt       string `json:"suspendedAt,omitempty"`
	SuspendedBy       string `json:"suspendedBy,omitempty"`
	DeletedAt         string `json:"deletedAt,omitempty"`
	DeletedBy         string `json:"deletedBy,omitempty"`
}

// PrincipalList is returned by GET /api/v1/principals.
type PrincipalList struct {
	SchemaVersion int         `json:"schemaVersion"`
	Principals    []Principal `json:"principals"`
}

// CreatePrincipalRequest creates an operator (local user) or service
// principal. Password is required for operator principals and never
// returned.
type CreatePrincipalRequest struct {
	Kind           string `json:"kind,omitempty"`
	Name           string `json:"name"`
	DisplayName    string `json:"displayName,omitempty"`
	Description    string `json:"description,omitempty"`
	Password       string `json:"password,omitempty"`
	OwnerWorkspace string `json:"ownerWorkspace,omitempty"`
}

// RotatePasswordRequest replaces a local operator principal's password.
type RotatePasswordRequest struct {
	Password string `json:"password"`
}

// AccessScope identifies a workspace, environment, or project authorization
// scope. Bindings are always qualified by workspace; environment and
// project narrow them.
type AccessScope struct {
	Workspace   string `json:"workspace,omitempty"`
	Environment string `json:"environment,omitempty"`
	Project     string `json:"project,omitempty"`
}

// AccessBinding grants a workspace-scoped role to a principal.
type AccessBinding struct {
	ID          string      `json:"id,omitempty"`
	PrincipalID string      `json:"principalId"`
	Role        string      `json:"role"`
	Scope       AccessScope `json:"scope"`
	CreatedAt   string      `json:"createdAt,omitempty"`
	CreatedBy   string      `json:"createdBy,omitempty"`
	ExpiresAt   string      `json:"expiresAt,omitempty"`
	ManagedBy   string      `json:"managedBy,omitempty"`
}

// InstanceBinding grants an instance role to a principal.
type InstanceBinding struct {
	ID          string `json:"id,omitempty"`
	PrincipalID string `json:"principalId"`
	Role        string `json:"role"`
	CreatedAt   string `json:"createdAt,omitempty"`
	CreatedBy   string `json:"createdBy,omitempty"`
	ExpiresAt   string `json:"expiresAt,omitempty"`
	ManagedBy   string `json:"managedBy,omitempty"`
}

// AccessState is the durable access-binding document under
// workspaces/access.json.
type AccessState struct {
	SchemaVersion    int               `json:"schemaVersion"`
	Version          int               `json:"version,omitempty"`
	Bindings         []AccessBinding   `json:"bindings"`
	InstanceBindings []InstanceBinding `json:"instanceBindings"`
}

// WorkspaceAccess is the workspace-scoped access view returned by
// GET/PUT /api/v1/workspaces/{name}/access.
type WorkspaceAccess struct {
	SchemaVersion int             `json:"schemaVersion"`
	Version       int             `json:"version"`
	Workspace     string          `json:"workspace"`
	Bindings      []AccessBinding `json:"bindings"`
}

// WorkspaceAccessUpdate replaces the workspace's bindings with optimistic
// version checking. The server preserves IDs/creation metadata for repeated
// bindings and validates every scope belongs to the workspace.
type WorkspaceAccessUpdate struct {
	ExpectedVersion *int            `json:"expectedVersion,omitempty"`
	Bindings        []AccessBinding `json:"bindings"`
}

// InstanceAccess is the instance-scoped access view.
type InstanceAccess struct {
	SchemaVersion int               `json:"schemaVersion"`
	Version       int               `json:"version"`
	Bindings      []InstanceBinding `json:"bindings"`
}

// InstanceAccessGrant adds one instance role binding.
type InstanceAccessGrant struct {
	PrincipalID string `json:"principalId"`
	Role        string `json:"role"`
	ExpiresAt   string `json:"expiresAt,omitempty"`
}

// TokenNarrowing constrains a service token to a subset of its principal's
// effective grants. Effective authorization is the intersection of the
// principal's role bindings and these ceiling bindings.
type TokenNarrowing struct {
	Bindings []TokenBinding `json:"bindings"`
}

// TokenBinding is one role/scope entry in a token ceiling.
type TokenBinding struct {
	Role  string      `json:"role"`
	Scope AccessScope `json:"scope"`
}

// ServiceToken is token metadata. Hash and plaintext are never included in
// list/inspect responses.
type ServiceToken struct {
	ID          string          `json:"id"`
	Prefix      string          `json:"prefix"`
	PrincipalID string          `json:"principalId"`
	Label       string          `json:"label,omitempty"`
	Description string          `json:"description,omitempty"`
	CreatedAt   string          `json:"createdAt,omitempty"`
	CreatedBy   string          `json:"createdBy,omitempty"`
	ExpiresAt   string          `json:"expiresAt,omitempty"`
	RevokedAt   string          `json:"revokedAt,omitempty"`
	LastUsedAt  string          `json:"lastUsedAt,omitempty"`
	RotatedFrom string          `json:"rotatedFrom,omitempty"`
	ReplacedBy  string          `json:"replacedBy,omitempty"`
	Narrowing   *TokenNarrowing `json:"narrowing,omitempty"`
}

// ServiceTokenRequest creates or rotates a service token. Rotation with a
// positive overlapSeconds keeps the old token valid until the overlap
// expires; otherwise the old token is revoked immediately.
type ServiceTokenRequest struct {
	Label          string          `json:"label,omitempty"`
	Description    string          `json:"description,omitempty"`
	ExpiresAt      string          `json:"expiresAt,omitempty"`
	OverlapSeconds int             `json:"overlapSeconds,omitempty"`
	Narrowing      *TokenNarrowing `json:"narrowing,omitempty"`
}

// ServiceTokenCreateResult carries the token metadata plus the plaintext
// credential returned exactly once (Cache-Control: no-store).
type ServiceTokenCreateResult struct {
	SchemaVersion int    `json:"schemaVersion"`
	Token         string `json:"token,omitempty"`
	ServiceToken
	ReplacedTokenID string `json:"replacedTokenId,omitempty"`
}

// ServiceTokenList is returned by GET /api/v1/service-accounts/{id}/tokens.
type ServiceTokenList struct {
	SchemaVersion int            `json:"schemaVersion"`
	Tokens        []ServiceToken `json:"tokens"`
}

// WhoAmI reports the authenticated principal and effective role summary.
type WhoAmI struct {
	SchemaVersion int           `json:"schemaVersion"`
	AuthMode      string        `json:"authMode"`
	PrincipalID   string        `json:"principalId"`
	Kind          string        `json:"kind"`
	Name          string        `json:"name,omitempty"`
	AuthMethod    string        `json:"authMethod"`
	TokenID       string        `json:"tokenId,omitempty"`
	SessionID     string        `json:"sessionId,omitempty"`
	ProviderID    string        `json:"providerId,omitempty"`
	Roles         []RoleSummary `json:"roles"`
}

// RoleSummary is one effective role binding or instance role.
type RoleSummary struct {
	Role      string      `json:"role"`
	Scope     AccessScope `json:"scope,omitempty"`
	Instance  bool        `json:"instance,omitempty"`
	ExpiresAt string      `json:"expiresAt,omitempty"`
}

// LocalSession is an ephemeral server-side session credential returned by
// POST /api/v1/auth/sessions. Plaintext Token is returned once.
type LocalSession struct {
	SchemaVersion int    `json:"schemaVersion"`
	ID            string `json:"id"`
	Token         string `json:"token,omitempty"`
	PrincipalID   string `json:"principalId"`
	ExpiresAt     string `json:"expiresAt"`
	CSRFToken     string `json:"csrfToken,omitempty"`
}

// Client methods.

func (c *Client) WhoAmI() (WhoAmI, error) {
	var out WhoAmI
	err := c.do("GET", "/api/v1/auth/whoami", nil, &out)
	return out, err
}

func (c *Client) CreateSession() (LocalSession, error) {
	var out LocalSession
	err := c.do("POST", "/api/v1/auth/sessions", nil, &out)
	return out, err
}

func (c *Client) DeleteSession(id string) error {
	return c.do("DELETE", "/api/v1/auth/sessions/"+url.PathEscape(id), nil, nil)
}

func (c *Client) ListPrincipals() (PrincipalList, error) {
	var out PrincipalList
	err := c.do("GET", "/api/v1/principals", nil, &out)
	return out, err
}

func (c *Client) CreatePrincipal(req CreatePrincipalRequest) (Principal, error) {
	var out Principal
	err := c.do("POST", "/api/v1/principals", req, &out)
	return out, err
}

func (c *Client) GetPrincipal(id string) (Principal, error) {
	var out Principal
	err := c.do("GET", "/api/v1/principals/"+url.PathEscape(id), nil, &out)
	return out, err
}

func (c *Client) DisablePrincipal(id string) (Principal, error) {
	var out Principal
	err := c.do("POST", "/api/v1/principals/"+url.PathEscape(id)+"/disable", nil, &out)
	return out, err
}

func (c *Client) EnablePrincipal(id string) (Principal, error) {
	var out Principal
	err := c.do("POST", "/api/v1/principals/"+url.PathEscape(id)+"/enable", nil, &out)
	return out, err
}

func (c *Client) RotatePassword(id string, password string) error {
	return c.do("POST", "/api/v1/principals/"+url.PathEscape(id)+"/password", RotatePasswordRequest{Password: password}, nil)
}

func (c *Client) ListServiceAccounts() (PrincipalList, error) {
	var out PrincipalList
	err := c.do("GET", "/api/v1/service-accounts", nil, &out)
	return out, err
}

func (c *Client) CreateServiceAccount(req CreatePrincipalRequest) (Principal, error) {
	req.Kind = PrincipalKindService
	var out Principal
	err := c.do("POST", "/api/v1/service-accounts", req, &out)
	return out, err
}

func (c *Client) GetServiceAccount(id string) (Principal, error) {
	var out Principal
	err := c.do("GET", "/api/v1/service-accounts/"+url.PathEscape(id), nil, &out)
	return out, err
}

func (c *Client) DisableServiceAccount(id string) (Principal, error) {
	var out Principal
	err := c.do("DELETE", "/api/v1/service-accounts/"+url.PathEscape(id), nil, &out)
	return out, err
}

func (c *Client) CreateServiceToken(accountID string, req ServiceTokenRequest) (ServiceTokenCreateResult, error) {
	var out ServiceTokenCreateResult
	err := c.do("POST", "/api/v1/service-accounts/"+url.PathEscape(accountID)+"/tokens", req, &out)
	return out, err
}

func (c *Client) ListServiceTokens(accountID string) (ServiceTokenList, error) {
	var out ServiceTokenList
	err := c.do("GET", "/api/v1/service-accounts/"+url.PathEscape(accountID)+"/tokens", nil, &out)
	return out, err
}

func (c *Client) RotateServiceToken(accountID, tokenID string, req ServiceTokenRequest) (ServiceTokenCreateResult, error) {
	var out ServiceTokenCreateResult
	err := c.do("POST", "/api/v1/service-accounts/"+url.PathEscape(accountID)+"/tokens/"+url.PathEscape(tokenID)+"/rotate", req, &out)
	return out, err
}

func (c *Client) RevokeServiceToken(accountID, tokenID string) error {
	return c.do("DELETE", "/api/v1/service-accounts/"+url.PathEscape(accountID)+"/tokens/"+url.PathEscape(tokenID), nil, nil)
}

func (c *Client) GetWorkspaceAccess(workspace string) (WorkspaceAccess, error) {
	var out WorkspaceAccess
	err := c.do("GET", "/api/v1/workspaces/"+url.PathEscape(workspace)+"/access", nil, &out)
	return out, err
}

func (c *Client) PutWorkspaceAccess(workspace string, req WorkspaceAccessUpdate) (WorkspaceAccess, error) {
	var out WorkspaceAccess
	err := c.do("PUT", "/api/v1/workspaces/"+url.PathEscape(workspace)+"/access", req, &out)
	return out, err
}

func (c *Client) GetInstanceAccess() (InstanceAccess, error) {
	var out InstanceAccess
	err := c.do("GET", "/api/v1/instance/access", nil, &out)
	return out, err
}

func (c *Client) AddInstanceBinding(req InstanceAccessGrant) (InstanceBinding, error) {
	var out InstanceBinding
	err := c.do("POST", "/api/v1/instance/access", req, &out)
	return out, err
}

func (c *Client) DeleteInstanceBinding(id string) error {
	return c.do("DELETE", "/api/v1/instance/access/"+url.PathEscape(id), nil, nil)
}
