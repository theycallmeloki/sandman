# Federated workload execution and remote trust/placement policies

Status: Design — design contract for federated workload execution and remote
trust/placement policies (documentation only). No runtime, wire, schema, state,
qualification-level, or milestone changes are included. Implementation is
**deferred and not scheduled** under the expansion ranking and the
threat-model activation triggers below. A bounded in-memory, in-process
fake-peer prototype is documented in
[federated-execution-prototype.md](federated-execution-prototype.md); it
adds no live federation, durable state, network listener, or qualification
and does not change this deferral
([feature-boundaries.md](feature-boundaries.md#federated-execution)).

- Date: 2026-12-21
- Scope: Federated workload execution and remote trust/placement policies
  design.
- Evidence baseline: repository tree at `7e45a3d`, plus the checked-in
  qualification, design, ranking, and benchmark documents and tests cited throughout.
- Related:
  [`expansion-priorities.md`](expansion-priorities.md),
  [`security/sandman-threat-model.md`](../concepts/sandman-threat-model.md),
  [`ADR 0006`](../adr/0006-worker-placement-scoring.md),
  [`ADR 0014`](../adr/0014-transfer-and-locality-decision.md),
  [`ADR 0013`](../adr/0013-workspace-environments.md),
  [`ADR 0012`](../adr/0012-event-bus.md),
  [`ADR 0008`](../adr/0008-source-connectors.md),
  [`worker-placement.md`](../operations/worker-placement.md),
  [`worker-draining.md`](../operations/worker-draining.md),
  [`worker-cache.md`](../reference/worker-cache.md),
  [`capabilities.md`](../reference/capabilities.md),
  [`quotas.md`](../operations/quotas.md),
  [`deadlines.md`](../reference/deadlines.md),
  [`correctness-invariants.md`](correctness-invariants.md),
  [`architecture-runjob.md`](architecture-runjob.md),
  [`state-ownership.md`](../operations/state-ownership.md),
  [`backup.md`](../operations/backup.md),
  [`storage-retention.md`](../operations/storage-retention.md),
  [`workspace-model.md`](../concepts/workspace-model.md),
  [`reference-document-intelligence.md`](../guides/reference-document-intelligence.md),
  [`qualification-evidence.md`](../contributing/qualification-evidence.md),
  [`qualification-matrix.md`](../contributing/qualification-matrix.md),
  [archived scope and deferrals record](../audits/archive/fourth/scope-and-deferrals.md),
  [`../deploy/k8s/README.md`](../../deploy/k8s/README.md),
  [`../deploy/k8s/networkpolicy.yaml`](../../deploy/k8s/networkpolicy.yaml),
  [`../deploy/ops/README.md`](../../deploy/ops/README.md)

## Decision summary

This record defines the design for **federated workload execution**: allowing
an originating Sandman control plane (an "installation") to dispatch datums to
workers that it does not own or operate, including workers belonging to
another Sandman installation or to an untrusted/shared provider. It defines
the trust boundaries, per-installation and per-worker identity, capability
negotiation, placement and quota semantics, remote dispatch/lease/heartbeat
and reconciliation behavior, data locality/transfer rules, secret isolation,
bounded resource limits, compatibility, and explicit non-goals.

The design is bounded and deliberately does **not** approve implementation.
The expansion ranking keeps federated execution deferred until its activation
triggers and prerequisites are met
([`expansion-priorities.md`](expansion-priorities.md), "Deferred:
Federated execution"). This ADR supplies the contract to evaluate when those
triggers fire.

Core decisions:

1. **One authority per job.** The originating installation remains the sole
   authority for the job record, immutable execution plan, input bindings,
   attempt state, output verification, commit/publication ordering, quality
   evidence, and quotas. A remote worker or provider installation is a leased
   executor only. There is no shared or co-equal scheduling authority, no
   cross-installation state merge, and no remote ownership of repositories,
   refs, commits, or promotions.
2. **Bilateral, cryptographic identity replaces the shared fleet secret for
   federation.** Federation requires per-installation identity and
   per-worker/principal identity, mutual authentication, and explicit bounded
   authorization grants and provider offers. The existing optional shared
   `SANDMAN_WORKER_TOKEN` is a local-fleet convenience, not federation
   identity, and must not be used as the trust basis for remote execution
   ([`workertoken.go`](../../workertoken.go),
   [`security/sandman-threat-model.md`](../concepts/sandman-threat-model.md)).
3. **Federation is a versioned hard-gate layer before placement scoring.**
   Trust, grant/offer, tenant/data-class/residency, capability, isolation,
   sandbox, GPU, liveness, capacity, transfer-bound, and quota checks run
   before `placement-policy-v1` scoring. Overrides and pins cannot relax a
   federation gate. Federated placement is explicit opt-in; an unplaceable
   federated job queues/fails with a deterministic reason and is never
   silently downgraded to local or to a weaker trust tier.
4. **Leased, fenced, idempotent remote dispatch.** Every remote attempt is
   bound to a lease with a monotonic fencing token. Lease expiry and fencing
   prevent stale or duplicate execution from being accepted. Unknown attempt
   outcomes settle deterministically and are **not** automatically retried
   in a way that could double-execute side effects unless an explicit
   at-least-once policy is configured.
5. **Data movement remains origin-mediated and content-verified.** Federated
   execution uses the existing control-plane streaming path, SHA-256 and size
   verification, atomic publication, and optional rebuildable worker cache.
   It does not introduce shared distributed object storage or
   worker-to-worker transfer before the ADR 0014 gates are met, and it adds
   explicit data-class, residency, minimization, and transfer bounds.
6. **Secrets default to denied on remote workers.** The current remote
   dispatch path includes secret *env* values in `execRequest.Env` over
   plaintext HTTP, while secret *file* mounts stay control-plane-local
   ([`datum_engine.go`](../../datum_engine.go),
   [`runjob_orchestration.go`](../../runjob_orchestration.go)). Federation must
   not ship secrets to an untrusted worker until authenticated transport,
   explicit per-secret policy, scoped delivery, and audit exist.
7. **Additive compatibility.** Legacy local workers, the existing `execRequest`
   contract, `placement-policy-v1` local decisions, and the default-off
   feature posture are unchanged. Any federation state is a declared state root
   with migration, backup/restore exclusions for keys, retention, reset, and
   deep-check coverage planned before implementation.
8. **Bounded and qualified before claiming.** All remote limits are finite and
   enforced independently by origin and provider. Federation requires
   multi-host/live-cluster and adversarial security qualification; current
   evidence is single-host/loopback/stub and does not qualify it.

## Context and evidence baseline

### What exists today

| Area | Current contract and evidence |
| --- | --- |
| Scheduler and placement | Deterministic `placement-policy-v1`: hard constraints and overrides first (drain/disable, liveness, health, labels, GPU count, known capacity fit, required affinity, `avoidHosts`, host pin), then integer scoring on load (250), cached bytes (250), transfer estimate (150), queue delay (150), history (100), health (50), and soft affinity (50). Stale/unknown inputs are explicit. Decisions are persisted on the job and explained from the stored snapshot. Scoring is split across [`placement_model.go`](../../placement_model.go), [`placement_policy.go`](../../placement_policy.go), [`placement_host.go`](../../placement_host.go), [`placement_eligibility.go`](../../placement_eligibility.go), [`placement_factors.go`](../../placement_factors.go), [`placement_predict.go`](../../placement_predict.go), [`locality_cost.go`](../../locality_cost.go), [`placement_tiebreak.go`](../../placement_tiebreak.go), [`placement_explain_refusal.go`](../../placement_explain_refusal.go), and [`placement_score.go`](../../placement_score.go) ([`worker-placement.md`](../operations/worker-placement.md), [`ADR 0006`](../adr/0006-worker-placement-scoring.md)). |
| Host registry and leases | Registered hosts, GPU indices, and scored placement leases are **in-memory** in `hostRegistry`; the heartbeat TTL is 30 s; leases reserve CPU/memory/disk/GPU/slot and are released once on settlement ([`hosts.go`](../../hosts.go), [`placement_score.go`](../../placement_score.go), [`placement_policy.go`](../../placement_policy.go)). A worker loss fails the attempt and releases the lease; a daemon restart leaves no orphan running job (`TestWorkerLossReleasesLeaseAndRestartHasNoOrphanRunningState`, [`shutdown_test.go`](../../shutdown_test.go)). |
| Worker capabilities and GPU | Registration negotiates `version`, `protocol`, and additive capability strings. Legacy protocol 0 is accepted with a warning; incompatible protocol/major version is refused with HTTP 426 before registry mutation. Workers advertise `streamInputs`, `inputCache`, `execStream`, `serviceStream`, `hostCacheReport`, and `workerToken`; daemon capabilities add `hostDrain`, `workerDrain`, `backupSchedules`, and `backfillChunking`. Unknown strings are preserved but enable nothing ([`capabilities.md`](../reference/capabilities.md), [`capabilities.go`](../../capabilities.go)). GPU capacity is advertised as concrete device indices; placement allocates exactly the requested indices, never "all GPUs" ([`hosts.go`](../../hosts.go), [`worker-placement.md`](../operations/worker-placement.md)). |
| Worker draining | Drain marks are durable (`health/worker-drains.json`), exclude a host before scoring/pins, let in-flight leases finish, and support bounded timeout/cancel policies. Undrain restores placement ([`worker-draining.md`](../operations/worker-draining.md)). |
| Quotas and admission | Durable config/reservations under `quotas/` enforce fleet → workspace → environment → project → pipeline scopes for CPU, memory, disk, concurrency, and GPUs with `refuse` or `queue` admission. Reservations release on every terminal path and reconcile on restart ([`quotas.md`](../operations/quotas.md)). Accounting is single-control-plane. |
| Input transfer and cache | Inputs move worker ← control plane over HTTP streaming `/api/v1/objects/<digest>` with 64 KiB buffers, per-part/full SHA-256 and size verification, atomic publication, and a rebuildable local worker cache (default disabled, 1 GiB default cap). Cache hints and `cacheRef` are advisory with full reship fallback ([`worker-cache.md`](../reference/worker-cache.md), [`streaming-transfer.md`](../contributing/streaming-transfer.md), [`ADR 0014`](../adr/0014-transfer-and-locality-decision.md)). |
| Remote dispatch and secrets | `runRemoteAttempt` builds `execRequest` with `Env` including pipeline customization and secret env bindings, ships input sides, calls worker `POST /exec`, and records the worker-observed image digest. Secret file mounts stay control-plane-local and are deliberately not shipped. The exec call is bounded by `DatumTimeout` or a 1 hour cap; shipped logs are capped at 16 MiB ([`datum_engine.go`](../../datum_engine.go), [`worker.go`](../../worker.go)). |
| Security baseline | Single-team trusted LAN with explicit auth modes: optional HTTP Basic Auth, an opt-in bounded `rbac`/session/OIDC slice with partial route authorization, optional shared `SANDMAN_WORKER_TOKEN`; no TLS by default; no per-worker identity/mTLS; no complete RBAC/tenancy; workspace/environment ownership is a scope, not an authorization boundary; mutation/security audit records actor attribution where wired; `/exec` is token-gated at most, over cleartext ([`security/sandman-threat-model.md`](../concepts/sandman-threat-model.md), [`workspace-model.md`](../concepts/workspace-model.md), [`feature-boundaries.md`](feature-boundaries.md#identity-and-access)). |
| Network posture | `deploy/k8s/networkpolicy.yaml` denies ingress in the `sandman` namespace and allows only TCP 80 to the hook, and explicitly does not cover `hostNetwork: true` privileged worker pods. Worker 9595 is protected only by an init-container nftables rule or host firewall; 4242 is peer-CIDR restricted by host rule ([`../deploy/k8s/README.md`](../../deploy/k8s/README.md), [`../deploy/ops/README.md`](../../deploy/ops/README.md)). |
| Persistence, backup, retention | Every top-level state root must be declared in `internal/stateinventory`; backups are single-installation and exclude secrets; restore is manual; retention/GC and reset are registry-driven ([`state-ownership.md`](../operations/state-ownership.md), [`backup.md`](../operations/backup.md), [`storage-retention.md`](../operations/storage-retention.md)). |
| Correctness boundaries | Locks are in-process daemon locks, not cross-daemon or cross-repo; there is no cross-daemon coordination or cross-repo/cross-daemon atomicity ([`correctness-invariants.md`](correctness-invariants.md)). The event bus explicitly excludes cross-daemon federation/ordering ([`ADR 0012`](../adr/0012-event-bus.md)); broker adapters are not a distributed broker. |
| Reference workload and evidence | The document-intelligence reference uses CPU/GPU/serve placement labels on one control plane and leaves missing GPU workers queued/unplaced rather than falling back; it excludes multi-tenant authz and cross-daemon coordination ([`reference-document-intelligence.md`](../guides/reference-document-intelligence.md) sections 5 and 11). Qualification evidence is single-host/loopback/multi-process and stub-cluster; worker fleet is L4, auth is L3 with no independent adversarial audit, L6 is unearned, and the live `worker-1` node remains deferred ([`qualification-evidence.md`](../contributing/qualification-evidence.md), [`qualification-matrix.md`](../contributing/qualification-matrix.md), [archived scope and deferrals record](../audits/archive/fourth/scope-and-deferrals.md)). Transfer evidence is bounded smoke/fault/scaled; 100 GiB object, 1M-file, and 50 GiB/8 GiB runs are unrun ([`benchmarks.md`](../contributing/benchmarks.md), [`streaming-transfer.md`](../contributing/streaming-transfer.md), [`ADR 0014`](../adr/0014-transfer-and-locality-decision.md)). |

### What is missing for federation

- No cross-installation or cross-daemon authority, identity, scheduling,
  lease, or failure contract ([`correctness-invariants.md`](correctness-invariants.md),
  [`expansion-priorities.md`](expansion-priorities.md)).
- No per-worker or per-installation identity: the worker token is one shared
  fleet bearer secret, worker `/exec` has no per-caller authorization, and
  there is no TLS ([`security/sandman-threat-model.md`](../concepts/sandman-threat-model.md),
  [`workertoken.go`](../../workertoken.go)).
- No complete tenant/principal authorization. The bounded opt-in `rbac` slice
  covers local principals, scoped role bindings, and partial route
  authorization, but workspace/environment ownership still does not isolate
  data, secrets, jobs, workers, networks, or storage; the bounded in-memory
  federation prototype has fake-peer enrollment/grants only
  ([`workspace-model.md`](../concepts/workspace-model.md),
  [`feature-boundaries.md`](feature-boundaries.md#federated-execution),
  [`federated-execution-prototype.md`](federated-execution-prototype.md)).
- No multi-installation quota accounting, backup, event delivery, or
  promotion ([`quotas.md`](../operations/quotas.md), [`backup.md`](../operations/backup.md),
  [`ADR 0012`](../adr/0012-event-bus.md), [`expansion-priorities.md`](expansion-priorities.md)).
- No multi-host/live-cluster qualification or independent security audit
  ([`qualification-evidence.md`](../contributing/qualification-evidence.md),
  [`qualification-matrix.md`](../contributing/qualification-matrix.md),
  [archived scope and deferrals record](../audits/archive/fourth/scope-and-deferrals.md)).

### Assumptions (design-time, not facts)

- A1: The originating control plane can reach an authenticated federation
  endpoint on the provider (or its workers) over a private network or a
  mutually authenticated TLS tunnel; public internet exposure is out of
  scope for the first design.
- A2: A provider installation, if used, is an executor broker for its own
  workers and enforces its own local quotas, isolation, and network policy. It
  does not become a second source of job truth.
- A3: Identity keys, certificates, and federation policy are operator-managed
  and recovered through an operator-controlled channel; backup does not make
  private keys portable by default.
- A4: Existing `placement-policy-v1` weights and freshness rules are a stable
  base; federation adds constraints and versioned policy metadata rather than
  silently changing local scoring.
- A5: All numeric limits in sections 1-7 labeled "proposed" are design
  targets for negotiation and bounded qualification, not implemented defaults.

## 1. Federation trust boundaries and identity

### 1.1 Boundaries and trust tiers

| Boundary | What crosses it | Federation control required |
| --- | --- | --- |
| Origin operator/API → origin daemon | Operator/CLI/API control | Existing auth modes plus the bounded/incomplete `rbac` route authorization; complete principal/scoped authorization is required before production federation. Federation grants are origin-side policy records, not workspace ownership labels. |
| Origin → provider control/broker | Lease dispatch, reconciliation, quota/status, revocation | Mutual TLS with per-installation and per-worker/principal identity; signed lease envelopes; explicit grant/offer; scoped endpoints. |
| Origin → worker data plane | Input blobs, outputs, logs, status | Same authenticated channel or a lease-scoped token bound to exact digests and lease; digest/size verification; no broad object-store or API credential. |
| Worker → origin | Heartbeat, lease acceptance/renewal, results, cache report | Per-worker identity; signed/authenticated requests; stale fences rejected; results untrusted until verified. |
| Provider → its workers | Provider-local scheduling, resource limits, isolation | Provider's own trust boundary. The origin must not assume provider-local controls are adequate for a trust tier; sandbox/isolation capability is declared and gated. |
| Transform → provider host/network | Container process, volumes, GPU devices, egress | Provider sandbox/isolation class and network policy. Existing privileged/`hostNetwork` workers are not an isolation boundary, and Pod NetworkPolicy does not cover `hostNetwork` pods ([`security/sandman-threat-model.md`](../concepts/sandman-threat-model.md), [`../deploy/k8s/README.md`](../../deploy/k8s/README.md)). |

Proposed trust tiers:

- **`local`**: the existing same-installation trusted-LAN worker model.
  Unchanged; federation gates do not apply.
- **`federated-managed`**: a worker or worker pool operated by another
  Sandman installation or a trusted provider, authenticated per worker/pool,
  covered by an explicit grant/offer, with TLS, isolation class, and data-class
  policy. Suitable for internal/confidential data only when the grant permits.
- **`federated-untrusted`**: a shared or untrusted party's worker. Requires
  the strongest declared isolation/sandbox, no secret delivery by default,
  strict data-class/residency allowlists, encrypted scratch, and explicit
  operator opt-in. This tier directly triggers the threat-model requirement
  for identity/RBAC/tenancy and security review; it is not enabled by default.

Trust tier is an input to policy, never a substitute for verifying identity
and authorization on every request.

### 1.2 Installation identity

- Each installation that participates in federation has a stable
  **installation identity**: a public key (proposed Ed25519 signing key) and
  an installation ID derived from the public key (for example, a hash of the
  canonical public-key encoding). Hostnames, IP addresses, daemon names, and
  registration names are not identities.
- The private key is stored under a declared state location with owner-only
  permissions (0600 file, 0700 directory), consistent with the secret-store
  hygiene pattern ([`secretfs.go`](../../internal/store/secretfs.go),
  [`security/sandman-threat-model.md`](../concepts/sandman-threat-model.md)),
  and is excluded from control-plane backups by default.
- The installation ID is the namespace prefix for worker and grant IDs, for
  example `<installationID>/<workerID>`. Installation identity survives
  daemon restarts and worker re-registrations when the key is retained; key
  loss creates a new identity and requires explicit re-enrollment and
  revocation of the old identity.
- Multi-installation trust is established by pinning/enrolling the peer
  installation's public key (or validating a certificate chain the operator
  explicitly trusts). There is no implicit trust from the shared LAN, mDNS
  discovery, or matching installation names.
- Audit and explain outputs use stable installation/worker IDs and
  fingerprints, never private addresses or key material.

### 1.3 Per-worker identity and enrollment

- Every federated worker has its own key pair and a worker ID unique within
  its owning installation. A provider brokering a pool has a provider
  installation identity and may present a pool principal plus delegated
  per-worker identities; the origin records both, and the provider remains
  accountable for its pool.
- Enrollment is an explicit, bounded, operator-approved exchange:
  1. The provider/origin creates a one-time, short-lived **enrollment token**
     scoped to the intended peer installation ID, worker/pool ID, allowed
     protocol/capabilities, labels/roles, trust tier, and expiry.
  2. The worker presents the token over the authenticated setup channel with
     its public key and initial capability declaration.
  3. The issuing side verifies the token, binds the worker public key to the
     worker ID and owning installation ID, and records the enrollment. Tokens
     are single-use and expire if unused.
  4. The enrolled relation is visible to operators and revocable.
- Runtime authentication uses mutual TLS (TLS 1.3) with certificates whose
  identities bind the installation ID and worker/pool ID, or an equivalent
  mutually authenticated transport with signed application envelopes. If TLS
  terminates at a provider proxy, end-to-end signed lease/result envelopes
  must preserve worker/pool identity so a compromised proxy cannot forge
  execution evidence.
- A federated worker is never identified only by a shared bearer token or by
  its address. The existing shared `SANDMAN_WORKER_TOKEN` remains local-only
  compatibility behavior and must not grant federated trust.

### 1.4 Authorization grants, offers, and tenant/project scope

Authentication proves *who*; grants and offers decide *what*. Both sides must
agree before placement:

| Record | Held by | Required fields (proposed) |
| --- | --- | --- |
| **FederationGrant** | Origin installation | Grant ID, subject installation/worker/pool identity, allowed operations (input read by digest, execute, output return, logs, cache report), allowed workspaces/environments/projects/tenants, allowed data classes and residency regions, allowed capability/sandbox/isolation minimums, allowed GPU types/counts, resource/concurrency/transfer maxima, allowed secret-delivery modes (default `none`), policy/environment constraints, expiry, revocation state, issuing operator/principal (when identity exists). |
| **FederationOffer** | Provider installation | Offer ID, accepted origin installation IDs, accepted tenants/projects, supported capabilities/protocol range, declared and enforced resource limits, GPU model/memory/isolation, sandbox/isolation class, data classes and residency accepted, encryption-at-rest/scratch-cleanup claims, contact/runbook metadata, expiry, revocation state. |
| **Enrollment** | Both | Installation/worker identity, public-key fingerprint, role/labels, trust tier, enrollment time, token reference, status. |
| **Revocation** | Issuer, replicated to peer | Subject identity or grant/offer ID, reason code, effective time, expiry of old credentials. |

Rules:

- The effective permission is the intersection of daemon support, origin
  grant, provider offer, tenant/project policy, and per-job requirements.
  Missing or expired grant/offer fails closed with a structured reason.
- Workspace/environment ownership is **not** authorization
  ([`workspace-model.md`](../concepts/workspace-model.md), [`ADR 0013`](../adr/0013-workspace-environments.md)).
  Federation requires the complete principal/scoped-token model (or an
  explicitly reviewed equivalent) so a job or worker can be tied to a
  tenant/project and a scoped permission; the bounded opt-in `rbac` slice
  implements local principals/service tokens/role bindings with partial
  route coverage, not the complete tenant/project enforcement needed here.
  Either a job's workspace/tenant binding and the grant must both allow the
  remote target, or placement is refused.
- No grant implies access to repositories, branches, pipelines, secrets,
  backup, event history, or other jobs. A grant's data-plane authority is
  limited to the exact input digests and lease IDs needed for dispatched work.
- Overrides and pins can only narrow the effective permission set. There is
  no wildcard "trust this installation" grant for all tenants/data without a
  bounded expiry and explicit operator approval.

### 1.5 Key lifecycle, revocation, and rotation

- Rotation supports overlapping old/new keys with explicit validity windows;
  new leases use the new identity, existing leases finish under the old
  identity until expiry or revocation.
- Revoking a worker, enrollment, grant, or offer immediately blocks new
  placement and lease renewal. Existing execution follows the cancel/drain
  policy: default is to stop renewal and let bounded lease expiry terminate
  work; an operator may request cancel. Revocation must be observable in
  federation explain/status and audit (without secret material).
- Compromise of an installation identity requires rotating the installation
  key, re-enrolling workers or re-issuing grants, and revoking the old key;
  old credentials must fail closed. Restoring an installation from backup
  without the private key produces a new identity and requires operator
  re-enrollment; this is an explicit recovery procedure, not silent trust
  inheritance.

## 2. Capability negotiation

### 2.1 Advertisement

Building on the existing registration negation ([`capabilities.md`](../reference/capabilities.md),
[`capabilities.go`](../../capabilities.go)), federation adds an additive,
versioned capability/profile declaration. Coarse capability strings are
feature switches; structured profile fields carry limits and properties.

Proposed federation capability vocabulary (design names, not implemented):

| Capability / field | Meaning |
| --- | --- |
| `federation.v1` | Peer supports the federated handshake, grant/offer checks, and lease protocol version 1. Required for any federation. |
| `federation.leases` | Supports fenced lease accept/renew/expire and reconciliation status. Required for remote execution. |
| `federation.resultStream` | Supports bounded streaming result upload/download with digest verification. Required for outputs above the inline bound. |
| `streamInputs` (existing) | Supports streaming CAS-part input fetch. Required for inputs above the inline bound; legacy inline remains only if policy permits and size fits. |
| `federation.sandbox.<class>` | Declares a supported isolation class, for example `container`, `vm`, or `isolated-gpu`. Origin requires a minimum class per trust tier/data class. |
| `federation.encryptScratch` | Declares encrypted or otherwise protected worker scratch and a bounded cleanup/expiry guarantee. |
| `federation.noHostPath` | Declares that origin-supplied host-path volumes are rejected; only `emptyDir` or provider-approved volumes are allowed. |
| `federation.gpuIsolation.<mode>` | Declares GPU exclusivity/isolation mode (dedicated device, MIG, or time-sliced). Time-sliced is not acceptable for strong isolation tiers. |
| Profile: resources | Advertised CPU/memory/disk scratch, GPU inventory (index opaque to origin, model, memory, isolation, busy state), `maxInFlight`, max per-attempt resources, max lease duration. |
| Profile: transport | Link estimate and source (`measured`, `configured`, `default`), supported transfer modes, max input/output bytes and files, supported timeouts. |
| Profile: policy | Accepted data classes, residency/region labels, accepted secret-delivery modes (default `none`), protocol range, capability report epoch/time, signature. |

Capabilities and profile claims are **declarations**, not proof. A
`federated-untrusted` worker's claims about isolation, resource usage, image
digest, or cleanup are treated as provider assertions subject to contract,
audit, and attestation requirements; they are never accepted as evidence of
correctness or of another boundary's policy.

### 2.2 Negotiation rules

- Reuse the existing protocol/version negotiation rules: legacy protocol 0
  is accepted for **local** compatibility with a warning; unsupported
  protocol ranges or major-version mismatches are refused before mutation;
  same-major minor/patch skew warns. Federation additionally requires the
  negotiated protocol/capability set to include the federation version and
  every required security/isolation capability; otherwise the peer is
  registered as non-federable (or refused for a federation-only enrollment)
  with a deterministic reason.
- Negotiation is the intersection of daemon support, origin grant, provider
  offer, and worker profile. Unknown capability strings are preserved for
  diagnostics and enable nothing. Missing required capabilities are
  `capability_missing`/`capability_incompatible`, never silently substituted.
- Capability/profile updates carry a monotonic epoch or timestamp and are
  refreshed on heartbeat/re-enrollment. Shrinking a capability invalidates
  new placements that require it; active leases continue under their
  negotiated terms until expiry unless policy revokes them. Stale capability
  reports are treated as `unknown`/`stale` and cannot satisfy hard
  requirements.
- Required capabilities depend on job shape and policy: for example,
  streaming input for large inputs, streaming result for large outputs,
  data-class/residency acceptance, minimum sandbox, GPU model/isolation, and
  secret mode. Unplaceable decisions name the missing capability and the
  candidate that lacked it in the stored placement decision, subject to the
  existing explain redaction rules.
- Capability negotiation must not change `execRequest`/`execResult` wire
  shapes for local workers. Federated operations use additive endpoints or
  additive fields gated by the federation capability; legacy peers never
  receive federated requests.

## 3. Placement semantics and quotas

### 3.1 Placement pipeline

Federated placement extends the phase order of
[`ADR 0006`](../adr/0006-worker-placement-scoring.md) and
[`worker-placement.md`](../operations/worker-placement.md). Local-only decisions keep
`placement-policy-v1` unchanged. A versioned federation policy layer
(`federation-placement-v1`, proposed) adds hard gates before scoring:

1. **Administrative overrides.** Existing disable/drain; additionally a
   disabled/expired grant, offer, or enrollment removes the target before
   anything else. A pin to a federation-ineligible host is rejected; it
   cannot bypass federation gates.
2. **Federation eligibility hard gates.**
   - origin grant and provider offer both active and matching;
   - tenant/workspace/environment/project and data-class/residency allowed on
     both sides;
   - required capabilities, sandbox/isolation class, GPU model/count and
     isolation, streaming/secret mode, and encryption/cleanup claims;
   - identity current, not revoked, and authenticated; heartbeat fresh;
   - provider capacity and per-pool/per-tenant concurrency available;
   - job/input size within transfer bounds and policy allowed;
   - origin quota pre-admission allowed.
3. **Existing local hard constraints.** Labels, health, live heartbeat,
   requested GPU count/indices, known capacity fit, required
   affinity/anti-affinity, `avoidHosts`, and strict host pin. For remote
   workers, label/role semantics are interpreted against the provider offer
   and enrollment, not trusted names alone.
4. **Two-sided quota/lease admission.** Origin reserves quota and creates a
   fenced lease intent; provider accepts and reserves its local capacity. A
   refusal from either side releases any partial reservation and records a
   structured reason. No placement occurs without a provider acceptance.
5. **Scoring.** Eligible candidates are scored deterministically with the
   existing integer factors and weights; remote link/transfer estimates,
   queue delay, historical duration, health observations, and soft affinity
   are included with their sources recorded. Unknown remote metrics remain
   explicit and are omitted from load/transfer ratios per the existing
   unknown/staleness rules; defaults are marked as defaults. Any weight
   change or new normalization requires a new policy version and updated
   examples/tests.
6. **Deterministic tie-break and persistence.** Ties break by the existing
   deterministic order (cache, exact transfer time, load, queue delay,
   history, health, affinity, free GPU, lexicographic identity). The chosen
   target, identity fingerprints, grant/offer references, trust tier,
   capability constraints, quota decisions, and per-candidate rejections are
   persisted on the job decision and rendered by explain; addresses, paths,
   key material, and secrets are never included.

### 3.2 Semantics and explainability

- **No silent fallback or downgrade.** A job that requires a federated
  target, trust tier, data class, sandbox, or secret policy never silently
  runs locally or on a weaker target. If no eligible target exists, it stays
  queued with deterministic waiting reasons or settles according to the
  existing unplaceable pipeline semantics. A job policy that explicitly
  allows local execution as an alternative must encode that as an explicit
  ordered policy with the same security/data constraints, never as an
  implicit fallback on federation failure.
- **Data locality is a preference, not an override.** Locality/cache/transfer
  factors can prefer a warm or closer federated target among candidates that
  pass every trust/data gate. They cannot admit an unapproved installation or
  move data across a residency boundary.
- **Drain and revocation.** Federating targets honor the existing drain
  semantics: no new placement, in-flight leases finish or cancel per policy,
  and queued work re-evaluates. Revoking a grant/offer is a drain plus
  renewal stop.
- **Explain and audit.** Store the decision snapshot at evaluation time and
  never re-score against newer state. Explain shows federation factors and
  rejections in redacted form. A dispatch audit entry records job/attempt,
  origin/provider/worker identities, lease/fencing token, data class,
  capability/sandbox choice, input digest set (digests only), and outcome;
  it never records secret values, bodies, or private addresses.

### 3.3 Quotas and accounting

Existing quota scopes (fleet → workspace → environment → project → pipeline)
remain authoritative at the originating installation
([`quotas.md`](../operations/quotas.md)). Federation adds, as design targets:

- Origin-side additive quota scopes for a federated pool/installation (and
  optionally a tenant/workspace slice) for CPU, memory, disk scratch,
  concurrency, GPUs, and transfer/streaming limits, with the same `refuse` or
  `queue` admission semantics and structured refusal diagnostics.
- Provider-side local quotas enforced independently for the provider's own
  protection. A provider refusal is returned as a structured lease rejection
  and does not consume origin quota.

Reservation protocol and invariants:

1. Origin performs local admission/reservation and creates a lease intent with
   an idempotency key before dispatch.
2. Provider accepts or refuses against its own policy/capacity. On acceptance
   it returns a lease ID, fencing token, concrete allocated GPU identity (if
   any), expiry, and any provider-visible limits.
3. On provider refusal or transport failure before acceptance, origin
   releases its reservation; retries reuse the same idempotency key so a
   provider cannot double-reserve or double-execute.
4. Origin holds its reservation until the attempt reaches a terminal state
   or the bounded reconciliation decision; provider holds its reservation
   until lease expiry/terminal release. Provider expiry is the backstop for
   a crashed or partitioned origin. Origin release is idempotent.
5. Terminal/expired lease state is retained for a bounded reconciliation
   window so duplicate dispatch/status requests can be answered without
   re-execution, then compacted per declared retention.
6. Usage that cannot be confirmed (for example an origin crash during an
   in-flight remote attempt) is reported as explicit `unknown`/`unreconciled`
   in quota/federation status, never fabricated as zero or as full usage.
   Origin accounting remains single-installation; there is no cross-installation
   quota authority.

### 3.4 GPU and resource selection

- Origin requests a count and optional constraints (GPU model, minimum
  memory, isolation mode, compute capability if modeled); it does not assume
  physical device indices on a remote host.
- Provider allocates concrete physical devices during lease acceptance and
  reports the allocation/identity needed for its own enforcement and origin
  audit. Provider enforces that a device is used by at most one attempt when
  exclusivity is required; origin enforces its requested count and job-level
  partition semantics.
- Resource requests/limits continue to map to container limits as today,
  but the provider independently enforces declared maxima. An attempt that
  exceeds its lease must be terminated by the provider and reported as a
  bounded-limit violation, not allowed to consume unbounded host resources.

## 4. Remote dispatch, lease, heartbeat, and reconciliation

### 4.1 Authority, fencing, and attempt state

- The origin job record is authoritative for the job, datum attempts, and
  terminal settlement. The immutable execution plan (ADR 0002,
  [`architecture-runjob.md`](architecture-runjob.md)) fixes inputs, transform,
  resources, and placement intent; federation adds the chosen remote target,
  grant/offer references, lease ID, fencing token, and capability constraints
  to persisted job evidence, without changing input-binding or publication
  ordering invariants ([`correctness-invariants.md`](correctness-invariants.md)).
- Every remote datum attempt gets a **lease** with:
  - unique lease ID and idempotency key;
  - origin job ID, attempt number, and datum identity;
  - monotonic **fencing token** per job/attempt (higher token supersedes
    lower ones);
  - execution-plan hash and exact input digest/size list;
  - resource reservation (CPU/memory/disk scratch, GPU request/constraints),
    capability/sandbox requirements, and allowed secret mode;
  - absolute job/datum deadlines and lease expiry/renew-by time;
  - output return requirements (stream or bounded upload, digest/size
    verification, target lease scope);
  - origin/provider/worker identity and trust tier references.
- The provider must reject any dispatch or renewal whose fencing token is
  lower than the highest it has accepted for the same job/datum identity,
  whose lease/grant/offer is expired/revoked, whose identity is invalid, or
  whose capabilities/limits do not match. Acceptance is persisted by the
  provider for at least the reconciliation window and returned with a
  signature/envelope bound to the lease.
- Provider-side recovery: if the provider needs to replace a worker, it must
  preserve lease identity/fencing or explicitly fail the lease back to the
  origin; it must not silently reassign execution under an old fence.

### 4.2 Lease acceptance, execution, and result verification

- Dispatch carries the exact inputs by digest reference (never a broad
  credential) and the execution parameters already used by the local worker
  contract. The provider validates the request, reserves resources, accepts
  the lease, and executes the datum under its sandbox. It must make execution
  idempotent within the reconciliation window for the same
  `(leaseID, datumID)`: duplicate dispatch returns the recorded status/result
  rather than re-running side effects.
- Provider result includes exit status, bounded log tail, measured usage
  (marked as provider-reported), optional image digest observation, and
  output references. The origin treats provider-reported values as
  observations. Outputs are streamed or uploaded under a lease-scoped,
  size-bounded channel; the origin verifies every file's size and SHA-256 and
  publishes atomically. A digest/size mismatch, missing output, truncated
  transfer, or malformed result fails the attempt with a structured reason
  and never publishes partial output as success.
- Origin commits results through the existing publication ordering and
  settlement path. The provider never writes origin repositories, refs,
  jobs, quality records, or quotas.
- Image identity: the origin pins the expected image/digest in its execution
  request. A provider must enforce the pinned image where it supports digest
  enforcement; worker-reported `imageDigest` remains observational evidence,
  not proof on an untrusted host. Policy may require the provider to declare
  image-integrity enforcement, and untrusted tiers may require attestation or
  pre-approved image caches; otherwise the provider is explicitly recorded as
  unable to prove image identity and the policy must accept that risk.

### 4.3 Heartbeat vs lease renewal

- Existing host heartbeat/registration remains the liveness signal for
  placement eligibility (30 s TTL). A missed heartbeat marks a target
  unavailable/suspect and excludes it from new placement.
- Lease renewal is separate and explicit: the provider/origin exchange
  progress/status and extend the lease while execution is alive and within
  deadlines. Renewal responses report capacity changes, drain/revoke state,
  and cancellation. Origin stops renewing on cancel, deadline, or
  administrator action.
- Bounded time: lease TTL, renewal interval, clock-skew allowance, and cancel
  grace are negotiated and recorded. Proposed starting values (design
  targets, not implemented): lease TTL 60 s, renew every 15 s, maximum clock
  skew 5 s, cancel/abort grace 30 s (consistent with the existing bounded
  cancel settle budget). A worker that cannot renew before expiry plus skew
  must abort the attempt and refuse further work for that lease; the origin
  does not infer success from a missed renewal.
- A drain stops new leases immediately and marks existing leases draining.
  Existing work completes or cancels per the drain policy; cancellation is
  bounded and the origin settles it with timeout/cancel evidence.

### 4.4 Network failure and reconciliation matrix

| Condition | Detection | Required behavior |
| --- | --- | --- |
| Worker process crashes before/while executing | Provider reports failure, heartbeat/lease renewal stops, or lease expires | Provider releases or fails the lease; origin marks the attempt failed/killed per policy, releases its quota reservation, and surfaces the reason. No success is inferred. |
| Heartbeat expires (worker unreachable) | Host TTL exceeded | Target becomes ineligible for new placement. In-flight leases follow lease expiry/cancel policy; existing job/pipeline failure semantics apply. |
| Network partition during dispatch | Timeout before acceptance; idempotent retry with same key | Provider must not execute twice for the same key. Origin bounded-retries status/dispatch; if acceptance is ambiguous, it resolves via lease status or lets the lease expire and settles deterministically without automatic re-execution. |
| Partition during execution | Renewal/status fails; lease reaches expiry plus skew | Worker aborts at expiry; provider releases; origin settles failed/killed with unknown-outcome evidence. Automatic retry is disabled by default; an explicit retry policy may create a higher fencing token only after old lease expiry and explicitly accepts possible at-least-once execution for non-idempotent transforms. |
| Response or result lost after execution | Origin sees lease accepted but no/partial result | Origin reconciles by lease status/result query within the reconciliation window. Complete verified result may be accepted; otherwise attempt fails/killed. Partial/unverified output is discarded. |
| Late or duplicate result after expiry/new fence | Fencing/lease check on origin and provider | Reject stale token/expired lease with a structured response; log/audit without publishing. A higher fence causes the provider to kill/deny any older attempt. |
| Origin crashes/restarts during a remote attempt | Startup reconciliation against durable job + federation attempt/lease records | This design requires durable federation attempt/lease/fencing state when federation is enabled. Safe default preserves the existing "in-flight work does not survive daemon restart" behavior: reconcile provider leases (revoke/cancel/let expire), settle affected attempts deterministically (unknown-outcome failure/kill), never duplicate execution, and report provider unreachable as explicit unreconciled state until expiry. |
| Provider crashes/restarts | Peer unreachable/identity resets; lease status unknown | Origin stops renewal and excludes target; provider loses local in-memory state only if it cannot recover lease records. Leases expire; origin settles failed/killed. Provider must not accept new work for old fences after restart without durable state; a provider incapable of durable lease tracking is not eligible for federation. |
| Cancel or deadline expiry | Origin stops renewal/sends cancel; deadline is absolute in lease | Provider kills attempt within bounded grace; origin settles killed with existing deadline/cancel evidence. If unreachable, lease expiry enforces the bound. |
| Drain or revocation | Administrative state change | No new placement; existing leases finish/cancel per policy; revocation blocks renewal immediately. |
| Clock skew | Negotiated skew allowance and timestamps | Expiry/cancel decisions use both local monotonic/deadline checks and peer timestamps within the allowed skew; exceeding skew is a failure/uncertainty, not an excuse for unbounded execution. |
| Quota/capacity refusal | Provider rejects with structured code | Origin releases its reservation and records refusal; queued jobs re-evaluate per quota queue semantics. |
| Capability invalidated mid-lease | Renewal/profile update/report | New placements blocked; existing lease follows its negotiated terms unless policy requires cancellation. |

### 4.5 Durable federation state and startup reconciliation

If federation is implemented, the following state is required and must be
declared in [`state-ownership.md`](../operations/state-ownership.md) /
`internal/stateinventory` before use:

- Enrollments, grants/offers, revocations (authoritative; backup-included as
  public records, with private keys excluded like secrets).
- Durable remote-attempt/lease/fencing records needed for reconciliation and
  idempotency (authoritative while active; terminal records retained for a
  bounded reconciliation window, then compacted/pruned).
- Bounded upload/transfer session records if result/input streaming needs
  resumability (may reuse the existing upload-session contract where
  applicable).
- An append-only controlled audit of federation mutations/dispatch outcomes
  with no secret values, bodies, or private addresses.

Startup reconciliation must be idempotent and bounded: it must not re-execute
unknown attempts, must not publish unverified outputs, must release or fail
local quotas deterministically, and must report unreachable peers explicitly.
Lease state is not included in origin backups as remote capacity truth, and
provider-side execution state is outside origin backup; backups never clone
another installation's state. Private identity keys and worker credentials are
excluded from backups, and restore requires operator key recovery or
re-enrollment.

## 5. Data locality and transfer requirements

### 5.1 Transport and verification

- Federation reuses the content-addressed, digest-verified model. Input files
  are identified by SHA-256 and exact size; the origin streams them to the
  remote worker (64 KiB bounded buffers, per-part/full verification, atomic
  temp publication) or the worker resolves a cached digest only when its
  capability and grant permit it. Outputs return through a similarly
  bounded, verified path. No whole-object unbounded buffering is introduced.
- All cross-installation control and data traffic is mutually authenticated
  and encrypted. Endpoints are lease-scoped and least-privilege: a worker
  does not receive the origin's general API credential, object-store
  credentials, connector credentials, or backup access. If a token is used
  for object fetch, it authorizes only the specific digest set and lease and
  expires with the lease.
- Existing fallbacks remain: cache miss/corruption falls back to a full
  reship once; a streaming/download error fails verification and discards
  partial data; legacy inline data is never required for a capable worker
  and is not used for federated inputs above the configured inline bound.
- Transfer bounds include maximum input/output bytes, file count, inline
  size, timeout, and resumability policy. Requests exceeding a bound are
  rejected before transfer with a deterministic unplaceable/limit reason.

### 5.2 Locality scheduling and the ADR 0014 gate

- The first data strategy remains locality scheduling plus the origin-mediated
  streaming path ([`ADR 0014`](../adr/0014-transfer-and-locality-decision.md)).
  Federation may use existing warm-cache/transfer/load factors to prefer a
  permitted remote worker, but it must not introduce shared read-only object
  storage, worker-to-worker transfer, or cross-installation dataset
  replication. Shared read/peer transports and full replication activation
  remain deferred under expansion rankings 4 and 5 and the ADR 0014 decision gates;
  the bounded filesystem mirror and selected one-way pull path exist
  separately and do not approve federation use
  ([feature-boundaries.md](feature-boundaries.md#shared-object-storage-and-worker-transfer),
  [feature-boundaries.md](feature-boundaries.md#cross-installation-replication)).
- If a future federated transport uses a shared store or peer path, it must
  separately satisfy ADR 0014's gates, provide capability negotiation and
  fallback, and update the threat model. This ADR does not pre-approve it.
- Locality inputs for remote workers are explicitly sourced (`measured`,
  `configured`, `default`, `stale`). Unknown remote link/queue/history values
  stay unknown and cannot be fabricated into optimistic scores. Default
  transfer/source rates and duration estimates have the same caveats as local
  placement and do not prove remote performance.
- Worker cache is rebuildable local state on the provider, not origin
  authority or backup content. Whether a remote cache may persist input bytes
  depends on the offer, data class, residency, and encryption/cleanup policy;
  a provider that cannot bound or clear scratch is ineligible for sensitive
  classes.

### 5.3 Data classes, residency, minimization, and cleanup

- Jobs, inputs, and outputs carry (or inherit) a data class and optional
  residency/policy labels. Proposed classes: `public`, `internal`,
  `confidential`, `restricted`, with an explicit `unknown` default that is
  denied for federation until classified. The grant/offer and provider
  region must allow the class and residency.
- Only the exact datum input files needed for the leased datum are sent, not
  whole repositories or unrelated job data. Secrets and connector
  credentials are never sent as inputs.
- For untrusted providers, data at rest on worker scratch must be encrypted
  or accepted as ephemeral under an explicit risk decision; scratch and
  temporary output are bounded by lease/host retention and removed on
  terminal settlement. Provider cleanup is a declared capability and
  contract, with residual-deletion risk recorded in the threat model.
- Logs are bounded and redacted; error/binary output containing input data is
  treated as data-bearing and subject to the same policy.

## 6. Security and threat model

This section extends [`security/sandman-threat-model.md`](../concepts/sandman-threat-model.md).
That document's seven deferral conditions and activation triggers still apply.
In particular, "workers are supplied by an untrusted party, run on shared
infrastructure, or the docker socket is not effectively controlled" and "the
deployment becomes multi-cluster or multi-tenant" already require the deferred
identity/RBAC/tenancy work. Federation cannot be treated as a LAN shortcut
around those conditions.

### 6.1 Assets and adversaries

Assets at risk: job inputs/outputs and provenance; secret values and
credentials; origin repository/state authority; audit evidence; fleet
capacity and quotas; provider host isolation; availability of both
installations. Adversaries include: a compromised or malicious remote worker;
a malicious provider installation; a compromised network path; a malicious
transform running remotely; a mistaken operator; an over-broad grant; and
another tenant/project sharing provider infrastructure. A determined external
attacker remains out of scope only while all threat-model deferral conditions
hold; federation itself will normally fail condition 7 or the untrusted-worker
trigger.

### 6.2 Threat and mitigation matrix

| Threat | Example | Required control | Residual risk |
| --- | --- | --- | --- |
| Forged worker/installation identity | Unauthorized worker joins and receives inputs; fake provider receives leases | Per-installation/per-worker keys, mTLS/signed envelopes, pinned enrollment, one-time tokens, revocation | Key theft/operator error; old shared token must not be accepted as federation auth. |
| Unauthorized access to origin data/API | Worker tries to read other digests, repos, secrets, backup, events | Lease-scoped tokens only; no broad credentials shipped; mutual auth on origin endpoints; provider cannot call general origin API | Misissued scoped token or origin route bug; require tests and audit. |
| Capability/limit spoofing | Worker overstates GPU, sandbox, throughput, max concurrency, or health | Claims are declarations; grant/offer bounds and provider enforcement; origin requires minimums and records trust tier; health/liveness measured by origin | Provider can lie about enforcement; no hardware attestation in first design. |
| Malicious or corrupted results | Worker returns wrong bytes, truncated files, forged logs, fake image digest | Digest/size verification on every output, atomic publication, bounded logs, image digest treated as observation, origin commits only verified bytes | A malicious worker can produce semantically wrong output from valid inputs; quality gates/policy still apply; image identity may be unprovable without attestation. |
| Replay/duplicate execution | Duplicate dispatch or network retry runs side effects twice | Idempotency keys, durable lease/fence, provider dedupe within reconciliation window, default no automatic retry on unknown outcomes | Non-idempotent transform side effects can still double-run under explicit at-least-once retry or clock-skew overlap; external-write sandboxing is deferred. |
| Stale result overwrite | Late result from expired lease arrives after newer attempt | Fencing tokens/epochs, expiry/reconciliation checks, reject stale tokens, origin ignores unverified/late results | Clock skew and partition within allowed bounds; explicit policy must bound it. |
| Secret exfiltration | Remote worker reads secret env, host paths, or connector credentials; operator logs secrets | Default `secretDeliveryMode: none`; never ship connector/control-plane credentials; explicit per-secret grant and trust tier; authenticated channel; no secret values in logs/audit/explain; secret file mounts remain local | Current remote path ships secret env values over cleartext HTTP. Even with TLS, an untrusted worker can read delivered secrets; only explicit trust/acceptance can allow it. |
| Data remanence/leakage | Provider keeps scratch/cache after lease; side channel across tenants | Encrypted/ephemeral scratch capability, cleanup/expiry contract, cache policy, data-class/residency gates, strong isolation for untrusted tier | Deleted data may persist on provider storage; attestation/audit needed for strong claims. |
| Network lateral movement/SSRF | Worker probes origin LAN or other workers; origin fetches attacker-controlled URL | Explicit peer allowlists/firewalls; no origin callback to arbitrary worker URLs; lease-scoped upload/download endpoints; worker egress restrictions; validate result targets | HostNetwork workers bypass Pod NetworkPolicy; node firewall/CNI rule mandatory ([`../deploy/k8s/README.md`](../../deploy/k8s/README.md), [`../deploy/ops/README.md`](../../deploy/ops/README.md)). |
| Provider host escape / privilege | Privileged worker/docker socket becomes root; shared kernel attack | Declared sandbox/isolation class; provider offer/contract; untrusted tier requires VM/strong isolation and no privileged/hostNetwork/hostPath; GPU isolation policy | Provider host compromise is provider compromise; origin cannot isolate a malicious provider host. |
| Host-path volume abuse | Origin pipeline customization passes a `HostPath` that exposes provider filesystem | Federation rejects arbitrary host-path volumes by default; require `federation.noHostPath`/provider-approved paths and explicit policy | Provider-approved path misconfiguration. |
| Quota/capacity abuse | Origin over-reserves or provider double-counts; leaked reservations | Two-sided bounded reservations, idempotency keys, expiry, explicit unreconciled usage, structured refusals | Partition/origin crash windows; expiry TTL and audits must be qualified. |
| Audit/provenance loss or leakage | Missing dispatch attribution; secrets in logs | Durable bounded federation audit with identities/leases, no bodies/secrets; provenance captures remote execution evidence and trust tier | Audit is not principal-attributed until identity/RBAC lands; backup is single-installation. |
| Registry/image supply chain | Provider runs a different image tag or pulls untrusted image | Origin pins image; provider image-integrity declaration; untrusted tier attestation/pre-approved cache; record observations | Digest verification at provider not independently proven without attestation. |
| Denial of service | Unbounded request/result/log sizes, connection floods, recursive calls | Bound request/response/log/transfer sizes, timeouts, concurrency limits, rate limits, circuit breaking, cancellation | Distributed DoS isolation remains provider network responsibility. |

### 6.3 Secret isolation requirements

The current implementation makes the risk concrete:

- Secret *file* mounts are created on the control plane and are deliberately
  not shipped to remote workers ([`datum_engine.go`](../../datum_engine.go)).
- Secret *env* bindings are loaded into `jx.extraEnv` and included in
  `execRequest.Env` sent to a remote worker ([`runjob_orchestration.go`](../../runjob_orchestration.go),
  [`datum_engine.go`](../../datum_engine.go)). There is no TLS by default
  ([`security/sandman-threat-model.md`](../concepts/sandman-threat-model.md)).
  Therefore any existing remote placement with secret env bindings sends
  plaintext secret material over the network to a worker.

Design rules for federation:

1. Default `secretDeliveryMode: none`. Secrets referenced by a job are not
   shipped to a remote target unless the job, the origin grant, and the
   provider offer explicitly allow that secret/class on that target and trust
   tier. Connector/source credentials, control-plane credentials, registry
   credentials, and backup credentials are never delivered.
2. Secret file mounts remain unsupported for remote workers unless a future
   scoped secret-delivery design is reviewed; no host-path bind of a secret
   directory may be passed to a remote provider.
3. If secret env delivery is later allowed for `federated-managed`, it
   requires authenticated encryption (TLS 1.3/mTLS), per-secret policy,
   bounded ephemeral values where possible, no secret values in logs,
   commands, results, audit, explain, or error messages, and explicit
   acceptance that the worker can read the secret in its process environment.
4. `federated-untrusted` does not receive secrets in the first design. Jobs
   requiring secrets on such a target are unplaceable with a deterministic
   reason, not served with a weaker secret path.
5. Secret hygiene remains as today for local state and backups: 0600/0700
   store and mounts, backup exclusion, process environment allowlist, and
   redaction ([`secretfs.go`](../../internal/store/secretfs.go), [`backup.md`](../operations/backup.md)).

### 6.4 Isolation, network posture, and platform boundaries

- A provider must declare an isolation class and enforce it. Local/trusted
  behavior is unchanged, but a federated target must not inherit "privileged
  container plus docker socket is fine" assumptions. For untrusted tiers,
  require a dedicated sandbox/VM or equivalent strong isolation, no
  privileged containers, no docker socket exposure, no `hostNetwork`, no
  arbitrary host-path mounts, restricted transform egress, and GPU isolation.
- Existing Kubernetes worker pods are privileged and `hostNetwork: true`;
  Pod NetworkPolicy covers only the hook Deployment, and worker 9595 is
  protected by the init-container nftables rule or a host firewall
  ([`../deploy/k8s/README.md`](../../deploy/k8s/README.md),
  [`../deploy/k8s/networkpolicy.yaml`](../../deploy/k8s/networkpolicy.yaml)).
  Federation across installations must add explicit mutually allowed
  peer/firewall rules and authenticated endpoints; it must not assume
  NetworkPolicy protects hostNetwork workers or that LAN reachability equals
  authorization.
- Transforms remain untrusted code. A provider cannot prevent a transform
  from attempting side effects available in its container; the existing
  external-write sandboxing deferral still applies
  ([archived scope and deferrals record](../audits/archive/fourth/scope-and-deferrals.md)). Federation policy
  must account for provider egress and host exposure rather than claiming
  isolation the platform does not provide.
- mDNS discovery is link-local and not a federation identity or admission
  mechanism ([`security/sandman-threat-model.md`](../concepts/sandman-threat-model.md)).

### 6.5 Audit and operator surfaces

- Federation mutations (enroll, revoke, grant/offer changes, lease
  accept/expire, dispatch, cancel) append value-free audit records with
  identities, operation, timestamps, status, and durations. Bodies, secrets,
  key material, and private addresses are excluded.
- Federation status/explain reports trust tier, identity fingerprints,
  grant/offer state, lease/fencing state, capability constraints, quota
  decisions, data-class/residency checks, and explicit unknown/stale fields.
  No secret values, host paths, or raw credentials.
- Until identity/RBAC provides principal attribution, federation audit cannot
  attribute an operator action to a person or service; that remains an open
  risk and a prerequisite for production use.

### 6.6 Threat-model update requirement

Before any implementation or pilot, the threat model must be updated with:
new trust boundaries (origin-provider-worker, cross-installation control and
data planes), new assets (installation/worker keys, enrollment tokens,
federation grants/offers, lease/fencing records, remote scratch/cache),
new adversaries (malicious provider, compromised worker key, shared-host
tenant), and revised deferral conditions. A security review with adversarial
testing/qualification is required; `auth-security-secrets` is currently L3
with no independent audit ([`qualification-matrix.md`](../contributing/qualification-matrix.md)).

## 7. Bounded resource limits

All limits are finite and independently enforced by origin and provider.
Values marked "existing" are current behavior; values marked "proposed" are
design targets requiring qualification before being claimed.

| Limit | Existing evidence / proposal | Enforcement |
| --- | --- | --- |
| Host heartbeat TTL | Existing: 30 s; metrics/cache TTL 2x TTL (60 s) (`placement_policy.go`, `placement_host.go`, `worker-placement.md`). | Origin hard-ineligible when stale; stale metrics explicit unknown. |
| Lease TTL/renewal | Proposed: lease TTL 60 s, renew every 15 s, write down otherwise (see §4.3). | Origin and provider expiry; bounded clock skew. |
| Clock skew allowance | Proposed: 5 s maximum accepted skew; larger difference fails/uncertain. | Both sides validate timestamps/deadlines. |
| Cancel/expiry grace | Proposed: 30 s, matching existing bounded cancel settle budget (`job_cancel.go`). | Provider kills and releases bounded; origin settles with evidence. |
| Per-attempt resources | Existing: requested CPU/memory/disk/GPU and limits; provider profile adds max per attempt/pool. | Container limits plus provider-side admission/enforcement; oversized request unplaceable/refused. |
| GPU allocation | Existing local: exact requested device indices, never all GPUs (`hosts.go`). Federated: provider allocates concrete devices at lease acceptance. | Provider exclusivity/isolation; origin enforces requested count/job partition; no unbounded sharing. |
| Concurrency/in-flight | Existing: host `maxInFlight`/queue signals; provider adds pool/tenant max in-flight and per-grant concurrency. | Two-sided admission; excess queued or refused per policy. |
| Quotas | Existing: fleet/workspace/environment/project/pipeline CPU/memory/disk/concurrency/GPU, `refuse`/`queue` (`quotas.md`). Proposed additive federated pool/installation/transfer scopes. | Origin reservations plus provider local quotas; terminal/expiry release. |
| Input/output size | Proposed per-grant and provider `maxInputBytes`/`maxOutputBytes`, `maxFileBytes`, `maxFiles`; existing upload ceiling defaults to 1 TiB (`streaming-transfer.md`) and worker cache defaults to 1 GiB, disabled. | Reject oversized work/transfer before dispatch; streaming with bounded buffers; provider rejects. |
| Inline legacy shipment | Legacy only for small inputs; federation requires `streamInputs` above a small configured bound. | Endpoint/body limits; no unbounded inline JSON/base64 for federated work. |
| Logs and error payloads | Existing: shipped log capped at 16 MiB (`maxShippedLog`), upload errors bounded; federation adds result/log byte caps and redaction. | Truncate/mark; never unbounded response. |
| Timeouts | Existing: `-datumTimeout`, `jobTimeout`/`totalTimeout`/phase timeouts, remote call 1 hour cap absent `datumTimeout` (`deadlines.md`, `worker.go`). Federation requires absolute deadline propagation and bounded transfer/lease timeouts. | Worker kills at deadline; origin cancels/reconciles; no infinite wait. |
| Retries/backoff | Existing: configured `datumTries`/error command; federation defaults to no automatic retry on unknown outcome. | Bounded attempts/backoff; idempotency key and fence; at-least-once must be explicit. |
| Request/connection bounds | Proposed: max request size, max concurrent leases per worker/pool/origin, per-peer rate limits, bounded status response. | Provider/edge rejects and returns structured limits; circuit breaker/quarantine on abuse. |
| Federation state growth | Proposed: bounded enrollments/grants/offers, bounded active leases, terminal lease/session retention window, bounded audit/run history, cache/scratch TTL and max bytes. | Compaction/retention declared in state ownership; no unbounded JSONL or orphan residue. |
| Provider scratch/cache | Existing worker cache bounded by `-cache-max-bytes`/`-cache-max-age` (default disabled, 1 GiB) (`worker-cache.md`); provider declares scratch max/TTL. | Provider enforces and cleans; cache rebuildable; no origin backup. |

Unknown or unavailable limits make the target ineligible for the affected job
or leave the dimension explicitly `unknown`; they are never treated as
unbounded or as healthy defaults.

## 8. Compatibility and migration

### 8.1 Wire and protocol compatibility

- Keep `CurrentWorkerProtocol`/existing negotiation rules and additive
  capability handling. Local `execRequest`/`execResult`, registration, cache
  reports, and `placement-policy-v1` semantics remain unchanged.
- Federated operations are additive endpoints/envelopes gated by the
  federation capability/protocol. Old daemons/workers never receive them;
  legacy protocol 0 workers remain local-only; unsupported protocol/major
  versions are refused before mutation (HTTP 426 pattern). Mixed-version
  fleets show explicit compatibility warnings and are never silently treated
  as federated-capable.
- `GET /api/v1/capabilities` and capability/status documents gain additive
  federation fields; older consumers ignore unknown fields. Any
  compatibility tests must add new-matrix rows for legacy local workers,
  federation-capable peers, protocol refusal, capability downgrade, and
  feature-flag-off behavior. Existing contract evidence notes that old-release
  binaries are not retained; no executable old-binary federation claim is
  permitted ([`compatibility.md`](../reference/compatibility.md)).

### 8.2 State, migrations, backup, restore, and retention

- Do not add a state root or schema in this design task. Before
  implementation, declare federation state in `internal/stateinventory` and
  add a migration family (`federation` or equivalent) in the migration
  registry, with schemaVersion refusal for newer state and idempotent
  startup migration ([`state-ownership.md`](../operations/state-ownership.md),
  [`migrations.md`](../operations/migrations.md)).
- Enrollments/grants/offers/revocations and active lease/fencing records are
  authoritative while active and must be included in backups as public
  records when the feature is enabled. Private installation/worker keys,
  certificates with private material, enrollment tokens, and secret delivery
  material are excluded like secrets; restore requires operator key recovery
  or re-enrollment. Provider-local execution/cache state is not origin
  backup content.
- Reset wipes federation state according to its declaration; enabling the
  feature creates the root lazily so existing installations are unchanged.
  Terminal lease/session records compact to a bounded window; active leases
  and pending reconciliation are protected from GC/retention. Audit is
  append-only/bounded per its declaration and never carries secrets.
- Deep check, `sandman check`/`doctor`, storage accounting, and backup
  manifests must include or explicitly exclude federation roots per their
  contracts. Backup verification remains single-installation and must not be
  presented as cross-installation replication or disaster recovery.
- Rollback/downgrade: disable federation and revoke grants/enrollments;
  drain/cancel active leases and let provider expiry release capacity; keep
  or archive federation state per operator policy. An older binary that does
  not declare the new root cannot safely back up or migrate it; documented
  rollback requires a verified pre-upgrade backup or keeping the feature
  disabled/root absent. This must be pinned by migration/compatibility tests
  before release ([`compatibility.md`](../reference/compatibility.md),
  [`upgrade-recovery.md`](../operations/upgrade-recovery.md)).

### 8.3 Rollout, rollback, and feature gating

- Default off at daemon, worker, and provider level. Enabling requires
  explicit configuration, generated/installed identities, explicit
  grant/offer enrollment, and operator-visible status.
- Roll out to a bounded canary pool with a non-sensitive data class and
  measured lease/reconciliation behavior before widening. Compare local and
  remote placement metrics explicitly; do not infer remote performance from
  loopback results.
- Rollback is configuration and revocation: disable federation, remove
  grants/offers, revoke enrollments, drain targets, cancel or let leases
  expire. Local placement and existing jobs continue unchanged. A policy
  weight/formula change requires a new placement policy version and updated
  tests/examples; silent drift is not allowed.

### 8.4 Qualification prerequisites (not satisfied today)

Before claiming federation works or is qualified, evidence must include:
second physical host or live-cluster multi-host execution (not only
loopback/stub), real cross-installation authentication and revocation drills,
partition/clock-skew/crash/replay fault tests, secret-denial and redaction
tests, quota two-sided accounting and leak checks, bounded state/backup/
restore tests, full-scale transfer evidence for the claimed size class, an
independent adversarial security review, and updated threat model,
state-ownership, qualification registry/matrix, and operator runbooks. Current
evidence does not meet these gates: worker fleet is L4, auth is L3, L6 is
unearned, and the live-cluster/second-host runs remain unrun
([`qualification-evidence.md`](../contributing/qualification-evidence.md),
[`qualification-matrix.md`](../contributing/qualification-matrix.md),
[archived scope and deferrals record](../audits/archive/fourth/scope-and-deferrals.md)).

## 9. Explicit non-goals

- **No cross-installation dataset replication or promotion.** Commit/ref
  authority, promotion (same-repository CAS), workspaces, backup, and event
  bus remain single-control-plane contracts ([`ADR 0012`](../adr/0012-event-bus.md),
  [`ADR 0013`](../adr/0013-workspace-environments.md),
  [`expansion-priorities.md`](expansion-priorities.md)).
- **No shared distributed object storage or worker-to-worker transfer.**
  These remain gated by ADR 0014 ([`ADR 0014`](../adr/0014-transfer-and-locality-decision.md)).
- **No cross-daemon scheduling authority, co-scheduling, or shared job
  ownership.** One job has one origin authority; no split-brain ownership or
  distributed transaction across installations.
- **No global event bus ordering/federation or broker transport as job
  coordination.** The event bus explicitly excludes federation ordering
  ([`ADR 0012`](../adr/0012-event-bus.md)).
- **No remote control-plane state mutation.** Providers cannot write origin
  repos, refs, jobs, quality/promotion records, secrets, quotas, or backup.
- **No autoscaling, provisioning, billing, or marketplace.** Placement may
  select an already-enrolled target; it does not provision hosts, negotiate
  price/charge, or implement identity/RBAC from scratch.
- **No guarantee of exactly-once external transform side effects.** Container
  isolation and external-write sandboxing are deferred; retries on unknown
  outcomes are opt-in and at-least-once risk is explicit.
- **No claim of hardware attestation, public-internet multi-tenant
  federation, or cross-jurisdiction compliance certification.**
- **No runtime, schema, API, or qualification-level change in this ADR.**
- **No weakening of existing local invariants:** exact input binding,
  immutable execution plan, terminal publication ordering, drain/drain-mark
  durability, quota admission, backup/restore, retention/GC, and redaction
  rules remain authoritative ([`correctness-invariants.md`](correctness-invariants.md),
  [`architecture-runjob.md`](architecture-runjob.md)).

## 10. Assumptions and deferred items

- **Assumption:** complete identity/principal authorization (ADR 0013 §6 /
  ADR 0015/0016) will exist before any production federation, because
  workspace ownership is not an authorization boundary and the bounded
  opt-in `rbac` slice has only partial route coverage
  ([`workspace-model.md`](../concepts/workspace-model.md),
  [`feature-boundaries.md`](feature-boundaries.md#identity-and-access)).
- **Assumption:** TLS/mTLS or an equivalent authenticated transport can be
  deployed on both control and data paths; the current no-TLS/cleartext
  posture is insufficient.
- **Assumption:** a provider can enforce sandbox/isolation and resource
  limits for the tier it offers; untrusted tiers require stronger isolation
  than the current privileged/hostNetwork worker model.
- **Deferred:** live federation implementation: durable federation state,
  enrollment, live grants/offers, protocol endpoints, network listeners,
  quota scopes, data-class policy, and secret delivery. The bounded
  in-memory fake-peer prototype is documented in
  [`federated-execution-prototype.md`](federated-execution-prototype.md) and
  does not implement these live surfaces.
- **Deferred:** shared read/peer transfer, full cross-installation
  replication activation, and global event federation (separate ADRs/gates;
  the bounded filesystem mirror and selected pull path do not change this
  deferral).
- **Deferred:** attestation/confidential-computing integration, billing, and
  public cloud marketplace semantics.
- **Deferred:** qualification for live multi-host/live-cluster and
  independent security audit.

## 11. Evidence citations

Primary grounding for this record:

- Expansion ranking and deferral: [`expansion-priorities.md`](expansion-priorities.md)
  (deferred federated execution; identity/RBAC prerequisite; shared storage
  and replication deferrals; qualification limits).
- Design contracts: [`ADR 0013`](../adr/0013-workspace-environments.md),
  [`workspace-model.md`](../concepts/workspace-model.md) (ownership versus
  authz; full identity/RBAC deferred, bounded opt-in `rbac` with partial route
  coverage), [`ADR 0008`](../adr/0008-source-connectors.md),
  [`ADR 0011`](../adr/0011-dataset-contracts.md),
  [`ADR 0012`](../adr/0012-event-bus.md) (non-goals).
- Consistency and operations verification boundaries: [`deep-check.md`](../operations/deep-check.md),
  [`ADR 0007`](../adr/0007-deep-consistency-check.md),
  [archived scope and deferrals record](../audits/archive/fourth/scope-and-deferrals.md) (deferrals, qualification
  limits), [archived verification record](../audits/archive/fourth/verification-evidence.md),
  [`correctness-invariants.md`](correctness-invariants.md).
- Scheduling, placement, drain, GPU: [`ADR 0006`](../adr/0006-worker-placement-scoring.md),
  [`worker-placement.md`](../operations/worker-placement.md), [`worker-draining.md`](../operations/worker-draining.md),
  [`placement_model.go`](../../placement_model.go), [`placement_policy.go`](../../placement_policy.go),
  [`placement_host.go`](../../placement_host.go), [`placement_eligibility.go`](../../placement_eligibility.go),
  [`placement_factors.go`](../../placement_factors.go), [`placement_predict.go`](../../placement_predict.go),
  [`locality_cost.go`](../../locality_cost.go), [`placement_tiebreak.go`](../../placement_tiebreak.go),
  [`placement_explain_refusal.go`](../../placement_explain_refusal.go), [`placement_score.go`](../../placement_score.go),
  [`hosts.go`](../../hosts.go).
- Capabilities and wire protocol: [`capabilities.md`](../reference/capabilities.md),
  [`capabilities.go`](../../capabilities.go), [`worker.go`](../../worker.go),
  [`datum_engine.go`](../../datum_engine.go), [`compatibility.md`](../reference/compatibility.md).
- Quotas, deadlines, retention, backup, state: [`quotas.md`](../operations/quotas.md),
  [`deadlines.md`](../reference/deadlines.md), [`storage-retention.md`](../operations/storage-retention.md),
  [`backup.md`](../operations/backup.md), [`state-ownership.md`](../operations/state-ownership.md),
  [`migrations.md`](../operations/migrations.md).
- Transfer/locality and bounded memory: [`ADR 0014`](../adr/0014-transfer-and-locality-decision.md),
  [`worker-cache.md`](../reference/worker-cache.md), [`streaming-transfer.md`](../contributing/streaming-transfer.md),
  [`benchmarks.md`](../contributing/benchmarks.md).
- Reference workload and evidence limits:
  [`reference-document-intelligence.md`](../guides/reference-document-intelligence.md)
  sections 5 and 11, [`qualification-evidence.md`](../contributing/qualification-evidence.md),
  [`qualification-matrix.md`](../contributing/qualification-matrix.md),
  [`operator-experience-metrics.md`](../contributing/operator-experience-metrics.md).
- Security and network posture: [`security/sandman-threat-model.md`](../concepts/sandman-threat-model.md),
  [`security/public-private-boundary.md`](../contributing/public-private-boundary.md),
  [`../deploy/k8s/README.md`](../../deploy/k8s/README.md),
  [`../deploy/k8s/networkpolicy.yaml`](../../deploy/k8s/networkpolicy.yaml),
  [`../deploy/ops/README.md`](../../deploy/ops/README.md),
  [`workertoken.go`](../../workertoken.go), [`secretfs.go`](../../internal/store/secretfs.go).

## 12. Risks and open questions

### Risks

| Risk | Impact | Mitigation / gate |
| --- | --- | --- |
| Identity/authorization gap | Federation exposes data or execution without principal accountability or tenant isolation. | Block implementation on ADR 0013 §6 identity/RBAC, scoped tokens, 403/404 semantics, audit actor fields, and threat-model update. |
| Secret leakage over current remote path | Secret env values in plaintext `execRequest.Env` over no-TLS to a remote worker. | Default deny remote secrets; authenticated transport; explicit per-secret policy; no secrets for untrusted tier; audit/redaction tests. |
| Provider/worker compromise | Malicious worker exfiltrates inputs, returns invalid results, or misreports usage. | Verified digests/sizes, scoped tokens, least privilege, isolation tiers, audit, bounded impact, explicit trust acceptance. |
| Duplicate execution/side effects | Partition/retry causes a transform to run twice. | Fencing, idempotency, lease expiry, no default retry on unknown; explicit at-least-once opt-in; external side effects remain transform responsibility. |
| Quota double-charge/leak | Origin and provider reservations diverge or strand capacity. | Two-sided admission with idempotency keys, terminal/expiry release, explicit unreconciled state, bounds and reconciliation tests. |
| Split-brain or stale authority | Partitioned network produces conflicting work or stale results. | Single origin authority, monotonic fencing, clock-skew bounds, expiry, reject stale tokens; no co-scheduling. |
| State growth and backup/restore loss | Unbounded leases/audit or keys lost/leaked through backup. | Declared state root, bounded retention, excluded private keys, migration/backup/restore/reset tests. |
| Capability/limit spoofing | Origin overestimates provider capacity or isolation. | Declared profiles bound by offer/grant, provider-side enforcement, explicit trust tiers, qualification and audits. |
| Operational complexity and scope creep | Federation evolves into multi-installation state replication. | Explicit non-goals, ADR 0014 gates, expansion ranking deferral, bounded grants and canary rollout. |
| Unrun qualification | Loopback/stub results overstate real WAN/multi-host behavior. | Require second host/live cluster, partition/fault, full-scale transfer, security audit, and updated evidence before claims. |

### Open questions

1. **Identity and PKI shape:** Should federation use operator-pinned
   installation/worker certificates (self-signed or private CA) with mTLS, or
   signed application envelopes over a simpler authenticated transport? Which
   key recovery and rotation UX is acceptable for single-team installations?
2. **Worker versus provider-broker model:** Should the first implementation
   enroll individual workers directly, or require a provider installation to
   broker and hold leases for a pool? What identity does the origin see and
   audit?
3. **Durable state scope:** Which federation records must be durable for
   restart reconciliation versus reconstructible? Is the additional state
   root acceptable under the existing state-ownership/migration/backup rules?
4. **Lease and retry defaults:** What lease TTL, clock-skew allowance, cancel
   grace, and retry policy match real multi-host latencies without risking
   duplicate side effects? Should unknown outcomes ever auto-retry?
5. **Secret delivery:** Is "no remote secrets for untrusted and default none
   for managed" sufficient, or is a scoped short-lived secret broker required
   for managed providers? How are secret file mounts handled remotely, if at
   all?
6. **Data classification/residency model:** What concrete data-class and
   residency vocabulary should jobs/grants/offers use, and where is it
   declared without conflicting with project/workspace schemas?
7. **Isolation/attestation bar:** What minimum isolation class and evidence
   (declared contract, audit, hardware attestation, image digest proof) is
   required for each trust tier and data class?
8. **GPU sharing and accounting:** Which GPU isolation modes are acceptable
   for managed/untrusted tiers, and how are GPU usage and device identity
   reported for accounting without leaking provider topology?
9. **Quota authority and reporting:** Which origin quota scopes should exist
   for federated pools/installations, and how should unreconciled or
   provider-reported usage be shown without claiming cross-installation
   precision?
10. **Provider availability and network topology:** How are NAT/reverse
    connectivity, provider failover, and network partition detection handled
    while keeping the origin as sole authority and avoiding inbound exposure?
11. **Image integrity:** Is origin-pinned image digest plus provider
    declaration sufficient, or must untrusted tiers require attestation or
    pre-approved image caches?
12. **Qualification environment:** Which second physical host/live cluster
    and adversarial test harness will satisfy the activation and qualification
    gates before any pilot?

## Consequences

- This document adds only a design contract; no runtime behavior, schema,
  state root, API, configuration, or qualification level changes.
- Existing local placement, worker execution, quotas, draining, transfer,
  cache, backup, and retention remain the supported paths and are unchanged.
- Any future federation implementation must update the threat model,
  state-ownership inventory, migrations, compatibility matrix, qualification
  evidence, and operator runbooks together, and must first satisfy the
  activation triggers and prerequisites in
  [`expansion-priorities.md`](expansion-priorities.md) and
  [`security/sandman-threat-model.md`](../concepts/sandman-threat-model.md).
