# Sandman threat model and deferral conditions

Status: Stable — working security note for a single-team private deployment,
2026-11-24, updated 2026-12-22 to record the bounded identity, approvals,
storage, replication, and capacity slices. It records the decision to **defer
full identity, RBAC, and tenancy**, the seven conditions that make that
deferral acceptable, and the risks that remain. It is not a claim that the
fabric is safe on an untrusted network.

> Bounded implementation update (2026-12-22): the tree now has opt-in `rbac`
> mode with local principals/service accounts/hashed tokens/scoped role
> bindings, in-memory local and OIDC browser sessions, OIDC provider
> configuration, invitations/lifecycle, and actor-attributed mutation/security
> audit; fail-closed promotion risk gates and durable approvals; an opt-in
> daemon-written filesystem object mirror; bounded pull replication; a
> memory-only federation prototype; and opt-in capacity history/forecast plus
> placement v2/v3. These are bounded slices with explicit gaps (partial route
> authorization, no daemon TLS, no per-worker identity/mTLS, no live
> federation/cloud/WAN, no physical tenancy) and do **not** remove any of the
> seven conditions or activate a deferred boundary. See
> [../feature-boundaries.md](../architecture/feature-boundaries.md) and the
> [authentication](../operations/authentication.md#authentication-modes-and-project-scoped-roles-optional).

Companion operations material: `deploy/ops/README.md` (service user,
rollback, firewall runbook) and `deploy/ops/sandman-fabric-firewall.sh`
(host nftables rule). Kubernetes limits are documented in
`deploy/k8s/README.md`. The workspace/environment ownership model is a
scoping model only and does not change this trust boundary; see
[../workspace-model.md](workspace-model.md#identity-rbac-and-multi-tenancy-boundary).
The consolidated implemented-versus-deferred boundary record (identity,
approvals, shared object storage, replication, federation, capacity) is
[../feature-boundaries.md](../architecture/feature-boundaries.md).

## Scope and trust boundaries

Sandman is a LAN control plane at a private address (`<control-plane-host>:4242`) plus execution
workers that join it. The deployment is one producing team in one private
cluster/LAN. The relevant boundaries are:

| Boundary | What crosses it | Current control |
| --- | --- | --- |
| Operator → daemon | HTTP API, MCP, dashboard, CLI text protocol on 4242 | Explicit auth mode: `disabled` (trusted-LAN default), `legacy-basic` (one global HTTP Basic credential), or opt-in `rbac` (principals, scoped roles, hashed service tokens, in-memory Bearer/OIDC cookie sessions with CSRF/origin checks, 401/403/404 on wired routes, actor-attributed audit); the text protocol is outside all HTTP auth modes; trusted LAN. |
| Worker → daemon | host registration (`/api/v1/hosts`), heartbeats, job lifecycle | HTTP auth when configured plus optional shared `SANDMAN_WORKER_TOKEN` on host registration/cache/object download; in `rbac` operator service/session tokens are not accepted on worker join/registration routes; worker not otherwise individually identified |
| Daemon → worker | job payloads and `/exec` calls to 9595 | Optional shared `SANDMAN_WORKER_TOKEN` on `/exec`; **no TLS or per-worker authentication**, and no caller authentication when the token is unset; worker `/service` has no token check; secret env bindings travel in plaintext `execRequest.Env` while secret file mounts stay control-plane-local |
| Pod → host | worker `hostNetwork`, privileged dockerd-in-Docker, GPU hostPath | Node/CNI policy; **pod NetworkPolicy does not cover hostNetwork** |
| Daemon → docker | `/var/run/docker.sock` | Service user in the socket group; socket is root-equivalent |
| Sandman → transforms | images, bind-mounted inputs, output sides, secret bindings | Container isolation and explicit process environment allowlist; no tenant boundary |
| Operator ingress → services | REST/MCP exposed through ingress (`whitelist-source-range`) | External ingress configuration, not in this repository |
| Agent/automation → fabric | AX/ATE egress | External egress policy |

The trusted-LAN rule is the baseline: private network or an L2 segment you
control, no direct internet exposure. HTTP Basic Auth is defence against
accidental access, not a replacement for transport security: there is no
TLS, so a network observer can read credentials and payloads.

## Assets and adversaries

- **Docker socket / host root.** Anyone who can reach the socket can start a
  privileged container and become root. Sandman holds that power by design;
  so does every worker with a docker socket or a privileged dind sidecar.
- **Secrets at rest and in backup.** Pipeline secret bindings, environment
  values, and any credentials in the store. `/api/v1/backup` streams state
  and must exclude secret material for every caller (the secret store and
  per-job secret mount copies are omitted, not merely auth-gated).
- **Job inputs/outputs and provenance.** Business data and commits; a
  malicious or buggy transform can read its mounted sides.
- **Fleet capacity.** A caller who can reach 9595 can submit arbitrary
  containers to that worker, subject only to the worker's own limits.
- **Audit evidence.** Who submitted which mutation, from where, and whether
  it succeeded.
- **Identity and session material.** Password hashes, service-token hashes,
  invite hashes, OIDC client-secret references, in-memory local/OIDC session
  cookies/Bearer sessions, CSRF tokens, and IdP tokens.
- **Optional derived/peer state.** The operator filesystem object mirror
  (derived, never authority), replication pinned keys/public manifests/scoped
  peer grants, and approval records.

Adversaries in scope for the deferral: a mistaken operator, a compromised
workstation on the same LAN, a misconfigured agent with broad egress, a
worker whose endpoint is exposed beyond the fabric, and a malicious
transform. A determined external attacker with network access is **not**
in scope: that deployment needs the full identity/RBAC/tenancy work.

## Principal risks

| Risk | Why it matters | Current mitigation | Residual |
| --- | --- | --- | --- |
| Unauthenticated worker `/exec` | Arbitrary job execution on a worker; worker is privileged | 9595 firewall rule to the control-plane host; trusted LAN; optional shared `SANDMAN_WORKER_TOKEN` on host registration, cache/object routes, and `/exec` | Default-off shared bearer secret, not per-worker identity/mTLS; plaintext on-path; no caller authentication when unset; worker `/service` has no token check; rule must actually be applied on every node |
| Unauthenticated text protocol | Non-HTTP verbs on 4242 are outside HTTP auth | 4242 peer-only firewall rule | LAN peer can still speak the protocol; no TLS |
| Partial HTTP authorization in `rbac` | An authenticated user/token may reach routes that authenticate but lack resource permission checks | Deny-by-default chokepoint on wired routes; 401/403/404 semantics; project-scope derivation | Many route families and REST/MCP/dashboard/SSE parity remain unauthorized or incomplete; partial coverage is a false-isolation risk and must not be presented as complete RBAC |
| Session/cookie and OIDC exposure | Credentials, cookies, CSRF/session state, IdP tokens | In-memory sessions, short bounded expiry/rotation/revocation, HttpOnly/SameSite cookie, per-session CSRF and same-origin checks, non-loopback plain-HTTP cookie refusal, HTTPS OIDC discovery/callback, PKCE/state/nonce, RS256/ES256 validation, value-free security audit | No daemon-native TLS (readable on-path unless externally terminated), no live external-IdP tests, no dashboard login UI, sessions lost on restart, compromised/misconfigured IdP can assert identities, host-root can read state/audit |
| Approval identity gap | Promotion approvals and risk gates | Fail-closed risk gates over frozen plan evidence; durable ordered approvals with expiry/invalidation/single-use consumption; `approvals_require_identity` when no actor; self/override-actor approval refused | Approval actor resolution currently uses the legacy Basic compatibility principal, not RBAC session/token principals; distinct requester/approver stages fail closed rather than using a shared credential. Full route permission coverage and qualification remain deferred |
| Plaintext secret exposure through backup | `/api/v1/backup` can carry plaintext secrets | Implemented: backup omits the secret store and prunes per-job secret mount copies; tests pin that no secret path or value is archived | Operators must run a binary that includes the exclusion, protect backup archives and host root access (non-secret control-plane state is still sensitive), and recreate secrets after restore |
| World-readable secrets or inherited env | Job/user code could read credentials outside its binding | Secret-store/job-mount 0600/0700, backup secret pruning, and process-runner env allowlist implemented | Process backend still runs as the daemon user; docker group remains root-equivalent |
| Broad 4242/9595 exposure | Turns a LAN misconfiguration into remote execution | Host/CNI rule artifact and runbook | Host rules are not installed by this repository and not persisted automatically |
| Docker socket root-equivalence | Service user is not a security boundary against a malicious job | `NoNewPrivileges`, `ProtectSystem`, `PrivateTmp`, empty capability set | **Not removed**: docker group membership is effectively root; dind/privileged pods are worse |
| Worker pods are privileged + hostNetwork | Pod escape or node compromise; NetworkPolicy bypass | Namespace PodSecurity `privileged` is intentional; node/CNI rule required | Cluster compromise is node compromise; no tenant isolation |
| No TLS | Credentials and data readable on-path | Private LAN | Observer/ARP/MITM |
| Best-effort audit trail | Misuse cannot always be detected or reconstructed, and audit cannot prevent it | Append-only value-free mutation audit (op, source IP, timestamp, status, duration, plus actor/scope/decision attribution where auth/identity is wired) and security audit stream (logins/denials/credential/binding lifecycle; no secrets) | Audit is best-effort, has no bodies/headers/query strings, and can be tampered with by host root; `disabled`/`legacy-basic` activity has only the compatibility/global actor; not a substitute for complete authorization |
| mDNS discovery | Advertises the daemon on the local segment | Link-local only; attach for routed peers | Same-segment observer sees the service |
| Agent egress | Autonomous agents could reach 4242/9595 | AX/ATE egress policy outside this repo | All-port cleartext egress would re-open the fabric |

### Non-claims

- Running the daemon as `sandman` does **not** make the docker socket safe.
  The service user reduces accidental root-owned state and limits the
  daemon process itself; a docker-socket holder can still become root.
- The Kubernetes NetworkPolicy is **not** a worker-fleet policy. Worker pods
  use `hostNetwork: true`; pod policy is bypassed by definition, and a CNI
  that does not implement NetworkPolicy makes the manifest a no-op. The
  host or host-capable CNI rule remains mandatory.
- Basic Auth does **not** cover the text protocol, worker `/exec`, or worker
  `/service`, and there is no mTLS. The shared worker token gates host
  registration, cache/object routes, and `/exec` but not `/service`. Opt-in
  `rbac` covers the HTTP surface's authentication and wired route
  authorization, not the text protocol, worker routes' per-worker identity,
  or `/exec`.
- No per-team physical identity or tenancy is implied. In `disabled` and
  `legacy-basic` a caller who reaches the API acts as the one trusted
  operator role; in `rbac` the bounded route inventory grants scoped
  operations only on covered routes and is not complete isolation.
- The opt-in filesystem object mirror is daemon-written derived data, not
  worker-readable shared authority; replication peer grants are scoped
  read-only replication credentials, not per-user principals; the federation
  package is an in-memory prototype with no live boundary.

## The seven deferral conditions (2026-11-24 memo)

Tenancy, full wire authentication, and per-principal authorization are
deferred only while **all seven** hold. The list is verbatim from the memo:

1. 4242 is reachable only from the operator host(s) and the sandman
   worker nodes; 9595 reachable only from the control-plane host. Enforced
   by host firewall on the control-plane host and every worker node (or a CNI
   host-firewall that actually covers hostNetwork pods), and verified by an
   off-host probe.
2. No ingress route exposes MCP or REST beyond the internal hostname;
   whitelist-source-range is narrowed from all RFC1918 to the actual client
   CIDRs, and the absence of auth is documented on the ingress object.
3. Sandman stores no credential that grants control-plane, cluster,
   registry-push, or long-lived cloud access. Today's litellm and typesafe
   keys qualify; a future registry credential does not.
4. Secret store and job mounts are 0600/0700; the backup endpoint no longer
   serves secret material unauthenticated; the daemon does not inherit
   secret-bearing environment into transforms.
5. AX/ATE egress policies cannot reach 4242/9595. Any widening to all-port
   cleartext egress re-opens the fabric to autonomous agents.
6. A mutation audit trail exists (at minimum: op, source IP, timestamp,
   status), so misuse can be detected even if it cannot be attributed to a
   principal.
7. Still exactly one producing team. The moment a second team or program
   writes pipelines/secrets, condition 7 fails and tenancy becomes required.

### Status tracking

- Condition 1: implementation support landed as a reviewable host script
  and runbook; enforcement is an operational step and must be verified with
  off-host probes before relying on it. Kubernetes hostNetwork bypass is
  documented.
- Condition 2: external ingress configuration, outside this repository.
- Conditions 3 and 4: Basic Auth gates the HTTP surface, and the secret store,
  job mounts, backup exclusion (secret store and per-job mount copies are
  omitted regardless of auth), and process-runner env isolation are now
  implemented. Condition 3 still requires an operational audit of which
  long-lived credentials live in Sandman.
- Condition 5: external AX/ATE egress policy.
- Condition 6: mutation and security audit are implemented (mutation audit
  carries actor/scope/decision attribution where auth/identity is wired;
  security audit is value-free); verify the live audit files on the daemon
  host and note that best-effort audit does not protect against host root.
- Condition 7: true for the current single-team workload.

If any condition fails, stop treating the LAN as the security boundary and
complete the deferred work below before continuing with production data.

## P0/P1 scope of the deferral

P0 (must hold before production data):

- secret hygiene: 0600/0700 store and job mounts, backup redaction,
  transform environment isolation;
- peer-only firewall/CNI rules for 4242 and 9595, verified off-host;
- optional HTTP Basic Auth on the HTTP surface (implemented) with secrets
  supplied out of band;
- non-root daemon service account and state-directory ownership, with
  rollback documented.

P1 (required before the fabric can be considered trusted beyond the
current LAN):

- authenticated worker join and `/exec` (worker token), so a reachable
  worker is not automatically an open executor — implemented as an optional
  shared bearer secret (`SANDMAN_WORKER_TOKEN`, default off); it raises the
  bar but is not per-worker identity or mTLS;
- mutation audit log (op, source IP, timestamp, status) plus bounded security
  audit and actor attribution where auth/identity is wired;
- explicit ingress/egress policy for MCP/REST and agent networks;
- continued secret-at-rest verification and backup tests.

P2: this document, the runbook, and operational hardening guidance.

## When full RBAC/tenancy becomes required

Full identity, RBAC, and tenancy are required as soon as any of these is
true (condition 7 failing is sufficient on its own):

- a second team, program, or external party writes pipelines or secrets;
- any user or service other than the current trusted operator role needs
  differentiated access (read-only, job-submit, admin, per-project);
- the daemon or a worker is exposed outside the private LAN, or ingress is
  widened beyond the named client CIDRs;
- workers are supplied by an untrusted party, run on shared infrastructure,
  or the docker socket is not effectively controlled by the operator;
- regulated, customer, or cross-team confidential data is processed;
- audit must attribute an action to a principal rather than only detect it;
- the deployment becomes multi-cluster or multi-tenant.

Until then, the security boundary is the set of peer CIDRs, the private
network, and the operational discipline in `deploy/ops/README.md` — not the
optional Basic Auth password, the bounded/partial `rbac` slice, and certainly
not the non-root unit alone. The bounded identity/session/OIDC slice does not
by itself satisfy this trigger: complete route authorization, TLS termination,
worker identity, and security qualification remain required before production
multi-user/multi-tenant claims
([../feature-boundaries.md](../architecture/feature-boundaries.md#identity-and-access)).
