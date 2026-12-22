package client

// Multi-user operational surface wire contracts: session lifecycle,
// OIDC provider configuration, invitations, and principal lifecycle
// (ADR 0016 bounded slice). No secrets or hashes appear in metadata
// responses; one-time credentials are returned with no-store by the
// daemon and never listed.

import "net/url"

const (
	InviteTargetLocal = "local"
	InviteTargetOIDC  = "oidc"

	ProvisioningInviteOnly = "invite-only"
	ProvisioningJITDomain  = "jit-domain"
	ProvisioningJITGroup   = "jit-group"
	ProvisioningDisabled   = "disabled"
)

// SessionInfo is value-free metadata for one in-memory local session.
type SessionInfo struct {
	ID            string `json:"id"`
	PrincipalID   string `json:"principalId"`
	AuthMethod    string `json:"authMethod"`
	ProviderID    string `json:"providerId,omitempty"`
	Cookie        bool   `json:"cookie,omitempty"`
	CreatedAt     string `json:"createdAt,omitempty"`
	LastSeenAt    string `json:"lastSeenAt,omitempty"`
	ExpiresAt     string `json:"expiresAt,omitempty"`
	IdleExpiresAt string `json:"idleExpiresAt,omitempty"`
	RotatedFrom   string `json:"rotatedFrom,omitempty"`
	Version       int    `json:"version,omitempty"`
	Current       bool   `json:"current,omitempty"`
}

// SessionList is returned by GET /api/v1/auth/sessions.
type SessionList struct {
	SchemaVersion int           `json:"schemaVersion"`
	Sessions      []SessionInfo `json:"sessions"`
}

// RotateSessionResult carries the rotated session metadata and the new
// bearer token plaintext exactly once for non-cookie sessions.
type RotateSessionResult struct {
	SchemaVersion int    `json:"schemaVersion"`
	Token         string `json:"token,omitempty"`
	SessionInfo
}

// CSRFResponse returns the per-session CSRF token for cookie sessions.
type CSRFResponse struct {
	SchemaVersion int    `json:"schemaVersion"`
	CSRFHeader    string `json:"csrfHeader"`
	CSRFToken     string `json:"csrfToken"`
	SessionID     string `json:"sessionId"`
}

// GroupMapping maps one exact IdP group claim value to a role binding.
type GroupMapping struct {
	Group    string      `json:"group"`
	Role     string      `json:"role"`
	Scope    AccessScope `json:"scope,omitempty"`
	Instance bool        `json:"instance,omitempty"`
}

// OIDCProvider is non-secret provider configuration. ClientSecretRef names
// a write-only secret-store entry; secret values never live in provider
// state, API responses, or backups.
type OIDCProvider struct {
	ID                    string         `json:"id"`
	Name                  string         `json:"name,omitempty"`
	Enabled               bool           `json:"enabled"`
	ProvisioningMode      string         `json:"provisioningMode"`
	IssuerURL             string         `json:"issuerUrl"`
	ClientID              string         `json:"clientId"`
	ClientSecretRef       string         `json:"clientSecretRef,omitempty"`
	RedirectURIs          []string       `json:"redirectUris"`
	Scopes                []string       `json:"scopes"`
	Algorithms            []string       `json:"algorithms,omitempty"`
	ClockSkewSeconds      int            `json:"clockSkewSeconds,omitempty"`
	DiscoveryTTLSeconds   int            `json:"discoveryTtlSeconds,omitempty"`
	JWKSCacheTTLSeconds   int            `json:"jwksCacheTtlSeconds,omitempty"`
	GroupClaim            string         `json:"groupClaim,omitempty"`
	GroupMappings         []GroupMapping `json:"groupMappings,omitempty"`
	AllowedEmailDomains   []string       `json:"allowedEmailDomains,omitempty"`
	EndSessionEndpoint    string         `json:"endSessionEndpoint,omitempty"`
	PostLogoutRedirectURI string         `json:"postLogoutRedirectUri,omitempty"`
	AllowBrowser          bool           `json:"allowBrowser,omitempty"`
	CreatedAt             string         `json:"createdAt,omitempty"`
	CreatedBy             string         `json:"createdBy,omitempty"`
	UpdatedAt             string         `json:"updatedAt,omitempty"`
	UpdatedBy             string         `json:"updatedBy,omitempty"`
}

// OIDCProviderList is returned by GET /api/v1/auth/providers.
type OIDCProviderList struct {
	SchemaVersion int            `json:"schemaVersion"`
	Providers     []OIDCProvider `json:"providers"`
}

// IdentityLink is one verified OIDC (issuer, subject) link record.
type IdentityLink struct {
	ID           string `json:"id"`
	PrincipalID  string `json:"principalId"`
	ProviderID   string `json:"providerId"`
	Issuer       string `json:"issuer"`
	Subject      string `json:"subject"`
	CreatedAt    string `json:"createdAt,omitempty"`
	TombstonedAt string `json:"tombstonedAt,omitempty"`
	UnlinkedAt   string `json:"unlinkedAt,omitempty"`
}

// IdentityLinkList is returned by GET /api/v1/principals/{id}/identities.
type IdentityLinkList struct {
	SchemaVersion int            `json:"schemaVersion"`
	Links         []IdentityLink `json:"links"`
}

// Invite is value-free invitation metadata.
type Invite struct {
	ID             string `json:"id"`
	TargetKind     string `json:"targetKind"`
	TargetUsername string `json:"targetUsername,omitempty"`
	ProviderID     string `json:"providerId,omitempty"`
	Issuer         string `json:"issuer,omitempty"`
	Subject        string `json:"subject,omitempty"`
	CreatedAt      string `json:"createdAt,omitempty"`
	CreatedBy      string `json:"createdBy,omitempty"`
	ExpiresAt      string `json:"expiresAt,omitempty"`
	RevokedAt      string `json:"revokedAt,omitempty"`
	RedeemedAt     string `json:"redeemedAt,omitempty"`
	RedeemedBy     string `json:"redeemedBy,omitempty"`
}

// InviteCreateRequest creates a one-time invitation. The plaintext secret
// is returned once in InviteCreateResult and only its hash is stored.
type InviteCreateRequest struct {
	TargetKind     string `json:"targetKind"`
	TargetUsername string `json:"targetUsername,omitempty"`
	ProviderID     string `json:"providerId,omitempty"`
	Issuer         string `json:"issuer,omitempty"`
	Subject        string `json:"subject,omitempty"`
	ExpiresAt      string `json:"expiresAt,omitempty"`
}

// InviteCreateResult carries metadata plus the one-time invite secret.
type InviteCreateResult struct {
	SchemaVersion int    `json:"schemaVersion"`
	Secret        string `json:"secret,omitempty"`
	Invite
}

// InviteList is returned by GET /api/v1/invites.
type InviteList struct {
	SchemaVersion int      `json:"schemaVersion"`
	Invites       []Invite `json:"invites"`
}

// InviteRedeemRequest redeems a local invite and sets the local password.
type InviteRedeemRequest struct {
	Secret   string `json:"secret"`
	Password string `json:"password,omitempty"`
}

// InviteRedeemResult returns the created principal metadata.
type InviteRedeemResult struct {
	SchemaVersion int       `json:"schemaVersion"`
	Principal     Principal `json:"principal"`
}

// PrincipalLifecycleRequest carries an optional bounded reason marker.
type PrincipalLifecycleRequest struct {
	Reason string `json:"reason,omitempty"`
}

// Client methods.

func (c *Client) ListSessions() (SessionList, error) {
	var out SessionList
	err := c.do("GET", "/api/v1/auth/sessions", nil, &out)
	return out, err
}

func (c *Client) RotateSession(id string) (RotateSessionResult, error) {
	var out RotateSessionResult
	err := c.do("POST", "/api/v1/auth/sessions/"+url.PathEscape(id)+"/rotate", nil, &out)
	return out, err
}

func (c *Client) LogoutAll() error {
	return c.do("DELETE", "/api/v1/auth/sessions", nil, nil)
}

func (c *Client) Logout() error {
	return c.do("POST", "/api/v1/auth/logout", nil, nil)
}

func (c *Client) RevokePrincipalSessions(principalID string) error {
	return c.do("DELETE", "/api/v1/principals/"+url.PathEscape(principalID)+"/sessions", nil, nil)
}

func (c *Client) SuspendPrincipal(id string, req PrincipalLifecycleRequest) (Principal, error) {
	var out Principal
	err := c.do("POST", "/api/v1/principals/"+url.PathEscape(id)+"/suspend", req, &out)
	return out, err
}

func (c *Client) RestorePrincipal(id string) (Principal, error) {
	var out Principal
	err := c.do("POST", "/api/v1/principals/"+url.PathEscape(id)+"/restore", nil, &out)
	return out, err
}

func (c *Client) DeletePrincipal(id string) (Principal, error) {
	var out Principal
	err := c.do("POST", "/api/v1/principals/"+url.PathEscape(id)+"/delete", nil, &out)
	return out, err
}

func (c *Client) ListPrincipalIdentities(id string) (IdentityLinkList, error) {
	var out IdentityLinkList
	err := c.do("GET", "/api/v1/principals/"+url.PathEscape(id)+"/identities", nil, &out)
	return out, err
}

func (c *Client) UnlinkPrincipalIdentity(principalID, linkID string) error {
	return c.do("DELETE", "/api/v1/principals/"+url.PathEscape(principalID)+"/identities/"+url.PathEscape(linkID), nil, nil)
}

func (c *Client) ListOIDCProviders() (OIDCProviderList, error) {
	var out OIDCProviderList
	err := c.do("GET", "/api/v1/auth/providers", nil, &out)
	return out, err
}

func (c *Client) CreateOIDCProvider(p OIDCProvider) (OIDCProvider, error) {
	var out OIDCProvider
	err := c.do("POST", "/api/v1/auth/providers", p, &out)
	return out, err
}

func (c *Client) GetOIDCProvider(id string) (OIDCProvider, error) {
	var out OIDCProvider
	err := c.do("GET", "/api/v1/auth/providers/"+url.PathEscape(id), nil, &out)
	return out, err
}

func (c *Client) UpdateOIDCProvider(id string, p OIDCProvider) (OIDCProvider, error) {
	var out OIDCProvider
	err := c.do("PUT", "/api/v1/auth/providers/"+url.PathEscape(id), p, &out)
	return out, err
}

func (c *Client) DeleteOIDCProvider(id string) error {
	return c.do("DELETE", "/api/v1/auth/providers/"+url.PathEscape(id), nil, nil)
}

func (c *Client) CreateInvite(req InviteCreateRequest) (InviteCreateResult, error) {
	var out InviteCreateResult
	err := c.do("POST", "/api/v1/invites", req, &out)
	return out, err
}

func (c *Client) ListInvites() (InviteList, error) {
	var out InviteList
	err := c.do("GET", "/api/v1/invites", nil, &out)
	return out, err
}

func (c *Client) RevokeInvite(id string) error {
	return c.do("DELETE", "/api/v1/invites/"+url.PathEscape(id), nil, nil)
}

func (c *Client) RedeemInvite(id string, req InviteRedeemRequest) (InviteRedeemResult, error) {
	var out InviteRedeemResult
	err := c.do("POST", "/api/v1/invites/"+url.PathEscape(id)+"/redeem", req, &out)
	return out, err
}
