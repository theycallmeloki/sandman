# Feature boundaries: identity, security, replication, federation, and capacity

Status: Stable — current implemented-versus-deferred boundary record for
identity, security, replication, federation, and capacity. Date: 2026-12-22.

This document records the **supported behavior, enforcement boundaries, and
remaining limits** for identity, security, replication, federation, and
capacity. Implemented surfaces described here are opt-in or bounded unless
stated otherwise; per-feature maturity, supported environments, and
compatibility claims are authoritative in the
[capability support matrix](../reference/capability-support-matrix.md), and
qualification levels are authoritative in the
[qualification matrix](../contributing/qualification-matrix.md#summary).

Design rationale remains in the [threat model](../concepts/sandman-threat-model.md),
the [expansion priorities](#expansion-priorities), and the
referenced ADRs. Proposal intake and review follow the
[product proposal guardrails](../contributing/product-guardrails.md).

Related: [threat model](../concepts/sandman-threat-model.md),
[public/private boundary policy](../contributing/public-private-boundary.md),
[workspace-model.md](../concepts/workspace-model.md),
[architecture-runjob.md](architecture-runjob.md),
[correctness-invariants.md](correctness-invariants.md),
[ADR 0013](../adr/0013-workspace-environments.md#6-rbac-boundary),
[ADR 0014](../adr/0014-transfer-and-locality-decision.md#decision-gate-summary),
[adr/0015-project-scoped-identity-and-access.md](../adr/0015-project-scoped-identity-and-access.md),
[adr/0016-multiuser-sessions-oidc.md](../adr/0016-multiuser-sessions-oidc.md),
[deployment-approvals-and-risk-gates.md](deployment-approvals-and-risk-gates.md),
[shared-object-storage-and-transfer.md](shared-object-storage-and-transfer.md),
[shared-object-storage.md](../operations/shared-object-storage.md),
[dataset-replication-and-trust.md](dataset-replication-and-trust.md),
[dataset-replication.md](../guides/dataset-replication.md),
[federated-execution-and-remote-trust.md](federated-execution-and-remote-trust.md),
[federated-execution-prototype.md](federated-execution-prototype.md),
[capacity-management-and-scheduling.md](capacity-management-and-scheduling.md),
[capacity-planning.md](../operations/capacity-planning.md),
[worker-placement.md](../operations/worker-placement.md),
[state-ownership.md](../operations/state-ownership.md),
[authentication modes](../operations/authentication.md#authentication-modes-and-project-scoped-roles-optional),
[qualification-matrix.md](../contributing/qualification-matrix.md#summary),
[qualification-evidence.md](../contributing/qualification-evidence.md#explicit-limitations).

## At a glance

| Area | Implemented today (bounded/opt-in unless noted) | Deferred / design-only |
| --- | --- | --- |
| Identity and access | Auth modes `disabled` (trusted-LAN default), `legacy-basic` (one global Basic credential mapped to a compatibility operator principal), and opt-in `rbac` (durable local operator principals with salted PBKDF2 hashes, service accounts, hashed `smn_...` service tokens, scoped role bindings in `workspaces/access.json`, `identity/` state root, built-in workspace/instance roles, 401/403/404 semantics, mutation/security audit attribution); in-memory local Bearer and OIDC browser cookie sessions with CSRF/origin checks; non-secret OIDC provider config with authorization-code+PKCE (RS256/ES256), invite/JIT provisioning, invitations, suspend/restore/tombstone-delete, OIDC identity links, and value-free `audit/security.jsonl`. | Complete route authorization inventory and REST/MCP/dashboard/SSE parity; permission enforcement on every non-identity route family; live external-IdP tests; CLI OIDC device/loopback login; daemon-native TLS/trusted-proxy header auth/HSTS; dashboard login/CSRF/password UI; durable or distributed sessions; back-channel/front-channel logout; periodic group sync; SSE revalidation beyond per-request auth; per-worker identity/mTLS; physical multi-tenancy. |
| Approvals and risk gates | Same-repository branch-CAS promotion/rollback with validation policy, quality/quarantine gates, expected-head/plan pins, idempotency, immutable audit manifest, bounded audited override, and rollback evidence checks; deterministic fail-closed risk gates over frozen plan evidence (`block`/`require-stage`/`advisory`); durable multi-stage approval requests/decisions/consumption under `approvals/` (schema v1), policy under destination `policies.promotion`, API/CLI, approval events, atomic promotion consumption, and `approvals_require_identity` when no actor is present. | Wiring RBAC session/token principals into approval actor resolution (current production actor path is the legacy Basic compatibility principal, which cannot satisfy distinct requester/approver stages); complete route/service permission enforcement; break-glass and other open design questions; external security qualification; cross-repository, cross-environment, or cross-daemon approvals. Full production approval/isolation claims remain deferred. |
| Shared object storage | Authoritative local CAS, verified control-plane streaming, optional verified worker cache (disabled by default, 1 GiB default cap), locality scheduling v1 and opt-in v2/v3 (modeled transfer cost, `control_plane_stream` fallback, `worker_direct_read_unsupported`); source-only object-store connectors; opt-in **filesystem** shared mirror backend (`objectstore/` config + resumable migration journal, metadata family v1, bounded migrate/verify/rollback via API/CLI, verified atomic no-clobber publish, read-only backend view, test-only bounded memory backend); local CAS remains sole authority. | Worker direct read path; worker-to-worker digest reads/peer listener; capability-negotiated shared read transports; live cloud/S3/GCS/Azure mirror drivers; shared-store mirror or peer transport credentials; mirror as authority/backup; all [ADR 0014](../adr/0014-transfer-and-locality-decision.md#decision-gate-summary) decision gates for a shared read path. |
| Cross-installation replication | Single control plane; same-repository promotion CAS only; single-installation backup/restore; single-daemon event bus; static `peers` worker-attachment file; **bounded selected pull replication path** under `replication/` (per-installation Ed25519 identity, out-of-band pinned peers, scoped read-only source grants with token hashes only, signed immutable manifests, origin-qualified replica revisions/refs/evidence/tombstones, incremental resume, provenance sidecars and explicit local materialization, conflict/divergence/rewind/tombstone reporting, bounded quotas, recovery journals, local events, HTTP API/CLI, TLS leaf verification with pinned-cert/system-ca or loopback HTTP, SSRF/redirect refusal) under [`dataset-replication.md`](../guides/dataset-replication.md). | Full design production activation/qualification; per-principal replication authorization; key rotation overlap chains and revocation propagation; destination request signing/mTLS; object-store or offline bundle transport; multi-hop trust delegation; automatic source-assessment trust; automatic tombstone purge; cross-workspace principal enforcement; live WAN/outage/split-brain qualification. |
| Federated execution | Workers attach to one control plane; deterministic placement, leases, drain, capabilities, optional shared worker token; remote dispatch over plaintext HTTP to worker `/exec`; secret file mounts remain control-plane-local; secret env bindings currently travel in `execRequest.Env`. Opt-in **in-process prototype** in `internal/federation` (fake peers only) with a read-only `GET /api/v1/federation/status` / CLI status surface. | Live federation: network listeners/endpoints, durable enrollments/grants/offers/leases/quotas/audit state, mTLS/authenticated transport, live enrollment/trust tiers, grants/offers, federation hard gates in real placement, fenced remote leases, default-deny remote secret delivery, multi-host/live-cluster and adversarial qualification. Prototype is memory-only and does not satisfy the activation triggers. |
| Capacity management | Pure point-in-time `capacity report`; opt-in bounded capacity observability under `capacity/` (strict v1 config disabled by default, bounded JSONL history segments, collector status, manual/scheduled sampling, history/config APIs/CLI, deterministic forecast projections and bounded diagnosis with explicit missing/stale/unknown states); quotas/admission, disk-pressure state machine, placement explain, worker/cache/GPU inventory; opt-in `placement-policy-v2` predictive headroom (requires history) and `placement-policy-v3` locality cost model (requires locality; modeled/`observed: false`, fail-closed object-store hint). | Autoscaling/provisioning; forecast-driven automatic admission pause/preemption/reclaim changes; multi-cluster/federated capacity; external metrics/TSDB; kernel-level worker disk/kernel/link telemetry; cost/energy optimizers; per-principal/tenant capacity authorization; capacity-history/forecast operator baseline and higher qualification. |

## Expansion priorities

The order reflects dependencies and the evidence available for a single
control plane. The [activation criteria](#activation-triggers-and-owners)
govern any expansion beyond the implementations above.

1. **Capacity management** is the selected scope. Queue, disk and placement
   diagnostics help operators explain stalled work using local observations.
   [Capacity planning](../operations/capacity-planning.md) covers the available
   reports and limits.
2. **Identity and access** comes first among deferred extensions. Reliable
   attribution requires consistent principal checks across routes before
   dependent features can rely on them.
3. **Approvals** need that identity coverage to establish who approved a
   change and whether they held the required role.
4. **Shared storage** needs a measured transfer bottleneck and evidence that
   the new read path preserves integrity and recovery. See the
   [transfer decision](../adr/0014-transfer-and-locality-decision.md).
5. **Replication** introduces a second authority for data. A deployment needs
   explicit conflict, retention and outage rules before expanding the pull path.
6. **Federation** adds remote execution authority as well as data transfer.
   It depends on qualified host boundaries, identity and failure recovery.

## Current trust boundaries

The deployment shape is unchanged: one authoritative control plane state
directory, shared by the deployment, and workers that attach to one control
plane on a private LAN. The operative boundary remains the seven deferral
conditions and triggers in
[the threat model](../concepts/sandman-threat-model.md#the-seven-deferral-conditions-2026-11-24-memo).
The implemented expansion slices are additive, default-off or opt-in (RBAC, OIDC
configuration, worker cache, capacity history, object-store mirror, replication
links), and none of them activates a deferred trust boundary or qualifies a
multi-host deployment.

| Boundary | What crosses | Current control | Residual / non-claim |
| --- | --- | --- | --- |
| Operator/browser/CLI → daemon HTTP API, MCP, dashboard | Requests, credentials, cookies/session tokens, job/repo data | Auth mode `disabled` (trusted-LAN default), `legacy-basic` (one global Basic credential), or `rbac` (provider/session/service tokens/Basic with constant-time checks; deny-by-default route authorization where wired; 401/403/404; cookie sessions require per-session CSRF plus strict same-origin checks; conflicting credential schemes rejected) ([identity.go](../../identity.go), [auth.go](../../auth.go), [api.go](../../api.go), [api_identity.go](../../api_identity.go)). | **Partial route authorization inventory**: many non-identity route families authenticate without resource authorization, so `rbac` is a partial opt-in implementation, not a complete isolation boundary ([authentication](../operations/authentication.md#authentication-modes-and-project-scoped-roles-optional)). No daemon-native TLS: credentials, cookies, and payloads are readable on-path unless external TLS termination exists; non-loopback plain-HTTP cookie login is refused (`session_cookie_requires_tls`). Legacy-basic maps to one compatibility principal; no trusted-proxy header auth, HSTS, dashboard login UI, or durable sessions. |
| Non-HTTP text protocol on 4242 | Fleet commands (`HELLO`/`STATS`/`RUN`) | Routed outside the HTTP handler/auth middleware; relies on the peer-only host firewall ([deploy/ops/README.md](../../deploy/ops/README.md)). | Outside all auth modes and the worker token; no TLS; a LAN peer can still speak the protocol. |
| Worker → daemon (`/api/v1/hosts`, `/hosts/cache`, `/objects/{sha}`, heartbeats) | Worker join/cache report/input downloads | HTTP auth when configured, plus optional shared `SANDMAN_WORKER_TOKEN` gate on host registration, cache report, and object download ([workertoken.go](../../workertoken.go), [worker registration and cache reports](../../internal/worker/fleet/control.go), [api_stream_download.go](../../api_stream_download.go)). In `rbac`, operator service/session tokens are not accepted on worker join/registration routes; worker routes use the separate shared token boundary. | One shared fleet secret, not per-worker identity; default off; a worker is not a workspace principal; no TLS. |
| Daemon → worker (`POST /exec`, `/service` on 9595) | Job payloads, input files, env, logs | Worker `/exec` requires the optional shared worker token; the worker port multiplexes HTTP and the text protocol; calls are plaintext HTTP ([worker.go](../../worker.go)). | No caller authentication when the token is unset; no TLS/mTLS/per-worker identity; worker `/service` has no token check; secret **env** bindings travel in `execRequest.Env` in cleartext; secret **file** mounts stay control-plane-local. |
| Worker → host / Docker socket | Privileged container execution, dockerd-in-Docker, `hostNetwork`, hostPath | Service user socket group; container isolation and process environment allowlist. | Docker socket is root-equivalent; privileged/`hostNetwork` worker pods bypass Pod NetworkPolicy; no tenant isolation. |
| Daemon state, backup, restore | State files, archives, reset/GC | Secret store and job secret mounts use 0700/0600 and are excluded from backups ([secretfs.go](../../internal/store/secretfs.go), [backup.go](../../backup.go)); mutation audit is append-only and value-free; `identity/`, `approvals/`, `capacity/`, `objectstore/`, and `replication/` roots are declared in [state-ownership.md](../operations/state-ownership.md). Identity backups include password/token hashes and non-secret provider/invite/link metadata but never plaintext tokens, OIDC client secrets, sessions, CSRF material, or IdP tokens; replication keys/grants/prepared staging are excluded from backups; local CAS remains authority over the external object mirror. | Workspace ownership is scope plus partial `rbac` authorization, not physical tenancy; host root/daemon user can read state and non-secret backups; backups contain all non-secret state and identity/token hashes; audit is best-effort and cannot prevent host-root tampering; session material is memory-only and not backed up; no at-rest encryption redesign; external mirror contents are not in backups. |
| Replication source peer boundary (opt-in) | Signed descriptors/manifests, scoped blobs/evidence, pins, tombstones | Destination-initiated pull to HTTPS or explicit loopback HTTP; pinned peer installation/key/fingerprint; Bearer source grant token resolved from secret store by hash; signed manifests and origin-qualified verification; bounded staging/limits; SSRF/redirect/userinfo/path refusal; peer source endpoints enforce their own grant auth outside operator session auth ([dataset-replication.md](../guides/dataset-replication.md)). | Not production-qualified: no request signing/mTLS, no key rotation overlap chains/revocation propagation, no automatic source-assessment trust, no WAN/outage/split-brain qualification; scoped grants are additive replication state, not per-user principals; copied bytes cannot be recalled. |
| Federated prototype boundary (opt-in, in-process) | Fake peer envelopes, in-memory enrollments/grants/offers/leases/quotas/audit | Deterministic in-process `internal/federation` package only; no network listener, TLS/mTLS, discovery, remote peers, secret payload delivery, durable state, or event/API mutation integration; only read-only status endpoint appears in the daemon ([federated-execution-prototype.md](federated-execution-prototype.md)). | Not live federation and no change to deferred qualification; all state is memory-only; capability/provider claims are declarations, not attestation; `SANDMAN_WORKER_TOKEN` is not a federation trust basis. |
| Shared object-store mirror boundary (opt-in) | Derived immutable digest-keyed objects between local CAS and operator-supplied filesystem root | Daemon-only verified write-once mirror under a dedicated root outside the daemon state directory; strict config + journal under `objectstore/`; verification/repair/rollback only on explicit operator action; no worker direct read transport; locality hint is advisory and fail-closed (`worker_direct_read_unsupported`) ([shared-object-storage.md](../operations/shared-object-storage.md)). | Local CAS is sole authority; mirror is derived and never imported as authority/backup; filesystem backend only (no live cloud driver); mount credentials/OS access are operator concerns; external mirror leftovers require explicit prune; no new worker-facing credential or network boundary is implemented. |
| Approvals/risk-gate boundary | Promotion/rollback requests, approvals, decisions, consumption | Deterministic risk gates over frozen plan evidence fail closed on missing/mismatched evidence; principal-bound approval requests/decisions require an actor identity (`approvals_require_identity`), reject self/override-actor approval by default, enforce quorum/ordering/expiry/invalidation/single-use consumption, and are durable under `approvals/` ([deployment-approvals-and-risk-gates.md](deployment-approvals-and-risk-gates.md), [state-ownership.md](../operations/state-ownership.md)). | Actor identity resolution is not fully wired to RBAC session/token principals: the production path currently resolves the legacy Basic credential to one compatibility principal, and distinct requester/approver stages fail closed rather than using a shared credential. Complete route authorization inventory and qualification remain prerequisites; no cross-repo/env/daemon approvals; event bus/webhooks are never approval authority. |
| Outbound connectors/events/webhooks | Source reads, event payloads, webhook calls | Secret references only, redaction, validated URL/SSRF rules for source connectors; durable event payload redaction; approval/decision and audit payloads are value-free. | Admin can target arbitrary reachable hosts; plain `http://` webhooks send credentials in cleartext; route authorization coverage is partial; no workspace tenant isolation. |

## Identity and access

**Implemented today (bounded, opt-in `rbac` slice).**

- Explicit auth modes: `disabled` (historical trusted-LAN default, no
  authorization), `legacy-basic` (one global HTTP Basic credential covering the
  HTTP surface, mapped to built-in compatibility principal `basic-operator`
  with instance-admin and owner-on-all-workspaces), and `rbac` (deny-by-default
  authorization for the routes wired to the chokepoint) ([auth.go](../../auth.go),
  [identity.go](../../identity.go), [authentication](../operations/authentication.md#authentication-modes-and-project-scoped-roles-optional)).
- Durable local identity under `<state>/identity/` (`identity` metadata family
  v2): operator principals with salted PBKDF2-SHA256 password hashes,
  token-only service accounts, hashed `smn_...` service tokens with
  create/list/revoke/rotate lifecycle, and role bindings in
  `workspaces/access.json`. Built-in workspace roles are `owner`, `admin`,
  `editor`, `operator`, `viewer`; instance roles are `instance-admin` and
  `instance-auditor`. Plaintext passwords and tokens are never stored or
  returned after one-time issuance (`Cache-Control: no-store`); revocation and
  rotation take effect immediately ([identity.go](../../identity.go),
  [api_identity.go](../../api_identity.go), [state-ownership.md](../operations/state-ownership.md)).
- Authorization semantics where wired: missing/invalid credentials return
  `401`; a visible scope without the required permission returns `403`; a
  resource in a workspace the caller cannot view returns `404`; project scope
  is derived from deployment bindings/outcomes and `Pipeline.Project` and
  fails closed when missing/ambiguous ([identity.go](../../identity.go),
  [adr/0016-multiuser-sessions-oidc.md](../adr/0016-multiuser-sessions-oidc.md#summary-and-decision)).
- Ephemeral local sessions in memory only: opaque Bearer `ssn_...` sessions and
  OIDC browser cookie sessions (`HttpOnly`, `SameSite=Lax`, `Path=/`, `Secure`
  + `__Host-` over HTTPS/trusted proxy, loopback-only plain-HTTP development
  exception), bounded absolute/idle expiry (12h/30m defaults), rotation,
  list/logout/logout-all/revoke, bounded maps, and immediate revocation on
  logout, password rotation, suspension, deletion, identity link unlink, and
  provider disable/delete. Sessions vanish on daemon restart and are never
  persisted, backed up, or audited. Cookie-authenticated unsafe methods require
  a per-session CSRF token (`GET /api/v1/auth/csrf`, `X-Sandman-CSRF`) plus
  strict same-origin `Origin`/`Sec-Fetch-Site` checks; Bearer clients are
  exempt; conflicting credential schemes are rejected ([identity.go](../../identity.go),
  [api_identity.go](../../api_identity.go),
  [adr/0016-multiuser-sessions-oidc.md](../adr/0016-multiuser-sessions-oidc.md#bounded-implementation-status)).
- Bounded OIDC integration (disabled until configured by an
  instance-admin under `rbac`): non-secret provider records under
  `identity/providers/` with secret-store `clientSecretRef`, strict HTTPS
  issuer/endpoint/scope validation, RS256/ES256 allowlist, authorization-code
  + PKCE S256 login/callback, single-use state/nonce/transaction,
  discovery/JWKS caching with bounded TTL and rate-limited unknown-`kid`
  refresh, exact issuer/audience/azp/nonce/exp/nbf/iat validation, and
  provisioning modes `invite-only` (default), `jit-domain`, `jit-group`, and
  `disabled`. JIT grants no implicit roles; group-managed bindings
  (`provider:<id>:group:<group>`) reconcile on login without touching manual
  bindings; optional RP-initiated logout redirect runs after local revocation.
  Passwords and OIDC ID/access/refresh tokens are never persisted or audited
  ([api_oidc.go](../../api_oidc.go), [api_identity.go](../../api_identity.go),
  [adr/0016-multiuser-sessions-oidc.md](../adr/0016-multiuser-sessions-oidc.md#bounded-implementation-status)).
- Invitations and lifecycle: one-time hashed `inv_...` invites (72h default /
  7d maximum, public rate-limited redemption, generic `404` for invalid/used),
  suspend/restore/tombstone-delete with self-suspension rejection and
  last-active-instance-admin/workspace-owner guards (`409`), binding removal on
  deletion, OIDC identity link list/unlink, and tombstoned OIDC subjects that
  cannot be silently resurrected by JIT. Audit records
  `audit/security.jsonl` value-free login/session/CSRF/invite/principal/
  identity/provider/JIT/group-reconciliation events with redaction of cookies,
  CSRF/worker headers, Bearer/Basic values, opaque `ssn_`/`smn_`/`inv_`
  credentials, IdP tokens, and client secrets ([api_identity.go](../../api_identity.go),
  [audit.go](../../audit.go)).
- Mutation audit (`audit/mutations.jsonl`) gains value-free principal/actor,
  auth method, workspace/environment/project, and decision attribution; the
  security stream records denials and credential/binding lifecycle events.
  Both are append-only, best-effort, and contain no bodies, headers, query
  strings, passwords, or token hashes ([audit.go](../../audit.go),
  [state-ownership.md](../operations/state-ownership.md)).
- The workspace/environment ownership model remains operational scope for
  policy, quotas, retention, health, and conflict prevention; in `disabled`
  and `legacy-basic` modes it is still not authorization
  ([workspace-model.md](../concepts/workspace-model.md#identity-rbac-and-multi-tenancy-boundary),
  [state-ownership.md](../operations/state-ownership.md)).
- The secret store is global and write-only: inspection returns only name,
  type, and creation time; values are never returned, use 0700/0600, and are
  excluded from backups ([secretfs.go](../../internal/store/secretfs.go),
  [backup.go](../../backup.go)).

**Deferred / design-only.**

- Full daemon route authorization inventory and REST/MCP/dashboard/SSE parity:
  authentication covers the HTTP mux in `rbac`, but many route families
  (events, connectors, contracts, quotas, notifications, promotion,
  replication management, tools, uploads, SSE, MCP tools, and others) do not
  yet call the shared permission chokepoint. Partial route coverage is a
  defect that must fail the activation gate, not a basis for an isolation
  claim ([ADR 0016](../adr/0016-multiuser-sessions-oidc.md#summary-and-decision),
  [authentication](../operations/authentication.md#authentication-modes-and-project-scoped-roles-optional)).
- Not implemented in the multi-user slice: live external-IdP interoperability
  tests (deterministic in-process fake-provider tests cover RS256/ES256), CLI
  OIDC device-authorization or loopback redirect login (Bearer sessions remain
  the CLI path), daemon-native TLS/certificate management/HSTS/trusted-proxy
  header auth, Sandman Console login/CSRF/password UI, back-channel or
  front-channel OIDC logout, IdP token refresh/management, durable or
  distributed sessions, pre-shaped invite role grants, explicit post-unlink
  re-link flow, periodic group sync, SSE/stream revalidation beyond normal
  per-request authentication, and partial-invite/role workflow gaps. No
  external security audit/adversarial qualification has been recorded
  ([authentication](../operations/authentication.md#authentication-modes-and-project-scoped-roles-optional),
  [adr/0016-multiuser-sessions-oidc.md](../adr/0016-multiuser-sessions-oidc.md#bounded-implementation-status)).
- [ADR 0015](../adr/0015-project-scoped-identity-and-access.md)'s full production design and
  [ADR 0016](../adr/0016-multiuser-sessions-oidc.md)'s activation gate remain
  in force. Principal-bound approvals need an authenticated actor, and that
  actor wiring remains partial (see below).
- The expansion ranking keeps identity/project-scoped access as the first deferred prerequisite
  for complete approvals, replication, and federation enforcement
  ([ranking §2](#expansion-priorities)).
  The partial `rbac`/session/OIDC implementation does not convert the ranking's full
  deferral into a production multi-tenant claim.

**Boundary and non-claims.** Authorization is still **not** physical
multi-tenant isolation: same daemon process, disk, worker fleet, Docker
socket/root authority, host logs, and network. Roles gate operations only on
routes with coverage, not data exfiltration by an authorized editor/operator
or by a privileged transform/worker. ADR 0015/0016 do not add TLS/mTLS,
per-worker identity, text-protocol auth, worker `/exec` auth beyond the shared
token, trusted-header auth in v1, cross-daemon federation, replication,
shared storage, billing, or physical tenancy
([ADR 0015 non-claims](../adr/0015-project-scoped-identity-and-access.md#non-claims-and-non-goals),
[ADR 0016 summary](../adr/0016-multiuser-sessions-oidc.md#summary-and-decision)).

**Residual risks.** Partial route authorization can produce false isolation;
auth-disabled/legacy-basic deployments remain single-principal; no TLS on the
daemon means credentials, cookies, Bearer tokens, and payloads are readable
on-path; no trusted-proxy header auth or dashboard UI; sessions are
in-memory/daemon-local and lost on restart; no live IdP qualification;
compromised/misconfigured IdP can assert identities; leaked invite links and
stolen cookies are usable until expiry/revocation; group-claim freshness is
bounded by login cadence; host root/daemon user can read state and bypass
controls; worker token is shared and plaintext; Docker-socket/privileged-worker
/hostNetwork root equivalence; backups contain non-secret identity metadata and
credential hashes; audit is best-effort and cannot prevent host-root tampering;
enabling partial auth without full semantics risks false isolation
([ADR 0016 threats](../adr/0016-multiuser-sessions-oidc.md#threat-model-and-trust-boundaries),
[risks](../adr/0015-project-scoped-identity-and-access.md#risks-and-mitigations)).

**Activation trigger and owners.** Any failure of the seven deferral
conditions / any trigger in
[when full RBAC/tenancy becomes required](../concepts/sandman-threat-model.md#when-full-rbactenancy-becomes-required):
second team/external writer, differentiated access, daemon/worker exposed
beyond the private LAN, untrusted/shared workers, regulated/cross-team data,
principal-level audit attribution, or multi-cluster/multi-tenant deployment.
Before relying on production OIDC/cookie/isolation claims, record the trigger,
complete the route authorization inventory and REST/MCP/UI/SSE parity, provide
TLS termination for cookies and non-loopback traffic, and close the
`auth-security-secrets` adversarial/redaction/rotation qualification gaps
([ADR 0016 activation gate](../adr/0016-multiuser-sessions-oidc.md#summary-and-decision)).
Owners: security reviewer/owner + release owner + architecture owner, with
data/pipeline owner input for workspace/project scopes and operations on-call
for TLS/proxy/IdP deployment
([decision record](../adr/0015-project-scoped-identity-and-access.md#decision-record-and-owner-roles)).

## Approvals and risk gates

**Implemented today (bounded).**

- Promotion and rollback are same-repository branch CAS only; cross-repository
  promotion is refused with `promotion_cross_repo_unsupported`
  ([promotion.md](../guides/promotion.md#errors),
  [api_promote_plan.go](../../api_promote_plan.go)).
- Existing stage gates enforce production eligibility: `require` validation
  policy floor, producer/revision-assessment eligibility, quality/quarantine
  evidence, expected-head/plan pins, deterministic idempotency and
  reconciliation, immutable promotion audit manifests, bounded audited
  override gated by destination `allowOverride`, protected branches, and
  rollback restore-evidence checks ([promotion.md](../guides/promotion.md#apply-a-promotion),
  [promotion.md](../guides/promotion.md#workspace-environment-promotion-policy),
  [promotion.md](../guides/promotion.md#audit-manifest-and-persistence)).
- Deterministic, fail-closed **risk gates** evaluate frozen plan evidence
  against closed declarative criteria under destination environment
  `policies.promotion`: actions `block`, `require-stage`, and `advisory`;
  missing/mismatched/unavailable evidence always yields
  `risk_evidence_unavailable` (never passes silently); policy/plan/evidence
  hashes are captured in the additive plan approval block
  ([internal/approvals/risk.go](../../internal/approvals/risk.go),
  [api_promote_approvals.go](../../api_promote_approvals.go)).
- Durable **approval stages** under `<state>/approvals/` (declared root,
  schema v1, backed up/restored/reset, GC-protected): ordered
  destination-scoped stages with quorum, bounded expiry, stage approver
  selectors (`promote.approve` permission and/or allowed roles), strict
  distinct-requester/override-actor and distinct-across-stages defaults,
  deterministic approval IDs/request hashes, sealed immutable records,
  invalidation on binding/policy/evidence change, cancel/revoke, single-use
  consumption linked to the promotion record/request hash, and lazy
  expiry/live-evidence reconciliation on startup. Approval state is embedded
  in the promotion audit evidence before CAS; promotion/rollback consumption is
  crash-safe and replay-safe (same key/request replays; conflicting use is
  refused) ([internal/approvals](../../internal/approvals),
  [api_promote_approvals.go](../../api_promote_approvals.go),
  [state-ownership.md](../operations/state-ownership.md)).
- Surfaces: `POST/GET /api/v1/promotions/approvals`,
  `GET .../by-key/{key}`, `GET .../{id}`, `POST .../{id}/decisions`,
  `POST .../{id}/cancel`, `POST .../{id}/revoke`; CLI
  `sandman promote approval request|list|show|approve|reject|cancel|revoke`;
  additive `approval.*` durable event types (`approval.requested`,
  `approval.stage.approved|rejected`, `approval.approved|rejected|expired|invalidated|revoked|cancelled|consumed`) with redacted payloads; environment
  health summarizes scoped approval counts; mutation/security audit carries
  value-free approval/decision/denial attribution
  ([internal/events/registry.go](../../internal/events/registry.go),
  [api_promote_approvals.go](../../api_promote_approvals.go)).
- **Actor identity is required:** request/decision/cancel/revoke return
  `403 approvals_require_identity` when no authenticated principal actor is
  available; approver role/permission matching, self-approval refusal, and
  treating the caller-supplied `override.actor` text as an approver are all
  refused ([api_promote_approvals.go](../../api_promote_approvals.go),
  [internal/approvals/actor.go](../../internal/approvals/actor.go)).
  The production actor resolver currently falls back to the legacy HTTP Basic
  credential (one compatibility operator principal); RBAC session/token
  principals are not yet wired into approval actor resolution, and that one
  principal cannot satisfy distinct requester/approver stages. Approval
  identity therefore depends on actor-identity middleware integration and
  complete route authorization before production use.

**Deferred / design-only.**

- Wiring the RBAC session/service-token principal (with scoped roles and
  `promote.approve` permission) into approval actor resolution, plus complete
  route/permission enforcement and REST/MCP/UI parity for approval and
  promotion surfaces. Until then, principal-bound approvals with distinct
  human principals or scoped service approvals fail closed or are unusable in
  `rbac`/Bearer deployments.
- Design open questions such as a policy-scoped break-glass path, approval
  history retention policy, and external security/qualification evidence remain
  deferred; no new qualification level is claimed
  ([deployment-approvals-and-risk-gates.md](deployment-approvals-and-risk-gates.md)).
- Explicit non-goals remain: cross-repository, cross-environment,
  cross-workspace, or cross-daemon approval orchestration/tokens; approval as
  a substitute for CAS, validation policy, `allowOverride`, rollback evidence,
  or idempotency; event bus/webhooks as approval authority; self-approval;
  using `override.actor` as approver.

**Boundary and non-claims.** Approval and risk-gate records are additional
preconditions, never weaker than existing gates. Automated risk gates require
no identity but fail closed on missing/unavailable evidence. Principal-bound
decision attribution is only as strong as the authenticated actor plumbing;
with one compatibility principal, any recorded approval cannot prove distinct
human accountability. Events and webhooks notify but never authorize or
create approval state. A stale plan/policy/evidence snapshot, policy change,
or consumed approval cannot be reused
([deployment-approvals-and-risk-gates.md](deployment-approvals-and-risk-gates.md#non-goals)).

**Residual risks.** Partial identity/authorization wiring and the single
compatibility actor can block legitimate approvals or create a false sense of
multi-party control; enabling approvals without distinct authenticated actors
would be forgeable. Remaining risks include approval-state growth, orphaned or
stale pending requests, TOCTOU between approval and branch head changes
(mitigated by plan/head pins and re-planning), quorum/self-approval bypass if
actor resolution is wrong, and duplicating existing gates into bypass or
bottleneck paths. Approval security is not independently audited or qualified.

**Activation trigger and owners.** A product requirement for recorded
per-stage approver decisions (e.g. multi-team or regulated promotion
governance) or repeated operator errors existing gates cannot prevent. Before
production reliance: wire authenticated RBAC principals into approval actor
resolution, complete route/permission parity, record operator/security tests,
and verify fail-closed behavior under restored state and crash windows. Owners:
release owner + data owner + pipeline owner, architecture owner review
([ranking §3](#expansion-priorities)).

## Shared object storage and worker transfer

**Implemented today (bounded, opt-in).**

- Authoritative objects remain in the control plane's local content-addressed
  store (`repos/.objects/<aa>/<rest>`); streaming workers fetch from
  `GET /api/v1/objects/{sha}` with fixed 64 KiB buffers, per-part/full SHA-256
  and exact-size verification, and atomic publication; legacy inline shipping
  remains a fallback ([store.go](../../internal/store/store.go),
  [api_stream_download.go](../../api_stream_download.go)).
- Worker input cache is disabled unless a directory is configured; default cap
  is 1 GiB; objects are verified on every read, corruption is treated as a
  miss, entries evict by age/LRU, and workers report only digests/counters
  ([worker-cache.md](../reference/worker-cache.md#configuration),
  [cache.go](../../internal/cache/cache.go)).
- Locality scheduling: `placement-policy-v1` default; opt-in
  `placement-policy-v2` predictive headroom (requires capacity history) and
  opt-in `placement-policy-v3` modeled transfer-cost paths (`worker_cache`,
  optional `shared_object_store` hint, authoritative
  `control_plane_stream`). Stale cache/locality/object-store inputs never earn
  optimistic credit; hints never relax hard constraints; v3 evidence is labeled
  `modeled`/`observed: false` with explicit non-observation caveats, and the
  shipped runtime reports `worker_direct_read_unsupported` because no worker
  direct-read path exists ([worker-placement.md](../operations/worker-placement.md#opt-in-locality-aware-scheduling-and-transfer-cost-model-v3)).
- The cloud/object-store connector abstraction is **source-only**:
  `ObjectClient` exposes list/open/close and stages verified bytes into local
  CAS; there is no write/put/delete destination API and no shared input store
  backend ([objectstore.go](../../internal/connectors/objectstore.go)).
- **Shared object-store backend and mirror migration** (opt-in filesystem
  only): `internal/objectstore` defines a digest-addressed `Backend`
  (write-once verified `Put`, verified `Open`/`Stat`/`List`/`Delete`,
  capabilities, read-only view, bounded 8 MiB test-only memory backend; memory
  is never configurable). `objectstore/config.json` (schema v1, default
  disabled, backend `filesystem`, absolute dedicated root outside the daemon
  state tree) and `objectstore/migration.json` journal are declared,
  GC-protected state under `objectstore/` with metadata family v1
  (`objectstore-config-schema-v1`). Migration/backfill is explicit,
  bounded/resumable/idempotent with verified atomic publish, `targetId`
  switch safety, corrupt-target refusal unless explicit `repair`, and a
  bounded journal cursor; `verify` reports missing/corrupt/extras without
  writing; `rollback` marks rolled back and optionally prunes derived mirror
  keys absent from local CAS. Startup validates config through the same loader
  and runs no automatic mirror I/O. HTTP/CLI expose status/config/migrate/
  verify/rollback ([shared-object-storage.md](../operations/shared-object-storage.md),
  [api_objectstore.go](../../api_objectstore.go), [objectstore.go](../../objectstore.go)).
- Local CAS remains the **sole authority**: the shared filesystem root is a
  derived mirror, never imported on restore/backup, never worker-direct-read,
  and never changes object identity, commit/manifest/checkpoint formats,
  backup layout, retention, or promotion. No credentials/tokens enter config,
  journal, backups, logs, or job payloads; mount credentials are an
  operator/OS concern ([shared-object-storage.md](../operations/shared-object-storage.md)).

**Deferred / design-only.**

- The proposed [shared distributed object storage design](shared-object-storage-and-transfer.md#decision-summary)
  read transports are not implemented: no worker direct read of the shared
  mirror, no worker-to-worker digest reads via a control-plane-brokered peer
  directory, no peer listener/port, no capability negotiation for read
  transports, no new read credentials/mount policy, no mirror-driven pull
  path, and no cloud/S3/GCS/Azure mirror driver (the backend parity contract
  is documented for future drivers only).
- Any shared read path remains gated by all
  [ADR 0014 decision gates](../adr/0014-transfer-and-locality-decision.md#decision-gate-summary):
  measured multi-host bottleneck, qualified full-scale transfer evidence, and
  accepted operational/security review of read credentials, GC read leases,
  outage fallback, and any new transport/security boundary; worker-to-worker
  also requires per-worker identity/mTLS and measured warm-cache overlap.
  The existing filesystem mirror backend/migration is the bounded
  backend/migration slice; it does not activate a shared read boundary.

**Trust boundary and non-claims.** A shared store would give every
participating worker read access to the mirrored namespace by digest if it
holds the credential; that is acceptable only under the single-team LAN model
and requires identity/RBAC before multi-team/untrusted/regulated use. Today no
worker read path or worker credential exists: only the daemon writes/verifies
the derived filesystem mirror through operator-authenticated APIs; the
locality hint models an estimated shared path but reports
`worker_direct_read_unsupported` and falls back to
`control_plane_stream`. Mirror roots are dedicated operator-owned filesystem
directories outside daemon state; GC does not delete external mirror keys, and
backups never include or import them. Non-claims: external store is not
authority, backup, or cross-installation replica; no at-rest encryption
redesign; no multi-tenant isolation; filesystem backend is not a live cloud
service
([trust boundaries](shared-object-storage-and-transfer.md#trust-and-authentication-boundaries),
[non-claims](shared-object-storage-and-transfer.md#explicit-non-claims),
[shared backend](../operations/shared-object-storage.md)).

**Residual risks.** Current transfer evidence is single-host/loopback smoke
(64 MiB object; 1,000 x 256 B files; scaled 1 GiB materialization) and fault
shims; full 100 GiB object, 1M-file, and 50 GiB / 8 GiB cgroup runs are
unrun; default 1 GiB cache cannot hold a 50 GiB input; fleet cache hit rate
and relay bottleneck are unmeasured. The filesystem mirror adds operator mount
and path-dedication risk, stale derived keys after local GC, verification
cost, and filesystem semantics (atomic no-clobber hard-link publish; roots
must support it); config/journal corruption is handled fail-safe and resume is
idempotent. A future read path widens data access and adds credential,
GC/lease-race, fallback, and firewall risks
([risks](shared-object-storage-and-transfer.md#risks-and-mitigations),
[shared backend limits](../operations/shared-object-storage.md)).

**Activation trigger and owners.** All ADR 0014 gates above for any shared
read path; before production use of the mirror slice, record operator
baseline/verification and filesystem root semantics, and keep the mirror
outside state/backup authority. Owners: platform-on-call + fleet-on-call +
storage-on-call, with security reviewer review
([ranking §4](#expansion-priorities)).

## Cross-installation replication

**Implemented today (bounded selected pull path).**

- One authoritative control plane per workspace/state; promotion is
  same-repository CAS only and refuses cross-repository promotion; workspaces
  are local to one control plane ([workspace-model.md](../concepts/workspace-model.md),
  [promotion.md](../guides/promotion.md#errors)).
- The event bus is single-daemon; broker adapters are not a distributed
  broker and cross-daemon global ordering/federation is a non-goal
  ([events.md](../reference/events.md), [broker-adapter.md](broker-adapter.md)).
- Backup/restore is single-installation; off-host archive copy and live
  restore are manual/unrun
  ([backup.md](../operations/backup.md), [qualification-evidence.md](../contributing/qualification-evidence.md#explicit-limitations)).
- `<state>/peers` is an operator-edited static **worker attachment** file
  recreated with `sandman attach`; it is not installation identity, peer
  trust, or replication state ([registry.go](../../internal/stateinventory/registry.go)).
- A **bounded selected pull replication path** is implemented under
  `<state>/replication/`: per-installation Ed25519 identity, out-of-band
  pinned peers (fingerprint/key checks, no TOFU, revocation fail-closed),
  scoped read-only source grants (token hashes only), signed immutable export
  manifests, bounded source pins/TTLs, origin-qualified replica
  revisions/refs/evidence/tombstones, incremental resumable verified transfer,
  conflict/divergence/rewind reporting, provenance sidecars and explicit local
  materialization as a new local commit, crash-reconciliation journals,
  bounded quotas/limits, local `replication.*` observation events, HTTP API,
  and CLI ([dataset-replication.md](../guides/dataset-replication.md)). The HTTP pull
  transport supports HTTPS leaf verification (`pinned-cert`/`system-ca`) or
  explicit loopback HTTP, secret-reference token resolution, redirect refusal,
  and SSRF/address checks; the deterministic suite has no live external network
  tests. State is registered in `internal/stateinventory` (keys/grants/staging
  excluded from backup) and metadata family v1.

**Deferred / design-only.**

- The proposed [cross-installation replication design](dataset-replication-and-trust.md#summary-and-decision)
  full activation/qualification is not implemented; the selected path is a
  bounded one-way, single-writer, pull-based immutable-revision path. Deferred
  from the full design: per-principal identity/RBAC enforcement for replication
  management/grants; automatic key rotation overlap chains and revocation
  propagation; destination request signing/mTLS; object-store/offline bundle
  transport; multi-hop trust delegation; automatic source-assessment promotion
  trust; automatic tombstone purge; cross-workspace principal enforcement; and
  WAN/outage/split-brain/scale qualification. Live federation/cloud/WAN is not
  qualified.
- Explicit non-goals: active-active/multi-writer sync, bidirectional sync,
  automatic merge/CRDT/rebasing, cross-installation promotion, global ordering,
  replicating secrets/private keys/tokens/jobs/logs/workers/quotas/events/
  backups, events as transport, backup-as-replication, remote erasure
  guarantees, auto-trusting remote assessments, and tenant isolation
  ([non-goals](dataset-replication-and-trust.md#explicit-non-goals-v1),
  [implemented non-goals](../guides/dataset-replication.md#explicit-non-goals-and-deferred-scope)).

**Trust boundary and non-claims.** The new boundary is
installation-to-installation over a semi-trusted network with a remote peer as
a potentially malicious/compromised party; the existing trusted-LAN model is
insufficient and full activation still requires the threat-model multi-cluster
trigger plus identity/RBAC and authenticated transport/trust model. Replicated
bytes/evidence are untrusted until digests, structure, closure, signatures, and
local policy verify; signatures prove origin integrity, not data safety or
evaluator correctness. Source grants are additive replication state, not
per-user principals; copy materialization is explicit and local validation
still decides production eligibility (`productionEligible: false` until local
evaluation). Already-copied data cannot be recalled; token theft grants read
of granted data until revoked; split-brain is resolved by single-writer origin
plus explicit operator action. TLS server verification/secret-reference tokens
are implemented, but request signing/mTLS, key rotation chains, automatic
retention/erasure, and WAN qualification are not ([security and threat model](dataset-replication-and-trust.md#security-and-threat-model),
[dataset-replication.md](../guides/dataset-replication.md#trust-model-and-enrollment)).

**Residual risks today.** Only the bounded selected pull path is implemented
and it is not production-qualified; single-instance backup/restore is not
disaster replication; `peers`/event bus/webhooks are not replication or
ordering authority. Residual risks include split-brain/divergent heads,
key/token compromise, provenance ID collisions, untrusted evidence treated as
local truth, unbounded replica storage, GC-pin races, operator key-custody/
rotation error, live-network/TLS pinning/outage/split-brain unproven, and
WAN/scale unmeasured ([risks](dataset-replication-and-trust.md#risks-and-mitigations),
[dataset-replication.md](../guides/dataset-replication.md#limits-backpressure-and-recovery)).

**Activation trigger and owners.** A real multi-installation/multi-cluster
deployment after identity/RBAC and an authenticated transport/trust model
exist, plus explicit business requirements for conflict, ordering, retention,
and failure semantics. Operators must qualify multi-host/WAN throughput, key
custody/rotation, TLS pinning, retention/legal hold, backup/restore, and
outage/split-brain drills before production use. Owners: release owner +
architecture owner + data owner, with security reviewer review
([activation gate](dataset-replication-and-trust.md#activation-gate-and-next-actions),
[ranking §5](#expansion-priorities)).

## Federated execution

**Implemented today.**

- Workers attach to one control plane; the host registry, heartbeat TTL (30 s),
  placements, leases, and drain marks are single-daemon state.
  `placement-policy-v1`/opt-in v2/v3 apply hard constraints first, then
  deterministic scoring; unplaceable work queues/fails with explicit reasons
  ([worker-placement.md](../operations/worker-placement.md)).
- Remote dispatch builds an `execRequest` containing the job environment,
  pipeline customization env, and **secret env bindings**, and calls the
  worker's `POST http://<worker>/exec` over plaintext HTTP with the optional
  shared worker token ([datum_engine.go](../../datum_engine.go),
  [worker.go](../../worker.go), [runjob_orchestration.go](../../runjob_orchestration.go)).
  Secret **file** mounts stay control-plane-local and are not shipped; shipped
  logs are capped at 16 MiB.
- There is no live per-worker identity/mTLS, no caller authentication beyond
  the shared optional token, and no cross-daemon scheduling authority, lease
  fencing, job ownership merge, or remote mutation of origin state
  ([correctness-invariants.md](correctness-invariants.md#8-intentionally-not-promised)).
- A bounded, opt-in, in-process **federation prototype** exists in
  `internal/federation` and is documented in
  [federated-execution-prototype.md](federated-execution-prototype.md): fake
  peers cover Ed25519 identity/enrollment, explicit pinning/revocation,
  capability negotiation, deterministic placement/refusal explain, two-sided
  quota, fenced leases/renewal/cancel, bounded result verification, failure
  reconciliation, explicit higher-fence retry, and redaction. It is memory-only,
  default-off, has no network listener or durable state, and adds only a
  read-only status surface (`GET /api/v1/federation/status`,
  `sandman federation status`, with `SANDMAN_FEDERATION_PROTOTYPE=1` only
  changing reported mode to `prototype-in-process`). It does not implement
  federation in the daemon, change the design ADR's deferral, or qualify a
  remote-execution path.

**Deferred / design-only.**

- The proposed [federated execution design](federated-execution-and-remote-trust.md#decision-summary)
  defines one authority per job (origin), bilateral per-installation and
  per-worker cryptographic identity, explicit trust tiers/grants/offers,
  capability negotiation in live placement, federation hard gates before
  placement scoring, leased/fenced/idempotent remote dispatch, verified
  results, data classes/residency, default `secretDeliveryMode: none`, and
  finite two-sided limits.
- Explicit non-goals: cross-installation replication/promotion, shared
  storage/peer transfer, cross-daemon scheduling authority/co-scheduling,
  global event federation, remote origin-state mutation, autoscaling/
  provisioning/billing/marketplace, exactly-once external side effects,
  hardware attestation, public-internet multi-tenant federation, and any
  runtime/qualification claim in this ADR
  ([non-goals](federated-execution-and-remote-trust.md#9-explicit-non-goals)).
- Not implemented as runtime federation: no daemon federation state root,
  durable enrollments/grants/offers/leases/quotas/audit, live protocol
  endpoints, network listener, TLS/mTLS transport, discovery, remote peer
  execution, secret payload delivery, or qualified remote execution. The
  prototype's scenarios and tests do not satisfy the expansion activation triggers,
  threat-model updates, multi-host/live-cluster qualification, or independent
  security review ([federated-execution-prototype.md](federated-execution-prototype.md#security-boundaries-and-non-goals)).

**Trust boundary and residual risks.** The existing remote path makes the
secret risk concrete: secret env values are sent in plaintext `execRequest.Env`
to a remote worker, and `/exec` has no TLS or caller identity beyond the
shared token; a token holder (or any caller when the token is unset) can
submit arbitrary containers, with Docker-socket/`hostNetwork` root
equivalence on that worker. Federation requires authenticated transport,
per-worker identity, default-deny remote secrets, isolation tiers, and
firewall/peer rules; it does not inherit "privileged worker is fine" or treat
workspace ownership as authorization. The prototype widens no live boundary
but carries its own residuals: all state is single-process memory; crash/
restart visibility, clock-skewed multi-host clocks, and real network partitions
are unqualified; capability/provider claims are declarations, not attestation;
bounded log text is not semantically redacted; secret names/values are never
delivered and managed `env` is policy-only. Residual under the proposed live
design still includes malicious valid-content outputs, key theft/operator
enrollment error, clock skew/partition, non-idempotent external side effects,
and provider host compromise
([security](federated-execution-and-remote-trust.md#6-security-and-threat-model),
[secret isolation](federated-execution-and-remote-trust.md#63-secret-isolation-requirements),
[risks](federated-execution-and-remote-trust.md#12-risks-and-open-questions),
[prototype residuals](federated-execution-prototype.md#residual-risks)).

**Activation trigger and owners.** A multi-cluster deployment or
untrusted/shared-worker requirement (threat-model triggers), successful
multi-host qualification on a second physical host/live cluster, and an
accepted identity/worker-auth and cross-daemon scheduling contract. Owners:
platform-on-call + fleet-on-call + security reviewer
([ranking §6](#expansion-priorities)).

## Capacity management

**Implemented today (bounded).**

- `GET /api/v1/capacity` and `/api/v1/capacity/report` expose a pure
  point-in-time `BuildCapacityReport(snapshot, now)` over storage, queue,
  workers/GPU, cache, quota, and disk-pressure state. Forecasts are
  deterministic threshold projections; without historical samples `trend` is
  explicitly `"unknown: no historical samples"` and `trend.history` is
  listed as missing/disabled as applicable; missing metrics are never
  fabricated as healthy zeros
  ([capacity-planning.md](../operations/capacity-planning.md#contract),
  [report.go](../../internal/capacity/report.go)).
- **Opt-in bounded capacity observability** under the declared
  `<state>/capacity/` root: strict schema-version-1 config (history disabled
  by default; bounded sample interval/retention/segment/scope/host limits;
  forecast window/horizon/minSamples; scheduling policyVersion v1/v2/v3,
  predictionMode, bounded locality config), bounded append-only JSONL history
  segments with gaps/truncation diagnostics and explicit missing/unknown
  states, collector status, scheduled/manual sampling, bounded history/config
  APIs and CLI (`sandman capacity config|set|sample|history|report`),
  backup/restore/reset lifecycle, and no automatic backfill on restart.
  History is observability evidence only: it never reserves capacity, gates
  admission, changes quotas, or alters placement safety
  ([capacity-planning.md](../operations/capacity-planning.md#history-collection-and-config),
  [api_capacity.go](../../api_capacity.go), [state-ownership.md](../operations/state-ownership.md)).
- Deterministic bounded linear **forecast projections** and read-only
  **diagnosis** findings (capped/sorted with explicit evidence, missing,
  age, truncation, advisory actions, and unknown status when required current
  inputs are unavailable) are implemented in the report. Projections never
  interpolate, zero-fill, reuse stale data, or subtract negative slopes to
  assume freed capacity; falling trends never clear a current warning/critical
  ([capacity-planning.md](../operations/capacity-planning.md#contract),
  [forecast.go](../../internal/capacity/forecast.go)).
- **Placement policy v2/v3 (opt-in):** v1 remains the default unchanged.
  `placement-policy-v2` requires history and adds a predicted-headroom factor
  with conservative advisory unknown metrics or deterministic strict-mode
  `prediction_unknown`/`prediction_stale` refusal and no fallback;
  `placement-policy-v3` requires locality and replaces the transfer factor
  with a bounded modeled path plan (`worker_cache`, optional
  `shared_object_store` hint, authoritative `control_plane_stream`), labeled
  `modeled`/`observed: false`, with advisory degradation or strict
  `locality_unknown`/`locality_stale` refusal. Hard constraints, drain/admin
  rejection, labels, GPU fit, capacity, pins, quotas, and disk-pressure pauses
  always dominate; stored decisions record policy version and additive
  evidence; explain renders stored snapshots without re-scoring
  ([worker-placement.md](../operations/worker-placement.md#opt-in-locality-aware-scheduling-and-transfer-cost-model-v3),
  [placement.go](../../internal/capacity/placement.go)).
- Durable quotas and reservations under `quotas/` enforce admission across
  fleet → workspace → environment → project → pipeline scopes with `refuse` or
  `queue`, releasing on every terminal path and reconciling on restart
  ([quotas.md](../operations/quotas.md#workspace-and-environment-scopes),
  [state-ownership.md](../operations/state-ownership.md#daemon-state-directory-state)).
- Opt-in disk-pressure config/state under `diskpressure/` drives hysteresis,
  critical admission pause, and throttled safe reclaim with recorded faults
  ([disk-pressure.md](../operations/disk-pressure.md#admission-pause-and-recovery)).
- Capacity responses are ownership-filtered/redacted operational data; full
  per-principal authorization and tenant isolation depend on the partial
  identity route inventory above.

**Deferred / design-only.**

- Higher-level capacity bets remain deferred: autoscaling/provisioning,
  forecast-driven automatic admission pause/preemption/reclaim changes,
  multi-cluster/federated capacity, external metrics/TSDB or cost/energy
  optimizers, worker-reported kernel/disk/link telemetry, and
  identity/RBAC/tenant-specific capacity authorization
  ([single-control-plane scope table](capacity-management-and-scheduling.md#single-control-plane-scope-versus-deferred-bets)).
- No production/higher-qualification claim is made for the capacity slice:
  operator-baseline coverage for history/forecast/diagnosis and capacity
  diagnosis workflows is not yet recorded, and no live multi-host/GPU/
  Kubernetes qualification exists.
- Design non-claims: forecasts are bounded linear projections/advisory
  thresholds, not an SLA or model of seasonality/external load/burst arrivals/
  multi-tenant contention; history is advisory observability whose loss affects
  only forecasts/diagnosis; GPU "utilization" is inventory/reservation/
  allocation based, not kernel utilization; energy/cost remain unknown/
  assumption-based; modeled locality savings are estimates, not observations
  ([limitations](capacity-management-and-scheduling.md#limitations-and-non-claims)).

**Trust boundary and residual risks.** One daemon and its state directory own
one history plane and one registered worker fleet; two installations never
merge, replicate, or federate capacity data, and missing evidence from another
daemon is never guessed. Capacity history never becomes a second admission,
quota, or reservation authority, and v2/v3 scheduling hints are scored only
after hard constraints and fail closed in strict mode. Locality
cost-model savings are **modeled estimates** (`observed: false`); the shipped
runtime has no worker direct read and reports `worker_direct_read_unsupported`,
so shared-store hints do not change transfer authority/behavior. Current
evidence remains single-host/loopback, process-backend, bounded multi-process,
or stub-cluster; no live GPU/Kubernetes/second-host qualification exists;
single-sample/tmpfs benchmark caveats apply. Current capacity routes are not
fully covered by RBAC authorization. Risks include overclaiming forecasts or
modeled savings, treating advisory recommendations as admission/autoscaling
policy, state growth/write amplification (bounded by config/segment limits),
and missing/failing history or telemetry surfaces being mistaken for healthy
values (mitigated by explicit unknown/gap handling and design constraints).

**Activation trigger and owners.** The opt-in capacity implementation covers
only the selected single-control-plane scope; before any higher
qualification claim, record an operator baseline and clean-runner/multi-host
caveat, and keep admission/quota/lease authority unchanged. Autoscaling,
forecast-driven admission changes, capacity federation, and external metrics
each need their own design, safety case, and trigger. Per-principal capacity
authorization depends on completing the identity route inventory. Owners:
platform-on-call + storage-on-call; data owner + pipeline owner for workload
requirements; approval per the capacity/quota/disk row in
[operations.md](../operations/operations.md#owners-and-approvals)
([ranking §1](#expansion-priorities)).

## Qualification and single-host limits

Per-feature levels, evidence, and gaps are authoritative in the
[qualification matrix](../contributing/qualification-matrix.md#summary),
[qualification-registry.json](../qualification-registry.json), and
[qualification-evidence.md](../contributing/qualification-evidence.md#explicit-limitations);
see also [qualification-levels.md](../contributing/qualification-levels.md).
No bounded implementation or design record in this document becomes a
qualified feature or raises a level.

These limits constrain every claim in this document and in the expansion
designs:

- **Independent security qualification:** no independent security
  audit/fuzz/adversarial qualification is recorded for auth/security/secrets,
  and live IdP tests and adversarial/redaction/rotation qualification remain
  gaps.
- **Fleet qualification:** the live worker-node qualification, a live-cluster
  baseline, and a clean-environment fleet baseline remain unrun; rollout and
  rollback are deterministic stub-cluster drills only.
- **Transfer scale:** full 50 GiB / 8 GiB cgroup worker-streaming
  qualification is unrun, as are the full 100 GiB object and 1M small-file
  transfer runs. Recorded transfer evidence is bounded single-host loopback
  smoke and fault fixtures.
- **Operator workflow limits:** the highest recorded operator-level workflows
  are bounded to clean-environment workflows (six workflows / 15 commands,
  three-sample process-backend loopback artifacts) with explicit manual/
  stopwatch limits; Docker quickstart, dashboard, live restore/off-host copy,
  live crash/restart, and rollback remain manual/unrun.
- **Single host only:** all daemon/CLI, worker, and "distributed" evidence
  used loopback listeners and temporary state on one host; multi-machine
  evidence is multi-process/mixed-version fleet behavior and deterministic
  stub-cluster drills—not a second physical host or live Kubernetes
  ([explicit limitations](../contributing/qualification-evidence.md#explicit-limitations)).
  The identity, approvals, objectstore, replication, federation prototype,
  and capacity history tests are deterministic in-process/loopback tests, not
  live multi-user/multi-host/WAN/cloud qualification.
- The 72-hour/288-cycle multi-day sustained campaign is unrun; bounded
  one-/two-/three-cycle smoke campaigns do not establish multi-day soak,
  throughput, or release qualification
  ([sustained-workload.md](../contributing/sustained-workload.md#prerequisites-limits-and-non-claims)).
- Benchmark history stops at `v0.3.25`; large-scale and operations captures are single-sample on
  near-full ext4 or `/tmp` tmpfs and are not clean-runner release trends
  ([benchmark history](../contributing/benchmark-history.md)).

## Explicit non-claims

- The partial `rbac`/session/OIDC implementation does **not** establish complete route
  authorization, physical multi-tenant isolation, live IdP interoperability,
  daemon TLS, trusted-proxy header auth, dashboard login UI, durable sessions,
  per-worker identity/mTLS, or a qualified security boundary. In complete
  deployments, `rbac` is partial; `disabled` and `legacy-basic` remain
  single-principal/trusted-LAN modes. Workspaces/environments remain ownership
  and configuration scopes, not tenants or physical security boundaries.
- No TLS/mTLS on the daemon or worker paths, no authenticated non-HTTP text
  protocol, and no worker endpoint authorization beyond the optional shared
  worker token; session credentials/payloads and secret env values remain
  readable on-path. Principal audit attribution exists where wired, but audit
  is best-effort and does not replace RBAC or prevent host-root tampering.
- No production-ready principal-bound approval workflow claim: risk gates and
  durable approvals are implemented, but approval actor resolution is not
  wired to RBAC session/token principals and partial route authorization
  remains. Distinct-principal approvals are unusable until that integration,
  and unqualified until that qualification, is recorded.
  `override.actor` is self-declared text, never an authenticated approver.
- No worker direct read of shared object storage, worker-to-worker peer
  serving, capability-negotiated read transport, live cloud mirror driver, or
  external-store authority/backup. The implemented object-store backend is an
  opt-in, daemon-written, filesystem-only derived mirror with migration/
  verify/rollback management; locality's shared-store saving is a modeled
  estimate and the shipped runtime reports `worker_direct_read_unsupported`.
  Object-store source connectors remain source-only.
- No full cross-installation replication activation/qualification, no
  active-active/multi-writer sync, cross-daemon promotion, global event
  ordering/federation, automatic merge/CRDT, key rotation overlap chains,
  request signing/mTLS, object-store/offline bundle transport, or
  backup-as-disaster-replication. The implemented selected pull path is
  bounded, non-production-qualified, and has no WAN/outage/split-brain/scale
  evidence; the static `peers` file is worker attachment only.
- No live federated execution, network federation endpoints, durable
  federation state, trust tiers/grants/offers in placement, cross-daemon
  scheduling/leases, or remote secret policy. The bounded federation prototype
  is in-process/fake-peer, memory-only, default-off, and read-only status
  exposed; current remote placement still sends secret env values in plaintext
  HTTP and secret file mounts remain local.
- No autoscaling/provisioning, forecast-driven automatic admission changes,
  capacity federation, external metrics service, kernel telemetry, or
  cost/energy optimizer; no claim that capacity history/forecast/diagnosis is
  a qualification upgrade or an admission/placement authority. Capacity
  history is opt-in/observability only, forecasts are bounded advisory
  projections with explicit unknown/gap states, and locality savings are
  modeled estimates.
- No qualification promotion, independent security audit, or
  production-readiness claim from any expansion design or bounded implementation;
  all L6 claims remain unearned and single-host/loopback limits apply.
- The operative security boundary remains the seven deferral conditions in
  the [threat model](../concepts/sandman-threat-model.md#the-seven-deferral-conditions-2026-11-24-memo).
  If any condition fails or any trigger fires, stop relying on the LAN
  boundary and complete the deferred work before exposing production data.

## Activation triggers and owners

| Area | Activation trigger | Required prerequisites | Owner roles |
| --- | --- | --- | --- |
| Identity/access | Any threat-model trigger (second team/external writer, differentiated access, exposure beyond private LAN, untrusted/shared workers, regulated/cross-team data, principal audit attribution, multi-cluster/multi-tenant). | Recorded trigger; complete route authorization inventory and REST/MCP/UI/SSE parity; ADR 0015/0016 activation checklist; scoped hashed tokens and identity lifecycle (already bounded); TLS termination for cookies/non-loopback traffic; trusted-proxy decision if used; live IdP interoperability and auth-security-secrets L4–L6 gaps; security review and adversarial qualification. | Security reviewer/owner + release owner + architecture owner. |
| Approvals/risk gates | Recorded production requirement for per-stage approver decisions or repeated operator errors existing gates cannot prevent, after identity actor wiring exists. | Wire RBAC session/token principal/roles/`promote.approve` into approval actor resolution; complete route authorization parity; approval operator/security tests and crash/restore evidence; decide break-glass/retention open questions; external security review before production reliance. | Release owner + data owner + pipeline owner, architecture review. |
| Shared object storage | For any shared **read** path, all ADR 0014 gates: measured multi-host bottleneck, qualified full-scale transfer, accepted operational/security review (read credentials, GC read leases, outage fallback, new transport boundary); worker-to-worker also needs per-worker identity/mTLS and measured warm-cache overlap. For the implemented mirror backend/migration: operator baseline/verification and dedicated filesystem-root semantics. | Keep local CAS sole authority and mirror out of state/backup; qualification runner/multi-host or WAN measurement; capability negotiation and default-off opt-in for read paths; read-only credential/mount/redaction policy; GC lease/fallback semantics; firewall rules for any new listener; updated threat model/state inventory. | Platform-on-call + fleet-on-call + storage-on-call + security reviewer. |
| Cross-installation replication | Real multi-installation/multi-cluster deployment after identity/RBAC and an authenticated transport/trust model exist, with business requirements for conflict/ordering/retention/failure semantics. | Full activation of the design beyond the bounded pull path: per-principal replication authorization, key rotation/revocation propagation, request signing/mTLS, conflict/idempotency contracts, retention/legal hold, outage/split-brain tests, backup/restore drill, security review, WAN/scale qualification. | Release owner + architecture owner + data owner + security reviewer. |
| Federated execution | Multi-cluster/untrusted-worker trigger, successful multi-host/live-cluster qualification, accepted identity/worker-auth and cross-daemon scheduling contract. | Live per-installation/per-worker identity, mTLS/trust tiers, grants/offers, federation hard gates in real placement, durable leased/fenced dispatch and reconciliation, default-deny remote secrets, data-class limits, threat-model/state/audit updates, live multi-host and adversarial qualification (the in-process prototype is not a prerequisite substitute). | Platform-on-call + fleet-on-call + security reviewer. |
| Capacity management | Higher qualification/operator baseline for the opt-in capacity implementation; autoscaling/federation/external metrics/forecast-driven admission each need a separate design, safety case, and trigger. | Operator baseline and clean-runner/multi-host caveat; bounded sampling/retention already implemented; deterministic missing/unknown/stale tests; keep history advisory and v2/v3 fail-closed; no change to admission/lease/quota authority. | Platform-on-call + storage-on-call; data owner + pipeline owner for workload requirements. |

This record is re-evaluated when new checked-in evidence satisfies an
activation trigger, or when the threat model, ADR 0013 §6, ADR 0014,
ADR 0015/0016, the expansion ranking, or a qualification gap changes. Update the
relevant contract/ADR, qualification evidence, and this boundary record
together; absence of a new decision does not approve a deferred bet.
