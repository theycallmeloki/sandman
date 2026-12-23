# ADR 0015: Project-scoped identity, roles, and access policies

- Status: Proposed (design contract only; no runtime, schema, API, state, or
  qualification change in this record). The identity/RBAC deferral in
  [ADR 0013](0013-workspace-environments.md#6-rbac-boundary) and
  [expansion-priorities.md](../architecture/expansion-priorities.md#2-deferred-identity--project-scoped-access)
  remains active until a threat-model activation trigger is recorded.
  A bounded opt-in `rbac` implementation slice (local principals, service
  accounts, hashed tokens, scoped `workspaces/access.json` bindings, in-memory
  sessions, OIDC/invites/lifecycle via [ADR 0016](0016-multiuser-sessions-oidc.md),
  partial route authorization, and audit attribution) now exists; see
  [feature-boundaries.md](../architecture/feature-boundaries.md#identity-and-access). The full design,
  complete route inventory, TLS, and qualification remain deferred.
- Date: 2026-12-21
- Scope: Project-scoped identity, roles, and access policies prerequisite
  design.
- Related:
  [`0013-workspace-environments.md`](0013-workspace-environments.md),
  [`0012-event-bus.md`](0012-event-bus.md),
  [`0014-transfer-and-locality-decision.md`](0014-transfer-and-locality-decision.md),
  [`workspace-model.md`](../concepts/workspace-model.md),
  [`expansion-priorities.md`](../architecture/expansion-priorities.md),
  [`security/sandman-threat-model.md`](../concepts/sandman-threat-model.md),
  [`security/public-private-boundary.md`](../contributing/public-private-boundary.md),
  [`state-ownership.md`](../operations/state-ownership.md),
  [`migrations.md`](../operations/migrations.md),
  [`backup.md`](../operations/backup.md),
  [`events.md`](../reference/events.md),
  [`event-bus.schema.json`](../event-bus.schema.json),
  [`promotion.md`](../guides/promotion.md),
  [`quotas.md`](../operations/quotas.md),
  [`usage-reports.md`](../reference/usage-reports.md),
  [`project-definition.md`](../guides/project-definition.md),
  [`local-workflows.md`](../getting-started/local-workflows.md),
  [`quickstart.md`](../getting-started/quickstart.md),
  [`json-contracts.md`](../reference/json-contracts.md),
  [`workspace.schema.json`](../workspace.schema.json),
  [`qualification-matrix.md`](../contributing/qualification-matrix.md),
  [archived promotion/quality/recovery acceptance record](../audits/archive/fourth/acceptance.md),
  [`reference-document-intelligence.md`](../guides/reference-document-intelligence.md)

## Summary and decision

This ADR fixes the design for project-scoped identity, roles, and access
policies so the deferred prerequisite in
[expansion-priorities.md](../architecture/expansion-priorities.md#2-deferred-identity--project-scoped-access)
can be implemented coherently if a threat-model trigger fires. This document
remains the design contract for the full identity/RBAC boundary; it does not
change the seven deferral conditions or promote any qualification level. A
bounded opt-in `rbac` slice (local principals, service accounts, hashed
tokens, scoped `workspaces/access.json` bindings, in-memory sessions/OIDC,
partial route authorization, and actor-attributed audit) now exists and is
documented in
[feature-boundaries.md](../architecture/feature-boundaries.md#identity-and-access)
and [ADR 0016](0016-multiuser-sessions-oidc.md); full route coverage, TLS,
tenancy, and qualification remain deferred.

The decision is:

1. **Authentication is pluggable and explicit.** A daemon has an explicit
   auth mode: `disabled` (trusted-LAN compatibility), `legacy-basic` (the
   existing single global HTTP Basic Auth credential), and `rbac`
   (authenticated principals plus authorization). Interactive operators
   authenticate through external OIDC; automation uses scoped, hashed service
   account API tokens; the existing Basic credential maps to a built-in
   compatibility principal; a local break-glass path remains available. The
   shared worker token stays separate and is never a workspace principal.
2. **Authorization is deny-by-default when auth is configured.** Every
   authenticated resource request resolves the resource's owner from durable
   ownership state before checking a required permission. Missing or invalid
   credentials return 401 `unauthorized`; a visible workspace or scope where
   the principal lacks the required permission returns 403 `forbidden`;
   resources in a workspace the principal cannot view return 404 `not_found`.
3. **Scopes are instance > workspace > environment > project.** Workspace is
   the primary authorization boundary, as fixed by ADR 0013. Environment
   narrows grants; project is an optional narrower scope derived from existing
   deployment bindings and project attribution (no duplicate project
   ownership store). Project-scoped grants never authorize workspace- or
   instance-level actions.
4. **Roles are bounded and built in.** Workspace roles are `owner`, `admin`,
   `editor`, `operator`, `viewer`; instance roles are `instance-admin` and
   `instance-auditor`. Roles map to a server-side permission matrix. No
   custom-role language, explicit deny rules, or ABAC engine is in v1.
5. **Cross-workspace operations are denied in v1.** Promotion, event
   replay/subscriptions, secret resolution, contract/connector references,
   and resource adoption do not cross workspace boundaries without explicit
   grants on every involved scope; cross-workspace pipeline/secret/event
   references remain refused. Within one workspace, cross-project references
   require permission on each involved project scope.
6. **State and API changes are additive and lifecycle-managed.** Workspace
   role bindings live in `workspaces/access.json` (already named by ADR 0013);
   principals, tokens, and OIDC provider configuration live under a new
   authoritative `identity/` state root with no plaintext credentials.
   `workspaces/` and `identity/` are declared in `internal/stateinventory`,
   included in backups (hashes and metadata only, never plaintext tokens),
   wiped on reset, GC-protected, and versioned through `internal/migrations`.
7. **Audit attribution is additive and value-free.** Mutation audit records
   gain actor/principal, authn method, workspace/environment/project, and
   decision fields; an append-only security audit stream records
   authentication/authorization denials and credential lifecycle events.
   Bodies, headers, query strings, tokens, and secret values never enter
   audit or events.
8. **Trust boundaries stay explicit.** This work secures the daemon HTTP
   surface (API, MCP, dashboard) and its authorization model. It does not add
   TLS, authenticate the non-HTTP text protocol, add per-worker identity/mTLS,
   authenticate worker `/exec` beyond the existing shared token, isolate
   workers or Docker sockets, or provide physical multi-tenant isolation.
   Those remain prerequisites or non-goals as stated below.

**Activation gate.** Before implementation or production reliance on this
design, a threat-model trigger must be recorded and the activation checklist
in [security/sandman-threat-model.md](../concepts/sandman-threat-model.md#when-full-rbactenancy-becomes-required)
must be satisfied. Per [expansion-priorities.md](../architecture/expansion-priorities.md),
a partial auth rollout that creates false isolation is a failure mode, not a
success.

## Context and evidence

### Original single-principal baseline (before the bounded `rbac` slice)

The following records the design-time baseline; the bounded opt-in `rbac`
slice now adds `workspaces/access.json`, the `/access` API, 401/403/404
semantics on wired routes, scoped service/session tokens, and audit
attribution (with partial route coverage; see
[feature-boundaries.md](../architecture/feature-boundaries.md#identity-and-access)).
At design time the repository had a complete workspace/environment ownership
model but no per-principal authentication or authorization:

- The workspace model is an ownership, configuration, policy, quota, and
  health scope, not an access-control boundary
  ([workspace-model.md](../concepts/workspace-model.md#identity-rbac-and-multi-tenancy-boundary)).
- Exclusive ownership exists only for repositories, pipelines, and
  deployments under `<state>/workspaces/ownership.json`; resources without an
  explicit owner resolve to implicit `default/default`
  ([workspace-model.md](../concepts/workspace-model.md#ownership-model),
  [workspace-model.md](../concepts/workspace-model.md#apis-and-cli)).
- Deployment outcomes and workspace deployment bindings carry project,
  workspace, and environment names; pipelines carry `Pipeline.Project`
  ([project-definition.md](../guides/project-definition.md#workspace-and-environment-bindings),
  [`client/deployment.go`](../../client/deployment.go)).
- Workspace documents are strict, secret-free, and have no endpoint or auth
  fields; project `.sandman/workspace.yaml` bindings are secret-free and
  defer endpoint/auth configuration to `.sandman/contexts.yaml`
  ([workspace-model.md](../concepts/workspace-model.md#project-bindings-contexts-and-environment-selection),
  [workspace.schema.json](../workspace.schema.json)).

### Authentication and transport boundaries at design time

The bounded opt-in `rbac`/session/OIDC slice now implements explicit auth
modes (`disabled`, `legacy-basic`, `rbac`) as documented in
[authentication.md](../operations/authentication.md#authentication-modes-and-project-scoped-roles-optional);
the transport and worker boundary statements below remain current (no TLS,
no per-worker identity, shared optional worker token).

- `auth.go` implements one optional global HTTP Basic Auth credential pair.
  Auth is disabled by default; when enabled, a correct credential is the one
  trusted operator role. Credentials are compared in constant time; startup
  errors never print values.
- `api.go` applies `basicAuth` to the HTTP surface (JSON API, MCP, embedded
  dashboard) only when configured, wraps it with the shutdown gate, and
  places `auditHTTP` outside auth so rejected mutations (`401`) are still
  audited. The non-HTTP text protocol on the same port and worker `/exec` are
  outside HTTP Basic Auth (`auth.go`, [authentication](../operations/authentication.md#http-basic-auth-optional-default-off)).
- `workertoken.go` implements the optional shared worker bearer token
  (`SANDMAN_WORKER_TOKEN`) carried in `X-Sandman-Worker-Token` (with
  `Authorization: Bearer` fallback) for `POST /api/v1/hosts` and direct
  worker `POST /exec`. It is constant-time compared and never echoed, but is
  one shared fleet secret, not per-worker identity or RBAC
  ([security/sandman-threat-model.md](../concepts/sandman-threat-model.md#scope-and-trust-boundaries),
  [`workertoken.go`](../../workertoken.go)).
- The threat model records no TLS, trusted-LAN reliance, Docker socket
  root-equivalence, privileged `hostNetwork` workers, and the seven deferral
  conditions. Full RBAC/tenancy is required on any of its listed triggers
  ([security/sandman-threat-model.md](../concepts/sandman-threat-model.md#when-full-rbactenancy-becomes-required)).
- `auth-security-secrets` is qualified only at L3 with no independent security
  audit or adversarial qualification, and no clean-environment rotation drill
  ([qualification-matrix.md](../contributing/qualification-matrix.md)); this blocker must be
  closed before claiming the RBAC boundary.

### Audit, events, usage, promotion, and secrets contracts

- Mutation audit (`audit.go`) is append-only JSONL at
  `<state>/audit/mutations.jsonl` (0700 dir, 0600 file), best-effort, and
  records `timestamp`, `operation`, `method`, `path` (no query),
  `source_ip` (transport-level `RemoteAddr`, forwarding headers ignored),
  `status`, and `duration_ms`, plus actor/principal,
  workspace/environment/project, and decision attribution where
  authentication/identity is wired (the bounded slice records the legacy
  compatibility principal and wired operator principals; complete route
  coverage remains partial). It records mutating HTTP methods except
  read-only `POST /api/v1/promotions/plan` and `POST /api/v1/check/deep`
  (`api.go`). It has no read logging and no endpoint exposing the log.
- The durable event bus (`event-bus.schema.json`, [events.md](../reference/events.md)) has
  envelope fields `workspace` and `environment` and an optional `actor` with
  `kind` in `system|operator|worker|connector|schedule`, plus `id` and
  `principal`. Payloads are redacted before persistence against secret-store
  values and credential shapes; subscriptions filter by workspace/environment;
  HTTP/SSE routes inherit daemon auth and mutation audit; cursors are
  tamper-evident but are not authorization credentials ([events.md](../reference/events.md)).
- Usage/cost report rendering redacts configured daemon credentials and
  credential-shaped content, and never contains logs, datum payloads, or
  secret values ([usage-reports.md](../reference/usage-reports.md#redaction),
  [usage-attribution.md](../reference/usage-attribution.md)).
- Promotion overrides are a request-supplied `{actor, reason}` pair recorded
  in the promotion audit manifest and gated by destination environment
  `allowOverride`; the actor is caller-supplied text, not an authenticated
  principal ([promotion.md](../guides/promotion.md#exceptional-override-default-off)).
- Secrets are a global flat store (`<state>/secrets/<name>.json`) with
  `create/list/inspect/delete` APIs. Inspection returns only name, type, and
  creation time; values are never returned and are excluded from backups
  (`api.go`, [state-ownership.md](../operations/state-ownership.md#daemon-state-directory-state)).
  Connectors, notifications, event subscriptions, and pipelines reference
  secret names (`secretRef`); secret ownership remains a global flat store
  without complete per-workspace ownership metadata or authorization checks
  (the bounded `rbac` route authorization is partial)
  ([project-definition.md](../guides/project-definition.md#secrets),
  [security/sandman-threat-model.md](../concepts/sandman-threat-model.md#principal-risks)).
- Workspace `policies`, `quotas`, `retention`, `attribution`, and `health`
  are operational controls, not security boundaries
  ([workspace-model.md](../concepts/workspace-model.md#environment-scoped-feature-integration),
  [quotas.md](../operations/quotas.md#workspace-and-environment-scopes),
  [usage-reports.md](../reference/usage-reports.md#redaction)).
- Several resources are not yet workspace-owned: contracts/connectors and
  their secret bindings are global or follow-up scoping work
  ([dataset-contracts.md](../guides/dataset-contracts.md)); event subscriptions have
  optional workspace/environment filters but no ownership object; tags are
  global named references (`state-ownership.md`); notifications integrations
  are global. This ADR must define how each is authorized rather than leaving
  an implicit hole.
- The reference application excludes multi-tenant authz, and the expansion
  ranking explicitly selects only bounded capacity management while deferring
  identity/project-scoped access as the first prerequisite for approvals,
  replication, and federation
  ([reference-document-intelligence.md](../guides/reference-document-intelligence.md#11-non-goals-and-limits),
  [expansion-priorities.md](../architecture/expansion-priorities.md#2-deferred-identity--project-scoped-access)).

## Threat model and trust boundaries

### Assets

- Pipeline secret values, connector credentials, event-subscription webhook
  secrets, and OIDC client secrets.
- Repository contents, commits, branches, tags, pipelines, contracts,
  artifacts, jobs, logs, quality/assessment evidence, event history, and
  audit history.
- Fleet capacity and execution authority: worker join/registration, direct
  worker `/exec`, job scheduling, and the Docker socket.
- Backup archives and restore/reset/GC operations.
- Identity state: role bindings, token hashes, OIDC subject mappings, and
  break-glass metadata.

### Adversaries in scope

A mistaken operator; a compromised operator workstation or leaked service
token; a misconfigured integration or webhook; a reachable worker or
untrusted shared worker; a malicious transform in an authorized workspace; a
principal attempting horizontal movement between workspaces or projects; and
a caller reaching an endpoint outside the intended authorization path (MCP,
dashboard, event stream, usage report, service proxy, backup, or reset).
Determined external network attackers remain outside the current LAN
deferral, but the RBAC design must not assume the LAN is safe once a trigger
fires.

### Boundary table

| Boundary | What crosses it | Control in this design | Explicit residual |
| --- | --- | --- | --- |
| Operator/browser/CLI to daemon HTTP API, MCP, dashboard | Requests, credentials, job/repo data | Pluggable authn (`legacy-basic`, service token, OIDC session/bearer, break-glass) plus deny-by-default resource authorization | No TLS in the daemon; credentials and payloads are readable on-path unless a TLS-terminating proxy/LAN is trusted. A LAN/network attacker remains out of scope until TLS is deployed. |
| Daemon HTTP routes including MCP and dashboard | Same resource operations exposed through multiple front ends | One authorization chokepoint/ownership resolver shared by REST handlers and MCP tools; dashboard cookie CSRF + same-origin protection | A front end that bypasses the chokepoint is a defect; tests must cover REST/MCP parity. |
| Worker to `POST /api/v1/hosts` and daemon to worker `/exec` | Fleet join/heartbeat and arbitrary job execution | Existing shared `SANDMAN_WORKER_TOKEN`; worker endpoints remain separate from operator authn/authz; worker is not a workspace member | Shared bearer token is not per-worker identity; any holder can join/execute. Worker identity/mTLS is out of scope. |
| Non-HTTP text protocol on 4242 | Commands outside HTTP Basic Auth | None added by this design; remains peer-firewalled or disabled | Identity/RBAC does not protect the text protocol. It must be disabled or isolated before relying on RBAC. |
| Daemon to worker host, Docker socket, container transforms | Job payloads, mounted inputs/secrets, privileged execution | Existing job isolation and secret-mount permissions; workspace authorization controls who can create/run jobs and bind workspace secrets | A docker-socket holder or privileged worker is root/host-equivalent; a malicious transform or compromised worker can read data/secrets mounted into its jobs. No tenant isolation. |
| Operator to backup/reset/GC/worker-management endpoints | Full state archive, destructive reset, fleet membership | Instance-scoped permissions (`instance-admin` / explicit backup grant); backup remains secret-excluded; audit and break-glass controls | Backup contains all workspaces' non-secret state including identity hashes; any instance-admin can read all data. A local host root can bypass the daemon. |
| Daemon to OIDC provider | Discovery/JWKS/token exchange | HTTPS issuer validation, explicit issuer/audience/client allowlist, nonce/state/PKCE, short-lived local session, break-glass fallback | Compromise or misconfiguration of the IdP can authenticate identities; group mapping is explicit and off by default. No OIDC in plaintext. |
| Daemon to webhook/connector targets | Event payloads, secret-bearing webhook calls | Subscription management requires workspace/instance permissions; payload redaction; `secretRef` resolution at attempt time; cross-workspace subscription denied | A privileged admin can still target arbitrary reachable hosts (SSRF bounded by admin auth); plain `http://` webhooks send credentials in plaintext. Outbound policy is a separate control. |
| State files and backups | Authorship, ownership, token hashes, secret store | 0700/0600 state files; secret store excluded from backups; tokens hashed; audit append-only; workspace/ownership state included | Same-host root or daemon-user compromise can read state; backup exposure permits offline data disclosure (not token replay because only hashes are stored). |
| Daemon-local recovery CLI/filesystem | Break-glass issuance and state repair | Local filesystem/root-equivalent access is the trust anchor; locked, audited writes; one-time/short-lived credentials | Anyone with root access to the daemon host already controls the daemon and Docker socket; break-glass protects against IdP/credential lockout, not host compromise. |

### Non-claims and non-goals

- Workspace authorization is **not** multi-tenant physical isolation: same
  daemon process, same disk, same worker fleet, same Docker socket/root
  authority, same host logs, and shared network. Workspace/environment
  filtering in health/attribution/events becomes authorization enforcement
  only for API response visibility; it does not isolate bytes at rest or
  execution hosts.
- No TLS termination in the daemon, no mTLS, no per-worker identity, no
  authentication of the text protocol or worker `/exec` beyond the existing
  shared worker token, no forward-proxy trusted-header authentication in v1,
  no SCIM/group auto-provisioning by default, no cross-daemon federation or
  live multi-host replication, no worker direct read/peer transfer of shared
  storage, no custom policy/ABAC language, no secret-value read API, no
  quota/retention policy-semantics change, and no billing. Bounded opt-in
  slices exist for an in-memory federation prototype, selected one-way pull
  replication, a daemon-written filesystem mirror, and risk gates/durable
  approvals; none is full activation or a qualification claim
  ([feature-boundaries.md](../architecture/feature-boundaries.md)).
- Roles grant **permissions to call operations**; they do not make a
  workspace's data safe from an authorized editor who can define a pipeline
  that exfiltrates data it is permitted to read or from an operator who can
  inspect job inputs/outputs. Secret bindings and transform permissions are
  part of that residual trust.
- The existing seven deferral conditions remain the operative security
  boundary until the full design is activated and qualified. Do not treat
  this document or the bounded `rbac` slice as permission to expose the
  daemon or rely on workspaces as tenants.

## Authentication design

### Auth modes

The daemon configuration gains an explicit, effective auth mode. The
existing flags/env for HTTP Basic Auth remain supported; the mode is exposed
read-only in authenticated whoami/health output and startup logs (never
secrets).

| Mode | Behavior | Compatibility |
| --- | --- | --- |
| `disabled` | No authentication or authorization; every request is allowed with an implicit `anonymous` actor. Startup and health explicitly report untrusted/disabled auth. | Current trusted-LAN default; unchanged behavior. |
| `legacy-basic` | Existing single global HTTP Basic Auth credential is required on the HTTP surface. A correct credential maps to a built-in compatibility principal with `instance-admin` and `owner` on all workspaces, including `default`. No narrower role checks are enforced yet. | Current Basic Auth behavior; zero migration risk. |
| `rbac` | Explicit principal authentication (OIDC, service tokens, optional compatibility Basic) and deny-by-default authorization. Auth-disabled full access is not available in this mode. | Opt-in cutover after creating principals/bindings and preserving a recovery path; existing clients using Basic continue via the compatibility principal until disabled. |

Rules:

- `rbac` requires at least one enabled `instance-admin` principal (OIDC,
  service, or configured compatibility/break-glass) at startup; otherwise
  startup fails closed with an actionable message rather than serving
  unauthenticated or lockout state.
- Auth credentials are never stored in workspace definitions, workspace
  bindings, project files, audit records, event payloads, or logs.
- Authentication failures are uniform: 401 `unauthorized` with the existing
  JSON error envelope; the `WWW-Authenticate` challenge advertises the
  configured methods without leaking which part failed. Multiple conflicting
  credential schemes on one request are rejected rather than tried in an
  order that could downgrade to Basic.

### Existing daemon Basic Auth

- The existing optional credential (user plus password or password file/env)
  remains a single shared operator credential, constant-time compared.
- In `legacy-basic` and during an `rbac` compatibility window, it maps to a
  built-in principal (for example `basic-operator`) with `instance-admin`
  plus `owner` on every workspace. This preserves the ADR 0013 compatibility
  promise: upgrading or enabling RBAC does not lock operators out.
- Operators create named operator/service principals and narrower service
  tokens, grant them scoped roles, verify access, and then either disable the
  compatibility principal or switch fully to OIDC/break-glass and rotate the
  Basic credential. The compatibility mapping is never silently narrowed.
- The legacy credential remains plaintext in flags/env/file and should be
  rotated through the existing out-of-band mechanisms; it is not stored in
  identity state.

### External OIDC for interactive operators

OIDC is the preferred authentication method for human operators when a
trigger requires identity:

- **Provider configuration** is additive auth configuration: provider ID,
  issuer URL, client ID, optional client-secret reference (resolved from the
  secret store, never stored in provider config), redirect URI, scopes,
  claim mapping for display metadata, and optional explicit role/group
  mapping (off by default; see open questions). Issuer URLs must be HTTPS
  (loopback test providers may be explicitly allowed for tests).
- **Identity key** is the tuple `(issuer, subject)` from the validated ID
  token/claims. Email, display name, and groups are mutable attributes, not
  identity keys. No principal may be matched solely by email or a
  client-supplied username.
- **Flows:** authorization code with PKCE, state, and nonce for the embedded
  dashboard; CLI interactive login may use the device authorization grant or
  a loopback redirect flow if supported by the IdP. Implicit and password
  grants are not supported.
- **Token validation:** issuer and audience must match configured values;
  signature/JWKS, `exp`, `nbf` (bounded clock skew), `nonce`, and `state` are
  validated; tokens are never accepted from an untrusted issuer or unsigned.
  Discovery/JWKS failures fail closed for new logins; local break-glass
  remains available.
- **Local session:** the daemon exchanges a successful OIDC login for an
  opaque, short-lived, server-side session bound to the principal and
  invalidated on logout, disablement, password/role grant removal, daemon
  restart if sessions are in-memory, or epoch change. The session cookie is
  `HttpOnly`, `Secure` when TLS is terminated, and `SameSite=Lax`/`Strict`;
  state-changing dashboard requests require same-origin/CSRF protection. IdP
  refresh tokens and access/ID tokens are not persisted in state.
- **Provisioning:** a first successful login may create a disabled/unbound
  principal record (or bind to a pre-provisioned principal). It receives no
  roles automatically. Explicit role bindings in access state govern what the
  principal can do. Optional group-claim-to-role mapping is an explicit,
  audited configuration; it is not implicit in OIDC authentication.
- **Logout:** clears the local session; optional backend logout is additive.
  IdP-side revocation remains the IdP's responsibility.

### Service accounts and API tokens

Service accounts represent SDK, CI, integration, and automation principals.

- A service account is an instance-level principal of kind `service` with a
  display name, description, owner scope (instance or workspace), status, and
  creation/creator metadata. Workspace owners may manage service accounts
  owned by their workspace; only `instance-admin` may manage instance-level
  service accounts.
- A service account may hold role bindings exactly like an operator, but
  workspace/project/instance scoping applies normally. Management permission
  cannot exceed the manager's own effective grants: a workspace owner cannot
  create an instance-admin binding or grant a scope it does not control.
- Tokens are opaque, high-entropy random credentials (for example a public
  lookup prefix such as `smn_<tokenId>_<secret>`). Only a hash is stored; the
  plaintext is returned exactly once on creation/rotation over an
  authenticated channel, with `Cache-Control: no-store`, and is never logged,
  audited, backed up, or returned by list/inspect.
- A token record carries: token id, public lookup prefix, hash, principal id,
  label/description, created/expiry/revoked timestamps, last-used timestamp
  (best-effort), rotation lineage, and optional narrowing ceiling
  (scope/role/permission subset). Effective authorization is the intersection
  of the token ceiling and the principal's current role bindings, so revoking
  a binding or disabling the principal revokes token access immediately.
- Tokens may be time-bound; rotation creates a replacement token with an
  overlap window, and revocation is immediate. Token creation/revocation is
  audited without logging the plaintext or hash.
- CLI/client support is additive: contexts gain secret-free token references
  (`authTokenEnv`/`authTokenFile`), clients send `Authorization: Bearer`, and
  context summaries redact the token source. Literal token fields in context
  or workspace-binding files remain rejected. Existing
  `authUser`/`authPasswordEnv`/`authPasswordFile` Basic contexts continue to
  validate and work.
- Service tokens are not accepted on worker join/registration or worker
  `/exec`; the worker token is not accepted as an operator API credential.

### Worker and system identities

- The shared worker token continues to gate `POST /api/v1/hosts` and direct
  worker `/exec`. A worker is an infrastructure principal, not a workspace
  member and not subject to workspace RBAC; worker endpoints do not accept
  OIDC or service-account tokens. Per-worker identity/mTLS and authenticated
  `/exec` are out of scope for this ADR.
- Background daemon work (startup recovery, retention, GC, scheduled backups,
  event delivery, connectors/backfills, system triggers) acts as `system`
  with explicit subsystem identity in audit/events. System actions are not
  granted via user role bindings and cannot be minted through HTTP.
- The existing text protocol has no principal and is outside this design.

### Break-glass and bootstrap

- Local filesystem access to the daemon state directory (effectively root or
  the daemon service user) is the bootstrap trust anchor. A local CLI
  operation can install or reset the first `instance-admin`/break-glass
  credential when enabling `rbac`, recovering from IdP outage, or after a
  reset. It holds the workspace/identity state lock, writes only hashed token
  metadata, and records an audit entry; it never writes plaintext into state
  and never requires an already-authenticated API caller.
- The break-glass principal is separate from daily operator/service accounts,
  has only `instance-admin`, is time-bound and/or single-use, and cannot be
  granted workspace-only permissions. Every use emits a high-severity audit
  record and an identity event, and operators rotate/revoke it after use.
- The daemon refuses to remove the last active `instance-admin` or to leave a
  non-default workspace without at least one owner unless an explicit
  break-glass recovery is available. Disabling `legacy-basic` requires a
  verified OIDC or break-glass path first.

## Principals, roles, and permissions

### Principals

| Kind | Authentication source | Scope membership | Notes |
| --- | --- | --- | --- |
| `operator` | OIDC `(issuer, subject)`, legacy compatibility Basic, or break-glass | Normal role bindings; break-glass has instance scope only | Human/interactive principal; display metadata is not identity. |
| `service` | Hashed API tokens | Role bindings at instance/workspace/environment/project; token ceiling may narrow | Automation principal; owned by instance or a workspace. |
| `worker` | Shared `SANDMAN_WORKER_TOKEN` on worker endpoints only | Not a workspace member; no API data grants | Infrastructure trust boundary; not per-worker identity. |
| `system` | Daemon internal process | No user-issued bindings | Background reconcilers, schedulers, retention, delivery workers. |

Principal IDs are stable opaque identifiers; names are labels and may be
changed or reused only with audit. A principal can be disabled immediately;
disabling revokes its sessions and tokens without deleting historical audit
or event attribution.

### Roles and permission matrix

Built-in roles are fixed in v1. A role binding is an allow grant; there are no
explicit deny rules. Effective permission requires a binding at the resource's
owner scope or an enclosing scope, and for cross-scope operations a binding
covering every involved resource scope.

| Role | Scope | Representative permissions (server-enforced) |
| --- | --- | --- |
| `viewer` | Workspace/environment/project | Read metadata and content the scope owns: repos, commits/branches, pipelines, jobs/logs, artifacts, quality/assessments, contracts, connectors, backfills, health, usage/attribution, event reads within scope, workspace/environment views. No secret values (never returned), no mutations. |
| `operator` | Workspace/environment/project | `viewer` plus job run/stop/cancel/restart/delete and retry/requeue controls; pipeline start/stop/run; retry dead-letter deliveries; no definition, policy, quota, retention, secret, or RBAC changes. |
| `editor` | Workspace/environment/project | `operator` plus create/update/delete repo content and branches/commits/tags within owned scope, create/update pipelines, contracts, connectors, backfills, bindings, and promotion plan/apply. Cannot change workspace/environment policy, quotas, retention, RBAC, or ownership. |
| `admin` | Workspace/environment/project | `editor` plus non-RBAC policy/quota/retention configuration within scope, event subscription management/replay within scope, secret name list/create/delete (values remain write-only), promotion override where destination policy allows, and operational maintenance of owned resources. |
| `owner` | Workspace only (environment narrowing allowed for delegated roles) | `admin` plus workspace/environment declarations, ownership/adopt operations, workspace access bindings, and workspace delete rules. Cannot grant instance roles or disable instance recovery. |
| `instance-admin` | Instance | Full instance control: identity providers, instance/service principals, all workspace access administration, backup/restore/reset/GC, worker fleet management, daemon configuration, and all workspace permissions. Break-glass maps here. |
| `instance-auditor` | Instance | Read-only instance diagnostics, audit/security audit, event log, health/metrics, and workspace summaries; no mutation and no secret access. |

Important permission boundaries:

- Read-only secret operations expose names, type, and creation time only;
  values are write-only and never returned. Secret list/create/delete is an
  admin/owner operation for the owning workspace.
- Binding a secret in a pipeline, connector, or event subscription requires
  permission on the secret's scope as well as the referencing resource's
  scope (`secret.use` is not granted to project-scoped roles for a
  workspace-scoped secret). Cross-workspace secret references are refused at
  validation, execution, and delivery time. Legacy secrets are migrated to
  `default/default` ownership so existing legacy pipelines resolve unchanged.
- Environment-scoped grants may not perform workspace-level actions (workspace
  config, environment declarations, ownership adoption, workspace RBAC,
  workspace delete, or workspace-wide secret management). Project-scoped
  grants may not perform environment/workspace actions or invent deployment
  bindings that define new projects.
- `instance-admin` bypasses workspace checks for operations but is not exempt
  from audit, state checks, redaction, or existing invariants. Its actions are
  audited with the same fields as any other principal.
- Existing invariants remain unconditional: promotion preconditions and CAS,
  idempotency keys, secret redaction, worker token separation, quota
  admission limits, retention protections, audit append behavior, and
  environment `allowOverride` policy. An owner override is an audited,
  policy-bounded operation, not a blanket authorization bypass.

## Project scoping and cross-project boundaries

### Deriving project scope without a duplicate ownership store

The current model has no durable project resource in the workspace index:
projects are declared by `sandman.yaml`, applied through idempotent
deployments, and associated with workspaces/environments through deployment
bindings, deployment outcomes, and `Pipeline.Project`
([project-definition.md](../guides/project-definition.md#workspace-and-environment-bindings),
[`client/deployment.go`](../../client/deployment.go)). This ADR therefore makes
project an authorization scope derived from existing records:

- A project scope key is `(workspace, environment, project)` or
  `(workspace, project)` when a binding applies across environments where the
  project is bound. Project names are not globally unique; grants are always
  qualified by workspace and, when needed, environment.
- A resource's project association resolves from (in order): the workspace
  deployment binding (`deployments[].project` plus its explicit or defaulted
  `repos`/`pipelines`), the durable deployment outcome (`project`, `repos`,
  `ops`), and `Pipeline.Project` for pipelines and jobs derived from them.
  Ownership remains stored only in `workspaces/ownership.json`; no duplicate
  project ownership record is introduced.
- If project association is missing or ambiguous (for example a manually
  created pipeline with no deployment binding, or a shared repository), a
  project-scoped grant does not apply. The request requires an encompassing
  environment or workspace grant, or fails closed with 403/404. No
  authorization decision is inferred from names.
- Jobs inherit owner/project from their pipeline; commits, logs, artifacts,
  quality/assessment records, and backfills inherit from their pipeline or
  repository owner. A deployment outcome is authorized against its recorded
  workspace/environment/project, and an idempotency key is never a bearer
  capability: replay/discovery re-checks the stored outcome's scope.

### Scope resolution before authorization

Every API and MCP operation must resolve the target's owner before checking a
permission. The resolver is fail-closed: unknown resources return 404; known
resources whose owner cannot be resolved require `instance-admin` (or are
rejected) rather than being treated as globally readable.

| Resource family | Authoritative owner source | Notes |
| --- | --- | --- |
| Repositories, pipelines, deployments | `workspaces/ownership.json`, implicit `default/default` for legacy unowned resources | Existing ownership model. |
| Jobs, logs, artifacts, quality/assessments, commit/branch history | Derived from owning pipeline/repository | Jobs inherit pipeline owner; commit operations inherit repo owner. |
| Deployments/transactions | Deployment request/outcome and transaction journal | Verify requested workspace/environment exists and is authorized before mutation; re-check stored outcome on reads. |
| Event subscriptions and event reads | Subscription workspace/environment plus per-event envelope scope | Unscoped/global subscriptions are instance-admin only; reads filter events to authorized scopes; cursors do not expand scope. |
| Secrets | Additive secret ownership metadata (workspace, optionally environment/project) | Legacy secrets migrate to `default/default`; cross-workspace references denied. |
| Connectors | Additive ownership metadata (workspace/environment) or legacy `default/default` | Secret references and target repos must be within the same authorized scope. |
| Contracts | Selector-bound owner derivation when unique; additive ownership otherwise | Cross-workspace contract binding denied; ambiguous/global selector bindings require instance-admin until assigned. |
| Backfills | Owning pipeline and its frozen plan snapshot | Inherits pipeline scope. |
| Tags | Derived from referenced object owner(s) when unambiguous; else instance-scoped | Global/ambiguous tag mutation requires instance-admin. |
| Event log / audit / backup / reset / GC / workers / daemon config | Instance-scoped | Backup includes all workspaces; no workspace-scoped backup endpoint in v1. |
| Quotas / retention / health / usage | Workspace/environment configuration and derived resource ownership | Reports filter to authorized scopes; unattributed/global buckets require instance-admin. |

### Cross-project and cross-workspace rules

- Within one workspace, a cross-project operation (for example a pipeline in
  project A reading a repository or contract owned by project B, or a
  promotion touching a repo owned by another project) requires the principal
  to hold the required permission on project A and project B (or an
  encompassing environment/workspace grant on both). Otherwise it is denied
  at creation/update and no silent widening occurs.
- Across workspaces, v1 denies cross-workspace references for pipeline
  inputs, secret resolution, connectors, contracts, event subscriptions,
  replay, promotion, and ownership adoption. Operations that need resources
  from two workspaces require `instance-admin` and are audited, or are
  refused with 403/404; cross-workspace promotion/replication remains a
  separate deferred bet ([expansion-priorities.md](../architecture/expansion-priorities.md)).
- Workspace adoption (`POST /api/v1/workspaces/{name}/adopt`) requires
  ownership permission on both the source and destination resource scopes and
  the target workspace; it never moves data and remains audited. Crossing
  workspaces requires instance-admin (or is denied by default).
- Event reads with no workspace filter return only events in the caller's
  authorized scopes; events with empty workspace/environment (legacy/global
  system events) require instance scope or an explicit default-workspace
  grant. Subscription filters are validated as a subset of the creator's
  granted scopes; cross-workspace subscription filters/targets are refused.
- Lists (`GET /repos`, `/pipelines`, `/jobs`, `/workspaces`,
  `/events/subscriptions`, etc.) return only entries the caller may view.
  Explicit filters naming an unauthorized hidden workspace/resource return
  404 (avoid existence enumeration) or an empty page, consistently; visible
  scope with insufficient action returns 403.

### Workspace integration

- Workspace definitions remain auth-free and secret-free; access bindings
  are separate state under `workspaces/access.json`. Updating workspace
  declarations requires owner/instance-admin; creating an explicit workspace
  requires instance-level workspace-create permission (or instance-admin);
  deleting/`--detach` requires owner plus existing empty/detach rules.
- Environment declarations narrow grants and continue to drive promotion
  policies, quotas, retention, attribution, and health as operational
  controls. They are not bypassed by authorization, and authorization never
  weakens an environment policy.
- `.sandman/workspace.yaml` remains secret-free; contexts remain the single
  endpoint/auth source, with additive token-backed auth references. The
  workspace/environment sent by a deployment request is a target assertion,
  verified server-side against existence, bindings, and the caller's grants;
  it is never trusted as proof of authorization.
- `GET /api/v1/workspaces/{name}/environments/{environment}/health`,
  attribution/usage reports, and event filters include only resources visible
  to the caller; redaction and "unknown/unattributed" semantics are
  preserved.

## Durable state and API sketch

### State layout and lifecycle

This is a conceptual state sketch; implementation must add inventory entries,
migration descriptors, and tests as described in
[workspace-model.md](../concepts/workspace-model.md#workspace-and-environment-model),
[migrations.md](../operations/migrations.md), and
[state-ownership.md](../operations/state-ownership.md).

- `workspaces/access.json` (authoritative, included in `workspaces/` backup,
  wipe on reset, GC-protected): versioned role bindings for workspace,
  environment, and project scopes plus a separate instance-bindings list.
  Writes are atomic and use optimistic version/concurrency checks; no
  credentials or tokens are stored here. This fulfills ADR 0013's deferred
  `workspaces/access.json` name.
- `identity/` (new authoritative root, 0700 directory, 0600 files): declared
  in `internal/stateinventory` and a new migration family in
  `internal/migrations`:
  - `identity/principals/<id>.json`: principal kind, status, display
    metadata, OIDC `(issuer, subject)` mapping or compatibility marker, and
    timestamps. No passwords, session tokens, or IdP tokens.
  - `identity/tokens/<id>.json`: lookup prefix, hash, principal id, label,
    created/expiry/revoked timestamps, last-used timestamp, rotation lineage,
    optional scope/permission ceiling. Plaintext token is never stored.
  - `identity/providers/<id>.json`: non-secret OIDC provider configuration
    (issuer, client ID, redirect URI, scopes, claim metadata mapping, secret
    reference name). The client secret lives in `secrets/` by reference and is
    excluded from backups like all secret values.
  - `identity/bootstrap.json`: break-glass metadata (hashed recovery
    credential or reference, expiry, revoked/use metadata); no plaintext.
  - Sessions, authorization codes, and nonces are ephemeral (in-memory or
    explicitly rebuildable) and invalidated on restart/revocation; no
    long-lived session material in backups.
- Ownership extensions for resources that currently lack owner metadata
  (secrets, connectors, contracts where needed, and any new resource kinds)
  are additive to the ownership state and migrated to `default/default` (or
  flagged instance-scoped where truly global). The exact schema version is a
  migration concern; older unknown versions are refused per
  [migrations.md](../operations/migrations.md#refusal-rules).
- Lifecycle: `identity/` and `workspaces/access.json` are included in
  backups, wiped by reset, never GC-pruned, and restored atomically with
  migration-version checks. Token hashes are included so restored service
  accounts remain revocable/usable; plaintext token values are not in state
  or backup. Secret-store values (`secrets/`) and OIDC client secrets remain
  excluded and must be recreated/verified after restore, per
  [state-ownership.md](../operations/state-ownership.md#backup-and-restore).
- Reset wipes identity/access state along with other roots; because reset is
  destructive and may remove the caller's own grants, it requires
  `instance-admin` plus explicit confirmation, and post-reset recovery uses
  local bootstrap/break-glass. A backup restore preserves the restored access
  state; operators should rotate service tokens/OIDC client secrets if the
  backup archive was exposed.
- Backups containing identity state and all workspaces' data are
  `instance-admin`-only to download via `GET /api/v1/backup` (currently a
  Basic-Auth-gated GET and not covered by mutation audit). This design must
  audit backup download/use as a sensitive read or require an instance-admin
  permission and documented off-host custody.

Conceptual JSON shapes (illustrative; exact strict schema and validation
bounds are an implementation artifact):

```json
// workspaces/access.json
{
  "schemaVersion": 1,
  "bindings": [
    {
      "id": "bnd_...",
      "principalId": "prn_...",
      "role": "editor",
      "scope": {
        "workspace": "ml-platform",
        "environment": "dev",
        "project": "docs-extract"
      },
      "createdAt": "2026-12-21T00:00:00Z",
      "createdBy": "prn_admin",
      "expiresAt": "2027-03-31T00:00:00Z"
    }
  ],
  "instanceBindings": [
    {
      "id": "bnd_...",
      "principalId": "prn_admin",
      "role": "instance-admin",
      "createdAt": "2026-12-21T00:00:00Z",
      "createdBy": "bootstrap"
    }
  ]
}
```

```json
// identity/tokens/tok_....json (no plaintext)
{
  "schemaVersion": 1,
  "id": "tok_...",
  "prefix": "smn_...",
  "hash": "sha256:...",
  "principalId": "prn_...",
  "label": "ci-prod",
  "createdAt": "2026-12-21T00:00:00Z",
  "createdBy": "prn_admin",
  "expiresAt": "2027-03-31T00:00:00Z",
  "revokedAt": null,
  "lastUsedAt": null,
  "narrowing": {
    "bindings": [
      {
        "role": "viewer",
        "scope": {"workspace": "ml-platform", "environment": "prod"}
      }
    ]
  }
}
```

### API and CLI sketch (conceptual)

All new endpoints are additive. Existing endpoint paths and response fields
remain valid; authorization failures use the uniform JSON error envelope.
New/changed capabilities:

| Endpoint | Purpose | Authorization |
| --- | --- | --- |
| `GET /api/v1/auth/whoami` | Return effective principal id, kind, auth method, and granted role/scope summary (no credentials). | Any authenticated principal. |
| `GET /auth/login`, `GET /auth/callback`, `POST /auth/logout` | OIDC browser login/callback, session cookie issuance, logout. | Public login endpoints with state/nonce/PKCE and CSRF; never expose tokens in URLs after callback. |
| `GET /api/v1/principals`, `POST /api/v1/principals` | List/inspect/administer principals (operator invite/link or service account metadata; no secrets). | `instance-admin`; workspace owners may manage workspace-owned service accounts with scoped grants. |
| `GET /api/v1/workspaces/{name}/access`, `PUT /api/v1/workspaces/{name}/access` | Inspect/replace scoped role bindings (workspace/environment/project) with version checks; secrets/credentials never returned. | Owner of the workspace or `instance-admin`; owners cannot grant instance roles. |
| `GET/POST/DELETE /api/v1/instance/access` | Instance role bindings and access policy administration. | `instance-admin` only. |
| `POST /api/v1/service-accounts`, `GET /api/v1/service-accounts/{id}`, `DELETE /api/v1/service-accounts/{id}` | Manage service principals; plaintext token is not part of this resource. | Instance or workspace owner per ownership; no escalation beyond caller's grants. |
| `POST /api/v1/service-accounts/{id}/tokens`, `DELETE .../tokens/{tokenId}`, `POST .../tokens/{tokenId}/rotate` | Create/list/revoke/rotate service tokens. Creation/rotation returns plaintext once with `Cache-Control: no-store`; list/inspect redacts hashes and plaintext. | Service-account owner or `instance-admin`; token narrowing cannot exceed principal grants. |
| `GET /api/v1/auth/providers`, `PUT /api/v1/auth/providers/{id}` | Manage OIDC provider configuration (secret refs only). | `instance-admin` only; provider secrets live in the secret store. |
| `GET /api/v1/access/audit` or documented audit file export | Optional read of security audit/denial summary; mutation audit remains file-only unless explicitly designed. | `instance-admin` / `instance-auditor` per final audit contract. |

CLI counterparts are additive: `sandman access whoami|list|grant|revoke`,
`sandman service-account ...`/`sandman token create|list|revoke|rotate`, and
`sandman identity bootstrap` (local state-directory operation). Contexts gain
`authTokenEnv`/`authTokenFile` and summaries report an additive `authSource`
value without token material; literal token fields remain invalid.

### Error and response semantics

| Condition | HTTP status | Error code | Audit |
| --- | --- | --- | --- |
| Missing/invalid/expired/revoked credentials | 401 | `unauthorized` (existing) | Authentication failure audit record without credential/header material. |
| Authenticated, visible scope, missing permission | 403 | `forbidden` (new additive code; existing CLI mapping of 401/403 to `unauthorized` remains compatible) | Authorization denial audit record with principal/scope/action. |
| Resource in another workspace the caller cannot view, or unknown resource | 404 | `not_found` | Denial recorded without echoing whether the resource exists elsewhere. |
| Cross-workspace operation forbidden by v1 policy | 403 (or 404 when the other workspace is hidden) | `forbidden` / `not_found` | Denial audit record with policy reason code locally; response stays generic. |
| Optimistic access-state conflict | 409 | `access_version_conflict`/existing conflict envelope | Mutation audit record. |
| Attempt to remove last admin/owner | 409 | `last_admin_protected`/`last_owner_protected` | Mutation audit record. |

- Authorization runs before handler mutation and ideally before expensive
  body processing; rejected requests do not perform side effects. Existing
  idempotent replay behavior still re-authorizes the stored outcome.
- CSRF protection is mandatory for cookie-authenticated state changes
  (dashboard and OIDC sessions). Bearer-token clients are not cookie
  authenticated. Existing promotion same-origin/CSRF checks remain.
- No response, error, metric label, or event may contain a password, API
  token, session cookie, authorization code, IdP token, Basic Auth header, or
  secret value. Vector/logging tests must cover redaction of
  `Authorization`, `X-Sandman-Worker-Token`, `Cookie`, `Set-Cookie`, `Bearer`,
  `Basic`, and token-like patterns.

## Audit trail, events, and redaction

### Mutation audit

Extend the existing append-only `audit/mutations.jsonl` additively:

- Keep all existing stable fields (`timestamp`, `operation`, `method`,
  `path`, `source_ip`, `status`, `duration_ms`) and the existing record shape
  for unauthenticated/legacy cases.
- Add optional fields: `actor` (`kind`, `principalId`, authn `method`),
  `workspace`, `environment`, `project`, `decision` (`allow`/`deny`), and a
  bounded `reason` code for denials. Actor/scope fields are resolved from the
  authenticated principal and server ownership resolution, never from
  caller-supplied query/body fields.
- Preserve the value-free contract: no bodies, headers, query strings,
  cookies, credentials, token values/hashes, or secret values. `source_ip`
  remains transport-level and ignores forwarding headers; a trusted reverse
  proxy requires an explicit configuration design later.
- Existing behavior is retained: mutation-only recording, read-only POST
  exemptions, best-effort append, 401 mutations recorded outside auth, and no
  HTTP endpoint exposing the log. Security audit/denial records must not
  change successful mutation outcomes if the audit file is unwritable.

### Security audit stream

Read authorization failures and credential lifecycle events are not covered by
the mutation audit. Add an append-only, value-free security audit stream under
the existing `audit/` root (for example `audit/security.jsonl`, 0600) with:

- authentication failures (uniform, no supplied username/password/token),
  authorization denials for any method including GET/SSE, break-glass
  issuance/use/revocation, OIDC login/logout/provider changes, token
  creation/rotation/revocation, and access-binding changes;
- principal id, actor kind, authn method, resource scope, action, decision,
  bounded reason code, transport source IP, timestamp, and request method/path
  (no query/body/headers/secrets);
- bounded write failure handling and alerting. It is not an access log for
  every successful read in v1; whether sensitive successful reads (backup
  download, secret listing, audit export) are also recorded is an open
  question.

### Events

- Authenticated mutations and system transitions continue to emit durable
  events through the event bus. Event envelopes gain populated
  `workspace`/`environment` values when ownership is resolved (legacy
  `default/default` may retain the existing omission rule), and an `actor`
  with `kind`, `id`, and `principal` populated from the authenticated
  principal (or `system`/`worker` for background/worker actions). The
  request-supplied promotion override `actor` remains evidence in the
  promotion manifest; it must not replace authenticated actor attribution.
- Additive event types for identity/access lifecycle are proposed only when
  implemented: for example `identity.breakglass.used`,
  `identity.token.created`, `identity.token.revoked`, and
  `access.binding.changed`. Any registry addition must follow the event-bus
  additive rules and update schema/docs/fixtures together.
- Event actor compatibility is explicit: the current actor kind enum is
  `system|operator|worker|connector|schedule` and strict validators reject
  unknown kinds. Implementation must either add `service` additively with a
  compatibility plan for older readers, or map service principals to an
  existing kind with `actor.principal` carrying the typed principal id. This
  is recorded as an open compatibility decision, not silently assumed.
- Event reads/streaming/subscriptions filter by the caller's authorized
  workspace/environment/project scopes. Cursors remain tamper-evident and
  non-authorizing; a cursor minted under a visible scope cannot be used to
  read events outside the caller's grants. Replay reset and delivery retry
  require the corresponding scope permission and remain audited. Existing
  redaction of secret values and credential shapes applies to every new
  actor/identity field.

### Redaction

- Extend existing redaction utilities (event payloads, usage/cost reports,
  CLI JSON, error envelopes) to cover new credentials: service-token
  plaintext and prefixes in error contexts, `Authorization: Bearer ...`,
  Basic auth headers/encoded tokens, OIDC codes/ID/access/refresh tokens,
  session cookies, `X-Sandman-Worker-Token`, client secrets, and break-glass
  material.
- Never render token hashes through API/UI; they are internal state. Creation
  and rotation responses return plaintext once; subsequent reads show only
  metadata. List/error paths must not hint whether a wrong token is revoked vs
  expired vs unknown.
- Usage/attribution reports keep filtering/aggregation semantics unchanged;
  authorization filters rows by owner before aggregation, and redaction stays
  display-only without mutating stored documents
  ([usage-reports.md](../reference/usage-reports.md#redaction)).
- Audit/security logs are local files without an HTTP read endpoint in v1;
  operators must protect them with the same host controls as the secret store
  until an export/rotation design lands.

## Migration and compatibility

### Phased rollout (when activated)

1. **State and migration groundwork.** Add `identity/` and
   `workspaces/access.json` inventory/migration descriptors, additive
   ownership metadata, redaction/audit fields, and read-only state tests.
   Auth mode remains `disabled`/`legacy-basic`; no authorization enforcement
   changes. Run a backup and verify before upgrading per
   [migrations.md](../operations/migrations.md#upgrade-procedure).
2. **Opt-in `rbac` mode.** Implement authentication methods and the
   authorization chokepoint; migrate existing Workspaces to owner bindings
   for the compatibility principal and default/default resources. Existing
   Basic-install behavior remains full-access via the compatibility principal;
   auth-disabled installs remain unchanged and explicitly reported.
3. **Operator cutover.** Create OIDC providers, principals, service accounts,
   and scoped bindings; verify deny-by-default, 401/403/404, secret and event
   scope rules, MCP/REST parity, and backup/restore/reset. Then rotate away
   from the shared Basic credential and disable legacy Basic when the break-
   glass/OIDC path is verified.
4. **Qualification and hardening.** Close `auth-security-secrets` L4/L5 gaps
   with adversarial/redaction/rotation/break-glass evidence, update the threat
   model/runbooks/docs, and only then rely on the boundary for regulated or
   multi-team data. No qualification level is promoted by this design record.

### Compatibility guarantees

- **Auth-disabled mode:** unchanged trusted-LAN behavior; actor recorded as
  anonymous/local system. Do not describe an auth-disabled daemon as
  authorized or tenant-isolated.
- **Existing Basic Auth installs:** existing user/password flags, env, and
  password-file behavior remain valid. The credential maps to a built-in
  compatibility owner in `rbac` until explicitly disabled; there is no
  forced lockout or immediate credential rotation. Existing CLI/client Basic
  contexts remain accepted; token fields are additive and secret-free.
- **Workspace API/CLI:** existing workspace, ownership, environment, health,
  project bindings, and deployment APIs keep their schema version and fields.
  `GET/PUT /workspaces/{name}/access` is additive and returns no credentials.
  Workspace definitions remain strict and auth-free.
- **Worker and text protocol:** shared `SANDMAN_WORKER_TOKEN` behavior and
  unauthenticated text-protocol status are unchanged; this design does not
  silently strengthen or weaken them.
- **Audit/events:** field additions are additive; existing readers that ignore
  unknown JSON fields continue. Existing 401 `unauthorized` and CLI error
  mappings remain; new 403 `forbidden` code is additive and must be mapped
  compatibly in clients/CLI (the existing public CLI code `unauthorized` for
  HTTP 401/403 can remain until a schema-versioned client change).
- **Downgrade:** adding an `identity` migration family makes framework-aware
  older binaries refuse newer state as documented in
  [migrations.md](../operations/migrations.md#rollback-and-downgrade-constraints); restore a
  verified pre-upgrade backup for rollback. Access state in backups preserves
  ownership/RBAC across restore; secrets must be recreated separately.
- **Per-resource ownership gaps:** resources that are global today
  (notifications integrations, daemon quotas/retention, worker fleet, global
  tags) remain instance-scoped; legacy resources without owner metadata map
  to `default/default` or require explicit assignment, never silent global
  read access under `rbac`.

### Operator migration procedure (design-level)

1. Take and verify a backup; record current auth mode and whether Basic Auth
   is enabled.
2. Enable the new state migration release while leaving auth mode unchanged;
   verify startup, `sandman doctor`/`check`, backup/restore-drill, and
   workspace ownership/health output remain unchanged.
3. In `Legacy-basic` or compatibility mode, create named principals/service
   accounts and bindings for existing operators/automation; test them against
   staging/non-production resources.
4. Switch to `rbac` with the compatibility principal still enabled; verify
   that old clients still work and that a principal without a grant receives
   401/403/404 as applicable.
5. Rotate automation from the global Basic credential to scoped service
   tokens; configure OIDC for interactive users; create/verify a break-glass
   credential and drill it while the IdP is simulated unavailable.
6. Disable the compatibility Basic mapping only after verifying
   owner/admin coverage and recovery; record the cutover and rollback steps in
   the release ticket. Rollback before data/ownership changes is the previous
   auth mode plus a verified pre-upgrade backup; do not hand-edit state.

## Break-glass and rotation

- **Break-glass issuance:** local filesystem/state-directory authority (or an
  explicitly authorized local CLI running as the daemon/service user) issues a
  one-time, short-lived `instance-admin` recovery credential. Issuance is
  audited; the plaintext is displayed/stored only by the operator out of band
  and never persisted. A configured recovery credential file may be supported
  for IdP-outage operation, with 0600 permissions and explicit expiry/rotation.
- **Break-glass use:** every request is authenticated as a distinct principal,
  allowed only on the HTTP surface, and emits a high-severity audit record and
  event. Operators revoke it immediately after recovery and investigate the
  cause. It cannot be used to silently convert itself into a permanent
  OIDC/service account or to bypass audit.
- **Administrative lockout protection:** the daemon rejects removal/disablement
  of the last active `instance-admin`, refuses enabling `rbac` without a
  viable admin/recovery path, and keeps workspace last-owner protection (with
  break-glass recovery override).
- **Service token rotation:** create replacement token with optional overlap,
  deploy it, verify `lastUsedAt`/tests, revoke the old token; immediate
  revocation invalidates all sessions/SSE requests on their next
  authorization check. Token lifetimes, idle expiry, and maximum lifetime are
  configurable policy with conservative defaults; rotation and revocation are
  audited. Emergency revocation can disable a service account (all tokens)
  or all tokens for a compromised scope; prefer short-lived tokens for CI.
- **OIDC rotation:** client secrets are secret-store values referenced by
  provider config, rotated in the secret store and provider metadata; issuer
  or audience changes are validated against explicit config and require
  re-login. Losing the IdP does not remove local break-glass access.
- **Legacy Basic rotation:** rotate flags/env/password file and restart;
  existing `-auth-password-file`/`SANDMAN_AUTH_PASSWORD_FILE` remains the
  preferred operational path. Disable the compatibility mapping only after
  OIDC/service/break-glass login is verified.
- **Worker token:** remains a shared fleet secret; rotate it consistently on
  daemon and all workers. It is not part of workspace rotation and must not
  be used as a substitute for operator/service identity.

## Risks and mitigations

- **False isolation:** enabling partial RBAC while the text protocol, plaintext
  transport, shared workers, or global resources remain unprotected can mislead
  operators. Mitigation: explicit auth-mode reporting, documented trust
  boundaries/non-claims, fail-closed ownership gaps, and a qualification gate
  before production reliance.
- **Authorization bypass through front ends:** REST, MCP, dashboard, service
  proxy, SSE, and usage endpoints each need the same resolver/PDP path.
  Mitigation: one shared authorization chokepoint, REST/MCP parity tests, and
  route-inventory coverage (every registered route classified as public,
  authenticated-read, authenticated-write, or worker-only).
- **Project-scope ambiguity:** manually created or shared resources may not
  have a unique project; inferring from names would be unsafe. Mitigation:
  fail closed to environment/workspace grants or instance-admin; document
  ownership gaps and migrate legacy resources to default/default.
- **Ownership gaps and migration mistakes:** secrets, connectors, contracts,
  tags, subscriptions, and notifications currently lack uniform workspace
  metadata. Mitigation: additive ownership migration, explicit instance-scoped
  exceptions, backup/restore/reset tests, and no automatic grants beyond the
  compatibility principal.
- **Credential leakage or replay:** tokens/basic credentials can appear in
  errors, logs, or backups. Mitigation: hash at rest, return plaintext once,
  redaction tests, no request bodies/headers in audit/events, `no-store`
  responses, TLS prerequisite, immediate revocation, and rotation drills.
- **Unauthorized read paths:** existing audit only covers mutations, and usage
  health/events/services can leak cross-scope data if not filtered. Mitigation:
  collection filtering, ownership-aware aggregation, event/cursor scope
  binding, security audit for denials, and dedicated leakage tests.
- **Lockout during cutover:** disabling Basic or losing an IdP can block all
  operators. Mitigation: compatibility principal remains until explicit
  cutover, local break-glass/bootstrap, last-admin guard, and documented
  rollback with pre-upgrade backup.
- **OIDC/provider compromise or misconfiguration:** an attacker controlling
  the IdP can authenticate as a principal. Mitigation: HTTPS/issuer/audience
  validation, no implicit grants, explicit group mapping, break-glass, and
  short session lifetimes; IdP security is a deployment responsibility.
- **Privileged transforms/workers:** an authorized pipeline author or
  compromised worker can read bound secrets/data and exploit the Docker
  socket. Mitigation: scope secret use, avoid untrusted workers for sensitive
  workspaces, host-level isolation/firewall, and explicit non-claims. This is
  not solvable by RBAC alone.
- **Audit integrity and growth:** append-only best-effort logs can be altered
  by host root, lost on write failure, and grow without rotation. Mitigation:
  explicit best-effort/failure alerting, off-host log shipping, bounded
  security-decisions event volume, and a future retention/export design.
- **Performance/state contention:** per-request ownership resolution and token
  hash lookups on every request/stream must not become a bottleneck.
  Mitigation: in-memory indexes rebuilt from authoritative state, atomic
  versioned access state, throttled/best-effort `lastUsedAt` updates, and
  cached authorization decisions keyed by access-state version with immediate
  invalidation on change.
- **Client compatibility:** new `forbidden` code, actor fields, event kind
  additions, and context auth sources can break strict consumers. Mitigation:
  additive schema/version rules, dual mapping for CLI error code, compatibility
  fixtures, and explicit event actor-kind decision.
- **Implementation scope:** identity touches every route and resource family,
  not a single middleware. Mitigation: implement behind an explicit mode with
  migration/qualification slices; do not ship a partial enforcement default.

## Open questions

1. **Project scope source of truth:** should project become an explicit durable
   ownership/access object, or remain derived from deployment bindings,
   deployment outcomes, and `Pipeline.Project`? This ADR proposes derivation;
   edge cases (manually created pipelines, shared repos, project rename)
   need an explicit decision before implementation.
2. **Event actor kind:** add `service` to the v1 actor enum (additive schema
   change but strict older validators reject it) or map service principals to
   `operator` with a typed `actor.principal` field? Need rolling-upgrade and
   consumer compatibility decision.
3. **OIDC group/role mapping:** should IdP groups map to Sandman roles
   automatically (with explicit allowlisted claims), or must every role be
   granted through access bindings? JIT provisioning versus pre-provisioning;
   SCIM is out of scope.
4. **Local operator login:** is OIDC the only interactive method (plus legacy
   Basic/break-glass), or does v1 need a local password/hashed-user store for
   deployments without an IdP? Local password storage adds hashing/session/
   reset complexity.
5. **Forward-proxy identity:** should trusted reverse-proxy headers be
   supported in v1 with explicit trusted-peer configuration, or deferred until
   TLS/proxy deployment is qualified?
6. **Token hashing and backup:** plain SHA-256 of high-entropy random tokens
   versus keyed HMAC with a secret-store key; whether token hashes should be
   backed up (restore convenience) or excluded (force re-enrollment). This
   design proposes SHA-256 and backup inclusion of hashes.
7. **Token lifetime policy:** maximum lifetime, idle expiry, rotation
   cadence, and whether non-expiring tokens are permitted with warnings.
8. **Secret scope granularity:** workspace-only secret ownership versus
   environment/project narrowing; exact cross-scope `secret.use` rules for
   environment/project bindings.
9. **Owner delegation:** may a workspace owner grant `owner` to another
   principal, or only `admin` and below with instance-admin for owner
   changes? How to avoid owner lockout without over-concentrating power.
10. **Global resource exceptions:** which resources are permanently
    instance-scoped (notifications integrations, daemon quota/retention
    defaults, worker fleet, global tags, OIDC providers) versus gaining
    workspace ownership in a later schema?
11. **Read audit and retention:** should successful sensitive reads (backup
    download, secret listing, event replay, usage export) be logged in
    addition to denials? Should audit/security logs gain bounded rotation and
    an export endpoint, and should break-glass/token revocations fail closed on
    audit write failure?
12. **TLS and deployment topology:** is daemon-side TLS in scope before RBAC
    rollout, or is HTTPS termination by a required trusted reverse proxy the
    only supported deployment? How is proxy trust configured/validated?
13. **Reason visibility:** should 403 responses carry a machine-readable
    permission/reason code, or stay generic with details only in audit?
14. **List filtering semantics:** filter lists to authorized entries versus
    reject unauthorized explicit filters; confirm 404-versus-403 behavior for
    cross-workspace and cross-project operations with clients.

## Acceptance and test matrix (design sketch)

Implementation acceptance must include, at minimum:

- Auth modes: `disabled` compatibility, `legacy-basic` compatibility owner,
  `rbac` startup with/without admin (fail closed), 401 `unauthorized`,
  403 `forbidden`, 404 hidden-workspace behavior, error-envelope unchanged,
  no credential leakage in responses/errors/logs.
- Authn: Basic constant-time compatibility, OIDC state/nonce/PKCE/issuer/
  audience/expiry/JWKS/tamper rejection, session logout/disable/revocation,
  service token hash lookup/expiry/revocation/narrowing, break-glass
  issue/use/rotate/expire, conflicting credential schemes rejected, worker
  token not accepted as operator auth and vice versa.
- Authorization: deny-by-default; owner resolver before handler; workspace/
  environment/project scope narrowing; project-scope derived ownership and
  fail-closed ambiguity; cross-project and cross-workspace denial for data,
  promotion, secrets, events, contracts, connectors, backfills, usage, and
  adoption; list filtering; idempotent deployment replay authorization;
  worker-only route separation; REST/MCP/dashboard parity; route inventory.
- Secrets/events/audit: secret ownership migration/default mapping, cross-
  workspace secret reference denial, write-only values, event scope filtering/
  cursor non-escalation/subscription subset validation, promotion override
  attribution, audit actor/scope/denial fields, redaction of tokens/cookies/
  auth headers in audit/events/errors/reports, security audit append behavior.
- Lifecycle: `identity/` and `access.json` backup/restore/reset/migration
  family, newer-version refusal, hashed token preservation without plaintext,
  secret-store exclusion warning/restore, ownership migration to
  `default/default`, rollback via verified pre-upgrade backup.
- Concurrency and safety: last-admin/last-owner guards, optimistic access
  version conflicts, revocation invalidating cached decisions/sessions/streams,
  atomic ownership/access updates, no secret or token material in state
  listings/metrics, no credential values in backups.

## Decision record and owner roles

- **Decision:** the full design contract remains proposed; a bounded opt-in
  `rbac` implementation slice is recorded in
  [feature-boundaries.md](../architecture/feature-boundaries.md#identity-and-access).
  Full activation remains the first deferred prerequisite per
  [expansion-priorities.md](../architecture/expansion-priorities.md), with
  complete route authorization, TLS, live IdP qualification, and tenancy
  still deferred.
- **Owners for activation:** security reviewer/owner + `release owner` +
  architecture owner, with `data owner`/`pipeline owner` input for workspace
  and project policy boundaries; approval roles follow
  [operations.md](../operations/operations.md#owners-and-approvals).
- **Re-evaluation rule:** revisit this design only when a threat-model trigger
  is recorded or an activation requirement changes. Update the threat model,
  ADR 0013 implementation matrix/qualification evidence, state ownership,
  migrations, audit/events contracts, and this ADR together; do not treat a
  partial rollout or absence of a new decision as approval.
