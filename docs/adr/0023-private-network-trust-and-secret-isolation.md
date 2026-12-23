# ADR 0023: Private-network trust boundary, optional authentication, and secret isolation

- Status: Accepted
- Date: 2026-12-22
- Scope: Network trust model, HTTP and worker authentication, authorization
  limits, secret handling, backup exclusion, and the boundary between
  control-plane-managed effects and user-transform execution.
- Related: [authentication and trust boundary](../operations/authentication.md),
  [threat model](../concepts/sandman-threat-model.md),
  [public/private boundary](../contributing/public-private-boundary.md),
  [backup](../operations/backup.md), [state ownership](../operations/state-ownership.md),
  [compatibility](../reference/compatibility.md),
  [`0013-workspace-environments.md`](0013-workspace-environments.md),
  [workspace model](../concepts/workspace-model.md),
  [reproduce and replay](../guides/reproduce-replay.md).

## Context

Sandman is designed for one producing team on a private network. The daemon
owns the Docker socket and places privileged containers on workers; a worker
also executes containers and may have a Docker socket or privileged
container runtime. Reaching the daemon API, the line-oriented job protocol, or
a worker execution endpoint is therefore close to having privileged host
execution. There is no daemon-native TLS, no per-worker identity or mTLS, and
no physical tenant boundary.

At the same time, the product handles secrets, backups, job inputs, outputs,
and diagnostic surfaces, and operators may expose optional HTTP or replication
interfaces. Security decisions must make the trust boundary explicit, keep
secret material out of persisted evidence and backups, and avoid a partial
authorization layer being mistaken for complete isolation.

## Decision

### 1. Trust boundary is a single-team private network

- The default deployment is one team on a private LAN or controlled private
  network. Ports for the control plane, worker execution, and text protocol
  are kept off the public internet and off untrusted networks.
- Nothing in this repository installs host firewall or CNI rules; operator
  firewall/ingress configuration is required and verified outside the daemon.
  The threat model's deferral conditions (reachability, ingress, credentials,
  secret mounts/backups, agent egress, audit trail, single-team scope) are the
  gate for treating the LAN as the security boundary.
- If a condition fails—for example a second team writes data, ingress exposes
  the API beyond the controlled network, or workers are untrusted—the
  single-team deferral is no longer valid. Complete the full identity,
  route-authorization, transport-security, and tenancy work before continuing
  with production data.
- Workspaces and environments are ownership and policy scopes on one control
  plane, not physical tenant isolation. The bounded optional RBAC slice is
  not complete route authorization or tenant isolation.

### 2. Authentication is explicit and layered

- `disabled` is the trusted-LAN default with no authorization.
- `legacy-basic` gates the HTTP surface (JSON API, MCP transport, and embedded
  dashboard/UI) with one global Basic credential mapped to a compatibility
  administrator principal. Basic credential configuration is all-or-nothing,
  compared in constant time, and never logged or echoed in errors.
- `rbac` enables deny-by-default authorization over local principals, service
  accounts, hashed service/session tokens, scoped role bindings, bounded local
  and OIDC browser sessions, invitations/lifecycle, and value-free security
  audit where those routes are wired. Missing/invalid credentials return 401,
  visible-scope permission denial returns 403, and resources outside a
  caller's visible workspace return 404. Conflicting credential schemes are
  rejected rather than retried in fallback order. Unwired route families
  remain an explicit gap and must not be represented as complete RBAC.
- The line-oriented job protocol on the same port is outside all HTTP auth
  modes. HTTP auth is not a substitute for transport security: without
  externally terminated TLS, an on-path observer can read credentials and
  payloads.
- Worker registration uses the authenticated HTTP API. A shared
  `SANDMAN_WORKER_TOKEN` optionally gate worker registration and direct
  `/exec`; the header is additive for compatibility and token enforcement is
  off when no token is configured. Operator bearer/session tokens are not
  accepted on worker join/registration routes; the shared token is not
  per-worker identity, is not TLS, and is not used as a federation trust
  basis.

### 3. Secrets are isolated from evidence and backups

- Secrets live in the separate secret store, never inside project definitions
  or commit data. Secret files and directories use restrictive modes
  (`0600`/`0700`), and the daemon does not inherit secret-bearing environment
  into transforms; transform environments use an explicit allowlist and
  declared secret bindings.
- Passwords, bearer tokens, invite values, session secrets, and OIDC client
  secrets are never persisted in plaintext: local principals store salted
  hashes, service/session/invite tokens store hashes and return plaintext only
  once on creation/rotation, OIDC provider secrets are secret-store references,
  and local sessions are in-memory. Disabling a principal or revoking,
  rotating, or expiring a credential takes effect immediately.
- Backups exclude `secrets/` and job secret directories. Backup responses and
  archives must not stream secret values to an unauthenticated or off-host
  caller; secret material is excluded from logs, job manifests, execution
  plans, promotion records, mutation/security audit, diagnostics, and API
  inspection surfaces. Secret names may appear as redacted references; values
  do not.
- Public/private review applies to active docs and the engineering archive
  alike: never commit credentials, private keys, private endpoints, personal
  data, or business data.

### 4. Managed effects versus transform execution

Sandman isolates only the effects it owns: managed output branches, delivery
state, egress records, statistics, cache/dedup, pipeline state and health, and
the audit trail. Container isolation and process limits apply to transforms,
but a transform runs with the privileges granted to its container and is not
a security boundary against the host, the Docker socket, the worker runtime,
or external services it can reach. Sandman cannot sandbox, intercept, or
observe user-transform writes to external systems; operators must review
transform safety and idempotence before relying on replay, backfill, or
deadline behavior for side-effecting transforms.

## Consequences

- Security claims are scoped to a private single-team deployment with explicit
  optional authentication; the product does not claim zero-trust, mTLS, full
  RBAC, or multi-tenant isolation.
- A leaked bearer token or credential is a privileged control-plane capability
  within its scope; rotation/revocation is the containment path, and local
  sessions disappear on restart.
- Secret values do not enter backups, manifests, diagnostics, or logs, so
  recovery of a secret value requires out-of-band re-provisioning of the
  secret store.
- Operators remain responsible for host/CNI firewall rules, ingress CIDRs,
  TLS termination where used, and review of transform external writes.
- Audit is best-effort and value-free; host root can read or alter state and
  audit files, so it is detection support, not an immutable ledger.

## Alternatives considered

- **Treat the private LAN as a complete security boundary forever.** Rejected
  because the deferral has explicit conditions; a second team, external
  ingress, untrusted workers, or production data outside the conditions
  requires full identity and tenancy work.
- **Require mTLS and per-worker identity before any operation.** Not chosen
  for the current single-team deployment; the trusted-LAN model with optional
  HTTP auth and shared worker token is documented with its residual risk.
- **Claim partial RBAC route coverage is full authorization.** Rejected
  because unwired routes remain reachable; the partial implementation must report its
  gaps explicitly.
- **Include secrets in backups or job manifests for convenience.** Rejected
  because backups are copied off-host and manifests/diagnostics are broadly
  readable; secret values are re-provisioned out of band.
- **Sandbox or intercept transform external writes in Sandman.** Rejected
  because transforms can reach arbitrary external systems; the limitation is
  part of the execution contract rather than hidden behind a partial sandbox.

## Related contracts

- [Authentication and trust boundary](../operations/authentication.md):
  configuration modes, credential handling, sessions, OIDC, and route
  authorization status.
- [Threat model](../concepts/sandman-threat-model.md): assets, adversaries,
  mitigations, non-claims, and deferral conditions.
- [Public/private boundary](../contributing/public-private-boundary.md): release
  and repository content policy.
- [Backup](../operations/backup.md) and [state ownership](../operations/state-ownership.md): backup
  inclusion/exclusion, secret roots, and restore ownership.
- [Compatibility](../reference/compatibility.md): worker token and mixed-version auth
  behavior.
