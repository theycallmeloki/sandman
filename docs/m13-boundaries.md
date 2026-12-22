# M13 identity, security, replication, federation, and capacity boundaries

Status: **current boundary record** (documentation only; no runtime, schema,
API, state, qualification-level, or milestone changes). Date: 2026-12-21.
Evidence baseline: repository tree at commit `acf9561` plus the checked-in
M11/M12/M13/M14 evidence cited below.

This record consolidates what is **implemented today** against the proposed
M13 designs. It does not implement a deferred item, promote a qualification
level, or replace the [threat model](security/sandman-threat-model.md), the
[M13 ranking](m13-expansion-ranking.md#decision-summary), or any ADR.

Related: [security/sandman-threat-model.md](security/sandman-threat-model.md),
[security/public-private-boundary.md](security/public-private-boundary.md),
[workspace-model.md](workspace-model.md),
[architecture-runjob.md](architecture-runjob.md),
[correctness-invariants.md](correctness-invariants.md),
[ADR 0013](adr/0013-workspace-environments.md#6-rbac-boundary),
[ADR 0014](adr/0014-transfer-and-locality-decision.md#decision-gate-summary),
[m13-identity-access-design.md](m13-identity-access-design.md),
[m13-approvals-risk-gates-design.md](m13-approvals-risk-gates-design.md),
[m13-shared-object-storage-design.md](m13-shared-object-storage-design.md),
[m13-dataset-replication-design.md](m13-dataset-replication-design.md),
[m13-federated-execution-design.md](m13-federated-execution-design.md),
[m13-capacity-scheduling-design.md](m13-capacity-scheduling-design.md),
[qualification-matrix.md](qualification-matrix.md#summary),
[qualification-evidence.md](qualification-evidence.md#explicit-limitations).

## At a glance

| Area | Implemented today | Deferred / design-only |
| --- | --- | --- |
| Identity and access | One optional global HTTP Basic Auth credential on the HTTP surface; optional shared fleet worker token; workspace/environment ownership as an operational scope; write-only secret store. | Per-principal identity, roles, scoped tokens, OIDC, deny-by-default authorization, 401/403/404 boundary, `workspaces/access.json`, `identity/` state, principal audit attribution ([ADR 0015](m13-identity-access-design.md)). |
| Approvals and risk gates | Same-repository branch-CAS promotion/rollback with validation policy, quality/quarantine gates, expected-head/plan pins, idempotency, immutable audit manifest, bounded audited override, and rollback evidence checks. | Runtime risk gates and principal-bound durable quorum approval stages; approval state root; `approvals_require_identity` fail-closed policy ([approvals design](m13-approvals-risk-gates-design.md)). |
| Shared object storage | Authoritative local CAS, verified control-plane streaming, optional verified worker cache (disabled by default, 1 GiB default cap), locality scheduling (`placement-policy-v1`), source-only object-store connectors. | Shared read-only object mirror, worker-to-worker digest reads, new peer listener/credentials; gated by [ADR 0014](adr/0014-transfer-and-locality-decision.md#decision-gate-summary). |
| Cross-installation replication | Single control plane; same-repository promotion CAS only; single-installation backup/restore; single-daemon event bus; static worker `peers` attachment file; **bounded selected pull replication path** (installation keys, pinned peers, signed manifests, scoped grants, replica namespace, provenance sidecars, explicit materialization, conflict/tombstone reporting) under [`dataset-replication.md`](dataset-replication.md). | Full design activation/qualification, per-principal identity/RBAC, key rotation chains, request signing/mTLS, object-store bundle transport, multi-hop trust, automatic source-assessment trust, WAN/outage qualification ([replication design](m13-dataset-replication-design.md)). |
| Federated execution | Workers attach to one control plane; deterministic placement, leases, drain, capabilities, optional shared token; remote dispatch over plaintext HTTP to worker `/exec`; secret file mounts remain control-plane-local. | Per-installation/per-worker identity, mTLS/trust tiers, grants/offers, federation hard gates, fenced leases, remote secret policy, multi-host qualification ([federation design](m13-federated-execution-design.md)). |
| Capacity management | Pure point-in-time `capacity report` (`trend: unknown: no historical samples`, `trend.history` missing), quotas/admission, disk-pressure state machine, placement explain, worker/cache/GPU inventory. | Capacity history store, forecast/diagnosis, opt-in `placement-policy-v2` (design only); autoscaling, provisioning, capacity federation, external metrics, forecast-driven admission (deferred). |

## Current trust boundaries

The deployment shape is unchanged: one authoritative control plane state
directory, a single producing team, and workers that attach to one control
plane on a private LAN. The operative boundary remains the seven deferral
conditions and triggers in [security/sandman-threat-model.md](security/sandman-threat-model.md#the-seven-deferral-conditions-2026-11-24-memo).

| Boundary | What crosses | Current control in this tree | Residual / non-claim |
| --- | --- | --- | --- |
| Operator/browser/CLI → daemon HTTP API, MCP, dashboard | Requests, credentials, job/repo data | One optional global HTTP Basic Auth credential pair covers the HTTP mux, including worker registration when configured; disabled by default; constant-time comparison; uniform `401` ([auth.go](../auth.go), [api.go](../api.go)). | One trusted operator role only: no principals, roles, scoped tokens, OIDC, 403/404 boundary, or principal attribution. No TLS; credentials and payloads are readable on-path. |
| Non-HTTP text protocol on 4242 | Fleet commands (`HELLO`/`STATS`/`RUN`) | Routed outside the HTTP handler; relies on the peer-only host firewall ([deploy/ops/README.md](../deploy/ops/README.md)). | Outside HTTP Basic Auth and the worker token; no TLS; a LAN peer can still speak the protocol. |
| Worker → daemon (`/api/v1/hosts`, `/hosts/cache`, `/objects/{sha}`, heartbeats) | Worker join/cache report/input downloads | HTTP Basic Auth when configured, plus optional shared `SANDMAN_WORKER_TOKEN` gate on host registration, cache report, and object download ([workertoken.go](../workertoken.go), [cache_report.go](../cache_report.go), [api_stream_download.go](../api_stream_download.go)). | One shared fleet secret, not per-worker identity; default off; a worker is not a workspace principal; no TLS. |
| Daemon → worker (`POST /exec`, `/service` on 9595) | Job payloads, input files, env, logs | Worker `/exec` requires the optional shared worker token; the worker port multiplexes HTTP and the text protocol; calls are plaintext HTTP ([worker.go](../worker.go)). | No caller authentication when the token is unset; no TLS/mTLS/per-worker identity; worker `/service` has no token check; secret **env** bindings travel in `execRequest.Env` in cleartext; secret **file** mounts stay control-plane-local. |
| Worker → host / Docker socket | Privileged container execution, dockerd-in-Docker, `hostNetwork`, hostPath | Service user socket group; container isolation and process environment allowlist. | Docker socket is root-equivalent; privileged/`hostNetwork` worker pods bypass Pod NetworkPolicy; no tenant isolation. |
| Daemon state, backup, restore | State files, archives, reset/GC | Secret store and job secret mounts use 0700/0600 and are excluded from backups ([secretfs.go](../secretfs.go), [backup.go](../backup.go)); mutation audit is append-only and value-free. | No `identity/`, `approvals/`, or `capacity/` state roots; workspace ownership is scope, not access control; host root/daemon user can read state; backups contain all non-secret state; audit is best-effort and has no principal attribution. |
| Outbound connectors/events/webhooks | Source reads, event payloads, webhook calls | Secret references only, redaction, validated URL/SSRF rules for source connectors; durable event payload redaction. | Admin can target arbitrary reachable hosts; plain `http://` webhooks send credentials in cleartext; no workspace authorization. |
| Future boundaries (not production-qualified) | Shared-store/peer reads, full cross-installation replication activation, federated leases, peer listener ports | Bounded selected pull replication path with scoped peer grants and pinned signed manifests; shared-store/federation design contracts only; default-off peer links. | Full activation requires identity/RBAC, authenticated transport/pinned keys, rotation/revocation process, scoped credentials, firewall/peer rules, threat-model updates, and qualification ([dataset-replication.md](dataset-replication.md)). |

## Identity and access

**Implemented today.**

- Optional global HTTP Basic Auth on the HTTP surface (JSON API, MCP,
  embedded dashboard, and worker registration when configured) with one
  trusted operator role; auth-disabled is the trusted-LAN default
  ([auth.go](../auth.go), [api.go](../api.go),
  [workspace-model.md](workspace-model.md#identity-rbac-and-multi-tenancy-boundary)).
- Optional shared `SANDMAN_WORKER_TOKEN` (`X-Sandman-Worker-Token` or Bearer)
  gates host registration/heartbeat, host cache reports, CAS object downloads,
  and direct worker `/exec`; it is one fleet-wide bearer value, constant-time
  compared, never echoed ([workertoken.go](../workertoken.go)).
- Workspace/environment records and exclusive repository/pipeline/deployment
  ownership are implemented as operational scope for policy, quotas,
  retention, health, and conflict prevention—not authorization
  ([workspace-model.md](workspace-model.md#identity-rbac-and-multi-tenancy-boundary),
  [state-ownership.md](state-ownership.md#daemon-state-directory-state)).
- The secret store is global and write-only: inspection returns only name,
  type, and creation time; values are never returned, use 0700/0600, and are
  excluded from backups ([secretfs.go](../secretfs.go),
  [backup.go](../backup.go)).
- Mutation audit records operation, method, path, source IP, status, and
  duration; it has no principal, workspace, environment, or project fields
  ([sandman-threat-model.md](security/sandman-threat-model.md#principal-risks)).

**Deferred / design-only.**

- [ADR 0013 §6](adr/0013-workspace-environments.md#6-rbac-boundary) and the
  proposed [ADR 0015](m13-identity-access-design.md#summary-and-decision)
  design explicit auth modes (`disabled`, `legacy-basic`, `rbac`), OIDC
  interactive identity, hashed/scoped service tokens, bounded workspace and
  instance roles, deny-by-default authorization, `401`/`403`/`404` semantics,
  cross-workspace denial, `workspaces/access.json`, an `identity/` state root,
  a security audit stream, and audit actor/scope fields.
- None of that is implemented: there are no users/principals/roles, scoped
  tokens, OIDC integration, 403 permission errors, cross-workspace denial,
  `/access` endpoint, or access state. `internal/stateinventory` declares
  `workspaces` ownership but no `identity/` root
  ([registry.go](../internal/stateinventory/registry.go)).
- M13 keeps identity/project-scoped access **deferred** as the first
  prerequisite for approvals, replication, and federation
  ([ranking §2](m13-expansion-ranking.md#2-deferred-identity--project-scoped-access)).

**Boundary and non-claims.** Workspace authorization, once designed and
implemented, is **not** physical multi-tenant isolation: same daemon process,
disk, worker fleet, Docker socket/root authority, host logs, and network.
Roles gate operations, not data exfiltration by an authorized editor/operator
or by a privileged transform/worker. ADR 0015 explicitly does not add TLS,
mTLS, per-worker identity, text-protocol auth, worker `/exec` auth beyond the
existing shared token, trusted-header auth in v1, cross-daemon federation,
replication, shared storage, runtime approvals, or billing
([non-claims](m13-identity-access-design.md#non-claims-and-non-goals)).

**Residual risks.** Single-principal/global daemon credential; shared fleet
secret; no TLS; plaintext credentials/payloads and secret env values on-path;
Docker-socket/privileged-worker/hostNetwork root equivalence; host root can
read state and backups; audit cannot attribute an action to a principal.
Enabling partial auth without full semantics risks false isolation
([risks](m13-identity-access-design.md#risks-and-mitigations)).

**Activation trigger and owners.** Any failure of the seven deferral
conditions / any trigger in
[when full RBAC/tenancy becomes required](security/sandman-threat-model.md#when-full-rbactenancy-becomes-required):
second team/external writer, differentiated access, daemon/worker exposed
beyond the private LAN, untrusted/shared workers, regulated/cross-team data,
principal-level audit attribution, or multi-cluster/multi-tenant deployment.
Owners: security reviewer/owner + release owner + architecture owner
([decision record](m13-identity-access-design.md#decision-record-and-owner-roles)).

## Approvals and risk gates

**Implemented today.**

- Promotion and rollback are same-repository branch CAS only; cross-repository
  promotion is refused with `promotion_cross_repo_unsupported`
  ([promotion.md](promotion.md#errors),
  [api_promote_plan.go](../api_promote_plan.go)).
- Existing stage gates enforce production eligibility: `require` validation
  policy floor, producer/revision-assessment eligibility, quality/quarantine
  evidence, expected-head/plan pins, deterministic idempotency and
  reconciliation, immutable promotion audit manifests, bounded audited
  override gated by destination `allowOverride`, and rollback restore-evidence
  checks ([promotion.md](promotion.md#apply-a-promotion),
  [promotion.md](promotion.md#workspace-environment-promotion-policy),
  [promotion.md](promotion.md#audit-manifest-and-persistence)).
- The exceptional override is caller-supplied `{actor, reason}` text recorded
  in plan/audit; `actor` is **not** an authenticated principal
  ([promotion.md](promotion.md)).

**Deferred / design-only.**

- The proposed [multi-stage approvals and risk gates design](m13-approvals-risk-gates-design.md#decision-summary)
  adds deterministic blocking risk gates and ordered, destination-scoped,
  durable quorum approval stages bound to authenticated principals, policy,
  evidence, and plan hashes; policy lives under destination environment
  `policies.promotion`; approval records would live in a new `approvals` state
  root (or under `promotions/`).
- Not implemented: there is no approval workflow, approval API/state/root, or
  `approval.*` event type in this tree. Principal-bound stages must fail
  closed with `approvals_require_identity` until identity/RBAC exists; the
  caller-supplied override actor must never satisfy an approval
  ([hard prerequisite](m13-approvals-risk-gates-design.md#dependency-on-project-scoped-identity-hard-prerequisite)).
- Automated risk gates (deterministic plan-evidence blocks) are exempt from
  the identity prerequisite but are also design-only here.

**Boundary and non-claims.** Approvals are not a substitute for RBAC and
cannot weaken CAS, validation policy, quality/quarantine, `allowOverride`,
rollback evidence, or idempotency. No cross-repository, cross-environment,
cross-workspace, or cross-daemon approval token exists; the event bus and
webhooks are never approval authority; self-approval and using
`override.actor` as approver are explicitly non-goals
([non-goals](m13-approvals-risk-gates-design.md#non-goals)).

**Residual risks.** With one global credential and no principal attribution,
any recorded approval would be forgeable or meaningless; stage approvals
remain in release/operator tickets (role owners, not a runtime approver
store). Duplicating existing gates could create bypass paths or approval
bottlenecks; TOCTOU, stale/tampered evidence, and quorum-bypass risks are
addressed only by the proposed design
([risks](m13-approvals-risk-gates-design.md#risks-and-mitigations)).

**Activation trigger and owners.** A product requirement for recorded
per-stage approver decisions (e.g. multi-team or regulated promotion
governance) or repeated operator errors existing gates cannot prevent, after
identity/RBAC is available. Owners: release owner + data owner + pipeline
owner, with architecture owner review
([ranking §3](m13-expansion-ranking.md#3-deferred-multi-stage-approvals)).

## Shared object storage and worker transfer

**Implemented today.**

- Authoritative objects remain in the control plane's local content-addressed
  store (`repos/.objects/<aa>/<rest>`); streaming workers fetch from
  `GET /api/v1/objects/{sha}` with fixed 64 KiB buffers, per-part/full SHA-256
  and exact-size verification, and atomic publication; legacy inline shipping
  remains a fallback ([store.go](../internal/store/store.go),
  [api_stream_download.go](../api_stream_download.go)).
- Worker input cache is disabled unless a directory is configured; default cap
  is 1 GiB; objects are verified on every read, corruption is treated as a
  miss, entries evict by age/LRU, and workers report only digests/counters
  ([worker-cache.md](worker-cache.md#configuration),
  [cache.go](../internal/cache/cache.go)).
- Locality scheduling (`placement-policy-v1`, opt-in `placement-policy-v2`
  predictive headroom, and opt-in `placement-policy-v3` modeled transfer cost
  paths) uses cached bytes, transfer estimates, and other bounded factors;
  stale cache/locality/object-store inputs never earn optimistic credit; hints
  never relax hard constraints and modeled savings are labeled non-observations
  ([worker-placement.md](worker-placement.md#opt-in-locality-aware-scheduling-and-transfer-cost-model-v3)).
- The cloud/object-store connector abstraction is **source-only**:
  `ObjectClient` exposes list/open/close and stages verified bytes into local
  CAS; there is no write/put/delete destination API and no shared input store
  backend ([objectstore.go](../internal/connectors/objectstore.go)).

**Deferred / design-only.**

- The proposed [shared distributed object storage design](m13-shared-object-storage-design.md#decision-summary)
  adds two default-off, capability-negotiated read transports: a read-only
  shared-store mirror (daemon-only writer) and worker-to-worker digest reads
  via a control-plane-brokered peer directory. Both keep control-plane
  streaming as authority and fallback; digest/size verification is
  unconditional.
- Gated by all [ADR 0014 decision gates](adr/0014-transfer-and-locality-decision.md#decision-gate-summary):
  measured multi-host bottleneck, qualified full-scale transfer evidence, and
  accepted operational/security review of read credentials, GC read leases,
  outage fallback, and any new transport/security boundary; worker-to-worker
  also requires per-worker identity/mTLS and measured warm-cache overlap.
- Not implemented: no mirror writer, shared-store read path, peer listener,
  capability negotiation, or new credentials.

**Trust boundary and non-claims.** A shared store gives every participating
worker read access to the mirrored namespace by digest if it holds the
credential; that is acceptable only under the single-team LAN model, and
requires identity/RBAC before multi-team/untrusted/regulated use. Mirror
credentials stay on the control plane; workers get read-only digest-keyed
access; transforms never receive store endpoints/credentials/peer tokens.
Worker-to-worker serving opens a new listener/port not covered by existing
4242/9595 firewall rules, requires peer-only firewall rules and verified
off-host, and uses authenticated peer identity—not merely the shared LAN
token. Non-claims: external store is not authority/backup/cross-installation
replica; no at-rest encryption redesign; no multi-tenant isolation
([trust boundaries](m13-shared-object-storage-design.md#trust-and-authentication-boundaries),
[non-claims](m13-shared-object-storage-design.md#explicit-non-claims)).

**Residual risks.** Current transfer evidence is single-host/loopback smoke
(64 MiB object; 1,000 x 256 B files; scaled 1 GiB materialization) and fault
shims; full 100 GiB object, 1M-file, and 50 GiB / 8 GiB cgroup runs are
unrun; default 1 GiB cache cannot hold a 50 GiB input; fleet cache hit rate
and relay bottleneck are unmeasured. A future read path widens data access
and adds credential, GC/lease-race, fallback, and firewall risks
([risks](m13-shared-object-storage-design.md#risks-and-mitigations)).

**Activation trigger and owners.** All ADR 0014 gates above; owners:
platform-on-call + fleet-on-call + storage-on-call, with security reviewer
review ([ranking §4](m13-expansion-ranking.md#4-deferred-shared-distributed-object-storage)).

## Cross-installation replication

**Implemented today.**

- One authoritative control plane per workspace/state; promotion is
  same-repository CAS only and refuses cross-repository promotion; workspaces
  are local to one control plane ([workspace-model.md](workspace-model.md),
  [promotion.md](promotion.md#errors)).
- The event bus is single-daemon; broker adapters are not a distributed
  broker and cross-daemon global ordering/federation is a non-goal
  ([events.md](events.md), [broker-adapter.md](broker-adapter.md)).
- Backup/restore is single-installation; off-host archive copy and live
  restore are manual/unrun
  ([backup.md](backup.md), [qualification-evidence.md](qualification-evidence.md#explicit-limitations)).
- `<state>/peers` is an operator-edited static **worker attachment** file
  recreated with `sandman attach`; it is not installation identity, peer
  trust, or replication state ([registry.go](../internal/stateinventory/registry.go)).
- A bounded selected replication path is implemented under
  `<state>/replication/`: per-installation Ed25519 identity, out-of-band
  pinned peers, scoped read-only source grants (token hashes only), signed
  immutable export manifests, bounded source pins, origin-qualified replica
  revisions/refs/evidence/tombstones, incremental resumable verified transfer,
  conflict/divergence/rewind reporting, provenance sidecars and explicit local
  materialization, crash-reconciliation journals, quotas/limits, local events,
  HTTP API, and CLI ([dataset-replication.md](dataset-replication.md)).
  State is registered in `internal/stateinventory` (with keys/grants/staging
  excluded from backup) and metadata family v1.

**Deferred / design-only.**

- The proposed [cross-installation replication design](m13-dataset-replication-design.md#summary-and-decision)
  is one-way, single-writer, pull-based immutable-revision replication:
  per-installation identity and Ed25519 signing key, out-of-band pinned peer
  trust, signed manifests, scoped read-only tokens via secret references over
  HTTPS, verified object/evidence transfer, origin-qualified revision identity
  `(originInstallationId, repo, commitId, recordDigest, viewDigest)`, a
  read-only replica namespace, durable cursors/tombstones, and explicit local
  materialization as a new local commit.
- Explicit non-goals: active-active/multi-writer sync, automatic merge/CRDT,
  cross-installation promotion, replicating secrets/jobs/logs/workers/quotas/
  events/backups, using events as transport, backup-as-replication, remote
  erasure guarantees, and auto-trusting remote assessments
  ([non-goals](m13-dataset-replication-design.md#explicit-non-goals-v1)).
- Not implemented / deferred from the full design: automatic key rotation
  overlap chains and revocation propagation, destination request signing/mTLS,
  object-store/offline bundle transport, multi-hop trust delegation,
  automatic source-assessment promotion trust, automatic tombstone purge,
  cross-workspace principal enforcement, and WAN/outage/split-brain
  qualification. The selected path is not a production activation claim.

**Trust boundary and non-claims.** The new boundary is
installation-to-installation over an untrusted/semi-trusted network with a
remote peer as a potentially malicious/compromised party; the existing
trusted-LAN model is insufficient and implementation requires the
threat-model multi-cluster trigger plus identity/RBAC and authenticated
transport. Replicated bytes/evidence are untrusted until digests, structure,
closure, signatures, and local policy verify; signatures prove origin
integrity, not data safety or evaluator correctness. Already-copied data
cannot be recalled; token theft grants read of granted data until revoked;
split-brain is resolved by single-writer origin plus explicit operator action
([security and threat model](m13-dataset-replication-design.md#security-and-threat-model)).

**Residual risks today.** Only the bounded selected pull path is implemented
and it is not production-qualified; single-instance backup/restore is not
disaster replication; `peers`/event bus/webhooks are not replication or
ordering authority. Residual risks include split-brain/divergent heads,
key/token compromise, provenance ID collisions, untrusted evidence treated
as local truth, unbounded replica storage, GC-pin races, and unproven
WAN/scale ([risks](m13-dataset-replication-design.md#risks-and-mitigations)).

**Activation trigger and owners.** A real multi-installation/multi-cluster
deployment after identity/RBAC and an authenticated transport/trust model
exist, plus explicit business requirements for conflict, ordering, retention,
and failure semantics. Owners: release owner + architecture owner + data
owner, with security reviewer review
([activation gate](m13-dataset-replication-design.md#activation-gate-and-next-actions),
[ranking §5](m13-expansion-ranking.md#5-deferred-cross-installation-dataset-replication)).

## Federated execution

**Implemented today.**

- Workers attach to one control plane; the host registry, heartbeat TTL (30 s),
  placements, leases, and drain marks are single-daemon state. `placement-policy-v1`
  applies hard constraints first, then deterministic scoring; unplaceable
  work queues/fails with explicit reasons ([worker-placement.md](worker-placement.md)).
- Remote dispatch builds an `execRequest` containing the job environment,
  pipeline customization env, and **secret env bindings**, and calls the
  worker's `POST http://<worker>/exec` over plaintext HTTP with the optional
  shared worker token ([datum_engine.go](../datum_engine.go),
  [worker.go](../worker.go), [runjob_orchestration.go](../runjob_orchestration.go)).
  Secret **file** mounts stay control-plane-local and are not shipped; shipped
  logs are capped at 16 MiB.
- There is no per-worker identity/mTLS, no caller authentication beyond the
  shared optional token, and no cross-daemon scheduling authority, lease
  fencing, job ownership merge, or remote mutation of origin state
  ([correctness-invariants.md](correctness-invariants.md#8-intentionally-not-promised)).

**Deferred / design-only.**

- The proposed [federated execution design](m13-federated-execution-design.md#decision-summary)
  defines one authority per job (origin), bilateral per-installation and
  per-worker cryptographic identity, explicit trust tiers/grants/offers,
  capability negotiation, federation hard gates before placement scoring,
  leased/fenced/idempotent remote dispatch, verified results, data
  classes/residency, default `secretDeliveryMode: none`, and finite
  two-sided limits.
- Explicit non-goals: cross-installation replication/promotion, shared
  storage/peer transfer, cross-daemon scheduling authority/co-scheduling,
  global event federation, remote origin-state mutation, autoscaling/
  provisioning/billing/marketplace, exactly-once external side effects,
  hardware attestation, public-internet multi-tenant federation, and any
  runtime/qualification claim in this ADR
  ([non-goals](m13-federated-execution-design.md#9-explicit-non-goals)).
- Not implemented as runtime federation: no daemon federation state root,
  live protocol endpoints, or qualified remote execution exists. A bounded,
  opt-in, in-process prototype of selected identity/enrollment, capability,
  placement/refusal, two-sided quota, fenced lease, and reconciliation
  scenarios is documented in [federated-execution-prototype.md](federated-execution-prototype.md);
  it is memory-only, default-off, exposes only a read-only status surface,
  and does not change this deferral or qualification status.

**Trust boundary and residual risks.** The existing remote path makes the
secret risk concrete: secret env values are sent in plaintext `execRequest.Env`
to a remote worker, and `/exec` has no TLS or caller identity beyond the
shared token; a token holder (or any caller when the token is unset) can
submit arbitrary containers, with Docker-socket/`hostNetwork` root
equivalence on that worker. Federation requires authenticated transport,
per-worker identity, default-deny remote secrets, isolation tiers, and
firewall/peer rules; it does not inherit "privileged worker is fine" or treat
workspace ownership as authorization. Residual under the proposed design
still includes malicious valid-content outputs, key theft/operator enrollment
error, clock skew/partition, non-idempotent external side effects, and
provider host compromise ([security](m13-federated-execution-design.md#6-security-and-threat-model),
[secret isolation](m13-federated-execution-design.md#63-secret-isolation-requirements),
[risks](m13-federated-execution-design.md#12-risks-and-open-questions)).

**Activation trigger and owners.** A multi-cluster deployment or
untrusted/shared-worker requirement (threat-model triggers), successful
multi-host qualification on a second physical host/live cluster, and an
accepted identity/worker-auth and cross-daemon scheduling contract. Owners:
platform-on-call + fleet-on-call + security reviewer
([ranking §6](m13-expansion-ranking.md#6-deferred-federated-execution)).

## Capacity management

**Implemented today.**

- `GET /api/v1/capacity` and `/api/v1/capacity/report` expose a pure
  point-in-time `BuildCapacityReport(snapshot, now)` over storage, queue,
  workers/GPU, cache, quota, and disk-pressure state. Forecasts are
  deterministic threshold projections; without historical samples `trend` is
  explicitly `"unknown: no historical samples"` and `trend.history` is always
  listed as missing; missing metrics are never fabricated as healthy zeros
  ([capacity-planning.md](capacity-planning.md#contract),
  [capacity.go](../capacity.go)).
- Durable quotas and reservations under `quotas/` enforce admission across
  fleet → workspace → environment → project → pipeline scopes with `refuse` or
  `queue`, releasing on every terminal path and reconciling on restart
  ([quotas.md](quotas.md#workspace-and-environment-scopes),
  [state-ownership.md](state-ownership.md#daemon-state-directory-state)).
- Opt-in disk-pressure config/state under `diskpressure/` drives hysteresis,
  critical admission pause, and throttled safe reclaim with recorded faults
  ([disk-pressure.md](disk-pressure.md#admission-pause-and-recovery)).
- Placement decisions are deterministic, versioned (`placement-policy-v1`),
  persisted, and explained from stored snapshots
  ([worker-placement.md](worker-placement.md#decision-phases)).
- Capacity responses are ownership-filtered/redacted operational data, **not**
  authorized per principal and **not** tenant-isolated.

**Deferred / design-only.**

- The selected bounded M13 step—[capacity history, deterministic forecast/
  diagnosis, and opt-in predictive placement](m13-capacity-scheduling-design.md#decision-summary)—is
  a **design proposal only**. It would add a declared capacity state root
  under `<state>/capacity/` with bounded sampling/retention/config, additive
  report/history/diagnosis APIs, and an opt-in `placement-policy-v2` headroom
  factor. None of it is implemented: there is no capacity state root or
  history store, and no `placement-policy-v2`.
- Further deferred bets: autoscaling/provisioning, forecast-driven automatic
  admission pause/preemption/reclaim changes, multi-cluster/federated
  capacity, external metrics/TSDB or cost/energy optimizers, worker-reported
  disk/kernel/link telemetry, and identity/RBAC/tenant-specific capacity
  authorization ([single-control-plane scope table](m13-capacity-scheduling-design.md#single-control-plane-scope-versus-deferred-bets)).
- Design non-claims: forecasts are bounded linear projections/advisory
  thresholds, not an SLA or model of seasonality/external load/burst
  arrivals/multi-tenant contention; history is advisory observability whose
  loss affects only forecasts/diagnosis; GPU "utilization" is
  inventory/reservation/allocation based, not kernel utilization; energy/cost
  remain unknown/assumption-based
  ([limitations](m13-capacity-scheduling-design.md#limitations-and-non-claims)).

**Trust boundary and residual risks.** One daemon and its state directory own
one history plane and one registered worker fleet; two installations never
merge, replicate, or federate capacity data, and missing evidence from another
daemon is never guessed. Capacity history never becomes a second admission,
quota, or reservation authority. Current evidence is single-host/loopback,
process-backend, bounded multi-process, or stub-cluster; no live
GPU/Kubernetes/second-host qualification exists; single-sample/tmpfs
benchmark caveats apply. Risks include overclaiming forecasts/autoscaling,
state growth/write amplification, and treating recommendations as admission
policy (all mitigated only by design constraints, not implementation).

**Activation trigger and owners.** The bounded capacity step is selected but
requires a first implementation change with state-inventory root, migration,
strict config, deterministic tests for missing/unknown cases, bounded
measurements, and an operator baseline before any higher qualification claim.
Further bets need their own triggers/designs. Owners: platform-on-call +
storage-on-call; data owner + pipeline owner for workload requirements;
approval per the capacity/quota/disk row in
[third-audit-acceptance.md](third-audit-acceptance.md#owners-and-approvals)
([ranking §1](m13-expansion-ranking.md#1-selected-advanced-capacity-management-bounded-scope)).

## Qualification and single-host limits

These limits constrain every claim in this document and in the M13 designs:

- [qualification-matrix.md](qualification-matrix.md#summary): 23 features
  registered, all with executable evidence, but only 5 at L5 and **0 at L6**;
  highest observed level L5. No design record becomes a feature or raises a
  level.
- `auth-security-secrets` is **L3**, with no independent security
  audit/fuzz/adversarial qualification and L4–L6 gaps
  ([qualification-levels.md](qualification-levels.md),
  [qualification-evidence.md](qualification-evidence.md#explicit-limitations)).
- `worker-fleet-placement-draining` is **L4**; the live `talos-koo-1jr` node
  qualification remains deferred and there is no live-cluster or clean-env
  fleet baseline (stub rollout/rollback only).
- `streaming-transfer-service-spout` is **L4**; full 50 GiB / 8 GiB cgroup
  worker-streaming qualification is unrun, as are the full 100 GiB object and
  1M small-file transfer runs. Recorded transfer evidence is bounded
  single-host loopback smoke and fault fixtures.
- `quotas-notifications` is L4; L5/L6 gaps remain. The five L5 features
  (`dataset-promotion`, `local-project-workflows`, `backup-restore`,
  `recovery-transactions`, `observability-diagnostics`) are bounded to
  recorded clean-environment workflows (six workflows / 15 commands,
  three-sample process-backend loopback artifact E18) with explicit
  manual/stopwatch limits; Docker quickstart, dashboard, live
  restore/off-host copy, live crash/restart, and rollback remain
  manual/unrun.
- **Single host only:** all daemon/CLI, worker, and "distributed" evidence
  used loopback listeners and temporary state on one host; multi-machine
  evidence is multi-process/mixed-version fleet behavior and deterministic
  stub-cluster drills—not a second physical host or live Kubernetes
  ([explicit limitations](qualification-evidence.md#explicit-limitations)).
- The 72-hour/288-cycle multi-day sustained campaign is unrun; bounded
  one-/two-/three-cycle smoke campaigns do not establish multi-day soak,
  throughput, or release qualification
  ([sustained-workload.md](sustained-workload.md#prerequisites-limits-and-non-claims)).
- Benchmark history stops at `v0.3.25`; M6/M14 captures are single-sample on
  near-full ext4 or `/tmp` tmpfs and are not clean-runner release trends
  ([fourth-audit-verification.md](fourth-audit-verification.md#explicit-limitations-and-deferred-items),
  [benchmark-history.md](benchmark-history.md)).

## Explicit non-claims

- No identity, RBAC, project-scoped authorization, or multi-tenant isolation;
  workspaces/environments are ownership and configuration scopes, not tenants
  or security boundaries.
- No TLS/mTLS, per-worker identity, authenticated text protocol, or worker
  endpoint authorization beyond the optional shared worker token; no
  principal-level audit attribution.
- No runtime multi-stage approval workflow, risk-gate engine, or approval
  state; `override.actor` is self-declared text, not an authenticated approver.
- No shared distributed object storage, mirror writer, peer serving/read
  endpoint, or external-store authority/backup; object-store connectors are
  source-only.
- No cross-installation replication, cross-daemon promotion, global event
  ordering/federation, or backup-as-disaster-replication; the static `peers`
  file is worker attachment only.
- No federated execution, remote trust tiers/grants/offers, cross-daemon
  scheduling/leases, or remote secret policy; current remote placement sends
  secret env values in plaintext HTTP and secret file mounts remain local.
- No capacity history/forecast/diagnosis implementation,
  `placement-policy-v2`, autoscaling/provisioning, capacity federation,
  external metrics service, or forecast-driven admission changes; capacity
  reports have no historical trend.
- No qualification promotion, security audit, or production-readiness claim
  from any M13 design; all L6 claims remain unearned and single-host/loopback
  limits apply.
- The operative security boundary remains the seven deferral conditions in
  the [threat model](security/sandman-threat-model.md#the-seven-deferral-conditions-2026-11-24-memo).
  If any condition fails or any trigger fires, stop relying on the LAN
  boundary and complete the deferred work before exposing production data.

## Activation triggers and owners

| Area | Activation trigger | Required prerequisites | Owner roles |
| --- | --- | --- | --- |
| Identity/access | Any threat-model trigger (second team/external writer, differentiated access, exposure beyond private LAN, untrusted/shared workers, regulated/cross-team data, principal audit attribution, multi-cluster/multi-tenant). | ADR 0013 §6 / ADR 0015 contract; scoped hashed tokens; deny-by-default 401/403/404; `workspaces/access.json` + `identity/` state lifecycle; audit actor fields; TLS/worker identity; security review and adversarial qualification. | Security reviewer/owner + release owner + architecture owner. |
| Approvals/risk gates | Recorded per-stage approver requirement or repeated operator errors existing gates cannot prevent, after identity exists. | Identity/principal attribution and roles; durable idempotent approval state with expiry/cancel/audit/backup; additive promotion policy/schema; workflow-invariant and operator tests. | Release owner + data owner + pipeline owner, architecture review. |
| Shared object storage | Satisfies all ADR 0014 gates: measured multi-host bottleneck, qualified full-scale transfer, accepted operational/security review (read credentials, GC read leases, outage fallback, new transport boundary); worker-to-worker also needs per-worker identity/mTLS and measured warm-cache overlap. | Qualification runner/multi-host or WAN measurement; capability negotiation and default-off opt-in; read-only credential/mount/redaction policy; GC lease/fallback semantics; firewall rules for any new listener; updated threat model/state inventory. | Platform-on-call + fleet-on-call + storage-on-call + security reviewer. |
| Cross-installation replication | Real multi-installation/multi-cluster deployment after identity/RBAC and authenticated transport/trust model exist, with business requirements for conflict/ordering/retention/failure semantics. | Per-installation identity/keys, pinned enrollment, scoped read-only tokens, signed manifests, replica namespace, cursors/tombstones/GC, conflict/idempotency contracts, outage/split-brain tests, state inventory/migrations/backups, provenance, security review. | Release owner + architecture owner + data owner + security reviewer. |
| Federated execution | Multi-cluster/untrusted-worker trigger, successful multi-host/live-cluster qualification, accepted identity/worker-auth and cross-daemon scheduling contract. | Per-installation/per-worker identity, mTLS/trust tiers, grants/offers, federation hard gates, leased/fenced dispatch and reconciliation, default-deny remote secrets, data-class limits, threat-model/state/audit updates, live multi-host and adversarial qualification. | Platform-on-call + fleet-on-call + security reviewer. |
| Capacity management | Bounded selected next step only after implementation contract; autoscaling/federation/external metrics each need a separate design and safety case. | State-inventory root + migration + strict config; bounded sampling/retention; deterministic missing/unknown tests; bounded measurements; operator baseline; no change to admission/lease/quota authority. | Platform-on-call + storage-on-call; data owner + pipeline owner for workload requirements. |

This record is re-evaluated when new checked-in evidence satisfies an
activation trigger, or when the threat model, ADR 0013 §6, ADR 0014, the M13
ranking, or a qualification gap changes. Update the relevant contract/ADR,
qualification evidence, and this boundary record together; absence of a new
decision does not approve a deferred bet.
