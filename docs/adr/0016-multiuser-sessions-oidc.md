# ADR 0016: Multi-user sessions, OIDC integration, and isolation boundaries

- Status: Proposed design contract; a bounded implementation slice
  (sandman-5uu) is recorded under "Bounded implementation status" below.
  The remaining gaps and activation gate are still in force; this is not
  an approval to claim full isolation or production multi-tenancy.
- Date: 2026-12-22
- Bead: `sandman-71e` (M13 identity/session follow-on design)
- Related:
  [`0015-project-scoped-identity-and-access.md`](0015-project-scoped-identity-and-access.md) (ADR 0015),
  [`feature-boundaries.md`](../architecture/feature-boundaries.md),
  [`workspace-model.md`](../concepts/workspace-model.md),
  [`adr/0013-workspace-environments.md`](0013-workspace-environments.md),
  [`security/sandman-threat-model.md`](../concepts/sandman-threat-model.md),
  [`security/public-private-boundary.md`](../contributing/public-private-boundary.md),
  [`state-ownership.md`](../operations/state-ownership.md),
  [`migrations.md`](../operations/migrations.md),
  [`backup.md`](../operations/backup.md),
  [`events.md`](../reference/events.md),
  [`promotion.md`](../guides/promotion.md),
  [`qualification-matrix.md`](../contributing/qualification-matrix.md),
  [`json-contracts.md`](../reference/json-contracts.md),
  [`authentication.md`](../operations/authentication.md#authentication-modes-and-project-scoped-roles-optional)

## Summary and decision

This ADR extends [ADR 0015](0015-project-scoped-identity-and-access.md) and the bounded
identity/RBAC slice already present in this tree (local operator principals,
service accounts, hashed tokens, scoped role bindings, audit attribution,
and ephemeral local sessions) with **OIDC login, browser sessions, user
lifecycle, and the remaining isolation boundaries**. It closes the design
questions ADR 0015 left open for interactive multi-user operation without
turning workspace authorization into physical multi-tenancy.

The decision is:

1. **Local identity stays; OIDC is the primary interactive method.** Local
   operator principals (salted PBKDF2 passwords) and `legacy-basic` remain
   supported for bootstrap, break-glass, and deployments without an IdP.
   OIDC is additive, configured per provider, and disabled until explicitly
   enabled. Service accounts remain token-only automation principals.
2. **OIDC uses authorization code + PKCE with a strict validation contract.**
   Identity is the `(issuer, subject)` pair, never email or a client-supplied
   name. Discovery/JWKS are fetched over HTTPS, issuer/audience/signature/
   `exp`/`nbf`/nonce/state/PKCE/redirect URI are validated, and implicit or
   password grants are not supported. CLI login uses device authorization or
   loopback redirect; browser login uses the dashboard callback.
3. **Sessions are opaque, server-side, and in-memory.** Browser authentication
   uses an `HttpOnly` session cookie (Secure + `__Host-` when HTTPS
   termination is configured, `SameSite=Lax`); CLI/SDK automation uses the
   existing `Authorization: Bearer ssn_...` session token or a service token.
   IdP access/refresh/ID tokens are never persisted, and plaintext session
   material never lives in state or backups. Sessions expire (idle + absolute),
   rotate on login/privilege-sensitive events, and are revoked immediately on
   logout, password change, suspension/deletion, link unlink, or provider
   disable. Daemon restart invalidates all sessions.
4. **CSRF protection is mandatory for cookie-authenticated state changes.**
   Cookie sessions require a per-session CSRF token and strict same-origin
   validation on every unsafe method; Bearer clients are not cookie
   authenticated and are exempt. Login flows use state/nonce/PKCE and reject
   cross-origin callbacks. The existing promotion same-origin check is a
   precedent, not a substitute for global cookie CSRF enforcement.
5. **User lifecycle is explicit and reversible until deleted.**
   Lifecycle adds invitation, suspension, and tombstoned deletion on top of
   the current `active`/`disabled` status. Suspension/deletion revoke all
   sessions and service tokens immediately; role bindings stay inert while
   suspended and are removed on deletion. Deletion cannot remove the last
   active instance-admin or workspace owner. A deleted OIDC identity is not
   silently resurrected by JIT login.
6. **JIT provisioning is opt-in and role-minimal.** Provider configuration
   chooses `invite-only` (default), allowlisted domain JIT, or allowlisted
   group JIT. A JIT principal receives no roles unless an explicit,
   admin-configured group-to-role mapping grants them; group-derived bindings
   are marked managed and reconciled on login. Email matching never links or
   merges accounts.
7. **Isolation remains authorization within one daemon, not tenant
   isolation.** Workspace is the primary authorization boundary;
   environment/project scopes narrow grants; cross-project operations require
   every involved scope; cross-workspace operations are denied except for
   instance-admin-audited recovery. The current bounded slice enforces this
   only on a subset of routes: a complete route inventory and authorization
   chokepoint coverage is a prerequisite before claiming the boundary.
   TLS/network, worker/Docker, state/backup, and privileged-transform gaps
   remain explicit residuals.
8. **Changes are additive and lifecycle-managed.** New provider/invite/
   lifecycle state lives under the existing `identity/` root with an additive
   migration family (`identity` v2), included in backup metadata without
   plaintext credentials, excluded from reset except as a destructive wipe,
   and strictly version-checked. Existing `workspaces/access.json`, auth
   modes, tokens, audit streams, and worker/text-protocol behavior keep
   compatible semantics.

**Activation gate.** This is a design contract. Before relying on OIDC,
cookie sessions, or isolation claims in production, the ADR 0015
threat-model trigger and activation checklist must be recorded, the full
route authorization inventory must pass REST/MCP/UI/SSE parity tests, TLS
termination must be configured for cookie sessions and non-loopback
traffic, and `auth-security-secrets` must close the adversarial/redaction/
rotation qualification gaps in
[`qualification-matrix.md`](../contributing/qualification-matrix.md#auth-security-secrets).
A partial deployment that exposes cookie/session/OIDC behavior without TLS
or complete route authorization is a false-isolation failure mode.

## Context and evidence

### Implemented baseline in this tree

The current tree contains a bounded identity/RBAC implementation (despite
some boundary docs still describing all identity/RBAC work as deferred):

- `identity.go` defines the three auth modes (`disabled`, `legacy-basic`,
  `rbac`), constant-time Basic compatibility, built-in roles and permission
  matrix, salted PBKDF2 password hashes, SHA-256 service-token hashes,
  scoped role checks with 401/403/404 semantics, project-scope derivation,
  and an in-memory local-session store. `auth.go` still documents and
  implements the older optional Basic gate; `authConfig.effectiveMode` and
  `authMiddleware` now select the mode behavior.
- `api_identity.go` exposes `GET /api/v1/auth/whoami`,
  `POST/DELETE /api/v1/auth/sessions`, principal/service-account/token
  lifecycle endpoints, workspace access `GET/PUT`, and instance access
  endpoints. Responses never include password/token hashes; plaintext service
  and session tokens are returned once with `Cache-Control: no-store`.
- `client/identity.go` and `internal/cli/identity.go` provide the wire
  contracts and CLI verbs (`access whoami|list|grant|revoke`, `user`,
  `service-account`, `token`, `session`); `main.go` and `client/client.go`
  support Bearer tokens and secret-free token env/file flags. The README
  documents the modes and states that OIDC login and the interactive session
  UI are deferred ([authentication.md](../operations/authentication.md#authentication-modes-and-project-scoped-roles-optional)).
- `identity_access_test.go` covers project-scoped authorization, token
  lifecycle/rotation/revocation, legacy/disabled compatibility, audit
  attribution and redaction, and identity state migration/backup/reset.
- `audit.go` (+ `identity.go`) already append actor/scope/decision fields to
  mutation audit and write a value-free `audit/security.jsonl` security
  stream; `internal/stateinventory/registry.go` declares the `identity` root
  and `audit` root; `internal/migrations/families.go` registers `identity-v1`
  and creates `identity/principals`, `identity/tokens`, and
  `workspaces/access.json`.

### What this baseline does not implement

Evidence from the same files and docs:

- **No OIDC.** There is no provider configuration, discovery/JWKS client,
  callback/login/logout endpoint, ID-token validation, group mapping, or JIT
  provisioning in `identity.go`, `api_identity.go`, or the CLI. README says
  OIDC is deferred.
- **No cookie browser session or CSRF layer.** Local sessions are returned as
  opaque `ssn_...` Bearer tokens by `POST /api/v1/auth/sessions`; the HTTP
  middleware authenticates only from Basic/`Authorization: Bearer` (and the
  worker header on worker routes). No cookie is parsed, set, or cleared; no
  session CSRF token exists. The only same-origin check is the promotion
  apply/approval helper (`api_promote_apply.go`, `api_promote_approvals.go`).
- **Session lifecycle gaps.** Sessions live in an in-memory map with a fixed
  12-hour TTL, pruned on issue/auth; there is no idle timeout, rotation,
  list-sessions, logout-all, or streaming revalidation contract. Password
  rotation and disable revoke sessions; daemon restart drops them all.
- **Lifecycle gaps.** Principals have `active`/`disabled` only; there is no
  invite/redeem flow, suspended state, tombstoned deletion, OIDC identity
  link object, or self-service password reset. Service-account `DELETE`
  disables the principal and revokes tokens while retaining the record.
- **Authorization coverage gap.** `requirePermission`/`allowedForRequest`/
  `canViewWorkspaceForRequest`/`authorizeJob` are wired into a subset of
  handlers (e.g. `api.go`, `api_identity.go`, `api_workspaces.go`,
  `backup.go`, `health.go`), while many other route files (events,
  connectors, contracts, quotas, notifications, promotion, replication,
  tools, uploads, SSE, MCP tools) do not call the chokepoint in this slice.
  Authentication still covers the HTTP mux, but authentication alone is not
  resource authorization. This ADR treats route-inventory completion as a
  hard prerequisite for any isolation claim.
- **Documentation drift.** `feature-boundaries.md`, `workspace-model.md`, and
  ADR 0015 describe per-principal identity/RBAC, access bindings, and audit
  attribution as deferred design-only; the code and README now implement a
  bounded slice. This ADR records the baseline accurately and does not edit
  those documents; the activation owner must reconcile them in the
  implementation bead.
- **No TLS in the daemon.** `auth.go`, README, and the threat model confirm
  plaintext HTTP; credentials, cookies, and payloads are readable on-path
  unless an operator supplies TLS termination externally. The worker token
  is a shared fleet secret; the text protocol on 4242 is outside HTTP auth;
  worker `/exec` is outside operator identity; Docker/privileged-worker
  authority is host-equivalent ([`feature-boundaries.md`](../architecture/feature-boundaries.md#current-trust-boundaries),
  [`security/sandman-threat-model.md`](../concepts/sandman-threat-model.md#scope-and-trust-boundaries)).

### Workspace and project model

- Workspace/environment records are ownership, configuration, policy, quota,
  retention, attribution, and health scopes; exclusive ownership is stored in
  `workspaces/ownership.json`, and role bindings in `workspaces/access.json`
  ([`workspace-model.md`](../concepts/workspace-model.md#identity-rbac-and-multi-tenancy-boundary),
  [`state-ownership.md`](../operations/state-ownership.md#daemon-state-directory-state)).
  Workspace definitions and `.sandman/workspace.yaml` bindings remain
  secret-free; contexts carry endpoint/auth references.
- Project scope is derived from deployment bindings, deployment outcomes,
  and `Pipeline.Project`; missing/ambiguous association yields no
  project-scoped grant and fails closed to environment/workspace or
  instance-admin (`identity.go` scope resolver; ADR 0015
  [project scoping](0015-project-scoped-identity-and-access.md#project-scoping-and-cross-project-boundaries)).
- The operative security boundary remains the threat-model deferral
  conditions and triggers ([`security/sandman-threat-model.md`](../concepts/sandman-threat-model.md#the-seven-deferral-conditions-2026-11-24-memo),
  [when full RBAC/tenancy becomes required](../concepts/sandman-threat-model.md#when-full-rbactenancy-becomes-required)).
  ADR 0015's non-claims are unchanged: same daemon, disk, worker fleet,
  Docker socket/root authority, host logs, and shared network
  ([non-claims](0015-project-scoped-identity-and-access.md#non-claims-and-non-goals)).

## Threat model and trust boundaries

### Assets

- Local password hashes, OIDC client secrets, service-token hashes, invite
  secrets, session cookie/bearer values, CSRF tokens, OIDC authorization
  codes/ID/access/refresh tokens, PKCE verifiers, and state/nonce values.
- Role bindings, principal lifecycle records, provider configuration, and
  identity-link mappings.
- Repository contents, pipelines, jobs/logs, artifacts, contracts,
  connectors, secrets, events, usage, backup archives, and audit history.
- Execution authority: worker registration, worker `/exec`, Docker socket,
  and host resources.

### Adversaries in scope

A mistaken operator; a stolen or replayed cookie/bearer/token; a malicious
web page attempting CSRF or login CSRF; an attacker on the plaintext network
path; a compromised or misconfigured IdP; a compromised operator
workstation; an authorized user attempting cross-workspace/cross-project
access; a principal with stale role/group claims; a leaked invite link; a
reachable worker or untrusted shared worker; a malicious transform; and a
caller hitting MCP/dashboard/SSE/usage/backup outside the intended
authorization path. Host root and physical tenant isolation remain outside
the boundary.

### Session/OIDC/isolation boundary table

| Boundary | What crosses it | Control in this design | Explicit residual |
| --- | --- | --- | --- |
| Browser → daemon dashboard/API | Cookie, CSRF header, requests, responses | Opaque server-side session cookie (`HttpOnly`, `Secure` under TLS, `SameSite=Lax`), idle/absolute expiry, rotation, CSRF token + strict Origin/Sec-Fetch-Site check, no token in URLs | Without TLS termination cookie login is refused outside loopback; XSS on the dashboard can act as the session (CSP/same-origin discipline required); cookie theft is replayable until expiry/revocation |
| CLI/SDK → daemon API | Bearer service/session token, Basic credential | Constant-time hash lookup, no-store one-time issuance, scoped token ceiling ∩ grants, immediate revocation | Bearer token readable on-path without TLS; client must protect env/file/stdin and avoid shell history |
| Daemon ↔ IdP | Discovery/JWKS/token exchange, redirects | HTTPS issuer/endpoints, exact issuer/audience/client/redirect validation, PKCE S256, state/nonce, JWKS rotation with bounded refresh, no implicit/password flow, short local session | Compromised/misconfigured IdP can assert identities; IdP session/logout remains IdP responsibility; discovery availability outage blocks new logins (existing sessions unaffected) |
| Invite/recovery path | One-time invite/redeem secret, local bootstrap | Hashed at rest, short expiry, one-time redemption, no implicit roles, rate-limited, admin/owner bounded grants, audit + break-glass local state authority | Out-of-band delivery (email/chat) can be forwarded; leaked invite can be redeemed until expiry/revocation; host root can reset state |
| Role/group changes → sessions | IdP group claims, local bindings, provider config | Authorization re-reads access state per request; bindings invalidated immediately; group-managed bindings reconciled at login; disable/delete revokes sessions/tokens | Group claim freshness is bounded by login/sync cadence; stale IdP group membership persists until next login/reconciliation |
| Daemon → worker / worker → daemon | Shared worker token, job payloads, secrets, exec | Shared worker token remains separate from operator/session/OIDC auth; worker routes never accept operator tokens; worker not a workspace principal | No per-worker identity/mTLS; shared token replay; plaintext transport; worker `/service` authentication gap; worker/Docker root-equivalence and no tenant isolation |
| HTTP API/MCP/dashboard/SSE front ends | Resource operations through multiple surfaces | One shared authn + ownership resolver + permission chokepoint; REST/MCP/UI/SSE parity tests; route inventory classification | Current slice authorizes only subset of routes; incomplete coverage is a defect that must fail the activation gate |
| Operator → daemon local state/backups | Identity metadata, role bindings, audit, backup archive | 0700/0600 state, hashed secrets, secret store excluded from backups, identity/provider non-secret metadata included, audit append-only | Host root/daemon user can read state/audit and bypass controls; backup contains all workspaces' non-secret data and identity hashes; no at-rest encryption redesign |
| Non-HTTP text protocol / replication peer routes | Fleet commands, peer read grants | Unchanged; replication peer routes enforce their own scoped read-only grants outside operator session auth | Text protocol has no operator identity; firewall/disable prerequisite remains |
| Outbound webhooks/connectors/transforms | Payloads, secret refs, mounted env/files | Scope-validated secret bindings, payload redaction, no cross-workspace secret resolution; workspace authz gates who defines jobs | Authorized editor/operator or privileged transform/worker can read/exfiltrate data it is permitted to access; plain-http webhooks and SSRF remain admin-bounded risks |

## User lifecycle

### States and compatibility

Current principals have `kind` (`operator|service`) and `status`
(`active|disabled`). To keep older readers compatible, `status` remains the
authentication gate (`active` or `disabled`). This design adds:

- `lifecycleState`: `provisioned` (local/bootstrap or service account),
  `invited` (pending redemption), `active`, `suspended`, or `deleted`.
  Existing records without the field default to `active` (or `provisioned`
  if never logged in); `suspended` and `deleted` always write
  `status: disabled`.
- Optional `disabledReason`, `deletedAt`, `deletedBy`, `suspendedAt`,
  `suspendedBy`, `invitedAt`/`inviteId`, and identity-link metadata.
  Credentials/hashes remain internal and are never returned by API/CLI.

Only `active` (and `invited` after redemption completes) principals
authenticate. Disabled/suspended/deleted principals fail authentication with
the uniform `401 unauthorized`; no existence or state detail is returned to
the caller.

### Provisioning

- **Local operator:** `POST /api/v1/principals` (current) creates a local
  operator with a salted PBKDF2 password. Admin policies keep password input
  out of process arguments and logs (env/file/stdin); minimum length and
  hashing parameters match `identity.go`. Optional bootstrap CLI writes the
  first local/instance-admin credential locally with a state lock and audit
  record; it never requires an authenticated API caller.
- **Invite-created operator:** an admin/owner with sufficient grants creates
  an invite that produces a principal only on redemption. The invite records
  issuer/provider and either a verified `(issuer, subject)` target (preferred
  for OIDC) or a local username target. Email/display name is a hint for the
  inviter, **not** an identity key; a callback whose verified subject does
  not match the invite target is rejected. Invited principals have no roles
  unless the inviter also records bounded role bindings at or after
  redemption, and bindings can never exceed the inviter's own grants.
- **OIDC JIT:** allowed only when provider provisioning mode permits it (see
  OIDC section). Creates a principal keyed by the provider/link record; no
  role is granted automatically unless an explicit group mapping matches.
- **Service account:** `POST /api/v1/service-accounts` (current) creates a
  token-only principal owned by the instance or a workspace; workspace owners
  may manage workspace-owned accounts within their grants, and only
  instance-admin manages instance-level accounts. Service accounts cannot
  have passwords, OIDC links, invite redemption, or cookie sessions.

### Invitation flow

- Endpoints: `POST /api/v1/invites` (create), `GET /api/v1/invites` (list
  metadata without secrets), `DELETE /api/v1/invites/{id}` (revoke), and
  `POST /api/v1/invites/{id}/redeem` (public, rate-limited, requires the
  one-time secret). Browser invites link to the OIDC login flow; local
  invites set a password only after successful secret redemption.
- Invite records under `identity/invites/<id>.json` hold id, target kind
  (local/OIDC issuer+subject), inviter principal id, created/expiry/revoked
  metadata, optional bounded pre-shaped role grants, and only a hash of the
  high-entropy invite secret (`inv_` prefix, never stored plaintext).
  Plaintext is returned exactly once with `Cache-Control: no-store` and is
  never logged, audited, or backed up as plaintext. Default TTL is bounded
  (design default 72 hours; maximum configurable policy not exceeding 7
  days) and redemption is single-use and atomic.
- Redeeming an invite creates/activates the target principal, audits
  `invite.redeemed` and `principal.created`/`identity.linked`, and issues no
  implicit session beyond the normal subsequent login. A revoked/expired/
  already-used invite is indistinguishable (`404`/generic failure) to avoid
  stale-link probing. The daemon does not send email; delivery is an
  operator/out-of-band concern.

### Suspension and re-enable

- `POST /api/v1/principals/{id}/suspend` (or existing `/disable`) is a
  reversible disable. It atomically marks `lifecycleState: suspended`,
  `status: disabled`, revokes **all** sessions for the principal, revokes all
  non-revoked service tokens permanently, and records the actor and reason
  marker in security audit. Pending invites for that principal are revoked.
  Role bindings remain stored but inert while disabled.
- Re-enable (`POST .../enable` or `/restore`) restores `active` status and
  login capability, but does not resurrect revoked tokens or sessions;
  new tokens/sessions must be issued. The last-active-instance-admin guard
  rejects disabling/suspending the last admin unless another active admin or
  a verified break-glass path exists (current behavior in
  `api_identity.go`).
- Self-suspension is not allowed; suspension requires identity-admin (or a
  workspace owner for a workspace-owned service account within scope).

### Deletion

- `POST /api/v1/principals/{id}/delete` (and service-account `DELETE`)
  performs a **soft delete/tombstone**: mark `lifecycleState: deleted`,
  `status: disabled`, revoke all sessions and tokens, revoke pending
  invites, and remove/invalidate all workspace and instance role bindings
  owned by that principal. The principal record remains (with minimal
  identity metadata and `deletedAt`/`deletedBy`) so historical audit/events
  retain principal attribution. OIDC identity-link records are marked
  tombstoned/unlinked; a later JIT login for the same `(issuer, subject)`
  must not automatically recreate the deleted principal—explicit admin
  re-provisioning/restore is required.
- Guards: cannot delete the last active instance-admin; cannot delete the
  last owner of a non-default workspace; deleting oneself is allowed only if
  those guards pass and the response/session teardown completes. Deletion
  emits `principal.deleted` and `access.binding.changed` where bindings are
  removed. No automatic hard-purge of tombstones or audit history is part of
  v1; retention/PII erasure is an open question below.
- Provider disablement never deletes local principals from other providers;
  identity links are unlinked or marked unavailable and sessions from that
  provider are revoked.

### Lifecycle transition summary

| From | Action | To | Sessions/tokens | Bindings |
| --- | --- | --- | --- | --- |
| — | create local/service / invite | active / invited / provisioned | none | none until explicit grant |
| invited | redeem valid secret + verify identity | active | none (next login issues) | bounded inviter grants only if recorded/validated |
| provisioned/invited | OIDC JIT/allowlist | active (or disabled if invite pending) | none until login | none unless explicit group mapping |
| active | suspend/disable | suspended (disabled) | all sessions + tokens revoked | retained but inert |
| suspended | re-enable | active | none until new login/token | retained |
| active/suspended/invited | delete | deleted (disabled tombstone) | all revoked | all removed/inactive |
| any non-deleted | OIDC link unlink | previous state | sessions from that link revoked | unchanged manual bindings |

## OIDC integration

### Provider configuration and state

Provider configuration is additive identity state under
`identity/providers/<id>.json` (0700 directory, 0600 files), managed only by
`instance-admin` through API/CLI; no provider config is stored in workspace
definitions or project files. Fields:

- stable provider `id`, display name, enabled status, and provisioning mode
  (`invite-only` default, `jit-domain`, `jit-group`, or `disabled`);
- exact HTTPS issuer URL, client ID, redirect URI(s) (exact suffix/path
  match, no wildcard open redirects), scopes (required `openid`; profile/email
  optional), and client-secret reference (`secretRef` into the existing
  secret store; the secret value never lives in provider config/state/backup);
- expected algorithms (asymmetric allowlist such as RS256/ES256), bounded
  clock skew (default ≤ 2 minutes), discovery/JWKS cache TTL bounds, claim
  mapping for display metadata (`name`, `email`, `picture`), and explicit
  group claim name + allowlisted group-to-role/scope mapping;
- optional RP-initiated logout endpoint/post-logout redirect URI and
  whether browser cookie login is enabled for this provider.

Discovery is fetched from the issuer's `/.well-known/openid-configuration`
over HTTPS (loopback test IdP explicitly opt-in for tests only). The
returned `issuer` must exactly match configured issuer; authorization, token,
JWKS, and optional end-session endpoints must be HTTPS and pass issuer/origin
validation (no profile-specific downgrade to http, no arbitrary redirect to
unconfigured hosts). Discovery/JWKS are cached with bounded TTL and refreshed
on unknown `kid` with rate limiting; a discovery/JWKS outage fails closed
for **new** logins while existing local sessions continue until their normal
expiry or revocation. Provider secrets are rotated through the secret store
and provider metadata; issuer/audience/client changes require re-validation
and re-login.

### Login flows

- **Browser:** `GET /auth/login/{provider}` creates and stores a one-time
  `state`, `nonce`, and PKCE `code_verifier` in a short-lived server-side
  login transaction (hashed/opaque, TTL minutes, not persisted), then
  redirects to the provider authorization endpoint with `redirect_uri`,
  `scope`, `state`, `nonce`, and S256 `code_challenge`. `GET /auth/callback`
  validates `state` (single-use, bound to login transaction), exchanges the
  code over HTTPS with the PKCE verifier and client authentication, and
  validates the ID token. Only then is a local session issued and set as a
  cookie; no code/token appears in a URL after callback. Redirect targets are
  safe relative paths or configured post-login URLs; open redirects and
  protocol-relative URLs are rejected.
- **CLI:** `sandman login` supports the OIDC device authorization grant
  where advertised, or a loopback redirect listener with state+PKCE. The
  localhost listener binds loopback only, validates state/PKCE, and hands the
  resulting local session to the CLI via the local channel; no token is
  printed to a browser URL. CLI sessions are presented as `Authorization:
  Bearer ssn_...` from the same server-side session store, not cookies.
- **Unsupported:** implicit flow, resource-owner password grant, unsigned
  tokens, form_post tokens in query strings, and client-side token storage.
  Multiple conflicting credential schemes on one request are rejected rather
  than falling back to Basic or cookie.

### Validation and claims

- ID token signature verification uses the provider JWKS and allowlisted
  asymmetric algorithms; `alg: none`, symmetric secrets, embedded JWK/URL
  injection, and algorithm confusion are rejected. `iss` must equal the
  configured issuer, `aud` must contain this client, `azp` must match when
  present, and `exp`/`nbf`/`iat` are checked with bounded skew. `nonce` and
  `state` must match the single-use login transaction; authorization code
  redemption is one-time.
- Identity key is `(issuer, subject)`. Email, username, display name, and
  groups are mutable attributes and never identity keys. Account linking is
  explicit: an authenticated local principal (or instance-admin) initiates a
  link flow and completes a verified OIDC login; auto-linking by matching
  email or a client-supplied string is forbidden. A subject already linked to
  another principal is refused, never silently merged.
- Claim values used for display are size-bounded and stored only as
  non-secret metadata. Group claim names are provider-configured; missing/
  malformed group claims grant nothing.

### Provisioning, JIT, and group mapping

- Default provider provisioning is `invite-only`: an unrecognized verified
  subject is denied with a uniform authentication failure (or directed to
  request an invite) without creating a principal or revealing whether an
  invite exists.
- `jit-domain` requires an explicit allowlist of verified email domains from
  the validated token (or, preferably, verified subject/group allowlist) and
  creates a minimal active principal with **no roles**. Domain matching is a
  provisioning gate, not identity.
- `jit-group` grants only through explicit provider group mappings. A
  mapping is an admin-configured tuple `group -> role + scope` with an
  explicit workspace/environment/project (or instance role only when an
  admin explicitly allows it), bounded by the granting admin's own grants.
  Mappings are default off, exact-match after claim normalization, and
  audited on change. Group-derived bindings are marked with their source
  (`provider:<id>:group:<group>`); reconciliation on login removes stale
  managed bindings when the group/session claim no longer includes the group,
  while manual bindings are untouched. Authorization never trusts a raw
  group string from a request; it is derived from validated ID-token claims
  at login and stored as ordinary scoped bindings.
- JIT creation, group reconciliation, and link changes emit security audit
  records (`identity.jit.created`, `access.group.reconciled`, etc.) with
  provider id and principal id, not raw tokens or claims.

### SSO logout

- `POST /auth/logout` (cookie session) and `POST /api/v1/auth/logout`
  (Bearer session) always revoke the local server-side session and clear the
  cookie with matching path/attributes. Local revocation is authoritative
  and never conditional on IdP reachability.
- Optional RP-initiated logout redirects the browser to the provider's
  configured `end_session_endpoint` with `client_id` and an allowed
  `post_logout_redirect_uri`; an `id_token_hint` may be used only from the
  in-memory session record and is never persisted/logged. If the provider
  endpoint is unavailable, local session is already revoked and the user is
  returned to the local login page with an actionable message.
- Back-channel/front-channel logout notification is **not** part of v1;
  provider-side logout does not by itself invalidate other local sessions
  except where provider disable/link unlink admin actions revoke them. An
  optional signed back-channel logout endpoint is an open question below.
- Logout is idempotent and CSRF-protected; a GET request never logs out a
  cookie session.

## Local session lifecycle

### Session model and store

A session record contains: opaque session id (`ses_...`, public lookup
prefix), hash of the high-entropy bearer/cookie secret
(`ssn_...` token or cookie value; SHA-256 for 256-bit random secrets),
principal id, auth method (`password-local`, `oidc`, `basic-compat`,
`session`), provider/link id when OIDC, created/last-seen/absolute/idle
expiry, session version/rotation lineage, CSRF token hash (cookie sessions),
and `passwordUpdatedAt`/principal epoch. Sessions live in the existing
in-memory map behind `sessionsMu` and are **not written to state or
backups**; the map is bounded per principal and globally with LRU/eviction
of expired entries, and expired entries are rejected on every
authentication.

- **Bearer session (CLI/SDK):** existing `POST /api/v1/auth/sessions` creates
  a session for an authenticated operator and returns `ssn_...` once with
  `Cache-Control: no-store`. Clients send `Authorization: Bearer ssn_...`
  (`client.WithBearerToken`, `-auth-token`/env/file). Bearer clients are not
  cookie-authenticated and do not need CSRF tokens; tokens are never accepted
  in query strings or cookies for Bearer routes.
- **Cookie session (browser):** issued by OIDC callback (or an explicitly
  enabled local browser login if adopted—see open questions). Cookie value is
  the opaque session secret, never a JWT or IdP token; `HttpOnly`, `Secure`,
  `SameSite=Lax`, `Path=/`, no `Domain`, and `__Host-` name prefix when HTTPS
  is in use. `Secure` cookie issuance is only allowed when the request is
  HTTPS or arrives through a configured trusted TLS-terminating reverse proxy
  with an explicit public URL; plain-HTTP non-loopback requests are refused
  with an actionable configuration error (`session_cookie_requires_tls`).
  Loopback-only development may explicitly allow non-Secure cookies with a
  warning, never by default on a network listener.
- **Auth middleware order:** validate conflicting credential schemes first;
  choose Bearer for API clients; accept cookie only for browser/dashboard
  routes and eligible API methods with CSRF validation for unsafe methods;
  never silently fall back from an invalid Bearer to a valid cookie or Basic
  credential. Worker routes accept only the worker-token boundary (current
  worker endpoint path and shared token semantics), never operator/session
  credentials.

### Expiry, idle timeout, and rotation

- Defaults: absolute lifetime 12 hours (matching current `defaultSessionTTL`)
  and idle timeout 30 minutes (configurable within conservative bounds;
  never unbounded). Expiry is enforced on authentication with uniform `401`;
  last-seen updates are throttled (at most once per minute) to avoid state
  contention. Session records store both absolute and idle deadlines.
- Login always creates a fresh session id/secret (session fixation
  prevention); an existing session is never upgraded in place. Rotation
  issues a new secret for the same session/principal, atomically invalidates
  the old secret, and reissues the cookie; rotation is mandatory on password
  change, auth-method/link change, and privileged transitions (elevation to
  instance-admin/owner, provider re-authentication), and periodic rotation
  (e.g. every 15 minutes/half lifetime) is recommended for browser cookies.
  Bearer rotation reissues a new `ssn_...` token once (old token immediately
  invalid) via a dedicated rotate endpoint; CLI users can also revoke and
  recreate.
- Password rotation and suspension/deletion revoke all sessions for the
  principal (current behavior). Disable/link unlink/provider disable revoke
  affected sessions immediately. Role-binding changes do not need session
  revocation because authorization re-resolves durable access state on every
  request; caches must be versioned by access-state version and invalidated
  atomically.
- Streaming/SSE/held connections revalidate session validity (and access
  version) on a bounded interval and at each new event delivery attempt;
  revocation closes or stops delivery rather than relying on the original
  connection authorization forever. This closes the current gap where an
  already-open stream could outlive revocation.
- Logout options: current session (`DELETE /api/v1/auth/sessions/{id}`),
  logout-all for self (`DELETE /api/v1/auth/sessions`), and admin revoke for
  a principal (`DELETE /api/v1/principals/{id}/sessions`). Revocation is
  idempotent and audited; unknown/expired session ids do not reveal another
  principal's sessions (`404`/idempotent success according to endpoint).

### CSRF and CSRF-safe flows

- Cookie-authenticated unsafe methods (`POST`, `PUT`, `PATCH`, `DELETE`) on
  dashboard and API routes require:
  1. strict `Origin`/`Host` (or `Sec-Fetch-Site: same-origin`) validation,
     rejecting missing/mismatched origins for browser requests, `Origin:
     null`, and cross-site fetches; and
  2. a per-session CSRF token supplied in a custom header
     (`X-Sandman-CSRF`), delivered by an authenticated same-origin endpoint
     (`GET /api/v1/auth/csrf`, `Cache-Control: no-store`) or rendered into the
     same-origin dashboard; the server compares the hash in constant time.
- Missing/wrong CSRF or cross-origin browser requests return `403 forbidden`
  (or `401` if no valid session) and are recorded in security audit without
  echoing token material. Read-only GET/HEAD/OPTIONS are not CSRF-protected
  but remain authorization-checked and must not mutate state. Login POST and
  callback use state/PKCE; logout is POST; no state-changing GET endpoint is
  allowed. `SameSite=Lax` is defense in depth, not the sole control. CORS is
  disabled by default (same-origin only); enabling any cross-origin API
  requires an explicit allowlist and Bearer credentials, never cookies.
- The existing promotion same-origin helper remains and is unified with the
  shared CSRF middleware so every cookie-authenticated mutation path (not
  just promotion) is covered. Bearer-token clients are exempt from CSRF
  because their credential is not ambient, but they must still pass normal
  authorization.

### Local password auth and break-glass

- Local operator password login for browser is optional/deferred; local
  operators can use HTTP Basic (legacy compatibility/local principal) or
  create a Bearer session token, and local bootstrap/break-glass works via
  local state-directory CLI. If a browser local password form is added later
  it must be POST over TLS, rate-limited, CSRF/login-CSRF protected, return
  generic failures, and set the same cookie/CSRF contract; it must not
  replace break-glass.
- Break-glass remains separate (local filesystem/state-dir authority, one-time/
  short-lived instance-admin, audited); it must not be usable as a browser
  cookie session or silently converted to a permanent principal. Existing
  `legacy-basic` compatibility principal stays an explicit admin path until
  disabled after OIDC/break-glass verification.

## Service tokens, worker tokens, and credential interplay

| Credential | Prefix / source | Accepted surfaces | Session/cookie | Notes |
| --- | --- | --- | --- | --- |
| Local password | PBKDF2 hash in `identity/principals` | Basic auth for local operator; optional future browser form | No (creates session/token on demand) | Password never returned; rotation revokes sessions |
| Service token | `smn_...` hashed in `identity/tokens` | `Authorization: Bearer` on operator API routes | No cookie, no session | Token narrowing ∩ current principal grants; revoke/expire/disable immediate; rotation overlap current |
| Session bearer | `ssn_...` in-memory | `Authorization: Bearer` on operator API routes | Not cookie | Returned once, no-store; 12h default; CLI/API only; rotate/revoke |
| Browser session | Opaque cookie value in-memory | Dashboard + cookie-eligible API with CSRF | Yes, `HttpOnly`/Secure/SameSite | OIDC-issued; never in URL/body; revoke/logout all |
| Invite | `inv_...` hashed in `identity/invites` | Only invite redeem endpoint | No | One-time, short TTL, no API resource access |
| Worker token | `SANDMAN_WORKER_TOKEN` shared env | `X-Sandman-Worker-Token` or Bearer on worker join/exec | No | Fleet secret; never accepted as operator/service/OIDC credential; worker endpoints never accept operator tokens |
| Replication grant | existing peer scoped token | `/api/v1/replication/v1/` peer routes outside operator middleware | No | Existing scoped read-only grant; not a user session |
| System | Internal daemon process | Background jobs/reconcilers | No | Explicit `system` actor in audit/events; cannot be minted over HTTP |

Rules:

- A service account cannot authenticate via OIDC, receive a cookie/session,
  or be managed by ordinary workspace members outside its owner scope;
  service tokens are never accepted on worker join/registration or worker
  `/exec`.
- Effective service-token authorization is the intersection of the token's
  narrowing ceiling and the principal's current live role bindings; disabling
  the principal, deleting it, or revoking/expiring the token denies on the
  next request. Existing token hash/backup/rotation behavior is preserved;
  token hashes are never returned or audited and plaintext is returned once.
- Session tokens and service tokens share the same principal authorization
  resolver but differ in lifetime/issuance: a browser cookie never grants
  anything a service token cannot, and a service token cannot gain the
  browser CSRF-exempt treatment outside explicit Bearer semantics. Conflicting
  schemes (worker header + operator Bearer, Basic + Bearer, cookie + invalid
  Bearer) are rejected rather than tried in fallback order.
- OIDC access/refresh/ID tokens are never API credentials. Only the
  daemon-issued local session (cookie or bearer) authenticates to Sandman;
  the daemon does not call downstream APIs with IdP tokens. Authentication
  provider tokens are not persisted (at most in-memory session metadata for
  logout hint) and are never written to `/api/v1`, audit, events, logs,
  backups, or UI localStorage.

## Project/workspace isolation boundaries

### Authorization scope model

The implementation's current scope model is adopted and extended, not
replaced:

- **Instance > workspace > environment > project.** Workspace is the
  primary boundary; environment narrows grants; project is an optional
  derived scope from workspace deployment bindings, deployment outcomes, and
  `Pipeline.Project` (no duplicate project ownership store). Project names
  are not globally unique; grants always carry workspace and relevant
  environment/project qualification.
- **Deny by default in `rbac`.** Every authenticated resource request must
  resolve ownership and require a permission at the target scope before
  mutation/read. Current semantics: missing/invalid credentials → `401
  unauthorized`; visible scope without permission → `403 forbidden`; hidden
  workspace/unknown resource → `404 not_found`; cross-workspace operation →
  denied (or instance-admin-audited recovery). `instance-admin` can view all
  scopes but remains audited and bound by invariants; `instance-auditor` is
  read-only. `disabled` and `legacy-basic` preserve historical all-access
  behavior (explicitly not isolation).
- **Ownership resolution:** repos/pipelines/deployments use
  `workspaces/ownership.json` and implicit `default/default` for legacy
  unowned resources; jobs/logs/artifacts/commits/quality/assessments/backfills
  inherit pipeline/repo owner; deployments use request/outcome/journal with
  target existence/authorization re-check; secrets/connectors/contracts gain
  additive ownership metadata migrated to `default/default` where absent;
  events filter by envelope/subscription scope; unknown/global resources
  require instance-admin or fail closed. Project ambiguity yields no
  project-scoped authorization; names are never used to infer grants.
- **Cross-project and cross-workspace:** within one workspace, a cross-project
  operation requires permission on every involved project (or an encompassing
  environment/workspace grant on each); across workspaces, pipeline inputs,
  secret resolution, connectors, contracts, event subscriptions/replay,
  promotion, and ownership adoption are refused in v1 unless instance-admin
  performs an audited recovery. Lists filter to visible entries; explicit
  hidden filters return empty/404 consistently to avoid existence
  enumeration; visible-scope insufficient permission returns 403.

### Current coverage and required gap closure

The code inspection above shows authorization is not yet uniformly wired:
`api_identity.go`, `api_workspaces.go`, parts of `api.go`, `backup.go`, and
`health.go` call the chokepoint, while many route families do not. Until an
explicit route inventory classifies every registered route (public login,
authenticated-read, authenticated-write, worker-only, replication-peer,
dashboard asset) and every classified route calls the shared ownership/
permission resolver, the daemon must not claim workspace isolation. MCP
tools, SSE streams, service proxy, usage/attribution, events, connectors,
contracts, quotas, promotion, notifications, upload/download, tags, and
replication management are in scope for that inventory. This ADR designates
the following as required before activation:

- a maintainable route inventory test that fails on unclassified routes;
- REST/MCP/UI/SSE parity tests for the same resource;
- fail-closed behavior for resources whose owner cannot be resolved;
- secret references resolved only within the caller's authorized scope,
  with values still write-only and cross-workspace references refused.

### Residual gaps: TLS, network, worker, host

These are **not solved by OIDC/sessions/RBAC** and remain explicit residuals:

- **TLS termination:** the daemon does not terminate TLS. Cookie sessions
  require HTTPS through an operator-managed reverse proxy (or loopback
  exception); OIDC discovery/token exchange itself requires HTTPS to the
  IdP. Without TLS, Basic/passwords, Bearer/session tokens, cookies, query
  payloads, and job data are readable or replayable on-path. Proxy trust
  configuration, HSTS, certificate management, and `Secure` cookie
  detection are deployment prerequisites; trusted forwarded-header identity
  is not supported in v1, and `source_ip` remains transport-level unless a
  trusted-proxy design is explicitly approved.
- **Network isolation:** 4242 and 9595 firewall/peer rules, ingress
  `whitelist-source-range`, and mDNS exposure remain operational controls
  ([`security/sandman-threat-model.md`](../concepts/sandman-threat-model.md#scope-and-trust-boundaries)).
  The non-HTTP text protocol on 4242 has no operator authentication and must
  be firewalled/disabled before relying on RBAC; replication peer routes
  enforce their own grants and are not user sessions.
- **Worker isolation:** workers attach to one control plane, are not
  workspace principals, and remain gated only by the shared
  `SANDMAN_WORKER_TOKEN` (where configured). Direct worker `/exec` has no
  per-worker identity/mTLS, secret env values travel in cleartext
  `execRequest.Env`, worker `/service` has no token check in the current
  boundary record, and workers may run privileged/`hostNetwork` with Docker
  socket access. A compromised worker or authorized transform can read
  mounted data/secrets. Per-worker identity, mTLS, remote secret policy, and
  isolation are deferred federation/storage work, not delivered here.
- **Host/state/backup:** all workspaces share one daemon process, disk, host
  logs, and Docker socket. Host root or the daemon service user can read
  state, audit, identity hashes, and backups; `instance-admin` backup access
  contains all workspaces' non-secret data and token hashes (secret values
  remain excluded). Sessions are in-memory only; tokens are hashed at rest
  but backup exposure permits offline data disclosure and requires credential
  rotation. No at-rest encryption or physical tenant isolation is promised.
- **Privileged execution:** roles grant operations, not data-protection
  against an authorized editor/operator who can define jobs and inspect
  job inputs/outputs, or against a privileged transform/worker. Secret
  bindings, mount permissions, and worker trust remain part of this residual.
- **Audit/host integrity:** append-only JSONL audit and security streams are
  best-effort, local, and not immutable against host root; no HTTP audit
  export or log-shipping integrity chain is added here.

## API, UI, and CLI surface

All additions are additive; existing paths/fields keep compatibility. Every
new endpoint uses the uniform JSON error envelope and value-free errors.

### Existing identity surface (baseline)

- `GET /api/v1/auth/whoami` — authenticated principal, auth mode/method,
  token id (when Bearer service/session), effective role summary; no
  credentials.
- `POST /api/v1/auth/sessions` / `DELETE /api/v1/auth/sessions/{id}` —
  ephemeral Bearer session create (returns `ssn_...` once, no-store) and
  revoke.
- Principals: `GET/POST /api/v1/principals`,
  `GET /api/v1/principals/{id}`, `POST .../disable|enable|password`.
- Service accounts/tokens: `GET/POST /api/v1/service-accounts`,
  `GET/DELETE /api/v1/service-accounts/{id}`, and
  `POST/GET .../tokens`, `DELETE .../tokens/{tokenId}`,
  `POST .../tokens/{tokenId}/rotate`.
- Access: `GET/PUT /api/v1/workspaces/{name}/access`,
  `GET/POST /api/v1/instance/access`, `DELETE /api/v1/instance/access/{id}`.

### Additive endpoints (design)

| Surface | Endpoint | Purpose / authorization |
| --- | --- | --- |
| OIDC browser | `GET /auth/login/{provider}`, `GET /auth/callback`, `POST /auth/logout` | Login initiation, code/PKCE callback with state/nonce validation, local session cookie issuance/clear + optional RP logout. Public login initiation/callback with strict provider/redirect validation; logout requires valid session/CSRF. Never put tokens in URLs. |
| OIDC config | `GET/POST /api/v1/auth/providers`, `GET/PUT/DELETE /api/v1/auth/providers/{id}` | List/create/inspect/update/delete non-secret provider config (secret ref only) and provisioning/group mapping; `instance-admin`. Changes audited. |
| OIDC login helper | `GET /api/v1/auth/csrf` | Returns per-session CSRF token for cookie sessions (`Cache-Control: no-store`); authenticated same-origin only. |
| Sessions | `GET /api/v1/auth/sessions` (optional self/admin list metadata), `POST /api/v1/auth/sessions/{id}/rotate`, `DELETE /api/v1/auth/sessions` (logout-all self), `DELETE /api/v1/principals/{id}/sessions` (admin revoke) | List/rotate/revoke without exposing token/hash values; own session or identity-admin. |
| Invites | `POST/GET /api/v1/invites`, `DELETE /api/v1/invites/{id}`, `POST /api/v1/invites/{id}/redeem` | Create/list/revoke invite metadata (plaintext secret returned once on create, never in list) and public rate-limited redemption; create revoke bounded by caller grants, target scope bounded. |
| Lifecycle | `POST /api/v1/principals/{id}/suspend`, `/restore`, `/delete`, `/identities` (list/unlink) | Suspend/re-enable/tombstone-delete principal and manage verified OIDC links; self or identity-admin/workspace owner within grants; last-admin/owner guards. |
| CLI auth | `sandman login [--provider]`, `sandman logout`, `sandman auth status` | Device/loopback OIDC login producing Bearer session (or token file/env); never literal token flags; context token refs continue (`authTokenEnv`/`authTokenFile`, `-auth-token`). |

Behavioral contracts:

- `whoami` reports `authMode`, principal kind/state summary, auth method,
  provider id (for OIDC), effective roles/scopes, and token id (for Bearer
  tokens) only to the authenticated caller; never secrets, hashes, raw ID
  tokens, or full group claims. No cross-principal enumeration for non-admins.
- Cookies are set/cleared only by `/auth/*` session endpoints; API JSON
  endpoints never set auth cookies implicitly. Session creation/rotation/
  invite create responses use `Cache-Control: no-store`; errors are uniform
  (`unauthorized`/`forbidden`/`not_found`) and never hint whether a wrong
  token is revoked vs expired vs unknown.
- UI: the embedded dashboard gains a same-origin login/redirect flow when
  OIDC providers exist, sends `X-Sandman-CSRF` on unsafe requests (fetching
  the token from the same-origin endpoint), renders whoami/logout, and never
  stores tokens in localStorage/sessionStorage or URLs. Static assets and
  login redirect paths are public; all `/api/v1` data remains authenticated
  and CSRF-protected for cookie sessions. Existing Basic-auth browser use
  remains supported; no CORS wildcard.
- CLI: `access whoami|list|grant|revoke`, `user`, `service-account`,
  `token`, and `session` remain additive; new lifecycle/invite/provider/auth
  verbs follow secret-free input conventions (env/file/stdin, no literal
  password/token flags), redact credential sources in summaries, and honor
  `-auth-token`/`-auth-token-file` and context endpoint selection. `sandman
  access whoami --json` stays schema-versioned; additive fields only.

## Migration and compatibility

### State and migrations

- Add an additive `identity-v2` migration family (or versioned successor in
  `internal/migrations`) that creates `identity/providers` and
  `identity/invites` directories and preserves existing `identity/principals`,
  `identity/tokens`, and `workspaces/access.json`. Existing principal/token
  records remain readable; lifecycle fields default from `status`, and
  unknown newer schema versions continue to be refused per
  [`migrations.md`](../operations/migrations.md#refusal-rules).
- Provider records contain non-secret configuration and secret references;
  provider client secrets stay in the existing write-only secret store and
  remain excluded from backups. Invite records contain hashes/expiry/target
  metadata (never plaintext); backup includes principal/token hashes,
  provider non-secret config, and invite metadata with the existing warning
  to rotate credentials if an archive is exposed. Session material, CSRF
  secrets, IdP tokens, and login transactions are in-memory only and never
  backed up. Reset wipes identity/access state as before and requires
  instance-admin/local bootstrap recovery; `stateinventory` and
  `state-ownership` documentation must be updated in the implementation
  bead (not in this docs-only ADR).
- Additive ownership metadata for secrets/connectors/contracts and managed
  binding source markers follows the existing migration additive rules;
  no raw hand-editing of state is supported. Restoring an older backup must
  pass migration version checks; rollback before any schema change uses a
  verified pre-upgrade backup plus the previous binary as documented.

### Mode compatibility

| Mode | Existing behavior | With this design |
| --- | --- | --- |
| `disabled` | Trusted-LAN all-access; anonymous actor | Unchanged. No OIDC login/provider enablement, no cookie auth, no isolation claim; health/startup clearly report disabled/untrusted. |
| `legacy-basic` | Single global Basic credential, compatibility `basic-operator` admin | Unchanged credentials/CLI/contexts. OIDC/provider endpoints remain unavailable until `rbac`; existing Basic works as before; optional provider staging does not enforce isolation. |
| `rbac` | Local operator/service principals, hashed tokens, scoped bindings, Bearer sessions, 401/403/404 on wired routes | Adds OIDC providers/login/cookie sessions, invites/lifecycle, CSRF, and full route enforcement. Existing local principals/tokens/bindings/Bearer sessions continue; compatibility `basic-operator` remains available until explicitly disabled after verified OIDC/break-glass admin path. |

Compatibility guarantees:

- Existing local operator password hashes, service token hashes/prefixes,
  `workspaces/access.json` schema/version, role names/permission semantics,
  audit field additions, `GET /api/v1/auth/whoami` and existing session
  endpoints remain valid; new errors/codes are additive and mapped by
  clients where needed.
- Existing `legacy-basic` installs are never forced to OIDC or locked out;
  enabling `rbac` still requires an active instance-admin or configured
  Basic compatibility credential (startup fail-closed). Disabling the
  compatibility principal requires a verified OIDC/break-glass path.
- Existing Basic-auth browser/CLI access remains accepted; cookie CSRF is
  required only for cookie sessions. Existing worker token, text protocol,
  replication peer routes, and backup/restore/reset behavior are unchanged;
  new provider/invite/lifecycle state defaults to absent and does not grant
  access.
- Older binaries encountering `identity-v2` state must refuse newer state
  rather than silently ignore providers/invites; downgrade requires restoring
  a verified pre-upgrade backup.

### Operator cutover

1. Take and verify a backup; record auth mode, Basic status, and existing
   identity/ownership state.
2. Upgrade to the migration release with auth mode unchanged; verify
   startup, doctor/check, backup/restore drill, and existing clients.
3. In `rbac` compatibility mode, create OIDC providers using secret-store
   references, verify discovery/JWKS/test login from a loopback/test IdP,
   create invites/local principals, and grant bounded roles. Keep
   `basic-operator`/break-glass as recovery.
4. Terminate TLS at the configured reverse proxy (or bind loopback for
   development), verify `Secure` cookie issuance and strict CSRF/Origin
   behavior; confirm plain-HTTP non-loopback cookie login is refused.
5. Cut over interactive users to OIDC with explicit group mappings;
   verify JIT/invite/suspend/delete/last-admin guards, session revocation,
   SSE revalidation, and route inventory/parity tests. Rotate automation to
   scoped service tokens; verify worker token separation.
6. Only then disable the legacy compatibility mapping and remove broad
   Basic credentials; record rollback (previous auth mode + verified backup)
   and rotate tokens/client secrets if an archive was exposed.

## Audit, redaction, and observability

- **Mutation audit** (`audit/mutations.jsonl`) keeps existing fields and
  additive actor/scope/decision fields; resolved actor comes only from the
  authenticated principal and server-side ownership, never caller-supplied
  body/query fields. Login/logout/session/provider/invite/lifecycle events
  that are mutations are recorded; denied attempts remain recorded outside
  auth as today, including 401s.
- **Security audit** (`audit/security.jsonl`, 0600) gains value-free events:
  `auth.login.succeeded`/`auth.login.failed`, `auth.logout`,
  `auth.csrf.denied`, `session.created`/`session.rotated`/`session.revoked`
  (already present for create/revoke), `invite.created`/`revoked`/`redeemed`,
  `principal.suspended`/`restored`/`deleted`, `identity.linked`/`unlinked`,
  `oidc.provider.changed`, `oidc.discovery.failed`, `oidc.jwks.failed`,
  `oidc.jit.created`, `access.group.reconciled`, plus token/binding events.
  Records carry timestamp, event, principal id, actor kind, auth method,
  provider id (not tokens), action, workspace/environment/project, decision,
  bounded reason, status, method, path (no query), and transport source IP.
  Email/display metadata and raw claims are not written to audit; subject
  mapping lives in identity state and is referenced by principal id.
- **Observability:** startup/whoami report effective auth mode and enabled
  provider ids (never secrets); metrics may count auth failures/decisions by
  mode/reason without principal/token labels (cardinality/leak safety);
  discovery/JWKS failures emit bounded logs/security records without
  response bodies or tokens. Audit write failures are logged and do not
  change request outcomes (current best-effort contract); high-severity
  lifecycle events (break-glass, deletion, provider disable) should also be
  visible in events/alerting.
- **Redaction extension:** all existing redaction utilities and logs/tests
  must cover `Cookie`, `Set-Cookie`, `X-Sandman-CSRF`, `Authorization:
  Bearer/Basic`, session/service/invite tokens and prefixes, CSRF tokens,
  OIDC authorization codes/state/nonce/PKCE/ID/access/refresh tokens, client
  secrets, passwords and password hashes, token hashes, `X-Sandman-Worker-Token`,
  and break-glass material. Existing tests already prove Basic/Bearer/
  service token/hash/secret/query redaction in audit; extend the vector list
  and response/error/log paths. Never return hashes, hashed token lookup
  values, or revoked-vs-expired distinctions in API/list/inspect/errors.
- **Events:** identity/access lifecycle event additions (if implemented)
  follow the event-bus schema/additive compatibility rules; event actor
  kind compatibility (`service` addition vs mapped `operator` + principal)
  remains the open decision from ADR 0015 and must be resolved before adding
  identity events. Event payloads continue redaction and scope filtering;
  cursors never become bearer capabilities.

## Threat model summary and mitigations

- **Session theft/replay (XSS, network capture):** `HttpOnly`/Secure/SameSite
  cookies, no token in URL/localStorage, short idle/absolute expiry, rotation,
  revocation, CSP/same-origin dashboard discipline; TLS reverse proxy required
  for non-loopback. Residual: XSS and on-path observer without TLS.
- **CSRF/login CSRF/session fixation:** per-session CSRF header + Origin/
  Sec-Fetch-Site on unsafe cookie methods, POST-only logout, state+nonce+PKCE
  login transactions, fresh session id on login; SameSite defense-in-depth.
- **IdP compromise/misconfiguration:** HTTPS discovery, exact issuer/
  audience/redirect validation, asymmetric algorithm allowlist, JWKS refresh
  limits, no implicit grants, invite-only default, explicit group mappings,
  short sessions, local break-glass. Residual: IdP is deployment trust
  anchor; its sessions/logout remain its responsibility.
- **Email/identity confusion/account takeover:** `(issuer, subject)` identity,
  no email auto-link/merge, explicit verified link, duplicate subject
  refusal, tombstoned subject not resurrected by JIT.
- **Group/JIT privilege escalation:** allowlisted exact mappings configured
  by admins, bounded by grantor, no default roles, managed-binding
  reconciliation, audit; stale IdP groups persist until next login (residual
  bounded by session lifetime).
- **Invite leakage/replay:** one-time hashed secret, short TTL, revocation,
  no roles unless explicit, rate limiting, no-store; leaked out-of-band
  invite remains redeemable until expiry (residual).
- **Credential leakage via errors/logs/backups:** hashes at rest, plaintext
  once, no-store, secret store excluded from backups, in-memory sessions,
  uniform errors, redaction tests, token rotation; backup exposure requires
  rotation (residual).
- **Stale authorization/streams:** per-request binding resolution, access
  state versioned/invalidated, revocation invalidates sessions/tokens, SSE
  revalidation/closing, provider/link disable revocation. Residual: an
  already-delivered event cannot be recalled.
- **Authorization gaps/front-end bypass:** single chokepoint, complete route
  inventory, REST/MCP/UI/SSE parity tests, worker-route separation. Current
  partial route wiring is a known blocker, not a claim.
- **Plaintext network/worker/trust gaps**: no daemon TLS, no per-worker identity,
  shared worker token, text protocol unauthenticated, Docker/root
  equivalence, privileged workers, shared disk/host; documented non-claims
  remain ([`security/sandman-threat-model.md`](../concepts/sandman-threat-model.md),
  [`feature-boundaries.md`](../architecture/feature-boundaries.md#current-trust-boundaries)).
- **DoS/brute force:** rate-limit login/invite redemption, bounded login
  transactions/provider caches/session maps, timing-safe comparisons/dummy
  password verification for unknown users, bounded request bodies/claims;
  residual: application-level rate limiting is not a substitute for network
  controls, and a local service user can exhaust memory within configured
  bounds.
- **Host root/audit tamper:** state/audit 0700/0600 and append-only are
  defense-in-depth only; host root can bypass and alter. Off-host shipping
  and immutable audit are open residual work.

## Explicit non-goals

- No implementation, schema change, endpoint, UI change, migration, or
  qualification change in this bead; this is an ADR.
- No daemon-native TLS termination, mTLS, certificate automation, HSTS
  implementation, or trusted reverse-proxy header authentication in v1; TLS
  is a deployment prerequisite for cookie sessions and non-loopback use.
- No SAML, LDAP/AD, SCIM provisioning, social login, MFA implementation
  (delegated to IdP), password-reset email service, or self-service account
  registration without invite/JIT policy.
- No back-channel/front-channel OIDC logout in v1; no persistence of IdP
  tokens; no refresh-token management; no API call to downstream services
  using IdP tokens.
- No durable sessions across daemon restart, distributed session store,
  multi-daemon SSO session replication, or cross-workspace/cross-daemon
  identity federation.
- No custom-role/ABAC/policy language, explicit deny rules, group nesting,
  or runtime approval/risk-gate workflow (separate M13 approvals design).
- No physical multi-tenant isolation, per-worker identity, worker mTLS,
  authenticated text protocol, worker `/service` auth, network namespace/
  container isolation redesign, or Docker-socket mediation.
- No cross-workspace pipeline/secret/event/promotion/adoption sharing;
  cross-workspace operations remain refused/instance-admin-audited per
  ADR 0015.
- No reading/returning secret values, token hashes, password hashes, or IdP
  tokens; no HTTP audit/security log export or retention redesign; no
  billing/quota-policy changes; no automatic hard-delete/PII purge.

## Open questions

1. **Durable sessions:** keep in-memory sessions only (restart logs everyone
   out, zero session state in backup) or add an opt-in durable session store
   with encrypted/expiring records? This ADR chooses in-memory v1; confirm
   browser UX tolerance for daemon restarts.
2. **Local browser login:** is OIDC the only browser interactive method
   (local accounts use Basic/Bearer/CLI) or should a local password browser
   form be added? If added, define login-CSRF/rate-limit/TLS contract.
3. **Group mapping reconciliation:** login-only vs periodic background sync
   vs IdP claims on every request; can group mappings grant workspace owner
   or instance roles, or should those remain manual only? Decide exact
   staleness bound and removal semantics.
4. **Invite targeting:** exact `(issuer, subject)` vs verified email/domain
   invite for first login; who may send invites and how are out-of-band
   invite secrets delivered/rotated?
5. **Back-channel logout:** need signed logout-token endpoint for immediate
   IdP-initiated revocation, or is local logout/expiry plus admin disable
   sufficient for v1?
6. **TLS/proxy topology:** is a trusted reverse proxy with explicit public
   URL/trusted peer the only supported deployment, or does daemon-native TLS
   belong before activation? How is `Secure` cookie detection and client IP
   trust configured?
7. **Deletion/PII retention:** how long are tombstones and audit principal
   references retained, and what is the hard-purge/right-to-erasure procedure
   that preserves audit integrity? Should deleted principal names/emails be
   scrubbed?
8. **Session policy defaults:** exact idle/absolute TTLs, rotation interval,
   max sessions per principal, and whether destructive operations require
   recent re-authentication/step-up.
9. **Provider state migration/versioning:** confirm `identity-v2` naming and
   whether invite/provider metadata belongs in backup by default or requires
   explicit restore handling; whether provider config changes require
   instance-auditor visibility.
10. **Event actor compatibility:** resolve ADR 0015's `service` vs mapped
    `operator` actor-kind decision before adding identity/access events.
11. **Route inventory/least privilege:** confirm default-deny policy for
    currently global/unowned resources and how legacy resources are assigned
    to `default/default` without granting broad access; define MCP/SSE/UI
    parity test ownership.
12. **Local password policy:** whether existing minimum length/PBKDF2
    parameters are sufficient for multi-user local accounts, password
    reuse/expiry policy, and whether local accounts may link OIDC without
    admin action.
13. **Audit success events:** whether successful sensitive reads (backup
    download, secret listing, event replay) should enter security audit, and
    whether audit failure for high-severity lifecycle events should fail
    closed.

## Implementation acceptance and test matrix

Before any implementation claims this design, at minimum:

- **Lifecycle:** create local/service/invite; redeem valid/expired/revoked/
  replayed invite; OIDC invite match and mismatch; suspend revokes sessions/
  tokens and blocks login; restore does not resurrect revoked tokens;
  tombstone delete removes/inerts bindings, preserves audit attribution,
  last-admin/last-owner guards return 409, deleted subject cannot JIT-resurrect.
- **OIDC:** local fake IdP discovery/JWKS; authorization code + PKCE happy
  path; bad/missing state/nonce/PKCE/issuer/audience/exp/nbf/signature/alg
  rejection; JWKS rotation/unknown kid/outage behavior; discovery failure
  fail-closed; provider disable revokes sessions; redirect URI/open-redirect
  rejection; claim mapping and group allowlist/reconciliation; JIT modes and
  grant bounds; RP-initiated vs local logout; no IdP token in state/backup/
  logs/audit/URL.
- **Sessions:** cookie attributes (`HttpOnly`, `Secure`, `SameSite`, path/
  prefix), TLS/proxy requirement, loopback exception; Bearer session create/
  rotate/revoke; idle/absolute expiry; rotation/fixation; logout-idempotency;
  password/suspend/delete/provider-unlink revocation; restart invalidation;
  conflicting scheme rejection; bounded map/pruning; SSE revocation
  revalidation.
- **CSRF:** cookie unsafe methods require CSRF header and same-origin;
  missing/wrong/cross-origin/`Origin: null` rejected; GET/HEAD no mutation;
  logout POST-only; Bearer exempt; cookie + invalid Bearer no fallback;
  promotion same-origin behavior preserved; CSRF failures audited without
  token leakage.
- **Tokens/service accounts:** service tokens cannot access worker join/exec/
  OIDC/login/keys; worker token cannot access operator API/session; token
  narrowing ∩ grants; expiry/revocation/disable immediate; rotation overlap
  and revoke; plaintext once/no-store; no hashes/plaintext in API/list/audit/
  backup; worker/system route separation.
- **Isolation:** route inventory classifies every route; every handler runs
  shared authz chokepoint; 401/403/404 behavior; cross-project requires all
  scopes; cross-workspace denial; list filtering; hidden-resource 404;
  ownership ambiguity fail-closed; secrets/events/contracts/connectors/
  promotion/backup/usage scope checks; REST/MCP/UI/SSE parity; global
  resources instance-admin; authorization re-evaluated after binding change.
- **Migration/compatibility:** identity-v2 migration idempotence/newer
  refusal; existing principals/tokens/access and legacy-basic/disabled modes
  unchanged; provider/invite metadata backup/restore/reset behavior; secret
  store still excluded; rollback via verified pre-upgrade backup.
- **Audit/redaction:** new login/session/invite/provider/lifecycle events in
  security audit; mutation actor/scope/decision attribution; redaction of
  cookies, CSRF, tokens, codes, IdP tokens, invites, passwords, hashes,
  worker tokens and Basic/Bearer headers in responses/errors/audit/events/
  reports; file modes 0700/0600; no query/body/headers in records.

## Bounded implementation status (sandman-5uu)

This tree implements a bounded, opt-in operational slice of this design.
It is additive and remains gated on explicit `rbac` mode plus
instance-admin provider/invite configuration; `disabled` and
`legacy-basic` behavior is unchanged and the OIDC/invite/provider
endpoints return `404` outside `rbac`.

Implemented in this slice:

- **Sessions:** in-memory server-side sessions with opaque `ssn_...`
  Bearer secrets and browser cookie secrets, 12h absolute and 30m idle
  expiry defaults (overridable for tests), throttled last-seen updates,
  bounded global/per-principal session maps, logout/logout-all/revoke,
  rotation (new secret, old invalidated, cookie + CSRF reissued), session
  listing metadata (never secrets/hashes), and immediate revocation on
  password rotation, suspend/restore-disabled, delete, link unlink, and
  provider disable/delete. Cookie sessions use `HttpOnly`, `SameSite=Lax`,
  `Path=/`, no `Domain`, `Secure` + `__Host-` over HTTPS/trusted proxy,
  and a loopback-only plain-HTTP development exception; non-loopback plain
  HTTP is refused with `session_cookie_requires_tls`. Sessions are never
  persisted, backed up, or audited.
- **CSRF/origin:** per-session CSRF token issued only to cookie sessions at
  `GET /api/v1/auth/csrf` (`Cache-Control: no-store`) and required in
  `X-Sandman-CSRF` on cookie-authenticated unsafe methods together with
  strict same-origin `Origin`/`Host` or `Sec-Fetch-Site: same-origin`.
  Missing/mismatched origins, `Origin: null`, cross-site fetches, and
  missing/wrong CSRF tokens return `403` and emit value-free
  `auth.csrf.denied` audit records. Bearer clients are exempt; conflicting
  credential schemes (cookie + Authorization/cookie names/worker header)
  are rejected without fallback; worker endpoints reject cookies.
- **OIDC:** non-secret provider configuration under
  `identity/providers/<id>.json` (instance-admin CRUD API/CLI, secret-store
  `clientSecretRef` only, strict validation including exact callback
  `/auth/callback`, `openid` scope, HTTPS/non-wildcard endpoints, and
  asymmetric `RS256`/`ES256` allowlist); authorization-code + PKCE S256
  login/callback with single-use state/nonce/login transaction, discovery
  caching with bounded TTL, JWKS caching with rate-limited unknown-`kid`
  refresh, exact issuer/audience/azp/exp/nbf/iat validation with bounded
  clock skew, explicit rejection of `alg: none`, symmetric algorithms,
  embedded JWK/JKU headers, and bad signatures; `invite-only` (default),
  `jit-domain`, `jit-group`, and `disabled` provisioning; explicit
  `(issuer, subject)` link records; `oidc.jit.created` and
  `access.group.reconciled` audit; group-managed bindings tagged
  `provider:<id>:group:<group>` are reconciled on login (manual bindings
  untouched) and removed on provider disable/delete; optional RP-initiated
  logout redirect after authoritative local revocation.
- **Invites/lifecycle:** one-time high-entropy `inv_...` invites stored
  only as SHA-256 hashes with 72h default / 7-day maximum TTL, single-use
  atomic local redemption, OIDC subject matching, public rate-limited
  redemption, generic `404` for invalid/expired/revoked/replayed invites,
  and no implicit roles. Principals add `lifecycleState`
  (`active`/`suspended`/`deleted` plus compatibility defaults),
  suspend/restore/tombstone-delete endpoints, self-suspension rejection,
  last-active-instance-admin and last-non-default-workspace-owner guards
  (`409`), binding removal on deletion, tombstoned OIDC links preventing
  silent JIT resurrection, explicit admin restore, and link
  list/unlink. Pending invites targeting a suspended/deleted principal are
  revoked.
- **Audit/redaction:** value-free `audit/security.jsonl` events for
  `auth.login.succeeded`/`failed`, `auth.logout`, `auth.csrf.denied`,
  `auth.csrf.issued`, `session.created`/`rotated`/`revoked`,
  `invite.created`/`revoked`/`redeemed`, `principal.suspended`/
  `restored`/`deleted`, `identity.linked`/`unlinked`,
  `oidc.provider.changed`, `oidc.discovery.failed`, `oidc.jwks.failed`,
  `oidc.jit.created`, and `access.group.reconciled`, carrying fixed
  reasons and provider id without cookies, CSRF values, codes, state/nonce,
  IdP tokens, client secrets, invite secrets, email, or display metadata.
  CLI/event redaction covers cookies, CSRF/worker headers, Bearer/Basic
  values, opaque `ssn_`/`smn_`/`inv_` credentials, IdP tokens, and client
  secrets.
- **State/migration:** additive `identity-v2` migration creates
  `identity/providers`, `identity/invites`, and `identity/links` (0700,
  files 0600) while preserving v1 principal/token/access records. Backup
  includes non-secret provider/invite/link metadata and hashes but never
  client secrets, session/CSRF material, or IdP tokens; reset wipes the
  identity root. `stateinventory` and `docs/operations/state-ownership.md` describe
  the extended root.
- **Surface:** HTTP API, `client` contracts/methods, CLI verbs (`session
  list|rotate|logout`, `user suspend|restore|delete|identities|unlink`,
  `invite create|list|revoke|redeem`, `provider
  create|update|list|show|enable|disable|delete`), and deterministic
  in-process fake-provider tests (no live network) cover session
  lifecycle, permissions, revocation, CSRF, OIDC mapping/fail-closed
  cases, lifecycle guards, and audit redaction.

Explicitly deferred / not implemented in this slice:

- Full route authorization inventory and REST/MCP/UI/SSE parity; many
  non-identity route families still authenticate without resource
  authorization (section "Current coverage and required gap closure").
- External IdP live/interoperability tests; only deterministic in-process
  loopback fake-provider tests are present. CLI OIDC device-authorization
  or loopback redirect login is not implemented (Bearer sessions remain
  the CLI path); only `RS256`/`ES256` are supported.
- Daemon-native TLS, certificate management, HSTS, trusted-proxy header
  authentication/configuration surface, and reverse-proxy deployment
  automation (the daemon has only an internal opt-in test/embedding flag
  for trusted TLS proxy detection; no CLI/env wiring is added).
- Embedded dashboard login redirect/whoami/logout UI, CSRF fetch wiring,
  and local browser password form; local browser login remains
  Basic/Bearer/CLI only.
- Back-channel/front-channel OIDC logout, IdP token refresh/management,
  durable sessions across restarts, distributed session stores,
  pre-shaped invite role grants bounded by the inviter, explicit
  re-link/login-linking flow after unlink (JIT cannot silently relink),
  periodic group sync, and SSE/stream session revalidation beyond normal
  per-request authentication.
- Physical multi-tenant isolation, per-worker identity/mTLS, worker
  `/service` auth, text-protocol authentication, and the remaining
  non-goals and residuals above; the activation gate in the Summary still
  applies before production OIDC/cookie/isolation claims.

## Decision record and owners

- **Decision:** design contract proposed; no implementation is performed or
  scheduled by this bead. ADR 0015's deferral/activation dependency remains
  operative until the threat-model trigger is recorded and the activation
  checklist is satisfied.
- **Evidence baseline:** repository worktree at `d2c7d33` plus checked-in
  implementation/tests/docs cited above. No new runtime behavior is claimed.
- **Activation owners:** security reviewer/owner + release owner +
  architecture owner, with data/pipeline owner input for workspace/project
  scopes and operations on-call for TLS/proxy/IdP deployment; approval roles
  follow [operations.md](../operations/operations.md#owners-and-approvals).
- **Re-evaluation:** update this ADR together with the threat model,
  ADR 0015/0013 implementation evidence, route inventory, state ownership/
  migrations, audit/events contracts, and qualification evidence when a
  trigger fires; do not treat a partial OIDC/session rollout as approval.
